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
		if reply, ok := e.(agentsession.Reply); ok && calling && reply.Seq > s.Seq &&
			reply.Turn == s.Turn && reply.Step == s.Step {
			if reply.Fault == agentsession.FaultNone || reply.Fault == agentsession.FaultOutputLimit ||
				reply.Fault == agentsession.FaultRefusedLoop {
				unseen := waiting[:0]
				for _, seq := range waiting {
					if seq > reply.RequestSeq {
						unseen = append(unseen, seq)
					}
				}
				waiting = unseen
			}
			open, calling = nil, false
		}
		if te, ok := e.(agentsession.TurnEnded); ok && te.Turn == s.Turn && s.Phase != agentsession.Idle {
			open, calling = nil, false
		}
		if calling && !next.Calling {
			// A stop aborts the call that is open: no reply comes, and the turn's end lists the
			// inputs it took, so a checkpoint may cover them.
			open, calling = nil, false
		}
		for _, effect := range effects {
			switch eff := effect.(type) {
			case agentsession.StartTurn:
				open, waiting, calling = eff.Inputs, nil, false
			case agentsession.CallModel:
				open, waiting, calling = append(open, waiting...), nil, true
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
// The call that is open is the one whose reply is still to come: a turn's end aborts it, and the
// end lists the inputs it took, so the model never asks for them again and a checkpoint may cover
// them.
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

// stepStartedStaysUnanswered plants the rule the design refuses: the inputs that started a turn
// count as unanswered for the whole turn, not only until its first recorded reply. A compaction
// asked for while any later model call is open is then skipped, so a long turn never compacts.
func stepStartedStaysUnanswered(s agentsession.State, e agentsession.Event) (agentsession.State, []agentsession.Effect) {
	next, effects := agentsession.Step(s, e)
	if !s.Calling {
		return next, effects
	}
	for i, effect := range effects {
		c, ok := effect.(agentsession.Compact)
		if !ok {
			continue
		}
		for _, q := range s.Started {
			if q <= c.CoversTo {
				effects[i] = agentsession.CompactSkipped{Reason: "nothing_to_compact"}
				break
			}
		}
	}
	return next, effects
}

// compactsTo is the CoversTo of the checkpoint the run's last event asks for, and -1 where it asks
// for none.
func compactsTo(step stepFn, r run) int64 {
	s := r.start
	var covers int64 = -1
	for _, e := range r.events {
		next, effects := step(s, e)
		covers = -1
		for _, effect := range effects {
			if c, ok := effect.(agentsession.Compact); ok {
				covers = c.CoversTo
			}
		}
		s = next
	}
	return covers
}

// A long turn still compacts while its model call is open: the inputs that started it stop being
// unanswered at its first recorded reply. The same check fails on the core that counts them for
// the whole turn, which skips the compaction and leaves the turn no way to compact at all.
func TestLongTurnCompacts(t *testing.T) {
	r, ok := schedules(t)["long-turn-compacts.sched"]
	if !ok {
		t.Fatal("UNKNOWN: the saved schedule long-turn-compacts.sched is missing, so the check saw nothing")
	}
	const want = 14
	if got := compactsTo(agentsession.Step, r); got != want {
		t.Errorf("the last context_full asks for a checkpoint covering %d, want %d", got, want)
	}
	if got := compactsTo(stepStartedStaysUnanswered, r); got == want {
		t.Fatal("the planted core whose starting inputs stay unanswered passes the check")
	} else {
		t.Logf("the compaction covers %d; the planted core asks for %d instead", want, got)
	}
}
