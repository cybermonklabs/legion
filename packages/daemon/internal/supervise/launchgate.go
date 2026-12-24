package supervise

import (
	"cmp"
	"context"
	"fmt"
)

// TryFacts is what the launch gate reads of a claim's row right before a try of its launch starts
// a process: the row's state, generation, launch provenance and work, and the issue's status (empty
// when the claim has no issue record). StartStands is the stored phase start's authority, not the
// status of a different run this claim can also work.
type TryFacts struct {
	State              ClaimState
	Generation         uint64
	LaunchFrom         LaunchFrom
	IssueStatus        string
	Start              StartWork
	StartStands        bool
	RetainedPhaseRetro bool
}

// TryFactsOf is what a row holding c answers, with no record of its issue: a store that keeps the
// claim's own row and no issue records answers it (a store of claims alone, a test's).
func TryFactsOf(c Claim) TryFacts {
	return TryFacts{State: c.State, Generation: c.Generation,
		LaunchFrom: c.LaunchFrom, Start: c.Start.kept(), StartStands: true}
}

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

// WorkflowLaunch names the outbox row that raised the launch.
func WorkflowLaunch(row int64) LaunchFrom {
	return LaunchFrom{Origin: launchStarted, StartRow: row}
}

// AskedLaunch names a launch explicitly requested outside the workflow.
func AskedLaunch() LaunchFrom { return LaunchFrom{Origin: launchAsked} }

func (m *Machine) admitTry(starting context.Context, l launchTry) (bool, error) {
	reading, cancel := m.bounded(starting)
	facts, err := m.deps.Store.AdmitTry(reading, m.claim.Token)
	cancel()
	if err != nil {
		return false, m.tryUnread(starting, l, "supervise: the read of the claim's row before its start failed; the try starts nothing", err)
	}
	from := facts.LaunchFrom
	switch {
	case facts.State != StateLaunching || facts.Generation != m.claim.Generation:
		m.log.Info("supervise: the store holds the claim moved since this try was written; the try starts nothing and the claim's session ends",
			"generation", m.claim.Generation, "stored", facts.State, "storedGeneration", facts.Generation)
		return false, m.ended(starting, daemonEnd, stopOwed)
	case from != l.from:
		m.log.Info("supervise: the store holds a different launch at this generation; the try starts nothing",
			"generation", m.claim.Generation, "origin", from.Origin, "startRow", from.StartRow)
		return false, m.ended(starting, daemonEnd, stopOwed)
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

func (m *Machine) tryUnread(starting context.Context, l launchTry, line string, err error) error {
	if starting.Err() == nil {
		m.log.Warn(line+"; trying the launch again at the probe interval", "generation", m.claim.Generation, "error", err)
		m.relaunchAtProbe(l)
	}
	return storeUnanswered{err}
}

type tryRefused struct{ err error }

func (r tryRefused) Error() string {
	if r.err == nil {
		return "the launch gate refused the try; it started nothing"
	}
	return r.err.Error()
}

func (r tryRefused) Unwrap() error { return r.err }

func (m *Machine) gateTry(ctx context.Context, l launchTry) error {
	if ok, err := m.admitTry(ctx, l); !ok {
		return tryRefused{err}
	}
	return nil
}
