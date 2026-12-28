package daemon

import (
	"context"
	"net/http"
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
				Title: "child", Parent: rootKey, Rank: "B", HandedOver: true})
		}},
		{"the root's hand-over at its linger's expiry", true, func(apply func(string, intake.Fact)) {
			apply("handover:"+childKey, intake.Handover{Issue: childKey, Tree: rootKey, Generation: 1})
		}},
	}
	stops := []struct {
		name       string
		closeAsked bool
	}{
		{"with the close's end asked", true},
		{"with nothing asked, as after a restart", false},
	}
	for _, cc := range carries {
		for _, sc := range stops {
			t.Run(cc.name+"/"+sc.name, func(t *testing.T) {
				carriedChildStops(t, rootKey, childKey, cc.handOver, cc.carry, sc.closeAsked)
			})
		}
	}
}

func carriedChildStops(t *testing.T, rootKey, childKey string, handOver bool, carry func(apply func(id string, fact intake.Fact)), closeAsked bool) {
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
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "legion", quietLogger())
	var reads struct {
		sync.Mutex
		keys []string
	}
	admission.UseTaskReader(func(key string) {
		reads.Lock()
		defer reads.Unlock()
		reads.keys = append(reads.keys, key)
	})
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
	var starts int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
		and payload->>'role' = 'implementer' and payload->>'generation' = '2'`, childKey).Scan(&starts); err != nil || starts != 0 {
		t.Fatalf("the carry's promotion queued %d starts of the implementer at generation 2, %v; want none: the task workflow starts it once Dispatch confirms its custody", starts, err)
	}
	reads.Lock()
	asked := slices.Clone(reads.keys)
	reads.Unlock()
	if !slices.Contains(asked, childKey) {
		t.Fatalf("the carry's promotion asked for the task reads of %v; want one of %s, whose task workflow starts its implementer", asked, childKey)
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
	// The task workflow launches the implementer in its new tree: it takes the task, and once Dispatch confirms the launch
	// (task_launch.go:514-554) it starts the implementer, but never while the implementer's turn runs (:422-424).
	take, err := trees.ReserveTaskTake(ctx, childKey, carriedTask, 5)
	if err != nil {
		t.Fatalf("reserve the take of %s task %s: %v", childKey, carriedTask, err)
	}
	if err := trees.RecordTaskTake(ctx, take, carriedTaskAttempt); err != nil {
		t.Fatalf("record the take of %s task %s: %v", childKey, carriedTask, err)
	}
	dispatchTasks := &carriedTaskClient{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}, issue: childKey}
	tasks := &workflowRuntime{pool: trees.Pool(), bootStore: trees, dispatch: dispatchTasks, dispatchProject: "LEGION", projectID: "legion", outbox: runner}
	snapshot := dispatch.WorkflowSnapshot{Issue: childKey, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: carriedTaskAttempt, TaskKey: carriedTask, TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: carriedTask, Role: string(claim.RoleImplementer), Agent: string(claim.RoleImplementer)}, Current: true}}}
	slot := dispatch.WorkflowTaskSlot{Key: carriedTask, TeamRun: take.TeamRun, Attempt: carriedTaskAttempt, LaunchReady: true, ReadinessRevision: 6}
	launchTask := func(what string) {
		t.Helper()
		if err := tasks.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	// implementerCalls answers, in the runtime's call order, the launches of the implementer and the stops of its processes.
	implementerCalls := func() (launches, stops []int, calls []fake.Call) {
		calls = rt.Calls()
		for i, call := range calls {
			switch {
			case (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == implementer:
				launches = append(launches, i)
			case call.Method == "Stop" && call.Locator.Claim == implementer:
				stops = append(stops, i)
			}
		}
		return launches, stops, calls
	}
	launchTask("the task workflow's launch while the implementer's turn runs")
	if launches, _, calls := implementerCalls(); len(launches) != 1 || dispatchTasks.confirmations != 0 {
		t.Fatalf("while the implementer's turn runs in tree %s, Dispatch confirmed %d launches and the runtime launched the implementer at calls %v of %+v; want no confirmation and only the rig's first spawn",
			rootKey, dispatchTasks.confirmations, launches, calls)
	}

	endTurn(ctx, t, machine, implementer)
	if got := machine.Claim(); got.State == supervise.StateWorking || got.Locator == nil ||
		got.Session != "ses-implementer" || got.SessionFile != "/tmp/implementer.jsonl" {
		t.Fatalf("the implementer after its turn = %+v; want its turn ended and its process and session kept until a row ends it", got)
	}
	run("the carry's rows once the implementer has stopped")
	if spawns := launchesOf("Spawn", architect); len(spawns) != 1 || spawns[0].Spec.Tree != childKey {
		t.Fatalf("the architect's launches = %+v; want one, in tree %s", spawns, childKey)
	}
	// The one spawn is the rig's own launch of the implementer in the old tree, before the carry (launchedClaim).
	if resumes, spawns := launchesOf("Resume", implementer), launchesOf("Spawn", implementer); len(resumes) != 0 ||
		len(spawns) != 1 || spawns[0].Spec.Tree != rootKey || spawns[0].Spec.Generation != 1 {
		t.Fatalf("the implementer's launches = resumes %+v, spawns %+v; want only the rig's first spawn, in tree %s at generation 1: its task workflow launches it in tree %s",
			resumes, spawns, rootKey, childKey)
	}
	if got := machine.Claim(); got.State != supervise.StateQueued || got.Tree != rootKey ||
		got.Session != "ses-implementer" || got.SessionFile != "/tmp/implementer.jsonl" {
		t.Fatalf("the implementer after the old tree's suspend = %+v; want it suspended in tree %s with its session kept", got, rootKey)
	}
	launchTask("the task workflow's launch once the old tree's rows suspended the implementer")
	launches, stops, calls := implementerCalls()
	if len(launches) != 2 {
		t.Fatalf("the runtime launched the implementer at calls %v of %+v; want the rig's first spawn and exactly one launch by its task workflow",
			launches, calls)
	}
	if launched := calls[launches[1]]; launched.Method != "Resume" || launched.Spec.Tree != childKey || launched.Spec.ResumeSessionFile != "/tmp/implementer.jsonl" {
		t.Fatalf("the task workflow launched the implementer as %+v; want its session resumed in its new tree %s", launched, childKey)
	}
	if !slices.ContainsFunc(stops, func(i int) bool { return i > launches[0] && i < launches[1] }) {
		t.Fatalf("the runtime stopped the implementer's processes at calls %v and launched it in tree %s at call %d of %+v; want its process of tree %s stopped before that launch",
			stops, childKey, launches[1], calls, rootKey)
	}
}

const carriedTask, carriedTaskAttempt = "default", "6b7d1e52-3c4f-4a8b-9e21-7f0d5c3a9b14"

// carriedTaskClient is Dispatch confirming the launch of the carried child's task attempt.
type carriedTaskClient struct {
	taskConfirmationTestClient
	issue string
}

func (c *carriedTaskClient) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != c.issue || attempt != carriedTaskAttempt || number != 1 || binding.TeamRun != c.team ||
		binding.BindingID == "" || binding.ReadinessRevision != c.acceptedRevision {
		return report.Confirmation{}, &dispatch.Error{Status: http.StatusConflict}
	}
	c.confirmations++
	return report.Confirmation{Placement: &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: binding.Repository,
		PullRequest: binding.PullRequest, Revision: binding.Revision}}, nil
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
