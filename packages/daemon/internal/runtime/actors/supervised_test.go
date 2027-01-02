package actors

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/supervise/supervisetest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	supervisedSession     = "ses_tester"
	supervisedSessionFile = "/state/sessions/tester.jsonl"
)

// A dead agent's next generation starts only once PID 1 reports that the old process exited, and
// the live supervisor starts it: the test sends no start of its own. While PID 1 holds the report,
// the runtime's observations and the probe that the closed stream asks for find the agent alive,
// and the supervisor sends its launcher nothing. At the report the supervisor starts the next
// generation in the agent's own session and stops none. The controls are a supervisor that takes
// each observation of a gone process as alive, which starts nothing after the report, and a
// supervisor that starts the agent again when its stream closes, which starts it during the hold.
func TestTheSupervisorStartsADeadAgentAgainOnlyAtPIDOnesExitReport(t *testing.T) {
	g, _, _ := newRecoveryRig(t)
	s := newSupervised(t, g, testIssue, claim.RoleTester)
	s.ready()
	generation := s.m.Claim().Generation
	g.mu.Lock()
	kill, from := g.kills[s.token], len(g.commands[s.token])
	g.mu.Unlock()
	if kill == nil {
		t.Fatalf("the rig holds no role launcher of %s", s.token)
	}
	report := make(chan struct{})
	kill(report)
	s.handle(supervise.StreamClosed{Claim: s.token})
	alive := s.seen(runtime.Alive)
	untilTrue(t, "five observations of the agent while PID 1 holds its exit report", func() bool {
		return s.seen(runtime.Alive) >= alive+5
	})
	if frames := s.sent(from); len(frames) != 0 {
		t.Fatalf("the supervisor sent the launcher of the dead agent %+v before PID 1 reported its exit", frames)
	}
	if c := s.m.Claim(); c.Generation != generation || c.State != supervise.StateReady {
		t.Fatalf("while PID 1 holds the exit report the claim is %s at generation %d, want %s at %d",
			c.State, c.Generation, supervise.StateReady, generation)
	}
	close(report)
	start := s.nextStart(from)
	if start.Generation <= generation {
		t.Fatalf("the supervisor started generation %d, want one after %d", start.Generation, generation)
	}
	s.resumesItsSession(start)
	for _, frame := range s.sent(from) {
		if _, stop := frame.(shimwire.LauncherStop); stop {
			t.Fatalf("the supervisor's start stopped a generation after PID 1 reported its exit: %+v", s.sent(from))
		}
	}
	s.m.Wait()
	if c := s.m.Claim(); c.Generation != start.Generation {
		t.Fatalf("the claim is at generation %d, and the launcher was told to start %d", c.Generation, start.Generation)
	}
}

// The role of an actor that started cold starts again under the live supervisor, in its own session
// and on the actor's new boot, and the test sends no start of its own: the runtime reports the role
// of the earlier boot gone, and the supervisor resumes the agent's recorded session. The control is
// a supervisor that takes each observation of a gone process as alive: it starts nothing, and the
// test fails waiting for the start.
func TestTheSupervisorStartsTheRoleOfAColdStartedActorAgainInItsSession(t *testing.T) {
	g, owners, proof := newRecoveryRig(t)
	proof.confirm(StopCompute)
	s := newSupervised(t, g, testIssue, claim.RoleTester)
	s.ready()
	generation := s.m.Claim().Generation
	actor := g.owner(testIssue)
	boot := owners.recoveryOf(actor.UID).Worker.Boot
	untilBoots(t, g, 1)
	g.mu.Lock()
	from := len(g.commands[s.token])
	g.mu.Unlock()
	crashAt(t, g, actor)
	g.mu.Lock()
	g.launched[actor.UID] = false
	g.mu.Unlock()
	calls := len(g.callLog())
	if err := g.r.ActorCrashed(g.ctx, actor.UID, "the activation crashed", time.Now()); err != nil {
		t.Fatal(err)
	}
	start := s.nextStart(from)
	cold := owners.recoveryOf(actor.UID).Worker
	if cold.Boot == "" || cold.Boot == boot {
		t.Fatalf("the supervisor's start came with the worker %+v, want the boot of a cold start after %s", cold, boot)
	}
	if got := lifecycleCalls(g, calls); !slices.Contains(got, "RevertActor") || !slices.Contains(got, "ResumeActor") {
		t.Fatalf("the recovery called %q, want a cold start", got)
	}
	if start.Generation <= generation {
		t.Fatalf("the supervisor started generation %d, want one after %d", start.Generation, generation)
	}
	s.resumesItsSession(start)
	s.m.Wait()
	loc := s.m.Claim().Locator
	if loc == nil || loc.Actor == nil || loc.Actor.Boot != cold.Boot || loc.Actor.RoleGeneration != start.Generation {
		t.Fatalf("after the supervisor's start the claim's locator is %+v, want generation %d on the boot %s", loc, start.Generation, cold.Boot)
	}
	untilBoots(t, g, 2)
	noReads(t, g, actor, "the cold start and the supervisor's start of its role")
}

// supervised runs one claim of the actor runtime under a live supervise.Machine, as the daemon's
// supervisor does: each of the runtime's Observe reports of the claim reaches the machine. The test
// plays only the agent's side (its stream's hello, its registration, its ready and the end of its
// stream) and never starts a process itself.
type supervised struct {
	t     *testing.T
	g     *rig
	m     *supervise.Machine
	conns *fake.Conns
	token claim.Token
	mu    sync.Mutex
	kinds map[runtime.ObservationKind]int
	log   *lockedLog
}

func newSupervised(t *testing.T, g *rig, issue string, role claim.Role) *supervised {
	t.Helper()
	spec := g.spec(issue, role, 1)
	c := supervise.Claim{Token: spec.Claim, Project: spec.Project, Tree: spec.Tree, Issue: spec.Issue, Role: spec.Role, State: supervise.StateQueued}
	s := &supervised{t: t, g: g, conns: fake.NewConns(), token: spec.Claim, kinds: map[runtime.ObservationKind]int{}, log: &lockedLog{}}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the supervisor's log:\n%s", s.log.String())
		}
	})
	m, err := supervise.NewMachine(g.ctx, supervise.Deps{
		Runtime: g.r, Conns: s.conns, Store: &supervisedStore{claim: c}, Specs: supervisedSpecs{spec: spec},
		Clock: supervise.RealClock{}, Log: slog.New(slog.NewTextHandler(s.log, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 1, PromptRetires: 1},
		Timeouts: supervise.Timeouts{Boot: time.Minute, RegistrationIntervals: 1, RPC: 10 * time.Second, Probe: time.Minute,
			Stop: 10 * time.Second, LaunchBackoff: 10 * time.Millisecond},
		PluginContract: 24, RefreshGate: supervise.NewRefreshGate(0),
	}, c)
	if err != nil {
		t.Fatalf("new machine: %v", err)
	}
	s.m = m
	observed, err := g.r.Observe(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for obs := range observed {
			if obs.Locator.Claim != s.token {
				continue
			}
			s.mu.Lock()
			s.kinds[obs.Kind]++
			s.mu.Unlock()
			if err := m.Handle(g.ctx, supervise.RuntimeObservation{Observation: obs}); err != nil && g.ctx.Err() == nil {
				s.log.note("the observation %s of %s: %v", obs.Kind, obs.Locator.Claim, err)
			}
		}
	}()
	return s
}

// handle runs one event of the agent's side on the machine and waits for its decisions to end.
func (s *supervised) handle(ev supervise.Event) {
	s.t.Helper()
	if err := s.m.Handle(s.g.ctx, ev); err != nil {
		s.t.Fatalf("handle %T: %v", ev, err)
	}
	s.m.Wait()
}

// ready starts the claim through the machine and plays its agent until the claim is ready.
func (s *supervised) ready() {
	s.t.Helper()
	s.handle(supervise.RequestSpawn{Claim: s.token})
	generation := s.m.Claim().Generation
	s.conns.Register(s.token, fake.NewConn())
	s.handle(supervise.StreamHello{Claim: s.token, Generation: generation, TurnEnds: true})
	s.handle(supervise.RequestRegister{Claim: s.token, Generation: generation, Session: supervisedSession,
		SessionFile: supervisedSessionFile, CapabilityHash: []byte("capability"), PluginContract: 24})
	s.handle(supervise.RequestReady{Claim: s.token, Generation: generation, Session: supervisedSession})
	if c := s.m.Claim(); c.State != supervise.StateReady || c.Locator == nil {
		s.t.Fatalf("the supervised claim is %s with the locator %+v, want it ready", c.State, c.Locator)
	}
}

// seen counts the runtime's observations of the claim that reached the machine, of one kind.
func (s *supervised) seen(kind runtime.ObservationKind) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.kinds[kind]
}

// sent is what the role's launchers were sent for the claim after the first from frames.
func (s *supervised) sent(from int) []shimwire.Frame {
	s.g.mu.Lock()
	defer s.g.mu.Unlock()
	return slices.Clone(s.g.commands[s.token][from:])
}

// nextStart waits for the first start that the role's launchers were sent after the first from
// frames.
func (s *supervised) nextStart(from int) shimwire.LauncherStart {
	s.t.Helper()
	return testwait.Until(s.t, "the supervisor's start of the next generation of "+string(s.token), func() (shimwire.LauncherStart, bool) {
		for _, frame := range s.sent(from) {
			if start, ok := frame.(shimwire.LauncherStart); ok {
				return start, true
			}
		}
		return shimwire.LauncherStart{}, false
	}, testwait.Span(time.Minute))
}

// resumesItsSession fails the test unless the start resumes the session that the agent registered.
func (s *supervised) resumesItsSession(start shimwire.LauncherStart) {
	s.t.Helper()
	if start.ResumeFile != supervisedSessionFile || start.ResumeSessionID != supervisedSession {
		s.t.Fatalf("the supervisor's start resumes the file %q and the session %q, want the agent's own %s (%s)",
			start.ResumeFile, start.ResumeSessionID, supervisedSessionFile, supervisedSession)
	}
}

// lockedLog is the supervisor's log, which the machine's goroutines write.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) note(format string, args ...any) {
	_, _ = fmt.Fprintf(l, format+"\n", args...)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

type supervisedSpecs struct{ spec runtime.SpawnSpec }

func (s supervisedSpecs) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return s.spec, nil
}

// supervisedStore keeps the one claim row of a supervised claim, as the daemon's store does.
type supervisedStore struct {
	mu    sync.Mutex
	claim supervise.Claim
	supervisetest.Holds
	supervisetest.AnsweredMarks
}

func (s *supervisedStore) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	over, err := s.PutClaim(ctx, c)
	c.Over = over
	return c, err
}

func (*supervisedStore) CheckLaunch(context.Context, supervise.Claim) error { return nil }

func (*supervisedStore) HoldPodReplacement(context.Context, claim.Token, string, time.Time, supervise.PodReplacementHold) (bool, error) {
	return false, nil
}

func (*supervisedStore) ReleasePodReplacement(context.Context, claim.Token, supervise.PodReplacementHold) error {
	return nil
}

func (s *supervisedStore) PutClaim(_ context.Context, c supervise.Claim) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.Locator != nil {
		loc := *c.Locator
		c.Locator = &loc
	}
	s.claim = c
	return c.Over, nil
}

func (s *supervisedStore) ReleaseHolds(ctx context.Context, c supervise.Claim, holds []supervise.Hold) ([]supervise.Hold, bool, error) {
	return s.Holds.ReleaseWith(ctx, s.PutClaim, c, holds)
}

func (*supervisedStore) PutDelivery(context.Context, claim.Token, supervise.Delivery) error {
	return nil
}

func (s *supervisedStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, _ supervise.Delivery) (bool, error) {
	return s.PutClaim(ctx, c)
}

func (s *supervisedStore) RetireDelivery(ctx context.Context, c supervise.Claim, _ string) (bool, error) {
	return s.PutClaim(ctx, c)
}

func (*supervisedStore) MarkDeliveryRan(context.Context, claim.Token, string) error { return nil }

func (s *supervisedStore) PutClaimStep(_ context.Context, token claim.Token, step supervise.StepRecord) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.claim.Token != token {
		return false, nil
	}
	s.claim.Step = step
	return true, nil
}

func (s *supervisedStore) ReadClaim(_ context.Context, token claim.Token) (supervise.Claim, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.claim.Token != token {
		return supervise.Claim{}, false, nil
	}
	c := s.claim
	if c.Locator != nil {
		loc := *c.Locator
		c.Locator = &loc
	}
	return c, true, nil
}
