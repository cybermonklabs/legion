//go:build natslive

package main

// relay_socket_live_test.go holds rows 1-10 of the relay socket (relay_socket.go), and row 5b, an
// owner's Reset, against what a deployment runs:
//
//   - nats-server at testnats.HubImage whose only users are the two edge replicas', each holding
//     natsgrant.Edge for its machine id, and Dispatch's, holding natsgrant.Dispatch, which creates
//     the stream and publishes each row's messages; there is no session user and no no_auth_user.
//     These are the lists core.EdgePermissions and core.DispatchPermissions wrap
//     (infra/core's TestEdgePermissionsAreTheEdgeGrant holds the first pair equal);
//   - two envoy-listener processes in edge mode, serving the one project PRIV: replica A holds the
//     session's registration, so its consumer and its relay, and replica B serves its relay socket;
//   - broker tokens from the real broker (internal/cipher/ciphertest, BROKER_TEST_DATABASE_URL)
//     whose access tokens live 30 s, traded from a device login a person approved, with the
//     broker's project check answered by projectaccesstest, whose client reads a clock the row
//     moves (relayLiveRig.accessClock). Rows 7, 9 and 10 alone need an answer the test changes,
//     and take it from ciphertokentest's stand-in.
//
// The binary is built with its sockets' check every relayLiveCheck (relaySocketCheckBuild) and its
// verifier's reuse of a live answer cut to relayLiveCacheTTL (ciphertoken's
// affirmativeCacheTTLBuild), so a row whose close waits on a changed answer waits for one answer to
// age out and one check, not the deployed five seconds. No verdict reads either value: a row waits
// for each close through internal/testwait and reads the close's code and reason, and where it
// holds the close to the token's exp, the listener's own record of the close (relayCloseLine). The
// promise that a socket closes at its first check after the cached answer ends is held in process,
// on the sockets' fake clock, by TestAnOpenSocketClosesByTheBrokersAnswer, and the promise that it
// closes at its token's exp and no sooner by TestAnOpenSocketClosesAtItsTokensExpiry
// (relay_socket_test.go).

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	// relayLiveProject is the project both replicas serve, and the one every token lists.
	relayLiveProject = "PRIV"
	// relayLiveA and relayLiveB are the two replicas' machine ids, and relayLiveDispatch
	// Dispatch's.
	relayLiveA        = "edge-a"
	relayLiveB        = "edge-b"
	relayLiveDispatch = "edge-dispatch"
	// relayLiveReader is the user a row reads a session consumer's state as
	// (relayLiveRig.awaitAckFloor): granted that consumer's info on the stream and its own replies
	// alone, so it changes nothing.
	relayLiveReader = "edge-consumer-reader"
	// relayLivePerson and relayLiveOtherPerson are the two people whose device logins the rows
	// trade with: restricted members, each named on PRIV's access list.
	relayLivePerson      = "ada@example.com"
	relayLiveOtherPerson = "bob@example.com"
	// relayLiveTokenLife is BROKER_ACCESS_TOKEN_SECONDS for every row.
	relayLiveTokenLife = 30 * time.Second
	// relayLiveCheck is the sockets' check interval the binary is built with
	// (relaySocketCheckBuild), and relayLiveCacheTTL how long its verifier reuses a live answer
	// (ciphertoken's affirmativeCacheTTLBuild): short, so a changed answer reaches a socket's
	// check soon. No verdict reads either.
	relayLiveCheck    = 250 * time.Millisecond
	relayLiveCacheTTL = 500 * time.Millisecond
)

// relayLiveRig is one row's deployment: the server and Dispatch's client on it (edgeLiveHub), the
// broker, and the two edge replicas.
type relayLiveRig struct {
	edgeLiveHub
	binary string
	// broker is the real broker, nil on a rig whose replicas ask stub. access is its project
	// check's Dispatch stand-in, and accessClock the clock the broker's client of it reads, which
	// stands still until a row moves it past projectaccess.CacheTTL.
	broker      *ciphertest.Rig
	access      *projectaccesstest.Server
	accessClock *listenerClock
	stub        *ciphertokentest.StubBroker
	// proxy is the address the replicas call the broker at, the real one or stub, which a row
	// closes to stop the broker for them; asks counts the introspections it carried, by token.
	proxy *httptest.Server
	asks  *brokerAsks
	// a and b are the two replicas: a holds the sessions' registrations, b serves their sockets.
	a, b *listenerProcess
}

// relayLiveOptions changes what newRelayLiveRig starts.
type relayLiveOptions struct {
	// stub asks ciphertokentest's stand-in about every token in place of the real broker.
	stub bool
	// edgeProjects is ENVOY_EDGE_PROJECTS, relayLiveProject by default, comma-separated.
	edgeProjects string
}

func newRelayLiveRig(t *testing.T, options relayLiveOptions) *relayLiveRig {
	t.Helper()
	if options.edgeProjects == "" {
		options.edgeProjects = relayLiveProject
	}
	rig := &relayLiveRig{binary: cmdtest.BuildCommand(t, cmdtest.Command{
		Name: "envoy-listener",
		Flags: []string{"-ldflags", "-X main.relaySocketCheckBuild=" + relayLiveCheck.String() +
			" -X github.com/sjawhar/envoy/internal/ciphertoken.affirmativeCacheTTLBuild=" + relayLiveCacheTTL.String()},
	}), asks: &brokerAsks{answered: map[string]int{}}}

	grants := map[string]natsgrant.Permissions{
		relayLiveDispatch: natsgrant.Dispatch(relayLiveDispatch),
		relayLiveReader:   {Publish: []string{"$JS.API.CONSUMER.INFO." + bus.Stream + ".*"}, Subscribe: []string{natsgo.InboxPrefix + ">"}},
	}
	for _, machineID := range []string{relayLiveA, relayLiveB} {
		grant, err := natsgrant.Edge(machineID, strings.Split(options.edgeProjects, ","))
		if err != nil {
			t.Fatalf("render the grant of replica %s for %s: %v", machineID, options.edgeProjects, err)
		}
		grants[machineID] = grant
	}
	rig.edgeLiveHub = startEdgeLiveHub(t, grants, relayLiveDispatch, bus.ListenerBuckets())

	var target, accountToken string
	if options.stub {
		rig.stub = ciphertokentest.NewStubBroker(t)
		target, accountToken = rig.stub.Server.URL, edgeAccountToken
	} else {
		rig.access = projectaccesstest.NewServer(t,
			map[string]projectaccesstest.Row{relayLiveProject: {Visibility: "private", Owner: "owner@example.com", Listed: []string{relayLivePerson, relayLiveOtherPerson}}},
			map[string]string{relayLivePerson: "restricted", relayLiveOtherPerson: "restricted"})
		rig.accessClock = &listenerClock{now: time.Now()}
		access := projectaccess.New(rig.access.URL, rig.access.Account, nil)
		access.UseClock(rig.accessClock.Now)
		rig.broker = ciphertest.NewRig(t, ciphertest.WithAccessLifetime(relayLiveTokenLife), ciphertest.WithProjectAccess(access))
		target, accountToken = rig.broker.URL, rig.broker.ListenerToken
	}
	address, err := url.Parse(target)
	if err != nil {
		t.Fatalf("read the broker's URL: %v", err)
	}
	rig.proxy = httptest.NewServer(rig.asks.count(httputil.NewSingleHostReverseProxy(address)))
	t.Cleanup(rig.proxy.Close)
	brokerURL := rig.proxy.URL

	start := func(machineID string) *listenerProcess {
		return startEdgeListenerProcess(t, rig.binary, rig.uri, machineID, options.edgeProjects, brokerURL, accountToken, bus.NkeySeedEnvVar+"="+rig.seeds[machineID])
	}
	rig.a, rig.b = start(relayLiveA), start(relayLiveB)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("replica A's output:\n%s", rig.a.Output.String())
			t.Logf("replica B's output:\n%s", rig.b.Output.String())
		}
	})
	rig.a.waitHealthy(t)
	rig.b.waitHealthy(t)
	return rig
}

// requireNoViolation fails the row naming every permissions violation the server logged, as kind
// and subject.
func (r *relayLiveRig) requireNoViolation(t *testing.T) {
	t.Helper()
	if found := r.violations(t); len(found) > 0 {
		t.Fatalf("the server refused %d requests under the rendered grants: %q", len(found), found)
	}
}

// relayLiveSession is one session of a person's machine: the key its device login and every
// token traded from it are bound to, and the client that signs a proof of that key for each
// request.
type relayLiveSession struct {
	id     string
	key    *ecdsa.PrivateKey
	signer *http.Client
	// login is the broker client the device login ran through, credential the launcher
	// credential its approval minted, machine its token pair, and renewed when that pair was last
	// issued; nil on a stub rig's session.
	login      *ciphertest.Client
	credential string
	machine    *oauth2.Token
	renewed    time.Time
}

// newSession is a session whose requests are signed with a key of its own, and no device login. Its
// client has no timeout of its own: each request carries the shared wait's context
// (testwait.Context), so one the broker or a replica never answers ends where a wait of the test
// does.
func newRelayLiveSession(t *testing.T, id string) *relayLiveSession {
	t.Helper()
	key := ciphertest.NewSigningKey(t)
	return &relayLiveSession{id: id, key: key, signer: &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}}
}

// stubAnswer is ciphertokentest's stand-in's live answer for a token of s acting for person: it
// lists projects, is bound to s's key, names no hold and lives an hour.
func stubAnswer(t *testing.T, s *relayLiveSession, person string, projects ...string) ciphertoken.Introspection {
	t.Helper()
	jkt, err := proof.Thumbprint(&s.key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint the key of %s: %v", s.id, err)
	}
	return ciphertoken.Introspection{
		Active: true, Session: s.id, Person: person, ProjectScope: ciphertoken.ProjectScopePerson, Projects: projects,
		ClientID: ciphertoken.ExchangeClientID, Thumbprint: jkt, ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}
}

// login is session id of person's machine, whose device login person approved.
func (r *relayLiveRig) login(t *testing.T, id, person string) *relayLiveSession {
	t.Helper()
	session := newRelayLiveSession(t, id)
	address, err := url.Parse(r.broker.URL)
	if err != nil {
		t.Fatalf("read the broker's URL: %v", err)
	}
	session.login = ciphertest.NewClient(t, r.broker.URL, address.Host)
	session.login.DPoP = cipherclient.NewDPoPTransport
	session.login.UIToken = r.broker.UIToken
	authorization := session.login.DeviceLogin(t, session.key, person, "edge-live-"+strings.ReplaceAll(id, "_", "-"))
	session.credential = session.login.ApproveMachineLogin(t, person, authorization.UserCode)
	session.machine, err = session.login.DeviceToken(t, session.key, authorization)
	if err != nil {
		t.Fatalf("redeem %s's device login: %v", person, err)
	}
	session.renewed = time.Now()
	return session
}

// tradeAnswer is what the broker answered a trade: the token, or the refusal. exp is the exp the
// broker issued for the token, which mustTrade reads from the broker's introspection answer.
type tradeAnswer struct {
	status      int
	token       string
	exp         time.Time
	description string
}

// trade trades the session's device login for a token of the session listing relayLiveProject,
// renewing the login's own token first when it is near its 30 s end.
func (r *relayLiveRig) trade(t *testing.T, s *relayLiveSession) tradeAnswer {
	t.Helper()
	if time.Since(s.renewed) > relayLiveTokenLife/2 {
		renewed, err := s.login.Refresh(t, s.key, s.machine)
		if err != nil {
			t.Fatalf("renew %s's device login: %v", s.id, err)
		}
		s.machine, s.renewed = renewed, time.Now()
	}
	form := url.Values{
		"grant_type":           {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"client_id":            {oauthwire.ExchangeClientID},
		"subject_token":        {s.machine.AccessToken},
		"subject_token_type":   {oauthwire.SubjectTokenTypeAccessToken},
		"session":              {s.id},
		oauthwire.FormProjects: {relayLiveProject},
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, r.broker.URL+"/v1/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("build the trade: %v", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := s.signer.Do(request)
	if err != nil {
		t.Fatalf("trade %s's device login: %v", s.id, err)
	}
	defer response.Body.Close()
	var answer struct {
		AccessToken string `json:"access_token"`
		Description string `json:"error_description"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		t.Fatalf("decode the trade's answer (%d): %v", response.StatusCode, err)
	}
	return tradeAnswer{status: response.StatusCode, token: answer.AccessToken, description: answer.Description}
}

// mustTrade is trade, failing the row unless the broker minted the token, and reads the token's
// exp from the broker's introspection answer. It asks the broker itself, not through the
// replicas' proxy, so asks counts only the replicas' checks.
func (r *relayLiveRig) mustTrade(t *testing.T, s *relayLiveSession) tradeAnswer {
	t.Helper()
	answer := r.trade(t, s)
	if answer.status != http.StatusOK || answer.token == "" {
		t.Fatalf("the trade of %s was answered %d %q", s.id, answer.status, answer.description)
	}
	read := r.broker.Introspect(t, answer.token)
	if !read.Active || read.ExpiresAt == 0 {
		t.Fatalf("the broker's introspection of the token traded for %s answers active %t, exp %d; want it live with an exp", s.id, read.Active, read.ExpiresAt)
	}
	answer.exp = time.Unix(read.ExpiresAt, 0)
	return answer
}

// revoke ends token at the broker, as Dispatch relays a person's revoke.
func (r *relayLiveRig) revoke(t *testing.T, token string) {
	t.Helper()
	form := url.Values{"token": {token}, "client_id": {oauthwire.ExchangeClientID}}
	request, err := http.NewRequest(http.MethodPost, r.broker.URL+"/v1/oauth/revoke", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("build the revoke: %v", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Authorization", "Bearer "+r.broker.UIToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("revoke the token: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the revoke was answered %d %s", response.StatusCode, body)
	}
}

// revokeLogin ends s's device login at the broker, as Dispatch relays an owner's Reset or a
// removal from the project's list: the person's revoke of the machine login they approved, which
// ends every token traded from it.
func (r *relayLiveRig) revokeLogin(t *testing.T, s *relayLiveSession, person string) {
	t.Helper()
	if status, body := r.broker.UI(t, http.MethodPost, "/v1/launcher-credentials/"+s.credential+"/revoke-by-approver", map[string]any{"approver": person}); status != http.StatusOK {
		t.Fatalf("the revoke of %s's device login was answered %d %s", s.id, status, body)
	}
}

// call sends one request to replica edge as session s presenting token, signed as its real client
// signs one, and answers the status and the body.
func (r *relayLiveRig) call(t *testing.T, s *relayLiveSession, edge *listenerProcess, token, method, path, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), method, "http://127.0.0.1:"+strconv.Itoa(edge.port)+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build %s %s: %v", method, path, err)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Authorization", "DPoP "+token)
	response, err := s.signer.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(answer)
}

// register registers s on replica A with token at epoch, so A holds its consumer and relays it. It
// advertises the delivery modes of a session whose conversation takes messages (deliveryModes), as
// a plugin does once something writes into its conversation: a probed session that advertises none
// answers a plain send no_receiver (sendHandler), and these rows want connected.
func (r *relayLiveRig) register(t *testing.T, s *relayLiveSession, token, epoch string) {
	t.Helper()
	body, err := json.Marshal(deliveryModes(map[string]any{
		"session_id":      s.id,
		"self_subscribed": true,
		"topics":          []string{},
		"delivery":        map[string]any{"consumer": true, "epoch": epoch},
	}))
	if err != nil {
		t.Fatalf("encode the registration of %s: %v", s.id, err)
	}
	if status, answer := r.call(t, s, r.a, token, http.MethodPost, "/v1/interests/subscribe", string(body)); status != http.StatusOK {
		t.Fatalf("the registration of %s on A was answered %d %s", s.id, status, answer)
	}
}

// upgradeCapture keeps the request the DPoP transport signed, instead of sending it.
type upgradeCapture struct{ last *http.Request }

func (c *upgradeCapture) RoundTrip(r *http.Request) (*http.Response, error) {
	c.last = r
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
}

// dial opens s's relay socket on replica edge with token, answering the socket, nil when the
// upgrade was refused, and the upgrade's response. The dial and its handshake end where a wait of
// the test gives up (testwait.Context), with no timeout of the dialer's own.
func (r *relayLiveRig) dial(t *testing.T, s *relayLiveSession, edge *listenerProcess, token string) (*relaySocketClient, *http.Response, error) {
	t.Helper()
	origin := "127.0.0.1:" + strconv.Itoa(edge.port)
	capture := &upgradeCapture{}
	signing, err := http.NewRequest(http.MethodGet, "http://"+origin+relaySocketPath(s.id), nil)
	if err != nil {
		t.Fatalf("build the upgrade: %v", err)
	}
	signing.Header.Set("Authorization", "DPoP "+token)
	if _, err := (&http.Client{Transport: cipherclient.NewDPoPTransport(s.key, capture)}).Do(signing); err != nil {
		t.Fatalf("sign the upgrade: %v", err)
	}
	header := http.Header{"Authorization": {capture.last.Header.Get("Authorization")}, "DPoP": {capture.last.Header.Get("DPoP")}}
	dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}}
	conn, response, err := dialer.DialContext(testwait.Context(t), "ws://"+origin+relaySocketPath(s.id), header)
	if err != nil {
		return nil, response, err
	}
	return startRelaySocketClient(t, conn), response, nil
}

// open opens s's socket on replica B with token and subscribes its relay subject, as the client
// does, returning once a ping sent after the sub has its pong: once the subscription is held. It
// waits through testwait, with no bound of its own, and fails the row at once on a close first.
func (r *relayLiveRig) open(t *testing.T, s *relayLiveSession, token string) *relaySocketClient {
	t.Helper()
	client, response, err := r.dial(t, s, r.b, token)
	if err != nil {
		t.Fatalf("open the relay socket of %s on B: %v (%s)", s.id, err, describeUpgrade(response))
	}
	client.sub(1, bus.DeliverSubject(s.id))
	client.ping()
	testwait.Until(t, "the pong of a ping sent after the sub of "+bus.DeliverSubject(s.id), func() (string, bool) {
		select {
		case <-client.pongs:
			return "a pong", true
		case err := <-client.closed:
			t.Fatalf("the socket of %s closed before its first pong: %v", s.id, err)
		default:
		}
		return "no pong yet", false
	})
	return client
}

// publish stores a message to s's agent subject as Dispatch's user, and answers it and the stream
// sequence it was stored at.
func (r *relayLiveRig) publish(t *testing.T, session string) (contracts.Envelope, uint64) {
	t.Helper()
	subject := contracts.LegacyAgentSubject(session)
	item := listenerTestEnvelope(subject, "relay-live-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	ack, err := r.dispatch.JS().Publish(subject, marshalListenerEnvelope(t, item), natsgo.Context(testnats.Context(t)))
	if err != nil {
		t.Fatalf("store a message to %s: %v", session, err)
	}
	return item, ack.Sequence
}

// answer answers a msg frame received and then done, as a session that wrote it does.
func answer(client *relaySocketClient, frame relayFrameRead) {
	client.pub(frame.Reply, relayReplyReceived)
	client.pub(frame.Reply, relayReplyDone)
}

// requireClosed waits for the server to close client with code and reason, passing over the data
// frames it sends meanwhile (closeAfterFrames); what names the change the close follows, which a
// failure repeats. It waits through testwait, with no bound of its own.
func requireClosed(t *testing.T, client *relaySocketClient, code int, reason, what string) {
	t.Helper()
	if gotCode, gotReason := client.closeAfterFrames(what); gotCode != code || gotReason != reason {
		t.Fatalf("%s: the socket closed %d %q, want %d %q", what, gotCode, gotReason, code, reason)
	}
}

// awaitAckFloor waits, through testwait, for the session consumer of session to cover seq with its
// ack floor, read as relayLiveReader, and fails the row, naming what, at once on a data frame client
// holds meanwhile: the row stores nothing while it waits, so such a frame is one the socket sent
// before, sent again. A close the client holds is left for the row to read.
func (r *relayLiveRig) awaitAckFloor(t *testing.T, client *relaySocketClient, session string, seq uint64, what string) {
	t.Helper()
	name, ok := bus.SessionConsumerName(session)
	if !ok {
		t.Fatalf("%s: %s names no session consumer", what, session)
	}
	conn, err := testnats.AwaitConnectSeed(t, r.uri, r.seeds[relayLiveReader])
	if err != nil {
		t.Fatalf("%s: connect as %s: %v", what, relayLiveReader, err)
	}
	defer conn.Close()
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("%s: open JetStream as %s: %v", what, relayLiveReader, err)
	}
	ctx := testnats.Context(t)
	testwait.Until(t, fmt.Sprintf("%s: the consumer of %s to cover %d with its ack floor", what, session, seq), func() (string, bool) {
		select {
		case frame := <-client.frames:
			t.Fatalf("%s: the socket sent the message %s again before the consumer of %s covered %d with its ack floor: %s", what, envelopeOf(t, frame).EventID, session, seq, frame.raw)
		default:
		}
		consumer, err := js.Consumer(ctx, bus.Stream, name)
		if errors.Is(err, jetstream.ErrConsumerNotFound) {
			return "no consumer", false
		}
		if err != nil {
			t.Fatalf("%s: read the consumer of %s as %s: %v", what, session, relayLiveReader, err)
		}
		info := consumer.CachedInfo()
		return fmt.Sprintf("ack floor %d, %d pending ack", info.AckFloor.Stream, info.NumAckPending), info.AckFloor.Stream >= seq
	})
}

// requireExpiry fails the row, naming what, unless err, the end of a socket client's read, is the
// socket's close at its token's expiry (4401 credential_expired).
func requireExpiry(t *testing.T, err error, what string) {
	t.Helper()
	var closed *websocket.CloseError
	if !errors.As(err, &closed) || closed.Code != relaySocketCloseExpired || closed.Text != relaySocketReasonExpired {
		t.Fatalf("%s: the socket closed (%v), want it open, or closed %d %q at its token's expiry", what, err, relaySocketCloseExpired, relaySocketReasonExpired)
	}
}

// pongOrExpiry sends client a ping and waits, through testwait, for the first of its pong or the
// socket's close, and reports whether the socket closed. The close must be its token's expiry
// (requireExpiry), and a data frame fails the row at once, naming what: the row stores nothing
// meanwhile, and the client's reader hands frames, the pong and the close over in the order the
// connection carries them, so a frame the server wrote before either is held by then.
func pongOrExpiry(t *testing.T, client *relaySocketClient, what string) bool {
	t.Helper()
	requireNoFrame := func() {
		t.Helper()
		select {
		case frame := <-client.frames:
			t.Fatalf("%s: the socket sent %s, want only the pong of the client's ping or its token's expiry", what, frame.raw)
		default:
		}
	}
	if !client.pingUnlessClosing() {
		err := testwait.Receive(t, what+": the close the client answered before its ping", client.closed)
		requireNoFrame()
		requireExpiry(t, err, what)
		return true
	}
	var closed error
	testwait.Until(t, what+": the pong of the client's ping, or the socket's close", func() (string, bool) {
		select {
		case <-client.pongs:
			return "a pong", true
		case closed = <-client.closed:
			return "a close", true
		default:
		}
		requireNoFrame()
		return "no pong and no close yet", false
	})
	requireNoFrame()
	if closed == nil {
		return false
	}
	requireExpiry(t, closed, what)
	return true
}

// nextOrExpiry waits, through testwait, for client's next data frame and returns it, or reports
// false when the socket closes at its token's expiry (requireExpiry) before one comes. A frame the
// reader queued before the close came first on the wire, and is the next frame.
func nextOrExpiry(t *testing.T, client *relaySocketClient, what string) (relayFrameRead, bool) {
	t.Helper()
	var frame relayFrameRead
	var closed error
	testwait.Until(t, what, func() (string, bool) {
		select {
		case frame = <-client.frames:
			return frame.raw, true
		default:
		}
		select {
		case err := <-client.closed:
			select {
			case frame = <-client.frames:
				client.closed <- err
				return frame.raw, true
			default:
			}
			closed = err
			return err.Error(), true
		default:
		}
		return "no frame and no close yet", false
	})
	if closed != nil {
		requireExpiry(t, closed, what)
		return relayFrameRead{}, false
	}
	return frame, true
}

// brokerAsks counts the introspections the broker answered the replicas, by the token each asked
// about (the token of the request's form, ciphertoken.IntrospectPath), each once the broker's
// answer has been handed back through the rig's proxy. A row reads it to prove that a socket's own
// token was checked afresh (awaitTwoChecks): ciphertokentest.StubBroker.Count counts every token's
// introspections, and the real broker counts none a row can read.
type brokerAsks struct {
	mu       sync.Mutex
	answered map[string]int
}

// count is next, counting each introspection it answers.
func (a *brokerAsks) count(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != ciphertoken.IntrospectPath {
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "unreadable introspection", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		form, _ := url.ParseQuery(string(body))
		next.ServeHTTP(w, r)
		a.mu.Lock()
		a.answered[form.Get("token")]++
		a.mu.Unlock()
	})
}

// of is how many introspections of token the broker has answered the replicas.
func (a *brokerAsks) of(token string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.answered[token]
}

// awaitTwoChecks waits, through testwait, for the broker to answer the replicas an introspection of
// token past from (a count of asks the row took once the change it holds client's socket through
// was seen), then for a second one past that first, and then for the pong of a ping client sends
// after them. A socket's watch checks its token one check at a time and returns on a closing
// verdict before it starts another (relaySocket.watch), so the second answer shows that the
// verdict on the first, an answer the broker gave after the change, kept the socket; and a close
// frame the server wrote before it answered the ping reaches client ahead of the pong. It returns
// nil once that pong came, or the close client read first, which the row judges.
func (r *relayLiveRig) awaitTwoChecks(t *testing.T, client *relaySocketClient, token string, from int, what string) error {
	t.Helper()
	var closed error
	fresh := func(past int, which string) int {
		t.Helper()
		return testwait.Until(t, what+": the broker to answer "+which+" introspection of its token", func() (int, bool) {
			select {
			case closed = <-client.closed:
				return 0, true
			default:
			}
			answered := r.asks.of(token)
			return answered, answered > past
		})
	}
	first := fresh(from, "a fresh")
	if closed != nil {
		return closed
	}
	fresh(first, "a second fresh")
	if closed != nil {
		return closed
	}
	if !client.pingUnlessClosing() {
		return testwait.Receive(t, what+": the close the client answered before its ping", client.closed)
	}
	testwait.Until(t, what+": the pong of a ping sent after the second answer", func() (string, bool) {
		select {
		case <-client.pongs:
			return "a pong", true
		case closed = <-client.closed:
			return "a close", true
		default:
		}
		return "no pong and no close yet", false
	})
	return closed
}

// relayCloseMessage is the listener's own record of a relay socket's close (relaySocket.end), which
// it logs once the close frame's write has returned.
const relayCloseMessage = "listener: relay socket closed"

// relayCloseLine is one line relayCloseMessage of a replica's output, as a row reads it: the
// close's code and reason, whether the listener wrote its close frame (written), the moment the
// listener began the close (began) and the wall-clock moment the frame's write returned
// (writtenAt). The line's own time is the log record's, and no reading looks at it. unread names
// each time the line does not carry as RFC 3339, which every reading refuses.
type relayCloseLine struct {
	code             int
	reason           string
	written          bool
	began, writtenAt time.Time
	unread           []string
	record           map[string]any
}

// readRelayCloseLine reads record, a decoded line relayCloseMessage (edgeLogLines).
func readRelayCloseLine(record map[string]any) relayCloseLine {
	line := relayCloseLine{record: record}
	code, _ := record["code"].(float64)
	line.code = int(code)
	line.reason, _ = record["reason"].(string)
	line.written, _ = record["written"].(bool)
	read := func(key string) time.Time {
		text, _ := record[key].(string)
		at, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			line.unread = append(line.unread, fmt.Sprintf("%s %q is no time", key, text))
		}
		return at
	}
	line.began, line.writtenAt = read("began"), read("written_at")
	return line
}

// closeLine waits, through testwait, for the nth line relayCloseMessage (0 for the first) that p
// logs for session, and fails the row at once when p exits before it.
func (p *listenerProcess) closeLine(t *testing.T, session string, n int) relayCloseLine {
	t.Helper()
	var record map[string]any
	testwait.Until(t, fmt.Sprintf("the listener's line %q number %d for %s", relayCloseMessage, n+1, session), func() (string, bool) {
		lines := edgeSessionLogLines(p.Output.String(), "INFO", relayCloseMessage, session)
		if len(lines) > n {
			record = lines[n]
			return "logged", true
		}
		select {
		case <-p.Exited:
			t.Fatalf("the replica exited after %d lines %q for %s, before the one the row waits for:\n%s", len(lines), relayCloseMessage, session, p.Output.String())
		default:
		}
		return fmt.Sprintf("%d such lines", len(lines)), false
	})
	return readRelayCloseLine(record)
}

// closeFaults is what keeps line from recording a close of code and reason whose frame the
// listener wrote: the close's code and reason, written, and a time the line does not carry.
func (line relayCloseLine) closeFaults(code int, reason string) []string {
	var faults []string
	if line.code != code || line.reason != reason {
		faults = append(faults, fmt.Sprintf("closed %d %q, want %d %q", line.code, line.reason, code, reason))
	}
	if !line.written {
		faults = append(faults, "its close frame was not written, so it never reached the client")
	}
	return append(faults, line.unread...)
}

// requireExpired fails the row, naming what, unless line records the close of a token at its exp:
// 4401 credential_expired, its frame written, and begun not before exp, compared to the
// nanosecond. It reads when the close began, never when it was logged, so a close begun before
// the exp and logged after it is refused.
func (line relayCloseLine) requireExpired(t *testing.T, exp time.Time, what string) {
	t.Helper()
	faults := line.closeFaults(relaySocketCloseExpired, relaySocketReasonExpired)
	if line.began.Before(exp) {
		faults = append(faults, fmt.Sprintf("began at %s, before the token's exp %s", line.began.UTC().Format(time.RFC3339Nano), exp.UTC().Format(time.RFC3339Nano)))
	}
	line.require(t, faults, what)
}

// requireRevoked fails the row, naming what, unless line records the close of a token the broker
// stopped holding live before its exp: 4403 credential_refused, its frame written, and the frame's
// write returned not after exp, compared to the nanosecond. A close decided before the exp but
// written after it is refused.
func (line relayCloseLine) requireRevoked(t *testing.T, exp time.Time, what string) {
	t.Helper()
	faults := line.closeFaults(relaySocketCloseRefused, relaySocketReasonRefused)
	if line.writtenAt.After(exp) {
		faults = append(faults, fmt.Sprintf("its close frame's write returned at %s, after the token's exp %s", line.writtenAt.UTC().Format(time.RFC3339Nano), exp.UTC().Format(time.RFC3339Nano)))
	}
	line.require(t, faults, what)
}

// require fails the row, naming what and the line, when faults names any.
func (line relayCloseLine) require(t *testing.T, faults []string, what string) {
	t.Helper()
	if len(faults) > 0 {
		t.Fatalf("%s: the listener's line %q %v: %s", what, relayCloseMessage, line.record, strings.Join(faults, "; "))
	}
}

// Row 1: a message to S is stored, replica A relays it, replica B's socket forwards it under sid 1
// with its receipt subject under bus.RelayReplyPrefix, the client answers done over the socket, B
// publishes that on the receipt subject, and A acks the message: the session consumer's ack floor,
// read as a user granted the consumer's info alone (relayLiveReader), comes to cover the message,
// and a data frame before it does fails the row at once. A floor that covers the message rules out
// its being sent again: the consumer delivers no message it holds acknowledged, and A's relay
// restarts at the floor (relayNATS). Then the socket must be open but for its token's 30 s expiry:
// the client's ping is answered by its pong, or the socket closes 4401 credential_expired, which
// the listener's own record of the close says began not before the token's exp
// (relayCloseLine.requireExpired), and the client opens it again with a fresh token, as it does;
// any other close fails the row. A pong can overtake a frame queued for the socket's data writer,
// so the row ends with a marker: a second message stored for S must be the next data frame, on the
// socket open then, or on the one opened again where it closes at its token's expiry first. The
// server refused nothing under the rendered grants. A pong ends the row's look at the socket, so a
// close at a later check, or the message sent again after it, is held in process on the sockets'
// fake clock by TestARelaySocketSendsAnAnsweredFrameNoMoreThroughItsChecks, through the 65 s this
// row once watched (bus.SessionConsumerAckWait plus 5 s), and across a reopen at the token's expiry
// by TestAReopenedRelaySocketIsSentNoFrameAnsweredBeforeItsTokenExpired (relay_socket_test.go).
// Controls: the replicas rendered natsgrant.Listener, and the row fails naming the server's refusal
// of the replica's own inbox prefix (natsgrant.EdgeInboxPrefix); the edge grant rendered without
// its subscribe of the receipts, A never acks the message, its relay sends it again after its
// receipt wait and pause, and the row fails at the wait for the floor naming the frame sent again.
func TestARelaySocketCarriesFramesAndReceiptsUnderTheEdgeGrant(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{})
	s := rig.login(t, "ses_live_carried", relayLivePerson)
	token := rig.mustTrade(t, s)
	client := rig.open(t, s, token.token)
	rig.register(t, s, token.token, "epoch-1")

	sent, seq := rig.publish(t, s.id)
	frame := client.frame("the message " + sent.EventID + " under sid 1")
	if got := envelopeOf(t, frame); got.EventID != sent.EventID || frame.sid(t) != 1 {
		t.Fatalf("the socket sent %s, want the message %s under sid 1", frame.raw, sent.EventID)
	}
	if !strings.HasPrefix(frame.Reply, bus.RelayReplyPrefix) {
		t.Fatalf("the frame's receipt subject is %q, want one under %s", frame.Reply, bus.RelayReplyPrefix)
	}
	answer(client, frame)
	answered := "the message " + sent.EventID + " answered done"
	rig.awaitAckFloor(t, client, s.id, seq, answered)

	// reopen opens the socket again with a fresh token once it closed at its token's expiry, as the
	// client does, the listener's own record of the close saying it began not before the exp of
	// the token it closed.
	expiries := 0
	reopen := func(what string) {
		t.Helper()
		rig.b.closeLine(t, s.id, expiries).requireExpired(t, token.exp, what)
		expiries++
		token = rig.mustTrade(t, s)
		client = rig.open(t, s, token.token)
	}
	if pinged := answered + ", then the client's ping"; pongOrExpiry(t, client, pinged) {
		reopen(pinged)
	}
	marker, _ := rig.publish(t, s.id)
	next := "the marker " + marker.EventID + ", the next data frame after " + answered
	for {
		if frame, ok := nextOrExpiry(t, client, next); ok {
			requireEvent(t, frame, marker, next, sent)
			break
		}
		reopen(next)
	}
	rig.requireNoViolation(t)
}

// Row 2: a sub to another session's relay subject and to the session's own agent-stream control
// subject are each answered subject_not_granted, and a pub to a receipt subject the socket never
// forwarded is publish_not_granted. Each sub is followed by a ping, and its refusal is the frame
// the client holds once that ping's pong is in: the socket's reader handles each frame whole before
// it reads the next (relaySocket.read), so a sub answered nothing by then is one B took. That the
// refused subscription was never made, which a window here once watched for a frame of the other
// session's, is read from the socket's own state in one process
// (TestARelaySocketTakesNoSubscriptionOfASubItRefuses, relay_socket_test.go). No marker on this row
// could hold it: B forwards each subscription on a goroutine of its own, so a frame of the
// session's own published after the other session's orders nothing between the two, and the
// window's frame named a receipt subject that B's receipt check refuses whatever it subscribed.
// Control: the subject check removed; B takes the sub, which is answered nothing ahead of the
// pong, and the row fails naming it.
func TestARelaySocketRefusesAnotherSessionsSubjects(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{})
	s := rig.login(t, "ses_live_refused", relayLivePerson)
	const other = "ses_live_someone_else"
	client := rig.open(t, s, rig.mustTrade(t, s).token)

	for sid, subject := range map[int]string{2: bus.DeliverSubject(other), 3: "agentstream." + s.id + ".control"} {
		client.sub(sid, subject)
		client.ping()
		testwait.Receive(t, "the pong of a ping sent after the sub of "+subject, client.pongs)
		select {
		case frame := <-client.frames:
			if frame.Op != "err" || frame.Code != relayErrSubjectNotGranted || frame.sid(t) != int64(sid) {
				t.Fatalf("a sub to %s was answered %s, want err %s for sid %d", subject, frame.raw, relayErrSubjectNotGranted, sid)
			}
		default:
			t.Fatalf("a sub to %s was answered nothing ahead of the pong of a ping sent after it, want err %s for sid %d: B took it", subject, relayErrSubjectNotGranted, sid)
		}
	}
	client.pub(bus.RelayReplyPrefix+"never.forwarded", relayReplyDone)
	if frame := client.frame("the answer to a pub to a receipt subject never forwarded"); frame.Op != "err" || frame.Code != relayErrPublishNotGranted {
		t.Fatalf("a pub to a receipt subject never forwarded was answered %s, want err %s", frame.raw, relayErrPublishNotGranted)
	}
	rig.requireNoViolation(t)
}

// Row 3: a send to S from a second session makes A probe S's relay subject, which B's socket
// subscribes; the send reads S connected, and the client is sent the message and no probe frame.
// The probe's reply is A's inbox, under the edge machine's inbox prefix and no relay receipt, so
// forward's filters of the probe's header and of the stray reply each keep it from the client:
// the control that makes the row fail is both removed ("the socket forwarded the connection
// probe"); either alone removed, the other stops the probe and the row passes. That no probe frame
// came is read from frames that come after it: the send stores the message only once its probe
// has ended, on the connection that sent the probe, so the server routes the probe to B's one
// subscription ahead of the message's frame and of a marker stored after the message, and B's
// socket writes its frames in the order that subscription hands them on; so the message and then
// the marker must be the client's next two data frames. Its second half is its own control: the
// socket closed first, and a send reads S stopped once B's unsubscribe has reached the server.
func TestAProbeOfASocketSessionReadsConnected(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{})
	s := rig.login(t, "ses_live_probed", relayLivePerson)
	sender := rig.login(t, "ses_live_sender", relayLivePerson)
	token := rig.mustTrade(t, s).token
	client := rig.open(t, s, token)
	rig.register(t, s, token, "epoch-1")
	senderToken := rig.mustTrade(t, sender).token

	send := func() string {
		t.Helper()
		status, body := rig.call(t, sender, rig.a, senderToken, http.MethodPost, "/v1/messages/send",
			`{"target_session":"`+s.id+`","source_session":"`+sender.id+`","source":"agent","message":"are you there?"}`)
		if status != http.StatusOK {
			t.Fatalf("the send to %s was answered %d %s", s.id, status, body)
		}
		var answer struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal([]byte(body), &answer); err != nil {
			t.Fatalf("decode the send's answer %s: %v", body, err)
		}
		return answer.State
	}
	if state := send(); state != sessionStateConnected {
		t.Fatalf("a send to %s, whose socket subscribes its relay subject, read %q, want %q", s.id, state, sessionStateConnected)
	}
	frame := client.frame("the message the send stored")
	if _, probe := frame.Headers[bus.ConnectionProbeHeader]; probe {
		t.Fatalf("the socket forwarded the connection probe: %s", frame.raw)
	}
	if item := envelopeOf(t, frame); item.PayloadSummary != "are you there?" {
		t.Fatalf("the socket sent %s, want the message the send stored", frame.raw)
	}
	answer(client, frame)
	marker, _ := rig.publish(t, s.id)
	next := client.frame("the marker " + marker.EventID + ", the next data frame after the message")
	if _, probe := next.Headers[bus.ConnectionProbeHeader]; probe {
		t.Fatalf("the socket forwarded the connection probe after the message: %s", next.raw)
	}
	requireEvent(t, next, marker, "the marker stored after the message", envelopeOf(t, frame))

	if err := client.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), client.controlDeadline()); err != nil {
		t.Fatalf("close the socket: %v", err)
	}
	testwait.Receive(t, "the client's read to end once it closed its socket", client.closed)
	testwait.Until(t, "a send to "+s.id+", whose socket closed, to read "+sessionStateStopped+" once B's unsubscribe reached the server", func() (string, bool) {
		state := send()
		return state, state == sessionStateStopped
	})
	rig.requireNoViolation(t)
}

// Row 4: with the 30 s tokens, the open socket closes 4401 credential_expired at its token's
// expiry, and the listener's own record of that close says it wrote the close frame and began the
// close not before the exp the broker issued for the token (relayCloseLine.requireExpired); a
// message stored after the close reaches S only once it opens again with a fresh token, and the
// message it held unanswered at the close is sent again, so no frame is lost. That the close comes
// at the exp, and no sooner, on the listener's clock is held in process by
// TestAnOpenSocketClosesAtItsTokensExpiry. Control: the check loop removed; the socket stays open
// past the expiry, and the row's wait for the close gives up naming it.
func TestAnOpenSocketClosesWhenItsTokenExpires(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{})
	s := rig.login(t, "ses_live_expired", relayLivePerson)
	token := rig.mustTrade(t, s)
	client := rig.open(t, s, token.token)
	rig.register(t, s, token.token, "epoch-1")

	held, _ := rig.publish(t, s.id)
	if got := envelopeOf(t, client.frame("the message "+held.EventID+" while the token is live")); got.EventID != held.EventID {
		t.Fatalf("the socket sent %s, want %s", got.EventID, held.EventID)
	}
	expiring := "its token expiring at " + token.exp.UTC().Format(time.RFC3339)
	requireClosed(t, client, relaySocketCloseExpired, relaySocketReasonExpired, expiring)
	rig.b.closeLine(t, s.id, 0).requireExpired(t, token.exp, expiring)
	after, _ := rig.publish(t, s.id)

	fresh := rig.mustTrade(t, s)
	reopened := rig.open(t, s, fresh.token)
	rig.register(t, s, fresh.token, "epoch-2")
	seen := map[string]bool{}
	testwait.Until(t, "after the reopen, both "+held.EventID+" (unanswered at the close) and "+after.EventID+" (stored after it)", func() (string, bool) {
		var frame relayFrameRead
		if _, ok := reopened.nextFrame("a frame after the reopen", &frame)(); ok {
			seen[envelopeOf(t, frame).EventID] = true
			answer(reopened, frame)
		}
		return fmt.Sprintf("the socket was sent %v", seen), seen[held.EventID] && seen[after.EventID]
	})
	rig.requireNoViolation(t)
}

// Row 5: the broker revokes S's token (POST /v1/oauth/revoke); the open socket closes 4403
// credential_refused long before its expiry: the listener's own record of that close says it
// wrote the close frame, and that the write returned not after the exp the broker issued for the
// token (relayCloseLine.requireRevoked). The revoked token opens no socket again. Control: the
// check loop removed; the socket stays open, and the row's wait for the close gives up naming it.
func TestAnOpenSocketClosesWhenItsTokenIsRevoked(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{})
	s := rig.login(t, "ses_live_revoked", relayLivePerson)
	token := rig.mustTrade(t, s)
	client := rig.open(t, s, token.token)
	rig.register(t, s, token.token, "epoch-1")

	rig.revoke(t, token.token)
	requireClosed(t, client, relaySocketCloseRefused, relaySocketReasonRefused, "its token's revoke")
	rig.b.closeLine(t, s.id, 0).requireRevoked(t, token.exp, "its token's revoke")
	if _, response, err := rig.dial(t, s, rig.b, token.token); err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("an upgrade with the revoked token = %v (%s), want 401", err, describeUpgrade(response))
	}
	rig.requireNoViolation(t)
}

// Row 5b: an owner's Reset, as a removal does, makes Dispatch relay the broker's revoke of each
// device login the person approved (POST /v1/launcher-credentials/{id}/revoke-by-approver), which
// ends every token traded from it. The open socket closes 4403 credential_refused long before its
// token's expiry, as the listener's own record of the close says (relayCloseLine.requireRevoked,
// as row 5's); the traded token opens no socket again, and the login's refresh is refused, so the
// machine trades for no other token.
//
// Control, in the same row: the other person's socket, whose login stands, stays open through two
// checks of its own token after the close (awaitTwoChecks). Its token lives 30 s, so a 4401
// credential_expired close of it is its own expiry where the listener's line for it says the
// close began not before that token's exp (relayCloseLine.requireExpired), and the row then
// trades the person a fresh token, opens again and waits again; any other close fails the row at
// once. And the check loop removed, the socket stays open past the revoke, and the row's wait for
// the close gives up naming it.
func TestAnOpenSocketClosesAfterAResetRevokesItsLogin(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{})
	reset := rig.login(t, "ses_live_reset", relayLivePerson)
	kept := rig.login(t, "ses_live_reset_kept", relayLiveOtherPerson)
	resetToken, keptToken := rig.mustTrade(t, reset), rig.mustTrade(t, kept)
	resetClient, keptClient := rig.open(t, reset, resetToken.token), rig.open(t, kept, keptToken.token)
	rig.register(t, reset, resetToken.token, "epoch-1")

	rig.revokeLogin(t, reset, relayLivePerson)
	revoke := relayLivePerson + "'s device login's revoke"
	requireClosed(t, resetClient, relaySocketCloseRefused, relaySocketReasonRefused, revoke)
	// Taken only once the close is seen, so a check of the kept token that the broker answered
	// before it counts for nothing.
	from := rig.asks.of(keptToken.token)
	rig.b.closeLine(t, reset.id, 0).requireRevoked(t, resetToken.exp, revoke)
	if _, response, err := rig.dial(t, reset, rig.b, resetToken.token); err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("an upgrade with the token traded from the revoked login = %v (%s), want 401", err, describeUpgrade(response))
	}
	if _, err := reset.login.Refresh(t, reset.key, reset.machine); err == nil {
		t.Fatal("the revoked device login's refresh was answered with a token, want it refused")
	}

	standing := relayLiveOtherPerson + "'s socket, whose login stands"
	for expiries := 0; ; expiries++ {
		err := rig.awaitTwoChecks(t, keptClient, keptToken.token, from, standing)
		if err == nil {
			break
		}
		var closed *websocket.CloseError
		if !errors.As(err, &closed) || closed.Code != relaySocketCloseExpired || closed.Text != relaySocketReasonExpired {
			t.Fatalf("%s: the socket closed (%v) before two checks of its token after the revoke, want it open", standing, err)
		}
		rig.b.closeLine(t, kept.id, expiries).requireExpired(t, keptToken.exp, standing+", closed 4401 before two checks of its token")
		keptToken = rig.mustTrade(t, kept)
		keptClient = rig.open(t, kept, keptToken.token)
		from = rig.asks.of(keptToken.token)
	}
	rig.requireNoViolation(t)
}

// Row 6: the project-access stand-in stops listing PRIV for S's person. The open socket stays open
// until its token's expiry, since the token stays live until then, and closes 4401
// credential_expired, never the 4403 of a changed answer: the listener's own record of the close
// says it began not before the token's exp (relayCloseLine.requireExpired), and the other person's
// socket closes 4401 at its own token's exp the same way. The broker's client of the stand-in
// reads a clock the row moves past projectaccess.CacheTTL from the removal, the bound the broker
// gives a removal, so the reopen's trade is refused naming the project when it is asked. That the
// close comes at the exp, and no sooner, on the listener's clock is held in process by
// TestAnOpenSocketClosesAtItsTokensExpiry, whose broker answer still lists the project, as a
// removal leaves a live token's answer. Control, in the same row: the other person, kept on the
// list, is traded a fresh token and opens the socket again.
func TestAnOpenSocketClosesWhenItsPersonLosesTheProject(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{})
	removed := rig.login(t, "ses_live_removed", relayLivePerson)
	kept := rig.login(t, "ses_live_kept", relayLiveOtherPerson)
	removedToken, keptToken := rig.mustTrade(t, removed), rig.mustTrade(t, kept)
	removedClient, keptClient := rig.open(t, removed, removedToken.token), rig.open(t, kept, keptToken.token)
	rig.register(t, removed, removedToken.token, "epoch-1")
	rig.register(t, kept, keptToken.token, "epoch-1")

	rig.access.SetRow(relayLiveProject, projectaccesstest.Row{Visibility: "private", Owner: "owner@example.com", Listed: []string{relayLiveOtherPerson}})
	rig.accessClock.Advance(projectaccess.CacheTTL + time.Second)
	left := relayLivePerson + "'s token, after the person left " + relayLiveProject
	requireClosed(t, removedClient, relaySocketCloseExpired, relaySocketReasonExpired, left)
	rig.b.closeLine(t, removed.id, 0).requireExpired(t, removedToken.exp, left)
	stays := relayLiveOtherPerson + "'s token"
	requireClosed(t, keptClient, relaySocketCloseExpired, relaySocketReasonExpired, stays)
	rig.b.closeLine(t, kept.id, 0).requireExpired(t, keptToken.exp, stays)

	if refused := rig.trade(t, removed); refused.status != http.StatusBadRequest || !strings.Contains(refused.description, relayLiveProject) {
		t.Fatalf("the reopen's trade for %s, past projectaccess.CacheTTL from the removal on the broker's clock, was answered %d %q, want 400 naming %s",
			relayLivePerson, refused.status, refused.description, relayLiveProject)
	}
	rig.open(t, kept, rig.mustTrade(t, kept).token)
	rig.requireNoViolation(t)
}

// Row 7, on ciphertokentest's stand-in: the broker answers S's token first with [PRIV], then with
// [INFRA PRIV], and a second token first with [PRIV], then with [INFRA]; each change closes the
// socket 4403 credential_refused. The replicas serve INFRA and PRIV both, so every answer passes
// the edge's admission and only the comparison with the caller the socket was opened as closes it.
// Control: the comparison removed; the socket stays open, and the row's wait for the close gives
// up naming the answer.
func TestAnOpenSocketClosesWhenTheAnswersProjectsChange(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{stub: true, edgeProjects: "INFRA,PRIV"})
	s := newRelayLiveSession(t, "ses_live_changed")
	says := func(token string, projects ...string) {
		rig.stub.Says(token, stubAnswer(t, s, relayLivePerson, projects...))
	}
	const first, second = "access-token-first-answered-priv", "access-token-second-answered-priv"
	says(first, relayLiveProject)
	client := rig.open(t, s, first)
	rig.register(t, s, first, "epoch-1")
	says(first, "INFRA", relayLiveProject)
	requireClosed(t, client, relaySocketCloseRefused, relaySocketReasonRefused, "the answer [INFRA PRIV]")

	says(second, relayLiveProject)
	client = rig.open(t, s, second)
	says(second, "INFRA")
	requireClosed(t, client, relaySocketCloseRefused, relaySocketReasonRefused, "the answer [INFRA]")
	rig.requireNoViolation(t)
}

// Row 8: the broker stops answering the replicas; the open socket closes 1013 broker_unavailable,
// and a new upgrade is refused 503, so the client comes back rather than discards its token.
// Control: Live's error read as a live answer; the socket stays open, and the row's wait for the
// close gives up naming it.
func TestAnOpenSocketClosesWhileTheBrokerCannotBeAsked(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{})
	s := rig.login(t, "ses_live_unasked", relayLivePerson)
	token := rig.mustTrade(t, s)
	client := rig.open(t, s, token.token)
	rig.register(t, s, token.token, "epoch-1")

	rig.proxy.Close()
	requireClosed(t, client, websocket.CloseTryAgainLater, relaySocketReasonBrokerUnavailable, "the broker stopped")
	if _, response, err := rig.dial(t, s, rig.b, token.token); err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("an upgrade while the broker cannot be asked = %v (%s), want 503", err, describeUpgrade(response))
	}
	rig.requireNoViolation(t)
}

// Row 9, on ciphertokentest's stand-in: the broker answers S's token live, then answers its person
// held (ciphertoken.Caller.Held), as it does once Dispatch holds that person. The open socket,
// which carried S's frames until then, closes 4403 membership_held long before the token's hour,
// and an upgrade with the same token is refused 401, as apiAuth refuses a held person's token.
// Controls: in the same row, another person's socket, whose answer names no hold, stays open
// through two checks of its own token after the close (awaitTwoChecks), and its token lives an
// hour, so any close of it fails the row; and the held check removed from verdict, the socket
// stays open and the row's wait for the close gives up naming it.
func TestAnOpenSocketClosesWhenItsPersonIsHeld(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{stub: true})
	held, kept := newRelayLiveSession(t, "ses_live_held"), newRelayLiveSession(t, "ses_live_held_kept")
	const heldToken, keptToken = "access-token-of-a-held-person", "access-token-of-a-person-not-held"
	rig.stub.Says(heldToken, stubAnswer(t, held, relayLivePerson, relayLiveProject))
	rig.stub.Says(keptToken, stubAnswer(t, kept, relayLiveOtherPerson, relayLiveProject))
	heldClient, keptClient := rig.open(t, held, heldToken), rig.open(t, kept, keptToken)
	rig.register(t, held, heldToken, "epoch-1")
	sent, _ := rig.publish(t, held.id)
	if got := envelopeOf(t, heldClient.frame("the message "+sent.EventID+" before the hold")); got.EventID != sent.EventID {
		t.Fatalf("the socket sent %s, want %s", got.EventID, sent.EventID)
	}

	answer := stubAnswer(t, held, relayLivePerson, relayLiveProject)
	answer.Held = true
	rig.stub.Says(heldToken, answer)
	requireClosed(t, heldClient, relaySocketCloseRefused, relaySocketReasonMembershipHeld, "the answer that "+relayLivePerson+" is held")
	// Taken only once the close is seen, so a check of the kept token that the broker answered
	// before it counts for nothing.
	from := rig.asks.of(keptToken)
	notHeld := relayLiveOtherPerson + "'s socket, whose answer names no hold"
	if err := rig.awaitTwoChecks(t, keptClient, keptToken, from, notHeld); err != nil {
		t.Fatalf("%s: the socket closed (%v) before two checks of its token after the hold, want it open: its token lives an hour", notHeld, err)
	}
	if _, response, err := rig.dial(t, held, rig.b, heldToken); err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("an upgrade with the held person's token = %v (%s), want 401", err, describeUpgrade(response))
	}
	rig.requireNoViolation(t)
}

// Row 10, on ciphertokentest's stand-in: the broker answers S's token live with its person not
// held until an hour ahead, then not held only until a deadline that has passed
// (oauthwire.NotHeldUntilPassed, what its hold gate writes once an IAP deployment's Dispatch has
// had no active Workspace Directory answer for the person in 24 hours: ciphertoken.Verifier.Lapsed).
// The open socket, which carried S's frames until then, closes 1013 deadline_passed, and an upgrade
// with the same token is refused 503, so the client comes back rather than discards its token.
// Controls: in the same row, another person's socket, whose deadline stays an hour ahead, stays
// open through two checks of its own token after the close (awaitTwoChecks), and its token lives
// an hour, so any close of it fails the row; and the deadline check removed from verdict, the
// socket stays open and the row's wait for the close gives up naming it.
func TestAnOpenSocketClosesWhenItsPersonsDeadlinePasses(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{stub: true})
	lapsed, kept := newRelayLiveSession(t, "ses_live_lapsed"), newRelayLiveSession(t, "ses_live_lapsed_kept")
	const lapsedToken, keptToken = "access-token-of-a-person-past-the-deadline", "access-token-of-a-person-before-it"
	until := func(token string, s *relayLiveSession, person string, deadline int64) {
		answer := stubAnswer(t, s, person, relayLiveProject)
		answer.NotHeldUntil = deadline
		rig.stub.Says(token, answer)
	}
	ahead := time.Now().Add(time.Hour).Unix()
	until(lapsedToken, lapsed, relayLivePerson, ahead)
	until(keptToken, kept, relayLiveOtherPerson, ahead)
	lapsedClient, keptClient := rig.open(t, lapsed, lapsedToken), rig.open(t, kept, keptToken)
	rig.register(t, lapsed, lapsedToken, "epoch-1")
	sent, _ := rig.publish(t, lapsed.id)
	if got := envelopeOf(t, lapsedClient.frame("the message "+sent.EventID+" before the deadline passed")); got.EventID != sent.EventID {
		t.Fatalf("the socket sent %s, want %s", got.EventID, sent.EventID)
	}

	until(lapsedToken, lapsed, relayLivePerson, oauthwire.NotHeldUntilPassed)
	requireClosed(t, lapsedClient, websocket.CloseTryAgainLater, relaySocketReasonDeadlinePassed, "the answer that "+relayLivePerson+"'s deadline passed")
	// Taken only once the close is seen, so a check of the kept token that the broker answered
	// before it counts for nothing.
	from := rig.asks.of(keptToken)
	stillAhead := relayLiveOtherPerson + "'s socket, whose deadline is an hour ahead"
	if err := rig.awaitTwoChecks(t, keptClient, keptToken, from, stillAhead); err != nil {
		t.Fatalf("%s: the socket closed (%v) before two checks of its token after the other's deadline passed, want it open: its token lives an hour", stillAhead, err)
	}
	if _, response, err := rig.dial(t, lapsed, rig.b, lapsedToken); err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("an upgrade with the token past its person's deadline = %v (%s), want 503", err, describeUpgrade(response))
	}
	rig.requireNoViolation(t)
}
