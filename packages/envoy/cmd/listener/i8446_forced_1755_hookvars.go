package main

var (
	// err is nil only for a restart that succeeded: its consumer call and its settle both.
	relayRestartUnlockedHook func(sessionID string, at uint64, err error)
	relayAppliedHook         func(sessionID string, notice relayNotice)
)
