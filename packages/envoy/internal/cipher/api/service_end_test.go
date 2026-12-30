package api_test

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const serviceEndedCode = "service_ended"

func storeEnd(t *testing.T, st *store.Store, kind, record string, at time.Time) {
	t.Helper()
	if err := pgx.BeginFunc(testwait.Context(t), st.Pool, func(tx pgx.Tx) error {
		_, err := serviceends.StoreEnd(t.Context(), tx, serviceends.End{Kind: kind, Record: record, Reason: "a test ends it", By: "operator@example.com", At: at})
		return err
	}); err != nil {
		t.Fatalf("store the end of %s: %v", record, err)
	}
}

func rewriteToken(t *testing.T, st *store.Store, token, request string) {
	t.Helper()
	tag, err := st.Pool.Exec(testwait.Context(t), `update oauth_access_tokens set request = `+request+` where signature = $1`, batchSignature(token))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("rewrite a stored token: %v, %d rows", err, tag.RowsAffected())
	}
}

type tokenReader struct {
	url, bearer string
}

func (r tokenReader) wantLive(t *testing.T, when string, tokens map[string]string, live ...string) {
	t.Helper()
	names := slices.Sorted(maps.Keys(tokens))
	var batch oauthwire.IntrospectionBatchRequest
	for _, name := range names {
		batch.Tokens = append(batch.Tokens, tokens[name])
	}
	body, err := json.Marshal(batch)
	if err != nil {
		t.Fatal(err)
	}
	results := batchResults(t, send(t, http.DefaultClient, request(t, http.MethodPost, r.url+introspectionBatchPath, bytes.NewReader(body),
		map[string]string{"Authorization": "Bearer " + r.bearer, "Content-Type": "application/json"})), len(names))
	for i, name := range names {
		alone := send(t, http.DefaultClient, request(t, http.MethodPost, r.url+"/v1/oauth/introspect", strings.NewReader(url.Values{"token": {tokens[name]}}.Encode()),
			map[string]string{"Authorization": "Bearer " + r.bearer, "Content-Type": "application/x-www-form-urlencoded"}))
		if alone.status != http.StatusOK {
			t.Fatalf("%s: read %s alone = %d %s, want 200", when, name, alone.status, alone.body)
		}
		if results[i].Error != nil {
			t.Fatalf("%s: read %s in a batch = %+v, want an answer", when, name, results[i].Error)
		}
		want := slices.Contains(live, name)
		if single := decode[oauthwire.Introspection](t, alone.body).Active; single != want || results[i].Answer.Active != want {
			t.Errorf("%s: %s is live alone: %t, and in a batch: %t; want %t", when, name, single, results[i].Answer.Active, want)
		}
	}
}

func wantEndedTrade(t *testing.T, what string, status int, code, description string) {
	t.Helper()
	if status != http.StatusBadRequest || code != "invalid_grant" || !strings.Contains(description, "The operator has ended the pod or the account") {
		t.Errorf("%s = %d %s %q, want 400 invalid_grant that names the end", what, status, code, description)
	}
}

func TestTokensEndWithTheirOrigin(t *testing.T) {
	t.Parallel()
	t.Run("pods", tokensOfPodsEnd)
	t.Run("a Google account", tokensOfAnAccountEnd)
	t.Run("an actor", tokensOfAnActorEnd)
	t.Run("a stored origin that is missing or does not read", tokensWithoutAnOriginEnd)
}

func tokensOfPodsEnd(t *testing.T) {
	t.Parallel()
	const daemonsPod, readersPod = "daemons-pod", "readers-pod"
	f := ciphertest.NewDelegationRig(t)
	reader := tokenReader{f.Broker.URL, f.Broker.ListenerToken}
	trade := func(key *ecdsa.PrivateKey, form url.Values) string {
		t.Helper()
		answer := ciphertest.TokenForm(t, f.Broker.URL, key, form)
		if answer.Status != http.StatusOK || answer.AccessToken == "" {
			t.Fatalf("a trade before the end = %d %s, want an access token", answer.Status, answer.Body)
		}
		return answer.AccessToken
	}
	podForm := func(subject ciphertest.DelegationSubject, scope string) url.Values {
		form := ciphertest.PodExchangeForm(f.Broker.MintSubjectToken(t, subject.Account, subject.PodUID), subject.Session)
		if scope != "" {
			form.Set("scope", scope)
		}
		return form
	}
	daemon := ciphertest.DelegationClient{Key: newSigningKey(t)}
	daemonForm := ciphertest.PodExchangeForm(f.Broker.MintSubjectToken(t, ciphertest.DelegationDaemonAccount, daemonsPod), "")
	daemon.AccessToken = trade(daemon.Key, daemonForm)
	childForm := ciphertest.DelegationForm(f.Subject.Session, daemon.AccessToken)
	other := f.RegisterSubject(t, "other-agent", ciphertest.DelegationAccount)
	selfForm := ciphertest.PodExchangeForm(trade(f.Subject.Key, podForm(f.Subject, "")), f.Subject.Session)
	selfForm.Set("subject_token_type", oauthwire.SubjectTokenTypeAccessToken)
	tokens := map[string]string{
		"the daemon's token":                   daemon.AccessToken,
		"what the daemon minted":               trade(daemon.Key, childForm),
		"the pod's token":                      trade(f.Subject.Key, podForm(f.Subject, "")),
		"the pod's token for reading":          trade(f.Subject.Key, podForm(f.Subject, oauthwire.ScopeRead)),
		"another pod's token":                  trade(other.Key, podForm(other, "")),
		"what another pod's daemon minted":     f.Response.AccessToken,
		"another pod's token for reading only": trade(other.Key, podForm(other, oauthwire.ScopeRead)),
	}
	others := []string{"another pod's token", "what another pod's daemon minted", "another pod's token for reading only"}
	pods := []string{"the pod's token", "the pod's token for reading"}
	reader.wantLive(t, "before each end", tokens, slices.Collect(maps.Keys(tokens))...)
	if refused := ciphertest.TokenForm(t, f.Broker.URL, f.Subject.Key, selfForm); refused.Status != http.StatusBadRequest {
		t.Errorf("a trade of the exchange client's own token before the end = %d %s, want 400", refused.Status, refused.Body)
	}

	storeEnd(t, f.Broker.Store, serviceends.KindPod, daemonsPod, time.Time{})
	reader.wantLive(t, "after the end of the daemon's pod", tokens, append(slices.Clone(others), pods...)...)
	if refused := ciphertest.TokenForm(t, f.Broker.URL, daemon.Key, childForm); refused.Status != http.StatusBadRequest || refused.AccessToken != "" {
		t.Errorf("a mint with the ended daemon's token = %d %s, want 400", refused.Status, refused.Body)
	}
	refused := ciphertest.TokenForm(t, f.Broker.URL, daemon.Key, daemonForm)
	told := decode[daemonDelegationRefusal](t, refused.Body)
	wantEndedTrade(t, "a new trade of the ended daemon's pod", refused.Status, told.Error, told.Description)

	storeEnd(t, f.Broker.Store, serviceends.KindPod, f.Subject.PodUID, time.Time{})
	reader.wantLive(t, "after the end of the pod too", tokens, others...)
	for _, scope := range []string{"", oauthwire.ScopeRead} {
		refused := ciphertest.TokenForm(t, f.Broker.URL, f.Subject.Key, podForm(f.Subject, scope))
		told := decode[daemonDelegationRefusal](t, refused.Body)
		wantEndedTrade(t, "a new trade of the ended pod with the scope "+scope, refused.Status, told.Error, told.Description)
	}
	if refused := ciphertest.TokenForm(t, f.Broker.URL, f.Subject.Key, selfForm); refused.Status != http.StatusBadRequest {
		t.Errorf("a trade of the exchange client's own token after the end = %d %s, want 400", refused.Status, refused.Body)
	}
	if status, body := f.Broker.RegisterDelegationSubject(t, f.Subject); status != http.StatusForbidden || decode[wireError](t, body).Code != serviceEndedCode {
		t.Errorf("a registration of the ended pod = %d %s, want 403 %s", status, body, serviceEndedCode)
	}
	storeEnd(t, f.Broker.Store, serviceends.KindPod, readersPod, time.Time{})
	registrar := f.Broker.MintAccountPodToken(t, ciphertest.DelegationDaemonAccount, readersPod, time.Hour)
	if status, body := f.Broker.Req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions", map[string]string{"Authorization": "Bearer " + registrar}, map[string]any{
		"pod_token": f.Broker.MintAccountPodToken(t, other.Account, other.PodUID, time.Hour), "session": other.Session, "generation": other.Generation + 1,
	}); status != http.StatusForbidden || decode[wireError](t, body).Code != serviceEndedCode {
		t.Errorf("a registration by a registrar whose pod has ended = %d %s, want 403 %s", status, body, serviceEndedCode)
	}
}

type accountRig struct {
	*testServer
	issuer *oidctest.Issuer
	key    *oidctest.Key
}

func (r *accountRig) googleToken(t *testing.T, account, subject string, issued time.Time) string {
	t.Helper()
	return r.issuer.Mint(t, r.key, map[string]any{
		"iss": r.issuer.URL(), "sub": subject, "aud": ciphertest.GoogleMachineAudience, "iat": issued.Unix(), "exp": issued.Add(time.Hour).Unix(),
		"email": account, "email_verified": true,
	})
}

func (r *accountRig) googleForm(token, session, scope string) url.Values {
	form := podExchangeForm(token, session)
	form.Set(oauth.FormSubjectTokenType, oauthwire.SubjectTokenTypeGoogle)
	form.Set(oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
	if scope != "" {
		form.Set("scope", scope)
	}
	return form
}

func (r *accountRig) signInForm(t *testing.T, actor string) url.Values {
	t.Helper()
	now := time.Now()
	person := r.issuer.Mint(t, r.key, map[string]any{
		"iss": r.issuer.URL(), "sub": "109ada", "aud": ciphertest.GooglePersonAudience, "iat": now.Add(-time.Minute).Unix(), "exp": now.Add(30 * time.Minute).Unix(),
		"email": "ada@example.com", "email_verified": true, "hd": "example.com",
	})
	return url.Values{
		"grant_type": {cipherclient.GrantTypeTokenExchange}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token": {person}, oauth.FormSubjectTokenType: {oauthwire.SubjectTokenTypePerson},
		"actor_token": {actor}, "actor_token_type": {oauthwire.ActorTokenTypeMachine}, oauthwire.FormSession: {"ada-box"},
	}
}

func (r *accountRig) trades(t *testing.T, what string, key *ecdsa.PrivateKey, form url.Values) string {
	t.Helper()
	answer, token := r.tradeForm(t, key, form)
	if answer.status != http.StatusOK || token == "" {
		t.Fatalf("%s = %d %s %q, want an access token", what, answer.status, answer.code, answer.description)
	}
	return token
}

func (r *accountRig) mintsGrant(t *testing.T, id string, claims oauthwire.Claims, scopes ...string) string {
	t.Helper()
	token, err := r.deps.OAuth.MintGrantToken(testwait.Context(t), oauthstore.MintedGrant{
		ID: id, Session: claims.Session, Principal: exchange.PersonPrincipal(claims.Person), Subject: claims.Person, Scopes: scopes, Claims: claims,
		ExpiresAt: time.Now().Add(15 * time.Minute),
	}, "the-pods-key")
	if err != nil {
		t.Fatalf("mint a grant's token: %v", err)
	}
	return token
}

func (r *accountRig) paneOfGoogle(t *testing.T, token, session string, key *ecdsa.PrivateKey) (int, []byte) {
	t.Helper()
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return r.req(t, http.MethodPost, "/v1/oauth/exchange/pane-sessions", map[string]string{
		"Authorization": "Bearer " + token, "X-Subject-Token-Type": oauthwire.SubjectTokenTypeGoogle,
	}, map[string]any{"session": session, "thumbprint": thumbprint, "generation": 1})
}

func tokensOfAnAccountEnd(t *testing.T) {
	t.Parallel()
	const account, subject = ciphertest.GoogleMachineAccount, "110" + ciphertest.GoogleMachineAccount
	issuer := oidctest.New(t)
	r := &accountRig{issuer: issuer, key: issuer.PublishKey(t, "google-key"), testServer: newProfiledTestServer(t, "", func(*api.Deps) {},
		ciphertest.WithGoogleIssuer(issuer), ciphertest.WithGooglePaneRegistrar())}
	reader := tokenReader{r.URL, r.uiToken}
	cutoff := time.Now().Add(-2 * time.Minute).Truncate(time.Second)
	older, newer := r.googleToken(t, account, subject, cutoff.Add(-time.Minute)), r.googleToken(t, account, subject, cutoff.Add(time.Minute))
	key, pane := newSigningKey(t), newSigningKey(t)
	if status, body := r.paneOfGoogle(t, older, "example-pane", pane); status != http.StatusOK {
		t.Fatalf("the account's pane registration = %d %s, want 200", status, body)
	}
	paneForm := url.Values{
		"grant_type": {cipherclient.GrantTypeTokenExchange}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token": {google.Principal(account)}, oauth.FormSubjectTokenType: {paneSessionTokenType}, oauthwire.FormSession: {"example-pane"},
	}
	approval := oauthwire.Claims{Session: "a-persons-approval", Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopePerson}
	result := oauthwire.Claims{Session: "a-ci-result", Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopeResults, Projects: []string{ciphertest.ExchangeProject}}
	tokens := map[string]string{
		"the account's token":                         r.trades(t, "the account's trade", key, r.googleForm(older, ciphertest.GoogleMachineSession, "")),
		"the account's token for reading":             r.trades(t, "the account's trade for reading", key, r.googleForm(older, ciphertest.GoogleMachineSession, oauthwire.ScopeRead)),
		"the token of its pane":                       r.trades(t, "the pane's trade", pane, paneForm),
		"the token of a persons approval":             r.mintsGrant(t, "approval-before", approval, oauthwire.ScopeApprove),
		"the token of a CI result":                    r.mintsGrant(t, "result-before", result),
		"the token of a person who signed in on it":   "",
		"what an older release makes of an old token": "",
	}
	signIn := func(actor string) url.Values { return r.signInForm(t, actor) }
	box := newSigningKey(t)
	tokens["the token of a person who signed in on it"] = r.trades(t, "a person's sign-in on the machine", box, signIn(older))
	tokens["what an older release makes of an old token"] = r.trades(t, "a trade by an older release", key, r.googleForm(older, ciphertest.GoogleMachineSession, ""))
	rewriteToken(t, r.Store, tokens["what an older release makes of an old token"], `request #- '{session,origin}'`)
	reader.wantLive(t, "before the end", tokens, slices.Collect(maps.Keys(tokens))...)

	storeEnd(t, r.Store, serviceends.KindAccount, account, cutoff)
	tokens["the account's newer token"] = r.trades(t, "the account's trade of a newer token", key, r.googleForm(newer, ciphertest.GoogleMachineSession, ""))
	tokens["the newer token of its pane"] = r.trades(t, "the pane's trade after the end", pane, paneForm)
	tokens["the token of a later approval"] = r.mintsGrant(t, "approval-after", approval, oauthwire.ScopeApprove)
	tokens["the token of a later CI result"] = r.mintsGrant(t, "result-after", result)
	reader.wantLive(t, "after the end", tokens, "the token of its pane", "the token of a persons approval", "the token of a CI result",
		"the token of a person who signed in on it", "the account's newer token", "the newer token of its pane", "the token of a later approval", "the token of a later CI result")
	for what, form := range map[string]url.Values{
		"the account's trade": r.googleForm(older, ciphertest.GoogleMachineSession, ""), "the account's trade for reading": r.googleForm(older, ciphertest.GoogleMachineSession, oauthwire.ScopeRead),
		"a sign-in beside the account's token": signIn(older),
	} {
		answer, _ := r.tradeForm(t, box, form)
		wantEndedTrade(t, what+" of a token from before the end", answer.status, answer.code, answer.description)
	}
	r.trades(t, "a sign-in beside the account's newer token", box, signIn(newer))
	if status, body := r.paneOfGoogle(t, older, "another-pane", pane); status != http.StatusForbidden || decode[wireError](t, body).Code != serviceEndedCode {
		t.Errorf("a pane registration with a token from before the end = %d %s, want 403 %s", status, body, serviceEndedCode)
	}
	const unlisted = "example-unlisted@example-project.iam.gserviceaccount.com"
	storeEnd(t, r.Store, serviceends.KindAccount, unlisted, cutoff)
	if status, body := r.paneOfGoogle(t, r.googleToken(t, unlisted, "110"+unlisted, cutoff.Add(-time.Minute)), "another-pane", pane); status != http.StatusForbidden || decode[wireError](t, body).Code != serviceEndedCode {
		t.Errorf("a pane registration of an ended machine that no entry lists = %d %s, want 403 %s before anything is decided about it", status, body, serviceEndedCode)
	}
	if status, body := r.paneOfGoogle(t, newer, "another-pane", pane); status != http.StatusOK {
		t.Errorf("a pane registration with a newer token = %d %s, want 200", status, body)
	}
	rewriteToken(t, r.Store, tokens["the account's newer token"], `jsonb_set(request, '{session,origin,issued}', to_jsonb(`+
		`(extract(epoch from now())::bigint - 3000)))`)
	reader.wantLive(t, "when an older release trades a token from before the end only after it", map[string]string{"the token": tokens["the account's newer token"]})
}

func tokensOfAnActorEnd(t *testing.T) {
	t.Parallel()
	p := newPilotRig(t)
	r := &accountRig{testServer: p.testServer, issuer: p.google, key: p.googleKey}
	reader := tokenReader{r.URL, r.uiToken}
	status, body := p.register(t, testPilot.Person)
	if status != http.StatusOK {
		t.Fatalf("register the actor's binding = %d %s", status, body)
	}
	binding := decode[struct {
		ID string `json:"binding_id"`
	}](t, body).ID
	form := func(issued time.Time) url.Values {
		form := r.googleForm(r.googleToken(t, testPilot.Account, testPilot.Subject, issued), testPilot.Session, "")
		form.Del(oauthwire.FormLauncherCredential)
		return form
	}
	renew := func(what string) string {
		t.Helper()
		client := &http.Client{Transport: cipherclient.NewDPoPTransport(p.key, http.DefaultTransport)}
		answer := send(t, client, request(t, http.MethodPost, r.URL+"/v1/oauth/exchange/actor-bindings/"+binding+"/renew", nil, nil))
		token := decode[struct {
			AccessToken string `json:"access_token"`
		}](t, answer.body).AccessToken
		if answer.status != http.StatusOK || token == "" {
			t.Fatalf("%s = %d %s, want an access token", what, answer.status, answer.body)
		}
		return token
	}
	cutoff := time.Now().Add(-time.Minute).Truncate(time.Second)
	tokens := map[string]string{
		"the first token": r.trades(t, "the actor's first trade", p.key, form(cutoff.Add(-time.Minute))),
		"its renewal":     renew("a renewal before the end"),
	}
	reader.wantLive(t, "before the end", tokens, "the first token", "its renewal")
	storeEnd(t, r.Store, serviceends.KindAccount, testPilot.Account, cutoff)
	tokens["a later renewal"] = renew("a renewal after the end")
	reader.wantLive(t, "after the end", tokens, "its renewal", "a later renewal")
	refused, _ := r.tradeForm(t, p.key, form(cutoff.Add(-time.Second)))
	wantEndedTrade(t, "the actor's trade of a token from before the end", refused.status, refused.code, refused.description)
	tokens["a token of the newer trade"] = r.trades(t, "the actor's trade of a newer token", p.key, form(cutoff.Add(2*time.Second)))
	reader.wantLive(t, "after a newer trade", tokens, "its renewal", "a later renewal", "a token of the newer trade")
	storeEnd(t, r.Store, serviceends.KindPod, "a-registrars-pod", time.Time{})
	p.registrar = map[string]string{"Authorization": "Bearer " + r.accountToken(t, daemonAccount, "a-registrars-pod", time.Hour)}
	if status, body := p.register(t, testPilot.Person); status != http.StatusForbidden || decode[wireError](t, body).Code != serviceEndedCode {
		t.Errorf("a binding's registration by an ended pod = %d %s, want 403 %s", status, body, serviceEndedCode)
	}
}

func tokensWithoutAnOriginEnd(t *testing.T) {
	t.Parallel()
	const pod, account = "ended-pod", "ended@example-project.iam.gserviceaccount.com"
	f := ciphertest.NewDelegationRig(t)
	reader := tokenReader{f.Broker.URL, f.Broker.ListenerToken}
	storeEnd(t, f.Broker.Store, serviceends.KindPod, pod, time.Time{})
	storeEnd(t, f.Broker.Store, serviceends.KindAccount, account, time.Time{})
	shown := func(token string) string {
		return `jsonb_set(request #- '{session,origin}', '{session,subject_token}', '` + token + `')`
	}
	rewrites := map[string]string{
		"an unreadable origin":                      `jsonb_set(request, '{session,origin}', '"a-pod"')`,
		"an origin of nothing":                      `jsonb_set(request, '{session,origin}', '{}')`,
		"an origin of null":                         `jsonb_set(request, '{session,origin}', 'null')`,
		"an older token of the ended pod":           shown(`{"kubernetes.io":{"pod":{"uid":"` + pod + `"}}}`),
		"an older token of another pod":             shown(`{"kubernetes.io":{"pod":{"uid":"another-pod"}}}`),
		"an older token of the ended account":       shown(`{"email":"` + account + `","iat":1700000000}`),
		"an older token without an issue time":      shown(`{"email":"` + account + `"}`),
		"an older token of an account that goes on": shown(`{"email":"another@example-project.iam.gserviceaccount.com"}`),
	}
	tokens := map[string]string{}
	for name, rewrite := range rewrites {
		tokens[name] = f.Trade(t, f.Subject.Session).AccessToken
		rewriteToken(t, f.Broker.Store, tokens[name], rewrite)
	}
	reader.wantLive(t, "after the ends", tokens, "an older token of another pod", "an older token of an account that goes on")
	unbound := f.Broker.MintSubjectToken(t, ciphertest.DelegationDaemonAccount, "")
	if refused := ciphertest.TokenForm(t, f.Broker.URL, newSigningKey(t), ciphertest.PodExchangeForm(unbound, "")); refused.Status != http.StatusBadRequest || refused.AccessToken != "" {
		t.Errorf("a trade of a token that is bound to no pod = %d %s, want 400", refused.Status, refused.Body)
	}
}
