package daemon

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, dbgLogger(t), workflowtest.Core)
	admission := admit.New(records, engine, 2, "legion", dbgLogger(t))
	var readsMu sync.Mutex
	var reads []string
	admission.UseTaskReader(func(key string) { readsMu.Lock(); reads = append(reads, key); readsMu.Unlock() })
	clock := start
	runner := &outbox{
		dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, trees: trees,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		githubAPI: newBranchGitHub(t, nil, branchExists).url, notices: &outboxPublisher{},
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: childKey, Status: "todo", HandedOver: true, Labels: []string{"legion"}}},
		handlers: []intake.Handler{engine, admission}, now: func() time.Time { return clock },
		log: dbgLogger(t),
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
			dbgRows(t, pool, what)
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
	dbgRows(t, pool, "after the carry")
	readsMu.Lock()
	t.Logf("DBG task reads after the carry: %v", reads)
	readsMu.Unlock()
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
		and payload->>'role' = 'implementer' and payload->>'generation' = '2' and coalesce(payload->>'task', '') <> ''`, childKey).Scan(&starts); err != nil || starts != 1 {
		t.Logf("DBG the carry's promotion queued %d starts of the implementer at generation 2, %v; want one", starts, err)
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
	var task string
	if err := pool.QueryRow(ctx, `select payload->>'task' from outbox where kind = 'supervise' and issue = $1
				and payload->>'op' = 'start' and payload->>'role' = 'implementer' and (payload->>'generation')::int = 2
				and coalesce(payload->>'task', '') <> ''`, childKey).Scan(&task); err != nil {
		t.Logf("DBG read the implementer's start at generation 2: %v", err)
	}
	for _, c := range rt.Calls() {
		t.Logf("DBG runtime call %s claim=%s tree=%s resume=%q", c.Method, c.Spec.Claim, c.Spec.Tree, c.Spec.ResumeSessionFile)
	}
	if task != "" {
		if want := resumeTaskOf(t, pool, engine, childKey); !implementerStartHolds(task, want, claim.IssueBranch(childKey)) {
			t.Fatalf("the implementer's start task = %q, want %q with the implementer's branch preparation", task, want)
		}
	}
	run("the carry's rows once the implementer has stopped")
	if spawns := launchesOf("Spawn", architect); len(spawns) != 1 || spawns[0].Spec.Tree != childKey {
		t.Fatalf("the architect's launches = %+v; want one, in tree %s", spawns, childKey)
	}
	resumes := launchesOf("Resume", implementer)
	if len(resumes) != 1 || resumes[0].Spec.Tree != childKey || resumes[0].Spec.ResumeSessionFile != "/tmp/implementer.jsonl" {
		t.Fatalf("the implementer's resumes = %+v; want its session resumed once, in tree %s", resumes, childKey)
	}
	if got := machine.Claim(); got.Tree != childKey {
		t.Fatalf("the implementer's claim names tree %s, want %s", got.Tree, childKey)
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

type dbgWriter struct {
	t    *testing.T
	mu   *sync.Mutex
	done *bool
}

func (w dbgWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !*w.done {
		w.t.Log("DBGLOG " + strings.TrimSpace(string(p)))
	}
	return len(p), nil
}

func dbgLogger(t *testing.T) *slog.Logger {
	mu, done := &sync.Mutex{}, new(bool)
	t.Cleanup(func() { mu.Lock(); *done = true; mu.Unlock() })
	return slog.New(slog.NewTextHandler(dbgWriter{t: t, mu: mu, done: done}, nil))
}

func dbgRows(t *testing.T, pool *store.Pool, label string) {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `select id, kind, issue, coalesce(payload->>'op',''), coalesce(payload->>'role',''), coalesce(payload->>'generation',''),
		coalesce(payload->>'tree',''), length(coalesce(payload->>'task','')), attempts, last_error from outbox order by id`)
	if err != nil {
		t.Logf("DBG %s: outbox: %v", label, err)
		return
	}
	for rows.Next() {
		var id int64
		var kind, issue, op, role, gen, tree, lastError string
		var task, attempts int
		if err := rows.Scan(&id, &kind, &issue, &op, &role, &gen, &tree, &task, &attempts, &lastError); err != nil {
			t.Logf("DBG %s: scan: %v", label, err)
			break
		}
		t.Logf("DBG %s: outbox %d %s %s op=%s role=%s gen=%s tree=%s task=%d attempts=%d err=%q", label, id, kind, issue, op, role, gen, tree, task, attempts, lastError)
	}
	rows.Close()
	claims, err := pool.Query(ctx, `select token, state, tree, issue, generation from claims order by token`)
	if err != nil {
		t.Logf("DBG %s: claims: %v", label, err)
		return
	}
	for claims.Next() {
		var token, state, tree, issue string
		var generation int64
		if err := claims.Scan(&token, &state, &tree, &issue, &generation); err != nil {
			t.Logf("DBG %s: claim scan: %v", label, err)
			break
		}
		t.Logf("DBG %s: claim %s %s tree=%s issue=%s gen=%d", label, token, state, tree, issue, generation)
	}
	claims.Close()
}
