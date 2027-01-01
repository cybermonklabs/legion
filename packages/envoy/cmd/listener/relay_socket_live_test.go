//go:build natslive

package main

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"
	"golang.org/x/oauth2"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oauthrefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

const (
	relayLiveProject     = "PRIV"
	relayLiveA           = "edge-a"
	relayLiveB           = "edge-b"
	relayLiveDispatch    = "edge-dispatch"
	relayLiveObserver    = "edge-observer"
	relayLivePerson      = "ada@example.com"
	relayLiveOtherPerson = "bob@example.com"
	relayLiveTokenLife   = 20 * time.Second
	relayLiveCheck       = time.Second
	relayLiveCloseBound  = relayLiveCheck + oauthwire.MaxValidFor + time.Second
)

type relayLiveRig struct {
	edgeLiveHub
	binary             string
	unsigned           *http.Client
	broker             *ciphertest.Rig
	access             *projectaccesstest.Server
	projects           *projectaccess.Client
	proxy              *httptest.Server
	answers            *relayLiveAnswers
	stub               *ciphertokentest.StubBroker
	a, b               *listenerProcess
	controlA, controlB *listenertest.Control
	lifecycle          *clocktest.Fake
	driver             *relayLiveDriver
	instances          map[*relaySocketClient]uint64
	seqA, seqB         uint64
	operation          sync.Mutex

	observer natsgo.JetStreamContext
}

type relayLiveOptions struct {
	stub         bool
	edgeProjects string
	accessClock  func() time.Time
}

func newRelayLiveRig(t *testing.T, options relayLiveOptions) *relayLiveRig {
	t.Helper()
	if options.edgeProjects == "" {
		options.edgeProjects = relayLiveProject
	}
	origin := time.Now().UTC().Truncate(time.Second)
	rig := &relayLiveRig{
		binary: observedRelayListenerBinary(t), lifecycle: clocktest.New(origin),
		driver: newRelayLiveDriver(origin), instances: make(map[*relaySocketClient]uint64),
	}

	grants := map[string]natsgrant.Permissions{
		relayLiveDispatch: natsgrant.Dispatch(relayLiveDispatch, storeWords),
		relayLiveObserver: {
			Publish:   []string{"$JS.API.CONSUMER.LIST." + bus.Stream},
			Subscribe: []string{"_INBOX.>"},
		},
	}
	for _, machineID := range []string{relayLiveA, relayLiveB} {
		grant, err := natsgrant.Edge(machineID, strings.Split(options.edgeProjects, ","))
		if err != nil {
			t.Fatalf("render the grant of replica %s for %s: %v", machineID, options.edgeProjects, err)
		}
		grants[machineID] = grant
	}
	rig.edgeLiveHub = startEdgeLiveHub(t, grants, relayLiveDispatch, bus.ListenerBuckets())
	observer, err := testnats.AwaitConnectSeed(t, rig.uri, rig.seeds[relayLiveObserver])
	if err != nil {
		t.Fatalf("connect the observer's user: %v", err)
	}
	t.Cleanup(observer.Close)
	if rig.observer, err = observer.JetStream(); err != nil {
		t.Fatalf("open JetStream on the observer's user: %v", err)
	}

	var brokerURL, accountToken string
	if options.stub {
		rig.stub = ciphertokentest.NewStubBroker(t)
		brokerURL, accountToken = rig.stub.Server.URL, edgeAccountToken
	} else {
		rig.access = projectaccesstest.NewServer(t,
			map[string]projectaccesstest.Row{relayLiveProject: {Visibility: "private", Owner: "owner@example.com", Listed: []string{relayLivePerson, relayLiveOtherPerson}}},
			map[string]string{relayLivePerson: "restricted", relayLiveOtherPerson: "restricted"})
		rig.projects = projectaccess.New(rig.access.URL, rig.access.Account, nil)
		if options.accessClock != nil {
			rig.projects.UseClock(options.accessClock)
		}
		rig.broker = ciphertest.NewRig(t, ciphertest.WithAccessLifetime(relayLiveTokenLife),
			ciphertest.WithAccessClock(rig.lifecycle), ciphertest.WithProjectAccess(rig.projects))
		transport := &http.Transport{DialContext: (&net.Dialer{}).DialContext}
		t.Cleanup(transport.CloseIdleConnections)
		rig.unsigned = &http.Client{Transport: transport}
		target, err := url.Parse(rig.broker.URL)
		if err != nil {
			t.Fatalf("read the broker's URL: %v", err)
		}
		proxy := httputil.NewSingleHostReverseProxy(target)
		proxy.Transport = listenerFixtureHTTP(t).Transport
		rig.answers = &relayLiveAnswers{now: rig.lifecycle.Now}
		rig.proxy = httptest.NewServer(rig.answers.relay(proxy))
		t.Cleanup(rig.proxy.Close)
		brokerURL, accountToken = rig.proxy.URL, rig.broker.ListenerToken
	}

	start := func(machineID string) (*listenerProcess, *listenertest.Control) {
		account := filepath.Join(t.TempDir(), "account-token")
		if err := os.WriteFile(account, []byte(accountToken), 0o600); err != nil {
			t.Fatal(err)
		}
		listener := listenertest.Start(t, listenertest.Options{
			Binary: rig.binary, NATSURL: rig.uri, MachineID: machineID,
			PublicURL: true, Observe: true, Unprovisioned: true,
			Env: []string{
				config.EdgeProjectsEnvVar + "=" + options.edgeProjects,
				EnvBrokerURL + "=" + brokerURL,
				EnvBrokerAccountTokenFile + "=" + account,
				bus.NkeySeedEnvVar + "=" + rig.seeds[machineID],
				"ENVOY_OBSERVATION_CLOCK_START=" + origin.Format(time.RFC3339),
			},
		})
		return &listenerProcess{Process: listener.Process, port: listener.Port}, listener.Control
	}
	rig.a, rig.controlA = start(relayLiveA)
	rig.b, rig.controlB = start(relayLiveB)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("replica A's output:\n%s", rig.a.Output.String())
			t.Logf("replica B's output:\n%s", rig.b.Output.String())
		}
	})
	rig.a.waitHealthy(t)
	rig.b.waitHealthy(t)
	for _, control := range []*listenertest.Control{rig.controlA, rig.controlB} {
		for _, name := range []string{"token-lifecycle", "socket-check"} {
			if got := control.NamedClock(t, name).Now; !got.Equal(origin) {
				t.Fatalf("%s began at %s, want shared lifecycle origin %s", name, got, origin)
			}
		}
	}
	return rig
}

func (r *relayLiveRig) requireNoViolation(t *testing.T) {
	t.Helper()
	if found := r.violations(t); len(found) > 0 {
		t.Fatalf("the server refused %d requests under the rendered grants: %q", len(found), found)
	}
}

func (r *relayLiveRig) acknowledged(session string) bool {
	delivered := false
	for info := range r.observer.ConsumersInfo(bus.Stream) {
		if !strings.Contains(info.Name, session) {
			continue
		}
		if info.NumAckPending != 0 || info.NumRedelivered != 0 {
			return false
		}
		delivered = delivered || info.Delivered.Consumer > 0
	}
	return delivered
}

type relayLiveSession struct {
	id         string
	key        *ecdsa.PrivateKey
	signer     *http.Client
	login      *ciphertest.Client
	credential string
	machine    *oauth2.Token
	renewed    time.Time
}

func newRelayLiveSession(t *testing.T, id string) *relayLiveSession {
	t.Helper()
	key := ciphertest.NewSigningKey(t)
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return &relayLiveSession{id: id, key: key, signer: &http.Client{Transport: cipherclient.NewDPoPTransport(key, transport)}}
}

func (r *relayLiveRig) stubAnswer(t *testing.T, s *relayLiveSession, person string, projects ...string) ciphertoken.Introspection {
	t.Helper()
	jkt, err := proof.Thumbprint(&s.key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint the key of %s: %v", s.id, err)
	}
	return ciphertoken.Introspection{
		Active: true, Session: s.id, Person: person, ProjectScope: ciphertoken.ProjectScopePerson, Projects: projects,
		ClientID: ciphertoken.ExchangeClientID, Thumbprint: jkt, ExpiresAt: r.lifecycle.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)),
	}
}

func (r *relayLiveRig) login(t *testing.T, id, person string) *relayLiveSession {
	t.Helper()
	finish := r.signedCall(t)
	defer finish()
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
	session.renewed = r.lifecycle.Now()
	return session
}

type tradeAnswer struct {
	status      int
	token       string
	expires     time.Time
	description string
}

func (r *relayLiveRig) tradeInWait(t *testing.T, s *relayLiveSession) (tradeAnswer, error) {
	t.Helper()
	finish := r.signedCall(t)
	defer finish()
	ctx := testwait.Context(t)
	pastGiveUp := func() bool {
		deadline, bounded := ctx.Deadline()
		return bounded && !time.Now().Before(deadline)
	}
	if r.lifecycle.Now().Sub(s.renewed) > relayLiveTokenLife/2 {
		renewed, err := s.login.Refresh(t, s.key, s.machine)
		if err != nil {
			r.driver.stop(err)
			if pastGiveUp() {
				return tradeAnswer{}, err
			}
			t.Fatalf("renew %s's device login: %v", s.id, err)
		}
		s.machine, s.renewed = renewed, r.lifecycle.Now()
	}
	form := url.Values{
		"grant_type":           {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"client_id":            {oauthwire.ExchangeClientID},
		"subject_token":        {s.machine.AccessToken},
		"subject_token_type":   {oauthwire.SubjectTokenTypeAccessToken},
		"session":              {s.id},
		oauthwire.FormProjects: {relayLiveProject},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, r.broker.URL+"/v1/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("build the trade: %v", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	asked := r.lifecycle.Now()
	response, err := (&http.Client{Transport: s.signer.Transport}).Do(request)
	if err != nil {
		r.driver.stop(err)
		if pastGiveUp() {
			return tradeAnswer{}, err
		}
		t.Fatalf("trade %s's device login: %v", s.id, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		r.driver.stop(err)
		return tradeAnswer{}, err
	}
	var answer struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Description string `json:"error_description"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		r.driver.stop(err)
		if pastGiveUp() {
			return tradeAnswer{}, err
		}
		t.Fatalf("decode the trade's answer (%d): %v", response.StatusCode, err)
	}
	return tradeAnswer{status: response.StatusCode, token: answer.AccessToken,
		expires: asked.Add(time.Duration(answer.ExpiresIn) * time.Second), description: answer.Description}, nil
}

func (r *relayLiveRig) mustTrade(t *testing.T, s *relayLiveSession) tradeAnswer {
	t.Helper()
	answer, err := r.tradeInWait(t, s)
	if err != nil {
		t.Fatalf("trade %s's device login: %v", s.id, err)
	}
	if answer.status != http.StatusOK || answer.token == "" {
		t.Fatalf("the trade of %s was answered %d %q", s.id, answer.status, answer.description)
	}
	return answer
}

func (r *relayLiveRig) askPersonNow(t *testing.T, person string) {
	t.Helper()
	finish := r.signedCall(t)
	defer finish()
	_, _ = r.projects.MemberKind(projectaccess.AskedNow(testwait.Context(t)), person)
}

func (r *relayLiveRig) revoke(t *testing.T, token string) {
	t.Helper()
	finish := r.signedCall(t)
	defer finish()
	form := url.Values{"token": {token}, "client_id": {oauthwire.ExchangeClientID}}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, r.broker.URL+"/v1/oauth/revoke", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("build the revoke: %v", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Authorization", "Bearer "+r.broker.UIToken)
	response, err := r.unsigned.Do(request)
	if err != nil {
		r.driver.stop(err)
		t.Fatalf("revoke the token: %v", err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		r.driver.stop(err)
		t.Fatalf("read the revoke's answer: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the revoke was answered %d %s", response.StatusCode, body)
	}
}

func (r *relayLiveRig) revokeLogin(t *testing.T, s *relayLiveSession, person string) {
	t.Helper()
	finish := r.signedCall(t)
	defer finish()
	if status, body := r.broker.UI(t, http.MethodPost, "/v1/launcher-credentials/"+s.credential+"/revoke-by-approver", map[string]any{"approver": person}); status != http.StatusOK {
		t.Fatalf("the revoke of %s's device login was answered %d %s", s.id, status, body)
	}
}

func (r *relayLiveRig) call(t *testing.T, s *relayLiveSession, edge *listenerProcess, token, method, path, body string) (int, string) {
	t.Helper()
	status, answer, gaveUp := r.callInWait(t, s, edge, token, method, path, body)
	if gaveUp != nil {
		t.Fatalf("%s %s: %v", method, path, gaveUp)
	}
	return status, answer
}

func (r *relayLiveRig) callInWait(t *testing.T, s *relayLiveSession, edge *listenerProcess, token, method, path, body string) (int, string, error) {
	t.Helper()
	finish := r.signedCall(t)
	defer finish()
	ctx := testwait.Context(t)
	request, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:"+strconv.Itoa(edge.port)+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build %s %s: %v", method, path, err)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Authorization", "DPoP "+token)
	response, err := s.signer.Do(request)
	if err != nil {
		r.driver.stop(err)
		if testwait.PastGiveUp(ctx) {
			return 0, "", err
		}
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		r.driver.stop(err)
		if testwait.PastGiveUp(ctx) {
			return 0, "", err
		}
		t.Fatalf("%s %s: read the answer: %v", method, path, err)
	}
	return response.StatusCode, string(answer), nil
}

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

type upgradeCapture struct{ last *http.Request }

func (c *upgradeCapture) RoundTrip(r *http.Request) (*http.Response, error) {
	c.last = r
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
}

func (r *relayLiveRig) dial(t *testing.T, s *relayLiveSession, edge *listenerProcess, token string) (*relaySocketClient, *http.Response, error) {
	t.Helper()
	finish := r.signedCall(t)
	defer finish()
	if edge != r.b {
		t.Fatal("the live lifecycle driver only admits sockets on B")
	}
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
	dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: testwait.UntilGiveUp(t)}
	conn, response, err := dialer.DialContext(testwait.Context(t), "ws://"+origin+relaySocketPath(s.id), header)
	if err != nil {
		if response == nil {
			r.driver.stop(err)
		} else {
			body, readErr := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if readErr != nil {
				r.driver.stop(readErr)
				t.Fatalf("read the refused upgrade's answer: %v", readErr)
			}
			response.Body = io.NopCloser(strings.NewReader(string(body)))
		}
		return nil, response, err
	}
	client := startRelaySocketClient(t, conn)
	r.awaitOpen(t, s.id, client)
	return client, response, nil
}

func (r *relayLiveRig) open(t *testing.T, s *relayLiveSession, token string) *relaySocketClient {
	t.Helper()
	client, gaveUp := r.openInWait(t, s, token)
	if gaveUp != nil {
		t.Fatalf("open the relay socket of %s on B: %v", s.id, gaveUp)
	}
	return client
}

func (r *relayLiveRig) openInWait(t *testing.T, s *relayLiveSession, token string) (*relaySocketClient, error) {
	t.Helper()
	client, response, err := r.dial(t, s, r.b, token)
	if err != nil {
		if testwait.UntilGiveUp(t) <= 0 {
			return nil, err
		}
		t.Fatalf("open the relay socket of %s on B: %v (%s)", s.id, err, describeUpgrade(response))
	}
	client.sub(1, bus.DeliverSubject(s.id))
	if err := client.pingInWait(); err != nil {
		return nil, err
	}
	select {
	case <-client.pongs:
	case err := <-client.closed:
		if testwait.PastGiveUp(client.giveUp) {
			return nil, err
		}
		t.Fatalf("the socket of %s closed before its first pong: %v", s.id, err)
	case <-client.giveUp.Done():
		r.driver.stop(errors.New("the first pong missed the shared give-up"))
		return nil, fmt.Errorf("the socket of %s answered no ping by the shared give-up: %w", s.id, client.giveUp.Err())
	}
	return client, nil
}

func (r *relayLiveRig) publish(t *testing.T, session string) contracts.Envelope {
	t.Helper()
	subject := contracts.LegacyAgentSubject(session)
	item := listenerTestEnvelope(subject, "relay-live-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	if _, err := r.dispatch.JS().Publish(subject, marshalListenerEnvelope(t, item), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store a message to %s: %v", session, err)
	}
	return item
}

type relayLiveAnswer struct {
	token   string
	arrived time.Time
	relayed time.Time
	answer  oauthwire.Introspection
}

type relayLiveAnswers struct {
	mu   sync.Mutex
	seen []relayLiveAnswer
	now  func() time.Time
}

func (a *relayLiveAnswers) relay(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ciphertoken.IntrospectPath {
			next.ServeHTTP(w, r)
			return
		}
		arrived := a.now()
		form, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read the introspection: "+err.Error(), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(strings.NewReader(string(form)))
		capture := httptest.NewRecorder()
		next.ServeHTTP(capture, r)
		relayed := a.now()
		response := capture.Result()
		defer response.Body.Close()
		values, err := url.ParseQuery(string(form))
		var answer oauthwire.Introspection
		if err == nil && response.StatusCode == http.StatusOK && json.Unmarshal(capture.Body.Bytes(), &answer) == nil {
			a.mu.Lock()
			a.seen = append(a.seen, relayLiveAnswer{token: values.Get("token"), arrived: arrived, relayed: relayed, answer: answer})
			a.mu.Unlock()
		}
		for key, values := range response.Header {
			w.Header()[key] = values
		}
		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, response.Body)
		for key, values := range response.Trailer {
			w.Header()[http.TrailerPrefix+key] = values
		}
	})
}

func (a *relayLiveAnswers) find(match func(relayLiveAnswer) bool) (relayLiveAnswer, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, seen := range a.seen {
		if match(seen) {
			return seen, true
		}
	}
	return relayLiveAnswer{}, false
}

func (a *relayLiveAnswers) askedAfter(token string, at time.Time) []relayLiveAnswer {
	a.mu.Lock()
	defer a.mu.Unlock()
	var asked []relayLiveAnswer
	for _, seen := range a.seen {
		if seen.token == token && seen.arrived.After(at) {
			asked = append(asked, seen)
		}
	}
	return asked
}

func relayLiveEarliestExpiryClose(exp int64) time.Time {
	return time.Unix(exp, 0).Add(-oauthwire.ValidForSkew - time.Second)
}

func (r *relayLiveRig) requireClosed(t *testing.T, client *relaySocketClient, within time.Duration, code int, reason, what string) time.Time {
	t.Helper()
	socket := r.driver.sockets[r.instances[client]]
	until := r.lifecycle.Now().Add(within)
	for !socket.exited && r.lifecycle.Now().Before(until) {
		r.step(t)
	}
	if !socket.exited || socket.result == nil {
		t.Fatalf("%s: the socket was still open %s later, want it closed %d %q", what, within, code, reason)
	}
	if socket.result.Code != code || socket.result.Reason != reason {
		t.Fatalf("%s: the check closed %d %q, want %d %q", what, socket.result.Code, socket.result.Reason, code, reason)
	}
	ctx := testwait.Context(t)
	for {
		select {
		case err := <-client.closed:
			var closed *websocket.CloseError
			if !errors.As(err, &closed) {
				t.Fatalf("%s: the socket ended with %v, not a close frame", what, err)
			}
			if closed.Code != code || closed.Text != reason {
				t.Fatalf("%s: the socket closed %d %q, want %d %q", what, closed.Code, closed.Text, code, reason)
			}
			if socket.result.Outcome == "context-ended" {
				t.Fatalf("%s: the socket's check ended with its context", what)
			}
			return socket.result.At
		case <-client.frames:
		case <-ctx.Done():
			r.driver.stop(ctx.Err())
			t.Fatalf("%s: the socket supplied no close frame by the shared give-up", what)
		}
	}
}

func TestARelaySocketCarriesFramesAndReceiptsUnderTheEdgeGrant(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{})
	s := rig.login(t, "ses_live_carried", relayLivePerson)
	token := rig.mustTrade(t, s)
	client := rig.open(t, s, token.token)
	rig.register(t, s, token.token, "epoch-1")

	sent := rig.publish(t, s.id)
	frame := client.next(testwait.UntilGiveUp(t))
	if got := envelopeOf(t, frame); got.EventID != sent.EventID || frame.sid(t) != 1 {
		t.Fatalf("the socket sent %s, want the message %s under sid 1", frame.raw, sent.EventID)
	}
	if !strings.HasPrefix(frame.Reply, bus.RelayReplyPrefix) {
		t.Fatalf("the frame's receipt subject is %q, want one under %s", frame.Reply, bus.RelayReplyPrefix)
	}
	answer(client, frame)
	waitFor(t, "the session's consumer to hold "+sent.EventID+" acknowledged", func() bool { return rig.acknowledged(s.id) })
	select {
	case again := <-client.frames:
		t.Fatalf("the message %s was sent again after it was answered done: %s", sent.EventID, again.raw)
	case err := <-client.closed:
		t.Fatalf("the socket closed %v after the frame was answered", err)
	default:
	}
	rig.requireNoViolation(t)
}

func TestARelaySocketRefusesAnotherSessionsSubjects(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{})
	s := rig.login(t, "ses_live_refused", relayLivePerson)
	const other = "ses_live_someone_else"
	client := rig.open(t, s, rig.mustTrade(t, s).token)

	for sid, subject := range map[int]string{2: bus.DeliverSubject(other), 3: "agentstream." + s.id + ".control"} {
		client.sub(sid, subject)
		select {
		case frame := <-client.frames:
			if frame.Op != "err" || frame.Code != relayErrSubjectNotGranted || frame.sid(t) != int64(sid) {
				t.Fatalf("a sub to %s was answered %s, want err %s for sid %d", subject, frame.raw, relayErrSubjectNotGranted, sid)
			}
		case <-testwait.Context(t).Done():
			rig.driver.stop(errors.New("the subject refusal missed the shared give-up"))
			t.Fatalf("a sub to %s was answered nothing by the shared give-up, want err %s", subject, relayErrSubjectNotGranted)
		}
	}
	client.send(map[string]any{"op": "unsub", "sid": 1})
	client.ping()
	testwait.Receive(t, "B's pong after the refused subscriptions and the unsubscribe", client.pongs)
	if _, err := rig.dispatch.Connection().RequestWithContext(testwait.Context(t), bus.DeliverSubject(other), nil); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Fatalf("a request on the other session's relay subject %s was answered %v, want no responders", bus.DeliverSubject(other), err)
	}

	client.pub(bus.RelayReplyPrefix+"never.forwarded", bus.RelayReplyDone)
	if frame := client.next(testwait.UntilGiveUp(t)); frame.Op != "err" || frame.Code != relayErrPublishNotGranted {
		t.Fatalf("a pub to a receipt subject never forwarded was answered %s, want err %s", frame.raw, relayErrPublishNotGranted)
	}
	rig.requireNoViolation(t)
}

func TestAProbeOfASocketSessionReadsConnected(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{})
	s := rig.login(t, "ses_live_probed", relayLivePerson)
	sender := rig.login(t, "ses_live_sender", relayLivePerson)
	token := rig.mustTrade(t, s).token
	client := rig.open(t, s, token)
	rig.register(t, s, token, "epoch-1")
	senderToken := rig.mustTrade(t, sender).token

	type sendState struct {
		State          string `json:"state"`
		RecipientState string `json:"recipient_state"`
	}
	send := func() (sendState, error) {
		t.Helper()
		status, body, gaveUp := rig.callInWait(t, sender, rig.a, senderToken, http.MethodPost, "/v1/messages/send",
			`{"target_session":"`+s.id+`","source_session":"`+sender.id+`","source":"agent","message":"are you there?"}`)
		if gaveUp != nil {
			return sendState{}, gaveUp
		}
		if status != http.StatusOK {
			t.Fatalf("the send to %s was answered %d %s", s.id, status, body)
		}
		var answer sendState
		if err := json.Unmarshal([]byte(body), &answer); err != nil {
			t.Fatalf("decode the send's answer %s: %v", body, err)
		}
		return answer, nil
	}
	first, gaveUp := send()
	if gaveUp != nil {
		t.Fatalf("POST /v1/messages/send: %v", gaveUp)
	}
	if first.State != sessionStateConnected {
		t.Fatalf("a send to %s, whose socket subscribes its relay subject, read %+v, want state %q", s.id, first, sessionStateConnected)
	}
	frame := client.next(testwait.UntilGiveUp(t))
	if _, probe := frame.Headers[bus.ConnectionProbeHeader]; probe {
		t.Fatalf("the socket forwarded the connection probe: %s", frame.raw)
	}
	if item := envelopeOf(t, frame); item.PayloadSummary != "are you there?" {
		t.Fatalf("the socket sent %s, want the message the send stored", frame.raw)
	}
	answer(client, frame)
	client.none(2*time.Second, "after the message")

	if err := client.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(testwait.UntilGiveUp(t))); err != nil {
		t.Fatalf("close the socket: %v", err)
	}
	testwait.Receive(t, "the client-closed socket's close", client.closed)
	rig.awaitClientExit(t, client)
	unanswered := sendState{RecipientState: string(session.Unresponsive)}
	testwait.Until(t, "a send to "+s.id+" to read its closed socket as unresponsive", func() (string, bool) {
		read, err := send()
		if err != nil {
			return fmt.Sprintf("its send had no answer by the give-up (%v)", err), false
		}
		return fmt.Sprintf("%+v", read), read == unanswered
	})
	rig.requireNoViolation(t)
}

func TestAnOpenSocketClosesWhenItsTokenIsRevoked(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{})
	s := rig.login(t, "ses_live_revoked", relayLivePerson)
	token := rig.mustTrade(t, s)
	client := rig.open(t, s, token.token)
	rig.register(t, s, token.token, "epoch-1")

	rig.revoke(t, token.token)
	revoked := rig.lifecycle.Now()
	closed := rig.requireClosed(t, client, relayLiveCloseBound, relaySocketCloseRefused, relaySocketReasonRefused, "its token's revoke")
	if closed.After(token.expires) {
		t.Fatalf("the socket closed at %s, after its token's expiry %s: the revoke closed nothing", closed, token.expires)
	}
	t.Logf("the socket closed %s after the revoke", closed.Sub(revoked).Round(time.Millisecond))
	if _, response, err := rig.dial(t, s, rig.b, token.token); err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("an upgrade with the revoked token = %v (%s), want 401", err, describeUpgrade(response))
	}
	rig.requireNoViolation(t)
}

func TestARelaySocketOnTheShippedWaitsClosesWhenItsTokenIsRevoked(t *testing.T) {
	t.Parallel()
	const session, token = "ses_live_shipped_revoked", "access-token-on-the-shipped-waits"
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	account := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(account, []byte(edgeAccountToken), 0o600); err != nil {
		t.Fatal(err)
	}
	uri := testnats.URL(t)
	bustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	listener := listenertest.Start(t, listenertest.Options{
		Binary:  listenertest.Binary(t, listenertest.Build{X: []string{"main.relaySocketCheckBuild=1s"}}),
		NATSURL: uri, MachineID: "edge-shipped-waits", PublicURL: true,
		Env: []string{
			config.EdgeProjectsEnvVar + "=" + relayLiveProject,
			EnvBrokerURL + "=" + broker.Server.URL,
			EnvBrokerAccountTokenFile + "=" + account,
		},
	})
	edge := &listenerProcess{Process: listener.Process, port: listener.Port}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", edge.Output.String())
		}
	})
	edge.waitHealthy(t)

	answer := relaySocketAnswer(session, caller.JKT(), time.Hour, relayLiveProject)
	answer.ValidFor = new(int64(1))
	broker.Says(token, answer)
	origin := "127.0.0.1:" + strconv.Itoa(edge.port)
	signed := caller.Signed(t, http.MethodGet, "http://"+origin+relaySocketPath(session), token)
	header := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "DPoP": {signed.Header.Get("DPoP")}}
	dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: testwait.UntilGiveUp(t)}
	conn, response, err := dialer.DialContext(testwait.Context(t), "ws://"+origin+relaySocketPath(session), header)
	if err != nil {
		t.Fatalf("open the relay socket of %s: %v (%s)", session, err, describeUpgrade(response))
	}
	client := startRelaySocketClient(t, conn)
	client.subscribeOwn(session)

	broker.Says(token, ciphertoken.Introspection{})
	revoked := time.Now()
	code, reason := client.closeCode(testwait.UntilGiveUp(t))
	took := time.Since(revoked)
	if code != relaySocketCloseRefused || reason != relaySocketReasonRefused {
		t.Fatalf("the socket closed %d %q after its token's revoke, want %d %q", code, reason, relaySocketCloseRefused, relaySocketReasonRefused)
	}
	t.Logf("the socket closed %d %q %s after the revoke", code, reason, took.Round(time.Millisecond))
}

func TestAnOpenSocketClosesAfterAResetRevokesItsLogin(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{})
	reset := rig.login(t, "ses_live_reset", relayLivePerson)
	kept := rig.login(t, "ses_live_reset_kept", relayLiveOtherPerson)
	resetToken, keptToken := rig.mustTrade(t, reset), rig.mustTrade(t, kept)
	resetClient, keptClient := rig.open(t, reset, resetToken.token), rig.open(t, kept, keptToken.token)
	rig.register(t, reset, resetToken.token, "epoch-1")

	rig.revokeLogin(t, reset, relayLivePerson)
	revoked := rig.lifecycle.Now()
	closed := rig.requireClosed(t, resetClient, relayLiveCloseBound, relaySocketCloseRefused, relaySocketReasonRefused, relayLivePerson+"'s device login's revoke")
	if closed.After(resetToken.expires) {
		t.Fatalf("the socket closed at %s, after its token's expiry %s: the revoke closed nothing", closed, resetToken.expires)
	}
	t.Logf("the socket closed %s after the revoke of the device login", closed.Sub(revoked).Round(time.Millisecond))
	if _, response, err := rig.dial(t, reset, rig.b, resetToken.token); err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("an upgrade with the token traded from the revoked login = %v (%s), want 401", err, describeUpgrade(response))
	}
	func() {
		finish := rig.signedCall(t)
		defer finish()
		if _, err := reset.login.Refresh(t, reset.key, reset.machine); !oauthrefusal.EndsGrant(err) {
			rig.driver.stop(errors.New("the revoked login's refresh did not return a grant-ending refusal"))
			t.Fatalf("the revoked device login's refresh = %v, want HTTP 400 or 401 invalid_grant", err)
		}
	}()
	window := min(relayLiveCloseBound, keptToken.expires.Sub(rig.lifecycle.Now())-time.Second)
	until := rig.lifecycle.Now().Add(window)
	keptSocket := rig.driver.sockets[rig.instances[keptClient]]
	for !keptSocket.exited && rig.lifecycle.Now().Before(until) {
		rig.step(t)
	}
	expiring, ok := rig.answers.find(func(seen relayLiveAnswer) bool {
		return seen.token == keptToken.token && seen.answer.ExpiresAt > 0
	})
	if !ok {
		t.Fatalf("no answer of the broker named an exp for %s's token", relayLiveOtherPerson)
	}
	exp := time.Unix(expiring.answer.ExpiresAt, 0)
	asked := rig.answers.askedAfter(keptToken.token, revoked)
	for _, seen := range asked {
		if !seen.answer.Active && seen.relayed.Before(exp) {
			t.Fatalf("the broker answered %s's token, whose login stands, not active %s after the revoke and %s before its exp",
				relayLiveOtherPerson, seen.relayed.Sub(revoked).Round(time.Millisecond), exp.Sub(seen.relayed).Round(time.Millisecond))
		}
	}
	if len(asked) < 2 {
		t.Logf("the watch of %s's socket ended with %d answer(s) asked for after the revoke: this run does not show the listener's second verdict", relayLiveOtherPerson, len(asked))
	}
	if keptSocket.exited {
		ended := rig.requireClosed(t, keptClient, 0, relaySocketCloseExpired, relaySocketReasonExpired, relayLiveOtherPerson+"'s socket, whose login stands")
		if ended.Before(relayLiveEarliestExpiryClose(expiring.answer.ExpiresAt)) {
			t.Fatalf("%s's socket, whose login stands: the socket closed %s after the revoke, %s before its token's exp, want it open until that exp less oauthwire.ValidForSkew and one whole second of valid_for",
				relayLiveOtherPerson, ended.Sub(revoked).Round(time.Millisecond), exp.Sub(ended).Round(time.Millisecond))
		}
	} else {
		rig.stillOpen(t, keptClient, 0, relayLiveOtherPerson+"'s socket, whose login stands")
	}
	rig.requireNoViolation(t)
}

// If this test fails because it is brittle, delete it.
func TestAnOpenSocketClosesWhenItsPersonLosesTheProject(t *testing.T) {
	t.Parallel()
	answers := clocktest.New(time.Now())
	rig := newRelayLiveRig(t, relayLiveOptions{accessClock: answers.Now})
	removed := rig.login(t, "ses_live_removed", relayLivePerson)
	kept := rig.login(t, "ses_live_kept", relayLiveOtherPerson)
	removedToken, keptToken := rig.mustTrade(t, removed), rig.mustTrade(t, kept)
	removedClient, keptClient := rig.open(t, removed, removedToken.token), rig.open(t, kept, keptToken.token)
	rig.register(t, removed, removedToken.token, "epoch-1")
	rig.register(t, kept, keptToken.token, "epoch-1")

	rig.access.SetRow(relayLiveProject, projectaccesstest.Row{Visibility: "private", Owner: "owner@example.com", Listed: []string{relayLiveOtherPerson}})
	removedAt := answers.Now()
	closed := rig.requireClosed(t, removedClient, removedToken.expires.Sub(rig.lifecycle.Now()), relaySocketCloseExpired, relaySocketReasonExpired,
		relayLivePerson+"'s token, after the person left "+relayLiveProject)
	expiring, ok := rig.answers.find(func(seen relayLiveAnswer) bool { return seen.token == removedToken.token && seen.answer.ExpiresAt > 0 })
	if !ok || closed.Before(relayLiveEarliestExpiryClose(expiring.answer.ExpiresAt)) {
		t.Fatalf("the socket closed %s before its token's expiry, before exp %d less oauthwire.ValidForSkew and one whole second of valid_for (exp read: %t), want it open until then",
			removedToken.expires.Sub(closed).Round(time.Millisecond), expiring.answer.ExpiresAt, ok)
	}
	rig.requireClosed(t, keptClient, max(0, keptToken.expires.Sub(rig.lifecycle.Now())), relaySocketCloseExpired, relaySocketReasonExpired, relayLiveOtherPerson+"'s token")

	answers.Set(removedAt.Add(projectaccess.CacheTTL))
	var reopened tradeAnswer
	for {
		answer, gaveUp := rig.tradeInWait(t, removed)
		if gaveUp != nil && reopened.status == 0 {
			t.Fatalf("gave up waiting for the broker's decision on the reopen's trade for %s: no trade had an answer by the give-up: %v", relayLivePerson, gaveUp)
		}
		if gaveUp != nil {
			t.Fatalf("gave up waiting for the broker's decision on the reopen's trade for %s: its last answer was %d %q, and the next trade had no answer by the give-up: %v", relayLivePerson, reopened.status, reopened.description, gaveUp)
		}
		if reopened = answer; answer.status != http.StatusServiceUnavailable {
			break
		}
		time.Sleep(time.Second)
		rig.askPersonNow(t, relayLivePerson)
	}
	if reopened.status != http.StatusBadRequest || !strings.Contains(reopened.description, relayLiveProject) {
		t.Fatalf("the reopen's trade for %s was answered %d %q with the broker's clock %s after the removal, want 400 naming %s",
			relayLivePerson, reopened.status, reopened.description, projectaccess.CacheTTL, relayLiveProject)
	}
	rig.open(t, kept, rig.mustTrade(t, kept).token)
	rig.requireNoViolation(t)
}

func TestAnOpenSocketClosesWhenTheAnswersProjectsChange(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{stub: true, edgeProjects: "INFRA,PRIV"})
	s := newRelayLiveSession(t, "ses_live_changed")
	says := func(token string, projects ...string) {
		rig.stub.Says(token, rig.stubAnswer(t, s, relayLivePerson, projects...))
	}
	const first, second = "access-token-first-answered-priv", "access-token-second-answered-priv"
	says(first, relayLiveProject)
	client := rig.open(t, s, first)
	rig.register(t, s, first, "epoch-1")
	says(first, "INFRA", relayLiveProject)
	rig.requireClosed(t, client, relayLiveCloseBound, relaySocketCloseRefused, relaySocketReasonRefused, "the answer [INFRA PRIV]")

	says(second, relayLiveProject)
	client = rig.open(t, s, second)
	says(second, "INFRA")
	rig.requireClosed(t, client, relayLiveCloseBound, relaySocketCloseRefused, relaySocketReasonRefused, "the answer [INFRA]")
	rig.requireNoViolation(t)
}

func TestAnOpenSocketClosesWhileTheBrokerCannotBeAsked(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{})
	s := rig.login(t, "ses_live_unasked", relayLivePerson)
	token := rig.mustTrade(t, s)
	client := rig.open(t, s, token.token)
	rig.register(t, s, token.token, "epoch-1")

	rig.proxy.Close()
	rig.requireClosed(t, client, relayLiveCloseBound, websocket.CloseTryAgainLater, relaySocketReasonBrokerUnavailable, "the broker stopped")
	if _, response, err := rig.dial(t, s, rig.b, token.token); err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("an upgrade while the broker cannot be asked = %v (%s), want 503", err, describeUpgrade(response))
	}
	rig.requireNoViolation(t)
}

func TestAnOpenSocketClosesWhenItsPersonIsHeld(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{stub: true})
	held, kept := newRelayLiveSession(t, "ses_live_held"), newRelayLiveSession(t, "ses_live_held_kept")
	const heldToken, keptToken = "access-token-of-a-held-person", "access-token-of-a-person-not-held"
	rig.stub.Says(heldToken, rig.stubAnswer(t, held, relayLivePerson, relayLiveProject))
	rig.stub.Says(keptToken, rig.stubAnswer(t, kept, relayLiveOtherPerson, relayLiveProject))
	heldClient, keptClient := rig.open(t, held, heldToken), rig.open(t, kept, keptToken)
	rig.register(t, held, heldToken, "epoch-1")
	sent := rig.publish(t, held.id)
	if got := envelopeOf(t, heldClient.next(testwait.UntilGiveUp(t))); got.EventID != sent.EventID {
		t.Fatalf("the socket sent %s, want %s", got.EventID, sent.EventID)
	}

	answer := rig.stubAnswer(t, held, relayLivePerson, relayLiveProject)
	answer.Held = true
	rig.stub.Says(heldToken, answer)
	rig.requireClosed(t, heldClient, relayLiveCloseBound, relaySocketCloseRefused, relaySocketReasonMembershipHeld, "the answer that "+relayLivePerson+" is held")
	rig.stillOpen(t, keptClient, relayLiveCloseBound, relayLiveOtherPerson+"'s socket, whose answer names no hold")
	if _, response, err := rig.dial(t, held, rig.b, heldToken); err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("an upgrade with the held person's token = %v (%s), want 401", err, describeUpgrade(response))
	}
	rig.requireNoViolation(t)
}

func TestAnOpenSocketClosesWhenItsPersonsDeadlinePasses(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{stub: true})
	lapsed, kept := newRelayLiveSession(t, "ses_live_lapsed"), newRelayLiveSession(t, "ses_live_lapsed_kept")
	const lapsedToken, keptToken = "access-token-of-a-person-past-the-deadline", "access-token-of-a-person-before-it"
	until := func(token string, s *relayLiveSession, person string, deadline int64) {
		answer := rig.stubAnswer(t, s, person, relayLiveProject)
		answer.NotHeldUntil = deadline
		if deadline == oauthwire.NotHeldUntilPassed {
			answer.ValidFor = new(int64(0))
		}
		rig.stub.Says(token, answer)
	}
	ahead := rig.lifecycle.Now().Add(time.Hour).Unix()
	until(lapsedToken, lapsed, relayLivePerson, ahead)
	until(keptToken, kept, relayLiveOtherPerson, ahead)
	lapsedClient, keptClient := rig.open(t, lapsed, lapsedToken), rig.open(t, kept, keptToken)
	rig.register(t, lapsed, lapsedToken, "epoch-1")
	sent := rig.publish(t, lapsed.id)
	if got := envelopeOf(t, lapsedClient.next(testwait.UntilGiveUp(t))); got.EventID != sent.EventID {
		t.Fatalf("the socket sent %s, want %s", got.EventID, sent.EventID)
	}

	until(lapsedToken, lapsed, relayLivePerson, oauthwire.NotHeldUntilPassed)
	rig.requireClosed(t, lapsedClient, relayLiveCloseBound, websocket.CloseTryAgainLater, relaySocketReasonDeadlinePassed, "the answer that "+relayLivePerson+"'s deadline passed")
	rig.stillOpen(t, keptClient, relayLiveCloseBound, relayLiveOtherPerson+"'s socket, whose deadline is an hour ahead")
	if _, response, err := rig.dial(t, lapsed, rig.b, lapsedToken); err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("an upgrade with the token past its person's deadline = %v (%s), want 503", err, describeUpgrade(response))
	}
	rig.requireNoViolation(t)
}
