package module

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/domainry/domainry-foundation/modulehttp"
	identitysdk "github.com/domainry/domainry-identity-sdk"
	lifecyclesdk "github.com/domainry/domainry-lifecycle-sdk"
	"github.com/domainry/domainry-lifecycle-sdk/access"
	"github.com/domainry/domainry-lifecycle-sdk/contract"
	model "github.com/domainry/domainry-lifecycle-sdk/model"
)

type cleanupSubmissionOwner struct {
	integrationOwner
	previewed chan<- struct{}
	release   <-chan struct{}
}

func (o *cleanupSubmissionOwner) Preview(ctx context.Context, workspace string, policy model.PolicyVersion, now time.Time) (contract.CleanupPreview, error) {
	if o.previewed != nil {
		o.previewed <- struct{}{}
		select {
		case <-o.release:
		case <-ctx.Done():
			return contract.CleanupPreview{}, ctx.Err()
		}
	}
	return o.integrationOwner.Preview(ctx, workspace, policy, now)
}

func TestCleanupSubmissionReplaysOneDurableJob(t *testing.T) {
	ctx := t.Context()
	host := newIntegrationHost(t)
	binding, err := NewFactory().OpenModule(ctx, lifecyclesdk.ApplicationRef{RuntimeID: "cleanup-submission"}, host)
	if err != nil {
		t.Fatal(err)
	}
	artifacts, err := binding.SubjectArtifacts(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	owner := &cleanupSubmissionOwner{}
	if err := binding.BindOwners(ctx, lifecyclesdk.OwnerExtensions{Executors: []contract.OwnerLifecycleExecutor{owner}, SubjectResolver: owner, SubjectHandlers: []contract.SubjectExecutionHandler{owner}, Artifacts: artifacts}); err != nil {
		t.Fatal(err)
	}
	const workspace = "workspace-a"
	principal := access.Principal{Known: true, WorkspaceID: workspace, UserID: "operator-a", Permissions: map[string]struct{}{lifecyclesdk.ActionLifecycleCleanupJobsCreate: {}}}
	scope := access.NewSystemScope(access.SystemScopeGlobal, "cleanup submission test")
	system := access.NewSystemPrincipal("fixture", scope)
	if err := binding.System().InstallDefaultPolicies(ctx, workspace, system, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	handler := binding.(modulehttp.Provider).HTTPAdapters()[0].Handler()
	submit := func(key, body string, caller access.Principal) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/lifecycle/cleanup/jobs", strings.NewReader(body))
		request.Header.Set("Idempotency-Key", key)
		request.Header.Set("X-Operation-Reason", "retention schedule")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request.WithContext(integrationIdentityContext(ctx, caller, identitysdk.DataScopeAll)))
		return response
	}
	decode := func(response *httptest.ResponseRecorder) model.CleanupJob {
		t.Helper()
		if response.Code != http.StatusAccepted {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
		var job model.CleanupJob
		if err := json.Unmarshal(response.Body.Bytes(), &job); err != nil || job.JobID == "" {
			t.Fatalf("cleanup response: %#v %v", job, err)
		}
		return job
	}
	const key = "retention:2026-11-25"
	const body = `{"policy_key":"record.object.default.v1","operation":"archive","dry_run":true,"reason":"retention schedule"}`
	first := decode(submit(key, body, principal))
	replay := decode(submit(key, body, principal))
	if first.JobID != replay.JobID || !first.CreatedAt.Equal(replay.CreatedAt) {
		t.Fatalf("same submission created different cleanup jobs: %q and %q", first.JobID, replay.JobID)
	}
	if response := submit(key, strings.Replace(body, `"archive"`, `"purge"`, 1), principal); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "backend.idempotency.key_reused") {
		t.Fatalf("changed submission status=%d body=%s", response.Code, response.Body.String())
	}
	if response := submit("", body, principal); response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "backend.idempotency.key_required") {
		t.Fatalf("missing key status=%d body=%s", response.Code, response.Body.String())
	}
	denied := principal
	denied.Permissions = nil
	if response := submit(key, body, denied); response.Code != http.StatusForbidden {
		t.Fatalf("unauthorized replay status=%d body=%s", response.Code, response.Body.String())
	}
	workers, _ := binding.LocalWorkers()
	processed, err := workers.Tick(ctx, lifecyclesdk.WorkerTick{LeaseOwner: "worker-a", BatchSize: 10, JobLimit: 10, Now: time.Now().UTC(), Scope: scope})
	if err != nil || processed.ProcessedJobs != 1 {
		t.Fatalf("cleanup worker result=%#v err=%v", processed, err)
	}
	if completed := decode(submit(key, body, principal)); completed.JobID != first.JobID || completed.Status != model.CleanupStatusSucceeded {
		t.Fatalf("replay did not retain the completed receipt: %#v", completed)
	}
	other := principal
	other.UserID = "operator-b"
	if isolated := decode(submit(key, body, other)); isolated.JobID == first.JobID || isolated.RequestedBy != other.UserID {
		t.Fatalf("requester scope not isolated: %#v", isolated)
	}
	otherWorkspace := principal
	otherWorkspace.WorkspaceID = "workspace-b"
	if err := binding.System().InstallDefaultPolicies(ctx, otherWorkspace.WorkspaceID, system, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if isolated := decode(submit(key, body, otherWorkspace)); isolated.JobID == first.JobID || isolated.WorkspaceID != otherWorkspace.WorkspaceID {
		t.Fatalf("workspace scope not isolated: %#v", isolated)
	}

	// Every concurrent submitter passes the initial lookup before any can
	// insert, so the database's unique ID must arbitrate the race.
	const attempts = 6
	previewed := make(chan struct{}, attempts)
	release := make(chan struct{})
	owner.previewed, owner.release = previewed, release
	responses := make(chan *httptest.ResponseRecorder, attempts)
	for range attempts {
		go func() { responses <- submit("retention:2026-11-26", body, principal) }()
	}
	deadline := time.After(5 * time.Second)
	for range attempts {
		select {
		case <-previewed:
		case <-deadline:
			close(release)
			t.Fatal("concurrent submissions did not reach the preview barrier")
		}
	}
	close(release)
	concurrentJob := decode(<-responses)
	for range attempts - 1 {
		if retry := decode(<-responses); retry.JobID != concurrentJob.JobID {
			t.Fatalf("concurrent retry job=%q want=%q", retry.JobID, concurrentJob.JobID)
		}
	}
	var jobs, createdEvents int
	if err := host.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM _lifecycle_cleanup_jobs`).Scan(&jobs); err != nil || jobs != 4 {
		t.Fatalf("cleanup jobs=%d err=%v", jobs, err)
	}
	if err := host.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM _audit_events WHERE event = 'lifecycle.cleanup.created'`).Scan(&createdEvents); err != nil || createdEvents != 4 {
		t.Fatalf("cleanup create audit events=%d err=%v", createdEvents, err)
	}
}
