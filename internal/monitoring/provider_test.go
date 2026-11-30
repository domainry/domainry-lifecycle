package monitoring

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"github.com/domainry/domainry-lifecycle/internal/monitoringmodel"
	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
)

type persistenceSourceStub struct {
	snapshot monitoringmodel.PersistenceSnapshot
}

type lifecycleTraceDetailSourceStub struct {
	persistenceSourceStub
	request   monitoringcontract.TraceDetailRequest
	principal monitoringcontract.TraceDetailPrincipal
}

func (source *lifecycleTraceDetailSourceStub) LifecycleTraceDetail(_ context.Context, request monitoringcontract.TraceDetailRequest, principal monitoringcontract.TraceDetailPrincipal) (monitoringcontract.TraceDetail, error) {
	source.request, source.principal = request, principal
	content := json.RawMessage(`{"status":"succeeded"}`)
	digest := sha256.Sum256(content)
	return monitoringcontract.TraceDetail{
		ContractVersion: monitoringcontract.TraceDetailContractVersion, Owner: request.Owner,
		OwnerExecutionID: request.OwnerExecutionID, ContentReference: request.ContentReference, SpanKind: request.SpanKind,
		Title: "Lifecycle cleanup job", Redacted: true, RetrievedAt: time.Now().UTC(),
		Sections: []monitoringcontract.TraceDetailSection{{
			Key: "durable_state", Label: "Durable state", MediaType: monitoringcontract.TraceDetailMediaTypeJSON, Content: content,
			PayloadSHA256: hex.EncodeToString(digest[:]), OriginalBytes: int64(len(content)),
		}},
	}, nil
}

func (source persistenceSourceStub) LifecycleMonitoringSnapshot(context.Context, time.Time) (monitoringmodel.PersistenceSnapshot, error) {
	return source.snapshot, nil
}

func TestProviderPublishesLifecycleOwnedCleanupAndLegalHoldFacts(t *testing.T) {
	now := time.Date(2026, time.November, 30, 10, 0, 0, 0, time.UTC)
	provider, err := NewProvider(Sources{
		Persistence: persistenceSourceStub{snapshot: monitoringmodel.PersistenceSnapshot{
			Pending: 2, Paused: 1, Failed: 1, Expired: 1, Live: 3,
			OldestRecoveryAt: now.Add(-10 * time.Minute), Arrivals: 8, Completions: 6,
			TerminalTotal: 6, TerminalGood: 5, TerminalBad: 1, ActiveLegalHolds: 4,
		}},
		Runtime: func() monitoringmodel.RuntimeSnapshot {
			return monitoringmodel.RuntimeSnapshot{WorkerConfigured: true, WorkerFresh: true, WorkerSlots: 1}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	provider.now = func() time.Time { return now }
	observation, err := provider.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := observation.Validate(); err != nil {
		t.Fatal(err)
	}
	if observation.Descriptor.Owner != ownerLifecycle || len(observation.Capacities) != 2 || observation.Capacities[0].Key != capacityLegalHolds || monitoringValue(observation.Capacities[0].Current) != 4 {
		t.Fatalf("capacities=%+v", observation.Capacities)
	}
	if observation.Capacities[1].Key != capacityWorkerSlots || monitoringValue(observation.Capacities[1].ConfiguredLimit) != 1 || monitoringValue(observation.Capacities[1].Current) != 0 {
		t.Fatalf("worker capacity=%+v", observation.Capacities[1])
	}
	queue := observation.Queues[0]
	if queue.Key != queueCleanup || monitoringValue(queue.Depth) != 5 || monitoringValue(queue.OldestAgeSeconds) != 600 || queue.State != monitoringcontract.QueueStateNotConverging {
		t.Fatalf("queue=%+v", queue)
	}
	if observation.SLOInputs[0].Key != sloCleanupCompletion || monitoringValue(observation.SLOInputs[0].Total) != 6 || monitoringValue(observation.SLOInputs[0].Good) != 5 || monitoringValue(observation.SLOInputs[0].Bad) != 1 {
		t.Fatalf("slo=%+v", observation.SLOInputs[0])
	}
	if observation.Status != monitoringcontract.OwnerStatusDegraded {
		t.Fatalf("status=%s", observation.Status)
	}
}

func TestProviderMarksCleanupWorkerUnknownUntilFirstFreshTick(t *testing.T) {
	provider, err := NewProvider(Sources{Persistence: persistenceSourceStub{}, Runtime: func() monitoringmodel.RuntimeSnapshot {
		return monitoringmodel.RuntimeSnapshot{WorkerConfigured: true, WorkerSlots: 1}
	}})
	if err != nil {
		t.Fatal(err)
	}
	observation, err := provider.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if observation.Capacities[1].State != monitoringcontract.CapacityStateUnknown || observation.Status != monitoringcontract.OwnerStatusDegraded {
		t.Fatalf("observation=%+v", observation)
	}
}

func TestProviderRoutesTraceDetailOnlyToLifecycleSource(t *testing.T) {
	source := &lifecycleTraceDetailSourceStub{}
	provider, err := NewProvider(Sources{Persistence: source})
	if err != nil {
		t.Fatal(err)
	}
	attempt := 1
	request := monitoringcontract.TraceDetailRequest{
		ContractVersion: monitoringcontract.TraceDetailContractVersion, Owner: ownerLifecycle,
		OwnerExecutionID: "cleanup_0123456789abcdef0123456789abcdef", ContentReference: "cleanup:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		SpanKind: "lifecycle", OperationKey: monitoringmodel.LifecycleCleanupProcessOperation, Attempt: &attempt,
	}
	principal := monitoringcontract.TraceDetailPrincipal{WorkspaceID: "workspace-a", SubjectID: "operator", RequestID: "0123456789abcdef0123456789abcdef"}
	detail, err := provider.ResolveTraceDetail(t.Context(), request, principal)
	if err != nil || detail.OwnerExecutionID != request.OwnerExecutionID {
		t.Fatalf("detail=%+v err=%v", detail, err)
	}
	if source.request.OwnerExecutionID != request.OwnerExecutionID || source.principal != principal {
		t.Fatalf("source request=%+v principal=%+v", source.request, source.principal)
	}
	request.Owner = "audit"
	if _, err = provider.ResolveTraceDetail(t.Context(), request, principal); monitoringcontract.TraceDetailErrorCodeOf(err) != monitoringcontract.TraceDetailErrorInvalid {
		t.Fatalf("foreign owner err=%v", err)
	}
}

func monitoringValue(number *float64) float64 {
	if number == nil {
		return -1
	}
	return *number
}
