package daemon

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	legionclock "github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheDaemonHoldsPrivateWorkUntilTheStoreFenceConfirmsClosing(t *testing.T) {
	t.Parallel()
	t.Run("noPrivatePodBeforeTheFenceConfirms", func(t *testing.T) {
		stamp := time.Now().UTC()
		r := newTransitionRig(t, dispatch.PrivacyClosing, &stamp, false)
		for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleController} {
			if _, err := r.runtime.Spawn(r.ctx, r.spec(role, 1)); err == nil {
				t.Fatalf("%s started before the store fence", role)
			}
		}
		if reason := r.gate.LaunchHold(r.ctx); reason != privacy.StoreFencePending {
			t.Fatalf("missing-fence hold = %s", reason)
		}
		if err := r.runtime.EnsureRepositoryCache(r.ctx, r.spec(claim.RoleReviewer, 1).Repository); err == nil {
			t.Fatal("a private cache was created before the store fence")
		}
		probe, err := imageProbe(r.cfg, prompts.RoleReferences())
		if err != nil {
			t.Fatal(err)
		}
		probe.Retry.Attempts = 1
		if _, err := r.runtime.ProbeImage(r.ctx, probe); err == nil || !strings.Contains(err.Error(), string(privacy.StoreFencePending)) {
			t.Fatalf("image probe = %v, want the current store-fence hold", err)
		}
		r.api.mu.Lock()
		defer r.api.mu.Unlock()
		if len(r.api.created) != 0 {
			t.Fatalf("created before the current store fence: %v", r.api.created)
		}
	})
	t.Run("launcherHoldsPrivateWork", testRealPrivateLauncherHoldsMissingReadiness)
	t.Run("earlierClosingsConfirmationIgnored", func(t *testing.T) {
		stamp := time.Now().UTC()
		r := newTransitionRig(t, dispatch.PrivacyClosing, &stamp, false)
		r.board.mu.Lock()
		r.board.state.Confirmations = append(r.board.state.Confirmations, dispatch.PrivacyConfirmation{Stopper: "store-fence", ClosingSince: stamp.Add(-time.Second), ConfirmedAt: stamp})
		r.board.mu.Unlock()
		r.gate.Refresh(r.ctx)
		if _, err := r.runtime.Spawn(r.ctx, r.spec(claim.RoleReviewer, 1)); err == nil {
			t.Fatal("an earlier closing's fence started private work")
		}
		if err := r.runtime.EnsureRepositoryCache(r.ctx, r.spec(claim.RoleReviewer, 1).Repository); err == nil {
			t.Fatal("an earlier fence created a private cache")
		}
	})
	t.Run("privateWorkStartsAfterTheFenceConfirms", func(t *testing.T) {
		stamp := time.Now().UTC()
		r := newTransitionRig(t, dispatch.PrivacyClosing, &stamp, false)
		r.set(dispatch.PrivacyClosing, &stamp, true)
		for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleController} {
			loc := r.launch(role, 1)
			r.requireLogin(loc, privacy.LoginPrivate)
		}
	})
	t.Run("bootProbe", func(t *testing.T) { testDeferredProbeDrain(t, false, false) })
	t.Run("bootProbeOnReturn", func(t *testing.T) { testDeferredProbeDrain(t, true, false) })
	t.Run("bootProbeGivesWayToClosing", func(t *testing.T) { testDeferredProbeDrain(t, false, true) })
}

func testRealPrivateLauncherHoldsMissingReadiness(t *testing.T) {
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	private := testtmp.Dir(t, filepath.Join(shimwire.GenerationDir(1), ompsessions.SocketName))
	var dials atomic.Int64
	done := make(chan error, 1)
	go func() {
		done <- launcher.Run(ctx, launcher.Config{Connect: "tcp://" + listener.Addr().String(), Token: "own-launcher", Sandbox: "legion-legion-legion-484", Role: "reviewer", PodUID: "private-pod", PrivateDir: private,
			SessionDatabase: ompsessions.Database{Instance: "example-project:us-central1:example-instance", Name: "private_sessions", User: "private@example-project.iam"},
			SessionDialer: func(context.Context, sessionproxy.Signer) (sessionproxy.Dialer, error) {
				dials.Add(1)
				return nil, errors.New("a missing readiness reached the session store")
			}})
	}()
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			accepted <- conn
		}
	}()
	conn := testwait.Receive(t, "the actual private launcher's connection", accepted)
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(testwait.Remaining(t)))
	reader := bufio.NewReader(conn)
	writer := shimwire.NewWriter(conn)
	read := func() shimwire.Frame {
		t.Helper()
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatal(err)
		}
		return frame
	}
	if hello, ok := read().(shimwire.LauncherHello); !ok || !hello.HoldsPrivateWorkForTheFence {
		t.Fatal("private launcher advertises no fence hold")
	}
	if err := writer.WriteFrame(shimwire.LauncherHelloAck{}); err != nil {
		t.Fatal(err)
	}
	if _, ok := read().(shimwire.LauncherState); !ok {
		t.Fatal("the private launcher reported no initial state")
	}
	marker := filepath.Join(t.TempDir(), "child")
	command := shimwire.LauncherStart{ID: "missing-readiness", Generation: 1, Argv: []string{"/bin/sh", "-c", "touch " + shellQuote(marker)}, Env: []string{ompsessions.DSNFileVariable + "=" + ompsessions.PrivateDSNFile}}
	if err := writer.WriteFrame(command); err != nil {
		t.Fatal(err)
	}
	got, ok := read().(shimwire.LauncherStartResult)
	if !ok || got.OK || !strings.Contains(got.Error, "privateReadiness") || dials.Load() != 0 {
		t.Fatalf("missing private readiness = %#v, dialer builds %d", got, dials.Load())
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing private readiness started a child")
	}
	if _, err := os.Stat(filepath.Join(private, shimwire.GenerationDir(1))); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing readiness wrote generation files")
	}
	if err := writer.WriteFrame(command); err != nil {
		t.Fatal(err)
	}
	if again, ok := read().(shimwire.LauncherStartResult); !ok || again != got {
		t.Fatal("the readiness refusal was not remembered")
	}
	cancel()
	testwait.Receive(t, "the private launcher to stop", done)
}

func probeWasCreated(r *transitionRig, namespace string) bool {
	r.api.mu.Lock()
	defer r.api.mu.Unlock()
	for _, key := range r.api.created {
		ns, name := kubeObjectIdentity(key)
		if ns == namespace && strings.HasPrefix(name, "legion-probe-") {
			return true
		}
	}
	return false
}

func completeTransitionProbes(r *transitionRig) {
	r.api.mu.Lock()
	defer r.api.mu.Unlock()
	r.api.probePending = false
	r.api.finishProbes = true
	r.api.probeOutput = bootprobe.OKLine("/opt/omp/bin/omp", api.DaemonAPIVersion(), bootprobe.SessionStorageSkipped, bootprobe.AgentModelsResolved, bootprobe.CapabilitiesAll, bootprobe.ModelFallbackOff, "omp/18.18.6", bootprobe.OmpFlagTaken, bootprobe.OmpFlagTaken) + "\n"
}
func testDeferredProbeDrain(t *testing.T, returning, early bool) {
	state := dispatch.PrivacyPublic
	if returning {
		state = dispatch.PrivacyPrivate
	}
	r := newTransitionRig(t, state, nil, true)
	loc := r.launch(claim.RoleReviewer, 1)
	round := r.round(loc)
	probe, err := imageProbe(r.cfg, prompts.RoleReferences())
	if err != nil {
		t.Fatal(err)
	}
	r.gate.SetProbePending(true)
	stamp := time.Now().UTC()
	target := dispatch.PrivacyClosing
	want := privacy.LoginPrivate
	if returning {
		target, want = dispatch.PrivacyPublic, privacy.LoginPublic
	}
	if early {
		r.api.mu.Lock()
		r.api.probePending = true
		r.api.mu.Unlock()
		type outcome struct {
			deferred bool
			err      error
		}
		done := make(chan outcome, 1)
		go func() {
			_, deferred, err := publicPrivacyProbe(r.ctx, r.gate, func(ctx context.Context) (bootprobe.ImageReport, error) { return r.runtime.ProbeImage(ctx, probe) })
			done <- outcome{deferred, err}
		}()
		testwait.Eventually(t, "the synchronous public probe to wait on capacity", func() bool { return probeWasCreated(r, sandboxNamespace) })
		r.set(target, &stamp, false)
		if got := testwait.Receive(t, "the synchronous real probe to cancel and defer", done); !got.deferred || got.err != nil {
			t.Fatalf("public probe cancellation = %+v", got)
		}
	} else {
		r.set(target, &stamp, false)
	}
	go round.s.privacyReads(r.ctx, r.gate, r.client)
	probed := make(chan error, 1)
	go func() {
		probed <- round.s.deferredPrivacyProbe(r.ctx, r.gate, legionclock.Real(), func(ctx context.Context, _ runtime.Runtime) (bootprobe.ImageReport, error) {
			return r.runtime.ProbeImage(ctx, probe)
		}, false)
	}()
	if probeWasCreated(r, sandboxNamespace) && !early {
		t.Fatal("the deferred probe was created before the current store fence")
	}
	r.askAndEnd(round, loc)
	r.gate.Refresh(r.ctx)
	testwait.Eventually(t, "the daemon to confirm before the deferred probe's fence", func() bool { return len(r.board.confirmations()) == 1 })
	if r.gate.LaunchHold(r.ctx) == "" {
		t.Fatal("launches opened before the deferred probe passed")
	}
	completeTransitionProbes(r)
	r.set(target, &stamp, true)
	if err := testwait.Receive(t, "the login-selected deferred image probe to pass", probed); err != nil {
		t.Fatal(err)
	}
	if !probeWasCreated(r, sandboxNamespace) || r.gate.LaunchHold(r.ctx) != "" {
		t.Fatal("the passing deferred probe did not release the current login")
	}
	r.requireProbeLogin(want)
	r.requireLogin(r.launch(claim.RoleReviewer, 2), want)
}
