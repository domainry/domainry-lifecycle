package lifecycle

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	lifecyclemodel "github.com/domainry/domainry-lifecycle/internal/domain/lifecycle/model"
	"github.com/domainry/domainry-lifecycle/internal/monitoringmodel"
	"github.com/domainry/domainry-orm/query"
)

func (s LifecycleStore) LifecycleMonitoringSnapshot(ctx context.Context, now time.Time) (monitoringmodel.PersistenceSnapshot, error) {
	if s.db == nil {
		return monitoringmodel.PersistenceSnapshot{}, fmt.Errorf("Lifecycle monitoring store is unavailable")
	}
	now = now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowMillis := lifecycleTime(now)
	windowStart := lifecycleTime(now.Add(-monitoringmodel.ObservationWindow))
	pending := query.Equal("status", lifecyclemodel.CleanupStatusPending)
	paused := query.Equal("status", lifecyclemodel.CleanupStatusPaused)
	failed := query.Equal("status", lifecyclemodel.CleanupStatusFailed)
	live := query.And(query.Equal("status", lifecyclemodel.CleanupStatusRunning), query.GreaterThan("lease_expires_at", nowMillis))
	expired := query.And(query.Equal("status", lifecyclemodel.CleanupStatusRunning), query.LessThanOrEqual("lease_expires_at", nowMillis))
	recovery := query.Or(pending, paused, failed, expired)
	arrived := query.GreaterThanOrEqual("created_at", windowStart)
	terminalAtWindow := query.GreaterThanOrEqual("terminal_at", windowStart)
	good := query.And(query.Equal("status", lifecyclemodel.CleanupStatusSucceeded), terminalAtWindow)
	bad := query.And(failed, terminalAtWindow)
	terminal := query.Or(good, bad)
	one, zero := int64(1), int64(0)
	count := func(predicate query.Predicate) query.Expression {
		return query.Coalesce(query.Sum(query.CaseWhen(predicate, one).Else(zero)), query.Value(zero))
	}
	statement, args, err := query.NewSelectBuilder(s.renderer, "_lifecycle_cleanup_jobs").Projections(
		query.Project(count(pending)), query.Project(count(paused)), query.Project(count(failed)), query.Project(count(expired)), query.Project(count(live)),
		query.Project(count(arrived)), query.Project(count(terminal)), query.Project(count(good)), query.Project(count(bad)),
		query.Project(query.Min(query.CaseWhen(recovery, query.Column("created_at")))),
	).Build()
	if err != nil {
		return monitoringmodel.PersistenceSnapshot{}, err
	}
	var snapshot monitoringmodel.PersistenceSnapshot
	var oldest sql.NullInt64
	if err := s.db.QueryRowContext(ctx, statement, args...).Scan(&snapshot.Pending, &snapshot.Paused, &snapshot.Failed, &snapshot.Expired, &snapshot.Live, &snapshot.Arrivals, &snapshot.Completions, &snapshot.TerminalGood, &snapshot.TerminalBad, &oldest); err != nil {
		return monitoringmodel.PersistenceSnapshot{}, fmt.Errorf("aggregate Lifecycle cleanup monitoring: %w", err)
	}
	holdStatement, holdArgs, err := query.NewSelectBuilder(s.renderer, "_lifecycle_legal_holds").Projections(query.Project(query.CountAll())).Where(query.And(query.LessThanOrEqual("starts_at", nowMillis), query.Or(query.Equal("ends_at", int64(0)), query.GreaterThan("ends_at", nowMillis)))).Build()
	if err != nil {
		return monitoringmodel.PersistenceSnapshot{}, err
	}
	if err := s.db.QueryRowContext(ctx, holdStatement, holdArgs...).Scan(&snapshot.ActiveLegalHolds); err != nil {
		return monitoringmodel.PersistenceSnapshot{}, fmt.Errorf("aggregate Lifecycle legal hold monitoring: %w", err)
	}
	snapshot.TerminalTotal = snapshot.TerminalGood + snapshot.TerminalBad
	if oldest.Valid {
		snapshot.OldestRecoveryAt = parseLifecycleTime(oldest.Int64)
	}
	return snapshot, nil
}
