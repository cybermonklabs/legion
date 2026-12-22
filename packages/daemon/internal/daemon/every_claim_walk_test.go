package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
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
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole checks that a walk over an issue's claims
// reaches a second claim of one role, not the role's own token alone: two claims of one issue can
// hold one role (each the claim of the runs it works, record.Run.Claim), a numbered agent
// `…-<role>-2` of it beside the role's own claim. Each row seeds two claims of a role — its own
// token and a numbered agent's — drives the walk, and asserts the walk acts on the second claim: it
// stops, suspends, retires, releases or wakes it, arms its backstop, tells its wake's start again,
// names it in the row it builds, or, for the workspace removal and the other guards of what a
// removal deletes, waits while it is not retired or may still run.
//
// The walks are split by the package that owns each, and each package's walks are the rows of a
// table of this name in that package's every_claim_walk_test.go:
//
//   - this package (daemon): stopElsewhere, removeWorkspace's guard and a workflow start's
//     retirement of the claims no start has run against of an issue that has left the workflow
//     (retireUnstartedOfLeftIssue, daemon/outbox.go), the idle release's role stops and the left
//     pod close's stops (idleReleaseRows, leftPodStopRows, daemon/idle.go), the whole idle release
//     through the executor (release), the pause's stop (pause.StopRow), the production check's
//     look retirement (retireLook, driven through the exported RetireOpenLook), the backstop a
//     completed release arms for the released worker of each running step (armBackstops,
//     daemon/wake.go), the cancel of a release the project's pause overtook, which records the
//     pause's stop of each claim the release left released and arms the backstop of the worker of
//     each open step (pausedCancel's OpenWorkers, through store.CancelIssueRelease's
//     stopReleasedForPause), the wait of the removal of a removed task's working copy for each
//     claim of the issue that holds a delivery on the task's branch (removeTaskCopy,
//     daemon/outbox_task_copy_remove.go), and a pause's catch-up of each live claim its
//     transaction did not name (projectPause.Paused, daemon/pause.go).
//   - internal/workflow: Engine.suspend, the admission pass's retire_task and the re-admission its
//     hold keeps (StopForChildren, queuedReadmission), step_stop (stopTask), the production check's
//     look start, look retirement and close (lookStart, retireLook, closeCheck), the retro's end
//     after the issue's close (stopIssueAfterRetro), the old tree's suspend of a left issue
//     (StopLeftTree), a leaving issue's close (leave), a lingering tree's member suspend
//     (beginLinger) and the tree's close at its linger's expiry (closeTreeRows), the boot's resume
//     by rule and the cutover's repair of a released merger (booted, cutoverMergerRepair, over
//     suspendedPhaseOwners and suspendedRuns), the review cap's prompts (capAgents), a CI
//     settlement's wake of the released worker of each task's step (wakeOnSettlement), and the
//     target of a role's step worker that no stored claim is yet (claimTargets' second loop,
//     through Engine.suspend).
//   - internal/store: the cancel of a release that did not finish (CancelIssueRelease: its resumes,
//     stillReleasedClaims; its read of a release row that names no claim, unrecordedStops; and its
//     retell of the wakes taken under the mark, retellWakesOf), the wake that brings one claim back
//     (TakePodWake), the slot holders' read (HolderClaims), the finish of a replacement that took a
//     pod a pause held (endTakenPodHold), a project pause's stops (Pause, AskPauseStops and
//     AskLivePauseStops, over liveClaimsOf and askPauseStopsTx), the retell of the start of each
//     wake taken under a release's mark by the release's record and by the give-up's settle of a
//     release whose record failed (RecordPodRelease and SettleUnrecordedRelease, over
//     retellWakesUnderRelease), a close's wait for each stored claim of its issue that may still
//     run (IssueSuspension, over issueStopFences), and the reserved cleanup's wait for each claim
//     of the tree that has not retired (CleanupReservedTree, over pendingTreeClaims).
//   - internal/admit: admission's promotion of a re-admitted tree's mid-phase member
//     (startMidPhaseMembers, over workflow.OpenStepWorkers and record.Store.IssueClaims), and the
//     entry repair's send of an entry's work to each open step's worker behind it
//     (resumeSlottedWorkers, over phaseWorkersOf, readSlotHolders and owedOf).
//
// Each row's control narrows that walk's read of the claim to the role's own token (claim.NewToken
// of the role, in place of the row's ClaimOf), except the store's legacy cancel row. That row
// already reads a stop with no claim as the role's own token; its control widens the read to every
// claim of the role, wrongly resuming the second claim. A walk whose read resolves no role to a
// claim — an SQL read or a guard over every claim of an issue or a tree (retellWakesUnderRelease,
// issueStopFences, pendingTreeClaims, removeTaskCopy) or a set keyed by token (projectPause.Paused)
// — is narrowed by reading only the role's own token there. Each control fails its own row alone.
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
		{"retireUnstartedOfLeftIssue retires the second unstarted claim of a role of a left issue", retireUnstartedReachesSecondClaim},
		{"removeWorkspace waits while the second claim of a role is not retired", removeWorkspaceWaitsForSecondClaim},
		{"the idle release suspends the second claim of a role as released", releaseReachesSecondClaim},
		{"armBackstops arms the backstop of the second claim of a role that works the step", armBackstopsReachesSecondClaim},
		{"the paused cancel stops the second claim of a role and arms its backstop as the step's worker", pausedCancelReachesSecondClaim},
		{"removeTaskCopy waits while the second claim of a role holds a delivery on the task's branch", removeTaskCopyWaitsForSecondClaim},
		{"projectPause.Paused asks the stop of the second claim of a role the pause's transaction missed", pauseCatchUpReachesSecondClaim},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.reach(t) })
	}
}

// secondAgentToken is the token of a numbered agent of role on issue, the role's numbered name
// `<role>-<n>` (claim.NumberedAgentName): a second claim of the role beside its own token (record.Run.Claim).
func secondAgentToken(t *testing.T, issue string, role claim.Role) claim.Token {
	t.Helper()
	return agentClaimToken(t, issue, claim.NumberedAgentName(role, claim.FirstAgentNumber))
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
// role's own token and a numbered agent's (second), which works the role's stored run. The record
// fills the claims' work from that run (record.FillIdleClaims). decision names both in the order
// the view read them, as IdleRelease and leftPodStops build it.
func twoClaimView(t *testing.T, issue string, second claim.Token) (pods.IdleView, workflow.IdleDecision) {
	t.Helper()
	own := mustClaimToken(t, issue, claim.RoleImplementer)
	view := pods.IdleView{Found: true, Project: "legion", Issue: issue, Tree: issue, Generation: 1,
		StepStanding: pods.StepStanding{Phase: phase.Testing},
		Claims: []pods.IdleClaim{
			{Token: own, Role: claim.RoleImplementer, State: supervise.StateIdle},
			{Token: second, Role: claim.RoleImplementer, State: supervise.StateIdle},
		}}
	pool, records := isolatedOutboxPool(t), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: issue, Generation: 1,
		Phase: phase.Implementing, Status: "in_progress"})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		runs, err := records.OpenRuns(ctx, tx, []string{issue})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if run.Role != claim.RoleImplementer {
				continue
			}
			if _, err := restartRun(ctx, tx, records, run, second, record.RunEntry{Entry: 1}, time.Now()); err != nil {
				return err
			}
			return record.FillIdleClaims(ctx, records, tx, issue, view.Generation, view.StepStanding, view.Claims)
		}
		t.Fatal("the fixture holds no open implementation run")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if view.Claims[0].WorkTask != "" || view.Claims[1].WorkTask == "" ||
		view.Claims[1].WorkRole != claim.RoleImplementer || view.Claims[1].WorkPhase != phase.Implementing {
		t.Fatalf("the idle claims do not identify the second claim's stored work alone: %+v", view.Claims)
	}
	view.Root.Generation = 1
	decision := workflow.IdleDecision{Release: true, Claims: []store.ReleasedClaim{
		{Token: own, Role: claim.RoleImplementer}, {Token: second, Role: claim.RoleImplementer}}}
	return view, decision
}

// idleReleaseRowsReachesSecondClaim checks that the idle release's role-stop rows (idleReleaseRows)
// name the second claim of a role: a release row whose claim is the numbered agent's. A read narrowed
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
// numbered agent's among them, and the row names the claim it stops. A read narrowed to the role's own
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
// tree (stopElsewhere) stops both: a read that named only the role's own token would leave the numbered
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

// secondAgentClaim launches a machine for a numbered agent of role on issue — the role's numbered name
// (claim.NumberedAgentName), a second claim of the role beside its own token (record.Run.Claim).
func secondAgentClaim(t *testing.T, sup *supervisor, tree, issue string, role claim.Role) claim.Token {
	t.Helper()
	token := secondAgentToken(t, issue, role)
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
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

// retireLookReachesSecondClaim seeds a child whose numbered tester run has ended at done, with an
// open production check. RetireOpenLook must enqueue retire_look for that run's claim, not the
// role's own token. The negative control makes retireLook name the role's open run's claim, whose open-run read
// misses the ended tester run.
func retireLookReachesSecondClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, ProductionCheckRole: claim.RoleTester,
		ProductionCheckBound: 48 * time.Hour}, quietLogger(), workflowtest.Core)
	const root, child = "LEGION-207", "LEGION-209"
	parent := root
	putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"})
	member := record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: &parent, Title: "child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "V"}
	putOutboxIssue(t, pool, records, member)
	second := secondAgentToken(t, child, claim.RoleTester)
	opened := time.Now().UTC().Truncate(time.Microsecond)
	var numbered record.Run
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		runs, err := records.OpenRuns(ctx, tx, []string{child})
		if err != nil {
			return err
		}
		prior, found := recordtest.RunOfRole(runs, child, claim.RoleTester)
		if !found {
			return errors.New("the child at testing has no open tester run")
		}
		numbered, err = restartRun(ctx, tx, records, prior, second,
			record.RunEntry{Entry: 2, Task: "Test the change.", Given: "Test the change."}, opened)
		return err
	}); err != nil {
		t.Fatalf("seed the numbered tester run of %s: %v", child, err)
	}
	member.Phase, member.Status = phase.Done, "done"
	putOutboxIssue(t, pool, records, member)
	putProductionCheck(t, pool, records, record.ProductionCheck{Issue: child, Project: "LEGION", Tree: root, Repo: "acme/widgets",
		Number: 42, MergeSHA: "merge-42", Role: claim.RoleTester, OpenedAt: opened, BoundAt: opened.Add(48 * time.Hour),
		Looks: 1, LookOpen: true, OpenedGeneration: 1})
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		ended, found, err := records.Run(ctx, tx, numbered.Ref)
		if err != nil {
			return err
		}
		if !found || ended.Mark != record.RunEnded || ended.Claim != second {
			t.Fatalf("the done child's tester run = %+v (found %t), want it ended on the numbered claim %s", ended, found, second)
		}
		return engine.RetireOpenLook(ctx, tx, child)
	}); err != nil {
		t.Fatalf("RetireOpenLook = %v", err)
	}
	if !outboxReaches(t, pool, child, "retire_look", second) {
		t.Fatalf("no retire_look row of %s names the second claim %s: retireLook must name the claim that works the check's step", child, second)
	}
	if own := mustClaimToken(t, child, claim.RoleTester); outboxReaches(t, pool, child, "retire_look", own) {
		t.Fatalf("retireLook named the role's own claim %s instead of the ended run's numbered claim %s", own, second)
	}
}

// removeWorkspaceWaitsForSecondClaim seeds a lingering tree whose child holds two implementer
// claims — the role's own, retired, and a numbered agent's, still running — and checks that the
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
	ownM, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: own, Project: "legion", Tree: root, Issue: child, Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create own claim: %v", err)
	}
	if err := ownM.Handle(ctx, supervise.RequestTreeClose{Claim: own}); err != nil {
		t.Fatalf("retire own claim: %v", err)
	}
	second := secondAgentToken(t, child, claim.RoleImplementer)
	if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: second, Project: "legion", Tree: root, Issue: child, Role: claim.RoleImplementer, State: supervise.StateQueued}, ""); err != nil {
		t.Fatalf("create second claim: %v", err)
	}
	removals := 0
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		trees: outboxTreeStore(t, pool, root), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts: outboxActs{remove: func(context.Context, workspace.Workspace, sync.Locker) error { removals++; return nil }}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	payload := record.WorkspaceRemove{Linger: 4, Tree: root}
	issue, err := runner.issue(ctx, child)
	if err != nil {
		t.Fatal(err)
	}
	err = runner.removeWorkspace(ctx, mustOutboxRow(t, child, payload, now), payload, issue)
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

// retireUnstartedReachesSecondClaim stores two claims of the implementer of an issue that has left
// the workflow, done, before any start ran against either — the role's own and a numbered agent's,
// each unstarted (supervise.Claim.Unstarted) — and runs a workflow start of another role of the
// issue, as TestAStartOfALeftIssueLeavesARetrosUnstartedClaimAlone does. The start's fence retires
// each claim no start has run against of an issue that no longer stands
// (retireUnstartedOfLeftIssue), as a tree close retires it, so both claims are retired. A read of
// the issue's unstarted claims narrowed to the role's own token retires the own claim alone: the
// numbered agent's claim, stored after the leave read the claims it closes, is left queued, and
// the tree's cleanup waits for it.
func retireUnstartedReachesSecondClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "done"}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	own := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	second := secondAgentToken(t, issue.Key, claim.RoleImplementer)
	machines := make(map[claim.Token]*supervise.Machine, 2)
	for _, token := range []claim.Token{own, second} {
		machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
			Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
		if err != nil {
			t.Fatalf("create the claim %s: %v", token, err)
		}
		if !machine.Claim().Unstarted() {
			t.Fatalf("the fresh claim %s is not unstarted: %+v", token, machine.Claim())
		}
		machines[token] = machine
	}
	runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, notices: &outboxPublisher{},
		trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleReviewer, Phase: phase.Reviewing,
		Entry: 1, Task: "Review.", Generation: 1, Agent: earlierAgent}, time.Now())
	row.ID = 90
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("the reviewer start of the left issue %s = %v, want it finished without acting", issue.Key, err)
	}
	if got := machines[own].Claim(); got.State != supervise.StateRetired {
		t.Fatalf("the role's own unstarted claim %s of the left issue %s is %s, want retired: the start's fence retires each claim no start has run against",
			own, issue.Key, got.State)
	}
	if got := machines[second].Claim(); got.State != supervise.StateRetired {
		t.Fatalf("the second unstarted claim %s of the left issue %s is %s, want retired: retireUnstartedOfLeftIssue must retire every unstarted claim of the role",
			second, issue.Key, got.State)
	}
}

// releaseReachesSecondClaim seeds a pod whose implementer role holds two idle claims — the role's
// own and a numbered agent's — and checks that the idle release suspends the second as released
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

// twoReleasedImplementers stores, on the pause rig's issue in implementing, two claims of the
// implementer left `released` by an idle release — the role's own and a numbered agent's, each
// having served and been given the role's entry 1 — and records the numbered agent's claim on the
// open run of the implementer's step (seedStepWorker), so the second claim is the step's worker and
// the role's own claim works no step. It answers the two tokens.
func twoReleasedImplementers(t *testing.T, r *pauseRig) (own, second claim.Token) {
	t.Helper()
	own, second = mustClaimToken(t, pauseIssue, claim.RoleImplementer), secondAgentToken(t, pauseIssue, claim.RoleImplementer)
	for _, token := range []claim.Token{own, second} {
		c := r.claim(claim.RoleImplementer, supervise.StateSuspended)
		c.Token, c.ServedEntry, c.GivenEntry = token, 1, 1
		r.putClaim(c)
	}
	seedStepWorker(t, r.pool, pauseIssue, claim.RoleImplementer, second)
	return own, second
}

// armBackstopsReachesSecondClaim seeds two released claims of the implementer, the numbered agent's
// the worker of the open step (twoReleasedImplementers), and runs a completed release's arming of
// its backstops (armBackstops), as TestTheRolesBackstopIsTheStepWorkersAndASuspendOfTheOtherClaimKeepsIt
// does: each released claim of the issue (store.ReleasedClaimsIn) is read whole by its own token and
// asked whether it works an open step and owes it (armBackstop, getsBackstop). So the second claim's
// backstop is armed and the role's own claim, which works no step, gets none. A read of each
// released claim narrowed to the role's own token asks the own claim's run for both, which works no
// step, and arms no backstop: the second claim's pod would not come back for the work it owes.
func armBackstopsReachesSecondClaim(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	_, second := twoReleasedImplementers(t, r)
	runner := &outbox{pool: r.pool, records: r.pauses.records, trees: r.st, project: "legion", backstop: time.Hour,
		now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	issue, err := runner.issue(r.ctx, pauseIssue)
	if err != nil {
		t.Fatalf("read %s as the teardown does: %v", pauseIssue, err)
	}
	if err := runner.armBackstops(r.ctx, issue); err != nil {
		t.Fatalf("arm the backstops of %s's release: %v", pauseIssue, err)
	}
	if got, want := openBackstopTokens(t, r.pool, pauseIssue), []string{string(second)}; !slices.Equal(got, want) {
		t.Fatalf("the release of %s armed the backstops %q, want %q: the second claim of the role, which works the step, and not the role's own claim",
			pauseIssue, got, want)
	}
}

// pausedCancelReachesSecondClaim seeds two released claims of the implementer, the numbered agent's
// the worker of the open step (twoReleasedImplementers), both named in the issue's release mark,
// and cancels that release once the project's pause has overtaken it, through the outbox's own
// cancel (cancelRelease, with the rig's backstop). A paused cancel records the pause's stop of each
// claim the release left released (stopReleasedForPause) and arms the backstop of each of those
// claims that is the worker of one of the issue's open steps (pausedCancel's OpenWorkers: the claim
// of each open step's open run, workflow.StepWorker) and owes it (getsBackstop). So both claims are
// recorded stopped, and the second claim alone gets its backstop. A read of each open step's worker
// narrowed to the role's own token names the own claim, which works no step, and arms no backstop:
// the second claim's pod would not come back once the pause ends.
func pausedCancelReachesSecondClaim(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	own, second := twoReleasedImplementers(t, r)
	if _, err := r.pool.Exec(r.ctx, `insert into issue_releases
		(project, issue, generation, first_row, boundary_row, last_row, started_row, role, suspended, marked_at)
		values ('legion', $1, 1, 18, 20, 22, 0, $2, $3, now())`,
		pauseIssue, string(claim.RoleImplementer), []string{string(own), string(second)}); err != nil {
		t.Fatalf("mark the release of %s: %v", pauseIssue, err)
	}
	held := r.pauseLegion()
	r.cancelRelease()
	for _, token := range []claim.Token{own, second} {
		if got := r.stopsOf(held.ID, token); len(got) != 1 || got[0] != (pauseStopRecord{end: store.PauseStopStopped}) {
			t.Fatalf("the stops of %s under pause %d = %+v, want one stopped and owed no launch: the cancel records the pause's stop of each claim its release left released",
				token, held.ID, got)
		}
	}
	if got, want := openBackstopTokens(t, r.pool, pauseIssue), []string{string(second)}; !slices.Equal(got, want) {
		t.Fatalf("the paused cancel of %s's release armed the backstops %q, want %q: the second claim of the role, the open step's worker, and not the role's own claim",
			pauseIssue, got, want)
	}
}

// removeTaskCopyWaitsForSecondClaim seeds the copy rig's issue with two claims of its
// implementer: the role's own, queued and holding no delivery, and a numbered agent's, started on
// the branch of task b by a start that names its claim, so its pending
// delivery is on that branch. The removal of b's working copy (removeTaskCopy) waits while any
// claim of the issue that is not retired holds a pending delivery on the branch, so it waits on
// the second claim and removes nothing. A guard narrowed to the role's own token sees only the own
// claim, which holds no delivery there, and removes the copy the second claim's turn works in.
func removeTaskCopyWaitsForSecondClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newCopyRig(t, copyIssue, "a")
	sup := rig.runner.supervisor
	own := mustClaimToken(t, copyIssue.Key, claim.RoleImplementer)
	if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: own, Project: "legion", Tree: copyIssue.Tree, Issue: copyIssue.Key,
		Role: claim.RoleImplementer, State: supervise.StateQueued}, ""); err != nil {
		t.Fatalf("create the own claim %s: %v", own, err)
	}
	const branch = "legion/LEGION-208.b"
	second := secondAgentToken(t, copyIssue.Key, claim.RoleImplementer)
	start := mustOutboxRow(t, copyIssue.Key, record.SuperviseRequest{Op: "start", Tree: copyIssue.Tree, Role: claim.RoleImplementer,
		Claim: second, Task: "Build b.", Generation: 1, Branch: branch}, time.Now())
	start.ID = 1
	if err := rig.runner.execute(ctx, start); err != nil {
		t.Fatalf("start the second claim %s on b's branch: %v", second, err)
	}
	machine, found := sup.Machine(second)
	if !found || machine.Claim().Pending == nil || machine.Claim().Pending.Branch != branch {
		t.Fatalf("premise: the second claim %s holds a pending delivery on %s, found %t", second, branch, found)
	}
	if ownMachine, found := sup.Machine(own); !found || ownMachine.Claim().Pending != nil {
		t.Fatalf("premise: the own claim %s stands with no pending delivery, found %t", own, found)
	}
	row := rig.enqueue(t, copyIssue.Key, record.TaskCopyRemove{Task: "b", Branch: branch})
	err := rig.runner.execute(ctx, row)
	if !errors.Is(err, wait.ErrWaiting) || len(rig.removed) != 0 {
		t.Fatalf("the removal of b's working copy = %v (removed %+v), want a wait and nothing removed while the second claim %s holds a delivery on %s",
			err, rig.removed, second, branch)
	}
	if !strings.Contains(err.Error(), string(second)) {
		t.Fatalf("the removal of b's working copy waits on %v, want it to name the second claim %s", err, second)
	}
}

// pauseCatchUpReachesSecondClaim seeds the pause rig's issue with the role's own implementer
// claim stored idle, so the pause's transaction asks its stop, and two live machines of the
// implementer: the role's own and a numbered agent's, a launch that passed the gate before the
// pause's flag was set and that the store does not hold, so the transaction names no stop of it.
// The catch-up once the pause committed (projectPause.Paused) asks the stop of each live machine's
// claim the transaction did not name, by its token, so it asks the second claim's stop, a stop row
// and a `pause_stop` row naming the claim, and leaves the own claim with the one stop its
// transaction asked. A read of the stops already asked by the role's own token reads the second
// claim as asked, and it runs on through the pause.
func pauseCatchUpReachesSecondClaim(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleImplementer)
	sup, _ := r.supervisor()
	r.pauses.supervisor = sup
	own := launchedClaim(t, sup, pauseIssue, pauseIssue, claim.RoleImplementer)
	second := secondAgentClaim(t, sup, pauseIssue, pauseIssue, claim.RoleImplementer)
	held, asked, err := r.st.Pause(r.ctx, store.PauseRequest{Project: "LEGION", By: pauseOperator, Reason: "the model provider is down",
		At: time.Now(), StopRow: pause.StopRow})
	if err != nil {
		t.Fatalf("pause LEGION: %v", err)
	}
	if len(asked) != 1 || asked[0].Claim != own {
		t.Fatalf("premise: the pause's transaction asked the stops %+v, want the role's own claim %s alone", asked, own)
	}
	if err := r.pauses.service.Refresh(r.ctx); err != nil {
		t.Fatalf("set the pause's flag: %v", err)
	}
	r.pauses.Paused(r.ctx, held, asked)
	if got := r.stopsOf(held.ID, second); len(got) != 1 {
		t.Fatalf("the stops of the second claim %s under pause %d = %+v, want the one the catch-up asked: it asks the stop of every live claim the transaction did not name",
			second, held.ID, got)
	}
	if !outboxReaches(t, r.pool, pauseIssue, "pause_stop", second) {
		t.Fatalf("no pause_stop row of %s names the second claim %s: the catch-up's stop must name the claim it stops", pauseIssue, second)
	}
	if got := r.stopsOf(held.ID, own); len(got) != 1 {
		t.Fatalf("the stops of the role's own claim %s under pause %d = %+v, want the one its transaction asked", own, held.ID, got)
	}
}
