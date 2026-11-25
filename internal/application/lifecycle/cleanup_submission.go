package lifecycle

import (
	"context"
	"strings"

	"github.com/domainry/domainry-foundation/apperror"
	"github.com/domainry/domainry-foundation/idempotency"
	lifecyclemodel "github.com/domainry/domainry-lifecycle/internal/domain/lifecycle/model"
)

type cleanupSubmissionKey struct{}

const (
	ActionLifecycleAuditCleanupJobsCreate = "lifecycle.audit_cleanup_jobs.create"
	auditCleanupPolicyKey                 = "audit.evidence.v1"
)

type cleanupSubmission struct {
	key       string
	auditOnly bool
}

// WithCleanupJobIdempotencyKey carries the HTTP submission key to the use case.
func WithCleanupJobIdempotencyKey(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, cleanupSubmissionKey{}, cleanupSubmission{key: strings.TrimSpace(key)})
}

// WithAuditCleanupJobSubmission selects the audit-only creation action for the HTTP route.
func WithAuditCleanupJobSubmission(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, cleanupSubmissionKey{}, cleanupSubmission{key: strings.TrimSpace(key), auditOnly: true})
}

func (s *LifecycleApplicationService) replayCleanupSubmission(ctx context.Context, job lifecyclemodel.CleanupJob) (lifecyclemodel.CleanupJob, bool, error) {
	stored, found, err := s.cleanupJobs.GetCleanupJob(ctx, job.WorkspaceID, job.JobID)
	if err != nil || !found {
		return stored, found, err
	}
	if stored.PolicyKey != job.PolicyKey || stored.Operation != job.Operation || stored.DryRun != job.DryRun || stored.Reason != job.Reason ||
		stored.RequestedBy != job.RequestedBy || stored.OwnerOrgID != job.OwnerOrgID {
		return lifecyclemodel.CleanupJob{}, true, apperror.New(apperror.KindConflict, idempotency.ErrorCodeKeyReused, nil, nil)
	}
	return stored, true, nil
}
