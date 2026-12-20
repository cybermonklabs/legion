package leancopy_test

import (
	"fmt"
	"math"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// pairCheck is what compactionSplits found in one run.
type pairCheck struct {
	violations []string
	// checked counts the pairs of a Compact and a call whose reply and result the run holds.
	checked int
	// between counts the Compacts emitted while a call stood between its reply and its tool_planned.
	between int
}

// compactionSplits feeds a run's events to step and checks each Compact it emits against the
// events: no CoversTo may lie at or after the seq of the reply that made a call (the Reply at which
// the step planned it, read from the events, not from the state's Opened) and before the seq of
// the event that closed the call: its tool_result, the cancel_applied that closed it unstarted, or
// for a limit the seq the limit came at. A call planned at two replies is left out, as is one the
// run never closes.
func compactionSplits(step stepFn, r run) pairCheck {
	var (
		out      pairCheck
		madeBy   = map[agentsession.CallID]int64{}
		twice    = map[agentsession.CallID]bool{}
		closedAt = map[agentsession.CallID]int64{}
		planned  = map[agentsession.CallID]bool{}
		covers   []int64
	)
	s := r.start
	for _, e := range r.events {
		next, effects := step(s, e)
		switch e := e.(type) {
		case agentsession.Reply:
			for _, effect := range effects {
				if p, ok := effect.(agentsession.PlanTool); ok {
					if _, seen := madeBy[p.Call]; seen {
						twice[p.Call] = true
					}
					madeBy[p.Call] = e.Seq
				}
			}
		case agentsession.ToolPlanned:
			planned[e.Call] = true
		}
		for id := range madeBy {
			if _, seen := closedAt[id]; !seen && !open(next.Calls, id) && open(s.Calls, id) {
				switch e := e.(type) {
				case agentsession.ToolResult:
					closedAt[id] = e.Seq
				case agentsession.CancelApplied:
					closedAt[id] = e.Seq
				default:
					closedAt[id] = s.Seq
				}
			}
		}
		for _, effect := range effects {
			c, ok := effect.(agentsession.Compact)
			if !ok {
				continue
			}
			covers = append(covers, c.CoversTo)
			for id := range madeBy {
				if !planned[id] {
					out.between++
					break
				}
			}
		}
		s = next
	}
	for _, b := range covers {
		for id, reply := range madeBy {
			result, done := closedAt[id]
			if twice[id] || !done {
				continue
			}
			out.checked++
			if reply <= b && b < result {
				out.violations = append(out.violations,
					fmt.Sprintf("Compact up to %d lies between the reply at %d that made %s and its result at %d", b, reply, id, result))
			}
		}
	}
	return out
}

// open says that the calls hold id and it is not done.
func open(calls []agentsession.Call, id agentsession.CallID) bool {
	for _, c := range calls {
		if c.ID == id {
			return c.Status != agentsession.Done
		}
	}
	return false
}

type stepFn func(agentsession.State, agentsession.Event) (agentsession.State, []agentsession.Effect)

// stepOpenedAtPlanned is the gap ImplA1 found in the Quint model, planted in the Go step: a call counts
// as opened at its tool_planned, not at the reply that made it, so a compaction asked for between
// the two may cover the reply and leave the result after it.
func stepOpenedAtPlanned(s agentsession.State, e agentsession.Event) (agentsession.State, []agentsession.Effect) {
	next, effects := agentsession.Step(s, e)
	calls := slices.Clone(next.Calls)
	for i := range calls {
		if tp, ok := e.(agentsession.ToolPlanned); ok && calls[i].ID == tp.Call && calls[i].Opened == math.MaxInt64 {
			calls[i].Opened = tp.Seq
		}
		if calls[i].Status == agentsession.Planning {
			calls[i].Opened = math.MaxInt64
		}
	}
	next.Calls = calls
	return next, effects
}

// No Compact the step emits over the generated runs covers the reply that made a call and not the
// call's result, judged from the events alone; the runs reach ImplA1's case (a compaction asked
// for between a reply and its tool_planned); and the same check fails on a step that counts a call
// as opened at its tool_planned.
func TestCompactKeepsEachCallWithItsReply(t *testing.T) {
	var real, planted pairCheck
	for seed := seedBase; seed < seedBase+seedCount; seed++ {
		r := generate(seeded(seed), runLength)
		got := compactionSplits(agentsession.Step, r)
		real.checked += got.checked
		real.between += got.between
		real.violations = append(real.violations, got.violations...)
		planted.violations = append(planted.violations, compactionSplits(stepOpenedAtPlanned, r).violations...)
	}
	for _, v := range real.violations {
		t.Error(v)
	}
	if real.checked == 0 || real.between == 0 {
		t.Fatalf("UNKNOWN: the runs checked %d pairs and reached the case of a compaction between a reply and its tool_planned %d times, so the check saw nothing",
			real.checked, real.between)
	}
	if len(planted.violations) == 0 {
		t.Fatal("the planted step that counts a call as opened at its tool_planned passes the check")
	}
	t.Logf("checked %d pairs, %d compactions between a reply and its tool_planned; the planted step failed %d times, first: %s",
		real.checked, real.between, len(planted.violations), planted.violations[0])
}
