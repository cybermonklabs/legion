package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func pausedUnusedPod(t *testing.T, rig *idleRig) {
	t.Helper()
	rig.releasedArchitect(t)
	at := time.Now().UTC().Add(-time.Hour)
	pause := openLegionPause(t, rig.pool, at)
	holdLegionPod(t, rig.st, pause, rig.issue.Key, at)
	endLegionPause(t, rig.pool, pause, at.Add(time.Minute))
	if _, err := rig.pool.Exec(context.Background(), `update claims set state = 'suspended', suspended_by = 'released', locator = null,
		updated_at = now() - interval '30 minutes' where token = $1`, string(rig.token)); err != nil {
		t.Fatal(err)
	}
}

func TestThePostPauseTeardownKeepsARoundOpenedAfterItsWorkspaceCheck(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	pausedUnusedPod(t, rig)
	seedHistoricalUnownedRelease(t, rig.w, rig.issue.Key)
	checked := make(chan error, 1)
	rig.rt.afterPodRead = func() {
		_, err := rig.pool.Exec(context.Background(), `update claims set update_round = 'pod:new-round' where token = $1`, string(rig.token))
		checked <- err
	}
	rig.drain(t)
	select {
	case err := <-checked:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("the teardown test never reached the workspace read")
	}
	if rig.marked(t) {
		t.Fatal("the cancelled release left a stale workspace check in flight")
	}
	if end := podHoldEnd(t, rig.pool, rig.issue.Key); end != "" {
		t.Fatalf("the round's pod hold ended %q", end)
	}
	if _, taken := rig.rt.reads(); taken != 0 {
		t.Fatalf("teardown took %d pods, want none while the update round is open", taken)
	}
}

func pausedOwedLackedPod(t *testing.T, rig *idleRig, role claim.Role) (int64, time.Time) {
	t.Helper()
	ctx := context.Background()
	rig.rt.lacks = map[claim.Role]string{role: releasedPodUID}
	rig.releasedArchitect(t)
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	pause := openLegionPause(t, rig.pool, at)
	holdLegionPod(t, rig.st, pause, rig.issue.Key, at)
	ended := at.Add(time.Minute)
	if _, err := rig.pool.Exec(ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at, clock_at, pause_id)
		values (0, 'legion', $1, $2, $6, $3, $4, $4, $5)`, rig.issue.Key, string(role), pods.WakePause, ended, pause, "legion-legion-"+strings.ToLower(rig.issue.Key)+"-"+string(role)); err != nil {
		t.Fatalf("owe %s a launch: %v", role, err)
	}
	endLegionPause(t, rig.pool, pause, ended)
	if _, err := rig.pool.Exec(ctx, `update claims set state = 'suspended', suspended_by = 'released', locator = null,
		updated_at = now() - interval '30 minutes' where token = $1`, string(rig.token)); err != nil {
		t.Fatal(err)
	}
	p := &projectPause{store: rig.st, project: "LEGION", token: "legion", now: time.Now, log: quietLogger(), supervisor: rig.sup}
	p.endLiveHolds(ctx, store.Pause{ID: pause, Project: "LEGION"})
	return pause, ended
}

func TestTheUnownedReleaseReadsAllHeadsOfAHeldPodOwedOnlyLackedRoles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const checker = claim.Role("checker")

	t.Run("historical workspace check reads all heads", func(t *testing.T) {
		t.Parallel()
		rig := newIdleRig(t)
		pausedOwedLackedPod(t, rig, checker)
		if _, stands, err := rig.st.PausePodHoldOf(ctx, "LEGION", rig.issue.Key); err != nil || !stands {
			t.Errorf("after the resume, the hold stands = %t, %v; want it left standing", stands, err)
		}
		seedHistoricalUnownedRelease(t, rig.w, rig.issue.Key)
		var payload []byte
		if err := rig.pool.QueryRow(ctx, `select payload from outbox where issue = $1 and kind = $2`,
			rig.issue.Key, string(record.OutboxKindIssueBundle)).Scan(&payload); err != nil {
			t.Fatalf("read the historical workspace check row: %v", err)
		}
		var check record.IssueWorkspaceCheck
		if err := json.Unmarshal(payload, &check); err != nil {
			t.Fatal(err)
		}
		if !check.Launcher || !check.AllHeads {
			t.Errorf("workspace check = (Launcher=%t, AllHeads=%t), want both true", check.Launcher, check.AllHeads)
		}
		rig.drain(t)
		calls := rig.rt.CallsOf("PodWorkspaceWork")
		if len(calls) != 1 || !calls[0].AllHeads {
			t.Errorf("PodWorkspaceWork calls = %+v, want one call with AllHeads true", calls)
		}
		if end := podHoldEnd(t, rig.pool, rig.issue.Key); end != string(store.PausePodHoldDeleted) {
			t.Errorf("the released pod's pause hold ended %q, want %q", end, store.PausePodHoldDeleted)
		}
	})

	t.Run("the round and fence agree on a needed pod", func(t *testing.T) {
		t.Parallel()
		rig := newIdleRig(t)
		pause, ended := pausedOwedLackedPod(t, rig, checker)
		s := &supervision{cfg: config.Config{Project: "LEGION"}, supervisor: rig.sup}
		holds, err := s.podPauseHolds(ctx, nil, time.Now().UTC(), "")
		if err != nil || len(holds[rig.issue.Key]) != 1 {
			t.Fatalf("podPauseHolds = %+v, %v; want the one standing hold", holds[rig.issue.Key], err)
		}
		if of := holds[rig.issue.Key]; of.held() || !of.unused() || !of[0].UnusedSince.Equal(ended) {
			t.Errorf("podPauseHolds for lacked role alone = %+v (held=%t, unused=%t), want unused since %s", of, of.held(), of.unused(), ended)
		}
		notice, err := rig.runner.podlessWaitNotice(ctx, rig.issue.Key, checker, releasedPodUID, "before the deployment defined "+string(checker))
		if err != nil || notice == nil || notice.Kind != record.PodWaitHeldNotice {
			t.Errorf("podlessWaitNotice for lacked role alone = %+v, %v; want a %s notice", notice, err, record.PodWaitHeldNotice)
		}
		if _, err := rig.pool.Exec(ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at, clock_at, pause_id)
			values (0, 'legion', $1, $2, $6, $3, $4, $4, $5)`, rig.issue.Key, string(claim.RoleImplementer), pods.WakePause, ended, pause, "legion-legion-"+strings.ToLower(rig.issue.Key)+"-"+string(claim.RoleImplementer)); err != nil {
			t.Fatalf("owe implementer a launch: %v", err)
		}
		holds, err = s.podPauseHolds(ctx, nil, time.Now().UTC(), "")
		if err != nil || len(holds[rig.issue.Key]) != 1 {
			t.Fatalf("podPauseHolds with implementer owed = %+v, %v", holds[rig.issue.Key], err)
		}
		if of := holds[rig.issue.Key]; !of.held() || of.unused() {
			t.Errorf("podPauseHolds with implementer owed = %+v (held=%t, unused=%t), want held and not unused", of, of.held(), of.unused())
		}
		if notice, err := rig.runner.podlessWaitNotice(ctx, rig.issue.Key, checker, releasedPodUID, "before the deployment defined "+string(checker)); err != nil || notice != nil {
			t.Errorf("podlessWaitNotice with implementer owed = %+v, %v; want nil while the hold stays used", notice, err)
		}
	})
}
