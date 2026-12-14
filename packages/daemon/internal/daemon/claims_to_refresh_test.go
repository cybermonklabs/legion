package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// previousRun is what a previous daemon of cfg's project left: issue records, the admission slots
// of the roots that ran, the claims on them, and outbox rows. Every claim is bound to its tree's
// open lifecycle under the workflow's authority, as the workflow's starts bind theirs.
type previousRun struct {
	issues []record.Issue
	slots  []string
	claims []supervise.Claim
	rows   []record.OutboxRow
}

func putPreviousRun(t *testing.T, cfg config.Config, run previousRun) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	records := record.NewStore()
	now := time.Now().UTC()
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		// A slot's index is unique across every project's slots, so this run's take indices above
		// any the shared database already holds.
		taken, err := records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		base := 0
		for _, slot := range taken {
			base = max(base, slot.Index+1)
		}
		// Each issue stands at its phase on the rows the daemon computes it from (seedIssueAt).
		for _, issue := range run.issues {
			if _, err := seedIssueAt(ctx, tx, records, issue, issue.Phase); err != nil {
				return err
			}
		}
		for i, key := range run.slots {
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: base + i, AdmittedAt: now}); err != nil {
				return err
			}
		}
		for _, row := range run.rows {
			if err := records.Enqueue(ctx, tx, row); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record the previous run's issues: %v", err)
	}
	for _, c := range run.claims {
		if _, err := st.OpenTreeLifecycle(ctx, c.Project, c.Tree, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the tree of %s: %v", c.Token, err)
		}
		if _, err := st.AdmitClaim(ctx, c); err != nil {
			t.Fatalf("put %s: %v", c.Token, err)
		}
		if c.Pending != nil {
			if err := st.PutDelivery(ctx, c.Token, *c.Pending); err != nil {
				t.Fatalf("put the task %s kept: %v", c.Token, err)
			}
		}
	}
}

// previousClaim is the claim role held on issue of tree when the previous daemon stopped.
func previousClaim(t *testing.T, cfg config.Config, tree, issue string, role claim.Role, state supervise.ClaimState) supervise.Claim {
	t.Helper()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	return supervise.Claim{
		Token: token, Project: project, Tree: tree, Issue: issue, Role: role, Generation: 1, State: state,
		Session: "ses_" + string(token), SessionFile: "/sessions/" + string(token) + ".jsonl",
	}
}

// runningRoot is a root admitted at generation 1 and working phase p, showing the status that
// phase shows (workflow.PhaseStatus): what the daemon that ran it recorded, and what the boot's
// correction of a status that is not its phase's leaves alone.
func runningRoot(key string, p phase.Phase) record.Issue {
	return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key, Project: projectOf(key), Title: key, Phase: p, Generation: 1, Status: workflow.PhaseStatus(p), Rank: "m", HandedOver: true}
}

// projectOf is the Dispatch project key an issue key names.
func projectOf(key string) string {
	for i := len(key) - 1; i >= 0; i-- {
		if key[i] == '-' {
			return key[:i]
		}
	}
	return key
}

// bootState is the state document a booted daemon serves, decoded as JSON, so the test reads the
// wire rather than the Go type that writes it.
func bootState(t *testing.T, d *daemon) map[string]json.RawMessage {
	t.Helper()
	status, body := d.request(http.MethodGet, "/legion/v1/state", nil, false)
	if status != http.StatusOK {
		t.Fatalf("GET the state = %d; body %s", status, body)
	}
	var state map[string]json.RawMessage
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	return state
}

// refreshCountSource is a source over cfg's project reading st, for a daemon process that began at
// started, with the one rule the claims do not carry: a claim of role reviewer is a role whose
// launch installs no plugin, which is what a Claude Code role under Kubernetes is to the daemon's
// own source (noPluginInstall). Nothing else of the source matters to the count.
func refreshCountSource(t *testing.T, cfg config.Config, st *store.Store, started time.Time) *source {
	t.Helper()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	return &source{
		store: st, records: record.NewStore(), project: cfg.Project, projectToken: project,
		runtime: "tmux", admissionCap: cfg.AdmissionCap, startedAt: time.Now(), started: started,
		deployment: func([]sandbox.CacheStatus) capabilities.Deployment { return capabilities.Deployment{} },
		reports:    func() map[claim.Token]capabilities.Report { return nil },
		noPluginInstall: func(_ context.Context, _ pgx.Tx, c supervise.Claim) (bool, error) {
			return c.Role == claim.RoleReviewer, nil
		},
	}
}

// refreshCountState is the state refreshCountSource answers through a snapshot of its own.
func refreshCountState(t *testing.T, cfg config.Config, st *store.Store, view *source) api.State {
	t.Helper()
	ctx := context.Background()
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the state snapshot: %v", err)
	}
	defer tx.Rollback(ctx)
	state, _, err := view.State(ctx, tx)
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	return state
}

// `GET /legion/v1/state` says how many claims the stale-plugin lane still has to relaunch onto
// this daemon's plugin, and the set it counts is the one the lane's own pass posts
// (refreshStalePlugins, claimsToRefresh): a stale claim — a recorded session, a process that holds
// a capability, a recorded contract that is not this daemon's, no pod update round and a launch
// that installs a plugin — that the lane relaunches without a task. That is the project
// controller, and a claim in a turn that began before this daemon process started or that carries
// a confirmed task (supervise.RelaunchesWithoutATask).
//
// Each claim the count leaves out is here for a reason of its own, because the lane leaves it
// out for a reason of its own: an idle, ready or registered claim moves to the current plugin
// when its next task relaunches it, so the lane has no relaunch of it to do; a turn begun after
// the start with no confirmed task runs on the old plugin and leaves the claim idle on it. The
// rest are each in a turn begun before the start, so the one reason named is the one that leaves
// it out: a claim already at this contract has nothing to refresh; a suspended one has no process
// to replace, and the one its next launch starts speaks this contract by itself; a claim in a pod
// round is passed over by the pass, which leaves it to the replacement that round is carrying; a
// claim whose launch installs no plugin can never be refreshed by a relaunch at all; and a claim
// with no recorded session has no process the lane could read a contract from.
//
// A claim in a plugin round is counted, because the pass posts it: the boot's own de-round pass
// has taken such a claim out of that round a moment before, and one machine's inbox is FIFO, so
// the relaunch is the lane's work and a count that left it out would hide that work at the one
// boot it exists to be read over (endPluginRounds, staleForTheLane).
//
// The count is read a second time with every claim brought onto this contract, because 0 is the
// answer an operator reads a drained wave by and a count that can only rise says nothing.
func TestTheStateCountsTheClaimsTheStalePluginLaneHasLeftToRefresh(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	stale := api.DaemonAPIVersion() - 1
	started := time.Now()
	before, after := started.Add(-time.Hour), started.Add(time.Minute)
	inTurn := func(start time.Time) func(*supervise.Claim) {
		return func(c *supervise.Claim) { c.LastTurnStart = start }
	}
	and := func(shapes ...func(*supervise.Claim)) func(*supervise.Claim) {
		return func(c *supervise.Claim) {
			for _, shape := range shapes {
				shape(c)
			}
		}
	}
	confirmed := func(c *supervise.Claim) {
		c.Pending = &supervise.Delivery{ID: "outbox:1", Task: "implement the plan", Generation: c.Generation,
			QueuedAt: after, DeliveredAt: after, ConfirmedAt: after}
	}

	type seeded struct {
		issue   string
		role    claim.Role
		state   supervise.ClaimState
		shape   func(*supervise.Claim)
		counted bool
	}
	seeds := []seeded{
		{issue: cfg.Project + "-1", role: claim.RoleImplementer, state: supervise.StateIdle},
		{issue: cfg.Project + "-2", role: claim.RoleImplementer, state: supervise.StateReady},
		{issue: cfg.Project + "-3", role: claim.RoleImplementer, state: supervise.StateWorking, counted: true, shape: inTurn(before)},
		{issue: cfg.Project + "-4", role: claim.RoleImplementer, state: supervise.StateRegistered},
		{issue: cfg.Project + "-5", role: claim.RoleImplementer, state: supervise.StateWorking,
			shape: and(inTurn(before), func(c *supervise.Claim) { c.PluginContract = api.DaemonAPIVersion() })},
		{issue: cfg.Project + "-6", role: claim.RoleImplementer, state: supervise.StateSuspended, shape: inTurn(before)},
		{issue: cfg.Project + "-7", role: claim.RoleImplementer, state: supervise.StateWorking, counted: true,
			shape: and(inTurn(before), func(c *supervise.Claim) {
				c.UpdateRound = supervise.PluginRoundPrefix + strconv.Itoa(api.DaemonAPIVersion())
			})},
		{issue: cfg.Project + "-8", role: claim.RoleImplementer, state: supervise.StateWorking,
			shape: and(inTurn(before), func(c *supervise.Claim) {
				c.UpdateRound = supervise.PodRound("6f1c0c2a-1d1e-4a44-9d2c-0b7c1f3a9e55")
			})},
		{issue: cfg.Project + "-9", role: claim.RoleReviewer, state: supervise.StateWorking, shape: inTurn(before)},
		{issue: cfg.Project + "-10", role: claim.RoleImplementer, state: supervise.StateWorking,
			shape: and(inTurn(before), func(c *supervise.Claim) { c.Session = "" })},
		{issue: cfg.Project + "-11", role: claim.RoleImplementer, state: supervise.StateWorking, shape: inTurn(after)},
		{issue: cfg.Project + "-12", role: claim.RoleImplementer, state: supervise.StateWorking, counted: true,
			shape: and(inTurn(after), confirmed)},
	}

	run := previousRun{}
	want := 0
	for _, seed := range seeds {
		c := previousClaim(t, cfg, seed.issue, seed.issue, seed.role, seed.state)
		c.PluginContract = stale
		if seed.shape != nil {
			seed.shape(&c)
		}
		run.issues = append(run.issues, runningRoot(seed.issue, phase.Implementing))
		run.claims = append(run.claims, c)
		if seed.counted {
			want++
		}
	}
	// The project controller, idle: the lane relaunches it at once in every state that holds a
	// process, so it is counted with no turn at all.
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	run.claims = append(run.claims, supervise.Claim{
		Token: claim.ControllerToken(project), Project: project, Role: claim.RoleController, Generation: 1,
		State: supervise.StateIdle, Session: "ses_controller", SessionFile: "/sessions/controller.jsonl", PluginContract: stale,
	})
	want++
	if want == 0 || want == len(run.claims) {
		t.Fatalf("the seeds count %d of %d claims; this test proves nothing", want, len(run.claims))
	}
	putPreviousRun(t, cfg, run)

	ctx := context.Background()
	st, err := store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	view := refreshCountSource(t, cfg, st, started)

	if got := refreshCountState(t, cfg, st, view).ClaimsToRefresh; got != want {
		t.Fatalf("claimsToRefresh = %d, want %d: the claims the lane's own pass would post", got, want)
	}

	// Every claim relaunched onto this daemon's plugin: the lane has nothing left, and the count
	// says so rather than going quiet.
	for _, c := range run.claims {
		c.PluginContract = api.DaemonAPIVersion()
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatalf("bring %s onto this daemon's contract: %v", c.Token, err)
		}
	}
	if got := refreshCountState(t, cfg, st, view).ClaimsToRefresh; got != 0 {
		t.Fatalf("claimsToRefresh = %d once every claim records this contract, want 0", got)
	}
}

// Under Kubernetes the state's count asks, of a stale claim of a role that is none of Legion's,
// whether its launch installs a plugin, and that reads the plan of the claim's issue. The count
// runs inside the state's snapshot under a context that marks the connection the snapshot holds,
// as every API route's does, so the pool refuses that caller a connection of its own
// (store.ErrNestedAcquire). The deployment's prober runs on Claude Code. The plan of the first
// issue defines no prober, so its stale claim is one no install moves and the count leaves it
// out. The plan of the second defines a prober of its own, which runs on Oh My Pi, so an install
// moves its stale claim and the count names it. Only a read of the plan through the snapshot
// itself answers both (stateNoPluginInstall): a read refused or failed answers neither, so the
// count of 1 is what a read that left the snapshot cannot give.
func TestTheStateCountReadsAClaimsPlanThroughItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.Runtime.Name = "kubernetes"
	cfg.Roles = []config.Role{{Name: "prober", Type: "testing", GitHubApp: config.RoleAppReview}}
	cfg.WorkerBackends = map[claim.Role]runtime.Backend{"prober": runtime.BackendClaude}
	deployed, planned := cfg.Project+"-1", cfg.Project+"-2"
	started := time.Now()
	var claims []supervise.Claim
	for _, issue := range []string{deployed, planned} {
		c := previousClaim(t, cfg, issue, issue, "prober", supervise.StateWorking)
		c.PluginContract, c.LastTurnStart = api.DaemonAPIVersion()-1, started.Add(-time.Hour)
		claims = append(claims, c)
	}
	putPreviousRun(t, cfg, previousRun{
		issues: []record.Issue{runningRoot(deployed, phase.Implementing), runningRoot(planned, phase.Implementing)},
		claims: claims,
	})

	ctx := store.WithTransactionTracking(context.Background())
	st, err := store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	putPlanRole(t, st, planned, record.PlanRole{Role: "prober", Type: "testing", Model: "prober-model", Prompt: "# Prober\n\nProbe the change."})
	view := refreshCountSource(t, cfg, st, started)
	view.noPluginInstall = stateNoPluginInstall(cfg)
	var state api.State
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		state, _, err = view.State(ctx, tx)
		return err
	}); err != nil {
		t.Fatalf("State: %v", err)
	}
	if state.ClaimsToRefresh != 1 {
		t.Fatalf("claimsToRefresh = %d, want 1: the prober of %s is the deployment's on Claude Code, which no install moves, and the prober of %s is its plan's on Oh My Pi, which an install moves",
			state.ClaimsToRefresh, deployed, planned)
	}
}

// putPlanRole records version 1 of the plan of issue, at its generation 1, as defining role and
// no task: what a plan read of the role finds (record.Store.PlanRoleOf).
func putPlanRole(t *testing.T, st *store.Store, issue string, role record.PlanRole) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	role.Issue, role.Generation, role.PlanVersion = issue, 1, 1
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: issue, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: mustClaimToken(t, issue, claim.RoleArchitect), GivenAt: time.Now().UTC()}
		if err := records.PutPlan(ctx, tx, v, nil, nil); err != nil {
			return err
		}
		return records.PutPlanRoles(ctx, tx, issue, 1, 1, []record.PlanRole{role})
	}); err != nil {
		t.Fatalf("record the plan of %s defining %s: %v", issue, role.Role, err)
	}
}

// A read of a claim's plan that the server fails inside the state's snapshot ends the state's read
// with that read's own error. The server's error has already ended the snapshot's transaction, so
// a count that took the failure for an answer would go on to the next read of the snapshot, which
// fails with "current transaction is aborted" and names nothing of the cause. The plan's table is
// renamed away in a database of the test's own, so the read fails at the server as a store fault
// does, through the daemon's own reader (stateNoPluginInstall).
//
// The control is the state's count taking a failed read as an answer that no install moves the
// claim (stateNoPluginInstall), run by hand. The state's read then ends on the project's pause,
// with the aborted transaction's error (25P02) in place of the plan read's (42P01).
func TestAFailedPlanReadEndsTheStatesReadWithItsOwnError(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.Runtime.Name = "kubernetes"
	cfg.Roles = []config.Role{{Name: "prober", Type: "testing", GitHubApp: config.RoleAppReview}}
	cfg.WorkerBackends = map[claim.Role]runtime.Backend{"prober": runtime.BackendClaude}
	issue := cfg.Project + "-1"
	started := time.Now()
	c := previousClaim(t, cfg, issue, issue, "prober", supervise.StateWorking)
	c.PluginContract, c.LastTurnStart = api.DaemonAPIVersion()-1, started.Add(-time.Hour)
	putPreviousRun(t, cfg, previousRun{issues: []record.Issue{runningRoot(issue, phase.Implementing)}, claims: []supervise.Claim{c}})

	ctx := store.WithTransactionTracking(context.Background())
	st, err := store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	restore := unreadablePlanRoles(t, st.Pool())
	t.Cleanup(restore)
	view := refreshCountSource(t, cfg, st, started)
	view.noPluginInstall = stateNoPluginInstall(cfg)
	err = store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := view.State(ctx, tx)
		return err
	})
	// 42P01 is undefined_table, the server's own error for the renamed table.
	var failed *pgconn.PgError
	if !errors.As(err, &failed) || failed.Code != "42P01" {
		t.Fatalf("State = %v, want the plan read's own error, undefined_table (42P01)", err)
	}
	if want := "the role prober of the plan of " + issue; !strings.Contains(err.Error(), want) {
		t.Errorf("State = %v, want it to name the read (%q)", err, want)
	}
}

// A daemon that knows no plugin source to relaunch a stale process onto (PluginRelaunchable
// false, LEGION-164's degraded Kubernetes mode) counts the claims the lane would post all the
// same: the lane posts nothing and writes one Error line for each stale claim at boot, idle ones
// included, and the count is what that gap costs, standing at the claims the lane cannot act on
// beside those lines. A count zeroed there would read as a lane with nothing left, which is the
// one thing such a daemon is not. The claim in a turn begun before the boot is counted, and the
// idle one is not, as on any daemon: its next task is what relaunches it (claimsToRefresh).
// Driven through the supervision option, as
// TestAKubernetesDaemonWithNoPluginSourceRelaunchesNothing is: a real Kubernetes runtime needs a
// cluster this pod has none of.
func TestTheStateCountsWhatADegradedDaemonCannotRefresh(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	no := false
	rt := fake.NewRuntime()
	o := fakeRuntime(rt, &built{})
	o.pluginRelaunchable = &no
	logs := &syncBuffer{}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	working, err := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	idle, err := claim.NewToken(project, "LEGION-2", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	putClaim(t, cfg, supervise.Claim{
		Token: working, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateWorking, Session: "ses_working", SessionFile: "/sessions/working.jsonl",
		PluginContract: 1, Locator: pluginTestLocator(working), LastTurnStart: time.Now().Add(-time.Hour),
	})
	putClaim(t, cfg, supervise.Claim{
		Token: idle, Project: project, Tree: "LEGION-2", Issue: "LEGION-2", Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateIdle, Session: "ses_idle", SessionFile: "/sessions/idle.jsonl",
		PluginContract: 1, Locator: pluginTestLocator(idle),
	})

	d := startDaemonLogging(t, cfg, o, jsonLogger(logs))

	testwait.Eventually(t, "the lines naming the claims this daemon cannot refresh", func() bool {
		return len(loggedLines(t, logs.String(), supervise.NoPluginSourceMessage)) == 2
	})
	state := bootState(t, d)
	var count int
	if err := json.Unmarshal(state[api.ClaimsToRefreshField], &count); err != nil {
		t.Fatalf("decode %s %s: %v", api.ClaimsToRefreshField, state[api.ClaimsToRefreshField], err)
	}
	if count != 1 {
		t.Fatalf("%s = %d on a daemon that can relaunch onto no plugin, want 1: the claim in a turn begun before the boot", api.ClaimsToRefreshField, count)
	}
	for token, want := range map[claim.Token]supervise.ClaimState{working: supervise.StateWorking, idle: supervise.StateIdle} {
		if c := d.claim(token); c.Generation != 1 || c.State != string(want) {
			t.Fatalf("the stale claim = %+v, want untouched: the count is of claims the lane has left, not of relaunches made", c)
		}
	}
}

// The stale-plugin pass posts StalePlugin only to a stale claim the lane relaunches without a
// task (supervise.RelaunchesWithoutATask): the controller the daemon manages, idle or working, and
// a claim in a turn that began before this daemon process started or that carries a confirmed
// task. No idle claim is posted, whatever its turn times show, and neither is a turn begun after
// the start with no confirmed task, a compaction, which the store holds working with its turn
// closed, or a claim no longer stale. Each row restores one claim on a bare supervisor, runs the
// pass over it, and reads what reached the claim's machine.
func TestThePassPostsTheControllerAndAStaleClaimInATurnThatBeganBeforeTheStartOrCarriesAConfirmedTask(t *testing.T) {
	t.Parallel()
	started := time.Now()
	before, after := started.Add(-time.Hour), started.Add(time.Minute)
	project, _ := claim.ProjectToken("legion")
	worker, _ := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	controller := claim.ControllerToken(project)
	stale := func(token claim.Token, role claim.Role, issue string, state supervise.ClaimState) supervise.Claim {
		return supervise.Claim{
			Token: token, Project: project, Tree: issue, Issue: issue, Role: role, Generation: 1, State: state,
			Session: "ses_" + string(role), SessionFile: "/sessions/" + string(role) + ".jsonl", Locator: pluginTestLocator(token),
		}
	}
	inTurn := func(c supervise.Claim, start time.Time) supervise.Claim {
		c.LastTurnStart = start
		return c
	}
	confirmed := func(c supervise.Claim) supervise.Claim {
		c.Pending = &supervise.Delivery{ID: "outbox:1", Task: "implement the plan", QueuedAt: after, DeliveredAt: after, ConfirmedAt: after}
		return c
	}
	for _, row := range []struct {
		name   string
		claim  supervise.Claim
		posted bool
	}{
		{name: "an idle stale claim", claim: stale(worker, claim.RoleImplementer, "LEGION-1", supervise.StateIdle)},
		{name: "a working claim in a turn begun before the start", posted: true,
			claim: inTurn(stale(worker, claim.RoleImplementer, "LEGION-1", supervise.StateWorking), before)},
		{name: "a working claim in a turn begun after the start, with no confirmed task",
			claim: inTurn(stale(worker, claim.RoleImplementer, "LEGION-1", supervise.StateWorking), after)},
		{name: "a working claim carrying a confirmed pending delivery", posted: true,
			claim: confirmed(inTurn(stale(worker, claim.RoleImplementer, "LEGION-1", supervise.StateWorking), after))},
		{name: "an idle claim whose times still show a turn begun before the start",
			claim: inTurn(stale(worker, claim.RoleImplementer, "LEGION-1", supervise.StateIdle), before)},
		{name: "a compaction, stored working with its turn closed", claim: func() supervise.Claim {
			c := inTurn(stale(worker, claim.RoleImplementer, "LEGION-1", supervise.StateWorking), before)
			c.LastTurnEnd = before.Add(time.Minute)
			return c
		}()},
		{name: "the controller, idle", posted: true, claim: stale(controller, claim.RoleController, "", supervise.StateIdle)},
		{name: "the controller, working", posted: true,
			claim: inTurn(stale(controller, claim.RoleController, "", supervise.StateWorking), after)},
		{name: "a claim no longer stale", claim: func() supervise.Claim {
			c := confirmed(inTurn(stale(worker, claim.RoleImplementer, "LEGION-1", supervise.StateWorking), before))
			c.PluginContract = api.DaemonAPIVersion()
			return c
		}()},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sup, _ := newPluginSupervisor(t, api.DaemonAPIVersion(), true)
			var mu sync.Mutex
			var posts []supervise.StalePlugin
			sup.beforeDecision = func(_ claim.Token, ev supervise.Event) {
				if post, ok := ev.(supervise.StalePlugin); ok {
					mu.Lock()
					posts = append(posts, post)
					mu.Unlock()
				}
			}
			if _, err := sup.restore(context.Background(), []supervise.Claim{row.claim}); err != nil {
				t.Fatalf("restore: %v", err)
			}
			s := &supervision{log: quietLogger(), supervisor: sup, claims: []supervise.Claim{row.claim},
				plan: plan{pluginRelaunchable: true, started: started}}

			s.refreshStalePlugins(context.Background(), s.claims, "sweep")

			handled := make(chan struct{})
			sup.drained(row.claim.Token, handled)
			testwait.ReceiveWithin(t, 30*time.Second, "the claim's machine to take every event the pass posted", "a decision has not ended", handled)
			mu.Lock()
			defer mu.Unlock()
			if got := len(posts) == 1; got != row.posted || len(posts) > 1 {
				t.Fatalf("the pass posted %+v, want a post: %t", posts, row.posted)
			}
		})
	}
}
