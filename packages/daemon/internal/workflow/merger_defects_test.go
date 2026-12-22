package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Using the issue's phase refuses a's report while b implements. Keeping that
// phase gate only for the wait omits a's recorded defect from close-wait.md.
// After both merge, using the issue's completion debt lets a report on b's debt.
func TestAMergerReportsOnItsOwnTasksMerge(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	ctx, records := t.Context(), record.NewStore()
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		open, err := records.OpenRuns(ctx, tx, []string{waitRoot})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		return records.DeletePlan(ctx, tx, waitRoot, waitGeneration)
	})
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	const aEntry, bEntry int64 = 1, 2
	seedTasks(t, rig.pool, waitRoot, waitGeneration,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: merge},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskRunning, place: stepPlace(1)})
	seedTaskBranch(t, rig.pool, waitRoot, "a", claim.IssueBranch(waitRoot))
	var bBranch string
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		bBranch, err = records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, waitRoot, waitGeneration, "b"))
		return err
	})
	const bNumber = 44
	seedPR(t, rig.pool, record.PullRequest{Issue: waitRoot, Repo: waitRepo, Number: bNumber, Branch: bBranch,
		Base: "main", HeadSHA: headTwo, State: record.PullRequestOpen, Failing: []string{}})

	mergerB, err := claim.AgentToken("legion", waitRoot, claim.NumberedAgentName(claim.RoleMerger, claim.FirstAgentNumber))
	if err != nil {
		t.Fatal(err)
	}
	startMerge := func(task string, token claim.Token, entry int64, prompt string) {
		t.Helper()
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			id := storedTaskID(t, tx, records, waitRoot, waitGeneration, task)
			if err := records.MoveTask(ctx, tx, id, merge, record.TaskRunning); err != nil {
				return err
			}
			if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: waitRoot, Role: claim.RoleMerger, Claim: token, StepTask: task}); err != nil {
				return err
			}
			started := rig.now
			_, err := records.StartRun(ctx, tx, id, merge, record.RunStart{Claim: token, StartedAt: started,
				Entry: record.RunEntry{Entry: entry, Task: prompt, Given: prompt},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: StepID(waitRoot, waitGeneration, ref.Place(), ref.Starts()),
						Task: task, Kind: record.PlaceMerge, Role: string(claim.RoleMerger), Agent: string(token), Generation: waitGeneration, StartedAt: &started}
				}})
			return err
		})
		standAsRows(t, rig.pool, waitRoot)
	}
	report := func(token claim.Token, head, text string) intake.Result {
		return rig.fact(intake.DefectReport{Issue: waitRoot, Role: claim.RoleMerger, By: token, Head: head, Text: text})
	}
	wantRecorded := func(got intake.Result) int64 {
		t.Helper()
		if got.Refusal != nil || got.Defect == nil || got.Defect.State != intake.DefectRecorded {
			t.Fatalf("report = %+v (refusal: %+v), want a recorded defect", got, got.Refusal)
		}
		return got.Defect.Defect
	}
	wantOwed := func(at phase.Phase, wantA, wantB int64) {
		t.Helper()
		if got := rig.issue(waitRoot).Phase; got != at {
			t.Fatalf("issue stands in %s, want %s", got, at)
		}
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			stored, err := records.Plan(ctx, tx, waitRoot, waitGeneration)
			if err != nil {
				return err
			}
			a, hasA := stored.TaskOf("a")
			b, hasB := stored.TaskOf("b")
			if !hasA || !hasB {
				t.Fatal("plan must hold both tasks")
			}
			if a.MergerOwedEntry != wantA || b.MergerOwedEntry != wantB {
				t.Fatalf("tasks a and b owe entries %d and %d, want %d and %d", a.MergerOwedEntry, b.MergerOwedEntry, wantA, wantB)
			}
			return nil
		})
	}

	startMerge("a", mergerClaim, aEntry, "Merge pull request #42.")
	if issue := rig.issue(waitRoot); issue.Phase != phase.Implementing || len(issue.CloseWait) != 0 {
		t.Fatalf("before the first report the issue stands in %s with wait %s, want implementing with no stored wait", issue.Phase, issue.CloseWait)
	}
	id := wantRecorded(report(mergerClaim, headOne, "The retry never stops."))
	if wait := rig.stored(waitRoot); len(wait.Defects) != 1 || wait.Defects[0].ID != id {
		t.Fatalf("the stored wait while b implements = %+v, want defect %d", wait.Defects, id)
	}

	mustTake(t, "merge a's pull request", rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitRootNumber,
		MergeSHA: waitRootMerge, HeadSHA: headOne, MergedAt: rig.now}))
	wantOwed(phase.Implementing, aEntry, 0)
	wantRecorded(report(mergerClaim, headOne, "The retry omits its last error."))
	if got := report(mergerB, headTwo, "The cache persists stale entries."); got.Refusal == nil || got.Refusal.Code != "DEFECT_BEFORE_LAST_STEP" || got.Defect != nil {
		t.Errorf("b's report before its merge run = %+v, want DEFECT_BEFORE_LAST_STEP", got)
	}

	startMerge("b", mergerB, bEntry, "Merge pull request #44.")
	mustTake(t, "merge b's pull request", rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: bNumber,
		MergeSHA: waitLaterMerge, HeadSHA: headTwo, MergedAt: rig.now}))
	wantOwed(phase.Verifying, aEntry, bEntry)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		_, err := records.SetMergerOwed(ctx, tx, waitRoot, waitGeneration, "a", 0)
		return err
	})
	wantOwed(phase.Verifying, 0, bEntry)
	if got := report(mergerClaim, headOne, "The retry logs no attempts."); got.Refusal == nil || got.Refusal.Code != "DEFECT_CALLER_NOT_ALLOWED" || got.Defect != nil {
		t.Errorf("a's report on b's debt = %+v, want DEFECT_CALLER_NOT_ALLOWED", got)
	}
	wantRecorded(report(mergerB, headTwo, "The cache persists stale entries."))
}
