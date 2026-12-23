package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type previousRun struct {
	issues []record.Issue
	slots  []string
	claims []supervise.Claim
	rows   []record.OutboxRow
}

func putPreviousRun(t *testing.T, cfg config.Config, run previousRun) {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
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
		taken, err := records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		base := 0
		for _, slot := range taken {
			base = max(base, slot.Index+1)
		}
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

func runningRoot(key string, p phase.Phase) record.Issue {
	return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key, Project: projectOf(key), Title: key, Phase: p, Generation: 1, Status: workflow.PhaseStatus(p), Rank: "m", HandedOver: true}
}

func projectOf(key string) string {
	for i := len(key) - 1; i >= 0; i-- {
		if key[i] == '-' {
			return key[:i]
		}
	}
	return key
}

func bootState(t *testing.T, d *daemon) map[string]json.RawMessage {
	t.Helper()
	status, body := d.request(http.MethodGet, "/legion/v1/state", nil, true)
	if status != http.StatusOK {
		t.Fatalf("GET the state = %d; body %s", status, body)
	}
	var state map[string]json.RawMessage
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	return state
}

func refreshCountSource(t *testing.T, cfg config.Config, st *store.Store) *source {
	t.Helper()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	return &source{
		store: st, records: record.NewStore(), project: cfg.Project, projectToken: project,
		runtime: "tmux", admissionCap: cfg.AdmissionCap, startedAt: time.Now(),
		deployment:      func([]sandbox.CacheStatus) capabilities.Deployment { return capabilities.Deployment{} },
		reports:         func() map[claim.Token]capabilities.Report { return nil },
		noPluginInstall: func(c supervise.Claim) bool { return c.Role == claim.RoleReviewer },
	}
}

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
// this daemon's plugin, and the set it counts is the one the lane's own pass walks
// (refreshStalePlugins, claimsToRefresh): a claim with a recorded session, whose process holds a
// capability, whose recorded contract is not this daemon's, in no pod update round, and whose
// launch installs a plugin.
//
// Each claim the count leaves out is here for a reason of its own, because the lane leaves it
// out for a reason of its own: a claim already at this contract has nothing to refresh; a claim
// in a pod round is passed over by the pass, which leaves it to the
// replacement that round is carrying; a claim whose launch installs no plugin can never be
// refreshed by a relaunch at all; and a claim with no recorded session has no process the lane
// could read a contract from.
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

	type seeded struct {
		issue   string
		role    claim.Role
		state   supervise.ClaimState
		shape   func(*supervise.Claim)
		counted bool
	}
	seeds := []seeded{
		{issue: cfg.Project + "-1", role: claim.RoleImplementer, state: supervise.StateIdle, counted: true},
		{issue: cfg.Project + "-2", role: claim.RoleImplementer, state: supervise.StateReady, counted: true},
		{issue: cfg.Project + "-3", role: claim.RoleImplementer, state: supervise.StateWorking, counted: true},
		{issue: cfg.Project + "-4", role: claim.RoleImplementer, state: supervise.StateRegistered, counted: true},
		{issue: cfg.Project + "-5", role: claim.RoleImplementer, state: supervise.StateIdle,
			shape: func(c *supervise.Claim) { c.PluginContract = api.DaemonAPIVersion() }},
		{issue: cfg.Project + "-6", role: claim.RoleImplementer, state: supervise.StateQueued},
		{issue: cfg.Project + "-7", role: claim.RoleImplementer, state: supervise.StateIdle, counted: true,
			shape: func(c *supervise.Claim) {
				c.UpdateRound = supervise.PluginRoundPrefix + strconv.Itoa(api.DaemonAPIVersion())
			}},
		{issue: cfg.Project + "-8", role: claim.RoleImplementer, state: supervise.StateIdle,
			shape: func(c *supervise.Claim) { c.UpdateRound = supervise.PodRound("6f1c0c2a-1d1e-4a44-9d2c-0b7c1f3a9e55") }},
		{issue: cfg.Project + "-9", role: claim.RoleReviewer, state: supervise.StateIdle},
		{issue: cfg.Project + "-10", role: claim.RoleImplementer, state: supervise.StateIdle,
			shape: func(c *supervise.Claim) { c.Session = "" }},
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
	if want == 0 || want == len(seeds) {
		t.Fatalf("the seeds count %d of %d claims; this test proves nothing", want, len(seeds))
	}
	putPreviousRun(t, cfg, run)

	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	view := refreshCountSource(t, cfg, st)

	if got := refreshCountState(t, cfg, st, view).ClaimsToRefresh; got != want {
		t.Fatalf("claimsToRefresh = %d, want %d: the claims the lane's own pass would post", got, want)
	}

	for _, c := range run.claims {
		c.PluginContract = api.DaemonAPIVersion()
		if _, err := st.PutClaim(ctx, c); err != nil {
			t.Fatalf("bring %s onto this daemon's contract: %v", c.Token, err)
		}
	}
	if got := refreshCountState(t, cfg, st, view).ClaimsToRefresh; got != 0 {
		t.Fatalf("claimsToRefresh = %d once every claim records this contract, want 0", got)
	}
}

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

// A daemon that knows no plugin source to relaunch a stale process onto (PluginRelaunchable
// false, LEGION-164's degraded Kubernetes mode) counts those claims all the same: the lane
// posts nothing for them and writes one Error line each at boot, and the count is what that gap
// costs, standing at the claims the lane cannot act on beside those lines. A count zeroed there
// would read as a lane with nothing left, which is the one thing such a daemon is not
// (dispatch://INFRA-2712 R4). Driven through the supervision option, as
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
	token, err := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	putClaim(t, cfg, supervise.Claim{
		Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateReady, Session: "ses_impl", SessionFile: "/sessions/impl.jsonl",
		PluginContract: 1, Locator: pluginTestLocator(token),
	})

	d := startDaemonLogging(t, cfg, o, jsonLogger(logs))

	testwait.Eventually(t, "the line naming the claim this daemon cannot refresh", func() bool {
		return len(loggedLines(t, logs.String(), supervise.NoPluginSourceMessage)) == 1
	})
	state := bootState(t, d)
	var count int
	if err := json.Unmarshal(state[api.ClaimsToRefreshField], &count); err != nil {
		t.Fatalf("decode %s %s: %v", api.ClaimsToRefreshField, state[api.ClaimsToRefreshField], err)
	}
	if count != 1 {
		t.Fatalf("%s = %d on a daemon that can relaunch onto no plugin, want the 1 claim it cannot act on", api.ClaimsToRefreshField, count)
	}
	if c := d.claim(token); c.Generation != 1 || !claimHeldIn(c, supervise.StateReady, d.stored(token)) {
		t.Fatalf("the stale claim = %+v, want untouched: the count is of claims the lane has left, not of relaunches made", c)
	}
}
