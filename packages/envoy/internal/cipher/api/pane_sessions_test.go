// pane_sessions_test.go drives POST /v1/oauth/exchange/pane-sessions and its /release on the real
// broker api_test.go mounts, and the pane's trade they admit: a box's daemon, presenting its own
// machine subject token, records that the pane proving one key may trade under one session name,
// and the token exchange then admits that pane's trade, which names the machine as its subject and
// carries no machine token, as that session's own, as it admits a sandbox session's.
package api_test

import (
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
)

// wirePaneSession is POST /v1/oauth/exchange/pane-sessions's answer as a registrar reads it.
type wirePaneSession struct {
	Machine    string    `json:"machine"`
	Session    string    `json:"session"`
	Thumbprint string    `json:"thumbprint"`
	Generation int64     `json:"generation"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// machineToken is a token of account, bound to pod, at the exchange's audience: the machine
// subject token the box's daemon trades for its own session and presents at the pane routes.
func (ts *testServer) machineToken(t *testing.T, account, pod string) string {
	t.Helper()
	return ts.audienceToken(t, account, pod, ciphertest.ExchangeAudience, time.Hour)
}

// paneCall posts body to path with the machine subject token token as the bearer and the
// Kubernetes subject token type beside it, as the box's daemon calls the pane routes.
func (ts *testServer) paneCall(t *testing.T, path, token string, body any) (int, []byte) {
	t.Helper()
	return ts.req(t, http.MethodPost, path, map[string]string{
		"Authorization": "Bearer " + token, "X-Subject-Token-Type": oauthwire.SubjectTokenTypeKubernetes,
	}, body)
}

// registerPane registers session for the panes proving the key whose thumbprint is thumbprint, at
// generation, as the machine whose subject token token is.
func (ts *testServer) registerPane(t *testing.T, token, session, thumbprint string, generation int64) (int, []byte) {
	t.Helper()
	return ts.paneCall(t, "/v1/oauth/exchange/pane-sessions", token, map[string]any{"session": session, "thumbprint": thumbprint, "generation": generation})
}

// registersPane fails t unless registering session for thumbprint at generation as the machine
// whose subject token token is answers 200 with exactly the row want names.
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

// releasesPane fails t unless releasing session at generation as the machine whose subject token
// token is answers 200 with exactly {"session": session, "released": released}.
func (ts *testServer) releasesPane(t *testing.T, what, token, session string, generation int64, released int) {
	t.Helper()
	status, body := ts.paneCall(t, "/v1/oauth/exchange/pane-sessions/release", token, map[string]any{"session": session, "generation": generation})
	want := map[string]any{"session": session, "released": float64(released)}
	var got map[string]any
	if err := json.Unmarshal(body, &got); status != http.StatusOK || err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%s = %d %s, want 200 with exactly %v", what, status, strings.TrimSpace(string(body)), want)
	}
}

// tradeAs trades subjectToken, a machine subject token, for session with a DPoP proof of key and
// answers what the exchange answered, with the access token it issued, "" for none.
func (ts *testServer) tradeAs(t *testing.T, key *ecdsa.PrivateKey, subjectToken, session string) (exchanged, string) {
	t.Helper()
	return ts.tradeForm(t, key, podExchangeForm(subjectToken, session))
}

// paneSessionTokenType is the subject_token_type of a pane's trade, whose subject_token is the
// registrar's machine, as the registration answered it, and never a token.
const paneSessionTokenType = "urn:envoy:params:oauth:token-type:pane-session"

// paneTrade is a pane's trade: the machine machine, as the registration answered it, as its
// subject, the session it names, and a DPoP proof of key, with no machine token.
func (ts *testServer) paneTrade(t *testing.T, key *ecdsa.PrivateKey, machine, session string) (exchanged, string) {
	t.Helper()
	return ts.tradeForm(t, key, url.Values{
		"grant_type": {cipherclient.GrantTypeTokenExchange}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token": {machine}, oauth.FormSubjectTokenType: {paneSessionTokenType},
		oauthwire.FormSession: {session},
	})
}

// tradeForm posts form to the token endpoint with a DPoP proof of key and answers what the
// exchange answered, with the access token it issued, "" for none.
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

// introspectToken reads token back at POST /v1/oauth/introspect as Dispatch's server does.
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

// TestAPaneOfARegisteredSessionTradesAsThatSession: the daemon's machine identity M,
// ciphertest.DaemonExchangeAccount, whose entry fixes legion-daemon:<project>, registers the
// session S of one of its panes for the key k, generation 1, presenting its machine token, and is
// answered the row: M, S, k and 1. A pane, holding no machine token, then trades with M as its
// subject, S and a proof of k: before the registration that is refused 400 invalid_grant, the
// control; after it, admitted, and its token reads back as S's own: the session S, the entry's
// project and person under the named scope, bound to k, and no legion-status, the daemon's own
// scope. The same pane trade proved with another key is refused exactly as the control was; one
// naming a session no registration names, and one naming the daemon's own fixed session, are
// refused 400 invalid_grant. A trade of M's machine token naming S, proved with k, is refused as
// every machine trade naming a session its entry does not fix is: the registration admits a
// pane's trade, never the machine token's. The daemon's own trade under its fixed session is
// unchanged and still carries legion-status.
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

// TestAPaneRegistrationIsHeldToItsRegistrarAndItsRow: a machine BROKER_PANE_REGISTRARS does not
// list, ciphertest.OtherProjectAccount, is refused 403 PANE_REGISTRAR_NOT_LISTED and writes
// nothing. A body outside the route's shape is refused 400 INVALID_REQUEST, as any malformed body
// is, and writes nothing: no session, an empty one, one with a space or a '*', no thumbprint, one
// of 42 characters, or a negative generation. A write of a lower generation than the row's is
// answered the row as it stands and changes nothing: the row's key still trades and the write's
// key does not. A second listed machine, ciphertest.ExchangeAccount, is refused the name the
// daemon registered first, 409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR naming the name and the
// daemon.
func TestAPaneRegistrationIsHeldToItsRegistrarAndItsRow(t *testing.T) {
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

	status, body = ts.registerPane(t, ts.machineToken(t, ciphertest.ExchangeAccount, "exchange-pod-uid"), session, k2, 9)
	if refusal := decode[wireError](t, body); status != http.StatusConflict || refusal.Code != "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR" ||
		!strings.Contains(refusal.Error, session) || !strings.Contains(refusal.Error, daemon) {
		t.Fatalf("a second machine's registration of %s = %d %s, want 409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR naming %s and %s",
			session, status, strings.TrimSpace(string(body)), session, daemon)
	}
}

// TestAReleasedPaneSessionTradesNoMore: before any registration a pane's trade under S is refused,
// the control. The daemon registers S for key k at generation 2, and the pane trades. A release
// of generation -1 is refused 400 INVALID_REQUEST, as any malformed body is, and the pane still
// trades. A release at generation 1, below the row's, releases nothing, {"released": 0}, and the
// pane still trades. A release at generation 2 is {"released": 1}, and the pane's next trade is
// refused exactly as the control was; the same release again answers the same. The daemon's next
// registration, generation 3, makes the row live again, and the pane trades.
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

// TestAPaneRegistrationOfAReservedSessionIsRefused: a session name that is another caller's own is
// refused 400 SESSION_INVALID and writes nothing, since a pane that traded under it would act as
// that caller: the daemon's own fixed session, another project's Legion daemon session, a person's
// pod's session and the actor pilot's session (BROKER_ACTOR_PILOT). The twin: the same daemon's
// registration of an ordinary name is answered 200, and the pane trades under it.
func TestAPaneRegistrationOfAReservedSessionIsRefused(t *testing.T) {
	t.Parallel()
	const pilotSession = "pilot-session"
	ts := newProfiledTestServer(t, "", func(*api.Deps) {}, ciphertest.WithActorPilot(exchange.ActorPilot{
		Account: "pilot@example-project.iam.gserviceaccount.com", Session: pilotSession,
	}))
	token := ts.machineToken(t, ciphertest.DaemonExchangeAccount, "daemon-pod-uid")
	daemon := kubernetes.Principal(ciphertest.DaemonExchangeAccount)
	key := newSigningKey(t)
	k := thumbprintOf(t, key)
	for _, reserved := range []struct{ what, session string }{
		{"the daemon's own fixed session", ciphertest.DaemonExchangeSession},
		{"another project's Legion daemon session", oauthwire.LegionDaemonSessionPrefix + ciphertest.OtherProject},
		{"a person's pod's session", oauthwire.PersonPodSessionPrefix + "example-pod-uid"},
		{"the actor pilot's session", pilotSession},
	} {
		status, body := ts.registerPane(t, token, reserved.session, k, 1)
		if got := decode[wireError](t, body); status != http.StatusBadRequest || got.Code != "SESSION_INVALID" {
			t.Errorf("a registration of %s, %s = %d %s, want 400 SESSION_INVALID", reserved.what, reserved.session, status, strings.TrimSpace(string(body)))
		}
	}
	if rows := ts.column(t, `select session from oauth_pane_sessions`); len(rows) != 0 {
		t.Fatalf("the refused registrations wrote %v", rows)
	}

	const session = "tester-pane-t1"
	ts.registersPane(t, "the registration of an ordinary name", token, session, k, 1, wirePaneSession{Machine: daemon, Session: session, Thumbprint: k, Generation: 1})
	if answer, _ := ts.paneTrade(t, key, daemon, session); answer.status != http.StatusOK || !answer.issued {
		t.Fatalf("the pane's trade under %s = %+v, want 200 with an access token", session, answer)
	}
}

// TestThePaneRoutesTakeOnlyAListedMachinesLiveToken: on the registration and on the release, an
// expired machine token is refused 401 MACHINE_TOKEN_EXPIRED; a bearer that is no token, and a
// sound token sent with no X-Subject-Token-Type, 401 MACHINE_TOKEN_INVALID; and a sound token of
// an identity no exchange entry lists 403 MACHINE_REFUSED, naming the identity. None writes
// anything. The twin: the daemon's own live token, sent with its type, registers and releases.
func TestThePaneRoutesTakeOnlyAListedMachinesLiveToken(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	const session, stranger = "planner-pane-p1", "system:serviceaccount:example-ns:example-stranger"
	daemon := kubernetes.Principal(ciphertest.DaemonExchangeAccount)
	k := thumbprintOf(t, newSigningKey(t))
	live := ts.machineToken(t, ciphertest.DaemonExchangeAccount, "daemon-pod-uid")
	expired := ts.audienceToken(t, ciphertest.DaemonExchangeAccount, "daemon-pod-uid", ciphertest.ExchangeAudience, -time.Minute)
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

// TestAPaneTradeIsRefusedWhatItsEntryDoesNotGive: once the daemon registered S for key k, the
// pane's trade naming the project the machine's entry gives is admitted, the twin, and the same
// trade naming another project is refused 400 invalid_request naming it, as the entry's own trade
// refuses it.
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
