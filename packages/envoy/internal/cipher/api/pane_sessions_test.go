package api_test

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

type wirePaneSession struct {
	Machine    string    `json:"machine"`
	Session    string    `json:"session"`
	Thumbprint string    `json:"thumbprint"`
	Generation int64     `json:"generation"`
	ExpiresAt  time.Time `json:"expires_at"`
}

func (ts *testServer) machineToken(t *testing.T, account, pod string) string {
	t.Helper()
	return ts.audienceToken(t, account, pod, ciphertest.ExchangeAudience, time.Hour)
}

func (ts *testServer) paneCall(t *testing.T, path, token string, body any) (int, []byte) {
	t.Helper()
	return ts.req(t, http.MethodPost, path, map[string]string{
		"Authorization": "Bearer " + token, "X-Subject-Token-Type": oauthwire.SubjectTokenTypeKubernetes,
	}, body)
}

func (ts *testServer) registerPane(t *testing.T, token, session, thumbprint string, generation int64) (int, []byte) {
	t.Helper()
	return ts.paneCall(t, "/v1/oauth/exchange/pane-sessions", token, map[string]any{"session": session, "thumbprint": thumbprint, "generation": generation})
}

func (ts *testServer) registersPane(t *testing.T, what, token, session, thumbprint string, generation int64, want wirePaneSession) {
	t.Helper()
	status, body := ts.registerPane(t, token, session, thumbprint, generation)
	var fields map[string]any
	if err := json.Unmarshal(body, &fields); status != http.StatusOK || err != nil {
		t.Fatalf("%s = %d %s, want 200", what, status, strings.TrimSpace(string(body)))
	}
	if keys := slices.Sorted(func(yield func(string) bool) {
		for key := range fields {
			if !yield(key) {
				return
			}
		}
	}); !slices.Equal(keys, []string{"expires_at", "generation", "machine", "session", "thumbprint"}) {
		t.Fatalf("%s answered the members %v, want exactly expires_at, generation, machine, session and thumbprint", what, keys)
	}
	got := decode[wirePaneSession](t, body)
	if got.ExpiresAt.Before(time.Now().Add(23*time.Hour)) || got.ExpiresAt.After(time.Now().Add(25*time.Hour)) {
		t.Fatalf("%s answered expires_at %v, want about 24 hours from now (oauthstore.PodSessionRetention)", what, got.ExpiresAt)
	}
	got.ExpiresAt, want.ExpiresAt = time.Time{}, time.Time{}
	if got != want {
		t.Fatalf("%s answered %+v, want %+v", what, got, want)
	}
}

func (ts *testServer) releasesPane(t *testing.T, what, token, session string, generation int64, released int) {
	t.Helper()
	status, body := ts.paneCall(t, "/v1/oauth/exchange/pane-sessions/release", token, map[string]any{"session": session, "generation": generation})
	want := map[string]any{"session": session, "released": float64(released)}
	var got map[string]any
	if err := json.Unmarshal(body, &got); status != http.StatusOK || err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%s = %d %s, want 200 with exactly %v", what, status, strings.TrimSpace(string(body)), want)
	}
}

func (ts *testServer) tradeAs(t *testing.T, key *ecdsa.PrivateKey, subjectToken, session string) (exchanged, string) {
	t.Helper()
	return ts.tradeForm(t, key, podExchangeForm(subjectToken, session))
}

const paneSessionTokenType = "urn:envoy:params:oauth:token-type:pane-session"

func (ts *testServer) paneTrade(t *testing.T, key *ecdsa.PrivateKey, machine, session string) (exchanged, string) {
	t.Helper()
	return ts.tradeForm(t, key, url.Values{
		"grant_type": {cipherclient.GrantTypeTokenExchange}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token": {machine}, oauth.FormSubjectTokenType: {paneSessionTokenType},
		oauthwire.FormSession: {session},
	})
}

func (ts *testServer) tradeForm(t *testing.T, key *ecdsa.PrivateKey, form url.Values) (exchanged, string) {
	t.Helper()
	answer := tokenEndpointCall(t, ts.URL, key, form)
	var body struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if err := json.Unmarshal(answer.body, &body); err != nil {
		t.Fatalf("decode the exchange's answer, status %d: %v", answer.status, err)
	}
	return exchanged{status: answer.status, code: body.Error, description: body.Description, issued: body.AccessToken != ""}, body.AccessToken
}

func (ts *testServer) introspectToken(t *testing.T, token string) oauthwire.Introspection {
	t.Helper()
	answer := send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+"/v1/oauth/introspect",
		strings.NewReader(url.Values{"token": {token}}.Encode()),
		map[string]string{"Authorization": "Bearer " + ts.uiToken, "Content-Type": "application/x-www-form-urlencoded"}))
	var read oauthwire.Introspection
	if err := json.Unmarshal(answer.body, &read); answer.status != http.StatusOK || err != nil {
		t.Fatalf("introspect = %d %s, want 200", answer.status, answer.body)
	}
	return read
}

func TestAPaneOfARegisteredSessionTradesAsThatSession(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	const session, unregistered = "architect-pane-s1", "architect-pane-s2"
	token := ts.machineToken(t, ciphertest.DaemonExchangeAccount, "daemon-pod-uid")
	machine := kubernetes.Principal(ciphertest.DaemonExchangeAccount)
	key, other := newSigningKey(t), newSigningKey(t)
	k := thumbprintOf(t, key)
	refusedGrant := func(what string, answer exchanged) {
		t.Helper()
		if answer.status != http.StatusBadRequest || answer.code != "invalid_grant" || answer.issued {
			t.Fatalf("%s = %+v, want 400 invalid_grant and no token", what, answer)
		}
	}

	control, _ := ts.paneTrade(t, key, machine, session)
	refusedGrant("the pane's trade under "+session+" before any registration", control)
	machineControl, _ := ts.tradeAs(t, key, token, session)
	if machineControl.status != http.StatusBadRequest || machineControl.code != "invalid_request" || machineControl.issued {
		t.Fatalf("the machine token's trade under %s before any registration = %+v, want 400 invalid_request and no token", session, machineControl)
	}

	ts.registersPane(t, "the daemon's registration of "+session+" for k", token, session, k, 1,
		wirePaneSession{Machine: machine, Session: session, Thumbprint: k, Generation: 1})

	answer, access := ts.paneTrade(t, key, machine, session)
	if answer.status != http.StatusOK || !answer.issued {
		t.Fatalf("the pane's trade under %s proved with k = %+v, want 200 with an access token", session, answer)
	}
	read := ts.introspectToken(t, access)
	if !read.Active || read.Session != session || read.Person != ciphertest.ExchangePerson || read.ProjectScope != oauthwire.ProjectScopeNamed ||
		!slices.Equal(read.Projects, []string{ciphertest.ExchangeProject}) || read.Thumbprint != k ||
		slices.Contains(strings.Fields(read.Scope), oauthwire.ScopeLegionStatus) {
		t.Fatalf("the pane's token reads back %+v; want active, session %s, person %s, the named scope with the one project %s, bound to k, and no %s",
			read, session, ciphertest.ExchangePerson, ciphertest.ExchangeProject, oauthwire.ScopeLegionStatus)
	}

	if refused, _ := ts.paneTrade(t, other, machine, session); refused != control {
		t.Fatalf("the pane's trade under %s proved with another key = %+v, want exactly the control's refusal %+v", session, refused, control)
	}
	refused, _ := ts.paneTrade(t, key, machine, unregistered)
	refusedGrant("the pane's trade under "+unregistered+", which no registration names", refused)
	refused, _ = ts.paneTrade(t, key, machine, ciphertest.DaemonExchangeSession)
	refusedGrant("the pane's trade under the daemon's own session "+ciphertest.DaemonExchangeSession, refused)
	if refused, _ := ts.tradeAs(t, key, token, session); refused != machineControl {
		t.Fatalf("the machine token's trade under %s proved with k after the registration = %+v, want exactly its refusal before it %+v", session, refused, machineControl)
	}

	own, ownAccess := ts.tradeAs(t, newSigningKey(t), token, ciphertest.DaemonExchangeSession)
	if own.status != http.StatusOK || !own.issued {
		t.Fatalf("the daemon's own trade under %s = %+v, want 200 with an access token", ciphertest.DaemonExchangeSession, own)
	}
	if read := ts.introspectToken(t, ownAccess); read.Session != ciphertest.DaemonExchangeSession || !slices.Contains(strings.Fields(read.Scope), oauthwire.ScopeLegionStatus) {
		t.Fatalf("the daemon's own token reads back %+v, want session %s and %s", read, ciphertest.DaemonExchangeSession, oauthwire.ScopeLegionStatus)
	}
}

//nolint:paralleltest // logtest.SetDefault captures the process-wide policy completion log.
func TestAStalePaneRegistrationKeepsItsPublicErrorAndLogsThePolicyRefusal(t *testing.T) {
	ts := newTestServer(t)
	const path = "/v1/oauth/exchange/pane-sessions"
	const staleSession = "pane-at-unreachable-generation"
	account := ciphertest.DaemonExchangeAccount
	issuers := []oidc.NamedIssuer{{URL: ts.podIssuer.URL()}}
	pods, err := kubernetes.New(kubernetes.Config{
		Issuers:          issuers,
		ExchangeIssuers:  issuers,
		ExchangeAudience: ciphertest.ExchangeAudience,
		WaitArm:          testwait.BoundArm(t),
		Accounts: []kubernetes.AccountEntry{{
			Account: account,
			Person:  ciphertest.ExchangePerson,
			Project: ciphertest.ExchangeProject,
			Session: ciphertest.DaemonExchangeSession,
		}},
	})
	if err != nil {
		t.Fatalf("configure the pane registrar's token issuer: %v", err)
	}
	registry, err := identity.NewRegistry([]identity.Provider{pods}, nil)
	if err != nil {
		t.Fatalf("register the pane registrar's provider: %v", err)
	}
	deps := ts.deps
	current := deps.Policy
	deps.OAuth, err = oauth.New(oauth.Config{
		DeviceLifetime: time.Minute, RefreshLifetime: time.Hour, AccessLifetime: time.Minute, ProofSkew: time.Minute,
		Policy: current,
		Exchange: oauth.ExchangeConfig{
			Registry:       registry,
			PaneRegistrars: []identity.Account{{Kind: pods.Kind(), Address: account}},
		},
	}, ts.sessions)
	if err != nil {
		t.Fatalf("configure the OAuth provider with the serving policy: %v", err)
	}
	deps.PolicyCompletions = answer.PolicyCompletions{Head: func() policyrev.Head { return current.Get().Head }}
	mux := http.NewServeMux()
	api.Register(mux, deps)
	handler := answer.Middleware(mux, answer.NewAnswers(metrics.New()))
	token := ts.machineToken(t, account, "daemon-pod-uid")
	key := thumbprintOf(t, newSigningKey(t))
	register := func(session string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(fmt.Sprintf(
			`{"session":%q,"thumbprint":%q,"generation":1}`, session, key)))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Subject-Token-Type", oauthwire.SubjectTokenTypeKubernetes)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	if w := register("pane-at-serving-generation"); w.Code != http.StatusOK {
		t.Fatalf("register the pane under the serving policy = %d %s; want 200", w.Code, w.Body)
	}

	const startingRevision = "1"
	if got := current.Get().Head.RevisionString(); got != startingRevision {
		t.Fatalf("the serving revision before activation = %s; want %s", got, startingRevision)
	}
	next := policytest.Loader(ts.Secrets)
	next.Configuration = *current.Get().Configuration()
	next.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, current, policytest.ProfilesFile()))
	if err := policytest.ActivateGeneration(t.Context(), next, ts.Store, nil); err != nil {
		t.Fatalf("activate the policy this provider has no candidate for: %v", err)
	}
	if _, err := current.AtHeadGeneration(t.Context()); !errors.Is(err, policy.ErrPolicyStale) {
		t.Fatalf("read the committed policy from the old provider = %v; want ErrPolicyStale", err)
	}

	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	w := register(staleSession)
	if got := decode[wireError](t, w.Body.Bytes()); w.Code != http.StatusInternalServerError ||
		got.Code != "INTERNAL" || got.Error != "register the pane's session name failed" {
		t.Errorf("register the pane on the stale provider = %d %s; want 500 INTERNAL with the registration error", w.Code, w.Body)
	}
	var bound, leased bool
	if err := ts.Store.Pool.QueryRow(t.Context(), `select
		exists (select 1 from pane_session_registrars where session_name = $1),
		exists (select 1 from oauth_pane_sessions where session = $1)`, staleSession).Scan(&bound, &leased); err != nil {
		t.Fatalf("read the stale registration's rows: %v", err)
	}
	if bound || leased {
		t.Errorf("stale registration left the pane name bound=%t and leased=%t; want both false", bound, leased)
	}
	var lines []map[string]any
	for _, record := range capture.Records() {
		if record.Message != "broker: policy request completed" {
			continue
		}
		line := map[string]any{}
		record.Attrs(func(attr slog.Attr) bool { line[attr.Key] = attr.Value.Any(); return true })
		if line["route"] == http.MethodPost+" "+path {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || lines[0]["outcome"] != "refused" || lines[0]["code"] != "POLICY_STALE" ||
		lines[0]["started_policy_revision"] != startingRevision || lines[0]["policy_revision"] != "" || lines[0]["generation"] != "" {
		t.Errorf("pane registration policy completion lines = %v; want one POLICY_STALE refusal started at revision %s with no deciding revision or generation", lines, startingRevision)
	}
}

func TestAPaneRegistrationIsHeldToItsListAndItsRow(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	const session = "implementer-pane-g1"
	token := ts.machineToken(t, ciphertest.DaemonExchangeAccount, "daemon-pod-uid")
	daemon := kubernetes.Principal(ciphertest.DaemonExchangeAccount)
	first, second := newSigningKey(t), newSigningKey(t)
	k1, k2 := thumbprintOf(t, first), thumbprintOf(t, second)

	unlisted := kubernetes.Principal(ciphertest.OtherProjectAccount)
	status, body := ts.registerPane(t, ts.machineToken(t, ciphertest.OtherProjectAccount, "other-pod-uid"), session, k1, 1)
	if refusal := decode[wireError](t, body); status != http.StatusForbidden || refusal.Code != "PANE_REGISTRAR_NOT_LISTED" || !strings.Contains(refusal.Error, unlisted) {
		t.Fatalf("an unlisted machine's registration = %d %s, want 403 PANE_REGISTRAR_NOT_LISTED naming %s", status, strings.TrimSpace(string(body)), unlisted)
	}
	if rows := ts.column(t, `select session from oauth_pane_sessions`); len(rows) != 0 {
		t.Fatalf("the refused registration wrote %v", rows)
	}

	for _, refused := range []struct {
		what string
		body map[string]any
	}{
		{"no session", map[string]any{"thumbprint": k1, "generation": 1}},
		{"an empty session", map[string]any{"session": "", "thumbprint": k1, "generation": 1}},
		{"a session with a space", map[string]any{"session": "has space", "thumbprint": k1, "generation": 1}},
		{"a session with a '*'", map[string]any{"session": "pane-*", "thumbprint": k1, "generation": 1}},
		{"no thumbprint", map[string]any{"session": session, "generation": 1}},
		{"a thumbprint of 42 characters", map[string]any{"session": session, "thumbprint": k1[:42], "generation": 1}},
		{"generation -1", map[string]any{"session": session, "thumbprint": k1, "generation": -1}},
	} {
		status, body := ts.paneCall(t, "/v1/oauth/exchange/pane-sessions", token, refused.body)
		if got := decode[wireError](t, body); status != http.StatusBadRequest || got.Code != "INVALID_REQUEST" {
			t.Errorf("a registration with %s = %d %s, want 400 INVALID_REQUEST", refused.what, status, strings.TrimSpace(string(body)))
		}
	}
	if rows := ts.column(t, `select session from oauth_pane_sessions`); len(rows) != 0 {
		t.Fatalf("the malformed registrations wrote %v", rows)
	}

	ts.registersPane(t, "generation 5 for k1", token, session, k1, 5, wirePaneSession{Machine: daemon, Session: session, Thumbprint: k1, Generation: 5})
	ts.registersPane(t, "generation 3 for k2", token, session, k2, 3, wirePaneSession{Machine: daemon, Session: session, Thumbprint: k1, Generation: 5})
	if answer, _ := ts.paneTrade(t, first, daemon, session); answer.status != http.StatusOK || !answer.issued {
		t.Fatalf("the pane's trade proved with k1 after the lower write = %+v, want 200: the row kept k1", answer)
	}
	if answer, _ := ts.paneTrade(t, second, daemon, session); answer.issued {
		t.Fatalf("the pane's trade proved with k2 after the lower write = %+v, want a refusal: the lower write changed nothing", answer)
	}
}

const (
	// otherPersonPaneAccount is a pane registrar (ciphertest.WithPaneRegistrar) whose exchange
	// entry names otherPerson, not ciphertest.ExchangePerson, whom every machine of the rig's own
	// list acts for, and fixes otherPersonSession, its daemon's own.
	otherPersonPaneAccount = "system:serviceaccount:other-person-ns:other-person-daemon"
	otherPerson            = "grace@example.com"
	otherPersonSession     = "other-person-daemon"
)

// paneTrades fails t unless the pane proving key trades under session through machine's
// registration and its token reads back that session, ciphertest.ExchangePerson and the key.
func (ts *testServer) paneTrades(t *testing.T, what string, key *ecdsa.PrivateKey, machine, session string) {
	t.Helper()
	answer, access := ts.paneTrade(t, key, machine, session)
	if answer.status != http.StatusOK || !answer.issued {
		t.Fatalf("%s = %+v, want 200 with an access token", what, answer)
	}
	if read := ts.introspectToken(t, access); !read.Active || read.Session != session || read.Person != ciphertest.ExchangePerson || read.Thumbprint != thumbprintOf(t, key) {
		t.Fatalf("%s: the token reads back %+v, want active, session %s, person %s and bound to the pane's key", what, read, session, ciphertest.ExchangePerson)
	}
}

// A session name belongs to the person the machine that first registered it acts for: another
// machine of that person registers it and its pane trades under it, taking the name from the first
// machine and back; another person's machine is refused 409 and writes nothing.
func TestAPaneSessionNameBelongsToItsRegistrarsPerson(t *testing.T) {
	t.Parallel()
	ts := newProfiledTestServer(t, "", func(*api.Deps) {}, ciphertest.WithPaneRegistrar(otherPersonPaneAccount, otherPerson, otherPersonSession))
	const session = "implementer-pane-p1"
	first, second := kubernetes.Principal(ciphertest.DaemonExchangeAccount), kubernetes.Principal(ciphertest.ExchangeAccount)
	firstToken := ts.machineToken(t, ciphertest.DaemonExchangeAccount, "daemon-pod-uid")
	secondToken := ts.machineToken(t, ciphertest.ExchangeAccount, "exchange-pod-uid")
	otherToken := ts.machineToken(t, otherPersonPaneAccount, "other-person-pod-uid")
	firstKey, secondKey, otherKey := newSigningKey(t), newSigningKey(t), newSigningKey(t)
	k1, k2, k3 := thumbprintOf(t, firstKey), thumbprintOf(t, secondKey), thumbprintOf(t, otherKey)
	holder := func() []string {
		return ts.column(t, `select principal from oauth_session_bindings where session = $1`, session)
	}

	ts.registersPane(t, "the first machine's registration", firstToken, session, k1, 1, wirePaneSession{Machine: first, Session: session, Thumbprint: k1, Generation: 1})
	ts.paneTrades(t, "the first machine's pane's trade", firstKey, first, session)
	if got := holder(); !slices.Equal(got, []string{first}) {
		t.Fatalf("after the first machine's pane traded, the session name is bound to %v, want %s", got, first)
	}

	ts.registersPane(t, "the registration by a second machine of the same person", secondToken, session, k2, 1,
		wirePaneSession{Machine: second, Session: session, Thumbprint: k2, Generation: 1})
	ts.paneTrades(t, "the second machine's pane's trade", secondKey, second, session)
	if got := holder(); !slices.Equal(got, []string{second}) {
		t.Fatalf("after the second machine's pane traded, the session name is bound to %v, want %s", got, second)
	}

	status, body := ts.registerPane(t, otherToken, session, k3, 9)
	if refusal := decode[wireError](t, body); status != http.StatusConflict || refusal.Code != "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR" ||
		!strings.Contains(refusal.Error, session) || strings.Contains(refusal.Error, ciphertest.ExchangePerson) {
		t.Fatalf("another person's machine's registration of %s = %d %s, want 409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR naming %s and not the person who holds it",
			session, status, strings.TrimSpace(string(body)), session)
	}
	if rows, want := ts.column(t, `select machine from oauth_pane_sessions where session = $1 order by machine`, session), slices.Sorted(slices.Values([]string{first, second})); !slices.Equal(rows, want) {
		t.Fatalf("the session's registrations are %v, want only the two machines of its person, %v", rows, want)
	}
	if refused, _ := ts.paneTrade(t, otherKey, kubernetes.Principal(otherPersonPaneAccount), session); refused.status != http.StatusBadRequest || refused.code != "invalid_grant" || refused.issued {
		t.Fatalf("the other person's pane's trade under %s = %+v, want 400 invalid_grant and no token", session, refused)
	}

	ts.registersPane(t, "the first machine's registration after the second's", firstToken, session, k1, 2, wirePaneSession{Machine: first, Session: session, Thumbprint: k1, Generation: 2})
	ts.paneTrades(t, "the first machine's pane's trade after the second's", firstKey, first, session)
	ts.paneTrades(t, "the second machine's pane's trade after the first's", secondKey, second, session)
}

// A name a machine registered before names were bound to a person (a pane_session_registrars row
// with no person) is held by the person that machine's entry names now, and the first write that
// person's machine makes records that person.
func TestAPaneSessionNameBoundToAMachineIsHeldByItsMachinesPerson(t *testing.T) {
	t.Parallel()
	ts := newProfiledTestServer(t, "", func(*api.Deps) {}, ciphertest.WithPaneRegistrar(otherPersonPaneAccount, otherPerson, otherPersonSession))
	const session, orphan = "implementer-pane-m1", "implementer-pane-m2"
	first, second := kubernetes.Principal(ciphertest.DaemonExchangeAccount), kubernetes.Principal(ciphertest.ExchangeAccount)
	unlisted := kubernetes.Principal("system:serviceaccount:gone-ns:gone-daemon")
	secondToken := ts.machineToken(t, ciphertest.ExchangeAccount, "exchange-pod-uid")
	otherToken := ts.machineToken(t, otherPersonPaneAccount, "other-person-pod-uid")
	secondKey := newSigningKey(t)
	k2, k3 := thumbprintOf(t, secondKey), thumbprintOf(t, newSigningKey(t))
	if _, err := ts.Store.Pool.Exec(t.Context(), `insert into pane_session_registrars (session_name, machine) values ($1, $2), ($3, $4)`,
		session, first, orphan, unlisted); err != nil {
		t.Fatalf("bind the names to their machines: %v", err)
	}

	status, body := ts.registerPane(t, otherToken, session, k3, 1)
	if refusal := decode[wireError](t, body); status != http.StatusConflict || refusal.Code != "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR" {
		t.Fatalf("another person's machine's registration of %s, bound to %s = %d %s, want 409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR", session, first, status, strings.TrimSpace(string(body)))
	}
	ts.registersPane(t, "the registration by a second machine of the bound machine's person", secondToken, session, k2, 1,
		wirePaneSession{Machine: second, Session: session, Thumbprint: k2, Generation: 1})
	ts.paneTrades(t, "the second machine's pane's trade", secondKey, second, session)
	if got := ts.column(t, `select person from pane_session_registrars where session_name = $1`, session); !slices.Equal(got, []string{ciphertest.ExchangePerson}) {
		t.Fatalf("after the second machine's write the name is bound to the person %v, want %s", got, ciphertest.ExchangePerson)
	}

	status, body = ts.registerPane(t, secondToken, orphan, k2, 1)
	if refusal := decode[wireError](t, body); status != http.StatusConflict || refusal.Code != "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR" {
		t.Fatalf("a registration of %s, bound to %s, which no entry lists = %d %s, want 409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR", orphan, unlisted, status, strings.TrimSpace(string(body)))
	}
}

// A write of a lower generation than the machine's live registration leaves that registration as
// it stands and is answered it. On a name bound before names were bound to a person it still
// records the machine's person, as every write the name's person check lets through does.
func TestALowerGenerationWriteLeavesTheRegistrationAndRecordsALegacyNamesPerson(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	const session = "implementer-pane-g1"
	daemon := kubernetes.Principal(ciphertest.DaemonExchangeAccount)
	token := ts.machineToken(t, ciphertest.DaemonExchangeAccount, "daemon-pod-uid")
	k1, k2 := thumbprintOf(t, newSigningKey(t)), thumbprintOf(t, newSigningKey(t))
	expiry := func() []string {
		return ts.column(t, `select expires_at::text from oauth_pane_sessions where machine = $1 and session = $2`, daemon, session)
	}
	ts.registersPane(t, "the registration at generation 2", token, session, k2, 2, wirePaneSession{Machine: daemon, Session: session, Thumbprint: k2, Generation: 2})
	if tag, err := ts.Store.Pool.Exec(t.Context(), `update pane_session_registrars set person = null where session_name = $1`, session); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("take the person off %s, as a broker before migration 0073 left it: %d rows, %v; want 1 row", session, tag.RowsAffected(), err)
	}
	before := expiry()
	ts.registersPane(t, "the registration at generation 1", token, session, k1, 1, wirePaneSession{Machine: daemon, Session: session, Thumbprint: k2, Generation: 2})
	if after := expiry(); len(before) != 1 || !slices.Equal(after, before) {
		t.Fatalf("after the lower generation's write %s's registration expires at %v, want %v, as before the write", session, after, before)
	}
	if got := ts.column(t, `select coalesce(person, '') from pane_session_registrars where session_name = $1`, session); !slices.Equal(got, []string{ciphertest.ExchangePerson}) {
		t.Fatalf("after the lower generation's write %s records the person %v, want %s", session, got, ciphertest.ExchangePerson)
	}
}

// A pane trades for the person its machine's entry names now, so a registration the machine wrote
// while its entry named the person the session name is bound to admits no trade once the entry
// names another.
func TestAPaneTradesOnlyForThePersonItsSessionNameIsBoundTo(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	const session = "implementer-pane-r1"
	daemon := kubernetes.Principal(ciphertest.DaemonExchangeAccount)
	token := ts.machineToken(t, ciphertest.DaemonExchangeAccount, "daemon-pod-uid")
	key := newSigningKey(t)
	k := thumbprintOf(t, key)
	ts.registersPane(t, "the daemon's registration", token, session, k, 1, wirePaneSession{Machine: daemon, Session: session, Thumbprint: k, Generation: 1})
	ts.paneTrades(t, "the pane's trade", key, daemon, session)

	if _, err := ts.Store.Pool.Exec(t.Context(), `update pane_session_registrars set person = $2 where session_name = $1`, session, otherPerson); err != nil {
		t.Fatalf("bind the name to %s: %v", otherPerson, err)
	}
	if refused, _ := ts.paneTrade(t, key, daemon, session); refused.status != http.StatusBadRequest || refused.code != "invalid_grant" || refused.issued {
		t.Fatalf("the pane's trade under %s, bound to %s while its machine's entry names %s = %+v, want 400 invalid_grant and no token",
			session, otherPerson, ciphertest.ExchangePerson, refused)
	}
}

// panePodAccount is an account BROKER_PANE_REGISTRARS lists (ciphertest.WithPaneRegistrar) whose
// exchange entry names ciphertest.ExchangePerson and fixes no session, and whose pods
// daemonAccount registers. With no session of its own its machine token registers no pane, but
// its pods hold names through their own trades under a pane registrar's principal.
const panePodAccount = "system:serviceaccount:example-ns:example-pane-pods"

// podTrades fails t unless the pod pod of account trades under session.
func (ts *testServer) podTrades(t *testing.T, what, account, pod, session string) {
	t.Helper()
	if answer := ts.exchangePodToken(t, ts.audienceToken(t, account, pod, ciphertest.ExchangeAudience, time.Hour), session); answer.status != http.StatusOK || !answer.issued {
		t.Fatalf("%s = %+v, want 200 with an access token", what, answer)
	}
}

// paneRefused fails t unless the pane proving key is refused its trade under session through
// machine's registration, 400 invalid_grant with no token.
func (ts *testServer) paneRefused(t *testing.T, what string, key *ecdsa.PrivateKey, machine, session string) {
	t.Helper()
	if refused, _ := ts.paneTrade(t, key, machine, session); refused.status != http.StatusBadRequest || refused.code != "invalid_grant" || refused.issued {
		t.Fatalf("%s = %+v, want 400 invalid_grant and no token", what, refused)
	}
}

// A pane's trade takes a live session name from another machine of its person (the same-person
// take) only while that machine holds it through a pane's trade. A pod of that person holds its
// name through its own trade, so the pane of a machine of that person is refused and the pod trades
// under the name again, whether or not BROKER_PANE_REGISTRARS lists the pod's account.
func TestAPaneTakesNoNameAPodOfItsPersonHolds(t *testing.T) {
	t.Parallel()
	ts := newProfiledTestServer(t, "", func(*api.Deps) {}, ciphertest.WithPaneRegistrar(panePodAccount, ciphertest.ExchangePerson, ""))
	daemon := ts.accountToken(t, daemonAccount, "", time.Hour)
	machine := kubernetes.Principal(ciphertest.DaemonExchangeAccount)
	token := ts.machineToken(t, ciphertest.DaemonExchangeAccount, "daemon-pod-uid")
	for _, held := range []struct{ what, account, pod, session string }{
		{"a pod of an account that registers no pane", ciphertest.ExchangeRolesAccount, "pod-uid-of-work", "pod-work"},
		{"a pod of an account BROKER_PANE_REGISTRARS lists", panePodAccount, "pod-uid-of-pane-pods", "pod-work-2"},
	} {
		ts.admits(t, daemonAccount+"'s registration of "+held.what+" for "+held.session, daemon, ts.accountToken(t, held.account, held.pod, time.Hour), held.pod, held.session)
		ts.podTrades(t, "the trade of "+held.what+" under "+held.session, held.account, held.pod, held.session)
		key := newSigningKey(t)
		k := thumbprintOf(t, key)
		ts.registersPane(t, "the registration of "+held.session+" by a machine of the pod's person", token, held.session, k, 1,
			wirePaneSession{Machine: machine, Session: held.session, Thumbprint: k, Generation: 1})
		ts.paneRefused(t, "the pane's trade under "+held.session+", which "+held.what+" holds", key, machine, held.session)
		if got, want := ts.column(t, `select principal from oauth_session_bindings where session = $1`, held.session), []string{kubernetes.Principal(held.account)}; !slices.Equal(got, want) {
			t.Fatalf("after the pane's refused trade, %s is bound to %v, want %v", held.session, got, want)
		}
		ts.podTrades(t, "the trade of "+held.what+" under "+held.session+" after the pane's", held.account, held.pod, held.session)
	}
}

// A machine's registration of a session name whose live binding an identity of another person
// holds is refused 409, naming the session and no person, and writes nothing: a name a pod holds
// through its own trade. A binding that has lapsed refuses nothing. The name the configuration
// fixes for another person's machine, which that machine holds, is refused 400 SESSION_INVALID
// instead, as every fixed name is, before its holder is read, and also writes nothing.
func TestAPaneRegistrationOfANameAnotherPersonHoldsIsRefused(t *testing.T) {
	t.Parallel()
	ts := newProfiledTestServer(t, "", func(*api.Deps) {}, ciphertest.WithPaneRegistrar(otherPersonPaneAccount, otherPerson, otherPersonSession))
	const podName, pod = "pod-work", "pod-uid-of-work"
	other := kubernetes.Principal(otherPersonPaneAccount)
	otherToken := ts.machineToken(t, otherPersonPaneAccount, "other-person-pod-uid")
	daemonToken := ts.machineToken(t, ciphertest.DaemonExchangeAccount, "daemon-pod-uid")
	k := thumbprintOf(t, newSigningKey(t))
	refused := func(what, token, session, holder string, status int, code string) {
		t.Helper()
		got, body := ts.registerPane(t, token, session, k, 1)
		if refusal := decode[wireError](t, body); got != status || refusal.Code != code || !strings.Contains(refusal.Error, session) ||
			strings.Contains(refusal.Error, ciphertest.ExchangePerson) || strings.Contains(refusal.Error, otherPerson) || strings.Contains(refusal.Error, holder) {
			t.Fatalf("%s = %d %s, want %d %s naming %s, and neither person nor %s", what, got, strings.TrimSpace(string(body)), status, code, session, holder)
		}
		if rows := ts.column(t, `select machine from oauth_pane_sessions where session = $1 union all select machine from pane_session_registrars where session_name = $1`, session); len(rows) != 0 {
			t.Fatalf("%s wrote %v", what, rows)
		}
	}

	ts.admits(t, daemonAccount+"'s registration of "+pod+" for "+podName, ts.accountToken(t, daemonAccount, "", time.Hour), ts.rolesPodToken(t, pod), pod, podName)
	ts.podTrades(t, "the pod's trade under "+podName, ciphertest.ExchangeRolesAccount, pod, podName)
	refused("the other person's machine's registration of "+podName+", which a pod of "+ciphertest.ExchangePerson+" holds", otherToken, podName,
		kubernetes.Principal(ciphertest.ExchangeRolesAccount), http.StatusConflict, "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR")

	if own, _ := ts.tradeAs(t, newSigningKey(t), otherToken, otherPersonSession); own.status != http.StatusOK || !own.issued {
		t.Fatalf("the other person's machine's own trade under %s = %+v, want 200 with an access token", otherPersonSession, own)
	}
	refused("a registration of "+otherPersonSession+", which the configuration fixes for the other person's machine and that machine holds", daemonToken, otherPersonSession, other,
		http.StatusBadRequest, "SESSION_INVALID")

	if _, err := ts.Store.Pool.Exec(t.Context(), `update oauth_session_bindings set expires_at = now() - interval '1 minute' where session = $1`, podName); err != nil {
		t.Fatalf("lapse the binding of %s: %v", podName, err)
	}
	ts.registersPane(t, "the other person's machine's registration of "+podName+" once the pod's binding lapsed", otherToken, podName, k, 1,
		wirePaneSession{Machine: other, Session: podName, Thumbprint: k, Generation: 1})
}

func TestAReleasedPaneSessionTradesNoMore(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	const session = "reviewer-pane-r1"
	token := ts.machineToken(t, ciphertest.DaemonExchangeAccount, "daemon-pod-uid")
	daemon := kubernetes.Principal(ciphertest.DaemonExchangeAccount)
	key := newSigningKey(t)
	k := thumbprintOf(t, key)
	control, _ := ts.paneTrade(t, key, daemon, session)
	if control.status != http.StatusBadRequest || control.code != "invalid_grant" || control.issued {
		t.Fatalf("the pane's trade under %s before any registration = %+v, want 400 invalid_grant and no token", session, control)
	}

	ts.registersPane(t, "generation 2", token, session, k, 2, wirePaneSession{Machine: daemon, Session: session, Thumbprint: k, Generation: 2})
	trades := func(what string) {
		t.Helper()
		if answer, _ := ts.paneTrade(t, key, daemon, session); answer.status != http.StatusOK || !answer.issued {
			t.Fatalf("the pane's trade %s = %+v, want 200 with an access token", what, answer)
		}
	}
	trades("after the registration")
	status, body := ts.paneCall(t, "/v1/oauth/exchange/pane-sessions/release", token, map[string]any{"session": session, "generation": -1})
	if got := decode[wireError](t, body); status != http.StatusBadRequest || got.Code != "INVALID_REQUEST" {
		t.Fatalf("the release of generation -1 = %d %s, want 400 INVALID_REQUEST", status, strings.TrimSpace(string(body)))
	}
	trades("after the refused release")
	ts.releasesPane(t, "the release at generation 1", token, session, 1, 0)
	trades("after a release below the row's generation")
	ts.releasesPane(t, "the release at generation 2", token, session, 2, 1)
	if refused, _ := ts.paneTrade(t, key, daemon, session); refused != control {
		t.Fatalf("the pane's trade after the release = %+v, want exactly the control's refusal %+v", refused, control)
	}
	ts.releasesPane(t, "the release at generation 2 again", token, session, 2, 1)
	ts.registersPane(t, "generation 3, after the release", token, session, k, 3, wirePaneSession{Machine: daemon, Session: session, Thumbprint: k, Generation: 3})
	trades("after the registration that followed the release")
}

func TestAPaneRegistrationOfAReservedSessionIsRefused(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	token := ts.machineToken(t, ciphertest.DaemonExchangeAccount, "daemon-pod-uid")
	daemon := kubernetes.Principal(ciphertest.DaemonExchangeAccount)
	key := newSigningKey(t)
	k := thumbprintOf(t, key)
	for _, reserved := range []struct{ what, session string }{
		{"the daemon's own fixed session", ciphertest.DaemonExchangeSession},
		{"another machine's fixed session", ciphertest.ExchangeSession},
		{"another project's Legion daemon session", oauthwire.LegionDaemonSessionPrefix + ciphertest.OtherProject},
		{"a person's pod's session", oauthwire.PersonPodSessionPrefix + "example-pod-uid"},
	} {
		status, body := ts.registerPane(t, token, reserved.session, k, 1)
		if got := decode[wireError](t, body); status != http.StatusBadRequest || got.Code != "SESSION_INVALID" {
			t.Errorf("a registration of %s, %s = %d %s, want 400 SESSION_INVALID", reserved.what, reserved.session, status, strings.TrimSpace(string(body)))
		}
	}
	if rows := ts.column(t, `select session from oauth_pane_sessions`); len(rows) != 0 {
		t.Errorf("the refused registrations wrote %v", rows)
	}
	if rows := ts.column(t, `select session_name from pane_session_registrars`); len(rows) != 0 {
		t.Errorf("the refused registrations reserved %v", rows)
	}

	const session = "tester-pane-t1"
	ts.registersPane(t, "the registration of an ordinary name", token, session, k, 1, wirePaneSession{Machine: daemon, Session: session, Thumbprint: k, Generation: 1})
	if answer, _ := ts.paneTrade(t, key, daemon, session); answer.status != http.StatusOK || !answer.issued {
		t.Fatalf("the pane's trade under %s = %+v, want 200 with an access token", session, answer)
	}
}

func TestThePaneRoutesTakeOnlyAListedMachinesLiveToken(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	const session, stranger = "planner-pane-p1", "system:serviceaccount:example-ns:example-stranger"
	daemon := kubernetes.Principal(ciphertest.DaemonExchangeAccount)
	k := thumbprintOf(t, newSigningKey(t))
	live := ts.machineToken(t, ciphertest.DaemonExchangeAccount, "daemon-pod-uid")
	expired := ts.audienceToken(t, ciphertest.DaemonExchangeAccount, "daemon-pod-uid", ciphertest.ExchangeAudience, -time.Minute)
	spoilt := func(spoil func(map[string]any)) string {
		claims := ts.podIssuer.Claims(ciphertest.DaemonExchangeAccount, ciphertest.ExchangeAudience)
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": "daemon-pod-uid"}}
		spoil(claims)
		return ts.podIssuer.Mint(t, ts.podKey, claims)
	}
	for _, route := range []struct {
		path string
		body map[string]any
	}{
		{"/v1/oauth/exchange/pane-sessions", map[string]any{"session": session, "thumbprint": k, "generation": 1}},
		{"/v1/oauth/exchange/pane-sessions/release", map[string]any{"session": session, "generation": 1}},
	} {
		for _, refused := range []struct {
			what, bearer string
			typed        bool
			status       int
			code, names  string
		}{
			{"an expired machine token", expired, true, http.StatusUnauthorized, "MACHINE_TOKEN_EXPIRED", ""},
			{"a machine token with no exp", spoilt(func(claims map[string]any) { delete(claims, "exp") }), true, http.StatusUnauthorized, "MACHINE_TOKEN_INVALID", ""},
			{"a machine token whose exp is null", spoilt(func(claims map[string]any) { claims["exp"] = nil }), true, http.StatusUnauthorized, "MACHINE_TOKEN_INVALID", ""},
			{"a machine token whose exp is 0", spoilt(func(claims map[string]any) { claims["exp"] = 0 }), true, http.StatusUnauthorized, "MACHINE_TOKEN_INVALID", ""},
			{"a machine token whose exp wraps round", spoilt(func(claims map[string]any) { claims["exp"] = 9223372000000000000 }), true, http.StatusUnauthorized, "MACHINE_TOKEN_INVALID", ""},
			{"a bearer that is no token", "not-a-token", true, http.StatusUnauthorized, "MACHINE_TOKEN_INVALID", ""},
			{"a live token with no X-Subject-Token-Type", live, false, http.StatusUnauthorized, "MACHINE_TOKEN_INVALID", ""},
			{"a live token of an identity no entry lists", ts.machineToken(t, stranger, "stranger-pod-uid"), true, http.StatusForbidden, "MACHINE_REFUSED", stranger},
		} {
			headers := map[string]string{"Authorization": "Bearer " + refused.bearer}
			if refused.typed {
				headers["X-Subject-Token-Type"] = oauthwire.SubjectTokenTypeKubernetes
			}
			status, body := ts.req(t, http.MethodPost, route.path, headers, route.body)
			if got := decode[wireError](t, body); status != refused.status || got.Code != refused.code || !strings.Contains(got.Error, refused.names) {
				t.Errorf("%s with %s = %d %s, want %d %s naming %q", route.path, refused.what, status, strings.TrimSpace(string(body)), refused.status, refused.code, refused.names)
			}
		}
	}
	if rows := ts.column(t, `select session from oauth_pane_sessions`); len(rows) != 0 {
		t.Fatalf("the refused calls wrote %v", rows)
	}

	ts.registersPane(t, "the registration with the daemon's live token", live, session, k, 1, wirePaneSession{Machine: daemon, Session: session, Thumbprint: k, Generation: 1})
	ts.releasesPane(t, "the release with the daemon's live token", live, session, 1, 1)
}

func TestAPaneTradeIsRefusedWhatItsEntryDoesNotGive(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	const session = "architect-pane-a2"
	token := ts.machineToken(t, ciphertest.DaemonExchangeAccount, "daemon-pod-uid")
	daemon := kubernetes.Principal(ciphertest.DaemonExchangeAccount)
	key := newSigningKey(t)
	k := thumbprintOf(t, key)
	ts.registersPane(t, "the daemon's registration of "+session, token, session, k, 1, wirePaneSession{Machine: daemon, Session: session, Thumbprint: k, Generation: 1})
	trade := func(extra url.Values) exchanged {
		t.Helper()
		form := url.Values{
			"grant_type": {cipherclient.GrantTypeTokenExchange}, "client_id": {oauthwire.ExchangeClientID},
			"subject_token": {daemon}, oauth.FormSubjectTokenType: {paneSessionTokenType},
			oauthwire.FormSession: {session},
		}
		for name, values := range extra {
			form[name] = values
		}
		answer, _ := ts.tradeForm(t, key, form)
		return answer
	}

	if answer := trade(url.Values{oauthwire.FormProjects: {ciphertest.ExchangeProject}}); answer.status != http.StatusOK || !answer.issued {
		t.Fatalf("the pane's trade naming its entry's project %s = %+v, want 200 with an access token", ciphertest.ExchangeProject, answer)
	}
	if answer := trade(url.Values{oauthwire.FormProjects: {ciphertest.OtherProject}}); answer.status != http.StatusBadRequest || answer.code != "invalid_request" ||
		answer.issued || !strings.Contains(answer.description, ciphertest.OtherProject) {
		t.Fatalf("the pane's trade naming %s = %+v, want 400 invalid_request naming %s and no token", ciphertest.OtherProject, answer, ciphertest.OtherProject)
	}
}
