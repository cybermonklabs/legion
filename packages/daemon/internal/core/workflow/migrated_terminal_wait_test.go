package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func TestTerminalChildWaitLeavesAnotherTasksAgentFree(t *testing.T) {
	t.Parallel()
	for _, phase := range []Phase{Retro, Merging} {
		t.Run(string(phase), func(t *testing.T) {
			s := freedReviewer()
			s.Tasks[1].State = TaskAwaitingChildren
			s.Tasks[1].At = 2
			s.Tasks[0].Line[3].Agent, s.AgentWaiters[0].Agent = "shared", "shared"
			terminal := LineStep{Phase: phase, Role: Implementer, Claim: cImplementer, Agent: "shared"}
			if phase == Merging {
				terminal = LineStep{Phase: Merging, Role: Merger, Claim: cMerger}
			}
			s.Tasks[1].Line = []LineStep{{Phase: Implementing, Role: Implementer, Claim: cImplementer, Agent: "shared", Implements: true}, terminal}
			s.ChildrenWait = ChildrenWait{Owner: s.Tasks[1].ID, Start: phase, Since: 150, Children: []string{"LEG-8"}}
			next, effects := Step(s, NewAgentAvailable(300, s.Generation))
			starts := 0
			for _, e := range effects {
				if e.Kind != EffectOweTask {
					continue
				}
				if e.Owe.Task != "a" || e.Owe.Place != 4 || e.Owe.Role != Reviewer || e.Owe.Claim != cReviewer || e.Owe.Entry != 1 {
					t.Fatalf("want the start of a/4/reviewer/1 only; got %s", encoded(effects))
				}
				starts++
			}
			if starts != 1 || next.Tasks[0].Wait != "" || next.Tasks[1].State != TaskAwaitingChildren || next.Tasks[1].At != 2 || next.ChildrenWait.Owner != s.ChildrenWait.Owner || next.ChildrenWait.Start != phase {
				t.Fatalf("want a's reviewer started once and the terminal wait still on %s; got tasks %s, wait %s, effects %s",
					s.ChildrenWait.Owner, encoded(next.Tasks), encoded(next.ChildrenWait), encoded(effects))
			}
			if _, again := Step(next, NewAgentAvailable(400, s.Generation)); slices.ContainsFunc(again, func(e Effect) bool { return e.Kind == EffectOweTask }) {
				t.Fatalf("repeat agent-available started work again: %s", encoded(again))
			}
		})
	}
}

func TestMigratedRetroKeepsItsOwedEntryThroughSettleAndDelivery(t *testing.T) {
	t.Parallel()
	s := atReviewing(DecisionApproved, "h2")
	s.Tasks[0].At = 5
	s.Runs = append(s.Runs, run(5, Implementer, cImplementer, 2))
	opened := openRun(3, 5, Implementer, cImplementer, 2)
	s.OpenRuns = []OpenRun{opened}
	s.Owed = []Owed{{Effect: 7, Claim: cImplementer, Task: "a", Place: 5, Role: Implementer, Entry: 2}}
	s.LastEffect = 8

	t.Run("linger_still_ends_the_open_run", func(t *testing.T) {
		lingering := with(s, func(s *State) { s.Lingers = true })
		next, effects := Step(lingering, NewSettle(300))
		if len(effects) != 2 || effects[0].Kind != EffectMoot || effects[0].Moot.Kind != ObligationStep ||
			effects[0].Moot.Subject != "LEG-7/a/5/implementer/2" || effects[0].Moot.Episode != 7 || effects[0].Moot.By != core.RunEnd ||
			effects[1].Kind != EffectEndStep || effects[1].Step.Entry != 2 || effects[1].Step.Result != ResultStopped ||
			len(next.Owed) != 0 || len(next.OpenRuns) != 0 {
			t.Fatalf("linger must end the open run of a/5/implementer/2 and moot its episode 7; got %s", encoded(effects))
		}
	})

	next, effects := Step(s, NewSettle(300))
	if len(effects) != 0 || !slices.Equal(next.Owed, s.Owed) || !slices.Equal(next.OpenRuns, []OpenRun{opened}) {
		t.Fatalf("settle must keep the pending a/5/implementer/2 without a new start; got owed %s, open %s, effects %s",
			encoded(next.Owed), encoded(next.OpenRuns), encoded(effects))
	}
	event := NewDelivered(400, 7)
	delivered, effects := Step(next, event)
	if want := closeStep(9, "LEG-7/a/5/implementer/2", 7, core.Delivered); !slices.EqualFunc(effects, []Effect{want}, func(a, b Effect) bool {
		return a.ID == b.ID && a.Kind == b.Kind && a.Close == b.Close
	}) || len(delivered.Owed) != 0 || !slices.Equal(delivered.OpenRuns, []OpenRun{opened}) {
		t.Fatalf("delivery must consume a/5/implementer/2 once at episode 7, keeping its run; got owed %s, open %s, effects %s",
			encoded(delivered.Owed), encoded(delivered.OpenRuns), encoded(effects))
	}
	if _, again := Step(delivered, event); len(again) != 0 {
		t.Fatalf("repeat delivery changed the workflow again: %s", encoded(again))
	}
}
