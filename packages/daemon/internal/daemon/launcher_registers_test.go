package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/cipher"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/credential"
	"github.com/cybermonklabs/legion/packages/daemon/internal/launcherconn"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/taskway"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const (
	openedPod    = "pod-uid-opened"
	openedKey    = "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs"
	conversation = "conversation-1"

	namedAtTheLaunch = "named-at-the-launch"
)

// namesHeldElsewhere answers that another claim holds each session name while taken is true, and it reads no claim
// while unread is true.
type namesHeldElsewhere struct {
	*outboxClaimStore
	taken, unread atomic.Bool
}

var (
	errStoreAway  = &pgconn.PgError{Severity: "FATAL", Code: "57P01", Message: "the store shuts down"}
	errRowRefused = &pgconn.PgError{Severity: "ERROR", Code: "23514", Message: "the row violates a check"}
)

func (s *namesHeldElsewhere) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	if s.unread.Load() {
		return supervise.Claim{}, false, errStoreAway
	}
	return s.outboxClaimStore.ReadClaim(ctx, token)
}

func (s *namesHeldElsewhere) HoldSessions(ctx context.Context, project string, token claim.Token, holds []supervise.Hold) ([]claim.Token, error) {
	if !s.taken.Load() {
		return s.outboxClaimStore.HoldSessions(ctx, project, token, holds)
	}
	holders := make([]claim.Token, len(holds))
	for i := range holders {
		holders[i] = "legion-LEGION-999-tester"
	}
	return holders, nil
}

// openedLauncher is the launcher of the rig's pod. It answers with the turn that the last state told, and with what
// conn holds for the pod.
type openedLauncher struct {
	agentProgramRuntime
	conn *fake.Conn
	turn *atomic.Value
}

func (l openedLauncher) AgentTurn(claim.Token, string, uint64) (string, bool) {
	turn, _ := l.turn.Load().(string)
	return turn, true
}

func (l openedLauncher) AgentEnrollment(ctx context.Context, _ claim.Token, _ string, _ uint64, enrollment string) error {
	return l.conn.AgentSecretsEnrollment(ctx, enrollment)
}

func (l openedLauncher) AgentPodToken(ctx context.Context, _ claim.Token, _ string, _ uint64) (string, error) {
	return l.conn.AgentSecretsToken(ctx)
}

// openedRig is a daemon whose launcher started an agent that has no plugin: nobody calls the daemon's API.
type openedRig struct {
	t       *testing.T
	sup     *supervisor
	machine *supervise.Machine
	clock   *waveClock
	broker  *expiringBroker
	names   *namesHeldElsewhere
	runs    *taskwayRuns
	token   claim.Token
	pod     string
	// conn is the connection on which the daemon would send an agent its task, and turn is the turn told last.
	conn *fake.Conn
	turn atomic.Value
	// named is the session that the daemon names at the launch. Only an agent that resumes a conversation has that one.
	named   string
	readied []claim.Token
	// task is true while the claim is the one of a task, as each worker's claim is.
	task atomic.Bool
	// unpublished is true while the store does not take who holds the issue's roles, which a ready stores first.
	unpublished atomic.Bool
	// opened and published count what follows a registration and a ready of the daemon itself.
	opened, published int
}

func newOpenedRig(t *testing.T, role claim.Role) *openedRig {
	t.Helper()
	return newOpenedRigNamed(t, role, namedAtTheLaunch)
}

func newOpenedRigNamed(t *testing.T, role claim.Role, named string) *openedRig {
	t.Helper()
	r := &openedRig{t: t, clock: newWaveClock(), names: &namesHeldElsewhere{outboxClaimStore: &outboxClaimStore{}},
		token: mustClaimToken(t, "LEGION-840", role), pod: openedPod, named: named}
	r.broker = &expiringBroker{t: t, clock: r.clock}
	r.boot(supervise.Claim{Token: r.token, Project: "legion", Tree: "LEGION-840", Issue: "LEGION-840", Role: role, State: supervise.StateQueued})
	if err := r.machine.Handle(t.Context(), supervise.RequestSpawn{Claim: r.token}); err != nil {
		t.Fatal(err)
	}
	return r
}

// boot starts a daemon that holds c and knows nothing else of its agent.
func (r *openedRig) boot(c supervise.Claim) {
	t := r.t
	t.Helper()
	server := httptest.NewServer(r.broker)
	t.Cleanup(server.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("the-daemon's-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secrets := config.AgentSecretsConfig{URL: server.URL, TokenFile: tokenFile, Audience: "agent-secrets", ExchangeAudience: "legion-broker-exchange"}
	rt, conns, registry := fake.NewRuntime(), fake.NewConns(), taskway.NewRegistry()
	r.conn = fake.NewConn()
	r.conn.SetAgentSecretsToken("token-of-" + r.pod)
	conns.Register(r.token, r.conn)
	rt.ScriptLaunchSession(r.token, r.named)
	r.spawns(rt, c.Generation+1)
	r.sup = newSupervisor(t.Context(), nil, "legion", "LEGION", t.TempDir(), quietLogger())
	r.sup.deps = supervise.Deps{
		Runtime: rt, Conns: taskway.Conns(conns, registry, openedLauncher{conn: r.conn, turn: &r.turn}), Store: r.names, Specs: outboxSpecs{}, Clock: r.clock, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Minute, RegistrationIntervals: 2, RPC: 5 * time.Second, Probe: time.Hour, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		TaskClaim: func(_ context.Context, token claim.Token) (bool, error) {
			return r.task.Load() && token == r.token, nil
		},
		Secrets:     enrollsEveryPod{},
		Registrar:   newRegistrar(secrets, &cipher.Client{URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile, Log: quietLogger()}),
		RefreshGate: supervise.NewRefreshGate(0),
	}
	t.Cleanup(r.sup.stop)
	var err error
	if r.machine, _, err = createPinnedForTest(t, r.sup, t.Context(), c); err != nil {
		t.Fatal(err)
	}
	r.runs = newTaskwayRuns()
	r.runs.serve(taskway.NewAgents(), registry, r.sup.post, recordsRuns{}, r.clock.Now, quietLogger())
	r.runs.opens(agentOpening{
		registered: func(context.Context, supervise.Claim) { r.opened++ },
		publish: func(context.Context, supervise.Claim) error {
			if r.unpublished.Load() {
				return errStoreAway
			}
			r.published++
			return nil
		},
		ready: func(_ context.Context, c supervise.Claim) { r.readied = append(r.readied, c.Token) },
	})
}

// spawns lets the next launch make the pod of r for that generation, with a new session or a resumed one.
func (r *openedRig) spawns(rt *fake.Runtime, generation uint64) {
	pod := fake.SpawnResult{Locator: runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: r.token, Incarnation: runtime.SandboxIncarnation(r.pod, generation),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-legion-840", PodUID: r.pod, Container: runtime.IssuePodContainer, Generation: generation},
	}}
	rt.ScriptSpawn(pod)
	rt.ScriptResume(pod)
}

// observed tells the claim's machine what its runtime sees of the process.
func (r *openedRig) observed(kind runtime.ObservationKind) {
	r.t.Helper()
	if err := r.machine.Handle(r.t.Context(), supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *r.machine.Claim().Locator, Kind: kind, At: r.clock.Now()}}); err != nil {
		r.t.Fatalf("observe that the process is %s: %v", kind, err)
	}
}

// heard fails the test unless the daemon's own registrations and readies were followed by their calls so many times.
func (r *openedRig) heard(registered, ready int) {
	r.t.Helper()
	if r.opened != registered || len(r.readied) != ready {
		r.t.Errorf("the daemon heard %d registered and %d ready, want %d and %d", r.opened, len(r.readied), registered, ready)
	}
}

// tells gives the daemon the state that the launcher of a pod says about the agent of a launch.
func (r *openedRig) tells(pod string, generation uint64, session, turn string) supervise.Claim {
	r.t.Helper()
	_, registry, _ := r.runs.held()
	registry.Ordered(r.token, taskway.Run{Generation: r.machine.Claim().Generation, PodUID: r.pod})
	child := shimwire.LauncherChild{Generation: generation, PID: 42,
		AgentSecrets: &shimwire.AgentSecretsHello{Thumbprint: openedKey, PodToken: "eyJhbGciOiJSUzI1NiJ9.e30.at-the-hello"}}
	if session != "" {
		child.Agent = &shimwire.LauncherAgent{Session: session, Conversation: session, Turn: turn}
	}
	r.turn.Store(turn)
	r.runs.AgentStateTold(r.token, pod, 1, child)
	return r.taken()
}

func (r *openedRig) taken() supervise.Claim {
	r.t.Helper()
	drained := make(chan struct{})
	r.sup.drained(r.token, drained)
	testwait.Receive(r.t, "the claim's machine to take what its launcher told", drained)
	return r.machine.Claim()
}

// plugin asks for what claude-envoy asks at the daemon's API, and gives the hash of the secret that it got.
func (r *openedRig) plugin(session string) []byte {
	r.t.Helper()
	secret := r.registers(session)
	r.saysReady(session)
	return secret
}

func (r *openedRig) registers(session string) []byte {
	r.t.Helper()
	hash := sha256.Sum256([]byte("the plugin's secret"))
	if err := r.machine.Handle(r.t.Context(), supervise.RequestRegister{Claim: r.token, Generation: r.machine.Claim().Generation,
		Session: session, CapabilityHash: hash[:], PluginContract: api.DaemonAPIVersion()}); err != nil {
		r.t.Fatalf("the plugin's registration: %v", err)
	}
	return hash[:]
}

func (r *openedRig) saysReady(session string) {
	r.t.Helper()
	if err := r.machine.Handle(r.t.Context(), supervise.RequestReady{Claim: r.token, Generation: r.machine.Claim().Generation, Session: session}); err != nil {
		r.t.Fatalf("the plugin's ready: %v", err)
	}
}

// followed fails the test unless the daemon's own registration and ready were followed by their calls times times.
func (r *openedRig) followed(times int) {
	r.t.Helper()
	if r.opened != times || r.published != times || len(r.readied) != times {
		r.t.Errorf("the daemon heard %d registered, %d published and %d ready, want %d of each", r.opened, r.published, len(r.readied), times)
	}
}

func (r *openedRig) registrations(session string) int {
	count := 0
	for _, write := range r.broker.taken() {
		if write.session == session {
			count++
		}
	}
	return count
}

// brokerTakes lets the time pass that the broker's client leaves between two registrations.
func (r *openedRig) brokerTakes(session string) {
	r.t.Helper()
	testwait.Eventually(r.t, "the broker to have "+session, func() bool {
		r.clock.advance(time.Second)
		return r.registrations(session) > 0
	})
}

func (r *openedRig) want(c supervise.Claim, state supervise.ClaimState, session string) {
	r.t.Helper()
	if c.State != state || c.Session != session || c.LastStartFailure != "" {
		r.t.Fatalf("the claim is %s with the session %q and the start failure %q, want %s with %q and none", c.State, c.Session, c.LastStartFailure, state, session)
	}
}

func TestAnAgentWithoutAPluginIsRegisteredAndReadyByWhatItsLauncherTells(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleArchitect} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			r := newOpenedRig(t, role)
			r.want(r.tells(openedPod, 1, "", ""), supervise.StateShimConnected, "")
			c := r.tells(openedPod, 1, conversation, "turn-1")
			r.want(c, supervise.StateWorking, conversation)
			r.brokerTakes(conversation)
			for _, write := range r.broker.taken() {
				if write.thumbprint != openedKey || write.pod != openedPod {
					t.Errorf("the broker got the key %q of the pod %q for %s, want the launcher's", write.thumbprint, write.pod, write.session)
				}
			}
			r.followed(1)
			grants := credential.New(r.clock.Now)
			grant, err := grants.Mint(c)
			if err != nil || grant.Session != conversation || grant.Role != role {
				t.Fatalf("a grant of the agent = %+v, %v; want one for its conversation", grant, err)
			}
			r.clock.advance(5 * time.Minute)
			c = r.taken()
			r.want(c, supervise.StateWorking, conversation)
			if c.Generation != 1 || !grants.StillMatches(grant, c) {
				t.Errorf("after the registration deadline the launch is %d and the grant holds: %t, want the first launch and a grant that holds", c.Generation, grants.StillMatches(grant, c))
			}
		})
	}
}

func TestAPluginAndTheDaemonRegisterOneSessionOnce(t *testing.T) {
	t.Parallel()
	for first, own := range map[string]int{"the plugin": 0, "the daemon": 1} {
		t.Run(first+" first", func(t *testing.T) {
			t.Parallel()
			r := newOpenedRig(t, claim.RoleImplementer)
			r.tells(openedPod, 1, "", "")
			if first == "the daemon" {
				r.tells(openedPod, 1, conversation, "")
			}
			secret := r.plugin(conversation)
			for _, turn := range []string{"", "turn-1", ""} {
				r.tells(openedPod, 1, conversation, turn)
			}
			c := r.taken()
			r.want(c, supervise.StateIdle, conversation)
			if !bytes.Equal(c.CapabilityHash, secret) {
				t.Error("the plugin's secret opens the claim no longer")
			}
			r.brokerTakes(conversation)
			if got := r.registrations(conversation); got != 1 {
				t.Errorf("the broker got the conversation %d times, want once", got)
			}
			r.followed(own)
		})
	}
}

func TestAnotherSessionOfTheSameLaunchIsRefusedAndShown(t *testing.T) {
	t.Parallel()
	r := newOpenedRig(t, claim.RoleImplementer)
	r.tells(openedPod, 1, conversation, "")
	c := r.tells(openedPod, 1, "conversation-2", "")
	if c.Session != conversation || c.State != supervise.StateReady {
		t.Fatalf("the claim is %s with the session %q, want the first conversation ready", c.State, c.Session)
	}
	if !strings.Contains(c.LastStartFailure, "conversation-2") || !strings.Contains(c.LastStartFailure, conversation) {
		t.Errorf("the claim says %q, want the refused session and the one it has", c.LastStartFailure)
	}
	if r.registrations("conversation-2") != 0 {
		t.Error("the broker got the refused session")
	}
}

func TestALaterLaunchIsRegisteredAgainAndAnEarlierOneNoMore(t *testing.T) {
	t.Parallel()
	r := newOpenedRig(t, claim.RoleImplementer)
	earlier := r.tells(openedPod, 1, conversation, "")
	old, err := credential.New(r.clock.Now).Mint(earlier)
	if err != nil {
		t.Fatal(err)
	}
	relaunched := supervise.Claim{Token: r.token, Project: "legion", Tree: "LEGION-840", Issue: "LEGION-840", Role: claim.RoleImplementer,
		State: supervise.StateQueued, Generation: earlier.Generation}
	r.pod = "pod-uid-later"
	r.boot(relaunched)
	if err := r.machine.Handle(t.Context(), supervise.RequestSpawn{Claim: r.token}); err != nil {
		t.Fatal(err)
	}
	r.want(r.tells("pod-uid-later", 2, "", ""), supervise.StateShimConnected, "")
	r.want(r.tells(openedPod, 1, conversation, ""), supervise.StateShimConnected, "")
	r.want(r.tells(openedPod, 2, conversation, ""), supervise.StateShimConnected, "")
	r.want(r.tells("pod-uid-later", 1, conversation, ""), supervise.StateShimConnected, "")
	c := r.tells("pod-uid-later", 2, "conversation-2", "")
	r.want(c, supervise.StateReady, "conversation-2")
	if credential.New(r.clock.Now).StillMatches(old, c) {
		t.Error("the grant of the earlier launch holds after the later one is registered")
	}
}

// A claim that is not ready ignores the start of a turn. It takes the turn with the next state that tells it.
func TestARefusedRegistrationIsShownAndTriedAgainWithTheNextState(t *testing.T) {
	t.Parallel()
	for turn, state := range map[string]supervise.ClaimState{"": supervise.StateReady, "turn-1": supervise.StateWorking} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			r := newOpenedRig(t, claim.RoleImplementer)
			r.tells(openedPod, 1, "", "")
			r.names.taken.Store(true)
			c := r.tells(openedPod, 1, conversation, turn)
			if c.State != supervise.StateShimConnected || c.Session != "" || !strings.Contains(c.LastStartFailure, conversation) {
				t.Fatalf("the claim is %s with the session %q and says %q, want it unregistered with the reason", c.State, c.Session, c.LastStartFailure)
			}
			r.names.taken.Store(false)
			r.want(r.tells(openedPod, 1, conversation, turn), state, conversation)
			r.want(r.tells(openedPod, 1, conversation, turn), state, conversation)
			r.tells(openedPod, 1, conversation, "turn-2")
			r.want(r.tells(openedPod, 1, conversation, ""), supervise.StateIdle, conversation)
			r.followed(1)
		})
	}
}

// The launcher's word alone makes the agent ready. So it also decides whether the end of the process is a start that
// failed or the death of an agent at work.
func TestAProcessThatEndsIsAFailedStartUntilTheLauncherTellsItsConversation(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		told string
		want supervise.Budgets
	}{
		"before":             {"", supervise.Budgets{LaunchFailures: 1}},
		"after, in its turn": {conversation, supervise.Budgets{Deaths: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newOpenedRig(t, claim.RoleImplementer)
			r.task.Store(true)
			r.tells(openedPod, 1, "", "")
			if row.told != "" {
				r.want(r.tells(openedPod, 1, row.told, "turn-1"), supervise.StateWorking, row.told)
			}
			r.sup.deps.Runtime.(*fake.Runtime).ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			r.observed(runtime.Gone)
			c := r.taken()
			if c.Budgets != row.want || c.State != supervise.StateQueued {
				t.Errorf("the claim is %s and counts %+v, want it queued with %+v", c.State, c.Budgets, row.want)
			}
		})
	}
}

func TestARestartedDaemonRegistersWhatTheLauncherTellsAgain(t *testing.T) {
	t.Parallel()
	r := newOpenedRig(t, claim.RoleImplementer)
	before := r.tells(openedPod, 1, "", "")
	r.boot(before)
	c := r.tells(openedPod, 1, conversation, "")
	r.want(c, supervise.StateReady, conversation)
	r.boot(c)
	after := r.tells(openedPod, 1, conversation, "")
	r.want(after, supervise.StateReady, conversation)
	if !bytes.Equal(after.CapabilityHash, c.CapabilityHash) {
		t.Error("a second restart registered the registered session anew")
	}
}

// After a write that the store refused, the machine refuses each request until it has read the claim again. A repeat
// must not make such a refusal the start failure of a session that is registered.
func TestARegisteredSessionThatIsToldAgainIsLeftAsItIs(t *testing.T) {
	t.Parallel()
	r := newOpenedRig(t, claim.RoleImplementer)
	r.tells(openedPod, 1, "", "")
	secret := r.plugin(conversation)
	r.names.refuse(errRowRefused)
	r.names.unread.Store(true)
	r.tells(openedPod, 1, conversation, "turn-1")
	r.tells(openedPod, 1, conversation, "turn-1")
	r.names.refuse(nil)
	r.names.unread.Store(false)
	if err := r.machine.Handle(t.Context(), supervise.RequestReady{Claim: r.token, Generation: 1, Session: conversation}); err == nil {
		t.Fatal("the machine takes requests, so this test does not show what a repeat does while it takes none")
	}
	c := r.tells(openedPod, 1, conversation, "turn-1")
	if c.Session != conversation || c.LastStartFailure != "" || !bytes.Equal(c.CapabilityHash, secret) {
		t.Errorf("the claim has the session %q, the start failure %q and the plugin's secret: %t; want the plugin's registration as it was",
			c.Session, c.LastStartFailure, bytes.Equal(c.CapabilityHash, secret))
	}
	r.followed(0)
}

// A session whose write the store did not answer is registered in the machine alone, and nothing that follows a
// registration or a ready is done yet.
func TestAnOpeningThatTheStoreDidNotAnswerIsFinishedWithTheNextState(t *testing.T) {
	t.Parallel()
	for name, unpublished := range map[string]bool{"the claim is not written": false, "neither the claim nor the roles are written": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newOpenedRig(t, claim.RoleImplementer)
			r.tells(openedPod, 1, "", "")
			r.names.refuse(errStoreAway)
			r.unpublished.Store(unpublished)
			r.tells(openedPod, 1, conversation, "turn-1")
			r.heard(0, 0)
			r.names.refuse(nil)
			r.unpublished.Store(false)
			r.want(r.tells(openedPod, 1, conversation, "turn-1"), supervise.StateWorking, conversation)
			c := r.tells(openedPod, 1, conversation, "")
			r.want(c, supervise.StateIdle, conversation)
			r.heard(1, 1)
			if row, _, err := r.names.ReadClaim(t.Context(), r.token); err != nil || row.Session != conversation || row.LastStartFailure != "" {
				t.Errorf("the store has the session %q and the start failure %q, %v; want the conversation and none", row.Session, row.LastStartFailure, err)
			}
			r.observed(runtime.Alive)
			r.brokerTakes(conversation)
			if got := r.registrations(conversation); got != 1 {
				t.Errorf("the broker got the conversation %d times, want once", got)
			}
		})
	}
}

func TestAPluginFinishesWhatTheStoreDidNotAnswer(t *testing.T) {
	t.Parallel()
	const registers, ready = "registers", "says ready"
	for _, row := range []struct {
		name string
		// owed is what the daemon asked while the store did not answer, and asks is what the plugin asks after it.
		owed, asks        string
		registered, ready int
	}{
		{"the registration", registers, ready, 0, 0},
		{"the registration, and the daemon says ready", registers, registers, 0, 1},
		{"the ready", ready, ready, 1, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newOpenedRig(t, claim.RoleImplementer)
			r.tells(openedPod, 1, "", "")
			daemon := func(ev supervise.Event, away bool) {
				t.Helper()
				if away {
					r.names.refuse(errStoreAway)
				}
				if err := r.machine.Handle(t.Context(), r.runs.opening.of(ev)); (err != nil) != away {
					t.Fatalf("the daemon's %T ended with %v while the store is away: %t", ev, err, away)
				}
				r.names.refuse(nil)
			}
			daemon(supervise.RequestRegister{Claim: r.token, Generation: 1, Session: conversation, Launcher: true}, row.owed == registers)
			if row.owed == ready {
				daemon(supervise.RequestReady{Claim: r.token, Generation: 1, Session: conversation, Launcher: true}, true)
			}
			secret := r.registers(conversation)
			if row.asks == ready {
				r.saysReady(conversation)
			}
			for _, turn := range []string{"", "turn-1", ""} {
				r.tells(openedPod, 1, conversation, turn)
			}
			c := r.taken()
			r.want(c, supervise.StateIdle, conversation)
			r.heard(row.registered, row.ready)
			if !bytes.Equal(c.CapabilityHash, secret) {
				t.Error("the plugin's secret opens the claim no longer")
			}
		})
	}
}

func TestAPluginThatSaysReadyInATurnLeavesTheTurnToTheNextState(t *testing.T) {
	t.Parallel()
	r := newOpenedRig(t, claim.RoleImplementer)
	r.tells(openedPod, 1, "", "")
	r.names.refuse(errStoreAway)
	r.unpublished.Store(true)
	r.tells(openedPod, 1, conversation, "turn-1")
	r.names.refuse(nil)
	r.unpublished.Store(false)
	secret := r.plugin(conversation)
	c := r.tells(openedPod, 1, conversation, "turn-1")
	r.want(c, supervise.StateWorking, conversation)
	if !bytes.Equal(c.CapabilityHash, secret) {
		t.Error("the plugin's secret opens the claim no longer")
	}
	r.want(r.tells(openedPod, 1, conversation, ""), supervise.StateIdle, conversation)
	r.heard(0, 0)
}

// An agent of a launcher reads its task from Dispatch, and the daemon sends it none. That holds also for the first state
// after a restart, when a task waits and the state tells a turn that runs already.
func TestADaemonThatRestartsInATurnSendsTheAgentNoTask(t *testing.T) {
	t.Parallel()
	for _, state := range []supervise.ClaimState{supervise.StateShimConnected, supervise.StateRegistered, supervise.StateReady, supervise.StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			r := newOpenedRig(t, claim.RoleImplementer)
			c := r.tells(openedPod, 1, "", "")
			if state != supervise.StateShimConnected {
				c = r.tells(openedPod, 1, conversation, "")
			}
			c.State = state
			c.Pending = &supervise.Delivery{ID: "outbox:41", Task: "Implement the change.", Phase: phase.Implementing, Generation: 1, QueuedAt: r.clock.Now()}
			r.boot(c)
			r.want(r.tells(openedPod, 1, conversation, "turn-1"), supervise.StateWorking, conversation)
			r.tells(openedPod, 1, conversation, "")
			testwait.Eventually(t, "the machine to try the task that waits", func() bool {
				p := r.machine.Claim().Pending
				return len(r.conn.Prompts()) > 0 || (p != nil && p.SendFailures > 0)
			})
			if sent := r.conn.Prompts(); len(sent) > 0 {
				t.Errorf("the daemon sent the agent %+v, want nothing", sent)
			}
		})
	}
}

// The end of a turn can reach the machine before the state that says so. A state that still tells the turn starts none.
func TestATurnThatEndedIsNotStartedByAStateThatTellsItAgain(t *testing.T) {
	t.Parallel()
	r := newOpenedRig(t, claim.RoleImplementer)
	r.tells(openedPod, 1, "", "")
	r.want(r.tells(openedPod, 1, conversation, "turn-1"), supervise.StateWorking, conversation)
	if err := r.machine.Handle(t.Context(), supervise.StreamTurnEnd{Claim: r.token, Generation: 1}); err != nil {
		t.Fatal(err)
	}
	r.want(r.tells(openedPod, 1, conversation, "turn-1"), supervise.StateIdle, conversation)
}

func TestWhatAnEarlierLaunchDidNotFinishIsNotOfTheNextLaunch(t *testing.T) {
	t.Parallel()
	r := newOpenedRig(t, claim.RoleImplementer)
	r.task.Store(true)
	r.tells(openedPod, 1, "", "")
	r.names.refuse(errStoreAway)
	r.tells(openedPod, 1, conversation, "")
	r.names.refuse(nil)
	rt := r.sup.deps.Runtime.(*fake.Runtime)
	rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	r.observed(runtime.Gone)
	r.task.Store(false)
	r.pod = "pod-uid-later"
	r.spawns(rt, 2)
	if err := r.machine.Handle(t.Context(), supervise.RequestSpawn{Claim: r.token}); err != nil {
		t.Fatal(err)
	}
	if c := r.tells(r.pod, 2, "", ""); c.Generation != 2 || c.State != supervise.StateShimConnected {
		t.Fatalf("the claim is %s at launch %d, want the second launch connected", c.State, c.Generation)
	}
	if c := r.tells(openedPod, 1, conversation, ""); c.State != supervise.StateShimConnected {
		t.Errorf("the state of the earlier launch made the later one %s", c.State)
	}
	r.heard(0, 0)
	r.tells(r.pod, 2, conversation, "")
	if err := r.machine.Handle(t.Context(), supervise.StreamTurnStart{Claim: r.token, Generation: 1}); err != nil {
		t.Fatal(err)
	}
	r.want(r.taken(), supervise.StateReady, conversation)
	for _, turn := range []string{"turn-1", ""} {
		r.tells(r.pod, 2, conversation, turn)
	}
	r.want(r.taken(), supervise.StateIdle, conversation)
	r.heard(1, 1)
}

// A daemon that restarts before the next state knows nothing of what is missing. If the store has the session by then,
// the boot makes up for it, and the next state finds a repeat.
func TestADaemonThatRestartsBeforeTheNextStateHasTheSession(t *testing.T) {
	t.Parallel()
	for name, written := range map[string]int{"the store has the session": 1, "the store never got it": 0} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newOpenedRig(t, claim.RoleImplementer)
			r.tells(openedPod, 1, "", "")
			r.names.refuse(errStoreAway)
			r.tells(openedPod, 1, conversation, "")
			r.names.refuse(nil)
			if written == 1 {
				r.observed(runtime.Alive)
			}
			row, _, err := r.names.ReadClaim(t.Context(), r.token)
			if err != nil || (row.Session == conversation) != (written == 1) {
				t.Fatalf("the store has the session %q, %v; want it only after the write was repaired", row.Session, err)
			}
			r.boot(row)
			c := r.tells(openedPod, 1, conversation, "")
			r.want(c, supervise.StateReady, conversation)
			r.heard(1-written, 1-written)
			r.brokerTakes(conversation)
		})
	}
}

func TestNothingIsWrittenOverAClaimThatTheMachineHasToReadAgain(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		greeted bool
		refused string
	}{
		"the store refused the registration":    {greeted: true, refused: conversation},
		"the store refused the hello before it": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newOpenedRig(t, claim.RoleImplementer)
			if c.greeted {
				r.tells(openedPod, 1, "", "")
			}
			before := r.machine.Claim()
			r.names.refuse(errRowRefused)
			r.names.unread.Store(true)
			r.tells(openedPod, 1, c.refused, "")
			r.names.refuse(nil)
			r.tells(openedPod, 1, conversation, "")
			r.names.unread.Store(false)
			row, _, err := r.names.ReadClaim(t.Context(), r.token)
			if err != nil || row.State != before.State || row.Session != "" || row.LastStartFailure != "" {
				t.Errorf("the store has the claim %s with the session %q and the start failure %q, %v; want the row in %s that the machine did not read again yet",
					row.State, row.Session, row.LastStartFailure, err, before.State)
			}
		})
	}
}

// TestATurnThatIsToldAgainReadsItsIssuesOnce holds that only the start of a turn makes the daemon read the issues of the
// claim's tasks again, and not each state that the launcher says in the turn.
func TestATurnThatIsToldAgainReadsItsIssuesOnce(t *testing.T) {
	t.Parallel()
	r := newOpenedRig(t, claim.RoleImplementer)
	reads := 0
	r.runs.readIssues = func(claim.Token) { reads++ }
	for _, step := range []struct {
		turn string
		want int
	}{{"", 0}, {"turn-1", 1}, {"turn-1", 1}, {"turn-1", 1}, {"", 1}, {"turn-2", 2}, {"turn-2", 2}} {
		r.tells(openedPod, 1, conversation, step.turn)
		if reads != step.want {
			t.Fatalf("after a state with the turn %q the daemon has read the issues %d times, want %d", step.turn, reads, step.want)
		}
	}
}

func TestARefusalThatTheStoreDoesNotTakeLeavesTheNextStateAlone(t *testing.T) {
	t.Parallel()
	r := newOpenedRig(t, claim.RoleImplementer)
	r.tells(openedPod, 1, "", "")
	r.names.taken.Store(true)
	r.names.refuse(errRowRefused)
	r.tells(openedPod, 1, conversation, "")
	r.names.taken.Store(false)
	r.names.refuse(nil)
	r.want(r.tells(openedPod, 1, conversation, ""), supervise.StateReady, conversation)
}

func TestAnEarlierLaunchLeavesTheFailureOfALaterStart(t *testing.T) {
	t.Parallel()
	const failure = "the later start failed"
	r := newOpenedRig(t, claim.RoleImplementer)
	later := r.tells(openedPod, 1, "", "")
	later.Generation, later.LastStartFailure = 2, failure
	r.boot(later)
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: r.token, Generation: 1, Session: conversation, Launcher: true},
		supervise.RequestReady{Claim: r.token, Generation: 1, Session: conversation, Launcher: true},
	} {
		err := r.machine.Handle(t.Context(), agentOpening{}.of(ev))
		if c := r.machine.Claim(); c.LastStartFailure != failure || c.Session != "" || c.State != later.State {
			t.Errorf("after the %T of the earlier launch, answered %v, the claim is %s with the session %q and says %q; want it as it was", ev, err, c.State, c.Session, c.LastStartFailure)
		}
	}
}

// The daemon takes the pod from the launcher's connection, which it let in, and the launch from its own record.
// The agent shows no token, and nobody asks Envoy.
func TestOnlyTheConnectionOfTheLaunchRegistersASession(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, pod  string
		generation uint64
		state      supervise.ClaimState
		session    string
	}{
		{"the launch's own pod", openedPod, 1, supervise.StateReady, conversation},
		{"another pod", "pod-uid-other", 1, supervise.StateShimConnected, ""},
		{"a launch that the daemon did not order", openedPod, 2, supervise.StateShimConnected, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newOpenedRig(t, claim.RoleImplementer)
			r.tells(openedPod, 1, "", "")
			session := launcherconn.New(r.runs, nil, quietLogger()).Accept(r.token, "LEGION-840", time.Time{},
				shimwire.LauncherHello{PodUID: row.pod, LauncherID: "launcher", AgentPrograms: []string{"claude-code"}})
			server, peer := net.Pipe()
			served := make(chan struct{})
			go func() {
				defer close(served)
				session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
			}()
			if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{
				Generation: row.generation, PID: 42, Agent: &shimwire.LauncherAgent{Session: conversation, Conversation: conversation},
			}}); err != nil {
				t.Fatal(err)
			}
			if err := peer.Close(); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the daemon to read the launcher's state", served)
			r.want(r.taken(), row.state, row.session)
		})
	}
}

// The launch's name is registered at the broker when the launcher says hello. The conversation is another name when it
// is new, and the same one when the agent resumes it.
func TestTheBrokerGetsEachNameOfAnAgentOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, named string
		want        []string
	}{
		{"a new conversation", namedAtTheLaunch, []string{namedAtTheLaunch, conversation}},
		{"a conversation that the agent resumes", conversation, []string{conversation}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newOpenedRigNamed(t, claim.RoleImplementer, row.named)
			r.tells(openedPod, 1, "", "")
			for _, turn := range []string{"", "turn-1", "turn-1", ""} {
				r.tells(openedPod, 1, conversation, turn)
			}
			r.want(r.taken(), supervise.StateIdle, conversation)
			r.brokerTakes(conversation)
			r.clock.advance(5 * time.Minute)
			r.taken()
			var got []string
			for _, write := range r.broker.taken() {
				got = append(got, write.session)
			}
			if !slices.Equal(got, row.want) {
				t.Errorf("the broker was asked to register %q, want %q", got, row.want)
			}
		})
	}
}
