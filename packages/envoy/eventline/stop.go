package eventline

import "time"

// exitAfterLines is how much of a runtime's grace a stop keeps after the Log's drain gives up:
// half a second, for the process to exit before the runtime kills it.
const exitAfterLines = 500 * time.Millisecond

// StopBefore stops the Log as StopBy does, before the runtime's kill: the drain gives up
// exitAfterLines before kill, so the exit still comes before the kill. A zero kill, for an exit no
// signal began, gives the drain drainWait from now, as Stop does.
func StopBefore(kill time.Time) {
	if kill.IsZero() {
		Stop()
		return
	}
	StopBy(kill.Add(-exitAfterLines))
}
