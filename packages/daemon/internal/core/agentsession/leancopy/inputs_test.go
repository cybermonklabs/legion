package leancopy_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy"
)

// inputAudit is what one run's inputs did.
type inputAudit struct {
	faults []string
	// admitted counts the wake inputs the session took, listed those an EndTurn listed.
	admitted, listed int
}

// auditInputs feeds a run's events to step and follows each committed wake input: the turn_ended
// record of its turn must list it exactly once, or the state must still hold it. The record is the
// Inputs of the EndTurn the driver wrote, where one came first; a turn_ended that arrives with no
// EndTurn before it (an earlier holder's) is read by the rule its code sets.
func auditInputs(step stepFn, name string, r run) inputAudit {
	var (
		out      inputAudit
		admitted []int64
		listedAt = map[int64]int{}
		written  = map[int64][]int64{}
		ending   = map[int64]bool{}
	)
	s := r.start
	for i, e := range r.events {
		next, effects := step(s, e)
		switch e := e.(type) {
		case agentsession.Input:
			if e.Wake && e.Seq > s.Seq && s.Session == agentsession.SessionOpen && !s.Lost {
				admitted = append(admitted, e.Seq)
				out.admitted++
			}
		case agentsession.TurnEnded:
			if !s.Lost && e.Seq > s.Seq && s.Phase != agentsession.Idle && e.Turn == s.Turn {
				record, ok := written[e.Turn]
				if !ok {
					// No EndTurn came first: an earlier holder's record, by the code's rule.
					record = append(slices.Clone(s.Started), s.Taken...)
					if e.Code != agentsession.CodeCostLimit && e.Code != agentsession.CodeStepLimit && s.Session != agentsession.SessionClosing {
						record = append(record, s.Joined...)
					}
				}
				held := append(append(append(slices.Clone(next.Started), next.Taken...), next.Joined...),
					next.Waiting...)
				for _, seq := range record {
					listedAt[seq]++
					out.listed++
					if listedAt[seq] > 1 {
						out.faults = append(out.faults, fmt.Sprintf(
							"%s, events[%d] %s: input %d is listed by %d turn_ended records",
							name, i, leancopy.FormatEvent(e), seq, listedAt[seq]))
					}
					if !slices.Contains(admitted, seq) {
						out.faults = append(out.faults, fmt.Sprintf(
							"%s, events[%d] %s: the turn_ended lists input %d, which the session never took",
							name, i, leancopy.FormatEvent(e), seq))
					}
					if slices.Contains(held, seq) {
						out.faults = append(out.faults, fmt.Sprintf(
							"%s, events[%d] %s: the turn_ended lists input %d, and the session still holds it",
							name, i, leancopy.FormatEvent(e), seq))
					}
				}
				delete(written, e.Turn)
				delete(ending, e.Turn)
			}
		}
		for _, effect := range effects {
			end, ok := effect.(agentsession.EndTurn)
			if !ok {
				continue
			}
			// The driver writes turn_ended from this list; a later event must not change it.
			if ending[next.Turn] && !slices.Equal(written[next.Turn], end.Inputs) {
				out.faults = append(out.faults, fmt.Sprintf(
					"%s, events[%d] %s: the turn's end is re-emitted as %v, and it was written as %v",
					name, i, leancopy.FormatEvent(e), end.Inputs, written[next.Turn]))
			}
			written[next.Turn] = slices.Clone(end.Inputs)
			ending[next.Turn] = true
			want := append(slices.Clone(next.Started), next.Taken...)
			if !slices.Equal(end.Inputs, want) {
				out.faults = append(out.faults, fmt.Sprintf(
					"%s, events[%d] %s: the turn's end lists %v, and the state's listed inputs are %v",
					name, i, leancopy.FormatEvent(e), end.Inputs, want))
			}
		}
		s = next
	}
	held := append(append(append(slices.Clone(s.Started), s.Taken...), s.Joined...), s.Waiting...)
	for _, seq := range admitted {
		if listedAt[seq] == 0 && !slices.Contains(held, seq) {
			out.faults = append(out.faults, fmt.Sprintf(
				"%s: input %d is listed by no turn_ended and the session no longer holds it", name, seq))
		}
	}
	return out
}

// stepCancelReturnsInputs plants the rule the design refuses: a cancelled turn returns the inputs
// of its aborted model call to the waiting list instead of listing them, so the next turn sends
// the cancelled request again.
func stepCancelReturnsInputs(s agentsession.State, e agentsession.Event) (agentsession.State, []agentsession.Effect) {
	next, effects := agentsession.Step(s, e)
	out := make([]agentsession.Effect, len(effects))
	for i, effect := range effects {
		if end, ok := effect.(agentsession.EndTurn); ok && end.Code == agentsession.CodeCancelled {
			end.Inputs = slices.Clone(next.Started)
			effect = end
		}
		out[i] = effect
	}
	if len(out) == 0 {
		out = nil
	}
	return next, out
}

// stepRecomputesAtRecord plants the race the design refuses: the split of a turn's inputs is
// computed again at its turn_ended, from the session state by then. A close that commits between
// the end and its record then returns an input the record lists to the waiting list.
func stepRecomputesAtRecord(s agentsession.State, e agentsession.Event) (agentsession.State, []agentsession.Effect) {
	next, effects := agentsession.Step(s, e)
	te, ok := e.(agentsession.TurnEnded)
	if !ok || s.Lost || te.Seq <= s.Seq || s.Phase != agentsession.Ending || te.Turn != s.Turn {
		return next, effects
	}
	if te.Code == agentsession.CodeCostLimit || te.Code == agentsession.CodeStepLimit || s.Session == agentsession.SessionClosing {
		// The inputs the end listed are returned to the waiting list.
		next.Waiting = append(slices.Clone(s.Taken), next.Waiting...)
	}
	return next, effects
}

// Every committed wake input of the generated valid runs and of the saved schedules is listed by
// exactly one turn_ended record or still held by the session, and no record lists an input the
// session still holds. The same check fails on a step that drops a cancelled turn's joined inputs
// from its record, and on one that splits the turn's inputs again at the record.
func TestNoInputLost(t *testing.T) {
	var real inputAudit
	planted := map[string][]string{}
	controls := map[string]stepFn{"a cancelled turn drops its joined inputs": stepCancelReturnsInputs,
		"the split is computed again at the record": stepRecomputesAtRecord}
	check := func(name string, r run) {
		got := auditInputs(agentsession.Step, name, r)
		real.faults = append(real.faults, got.faults...)
		real.admitted += got.admitted
		real.listed += got.listed
		for control, step := range controls {
			planted[control] = append(planted[control], auditInputs(step, name, r).faults...)
		}
	}
	for seed := seedBase; seed < seedBase+seedCount; seed++ {
		check(fmt.Sprintf("seed %d", seed), generateValid(seeded(seed), runLength))
	}
	for name, r := range schedules(t) {
		check("schedule "+name, r)
	}
	for _, f := range real.faults {
		t.Error(f)
	}
	if real.admitted == 0 || real.listed == 0 {
		t.Fatalf("UNKNOWN: %d wake inputs taken, %d listed, so the check saw nothing",
			real.admitted, real.listed)
	}
	for control := range controls {
		if len(planted[control]) == 0 {
			t.Errorf("the planted step (%s) passes the check", control)
			continue
		}
		t.Logf("the planted step (%s) broke the rule %d times, first: %s", control,
			len(planted[control]), planted[control][0])
	}
	t.Logf("followed %d wake inputs, %d listed by a turn_ended record", real.admitted, real.listed)
}

func TestAReplyConsumesWaitingInputsItsRequestIncluded(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stop    bool
		waiting []int64
	}{
		{name: "no redundant model call"},
		{name: "cost stop does not create a new turn", stop: true},
		{name: "inputs after the request remain waiting", stop: true, waiting: []int64{8}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := agentsession.State{
				Seq: 6, Turn: 1, Step: 2, Phase: agentsession.Running, Calling: true,
				Started: []int64{1},
			}
			s, _ = agentsession.Step(s, agentsession.Input{Seq: 7, Wake: true})
			for _, seq := range tc.waiting {
				s, _ = agentsession.Step(s, agentsession.Input{Seq: seq, Wake: true})
			}
			r := agentsession.Reply{Seq: 9, Turn: 1, Step: 2, RequestSeq: 7, Final: !tc.stop}
			s, effects := agentsession.Step(s, r)
			code := agentsession.CodeDone
			if tc.stop {
				code = agentsession.CodeCostLimit
				s, _ = agentsession.Step(s, agentsession.LimitReached{Turn: 1})
				s, effects = agentsession.Step(s, agentsession.CancelApplied{Seq: 10, Turn: 1, Code: code})
			}
			if len(effects) != 1 {
				t.Fatalf("effects %v; want exactly one turn end", effects)
			}
			end, ok := effects[0].(agentsession.EndTurn)
			if !ok || end.Code != code || !slices.Equal(end.Inputs, []int64{1, 7}) {
				t.Fatalf("effects %v; want %s with inputs 1 and 7", effects, code)
			}
			s, effects = agentsession.Step(s, agentsession.TurnEnded{Seq: 11, Turn: 1, Code: code})
			if len(tc.waiting) == 0 {
				if s.Phase != agentsession.Idle || len(effects) != 0 {
					t.Fatalf("turn restarted on a consumed input: %v", effects)
				}
				return
			}
			start, ok := effects[0].(agentsession.StartTurn)
			if !ok || !slices.Equal(start.Inputs, tc.waiting) {
				t.Fatalf("next turn effects %v; want only the input that arrived after the request", effects)
			}
		})
	}
}

func TestStepLimitRequeuesInputsNotSentToTheModel(t *testing.T) {
	s := agentsession.State{Seq: 7, Phase: agentsession.Running, Calling: true, Turn: 1,
		Step: 3, Started: []int64{1}, Joined: []int64{7}}
	s, effects := agentsession.Step(s, agentsession.Reply{Seq: 8, Turn: 1, Step: 3, Fault: agentsession.FaultStepLimit})
	if len(effects) != 1 {
		t.Fatalf("step-limit effects %v; want a turn end", effects)
	}
	end, ok := effects[0].(agentsession.EndTurn)
	if !ok || end.Code != agentsession.CodeStepLimit || !slices.Equal(end.Inputs, []int64{1}) {
		t.Fatalf("step-limit effects %v; want only input 1 in the end record", effects)
	}
	_, effects = agentsession.Step(s, agentsession.TurnEnded{Seq: 9, Turn: 1, Code: agentsession.CodeStepLimit})
	if len(effects) != 1 {
		t.Fatalf("after step-limit end: effects %v; want a new turn", effects)
	}
	start, ok := effects[0].(agentsession.StartTurn)
	if !ok || start.Turn != 2 || !slices.Equal(start.Inputs, []int64{7}) {
		t.Fatalf("after step-limit end: effects %v; want turn 2 with input 7", effects)
	}
}
