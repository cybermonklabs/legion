package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The merge moves the issue from merging into verifying while the retro beside the merge is open,
// and the retro goes on there: the merge leaves the run's run_retros row open and drops nothing of
// the retro, so the start of the retro the sign-off queued for the implementer is still queued
// after the merge, with the same task. The retro's report is then taken while the issue verifies:
// it ends the row passed by the report, and the issue stays in verifying. That such a start still
// reaches the implementer while the issue verifies is the daemon's to show, where the outbox's
// fence of the start runs (internal/daemon's
// TestARetroStartReachesTheImplementerWhileTheIssueVerifies).
func TestARetroBesideTheMergeKeepsItsTaskWhileTheIssueVerifies(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	r.runTo(t, key, phase.Merging)
	starts := retroStartsOf(supervisesSince(t, r.pool, key, 0))
	if len(starts) != 1 || starts[0].Role != claim.RoleImplementer || starts[0].RetroRun != 1 {
		t.Fatalf("starts of the retro at the sign-off = %+v, want the implementer's one of run 1", starts)
	}

	r.apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"})
	verifying := issueRecord(t, r.pool, key)
	if verifying.Phase != phase.Verifying {
		t.Fatalf("%s after its merge stands in %s, want verifying: the merge moves it there while the retro runs", key, verifying.Phase)
	}
	if row, _ := runRetroOf(t, r.pool, key, 1); !row.open() {
		t.Fatalf("the run_retros row after the merge = %+v, want the retro beside the merge still open", row)
	}
	if again := retroStartsOf(supervisesSince(t, r.pool, key, 0)); len(again) != 1 || again[0].Task != starts[0].Task {
		t.Fatalf("starts of the retro after the merge = %+v, want the sign-off's one, still queued", again)
	}

	if result := r.report(t, key, 1); result.Refusal != nil {
		t.Fatalf("the retro's report while %s verifies was refused: %+v", key, result.Refusal)
	}
	if row, _ := runRetroOf(t, r.pool, key, 1); row.ended == nil || row.outcome != record.RetroOutcomePassed || row.endedBy != record.RetroEndReport {
		t.Fatalf("the run_retros row after the report = %+v, want it ended passed by the report", row)
	}
	issueStandsIn(t, r.pool, key, phase.Verifying)
}

// The close from verifying keeps the open retro beside the merge, as a close from merging does
// (TestACloseAfterAMergersReturnOwesNoSecondRetroAndACloseFromMergingKeepsItsOpenRetro). The issue
// walks into merging, where the sign-off starts the merger and the retro beside it; its pull
// request merges while the retro is open, so it stands in verifying with the retro open; then the
// terms of its close are met, a read of its checks and the pass of its production check, and it
// closes from verifying to done (closeOnChecks). The close owes no second retro, since the run's
// retro started at the sign-off (retroAtClose), and the root's close spares the retro's agent from
// the linger's suspension (beginLinger). After the close the run_retros row is still open, with no
// end and no outcome, nothing stops the implementer's claim, and no IssueSuspend takes its pod. The
// retro's later report is then taken: it ends the row passed by the report and rates the plan on
// the retro's step record, and that end, not the close, retires the implementer
// (finishRetroAfterClose). Its control: the close from verifying ending the open retro
// (EndOpenRetro in closeOnChecks), under which the row is no longer open after the close and the
// report is refused RETRO_NOT_OPEN.
func TestTheCloseFromVerifyingKeepsTheOpenRetroBesideTheMerge(t *testing.T) {
	t.Parallel()
	t.Run("a root, whose close lingers its tree", func(t *testing.T) {
		t.Parallel()
		const key, run = "LEGION-208", uint64(1)
		r := newRetroRig(t)
		r.root(t, phase.Admitted)
		r.runTo(t, key, phase.Merging)
		agent := treeRoleToken(t, key, claim.RoleImplementer)
		seedRunClaim(t, r.pool, key, claim.RoleImplementer, run, "working", "", "ses-implementer-"+key)
		if row, found := runRetroOf(t, r.pool, key, run); !found || !row.open() || row.agent != agent {
			t.Fatalf("the run_retros row of %s in merging = %+v (found %t), want the retro beside the merge open, run by %s", key, row, found, agent)
		}

		r.apply("merged-"+key, intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"})
		issueStandsIn(t, r.pool, key, phase.Verifying)
		if row, _ := runRetroOf(t, r.pool, key, run); !row.open() {
			t.Fatalf("the run_retros row of %s after its merge = %+v, want the retro beside the merge still open", key, row)
		}

		closed := lastOutboxID(t, r.pool)
		r.closeOnChecks(t, key, run)
		if row, _ := runRetroOf(t, r.pool, key, run); !row.open() || row.ended != nil || row.outcome != "" || row.endedBy != "" {
			t.Fatalf("the run_retros row of %s after its close from verifying = %+v, want the retro beside the merge still open, with no end and no outcome",
				key, row)
		}
		assertNoRetroQueued(t, r.pool, key, closed)
		if _, ends, _ := retroStepsSince(t, r.pool, key, closed); len(ends) != 0 {
			t.Fatalf("ends of the retro's step row at the close of %s = %+v, want none: the retro goes on", key, ends)
		}
		assertSpared(t, r.pool, key, closed, claim.RoleImplementer)

		reported := lastOutboxID(t, r.pool)
		if result := r.report(t, key, run); result.Refusal != nil {
			t.Fatalf("the retro's report after the close of %s from verifying was refused: %+v", key, result.Refusal)
		}
		if row, _ := runRetroOf(t, r.pool, key, run); row.ended == nil || row.outcome != record.RetroOutcomePassed || row.endedBy != record.RetroEndReport {
			t.Fatalf("the run_retros row of %s after the report = %+v, want it ended passed by the report", key, row)
		}
		_, ends, rated := retroStepsSince(t, r.pool, key, reported)
		if len(ends) != 1 || resultOf(ends[0]) != string(ResultPassed) || len(rated) != 1 || rated[0].PlanRating.Rating != 4 {
			t.Fatalf("the retro's step records of %s after the report: ends %+v, ratings %+v; want one end, passed, and the plan rated 4", key, ends, rated)
		}
		if stops := stopsOf(supervisesSince(t, r.pool, key, reported), claim.RoleImplementer); len(stops) != 1 || stops[0].Op != "issue_close" {
			t.Fatalf("stops of %s's implementer at the retro's report = %+v, want the one issue_close the retro's end writes", key, stops)
		}
	})
}

// The next change a check's fail starts waits for run 1's retro beside the merge (R22): that
// retro's step run is open while the retro is (openRetroOn), and no change starts while
// a run of the issue is open (startChangeIfDue). LEGION-208 walks into merging, which opens the
// retro of run 1, merges into verifying with the retro still open, and the read an hour after the
// merge (changeDue) answers a check failed: the issue stays at generation 1 with no next change
// and the retro open. The retro's report then ends the retro passed by its report, and its run at
// that fact's settle, whose judge of the close starts the change: generation 2, which holds no
// open retro of run 1 or of any run. A late report of run 1's retro is refused naming its end by
// the report. Its control: startChangeIfDue without its read of the open runs, under which the
// read starts the change at once and ends the retro stopped by the next change's start
// (record.RetroEndNextChange).
func TestANextChangeWaitsForTheOpenRetroBesideTheMergeOfTheRunBefore(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	// The merge's base branch is what a read's basis is held to (record.CloseFacts).
	seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/" + key, Base: "main", HeadSHA: headOne, Failing: []string{}})
	r.runTo(t, key, phase.Merging)
	r.apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42", HeadSHA: headOne, MergedAt: retroOpened})
	issueStandsIn(t, r.pool, key, phase.Verifying)
	if row, _ := runRetroOf(t, r.pool, key, 1); !row.open() {
		t.Fatalf("the run_retros row of run 1 in verifying = %+v, want the retro beside the merge open", row)
	}

	r.at(time.Hour + time.Minute)
	r.readChecks("read-the-fail:"+key, key, 1, failing("c-after", "merge-42"))
	if held := issueRecord(t, r.pool, key); held.Generation != 1 || held.NextChange != 0 {
		t.Fatalf("%s after the read of the failed check = generation %d, next change %d; want generation 1 and no next change while the retro's run is open",
			key, held.Generation, held.NextChange)
	}
	if row, _ := runRetroOf(t, r.pool, key, 1); !row.open() {
		t.Fatalf("the run_retros row of run 1 after the read = %+v, want the retro beside the merge still open", row)
	}

	mustTake(t, "the retro's report", r.report(t, key, 1))
	if changed := issueRecord(t, r.pool, key); changed.Generation != 2 || changed.NextChange != 2 {
		t.Fatalf("%s after the retro's report = generation %d, next change %d; want the next change, generation 2", key,
			changed.Generation, changed.NextChange)
	}
	row, found := runRetroOf(t, r.pool, key, 1)
	if !found || row.open() || row.outcome != record.RetroOutcomePassed || row.endedBy != record.RetroEndReport {
		t.Fatalf("the run_retros row of run 1 after the next change = %+v (found %t), want its retro ended passed by %q", row, found, record.RetroEndReport)
	}
	for _, run := range runRetrosOf(t, r.pool, key) {
		if run.open() {
			t.Fatalf("the run_retros rows of %s in generation 2 = %+v, want no open retro", key, runRetrosOf(t, r.pool, key))
		}
	}
	const words = "by its report"
	late := r.apply("late-retro-report:"+key, intake.RetroReport{Issue: key, Claim: claim.Token(treeRoleToken(t, key, claim.RoleImplementer)),
		Generation: 1, PlanRating: record.PlanRating{Rating: 4, Reason: "The plan put the tests first."}})
	if refusalCode(late) != "RETRO_NOT_OPEN" || !strings.Contains(late.Refusal.Message, words) {
		t.Fatalf("a late report of run 1's retro after the next change = %+v, want RETRO_NOT_OPEN naming its end %q", late.Refusal, words)
	}
}

// retroAtTheMerge walks LEGION-208 version 1 (`implementer reviewer`) on the line of the retro
// beside the merge into merging, which starts the merger and opens the retro: where each test of a
// task that leaves its merge starts.
func retroAtTheMerge(t *testing.T) (*retroRig, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	pr := recordedPR(t, pool, root.Key)
	pr.HeadSHA = headOne
	seedPR(t, pool, pr)
	key, gen := root.Key, root.Generation
	mustTake(t, "version 1", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	r := &retroRig{pool: pool, engine: engine, apply: apply}
	r.walkTo(t, key, phase.Merging)
	issueStandsIn(t, pool, key, phase.Merging)
	if row, found := runRetroOf(t, pool, key, gen); !found || !row.open() {
		t.Fatalf("the run_retros row of %s in merging = %+v (found %t), want the retro beside the merge open", key, row, found)
	}
	return r, root
}

// stopAtTheMerge is retroAtTheMerge, then the owner's stop, which holds LEGION-208 from merging
// with task a stopped at its merge and the retro still open.
func stopAtTheMerge(t *testing.T) (*retroRig, record.Issue) {
	t.Helper()
	r, root := retroAtTheMerge(t)
	key := root.Key
	if result := r.apply("stop", ownersStop(t, root, "a")); result.Refusal != nil {
		t.Fatalf("the owner's stop of task a at its merge was refused: %+v", result.Refusal)
	}
	if stopped := issueRecord(t, r.pool, key); stopped.Phase != phase.Held || stopped.Hold == nil || stopped.Hold.From != phase.Merging {
		t.Fatalf("%s after the stop stands in %s with hold %+v, want held from merging", key, stopped.Phase, stopped.Hold)
	}
	if row, _ := runRetroOf(t, r.pool, key, root.Generation); !row.open() {
		t.Fatalf("the run_retros row after the stop = %+v, want the retro still open: a stop at the merge moves no work back", row)
	}
	return r, root
}

// runsOfEachPlace is the count of key's runs of each task and kind of place, keyed
// "<task>/<kind>", as step_starts holds them.
func runsOfEachPlace(t *testing.T, r *retroRig, key string) map[string]int64 {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select task || '/' || kind, count(*) from step_starts where issue = $1 group by 1`, key)
	if err != nil {
		t.Fatalf("count the runs of %s: %v", key, err)
	}
	defer rows.Close()
	runs := map[string]int64{}
	for rows.Next() {
		var place string
		var n int64
		if err := rows.Scan(&place, &n); err != nil {
			t.Fatalf("count the runs of %s: %v", key, err)
		}
		runs[place] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the runs of %s: %v", key, err)
	}
	return runs
}

// leftItsMerge fails unless key's retro of run gen ended, after what names, as the retro of a task
// that left its merge ends: stopped by cause, with no run of a retro left open. A relaunch of the
// retro's agent on another role profile (ClaimLaunched, splitAtProfile) then starts no run of a
// retro, and the retro's report is refused RETRO_NOT_OPEN, naming cause's words
// (record.RunRetro.EndedHow) and no merger where none sent the work back, with its key unspent,
// logs one line naming the issue, task a and the run, and writes nothing: no end of run_retros, no
// step record and no run. It answers the runs the relaunch started, keyed as runsOfEachPlace keys
// them, which a caller's control reads.
func leftItsMerge(t *testing.T, r *retroRig, key string, gen uint64, cause record.RetroEndCause, what string) map[string]int64 {
	t.Helper()
	ended, found := runRetroOf(t, r.pool, key, gen)
	if !found || ended.open() || ended.outcome != record.RetroOutcomeStopped || ended.endedBy != cause {
		t.Errorf("the run_retros row after %s = %+v (found %t), want the retro beside the merge ended stopped by %q",
			what, ended, found, cause)
	}
	var open int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from step_starts where issue = $1 and kind = $2 and run = 'open'`,
		key, record.PlaceRetro).Scan(&open); err != nil {
		t.Fatalf("count the open retro runs of %s: %v", key, err)
	}
	if open != 0 {
		t.Errorf("open retro runs of %s after %s = %d, want none", key, what, open)
	}

	agent := treeRoleToken(t, key, claim.RoleImplementer)
	if ended.agent != agent {
		t.Fatalf("the agent of %s's retro of run %d is %q, want %q, whose launch and report these are: another agent's would be passed over or refused for that alone",
			key, gen, ended.agent, agent)
	}
	seedRunClaim(t, r.pool, key, claim.RoleImplementer, gen, "working", "", "ses-implementer-"+key)
	const launch = 2
	if _, err := r.pool.Exec(t.Context(), `update claims set generation = $2 where token = $1`, agent, launch); err != nil {
		t.Fatalf("raise the generation of %s's claim to the launch's: %v", agent, err)
	}
	before := runsOfEachPlace(t, r, key)
	mustTake(t, "the relaunch on another role profile", r.apply("relaunch", intake.ClaimLaunched{Issue: key, Claim: claim.Token(agent),
		Generation: launch, Profile: "relaunched"}))
	relaunched := map[string]int64{}
	for place, n := range runsOfEachPlace(t, r, key) {
		if n > before[place] {
			relaunched[place] = n - before[place]
		}
	}
	for place := range relaunched {
		if strings.HasSuffix(place, "/"+record.PlaceRetro) {
			t.Errorf("the relaunch of %s's retro agent after %s started the runs %v, want no run of a retro: it started %s again", key, what, relaunched, place)
		}
	}

	reported, _ := runRetroOf(t, r.pool, key, gen)
	runs := runsOfEachPlace(t, r, key)
	mark := lastOutboxID(t, r.pool)
	var logged bytes.Buffer
	r.engine.log = slog.New(slog.NewJSONHandler(&logged, nil))
	result := r.report(t, key, gen)
	words := record.RunRetro{EndedBy: cause}.EndedHow()
	if refusalCode(result) != "RETRO_NOT_OPEN" || !result.Unspent || !strings.Contains(result.Refusal.Message, words) ||
		cause != record.RetroEndReturn && strings.Contains(result.Refusal.Message, "merger") {
		t.Errorf("the late report of %s's retro of run %d after %s = %+v (refusal %+v), want RETRO_NOT_OPEN naming its end %q and no merger, its key unspent",
			key, gen, what, result, result.Refusal, words)
	}
	if lines := logLines(t, &logged, slog.LevelInfo, "a report of a retro that is not open is refused"); len(lines) != 1 ||
		lines[0]["issue"] != key || lines[0]["task"] != "a" || lines[0]["run"] != float64(gen) || lines[0]["ended_by"] != string(cause) {
		t.Errorf("the log lines of the refused late report after %s = %+v, want one naming %s, task a, run %d and its end %s:\n%s",
			what, lines, key, gen, cause, logged.String())
	}
	if written := rowsSince(t, r.pool, key, string(record.OutboxKindStepRecord), mark); len(written) != 0 {
		_, ends, rated := retroStepsSince(t, r.pool, key, mark)
		t.Errorf("the late report of %s's retro of run %d after %s wrote %d step records, among them the retro ends %+v and the plan ratings %+v; want none",
			key, gen, what, len(written), ends, rated)
	}
	after, _ := runRetroOf(t, r.pool, key, gen)
	if after.open() != reported.open() || after.outcome != reported.outcome || after.endedBy != reported.endedBy ||
		(after.ended == nil) != (reported.ended == nil) || after.ended != nil && !after.ended.Equal(*reported.ended) {
		t.Errorf("the run_retros row after the late report = %+v, want it as it was, %+v", after, reported)
	}
	if now := runsOfEachPlace(t, r, key); !maps.Equal(now, runs) {
		t.Errorf("the runs of %s after the late report = %v, want them as they were, %v", key, now, runs)
	}
	return relaunched
}

// A task of one run stopped by its owner at its merge while the retro beside the merge is open,
// and started again at its first step by a later version of the plan (startAtFirstStep), leaves
// its merge: the retro beside the merge ends stopped by the restart (endRetroBesideMerge,
// record.RetroEndRestart), and nothing of it stays queued. Version 2 (`implementer tester`) starts
// task a again in implementing. Its control: startAtFirstStep without its call of
// endRetroBesideMerge, under which the retro stays open after the restart.
func TestALaterVersionRestartingATaskStoppedInMergingEndsItsRetro(t *testing.T) {
	t.Parallel()
	r, root := stopAtTheMerge(t)
	key, gen := root.Key, root.Generation

	mustTake(t, "version 2", r.apply(planID(key, gen, 2), ownersPlan(t, key, gen, 2, givenTask(t, "Build the widget.", "implementer", "tester"))))
	issueStandsIn(t, r.pool, key, phase.Implementing)
	if task := taskOf(t, r.pool, r.engine, key); task.State != record.TaskRunning || task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
		t.Fatalf("task a after version 2 = %+v, want it running at step 1", task)
	}
	row, found := runRetroOf(t, r.pool, key, gen)
	if !found || row.open() || row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndRestart {
		t.Fatalf("the run_retros row after the restart = %+v (found %t), want the retro beside the merge ended stopped by %q",
			row, found, record.RetroEndRestart)
	}
	if starts := retroStartsOf(supervisesSince(t, r.pool, key, 0)); len(starts) != 0 {
		t.Fatalf("starts of the retro queued after the restart = %+v, want none", starts)
	}
}

// A task stopped at its merge that a later version restarts while a task it needs is not done
// waits at no act (startAtFirstStep, waitAtNoAct), and leaves its merge all the same: its retro
// beside the merge ends stopped by the restart (endRetroBesideMerge, record.RetroEndRestart),
// before its needs are read, so no open run of a retro stands under a task that has not started.
// Version 2 adds task c and makes a
// need it: a waits for c at no act. A relaunch of the retro's agent then starts no retro again,
// and the retro's late report is refused RETRO_NOT_OPEN and writes nothing (leftItsMerge).
//
// The fault it catches is the retro left open by the restart that waits (its control:
// startAtFirstStep ending the retro only after its read of the needs, under which the retro stays
// open, the relaunch starts a's retro again, and the late report is taken and rates the plan on
// a's retro record).
func TestARestartOfATaskStoppedInMergingThatWaitsForANeedEndsItsRetro(t *testing.T) {
	t.Parallel()
	r, root := stopAtTheMerge(t)
	key, gen := root.Key, root.Generation

	needing := givenTask(t, "Build the widget.", "implementer", "reviewer")
	needing.Needs = []string{"c"}
	// c's own tester attests its work: the workflow refuses a new task no step attests.
	needed := plan.Task{ID: "c", Text: "Build the base.", Steps: []plan.Step{{Role: "implementer", Key: "c"}, {Role: "tester", Key: "c"}}}
	mustTake(t, "version 2", r.apply(planID(key, gen, 2), ownersPlan(t, key, gen, 2, needed, needing)))
	if a := tasksOf(t, r.pool, r.engine, key)["a"]; a.State != record.TaskWaiting || a.Place != (record.TaskPlace{}) {
		t.Fatalf("task a after version 2 = %+v, want it waiting at no act for c", a)
	}
	leftItsMerge(t, r, key, gen, record.RetroEndRestart, "the restart that waits for c")
}

// A version cannot replace a stopped task that reached its merge. The refusal must keep the
// existing plan, the task's open pull request and records, and its retro beside the merge.
func TestALaterVersionCannotRemoveATaskStoppedInMerging(t *testing.T) {
	t.Parallel()
	r, root := stopAtTheMerge(t)
	key, gen := root.Key, root.Generation
	standing := planStandingOf(t, r.pool, r.engine, key, gen)
	a, found := standing.plan.TaskOf("a")
	pull := recordedPR(t, r.pool, key)
	retro, open := runRetroOf(t, r.pool, key, gen)
	readRuns := func() []record.Run {
		t.Helper()
		var runs []record.Run
		applyInTx(t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			runs, err = r.engine.store.Runs(ctx, tx, []string{key})
			return err
		})
		return runs
	}
	runs := readRuns()
	if !found || a.State != record.TaskStopped || a.Branch == "" || pull.Number != 42 ||
		pull.State != record.PullRequestOpen || len(runs) == 0 || !open || !retro.open() {
		t.Fatalf("premise: need stopped a with a branch, open pull request #42, runs and an open retro; got task %+v, pull %+v, %d runs, retro %+v", a, pull, len(runs), retro)
	}

	replacing := plan.Task{ID: "b", Text: "Build the widget again.", Steps: []plan.Step{{Role: "implementer", Key: "b"}, {Role: "reviewer"}}}
	id := planID(key, gen, 2)
	result := r.apply(id, ownersPlan(t, key, gen, 2, replacing))
	if refusalCode(result) != "PLAN_REFUSED" || len(result.Refusal.Reasons) != 1 {
		t.Fatalf("the version returned %+v, want PLAN_REFUSED naming a's work", result.Refusal)
	}
	reason := result.Refusal.Reasons[0]
	if reason.Task != "a" || !strings.Contains(reason.Reason, "the branch "+a.Branch) ||
		!strings.Contains(reason.Reason, "pull request #42") || !strings.Contains(reason.Reason, "a run of step") {
		t.Fatalf("the refusal = %+v, want task a, branch %s, pull request #42, and its run", reason, a.Branch)
	}
	if after := planStandingOf(t, r.pool, r.engine, key, gen); !reflect.DeepEqual(after, standing) || !result.Unspent || processed(t, r.pool, id) {
		t.Fatalf("the refusal changed the plan standing or spent the fact: before %+v, after %+v", standing, after)
	}
	if after := recordedPR(t, r.pool, key); !reflect.DeepEqual(after, pull) {
		t.Fatalf("the refusal changed pull request #42: before %+v, after %+v", pull, after)
	}
	if after := readRuns(); !reflect.DeepEqual(after, runs) {
		t.Fatalf("the refusal changed the existing runs: before %+v, after %+v", runs, after)
	}
	if after, found := runRetroOf(t, r.pool, key, gen); !found || !reflect.DeepEqual(after, retro) {
		t.Fatalf("the refusal changed the open retro: before %+v, after %+v", retro, after)
	}
}

// mergeMoved is version 2 of LEGION-208's plan: task a as version 1 gave it, and task d, which
// needs it, so d is the task that merges and a merges no more. d's own tester attests its work,
// since the workflow refuses a new task no step attests.
func mergeMoved(t *testing.T, key string, gen uint64) intake.PlanGiven {
	t.Helper()
	kept := givenTask(t, "Build the widget.", "implementer", "reviewer")
	needing := plan.Task{ID: "d", Text: "Document the widget.", Needs: []string{"a"}, Steps: []plan.Step{{Role: "implementer", Key: "d"}, {Role: "tester", Key: "d"}}}
	return ownersPlan(t, key, gen, 2, kept, needing)
}

// A later version that keeps the task stopped at its merge, unchanged, and makes a new task need
// it moves the merge away from it (writeVersion): a stays stopped where it stood, and no longer
// merges, so its retro beside the merge ends stopped by the move of the merge
// (endRetroBesideMerge, record.RetroEndMergeMoved), in the version's own fact. A relaunch of the
// retro's agent then starts no retro again, and the retro's
// late report is refused RETRO_NOT_OPEN and writes nothing (leftItsMerge).
//
// If moving the merge leaves the earlier retro open, the relaunch would start it again and
// a late report could rate the plan on the wrong task's retro record.
func TestALaterVersionMovingTheMergeFromATaskStoppedInMergingEndsItsRetro(t *testing.T) {
	t.Parallel()
	r, root := stopAtTheMerge(t)
	key, gen := root.Key, root.Generation

	mustTake(t, "version 2", r.apply(planID(key, gen, 2), mergeMoved(t, key, gen)))
	if tasks := tasksOf(t, r.pool, r.engine, key); tasks["a"].State != record.TaskStopped || tasks["d"].State != record.TaskWaiting {
		t.Fatalf("the tasks after version 2 = %+v, want a still stopped and d waiting for it", tasks)
	}
	leftItsMerge(t, r, key, gen, record.RetroEndMergeMoved, "the move of the merge from a to d")
}

// The retro beside the merge goes on while its issue verifies, and a later version given then that
// makes a new task need the task that merged moves the merge away from it (writeVersion), so that
// retro ends stopped by the move of the merge (endRetroBesideMerge, record.RetroEndMergeMoved), in
// the version's own fact, with no rating, as any move out of merging ends a retro that has not
// reported (transition). A relaunch of the
// retro's agent then starts no retro again, and the retro's late report is refused RETRO_NOT_OPEN
// and writes nothing (leftItsMerge).
//
// The fault it catches is the retro left open under a task that no longer merges (its control:
// writeVersion ending the retro only for a removed task, under which the retro stays open, the
// relaunch starts a's retro again, and the late report rates the plan on d's retro record).
func TestALaterVersionMovingTheMergeAfterItLandedEndsTheRetroBesideIt(t *testing.T) {
	t.Parallel()
	r, root := retroAtTheMerge(t)
	key, gen := root.Key, root.Generation
	mustTake(t, "merged-42", r.apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"}))
	issueStandsIn(t, r.pool, key, phase.Verifying)
	if row, _ := runRetroOf(t, r.pool, key, gen); !row.open() {
		t.Fatalf("the run_retros row after the merge = %+v, want the retro beside the merge still open", row)
	}

	mustTake(t, "version 2", r.apply(planID(key, gen, 2), mergeMoved(t, key, gen)))
	if tasks := tasksOf(t, r.pool, r.engine, key); len(tasks) != 2 || tasks["d"].Task != "d" {
		t.Fatalf("the tasks after version 2 = %+v, want a and d", tasks)
	}
	leftItsMerge(t, r, key, gen, record.RetroEndMergeMoved, "the move of the merge from a to d after a's merge")
}

// A retro left open under a task the plan no longer names as the one that merges, as data an
// earlier release wrote can hold it past a version that removed that task or made a new task need
// it, is the retro of that task still: its report is taken, ends the retro's own run passed and
// writes its rating onto that run's record (rateReportedRetro, by the retro's own task), and writes no record of
// the task that merges now. Each case writes the version's rows by hand, past writeVersion, which
// ends such a retro.
//
// The fault it catches is a report rated on the record of the plan's task that merges (its
// control: retroReported rating and naming the end of the retro of retroScope's task, under which
// the rating lands on b's or d's retro record and a's own run ends stopped).
func TestTheReportOfARetroLeftOpenPastAMoveOfTheMergeRatesItsOwnRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		removes bool
		task    record.PlanTask
	}{
		{name: "a removed, b given in its place", removes: true, task: record.PlanTask{Task: "b", BlockText: "Build the widget again.", State: record.TaskWaiting}},
		{name: "a kept, d given needing it", task: record.PlanTask{Task: "d", BlockText: "Document the widget.", Needs: []string{"a"}, State: record.TaskWaiting}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, root := stopAtTheMerge(t)
			key, gen := root.Key, root.Generation
			task := tc.task
			task.Issue, task.Generation, task.PlanVersion = key, gen, 2
			seedRecord(t, r.pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				if tc.removes {
					if err := records.DeleteTasks(t.Context(), tx, key, gen, []string{"a"}); err != nil {
						return err
					}
				}
				v := record.PlanVersion{Issue: key, Generation: gen, Version: 2, ArtifactID: planArtifact, Source: record.PlanSourceOwner,
					GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: retroOpened}
				return records.PutPlan(t.Context(), tx, v, []record.PlanTask{task},
					[]record.PlanStep{{Issue: key, Generation: gen, Task: task.Task, Position: 1, Role: "implementer", Type: plan.TypeImplementation}})
			})
			if row, _ := runRetroOf(t, r.pool, key, gen); !row.open() {
				t.Fatalf("the run_retros row after the version's rows = %+v, want the retro still open, as writeVersion of a release before left it", row)
			}

			mark := lastOutboxID(t, r.pool)
			if result := r.report(t, key, gen); result.Refusal != nil || result.Unspent {
				t.Fatalf("the report of the retro left open = %+v (refusal %+v), want it taken", result, result.Refusal)
			}
			if row, _ := runRetroOf(t, r.pool, key, gen); row.open() || row.outcome != record.RetroOutcomePassed || row.endedBy != record.RetroEndReport {
				t.Errorf("the run_retros row after the report = %+v, want it ended passed by the report", row)
			}
			for _, row := range rowsSince(t, r.pool, key, string(record.OutboxKindStepRecord), mark) {
				var write record.StepRecord
				if err := json.Unmarshal(row.payload, &write); err != nil {
					t.Fatalf("decode step record row %d of %s: %v", row.id, key, err)
				}
				if write.Task != "a" {
					t.Errorf("the report wrote the step record %+v of task %s, want records of a, the retro's own task, alone", write, write.Task)
				}
			}
			_, ends, rated := retroStepsSince(t, r.pool, key, mark)
			if len(ends) != 1 || len(rated) != 1 || ends[0].Task != "a" || resultOf(ends[0]) != string(ResultPassed) || rated[0].ID != ends[0].ID {
				t.Errorf("the report's retro step ends %+v and plan ratings %+v, want one end of a's retro run, passed, and the rating on that run's record", ends, rated)
			}
		})
	}
}
