package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type privacyRigConfig struct {
	key           string
	confirmers    map[string]string
	repositories  []string
	daemon        bool
	brokerOptions []ciphertest.Option
	withoutState  bool
}

type privacyRouteRig struct {
	t            *testing.T
	key          string
	database     *store.Store
	broker       *ciphertest.Rig
	server       *server
	handler      http.Handler
	http         *httptest.Server
	issuer       *serviceTokenIssuer
	github       *switchHarnessGitHub
	confirmers   map[string]string
	tokens       map[string]string
	daemonToken  string
	daemonClient *http.Client
	options      testServerOptions
	current      *atomic.Pointer[http.Handler]
	accessOff    *atomic.Bool
}

func newPrivacyRouteRig(t *testing.T, change ...func(*privacyRigConfig)) *privacyRouteRig {
	t.Helper()
	config := privacyRigConfig{key: "PRIV", confirmers: map[string]string{}}
	for _, name := range []string{"session-watch", "store-fence", "ci-exchange", "scheduler", "scheduler-transcripts", "ctx-publish"} {
		config.confirmers[name] = "system:serviceaccount:privacy-test:" + name
	}
	for _, apply := range change {
		apply(&config)
	}
	database := storetest.Open(t)
	issuer := newServiceTokenIssuer(t)
	accessSubject := "system:serviceaccount:privacy-test:broker"
	accessToken := issuer.Mint(t, issuer.signing, issuer.Claims(accessSubject, serviceTokenAudience))
	tokenFile := accountTokenFile(t, accessToken)
	var current atomic.Pointer[http.Handler]
	var accessOff atomic.Bool
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if accessOff.Load() && strings.HasPrefix(r.URL.Path, "/api/v1/access/") {
			http.Error(w, "Dispatch access read is cut off", http.StatusServiceUnavailable)
			return
		}
		if handler := current.Load(); handler != nil {
			(*handler).ServeHTTP(w, r)
		} else {
			http.Error(w, "Dispatch is starting", 503)
		}
	}))
	t.Cleanup(dispatch.Close)
	options := slices.Clone(config.brokerOptions)
	if !config.withoutState {
		options = append(options, ciphertest.WithDispatchAccess(dispatch.URL, ciphertoken.NewAccountToken("fixture", tokenFile), nil))
	}
	if config.daemon && config.key != ciphertest.ExchangeProject {
		options = append(options, ciphertest.WithProjectDaemon(config.key))
	}
	broker := ciphertest.NewRig(t, options...)
	fake := newSwitchHarnessGitHub(t, t.TempDir())
	brokerAccount := accountTokenFile(t, broker.UIToken)
	stoppers, err := ParseRepositoryStoppers(strings.Join(config.repositories, ","), config.confirmers)
	if err != nil {
		t.Fatal(err)
	}
	serverOptions := testServerOptions{
		store: database, oidc: issuer.verifier(t), accessAccounts: []string{accessSubject}, closingConfirmers: config.confirmers, repositoryStoppers: stoppers,
		app: fake.app(t), githubAPIBase: fake.server.URL, agentSecretsURL: broker.URL, agentSecretsTokenFile: brokerAccount,
		brokerTokens: func(database *store.Store) *ciphertoken.Verifier {
			verifier, err := ciphertoken.New(ciphertoken.Options{
				BrokerURL: broker.URL, Account: ciphertoken.NewAccountToken("fixture", brokerAccount),
				Origins: []string{dispatch.URL}, Replay: store.NewDPoPProofs(database.Pool),
				Address:        auth.ForwardedAddress,
				ServesReadOnly: true, ServesResults: true, ServesApproveOnly: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			return verifier
		},
	}
	handler, _, _, served := newRegisteredTestServer(t, serverOptions)
	current.Store(&handler)
	rig := &privacyRouteRig{t: t, key: config.key, database: database, broker: broker, server: served, handler: handler, http: dispatch, issuer: issuer, github: fake, confirmers: config.confirmers, tokens: map[string]string{}, options: serverOptions, current: &current, accessOff: &accessOff}
	rig.tokens["access"] = accessToken
	for name, subject := range config.confirmers {
		rig.tokens[name] = issuer.Mint(t, issuer.signing, issuer.Claims(subject, serviceTokenAudience))
	}
	createSuggestionProject(t, handler, config.key)
	seedPeople(t, database, broker.Operator)
	listOnProject(t, database, config.key, "person", broker.Operator)
	if config.daemon {
		account := ciphertest.ProjectDaemonAccount(config.key)
		if config.key == ciphertest.ExchangeProject {
			account = ciphertest.DaemonExchangeAccount
		}
		rig.daemonToken, rig.daemonClient, _ = rig.exchange(account, "privacy-daemon")
	}
	return rig
}

func (r *privacyRouteRig) request(method, path, who string, body any) (int, []byte) {
	r.t.Helper()
	var payload []byte
	var err error
	if body != nil {
		payload, err = json.Marshal(body)
		if err != nil {
			r.t.Fatal(err)
		}
	}
	request, err := http.NewRequestWithContext(r.t.Context(), method, r.http.URL+path, bytes.NewReader(payload))
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	client := http.DefaultClient
	switch who {
	case "alice", "bob":
		request.Header.Set("X-Dispatch-User", who)
	case "daemon":
		request.Header.Set("Authorization", "DPoP "+r.daemonToken)
		client = r.daemonClient
	case "":
	default:
		token := r.tokens[who]
		if token == "" {
			token = who
		}
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := client.Do(request)
	if err != nil {
		r.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	return response.StatusCode, answer
}

func (r *privacyRouteRig) expect(method, path, who string, body any, status int, code string) []byte {
	r.t.Helper()
	got, answer := r.request(method, path, who, body)
	if got != status {
		r.t.Fatalf("%s %s as %s = %d: %s; want %d", method, path, who, got, answer, status)
	}
	if code != "" {
		var refusal struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(answer, &refusal); err != nil || refusal.Code != code {
			r.t.Fatalf("%s %s = %s; want %s (%v)", method, path, answer, code, err)
		}
	}
	return answer
}

func (r *privacyRouteRig) privacy(who string) projectPrivacy {
	r.t.Helper()
	var answer projectPrivacy
	if err := json.Unmarshal(r.expect("GET", "/api/v2/projects/"+r.key+"/privacy", who, nil, 200, ""), &answer); err != nil {
		r.t.Fatal(err)
	}
	return answer
}

func (r *privacyRouteRig) ownerContext() context.Context {
	return store.WithViewer(r.t.Context(), personViewer(r.t, r.database, "alice"))
}

func (r *privacyRouteRig) close() time.Time {
	r.t.Helper()
	current, events, err := r.server.startClosing(r.ownerContext(), r.key, model.Actor{Kind: "user", ID: "alice", Proven: true})
	r.server.publish(r.t.Context(), events...)
	if err != nil {
		r.t.Fatal(err)
	}
	if current.ClosingSince == nil {
		r.t.Fatal("production startClosing did not start closing")
	}
	_, _, err = r.server.completeSwitch(r.t.Context(), r.key)
	var refusal *apiError
	if err != nil && (!errors.As(err, &refusal) || refusal.code != apicode.OutsideTokensLive) {
		r.t.Fatalf("initial floor: %v", err)
	}
	return *current.ClosingSince
}

func (r *privacyRouteRig) ageFloor() {
	r.t.Helper()
	if _, err := r.database.Pool.Exec(r.t.Context(), `update projects set closing_seen_at=statement_timestamp()-interval '61 seconds' where key=$1`, r.key); err != nil {
		r.t.Fatal(err)
	}
}

func (r *privacyRouteRig) proof(stopper string, since time.Time) map[string]any {
	r.t.Helper()
	body := map[string]any{"closing_since": since}
	if r.server.repositoryStopper(stopper) {
		fenced, err := access.FencedRepositories(r.t.Context(), r.database.Pool, r.key)
		if err != nil {
			r.t.Fatal(err)
		}
		body["repositories"] = access.RepositoryNames(fenced)
	}
	if countedClosingStopper(stopper) {
		body["resources"] = 0
	}
	return body
}

func (r *privacyRouteRig) confirm(stopper string, since time.Time) {
	r.t.Helper()
	r.expect("PUT", "/api/v2/projects/"+r.key+"/privacy/confirmations/"+stopper, stopper, r.proof(stopper, since), 200, "")
}

func (r *privacyRouteRig) confirmExcept(since time.Time, except ...string) {
	r.t.Helper()
	names := []string{}
	for name := range r.confirmers {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if !slices.Contains(except, name) {
			r.confirm(name, since)
		}
	}
	if r.daemonToken != "" && !slices.Contains(except, "daemon") {
		r.confirm("daemon", since)
	}
}

func (r *privacyRouteRig) completeCode(want string) {
	r.t.Helper()
	_, events, err := r.server.completeSwitch(r.t.Context(), r.key)
	r.server.publish(r.t.Context(), events...)
	if want == "" {
		if err != nil {
			r.t.Fatalf("complete: %v", err)
		}
		if state := r.privacy("alice").State; state != "private" {
			r.t.Fatalf("complete left %s", state)
		}
		return
	}
	var refusal *apiError
	if !errors.As(err, &refusal) || refusal.code.Name() != want {
		r.t.Fatalf("complete error = %v; want %s", err, want)
	}
	if state := r.privacy("alice").State; state != "closing" {
		r.t.Fatalf("refused completion left %s", state)
	}
}

func (r *privacyRouteRig) public() {
	r.t.Helper()
	var event model.Event
	err := access.WriteWithBucket(r.ownerContext(), r.server.deps.Store.Pool.Begin, r.server.deps.PrivateBucket, func(tx pgx.Tx, bucket *access.BucketWrite) error {
		_, written, err := access.SetVisibility(r.ownerContext(), tx, bucket, r.server.deps.Events, r.key, model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
		event = written
		return err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.server.publish(r.t.Context(), event)
}

func (r *privacyRouteRig) defaultRepository(repository string) {
	r.t.Helper()
	r.expect("PUT", "/api/v1/projects/"+r.key+"/default-repository", "alice", map[string]string{"repo": repository}, 200, "")
}

func (r *privacyRouteRig) join(repository string) access.RepositoryJoin {
	r.t.Helper()
	var answer access.RepositoryJoin
	if err := json.Unmarshal(r.expect("POST", "/api/v2/projects/"+r.key+"/privacy/repository-joins", "alice", map[string]string{"repository": repository}, 201, ""), &answer); err != nil {
		r.t.Fatal(err)
	}
	return answer
}

func (r *privacyRouteRig) ready(join access.RepositoryJoin) {
	r.t.Helper()
	for _, stopper := range r.server.repositoryStopperNames() {
		r.expect("PUT", "/api/v2/projects/"+r.key+"/privacy/repository-joins/confirmations/"+stopper, stopper, map[string]any{"repository": join.Repository, "requested_at": join.RequestedAt, "count": 0}, 200, "")
	}
}

func (r *privacyRouteRig) create(title, repository string, status int) string {
	r.t.Helper()
	body := map[string]any{"project": r.key, "title": title, "repo": repository}
	var answer struct {
		Key string `json:"key"`
	}
	code := ""
	if status == 409 {
		code = "REPOSITORY_JOIN_NOT_READY"
	}
	raw := r.expect("POST", "/api/v2/issues", "alice", body, status, code)
	if status == 201 {
		if err := json.Unmarshal(raw, &answer); err != nil {
			r.t.Fatal(err)
		}
	}
	return answer.Key
}

func (r *privacyRouteRig) exchange(account, pod string) (string, *http.Client, *ecdsa.PrivateKey) {
	r.t.Helper()
	status, raw, client, key := r.exchangeRaw(r.broker.URL, account, pod)
	var token struct {
		AccessToken string `json:"access_token"`
	}
	if status != 200 || json.Unmarshal(raw, &token) != nil || token.AccessToken == "" {
		r.t.Fatalf("real broker exchange as %s = %d: %s", account, status, raw)
	}
	return token.AccessToken, client, key
}

func (r *privacyRouteRig) exchangeRaw(base, account, pod string) (int, []byte, *http.Client, *ecdsa.PrivateKey) {
	r.t.Helper()
	key, err := proof.NewKey()
	if err != nil {
		r.t.Fatal(err)
	}
	client := &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport), Timeout: 45 * time.Second}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "client_id": {oauthwire.ExchangeClientID}, "subject_token_type": {oauthwire.SubjectTokenTypeKubernetes}, "subject_token": {r.broker.MintSubjectToken(r.t, account, pod+uuid.NewString())}}
	request, err := http.NewRequestWithContext(r.t.Context(), http.MethodPost, base+"/v1/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := client.Do(request)
	if err != nil {
		r.t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	return response.StatusCode, raw, client, key
}

// A fresh router/document service reads only the same durable database, never
// the previous server's maps. Process-boundary restarts are proved separately.
func (r *privacyRouteRig) restart() {
	r.t.Helper()
	handler, _, _, served := newRegisteredTestServer(r.t, r.options)
	r.current.Store(&handler)
	r.handler = handler
	r.server = served
}
