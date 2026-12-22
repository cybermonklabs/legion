package workflow

import (
	"slices"
	"testing"
)

func TestChangedWorkReturnsToOwnerAcceptanceAfterTheStaleChecks(t *testing.T) {
	t.Parallel()
	const place = 4
	start := with(abAtMerge(abYes("h2")), func(s *State) {
		s.Tasks[0].Line[place-1] = LineStep{Phase: Accepting, Role: Architect, Owner: true}
		s.Rows[3] = Row{Task: "a", Place: place, Role: Architect, Commit: "h2", Completed: 150}
		s.Runs = slices.DeleteFunc(s.Runs, func(run Run) bool { return run.Role == Reviewer })
	})
	forward, effects := rrStep(t, start, abChange(abGitHub("h3"), "synchronize", false))
	if standing(forward.Tasks[0]) != Merging || rrOwed(effects, Tester, 3) != 0 {
		t.Fatalf("base merge moved the task or restarted testing: task %+v, effects %v", forward.Tasks[0], effectKinds(effects))
	}
	if rowAt(forward.Rows, "a", place, Architect).Completed != 150 {
		t.Fatal("base merge cleared the owner's acceptance")
	}

	moved, effects := rrStep(t, start, abChange(abGitHub("h3"), "synchronize", true))
	owe := rrOwed(effects, Tester, 3)
	if standing(moved.Tasks[0]) != Merging || owe == 0 {
		t.Fatalf("changed work must rerun testing before acceptance; task %+v, effects %v", moved.Tasks[0], effectKinds(effects))
	}
	moved, _ = rrStep(t, moved, NewDelivered(310, owe))
	pass := testerPass()
	pass.Key, pass.Entry, pass.Commit, pass.Body = "tester-rerun-h3", 2, "h3", `{"head":"h3","verdict":"pass"}`
	got, effects := rrStep(t, moved, NewReport(320, pass))
	if task := got.Tasks[0]; standing(task) != Accepting || task.At != place || len(task.Reruns) != 0 {
		t.Fatalf("after testing the changed head, task is at %s/%d with reruns %v; want its owner acceptance at place %d",
			standing(task), task.At, task.Reruns, place)
	}
	if row := rowAt(got.Rows, "a", place, Architect); row.Completed != 0 {
		t.Fatalf("the new acceptance visit kept completion from the old head: %+v", row)
	}
	if slices.ContainsFunc(effects, func(e Effect) bool {
		return (e.Kind == EffectOweTask || e.Kind == EffectAwaitAgent) && e.Owe.Task == "a" && e.Owe.Place == place
	}) {
		t.Fatalf("owner acceptance was queued as a worker rerun: %v", effectKinds(effects))
	}
}
