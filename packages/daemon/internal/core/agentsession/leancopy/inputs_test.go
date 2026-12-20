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
// record of its turn must list it exactly once, or the state must still hold it (taken, joined or
// waiting). It also checks what each EndTurn lists: the inputs a reply's request held, which the
// state keeps as taken.
func auditInputs(step stepFn, name string, r run) inputAudit {
	var (
		out      inputAudit
		admitted []int64
		listedAt = map[int64]int{}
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
			// The log's turn_ended body lists the turn's inputs by the rule its code sets.
			if !s.Lost && e.Seq > s.Seq && s.Phase != agentsession.Idle && e.Turn == s.Turn {
				record := append(slices.Clone(s.Started), s.Taken...)
				if e.Code != agentsession.CodeCostLimit && s.Session != agentsession.SessionClosing {
					record = append(record, s.Joined...)
				}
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
				}
			}
		}
		for _, effect := range effects {
			end, ok := effect.(agentsession.EndTurn)
			if !ok {
				continue
			}
			// The turn's end lists the inputs that started it, those a reply's request held, and
			// those of a later call unless they wait again.
			want := append(slices.Clone(next.Started), next.Taken...)
			if end.Code != agentsession.CodeCostLimit && next.Session != agentsession.SessionClosing {
				want = append(want, next.Joined...)
			}
			if !slices.Equal(end.Inputs, want) {
				out.faults = append(out.faults, fmt.Sprintf(
					"%s, events[%d] %s: the turn's end lists %v, and its rule lists %v",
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
	cut := func(code agentsession.TurnCode, from agentsession.State) bool {
		return code == agentsession.CodeCancelled && len(from.Joined) > 0 &&
			from.Session != agentsession.SessionClosing
	}
	out := make([]agentsession.Effect, len(effects))
	for i, effect := range effects {
		if end, ok := effect.(agentsession.EndTurn); ok && cut(end.Code, next) {
			end.Inputs = append(slices.Clone(next.Started), next.Taken...)
			effect = end
		}
		out[i] = effect
	}
	if len(out) == 0 {
		out = nil
	}
	if te, ok := e.(agentsession.TurnEnded); ok && cut(te.Code, s) && s.Phase != agentsession.Idle &&
		te.Turn == s.Turn && te.Seq > s.Seq && !s.Lost {
		next.Waiting = append(slices.Clone(s.Joined), next.Waiting...)
	}
	return next, out
}

// Every committed wake input of the generated valid runs and of the saved schedules is listed by
// exactly one turn_ended or still held by the session; every EndTurn lists what its code's rule
// lists. The same check fails on a step that returns a cancelled turn's joined inputs to the
// waiting list.
func TestNoInputLost(t *testing.T) {
	var real, planted inputAudit
	check := func(name string, r run) {
		got := auditInputs(agentsession.Step, name, r)
		real.faults = append(real.faults, got.faults...)
		real.admitted += got.admitted
		real.listed += got.listed
		got = auditInputs(stepCancelReturnsInputs, name, r)
		planted.faults = append(planted.faults, got.faults...)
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
	if len(planted.faults) == 0 {
		t.Fatal("the planted step that returns a cancelled turn's joined inputs to the waiting list passes the check")
	}
	t.Logf("followed %d wake inputs, %d listed by a turn_ended; the planted step broke the rule %d times, first: %s",
		real.admitted, real.listed, len(planted.faults), planted.faults[0])
}
