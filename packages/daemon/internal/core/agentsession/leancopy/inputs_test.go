package leancopy_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core/agentsession"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/agentsession/leancopy"
)

type inputAudit struct {
	faults           []string
	admitted, listed int
}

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
					record = append(slices.Clone(s.Started), s.Taken...)
					if e.Code != agentsession.CodeCostLimit && s.Session != agentsession.SessionClosing {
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

func stepRecomputesAtRecord(s agentsession.State, e agentsession.Event) (agentsession.State, []agentsession.Effect) {
	next, effects := agentsession.Step(s, e)
	te, ok := e.(agentsession.TurnEnded)
	if !ok || s.Lost || te.Seq <= s.Seq || s.Phase != agentsession.Ending || te.Turn != s.Turn {
		return next, effects
	}
	if te.Code == agentsession.CodeCostLimit || s.Session == agentsession.SessionClosing {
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
