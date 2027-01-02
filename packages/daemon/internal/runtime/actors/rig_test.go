package actors

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/sjawhar/legion/atefake"
	"github.com/sjawhar/legion/daemon/internal/actortoken"
	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/actorstart"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	testProject        = "LEGION"
	testIssue          = "LEGION-208"
	testTree           = "LEGION-208"
	otherIssue         = "LEGION-209"
	issueTemplate      = "legion-issue"
	controllerTemplate = "legion-controller"
	streamHost         = "legion.legion.example"
	testStopGrace      = 2 * time.Second
	testHead           = "0123456789abcdef0123456789abcdef01234567"
	testSessionLogin   = "postgres://legion_actor:rig-session-password@sessions.legion.example:6432/legion_sessions?sslmode=verify-full"
)

func (g *rig) setSessionLogin(login string) {
	g.t.Helper()
	if err := os.WriteFile(g.actors.DaemonDSNFile, []byte(login+"\n"), 0o600); err != nil {
		g.t.Fatal(err)
	}
}

func testActorsConfig() *config.Actors {
	endpoint := func(host string) config.ActorEndpoint { return config.ActorEndpoint{Host: host, Port: 443} }
	return &config.Actors{
		APIAddress: "https://substrate.legion.example", IssueTemplate: issueTemplate, ControllerTemplate: controllerTemplate,
		WorkerStreamHost: streamHost,
		TokenRoutes: config.ActorTokenRoutes{
			Launcher: "https://launcher-token.legion.example", ModelGateway: "https://model-token.legion.example",
			Cipher: "https://cipher-token.legion.example",
		},
		Egress: config.ActorEgress{
			EnvoyWSS: endpoint("envoy.legion.example"), EnvoyListener: endpoint("envoy-listener.legion.example"),
			Dispatch: endpoint("dispatch.legion.example"), CipherAPI: endpoint("cipher.legion.example"),
			CipherAirlock: endpoint("airlock.legion.example"), SessionStore: config.ActorEndpoint{Host: "sessions.legion.example", Port: 6432},
			ModelGateway: endpoint("model-gateway.internal.theorem.dev"), GitHub: endpoint("github.com"),
			GoogleAPIs: []config.ActorEndpoint{endpoint("storage.googleapis.com")},
		},
	}
}

// testIssuer is an actor-token issuer: an HTTPS server that serves its OIDC discovery document and
// key set, and signs tokens with its one ES256 key.
type testIssuer struct {
	url, caFile string
	key         *ecdsa.PrivateKey
	kid         string
}

func newTestIssuer(t *testing.T) *testIssuer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issuer := &testIssuer{key: key, kid: "test-key-1"}
	mux := http.NewServeMux()
	server := httptest.NewTLSServer(mux)
	t.Cleanup(server.Close)
	issuer.url = server.URL
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": issuer.url, "jwks_uri": issuer.url + "/keys"})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: key.Public(), KeyID: issuer.kid, Algorithm: string(jose.ES256), Use: "sig"}}})
	})
	issuer.caFile = filepath.Join(t.TempDir(), "issuer-ca.pem")
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(issuer.caFile, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	return issuer
}

func (i *testIssuer) mint(t *testing.T, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: i.key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", i.kid))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := jwt.Signed(signer).Claims(claims).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// actorClaims are the claims of an actor token of the actor for audience, which a test may change.
func (i *testIssuer) actorClaims(atespace, name, uid, audience string) map[string]any {
	now := time.Now()
	return map[string]any{
		"iss": i.url, "aud": []string{audience}, "sub": "actor/" + atespace + "/" + name,
		"exp": now.Add(10 * time.Minute).Unix(), "nbf": now.Add(-time.Minute).Unix(), "iat": now.Unix(),
		"actor.ate.dev": map[string]string{"atespace": atespace, "actorName": name, "actorUID": uid},
	}
}

func (i *testIssuer) actorToken(t *testing.T, a substrate.Actor, audience string) string {
	return i.mint(t, i.actorClaims(a.Atespace, a.Name, a.UID, audience))
}

// rig is an actor Runtime over an in-process atefake, with a fake launcher that plays each
// resumed actor's PID 1 and role launchers through the runtime's own LauncherResolver.
type rig struct {
	t       *testing.T
	ctx     context.Context
	r       *Runtime
	owners  *fakeOwners
	ate     *atefake.Server
	client  testClient
	issuer  *testIssuer
	actors  *config.Actors
	alerts  *alertSpy
	agent   string
	resolve stream.LauncherResolver

	mu        sync.Mutex
	launched  map[string]bool
	adoptions map[string][]shimwire.LauncherAdopt
	commands  map[claim.Token][]shimwire.Frame
	holds     map[string]shimwire.LauncherSavedListResult
	workspace map[string]shimwire.WorkspaceWorkResult
	drains    map[string][]string
	deleted   map[string]bool
	// lines holds, for each actor, each line the runtime sent to one of its launchers.
	lines map[string][]string
	// reads counts the GetActor and ListActors calls, reads of actor state, on the runtime's own
	// connection (runtimeConn); the tests read on a connection of their own.
	reads       atomic.Int64
	runtimeConn *grpc.ClientConn
	// loseDelete makes the next DeleteActor that Agent Substrate commits return an error, as a delete
	// whose reply is lost does.
	loseDelete atomic.Bool
	// rolesUp holds, for each actor since its last launch, a channel closed once each role of
	// its first adoption has said hello.
	rolesUp map[string]chan struct{}
	// admit, when set, plays the admission of each role launcher's agent run: each role launcher
	// takes the admission orders and answers them from admit, reports an agent session for the
	// generation it runs, and, as the same process, connects again with that generation when its
	// actor resumes (running).
	admit   runtime.AgentAdmitter
	running map[claim.Token]uint64
	// late holds the first state of each role launcher of the slot that says hello from then on until the channel
	// closes, as a launcher that connects again late after its actor resumes: until that state, the daemon does not
	// count it connected.
	late map[claim.Agent]<-chan struct{}
	// firstRoles holds, for each actor since its last launch, the claims of the roles of its first
	// adoption, whose launchers rolesConnected waits for.
	firstRoles map[string][]claim.Token
	// activation, when set, is the activation UID Agent Substrate answers at each resume in place of
	// the fake's own; each launcher of the resumed actor says the activation its resume answered.
	activation string
	// resumes counts the resumes Agent Substrate took. refuseResumes is how many of the next resumes
	// it refuses after the actor runs and its launcher starts, as for a resume of an actor that ran
	// already; answerNoActivation makes each resume answer name no activation, though the actor's
	// launcher says its own.
	resumes            atomic.Int64
	refuseResumes      atomic.Int64
	answerNoActivation atomic.Bool

	adoptedRoles []string
	options      Options
	tokens       *fakeTokens
	leakCheckTag string
	// answer, when set, answers a role launcher's start, stop or workspace read in place of the
	// rig's own answer where it returns true, with the frames it returns.
	answer func(token claim.Token, command shimwire.Frame) ([]shimwire.Frame, bool)
}

type fakeTokens struct {
	mu    sync.Mutex
	asked []string
	err   error
}

func (f *fakeTokens) Token(_ context.Context, repo ghrepo.Repository) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, repo.String())
	if f.err != nil {
		return "", f.err
	}
	return "ghs-provision-" + repo.String(), nil
}

func (f *fakeTokens) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func (f *fakeTokens) repositories() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.asked...)
}

type alertSpy struct {
	mu   sync.Mutex
	sent []string
}

func (a *alertSpy) Deliver(_ context.Context, alert alertline.Alert) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sent = append(a.sent, alert.Kind+" "+alert.Issue+": "+alert.Text)
	return nil
}

func (a *alertSpy) all() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.sent...)
}

// testClient is the tests' own Agent Substrate client, on a connection the runtime does not use:
// it changes actors and reads them.
type testClient struct {
	substrate.Client
	substrate.Reader
}

// spyClient is the runtime's Agent Substrate client: it starts the fake launcher of each actor
// Agent Substrate resumes, and lets the next resume start it again once the actor is suspended.
// It has no read of an actor: substrate.Client has none.
type spyClient struct {
	substrate.Client
	g *rig
}

func (c spyClient) ResumeActor(ctx context.Context, ref substrate.Ref) (substrate.Actor, error) {
	actor, err := c.Client.ResumeActor(ctx, ref)
	if err == nil {
		c.g.resumes.Add(1)
		c.g.mu.Lock()
		if c.g.activation != "" {
			actor.ActivationUID = c.g.activation
		}
		c.g.mu.Unlock()
		c.g.launch(actor)
		if c.g.refuseResumes.Add(-1) >= 0 {
			return substrate.Actor{}, status.Error(codes.FailedPrecondition, "the rig refuses this resume of an actor that runs")
		}
		if c.g.answerNoActivation.Load() {
			actor.ActivationUID = ""
		}
	}
	return actor, err
}

func (c spyClient) SuspendActor(ctx context.Context, ref substrate.Ref) (substrate.Actor, error) {
	actor, err := c.Client.SuspendActor(ctx, ref)
	if err == nil {
		c.g.mu.Lock()
		c.g.launched[ref.UID] = false
		c.g.mu.Unlock()
	}
	return actor, err
}

// countReads is a client interceptor on the runtime's connection that counts each GetActor and
// ListActors, whoever sends it on that connection.
func (g *rig) countReads(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	if strings.HasSuffix(method, "/GetActor") || strings.HasSuffix(method, "/ListActors") {
		g.reads.Add(1)
	}
	return invoker(ctx, method, req, reply, cc, opts...)
}

func (c spyClient) DeleteActor(ctx context.Context, ref substrate.Ref) error {
	err := c.Client.DeleteActor(ctx, ref)
	if err == nil {
		c.g.mu.Lock()
		c.g.deleted[ref.UID] = true
		c.g.mu.Unlock()
		if c.g.loseDelete.CompareAndSwap(true, false) {
			return errors.New("the reply of DeleteActor was lost")
		}
	}
	return err
}

func newRig(t *testing.T, opts ...func(*Options)) *rig {
	t.Helper()
	ate, err := atefake.New(atefake.Config{StateDir: t.TempDir(), Templates: map[string]atefake.Template{
		issueTemplate:      {Command: []string{"sleep", "3600"}, ExternalVolume: true},
		controllerTemplate: {Command: []string{"sleep", "3600"}, ExternalVolume: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ate.Close() })
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	ate.Register(server)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	g := &rig{
		t: t, ctx: testwait.Context(t), ate: ate, client: testClient{Client: substrate.New(conn), Reader: substrate.NewReader(conn)},
		issuer: newTestIssuer(t), actors: testActorsConfig(),
		owners: newFakeOwners(testProject), alerts: &alertSpy{}, agent: "/opt/omp/bin/omp", tokens: &fakeTokens{},
		launched: map[string]bool{}, adoptions: map[string][]shimwire.LauncherAdopt{}, commands: map[claim.Token][]shimwire.Frame{},
		holds: map[string]shimwire.LauncherSavedListResult{}, workspace: map[string]shimwire.WorkspaceWorkResult{},
		drains: map[string][]string{}, deleted: map[string]bool{}, rolesUp: map[string]chan struct{}{},
		running:    map[claim.Token]uint64{},
		firstRoles: map[string][]claim.Token{}, lines: map[string][]string{},
	}
	g.runtimeConn, err = grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithChainUnaryInterceptor(g.countReads))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.runtimeConn.Close() })
	g.owners.addIssue(testIssue, testTree)
	g.owners.addIssue(otherIssue, "LEGION-209")
	g.actors.DaemonDSNFile = filepath.Join(t.TempDir(), "actor-store-dsn")
	g.setSessionLogin(testSessionLogin)
	verifier, err := actortoken.New([]actortoken.Issuer{{URL: g.issuer.url, CAFile: g.issuer.caFile}})
	if err != nil {
		t.Fatal(err)
	}
	options := Options{
		Project: testProject, Substrate: spyClient{Client: substrate.New(g.runtimeConn), g: g}, Owners: g.owners, Verifier: verifier, Actors: g.actors,
		Start: actorstart.Input{
			Connect: "wss://" + streamHost + ":443/stream", StreamCAFile: "/etc/legion/worker-stream-ca.pem",
			Legion: "/opt/legion/bin/legion", GH: "/usr/local/bin/gh", SessionDSNFile: "/var/run/legion/session-store/dsn",
			Agent: []string{g.agent}, BootTimeout: 120 * time.Second, RegistrationIntervals: 3,
			DaemonURL: "https://" + streamHost, EnvoyURL: "https://envoy.legion.example", NATSURLs: []string{"wss://nats.legion.example:443"},
			DispatchURL: "https://dispatch.legion.example",
		},
		StopGrace: testStopGrace, Alerts: g.alerts, ProbeInterval: 50 * time.Millisecond, ProvisionBound: time.Minute, Tokens: g.tokens,
		// No agent of the rig waits for its own job, so an operator's suspend is not held.
		OwnJobWaits: func(string) bool { return false },
		Log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	for _, opt := range opts {
		opt(&options)
	}
	g.options = options
	g.r, err = New(options)
	if err != nil {
		t.Fatal(err)
	}
	g.resolve = g.r.LauncherResolver()
	return g
}

// hello runs a launcher hello through the runtime's resolver, as the worker stream does, and on
// admission serves the connection; it returns the launcher's end, or the refusal.
func (g *rig) hello(hello shimwire.LauncherHello) (net.Conn, string) {
	return g.helloTo(g.resolve, hello)
}

func (g *rig) helloTo(resolve stream.LauncherResolver, hello shimwire.LauncherHello) (net.Conn, string) {
	if err := hello.Validate(); err != nil {
		return nil, "malformed: " + err.Error()
	}
	handler, _, refusal := resolve(hello)
	if refusal != "" {
		return nil, refusal
	}
	server, client := net.Pipe()
	g.t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	go handler.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	return client, ""
}

// launch plays the resumed actor's PID 1: it says hello on the actor link, answers each adoption,
// starts the role launchers of the first, and answers each saved-report list.
func (g *rig) launch(actor substrate.Actor) {
	g.mu.Lock()
	if g.launched[actor.UID] {
		g.mu.Unlock()
		return
	}
	g.launched[actor.UID] = true
	rolesUp := make(chan struct{})
	g.rolesUp[actor.UID] = rolesUp
	prior, reconnects := g.adoptions[actor.UID], g.admit != nil
	g.mu.Unlock()
	adoptedRoles, adoptedIssue := g.adoptedRoles, ""
	if reconnects && len(prior) > 0 {
		// A resumed actor's launcher says hello again with the issue and the roles of its last adoption, as the
		// launcher's pool does (poolLink.provisionedIssue and adoptedRoles): a slot that a later adoption added, as a
		// plan agent's, is among them, and the runtime admits its role hellos on the link at once.
		adoptedRoles, adoptedIssue = slices.Sorted(maps.Keys(prior[len(prior)-1].Roles)), prior[len(prior)-1].Issue
	}
	token := g.issuer.actorToken(g.t, actor, g.actors.LauncherAudience())
	conn, refusal := g.hello(shimwire.LauncherHello{Token: token, Sandbox: actor.Name, PodUID: actor.UID, LauncherID: "pid1-" + actor.UID, Actor: true,
		ActivationUID: actor.ActivationUID, AdoptedIssue: adoptedIssue, AdoptedRoles: adoptedRoles})
	if refusal != "" {
		g.t.Errorf("the actor hello of %s was refused: %s", actor.Name, refusal)
		return
	}
	adopted, started := false, map[string]bool{}
	if reconnects && len(prior) > 0 {
		// A resumed actor's role launchers are the processes that ran before its suspend: they connect
		// again on their own, with the agent each runs, and an adoption after it starts none of them again.
		// They connect while ResumeActor answers, so the runtime may not yet have recorded the activation
		// that the resume answered; role says hello again until it has, as a launcher does.
		last := prior[len(prior)-1]
		slots := slices.Sorted(maps.Keys(last.Roles))
		tokens := make([]claim.Token, 0, len(slots))
		for _, slot := range slots {
			started[slot] = true
			tokens = append(tokens, g.claimOf(last.Issue, claim.Agent(slot)))
		}
		g.mu.Lock()
		g.firstRoles[actor.UID] = tokens
		g.mu.Unlock()
		adopted = true
		go func() {
			defer close(rolesUp)
			for _, slot := range slots {
				g.role(actor, token, last.Issue, claim.Agent(slot))
			}
		}()
	}
	go func() {
		writer, reader := shimwire.NewWriter(conn), shimwire.NewReader(conn)
		for {
			line, err := reader.ReadLine()
			if err != nil {
				return
			}
			g.heard(actor.UID, line)
			frame, err := shimwire.Decode(line)
			if err != nil {
				return
			}
			switch frame := frame.(type) {
			case shimwire.LauncherAdopt:
				g.mu.Lock()
				g.adoptions[actor.UID] = append(g.adoptions[actor.UID], frame)
				g.mu.Unlock()
				_ = writer.WriteFrame(shimwire.LauncherAdoptResult{ID: frame.ID, Issue: frame.Issue, OK: true})
				for _, slot := range slices.Sorted(maps.Keys(frame.Roles)) {
					if !started[slot] {
						started[slot] = true
						g.role(actor, token, frame.Issue, claim.Agent(slot))
					}
				}
				if !adopted {
					adopted = true
					tokens := make([]claim.Token, 0, len(frame.Roles))
					for _, slot := range slices.Sorted(maps.Keys(frame.Roles)) {
						tokens = append(tokens, g.claimOf(frame.Issue, claim.Agent(slot)))
					}
					g.mu.Lock()
					g.firstRoles[actor.UID] = tokens
					g.mu.Unlock()
					close(rolesUp)
				}
			case shimwire.LauncherSavedList:
				g.mu.Lock()
				answer := g.holds[actor.UID]
				g.mu.Unlock()
				answer.ID = frame.ID
				_ = writer.WriteFrame(answer)
			case shimwire.LauncherDrainTaken:
				g.mu.Lock()
				g.drains[actor.UID] = append(g.drains[actor.UID], frame.ID)
				g.mu.Unlock()
			}
		}
	}()
}

// rolesConnected waits until each role of the actor's first adoption since its launch has said
// hello and the runtime has read its launcher's first state. Spawn returns once its own role's
// launcher is connected, and the other roles connect after it; a test that then closes the actor's
// record would race their hellos, and a cleanup would find their launchers not connected.
func (g *rig) rolesConnected(uid string) {
	g.t.Helper()
	g.mu.Lock()
	rolesUp := g.rolesUp[uid]
	g.mu.Unlock()
	if rolesUp == nil {
		g.t.Fatalf("the rig never launched actor %s", uid)
	}
	select {
	case <-rolesUp:
	case <-g.ctx.Done():
		g.t.Fatalf("the roles of actor %s did not all say hello: %v", uid, context.Cause(g.ctx))
	}
	// A role's launcher is connected once the runtime has read its first state, after its hello.
	g.mu.Lock()
	tokens := g.firstRoles[uid]
	g.mu.Unlock()
	if !testwait.Holds(10*time.Second, 10*time.Millisecond, func() bool {
		for _, token := range tokens {
			if _, connected := g.r.launchers.State(token, uid); !connected {
				return false
			}
		}
		return true
	}) {
		g.t.Fatalf("the role launchers of actor %s did not all tell their state after their hellos", uid)
	}
}

// heard keeps a line the runtime sent to one of the actor's launchers, as it crossed the link.
func (g *rig) heard(uid string, line []byte) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lines[uid] = append(g.lines[uid], string(line))
}

// role plays one role launcher of the actor: it reports no child, then answers each start and
// stop as a launcher does, and each workspace read with the rig's answer for the actor.
func (g *rig) role(actor substrate.Actor, token, issue string, slot claim.Agent) {
	claimToken := g.claimOf(issue, slot)
	g.mu.Lock()
	admit, running, late := g.admit, g.running[claimToken], g.late[slot]
	leakCheckTag := g.leakCheckTag
	g.mu.Unlock()
	hello := shimwire.LauncherHello{Token: token, Sandbox: actor.Name, PodUID: actor.UID, Role: string(slot),
		LauncherID: "role-" + string(slot) + "-" + actor.UID, ActivationUID: actor.ActivationUID, LeakCheckTag: leakCheckTag, CredentialWait: true}
	if admit != nil {
		hello.Orders = []string{shimwire.LauncherOrderAdmission, shimwire.LauncherOrderRelease}
		hello.AgentPrograms = []string{g.agent}
	} else {
		running = 0
	}
	conn, refusal := g.hello(hello)
	// A launcher whose hello is refused says it again after a pause (serveUntil): a role launcher of a resumed
	// actor is refused until the runtime has recorded the activation that the resume answered.
	for again := time.Now().Add(30 * time.Second); refusal == refuseRecorded && time.Now().Before(again) && g.ctx.Err() == nil; {
		time.Sleep(20 * time.Millisecond)
		conn, refusal = g.hello(hello)
	}
	if refusal != "" {
		g.t.Errorf("the role hello of %s in %s was refused: %s", slot, actor.Name, refusal)
		return
	}
	// withAgent gives a state of a role that runs an agent run the agent's session, as a launcher
	// that runs it reports, when the rig plays admission.
	withAgent := func(state shimwire.LauncherState) shimwire.LauncherState {
		if admit != nil && state.Child != nil {
			child := *state.Child
			child.Agent = &shimwire.LauncherAgent{Session: fmt.Sprintf("session-%s-%d", slot, child.Generation), Conversation: "conversation-" + string(slot)}
			state.Child = &child
		}
		return state
	}
	go func() {
		writer, reader := shimwire.NewWriter(conn), shimwire.NewReader(conn)
		first := shimwire.LauncherState{}
		if running != 0 {
			first.Child = &shimwire.LauncherChild{Generation: running, PID: 42}
		}
		if late != nil {
			select {
			case <-late:
			case <-g.ctx.Done():
				return
			}
		}
		_ = writer.WriteFrame(withAgent(first))
		for {
			line, err := reader.ReadLine()
			if err != nil {
				return
			}
			g.heard(actor.UID, line)
			frame, err := shimwire.Decode(line)
			if err != nil {
				return
			}
			g.mu.Lock()
			g.commands[claimToken] = append(g.commands[claimToken], frame)
			workspace := g.workspace[actor.UID]
			answer := g.answer
			g.mu.Unlock()
			switch frame := frame.(type) {
			case shimwire.LauncherStart, shimwire.LauncherStop:
				answers, answered := []shimwire.Frame(nil), false
				if answer != nil {
					answers, answered = answer(claimToken, frame)
				}
				if !answered {
					answers = answerGeneration(frame, &running)
				}
				for _, reply := range answers {
					if state, ok := reply.(shimwire.LauncherState); ok {
						reply = withAgent(state)
					}
					_ = writer.WriteFrame(reply)
				}
				g.mu.Lock()
				g.running[claimToken] = running
				g.mu.Unlock()
			case shimwire.LauncherAdmission:
				answer := shimwire.LauncherAdmissionAnswer{ID: frame.ID}
				var status shimwire.LauncherAdmissionStatus
				err := errors.New("the rig plays no admission")
				if admit != nil {
					status, err = admit.AgentAdmission(g.ctx, claimToken, actor.UID, frame.Generation, frame.Op)
				}
				var orderErr *shimwire.LauncherOrderError
				switch {
				case errors.Is(err, runtime.ErrOrderNotTaken) || admit == nil:
					answer.Unsupported = true
				case errors.As(err, &orderErr):
					answer.Error = orderErr
				case err != nil:
					answer.Error = &shimwire.LauncherOrderError{Code: shimwire.OrderNotKnown, Message: err.Error()}
				default:
					answer.Status = &status
				}
				_ = writer.WriteFrame(answer)
			case shimwire.LauncherLeakCheck:
				_ = writer.WriteFrame(shimwire.LauncherLeakCheckResult{ID: frame.ID, Index: frame.Index, OK: true, Installed: frame.Index == frame.Count-1})
			case shimwire.LauncherRefreshGitHub:
				_ = writer.WriteFrame(shimwire.LauncherRefreshGitHubResult{ID: frame.ID, OK: true})
			case shimwire.WorkspaceWork:
				if answer != nil {
					if answers, answered := answer(claimToken, frame); answered {
						for _, reply := range answers {
							_ = writer.WriteFrame(reply)
						}
						continue
					}
				}
				workspace.ID, workspace.OK, workspace.AllHeads = frame.ID, true, true
				if workspace.Head == "" {
					workspace.Head = testHead
				}
				_ = writer.WriteFrame(workspace)
			}
		}
	}()
}

func (g *rig) claimOf(issue string, slot claim.Agent) claim.Token {
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		g.t.Fatal(err)
	}
	if slot == claim.Agent(claim.RoleController) {
		return claim.ControllerToken(project)
	}
	token, err := claim.AgentToken(project, issue, slot)
	if err != nil {
		g.t.Fatal(err)
	}
	return token
}

// answerGeneration answers a start or a stop as a role launcher does: one generation runs at a
// time, and a stop names the generation it ends.
func answerGeneration(command shimwire.Frame, running *uint64) []shimwire.Frame {
	switch command := command.(type) {
	case shimwire.LauncherStart:
		if *running != 0 {
			return []shimwire.Frame{shimwire.LauncherStartResult{ID: command.ID, Error: fmt.Sprintf("generation %d is still running", *running)}}
		}
		*running = command.Generation
		return []shimwire.Frame{
			shimwire.LauncherStartResult{ID: command.ID, OK: true, RunningGeneration: command.Generation},
			shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: command.Generation, PID: 42}},
		}
	case shimwire.LauncherStop:
		if *running != 0 && *running != command.Generation {
			return []shimwire.Frame{shimwire.LauncherStopResult{ID: command.ID, Error: fmt.Sprintf("generation %d is running, not %d", *running, command.Generation)}}
		}
		stopped := *running
		*running = 0
		state := shimwire.LauncherState{}
		if stopped != 0 {
			state.LastExit = &shimwire.LauncherExit{Generation: stopped, Code: 143, Signal: "terminated", ScopeEnded: true}
		}
		return []shimwire.Frame{shimwire.LauncherStopResult{ID: command.ID, OK: true, ScopeEnded: true}, state}
	}
	return nil
}

func (g *rig) launcherStart(token claim.Token, generation uint64) (shimwire.LauncherStart, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, frame := range g.commands[token] {
		if start, ok := frame.(shimwire.LauncherStart); ok && start.Generation == generation {
			return start, true
		}
	}
	return shimwire.LauncherStart{}, false
}

func (g *rig) gitHubSent(token claim.Token) (refreshes []shimwire.LauncherRefreshGitHub, startedAfter bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, frame := range g.commands[token] {
		switch frame := frame.(type) {
		case shimwire.LauncherRefreshGitHub:
			refreshes = append(refreshes, frame)
		case shimwire.LauncherStart:
			startedAfter = len(refreshes) != 0
		}
	}
	return refreshes, startedAfter
}

// spec is a spawn spec of the issue's role at generation.
func (g *rig) spec(issue string, role claim.Role, generation uint64) runtime.SpawnSpec {
	g.t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		g.t.Fatal(err)
	}
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		g.t.Fatal(err)
	}
	dir := g.t.TempDir()
	rolePrompt := filepath.Join(dir, "role.md")
	if err := os.WriteFile(rolePrompt, []byte("You are the "+string(role)+".\n"), 0o600); err != nil {
		g.t.Fatal(err)
	}
	return runtime.SpawnSpec{
		Claim: token, Project: project, Tree: testTree, Issue: issue, Role: role, Generation: generation,
		BootToken: fmt.Sprintf("boot-%s-g%d", token, generation), Backend: runtime.BackendOmp,
		Prompt:     runtime.PromptParts{RolePromptPaths: []string{rolePrompt}, Addressing: "Legion addressing: notifications.role." + string(token)},
		Repository: ghrepo.MustParse("sjawhar/legion-smoke"), DefaultBranch: "main",
	}
}

// controllerSpec is the spec of the project's controller at generation: its claim is on no issue and no tree, and it
// works no repository.
func (g *rig) controllerSpec(generation uint64) runtime.SpawnSpec {
	g.t.Helper()
	spec := g.spec(testIssue, claim.RoleTester, generation)
	spec.Claim = claim.ControllerToken(spec.Project)
	spec.Role, spec.Issue, spec.Tree = claim.RoleController, "", ""
	spec.Repository, spec.DefaultBranch = ghrepo.Repository{}, ""
	spec.BootToken = fmt.Sprintf("boot-%s-g%d", spec.Claim, generation)
	spec.Prompt.Addressing = "Legion addressing: notifications.role." + string(spec.Claim)
	return spec
}

// owner is the live owner record of the issue's actor.
func (g *rig) owner(issue string) Owner {
	g.t.Helper()
	owner, ok, err := g.owners.Live(g.ctx, OwnerIssue, issue)
	if err != nil || !ok {
		g.t.Fatalf("the owner record of %s: %v (found %t)", issue, err, ok)
	}
	return owner
}

// actorState is Agent Substrate's state of the actor, or false when it holds none.
func (g *rig) actorState(owner Owner) (substrate.Actor, bool) {
	g.t.Helper()
	actor, err := g.client.GetActor(g.ctx, substrate.Ref{Atespace: owner.Atespace, Name: owner.Name})
	if err != nil {
		return substrate.Actor{}, false
	}
	return actor, actor.UID == owner.UID
}
