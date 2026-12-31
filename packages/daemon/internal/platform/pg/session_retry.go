package pg

import "github.com/cybermonklabs/legion/packages/daemon/internal/fault"

type SessionStage int

const (
	SessionStart SessionStage = iota
	SessionReopen
	SessionOpening
	SessionCheck
	SessionWork
	SessionCommit
)

type SessionStep struct {
	At              SessionStage
	Err             error
	Ended           error
	Held, Busy      bool
	Closed          bool
	ReadOnlyDefault bool
}

type SessionVerdict int

const (
	SessionGoOn SessionVerdict = iota
	SessionReopenConnection
	SessionRefuse
	SessionRollBack
	SessionTryAgain
	SessionCloseAndReturn
)

const SessionStoreTries = 4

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
