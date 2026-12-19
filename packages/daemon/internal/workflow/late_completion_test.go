package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// INFRA-6532 (ProgressProof's FactNext, LateCompletion.md): a worker's completion of a run that
// already ended in the issue's current generation reaches the workflow, since the completion route
// reads the claim's open run, else its latest run there (record.Store.RunOfClaim), and its one fence
// on the run is the generation. Where the run's task now waits for its join, a report the workflow
// judged current moved the task out of that wait (the engine's moveTask), and the join's queued
// task_branch row then finished without acting (daemon/outbox_task_branch.go). LEGION ruled at
// 2026-12-19 18:27:35Z that such a report is refused 409 HANDOFF_JOIN_WAITING with its key unspent,
// whatever the step's type and whether the plan attests (intake.JoinWaiting). The tests below drive
// the two routes to such a run through the engine and hold the task to what its join wait owes it:
//
//   - a rejoin: the settle joins a running task again (rejoinAttester) and ends the run of its step;
//   - ProgressProof's ReportG2: a task stopped at its step, removed by a version and given again by
//     the next, waits for its first join while the run its stop ended is still its claim's latest.
//
// Each runs on a line whose step attests (a reviewer's) and on one whose step attests nothing (a
// planner's), and ReportG2 on a plan that does not attest too. Before the rule the workflow refused a
// completion of a waiting step only at an attesting or an implementation step of a plan that attests
// (completionAttestations, ATTESTATION_WAITING), so it took the planner's lines and the tester's line
// on a plan that does not attest.

// lateLine is the line of the task whose run ends before its worker completes it, the role and the
// agents of its steps, the place of the step whose run ends (place; its first where zero), and the
// verdict its worker's report gives: a reviewer's step, which attests the task's needs, or a
// planner's step, which attests nothing, before the owner's acceptance (plan validation takes the
// acceptance for a task with needs and no implementation step).
type lateLine struct {
	name    string
	words   string
	agents  []claim.Agent
	role    claim.Role
	verdict string
	place   int
}

func (l lateLine) steps() []string { return strings.Fields(l.words) }

// at is the place of the step whose run ends: place, or the first where place is zero.
func (l lateLine) at() int { return max(l.place, 1) }

// reporter is the agent of the step whose run ends, whose claim sends the late completion.
func (l lateLine) reporter() claim.Agent { return l.agents[l.at()-1] }

// lateLines are the two lines each test runs on, for a task whose first step's agent is prefix-<task>.
func lateLines(task string) []lateLine {
	return []lateLine{
		{name: "an attesting reviewer's step", words: "reviewer acceptance:owner", agents: []claim.Agent{claim.Agent("rev-" + task), "owner"}, role: claim.RoleReviewer},
		{name: "a planner's step, which attests nothing", words: "planner acceptance:owner", agents: []claim.Agent{claim.Agent("plan-" + task), "owner"}, role: claim.RolePlanner},
	}
}

// lateReport is the completion of task's step at line's place that its agent's claim sends at
// head-<task>, reporting the run of entry, with the handoff record named and the inputs it fails.
func lateReport(t *testing.T, key string, line lateLine, task string, entry int64, handoff string, failed ...string) intake.HandoffComplete {
	t.Helper()
	report := completedBy(t, key, line.role, line.reporter(), task, line.verdict)
	report.HandoffRecord, report.Entry, report.FailedTasks = handoff, entry, failed
	return report
}

// lateAnswer says how the workflow answered a fact: taken, or refused with the refusal's status, code
// and words, and whether the refusal left the fact's key unspent.
func lateAnswer(result intake.Result) string {
	if result.Refusal == nil {
		return fmt.Sprintf("taken (duplicate %t)", result.Duplicate)
	}
	return fmt.Sprintf("refused %d %s (unspent %t): %s", result.Refusal.Status, result.Refusal.Code, result.Unspent, result.Refusal.Message)
}

// lateJoinWaiting fails the test unless result refuses the completion of task id of key, whose step
// waits for its join, as the report of a run from before the join: 409 HANDOFF_JOIN_WAITING in
// intake.JoinWaiting's words, the fact's key unspent.
func lateJoinWaiting(t *testing.T, result intake.Result, key, id, what string) {
	t.Helper()
	words := intake.JoinWaiting(key, id).Message
	if r := result.Refusal; r == nil || r.Status != 409 || r.Code != "HANDOFF_JOIN_WAITING" || r.Message != words || !result.Unspent {
		t.Errorf("%s = %s; want refused 409 HANDOFF_JOIN_WAITING (unspent true): %s", what, lateAnswer(result), words)
	}
}

// lateRuns is each run token runs on key as the record holds it (step_starts), oldest start first:
// the runs whose latest a late completion of that claim reports (record.Store.RunOfClaim).
func lateRuns(t *testing.T, pool *pgxpool.Pool, key string, token claim.Token) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select json_build_object('task', task, 'kind', kind, 'place', place, 'role', role,
		'entry', entry, 'run', run, 'generation', generation, 'started_at', started_at)::text
		from step_starts where issue = $1 and claim = $2 order by started_at nulls last, starts`, key, string(token))
	if err != nil {
		t.Fatalf("read the runs of %s on %s: %v", token, key, err)
	}
	runs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the runs of %s on %s: %v", token, key, err)
	}
	return runs
}

// lateJoinHeld fails the test unless task id of key, after what, still runs at place waiting for its
// join at the attempt, the joined head and the pass before (a pass counted is a move, whether or not
// the same fact's settle joined the task again after it), and the task_branch rows queued for it end
// at before's attempt, a row that acts: no join of a later attempt was queued.
func lateJoinHeld(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, id string, place record.TaskPlace, before record.PlanTask, what string) {
	t.Helper()
	after := tasksOf(t, pool, engine, key)[id]
	attempts := joinRowAttempts(t, pool, key, id)
	last := 0
	if len(attempts) > 0 {
		last = attempts[len(attempts)-1]
	}
	acts := len(attempts) > 0 && joinRowActs(after, last)
	t.Logf("%s: issue in %s; %s = state %s, place %+v, wait %q, join attempt %d, joined head %q, joined inputs %v, pass %d; its task_branch rows' attempts %v (the last acts: %t)",
		what, issueAt(t, pool, key), id, after.State, after.Place, after.StepWait, after.JoinAttempt, after.JoinedHead, after.JoinedInputs,
		after.Counts.Pass, attempts, acts)
	if after.State != record.TaskRunning || after.Place != place || after.StepWait != record.StepWaitJoin ||
		after.JoinAttempt != before.JoinAttempt || after.JoinedHead != before.JoinedHead || after.Counts.Pass != before.Counts.Pass {
		t.Errorf("%s: %s = state %s, place %+v, wait %q, join attempt %d, joined head %q, pass %d; want it running at %+v, still waiting for its join at attempt %d, joined head %q, pass %d",
			what, id, after.State, after.Place, after.StepWait, after.JoinAttempt, after.JoinedHead, after.Counts.Pass, place, before.JoinAttempt,
			before.JoinedHead, before.Counts.Pass)
	}
	if last != before.JoinAttempt || !acts {
		t.Errorf("%s: the task_branch rows of %s have attempts %v, and the last acts: %t; want them to end at the queued join of attempt %d, which acts",
			what, id, attempts, acts, before.JoinAttempt)
	}
}

// lateNotices is the number of notice rows key's outbox holds: a move of a task's step tells its
// owner the step finished (phase-finished) and, into an acceptance, asks for it (owner-step).
func lateNotices(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	return len(issueOutboxOf(t, pool, key, "notice"))
}

// lateTask is task C of lateRunning's fixture: the fixture, the apply of its facts, C's line, and the
// claim and entry of the run of C's step at the line's place.
type lateTask struct {
	f     *attestationFixture
	apply func(id string, fact intake.Fact) intake.Result
	line  lateLine
	token claim.Token
	entry int64
}

// lateRunning: on a plan that attests, A implements and passed at head-a; C, on line, needs A and
// runs its step at the line's place, its first unless line says otherwise, its pull request and its
// joined head at headOne (a head spelled as GitHub spells one, which main's Legion footer of the
// reviewer's own review needs), joined with A at head-a, the run of that step open
// (newAttestationFixture's start of a running task); D reviews A and runs; Z needs C.
func lateRunning(t *testing.T, line lateLine) lateTask {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: line.steps(), agents: line.agents, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(line.at())},
		planTask{id: "d", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-d"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"c"}, state: record.TaskWaiting})
	pullC := f.pulls["c"]
	pullC.HeadSHA = headOne
	seedPR(t, f.pool, pullC)
	f.pulls["c"] = pullC
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		stored, err := records.Plan(t.Context(), tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		inputs, _ := stored.JoinInputs("c")
		return records.SetJoinedHeads(t.Context(), tx, f.issue.Key, 1, "c", headOne, inputs)
	})
	l := lateTask{f: f, apply: applyFactsRaw(t, f.pool, f.engine), line: line, token: agentClaim(t, f.issue.Key, line.reporter())}
	run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", line.role)
	l.entry = run.Entry.Entry
	c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	t.Logf("C runs: issue in %s; C = state %s, place %+v, wait %q, join attempt %d, joined head %q, joined inputs %v; the run of C's %s: entry %d, mark %s; runs of %s: %v",
		issueAt(t, f.pool, f.issue.Key), c.State, c.Place, c.StepWait, c.JoinAttempt, c.JoinedHead, c.JoinedInputs, line.role, l.entry, run.Mark,
		l.token, lateRuns(t, f.pool, f.issue.Key, l.token))
	if c.State != record.TaskRunning || c.Place != stepPlace(line.at()) || c.StepWait != record.StepWaitNone || l.entry == 0 || run.Mark != record.RunOpen {
		t.Fatalf("setup: C = state %s, place %+v, wait %q; the run of its %s: entry %d, mark %s; want C running its step at place %d, the run open",
			c.State, c.Place, c.StepWait, line.role, l.entry, run.Mark, line.at())
	}
	return l
}

// lateRejoined: lateRunning, then a maintainer requests changes on D's pull request, which fails A
// (D's rejectedAttestation): A goes back to its implementation and D waits for its attestation, and C
// still runs, its run open. A's implementer passes A again at head-a2, pushed to A's pull request
// first. C's join no longer holds A's passed head, so the settle of that pass joins C again at its
// first attesting place, or its first place where none attests (rejoinAttester): C runs there and
// waits for its join at the next attempt, its task_branch row queued, and the run of C's step, whose
// task stands in no step while it waits, is over (the end rule). C as the rejoin left it is returned.
func lateRejoined(t *testing.T, line lateLine) (lateTask, record.PlanTask) {
	t.Helper()
	l := lateRunning(t, line)
	f, key := l.f, l.f.issue.Key
	pullD := f.pulls["d"]
	mustTake(t, "a maintainer's request for changes on D's pull request", l.apply("review-d", intake.PullRequestReview{Repo: pullD.Repo, Number: pullD.Number,
		ID: 1, SubmittedAt: stepClock.Add(time.Minute), State: "changes_requested", CommitID: pullD.HeadSHA, HeadSHA: pullD.HeadSHA,
		Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}))
	tasks := tasksOf(t, f.pool, f.engine, key)
	if tasks["a"].State != record.TaskRunning || tasks["c"].State != record.TaskRunning || tasks["c"].StepWait != record.StepWaitNone {
		t.Fatalf("setup: after the request for changes on D, A = state %s; C = state %s, wait %q; want A back at its implementation and C still running",
			tasks["a"].State, tasks["c"].State, tasks["c"].StepWait)
	}
	deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
	pullA := f.pulls["a"]
	mustTake(t, "A's push of head-a2", l.apply("a-push", intake.PullRequestSynchronized{
		Repo: pullA.Repo, Number: pullA.Number, Branch: pullA.Branch, Before: pullA.HeadSHA, HeadSHA: "head-a2"}))
	done := completedBy(t, key, claim.RoleImplementer, "impl-a", "a", "")
	done.Commit, done.HandoffRecord = "head-a2", "a-again"
	done.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RoleImplementer).Entry.Entry
	mustTake(t, "A's implementation again at head-a2", l.apply("a-again", done))
	tasks = tasksOf(t, f.pool, f.engine, key)
	c := tasks["c"]
	t.Logf("C joined again: issue in %s; A = state %s, passed head %q; C = state %s, place %+v, wait %q, join attempt %d, joined head %q, joined inputs %v, pass %d; C's task_branch rows' attempts %v; D = state %s, wait %q; runs of %s: %v",
		issueAt(t, f.pool, key), tasks["a"].State, tasks["a"].PassedHead, c.State, c.Place, c.StepWait, c.JoinAttempt, c.JoinedHead, c.JoinedInputs,
		c.Counts.Pass, joinRowAttempts(t, f.pool, key, "c"), tasks["d"].State, tasks["d"].StepWait, l.token, lateRuns(t, f.pool, key, l.token))
	if tasks["a"].PassedHead != "head-a2" || c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitJoin {
		t.Fatalf("setup: after A passed again, A's passed head %q; C = state %s, place %+v, wait %q; want C joined again at its first place, waiting for its join",
			tasks["a"].PassedHead, c.State, c.Place, c.StepWait)
	}
	if run := taskRoleRun(t, f.pool, f.engine, key, "c", line.role); run.Entry.Entry != l.entry || run.Mark == record.RunOpen {
		t.Fatalf("setup: the run of C's %s after the rejoin: entry %d, mark %s; want the run of entry %d ended", line.role, run.Entry.Entry, run.Mark, l.entry)
	}
	return l, c
}

// lateRejoinCase is what C's worker sends of the run the rejoin ended: on the reviewer's line, its own
// approval at headOne and then its completion, or its completion naming A failed (a request for
// changes in its report, with no GitHub review, which JoinWaitMove's own case decides); on the
// planner's line, its completion. open is where the control's completion of the open run leaves C,
// as before the rule: the planner's, and the reviewer's own approval, move C to its acceptance, and
// the completion naming A failed leaves C at its reviewer's step.
type lateRejoinCase struct {
	name   string
	line   lateLine
	own    bool
	failed []string
	open   record.TaskPlace
}

// report is the completion C's worker sends at headOne of the run of C's step at the line's place,
// under the handoff record c-report-<suffix>, naming failed.
func (l lateTask) report(t *testing.T, suffix string, failed ...string) intake.HandoffComplete {
	t.Helper()
	report := lateReport(t, l.f.issue.Key, l.line, "c", l.entry, "c-report-"+suffix, failed...)
	report.Commit = headOne
	return report
}

// send applies what tc's worker sends on l, under keys that end in suffix, and answers the
// completion's result.
func (tc lateRejoinCase) send(t *testing.T, l lateTask, suffix string) intake.Result {
	t.Helper()
	f, key := l.f, l.f.issue.Key
	if tc.own {
		own := l.apply("c-own-approval-"+suffix, joinWaitReviewersOwn(t, f.pool, f.engine, key, "c", f.pulls["c"], 2, "approved", headOne))
		row := reviewerRowOf(t, f.pool, key, "c")
		c := tasksOf(t, f.pool, f.engine, key)["c"]
		t.Logf("the reviewer's own approval at headOne: %s; C = state %s, place %+v, wait %q; C's reviewer's row: completed %t, decision %s",
			lateAnswer(own), c.State, c.Place, c.StepWait, row.Completed(), joinWaitDecision(row))
	}
	return l.apply("c-late-"+suffix, l.report(t, suffix, tc.failed...))
}

// A completion of the run of C's first step, sent after the settle joined C again and ended that run,
// while C waits for its join (lateRejoined). It is refused 409 HANDOFF_JOIN_WAITING, unspent, at the
// reviewer's step (which before the rule answered ATTESTATION_WAITING) and at the planner's, which
// attests nothing (taken before the rule: C left its join wait for its acceptance and the same
// report's settle joined it again, its pass counted twice). It must leave C waiting for its join at
// the same attempt, joined head and pass, with its queued join acting and no later one queued, and
// start nothing after C: Z still waits.
//
// The control: the same facts while C runs and its run is open, before any rejoin (lateRunning). C
// waits for nothing, so the completion is taken as before the rule and leaves C where tc.open says.
func TestLateCompletionOfARejoinedTasksEndedRun(t *testing.T) {
	t.Parallel()
	lines := lateLines("c")
	for _, tc := range []lateRejoinCase{
		{name: "the reviewer's own approval, then its completion", line: lines[0], own: true, open: stepPlace(2)},
		{name: "the reviewer's completion naming A failed", line: lines[0], failed: []string{"a"}, open: stepPlace(1)},
		{name: "the planner's completion", line: lines[1], open: stepPlace(2)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			t.Run("after the rejoin ended the run", func(t *testing.T) {
				t.Parallel()
				l, before := lateRejoined(t, tc.line)
				f, key := l.f, l.f.issue.Key
				zStarts, notices := len(taskStarts(t, f.pool, key, "z")), lateNotices(t, f.pool, key)
				result := tc.send(t, l, "late")
				after := tasksOf(t, f.pool, f.engine, key)
				row := taskRoleRow(t, f.pool, f.engine, key, "c", tc.line.role)
				t.Logf("the completion of the ended run of entry %d: %s; C = state %s, place %+v, wait %q, passed head %q, joined head %q; C's %s row: record %q, commit %q, completed %t; notices %d (were %d); Z = state %s, its starts %d; runs of %s: %v",
					l.entry, lateAnswer(result), after["c"].State, after["c"].Place, after["c"].StepWait, after["c"].PassedHead, after["c"].JoinedHead,
					tc.line.role, row.HandoffRecord, row.HandoffCommit, row.Completed(), lateNotices(t, f.pool, key), notices,
					after["z"].State, len(taskStarts(t, f.pool, key, "z")), l.token, lateRuns(t, f.pool, key, l.token))
				lateJoinWaiting(t, result, key, "c", "the completion of the ended run")
				lateJoinHeld(t, f.pool, f.engine, key, "c", stepPlace(1), before, "after the completion of the ended run")
				if z := after["z"]; z.State != record.TaskWaiting || len(taskStarts(t, f.pool, key, "z")) != zStarts {
					t.Errorf("Z, which needs C, after the completion = state %s, its starts %d (were %d); want it waiting: C's new inputs were never joined",
						z.State, len(taskStarts(t, f.pool, key, "z")), zStarts)
				}
			})
			t.Run("control: the same facts while the run is open, before the rejoin", func(t *testing.T) {
				t.Parallel()
				l := lateRunning(t, tc.line)
				f, key := l.f, l.f.issue.Key
				result := tc.send(t, l, "open")
				after := tasksOf(t, f.pool, f.engine, key)
				t.Logf("the completion of the open run of entry %d: %s; C = state %s, place %+v, wait %q, passed head %q; Z = state %s, its starts %d; runs of %s: %v",
					l.entry, lateAnswer(result), after["c"].State, after["c"].Place, after["c"].StepWait, after["c"].PassedHead,
					after["z"].State, len(taskStarts(t, f.pool, key, "z")), l.token, lateRuns(t, f.pool, key, l.token))
				if c := after["c"]; result.Refusal != nil || c.State != record.TaskRunning || c.Place != tc.open || c.StepWait != record.StepWaitNone {
					t.Errorf("the completion of the open run = %s, C = state %s, place %+v, wait %q; want it taken, as before the rule, and C running at %+v, waiting for nothing",
						lateAnswer(result), c.State, c.Place, c.StepWait, tc.open)
				}
			})
		})
	}
}

// The control of a report the workflow does not judge current. C runs its tester's step, its second,
// when the rejoin (lateRejoined) sends it back to its first attesting place, its reviewer's step, to
// wait for its join, which ends the run of the tester's step. The tester's completion of that run is
// of a phase C left (testing, while C stands in reviewing), so the rule, which refuses only a report
// judged current, does not answer it: the workflow judges it as before the rule (pastCompletion),
// which refuses it 409 HANDOFF_NOT_CURRENT_PHASE with its key spent (intake.NotCurrentPhase), and C
// stays waiting for its join. The completion route, which reads no current, refuses it
// HANDOFF_JOIN_WAITING before the fact (api's readAttestation); this test applies the fact to the
// workflow alone.
func TestLateCompletionOfAStepItsTaskLeftAtTheRejoin(t *testing.T) {
	t.Parallel()
	line := lateLine{name: "a tester's step after an attesting reviewer's", words: "reviewer tester acceptance:owner",
		agents: []claim.Agent{"rev-c", "test-c", "owner"}, role: claim.RoleTester, verdict: "pass", place: 2}
	l, before := lateRejoined(t, line)
	f, key := l.f, l.f.issue.Key
	notices := lateNotices(t, f.pool, key)
	result := l.apply("c-late-left", l.report(t, "left"))
	after := tasksOf(t, f.pool, f.engine, key)["c"]
	t.Logf("the tester's completion of the ended run of entry %d: %s; C = state %s, place %+v, wait %q, joined head %q; notices %d (were %d); runs of %s: %v",
		l.entry, lateAnswer(result), after.State, after.Place, after.StepWait, after.JoinedHead, lateNotices(t, f.pool, key), notices,
		l.token, lateRuns(t, f.pool, key, l.token))
	if r, words := result.Refusal, intake.NotCurrentPhase(claim.RoleTester, phase.Reviewing, key).Message; r == nil || r.Status != 409 ||
		r.Code != "HANDOFF_NOT_CURRENT_PHASE" || r.Message != words || result.Unspent {
		t.Errorf("the completion of the step C left = %s; want refused 409 HANDOFF_NOT_CURRENT_PHASE (unspent false), as before the rule: %s", lateAnswer(result), words)
	}
	lateJoinHeld(t, f.pool, f.engine, key, "c", stepPlace(1), before, "after the completion of the step C left")
}

// The owner's stop, the case completingTask's doc names (api/handoff_position.go): C runs its first
// step (lateRunning), and its owner stops it, which ends the run of that step. C's worker then
// completes the run the stop ended. The control for the rule above: the stop writes no wait, so the
// completion is answered as before the rule, refused 409 TASK_STOPPED with its key spent
// (intake.LateReportOfStoppedTask), and C stays stopped.
func TestLateCompletionOfAStoppedTasksEndedRun(t *testing.T) {
	t.Parallel()
	for _, line := range lateLines("c") {
		t.Run(line.name, func(t *testing.T) {
			t.Parallel()
			l := lateRunning(t, line)
			f, key := l.f, l.f.issue.Key
			mustTake(t, "the owner's stop of C", l.apply("stop-c", intake.TaskStopped{Issue: key, Task: "c",
				By: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), Generation: f.issue.Generation}))
			stopped := tasksOf(t, f.pool, f.engine, key)["c"]
			t.Logf("C stopped: issue in %s; C = state %s, place %+v, wait %q, stopped for %q; runs of %s: %v",
				issueAt(t, f.pool, key), stopped.State, stopped.Place, stopped.StepWait, stopped.StoppedReason, l.token, lateRuns(t, f.pool, key, l.token))
			if stopped.State != record.TaskStopped {
				t.Fatalf("setup: C after its owner's stop = state %s; want it stopped", stopped.State)
			}
			if run := taskRoleRun(t, f.pool, f.engine, key, "c", line.role); run.Entry.Entry != l.entry || run.Mark == record.RunOpen {
				t.Fatalf("setup: the run of C's %s after the stop: entry %d, mark %s; want the run of entry %d ended", line.role, run.Entry.Entry, run.Mark, l.entry)
			}
			result := l.apply("c-late-stopped", l.report(t, "stopped"))
			after := tasksOf(t, f.pool, f.engine, key)
			row := taskRoleRow(t, f.pool, f.engine, key, "c", line.role)
			t.Logf("the completion of the run the stop ended, entry %d: %s; C = state %s, place %+v, wait %q; C's %s row: record %q, commit %q, completed %t; Z = state %s",
				l.entry, lateAnswer(result), after["c"].State, after["c"].Place, after["c"].StepWait, line.role, row.HandoffRecord, row.HandoffCommit,
				row.Completed(), after["z"].State)
			if r := result.Refusal; r == nil || r.Status != 409 || r.Code != "TASK_STOPPED" || result.Unspent {
				t.Errorf("the completion of the run the stop ended = %s; want refused 409 TASK_STOPPED (unspent false), as before the rule: the stop writes no wait",
					lateAnswer(result))
			}
			if c := after["c"]; c.State != record.TaskStopped || c.Place != stopped.Place {
				t.Errorf("C after the completion = state %s, place %+v; want it stopped at %+v", c.State, c.Place, stopped.Place)
			}
		})
	}
}

// ProgressProof's ReportG2: a task stopped, removed and given again. On a plan that attests, A
// implements and passed at head-a, B implements and runs, and X needs A and runs its first step at
// place 1 (line; X implements nothing but on the fourth line), the run of that step open. Its owner
// stops X, which ends that run and keeps its row. Version 2 removes X; version 3 gives X again, a new
// task of the same name with no joined head and no join written, and its start puts X at place 1
// waiting for its first join. The run the stop ended is still the latest run of X's claim at the
// generation, of X's place and role, and version 3 names X's step for the agent of that run
// (record.NameAgents, pass 3), so its worker's late completion of it reaches the workflow. It is
// refused 409 HANDOFF_JOIN_WAITING, unspent, on every line: at the reviewer's step, which before the
// rule answered ATTESTATION_WAITING, and on the four lines the workflow took before the rule. It must
// leave X waiting for its first join, joined head "", at the same pass, with its queued join acting
// and no later one queued.
//
// The third line puts a tester's step on key k after X's planner, and E, which implements and runs,
// tests on key k too, so that agent is busy: before the rule a move of X into its tester's step
// waited for the agent, where no settle joins X again, and the move stood. The fourth gives X its own
// implementation after its planner: the settle joins again only a task that implements nothing, so a
// move of X into its implementation stood. The fifth is on a plan that does not attest, where A is
// done on the issue's branch and X tests first: before the rule neither the route nor the workflow
// refused a completion of a waiting step on such a plan, and the settle joins no task again there.
func TestLateCompletionOfAReaddedTasksStoppedRun(t *testing.T) {
	t.Parallel()
	type readdCase struct {
		line      lateLine
		unattests bool
	}
	lines := lateLines("x")
	busy := lateLine{name: "a planner's step, then a tester's step whose agent another task's step holds", words: "planner tester:k acceptance:owner",
		agents: []claim.Agent{"plan-x", "tester-k", "owner"}, role: claim.RolePlanner}
	for _, tc := range []readdCase{
		{line: lines[0]},
		{line: lines[1]},
		{line: busy},
		{line: lateLine{name: "a planner's step, then X's own implementation", words: "planner implementer",
			agents: []claim.Agent{"plan-x", "impl-x"}, role: claim.RolePlanner}},
		{line: lateLine{name: "a tester's step that passes, on a plan that does not attest", words: "tester acceptance:owner",
			agents: []claim.Agent{"test-x", "owner"}, role: claim.RoleTester, verdict: "pass"}, unattests: true},
	} {
		line := tc.line
		t.Run(line.name, func(t *testing.T) {
			t.Parallel()
			a := planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)}
			if tc.unattests {
				a.state = record.TaskDone
			}
			tasks := []planTask{a,
				{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskRunning, place: stepPlace(1)},
				{id: "x", steps: line.steps(), agents: line.agents, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
			}
			blocks := []plan.Task{block("a", ""), block("b", "")}
			if line.words == busy.words {
				tasks = append(tasks, planTask{id: "e", steps: []string{"implementer:e", "tester:k"}, agents: []claim.Agent{"impl-e", "tester-k"},
					state: record.TaskRunning, place: stepPlace(2)})
				steps, err := plan.ParseSteps("implementer:e tester:k")
				if err != nil {
					t.Fatal(err)
				}
				blocks = append(blocks, plan.Task{ID: "e", Text: "Do e.", Steps: steps})
			}
			var pool *pgxpool.Pool
			var engine *Engine
			var key string
			if tc.unattests {
				pool, engine = migratedPool(t), returnEngine()
				root := stepRoot(t, pool, phase.Implementing)
				key = root.Key
				seedSlot(t, pool, record.Slot{Issue: key, Index: 0})
				seedTasks(t, pool, key, root.Generation, tasks...)
				seedTaskBranch(t, pool, key, "a", "legion/"+key)
				for _, id := range []string{"b", "x"} {
					onTask(t, pool, engine, key, id, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
						return engine.start(ctx, tx, s, s.walk.endingRole(s.workPhase()), record.WaitedStart{}, taskPull{})
					})
				}
			} else {
				f := newAttestationFixture(t, tasks...)
				pool, engine, key = f.pool, f.engine, f.issue.Key
			}
			generation := issueOf(t, pool, engine, key).Generation
			apply := applyFactsRaw(t, pool, engine)
			token := agentClaim(t, key, line.agents[0])
			run := taskRoleRun(t, pool, engine, key, "x", line.role)
			if run.Entry.Entry == 0 || run.Mark != record.RunOpen {
				t.Fatalf("setup: the run of X's %s = entry %d, mark %s; want an open run", line.role, run.Entry.Entry, run.Mark)
			}
			mustTake(t, "the owner's stop of X", apply("stop-x", intake.TaskStopped{Issue: key, Task: "x",
				By: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), Generation: generation}))
			if x := tasksOf(t, pool, engine, key)["x"]; x.State != record.TaskStopped {
				t.Fatalf("setup: X after its owner's stop = state %s; want it stopped", x.State)
			}
			steps, err := plan.ParseSteps(line.words)
			if err != nil {
				t.Fatal(err)
			}
			x := plan.Task{ID: "x", Text: "Do x.", Needs: []string{"a"}, Steps: steps}
			mustTake(t, "version 2, which removes X", apply("version-2", laterVersion(t, key, generation, 2, blocks...)))
			if _, kept := tasksOf(t, pool, engine, key)["x"]; kept {
				t.Fatalf("setup: version 2 kept X; want it removed")
			}
			mustTake(t, "version 3, which gives X again", apply("version-3", laterVersion(t, key, generation, 3, append(blocks, x)...)))
			before := tasksOf(t, pool, engine, key)["x"]
			t.Logf("X given again: issue in %s; X = state %s, place %+v, wait %q, join attempt %d, joined head %q, pass %d; X's task_branch rows' attempts %v; runs of %s: %v",
				issueAt(t, pool, key), before.State, before.Place, before.StepWait, before.JoinAttempt, before.JoinedHead, before.Counts.Pass,
				joinRowAttempts(t, pool, key, "x"), token, lateRuns(t, pool, key, token))
			if before.State != record.TaskRunning || before.Place != stepPlace(1) || before.StepWait != record.StepWaitJoin || before.JoinedHead != "" {
				t.Fatalf("setup: X after version 3 = state %s, place %+v, wait %q, joined head %q; want it at place 1 waiting for its first join, joined head \"\"",
					before.State, before.Place, before.StepWait, before.JoinedHead)
			}
			notices := lateNotices(t, pool, key)
			result := apply("x-late", lateReport(t, key, line, "x", run.Entry.Entry, "x-report-late"))
			after := tasksOf(t, pool, engine, key)["x"]
			row := taskRoleRow(t, pool, engine, key, "x", line.role)
			t.Logf("the completion of the run the stop ended, entry %d: %s; X = state %s, place %+v, wait %q, passed head %q, joined head %q; X's %s row: record %q, commit %q, completed %t; notices %d (were %d); X's starts %d; runs of %s: %v",
				run.Entry.Entry, lateAnswer(result), after.State, after.Place, after.StepWait, after.PassedHead, after.JoinedHead, line.role,
				row.HandoffRecord, row.HandoffCommit, row.Completed(), lateNotices(t, pool, key), notices, len(taskStarts(t, pool, key, "x")),
				token, lateRuns(t, pool, key, token))
			lateJoinWaiting(t, result, key, "x", "the completion of the run the stop ended")
			lateJoinHeld(t, pool, engine, key, "x", stepPlace(1), before, "after the completion of the run the stop ended")
		})
	}
}
