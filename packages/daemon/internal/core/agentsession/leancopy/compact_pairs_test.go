package leancopy_test

import (
	"fmt"
	"math"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core/agentsession"
)

type pairCheck struct {
	violations []string
	checked    int
	between    int
}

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

func open(calls []agentsession.Call, id agentsession.CallID) bool {
	for _, c := range calls {
		if c.ID == id {
			return c.Status != agentsession.Done
		}
	}
	return false
}

type stepFn func(agentsession.State, agentsession.Event) (agentsession.State, []agentsession.Effect)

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

func stepCancelClosesStarted(s agentsession.State, e agentsession.Event) (agentsession.State, []agentsession.Effect) {
	next, effects := agentsession.Step(s, e)
	if ca, ok := e.(agentsession.CancelApplied); ok && !s.Lost && s.Cancel == agentsession.Cancelling &&
		ca.Turn == s.Turn && ca.Seq > s.Seq {
		calls := slices.Clone(next.Calls)
		for i := range calls {
			if calls[i].Status == agentsession.Started {
				calls[i].Status = agentsession.Done
				calls[i].Closed = ca.Seq
			}
		}
		next.Calls = calls
	}
	return next, effects
}

// No Compact the step emits over the generated valid runs covers the reply that made a call and not
// the call's result, judged from the events alone; the runs reach the case of a compaction asked
// for between a reply and its tool_planned; and the same check fails on a step that counts a call
// as opened at its tool_planned, and on one that closes started calls at cancel_applied.
func TestCompactKeepsEachCallWithItsReply(t *testing.T) {
	var real pairCheck
	planted := map[string][]string{}
	faults := map[string]stepFn{"opened at tool_planned": stepOpenedAtPlanned,
		"cancel_applied closes started calls": stepCancelClosesStarted}
	for seed := seedBase; seed < seedBase+seedCount; seed++ {
		r := generateValid(seeded(seed), runLength)
		got := compactionSplits(agentsession.Step, r)
		real.checked += got.checked
		real.between += got.between
		real.violations = append(real.violations, got.violations...)
		for name, step := range faults {
			planted[name] = append(planted[name], compactionSplits(step, r).violations...)
		}
	}
	for _, v := range real.violations {
		t.Error(v)
	}
	if real.checked == 0 || real.between == 0 {
		t.Fatalf("UNKNOWN: the runs checked %d pairs and reached the case of a compaction between a reply and its tool_planned %d times, so the check saw nothing",
			real.checked, real.between)
	}
	for name := range faults {
		if len(planted[name]) == 0 {
			t.Errorf("the planted step (%s) passes the check", name)
			continue
		}
		t.Logf("the planted step (%s) failed %d times, first: %s", name, len(planted[name]), planted[name][0])
	}
	t.Logf("checked %d pairs, %d compactions between a reply and its tool_planned", real.checked, real.between)
}
