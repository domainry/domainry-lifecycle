package monitoring

import (
	"context"
	"testing"
	"time"

	"github.com/domainry/domainry-lifecycle/internal/monitoringmodel"
	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
)

type persistenceSourceStub struct {
	snapshot monitoringmodel.PersistenceSnapshot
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

func monitoringValue(number *float64) float64 {
	if number == nil {
		return -1
	}
	return *number
}
