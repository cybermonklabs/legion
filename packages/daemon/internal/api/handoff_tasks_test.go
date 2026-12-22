package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func storedTaskID(t *testing.T, tx pgx.Tx, records record.Store, issue string, generation uint64, task string) record.TaskID {
	t.Helper()
	id, err := recordtest.TaskOf(t.Context(), tx, records, issue, generation, task)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// seedTwoTasks gives key, at generation 1, an owner's plan of two tasks, each with the steps
// implementer and tester, each step its own agent's: task a's steps are of the agents implementer-2
// and tester, and it stands at its tester's step 2 at pass 3; task b's are of implementer and
// tester-2, and it stands at its implementer's step 1 at pass 1. The issue stands in implementing,
// where b works (the first phase of its running tasks in today's order). Each task's step started,
// so each runs open under the claim of its step's role, as the start writes it (workflow's
// startStep, stepClaim).
func seedTwoTasks(t *testing.T, h *harness, key string) {
	t.Helper()
	ctx, records := context.Background(), record.NewStore()
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range []struct {
		id                string
		implementer, test claim.Agent
	}{{"a", "implementer-2", "tester"}, {"b", "implementer", "tester-2"}} {
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task.id, PlanVersion: 1, BlockText: "Task " + task.id + ".", State: record.TaskWaiting})
		steps = append(steps,
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 1, Role: "implementer", Type: "implementation", Agent: task.implementer},
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 2, Role: "tester", Type: "testing", Agent: task.test})
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		open, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := records.DeletePlan(ctx, tx, key, 1); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		for _, at := range []struct {
			task        string
			place, pass int
		}{{"a", 2, 3}, {"b", 1, 1}} {
			task, _ := stored.TaskOf(at.task)
			if err := records.MoveTask(ctx, tx, task.ID, record.TaskPlace{Kind: record.PlaceStep, Position: at.place}, record.TaskRunning); err != nil {
				return err
			}
			if err := records.PutReturnCounts(ctx, tx, key, 1, at.task, record.ReturnCounts{Pass: at.pass}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	for _, run := range []struct {
		task  string
		place int
		role  claim.Role
	}{{"a", 2, claim.RoleTester}, {"b", 1, claim.RoleImplementer}} {
		token, err := claim.NewToken(testProject, key, run.role)
		if err != nil {
			t.Fatal(err)
		}
		ranStep(t, h, key, run.task, run.place, token, true)
	}
}

// seedReviewedTasks gives key, at generation 1, an owner's plan of two tasks: task a, `implementer
// reviewer`, its steps implementer-2's and the reviewer's own claim's; and task m, which needs a and
// so merges (record.StoredPlan.MergingTask), `implementer tester`, each step its role's own
// claim's, and where mReviews `implementer tester reviewer`, its review reviewer-2's. a's review
// asked for changes, which moved a back to its implementer's step at pass 1, where it runs, and m
// waits for a.
func seedReviewedTasks(t *testing.T, h *harness, key string, mReviews bool) {
	t.Helper()
	ctx, records := context.Background(), record.NewStore()
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting},
		{Issue: key, Generation: 1, Task: "m", PlanVersion: 1, BlockText: "Task m.", Needs: []string{"a"}, State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
		{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
		{Issue: key, Generation: 1, Task: "m", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Issue: key, Generation: 1, Task: "m", Position: 2, Role: "tester", Type: "testing", Agent: "tester"},
	}
	if mReviews {
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "m", Position: 3, Role: "reviewer", Type: "review", Agent: "reviewer-2"})
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		open, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := records.DeletePlan(ctx, tx, key, 1); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
			return err
		}
		return records.PutReturnCounts(ctx, tx, key, 1, "a", record.ReturnCounts{Pass: 1})
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
}

// A completion of an issue whose plan holds several tasks is of the task of the run its claim
// runs (record.Store.RunOfClaim): with task a at its tester's step and task b at its
// implementer's, while the issue stands in implementing, the tester's completion is keyed by a's
// phase, testing, and a's pass, never the issue's phase, and the fact names task a. A completion
// of an agent that runs no step of the issue, the reviewer's, is refused HANDOFF_NOT_CURRENT_PHASE
// and nothing is applied. The key of a plan of one task stays as it was
// (TestTheCompletionKeyNamesTheTaskOfAnIssueWithPlanRows).
//
// The fault it catches is a completion keyed by, and so taken as, the issue's phase rather than
// its own task's (its control: the route's read of the plan's one task, which a plan of two
// refuses, and the issue's phase in the key).
func TestACompletionsKeyNamesItsTasksPhase(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-211"
	seedTwoTasks(t, h, key)
	seedIssueAt(t, h, key, phase.Implementing)

	tester := newLiveClaim(t, h, key, claim.RoleTester)
	written := tester.report("test", 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: written}))
	if got, want := completionKeys(t, h, key), "handoff:"+key+":1:1:1:tester:testing:a:3:0::pass"; len(got) != 1 || got[0] != want {
		t.Fatalf("the completion keys of %s = %q, want [%q]: the tester's completion is of task a, at testing", key, got, want)
	}
	applied := facts.recorded()
	if fact, ok := applied[len(applied)-1].(intake.HandoffComplete); !ok || fact.Task != "a" {
		t.Fatalf("the tester's completion applied %#v, want a completion of task a", applied[len(applied)-1])
	}

	reviewer := newLiveClaim(t, h, key, claim.RoleReviewer)
	refused := h.complete(HandoffCompleteRequest{GrantID: reviewer.grant(t), Summary: "reviewed", Report: reviewer.report("review", 1)})
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), "HANDOFF_NOT_CURRENT_PHASE") {
		t.Fatalf("the completion of the reviewer, which runs no step of %s = %d: %s, want 409 HANDOFF_NOT_CURRENT_PHASE", key, refused.Code, refused.Body)
	}
	if got := len(facts.recorded()); got != len(applied) {
		t.Fatalf("the reviewer's completion applied %d facts, want none", got-len(applied))
	}
}

// A completion of no task of its issue's plan completes no phase of it, and is refused
// HANDOFF_NOT_CURRENT_PHASE before any fact, so nothing is recorded: the tester of LEGION-224 runs
// no step of either task of its plan, a at tester-2's step and b at implementer-3's. A running
// step's agent is the name of the claim that runs it (record.PlaceAgent), which on this plan of two
// tasks, where claims go by task, is the agent the plan names for the step, so a's step is
// tester-2's and not the tester's own claim's. No phases row names its claim, and neither task
// merges, since no task needs the other, so no task of the plan is the completion's
// (completingTask). The issue stands in testing, the tester's own phase, so the refusal says that
// the tester's agent runs no step of any task, not that it runs no testing.
//
// The fault it catches is a completion of no task of the plan taken as the issue's own, as a run
// with no plan rows is (its control: the route's refusal of a completion of no task removed, under
// which the completion is applied naming no task).
func TestACompletionOfNoTaskOfItsPlanIsRefusedAndRecordsNothing(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-224"
	ctx, records := context.Background(), record.NewStore()
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range []struct {
		id                string
		implementer, test claim.Agent
	}{{"a", "implementer-2", "tester-2"}, {"b", "implementer-3", "tester-3"}} {
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task.id, PlanVersion: 1, BlockText: "Task " + task.id + ".", State: record.TaskWaiting})
		steps = append(steps,
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 1, Role: "implementer", Type: "implementation", Agent: task.implementer},
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 2, Role: "tester", Type: "testing", Agent: task.test})
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		a, _ := stored.TaskOf("a")
		b, _ := stored.TaskOf("b")
		if err := records.MoveTask(ctx, tx, a.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
			return err
		}
		return records.MoveTask(ctx, tx, b.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	seedIssueAt(t, h, key, phase.Testing)

	tester := newLiveClaim(t, h, key, claim.RoleTester)
	refusedSaying(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Report: tester.report("test", 1)}), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE",
		"the tester's agent runs no step of any task of the plan of "+key+", so the completion completes no phase; this completion changed nothing")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("the tester's completion of no task applied %#v, want no fact", got)
	}
	if got := completionKeys(t, h, key); len(got) != 0 {
		t.Fatalf("the completion keys of %s = %q, want none", key, got)
	}
}

func TestMismatchedCompletionsBackOffGitHubReadsPerTask(t *testing.T) {
	now := time.Now().UTC()
	github := newHandoffGitHub(t)
	github.set(func(g *handoffGitHub) { g.pullState = "closed" })
	var reads []string
	h, facts := newHandoffHarnessWith(t, github, nil, nil, func(opts *Options) {
		opts.Now = func() time.Time { return now }
		opts.ReadCompletionHead = func(_ context.Context, task record.TaskID, _, _ string, _ *record.PullRequest) error {
			reads = append(reads, task.String())
			return nil // GitHub still has the already recorded head.
		}
	})
	const key, branchB = "LEGION-211", "legion/LEGION-211.b"
	seedIssueAt(t, h, key, phase.Implementing)
	records := record.NewStore()
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		plan := record.PlanVersion{Issue: key, Generation: 1, Version: 1, Source: record.PlanSourceOwner, GivenBy: "owner", GivenAt: now}
		tasks := []record.PlanTask{
			{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Implement the first input.", State: record.TaskWaiting},
			{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Implement the second input.", State: record.TaskWaiting},
			{Issue: key, Generation: 1, Task: "merge", PlanVersion: 1, BlockText: "Integrate both inputs.", Needs: []string{"a", "b"}, State: record.TaskWaiting},
		}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
			{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
			{Issue: key, Generation: 1, Task: "merge", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
		}
		if err := records.PutPlan(ctx, tx, plan, tasks, steps); err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, key, 1, key, now, true); err != nil {
			return err
		}
		for _, task := range []string{"a", "b"} {
			if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, task),
				record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `update plan_tasks set ci_branch_head = $2, ci_branch_pushed_at = $3,
			branch = case when task = 'b' then $4 else branch end
			where issue = $1 and generation = 1 and task in ('a', 'b')`, key, headSHA, now, branchB)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	a := newLiveClaim(t, h, key, claim.RoleImplementer)
	ranStep(t, h, key, "a", 1, a.token, true)
	token, err := claim.AgentToken(testProject, key, "implementer-2")
	if err != nil {
		t.Fatal(err)
	}
	token, boot := h.launchAs(key, key, claim.RoleImplementer, token)
	b := liveClaim{h: h, token: token, session: "ses_implementer_2", tree: key, issue: key}
	b.secret = h.registered(boot, b.session).Secret
	working(t, h, b.token, key)
	ranStep(t, h, key, "b", 1, b.token, true)
	send := func(c liveClaim, commit string) string {
		t.Helper()
		response := h.complete(HandoffCompleteRequest{GrantID: c.grant(t), Summary: "implemented", Commit: commit,
			Report: c.report("implement", 1)})
		refused(t, response, http.StatusConflict, "HANDOFF_BRANCH_HEAD_CHANGED")
		return response.Header().Get("Retry-After")
	}
	for i := range 8 {
		send(a, fmt.Sprintf("%040x", 100+i)) // Changing the claimed SHA must not reset the window.
	}
	send(b, pushedSHA)
	now = now.Add(29 * time.Second)
	retry := send(a, pushedSHA)
	if want := []string{"a", "b"}; !slices.Equal(reads, want) {
		t.Fatalf("GitHub recovery attempts before the window closes = %v, want %v", reads, want)
	}
	if got := github.serves(); len(got) != 10 || slices.ContainsFunc(got, func(path string) bool { return path != "pulls" }) {
		t.Errorf("each request may list open pull requests, including during branch backoff: got %v, want ten lists", got)
	}
	if retry != "1" {
		t.Fatalf("a throttled request with one second remaining names retry %q, want 1", retry)
	}
	now = now.Add(time.Second)
	send(a, pushedSHA)
	if want := []string{"a", "b", "a"}; !slices.Equal(reads, want) {
		t.Fatalf("the first task may read again when its window closes: got %v, want %v", reads, want)
	}
	completion(t, h.complete(HandoffCompleteRequest{GrantID: a.grant(t), Summary: "implemented", Commit: headSHA,
		Report: a.report("implement", 1)}))
	if got := facts.recorded(); len(got) != 1 || len(reads) != 3 {
		t.Fatalf("the recorded head must still complete without recovery: facts %v; reads %v", got, reads)
	}

	// A pull request can open while b's branch recovery backs off. Submit
	// the same completion, with no opened fact and with the clock unchanged.
	send(b, pushedSHA)
	github.set(func(g *handoffGitHub) {
		g.pullState, g.pullHead, g.pullBranch, g.pullUpdatedAt = "open", pushedSHA, branchB, now
	})
	t.Run("an unrecorded pull request wins over branch backoff", func(t *testing.T) {
		req := HandoffCompleteRequest{GrantID: b.grant(t), Summary: "implemented", Commit: pushedSHA, Report: b.report("implement", 1)}
		completion(t, h.complete(req))
		got := facts.recorded()
		if len(got) != 3 {
			t.Fatalf("want first completion, recovered pull request and second completion; got %+v", got)
		}
		opened, ok := got[1].(intake.PullRequestOpened)
		if !ok || opened.Branch != branchB || opened.Number != 42 || opened.HeadSHA != pushedSHA {
			t.Fatalf("the handoff did not recover the open pull request: %+v", got[1])
		}
		completed, ok := got[2].(intake.HandoffComplete)
		if !ok || completed.Task != "b" || completed.Commit != pushedSHA || len(reads) != 4 {
			t.Fatalf("the pull request did not let task b complete without branch recovery: fact %+v; reads %v", got[2], reads)
		}
	})
}

// The completion route tells the daemon's hook (Options.HandoffCompleted) the issue and the task
// whose step completed, so the read of GitHub the hook queues judges that task's pull request:
// with task a at its tester's step and task b at its implementer's, the tester's completion tells
// the hook task a. A completion of an issue whose plan holds one task tells the hook that task
// (TestACompletionOfAPlanOfOneTaskNamesItsTask).
//
// The fault it catches is a hook told the issue alone, so the read after a completion judges the
// task the implementer's phases row names rather than the one that completed (its control: the
// route telling the hook no task).
func TestTheCompletionHookIsToldTheCompletingTask(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const several, one = "LEGION-211", "LEGION-213"
	seedTwoTasks(t, h, several)
	seedIssueAt(t, h, several, phase.Implementing)
	tester := newLiveClaim(t, h, several, claim.RoleTester)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: tester.report("test", 1)}))

	seedTaskPlan(t, h, one, taskStanding{task: "a", state: record.TaskRunning, place: 2})
	seedIssueAt(t, h, one, phase.Testing)
	alone := newLiveClaim(t, h, one, claim.RoleTester)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: alone.grant(t), Summary: "tests pass", Verdict: "pass", Report: alone.report("test", 1)}))

	if got, want := facts.completions(), []toldCompletion{{issue: several, task: "a"}, {issue: one, task: "a"}}; !slices.Equal(got, want) {
		t.Fatalf("the completion hook was told %+v, want %+v: the task whose step completed, a plan of one task's among them", got, want)
	}
}

// The completion of an issue whose plan holds one task names that task, as the completion of a plan
// of several names the task of its step: the fact the route applies names it
// (intake.HandoffComplete.Task), and so does the daemon's hook (Options.HandoffCompleted), so the
// read of GitHub after the completion judges the pull request of the task the route read. Task a of
// LEGION-213 stands at its tester's step, its start delivered, so the tester runs that step; task a
// of LEGION-214 stands there waiting for its agent, so the tester runs no step, and its completion
// is of the task that merges, the plan's one task.
//
// The fault it catches is a plan of one task read as no task, so its fact and the read after it
// name none and the read judges its task by the implementer's phases row (its control: the route
// naming no task for a plan of one task).
func TestACompletionOfAPlanOfOneTaskNamesItsTask(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const delivered, waiting = "LEGION-213", "LEGION-214"
	for _, key := range []string{delivered, waiting} {
		seedTaskPlan(t, h, key, taskStanding{task: "a", state: record.TaskRunning, place: 2})
		seedIssueAt(t, h, key, phase.Testing)
	}
	since := time.Date(2026, 11, 17, 7, 0, 0, 0, time.UTC)
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().SetStepWait(ctx, tx, waiting, 1, "a", record.StepWaitAgent, &since)
	}); err != nil {
		t.Fatalf("mark task a of %s waiting for its agent: %v", waiting, err)
	}

	var named []string
	for _, key := range []string{delivered, waiting} {
		tester := newLiveClaim(t, h, key, claim.RoleTester)
		completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: tester.report("test", 1)}))
		applied := facts.recorded()
		fact, ok := applied[len(applied)-1].(intake.HandoffComplete)
		if !ok {
			t.Fatalf("the tester's completion of %s applied %#v, want a completion", key, applied[len(applied)-1])
		}
		named = append(named, fact.Task)
	}
	if want := []string{"a", "a"}; !slices.Equal(named, want) {
		t.Fatalf("the completions named the tasks %q, want %q: the plan's one task", named, want)
	}
	if got, want := facts.completions(), []toldCompletion{{issue: delivered, task: "a"}, {issue: waiting, task: "a"}}; !slices.Equal(got, want) {
		t.Fatalf("the completion hook was told %+v, want %+v", got, want)
	}
}

// ranStep records a run of task's step at place on key, run by token at generation 1, as the
// daemon's start writes it (record.Store.StartRun), open, or else ended as the move or stop that
// ended it leaves it (record.Store.EndRun): the run a completion of token is of, a late one where
// it ended (record.Store.RunOfClaim).
func ranStep(t *testing.T, h *harness, key, task string, place int, token claim.Token, open bool) {
	t.Helper()
	at := time.Now().UTC().Truncate(time.Microsecond)
	stepPlace := record.TaskPlace{Kind: record.PlaceStep, Position: place}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, task), stepPlace, record.RunStart{Claim: token, StartedAt: at,
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: task, Step: place, Kind: record.PlaceStep, Agent: string(token), Generation: 1, StartedAt: &at}
			}})
		if err != nil || open {
			return err
		}
		_, _, err = records.EndRun(ctx, tx, run.Ref, "")
		return err
	}); err != nil {
		t.Fatalf("record the run of %s's task %s at step %d under %s: %v", key, task, place, token, err)
	}
}

// A completion can reach the route after its step ended: the daemon ends no turn when a task moves,
// so a worker whose task moved on completes the run the move ended. Its completion is of the task
// of its claim's latest stored run at this generation (record.Store.RunOfClaim).
//   - A tester whose task moved back to its implementer's step. The late completion of a plan of
//     one task (`one`) is taken as before, keyed by the phase it is of, its run's testing, and
//     its task's pass, and now names its task; that of a plan of two tasks that no task needs, so
//     that none merges (`several`), is taken as task a's, keyed by testing and a's pass.
//   - A reviewer, whose report comes after its review moved its task: it records its handoff,
//     submits its review, then completes. Task a of `reviewed` and `reviewedTwice` is `implementer
//     reviewer`, its review the reviewer's own claim's, and task m, which needs a, merges
//     (seedReviewedTasks); a's review asked for changes, which moved a back to its implementer's
//     step. The reviewer's report is taken as a's, keyed by its run's reviewing and a's pass, never
//     as m's: on `reviewed`, where m is `implementer tester`, it would be read on m's walk and pull
//     request; on `reviewedTwice`, where m is `implementer tester reviewer` and m's review is
//     reviewer-2's, it would be refused HANDOFF_NOT_THE_STEPS_WORKER.
//
// The faults are reading only the running step, which loses the ended run, and selecting the
// latest run of the role rather than the actual claim, which confuses the two reviewers.
func TestALateCompletionIsOfTheTaskOfItsClaimsLatestRun(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const one, several, reviewed, reviewedTwice = "LEGION-212", "LEGION-211", "LEGION-227", "LEGION-228"
	ctx, records := context.Background(), record.NewStore()
	seedTaskPlan(t, h, one, taskStanding{task: "a", state: record.TaskRunning, place: 1, pass: 2})
	seedIssueAt(t, h, one, phase.Implementing)
	seedTwoTasks(t, h, several)
	seedIssueAt(t, h, several, phase.Implementing)
	// Task a's tester's step ended: a moved back to its implementer's step, which runs, and the
	// move ended the run of a's tester's step.
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, several, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
			return err
		}
		tested, found, err := records.LatestRun(ctx, tx, several, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2})
		if err != nil || !found {
			return fmt.Errorf("read the run of a's tester's step: %v (found %t)", err, found)
		}
		_, _, err = records.EndRun(ctx, tx, tested.Ref, "")
		return err
	}); err != nil {
		t.Fatalf("move task a of %s back to its implementer's step: %v", several, err)
	}
	seedIssueAt(t, h, reviewed, phase.Implementing)
	seedReviewedTasks(t, h, reviewed, false)
	seedIssueAt(t, h, reviewedTwice, phase.Implementing)
	seedReviewedTasks(t, h, reviewedTwice, true)

	for _, tc := range []struct {
		key           string
		role          claim.Role
		word, verdict string
		want          string
	}{
		{one, claim.RoleTester, "test", "pass", "handoff:" + one + ":1:1:1:tester:testing:a:2:0::pass"},
		{several, claim.RoleTester, "test", "pass", "handoff:" + several + ":1:1:1:tester:testing:a:3:0::pass"},
		{reviewed, claim.RoleReviewer, "review", "", "handoff:" + reviewed + ":1:1:1:reviewer:reviewing:a:1:0::"},
		{reviewedTwice, claim.RoleReviewer, "review", "", "handoff:" + reviewedTwice + ":1:1:1:reviewer:reviewing:a:1:0::"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			worker := newLiveClaim(t, h, tc.key, tc.role)
			if tc.key != several {
				ranStep(t, h, tc.key, "a", 2, worker.token, false)
			}
			// The report row is separate from the ended run that identifies its worker.
			if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return records.PutPhase(ctx, tx, record.PhaseRow{Issue: tc.key, Role: tc.role, Claim: worker.token, StepTask: "a", StepPlace: 2})
			}); err != nil {
				t.Fatalf("seed the %s's row of %s: %v", tc.role, tc.key, err)
			}
			written := worker.report(tc.word, 1)
			completion(t, h.complete(HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "reported after the task moved", Verdict: tc.verdict,
				Report: written}))
			if got, want := completionKeys(t, h, tc.key), tc.want; len(got) != 1 || got[0] != want {
				t.Fatalf("the completion keys of %s = %q, want [%q]: the late completion is of task a, at the phase its run is of", tc.key, got, want)
			}
			applied := facts.recorded()
			if fact, ok := applied[len(applied)-1].(intake.HandoffComplete); !ok || fact.Task != "a" || fact.Role != tc.role {
				t.Fatalf("the %s's late completion of %s applied %#v, want its completion of task a", tc.role, tc.key, applied[len(applied)-1])
			}
		})
	}
	if got, want := facts.completions(), []toldCompletion{{issue: one, task: "a"}, {issue: several, task: "a"}, {issue: reviewed, task: "a"},
		{issue: reviewedTwice, task: "a"}}; !slices.Equal(got, want) {
		t.Fatalf("the completion hook was told %+v, want %+v", got, want)
	}
}

// A completion of a task of a plan of several whose agent runs no step is judged where that task
// stands (record.StandingOfTask), never where the issue stands: task a of LEGION-219 stands at its
// implementer's step, so the issue stands in implementing, and task b was stopped at its tester's
// step at pass 2, which holds b from testing for the stop. The tester's report of the run the stop
// ended, which the tester's claim ran on b's step, is refused 409 TASK_STOPPED in words that name
// task b and its step, and nothing is recorded: no completion key and no fact.
//
// The fault it catches is a completion of a task whose agent runs no step read at the issue's
// phase, so its phase checks are those of another task's step (its control: handoffPosition
// leaving pos.issue the issue itself for a plan of several tasks, in place of
// record.StandingOfTask, under which the report is taken as task a's).
func TestACompletionOfATaskWhoseAgentRunsNoStepIsJudgedWhereThatTaskStands(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-219"
	ctx, records := context.Background(), record.NewStore()
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range []struct {
		id                string
		implementer, test claim.Agent
	}{{"a", "implementer", "tester-2"}, {"b", "implementer-2", "tester"}} {
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task.id, PlanVersion: 1, BlockText: "Task " + task.id + ".", State: record.TaskWaiting})
		steps = append(steps,
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 1, Role: "implementer", Type: "implementation", Agent: task.implementer},
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 2, Role: "tester", Type: "testing", Agent: task.test})
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		a, _ := stored.TaskOf("a")
		b, _ := stored.TaskOf("b")
		if err := records.MoveTask(ctx, tx, a.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, b.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
			return err
		}
		return records.PutReturnCounts(ctx, tx, key, 1, "b", record.ReturnCounts{Pass: 2})
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	seedIssueAt(t, h, key, phase.Implementing)
	tester := newLiveClaim(t, h, key, claim.RoleTester)
	// The row the start of b's tester's step raised, which names the tester's claim and b's step;
	// then the owner's stop of b, which keeps b at that step.
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: tester.token, StepTask: "b", StepPlace: 2}); err != nil {
			return err
		}
		return records.StopTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "b"), "task b of "+key+" was stopped by its owner")
	}); err != nil {
		t.Fatalf("seed the tester's row of %s and stop task b: %v", key, err)
	}
	ranStep(t, h, key, "b", 2, tester.token, false)

	written := tester.report("test", 1)
	request := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: written}
	refusedSaying(t, h.complete(request), http.StatusConflict, "TASK_STOPPED",
		"task b of "+key+" was stopped by its owner. Step 2 (tester) has ended. This report moved nothing. dispatch steps --issue "+key+" shows how that run ended.")
	if got := completionKeys(t, h, key); len(got) != 0 {
		t.Fatalf("the completion keys of %s = %q, want none: a refused report records nothing", key, got)
	}
	if applied := facts.recorded(); len(applied) != 0 {
		if fact, ok := applied[len(applied)-1].(intake.HandoffComplete); ok {
			t.Fatalf("the tester's refused report of %s applied %#v, want no completion", key, fact)
		}
	}
}

// A completion of a task that is done, while its issue still runs another task, is refused
// HANDOFF_NOT_CURRENT_PHASE in words that name that task, and nothing is recorded: the route's
// refusal of a done issue (CHECK_LOOK_NOT_SERVED) reads the issue's own phase, never where the task
// stands. Task a of LEGION-223, which task b needs, is done at its tester's step; b runs its
// implementer's step, so the issue stands in implementing; and the tester's late report of a, whose
// claim's latest run was of a's step, is refused naming task a.
//
// The fault it catches is the done refusal read on the completing task's standing, which answers
// that the issue is done while it runs (its control: the route's done refusal reading the task's
// standing again).
func TestACompletionOfADoneTaskWhileItsIssueRunsIsRefusedNamingTheTask(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-223"
	ctx, records := context.Background(), record.NewStore()
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range []struct {
		id                string
		needs             []string
		implementer, test claim.Agent
	}{{"a", nil, "implementer", "tester"}, {"b", []string{"a"}, "implementer-2", "tester-2"}} {
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task.id, PlanVersion: 1, BlockText: "Task " + task.id + ".", Needs: task.needs, State: record.TaskWaiting})
		steps = append(steps,
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 1, Role: "implementer", Type: "implementation", Agent: task.implementer},
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 2, Role: "tester", Type: "testing", Agent: task.test})
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		a, _ := stored.TaskOf("a")
		b, _ := stored.TaskOf("b")
		if err := records.MoveTask(ctx, tx, a.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskDone); err != nil {
			return err
		}
		return records.MoveTask(ctx, tx, b.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	seedIssueAt(t, h, key, phase.Implementing)
	tester := newLiveClaim(t, h, key, claim.RoleTester)
	// The row the start of a's tester's step raised, which names the tester's claim and a's step.
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: tester.token, StepTask: "a", StepPlace: 2})
	}); err != nil {
		t.Fatalf("seed the tester's row of %s: %v", key, err)
	}
	ranStep(t, h, key, "a", 2, tester.token, false)

	refusedSaying(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Report: tester.report("test", 1)}), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE",
		"task a of "+key+" is done, so the tester runs no phase of it; this completion changed nothing")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("the tester's report of done task a applied %#v, want no fact", got)
	}
	if got := completionKeys(t, h, key); len(got) != 0 {
		t.Fatalf("the completion keys of %s = %q, want none", key, got)
	}
}

// A completion of an issue whose plan holds one task is keyed by the phase it is of, the phase of
// the run its claim ran, wherever its issue stands now: LEGION-220 waits in awaiting_children
// holding the start of its task a's tester's step, where a stands at pass 2, and the tester's
// completion of its testing run is keyed by testing, names task a and is taken; sent again, it is
// refused in words that name testing.
//
// The fault it catches is a completion keyed where its issue stands, awaiting_children, so its
// retry after the issue moves takes another key and is applied again (its control: the route's key
// built from the issue's phase rather than the completion's).
func TestACompletionOfAPlanOfOneTaskIsKeyedByThePhaseItIsOf(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-220"
	seedTaskPlan(t, h, key, taskStanding{task: "a", state: record.TaskRunning, place: 2, pass: 2})
	seedIssueAt(t, h, key, phase.Testing)
	// The start of a's tester's step opened its run under the tester's claim, which the move into
	// awaiting_children below ends: the run the tester's completion is of (record.Run.Phase).
	// The task stood at that step before the seed, so the seed opened no run of its own there.
	ranStep(t, h, key, "a", 2, freshSessionToken(t, key, claim.RoleTester), true)
	// The move into awaiting_children writes a plan of one task's wait on the issue alone, holding
	// the start of the step its task stands at.
	setIssue(t, h, key, func(issue *record.Issue) {
		issue.Phase = phase.AwaitingChildren
		issue.ChildrenWait = &record.ChildrenWait{Start: phase.Testing, Task: "Continue " + key + ". Phase: testing.", Reason: "its children are open",
			Since: time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC), Children: []string{"LEGION-221"}}
	})

	tester := newLiveClaim(t, h, key, claim.RoleTester)
	written := tester.report("test", 1)
	request := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: written}
	completion(t, h.complete(request))
	if got, want := completionKeys(t, h, key), "handoff:"+key+":1:1:1:tester:testing:a:2:0::pass"; len(got) != 1 || got[0] != want {
		t.Fatalf("the completion keys of %s = %q, want [%q]: the completion is keyed by the phase of the run it is of, not where its issue waits", key, got, want)
	}
	applied := facts.recorded()
	if fact, ok := applied[len(applied)-1].(intake.HandoffComplete); !ok || fact.Task != "a" {
		t.Fatalf("the tester's completion of %s applied %#v, want a completion of task a", key, applied[len(applied)-1])
	}
	request.GrantID = tester.grant(t)
	refusedSaying(t, h.complete(request), http.StatusConflict, "HANDOFF_ALREADY_RECORDED",
		"the tester completion of phase testing of task a (pass 2 through it) with its test report was already received; this call changed nothing")
}

// A phase worker's move back is of the task of its own step for a plan of any count of tasks, one
// among them (taskOfAgent): the tester of LEGION-216, whose plan's one task a stands at the tester's
// step, whose start wrote its run under the tester's claim, moves it back, and the fact names task
// a.
//
// The fault it catches is the move of a plan of one task read as no task's, so its fact names none
// (its control: the route reading no task for a plan of one task).
func TestAWorkersMoveBackOfAPlanOfOneTaskNamesItsTask(t *testing.T) {
	h, facts, _ := newArchitectHarness(t, nil, nil)
	const one = "LEGION-216"
	seedTaskPlan(t, h, one, taskStanding{task: "a", state: record.TaskRunning, place: 2})
	seedIssueAt(t, h, one, phase.Testing)
	tester := newLiveClaim(t, h, one, claim.RoleTester)
	ranStep(t, h, one, "a", 2, tester.token, true)

	moved := h.request(http.MethodPost, "/legion/v1/phase/backward", PhaseBackwardRequest{GrantID: tester.grant(t), To: phase.Implementing,
		Reason: "the suite needs a fix"}, nil)
	if moved.Code != http.StatusOK {
		t.Fatalf("the tester's move back of %s = %d: %s, want 200", one, moved.Code, moved.Body)
	}
	applied := facts.recorded()
	if fact, ok := applied[len(applied)-1].(intake.BackwardMove); !ok || fact.Task != "a" {
		t.Fatalf("the tester's move back of %s applied %#v, want a move of task a", one, applied[len(applied)-1])
	}
}

// A completion sent again under its key is refused HANDOFF_ALREADY_RECORDED in words that name its
// task, since the pass the refusal counts is that task's own (completionPosition): with task a of
// LEGION-211 at its tester's step at pass 3 and task b at its implementer's at pass 1, the tester's
// completion sent again is refused naming task a, a's phase and a's pass, and nothing of b. The plan
// of LEGION-222 holds one task, a, at its tester's step at pass 1, and its completion sent again is
// refused naming task a too: the one change of these words an issue of one task sees.
//
// The fault it catches is a refusal that tells one task's pass as the issue's, so the worker reading
// it cannot say whose pass it was (its control: the task left out of the refusal's words).
func TestACompletionSentAgainIsRefusedNamingItsTask(t *testing.T) {
	h, _ := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const several, one = "LEGION-211", "LEGION-222"
	seedTwoTasks(t, h, several)
	seedIssueAt(t, h, several, phase.Implementing)
	seedTaskPlan(t, h, one, taskStanding{task: "a", state: record.TaskRunning, place: 2, pass: 1})
	seedIssueAt(t, h, one, phase.Testing)

	for _, tc := range []struct{ name, key, counted, words string }{
		{"a plan of two tasks", several, "a:3", "the tester completion of phase testing of task a (pass 3 through it)"},
		{"a plan of one task", one, "a:1", "the tester completion of phase testing of task a (pass 1 through it)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tester := newLiveClaim(t, h, tc.key, claim.RoleTester)
			written := tester.report("test", 1)
			request := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: written}
			completion(t, h.complete(request))
			if got, want := completionKeys(t, h, tc.key), "handoff:"+tc.key+":1:1:1:tester:testing:"+tc.counted+":0::pass"; len(got) != 1 || got[0] != want {
				t.Fatalf("the completion keys of %s = %q, want [%q]", tc.key, got, want)
			}
			request.GrantID = tester.grant(t)
			refusedSaying(t, h.complete(request), http.StatusConflict, "HANDOFF_ALREADY_RECORDED",
				tc.words+" with its test report was already received; this call changed nothing")
		})
	}
}
