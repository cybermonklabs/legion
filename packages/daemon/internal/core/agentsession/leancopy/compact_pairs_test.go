package leancopy_test

import (
	"fmt"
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
// the step planned it, read from the events, not from the state's Opened) and before the seq of the
// call's first tool_result in the run. Only a call with no result in the run ends at the event that
// closed it in the step's state (the cancel_applied or turn_ended that closed it unstarted, or the
// limit), so a step that closes a call too early cannot hide its result. A call planned at two
// replies is left out, as is one the run never closes.
func compactionSplits(step stepFn, r run) pairCheck {
	var (
		out      pairCheck
		madeBy   = map[agentsession.CallID]int64{}
		twice    = map[agentsession.CallID]bool{}
		resultAt = map[agentsession.CallID]int64{}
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
		case agentsession.ToolResult:
			if _, made := madeBy[e.Call]; made {
				if _, seen := resultAt[e.Call]; !seen {
					resultAt[e.Call] = e.Seq
				}
			}
		}
		for id := range madeBy {
			if _, seen := closedAt[id]; !seen && !open(next.Calls, id) && open(s.Calls, id) {
				switch e := e.(type) {
				case agentsession.ToolResult:
					closedAt[id] = e.Seq
				case agentsession.CancelApplied:
					closedAt[id] = e.Seq
				case agentsession.TurnEnded:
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
			result, done := resultAt[id]
			if !done {
				result, done = closedAt[id]
			}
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

// No Compact the step emits over the generated valid runs covers the reply that made a call and not
// the call's result, judged from the events alone, and the runs reach the case of a compaction asked
// for between a reply and its tool_planned.
func TestCompactKeepsEachCallWithItsReply(t *testing.T) {
	var real pairCheck
	for seed := seedBase; seed < seedBase+seedCount; seed++ {
		got := compactionSplits(agentsession.Step, generateValid(seeded(seed), runLength))
		real.checked += got.checked
		real.between += got.between
		real.violations = append(real.violations, got.violations...)
	}
	for _, v := range real.violations {
		t.Error(v)
	}
	if real.checked == 0 || real.between == 0 {
		t.Fatalf("UNKNOWN: the runs checked %d pairs and reached the case of a compaction between a reply and its tool_planned %d times, so the check saw nothing",
			real.checked, real.between)
	}
	t.Logf("checked %d pairs, %d compactions between a reply and its tool_planned", real.checked, real.between)
}
