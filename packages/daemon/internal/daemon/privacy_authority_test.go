package daemon

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestEveryPrivateCacheResumeTakesTheCurrentFence(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		t.Run(map[bool]string{false: "publicResumeAfterClosing", true: "privateResumeBeforeCurrentFence"}[private], func(t *testing.T) {
			state := dispatch.PrivacyPublic
			if private {
				state = dispatch.PrivacyPrivate
			}
			r := newTransitionRig(t, state, nil, true)
			rt, namespace := r.public, sandboxNamespace
			if private {
				rt, namespace = r.private, transitionPrivateNamespace
			}
			repo := r.spec(claim.RoleReviewer, 1).Repository
			if err := rt.EnsureRepositoryCache(r.ctx, repo); err != nil {
				t.Fatal(err)
			}
			caches := rt.RepositoryCaches()
			if len(caches) != 1 {
				t.Fatalf("cache count = %d", len(caches))
			}
			key := kubeObjectKey(namespace, caches[0].Sandbox)
			object := kubeClone(r.api.sandbox(key))
			object["spec"].(map[string]any)["operatingMode"] = "Suspended"
			r.api.mu.Lock()
			r.api.putLocked("sandboxes", key, object)
			r.api.mu.Unlock()
			testwait.Eventually(t, "the cache's actual old pod to stop", func() bool { return !r.api.pod(key) })
			stamp := time.Now().UTC()
			r.set(dispatch.PrivacyClosing, &stamp, !private)
			if err := rt.EnsureRepositoryCache(r.ctx, repo); err == nil {
				t.Fatal("a cache resume ignored the current placement/store fence")
			}
			if r.api.mode(key) != "Suspended" || r.api.pod(key) {
				t.Fatal("a held cache resume made its Sandbox Running")
			}
		})
	}
}

func TestAFileTokenDaemonCannotClaimPlacementConfirmationAuthority(t *testing.T) {
	t.Parallel()
	stamp := time.Now().UTC()
	r := newTransitionRig(t, dispatch.PrivacyClosing, &stamp, false)
	round := newPodUpdateRig(t)
	round.s.runtime = r.router
	round.s.cfg.DispatchTokenBroker = false
	var logged testlog.Buffer
	round.s.log = slog.New(slog.NewJSONHandler(&logged, nil))
	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); round.s.privacyReads(ctx, r.gate, r.client) }()
	testwait.Eventually(t, "the file-token authority refusal", func() bool { return strings.Contains(logged.String(), "BROKER_DAEMON_REQUIRED") })
	r.gate.Refresh(ctx)
	cancel()
	testwait.Receive(t, "the authority-limited confirmation loop to stop", done)
	if got := r.board.confirmations(); len(got) != 0 {
		t.Fatalf("a file-token daemon confirmed: %+v", got)
	}
	if count := strings.Count(logged.String(), "BROKER_DAEMON_REQUIRED"); count != 1 {
		t.Fatalf("authority diagnostic count = %d, want one", count)
	}
	if strings.Contains(logged.String(), "own-daemon") {
		t.Fatal("the authority diagnostic logged a credential")
	}
}

func TestAnEarlierReturnFenceDoesNotOpenPublicPlacement(t *testing.T) {
	t.Parallel()
	r := newTransitionRig(t, dispatch.PrivacyPrivate, nil, true)
	r.launch(claim.RoleReviewer, 1)
	stamp := time.Now().UTC()
	r.set(dispatch.PrivacyPublic, &stamp, false)
	r.board.mu.Lock()
	r.board.state.ReturnConfirmations = append(r.board.state.ReturnConfirmations, dispatch.PrivacyReturnConfirmation{Stopper: "store-fence", PublicSince: stamp.Add(-time.Second), ConfirmedAt: stamp})
	r.board.mu.Unlock()
	r.gate.Refresh(r.ctx)
	if _, err := r.router.Spawn(r.ctx, r.spec(claim.RoleController, 1)); err == nil {
		t.Fatal("an earlier public fence started a controller in public")
	}
	if err := r.public.EnsureRepositoryCache(r.ctx, r.spec(claim.RoleReviewer, 1).Repository); err == nil {
		t.Fatal("an earlier public fence made a public cache")
	}
	r.api.mu.Lock()
	defer r.api.mu.Unlock()
	for _, key := range r.api.created {
		namespace, _ := kubeObjectIdentity(key)
		if namespace == sandboxNamespace {
			t.Fatalf("an earlier return fence created public Sandbox %s", key)
		}
	}
}

func TestPlacementTaskHoldDoesNotDependOnAnOpenRoundOrFenceWait(t *testing.T) {
	t.Parallel()
	for _, state := range []dispatch.PrivacyState{dispatch.PrivacyPublic, dispatch.PrivacyClosing} {
		t.Run(string(state), func(t *testing.T) {
			stamp := time.Now().UTC()
			r := newTransitionRig(t, state, &stamp, true)
			want, wrong := sandboxNamespace, transitionPrivateNamespace
			if state == dispatch.PrivacyClosing {
				want, wrong = transitionPrivateNamespace, sandboxNamespace
			}
			c := supervise.Claim{Token: r.spec(claim.RoleReviewer, 1).Claim, Project: "legion", Issue: podUpdateIssue, Role: claim.RoleReviewer, State: supervise.StateReady,
				Locator: &runtime.Locator{Runtime: runtime.RuntimeSandbox, Sandbox: &runtime.SandboxLocator{Namespace: wrong}}}
			hold := privacyTaskHold(r.gate, r.cfg)
			if reason := hold(r.ctx, c); reason != "wrongPlacement" {
				t.Fatalf("a ready fence and ended round released the wrong pod: %q", reason)
			}
			c.Locator.Sandbox.Namespace = want
			if reason := hold(r.ctx, c); reason != "" {
				t.Fatalf("the right placement was held after its current fence: %q", reason)
			}
			if state == dispatch.PrivacyClosing {
				c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux}
				if hold(r.ctx, c) == "" {
					t.Fatal("a private task was sent to an old tmux process")
				}
				c.Locator = nil
				if hold(r.ctx, c) == "" {
					t.Fatal("a private task with unknown placement was sent")
				}
			}
		})
	}
}
