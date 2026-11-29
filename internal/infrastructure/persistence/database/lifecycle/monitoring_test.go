package lifecycle

import (
	"testing"
	"time"

	lifecyclemodel "github.com/domainry/domainry-lifecycle/internal/domain/lifecycle/model"
)

func TestLifecycleMonitoringSnapshotUsesDurableCleanupAndLegalHoldFacts(t *testing.T) {
	repository, _ := newPersistenceTestStore(t)
	now := time.Date(2026, time.November, 30, 10, 0, 0, 0, time.UTC)
	jobs := []lifecyclemodel.CleanupJob{
		{JobID: "pending", WorkspaceID: "workspace-a", PolicyKey: "records", PolicyVersion: "1", Status: lifecyclemodel.CleanupStatusPending, CreatedAt: now.Add(-12 * time.Minute), UpdatedAt: now.Add(-12 * time.Minute)},
		{JobID: "paused", WorkspaceID: "workspace-a", PolicyKey: "records", PolicyVersion: "1", Status: lifecyclemodel.CleanupStatusPaused, CreatedAt: now.Add(-8 * time.Minute), UpdatedAt: now.Add(-8 * time.Minute)},
		{JobID: "expired", WorkspaceID: "workspace-a", PolicyKey: "records", PolicyVersion: "1", Status: lifecyclemodel.CleanupStatusRunning, LeaseOwner: "worker-a", LeaseExpiresAt: now.Add(-time.Minute), CreatedAt: now.Add(-4 * time.Minute), UpdatedAt: now.Add(-time.Minute)},
		{JobID: "live", WorkspaceID: "workspace-a", PolicyKey: "records", PolicyVersion: "1", Status: lifecyclemodel.CleanupStatusRunning, LeaseOwner: "worker-a", LeaseExpiresAt: now.Add(time.Minute), CreatedAt: now.Add(-3 * time.Minute), UpdatedAt: now.Add(-time.Minute)},
		{JobID: "failed", WorkspaceID: "workspace-a", PolicyKey: "records", PolicyVersion: "1", Status: lifecyclemodel.CleanupStatusFailed, CreatedAt: now.Add(-2 * time.Minute), UpdatedAt: now.Add(-time.Minute)},
		{JobID: "succeeded", WorkspaceID: "workspace-a", PolicyKey: "records", PolicyVersion: "1", Status: lifecyclemodel.CleanupStatusSucceeded, CreatedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-30 * time.Second)},
	}
	for _, job := range jobs {
		if err := repository.SaveCleanupJob(t.Context(), job); err != nil {
			t.Fatal(err)
		}
	}
	ended := now.Add(-time.Minute)
	for _, hold := range []lifecyclemodel.LegalHold{
		{HoldID: "active", WorkspaceID: "workspace-a", Owner: "record", ResourceType: "customer", ResourceID: "customer-1", StartsAt: now.Add(-time.Hour), ReviewAt: now.Add(time.Hour)},
		{HoldID: "ended", WorkspaceID: "workspace-a", Owner: "record", ResourceType: "customer", ResourceID: "customer-2", StartsAt: now.Add(-time.Hour), EndsAt: &ended, ReviewAt: now},
	} {
		if err := repository.SaveLegalHold(t.Context(), hold); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := repository.LifecycleMonitoringSnapshot(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Pending != 1 || snapshot.Paused != 1 || snapshot.Failed != 1 || snapshot.Expired != 1 || snapshot.Live != 1 {
		t.Fatalf("states=%+v", snapshot)
	}
	if snapshot.Arrivals != 4 || snapshot.Completions != 2 || snapshot.TerminalTotal != 2 || snapshot.TerminalGood != 1 || snapshot.TerminalBad != 1 {
		t.Fatalf("window=%+v", snapshot)
	}
	if snapshot.ActiveLegalHolds != 1 || !snapshot.OldestRecoveryAt.Equal(now.Add(-12*time.Minute)) {
		t.Fatalf("governance and oldest=%+v", snapshot)
	}
}
