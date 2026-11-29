package daemon

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The pause keeps disks, not idle sessions: once it ends, an unused pod can go
// through the ordinary launcher's workspace check without waking a role first.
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
			var logs syncBuffer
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
				if text := logs.String(); !strings.Contains(text, `"cause":"post_pause_repair"`) ||
					!strings.Contains(text, "architect=suspended") || !strings.Contains(text, "implementer=suspended") {
					t.Fatalf("the post-pause teardown did not name its cause and the stopped claim states: %s", text)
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
	if end := podHoldEnd(t, rig.pool, rig.issue.Key); end != "" {
		t.Fatalf("the needed pod's hold ended %q", end)
	}
}

// An idle release of the last running role suspends its kept Sandbox and removes
// the pod without deleting its volume or recording a process on the claim.
func TestTheLastIdleRolesReleaseSuspendsAKeptSandbox(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	name := sandbox.SandboxName(rig.token)
	api := newIssueSandboxAPI(keptIssueSandbox(name, "sandbox-uid", rig.issue.Tree, rig.issue.Key, "Running"))
	api.reconcile()
	api.run(t)
	if !api.pod(name) {
		t.Fatal("the fixture did not start the idle role's pod")
	}
	rt := issueSandboxRuntime(t, api, rig.st)
	rig.sup.deps.Runtime = &sandboxTeardowns{releaseRuntime: rig.rt, sandboxes: rt}
	rig.w.releaseIdlePods(context.Background())
	rig.drain(t)
	if got := api.mode(name); got != "Suspended" {
		t.Fatalf("Sandbox after the last role's idle release = %s, want Suspended", got)
	}
	api.reconcile()
	if api.pod(name) {
		t.Fatal("the last role's idle release left its pod running")
	}
	if got := rig.storedClaim(t, rig.token); got.Locator != nil || string(got.State) != "suspended" {
		t.Fatalf("last role after release = %+v", got)
	}
	if api.uid(name) != "sandbox-uid" {
		t.Fatal("the release did not keep the Sandbox-owned disk")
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
