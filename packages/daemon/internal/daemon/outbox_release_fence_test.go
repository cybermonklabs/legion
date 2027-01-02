package daemon

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const releaseFenceKey = "LEGION-1"

type releaseFenceRig struct {
	ctx       context.Context
	pool      *store.Pool
	st        *store.Store
	records   record.Store
	sup       *supervisor
	rt        *fake.Runtime
	runner    *outbox
	issue     record.Issue
	architect claim.Token
	rosterAsk atomic.Int32
}

func runningReleaseFenceRoot() record.Issue {
	return record.Issue{Key: releaseFenceKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: releaseFenceKey, Title: releaseFenceKey, Phase: phase.Planning, Generation: 1,
		Status: "in_progress", HandedOver: true, Rank: "U"}
}

func newReleaseFenceRig(t *testing.T, issue record.Issue, authority treelifecycle.Authority) *releaseFenceRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	ctx := pg.Worker(context.Background(), pg.ClassSupervise)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
		return err
	}); err != nil {
		t.Fatalf("record %s: %v", issue.Key, err)
	}
	if _, err := st.OpenTreeLifecycle(context.Background(), "legion", issue.Key, authority); err != nil {
		t.Fatalf("open the lifecycle of %s under %s: %v", issue.Key, authority, err)
	}
	holdSlot(t, pool, issue.Key)
	return &releaseFenceRig{ctx: ctx, pool: pool, st: st, records: records, issue: issue,
		architect: mustClaimToken(t, issue.Key, claim.RoleArchitect)}
}

func (r *releaseFenceRig) releasedArchitect(t *testing.T) supervise.Claim {
	t.Helper()
	return supervise.Claim{Token: r.architect, Project: "legion", Tree: r.issue.Tree, Issue: r.issue.Key, Role: claim.RoleArchitect,
		Generation: 1, ServingGeneration: 1, State: supervise.StateQueued, PluginContract: api.DaemonAPIVersion(),
		ProjectReleaseStopped: true, Session: "ses_architect", SessionFile: filepath.Join(t.TempDir(), "architect.jsonl")}
}

func (r *releaseFenceRig) boot(t *testing.T, taskClaim func(context.Context, claim.Token) (bool, error), claims ...supervise.Claim) {
	t.Helper()
	for _, c := range claims {
		if _, err := r.st.AdmitClaim(context.Background(), c); err != nil {
			t.Fatalf("store %s: %v", c.Token, err)
		}
	}
	r.rt = fake.NewRuntime()
	clock := &heldClock{}
	clock.advance(0)
	r.sup = newSupervisor(r.ctx, r.st, "legion", "LEGION", t.TempDir(), quietLogger())
	r.sup.deps = supervise.Deps{
		Runtime: r.rt, Conns: fake.NewConns(), Store: r.st, Specs: outboxSpecs{}, Clock: clock, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		RefreshGate:    supervise.NewRefreshGate(0),
		Worker:         func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
		TaskClaim:      taskClaim,
		TaskStartDue: func(c supervise.Claim, _ func()) {
			if c.Token == r.architect {
				r.rosterAsk.Add(1)
			}
		},
	}
	t.Cleanup(r.sup.stop)
	stored, err := r.sup.LiveClaims(r.ctx)
	if err != nil {
		t.Fatalf("read the live claims: %v", err)
	}
	if _, err := r.sup.restore(r.ctx, stored); err != nil {
		t.Fatalf("restore the stored claims: %v", err)
	}
	board := newLiveDispatch(t, "LEGION")
	board.show(r.issue.Key, r.issue.Status)
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	r.runner = &outbox{log: quietLogger(), pool: r.pool, dispatchProject: "LEGION", records: r.records, supervisor: r.sup, trees: r.st,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), handlers: []intake.Handler{engine},
		dispatch:  dispatch.New(board.url, api.DaemonAPIVersion(), nil),
		githubAPI: newBranchGitHub(t, nil, branchExists).url,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + r.issue.Key}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
}

func (r *releaseFenceRig) enqueueRestart(t *testing.T, releaseGeneration uint64) record.OutboxRow {
	t.Helper()
	request := record.ReleaseRestart(r.issue.Key, r.issue.Tree, claim.RoleArchitect, "", r.issue.GenerationOf("start", claim.RoleArchitect),
		releaseGeneration)
	if !request.BareRootRestart(r.issue.Key) || request.ReleaseGeneration != releaseGeneration {
		t.Fatalf("fixture: the release restart is %+v, want a bare restart of the root architect of %s that binds release generation %d",
			request, r.issue.Key, releaseGeneration)
	}
	row, err := record.NewOutboxRow(r.issue.Key, request, time.Now())
	if err != nil {
		t.Fatalf("build the outbox row of the release restart: %v", err)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row.ID, err = r.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("queue the release restart: %v", err)
	}
	return row
}

func (r *releaseFenceRig) stored(t *testing.T) (supervise.Claim, bool) {
	t.Helper()
	c, found, err := r.st.ReadClaim(r.ctx, r.architect)
	if err != nil {
		t.Fatalf("read the stored claim of %s: %v", r.architect, err)
	}
	return c, found
}

func (r *releaseFenceRig) settle(t *testing.T) {
	t.Helper()
	if machine, found := r.sup.Machine(r.architect); found {
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	}
}

// A release restart of a root architect whose claim this daemon does not supervise starts nothing: it creates no
// claim and launches no process, since the stopped process it names was never this daemon's.
func TestAReleaseRestartOfAClaimThisDaemonDoesNotSuperviseStartsNothing(t *testing.T) {
	t.Parallel()
	r := newReleaseFenceRig(t, runningReleaseFenceRoot(), treelifecycle.AuthorityWorkflow)
	r.boot(t, nil)
	if _, found := r.sup.Machine(r.architect); found {
		t.Fatalf("fixture: the supervisor holds a machine of %s before the restart", r.architect)
	}
	row := r.enqueueRestart(t, 1)

	if err := r.runner.execute(r.ctx, row); err != nil {
		t.Fatalf("the release restart of an unsupervised claim answered %v, want it finished without acting", err)
	}
	r.settle(t)
	if _, found := r.sup.Machine(r.architect); found {
		t.Fatalf("the release restart of an unsupervised claim made the supervisor hold a machine of %s, want none", r.architect)
	}
	if stored, found := r.stored(t); found {
		t.Fatalf("the release restart of an unsupervised claim stored %+v, want no claim of %s", stored, r.architect)
	}
	if got := len(launchesOf(r.rt, r.architect)); got != 0 {
		t.Fatalf("the release restart of an unsupervised claim asked the runtime for %d launches of %s, want none", got, r.architect)
	}
}

// A release restart starts the stopped root architect only while the architect's tree runs in the workflow. Where the
// tree no longer runs (an operator holds it, or its root waits in the queue for a slot again), the restart starts
// nothing and leaves the claim as the release stopped it; the launch gate does not read whether the tree runs.
func TestAReleaseRestartStartsNothingWhenItsArchitectsTreeNoLongerRuns(t *testing.T) {
	t.Parallel()
	queued := runningReleaseFenceRoot()
	queued.Phase, queued.Status = phase.Admitted, "todo"
	for _, tc := range []struct {
		name      string
		issue     record.Issue
		authority treelifecycle.Authority
		launches  int
	}{
		{name: "the tree runs", issue: runningReleaseFenceRoot(), authority: treelifecycle.AuthorityWorkflow, launches: 1},
		{name: "an operator holds the tree", issue: runningReleaseFenceRoot(), authority: treelifecycle.AuthorityOperator},
		{name: "the root waits in the queue again", issue: queued, authority: treelifecycle.AuthorityWorkflow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newReleaseFenceRig(t, tc.issue, tc.authority)
			released := r.releasedArchitect(t)
			r.boot(t, nil, released)
			before, found := r.stored(t)
			if !found || !before.ProjectReleased() || before.ReleaseGeneration() != released.Generation {
				t.Fatalf("fixture: the stored claim is %+v (found %t), want the architect the release stopped at generation %d",
					before, found, released.Generation)
			}
			row := r.enqueueRestart(t, released.Generation)

			if err := r.runner.execute(r.ctx, row); err != nil {
				t.Fatalf("the release restart answered %v, want no error", err)
			}
			r.settle(t)
			if got := len(launchesOf(r.rt, r.architect)); got != tc.launches {
				t.Fatalf("the release restart asked the runtime for %d launches of %s, want %d", got, r.architect, tc.launches)
			}
			if tc.launches != 0 {
				return
			}
			after, _ := r.stored(t)
			if !after.ProjectReleased() || after.Generation != before.Generation || after.LastStartRow != before.LastStartRow {
				t.Fatalf("the release restart of an architect whose tree no longer runs left %+v, want it as the release stopped it at generation %d with start row %d",
					after, before.Generation, before.LastStartRow)
			}
		})
	}
}

// A release restart carries no word of a wait. The outbox keeps the start of a wait's word while a person's stop holds
// its claim (holdsWaitWord), and it checks that again after the stop fence only on a start that is not a release
// restart: a release restart records its start in the release fence instead. So the outbox refuses a release restart
// that carries a word, and the same start with no release generation is an ordinary start, which the hold reaches.
func TestAReleaseRestartCarriesNoWordOfAWait(t *testing.T) {
	t.Parallel()
	issue := runningReleaseFenceRoot()
	request := record.ReleaseRestart(issue.Key, issue.Tree, claim.RoleArchitect, "", issue.GenerationOf("start", claim.RoleArchitect), 1)
	request.WaitID = "wait-9"
	if row, err := record.NewOutboxRow(issue.Key, request, time.Now()); err == nil {
		t.Fatalf("the outbox took a release restart that carries the word of wait %s: %+v, want it refused", request.WaitID, row)
	}
	request.ReleaseGeneration = 0
	row, err := record.NewOutboxRow(issue.Key, request, time.Now())
	if err != nil {
		t.Fatalf("the premise: the start of the word of wait %s with no release generation is a row the outbox takes: %v", request.WaitID, err)
	}
	start, starts, err := (&outbox{}).fenceReleaseStart(context.Background(), row.ID, issue, request, nil, true)
	if err != nil || !starts || start != nil {
		t.Fatalf("the start of the word of wait %s is a release start %+v (it starts: %t, %v), want an ordinary start that the hold of a waited word reaches",
			request.WaitID, start, starts, err)
	}
}

// A release restart that native task custody refuses records no start row of its own, so a person's stop from before
// the restart still holds after it: the restart hands the claim to the task roster, and no later start that the stop
// should refuse finds the stop lifted.
func TestAReleaseRestartThatNativeCustodyRefusesKeepsAPersonsStop(t *testing.T) {
	t.Parallel()
	r := newReleaseFenceRig(t, runningReleaseFenceRoot(), treelifecycle.AuthorityWorkflow)
	var lastStart, stop int64
	if err := r.pool.QueryRow(r.ctx, `select min(id), max(id) from (select nextval(pg_get_serial_sequence('outbox', 'id')) as id
		from generate_series(1, 2)) taken`).Scan(&lastStart, &stop); err != nil {
		t.Fatalf("take the outbox rows of the architect's last start and of the person's stop: %v", err)
	}
	released := r.releasedArchitect(t)
	released.LastStartRow, released.StoppedStartRow = lastStart, stop
	r.boot(t, func(_ context.Context, token claim.Token) (bool, error) { return token == r.architect, nil }, released)
	before, found := r.stored(t)
	if !found || !before.ProjectReleased() || !before.StopHolds() || before.LastStartRow != lastStart || before.StoppedStartRow != stop {
		t.Fatalf("fixture: the stored claim is %+v (found %t), want the released architect at start row %d with a person's stop at %d holding",
			before, found, lastStart, stop)
	}
	row := r.enqueueRestart(t, released.Generation)
	if row.ID <= stop {
		t.Fatalf("fixture: the release restart is row %d, want it written after the stop at %d", row.ID, stop)
	}

	if err := r.runner.execute(r.ctx, row); err != nil {
		t.Fatalf("the release restart native custody refuses answered %v, want it handed to the task roster", err)
	}
	r.settle(t)
	if got := r.rosterAsk.Load(); got != 1 {
		t.Fatalf("the release restart asked the task roster %d times, want once: native custody holds the architect", got)
	}
	if got := len(launchesOf(r.rt, r.architect)); got != 0 {
		t.Fatalf("the release restart native custody refuses asked the runtime for %d launches of %s, want none", got, r.architect)
	}
	after, _ := r.stored(t)
	if !after.ProjectReleased() || after.LastStartRow != lastStart || after.StoppedStartRow != stop || !after.StopHolds() {
		t.Fatalf("the release restart native custody refused left the stored claim at start row %d with stop %d holding: %t, want start row %d with the stop at %d holding",
			after.LastStartRow, after.StoppedStartRow, after.StopHolds(), lastStart, stop)
	}
	if machine, found := r.sup.Machine(r.architect); found {
		if held := machine.Claim(); held.LastStartRow != lastStart || !held.StopHolds() {
			t.Fatalf("the release restart native custody refused left the machine's claim at start row %d with the stop holding: %t, want start row %d with the stop at %d holding",
				held.LastStartRow, held.StopHolds(), lastStart, stop)
		}
	}
}
