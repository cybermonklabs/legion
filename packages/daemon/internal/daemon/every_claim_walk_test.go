package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole checks that a walk over an issue's claims
// reaches a second claim of one role, not the role's own token alone: two claims of one issue can
// hold one role (record.WorkerClaim), the agent of a key on a step beside the role's own claim of an
// earlier version of the plan. Each row seeds two claims of a role — its own token and a keyed
// agent's (a `…-<role>-2`) — drives the walk, and asserts the walk acts on the second claim: it
// stops, suspends, retires or releases it, names it in the row it builds, or, for the workspace
// removal, waits while it is not retired.
//
// The walks are split by the package that owns each, and a test of this name holds the rows of its
// package's walks; the acceptance runs all four:
//
//   - this package (daemon): stopElsewhere, removeWorkspace's guard (daemon/outbox.go), the idle
//     release's role stops and the left pod close's stops (idleReleaseRows, leftPodStopRows,
//     daemon/idle.go), the whole idle release through the executor (release), the pause's stop
//     (pause.StopRow) and the production check's look retirement (retireLook, driven through the
//     exported RetireOpenLook).
//   - internal/store: the cancel and the wake of a release (the resume per claim).
//   - internal/workflow: Engine.suspend, the admission pass's retire_task (StopForChildren) and
//     step_stop.
//   - internal/admit: admission's start of every stored claim.
//
// Each row's control narrows that walk's read of the claim to the role's own token (claim.NewToken
// of the role, in place of the row's ClaimOf), which leaves the second claim untouched, so that row
// alone fails.
func TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reach func(t *testing.T)
	}{
		{"stopElsewhere stops every claim of a role carried to another tree", stopElsewhereReachesSecondClaim},
		{"idleReleaseRows names the second claim of a role in its release row", idleReleaseRowsReachesSecondClaim},
		{"leftPodStopRows names the second claim of a role in its suspend row", leftPodStopRowsReachesSecondClaim},
		{"pause.StopRow names the second claim of a role in its pause_stop row", pauseStopRowReachesSecondClaim},
		{"retireLook names the claim that works the check's step in its retire_look row", retireLookReachesSecondClaim},
		{"removeWorkspace waits while the second claim of a role is not retired", removeWorkspaceWaitsForSecondClaim},
		{"the idle release suspends the second claim of a role as released", releaseReachesSecondClaim},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.reach(t) })
	}
}

// secondAgentToken is the token of a keyed agent of role on issue, the role name with a `-2` suffix
// (claim.AgentToken): a second claim of the role beside its own token (record.WorkerClaim).
func secondAgentToken(t *testing.T, issue string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.AgentToken("legion", issue, claim.Agent(string(role)+"-2"))
	if err != nil {
		t.Fatalf("second-agent token of %s %s: %v", issue, role, err)
	}
	return token
}

// markReaches is whether a row of mark is a supervise row of op whose claim (record.SuperviseRequest.ClaimOf,
// as the executor reads it) is want: the token the walk's row acts on.
func markReaches(t *testing.T, mark store.IdleReleaseMark, op record.SuperviseOp, issue string, want claim.Token) bool {
	t.Helper()
	for _, row := range mark.Rows {
		if row.Kind != string(record.OutboxKindSupervise) {
			continue
		}
		var req record.SuperviseRequest
		if err := json.Unmarshal(row.Payload, &req); err != nil || req.Op != op {
			continue
		}
		token, err := req.ClaimOf("legion", issue)
		if err == nil && token == want {
			return true
		}
	}
	return false
}

// twoClaimView is the idle view of issue whose pod holds two claims of the implementer role: the
// role's own token and a keyed agent's (second), which works the role's step. decision names both in
// the order the view read them, as IdleRelease and leftPodStops build it.
func twoClaimView(t *testing.T, issue string, second claim.Token) (pods.IdleView, workflow.IdleDecision) {
	t.Helper()
	own := mustClaimToken(t, issue, claim.RoleImplementer)
	view := pods.IdleView{Found: true, Project: "legion", Issue: issue, Tree: issue, Generation: 1,
		StepStanding: pods.StepStanding{Phase: phase.Testing},
		Claims: []pods.IdleClaim{
			{Token: own, Role: claim.RoleImplementer, State: supervise.StateIdle},
			{Token: second, Role: claim.RoleImplementer, State: supervise.StateIdle},
		},
		Phases: map[claim.Role]pods.IdlePhase{claim.RoleImplementer: {Claim: second, StepTask: "keyed-task"}}}
	view.Root.Generation = 1
	decision := workflow.IdleDecision{Release: true, Roles: []claim.Role{claim.RoleImplementer, claim.RoleImplementer},
		Claims: []claim.Token{own, second}}
	return view, decision
}

// idleReleaseRowsReachesSecondClaim checks that the idle release's role-stop rows (idleReleaseRows)
// name the second claim of a role: a release row whose claim is the keyed agent's. A read narrowed
// to the role's own token would name it in no row.
func idleReleaseRowsReachesSecondClaim(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	second := secondAgentToken(t, issue, claim.RoleImplementer)
	view, decision := twoClaimView(t, issue, second)
	mark, err := idleReleaseRows(view, decision, time.Now().UTC())
	if err != nil {
		t.Fatalf("idleReleaseRows = %v", err)
	}
	if !markReaches(t, mark, "release", issue, second) {
		t.Fatalf("no release row of %s names the second claim %s: idleReleaseRows must reach every claim of the role", issue, second)
	}
}

// leftPodStopRowsReachesSecondClaim checks that a left pod's close (leftPodStopRows) names the
// second claim of a role in its suspend row.
func leftPodStopRowsReachesSecondClaim(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	second := secondAgentToken(t, issue, claim.RoleImplementer)
	view, decision := twoClaimView(t, issue, second)
	mark, err := leftPodStopRows(view, decision, time.Now().UTC(), time.Now().UTC(), "pod-1")
	if err != nil {
		t.Fatalf("leftPodStopRows = %v", err)
	}
	if !markReaches(t, mark, "suspend", issue, second) {
		t.Fatalf("no suspend row of %s names the second claim %s: leftPodStopRows must reach every claim of the role", issue, second)
	}
}

// pauseStopRowReachesSecondClaim checks that a pause's stop of one claim (pause.StopRow) names the
// second claim of a role in its pause_stop row: a pause asks one such row for every live claim, a
// keyed agent's among them, and the row names the claim it stops. A read narrowed to the role's own
// token would name it in no row.
func pauseStopRowReachesSecondClaim(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	second := secondAgentToken(t, issue, claim.RoleImplementer)
	row, err := pause.StopRow(store.Pause{ID: 1, Project: "LEGION", Since: time.Now().UTC(), Reason: "paused"},
		store.PauseStopClaim{Claim: second, Tree: issue, Issue: issue, Role: claim.RoleImplementer, Generation: 1})
	if err != nil {
		t.Fatalf("pause.StopRow = %v", err)
	}
	var req record.SuperviseRequest
	if err := json.Unmarshal(row.Payload, &req); err != nil {
		t.Fatalf("decode the pause_stop row of %s: %v", issue, err)
	}
	token, err := req.ClaimOf("legion", req.ClaimIssue(row.Issue))
	if err != nil {
		t.Fatalf("read the claim of the pause_stop row of %s: %v", issue, err)
	}
	if token != second {
		t.Fatalf("the pause_stop row of %s names claim %s, want the second claim %s: pause.StopRow must name the claim it stops", issue, token, second)
	}
}

// stopElsewhereReachesSecondClaim seeds two claims of the implementer of a child carried to a tree
// of its own, both still running in the old tree, and checks that the start of the child in its own
// tree (stopElsewhere) stops both: a read that named only the role's own token would leave the keyed
// agent's claim running in the old tree, and the start would launch the new tree's pod beside it.
func stopElsewhereReachesSecondClaim(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	until := now.Add(-time.Minute)
	const oldRoot, issueKey = "LEGION-207", "LEGION-208"
	root := record.Issue{Key: oldRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: oldRoot, Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "A", LingerUntil: &until}
	issue := record.Issue{Key: issueKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: issueKey, Title: "child", Phase: phase.Admitted, Generation: 2, Status: "todo", Rank: "B", HandedOver: true}
	fixture := newCarryFixture(t, now, root, issue, oldRoot, issueKey)
	ctx, sup, runner := fixture.ctx, fixture.sup, fixture.runner
	own := launchedClaim(t, sup, oldRoot, issueKey, claim.RoleImplementer)
	second := secondAgentClaim(t, sup, oldRoot, issueKey, claim.RoleImplementer)
	if err := runner.stopElsewhere(ctx, issue); err != nil && !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("stopElsewhere = %v, want it to stop both claims", err)
	}
	for _, token := range []claim.Token{own, second} {
		machine, found := sup.Machine(token)
		if !found {
			t.Fatalf("no machine for %s after the stop", token)
		}
		if got := machine.Claim(); got.SuspendedBy != supervise.SuspendedByDaemon {
			t.Fatalf("the %s claim is suspended by %q (state %s), want the daemon: stopElsewhere must reach every claim of the role", token, got.SuspendedBy, got.State)
		}
	}
}

// secondAgentClaim launches a machine for a keyed agent of role on issue — the role name with a `-2`
// suffix (claim.AgentToken), a second claim of the role beside its own token (record.WorkerClaim).
func secondAgentClaim(t *testing.T, sup *supervisor, tree, issue string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.AgentToken("legion", issue, claim.Agent(string(role)+"-2"))
	if err != nil {
		t.Fatalf("second-agent token of %s %s: %v", issue, role, err)
	}
	machine, _, err := sup.Create(context.Background(), supervise.Claim{
		Token: token, Project: "legion", Tree: tree, Issue: issue, Role: role, State: supervise.StateQueued,
	}, "")
	if err != nil {
		t.Fatalf("create %s: %v", token, err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if err := machine.Handle(context.Background(), supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("spawn %s: %v", token, err)
	}
	readyClaimAs(t, sup, token, role, "ses-"+string(role)+"-2")
	return token
}

// outboxReaches is whether a supervise row of op in key's outbox resolves (record.SuperviseRequest.ClaimOf,
// as the executor reads it) to want: the claim the walk's enqueued row acts on.
func outboxReaches(t *testing.T, pool *store.Pool, key string, op record.SuperviseOp, want claim.Token) bool {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from outbox where issue = $1 and kind = 'supervise'`, key)
	if err != nil {
		t.Fatalf("read the outbox of %s: %v", key, err)
	}
	defer rows.Close()
	var found bool
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan an outbox row of %s: %v", key, err)
		}
		var req record.SuperviseRequest
		if err := json.Unmarshal(payload, &req); err != nil || req.Op != op {
			continue
		}
		token, err := req.ClaimOf("legion", req.ClaimIssue(key))
		if err == nil && token == want {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the outbox of %s: %v", key, err)
	}
	return found
}

// retireLookReachesSecondClaim seeds a done child with an open production check whose checking
// role's step a keyed agent works (the phases row names it), and checks that ending the look's task
// (RetireOpenLook, retireLook) enqueues a retire_look row naming that claim: a read narrowed to the
// role's own token would name it in no row. The look's start (lookStart) and the check's close
// (closeCheck's issue_close) name that same claim, so a look opened, retired and closed on a second
// agent's claim keeps its whole life on the one claim that worked the step.
func retireLookReachesSecondClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, ProductionCheckRole: claim.RoleTester,
		ProductionCheckBound: 48 * time.Hour}, quietLogger())
	const root, child = "LEGION-207", "LEGION-209"
	parent := root
	putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"})
	putOutboxIssue(t, pool, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: &parent, Title: "child", Phase: phase.Done, Generation: 1, Status: "done", Rank: "V"})
	second := secondAgentToken(t, child, claim.RoleTester)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: child, Role: claim.RoleTester, Claim: second,
			StepTask: "test", StepPlace: 1, Entry: 2, EntryTask: "Test the change."})
	}); err != nil {
		t.Fatalf("seed the tester's phases row of %s: %v", child, err)
	}
	opened := time.Now().UTC().Truncate(time.Microsecond)
	putProductionCheck(t, pool, records, record.ProductionCheck{Issue: child, Project: "LEGION", Tree: root, Repo: "acme/widgets",
		Number: 42, MergeSHA: "merge-42", Role: claim.RoleTester, OpenedAt: opened, BoundAt: opened.Add(48 * time.Hour),
		Looks: 1, LookOpen: true, OpenedGeneration: 1})
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.RetireOpenLook(ctx, tx, child)
	}); err != nil {
		t.Fatalf("RetireOpenLook = %v", err)
	}
	if !outboxReaches(t, pool, child, "retire_look", second) {
		t.Fatalf("no retire_look row of %s names the second claim %s: retireLook must name the claim that works the check's step", child, second)
	}
}

// removeWorkspaceWaitsForSecondClaim seeds a lingering tree whose child holds two implementer
// claims — the role's own, retired, and a keyed agent's, still running — and checks that the
// workspace removal's guard (removeWorkspace, claimsOfIssue) waits while the second claim is not
// retired and removes nothing. A guard narrowed to the role's own claim would see only the retired
// own claim and remove the workspace while the second runs.
func removeWorkspaceWaitsForSecondClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	until := now.Add(2 * time.Hour)
	const root, child = "LEGION-208", "LEGION-209"
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Title: "root", Phase: phase.Done, Generation: 4, Status: "done", Rank: "U", LingerUntil: &until})
	parent := root
	putOutboxIssue(t, pool, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: &parent, Title: "child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "V"})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	own, err := claim.NewToken("legion", child, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	ownM, _, err := sup.Create(ctx, supervise.Claim{Token: own, Project: "legion", Tree: root, Issue: child, Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create own claim: %v", err)
	}
	if err := ownM.Handle(ctx, supervise.RequestTreeClose{Claim: own}); err != nil {
		t.Fatalf("retire own claim: %v", err)
	}
	second := secondAgentToken(t, child, claim.RoleImplementer)
	if _, _, err := sup.Create(ctx, supervise.Claim{Token: second, Project: "legion", Tree: root, Issue: child, Role: claim.RoleImplementer, State: supervise.StateQueued}, ""); err != nil {
		t.Fatalf("create second claim: %v", err)
	}
	removals := 0
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		trees: outboxTreeStore(t, pool, root), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		remove: func(context.Context, workspace.Workspace, sync.Locker) error { removals++; return nil }}
	payload := record.WorkspaceRemove{Linger: 4, Tree: root}
	err = runner.removeWorkspace(ctx, mustOutboxRow(t, child, payload, now), payload)
	if !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("removeWorkspace = %v, want it to wait for the second claim %s to be retired", err, second)
	}
	if removals != 0 {
		t.Fatalf("the workspace was removed %d times while the second claim runs, want none", removals)
	}
	if !strings.Contains(err.Error(), string(second)) {
		t.Fatalf("removeWorkspace waits on %v, want it to name the second claim %s", err, second)
	}
}

// releaseReachesSecondClaim seeds a pod whose implementer role holds two idle claims — the role's
// own and a keyed agent's — and checks that the idle release suspends the second as released
// (idleReleaseRows names each claim, the executor releases it). A release that named only the role's
// own claim would leave the second running.
func releaseReachesSecondClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newIdleRig(t)
	second := secondAgentToken(t, rig.issue.Key, claim.RoleImplementer)
	locator, err := rig.rt.Spawn(ctx, runtime.SpawnSpec{Claim: second, Role: claim.RoleImplementer})
	if err != nil {
		t.Fatalf("mint a locator for the second claim: %v", err)
	}
	pending := supervise.Delivery{ID: "outbox:8", Task: "implement it", Phase: phase.Implementing,
		Generation: rig.issue.Generation, QueuedAt: time.Now().UTC().Add(-time.Hour)}
	stored := supervise.Claim{Token: second, Project: "legion", Tree: rig.issue.Tree, Issue: rig.issue.Key,
		Role: claim.RoleImplementer, TreeEpoch: 1, Generation: rig.issue.Generation, ServingGeneration: rig.issue.Generation,
		State: supervise.StateIdle, Locator: &locator, Session: "ses-implementer-2",
		SessionFile: "/tmp/implementer-2.jsonl", PluginContract: api.DaemonAPIVersion(), Pending: &pending}
	if err := rig.st.PutClaimAndDelivery(ctx, stored, pending); err != nil {
		t.Fatalf("seed the second idle claim: %v", err)
	}
	if _, err := rig.sup.restore(ctx, []supervise.Claim{stored}); err != nil {
		t.Fatalf("restore the second claim: %v", err)
	}
	if _, err := rig.pool.Exec(ctx, `update claims set updated_at = now() - interval '30 minutes',
		activity_at = now() - interval '25 minutes', activity_background = false,
		activity_kinds = '', activity_next_reminder_at = null where token = $1`, string(second)); err != nil {
		t.Fatalf("backdate the second claim: %v", err)
	}
	machine, ok := rig.sup.Machine(second)
	if !ok {
		t.Fatalf("no machine for the second claim %s", second)
	}
	rig.w.releaseIdlePod(ctx, rig.issue.Key)
	rig.drain(t)
	if got := machine.Claim(); !got.Released() {
		t.Fatalf("the second claim %s = %s by %s, want it released: the idle release must reach every claim of the role",
			second, got.State, got.SuspendedBy)
	}
}
