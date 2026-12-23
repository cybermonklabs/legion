package pg

import "github.com/sjawhar/legion/daemon/internal/fault"

// SessionStage is a step of one try of a session-store transaction, in the order a try takes them.
type SessionStage int

const (
	// SessionStart is the connection as the try finds it, before the try sends anything.
	SessionStart SessionStage = iota
	// SessionReopen is the open of a new connection in place of one pgx closed.
	SessionReopen
	// SessionOpening is the transaction's opening message.
	SessionOpening
	// SessionCheck is a write's read of the login's read-only default.
	SessionCheck
	// SessionWork is the transaction's own statements.
	SessionWork
	// SessionCommit is COMMIT, which the client sends once it marked the try past its commit.
	SessionCommit
)

// SessionStep is what one stage of a session-store try met: its error, nil for none, and the state
// the stage left.
type SessionStep struct {
	At              SessionStage
	Err             error
	Ended           error
	Held, Busy      bool
	Closed          bool
	ReadOnlyDefault bool
}

// SessionVerdict is what the session-store client does after a stage.
type SessionVerdict int

const (
	// SessionGoOn is the next stage, or, after COMMIT, the answer nil.
	SessionGoOn SessionVerdict = iota
	// SessionReopenConnection opens a new connection from the closed one's configuration before the
	// opening.
	SessionReopenConnection
	// SessionRefuse returns an error, closing nothing and rolling nothing back.
	SessionRefuse
	// SessionRollBack sends ROLLBACK and returns the error.
	SessionRollBack
	// SessionTryAgain closes the connection with no ROLLBACK and runs the transaction again from its
	// start, up to SessionStoreTries tries (UntilCommitted's RetrySessionStore).
	SessionTryAgain
	// SessionCloseAndReturn closes the connection and returns the error; nothing runs again.
	SessionCloseAndReturn
)

// SessionStoreTries is how many times the session store runs one transaction at most: one try and
// 3 more, each on a new connection in place of one it could not repair, the bound Oh My Pi's store
// keeps for its own. So one transaction closes at most 4 server connections, and none closes a
// login's whole pool; where more hold what another client left, the caller's own retry takes over
// (the launcher's lookups ask again until resumeLookupTimeout).
const SessionStoreTries = 4

// DecideSessionStep is what the session-store client does after the stage s, read from s alone: it
// runs no statement and reads nothing of the driver but the fields of the server's error, so
// TestEachFailureOfATransactionIsClosedRetriedOrReturned holds it to the state table row by row. At
// the start, a connection its holder closed and a live connection already in a transaction are
// refused, a context that ended closes the connection, and a connection pgx closed is opened again.
// After a stage that met no error the try goes on, but for the read-only default, which rolls back.
// After one that failed: a context that ended closes the connection; a refused reopen is returned;
// an error once COMMIT was sent closes the connection and is returned; a failure on a connection the
// client cannot repair is tried again; and any other error rolls back.
func DecideSessionStep(s SessionStep) SessionVerdict {
	if s.At == SessionStart {
		switch {
		case s.Held, s.Busy:
			return SessionRefuse
		case s.Ended != nil:
			return SessionCloseAndReturn
		case s.Closed:
			return SessionReopenConnection
		}
		return SessionGoOn
	}
	switch {
	case s.Err == nil && s.ReadOnlyDefault:
		return SessionRollBack
	case s.Err == nil:
		return SessionGoOn
	case s.Ended != nil:
		return SessionCloseAndReturn
	case s.At == SessionReopen:
		return SessionRefuse
	case s.At == SessionCommit:
		return SessionCloseAndReturn
	case s.At != SessionOpening && !s.Closed && !fault.SessionConnectionUnusable(s.Err):
		return SessionRollBack
	}
	return SessionTryAgain
}
