package daemon

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/supervise/supervisetest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type fixedClaimStore struct {
	claim supervise.Claim
	found bool
}

func (s fixedClaimStore) ClaimByBootTokenHash(context.Context, []byte) (supervise.Claim, bool, error) {
	return s.claim, s.found, nil
}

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
	case <-time.After(time.Second):
		t.Fatal("an unknown token was held rather than rejected at once: a garbage token must not pin a goroutine and a file descriptor for the whole boot wait")
	}
}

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
	}

	close(sup.restored)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the resolver never returned after restoration closed")
	}
}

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
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the resolver never returned after the boot's context was cancelled; a held hello would pin a goroutine and a connection forever")
	}
}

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

func TestPendingShimIsRevokedThroughHelloAck(t *testing.T) {
	for _, seam := range []string{"before-bind", "before-ack", "after-ack"} {
		t.Run(seam, func(t *testing.T) {
			const token = claim.Token("legion-test-legion-1-implementer")
			const bootToken = "the-pane-boot-token"
			sup := newSupervisor(context.Background(), nil, "PROJECT", "PROJECT", "", quietLogger())
			sup.members.Store(token, &member{})
			close(sup.restored)
			tokens := api.NewBootTokens(fixedClaimStore{})
			lease, revoke := context.WithCancel(t.Context())
			defer revoke()
			end := tokens.AllowHarnessBoot(token, 1, supervise.HashBootToken(bootToken), runtime.HarnessBoot{
				Valid: func(context.Context) bool { return lease.Err() == nil }, Revoked: lease,
				Admit: func(f func() bool) bool { return lease.Err() == nil && f() },
			})
			defer end()
			bind := func(ctx context.Context, boot string, owner claim.Token, generation uint64, disconnect func()) (func() bool, func(), *runtime.HelloPermit) {
				if seam == "before-bind" {
					revoke()
				}
				valid, release, permit := tokens.BindHello(ctx, boot, owner, generation, disconnect)
				if seam == "before-ack" {
					revoke()
				}
				return valid, release, permit
			}
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			listener, err := stream.Listen(ctx, "unix://"+filepath.Join(shortTempDir(t), "worker-stream.sock"),
				sup.helloResolver(tokens, time.Second),
				stream.Options{BindHello: bind, RPCTimeout: time.Second, Log: quietLogger()})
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
			if seam == "after-ack" {
				if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
					t.Fatal(err)
				}
				line, err := first.lines.ReadBytes('\n')
				if err != nil {
					t.Fatal(err)
				}
				frame, err := shimwire.Decode(line)
				if _, ok := frame.(shimwire.HelloAck); err != nil || !ok {
					t.Fatal("missing initial acknowledgment")
				}
				select {
				case event := <-listener.Events():
					if _, ok := event.(stream.Hello); !ok {
						t.Fatal("missing stream registration")
					}
				case <-time.After(time.Second):
					t.Fatal("registration timed out")
				}
				revoke()
			}
			first.closed()
			if seam != "after-ack" {
				if _, held := listener.Conn(token); held {
					t.Fatal("revoked provisional stream was admitted")
				}
			}
		})
	}
}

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

type relaunchingStore struct {
	mu          sync.Mutex
	currentHash []byte
	current     supervise.Claim
	supervisetest.Holds
	supervisetest.AnsweredMarks
}

func (s *relaunchingStore) ClaimByBootTokenHash(_ context.Context, hash []byte) (supervise.Claim, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if bytes.Equal(hash, s.currentHash) {
		return s.current, true, nil
	}
	return supervise.Claim{}, false, nil
}

func (s *relaunchingStore) PutClaim(_ context.Context, c supervise.Claim) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	held := s.current.PodReplacement
	c.PodReplacement = supervise.PodReplacementHold{}
	if held.Matches(c.Locator) {
		c.PodReplacement = held
	}
	s.currentHash = c.BootTokenHash
	s.current = c
	return c.Over, nil
}

func (s *relaunchingStore) ReleaseHolds(ctx context.Context, c supervise.Claim, holds []supervise.Hold) ([]supervise.Hold, bool, error) {
	return s.Holds.ReleaseWith(ctx, s.PutClaim, c, holds)
}

func (s *relaunchingStore) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	_, err := s.PutClaim(ctx, c)
	return c, err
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

func (s *relaunchingStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, _ supervise.Delivery) (bool, error) {
	return s.PutClaim(ctx, c)
}

func (s *relaunchingStore) RetireDelivery(ctx context.Context, c supervise.Claim, _ string) (bool, error) {
	return s.PutClaim(ctx, c)
}

func (s *relaunchingStore) MarkDeliveryRan(context.Context, claim.Token, string) error { return nil }

func (s *relaunchingStore) PutClaimStep(_ context.Context, token claim.Token, step supervise.StepRecord) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current.Token != token {
		return false, nil
	}
	s.current.Step = step
	return true, nil
}

func (s *relaunchingStore) ReadClaim(_ context.Context, token claim.Token) (supervise.Claim, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current.Token != token {
		return supervise.Claim{}, false, nil
	}
	return s.current, true, nil
}

func TestHelloResolverResolvesAgainAfterRestorationSoARelaunchDuringTheHoldIsNotMissed(t *testing.T) {
	t.Parallel()
	type result struct {
		stale bool
		known bool
		err   error
	}
	rewrite := func(ctx context.Context, recording supervise.Store, c supervise.Claim) error {
		c.State = supervise.StateLaunching
		_, err := recording.PutClaim(ctx, c)
		return err
	}
	release := func(ctx context.Context, recording supervise.Store, c supervise.Claim) error {
		c.State = supervise.StateQueued
		_, err := recording.PutClaim(ctx, c)
		return err
	}

	for _, tc := range []struct {
		name   string
		seeded supervise.ClaimState
		first  func(ctx context.Context, recording supervise.Store, c supervise.Claim) error
	}{
		{name: "generation 1 stored launching: restore's rewrite records it", seeded: supervise.StateLaunching, first: rewrite},
		{name: "generation 1 stored queued after a release: restore's rewrite records it", seeded: supervise.StateQueued, first: rewrite},
		{name: "generation 1 stored launching with no process: its release records it", seeded: supervise.StateLaunching, first: release},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &relaunchingStore{}
			tokens := api.NewBootTokens(store)
			recording := tokens.Recording(store)

			const boot1, boot2 = "generation-1-token", "generation-2-token"
			ctx := context.Background()
			generation1 := supervise.Claim{
				Token: claim.Token("a-claim"), Generation: 1, BootTokenHash: supervise.HashBootToken(boot1),
				State: tc.seeded,
			}
			if _, err := store.PutClaim(ctx, generation1); err != nil {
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

			if err := tc.first(ctx, recording, generation1); err != nil {
				t.Fatalf("write generation 1's claim: %v", err)
			}
			if _, err := recording.PutClaim(ctx, supervise.Claim{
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

			launched, generation, stale, known, err := resolve(boot2)
			if err != nil || !known || stale || generation != 2 || launched != claim.Token("a-claim") {
				t.Fatalf("resolve(%q) = (%q, %d, stale=%t, known=%t, %v), want (a-claim, 2, false, true, nil)", boot2, launched, generation, stale, known, err)
			}
		})
	}
}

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

func (h *paneUserHellos) confirm(token claim.Token) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.held, token)
}

func TestProvisionalHarnessBootBelongsOnlyToTheActiveShim(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(context.Background(), nil, "PROJECT", "PROJECT", "", quietLogger())
	sup.members.Store(claim.Token("a-claim"), &member{})
	close(sup.restored)
	store := fixedClaimStore{}
	tokens := api.NewBootTokens(store)
	resolve := sup.helloResolver(tokens, time.Second)
	const candidate = "replacement-boot"
	const token = claim.Token("a-claim")
	hash := supervise.HashBootToken(candidate)
	check := func(want bool) {
		t.Helper()
		got, generation, stale, known, err := resolve(candidate)
		if err != nil || known != want || known && (stale || got != token || generation != 2) {
			t.Fatalf("shim admission = %t, stale = %t, generation = %d, err = %v", known, stale, generation, err)
		}
		if _, known, _ := tokens.Resolve(t.Context(), candidate); known {
			t.Fatal("a provisional grant admitted an API caller")
		}
	}
	check(false)
	active := true
	end := tokens.AllowHarnessBoot(token, 2, hash, runtime.HarnessBoot{Valid: func(context.Context) bool { return active }, Revoked: t.Context()})
	defer end()
	check(true)
	restarted := sup.helloResolver(api.NewBootTokens(store), time.Second)
	if _, _, _, known, err := restarted(candidate); err != nil || known {
		t.Fatal("restart inherited provisional access")
	}
	active = false
	check(false)
	end()
	active = true
	check(false)
	committed := fixedClaimStore{claim: supervise.Claim{Token: token, Generation: 2, BootTokenHash: hash}, found: true}
	if got, generation, stale, known, err := sup.helloResolver(api.NewBootTokens(committed), time.Second)(candidate); err != nil || !known || stale || got != token || generation != 2 {
		t.Fatal("a committed boot could not reconnect after restart")
	}
}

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
	if err := testwait.Receive(t, "the cut-short launch", launched); !errors.Is(err, context.Canceled) {
		t.Fatalf("the cut-short launch returned %v, want its context's cancellation", err)
	}
	var refused *supervise.RefusedError
	if err := testwait.Receive(t, "the registration in flight", registered); !errors.As(err, &refused) {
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
	if restored, _ := next.Machine(token); restored.Claim().State != supervise.StateLaunching || restored.Claim().Locator != nil {
		t.Fatalf("the next boot restored %+v, want launching with no process", restored.Claim())
	}
}

type restoredHarnessRuntime struct {
	*fake.Runtime
	live      bool
	connected context.Context
}

func (r *restoredHarnessRuntime) HarnessOwner(h runtime.HarnessHandoff) func() bool {
	return func() bool {
		return r.live && h.Command == "prepared" && (r.connected == nil || r.connected.Err() == nil)
	}
}

func (r *restoredHarnessRuntime) WatchHarness(h runtime.HarnessHandoff) runtime.HarnessObservation {
	lost := r.connected
	if lost == nil {
		lost = context.Background()
	}
	valid := r.HarnessOwner(h)
	return runtime.HarnessObservation{Valid: valid, Revoked: lost, Admit: func(f func() bool) bool {
		return valid() && f()
	}}
}

func (r *restoredHarnessRuntime) ServingGeneration(loc runtime.Locator) bool {
	return r.live && loc.Sandbox != nil && loc.Sandbox.Generation == 1
}

type uncertainHarnessStore struct {
	*outboxClaimStore
	uncertain   bool
	afterCommit func()
}

func (s *uncertainHarnessStore) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	over, err := s.outboxClaimStore.PutClaim(ctx, c)
	if err == nil && c.Locator != nil && s.afterCommit != nil {
		s.afterCommit()
	}
	if err == nil && s.uncertain && c.Locator != nil {
		return false, pg.ErrCommitOutcomeUnknown
	}
	return over, err
}

type restoredBootLookup struct {
	rows  *outboxClaimStore
	token claim.Token
}

func (b restoredBootLookup) ClaimByBootTokenHash(_ context.Context, hash []byte) (supervise.Claim, bool, error) {
	b.rows.mu.Lock()
	defer b.rows.mu.Unlock()
	c, ok := b.rows.claims[b.token]
	return c, ok && bytes.Equal(c.BootTokenHash, hash), nil
}

func TestFreshSupervisorRequiresExactOwnerOfCommittedHandoff(t *testing.T) {
	for _, cut := range []string{"lost-reply", "revoked-after-commit"} {
		t.Run(cut, func(t *testing.T) {
			t.Parallel()
			project, _ := claim.ProjectToken("legion")
			token, _ := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
			store := &outboxClaimStore{}
			enroller := &recordingEnroller{}
			sup := newSupervisor(context.Background(), nil, "legion", "LEGION", t.TempDir(), quietLogger())
			rt := &restoredHarnessRuntime{Runtime: fake.NewRuntime()}
			writes := &uncertainHarnessStore{outboxClaimStore: store}
			sup.deps = supervise.Deps{
				Runtime: rt, Conns: fake.NewConns(), Store: writes, Specs: outboxSpecs{}, Clock: stillClock{}, Log: quietLogger(),
				Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
				Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
				PluginContract: api.DaemonAPIVersion(),
				Secrets:        enroller,
				RefreshGate:    supervise.NewRefreshGate(0),
			}
			t.Cleanup(sup.stop)
			stored := supervise.Claim{Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer,
				Generation: 1, State: supervise.StateLaunching, Session: "ses_impl", SessionFile: "/sessions/impl.jsonl", PluginContract: api.DaemonAPIVersion(),
				Handoff: &runtime.HarnessHandoff{Command: "prepared", Launcher: "owner"}}
			loc := runtime.Locator{Claim: token, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation("current", 1),
				Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "test", Container: runtime.IssuePodContainer, PodUID: "current", Generation: 1}}
			bootToken := t.Name()
			stored.Handoff.Target = loc
			stored.Handoff.Commitment = supervise.HarnessCommitment(*stored.Handoff, bootToken)
			before, revoke := context.WithCancel(t.Context())
			defer revoke()
			rt.live, rt.connected = true, before
			if cut == "lost-reply" {
				writes.uncertain = true
			} else {
				writes.afterCommit = revoke
			}
			if _, err := sup.restore(t.Context(), []supervise.Claim{stored}); err != nil {
				t.Fatal(err)
			}
			close(sup.restored)
			original, _ := sup.Machine(token)
			if err := original.RecoverHarness(t.Context(), bootToken); !errors.Is(err, runtime.ErrHarnessUnconfirmed) ||
				cut == "lost-reply" && !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
				t.Fatal("original supervisor inferred publication")
			}
			store.mu.Lock()
			row := store.claims[token]
			store.mu.Unlock()
			if row.BoundHarness == nil || row.Handoff != nil || row.Locator == nil || original.Published().Handoff == nil {
				t.Fatal("lost the durable binding or exposed an uncertain commit")
			}
			revoke()
			next := newSupervisor(context.Background(), nil, "legion", "LEGION", t.TempDir(), quietLogger())
			t.Cleanup(next.stop)
			fresh := &restoredHarnessRuntime{Runtime: fake.NewRuntime(), live: true, connected: before}
			next.deps = sup.deps
			next.deps.Runtime, next.deps.Store = fresh, store
			if _, err := next.restore(t.Context(), []supervise.Claim{row}); err != nil {
				t.Fatal(err)
			}
			close(next.restored)
			tokens := api.NewBootTokens(restoredBootLookup{rows: store, token: token})
			tokens.Serving, tokens.Watch = next.servingBoot, next.watchHarness
			resolve := next.helloResolver(tokens, time.Second)
			if _, _, _, ok, _ := resolve(bootToken); ok || !fresh.ServingGeneration(loc) {
				t.Fatal("generation alone authorized a committed row")
			}
			connected, displace := context.WithCancel(t.Context())
			defer displace()
			fresh.connected = connected
			if _, generation, stale, ok, err := resolve(bootToken); err != nil || stale || !ok || generation != 1 {
				t.Fatal("exact launcher could not reauthenticate")
			}
			closed := make(chan struct{})
			valid, release, permit := tokens.BindHello(t.Context(), bootToken, token, 1, func() { close(closed) })
			defer release()
			if permit == nil || !permit.Current() || !valid() {
				t.Fatal("restored binding was not live before acknowledgment")
			}
			displace()
			testwait.Receive(t, "restored socket revocation", closed)
			if valid() || permit.Current() {
				t.Fatal("replaced owner survived the second acknowledgment check")
			}
		})
	}
}

func TestTurnMappingPreservesAdmission(t *testing.T) {
	life, revoke := context.WithCancel(t.Context())
	permit := &runtime.HelloPermit{Generation: 1, Revoked: life, Admit: func(f func() bool) bool { return f() }}
	defer revoke()
	start, err := superviseEvent(stream.TurnStart{Permit: permit})
	if err != nil || start.(supervise.StreamTurnStart).Permit != permit {
		t.Fatal("turn start lost its admission")
	}
	end, err := superviseEvent(stream.TurnEnd{Permit: permit, Generation: 1, Number: 7})
	if err != nil || end.(supervise.StreamTurnEnd).Permit != permit {
		t.Fatal("turn end lost its admission")
	}
	revoke()
	if end.(supervise.StreamTurnEnd).Permit.Current() {
		t.Fatal("mapped event retained a displaced owner")
	}
}

type restoringEnrollmentStore struct {
	*outboxClaimStore
	committed     supervise.Claim
	reads, writes int
}

func (s *restoringEnrollmentStore) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	if !supervise.AwaitingClaimCommit(ctx) {
		return supervise.Claim{}, false, errors.New("restore did not wait for the claim transaction")
	}
	s.reads++
	return s.outboxClaimStore.ReadClaim(ctx, token)
}

func (s *restoringEnrollmentStore) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	s.writes++
	if s.writes != 1 {
		return false, errors.New("stale normalization was repeated")
	}
	if _, err := s.outboxClaimStore.PutClaim(ctx, s.committed); err != nil {
		return false, err
	}
	return false, runtime.ErrHarnessRetirementChanged
}

func TestRestoreRereadsAConcurrentlyAttachedEnrollment(t *testing.T) {
	for _, cut := range []string{"before-attempt", "pending", "registration"} {
		t.Run(cut, func(t *testing.T) {
			project, _ := claim.ProjectToken("legion")
			token, _ := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
			sup, _ := newOutboxSupervisor(t, t.Name(), t.TempDir())
			loc := runtime.Locator{Claim: token, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation("current", 1),
				Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "test", Container: runtime.IssuePodContainer, PodUID: "current", Generation: 1}}
			c := supervise.Claim{Token: token, Generation: 1, State: supervise.StateReady, Session: t.Name(), Locator: &loc}
			attempt := supervise.NewEnrollmentAttempt(c)
			if cut == "pending" {
				c.PendingEnrollment = &attempt
			}
			c.Start.Generation = 1
			committed := c
			committed.PendingEnrollment = nil
			committed.Start = supervise.StartWork{}
			committed.Enrollment = &supervise.Enrollment{ID: t.Name(), Incarnation: loc.Incarnation}
			if cut == "registration" {
				c.Enrollment = committed.Enrollment
				committed.PodSessionRegistered = loc.Incarnation
			}
			rows := &restoringEnrollmentStore{outboxClaimStore: &outboxClaimStore{}, committed: committed}
			if _, err := rows.outboxClaimStore.PutClaim(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			sup.deps.Store = rows
			sup.deps.EnrollmentReceipt = func(context.Context, supervise.EnrollmentReceipt, func(context.Context, string) error) error {
				return errors.New("restore cannot manufacture an enrollment outcome")
			}
			claims := []supervise.Claim{c}
			if _, err := sup.restore(t.Context(), claims); err != nil {
				t.Fatal(err)
			}
			m, ok := sup.Machine(token)
			if !ok || rows.writes != 1 || rows.reads != 2 || claims[0].PendingEnrollment != nil ||
				m.Published().Enrollment == nil || *m.Published().Enrollment != *committed.Enrollment ||
				claims[0].PodSessionRegistered != committed.PodSessionRegistered ||
				m.Published().PodSessionRegistered != committed.PodSessionRegistered {
				t.Fatal("restore did not adopt the concurrent attachment")
			}
		})
	}
}

type delayedEnrollment struct {
	recordingEnroller
	started chan context.Context
	answer  chan struct{}
	result  supervise.EnrollmentResult
	calls   int
	lost    bool
}

func (e *delayedEnrollment) Enroll(ctx context.Context, _ supervise.PodEnrollment) (supervise.EnrollmentResult, error) {
	e.calls++
	if e.calls == 1 {
		e.started <- ctx
		// The broker already committed and its response races cancellation.
		<-e.answer
	}
	if e.lost {
		return supervise.EnrollmentResult{}, context.DeadlineExceeded
	}
	return e.result, nil
}

func TestSocketLifetimeOwnsEnrollmentResult(t *testing.T) {
	for _, bound := range []bool{false, true} {
		for _, created := range []bool{false, true} {
			for _, disconnect := range []bool{false, true} {
				t.Run(fmt.Sprintf("bound=%t/created=%t/disconnect=%t", bound, created, disconnect), func(t *testing.T) {
					checkSocketEnrollment(t, bound, created, disconnect, "")
				})
			}
		}
	}
}

func TestSocketEnrollmentDisplacedBeforeReply(t *testing.T) {
	for _, bound := range []bool{false, true} {
		for _, outcome := range []string{"created", "reused", "lost"} {
			t.Run(fmt.Sprintf("bound=%t/%s", bound, outcome), func(t *testing.T) {
				checkSocketEnrollment(t, bound, outcome == "created", true, outcome)
			})
		}
	}
}

func TestCommittedEnrollmentFencedAcrossSupervisorRestart(t *testing.T) {
	for _, bound := range []bool{false, true} {
		t.Run(fmt.Sprintf("bound=%t", bound), func(t *testing.T) {
			checkSocketEnrollment(t, bound, false, false, "restart")
		})
	}
}

func TestListenerRetiresOnlyTheDisplacedSocket(t *testing.T) {
	for _, bound := range []bool{false, true} {
		t.Run(fmt.Sprintf("bound=%t", bound), func(t *testing.T) {
			checkSocketEnrollment(t, bound, false, false, "stale")
		})
	}
}

type contestedAckListener struct {
	net.Listener
	check func() error
}

func (l contestedAckListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &contestedAckConn{Conn: c, check: l.check}, nil
}

type contestedAckConn struct {
	net.Conn
	check func() error
}

func (c *contestedAckConn) Write(data []byte) (int, error) {
	if c.check != nil {
		check := c.check
		c.check = nil
		if err := check(); err != nil {
			return 0, err
		}
	}
	return c.Conn.Write(data)
}

func TestHelloAckExcludesCommittedReplacement(t *testing.T) {
	for _, bound := range []bool{false, true} {
		checkSocketEnrollment(t, bound, false, false, "contested ack")
	}
}

func TestCommittedHelloAcrossPublication(t *testing.T) {
	for _, cut := range []string{"first binding", "row ahead", "view ahead", "replacement", "crossed owners"} {
		for _, bound := range []bool{false, true} {
			if bound && cut == "first binding" {
				continue
			}
			t.Run(fmt.Sprintf("%s/%t", cut, bound), func(t *testing.T) {
				checkSocketEnrollment(t, bound, false, false, "opening "+cut)
			})
		}
	}
}

func TestFirstLocatorKeepsTheLaunchingSocket(t *testing.T) {
	for _, order := range []string{"before", "after"} {
		t.Run(order, func(t *testing.T) { checkSocketEnrollment(t, false, false, false, order) })
	}
}

func checkSocketEnrollment(t *testing.T, bound, created, disconnect bool, displaced string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	project, _ := claim.ProjectToken("legion")
	token, _ := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	memory := &outboxClaimStore{}
	var store supervise.Store = memory
	recordReceipt := memory.recordEnrollment
	withSocketClaim := func(ctx context.Context, token claim.Token, use func(supervise.Claim) error) error {
		row, found, err := memory.ReadClaim(ctx, token)
		if err != nil || !found {
			return runtime.ErrTokenRefused
		}
		return use(row)
	}
	var displacedAtWrite bool
	sup := newSupervisor(ctx, nil, "legion", "LEGION", t.TempDir(), quietLogger())
	t.Cleanup(sup.stop)
	rt := &restoredHarnessRuntime{Runtime: fake.NewRuntime(), live: true, connected: ctx}
	stored := supervise.Claim{Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateReady, Session: "ses_impl", SessionFile: "/sessions/impl.jsonl", PluginContract: api.DaemonAPIVersion(),
		Handoff: &runtime.HarnessHandoff{Command: "prepared", Launcher: "owner"}}
	loc := runtime.Locator{Claim: token, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation("current", 1),
		Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "test", Container: runtime.IssuePodContainer, PodUID: "current", Generation: 1}}
	bootToken := t.Name()
	stored.Handoff.Target = loc
	stored.Handoff.Commitment = supervise.HarnessCommitment(*stored.Handoff, bootToken)
	stored.Locator, stored.BootTokenHash = &loc, supervise.HashBootToken(bootToken)
	if bound {
		stored.BoundHarness = stored.Handoff
	}
	stored.Handoff = nil
	if displaced == "stale" || displaced == "restart" {
		stored.Enrollment = &supervise.Enrollment{ID: string(token), Incarnation: loc.Incarnation}
	}
	if displaced == "before" || displaced == "after" || displaced == "opening first binding" {
		stored.Locator, stored.State, stored.Session, stored.SessionFile = nil, supervise.StateLaunching, "", ""
	}
	var lookup api.BootTokenStore = restoredBootLookup{rows: memory, token: token}
	if displaced != "" {
		pool := isolatedOutboxPool(t)
		issue := record.Issue{Key: stored.Issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: stored.Tree, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
		putOutboxIssue(t, pool, record.NewStore(), issue)
		db := outboxTreeStore(t, pool, stored.Tree)
		store, lookup, recordReceipt = db, db, db.EnrollmentReceipt
		withSocketClaim = func(ctx context.Context, token claim.Token, use func(supervise.Claim) error) error {
			if displaced == "restart" && !displacedAtWrite {
				row, found, err := db.ReadClaim(ctx, token)
				if err != nil || !found {
					return errors.New("missing row before displacement")
				}
				next := supervise.StoredClaim(row)
				next.Session += "-next"
				if _, err := db.PutClaim(supervise.WithClaimTransition(ctx, row), next); err != nil {
					return err
				}
				displacedAtWrite = true
			}
			return db.WithSocketClaim(ctx, token, use)
		}
		stored.TreeEpoch = 1
	}
	if _, err := store.PutClaim(ctx, stored); err != nil {
		t.Fatal(err)
	}
	tokens := api.NewBootTokens(lookup)
	tokens.Serving = sup.servingBoot
	if guarded, ok := lookup.(interface {
		WithSocketClaim(context.Context, claim.Token, func(supervise.Claim) error) error
	}); ok {
		tokens.WithSocketClaim = guarded.WithSocketClaim
	}
	tokens.Watch = sup.watchHarness
	if displaced != "" || bound {
		tokens.Published = sup.publishedBoot
	}
	resolve := sup.helloResolver(tokens, time.Second)
	ackChecked := make(chan struct{}, 1)
	opts := stream.Options{RPCTimeout: time.Second, BindHello: tokens.BindHello, Log: quietLogger()}
	if displaced == "contested ack" {
		opts.RPCTimeout = 5 * time.Second
		opts.Listen = func(network, address string) (net.Listener, error) {
			ln, err := net.Listen(network, address)
			if err != nil {
				return nil, err
			}
			return contestedAckListener{Listener: ln, check: func() error {
				prior, found, err := store.ReadClaim(ctx, token)
				if err != nil || !found {
					return errors.New("second backend could not read the committed claim")
				}
				next := supervise.StoredClaim(prior)
				next.Session += "-other"
				writing, stop := context.WithTimeout(ctx, 200*time.Millisecond)
				defer stop()
				_, err = store.PutClaim(supervise.WithClaimTransition(writing, prior), next)
				if err == nil || !errors.Is(writing.Err(), context.DeadlineExceeded) {
					return errors.New("writer crossed acknowledgment")
				}
				ackChecked <- struct{}{}
				return nil
			}}, nil
		}
	}
	listener, err := stream.Listen(ctx, "unix://"+filepath.Join(shortTempDir(t), "worker-stream.sock"),
		resolve, opts)
	if err != nil {
		t.Fatal(err)
	}
	broker := &delayedEnrollment{started: make(chan context.Context, 1), answer: make(chan struct{}),
		result: supervise.EnrollmentResult{ID: string(token), Created: created}}
	if displaced == "lost" {
		broker.lost, broker.result = true, supervise.EnrollmentResult{}
	}
	answer := sync.OnceFunc(func() { close(broker.answer) })
	defer answer()
	var result supervise.EnrollmentReceipt
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: listener, Store: store, Specs: outboxSpecs{}, Clock: stillClock{}, Log: quietLogger(),
		SocketPermit:    listener.SocketPermit,
		WithSocketClaim: withSocketClaim,
		Limits:          supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:        supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: 10 * time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract:  api.DaemonAPIVersion(),
		Secrets:         broker, RefreshGate: supervise.NewRefreshGate(0),
		EnrollmentReceipt: func(ctx context.Context, r supervise.EnrollmentReceipt, revoke func(context.Context, string) error) error {
			if displaced != "" && revoke != nil {
				return context.DeadlineExceeded
			}
			if err := recordReceipt(ctx, r, revoke); err != nil {
				return err
			}
			if revoke == nil && r.BrokerID != "" {
				result = r
			}
			return nil
		},
	}
	if _, err := sup.restore(ctx, []supervise.Claim{stored}); err != nil {
		t.Fatal(err)
	}
	close(sup.restored)
	m, ok := sup.Machine(token)
	if !ok {
		t.Fatal("missing restored machine")
	}
	read := func() supervise.Claim {
		t.Helper()
		row, found, err := store.ReadClaim(ctx, token)
		if err != nil || !found || row.Session != stored.Session {
			t.Fatal("the stored conversation changed", err)
		}
		return row
	}
	dial := func() (*shim, supervise.StreamHello) {
		t.Helper()
		conn, err := net.Dial("unix", strings.TrimPrefix(listener.Addr(), "unix://"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		sh := &shim{t: t, conn: conn, lines: bufio.NewReader(conn), writer: shimwire.NewWriter(conn)}
		sh.send(shimwire.Hello2{BootToken: bootToken, AgentSecrets: &shimwire.AgentSecretsHello{
			Thumbprint: strings.Repeat("a", 43), PodToken: "a.b.c"}})
		if sh.next().FrameType() != shimwire.TypeHelloAck {
			t.Fatal("hello was not acknowledged")
		}
		hello, ok := testwait.Receive(t, "authenticated hello", listener.Events()).(stream.Hello)
		if !ok || hello.Permit == nil || hello.Permit.Incumbent == bound || !hello.Permit.Current() {
			t.Fatal("missing socket authority after the handshake")
		}
		mapped, err := superviseEvent(hello)
		if err != nil {
			t.Fatal(err)
		}
		return sh, mapped.(supervise.StreamHello)
	}
	handle := func(hello supervise.StreamHello) <-chan error {
		done := make(chan error, 1)
		go func() { done <- m.Handle(ctx, hello) }()
		return done
	}
	ack := func(sh *shim, done <-chan error) {
		t.Helper()
		frame, ok := sh.next().(shimwire.AgentSecretsEnrollment)
		if !ok || frame.EnrollmentID != broker.result.ID {
			t.Fatal("the live socket did not receive its enrollment")
		}
		sh.send(shimwire.AgentSecretsEnrollmentResult{ID: frame.ID, OK: true})
		if err := testwait.Receive(t, "live enrollment", done); err != nil {
			t.Fatal(err)
		}
	}
	closePeer := func(sh *shim, hello supervise.StreamHello) {
		t.Helper()
		if err := sh.conn.Close(); err != nil {
			t.Fatal(err)
		}
		// Hold the event outside the machine while the broker reply arrives.
		closed, ok := testwait.Receive(t, "peer EOF", listener.Events()).(stream.Closed)
		if !ok || closed.Claim != token || hello.Permit.Current() || ctx.Err() != nil {
			t.Fatal("peer EOF did not retire this socket alone")
		}
	}
	if strings.HasPrefix(displaced, "opening ") {
		opening := api.NewBootTokens(lookup)
		live := m.Published()
		opening.Watch = sup.watchHarness
		opening.Published = func(id claim.Token) (supervise.Claim, bool) { return live, id == live.Token }
		opening.Serving = func(row supervise.Claim) bool {
			return supervise.SameClaimOwner(live, row) && (row.Locator == nil || rt.ServingGeneration(*row.Locator))
		}
		underRow := false
		locks := 0
		opening.WithSocketClaim = func(ctx context.Context, id claim.Token, use func(supervise.Claim) error) error {
			locks++
			err := withSocketClaim(ctx, id, func(row supervise.Claim) error {
				underRow = true
				defer func() { underRow = false }()
				return use(row)
			})
			if locks == 1 && displaced == "opening row ahead" {
				live = read()
			}
			return err
		}
		checking, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		_, release, permit := opening.BindHello(checking, bootToken, token, stored.Generation, func() {})
		defer release()
		if permit == nil || permit.Open == nil {
			t.Fatal("missing ordinary opening guard")
		}
		prior := read()
		if displaced == "opening first binding" {
			if err := m.AdoptTaskProcess(ctx, stored.Generation, loc); err != nil {
				t.Fatal(err)
			}
			live = m.Published()
		} else {
			next := supervise.StoredClaim(prior)
			if displaced == "opening replacement" || displaced == "opening crossed owners" {
				next.Session += "-other"
			} else {
				next.SessionFile += "-updated"
			}
			if _, err := store.PutClaim(supervise.WithClaimTransition(ctx, prior), next); err != nil {
				t.Fatal(err)
			}
			if displaced == "opening crossed owners" {
				middle, found, err := store.ReadClaim(ctx, token)
				if err != nil || !found || middle.Session == prior.Session {
					t.Fatal("missing intermediate owner", err)
				}
				last := supervise.StoredClaim(middle)
				last.Session = prior.Session
				last.SessionFile = prior.SessionFile + "-updated"
				if _, err := store.PutClaim(supervise.WithClaimTransition(ctx, middle), last); err != nil {
					t.Fatal(err)
				}
				live = read()
				if !supervise.CompatibleSocketOwner(prior, live) || supervise.DirectOwnerSuccessor(prior, live) {
					t.Fatal("endpoint comparison did not hide the two transitions")
				}
			}
			if displaced == "opening view ahead" {
				winner := read()
				permit.MoveOwnerAndPublish(prior.OwnerRevision, winner.OwnerRevision, func() { live = winner })
			}
		}
		acks := 0
		ok := permit.Open(func() {
			if !underRow || !permit.Owns(live.OwnerRevision) || !permit.Publish() {
				t.Fatal("opening released the committed owner before publication")
			}
			acks++
		})
		if displaced == "opening replacement" || displaced == "opening crossed owners" {
			if ok || acks != 0 || locks != 1 {
				t.Fatal("displaced opening acknowledged or retried", ok, acks, locks)
			}
			if displaced == "opening crossed owners" {
				release()
				_, finish, fresh := opening.BindHello(checking, bootToken, token, stored.Generation, func() {})
				defer finish()
				if fresh == nil || fresh == permit || !fresh.Open(func() { acks++ }) || acks != 1 {
					t.Fatal("fresh binding rejected after the missed transitions")
				}
			}
		} else if !ok || acks != 1 || checking.Err() != nil || displaced == "opening row ahead" && locks != 2 {
			t.Fatal("compatible opening was lost", ok, acks, locks)
		}
		return
	}
	if displaced == "after" {
		if err := m.AdoptTaskProcess(ctx, stored.Generation, loc); err != nil {
			t.Fatal(err)
		}
	}
	sh, hello := dial()
	if displaced == "contested ack" {
		testwait.Receive(t, "ack contention", ackChecked)
		prior := read()
		next := supervise.StoredClaim(prior)
		next.Session += "-other"
		if _, err := store.PutClaim(supervise.WithClaimTransition(ctx, prior), next); err != nil {
			t.Fatal("writer failed after installation", err)
		}
		closePeer(sh, hello)
		return
	}
	if displaced == "before" || displaced == "after" {
		if displaced == "before" {
			if err := m.AdoptTaskProcess(ctx, stored.Generation, loc); err != nil {
				t.Fatal(err)
			}
		}
		if row := read(); row.Locator == nil || row.OwnerRevision == stored.OwnerRevision || !hello.Permit.Owns(row.OwnerRevision) {
			t.Fatal("first locator did not preserve the permitted launch")
		}
		if err := m.Handle(ctx, hello); err != nil || m.Published().State != supervise.StateShimConnected || !hello.Permit.Current() {
			t.Fatal("launch hello did not survive locator publication", err)
		}
		closePeer(sh, hello)
		return
	}
	if displaced == "restart" {
		if err := testwait.Receive(t, "refused stale enrollment", handle(hello)); err != nil || !displacedAtWrite {
			t.Fatal("committed displacement did not reach the write fence", err)
		}
		if err := sh.conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		var timeout net.Error
		if _, err := sh.lines.ReadByte(); !errors.As(err, &timeout) || !timeout.Timeout() {
			t.Fatal("stale connection received a frame", err)
		}
		closePeer(sh, hello)
		cancel()
		sup.stop()
		m.Wait()
		previous := m
		deps := sup.deps
		root, stop := context.WithCancel(t.Context())
		defer stop()
		ctx = root
		row, found, err := store.ReadClaim(ctx, token)
		if err != nil || !found || row.Session == stored.Session || row.Enrollment == nil || row.Enrollment.ID != broker.result.ID {
			t.Fatal("restart lost the committed enrollment", err)
		}
		sup = newSupervisor(ctx, nil, "legion", "LEGION", t.TempDir(), quietLogger())
		t.Cleanup(sup.stop)
		rt = &restoredHarnessRuntime{Runtime: fake.NewRuntime(), live: true, connected: ctx}
		guard := tokens.WithSocketClaim
		tokens = api.NewBootTokens(lookup)
		tokens.Serving = sup.servingBoot
		tokens.WithSocketClaim = guard
		tokens.Watch = sup.watchHarness
		tokens.Published = sup.publishedBoot
		resolve = sup.helloResolver(tokens, time.Second)
		listener, err = stream.Listen(ctx, "unix://"+filepath.Join(shortTempDir(t), "worker-stream.sock"),
			resolve, stream.Options{RPCTimeout: time.Second, BindHello: tokens.BindHello, Log: quietLogger()})
		if err != nil {
			t.Fatal(err)
		}
		deps.Runtime, deps.Conns, deps.SocketPermit = rt, listener, listener.SocketPermit
		sup.deps = deps
		if _, err := sup.restore(ctx, []supervise.Claim{row}); err != nil {
			t.Fatal(err)
		}
		close(sup.restored)
		m, ok = sup.Machine(token)
		if !ok || m == previous {
			t.Fatal("missing new machine")
		}
		fresh, winner := dial()
		ack(fresh, handle(winner))
		if broker.calls != 0 || len(broker.revocations()) != 0 || m.Published().Session != row.Session || hello.Permit.Current() {
			t.Fatal("redial reused a stale socket or changed broker state")
		}
		closePeer(fresh, winner)
		return
	}
	if displaced == "stale" {
		valid, release, pending := tokens.BindHello(ctx, bootToken, token, stored.Generation, func() {})
		defer release()
		if pending == nil || !valid() {
			t.Fatal("incumbent was refused before displacement")
		}
		prior := read()
		b := supervise.StoredClaim(prior)
		b.Session += "-next"
		if _, err := store.PutClaim(supervise.WithClaimTransition(ctx, prior), b); err != nil {
			t.Fatal(err)
		}
		if _, known, err := tokens.Resolve(ctx, bootToken); err != nil || known || valid() {
			t.Fatal("the stale published owner was allowed to acknowledge another hello", err)
		}
		if err := m.Handle(ctx, hello); err != nil {
			t.Fatal(err)
		}
		if _, ok := testwait.Receive(t, "obsolete socket retired", listener.Events()).(stream.Closed); !ok || hello.Permit.Current() {
			t.Fatal("a rejected socket retained the listener slot")
		}
		if pending.Publish == nil || pending.Publish() {
			t.Fatal("displaced handshake survived the publication check")
		}
		fresh, winner := dial()
		if err := m.Handle(ctx, hello); err != nil || !winner.Permit.Current() || listener.SocketPermit(token) != winner.Permit {
			t.Fatal("a delayed rejection retired the fresh socket", err)
		}
		ack(fresh, handle(winner))
		if broker.calls != 0 || len(broker.revocations()) != 0 || m.Published().Session != b.Session {
			t.Fatal("delivery changed the committed enrollment or owner")
		}
		closePeer(fresh, winner)
		return
	}
	done := handle(hello)
	refresh, ok := sh.next().(shimwire.AgentSecretsToken)
	if !ok {
		t.Fatal("expected a fresh token request")
	}
	sh.send(shimwire.AgentSecretsTokenResult{ID: refresh.ID, OK: true, PodToken: "d.e.f"})
	active := testwait.Receive(t, "broker intent", broker.started)
	pending := read().PendingEnrollment
	if pending == nil || pending.Attempt == "" || pending.BrokerID != "" || active.Err() != nil {
		t.Fatal("missing live intent before transport")
	}
	if disconnect {
		closePeer(sh, hello)
		testwait.Receive(t, "cancellation before the reply", active.Done())
		if !errors.Is(active.Err(), context.Canceled) {
			t.Fatal("the socket did not cancel the enrollment request")
		}
		if displaced != "" {
			prior := read()
			b := supervise.StoredClaim(prior)
			b.Session += "-next"
			if _, err := store.PutClaim(supervise.WithClaimTransition(ctx, prior), b); err != nil {
				t.Fatal(err)
			}
			answer()
			if err := testwait.Receive(t, "answer after displacement", done); !errors.Is(err, runtime.ErrHarnessUnconfirmed) {
				t.Fatal("the deliberate interruption did not retain the journal", err)
			}
			row, found, err := store.ReadClaim(ctx, token)
			if err != nil || !found || row.Session != b.Session || row.OwnerRevision == stored.OwnerRevision || row.Enrollment != nil ||
				row.PendingEnrollment == nil || *row.PendingEnrollment != pending.WithResult(broker.result) || len(broker.revocations()) != 0 {
				t.Fatal("the displaced attempt lost its durable disposition", err)
			}
			// Discard the machine and its volatile answer before reconciliation.
			cancel()
			sup.stop()
			m.Wait()
			deps := sup.deps
			deps.EnrollmentReceipt = recordReceipt
			root, stop := context.WithCancel(t.Context())
			restarted, err := supervise.NewMachine(root, deps, row)
			if err != nil {
				stop()
				t.Fatal(err)
			}
			if broker.lost {
				// A fresh hello cannot resolve a missing broker answer.
				if err := restarted.Handle(root, supervise.StreamHello{Claim: token, Generation: row.Generation,
					AgentSecrets: hello.AgentSecrets}); err != nil && !errors.Is(err, runtime.ErrHarnessUnconfirmed) {
					stop()
					t.Fatal(err)
				}
			}
			stop()
			restarted.Wait()
			settled, found, err := store.ReadClaim(t.Context(), token)
			if err != nil || !found || settled.Session != b.Session || settled.OwnerRevision != row.OwnerRevision ||
				settled.Enrollment != nil || (settled.PendingEnrollment != nil) != broker.lost || broker.calls != 1 {
				t.Fatal("restart changed the owner or replayed an uncertain request", err)
			}
			ids := broker.revocations()
			if created && (len(ids) != 1 || ids[0] != broker.result.ID) || !created && len(ids) != 0 {
				t.Fatal("restart compensated the wrong disposition")
			}
			return
		}
		answer()
		if err := testwait.Receive(t, "late result", done); err != nil {
			t.Fatal(err)
		}
		if err := m.Handle(ctx, hello); err != nil {
			t.Fatal(err)
		}
	} else {
		answer()
		ack(sh, done)
		closePeer(sh, hello)
		fresh, rebound := dial()
		if rebound.Permit == hello.Permit || !rebound.Permit.Current() {
			t.Fatal("reconnect did not get its own lifetime")
		}
		ack(fresh, handle(rebound))
	}
	row := read()
	if result != pending.WithResult(broker.result) || row.PendingEnrollment != nil || broker.calls != 1 {
		t.Fatal("lost the exact result or repeated an enrollment")
	}
	if disconnect {
		if row.Enrollment != nil || m.Published().Enrollment != nil {
			t.Fatal("a closed socket attached its result")
		}
	} else if row.Enrollment == nil || row.Enrollment.ID != broker.result.ID || row.Enrollment.Incarnation != loc.Incarnation {
		t.Fatal("the reconnected conversation lost its enrollment")
	}
	revoked := broker.revocations()
	if disconnect && created {
		if len(revoked) != 1 || revoked[0] != broker.result.ID {
			t.Fatal("the uncommitted creation was not compensated exactly once")
		}
	} else if len(revoked) != 0 {
		t.Fatal("revoked a reused or committed enrollment")
	}
}

func TestRestoredHelloFencedAtPublicationAndConsumption(t *testing.T) {
	for _, cut := range []string{"after-check", "after-queue", "after-map", "released", "current"} {
		t.Run(cut, func(t *testing.T) {
			project, _ := claim.ProjectToken("legion")
			token, _ := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
			store := &outboxClaimStore{}
			enroller := &recordingEnroller{}
			sup := newSupervisor(context.Background(), nil, "legion", "LEGION", t.TempDir(), quietLogger())
			rt := &restoredHarnessRuntime{Runtime: fake.NewRuntime()}
			writes := &uncertainHarnessStore{outboxClaimStore: store}
			sup.deps = supervise.Deps{
				Runtime: rt, Conns: fake.NewConns(), Store: writes, Specs: outboxSpecs{}, Clock: stillClock{}, Log: quietLogger(),
				Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
				Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
				PluginContract: api.DaemonAPIVersion(),
				Secrets:        enroller,
				RefreshGate:    supervise.NewRefreshGate(0),
			}
			t.Cleanup(sup.stop)
			stored := supervise.Claim{Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer,
				Generation: 1, State: supervise.StateLaunching, Session: "ses_impl", SessionFile: "/sessions/impl.jsonl", PluginContract: api.DaemonAPIVersion(),
				Handoff: &runtime.HarnessHandoff{Command: "prepared", Launcher: "owner"}}
			loc := runtime.Locator{Claim: token, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation("current", 1),
				Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "test", Container: runtime.IssuePodContainer, PodUID: "current", Generation: 1}}
			bootToken := t.Name()
			stored.Handoff.Target = loc
			stored.Handoff.Commitment = supervise.HarnessCommitment(*stored.Handoff, bootToken)
			claims := []supervise.Claim{stored}

			unfinished, err := sup.restore(context.Background(), claims)
			if err != nil {
				t.Fatalf("restore: %v", err)
			}

			if len(unfinished) != 1 || unfinished[0] != token {
				t.Fatalf("the unfinished launches = %v, want %s", unfinished, token)
			}
			m, _ := sup.Machine(token)
			tokens := api.NewBootTokens(restoredBootLookup{rows: store, token: token})
			tokens.Serving = sup.servingBoot
			tokens.Watch = sup.watchHarness
			resolve := sup.helloResolver(tokens, time.Second)
			close(sup.restored)
			connection, revoke := context.WithCancel(t.Context())
			defer revoke()
			rt.live, rt.connected = true, connection
			released := make(chan struct{})
			bind := func(ctx context.Context, raw string, owner claim.Token, generation uint64, disconnect func()) (func() bool, func(), *runtime.HelloPermit) {
				check, release, permit := tokens.BindHello(ctx, raw, owner, generation, disconnect)
				return func() bool {
						ok := check()
						if ok && cut == "after-check" {
							revoke()
						}
						return ok
					}, func() {
						release()
						close(released)
					}, permit
			}
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			listener, err := stream.Listen(ctx, "unix://"+filepath.Join(shortTempDir(t), "worker-stream.sock"),
				resolve, stream.Options{RPCTimeout: time.Second, BindHello: bind, Log: quietLogger()})
			if err != nil {
				t.Fatal(err)
			}
			if cut == "after-check" {
				conn, err := net.Dial("unix", strings.TrimPrefix(listener.Addr(), "unix://"))
				if err != nil {
					t.Fatalf("dial the worker stream: %v", err)
				}
				t.Cleanup(func() { conn.Close() })
				first := &shim{t: t, conn: conn, lines: bufio.NewReader(conn), writer: shimwire.NewWriter(conn)}
				first.send(shimwire.Hello2{BootToken: bootToken})
				if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
					t.Fatal(err)
				}
				var b [1]byte
				if n, err := first.lines.Read(b[:]); n != 0 || !errors.Is(err, io.EOF) {
					t.Fatal("displaced peer received data or did not close at the handshake")
				}
				testwait.Receive(t, "rejected socket released", released)
				listener.Pass()
				mark, ok := testwait.Receive(t, "publication barrier", listener.Events()).(stream.Passed)
				if !ok || connection.Err() == nil {
					t.Fatal("a revoked Hello was queued after the second check")
				}
				close(mark.Done)
				return
			}
			dialShim(t, listener.Addr(), bootToken)
			hello, ok := testwait.Receive(t, "live handshake", listener.Events()).(stream.Hello)
			if !ok || hello.Permit == nil || !hello.Permit.Current() || hello.AgentSecrets != nil || hello.TurnEnds {
				t.Fatal("missing live socket observation")
			}
			hello.AgentSecrets = &stream.AgentSecretsIdentity{Thumbprint: "test-key", PodToken: t.Name()}
			if cut == "after-queue" {
				revoke()
			}
			mapped, err := superviseEvent(hello)
			if err != nil || mapped.(supervise.StreamHello).Permit != hello.Permit {
				t.Fatal("observation lost during conversion")
			}
			switch cut {
			case "after-map":
				revoke()
			case "released":
				cancel()
				testwait.Receive(t, "bound socket released", released)
			}
			if err := m.Handle(t.Context(), mapped); err != nil {
				t.Fatal(err)
			}
			if (m.Published().State == supervise.StateShimConnected) != (cut == "current") {
				t.Fatal("Hello consumption did not follow the original socket observation")
			}
		})
	}
}

func TestStartupHandoffSurvivesReleaseAndAuthenticatesRedial(t *testing.T) {
	t.Parallel()
	project, _ := claim.ProjectToken("legion")
	token, _ := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	store := &outboxClaimStore{}
	enroller := &recordingEnroller{}
	sup := newSupervisor(context.Background(), nil, "legion", "LEGION", t.TempDir(), quietLogger())
	rt := &restoredHarnessRuntime{Runtime: fake.NewRuntime()}
	writes := &uncertainHarnessStore{outboxClaimStore: store}
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: fake.NewConns(), Store: writes, Specs: outboxSpecs{}, Clock: stillClock{}, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		Secrets:        enroller,
		RefreshGate:    supervise.NewRefreshGate(0),
	}
	t.Cleanup(sup.stop)
	stored := supervise.Claim{Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateLaunching, Session: "ses_impl", SessionFile: "/sessions/impl.jsonl", PluginContract: api.DaemonAPIVersion(),
		Handoff: &runtime.HarnessHandoff{Command: "prepared", Launcher: "owner"}}
	loc := runtime.Locator{Claim: token, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation("current", 1),
		Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "test", Container: runtime.IssuePodContainer, PodUID: "current", Generation: 1}}
	bootToken := t.Name()
	stored.Handoff.Target = loc
	stored.Handoff.Commitment = supervise.HarnessCommitment(*stored.Handoff, bootToken)
	claims := []supervise.Claim{stored}

	unfinished, err := sup.restore(context.Background(), claims)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}

	if len(unfinished) != 1 || unfinished[0] != token {
		t.Fatalf("the unfinished launches = %v, want %s", unfinished, token)
	}
	m, _ := sup.Machine(token)
	known := knownClaims(claims, nil)
	if len(known) != 1 || known[0].Locator == nil || known[0].Locator.Incarnation != loc.Incarnation {
		t.Fatal("pending generation omitted from orphan sweep")
	}
	s := &supervision{log: quietLogger(), supervisor: sup, refreshGate: supervise.NewRefreshGate(0)}
	if refused := s.launchUnfinished(t.Context(), waitingLaunches(unfinished)); len(refused) != 1 {
		t.Fatal("lost pending ownership while publisher unavailable")
	}
	tokens := api.NewBootTokens(restoredBootLookup{rows: store, token: token})
	tokens.Serving = sup.servingBoot
	tokens.Watch = sup.watchHarness
	resolve := sup.helloResolver(tokens, time.Second)
	if _, _, _, ok, _ := resolve(bootToken); ok {
		t.Fatal("authorized before restoration")
	}
	close(sup.restored)
	if _, _, _, ok, _ := resolve(bootToken); ok || m.Published().Handoff == nil {
		t.Fatal("authorized without the launcher")
	}
	rt.live, writes.uncertain = true, true
	if _, _, _, ok, err := resolve(bootToken); ok || !errors.Is(err, pg.ErrCommitOutcomeUnknown) || m.Published().Handoff == nil {
		t.Fatal("ambiguous write authorized a pending launch")
	}
	if _, known, err := tokens.Resolve(t.Context(), bootToken); known || err != nil {
		t.Fatal("stored but unconfirmed boot became a service credential")
	}
	writes.uncertain = false
	writes.afterCommit = func() { t.Fatal("redial repeated a committed promotion") }
	store.mu.Lock()
	committed := store.claims[token]
	other := committed
	wrong := *committed.BoundHarness
	wrong.Credential[0] ^= 1
	other.BoundHarness = &wrong
	store.claims[token] = other
	store.mu.Unlock()
	if _, _, _, known, _ := resolve(bootToken); known || m.Published().Handoff == nil {
		t.Fatal("another launcher was substituted during readback")
	}
	store.mu.Lock()
	store.claims[token] = committed
	store.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	listener, err := stream.Listen(ctx, "unix://"+filepath.Join(shortTempDir(t), "worker-stream.sock"),
		resolve, stream.Options{RPCTimeout: time.Second, BindHello: tokens.BindHello, Log: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	dialShim(t, listener.Addr(), bootToken)
	event, ok := testwait.Receive(t, "restored handshake", listener.Events()).(stream.Hello)
	if !ok || event.Permit == nil || !event.Permit.Current() || event != (stream.Hello{Claim: token, Generation: 1, AgentSecrets: nil, TurnEnds: false, Permit: event.Permit}) {
		t.Fatal("unexpected restored stream")
	}
	c := m.Published()
	if c.Locator == nil || c.Locator.Incarnation != loc.Incarnation || c.Handoff != nil ||
		!bytes.Equal(c.BootTokenHash, supervise.HashBootToken(bootToken)) || c.Generation != 1 ||
		len(rt.CallsOf("Resume")) != 0 || len(rt.CallsOf("Spawn")) != 0 {
		t.Fatal("startup started another worker or lost ownership")
	}
}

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
			if c := m.Claim(); c.State != supervise.StateLaunching || c.Locator != nil || len(c.CapabilityHash) != 0 || c.Enrollment != nil {
				t.Fatalf("restored %+v, want launching with no process, capability or enrollment", c)
			}
			store.mu.Lock()
			written := store.claims[token]
			store.mu.Unlock()
			if written.State != supervise.StateLaunching || len(written.CapabilityHash) != 0 || written.Enrollment != nil {
				t.Fatalf("the store holds %+v, want launching with no capability or enrollment", written)
			}
			if claims[0].State != supervise.StateLaunching || len(claims[0].CapabilityHash) != 0 || claims[0].Enrollment != nil {
				t.Fatalf("the boot's claims hold %+v, want launching with no capability or enrollment for its later passes", claims[0])
			}

			testwait.Eventually(t, "the stale enrollment to be revoked", func() bool {
				return slices.Equal(enroller.revocations(), []string{enrollment.ID})
			})
			if got := logs.String(); !strings.Contains(got, "restoring a launch the previous daemon did not finish as launching") ||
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

type recordingEnroller struct {
	mu      sync.Mutex
	revoked []string
}

func (*recordingEnroller) Enroll(context.Context, supervise.PodEnrollment) (supervise.EnrollmentResult, error) {
	return supervise.EnrollmentResult{}, errors.New("unexpected enrollment")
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
	}
	t.Cleanup(sup.stop)
	return &issueRig{t: t, ctx: ctx, sup: sup, rt: rt, conns: conns, project: project}
}

func (r *issueRig) ready(role claim.Role, conn runtime.Conn) (claim.Token, *supervise.Machine) {
	r.t.Helper()
	return r.readyOn("LEGION-209", role, conn)
}

func (r *issueRig) readyOn(issue string, role claim.Role, conn runtime.Conn) (claim.Token, *supervise.Machine) {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatalf("the token of %s: %v", role, err)
	}
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: token, Project: r.project, Tree: "LEGION-208",
		Issue: issue, Role: role, State: supervise.StateQueued})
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

func (r *issueRig) sayReady(token claim.Token, m *supervise.Machine) {
	r.t.Helper()
	c := m.Claim()
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: token, Generation: c.Generation, Session: "ses-" + string(c.Role),
			SessionFile: "/sessions/" + string(c.Role) + ".jsonl", PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: token, Generation: c.Generation, Session: "ses-" + string(c.Role)},
	} {
		if err := m.Handle(r.ctx, ev); err != nil {
			r.t.Fatalf("handle %T for %s at launch %d: %v", ev, token, c.Generation, err)
		}
	}
}

type gatedPrompt struct {
	*fake.Conn
	entered chan string
	release chan struct{}
}

func newGatedPrompt() *gatedPrompt {
	return &gatedPrompt{Conn: fake.NewConn(), entered: make(chan string, 4), release: make(chan struct{})}
}

func (g *gatedPrompt) Prompt(ctx context.Context, send runtime.Send, message string) error {
	g.entered <- send.Delivery
	select {
	case <-g.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return g.Conn.Prompt(ctx, send, message)
}

func (r *issueRig) requireNoRuntimeCall(before []string, send string) {
	r.t.Helper()
	if after := r.rt.Methods(); !slices.Equal(after, before) {
		r.t.Fatalf("the runtime's calls went from %v to %v with %s, want none added: a send changes no working copy", before, after, send)
	}
}

var copiesOfIssue209 = []struct {
	name   string
	branch string
}{
	{name: "the copy the implementer works"},
	{name: "another task's copy", branch: "legion/LEGION-209.b"},
}

func TestAPhaseTaskGoesAtOnceWhileAnotherClaimOfItsIssueIsInATurn(t *testing.T) {
	t.Parallel()
	for _, tc := range copiesOfIssue209 {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIssueRig(t)
			implementer, writing := rig.ready(claim.RoleImplementer, fake.NewConn())
			testerConn := fake.NewConn()
			tester, waiting := rig.ready(claim.RoleTester, testerConn)

			for _, ev := range []supervise.Event{
				supervise.RequestDeliver{Claim: implementer, Task: "implement the plan", ID: "outbox:1", Phase: phase.Implementing, Generation: 1},
				supervise.StreamTurnStart{Claim: implementer},
			} {
				if err := writing.Handle(rig.ctx, ev); err != nil {
					t.Fatalf("handle %T for the implementer: %v", ev, err)
				}
			}
			testwait.Returns(t, "the implementer's machine's decisions in flight to end", writing.Wait)
			if view := writing.View(); view.State != supervise.StateWorking {
				t.Fatalf("the implementer is %s once its turn started, want working", view.State)
			}
			before := rig.rt.Methods()

			if err := waiting.Handle(rig.ctx, supervise.RequestDeliver{Claim: tester, Task: "test the branch", ID: "outbox:2",
				Phase: phase.Testing, Generation: 1, Branch: tc.branch}); err != nil {
				t.Fatalf("deliver the tester's task: %v", err)
			}
			testwait.Returns(t, "the tester's machine's decisions in flight to end", waiting.Wait)

			if prompts := testerConn.Prompts(); len(prompts) != 1 || prompts[0].Message != "test the branch" {
				t.Fatalf("the tester was prompted %+v while the implementer's turn was open, want its own task at once, once", prompts)
			}
			rig.requireNoRuntimeCall(before, "the tester's send")

			rig.sup.post(implementer, supervise.StreamTurnEnd{Claim: implementer})
			testwait.Eventually(t, "the implementer's turn to end", func() bool {
				return writing.View().State != supervise.StateWorking
			})
			testwait.Returns(t, "the tester's machine's decisions in flight to end", waiting.Wait)
			if prompts := testerConn.Prompts(); len(prompts) != 1 {
				t.Fatalf("the tester was prompted %+v once the implementer's turn ended, want its one task alone", prompts)
			}
		})
	}
}

func TestAPhaseTaskGoesAtOnceWhileAnotherClaimOfItsIssueSends(t *testing.T) {
	t.Parallel()
	for _, tc := range copiesOfIssue209 {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIssueRig(t)
			rig.sup.deps.Timeouts.RPC = time.Minute
			gated := newGatedPrompt()
			implementer, writing := rig.ready(claim.RoleImplementer, gated)
			testerConn := fake.NewConn()
			tester, waiting := rig.ready(claim.RoleTester, testerConn)

			if err := writing.Handle(rig.ctx, supervise.RequestDeliver{Claim: implementer, Task: "implement the plan", ID: "outbox:1",
				Phase: phase.Implementing, Generation: 1}); err != nil {
				t.Fatalf("deliver the implementer's task: %v", err)
			}
			testwait.Receive(t, "the implementer's send to reach its prompt", gated.entered)
			before := rig.rt.Methods()

			if err := waiting.Handle(rig.ctx, supervise.RequestDeliver{Claim: tester, Task: "test the branch", ID: "outbox:2",
				Phase: phase.Testing, Generation: 1, Branch: tc.branch}); err != nil {
				t.Fatalf("deliver the tester's task: %v", err)
			}
			testwait.Returns(t, "the tester's machine's decisions in flight to end", waiting.Wait)

			if prompts := testerConn.Prompts(); len(prompts) != 1 || prompts[0].Message != "test the branch" {
				t.Fatalf("the tester was prompted %+v while the implementer's send was in flight, want its own task at once, once", prompts)
			}
			rig.requireNoRuntimeCall(before, "the tester's send")

			close(gated.release)
			testwait.Returns(t, "the implementer's machine's decisions in flight to end", writing.Wait)
			if prompts := gated.Prompts(); len(prompts) != 1 || prompts[0].Message != "implement the plan" {
				t.Fatalf("the implementer was prompted %+v, want its own task once", prompts)
			}
		})
	}
}

func TestAPlannerPhaseTaskGoesAtOnceWhileTheArchitectSends(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	rig.sup.deps.Timeouts.RPC = time.Minute
	gated := newGatedPrompt()
	architect, overseeing := rig.ready(claim.RoleArchitect, gated)
	plannerConn := fake.NewConn()
	planner, planning := rig.ready(claim.RolePlanner, plannerConn)

	if err := overseeing.Handle(rig.ctx, supervise.RequestDeliver{Claim: architect, Task: "check on the issue", ID: "outbox:1"}); err != nil {
		t.Fatalf("deliver the architect's task: %v", err)
	}
	testwait.Receive(t, "the architect's send to reach its prompt", gated.entered)
	before := rig.rt.Methods()

	if err := planning.Handle(rig.ctx, supervise.RequestDeliver{Claim: planner, Task: "write the plan", ID: "outbox:2",
		Phase: phase.Planning, Generation: 1}); err != nil {
		t.Fatalf("deliver the planner's task: %v", err)
	}
	testwait.Returns(t, "the planner's machine's decisions in flight to end", planning.Wait)

	if prompts := plannerConn.Prompts(); len(prompts) != 1 || prompts[0].Message != "write the plan" {
		t.Fatalf("the planner was prompted %+v while the architect's send was in flight, want its own task at once, once", prompts)
	}
	rig.requireNoRuntimeCall(before, "the planner's send")

	close(gated.release)
	testwait.Returns(t, "the architect's machine's decisions in flight to end", overseeing.Wait)
	if prompts := gated.Prompts(); len(prompts) != 1 || prompts[0].Message != "check on the issue" {
		t.Fatalf("the architect was prompted %+v, want its own task once", prompts)
	}
}

func TestAPlannerPhaseTaskGoesAtOnceWhileTheArchitectIsInATurn(t *testing.T) {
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
	testwait.Returns(t, "the architect's machine's decisions in flight to end", overseeing.Wait)
	if view := overseeing.View(); view.State != supervise.StateWorking {
		t.Fatalf("the architect is %s once its turn started, want working", view.State)
	}
	before := rig.rt.Methods()

	if err := planning.Handle(rig.ctx, supervise.RequestDeliver{Claim: planner, Task: "write the plan", ID: "outbox:2",
		Phase: phase.Planning, Generation: 1}); err != nil {
		t.Fatalf("deliver the planner's task: %v", err)
	}
	testwait.Returns(t, "the planner's machine's decisions in flight to end", planning.Wait)

	if prompts := plannerConn.Prompts(); len(prompts) != 1 || prompts[0].Message != "write the plan" {
		t.Fatalf("the planner was prompted %+v while the architect's turn was open, want its own task at once, once", prompts)
	}
	rig.requireNoRuntimeCall(before, "the planner's send")
	if view := overseeing.View(); view.State != supervise.StateWorking {
		t.Fatalf("the architect is %s after the planner's send, want its turn still open", view.State)
	}
}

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
			Issue: "LEGION-208", Role: role, State: supervise.StateQueued})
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

func TestSupervisedReadersRaceWithNoAdd(t *testing.T) {
	t.Parallel()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	create := func(i int) *supervise.Machine {
		issue := fmt.Sprintf("LEGION-%d", 300+i)
		token := mustClaimToken(t, issue, claim.RoleImplementer)
		machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue,
			Role: claim.RoleImplementer, State: supervise.StateQueued})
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
