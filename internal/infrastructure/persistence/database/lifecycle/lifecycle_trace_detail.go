package lifecycle

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/domainry/domainry-foundation/entityid"
	lifecyclemodel "github.com/domainry/domainry-lifecycle/internal/domain/lifecycle/model"
	"github.com/domainry/domainry-lifecycle/internal/monitoringmodel"
	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
	"github.com/domainry/domainry-orm/query"
)

const (
	lifecycleTraceDetailOwner    = "lifecycle"
	lifecycleTraceDetailSpanKind = "lifecycle"
)

func (s LifecycleStore) LifecycleTraceDetail(ctx context.Context, request monitoringcontract.TraceDetailRequest, principal monitoringcontract.TraceDetailPrincipal) (monitoringcontract.TraceDetail, error) {
	process, validOperation := lifecycleTraceDetailOperation(request.OperationKey)
	if s.db == nil || s.renderer == nil {
		return monitoringcontract.TraceDetail{}, lifecycleTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, nil)
	}
	if err := request.Validate(); err != nil || request.Owner != lifecycleTraceDetailOwner || request.SpanKind != lifecycleTraceDetailSpanKind || request.Step != nil || !validOperation || process && request.Attempt == nil || !process && request.Attempt != nil || entityid.Validate("cleanup", request.OwnerExecutionID) != nil {
		return monitoringcontract.TraceDetail{}, lifecycleTraceDetailError(monitoringcontract.TraceDetailErrorInvalid, err)
	}
	if err := principal.Validate(); err != nil {
		return monitoringcontract.TraceDetail{}, lifecycleTraceDetailError(monitoringcontract.TraceDetailErrorDenied, err)
	}
	if request.ContentReference != monitoringmodel.CleanupContentReference(request.OwnerExecutionID) {
		return monitoringcontract.TraceDetail{}, lifecycleTraceDetailError(monitoringcontract.TraceDetailErrorNotFound, nil)
	}
	statement, args, err := query.NewWorkspaceSelectBuilder(s.renderer, "_lifecycle_cleanup_jobs", principal.WorkspaceID).
		Columns("status", "fencing_token", "created_at", "terminal_at", "updated_at", "payload_json").
		Where(query.Equal("job_id", request.OwnerExecutionID)).Limit(1).Build()
	if err != nil {
		return monitoringcontract.TraceDetail{}, lifecycleTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	var status, payload string
	var fencingToken, createdAt, terminalAt, updatedAt int64
	if err = s.database(ctx).QueryRowContext(ctx, statement, args...).Scan(&status, &fencingToken, &createdAt, &terminalAt, &updatedAt, &payload); err == sql.ErrNoRows {
		return monitoringcontract.TraceDetail{}, lifecycleTraceDetailError(monitoringcontract.TraceDetailErrorNotFound, nil)
	} else if err != nil {
		return monitoringcontract.TraceDetail{}, lifecycleTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	if request.Attempt != nil && (*request.Attempt < 1 || int64(*request.Attempt) > fencingToken) {
		return monitoringcontract.TraceDetail{}, lifecycleTraceDetailError(monitoringcontract.TraceDetailErrorNotFound, nil)
	}
	var job lifecyclemodel.CleanupJob
	if err = json.Unmarshal([]byte(payload), &job); err != nil {
		return monitoringcontract.TraceDetail{}, lifecycleTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	definition, err := lifecycleTraceDetailSection("definition", "Cleanup definition", map[string]any{
		"operation": job.Operation, "dry_run": job.DryRun, "policy_version": job.PolicyVersion,
	})
	if err != nil {
		return monitoringcontract.TraceDetail{}, lifecycleTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	current := map[string]any{
		"status": status, "execution_count": fencingToken,
		"estimated_rows": job.EstimatedRows, "estimated_bytes": job.EstimatedBytes,
		"scanned": job.Scanned, "archived": job.Archived, "purged": job.Purged,
		"skipped": job.Skipped, "failed": job.Failed, "has_error": strings.TrimSpace(job.LastError) != "",
		"created_at": time.UnixMilli(createdAt).UTC(), "updated_at": time.UnixMilli(updatedAt).UTC(),
	}
	if terminalAt > 0 {
		current["terminal_at"] = time.UnixMilli(terminalAt).UTC()
	}
	if request.Attempt != nil {
		current["requested_attempt"] = *request.Attempt
	}
	durable, err := lifecycleTraceDetailSection("durable_state", "Current durable state", current)
	if err != nil {
		return monitoringcontract.TraceDetail{}, lifecycleTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	return monitoringcontract.TraceDetail{
		ContractVersion: monitoringcontract.TraceDetailContractVersion,
		Owner:           request.Owner, OwnerExecutionID: request.OwnerExecutionID, ContentReference: request.ContentReference,
		SpanKind: request.SpanKind, Title: "Lifecycle cleanup job", Sections: []monitoringcontract.TraceDetailSection{definition, durable},
		Redacted: true, RetrievedAt: time.Now().UTC(),
	}, nil
}

func lifecycleTraceDetailOperation(operation string) (process, valid bool) {
	switch strings.TrimSpace(operation) {
	case monitoringmodel.LifecycleCleanupEnqueueOperation:
		return false, true
	case monitoringmodel.LifecycleCleanupProcessOperation:
		return true, true
	default:
		return false, false
	}
}

func lifecycleTraceDetailSection(key, label string, value any) (monitoringcontract.TraceDetailSection, error) {
	payload, err := json.Marshal(value)
	if err != nil {
		return monitoringcontract.TraceDetailSection{}, err
	}
	originalBytes, truncated := int64(len(payload)), false
	if len(payload) > monitoringcontract.TraceDetailMaxSectionBytes {
		digest := sha256.Sum256(payload)
		payload, err = json.Marshal(map[string]any{"truncated": true, "original_bytes": originalBytes, "content_sha256": hex.EncodeToString(digest[:])})
		if err != nil {
			return monitoringcontract.TraceDetailSection{}, err
		}
		truncated = true
	}
	digest := sha256.Sum256(payload)
	return monitoringcontract.TraceDetailSection{
		Key: key, Label: label, MediaType: monitoringcontract.TraceDetailMediaTypeJSON, Content: payload,
		PayloadSHA256: hex.EncodeToString(digest[:]), OriginalBytes: originalBytes, Truncated: truncated,
		RedactionLabels: []string{"workspace_identity", "actor_identity", "organization_identity", "job_identity", "policy_identity", "operation_identity", "reason", "checkpoint", "error_message", "runtime_trace_context", "lease", "fencing"},
	}, nil
}

func lifecycleTraceDetailError(code monitoringcontract.TraceDetailErrorCode, err error) error {
	return monitoringcontract.NewTraceDetailError(code, err)
}
