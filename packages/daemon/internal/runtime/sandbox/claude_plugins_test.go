package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/capabilities/capabilitiestest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// claudeArgvRecorder replaces the bridge executable, not the shell that selects its
// plugins. Both this inventory and the manifest tests can inspect the effective
// command without depending on the selector's text or running Claude Code.
type claudeArgvRecorder struct {
	path, root, dir, record string
}

type claudeArgvRun struct {
	startRun
	argv     []string
	ran      bool
	startErr error
}

func newClaudeArgvRecorder(t *testing.T, root string) claudeArgvRecorder {
	t.Helper()
	dir := searchableClaudeFixture(t)
	capture := filepath.Join(dir, "capture")
	if err := os.Mkdir(capture, 0o777); err != nil {
		t.Fatal(err)
	}
	// A root-run permission row gives only its child an unprivileged identity.
	// Its record is outside the plugin tree and writable by that identity.
	if err := os.Chmod(capture, 0o777); err != nil {
		t.Fatal(err)
	}
	r := claudeArgvRecorder{
		path: filepath.Join(dir, "legion recorder"), root: root, dir: dir,
		record: filepath.Join(capture, "argv"),
	}
	body := "#!/bin/sh\nprintf '%s\\000' \"$0\" \"$@\" >" + shellQuote(r.record) + "\n"
	if err := execfile.Write(r.path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return r
}

// run substitutes the image's plugin root in every word, including positional
// arguments inside an outer wrapper. The recorder keeps word boundaries with NULs.
// A caller can run several commands through the same recorder, one at a time.
func (r claudeArgvRecorder) run(t *testing.T, argv []string, credential *syscall.Credential) claudeArgvRun {
	t.Helper()
	if err := os.Remove(r.record); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	argv = slices.Clone(argv)
	for i := range argv {
		argv[i] = strings.ReplaceAll(argv[i], claudePluginDir, r.root)
	}
	cmd := exec.CommandContext(testwait.Context(t), argv[0], argv[1:]...)
	cmd.WaitDelay = time.Second
	cmd.Dir = r.dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	if credential != nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: credential}
	}
	var stdout, stderr testlog.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	run := claudeArgvRun{startRun: startRun{stdout: stdout.String(), stderr: stderr.String()}}
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		run.exit = exit.ExitCode()
	default:
		run.exit, run.startErr = -1, err
	}
	body, err := os.ReadFile(r.record)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		t.Fatalf("read the bridge recorder: %v", err)
	default:
		run.ran = true
		if !strings.HasSuffix(string(body), "\x00") {
			t.Fatalf("the bridge recorder wrote an unterminated argv: %q", body)
		}
		run.argv = strings.Split(strings.TrimSuffix(string(body), "\x00"), "\x00")
	}
	return run
}

func searchableClaudeFixture(t *testing.T) string {
	t.Helper()
	dir := testtmp.Dir(t, "")
	if err := os.Chmod(dir, 0o711); err != nil {
		t.Fatal(err)
	}
	return dir
}

type claudePluginLayoutRow struct {
	id, variant            string
	roles                  []claim.Role
	current, legacy        string
	rootFault, bridgeFault string
	legacyLayout, partial  bool
	failure, fault         string
	unprivileged           bool
}

func TestClaudePluginLayoutInventory(t *testing.T) {
	t.Parallel()
	roles := runtime.Backends[runtime.BackendClaude].Roles
	if len(roles) == 0 {
		t.Fatal("the Claude backend names no built-in roles for the inventory")
	}
	rows := []claudePluginLayoutRow{
		{id: "D1-current", roles: roles, current: "usable"},
		{id: "D2-legacy", roles: roles, legacy: "usable", legacyLayout: true},
		{id: "D3-both", roles: roles, current: "usable", legacy: "usable"},
		{id: "D4-neither", failure: "neither"},
		{id: "D5-deployment-current", current: "usable"},
		{id: "D6-deployment-legacy", legacy: "usable", legacyLayout: true},
		{id: "D7-deployment-both", current: "usable", legacy: "usable"},
		{id: "D8-current-unreadable", current: "unreadable", legacy: "usable", failure: "current", fault: "unreadable", unprivileged: true},
		{id: "D9-legacy-unreadable", legacy: "unreadable", failure: "legacy", fault: "unreadable", unprivileged: true},
		{id: "D10-current-not-regular", variant: "directory", current: "directory", legacy: "usable", failure: "current", fault: "not-regular"},
		{id: "D10-current-not-regular", variant: "fifo", current: "fifo", legacy: "usable", failure: "current", fault: "not-regular"},
		{id: "D11-legacy-not-regular", variant: "directory", legacy: "directory", failure: "legacy", fault: "not-regular"},
		{id: "D11-legacy-not-regular", variant: "fifo", legacy: "fifo", failure: "legacy", fault: "not-regular"},
		{id: "D12-current-path-fault", variant: "not-directory", current: "not-directory", legacy: "usable", failure: "current", fault: "not-directory"},
		{id: "D12-current-path-fault", variant: "not-searchable", current: "not-searchable", legacy: "usable", failure: "current", fault: "not-searchable", unprivileged: true},
		{id: "D12-current-path-fault", variant: "dangling-symlink", current: "dangling-symlink", legacy: "usable", failure: "current", fault: "symlink"},
		{id: "D12-current-path-fault", variant: "looping-symlink", current: "looping-symlink", legacy: "usable", failure: "current", fault: "symlink"},
		{id: "D13-legacy-path-fault", variant: "not-directory", legacy: "not-directory", failure: "legacy", fault: "not-directory"},
		{id: "D13-legacy-path-fault", variant: "not-searchable", legacy: "not-searchable", failure: "legacy", fault: "not-searchable", unprivileged: true},
		{id: "D13-legacy-path-fault", variant: "dangling-symlink", legacy: "dangling-symlink", failure: "legacy", fault: "symlink"},
		{id: "D13-legacy-path-fault", variant: "looping-symlink", legacy: "looping-symlink", failure: "legacy", fault: "symlink"},
		{id: "D14-current-symlink", current: "usable-symlink"},
		{id: "D15-current-content", variant: "empty", current: "empty", legacy: "usable"},
		{id: "D15-current-content", variant: "not-json", current: "not-json", legacy: "usable"},
		{id: "D16-legacy-content", variant: "empty", legacy: "empty", legacyLayout: true},
		{id: "D16-legacy-content", variant: "not-json", legacy: "not-json", legacyLayout: true},
		{id: "D17-partial-current", current: "usable", legacy: "usable", partial: true},
		{id: "D18-unused-legacy-fault", variant: "unreadable", current: "usable", legacy: "unreadable", unprivileged: true},
		{id: "D18-unused-legacy-fault", variant: "fifo", current: "usable", legacy: "fifo"},
		{id: "D18-unused-legacy-fault", variant: "not-directory", current: "usable", legacy: "not-directory"},
		{id: "D18-unused-legacy-fault", variant: "not-searchable", current: "usable", legacy: "not-searchable", unprivileged: true},
		{id: "D18-unused-legacy-fault", variant: "dangling-symlink", current: "usable", legacy: "dangling-symlink"},
		{id: "D18-unused-legacy-fault", variant: "looping-symlink", current: "usable", legacy: "looping-symlink"},
		{id: "D19-root-fault", variant: "missing", rootFault: "missing", failure: "root", fault: "missing"},
		{id: "D19-root-fault", variant: "not-directory", rootFault: "not-directory", failure: "root", fault: "not-directory"},
		{id: "D19-root-fault", variant: "not-searchable", rootFault: "not-searchable", failure: "root", fault: "not-searchable", unprivileged: true},
		{id: "D20-exec-fails", variant: "missing", current: "usable", legacy: "usable", bridgeFault: "missing"},
		{id: "D20-exec-fails", variant: "not-executable", current: "usable", legacy: "usable", bridgeFault: "not-executable"},
	}
	for _, row := range rows {
		rowRoles := row.roles
		if rowRoles == nil {
			rowRoles = []claim.Role{claim.RoleTester, "custom-checker"}
		}
		for _, role := range rowRoles {
			for _, resume := range []bool{false, true} {
				name := row.id
				if row.variant != "" {
					name += "/" + row.variant
				}
				name += "/" + string(role) + "/fresh"
				if resume {
					name = strings.TrimSuffix(name, "/fresh") + "/resumed"
				}
				t.Run(name, func(t *testing.T) {
					checkClaudePluginLayout(t, row, role, resume)
				})
			}
		}
	}
}

func checkClaudePluginLayout(t *testing.T, row claudePluginLayoutRow, role claim.Role, resume bool) {
	t.Helper()
	dir := searchableClaudeFixture(t)
	root := filepath.Join(dir, "plugin root 'quoted' $value [glob]")
	// Keep the complete current image fixture owned by capabilitiestest. These
	// rows remove or damage only the parts needed to model the selected image.
	// Copied, not renamed: testtmp.Dir can fall back to /tmp, another filesystem
	// than t.TempDir's.
	if err := os.CopyFS(root, os.DirFS(capabilitiestest.ClaudeRoot(t, "1"))); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	pluginRole := role
	if claim.IsDeploymentRole(role) {
		pluginRole = claim.RoleImplementer
	}
	roleDir := filepath.Join(root, "legion", "roles", string(pluginRole))
	current := filepath.Join(roleDir, "legion", ".claude-plugin", "plugin.json")
	legacy := filepath.Join(root, "legion", ".claude-plugin", "plugin.json")
	if row.current == "" {
		removeClaudeFixture(t, filepath.Join(root, "legion", "roles"))
	}
	currentFault := plantClaudeMarker(t, current, roleDir, row.current)
	legacyFault := plantClaudeMarker(t, legacy, filepath.Dir(legacy), row.legacy)
	if row.partial {
		removeClaudeFixture(t, filepath.Join(roleDir, "superpowers"))
	}
	switch row.rootFault {
	case "missing":
		removeClaudeFixture(t, root)
	case "not-directory":
		removeClaudeFixture(t, root)
		writeClaudeManifest(t, root, "not a directory")
	case "not-searchable":
		chmodClaudeFixture(t, root, 0o600)
	}
	recorder := newClaudeArgvRecorder(t, root)
	switch row.bridgeFault {
	case "missing":
		if err := os.Remove(recorder.path); err != nil {
			t.Fatal(err)
		}
	case "not-executable":
		chmodClaudeFixture(t, recorder.path, 0o644)
	}
	token, err := claim.NewToken("legion", "LEGION-208", role)
	if err != nil {
		t.Fatal(err)
	}
	// The recorder tests transport, not Claude's validation of model or session
	// names. Shell metacharacters and spaces must remain part of each word.
	const session = "session id 'quoted' $value [glob]"
	const model = "provider/model with spaces 'quoted' $value [glob]"
	l := launch{
		spec: runtime.SpawnSpec{
			Claim: token, Role: role, Backend: runtime.BackendClaude,
			Generation: 3, Model: model,
		},
		claude: claudeInputs{legion: recorder.path, session: session, resume: resume},
	}
	prompt := filepath.Join(dir, "prompt file 'quoted' $value.md")
	argv := l.claudeArgv()
	for i := range argv {
		argv[i] = strings.ReplaceAll(argv[i], systemPromptPath(3), prompt)
	}
	var credential *syscall.Credential
	if row.unprivileged && os.Geteuid() == 0 {
		credential = &syscall.Credential{Uid: 65534, Gid: 65534, NoSetGroups: true}
	}
	before := claudePluginTree(t, root)
	run := recorder.run(t, argv, credential)
	if after := claudePluginTree(t, root); after != before {
		t.Errorf("the launch changed the plugin tree:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if run.startErr != nil {
		t.Fatalf("the returned command did not start: %v; stderr: %s", run.startErr, run.stderr)
	}
	if run.stdout != "" {
		t.Errorf("the launch wrote %q on the bridge's stdout, want no selector output", run.stdout)
	}
	if row.bridgeFault != "" {
		wantExit := 127
		if row.bridgeFault == "not-executable" {
			wantExit = 126
		}
		if run.exit != wantExit || run.ran {
			t.Errorf("exec failure: exit %d, recorder ran %t, want exit %d before the bridge; stderr: %s", run.exit, run.ran, wantExit, run.stderr)
		}
		if lines := linesHolding(run.stderr, recorder.path); len(lines) != 1 {
			t.Errorf("exec failure lines = %q, want the shell's one error naming %s without another attempt", lines, recorder.path)
		}
		if lines := linesHolding(run.stderr, "legion claude-plugins:"); len(lines) != 0 {
			t.Errorf("exec failure added selector diagnostics %q, want the shell's own error", lines)
		}
		return
	}
	if row.failure != "" {
		if run.exit != 1 || run.ran {
			t.Errorf("layout failure: exit %d, recorder ran %t, want exit 1 before the bridge; stderr: %s", run.exit, run.ran, run.stderr)
		}
		paths := map[string][]string{
			"neither": {current, legacy}, "current": {currentFault},
			"legacy": {legacyFault}, "root": {root},
		}[row.failure]
		checkClaudePluginDiagnostic(t, run.stderr, paths, row.fault)
		return
	}
	if run.exit != 0 || !run.ran || run.stderr != "" {
		t.Fatalf("layout launch: exit %d, recorder ran %t, stderr %q; want a bridge start with no diagnostic", run.exit, run.ran, run.stderr)
	}
	wantDirs := []string{
		root,
		filepath.Join(roleDir, "legion"),
	}
	if row.legacyLayout {
		wantDirs = []string{root, filepath.Join(root, "legion")}
	} else if !claim.IsDeploymentRole(role) {
		wantDirs = append(wantDirs, filepath.Join(roleDir, "superpowers"), filepath.Join(roleDir, "compound-engineering"))
	}
	var gotDirs []string
	for i := 0; i < len(run.argv); i++ {
		if run.argv[i] == "--plugin-dir" {
			if i+1 == len(run.argv) {
				t.Fatalf("the effective bridge argv ends with --plugin-dir: %q", run.argv)
			}
			i++
			gotDirs = append(gotDirs, run.argv[i])
		}
	}
	if !slices.Equal(gotDirs, wantDirs) {
		t.Errorf("plugin directories = %q, want exactly %q in that order, each once", gotDirs, wantDirs)
	}
	flag := "--session-id"
	if resume {
		flag = "--resume"
	}
	want := []string{
		recorder.path, "claude-bridge", "--",
		"/legion/scratch/state/" + string(role) + "/legion-claude-code/g3/node_modules/@anthropic-ai/claude-code-linux-x64/claude",
		"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--replay-user-messages", "--thinking-display", "summarized",
		"--permission-mode", "bypassPermissions",
		"--strict-mcp-config", "--mcp-config", generationDir(3) + "/claude-mcp.json",
	}
	for _, path := range wantDirs {
		want = append(want, "--plugin-dir", path)
	}
	want = append(want, "--model", model, flag, session, "--append-system-prompt-file", prompt)
	if !slices.Equal(run.argv, want) {
		t.Errorf("effective bridge argv = %q, want %q", run.argv, want)
	}
}

// plantClaudeMarker changes a marker of the shared image fixture. A path fault
// belongs to faultDir; marker faults belong to the marker itself. No FIFO is opened.
func plantClaudeMarker(t *testing.T, marker, faultDir, state string) string {
	t.Helper()
	if state == "" {
		return marker
	}
	if state == "not-directory" {
		removeClaudeFixture(t, faultDir)
		writeClaudeManifest(t, faultDir, "not a directory")
		return faultDir
	}
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		t.Fatal(err)
	}
	removeClaudeFixture(t, marker)
	switch state {
	case "directory":
		if err := os.Mkdir(marker, 0o755); err != nil {
			t.Fatal(err)
		}
	case "fifo":
		if err := syscall.Mkfifo(marker, 0o644); err != nil {
			t.Fatal(err)
		}
	case "dangling-symlink", "looping-symlink", "usable-symlink":
		target := marker + ".missing"
		if state == "looping-symlink" {
			target = marker
		} else if state == "usable-symlink" {
			target = marker + ".target with spaces"
			writeClaudeManifest(t, target, `{"name":"legion"}`)
		}
		if err := os.Symlink(target, marker); err != nil {
			t.Fatal(err)
		}
	case "usable", "unreadable", "not-searchable", "empty", "not-json":
		body := `{"name":"legion"}`
		if state == "empty" {
			body = ""
		} else if state == "not-json" {
			body = "not JSON\n"
		}
		writeClaudeManifest(t, marker, body)
		if state == "unreadable" {
			chmodClaudeFixture(t, marker, 0)
		} else if state == "not-searchable" {
			chmodClaudeFixture(t, faultDir, 0o600)
			return faultDir
		}
	default:
		t.Fatalf("unknown marker fixture state %q", state)
	}
	return marker
}

func writeClaudeManifest(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func removeClaudeFixture(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}

func chmodClaudeFixture(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(path, info.Mode().Perm()); err != nil {
			t.Errorf("restore fixture permissions on %s: %v", path, err)
		}
	})
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// claudePluginTree records types, modes, symlink targets and readable file bytes.
// Permission errors are part of the fixture too; symlinks are never followed and
// non-regular entries, including the bare FIFO, are never opened.
func claudePluginTree(t *testing.T, root string) string {
	t.Helper()
	var state strings.Builder
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if walkErr != nil {
			fmt.Fprintf(&state, "%q error %v\n", rel, walkErr)
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			fmt.Fprintf(&state, "%q stat %v\n", rel, err)
			return nil
		}
		fmt.Fprintf(&state, "%q %s", rel, info.Mode())
		switch {
		case info.Mode().IsRegular():
			body, err := os.ReadFile(path)
			fmt.Fprintf(&state, " bytes %q error %v", body, err)
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			fmt.Fprintf(&state, " target %q error %v", target, err)
		}
		state.WriteByte('\n')
		return nil
	})
	if err != nil {
		t.Fatalf("record the plugin tree at %s: %v", root, err)
	}
	return state.String()
}

func checkClaudePluginDiagnostic(t *testing.T, stderr string, paths []string, fault string) {
	t.Helper()
	lines := linesHolding(stderr, "legion claude-plugins:")
	if len(lines) != 1 {
		t.Errorf("selector diagnostics = %q, want one legion claude-plugins: line; stderr: %s", lines, stderr)
		return
	}
	line := lines[0]
	for _, path := range paths {
		// A diagnostic naming a descendant does not name the faulty directory
		// itself: P/legion/roles/... cannot stand in for a root fault at P.
		if !strings.Contains(strings.ReplaceAll(line, path+"/", ""), path) {
			t.Errorf("selector diagnostic %q does not name %s", line, path)
		}
	}
	var reasons []string
	switch fault {
	case "unreadable":
		before, _, _ := strings.Cut(stderr, line)
		if strings.TrimSpace(before) == "" || !strings.Contains(before, paths[0]) {
			t.Errorf("unreadable marker diagnostic %q lacks the shell's preceding open error naming %s", stderr, paths[0])
		}
	case "not-regular":
		reasons = []string{"not a regular file"}
	case "not-directory":
		reasons = []string{"not a directory"}
	case "not-searchable":
		reasons = []string{"search", "permission denied"}
	case "symlink":
		reasons = []string{"symlink", "symbolic link", "not a regular file"}
	case "missing":
		reasons = []string{"missing", "absent", "not found", "does not exist", "not a directory"}
	}
	if len(reasons) > 0 && !slices.ContainsFunc(reasons, func(reason string) bool {
		return strings.Contains(strings.ToLower(line), reason)
	}) {
		t.Errorf("selector diagnostic %q does not state the %s fault", line, fault)
	}
}

// Setup may change the image's plugin files. The start wrapper must finish it
// before the selector inspects the layout, even though the daemon built argv first.
func TestClaudePluginSelectionRunsAfterSetup(t *testing.T) {
	t.Parallel()
	root := capabilitiestest.ClaudeRoot(t, "1")
	legacy := filepath.Join(root, "legion", ".claude-plugin", "plugin.json")
	plantClaudeMarker(t, legacy, filepath.Dir(legacy), "usable")
	recorder := newClaudeArgvRecorder(t, root)
	token, err := claim.NewToken("legion", "LEGION-208", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	l := launch{
		spec: runtime.SpawnSpec{
			Claim: token, Role: claim.RoleTester, Backend: runtime.BackendClaude, Generation: 3,
		},
		claude: claudeInputs{legion: recorder.path, session: "11111111-2222-4333-8444-555555555555"},
	}
	agent := l.claudeArgv()
	setup := []string{"/bin/sh", "-c", `rm -rf -- "$1"`, "legion-test-setup", filepath.Join(root, "legion", "roles")}
	argv := startArgv(filepath.Join(t.TempDir(), "state"), 3, nil, "", setup, agent, 0)
	run := recorder.run(t, argv, nil)
	if run.startErr != nil || run.exit != 0 || !run.ran || run.stdout != "" || run.stderr != "" {
		t.Fatalf("start after setup: exit %d, recorder ran %t, start error %v, stdout %q, stderr %q",
			run.exit, run.ran, run.startErr, run.stdout, run.stderr)
	}
	var dirs []string
	for i, word := range run.argv {
		if word == "--plugin-dir" && i+1 < len(run.argv) {
			dirs = append(dirs, run.argv[i+1])
		}
	}
	if want := []string{root, filepath.Join(root, "legion")}; !slices.Equal(dirs, want) {
		t.Errorf("plugin directories after setup = %q, want exactly %q", dirs, want)
	}
	if _, err := os.Stat(filepath.Join(root, "legion", "roles")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("setup left the current layout: %v", err)
	}
}

// A Claude Code start's bridge is the process the shim started: the start wrapper and the plugin
// selector each end in `exec "$@"`, so `legion claude-bridge` runs under the pid of the shim's
// direct child, where the launcher's session peer check looks for the executable the start names
// (AgentExecutable, the same `legion`), rather than as a grandchild it would refuse. The `legion`
// here is a script that writes its own pid ($$, which an exec keeps).
func TestAClaudeCodeStartsBridgeRunsUnderThePidTheShimStarted(t *testing.T) {
	t.Parallel()
	root := capabilitiestest.ClaudeRoot(t, "1")
	dir := searchableClaudeFixture(t)
	pidFile := filepath.Join(dir, "pid")
	legion := filepath.Join(dir, "legion")
	if err := execfile.Write(legion, []byte("#!/bin/sh\nprintf '%s' \"$$\" >"+shellQuote(pidFile)+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken("legion", "LEGION-208", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	l := launch{
		spec:   runtime.SpawnSpec{Claim: token, Role: claim.RoleTester, Backend: runtime.BackendClaude, Generation: 3},
		claude: claudeInputs{legion: legion, session: "11111111-2222-4333-8444-555555555555"},
	}
	argv := startArgv(filepath.Join(t.TempDir(), "state"), 3, nil, "", []string{"true"}, l.claudeArgv(), 0)
	for i := range argv {
		argv[i] = strings.ReplaceAll(argv[i], claudePluginDir, root)
	}
	if argv[0] != "/bin/sh" || !slices.Contains(argv, claudePluginSelector) {
		t.Fatalf("the start %q is not the start wrapper around the plugin selector, so this case proves nothing", argv)
	}
	cmd := exec.CommandContext(testwait.Context(t), argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the start: %v: %s", err, out)
	}
	ran, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the bridge never ran: %v: %s", err, out)
	}
	if want := fmt.Sprint(cmd.Process.Pid); string(ran) != want {
		t.Errorf("the bridge ran as pid %s, want %s, the process the shim started", ran, want)
	}
}

// agentArgv executes a rendered launch through the inventory's bridge recorder.
func (r claudeArgvRecorder) agentArgv(t *testing.T, l launch, agent []string) []string {
	t.Helper()
	l.claude.legion = r.path
	run := r.run(t, l.agentArgv(agent), nil)
	if run.startErr != nil || run.exit != 0 || !run.ran || run.stdout != "" || run.stderr != "" {
		t.Fatalf("effective Claude command: exit %d, recorder ran %t, start error %v, stdout %q, stderr %q",
			run.exit, run.ran, run.startErr, run.stdout, run.stderr)
	}
	return run.argv
}

func newClaudeLayoutRecorder(t *testing.T, legacy bool) claudeArgvRecorder {
	t.Helper()
	root := capabilitiestest.ClaudeRoot(t, "1")
	if legacy {
		removeClaudeFixture(t, filepath.Join(root, "legion", "roles"))
		marker := filepath.Join(root, "legion", ".claude-plugin", "plugin.json")
		plantClaudeMarker(t, marker, filepath.Dir(marker), "usable")
	}
	return newClaudeArgvRecorder(t, root)
}
