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
	retirementMark int64
}

func (s *relaunchingStore) ClaimByBootTokenHash(_ context.Context, hash []byte) (supervise.Claim, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if bytes.Equal(hash, s.currentHash) {
		return s.current, true, nil
	}
	return supervise.Claim{}, false, nil
}

func (s *relaunchingStore) StampStop(context.Context, claim.Token, int64) (bool, error) {
	return false, nil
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

func (s *relaunchingStore) NextRetirementMark(context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.retirementMark++
	return s.retirementMark, nil
}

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
		first  func(ctx context.Context, recording supervise.Store, c supervise.Claim) error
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
			Tasks:          supervisorTasks(sup),
			Limits:         supervise.Limits{LaunchFailures: 2},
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
	if restored, _ := next.Machine(token); restored.Claim().State != supervise.StateLaunchUncertain || restored.Claim().Locator != nil {
		t.Fatalf("the next boot restored %+v, want launch_uncertain with no process", restored.Claim())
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
				Tasks:          supervisorTasks(sup),
				Limits:         supervise.Limits{LaunchFailures: 2},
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

func TestRestoreReadsTheRoleHoldersOfTwoPendingTasksAtOnceAndSupervisesNeitherBeforeItsAnswer(t *testing.T) {
	t.Parallel()
	const readBound = 10 * time.Second
	architect := mustClaimToken(t, "LEGION-208", claim.RoleArchitect)
	implementer := mustClaimToken(t, "LEGION-209", claim.RoleImplementer)
	claims := []supervise.Claim{
		{Token: architect, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleArchitect, Generation: 1,
			State: supervise.StateReady, Session: "ses-architect", SessionFile: "/sessions/architect.jsonl",
			Locator: &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: architect, Incarnation: "4242:1", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}},
			Pending: &supervise.Delivery{ID: "row-architect", Task: "design the plan", Role: claim.RoleArchitect, Generation: 1}},
		{Token: implementer, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleImplementer, Generation: 1,
			State: supervise.StateReady, Session: "ses-implementer", SessionFile: "/sessions/implementer.jsonl",
			Locator: &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: implementer, Incarnation: "4243:1", Tmux: &runtime.TmuxLocator{Window: "@2", Pane: "%2"}},
			Pending: &supervise.Delivery{ID: "row-implementer", Task: "implement the plan", Role: claim.RoleImplementer, Generation: 1}},
	}
	holders := map[string]string{string(architect): "ses-architect", string(implementer): "ses-implementer"}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	entered := make(chan claim.Token, len(claims))
	release := make(chan struct{})
	sup.deps.CurrentRoleGrant = func(_ context.Context, role string) (string, uint64, error) {
		entered <- claim.Token(role)
		<-release
		return holders[role], 1, nil
	}
	var releasing sync.Once
	releaseReads := func() { releasing.Do(func() { close(release) }) }
	var unfinished []claim.Token
	var restoreErr error
	restored := make(chan struct{})
	go func() {
		defer close(restored)
		unfinished, restoreErr = sup.restore(context.Background(), claims)
	}()
	defer func() {
		releaseReads()
		select {
		case <-restored:
		case <-time.After(readBound):
			t.Errorf("restore did not return within %s of the test releasing the held role reads", readBound)
		}
	}()

	first := testwait.ReceiveWithin(t, readBound, "the first restored claim's role read at the listener",
		"restore asks the listener which session holds the role of each restored claim with a pending task", entered)
	var second claim.Token
	select {
	case second = <-entered:
	case <-time.After(readBound):
		t.Fatalf("no second role read reached the listener within %s while %s's read was held there, want the other restored claim's read to start before the first answers", readBound, first)
	}
	if got := []claim.Token{first, second}; !slices.Contains(got, architect) || !slices.Contains(got, implementer) {
		t.Fatalf("the held role reads were of %s and %s, want one of %s and one of %s", first, second, architect, implementer)
	}
	for _, token := range []claim.Token{architect, implementer} {
		if _, found := sup.Machine(token); found {
			t.Fatalf("restore supervises %s while its role read is held at the listener, want it fenced until that read answers", token)
		}
	}

	releaseReads()
	testwait.ReceiveWithin(t, readBound, "restore's return", "the listener answered both held role reads", restored)
	if restoreErr != nil || len(unfinished) != 0 {
		t.Fatalf("restore = %v, %v; want no unfinished launch and no error", unfinished, restoreErr)
	}
	var machines []*supervise.Machine
	for _, want := range []struct {
		token             claim.Token
		session, delivery string
	}{{architect, "ses-architect", "row-architect"}, {implementer, "ses-implementer", "row-implementer"}} {
		m, found := sup.Machine(want.token)
		if !found {
			t.Fatalf("after both role reads answered, restore supervises no %s, want its restored machine", want.token)
		}
		if c := m.Claim(); c.Session != want.session || c.Pending == nil || c.Pending.ID != want.delivery {
			t.Fatalf("the restored %s holds session %q and pending task %+v, want session %s with delivery %s", want.token, c.Session, c.Pending, want.session, want.delivery)
		}
		machines = append(machines, m)
	}
	if got := sup.supervised(); !slices.Equal(got, machines) {
		order := make([]claim.Token, 0, len(got))
		for _, m := range got {
			order = append(order, m.View().Token)
		}
		t.Fatalf("restore supervises %v, want %s then %s, in the order the boot read them", order, architect, implementer)
	}
}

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
		Tasks:          supervisorTasks(sup),
		Limits:         supervise.Limits{LaunchFailures: 2},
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

func (r *issueRig) sent(token claim.Token) []rigTask { return tasksOf(r.sup).to(token) }

func (r *issueRig) take(token claim.Token, m *supervise.Machine, delivery string) {
	r.t.Helper()
	event := tasksOf(r.sup).eventOf(delivery)
	if event == "" {
		r.t.Fatalf("no message was stored for %s's task %s; it was published %+v", token, delivery, r.sent(token))
	}
	for _, ev := range []supervise.Event{
		supervise.StreamCardTaken{Claim: token, EventID: event},
		supervise.StreamTurnStart{Claim: token},
		workedAnswered(token, m.Claim().Generation),
	} {
		if err := m.Handle(r.ctx, ev); err != nil {
			r.t.Fatalf("handle %T for %s's take of %s: %v", ev, token, delivery, err)
		}
	}
}

// A publish in flight or a turn in another claim cannot hold a phase task, even when the
// roles share a working copy. The send must not ask the runtime to change it.
func TestAPhaseTaskGoesAtOnceBesideAnotherClaimsTurnOrSend(t *testing.T) {
	t.Parallel()
	for _, pair := range []struct {
		first     claim.Role
		recipient claim.Role
		phase     phase.Phase
		task      string
	}{
		{claim.RoleImplementer, claim.RoleTester, phase.Testing, "test the branch"},
		{claim.RoleArchitect, claim.RoleTester, phase.Testing, "test the branch"},
		{claim.RoleArchitect, claim.RolePlanner, phase.Planning, "plan the change"},
	} {
		for _, inTurn := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s-to-%s/inTurn=%t", pair.first, pair.recipient, inTurn), func(t *testing.T) {
				t.Parallel()
				rig := newIssueRig(t)
				first, running := rig.ready(pair.first, fake.NewConn())
				recipient, waiting := rig.ready(pair.recipient, fake.NewConn())
				gate := tasksOf(rig.sup).holdPublishesTo(first)
				release := sync.OnceFunc(func() { close(gate.release) })
				t.Cleanup(release)

				if err := running.Handle(rig.ctx, supervise.RequestDeliver{Claim: first, Task: "first task", ID: "outbox:1"}); err != nil {
					t.Fatalf("deliver the first task: %v", err)
				}
				testwait.Receive(t, "the first publish to reach the listener", gate.entered)
				if inTurn {
					release()
					testwait.Returns(t, "the first claim's machine's decisions in flight to end", running.Wait)
					rig.take(first, running, "outbox:1")
				}
				before := rig.rt.Methods()

				if err := waiting.Handle(rig.ctx, supervise.RequestDeliver{Claim: recipient, Task: pair.task, ID: "outbox:2",
					Phase: pair.phase, Generation: 1}); err != nil {
					t.Fatalf("deliver the %s's task: %v", pair.recipient, err)
				}
				testwait.Returns(t, "the receiving claim's decisions in flight to end", waiting.Wait)
				if sent := rig.sent(recipient); len(sent) != 1 || sent[0].Message != pair.task {
					t.Fatalf("the %s was published %+v, want its task once without waiting", pair.recipient, sent)
				}
				if after := rig.rt.Methods(); !slices.Equal(before, after) {
					t.Fatalf("the %s's publish asked the runtime %v, want no calls", pair.recipient, after[len(before):])
				}
				if inTurn && running.View().State != supervise.StateWorking {
					t.Fatal("the first claim's turn should still be open")
				}
				release()
				testwait.Returns(t, "the first claim's machine's decisions in flight to end", running.Wait)
			})
		}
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
