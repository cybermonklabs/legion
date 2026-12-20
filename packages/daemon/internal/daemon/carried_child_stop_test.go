package daemon

import (
	"context"
	"errors"
	"strings"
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

// A finished root's leave suspends every member of its tree, and the suspension of a role in a
// turn is held for that turn's end. A child a person carries into a tree of its own before that
// turn ends (admission's orphan carry: the child shown todo, labelled and with no parent) moves to
// a new generation, which the leave's suspend row serves an earlier one of; the row still holds the
// role's suspension while the role runs in the old tree (stopInLeftTree), waiting until it stops.
// The new tree's starts stop that role too: they hold its suspension, as the daemon and keeping its
// session, and launch nothing of the new tree while it runs in the old one. They do so with the
// leave's hold still in memory, and with nothing held, as after a restart that forgot it. The hold
// is bounded as an operator's is, at the stop timeout after the first stop of the carried role.
// Once the turn ends, or that bound ends a turn that never does, the new tree's architect launches
// and the role resumes its session in the new tree.
func TestACarriedChildsRoleStillInATurnStopsBeforeItsNewTreeLaunches(t *testing.T) {
	t.Parallel()
	const rootKey, childKey = "LEGION-207", "LEGION-208"
	// A person takes the child's parent off and hands it to Legion.
	carry := func(apply func(string, intake.Fact)) {
		apply("person-labels-the-child", intake.DispatchIssue{Key: childKey, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo",
			Title: "child", Rank: "B", HandedOver: true, PersonActor: "a-person"})
	}
	for _, sc := range []struct {
		name string
		// leaveHeld is whether the leave's suspension is held in memory when the child is carried.
		leaveHeld bool
		// end is how the role's turn in the old tree ends.
		end turnEnd
	}{
		{"with the leave's suspension held", true, turnEnds},
		{"with nothing held, as after a restart", false, turnEnds},
		{"with the leave's suspension held and a turn that never ends", true, stopTimesOut},
		{"with nothing held and a turn that never ends", false, stopTimesOut},
		{"with the leave's suspension held and the operator stopping a hung turn", true, operatorStops},
	} {
		t.Run(sc.name, func(t *testing.T) {
			carriedChildStops(t, rootKey, childKey, carry, sc.leaveHeld, sc.end)
		})
	}
}

// turnEnd is how a carried role's turn in its old tree ends in carriedChildStops.
type turnEnd string

const (
	// turnEnds is the turn's own end.
	turnEnds turnEnd = "turn"
	// stopTimesOut is a turn that never ends, stopped at the stop timeout after the carry's first
	// stop of the role.
	stopTimesOut turnEnd = "timeout"
	// operatorStops is a hung turn the operator suspends, stopped at the stop timeout from then.
	operatorStops turnEnd = "operator"
)

// carriedChildStops runs one case of TestACarriedChildsRoleStillInATurnStopsBeforeItsNewTreeLaunches:
// carry moves the child, through admission, into a tree of its own, leaveHeld holds the root's
// leave's suspension in memory first, and end says how the role's turn in the old tree ends.
func carriedChildStops(t *testing.T, rootKey, childKey string, carry func(apply func(id string, fact intake.Fact)), leaveHeld bool, end turnEnd) {
	// stopTimeout is the machines' stop timeout, a wait no other timer of the test is armed for, so
	// firing it fires only the held suspension's.
	const stopTimeout = 7 * time.Second
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	start := time.Now().UTC()
	parent := rootKey
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		seed := func(issue record.Issue) error {
			_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
			return err
		}
		for _, issue := range []record.Issue{
			{Key: rootKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: rootKey, Project: "LEGION", Title: "root", Phase: phase.Done,
				Generation: 1, Status: "done", Rank: "A", LastDispatchSeq: 1},
			{Key: childKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: rootKey, Project: "LEGION", Title: "child", Parent: &parent,
				Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1},
		} {
			if err := seed(issue); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the finished root and its child: %v", err)
	}
	// The claims live in the daemon's real store, as in production, so admission's promotion reads
	// the implementer's stored claim as it stands: working, in the old tree.
	trees := outboxTreeStore(t, pool, rootKey)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	machineClock := &heldClock{at: start}
	sup.deps.Clock, sup.deps.Timeouts.Stop, sup.deps.Store = machineClock, stopTimeout, trees
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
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
	// ranAt is the outbox's time at each pass of run. The carry's stop of the role (stopCarried)
	// names its deadline at the stop timeout after the outbox's time of the pass that first asks it.
	var ranAt []time.Time
	run := func(what string) {
		t.Helper()
		for range 3 {
			ranAt = append(ranAt, clock)
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			clock = clock.Add(5 * time.Minute)
		}
	}
	// fireStopDeadline fires every deadline armed at the stop timeout after a pass of run, and
	// answers how many it fired.
	fireStopDeadline := func() int {
		fired := 0
		for _, at := range ranAt {
			fired += machineClock.fireAt(at.Add(stopTimeout))
		}
		return fired
	}

	// The child's implementer works in its old tree, in a turn when the root's leave suspends it.
	implementer := launchedClaim(t, sup, rootKey, childKey, claim.RoleImplementer)
	machine, _ := sup.Machine(implementer)
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: implementer}); err != nil {
		t.Fatalf("the implementer's turn: %v", err)
	}
	if leaveHeld {
		enqueueOutbox(t, pool, records, mustOutboxRow(t, childKey, record.SuperviseRequest{Op: "suspend", Tree: rootKey,
			Role: claim.RoleImplementer, Generation: 1, Reason: "the tree of " + rootKey + " left the workflow"}, clock))
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the leave's suspend: %v", err)
		}
		if got := machine.Claim(); got.State != supervise.StateWorking || !got.SuspensionHeld {
			t.Fatalf("the implementer after the leave's suspend = %s, held %t; want working with the suspension held", got.State, got.SuspensionHeld)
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
	// Promotion read the implementer's stored claim working in the old tree, and still queued its
	// start in the new one: that claim was started by the old tree, not by this run.
	var state, tree string
	if err := pool.QueryRow(ctx, `select state, tree from claims where token = $1`, string(implementer)).Scan(&state, &tree); err != nil ||
		state != string(supervise.StateWorking) || tree != rootKey {
		t.Fatalf("the implementer's stored claim at the carry = %s in %s, %v; want working in %s", state, tree, err, rootKey)
	}
	// Promotion queues the phase worker's start as one row, which carries the task and waits for
	// the issue's admission slot (workflow.StartOrOwe), beside a task-less row for each of the
	// member's other roles that holds a claim row (admit's startMidPhaseMembers). One start of
	// the phase's own role means one row carrying a task.
	var starts int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
		and payload->>'role' = 'implementer' and payload->>'generation' = '2' and coalesce(payload->>'task', '') <> ''`, childKey).Scan(&starts); err != nil || starts != 1 {
		t.Fatalf("the carry's promotion queued %d starts of the implementer at generation 2, %v; want one", starts, err)
	}

	run("the carry's rows while the implementer's turn runs")
	// Every suspend of the old tree for the implementer waits on it while its turn runs there: the
	// leave's own row, where the leave held its suspension first, and the one the carry queued for
	// the claim it left standing in the old tree (workflow.Engine.StopLeftTree).
	wantStops := 1
	if leaveHeld {
		wantStops = 2
	}
	rows, err := pool.Query(ctx, `select last_error from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'suspend'
		and payload->>'tree' = $2 and payload->>'role' = 'implementer' order by id`, childKey, rootKey)
	if err != nil {
		t.Fatalf("read the old tree's suspend rows: %v", err)
	}
	waited, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the old tree's suspend rows: %v", err)
	}
	want := "suspend of tree " + rootKey + ", which " + childKey + " has left for tree " + childKey + ", waits for " +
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
	if got := machine.Claim(); got.State != supervise.StateWorking || !got.SuspensionHeld || got.SuspensionHeldBy != supervise.SuspendedByDaemon || got.Tree != rootKey {
		t.Fatalf("the implementer while its turn runs = %s in tree %s, held %t by %q; want working in %s with the daemon's suspension held",
			got.State, got.Tree, got.SuspensionHeld, got.SuspensionHeldBy, rootKey)
	}

	wantBy := supervise.SuspendedByDaemon
	switch end {
	case stopTimesOut:
		if fired := fireStopDeadline(); fired != 1 {
			t.Fatalf("fired %d deadlines at the stop timeout after the carry's first stop, want the held suspension's one", fired)
		}
	case operatorStops:
		wantBy = supervise.SuspendedByOperator
		if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: implementer, By: supervise.SuspendedByOperator,
			Reason: "the turn hangs in the old tree"}); !errors.Is(err, supervise.ErrSuspendHeld) {
			t.Fatalf("the operator's suspend of the hung turn = %v, want it held for the turn", err)
		}
		if fired := machineClock.fire(stopTimeout); fired != 1 {
			t.Fatalf("fired %d stop timeouts after the operator's suspend, want the held suspension's one", fired)
		}
	default:
		endTurn(ctx, t, machine, implementer)
	}
	if got := machine.Claim(); got.State != supervise.StateSuspended || got.SuspendedBy != wantBy ||
		got.Session != "ses-implementer" || got.SessionFile != "/tmp/implementer.jsonl" {
		t.Fatalf("the implementer after its turn = %+v; want suspended by %q with its session kept", got, wantBy)
	}
	if end == turnEnds {
		if fired := fireStopDeadline(); fired != 0 {
			t.Fatalf("the held suspension's deadline fired %d times after the suspension ran; want it stopped with the hold", fired)
		}
	}
	// The work the old generation did — its pushed branch, its handoff, a completion refused as
	// a stale generation — is the resumed session's own: the start that resumes it delivers
	// its phase's resume task at the new generation.
	var task string
	if err := pool.QueryRow(ctx, `select payload->>'task' from outbox where kind = 'supervise' and issue = $1
				and payload->>'op' = 'start' and payload->>'role' = 'implementer' and (payload->>'generation')::int = 2
				and coalesce(payload->>'task', '') <> ''`, childKey).Scan(&task); err != nil {
		t.Fatalf("read the implementer's start at generation 2: %v", err)
	}
	if want := resumeTaskOf(t, pool, engine, childKey); !strings.Contains(task, want) {
		t.Fatalf("the implementer's start task = %q, want it to say %q", task, want)
	}
	run("the carry's rows once the implementer has stopped")
	if spawns := launchesOf("Spawn", architect); len(spawns) != 1 || spawns[0].Spec.Tree != childKey {
		t.Fatalf("the architect's launches = %+v; want one, in tree %s", spawns, childKey)
	}
	if end == operatorStops {
		// The operator's suspension holds the claim, so its start waits for the operator; the claim
		// is re-pointed to its new tree while it waits, so the operator's resume relaunches it there.
		if got := machine.Claim(); got.Tree != childKey || got.State != supervise.StateSuspended || len(launchesOf("Resume", implementer)) != 0 {
			t.Fatalf("the operator-held implementer while its start waits = %s in tree %s, resumed %d times; want suspended, re-pointed to %s and not resumed",
				got.State, got.Tree, len(launchesOf("Resume", implementer)), childKey)
		}
		if err := machine.Handle(ctx, supervise.RequestResume{Claim: implementer, By: supervise.SuspendedByOperator}); err != nil {
			t.Fatalf("the operator's resume: %v", err)
		}
	}
	resumes := launchesOf("Resume", implementer)
	if len(resumes) != 1 || resumes[0].Spec.Tree != childKey || resumes[0].Spec.ResumeSessionFile != "/tmp/implementer.jsonl" {
		t.Fatalf("the implementer's resumes = %+v; want its session resumed once, in tree %s", resumes, childKey)
	}
	if got := machine.Claim(); got.Tree != childKey {
		t.Fatalf("the implementer's claim names tree %s, want %s", got.Tree, childKey)
	}
}

// A start whose issue's claims all name its own tree waits on none of them: the outbox runs one row
// at a time, and a machine holds its lock through the runtime call its decision makes, so reading a
// sibling claim that way would hold every row behind it for as long as a Sandbox relaunch waits on
// the cluster. The check before a start reads each claim's view, which only Retree changes, and
// goes on while the issue's architect launches.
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
