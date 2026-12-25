package main

var (
	// err is the restart's consumer call error: nil for a call that succeeded.
	relayRestartUnlockedHook func(sessionID string, at uint64, err error)
	relayAppliedHook         func(sessionID string, notice relayNotice)
)
