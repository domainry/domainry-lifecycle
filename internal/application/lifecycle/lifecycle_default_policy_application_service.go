package lifecycle

import (
	"context"
	"fmt"
	"time"

	"github.com/domainry/domainry-foundation/requestcontext"
	lifecycleaccess "github.com/domainry/domainry-lifecycle-sdk/access"
	lifecyclepersistence "github.com/domainry/domainry-lifecycle/internal/domain/lifecycle/repository"
	lifecyclepolicy "github.com/domainry/domainry-lifecycle/internal/domain/lifecycle/service"
)

func (s *LifecycleApplicationService) InstallDefaultPolicies(ctx context.Context, tenantID string, principal lifecycleaccess.Principal, now time.Time) error {
	if s == nil || s.policies == nil {
		return lifecycleUnavailable(fmt.Errorf("lifecycle repository unavailable"))
	}
	if err := lifecycleAuthorizeSystem(principal); err != nil {
		return err
	}
	if err := lifecycleaccess.ValidateTenantID(tenantID); err != nil {
		return err
	}
	ctx = requestcontext.WithTenantID(ctx, tenantID)
	return s.withinTransaction(ctx, func(transactionContext context.Context) error {
		for _, version := range lifecyclepolicy.DefaultPolicyCatalog(tenantID, principal.UserID, now) {
			if _, found, err := s.policies.LatestPolicy(transactionContext, tenantID, version.Policy.Key, lifecyclepersistence.UnrestrictedDataScopeFilter()); err != nil {
				return err
			} else if found {
				continue
			}
			if err := s.policies.SavePolicy(transactionContext, version); err != nil {
				return err
			}
		}
		return s.audit(transactionContext, tenantID, "lifecycle.policy.defaults_installed", principal.UserID, tenantID, "", map[string]any{"tenant_id": tenantID})
	})
}
