package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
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
	marked := func(c *supervise.Claim) {
		c.Pending = &supervise.Delivery{ID: "outbox:1", Task: "implement the plan", MinPluginContract: api.DaemonAPIVersion(),
			Generation: c.Generation, QueuedAt: after}
	}
	confirmed := func(c *supervise.Claim) {
		marked(c)
		c.Pending.DeliveredAt, c.Pending.ConfirmedAt = after, after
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
		{issue: cfg.Project + "-3", role: claim.RoleImplementer, state: supervise.StateWorking, shape: inTurn(before)},
		{issue: cfg.Project + "-4", role: claim.RoleImplementer, state: supervise.StateRegistered, shape: confirmed},
		{issue: cfg.Project + "-5", role: claim.RoleImplementer, state: supervise.StateWorking,
			shape: and(inTurn(before), confirmed, func(c *supervise.Claim) { c.PluginContract = api.DaemonAPIVersion() })},
		{issue: cfg.Project + "-6", role: claim.RoleImplementer, state: supervise.StateQueued, shape: and(inTurn(before), confirmed)},
		{issue: cfg.Project + "-7", role: claim.RoleImplementer, state: supervise.StateWorking, counted: true,
			shape: and(inTurn(before), marked, func(c *supervise.Claim) {
				c.UpdateRound = supervise.PluginRoundPrefix + strconv.Itoa(api.DaemonAPIVersion())
			})},
		{issue: cfg.Project + "-8", role: claim.RoleImplementer, state: supervise.StateWorking,
			shape: and(inTurn(before), marked, func(c *supervise.Claim) {
				c.UpdateRound = supervise.PodRound("6f1c0c2a-1d1e-4a44-9d2c-0b7c1f3a9e55")
			})},
		{issue: cfg.Project + "-9", role: claim.RoleReviewer, state: supervise.StateWorking, shape: and(inTurn(before), confirmed)},
		{issue: cfg.Project + "-10", role: claim.RoleImplementer, state: supervise.StateWorking,
			shape: and(inTurn(before), confirmed, func(c *supervise.Claim) { c.Session = "" })},
		{issue: cfg.Project + "-11", role: claim.RoleImplementer, state: supervise.StateWorking, shape: inTurn(after)},
		{issue: cfg.Project + "-12", role: claim.RoleImplementer, state: supervise.StateWorking,
			shape: and(inTurn(after), confirmed)},
		{issue: cfg.Project + "-13", role: claim.RoleImplementer, state: supervise.StateIdle, counted: true, shape: marked},
		{issue: cfg.Project + "-14", role: claim.RoleImplementer, state: supervise.StateIdle, shape: and(marked,
			func(c *supervise.Claim) { c.PluginContract = c.Pending.MinPluginContract })},
		{issue: cfg.Project + "-15", role: claim.RoleImplementer, state: supervise.StateIdle, shape: and(marked,
			func(c *supervise.Claim) { c.PluginContract = c.Pending.MinPluginContract + 1 })},
		{issue: cfg.Project + "-16", role: claim.RoleImplementer, state: supervise.StateIdle, shape: and(marked,
			func(c *supervise.Claim) { c.Pending.MinPluginContract = 0 })},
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
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	run.claims = append(run.claims, supervise.Claim{
		Token: claim.ControllerToken(project), Project: project, Role: claim.RoleController, Generation: 1,
		State: supervise.StateIdle, Session: "ses_controller", SessionFile: "/sessions/controller.jsonl", PluginContract: stale,
	})
	if want == 0 || want == len(run.claims) {
		t.Fatalf("the seeds count %d of %d claims; this test proves nothing", want, len(run.claims))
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
	st, err := store.Open(t.Context(), cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.PutDelivery(t.Context(), working, supervise.Delivery{
		ID: "outbox:1", Task: "work left before refresh", MinPluginContract: api.DaemonAPIVersion(), QueuedAt: time.Now(),
	}); err != nil {
		t.Fatalf("seed work the daemon cannot refresh: %v", err)
	}

	d := startDaemonLogging(t, cfg, o, jsonLogger(logs))

	testwait.Eventually(t, "the lines naming the claims this daemon cannot refresh", func() bool {
		return len(loggedLines(t, logs.String(), "supervise: the daemon cannot install a plugin that meets the claim's work")) == 1
	})
	state := bootState(t, d)
	var count int
	if err := json.Unmarshal(state[api.ClaimsToRefreshField], &count); err != nil {
		t.Fatalf("decode %s %s: %v", api.ClaimsToRefreshField, state[api.ClaimsToRefreshField], err)
	}
	if count != 1 {
		t.Fatalf("%s = %d on a daemon that can relaunch onto no plugin, want 1: the claim in a turn begun before the boot", api.ClaimsToRefreshField, count)
	}
	for token, inTurn := range map[claim.Token]bool{working: true, idle: false} {
		if c := d.claim(token); c.Generation != 1 || c.State != string(api.ClaimRunning) || c.InTurn != inTurn {
			t.Fatalf("the stale claim = %+v, want untouched (running, in a turn %t): the count is of claims the lane has left, not of relaunches made", c, inTurn)
		}
	}
}

// The sweep posts stale claims that reached ready and hold work. A turn or the
// managed controller's role alone is not work.
func TestThePassPostsOnlyStaleClaimsWithWork(t *testing.T) {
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
	marked := func(c supervise.Claim) supervise.Claim {
		c.Pending = &supervise.Delivery{ID: "outbox:1", Task: "implement the plan", MinPluginContract: api.DaemonAPIVersion(), QueuedAt: after}
		return c
	}
	confirmed := func(c supervise.Claim) supervise.Claim {
		c = marked(c)
		c.Pending.DeliveredAt, c.Pending.ConfirmedAt = after, after
		return c
	}
	for _, row := range []struct {
		name   string
		claim  supervise.Claim
		posted bool
	}{
		{name: "an idle stale claim", claim: stale(worker, claim.RoleImplementer, "LEGION-1", supervise.StateIdle)},
		{name: "a registered claim, not yet ready", claim: confirmed(stale(worker, claim.RoleImplementer, "LEGION-1", supervise.StateRegistered))},
		{name: "a working claim in a turn begun before the start",
			claim: inTurn(stale(worker, claim.RoleImplementer, "LEGION-1", supervise.StateWorking), before)},
		{name: "a working claim in a turn begun after the start, with no confirmed task",
			claim: inTurn(stale(worker, claim.RoleImplementer, "LEGION-1", supervise.StateWorking), after)},
		{name: "a working claim carrying a confirmed pending delivery",
			claim: confirmed(inTurn(stale(worker, claim.RoleImplementer, "LEGION-1", supervise.StateWorking), after))},
		{name: "an idle claim whose times still show a turn begun before the start",
			claim: inTurn(stale(worker, claim.RoleImplementer, "LEGION-1", supervise.StateIdle), before)},
		{name: "a compaction, stored working with its turn closed", claim: func() supervise.Claim {
			c := inTurn(stale(worker, claim.RoleImplementer, "LEGION-1", supervise.StateWorking), before)
			c.LastTurnEnd = before.Add(time.Minute)
			return c
		}()},
		{name: "the controller, idle", claim: stale(controller, claim.RoleController, "", supervise.StateIdle)},
		{name: "the controller, working",
			claim: inTurn(stale(controller, claim.RoleController, "", supervise.StateWorking), after)},
		{name: "the controller holding a task", posted: true,
			claim: marked(inTurn(stale(controller, claim.RoleController, "", supervise.StateWorking), after))},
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
				plan: plan{pluginRelaunchable: true}}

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
