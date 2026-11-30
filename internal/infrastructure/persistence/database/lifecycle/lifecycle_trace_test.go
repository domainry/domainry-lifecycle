package lifecycle

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/domainry/domainry-foundation/requestcontext"
	lifecyclemodel "github.com/domainry/domainry-lifecycle/internal/domain/lifecycle/model"
	"github.com/domainry/domainry-lifecycle/internal/monitoringmodel"
	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestLifecycleCleanupTraceSurvivesWorkerBoundaryAndDetailIsRedacted(t *testing.T) {
	repository, database := newPersistenceTestStore(t)
	recorder := lifecycleTraceRecorder(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	job := lifecyclemodel.CleanupJob{
		JobID: "cleanup_0123456789abcdef0123456789abcdef", WorkspaceID: "workspace-private", OperationID: "business-operation-private",
		PolicyKey: "policy-private", PolicyVersion: "version-7", Operation: "purge", Status: lifecyclemodel.CleanupStatusPending,
		EstimatedRows: 42, EstimatedBytes: 8192, RequestedBy: "actor-private", OwnerOrgID: "org-private", Reason: "reason-private",
		CreatedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-time.Minute),
	}
	requestContext, requestSpan := otel.Tracer("lifecycle.trace.test").Start(t.Context(), "cleanup request")
	producerContext, producerSpan := monitoringmodel.StartCleanupProducerSpan(requestContext, job.JobID)
	if err := repository.SaveCleanupJob(producerContext, job); err != nil {
		monitoringmodel.FinishCleanupSpan(producerSpan, "enqueued", err)
		requestSpan.End()
		t.Fatal(err)
	}
	monitoringmodel.FinishCleanupSpan(producerSpan, "enqueued", nil)
	requestSpan.End()
	var traceContext, payload string
	var runnableAt int64
	if err := database.QueryRowContext(t.Context(), `SELECT trace_context,payload_json,runnable_at FROM _lifecycle_cleanup_jobs WHERE job_id=?`, job.JobID).Scan(&traceContext, &payload, &runnableAt); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(traceContext, requestSpan.SpanContext().TraceID().String()) || strings.Contains(payload, "trace_context") || runnableAt != job.UpdatedAt.UnixMilli() {
		t.Fatalf("trace context or queue due evidence is not durable: trace=%q runnable_at=%d payload=%s", traceContext, runnableAt, payload)
	}
	claimed, acquired, err := repository.ClaimCleanupJob(t.Context(), job.WorkspaceID, job.JobID, "worker-private", time.Minute, now)
	if err != nil || !acquired {
		t.Fatalf("claim=%+v acquired=%t err=%v", claimed, acquired, err)
	}
	work, err := repository.LifecycleCleanupTraceWork(t.Context(), job.WorkspaceID, job.JobID, claimed.FencingToken)
	if err != nil || work.ExecutionID != job.JobID || work.Attempt != 1 || !work.DueAt.Equal(job.UpdatedAt) {
		t.Fatalf("trace work=%+v err=%v", work, err)
	}
	workerContext, workerSpan := monitoringmodel.StartCleanupConsumerSpan(context.Background(), work)
	monitoringmodel.FinishCleanupSpan(workerSpan, "succeeded", nil)
	if requestcontext.OwnerExecutionID(workerContext) != job.JobID {
		t.Fatalf("worker execution id=%q", requestcontext.OwnerExecutionID(workerContext))
	}
	ended := recorder.Ended()
	var request, enqueue, process sdktrace.ReadOnlySpan
	for _, span := range ended {
		switch span.Name() {
		case "cleanup request":
			request = span
		case monitoringmodel.LifecycleCleanupEnqueueOperation:
			enqueue = span
		case monitoringmodel.LifecycleCleanupProcessOperation:
			process = span
		}
	}
	if request == nil || enqueue == nil || process == nil || enqueue.Parent().SpanID() != request.SpanContext().SpanID() || process.Parent().SpanID() != enqueue.SpanContext().SpanID() || process.SpanContext().TraceID() != enqueue.SpanContext().TraceID() || enqueue.SpanKind() != trace.SpanKindProducer || process.SpanKind() != trace.SpanKindConsumer {
		t.Fatalf("trace chain request=%v enqueue=%v process=%v", request, enqueue, process)
	}
	attributes := lifecycleTraceAttributes(process.Attributes())
	if attributes["domainry.execution_id"] != job.JobID || attributes["domainry.content.reference"] != monitoringmodel.CleanupContentReference(job.JobID) || attributes["domainry.attempt"] != "1" || attributes["domainry.outcome"] != "succeeded" {
		t.Fatalf("process attributes=%v", attributes)
	}
	for _, forbidden := range []string{job.WorkspaceID, job.PolicyKey, job.RequestedBy, job.OwnerOrgID, job.Reason, "worker-private", job.OperationID} {
		if strings.Contains(fmt.Sprint(attributes), forbidden) {
			t.Fatalf("private value %q escaped into trace: %v", forbidden, attributes)
		}
	}

	claimed.Status, claimed.Scanned, claimed.Archived, claimed.Purged = lifecyclemodel.CleanupStatusSucceeded, 42, 42, 40
	claimed.Skipped, claimed.Failed, claimed.Checkpoint, claimed.LastError = 2, 0, "checkpoint-private", "raw-error-private"
	claimed.LeaseOwner, claimed.LeaseExpiresAt, claimed.UpdatedAt = "", time.Time{}, now
	if err = repository.UpdateCleanupJob(t.Context(), claimed); err != nil {
		t.Fatal(err)
	}
	attempt := 1
	requestSelector := monitoringcontract.TraceDetailRequest{
		ContractVersion: monitoringcontract.TraceDetailContractVersion, Owner: lifecycleTraceDetailOwner,
		OwnerExecutionID: job.JobID, ContentReference: monitoringmodel.CleanupContentReference(job.JobID),
		SpanKind: lifecycleTraceDetailSpanKind, OperationKey: monitoringmodel.LifecycleCleanupProcessOperation, Attempt: &attempt,
	}
	principal := monitoringcontract.TraceDetailPrincipal{WorkspaceID: job.WorkspaceID, SubjectID: "operator", RequestID: "0123456789abcdef0123456789abcdef"}
	detail, err := repository.LifecycleTraceDetail(t.Context(), requestSelector, principal)
	if err != nil || detail.ValidateFor(requestSelector) != nil {
		t.Fatalf("detail=%+v err=%v", detail, err)
	}
	sections, _ := json.Marshal(detail.Sections)
	text := string(sections)
	for _, forbidden := range []string{job.WorkspaceID, job.PolicyKey, job.RequestedBy, job.OwnerOrgID, job.Reason, job.OperationID, claimed.Checkpoint, claimed.LastError, "worker-private", traceContext} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("private value %q escaped into detail: %s", forbidden, text)
		}
	}
	for _, required := range []string{"purge", "version-7", "succeeded", "execution_count", "estimated_rows", "scanned", "purged", "requested_attempt"} {
		if !strings.Contains(text, required) {
			t.Fatalf("authorized evidence %q missing: %s", required, text)
		}
	}
	foreign := principal
	foreign.WorkspaceID = "workspace-other"
	if _, err = repository.LifecycleTraceDetail(t.Context(), requestSelector, foreign); monitoringcontract.TraceDetailErrorCodeOf(err) != monitoringcontract.TraceDetailErrorNotFound {
		t.Fatalf("cross-workspace detail err=%v", err)
	}
	requestSelector.ContentReference = monitoringmodel.CleanupContentReference("cleanup_ffffffffffffffffffffffffffffffff")
	if _, err = repository.LifecycleTraceDetail(t.Context(), requestSelector, principal); monitoringcontract.TraceDetailErrorCodeOf(err) != monitoringcontract.TraceDetailErrorNotFound {
		t.Fatalf("forged reference err=%v", err)
	}
	requestSelector.ContentReference = monitoringmodel.CleanupContentReference(job.JobID)
	invalidAttempt := 2
	requestSelector.Attempt = &invalidAttempt
	if _, err = repository.LifecycleTraceDetail(t.Context(), requestSelector, principal); monitoringcontract.TraceDetailErrorCodeOf(err) != monitoringcontract.TraceDetailErrorNotFound {
		t.Fatalf("invented attempt err=%v", err)
	}
	requestSelector.OwnerExecutionID = "cleanup-invalid"
	requestSelector.ContentReference = monitoringmodel.CleanupContentReference(requestSelector.OwnerExecutionID)
	if _, err = repository.LifecycleTraceDetail(t.Context(), requestSelector, principal); monitoringcontract.TraceDetailErrorCodeOf(err) != monitoringcontract.TraceDetailErrorInvalid {
		t.Fatalf("invalid execution id err=%v", err)
	}
}

func lifecycleTraceRecorder(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	previous := otel.GetTracerProvider()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		_ = provider.Shutdown(t.Context())
		otel.SetTracerProvider(previous)
	})
	return recorder
}

func lifecycleTraceAttributes(values []attribute.KeyValue) map[string]string {
	out := make(map[string]string, len(values))
	for _, value := range values {
		out[string(value.Key)] = fmt.Sprint(value.Value.AsInterface())
	}
	return out
}
