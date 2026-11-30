package monitoring

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/domainry/domainry-lifecycle/internal/monitoringmodel"
	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
	monitoringmodulehost "github.com/domainry/domainry-monitoring-sdk/modulehost"
)

const (
	ownerLifecycle             = "lifecycle"
	capacityLegalHolds         = "lifecycle.legal_holds"
	capacityWorkerSlots        = "lifecycle.worker_slots"
	queueCleanup               = "lifecycle.cleanup"
	sloCleanupCompletion       = "lifecycle.cleanup_completion"
	freshnessSeconds     int64 = 30
)

type PersistenceSource interface {
	LifecycleMonitoringSnapshot(context.Context, time.Time) (monitoringmodel.PersistenceSnapshot, error)
}

type TraceDetailSource interface {
	LifecycleTraceDetail(context.Context, monitoringcontract.TraceDetailRequest, monitoringcontract.TraceDetailPrincipal) (monitoringcontract.TraceDetail, error)
}

type Sources struct {
	Persistence PersistenceSource
	Runtime     func() monitoringmodel.RuntimeSnapshot
}

type Provider struct {
	sources    Sources
	descriptor monitoringcontract.OwnerDescriptor
	now        func() time.Time
}

func NewProvider(sources Sources) (*Provider, error) {
	if sources.Persistence == nil {
		return nil, fmt.Errorf("Lifecycle monitoring persistence source is required")
	}
	descriptor := monitoringcontract.SealOwnerDescriptor(monitoringcontract.OwnerDescriptor{
		Owner: ownerLifecycle, Module: ownerLifecycle, Service: "domainry-lifecycle", Topology: "module", FreshnessSeconds: freshnessSeconds,
		CapacityKeys: []string{capacityLegalHolds, capacityWorkerSlots}, QueueKeys: []string{queueCleanup}, SLOKeys: []string{sloCleanupCompletion},
	})
	return &Provider{sources: sources, descriptor: descriptor, now: func() time.Time { return time.Now().UTC() }}, nil
}

func (provider *Provider) Descriptor() monitoringcontract.OwnerDescriptor { return provider.descriptor }

func (provider *Provider) ResolveTraceDetail(ctx context.Context, request monitoringcontract.TraceDetailRequest, principal monitoringcontract.TraceDetailPrincipal) (monitoringcontract.TraceDetail, error) {
	if err := request.Validate(); err != nil || request.Owner != ownerLifecycle {
		return monitoringcontract.TraceDetail{}, monitoringcontract.NewTraceDetailError(monitoringcontract.TraceDetailErrorInvalid, err)
	}
	if err := principal.Validate(); err != nil {
		return monitoringcontract.TraceDetail{}, monitoringcontract.NewTraceDetailError(monitoringcontract.TraceDetailErrorDenied, err)
	}
	source, ok := provider.sources.Persistence.(TraceDetailSource)
	if !ok || source == nil {
		return monitoringcontract.TraceDetail{}, monitoringcontract.NewTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, nil)
	}
	detail, err := source.LifecycleTraceDetail(ctx, request, principal)
	if err != nil {
		return monitoringcontract.TraceDetail{}, err
	}
	if err := detail.ValidateFor(request); err != nil {
		return monitoringcontract.TraceDetail{}, monitoringcontract.NewTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	return detail, nil
}

func (provider *Provider) Observe(ctx context.Context) (monitoringcontract.OwnerObservation, error) {
	observedAt := provider.now().UTC()
	persistence, err := provider.sources.Persistence.LifecycleMonitoringSnapshot(ctx, observedAt)
	if err != nil {
		return monitoringcontract.OwnerObservation{}, err
	}
	runtime := monitoringmodel.RuntimeSnapshot{}
	if provider.sources.Runtime != nil {
		runtime = provider.sources.Runtime()
	}
	observation := monitoringcontract.OwnerObservation{
		Descriptor: provider.descriptor, ObservedAt: observedAt,
		Capacities: []monitoringcontract.CapacityObservation{legalHoldCapacity(persistence, observedAt), workerCapacity(runtime, observedAt)},
		Queues:     []monitoringcontract.QueueObservation{cleanupQueue(persistence, observedAt)},
		SLOInputs:  []monitoringcontract.SLOInput{cleanupCompletionSLO(persistence, observedAt)},
	}
	observation.Status = lifecycleStatus(observation)
	return observation.Normalize(), nil
}

func legalHoldCapacity(snapshot monitoringmodel.PersistenceSnapshot, observedAt time.Time) monitoringcontract.CapacityObservation {
	return monitoringcontract.CapacityObservation{
		Key: capacityLegalHolds, Owner: ownerLifecycle, ResourceKind: "governance",
		Meta:    monitoringcontract.AvailableMeta(observedAt, "lifecycle_active_legal_holds", "holds", 0),
		Current: monitoringcontract.Number(float64(snapshot.ActiveLegalHolds)), State: monitoringcontract.CapacityStateNormal,
		ThresholdProfile: "lifecycle.legal_holds",
	}
}

func workerCapacity(runtime monitoringmodel.RuntimeSnapshot, observedAt time.Time) monitoringcontract.CapacityObservation {
	if !runtime.WorkerConfigured {
		return monitoringcontract.CapacityObservation{Key: capacityWorkerSlots, Owner: ownerLifecycle, ResourceKind: "concurrency", Meta: monitoringcontract.NotConfiguredMeta("lifecycle_cleanup_worker", "workers"), State: monitoringcontract.CapacityStateUnknown, ThresholdProfile: "lifecycle.worker_slots"}
	}
	if !runtime.WorkerFresh {
		return monitoringcontract.CapacityObservation{Key: capacityWorkerSlots, Owner: ownerLifecycle, ResourceKind: "concurrency", Meta: monitoringcontract.UnknownMeta("lifecycle_cleanup_worker", "workers", "lifecycle_worker_tick_stale"), State: monitoringcontract.CapacityStateUnknown, ThresholdProfile: "lifecycle.worker_slots"}
	}
	current := float64(0)
	if runtime.WorkerInFlight {
		current = 1
	}
	state := monitoringcontract.CapacityStateNormal
	if current >= float64(runtime.WorkerSlots) {
		state = monitoringcontract.CapacityStateExhausted
	}
	return monitoringcontract.CapacityObservation{Key: capacityWorkerSlots, Owner: ownerLifecycle, ResourceKind: "concurrency", Meta: monitoringcontract.AvailableMeta(observedAt, "lifecycle_worker_tick", "workers", 0), Current: monitoringcontract.Number(current), ConfiguredLimit: monitoringcontract.Number(float64(runtime.WorkerSlots)), State: state, ThresholdProfile: "lifecycle.worker_slots"}
}

func cleanupQueue(snapshot monitoringmodel.PersistenceSnapshot, observedAt time.Time) monitoringcontract.QueueObservation {
	depth := snapshot.Pending + snapshot.Paused + snapshot.Failed + snapshot.Expired
	windowSeconds := monitoringmodel.ObservationWindow.Seconds()
	arrivalRate := float64(snapshot.Arrivals) / windowSeconds
	completionRate := float64(snapshot.Completions) / windowSeconds
	state := monitoringcontract.QueueStateStable
	switch {
	case snapshot.Failed+snapshot.Expired > 0:
		state = monitoringcontract.QueueStateNotConverging
	case depth > 0 && arrivalRate > completionRate:
		state = monitoringcontract.QueueStateGrowing
	case depth > 0 && completionRate > arrivalRate:
		state = monitoringcontract.QueueStateConverging
	}
	out := monitoringcontract.QueueObservation{Key: queueCleanup, Owner: ownerLifecycle, Meta: monitoringcontract.AvailableMeta(observedAt, "lifecycle_cleanup_jobs", "jobs", int64(windowSeconds)), Depth: monitoringcontract.Number(float64(depth)), ArrivalRate: monitoringcontract.Number(arrivalRate), CompletionRate: monitoringcontract.Number(completionRate), CapacityKey: capacityWorkerSlots, State: state}
	if !snapshot.OldestRecoveryAt.IsZero() {
		out.OldestAgeSeconds = monitoringcontract.Number(math.Max(observedAt.Sub(snapshot.OldestRecoveryAt).Seconds(), 0))
	}
	if depth > 0 && completionRate > arrivalRate {
		out.DrainETASeconds = monitoringcontract.Number(float64(depth) / (completionRate - arrivalRate))
	}
	return out
}

func cleanupCompletionSLO(snapshot monitoringmodel.PersistenceSnapshot, observedAt time.Time) monitoringcontract.SLOInput {
	return monitoringcontract.SLOInput{Key: sloCleanupCompletion, Owner: ownerLifecycle, Meta: monitoringcontract.AvailableMeta(observedAt, "lifecycle_cleanup_terminal_states", "jobs", int64(monitoringmodel.ObservationWindow.Seconds())), Objective: monitoringcontract.Number(.99), Total: monitoringcontract.Number(float64(snapshot.TerminalTotal)), Good: monitoringcontract.Number(float64(snapshot.TerminalGood)), Bad: monitoringcontract.Number(float64(snapshot.TerminalBad))}
}

func lifecycleStatus(observation monitoringcontract.OwnerObservation) monitoringcontract.OwnerStatus {
	for _, capacity := range observation.Capacities {
		if capacity.Key == capacityWorkerSlots && (capacity.State == monitoringcontract.CapacityStateUnknown || capacity.State == monitoringcontract.CapacityStateExhausted) {
			return monitoringcontract.OwnerStatusDegraded
		}
	}
	for _, queue := range observation.Queues {
		if queue.State == monitoringcontract.QueueStateGrowing || queue.State == monitoringcontract.QueueStateNotConverging {
			return monitoringcontract.OwnerStatusDegraded
		}
	}
	for _, slo := range observation.SLOInputs {
		if slo.Total != nil && slo.Bad != nil && *slo.Total > 0 && *slo.Bad / *slo.Total > .01 {
			return monitoringcontract.OwnerStatusDegraded
		}
	}
	return monitoringcontract.OwnerStatusHealthy
}

var _ monitoringmodulehost.Provider = (*Provider)(nil)
var _ monitoringmodulehost.TraceDetailResolver = (*Provider)(nil)
