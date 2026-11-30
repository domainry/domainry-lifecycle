package lifecycle

import (
	"context"
	"fmt"

	"github.com/domainry/domainry-lifecycle/internal/monitoringmodel"
	"github.com/domainry/domainry-orm/query"
)

func (s LifecycleStore) LifecycleCleanupTraceWork(ctx context.Context, workspaceID, jobID string, fencingToken int64) (monitoringmodel.CleanupTraceWork, error) {
	statement, args, err := query.NewWorkspaceSelectBuilder(s.renderer, "_lifecycle_cleanup_jobs", workspaceID).
		Columns("trace_context", "runnable_at", "fencing_token").Where(query.Equal("job_id", jobID)).Limit(1).Build()
	if err != nil {
		return monitoringmodel.CleanupTraceWork{}, err
	}
	var traceContext string
	var runnableAt, persistedToken int64
	if err = s.database(ctx).QueryRowContext(ctx, statement, args...).Scan(&traceContext, &runnableAt, &persistedToken); err != nil {
		return monitoringmodel.CleanupTraceWork{}, err
	}
	if fencingToken < 1 || persistedToken != fencingToken {
		return monitoringmodel.CleanupTraceWork{}, fmt.Errorf("lifecycle cleanup trace lease lost")
	}
	return monitoringmodel.CleanupTraceWork{
		ExecutionID: jobID, TraceContext: traceContext, Attempt: int(fencingToken), DueAt: parseLifecycleTime(runnableAt),
	}, nil
}

var _ monitoringmodel.CleanupTraceSource = LifecycleStore{}
