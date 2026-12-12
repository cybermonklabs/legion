package pg

import (
	"cmp"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// SessionStage identifies the stage a session-store transaction reached.
type SessionStage int

const (
	SessionStart SessionStage = iota
	SessionReopen
	SessionOpening
	SessionCheck
	SessionWork
	SessionCommit
)

// SessionStep records the outcome of one stage of a session-store transaction.
type SessionStep struct {
	At              SessionStage
	Try             int
	Err             error
	Ended           error
	HolderClosed    bool
	Busy            bool
	Closed          bool
	ReadOnlyDefault bool
}

// SessionVerdict is the next action after a session-store transaction stage.
type SessionVerdict int

const (
	SessionGoOn SessionVerdict = iota
	SessionReopenConnection
	SessionRefuse
	SessionRollback
	SessionTryAgain
	SessionGiveUp
	SessionCloseAndReturn
)

// SessionStoreTries is the maximum number of distinct session-store connections per transaction.
const SessionStoreTries = 4

// DecideSessionStep implements the session-store retry decision, including the no-retry rule once
// COMMIT was sent. The caller performs the returned connection or transaction action.
func DecideSessionStep(s SessionStep) SessionVerdict {
	if s.At == SessionStart {
		switch {
		case s.HolderClosed || s.Busy:
			return SessionRefuse
		case s.Ended != nil:
			return SessionCloseAndReturn
		case s.Closed:
			return SessionReopenConnection
		default:
			return SessionGoOn
		}
	}
	switch {
	case s.Err == nil && s.ReadOnlyDefault:
		return SessionRollback
	case s.Err == nil:
		return SessionGoOn
	case s.Ended != nil:
		return SessionCloseAndReturn
	case s.At == SessionReopen:
		return SessionRefuse
	case s.At == SessionCommit:
		return SessionCloseAndReturn
	case !sessionRepairless(s):
		return SessionRollback
	case s.Try >= SessionStoreTries:
		return SessionGiveUp
	default:
		return SessionTryAgain
	}
}

func sessionRepairless(s SessionStep) bool {
	if s.At == SessionOpening || s.Closed {
		return true
	}
	var e *pgconn.PgError
	return errors.As(s.Err, &e) && (SessionFatal(e) || e.Code == "25006" || e.Code == "42501")
}

// SessionFatal reports whether a server error terminates its connection.
func SessionFatal(e *pgconn.PgError) bool {
	severity := cmp.Or(e.SeverityUnlocalized, e.Severity)
	return severity == "FATAL" || severity == "PANIC"
}
