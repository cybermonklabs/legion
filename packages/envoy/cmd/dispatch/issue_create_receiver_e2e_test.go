//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/hosttool"
	cipherstoretest "github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/procgroup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

const receiverMigration = "20261211035406"

// TestIssueCreateReceiverLive drives real binaries and the repository CLI. The earlier server
// alone populates agent_tokens through its API; no store helper migrates this database first.
//
//nolint:paralleltest // the invalid-setting case holds startup to an explicit wall-clock bound.
func TestIssueCreateReceiverLive(t *testing.T) {
	if _, set, _ := testdb.Server(); !set {
		t.Fatalf("%s is required; a skipped run is not a receiver proof", testdb.DatabaseURLEnv)
	}
	for _, setting := range []string{cipherstoretest.DatabaseURLEnv, "ISSUE_CREATE_EVIDENCE_DIR"} {
		if os.Getenv(setting) == "" {
			t.Fatalf("%s is required; a skipped run is not a receiver proof", setting)
		}
	}
	head := openAPILiveBinary(t, "ISSUE_CREATE_DISPATCH_BIN")
	var base string
	if os.Getenv("ISSUE_CREATE_SCOPE_CASE") == "" {
		base = openAPILiveBinary(t, "ISSUE_CREATE_BASE_BIN")
	}
	brokerBinary := openAPILiveBinary(t, "ISSUE_CREATE_BROKER_BIN")
	source := testcheckout.Dir(t)
	root := filepath.Clean(filepath.Join(source, "../../../.."))
	private := t.TempDir()
	if err := os.Chmod(private, 0o700); err != nil {
		t.Fatal("make credential scratch private")
	}
	evidence := os.Getenv("ISSUE_CREATE_EVIDENCE_DIR")
	if err := os.MkdirAll(evidence, 0o755); err != nil {
		t.Fatal("create evidence directory")
	}

	databaseURL := storetest.Empty(t)
	conn, err := pgx.Connect(testwait.Context(t), databaseURL)
	if err != nil {
		t.Fatal("open receiver database for read-only evidence")
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	front := &receiverFront{conn: conn, credentials: map[string]struct{}{}}
	proxy := httptest.NewServer(front)
	t.Cleanup(proxy.Close)
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "receiver-signin"), cookieClientID, cookieClientSecret, proxy.URL+"/auth/callback")
	cluster := oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "receiver-cluster")
	const apiAccount = "system:serviceaccount:receiver:dispatch"
	// The daemon's own account, which registers each pod's session.
	const registrarAccount = "system:serviceaccount:receiver:daemon"
	// The project's one worker account: its controller pod and its issue pods all run as it.
	const roleAccount = "system:serviceaccount:receiver:worker"
	const audience = "receiver-enrollment"
	const exchangeAudience = "receiver-exchange"
	// The daemon names project rcvr's controller pod SandboxName(claim.ControllerToken("rcvr")) and
	// the pod of issue RCVR-1 issueSandboxName("rcvr", "RCVR-1") (packages/daemon's runtime/sandbox).
	issuePod := receiverPod{name: "legion-rcvr-rcvr-1", uid: "0b6c4f9e-2a7d-4e51-9c3b-7f1e8d2a6c40"}
	controllerPod := receiverPod{name: "legion-rcvr-controller", uid: "5d2e8a1c-9f4b-4c37-8e60-3a7b1d9c2f85"}
	mint := func(account, aud string, pod *receiverPod) string {
		claims := cluster.Claims(account, aud)
		issued := time.Now().Add(-5 * time.Second).Unix()
		claims["iat"] = issued
		if pod != nil {
			// A pod's token carries what the API server signs into a token bound to a pod.
			claims["nbf"] = issued
			claims["jti"] = uuid.NewString()
			claims["kubernetes.io"] = receiverPodClaims(account, *pod)
		}
		return cluster.Mint(t, clusterKey, claims)
	}
	apiToken := mint(apiAccount, audience, nil)
	registrarToken := mint(registrarAccount, audience, nil)
	podEnrollment := mint(roleAccount, audience, &issuePod)
	podSubject := mint(roleAccount, exchangeAudience, &issuePod)
	controllerEnrollment := mint(roleAccount, audience, &controllerPod)
	controllerSubject := mint(roleAccount, exchangeAudience, &controllerPod)
	file := func(name, content string) string {
		path := filepath.Join(private, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal("write private receiver input")
		}
		return path
	}
	apiFile := file("dispatch-account", apiToken)
	roleFile := file("role-subject", podSubject)
	controllerFile := file("controller-subject", controllerSubject)
	memory := file("memory.json", `{"secrets":[]}`)
	brokerFront := &receiverFront{credentials: map[string]struct{}{}}
	brokerProxy := httptest.NewServer(brokerFront)
	t.Cleanup(brokerProxy.Close)
	brokerURL := brokerProxy.URL
	brokerDatabase := cipherstoretest.URL(t)
	logs := map[string]*cmdtest.Process{}
	brokerEnv := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + private, "TMPDIR=" + private,
		"BROKER_DATABASE_URL=" + brokerDatabase,
		"BROKER_LISTEN_ADDR=127.0.0.1:0", "BROKER_PUBLIC_URL=" + brokerURL,
		"BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0", "BROKER_DRAIN_SECONDS=0",
		"BROKER_SECRETS_STORE=memory", "BROKER_MEMORY_SECRETS_FILE=" + memory,
		"BROKER_SECRETS_PREFIX=example/receiver/",
		"BROKER_SIGNIN_ISSUER=" + issuer.URL(), "BROKER_SIGNIN_CLIENT_ID=" + cookieClientID,
		"BROKER_SIGNIN_CLIENT_SECRET_FILE=" + file("broker-signin-secret", cookieClientSecret),
		"BROKER_SIGNIN_DOMAIN=example.test",
		"BROKER_MACHINE_LOGIN_URL=http://dispatch.example/credentials/machine", "BROKER_DISPATCH_SIGNIN=on",
		"BROKER_K8S_OIDC_ISSUER=" + cluster.URL(), "BROKER_K8S_OIDC_AUDIENCE=" + audience,
		"BROKER_EXCHANGE_K8S_AUDIENCE=" + exchangeAudience,
		"BROKER_API_ACCOUNTS=dispatch=" + apiAccount,
		"BROKER_SERVICE_LOGINS=receiver-daemon=" + registrarAccount,
		"BROKER_POD_REGISTRARS=" + registrarAccount + "=" + roleAccount,
		// One entry for the shared account, with no fixed session, as every pod of it trades.
		"BROKER_EXCHANGE_ACCOUNTS=" + roleAccount + "=RCVR=" + cookiePerson,
		// Of that account's pods, only the controller's tokens hold issue-create.
		"BROKER_EXCHANGE_ISSUE_CREATE_PODS=" + roleAccount + "=" + controllerPod.name,
		"BROKER_ACCESS_TOKEN_SECONDS=3600",
	}
	startBroker := func(t *testing.T, name string) *cmdtest.Process {
		broker := issueCreateBroker(t, brokerBinary, private, brokerEnv, brokerFront)
		logs["broker-"+name] = broker
		return broker
	}

	settings := map[string]string{
		"DISPATCH_IDENTITY": "cookie", "DISPATCH_SIGNIN_ISSUER": issuer.URL(),
		"DISPATCH_SIGNIN_CLIENT_ID": cookieClientID, "DISPATCH_SIGNIN_CLIENT_SECRET": cookieClientSecret,
		"DISPATCH_SIGNIN_GROUP": cookieGroup, "DISPATCH_INSECURE_COOKIE": "1",
		"DISPATCH_AGENT_SECRETS_URL": brokerURL, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": apiFile,
		"DISPATCH_SERVER_URL": proxy.URL,
	}
	// The harness runs the real production boot: no test hooks, and so no test-only setting the
	// hooks gate, which the shared helper adds for a sized test server (testHookPoolBudget).
	without := []string{"DISPATCH_AGENT_TOKEN", "DISPATCH_IDENTITY_HEADER_TRUSTED", "DISPATCH_TEST_HOOKS", "DISPATCH_TEST_POOL_BUDGET", "DISPATCH_TEST_HORIZON_STALL_AFTER", "DISPATCH_TEST_HORIZON_WARN_EVERY"}
	config := receiverClientConfig{
		Root: root, Private: private, Broker: brokerURL, Person: cookiePerson,
		APIToken: apiToken, RegistrarToken: registrarToken, PodEnrollment: podEnrollment,
		RoleSubjectFile: roleFile, ControllerEnrollment: controllerEnrollment,
		ControllerSubjectFile: controllerFile, Proxy: proxy.URL,
		ScopeCase: os.Getenv("ISSUE_CREATE_SCOPE_CASE"),
	}
	secrets := []string{apiToken, registrarToken, podEnrollment, podSubject, controllerEnrollment, controllerSubject, cookieClientSecret}
	secrets = issueCreateDSNSecrets(secrets, databaseURL, brokerDatabase)
	// Nothing exports raw process logs, even on failure. Check known credentials and token/key
	// shapes before copying the startup output into the public artifact directory.
	t.Cleanup(func() {
		for _, process := range logs {
			receiverStop(t, process)
		}
		all := map[string]struct{}{}
		for _, secret := range secrets {
			all[secret] = struct{}{}
		}
		if kept, err := os.ReadFile(filepath.Join(private, "secrets.json")); err == nil {
			var clientSecrets []string
			if json.Unmarshal(kept, &clientSecrets) != nil {
				t.Error("credential-safety: cannot read private secret inventory; all logs withheld")
				return
			}
			for _, secret := range clientSecrets {
				all[secret] = struct{}{}
			}
		}
		for _, relay := range []*receiverFront{front, brokerFront} {
			relay.mu.Lock()
			for secret := range relay.credentials {
				all[secret] = struct{}{}
			}
			relay.mu.Unlock()
		}
		for name, process := range logs {
			raw := process.Output.String()
			safe := !receiverSecretShape.MatchString(raw)
			for secret := range all {
				if secret != "" && strings.Contains(raw, secret) {
					safe = false
				}
			}
			if !safe {
				t.Errorf("credential-safety: withheld %s startup output", name)
				continue
			}
			if err := os.WriteFile(filepath.Join(evidence, name+".log"), []byte(raw), 0o644); err != nil {
				t.Error("write sanitized startup output")
			}
		}
	})
	start := func(t *testing.T, binary, setting, name string) *dispatchProcess {
		settings["DISPATCH_ISSUE_CREATE_SCOPE"] = setting
		omit := append([]string(nil), without...)
		if setting == "unset" {
			omit = append(omit, "DISPATCH_ISSUE_CREATE_SCOPE")
		}
		p := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: binary, Env: settings, Without: omit})
		logs[name] = p.Process
		t.Cleanup(func() { receiverStop(t, p.Process) })
		// healthyOrGiveUp returns raw logs in its error. This driver deliberately reports only
		// readiness, and exports those logs through the credential check above instead.
		if p.healthyOrGiveUp() != nil {
			t.Fatal("receiver Dispatch did not become ready; raw output withheld")
		}
		front.mu.Lock()
		front.target = p.url("")
		front.mu.Unlock()
		config.Dispatch = p.url("")
		cookie := receiverSignIn(t, proxy.URL, issuer, &secrets)
		config.Cookie = cookie.Name + "=" + cookie.Value
		return p
	}
	if config.ScopeCase != "" {
		startBroker(t, "on")
		start(t, head, "on", "on")
		receiverClient(t, &config, "scope-seed")
		if !t.Failed() {
			receiverClient(t, &config, "scope-matrix")
		}
		return
	}
	baseBroker := startBroker(t, "base")
	old := start(t, base, "unset", "base")
	if applied, err := issueCreateMigrationApplied(t, conn); err != nil || applied {
		t.Fatal("pre-migration: the earlier binary must not carry the issue-create migration")
	}
	receiverClient(t, &config, "seed")
	before := receiverTokenScopes(t, conn)
	if len(before) != 5 {
		t.Fatal("pre-migration: the real token API must populate all five old scope sets")
	}
	receiverEvidence(t, evidence, "token-scopes-before.json", before)
	receiverStop(t, old.Process)
	receiverStop(t, baseBroker)

	for _, setting := range []string{"unset", "off", "on"} {
		t.Run(setting, func(t *testing.T) {
			broker := startBroker(t, setting)
			p := start(t, head, setting, setting)
			if setting == "unset" {
				after := receiverTokenScopes(t, conn)
				receiverEvidence(t, evidence, "token-scopes-after.json", after)
				if applied, err := issueCreateMigrationApplied(t, conn); err != nil || !applied {
					t.Fatal("migration: the receiver did not apply the issue-create migration")
				}
				if !reflect.DeepEqual(before, after) {
					t.Error("ASSERT migration-preserves-every-token-scope: before and after differ")
				} else {
					t.Log("ASSERT migration-preserves-every-token-scope PASS")
				}
			}
			config.Setting = setting
			receiverClient(t, &config, "matrix")
			receiverStop(t, p.Process)
			receiverStop(t, broker)
		})
	}

	t.Run("yes", func(t *testing.T) {
		broker := startBroker(t, "yes")
		defer receiverStop(t, broker)
		settings["DISPATCH_ISSUE_CREATE_SCOPE"] = "yes"
		p := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: head, Env: settings, Without: without})
		logs["yes"] = p.Process
		timer := time.NewTimer(15 * time.Second)
		defer timer.Stop()
		select {
		case <-p.Exited:
			if p.Cmd.ProcessState.ExitCode() == 0 || !strings.Contains(p.Output.String(), "DISPATCH_ISSUE_CREATE_SCOPE") || strings.Contains(p.Output.String(), p.listeningLine()) {
				t.Error("ASSERT yes-refuses-before-serving: want nonzero exit naming DISPATCH_ISSUE_CREATE_SCOPE and no listening line")
			} else {
				t.Log("ASSERT yes-refuses-before-serving PASS bound=15s")
			}
		case <-timer.C:
			_ = p.Cmd.Process.Kill()
			<-p.Exited
			t.Error("ASSERT yes-refuses-before-serving: startup did not terminate within 15s")
		}
	})
}

func receiverStop(t *testing.T, process *cmdtest.Process) {
	t.Helper()
	select {
	case <-process.Exited:
		return
	default:
	}
	_ = process.Cmd.Process.Signal(syscall.SIGTERM)
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case <-process.Exited:
	case <-timer.C:
		_ = process.Cmd.Process.Kill()
		<-process.Exited
		t.Error("receiver process did not stop within 30s; raw output withheld")
	}
}

var receiverSecretShape = regexp.MustCompile(`-----BEGIN .*PRIVATE KEY-----|eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+|(?:dsp_|dpat_|dst_)[A-Za-z0-9_-]{20,}`)

// issueCreateDSNSecrets keeps short passwords in DSN context, and long ones bare as well.
func issueCreateDSNSecrets(secrets []string, dsns ...string) []string {
	for _, dsn := range dsns {
		database, err := url.Parse(dsn)
		if err != nil || database.User == nil {
			continue
		}
		if password, ok := database.User.Password(); ok && password != "" {
			secrets = append(secrets, database.User.String()+"@", "password="+password)
			if len(password) >= 8 {
				secrets = append(secrets, password)
			}
		}
	}
	return secrets
}

func receiverSignIn(t *testing.T, origin string, issuer *oidctest.Issuer, secrets *[]string) *http.Cookie {
	t.Helper()
	issuer.SignInAs(map[string]any{"sub": "receiver-person", "cognito:username": "ExampleIdP_" + cookiePerson, "cognito:groups": []string{cookieGroup}, "identities": []map[string]any{{"providerName": "ExampleIdP"}}})
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(target string, cookie *http.Cookie) *http.Response {
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, target, nil)
		if err != nil {
			t.Fatal("real sign-in: construct request (URL withheld)")
		}
		if cookie != nil {
			request.AddCookie(cookie)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal("real sign-in: request failed (URL and diagnostic withheld)")
		}
		return response
	}
	started := get(origin+"/auth/start", nil)
	defer started.Body.Close()
	var state *http.Cookie
	for _, cookie := range started.Cookies() {
		if cookie.Name == "dispatch_oauth_state" {
			state = cookie
		}
	}
	if started.StatusCode != 302 || state == nil {
		t.Fatal("real sign-in: no authorization redirect and state cookie")
	}
	*secrets = append(*secrets, state.Value)
	authorized := get(started.Header.Get("Location"), nil)
	defer authorized.Body.Close()
	redirect, err := url.Parse(authorized.Header.Get("Location"))
	if err != nil || authorized.StatusCode != 302 || redirect == nil {
		t.Fatal("real sign-in: provider supplied no callback (URL withheld)")
	}
	code, returned := redirect.Query().Get("code"), redirect.Query().Get("state")
	if code == "" || returned == "" {
		t.Fatal("real sign-in: provider callback has no code or state")
	}
	*secrets = append(*secrets, code, returned)
	callback := get(redirect.String(), state)
	defer callback.Body.Close()
	for _, cookie := range callback.Cookies() {
		if cookie.Name == "dsession" && cookie.Value != "" {
			*secrets = append(*secrets, cookie.Value)
			return cookie
		}
	}
	t.Fatalf("real sign-in: callback status %d, no session cookie (body withheld)", callback.StatusCode)
	return nil
}

type receiverScopeRow struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Scopes []string `json:"scopes"`
}

func issueCreateMigrationApplied(t *testing.T, conn *pgx.Conn) (bool, error) {
	t.Helper()
	var applied bool
	err := conn.QueryRow(t.Context(), "select exists (select 1 from schema_migrations where version::text = $1)", receiverMigration).Scan(&applied)
	return applied, err
}

func receiverTokenScopes(t *testing.T, conn *pgx.Conn) []receiverScopeRow {
	t.Helper()
	rows, err := conn.Query(t.Context(), "select id::text, name, scopes from agent_tokens order by id")
	if err != nil {
		t.Fatal("read every stored token scope set")
	}
	defer rows.Close()
	result := []receiverScopeRow{}
	for rows.Next() {
		var row receiverScopeRow
		if rows.Scan(&row.ID, &row.Name, &row.Scopes) != nil {
			t.Fatal("decode stored token scopes")
		}
		result = append(result, row)
	}
	if rows.Err() != nil {
		t.Fatal("finish stored token scopes read")
	}
	return result
}

func receiverEvidence(t *testing.T, directory, name string, value any) {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil || os.WriteFile(filepath.Join(directory, name), raw, 0o644) != nil {
		t.Fatal("write receiver evidence")
	}
	t.Logf("%s: %s", name, raw)
}

type receiverClientConfig struct {
	Root                  string `json:"root"`
	Private               string `json:"private"`
	Dispatch              string `json:"dispatch"`
	Proxy                 string `json:"proxy"`
	Broker                string `json:"broker"`
	Person                string `json:"person"`
	Cookie                string `json:"cookie"`
	APIToken              string `json:"apiToken"`
	RegistrarToken        string `json:"registrarToken"`
	PodEnrollment         string `json:"podEnrollment"`
	RoleSubjectFile       string `json:"roleSubjectFile"`
	ControllerEnrollment  string `json:"controllerEnrollment"`
	ControllerSubjectFile string `json:"controllerSubjectFile"`
	Setting               string `json:"setting,omitempty"`
	ScopeCase             string `json:"scopeCase,omitempty"`
}

// receiverPod is one pod of the shared worker account, by the name and uid its tokens carry.
type receiverPod struct{ name, uid string }

// receiverPodClaims is the kubernetes.io claim the Kubernetes API server writes into a token bound
// to pod (pkg/serviceaccount's Claims, with ServiceAccountTokenPodNodeInfo on), so the broker reads
// the pod's name where it reads a real pod's. account is system:serviceaccount:<namespace>:<name>.
func receiverPodClaims(account string, pod receiverPod) map[string]any {
	parts := strings.SplitN(account, ":", 4)
	return map[string]any{
		"namespace":      parts[2],
		"serviceaccount": map[string]any{"name": parts[3], "uid": "3c9a7e52-6b1d-4f08-a2e4-9d5c1b7f6e03"},
		"pod":            map[string]any{"name": pod.name, "uid": pod.uid},
		"node":           map[string]any{"name": "receiver-node", "uid": "8e4b2d6f-1a3c-4b59-b7d0-2f6e9a1c5d38"},
	}
}

func receiverClient(t *testing.T, config *receiverClientConfig, mode string) {
	t.Helper()
	issueCreateClient(t, config.Root, config.Private, "issue-create-receiver.ts", config, mode)
}

// issueCreateClient runs either real-process proof's client with private input and structured
// output. Neither a runtime error nor a parser error may print the child's raw diagnostics.
func issueCreateClient(t *testing.T, root, private, script string, config any, mode string) {
	t.Helper()
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal("encode private driver input")
	}
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatalf("the real-process proof's client runs under bun: %v", err)
	}
	cmd := exec.CommandContext(testwait.Context(t), bun, filepath.Join(root, "scripts/e2e", script), mode)
	cmd.Dir = root
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + private, "TMPDIR=" + private}
	cmd.Stdin = bytes.NewReader(raw)
	procgroup.Prepare(cmd)
	cmd.WaitDelay = testwait.CleanupShare
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	output, runErr := cmd.Output() // stderr stays private, including runtime diagnostics.
	if cmd.Process != nil {
		procgroup.KillLeft(cmd.Process.Pid)
	}
	if !issueCreateOutputSafe(private, output) {
		t.Error("credential-safety: client output withheld")
		return
	}
	// Accept only the driver's structured, credential-free records; never print arbitrary child output.
	for _, line := range bytes.Split(bytes.TrimSpace(output), []byte("\n")) {
		var record struct {
			Assertion string          `json:"assertion"`
			OK        bool            `json:"ok"`
			Evidence  json.RawMessage `json:"evidence"`
		}
		if json.Unmarshal(line, &record) != nil || record.Assertion == "" {
			t.Error("receiver client emitted an invalid evidence record; output withheld")
			continue
		}
		t.Logf("ASSERT %s ok=%t %s", record.Assertion, record.OK, record.Evidence)
		if !record.OK {
			t.Errorf("ASSERT %s FAIL", record.Assertion)
		}
	}
	if runErr != nil {
		t.Error("real receiver client exited nonzero; see the named assertions (raw output withheld)")
	}
}

// issueCreateOutputSafe checks opaque credentials as well as recognizable token/key forms.
// A minted token's prefix is private too, including a token unexpectedly minted by a control.
func issueCreateOutputSafe(private string, output []byte) bool {
	if receiverSecretShape.Match(output) {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(private, "secrets.json"))
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	var secrets []string
	if json.Unmarshal(raw, &secrets) != nil {
		return false
	}
	for _, secret := range secrets {
		if secret != "" && bytes.Contains(output, []byte(secret)) {
			return false
		}
	}
	return true
}

type receiverCreateResult struct {
	Status     int    `json:"status"`
	Code       string `json:"code"`
	NamesScope bool   `json:"names_scope"`
	Path       string `json:"path"`
}

// receiverFront records the actual CLI's wire status, without changing its authentication.
// The two local evidence reads expose only statuses and table counts, never request headers.
type receiverFront struct {
	mu          sync.Mutex
	target      string
	conn        *pgx.Conn
	creates     []receiverCreateResult
	credentials map[string]struct{}
}

var receiverProxyClient = &http.Client{
	Timeout:       60 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (f *receiverFront) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/__receiver/creates" {
		f.mu.Lock()
		creates := append([]receiverCreateResult(nil), f.creates...)
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(creates)
		return
	}
	if r.URL.Path == "/__receiver/counts" {
		var issues, issueLinks, graphNodes, graphTuples, events, issueExternalLinks int64
		if f.conn.QueryRow(r.Context(), `
			select (select count(*) from issues),
			       (select count(*) from issue_links),
			       (select count(*) from graph_nodes),
			       (select count(*) from graph_tuples),
			       (select count(*) from events),
			       (select count(*) from issue_external_links)
		`).Scan(&issues, &issueLinks, &graphNodes, &graphTuples, &events, &issueExternalLinks) != nil {
			http.Error(w, "count failed", 500)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]int64{
			"issues":               issues,
			"issue_links":          issueLinks,
			"graph_nodes":          graphNodes,
			"graph_tuples":         graphTuples,
			"events":               events,
			"issue_external_links": issueExternalLinks,
		})
		return
	}
	f.mu.Lock()
	target := f.target
	if authorization := strings.Fields(r.Header.Get("Authorization")); len(authorization) == 2 {
		f.credentials[authorization[1]] = struct{}{}
	}
	f.mu.Unlock()
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target+r.URL.RequestURI(), r.Body)
	if err != nil {
		http.Error(w, "proxy request failed", 502)
		return
	}
	req.Header = r.Header.Clone()
	response, err := receiverProxyClient.Do(req)
	if err != nil {
		http.Error(w, "proxy upstream failed", 502)
		return
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		http.Error(w, "proxy response failed", 502)
		return
	}
	var captured []string
	var credentialAnswer map[string]json.RawMessage
	if json.Unmarshal(raw, &credentialAnswer) == nil {
		for _, field := range []string{"access_token", "refresh_token", "device_code", "user_code", "token"} {
			var value string
			if json.Unmarshal(credentialAnswer[field], &value) == nil && value != "" {
				captured = append(captured, value)
			}
		}
	}
	var createEntry receiverCreateResult
	isCreate := r.Method == "POST" && (r.URL.Path == "/api/v1/issues" || r.URL.Path == "/api/v2/issues")
	if isCreate {
		var body struct {
			Code   string `json:"code"`
			Error  string `json:"error"`
			Detail string `json:"detail"`
		}
		_ = json.Unmarshal(raw, &body)
		createEntry = receiverCreateResult{Status: response.StatusCode, Code: body.Code, NamesScope: strings.Contains(body.Error+body.Detail, "issue-create"), Path: r.URL.Path}
	}
	if len(captured) > 0 || isCreate {
		f.mu.Lock()
		for _, credential := range captured {
			f.credentials[credential] = struct{}{}
		}
		if isCreate {
			f.creates = append(f.creates, createEntry)
		}
		f.mu.Unlock()
	}
	for key, values := range response.Header {
		w.Header()[key] = values
	}
	w.WriteHeader(response.StatusCode)
	_, _ = w.Write(raw)
}

// issueCreateBroker is the socket-reporting real broker startup shared by the two live proofs.
func issueCreateBroker(t *testing.T, binary, private string, env []string, front *receiverFront) *cmdtest.Process {
	t.Helper()
	cmd := exec.Command(binary)
	cmd.Dir, cmd.Env = private, env
	broker := cmdtest.Start(t, "receiver broker", cmd)
	var target string
	testwait.Until(t, "the real broker to report its bound socket", func() (bool, bool) {
		for _, line := range strings.Split(broker.Output.String(), "\n") {
			var record struct {
				Message string `json:"message"`
				Addr    string `json:"addr"`
			}
			if json.Unmarshal([]byte(line), &record) == nil && record.Message == "broker listening" {
				target = "http://" + record.Addr
			}
		}
		select {
		case <-broker.Exited:
			t.Fatal("real broker exited before readiness; raw output withheld")
		default:
		}
		return target != "", target != ""
	})
	front.mu.Lock()
	front.target = target
	front.mu.Unlock()
	t.Cleanup(func() { receiverStop(t, broker) })
	return broker
}
