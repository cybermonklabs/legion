package claim

import "time"

type SessionWork int

const (
	WorkUnreported SessionWork = iota
	WorkRunning
	WorkSettled
)

func ReadSessionWork(reportedAt, lastTurn time.Time, background bool) SessionWork {
	switch {
	case reportedAt.IsZero() || reportedAt.Before(lastTurn):
		return WorkUnreported
	case background:
		return WorkRunning
	default:
		return WorkSettled
	}
}
