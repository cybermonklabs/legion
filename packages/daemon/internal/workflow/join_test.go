package workflow

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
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
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// joinRoot is the root on explicitly stored planner implementer tester+reviewer
// acceptance:owner steps, its pull request #42 open at headOne and its reviewer's claim recording
// the session ses-reviewer, moved through its planner into implementing, on engine, where the
// next fact is the implementer's report.
func joinRoot(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	return joinRootInOrder(t, false)
}

// joinRootInOrder is joinRoot with either stored order of the tester and reviewer.
func joinRootInOrder(t *testing.T, reviewerFirst bool) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	return joinRootWith(t, func(pool *pgxpool.Pool, key string, generation uint64) {
		seedDefaultReviewJoin(t, pool, key, generation, reviewerFirst)
	})
}

// joinRootWith is joinRoot with the plan seed writes for the root's key and generation, and
// whatever else seed writes before the gate opens.
func joinRootWith(t *testing.T, seed func(pool *pgxpool.Pool, key string, generation uint64)) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	seedIssue(t, pool, root)
	seedTreeLifecycle(t, pool, root.Key)
	seedPR(t, pool, joinPullRequest(root.Key, headOne))
	seed(pool, root.Key, root.Generation)
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{})
	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Implementing {
		t.Fatalf("%s stands in %s after its planner, want implementing", root.Key, got.Phase)
	}
	return pool, engine, root
}

// joinPullRequest is the open pull request #42 of key a join root records, at head.
func joinPullRequest(key, head string) record.PullRequest {
	return record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(key), HeadSHA: head, Failing: []string{}}
}

// Store the join directly so these tests can exercise the workflow independently of plan intake.
func seedJoinedDefaultPlan(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	seedDefaultReviewJoin(t, pool, key, generation, false)
}

// seedDefaultReviewJoin stores either join order without using the public plan loader.
func seedDefaultReviewJoin(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, reviewerFirst bool) {
	t.Helper()
	version := record.PlanVersion{Issue: key, Generation: generation, Source: record.PlanSourceDefault, GivenAt: stepClock}
	task := record.PlanTask{Issue: key, Generation: generation, Task: plan.DefaultTask, BlockText: "The project's default steps.",
		StepsByDefault: true, State: record.TaskWaiting}
	steps := reviewJoinSteps(key, generation, plan.DefaultTask, reviewerFirst)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutPlan(t.Context(), tx, version, []record.PlanTask{task}, steps)
	})
}

// reviewJoinSteps is task's stored steps `planner implementer tester+reviewer acceptance:owner`,
// the tester and the reviewer in either order, with optional steps before acceptance.
// Store the steps directly to exercise the workflow independently of plan intake.
func reviewJoinSteps(key string, generation uint64, task string, reviewerFirst bool, extra ...record.PlanStep) []record.PlanStep {
	steps := []record.PlanStep{
		{Role: "planner", Type: plan.TypePlanning, Agent: "planner"},
		{Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
		{Role: "tester", Type: plan.TypeTesting, Agent: "tester"},
		{Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer"},
	}
	if reviewerFirst {
		steps[2], steps[3] = steps[3], steps[2]
	}
	steps[3].Together = true
	steps = append(append(steps, extra...), record.PlanStep{Role: "acceptance", Type: plan.TypeReview, AgentKey: "owner"})
	for i := range steps {
		steps[i].Issue, steps[i].Generation, steps[i].Task, steps[i].Position = key, generation, task, i+1
	}
	return steps
}

// implementerPasses is the implementer's completion of key's implementing at head, with its
// handoff record (implementerCompletion).
func implementerPasses(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, head, record string) {
	t.Helper()
	applyRefusingNothing(t, pool, engine, implementerCompletion(t, key, head, record))
}

// implementerCompletion is the fact of the implementer's completion of key's implementing at
// head, with its handoff record.
func implementerCompletion(t *testing.T, key, head, record string) intake.HandoffComplete {
	t.Helper()
	return intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleImplementer,
		Claim: claim.Token(treeRoleToken(t, key, claim.RoleImplementer)), Commit: head, Summary: "ready", HandoffRecord: record, HandoffVersion: 1}
}

// testerReports is the tester's completion of key's testing at head with verdict, its handoff
// record handoff and returnTo, the step a fail names (0 for none).
func testerReports(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, verdict, head, handoff string, returnTo int) {
	t.Helper()
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleTester,
		Claim: claim.Token(treeRoleToken(t, key, claim.RoleTester)), Commit: head, Verdict: verdict, Summary: "tested " + verdict,
		HandoffRecord: handoff, HandoffVersion: 1, ReturnTo: returnTo})
}

// reviewerDecides is the reviewer's own review of pull request #42 at head in state
// ("approved" or "changes_requested"), saying said, as the review App submits it for the reviewer:
// the daemon's record of its submission names the reviewer's claim (reviewerSubmitted).
func reviewerDecides(t *testing.T, pool *pgxpool.Pool, engine *Engine, state, head, said string) {
	t.Helper()
	applyRefusingNothing(t, pool, engine, intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: state, CommitID: head,
		HeadSHA: head, Author: testReviewApp, Body: said, Submitted: reviewerSubmitted(head)})
}

// runningRoles is the role of each running step of key at p, in the order the record reads them.
func runningRoles(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, p phase.Phase) []claim.Role {
	t.Helper()
	var roles []claim.Role
	for _, step := range issueOf(t, pool, engine, key).RunningAt(p) {
		roles = append(roles, step.Role)
	}
	return roles
}

// joinStepStarts is the latest run of each step of key's join, at places 3 and 4 of task default:
// its count of starts, mark and start commit, keyed by place. A place with no run is absent.
func joinStepStarts(t *testing.T, pool *pgxpool.Pool, key string) map[int]string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select distinct on (place) place, starts || ' ' || run || ' ' || coalesce(start_commit, '')
		from step_starts where issue = $1 and task = 'default' and kind = 'step' and place in (3, 4) order by place, starts desc`, key)
	if err != nil {
		t.Fatalf("read the starts of %s's join: %v", key, err)
	}
	defer rows.Close()
	starts := map[int]string{}
	for rows.Next() {
		var place int
		var start string
		if err := rows.Scan(&place, &start); err != nil {
			t.Fatalf("read a start of %s's join: %v", key, err)
		}
		starts[place] = start
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the starts of %s's join: %v", key, err)
	}
	return starts
}

// seedJoinedReviewerHistory records the prior reviewer run and the history its review left on the
// reviewer's row (record.RecordReview: the claim's head and entry), so the commit it read is the
// claim's that starts the joined review. A built-in reviewer's legacy head alone is attributed to
// no one (reviewHistoryRow): no review body carries a footer that proves whose it was.
func seedJoinedReviewerHistory(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, task string, place int) {
	t.Helper()
	const entry = 1
	seedRunAt(t, pool, key, generation, record.StepPlace{Task: task, Kind: record.PlaceStep, Place: place},
		reviewClaim, record.RunEntry{Entry: entry, Task: "Review the earlier head."}, stepClock, true)
	row := record.PhaseRow{Issue: key, Role: claim.RoleReviewer, StepTask: task, StepPlace: place,
		Claim: reviewClaim, Entry: entry, Decision: &record.ReviewDecision{
			State: "changes_requested", Head: headEarlier, Body: "Review the earlier head.",
		}}
	issue := record.Issue{Key: key, Generation: generation, Project: "LEGION"}
	legacy := row
	legacy.ReviewedHead = headEarlier
	if unproven, err := reviewHistoryRow(t.Context(), nil, nil, issue, task, legacy, nil); err != nil || unproven.ReviewedHead != "" || len(unproven.Reviews) != 0 {
		t.Fatalf("the unproven legacy head was attributed: row=%+v err=%v", unproven, err)
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		t.Fatal(err)
	}
	if err := record.RecordReview(project, &row, headEarlier); err != nil || row.Reviews[reviewClaim].Head != headEarlier || row.Reviews[reviewClaim].Entry != entry {
		t.Fatalf("the prior reviewer's review did not record its head and entry: row=%+v err=%v", row, err)
	}
	row.ReviewedHead = headEarlier
	seedPhase(t, pool, row)
}

// When the implementer's step passes at a head on the stored joined steps, the tester and the
// reviewer both start on that head, in the move of the implementer's pass, and the completion
// names both as the steps it started: each start names the join's phase, testing, and each task
// names the head as the implementer's handoff commit, and the reviewer's task names the commit its
// last run read. While the tester runs, the reviewer runs beside it, and neither waits for the
// other: the reviewer's start needs no tester pass, and the tester's pass alone moves nothing,
// leaving the reviewer the one running step.
func TestTesterAndReviewerStartOnTheSameHead(t *testing.T) {
	t.Parallel()
	pool, engine, root := joinRoot(t)
	seedJoinedReviewerHistory(t, pool, root.Key, root.Generation, plan.DefaultTask, 4)

	got := applyFacts(t, pool, engine)("implement-1", implementerCompletion(t, root.Key, headOne, "implement-1"))
	if got.Refusal != nil {
		t.Fatalf("the implementer's completion was refused: %+v", got.Refusal)
	}
	if !slices.Equal(got.Started, []claim.Role{claim.RoleTester, claim.RoleReviewer}) {
		t.Fatalf("the implementer's completion started %v, want the tester and the reviewer, both steps of the join", got.Started)
	}

	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing || got.Hold != nil {
		t.Fatalf("%s after the implementer's pass stands in %s (hold %+v), want testing, the phase of the join's first step", root.Key, got.Phase, got.Hold)
	}
	if got := runningRoles(t, pool, engine, root.Key, phase.Testing); !slices.Equal(got, []claim.Role{claim.RoleTester, claim.RoleReviewer}) {
		t.Fatalf("the record reads the running steps of %s at testing = %v, want the tester and the reviewer together, as the stored join says", root.Key, got)
	}
	if got, want := joinStepStarts(t, pool, root.Key), (map[int]string{3: "1 open " + headOne, 4: "2 open " + headOne}); !maps.Equal(got, want) {
		t.Fatalf("the starts of the join's steps = %v, want the tester's first and reviewer's second open runs, each at %s", got, headOne)
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		starts := roleStartsOf(t, pool, root.Key, role)
		if len(starts) != 1 {
			t.Fatalf("the %s's starts = %+v, want one, made by the implementer's pass", role, starts)
		}
		if start := starts[0]; start.Phase != phase.Testing || !strings.Contains(start.Task, "Handoff commit: "+headOne+".") {
			t.Fatalf("the %s's start = phase %s, task %q; want a start of testing whose task names head %s", role, start.Phase, start.Task, headOne)
		}
	}
	reviewer := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)[0]
	if !strings.Contains(reviewer.Task, " "+reviewround.CommitLabel+": "+headEarlier+".") || !strings.Contains(reviewer.Task, "Step 4 of 5: reviewer.") {
		t.Fatalf("the reviewer's task = %q, want it to name the commit its last run read, %s, as step 4", reviewer.Task, headEarlier)
	}
	if tester := roleRowOf(t, pool, engine, root.Key, claim.RoleTester); tester.Completed() {
		t.Fatalf("the tester's row = %+v, want no report: the reviewer started before any tester pass", tester)
	}

	testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)

	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
		t.Fatalf("%s after the tester's pass alone stands in %s, want testing: the join waits for the review", root.Key, got.Phase)
	}
	if got := runningRoles(t, pool, engine, root.Key, phase.Testing); !slices.Equal(got, []claim.Role{claim.RoleReviewer}) {
		t.Fatalf("the running steps of %s after the tester's pass = %v, want the reviewer alone", root.Key, got)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 1 {
		t.Fatalf("the reviewer's starts after the tester's pass = %d, want the one start of the implementer's pass", len(starts))
	}
}

func TestJoinedReviewerReusesItsLastReviewedCommit(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"re-entry after return", "rerun after head moves"} {
		t.Run(path, func(t *testing.T) {
			pool, engine, root := joinRoot(t)
			implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
			first := entryOf(t, pool, root.Key, claim.RoleReviewer)
			if !strings.HasSuffix(first.Entry.Task, reviewround.RoundSentence("")) {
				t.Fatalf("first review has no earlier review to name: %q", first.Entry.Task)
			}
			pr := joinPullRequest(root.Key, headOne)
			applyRefusingNothing(t, pool, engine, intake.PullRequestReview{
				Repo: pr.Repo, Number: pr.Number, State: "approved", CommitID: headOne, HeadSHA: headOne,
				Author: testReviewApp, Body: "Looks right.", Submitted: submittedAt(reviewClaim, headOne, first.Entry.Entry),
			})

			switch path {
			case "re-entry after return":
				testerReports(t, pool, engine, root.Key, "fail", headOne, "test-1", 0)
				seedPR(t, pool, joinPullRequest(root.Key, headTwo))
				implementerPasses(t, pool, engine, root.Key, headTwo, "implement-2")
			case "rerun after head moves":
				seedPR(t, pool, joinPullRequest(root.Key, headTwo))
				testerReports(t, pool, engine, root.Key, "pass", headTwo, "test-1", 0)
			}

			starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)
			if len(starts) == 0 || starts[len(starts)-1].Entry != first.Entry.Entry+1 {
				t.Fatalf("reviewer starts = %+v, want a new entry after %d", starts, first.Entry.Entry)
			}
			task := starts[len(starts)-1].Task
			if !strings.HasSuffix(task, reviewround.RoundSentence(headOne)) || strings.Count(task, reviewround.CommitLabel) != 1 {
				t.Fatalf("new review task = %q, want one previous review sentence at the end, naming %s", task, headOne)
			}
		})
	}
}

func TestTheOperatorsRetryResendsOnlyTheJoinedReviewerEntry(t *testing.T) {
	t.Parallel()
	for _, display := range []phase.Phase{phase.Testing, phase.Implementing} {
		t.Run(string(display), func(t *testing.T) {
			assertJoinedReviewerRetry(t, display)
		})
	}
}

func assertJoinedReviewerRetry(t *testing.T, display phase.Phase) {
	t.Helper()
	pool, engine, root := joinRoot(t)
	apply := applyFacts(t, pool, engine)
	if got := apply("implement-1", implementerCompletion(t, root.Key, headOne, "implement-1")); got.Refusal != nil {
		t.Fatalf("the implementer's completion was refused: %+v", got.Refusal)
	}
	if display == phase.Implementing {
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "other", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"},
				state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "integrate", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"},
				state: record.TaskWaiting, needs: []string{plan.DefaultTask, "other"}})
	}
	projected := issueOf(t, pool, engine, root.Key)
	if projected.Phase != display || !projected.RunsAt(phase.Testing, claim.RoleReviewer) ||
		projected.RunsAt(display, claim.RoleReviewer) != (display == phase.Testing) {
		t.Fatalf("issue display phase is %s with running steps %+v; want %s with the joined reviewer running at testing", projected.Phase, projected.Running, display)
	}
	tester := roleStartsOf(t, pool, root.Key, claim.RoleTester)
	reviewer := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)
	if len(tester) != 1 || len(reviewer) != 1 || tester[0].Entry <= 0 || reviewer[0].Entry <= 0 || reviewer[0].Obligation == nil {
		t.Fatalf("expected both joined starts and the reviewer's obligation; tester %+v, reviewer %+v", tester, reviewer)
	}
	before := joinStepStarts(t, pool, root.Key)
	if len(before) != 2 {
		t.Fatalf("the first start of each member was not recorded: %v", before)
	}
	token, err := reviewer[0].ClaimOf("legion", root.Key)
	if err != nil || token != reviewClaim {
		t.Fatalf("the reviewer's queued claim is %q (%v), want %q", token, err, reviewClaim)
	}
	got := apply("retry-reviewer", intake.RestartPhase{Issue: root.Key, Role: claim.RoleReviewer, Claim: token, FreshSession: true})
	if got.Refusal != nil {
		t.Fatalf("the joined reviewer retry was refused: %+v", got.Refusal)
	}
	after := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)
	if len(after) != 1 || !after[0].ResendEntry || !after[0].FreshSession || after[0].Entry != reviewer[0].Entry ||
		after[0].PlanTask != plan.DefaultTask || after[0].Generation != root.Generation || after[0].Phase != phase.Testing ||
		after[0].ObligationGeneration != root.Generation || after[0].OwedEffect != reviewer[0].OwedEffect ||
		!reflect.DeepEqual(after[0].Obligation, reviewer[0].Obligation) {
		t.Fatalf("reviewer starts after retry = %+v; want one fresh resend of the same reviewer entry and obligation", after)
	}
	retriedClaim, err := after[0].ClaimOf("legion", root.Key)
	if err != nil || retriedClaim != token {
		t.Fatalf("the retry names claim %q (%v), want the exact saved reviewer claim %q", retriedClaim, err, token)
	}
	if after[0].Obligation.Subject != fmt.Sprintf("%s/%s/4/reviewer/%d", root.Key, plan.DefaultTask, reviewer[0].Entry) {
		t.Fatalf("the retry carries obligation %+v, want the reviewer's step 4", after[0].Obligation)
	}
	if !reflect.DeepEqual(roleStartsOf(t, pool, root.Key, claim.RoleTester), tester) || !maps.Equal(joinStepStarts(t, pool, root.Key), before) ||
		issueOf(t, pool, engine, root.Key).Phase != display {
		t.Fatal("the joined reviewer retry changed the tester's start, a saved run, or the task's lead phase")
	}
	assertTask(t, tasksOf(t, pool, engine, root.Key), plan.DefaultTask, record.TaskRunning, stepPlace(3))
}

func TestOperatorRetryUsesLiveRunAfterSharedReviewerReports(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, liveTask string
		entry          int64
		separateClaim  bool
	}{
		{"different_claim_control", "a-current", 11, true},
		{"live_task_sorts_first", "a-current", 11, false},
		{"live_task_sorts_last", "z-current", 11, false},
		{"live_entry_is_higher", "z-current", 41, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, engine, root := joinRoot(t)
			oldPlace := stepPlace(4).StepPlace(plan.DefaultTask)
			seedRunAt(t, pool, root.Key, root.Generation, oldPlace, reviewClaim,
				record.RunEntry{Entry: 20, Task: "Review the earlier head."}, stepClock, false)
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: reviewClaim, Entry: 20,
				StepTask: plan.DefaultTask, StepPlace: 4})
			implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
			reviewerDecides(t, pool, engine, "approved", headOne, "review of the default task is complete")

			agent, token := claim.Agent("reviewer"), claim.Token(reviewClaim)
			if tc.separateClaim {
				agent = "reviewer-2"
				token = agentClaim(t, root.Key, agent)
			}
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: tc.liveTask, steps: []string{"reviewer"}, agents: []claim.Agent{agent},
					state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "zz-integrate", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"},
					state: record.TaskWaiting, needs: []string{plan.DefaultTask, tc.liveTask}})
			livePlace := stepPlace(1).StepPlace(tc.liveTask)
			live := seedRunAt(t, pool, root.Key, root.Generation, livePlace, token,
				record.RunEntry{Entry: tc.entry, Task: "Review the current task."}, stepClock.Add(time.Minute), true)
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: token, Entry: tc.entry,
				StepTask: tc.liveTask, StepPlace: 1})

			tasks := tasksOf(t, pool, engine, root.Key)
			if a := tasks[plan.DefaultTask]; a.Place != stepPlace(3) || !slices.Equal(a.JoinReported, []int{4}) {
				t.Fatalf("the default task has place %+v and reports %v: want the tester lead and only the review taken", a.Place, a.JoinReported)
			}
			var reported record.Run
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				var found bool
				var err error
				reported, found, err = records.LatestRun(t.Context(), tx, root.Key, oldPlace)
				if err != nil {
					return err
				}
				if !found || reported.Claim != reviewClaim || reported.Entry.Entry <= 20 ||
					(reported.Entry.Entry > tc.entry) != (tc.entry == 11) {
					t.Fatalf("the saved reported reviewer was %+v; want a distinct entry with the configured ordering against %d", reported, tc.entry)
				}
				current, found, err := records.RunOfClaim(t.Context(), tx, root.Key, root.Generation, token)
				if err != nil {
					return err
				}
				if !found || current.Ref != live.Ref || current.Entry.Entry != tc.entry || current.Mark != record.RunOpen {
					t.Fatalf("the recorded current run of %s was %+v; want the open run %+v of task %s", token, current, live.Ref, tc.liveTask)
				}
				return nil
			})

			tester := roleStartsOf(t, pool, root.Key, claim.RoleTester)
			reviewer := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)
			if len(tester) != 1 || tester[0].Obligation == nil {
				t.Fatalf("the default task must still owe its tester start, got %+v", tester)
			}
			joinRuns := joinStepStarts(t, pool, root.Key)
			result := applyFactsRaw(t, pool, engine)("retry-current-reviewer", intake.RestartPhase{Issue: root.Key,
				Role: claim.RoleReviewer, Claim: token, FreshSession: true})
			if result.Refusal != nil {
				t.Fatalf("retry of the live reviewer on %s/%d entry %d refused: %+v; %s/%d entry %d already reported",
					tc.liveTask, live.Ref.Position(), tc.entry, result.Refusal, plan.DefaultTask, reported.Ref.Position(), reported.Entry.Entry)
			}
			starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)
			if len(starts) != len(reviewer)+1 || !slices.EqualFunc(starts[:len(reviewer)], reviewer,
				func(a, b record.SuperviseRequest) bool { return reflect.DeepEqual(a, b) }) {
				t.Fatalf("the retry changed the prior review starts or did not append exactly one: before %+v, after %+v", reviewer, starts)
			}
			start := starts[len(reviewer)]
			wantSubject := fmt.Sprintf("%s/%s/1/reviewer/%d", root.Key, tc.liveTask, tc.entry)
			retried, err := start.ClaimOf("legion", root.Key)
			if err != nil || retried != token || start.PlanTask != tc.liveTask || start.Entry != tc.entry ||
				!start.ResendEntry || !start.FreshSession || start.Obligation == nil || start.Obligation.Subject != wantSubject ||
				start.ObligationGeneration != root.Generation {
				t.Fatalf("retry start = %+v, claim %q (%v); want only %s on the live claim's existing run %s", start, retried, err, wantSubject, token)
			}
			if !reflect.DeepEqual(roleStartsOf(t, pool, root.Key, claim.RoleTester), tester) ||
				!maps.Equal(joinStepStarts(t, pool, root.Key), joinRuns) {
				t.Fatal("the retry changed the default task's tester start or saved joined run")
			}
			after := tasksOf(t, pool, engine, root.Key)
			if !maps.EqualFunc(after, tasks, func(a, b record.PlanTask) bool { return reflect.DeepEqual(a, b) }) {
				t.Fatalf("the retry moved a task or changed a report: before %+v, after %+v", tasks, after)
			}
		})
	}
}

// A failure of one step of the join and the report of the other at one head return the work once,
// after both reported, to the step before the join of the type implementation, whichever of them
// reports first: the first report moves nothing, and the implementer's task holds both reports,
// the tester's Handoff line and verdict and the review's verdict and reason. The return counts one
// review round where the review requested changes, and none where only the tester failed. A
// tester's returnTo names the earliest step, and the one return goes there. The architect is told
// the end of each step of the join at that return, the tester's with its verdict.
func TestOneReturnCarriesBothReports(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		tester        string
		review        string
		testerFirst   bool
		reviewerFirst bool
		returnTo      int
		back          phase.Phase
	}{
		{name: "a tester's fail and a request for changes", tester: "fail", review: "changes_requested", testerFirst: true, back: phase.Implementing},
		{name: "a request for changes and then a tester's fail", tester: "fail", review: "changes_requested", back: phase.Implementing},
		{name: "a tester's fail and an approval", tester: "fail", review: "approved", testerFirst: true, back: phase.Implementing},
		{name: "a tester's pass and a request for changes", tester: "pass", review: "changes_requested", testerFirst: true, back: phase.Implementing},
		{name: "a request for changes and then a tester's pass", tester: "pass", review: "changes_requested", back: phase.Implementing},
		{name: "a request for changes and then a tester's fail naming the planner", tester: "fail", review: "changes_requested", returnTo: 1,
			back: phase.Planning},
		{name: "later tester names the planner before the reviewer reports", tester: "fail", review: "changes_requested", testerFirst: true,
			reviewerFirst: true, returnTo: 1, back: phase.Planning},
		{name: "later tester names the planner after the reviewer reports", tester: "fail", review: "approved",
			reviewerFirst: true, returnTo: 1, back: phase.Planning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, engine, root := joinRootInOrder(t, tc.reviewerFirst)
			at := phase.Testing
			if tc.reviewerFirst {
				at = phase.Reviewing
			}
			implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
			const said = "Name the rollback path."
			first, second := func() { testerReports(t, pool, engine, root.Key, tc.tester, headOne, "test-1", tc.returnTo) },
				func() { reviewerDecides(t, pool, engine, tc.review, headOne, said) }
			if !tc.testerFirst {
				first, second = second, first
			}

			first()

			if got := issueOf(t, pool, engine, root.Key); got.Phase != at {
				t.Fatalf("%s after the first report stands in %s, want %s: no return before each step of the join reported", root.Key, got.Phase, at)
			}
			backRole := claim.RoleImplementer
			if tc.back == phase.Planning {
				backRole = claim.RolePlanner
			}
			if starts := roleStartsOf(t, pool, root.Key, backRole); len(starts) != 0 {
				t.Fatalf("the %s's starts after the first report = %+v, want none", backRole, starts)
			}

			second()

			if got := issueOf(t, pool, engine, root.Key); got.Phase != tc.back {
				t.Fatalf("%s after both reports stands in %s, want %s", root.Key, got.Phase, tc.back)
			}
			starts := roleStartsOf(t, pool, root.Key, backRole)
			if len(starts) != 1 {
				t.Fatalf("the %s's pending starts after both reports = %+v, want one (the outbox keeps one pending start of an issue: one return is the moves back below)", backRole, starts)
			}
			task := starts[0].Task
			for _, want := range []string{
				"Handoff: test version 1 (dispatch handoff-read --issue " + root.Key + " --phase test --version 1)",
				testerVerdictLabel + ": " + tc.tester + ".",
				reviewerVerdictLabel + ": " + tc.review + " at head " + headOne + ".",
			} {
				if !strings.Contains(task, want) {
					t.Fatalf("the returned task = %q, want it to hold %q", task, want)
				}
			}
			if wantReason := reasonLabel + ": " + said; strings.Contains(task, wantReason) != (tc.review == "changes_requested") {
				t.Fatalf("the returned task = %q, want the review's reason %q there exactly where the review requested changes", task, wantReason)
			}
			counts := taskOf(t, pool, engine, root.Key).Counts
			if back := phase.Pair(at, tc.back); len(counts.BackwardMoves) != 1 || counts.BackwardMoves[back] != 1 {
				t.Fatalf("the moves back after both reports = %v, want one, %s, once: the join returns once", counts.BackwardMoves, back)
			}
			if counts.Pass != 1 {
				t.Fatalf("the counts after the return = %+v, want one pass", counts)
			}
			want := []string{"tester testing " + tc.tester, "reviewer reviewing "}
			if tc.reviewerFirst {
				slices.Reverse(want)
			}
			if got := joinEndsTold(t, pool, root.Key); !slices.Equal(got, want) {
				t.Fatalf("the architect was told the ends %q of the join's steps, want %q", got, want)
			}
		})
	}
}

// The owner's acceptance starts only when the tester passed and the reviewer approved one head,
// the pull request's, and the acceptance's task names that head with both reports. A tester's
// pass of another head than the approved one moves nothing: the tester starts again on the
// approved head, and the join moves on once its pass of that head comes. Either order of the two
// reports is read alike: an approval of one head and a later pass of another moves nothing either.
// A pass whose handoff record names no head is of the head its run started at, the implementer's
// handoff commit: it joins an approval of that head, and once the pull request's head has moved
// it is a pass of the head the pull request left, so the tester starts again on the head the
// reviewer approved (TestAJoinedReportWithNoCommitIsOfTheHeadItsRunStartedAt follows that run).
func TestAcceptanceStartsOnTheJointPass(t *testing.T) {
	t.Parallel()
	t.Run("a pass and an approval of one head", func(t *testing.T) {
		pool, engine, root := joinRoot(t)
		implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
		reviewerDecides(t, pool, engine, "approved", headOne, "ship it")
		if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
			t.Fatalf("%s after the approval alone stands in %s, want testing", root.Key, got.Phase)
		}
		if notices := noticesOf(t, pool, root.Key, record.OwnerStepNotice); len(notices) != 0 {
			t.Fatalf("the owner-step notices after the approval alone = %+v, want none: the acceptance has not started", notices)
		}
		if got := runningRoles(t, pool, engine, root.Key, phase.Testing); !slices.Equal(got, []claim.Role{claim.RoleTester}) {
			t.Fatalf("the running steps of %s after the approval alone = %v, want the tester alone", root.Key, got)
		}
		testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)
		assertAcceptingOn(t, pool, engine, root.Key, headOne)
	})

	t.Run("a pass of one head and an approval of another", func(t *testing.T) {
		pool, engine, root := joinRoot(t)
		implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
		testerReports(t, pool, engine, root.Key, "pass", headTwo, "test-1", 0)
		reviewerDecides(t, pool, engine, "approved", headOne, "ship it")

		if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
			t.Fatalf("%s after a pass of %s and an approval of %s stands in %s, want testing: no joint pass of two heads", root.Key, headTwo, headOne, got.Phase)
		}
		if notices := noticesOf(t, pool, root.Key, record.OwnerStepNotice); len(notices) != 0 {
			t.Fatalf("the owner-step notices = %+v, want none: the acceptance has not started", notices)
		}
		starts := roleStartsOf(t, pool, root.Key, claim.RoleTester)
		if len(starts) == 0 || !strings.Contains(starts[len(starts)-1].Task, "runs again on "+headOne) {
			t.Fatalf("the tester's starts = %+v, want the last to start it again on %s", starts, headOne)
		}
		if got := runningRoles(t, pool, engine, root.Key, phase.Testing); !slices.Equal(got, []claim.Role{claim.RoleTester}) {
			t.Fatalf("the running steps of %s = %v, want the tester alone, on the approved head", root.Key, got)
		}

		testerReports(t, pool, engine, root.Key, "pass", headOne, "test-2", 0)
		assertAcceptingOn(t, pool, engine, root.Key, headOne)
	})

	t.Run("a pass that names no head, and an approval of the head its task named", func(t *testing.T) {
		pool, engine, root := joinRoot(t)
		implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
		testerReports(t, pool, engine, root.Key, "pass", "", "test-1", 0)
		reviewerDecides(t, pool, engine, "approved", headOne, "ship it")
		assertAcceptingOn(t, pool, engine, root.Key, headOne)
	})

	t.Run("a pass that names no head, once the pull request's head has moved", func(t *testing.T) {
		pool, engine, root := joinRoot(t)
		implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
			Branch: claim.IssueBranch(root.Key), HeadSHA: headTwo, Failing: []string{}})
		testerReports(t, pool, engine, root.Key, "pass", "", "test-1", 0)
		reviewerDecides(t, pool, engine, "approved", headTwo, "ship it")

		if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
			t.Fatalf("%s after a pass of the head its task named, %s, and an approval of %s stands in %s, want testing", root.Key, headOne, headTwo, got.Phase)
		}
		starts := roleStartsOf(t, pool, root.Key, claim.RoleTester)
		if len(starts) == 0 || !strings.Contains(starts[len(starts)-1].Task, "runs again on "+headTwo) {
			t.Fatalf("the tester's starts = %+v, want the last to start it again on %s", starts, headTwo)
		}

		testerReports(t, pool, engine, root.Key, "pass", headTwo, "test-2", 0)
		assertAcceptingOn(t, pool, engine, root.Key, headTwo)
	})

	t.Run("an approval of one head, and then a pass of another", func(t *testing.T) {
		pool, engine, root := joinRoot(t)
		implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
		reviewerDecides(t, pool, engine, "approved", headOne, "ship it")
		if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
			t.Fatalf("%s after the approval alone stands in %s, want testing", root.Key, got.Phase)
		}
		testerReports(t, pool, engine, root.Key, "pass", headTwo, "test-1", 0)

		if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
			t.Fatalf("%s after an approval of %s and then a pass of %s stands in %s, want testing: no joint pass of two heads", root.Key, headOne, headTwo, got.Phase)
		}
		if notices := noticesOf(t, pool, root.Key, record.OwnerStepNotice); len(notices) != 0 {
			t.Fatalf("the owner-step notices = %+v, want none: the acceptance has not started", notices)
		}
		starts := roleStartsOf(t, pool, root.Key, claim.RoleTester)
		if len(starts) == 0 || !strings.Contains(starts[len(starts)-1].Task, "runs again on "+headOne) {
			t.Fatalf("the tester's starts = %+v, want the last to start it again on %s", starts, headOne)
		}
		if got := runningRoles(t, pool, engine, root.Key, phase.Testing); !slices.Equal(got, []claim.Role{claim.RoleTester}) {
			t.Fatalf("the running steps of %s = %v, want the tester alone, on the approved head", root.Key, got)
		}

		testerReports(t, pool, engine, root.Key, "pass", headOne, "test-2", 0)
		assertAcceptingOn(t, pool, engine, root.Key, headOne)
	})

	t.Run("an approval of the moved head, and then a pass of the head the pull request left", func(t *testing.T) {
		pool, engine, root := joinRoot(t)
		implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
		seedPR(t, pool, joinPullRequest(root.Key, headTwo))
		reviewerDecides(t, pool, engine, "approved", headTwo, "ship it")
		if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
			t.Fatalf("%s after the approval alone stands in %s, want testing", root.Key, got.Phase)
		}
		testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)

		if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
			t.Fatalf("%s after an approval of %s and then a pass of %s stands in %s, want testing: no joint pass of two heads", root.Key, headTwo, headOne, got.Phase)
		}
		if notices := noticesOf(t, pool, root.Key, record.OwnerStepNotice); len(notices) != 0 {
			t.Fatalf("the owner-step notices = %+v, want none: the acceptance has not started", notices)
		}
		starts := roleStartsOf(t, pool, root.Key, claim.RoleTester)
		if len(starts) == 0 || !strings.Contains(starts[len(starts)-1].Task, "runs again on "+headTwo) {
			t.Fatalf("the tester's starts = %+v, want the last to start it again on %s", starts, headTwo)
		}
		if got := runningRoles(t, pool, engine, root.Key, phase.Testing); !slices.Equal(got, []claim.Role{claim.RoleTester}) {
			t.Fatalf("the running steps of %s = %v, want the tester alone, on the pull request's head", root.Key, got)
		}

		testerReports(t, pool, engine, root.Key, "pass", headTwo, "test-2", 0)
		assertAcceptingOn(t, pool, engine, root.Key, headTwo)
	})
}

func TestAJoinWaitsForReportsOnTheCurrentHeadBeforeReturning(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		tester        string
		review        string
		staleReviewer bool
		rerun         string
		want          phase.Phase
		target        int
	}{
		{"stale tester fail and current approval", "fail", "approved", false, "pass", phase.Accepting, 0},
		{"stale tester fail replaced by a new fail", "fail", "approved", false, "fail", phase.Implementing, 0},
		{"stale tester pass and current changes", "pass", "changes_requested", false, "pass", phase.Implementing, 0},
		{"stale reviewer changes and current pass", "pass", "changes_requested", true, "approved", phase.Accepting, 0},
		{"stale reviewer approval and current fail", "fail", "approved", true, "approved", phase.Planning, 1},
	} {
		for _, testerFirst := range []bool{true, false} {
			if tc.staleReviewer && testerFirst {
				continue // The stale review must decide before the push invalidates it.
			}
			t.Run(fmt.Sprintf("%s/tester-first=%t", tc.name, testerFirst), func(t *testing.T) {
				pool, engine, root := joinRoot(t)
				implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
				testHead, reviewHead := headOne, headTwo
				if tc.staleReviewer {
					testHead, reviewHead = headTwo, headOne
					reviewerDecides(t, pool, engine, tc.review, reviewHead, "old review")
				}
				seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
					Branch: claim.IssueBranch(root.Key), HeadSHA: headTwo, Failing: []string{}})
				tester := func() {
					returnTo := 0
					if tc.tester == "fail" {
						returnTo = 1
					}
					testerReports(t, pool, engine, root.Key, tc.tester, testHead, "test-1", returnTo)
				}
				reviewer := func() { reviewerDecides(t, pool, engine, tc.review, reviewHead, "current review") }
				switch {
				case tc.staleReviewer:
					tester()
				case testerFirst:
					tester()
					reviewer()
				default:
					reviewer()
					tester()
				}
				if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
					t.Fatalf("mixed-head reports moved %s to %s, want testing until the stale step reports again", root.Key, got.Phase)
				}
				staleRole := claim.RoleTester
				if tc.staleReviewer {
					staleRole = claim.RoleReviewer
				}
				if roles := runningRoles(t, pool, engine, root.Key, phase.Testing); !slices.Equal(roles, []claim.Role{staleRole}) {
					t.Fatalf("running roles = %v, want only the stale %s", roles, staleRole)
				}
				task := taskOf(t, pool, engine, root.Key)
				if task.JoinReturnTo != tc.target || task.Counts.Pass != 0 {
					t.Fatalf("task after mixed-head reports = %+v, want target %d and no return or round", task, tc.target)
				}
				starts := roleStartsOf(t, pool, root.Key, staleRole)
				if len(starts) == 0 || !strings.Contains(starts[len(starts)-1].Task, "runs again on "+headTwo) {
					t.Fatalf("the stale step's starts = %+v, want a rerun on %s", starts, headTwo)
				}
				if tc.staleReviewer {
					reviewerDecides(t, pool, engine, tc.rerun, headTwo, "new review")
				} else {
					testerReports(t, pool, engine, root.Key, tc.rerun, headTwo, "test-2", 0)
				}
				if got := issueOf(t, pool, engine, root.Key); got.Phase != tc.want {
					t.Fatalf("after the common-head reports, phase = %s, want %s", got.Phase, tc.want)
				}
				if tc.want == phase.Accepting {
					assertAcceptingOn(t, pool, engine, root.Key, headTwo)
				} else if got := taskOf(t, pool, engine, root.Key).Counts; got.Pass != 1 {
					t.Fatalf("return count = %d, want one common-head return", got.Pass)
				}
			})
		}
	}
}

// assertAcceptingOn fails unless key stands in accepting and its owner was told one acceptance
// whose task names head as the head the review approved, with the tester's verdict.
func assertAcceptingOn(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, head string) {
	t.Helper()
	if got := issueOf(t, pool, engine, key); got.Phase != phase.Accepting {
		t.Fatalf("%s after the joint pass stands in %s, want accepting", key, got.Phase)
	}
	notices := noticesOf(t, pool, key, record.OwnerStepNotice)
	if len(notices) != 1 {
		t.Fatalf("the owner-step notices = %+v, want one: the acceptance's start", notices)
	}
	for _, want := range []string{testerVerdictLabel + ": pass.", reviewerVerdictLabel + ": approved at head " + head + "."} {
		if !strings.Contains(notices[0].Reason, want) {
			t.Fatalf("the acceptance's task = %q, want it to hold %q", notices[0].Reason, want)
		}
	}
	if got, want := joinEndsTold(t, pool, key), []string{"tester testing pass", "reviewer reviewing "}; !slices.Equal(got, want) {
		t.Fatalf("the architect was told the ends %q of the join's steps, want %q", got, want)
	}
}

// joinEndsTold is each phase-finished notice of key that names the tester or the reviewer, in the
// order the daemon wrote them, as its role, its phase and its verdict.
func joinEndsTold(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	var told []string
	for _, notice := range noticesOf(t, pool, key, "phase-finished") {
		if notice.Role == claim.RoleTester || notice.Role == claim.RoleReviewer {
			told = append(told, fmt.Sprintf("%s %s %s", notice.Role, notice.Phase, notice.Verdict))
		}
	}
	return told
}

// A parent whose implementer's pass finds a Dispatch child of it open holds the start of the join
// in awaiting_children, and starts neither of its steps. Once no child is open, the return starts
// the join: the issue stands in testing, and the tester and the reviewer both start there, each on
// a task of its own that names its own step, the implementer's handoff and why it starts. The
// reviewer is never told the tester's task as it was written. The join then moves as any other:
// the tester's pass and the reviewer's approval of the head move the issue to accepting.
//
// The fault it catches is a return that hands each step of the join the one task it wrote for the
// first of them, under which the reviewer is told it runs the tester's step.
func TestAReturnFromChildrenStartsEachStepOfAJoin(t *testing.T) {
	t.Parallel()
	pool, engine, root := joinRoot(t)
	mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
	implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
	waiting := issueOf(t, pool, engine, root.Key)
	if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil || waiting.ChildrenWait.Start != phase.Testing {
		t.Fatalf("%s after the implementer's pass stands in %s holding %+v, want awaiting_children holding the start of testing", root.Key, waiting.Phase, waiting.ChildrenWait)
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		if starts := roleStartsOf(t, pool, root.Key, role); len(starts) != 0 {
			t.Fatalf("the %s's starts while the parent waits on its child = %+v, want none", role, starts)
		}
	}

	returnsFromChildren(t, pool, engine, root.Key)

	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
		t.Fatalf("%s after the return stands in %s, want testing", root.Key, got.Phase)
	}
	if got := runningRoles(t, pool, engine, root.Key, phase.Testing); !slices.Equal(got, []claim.Role{claim.RoleTester, claim.RoleReviewer}) {
		t.Fatalf("the record reads the running steps of %s after the return = %v, want the tester and the reviewer together, as the stored join says", root.Key, got)
	}
	if got, want := joinStepStarts(t, pool, root.Key), (map[int]string{3: "1 open " + headOne, 4: "1 open " + headOne}); !maps.Equal(got, want) {
		t.Fatalf("the starts of the join's steps after the return = %v, want one open start of the tester's step 3 and of the reviewer's step 4, each at %s: the return starts both", got, headOne)
	}
	why := root.Key + " goes back from awaiting_children now that no Dispatch child of it is open, and starts testing, the start it held"
	for role, step := range map[claim.Role]string{claim.RoleTester: "Step 3 of 5: tester.", claim.RoleReviewer: "Step 4 of 5: reviewer."} {
		starts := roleStartsOf(t, pool, root.Key, role)
		if len(starts) != 1 || starts[0].Phase != phase.Testing {
			t.Fatalf("the %s's starts after the return = %+v, want one start of testing", role, starts)
		}
		for _, want := range []string{step, "Handoff: implement version 1", "Handoff commit: " + headOne + ".", why} {
			if !strings.Contains(starts[0].Task, want) {
				t.Fatalf("the %s's task after the return = %q, want it to hold %q", role, starts[0].Task, want)
			}
		}
	}
	if task := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)[0].Task; strings.Contains(task, "Step 3 of 5: tester.") || !strings.Contains(task, "Phase: reviewing.") {
		t.Fatalf("the reviewer's task after the return = %q, want a task of its own step, in reviewing, never the tester's", task)
	}

	testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)
	reviewerDecides(t, pool, engine, "approved", headOne, "ship it")
	assertAcceptingOn(t, pool, engine, root.Key, headOne)
}

// The return of a join that finds a Dispatch child of its parent open is held in
// awaiting_children with the task the implementer would have started on, which holds the report
// of each step of the join, and once no child is open the implementer starts on that task.
//
// The fault it catches is a held start built from the one report the move was raised on, under
// which the implementer is told the review and never the tester's fail.
func TestAJoinsReturnHeldForChildrenKeepsEachReport(t *testing.T) {
	t.Parallel()
	pool, engine, root := joinRoot(t)
	implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
	mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
	testerReports(t, pool, engine, root.Key, "fail", headOne, "test-1", 0)
	reviewerDecides(t, pool, engine, "changes_requested", headOne, "Name the rollback path.")

	waiting := issueOf(t, pool, engine, root.Key)
	if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil || waiting.ChildrenWait.Start != phase.Implementing {
		t.Fatalf("%s after both reports stands in %s holding %+v, want awaiting_children holding the start of implementing", root.Key, waiting.Phase, waiting.ChildrenWait)
	}
	reports := []string{
		"Handoff: test version 1 (dispatch handoff-read --issue " + root.Key + " --phase test --version 1)",
		testerVerdictLabel + ": fail.",
		reviewerVerdictLabel + ": changes_requested at head " + headOne + ".",
		reasonLabel + ": Name the rollback path.",
	}
	for _, want := range reports {
		if !strings.Contains(waiting.ChildrenWait.Task, want) {
			t.Fatalf("the held task = %q, want it to hold %q", waiting.ChildrenWait.Task, want)
		}
	}

	returnsFromChildren(t, pool, engine, root.Key)

	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Implementing {
		t.Fatalf("%s after the return stands in %s, want implementing", root.Key, got.Phase)
	}
	starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
	if len(starts) == 0 {
		t.Fatalf("the implementer has no start after the return")
	}
	for _, want := range reports {
		if task := starts[len(starts)-1].Task; !strings.Contains(task, want) {
			t.Fatalf("the implementer's task after the return = %q, want it to hold %q", task, want)
		}
	}
}

// A join keeps the return target that a failed tester's report on the pull request's head names
// while a stale step of the join runs again, and discards the target of a stale tester's report.
// The plan `builder implementer tester+reviewer acceptance:owner` has a step of a deployment role
// of the type implementation before the built-in implementer, so a kept target lost to 0 returns
// the work to the builder, before the implementer the tester named, and a stale target kept
// returns it to the implementer, which the tester's report on the current head no longer names.
// Each case takes the two reports in both orders.
//
// To model a stale approval the group has already taken, record it before asking the core
// to settle. A new review of a stale head would be refused.
func TestAJoinKeepsOnlyTheCurrentHeadTestersExplicitReturnTarget(t *testing.T) {
	t.Parallel()
	for _, staleTester := range []bool{false, true} {
		for _, testerFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("stale-tester=%t/tester-first=%t", staleTester, testerFirst), func(t *testing.T) {
				pool := migratedPool(t)
				engine := returnEngine()
				deployment := deploymentRoles()
				deployment.Roles["builder"] = plan.RoleDef{Name: "builder", Type: plan.TypeImplementation}
				engine.cfg.Deployment = deployment
				root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
					Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
				seedIssue(t, pool, root)
				seedTreeLifecycle(t, pool, root.Key)
				pr := record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
					Branch: claim.IssueBranch(root.Key), HeadSHA: headOne, Failing: []string{}}
				seedPR(t, pool, pr)
				version := record.PlanVersion{Issue: root.Key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
					GivenBy: claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect)), GivenAt: stepClock}
				task := record.PlanTask{Issue: root.Key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
				builtin := plan.BuiltinRoles()
				steps := []record.PlanStep{
					{Role: "builder", Type: plan.TypeImplementation},
					{Role: "implementer", Type: builtin["implementer"].Type},
					{Role: "tester", Type: builtin["tester"].Type},
					{Role: "reviewer", Type: builtin["reviewer"].Type, Together: true},
					{Role: "acceptance", AgentKey: "owner", Type: builtin["acceptance"].Type},
				}
				for i := range steps {
					steps[i].Issue, steps[i].Generation, steps[i].Task, steps[i].Position = root.Key, 1, "a", i+1
				}
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().PutPlan(t.Context(), tx, version, []record.PlanTask{task}, steps)
				})
				seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
				move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
				move(t, pool, engine, root.Key, TriggerStepPassed, record.TaskPlace{}, record.PhaseRow{})
				assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(2))
				implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")

				testHead := headTwo
				if staleTester {
					testHead = headOne
				}
				tester := func() { testerReports(t, pool, engine, root.Key, "fail", testHead, "test-1", 2) }
				pushed := func() {
					pr.HeadSHA = headTwo
					seedPR(t, pool, pr)
				}
				staleReviewTaken := func() {
					onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
						rows, err := engine.store.Phases(ctx, tx, root.Key)
						if err != nil {
							return err
						}
						place := s.walk.joinedPlace(claim.RoleReviewer)
						row, _ := record.StepRowOf(rows, claim.RoleReviewer, s.walk.Task, place)
						row.Issue, row.Role, row.StepTask, row.StepPlace = root.Key, claim.RoleReviewer, s.walk.Task, place
						row.Decision = &record.ReviewDecision{State: "approved", Head: headOne}
						if err := engine.store.PutPhase(ctx, tx, row); err != nil {
							return err
						}
						current, err := engine.scopePullRequestRow(ctx, tx, s)
						if err != nil {
							return err
						}
						if current == nil || current.Number != pr.Number || current.HeadSHA != headTwo {
							return fmt.Errorf("task %s's current pull request = %+v, want #%d at %s", s.walk.Task, current, pr.Number, headTwo)
						}
						return engine.reportJoinedBy(ctx, tx, s, place, current, "stale approval")
					})
				}
				switch {
				case staleTester && testerFirst:
					pushed()
					tester()
					reviewerDecides(t, pool, engine, "approved", headTwo, "current approval")
				case staleTester:
					pushed()
					reviewerDecides(t, pool, engine, "approved", headTwo, "current approval")
					tester()
				case testerFirst:
					pushed()
					tester()
					staleReviewTaken()
				default:
					reviewerDecides(t, pool, engine, "approved", headOne, "old approval")
					pushed()
					tester()
				}

				wantTarget, staleRole := 2, claim.RoleReviewer
				if staleTester {
					wantTarget, staleRole = 0, claim.RoleTester
				}
				if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
					t.Fatalf("mixed-head reports moved %s to %s, want testing until the stale step reports again", root.Key, got.Phase)
				}
				if got := taskOf(t, pool, engine, root.Key); got.JoinReturnTo != wantTarget || got.Counts.Pass != 0 {
					t.Fatalf("task after the stale report = target %d, counts %+v; want target %d and no return: only a stale tester's target is discarded",
						got.JoinReturnTo, got.Counts, wantTarget)
				}
				if got := runningRoles(t, pool, engine, root.Key, phase.Testing); !slices.Equal(got, []claim.Role{staleRole}) {
					t.Fatalf("running roles = %v, want only the stale %s", got, staleRole)
				}
				if starts := roleStartsOf(t, pool, root.Key, staleRole); len(starts) == 0 || !strings.Contains(starts[len(starts)-1].Task, "runs again on "+headTwo) {
					t.Fatalf("the stale %s's starts = %+v, want a rerun on %s", staleRole, starts, headTwo)
				}

				if staleTester {
					testerReports(t, pool, engine, root.Key, "fail", headTwo, "test-2", 0)
					assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(1))
				} else {
					reviewerDecides(t, pool, engine, "approved", headTwo, "new approval")
					assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(2))
				}
				if got := taskOf(t, pool, engine, root.Key).Counts; got.Pass != 1 {
					t.Fatalf("counts = %+v, want one return", got)
				}
			})
		}
	}
}

// The child's completion must start the merger with the same joined evidence
// that an immediate transition supplies, in either stored join order. While the child
// works, the final join leaves the task's native terminal wait owning the merge start.
func TestProbeAHeldFinalJoinKeepsBothReports(t *testing.T) {
	t.Parallel()
	for _, reviewerFirst := range []bool{false, true} {
		order := "tester-first"
		if reviewerFirst {
			order = "reviewer-first"
		}
		for _, child := range []bool{false, true} {
			name := order + "/unheld"
			if child {
				name = order + "/held"
			}
			t.Run(name, func(t *testing.T) {
				pool, engine, root := joinRootInOrder(t, reviewerFirst)
				if _, err := pool.Exec(t.Context(), `delete from plan_steps where issue = $1 and position = 5`, root.Key); err != nil {
					t.Fatal(err)
				}
				if child {
					stepChild(t, pool, heldParentChild, phase.Implementing, nil)
				}
				implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
				testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)
				reviewerDecides(t, pool, engine, "approved", headOne, "read the head")
				if child {
					assertTerminalChildrenWait(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge}, heldParentChild)
					if reconcileTerminalChildrenWait(t, pool, engine, root.Key) {
						t.Fatal("reconciliation started the merge while the child was open")
					}
					if starts := startsIn(t, pool, root.Key, claim.RoleMerger, phase.Merging); len(starts) != 0 {
						t.Fatalf("merger starts while the child works = %+v, want none", starts)
					}
					childLeavesDone(t, pool, engine)
					if !reconcileTerminalChildrenWait(t, pool, engine, root.Key) {
						t.Fatal("the child's leave did not release the saved merge")
					}
				}
				starts := startsIn(t, pool, root.Key, claim.RoleMerger, phase.Merging)
				if len(starts) != 1 {
					t.Fatalf("merger starts = %d, want one", len(starts))
				}
				for _, want := range []string{
					"Handoff: test version 1",
					testerVerdictLabel + ": pass.",
					reviewerVerdictLabel + ": approved at head " + headOne + ".",
				} {
					if !strings.Contains(starts[0].Task, want) {
						t.Errorf("merger after %s lacks joined evidence %q; task: %s", name, want, starts[0].Task)
					}
				}
			})
		}
	}
}

// roundSentencesOf counts the commit sentences of the daemon's review round a task holds
// (reviewround.CommitLabel), each with the space before it.
func roundSentencesOf(task string) (commits int) {
	return strings.Count(task, " "+reviewround.CommitLabel+": ")
}

// On stored `planner implementer tester+reviewer critic acceptance:owner` steps, critic a role of
// the type review the plan defines and the deployment does not, each start of a review step names
// its round once, by both facts a start carries (namingTheReviewRound): the start says its task
// names its round (record.SuperviseRequest.RoundNamed), and its task holds each of the round's
// sentences once. The reviewer of the join starts with the implementer's pass, at the join's phase
// and as its own step's agent, its task ending with the round's sentence; the critic starts
// once the join passed, at the step's phase and as its step's agent, with no sentence in its first
// round, and, after its fail returned the work to the implementer and the join passed again, with
// the one sentence that names the commit its fail read. The critic's fail moves the task
// back, which ends what the task kept of the join's reports (record's endsJoin), so the
// implementer's second pass starts both steps of the join again (stepsToStart), each at an entry of
// its round. A start is read by the entry it serves: the outbox keeps one pending start of the
// issue but for the two steps of a join, so a start written while another is pending takes its row
// (record.Store.EnqueueStart), and the reviewer's second start is written in place of its first.
func TestAJoinBeforeAPlanReviewRoleNamesEachRoundOnce(t *testing.T) {
	t.Parallel()
	pool, engine, root := joinRootWith(t, func(pool *pgxpool.Pool, key string, generation uint64) {
		steps := reviewJoinSteps(key, generation, "a", false, record.PlanStep{Role: "critic", Type: plan.TypeReview, Agent: "critic"})
		seedPlanSteps(t, pool, key, generation, steps, record.PlanRole{Issue: key, Generation: generation,
			Role: "critic", PlanVersion: 2, Type: plan.TypeReview, Prompt: "# Critic"})
		seedJoinedReviewerHistory(t, pool, key, generation, "a", 4)
	})
	if _, defined := engine.cfg.Deployment.Roles["critic"]; defined {
		t.Fatal("the engine's deployment defines critic, want it a role of the plan alone")
	}
	pr := joinPullRequest(root.Key, headOne)

	reviewerAgent, criticAgent := plan.Agent{Task: "a", Place: 4}.ID(), plan.Agent{Task: "a", Place: 5}.ID()
	// startAt is role's latest start, which must serve entry, the entry of the round.
	startAt := func(round string, role claim.Role, at phase.Phase, agent plan.AgentID, entry int64) record.SuperviseRequest {
		t.Helper()
		starts := roleStartsOf(t, pool, root.Key, role)
		if len(starts) == 0 || starts[len(starts)-1].Entry != entry {
			t.Fatalf("%s: the %s's starts = %+v, want the latest at entry %d", round, role, starts, entry)
		}
		start := starts[len(starts)-1]
		if start.Phase != at || start.Agent != agent || !start.RoundNamed {
			t.Fatalf("%s: the %s's start names phase %s and agent %q, round named %t; want %s, %q and the fact that its task names its round",
				round, role, start.Phase, start.Agent, start.RoundNamed, at, agent)
		}
		return start
	}
	reviewerNamesItsRound := func(round string, entry int64, head string) {
		t.Helper()
		start := startAt(round, claim.RoleReviewer, phase.Testing, reviewerAgent, entry)
		if commits := roundSentencesOf(start.Task); commits != 1 {
			t.Fatalf("%s: the reviewer's task holds %d commit sentences, want one: %q", round, commits, start.Task)
		}
		if !strings.HasSuffix(start.Task, reviewround.RoundSentence(head)) {
			t.Fatalf("%s: the reviewer's task does not end with the round's sentence naming %s: %q", round, head, start.Task)
		}
	}

	implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
	reviewerNamesItsRound("round 1", 2, headEarlier)
	testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)
	applyRefusingNothing(t, pool, engine, intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number,
		State: "approved", CommitID: headOne, HeadSHA: headOne, Author: testReviewApp, Body: "Looks right.",
		Submitted: submittedAt(reviewClaim, headOne, 2)})
	first := startAt("round 1", "critic", phase.Step, criticAgent, 1)
	if commits := roundSentencesOf(first.Task); commits != 0 {
		t.Fatalf("round 1: the critic's first task holds %d commit sentences, want none: %q", commits, first.Task)
	}

	reportsAtEntry(t, pool, engine, "critic-fail-1", root.Key, root.Generation, "critic", "fail", headOne, entryOf(t, pool, root.Key, "critic").Entry.Entry)
	pr.HeadSHA = headTwo
	seedPR(t, pool, pr)
	implementerPasses(t, pool, engine, root.Key, headTwo, "implement-2")
	reviewerNamesItsRound("round 2", 3, headOne)
	testerReports(t, pool, engine, root.Key, "pass", headTwo, "test-2", 0)
	reviewerDecides(t, pool, engine, "approved", headTwo, "Still right.")
	second := startAt("round 2", "critic", phase.Step, criticAgent, 2)
	if commits := roundSentencesOf(second.Task); commits != 1 || strings.Count(second.Task, reviewedPartOf(headOne)) != 1 {
		t.Fatalf("round 2: the critic's task holds %d commit sentences, want the one naming %s: %q", commits, headOne, second.Task)
	}
}

func TestAPlanReviewRoleRunsInAJoin(t *testing.T) {
	t.Parallel()
	const critic claim.Role = "critic"
	pool, engine, root := joinRootWith(t, func(pool *pgxpool.Pool, key string, generation uint64) {
		steps := reviewJoinSteps(key, generation, "a", false)
		steps[3].Role, steps[3].Agent = string(critic), claim.Agent(critic)
		seedPlanSteps(t, pool, key, generation, steps, record.PlanRole{Issue: key, Generation: generation,
			Role: string(critic), PlanVersion: 2, Type: plan.TypeReview, Prompt: "# Critic"})
	})

	implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
	for _, role := range []claim.Role{claim.RoleTester, critic} {
		run := entryOf(t, pool, root.Key, role)
		if run.Entry.Entry == 0 || run.StartCommit != headOne {
			t.Fatalf("%s run = %+v, want a start on %s", role, run, headOne)
		}
	}
	testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)
	if got := runningRoles(t, pool, engine, root.Key, phase.Testing); !slices.Equal(got, []claim.Role{critic}) {
		t.Fatalf("running roles after the tester's pass = %v, want only %s", got, critic)
	}
	reportsAtEntry(t, pool, engine, "critic-pass", root.Key, root.Generation, critic, "pass", headOne,
		entryOf(t, pool, root.Key, critic).Entry.Entry)
	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Accepting {
		t.Fatalf("phase after both joined steps passed %s = %s, want accepting", headOne, got.Phase)
	}
}
