package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

// A role_message a pause held, whose post-resume publish failed, still owes the paused role its
// message. The held row keeps the pod by the pause's rule (store's unusedPausePod), and the unowned
// release reads the pause's hold before the rows that wait for a role (workflow.UnownedPodRelease),
// so it keeps the pod under unowned_pause_held whatever idleWaitingRow counts, and marks no release
// that would take the pod and make the retry look unowed. That such a row keeps the pod used though
// no waiting rule counts it is store's TestAHeldRowKeepsItsPodUsedThoughNoWaitingRuleCountsIt.
func TestAPauseHeldRoleMessageKeepsItsPodAfterAPublishFails(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	pausedUnusedPod(t, rig)
	ctx := context.Background()
	if _, err := rig.pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, held_by_pause)
		values ('role_message', $1, $2, 1, now() + interval '1 minute', 'holder_lapsed: gone',
			(select max(id) from project_pauses where project = 'LEGION'))`, rig.issue.Key,
		`{"role":"`+string(rig.token)+`","body":"the checks settled"}`); err != nil {
		t.Fatal(err)
	}
	rig.w.releaseUnownedPods(ctx)
	if rig.marked(t) {
		t.Fatal("marked a release over the pause-held message's failed publish; its retry would lose the pause's debt")
	}
	var reason string
	if err := rig.pool.QueryRow(ctx, `select reason from pod_holds where issue = $1 and not ended`, rig.issue.Key).Scan(&reason); err != nil {
		t.Fatalf("read the pod's standing hold: %v", err)
	}
	if want := workflow.IdleHoldUnownedPauseHeld.String(); reason != want {
		t.Fatalf("the pod is kept under %q, want %q: a held row keeps its pod by the pause's rule", reason, want)
	}
}

// A teardown can take the pod before its record succeeds. A wake taken in that
// gap reads the pause's stop, but its task must name the release once it records.
func TestAPostPauseReleaseRetellsAWakeTakenAfterThePodWentButBeforeTheRecord(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	pausedUnusedPod(t, rig)
	ctx := context.Background()
	var pause int64
	if err := rig.pool.QueryRow(ctx, `select max(id) from project_pauses where project = 'LEGION'`).Scan(&pause); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at, ended_at, ended_as)
		values ($1, 'LEGION', $2, $3, 'implementer', now() - interval '1 hour', now() - interval '20 minutes', 'stopped')`,
		pause, string(rig.token), rig.issue.Key); err != nil {
		t.Fatal(err)
	}
	rig.w.releaseUnownedPods(ctx)
	holdTeardownBack(t, rig)
	rig.drain(t)
	var teardown record.OutboxRow
	if err := rig.pool.QueryRow(ctx, `select id, kind, issue, payload from outbox where issue = $1 and kind = 'issue_release'`, rig.issue.Key).
		Scan(&teardown.ID, &teardown.Kind, &teardown.Issue, &teardown.Payload); err != nil {
		t.Fatal(err)
	}
	rig.rt.failsAfterAuthorize = 1
	if err := rig.runner.execute(ctx, teardown); err == nil {
		t.Fatal("control: the first teardown did not stop after taking the pod and before its record")
	}
	if !rig.marked(t) || len(rig.records(t).Releases) != 0 {
		t.Fatal("control: the failed teardown left no gap before the release's record")
	}
	if taken, err := rig.st.TakePodWake(ctx, "legion", rig.issue.Key, rig.token, claim.RoleImplementer, pods.WakeChecks, time.Now().UTC(), 0); err != nil || !taken {
		t.Fatalf("take the wake in the record gap = %t, %v", taken, err)
	}
	const detail = "the paused branch's checks settled"
	wake, err := record.NewOutboxRow(rig.issue.Key, record.SuperviseRequest{Op: "start", Tree: rig.issue.Tree,
		Role: claim.RoleImplementer, Generation: 1, Task: workflow.WakeTask(pods.WakeChecks, detail, workflow.StoppedByPause),
		WakeKind: pods.WakeChecks, WakeDetail: detail}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3, 0, now(), '')`, string(wake.Kind), rig.issue.Key, string(wake.Payload)); err != nil {
		t.Fatal(err)
	}
	if err := rig.runner.execute(ctx, teardown); err != nil {
		t.Fatal(err)
	}
	starts := startRequestsOf(t, rig.pool, rig.issue.Key)
	want := workflow.WakeTask(pods.WakeChecks, detail, workflow.StoppedByRelease)
	if len(starts) != 1 || starts[0].Task != want {
		t.Fatalf("wake starts after the release's record = %+v, want one start saying the release took its pod: %q", starts, want)
	}
}
