package daemon

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestEveryCacheResumeTakesTheCurrentFence(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		t.Run(map[bool]string{false: "publicResumeAfterClosing", true: "privateResumeBeforeCurrentFence"}[private], func(t *testing.T) {
			state := dispatch.PrivacyPublic
			if private {
				state = dispatch.PrivacyPrivate
			}
			r := newTransitionRig(t, state, nil, true)
			rt, namespace := r.runtime, sandboxNamespace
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
			r.set(dispatch.PrivacyClosing, &stamp, false)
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
	round.s.runtime = r.runtime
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
	if _, err := r.runtime.Spawn(r.ctx, r.spec(claim.RoleController, 1)); err == nil {
		t.Fatal("an earlier public fence started a controller in public")
	}
	if err := r.runtime.EnsureRepositoryCache(r.ctx, r.spec(claim.RoleReviewer, 1).Repository); err == nil {
		t.Fatal("an earlier public fence made a public cache")
	}
	r.api.mu.Lock()
	defer r.api.mu.Unlock()
	for _, key := range r.api.created {
		object := r.api.objects["sandboxes"][key]
		if object != nil && transitionObjectLogin(t, object) == privacy.LoginPublic {
			t.Fatalf("an earlier return fence created public Sandbox %s", key)
		}
	}
}

func TestPlacementTaskHoldDoesNotDependOnAnOpenRoundOrFenceWait(t *testing.T) {
	t.Parallel()
	for _, state := range []dispatch.PrivacyState{dispatch.PrivacyPublic, dispatch.PrivacyClosing} {
		t.Run(string(state), func(t *testing.T) {
			stamp := time.Now().UTC()
			oldState := dispatch.PrivacyPrivate
			if state == dispatch.PrivacyClosing {
				oldState = dispatch.PrivacyPublic
			}
			r := newTransitionRig(t, oldState, nil, true)
			loc := r.launch(claim.RoleReviewer, 1)
			r.set(state, &stamp, true)
			c := supervise.Claim{Token: loc.Claim, Project: "legion", Issue: podUpdateIssue, Role: claim.RoleReviewer, State: supervise.StateReady, Locator: &loc}
			hold := privacyTaskHold(r.gate, r.runtime)
			wantHold := "wrongLogin"
			if state == dispatch.PrivacyPublic {
				wantHold = string(privacy.ReturnPending)
			}
			if reason := hold(r.ctx, c); reason != wantHold {
				t.Fatalf("an ended round released the wrong-login pod: got %q, want %q", reason, wantHold)
			}
			current := newTransitionRig(t, state, &stamp, true)
			currentLoc := current.launch(claim.RoleReviewer, 1)
			c.Locator = &currentLoc
			if reason := privacyTaskHold(current.gate, current.runtime)(current.ctx, c); reason != "" {
				t.Fatalf("the right login was held after its current fence: %q", reason)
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

func TestAnUnconfiguredPrivateLoginDoesNotHoldTheDaemonConfirmation(t *testing.T) {
	t.Parallel()
	stamp := time.Now().UTC()
	r := newTransitionRig(t, dispatch.PrivacyClosing, &stamp, true)
	gate := privacy.New(r.cfg.Project, r.client, privacy.Options{})
	gate.Refresh(r.ctx)
	if reason := gate.LaunchHold(r.ctx); reason != privacy.PrivateLoginUnconfigured {
		t.Fatalf("the unconfigured login holds by %q", reason)
	}
	round := newPodUpdateRig(t)
	round.s.runtime = r.runtime
	round.s.cfg.Project, round.s.cfg.DispatchTokenBroker = r.cfg.Project, true
	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); round.s.privacyReads(ctx, gate, r.client) }()
	testwait.Eventually(t, "the empty public-login census despite no configured private login", func() bool { return len(r.board.confirmations()) == 1 })
	cancel()
	testwait.Receive(t, "the confirmation loop to stop", done)
	if got := r.board.confirmations()[0]; got.returning || !got.since.Equal(stamp) {
		t.Fatalf("daemon confirmation = %+v, want closing at %s", got, stamp)
	}
}

func TestTheStoreFenceCannotReturnPublicWorkBeforeTheDaemonDrains(t *testing.T) {
	t.Parallel()
	r := newTransitionRig(t, dispatch.PrivacyPrivate, nil, true)
	loc := r.launch(claim.RoleReviewer, 1)
	round := r.round(loc)
	stamp := time.Now().UTC()
	r.set(dispatch.PrivacyPublic, &stamp, true)
	if _, err := r.runtime.Spawn(r.ctx, r.spec(claim.RoleTester, 2)); err == nil {
		t.Fatal("the store fence alone started public work beside the private pod")
	}
	if got := r.gate.LaunchHold(r.ctx); got != privacy.ReturnPending {
		t.Fatalf("store-fence-only return hold = %s", got)
	}
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan struct{})
	go func() { defer close(done); round.s.privacyReads(ctx, r.gate, r.client) }()
	r.askAndEnd(round, loc)
	testwait.Eventually(t, "the real private pod to drain before the daemon confirms", func() bool {
		return r.api.sandbox(r.key(loc)) == nil && len(r.board.confirmations()) == 1
	})
	cancel()
	testwait.Receive(t, "the return confirmation loop to stop", done)
	r.gate.Refresh(r.ctx)
	r.set(dispatch.PrivacyPublic, &stamp, true)
	r.requireLogin(r.launch(claim.RoleReviewer, 2), privacy.LoginPublic)
	next := stamp.Add(time.Second)
	r.set(dispatch.PrivacyPublic, &next, true)
	if got := r.gate.LaunchHold(r.ctx); got != privacy.ReturnPending {
		t.Fatalf("a new return reused the previous daemon confirmation: %s", got)
	}
	r.set(dispatch.PrivacyClosing, &next, false)
	if p := r.gate.Current().Privacy; p.PublicSince != nil || len(p.ReturnConfirmations) != 0 {
		t.Fatal("a new closing retained cancelled return readiness")
	}
}
