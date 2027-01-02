package api_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	heldAda   = "ada@example.com"
	servedBob = "bob@example.com"
)

const heldWords = "Your credentials are held by the sign-in service. Sign in to Dispatch again to end the hold. Nothing needs to be issued again."
const uncheckableWords = "Cipher cannot reach the sign-in service, so it cannot check holds. Nothing is revoked. Try again in a few minutes. A new sign-in does not help."

type holdBroker struct {
	*testServer
	dispatch *projectaccesstest.Server
	gate     *hold.Gate
	client   *ciphertest.Client
}

func newHoldBroker(t *testing.T, adjust ...func(*api.Deps)) *holdBroker {
	t.Helper()
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{heldAda: projectaccess.MemberFull, servedBob: projectaccess.MemberFull})
	access := projectaccess.New(dispatch.URL, dispatch.Account, nil)
	gate := hold.New(dispatch.HoldSource)
	ts := newTestServerWith(t, func(d *api.Deps) {
		access.Keep(d.Enroll.Store, nil, nil)
		d.Hold = gate
		withProvider(t, func(c *oauth.Config) { c.Exchange.Projects, c.Exchange.Hold = access, gate })(d)
		d.MachineLogin.OAuth = d.OAuth
		for _, change := range adjust {
			change(d)
		}
	})
	client := ciphertest.NewClient(t, ts.URL, strings.TrimPrefix(ts.URL, "http://"))
	client.UIToken, client.DPoP = ts.uiToken, cipherclient.NewDPoPTransport
	return &holdBroker{testServer: ts, dispatch: dispatch, gate: gate, client: client}
}

func (b *holdBroker) hold() {
	b.dispatch.SetHeld(heldAda, true)
}

func (b *holdBroker) release() {
	b.dispatch.SetHeld(heldAda, false)
}

func (b *holdBroker) makeHoldUncheckable() {
	b.dispatch.SetHoldUncheckable(true)
}

type heldMachine struct {
	person     string
	key        *ecdsa.PrivateKey
	credential string
	token      *oauth2.Token
}

func (b *holdBroker) login(t *testing.T, person, host string) heldMachine {
	t.Helper()
	key := newSigningKey(t)
	authorization := b.client.DeviceLogin(t, key, person, host)
	credential := b.client.ApproveMachineLogin(t, person, authorization.UserCode)
	token, err := b.client.DeviceToken(t, key, authorization)
	if err != nil {
		t.Fatalf("redeem %s's device code on %s: %v", person, host, err)
	}
	return heldMachine{person: person, key: key, credential: credential, token: token}
}

func (b *holdBroker) ask(t *testing.T, enrollmentID string, key *ecdsa.PrivateKey) (int, []byte) {
	t.Helper()
	return b.session(t, key, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": signAgentSecretRequest(t, key, b.URL, "the hold of refused people", "WORKER_TOKEN"), "session_id": nil})
}

func (b *holdBroker) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := b.Store.Pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (b *holdBroker) introspectAs(t *testing.T, token string) (int, oauthwire.Introspection, wireError) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, b.URL+"/v1/oauth/introspect", strings.NewReader(url.Values{"token": {token}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Authorization", "Bearer "+b.uiToken)
	sent := time.Now()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST /v1/oauth/introspect: %v", err)
	}
	defer response.Body.Close()
	var answer oauthwire.Introspection
	var refusal wireError
	if response.StatusCode == http.StatusOK {
		err = json.NewDecoder(response.Body).Decode(&answer)
		if err == nil {
			ciphertest.RequireValidFor(t, answer, sent, time.Now())
		}
	} else {
		err = json.NewDecoder(response.Body).Decode(&refusal)
	}
	if err != nil {
		t.Fatalf("decode the introspection's %d answer: %v", response.StatusCode, err)
	}
	return response.StatusCode, answer, refusal
}

func (b *holdBroker) exchangeFor(t *testing.T, m heldMachine, session string) string {
	t.Helper()
	client := &http.Client{Transport: cipherclient.NewDPoPTransport(m.key, http.DefaultTransport)}
	response, err := client.PostForm(b.URL+"/v1/oauth/token", url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token": {m.token.AccessToken}, "subject_token_type": {oauthwire.SubjectTokenTypeAccessToken}, "session": {session},
	})
	if err != nil {
		t.Fatalf("exchange %s's machine token: %v", m.person, err)
	}
	defer response.Body.Close()
	var answer map[string]any
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		t.Fatalf("decode %s's exchange answer: %v", m.person, err)
	}
	token, _ := answer["access_token"].(string)
	if response.StatusCode != http.StatusOK || token == "" {
		t.Fatalf("exchange %s's machine token for %s = %d %v, want 200 and a token", m.person, session, response.StatusCode, answer)
	}
	return token
}

func refusal(body []byte) wireError {
	var r wireError
	_ = json.Unmarshal(body, &r)
	return r
}

func expectRefused(t *testing.T, what string, status int, body []byte) {
	t.Helper()
	if r := refusal(body); status != http.StatusForbidden || r.Code != "MEMBERSHIP_HELD" || r.Error != heldWords {
		t.Errorf("%s answered %d %s, want 403 MEMBERSHIP_HELD saying %q", what, status, body, heldWords)
	}
}

func expectUncheckable(t *testing.T, what string, status int, body []byte) {
	t.Helper()
	if r := refusal(body); status != http.StatusServiceUnavailable || r.Code != "HOLD_UNCHECKABLE" || r.Error != uncheckableWords {
		t.Errorf("%s answered %d %s, want 503 HOLD_UNCHECKABLE saying %q", what, status, body, uncheckableWords)
	}
}

func expectServed(t *testing.T, what string, status int, body []byte) {
	t.Helper()
	if status/100 != 2 {
		t.Errorf("%s answered %d %s, want it served", what, status, body)
	}
}

func expectOAuthRefusal(t *testing.T, what string, err error, status int, code, says string) {
	t.Helper()
	var refused *oauth2.RetrieveError
	if !errors.As(err, &refused) {
		t.Errorf("%s answered %v, want %d %s", what, err, status, code)
		return
	}
	if refused.Response.StatusCode != status || refused.ErrorCode != code || !strings.Contains(refused.ErrorDescription, says) {
		t.Errorf("%s answered %d %s %q, want %d %s saying %q", what, refused.Response.StatusCode, refused.ErrorCode, refused.ErrorDescription, status, code, says)
	}
}

func expectRecordNames(t *testing.T, capture *logtest.Recorder, what string, body []byte, class, id string) {
	t.Helper()
	var refused struct {
		AnswerID string `json:"answer_id"`
	}
	if err := json.Unmarshal(body, &refused); err != nil || refused.AnswerID == "" {
		t.Errorf("the refusal of %s carries no answer id: %s", what, body)
		return
	}
	var named [][2]any
	for _, fields := range refusalRecords(capture, refused.AnswerID) {
		named = append(named, [2]any{fields["caller_class"], fields["caller"]})
	}
	if len(named) != 1 || named[0] != [2]any{class, id} {
		t.Errorf("the records of the refusal of %s name the callers %v, want one naming %s %s", what, named, class, id)
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestHeldSessionRouteIsRefused(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	b := newHoldBroker(t)
	ada, adaKey := b.newSessionEnrollment(t, "session-"+t.Name()+"-ada", heldAda)
	bob, bobKey := b.newSessionEnrollment(t, "session-"+t.Name()+"-bob", servedBob)
	pod, podKey := b.newServicePod(t)
	b.hold()

	status, body := b.ask(t, ada, adaKey)
	expectRefused(t, "ada's secret request while she is held", status, body)
	expectRecordNames(t, capture, "ada's secret request", body, answer.CallerSession, ada)
	if n := b.count(t, `select count(*) from requests where enrollment_id = $1`, ada); n != 0 {
		t.Errorf("ada's refused secret request opened %d requests, want none: the hold is asked before the route runs", n)
	}
	status, body = b.session(t, adaKey, ada, http.MethodGet, "/v1/enrollments/self", nil)
	expectRefused(t, "ada's read of her own enrollment while she is held", status, body)
	status, body = b.ask(t, bob, bobKey)
	expectServed(t, "bob's secret request", status, body)

	b.makeHoldUncheckable()
	status, body = b.ask(t, ada, adaKey)
	expectUncheckable(t, "ada's secret request while holds are uncheckable", status, body)
	status, body = b.ask(t, bob, bobKey)
	expectUncheckable(t, "bob's secret request while holds are uncheckable", status, body)
	status, body = b.session(t, podKey, pod, http.MethodGet, "/v1/enrollments/self", nil)
	expectServed(t, "a pod's read of its own enrollment, which names no person, while holds are uncheckable", status, body)
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestHeldSessionRereadIsRefused(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	b := newHoldBroker(t)
	ada, adaKey := b.newSessionEnrollment(t, "session-"+t.Name()+"-ada", heldAda)
	bob, bobKey := b.newSessionEnrollment(t, "session-"+t.Name()+"-bob", servedBob)
	b.hold()
	reread := func(enrollment string, key *ecdsa.PrivateKey) (int, []byte) {
		t.Helper()
		return b.session(t, key, enrollment, http.MethodPost, "/v1/secrets/WORKER_TOKEN/reread", nil)
	}

	status, body := reread(ada, adaKey)
	expectRefused(t, "ada's session's reread while she is held", status, body)
	expectRecordNames(t, capture, "ada's session's reread", body, answer.CallerSession, ada)
	status, body = reread(bob, bobKey)
	if got := decode[wireReread](t, body); status != http.StatusOK || got.Name != "WORKER_TOKEN" || !got.Served {
		t.Errorf("bob's session's reread answered %d %s, want 200 serving WORKER_TOKEN", status, body)
	}
	if status, body := b.req(t, http.MethodPost, "/v1/secrets/WORKER_TOKEN/reread", nil, nil); status != http.StatusAccepted {
		t.Errorf("a reread with no proof answered %d %s, want 202", status, body)
	}

	b.makeHoldUncheckable()
	status, body = reread(ada, adaKey)
	expectUncheckable(t, "ada's session's reread while holds are uncheckable", status, body)
}

type enrollmentReads struct {
	armed atomic.Bool
	reads atomic.Int32
}

func (e *enrollmentReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if e.armed.Load() && strings.Contains(data.SQL, "from enrollments") {
		e.reads.Add(1)
	}
	return ctx
}

func (*enrollmentReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (e *enrollmentReads) during(run func()) int32 {
	e.reads.Store(0)
	e.armed.Store(true)
	defer e.armed.Store(false)
	run()
	return e.reads.Load()
}

func TestAHeldSessionRequestReadsItsEnrollmentOnce(t *testing.T) {
	t.Parallel()
	tracer := &enrollmentReads{}
	b := newHoldBroker(t, func(d *api.Deps) {
		traced, err := store.Open(testwait.Context(t), d.Enroll.Store.Pool.Config().ConnString(), func(c *pgxpool.Config) { c.ConnConfig.Tracer = tracer })
		if err != nil {
			t.Fatalf("open a traced store on the test schema: %v", err)
		}
		t.Cleanup(traced.Close)
		d.Enroll.Store = traced
	})
	ada, adaKey := b.newSessionEnrollment(t, "session-"+t.Name()+"-ada", heldAda)
	b.hold()
	for _, row := range []struct {
		what string
		send func() (int, []byte)
	}{
		{"ada's secret request", func() (int, []byte) { return b.ask(t, ada, adaKey) }},
		{"ada's session's reread", func() (int, []byte) {
			return b.session(t, adaKey, ada, http.MethodPost, "/v1/secrets/WORKER_TOKEN/reread", nil)
		}},
	} {
		var status int
		var body []byte
		reads := tracer.during(func() { status, body = row.send() })
		expectRefused(t, row.what+" while she is held", status, body)
		if reads != 1 {
			t.Errorf("%s read the enrollments table %d times, want once: the hold step asks about the operator its proof's verification read", row.what, reads)
		}
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestHeldLauncherRouteIsRefused(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	b := newHoldBroker(t)
	adaCredential, adaKey := b.mintLauncherCredential(t, heldAda, "ada-box")
	bobCredential, bobKey := b.mintLauncherCredential(t, servedBob, "bob-box")
	b.hold()
	enrol := func(credential string, key *ecdsa.PrivateKey) (int, []byte) {
		t.Helper()
		sessionThumbprint := thumbprintOf(t, newSigningKey(t))
		return b.launcher(t, key, credential, http.MethodPost, "/v1/enrollments", map[string]any{
			"kind": "session", "runtime_id": "session-" + sessionThumbprint, "thumbprint": sessionThumbprint,
		})
	}

	status, body := enrol(adaCredential, adaKey)
	expectRefused(t, "ada's enrollment while she is held", status, body)
	expectRecordNames(t, capture, "ada's enrollment", body, answer.CallerLauncher, adaCredential)
	if n := b.count(t, `select count(*) from enrollments where launcher_credential_id = $1`, adaCredential); n != 0 {
		t.Errorf("ada's refused enrollment made %d enrollments, want none", n)
	}
	status, body = b.launcher(t, adaKey, adaCredential, http.MethodPut, "/v1/operator/containers/githubtoken.ada", map[string]string{"value": "token"})
	expectRefused(t, "ada's container write while she is held", status, body)
	status, body = enrol(bobCredential, bobKey)
	expectServed(t, "bob's enrollment", status, body)

	b.makeHoldUncheckable()
	status, body = enrol(adaCredential, adaKey)
	expectUncheckable(t, "ada's enrollment while holds are uncheckable", status, body)
	status, body = enrol(bobCredential, bobKey)
	expectUncheckable(t, "bob's enrollment while holds are uncheckable", status, body)
}

type upkeep struct {
	login, second  heldMachine
	renewed        string
	renewedKey     *ecdsa.PrivateKey
	deleted        string
	grant, granted string
	pending        string
}

func (b *holdBroker) upkeep(t *testing.T, person string) upkeep {
	t.Helper()
	host := strings.Split(person, "@")[0]
	login := b.login(t, person, host+"-box")
	secondKey := newSigningKey(t)
	authorization := b.client.DeviceLogin(t, secondKey, person, host+"-second-box")
	second := heldMachine{person: person, key: secondKey, credential: b.client.ApproveMachineLogin(t, person, authorization.UserCode)}
	renewed, renewedKey := b.client.EnrollSession(t, login.key, login.credential, host+"-renewed")
	deleted, _ := b.client.EnrollSession(t, login.key, login.credential, host+"-deleted")
	holder, holderKey := b.client.EnrollSession(t, login.key, login.credential, host+"-holder")
	pending := b.client.AskForAgentSecret(t, renewedKey, renewed, "a request the session cancels", "DEEL_API_KEY")
	if pending.Status != http.StatusOK || pending.State != "pending" {
		t.Fatalf("%s's request for DEEL_API_KEY = %d %s, want it pending", person, pending.Status, pending.Body)
	}
	created := decode[wireCreateRequestResponse](t, []byte(pending.Body))
	return upkeep{
		login: login, second: second, renewed: renewed, renewedKey: renewedKey, deleted: deleted,
		grant:   b.client.RequestAgentSecret(t, renewedKey, renewed, "a grant the session ends", "WORKER_TOKEN"),
		granted: b.client.RequestAgentSecret(t, holderKey, holder, "a grant the operator ends", "WORKER_TOKEN"),
		pending: created.RequestID,
	}
}

func (b *holdBroker) serves(t *testing.T, whose string, u upkeep) {
	t.Helper()
	if _, err := b.client.Refresh(t, u.login.key, u.login.token); err != nil {
		t.Errorf("%s's refresh grant answered %v, want it served", whose, err)
	}
	session := func(method, path string) (int, []byte) {
		return b.session(t, u.renewedKey, u.renewed, method, path, nil)
	}
	launcher := func(method, path string) (int, []byte) {
		return b.launcher(t, u.login.key, u.login.credential, method, path, nil)
	}
	for _, row := range []struct {
		what string
		call func() (int, []byte)
	}{
		{"lease renewal", func() (int, []byte) { return session(http.MethodPost, "/v1/enrollments/"+u.renewed+"/renew") }},
		{"session's revoke of its grant", func() (int, []byte) { return session(http.MethodPost, "/v1/grants/"+u.grant+"/revoke") }},
		{"session's cancel of its request", func() (int, []byte) { return session(http.MethodPost, "/v1/requests/"+u.pending+"/cancel") }},
		{"delete of an enrollment", func() (int, []byte) { return launcher(http.MethodDelete, "/v1/enrollments/"+u.deleted) }},
		{"list of the operator's machines", func() (int, []byte) { return launcher(http.MethodGet, "/v1/operator/machines") }},
		{"list of the operator's grants", func() (int, []byte) { return launcher(http.MethodGet, "/v1/operator/grants") }},
		{"operator's revoke of a grant", func() (int, []byte) { return launcher(http.MethodPost, "/v1/operator/grants/"+u.granted+"/revoke") }},
		{"operator's revoke of a machine login", func() (int, []byte) {
			return launcher(http.MethodPost, "/v1/operator/machines/"+u.second.credential+"/revoke")
		}},
		{"retire of the calling machine login", func() (int, []byte) {
			return launcher(http.MethodPost, "/v1/operator/machines/"+u.login.credential+"/retire")
		}},
	} {
		status, body := row.call()
		expectServed(t, whose+"'s "+row.what, status, body)
	}
}

func TestHeldUpkeepIsServed(t *testing.T) {
	t.Parallel()
	b := newHoldBroker(t)
	ada := b.upkeep(t, heldAda)
	bob := b.upkeep(t, servedBob)

	b.hold()
	if v := b.gate.Decide(context.Background(), heldAda); v.Kind != hold.Held {
		t.Fatalf("the broker's gate answered ada %+v, want hold.Held: the rows below would prove nothing", v)
	}
	b.serves(t, "ada", ada)

	b.makeHoldUncheckable()
	if v := b.gate.Decide(context.Background(), servedBob); v.Kind != hold.Uncheckable {
		t.Fatalf("the broker's gate answered bob %+v, want hold.Uncheckable: the rows below would prove nothing", v)
	}
	b.serves(t, "bob", bob)
}

// If this test fails because it is brittle, delete it.
func TestHeldDeviceCodeRedemptionIsRefused(t *testing.T) {
	t.Parallel()
	b := newHoldBroker(t)
	adaKey := newSigningKey(t)
	adaLogin := b.client.DeviceLogin(t, adaKey, heldAda, "ada-box")
	b.client.ApproveMachineLogin(t, heldAda, adaLogin.UserCode)
	endedKey := newSigningKey(t)
	endedLogin := b.client.DeviceLogin(t, endedKey, heldAda, "ada-ended-box")
	ended := b.client.ApproveMachineLogin(t, heldAda, endedLogin.UserCode)
	b.hold()
	_, err := b.client.DeviceToken(t, adaKey, adaLogin)
	expectOAuthRefusal(t, "ada's device code while she is held", err, http.StatusBadRequest, oauthwire.MembershipHeld, heldWords)

	if status, body := b.ui(t, http.MethodPost, "/v1/launcher-credentials/"+ended+"/revoke-by-approver", map[string]any{"approver": heldAda}); status != http.StatusOK {
		t.Fatalf("revoke ada's second machine login = %d %s", status, body)
	}
	_, err = b.client.DeviceToken(t, endedKey, endedLogin)
	expectOAuthRefusal(t, "the device code of ada's revoked login while she is held", err, http.StatusBadRequest, "invalid_grant", "The machine login has ended.")

	bob := b.login(t, servedBob, "bob-box")
	if bob.token.AccessToken == "" {
		t.Errorf("bob's device code redeemed no access token")
	}

	b.release()
	if token, err := b.client.DeviceToken(t, adaKey, adaLogin); err != nil || token.AccessToken == "" {
		t.Errorf("ada's device code after her release answered %v, want her token pair: the refusal ended nothing", err)
	}

	bobKey := newSigningKey(t)
	bobLogin := b.client.DeviceLogin(t, bobKey, servedBob, "bob-second-box")
	b.client.ApproveMachineLogin(t, servedBob, bobLogin.UserCode)
	b.makeHoldUncheckable()
	_, err = b.client.DeviceToken(t, bobKey, bobLogin)
	expectOAuthRefusal(t, "bob's device code while holds are uncheckable", err, http.StatusInternalServerError, "server_error", uncheckableWords)
}

// If this test fails because it is brittle, delete it.
func TestHeldIntrospectionReportsHeld(t *testing.T) {
	t.Parallel()
	b := newHoldBroker(t)
	tokens := map[string]map[string]string{}
	for _, person := range []string{heldAda, servedBob} {
		m := b.login(t, person, strings.Split(person, "@")[0]+"-box")
		tokens[person] = map[string]string{
			"machine login's own token": m.token.AccessToken,
			"session's token":           b.exchangeFor(t, m, person+"-session"),
		}
	}
	b.hold()
	for person, held := range map[string]bool{heldAda: true, servedBob: false} {
		for kind, token := range tokens[person] {
			status, answer, refused := b.introspectAs(t, token)
			if status != http.StatusOK || !answer.Active || answer.Held != held {
				t.Errorf("the introspection of %s's %s = %d %+v %+v, want 200, active and held=%t", person, kind, status, answer, refused, held)
			}
		}
	}
	b.makeHoldUncheckable()
	for _, person := range []string{heldAda, servedBob} {
		for kind, token := range tokens[person] {
			status, _, refused := b.introspectAs(t, token)
			if status != http.StatusServiceUnavailable || refused.Code != "HOLD_UNCHECKABLE" || refused.Error != uncheckableWords {
				t.Errorf("the introspection of %s's %s while holds are uncheckable = %d %+v, want 503 HOLD_UNCHECKABLE saying %q",
					person, kind, status, refused, uncheckableWords)
			}
		}
	}
}

func TestAHeldPersonsMachineRegistersNoPaneSession(t *testing.T) {
	t.Parallel()
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{ciphertest.ExchangePerson: projectaccess.MemberFull})
	rig := ciphertest.NewRig(t, ciphertest.WithDispatchAccess(dispatch.URL, dispatch.Account, nil),
		ciphertest.WithHoldSource(dispatch.HoldSource))
	machine := rig.MintSubjectToken(t, ciphertest.DaemonExchangeAccount, "daemon-pod-uid")
	const session = "held-person-pane-g1"
	thumbprint := thumbprintOf(t, newSigningKey(t))
	register := func() (int, []byte) {
		t.Helper()
		return rig.Req(t, http.MethodPost, "/v1/oauth/exchange/pane-sessions", map[string]string{
			"Authorization": "Bearer " + machine, "X-Subject-Token-Type": oauthwire.SubjectTokenTypeKubernetes,
		}, map[string]any{"session": session, "thumbprint": thumbprint, "generation": 1})
	}

	dispatch.SetHeld(ciphertest.ExchangePerson, true)
	status, body := register()
	expectRefused(t, "the pane registration of a held person's machine", status, body)
	if rows := rigColumn(t, rig, `select session from oauth_pane_sessions`); len(rows) != 0 {
		t.Fatalf("the held person's refused pane registration wrote %v; want no row", rows)
	}

	dispatch.SetHeld(ciphertest.ExchangePerson, false)
	status, body = register()
	expectServed(t, "the same pane registration after the person's release", status, body)
	if rows := rigColumn(t, rig, `select session from oauth_pane_sessions`); len(rows) != 1 || rows[0] != session {
		t.Fatalf("the served pane registration left the rows %v; want %s", rows, session)
	}
}

func TestAHeldPersonsPodGetsNoNewTokenLogin(t *testing.T) {
	t.Parallel()
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{personPodPerson: projectaccess.MemberFull})
	var holdReads atomic.Int32
	source := func(ctx context.Context, person string) hold.Verdict {
		holdReads.Add(1)
		return dispatch.HoldSource(ctx, person)
	}
	rig := ciphertest.NewRig(t, ciphertest.WithPersonPod(personPodAccount, personPodService, personPodPerson),
		ciphertest.WithDispatchAccess(dispatch.URL, dispatch.Account, nil), ciphertest.WithHoldSource(source))
	podLogins := func() string {
		t.Helper()
		return strings.Join(rigColumn(t, rig, `select id::text || ' ' || key_thumbprint || ' ' || expires_at::text || ' ' || coalesce(revoked_at::text, 'live')
			from launcher_credentials where operator = $1 order by id`, personPodPerson), "; ")
	}
	personPodTokenLogin(t, rig, personPodUID)
	before := podLogins()
	if before == "" {
		t.Fatal("the pod's first token login wrote no row for its person")
	}

	dispatch.SetHeld(personPodPerson, true)
	token := rig.MintAccountPodToken(t, personPodAccount, personPodUID, 20*time.Minute)
	key := newSigningKey(t)
	login := func(request string) (int, []byte) {
		t.Helper()
		return rig.Req(t, http.MethodPost, "/v1/launcher-credentials/token", nil, map[string]any{
			"token": token, "request": request,
		})
	}
	calls := holdReads.Load()
	status, body := login(signMachineLoginRequest(t, key, rig.URL+"/other-audience", "", "people-ada", personPodService))
	if status != http.StatusBadRequest || decode[wireError](t, body).Code != "REQUEST_INVALID" {
		t.Errorf("the held pod's token login with a request signed for another audience answered %d %s, want 400 REQUEST_INVALID", status, body)
	}
	if got := holdReads.Load() - calls; got != 0 {
		t.Errorf("the invalid request checked the hold %d times, want none", got)
	}

	request := signMachineLoginRequest(t, key, rig.URL, "", "people-ada", personPodService)
	status, body = login(request)
	expectRefused(t, "the token login of a held person's pod", status, body)
	if got := holdReads.Load() - calls; got == 0 {
		t.Error("the valid request did not check the hold")
	}
	if after := podLogins(); after != before {
		t.Fatalf("the held person's refused token login changed the pod's logins from %q to %q; want them as they were", before, after)
	}
	daemonTokenLogin(t, rig)

	dispatch.SetHeld(personPodPerson, false)
	status, body = login(request)
	expectServed(t, "the same token login after the person's release", status, body)
}
