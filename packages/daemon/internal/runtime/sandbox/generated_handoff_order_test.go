package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func capturedReplacement(t *testing.T) (shimwire.LauncherStart, shimwire.LauncherHarnessRecovery, *shimwire.LauncherGitHubFiles) {
	t.Helper()
	g := newRig(t, nil)
	spec := workerSpec(t)
	old := g.spawn(spec)
	held := shimwire.LauncherHarnessRecovery{ID: "held", StoppedGeneration: spec.Generation, Harness: shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: strings.Repeat("a", 64)}}
	g.refuseReplacement = &held
	g.prepareHarness = func(_ string, c shimwire.LauncherPrepareHarness) shimwire.LauncherPrepareHarnessResult {
		return shimwire.LauncherPrepareHarnessResult{ID: c.ID, OK: true, Harness: c.Harness}
	}
	r := restartedOver(t, g, old, func(o *Options) {
		o.Pod.Env = map[string]string{"LEGION_HARNESS_OMP_VERSION": "1.2.4", "LEGION_HARNESS_OMP_SHA256": strings.Repeat("b", 64)}
	})
	apply, release, err := r.PrepareHarnessStart(g.ctx, old, 2, func(context.Context) (runtime.Backend, error) { return runtime.BackendOmp, nil })
	if err != nil || release == nil {
		t.Fatalf("prepare: %v", err)
	}
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "fixture-next-generation", resumeSession
	before := len(g.sent(spec.Claim))
	published := 0
	_, err = r.Resume(runtime.WithHarnessCredential(apply(g.ctx), func(context.Context) error { published++; return nil }), &old, spec)
	release()
	var rec *runtime.HarnessStartRecovery
	if published != 1 || !errors.As(err, &rec) || rec.Receipt != held || rec.FailedGeneration != 2 || rec.PodUID != old.Sandbox.PodUID {
		t.Fatalf("rig state-first control: %v", err)
	}
	var issued []shimwire.LauncherStart
	var files *shimwire.LauncherGitHubFiles
	for _, frame := range g.sent(spec.Claim)[before:] {
		switch c := frame.(type) {
		case shimwire.LauncherStart:
			issued = append(issued, c)
		case shimwire.LauncherCredentialReady:
			files = c.GitHub
		case shimwire.LauncherStop:
			t.Fatal("replacement sent a standalone stop")
		}
	}
	if len(issued) != 1 {
		t.Fatalf("got %d generated starts", len(issued))
	}
	cmd := issued[0]
	if cmd.Validate() != nil || cmd.Generation != 2 || cmd.Replace == nil || cmd.Replace.Generation != 1 || !cmd.AwaitCredential || cmd.PreparedHarness == "" || cmd.ID != "start-2-"+cmd.PreparedHarness || cmd.Files[bootTokenKey] != spec.BootToken || cmd.ResumeFile != resumeSession || shimwire.EnvValue(cmd.Env, "LEGION_HARNESS_OMP_VERSION") != "1.2.4" {
		t.Fatal("not the original unmodified replacement")
	}
	t.Logf("runPreparedRecovery control: 1 actual wire command, %d argv, %d env, %d files; confirmed stopped g1, rejected g2", len(cmd.Argv), len(cmd.Env), len(cmd.Files))
	return cmd, held, files
}

type noDurableBoot struct{}

func (noDurableBoot) ClaimByBootTokenHash(context.Context, []byte) (supervise.Claim, bool, error) {
	return supervise.Claim{}, false, nil
}

type committedHarnessBoot struct {
	row supervise.Claim
}

func (b committedHarnessBoot) ClaimByBootTokenHash(_ context.Context, hash []byte) (supervise.Claim, bool, error) {
	return b.row, reflect.DeepEqual(b.row.BootTokenHash, hash), nil
}

type pausedAckListener struct {
	net.Listener
	entered    chan struct{}
	proceed    chan struct{}
	afterWrite bool
}

func (l *pausedAckListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &pausedAckConn{Conn: conn, listener: l}, nil
}

type pausedAckConn struct {
	net.Conn
	listener *pausedAckListener
	once     sync.Once
}

func (c *pausedAckConn) Write(p []byte) (int, error) {
	if c.listener.afterWrite {
		n, err := c.Conn.Write(p)
		c.once.Do(func() {
			close(c.listener.entered)
			<-c.listener.proceed
		})
		return n, err
	}
	c.once.Do(func() {
		close(c.listener.entered)
		<-c.listener.proceed
	})
	return c.Conn.Write(p)
}

func TestDiscardPreparationRequiresCurrentAuthenticatedOwner(t *testing.T) {
	t.Parallel()
	d := testLaunchers()
	connect := func(id, credential string, state shimwire.LauncherState) (*launcherconn.Session, *shimwire.Writer, net.Conn) {
		session := d.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: id, Token: credential, PreparesHarnesses: true, CredentialWait: true, GitHubFileHandoff: true})
		server, peer := net.Pipe()
		go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
		writer := shimwire.NewWriter(peer)
		if err := writer.WriteFrame(state); err != nil {
			t.Fatal(err)
		}
		<-session.FirstState()
		return session, writer, peer
	}
	const owner = "same-launcher"
	first, _, original := connect(owner, t.Name(), launcherFirstState(1))
	defer original.Close()
	for _, mode := range []string{"rotated", "removed", "matching"} {
		credential := t.Name()
		if mode == "rotated" {
			credential += "-later"
		}
		current, writer, peer := connect(owner, credential, launcherFirstState(1))
		if mode == "removed" {
			current.Close()
		}
		seen := make(chan shimwire.LauncherDiscardHarness, 1)
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			if v, err := readFrameForGrant(shimwire.NewReader(peer)); err == nil {
				if discard, ok := v.(shimwire.LauncherDiscardHarness); ok {
					seen <- discard
					_ = writer.WriteFrame(shimwire.LauncherPrepareHarnessResult{ID: discard.ID, OK: true})
				}
			}
		}()
		d.DiscardHarness(t.Context(), first, 2, "prepared")
		_ = peer.Close()
		testwait.Receive(t, "discard peer exited", ended)
		if mode == "matching" {
			if len(seen) != 1 || <-seen != (shimwire.LauncherDiscardHarness{ID: "prepared", Generation: 2}) {
				t.Fatal("authenticated cleanup missing")
			}
		} else if len(seen) != 0 {
			t.Fatal("discard crossed owner change")
		}
	}
}

func TestCommittedBootSurvivesPromotionBetweenAckBytesAndPublication(t *testing.T) {
	t.Parallel()
	cmd, _, files := capturedReplacement(t)
	d := testLaunchers()
	connect := func(id string, state shimwire.LauncherState) (*launcherconn.Session, *shimwire.Writer, net.Conn) {
		session := d.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: id, PreparesHarnesses: true, CredentialWait: true, GitHubFileHandoff: true})
		server, peer := net.Pipe()
		go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
		writer := shimwire.NewWriter(peer)
		if err := writer.WriteFrame(state); err != nil {
			t.Fatal(err)
		}
		<-session.FirstState()
		return session, writer, peer
	}
	stopped := shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1, Code: 143}}
	initial := launcherFirstState(1)
	session, writer, peer := connect("owner", initial)
	defer peer.Close()
	_ = peer.SetDeadline(time.Now().Add(15 * time.Second))
	tokens := api.NewBootTokens(noDurableBoot{})
	base, cancel := context.WithCancel(t.Context())
	defer cancel()
	boot := cmd.Files[bootTokenKey]
	permit := make(chan runtime.HarnessBoot, 1)
	var release func()
	ctx := runtime.WithHarnessBoot(base, func(p runtime.HarnessBoot) func() {
		release = tokens.AllowHarnessBoot(workerToken, cmd.Generation, supervise.HashBootToken(boot), p)
		permit <- p
		return func() {}
	})
	ctx = runtime.WithHarnessHandoff(ctx, func(runtime.HarnessHandoff) error { return nil })
	ctx = runtime.WithHarnessCredential(ctx, runtime.CheckHarnessRetirement)
	done := make(chan error, 1)
	go func() { done <- d.StartChecked(ctx, workerToken, session, cmd, files, nil) }()
	reader := shimwire.NewReader(peer)
	if frame, err := readFrameForGrant(reader); err != nil || !reflect.DeepEqual(frame, cmd) {
		t.Fatalf("start %T, error %v", frame, err)
	}
	send := func(state shimwire.LauncherState) {
		t.Helper()
		if err := writer.WriteFrame(state); err != nil {
			t.Fatal(err)
		}
	}
	send(stopped)
	if err := writer.WriteFrame(shimwire.LauncherStartResult{ID: cmd.ID, Challenge: "challenge", StoppedGeneration: 1}); err != nil {
		t.Fatal(err)
	}
	frame, err := readFrameForGrant(reader)
	if grant, ok := frame.(shimwire.LauncherCredentialReady); err != nil || !ok || !grant.Ready {
		t.Fatal("grant did not reach the launcher")
	}
	lease := testwait.Receive(t, "pending boot", permit)
	resolve := func(raw string) (claim.Token, uint64, bool, bool, error) {
		got, ok, err := tokens.ResolveHello(t.Context(), raw)
		return got.Claim, got.Generation, got.Stale, ok, err
	}
	entered, proceed := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(proceed) })
	defer resume()
	ln, err := stream.Listen(t.Context(), "tcp://127.0.0.1:0", resolve, stream.Options{
		RPCTimeout: 5 * time.Second, BindHello: tokens.BindHello,
		Listen: func(network, address string) (net.Listener, error) {
			n, err := net.Listen(network, address)
			if err != nil {
				return n, err
			}
			return &pausedAckListener{Listener: n, entered: entered, proceed: proceed, afterWrite: true}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	client, err := net.DialTimeout("tcp", strings.TrimPrefix(ln.Addr(), "tcp://"), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	if err := shimwire.NewWriter(client).WriteFrame(shimwire.Hello2{BootToken: boot}); err != nil {
		t.Fatal(err)
	}
	input := shimwire.NewReader(client)
	testwait.Receive(t, "acknowledgment bytes written", entered)
	if got, err := readFrameForGrant(input); err != nil || got.FrameType() != shimwire.TypeHelloAck {
		t.Fatal("acknowledgment missing before promotion")
	}
	complete := shimwire.LauncherStartResult{ID: cmd.ID, OK: true, RunningGeneration: cmd.Generation}
	live := launcherFirstState(cmd.Generation)
	live.LastStart = &complete
	// Start the real report after the acknowledgment bytes arrive. The
	// launcher may need the admission lock even to read the next frame.
	started, reported := make(chan struct{}), make(chan error, 1)
	go func() {
		close(started)
		err := writer.WriteFrame(live)
		if err == nil {
			err = writer.WriteFrame(complete)
		}
		reported <- err
	}()
	testwait.Receive(t, "launcher report started", started)
	resume()
	if err := testwait.Receive(t, "launcher report sent", reported); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "successful start before second check", done); err != nil {
		t.Fatal(err)
	}
	lease.Finish(true)
	release()
	if !lease.Promoted() || lease.Revoked.Err() != nil {
		t.Fatal("promotion revoked the authenticated connection")
	}
	event, ok := testwait.Receive(t, "original socket published", ln.Events()).(stream.Hello)
	if !ok || event.Permit == nil || !event.Permit.Current() || event != (stream.Hello{Claim: workerToken, Generation: cmd.Generation, AgentSecrets: nil, TurnEnds: false, Permit: event.Permit}) {
		t.Fatal("original socket was rejected after successful publication")
	}
	if _, ok := ln.Conn(workerToken); !ok {
		t.Fatal("promotion required a second socket")
	}
}

type changingBoot struct {
	row atomic.Pointer[supervise.Claim]
}

func (b *changingBoot) ClaimByBootTokenHash(ctx context.Context, hash []byte) (supervise.Claim, bool, error) {
	return (committedHarnessBoot{*b.row.Load()}).ClaimByBootTokenHash(ctx, hash)
}

// Keep the real observation's Done and Err, but pause the asynchronous
// callback. A redial must see displacement before that callback can run.
type delayedLauncherLoss struct {
	context.Context
	proceed <-chan struct{}
}

func (d delayedLauncherLoss) Value(any) any { return nil }

func (d delayedLauncherLoss) AfterFunc(f func()) func() bool {
	return context.AfterFunc(d.Context, func() {
		<-d.proceed
		f()
	})
}

func TestFirstLocatorFollowsLauncherUntilRedial(t *testing.T) {
	d := testLaunchers()
	connect := func(id string, state shimwire.LauncherState) (*launcherconn.Session, *shimwire.Writer, net.Conn) {
		session := d.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: id, PreparesHarnesses: true, CredentialWait: true, GitHubFileHandoff: true})
		server, peer := net.Pipe()
		go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
		writer := shimwire.NewWriter(peer)
		if err := writer.WriteFrame(state); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "launcher report", session.FirstState())
		return session, writer, peer
	}
	first, _, peer := connect(t.Name(), launcherFirstState(1))
	defer peer.Close()
	boot := t.Name()
	initial := supervise.Claim{Token: workerToken, Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken(boot)}
	rows := &changingBoot{}
	rows.row.Store(&initial)
	tokens := api.NewBootTokens(rows)
	proceed := make(chan struct{})
	resume := sync.OnceFunc(func() { close(proceed) })
	defer resume()
	tokens.WatchIncumbent = func(loc runtime.Locator) runtime.HarnessObservation {
		proof := d.WatchGeneration(loc)
		if proof.Revoked != nil {
			proof.Revoked = delayedLauncherLoss{Context: proof.Revoked, proceed: proceed}
		}
		return proof
	}
	tokens.Published = func(id claim.Token) (supervise.Claim, bool) { return *rows.row.Load(), id == workerToken }
	tokens.WithSocketClaim = func(_ context.Context, id claim.Token, use func(supervise.Claim) error) error {
		if id != workerToken {
			return runtime.ErrTokenRefused
		}
		return use(*rows.row.Load())
	}
	resolve := func(raw string) (claim.Token, uint64, bool, bool, error) {
		got, ok, err := tokens.ResolveHello(t.Context(), raw)
		return got.Claim, got.Generation, got.Stale, ok, err
	}
	ln, err := stream.Listen(t.Context(), "tcp://127.0.0.1:0", resolve, stream.Options{
		RPCTimeout: 5 * time.Second, BindHello: tokens.BindHello,
	})
	if err != nil {
		t.Fatal(err)
	}
	dial := func(accept bool) net.Conn {
		t.Helper()
		client, err := net.DialTimeout("tcp", strings.TrimPrefix(ln.Addr(), "tcp://"), 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_ = client.SetDeadline(time.Now().Add(5 * time.Second))
		if err := shimwire.NewWriter(client).WriteFrame(shimwire.Hello2{BootToken: boot}); err != nil {
			t.Fatal(err)
		}
		frame, err := readFrameForGrant(shimwire.NewReader(client))
		if !accept {
			_ = client.Close()
			if !errors.Is(err, io.EOF) {
				t.Fatal("live duplicate was not refused immediately", err)
			}
			return nil
		}
		if err != nil || frame.FrameType() != shimwire.TypeHelloAck {
			t.Fatal("missing acknowledgment", err)
		}
		return client
	}
	old := dial(true)
	defer old.Close()
	hello := testwait.Receive(t, "first hello", ln.Events()).(stream.Hello)
	p := hello.Permit
	if p == nil || ln.SocketPermit(workerToken) != p || !p.Incumbent {
		t.Fatal("no provisional incumbent")
	}
	next := initial
	next.Locator = &runtime.Locator{Claim: workerToken, Runtime: runtime.RuntimeSandbox,
		Incarnation: runtime.SandboxIncarnation(first.PodUID, 1), Sandbox: &runtime.SandboxLocator{PodUID: first.PodUID, Generation: 1}}
	if _, err := supervise.PrepareClaimOwner(supervise.WithClaimTransition(t.Context(), initial), &next, initial); err != nil {
		t.Fatal(err)
	}
	p.MoveOwnerAndPublish(initial.OwnerRevision, next.OwnerRevision, func() { rows.row.Store(&next) })
	dial(false)
	if p.Revoked.Err() != nil || p.Displaced() || ln.SocketPermit(workerToken) != p {
		t.Fatal("duplicate evicted active socket")
	}
	_, _, replacement := connect(t.Name()+"-new", launcherFirstState(1))
	defer replacement.Close()
	if p.Revoked.Err() != nil || !p.Displaced() {
		t.Fatal("expected launcher loss before permit revocation")
	}
	fresh := dial(true)
	defer fresh.Close()
	resume()
	testwait.Receive(t, "old lifetime", p.Revoked.Done())
	if closed, ok := testwait.Receive(t, "old close", ln.Events()).(stream.Closed); !ok || closed.Claim != workerToken {
		t.Fatal("old socket not retired")
	}
	winner := testwait.Receive(t, "second hello", ln.Events()).(stream.Hello).Permit
	if winner == nil || winner == p || ln.SocketPermit(workerToken) != winner || !winner.Current() {
		t.Fatal("fresh redial lost the new incumbent")
	}
	var b [1]byte
	if n, err := old.Read(b[:]); n != 0 || err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("old shim stayed open", err)
	}
}

func TestLauncherLossRevokesRealShimAcknowledgment(t *testing.T) {
	for _, fault := range []string{"cancel", "displaced", "invalid", "refusal", "wrong-child"} {
		for _, seam := range []string{"before-ack", "writing-ack", "after-ack"} {
			t.Run(fault+"/"+seam, func(t *testing.T) {
				t.Parallel()
				cmd, held, files := capturedReplacement(t)
				d := testLaunchers()
				connect := func(id string, state shimwire.LauncherState) (*launcherconn.Session, *shimwire.Writer, net.Conn) {
					session := d.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: id, PreparesHarnesses: true, CredentialWait: true, GitHubFileHandoff: true})
					server, peer := net.Pipe()
					go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
					writer := shimwire.NewWriter(peer)
					if err := writer.WriteFrame(state); err != nil {
						t.Fatal(err)
					}
					<-session.FirstState()
					return session, writer, peer
				}
				stopped := shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1, Code: 143}}
				initial := launcherFirstState(1)
				session, writer, peer := connect("owner", initial)
				defer peer.Close()
				_ = peer.SetDeadline(time.Now().Add(15 * time.Second))
				tokens := api.NewBootTokens(noDurableBoot{})
				base, cancel := context.WithCancel(t.Context())
				defer cancel()
				boot := cmd.Files[bootTokenKey]
				permit := make(chan runtime.HarnessBoot, 1)
				ctx := runtime.WithHarnessBoot(base, func(p runtime.HarnessBoot) func() {
					permit <- p
					return tokens.AllowHarnessBoot(workerToken, cmd.Generation, supervise.HashBootToken(boot), p)
				})
				ctx = runtime.WithHarnessCredential(ctx, runtime.CheckHarnessRetirement)
				done := make(chan error, 1)
				go func() { done <- d.StartChecked(ctx, workerToken, session, cmd, files, nil) }()
				reader := shimwire.NewReader(peer)
				if frame, err := readFrameForGrant(reader); err != nil || !reflect.DeepEqual(frame, cmd) {
					t.Fatalf("start %T, error %v", frame, err)
				}
				send := func(state shimwire.LauncherState) {
					t.Helper()
					if err := writer.WriteFrame(state); err != nil {
						t.Fatal(err)
					}
				}
				send(stopped)
				if err := writer.WriteFrame(shimwire.LauncherStartResult{ID: cmd.ID, Challenge: "challenge", StoppedGeneration: 1}); err != nil {
					t.Fatal(err)
				}
				frame, err := readFrameForGrant(reader)
				if grant, ok := frame.(shimwire.LauncherCredentialReady); err != nil || !ok || !grant.Ready {
					t.Fatal("grant did not reach the launcher")
				}
				lease := testwait.Receive(t, "pending boot", permit)
				if !lease.Valid(t.Context()) {
					t.Fatal("delivered grant missing")
				}
				revoke := func() {
					switch fault {
					case "cancel":
						cancel()
					case "displaced":
						_, _, other := connect("displaced", stopped)
						defer other.Close()
					case "invalid":
						report := launcherFirstState(cmd.Generation)
						report.Child.AgentSecrets = &shimwire.AgentSecretsHello{}
						send(report)
					case "wrong-child":
						send(launcherFirstState(1))
					case "refusal":
						refused := stopped
						refused.LastStart = &shimwire.LauncherStartResult{ID: cmd.ID, Error: "refused"}
						send(refused)
					}
					testwait.Receive(t, "lease revocation", lease.Revoked.Done())
				}
				resolve := func(raw string) (claim.Token, uint64, bool, bool, error) {
					got, ok, err := tokens.ResolveHello(t.Context(), raw)
					return got.Claim, got.Generation, got.Stale, ok, err
				}
				entered, proceed := make(chan struct{}), make(chan struct{})
				resume := sync.OnceFunc(func() { close(proceed) })
				defer resume()
				bind := func(ctx context.Context, raw string, owner claim.Token, generation uint64, closePeer func()) (func() bool, func(), *runtime.HelloPermit) {
					valid, release, permit := tokens.BindHello(ctx, raw, owner, generation, closePeer)
					if seam == "before-ack" {
						return func() bool {
							ok := valid()
							close(entered)
							<-proceed
							return ok
						}, release, permit
					}
					return valid, release, permit
				}
				ln, err := stream.Listen(t.Context(), "tcp://127.0.0.1:0", resolve, stream.Options{
					RPCTimeout: 5 * time.Second, BindHello: bind,
					Listen: func(network, address string) (net.Listener, error) {
						n, err := net.Listen(network, address)
						if err != nil || seam != "writing-ack" {
							return n, err
						}
						return &pausedAckListener{Listener: n, entered: entered, proceed: proceed}, nil
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				client, err := net.DialTimeout("tcp", strings.TrimPrefix(ln.Addr(), "tcp://"), 5*time.Second)
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()
				_ = client.SetDeadline(time.Now().Add(5 * time.Second))
				if err := shimwire.NewWriter(client).WriteFrame(shimwire.Hello2{BootToken: boot}); err != nil {
					t.Fatal(err)
				}
				input := shimwire.NewReader(client)
				readAck := func() stream.Hello {
					t.Helper()
					got, err := readFrameForGrant(input)
					if _, ok := got.(shimwire.HelloAck); !ok || err != nil {
						t.Fatal("expected a live stream")
					}
					hello, ok := testwait.Receive(t, "published ordinary hello", ln.Events()).(stream.Hello)
					if !ok || hello.Permit == nil || hello.Generation != cmd.Generation || hello.Claim != workerToken {
						t.Fatal("missing owner-bound publication")
					}
					return hello
				}
				var event stream.Hello
				if seam == "after-ack" {
					event = readAck()
					if !event.Permit.Current() {
						t.Fatal("delivery lost ownership before displacement")
					}
				} else {
					testwait.Receive(t, "paused acknowledgment", entered)
				}
				if seam == "writing-ack" {
					// The writer already holds admission. It must be able to
					// finish before synchronous displacement can return.
					resume()
				}
				revoke()
				resume()
				if seam == "writing-ack" {
					event = readAck()
				}
				if event.Permit != nil && event.Permit.Current() {
					t.Fatal("displaced stream remained current")
				}
				if line, err := input.ReadLine(); len(line) != 0 || !errors.Is(err, io.EOF) {
					t.Fatal("displaced stream did not end at the exact frame boundary")
				}
				if _, known, _ := tokens.ResolveHello(t.Context(), boot); known {
					t.Fatal("revoked stream remained eligible")
				}
				_ = peer.Close()
				stopped.LastStart = &shimwire.LauncherStartResult{ID: cmd.ID, Error: "stopped", Recovery: &held}
				_, _, fresh := connect("owner", stopped)
				defer fresh.Close()
				if err := testwait.Receive(t, "unconfirmed start", done); err == nil {
					t.Fatal("revocation became success")
				}
			})
		}
	}
}

func TestHarnessBootStartsOnlyAfterGrantAndEndsOnOwnershipLoss(t *testing.T) {
	cmd, held, files := capturedReplacement(t)
	synctest.Test(t, func(t *testing.T) {
		d := testLaunchers()
		connect := func(id string, state shimwire.LauncherState) (*launcherconn.Session, *shimwire.Writer, net.Conn) {
			session := d.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: id, PreparesHarnesses: true, CredentialWait: true, GitHubFileHandoff: true})
			server, peer := net.Pipe()
			go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
			writer := shimwire.NewWriter(peer)
			if err := writer.WriteFrame(state); err != nil {
				t.Fatal(err)
			}
			<-session.FirstState()
			return session, writer, peer
		}
		stopped := shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1, Code: 143}}
		initial := launcherFirstState(1)
		session, writer, peer := connect("owner", initial)
		defer peer.Close()
		var active func(context.Context) bool
		var revoked context.Context
		admitted, released := 0, 0
		ctx := runtime.WithHarnessBoot(t.Context(), func(permit runtime.HarnessBoot) func() {
			admitted++
			active, revoked = permit.Valid, permit.Revoked
			return func() { released++ }
		})
		ctx = runtime.WithHarnessCredential(ctx, runtime.CheckHarnessRetirement)
		done := make(chan error, 1)
		go func() { done <- d.StartChecked(ctx, workerToken, session, cmd, files, nil) }()
		reader := shimwire.NewReader(peer)
		if frame, err := readFrameForGrant(reader); err != nil || !reflect.DeepEqual(frame, cmd) {
			t.Fatalf("start %T, error %v", frame, err)
		}
		send := func(state shimwire.LauncherState) {
			t.Helper()
			if err := writer.WriteFrame(state); err != nil {
				t.Fatal(err)
			}
		}
		send(stopped)
		if err := writer.WriteFrame(shimwire.LauncherStartResult{ID: cmd.ID, Challenge: "challenge", StoppedGeneration: 1}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if active == nil || admitted != 1 {
			t.Fatal("no pending lookup for a shim racing grant delivery")
		}
		cut, cancel := context.WithCancel(t.Context())
		cancel()
		if active(cut) {
			t.Fatal("a canceled Hello used the pending grant")
		}
		lookup := make(chan bool, 1)
		go func() { lookup <- active(t.Context()) }()
		synctest.Wait()
		select {
		case <-lookup:
			t.Fatal("the racing lookup resolved before the grant finished")
		default:
		}
		frame, err := readFrameForGrant(reader)
		if grant, ok := frame.(shimwire.LauncherCredentialReady); err != nil || !ok || !grant.Ready {
			t.Fatal("grant did not reach the launcher")
		}
		synctest.Wait()
		if !<-lookup || !active(t.Context()) || admitted != 1 || released != 0 {
			t.Fatal("shim could not initialize during the grant")
		}
		// Even a childless report with the previous exit cannot keep an
		// explicit terminal refusal of this command authorized.
		refusal := stopped
		refusal.LastStart = &shimwire.LauncherStartResult{ID: cmd.ID, Error: "refused"}
		send(refusal)
		send(stopped)
		synctest.Wait()
		if active(t.Context()) || revoked.Err() == nil {
			t.Fatal("a contradicted grant regained boot access")
		}
		_ = peer.Close()
		synctest.Wait()
		stopped.LastStart = &shimwire.LauncherStartResult{ID: cmd.ID, Error: "stopped", Recovery: &held}
		_, _, fresh := connect("owner", stopped)
		defer fresh.Close()
		var recovery *runtime.HarnessStartRecovery
		if err := <-done; !errors.As(err, &recovery) || active(t.Context()) || released != 1 || admitted != 1 {
			t.Fatal("reconnect reused the grant or lost the held recovery")
		}
	})
}

func TestRetirementNeedsANewStoppedStateBeforeItsChallenge(t *testing.T) {
	cmd, held, files := capturedReplacement(t)
	for _, fault := range []string{"live then stopped during publication", "during publication", "live", "stale exit", "wrong exit", "empty", "live again", "contradiction", "reordered"} {
		t.Run(fault, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := testLaunchers()
				reports := make(chan struct{}, 4)
				wantPublications := 0
				if fault == "live then stopped during publication" || fault == "during publication" {
					wantPublications = 1
					d.Reported = func(claim.Token) { reports <- struct{}{} }
				}
				connect := func(id string, state shimwire.LauncherState) (*launcherconn.Session, *shimwire.Writer, net.Conn) {
					session := d.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: id, PreparesHarnesses: true, CredentialWait: true, GitHubFileHandoff: true})
					server, peer := net.Pipe()
					go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
					writer := shimwire.NewWriter(peer)
					if err := writer.WriteFrame(state); err != nil {
						t.Fatal(err)
					}
					<-session.FirstState()
					return session, writer, peer
				}
				stopped := shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1, Code: 143}}
				initial := launcherFirstState(1)
				if fault == "stale exit" {
					initial = stopped
				}
				session, writer, peer := connect("owner", initial)
				defer peer.Close()
				publications := 0
				ctx := runtime.WithHarnessCredential(t.Context(), func(commit context.Context) error {
					publications++
					if fault == "live then stopped during publication" || fault == "during publication" {
						// Wait for the initial and stopped reports, then contradict the challenge.
						<-reports
						<-reports
						if err := writer.WriteFrame(launcherFirstState(1)); err != nil {
							return err
						}
						<-reports
						if fault == "live then stopped during publication" {
							if err := writer.WriteFrame(stopped); err != nil {
								return err
							}
							<-reports
						}
						if !errors.Is(runtime.CheckHarnessRetirement(commit), runtime.ErrHarnessRetirementChanged) {
							t.Error("a contradictory report left the original challenge usable")
						}
					}
					return nil
				})
				done := make(chan error, 1)
				go func() { done <- d.StartChecked(ctx, workerToken, session, cmd, files, nil) }()
				reader := shimwire.NewReader(peer)
				if frame, err := readFrameForGrant(reader); err != nil || !reflect.DeepEqual(frame, cmd) {
					t.Fatalf("start %T, error %v", frame, err)
				}
				send := func(state shimwire.LauncherState) {
					t.Helper()
					if err := writer.WriteFrame(state); err != nil {
						t.Fatal(err)
					}
				}
				switch fault {
				case "live then stopped during publication", "during publication":
					send(stopped)
				case "wrong exit":
					send(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 3}})
				case "empty":
					send(shimwire.LauncherState{})
				case "live again":
					send(stopped)
					send(launcherFirstState(1))
				case "contradiction":
					state := launcherFirstState(1)
					state.LastExit = stopped.LastExit
					send(state)
				}
				if err := writer.WriteFrame(shimwire.LauncherStartResult{ID: cmd.ID, Challenge: "challenge", StoppedGeneration: 1}); err != nil {
					t.Fatal(err)
				}
				if fault == "reordered" {
					_ = writer.WriteFrame(stopped)
				}
				synctest.Wait()
				if publications != wantPublications || d.Current(session) {
					t.Fatalf("published %d times or kept the disputed connection", publications)
				}
				if _, err := reader.ReadLine(); err == nil {
					t.Fatal("sent a grant on contradictory evidence")
				}
				stopped.LastStart = &shimwire.LauncherStartResult{ID: cmd.ID, Error: "stopped", Recovery: &held}
				_, _, fresh := connect("owner", stopped)
				defer fresh.Close()
				var recovery *runtime.HarnessStartRecovery
				if err := <-done; !errors.As(err, &recovery) || recovery.Receipt != held || publications != wantPublications {
					t.Fatalf("readback returned %v after %d publications", err, publications)
				}
				_ = fresh.SetReadDeadline(time.Now().Add(time.Millisecond))
				if _, err := shimwire.NewReader(fresh).ReadLine(); err == nil {
					t.Fatal("retried a disputed start or grant")
				}
			})
		})
	}
}

func TestGeneratedPreparedReceiptOrder(t *testing.T) {
	cmd, held, files := capturedReplacement(t)
	for _, tc := range []struct {
		name        string
		child       uint64
		delayed, ok bool
		want        string
	}{
		{"state-first-retired", 0, false, false, "held"},
		{"result-first-delayed-retired", 0, true, false, "held"},
		{"live-writer", 1, false, false, "unknown"},
		{"result-first-still-live", 1, true, false, "unknown"},
		{"result-first-superseded", 3, true, false, "unknown"},
		{"result-first-wrong-launcher", 0, true, false, "unknown"},
		{"result-first-superseded-receipt", 0, true, false, "unknown"},
		{"state-first-superseded", 3, false, false, "unknown"},
		{"invalid after granted start", 2, false, true, "unknown"},
		{"renewed after granted start", 2, false, true, "success"},
		{"matching-running", 2, false, true, "success"},
		{"result-first-success-confirmed", 2, true, true, "success"},
		{"result-first-success-unconfirmed", 0, true, true, "unknown"},
		{"result-first-prior-running", 1, true, true, "unknown"},
		{"no-child-on-success", 0, false, true, "unknown"},
		{"superseded-success", 3, false, true, "unknown"},
		{"duplicate-retirement-before-final-recovery", 0, false, false, "held"},
		{"duplicate-retirement-before-final-success", 2, false, true, "success"},
		{"malformed-final-before-recovery", 0, false, false, "held"},
		{"malformed-final-before-success", 2, false, true, "success"},
		{"early-success-before-retirement", 2, false, true, "success"},
		{"malformed-refusal-before-retirement", 2, false, true, "success"},
		{"success-after-denied-credentials-before-recovery", 0, false, false, "held"},
		{"contradictory-preservation-before-recovery", 0, false, false, "held"},
		{"contradictory-preservation-before-success", 2, false, true, "success"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := testLaunchers()
				connect := func(id string, state shimwire.LauncherState) (*launcherconn.Session, *shimwire.Writer, net.Conn) {
					session := d.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: id, PreparesHarnesses: true, CredentialWait: true, GitHubFileHandoff: true})
					server, peer := net.Pipe()
					go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
					writer := shimwire.NewWriter(peer)
					if err := writer.WriteFrame(state); err != nil {
						t.Fatal(err)
					}
					<-session.FirstState()
					return session, writer, peer
				}
				session, writer, peer := connect("owner", launcherFirstState(1))
				defer peer.Close()
				done := make(chan error, 1)
				publications := 0
				deny := tc.name == "success-after-denied-credentials-before-recovery"
				ctx := runtime.WithHarnessCredential(t.Context(), func(context.Context) error {
					publications++
					if deny {
						return errors.New("fixture refused credential publication")
					}
					return nil
				})
				go func() { done <- d.StartChecked(ctx, workerToken, session, cmd, files, nil) }()
				reader := shimwire.NewReader(peer)
				_ = peer.SetReadDeadline(time.Now().Add(time.Minute))
				line, e := reader.ReadLine()
				if e != nil {
					t.Fatal(e)
				}
				frame, e := shimwire.Decode(line)
				if e != nil || !reflect.DeepEqual(frame, cmd) {
					t.Fatalf("outgoing start differs from generated command: %v", e)
				}
				retirement := shimwire.LauncherStartResult{ID: cmd.ID, Challenge: "one-use", StoppedGeneration: 1}
				if tc.name == "early-success-before-retirement" || tc.name == "malformed-refusal-before-retirement" {
					stale := shimwire.LauncherStartResult{ID: cmd.ID, OK: tc.name == "early-success-before-retirement", RunningGeneration: cmd.Generation}
					if err := writer.WriteFrame(stale); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					if !d.Current(session) {
						_, _, fresh := connect("owner", launcherFirstState(1))
						defer fresh.Close()
						t.Fatalf("an impossible early reply displaced the pending replacement: %v", <-done)
					}
					if publications != 0 {
						t.Fatal("an impossible early reply published a credential")
					}
					select {
					case got := <-done:
						t.Fatalf("an impossible early reply consumed the pending request: %v", got)
					default:
					}
				}
				if strings.HasPrefix(tc.name, "duplicate-retirement") {
					stale := retirement
					stale.StoppedGeneration = 99
					if err := writer.WriteFrame(stale); err != nil {
						t.Fatal(err)
					}
				}
				if err := writer.WriteFrame(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1, Code: 143}}); err != nil {
					t.Fatal(err)
				}
				if err := writer.WriteFrame(retirement); err != nil {
					t.Fatal(err)
				}
				wantGrant := shimwire.LauncherCredentialReady{ID: cmd.ID, Challenge: "one-use", Ready: true, GitHub: files}
				if deny {
					wantGrant.Ready, wantGrant.GitHub = false, nil
				}
				if grant, err := readFrameForGrant(reader); err != nil || !reflect.DeepEqual(grant, wantGrant) || publications != 1 {
					t.Fatalf("missing retirement grant: received %T, error %v", grant, err)
				}
				state := launcherFirstState(tc.child)
				if tc.child == 0 {
					state.LastExit = &shimwire.LauncherExit{Generation: 1, Code: 143}
				}
				reply := shimwire.LauncherStartResult{ID: cmd.ID, Error: "candidate refused after retirement", Recovery: &held}
				if tc.ok {
					reply = shimwire.LauncherStartResult{ID: cmd.ID, OK: true, RunningGeneration: 2}
				}
				if !tc.delayed {
					state.LastStart = &reply
					if err := writer.WriteFrame(state); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := writer.WriteFrame(launcherFirstState(2)); err != nil {
						t.Fatal(err)
					}
					if tc.ok {
						if err := writer.WriteFrame(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1, Code: 143}}); err != nil {
							t.Fatal(err)
						}
					}
				}
				if tc.name == "invalid after granted start" || tc.name == "renewed after granted start" {
					bad := launcherFirstState(1)
					bad.Child.AgentSecrets = &shimwire.AgentSecretsHello{}
					if bad.Validate() == nil || writer.WriteFrame(bad) != nil {
						t.Fatal("invalid report control failed")
					}
					synctest.Wait()
					if _, ok := session.CurrentState(); ok {
						t.Error("cached candidate stayed visible")
					}
					if tc.name == "renewed after granted start" {
						if err := writer.WriteFrame(state); err != nil {
							t.Fatal(err)
						}
					}
				}
				injected := retirement
				displace := strings.HasPrefix(tc.name, "duplicate-retirement") || strings.HasPrefix(tc.name, "malformed-final") ||
					strings.HasPrefix(tc.name, "contradictory-preservation")
				if strings.HasPrefix(tc.name, "malformed-final") {
					injected = shimwire.LauncherStartResult{ID: cmd.ID, OK: true}
				}
				if strings.HasPrefix(tc.name, "contradictory-preservation") {
					injected = shimwire.LauncherStartResult{ID: cmd.ID, Error: "incumbent still running", PreservedGeneration: 1}
				}
				if deny {
					displace = true
					injected = shimwire.LauncherStartResult{ID: cmd.ID, OK: true, RunningGeneration: cmd.Generation}
				}
				if displace {
					if err := writer.WriteFrame(injected); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					if !d.Current(session) {
						_, _, newPeer := connect("owner", state)
						defer newPeer.Close()
					}
				}
				if err := writer.WriteFrame(reply); err != nil && (d.Current(session) || !displace) {
					t.Fatal(err)
				}
				if tc.delayed {
					synctest.Wait()
					select {
					case got := <-done:
						t.Fatalf("premature decision before fresh state (cached g1, next g%d): %v", tc.child, got)
					default:
					}
					if d.Current(session) {
						t.Fatal("still using the cached child instead of requesting fresh state")
					}
					id := "owner"
					if tc.name == "result-first-wrong-launcher" {
						id = "successor"
					}
					next := reply
					if tc.name == "result-first-superseded-receipt" {
						next.ID = "later-command"
					}
					state.LastStart = &next
					_, _, newPeer := connect(id, state)
					defer newPeer.Close()
					t.Logf("reconnected owner=%s matched start=%t child generation=%d", id, next.ID == cmd.ID, tc.child)
				}
				select {
				case got := <-done:
					var rec *runtime.HarnessStartRecovery
					has := errors.As(got, &rec)
					unknown := errors.Is(got, runtime.ErrHarnessUnconfirmed)
					t.Logf("fresh g%d delayed=%t held=%t unknown=%t accepted=%t", tc.child, tc.delayed, has, unknown, got == nil)
					if has != (tc.want == "held") || unknown != (tc.want == "unknown") || (got == nil) != (tc.want == "success") || has && (rec.Receipt != held || rec.FailedGeneration != 2 || rec.LauncherID != "owner") {
						t.Fatalf("want %s, received %v", tc.want, got)
					}
				case <-time.After(time.Minute):
					t.Fatal("unresolved start")
				}
			})
		})
	}
}

func TestPreparedOutcomeUsesOnlyTheLatestValidReport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := testLaunchers()
		open := func() (*launcherconn.Session, net.Conn, *shimwire.Writer) {
			s := d.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "owner", PreparesHarnesses: true, AgentPrograms: []string{shimwire.AgentProgramClaudeCode}})
			server, peer := net.Pipe()
			go s.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
			return s, peer, shimwire.NewWriter(peer)
		}
		s, peer, writer := open()
		defer peer.Close()
		send := func(frame shimwire.Frame) {
			t.Helper()
			if err := writer.WriteFrame(frame); err != nil {
				t.Fatal(err)
			}
		}
		send(shimwire.LauncherState{})
		<-s.FirstState()
		cmd := shimwire.LauncherStart{ID: "candidate", Generation: 2, Argv: []string{"role"}, PreparedHarness: "held"}
		reply := shimwire.LauncherStartResult{ID: cmd.ID, OK: true, RunningGeneration: cmd.Generation}
		good := launcherFirstState(2)
		good.LastStart = &reply
		good.Child.Agent = &shimwire.LauncherAgent{Conversation: "conversation", Session: "conversation", Turn: "current"}
		send(good)
		synctest.Wait()
		if turn, ok := d.Agents().AgentTurn(workerToken, s.PodUID, 2); !ok || turn != "current" {
			t.Fatal("no current agent turn before the invalid report")
		}
		if state, ok := s.CurrentState(); !ok || state.LastStart == nil || state.Child == nil || state.Child.Generation != 2 {
			t.Fatal("the positive report was not observed")
		}
		bad := launcherFirstState(1)
		bad.Child.AgentSecrets = &shimwire.AgentSecretsHello{}
		if bad.Validate() == nil {
			t.Fatal("the control report must be invalid")
		}
		send(bad)
		synctest.Wait()
		if state, ok := s.CurrentState(); ok || state.Child != nil || state.LastStart != nil || s.Ready() {
			t.Error("the invalid report exposed cached state")
		}
		if turn, ok := d.Agents().AgentTurn(workerToken, s.PodUID, 2); ok || turn != "" {
			t.Error("the invalid report exposed the previous agent turn")
		}
		cut, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		if got, err := d.Await(cut, workerToken, s.PodUID); got != nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Error("an invalid session stayed eligible for requests")
		}
		cancel()
		send(good)
		synctest.Wait()
		if state, ok := s.CurrentState(); !ok || state.Child == nil || state.Child.Generation != 2 || !s.Ready() {
			t.Fatal("a new valid report did not restore state reads")
		}
	})
}

type heldReconcileClose struct {
	net.Conn
	entered chan struct{}
	release chan struct{}
}

func (c *heldReconcileClose) Close() error {
	close(c.entered)
	<-c.release
	return c.Conn.Close()
}

func TestPreparedReplyAfterContradictoryReport(t *testing.T) {
	for _, lost := range []bool{false, true} {
		for _, restored := range []bool{false, true} {
			t.Run(fmt.Sprintf("lost=%v/restored=%v", lost, restored), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					d := testLaunchers()
					gate := &heldReconcileClose{entered: make(chan struct{}), release: make(chan struct{})}
					resume := sync.OnceFunc(func() { close(gate.release) })
					defer resume()
					open := func() (*launcherconn.Session, net.Conn, *shimwire.Writer) {
						s := d.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "owner", PreparesHarnesses: true, AgentPrograms: []string{shimwire.AgentProgramClaudeCode}})
						server, peer := net.Pipe()
						if lost && gate.Conn == nil {
							gate.Conn = server
							server = gate
						}
						go s.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
						return s, peer, shimwire.NewWriter(peer)
					}
					s, peer, writer := open()
					defer peer.Close()
					send := func(frame shimwire.Frame) {
						t.Helper()
						if err := writer.WriteFrame(frame); err != nil {
							t.Fatal(err)
						}
					}
					send(shimwire.LauncherState{})
					<-s.FirstState()
					cmd := shimwire.LauncherStart{ID: "candidate", Generation: 2, Argv: []string{"role"}, PreparedHarness: "held"}
					original := s
					done := make(chan error, 1)
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					go func() { done <- d.StartChecked(ctx, workerToken, original, cmd, nil, nil) }()
					if frame, err := readFrameForGrant(shimwire.NewReader(peer)); err != nil || !reflect.DeepEqual(frame, cmd) {
						t.Fatal("did not read the prepared order")
					}
					if lost {
						// Block the exact Close before Await. No readback can
						// consume the first good report while the gate is shut.
						cancel()
						<-gate.entered
						s, peer, writer = open()
						defer peer.Close()
					}
					reply := shimwire.LauncherStartResult{ID: cmd.ID, OK: true, RunningGeneration: cmd.Generation}
					good := launcherFirstState(2)
					good.LastStart = &reply
					good.Child.Agent = &shimwire.LauncherAgent{Conversation: "conversation", Session: "conversation", Turn: "current"}
					send(good)
					synctest.Wait()
					if turn, ok := d.Agents().AgentTurn(workerToken, s.PodUID, 2); !ok || turn != "current" {
						t.Fatal("no current agent turn before the invalid report")
					}
					if state, ok := s.CurrentState(); !ok || state.LastStart == nil || state.Child == nil || state.Child.Generation != 2 {
						t.Fatal("the positive report was not observed")
					}
					bad := launcherFirstState(1)
					bad.Child.AgentSecrets = &shimwire.AgentSecretsHello{}
					if bad.Validate() == nil {
						t.Fatal("the control report must be invalid")
					}
					send(bad)
					synctest.Wait()
					if state, ok := s.CurrentState(); ok || state.Child != nil || state.LastStart != nil || s.Ready() {
						t.Error("the invalid report exposed cached state")
					}
					select {
					case <-done:
						t.Fatal("start completed before the contradictory report was observed")
					default:
					}
					if restored {
						send(good)
						synctest.Wait()
					}
					if lost {
						resume()
					} else {
						send(reply)
					}
					err := <-done
					if restored && err != nil || !restored && !errors.Is(err, runtime.ErrHarnessUnconfirmed) {
						t.Fatalf("prepared outcome %v", err)
					}
					if lost {
						if _, ok := original.CurrentState(); ok {
							t.Fatal("a displaced session read the new connection")
						}
						_ = peer.SetReadDeadline(time.Now().Add(time.Millisecond))
						if _, err := shimwire.NewReader(peer).ReadLine(); err == nil {
							t.Fatal("reconciliation replayed a start")
						}
					}
				})
			})
		}
	}
}

func TestPreparedResultRequiresBothStateViews(t *testing.T) {
	for _, kind := range []string{"started", "preserved", "recovery"} {
		for _, refreshed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/refreshed=%t", kind, refreshed), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					d := testLaunchers()
					open := func() (*launcherconn.Session, net.Conn, *shimwire.Writer) {
						s := d.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "owner", PreparesHarnesses: true, AgentPrograms: []string{shimwire.AgentProgramClaudeCode}})
						server, peer := net.Pipe()
						go s.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
						return s, peer, shimwire.NewWriter(peer)
					}
					s, peer, writer := open()
					defer peer.Close()
					send := func(frame shimwire.Frame) {
						t.Helper()
						if err := writer.WriteFrame(frame); err != nil {
							t.Fatal(err)
						}
					}
					send(shimwire.LauncherState{})
					<-s.FirstState()
					cmd := shimwire.LauncherStart{ID: "candidate", Generation: 2, Argv: []string{"role"}, PreparedHarness: "held"}
					cmd.Replace = &shimwire.LauncherStop{ID: "replace", Generation: 1, GraceMs: 1}
					reader := shimwire.NewReader(peer)
					read := func(want shimwire.Frame) {
						t.Helper()
						if got, err := readFrameForGrant(reader); err != nil || !reflect.DeepEqual(got, want) {
							t.Fatal("unexpected launch request")
						}
					}
					done := make(chan error, 1)
					go func() { done <- d.StartChecked(t.Context(), workerToken, s, cmd, nil, nil) }()
					read(cmd)
					state := launcherFirstState(2)
					result := shimwire.LauncherStartResult{ID: cmd.ID, OK: true, RunningGeneration: 2}
					switch kind {
					case "preserved":
						state = launcherFirstState(1)
						result = shimwire.LauncherStartResult{ID: cmd.ID, Error: "busy", PreservedGeneration: 1}
					case "recovery":
						recovery := shimwire.LauncherHarnessRecovery{ID: "executable", StoppedGeneration: 1,
							Harness: shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: strings.Repeat("a", 64)}}
						state = shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1}}
						result = shimwire.LauncherStartResult{ID: cmd.ID, Error: "recover", Recovery: &recovery}
					}
					state.LastStart = &result
					send(state)
					synctest.Wait()
					changed := make(chan error, 1)
					if kind == "recovery" {
						other := shimwire.LauncherStart{ID: "other", Generation: 3, Argv: cmd.Argv}
						go func() { changed <- d.StartChecked(t.Context(), workerToken, s, other, nil, nil) }()
						read(other)
						send(shimwire.LauncherStartResult{ID: other.ID, OK: true, RunningGeneration: 3})
					} else {
						stop := shimwire.LauncherStop{ID: "stop", Generation: state.Child.Generation, GraceMs: 1}
						go func() { changed <- d.StopSession(t.Context(), s, stop) }()
						read(stop)
						send(shimwire.LauncherStopResult{ID: stop.ID, OK: true})
					}
					if err := <-changed; err != nil {
						t.Fatal(err)
					}
					if live, ok := s.CurrentState(); !ok || (live.Child == nil) != (kind != "recovery") {
						t.Fatal("acknowledgment did not change the effective state")
					}
					if refreshed {
						send(state)
					}
					send(result)
					err := <-done
					var kept *runtime.HarnessStartPreserved
					var held *runtime.HarnessStartRecovery
					if !refreshed && !errors.Is(err, runtime.ErrHarnessUnconfirmed) || refreshed &&
						((err == nil) != (kind == "started") || errors.As(err, &kept) != (kind == "preserved") || errors.As(err, &held) != (kind == "recovery")) {
						t.Fatalf("unexpected prepared outcome: %v", err)
					}
				})
			})
		}
	}
}

func TestIdlePreparedStartIgnoresSuccessWithoutAGeneration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := testLaunchers()
		session := d.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{
			PodUID: "pod", LauncherID: "idle", PreparesHarnesses: true,
		})
		server, peer := net.Pipe()
		defer peer.Close()
		go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
		writer := shimwire.NewWriter(peer)
		if err := writer.WriteFrame(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1}}); err != nil {
			t.Fatal(err)
		}
		<-session.FirstState()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		cmd := shimwire.LauncherStart{ID: "start-2", Generation: 2, Argv: []string{"agent"}, PreparedHarness: "candidate"}
		done := make(chan error, 1)
		go func() { done <- d.StartChecked(ctx, workerToken, session, cmd, nil, nil) }()
		reader := shimwire.NewReader(peer)
		if frame, err := readFrameForGrant(reader); err != nil || !reflect.DeepEqual(frame, cmd) {
			t.Fatalf("idle launcher didn't get the prepared start: %T, %v", frame, err)
		}
		if err := writer.WriteFrame(shimwire.LauncherStartResult{ID: cmd.ID, OK: true}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if !d.Current(session) {
			t.Fatalf("generation-zero success displaced the idle start: %v", <-done)
		}
		reply := shimwire.LauncherStartResult{ID: cmd.ID, OK: true, RunningGeneration: 2}
		state := launcherFirstState(2)
		state.LastStart = &reply
		if err := writer.WriteFrame(state); err != nil {
			t.Fatal(err)
		}
		if err := writer.WriteFrame(reply); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("genuine idle start did not complete: %v", err)
		}
	})
}

type retirementBoundaryContext struct {
	context.Context
	armed <-chan struct{}
	cut   func()
	once  sync.Once
}

func (c *retirementBoundaryContext) Err() error {
	select {
	case <-c.armed:
		c.once.Do(c.cut)
	default:
	}
	return context.Cause(c.Context)
}

func TestInterruptedRetirementReadsOnlyTheSameLaunchersRecovery(t *testing.T) {
	cmd, held, files := capturedReplacement(t)
	for _, nextOwner := range []string{"owner", "successor"} {
		for _, cut := range []string{"disconnect", "deadline"} {
			t.Run(cut+"/"+nextOwner, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					d := testLaunchers()
					open := func(owner string, state shimwire.LauncherState) (*launcherconn.Session, net.Conn, *shimwire.Writer) {
						s := d.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{
							PodUID: "pod", LauncherID: owner, PreparesHarnesses: true, CredentialWait: true, GitHubFileHandoff: true,
						})
						server, peer := net.Pipe()
						t.Cleanup(func() { _ = peer.Close() })
						go s.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
						writer := shimwire.NewWriter(peer)
						if err := writer.WriteFrame(state); err != nil {
							t.Fatal(err)
						}
						<-s.FirstState()
						return s, peer, writer
					}
					serving, peer, writer := open("owner", launcherFirstState(1))
					cancelable, cancel := context.WithCancelCause(t.Context())
					defer cancel(nil)
					armed := make(chan struct{})
					window := &retirementBoundaryContext{Context: cancelable, armed: armed, cut: func() {
						if cut == "disconnect" {
							serving.Close()
						} else {
							cancel(context.DeadlineExceeded)
						}
					}}
					published := 0
					ctx := runtime.WithHarnessCredential(window, func(context.Context) error { published++; return nil })
					done := make(chan error, 1)
					go func() { done <- d.StartChecked(ctx, workerToken, serving, cmd, files, nil) }()
					read := shimwire.NewReader(peer)
					_ = peer.SetReadDeadline(time.Now().Add(time.Minute))
					if frame, err := readFrameForGrant(read); err != nil || !reflect.DeepEqual(frame, cmd) {
						t.Fatal("the old socket did not receive the exact start")
					}
					synctest.Wait()
					if err := writer.WriteFrame(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1, Code: 143}}); err != nil {
						t.Fatal(err)
					}
					close(armed)
					if err := writer.WriteFrame(shimwire.LauncherStartResult{ID: cmd.ID, Challenge: "retirement", StoppedGeneration: 1}); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					select {
					case got := <-done:
						t.Fatalf("decided before reading back the retired launcher: %v (publications=%d)", got, published)
					default:
					}
					if d.Current(serving) {
						t.Fatal("the daemon did not stop trusting its interrupted socket")
					}
					saved := shimwire.LauncherState{
						LastExit:  &shimwire.LauncherExit{Generation: 1, Code: 143},
						LastStart: &shimwire.LauncherStartResult{ID: cmd.ID, Error: "credential handoff was interrupted", Recovery: &held},
					}
					_, fresh, _ := open(nextOwner, saved)
					got := <-done
					var recovery *runtime.HarnessStartRecovery
					if published != 0 || (nextOwner == "owner" && (!errors.As(got, &recovery) || recovery.Receipt != held || recovery.LauncherID != "owner")) ||
						(nextOwner == "successor" && !errors.Is(got, runtime.ErrHarnessUnconfirmed)) {
						t.Fatalf("interrupted start returned %v (publications=%d)", got, published)
					}
					_ = fresh.SetReadDeadline(time.Now().Add(time.Millisecond))
					if _, err := shimwire.NewReader(fresh).ReadLine(); err == nil {
						t.Fatal("the readback sent a second start or a credential grant")
					}
				})
			})
		}
	}
}

func TestFreshControllerRefusalSurvivesLossOfTheFirstRetirementFrame(t *testing.T) {
	for _, tc := range []struct {
		name, owner, lastID string
		retired             uint64
		deadline            bool
		wantConfirmed       bool
	}{
		{"lost", "owner", "command", 1, false, true},
		{"deadline_and_receipt", "owner", "command", 1, true, true},
		{"wrong_launcher", "successor", "command", 1, false, false},
		{"wrong_start", "owner", "different", 1, false, false},
		{"wrong_generation", "owner", "command", 99, false, false},
		{"no_retirement_proof", "owner", "command", 0, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := testLaunchers()
				open := func(owner string) (*launcherconn.Session, net.Conn, *shimwire.Writer) {
					s := d.Accept(controllerToken, "", time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: owner, PreparesHarnesses: true, CredentialWait: true})
					server, peer := net.Pipe()
					t.Cleanup(func() { _ = peer.Close() })
					go s.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
					return s, peer, shimwire.NewWriter(peer)
				}
				current, peer, writer := open("owner")
				if err := writer.WriteFrame(launcherFirstState(1)); err != nil {
					t.Fatal(err)
				}
				<-current.FirstState()
				ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
				defer cancel()
				publications := 0
				ctx = runtime.WithHarnessCredential(ctx, func(context.Context) error { publications++; return nil })
				cmd := shimwire.LauncherStart{ID: "command", Generation: 2, Argv: []string{"agent"}, PreparedHarness: "prepared",
					Replace: &shimwire.LauncherStop{ID: "retire", Generation: 1, GraceMs: 1000}}
				done := make(chan error, 1)
				go func() { done <- d.StartChecked(ctx, controllerToken, current, cmd, nil, nil) }()
				_ = peer.SetReadDeadline(time.Now().Add(time.Second))
				frame, err := readFrameForGrant(shimwire.NewReader(peer))
				if start, ok := frame.(shimwire.LauncherStart); err != nil || !ok || start.ID != cmd.ID || !start.AwaitCredential {
					t.Fatal("the serving launcher did not receive the sole fresh replacement")
				}
				if tc.deadline {
					deadline, _ := ctx.Deadline()
					<-time.After(time.Until(deadline))
					_ = writer.WriteFrame(shimwire.LauncherStartResult{ID: cmd.ID, Challenge: "retirement", StoppedGeneration: 1})
				}
				_ = peer.Close()
				synctest.Wait()
				select {
				case err := <-done:
					t.Fatalf("finished before authenticated recovery readback: %v", err)
				default:
				}
				fresh, freshPeer, reconnect := open(tc.owner)
				saved := fmt.Sprintf(`{"type":"launcher_state","lastExit":{"generation":1,"code":143},"lastStart":{"type":"launcher_start_result","id":%q,"ok":false,"error":"grant was interrupted","retiredGeneration":%d}}`, tc.lastID, tc.retired)
				if err := reconnect.WriteLine([]byte(saved)); err != nil {
					t.Fatal(err)
				}
				<-fresh.FirstState()
				got := <-done
				if publications != 0 || errors.Is(got, runtime.ErrFreshHarnessRefused) != tc.wantConfirmed ||
					errors.Is(got, runtime.ErrHarnessUnconfirmed) == tc.wantConfirmed {
					t.Fatalf("readback classification: confirmed=%t publications=%d, got %v", tc.wantConfirmed, publications, got)
				}
				_ = freshPeer.SetReadDeadline(time.Now().Add(time.Millisecond))
				if _, err := shimwire.NewReader(freshPeer).ReadLine(); err == nil {
					t.Fatal("the readback sent a second start or a grant")
				}
			})
		})
	}
}

// Stop the actual framed writer at a deterministic point relative to the
// terminating newline. A complete frame can still have a failed write reply.
type cutHeldWriter struct {
	net.Conn
	cut     string
	armed   atomic.Bool
	writes  atomic.Int32
	written chan int
}

func (w *cutHeldWriter) Write(p []byte) (int, error) {
	w.writes.Add(1)
	if !w.armed.CompareAndSwap(true, false) {
		return w.Conn.Write(p)
	}
	limit := len(p)
	switch w.cut {
	case "no-send":
		limit = 0
	case "partial":
		limit--
	}
	n := 0
	if limit > 0 {
		n, _ = w.Conn.Write(p[:limit])
	}
	w.written <- len(p) - n
	return n, net.ErrClosed
}

func TestHeldCommandRestartAtWriteBoundary(t *testing.T) {
	for _, cut := range []string{"lost-commit", "before-send", "no-send", "partial", "complete", "delayed"} {
		t.Run(cut, func(t *testing.T) { runHeldRestart(t, cut) })
	}
}

func TestStartupBeforeAckWaitsForTerminalHeldExecutable(t *testing.T) {
	runHeldRestart(t, "")
}

func runHeldRestart(t *testing.T, cut string) {
	t.Parallel()
	cmd, held, _ := capturedReplacement(t)
	g := newRig(t, nil)
	spec := workerSpec(t)
	old := g.spawn(spec)
	pod := g.pod(g.r.sandboxOf(spec.Claim))
	var credential string
	if slot, ok := spec.Claim.Slot(); ok {
		if v := g.secret(roleSecretName(pod.Name, launcherOf(slot))); v != nil {
			credential = string(v.Data[LauncherTokenFile])
		}
	}
	if credential == "" {
		t.Fatal("fixture lacks a role credential")
	}
	var wire *cutHeldWriter
	original := credential
	open := func(owner string, state shimwire.LauncherState) (net.Conn, *shimwire.Writer, *shimwire.Reader) {
		t.Helper()
		session := g.r.launchers.Accept(spec.Claim, launcherIssue(spec.Claim), g.keptSince(spec.Claim), shimwire.LauncherHello{
			PodUID: old.Sandbox.PodUID, LauncherID: owner, Token: credential, PreparesHarnesses: true, CredentialWait: true, GitHubFileHandoff: true,
		})
		server, peer := net.Pipe()
		wire = &cutHeldWriter{Conn: server, cut: cut, written: make(chan int, 1)}
		server = wire
		t.Cleanup(func() { _ = peer.Close() })
		_ = peer.SetDeadline(time.Now().Add(15 * time.Second))
		go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
		writer := shimwire.NewWriter(peer)
		if err := writer.WriteFrame(state); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the controller launcher's initial state", session.FirstState())
		return peer, writer, shimwire.NewReader(peer)
	}
	const owner = "retained-owner"
	publisher, _, _ := open(owner, launcherFirstState(old.Sandbox.Generation))
	current := g.r.launchers.SessionFor(spec.Claim)
	target, box := old, *old.Sandbox
	box.Generation = cmd.Generation
	target.Sandbox, target.Incarnation = &box, runtime.SandboxIncarnation(box.PodUID, cmd.Generation)
	cmd.ResumeSessionID = "same-conversation"
	h, err := current.PreparedHandoff(target, cmd)
	if err != nil {
		t.Fatal(err)
	}
	h.Previous, h.Session, h.SessionFile = &old, cmd.ResumeSessionID, cmd.ResumeFile
	boot := cmd.Files[bootTokenKey]
	h.Commitment = supervise.HarnessCommitment(h, boot)
	pending := supervise.Claim{Token: spec.Claim, Project: spec.Project, Role: spec.Role, Tree: spec.Tree, Issue: spec.Issue, PluginContract: 24,
		Generation: cmd.Generation, State: supervise.StateLaunching, Handoff: &h, Session: h.Session, SessionFile: cmd.ResumeFile,
		SessionRun: supervise.SessionRun{Backend: runtime.BackendOmp, Role: spec.Role, TurnFinished: true}}
	_ = publisher.Close()
	g.eventually("publisher absent", func() bool { return g.r.launchers.SessionFor(spec.Claim) == nil })
	machine, store, _ := restoredSandboxMachine(t, g, spec, pending)
	wait := func() {
		t.Helper()
		if machine.RecoverHarness(g.ctx, boot) == nil || machine.RecoverStoppedHarness(g.ctx) == nil ||
			store.claim.Generation != cmd.Generation || store.claim.Handoff == nil || len(store.claim.BootTokenHash) != 0 {
			t.Fatal("an incomplete or conflicting command authorized a launch")
		}
	}
	wait()
	waiting, _, _ := open(owner, launcherFirstState(cmd.Generation))
	wait()
	_ = waiting.Close()
	refusal := shimwire.LauncherStartResult{ID: cmd.ID, Error: "readiness expired", RetiredGeneration: held.StoppedGeneration, Recovery: &held}
	readback := shimwire.LauncherState{LastStart: &refusal, LastExit: &shimwire.LauncherExit{Generation: cmd.Generation, Code: 143}}
	conflict, _, _ := open("other-owner", readback)
	wait()
	_ = conflict.Close()
	credential += "-rotated"
	rotated, _, _ := open(owner, readback)
	wait()
	_ = rotated.Close()
	credential = original
	for _, fault := range []string{"command", "exit", "receipt", "retired", "child"} {
		wrong, outcome, receipt, exit := readback, refusal, held, *readback.LastExit
		wrong.LastStart, wrong.LastExit, outcome.Recovery = &outcome, &exit, &receipt
		switch fault {
		case "command":
			outcome.ID += "-other"
		case "exit":
			exit.Generation++
		case "receipt":
			receipt.ID = cmd.PreparedHarness
		case "retired":
			outcome.RetiredGeneration = 0
		case "child":
			wrong.Child = launcherFirstState(cmd.Generation + 1).Child
		}
		other, _, _ := open(owner, wrong)
		wait()
		_ = other.Close()
	}
	missing := refusal
	missing.Recovery = nil
	stopped, _, _ := open(owner, shimwire.LauncherState{LastStart: &missing, LastExit: readback.LastExit})
	failed, failedStore, _ := restoredSandboxMachine(t, g, spec, pending)
	if err := failed.RecoverStoppedHarness(g.ctx); err != nil || failedStore.claim.Handoff != nil ||
		failedStore.claim.State != supervise.StateFailed || failedStore.claim.Generation != cmd.Generation ||
		failedStore.claim.Locator != nil || len(failedStore.claim.BootTokenHash) != 0 {
		t.Fatal("authenticated terminal failure stayed pending or authorized a replacement")
	}
	_ = stopped.Close()
	if cut != "" {
		priorPeer, priorWriter, priorReader := open(owner, readback)
		originalWire := wire
		recorded := make(chan supervise.Claim, 1)
		// Even if the old controller observes a completed write on reconnect,
		// interrupt its confirmation so the second controller must read the marker.
		store.beforeConfirmation = func(context.Context) error { return runtime.ErrHarnessRetirementChanged }
		var once sync.Once
		store.afterHeldWrite = func(row supervise.Claim) error {
			once.Do(func() { recorded <- row })
			if cut == "lost-commit" {
				return pg.ErrCommitOutcomeUnknown
			}
			return nil
		}
		boundary, resume := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(resume) })
		defer unblock()
		g.r.launchers.beforeStart = func(context.Context, claim.Token) {
			close(boundary)
			<-resume
			if cut != "delayed" && cut != "before-send" {
				originalWire.armed.Store(true)
			}
		}
		sent := make(chan shimwire.LauncherStart, 2)
		discards := make(chan struct{}, 2)
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			for {
				frame, err := readFrameForGrant(priorReader)
				if err != nil {
					return
				}
				switch v := frame.(type) {
				case shimwire.LauncherStart:
					sent <- v
				case shimwire.LauncherDiscardHarness:
					discards <- struct{}{}
					_ = priorWriter.WriteFrame(shimwire.LauncherPrepareHarnessResult{ID: v.ID, OK: true})
				case shimwire.LauncherRefreshGitHub:
					_ = priorWriter.WriteFrame(shimwire.LauncherRefreshGitHubResult{ID: v.ID, OK: true})
				default:
					t.Errorf("unexpected held operation %T", v)
					return
				}
			}
		}()
		result := make(chan error, 1)
		go func() { result <- machine.RecoverStoppedHarness(g.ctx) }()
		row := testwait.Receive(t, "durable held marker", recorded)
		if row.Handoff == nil || row.Handoff.RetryOf == nil || row.Handoff.RetryOf.Command != cmd.ID ||
			row.Handoff.RetryOf.Receipt != held || row.Generation != cmd.Generation+1 || row.Locator != nil ||
			len(row.BootTokenHash) != 0 || row.Session != pending.Session || row.SessionFile != pending.SessionFile {
			t.Fatal("held write lost its non-authorizing predecessor")
		}
		if cut != "lost-commit" {
			testwait.Receive(t, "before held write", boundary)
		}
		var replacement net.Conn
		if cut == "before-send" {
			replacement, _, _ = open(owner, readback)
		}
		unblock()
		if cut == "partial" || cut == "no-send" || cut == "complete" {
			missing := testwait.Receive(t, "actual missing frame bytes", originalWire.written)
			if cut == "partial" && missing != 1 || cut == "no-send" && missing <= 1 || cut == "complete" && missing != 0 {
				t.Fatal("incorrect write cut")
			}
		}
		var issued shimwire.LauncherStart
		if cut == "complete" || cut == "delayed" {
			issued = testwait.Receive(t, "only complete held command", sent)
			if issued.ID != row.Handoff.Command || issued.Generation != row.Generation || issued.PreparedHarness != held.ID {
				t.Fatal("different complete command")
			}
			if cut == "delayed" {
				if err := priorWriter.WriteFrame(readback); err != nil {
					t.Fatal(err)
				}
				if proof := g.r.WatchHarness(*row.Handoff); proof.Current() {
					t.Fatal("a delayed predecessor report authorized a second start")
				}
			}
			live := readback
			live.Child = &shimwire.LauncherChild{Generation: issued.Generation, PID: 42, Starting: issued.ID}
			replacement, _, _ = open(owner, live)
		} else if cut == "partial" || cut == "no-send" {
			replacement, _, _ = open(owner, readback)
		}
		err := testwait.Receive(t, "old controller settled", result)
		if cut == "lost-commit" && !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
			t.Fatal("missing uncertain reply")
		}
		g.r.launchers.beforeStart = nil
		_ = priorPeer.Close()
		testwait.Receive(t, "old peer finished", finished)
		if len(discards) != 0 || len(sent) != 0 {
			t.Fatal("a retained receipt was discarded or issued twice")
		}
		if err == nil || !reflect.DeepEqual(store.claim, row) {
			t.Fatal("first controller lost or replaced the committed held marker")
		}
		machine, store, _ = restoredSandboxMachine(t, g, spec, store.claim)
		if issued.ID != "" {
			defer replacement.Close()
			before := wire.writes.Load()
			p := store.claim.AwaitHarness(issued.Files[bootTokenKey], g.r)
			if p == nil || !p.Current() || store.claim.AwaitHarness(boot, g.r) != nil ||
				machine.RecoverStoppedHarness(g.ctx) == nil || machine.RecoverHarness(g.ctx, issued.Files[bootTokenKey]) == nil ||
				wire.writes.Load() != before || store.claim.BoundHarness != nil || store.claim.Generation != row.Generation ||
				store.claim.Session != pending.Session || len(store.claim.BootTokenHash) != 0 {
				t.Fatal("an in-flight readback must authorize only the readiness handshake")
			}
			return
		}
		if replacement != nil {
			_ = replacement.Close()
		}
		for _, bad := range []string{"late-live", "rotated", "different-receipt", "wrong-command", "missing-receipt"} {
			state, last, receipt := readback, refusal, held
			state.LastStart, last.Recovery = &last, &receipt
			switch bad {
			case "missing-receipt":
				last.Recovery = nil
			case "late-live":
				state.Child = launcherFirstState(old.Sandbox.Generation).Child
			case "rotated":
				credential += "-new"
			case "different-receipt":
				receipt.ID += "-other"
			case "wrong-command":
				last.ID += "-other"
			}
			other, _, _ := open(owner, state)
			if machine.RecoverStoppedHarness(g.ctx) == nil || machine.RecoverHarness(g.ctx, boot) == nil || store.claim.Generation != row.Generation {
				t.Fatal("conflicting predecessor consumed held generation")
			}
			credential = original
			_ = other.Close()
		}
	}
	fresh, writer, reader := open(owner, readback)
	attempts := make(chan shimwire.LauncherStart, 2)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		defer fresh.Close()
		for {
			frame, err := readFrameForGrant(reader)
			if err != nil {
				return
			}
			var reply []shimwire.Frame
			switch command := frame.(type) {
			case shimwire.LauncherDiscardHarness:
				reply = []shimwire.Frame{shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true}}
			case shimwire.LauncherPrepareHarness:
				reply = []shimwire.Frame{shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true, Harness: command.Harness}}
			case shimwire.LauncherStart:
				attempts <- command
				var running uint64
				reply, _ = answerGeneration(command, &running)
			case shimwire.LauncherRefreshGitHub:
				reply = []shimwire.Frame{shimwire.LauncherRefreshGitHubResult{ID: command.ID, OK: true}}
			default:
				t.Errorf("the reconnected launcher received %T after the lost challenge", frame)
				return
			}
			for _, frame := range reply {
				if err := writer.WriteFrame(frame); err != nil {
					return
				}
			}
		}
	}()
	if err := machine.RecoverStoppedHarness(g.ctx); err != nil {
		t.Fatal(err)
	}
	if err := machine.RecoverStoppedHarness(g.ctx); err == nil || len(attempts) != 1 {
		t.Fatal("the same terminal proof was consumed twice")
	}
	retry := <-attempts
	if retry.Generation != cmd.Generation+1 || retry.PreparedHarness != held.ID || retry.Replace != nil ||
		retry.ResumeFile != pending.SessionFile || retry.ResumeSessionID != pending.Session ||
		store.claim.Session != pending.Session || store.claim.BoundHarness == nil || store.claim.Handoff != nil {
		t.Fatal("held start lost the executable or conversation")
	}
	_ = fresh.Close()
	testwait.Receive(t, "held retry peer closed", ended)
}

func TestStartupRetriesOnlyProvenFreshController(t *testing.T) {
	restorePreparedController(t, true)
}

func TestStartupRecoversOnlyTheAcknowledgedPreparedCommand(t *testing.T) {
	restorePreparedController(t, false)
}

func restorePreparedController(t *testing.T, stopped bool) {
	t.Parallel()
	selection := filepath.Join(t.TempDir(), "harnesses.json")
	if err := os.WriteFile(selection, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Pod.Env = map[string]string{harnessConfigFile: selection}
	}))
	spec := controllerSpec(t)
	old := g.spawn(spec)
	if err := os.WriteFile(selection, []byte(`{"LEGION_HARNESS_OMP_VERSION":"1.2.3","LEGION_HARNESS_OMP_SHA256":"`+strings.Repeat("a", 64)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	const oldSession = "controller-session"
	const journalEntry = "{\"type\":\"session\",\"id\":\"controller-session\"}\n"
	journal := filepath.Join(t.TempDir(), "controller.jsonl")
	if err := os.WriteFile(journal, []byte(journalEntry), 0o600); err != nil {
		t.Fatal(err)
	}
	boot, capability := supervise.HashBootToken(t.Name()), []byte(t.Name())
	machine, store, _ := restoredSandboxMachine(t, g, spec, supervise.Claim{
		Token: spec.Claim, Project: spec.Project, Role: claim.RoleController,
		State: supervise.StateIdle, Generation: old.Sandbox.Generation, Locator: &old,
		BootTokenHash: boot, CapabilityHash: capability,
		PluginContract: 23, Session: oldSession, SessionFile: journal,
		SessionRun: supervise.SessionRun{Backend: runtime.BackendOmp, Role: claim.RoleController, TurnFinished: true, Ends: 2},
	})
	open := func(owner string, state shimwire.LauncherState) (net.Conn, *shimwire.Writer, *shimwire.Reader) {
		t.Helper()
		session := g.r.launchers.Accept(spec.Claim, "", g.keptSince(spec.Claim), shimwire.LauncherHello{
			PodUID: old.Sandbox.PodUID, LauncherID: owner, PreparesHarnesses: true, CredentialWait: true, GitHubFileHandoff: true,
		})
		server, peer := net.Pipe()
		t.Cleanup(func() { _ = peer.Close() })
		_ = peer.SetDeadline(time.Now().Add(15 * time.Second))
		go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
		writer := shimwire.NewWriter(peer)
		if err := writer.WriteFrame(state); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the controller launcher's initial state", session.FirstState())
		return peer, writer, shimwire.NewReader(peer)
	}
	peer, writer, reader := open("owner", launcherFirstState(old.Sandbox.Generation))
	done := make(chan error, 1)
	go func() { done <- machine.Handle(g.ctx, supervise.StalePlugin{Claim: spec.Claim, Trigger: "sweep"}) }()
	frame, err := readFrameForGrant(reader)
	prepare, ok := frame.(shimwire.LauncherPrepareHarness)
	if err != nil || !ok {
		t.Fatalf("the stale controller did not prepare a replacement: %T, %v", frame, err)
	}
	if err := writer.WriteFrame(shimwire.LauncherPrepareHarnessResult{ID: prepare.ID, OK: true, Harness: prepare.Harness}); err != nil {
		t.Fatal(err)
	}
	frame, err = readFrameForGrant(reader)
	first, ok := frame.(shimwire.LauncherStart)
	if err != nil || !ok || first.Replace == nil || first.Replace.Generation != old.Sandbox.Generation ||
		!first.AwaitCredential || first.ResumeFile != "" || first.ResumeSession != "" {
		t.Fatalf("the prepared start was not a fresh replacement: %T, %v", frame, err)
	}
	generation := old.Sandbox.Generation
	if err := writer.WriteFrame(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: generation, Code: 143}}); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteFrame(shimwire.LauncherStartResult{ID: first.ID, StoppedGeneration: generation, Challenge: strings.Repeat("a", 32)}); err != nil {
		t.Fatal(err)
	}
	frame, err = readFrameForGrant(reader)
	grant, ok := frame.(shimwire.LauncherCredentialReady)
	if err != nil || !ok || !grant.Ready || grant.ID != first.ID {
		t.Fatal("missing prepared grant")
	}
	// Snapshot the durable row a daemon would read after HelloAck, while
	// the original publisher is still waiting for the final ready marker.
	pending := store.claim
	presented := first.Files[bootTokenKey]
	if pending.Handoff == nil || presented == "" || pending.Handoff.Command != first.ID || pending.Locator != nil ||
		len(pending.BootTokenHash) != 0 || len(pending.CapabilityHash) != 0 ||
		reflect.DeepEqual(pending.Handoff.Commitment, supervise.HashBootToken(presented)) ||
		strings.Contains(first.ID, presented) || !reflect.DeepEqual(machine.Published().Handoff, pending.Handoff) {
		t.Fatal("incomplete or authorizing pending record")
	}
	if g.r.ServingGeneration(old) {
		t.Fatal("retired generation still serves credentials")
	}
	success := shimwire.LauncherStartResult{ID: first.ID, OK: true, RunningGeneration: first.Generation}
	live := launcherFirstState(first.Generation)
	live.LastStart = &success
	for _, response := range []shimwire.Frame{live, success} {
		if err := writer.WriteFrame(response); err != nil {
			t.Fatal(err)
		}
	}
	if err := testwait.Receive(t, "original publication", done); err != nil {
		t.Fatal(err)
	}
	if machine.Claim().Handoff != nil || !reflect.DeepEqual(machine.Claim().BootTokenHash, supervise.HashBootToken(presented)) {
		t.Fatal("the original publisher did not finalize the exact launch")
	}
	_ = peer.Close()
	g.eventually("original connection closed", func() bool { return g.r.launchers.SessionFor(spec.Claim) == nil })
	restored, durable, _ := restoredSandboxMachine(t, g, spec, pending)
	if stopped {
		h := pending.Handoff
		if h == nil || !h.Fresh || h.Held || pending.Session != "" || pending.SessionFile != "" {
			t.Fatal("fresh intent did not survive the pending write")
		}
		refusal := shimwire.LauncherStartResult{ID: h.Command, Error: "readiness expired", RetiredGeneration: generation}
		state := shimwire.LauncherState{LastStart: &refusal, LastExit: &shimwire.LauncherExit{Generation: first.Generation, Code: 143}}
		fresh, writer, reader := open(h.Launcher, state)
		attempts := make(chan shimwire.LauncherStart, 2)
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			defer fresh.Close()
			for {
				frame, err := readFrameForGrant(reader)
				if err != nil {
					return
				}
				var reply []shimwire.Frame
				switch command := frame.(type) {
				case shimwire.LauncherDiscardHarness:
					reply = []shimwire.Frame{shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true}}
				case shimwire.LauncherPrepareHarness:
					reply = []shimwire.Frame{shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true, Harness: command.Harness}}
				case shimwire.LauncherStart:
					attempts <- command
					var running uint64
					reply, _ = answerGeneration(command, &running)
				case shimwire.LauncherRefreshGitHub:
					reply = []shimwire.Frame{shimwire.LauncherRefreshGitHubResult{ID: command.ID, OK: true}}
				default:
					t.Errorf("the reconnected launcher received %T after the lost challenge", frame)
					return
				}
				for _, frame := range reply {
					if err := writer.WriteFrame(frame); err != nil {
						return
					}
				}
			}
		}()
		if err := restored.RecoverStoppedHarness(g.ctx); err != nil || len(attempts) != 1 {
			t.Fatal("proven fresh controller did not take one ordinary retry")
		}
		retry := <-attempts
		if retry.Generation != first.Generation+1 || retry.Replace != nil || retry.ResumeFile != "" ||
			retry.ResumeSession != "" || retry.ResumeSessionID != "" || durable.claim.Handoff != nil || durable.claim.Locator == nil ||
			restored.RecoverStoppedHarness(g.ctx) == nil || len(attempts) != 0 {
			t.Fatal("fresh controller recovered a stale session or retried twice")
		}
		_ = fresh.Close()
		testwait.Receive(t, "controller retry complete", ended)
		return
	}
	refuse := func(reason string, boot string) {
		t.Helper()
		if restored.RecoverHarness(g.ctx, boot) == nil || durable.claim.Locator != nil || len(durable.claim.BootTokenHash) != 0 ||
			restored.Published().Handoff == nil || restored.Published().Generation != first.Generation {
			t.Fatalf("unverified launch accepted at %s", reason)
		}
	}
	refuse("publisher absent", presented)
	if released, err := restored.ReleaseUnfinishedLaunch(g.ctx); released || err == nil {
		t.Fatal("startup released a pending launch")
	}
	handoff := *pending.Handoff
	for _, reason := range []string{"no-result", "wrong-command", "wrong-launcher", "wrong-generation", "refused", "stopped"} {
		owner, state, last := handoff.Launcher, launcherFirstState(first.Generation), success
		state.LastStart = &last
		switch reason {
		case "no-result":
			state.LastStart = nil
		case "wrong-command":
			last.ID += "-other"
		case "wrong-launcher":
			owner += "-other"
		case "wrong-generation":
			state.Child.Generation++
			last.RunningGeneration++
		case "refused":
			state.Child = nil
			last = shimwire.LauncherStartResult{ID: first.ID, Error: "refused"}
		case "stopped":
			state.Child, state.LastExit = nil, &shimwire.LauncherExit{Generation: first.Generation, Code: 143}
		}
		other, _, _ := open(owner, state)
		refuse(reason, presented)
		_ = other.Close()
	}
	current, _, recovered := open(handoff.Launcher, live)
	defer current.Close()
	refuse("wrong presentation", presented+"-other")
	changed := handoff
	changed.Credential[0] ^= 1
	if check := g.r.HarnessOwner(changed); check != nil && check() {
		t.Fatal("same identity with another credential accepted")
	}
	durable.beforeConfirmation = func(ctx context.Context) error {
		if runtime.HarnessRetirementFrom(ctx) == nil || runtime.CheckHarnessRetirement(ctx) != nil {
			t.Fatal("missing precommit ownership guard")
		}
		return runtime.ErrHarnessRetirementChanged
	}
	refuse("publication refused", presented)
	durable.beforeConfirmation = nil
	if err := restored.RecoverHarness(g.ctx, presented); err != nil {
		t.Fatal(err)
	}
	for _, got := range []supervise.Claim{restored.Published(), durable.claim} {
		if got.Locator == nil || got.Locator.Incarnation != handoff.Target.Incarnation || got.Handoff != nil ||
			got.Generation != first.Generation || !reflect.DeepEqual(got.BootTokenHash, supervise.HashBootToken(presented)) {
			t.Fatal("restored publisher did not retain the acknowledged generation")
		}
	}
	if restored.RecoverHarness(g.ctx, presented) == nil {
		t.Fatal("completed handoff replayed")
	}
	_ = current.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, err := recovered.ReadLine(); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("startup issued another launcher command or lost the connection")
	}
	if got, err := os.ReadFile(journal); err != nil || string(got) != journalEntry {
		t.Fatalf("the old journal changed: %v", err)
	}
	row := durable.claim
	if row.BoundHarness == nil || row.BoundHarness.Command != first.ID {
		t.Fatal("restoration did not retain the command")
	}
	tokens := api.NewBootTokens(committedHarnessBoot{row})
	tokens.Serving = func(c supervise.Claim) bool {
		owner := g.r.HarnessOwner(*c.BoundHarness)
		return owner != nil && owner()
	}
	tokens.Watch = func(c supervise.Claim) runtime.HarnessObservation {
		return g.r.WatchHarness(*c.BoundHarness)
	}
	resolve := func(raw string) (claim.Token, uint64, bool, bool, error) {
		got, ok, err := tokens.ResolveHello(t.Context(), raw)
		return got.Claim, got.Generation, got.Stale, ok, err
	}
	entered, proceed := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(proceed) })
	defer resume()
	released := make(chan struct{})
	var bound func() bool
	bind := func(ctx context.Context, raw string, owner claim.Token, generation uint64, closePeer func()) (func() bool, func(), *runtime.HelloPermit) {
		valid, release, permit := tokens.BindHello(ctx, raw, owner, generation, closePeer)
		bound = valid
		close(entered)
		<-proceed
		return valid, func() {
			release()
			close(released)
		}, permit
	}
	ln, err := stream.Listen(t.Context(), "tcp://127.0.0.1:0", resolve, stream.Options{
		RPCTimeout: 5 * time.Second, BindHello: bind,
	})
	if err != nil {
		t.Fatal(err)
	}
	client, err := net.DialTimeout("tcp", strings.TrimPrefix(ln.Addr(), "tcp://"), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	if err := shimwire.NewWriter(client).WriteFrame(shimwire.Hello2{BootToken: presented}); err != nil {
		t.Fatal(err)
	}
	input := shimwire.NewReader(client)
	testwait.Receive(t, "restored writer after first check", entered)
	if bound == nil || !bound() {
		t.Fatal("restored peer was never authenticated")
	}
	displaced, _, _ := open(handoff.Launcher, live)
	defer displaced.Close()
	resume()
	if line, err := input.ReadLine(); len(line) != 0 || !errors.Is(err, io.EOF) || bound() {
		t.Fatalf("displaced binding returned %d bytes and %v, want a closed connection without an acknowledgment", len(line), err)
	}
	testwait.Receive(t, "restored binding released", released)
	if _, ok := ln.Conn(spec.Claim); ok {
		t.Fatal("a displaced binding was published")
	}
}

func TestSupervisorRetriesFreshControllerAfterBoundRetirement(t *testing.T) {
	t.Parallel()
	for _, proof := range []string{"live during claim write", "retired", "no_retired_generation", "different_launcher", "disconnect-live", "disconnect-held", "disconnect-wrong-exit", "disconnect-rotated", "disconnect-ungranted", "disconnect-fresh", "disconnect-fresh-wrong-exit", "disconnect-fresh-wrong-credential"} {
		t.Run(proof, func(t *testing.T) {
			t.Parallel()
			selection := filepath.Join(t.TempDir(), "harnesses.json")
			if err := os.WriteFile(selection, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			g := newRig(t, nil, withOptions(func(o *Options) {
				o.Pod.Env = map[string]string{harnessConfigFile: selection}
			}))
			spec := controllerSpec(t)
			old := g.spawn(spec)
			if err := os.WriteFile(selection, []byte(`{"LEGION_HARNESS_OMP_VERSION":"1.2.3","LEGION_HARNESS_OMP_SHA256":"`+strings.Repeat("a", 64)+`"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			const oldSession = "controller-session"
			const journalEntry = "{\"type\":\"session\",\"id\":\"controller-session\"}\n"
			journal := filepath.Join(t.TempDir(), "controller.jsonl")
			if err := os.WriteFile(journal, []byte(journalEntry), 0o600); err != nil {
				t.Fatal(err)
			}
			boot, capability := supervise.HashBootToken(t.Name()), []byte(t.Name())
			machine, store, _ := restoredSandboxMachine(t, g, spec, supervise.Claim{
				Token: spec.Claim, Project: spec.Project, Role: claim.RoleController,
				State: supervise.StateIdle, Generation: old.Sandbox.Generation, Locator: &old,
				BootTokenHash: boot, CapabilityHash: capability,
				PluginContract: 23, Session: oldSession, SessionFile: journal,
				SessionRun: supervise.SessionRun{Backend: runtime.BackendOmp, Role: claim.RoleController, TurnFinished: true, Ends: 2},
			})
			open := func(owner string, state shimwire.LauncherState) (net.Conn, *shimwire.Writer, *shimwire.Reader) {
				t.Helper()
				var credential string
				if proof == "disconnect-fresh-wrong-credential" && state.LastStart != nil {
					credential = "independent-rotation"
				}
				session := g.r.launchers.Accept(spec.Claim, "", g.keptSince(spec.Claim), shimwire.LauncherHello{
					PodUID: old.Sandbox.PodUID, LauncherID: owner, Token: credential, PreparesHarnesses: true, CredentialWait: true, GitHubFileHandoff: true,
				})
				server, peer := net.Pipe()
				t.Cleanup(func() { _ = peer.Close() })
				_ = peer.SetDeadline(time.Now().Add(15 * time.Second))
				go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
				writer := shimwire.NewWriter(peer)
				if err := writer.WriteFrame(state); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "the controller launcher's initial state", session.FirstState())
				return peer, writer, shimwire.NewReader(peer)
			}
			peer, writer, reader := open("owner", launcherFirstState(old.Sandbox.Generation))
			entered, release := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			defer resume()
			guarded := proof == "live during claim write" || strings.HasPrefix(proof, "disconnect-")
			if guarded {
				store.beforeLaunchWrite = func(ctx context.Context) error {
					if runtime.HarnessRetirementFrom(ctx) == nil || runtime.CheckHarnessRetirement(ctx) != nil {
						return errors.New("missing stop evidence at the claim write")
					}
					close(entered)
					select {
					case <-release:
						return runtime.CheckHarnessRetirement(ctx)
					case <-ctx.Done():
						return ctx.Err()
					}
				}
			}
			done := make(chan error, 1)
			go func() { done <- machine.Handle(g.ctx, supervise.StalePlugin{Claim: spec.Claim, Trigger: "sweep"}) }()
			frame, err := readFrameForGrant(reader)
			prepare, ok := frame.(shimwire.LauncherPrepareHarness)
			if err != nil || !ok {
				t.Fatalf("the stale controller did not prepare a replacement: %T, %v", frame, err)
			}
			if err := writer.WriteFrame(shimwire.LauncherPrepareHarnessResult{ID: prepare.ID, OK: true, Harness: prepare.Harness}); err != nil {
				t.Fatal(err)
			}
			frame, err = readFrameForGrant(reader)
			first, ok := frame.(shimwire.LauncherStart)
			if err != nil || !ok || first.Replace == nil || first.Replace.Generation != old.Sandbox.Generation ||
				!first.AwaitCredential || first.ResumeFile != "" || first.ResumeSession != "" {
				t.Fatalf("the prepared start was not a fresh replacement: %T, %v", frame, err)
			}
			generation := old.Sandbox.Generation
			if guarded {
				if err := writer.WriteFrame(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: generation, Code: 143}}); err != nil {
					t.Fatal(err)
				}
				if err := writer.WriteFrame(shimwire.LauncherStartResult{ID: first.ID, StoppedGeneration: generation, Challenge: strings.Repeat("a", 32)}); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "claim write reached", entered)
				store.beforeLaunchWrite = nil
				if proof == "live during claim write" {
					if err := writer.WriteFrame(launcherFirstState(generation)); err != nil {
						t.Fatal(err)
					}
					g.eventually("the launcher reader progressed during storage", func() bool {
						state, ok := g.r.launchers.State(spec.Claim, old.Sandbox.PodUID)
						return ok && state.Child != nil && state.Child.Generation == generation
					})
					resume()
					if _, err := reader.ReadLine(); err == nil {
						t.Fatal("a grant followed a revoked publication")
					}
				} else {
					_ = peer.Close()
					g.eventually("guarded launcher disconnected", func() bool {
						return g.r.launchers.SessionFor(spec.Claim) == nil
					})
				}
			} else {
				_ = peer.Close()
			}
			owner := "owner"
			if proof == "disconnect-rotated" || proof == "different_launcher" {
				owner = "successor"
			}
			saved := shimwire.LauncherStartResult{ID: first.ID, Error: "the connection ended while awaiting the credential"}
			if proof != "no_retired_generation" {
				saved.RetiredGeneration = old.Sandbox.Generation
			}
			held := shimwire.LauncherHarnessRecovery{ID: "held", StoppedGeneration: generation, Harness: shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: strings.Repeat("a", 64)}}
			readback := shimwire.LauncherState{
				LastExit: &shimwire.LauncherExit{Generation: old.Sandbox.Generation, Code: 143}, LastStart: &saved,
			}
			live := proof == "live during claim write" || proof == "disconnect-live"
			if live {
				readback = launcherFirstState(generation)
			} else if strings.HasPrefix(proof, "disconnect-fresh") {
				if proof == "disconnect-fresh-wrong-exit" {
					readback.LastExit.Generation = first.Generation
				}
			} else if guarded {
				saved.Recovery = &held
				if proof == "disconnect-wrong-exit" {
					readback.LastExit.Generation++
				}
				if proof == "disconnect-ungranted" {
					readback = launcherFirstState(first.Generation)
					readback.LastStart = &shimwire.LauncherStartResult{ID: first.ID, OK: true, RunningGeneration: first.Generation}
				}
			}
			fresh, writer, reader := open(owner, readback)
			resume()
			attempts := make(chan shimwire.LauncherStart, 2)
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				defer fresh.Close()
				for {
					frame, err := readFrameForGrant(reader)
					if err != nil {
						return
					}
					var reply []shimwire.Frame
					switch command := frame.(type) {
					case shimwire.LauncherDiscardHarness:
						reply = []shimwire.Frame{shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true}}
					case shimwire.LauncherPrepareHarness:
						reply = []shimwire.Frame{shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true, Harness: command.Harness}}
					case shimwire.LauncherStart:
						attempts <- command
						var running uint64
						reply, _ = answerGeneration(command, &running)
					case shimwire.LauncherRefreshGitHub:
						reply = []shimwire.Frame{shimwire.LauncherRefreshGitHubResult{ID: command.ID, OK: true}}
					default:
						t.Errorf("the reconnected launcher received %T after the lost challenge", frame)
						return
					}
					for _, frame := range reply {
						if err := writer.WriteFrame(frame); err != nil {
							return
						}
					}
				}
			}()
			err = testwait.Receive(t, "the supervisor's retirement decision", done)
			_ = fresh.Close()
			testwait.Receive(t, "the reconnected launcher to finish", ended)
			after := machine.Claim()
			if live {
				var preserved *runtime.HarnessStartPreserved
				if !errors.As(err, &preserved) || len(attempts) != 0 {
					t.Fatalf("live incumbent not preserved: %v", err)
				}
				for _, got := range []supervise.Claim{machine.Claim(), machine.View().Claim, store.claim} {
					if got.State != supervise.StateIdle || got.Generation != generation || got.Locator == nil || got.Locator.Incarnation != old.Incarnation ||
						got.Session != oldSession || got.SessionFile != journal || !reflect.DeepEqual(got.BootTokenHash, boot) || !reflect.DeepEqual(got.CapabilityHash, capability) {
						t.Fatal("refused publication changed the incumbent registration, session or credential")
					}
				}
			} else if proof == "disconnect-held" {
				if err != nil || len(attempts) != 1 {
					t.Fatalf("held recovery starts = %d: %v", len(attempts), err)
				}
				retry := <-attempts
				if retry.Generation != first.Generation+1 || retry.PreparedHarness != held.ID || retry.Replace != nil || retry.AwaitCredential ||
					after.Generation != retry.Generation || after.Locator == nil || store.claim.Generation != retry.Generation ||
					len(after.BootTokenHash) == 0 || !reflect.DeepEqual(store.claim.BootTokenHash, after.BootTokenHash) {
					t.Fatal("recovery did not publish exactly the held executable's successor")
				}
			} else if proof == "disconnect-fresh" || proof == "retired" {
				if err != nil || len(attempts) != 1 {
					t.Fatalf("proved retirement must allow one fresh retry, got %d retries and %v", len(attempts), err)
				}
				retry := <-attempts
				if retry.Generation != first.Generation+1 || retry.Replace != nil || retry.AwaitCredential ||
					retry.ResumeFile != "" || retry.ResumeSession != "" {
					t.Fatal("the retry replayed the replacement, the grant, or the retired journal")
				}
				for _, got := range []supervise.Claim{after, store.claim} {
					if got.Generation != retry.Generation || got.Budgets.LaunchFailures != 1 || got.Session != "" || got.SessionFile != "" ||
						got.Abandoned.Session != oldSession || got.Abandoned.SessionFile != journal || got.EndedWork.Generation != old.Sandbox.Generation {
						t.Fatal("the retry did not record the retired controller and charge one failure")
					}
				}
			} else if !errors.Is(err, runtime.ErrHarnessUnconfirmed) || len(attempts) != 0 ||
				after.Generation != old.Sandbox.Generation || after.Session != oldSession || after.SessionFile != journal {
				t.Fatalf("uncertain retirement must keep the original claim without retry, got %d retries and %v", len(attempts), err)
			}
			if got, err := os.ReadFile(journal); err != nil || string(got) != journalEntry {
				t.Fatalf("the old journal changed: %v", err)
			}
		})
	}
}

func readFrameForGrant(reader *shimwire.Reader) (shimwire.Frame, error) {
	line, err := reader.ReadLine()
	if err != nil {
		return nil, err
	}
	return shimwire.Decode(line)
}
