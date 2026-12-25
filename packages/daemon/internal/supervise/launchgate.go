package supervise

import (
	"cmp"
	"context"
	"fmt"
)

type TryFacts struct {
	State              ClaimState
	Generation         uint64
	LaunchFrom         LaunchFrom
	IssueStatus        string
	Start              StartWork
	RetainedPhaseRetro bool
}

// TryFactsOf is what a row holding c answers, with no record of its issue: a store that keeps the
// claim's own row and no issue records answers it (a store of claims alone, a test's).
func TryFactsOf(c Claim) TryFacts {
	return TryFacts{State: c.State, Generation: c.Generation, LaunchFrom: c.LaunchFrom, Start: c.Start.kept()}
}

type launchOrigin string

const (
	launchAutomatic launchOrigin = "automatic"
	launchStarted   launchOrigin = "started"
	launchAsked     launchOrigin = "asked"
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

func (from LaunchFrom) named() LaunchFrom {
	if from == (LaunchFrom{}) {
		return AutomaticLaunch()
	}
	return from
}

type tryRefusal int

const (
	tryAdmitted tryRefusal = iota
	tryMoved
	tryOtherRow
	tryLeft
)

type tryVerdict struct {
	refusal tryRefusal
	err     error
}

func (m *Machine) decideTry(starting context.Context, l launchTry) (tryVerdict, error) {
	reading, cancel := m.bounded(starting)
	defer cancel()
	var verdict tryVerdict
	err := m.readScope(reading, func(ctx context.Context) error {
		var err error
		verdict, err = m.readTry(ctx, l)
		return err
	})
	if err != nil {
		return tryVerdict{}, err
	}
	return verdict, nil
}

func (m *Machine) readScope(ctx context.Context, read func(context.Context) error) error {
	if m.deps.ReadScope == nil {
		return read(ctx)
	}
	return m.deps.ReadScope(ctx, read)
}

func (m *Machine) readTry(ctx context.Context, l launchTry) (tryVerdict, error) {
	facts, err := m.deps.Store.AdmitTry(ctx, m.claim.Token)
	if err != nil {
		return tryVerdict{}, err
	}
	from := facts.LaunchFrom
	switch {
	case facts.State != StateLaunching || facts.Generation != m.claim.Generation:
		m.log.Info("supervise: the store holds the claim moved since this try was written; the try starts nothing and writes nothing",
			"generation", m.claim.Generation, "stored", facts.State, "storedGeneration", facts.Generation)
		return tryVerdict{refusal: tryMoved}, nil
	case from.StartRow != l.from.StartRow:
		m.log.Info("supervise: the store holds a different launch at this generation; the try starts nothing and writes nothing",
			"generation", m.claim.Generation, "startRow", from.StartRow)
		return tryVerdict{refusal: tryOtherRow}, nil
	case facts.RetainedPhaseRetro, from.Origin == "":
		return tryVerdict{}, nil
	case l.from.Origin != launchAsked && facts.IssueStatus != "" && m.deps.LeftWorkflow != nil && m.deps.LeftWorkflow(facts.IssueStatus):
		if from.StartRow > 0 && facts.Start.Fence.Special != "" {
			holds, err := m.specialStartHolds(ctx, facts.Start)
			if err != nil {
				return tryVerdict{}, err
			}
			if !holds {
				return tryVerdict{refusal: tryLeft, err: fmt.Errorf("launch of %s for %s at start row %d: %w",
					m.claim.Token, facts.Start.Fence.Special, from.StartRow, ErrStartLeft)}, nil
			}
			return tryVerdict{}, nil
		}
		holds, err := m.pendingWorkHolds(ctx)
		if err != nil {
			return tryVerdict{}, err
		}
		if !holds {
			return tryVerdict{refusal: tryLeft, err: fmt.Errorf("launch of %s, whose issue %s left the workflow (%s): %w",
				m.claim.Token, m.claim.Issue, facts.IssueStatus, ErrStartLeft)}, nil
		}
	}
	return tryVerdict{}, nil
}

func (m *Machine) applyRefusal(ctx context.Context, v tryVerdict) error {
	if v.refusal == tryLeft {
		return m.startLeft(ctx, v.err)
	}
	return nil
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
	v, err := m.decideTry(ctx, l)
	if err != nil || v.refusal == tryAdmitted {
		return err
	}
	return tryRefused{m.applyRefusal(ctx, v)}
}
