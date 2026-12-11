package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// besideMergeWalk is LEGION-208's one task a, `implementer tester checker` of the agents
// implementer, tester and checker, two testing steps, on a run that selects task attestation and
// holds the retro beside the merge: a's implementer passed at head-a, its tester and its checker
// passed a at head-a, a's head was read, and a stands at its merge, its merger's start and its
// retro's start taken. A new head of a's own pull request then makes both passes stale.
func besideMergeWalk(t *testing.T) *attestationFixture {
	t.Helper()
	f := besideMergeWalkQueued(t)
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleMerger)
	return f
}

// besideMergeWalkQueued is besideMergeWalk with the merger's start still queued, its agent not yet
// handed it.
func besideMergeWalkQueued(t *testing.T) *attestationFixture {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer", "tester", "checker"}, agents: []claim.Agent{"implementer", "tester", "checker"},
			state: record.TaskRunning, place: stepPlace(2)})
	f.engine.cfg.Deployment = deploymentRoles()
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		// seedTasks types a step by Legion's own roles alone; the checker's step is a testing step.
		if _, err := tx.Exec(t.Context(), `update plan_steps set type = 'testing' where issue = $1 and task = 'a' and position in (2, 3)`, f.issue.Key); err != nil {
			return err
		}
		return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "a", "head-a")
	})
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	mustTake(t, "a's tester passing a at head-a", f.complete("a", claim.RoleTester, "tester", "pass", "a-tested"))
	deliverStart(t, f.pool, f.issue.Key, "a", "checker")
	mustTake(t, "a's checker passing a at head-a", f.complete("a", "checker", "checker", "pass", "a-checked"))
	proveTaskHead(t, f.pool, f.engine, f.issue.Key, "a")
	if _, err := f.pool.Exec(t.Context(), `delete from outbox where kind = 'supervise' and issue = $1 and payload ? 'retroRun'`, f.issue.Key); err != nil {
		t.Fatalf("take the start of a's retro beside the merge: %v", err)
	}
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.State != record.TaskRunning || a.Place.Kind != record.PlaceMerge || a.JoinedHead != "head-a" {
		t.Fatalf("premise: a stands %+v, want it running at its merge at head-a", a)
	}
	if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a"); len(starts) != 1 {
		t.Fatalf("premise: a's merger has the starts %+v, want its one start queued", starts)
	}
	return f
}

// besideMergePush is the synchronize of a's own pull request from before to head, a commit of a's
// own work, applied under id.
func besideMergePush(t *testing.T, f *attestationFixture, id, before, head string) intake.Result {
	t.Helper()
	pr := f.pulls["a"]
	return applyFactsRaw(t, f.pool, f.engine)(id, intake.PullRequestSynchronized{Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch,
		Before: before, HeadSHA: head})
}

// besideMergeRuns is each run of f's issue, open or ended, that ran a step again beside a merge
// (record.Run.Rerun), in the store's order.
func besideMergeRuns(t *testing.T, f *attestationFixture) []record.Run {
	t.Helper()
	var reruns []record.Run
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		runs, err := record.NewStore().AllRuns(t.Context(), tx, f.issue.Key)
		for _, run := range runs {
			if run.Rerun != nil {
				reruns = append(reruns, run)
			}
		}
		return err
	})
	return reruns
}

// besideMergeMessages is each message to a's merger that carries words.
func besideMergeMessages(t *testing.T, f *attestationFixture, words string) []record.CapPrompt {
	t.Helper()
	var told []record.CapPrompt
	for _, message := range attestationMessages(t, f.pool, f.issue.Key) {
		if message.Role == claim.RoleMerger && strings.Contains(message.Body, words) {
			told = append(told, message)
		}
	}
	return told
}

// besideMergeRetros is the count of runs of a's retro the store holds, and of retro starts queued.
func besideMergeRetros(t *testing.T, f *attestationFixture) int {
	t.Helper()
	var count int
	if err := f.pool.QueryRow(t.Context(), `select (select count(*) from step_starts where issue = $1 and kind = 'retro')
		+ (select count(*) from outbox where kind = 'supervise' and issue = $1 and payload ? 'retroRun')`, f.issue.Key).Scan(&count); err != nil {
		t.Fatalf("count the retros of %s: %v", f.issue.Key, err)
	}
	return count
}

// besideMergeHold is the hold of a's merger the record keeps (record.PullRequest.MergeRerun).
func besideMergeHold(t *testing.T, f *attestationFixture) *record.MergeRerun {
	t.Helper()
	pr := storedPullRequest(t, f.pool, f.pulls["a"].Repo, f.pulls["a"].Number)
	if pr == nil {
		t.Fatal("the record holds no pull request of task a")
	}
	return pr.MergeRerun
}

// assertBesideMerge fails unless a still stands at its merge as a step of it runs again beside the
// merge: the issue in merging, a running at its merge with no wait of its step written, its merger's
// run the open run merger, no merger start queued again, and the retros of a's run as many as
// retros.
func assertBesideMerge(t *testing.T, f *attestationFixture, when string, merger record.StepRef, retros int) {
	t.Helper()
	if at := issueOf(t, f.pool, f.engine, f.issue.Key).Phase; at != phase.Merging {
		t.Fatalf("%s, %s stands in %s, want merging", when, f.issue.Key, at)
	}
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.State != record.TaskRunning || a.Place.Kind != record.PlaceMerge || a.StepWait != record.StepWaitNone {
		t.Fatalf("%s, a stands %+v, want it running at its merge with no wait of its step", when, a)
	}
	if run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleMerger); run.Ref != merger || run.Mark != record.RunOpen {
		t.Fatalf("%s, a's merger works the run %+v, want its open run %+v", when, run, merger)
	}
	if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a"); len(starts) != 0 {
		t.Fatalf("%s, a's merger has the starts %+v, want none: it keeps its run", when, starts)
	}
	if got := besideMergeRetros(t, f); got != retros {
		t.Fatalf("%s, a's run holds %d retros, want %d: no second retro opens", when, got, retros)
	}
}

// A new head of the own pull request of a task that stands at its merge is a change of its work
// after its last step passed (R13, R24): the earliest step whose pass it made stale, a's tester,
// runs again at that head while a stays at its merge, in the session of the tester that gave the
// pass, its run typed with the cause and the head, and the merger, which keeps its run, is told
// once not to merge.
//
// Fault: a new head in merging that runs nothing again, so the merge proves a head no step read.
// Control, in pullrequest.go's pullRequestSynchronized:
// old: if err := e.rerunBesideMerge(ctx, tx, s, pr, record.RerunOwnHead, pr.HeadSHA); err != nil {
// new: if err := error(nil); err != nil {
// The check fails with "a's new head fixed-a left the runs again []: want one open run of step 2 ...".
func TestANewHeadOfATaskAtItsMergeRunsItsStaleStepAgainBesideTheMerge(t *testing.T) {
	t.Parallel()
	f := besideMergeWalk(t)
	merger, retros := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleMerger).Ref, besideMergeRetros(t, f)
	mustTake(t, "a's new head fixed-a", besideMergePush(t, f, "fixed-a", "head-a", "fixed-a"))
	runs := besideMergeRuns(t, f)
	if len(runs) != 1 || runs[0].Ref.Position() != 2 || runs[0].Mark != record.RunOpen || runs[0].Claim != agentClaim(t, f.issue.Key, "tester") ||
		*runs[0].Rerun != (record.RunRerun{Cause: record.RerunOwnHead, Head: "fixed-a"}) {
		t.Fatalf("a's new head fixed-a left the runs again %+v: want one open run of step 2 in the tester's session, typed own_head at fixed-a", runs)
	}
	starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a")
	if len(starts) != 1 || starts[0].FreshSession || startClaim(t, f.issue.Key, starts[0]) != agentClaim(t, f.issue.Key, "tester") ||
		starts[0].Phase != phase.Testing || !strings.Contains(starts[0].Task, "Step 2 of task a runs again beside its merge") {
		t.Fatalf("a's tester has the starts %+v: want one, in its own session, of testing, told it runs again beside the merge", starts)
	}
	if held := besideMergeMessages(t, f, "Do not merge"); len(held) != 1 {
		t.Fatalf("a's merger was told %+v: want one message not to merge, on its own claim", held)
	}
	if hold := besideMergeHold(t, f); hold == nil || *hold != (record.MergeRerun{Head: "fixed-a", Cause: record.RerunOwnHead, Stage: record.MergeRerunHeld}) {
		t.Fatalf("the hold of a's merger is %+v, want held at fixed-a", hold)
	}
	assertBesideMerge(t, f, "while a's tester runs again", merger, retros)
}

// A replay of the new head's fact and a boot of the daemon start no second run, hold or message:
// the derive starts a step again only where no run again of the hold's head is open.
//
// Fault: a derive that starts the step again at each settle. Control, in merge_rerun.go's
// settleMergeRerun:
// old: if run.Rerun.Head == hold.Head {
// new: if false {
// The check fails with "after a replay and a boot, a has the runs again [...]: want one".
func TestAReplayAndABootStartNoSecondRunBesideTheMerge(t *testing.T) {
	t.Parallel()
	f := besideMergeWalk(t)
	merger, retros := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleMerger).Ref, besideMergeRetros(t, f)
	mustTake(t, "a's new head fixed-a", besideMergePush(t, f, "fixed-a", "head-a", "fixed-a"))
	if result := besideMergePush(t, f, "fixed-a", "head-a", "fixed-a"); !result.Duplicate {
		t.Fatalf("the replay of a's new head = %+v, want it answered as a duplicate", result)
	}
	mustTake(t, "a's head fixed-a told again", besideMergePush(t, f, "fixed-a-again", "head-a", "fixed-a"))
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.settleAttestations(ctx, tx, []string{f.issue.Key})
	})
	if runs := besideMergeRuns(t, f); len(runs) != 1 || runs[0].Mark != record.RunOpen {
		t.Fatalf("after a replay and a boot, a has the runs again %+v: want one", runs)
	}
	if held := besideMergeMessages(t, f, "Do not merge"); len(held) != 1 {
		t.Fatalf("after a replay and a boot, a's merger was told %d times not to merge, want once", len(held))
	}
	if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a"); len(starts) != 1 {
		t.Fatalf("after a replay and a boot, a's tester has the starts %+v, want one", starts)
	}
	assertBesideMerge(t, f, "after a replay and a boot", merger, retros)
}

// Two steps whose passes a new head made stale run again in their order, the earliest first, each
// passing at that head with no return counted, and only then is the merger told, once, that it may
// merge. A later new head holds it again and releases it once more.
//
// Fault: a pass beside the merge after which the next stale step never runs, so the merger waits
// for good. The fact of the pass names the end of the run (endBesideMergeRun), so its settle reads
// the issue and derives the next step there. Control, in attestation.go's settleAttestations:
// old: if err := e.settleMergeRerun(ctx, tx, *issue, stored, task, evidence); err != nil {
// new: if err := error(nil); err != nil {
// The derive also starts the first run, so the check fails at the first start, with "task a's
// tester had 0 queued starts to take, want one".
func TestStaleStepsRunAgainBesideTheMergeInOrderAndThenReleaseTheMergerOnce(t *testing.T) {
	t.Parallel()
	f := besideMergeWalk(t)
	merger, retros := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleMerger).Ref, besideMergeRetros(t, f)
	apply := applyFactsRaw(t, f.pool, f.engine)
	for round, head := range []string{"fixed-a", "fixed-a-2"} {
		before := "head-a"
		if round > 0 {
			before = "fixed-a"
		}
		mustTake(t, "a's new head "+head, besideMergePush(t, f, head, before, head))
		if hold := besideMergeHold(t, f); hold == nil || hold.Head != head || hold.Stage != record.MergeRerunHeld {
			t.Fatalf("at a's new head %s, the hold of its merger is %+v, want held there", head, hold)
		}
		deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
		mustTake(t, "a's tester passing a again at "+head, apply("tested-"+head, provedCompletion(f, claim.RoleTester, "tester", "pass", head, "a-retested-"+head)))
		checker := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", "checker")
		if checker.Rerun == nil || checker.Rerun.Head != head || checker.Mark != record.RunOpen || checker.Ref.Position() != 3 {
			t.Fatalf("after the tester passed a again at %s, the checker has the runs again %+v: want its run again open at %s", head, checker, head)
		}
		if released := besideMergeMessages(t, f, "may merge"); len(released) != round {
			t.Fatalf("before the checker passed again at %s, a's merger was told %d times it may merge, want %d", head, len(released), round)
		}
		deliverStart(t, f.pool, f.issue.Key, "a", "checker")
		mustTake(t, "a's checker passing a again at "+head, apply("checked-"+head, provedCompletion(f, "checker", "checker", "pass", head, "a-rechecked-"+head)))
		if released := besideMergeMessages(t, f, "may merge"); len(released) != round+1 {
			t.Fatalf("once both steps passed again at %s, a's merger was told %d times it may merge, want %d", head, len(released), round+1)
		}
		if hold := besideMergeHold(t, f); hold == nil || hold.Head != head || hold.Stage != record.MergeRerunReleased {
			t.Fatalf("once both steps passed again at %s, the hold is %+v, want released there", head, hold)
		}
		if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.Counts.Pass != 0 {
			t.Fatalf("after the runs again at %s, a counts %d returns, want none", head, a.Counts.Pass)
		}
		assertBesideMerge(t, f, "after the runs again at "+head, merger, retros)
	}
	if held := besideMergeMessages(t, f, "Do not merge"); len(held) != 2 {
		t.Fatalf("a's merger was told %d times not to merge, want once for each of the two heads", len(held))
	}
}

// A new head while a step runs again ends that run stopped; its late report is refused
// RERUN_ENDED, the step runs again at the new head, and a pass of that run at a head it pushed is
// refused RERUN_COMMIT_PUSHED and left unspent.
//
// Faults and controls. A late report of the ended run refused for its entry alone, with no word
// that the run ended; in engine.go's handoff:
// old: endedBeside, err := e.store.Processed(ctx, tx, rerunEndedSource, besideMergeEndedKey(rerunEndedKey(ref)))
// new: endedBeside, err := false, error(nil)
// The check fails with "the late report of the run a new head ended = ...: want it refused RERUN_ENDED".
// And the end named for the ended run, which is of its step's place, read as the end of the run
// the new head starts at that place in the same fact; in run_end.go's runOverByStanding:
// old: if !besides {
// new: if _, named := runs.ends[run]; !besides || named {
// The check fails with "after the newer head, a has the runs again [...]: want the run at fixed-a
// ended and one open at fixed-a-2".
func TestANewHeadDuringARunBesideTheMergeEndsItAndRefusesItsLateReport(t *testing.T) {
	t.Parallel()
	f := besideMergeWalk(t)
	merger, retros := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleMerger).Ref, besideMergeRetros(t, f)
	apply := applyFactsRaw(t, f.pool, f.engine)
	mustTake(t, "a's new head fixed-a", besideMergePush(t, f, "fixed-a", "head-a", "fixed-a"))
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	late := provedCompletion(f, claim.RoleTester, "tester", "pass", "fixed-a", "a-retested-late")
	first := besideMergeRuns(t, f)[0].Ref
	mustTake(t, "a's newer head fixed-a-2", besideMergePush(t, f, "fixed-a-2", "fixed-a", "fixed-a-2"))
	runs := besideMergeRuns(t, f)
	if len(runs) != 2 || runs[0].Ref != first || runs[0].Mark != record.RunEnded || runs[1].Mark != record.RunOpen || runs[1].Rerun.Head != "fixed-a-2" {
		t.Fatalf("after the newer head, a has the runs again %+v: want the run at fixed-a ended and one open at fixed-a-2", runs)
	}
	if result := apply("late", late); result.Refusal == nil || result.Refusal.Code != "RERUN_ENDED" {
		t.Fatalf("the late report of the run a new head ended = %+v (refusal %+v): want it refused RERUN_ENDED", result, result.Refusal)
	}
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	pushed := apply("pushed", provedCompletion(f, claim.RoleTester, "tester", "pass", "pushed-by-the-rerun", "a-retested-pushed"))
	if pushed.Refusal == nil || pushed.Refusal.Code != "RERUN_COMMIT_PUSHED" || !pushed.Unspent {
		t.Fatalf("the run's pass at a head it pushed = %+v (refusal %+v): want it refused RERUN_COMMIT_PUSHED and left unspent", pushed, pushed.Refusal)
	}
	assertBesideMerge(t, f, "after the refused reports", merger, retros)
}

// A pass of a step that runs again keeps its task at its merge with no return counted; a failure
// sends the work back as any failure does, one return counted and the merger's run ended, and once
// the rework passed back to its merge no second retro opens.
//
// Fault: a pass beside the merge that moves the task as the step's own pass does. Control, in
// engine.go's transition:
// old: if s.rerun != nil && !returnsWork(trigger) {
// new: if false {
// The pass is taken and moves a off its merge onto its checker's step, so the check fails with
// "after the tester passed again, LEGION-208 stands in step, want merging".
func TestAPassBesideTheMergeKeepsTheTaskThereAndAFailureSendsItBackOnce(t *testing.T) {
	t.Parallel()
	f := besideMergeWalk(t)
	merger, retros := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleMerger).Ref, besideMergeRetros(t, f)
	apply := applyFactsRaw(t, f.pool, f.engine)
	mustTake(t, "a's new head fixed-a", besideMergePush(t, f, "fixed-a", "head-a", "fixed-a"))
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	mustTake(t, "a's tester passing a again beside its merge", apply("tested", provedCompletion(f, claim.RoleTester, "tester", "pass", "fixed-a", "a-retested")))
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.Counts.Pass != 0 {
		t.Fatalf("the pass beside the merge counted %d returns of a, want none", a.Counts.Pass)
	}
	assertBesideMerge(t, f, "after the tester passed again", merger, retros)

	deliverStart(t, f.pool, f.issue.Key, "a", "checker")
	mustTake(t, "a's checker failing a beside its merge", apply("checked", provedCompletion(f, "checker", "checker", "fail", "fixed-a", "a-rechecked-failed")))
	a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	if a.State != record.TaskRunning || a.Place != stepPlace(1) || a.Counts.Pass != 1 {
		t.Fatalf("the checker's failure beside the merge left a %+v: want it back at its implementer's step 1 with one return counted", a)
	}
	if run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleMerger); run.Ref != merger || run.Mark != record.RunEnded {
		t.Fatalf("after the failure, a's merger's run is %+v, want %+v ended", run, merger)
	}
	if hold := besideMergeHold(t, f); hold != nil {
		t.Fatalf("after the failure, the hold of a's merger is %+v, want none: the task left its merge", hold)
	}

	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	pr := f.pulls["a"]
	pr.HeadSHA = "repaired-a"
	seedPR(t, f.pool, pr)
	fix := completedBy(t, f.issue.Key, claim.RoleImplementer, "implementer", "a", "")
	fix.Commit, fix.HandoffRecord = "repaired-a", "a-repaired"
	fix.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleImplementer).Entry.Entry
	mustTake(t, "a's implementer passing repaired-a", apply("repaired", fix))
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	mustTake(t, "a's tester passing repaired-a", apply("tested-again", attestsAt(f, claim.RoleTester, "tester", "pass", "repaired-a", "repaired-a", "a-tested-again")))
	deliverStart(t, f.pool, f.issue.Key, "a", "checker")
	mustTake(t, "a's checker passing repaired-a", apply("checked-again", attestsAt(f, "checker", "checker", "pass", "repaired-a", "repaired-a", "a-checked-again")))
	// The fixture proved a's head at head-a under proveTaskHead's own fact id; this proof of
	// repaired-a is a later fact, under an id of its own.
	proveTaskHeadAs(t, f.pool, f.engine, f.issue.Key, "a", "verified-head-a-repaired")
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.Place.Kind != record.PlaceMerge || a.Counts.Pass != 1 {
		t.Fatalf("once the rework passed, a stands %+v: want it back at its merge with the one return", a)
	}
	if got := besideMergeRetros(t, f); got != retros {
		t.Fatalf("back at its merge, a's run holds %d retros, want %d: no second retro opens", got, retros)
	}
}

// A stop of the task ends the run of its step that runs again beside its merge; an open Dispatch
// child holds the start of such a run as it holds any start, and the fact of its close starts
// exactly one, with no settle of the parent by hand: the mirror's handler writes the child's
// reading first (blockers.Mirror), and the engine's handler of the child's fact derives the parent.
//
// Faults and controls, in merge_rerun.go's startMergeRerun:
// old: if len(open) > 0 {
// new: if false {
// The check fails with "while LEGION-209 is open, a has the runs again [...]: want none".
// And in engine.go's dispatchIssue:
// old: if err := e.settleMergeRerunsOf(ctx, tx, fact.Parent); err != nil {
// new: if err := error(nil); err != nil {
// The check fails with "after the fact of LEGION-209's close, a has the runs again []: want exactly one open".
func TestAStopEndsARunBesideTheMergeAndAnOpenChildHoldsItsStart(t *testing.T) {
	t.Parallel()
	t.Run("the stop", func(t *testing.T) {
		t.Parallel()
		f := besideMergeWalk(t)
		mustTake(t, "a's new head fixed-a", besideMergePush(t, f, "fixed-a", "head-a", "fixed-a"))
		mustTake(t, "the owner's stop of a", applyFactsRaw(t, f.pool, f.engine)("stop", intake.TaskStopped{Issue: f.issue.Key, Task: "a",
			By: claim.Token(treeRoleToken(t, f.issue.Key, claim.RoleArchitect)), Generation: 1}))
		if runs := besideMergeRuns(t, f); len(runs) != 1 || runs[0].Mark != record.RunEnded {
			t.Fatalf("after a's stop, a has the runs again %+v: want its one run ended", runs)
		}
		if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.State != record.TaskStopped {
			t.Fatalf("after its stop, a stands %+v, want it stopped", a)
		}
	})
	t.Run("the open child", func(t *testing.T) {
		t.Parallel()
		f := besideMergeWalk(t)
		merger, retros := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleMerger).Ref, besideMergeRetros(t, f)
		seedMirrorChild(t, f.pool, "LEGION-209", "todo", f.issue.Key)
		mustTake(t, "a's new head fixed-a", besideMergePush(t, f, "fixed-a", "head-a", "fixed-a"))
		if runs := besideMergeRuns(t, f); len(runs) != 0 {
			t.Fatalf("while LEGION-209 is open, a has the runs again %+v: want none", runs)
		}
		if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a"); len(starts) != 0 {
			t.Fatalf("while LEGION-209 is open, a's tester has the starts %+v, want none", starts)
		}
		assertBesideMerge(t, f, "while LEGION-209 is open", merger, retros)
		mirrorChild(t, f.pool, "LEGION-209", f.issue.Key, "done", 2)
		mustTake(t, "the fact of LEGION-209's close", applyFactsRaw(t, f.pool, f.engine)("child-closed", intake.DispatchIssue{Key: "LEGION-209", Seq: 2,
			Type: "issue.closed", Status: "done", Title: "child", Parent: f.issue.Key, Rank: "V"}))
		if runs := besideMergeRuns(t, f); len(runs) != 1 || runs[0].Mark != record.RunOpen {
			t.Fatalf("after the fact of LEGION-209's close, a has the runs again %+v: want exactly one open", runs)
		}
		if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a"); len(starts) != 1 {
			t.Fatalf("after the fact of LEGION-209's close, a's tester has the starts %+v, want one", starts)
		}
		assertBesideMerge(t, f, "after LEGION-209 closed", merger, retros)
	})
}

// The linger of a tree ends the run of a step that runs again beside a member's merge, as it ends
// the step of every member, while the member's merge, which can still land in that linger, keeps
// its run: the place such a run stands at, which is not its task's, lifts no fence of the tree's
// run (runOverByStanding).
//
// Fault: a run beside the merge that the end rule answers before it reads the tree's linger, so it
// outlives the tree's run. Controls, each alone, in run_end.go's runOverByStanding:
// add, after the block `if _, named := runs.ends[run]; !besides || named { return true, nil }`:
//
//	return false, nil
//
// and:
// old: if run.place.Kind != record.PlaceMerge || !s.awaitsMerge() {
// new: if !s.awaitsMerge() {
// Each fails with "after LEGION-207's close lingered its tree, a has the runs again [...]: want its one run ended".
func TestATreesLingerEndsARunBesideAMembersMergeAndKeepsTheMergersRun(t *testing.T) {
	t.Parallel()
	f := besideMergeWalk(t)
	merger := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleMerger).Ref
	// besideMergeWalk builds LEGION-208 as the root of its own tree. It becomes a member of the tree
	// of LEGION-207, a root at reviewing, so the close of that root lingers a tree LEGION-208 stays in.
	root := record.Issue{Key: "LEGION-207", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-207",
		Project: "LEGION", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "in_progress", Rank: "T", LastDispatchSeq: 1}
	seedIssue(t, f.pool, root)
	seedTreeLifecycle(t, f.pool, root.Key)
	seedAt(t, f.pool, root, phase.Reviewing)
	member := issueRecord(t, f.pool, f.issue.Key)
	member.Tree, member.Parent = root.Key, &root.Key
	seedIssue(t, f.pool, *member)
	mustTake(t, "a's new head fixed-a", besideMergePush(t, f, "fixed-a", "head-a", "fixed-a"))
	if runs := besideMergeRuns(t, f); len(runs) != 1 || runs[0].Mark != record.RunOpen {
		t.Fatalf("premise: a's new head left the runs again %+v, want one open", runs)
	}
	mustTake(t, "LEGION-207's close", applyFactsRaw(t, f.pool, f.engine)("root-done", intake.DispatchIssue{Key: root.Key, ResolvedRepo: "sjawhar/legion",
		Seq: 2, Type: "issue.updated", Status: "done", Title: "root", Rank: "T"}))
	if runs := besideMergeRuns(t, f); len(runs) != 1 || runs[0].Mark != record.RunEnded {
		t.Fatalf("after LEGION-207's close lingered its tree, a has the runs again %+v: want its one run ended", runs)
	}
	if run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleMerger); run.Ref != merger || run.Mark != record.RunOpen {
		t.Fatalf("after LEGION-207's close lingered its tree, a's merger works the run %+v, want its open run %+v: its merge can still land", run, merger)
	}
	if at := issueOf(t, f.pool, f.engine, f.issue.Key).Phase; at != phase.Merging {
		t.Fatalf("after LEGION-207's close, %s stands in %s, want merging: a member's issue did not close", f.issue.Key, at)
	}
}

// A new head while the merger's own start is still queued starts no run again, since a start of
// the task's step would take that row's place (record.Postgres.EnqueueStart); the merger's agent
// taking its start (intake.TaskConfirmed) starts exactly one, with no settle by hand.
//
// Fault: a run again that waits for the merger's start and that nothing starts once that start is
// taken. Control, in engine.go's apply:
// old: return intake.Result{}, e.settleMergeRerunsOf(ctx, tx, fact.Issue)
// new: return intake.Result{}, nil
// The check fails with "once the merger took its start, a has the runs again []: want exactly one open".
func TestARunBesideTheMergeWaitsForTheMergersStartAndStartsOnceItIsTaken(t *testing.T) {
	t.Parallel()
	f := besideMergeWalkQueued(t)
	mustTake(t, "a's new head fixed-a", besideMergePush(t, f, "fixed-a", "head-a", "fixed-a"))
	if runs, starts := besideMergeRuns(t, f), startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a"); len(runs) != 0 || len(starts) != 0 {
		t.Fatalf("while the merger's start is queued, a has the runs again %+v and its tester the starts %+v: want neither", runs, starts)
	}
	if queued := startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a"); len(queued) != 1 {
		t.Fatalf("a's new head left the merger the starts %+v, want its one queued start untouched", queued)
	}
	merger, retros := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleMerger).Ref, besideMergeRetros(t, f)
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleMerger)
	mustTake(t, "the merger taking its start", applyFactsRaw(t, f.pool, f.engine)("merger-took", intake.TaskConfirmed{Issue: f.issue.Key,
		Role: claim.RoleMerger, Generation: 1}))
	if runs := besideMergeRuns(t, f); len(runs) != 1 || runs[0].Mark != record.RunOpen || runs[0].Ref.Position() != 2 {
		t.Fatalf("once the merger took its start, a has the runs again %+v: want exactly one open", runs)
	}
	if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a"); len(starts) != 1 {
		t.Fatalf("once the merger took its start, a's tester has the starts %+v, want one", starts)
	}
	assertBesideMerge(t, f, "once the merger took its start", merger, retros)
}

// A merge on GitHub while the merger is held is taken: the daemon undoes nothing, the hold ends
// unproven, the run again ends, the merger is told nothing more, and the issue's architect is told
// once which step never passed again at which head.
//
// Fault: a merge while held that leaves the hold standing and tells nobody. Control, in
// pullrequest.go's merged:
// old: if err := e.mergedWhileRerunHeld(ctx, tx, s, pr); err != nil {
// new: if err := error(nil); err != nil {
// The check fails with "after the merge while held, the hold of a's merger is ...: want merged_unproven".
func TestAMergeWhileTheMergerIsHeldEndsTheHoldUnprovenAndTellsTheArchitect(t *testing.T) {
	t.Parallel()
	f := besideMergeWalk(t)
	mustTake(t, "a's new head fixed-a", besideMergePush(t, f, "fixed-a", "head-a", "fixed-a"))
	pr := f.pulls["a"]
	mustTake(t, "the merge of a's pull request on GitHub", applyFactsRaw(t, f.pool, f.engine)("merged", intake.PullRequestMerged{Repo: pr.Repo,
		Number: pr.Number, HeadSHA: "fixed-a", MergeSHA: "merge-a", Base: "main"}))
	if hold := besideMergeHold(t, f); hold == nil || hold.Stage != record.MergeRerunMergedUnproven || hold.Head != "fixed-a" {
		t.Fatalf("after the merge while held, the hold of a's merger is %+v: want merged_unproven at fixed-a", hold)
	}
	var told []record.Notice
	for _, notice := range noticesOf(t, f.pool, f.issue.Key, "pr-merged") {
		if strings.Contains(notice.Reason, "never passed again at head fixed-a") {
			told = append(told, notice)
		}
	}
	if len(told) != 1 || told[0].Role != claim.RoleArchitect || !strings.Contains(told[0].Reason, "step 2 of task a") {
		t.Fatalf("the architect was told %+v: want one notice naming step 2 of task a and head fixed-a", told)
	}
	if runs := besideMergeRuns(t, f); len(runs) != 1 || runs[0].Mark != record.RunEnded {
		t.Fatalf("after the merge, a has the runs again %+v: want its one run ended", runs)
	}
	if released := besideMergeMessages(t, f, "may merge"); len(released) != 0 {
		t.Fatalf("after the merge while held, a's merger was told %+v, want no release", released)
	}
}

// besideMergeTesterImplemented records a run of a's implementer step by the tester's claim, ended
// at head-a: the tester, whose pass a new head makes stale, ran an implementation of a, so the
// authorship read of its run again beside the merge reads the commits (record.ScreenAuthorship).
func besideMergeTesterImplemented(t *testing.T, f *attestationFixture) {
	t.Helper()
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, f.issue.Key, 1, "a"), stepPlace(1), record.RunStart{
			Claim: agentClaim(t, f.issue.Key, "tester"), StartedAt: stepClock,
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: StepID(f.issue.Key, 1, ref.Place(), ref.Starts()), Task: "a", Kind: record.PlaceStep, Step: 1,
					Role: "implementer", Type: string(plan.TypeImplementation), Agent: string(agentClaim(t, f.issue.Key, "tester")),
					Generation: 1, StartedAt: new(stepClock)}
			}})
		if err != nil {
			return err
		}
		_, _, err = records.EndRun(ctx, tx, run.Ref, "head-a")
		return err
	})
}

// The authorship read of a step that runs again beside the merge is level-triggered: where its
// agent authored the judged work, the start queues one read and writes no wait on the task at its
// merge, and the read's answer, an author, starts a fresh agent's run, still with no wait written.
//
// Fault: the authorship wait written on the merging task, which the merger's run then reads as a
// step that waits. Control, in authorship.go's waitForAuthor:
// old: if s.rerun == nil {
// new: if true {
// The wait makes the merger's step one no start runs, so the new head's own fact fails where its
// settle sends the waiting task through a start at its merge, which raises the merger's entry, with
// "ApplyFact fixed-a: raise the merger's entry on LEGION-208: task "a" stands at no step a start runs".
func TestAnAuthorshipReadBesideTheMergeStartsAFreshAgentWithNoWait(t *testing.T) {
	t.Parallel()
	f := besideMergeWalk(t)
	merger, retros := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleMerger).Ref, besideMergeRetros(t, f)
	besideMergeTesterImplemented(t, f)
	mustTake(t, "a's new head fixed-a", besideMergePush(t, f, "fixed-a", "head-a", "fixed-a"))
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.StepWait != record.StepWaitNone {
		t.Fatalf("while its authorship read is owed, a stands %+v: want no wait of its step", a)
	}
	// The premise the rest reads: the screen answered that the commits must be read (a read queued,
	// no decision kept on the task), so the start waits for that read and is not decided at once.
	if reads, starts, a := authorReadsOf(t, f), startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a"), tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; len(reads) != 1 ||
		reads[0].Position != 2 || len(starts) != 0 || a.AuthorDecision != nil {
		t.Fatalf("premise: a's new head queued the authorship reads %+v and the tester's starts %+v, a's decision %+v: want one read of step 2, no start and no decision",
			reads, starts, a.AuthorDecision)
	}
	fact := authorReadFact(t, f, record.AuthorshipAuthor)
	mustTake(t, "the tester's authorship read", applyFactsRaw(t, f.pool, f.engine)("author-read", fact))
	starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a")
	if len(starts) != 1 || startClaim(t, f.issue.Key, starts[0]) == fact.Candidate {
		t.Fatalf("the author's read started %+v: want one start, of a fresh agent rather than %s", starts, fact.Candidate)
	}
	runs := besideMergeRuns(t, f)
	if len(runs) != 1 || runs[0].Claim == fact.Candidate || runs[0].Author == nil || runs[0].Author.Verdict != record.AuthorshipAuthor {
		t.Fatalf("the author's read left the runs again %+v: want one run of a fresh agent keeping the author's decision", runs)
	}
	assertBesideMerge(t, f, "after the authorship read", merger, retros)
}

// A lost authorship read of a step that runs again beside the merge is queued again by the settle
// of the next fact that writes the issue, the trigger of the sweep that queues again the lost read
// of a step that waits (authorAgain), and no start, run or wait is written. The task waits for no
// read, so that sweep does not visit it; the settle (SettleFact) runs settleAttestations, whose
// derive (settleMergeRerun) reaches waitForAuthor, on every issue it hands that sweep, and before
// it. Here the first read is queued by the merger's taking of its start (intake.TaskConfirmed,
// settleMergeRerunsOf), a path apart from settleAttestations, so the control below leaves it queued.
//
// Fault: a lost read that nothing queues again, so the merger waits for good. Control, in
// attestation.go's settleAttestations:
// old: if err := e.settleMergeRerun(ctx, tx, *issue, stored, task, evidence); err != nil {
// new: if err := error(nil); err != nil {
// The check fails with "after the sweep, a has the authorship reads []: want the lost read ... queued again, once".
func TestALostAuthorshipReadBesideTheMergeIsQueuedAgainByTheSweep(t *testing.T) {
	t.Parallel()
	f := besideMergeWalkQueued(t)
	besideMergeTesterImplemented(t, f)
	mustTake(t, "a's new head fixed-a", besideMergePush(t, f, "fixed-a", "head-a", "fixed-a"))
	merger, retros := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleMerger).Ref, besideMergeRetros(t, f)
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleMerger)
	mustTake(t, "the merger taking its start", applyFactsRaw(t, f.pool, f.engine)("merger-took", intake.TaskConfirmed{Issue: f.issue.Key,
		Role: claim.RoleMerger, Generation: 1}))
	reads := authorReadsOf(t, f)
	if len(reads) != 1 || reads[0].Position != 2 {
		t.Fatalf("premise: once the merger took its start, a has the authorship reads %+v, want one read of step 2", reads)
	}
	if _, err := f.pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = 'step_author'`, f.issue.Key); err != nil {
		t.Fatalf("lose the authorship read of a's step 2: %v", err)
	}
	onTask(t, f.pool, f.engine, f.issue.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.WriteIssue(ctx, tx, s.issue)
	})
	if again := authorReadsOf(t, f); len(again) != 1 || again[0] != reads[0] {
		t.Fatalf("after the sweep, a has the authorship reads %+v: want the lost read %+v queued again, once", again, reads[0])
	}
	starts, runs, a := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a"), besideMergeRuns(t, f), tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	if len(starts) != 0 || len(runs) != 0 || a.AuthorDecision != nil {
		t.Fatalf("after the sweep, a's tester has the starts %+v, a the runs again %+v and the decision %+v: want no start, no run and no decision", starts, runs, a.AuthorDecision)
	}
	assertBesideMerge(t, f, "after the sweep", merger, retros)
}
