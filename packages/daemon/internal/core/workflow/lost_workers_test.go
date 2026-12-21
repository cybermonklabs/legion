package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// Only the end of a step's worker's session writes the points the core keeps of lost workers
// (keepLost): every other event, whatever it decides, leaves State.LostWorkers as it found them.
// The copy's restart bound reads that frame (Workflow.step_lostWorkers, S6LostFrame.lean). The
// control: a lost worker's end adds its point, so the comparison sees a change where one happens.
func TestOnlyALostWorkerWritesTheLostWorkers(t *testing.T) {
	t.Parallel()
	points := []LostWorker{{Claim: "t", Task: "a", Place: 3, Entry: 1, At: 100, N: 1}, {Claim: "i", Task: "a", Place: 2, Entry: 1, At: 150, N: 1}}
	states := map[string]State{"held for its agent": heldA(t)}
	for place := int64(1); place <= 6; place++ {
		states["at place "+string(rune('0'+place))] = s6At(place)
	}
	fresh := testerRetry()
	fresh.Fresh = true
	events := map[string]Event{
		"a tester's report":       NewReport(200, Report{Key: "handoff:t:1", Claim: "t", Role: Tester, Task: "a", Generation: 3, Serving: 3, Entry: 1, Commit: "h2"}),
		"a delivery":              NewDelivered(200, 1),
		"a work point":            NewWorkPoint(200, "start", "a", 1),
		"a settle":                NewSettle(200),
		"a settle's start again":  NewSettleStartAgain(200, "a", 3, 1, Tester),
		"a tester's move back":    NewBackward(200, testerBack()),
		"an owner's move back":    NewBackward(200, ownerBack(Planning, 1)),
		"a retry":                 NewRetry(200, testerRetry()),
		"a fresh retry":           NewRetry(200, fresh),
		"an implementer's retry":  NewRetry(200, Retry{Role: Implementer, Claim: "i", Reason: "again", Fresh: true}),
		"an agent available":      NewAgentAvailable(200, 3),
		"an await of the agent":   NewAwaitAgent(200, Owe{Claim: "t", Role: Tester, Task: "a", Place: 3, Phase: Testing, Entry: 1}),
		"a pull request's change": NewPullRequest(200, PullRequestEvent{Task: "a", PullRequest: PullRequest{State: PullRequestOpen, Head: "h3"}, Own: true}),
	}
	for sname, s := range states {
		s.LostWorkers = slices.Clone(points)
		for ename, e := range events {
			if next, _ := Step(s, e); !reflect.DeepEqual(next.LostWorkers, points) {
				t.Errorf("%s %s: the points kept became %+v, want %+v as they stood", ename, sname, next.LostWorkers, points)
			}
		}
	}
	s := s6At(3)
	s.LostWorkers = slices.Clone(points)
	if next, _ := Step(s, NewWorkerLost(200, WorkerLost{Claim: "t", Role: Tester, Limit: 3})); len(next.LostWorkers) != len(points)+1 {
		t.Fatalf("the control: the tester's lost session kept %+v, want its point added to %+v", next.LostWorkers, points)
	}
}
