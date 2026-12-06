package daemon

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestANewClosingCancelsTheReturnToPublic(t *testing.T) {
	t.Parallel()
	t.Run("reclosedBeforeTheDrain", func(t *testing.T) {
		r := newTransitionRig(t, dispatch.PrivacyPrivate, nil, true)
		loc := r.launch(claim.RoleReviewer, 1)
		returning := time.Now().UTC()
		r.set(dispatch.PrivacyPublic, &returning, false)
		if _, err := r.router.Spawn(r.ctx, r.spec(claim.RoleTester, 1)); err == nil {
			t.Fatal("pending return started public work")
		}
		closing := returning.Add(time.Second)
		r.set(dispatch.PrivacyClosing, &closing, false)
		if _, err := r.router.Spawn(r.ctx, r.spec(claim.RoleTester, 1)); err == nil {
			t.Fatal("re-closing reused the cancelled public fence")
		}
		r.set(dispatch.PrivacyClosing, &closing, true)
		next := r.launch(claim.RoleTester, 1)
		if next.Sandbox.Namespace != transitionPrivateNamespace || next.Sandbox.PodUID != loc.Sandbox.PodUID {
			t.Fatal("the cancelled return did not keep the private issue placement")
		}
		if r.api.sandbox(loc.Sandbox.Name) != nil {
			t.Fatal("a cancelled return made a public Sandbox")
		}
	})
	t.Run("reclosedAfterTheDrain", func(t *testing.T) {
		returned := time.Now().UTC()
		r := newTransitionRig(t, dispatch.PrivacyPublic, &returned, true)
		loc := r.launch(claim.RoleReviewer, 1)
		round := r.round(loc)
		closing := returned.Add(time.Second)
		r.set(dispatch.PrivacyClosing, &closing, false)
		go round.s.privacyReads(r.ctx, r.gate, r.client)
		r.askAndEnd(round, loc)
		testwait.Eventually(t, "the public Sandbox of the cancelled return to drain", func() bool { return r.api.sandbox(r.key(loc)) == nil })
		r.gate.Refresh(r.ctx)
		testwait.Eventually(t, "the new closing's daemon confirmation", func() bool { return len(r.board.confirmations()) == 1 })
		if got := r.board.confirmations()[0]; got.returning || !got.since.Equal(closing) {
			t.Fatalf("new closing confirmation = %+v", got)
		}
		if _, err := r.router.Spawn(r.ctx, r.spec(claim.RoleTester, 2)); err == nil {
			t.Fatal("re-closing started work before its current fence")
		}
		r.set(dispatch.PrivacyClosing, &closing, true)
		if next := r.launch(claim.RoleTester, 2); next.Sandbox.Namespace != transitionPrivateNamespace {
			t.Fatal("work after re-closing stayed public")
		}
	})
	t.Run("cancelledReadinessDiscardedByTheDaemon", testQueuedReadinessDiscarded)
	t.Run("cancelledReadinessDiscardedByTheLauncher", testSentReadinessCancelledDuringDial)
}

func testQueuedReadinessDiscarded(t *testing.T) {
	returned := time.Now().UTC()
	r := newTransitionRig(t, dispatch.PrivacyPublic, &returned, true)
	old := r.launch(claim.RoleReviewer, 1)
	if err := r.router.Suspend(r.ctx, old); err != nil {
		t.Fatal(err)
	}
	writing, release := make(chan struct{}), make(chan struct{})
	releaseWrite := sync.OnceFunc(func() { close(release) })
	defer releaseWrite()
	r.api.mu.Lock()
	r.api.beforeWrite = func(method, namespace, resource, name string) {
		if method == http.MethodPut && namespace == sandboxNamespace && resource == "secrets" && name == old.Sandbox.Name+"-reviewer-boot" {
			close(writing)
			<-release
		}
	}
	r.api.mu.Unlock()
	spec := r.spec(claim.RoleReviewer, 2)
	// An agent may take a step on another role. Its changed App credential forces the real
	// kept-slot write, after the pre-stop check and before the launcher's last start boundary.
	spec.Role = claim.RoleTester
	done := make(chan error, 1)
	go func() { _, err := r.router.Spawn(r.ctx, spec); done <- err }()
	r.awaitSpawnStep("the kept-slot credential write immediately before the start", writing, done)
	closing := returned.Add(time.Second)
	r.set(dispatch.PrivacyClosing, &closing, false)
	releaseWrite()
	if err := testwait.Receive(t, "the daemon to discard the queued return start", done); err == nil {
		t.Fatal("the daemon sent a start with cancelled return readiness")
	}
	if _, err := os.Stat(spec.Env["PLACEMENT_TEST_ENV_FILE"]); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a queued cancelled start ran its child")
	}
}

type transitionProofDialer struct {
	address           string
	cancelled         atomic.Bool
	completed, closed atomic.Int64
}

func (d *transitionProofDialer) Dial(ctx context.Context, _ string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", d.address)
	if err != nil {
		return nil, err
	}
	client := tls.Client(conn, &tls.Config{InsecureSkipVerify: true, ServerName: "fixture"})
	if err := client.HandshakeContext(ctx); err != nil {
		d.cancelled.Store(errors.Is(ctx.Err(), context.Canceled))
		conn.Close()
		return nil, err
	}
	d.completed.Add(1)
	return client, nil
}
func (d *transitionProofDialer) Close() error { d.closed.Add(1); return nil }
func testSentReadinessCancelledDuringDial(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	entered, closed := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var peer net.Conn
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		if peer != nil {
			peer.Close()
		}
	})
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		mu.Lock()
		peer = conn
		mu.Unlock()
		defer conn.Close()
		var first [1]byte
		if _, err := conn.Read(first[:]); err != nil {
			return
		}
		close(entered)
		_, _ = io.Copy(io.Discard, conn)
		close(closed)
	}()
	dialer := &transitionProofDialer{address: listener.Addr().String()}
	database := ompsessions.Database{Instance: "example-project:us-central1:example-instance", Name: "sessions", User: "writer@example-project.iam"}
	returned := time.Now().UTC()
	r := newTransitionRig(t, dispatch.PrivacyPublic, &returned, true, func(o *sandbox.Options) {
		o.SessionStore = ompsessions.Store{Kind: ompsessions.StoreCloudSQLIAM, Database: database}
	})
	r.publicPods.configure = func(_, _ string, cfg *launcher.Config) {
		cfg.SessionDatabase = database
		cfg.StopGrace = time.Hour
		cfg.SessionDialer = func(context.Context, sessionproxy.Signer) (sessionproxy.Dialer, error) { return dialer, nil }
	}
	done := make(chan error, 1)
	go func() { _, err := r.router.Spawn(r.ctx, r.spec(claim.RoleReviewer, 1)); done <- err }()
	r.awaitSpawnStep("the real launcher's actual session-proxy TLS proof", entered, done)
	closing := returned.Add(time.Second)
	r.set(dispatch.PrivacyClosing, &closing, false)
	if err := testwait.Receive(t, "the sent return generation to stop during its dial", done); err == nil {
		t.Fatal("a sent start survived cancelled return readiness")
	}
	testwait.Receive(t, "the real proof connection to close", closed)
	if !dialer.cancelled.Load() || dialer.completed.Load() != 0 || dialer.closed.Load() != 1 {
		t.Fatalf("proof cancellation: cancelled=%t completed=%d closed=%d", dialer.cancelled.Load(), dialer.completed.Load(), dialer.closed.Load())
	}
	r.mu.Lock()
	dir := r.dirs["legion-legion-legion-484/reviewer"]
	r.mu.Unlock()
	if _, err := os.Lstat(filepath.Join(dir, shimwire.GenerationDir(1))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled generation directory survived: %v", err)
	}
	if _, err := os.Stat(r.spec(claim.RoleReviewer, 1).Env["PLACEMENT_TEST_ENV_FILE"]); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the cancelled generation ran a child")
	}
}

func TestOldLaunchersWaitForPlacementReadinessRounds(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		t.Run(map[bool]string{false: "publicReturn", true: "private"}[private], func(t *testing.T) {
			stamp := time.Now().UTC()
			state := dispatch.PrivacyPublic
			if private {
				state = dispatch.PrivacyPrivate
			}
			r := newTransitionRig(t, state, &stamp, true)
			resolve := r.router.LauncherResolver()
			r.listener.SetLauncherResolver(func(hello shimwire.LauncherHello) (stream.LauncherHandler, shimwire.LauncherHelloAck, string) {
				hello.DiscardsCancelledReadiness = false
				hello.HoldsPrivateWorkForTheFence = false
				return resolve(hello)
			})
			_, err := r.router.Spawn(r.ctx, r.spec(claim.RoleReviewer, 1))
			var awaiting *runtime.AwaitingPodRound
			if !errors.As(err, &awaiting) {
				t.Fatalf("old launcher start = %v, want AwaitingPodRound", err)
			}
			if reasons := r.router.PlacementDrift(podUpdateIssue, awaiting.Pod.Sandbox.PodUID); !reasons.OpensRound() {
				t.Fatal("the refused old launcher opens no replacement round")
			}
		})
	}
}
