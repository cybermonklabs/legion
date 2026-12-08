//go:build natslive

package main

// edge_agent_token_rig_test.go is the rig of the edge listener that admits a Dispatch agent token:
// every piece is the one a deployment runs, started from its settings, with stand-ins only for
// Dispatch and the platform's token issuer.
//
//   - The hub is the in-process nats-server with the real auth service in front of it
//     (testnats.StartWithCalloutServer, natscallout.Start), as testnatscallout runs it, listing a
//     listener entry for each shared listener and an edge-session entry, which names no project,
//     for each edge replica. The service asks the stand-in Dispatch about each edge connection's
//     agent token (natscallout.Deps.AgentTokens, an agenttoken.Admission) and gives each edge user
//     a life of edgeAgentUserLife (natscallout.Deps.EdgeSessionLife), so a row sees users decided
//     again within its run.
//   - Dispatch is a stand-in answering GET /api/v1/whoami with the body Dispatch writes for an
//     agent token (kind, owner, scopes, token_id, projects), which a row changes at a moment it
//     records.
//   - The shared listener and each edge replica are this build's envoy-listener binary
//     (cmdtest.Build), each started from its environment alone: the shared listener with
//     ENVOY_EDGE_ACCOUNTS, ENVOY_AGENT_TOKEN_DISPATCH_URL and the edge hop's own issuer and
//     audience (ENVOY_EDGE_HOP_OIDC_ISSUER, ENVOY_EDGE_HOP_OIDC_AUDIENCE), an edge with
//     ENVOY_EDGE_UPSTREAM_URL, ENVOY_EDGE_UPSTREAM_TOKEN_FILE, ENVOY_AGENT_TOKEN_DISPATCH_URL,
//     NATS_URLS and NATS_SERVICE_TOKEN_FILE. The edge's upstream is a recording proxy in front of
//     the shared listener, so a row reads every request the edge forwarded.
//   - Every project is public, and the shared listener is the auth service's listener, whose grant
//     reads no envoy_private_projects, unless a row marks projects private
//     (edgeAgentStackOptions.private): then Dispatch's bucket envoy_private_projects holds each
//     one's key, the hub stores each one's events in its private form (edgeAgentHub.inForm), and
//     the shared listener connects as a static user of the hub whose grant also reads that bucket
//     and every project's private form (edgeAgentPrivateListener), so its view reads those
//     projects private and its hold carries their messages in that form.
//   - The client is a websocket and HTTP client of the edge presenting the agent token as its
//     bearer, as packages/envoy-client does where a bearer opens the relay socket.
//
// The listeners run on the machine's own clock with the production timers (the socket's recheck
// every relaySocketCheckDefault, an answer's life agenttoken.AnswerLife, the relaying replica's
// read of the record every 5 s): they are processes, which a test's fake clock cannot reach, and
// the timing rows run in parallel so the state table's wall time is about one minute.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	cipherconfig "github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/privatebucket"
)

// The settings the rows start the listeners with.
const (
	edgeAgentEnvUpstreamURL       = "ENVOY_EDGE_UPSTREAM_URL"
	edgeAgentEnvUpstreamTokenFile = "ENVOY_EDGE_UPSTREAM_TOKEN_FILE"
	edgeAgentEnvDispatchURL       = "ENVOY_AGENT_TOKEN_DISPATCH_URL"
	edgeAgentEnvAccounts          = "ENVOY_EDGE_ACCOUNTS"
	edgeAgentEnvHopIssuer         = "ENVOY_EDGE_HOP_OIDC_ISSUER"
	edgeAgentEnvHopAudience       = "ENVOY_EDGE_HOP_OIDC_AUDIENCE"
	edgeAgentEnvEdgeProjects      = "ENVOY_EDGE_PROJECTS"
)

const (
	// edgeAgentMachineA and edgeAgentMachineB are the two edge replicas, each with an
	// edge-session entry of its own platform account; edgeAgentShared is the shared listener the
	// edges forward to, and edgeAgentOpenShared a second one some rows start open to its callers.
	edgeAgentMachineA   = "example-edge-a"
	edgeAgentMachineB   = "example-edge-b"
	edgeAgentShared     = "example-shared"
	edgeAgentOpenShared = "example-shared-open"
	// edgeAgentHopAudience is the audience of the platform token an edge proves its hop with.
	edgeAgentHopAudience = "envoy-edge-hop"
	// edgeAgentUserLife is the life the hub gives each edge connection's user
	// (natscallout.Deps.EdgeSessionLife): a few seconds, so a row sees each connection decided
	// again within its run.
	edgeAgentUserLife = 3 * time.Second
	// edgeAgentPlatformLife is how long each platform token the rig writes lives: under the hour
	// the auth service allows, and past any run, so no keeper renews it.
	edgeAgentPlatformLife = 50 * time.Minute
	// edgeAgentStopBound is R2's bound: an open stream stops delivering a project's messages
	// within 60 seconds of the change in Dispatch.
	edgeAgentStopBound = 60 * time.Second
)

// edgeAgentAccount is the platform account machine's process presents, to the hub as its NATS
// service token's subject and to the shared listener as its hop token's subject.
func edgeAgentAccount(machine string) string {
	return "system:serviceaccount:example-ns:" + machine
}

// edgeAgentHub is the in-process hub with the real auth service in front of it, its admin user
// (a static user granted every subject both ways, which stores what Dispatch publishes and reads
// what the stream holds), and the service's decision counter and log.
type edgeAgentHub struct {
	server   *testnats.Server
	url      string
	admin    *natsgo.Conn
	js       natsgo.JetStreamContext
	registry *metrics.Registry
	log      *logtest.Buffer
	// services is BROKER_NATS_SERVICES as the hub's service reads it, and tokens the platform
	// token file each machine's process presents, by machine.
	services string
	tokens   map[string]string
	// bucket is envoy_private_projects, which the admin writes as Dispatch does once a row marks
	// a project private (markPrivate), and private each project whose key it put there. Both are
	// written before any listener starts and only read after.
	bucket  natsgo.KeyValue
	private map[string]bool
}

// startEdgeAgentHub starts the hub, listing a listener entry for each of shared and an
// edge-session entry, edge-session/<machine>/*=<account>, for each of edges, with each of static
// a user its own configuration admits beside the admin, and the stream this build configures,
// created by the admin as Dispatch's server creates it.
func startEdgeAgentHub(t *testing.T, dispatch *edgeAgentDispatch, shared, edges []string, static ...testnats.StaticUser) *edgeAgentHub {
	t.Helper()
	var entries []string
	for _, machine := range shared {
		entries = append(entries, "listener/"+machine+"/*="+edgeAgentAccount(machine))
	}
	for _, machine := range edges {
		entries = append(entries, "edge-session/"+machine+"/*="+edgeAgentAccount(machine))
	}
	h := &edgeAgentHub{services: strings.Join(entries, " "), tokens: map[string]string{}, registry: metrics.New(), log: &logtest.Buffer{}, private: map[string]bool{}}
	listed, err := cipherconfig.ParseNATSServices(h.services)
	if err != nil {
		t.Fatalf("the auth service reads BROKER_NATS_SERVICES=%q: %v", h.services, err)
	}
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	everything := []string{">"}
	h.server, h.url = testnats.StartWithCalloutServer(t, keys,
		slices.Concat([]testnats.StaticUser{{NKey: adminKey, Publish: everything, Subscribe: everything}}, static)...)
	dir := t.TempDir()
	write := func(name, text string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return path
	}
	issued := time.Now()
	for _, machine := range slices.Concat(shared, edges) {
		h.tokens[machine] = write(machine+".token", edgeAgentPlatformToken(edgeAgentAccount(machine), issued))
	}
	service, err := natscallout.Start(t.Context(), natscallout.Settings{
		URLs: []string{h.url}, SeedFile: write("service.seed", keys.ServiceSeed),
		IssuerSeedFile: write("issuer.seed", keys.IssuerSeed), XKeySeedFile: write("xkey.seed", keys.XKeySeed), Services: listed,
	}, natscallout.Deps{
		// The platform's verifier in the broker's place: each token the rig wrote names its
		// account unsigned, and the account is taken as its entry lists it, kind and all.
		ServiceToken: func(_ context.Context, raw string) (identity.Caller, error) {
			subject, iat, exp, err := readEdgeAgentPlatformToken(raw)
			if err != nil {
				return identity.Caller{}, err
			}
			for _, entry := range listed {
				if entry.Account.Address == subject {
					return identity.Caller{Account: entry.Account, IssuedAt: iat, Expiry: exp}, nil
				}
			}
			return identity.Caller{}, fmt.Errorf("no entry lists the account %s", subject)
		},
		AgentTokens: agenttoken.New(agenttoken.Options{
			DispatchURL: dispatch.URL(), HTTPClient: dispatch.server.Client(), Clock: clock.Real(),
		}),
		EdgeSessionLife: edgeAgentUserLife,
		Log:             slog.New(slog.NewTextHandler(h.log, nil)),
		Metrics:         natscallout.NewMetrics(h.registry),
	})
	if err != nil {
		t.Fatalf("start the auth service: %v", err)
	}
	t.Cleanup(service.Close)
	if err := service.Ready(testwait.Context(t)); err != nil {
		t.Fatalf("the auth service's subscription to reach the hub: %v", err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the auth service's log:\n%s", h.log.String())
		}
	})

	owner, err := bus.ConnectOwningStream([]string{h.url}, bus.WithName("example-dispatch"), bus.WithEnvironment(testnats.SeedOnly(adminSeed)))
	if err != nil {
		t.Fatalf("the admin creates the stream as Dispatch's server does: %v", err)
	}
	t.Cleanup(owner.Close)
	h.admin, err = testnats.ConnectSeed(t, h.url, adminSeed)
	if err != nil {
		t.Fatalf("connect as the hub's admin: %v", err)
	}
	t.Cleanup(h.admin.Close)
	if h.js, err = h.admin.JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatalf("open JetStream as the hub's admin: %v", err)
	}
	return h
}

// edgeAgentPlatformToken is a platform token of account issued at issued, unsigned: the hub's
// verifier takes it by its claims, and the listener's keeper of its credential reads its expiry
// ('exp') unverified, as natscred reads every platform token's.
func edgeAgentPlatformToken(account string, issued time.Time) string {
	part := func(value any) string {
		raw, _ := json.Marshal(value)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return part(map[string]string{"alg": "none"}) + "." +
		part(map[string]any{"sub": account, "iat": issued.Unix(), "exp": issued.Add(edgeAgentPlatformLife).Unix()}) + ".unsigned"
}

// readEdgeAgentPlatformToken reads the subject, issue and expiry of a token
// edgeAgentPlatformToken wrote.
func readEdgeAgentPlatformToken(raw string) (string, time.Time, time.Time, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return "", time.Time{}, time.Time{}, errors.New("the platform token is no JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", time.Time{}, time.Time{}, err
	}
	var claims struct {
		Sub      string `json:"sub"`
		Iat, Exp int64
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", time.Time{}, time.Time{}, err
	}
	return claims.Sub, time.Unix(claims.Iat, 0), time.Unix(claims.Exp, 0), nil
}

// storeIssueEvent stores, as Dispatch's outbox publishes it, a comment on issue of project
// (dispatchCommentEnvelope), in the form Dispatch stores project's events in (inForm), and
// returns the envelope with its stream sequence.
func (h *edgeAgentHub) storeIssueEvent(t *testing.T, project, issue string) (contracts.Envelope, uint64) {
	t.Helper()
	item, err := dispatchCommentEnvelope(project, issue)
	if err != nil {
		t.Fatalf("encode a comment on %s: %v", issue, err)
	}
	ack, err := h.js.Publish(h.inForm(project, item.Topic), marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store a comment on %s: %v", issue, err)
	}
	return item, ack.Sequence
}

// markPrivate puts project's key in envoy_private_projects, naming people as those who see it, as
// Dispatch puts the key of a project that turns closing or private, creating the bucket first as
// its reconcile does; from then on the hub stores each of project's events in its private form
// (inForm). The stack marks a row's projects before the shared listener starts
// (startEdgeAgentStack), so the listener's first read of the bucket holds them.
func (h *edgeAgentHub) markPrivate(t *testing.T, project string, people ...string) {
	t.Helper()
	if h.bucket == nil {
		h.bucket = testnats.CreateKeyValueOn(t, h.admin, privatebucket.KeyValueConfig(1))
	}
	data, err := privatebucket.Encode(privatebucket.NewProject(project, nil, people, time.Now()), h.admin.MaxPayload())
	if err != nil {
		t.Fatalf("encode the key of %s: %v", project, err)
	}
	if _, err := h.bucket.Put(project, data); err != nil {
		t.Fatalf("put the key of %s in %s: %v", project, privatebucket.Bucket, err)
	}
	h.private[project] = true
}

// inForm is subject, a notification subject of project in its public form, in the form Dispatch
// stores project's events in: the private form, private.<project>.<subject>, for a project the row
// marked private (markPrivate), the envelope's topic staying subject, and subject itself
// otherwise.
func (h *edgeAgentHub) inForm(project, subject string) string {
	if h.private[project] {
		return contracts.PrivateSubject(project, subject)
	}
	return subject
}

// storeMessageTo stores a message of project to session, as the shared listener's send route
// stores a send that names project (sendHandler): from an agent, on the session's agent subject
// in its old form, which names no project, in project's form (inForm), and returns the envelope
// with its stream sequence.
func (h *edgeAgentHub) storeMessageTo(t *testing.T, project, session string) (contracts.Envelope, uint64) {
	t.Helper()
	topic := contracts.LegacyAgentSubject(session)
	item := newEnvelope("agent", topic, "a message of "+project+" to "+session)
	ack, err := h.js.Publish(h.inForm(project, topic), marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store a message of %s to %s: %v", project, session, err)
	}
	return item, ack.Sequence
}

// edgeAgentPrivateListener is the static user of the hub the shared listener machine connects as
// where a row marks projects private, named machine with machine as its password
// (privateRigUser): a listener's grant with the reads of envoy_private_projects and every
// project's private form (privateRigPermissions, listenerPrivateGrant), the grant a hub that holds
// a private project gives a listener. The auth service's listener grant reads neither, and a
// listener that connects by an nkey seed asks for no bucket (bus.Client.ConnectsBySeed), so the
// hub's own configuration lists this user by its password.
func edgeAgentPrivateListener(machine string) testnats.StaticUser {
	grant := privateRigPermissions(listenerPrivateGrant, machine)
	return testnats.StaticUser{User: machine, Password: machine, Publish: grant.Publish, Subscribe: grant.Subscribe,
		PublishDeny: grant.PublishDeny, SubscribeDeny: grant.SubscribeDeny}
}

// dispatchCommentEnvelope is the envelope Dispatch's outbox publishes for a comment on issue of
// project: from dispatch, on the issue's comment.created subject, its payload the comment.created
// event naming its project (issueEvent, comment), the one form of a Dispatch frame the hold's
// rule passes to a session held to that project (dispatchFrameWithheld). It reports no test
// failure itself, so a flow's own goroutine can call it.
func dispatchCommentEnvelope(project, issue string) (contracts.Envelope, error) {
	subject := contracts.DispatchIssueSubject(project, issue, "comment.created")
	item := newEnvelope("dispatch", subject, "comment.created")
	payload, err := json.Marshal(struct {
		model.Event
		Quiet bool `json:"quiet"`
	}{Event: issueEvent(project, "comment.created", comment(issue, "a comment on "+issue))})
	if err != nil {
		return contracts.Envelope{}, err
	}
	item.Payload = string(payload)
	return item, nil
}

// storeEvent stores a message of source on subject, as its publisher stores one, and returns the
// envelope with its stream sequence.
func (h *edgeAgentHub) storeEvent(t *testing.T, source, subject string) (contracts.Envelope, uint64) {
	t.Helper()
	item := newEnvelope(source, subject, "a message on "+subject)
	ack, err := h.js.Publish(subject, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store a message on %s: %v", subject, err)
	}
	return item, ack.Sequence
}

// issueTopic is the topic a session follows to receive issue's events of project.
func issueTopic(project, issue string) string {
	return "notifications.dispatch.issue." + project + "." + issue + ".>"
}

// storedSubject is the subject the stream holds its message of sequence seq on, as the admin
// reads it: where a row's message was stored, in a private or the public form.
func (h *edgeAgentHub) storedSubject(t *testing.T, seq uint64) string {
	t.Helper()
	stored, err := h.js.GetMsg(bus.Stream, seq)
	if err != nil {
		t.Fatalf("read the stream's message at sequence %d: %v", seq, err)
	}
	return stored.Subject
}

// consumerOf is session's consumer as the stream holds it now.
func (h *edgeAgentHub) consumerOf(t *testing.T, session string) *natsgo.ConsumerInfo {
	t.Helper()
	name, ok := bus.SessionConsumerName(session)
	if !ok {
		t.Fatalf("session %s has no consumer name", session)
	}
	info, err := h.js.ConsumerInfo(bus.Stream, name)
	if err != nil {
		t.Fatalf("read the consumer %s of session %s: %v", name, session, err)
	}
	return info
}

// edgeAgentConnection is one client connection the hub reports: the name its client gave it, and
// the user the hub authorized it as: for an edge connection, the name the auth service gave it,
// edge-session/<machine>/<session>.
type edgeAgentConnection struct {
	CID            uint64 `json:"cid"`
	Name           string `json:"name"`
	AuthorizedUser string `json:"authorized_user"`
}

// connections is every client connection the hub lists in state (open, closed or all), read from
// its monitoring endpoint with each authorized user.
func (h *edgeAgentHub) connections(t *testing.T, state string) []edgeAgentConnection {
	t.Helper()
	response, err := http.Get(h.server.MonitorURL() + "/connz?auth=1&limit=100000&state=" + state)
	if err != nil {
		t.Fatalf("read the hub's /connz: %v", err)
	}
	defer response.Body.Close()
	var connz struct {
		Connections []edgeAgentConnection `json:"connections"`
	}
	if err := json.NewDecoder(response.Body).Decode(&connz); err != nil {
		t.Fatalf("decode the hub's /connz: %v", err)
	}
	return connz.Connections
}

// edgeUsers is the CIDs of the connections in state the hub authorized as user.
func (h *edgeAgentHub) edgeUsers(t *testing.T, state, user string) []uint64 {
	t.Helper()
	var cids []uint64
	for _, connection := range h.connections(t, state) {
		if connection.AuthorizedUser == user {
			cids = append(cids, connection.CID)
		}
	}
	return cids
}

// edgeUsersOfAnySession is every authorized user of a connection in state that is an edge
// session's.
func (h *edgeAgentHub) edgeUsersOfAnySession(t *testing.T, state string) []string {
	t.Helper()
	var users []string
	for _, connection := range h.connections(t, state) {
		if strings.HasPrefix(connection.AuthorizedUser, "edge-session/") {
			users = append(users, connection.AuthorizedUser)
		}
	}
	return users
}

// refused is how many connections the auth service has refused under label.
func (h *edgeAgentHub) refused(t *testing.T, label string) int {
	t.Helper()
	total := 0
	for line := range strings.SplitSeq(string(h.registry.Text("broker_nats_callout_decisions_total")), "\n") {
		if !strings.HasPrefix(line, "broker_nats_callout_decisions_total{") || !strings.Contains(line, `outcome="refused",reason="`+label+`"}`) {
			continue
		}
		n, err := strconv.Atoi(line[strings.LastIndex(line, " ")+1:])
		if err != nil {
			t.Errorf("a decision counter line %q: %v", line, err)
			continue
		}
		total += n
	}
	return total
}

// edgeUser is the user name the auth service gives machine's connection for session.
func edgeUser(machine, session string) string { return "edge-session/" + machine + "/" + session }

// edgeAgentForward is one request the edge forwarded, as its upstream received it.
type edgeAgentForward struct {
	method, path, authorization, agentToken string
	at                                      time.Time
}

// edgeAgentUpstream is the address the edges forward to (ENVOY_EDGE_UPSTREAM_URL): it records
// every request it receives and passes it to the shared listener once target is set, or answers
// 200 with an empty object while no shared listener runs behind it.
type edgeAgentUpstream struct {
	server *httptest.Server
	target atomic.Pointer[httputil.ReverseProxy]

	mu       sync.Mutex
	forwards []edgeAgentForward
}

func newEdgeAgentUpstream(t *testing.T) *edgeAgentUpstream {
	t.Helper()
	u := &edgeAgentUpstream{}
	u.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.forwards = append(u.forwards, edgeAgentForward{method: r.Method, path: r.URL.Path,
			authorization: r.Header.Get("Authorization"), agentToken: r.Header.Get(listenerwire.AgentTokenHeader), at: time.Now()})
		u.mu.Unlock()
		if proxy := u.target.Load(); proxy != nil {
			proxy.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(u.server.Close)
	return u
}

// passTo sends every later request to the listener at port.
func (u *edgeAgentUpstream) passTo(t *testing.T, port int) {
	t.Helper()
	target, err := url.Parse("http://127.0.0.1:" + strconv.Itoa(port))
	if err != nil {
		t.Fatalf("read the shared listener's address: %v", err)
	}
	u.target.Store(httputil.NewSingleHostReverseProxy(target))
}

// received is every request the upstream received since from, in order.
func (u *edgeAgentUpstream) received(from time.Time) []edgeAgentForward {
	u.mu.Lock()
	defer u.mu.Unlock()
	var found []edgeAgentForward
	for _, forward := range u.forwards {
		if !forward.at.Before(from) {
			found = append(found, forward)
		}
	}
	return found
}

// carrying is every request since from that carried token in the agent-token header.
func (u *edgeAgentUpstream) carrying(from time.Time, token string) []edgeAgentForward {
	var found []edgeAgentForward
	for _, forward := range u.received(from) {
		if forward.agentToken == token {
			found = append(found, forward)
		}
	}
	return found
}

// startEdgeAgentProcess starts binary as machine's listener with env and nothing else of the test
// process's environment, on a loopback port the test holds (startListenerProcess says why), and
// logs its output when the test fails.
func startEdgeAgentProcess(t *testing.T, binary, what, machine string, env ...string) *listenerProcess {
	t.Helper()
	return startEdgeAgentProcessOn(t, cmdtest.HoldPort(t), binary, what, machine, env...)
}

// startEdgeAgentProcessOn is startEdgeAgentProcess on held, a port the caller held first because
// a setting of the listener names it (ENVOY_PUBLIC_URL).
func startEdgeAgentProcessOn(t *testing.T, held *cmdtest.HeldPort, binary, what, machine string, env ...string) *listenerProcess {
	t.Helper()
	cmd := exec.Command(binary)
	cmd.Env = append([]string{
		"PORT=" + strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=" + machine,
	}, env...)
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	process := &listenerProcess{Process: cmdtest.Start(t, what, cmd), port: held.Port}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s's output:\n%s", what, process.Output.String())
		}
	})
	return process
}

// edgeAgentHop is the platform's token issuer as the edge hop's verifier reads it
// (ENVOY_EDGE_HOP_OIDC_ISSUER), and its signing key.
type edgeAgentHop struct {
	issuer *oidctest.Issuer
	key    *oidctest.Key
}

func newEdgeAgentHop(t *testing.T) edgeAgentHop {
	t.Helper()
	issuer := oidctest.New(t)
	return edgeAgentHop{issuer: issuer, key: issuer.PublishKey(t, "edge-hop")}
}

// token is a projected platform token of subject for the hop's audience.
func (h edgeAgentHop) token(t *testing.T, subject string) string {
	t.Helper()
	return h.issuer.Mint(t, h.key, h.issuer.Claims(subject, edgeAgentHopAudience))
}

// env is the shared listener's settings that let it admit an agent token the edges forward:
// edges' accounts, the stand-in Dispatch, and the hop's own issuer and audience.
func (h edgeAgentHop) env(dispatch *edgeAgentDispatch, edges ...string) []string {
	accounts := make([]string, len(edges))
	for i, machine := range edges {
		accounts[i] = edgeAgentAccount(machine)
	}
	return []string{
		edgeAgentEnvAccounts + "=" + strings.Join(accounts, ","),
		edgeAgentEnvDispatchURL + "=" + dispatch.URL(),
		edgeAgentEnvHopIssuer + "=" + h.issuer.URL(),
		edgeAgentEnvHopAudience + "=" + edgeAgentHopAudience,
	}
}

// edgeAgentStack is the whole deployment one test runs: Dispatch, the hub, the hop's issuer, the
// shared listener behind the recording upstream, and the edge replicas, each started from its
// settings.
type edgeAgentStack struct {
	binary   string
	dispatch *edgeAgentDispatch
	hub      *edgeAgentHub
	hop      edgeAgentHop
	upstream *edgeAgentUpstream
	shared   *listenerProcess
	edges    map[string]*listenerProcess
	// edgeEnv is each edge's environment as the stack started it, by machine.
	edgeEnv map[string][]string
	dir     string
}

// edgeAgentStackOptions changes what startEdgeAgentStack starts.
type edgeAgentStackOptions struct {
	// edges is the edge replicas, edgeAgentMachineA alone by default.
	edges []string
	// sharedEnv is added to the shared listener's environment.
	sharedEnv []string
	// noShared starts no shared listener: the upstream answers every forward itself.
	noShared bool
	// private marks each of its projects private, naming the people who see it (markPrivate),
	// and has the shared listener connect as the hub's static user whose grant reads them
	// (edgeAgentPrivateListener) in place of the auth service's listener.
	private map[string][]string
}

func startEdgeAgentStack(t *testing.T, options edgeAgentStackOptions) *edgeAgentStack {
	t.Helper()
	if len(options.edges) == 0 {
		options.edges = []string{edgeAgentMachineA}
	}
	s := &edgeAgentStack{binary: cmdtest.Build(t, "envoy-listener"), dispatch: newEdgeAgentDispatch(t),
		hop: newEdgeAgentHop(t), upstream: newEdgeAgentUpstream(t), edges: map[string]*listenerProcess{},
		edgeEnv: map[string][]string{}, dir: t.TempDir()}
	var shared []string
	var static []testnats.StaticUser
	switch {
	case options.noShared:
	case len(options.private) > 0:
		static = append(static, edgeAgentPrivateListener(edgeAgentShared))
	default:
		shared = []string{edgeAgentShared}
	}
	s.hub = startEdgeAgentHub(t, s.dispatch, shared, options.edges, static...)
	for _, project := range slices.Sorted(maps.Keys(options.private)) {
		s.hub.markPrivate(t, project, options.private[project]...)
	}
	if !options.noShared {
		// The shared listener's NATS credential: the auth service's listener's platform token, or,
		// where projects are private, the static user's name and password in its URL, beside
		// which it presents nothing (bus's credential is then none).
		credential := []string{"NATS_URLS=" + s.hub.url, bus.ServiceTokenFileEnvVar + "=" + s.hub.tokens[edgeAgentShared]}
		if len(options.private) > 0 {
			credential = []string{"NATS_URLS=" + privateRigUser(t, s.hub.url, edgeAgentShared)}
		}
		env := slices.Concat(credential, []string{"ENVOY_API_TOKEN=" + listenerTestToken},
			s.hop.env(s.dispatch, options.edges...), options.sharedEnv)
		s.shared = startEdgeAgentProcess(t, s.binary, "the shared listener", edgeAgentShared, env...)
		awaitReadyz(t, s.shared)
		s.upstream.passTo(t, s.shared.port)
	}
	for _, machine := range options.edges {
		s.startEdge(t, machine)
	}
	return s
}

// edgeEnvOf is the environment machine's edge starts with: its upstream, the platform token it
// proves its hop with, the stand-in Dispatch, the hub and the platform token its session
// connections present to the auth service, and nothing that names a project.
func (s *edgeAgentStack) edgeEnvOf(t *testing.T, machine string) []string {
	t.Helper()
	hopFile := filepath.Join(s.dir, machine+".hop-token")
	if err := os.WriteFile(hopFile, []byte(s.hop.token(t, edgeAgentAccount(machine))), 0o600); err != nil {
		t.Fatalf("write the hop token of %s: %v", machine, err)
	}
	return []string{
		edgeAgentEnvUpstreamURL + "=" + s.upstream.server.URL,
		edgeAgentEnvUpstreamTokenFile + "=" + hopFile,
		edgeAgentEnvDispatchURL + "=" + s.dispatch.URL(),
		"NATS_URLS=" + s.hub.url,
		bus.ServiceTokenFileEnvVar + "=" + s.hub.tokens[machine],
	}
}

// startEdge starts machine's edge from its settings and waits for it to answer /readyz.
func (s *edgeAgentStack) startEdge(t *testing.T, machine string) *listenerProcess {
	t.Helper()
	env := s.edgeEnvOf(t, machine)
	s.edgeEnv[machine] = env
	edge := startEdgeAgentProcess(t, s.binary, "the edge "+machine, machine, env...)
	awaitReadyz(t, edge)
	s.edges[machine] = edge
	return edge
}

// edgeAgentClient is one caller's client of the listeners: its HTTP client and its websocket
// dialer both connect from a loopback address of its own. The edge keys the per-address bucket a
// request spends before Dispatch is asked on the caller's address (edge_forwarded.go), so callers
// that share no address share no bucket, and a row's many asks spend no other row's. Its sockets
// hand each frame to the client's host once, as envoy-client's delivery ledger does (handOnce).
type edgeAgentClient struct {
	source string
	http   *http.Client
	dialer websocket.Dialer

	handedMu sync.Mutex
	// handed is each event id a socket of the client handed its host, by session: the client's
	// delivery ledger, which outlives a socket, as envoy-client's does across the reopens of a
	// session's socket.
	handed map[string]map[string]bool
}

// edgeAgentSources numbers the loopback addresses edgeAgentClient connects from.
var edgeAgentSources atomic.Int64

// newEdgeAgentClient is a client connecting from a loopback address no other client of the test
// binary has: 127.0.<n / 250>.<n % 250 + 2>, every one of which the loopback interface takes.
func newEdgeAgentClient() *edgeAgentClient {
	n := edgeAgentSources.Add(1)
	source := net.IPv4(127, 0, byte(n/250), byte(n%250+2))
	dial := (&net.Dialer{LocalAddr: &net.TCPAddr{IP: source}, Timeout: 10 * time.Second}).DialContext
	return &edgeAgentClient{
		source: source.String(),
		http:   &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DialContext: dial}},
		dialer: websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: 10 * time.Second, NetDialContext: dial},
		handed: map[string]map[string]bool{},
	}
}

// handOnce reports whether a frame of session carrying eventID goes to the client's host: true
// the first time, recording it, and false for every later frame of that event, which envoy-client
// answers done and hands nobody (consumer-delivery.ts, receive: alreadyWritten, the ledger's
// delivered). A frame with no event id is handed every time, as the client keys none.
func (c *edgeAgentClient) handOnce(session, eventID string) bool {
	if eventID == "" {
		return true
	}
	c.handedMu.Lock()
	defer c.handedMu.Unlock()
	if c.handed[session] == nil {
		c.handed[session] = map[string]bool{}
	}
	if c.handed[session][eventID] {
		return false
	}
	c.handed[session][eventID] = true
	return true
}

// call sends method path with body to the listener at port with header, and answers the status,
// the response's header and its body, failing the test on a request that got no answer.
func (c *edgeAgentClient) call(t *testing.T, port int, method, path, body string, header http.Header) (int, http.Header, string) {
	t.Helper()
	status, answered, answer, err := c.send(testwait.Context(t), port, method, path, body, header)
	if err != nil {
		t.Fatal(err)
	}
	return status, answered, answer
}

// send is call answering the request's failure as an error, for a goroutine that is not the
// test's own, which may not fail the test (t.FailNow).
func (c *edgeAgentClient) send(ctx context.Context, port int, method, path, body string, header http.Header) (int, http.Header, string, error) {
	request, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:"+strconv.Itoa(port)+path, strings.NewReader(body))
	if err != nil {
		return 0, nil, "", fmt.Errorf("build %s %s: %w", method, path, err)
	}
	for name, values := range header {
		request.Header[name] = values
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.http.Do(request)
	if err != nil {
		return 0, nil, "", fmt.Errorf("%s %s from %s: %w", method, path, c.source, err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	return response.StatusCode, response.Header, string(answer), nil
}

// bearer is the header of a request presenting token as its bearer.
func bearer(token string) http.Header {
	return http.Header{"Authorization": {"Bearer " + token}}
}

// register registers session through the edge at port with credential, in consumer mode,
// following topics, as the plugin registers, and answers the status and the body.
func (c *edgeAgentClient) register(t *testing.T, port int, credential edgeAgentCredential, session string, topics ...string) (int, string) {
	t.Helper()
	status, _, body := c.call(t, port, http.MethodPost, "/v1/interests/subscribe",
		consumerRegistration(session, "epoch-"+session, topics...), bearer(credential.token))
	return status, body
}

// mustRegister is register, failing the test unless the registration is answered 200.
func (c *edgeAgentClient) mustRegister(t *testing.T, port int, credential edgeAgentCredential, session string, topics ...string) {
	t.Helper()
	if status, body := c.register(t, port, credential, session, topics...); status != http.StatusOK {
		t.Fatalf("the registration of session %s with token %s through the edge, following %v, was answered %d %s", session, credential.id, topics, status, body)
	}
}

// requireUnknownCredential fails the test unless status and body are the 401 every unknown
// credential gets (apiAuth: listenerwire.APIError{Error: "unauthorized"}), naming what was asked.
func requireUnknownCredential(t *testing.T, status int, body, asked string) {
	t.Helper()
	var answer listenerwire.APIError
	if status != http.StatusUnauthorized || json.Unmarshal([]byte(body), &answer) != nil ||
		answer.Error != "unauthorized" || answer.Code != "" || len(answer.Expected) != 0 {
		t.Errorf("%s: answered %d %s, want the 401 every unknown credential gets, %s", asked, status, strings.TrimSpace(body), `{"error":"unauthorized"}`)
	}
}

// requireMentionsNone fails the test when text names any of names (a session's id, a project's
// key), naming what was asked and each name found.
func requireMentionsNone(t *testing.T, text, asked string, names ...string) {
	t.Helper()
	for _, name := range names {
		if name != "" && strings.Contains(text, name) {
			t.Errorf("%s: the answer names %q: %s", asked, name, strings.TrimSpace(text))
		}
	}
}

// requireEdgeRefusalReason fails the test unless status and body are an edge refusal
// (listenerwire.EdgeRefusal) of want status naming reason.
func requireEdgeRefusalReason(t *testing.T, status int, body string, want int, reason, asked string) {
	t.Helper()
	var refusal listenerwire.EdgeRefusal
	if status != want || json.Unmarshal([]byte(body), &refusal) != nil || refusal.Reason != reason {
		t.Errorf("%s: answered %d %s, want %d with the reason %s", asked, status, strings.TrimSpace(body), want, reason)
	}
}

// edgeAgentDelivery is one msg frame a client's socket handed its host: the envelope's event id
// and topic, the subject the edge wrote, and when it arrived.
type edgeAgentDelivery struct {
	eventID, topic, subject string
	at                      time.Time
}

// edgeAgentSocket is a client's relay socket on an edge, opened with an agent token as its
// bearer: one goroutine reads every frame and answers each msg frame received and then done on the
// receipt subject the frame names, as envoy-client does, and records the frames it handed its
// host: a frame of an event the client already handed is a re-send, answered and counted apart
// (resent), as envoy-client answers it done and hands it nobody. It records the close the server
// ends with. Writes after the close are dropped, so a row can watch a socket the server closes
// without failing on a receipt it could no longer send.
type edgeAgentSocket struct {
	session string
	client  *edgeAgentClient
	conn    *websocket.Conn
	writeMu sync.Mutex
	pongs   chan struct{}
	closed  chan struct{}

	mu         sync.Mutex
	deliveries []edgeAgentDelivery
	resends    int
	closeCode  int
	closeText  string
	closeErr   error
	closedAt   time.Time
}

// dial opens session's relay socket on the edge at port presenting header, answering the socket,
// nil when the upgrade was refused, and the upgrade's response.
func (c *edgeAgentClient) dial(t *testing.T, port int, header http.Header, session string) (*edgeAgentSocket, *http.Response, error) {
	t.Helper()
	conn, response, err := c.dialer.Dial("ws://127.0.0.1:"+strconv.Itoa(port)+relaySocketPath(session), header)
	if err != nil {
		return nil, response, err
	}
	s := &edgeAgentSocket{session: session, client: c, conn: conn, pongs: make(chan struct{}, 8), closed: make(chan struct{})}
	conn.SetPongHandler(func(string) error {
		select {
		case s.pongs <- struct{}{}:
		default:
		}
		return nil
	})
	t.Cleanup(func() { _ = conn.Close() })
	go s.read()
	return s, response, nil
}

// open opens session's relay socket on the edge at port with credential's token as its bearer,
// failing the test unless the upgrade admits it, and subscribes the session's own relay subject as
// the client subscribes it.
func (c *edgeAgentClient) open(t *testing.T, port int, credential edgeAgentCredential, session string) *edgeAgentSocket {
	t.Helper()
	socket, response, err := c.dial(t, port, bearer(credential.token), session)
	if err != nil {
		t.Fatalf("open the relay socket of session %s with token %s: %v (%s)", session, credential.id, err, describeUpgrade(response))
	}
	socket.subscribe(t)
	return socket
}

func (s *edgeAgentSocket) read() {
	defer close(s.closed)
	for {
		_, data, err := s.conn.ReadMessage()
		if err != nil {
			s.mu.Lock()
			s.closedAt = time.Now()
			var closeErr *websocket.CloseError
			if errors.As(err, &closeErr) {
				s.closeCode, s.closeText = closeErr.Code, closeErr.Text
			} else {
				s.closeErr = err
			}
			s.mu.Unlock()
			return
		}
		var frame relayFrameRead
		if err := json.Unmarshal(data, &frame); err != nil || frame.Op != "msg" {
			continue
		}
		delivery := edgeAgentDelivery{subject: frame.Subject, at: time.Now()}
		var item contracts.Envelope
		if raw, err := base64.StdEncoding.DecodeString(frame.Data); err == nil && json.Unmarshal(raw, &item) == nil {
			delivery.eventID, delivery.topic = item.EventID, item.Topic
		}
		// envoy-client answers received first, then hands the frame to its host and answers done
		// once written, or answers done at once for an event it already handed
		// (consumer-delivery.ts, receive).
		if frame.Reply != "" {
			s.write(map[string]any{"op": "pub", "subject": frame.Reply, "data": base64.StdEncoding.EncodeToString([]byte(relayReplyReceived))})
		}
		s.mu.Lock()
		if s.client.handOnce(s.session, delivery.eventID) {
			s.deliveries = append(s.deliveries, delivery)
		} else {
			s.resends++
		}
		s.mu.Unlock()
		if frame.Reply != "" {
			s.write(map[string]any{"op": "pub", "subject": frame.Reply, "data": base64.StdEncoding.EncodeToString([]byte(relayReplyDone))})
		}
	}
}

// write sends one client frame, dropping it once the socket is closed.
func (s *edgeAgentSocket) write(frame map[string]any) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_ = s.conn.WriteJSON(frame)
}

// subscribe subscribes the session's own relay subject as sid 1, the plain subject the client
// knows (bus.DeliverSubject), and returns once a ping sent after the sub has its pong: once the
// edge holds the subscription.
func (s *edgeAgentSocket) subscribe(t *testing.T) {
	t.Helper()
	s.write(map[string]any{"op": "sub", "sid": 1, "subject": bus.DeliverSubject(s.session)})
	s.writeMu.Lock()
	err := s.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second))
	s.writeMu.Unlock()
	if err != nil {
		t.Fatalf("send a ping on the socket of session %s: %v", s.session, err)
	}
	select {
	case <-s.pongs:
	case <-s.closed:
		t.Fatalf("the socket of session %s closed before its sub was held: %s", s.session, s.describeClose())
	case <-time.After(listenerWaitBound(t)):
		t.Fatalf("the socket of session %s answered no ping after its sub", s.session)
	}
}

// close closes the client's end, as a client that moves to another replica does.
func (s *edgeAgentSocket) close() {
	s.writeMu.Lock()
	_ = s.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	s.writeMu.Unlock()
	_ = s.conn.Close()
}

// received is every delivery to the host so far.
func (s *edgeAgentSocket) received() []edgeAgentDelivery {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.deliveries)
}

// resent is how many frames of an event the client had already handed its host the socket
// received again and answered done.
func (s *edgeAgentSocket) resent() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resends
}

// count is how many times the socket handed eventID to the host.
func (s *edgeAgentSocket) count(eventID string) int {
	n := 0
	for _, delivery := range s.received() {
		if delivery.eventID == eventID {
			n++
		}
	}
	return n
}

// lastOfProject is the time the socket last received a frame of project, zero for none.
func (s *edgeAgentSocket) lastOfProject(project string) time.Time {
	var last time.Time
	for _, delivery := range s.received() {
		if topicNamesProject(delivery.topic, project) && delivery.at.After(last) {
			last = delivery.at
		}
	}
	return last
}

// ofProjectAfter is every frame of project the socket received after from.
func (s *edgeAgentSocket) ofProjectAfter(project string, from time.Time) []edgeAgentDelivery {
	var found []edgeAgentDelivery
	for _, delivery := range s.received() {
		if topicNamesProject(delivery.topic, project) && delivery.at.After(from) {
			found = append(found, delivery)
		}
	}
	return found
}

// awaitDelivered waits until the socket has received each of eventIDs, failing the test naming
// those it has not.
func (s *edgeAgentSocket) awaitDelivered(t *testing.T, what string, eventIDs ...string) {
	t.Helper()
	testwait.Until(t, what, func() ([]string, bool) {
		var missing []string
		for _, eventID := range eventIDs {
			if s.count(eventID) == 0 {
				missing = append(missing, eventID)
			}
		}
		return missing, len(missing) == 0
	})
}

// isClosed reports whether the server has closed the socket.
func (s *edgeAgentSocket) isClosed() bool {
	select {
	case <-s.closed:
		return true
	default:
		return false
	}
}

// awaitClose waits up to within for the server to close the socket, failing the test when it
// stays open, and answers its close code, its text and when it arrived.
func (s *edgeAgentSocket) awaitClose(t *testing.T, within time.Duration, what string) (int, string, time.Time) {
	t.Helper()
	select {
	case <-s.closed:
	case <-time.After(within):
		t.Fatalf("%s: the socket of session %s was still open %s later", what, s.session, within)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closeCode, s.closeText, s.closedAt
}

// closedWith is the code and text of the close frame the server ended the socket with, once it
// has (isClosed).
func (s *edgeAgentSocket) closedWith() (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closeCode, s.closeText
}

// describeClose is the close the socket ended with, for a failure.
func (s *edgeAgentSocket) describeClose() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closeErr != nil {
		return s.closeErr.Error()
	}
	return fmt.Sprintf("%d %q", s.closeCode, s.closeText)
}

// topicNamesProject reports whether topic, a notification topic, is one of project's: a segment
// of it after notifications.<source> is project's key, as every project form spells it.
func topicNamesProject(topic, project string) bool {
	return slices.Contains(strings.Split(topic, "."), project)
}

// edgeAgentPublished is one event a flow stored: its event id, its project, its stream sequence
// and when it was stored.
type edgeAgentPublished struct {
	eventID, project string
	seq              uint64
	at               time.Time
}

// edgeAgentFlow stores a comment on each of its issues, one project each, every interval until
// end, as Dispatch publishes a stream of a project's events.
type edgeAgentFlow struct {
	stop chan struct{}
	done chan struct{}

	mu        sync.Mutex
	published []edgeAgentPublished
}

// startFlow stores a comment on issues[project] for each project every interval, from now until
// the flow ends, each in the form Dispatch stores its project's events in (inForm), failing the
// test (Errorf) on a store the stream refused.
func (h *edgeAgentHub) startFlow(t *testing.T, interval time.Duration, issues map[string]string) *edgeAgentFlow {
	t.Helper()
	f := &edgeAgentFlow{stop: make(chan struct{}), done: make(chan struct{})}
	projects := slices.Sorted(maps.Keys(issues))
	go func() {
		defer close(f.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			for _, project := range projects {
				item, err := dispatchCommentEnvelope(project, issues[project])
				if err != nil {
					t.Errorf("encode a comment on %s: %v", issues[project], err)
					return
				}
				subject := h.inForm(project, item.Topic)
				data, err := json.Marshal(item)
				if err != nil {
					t.Errorf("encode a comment on %s: %v", issues[project], err)
					return
				}
				ack, err := h.js.Publish(subject, data)
				if err != nil {
					t.Errorf("store a comment on %s of project %s: %v", issues[project], project, err)
					continue
				}
				f.mu.Lock()
				f.published = append(f.published, edgeAgentPublished{eventID: item.EventID, project: project, seq: ack.Sequence, at: time.Now()})
				f.mu.Unlock()
			}
			select {
			case <-f.stop:
				return
			case <-ticker.C:
			}
		}
	}()
	t.Cleanup(f.end)
	return f
}

// end stops the flow, once, and waits for its last store.
func (f *edgeAgentFlow) end() {
	select {
	case <-f.stop:
	default:
		close(f.stop)
	}
	<-f.done
}

// stored is every event the flow stored so far.
func (f *edgeAgentFlow) stored() []edgeAgentPublished {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.published)
}

// storedAfter is every event of project the flow stored after from.
func (f *edgeAgentFlow) storedAfter(project string, from time.Time) []edgeAgentPublished {
	var found []edgeAgentPublished
	for _, published := range f.stored() {
		if published.project == project && published.at.After(from) {
			found = append(found, published)
		}
	}
	return found
}

// requireStoppedWithin fails the test unless the socket's last frame of project arrived before
// from+edgeAgentStopBound, measured from the change in Dispatch at from: the last delivery R2
// bounds. It answers when that last frame arrived.
func requireStoppedWithin(t *testing.T, socket *edgeAgentSocket, project string, from time.Time, change string) time.Time {
	t.Helper()
	last := socket.lastOfProject(project)
	if late := socket.ofProjectAfter(project, from.Add(edgeAgentStopBound)); len(late) > 0 {
		t.Errorf("%s at %s: session %s's socket received %d frames of project %s past the 60 s bound, the last %s after the change (event %s)",
			change, from.Format(time.RFC3339Nano), socket.session, len(late), project, late[len(late)-1].at.Sub(from).Round(time.Millisecond), late[len(late)-1].eventID)
	}
	return last
}

// randomProjectKey is a project key no setting of the rig names: P and five random capitals.
func randomProjectKey(t *testing.T) string {
	t.Helper()
	raw := make([]byte, 5)
	if _, err := rand.Read(raw); err != nil {
		t.Fatalf("make a project key: %v", err)
	}
	key := []byte("P")
	for _, b := range raw {
		key = append(key, 'A'+b%26)
	}
	return string(key)
}

// edgeAgentHealthRoutes are the routes an edge serves with no credential.
var edgeAgentHealthRoutes = []string{"/healthz", "/readyz", "/livez"}
