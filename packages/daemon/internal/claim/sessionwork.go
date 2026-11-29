package claim

import "time"

// SessionWork is what one activity report of a session says about the session's own background
// work, read against a moment: the newest moment a turn of the session is known to have been
// under way. A report read before that moment has said nothing about the turn under way then, so
// it reads as no report at all. What a caller does with a session that has no report is the
// caller's own rule, and ReadSessionWork lists each.
type SessionWork int

const (
	// WorkUnreported is the zero value: the session has sent no report, or its newest report was
	// read before the moment.
	WorkUnreported SessionWork = iota
	// WorkRunning is a report read at or after the moment that names running background work of
	// the session's own.
	WorkRunning
	// WorkSettled is a report read at or after the moment that names no running background work.
	WorkSettled
)

// ReadSessionWork reads one report against lastTurn: reportedAt is when the session read what it
// was doing, zero for a session that has sent no report, and background is whether that report
// names running background work of its own (BackgroundWork.Running). A report read at the same
// instant as lastTurn counts, and a zero lastTurn is a session with no turn the caller knows of,
// against which every report counts.
//
// Each caller passes its own moment and keeps its own rule for what it reads:
//
//   - The idle release and the close of a pod its issue left (workflow.IdleRelease,
//     workflow.LeftPodClose and LeftPodCloseAfterCheck) pass pods.IdleClaim.LastTurnAt, the latest
//     of the claim's pending task delivery's send acknowledgement and the confirmation of the turn
//     that send started. Each holds the pod on WorkUnreported as it holds it on WorkRunning, so a
//     host that cannot report loses no work it was still doing.
//   - The pod update round's early end (internal/daemon's backgroundClaims) passes
//     supervise.Claim.LastTurnStart, which every turn moves, a turn started by an Envoy message or
//     by a job's result included: such a turn moves no delivery, and it can start background
//     work. It holds the round on WorkUnreported as on WorkRunning, until the round's own bound.
//   - The adoption a phase task makes of the working copy an issue's roles share (internal/daemon's
//     claimBackgroundWork) passes supervise.Claim.LastTurnStart too, but does not read a report
//     that names running work through this test: such a report holds that adoption whatever its
//     moment, until a later report of the same launch says nothing runs, since a session sends
//     no new report while its jobs are unchanged and a later turn ends none of them. It holds on
//     WorkUnreported only for a short grace (internal/daemon's turnEndReportGrace) after a turn of
//     the launch running now ended, so a fresh worker that has sent no report holds nothing.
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
