package workflowcore_test

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const s5Repo = "sjawhar/legion"
const s5TakenMergeSource = "workflow-taken-merge"

func s5Fact(r *rig, fn func(context.Context, pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(pg.InClass(r.t.Context(), pg.ClassFacts), r.facts, fn); err != nil {
		r.t.Fatal(err)
	}
}

func s5OpenTree(r *rig) {
	r.t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		r.t.Fatal(err)
	}
	s5Fact(r, func(ctx context.Context, tx pgx.Tx) error {
		_, err := treelifecycle.Open(ctx, tx, project, issueKey, treelifecycle.AuthorityWorkflow)
		return err
	})
}

// s5StartRun uses the record's explicit selection after seeding the pull requests: a later write
// to a pull request on this branch can change what an open run names.
func s5StartRun(r *rig, place record.TaskPlace, role claim.Role, entry record.RunEntry, selected *record.PullRequest) record.Run {
	r.t.Helper()
	var run record.Run
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		st := record.NewStore()
		task, err := recordtest.TaskOf(ctx, tx, st, issueKey, 7, "default")
		if err != nil {
			return err
		}
		prior, found, err := st.LatestRun(ctx, tx, issueKey, place.StepPlace("default"))
		if err != nil {
			return err
		}
		if found && prior.Mark == "open" {
			if _, _, err := st.EndRun(ctx, tx, prior.Ref, ""); err != nil {
				return err
			}
		}
		project, err := claim.ProjectToken("LEGION")
		if err != nil {
			return err
		}
		token, err := claim.NewToken(project, issueKey, role)
		if err != nil {
			return err
		}
		started := epoch.Add(-time.Hour)
		run, err = st.StartRun(ctx, tx, task, place, record.RunStart{Claim: token, Entry: entry, StartedAt: started,
			PullRequestRead: true, PullRequest: selected,
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: engine.StepID(issueKey, 7, ref.Place(), ref.Starts()), Task: "default",
					Step: place.Position, Role: string(role), Kind: string(place.Kind), Agent: string(token), Generation: 7, StartedAt: &started}
			}})
		return err
	})
	return run
}

func s5CurrentIssue(r *rig) record.Issue {
	r.t.Helper()
	var issue *record.Issue
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = record.NewStore().Issue(ctx, tx, issueKey)
		return err
	})
	if issue == nil {
		r.t.Fatal("the rig has no stored issue")
	}
	return *issue
}

func s5MergeFact(cause string, pr record.PullRequest) workflow.Event {
	return workflow.NewPullRequest(ms(epoch), workflow.PullRequestEvent{Task: "default", Cause: cause,
		PullRequest: workflow.PullRequest{Repo: s5Repo, Number: int64(pr.Number), State: string(pr.State),
			Task: "default", Head: pr.HeadSHA, Branch: claim.IssueBranch(issueKey)}})
}

func s5MergedPull() record.PullRequest {
	return record.PullRequest{Repo: s5Repo, Number: 42, State: record.PullRequestMerged, Base: "main",
		HeadSHA: "own-head", MergeSHA: "own-merge", MergedAt: epoch.Add(-time.Minute)}
}

func s5Takes(effects []workflow.Effect) []workflow.Effect {
	var takes []workflow.Effect
	for _, effect := range effects {
		if effect.Kind == workflow.EffectTakeMerge {
			takes = append(takes, effect)
		}
	}
	return takes
}

func s5RequireClosedRun(r *rig, run record.Run, head string) {
	r.t.Helper()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		stored, found, err := record.NewStore().Run(ctx, tx, run.Ref)
		if err != nil {
			return err
		}
		if !found || stored.Mark != "ended" || stored.EndCommit != head || stored.Claim != run.Claim || stored.Entry.Entry != run.Entry.Entry {
			return fmt.Errorf("the original %s run (entry %d) = %+v, want the same run ended at %s", run.Role, run.Entry.Entry, stored, head)
		}
		return nil
	})
	var ends []record.StepRecord
	for _, write := range payloads[record.StepRecord](r, record.StepRecord{}.OutboxKind()) {
		if write.Result != nil && (write.ID == run.Kept.ID || run.Ref.Kind() == record.PlaceMerge && write.Kind == record.PlaceMerge) {
			ends = append(ends, write)
		}
	}
	if len(ends) != 1 || ends[0].ID != run.Kept.ID || *ends[0].Result != workflow.ResultPassed || ends[0].EndCommit == nil || *ends[0].EndCommit != head {
		r.t.Fatalf("the end writes for %s = %+v, want one passed end at %s", run.Kept.ID, ends, head)
	}
}

// The same merge place must be claimed once without going through the entry path. Re-entering
// the merge would replace the given run or clear its handoff, even if the issue reached verifying.
func TestAStandingMergeTakeDoesNotReenterOrStartTheMerger(t *testing.T) {
	t.Parallel()
	// The early movement of one task among several, and its task-keyed completion debt, come with
	// several merges' per-task take.
	for _, tc := range []struct{ name string }{
		{name: "the final movement of the issue's one merging task"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Merging, nil)
			s5OpenTree(r)
			pr := s5MergedPull()
			r.seedPullRequest(pr)
			merger := s5StartRun(r, contractMerge, claim.RoleMerger, record.RunEntry{Entry: 3, Task: "Merge this pull request.", Given: "Merge this pull request."}, &pr)
			e := s5MergeFact(workflow.CauseMerge, pr)
			before := r.load(e)
			task := before.Tasks[0]
			if task.State != workflow.TaskRunning || task.At != int64(len(task.Line)) || task.Line[task.At-1].Phase != workflow.Merging ||
				before.CloseHeld || before.TreeWaits || before.PullRequest.Number != 42 || before.PullRequest.State != workflow.PullRequestMerged {
				t.Fatalf("premise: task %+v, close held %t, tree waits %t, chosen pull %+v; want a free standing main merge of #42", task, before.CloseHeld, before.TreeWaits, before.PullRequest)
			}
			if run := runOf(t, before, workflow.Merger); run.Task != "default" || run.Place != task.At || run.Claim != string(merger.Claim) || run.Entry != 3 || !run.Given {
				t.Fatalf("premise: the merger runs %+v, want the given entry 3 at the stored merge place", run)
			}
			const mergeRuns = `select count(*) from step_starts where issue = $1 and task = 'default' and kind = 'merge'`
			const issuedEntries = mergeRuns + ` and entry > 0`
			if n := r.count(mergeRuns, issueKey); n != 2 {
				t.Fatalf("premise: %d merge runs, want the seed and its given replacement", n)
			}
			const key = "standing-merge"
			result := r.apply(key, e)
			if answer := workflowcore.AnswerOf(result); answer != (workflowcore.Answer{}) {
				t.Fatalf("the take was refused: %+v", answer)
			}
			takes := s5Takes(workflowEffects(result.Effects))
			if len(takes) != 1 || takes[0].Merge != (workflow.PullRequestKey{Repo: s5Repo, Number: 42}) ||
				takes[0].Step.Task != "default" || takes[0].Step.Place != task.At || takes[0].Step.Role != workflow.Merger ||
				takes[0].Step.Claim != string(merger.Claim) || takes[0].Step.Entry != 3 || takes[0].Step.Generation != 7 {
				t.Fatalf("standing takes = %+v, want one take of #42 for the exact given merger run (entry 3, generation 7) at place %d", takes, task.At)
			}
			// The merger's completion debt of the taken entry is several merges' task-keyed one; this
			// test reads only the move, the run's end and what no standing take may start.
			if after := r.load(workflow.Event{}); after.Tasks[0].At != task.At || after.Tasks[0].State != workflow.TaskVerifying ||
				slices.ContainsFunc(after.OpenRuns, func(run workflow.OpenRun) bool { return run.Role == workflow.Merger }) {
				t.Fatalf("after the take: task %+v, open runs %+v; want verifying at the same place and no live merger", after.Tasks[0], after.OpenRuns)
			}
			if issue := s5CurrentIssue(r); issue.Phase != phase.Verifying {
				t.Fatalf("stored issue is %s, want verifying", issue.Phase)
			}
			s5RequireClosedRun(r, merger, pr.HeadSHA)

			// Use a distinct key. A runner-cache hit cannot be the reason a second take does nothing.
			if again := r.apply("merge-under-a-new-key", s5MergeFact(workflow.CauseMerge, pr)); again.Repeat || len(s5Takes(workflowEffects(again.Effects))) != 0 {
				t.Fatalf("the merge under another key returned %+v, want a fresh apply with no take", again)
			}
			if marks := s5TakenMergeMarks(r, 7); !slices.Equal(marks, []string{issueKey + ":7:default:" + s5Repo + "#42"}) {
				t.Errorf("after the fresh-key repeat the marks = %q, want exactly one mark of the original merge", marks)
			}
			s5RequireClosedRun(r, merger, pr.HeadSHA)
			if n := r.count(mergeRuns, issueKey); n != 2 {
				t.Errorf("the merge has %d run rows after the take and its repeat, want its original two", n)
			}
			if n := r.count(issuedEntries, issueKey); n != 1 {
				t.Errorf("the merge has %d raised entries, want exactly the original entry", n)
			}
			if starts := r.starts(); slices.ContainsFunc(starts, func(start record.SuperviseRequest) bool { return start.Role == claim.RoleMerger }) {
				t.Errorf("the outbox holds a new merger start: %+v", starts)
			}
			closeNotices := 0
			for _, notice := range payloads[record.Notice](r, "notice") {
				if notice.Kind == "close-waits" {
					closeNotices++
				}
			}
			if closeNotices != 1 {
				t.Errorf("the issue entered verifying %d times (close-waits notices), want one", closeNotices)
			}
		})
	}

	// A transition into verifying needs a carrier's claim even where the place does not change.
	t.Run("an unclaimed same-place move into verifying refuses", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, phase.Merging, nil)
		pr := s5MergedPull()
		r.seedPullRequest(pr)
		before := r.load(workflow.Event{}).Tasks[0]
		const key = "unclaimed-standing-verifying"
		_, err := r.scripted(func(s *workflow.State) { s.Tasks[0].State = workflow.TaskVerifying }).
			Apply(t.Context(), issueKey, key, workflowcore.Event(issueKey, workflow.Event{}))
		if err == nil || !strings.Contains(err.Error(), "task default") || !strings.Contains(err.Error(), fmt.Sprintf("place %d", before.At)) ||
			!strings.Contains(err.Error(), "claimed") {
			t.Fatalf("the same-place move with no take answered %v; want the missing claim for default at place %d", err, before.At)
		}
		if after := r.load(workflow.Event{}).Tasks[0]; after.At != before.At || after.State != workflow.TaskRunning {
			t.Errorf("the rejected move left task default at %d in %s, want running at its original place %d", after.At, after.State, before.At)
		}
		if n := r.count(`select count(*) from core_events where core = $1 and subject = $2 and key = $3`, workflowcore.Name, issueKey, key); n != 0 {
			t.Errorf("the rejected move committed %d fact keys, want none", n)
		}
	})
}

func s5TakenMergeMarks(r *rig, generation uint64) []string {
	r.t.Helper()
	var marks []string
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		marks, err = record.ProcessedUnder(ctx, tx, s5TakenMergeSource, fmt.Sprintf("%s:%d:", issueKey, generation))
		return err
	})
	return marks
}

// The merge snapshot can change after the take; it is not the evidence of which own merge moved the
// task. The store selects merged #7 for the merge run and ranks open #8 on the branch; the recheck
// takes #7 for the exact run, and the task reloads #7 as TakenMerge after a newer linked merge
// replaces the issue's snapshot, and in the generation that carries its standing, but not in a fresh
// next change. A sibling's own witness in the same generation needs a second merging task's take
// (several merges), which this test does not build.
func TestATakenMergeReloadsItsOwnEvidenceAfterTheSnapshotChanges(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Merging, nil)
	s5OpenTree(r)
	selected := s5MergedPull()
	selected.Number, selected.Base, selected.MergedAsOwn = 7, "former-main", false
	r.seedPullRequest(selected)
	r.seedPullRequest(record.PullRequest{Number: 8, State: record.PullRequestOpen, Base: "main", HeadSHA: "new-work"})
	merger := s5StartRun(r, contractMerge, claim.RoleMerger, record.RunEntry{Entry: 3, Task: "Merge #7.", Given: "Merge #7."}, &selected)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		st := record.NewStore()
		id, err := recordtest.TaskOf(ctx, tx, st, issueKey, 7, "default")
		if err != nil {
			return err
		}
		branch, err := st.PullRequestRowOfTask(ctx, tx, id)
		if err != nil {
			return err
		}
		chosen, err := st.PullRequestRowOfRun(ctx, tx, merger.Ref)
		if err != nil {
			return err
		}
		if chosen == nil || chosen.Repo != s5Repo || chosen.Number != 7 || !record.IssueMerged(chosen) || chosen.MergedAsOwn ||
			branch == nil || branch.Repo != s5Repo || branch.Number != 8 || branch.State != record.PullRequestOpen {
			return fmt.Errorf("premise: the merge run selects %+v and the branch ranks %+v, want own main merge #7 (not marked merged-as-own) and open #8", chosen, branch)
		}
		return nil
	})
	e := s5MergeFact(workflow.CauseMergeRecheck, selected)
	before := r.load(e)
	if before.CloseHeld || before.PullRequest.Number != 7 || before.Tasks[0].PullNumber != 8 || before.Tasks[0].PassedHeadOnMain ||
		before.Tasks[0].TakenMerge != (workflow.PullRequestKey{}) {
		t.Fatalf("premise: close held %t, selected pull %+v, task %+v; want a free recheck with #7 selected, #8 ranked and no ancestry or witness", before.CloseHeld, before.PullRequest, before.Tasks[0])
	}
	if marks := s5TakenMergeMarks(r, 7); len(marks) != 0 {
		t.Fatalf("premise: witness marks before the take = %q, want none", marks)
	}
	want := workflow.PullRequestKey{Repo: s5Repo, Number: 7}
	result := r.apply("take-the-run-selection", e)
	if takes := s5Takes(workflowEffects(result.Effects)); len(takes) != 1 || takes[0].Merge != want ||
		takes[0].Step.Claim != string(merger.Claim) || takes[0].Step.Entry != 3 || takes[0].Step.Generation != 7 {
		t.Fatalf("recheck takes = %+v, want one take of %+v for the exact merge run (entry 3, generation 7)", takes, want)
	}
	s5RequireClosedRun(r, merger, selected.HeadSHA)
	if marks := s5TakenMergeMarks(r, 7); !slices.Equal(marks, []string{issueKey + ":7:default:" + s5Repo + "#7"}) {
		t.Errorf("marked after commit = %q, want one exact witness for the taken selection", marks)
	}
	s5RequireTakenMerge(t, r, 7, want, true)

	linked := record.PullRequest{Repo: "org/deploy", Number: 9, Branch: "deploy", Base: "main", Issue: issueKey, Generation: 7,
		State: record.PullRequestMerged, HeadSHA: "linked-head", MergeSHA: "linked-merge", MergedAt: selected.MergedAt.Add(time.Second), Failing: []string{}}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		st := record.NewStore()
		if err := st.ReplacePullRequestLinks(ctx, tx, issueKey, []record.PullRequestLink{{Repo: linked.Repo, Number: linked.Number}}); err != nil {
			return err
		}
		if err := st.PutPullRequest(ctx, tx, linked); err != nil {
			return err
		}
		written, err := st.PutMergeSnapshot(ctx, tx, issueKey, record.Merge{Repo: linked.Repo, Number: linked.Number, Head: linked.HeadSHA,
			SHA: linked.MergeSHA, Base: linked.Base, MergedAt: linked.MergedAt})
		if err == nil && !written {
			return fmt.Errorf("the newer linked merge did not replace the snapshot")
		}
		return err
	})
	if snapshot := s5CurrentIssue(r).Merge; snapshot.Repo != linked.Repo || snapshot.Number != 9 || snapshot.Head != "linked-head" {
		t.Fatalf("premise: the reloaded snapshot = %+v, want the newer linked merge, org/deploy#9", snapshot)
	}
	s5RequireTakenMerge(t, r, 7, want, true)

	r.write(func(ctx context.Context, tx pgx.Tx) error {
		st := record.NewStore()
		issue, err := st.Issue(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		if err := st.CarryPlan(ctx, tx, issueKey, 7, 8, true); err != nil {
			return err
		}
		issue.Generation = 8
		return st.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: phase.Verifying})
	})
	s5RequireTakenMerge(t, r, 8, want, true)

	s5Fact(r, func(ctx context.Context, tx pgx.Tx) error {
		st := record.NewStore()
		issue, err := st.Issue(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("no issue before the next change")
		}
		if _, err := s5Engine(st).StartNextChange(ctx, tx, *issue, nil, engine.ChangeInPlace(*issue)); err != nil {
			return err
		}
		return st.CarryPlan(ctx, tx, issueKey, 8, 9, false)
	})
	if fresh := s5CurrentIssue(r); fresh.Generation != 9 || fresh.NextChange != 9 || fresh.Phase != phase.Admitted {
		t.Fatalf("premise: the fresh issue = %+v, want a next change at admitted in generation 9", fresh)
	}
	s5RequireTakenMerge(t, r, 9, workflow.PullRequestKey{}, false)
}

// s5RequireTakenMerge fails unless the issue reloads at generation with its default task's
// TakenMerge want; verifying also wants that task verifying with branch-ranked #8 still open and no
// ancestry of its own.
func s5RequireTakenMerge(t *testing.T, r *rig, generation int64, want workflow.PullRequestKey, verifying bool) {
	t.Helper()
	s := r.load(workflow.Event{})
	if s.Generation != generation || len(s.Tasks) != 1 || s.Tasks[0].ID != "default" {
		t.Fatalf("reloaded generation %d, tasks %+v; want generation %d with its default task", s.Generation, s.Tasks, generation)
	}
	task := s.Tasks[0]
	if verifying && (task.State != workflow.TaskVerifying || task.PullNumber != 8 || task.PullState != workflow.PullRequestOpen || task.PassedHeadOnMain) {
		t.Fatalf("reloaded task %+v, want verifying with branch-ranked #8 still open and no independent ancestry proof", task)
	}
	if task.TakenMerge != want {
		t.Errorf("generation %d reloads TakenMerge %+v, want %+v", generation, task.TakenMerge, want)
	}
}

func s5Engine(st *record.Postgres) *engine.Engine {
	return engine.New(st, engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch }}, slog.New(slog.DiscardHandler), workflowtest.Core)
}
