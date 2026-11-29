package monitoringmodel

import "time"

const ObservationWindow = 5 * time.Minute

type PersistenceSnapshot struct {
	Pending          int64
	Paused           int64
	Failed           int64
	Expired          int64
	Live             int64
	OldestRecoveryAt time.Time
	Arrivals         int64
	Completions      int64
	TerminalTotal    int64
	TerminalGood     int64
	TerminalBad      int64
	ActiveLegalHolds int64
}

type RuntimeSnapshot struct {
	WorkerConfigured bool
	WorkerFresh      bool
	WorkerInFlight   bool
	WorkerSlots      int64
}
