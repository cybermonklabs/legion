package leancopy_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy"
)

// coversUnanswered feeds a run's events to step and checks each Compact against the events alone:
// no CoversTo may cover an input that the model call open at that moment took, since the reply
// that answers it is not in the log yet. It follows the open call's inputs from the events: a
// CallModel takes every input committed since the turn started or since its last reply, and the
// matching Reply answers them.
func coversUnanswered(step stepFn, name string, r run) (checked int, faults []string) {
	var (
		open    []int64
		waiting []int64
		calling bool
	)
	s := r.start
	for i, e := range r.events {
		next, effects := step(s, e)
		if in, ok := e.(agentsession.Input); ok && in.Wake && in.Seq > s.Seq &&
			s.Session == agentsession.SessionOpen && !s.Lost {
			waiting = append(waiting, in.Seq)
		}
		if _, ok := e.(agentsession.Reply); ok && calling {
			open, calling = nil, false
		}
		if te, ok := e.(agentsession.TurnEnded); ok && te.Turn == s.Turn && s.Phase != agentsession.Idle {
			open, calling = nil, false
		}
		for _, effect := range effects {
			switch eff := effect.(type) {
			case agentsession.StartTurn:
				open, waiting, calling = eff.Inputs, nil, false
			case agentsession.CallModel:
				open, waiting, calling = append(open, waiting...), nil, true
			case agentsession.EndTurn:
				// The turn's end aborts the call that is open: its reply never comes, and the end
				// lists the inputs it took, so a checkpoint may cover them.
				open, calling = nil, false
			case agentsession.Compact:
				if !calling {
					continue
				}
				for _, q := range open {
					checked++
					if eff.CoversTo >= q {
						faults = append(faults, fmt.Sprintf(
							"%s, events[%d] %s: the checkpoint covers up to %d, and input %d is in the open model call, whose reply is not in",
							name, i, leancopy.FormatEvent(e), eff.CoversTo, q))
					}
				}
			}
		}
		s = next
	}
	return checked, faults
}

// stepCoversOpenCall plants the core before this rule: the boundary is the newest seq that splits
// no tool call, whatever the open model call took.
func stepCoversOpenCall(s agentsession.State, e agentsession.Event) (agentsession.State, []agentsession.Effect) {
	next, effects := agentsession.Step(s, e)
	cf, ok := e.(agentsession.ContextFull)
	if !ok || s.Lost || s.Compacting || !s.Calling {
		return next, effects
	}
	for i, effect := range effects {
		if _, is := effect.(agentsession.Compact); is {
			// The old boundary ignored the open call's inputs: it covered up to the newest event.
			effects[i] = agentsession.Compact{Method: cf.Method, CoversTo: s.Seq}
			next.CoversTo = s.Seq
		}
	}
	return next, effects
}

// No checkpoint the step asks for covers an input that the open model call took, over the
// generated valid runs and the saved schedules. The same check fails on the core whose boundary
// ignores the open call.
//
// The call that is open is the one whose reply is still to come: a turn's end aborts it (the end
// lists the inputs it took, so the model never asks for them again), and only then may a
// checkpoint cover them. An earlier round of this check missed that and reported the core 57
// times; seed 9302's run is the case that showed it (a cancel ends the turn at seq 9, and the
// compaction at seq 10 covers the input the aborted call took).
func TestCompactKeepsOpenCallsInputs(t *testing.T) {
	var checked, plantedFaults int
	var real []string
	var first string
	check := func(name string, r run) {
		n, got := coversUnanswered(agentsession.Step, name, r)
		checked += n
		real = append(real, got...)
		_, got = coversUnanswered(stepCoversOpenCall, name, r)
		if len(got) > 0 && first == "" {
			first = got[0]
		}
		plantedFaults += len(got)
	}
	for seed := seedBase; seed < seedBase+seedCount; seed++ {
		check(fmt.Sprintf("seed %d", seed), generateValid(seeded(seed), runLength))
	}
	for name, r := range schedules(t) {
		check("schedule "+name, r)
	}
	for _, f := range real {
		t.Error(f)
	}
	if checked == 0 {
		t.Fatal("UNKNOWN: no checkpoint was asked for while a model call was open, so the check saw nothing")
	}
	if plantedFaults == 0 {
		t.Fatal("the planted core whose boundary ignores the open model call passes the check")
	}
	t.Logf("checked %d inputs of open model calls against the checkpoints asked for; the planted core covered one %d times, first: %s",
		checked, plantedFaults, first)
}
