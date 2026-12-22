package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// S5 (INFRA-3570): the core takes, once, the merge GitHub already made of the pull request its task's
// own run selected (Task.DepartingPull, else the task's branch-ranked row), and keeps the taken
// merge as evidence that the task's work is on main (Task.TakenMerge).
//
// The several-merge base's early-versus-final split (an early take marks only its task done; only
// the issue-final take enters verifying, and only it waits for a link or boot hold) is its commit
// 3's. Until it lands every take here stands its task in verifying and CloseHeld holds every take,
// so these tests read a taken task through isDone and hold only the issue-final shape.

var s5Key7 = PullRequestKey{Repo: "o/r", Number: 7}

// s5Step applies e to s and fails the test where the step refused it.
func s5Step(t *testing.T, s State, e Event) (State, []Effect) {
	t.Helper()
	next, effects := Step(s, e)
	for _, f := range effects {
		if f.Kind == EffectRefuse {
			t.Fatalf("event %s was refused: %+v", e.Kind, f.Refuse)
		}
	}
	return next, effects
}

// s5MergeStanding is task a standing at its merge (place 6) with its own pull request o/r#7 merged to
// main, which its merge run (open, entry 5, under a claim the current line would not give a new
// merger) selected, and whose branch ranks the same row.
func s5MergeStanding() State {
	return with(atRetro(), func(s *State) {
		s.PullRequest = PullRequest{Repo: "o/r", Number: 7, Task: "a", State: PullRequestMerged, Head: "h2"}
		a := &s.Tasks[0]
		a.At = 6
		a.PullRepo, a.PullNumber, a.PullState, a.PullHead = "o/r", 7, PullRequestMerged, "h2"
		a.DepartingPull = MergeEntryPull{Known: true, Key: s5Key7, State: PullRequestMerged}
		s.Runs = append(s.Runs, run(6, Merger, "merge-run", 5))
		s.OpenRuns = []OpenRun{{Generation: 3, Task: "a", Place: 6, Role: Merger, Claim: "merge-run", Entry: 5}}
	})
}

// s5MergeStep is the take's record of a's merge step in s5MergeStanding: its task, place and role,
// and the claim the line gives the step (claimOf), as the take at the move into the merge names it.
// The take names no run: the engine ends the run that stands at the step itself (Engine.TakeMerge
// takes the task and the place alone), so neither the open run's claim nor its entry or generation
// is the take's.
var s5MergeStep = StepRecord{Task: "a", Place: 6, Role: Merger, Claim: cMerger}

func s5MergeFact(cause string, pr PullRequest) Event {
	return NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: pr, Cause: cause})
}

func s5RequireTake(t *testing.T, effects []Effect, want PullRequestKey) Effect {
	t.Helper()
	var takes []Effect
	for _, f := range effects {
		if f.Kind == EffectTakeMerge {
			takes = append(takes, f)
		}
	}
	if len(takes) != 1 || takes[0].Merge != want {
		t.Fatalf("take effects = %+v, want one take of %+v; effect kinds = %v", takes, want, effectKinds(effects))
	}
	return takes[0]
}

func s5RequireNoTake(t *testing.T, effects []Effect) {
	t.Helper()
	if slices.Contains(effectKinds(effects), EffectTakeMerge) {
		t.Fatalf("unexpected merge take: %+v", effects)
	}
}

// s5Sibling is task b, running at its testing step on its own merged pull request o/r#8: work of the
// issue that a take of a's merge must leave alone.
func s5Sibling() Task {
	return Task{ID: "b", At: 1, State: TaskRunning, Line: []LineStep{{Phase: Testing, Role: Tester}, {Phase: Merging, Role: Merger}},
		PullState: PullRequestMerged, PullRepo: "o/r", PullNumber: 8}
}

func TestAnOwnMergeObservationTakesOnlyItsMergingTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, cause string
		change      func(*State, *PullRequest)
		takes       bool
		// witness: the own merge to main observed outside the merge place keeps o/r#7 as the
		// task's witness that its work is on main, with no take (earlyOwnMerge).
		witness bool
	}{
		{name: "own merge", cause: CauseMerge, takes: true},
		{name: "own merge at a batch's trigger", cause: CauseMergeBatch, takes: true},
		{name: "recheck of the selected merge", cause: CauseMergeRecheck, takes: true},
		{name: "lingering member", cause: CauseMerge, change: func(s *State, _ *PullRequest) { s.Lingers = true }, takes: true},
		{name: "held at its merge place", cause: CauseMerge, change: func(s *State, _ *PullRequest) { s.Tasks[0].State = TaskHeld }, takes: true},
		{name: "linked merge of the same number", cause: CauseMerge, change: func(s *State, pr *PullRequest) {
			pr.Repo, pr.Task = "o/other", ""
			s.Linked = []PullRequest{*pr}
		}},
		{name: "another task's pull request", cause: CauseMerge, change: func(_ *State, pr *PullRequest) {
			pr.Number, pr.Task = 8, "b"
		}},
		{name: "before its merge", cause: CauseMerge, change: func(s *State, _ *PullRequest) {
			s.Tasks[0].At, s.OpenRuns = 5, nil
		}, witness: true},
		{name: "held with no known place", cause: CauseMerge, change: func(s *State, _ *PullRequest) {
			s.Tasks[0].At, s.Tasks[0].State, s.OpenRuns = 0, TaskHeld, nil
		}, witness: true},
		{name: "stacked", cause: CauseMerge, change: func(s *State, pr *PullRequest) {
			pr.MergedIntoIssueBase, s.PullRequest.MergedIntoIssueBase, s.Tasks[0].PullMergedIntoIssueBase = true, true, true
			s.Tasks[0].DepartingPull.MergedIntoIssueBase = true
		}},
		{name: "ancestry without a selected main merge", cause: CauseMergeRecheck, change: func(s *State, pr *PullRequest) {
			pr.State, s.PullRequest.State, s.Tasks[0].PullState, s.Tasks[0].DepartingPull.State =
				PullRequestOpen, PullRequestOpen, PullRequestOpen, PullRequestOpen
			s.Tasks[0].PassedHead, s.Tasks[0].PassedHeadOnMain = "h2", true
		}},
		{name: "the gate's own event of the stored merge", cause: ""},
		{name: "already verifying", cause: CauseMerge, change: func(s *State, _ *PullRequest) {
			s.Tasks[0].State, s.OpenRuns = TaskVerifying, nil
		}, witness: true},
		{name: "taken early while its issue runs", cause: CauseMergeRecheck, change: func(s *State, _ *PullRequest) {
			s.Tasks[0].State, s.Tasks[0].TakenMerge, s.OpenRuns = TaskDone, s5Key7, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := s5MergeStanding()
			if !tc.takes {
				s.Tasks = append(s.Tasks, s5Sibling())
			}
			pr := s.PullRequest
			if tc.change != nil {
				tc.change(&s, &pr)
			}
			e := s5MergeFact(tc.cause, pr)
			next, effects := s5Step(t, s, e)
			a := taskIn(t, next, "a")
			if !tc.takes {
				s5RequireNoTake(t, effects)
				before, after := taskIn(t, s, "b"), taskIn(t, next, "b")
				if before.At != after.At || before.State != after.State {
					t.Errorf("unrelated task b changed from %s at %d to %s at %d", before.State, before.At, after.State, after.At)
				}
				taken := s.Tasks[0].TakenMerge
				if tc.witness {
					taken = s5Key7
				}
				if a.State != s.Tasks[0].State || a.At != s.Tasks[0].At || a.TakenMerge != taken {
					t.Errorf("without a take, a is %s at %d with taken merge %+v; want %s at %d with %+v", a.State, a.At, a.TakenMerge,
						s.Tasks[0].State, s.Tasks[0].At, taken)
				}
				return
			}
			f := s5RequireTake(t, effects, s5Key7)
			if !slices.Equal(effectKinds(effects), []EffectKind{EffectTakeMerge}) || f.Step != s5MergeStep {
				t.Errorf("standing take emitted %+v; want only take_merge naming a's merge step %+v, no start, entry or end", effects, s5MergeStep)
			}
			if !isDone(a) || a.At != 6 || a.TakenMerge != s5Key7 {
				t.Fatalf("after the take a is %s at %d with taken merge %+v; want it done at its merge 6, having taken o/r#7", a.State, a.At, a.TakenMerge)
			}
			_, effects = s5Step(t, next, e)
			s5RequireNoTake(t, effects)
		})
	}

	t.Run("the take withdraws only its merger's delivery", func(t *testing.T) {
		t.Parallel()
		s := s5MergeStanding()
		s.Owed = []Owed{{Effect: 9, Task: "a", Place: 6, Role: Merger, Claim: "merge-run", Entry: 5},
			{Effect: 10, Task: "a", Place: 5, Role: Implementer, Claim: cImplementer, Entry: 2}}
		s.LastEffect = 10
		next, effects := s5Step(t, s, s5MergeFact(CauseMerge, s.PullRequest))
		s5RequireTake(t, effects, s5Key7)
		want := core.Moot{Kind: ObligationStep, Subject: "LEG-7/a/6/merger/5", Episode: 9, By: core.RunEnd}
		if !slices.Equal(effectKinds(effects), []EffectKind{EffectMoot, EffectTakeMerge}) || effects[0].Moot != want {
			t.Fatalf("standing take effects = %+v; want the merger's delivery withdrawn as its run's end, then the take", effects)
		}
		if !slices.Equal(next.Owed, s.Owed[1:]) {
			t.Errorf("standing take leaves owed %+v; want only the unrelated delivery %+v", next.Owed, s.Owed[1:])
		}
	})

	t.Run("an issue-final close hold waits, and its recheck takes once", func(t *testing.T) {
		t.Parallel()
		s := s5MergeStanding()
		s.CloseHeld = true
		held, effects := s5Step(t, s, s5MergeFact(CauseMerge, s.PullRequest))
		if !slices.Equal(effectKinds(effects), []EffectKind{EffectTellCloseHolds}) || effects[0].Merge != s5Key7 {
			t.Fatalf("held own merge emitted %+v; want only tell_close_holds of o/r#7", effects)
		}
		if a := held.Tasks[0]; a.State != TaskRunning || a.At != 6 || a.TakenMerge != s5Key7 {
			t.Fatalf("held own merge left a %s at %d with taken merge %+v; want it running at its merge, nothing taken, o/r#7 kept as its witness", a.State, a.At, a.TakenMerge)
		}
		held.CloseHeld = false
		next, effects := s5Step(t, held, s5MergeFact(CauseMergeRecheck, held.PullRequest))
		if f := s5RequireTake(t, effects, s5Key7); f.Step != s5MergeStep || next.Tasks[0].State != TaskVerifying {
			t.Errorf("recheck after the hold cleared took %+v and left a %s; want the take at a's merge step, a verifying the issue", f, next.Tasks[0].State)
		}
		_, effects = s5Step(t, next, s5MergeFact(CauseMergeRecheck, next.PullRequest))
		s5RequireNoTake(t, effects)
	})

	// s5-plan.md:58-60,66: a link or boot hold holds the issue-final take, never an early take that
	// ends only its task.
	t.Run("a close hold does not hold an early take", func(t *testing.T) {
		t.Parallel()
		s := s5MergeStanding()
		s.CloseHeld = true
		s.Tasks = append(s.Tasks, s5Sibling())
		for _, cause := range []string{CauseMerge, CauseMergeRecheck} {
			next, effects := s5Step(t, s, s5MergeFact(cause, s.PullRequest))
			if f := s5RequireTake(t, effects, s5Key7); !slices.Equal(effectKinds(effects), []EffectKind{EffectTakeMerge}) || f.Step != s5MergeStep {
				t.Errorf("%s: early take under a close hold emitted %+v; want only the take at a's merge step", cause, effects)
			}
			if a, b := taskIn(t, next, "a"), taskIn(t, next, "b"); a.State != TaskDone || a.TakenMerge != s5Key7 || b.State != TaskRunning || b.At != 1 {
				t.Errorf("%s: early take left a %s with %+v and b %s at %d; want a done with o/r#7 taken, b still running at 1",
					cause, a.State, a.TakenMerge, b.State, b.At)
			}
		}
	})
}

// s5NoPlanRowsStanding is s5MergeStanding as the loader reads a run with no plan rows: its one task,
// standing at its merge with its own o/r#7 merged to main and selected by its merge run, is task ""
// (corerun/workflowcore's line of today's steps, the engine's noPlanScope), and so are its runs and
// its rows.
func s5NoPlanRowsStanding() State {
	return with(s5MergeStanding(), func(s *State) {
		s.Tasks[0].ID, s.PullRequest.Task = "", ""
		for i := range s.Rows {
			s.Rows[i].Task = ""
		}
		for i := range s.Runs {
			s.Runs[i].Task = ""
		}
		for i := range s.OpenRuns {
			s.OpenRuns[i].Task = ""
		}
	})
}

// S5 (INFRA-3570): the recheck of a task at its merge (merge_recheck) names the task, and the task
// of a run with no plan rows is "", as the engine's recheckMerges names it (TaskScope.taskID). That
// recheck is the task's own: with no hold of the issue's close it takes the merge the task's merge
// run selected, o/r#7, and the task, the issue's last, stands in verifying; while a hold stands it
// tells what holds the close (tell_close_holds) and keeps o/r#7 as the task's witness, as the
// recheck of a planned task does ("an issue-final close hold waits, and its recheck takes once").
//
// The fault it catches: a recheck that reads task "" as the issue-final decision of an issue none of
// whose tasks stands at its merge, under which the task at its merge takes nothing and the hold is
// told nothing: the boot's sweep and the clear of a link never take the merge of a run with no plan
// rows.
func TestARecheckOfTheTaskOfARunWithNoPlanRowsDecidesItsMerge(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		name := "no hold of the close"
		if held {
			name = "a hold of the close"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := s5NoPlanRowsStanding()
			s.CloseHeld = held
			next, effects := s5Step(t, s, NewPullRequest(300, PullRequestEvent{PullRequest: s.PullRequest, Cause: CauseMergeRecheck}))
			task := taskIn(t, next, "")
			if held {
				if !slices.Equal(effectKinds(effects), []EffectKind{EffectTellCloseHolds}) || effects[0].Merge != s5Key7 {
					t.Fatalf("the held recheck of task \"\" emitted %+v; want only tell_close_holds of o/r#7", effects)
				}
				if task.State != TaskRunning || task.At != 6 || task.TakenMerge != s5Key7 {
					t.Fatalf("the held recheck left task \"\" %s at %d with taken merge %+v; want it running at its merge, o/r#7 kept as its witness",
						task.State, task.At, task.TakenMerge)
				}
				return
			}
			f := s5RequireTake(t, effects, s5Key7)
			want := s5MergeRun
			want.Task = ""
			if !slices.Equal(effectKinds(effects), []EffectKind{EffectTakeMerge}) || f.Step != want {
				t.Errorf("the recheck of task \"\" emitted %+v; want only take_merge naming its open merge run %+v", effects, want)
			}
			if task.State != TaskVerifying || task.At != 6 || task.TakenMerge != s5Key7 {
				t.Fatalf("after the take task \"\" is %s at %d with taken merge %+v; want it verifying at its merge 6, having taken o/r#7",
					task.State, task.At, task.TakenMerge)
			}
		})
	}
}

// The engine's handed merge entry (merge_entry) comes right after its own move wrote the task into
// its merge, with no merger started and no merge run open there: it carries the row that move
// selected, the zero pull request for a known absence. The core decides on that row alone, as a
// recheck decides on the merge run's (s5-plan.md:66: "A handed entry supplies its previously selected
// row").
func TestAHandedMergeEntryTakesOnlyTheRowItCarries(t *testing.T) {
	t.Parallel()
	entered := func(change func(*State)) State {
		return with(s5MergeStanding(), func(s *State) {
			s.Runs, s.OpenRuns = s.Runs[:len(s.Runs)-1], nil
			a := &s.Tasks[0]
			// The loader knows no selection yet, and the branch ranks a merged #8.
			a.DepartingPull = MergeEntryPull{}
			a.PullRepo, a.PullNumber, a.PullState = "o/r", 8, PullRequestMerged
			if change != nil {
				change(s)
			}
		})
	}
	handed := PullRequest{Repo: "o/r", Number: 7, Task: "a", State: PullRequestMerged, Head: "h2"}
	for _, tc := range []struct {
		name  string
		start State
		row   PullRequest
		take  bool
		holds bool
	}{
		{name: "handed merged row takes, whatever the branch ranks", start: entered(nil), row: handed, take: true},
		{name: "handed absence takes nothing", start: entered(nil), row: PullRequest{}},
		{name: "handed open row takes nothing", start: entered(nil), row: s5PullWith(handed, func(pr *PullRequest) { pr.State = PullRequestOpen })},
		{name: "handed stacked row takes nothing", start: entered(nil), row: s5PullWith(handed, func(pr *PullRequest) { pr.MergedIntoIssueBase = true })},
		{name: "issue-final close hold tells the hold", start: entered(func(s *State) { s.CloseHeld = true }), row: handed, holds: true},
		{name: "a close hold does not hold an early take", row: handed, take: true,
			start: entered(func(s *State) { s.CloseHeld = true; s.Tasks = append(s.Tasks, s5Sibling()) })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			next, effects := s5Step(t, tc.start, NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: tc.row, Cause: CauseMergeEntry}))
			a := taskIn(t, next, "a")
			switch {
			case tc.take:
				f := s5RequireTake(t, effects, s5Key7)
				if !slices.Equal(effectKinds(effects), []EffectKind{EffectTakeMerge}) ||
					f.Step != s5MergeStep {
					t.Errorf("handed entry emitted %+v; want only the take of o/r#7 at the merge, naming no run", effects)
				}
				if !isDone(a) || a.At != 6 || a.TakenMerge != s5Key7 {
					t.Errorf("handed take left a %s at %d with taken merge %+v; want it done at 6, o/r#7 taken", a.State, a.At, a.TakenMerge)
				}
			case tc.holds:
				if !slices.Equal(effectKinds(effects), []EffectKind{EffectTellCloseHolds}) || effects[0].Merge != s5Key7 {
					t.Errorf("held handed entry emitted %+v; want only tell_close_holds of o/r#7", effects)
				}
			default:
				if len(effects) != 0 || a.State != TaskRunning || a.TakenMerge != (PullRequestKey{}) {
					t.Errorf("handed entry of %+v emitted %v and left a %s with %+v; want nothing taken, so the engine starts the merger",
						tc.row, effectKinds(effects), a.State, a.TakenMerge)
				}
			}
		})
	}
}

// s5PullWith is pr changed by change.
func s5PullWith(pr PullRequest, change func(*PullRequest)) PullRequest {
	change(&pr)
	return pr
}

// s5AtRetroForEntry is task a at its retro, its branch ranking the pull request ranked and the retro's
// run having selected selected for the merge its completion moves into.
func s5AtRetroForEntry(ranked PullRequest, selected MergeEntryPull) State {
	return with(atRetro(), func(s *State) {
		s.PullRequest = ranked
		a := &s.Tasks[0]
		a.PullState, a.PullRepo, a.PullNumber, a.PullHead = ranked.State, ranked.Repo, ranked.Number, ranked.Head
		a.PullMergedIntoIssueBase, a.DepartingPull = ranked.MergedIntoIssueBase, selected
	})
}

func TestTakeKeepsEvidenceWhenTheSelectedMergeDiffersFromBranchRanking(t *testing.T) {
	t.Parallel()
	for _, door := range []string{"entry", "standing"} {
		for _, tc := range []struct {
			name                      string
			same, stacked             bool
			siblingRunning, closeHeld bool
		}{
			{name: "ranked row is open"},
			{name: "ranked row is open, a sibling still runs", siblingRunning: true},
			{name: "ranked row is open, a sibling still runs, the close is held", siblingRunning: true, closeHeld: true},
			{name: "ranked row is open, the close is held", closeHeld: true},
			{name: "ranked row is the selected main merge", same: true},
			{name: "selected merge is stacked", stacked: true},
		} {
			t.Run(door+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				selected := PullRequest{Repo: "o/r", Number: 7, Task: "a", State: PullRequestMerged, Head: "h2", MergedIntoIssueBase: tc.stacked}
				selection := MergeEntryPull{Known: true, Key: s5Key7, State: PullRequestMerged, MergedIntoIssueBase: tc.stacked}
				ranked := PullRequest{Repo: "o/r", Number: 8, Task: "a", State: PullRequestOpen, Head: "open-head"}
				if tc.same {
					ranked = selected
				}
				var start State
				var e Event
				switch door {
				case "entry":
					start = s5AtRetroForEntry(ranked, selection)
					e = NewReport(300, retroReport(3, "review finished"))
				case "standing":
					start = s5MergeStanding()
					a := &start.Tasks[0]
					a.PullState, a.PullRepo, a.PullNumber, a.PullHead = ranked.State, ranked.Repo, ranked.Number, ranked.Head
					a.PullMergedIntoIssueBase, a.DepartingPull = ranked.MergedIntoIssueBase, selection
					start.PullRequest = selected
					e = s5MergeFact(CauseMergeRecheck, selected)
				}
				if tc.siblingRunning {
					start.Tasks = append(start.Tasks, Task{ID: "b", At: 1, State: TaskRunning, Line: []LineStep{{Phase: Testing, Role: Tester}}})
				}
				start.CloseHeld = tc.closeHeld
				if a := start.Tasks[0]; a.PassedHeadOnMain || a.TakenMerge != (PullRequestKey{}) || onMain(a) != tc.same {
					t.Fatalf("fixture must have no prior witness or ancestry and only the same-row control on main: %+v", a)
				}
				next, effects := s5Step(t, start, e)
				a := taskIn(t, next, "a")
				if a.PullRepo != ranked.Repo || a.PullNumber != ranked.Number || a.PullState != ranked.State || a.PullHead != ranked.Head ||
					a.PullMergedIntoIssueBase != ranked.MergedIntoIssueBase || a.PassedHeadOnMain {
					t.Errorf("merge rewrote branch ranking or ancestry: a = %+v, ranked row = %+v", a, ranked)
				}
				if tc.stacked || tc.closeHeld && !tc.siblingRunning {
					s5RequireNoTake(t, effects)
					// A held take keeps the selected merge as the task's witness without taking it, so
					// no move back returns its work on main (R7, R12); a stacked selection is no merge
					// of its work and keeps none.
					witness, onMainWant := s5Key7, true
					if tc.stacked {
						witness, onMainWant = PullRequestKey{}, false
					}
					if a.State != TaskRunning || a.At != 6 || a.TakenMerge != witness || onMain(a) != onMainWant {
						t.Errorf("held or stacked selection left a %s at %d with taken merge %+v and onMain=%t; want it at its merge with taken merge %+v and onMain=%t",
							a.State, a.At, a.TakenMerge, onMain(a), witness, onMainWant)
					}
					if hold := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectTellCloseHolds }); tc.closeHeld != (hold >= 0) ||
						hold >= 0 && effects[hold].Merge != s5Key7 {
						t.Errorf("held take told %+v; want the hold of o/r#7 told only where the issue-final close is held", effects)
					}
					return
				}
				s5RequireTake(t, effects, s5Key7)
				// Commit 3: the take of the issue's last unfinished task enters verifying; an earlier one
				// ends only its task.
				want := TaskVerifying
				if tc.siblingRunning {
					want = TaskDone
				}
				if a.State != want || a.At != 6 || !onMain(a) {
					t.Errorf("take left a %s at %d with onMain=%t; want it %s at its merge 6 and on main", a.State, a.At, onMain(a), want)
				}
				// The same-row control stays on main through its branch row without the witness.
				if !tc.same && a.TakenMerge != s5Key7 {
					t.Errorf("take of the run-selected o/r#7 kept the witness %+v, want %+v", a.TakenMerge, s5Key7)
				}
				if tc.siblingRunning {
					if b := taskIn(t, next, "b"); b.State != TaskRunning || b.At != 1 {
						t.Errorf("take of a moved its sibling to %s at %d", b.State, b.At)
					}
				}
			})
		}
	}
}

func TestAnExistingTakenMergeDoesNotAuthorizeAnotherTake(t *testing.T) {
	t.Parallel()
	key8 := PullRequestKey{Repo: "o/r", Number: 8}
	for _, tc := range []struct {
		name   string
		ranked PullRequest
	}{
		{name: "branch ranks the open row", ranked: PullRequest{Repo: "o/r", Number: 8, Task: "a", State: PullRequestOpen, Head: "open-head"}},
		{name: "branch ranks the earlier merge", ranked: PullRequest{Repo: "o/r", Number: 7, Task: "a", State: PullRequestMerged, Head: "old-main-head"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := s5AtRetroForEntry(tc.ranked, MergeEntryPull{Known: true, Key: key8, State: PullRequestOpen})
			s.Tasks[0].TakenMerge, s.Tasks[0].PassedHead = s5Key7, "passed-head"
			if !onMain(s.Tasks[0]) || s.Tasks[0].PassedHeadOnMain {
				t.Fatalf("the prior take of o/r#7 does not stand as on-main evidence by itself: onMain=%t, task %+v", onMain(s.Tasks[0]), s.Tasks[0])
			}
			if tc.ranked.State == PullRequestOpen {
				if head := mainHead(s.Tasks[0], PullRequest{}); head != "passed-head" {
					t.Errorf("mainHead without a merged row = %q, want passed-head, not the open row's head", head)
				}
			}
			next, effects := s5Step(t, s, NewReport(300, retroReport(3, "review finished")))
			s5RequireNoTake(t, effects)
			if a := next.Tasks[0]; a.State != TaskRunning || a.At != 6 || a.TakenMerge != s5Key7 || !onMain(a) {
				t.Errorf("entry on open #8 left %+v; want merging at 6 with the unchanged prior witness #7", a)
			}
			// The merger starts on the selected open #8, which the task keeps as its selection: the
			// merger's start reads its selection on the record, not on the owe.
			start := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectOweTask && f.Owe.Role == Merger })
			if start < 0 || effects[start].Owe.Task != "a" || selectedPull(next.Tasks[0]).Key != key8 {
				t.Errorf("entry effects = %+v, selection %+v; want a merger start of a on the selected o/r#8", effects, selectedPull(next.Tasks[0]))
			}

			// A later recheck reads the merge run's open #8, not the old witness.
			next.PullRequest = PullRequest{Repo: "o/r", Number: 8, Task: "a", State: PullRequestOpen, Head: "open-head"}
			after, effects := s5Step(t, next, NewPullRequest(400, PullRequestEvent{Task: "a", PullRequest: next.PullRequest, Cause: CauseMergeRecheck}))
			if len(effects) != 0 || after.Tasks[0].At != 6 || after.Tasks[0].State != TaskRunning || after.Tasks[0].TakenMerge != s5Key7 {
				t.Errorf("recheck of open #8 changed the prior take or the task's place or state: effects %v, task %+v", effectKinds(effects), after.Tasks[0])
			}
		})
	}

	t.Run("the selected new row merged, with no prior witness", func(t *testing.T) {
		t.Parallel()
		pr := PullRequest{Repo: "o/r", Number: 8, Task: "a", State: PullRequestMerged, Head: "h2"}
		s := s5AtRetroForEntry(pr, MergeEntryPull{Known: true, Key: key8, State: PullRequestMerged})
		next, effects := s5Step(t, s, NewReport(300, retroReport(3, "review finished")))
		s5RequireTake(t, effects, key8)
		if a := next.Tasks[0]; !isDone(a) || a.At != 6 || a.TakenMerge != key8 {
			t.Errorf("take of merged #8 left a %s at %d with taken merge %+v; want it done at its merge with #8 taken", a.State, a.At, a.TakenMerge)
		}
	})
}

func s5EarlyNotice(t *testing.T, effects []Effect) int {
	t.Helper()
	at := -1
	for i, f := range effects {
		if f.Kind == EffectNotice && f.Notice.Kind == NoticePullRequestMerged {
			if at != -1 {
				t.Fatalf("more than one early merge notice: %+v", effects)
			}
			if n := f.Notice; n.To != owner || n.Task != "a" || n.Role != Architect || n.Place != 0 || n.Phase != "" {
				t.Errorf("early merge notice = %+v; want the architect told about task a without a place or phase", n)
			}
			at = i
		}
	}
	return at
}

func s5EndAt(effects []Effect, place int64, role, result string) int {
	return slices.IndexFunc(effects, func(f Effect) bool {
		return f.Kind == EffectEndStep && f.Step.Task == "a" && f.Step.Place == place && f.Step.Role == role && f.Step.Result == result
	})
}

// The plan's review-round rows of this test (a merge at the approved head moves review forward,
// another head leaves it stuck) read S3's round of pull request events, which this base has not:
// here the early notice orders against the held implementing gate alone.
func TestAnEarlyMergeTellsBeforeSettlingTheRound(t *testing.T) {
	t.Parallel()
	heldMerged := func(stacked bool) (State, PullRequest) {
		s := held()
		pr := heldPullRequest("h2")
		pr.Task, pr.State, pr.MergedIntoIssueBase = "a", PullRequestMerged, stacked
		s.PullRequest = pr
		s.PullRequest.Head = "h1"
		s.Tasks[0].PullState, s.Tasks[0].PullRepo, s.Tasks[0].PullNumber, s.Tasks[0].PullHead = PullRequestMerged, "acme/widgets", 42, "h2"
		s.Tasks[0].PullMergedIntoIssueBase = stacked
		s.Tasks[0].MergeNoticePhase = Implementing
		return s, pr
	}
	for _, batched := range []bool{false, true} {
		name := "held implementation"
		if batched {
			name = "held implementation in a batch"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, pr := heldMerged(false)
			cause := CauseMerge
			if batched {
				cause = CauseMergeBatch
			}
			next, effects := s5Step(t, s, s5MergeFact(cause, pr))
			notice := s5EarlyNotice(t, effects)
			if notice == -1 {
				t.Errorf("merge emitted no early notice: %v", effectKinds(effects))
			} else if got, want := effects[notice].Notice.Why, `pull request acme/widgets#42 of LEG-7 merged while its task "a" was in implementing, not merging`; got != want {
				t.Errorf("merge notice must name the phase before the gate moved the task: got %q, want %q", got, want)
			}
			if batched {
				if len(effects) != 1 || notice != 0 || next.Tasks[0].At != 2 {
					t.Errorf("batch trigger emitted %v and moved to %d; want the notice only, still at implementation", effectKinds(effects), next.Tasks[0].At)
				}
				next, effects = s5Step(t, next, s5MergeFact(CauseMergeBatchRound, pr))
				if s5EarlyNotice(t, effects) >= 0 {
					t.Errorf("batch flush repeated the merge notice: %+v", effects)
				}
			}
			end := s5EndAt(effects, 2, Implementer, ResultPassed)
			if next.Tasks[0].At != 3 || end < 0 || !batched && end >= notice {
				t.Errorf("held completion moved to %d, passed end at effect %d, early notice at %d; want testing after applying the gate, before the notice for a direct observation: %v",
					next.Tasks[0].At, end, notice, effectKinds(effects))
			}
		})
	}

	t.Run("stacked merge reaches the gate and tells nothing", func(t *testing.T) {
		t.Parallel()
		s, pr := heldMerged(true)
		next, effects := s5Step(t, s, s5MergeFact(CauseMerge, pr))
		if s5EarlyNotice(t, effects) >= 0 || next.Tasks[0].At != 3 || s5EndAt(effects, 2, Implementer, ResultPassed) < 0 {
			t.Errorf("a stacked own merge left a at %d with %v; want the gate applied and no early notice", next.Tasks[0].At, effectKinds(effects))
		}
	})

	t.Run("the recorded phase changes only the notice's words", func(t *testing.T) {
		t.Parallel()
		s, pr := heldMerged(false)
		apply := func(phase Phase, why string) (State, []Effect) {
			t.Helper()
			start := with(s, func(s *State) { s.Tasks[0].MergeNoticePhase = phase })
			next, effects := s5Step(t, start, s5MergeFact(CauseMerge, pr))
			if a := next.Tasks[0]; a.At != 3 || a.MergeNoticePhase != phase {
				t.Errorf("merge left a at %d, recorded phase %q; want testing at 3 with the original phase %q kept", a.At, a.MergeNoticePhase, phase)
			}
			i := s5EarlyNotice(t, effects)
			if i < 0 || effects[i].Notice.Why != why {
				t.Fatalf("early notice effects = %+v, want %q", effects, why)
			}
			next = clone(next)
			next.Tasks[0].MergeNoticePhase, effects[i].Notice.Why = "", ""
			return next, effects
		}
		implementing, implementingEffects := apply(Implementing, `pull request acme/widgets#42 of LEG-7 merged while its task "a" was in implementing, not merging`)
		heldState, heldEffects := apply(Held, `pull request acme/widgets#42 of LEG-7 merged while its task "a" was in held, not merging`)
		if encoded(implementing) != encoded(heldState) || encoded(implementingEffects) != encoded(heldEffects) {
			t.Errorf("the recorded phase changed more than the early notice's words: implementing gives %+v, held gives %+v", implementingEffects, heldEffects)
		}
	})
}

func TestAFirstOwnMergeAtDoneTellsWithoutMoving(t *testing.T) {
	t.Parallel()
	s := s5MergeStanding()
	s.Tasks[0].State, s.OutOfWorkflow, s.OpenRuns = TaskDone, true, nil
	s.Tasks[0].MergeNoticePhase = Done
	// The event's own row need not be the task's branch-ranked pull request.
	s.Tasks[0].PullRepo, s.Tasks[0].PullNumber, s.Tasks[0].PullState = "o/r", 8, PullRequestOpen
	next, effects := s5Step(t, s, s5MergeFact(CauseMerge, s.PullRequest))
	if len(effects) != 1 || s5EarlyNotice(t, effects) != 0 || next.Tasks[0].State != TaskDone || next.Tasks[0].At != 6 {
		t.Fatalf("first merge at done: task is %s at %d and emits %v; want done at 6 and only its early notice", next.Tasks[0].State, next.Tasks[0].At, effectKinds(effects))
	}
	if got, want := effects[0].Notice.Why, `pull request o/r#7 of LEG-7 merged while its task "a" was in done, not merging`; got != want {
		t.Errorf("merge notice: got %q, want %q", got, want)
	}
	for _, other := range []PullRequest{
		{Repo: "o/other", Number: 7, State: PullRequestMerged},
		{Repo: "o/r", Number: 8, State: PullRequestMerged},
		{Repo: "o/r", Number: 7, State: PullRequestOpen},
	} {
		if _, effects := s5Step(t, s, s5MergeFact(CauseMerge, other)); len(effects) != 0 {
			t.Errorf("event for %+v emitted %v; only the own row's actual merge can tell", other, effectKinds(effects))
		}
	}
}
