package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestACarriedChildsRoleStillInATurnStopsBeforeItsNewTreeLaunches(t *testing.T) {
	t.Parallel()
	const rootKey, childKey = "LEGION-207", "LEGION-208"
	carries := []struct {
		name     string
		handOver bool
		carry    func(apply func(id string, fact intake.Fact))
	}{
		{"a person's label on the child", false, func(apply func(string, intake.Fact)) {
			apply("person-labels-the-child", intake.DispatchIssue{Key: childKey, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo",
				StatusChanged: true, Title: "child", Parent: rootKey, Rank: "B", HandedOver: true})
		}},
		{"the root's hand-over at its linger's expiry", true, func(apply func(string, intake.Fact)) {
			apply("handover:"+childKey, intake.Handover{Issue: childKey, Tree: rootKey, Generation: 1, Seq: 2, TodoMoveSeq: 2})
		}},
	}
	stops := []struct {
		name       string
		closeAsked bool
	}{
		{"with the close's end asked", true},
		{"with nothing asked, as after a restart", false},
	}
	reaches := []struct {
		name  string
		reach carryReach
	}{
		{"carried before the task launch", carriedBeforeTheLaunch},
		{"carried at the launch's reservation while the old process runs", carriedAtTheReservationWhileItRuns},
		{"carried at the launch's reservation once the old process stopped", carriedAtTheReservationOnceStopped},
	}
	for _, cc := range carries {
		for _, sc := range stops {
			for _, rc := range reaches {
				t.Run(cc.name+"/"+sc.name+"/"+rc.name, func(t *testing.T) {
					carriedChildStops(t, rootKey, childKey, cc.handOver, cc.carry, sc.closeAsked, rc.reach)
				})
			}
		}
	}
}

type carryReach int

const (
	carriedBeforeTheLaunch carryReach = iota
	carriedAtTheReservationWhileItRuns
	carriedAtTheReservationOnceStopped
)

func carriedChildStops(t *testing.T, rootKey, childKey string, handOver bool, carry func(apply func(id string, fact intake.Fact)), closeAsked bool, reach carryReach) {
	const stopTimeout, linger = 7 * time.Second, time.Hour
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	start := time.Now().UTC().Truncate(time.Second)
	until := start.Add(linger)
	if handOver {
		until = start
	}
	parent := rootKey
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		seed := func(issue record.Issue) error {
			_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
			return err
		}
		puts := []error{
			seed(record.Issue{Key: rootKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: rootKey, Project: "LEGION", Title: "root", Phase: phase.Done,
				Generation: 1, Status: "done", Rank: "A", LingerUntil: &until, LastDispatchSeq: 1}),
			seed(record.Issue{Key: childKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: rootKey, Project: "LEGION", Title: "child", Parent: &parent,
				Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1}),
		}
		if handOver {
			puts = append(puts, records.PutHandover(ctx, tx, record.Handover{Issue: childKey, Tree: rootKey, Generation: 1}))
		}
		for _, put := range puts {
			if put != nil {
				return put
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the finished root and its child: %v", err)
	}
	trees := outboxTreeStore(t, pool, rootKey)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	machineClock := &heldClock{at: start}
	sup.deps.Clock, sup.deps.Timeouts.Stop, sup.deps.Store = machineClock, stopTimeout, trees
	sup.deps.TaskClaim, sup.deps.TaskProcessHeld = trees.HasTaskClaim, trees.TaskProcessHeld
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "legion", quietLogger())
	clock := start
	runner := &outbox{
		dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, trees: trees,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		githubAPI: newBranchGitHub(t, nil, branchExists).url, notices: &outboxPublisher{},
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: childKey, Status: "todo", HandedOver: true, Labels: []string{"legion"}}},
		handlers: []intake.Handler{engine, admission}, now: func() time.Time { return clock },
		log: quietLogger(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + childKey}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}
	run := func(what string) {
		t.Helper()
		for range 3 {
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			clock = clock.Add(5 * time.Minute)
		}
	}

	implementer := launchedClaim(t, sup, rootKey, childKey, claim.RoleImplementer)
	machine, _ := sup.Machine(implementer)
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: implementer}); err != nil {
		t.Fatalf("the implementer's turn: %v", err)
	}
	if closeAsked {
		enqueueOutbox(t, pool, records, mustOutboxRow(t, childKey, record.SuperviseRequest{Op: "end_session", Tree: rootKey,
			Role: claim.RoleImplementer, Generation: 1, Reason: "the tree of LEGION-207 lingers"}, clock))
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the close's suspend: %v", err)
		}
		if got := machine.Claim(); got.State != supervise.StateWorking {
			t.Fatalf("the implementer after the close's suspend = %s; want it still working: the end cuts off no turn", got.State)
		}
	}

	var mu sync.Mutex
	reads := map[string]int{}
	admission.UseTaskReader(func(key string) {
		mu.Lock()
		defer mu.Unlock()
		reads[key]++
	})
	carry(func(id string, fact intake.Fact) {
		t.Helper()
		applyFact(t, pool, "dispatch", id, fact, engine, admission)
	})
	var carried *record.Issue
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		carried, err = records.Issue(ctx, tx, childKey)
		return err
	}); err != nil || carried == nil || carried.Tree != childKey || carried.Generation != 2 || carried.Phase != phase.Implementing {
		t.Fatalf("the carried child = %+v, %v; want its own tree at generation 2 in implementing", carried, err)
	}
	var state, tree string
	if err := pool.QueryRow(ctx, `select state, tree from claims where token = $1`, string(implementer)).Scan(&state, &tree); err != nil ||
		state != string(supervise.StateWorking) || tree != rootKey {
		t.Fatalf("the implementer's stored claim at the carry = %s in %s, %v; want working in %s", state, tree, err, rootKey)
	}
	startsAtTwo := func() (int, error) {
		var starts int
		err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
		and payload->>'role' = 'implementer' and payload->>'generation' = '2'`, childKey).Scan(&starts)
		return starts, err
	}
	mu.Lock()
	asked := reads[childKey]
	mu.Unlock()
	if starts, err := startsAtTwo(); err != nil || asked == 0 || starts != 0 {
		t.Fatalf("the carry asked for %d reads of the carried child's tasks and queued %d starts of the implementer at generation 2, %v; want a read and no start: the read of its tasks starts its worker", asked, starts, err)
	}
	var slots int
	if err := pool.QueryRow(ctx, `select count(*) from slots where issue = $1`, childKey).Scan(&slots); err != nil || slots != 1 {
		t.Fatalf("the carried child holds %d admission slots after the carry, %v; want the one its task launches under", slots, err)
	}
	w, board := nativeTaskRuntime(t, trees, records, sup)
	read := takeFromTheTaskRead(t, ctx, w, board, *carried, dispatch.WorkflowTask{ID: "implement", Role: string(claim.RoleImplementer), Agent: string(claim.RoleImplementer)})
	if reach == carriedBeforeTheLaunch {
		if launch, launched := read.launch(); launched || len(rt.CallsOf("Resume")) != 0 {
			t.Fatalf("the task launch while the implementer's turn runs in tree %s = %+v (found %t) with resumes %+v; want no launch reserved and no process started",
				rootKey, launch, launched, rt.CallsOf("Resume"))
		}
		read.owesARead("while the implementer's turn runs in tree " + rootKey)
	}

	run("the carry's rows while the implementer's turn runs")
	wantStops := 1
	if closeAsked {
		wantStops = 2
	}
	rows, err := pool.Query(ctx, `select last_error from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'end_session'
		and payload->>'tree' = $2 and payload->>'role' = 'implementer' order by id`, childKey, rootKey)
	if err != nil {
		t.Fatalf("read the old tree's suspend rows: %v", err)
	}
	waited, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the old tree's suspend rows: %v", err)
	}
	want := "end_session of tree " + rootKey + ", which " + childKey + " has left for tree " + childKey + ", waits for " +
		string(implementer) + ":working in tree " + rootKey + " to stop"
	if len(waited) != wantStops {
		t.Fatalf("the old tree's suspend rows of the implementer last waited on %q; want %d, each waiting on %q", waited, wantStops, want)
	}
	for _, lastError := range waited {
		if !strings.Contains(lastError, want) {
			t.Fatalf("an old tree's suspend row of the implementer, of the earlier generation, last waited on %q; want it waiting on the implementer still running in tree %s (%q)",
				lastError, rootKey, want)
		}
	}
	architect := mustClaimToken(t, childKey, claim.RoleArchitect)
	launchesOf := func(method string, token claim.Token) []fake.Call {
		var of []fake.Call
		for _, call := range rt.CallsOf(method) {
			if call.Spec.Claim == token {
				of = append(of, call)
			}
		}
		return of
	}
	if spawns := launchesOf("Spawn", architect); len(spawns) != 0 {
		t.Fatalf("the new tree's architect launched %d times while the implementer still ran its turn in tree %s; want none", len(spawns), rootKey)
	}
	if got := machine.Claim(); got.State != supervise.StateWorking || got.Tree != rootKey {
		t.Fatalf("the implementer while its turn runs = %s in tree %s; want working in %s", got.State, got.Tree, rootKey)
	}

	endTurn(ctx, t, machine, implementer)
	if got := machine.Claim(); got.State == supervise.StateWorking || got.Locator == nil ||
		got.Session != "ses-implementer" || got.SessionFile != "/tmp/implementer.jsonl" {
		t.Fatalf("the implementer after its turn = %+v; want its turn ended and its process and session kept until a row ends it", got)
	}
	switch reach {
	case carriedBeforeTheLaunch:
		if launch, launched := read.reload(); launched || len(launchesOf("Resume", implementer)) != 0 {
			t.Fatalf("the owed read once the turn ended, while the implementer's process still runs in tree %s, launched %+v (found %t) with resumes %+v; want no launch reserved and nothing started",
				rootKey, launch, launched, launchesOf("Resume", implementer))
		}
		read.owesARead("once the turn ended, while the implementer's process still runs in tree " + rootKey)
	case carriedAtTheReservationWhileItRuns:
		treeAtTheReservation(t, pool, childKey, rootKey)
		if launch, launched := read.launch(); !launched || launch.ProcessGeneration != 0 || launch.Session != "" || len(launchesOf("Resume", implementer)) != 0 {
			t.Fatalf("the task launch the carry's tree met at its reservation, while the implementer's process still runs in tree %s = %+v (found %t) with resumes %+v; want its reservation bound to nothing and nothing started",
				rootKey, launch, launched, launchesOf("Resume", implementer))
		}
		read.owesARead("by the carry's tree at its reservation, while the implementer's process still runs in tree " + rootKey)
	}
	run("the carry's rows once the implementer has stopped")
	if spawns := launchesOf("Spawn", architect); len(spawns) != 1 || spawns[0].Spec.Tree != childKey {
		t.Fatalf("the architect's launches = %+v; want one, in tree %s", spawns, childKey)
	}
	if got := machine.Claim(); !got.RunsNothing() || len(launchesOf("Resume", implementer)) != 0 {
		t.Fatalf("the implementer once the old tree's end ran = %+v with resumes %+v; want it stopped and not yet relaunched: its relaunch is the task launch's",
			got, launchesOf("Resume", implementer))
	}
	next := read.reload
	if reach == carriedAtTheReservationOnceStopped {
		treeAtTheReservation(t, pool, childKey, rootKey)
		next = read.launch
	}
	launch, launched := next()
	resumes := launchesOf("Resume", implementer)
	if !launched || launch.Claim != implementer || len(resumes) != 1 || resumes[0].Spec.Tree != childKey || resumes[0].Spec.ResumeSessionFile != "/tmp/implementer.jsonl" {
		t.Fatalf("the task launch once the implementer stopped = %+v (found %t) with resumes %+v; want its session resumed once, in tree %s", launch, launched, resumes, childKey)
	}
	relaunched := machine.Claim()
	if relaunched.Tree != childKey {
		t.Fatalf("the implementer's claim names tree %s, want %s", relaunched.Tree, childKey)
	}
	ends := func() int {
		var n int
		for _, call := range rt.CallsOf("Stop") {
			if call.Locator.Claim == implementer {
				n++
			}
		}
		for _, call := range rt.CallsOf("Release") {
			if call.Released.Claim == implementer {
				n++
			}
		}
		return n
	}
	ended := ends()
	const late = "an end of the old tree that reaches the outbox after the relaunch"
	enqueueOutbox(t, pool, records, mustOutboxRow(t, childKey, record.SuperviseRequest{Op: "end_session", Tree: rootKey,
		Role: claim.RoleImplementer, Generation: 1, Reason: late, CutsTurn: true, Release: true}, clock))
	run("the old tree's late end")
	var left int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and payload->>'reason' = $2`, childKey, late).Scan(&left); err != nil || left != 0 {
		t.Fatalf("the old tree's late end left %d rows, %v; want it run", left, err)
	}
	if got := machine.Claim(); ends() != ended || got.RunsNothing() || got.Generation != relaunched.Generation || got.Tree != childKey ||
		len(launchesOf("Resume", implementer)) != 1 {
		t.Fatalf("the implementer after the old tree's late end = %+v with %d stops and releases and %d resumes since its relaunch; want its one relaunched process in tree %s kept",
			got, ends()-ended, len(launchesOf("Resume", implementer))-1, childKey)
	}
}

func TestAnEndFromTheOldTreeReleasesTheCarriedProcess(t *testing.T) {
	t.Parallel()
	const oldTree, key = "LEGION-207", "LEGION-208"
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Planning, Generation: 2, Status: "todo", Rank: "V"})
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token := launchedClaim(t, sup, oldTree, key, claim.RoleImplementer)
	runner := &outbox{pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, oldTree),
		project: "legion", log: quietLogger(), now: time.Now}
	payload := record.SuperviseRequest{Op: "end_session", Tree: oldTree, Role: claim.RoleImplementer, Generation: 1,
		Reason: "the stop queued before the tree changed", CutsTurn: true, Release: true}
	row := mustOutboxRow(t, key, payload, time.Now())
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("an end for %s in its old tree: %v", token, err)
	}
	stops, releases := rt.CallsOf("Stop"), rt.CallsOf("Release")
	if len(stops) != 0 || len(releases) != 1 || releases[0].Released.Claim != token {
		t.Fatalf("runtime calls for carried %s: Stop=%v Release=%v, want a single Release of that claim", token, stops, releases)
	}
}

func TestAStartOfAnIssueInItsOwnTreeWaitsOnNoSiblingsLaunch(t *testing.T) {
	t.Parallel()
	sup, fakeRuntime := newOutboxSupervisor(t, "legion", t.TempDir())
	rt := newStallingRuntime(t, fakeRuntime, false)
	sup.deps.Runtime = rt
	architect := architectClaim(t, sup, "LEGION-1", supervise.StateQueued)
	machine, _ := sup.Machine(architect)
	rt.stalling.Store(true)
	go func() { _ = machine.Handle(context.Background(), supervise.RequestSpawn{Claim: architect}) }()
	select {
	case <-rt.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the architect's launch never reached the runtime")
	}
	runner := &outbox{log: quietLogger(), supervisor: sup, project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	checked := make(chan error, 1)
	go func() {
		checked <- runner.stopElsewhere(context.Background(), record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1"})
	}()
	select {
	case err := <-checked:
		if err != nil {
			t.Fatalf("the check before a start of LEGION-1 in its own tree = %v, want nothing to wait for", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the check before a start waited on its architect's launch in the runtime")
	}
}

type nativeTaskBoard struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	mu     sync.Mutex
	grants []dispatch.TaskGrant
}

func (b *nativeTaskBoard) TakeTask(_ context.Context, issue, task string, take dispatch.TaskTake) (dispatch.TaskGrant, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if take.RequestID == "" || take.TeamRun == "" {
		return dispatch.TaskGrant{}, fmt.Errorf("a take of %s task %s names no request or team: %+v", issue, task, take)
	}
	grant := dispatch.TaskGrant{Task: task, TeamRun: take.TeamRun, Attempt: fmt.Sprintf("6f0c2b1e-4a7d-4c3e-8b9f-%012d", len(b.grants)+1)}
	b.grants = append(b.grants, grant)
	return grant, nil
}

func (b *nativeTaskBoard) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if binding.BindingID == "" || binding.TeamRun == "" {
		return report.Confirmation{}, fmt.Errorf("a confirmation of %s attempt %s launch %d names no binding or team: %+v", issue, attempt, number, binding)
	}
	return report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: &report.Placement{Workspace: "issue", PlaceKey: issue}}, nil
}

func (b *nativeTaskBoard) taken() []dispatch.TaskGrant {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.grants)
}

func nativeTaskRuntime(t *testing.T, st *store.Store, records record.Store, sup *supervisor) (*workflowRuntime, *nativeTaskBoard) {
	t.Helper()
	board := &nativeTaskBoard{}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, records: records, dispatch: board, dispatchProject: "LEGION", projectID: "legion",
		outbox: &outbox{supervisor: sup}, log: quietLogger()}
	queue, err := newTaskIssueQueue(w, nil, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatalf("make the task issue queue: %v", err)
	}
	queue.life, queue.ready = t.Context(), make(chan struct{})
	w.taskIssues = queue
	return w, board
}

func taskReadSnapshot(issue record.Issue, task dispatch.WorkflowTask) dispatch.WorkflowSnapshot {
	snapshot := dispatch.WorkflowSnapshot{Issue: issue.Key, Project: "LEGION", Revision: issue.LastDispatchSeq, Status: issue.Status,
		Open: true, Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true},
		Plan:  &dispatch.WorkflowPlan{ID: "plan-" + issue.Key, Tasks: []dispatch.WorkflowTask{task}},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: task.ID, Key: task.ID, Role: task.Role, Ready: true, ReadinessRevision: issue.LastDispatchSeq}}}
	if parent := intake.ParentKey(issue.Parent); parent != "" {
		snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: parent, TaskKey: "default/" + issue.Key}
	}
	return snapshot
}

type taskRead struct {
	t        *testing.T
	ctx      context.Context
	w        *workflowRuntime
	snapshot dispatch.WorkflowSnapshot
	task     dispatch.WorkflowTask
	grant    dispatch.TaskGrant
}

func takeFromTheTaskRead(t *testing.T, ctx context.Context, w *workflowRuntime, board *nativeTaskBoard, issue record.Issue, task dispatch.WorkflowTask) *taskRead {
	t.Helper()
	snapshot := taskReadSnapshot(issue, task)
	granted := len(board.taken())
	if err := w.applyTaskSnapshot(ctx, snapshot, nil, nil); err != nil {
		t.Fatalf("apply the read of %s's tasks with task %s ready: %v", issue.Key, task.ID, err)
	}
	if _, soon := w.taskIssues.soon.Load(issue.Key); soon {
		t.Fatalf("the read of %s's tasks with task %s ready asked for a read of the issue after %s, which the fixture's task issue queue cannot run",
			issue.Key, task.ID, formerAgentRetry)
	}
	grants := board.taken()
	if len(grants) != granted+1 || grants[granted].Task != task.ID {
		t.Fatalf("the read of %s (%q) with task %s ready took %+v, want that task taken once", issue.Key, issue.Status, task.ID, grants[granted:])
	}
	return &taskRead{t: t, ctx: ctx, w: w, snapshot: snapshot, task: task, grant: grants[granted]}
}

func (r *taskRead) launch() (store.SavedTaskLaunch, bool) {
	r.t.Helper()
	r.snapshot.Revision++
	return r.reload()
}

func (r *taskRead) reload() (store.SavedTaskLaunch, bool) {
	r.t.Helper()
	r.snapshot.Tasks = []dispatch.WorkflowTaskSlot{{ID: r.task.ID, Key: r.task.ID, Role: r.task.Role, TeamRun: r.grant.TeamRun,
		Attempt: r.grant.Attempt, LaunchReady: true, ReadinessRevision: r.snapshot.Revision}}
	r.snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: r.grant.Attempt, TaskKey: r.task.ID, TeamRun: r.grant.TeamRun, Current: true, Definition: r.task}}
	if err := r.w.applyTaskSnapshot(r.ctx, r.snapshot, nil, nil); err != nil {
		r.t.Fatalf("apply the read of %s's tasks at revision %d with attempt %s of task %s ready to launch: %v", r.snapshot.Issue, r.snapshot.Revision, r.grant.Attempt, r.task.ID, err)
	}
	if _, soon := r.w.taskIssues.soon.Load(r.snapshot.Issue); soon {
		r.t.Fatalf("the read of %s's tasks at revision %d asked for a read of the issue after %s, which the fixture's task issue queue cannot run",
			r.snapshot.Issue, r.snapshot.Revision, formerAgentRetry)
	}
	launch, found, err := r.w.bootStore.LatestTaskLaunch(r.ctx, r.snapshot.Issue, r.task.ID, r.grant.Attempt)
	if err != nil {
		r.t.Fatalf("read the launch of %s attempt %s: %v", r.snapshot.Issue, r.grant.Attempt, err)
	}
	return launch, found
}

func (r *taskRead) owesARead(held string) {
	r.t.Helper()
	q := r.w.taskIssues
	q.mu.Lock()
	revision, owed := q.retryReads[r.snapshot.Issue]
	delete(q.retryReads, r.snapshot.Issue)
	q.mu.Unlock()
	if !owed || revision != r.snapshot.Revision {
		r.t.Fatalf("the task launch held %s owes a read of %s at revision %d (owed %t); want one at revision %d, the read that held it",
			held, r.snapshot.Issue, revision, owed, r.snapshot.Revision)
	}
}

func treeAtTheReservation(t *testing.T, pool *store.Pool, issue, former string) {
	t.Helper()
	for _, statement := range []string{
		fmt.Sprintf(`update issues set tree = '%s' where key = '%s'`, former, issue),
		fmt.Sprintf(`create function tree_at_the_reservation() returns trigger language plpgsql as $$
			begin update issues set tree = '%[1]s' where key = '%[1]s' and tree <> '%[1]s'; return null; end $$`, issue),
		`create trigger tree_at_the_reservation after insert on task_agent_launches for each row execute function tree_at_the_reservation()`,
	} {
		if _, err := pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("hold %s in tree %s until its task launch reserves its row: %v", issue, former, err)
		}
	}
}
