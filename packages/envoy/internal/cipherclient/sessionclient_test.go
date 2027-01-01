package cipherclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/jws"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dpopproof/dpopprooftest"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	sessionTradeCut    = "2026-11-19T08:30:00.123456Z"
	sessionTradeName   = "sender-session"
	sessionEnvName     = "session-from-environment"
	sessionTradePerson = "ada@example.com"
)

// Not parallel: SetTransport changes the process-wide HTTP transport.
func TestSessionClientTradesEachMachineIdentity(t *testing.T) {
	const (
		audience  = "https://cipher.example"
		projected = "fixture.projected.token"
		metadata  = "fixture.metadata.token"
		pool      = "fixture.pool.token"
		actions   = "fixture.actions.token"
		registrar = "account:system:serviceaccount:example-ns:legion-daemon"
	)
	projectedPath := subjectTokenFile(t, projected)
	metadataHost := newStubMetadata(t, audience, metadata)
	keyDir := t.TempDir()
	roleKey := testKey(t)
	writeRoleKey(t, keyDir, roleKey)
	writeTradeFixture(t, filepath.Join(keyDir, "enrollment"), []byte("fixture-enrollment\n"))
	action := actionsSource(t, actions).(*GitHubActionsIdentity)
	poolServer := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/token":
			var form struct {
				Subject string `json:"subjectToken"`
			}
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&form) != nil || form.Subject != projected {
				http.Error(w, "wrong federation request", http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"fixture-federated"}`))
		case "/v1/projects/-/serviceAccounts/fleet@example.iam.gserviceaccount.com:generateIdToken":
			if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer fixture-federated" {
				http.Error(w, "wrong mint request", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"token": pool})
		default:
			http.NotFound(w, r)
		}
	})
	poolURL, err := url.Parse(poolServer)
	if err != nil {
		t.Fatal(err)
	}
	base := ownTransport(t)
	previous := clientTransport.Load()
	SetTransport(sessionTradeRoundTripper(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Host {
		case "sts.googleapis.com", "iamcredentials.googleapis.com":
			r = r.Clone(r.Context())
			r.URL.Scheme, r.URL.Host = poolURL.Scheme, poolURL.Host
		}
		return base.RoundTrip(r)
	}))
	t.Cleanup(func() { clientTransport.Store(previous) })
	for _, row := range []struct {
		name, kind, subject, tokenType string
		extra                          map[string]string
		key                            *ecdsa.PrivateKey
	}{
		{"kubernetes", "kubernetes", projected, oauthwire.SubjectTokenTypeKubernetes, map[string]string{MachineTokenFileVar: projectedPath, KeyDirVar: keyDir}, roleKey},
		{"metadata", "metadata", metadata, oauthwire.SubjectTokenTypeGoogle, map[string]string{MachineAudienceVar: audience, googleidentity.MetadataHostVar: metadataHost}, nil},
		{"enrolled metadata", "metadata", metadata, oauthwire.SubjectTokenTypeGoogle, map[string]string{MachineAudienceVar: audience, KeyDirVar: keyDir, googleidentity.MetadataHostVar: metadataHost}, roleKey},
		{"pool", "pool", pool, oauthwire.SubjectTokenTypeGoogle, map[string]string{
			MachineTokenFileVar: projectedPath, MachineAudienceVar: audience,
			PoolAudienceVar: "//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/example/providers/example",
			PoolAccountVar:  "fleet@example.iam.gserviceaccount.com",
		}, nil},
		{"github actions", "github-actions", actions, oauthwire.SubjectTokenTypeGitHub, map[string]string{
			ActionsIDTokenRequestURLVar: action.RequestURL, ActionsIDTokenRequestTokenVar: action.RequestToken, MachineAudienceVar: action.Audience,
		}, nil},
		{"pane", "pane", registrar, oauthwire.SubjectTokenTypePaneSession, map[string]string{"AGENT_SECRETS_PANE_REGISTRAR": " " + registrar + " ", KeyDirVar: keyDir}, roleKey},
	} {
		t.Run(row.name, func(t *testing.T) {
			broker := newStubBroker(t, acceptSessionTrade)
			env := map[string]string{BrokerURLVar: broker.URL(), IdentityVar: row.kind, ProjectsVar: "PUB PRIV", SignInDirVar: t.TempDir()}
			for k, v := range row.extra {
				env[k] = v
			}
			for _, named := range []struct{ name, own, env, want string }{
				{"caller", " " + sessionTradeName + " ", sessionEnvName, sessionTradeName},
				{"environment", "", " " + sessionEnvName + " ", sessionEnvName},
				{"unnamed", " ", "", ""},
			} {
				t.Run(named.name, func(t *testing.T) {
					env[SessionVar] = named.env
					for _, mode := range []struct {
						name string
						read *ReadTrade
					}{{"ordinary", nil}, {"read", &ReadTrade{AsOf: sessionTradeCut}}} {
						t.Run(mode.name, func(t *testing.T) {
							made, request := makeSessionTrade(t, broker, getenvOf(env), named.own, mode.read)
							want := sessionTradeForm(row.tokenType, row.subject, named.want, mode.read != nil)
							want.Set("launcher_credential", "false")
							checkSessionTrade(t, made, request, named.want, want)
							if len(request.HolderProofs) != 0 {
								t.Fatal("a machine's own trade sent a holder proof")
							}
							key := made.Client.Key()
							if row.key != nil && !row.key.Equal(key) {
								t.Fatal("the trade did not use the key on disk")
							}
							checkSessionTradeSigner(t, broker, request.Proof, key)
						})
					}
				})
			}
		})
	}
}

func TestSessionClientReturnsTheBrokersSessionRequiredRefusal(t *testing.T) {
	t.Parallel()
	const description = refusalBody
	broker := newStubBroker(t, func(n int, form url.Values) (int, map[string]any) {
		if form.Has("session") {
			return acceptSessionTrade(n, form)
		}
		return http.StatusBadRequest, map[string]any{"error": "invalid_request", "error_description": description}
	})
	env := sessionPodEnv(t, broker.URL())
	made, err := NewSessionClient(testwait.Context(t), getenvOf(env), "", nil, SessionClientOptions{HTTP: ownHTTPClient(t)})
	if err != nil {
		t.Fatalf("construct a client for the entry that chooses the session: %v", err)
	}
	_, err = made.Client.Token(testwait.Context(t))
	var refused *RefusedError
	if !errors.As(err, &refused) || refused.Status != http.StatusBadRequest || refused.Code != "invalid_request" || refused.Description != description {
		t.Fatalf("token error = %v, want the broker's session-required refusal", err)
	}
	requests := broker.Requests()
	if len(requests) != 1 || requests[0].Form.Has("session") || made.Session != "" {
		t.Fatal("wanted one trade with no session named")
	}
}

// Not parallel: the session client uses the shared HTTP client transport.
func TestSessionClientTradesTheChosenPersonAndProvesTheHolder(t *testing.T) {
	const audience, machineToken = "https://cipher.example", "fixture.actor.metadata"
	rig := newSignInRig(t, acceptSessionTrade)
	record := rig.signIn(t, sessionTradePerson)
	boxKey, err := record.Key()
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		BrokerURLVar: rig.broker.URL(), IdentityVar: "metadata", MachineAudienceVar: audience,
		SignInDirVar: rig.store.Dir, SessionVar: sessionEnvName, ProjectsVar: "PUB  PRIV",
		googleidentity.MetadataHostVar: newStubMetadata(t, audience, machineToken),
		"HOME":                         t.TempDir(), SignInIssuerVar: rig.flow.Issuer + "/",
	}
	secretFile := filepath.Join(t.TempDir(), "client-secret")
	writeTradeFixture(t, secretFile, []byte(rig.flow.ClientSecret+"\n"))
	configDir := filepath.Join(env["HOME"], ".config", "agent-secrets")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTradeFixture(t, filepath.Join(configDir, "config"), []byte("# sign-in client\n"+SignInClientIDVar+" = "+rig.flow.ClientID+"\n"+SignInClientSecretFileVar+" = "+secretFile+"\n"+SignInIssuerVar+" = https://unused-issuer.example\n"))
	issued := &issuedIDTokens{issuer: rig.issuer.URL(), base: ownTransport(t)}
	for _, named := range []struct{ name, own, want string }{
		{"caller", " " + sessionTradeName + " ", sessionTradeName},
		{"sign-in", "", "signin-ada@example.com-thumbprint-1"},
	} {
		t.Run(named.name, func(t *testing.T) {
			for _, mode := range []struct {
				name string
				read *ReadTrade
			}{{"ordinary", nil}, {"read", &ReadTrade{AsOf: sessionTradeCut}}} {
				t.Run(mode.name, func(t *testing.T) {
					before := issued.count()
					made, request := makeSessionTradeOver(t, rig.broker, getenvOf(env), named.own, mode.read, &http.Client{Transport: issued})
					idToken := issued.latest(t, before)
					if idToken == machineToken {
						t.Fatal("the fixture issuer answered the machine's token")
					}
					want := sessionTradeForm(oauthwire.SubjectTokenTypePerson, idToken, named.want, mode.read != nil)
					want.Set("actor_token", machineToken)
					want.Set("actor_token_type", oauthwire.ActorTokenTypeMachine)
					want.Set("projects", "PRIV PUB")
					checkSessionTrade(t, made, request, named.want, want)
					checkSessionTradeSigner(t, rig.broker, request.Proof, boxKey)
					if mode.read != nil {
						checkSessionHolder(t, rig.broker, request, made.Client, boxKey)
						checkSessionResourceProof(t, made.Client)
					} else if len(request.HolderProofs) != 0 || !boxKey.Equal(made.Client.Key()) {
						t.Fatal("an ordinary person trade should bind the token to the box key")
					}
				})
			}
		})
	}
}

func TestSessionClientUsesTheRuntimeTokenFileForItsOwnSession(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, acceptSessionTrade)
	dir := t.TempDir()
	key := testKey(t)
	writeRoleKey(t, dir, key)
	path := filepath.Join(dir, "token.json")
	env := map[string]string{IdentityVar: "token-file", TokenFileVar: path, KeyDirVar: dir, SessionVar: sessionEnvName}
	if err := BrokerRoute(getenvOf(env)); err != nil {
		t.Errorf("a token file configures a route without a broker URL: %v", err)
	}
	for _, mode := range []struct {
		name, file string
		read       *ReadTrade
	}{
		{"ordinary", path, nil},
		{"read", filepath.Join(dir, "read.json"), &ReadTrade{}},
		{"read at a cut", filepath.Join(dir, "read-as-of-"+sessionTradeCut+".json"), &ReadTrade{AsOf: sessionTradeCut}},
	} {
		t.Run(mode.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{"access_token": "fixture-file-token", "token_type": "DPoP", "session": sessionEnvName, "expires_at": time.Now().Add(time.Hour).UTC()})
			if err != nil {
				t.Fatal(err)
			}
			writeTradeFixture(t, mode.file, raw)
			for _, own := range []string{"", " " + sessionEnvName + " "} {
				made, err := NewSessionClient(testwait.Context(t), getenvOf(env), own, mode.read, SessionClientOptions{HTTP: ownHTTPClient(t)})
				if err != nil {
					t.Fatal(err)
				}
				token, err := made.Client.Token(testwait.Context(t))
				if err != nil || token.AccessToken != "fixture-file-token" || !made.TokenFile || made.Session != sessionEnvName || !key.Equal(made.Client.Key()) {
					t.Fatalf("token-file client did not present its token, session and key: %v", err)
				}
			}
		})
	}
	env[BrokerURLVar] = broker.URL()
	if _, err := NewSessionClient(testwait.Context(t), getenvOf(env), sessionTradeName, nil, SessionClientOptions{}); err == nil || !strings.Contains(err.Error(), TokenFileVar) ||
		strings.Contains(err.Error(), sessionTradeName) || strings.Contains(err.Error(), sessionEnvName) || strings.Contains(err.Error(), dir) || strings.ContainsAny(err.Error(), "\r\n") {
		t.Errorf("using a different session gave %v, want a one-line refusal naming %s and neither session", err, TokenFileVar)
	}
	if len(broker.Requests()) != 0 {
		t.Fatal("the broker received a trade for a token-file identity")
	}
}

func TestSessionClientRejectsAHolderKeyWithoutReadScope(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, acceptSessionTrade)
	cfg := Config{
		BrokerURL: broker.Address(), Key: testKey(t), HolderKey: testKey(t),
		Subject: &scriptedSource{token: "fixture.subject", tokenType: oauthwire.SubjectTokenTypePerson}, HTTP: ownHTTPClient(t),
		Scope: "read",
	}
	if _, err := New(cfg); err != nil {
		t.Fatalf("a read trade with a holder key was refused: %v", err)
	}
	cfg.Scope = ""
	if _, err := New(cfg); err == nil || !strings.Contains(err.Error(), "DPoP-Holder") || !strings.Contains(err.Error(), " "+oauthwire.ScopeRead) || strings.ContainsAny(err.Error(), "\r\n") {
		t.Fatalf("an ordinary trade with a holder key gave %v, want a refusal naming the DPoP-Holder proof and the scope %s", err, oauthwire.ScopeRead)
	}
	if len(broker.Requests()) != 0 {
		t.Fatal("a holder-key configuration reached the broker during validation")
	}
}

func TestSessionClientRunsTheTradeInsideSpend(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, scope string
		life        time.Duration
	}{{"ordinary", "", 0}, {"read", "read", 5*time.Minute + time.Second}} {
		t.Run(row.name, func(t *testing.T) {
			description := brokerCorpusDescription(t, "no entry lists the service account ")
			broker := newStubBroker(t, func(n int, form url.Values) (int, map[string]any) {
				if n == 0 {
					return http.StatusBadRequest, map[string]any{"error": "invalid_request", "error_description": description}
				}
				return acceptSessionTrade(n, form)
			})
			subject := &sessionTestSpender{leastLife: row.life, refusal: description}
			client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: subject, Scope: row.scope, HTTP: ownHTTPClient(t)})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.Token(testwait.Context(t)); err != nil {
				t.Fatalf("trade with Spend and its replacement subject: %v", err)
			}
			requests := broker.Requests()
			if len(requests) != 2 || requests[0].Form.Get("subject_token") != "fixture.old.subject" || requests[1].Form.Get("subject_token") != "fixture.new.subject" {
				t.Fatal("the first refused subject and the replacement did not both reach the broker")
			}
		})
	}
}

func TestSpenderMustProduceAToken(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		exchange bool
	}{
		{name: "skipped the exchange"},
		{name: "discarded the refusal", exchange: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) {
				return http.StatusBadRequest, map[string]any{"error": "invalid_request"}
			})
			source := &incompleteSpender{exchange: row.exchange}
			client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: source, HTTP: ownHTTPClient(t)})
			if err != nil {
				t.Fatal(err)
			}
			if token, err := client.Token(testwait.Context(t)); err == nil || token != nil {
				t.Errorf("incomplete Spend returned a token (%t) and an error (%t), want only an error", token != nil, err != nil)
			}
			if got := len(broker.Requests()); (got == 1) != row.exchange || got > 1 {
				t.Errorf("broker got %d exchanges with the callback enabled: %t", got, row.exchange)
			}
			var refused *RefusedError
			if row.exchange && !errors.As(source.callbackErr, &refused) {
				t.Error("the callback did not receive the broker refusal")
			}
		})
	}
}

type incompleteSpender struct {
	sessionTestSpender
	exchange    bool
	callbackErr error
}

func (s *incompleteSpender) Spend(_ context.Context, _ time.Duration, trade func(string, string) error) error {
	if s.exchange {
		s.callbackErr = trade("fixture.subject", oauthwire.SubjectTokenTypeAccessToken)
	}
	return nil
}

type sessionTestSpender struct {
	leastLife time.Duration
	refusal   string
}

func (s *sessionTestSpender) Describe() string { return "fixture spend source" }

func (s *sessionTestSpender) Token(context.Context) (string, string, error) {
	return "", "", errors.New("the broker client read the source outside Spend")
}

func (s *sessionTestSpender) Spend(_ context.Context, leastLife time.Duration, trade func(string, string) error) error {
	if leastLife != s.leastLife {
		return errors.New("Spend got the wrong minimum lifetime")
	}
	var refused *RefusedError
	if err := trade("fixture.old.subject", oauthwire.SubjectTokenTypeAccessToken); !errors.As(err, &refused) || refused.Description != s.refusal {
		return errors.New("the refusal did not reach the callback's owner")
	}
	return trade("fixture.new.subject", oauthwire.SubjectTokenTypeAccessToken)
}

type sessionTradeRoundTripper func(*http.Request) (*http.Response, error)

func (f sessionTradeRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func acceptSessionTrade(n int, _ url.Values) (int, map[string]any) {
	return http.StatusOK, mintedToken(n + 1)
}

func writeTradeFixture(t *testing.T, file string, content []byte) {
	t.Helper()
	if err := os.WriteFile(file, content, 0o600); err != nil {
		t.Fatal(err)
	}
}

func sessionPodEnv(t *testing.T, broker string) map[string]string {
	t.Helper()
	return map[string]string{BrokerURLVar: broker, IdentityVar: "kubernetes", MachineTokenFileVar: subjectTokenFile(t, "fixture.pod"), SignInDirVar: t.TempDir()}
}

func makeSessionTrade(t *testing.T, broker *stubBroker, getenv func(string) string, own string, read *ReadTrade) (*SessionClient, stubRequest) {
	t.Helper()
	httpClient := HTTPClient()
	if httpClient.Transport == nil {
		httpClient.Transport = ownTransport(t)
	}
	return makeSessionTradeOver(t, broker, getenv, own, read, httpClient)
}

func makeSessionTradeOver(t *testing.T, broker *stubBroker, getenv func(string) string, own string, read *ReadTrade, httpClient *http.Client) (*SessionClient, stubRequest) {
	t.Helper()
	before := len(broker.Requests())
	ctx := testwait.Context(t)
	made, err := NewSessionClient(ctx, getenv, own, read, SessionClientOptions{HTTP: httpClient})
	if err != nil {
		t.Fatalf("construct the session client: %v", err)
	}
	if _, err := made.Client.Token(ctx); err != nil {
		t.Fatalf("trade the session's identity: %v", err)
	}
	requests := broker.Requests()
	if len(requests) != before+1 {
		t.Fatalf("the broker saw %d new trades, want one", len(requests)-before)
	}
	return made, requests[before]
}

func sessionTradeForm(subjectType, subject, session string, read bool) url.Values {
	form := url.Values{
		"grant_type":         {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"client_id":          {"dispatch-token-exchange"},
		"subject_token_type": {subjectType},
		"subject_token":      {subject},
	}
	if session != "" {
		form.Set("session", session)
	}
	if read {
		form.Set("scope", "read")
		form.Set("as_of", sessionTradeCut)
	}
	return form
}

func checkSessionTrade(t *testing.T, session *SessionClient, request stubRequest, name string, want url.Values) {
	t.Helper()
	if session.Session != name || session.TokenFile {
		t.Error("the session client reported the wrong name or treated an exchange as a token file")
	}
	if !reflect.DeepEqual(request.Form, want) {
		checkNames(t, "session trade form", keysOf(want), keysOf(request.Form))
		for k, expected := range want {
			if !reflect.DeepEqual(request.Form[k], expected) {
				t.Errorf("session trade has the wrong value or cardinality for %s", k)
			}
		}
	}
}

func checkSessionTradeSigner(t *testing.T, broker *stubBroker, compact string, key *ecdsa.PrivateKey) {
	t.Helper()
	why, signer := dpopprooftest.TradeRefusal(compact, broker.URL()+TokenPath)
	if why != "" || signer == nil || !signer.Equal(key.Public()) {
		t.Fatal("the trade proof did not verify for the expected key and endpoint")
	}
}

func checkSessionHolder(t *testing.T, broker *stubBroker, request stubRequest, client *Client, tradeKey *ecdsa.PrivateKey) {
	t.Helper()
	if len(request.HolderProofs) != 1 {
		t.Fatalf("the broker saw %d holder proofs, want one", len(request.HolderProofs))
	}
	checkSessionTradeSigner(t, broker, request.HolderProofs[0], client.Key())
	if tradeKey.Equal(client.Key()) {
		t.Fatal("the holder key equaled the trade's key")
	}
}

func checkSessionResourceProof(t *testing.T, client *Client) {
	t.Helper()
	var resource *http.Request
	base := sessionTradeRoundTripper(func(r *http.Request) (*http.Response, error) {
		resource = r
		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
	})
	const target = "https://dispatch.example/api/v1/whoami"
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := NewTokenTransport(client, base).RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if resource == nil {
		t.Fatal("the resource did not receive a request")
	}
	var claims struct {
		ID         string `json:"jti"`
		Method     string `json:"htm"`
		Target     string `json:"htu"`
		AccessHash string `json:"ath"`
	}
	signed, err := jws.Verify(resource.Header.Get("DPoP"), "dpop+jwt", &claims, &claims.ID)
	scheme, token, found := strings.Cut(resource.Header.Get("Authorization"), " ")
	sum := sha256.Sum256([]byte(token))
	if err != nil || !signed.Key.(*ecdsa.PublicKey).Equal(client.Key().Public()) || claims.Method != "GET" || claims.Target != target || !found || token == "" || scheme != "DPoP" || claims.AccessHash != base64.RawURLEncoding.EncodeToString(sum[:]) {
		t.Fatal("the resource request did not prove the holder key, URI, method, and presented token")
	}
}

type issuedIDTokens struct {
	issuer string
	base   http.RoundTripper
	mu     sync.Mutex
	tokens []string
}

func (r *issuedIDTokens) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := r.base.RoundTrip(req)
	if err != nil || req.URL.Scheme+"://"+req.URL.Host != r.issuer || req.URL.Path != "/token" {
		return resp, err
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	var answer struct {
		IDToken string `json:"id_token"`
	}
	if json.Unmarshal(body, &answer) == nil && answer.IDToken != "" {
		r.mu.Lock()
		r.tokens = append(r.tokens, answer.IDToken)
		r.mu.Unlock()
	}
	return resp, nil
}

func (r *issuedIDTokens) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.tokens)
}

func (r *issuedIDTokens) latest(t *testing.T, before int) string {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.tokens) <= before {
		t.Fatalf("the fixture issuer at %s answered no identity token during the trade", r.issuer)
	}
	return r.tokens[len(r.tokens)-1]
}
