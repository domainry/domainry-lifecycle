package lifecycle

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/domainry/domainry-foundation/entityid"
	requestcontext "github.com/domainry/domainry-foundation/requestcontext"
	lifecyclesdk "github.com/domainry/domainry-lifecycle-sdk"
	lifecycleaccess "github.com/domainry/domainry-lifecycle-sdk/access"
	lifecyclecontract "github.com/domainry/domainry-lifecycle-sdk/contract"
	sdkmodel "github.com/domainry/domainry-lifecycle-sdk/model"
	"github.com/domainry/domainry-lifecycle-sdk/modulehost"
	lifecyclemodel "github.com/domainry/domainry-lifecycle/internal/domain/lifecycle/model"
	lifecyclepersistence "github.com/domainry/domainry-lifecycle/internal/domain/lifecycle/repository"
	lifecyclepolicy "github.com/domainry/domainry-lifecycle/internal/domain/lifecycle/service"
	"github.com/domainry/domainry-lifecycle/internal/monitoringmodel"
)

type LifecycleApplicationDependencies struct {
	Policies        lifecyclepersistence.PolicyRepository
	LegalHolds      lifecyclepersistence.LegalHoldRepository
	CleanupJobs     lifecyclepersistence.CleanupJobRepository
	SubjectRequests lifecyclepersistence.SubjectRequestRepository
	Evidence        lifecyclepersistence.LifecycleEvidenceRepository
	Compliance      lifecyclepersistence.ComplianceEventRepository
	Executors       []lifecyclecontract.OwnerLifecycleExecutor
	SubjectResolver lifecyclecontract.SubjectIdentityResolver
	SubjectHandlers []lifecyclecontract.SubjectExecutionHandler
	ExternalErasure lifecyclecontract.ExternalErasureHandler
	Artifacts       lifecyclecontract.SubjectArtifactStore
	UploadArtifacts lifecyclecontract.UploadArtifactStore
	Transactions    modulehost.Transactor
}

type LifecycleApplicationService struct {
	policies        lifecyclepersistence.PolicyRepository
	legalHolds      lifecyclepersistence.LegalHoldRepository
	cleanupJobs     lifecyclepersistence.CleanupJobRepository
	subjectRequests lifecyclepersistence.SubjectRequestRepository
	evidence        lifecyclepersistence.LifecycleEvidenceRepository
	compliance      lifecyclepersistence.ComplianceEventRepository
	executors       map[string]lifecyclecontract.OwnerLifecycleExecutor
	resolver        lifecyclecontract.SubjectIdentityResolver
	subjectHandlers []lifecyclecontract.SubjectExecutionHandler
	externalErasure lifecyclecontract.ExternalErasureHandler
	artifacts       lifecyclecontract.SubjectArtifactStore
	uploadArtifacts lifecyclecontract.UploadArtifactStore
	transactions    modulehost.Transactor
}

func NewLifecycleApplicationService(ctx context.Context, deps LifecycleApplicationDependencies) *LifecycleApplicationService {
	service := &LifecycleApplicationService{policies: deps.Policies, legalHolds: deps.LegalHolds, cleanupJobs: deps.CleanupJobs, subjectRequests: deps.SubjectRequests, evidence: deps.Evidence, compliance: deps.Compliance, executors: map[string]lifecyclecontract.OwnerLifecycleExecutor{}, resolver: deps.SubjectResolver, subjectHandlers: append([]lifecyclecontract.SubjectExecutionHandler(nil), deps.SubjectHandlers...), externalErasure: deps.ExternalErasure, artifacts: deps.Artifacts, uploadArtifacts: deps.UploadArtifacts, transactions: deps.Transactions}
	for _, executor := range deps.Executors {
		if executor != nil && strings.TrimSpace(executor.Owner(ctx)) != "" {
			service.executors[strings.TrimSpace(executor.Owner(ctx))] = executor
		}
	}
	return service
}

func (s *LifecycleApplicationService) PublishPolicy(ctx context.Context, version lifecyclemodel.PolicyVersion, principal lifecycleaccess.Principal) (lifecyclemodel.PolicyVersion, error) {
	filter, err := lifecycleCreationDataScope(ctx, principal, principal.WorkspaceID, lifecyclesdk.ActionLifecyclePoliciesPublish)
	if err != nil {
		return lifecyclemodel.PolicyVersion{}, err
	}
	if s == nil || s.policies == nil {
		return lifecyclemodel.PolicyVersion{}, lifecycleUnavailable(fmt.Errorf("lifecycle repository unavailable"))
	}
	version.PublishedBy = principal.UserID
	version.OwnerOrgID = filter.SubjectOrgID
	version.WorkspaceID = principal.WorkspaceID
	if version.Status == "" {
		version.Status = lifecyclemodel.PolicyStatusPublished
	}
	if version.PublishedAt.IsZero() {
		version.PublishedAt = time.Now().UTC()
	}
	err = s.withinTransaction(ctx, func(transactionContext context.Context) error {
		_, anyFound, err := s.policies.LatestPolicy(transactionContext, principal.WorkspaceID, version.Policy.Key, lifecyclepersistence.UnrestrictedDataScopeFilter())
		if err != nil {
			return err
		}
		previous, found, err := s.policies.LatestPolicy(transactionContext, principal.WorkspaceID, version.Policy.Key, filter)
		if err != nil {
			return err
		}
		if anyFound && !found {
			return lifecycleForbidden(fmt.Errorf("auth.permission_denied"))
		}
		if found {
			if version.Revision <= 0 {
				version.Revision = previous.Revision + 1
			}
			if err := lifecyclepolicy.ValidatePolicyPublication(&previous, version); err != nil {
				return err
			}
		} else {
			if version.Revision <= 0 {
				version.Revision = 1
			}
			if err := lifecyclepolicy.ValidatePolicyPublication(nil, version); err != nil {
				return err
			}
		}
		if err := s.policies.SavePolicy(transactionContext, version); err != nil {
			return err
		}
		return s.audit(transactionContext, principal.WorkspaceID, "lifecycle.policy.published", principal.UserID, version.Policy.Key, version.Policy.Key, version)
	})
	return version, err
}

func (s *LifecycleApplicationService) ListPolicies(ctx context.Context, principal lifecycleaccess.Principal) ([]lifecyclemodel.PolicyVersion, error) {
	filter, err := lifecycleDataScope(ctx, principal, lifecyclesdk.ActionLifecyclePoliciesList)
	if err != nil {
		return nil, err
	}
	return s.policies.ListPolicies(ctx, principal.WorkspaceID, filter)
}

func (s *LifecycleApplicationService) CreateLegalHold(ctx context.Context, hold lifecyclemodel.LegalHold, principal lifecycleaccess.Principal) (lifecyclemodel.LegalHold, error) {
	filter, err := lifecycleCreationDataScope(ctx, principal, principal.WorkspaceID, lifecyclesdk.ActionLifecycleLegalHoldsCreate)
	if err != nil {
		return lifecyclemodel.LegalHold{}, err
	}
	if hold.WorkspaceID != principal.WorkspaceID {
		return lifecyclemodel.LegalHold{}, lifecycleForbidden(fmt.Errorf("lifecycle workspace scope mismatch"))
	}
	hold.HoldID, err = entityid.New("hold")
	if err != nil {
		return lifecyclemodel.LegalHold{}, err
	}
	hold.CreatedBy, hold.OwnerOrgID = principal.UserID, filter.SubjectOrgID
	if err := lifecyclepolicy.ValidateLegalHold(hold); err != nil {
		return lifecyclemodel.LegalHold{}, err
	}
	err = s.withinTransaction(ctx, func(transactionContext context.Context) error {
		if err := s.legalHolds.SaveLegalHold(transactionContext, hold); err != nil {
			return err
		}
		stored, found, err := s.legalHolds.GetLegalHold(transactionContext, hold.WorkspaceID, hold.HoldID, filter)
		if err != nil {
			return fmt.Errorf("reload created legal hold: %w", err)
		}
		if !found {
			return fmt.Errorf("reload created legal hold: not found")
		}
		hold = stored
		return s.audit(transactionContext, hold.WorkspaceID, "lifecycle.legal_hold.created", principal.UserID, hold.HoldID, "", hold)
	})
	return hold, err
}

func (s *LifecycleApplicationService) EndLegalHold(ctx context.Context, workspaceID, holdID, authority, evidence string, endedAt time.Time, principal lifecycleaccess.Principal) (lifecyclemodel.LegalHold, error) {
	filter, err := lifecycleWorkspaceDataScope(ctx, principal, workspaceID, lifecyclesdk.ActionLifecycleLegalHoldsEnd)
	if err != nil {
		return lifecyclemodel.LegalHold{}, err
	}
	var hold lifecyclemodel.LegalHold
	err = s.withinTransaction(ctx, func(transactionContext context.Context) error {
		var found bool
		var err error
		hold, found, err = s.legalHolds.GetLegalHold(transactionContext, workspaceID, holdID, filter)
		if err != nil || !found {
			return lifecycleNotFound(fmt.Errorf("legal hold not found"))
		}
		if strings.TrimSpace(authority) == "" || strings.TrimSpace(evidence) == "" || endedAt.IsZero() || !endedAt.After(hold.StartsAt) {
			return lifecycleBadRequest(fmt.Errorf("legal hold release authority, evidence and valid end are required"))
		}
		hold.Authority, hold.AuditEvidence, hold.EndsAt = strings.TrimSpace(authority), strings.TrimSpace(evidence), &endedAt
		updated, err := s.legalHolds.UpdateLegalHold(transactionContext, hold, filter)
		if err != nil {
			return err
		}
		if !updated {
			return lifecycleNotFound(fmt.Errorf("legal hold not found"))
		}
		return s.audit(transactionContext, workspaceID, "lifecycle.legal_hold.ended", principal.UserID, hold.HoldID, "", hold)
	})
	return hold, err
}

func (s *LifecycleApplicationService) PreviewCleanup(ctx context.Context, workspaceID, policyKey string, principal lifecycleaccess.Principal, now time.Time) (lifecyclecontract.CleanupPreview, error) {
	filter, err := lifecycleWorkspaceDataScope(ctx, principal, workspaceID, lifecyclesdk.ActionLifecycleCleanupPreview)
	if err != nil {
		return lifecyclecontract.CleanupPreview{}, err
	}
	policyVersion, executor, err := s.policyExecutor(ctx, workspaceID, policyKey, filter)
	if err != nil {
		return lifecyclecontract.CleanupPreview{}, err
	}
	externalPolicy, err := convertValue[sdkmodel.PolicyVersion](policyVersion)
	if err != nil {
		return lifecyclecontract.CleanupPreview{}, err
	}
	return executor.Preview(ctx, workspaceID, externalPolicy, now)
}

func (s *LifecycleApplicationService) CreateCleanupJob(ctx context.Context, job lifecyclemodel.CleanupJob, principal lifecycleaccess.Principal) (lifecyclemodel.CleanupJob, error) {
	submission, _ := ctx.Value(cleanupSubmissionKey{}).(cleanupSubmission)
	permission := lifecyclesdk.ActionLifecycleCleanupJobsCreate
	if submission.auditOnly {
		permission = ActionLifecycleAuditCleanupJobsCreate
	}
	filter, err := lifecycleCreationDataScope(ctx, principal, job.WorkspaceID, permission)
	if err != nil {
		return lifecyclemodel.CleanupJob{}, err
	}
	job.PolicyKey, job.Reason = strings.TrimSpace(job.PolicyKey), strings.TrimSpace(job.Reason)
	if submission.auditOnly && job.PolicyKey != auditCleanupPolicyKey {
		return lifecyclemodel.CleanupJob{}, lifecycleBadRequest(fmt.Errorf("audit cleanup requires policy %q", auditCleanupPolicyKey))
	}
	job.RequestedBy, job.OwnerOrgID = principal.UserID, filter.SubjectOrgID
	key := submission.key
	if key != "" {
		job.JobID, err = entityid.Derive("cleanup", permission, job.WorkspaceID, job.RequestedBy, key)
	} else {
		job.JobID, err = entityid.New("cleanup")
	}
	if err != nil {
		return lifecyclemodel.CleanupJob{}, err
	}
	if key != "" {
		if stored, found, err := s.replayCleanupSubmission(ctx, job); found || err != nil {
			return stored, err
		}
	}
	// The exact create grant scopes the new cleanup job, whose requester and
	// organization are server-owned below. The referenced policy is an internal
	// prerequisite, not a cleanup-job record selected by the caller.
	policyVersion, executor, err := s.policyExecutor(ctx, job.WorkspaceID, job.PolicyKey, lifecyclepersistence.UnrestrictedDataScopeFilter())
	if err != nil {
		return lifecyclemodel.CleanupJob{}, err
	}
	job.PolicyVersion = policyVersion.Policy.Version
	if job.Status == "" {
		job.Status = lifecyclemodel.CleanupStatusPending
	}
	if job.CreatedAt.IsZero() {
		job.CreatedAt = time.Now().UTC()
	}
	job.UpdatedAt = job.CreatedAt
	externalPolicy, err := convertValue[sdkmodel.PolicyVersion](policyVersion)
	if err != nil {
		return lifecyclemodel.CleanupJob{}, err
	}
	preview, err := executor.Preview(ctx, job.WorkspaceID, externalPolicy, job.CreatedAt)
	if err != nil {
		return lifecyclemodel.CleanupJob{}, err
	}
	job.EstimatedRows, job.EstimatedBytes, job.OldestEligible = preview.Rows, preview.Bytes, preview.OldestEligible
	if err := lifecyclepolicy.ValidateCleanupJob(job); err != nil {
		return lifecyclemodel.CleanupJob{}, err
	}
	producerContext, producerSpan := monitoringmodel.StartCleanupProducerSpan(ctx, job.JobID)
	traceOutcome := "enqueued"
	var traceErr error
	defer func() { monitoringmodel.FinishCleanupSpan(producerSpan, traceOutcome, traceErr) }()
	var enqueueErr error
	err = s.withinTransaction(producerContext, func(transactionContext context.Context) error {
		enqueueErr = s.cleanupJobs.SaveCleanupJob(transactionContext, job)
		if enqueueErr != nil {
			return enqueueErr
		}
		stored, found, err := s.cleanupJobs.GetCleanupJob(transactionContext, job.WorkspaceID, job.JobID)
		if err != nil {
			return fmt.Errorf("reload created cleanup job: %w", err)
		}
		if !found {
			return fmt.Errorf("reload created cleanup job: not found")
		}
		job = stored
		return s.audit(transactionContext, job.WorkspaceID, "lifecycle.cleanup.created", principal.UserID, job.JobID, job.PolicyKey, job)
	})
	if enqueueErr != nil && key != "" {
		// The unique job ID arbitrates concurrent posts. Read the committed job
		// after the losing transaction rolls back, including on PostgreSQL.
		if stored, found, lookupErr := s.replayCleanupSubmission(ctx, job); found {
			traceOutcome, traceErr = "deduplicated", lookupErr
			return stored, lookupErr
		}
	}
	traceErr = err
	return job, err
}

func (s *LifecycleApplicationService) InspectCleanupJob(ctx context.Context, workspaceID, jobID string, principal lifecycleaccess.Principal) (lifecyclemodel.CleanupJob, error) {
	if err := lifecycleAuthorizeSystem(principal); err != nil {
		return lifecyclemodel.CleanupJob{}, err
	}
	job, found, err := s.cleanupJobs.GetCleanupJob(ctx, strings.TrimSpace(workspaceID), strings.TrimSpace(jobID))
	if err != nil {
		return lifecyclemodel.CleanupJob{}, err
	}
	if !found {
		return lifecyclemodel.CleanupJob{}, lifecycleNotFound(fmt.Errorf("cleanup job not found"))
	}
	return job, nil
}

func (s *LifecycleApplicationService) ProcessCleanupJob(ctx context.Context, workspaceID, jobID, leaseOwner string, leaseTTL time.Duration, batchSize int, now time.Time, principal lifecycleaccess.Principal) (processed lifecyclemodel.CleanupJob, returnErr error) {
	if err := lifecycleAuthorizeSystem(principal); err != nil {
		return lifecyclemodel.CleanupJob{}, err
	}
	if batchSize <= 0 || batchSize > 1000 {
		batchSize = 100
	}
	claimed, acquired, err := s.cleanupJobs.ClaimCleanupJob(ctx, workspaceID, jobID, leaseOwner, leaseTTL, now)
	if err != nil || !acquired {
		return claimed, err
	}
	ctx, span := startLifecycleCleanupTrace(ctx, s.cleanupJobs, claimed)
	defer func() {
		outcome := string(processed.Status)
		if outcome == "" {
			outcome = string(claimed.Status)
		}
		monitoringmodel.FinishCleanupSpan(span, outcome, returnErr)
	}()
	policyVersion, executor, err := s.policyExecutor(ctx, workspaceID, claimed.PolicyKey, lifecyclepersistence.UnrestrictedDataScopeFilter())
	if err != nil {
		return s.failCleanup(ctx, claimed, err, now)
	}
	holds, err := s.legalHolds.ActiveLegalHolds(ctx, lifecyclemodel.ResourceTarget{WorkspaceID: workspaceID, Owner: policyVersion.Policy.Owner, ResourceID: "*"}, now)
	if err != nil {
		return s.failCleanup(ctx, claimed, err, now)
	}
	externalJob, err := convertValue[sdkmodel.CleanupJob](claimed)
	if err != nil {
		return s.failCleanup(ctx, claimed, err, now)
	}
	externalPolicy, err := convertValue[sdkmodel.PolicyVersion](policyVersion)
	if err != nil {
		return s.failCleanup(ctx, claimed, err, now)
	}
	externalHolds, err := convertValue[[]sdkmodel.LegalHold](holds)
	if err != nil {
		return s.failCleanup(ctx, claimed, err, now)
	}
	externalResult, err := executor.ProcessBatch(ctx, externalJob, externalPolicy, externalHolds, batchSize)
	if err != nil {
		return s.failCleanup(ctx, claimed, err, now)
	}
	result, err := convertValue[lifecyclemodel.CleanupBatchResult](externalResult)
	if err != nil {
		return s.failCleanup(ctx, claimed, err, now)
	}
	claimed.Checkpoint = result.Checkpoint
	claimed.Scanned += result.Scanned
	claimed.Archived += result.Archived
	claimed.Purged += result.Purged
	claimed.Skipped += result.Skipped
	claimed.Failed += result.Failed
	claimed.OldestEligible = result.OldestEligible
	claimed.UpdatedAt = now
	claimed.LeaseOwner, claimed.LeaseExpiresAt = "", time.Time{}
	if result.Done || claimed.DryRun {
		claimed.Status = lifecyclemodel.CleanupStatusSucceeded
	} else {
		claimed.Status = lifecyclemodel.CleanupStatusPending
	}
	err = s.withinTransaction(ctx, func(transactionContext context.Context) error {
		if err := s.cleanupJobs.UpdateCleanupJob(transactionContext, claimed); err != nil {
			return err
		}
		if claimed.Status != lifecyclemodel.CleanupStatusSucceeded {
			return nil
		}
		return s.audit(transactionContext, workspaceID, "lifecycle.cleanup.succeeded", principal.UserID, claimed.JobID, claimed.PolicyKey, claimed)
	})
	return claimed, err
}

func (s *LifecycleApplicationService) CreateSubjectRequest(ctx context.Context, request lifecyclemodel.SubjectRequest, principal lifecycleaccess.Principal) (lifecyclemodel.SubjectRequest, error) {
	filter, err := lifecycleCreationDataScope(ctx, principal, request.WorkspaceID, lifecyclesdk.ActionLifecycleSubjectRequestsCreate)
	if err != nil {
		return lifecyclemodel.SubjectRequest{}, err
	}
	request.RequestID, err = entityid.New("subreq")
	if err != nil {
		return lifecyclemodel.SubjectRequest{}, err
	}
	request.RequestedBy, request.OwnerOrgID, request.Status = principal.UserID, filter.SubjectOrgID, lifecyclemodel.SubjectRequestPendingVerification
	request.CreatedAt, request.UpdatedAt = time.Now().UTC(), time.Now().UTC()
	if request.Kind != lifecyclemodel.SubjectRequestExport && request.Kind != lifecyclemodel.SubjectRequestErase {
		return lifecyclemodel.SubjectRequest{}, lifecycleBadRequest(fmt.Errorf("unsupported subject request kind"))
	}
	if request.SubjectID == "" || request.SubjectType == "" || request.Reason == "" {
		return lifecyclemodel.SubjectRequest{}, lifecycleBadRequest(fmt.Errorf("subject identity and reason are required"))
	}
	err = s.withinTransaction(ctx, func(transactionContext context.Context) error {
		if err := s.subjectRequests.SaveSubjectRequest(transactionContext, request); err != nil {
			return err
		}
		stored, found, err := s.subjectRequests.GetSubjectRequest(transactionContext, request.WorkspaceID, request.RequestID, filter)
		if err != nil {
			return fmt.Errorf("reload created subject request: %w", err)
		}
		if !found {
			return fmt.Errorf("reload created subject request: not found")
		}
		request = stored
		return s.audit(transactionContext, request.WorkspaceID, "lifecycle.subject.requested", principal.UserID, request.RequestID, "", request)
	})
	return request, err
}

func (s *LifecycleApplicationService) VerifySubjectRequest(ctx context.Context, workspaceID, requestID, secondFactor string, principal lifecycleaccess.Principal) (lifecyclemodel.SubjectRequest, error) {
	filter, err := lifecycleWorkspaceDataScope(ctx, principal, workspaceID, lifecyclesdk.ActionLifecycleSubjectRequestsVerify)
	if err != nil {
		return lifecyclemodel.SubjectRequest{}, err
	}
	request, err := s.subjectRequest(ctx, workspaceID, requestID, filter)
	if err != nil {
		return lifecyclemodel.SubjectRequest{}, err
	}
	if s.resolver == nil {
		return lifecyclemodel.SubjectRequest{}, lifecycleUnavailable(fmt.Errorf("subject resolver unavailable"))
	}
	resolved, err := s.resolver.ResolveSubject(ctx, workspaceID, request.SubjectType, request.SubjectID)
	if err != nil {
		return lifecyclemodel.SubjectRequest{}, err
	}
	next := request
	next.Status, next.ResolvedIdentity, next.VerifiedBy, next.SecondFactorRef, next.UpdatedAt = lifecyclemodel.SubjectRequestVerified, resolved, principal.UserID, strings.TrimSpace(secondFactor), time.Now().UTC()
	return s.transitionSubject(ctx, request, next, principal.UserID, "lifecycle.subject.verified", filter)
}

func (s *LifecycleApplicationService) PreviewSubjectRequest(ctx context.Context, workspaceID, requestID string, principal lifecycleaccess.Principal) (lifecyclemodel.SubjectRequest, error) {
	filter, err := lifecycleWorkspaceDataScope(ctx, principal, workspaceID, lifecyclesdk.ActionLifecycleSubjectRequestsPreview)
	if err != nil {
		return lifecyclemodel.SubjectRequest{}, err
	}
	// Workspace is established by the authenticated Lifecycle data scope.
	ctx = requestcontext.WithWorkspaceID(ctx, workspaceID)
	request, err := s.subjectRequest(ctx, workspaceID, requestID, filter)
	if err != nil {
		return lifecyclemodel.SubjectRequest{}, err
	}
	preview := map[string]json.RawMessage{}
	for _, handler := range s.subjectHandlers {
		payload, handlerErr := handler.PreviewSubject(ctx, workspaceID, request.ResolvedIdentity)
		if handlerErr != nil {
			return lifecyclemodel.SubjectRequest{}, handlerErr
		}
		preview[handler.Owner(ctx)] = payload
	}
	raw, _ := json.Marshal(preview)
	next := request
	next.Status, next.ImpactPreview, next.UpdatedAt = lifecyclemodel.SubjectRequestPreviewed, raw, time.Now().UTC()
	return s.transitionSubject(ctx, request, next, principal.UserID, "lifecycle.subject.previewed", filter)
}

func (s *LifecycleApplicationService) ApproveSubjectRequest(ctx context.Context, workspaceID, requestID string, principal lifecycleaccess.Principal) (lifecyclemodel.SubjectRequest, error) {
	filter, err := lifecycleWorkspaceDataScope(ctx, principal, workspaceID, lifecyclesdk.ActionLifecycleSubjectRequestsApprove)
	if err != nil {
		return lifecyclemodel.SubjectRequest{}, err
	}
	request, err := s.subjectRequest(ctx, workspaceID, requestID, filter)
	if err != nil {
		return lifecyclemodel.SubjectRequest{}, err
	}
	next := request
	next.Status, next.ApprovedBy, next.UpdatedAt = lifecyclemodel.SubjectRequestApproved, principal.UserID, time.Now().UTC()
	return s.transitionSubject(ctx, request, next, principal.UserID, "lifecycle.subject.approved", filter)
}

func (s *LifecycleApplicationService) ExecuteSubjectRequest(ctx context.Context, workspaceID, requestID string, principal lifecycleaccess.Principal) (lifecyclemodel.SubjectRequest, error) {
	filter, err := lifecycleWorkspaceOrSystemDataScope(ctx, principal, workspaceID, lifecyclesdk.ActionLifecycleSubjectRequestsExecute)
	if err != nil {
		return lifecyclemodel.SubjectRequest{}, err
	}
	// Workspace is established by the authenticated Lifecycle data scope.
	ctx = requestcontext.WithWorkspaceID(ctx, workspaceID)
	request, err := s.subjectRequest(ctx, workspaceID, requestID, filter)
	if err != nil {
		return lifecyclemodel.SubjectRequest{}, err
	}
	executing := request
	executing.Status, executing.UpdatedAt = lifecyclemodel.SubjectRequestExecuting, time.Now().UTC()
	executing.ExecutionAttempt++
	executing.ExecutionLeaseEnd = executing.UpdatedAt.Add(5 * time.Minute)
	executing.LastError = ""
	if executing, err = s.transitionSubject(ctx, request, executing, principal.UserID, "lifecycle.subject.executing", filter); err != nil {
		return lifecyclemodel.SubjectRequest{}, err
	}
	result := map[string]json.RawMessage{}
	steps, err := s.subjectRequests.ListSubjectExecutionSteps(ctx, workspaceID, executing.RequestID)
	completedSteps := make(map[string]json.RawMessage, len(steps))
	for _, step := range steps {
		completedSteps[subjectExecutionStepKey(step.Owner, step.Operation)] = append(json.RawMessage(nil), step.Payload...)
	}
	var holds []lifecyclemodel.LegalHold
	if err == nil {
		holds, err = s.legalHolds.ActiveLegalHolds(ctx, lifecyclemodel.ResourceTarget{WorkspaceID: workspaceID, Owner: "", ResourceType: "data_subject", ResourceID: executing.ResolvedIdentity}, executing.UpdatedAt)
	}
	if err == nil && executing.Kind == lifecyclemodel.SubjectRequestErase && len(holds) > 0 {
		err = lifecycleLegalHoldActive(fmt.Errorf("subject erasure blocked by legal hold"))
	}
	// Freeze every external-cleanup plan before the first owner mutation.
	// Persisting per-owner plans here preserves file pointers even if business
	// data is erased and the process stops before the owner receipt is saved.
	if err == nil && executing.Kind == lifecyclemodel.SubjectRequestErase {
		for _, handler := range s.subjectHandlers {
			planner, prepared := handler.(lifecyclecontract.PreparedSubjectErasureHandler)
			if !prepared {
				continue
			}
			owner := strings.TrimSpace(handler.Owner(ctx))
			key := subjectExecutionStepKey(owner, "erase_plan")
			if _, found := completedSteps[key]; found {
				continue
			}
			var plan json.RawMessage
			plan, err = planner.PrepareSubjectErasure(ctx, executing.RequestID, workspaceID, executing.ResolvedIdentity)
			if err != nil {
				break
			}
			if !json.Valid(plan) {
				err = lifecycleBadRequest(fmt.Errorf("subject owner %s returned an invalid erasure plan", owner))
				break
			}
			if err = s.saveSubjectExecutionStep(ctx, executing, owner, "erase_plan", plan, time.Now().UTC()); err != nil {
				break
			}
			completedSteps[key] = append(json.RawMessage(nil), plan...)
		}
	}
	if err == nil && executing.Kind == lifecyclemodel.SubjectRequestErase && s.externalErasure != nil {
		stepKey := subjectExecutionStepKey("external_erasure", "erase")
		var values []lifecyclemodel.ExternalErasure
		if payload, found := completedSteps[stepKey]; found {
			err = json.Unmarshal(payload, &values)
		} else {
			externalRequest, conversionErr := convertValue[sdkmodel.SubjectRequest](executing)
			if conversionErr != nil {
				err = conversionErr
			} else {
				external, externalErr := s.externalErasure.RequestExternalErasure(ctx, externalRequest)
				if externalErr != nil {
					err = externalErr
				} else if values, conversionErr = convertValue[[]lifecyclemodel.ExternalErasure](external); conversionErr != nil {
					err = conversionErr
				}
			}
		}
		if err == nil {
			for index := range values {
				values[index].WorkspaceID, values[index].ParentRequestID = workspaceID, executing.RequestID
				if values[index].RequestID == "" {
					values[index].RequestID, err = entityid.New("subreq")
					if err != nil {
						break
					}
				}
			}
			if err != nil {
				return lifecyclemodel.SubjectRequest{}, err
			}
			payload, marshalErr := json.Marshal(values)
			if marshalErr != nil {
				err = marshalErr
			} else {
				err = s.withinTransaction(ctx, func(transactionContext context.Context) error {
					if err := s.subjectRequests.SaveExternalErasures(transactionContext, values); err != nil {
						return err
					}
					return s.saveSubjectExecutionStep(transactionContext, executing, "external_erasure", "erase", payload, time.Now().UTC())
				})
			}
		}
	}
	if err == nil {
		for _, handler := range s.subjectHandlers {
			owner, operation := strings.TrimSpace(handler.Owner(ctx)), string(executing.Kind)
			var payload json.RawMessage
			if previous, found := completedSteps[subjectExecutionStepKey(owner, operation)]; found {
				payload = append(json.RawMessage(nil), previous...)
			} else if executing.Kind == lifecyclemodel.SubjectRequestExport {
				payload, err = handler.ExportSubjectForRequest(ctx, executing.RequestID, workspaceID, executing.ResolvedIdentity)
			} else {
				externalHolds, conversionErr := convertValue[[]sdkmodel.LegalHold](holds)
				if conversionErr != nil {
					err = conversionErr
					break
				}
				if planner, prepared := handler.(lifecyclecontract.PreparedSubjectErasureHandler); prepared {
					payload, err = planner.ErasePreparedSubject(ctx, executing.RequestID, workspaceID, executing.ResolvedIdentity, completedSteps[subjectExecutionStepKey(owner, "erase_plan")], externalHolds)
				} else {
					payload, err = handler.EraseSubjectForRequest(ctx, executing.RequestID, workspaceID, executing.ResolvedIdentity, externalHolds)
				}
			}
			if err != nil {
				break
			}
			if _, found := completedSteps[subjectExecutionStepKey(owner, operation)]; !found {
				err = s.saveSubjectExecutionStep(ctx, executing, owner, operation, payload, time.Now().UTC())
				if err != nil {
					break
				}
			}
			result[owner] = payload
		}
	}
	completed := executing
	completed.UpdatedAt = time.Now().UTC()
	completed.ExecutionLeaseEnd = time.Time{}
	if err != nil {
		completed.Status, completed.LastError = lifecyclemodel.SubjectRequestFailed, err.Error()
		return s.transitionSubject(ctx, executing, completed, principal.UserID, "lifecycle.subject.failed", filter)
	}
	raw, _ := json.Marshal(result)
	if completed.Kind == lifecyclemodel.SubjectRequestExport {
		if s.artifacts == nil {
			err = lifecycleUnavailable(fmt.Errorf("subject artifact store unavailable"))
		} else {
			var stored lifecyclecontract.SubjectExportReference
			stored, err = s.artifacts.PutSubjectExport(ctx, lifecyclecontract.SubjectExportWrite{
				WorkspaceID: workspaceID, RequestID: completed.RequestID, ResolvedIdentity: completed.ResolvedIdentity,
				CreatedBy: completed.RequestedBy, OwnerOrgID: completed.OwnerOrgID, Payload: raw,
				ExpiresAt: completed.UpdatedAt.Add(24 * time.Hour),
			})
			completed.ResultReference, completed.DownloadExpiresAt = stored.ArtifactID, stored.ExpiresAt
		}
	} else {
		completed.ResultReference = "erase-evidence:" + completed.RequestID
		completed.Reason = "[erased]"
		completed.SecondFactorRef = ""
		completed.ImpactPreview = nil
		completed.SubjectID = completed.ResolvedIdentity
		completed.BackupPending = true
	}
	if err != nil {
		completed.Status, completed.LastError = lifecyclemodel.SubjectRequestFailed, err.Error()
		return s.transitionSubject(ctx, executing, completed, principal.UserID, "lifecycle.subject.failed", filter)
	}
	completed.Status = lifecyclemodel.SubjectRequestSucceeded
	if completed.Kind == lifecyclemodel.SubjectRequestErase {
		return s.transitionSubject(ctx, executing, completed, principal.UserID, "lifecycle.subject.succeeded", filter)
	}
	return s.transitionSubject(ctx, executing, completed, principal.UserID, "lifecycle.subject.succeeded", filter)
}
