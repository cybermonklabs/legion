package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The bare restart a pause owes a root architect waits for the outbox's retry while the architect's own launch waits
// out the window after a refused claim write for its admission, as main's outbox made such a start wait
// (Machine.SpawnAdmissionWait). When the window's launch is refused again and leaves the architect queued with no
// launch pending, the retried restart is the start that brings it back.
func TestABareRootRestartWaitsWhileItsArchitectsLaunchWaitsForAdmission(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(context.Background(), pg.ClassSupervise)
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	const key = "LEGION-1"
	architect := mustClaimToken(t, key, claim.RoleArchitect)
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: key, Title: key, Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U"}
	held := supervise.Claim{Token: architect, Project: "legion", Tree: key, Issue: key, Role: claim.RoleArchitect,
		Generation: 1, ServingGeneration: 1, State: supervise.StateQueued, PluginContract: api.DaemonAPIVersion(),
		Session: "ses_architect", SessionFile: filepath.Join(t.TempDir(), "architect.jsonl")}
	seedWorkflowTreeIn(t, st, "legion", issue, held)
	holdSlot(t, pool, key)

	rt := fake.NewRuntime()
	clock := &heldClock{}
	clock.advance(0)
	sup := newSupervisor(ctx, st, "legion", "LEGION", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: fake.NewConns(), Store: st, Specs: outboxSpecs{}, Clock: clock, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		RefreshGate:    supervise.NewRefreshGate(0),
		Worker:         func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
	}
	t.Cleanup(sup.stop)
	stored, err := sup.LiveClaims(ctx)
	if err != nil {
		t.Fatalf("read the live claims: %v", err)
	}
	if _, err := sup.restore(ctx, stored); err != nil {
		t.Fatalf("restore the stored claims: %v", err)
	}
	machine, found := sup.Machine(architect)
	if !found {
		t.Fatalf("the supervisor holds no machine of %s", architect)
	}

	const refusal = "claims_refuse_the_architects_launch"
	refuse := func(on bool) {
		t.Helper()
		statement := fmt.Sprintf(`alter table claims drop constraint %s`, refusal)
		if on {
			statement = fmt.Sprintf(`alter table claims add constraint %s check (token <> '%s' or state <> 'launching')`,
				refusal, strings.ReplaceAll(string(architect), "'", "''"))
		}
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("set the refusal of the architect's launching write to %t: %v", on, err)
		}
	}
	refuse(true)
	_ = machine.Handle(ctx, supervise.RequestSpawn{Claim: architect})
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if c := machine.Claim(); c.State != supervise.StateQueued || len(launchesOf(rt, architect)) != 0 {
		t.Fatalf("fixture: the start whose launching write the store refused left the architect %s with %d launches, want it queued with none",
			c.State, len(launchesOf(rt, architect)))
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: architect}); err != nil {
		t.Fatalf("fixture: the start in the window after the refused write answered %v", err)
	}
	if c := machine.Claim(); c.State != supervise.StateLaunching || machine.SpawnAdmissionWait() == nil {
		t.Fatalf("fixture: the start in the window left the architect %s, want its launch waiting out the window for its admission", c.State)
	}

	owed, err := pause.OwedStartRow(store.Pause{ID: 7, Project: "legion", EndedAt: clock.Now()}, store.PauseLaunch{
		Claim: architect, Issue: key, Role: claim.RoleArchitect, Tree: key,
		Generation: issue.GenerationOf("start", claim.RoleArchitect), ClaimGeneration: held.Generation, Recorded: true})
	if err != nil {
		t.Fatalf("build the start the pause owes: %v", err)
	}
	var request record.SuperviseRequest
	if err := json.Unmarshal(owed.Payload, &request); err != nil {
		t.Fatalf("read the start the pause owes: %v", err)
	}
	if owed.Issue != key || !request.BareRootRestart(key) {
		t.Fatalf("fixture: the pause owes %+v on %s, want a bare restart of the root architect of %s", request, owed.Issue, key)
	}
	records := record.NewStore()
	built, err := record.NewOutboxRow(key, request, clock.Now())
	if err != nil {
		t.Fatalf("build the outbox row of the start the pause owes: %v", err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.EnqueueID(ctx, tx, built)
		return err
	}); err != nil {
		t.Fatalf("queue the start the pause owes: %v", err)
	}
	starts := startRowsInOrder(t, pool, key)
	if len(starts) != 1 {
		t.Fatalf("fixture: the outbox holds %d start rows of %s, want the one the pause owes", len(starts), key)
	}
	row := starts[0].row

	board := newLiveDispatch(t, "LEGION")
	board.show(key, "in_progress")
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: st,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), handlers: []intake.Handler{engine},
		dispatch:  dispatch.New(board.url, api.DaemonAPIVersion(), nil),
		githubAPI: newBranchGitHub(t, nil, branchExists).url,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + key}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(ctx, row); !wait.OnlyRoutine(err) {
		t.Fatalf("the bare restart of the architect whose launch waits for its admission answered %v, want a routine wait the outbox retries", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)

	clock.advance(2 * time.Second)
	clock.fireKind(supervise.TimerRelaunch)
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if c := machine.Claim(); c.State != supervise.StateQueued || len(launchesOf(rt, architect)) != 0 || clock.liveOfKind(supervise.TimerRelaunch) != 0 {
		t.Fatalf("fixture: the window's launch whose write the store refused again left the architect %s with %d launches and %d relaunches armed, want it queued with none",
			c.State, len(launchesOf(rt, architect)), clock.liveOfKind(supervise.TimerRelaunch))
	}

	refuse(false)
	clock.advance(2 * time.Second)
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("the retried bare restart of the queued architect answered %v, want it started", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if got := len(launchesOf(rt, architect)); got != 1 {
		t.Fatalf("the retried bare restart asked the runtime for %d launches of %s, want 1", got, architect)
	}
	if c := machine.Claim(); c.State == supervise.StateQueued || c.LastStartRow != row.ID {
		t.Fatalf("the retried bare restart left the architect %s with start row %d, want it brought back by row %d", c.State, c.LastStartRow, row.ID)
	}
}
