// cmd/cipherd/airlock_scope_token_e2e_test.go
// One GitHub scope's token, shared by the airlock releases of two agent sessions, through the real
// surface (INFRA-3663, design 5.2; cybermonklabs/legion#10002): the compiled broker, two pod
// sessions enrolled as the Legion daemon enrols a worker pod, and the client each session runs,
// agent-secrets, with the real gh as its command (`agent-secrets GITHUB_READ -- gh api ...`). gh
// reaches api.github.com through the broker's airlock proxy, which BROKER_AIRLOCK_TEST_RESOLVE
// sends to a TLS stand-in GitHub (proxyrulestest.GitHubStand); the broker's github-app minter mints
// at the same stand over plain HTTP (BROKER_AIRLOCK_TEST_GITHUB_API_BASE), so a token minted there
// is a token the API route knows. The stand answers the commits route 304 only to the token it gave
// the ETag to, so a 304 under the second session's grant proves both grants' calls carried one
// token.
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// scopeE2ERepository is the repository the sessions read; the stand's installation reaches it.
	scopeE2ERepository = "/repos/acme-org/widgets"
	// scopeE2ERefusedPath is a read the stand answers 401 whatever token it carries, as GitHub
	// answers a call 401 for a reason of the call's own while the token still works.
	scopeE2ERefusedPath = scopeE2ERepository + "/refused"
	// scopeE2EDropLine is the broker's line once it has dropped a scope's token GitHub confirmed
	// ended (the proxy's scopeTokenDroppedMessage).
	scopeE2EDropLine = "airlock: GitHub ended a scope's token, which the broker dropped"
	// scopeE2EGrace is longer than the broker's MintedGrace (10 s), within which it never asks
	// GitHub whether a token it refused still works.
	scopeE2EGrace = 11 * time.Second
)

// scopeE2ECall is one call the TLS stand-in GitHub answered: its path, the token it carried, the
// If-None-Match it sent and the status the stand answered.
type scopeE2ECall struct {
	path, token, ifNoneMatch string
	status                   int
}

// statusRecorder keeps the status an Answer wrote.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

// scopeE2E is the rig: the compiled broker, the stand-in GitHub on its two services, the compiled
// agent-secrets, the gh it runs and the broker's database.
type scopeE2E struct {
	t                  *testing.T
	broker             *brokerProcess
	db                 *pgx.Conn
	stand              *proxyrulestest.GitHubStand
	minting, api       *proxyrulestest.Service
	cli, gh, base, cfg string
	pods               podBroker
	by                 launcher

	mu    sync.Mutex
	calls []scopeE2ECall
}

// ghBinary is the real gh: LEGION_GH_PATH where a Legion pod names it, else the gh on PATH.
func ghBinary(t *testing.T) string {
	t.Helper()
	if path := os.Getenv("LEGION_GH_PATH"); path != "" {
		return path
	}
	path, err := exec.LookPath("gh")
	if err != nil {
		t.Fatalf("this row runs the real gh as the session's command, and none is on PATH: %v", err)
	}
	return path
}

func startScopeE2E(t *testing.T) *scopeE2E {
	t.Helper()
	s := &scopeE2E{t: t, gh: ghBinary(t), cli: buildAgentSecrets(t), cfg: t.TempDir()}
	// Two installations, as production's GITHUB_READ names three accounts (agent-infra
	// broker/profiles.json): a value-token profile of several accounts takes --target ACCOUNT, and
	// the scope is that account's.
	s.stand = proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme-org": 7, "other-org": 8}, DistinctTokens: true})
	var err error
	if s.minting, err = proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true}); err != nil {
		t.Fatalf("start the stand-in GitHub the broker mints at: %v", err)
	}
	t.Cleanup(s.minting.Close)
	s.minting.AnswerWith(s.stand.Answer)
	if s.api, err = proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{"api.github.com"}}); err != nil {
		t.Fatalf("start the stand-in GitHub the proxy carries calls to: %v", err)
	}
	t.Cleanup(s.api.Close)
	s.api.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		recorder := &statusRecorder{ResponseWriter: w}
		if seen.Path == scopeE2ERefusedPath {
			recorder.WriteHeader(http.StatusUnauthorized)
			_, _ = recorder.Write([]byte(`{"message": "Bad credentials"}`))
		} else {
			s.stand.Answer(recorder, r, seen)
		}
		token, _ := strings.CutPrefix(seen.Header.Get("Authorization"), "token ")
		token, _ = strings.CutPrefix(token, "Bearer ")
		s.mu.Lock()
		s.calls = append(s.calls, scopeE2ECall{path: seen.Path, token: token, ifNoneMatch: seen.Header.Get("If-None-Match"), status: recorder.status})
		s.mu.Unlock()
		return true
	})
	caFile := filepath.Join(t.TempDir(), "github-ca.pem")
	if err := os.WriteFile(caFile, s.api.Authority().CertificatePEM(), 0o600); err != nil {
		t.Fatal(err)
	}

	value, err := json.Marshal(policytest.TypeValue(policy.TypeGitHubApp))
	if err != nil {
		t.Fatal(err)
	}
	secretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	writeWhole(t, secretsFile, `{"secrets": [{"name": "`+testSecretsPrefix+`scope-app",
		"tags": {"owner": "`+rereadService+`", "tier": "agent", "`+policy.TagType+`": "`+policy.TypeGitHubApp+`", "`+policy.TagGitHubOwners+`": "acme-org other-org", "`+policy.TagProxy+`": "github"},
		"value": `+string(value)+`}]}`)
	kinds := `[{"name": "github", "hosts": ["api.github.com"], "headers": ["Authorization"], "variables": ["GH_TOKEN", "GITHUB_TOKEN"], "ways": ["swap", "mint"]}]`
	// Production's shape: a value-token profile of several accounts naming no repositories, not the
	// project form ("repositories": "project"), which no profile of broker/profiles.json uses.
	profile := `{"name": "GITHUB_READ", "source": "SCOPE_APP", "github": {"accounts": ["acme-org", "other-org"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}}`

	databaseURL := storetest.URL(t)
	issuer := oidctest.New(t)
	podKey := issuer.PublishKey(t, "signing-key")
	certFile, keyFile := airlockCAFiles(t)
	s.broker = startBroker(t, brokerOptions{Env: []string{
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + secretsFile,
		"BROKER_K8S_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + rereadPodAudience,
		"BROKER_SERVICE_LOGINS=" + rereadService + "=" + rereadLoginAccount,
		"BROKER_SERVICES=" + rereadService + "=" + rereadPodAccount,
		// Port 0: a broker on the memory store hands each release the address its proxy bound.
		"BROKER_AIRLOCK_PROXY_URL=http://127.0.0.1:0",
		"BROKER_AIRLOCK_CA_CERT_FILE=" + certFile,
		"BROKER_AIRLOCK_CA_KEY_FILE=" + keyFile,
		"BROKER_AIRLOCK_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_AIRLOCK_TEST_RESOLVE=api.github.com=" + s.api.Addr(),
		"BROKER_AIRLOCK_TEST_DIAL_ALLOW=api.github.com:443",
		"BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE=" + caFile,
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE=" + s.minting.URL(),
		"BROKER_PROFILES_FILE=" + profilesFile(t, policytest.KindsFileOf(kinds, profile)),
	}})
	requireHealthy(t, s.broker.Addr)
	s.base = "http://" + s.broker.Addr
	s.db = connectToBroker(t, databaseURL)
	s.pods = podBroker{t: t, base: s.base, issuer: issuer, key: podKey, audience: rereadPodAudience}
	s.by = s.pods.logIn(rereadService, rereadLoginAccount)
	return s
}

// session enrols one pod of the service, as the Legion daemon enrols a worker pod, its key made by
// the real agent-secrets keygen.
func (s *scopeE2E) session(podUID string) requesterSession {
	s.t.Helper()
	return enrolCLIPod(s.t, s.cli, s.pods, s.by, rereadService, rereadPodAccount, podUID)
}

// ghAPI runs `agent-secrets GITHUB_READ -- gh api <path>` as session.
func (s *scopeE2E) ghAPI(session requesterSession, path string) ranAtStart {
	s.t.Helper()
	env := append(agentSecretsEnv(s.base, session.keyDir),
		"GH_CONFIG_DIR="+s.cfg, "GH_HOST=github.com", "GH_NO_UPDATE_NOTIFIER=1", "GH_PROMPT_DISABLED=1", "NO_COLOR=1")
	ran := runAtStart(s.t, "agent-secrets GITHUB_READ --target acme-org -- gh api "+path, s.cli, env,
		"GITHUB_READ", "--target", "acme-org", "--reason", "read the repository's commits", "--", s.gh, "api", strings.TrimPrefix(path, "/"))
	s.t.Logf("$ agent-secrets GITHUB_READ -- gh api %s (as %s)\n< exit %d\n< stdout: %s\n< stderr: %s", path, session.name, ran.exit, ran.stdout, ran.stderr)
	return ran
}

// revoke runs `agent-secrets revoke <grantID>` as session.
func (s *scopeE2E) revoke(session requesterSession, grantID string) {
	s.t.Helper()
	ran := runAtStart(s.t, "agent-secrets revoke", s.cli, agentSecretsEnv(s.base, session.keyDir), "revoke", grantID)
	s.t.Logf("$ agent-secrets revoke %s (as %s)\n< exit %d\n< stdout: %s\n< stderr: %s", grantID, session.name, ran.exit, ran.stdout, ran.stderr)
	if ran.exit != 0 {
		s.t.Fatalf("agent-secrets revoke %s exited %d: %s", grantID, ran.exit, ran.output())
	}
}

// requests counts the minting stand's requests of method whose path is path, or ends in it when
// suffix is set.
func (s *scopeE2E) requests(method, path string, suffix bool) int {
	n := 0
	for _, seen := range s.minting.Requests() {
		if seen.Method == method && (seen.Path == path || suffix && strings.HasSuffix(seen.Path, path)) {
			n++
		}
	}
	return n
}

func (s *scopeE2E) mints() int { return s.requests(http.MethodPost, "/access_tokens", true) }
func (s *scopeE2E) confirms() int {
	return s.requests(http.MethodGet, "/installation/repositories", false)
}

// revokes counts GitHub's revoke of an installation token at either stand.
func (s *scopeE2E) revokes() int {
	n := s.requests(http.MethodDelete, "/installation/token", false)
	for _, seen := range s.api.Requests() {
		if strings.EqualFold(seen.Path, "/installation/token") {
			n++
		}
	}
	return n
}

// apiCalls is every call the TLS stand answered so far.
func (s *scopeE2E) apiCalls() []scopeE2ECall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]scopeE2ECall(nil), s.calls...)
}

// grantOf is the one grant the session holds (agent-secrets reuses a live grant across a session's
// commands).
func (s *scopeE2E) grantOf(session requesterSession) string {
	s.t.Helper()
	var ids []string
	rows, err := s.db.Query(testwait.Context(s.t), `select id::text from grants where enrollment_id = $1 order by created_at`, session.enrollmentID)
	if err != nil {
		s.t.Fatalf("read %s's grants: %v", session.name, err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			s.t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if rows.Err() != nil || len(ids) != 1 {
		s.t.Fatalf("%s holds the grants %v (%v); want one", session.name, ids, rows.Err())
	}
	return ids[0]
}

// grantUsed counts grantID's grant.used rows, those of the proxy's releases (airlock) and all.
func (s *scopeE2E) grantUsed(grantID string) (airlock, all int) {
	s.t.Helper()
	if err := s.db.QueryRow(testwait.Context(s.t), `select count(*) filter (where detail->>'airlock' = 'true'), count(*)
		from audit where kind = 'grant.used' and grant_id = $1`, grantID).Scan(&airlock, &all); err != nil {
		s.t.Fatalf("count grant %s's grant.used rows: %v", grantID, err)
	}
	return airlock, all
}

// dropLines counts the broker's scopeE2EDropLine lines so far.
func (s *scopeE2E) dropLines() int {
	return len(recordsWith(s.broker.Log(), scopeE2EDropLine, nil))
}

// within waits up to bound for ok, polling, and answers whether it held.
func within(bound time.Duration, ok func() bool) bool {
	for end := time.Now().Add(bound); ; time.Sleep(100 * time.Millisecond) {
		if ok() {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// TestTwoAgentSessionsOfOneGitHubScopeShareOneTokenThroughTheCompiledBroker: two pod sessions each
// run `agent-secrets GITHUB_READ -- gh api` of one repository's commits, so each holds a grant of
// one value-token scope (one App value, one account, the same permissions and repositories).
//
//   - The broker mints one installation token for the two sessions' releases and the proxy's
//     release of each grant; both gh calls reach GitHub under it, and the second session's call of
//     the path the first read is sent with the first call's ETag and answered 304, while gh gets
//     the commits. Each grant still writes its own grant.used row of the proxy's release.
//   - The first session revokes its grant; the second session's next call still carries the same
//     token, and GitHub is asked to revoke no token.
//   - GitHub ends the token (an App uninstalled and installed again). The second session's next
//     call is answered 401; the broker asks GitHub once whether the token works, GitHub answers
//     401 too, and the broker drops it: the call after that is served a token minted anew.
//   - GitHub answers a call 401 for a reason of the call's own while the token works. The broker
//     asks GitHub, which answers 200, and drops nothing: the next call carries the same token and
//     nothing is minted.
//
// The named revert (main before the change): every release mints and gives its token back, so the
// two sessions' releases and the proxy's two mint four tokens, the two calls carry two tokens and
// the second carries no ETag, and the session releases' tokens are revoked.
func TestTwoAgentSessionsOfOneGitHubScopeShareOneTokenThroughTheCompiledBroker(t *testing.T) {
	t.Parallel()
	s := startScopeE2E(t)
	one, two := s.session("scope-pod-one"), s.session("scope-pod-two")
	commits := scopeE2ERepository + "/commits"
	served := func(ran ranAtStart) bool {
		return ran.exit == 0 && strings.Contains(ran.stdout, proxyrulestest.GitHubCommitSHA)
	}

	// Two sessions' grants of one scope.
	if ran := s.ghAPI(one, commits); !served(ran) {
		t.Fatalf("the first session's gh api %s exited %d: %s; want 0 and the commits", commits, ran.exit, ran.output())
	}
	// The scope's token was minted during that run, so its quiet period ends within the grace.
	minted := time.Now()
	if ran := s.ghAPI(two, commits); !served(ran) {
		t.Fatalf("the second session's gh api %s exited %d: %s; want 0 and the commits", commits, ran.exit, ran.output())
	}
	firstGrant, secondGrant := s.grantOf(one), s.grantOf(two)
	if firstGrant == secondGrant {
		t.Fatalf("the two sessions hold one grant, %s; want one each", firstGrant)
	}
	if got := s.mints(); got != 1 {
		t.Errorf("two sessions' releases of one scope and the proxy's release of each grant minted %d tokens; want one", got)
	}
	calls := s.apiCalls()
	if len(calls) != 2 {
		t.Fatalf("GitHub answered the calls %v; want the two sessions' reads", calls)
	}
	scopeToken := calls[0].token
	if scopeToken == "" || calls[1].token != scopeToken {
		t.Errorf("the two sessions' reads reached GitHub as %v; want both under the scope's one token", calls)
	}
	if calls[0].status != http.StatusOK || calls[1].ifNoneMatch == "" || calls[1].status != http.StatusNotModified {
		t.Errorf("the two sessions' reads reached GitHub as %v; want the first answered 200, and the second sent with the first's ETag and answered 304", calls)
	}
	for _, grant := range []struct{ session, id string }{{one.name, firstGrant}, {two.name, secondGrant}} {
		if airlock, all := s.grantUsed(grant.id); airlock != 1 || all < 2 {
			t.Errorf("%s's grant %s has %d grant.used rows of the proxy's release and %d in all; want one of the proxy's own release, beside the session's", grant.session, grant.id, airlock, all)
		}
	}

	// One grant revoked: the other's next call carries the same token, and nothing is revoked at
	// GitHub.
	s.revoke(one, firstGrant)
	if ran := s.ghAPI(two, commits); !served(ran) {
		t.Errorf("the second session's gh api %s after the first's grant was revoked exited %d: %s; want 0 and the commits", commits, ran.exit, ran.output())
	}
	calls = s.apiCalls()
	if last := calls[len(calls)-1]; last.token != scopeToken {
		t.Errorf("after the first grant was revoked the second session's read reached GitHub as %v; want it under the scope's token", last)
	}
	if got := s.revokes(); got != 0 {
		t.Errorf("GitHub was asked to revoke %d installation tokens; want none", got)
	}
	if got := s.mints(); got != 1 {
		t.Errorf("after the revoke %d tokens were minted over the row; want still one", got)
	}

	// GitHub ends the token, as an App uninstalled and installed again does: a refusal the
	// broker's confirm agrees with drops it, and the next call is served a token minted anew.
	time.Sleep(time.Until(minted.Add(scopeE2EGrace)))
	s.stand.EndTokens()
	before := len(s.apiCalls())
	if ran := s.ghAPI(two, commits); ran.exit == 0 || !strings.Contains(ran.output(), "401") {
		t.Errorf("the second session's gh api %s after GitHub ended the token exited %d: %s; want GitHub's 401", commits, ran.exit, ran.output())
	}
	if !within(30*time.Second, func() bool { return s.dropLines() == 1 }) {
		t.Errorf("the broker logged %d %q lines after GitHub refused the ended token; want one", s.dropLines(), scopeE2EDropLine)
	}
	if got := s.confirms(); got != 1 {
		t.Errorf("the broker asked GitHub %d times whether the ended token works; want once", got)
	}
	if ran := s.ghAPI(two, commits); !served(ran) {
		t.Errorf("the second session's gh api %s after the drop exited %d: %s; want 0 and the commits under a token minted anew", commits, ran.exit, ran.output())
	}
	renewed := time.Now()
	calls = s.apiCalls()
	for _, refused := range calls[before : len(calls)-1] {
		if refused.token != scopeToken || refused.status != http.StatusUnauthorized {
			t.Errorf("after GitHub ended the token it answered %v; want the ended scope token answered 401", refused)
		}
	}
	newToken := calls[len(calls)-1].token
	if newToken == scopeToken || calls[len(calls)-1].status != http.StatusOK {
		t.Errorf("the read after the drop reached GitHub as %v; want a new token, answered 200", calls[len(calls)-1])
	}
	if got := s.mints(); got != 2 {
		t.Errorf("%d tokens were minted over the row after the drop; want two, the first and the one minted anew", got)
	}

	// A refusal the confirm contradicts: GitHub answers a call 401 for a reason of the call's own
	// and honours the token when the broker asks. Nothing is dropped and nothing minted.
	time.Sleep(time.Until(renewed.Add(scopeE2EGrace)))
	if ran := s.ghAPI(two, scopeE2ERefusedPath); ran.exit == 0 || !strings.Contains(ran.output(), "401") {
		t.Errorf("the second session's gh api %s exited %d: %s; want GitHub's 401", scopeE2ERefusedPath, ran.exit, ran.output())
	}
	if !within(30*time.Second, func() bool { return s.confirms() == 2 }) {
		t.Errorf("the broker asked GitHub %d times over the row whether a token works; want twice, once for this refusal", s.confirms())
	}
	// The confirm answered; its answer is acted on before the confirm call returns.
	time.Sleep(2 * time.Second)
	if got := s.dropLines(); got != 1 {
		t.Errorf("the broker logged %d %q lines over the row; want still one: GitHub honours the token", got, scopeE2EDropLine)
	}
	if ran := s.ghAPI(two, commits); !served(ran) {
		t.Errorf("the second session's gh api %s after the contradicted refusal exited %d: %s; want 0 and the commits", commits, ran.exit, ran.output())
	}
	calls = s.apiCalls()
	if refused := calls[len(calls)-2]; refused.path != scopeE2ERefusedPath || refused.token != newToken {
		t.Errorf("the refused read reached GitHub as %v; want %s under the token minted anew", refused, scopeE2ERefusedPath)
	}
	// The proxy holds the commits the read after the drop stored under the new token, so this read
	// goes out with that read's ETag: GitHub honours the token and answers 304.
	if last := calls[len(calls)-1]; last.token != newToken || (last.status != http.StatusOK && last.status != http.StatusNotModified) {
		t.Errorf("the read after the contradicted refusal reached GitHub as %v; want the same token, honoured (200, or 304 on the ETag the read after the drop stored)", last)
	}
	if got := s.mints(); got != 2 {
		t.Errorf("%d tokens were minted over the row; want still two", got)
	}
	if got := s.revokes(); got != 0 {
		t.Errorf("GitHub was asked to revoke %d installation tokens over the row; want none", got)
	}
}

// String names a call for a failure message without its token.
func (c scopeE2ECall) String() string {
	return fmt.Sprintf("%s (token %d bytes, If-None-Match %q) -> %d", c.path, len(c.token), c.ifNoneMatch, c.status)
}
