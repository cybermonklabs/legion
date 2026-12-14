package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A plan of two tasks of the top level that do not need each other merges each task by itself,
// and the issue is done after both merges (the spec's check v-merge; R22). Tasks a and b of
// LEGION-208 run at one time, each at its retro: a's pull request is #42 on the issue's branch and
// b's is #45 on legion/LEGION-208.b. Each retro's completion moves its own task into its merge,
// and b's merge waits for the issue's one merger while a's merge holds it. GitHub's removal of
// #42 from its merge queue is read once and then told to the merger, as for the issue's one merge,
// while a removal at a head the record does not hold reads nothing. The merge of #42 ends a
// alone and hands the merger on to b's merge: b stays at its merge with #45 open and no close of
// it queued, the
// issue stays in merging, out of verifying and not done, with no merge snapshot and no production
// check. The merge of #45 is the issue's last and moves it into verifying, and the read of its
// checks opens the production check of each of the two merges.
//
// The fault it catches is a first merge of several taken as the issue's last (its control:
// plan.MergeStep answering Last for every merge it takes, under which the merge of #42 writes the
// issue's merge snapshot), and a close that reads the merge of one task
// alone (its control: mergesOfRun without the own merge of each task that merges, under which the
// read opens the check of #45 alone), and two merges given to the one merger at once, the second
// replacing the first's start (its control: stepAgentsAt reserving no agent for a merge, under
// which b's merge waits for nothing), and a removal from the merge queue judged on the issue's
// last merge rather than on the task whose pull request left (its control: MergingAt reading
// record.Store.MergeRunPullRequestRow, b's #45, under which the removal of #42 reads nothing).
func TestEachOfTwoTopLevelTasksMergesByItselfAndTheIssueClosesAfterBoth(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := migratedPool(t)
	engine := returnEngine()
	clock := &checkClock{now: stepClock}
	engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
	root := stepRoot(t, pool, phase.Retro)
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: retro},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskRunning, place: retro})
	seedTaskBranch(t, pool, key, "a", claim.IssueBranch(key))
	seedTaskBranch(t, pool, key, "b", "legion/LEGION-208.b")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 45,
		Branch: "legion/LEGION-208.b", HeadSHA: "head-b", Failing: []string{}})
	apply := applyFacts(t, pool, engine)

	merge := record.TaskPlace{Kind: record.PlaceMerge}
	taskMoves(t, pool, engine, key, "a", TriggerRetroCompleted, "")
	taskMoves(t, pool, engine, key, "b", TriggerRetroCompleted, "")
	tasks := tasksOf(t, pool, engine, key)
	assertTask(t, tasks, "a", record.TaskRunning, merge)
	assertTask(t, tasks, "b", record.TaskRunning, merge)
	if wait := tasks["b"].StepWait; wait != record.StepWaitAgent {
		t.Fatalf("while a's merge runs, b's merge waits for %q, want %q: the issue has one merger", wait, record.StepWaitAgent)
	}

	clock.now = clock.now.Add(time.Minute)
	mustSpend(t, "a removal of #42 at a head the record does not hold", apply("dequeued-42-stale",
		intake.PullRequestDequeued{Repo: "sjawhar/legion", Number: 42, HeadSHA: "head-stale"}))
	if reads := issueOutboxOf(t, pool, key, string(record.OutboxKindMergeQueueRead)); len(reads) != 0 {
		t.Fatalf("after a removal of #42 at a head the record does not hold %s holds %d merge-queue read(s), want none", key, len(reads))
	}
	mustSpend(t, "the removal of #42 from the merge queue", apply("dequeued-42",
		intake.PullRequestDequeued{Repo: "sjawhar/legion", Number: 42, HeadSHA: "head"}))
	if reads := issueOutboxOf(t, pool, key, string(record.OutboxKindMergeQueueRead)); len(reads) != 1 {
		t.Fatalf("after the removal of #42 from the merge queue %s holds %d merge-queue read(s), want one: #42 is the merge a's merger works while b's merge waits for that merger",
			key, len(reads))
	}
	mustSpend(t, "the end of the read of #42", apply("merge-queue-read-42",
		intake.MergeQueueReadDone{Issue: key, Repo: "sjawhar/legion", Number: 42, Head: "head"}))
	if told := issueOutboxOf(t, pool, key, string(record.OutboxKindMergeQueueRemoval)); len(told) != 1 {
		t.Fatalf("after the read of #42 found no merge %s holds %d merge-queue message(s) for the merger, want one", key, len(told))
	}

	clock.now = clock.now.Add(time.Minute)
	mergeA := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-a", HeadSHA: "head", MergedAt: clock.now}
	mustSpend(t, "the merge of #42", apply("merged-42", mergeA))
	tasks = tasksOf(t, pool, engine, key)
	assertTask(t, tasks, "a", record.TaskDone, merge)
	assertTask(t, tasks, "b", record.TaskRunning, merge)
	if wait := tasks["b"].StepWait; wait != record.StepWaitNone {
		t.Fatalf("after a's merge, b's merge waits for %q, want nothing: a's merge freed the merger", wait)
	}
	stillOpen(t, pool, key, phase.Merging, "the merge of #42, b's merge still to come")
	if issue := storedIssue(t, pool, key); issue.Status == "testing" || issue.Merge.Merged() {
		t.Fatalf("after the merge of #42 %s holds status %s and merge snapshot %+v, want neither the status testing nor a snapshot: b's merge is still to come",
			key, issue.Status, issue.Merge)
	}
	if closes := issueOutboxOf(t, pool, key, string(record.OutboxKindTaskPullRequestsClose)); len(closes) != 0 {
		t.Fatalf("after the merge of #42 %s queued %d close(s) of task pull requests, want none: b's #45 is the work of a task that merges by itself", key, len(closes))
	}
	if check := productionCheck(t, pool, key); check != nil {
		t.Fatalf("after the merge of #42 the check of %s = %+v, want none while b's merge is still to come", key, check)
	}
	if prs := pullRequestsOf(t, pool, key); prs[45].State != record.PullRequestOpen {
		t.Fatalf("after the merge of #42 #45 is %s, want open", prs[45].State)
	}

	clock.now = clock.now.Add(time.Minute)
	mergeB := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 45, MergeSHA: "merge-b", HeadSHA: "head-b", MergedAt: clock.now}
	mustSpend(t, "the merge of #45", apply("merged-45", mergeB))
	assertTask(t, tasksOf(t, pool, engine, key), "b", record.TaskDone, merge)
	closedDone(t, pool, key, "the merge of #45, the issue's last")
	readTheChecks(t, pool, apply, key)
	checks := checkOfEachMerge(t, pool, key, "the read of the checks after both merges",
		record.Merge{Repo: "sjawhar/legion", Number: 42, SHA: "merge-a"}, record.Merge{Repo: "sjawhar/legion", Number: 45, SHA: "merge-b"})
	for at, task := range []string{"a", "b"} {
		if check := checks[at]; !check.Open() || check.Task != task {
			t.Fatalf("after both merges the check of #%d = %+v, want it open and recording task %s, whose own merge it is", check.Number, check, task)
		}
	}
}

func TestClosingChildSparesEachMergedTasksCheckingWorker(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	key := "LEGION-209"
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	seedTasks(t, r.pool, key, 3,
		planTask{id: "a", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"}, state: record.TaskRunning, place: retro},
		planTask{id: "b", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer-2", "tester-2"}, state: record.TaskRunning, place: retro})
	seedTaskBranch(t, r.pool, key, "a", claim.IssueBranch(key))
	seedTaskBranch(t, r.pool, key, "b", "legion/LEGION-209.b")
	seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 45,
		Branch: "legion/LEGION-209.b", HeadSHA: "head-b", Failing: []string{}})
	first := claim.Token(treeRoleToken(t, key, claim.RoleTester))
	second := walkSecondAgent(t, key, claim.RoleTester)
	seedRunClaim(t, r.pool, key, claim.RoleTester, 3, "idle", "", "session-tester-a")
	if _, err := r.pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', 'LEGION-208', 'LEGION-209', 'tester', 3, 'session-tester-b', '', 'idle', 0, 0, 0, 0)`, string(second)); err != nil {
		t.Fatalf("seed the second checking claim: %v", err)
	}
	for _, worker := range []struct {
		task  string
		token claim.Token
	}{{"a", first}, {"b", second}} {
		seedRunAt(t, r.pool, key, 3, record.StepPlace{Task: worker.task, Kind: record.PlaceStep, Place: 2},
			worker.token, record.RunEntry{Entry: 1}, r.clock.now, false)
	}
	taskMoves(t, r.pool, r.engine, key, "a", TriggerRetroCompleted, "")
	taskMoves(t, r.pool, r.engine, key, "b", TriggerRetroCompleted, "")
	mustSpend(t, "a's merge", r.apply("child-merge-a", intake.PullRequestMerged{
		Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-a", HeadSHA: retroHead(43), MergedAt: r.clock.now}))
	mark := lastOutboxID(t, r.pool)
	r.person(t, key, "done")
	check := productionCheck(t, r.pool, key)
	if check == nil || !check.Open() || check.Task != "a" || check.Number != 43 {
		t.Fatalf("production check after child close = %+v, want the open check of task a's merge", check)
	}
	secondClosed := false
	for _, row := range supervisesSince(t, r.pool, key, mark) {
		if row.Op != "issue_close" {
			continue
		}
		token, err := row.ClaimOf("legion", key)
		if err != nil {
			t.Fatal(err)
		}
		if token == first {
			t.Errorf("child close retired %s while it owns task a's open production check", first)
		}
		if token == second {
			secondClosed = true
		}
	}
	if !secondClosed {
		t.Errorf("child close did not retire %s, whose task has no production check", second)
	}
}

// A task's move into a merge GitHub already made of its own pull request runs no merger, whatever
// another task that merges by itself still awaits. Tasks a and b of LEGION-208 each merge by
// themselves and stand at their retro; a person merged a's #42 while a was at its retro, and b's
// #45 is open, so b, the last unfinished task in id order, is the task the issue's last merge
// names. a's retro completion moves a into its merge, which takes #42 there: a is done at its
// merge, its merge step counts no start, and its record names no agent (recordMadeMerge).
//
// The fault it catches is the start of a task's merge judged on the pull request of the issue's
// last merge (its control: startAgent reading phaseFinishedBy, b's open #45, under which the merger
// runs a's merge that GitHub made).
func TestAMoveIntoAMergeGitHubMadeRunsNoMergerBesideAnotherTaskThatMerges(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Retro)
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: retro},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskRunning, place: retro})
	seedTaskBranch(t, pool, key, "a", claim.IssueBranch(key))
	seedTaskBranch(t, pool, key, "b", "legion/LEGION-208.b")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(key), HeadSHA: "head", MergeSHA: "merge-a", MergedAt: stepClock, Failing: []string{}})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 45,
		Branch: "legion/LEGION-208.b", HeadSHA: "head-b", Failing: []string{}})

	taskMoves(t, pool, engine, key, "a", TriggerRetroCompleted, "")
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	tasks := tasksOf(t, pool, engine, key)
	assertTask(t, tasks, "a", record.TaskDone, merge)
	assertTask(t, tasks, "b", record.TaskRunning, retro)
	starts, err := startRows(t.Context(), pool)
	if err != nil {
		t.Fatalf("read the counts of starts: %v", err)
	}
	if count, ok := starts[key+" a merge 0"]; ok {
		t.Fatalf("a's merge, which GitHub made, counts starts %q, want none: no merger runs it", count)
	}
	var recorded bool
	for _, write := range stepWrites(t, pool, key) {
		if write.Task == "a" && write.Kind == merge.Kind {
			recorded = true
			if write.Agent != "" {
				t.Fatalf("a's merge, which GitHub made, has the record %+v, want one that names no agent", write)
			}
		}
	}
	if !recorded {
		t.Fatal("a's merge, which GitHub made, has no record, want the merge's record that names no agent")
	}
}

// A plan of a task with a pull request and a task with none, neither needed by the other, merges
// each by itself, and the issue's close is taken at whichever of the two ends last. Task a of
// LEGION-208 (implementer, pull request #42 on the issue's branch) and task o (acceptance:owner
// alone, so no pull request) each stand at their retro, and a moves into its merge first.
//
//   - o ends before #42 merges: o is done at its retro and nothing of the close happens while a
//     still merges, neither the status testing, a merge snapshot nor an entered wait, nor the read,
//     the publish or the notice of the wait. The merge of #42 then closes the issue on #42.
//   - #42 merges before o ends: the merge ends a alone, and o's end closes the issue on #42, whose
//     notice names #42 and does not say that nothing merges.
//
// Either way the read of the checks opens the check of #42, and register_plan takes the plan. The
// faults it catches: o's end taken as the issue's last merge whatever a still runs (its control:
// transition entering verifying on every move with no pull request, under which the first subtest
// finds the wait entered), and an end with no pull request that reads no merge of the run (its
// control: enterUnmerged keeping no merge, under which the second subtest finds no snapshot of #42).
func TestATaskWithNoPullRequestBesideATaskThatMergesClosesAtTheLastOfTheTwo(t *testing.T) {
	t.Parallel()
	given := plan.Plan{Tasks: []plan.Task{{ID: "a", Steps: []plan.Step{{Role: "implementer"}}}, {ID: "o", Steps: []plan.Step{{Role: "acceptance", Key: "owner"}}}}}
	if refusals := plan.Refusals(given, record.BuiltinDeployment); len(refusals) != 0 {
		t.Fatalf("register_plan refuses the plan of a and o: %+v", refusals)
	}
	const key = "LEGION-208"
	retro, merge := record.TaskPlace{Kind: record.PlaceRetro}, record.TaskPlace{Kind: record.PlaceMerge}
	merge42 := record.Merge{Repo: "sjawhar/legion", Number: 42, SHA: "merge-a"}
	type rig struct {
		pool   *pgxpool.Pool
		engine *Engine
		clock  *checkClock
		apply  func(string, intake.Fact) intake.Result
	}
	start := func(t *testing.T) rig {
		t.Helper()
		r := rig{pool: migratedPool(t), engine: returnEngine(), clock: &checkClock{now: stepClock}}
		r.engine.cfg.Clock, r.engine.cfg.ProductionCheckRole, r.engine.cfg.ProductionCheckBound = r.clock.Now, claim.RoleTester, checkBound
		root := stepRoot(t, r.pool, phase.Retro)
		seedTasks(t, r.pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: retro},
			planTask{id: "o", steps: []string{"acceptance:owner"}, agents: []claim.Agent{"owner"}, state: record.TaskRunning, place: retro})
		seedTaskBranch(t, r.pool, key, "a", claim.IssueBranch(key))
		seedTaskBranch(t, r.pool, key, "o", "legion/LEGION-208.o")
		r.apply = applyFacts(t, r.pool, r.engine)
		taskMoves(t, r.pool, r.engine, key, "a", TriggerRetroCompleted, "")
		assertTask(t, tasksOf(t, r.pool, r.engine, key), "a", record.TaskRunning, merge)
		return r
	}
	merges42 := func(t *testing.T, r rig) {
		t.Helper()
		r.clock.now = r.clock.now.Add(time.Minute)
		mustSpend(t, "the merge of #42", r.apply("merged-42", intake.PullRequestMerged{Repo: merge42.Repo, Number: merge42.Number, MergeSHA: merge42.SHA,
			HeadSHA: "head", MergedAt: r.clock.now}))
		assertTask(t, tasksOf(t, r.pool, r.engine, key), "a", record.TaskDone, merge)
	}
	oEnds := func(t *testing.T, r rig) {
		t.Helper()
		r.clock.now = r.clock.now.Add(time.Minute)
		taskMoves(t, r.pool, r.engine, key, "o", TriggerRetroCompleted, "")
		assertTask(t, tasksOf(t, r.pool, r.engine, key), "o", record.TaskDone, retro)
	}
	notEntered := func(t *testing.T, r rig, after string) {
		t.Helper()
		issue := storedIssue(t, r.pool, key)
		wait, err := storedWaitOf(issue)
		if err != nil {
			t.Fatal(err)
		}
		if issue.Status == "testing" || issue.Merge.Merged() || !wait.Entered.IsZero() {
			t.Fatalf("after %s %s holds status %s, merge snapshot %+v and a wait entered at %v, want none of them: a task of the issue still merges",
				after, key, issue.Status, issue.Merge, wait.Entered)
		}
		for _, kind := range []record.OutboxKind{record.OutboxKindCloseRead, record.OutboxKindCloseWaitPublish} {
			if rows := issueOutboxOf(t, r.pool, key, string(kind)); len(rows) != 0 {
				t.Fatalf("after %s %s queued %d %s row(s), want none: its close is not taken yet", after, key, len(rows), kind)
			}
		}
		if notices := noticesOf(t, r.pool, key, "close-waits"); len(notices) != 0 {
			t.Fatalf("after %s %s sent the close-waits notices %+v, want none", after, key, notices)
		}
	}
	closesOn42 := func(t *testing.T, r rig, after string) {
		t.Helper()
		closedDone(t, r.pool, key, after)
		if got := storedIssue(t, r.pool, key).Merge; got.Number != merge42.Number || got.SHA != merge42.SHA {
			t.Fatalf("after %s the merge snapshot of %s = %+v, want #42's merge %s", after, key, got, merge42.SHA)
		}
		notices := noticesOf(t, r.pool, key, "close-waits")
		if len(notices) != 1 || !strings.Contains(notices[0].Reason, "#42") || strings.Contains(notices[0].Reason, "nothing merges") {
			t.Fatalf("after %s the close-waits notices of %s = %+v, want one that names #42 and does not say that nothing merges", after, key, notices)
		}
		readTheChecks(t, r.pool, r.apply, key)
		if check := checkOfEachMerge(t, r.pool, key, "the read of the checks after "+after, merge42)[0]; !check.Open() || check.Task != "a" {
			t.Fatalf("after %s the check of #42 = %+v, want it open and recording task a", after, check)
		}
	}

	t.Run("o ends before a's merge", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		oEnds(t, r)
		assertTask(t, tasksOf(t, r.pool, r.engine, key), "a", record.TaskRunning, merge)
		stillOpen(t, r.pool, key, phase.Merging, "o's end, a's merge still to come")
		notEntered(t, r, "o's end")
		merges42(t, r)
		closesOn42(t, r, "the merge of #42, the issue's last")
	})
	t.Run("o ends after a's merge", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		merges42(t, r)
		stillOpen(t, r.pool, key, phase.Retro, "the merge of #42, o still to end")
		notEntered(t, r, "the merge of #42")
		oEnds(t, r)
		closesOn42(t, r, "o's end, the issue's last")
	})
}
