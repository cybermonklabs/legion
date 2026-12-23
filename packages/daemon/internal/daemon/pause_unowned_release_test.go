package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// Once a project's pause has ended, the unowned release takes a pod the pause's hold still stands
// on where nothing uses it any more (store's unusedPausePod), with no role started first. The
// pod's launcher reads every head of the disk (record.IssueWorkspaceCheck.AllHeads): a clean read
// lets the release delete a pod-owned disk and ends the hold as deleted, and a read that finds work
// or fails keeps the pod under the unowned_ hold of what it found, with no notice that would wake
// the architect the pause stopped. A Sandbox that keeps its volume is released with no read: it is
// suspended, and its volume stays.
func TestTheUnownedSweepReleasesAnUnusedPodAfterItsPauseEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		kept   bool
		work   runtime.WorkspaceWork
		unread bool
		want   string
	}{
		{name: "a clean pod-owned disk", want: "deleted"},
		{name: "unpushed work on a pod-owned disk", work: runtime.WorkspaceWork{Changed: true}, want: "Running"},
		{name: "an unreadable pod-owned disk", unread: true, want: "Running"},
		{name: "a Sandbox-owned disk is kept with its session", kept: true, unread: true, want: "Suspended"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIdleRig(t)
			var logs logtest.Buffer
			rig.runner.log = slog.New(slog.NewJSONHandler(&logs, nil))
			ctx := context.Background()
			pausedUnusedPod(t, rig)
			if tc.kept {
				rig.rt.ScriptKeptVolume(rig.issue.Key, time.Now().Add(-time.Hour))
			}
			name := sandbox.SandboxName(rig.token)
			object := issueSandbox(name, "sandbox-uid", rig.issue.Tree, rig.issue.Key)
			if tc.kept {
				object = keptIssueSandbox(name, "sandbox-uid", rig.issue.Tree, rig.issue.Key, "Running")
			}
			if !tc.kept {
				object["spec"].(map[string]any)["podTemplate"] = map[string]any{"spec": map[string]any{}}
			}
			api := newIssueSandboxAPI(object)
			api.reconcile()
			api.run(t)
			if !api.pod(name) {
				t.Fatal("the fixture did not start the pod whose removal it tests")
			}
			rt := issueSandboxRuntime(t, api, rig.st)
			rig.sup.deps.Runtime = &sandboxTeardowns{releaseRuntime: rig.rt, sandboxes: rt}
			rig.rt.ScriptWorkspaceWork(rig.issue.Key, tc.work)
			if tc.unread {
				rig.rt.FailWorkspaceWork(rig.issue.Key, errors.New("the launcher cannot read the workspace"))
			}
			rig.w.releaseUnownedPods(ctx)
			rig.drain(t)
			for _, call := range rig.rt.CallsOf("PodWorkspaceWork") {
				if !call.AllHeads {
					t.Fatal("the post-pause release requested only the ordinary workspace read")
				}
			}
			if got := api.mode(name); got != tc.want {
				t.Fatalf("Sandbox after the post-pause sweep = %s, want %s", got, tc.want)
			}
			api.reconcile()
			if got, want := api.pod(name), tc.want == "Running"; got != want {
				t.Fatalf("pod present after sweep = %t, want %t", got, want)
			}
			end := podHoldEnd(t, rig.pool, rig.issue.Key)
			if tc.want == "Running" {
				if end != "" {
					t.Fatalf("the pod was kept but its pause hold ended %q", end)
				}
				if len(rig.rt.CallsOf("PodWorkspaceWork")) == 0 {
					t.Fatal("the sweep never tried the launcher's workspace read")
				}
				var reason string
				if err := rig.pool.QueryRow(ctx, `select reason from pod_holds where issue = $1 and not ended`, rig.issue.Key).Scan(&reason); err != nil {
					t.Fatal(err)
				}
				want := "unowned_unpushed_work"
				if tc.unread {
					want = "unowned_workspace_unread"
				}
				if reason != want {
					t.Fatalf("decline reason = %q, want %q", reason, want)
				}
				var notices int
				if err := rig.pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'workspace-kept'`, rig.issue.Key).Scan(&notices); err != nil {
					t.Fatal(err)
				}
				if notices != 0 {
					t.Fatalf("queued %d workspace-kept notices, want no architect woken for a post-pause read", notices)
				}
			} else {
				if text := logs.String(); !strings.Contains(text, "outbox: released the pod of an issue no role can use") ||
					!strings.Contains(text, "architect=suspended") || !strings.Contains(text, "implementer=suspended") {
					t.Fatalf("the post-pause teardown did not log the release with the stopped claim states: %s", text)
				}
				if end != string(store.PausePodHoldDeleted) {
					t.Fatalf("the released pod's pause hold ended %q, want deleted", end)
				}
				if tc.kept && api.uid(name) != "sandbox-uid" {
					t.Fatal("the release replaced the Sandbox that owns the session disk")
				}
			}
			api.requireServed(t)
		})
	}
}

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

// An update round recorded on a claim of the pod keeps a pod a pause's hold stands on, though the
// store reads it as unused: the round's own read decides the pod (workflow.UnownedPodRelease), so
// the release marks nothing and records the pause's hold.
func TestThePostPauseSweepKeepsAPodStillNeededByAClaim(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	pausedUnusedPod(t, rig)
	if _, err := rig.pool.Exec(context.Background(), `update claims set update_round = 'pod:still-open' where token = $1`, string(rig.token)); err != nil {
		t.Fatal(err)
	}
	if got := rig.queuedBy(t, func() { rig.w.releaseUnownedPods(context.Background()) }); len(got) != 0 {
		t.Fatalf("queued %v for a pod that is still needed", got)
	}
	var reason string
	if err := rig.pool.QueryRow(context.Background(), `select reason from pod_holds where issue = $1 and not ended`, rig.issue.Key).Scan(&reason); err != nil {
		t.Fatalf("read the pod's standing hold: %v", err)
	}
	if want := workflow.IdleHoldUnownedPauseHeld.String(); reason != want {
		t.Fatalf("the pod is kept under %q, want %q", reason, want)
	}
}

// After resume, openPodUpdateUnderLimits admits the controller's request over an
// unused pause-held pod. This writes the state its machine can record while the
// unowned release's workspace read is in flight; the teardown must then cancel.
func TestThePostPauseTeardownKeepsARoundOpenedAfterItsWorkspaceCheck(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	pausedUnusedPod(t, rig)
	rig.w.releaseUnownedPods(context.Background())
	if !rig.marked(t) {
		t.Fatal("the post-pause pass never marked its release")
	}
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

func TestTheUnownedSweepKeepsThePodWhileTheProjectIsPaused(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	pausedUnusedPod(t, rig)
	openLegionPause(t, rig.pool, time.Now().UTC())
	if queued := rig.queuedBy(t, func() { rig.w.releaseUnownedPods(context.Background()) }); len(queued) != 0 {
		t.Fatalf("the paused pass queued %v", queued)
	}
}

// pausedOwedLackedPod puts the rig's issue in the state left by a resume whose pause owed a launch
// only to role, a role the issue's live pod was built without, and runs the resume's endLiveHolds.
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

// After a resume where a pause's hold owes a launch only to roles the pod was built without, the
// hold stays standing so the unowned release reads every head of the disk (AllHeads true), while
// the unowned release, the update round and the start's fence all read the standing hold as unused
// from the latest pause's end. An owed launch to a role the pod has keeps all three reading it used.
func TestTheUnownedReleaseReadsAllHeadsOfAHeldPodOwedOnlyLackedRoles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const checker = claim.Role("checker")

	t.Run("only lacked roles owed", func(t *testing.T) {
		t.Parallel()
		rig := newIdleRig(t)
		pausedOwedLackedPod(t, rig, checker)

		if _, stands, err := rig.st.PausePodHoldOf(ctx, "LEGION", rig.issue.Key); err != nil || !stands {
			t.Errorf("after the resume, the hold stands = %t, %v; want it left standing", stands, err)
		}

		rig.w.releaseUnownedPods(ctx)
		if !rig.marked(t) {
			t.Fatalf("the unowned release did not release the held pod owed only lacked roles")
		}
		var payload []byte
		if err := rig.pool.QueryRow(ctx, `select payload from outbox where issue = $1 and kind = $2`,
			rig.issue.Key, string(record.OutboxKindIssueBundle)).Scan(&payload); err != nil {
			t.Fatalf("read the marked workspace check row: %v", err)
		}
		var check record.IssueWorkspaceCheck
		if err := json.Unmarshal(payload, &check); err != nil {
			t.Fatalf("decode the marked workspace check row: %v", err)
		}
		if !check.Launcher || !check.AllHeads {
			t.Errorf("marked workspace check = (Launcher=%t, AllHeads=%t), want both true", check.Launcher, check.AllHeads)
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

	t.Run("the round and the fence agree with the release, and an owed role the pod has keeps all three used", func(t *testing.T) {
		t.Parallel()
		rig := newIdleRig(t)
		pause, ended := pausedOwedLackedPod(t, rig, checker)
		s := &supervision{cfg: config.Config{Project: "LEGION"}, supervisor: rig.sup}

		holds, err := s.podPauseHolds(ctx, "", nil, time.Now().UTC())
		if err != nil || len(holds[rig.issue.Key].holds) != 1 {
			t.Fatalf("podPauseHolds = %+v, %v; want the one standing hold", holds[rig.issue.Key], err)
		}
		if of := holds[rig.issue.Key].holds; of.held() || !of.unused() || !of[0].UnusedSince.Equal(ended) {
			t.Errorf("podPauseHolds for lacked role alone = %+v (held=%t, unused=%t), want unused since %s",
				of, of.held(), of.unused(), ended)
		}
		rig.runner.idleReleases = false
		notice, holdCheck, err := rig.runner.podlessWaitNotice(ctx, rig.issue.Key, checker, releasedPodUID, "before the issue's plan named "+string(checker), true)
		if err != nil || notice.Kind != record.PodWaitHeldNotice || !holdCheck {
			t.Errorf("podlessWaitNotice for lacked role alone = %+v, %t, %v; want a %s notice that holds the check", notice, holdCheck, err, record.PodWaitHeldNotice)
		}

		if _, err := rig.pool.Exec(ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at, clock_at, pause_id)
			values (0, 'legion', $1, $2, $6, $3, $4, $4, $5)`, rig.issue.Key, string(claim.RoleImplementer), pods.WakePause, ended, pause, "legion-legion-"+strings.ToLower(rig.issue.Key)+"-"+string(claim.RoleImplementer)); err != nil {
			t.Fatalf("owe implementer a launch: %v", err)
		}
		holds, err = s.podPauseHolds(ctx, "", nil, time.Now().UTC())
		if err != nil || len(holds[rig.issue.Key].holds) != 1 {
			t.Fatalf("podPauseHolds with implementer owed = %+v, %v", holds[rig.issue.Key], err)
		}
		if of := holds[rig.issue.Key].holds; !of.held() || of.unused() {
			t.Errorf("podPauseHolds with implementer owed = %+v (held=%t, unused=%t), want held and not unused",
				of, of.held(), of.unused())
		}
		if notice, holdCheck, err := rig.runner.podlessWaitNotice(ctx, rig.issue.Key, checker, releasedPodUID, "before the issue's plan named "+string(checker), true); err != nil || notice.Kind != "" || holdCheck {
			t.Errorf("podlessWaitNotice with implementer owed = %+v, %t, %v; want no notice while the hold stays used", notice, holdCheck, err)
		}
		rig.w.releaseUnownedPods(ctx)
		if rig.marked(t) {
			t.Fatalf("the unowned release marked a release while a role the pod has is still owed a launch")
		}
		var reason string
		if err := rig.pool.QueryRow(ctx, `select reason from pod_holds where issue = $1 and not ended`, rig.issue.Key).Scan(&reason); err != nil {
			t.Fatalf("read the pod's hold streak: %v", err)
		}
		if want := workflow.IdleHoldUnownedPauseHeld.String(); reason != want {
			t.Errorf("the pod is kept under %q, want %q", reason, want)
		}
	})
}
