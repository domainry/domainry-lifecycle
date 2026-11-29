package monitoring

import (
	"testing"
	"time"
)

func TestRuntimeStateReportsTheSingleRealWorkerSlotAndFreshness(t *testing.T) {
	now := time.Date(2026, time.November, 30, 10, 0, 0, 0, time.UTC)
	state := NewRuntimeState()
	state.SetWorkerConfigured(true)
	if snapshot := state.Snapshot(now); !snapshot.WorkerConfigured || snapshot.WorkerFresh || snapshot.WorkerSlots != 1 {
		t.Fatalf("before first tick=%+v", snapshot)
	}
	state.BeginWorkerTick(now)
	if snapshot := state.Snapshot(now.Add(time.Minute)); !snapshot.WorkerFresh || !snapshot.WorkerInFlight || snapshot.WorkerSlots != 1 {
		t.Fatalf("during tick=%+v", snapshot)
	}
	state.EndWorkerTick(now.Add(2 * time.Minute))
	if snapshot := state.Snapshot(now.Add(12 * time.Minute)); !snapshot.WorkerFresh || snapshot.WorkerInFlight {
		t.Fatalf("fresh completed tick=%+v", snapshot)
	}
	if snapshot := state.Snapshot(now.Add(14 * time.Minute)); snapshot.WorkerFresh {
		t.Fatalf("stale tick=%+v", snapshot)
	}
}
