package supervise

import (
	"cmp"
	"context"
	"errors"
	"fmt"
)

// TryFacts is what the launch gate reads of a claim's row right before a try of its launch starts
// a process: the row's state, generation, launch provenance, stop fence and work, and the
// issue's status (empty when the claim has no issue record). StartStands is the stored phase
// start's authority, not the status of a different run this claim can also work. Backlogged is
// whether Dispatch backlog stops the claim's issue.
type TryFacts struct {
	State              ClaimState
	Generation         uint64
	StoppedStartRow    int64
	LaunchFrom         LaunchFrom
	IssueStatus        string
	Start              StartWork
	StartStands        bool
	RetainedPhaseRetro bool
	Backlogged         bool
}

// TryFactsOf is what a row holding c answers, with no record of its issue: a store that keeps the
// claim's own row and no issue records answers it (a store of claims alone, a test's).
func TryFactsOf(c Claim) TryFacts {
	return TryFacts{State: c.State, Generation: c.Generation, StoppedStartRow: c.StoppedStartRow,
		LaunchFrom: c.LaunchFrom, Start: c.Start.kept(), StartStands: true}
}

// The stored strings are part of the claim schema. The zero value names no launch.
type launchOrigin string

const (
	launchAutomatic launchOrigin = "automatic"
	launchStarted   launchOrigin = "started"
	launchAsked     launchOrigin = "asked"
	launchLegacy    launchOrigin = "legacy"
)

func (o launchOrigin) String() string { return cmp.Or(string(o), "unset") }

// LaunchFrom identifies an unfinished launch. Only a workflow start has a start row; neither
// Claim.Start nor Claim.LastStartRow identifies the row that raised the launch.
type LaunchFrom struct {
	Origin   launchOrigin
	StartRow int64
}

// AutomaticLaunch names a launch the daemon raises on its own.
func AutomaticLaunch() LaunchFrom { return LaunchFrom{Origin: launchAutomatic} }

// WorkflowLaunch names the outbox row that raised the launch. A row that is not positive makes
// the request invalid; it does not change the launch's origin.
func WorkflowLaunch(row int64) LaunchFrom {
	return LaunchFrom{Origin: launchStarted, StartRow: row}
}

// AskedLaunch names a launch explicitly requested outside the workflow.
func AskedLaunch() LaunchFrom { return LaunchFrom{Origin: launchAsked} }

func (from LaunchFrom) valid() bool {
	switch from.Origin {
	case launchStarted:
		return from.StartRow > 0
	case launchAutomatic, launchAsked, launchLegacy:
		return from.StartRow == 0
	default:
		return false
	}
}

// validateLaunchRequest refuses malformed provenance before the machine acts on a new request.
// Boot recovery does not supply provenance: the launch uses the pair already on the claim.
func validateLaunchRequest(ev Event) error {
	var from LaunchFrom
	switch req := ev.(type) {
	case RequestSpawn:
		if req.Unfinished {
			return nil
		}
		from = req.From
	case RequestRetry:
		from = req.From
	default:
		return nil
	}
	if !from.valid() || from.Origin == launchLegacy {
		return fmt.Errorf("supervise: %T has invalid launch provenance: origin %s, start row %d", ev, from.Origin, from.StartRow)
	}
	return nil
}

// errLaunchOriginUnset answers a try with no usable provenance.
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
//   - a workflow start's own row is above the stored stop fence. A legacy launch has no known
//     row and cannot pass any nonzero fence. Asked and automatic launches are not fenced;
//   - Dispatch backlog does not stop the claim's issue: Dispatch shows it in backlog
//     (issues.dispatch_status), shows an ancestor of it there (issues.ancestor_in_backlog), or its
//     backlog stop has not ended in the issue's return (issues.backlog_at). Every origin is held to
//     this; the project controller's claim names no issue, so no backlog stops it;
//   - a workflow launch's own work still holds. A phase start is judged in the claim read at its
//     own task, role and entry; a special launch uses the exact check, retro or wake read. A
//     different pending task cannot keep that launch alive.
//   - otherwise, for every origin but an asked one, the claim's issue is in the workflow
//     (Deps.LeftWorkflow over the recorded status), or its pending task still holds
//     (pendingWorkHolds). An asked launch skips the issue check.
//
// A try it refuses starts nothing and ends the claim's session (ended), queued: a fenced start
// answers ErrStartStopped, which its outbox row finishes without acting on, and an issue that
// left the workflow answers ErrStartLeft, as every start whose work its issue left does
// (startLeft). An issue Dispatch backlog stops answers ErrLaunchWaits, a wait that charges the
// claim nothing and ends no start (endsItsStart): the start that asked for the launch tries it
// again on its own backoff, and the issue's return from backlog starts the claims it ended again
// (workflow's ReturnFromBacklog). A read that fails starts nothing either and is tried again at
// the probe interval, unless the try's own context ended (relaunchAtProbe, as tryUnwritten does),
// and answers the store's failure as one it did not answer (storeUnanswered).
//
// The latch of a launch the previous daemon left unfinished (Deps.BootReconciled) is not asked
// here: the boot relaunches such a claim only once its reconciliation has set the latch, the
// rebuild arms such a relaunch only with the latch set (rebuild), and the latch is never cleared.
//
// The store must still hold this try's provenance along with its generation. A missing or
// invalid pair starts nothing; an unset pair is not legacy.
func (m *Machine) admitTry(starting context.Context, l launchTry) (bool, error) {
	if !l.from.valid() {
		m.log.Error("supervise: a launch names no origin; the try starts nothing and the claim's session ends",
			"generation", m.claim.Generation)
		return false, errors.Join(errLaunchOriginUnset, m.ended(starting, daemonEnd, stopOwed))
	}
	reading, cancel := m.bounded(starting)
	facts, err := m.deps.Store.AdmitTry(reading, m.claim.Token)
	cancel()
	if err != nil {
		return false, m.tryUnread(starting, l, "supervise: the read of the claim's row before its start failed; the try starts nothing", err)
	}
	from := facts.LaunchFrom
	switch fence := max(facts.StoppedStartRow, m.claim.StoppedStartRow); {
	case facts.State != StateLaunching || facts.Generation != m.claim.Generation:
		m.log.Info("supervise: the store holds the claim moved since this try was written; the try starts nothing and the claim's session ends",
			"generation", m.claim.Generation, "stored", facts.State, "storedGeneration", facts.Generation)
		return false, m.ended(starting, daemonEnd, stopOwed)
	case !from.valid():
		return false, errors.Join(errLaunchOriginUnset, m.ended(starting, daemonEnd, stopOwed))
	case from != l.from:
		m.log.Info("supervise: the store holds a different launch at this generation; the try starts nothing",
			"generation", m.claim.Generation, "origin", from.Origin, "startRow", from.StartRow)
		return false, m.ended(starting, daemonEnd, stopOwed)
	case from.Origin == launchLegacy && fence > 0:
		stopped := fmt.Errorf("legacy launch of %s has no known start row above the stop fence %d: %w",
			m.claim.Token, fence, ErrStartStopped)
		return false, errors.Join(stopped, m.ended(starting, daemonEnd, stopOwed))
	case from.Origin == launchStarted && from.StartRow <= fence:
		m.log.Info("supervise: a stop ended the start row this launch serves; the try starts nothing and the claim's session ends",
			"generation", m.claim.Generation, "startRow", from.StartRow, "stoppedStartRow", fence)
		stopped := fmt.Errorf("start row %d of %s, at or below the start row %d a stop ended: %w",
			from.StartRow, m.claim.Token, fence, ErrStartStopped)
		return false, errors.Join(stopped, m.ended(starting, daemonEnd, stopOwed))
	case facts.Backlogged:
		m.log.Info("supervise: the claim's issue is stopped for Dispatch backlog; the try starts nothing and the claim's session ends",
			"generation", m.claim.Generation, "issue", m.claim.Issue)
		waits := fmt.Errorf("launch of %s: %s is stopped for Dispatch backlog: %w", m.claim.Token, m.claim.Issue, ErrLaunchWaits)
		return false, errors.Join(waits, m.ended(starting, daemonEnd, stopOwed))
	case from.Origin == launchStarted && facts.Start.Fence.Special != "":
		holds, err := m.specialStartHolds(starting, facts.Start)
		if err != nil {
			return false, m.tryUnread(starting, l, "supervise: the read of the launch's special work failed; the try starts nothing", err)
		}
		if !holds {
			return false, m.startLeft(starting, fmt.Errorf("launch of %s for %s at start row %d: %w",
				m.claim.Token, facts.Start.Fence.Special, from.StartRow, ErrStartLeft))
		}
	case from.Origin != launchAsked && facts.Start.Phase != "" && !facts.StartStands:
		return false, m.startLeft(starting, fmt.Errorf("launch of %s for task %q at entry %d of %s: %w",
			m.claim.Token, facts.Start.PlanTask, facts.Start.Fence.Entry, facts.Start.Phase, ErrStartLeft))
	case facts.RetainedPhaseRetro:
		// The already-started retro whose entry the close kept still owns its claim.
		return true, nil
	case from.Origin != launchAsked && facts.IssueStatus != "" && m.deps.LeftWorkflow != nil && m.deps.LeftWorkflow(facts.IssueStatus):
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
