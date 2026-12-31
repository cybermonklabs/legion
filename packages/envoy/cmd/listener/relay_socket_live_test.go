//go:build natslive

package main

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/clock/clocktest"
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
	binary   string
	broker   *ciphertest.Rig
	access   *projectaccesstest.Server
	projects *projectaccess.Client
	proxy    *httptest.Server
	answers  *relayLiveAnswers
	stub     *ciphertokentest.StubBroker
	a, b     *listenerProcess

	observer natsgo.JetStreamContext
}

type relayLiveOptions struct {
	stub         bool
	edgeProjects string
	accessClock  func() time.Time
	// signIn has the broker take a person's own sign-in, and makes PRIV private and both people full members.
	signIn bool
}

func newRelayLiveRig(t *testing.T, options relayLiveOptions) *relayLiveRig {
	t.Helper()
	if options.edgeProjects == "" {
		options.edgeProjects = relayLiveProject
	}
	rig := &relayLiveRig{binary: cmdtest.BuildCommand(t, cmdtest.Command{
		Name:  "envoy-listener",
		Flags: []string{"-ldflags", "-X main.relaySocketCheckBuild=" + relayLiveCheck.String()},
	})}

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
		// A restricted member's machine login names a public project alone, and sees one that lists them.
		visibility, kind := "public", projectaccess.MemberRestricted
		if options.signIn {
			visibility, kind = "private", projectaccess.MemberFull
		}
		rig.access = projectaccesstest.NewServer(t,
			map[string]projectaccesstest.Row{relayLiveProject: {Visibility: visibility, Owner: "owner@example.com", Listed: []string{relayLivePerson, relayLiveOtherPerson}}},
			map[string]string{relayLivePerson: kind, relayLiveOtherPerson: kind})
		rig.projects = projectaccess.New(rig.access.URL, rig.access.Account, nil)
		if options.accessClock != nil {
			rig.projects.UseClock(options.accessClock)
		}
		brokerOptions := []ciphertest.Option{ciphertest.WithAccessLifetime(relayLiveTokenLife), ciphertest.WithProjectAccess(rig.projects)}
		if options.signIn {
			brokerOptions = append(brokerOptions, ciphertest.WithGoogleSignIn())
		}
		rig.broker = ciphertest.NewRig(t, brokerOptions...)
		target, err := url.Parse(rig.broker.URL)
		if err != nil {
			t.Fatalf("read the broker's URL: %v", err)
		}
		rig.answers = &relayLiveAnswers{}
		rig.proxy = httptest.NewServer(rig.answers.relay(httputil.NewSingleHostReverseProxy(target)))
		t.Cleanup(rig.proxy.Close)
		brokerURL, accountToken = rig.proxy.URL, rig.broker.ListenerToken
	}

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
	return &relayLiveSession{id: id, key: key, signer: &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport), Timeout: 30 * time.Second}}
}

func stubAnswer(t *testing.T, s *relayLiveSession, person string, projects ...string) ciphertoken.Introspection {
	t.Helper()
	jkt, err := proof.Thumbprint(&s.key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint the key of %s: %v", s.id, err)
	}
	return ciphertoken.Introspection{
		Active: true, Session: s.id, Person: person, ProjectScope: ciphertoken.ProjectScopePerson, Projects: projects,
		ClientID: ciphertoken.ExchangeClientID, Thumbprint: jkt, ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)),
	}
}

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

type tradeAnswer struct {
	status      int
	token       string
	expires     time.Time
	description string
}

func (r *relayLiveRig) tradeInWait(t *testing.T, s *relayLiveSession) (tradeAnswer, error) {
	t.Helper()
	ctx := testwait.Context(t)
	if time.Since(s.renewed) > relayLiveTokenLife/2 {
		renewed, err := s.login.Refresh(t, s.key, s.machine)
		if err != nil {
			if relayLivePastGiveUp(ctx) {
				return tradeAnswer{}, err
			}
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
	return r.postTrade(ctx, t, s, form)
}

func relayLivePastGiveUp(ctx context.Context) bool {
	deadline, bounded := ctx.Deadline()
	return bounded && !time.Now().Before(deadline)
}

func (r *relayLiveRig) postTrade(ctx context.Context, t *testing.T, s *relayLiveSession, form url.Values) (tradeAnswer, error) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, r.broker.URL+"/v1/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("build the trade: %v", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	asked := time.Now()
	response, err := (&http.Client{Transport: s.signer.Transport}).Do(request)
	if err != nil {
		if relayLivePastGiveUp(ctx) {
			return tradeAnswer{}, err
		}
		t.Fatalf("trade %s's login: %v", s.id, err)
	}
	defer response.Body.Close()
	var answer struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Description string `json:"error_description"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		if relayLivePastGiveUp(ctx) {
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

// signIn trades person's own sign-in for a token that names PRIV, again while the broker answers 503: a
// loaded machine can keep its reads of Dispatch and of the issuer's keys from ending in time.
func (r *relayLiveRig) signIn(t *testing.T, s *relayLiveSession, person string) tradeAnswer {
	t.Helper()
	for {
		form := r.broker.SignInForm(t, person, s.id)
		form.Set(oauthwire.FormProjects, relayLiveProject)
		answer, err := r.postTrade(testwait.Context(t), t, s, form)
		if err != nil {
			t.Fatalf("trade %s's own sign-in: %v", person, err)
		}
		if answer.status != http.StatusServiceUnavailable {
			return answer
		}
		time.Sleep(time.Second)
	}
}

func (r *relayLiveRig) mustSignIn(t *testing.T, s *relayLiveSession, person string) tradeAnswer {
	t.Helper()
	answer := r.signIn(t, s, person)
	if answer.status != http.StatusOK || answer.token == "" {
		t.Fatalf("the trade of %s's own sign-in was answered %d %q", person, answer.status, answer.description)
	}
	return answer
}

func (r *relayLiveRig) askPersonNow(t *testing.T, person string) {
	t.Helper()
	_, _ = r.projects.MemberKind(projectaccess.AskedNow(testwait.Context(t)), person)
}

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

func (r *relayLiveRig) revokeLogin(t *testing.T, s *relayLiveSession, person string) {
	t.Helper()
	if status, body := r.broker.UI(t, http.MethodPost, "/v1/launcher-credentials/"+s.credential+"/revoke-by-approver", map[string]any{"approver": person}); status != http.StatusOK {
		t.Fatalf("the revoke of %s's device login was answered %d %s", s.id, status, body)
	}
}

func (r *relayLiveRig) call(t *testing.T, s *relayLiveSession, edge *listenerProcess, token, method, path, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(method, "http://127.0.0.1:"+strconv.Itoa(edge.port)+path, strings.NewReader(body))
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
	dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: 10 * time.Second}
	conn, response, err := dialer.Dial("ws://"+origin+relaySocketPath(s.id), header)
	if err != nil {
		return nil, response, err
	}
	return startRelaySocketClient(t, conn), response, nil
}

func (r *relayLiveRig) open(t *testing.T, s *relayLiveSession, token string) *relaySocketClient {
	t.Helper()
	client, response, err := r.dial(t, s, r.b, token)
	if err != nil {
		t.Fatalf("open the relay socket of %s on B: %v (%s)", s.id, err, describeUpgrade(response))
	}
	client.sub(1, bus.DeliverSubject(s.id))
	client.ping()
	select {
	case <-client.pongs:
	case err := <-client.closed:
		t.Fatalf("the socket of %s closed before its first pong: %v", s.id, err)
	case <-time.After(listenerWaitBound(t)):
		t.Fatalf("the socket of %s answered no ping in time", s.id)
	}
	return client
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
}

type relayLiveCapture struct {
	http.ResponseWriter
	status int
	body   strings.Builder
}

func (c *relayLiveCapture) WriteHeader(status int) {
	c.status = status
	c.ResponseWriter.WriteHeader(status)
}

func (c *relayLiveCapture) Write(p []byte) (int, error) {
	c.body.Write(p)
	return c.ResponseWriter.Write(p)
}

func (c *relayLiveCapture) Unwrap() http.ResponseWriter { return c.ResponseWriter }

func (a *relayLiveAnswers) relay(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ciphertoken.IntrospectPath {
			next.ServeHTTP(w, r)
			return
		}
		arrived := time.Now()
		form, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read the introspection: "+err.Error(), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(strings.NewReader(string(form)))
		capture := &relayLiveCapture{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(capture, r)
		relayed := time.Now()
		values, err := url.ParseQuery(string(form))
		var answer oauthwire.Introspection
		if err != nil || capture.status != http.StatusOK || json.Unmarshal([]byte(capture.body.String()), &answer) != nil {
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		a.seen = append(a.seen, relayLiveAnswer{token: values.Get("token"), arrived: arrived, relayed: relayed, answer: answer})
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

func requireClosed(t *testing.T, client *relaySocketClient, within time.Duration, code int, reason, what string) time.Time {
	t.Helper()
	deadline := time.After(within)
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
			return time.Now()
		case <-client.frames:
		case <-deadline:
			t.Fatalf("%s: the socket was still open %s later, want it closed %d %q", what, within, code, reason)
			return time.Time{}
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
	frame := client.next(15 * time.Second)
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
		case <-time.After(listenerWaitBound(t)):
			t.Errorf("a sub to %s was answered nothing in time, want err %s", subject, relayErrSubjectNotGranted)
		}
	}
	stray := &natsgo.Msg{Subject: bus.DeliverSubject(other), Reply: bus.RelayReplyPrefix + "stray.1", Data: []byte(`{"stray":true}`),
		Header: natsgo.Header{bus.RelayHeaderSubject: {"notifications.dispatch.issue." + relayLiveProject + "." + relayLiveProject + "-1.comment.created"}}}
	if err := rig.dispatch.Connection().PublishMsg(stray); err != nil {
		t.Fatalf("publish a frame of %s: %v", other, err)
	}
	select {
	case frame := <-client.frames:
		t.Fatalf("B subscribed %s for this socket: the other session's frame reached it as %s", bus.DeliverSubject(other), frame.raw)
	case <-time.After(2 * time.Second):
	}

	client.pub(bus.RelayReplyPrefix+"never.forwarded", bus.RelayReplyDone)
	if frame := client.next(5 * time.Second); frame.Op != "err" || frame.Code != relayErrPublishNotGranted {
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
	frame := client.next(15 * time.Second)
	if _, probe := frame.Headers[bus.ConnectionProbeHeader]; probe {
		t.Fatalf("the socket forwarded the connection probe: %s", frame.raw)
	}
	if item := envelopeOf(t, frame); item.PayloadSummary != "are you there?" {
		t.Fatalf("the socket sent %s, want the message the send stored", frame.raw)
	}
	answer(client, frame)
	client.none(2*time.Second, "after the message")

	if err := client.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second)); err != nil {
		t.Fatalf("close the socket: %v", err)
	}
	<-client.closed
	var state string
	if !testwait.Holds(listenerWaitBound(t), 200*time.Millisecond, func() bool {
		state = send()
		return state == sessionStateStopped
	}) {
		t.Fatalf("a send to %s, whose socket closed, read %q for the time it was given, want %q", s.id, state, sessionStateStopped)
	}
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
	revoked := time.Now()
	closed := requireClosed(t, client, relayLiveCloseBound, relaySocketCloseRefused, relaySocketReasonRefused, "its token's revoke")
	if closed.After(token.expires) {
		t.Fatalf("the socket closed at %s, after its token's expiry %s: the revoke closed nothing", closed, token.expires)
	}
	t.Logf("the socket closed %s after the revoke", closed.Sub(revoked).Round(time.Millisecond))
	if _, response, err := rig.dial(t, s, rig.b, token.token); err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("an upgrade with the revoked token = %v (%s), want 401", err, describeUpgrade(response))
	}
	rig.requireNoViolation(t)
}

func TestAnOpenSocketClosesAfterAResetRevokesItsLogin(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t, relayLiveOptions{})
	reset := rig.login(t, "ses_live_reset", relayLivePerson)
	kept := rig.login(t, "ses_live_reset_kept", relayLiveOtherPerson)
	resetToken, keptToken := rig.mustTrade(t, reset), rig.mustTrade(t, kept)
	resetClient, keptClient := rig.open(t, reset, resetToken.token), rig.open(t, kept, keptToken.token)
	type closedAt struct {
		at  time.Time
		err error
	}
	keptClosed := make(chan closedAt, 1)
	watching := make(chan struct{})
	t.Cleanup(func() { close(watching) })
	go func() {
		select {
		case err := <-keptClient.closed:
			keptClosed <- closedAt{at: time.Now(), err: err}
		case <-watching:
		}
	}()
	rig.register(t, reset, resetToken.token, "epoch-1")

	rig.revokeLogin(t, reset, relayLivePerson)
	revoked := time.Now()
	closed := requireClosed(t, resetClient, relayLiveCloseBound, relaySocketCloseRefused, relaySocketReasonRefused, relayLivePerson+"'s device login's revoke")
	if closed.After(resetToken.expires) {
		t.Fatalf("the socket closed at %s, after its token's expiry %s: the revoke closed nothing", closed, resetToken.expires)
	}
	t.Logf("the socket closed %s after the revoke of the device login", closed.Sub(revoked).Round(time.Millisecond))
	if _, response, err := rig.dial(t, reset, rig.b, resetToken.token); err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("an upgrade with the token traded from the revoked login = %v (%s), want 401", err, describeUpgrade(response))
	}
	if _, err := reset.login.Refresh(t, reset.key, reset.machine); err == nil {
		t.Fatal("the revoked device login's refresh was answered with a token, want it refused")
	}
	var ended closedAt
	if window := min(relayLiveCloseBound, time.Until(keptToken.expires)-time.Second); window > 0 {
		ended, _ = testwait.Within(keptClosed, window)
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
	var frame *websocket.CloseError
	switch {
	case ended.err == nil:
	case !errors.As(ended.err, &frame) || frame.Code != relaySocketCloseExpired || frame.Text != relaySocketReasonExpired:
		t.Fatalf("%s's socket, whose login stands: the socket closed %s after the revoke (%v), want it open, or closed %d %q by its token's expiry",
			relayLiveOtherPerson, ended.at.Sub(revoked).Round(time.Millisecond), ended.err, relaySocketCloseExpired, relaySocketReasonExpired)
	case ended.at.Before(relayLiveEarliestExpiryClose(expiring.answer.ExpiresAt)):
		t.Fatalf("%s's socket, whose login stands: the socket closed %s after the revoke (%v), %s before its token's exp, want it open until that exp less oauthwire.ValidForSkew and one whole second of valid_for",
			relayLiveOtherPerson, ended.at.Sub(revoked).Round(time.Millisecond), ended.err, exp.Sub(ended.at).Round(time.Millisecond))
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

	rig.access.SetRow(relayLiveProject, projectaccesstest.Row{Visibility: "public", Owner: "owner@example.com", Listed: []string{relayLiveOtherPerson}})
	removedAt := answers.Now()
	closed := requireClosed(t, removedClient, testwait.UntilGiveUp(t), relaySocketCloseExpired, relaySocketReasonExpired,
		relayLivePerson+"'s token, after the person left "+relayLiveProject)
	expiring, ok := rig.answers.find(func(seen relayLiveAnswer) bool { return seen.token == removedToken.token && seen.answer.ExpiresAt > 0 })
	if !ok || closed.Before(relayLiveEarliestExpiryClose(expiring.answer.ExpiresAt)) {
		t.Fatalf("the socket closed %s before its token's expiry, before exp %d less oauthwire.ValidForSkew and one whole second of valid_for (exp read: %t), want it open until then",
			removedToken.expires.Sub(closed).Round(time.Millisecond), expiring.answer.ExpiresAt, ok)
	}
	requireClosed(t, keptClient, testwait.UntilGiveUp(t), relaySocketCloseExpired, relaySocketReasonExpired, relayLiveOtherPerson+"'s token")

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

// TestASignedInPersonGetsNoTokenOfAPrivateProjectTheyLeft: a socket closes when its token ends whether or
// not its person may still see PRIV, so what shows the loss is the next trade. A neighbour who stays on
// PRIV's list trades again and connects. The same person's shared login gets a token that names no project,
// so the token that names PRIV came from the sign-in.
func TestASignedInPersonGetsNoTokenOfAPrivateProjectTheyLeft(t *testing.T) {
	t.Parallel()
	answers := clocktest.New(time.Now())
	rig := newRelayLiveRig(t, relayLiveOptions{accessClock: answers.Now, signIn: true})
	shared := rig.login(t, "ses_live_shared_login", relayLivePerson)
	if named := rig.broker.Introspect(t, rig.mustTrade(t, shared).token).Projects; len(named) != 0 {
		t.Fatalf("%s's shared login has a token that names %v, want no project", relayLivePerson, named)
	}
	removed, kept := newRelayLiveSession(t, "ses_live_signed_in_removed"), newRelayLiveSession(t, "ses_live_signed_in_kept")
	removedToken, keptToken := rig.mustSignIn(t, removed, relayLivePerson), rig.mustSignIn(t, kept, relayLiveOtherPerson)
	for person, token := range map[string]string{relayLivePerson: removedToken.token, relayLiveOtherPerson: keptToken.token} {
		if named := rig.broker.Introspect(t, token).Projects; !slices.Equal(named, []string{relayLiveProject}) {
			t.Fatalf("%s's own sign-in has a token that names %v, want %s", person, named, relayLiveProject)
		}
	}
	removedClient, keptClient := rig.open(t, removed, removedToken.token), rig.open(t, kept, keptToken.token)

	rig.access.SetRow(relayLiveProject, projectaccesstest.Row{Visibility: "private", Owner: "owner@example.com", Listed: []string{relayLiveOtherPerson}})
	removedAt := answers.Now()
	requireClosed(t, removedClient, testwait.UntilGiveUp(t), relaySocketCloseExpired, relaySocketReasonExpired, relayLivePerson+"'s token")
	requireClosed(t, keptClient, testwait.UntilGiveUp(t), relaySocketCloseExpired, relaySocketReasonExpired, relayLiveOtherPerson+"'s token")

	answers.Set(removedAt.Add(projectaccess.CacheTTL))
	if refused := rig.signIn(t, removed, relayLivePerson); refused.status != http.StatusBadRequest || refused.token != "" || !strings.Contains(refused.description, relayLiveProject) {
		t.Fatalf("the next trade of %s, who left %s, was answered %d %q (a token: %t), want 400 naming %s",
			relayLivePerson, relayLiveProject, refused.status, refused.description, refused.token != "", relayLiveProject)
	}
	rig.open(t, kept, rig.mustSignIn(t, kept, relayLiveOtherPerson).token)
	rig.requireNoViolation(t)
}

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
	requireClosed(t, client, relayLiveCloseBound, relaySocketCloseRefused, relaySocketReasonRefused, "the answer [INFRA PRIV]")

	says(second, relayLiveProject)
	client = rig.open(t, s, second)
	says(second, "INFRA")
	requireClosed(t, client, relayLiveCloseBound, relaySocketCloseRefused, relaySocketReasonRefused, "the answer [INFRA]")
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
	requireClosed(t, client, relayLiveCloseBound, websocket.CloseTryAgainLater, relaySocketReasonBrokerUnavailable, "the broker stopped")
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
	rig.stub.Says(heldToken, stubAnswer(t, held, relayLivePerson, relayLiveProject))
	rig.stub.Says(keptToken, stubAnswer(t, kept, relayLiveOtherPerson, relayLiveProject))
	heldClient, keptClient := rig.open(t, held, heldToken), rig.open(t, kept, keptToken)
	rig.register(t, held, heldToken, "epoch-1")
	sent := rig.publish(t, held.id)
	if got := envelopeOf(t, heldClient.next(15*time.Second)); got.EventID != sent.EventID {
		t.Fatalf("the socket sent %s, want %s", got.EventID, sent.EventID)
	}

	answer := stubAnswer(t, held, relayLivePerson, relayLiveProject)
	answer.Held = true
	rig.stub.Says(heldToken, answer)
	requireClosed(t, heldClient, relayLiveCloseBound, relaySocketCloseRefused, relaySocketReasonMembershipHeld, "the answer that "+relayLivePerson+" is held")
	keptClient.stillOpen(relayLiveCloseBound, relayLiveOtherPerson+"'s socket, whose answer names no hold")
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
		answer := stubAnswer(t, s, person, relayLiveProject)
		answer.NotHeldUntil = deadline
		if deadline == oauthwire.NotHeldUntilPassed {
			answer.ValidFor = new(int64(0))
		}
		rig.stub.Says(token, answer)
	}
	ahead := time.Now().Add(time.Hour).Unix()
	until(lapsedToken, lapsed, relayLivePerson, ahead)
	until(keptToken, kept, relayLiveOtherPerson, ahead)
	lapsedClient, keptClient := rig.open(t, lapsed, lapsedToken), rig.open(t, kept, keptToken)
	rig.register(t, lapsed, lapsedToken, "epoch-1")
	sent := rig.publish(t, lapsed.id)
	if got := envelopeOf(t, lapsedClient.next(15*time.Second)); got.EventID != sent.EventID {
		t.Fatalf("the socket sent %s, want %s", got.EventID, sent.EventID)
	}

	until(lapsedToken, lapsed, relayLivePerson, oauthwire.NotHeldUntilPassed)
	requireClosed(t, lapsedClient, relayLiveCloseBound, websocket.CloseTryAgainLater, relaySocketReasonDeadlinePassed, "the answer that "+relayLivePerson+"'s deadline passed")
	keptClient.stillOpen(relayLiveCloseBound, relayLiveOtherPerson+"'s socket, whose deadline is an hour ahead")
	if _, response, err := rig.dial(t, lapsed, rig.b, lapsedToken); err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("an upgrade with the token past its person's deadline = %v (%s), want 503", err, describeUpgrade(response))
	}
	rig.requireNoViolation(t)
}
