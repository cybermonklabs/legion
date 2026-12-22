package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient/testserver"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The Bazel test receives the server binary as a runfile, not its source tree.
var mcpServerRunfile = flag.String("legion-mcp-test-server", "", "runfile path of mcptestserver")

// mcpTestServer builds the fixture only for a direct go test in the source tree.
func mcpTestServer(t *testing.T, dir string) string {
	t.Helper()
	if path := *mcpServerRunfile; path != "" {
		if !filepath.IsAbs(path) {
			dir := os.Getenv("TEST_SRCDIR")
			if dir == "" {
				t.Fatal("a relative mcptestserver runfile needs TEST_SRCDIR")
			}
			path = filepath.Join(dir, path)
		}
		return path
	}
	if os.Getenv("GO_TEST_RUN_FROM_BAZEL") != "" {
		t.Fatal("Bazel did not supply the mcptestserver runfile")
	}
	path := filepath.Join(dir, "mcptestserver")
	if out, err := exec.Command("go", "build", "-o", path, "../../internal/agentsession/mcpclient/testserver/mcptestserver").CombinedOutput(); err != nil {
		t.Fatalf("go build the MCP test server: %v\n%s", err, out)
	}
	return path
}

// `legion harness mcp list` connects to each server of the configuration and prints its line and
// its tools' model names; a server it cannot reach is unavailable with why, and the command then
// exits 1. The stdio server starts in --workspace and records it there.
func TestHarnessMCPListPrintsEachServerAndItsTools(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	workspace := filepath.Join(dir, "workspace")
	if err := os.Mkdir(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, "record.jsonl")
	servers := map[string]any{
		"files": map[string]any{"command": mcpTestServer(t, dir), "args": []string{"--record", record}},
		"gone":  map[string]any{"type": "http", "url": "http://127.0.0.1:1/mcp"},
	}
	raw, err := json.Marshal(map[string]any{"harness": map[string]any{"extensions": map[string]any{"mcp_servers": servers}}})
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "harness.yaml")
	if err := os.WriteFile(config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := runHarnessMCPList(context.Background(), harnessBundleSources{config: config}, workspace, &stdout, &stderr)
	want := strings.Join([]string{
		"server=files placement=executor protocol=2026-07-28 status=ok tools=6",
		"  mcp__files__a", "  mcp__files__add_tool", "  mcp__files__b", "  mcp__files__big", "  mcp__files__block", "  mcp__files__echo",
	}, "\n") + "\n"
	if code != 1 || !strings.HasPrefix(stdout.String(), want) ||
		!strings.Contains(stdout.String(), "server=gone placement=driver protocol= status=unavailable tools=0 error=") {
		t.Fatalf("exit %d, stdout:\n%s\nstderr: %s\nwant exit 1, the files server ok with six tools, then gone unavailable", code, stdout.String(), stderr.String())
	}
	started, err := os.ReadFile(record)
	if err != nil || !bytes.Contains(started, []byte(`"cwd":"`+workspace+`"`)) {
		t.Fatalf("the server's record %q, %v; want it started in %s", started, err, workspace)
	}
}

// A configuration whose servers the harness cannot run lists nothing and names each refused part.
func TestHarnessMCPListRefusesAConfigurationItCannotRun(t *testing.T) {
	t.Parallel()
	config := filepath.Join(t.TempDir(), "harness.yaml")
	if err := os.WriteFile(config, []byte("harness:\n  extensions:\n    mcp_servers:\n      apify:\n        command: npx\n        lazy: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := runHarnessMCPList(context.Background(), harnessBundleSources{config: config}, "", &stdout, &stderr); code != 1 || stdout.Len() != 0 ||
		!strings.Contains(stderr.String(), `apify: json: unknown field "lazy"`) {
		t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1, nothing listed, and the refused field named", code, stdout.String(), stderr.String())
	}
}

// urlWriter is a command's standard output that hands each line that is an http URL to urls.
type urlWriter struct {
	mu   sync.Mutex
	out  bytes.Buffer
	urls chan string
}

func (w *urlWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.out.Write(p)
	for _, line := range strings.Split(string(p), "\n") {
		if strings.HasPrefix(line, "http://") {
			select {
			case w.urls <- line:
			default:
			}
		}
	}
	return len(p), nil
}

func (w *urlWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.out.String()
}

// `legion harness mcp login` prints the authorization URL, takes the redirect a person's browser
// brings to its callback, and stores the token in the database the configuration's
// harness.postgres_dsn_file names; `legion harness mcp list` then reaches the server with it.
func TestHarnessMCPLoginStoresTheTokenListUses(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	dsn := testdb.Database(t, "legion_cmd_mcp_login")
	sessions, err := sessionlog.Open(ctx, dsn, sessionlog.Config{Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sessions.Close)
	if _, err := sessions.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	as := testserver.NewOAuthServer(map[string]string{"legion": ""})
	asServer := httptest.NewServer(as)
	t.Cleanup(asServer.Close)
	as.SetIssuer(asServer.URL)
	mcpServer := httptest.NewServer(testserver.New(nil).Protected(as))
	t.Cleanup(mcpServer.Close)
	dir := t.TempDir()
	dsnFile := filepath.Join(dir, "dsn")
	if err := os.WriteFile(dsnFile, []byte(dsn+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"harness": map[string]any{
		"postgres_dsn_file": dsnFile,
		"extensions": map[string]any{"mcp_servers": map[string]any{
			"oauthsrv": map[string]any{"type": "http", "url": mcpServer.URL + "/mcp", "oauth": map[string]any{"clientId": "legion"}},
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "harness.yaml")
	if err := os.WriteFile(config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout := &urlWriter{urls: make(chan string, 1)}
	var stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- runHarnessMCPLogin(ctx, harnessBundleSources{config: config}, "oauthsrv", true, stdout, &stderr)
	}()
	authURL := testwait.Receive(t, "the authorization URL the login prints", stdout.urls)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, authURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Transport: &http.Transport{}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the browser's redirect to the callback got %s", resp.Status)
	}
	code := testwait.Receive(t, "the login's exit", done)
	if code != 0 || !strings.Contains(stdout.String(), "logged in to oauthsrv: the token of client legion for "+mcpServer.URL+"/mcp") {
		t.Fatalf("login exit %d, stdout %q, stderr %q; want exit 0 and the stored token named", code, stdout.String(), stderr.String())
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	var rows int
	err = pool.QueryRow(ctx, `select count(*) from mcp_tokens where issuer = $1 and client_id = 'legion' and resource = $2`, as.Issuer(), mcpServer.URL+"/mcp").Scan(&rows)
	pool.Close()
	if err != nil || rows != 1 {
		t.Fatalf("mcp_tokens holds %d rows for the server, %v; want 1", rows, err)
	}
	var listOut, listErr bytes.Buffer
	const want = "server=oauthsrv placement=driver protocol=2026-07-28 status=ok tools=6\n"
	if code := runHarnessMCPList(ctx, harnessBundleSources{config: config}, "", &listOut, &listErr); code != 0 || !strings.HasPrefix(listOut.String(), want) {
		t.Fatalf("list after the login: exit %d, stdout %q, stderr %q; want exit 0 and %q", code, listOut.String(), listErr.String(), want)
	}
}

func TestHarnessBundlesCheckAndFlags(t *testing.T) {
	// Not parallel: the in-process commands read the process-wide XDG_STATE_HOME set by this test.
	dir := t.TempDir()
	fixture := filepath.Join(dir, "fixture")
	if err := os.MkdirAll(filepath.Join(fixture, ".claude-plugin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture, ".claude-plugin", "plugin.json"), []byte(`{"name":"fixture","hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"echo guard >&2; exit 2"}]}]},"mcpServers":{"selected":{"url":"https://example.invalid/mcp","oauth":{"clientId":"demo"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "excluded")
	if err := os.MkdirAll(filepath.Join(other, ".claude-plugin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, ".claude-plugin", "plugin.json"), []byte(`{"name":"excluded","hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"echo excluded-bundle-ran >&2; exit 2"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		paths []string
		code  int
		out   string
	}{
		{[]string{fixture}, 0, "loaded fixture: hooks=1 servers=1 skills=0 agents=0"},
		{[]string{fixture, filepath.Join(dir, "missing")}, 1, "refused " + filepath.Join(dir, "missing") + ":"},
		{nil, 2, "name at least one plugin directory"},
	} {
		code, out, errOut := legionRun(t, append([]string{"harness", "bundles", "check"}, tc.paths...)...)
		if code != tc.code || !strings.Contains(out+errOut, tc.out) {
			t.Errorf("bundles check %v: exit %d, stdout %q, stderr %q; want %d and %q", tc.paths, code, out, errOut, tc.code, tc.out)
		}
	}
	config := writeFile(t, "harness.yaml", "harness:\n  extensions:\n    bundles: [\""+fixture+"\"]\n")
	cfg, err := loadHarnessConfig(config)
	if err != nil || len(cfg.Extensions.Bundles) != 1 || cfg.Extensions.Bundles[0] != fixture || cfg.Extensions.ResumeDelay().Minutes() != 60 {
		t.Fatalf("loadHarnessConfig = %+v, %v; want bundle path and one-hour default", cfg.Extensions, err)
	}
	for _, zero := range []string{"0", "0s"} {
		invalid := writeFile(t, "zero-resume.yaml", "harness:\n  extensions:\n    resume_after: "+zero+"\n")
		if _, err := loadHarnessConfig(invalid); err == nil || !strings.Contains(err.Error(), "harness.extensions.resume_after") {
			t.Errorf("loadHarnessConfig did not refuse resume_after %s by name: %v", zero, err)
		}
	}
	empty := writeFile(t, "empty.yaml", "harness: {}\n")
	agent := writeFile(t, "agent.md", "---\nname: test\nmodel: demo/model\nbundles: [fixture]\n---\nPrompt\n")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	code, out, errOut := legionRun(t, "harness", "hooks", "run", "--config", empty, "--bundle", fixture, "--bundle", other, "--definition", agent, "--event", "PreToolUse", "--tool", "bash", "--cwd", t.TempDir())
	if code != 2 || !strings.Contains(out, "guard") || strings.Contains(out, "excluded-bundle-ran") {
		t.Fatalf("hooks run exit %d, stdout %q, stderr %q; want the selected bundle's guard to deny", code, out, errOut)
	}
	code, _, errOut = legionRun(t, "harness", "mcp", "login", "selected", "--config", empty, "--bundle", fixture, "--definition", agent)
	if code != 1 || !strings.Contains(errOut, "postgres_dsn_file") {
		t.Fatalf("mcp login exit %d, stderr %q; want selected OAuth server and missing DSN", code, errOut)
	}
}
