package claim

import "time"

type SessionWork int

const (
	WorkUnreported SessionWork = iota
	WorkRunning
	WorkSettled
)

func ReadSessionWork(reportedAt time.Time, background bool) SessionWork {
	switch {
	case reportedAt.IsZero():
		return WorkUnreported
	case background:
		return WorkRunning
	default:
		return WorkSettled
	}
}
