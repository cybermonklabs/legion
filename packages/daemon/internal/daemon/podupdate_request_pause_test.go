package daemon

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

// After the resume, a hold that a claim recording the pod still needs refuses a controller's round:
// here both claims of the held pod are live, so each records the pod and may run, and the request
// is refused POD_HELD_BY_PAUSE and posts and charges nothing. TestTheControllerOpensARoundOverAnUnusedPostPausePod
// makes the same request over a held pod that nothing needs any more.
func TestPodUpdateTheControllerAsksForOverAPodAPauseHoldsIsRefusedAndPostsNothing(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	pause := openLegionPause(t, rig.pool, podUpdateStart.Add(-time.Hour))
	holdLegionPod(t, rig.st, pause, podUpdateIssue, podUpdateStart.Add(-time.Hour))
	endLegionPause(t, rig.pool, pause, podUpdateStart.Add(-time.Minute))

	refusal := route.refused(podUpdateIssue, http.StatusConflict, "POD_HELD_BY_PAUSE")
	if !strings.Contains(refusal, "a project's pause holds pod "+podUpdatePod+" of "+podUpdateIssue+", which a claim of the issue records, and the hold is still needed") {
		t.Errorf("the refusal says %q, want it to name the pause's hold of pod %s", refusal, podUpdatePod)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		rig.settle(role)
		if c := rig.claimOf(role); c.UpdateRound != "" {
			t.Errorf("the %s records round %q after the refused request, want none", role, c.UpdateRound)
		}
	}
	if opened, inFlight := charged(rig.s); !opened.IsZero() || len(inFlight) != 0 {
		t.Errorf("the refused request charged an opening at %v, in flight %v, want nothing charged", opened, inFlight)
	}
	if asks := rig.rows(record.OutboxKindUpdateAsk); len(asks) != 0 {
		t.Errorf("the refused request queued %d asks, want none", len(asks))
	}
}

// After the resume, a held pod that no claim records and that a delivery the pause held still
// needs is refused NO_POD, not POD_HELD_BY_PAUSE: the request reads the runtime's pod of the issue
// only for a hold that nothing needs, so no pod reaches the pause's refusal. Here the pause
// stopped the architect, the issue's one claim, and a role message to it that the pause held
// waits for its next attempt; the runtime holds the issue's pod all the while.
func TestAPostPauseHoldAHeldDeliveryStillNeedsIsRefusedNoPod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleArchitect))
	architect := rig.tokens[claim.RoleArchitect]
	pause := openLegionPause(t, rig.pool, podUpdateStart.Add(-time.Hour))
	holdLegionPod(t, rig.st, pause, podUpdateIssue, podUpdateStart.Add(-time.Hour))
	rig.suspendBy(claim.RoleArchitect, supervise.SuspendedByReleased)
	if _, err := rig.pool.Exec(rig.ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, held_by_pause)
		values ('role_message', $1, $2, 1, now() + interval '1 hour', 'holder_lapsed: gone', $3)`,
		podUpdateIssue, `{"role":"`+string(architect)+`","body":"the checks settled"}`, pause); err != nil {
		t.Fatalf("queue the role message the pause held: %v", err)
	}
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	endLegionPause(t, rig.pool, pause, podUpdateStart.Add(-time.Minute))

	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	route.refused(podUpdateIssue, http.StatusNotFound, "NO_POD")
	if c := rig.claimOf(claim.RoleArchitect); c.UpdateRound != "" {
		t.Errorf("the architect records round %q after the refused request, want none", c.UpdateRound)
	}
	if opened, inFlight := charged(rig.s); !opened.IsZero() || len(inFlight) != 0 {
		t.Errorf("the refused request charged an opening at %v, in flight %v, want nothing charged", opened, inFlight)
	}
}

// The controller's round over a pod that a project's pause held, after the pause has ended and while
// no role uses the pod, reads every head of the pod's disk, replaces the pod and starts no role. The
// pause's stop of the architect kept that pod, and the replacement takes it and ends the pause's
// hold as `deleted`. So the architect's next wake is told in a release's words that its pod went
// (workflow.WakeTask, StoppedByRelease), and not, in the pause's words, that its pod and its
// workspace are as it left them (StoppedByPause), which the architect read before the round.
func TestTheControllerOpensARoundOverAnUnusedPostPausePod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleArchitect))
	architect := rig.tokens[claim.RoleArchitect]
	pause := openLegionPause(t, rig.pool, podUpdateStart.Add(-time.Hour))
	holdLegionPod(t, rig.st, pause, podUpdateIssue, podUpdateStart.Add(-time.Hour))
	rig.suspendBy(claim.RoleArchitect, supervise.SuspendedByReleased)
	// The pause's stop of the architect, at the moment its hold began, as the stop transaction
	// records the two (store.RecordPauseStopTx).
	if _, err := rig.pool.Exec(rig.ctx, `insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at, ended_at, ended_as)
		values ($1, 'LEGION', $2, $3, 'architect', $4, $4, $5)`, pause, string(architect), podUpdateIssue,
		podUpdateStart.Add(-time.Hour), string(store.PauseStopStopped)); err != nil {
		t.Fatalf("record the pause's stop of the architect: %v", err)
	}
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	endLegionPause(t, rig.pool, pause, podUpdateStart.Add(-time.Minute))
	stopping := func() int64 {
		t.Helper()
		var stopping int64
		if err := store.Transact(rig.ctx, rig.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			stopping, err = store.StoppingPauseTx(ctx, tx, podUpdateProject, podUpdateIssue, architect)
			return err
		}); err != nil {
			t.Fatalf("read the pause that stopped the architect: %v", err)
		}
		return stopping
	}
	if got := stopping(); got != pause {
		t.Fatalf("before the round a wake of the architect reads pause %d as what stopped it, want %d", got, pause)
	}

	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	route.answered(podUpdateIssue, requestedRound)
	rig.awaitRound(claim.RoleArchitect, podUpdateRound)
	rig.awaitSwept(claim.RoleArchitect, "the requested unused pod's round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if calls := rig.rt.CallsOf("ReplaceIssuePod"); len(calls) != 1 {
		t.Fatalf("requested unused pod replacements = %+v, want one", calls)
	}
	if calls := rig.rt.CallsOf("PodWorkspaceWork"); len(calls) != 1 || !calls[0].AllHeads {
		t.Fatalf("requested unused pod disk reads = %+v, want one all-head read", calls)
	}
	if calls := len(rig.rt.CallsOf("Spawn")) + len(rig.rt.CallsOf("Resume")); calls != 0 {
		t.Fatalf("request started %d roles, want none", calls)
	}
	if end := podHoldEnd(t, rig.pool, podUpdateIssue); end != string(store.PausePodHoldDeleted) {
		t.Fatalf("the pause's hold of the replaced pod ended %q, want %q", end, store.PausePodHoldDeleted)
	}

	tables, err := rig.st.PodRecordsOf(podUpdateProject)
	if err != nil {
		t.Fatalf("read the pod tables: %v", err)
	}
	engine := workflow.New(rig.records, workflow.Config{Project: podUpdateProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Pods: tables, Clock: rig.clock.Now}, quietLogger())
	const report = "role-message-after-the-round"
	if result, err := intake.ApplyFact(rig.ctx, rig.pool, "wake", report, intake.ListenerWake{Kind: intake.ListenerWakeRole,
		Role: string(architect), At: rig.clock.Now(), Report: report}, engine); err != nil || result.Refusal != nil {
		t.Fatalf("apply the listener's report of a role message to the architect = %#v, %v", result, err)
	}
	var task string
	if err := rig.pool.QueryRow(rig.ctx, `select payload->>'task' from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'architect' order by id desc limit 1`, podUpdateIssue).Scan(&task); err != nil {
		t.Fatalf("read the start of the architect's wake: %v", err)
	}
	if want := workflow.WakeTask(pods.WakeRoleMessage, string(architect), workflow.StoppedByRelease); task != want {
		t.Fatalf("the task of the architect's wake after the round = %q, want %q: the round took the pod the pause kept (the pause's words are %q)",
			task, want, workflow.WakeTask(pods.WakeRoleMessage, string(architect), workflow.StoppedByPause))
	}
}
