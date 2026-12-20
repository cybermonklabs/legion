package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// mcpServerEnv names the MCP test server's runfile under Bazel (BUILD.bazel); go test builds it.
const mcpServerEnv = "LEGION_MCPTESTSERVER"

// mcpTestServer is the path of the mcptestserver binary, built into dir when Bazel gave none.
func mcpTestServer(t *testing.T, dir string) string {
	t.Helper()
	if path := os.Getenv(mcpServerEnv); path != "" {
		if !filepath.IsAbs(path) {
			path = filepath.Join(os.Getenv("TEST_SRCDIR"), path)
		}
		return path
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
	code := runHarnessMCPList(context.Background(), config, workspace, &stdout, &stderr)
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
	if code := runHarnessMCPList(context.Background(), config, "", &stdout, &stderr); code != 1 || stdout.Len() != 0 ||
		!strings.Contains(stderr.String(), `apify: json: unknown field "lazy"`) {
		t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1, nothing listed, and the refused field named", code, stdout.String(), stderr.String())
	}
}
