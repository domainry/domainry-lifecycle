package lifecycle

import (
	"context"

	lifecyclemodel "github.com/domainry/domainry-lifecycle/internal/domain/lifecycle/model"
	lifecyclepersistence "github.com/domainry/domainry-lifecycle/internal/domain/lifecycle/repository"
	"github.com/domainry/domainry-lifecycle/internal/monitoringmodel"
	"go.opentelemetry.io/otel/trace"
)

func startLifecycleCleanupTrace(ctx context.Context, repository lifecyclepersistence.CleanupJobRepository, job lifecyclemodel.CleanupJob) (context.Context, trace.Span) {
	source, ok := repository.(monitoringmodel.CleanupTraceSource)
	if !ok {
		return ctx, nil
	}
	work, err := source.LifecycleCleanupTraceWork(ctx, job.WorkspaceID, job.JobID, job.FencingToken)
	if err != nil {
		return ctx, nil
	}
	return monitoringmodel.StartCleanupConsumerSpan(ctx, work)
}
