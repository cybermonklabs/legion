package daemon

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/supervise/supervisetest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// fixedClaimStore answers every boot token hash with the one claim it is given, or as unknown
// when found is false: a fake for tests that control exactly what ClaimByBootTokenHash, the
// durable Postgres fact helloResolver checks before ever waiting on restoration, returns.
type fixedClaimStore struct {
	claim supervise.Claim
	found bool
}

func (s fixedClaimStore) ClaimByBootTokenHash(context.Context, []byte) (supervise.Claim, bool, error) {
	return s.claim, s.found, nil
}

// An unknown boot token — no claim this daemon's store holds minted it — is rejected at once,
// bounded by its own resolve timeout, never held waiting for restoration: the worker-stream port
// is plaintext and reachable from any pod, so holding an unresolved connection with no deadline
// would let a garbage token pin a goroutine and a file descriptor for the whole boot wait, with no
// cap on how many a client could open.
func TestHelloResolverRejectsAnUnknownTokenAtOnceDuringTheBootWait(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(context.Background(), nil, "PROJECT", "PROJECT", "", quietLogger())
	const resolveTimeout = 20 * time.Millisecond
	resolve := sup.helloResolver(api.NewBootTokens(fixedClaimStore{found: false}), resolveTimeout)

	done := make(chan struct{})
	go func() {
		resolve("garbage-token")
		close(done)
	}()

	select {
	case <-done:
		// Rejected without ever waiting on restoration, which never closes in this test.
	case <-time.After(time.Second):
		t.Fatal("an unknown token was held rather than rejected at once: a garbage token must not pin a goroutine and a file descriptor for the whole boot wait")
	}
}

// A boot token a real claim minted — ClaimByBootTokenHash finds it — is held until restoration,
// not rejected: a live pane reconnecting while the boot's readiness gate still waits out an
// unreachable NATS or Dispatch (daemon.go's run, LEGION-580) waits on s.restored alone, with no
// deadline of its own, and is judged only once restoration closes it (supervision.start, once every
// stored claim has its machine, the boot orphan reconciliation has run and the terminal replay has
// applied what no daemon applied).
func TestHelloResolverHoldsAKnownTokenUntilRestoredRatherThanRejectingItAfterTheTimeout(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(context.Background(), nil, "PROJECT", "PROJECT", "", quietLogger())
	const resolveTimeout = 20 * time.Millisecond
	store := fixedClaimStore{found: true, claim: supervise.Claim{Token: claim.Token("a-claim"), Generation: 1}}
	resolve := sup.helloResolver(api.NewBootTokens(store), resolveTimeout)

	done := make(chan struct{})
	go func() {
		resolve("a-real-boot-token")
		close(done)
	}()

	select {
	case <-done:
		t.Fatal("the resolver returned before restoration; a known token must be held, not rejected on the resolve timeout")
	case <-time.After(10 * resolveTimeout):
		// Comfortably longer than the resolve timeout: still blocked proves the wait is on
		// restoration, not that bound.
	}

	close(sup.restored)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the resolver never returned after restoration closed")
	}
}

// A hold on a known token is released, not left dangling, when the boot gives up rather than
// becoming ready: supervision.stop cancels s.ctx before the worker stream closes
// (daemon.go's run), so every held hello returns rather than leaking the goroutine and the
// connection it would otherwise pin forever.
func TestHelloResolverReleasesAKnownTokenWhenTheBootGivesUpRatherThanBecomingReady(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	sup := newSupervisor(ctx, nil, "PROJECT", "PROJECT", "", quietLogger())
	const resolveTimeout = 20 * time.Millisecond
	store := fixedClaimStore{found: true, claim: supervise.Claim{Token: claim.Token("a-claim"), Generation: 1}}
	resolve := sup.helloResolver(api.NewBootTokens(store), resolveTimeout)

	done := make(chan struct{})
	go func() {
		resolve("a-real-boot-token")
		close(done)
	}()

	select {
	case <-done:
		t.Fatal("the resolver returned before the boot gave up; a known token must be held until then")
	case <-time.After(10 * resolveTimeout):
		// Comfortably longer than the resolve timeout: still blocked proves the wait is on s.ctx,
		// not that bound.
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the resolver never returned after the boot's context was cancelled; a held hello would pin a goroutine and a connection forever")
	}
}

// flakyClaimStore fails its first read and answers every later read with its claim.
type flakyClaimStore struct {
	mu    sync.Mutex
	reads int
	claim supervise.Claim
}

func (s *flakyClaimStore) ClaimByBootTokenHash(context.Context, []byte) (supervise.Claim, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.reads == 1 {
		return supervise.Claim{}, false, errors.New("read claim: context deadline exceeded")
	}
	return s.claim, true, nil
}

// A store that fails to read a hello's claim says nothing about the boot token, so the hello is not
// refused as an unknown one: the daemon closes the connection unacked and logs the failed read,
// and the shim's redial, which follows any hello it gets no ack for, is accepted once the store
// answers. The listener and the resolver are the daemon's own; the two dials are the shim's.
func TestAHelloWhoseClaimReadFailsOnceIsAcceptedOnTheRedialWithNoRefusal(t *testing.T) {
	t.Parallel()
	const token = claim.Token("legion-test-legion-1-implementer")
	const bootToken = "the-pane-boot-token"
	sup := newSupervisor(context.Background(), nil, "PROJECT", "PROJECT", "", quietLogger())
	sup.members.Store(token, &member{})
	close(sup.restored)
	store := &flakyClaimStore{claim: supervise.Claim{Token: token, Generation: 1}}

	logs := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	listener, err := stream.Listen(ctx, "unix://"+filepath.Join(shortTempDir(t), "worker-stream.sock"),
		sup.helloResolver(api.NewBootTokens(store), time.Second),
		stream.Options{RPCTimeout: time.Second, Log: slog.New(slog.NewTextHandler(logs, nil))})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	conn, err := net.Dial("unix", strings.TrimPrefix(listener.Addr(), "unix://"))
	if err != nil {
		t.Fatalf("dial the worker stream: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	first := &shim{t: t, conn: conn, lines: bufio.NewReader(conn), writer: shimwire.NewWriter(conn)}
	first.send(shimwire.Hello2{BootToken: bootToken})
	first.closed()

	dialShim(t, listener.Addr(), bootToken)
	select {
	case event := <-listener.Events():
		if event != (stream.Hello{Claim: token, Generation: 1}) {
			t.Fatalf("the listener reported %#v, want the redial's hello", event)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the redial's hello never reached the listener's events")
	}

	logged := logs.String()
	if strings.Contains(logged, "rejected hello") {
		t.Fatalf("a hello the store could not resolve was refused:\n%s", logged)
	}
	if n := strings.Count(logged, "worker-stream: could not resolve a hello's boot token"); n != 1 ||
		!strings.Contains(logged, "read claim: context deadline exceeded") {
		t.Fatalf("the listener logged the failed read %d times, want once with the store's error:\n%s", n, logged)
	}
}

// relaunchingStore is a supervise.Store/api.BootTokenStore fake whose current row remembers only
// its latest PutClaim, exactly as a real claim row does: ClaimByBootTokenHash finds the hash of
// whichever generation was written last, never an earlier one.
type relaunchingStore struct {
	mu          sync.Mutex
	currentHash []byte
	current     supervise.Claim
	// Holds holds each session name for the first claim that records it, as the store's
	// claim_sessions table does (supervise.Store.HoldSessions).
	supervisetest.Holds
}

func (s *relaunchingStore) ClaimByBootTokenHash(_ context.Context, hash []byte) (supervise.Claim, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if bytes.Equal(hash, s.currentHash) {
		return s.current, true, nil
	}
	return supervise.Claim{}, false, nil
}

func (s *relaunchingStore) PutClaim(_ context.Context, c supervise.Claim) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	held := s.current.PodReplacement
	c.PodReplacement = supervise.PodReplacementHold{}
	if held.Matches(c.Locator) {
		c.PodReplacement = held
	}
	s.currentHash = c.BootTokenHash
	s.current = c
	return nil
}

func (s *relaunchingStore) ReleaseHolds(ctx context.Context, c supervise.Claim, holds []supervise.Hold) ([]supervise.Hold, error) {
	return s.Holds.ReleaseWith(ctx, s.PutClaim, c, holds)
}

func (s *relaunchingStore) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	return c, s.PutClaim(ctx, c)
}

func (s *relaunchingStore) CheckLaunch(context.Context, supervise.Claim) error { return nil }

func (s *relaunchingStore) HoldPodReplacement(_ context.Context, token claim.Token, round string, opened time.Time, hold supervise.PodReplacementHold) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := &s.current
	if c.Token != token || !hold.Matches(c.Locator) ||
		(!opened.IsZero() && (c.UpdateRound != round || c.UpdateOpenedAt == nil || !c.UpdateOpenedAt.Equal(opened))) ||
		(c.PodReplacement != (supervise.PodReplacementHold{}) && c.PodReplacement != hold) {
		return false, nil
	}
	c.PodReplacement = hold
	return true, nil
}

func (s *relaunchingStore) ReleasePodReplacement(_ context.Context, token claim.Token, hold supervise.PodReplacementHold) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := &s.current; c.Token == token && c.PodReplacement == hold && hold.Matches(c.Locator) {
		c.PodReplacement = supervise.PodReplacementHold{}
	}
	return nil
}

func (s *relaunchingStore) PutDelivery(context.Context, claim.Token, supervise.Delivery) error {
	return nil
}

func (s *relaunchingStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, _ supervise.Delivery) error {
	return s.PutClaim(ctx, c)
}

func (s *relaunchingStore) RetireDelivery(ctx context.Context, c supervise.Claim, _ string) error {
	return s.PutClaim(ctx, c)
}

// MarkDeliveryRan marks nothing: this fake keeps no delivery.
func (s *relaunchingStore) MarkDeliveryRan(context.Context, claim.Token, string) error { return nil }

// PutClaimStep records the step columns on the current row, as the store's own narrow write
// does; this fake's tests read none of them.
func (s *relaunchingStore) PutClaimStep(_ context.Context, token claim.Token, step supervise.StepRecord) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current.Token != token {
		return false, nil
	}
	s.current.Step = step
	return true, nil
}

// ReadClaim is the current row, as the store's own read answers it; this fake keeps no delivery.
func (s *relaunchingStore) ReadClaim(_ context.Context, token claim.Token) (supervise.Claim, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current.Token != token {
		return supervise.Claim{}, false, nil
	}
	return s.current, true, nil
}

// A claim stored mid-launch across a restart (generation 1, no locator) is written at generation 2
// while a shim's hello for generation 1's own token is already held in helloResolver, resolved once
// before the hold started. Judging that hold by the first resolve alone would accept the old
// generation after its claim has already moved on, taking the stream slot the real generation-2
// shim's own hello then finds "already bound to a live stream". The fix resolves the token again
// once restoration ends and judges generation 1's hello by that second resolve. This process
// writes generation 1's claim before generation 2's however the claim reaches the restart:
// supervisor.restore rewrites one stored launching, or queued after a release, to
// StateLaunchUncertain, and one already stored StateLaunchUncertain is written by its release
// (supervise's ReleaseUncertainLaunch), before the launch writes generation 2. Every write goes
// through the Recording-wrapped store, which records generation 1's hash in this process's own
// BootTokens though it never minted it, so the second resolve comes back Stale, refused as "stale
// worker generation", and generation 2's own, freshly minted hello is accepted.
func TestHelloResolverResolvesAgainAfterRestorationSoARelaunchDuringTheHoldIsNotMissed(t *testing.T) {
	t.Parallel()
	type result struct {
		stale bool
		known bool
		err   error
	}
	rewrite := func(ctx context.Context, recording supervise.Store, c supervise.Claim) error {
		c.State = supervise.StateLaunchUncertain
		return recording.PutClaim(ctx, c)
	}
	release := func(ctx context.Context, recording supervise.Store, c supervise.Claim) error {
		c.State = supervise.StateQueued
		return recording.PutClaim(ctx, c)
	}

	for _, tc := range []struct {
		name   string
		seeded supervise.ClaimState
		// first is this process's first write of generation 1's claim, through the Recording store,
		// before generation 2's.
		first func(ctx context.Context, recording supervise.Store, c supervise.Claim) error
	}{
		{name: "generation 1 stored launching: restore's rewrite records it", seeded: supervise.StateLaunching, first: rewrite},
		{name: "generation 1 stored queued after a release: restore's rewrite records it", seeded: supervise.StateQueued, first: rewrite},
		{name: "generation 1 stored launch_uncertain: its release records it", seeded: supervise.StateLaunchUncertain, first: release},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &relaunchingStore{}
			tokens := api.NewBootTokens(store)
			recording := tokens.Recording(store)

			const boot1, boot2 = "generation-1-token", "generation-2-token"
			ctx := context.Background()
			// A previous daemon's own row: this process has done no write for it yet, so its
			// BootTokens has recorded nothing. Seeded through the bare store, bypassing Recording,
			// so the write below is the only one that can record the hash.
			generation1 := supervise.Claim{
				Token: claim.Token("a-claim"), Generation: 1, BootTokenHash: supervise.HashBootToken(boot1),
				State: tc.seeded,
			}
			if err := store.PutClaim(ctx, generation1); err != nil {
				t.Fatalf("write generation 1's claim: %v", err)
			}

			sup := newSupervisor(context.Background(), nil, "PROJECT", "PROJECT", "", quietLogger())
			sup.members.Store(claim.Token("a-claim"), &member{})
			const resolveTimeout = 20 * time.Millisecond
			resolve := sup.helloResolver(tokens, resolveTimeout)

			done := make(chan result, 1)
			go func() {
				_, _, stale, known, err := resolve(boot1)
				done <- result{stale, known, err}
			}()

			select {
			case <-done:
				t.Fatal("the resolver returned before restoration; generation 1's hello must be held")
			case <-time.After(10 * resolveTimeout):
			}

			// This process's first write of generation 1's claim runs through the Recording-wrapped
			// store with generation 1's hash unchanged; then the relaunch writes generation 2's own
			// fresh token, before the held hello is ever judged.
			if err := tc.first(ctx, recording, generation1); err != nil {
				t.Fatalf("write generation 1's claim: %v", err)
			}
			if err := recording.PutClaim(ctx, supervise.Claim{
				Token: claim.Token("a-claim"), Generation: 2, BootTokenHash: supervise.HashBootToken(boot2),
			}); err != nil {
				t.Fatalf("write generation 2's claim: %v", err)
			}
			close(sup.restored)

			select {
			case got := <-done:
				if got.err != nil || !got.known || !got.stale {
					t.Fatalf("resolve(%q) = known %t, stale %t, err %v; want known and stale, no error",
						boot1, got.known, got.stale, got.err)
				}
			case <-time.After(time.Second):
				t.Fatal("the resolver never returned after restoration closed")
			}

			// Generation 2's own, freshly minted hello is accepted once restoration has already
			// closed.
			launched, generation, stale, known, err := resolve(boot2)
			if err != nil || !known || stale || generation != 2 || launched != claim.Token("a-claim") {
				t.Fatalf("resolve(%q) = (%q, %d, stale=%t, known=%t, %v), want (a-claim, 2, false, true, nil)", boot2, launched, generation, stale, known, err)
			}
		})
	}
}

// paneUserHellos is a runtime whose agents run as a pane user, holding the hello of each claim in
// held (runtime.PaneUserHelloChecker); the rest of runtime.Runtime is a fake the resolver never
// calls.
type paneUserHellos struct {
	runtime.Runtime
	mu   sync.Mutex
	held map[claim.Token]bool
}

var _ runtime.PaneUserHelloChecker = (*paneUserHellos)(nil)

func (h *paneUserHellos) CheckPaneUserHello(token claim.Token) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held[token] {
		return fmt.Errorf("the claim %s runs no process this daemon has confirmed runs as the pane user", token)
	}
	return nil
}

// confirm lets token's hello through from now on.
func (h *paneUserHellos) confirm(token claim.Token) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.held, token)
}

// Under a pane user, the hello of a shim whose pane the runtime has not confirmed runs as that
// user — a pane an earlier daemon left, read to run as the daemon's own user and waiting for its
// replacement, or one a failed reconciliation never read — is answered with the runtime's reason,
// which the worker stream answers by closing the connection unacked, so the shim redials and no
// such agent is accepted once restoration releases the held hellos. The same token's hello is
// accepted once the runtime confirms the claim's process.
func TestHelloResolverHoldsAShimThePaneUserRuntimeHasNotConfirmed(t *testing.T) {
	t.Parallel()
	store := fixedClaimStore{found: true, claim: supervise.Claim{Token: claim.Token("a-claim"), Generation: 1}}
	sup := newSupervisor(context.Background(), nil, "PROJECT", "PROJECT", "", quietLogger())
	sup.members.Store(claim.Token("a-claim"), &member{})
	hellos := &paneUserHellos{Runtime: fake.NewRuntime(), held: map[claim.Token]bool{"a-claim": true}}
	sup.deps.Runtime = hellos
	close(sup.restored)
	resolve := sup.helloResolver(api.NewBootTokens(store), time.Second)

	if _, _, _, known, err := resolve("a-real-boot-token"); known || err == nil || !strings.Contains(err.Error(), "a-claim") {
		t.Fatalf("the hello of a claim whose pane the runtime has not confirmed = known %t, %v; want an error naming the claim, which the stream answers by closing the connection unacked", known, err)
	}
	hellos.confirm("a-claim")
	if launched, generation, _, known, err := resolve("a-real-boot-token"); err != nil || !known || launched != claim.Token("a-claim") || generation != 1 {
		t.Fatalf("the hello once the runtime confirmed the claim's process = (%q, %d, known=%t, %v), want (a-claim, 1, true, nil)", launched, generation, known, err)
	}
}

// A registration in flight when the daemon's stop cuts its launch short — the process the launch
// started registered while the launch still waited on the runtime — is refused, and the claim is
// stored as the launch left it: launching at that generation with no process, no session and no
// capability. The next boot's restore finds it an unfinished launch, puts it back to
// launch_uncertain and relaunches it once its orphan reconciliation has run. A registration recorded
// instead would store the claim registered with no process, which restore keeps as it is, arming
// a registration deadline that has no process to probe or retire.
func TestARegistrationInFlightWhenTheStopCutsItsLaunchShortIsRestoredAsAnUnfinishedLaunch(t *testing.T) {
	t.Parallel()
	project, _ := claim.ProjectToken("legion")
	token, _ := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	store := &outboxClaimStore{}
	newBoot := func(rt *fake.Runtime, launches *stallingRuntime) *supervisor {
		sup := newSupervisor(context.Background(), nil, "legion", "LEGION", t.TempDir(), quietLogger())
		sup.deps = supervise.Deps{
			Runtime: rt, Conns: fake.NewConns(), Store: store, Specs: outboxSpecs{}, Clock: stillClock{}, Log: quietLogger(),
			Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
			Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
			PluginContract: api.DaemonAPIVersion(),
			RefreshGate:    supervise.NewRefreshGate(0),
		}
		if launches != nil {
			sup.deps.Runtime = launches
		}
		t.Cleanup(sup.stop)
		return sup
	}
	launches := newStallingRuntime(t, fake.NewRuntime(), false)
	launches.stalling.Store(true)
	first := newBoot(nil, launches)
	queued := supervise.Claim{Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer, State: supervise.StateQueued}
	if _, err := first.restore(context.Background(), []supervise.Claim{queued}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	m, _ := first.Machine(token)
	stopping, stop := context.WithCancel(context.Background())
	launched := make(chan error, 1)
	go func() { launched <- m.Handle(stopping, supervise.RequestSpawn{Claim: token}) }()
	select {
	case <-launches.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the launch never reached the runtime")
	}
	registered := make(chan error, 1)
	go func() {
		registered <- m.Handle(context.Background(), supervise.RequestRegister{
			Claim: token, Generation: 1, Session: "ses_late", SessionFile: "/sessions/late.jsonl",
			CapabilityHash: []byte("late"), PluginContract: api.DaemonAPIVersion(),
		})
	}()
	stop()
	if err := <-launched; !errors.Is(err, context.Canceled) {
		t.Fatalf("the cut-short launch returned %v, want its context's cancellation", err)
	}
	var refused *supervise.RefusedError
	if err := <-registered; !errors.As(err, &refused) {
		t.Fatalf("the registration in flight = %v, want it refused", err)
	}

	store.mu.Lock()
	stored := store.claims[token]
	store.mu.Unlock()
	if stored.State != supervise.StateLaunching || stored.Generation != 1 || stored.Locator != nil || stored.SessionFile != "" || len(stored.CapabilityHash) != 0 {
		t.Fatalf("the store holds %s at generation %d with locator %+v, session file %q and capability %x; want launching at 1 with no process, session or capability",
			stored.State, stored.Generation, stored.Locator, stored.SessionFile, stored.CapabilityHash)
	}

	next := newBoot(fake.NewRuntime(), nil)
	unfinished, err := next.restore(context.Background(), []supervise.Claim{stored})
	if err != nil {
		t.Fatalf("the next boot's restore: %v", err)
	}
	if len(unfinished) != 1 || unfinished[0] != token {
		t.Fatalf("the next boot's unfinished launches = %v, want %s", unfinished, token)
	}
	if restored, _ := next.Machine(token); restored.Claim().State != supervise.StateLaunchUncertain || restored.Claim().Locator != nil {
		t.Fatalf("the next boot restored %+v, want launch_uncertain with no process", restored.Claim())
	}
}

// A claim a daemon stored live past launching with no process recorded — registered, say, by a
// daemon whose fence let a registration through at a launch that recorded none — is an unfinished
// launch too: no process is known for it, so nothing could probe, retire or relaunch it. The boot's
// restore puts it back to launch_uncertain, in the store and in the claims the boot's later passes
// read, logs it with the state it was stored in, and the boot relaunches its session once its
// orphan reconciliation has run.
func TestALiveClaimStoredWithNoProcessIsRestoredAsAnUnfinishedLaunchAndRelaunched(t *testing.T) {
	t.Parallel()
	project, _ := claim.ProjectToken("legion")
	token, _ := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	for _, state := range []supervise.ClaimState{supervise.StateShimConnected, supervise.StateRegistered, supervise.StateReady,
		supervise.StateWorking, supervise.StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			store := &outboxClaimStore{}
			logs := &syncBuffer{}
			enroller := &recordingEnroller{}
			sup := newSupervisor(context.Background(), nil, "legion", "LEGION", t.TempDir(), slog.New(slog.NewTextHandler(logs, nil)))
			rt := fake.NewRuntime()
			sup.deps = supervise.Deps{
				Runtime: rt, Conns: fake.NewConns(), Store: store, Specs: outboxSpecs{}, Clock: stillClock{}, Log: quietLogger(),
				Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
				Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
				PluginContract: api.DaemonAPIVersion(),
				Secrets:        enroller,
				RefreshGate:    supervise.NewRefreshGate(0),
			}
			t.Cleanup(sup.stop)
			enrollment := supervise.Enrollment{ID: "enr-" + string(state), Incarnation: "pod-" + string(state)}
			stored := supervise.Claim{Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer,
				Generation: 1, State: state, Session: "ses_impl", SessionFile: "/sessions/impl.jsonl", PluginContract: api.DaemonAPIVersion(),
				CapabilityHash: []byte("known-registration-secret"), Enrollment: &enrollment}
			claims := []supervise.Claim{stored}

			unfinished, err := sup.restore(context.Background(), claims)
			if err != nil {
				t.Fatalf("restore: %v", err)
			}

			if len(unfinished) != 1 || unfinished[0] != token {
				t.Fatalf("the unfinished launches = %v, want %s", unfinished, token)
			}
			m, _ := sup.Machine(token)
			if c := m.Claim(); c.State != supervise.StateLaunchUncertain || c.Locator != nil || len(c.CapabilityHash) != 0 || c.Enrollment != nil {
				t.Fatalf("restored %+v, want launch_uncertain with no process, capability or enrollment", c)
			}
			store.mu.Lock()
			written := store.claims[token]
			store.mu.Unlock()
			if written.State != supervise.StateLaunchUncertain || len(written.CapabilityHash) != 0 || written.Enrollment != nil {
				t.Fatalf("the store holds %+v, want launch_uncertain with no capability or enrollment", written)
			}
			if claims[0].State != supervise.StateLaunchUncertain || len(claims[0].CapabilityHash) != 0 || claims[0].Enrollment != nil {
				t.Fatalf("the boot's claims hold %+v, want launch_uncertain with no capability or enrollment for its later passes", claims[0])
			}

			testwait.Eventually(t, "the stale enrollment to be revoked", func() bool {
				return slices.Equal(enroller.revocations(), []string{enrollment.ID})
			})
			if got := logs.String(); !strings.Contains(got, "restoring a launch the previous daemon did not finish as launch_uncertain") ||
				!strings.Contains(got, "stored="+string(state)) {
				t.Errorf("logged %q, want the repair named with the state it was stored in", got)
			}

			s := &supervision{log: quietLogger(), supervisor: sup, refreshGate: supervise.NewRefreshGate(0)}
			if refused := s.launchUnfinished(context.Background(), waitingLaunches(unfinished)); len(refused) != 0 {
				t.Fatalf("the relaunch refused %v", refused)
			}

			resumes := rt.CallsOf("Resume")
			if len(resumes) != 1 || resumes[0].Spec.Generation != 2 || resumes[0].Spec.ResumeSessionFile != "/sessions/impl.jsonl" {
				t.Fatalf("resumes = %+v, want the same session relaunched once at generation 2", resumes)
			}
			if c := m.Claim(); c.State != supervise.StateLaunching || c.Locator == nil || c.Generation != 2 {
				t.Fatalf("after the relaunch the claim is %s at generation %d with locator %+v, want launching at 2 with a process", c.State, c.Generation, c.Locator)
			}
		})
	}
}

// recordingEnroller makes restore prove that it revokes an enrollment belonging to a process it
// can no longer record before it makes that claim launch_uncertain.
type recordingEnroller struct {
	mu      sync.Mutex
	revoked []string
}

func (*recordingEnroller) Enroll(context.Context, supervise.PodEnrollment) (string, error) {
	return "", errors.New("unexpected enrollment")
}

func (e *recordingEnroller) Revoke(_ context.Context, enrollment string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.revoked = append(e.revoked, enrollment)
	return nil
}

func (*recordingEnroller) Carried(context.Context, []string) ([]supervise.CarriedEnrollment, error) {
	return nil, errors.New("unexpected carry question")
}

func (e *recordingEnroller) revocations() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.revoked)
}

// issueRig is a supervisor holding the claims of one issue, with the daemon's own answer to which
// of them is in a turn (claimInTurn) and its one adoption at a time per issue (takeAdoption,
// releaseAdoption) wired in, and an App identity per role: what a phase task's adoption of the
// working copy those roles share needs.
type issueRig struct {
	t       *testing.T
	ctx     context.Context
	sup     *supervisor
	rt      *fake.Runtime
	conns   *fake.Conns
	project string
}

func newIssueRig(t *testing.T) *issueRig {
	t.Helper()
	project, err := claim.ProjectToken("legion")
	if err != nil {
		t.Fatalf("the project token: %v", err)
	}
	ctx := context.Background()
	rt, conns := fake.NewRuntime(), fake.NewConns()
	sup := newSupervisor(ctx, nil, "legion", "LEGION", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: conns, Store: &outboxClaimStore{}, Specs: outboxSpecs{}, Clock: stillClock{}, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		Identity: func(_ context.Context, role claim.Role, _ string) (runtime.GitIdentity, error) {
			return runtime.GitIdentity{Name: "legion-" + string(role) + "[bot]", Email: string(role) + "@example.invalid"}, nil
		},
		IssueInTurn: sup.claimInTurn, TakeAdoption: sup.takeAdoption, ReleaseAdoption: sup.releaseAdoption,
		AdoptionCopyKnown: sup.wakeIssue,
	}
	t.Cleanup(sup.stop)
	return &issueRig{t: t, ctx: ctx, sup: sup, rt: rt, conns: conns, project: project}
}

// ready creates role's claim on the rig's one issue, puts conn in the directory for it, and walks
// it to ready, which is where a task is sent from.
func (r *issueRig) ready(role claim.Role, conn runtime.Conn) (claim.Token, *supervise.Machine) {
	r.t.Helper()
	return r.readyOn("LEGION-209", role, conn)
}

// readyOn is ready for a claim of issue, under the same tree: a second issue's claims share the
// rig's supervisor with the first's.
func (r *issueRig) readyOn(issue string, role claim.Role, conn runtime.Conn) (claim.Token, *supervise.Machine) {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatalf("the token of %s: %v", role, err)
	}
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: token, Project: r.project, Tree: "LEGION-208",
		Issue: issue, Role: role, State: supervise.StateQueued}, "")
	if err != nil {
		r.t.Fatalf("create %s: %v", token, err)
	}
	r.conns.Register(token, conn)
	if err := machine.Handle(r.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		r.t.Fatalf("spawn %s: %v", token, err)
	}
	r.sayReady(token, machine)
	return token, machine
}

// adoptions is how many working copies the runtime has been asked to adopt so far.
func (r *issueRig) adoptions() int { return len(r.rt.CallsOf("AdoptWorkingCopy")) }

// drain waits until token's machine m has handled every event posted to its inbox so far
// (handled), and every send that handling started (Machine.Wait).
func (r *issueRig) drain(token claim.Token, m *supervise.Machine) {
	r.t.Helper()
	r.handled(token)
	m.Wait()
}

// handled waits until token's machine has handled every event posted to its inbox so far
// (supervisor.drained), and not for a send in flight, which a gated prompt can hold.
func (r *issueRig) handled(token claim.Token) {
	r.t.Helper()
	done := make(chan struct{})
	r.sup.drained(token, done)
	testwait.Receive(r.t, "the machine of "+string(token)+" to handle what was posted to it", done)
}

// leaseHolds is whether v's lease holds the working copy whose branch is branch, or may where its
// agent's placement is unknown (supervise.ClaimView.HeldIn).
func leaseHolds(v supervise.ClaimView, branch string) bool {
	return v.HeldIn(branch) != supervise.NotInCopy
}

func TestARetiredClaimKeepsItsCopyLeaseUntilTheProbeReleasesIt(t *testing.T) {
	t.Parallel()
	r := newIssueRig(t)
	clock := &heldClock{}
	r.sup.deps.Clock = clock
	const issue = "LEGION-209"
	token := mustClaimToken(t, issue, claim.RoleImplementer)
	owner, unpin, _, err := r.sup.Create(r.ctx, supervise.Claim{Token: token, Project: r.project,
		Tree: "LEGION-208", Issue: issue, Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer unpin()
	r.conns.Register(token, fake.NewConn())
	if err := owner.Handle(r.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(token, owner)
	if err := owner.Handle(r.ctx, supervise.RequestDeliver{Claim: token, ID: "outbox:1", Task: "build",
		Phase: phase.Implementing, Generation: 1}); err != nil {
		t.Fatal(err)
	}
	owner.Wait()
	c := owner.Claim()
	if !leaseHolds(owner.View(), claim.IssueBranch(issue)) || c.Pending == nil || c.Pending.DeliveredAt.IsZero() {
		t.Fatal("control: the worker did not acknowledge the leased task")
	}
	r.rt.FailReleaseOf(token, errors.New("release did not reach the runtime"))
	if err := owner.Handle(r.ctx, supervise.RequestExit{Claim: token, Session: c.Session, Generation: c.Generation, Reason: "done"}); err != nil {
		t.Fatal(err)
	}
	owner.Wait()
	unpin()
	held, found := r.sup.supervisedMachine(token)
	if !found || held != owner || owner.View().State != supervise.StateRetired {
		t.Fatal("the retired claim was evicted before the runtime confirmed its leased process had stopped")
	}

	conn := fake.NewConn()
	tester, testing := r.ready(claim.RoleTester, conn)
	if err := testing.Handle(r.ctx, supervise.RequestDeliver{Claim: tester, ID: "outbox:2", Task: "test",
		Phase: phase.Testing, Generation: 1}); err != nil {
		t.Fatal(err)
	}
	testing.Wait()
	if len(conn.Prompts()) != 0 {
		t.Fatal("the tester was prompted while the retired claim held the copy")
	}
	r.rt.ScriptProbeOf(token, fake.ProbeResult{Kind: runtime.Gone})
	if fired := clock.fireKind(supervise.TimerLeaseProbe); fired != 1 {
		t.Fatalf("control: fired %d lease probes, want 1", fired)
	}
	testwait.Eventually(t, "the retired claim to be evicted and the waiting tester to receive its prompt", func() bool {
		_, found := r.sup.supervisedMachine(token)
		return !found && len(conn.Prompts()) == 1
	})
	row, found, err := r.sup.deps.Store.ReadClaim(r.ctx, token)
	if err != nil || !found || row.CopyLease.Held() {
		t.Fatalf("retired claim after eviction: found=%t lease=%+v error=%v; want the lease durably cleared", found, row.CopyLease, err)
	}
}

func TestALeaseReleaseWakesTheIssueAfterTheRetiredMemberWasEvicted(t *testing.T) {
	t.Parallel()
	r := newIssueRig(t)
	const issue = "LEGION-209"
	owner := mustClaimToken(t, issue, claim.RoleImplementer)
	deps := r.sup.machineDeps(issue)
	var wait atomic.Bool
	wait.Store(true)
	r.sup.deps.WaitHolds = func(context.Context, supervise.Claim, supervise.Delivery) (bool, error) {
		return wait.Load(), nil
	}
	conn := fake.NewConn()
	token, machine := r.ready(claim.RoleTester, conn)
	if err := machine.Handle(r.ctx, supervise.RequestDeliver{Claim: token, ID: "outbox:1", Task: "test",
		Phase: phase.Testing, Generation: 1}); err != nil {
		t.Fatal(err)
	}
	machine.Wait()
	if _, found := r.sup.supervisedMember(owner); found || len(conn.Prompts()) != 0 || machine.Claim().Pending == nil {
		t.Fatal("control: want the releasing member absent and the tester's task waiting")
	}
	wait.Store(false)
	deps.HoldReleased(owner)
	r.drain(token, machine)
	if n := len(conn.Prompts()); n != 1 {
		t.Fatalf("a lease release whose member is absent sent %d prompts to the waiting sibling, want 1", n)
	}
}

// gatedPrompt holds every prompt at the door until the test lets it through, so a test can ask
// what the issue's other claims read while a send is in flight and no turn has started.
type gatedPrompt struct {
	*fake.Conn
	entered chan string
	release chan struct{}
}

func newGatedPrompt() *gatedPrompt {
	return &gatedPrompt{Conn: fake.NewConn(), entered: make(chan string, 4), release: make(chan struct{})}
}

func (g *gatedPrompt) Prompt(ctx context.Context, deliveryID, message string) (string, error) {
	g.entered <- deliveryID
	select {
	case <-g.release:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	return g.Conn.Prompt(ctx, deliveryID, message)
}

// The daemon answers supervise's Deps.IssueInTurn from the claims its machines
// publish (claimInTurn), and the tester's task waits while the implementer is in a turn. The end
// of that turn is posted to the issue's other claims once the implementer's own machine has
// recorded it (wakeIssue), and the waiting task is adopted and sent then.
func TestAPhaseTaskWaitsForTheTurnOfAnotherClaimOfItsIssue(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	implementer, writing := rig.ready(claim.RoleImplementer, fake.NewConn())
	testerConn := fake.NewConn()
	tester, waiting := rig.ready(claim.RoleTester, testerConn)

	// The implementer is in the turn of its own phase task, as it is while it writes the work it
	// has just reported complete.
	for _, ev := range []supervise.Event{
		supervise.RequestDeliver{Claim: implementer, Task: "implement the plan", ID: "outbox:1", Phase: phase.Implementing, Generation: 1},
		supervise.StreamTurnStart{Claim: implementer},
	} {
		if err := writing.Handle(rig.ctx, ev); err != nil {
			t.Fatalf("handle %T for the implementer: %v", ev, err)
		}
	}
	// Its own task's send runs on a goroutine of its own, so the adoption it makes is counted
	// only once that send is over.
	writing.Wait()
	adoptions := rig.adoptions()

	if err := waiting.Handle(rig.ctx, supervise.RequestDeliver{Claim: tester, Task: "test the branch", ID: "outbox:2",
		Phase: phase.Testing, Generation: 1}); err != nil {
		t.Fatalf("deliver the tester's task: %v", err)
	}
	waiting.Wait()

	if prompts := testerConn.Prompts(); len(prompts) != 0 {
		t.Fatalf("the tester was prompted %+v while the implementer's turn was open; want its task held", prompts)
	}
	if got := rig.adoptions(); got != adoptions {
		t.Fatalf("adoptions = %d while the implementer's turn was open, want the %d made before it", got, adoptions)
	}

	// The turn ends through the inbox, as the worker stream's event reaches a machine, so the wake
	// the pump posts to the issue's other claims is the one under test.
	rig.sup.post(implementer, supervise.StreamTurnEnd{Claim: implementer})

	testwait.Eventually(t, "the tester's task to be sent once the implementer's turn ended", func() bool {
		return len(testerConn.Prompts()) == 1
	})
	sent := testerConn.Prompts()[0]
	if sent.Message != "test the branch" {
		t.Fatalf("the tester was sent %+v, want its own task", sent)
	}
	made := rig.rt.CallsOf("AdoptWorkingCopy")
	if len(made) != adoptions+1 || made[adoptions].Identity.Name != "legion-tester[bot]" {
		t.Fatalf("adoptions = %+v, want one more, for the tester's App", made)
	}
}

// While a turn starts before the prompt answer, the daemon does not yet know which copy the
// agent works in. The answer narrows the hold to the copy named by the phase task. The other
// copy can be adopted without waiting for that turn to end; the same copy still cannot.
func TestAPhaseTaskInAnotherCopyGoesWhenTheTurnCopyBecomesKnown(t *testing.T) {
	t.Parallel()
	const writingCopy = "legion/LEGION-209.b"
	for _, tc := range []struct {
		name, branch string
		wantPrompts  int
	}{
		{name: "different copy", branch: "legion/LEGION-209.c", wantPrompts: 1},
		{name: "same copy", branch: writingCopy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIssueRig(t)
			gated := newGatedPrompt()
			implementer, writing := rig.ready(claim.RoleImplementer, gated)
			testerConn := fake.NewConn()
			tester, waiting := rig.ready(claim.RoleTester, testerConn)

			if err := writing.Handle(rig.ctx, supervise.RequestDeliver{Claim: implementer, Task: "work task b", ID: "outbox:1",
				Phase: phase.Implementing, Generation: 1, Branch: writingCopy}); err != nil {
				t.Fatal(err)
			}
			delivery := testwait.Receive(t, "task b's send to reach its prompt", gated.entered)
			if err := writing.Handle(rig.ctx, supervise.StreamTurnStart{Claim: implementer, DeliveryID: delivery}); err != nil {
				t.Fatal(err)
			}
			if view := writing.View(); view.State != supervise.StateWorking || !view.SendInFlight || view.AgentCopy != "" {
				t.Fatalf("task b before the answer: state %s, sending %t, copy %q; want working, sending, unknown copy",
					view.State, view.SendInFlight, view.AgentCopy)
			}
			if err := waiting.Handle(rig.ctx, supervise.RequestDeliver{Claim: tester, Task: "test the branch", ID: "outbox:2",
				Phase: phase.Testing, Generation: 1, Branch: tc.branch}); err != nil {
				t.Fatal(err)
			}
			waiting.Wait()
			if got := len(testerConn.Prompts()); got != 0 || rig.adoptions() != 1 {
				t.Fatalf("before task b's answer, got %d tester prompts and %d adoptions; want 0 and 1", got, rig.adoptions())
			}

			close(gated.release)
			writing.Wait()
			if view := writing.View(); view.State != supervise.StateWorking || view.SendInFlight || view.AgentCopy != writingCopy {
				t.Fatalf("task b after the answer: state %s, sending %t, copy %q; want working in %q with no send in flight",
					view.State, view.SendInFlight, view.AgentCopy, writingCopy)
			}
			decided := make(chan struct{})
			rig.sup.drained(tester, decided)
			testwait.Receive(t, "the tester to handle any wake from task b's answer", decided)
			waiting.Wait()
			if got := len(testerConn.Prompts()); got != tc.wantPrompts || rig.adoptions() != 1+tc.wantPrompts {
				t.Fatalf("after task b's answer and before its turn ends, got %d tester prompts and %d adoptions; want %d and %d",
					got, rig.adoptions(), tc.wantPrompts, 1+tc.wantPrompts)
			}
		})
	}
}

// A claim whose prompt is in flight counts as being in a turn for the same working copy: its
// adoption of the shared workspace has already run, and the turn that prompt asks for has not
// started only because the agent has not answered yet. Counting StateWorking alone read such a
// claim as idle for the whole length of its send — an adoption and a prompt round trip — so two
// phase tasks to two roles of one issue could each read the other as idle and adopt the working
// copy they share at the same time (dispatch://INFRA-314). The held task goes at the end of the
// turn that send started, as it does for a turn already running.
func TestAPhaseTaskWaitsForASendInFlightOnAnotherClaimOfItsIssue(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	gated := newGatedPrompt()
	implementer, writing := rig.ready(claim.RoleImplementer, gated)
	testerConn := fake.NewConn()
	tester, waiting := rig.ready(claim.RoleTester, testerConn)

	if err := writing.Handle(rig.ctx, supervise.RequestDeliver{Claim: implementer, Task: "implement the plan", ID: "outbox:1",
		Phase: phase.Implementing, Generation: 1}); err != nil {
		t.Fatalf("deliver the implementer's task: %v", err)
	}
	testwait.Receive(t, "the implementer's send to reach its prompt", gated.entered)
	adoptions := rig.adoptions()
	if view := writing.View(); view.State != supervise.StateReady || !leaseHolds(view, "legion/LEGION-209") {
		t.Fatalf("the implementer is %s and its lease holds its task's copy = %v, want it ready with its send's lease on that copy",
			view.State, leaseHolds(view, "legion/LEGION-209"))
	}

	if err := waiting.Handle(rig.ctx, supervise.RequestDeliver{Claim: tester, Task: "test the branch", ID: "outbox:2",
		Phase: phase.Testing, Generation: 1}); err != nil {
		t.Fatalf("deliver the tester's task: %v", err)
	}
	waiting.Wait()

	if prompts := testerConn.Prompts(); len(prompts) != 0 {
		t.Fatalf("the tester was prompted %+v while the implementer's send was in flight; want its task held", prompts)
	}
	if got := rig.adoptions(); got != adoptions {
		t.Fatalf("adoptions = %d while the implementer's send was in flight, want the %d made before it", got, adoptions)
	}

	// The implementer's agent takes the prompt and the turn it asked for starts: the tester's task
	// is still held, now by the turn itself.
	close(gated.release)
	writing.Wait()
	if err := writing.Handle(rig.ctx, supervise.StreamTurnStart{Claim: implementer}); err != nil {
		t.Fatalf("the implementer's turn start: %v", err)
	}
	if prompts := testerConn.Prompts(); len(prompts) != 0 {
		t.Fatalf("the tester was prompted %+v while the implementer's turn was open; want its task still held", prompts)
	}

	rig.sup.post(implementer, supervise.StreamTurnEnd{Claim: implementer})

	testwait.Eventually(t, "the tester's task to be sent once the implementer's turn ended", func() bool {
		return len(testerConn.Prompts()) == 1
	})
	if sent := testerConn.Prompts()[0]; sent.Message != "test the branch" {
		t.Fatalf("the tester was sent %+v, want its own task", sent)
	}
	made := rig.rt.CallsOf("AdoptWorkingCopy")
	if len(made) != adoptions+1 || made[adoptions].Identity.Name != "legion-tester[bot]" {
		t.Fatalf("adoptions = %+v, want one more, for the tester's App", made)
	}
}

// The tasks of a plan of several each work a working copy of their own and run at one time, so the
// daemon's answer to which claim of an issue holds a copy (claimInTurn) names only a claim whose
// lease covers the working copy a phase task adopts (supervise.ClaimView.HeldIn). The tester's
// task of task b adopts task b's copy and goes while the implementer works task a in the issue's own
// copy, in a turn or with that task's prompt on its way.
func TestAPhaseTaskOfAnotherTasksWorkingCopyGoesWhileItsIssueWorks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		branch  string
		sending bool
	}{
		{name: "task b's copy, beside task a's turn", branch: "legion/LEGION-209.b"},
		{name: "task b's copy, beside task a's send", branch: "legion/LEGION-209.b", sending: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIssueRig(t)
			gated := newGatedPrompt()
			implementer, writing := rig.ready(claim.RoleImplementer, gated)
			testerConn := fake.NewConn()
			tester, waiting := rig.ready(claim.RoleTester, testerConn)

			if err := writing.Handle(rig.ctx, supervise.RequestDeliver{Claim: implementer, Task: "implement task a", ID: "outbox:1",
				Phase: phase.Implementing, Generation: 1}); err != nil {
				t.Fatalf("deliver the implementer's task: %v", err)
			}
			testwait.Receive(t, "the implementer's send to reach its prompt", gated.entered)
			startTurn := func() {
				t.Helper()
				close(gated.release)
				writing.Wait()
				if err := writing.Handle(rig.ctx, supervise.StreamTurnStart{Claim: implementer}); err != nil {
					t.Fatalf("the implementer's turn start: %v", err)
				}
			}
			if !tc.sending {
				startTurn()
			}
			adoptions := rig.adoptions()

			if err := waiting.Handle(rig.ctx, supervise.RequestDeliver{Claim: tester, Task: "test the task", ID: "outbox:2",
				Phase: phase.Testing, Generation: 1, Branch: tc.branch}); err != nil {
				t.Fatalf("deliver the tester's task: %v", err)
			}
			waiting.Wait()

			if prompts := testerConn.Prompts(); len(prompts) != 1 || prompts[0].Message != "test the task" {
				t.Fatalf("the tester was prompted %+v while task a worked another working copy, want its task", prompts)
			}
			made := rig.rt.CallsOf("AdoptWorkingCopy")
			if len(made) != adoptions+1 || made[adoptions].Branch != tc.branch || made[adoptions].Identity.Name != "legion-tester[bot]" {
				t.Fatalf("adoptions = %+v, want one more, of %s for the tester's App", made, tc.branch)
			}
			if tc.sending {
				startTurn()
			}
		})
	}
}

// Oh My Pi's agent_start can reach the daemon before the answer to the prompt that caused it
// (supervise's ackedInTurn). A turn that starts while a phase task's send is in flight holds every
// copy its agent may be in (supervise.CopyLease): the copy the send adopts and the agent's
// placement, here the issue's own copy, where the process this daemon launched started. A task of a
// copy the agent was never placed in, task b's, goes while that send is in flight. A held task of
// the turn's own copy waits for the turn's end. So does one held by a send that the agent
// acknowledges before its turn starts: the prompt the agent took keeps the claim's lease open until
// its turn has started and ended. The daemon walk this guards is the tasks rig's
// (TestThreeTasksOfOneRoleRunAtOneTime), whose panes begin each turn as its prompt arrives.
func TestASendInFlightHoldsOnlyTheCopiesItsAgentMayBeInThroughItsAcknowledgement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		branch    string
		turnFirst bool
		held      bool
	}{
		{name: "task b's copy, under a turn that began before its acknowledgement", branch: "legion/LEGION-209.b", turnFirst: true},
		{name: "the issue's own copy, under a turn that began before its acknowledgement", turnFirst: true, held: true},
		{name: "the issue's own copy, under a send acknowledged before its turn", held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIssueRig(t)
			gated := newGatedPrompt()
			implementer, writing := rig.ready(claim.RoleImplementer, gated)
			testerConn := fake.NewConn()
			tester, waiting := rig.ready(claim.RoleTester, testerConn)
			requireHeld := func(why string) {
				t.Helper()
				rig.drain(tester, waiting)
				if prompts := testerConn.Prompts(); len(prompts) != 0 {
					t.Fatalf("the tester was prompted %+v %s, want its task held", prompts, why)
				}
			}

			if err := writing.Handle(rig.ctx, supervise.RequestDeliver{Claim: implementer, Task: "implement task a", ID: "outbox:1",
				Phase: phase.Implementing, Generation: 1}); err != nil {
				t.Fatalf("deliver the implementer's task: %v", err)
			}
			testwait.Receive(t, "the implementer's send to reach its prompt", gated.entered)
			if tc.turnFirst {
				// The agent_start reaches the machine through its inbox, as the stream posts it,
				// while the send still waits for the prompt's answer.
				rig.sup.post(implementer, supervise.StreamTurnStart{Claim: implementer})
				rig.handled(implementer)
				if view := writing.View(); view.State != supervise.StateWorking || view.AgentCopy != "" {
					t.Fatalf("the implementer is %s in copy %q, want it working, its send still at its prompt, in no known copy",
						view.State, view.AgentCopy)
				}
			}
			adoptions := rig.adoptions()

			if err := waiting.Handle(rig.ctx, supervise.RequestDeliver{Claim: tester, Task: "test the task", ID: "outbox:2",
				Phase: phase.Testing, Generation: 1, Branch: tc.branch}); err != nil {
				t.Fatalf("deliver the tester's task: %v", err)
			}
			if !tc.held {
				rig.drain(tester, waiting)
				if prompts := testerConn.Prompts(); len(prompts) != 1 || prompts[0].Message != "test the task" {
					t.Fatalf("the tester was prompted %+v while task a's send was in flight, want its task of %s once: the implementer's agent was never placed there",
						prompts, tc.branch)
				}
				made := rig.rt.CallsOf("AdoptWorkingCopy")
				if len(made) != adoptions+1 || made[adoptions].Branch != tc.branch || made[adoptions].Identity.Name != "legion-tester[bot]" {
					t.Fatalf("adoptions = %+v, want one more, of %s for the tester's App", made, tc.branch)
				}
				close(gated.release)
				writing.Wait()
				return
			}
			requireHeld("while task a's send was in flight")
			if got := rig.adoptions(); got != adoptions {
				t.Fatalf("adoptions = %d while task a's send was in flight, want the %d made before", got, adoptions)
			}

			close(gated.release)
			writing.Wait()
			if view := writing.View(); view.AgentCopy != "legion/LEGION-209" {
				t.Fatalf("the implementer works in copy %q after its acknowledgement, want the issue's own copy", view.AgentCopy)
			}
			requireHeld("once task a's prompt was acknowledged")
			if !tc.turnFirst {
				rig.sup.post(implementer, supervise.StreamTurnStart{Claim: implementer})
				rig.drain(implementer, writing)
				requireHeld("while task a's turn was open")
			}
			rig.sup.post(implementer, supervise.StreamTurnEnd{Claim: implementer})
			testwait.Eventually(t, "the tester's task to be sent once task a's turn ended", func() bool {
				return len(testerConn.Prompts()) == 1
			})
		})
	}
}

// A prompt the agent has acknowledged and whose turn has not started still holds its task's working
// copy: the agent is about to start that turn there, and an adoption of the copy meanwhile can move
// its author or start a new change under the turn (supervise.CopyLease). No wake of the
// issue may let a third claim adopt it. Here the planner's prompt of task b's copy is acknowledged
// and its turn has not started, while the implementer's acknowledgement places a turn that began
// before it (supervise.Deps.HoldReleased) and that turn then ends (wakeIssue): two wakes, the
// second of which the daemon gives without this change too. The tester's task of task b's copy
// waits through both and through the planner's turn, and goes at that turn's end.
func TestAnAcknowledgedPromptHoldsItsCopyThroughAnotherClaimsWakeUntilItsTurn(t *testing.T) {
	t.Parallel()
	const taskB = "legion/LEGION-209.b"
	rig := newIssueRig(t)
	implementing := newGatedPrompt()
	implementer, writing := rig.ready(claim.RoleImplementer, implementing)
	planning := newGatedPrompt()
	planner, plans := rig.ready(claim.RolePlanner, planning)
	testerConn := fake.NewConn()
	tester, waiting := rig.ready(claim.RoleTester, testerConn)
	requireHeld := func(why string) {
		t.Helper()
		rig.drain(tester, waiting)
		if prompts := testerConn.Prompts(); len(prompts) != 0 {
			t.Fatalf("the tester was prompted %+v %s, want its task held", prompts, why)
		}
	}

	if err := writing.Handle(rig.ctx, supervise.RequestDeliver{Claim: implementer, Task: "implement task a", ID: "outbox:1",
		Phase: phase.Implementing, Generation: 1}); err != nil {
		t.Fatalf("deliver the implementer's task: %v", err)
	}
	testwait.Receive(t, "the implementer's send to reach its prompt", implementing.entered)
	if err := plans.Handle(rig.ctx, supervise.RequestDeliver{Claim: planner, Task: "plan task b", ID: "outbox:2",
		Phase: phase.Planning, Generation: 1, Branch: taskB}); err != nil {
		t.Fatalf("deliver the planner's task: %v", err)
	}
	testwait.Receive(t, "the planner's send to reach its prompt", planning.entered)
	adoptions := rig.adoptions()
	if err := waiting.Handle(rig.ctx, supervise.RequestDeliver{Claim: tester, Task: "test task b", ID: "outbox:3",
		Phase: phase.Testing, Generation: 1, Branch: taskB}); err != nil {
		t.Fatalf("deliver the tester's task: %v", err)
	}
	requireHeld("while the planner's send to task b's copy was in flight")

	rig.sup.post(implementer, supervise.StreamTurnStart{Claim: implementer})
	rig.handled(implementer)
	close(planning.release)
	plans.Wait()
	if view := plans.View(); view.State == supervise.StateWorking {
		t.Fatalf("the planner is %s after its acknowledgement, want its turn not started", view.State)
	}
	close(implementing.release)
	writing.Wait()
	rig.drain(planner, plans)
	requireHeld("once the implementer's acknowledgement woke the issue while the planner's acknowledged prompt had not started its turn")
	rig.sup.post(implementer, supervise.StreamTurnEnd{Claim: implementer})
	rig.drain(implementer, writing)
	requireHeld("once the implementer's turn ended while the planner's acknowledged prompt had not started its turn")

	rig.sup.post(planner, supervise.StreamTurnStart{Claim: planner})
	rig.drain(planner, plans)
	requireHeld("while the planner's turn was open")
	rig.sup.post(planner, supervise.StreamTurnEnd{Claim: planner})
	rig.drain(planner, plans)
	rig.drain(tester, waiting)
	if prompts := testerConn.Prompts(); len(prompts) != 1 || prompts[0].Message != "test task b" {
		t.Fatalf("the tester was prompted %+v once the planner's turn ended, want its task once", prompts)
	}
	made := rig.rt.CallsOf("AdoptWorkingCopy")
	if len(made) != adoptions+1 || made[adoptions].Branch != taskB || made[adoptions].Identity.Name != "legion-tester[bot]" {
		t.Fatalf("adoptions = %+v, want one more, of %s for the tester's App", made, taskB)
	}
}

// A prompt holds its task's working copy only while its process can still start that prompt's
// turn (supervise.CopyLease). Once the runtime reports the process gone, no turn of it
// can start, so the copy is free, also while the claim stays over its dead process because its
// relaunch is refused. Here the implementer's process dies between its prompt's acknowledgement
// and its turn's start: the tester's task of that copy is held before, and the decision that finds
// the process gone wakes it (supervise.Deps.HoldReleased), with no other event posted to it.
func TestAPromptWhoseProcessIsFoundGoneHoldsNoCopy(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	claims := &relaunchRefusingStore{outboxClaimStore: &outboxClaimStore{}}
	rig.sup.deps.Store = claims
	implementer, writing := rig.ready(claim.RoleImplementer, fake.NewConn())
	testerConn := fake.NewConn()
	tester, waiting := rig.ready(claim.RoleTester, testerConn)

	if err := writing.Handle(rig.ctx, supervise.RequestDeliver{Claim: implementer, Task: "implement task a", ID: "outbox:1",
		Phase: phase.Implementing, Generation: 1}); err != nil {
		t.Fatalf("deliver the implementer's task: %v", err)
	}
	writing.Wait()
	launch := writing.Claim().Generation
	if view := writing.View(); view.State == supervise.StateWorking {
		t.Fatalf("the implementer is %s, want its prompt taken and its turn not started", view.State)
	}
	adoptions := rig.adoptions()
	if err := waiting.Handle(rig.ctx, supervise.RequestDeliver{Claim: tester, Task: "test task a", ID: "outbox:2",
		Phase: phase.Testing, Generation: 1}); err != nil {
		t.Fatalf("deliver the tester's task: %v", err)
	}
	waiting.Wait()
	if prompts := testerConn.Prompts(); len(prompts) != 0 {
		t.Fatalf("the tester was prompted %+v while the implementer's taken prompt had not started its turn, want its task held", prompts)
	}

	claims.refuseRelaunches()
	loc := writing.Claim().Locator
	if loc == nil {
		t.Fatalf("%s records no process for the runtime to find gone", implementer)
	}
	err := writing.Handle(rig.ctx, supervise.RuntimeObservation{
		Observation: runtime.Observation{Locator: *loc, Kind: runtime.Gone, At: rig.sup.deps.Clock.Now()},
	})
	if err != nil && !errors.Is(err, errRelaunchRefused) {
		t.Fatalf("the runtime's report that %s's process is gone: %v", implementer, err)
	}
	writing.Wait()
	if view := writing.View(); !view.ProcessGone || view.Generation != launch {
		t.Fatalf("the implementer is at launch %d with its process gone = %v, want launch %d over its dead process", view.Generation, view.ProcessGone, launch)
	}

	rig.drain(tester, waiting)
	if prompts := testerConn.Prompts(); len(prompts) != 1 || prompts[0].Message != "test task a" {
		t.Fatalf("the tester was prompted %+v once the implementer's process was found gone, want its task once", prompts)
	}
	made := rig.rt.CallsOf("AdoptWorkingCopy")
	if len(made) != adoptions+1 || made[adoptions].Identity.Name != "legion-tester[bot]" {
		t.Fatalf("adoptions = %+v, want one more, for the tester's App", made)
	}
}

// A phase task's last check of the issue's holds and the publish of its send in flight are one step
// against every other claim of the issue: a reservation of the copy (supervisor.reserveCopy) stands
// from that last check until the send is published, or the task goes back to waiting. Without it,
// two claims of one issue that each check the other while neither has published its send both adopt
// the copy, two agents in it at once. Here the implementer's send passes its last check and then
// waits on a read before it starts (supervise.Deps.WaitHolds). The tester's task of the same copy
// is held while it waits. Where the implementer's send then goes, its prompt holds the copy until its
// turn ends; where its task waits instead, the reservation goes with a lease no publish showed, which
// wakes no claim (supervise.CopyLease), so the tester's task goes at its own next sweep.
func TestAPhaseTaskBetweenItsLastHoldCheckAndItsSendHoldsTheCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		holds bool
	}{
		{"the implementer's send goes", false},
		{"the implementer's task waits instead", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIssueRig(t)
			entered, answer := make(chan struct{}, 1), make(chan bool)
			var first sync.Once
			rig.sup.deps.WaitHolds = func(_ context.Context, c supervise.Claim, _ supervise.Delivery) (bool, error) {
				if c.Role != claim.RoleImplementer {
					return false, nil
				}
				waits := false
				first.Do(func() { waits = true })
				if !waits {
					return tc.holds, nil
				}
				entered <- struct{}{}
				return <-answer, nil
			}
			implementer, writing := rig.ready(claim.RoleImplementer, fake.NewConn())
			testerConn := fake.NewConn()
			tester, waiting := rig.ready(claim.RoleTester, testerConn)

			decided := make(chan error, 1)
			go func() {
				decided <- writing.Handle(rig.ctx, supervise.RequestDeliver{Claim: implementer, Task: "implement task a", ID: "outbox:1",
					Phase: phase.Implementing, Generation: 1})
			}()
			testwait.Receive(t, "the implementer's send to pass its last hold check", entered)
			adoptions := rig.adoptions()
			if err := waiting.Handle(rig.ctx, supervise.RequestDeliver{Claim: tester, Task: "test task a", ID: "outbox:2",
				Phase: phase.Testing, Generation: 1}); err != nil {
				t.Fatalf("deliver the tester's task: %v", err)
			}
			waiting.Wait()
			if prompts, adopted := testerConn.Prompts(), rig.adoptions()-adoptions; len(prompts) != 0 || adopted != 0 {
				t.Fatalf("the tester was prompted %+v and %d copies adopted while the implementer's send stood between its last hold check and its start, want its task held",
					prompts, adopted)
			}

			answer <- tc.holds
			if err := testwait.Receive(t, "the implementer's decision", decided); err != nil {
				t.Fatalf("deliver the implementer's task: %v", err)
			}
			writing.Wait()
			if tc.holds {
				rig.drain(tester, waiting)
				if prompts := testerConn.Prompts(); len(prompts) != 0 {
					t.Fatalf("the tester was prompted %+v at once when the implementer's task went back to waiting, want no wake from a lease no publish showed", prompts)
				}
				loc := waiting.Claim().Locator
				if loc == nil {
					t.Fatal("the tester records no process locator")
				}
				if err := waiting.Handle(rig.ctx, supervise.RuntimeObservation{
					Observation: runtime.Observation{Locator: *loc, Kind: runtime.Alive, At: stillClock{}.Now()},
				}); err != nil {
					t.Fatalf("sweep the tester: %v", err)
				}
				waiting.Wait()
				if prompts := testerConn.Prompts(); len(prompts) != 1 || prompts[0].Message != "test task a" {
					t.Fatalf("the tester was prompted %+v at its sweep once the implementer's task went back to waiting, want its task once", prompts)
				}
				return
			}
			rig.drain(tester, waiting)
			if prompts := testerConn.Prompts(); len(prompts) != 0 {
				t.Fatalf("the tester was prompted %+v while the implementer's taken prompt had not started its turn, want its task held", prompts)
			}
			rig.sup.post(implementer, supervise.StreamTurnStart{Claim: implementer})
			rig.drain(implementer, writing)
			rig.sup.post(implementer, supervise.StreamTurnEnd{Claim: implementer})
			rig.drain(implementer, writing)
			rig.drain(tester, waiting)
			if prompts := testerConn.Prompts(); len(prompts) != 1 || prompts[0].Message != "test task a" {
				t.Fatalf("the tester was prompted %+v once the implementer's turn ended, want its task once", prompts)
			}
		})
	}
}

func TestAPlannerPhaseTaskAdoptsWhileTheArchitectIsInATurn(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	architect, overseeing := rig.ready(claim.RoleArchitect, fake.NewConn())
	plannerConn := fake.NewConn()
	planner, planning := rig.ready(claim.RolePlanner, plannerConn)

	for _, ev := range []supervise.Event{
		supervise.RequestDeliver{Claim: architect, Task: "check on the issue", ID: "outbox:1"},
		supervise.StreamTurnStart{Claim: architect},
	} {
		if err := overseeing.Handle(rig.ctx, ev); err != nil {
			t.Fatalf("handle %T for the architect: %v", ev, err)
		}
	}
	overseeing.Wait()
	if view := overseeing.View(); view.State != supervise.StateWorking {
		t.Fatalf("the architect is %s, want it working", view.State)
	}
	adoptions := rig.adoptions()

	if err := planning.Handle(rig.ctx, supervise.RequestDeliver{Claim: planner, Task: "write the plan", ID: "outbox:2",
		Phase: phase.Planning, Generation: 1}); err != nil {
		t.Fatalf("deliver the planner's task: %v", err)
	}
	planning.Wait()

	if prompts := plannerConn.Prompts(); len(prompts) != 1 || prompts[0].Message != "write the plan" {
		t.Fatalf("the planner was prompted %+v while the architect's turn was open, want its task once", prompts)
	}
	made := rig.rt.CallsOf("AdoptWorkingCopy")
	if len(made) != adoptions+1 || made[adoptions].Identity.Name != "legion-planner[bot]" {
		t.Fatalf("adoptions = %+v, want one more, for the planner's App", made)
	}
	if view := overseeing.View(); view.State != supervise.StateWorking {
		t.Fatalf("the architect is %s after the planner adopted, want its turn still open", view.State)
	}
}

func TestAPlannerPhaseTaskWaitsForAnArchitectsSendInFlight(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	gated := newGatedPrompt()
	architect, overseeing := rig.ready(claim.RoleArchitect, gated)
	plannerConn := fake.NewConn()
	planner, planning := rig.ready(claim.RolePlanner, plannerConn)

	if err := overseeing.Handle(rig.ctx, supervise.RequestDeliver{Claim: architect, Task: "check on the issue", ID: "outbox:1"}); err != nil {
		t.Fatalf("deliver the architect's task: %v", err)
	}
	testwait.Receive(t, "the architect's send to reach its prompt", gated.entered)
	adoptions := rig.adoptions()
	if view := overseeing.View(); view.State != supervise.StateReady || !leaseHolds(view, "legion/LEGION-209") {
		t.Fatalf("the architect is %s and its lease holds the issue's copy = %v, want it ready with its send's lease on that copy",
			view.State, leaseHolds(view, "legion/LEGION-209"))
	}

	if err := planning.Handle(rig.ctx, supervise.RequestDeliver{Claim: planner, Task: "write the plan", ID: "outbox:2",
		Phase: phase.Planning, Generation: 1}); err != nil {
		t.Fatalf("deliver the planner's task: %v", err)
	}
	planning.Wait()

	if prompts := plannerConn.Prompts(); len(prompts) != 0 {
		t.Fatalf("the planner was prompted %+v while the architect's send was in flight; want its task held", prompts)
	}
	if got := rig.adoptions(); got != adoptions {
		t.Fatalf("adoptions = %d while the architect's send was in flight, want the %d made before it", got, adoptions)
	}

	close(gated.release)
	overseeing.Wait()
	if err := overseeing.Handle(rig.ctx, supervise.StreamTurnStart{Claim: architect}); err != nil {
		t.Fatalf("the architect's turn start: %v", err)
	}
	if view := overseeing.View(); view.State != supervise.StateWorking {
		t.Fatalf("the architect is %s, want it working", view.State)
	}

	loc := planning.Claim().Locator
	if loc == nil {
		t.Fatal("the planner records no process locator")
	}
	if err := planning.Handle(rig.ctx, supervise.RuntimeObservation{
		Observation: runtime.Observation{Locator: *loc, Kind: runtime.Alive, At: stillClock{}.Now()},
	}); err != nil {
		t.Fatalf("observe the planner once the architect's send ended: %v", err)
	}
	planning.Wait()

	if prompts := plannerConn.Prompts(); len(prompts) != 1 || prompts[0].Message != "write the plan" {
		t.Fatalf("the planner was prompted %+v once the architect's send ended, want its own task once", prompts)
	}
	made := rig.rt.CallsOf("AdoptWorkingCopy")
	if len(made) != adoptions+1 || made[adoptions].Identity.Name != "legion-planner[bot]" {
		t.Fatalf("adoptions = %+v, want one more, for the planner's App", made)
	}
	if view := overseeing.View(); view.State != supervise.StateWorking {
		t.Fatalf("the architect is %s after the planner adopted, want its turn still open", view.State)
	}
}

// supervisedMachine finds a claim's machine by its token without the supervisor's lock, from the
// map add stores each new machine in. After each Create, every claim created so far, the ones
// before it and the one it added, is found as the machine its Create returned, and a claim the
// daemon does not supervise is found nowhere. An add that lost an earlier machine, or did not
// store the new one, fails here.
func TestSupervisedMachineFindsEachClaimAddedBeforeOrAfterAnother(t *testing.T) {
	t.Parallel()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	unsupervised := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	if machine, found := sup.supervisedMachine(unsupervised); found {
		t.Fatalf("with no claim supervised, supervisedMachine(%s) = %p, want none", unsupervised, machine)
	}
	var added []claim.Token
	created := map[claim.Token]*supervise.Machine{}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester} {
		token := mustClaimToken(t, "LEGION-208", role)
		machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
			Issue: "LEGION-208", Role: role, State: supervise.StateQueued}, "")
		if err != nil {
			t.Fatalf("create %s: %v", token, err)
		}
		added = append(added, token)
		created[token] = machine
		for _, each := range added {
			if got, found := sup.supervisedMachine(each); !found || got != created[each] {
				t.Errorf("after %d claims, supervisedMachine(%s) = (%p, %t), want (%p, true), the machine its Create returned", len(added), each, got, found, created[each])
			}
		}
		if machine, found := sup.supervisedMachine(unsupervised); found {
			t.Errorf("after %d claims, supervisedMachine(%s) = %p, want none: the daemon does not supervise it", len(added), unsupervised, machine)
		}
	}
}

// Readers of supervised range over the machines and append to what they got while Creates add
// machines: add appends to the list's spare capacity under mu, and supervised hands each reader
// its list clipped to its length, so neither a read nor a reader's append touches the slot add
// writes. Each reader sees every machine of its list set; the race detector, which the daemon's
// race legs run this package under, holds that the readers race with no add. The last step holds
// the clip on every run, with no timing: once add's next append fits in the list's spare capacity,
// a reader takes its list, the next Create adds a machine into that capacity, and the reader
// appends to its list. The machine stays at its place, since the reader's append went to a copy.
func TestSupervisedReadersRaceWithNoAdd(t *testing.T) {
	t.Parallel()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	create := func(i int) *supervise.Machine {
		issue := fmt.Sprintf("LEGION-%d", 300+i)
		token := mustClaimToken(t, issue, claim.RoleImplementer)
		machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue,
			Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
		if err != nil {
			t.Errorf("create %s: %v", token, err)
		}
		return machine
	}
	const claims = 64
	done := make(chan struct{})
	var readers sync.WaitGroup
	for range 2 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				read := sup.supervised()
				for i, m := range read {
					if m == nil {
						t.Errorf("supervised()[%d] of %d is nil, want each machine of the list set", i, len(read))
						return
					}
				}
				_ = append(read, nil)
			}
		}()
	}
	for i := range claims {
		create(i)
	}
	close(done)
	readers.Wait()
	if got := len(sup.supervised()); got != claims {
		t.Fatalf("supervised() holds %d machines after %d Creates, want %d", got, claims, claims)
	}

	added := claims
	for held := sup.all.Load(); cap(*held) == len(*held); held = sup.all.Load() {
		create(added)
		added++
	}
	read := sup.supervised()
	next := create(added)
	if next == nil {
		t.Fatal("the Create after the reader took its list made no machine")
	}
	_ = append(read, nil)
	got := sup.supervised()
	if len(got) != len(read)+1 {
		t.Fatalf("supervised() holds %d machines after one more Create than the reader's list of %d, want %d", len(got), len(read), len(read)+1)
	}
	if got[len(read)] != next {
		t.Errorf("after a reader appended to its list of %d, supervised()[%d] = %p, want %p, the machine the next Create added: "+
			"the reader's append wrote into the capacity add appends to", len(read), len(read), got[len(read)], next)
	}
}
