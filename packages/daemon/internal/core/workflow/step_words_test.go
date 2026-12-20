package workflow

import (
	"strings"
	"testing"
)

// A fail that names the owner's acceptance after its step is refused in the engine's words
// (returnStep with failReport, workflow/line.go:811-838 at origin/main 2847aebb), which name that
// step by its plan's word, acceptance, and not by its line's role, the architect (stepWord). The
// control is the step before the owner's: the tester's own step, named by its role either way.
func TestAFailNamesTheOwnersAcceptanceByItsPlanWord(t *testing.T) {
	t.Parallel()
	task := Task{ID: "a", At: 3, State: TaskRunning, Line: []LineStep{
		{Phase: Planning, Role: Planner, Claim: cPlanner},
		{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
		{Phase: Testing, Role: Tester, Claim: cTester},
		{Phase: Accepting, Role: Architect, Claim: owner, Type: "acceptance", Owner: true},
	}}
	const want = "returnTo is 4, and step 4 (acceptance) of task a of LEG-7 is not before step 3 (tester), the step that failed; " +
		"send the fail again naming an earlier step, or without returnTo; this report moved nothing"
	if got := returnRefusal(issueKey, task, 3, Testing, 4); got != want {
		t.Errorf("the tester's fail naming the owner's acceptance is refused\n%q\nwant\n%q", got, want)
	}
	const control = "returnTo is 3, and step 3 (tester) of task a of LEG-7 is not before step 3 (tester), the step that failed; " +
		"send the fail again naming an earlier step, or without returnTo; this report moved nothing"
	if got := returnRefusal(issueKey, task, 3, Testing, 3); got != control {
		t.Errorf("the tester's fail naming its own step is refused\n%q\nwant\n%q", got, control)
	}
}

// A parent moved back out of merging, held before its retro for the issue beneath it, is told the
// move that held it (the engine's retroHeldNotice, workflow/retro_hold.go:56-68): the hold sets the
// move on the task (RetroHeldMovedBack), the settle's later tell of another hold for the same run
// reads it, and the release clears it. The control is the same hold entered by the pass of the
// parent's last step, which each tell names so.
func TestARetroHoldToldAgainKeepsTheMoveThatHeldIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		movedBack bool
		entered   string
	}{
		{"a move back out of merging", true, "LEG-7 moved back from merging, and Legion holds it before its retro while "},
		{"the pass of the last step", false, "LEG-7 passed its last step, and Legion holds it before its retro while "},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			line := []LineStep{
				{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
				{Phase: Reviewing, Role: Reviewer, Claim: cReviewer},
				{Phase: Retro, Role: Implementer, Claim: cImplementer},
				{Phase: Merging, Role: Merger, Claim: cMerger},
			}
			s := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Beneath: []string{"LEG-9"},
				Tasks: []Task{{ID: "a", Line: line, At: 3, State: TaskRunning}}}
			st := &stepping{s: s, at: 200}
			if !st.holdsStart(st.s.Tasks[0], c.movedBack, Handoff{}, "", Notice{}) {
				t.Fatal("the entry of the retro with LEG-9 beneath the parent did not hold it")
			}
			held := st.s
			if got := held.Tasks[0]; got.State != TaskHeldForChildren || got.RetroHeldMovedBack != c.movedBack {
				t.Fatalf("the hold left task a %s with RetroHeldMovedBack %v, want held for its children with %v", got.State, got.RetroHeldMovedBack, c.movedBack)
			}
			if words := retroHeldNoticeWords(st.effects); len(words) != 1 || !strings.HasPrefix(words[0], c.entered+"these issues beneath it are still in the workflow: LEG-9.") {
				t.Fatalf("the hold told %q, want one notice starting %q", words, c.entered)
			}

			held.Beneath, held.OpenChildren = nil, []OpenChild{{Key: "LEG-11", Status: "backlog"}}
			retold, effects := Step(held, NewSettle(300))
			if got := retold.Tasks[0]; got.State != TaskHeldForChildren || got.RetroHeldMovedBack != c.movedBack {
				t.Fatalf("the settle left task a %s with RetroHeldMovedBack %v, want held with %v", got.State, got.RetroHeldMovedBack, c.movedBack)
			}
			if words := retroHeldNoticeWords(effects); len(words) != 1 || !strings.HasPrefix(words[0], c.entered+"these Dispatch children of it are open: LEG-11 (backlog).") {
				t.Fatalf("the settle's later tell told %q, want one notice starting %q", words, c.entered)
			}

			retold.OpenChildren = nil
			released, _ := Step(retold, NewSettle(400))
			if got := released.Tasks[0]; got.State != TaskRunning || got.RetroHeldMovedBack {
				t.Fatalf("the release left task a %s with RetroHeldMovedBack %v, want running with none", got.State, got.RetroHeldMovedBack)
			}
		})
	}
}

// retroHeldNoticeWords is the words of each retro-held notice of effects.
func retroHeldNoticeWords(effects []Effect) []string {
	var words []string
	for _, e := range effects {
		if e.Kind == EffectNotice && e.Notice.Kind == NoticeRetroHeld {
			words = append(words, e.Notice.Why)
		}
	}
	return words
}
