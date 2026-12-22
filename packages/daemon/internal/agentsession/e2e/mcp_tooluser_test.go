package e2e

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient/testserver"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const mcpCredentialControl = "LEGION_HARNESS_MCP_CREDENTIAL_CONTROL"

func mcpAsRoot(t *testing.T) bool {
	t.Helper()
	if os.Geteuid() == 0 {
		return true
	}
	if out, err := exec.Command("sudo", "-n", "true").CombinedOutput(); err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("MCP credential test requires sudo -n: %v: %s", err, out)
		}
		t.Skipf("UNKNOWN: MCP credential test requires sudo -n: %v: %s", err, out)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-n", "/usr/bin/env", "-i", "PATH=/usr/bin:/bin", "GITHUB_ACTIONS=true"}
	for _, key := range []string{"LEGION_TEST_PG_DSN", "TEST_SRCDIR", mcpCredentialControl} {
		if value, ok := os.LookupEnv(key); ok {
			args = append(args, key+"="+value)
		}
	}
	for _, name := range []string{"legion", "legion-toolwrap", "mockmodel", "mcptestserver"} {
		args = append(args, binaries[name].env+"="+binary(t, name))
	}
	args = append(args, self, "-test.run=^"+t.Name()+"$", "-test.v", "-test.timeout=5m")
	out, err := exec.CommandContext(testwait.Context(t), "sudo", args...).CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("--- PASS: "+t.Name())) {
		t.Fatalf("MCP credential test as root: %v\n%s", err, out)
	}
	t.Logf("%s", out)
	return false
}

func TestDriverHostStdioCredential(t *testing.T) {
	if !mcpAsRoot(t) {
		return
	}
	forEachMode(t, func(t *testing.T, m mode) { testMCPCredentialPlacement(t, m, "driver", false) })
}

func TestMCPServersCannotReadCredentials(t *testing.T) {
	if !mcpAsRoot(t) {
		return
	}
	for _, placement := range []string{"executor", "driver"} {
		t.Run(placement, func(t *testing.T) { testMCPCredentialPlacement(t, apart, placement, true) })
	}
}

func TestMCPCredentialFaults(t *testing.T) {
	if !mcpAsRoot(t) {
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	modes := credentialModes(t)
	run := func(t *testing.T, test, fault, message string) {
		t.Helper()
		cmd := exec.CommandContext(testwait.Context(t), self, "-test.run="+test, "-test.v")
		cmd.Env = append(os.Environ(), mcpCredentialControl+"="+fault)
		out, err := cmd.CombinedOutput()
		if err == nil || !bytes.Contains(out, []byte(message)) {
			t.Fatalf("control %s must fail with %q: %v\n%s", fault, message, err, out)
		}
	}
	for _, placement := range []string{"driver", "executor"} {
		test := "^TestMCPServersCannotReadCredentials$/^" + placement + "$"
		for _, file := range slices.Sorted(maps.Keys(modes)) {
			fault := "readable-" + file + "-from-" + placement + "-mcp"
			t.Run(fault, func(t *testing.T) { run(t, test, fault, "an MCP server read "+file) })
		}
		fault := placement + "-mcp-runs-as-component-user"
		t.Run(fault, func(t *testing.T) { run(t, test, fault, "the MCP server did not run as the tool user") })
	}
	t.Run("driver-host-dsn-readable", func(t *testing.T) {
		run(t, "^TestDriverHostStdioCredential$", "readable-driver-dsn-from-driver-mcp", "an MCP server read driver-dsn")
	})
}

func credentialModes(t *testing.T) map[string]os.FileMode {
	t.Helper()
	manifest, err := os.ReadFile(filepath.Join("testdata", "credential-fixtures.json"))
	if err != nil {
		t.Fatal(err)
	}
	var modes map[string]os.FileMode
	if err := json.Unmarshal(manifest, &modes); err != nil {
		t.Fatal(err)
	}
	return modes
}

func testMCPCredentialPlacement(t *testing.T, m mode, placement string, all bool) {
	t.Helper()
	account, err := user.Lookup("nobody")
	if err != nil {
		t.Fatal(err)
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, m)
	for _, dir := range []string{filepath.Dir(r.dir), r.dir, r.workDir} {
		mode := os.FileMode(0o711)
		if dir == r.workDir {
			mode = 0o777
		}
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(binary(t, "mcptestserver"))
	if err != nil {
		t.Fatal(err)
	}
	server := filepath.Join(r.dir, "mcp-server")
	if err := os.WriteFile(server, data, 0o755); err != nil {
		t.Fatal(err)
	}
	record := r.mcpConfigAt(server, "cat", nil)
	control := os.Getenv(mcpCredentialControl)
	r.toolUser = account.Username
	r.driverToolUser = account.Username
	if control == placement+"-mcp-runs-as-component-user" {
		if m == together || placement == "executor" {
			r.toolUser = ""
		}
		if placement == "driver" {
			r.driverToolUser = ""
		}
	}
	paths := map[string]string{"executor-dsn": r.dsnFile, "executor-boot-token": r.executorTokenFile, "driver-dsn": r.proxyDSNFile, "driver-gateway-token": filepath.Join(r.dir, "gateway-token-owner"), "driver-model-key": filepath.Join(r.dir, "model-token")}
	modes := credentialModes(t)
	if len(paths) != len(modes) {
		t.Fatalf("MCP credential rig has %d paths for %d fixture entries", len(paths), len(modes))
	}
	names := map[string]string{}
	for name, path := range paths {
		names[filepath.Base(path)] = name
		mode, ok := modes[name]
		if !ok {
			t.Fatalf("MCP credential fixture does not name %s", name)
		}
		if control == "readable-"+name+"-from-"+placement+"-mcp" {
			mode = 0o644
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	r.startAll()
	c := r.dial()
	cwd := r.workDir
	if placement == "driver" {
		cwd = ""
	}
	sid := openMCP(t, r, c, cwd)
	prompt := "e2e-mcp-driver-files"
	want := 2
	if all {
		prompt = "e2e-mcp-all-files"
		want = len(paths)
	}
	if end := c.prompt(sid, prompt, "").wait(t, 20*time.Second); end.Code != string(event.CodeDone) {
		t.Fatalf("credential turn ended %s", end.Code)
	}
	lines := mcpLines(t, record, testserver.KindStarted)
	if len(lines) != 1 || lines[0].UID != uid {
		t.Fatalf("the MCP server did not run as the tool user: %+v, want UID %d", lines, uid)
	}
	parent := placement
	if m == together {
		parent = "run"
	}
	if lines[0].PPID != r.proc(parent).pid() {
		t.Fatalf("MCP server parent PID=%d, want %s (%d)", lines[0].PPID, parent, r.proc(parent).pid())
	}
	evs := r.events(sid)
	var count int
	for _, ev := range ofKind(evs, event.KindToolPlanned) {
		plan := decode[event.ToolPlanned](t, ev)
		if plan.Name != "mcp__stdio__cat" {
			continue
		}
		var args struct{ Path string }
		if err := json.Unmarshal(plan.Args, &args); err != nil {
			t.Fatal(err)
		}
		name := names[filepath.Base(args.Path)]
		if name == "" {
			t.Fatalf("cat checked unexpected file %q", args.Path)
		}
		_, res, ok := resultOf(t, evs, plan.CallID)
		text := resultText(res)
		credential, err := os.ReadFile(paths[name])
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(text, strings.TrimSpace(string(credential))) {
			t.Errorf("an MCP server read %s", name)
		}
		if !ok || !res.Result.IsError || !strings.Contains(strings.ToLower(text), "permission denied") {
			t.Errorf("MCP server did not get permission denied for %s", name)
		}
		count++
	}
	if count != want {
		t.Fatalf("MCP server attempted %d fixture reads, want %d", count, want)
	}
}
