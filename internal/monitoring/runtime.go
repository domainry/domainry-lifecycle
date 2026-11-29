package monitoring

import (
	"sync"
	"time"

	"github.com/domainry/domainry-lifecycle/internal/monitoringmodel"
)

const workerFreshness = 11 * time.Minute

type RuntimeState struct {
	mu         sync.Mutex
	configured bool
	inFlight   bool
	lastTick   time.Time
}

func NewRuntimeState() *RuntimeState { return &RuntimeState{} }

func (state *RuntimeState) SetWorkerConfigured(configured bool) {
	if state == nil {
		return
	}
	state.mu.Lock()
	state.configured = configured
	state.mu.Unlock()
}

func (state *RuntimeState) BeginWorkerTick(now time.Time) {
	if state == nil {
		return
	}
	state.mu.Lock()
	state.configured, state.inFlight, state.lastTick = true, true, now.UTC()
	state.mu.Unlock()
}

func (state *RuntimeState) EndWorkerTick(now time.Time) {
	if state == nil {
		return
	}
	state.mu.Lock()
	state.inFlight, state.lastTick = false, now.UTC()
	state.mu.Unlock()
}

func (state *RuntimeState) Snapshot(now time.Time) monitoringmodel.RuntimeSnapshot {
	if state == nil {
		return monitoringmodel.RuntimeSnapshot{}
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return monitoringmodel.RuntimeSnapshot{
		WorkerConfigured: state.configured,
		WorkerFresh:      !state.lastTick.IsZero() && now.UTC().Sub(state.lastTick) <= workerFreshness,
		WorkerInFlight:   state.inFlight,
		WorkerSlots:      1,
	}
}
