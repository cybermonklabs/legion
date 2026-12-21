package supervise

import (
	"context"
	"errors"
	"fmt"
)

// TryFacts is what the launch gate reads of a claim's row right before a try of its launch starts
// a process (Store.AdmitTry, admitTry): the row's state and generation, the newest start row a
// stop ended (Claim.StoppedStartRow), and the status of the record of the claim's issue, "" where
// no record holds the issue (an operator's spawn of an issue the workflow never made, the project
// controller's claim).
type TryFacts struct {
	State           ClaimState
	Generation      uint64
	StoppedStartRow int64
	IssueStatus     string
}

// TryFactsOf is what a row holding c answers, with no record of its issue: a store that keeps the
// claim's own row and no issue records answers it (a store of claims alone, a test's).
func TryFactsOf(c Claim) TryFacts {
	return TryFacts{State: c.State, Generation: c.Generation, StoppedStartRow: c.StoppedStartRow}
}

// launchOrigin is where a launch came from, which the launch gate weighs (admitTry). Its zero value
// names none and is refused at the gate, so a launch whose call site leaves its origin out starts
// nothing; every launch states one through its constructor (automaticLaunch, startedLaunch,
// askedLaunch).
type launchOrigin uint8

const (
	// launchUnset is no origin, the zero value, which the gate refuses.
	launchUnset launchOrigin = iota
	// launchAutomatic is the machine's own launch: the rebuild's, a death's or a failure's relaunch,
	// the relaunch of a launch no process carries once the boot reconciles, the admission at a
	// reopened tree's open epoch, the relaunch after an end from outside the pod, and the
	// controller keeper's spawn.
	launchAutomatic
	// launchStarted is a workflow start's: the spawn or retry an outbox start row asked
	// (RequestSpawn.StartRow, RequestRetry.StartRow), and the boot's relaunch of such a launch the
	// previous daemon left unfinished, by the start row the claim kept (Claim.LastStartRow).
	launchStarted
	// launchAsked is one a person, the controller or an agent asked: the operator's spawn, an
	// asked retry and the paced launch it takes over, a fresh session, and a retry no start row
	// asked (the architect's retry of its reviewer, the controller keeper's).
	launchAsked
)

func (o launchOrigin) String() string {
	switch o {
	case launchAutomatic:
		return "automatic"
	case launchStarted:
		return "started"
	case launchAsked:
		return "asked"
	}
	return "unset"
}

// launchFrom is where a launch came from (origin) and, for a workflow start's, the outbox start
// row it serves (startRow). Every try of the launch carries it (launchTry.from), the retries the
// launch arms among them, so a retry is weighed as the launch it retries.
type launchFrom struct {
	origin   launchOrigin
	startRow int64
}

// automaticLaunch is the machine's own launch (launchAutomatic).
func automaticLaunch() launchFrom { return launchFrom{origin: launchAutomatic} }

// startedLaunch is a workflow start's launch, of the outbox start row row (launchStarted).
func startedLaunch(row int64) launchFrom { return launchFrom{origin: launchStarted, startRow: row} }

// askedLaunch is a launch a person, the controller or an agent asked (launchAsked).
func askedLaunch() launchFrom { return launchFrom{origin: launchAsked} }

// errLaunchOriginUnset answers a try whose launch names no origin (launchUnset): a call site left
// it out, and the gate starts nothing for it.
var errLaunchOriginUnset = errors.New("the launch names no origin: the try starts nothing")

// admitTry is the launch gate: every try of every launch passes it right before the runtime is
// asked to start the try's process (gateTry, from spawn and resume), after the try's write, its
// backoff, the project's pause, its issue pod's gate or that gate's grant, the stop of the process
// it replaces, the build of its spec, and the hold of the names its session runs under. It reads
// the claim's row once (Store.AdmitTry, on the claim-write bound) and lets the try start only where:
//
//   - the row is still launching at the try's generation: an end the store holds since the try was
//     written, a stop during a pod-grant wait among them, leaves the row queued. Every origin is
//     held to this;
//   - the try is not of a workflow start (launchStarted) whose own start row (launchFrom.startRow)
//     is no newer than the newest start an end ended (Claim.StoppedStartRow, as the row or memory
//     holds it). A launch a person, the controller or an agent asked, and the machine's own, are
//     fenced by nothing, whatever start the claim still holds (Claim.Start), so a person can always
//     start again what a stop ended (dispatch://INFRA-956 R3);
//   - for every origin but an asked one, the claim's issue is in the workflow (Deps.LeftWorkflow
//     over the status its record holds), or the claim holds a task of work its issue still holds
//     (pendingWorkHolds). A launch a person asked is not refused for where its issue stands: an
//     operator's retry of a done issue's architect brings it back to be told what waits for it.
//
// A try it refuses starts nothing and ends the claim's session (ended), queued: a fenced start
// answers ErrStartStopped, which its outbox row finishes without acting on, and an issue that
// left the workflow answers ErrStartLeft, as every start whose work its issue left does
// (startLeft). A read that fails starts nothing either and is tried again at the probe interval,
// unless the try's own context ended (relaunchAtProbe, as tryUnwritten does), and answers the
// store's failure as one it did not answer (storeUnanswered).
//
// The latch of a launch the previous daemon left unfinished (Deps.BootReconciled) is not asked
// here: the boot relaunches such a claim only once its reconciliation has set the latch, the
// rebuild arms such a relaunch only with the latch set (rebuild), and the latch is never cleared.
//
// A try whose launch names no origin (launchUnset) is refused before anything is read, and logged
// at Error: a call site left its origin out.
func (m *Machine) admitTry(starting context.Context, l launchTry) (bool, error) {
	if l.from.origin == launchUnset {
		m.log.Error("supervise: a launch names no origin; the try starts nothing and the claim's session ends",
			"generation", m.claim.Generation)
		return false, errors.Join(errLaunchOriginUnset, m.ended(starting, daemonEnd, stopOwed))
	}
	reading, cancel := m.bounded(starting)
	facts, err := m.deps.Store.AdmitTry(reading, m.current())
	cancel()
	if err != nil {
		return false, m.tryUnread(starting, l, "supervise: the read of the claim's row before its start failed; the try starts nothing", err)
	}
	switch fence := max(facts.StoppedStartRow, m.claim.StoppedStartRow); {
	case facts.State != StateLaunching || facts.Generation != m.claim.Generation:
		m.log.Info("supervise: the store holds the claim moved since this try was written; the try starts nothing and the claim's session ends",
			"generation", m.claim.Generation, "stored", facts.State, "storedGeneration", facts.Generation)
		return false, m.ended(starting, daemonEnd, stopOwed)
	case l.from.origin == launchStarted && l.from.startRow <= fence:
		m.log.Info("supervise: a stop ended the start row this launch serves; the try starts nothing and the claim's session ends",
			"generation", m.claim.Generation, "startRow", l.from.startRow, "stoppedStartRow", fence)
		stopped := fmt.Errorf("start row %d of %s, at or below the start row %d a stop ended: %w",
			l.from.startRow, m.claim.Token, fence, ErrStartStopped)
		return false, errors.Join(stopped, m.ended(starting, daemonEnd, stopOwed))
	case l.from.origin != launchAsked && facts.IssueStatus != "" && m.deps.LeftWorkflow != nil && m.deps.LeftWorkflow(facts.IssueStatus):
		holds, err := m.pendingWorkHolds(starting)
		if err != nil {
			return false, m.tryUnread(starting, l, "supervise: the read of whether the task the claim holds is still its work failed, where its issue left the workflow; the try starts nothing", err)
		}
		if !holds {
			return false, m.startLeft(starting, fmt.Errorf("launch of %s, whose issue %s left the workflow (%s): %w",
				m.claim.Token, m.claim.Issue, facts.IssueStatus, ErrStartLeft))
		}
	}
	return true, nil
}

// tryUnread ends a try whose gate could not read what it weighs (admitTry): nothing starts, the
// claim stays launching with no process, and the launch is tried again at the probe interval
// unless the try's own context ended, as a try whose write the store did not take is
// (tryUnwritten). It answers err as one the store did not answer (storeUnanswered).
func (m *Machine) tryUnread(starting context.Context, l launchTry, line string, err error) error {
	if starting.Err() == nil {
		m.log.Warn(line+"; trying the launch again at the probe interval", "generation", m.claim.Generation, "error", err)
		m.relaunchAtProbe(l)
	}
	return storeUnanswered{err}
}

// tryRefused is a try the launch gate refused where the runtime was to be asked for its process
// (gateTry): it started nothing, and err is the gate's answer, which launchTries answers.
type tryRefused struct{ err error }

func (r tryRefused) Error() string {
	if r.err == nil {
		return "the launch gate refused the try; it started nothing"
	}
	return r.err.Error()
}

func (r tryRefused) Unwrap() error { return r.err }

// gateTry is the launch gate's read right before the runtime is asked to start the try's process
// (spawn, resume): nil where the try may start, and tryRefused where it may not (admitTry). A
// write that lands after this read, a move of the issue out of the workflow among them, is not
// seen by it: the try starts its process, and the end that move writes (end_session) reaches the
// claim behind it and stops that process (endSession).
func (m *Machine) gateTry(ctx context.Context, l launchTry) error {
	if ok, err := m.admitTry(ctx, l); !ok {
		return tryRefused{err}
	}
	return nil
}
