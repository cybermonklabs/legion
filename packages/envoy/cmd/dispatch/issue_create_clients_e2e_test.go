//go:build e2e

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	cipherstoretest "github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

type issueCreateClientsConfig struct {
	Root       string `json:"root"`
	Private    string `json:"private"`
	Proxy      string `json:"proxy"`
	Broker     string `json:"broker"`
	Person     string `json:"person"`
	Cookie     string `json:"cookie"`
	APIToken   string `json:"apiToken"`
	CLIRoot    string `json:"cliRoot"`
	OldCLI     string `json:"oldCLI"`
	Chromium   string `json:"chromium"`
	BrowserTmp string `json:"browserTmp"`
	Evidence   string `json:"evidence"`
	Issuer     string `json:"issuer"`
}

// TestIssueCreateClientsLive is the real-process/browser client proof. Only external identity
// providers are fixtures. All grants, mints, edits and creates go through the running products.
func TestIssueCreateClientsLive(t *testing.T) {
	// Serial: this proof upgrades one database and drives one browser cookie context.
	for _, name := range []string{storetest.DatabaseURLEnv, cipherstoretest.DatabaseURLEnv, "ISSUE_CREATE_CLIENTS_EVIDENCE_DIR", "ISSUE_CREATE_WEB_DIST", "ISSUE_CREATE_CLI_ROOT", "ISSUE_CREATE_BROWSER_TMPDIR"} {
		if os.Getenv(name) == "" {
			t.Fatalf("%s is required; a skipped run is not a client proof", name)
		}
	}
	head := openAPILiveBinary(t, "ISSUE_CREATE_DISPATCH_BIN")
	base := openAPILiveBinary(t, "ISSUE_CREATE_BASE_BIN")
	brokerBinary := openAPILiveBinary(t, "ISSUE_CREATE_BROKER_BIN")
	oldCLI := openAPILiveBinary(t, "ISSUE_CREATE_OLD_CLI")
	chromium := openAPILiveBinary(t, "ISSUE_CREATE_CHROMIUM")
	root := filepath.Clean(filepath.Join(testcheckout.Dir(t), "../../../.."))
	private := t.TempDir()
	if os.Chmod(private, 0o700) != nil {
		t.Fatal("make client credential scratch private")
	}
	evidence := os.Getenv("ISSUE_CREATE_CLIENTS_EVIDENCE_DIR")
	if os.MkdirAll(evidence, 0o755) != nil {
		t.Fatal("create client evidence directory")
	}
	file := func(name, value string) string {
		path := filepath.Join(private, name)
		if os.WriteFile(path, []byte(value), 0o600) != nil {
			t.Fatal("write private client input")
		}
		return path
	}
	database := storetest.Empty(t)
	conn, err := pgx.Connect(testwait.Context(t), database)
	if err != nil {
		t.Fatal("open client evidence connection")
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	front := newIssueCreateClientsFront(conn)
	proxy := httptest.NewServer(front)
	t.Cleanup(proxy.Close)
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "clients-signin"), cookieClientID, cookieClientSecret, proxy.URL+"/auth/callback")
	issuer.SignInByDefault(map[string]any{"sub": "clients-person", "cognito:username": "ExampleIdP_" + cookiePerson, "cognito:groups": []string{cookieGroup}, "identities": []map[string]any{{"providerName": "ExampleIdP"}}})
	cluster := oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "clients-account")
	const apiAccount = "system:serviceaccount:clients:dispatch"
	const audience = "clients-enrollment"
	apiToken := cluster.Mint(t, clusterKey, cluster.Claims(apiAccount, audience))
	apiFile := file("dispatch-account", apiToken)
	brokerFront := &receiverFront{credentials: map[string]struct{}{}}
	brokerProxy := httptest.NewServer(brokerFront)
	t.Cleanup(brokerProxy.Close)
	brokerDatabase := cipherstoretest.URL(t)
	brokerEnv := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + private, "TMPDIR=" + private,
		"BROKER_DATABASE_URL=" + brokerDatabase,
		"BROKER_LISTEN_ADDR=127.0.0.1:0", "BROKER_PUBLIC_URL=" + brokerProxy.URL,
		"BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0", "BROKER_DRAIN_SECONDS=0",
		"BROKER_SECRETS_STORE=memory", "BROKER_MEMORY_SECRETS_FILE=" + file("memory.json", `{"secrets":[]}`),
		"BROKER_SECRETS_PREFIX=example/clients/",
		"BROKER_SIGNIN_ISSUER=" + issuer.URL(), "BROKER_SIGNIN_CLIENT_ID=" + cookieClientID,
		"BROKER_SIGNIN_CLIENT_SECRET_FILE=" + file("broker-signin-secret", cookieClientSecret),
		"BROKER_SIGNIN_DOMAIN=example.test", "BROKER_DISPATCH_SIGNIN=on",
		"BROKER_MACHINE_LOGIN_URL=" + proxy.URL + "/credentials/machine",
		"BROKER_K8S_OIDC_ISSUER=" + cluster.URL(), "BROKER_K8S_OIDC_AUDIENCE=" + audience,
		"BROKER_API_ACCOUNTS=dispatch=" + apiAccount, "BROKER_ACCESS_TOKEN_SECONDS=3600",
	}
	config := issueCreateClientsConfig{
		Root: root, Private: private, Proxy: proxy.URL, Broker: brokerProxy.URL,
		Person: cookiePerson, APIToken: apiToken, CLIRoot: os.Getenv("ISSUE_CREATE_CLI_ROOT"),
		OldCLI: oldCLI, Chromium: chromium, Evidence: evidence, Issuer: issuer.URL(),
		BrowserTmp: os.Getenv("ISSUE_CREATE_BROWSER_TMPDIR"),
	}
	secrets := []string{apiToken, cookieClientSecret}
	secrets = issueCreateDSNSecrets(secrets, database, brokerDatabase)
	file("secrets.json", `[]`)
	logs := map[string]*cmdtest.Process{}
	// Never publish raw process output, including a failed mutant's token-mint diagnostics.
	t.Cleanup(func() {
		for _, process := range logs {
			receiverStop(t, process)
		}
		var kept []string
		raw, err := os.ReadFile(filepath.Join(private, "secrets.json"))
		if err != nil || json.Unmarshal(raw, &kept) != nil {
			t.Error("credential-safety: private inventory unavailable; logs withheld")
			return
		}
		kept = append(kept, secrets...)
		for _, relay := range []*receiverFront{front.wire, brokerFront} {
			relay.mu.Lock()
			for secret := range relay.credentials {
				kept = append(kept, secret)
			}
			relay.mu.Unlock()
		}
		inventory, err := json.Marshal(kept)
		if err != nil || os.WriteFile(filepath.Join(private, "secrets.json"), inventory, 0o600) != nil {
			t.Error("credential-safety: cannot retain inventory; logs withheld")
			return
		}
		for name, process := range logs {
			raw := []byte(process.Output.String())
			if !issueCreateOutputSafe(private, raw) {
				t.Errorf("credential-safety: withheld %s process output", name)
				continue
			}
			if os.WriteFile(filepath.Join(evidence, name+".log"), raw, 0o644) != nil {
				t.Error("write credential-checked process output")
			}
		}
	})
	logs["broker"] = issueCreateBroker(t, brokerBinary, private, brokerEnv, brokerFront)
	settings := map[string]string{
		"DISPATCH_IDENTITY": "cookie", "DISPATCH_SIGNIN_ISSUER": issuer.URL(),
		"DISPATCH_SIGNIN_CLIENT_ID": cookieClientID, "DISPATCH_SIGNIN_CLIENT_SECRET": cookieClientSecret,
		"DISPATCH_SIGNIN_GROUP": cookieGroup, "DISPATCH_INSECURE_COOKIE": "1",
		"DISPATCH_AGENT_SECRETS_URL": brokerProxy.URL, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": apiFile,
		"DISPATCH_SERVER_URL": proxy.URL,
	}
	without := []string{"DISPATCH_AGENT_TOKEN", "DISPATCH_IDENTITY_HEADER_TRUSTED", "DISPATCH_TEST_HOOKS", "DISPATCH_TEST_POOL_BUDGET", "DISPATCH_TEST_HORIZON_STALL_AFTER", "DISPATCH_TEST_HORIZON_WARN_EVERY"}
	start := func(binary, setting, name, web string) *dispatchProcess {
		settings["DISPATCH_ISSUE_CREATE_SCOPE"] = setting
		omit := append([]string(nil), without...)
		if setting == "unset" {
			omit = append(omit, "DISPATCH_ISSUE_CREATE_SCOPE")
		}
		p := startDispatchProcessWith(t, database, dispatchOptions{Binary: binary, Env: settings, Without: omit, WebDist: web})
		logs[name] = p.Process
		t.Cleanup(func() { receiverStop(t, p.Process) })
		if p.healthyWithin(120*time.Second) != nil {
			t.Fatal("client Dispatch did not become ready within 120s; diagnostics withheld")
		}
		front.wire.mu.Lock()
		front.wire.target = p.url("")
		front.wire.mu.Unlock()
		return p
	}
	run := func(mode string) {
		issueCreateClient(t, config.Root, config.Private, "issue-create-clients.ts", &config, mode)
	}
	migration := func(want bool) {
		if applied, err := issueCreateMigrationApplied(t, conn); err != nil || applied != want {
			t.Fatal("client migration prerequisite: wrong producer/receiver migration state")
		}
	}
	old := start(base, "unset", "producer", "")
	migration(false)
	cookie := receiverSignIn(t, proxy.URL, issuer, &secrets)
	config.Cookie = cookie.Name + "=" + cookie.Value
	run("seed")
	before := issueCreateClientTokenRows(t, conn)
	if len(before) != 5 || slices.ContainsFunc(before, func(row issueCreateClientTokenRow) bool { return row.Table != "agent_tokens" }) {
		t.Fatal("client producer must mint every old writing-token scope set through its API")
	}
	receiverEvidence(t, evidence, "token-scopes-before.json", issueCreateClientScopeEvidence(before))
	expected := issueCreateClientExpansion(before)
	receiverStop(t, old.Process)
	off := start(head, "off", "receiver-off", "")
	migration(true)
	after := issueCreateClientTokenRows(t, conn)
	receiverEvidence(t, evidence, "token-scopes-after.json", issueCreateClientScopeEvidence(after))
	if !reflect.DeepEqual(expected, after) {
		t.Error("ASSERT clients-migration-expands-only-legacy-person-rows FAIL")
	} else {
		t.Log("ASSERT clients-migration-expands-only-legacy-person-rows PASS")
	}
	cookie = receiverSignIn(t, proxy.URL, issuer, &secrets)
	config.Cookie = cookie.Name + "=" + cookie.Value
	run("old-cli")
	receiverStop(t, off.Process)
	on := start(head, "on", "receiver-on", os.Getenv("ISSUE_CREATE_WEB_DIST"))
	config.Cookie = ""
	run("clients")
	receiverStop(t, on.Process)
}

// issueCreateClientTokenRow is a stored personal token. Token hash, prefix and lifecycle fields
// stay private: only issueCreateClientScopeEvidence is published.
type issueCreateClientTokenRow struct {
	Table      string
	ID         string
	Name       string
	Owner      string
	Prefix     string
	TokenHash  string
	CreatedAt  string
	LastUsedAt string
	RevokedAt  string
	Scopes     []string
}

func issueCreateClientTokenRows(t *testing.T, conn *pgx.Conn) []issueCreateClientTokenRow {
	t.Helper()
	rows, err := conn.Query(t.Context(), `
		select 'agent_tokens', id::text, name, owner, prefix, encode(token_hash, 'hex'), created_at::text,
			coalesce(last_used_at::text, ''), coalesce(revoked_at::text, ''), scopes
		from agent_tokens
		union all
		select 'agent_read_tokens', id::text, name, owner, prefix, encode(token_hash, 'hex'), created_at::text,
			coalesce(last_used_at::text, ''), coalesce(revoked_at::text, ''), scopes
		from agent_read_tokens
		order by 1, 2`)
	if err != nil {
		t.Fatal("read every stored personal token")
	}
	defer rows.Close()
	result := []issueCreateClientTokenRow{}
	for rows.Next() {
		var row issueCreateClientTokenRow
		if rows.Scan(&row.Table, &row.ID, &row.Name, &row.Owner, &row.Prefix, &row.TokenHash,
			&row.CreatedAt, &row.LastUsedAt, &row.RevokedAt, &row.Scopes) != nil {
			t.Fatal("decode a stored personal token")
		}
		result = append(result, row)
	}
	if rows.Err() != nil {
		t.Fatal("finish stored personal tokens read")
	}
	return result
}

func issueCreateClientScopeEvidence(rows []issueCreateClientTokenRow) []map[string]any {
	evidence := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		evidence = append(evidence, map[string]any{"table": row.Table, "id": row.ID, "name": row.Name, "scopes": row.Scopes})
	}
	return evidence
}

// Migration 20261211114441 appends only the missing words of the row's table expansion, in that
// order, to a row holding person. It leaves rows without person and token metadata unchanged.
func issueCreateClientExpansion(rows []issueCreateClientTokenRow) []issueCreateClientTokenRow {
	resources := []string{
		"inbox", "asks", "messages", "people", "subscribers",
		"documents", "comments", "credentials", "claims", "results",
	}
	expansion := map[string][]string{
		"agent_tokens":      append(slices.Clone(resources), "issue-create"),
		"agent_read_tokens": resources,
	}
	expected := slices.Clone(rows)
	for i, row := range expected {
		if !slices.Contains(row.Scopes, "person") {
			continue
		}
		scopes := slices.Clone(row.Scopes)
		for _, scope := range expansion[row.Table] {
			if !slices.Contains(scopes, scope) {
				scopes = append(scopes, scope)
			}
		}
		expected[i].Scopes = scopes
	}
	return expected
}

// The normal Go reverse proxy forwards upgrades and flushes streams. Only finite credential and
// create JSON answers are inspected. Static assets, websocket frames and event streams pass as-is.
// receiverFront remains the CLI-only recorder used by the receiver proof and by the real broker.
type issueCreateClientsFront struct {
	wire  *receiverFront
	dbMu  sync.Mutex
	proxy *httputil.ReverseProxy
	calls []issueCreateClientsWire
}

type issueCreateClientsWire struct {
	Status    int    `json:"status"`
	Code      string `json:"code"`
	Path      string `json:"path"`
	UserAgent string `json:"user_agent"`
}

func newIssueCreateClientsFront(conn *pgx.Conn) *issueCreateClientsFront {
	f := &issueCreateClientsFront{wire: &receiverFront{conn: conn, credentials: map[string]struct{}{}}}
	f.proxy = &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) {
			f.wire.mu.Lock()
			target, _ := url.Parse(f.wire.target)
			if auth := strings.Fields(request.In.Header.Get("Authorization")); len(auth) == 2 {
				f.wire.credentials[auth[1]] = struct{}{}
			}
			for _, cookie := range request.In.Cookies() {
				if cookie.Value != "" {
					f.wire.credentials[cookie.Value] = struct{}{}
				}
			}
			if request.In.URL.Path == "/auth/callback" {
				for _, name := range []string{"code", "state"} {
					if value := request.In.URL.Query().Get(name); value != "" {
						f.wire.credentials[value] = struct{}{}
					}
				}
			}
			f.wire.mu.Unlock()
			request.SetURL(target)
		},
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "client proxy upstream failed; diagnostic withheld", http.StatusBadGateway)
		},
		ModifyResponse: f.capture,
	}
	return f
}

func (f *issueCreateClientsFront) capture(response *http.Response) error {
	f.wire.mu.Lock()
	for _, cookie := range response.Cookies() {
		if cookie.Value != "" {
			f.wire.credentials[cookie.Value] = struct{}{}
		}
	}
	f.wire.mu.Unlock()
	path := response.Request.URL.Path
	create := response.Request.Method == http.MethodPost && (path == "/api/v1/issues" || path == "/api/v2/issues")
	if !create && !strings.Contains(path, "/me/agent-tokens") {
		return nil
	}
	raw, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		return err
	}
	response.Body = io.NopCloser(bytes.NewReader(raw))
	decoded := raw
	if len(raw) > 0 && response.Header.Get("Content-Encoding") == "gzip" {
		reader, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return err
		}
		decoded, err = io.ReadAll(reader)
		_ = reader.Close()
		if err != nil {
			return err
		}
	}
	var answer struct {
		Token  string `json:"token"`
		Prefix string `json:"prefix"`
		Code   string `json:"code"`
	}
	_ = json.Unmarshal(decoded, &answer)
	f.wire.mu.Lock()
	defer f.wire.mu.Unlock()
	for _, secret := range []string{answer.Token, answer.Prefix} {
		if secret != "" {
			f.wire.credentials[secret] = struct{}{}
		}
	}
	if create {
		f.calls = append(f.calls, issueCreateClientsWire{Status: response.StatusCode, Code: answer.Code, Path: path, UserAgent: response.Request.UserAgent()})
	}
	return nil
}

func (f *issueCreateClientsFront) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/__clients/creates":
		w.Header().Set("Cache-Control", "no-store")
		f.wire.mu.Lock()
		defer f.wire.mu.Unlock()
		_ = json.NewEncoder(w).Encode(f.calls)
	case "/__clients/counts":
		w.Header().Set("Cache-Control", "no-store")
		f.dbMu.Lock()
		defer f.dbMu.Unlock()
		copy := r.Clone(r.Context())
		copy.URL.Path = "/__receiver/counts"
		f.wire.ServeHTTP(w, copy)
	case "/__clients/tokens":
		w.Header().Set("Cache-Control", "no-store")
		f.dbMu.Lock()
		defer f.dbMu.Unlock()
		rows, err := f.wire.conn.Query(r.Context(), `
			select 'agent_tokens', id::text, name, scopes from agent_tokens
			union all
			select 'agent_read_tokens', id::text, name, scopes from agent_read_tokens
			order by 1, 2`)
		if err != nil {
			http.Error(w, "read token collections failed", 500)
			return
		}
		defer rows.Close()
		type token struct {
			Table  string   `json:"table"`
			ID     string   `json:"id"`
			Name   string   `json:"name"`
			Scopes []string `json:"scopes"`
		}
		result := []token{}
		for rows.Next() {
			var row token
			if rows.Scan(&row.Table, &row.ID, &row.Name, &row.Scopes) != nil {
				http.Error(w, "decode stored scopes failed", 500)
				return
			}
			result = append(result, row)
		}
		if rows.Err() != nil {
			http.Error(w, "finish stored scopes read failed", 500)
			return
		}
		_ = json.NewEncoder(w).Encode(result)
	default:
		f.proxy.ServeHTTP(w, r)
	}
}
