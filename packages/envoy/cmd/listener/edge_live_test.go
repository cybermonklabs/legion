//go:build natslive

package main

// The edge listener under its rendered grant, on the hub's NATS image: every user of these servers
// is an nkey user held to a grant of natsgrant's, as a hub renders its static users (natsgrant.Edge
// for the edge listener; infra/core.EdgePermissions wraps the same lists, and
// TestEdgePermissionsAreTheEdgeGrant there holds the two equal), and no client is admitted without
// a credential.
//
// The rows of the default grant set share one hub while they run (sharedEdgeLiveRig), so the rows of
// one test binary that run together start one container between them. They share no state on it:
// each row's edge listener runs as a machine and a user of its own, and its sessions, its role and
// its observer's subjects are its own, all named from its test name. A row whose state cannot be
// its own keeps a hub of its own (newEdgeLiveRig): the spent-proof row, which leaves a bucket of the
// stream's account for a shared listener to make; the row whose grant leaves out the edge's inbox
// prefix; and TestAnEdgeRoleMessageReachesNoHolderOfAnotherProjectsRole, whose shared listener's
// role lane would take every role message on the hub, which
// TestARoleHeldAtTheEdgeIsReachedThroughASharedListener proves no listener takes while none runs.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	// edgeLiveMachine is the edge listener's machine id on a hub of a row's own, the one its user's
	// grant is rendered for.
	edgeLiveMachine = "example-edge-a"
	// edgeLiveSession is the edge session a row on a hub of its own registers.
	edgeLiveSession = "ses_edge_a"
	// edgeLiveOtherSession is a second session of the edge's person on a hub of a row's own.
	edgeLiveOtherSession = "ses_edge_b"
	// edgeLiveRole is the role the edge session claims on a hub of a row's own: a Legion role of the
	// edge's project, in the new form, which the claim route takes (contracts.RoleProject).
	edgeLiveRole = "PRIV.legion-priv-reviewer"
)

// edgeServerViolation matches a permissions violation nats-server logs, capturing the nkey of the
// user whose connection met it, when the line names one, its kind and the subject it names. The
// server names each client's user in the lines it logs about the client ("$G/nkey:U…", nats-server
// v2.15.1 client.go), ahead of the violation.
var edgeServerViolation = regexp.MustCompile(`(?:nkey:([A-Z0-9]+)" - )?(Publish|Subscription) Violation - .*?Subject "([^"]*)"`)

// edgeLiveGrant is the edge listener's grant for edgeLiveMachine and edgeProject (natsgrant.Edge).
func edgeLiveGrant(t *testing.T) natsgrant.Permissions {
	t.Helper()
	grant, err := natsgrant.Edge(edgeLiveMachine, []string{edgeProject})
	if err != nil {
		t.Fatalf("the edge's grant: %v", err)
	}
	return grant
}

// edgeLiveHub is one hub-image server whose only users are nkey users, each held to a grant of
// natsgrant's as a hub renders its static users, with each user's seed and public key, and the
// client of Dispatch's user on it, which created the stream as Dispatch's server does.
type edgeLiveHub struct {
	server interface {
		Logs(context.Context) (io.ReadCloser, error)
	}
	uri      string
	seeds    map[string]string
	publics  map[string]string
	dispatch *bus.Client
}

// startEdgeLiveHub starts a server whose users are grants, by name. The user dispatch names
// creates the stream, as Dispatch's server does, and makes buckets: the edge's grant creates and
// raises no bucket's stream, so an edge listener finds each bucket the shared listeners made at
// their start, and Dispatch's user, whose grant holds each one's create, makes them here before
// any edge starts.
func startEdgeLiveHub(t testing.TB, grants map[string]natsgrant.Permissions, dispatch string, buckets []string) edgeLiveHub {
	t.Helper()
	hub := edgeLiveHub{seeds: map[string]string{}, publics: map[string]string{}}
	var static []testnats.StaticUser
	for _, name := range slices.Sorted(maps.Keys(grants)) {
		seed, public := testnats.User(t)
		hub.seeds[name], hub.publics[name] = seed, public
		grant := grants[name]
		static = append(static, testnats.StaticUser{NKey: public, Publish: grant.Publish, Subscribe: grant.Subscribe})
	}
	hub.server, hub.uri = testnats.StartImageConfig(t, testnats.HubImage, testnats.GrantedUsersConfig(static...), []string{"-js"}, false)
	dispatchSeed := hub.seeds[dispatch]
	client, err := bus.ConnectOwningStream([]string{hub.uri}, heldClient(t, bus.WithName(dispatch), bus.WithEnvironment(testnats.SeedOnly(dispatchSeed)))...)
	if err != nil {
		t.Fatalf("Dispatch's user creates the stream: %v", err)
	}
	t.Cleanup(client.Close)
	hub.dispatch = client
	for _, bucket := range buckets {
		if _, err := testJetStream(t, client.Conn).CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bucket, Storage: natsgo.FileStorage}); err != nil {
			t.Fatalf("Dispatch's user makes the %s bucket: %v", bucket, err)
		}
	}
	return hub
}

// violations is every permissions violation the server has logged, as kind and subject.
func (h edgeLiveHub) violations(t *testing.T) [][]string {
	t.Helper()
	var found [][]string
	for _, match := range h.loggedViolations(t) {
		found = append(found, match[2:])
	}
	return found
}

// violationsOf is every permissions violation the server has logged on a connection of one of the
// users names names, or in a line that names no user, as the user's name ("" for none), the kind and
// the subject: on a hub rows share, the violations one row's users may have met.
func (h edgeLiveHub) violationsOf(t *testing.T, names ...string) [][]string {
	t.Helper()
	byPublic := map[string]string{}
	for _, name := range names {
		public := h.publics[name]
		if public == "" {
			t.Fatalf("the hub has no user %s", name)
		}
		byPublic[public] = name
	}
	var found [][]string
	for _, match := range h.loggedViolations(t) {
		if name, ours := byPublic[match[1]]; ours || match[1] == "" {
			found = append(found, []string{name, match[2], match[3]})
		}
	}
	return found
}

// loggedViolations is each permissions violation in the server's log, as edgeServerViolation
// matches it: the nkey of the user that met it, its kind and its subject.
func (h edgeLiveHub) loggedViolations(t *testing.T) [][]string {
	t.Helper()
	logs, err := h.server.Logs(context.Background())
	if err != nil {
		t.Fatalf("read the server's log: %v", err)
	}
	defer logs.Close()
	text, err := io.ReadAll(logs)
	if err != nil {
		t.Fatalf("read the server's log: %v", err)
	}
	return edgeServerViolation.FindAllStringSubmatch(string(text), -1)
}

// edgeLiveUsers is the users of an edge live hub: the edge listeners' users in edges, by name, which
// run as machines; Dispatch's; a shared listener's (natsgrant.ListenerHost); and the observer,
// which stands in for the relay socket's serving replica: it reads the sessions' relay subjects and
// answers on whatever reply subject a frame names. An edge listener's frames name a relay receipt
// (bus.RelayReplyPrefix), which the serving replica's grant publishes, and its connection probe
// names the edge's own inbox, under each of machines' inbox prefix.
func edgeLiveUsers(edges map[string]natsgrant.Permissions, machines ...string) map[string]natsgrant.Permissions {
	observer := natsgrant.Permissions{Publish: []string{natsgo.InboxPrefix + ">", bus.RelayReplyPrefix + ">"}, Subscribe: []string{bus.DeliverSubjectPrefix + "*"}}
	for _, machine := range machines {
		observer.Publish = append(observer.Publish, natsgrant.EdgeInboxPrefix(machine)+".>")
	}
	users := map[string]natsgrant.Permissions{
		"example-dispatch": natsgrant.Dispatch("example-dispatch"),
		"shared":           natsgrant.ListenerHost("example-shared"),
		"observer":         observer,
	}
	maps.Copy(users, edges)
	return users
}

// edgeLiveSharedRows are the rows that share the hub of the default grant set (sharedEdgeLiveRig),
// by test name. The hub renders a user for each one's edge listener when it starts, so a row runs on
// it only once it is named here. No row of it but TestARoleHeldAtTheEdgeIsReachedThroughASharedListener
// starts a shared listener, whose role lane would take every role message on the hub: that row
// proves that a role message published while no shared listener runs on its hub is taken by no one.
var edgeLiveSharedRows = []string{
	"TestTheEdgeStartsAndServesUnderItsRenderedGrant/under_its_grant",
	"TestARoleHeldAtTheEdgeIsReachedThroughASharedListener",
	"TestAnEdgeSessionTakesARoleAnotherSessionHolds",
	"TestAnEdgeSessionIsRelayedARoleMessageWhoseRoleAnotherSessionHolds",
}

// edgeLiveRowKey is a short key of the row named name, read from its test name, which names the
// machine its edge listener runs as, its sessions and its role on the shared hub.
func edgeLiveRowKey(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:4])
}

// edgeLiveRowMachine is the machine the edge listener of the row named name runs as on the shared
// hub, and the name of its user there.
func edgeLiveRowMachine(name string) string {
	return "edge-" + edgeLiveRowKey(name)
}

// edgeLiveShared is the hub the rows of the default grant set share (sharedEdgeLiveHub) while any
// of them runs: the first row to take it starts it, and the last to give it back stops it.
var edgeLiveShared struct {
	sync.Mutex
	holders int
	hub     edgeLiveHub
	starter *edgeLiveHubStarter
}

// edgeLiveHubStarter stands in for the row that starts the shared hub (edgeLiveShared), whose
// container and Dispatch client outlive that row: the cleanups the start registers wait here, and
// run when the last row holding the hub gives it back, as that row's, which TB then is, so what they
// report is reported on a row still running.
type edgeLiveHubStarter struct {
	testing.TB
	cleanups []func()
}

func (s *edgeLiveHubStarter) Cleanup(clean func()) { s.cleanups = append(s.cleanups, clean) }

// Deadline is the deadline of the row the starter stands in for, so the hub's start waits as long as
// that row may run.
func (s *edgeLiveHubStarter) Deadline() (time.Time, bool) {
	timed, ok := s.TB.(interface{ Deadline() (time.Time, bool) })
	if !ok {
		return time.Time{}, false
	}
	return timed.Deadline()
}

// run runs the cleanups the start registered, the most recent first, as testing does, as t's.
func (s *edgeLiveHubStarter) run(t testing.TB) {
	s.TB = t
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
}

// sharedEdgeLiveHub is the hub the rows of the default grant set share, which t holds until it ends:
// its users are edgeLiveUsers with the edge's grant (natsgrant.Edge) for each row of
// edgeLiveSharedRows, as that row's machine (edgeLiveRowMachine), and Dispatch's user has made every
// listener bucket. A start that fails tears down what it set up at once.
func sharedEdgeLiveHub(t *testing.T) edgeLiveHub {
	t.Helper()
	edgeLiveShared.Lock()
	defer edgeLiveShared.Unlock()
	if edgeLiveShared.holders == 0 {
		edges := map[string]natsgrant.Permissions{}
		var machines []string
		for _, row := range edgeLiveSharedRows {
			machine := edgeLiveRowMachine(row)
			if _, taken := edges[machine]; taken {
				t.Fatalf("two rows of the shared hub have the machine %s: give one another test name", machine)
			}
			grant, err := natsgrant.Edge(machine, []string{edgeProject})
			if err != nil {
				t.Fatalf("the edge's grant for %s: %v", machine, err)
			}
			edges[machine] = grant
			machines = append(machines, machine)
		}
		starter := &edgeLiveHubStarter{TB: t}
		started := false
		defer func() {
			if !started {
				starter.run(t)
			}
		}()
		edgeLiveShared.hub = startEdgeLiveHub(starter, edgeLiveUsers(edges, machines...), "example-dispatch", bus.ListenerBuckets())
		edgeLiveShared.starter = starter
		started = true
	}
	edgeLiveShared.holders++
	t.Cleanup(func() {
		edgeLiveShared.Lock()
		defer edgeLiveShared.Unlock()
		edgeLiveShared.holders--
		if edgeLiveShared.holders > 0 {
			return
		}
		starter := edgeLiveShared.starter
		edgeLiveShared.hub, edgeLiveShared.starter = edgeLiveHub{}, nil
		starter.run(t)
	})
	return edgeLiveShared.hub
}

// edgeLiveRig is one hub of the users a row names (edgeLiveHub), the row's own names on it, and the
// broker the edge listener asks about its callers' tokens.
type edgeLiveRig struct {
	edgeLiveHub
	broker *ciphertokentest.StubBroker
	caller *ciphertokentest.Caller
	token  string
	// otherToken is otherSession's broker token, as token is session's.
	otherToken string
	binary     string
	// machine is the machine the edge listener runs as, and edgeUser the hub's name of its user.
	machine, edgeUser string
	// session is the edge session the row registers, and otherSession a second session of the
	// edge's person, which holds a role the edge session then takes, or which holds a role a
	// message on the edge session's subject is of. role is the role they claim: a Legion role of the
	// edge's project, in the new form, which the claim route takes (contracts.RoleProject).
	session, otherSession, role string
}

// newEdgeLiveRig starts a hub of the row's own whose users are edgeLiveUsers with the edge
// listener's, holding edge (natsgrant.Edge unless a row changes it), as edgeLiveMachine. Dispatch's
// user creates the stream, as Dispatch's server does, and every listener bucket. The broker says the
// edge sessions' tokens are named tokens of the edge's project.
func newEdgeLiveRig(t *testing.T, edge natsgrant.Permissions) *edgeLiveRig {
	t.Helper()
	return newEdgeLiveRigWithBuckets(t, edge, bus.ListenerBuckets())
}

// newEdgeLiveRigWithBuckets is newEdgeLiveRig with Dispatch's user making buckets alone of the
// listener buckets, so a row can leave one for a shared listener's start to make.
func newEdgeLiveRigWithBuckets(t *testing.T, edge natsgrant.Permissions, buckets []string) *edgeLiveRig {
	t.Helper()
	rig := &edgeLiveRig{
		edgeLiveHub: startEdgeLiveHub(t, edgeLiveUsers(map[string]natsgrant.Permissions{"edge": edge}, edgeLiveMachine), "example-dispatch", buckets),
		binary:      cmdtest.Build(t, "envoy-listener"),
		machine:     edgeLiveMachine, edgeUser: "edge",
		session: edgeLiveSession, otherSession: edgeLiveOtherSession, role: edgeLiveRole,
	}
	rig.trustSessions(t)
	return rig
}

// sharedEdgeLiveRig is a row of the default grant set on the hub such rows share
// (sharedEdgeLiveHub), under names of its own read from its test name (edgeLiveRowKey): its edge
// listener's machine and user, its two sessions and its role. The broker says its sessions' tokens
// are named tokens of the edge's project.
func sharedEdgeLiveRig(t *testing.T) *edgeLiveRig {
	t.Helper()
	if !slices.Contains(edgeLiveSharedRows, t.Name()) {
		t.Fatalf("%s is no row of edgeLiveSharedRows, whose users the shared hub renders when it starts", t.Name())
	}
	key := edgeLiveRowKey(t.Name())
	machine := edgeLiveRowMachine(t.Name())
	rig := &edgeLiveRig{
		edgeLiveHub: sharedEdgeLiveHub(t),
		binary:      cmdtest.Build(t, "envoy-listener"),
		machine:     machine, edgeUser: machine,
		session: "ses_edge_" + key, otherSession: "ses_edge_" + key + "_b", role: edgeProject + ".legion-priv-" + key,
	}
	rig.trustSessions(t)
	return rig
}

// trustSessions gives the rig the broker the edge listener asks about its callers' tokens, which says
// the tokens of session and otherSession are named tokens of the edge's project.
func (r *edgeLiveRig) trustSessions(t *testing.T) {
	t.Helper()
	r.broker = ciphertokentest.NewStubBroker(t)
	r.caller = ciphertokentest.NewCaller(t)
	r.token = "access-token-of-the-edge-session"
	r.otherToken = "access-token-of-the-other-edge-session"
	for token, session := range map[string]string{r.token: r.session, r.otherToken: r.otherSession} {
		r.broker.Says(token, ciphertoken.Introspection{
			Active:       true,
			Session:      session,
			Person:       "outside-person@example.test",
			ProjectScope: ciphertoken.ProjectScopeNamed,
			Projects:     []string{edgeProject},
			ClientID:     ciphertoken.ExchangeClientID,
			Thumbprint:   r.caller.JKT(),
			ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		})
	}
}

// startEdge starts the edge listener as its user, an edge listener of edgeProject.
func (r *edgeLiveRig) startEdge(t *testing.T) *listenerProcess {
	t.Helper()
	return startEdgeListenerProcess(t, r.binary, r.uri, r.machine, edgeProject, r.broker.Server.URL, edgeAccountToken, bus.NkeySeedEnvVar+"="+r.seeds[r.edgeUser])
}

// startShared starts a shared listener as its own user, one no session shares.
func (r *edgeLiveRig) startShared(t *testing.T) *listenerProcess {
	t.Helper()
	return startListenerProcess(t, r.binary, r.uri, "example-shared", bus.NkeySeedEnvVar+"="+r.seeds["shared"])
}

// connect connects to the server as the user name names, waiting out a connect that timed out
// (testnats.AwaitConnectSeed).
func (r *edgeLiveRig) connect(t *testing.T, name string) *natsgo.Conn {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, r.uri, r.seeds[name])
	if err != nil {
		t.Fatalf("connect as the %s user: %v", name, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// observe stands the observer in for session's relay socket, on a connection of its own: it
// answers each frame on its relay subject received and done, and the connection probe done, at
// once, as a session answers them (startSessionStandInOn).
func (r *edgeLiveRig) observe(t *testing.T, session string) *sessionStandIn {
	t.Helper()
	return startSessionStandInOn(t, r.connect(t, "observer"), session, answerDone)
}

// call sends a /v1 request to the edge listener under the edge session's broker token, signed as
// its real client signs one, and returns the status and body it answered.
func (r *edgeLiveRig) call(t *testing.T, edge *listenerProcess, method, path, body string) (int, string) {
	t.Helper()
	return r.callAs(t, edge, r.token, method, path, body)
}

// callAs is call under the broker token token. The request carries the shared wait's context
// (testwait.Context), so one the listener never answers ends where the wait does, and it has no
// bound of its own.
func (r *edgeLiveRig) callAs(t *testing.T, edge *listenerProcess, token, method, path, body string) (int, string) {
	t.Helper()
	origin := "http://127.0.0.1:" + strconv.Itoa(edge.port)
	signed := r.caller.Signed(t, method, origin+path, token)
	request, err := http.NewRequestWithContext(testwait.Context(t), method, origin+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", signed.Header.Get("Authorization"))
	request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(answer)
}

// mustCall is call, requiring a 2xx.
func (r *edgeLiveRig) mustCall(t *testing.T, edge *listenerProcess, method, path, body string) string {
	t.Helper()
	return r.mustCallAs(t, edge, r.token, method, path, body)
}

// mustCallAs is callAs, requiring a 2xx.
func (r *edgeLiveRig) mustCallAs(t *testing.T, edge *listenerProcess, token, method, path, body string) string {
	t.Helper()
	status, answer := r.callAs(t, edge, token, method, path, body)
	if status < 200 || status > 299 {
		t.Fatalf("%s %s: %d %s\n%s", method, path, status, answer, edge.Output.String())
	}
	return answer
}

// register registers the edge session through the edge listener with consumer delivery, and
// requires the answer to be consumer delivery on the session's relay subject.
func (r *edgeLiveRig) register(t *testing.T, edge *listenerProcess) {
	t.Helper()
	r.registerAs(t, edge, r.session, r.token)
}

// registerAs is register for session, under its broker token token.
func (r *edgeLiveRig) registerAs(t *testing.T, edge *listenerProcess, session, token string) {
	t.Helper()
	answer := r.mustCallAs(t, edge, token, http.MethodPost, "/v1/interests/subscribe",
		`{"session_id":"`+session+`","topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"edge-epoch"}}`)
	if !strings.Contains(answer, `"mode":"consumer"`) || !strings.Contains(answer, `"subject":"`+bus.DeliverSubject(session)+`"`) {
		t.Fatalf("session %s's registration was not answered consumer delivery on its relay subject: %s", session, answer)
	}
}

// requireRoleHolder requires the edge listener's role lookup to name holder as the rig's role's live
// holder.
func (r *edgeLiveRig) requireRoleHolder(t *testing.T, edge *listenerProcess, holder string) {
	t.Helper()
	answer := r.mustCall(t, edge, http.MethodGet, "/v1/roles/"+r.role, "")
	var read struct {
		Holder string `json:"holder"`
	}
	if err := json.Unmarshal([]byte(answer), &read); err != nil {
		t.Fatalf("decode the role lookup %s: %v", answer, err)
	}
	if read.Holder != holder {
		t.Fatalf("role %s is held by %q, want %s: %s", r.role, read.Holder, holder, answer)
	}
}

// roleClaim is the body of a hard claim of the rig's role by session.
func (r *edgeLiveRig) roleClaim(session string) string {
	return `{"session_id":"` + session + `","role":"` + r.role + `"}`
}

// The edge listener connects as its user, rendered from natsgrant.Edge, starts, registers a
// session under a broker token of its project, gives it a consumer and relays a send to it on the
// session's relay subject, whose frame the observer answers on the reply subject the frame names.
// The observer answers the send's connection probe at once, as a session does, so the send reads
// the session connected on its answer. The session sends to itself and names itself the sender
// (source_session), as a send made under its token names it.
// The server refuses the edge nothing: a publish the edge's own user is refused, made last, is the
// one violation the server logs on a connection of any user the row uses, which shows the log is
// read. The server names the user in each line, so the row reads the violations of its edge user
// (its edge listener and its probe), of its observer and of Dispatch's user, whose client the hub
// holds: the observer and Dispatch are users every row of the shared hub has, so a violation of
// either is a defect whichever row met it, and a line that names no user may be any of them. The
// other rows' edge users are theirs to read. Without the edge's own inbox prefix in its grant the
// start ends, naming the prefix, since every reply the listener asks for comes under it: that
// start's read of the stream draws no answer, and ends at the deployed bound (edgeStreamRead),
// which the row's held start clock reaches without waiting it out.
func TestTheEdgeStartsAndServesUnderItsRenderedGrant(t *testing.T) {
	t.Parallel()
	t.Run("under its grant", func(t *testing.T) {
		rig := sharedEdgeLiveRig(t)
		edge := rig.startEdge(t)
		edge.waitHealthy(t)
		standIn := rig.observe(t, rig.session)
		rig.register(t, edge)
		rig.mustCall(t, edge, http.MethodPost, "/v1/messages/send", `{"target_session":"`+rig.session+`","source_session":"`+rig.session+`","message":"example message to the edge"}`)
		item := standIn.receive(t, 1)[0].item
		if item.PayloadSummary != "example message to the edge" || !slices.Contains(contracts.TopicForms(contracts.LegacyAgentSubject(rig.session)), item.Topic) {
			t.Fatalf("the relay frame carries %q on %s, want the send on the session's agent subject", item.PayloadSummary, item.Topic)
		}

		// The violation provoked last, by the edge's own user: the server logs it, so a reading that
		// finds it and nothing else of the row's users saw the server refuse the edge listener, its
		// observer and Dispatch's client nothing.
		const provoked = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
		probe := rig.connect(t, rig.edgeUser)
		if err := probe.Publish(provoked, nil); err != nil {
			t.Fatal(err)
		}
		_ = probe.FlushWithContext(testnats.Context(t))
		users := []string{rig.edgeUser, "observer", "example-dispatch"}
		logged := testwait.Until(t, "the server to log its refusal of "+provoked+" under the edge's user", func() ([][]string, bool) {
			logged := rig.violationsOf(t, users...)
			return logged, slices.ContainsFunc(logged, func(v []string) bool { return v[0] == rig.edgeUser && v[2] == provoked })
		})
		for _, v := range logged {
			if v[0] != rig.edgeUser || v[2] != provoked {
				t.Fatalf("the server refused %s %s on a connection of the hub's user %q, one this row uses:\n%s", v[1], v[2], v[0], edge.Output.String())
			}
		}
	})
	t.Run("without its inbox prefix", func(t *testing.T) {
		grant := edgeLiveGrant(t)
		prefix := natsgrant.EdgeInboxPrefix(edgeLiveMachine)
		grant.Subscribe = slices.DeleteFunc(slices.Clone(grant.Subscribe), func(entry string) bool { return entry == prefix+".>" })
		if len(grant.Subscribe) != 2 {
			t.Fatalf("the edge's grant does not subscribe %s.>: %v", prefix, grant.Subscribe)
		}
		rig := newEdgeLiveRig(t, grant)
		// Main's start step runs in this process (openListenerBus, as start_credential_wait_test.go
		// runs it) against the row's own hub, on a held start clock (heldStart), so the deployed
		// 10 s read (edgeStreamRead) is the clock moved to its deadline and costs no wall time. What
		// a built binary's run also checked, and this does not: main's reading of the environment
		// into the edge's configuration and grant, and the process's own exit; the other rows that
		// run the binary (startEdge) hold the first, and the step's exit call stands in for the
		// second.
		run := newListenerStartRun(t)
		seed := rig.seeds[rig.edgeUser]
		start, clock := heldStart(t, seed)
		edge, err := newEdgeGrant(rig.machine, []string{edgeProject}, metrics.New())
		if err != nil {
			t.Fatalf("the edge listener's grant: %v", err)
		}
		cfg := config.Service{MachineID: rig.machine, NATSURLs: []string{rig.uri}, NATSReplicas: 1, EdgeProjects: []string{edgeProject}}
		run.beginStep(cfg, edge, start, clock, testnats.SeedOnly(seed))
		read := run.nextRead(t, clock)
		if read.at != 0 || read.wait != edgeStreamRead {
			t.Fatalf("the edge listener's read of the stream armed a deadline %s ahead at %s on the start's clock, want %s ahead at its first try", read.wait, read.at, edgeStreamRead)
		}
		read.end()
		got, waits := run.finish(t, clock, edgeStreamRead)
		if len(waits) != 0 || got.took != edgeStreamRead {
			t.Fatalf("the edge listener's start waited %v between its tries and ended %s after its first try on its clock, want an end at the read's deadline, %s, with no wait: error %v", waits, got.took, edgeStreamRead, got.err)
		}
		if !slices.Equal(got.exited.codes, []int{1}) {
			t.Fatalf("main's step called its exit with %v under a grant without its inbox prefix, want once, with 1: %v", got.exited.codes, got.err)
		}
		// The start's own refusal, the one line the step ends the process with.
		line := got.exited.atExit
		refusal := "connect to NATS and reconcile the " + bus.Stream + " stream: "
		if strings.Count(line, "\n") != 1 || !strings.Contains(line, refusal) || !strings.Contains(line, prefix) {
			t.Fatalf("the edge listener's start did not end, in one line, with %q naming %s; its last line was %q", refusal, prefix, line)
		}
		t.Logf("the start ended: %s", strings.TrimSuffix(line, "\n"))
	})
}

// edgeRoleEnvelope is a role message on topic, as a publisher sends one.
func edgeRoleEnvelope(topic, summary string) contracts.Envelope {
	eventID := id.New()
	return contracts.Envelope{
		EventID:        eventID,
		Source:         "envoy",
		SourceEventID:  eventID,
		Topic:          topic,
		DedupeKey:      "edge-role-" + eventID,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: summary,
		Payload:        `{"text":"` + summary + `"}`,
		TraceID:        id.New(),
	}
}

// A shared listener that takes no broker tokens makes the spent-proof bucket at its start, so an
// edge listener, whose grant creates no bucket, starts against it. The rig's Dispatch user makes
// every listener bucket but that one; the shared listener starts first, with no broker URL, and
// leaves bus.DPoPProofBucket in place at the configuration a broker-token listener makes
// (ensureSpentProofBucket): file storage, one copy at this rig's count, one value per key and
// spentProofRetention as its age. The edge then starts, and registers its session under a broker
// token, which records the token's proof in that bucket. The row keeps a hub of its own: the bucket
// it leaves out is the stream account's, which every listener on a hub shares.
func TestASharedListenerMakesTheSpentProofBucketAnEdgeListenerStartsAgainst(t *testing.T) {
	t.Parallel()
	buckets := slices.DeleteFunc(bus.ListenerBuckets(), func(bucket string) bool { return bucket == bus.DPoPProofBucket })
	rig := newEdgeLiveRigWithBuckets(t, edgeLiveGrant(t), buckets)
	shared := rig.startShared(t)
	shared.waitHealthy(t)
	info, err := rig.dispatch.JS().StreamInfo("KV_"+bus.DPoPProofBucket, natsgo.Context(testnats.Context(t)))
	if err != nil {
		t.Fatalf("the shared listener's start left no %s bucket: %v\n%s", bus.DPoPProofBucket, err, shared.Output.String())
	}
	got := fmt.Sprintf("storage %s, %d copies, %d per key, max age %s", info.Config.Storage, info.Config.Replicas, info.Config.MaxMsgsPerSubject, info.Config.MaxAge)
	want := fmt.Sprintf("storage %s, 1 copies, 1 per key, max age %s", natsgo.FileStorage, spentProofRetention)
	if got != want {
		t.Fatalf("the %s bucket the shared listener made is %s, want %s", bus.DPoPProofBucket, got, want)
	}

	edge := rig.startEdge(t)
	edge.waitHealthy(t)
	rig.register(t, edge)
}

// An edge session claims a role of its project. A message published on the role's subject while
// no shared listener runs is taken by no one: the edge listener subscribes no role lane, so it
// takes no share of any role's messages. Once a shared listener runs, as its own user, the next
// message is taken from the role lane by it, which resolves the edge session as the holder and
// forwards the message to the session's agent subject, and the edge listener relays it to the
// session. So the first frame the session is relayed is that second message: had the edge taken
// the first, the first frame would be the first message. On the shared hub no other row starts a
// shared listener (edgeLiveSharedRows), so none runs there before this row's.
func TestARoleHeldAtTheEdgeIsReachedThroughASharedListener(t *testing.T) {
	t.Parallel()
	rig := sharedEdgeLiveRig(t)
	edge := rig.startEdge(t)
	edge.waitHealthy(t)
	standIn := rig.observe(t, rig.session)
	rig.register(t, edge)
	rig.mustCall(t, edge, http.MethodPost, "/v1/roles/set", rig.roleClaim(rig.session))

	if err := rig.dispatch.Publish(edgeRoleEnvelope(contracts.RoleTopicPrefix+rig.role, "before a shared listener runs")); err != nil {
		t.Fatalf("publish the role message: %v", err)
	}

	shared := rig.startShared(t)
	shared.waitHealthy(t)
	shared.WaitForOutput(t, `"msg":"role lane subscribed"`)
	const summary = "through the shared listener"
	if err := rig.dispatch.Publish(edgeRoleEnvelope(contracts.RoleTopicPrefix+rig.role, summary)); err != nil {
		t.Fatalf("publish the role message: %v", err)
	}
	item := standIn.receive(t, 1)[0].item
	if item.PayloadSummary != summary || item.Topic != contracts.RoleTopicPrefix+rig.role {
		t.Fatalf("the edge session was relayed %q on %s, want %q on %s", item.PayloadSummary, item.Topic, summary, contracts.RoleTopicPrefix+rig.role)
	}
}

// An edge session takes a role another session of the edge holds. A claim that takes a role from
// another session writes a takeover record on the takeover lane first (publishTakeover), and the
// edge's grant publishes no takeover lane (natsgrant.Edge), so an edge listener writes none: the
// claim lands, answered 200, and the role lookup names the claimant. A record the edge had tried to
// write would be refused by the server, and the claim answered 503 with nothing written
// (errTakeoverUnrecorded).
func TestAnEdgeSessionTakesARoleAnotherSessionHolds(t *testing.T) {
	t.Parallel()
	rig := sharedEdgeLiveRig(t)
	edge := rig.startEdge(t)
	edge.waitHealthy(t)
	rig.register(t, edge)
	rig.registerAs(t, edge, rig.otherSession, rig.otherToken)
	rig.mustCallAs(t, edge, rig.otherToken, http.MethodPost, "/v1/roles/set", rig.roleClaim(rig.otherSession))
	rig.requireRoleHolder(t, edge, rig.otherSession)

	status, answer := rig.call(t, edge, http.MethodPost, "/v1/roles/set", rig.roleClaim(rig.session))
	if status != http.StatusOK {
		t.Fatalf("session %s's claim of role %s from %s answered %d %s, want 200:\n%s", rig.session, rig.role, rig.otherSession, status, answer, edge.Output.String())
	}
	rig.requireRoleHolder(t, edge, rig.session)
}

// A role message on an edge session's own subject whose role another session holds reaches the
// edge session. A shared listener's session relay copies such a frame to the role's kept lane and
// acknowledges it rather than sending it (sessionRelays.takeOverFrame), and the edge's grant
// publishes no kept role lane (natsgrant.Edge), so an edge listener takes no frame: the frame goes
// to the session as every frame does. A copy the edge had tried to make would be refused by the
// server, and the frame given back to it at every delivery, never sent. Dispatch's user stands in
// for the shared listener that forwarded the message to the session's subject while the session
// held the role (TestARoleHeldAtTheEdgeIsReachedThroughASharedListener), on the subject and with
// the role topic that forward carries.
func TestAnEdgeSessionIsRelayedARoleMessageWhoseRoleAnotherSessionHolds(t *testing.T) {
	t.Parallel()
	rig := sharedEdgeLiveRig(t)
	edge := rig.startEdge(t)
	edge.waitHealthy(t)
	standIn := rig.observe(t, rig.session)
	rig.register(t, edge)
	rig.registerAs(t, edge, rig.otherSession, rig.otherToken)
	rig.mustCallAs(t, edge, rig.otherToken, http.MethodPost, "/v1/roles/set", rig.roleClaim(rig.otherSession))
	rig.requireRoleHolder(t, edge, rig.otherSession)

	const summary = "forwarded while the edge session held the role"
	item := edgeRoleEnvelope(contracts.RoleTopicPrefix+rig.role, summary)
	if _, err := rig.dispatch.PublishStoredAck(testnats.Context(t), contracts.LegacyAgentSubject(rig.session), item, item.DedupeKey); err != nil {
		t.Fatalf("store the role message on session %s's subject: %v", rig.session, err)
	}
	relayed := standIn.receive(t, 1)[0].item
	if relayed.PayloadSummary != summary || relayed.Topic != contracts.RoleTopicPrefix+rig.role {
		t.Fatalf("session %s was relayed %q on %s, want %q on %s", rig.session, relayed.PayloadSummary, relayed.Topic, summary, contracts.RoleTopicPrefix+rig.role)
	}
	if output := edge.Output.String(); strings.Contains(output, "gave a role message back to the server") {
		t.Fatalf("the edge listener gave the role message back to the server:\n%s", output)
	}
}
