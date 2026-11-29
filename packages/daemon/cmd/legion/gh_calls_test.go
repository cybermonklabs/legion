package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// testGhCallReportEveryEnv names, to this package's test binary run as `legion` (TestMain), how
// often a `legion gh` call writes its line while it runs (ghCallReportEvery), as a Go duration.
const testGhCallReportEveryEnv = "LEGION_TEST_GH_CALL_REPORT_EVERY"

// testGhShimPIDEnv names, to this package's test binary run as `legion` (TestMain), the pid of the
// one stand-in shim its `legion gh` may write its line on (ghIsShim).
const testGhShimPIDEnv = "LEGION_TEST_SHIM_PID"

// ghShimScript is a stand-in for a role's `legion worker-shim`, run as `sh worker-shim <args>` in
// its own directory so that its argv[1] is `worker-shim`, as the shim's is: it names itself to the
// command (testGhShimPIDEnv) unless LEGION_TEST_SHIM_UNNAMED is set, and runs `legion gh <args>`
// with that command's standard output and standard error in files of the test's (both in the
// output's file, as `2>&1` puts them, under LEGION_TEST_SHIM_MERGE), as an agent's tool call reads
// its own pipes, and keeps its own standard error, the container's log, a pipe the test reads. The
// command runs in a subshell that execs it, since dash applies a simple command's redirections in
// the shell itself before it forks, and the shim's own standard error would then be the file; the
// shell waits for the subshell, so the shim stays the command's parent.
const ghShimScript = `cd "$LEGION_TEST_SHIM_DIR" || exit 125
[ -n "$LEGION_TEST_SHIM_UNNAMED" ] || { ` + testGhShimPIDEnv + `=$$; export ` + testGhShimPIDEnv + `; }
if [ -n "$LEGION_TEST_SHIM_MERGE" ]; then
  (exec "$LEGION_TEST_SHIM_LEGION" gh "$@" >"$LEGION_TEST_SHIM_OUT" 2>&1)
else
  (exec "$LEGION_TEST_SHIM_LEGION" gh "$@" >"$LEGION_TEST_SHIM_OUT" 2>"$LEGION_TEST_SHIM_ERR")
fi
status=$?
exit $status
`

// ghShimRun is one `legion gh` run under the stand-in shim: what the caller read on its standard
// output and standard error, its exit status, and the container's log.
type ghShimRun struct {
	code           int
	stdout, stderr string
	log            *testlog.Buffer
}

// lines are the `legion_gh_calls` lines the container's log holds, decoded.
func (r ghShimRun) lines(t *testing.T) []map[string]any {
	t.Helper()
	return ghCallLines(t, r.log.String())
}

func ghCallLines(t *testing.T, log string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, text := range strings.Split(log, "\n") {
		if !strings.Contains(text, `"msg":"legion_gh_calls"`) {
			continue
		}
		var line map[string]any
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			t.Fatalf("a line of the container's log is no JSON object: %q: %v", text, err)
		}
		lines = append(lines, line)
	}
	return lines
}

// ghShim starts `legion gh args…` as legionCommand builds it, in dir with stdin, under the
// stand-in shim, with the caller's standard error at callerErr (a file of the test's where it is
// "", which the run then reads), and returns a wait for its end.
func ghShim(t *testing.T, dir, callerErr string, env map[string]string, stdin string, args ...string) (log *testlog.Buffer, wait func() ghShimRun) {
	t.Helper()
	shimDir, records := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(shimDir, "worker-shim"), []byte(ghShimScript), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(records, "stdout")
	readErr := callerErr == ""
	if readErr {
		callerErr = filepath.Join(records, "stderr")
	}
	legion := legionCommand(t, dir, env, "gh")
	shim := exec.Command("/bin/sh", append([]string{"worker-shim"}, args...)...)
	shim.Dir = shimDir
	shim.Env = append(legion.Env, "LEGION_TEST_SHIM_DIR="+dir, "LEGION_TEST_SHIM_LEGION="+legion.Path,
		"LEGION_TEST_SHIM_OUT="+out, "LEGION_TEST_SHIM_ERR="+callerErr)
	shim.Stdin = strings.NewReader(stdin)
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	shim.Stderr = write
	if err := shim.Start(); err != nil {
		t.Fatal(err)
	}
	_ = write.Close()
	log = &testlog.Buffer{}
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		_, _ = io.Copy(log, read)
		_ = read.Close()
	}()
	return log, func() ghShimRun {
		t.Helper()
		err := shim.Wait()
		code := 0
		var exited *exec.ExitError
		switch {
		case errors.As(err, &exited):
			code = exited.ExitCode()
		case err != nil:
			t.Fatalf("the stand-in shim: %v", err)
		}
		testwait.Receive(t, "the end of the container's log", copied)
		run := ghShimRun{code: code, stdout: readRecord(t, out), log: log}
		if readErr {
			run.stderr = readRecord(t, callerErr)
		}
		return run
	}
}

// ghCountingStandIn is a stand-in real gh that writes, under GH_DEBUG, the lines gh 2.98.0 writes
// there (ghDebugStream's shapes) among its own standard error, which is ghOwnStderrOf: two REST
// reads of acme/widgets, one GraphQL request and one answered from gh's cache. It records the
// GH_DEBUG it was handed in GH_STANDIN_DEBUG_SEEN. Where GH_STANDIN_RELEASE names a file it waits,
// after the first two requests, until that file is there, and then makes one more REST read.
// It answers help and the guard's visibility reads as ghStandInPrefix's stand-ins do, each read
// with gh's three debug lines for its one request, and exits 7.
func ghCountingStandIn(t *testing.T) string {
	t.Helper()
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	debug := func(lines ...string) string {
		var b strings.Builder
		for _, line := range lines {
			b.WriteString(`[ -n "$GH_DEBUG" ] && printf '%s\n' '` + line + `' >&2` + "\n")
		}
		return b.String()
	}
	at := "* Request at 2026-11-29 21:20:21.669212072 +0000 UTC m=+0.108311120"
	request := func(url, took string) string {
		return debug(at, "* Request to "+url, "* Request took "+took)
	}
	script := ghStandInHelp(help) +
		"case \" $* \" in\n" +
		ghVisibilityReadArgv + ")\n" +
		"  printf 'visibility %s\\n' \"$*\" >>\"${GH_STANDIN_RECORD:-/dev/null}\"\n" +
		indent(request("https://api.github.com/repos/acme/widgets", "41ms")) +
		"  echo \"${GH_STANDIN_VISIBILITY:-public}\"\n" +
		"  exit 0;;\n" +
		"esac\n" +
		"printf '%s\\n' \"${GH_DEBUG-unset}\" >\"${GH_STANDIN_DEBUG_SEEN:-/dev/null}\"\n" +
		debug("[git remote -v]") +
		"printf 'gh: a line of its own\\n' >&2\n" +
		request("https://api.github.com/repos/acme/widgets/pulls/1", "180ms") +
		"printf 'Waiting' >&2\n" +
		request("https://api.github.com/graphql", "300ms") +
		"printf ' and done\\n' >&2\n" +
		request("https://api.github.com/graphql", "120µs") +
		"if [ -n \"$GH_STANDIN_RELEASE\" ]; then\n" +
		"  while [ ! -e \"$GH_STANDIN_RELEASE\" ]; do sleep 0.05; done\n" +
		"fi\n" +
		request("https://api.github.com/repos/acme/widgets/actions/runs/7/jobs?per_page=100", "90ms") +
		"printf 'gh: its last line\\n' >&2\n" +
		"exit 7\n"
	stub := filepath.Join(t.TempDir(), "gh")
	if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return stub
}

// ghOwnStderrOf is what ghCountingStandIn writes to its standard error of its own.
const ghOwnStderrOf = "gh: a line of its own\nWaiting and done\ngh: its last line\n"

func indent(lines string) string {
	var b strings.Builder
	for _, line := range strings.SplitAfter(lines, "\n") {
		if line != "" {
			b.WriteString("  " + line)
		}
	}
	return b.String()
}

// ghCountRig is the environment of a `legion gh` call against ghCountingStandIn: the bundle, a
// shared check, the deployment's manifest digest, the proven digest (so a read is checked alone)
// and the role's own variables, with the state directory and the records under a directory of
// the test's.
func ghCountRig(t *testing.T, check string) (env map[string]string, seen string) {
	t.Helper()
	root, defaultDir := gitCredentialBundle(t)
	records := t.TempDir()
	seen = filepath.Join(records, "debug-seen")
	env = map[string]string{
		"LEGION_GH_PATH": ghCountingStandIn(t), "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
		"PUBLIC_LEAK_CHECK": check, leakguard.CheckerVar: ghManifestOf(t, check), testProvenCheckEnv: ghProvenProgramSHA256,
		"GH_STANDIN_RECORD": filepath.Join(records, "gh"), "GH_STANDIN_DEBUG_SEEN": seen,
		"LEAK_CHECK_RECORD": filepath.Join(records, "check"), "XDG_STATE_HOME": filepath.Join(records, "state"),
		"LEGION_ROLE": "tester", "LEGION_ISSUE": "ACME-9", "LEAK_CHECK_STANDIN_TARGET": "acme/widgets",
		"GIT_AUTHOR_NAME": "legion-reviewer[bot]",
	}
	return env, seen
}

// number reads a count of a line, -1 where the line has none.
func number(line map[string]any, key string) int {
	if v, ok := line[key].(float64); ok {
		return int(v)
	}
	return -1
}

// A `legion gh` call counts the requests its gh made, from the lines gh writes under the GH_DEBUG
// it is handed, and writes one JSON line for the call on the container's log — the standard error
// of the role's shim — and nothing of it to the caller: the caller's standard error is byte for
// byte gh's own, without a debug line, and its standard output and exit status are gh's. The line
// names the role, the issue, the App the role's commits name, the owner whose token ran it and the
// repository, gh's command path, the REST requests by path, the GraphQL ones and the one gh's cache
// answered, how much of the guard ran, its time and its status. A caller that set GH_DEBUG itself
// reads the same: ghChildKeeps never handed gh a caller's GH_DEBUG, and the call is counted.
func TestLegionGhLogsEachCallsRequestsOnTheContainersLog(t *testing.T) {
	t.Parallel()
	for _, callerDebug := range []string{"", "api"} {
		t.Run("caller GH_DEBUG="+callerDebug, func(t *testing.T) {
			t.Parallel()
			env, seen := ghCountRig(t, ghCheckAt(t, ghCheckPasses))
			if callerDebug != "" {
				env["GH_DEBUG"] = callerDebug
			}
			_, wait := ghShim(t, t.TempDir(), "", env, "", "pr", "view", "1", "-R", "acme/widgets")
			run := wait()
			if run.code != 7 || run.stderr != ghOwnStderrOf || run.stdout != "" {
				t.Fatalf("legion gh = exit %d, stdout %q, stderr %q; want gh's own: exit 7, nothing, %q", run.code, run.stdout, run.stderr, ghOwnStderrOf)
			}
			if got := strings.TrimSpace(readRecord(t, seen)); got != ghDebugValue {
				t.Errorf("gh was handed GH_DEBUG=%q, want %q", got, ghDebugValue)
			}
			lines := run.lines(t)
			if len(lines) != 1 {
				t.Fatalf("the container's log holds %d lines of the call, want 1: %q", len(lines), run.log.String())
			}
			line := lines[0]
			for key, want := range map[string]any{
				"final": true, "counted": true, "role": "tester", "issue": "ACME-9", "app_slug": "legion-reviewer",
				"owner": "acme", "repository": "acme/widgets", "command": "pr view", "guard": ghGuardCheckedOnly,
			} {
				if line[key] != want {
					t.Errorf("the line's %s is %v, want %v: %v", key, line[key], want, line)
				}
			}
			for key, want := range map[string]int{"rest": 2, "graphql": 2, "cached": 1, "other_hosts": 0, "status": 7} {
				if got := number(line, key); got != want {
					t.Errorf("the line's %s is %d, want %d: %v", key, got, want, line)
				}
			}
			paths, _ := line["rest_paths"].(map[string]any)
			if want := map[string]any{"pulls/*": float64(1), "actions/runs/*/jobs": float64(1)}; !maps.Equal(paths, want) {
				t.Errorf("the line's rest_paths are %v, want %v", paths, want)
			}
			if strings.Contains(run.stderr+run.stdout, "legion_gh_calls") {
				t.Errorf("the caller read the call's line: %q", run.stderr)
			}
		})
	}
}

// A call that runs a while writes its line while it runs, at most ghCallReportEvery apart (set short
// here), each with the requests made since the line before: the line written while gh waits counts
// the requests made before the wait, the lines after it count the one after it, whichever of them
// was written when it was made, and the lines' sum is every request once.
func TestALongLegionGhCallWritesItsLineWhileItRuns(t *testing.T) {
	t.Parallel()
	env, _ := ghCountRig(t, ghCheckAt(t, ghCheckPasses))
	release := filepath.Join(t.TempDir(), "release")
	env["GH_STANDIN_RELEASE"], env[testGhCallReportEveryEnv] = release, "100ms"
	log, wait := ghShim(t, t.TempDir(), "", env, "", "pr", "view", "1", "-R", "acme/widgets")
	testwait.Until(t, "a line of the call written while gh waits, counting the requests made before it", func() (string, bool) {
		text := log.String()
		for _, line := range ghCallLines(t, text) {
			if line["final"] == false && number(line, "rest") == 1 {
				return text, true
			}
		}
		return text, false
	})
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	run := wait()
	if run.code != 7 || run.stderr != ghOwnStderrOf {
		t.Fatalf("legion gh = exit %d, stderr %q; want exit 7 and %q", run.code, run.stderr, ghOwnStderrOf)
	}
	lines := run.lines(t)
	last := lines[len(lines)-1]
	if last["final"] != true || number(last, "status") != 7 {
		t.Fatalf("the last line is %v, want the final one with status 7", last)
	}
	sum := map[string]int{}
	for _, line := range lines[:len(lines)-1] {
		if line["final"] != false || line["status"] != nil {
			t.Errorf("a line before the last is %v, want one with final false and no status", line)
		}
	}
	for _, line := range lines {
		for _, key := range []string{"rest", "graphql", "cached"} {
			sum[key] += number(line, key)
		}
	}
	if want := map[string]int{"rest": 2, "graphql": 2, "cached": 1}; !maps.Equal(sum, want) {
		t.Errorf("the lines count %v in sum, want each request once, %v: %v", sum, want, lines)
	}
	waiting := slices.IndexFunc(lines, func(line map[string]any) bool { return line["final"] == false && number(line, "rest") == 1 })
	after := 0
	for _, line := range lines[waiting+1:] {
		after += max(0, number(line, "rest"))
	}
	if waiting < 0 || after != 1 {
		t.Errorf("the lines after the one written while gh waited (at %d) count %d REST requests, want the one made after the wait: %v", waiting, after, lines)
	}
}

// The leak guard's own visibility read of a call guarded whole is a `legion gh` of its own, which
// hands its count to the call's line (ghGuardCountsVar) and writes none of its own: the call's line
// names the guard whole, the read's source and its one REST request. A call the shared check alone
// read makes no such read. Where the call can make no file for the hand-over (no state directory),
// the read writes its own line, marked as the guard's read.
func TestTheGuardsOwnVisibilityReadIsCountedOnTheCallsLine(t *testing.T) {
	t.Parallel()
	write := []string{"pr", "comment", "1", "-R", "acme/widgets", "--body", "a plain comment"}
	for _, tc := range []struct {
		name               string
		args               []string
		noState            bool
		guard, source      string
		guardREST, ownRead int
	}{
		{name: "a write guarded whole", args: write, guard: ghGuardWhole, source: "github", guardREST: 1},
		{name: "a read the check alone cleared", args: []string{"pr", "view", "1", "-R", "acme/widgets"}, guard: ghGuardCheckedOnly},
		{name: "a write with no state directory", args: write, noState: true, guard: ghGuardWhole, source: "github", ownRead: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, _ := ghCountRig(t, ghCheckAt(t, ghCheckPasses))
			env[leakguard.RulesFileVar] = leakguardtest.WriteRules(t, t.TempDir())
			if tc.noState {
				delete(env, "XDG_STATE_HOME")
			}
			_, wait := ghShim(t, t.TempDir(), "", env, "", tc.args...)
			run := wait()
			if run.code != 7 {
				t.Fatalf("legion gh %q = exit %d, stderr %q; want gh's exit 7", tc.args, run.code, run.stderr)
			}
			var call, reads []map[string]any
			for _, line := range run.lines(t) {
				if line["visibility_read"] == true {
					reads = append(reads, line)
				} else {
					call = append(call, line)
				}
			}
			if len(call) != 1 {
				t.Fatalf("the container's log holds %d lines of the call, want 1: %q", len(call), run.log.String())
			}
			line := call[0]
			guardREST := max(0, number(line, "guard_rest"))
			if line["guard"] != tc.guard || line["guard_source"] != map[bool]any{true: tc.source, false: nil}[tc.source != ""] || guardREST != tc.guardREST {
				t.Errorf("the call's line says guard %v, source %v, guard_rest %d; want %s, %q, %d: %v", line["guard"], line["guard_source"], guardREST, tc.guard, tc.source, tc.guardREST, line)
			}
			if len(reads) != tc.ownRead {
				t.Fatalf("the guard's read wrote %d lines of its own, want %d: %q", len(reads), tc.ownRead, run.log.String())
			}
			for _, read := range reads {
				if read["command"] != "api" || number(read, "rest") != 1 || read["repository"] != "acme/widgets" {
					t.Errorf("the guard's read's own line is %v, want `api` with one REST request of acme/widgets", read)
				}
			}
		})
	}
}

// A caller whose standard error is a terminal gets gh's standard error as it is, a terminal gh
// reads its spinner and colour from: gh is handed no GH_DEBUG, and the call's line says its count
// is missing and why.
func TestALegionGhCallWithATerminalForStandardErrorIsNotCounted(t *testing.T) {
	t.Parallel()
	master, slave := ghOpenPty(t)
	go func() { _, _ = io.Copy(io.Discard, master) }()
	env, seen := ghCountRig(t, ghCheckAt(t, ghCheckPasses))
	_, wait := ghShim(t, t.TempDir(), slave, env, "", "pr", "view", "1", "-R", "acme/widgets")
	run := wait()
	if run.code != 7 {
		t.Fatalf("legion gh = exit %d; want gh's exit 7", run.code)
	}
	if got := strings.TrimSpace(readRecord(t, seen)); got != "unset" {
		t.Errorf("gh was handed GH_DEBUG=%q under a terminal, want none", got)
	}
	lines := run.lines(t)
	if len(lines) != 1 {
		t.Fatalf("the container's log holds %d lines of the call, want 1: %q", len(lines), run.log.String())
	}
	line := lines[0]
	if line["counted"] != false || !strings.Contains(line["uncounted"].(string), "terminal") || line["rest"] != nil {
		t.Errorf("the line of a call under a terminal is %v, want counted false, why naming the terminal, and no count", line)
	}
}

// ghOpenPty opens a pseudo-terminal and returns its master and the path of its slave.
func ghOpenPty(t *testing.T) (*os.File, string) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open a pseudo-terminal: %v", err)
	}
	t.Cleanup(func() { _ = master.Close() })
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatalf("unlock the pseudo-terminal: %v", err)
	}
	n, err := unix.IoctlGetUint32(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatalf("name the pseudo-terminal: %v", err)
	}
	return master, "/dev/pts/" + strconv.FormatUint(uint64(n), 10)
}

// A `legion gh` with no shim above it, as in a tmux pane or a test, writes no line anywhere, and
// a shim whose standard error is no pipe, as a pane's terminal, takes none: ghContainerLog opens
// only a pipe.
func TestNoContainersLogIsAShimsTerminal(t *testing.T) {
	t.Parallel()
	master, slave := ghOpenPty(t)
	_ = master
	if file := ghOpenPipe(slave); file != nil {
		_ = file.Close()
		t.Fatalf("ghOpenPipe opened the terminal %s", slave)
	}
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	file := ghOpenPipe("/proc/self/fd/" + strconv.Itoa(int(write.Fd())))
	if file == nil {
		t.Fatal("ghOpenPipe opened no pipe")
	}
	defer file.Close()
	if _, err := file.Write([]byte("line\n")); err != nil {
		t.Fatal(err)
	}
	if got, err := bufio.NewReader(read).ReadString('\n'); err != nil || got != "line\n" {
		t.Fatalf("the pipe read %q, %v; want the line", got, err)
	}
}

// Through the real gh, against the capture proxy standing in for GitHub, a `legion gh` call's line
// counts the requests gh logged, and the guard's own read beside them, and the caller's standard
// error is what the same gh writes run directly with no GH_DEBUG: gh's own debug framing is what
// the filter reads, not a stand-in's copy of it. gh's on-disk cache answers a second `gh api
// --cache` of one path with no request, which gh logs as a request all the same.
func TestRealGhsRequestsAreCountedAsTheProxyReceivedThem(t *testing.T) {
	t.Parallel()
	candidates, named := realGHCandidates()
	if len(candidates) == 0 {
		t.Skip("no gh on this machine that is not a script: this test drives the real one")
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git on this machine")
	}
	proxy := startCaptureProxy(t)
	root := filepath.Join(t.TempDir(), "gh")
	if _, err := ghconfig.WriteBundle(root, ghconfig.Bundle{Default: "acme", Dirs: map[string]ghconfig.Rendered{
		"acme": ghconfig.Render("ghs_acme_write", "implement", time.Now().Add(time.Hour)),
	}}); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	env := map[string]string{
		"PATH": ghWrapperDir(t) + ":" + filepath.Dir(git) + ":/usr/bin:/bin", "HOME": home,
		"XDG_CONFIG_HOME": filepath.Join(home, ".config"), "XDG_STATE_HOME": filepath.Join(home, ".state"),
		"XDG_DATA_HOME": filepath.Join(home, ".data"), "XDG_CACHE_HOME": filepath.Join(home, ".cache"),
		"HTTPS_PROXY": proxy.url, "https_proxy": proxy.url, "NO_PROXY": "", "no_proxy": "",
		"SSL_CERT_FILE": proxy.caFile, "NO_COLOR": "1", "GH_TOKEN": "", "GITHUB_TOKEN": "", "GH_HOST": "",
		"GH_NO_UPDATE_NOTIFIER": "1", "GH_PROMPT_DISABLED": "1", "GH_TELEMETRY": "false",
		"GH_CONFIG_DIR": ghconfig.Dir(root, "acme"), "LEGION_GH_OWNERS_DIR": root,
		"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null",
		"PUBLIC_LEAK_CHECK":    leakguardtest.Write(t, t.TempDir(), ghCheckPasses),
		leakguard.RulesFileVar: leakguardtest.WriteRules(t, t.TempDir()),
		testGhChildEnv:         "SSL_CERT_FILE=" + proxy.caFile + "\nSSL_CERT_DIR=" + t.TempDir(),
		"LEGION_ROLE":          "implementer",
		"LEGION_ISSUE":         "ACME-9",
	}
	direct := func(gh string, args ...string) (stderr string, err error) {
		cmd := exec.Command(gh, args...)
		cmd.Dir = home
		for name, value := range env {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
		var errb strings.Builder
		cmd.Stderr = &errb
		err = cmd.Run()
		return errb.String(), err
	}
	// The real gh is the first candidate that sends acme's token run directly, as
	// TestRealGhAndGitSendTheTargetOwnersToken chooses it.
	gh := ""
	for _, candidate := range candidates {
		_, err := direct(candidate, "api", "repos/acme/widgets/pulls/9")
		if sent := proxy.take(); len(sent) > 0 && sent[0].auth == "token ghs_acme_write" {
			gh = candidate
			break
		}
		if _, exited := err.(*exec.ExitError); named && !exited {
			t.Fatalf("LEGION_GH_PATH %s did not run: %v", candidate, err)
		}
	}
	if gh == "" {
		t.Skip("no gh on PATH reads GH_CONFIG_DIR as gh does; set LEGION_GH_PATH to the real gh")
	}
	env["LEGION_GH_PATH"] = gh
	t.Logf("the real gh under test is %s", gh)
	wantStderr, _ := direct(gh, "api", "repos/acme/widgets/pulls/9")
	proxy.take()

	// network is how many of gh's logged requests reached the proxy: the second cacheable read is
	// answered from gh's on-disk cache, which gh logs as a request all the same. Whether the line
	// counts it as cached rests on the time gh's cache took, which a loaded machine sets; the
	// filter's own test holds that rule to fixed times.
	type want struct{ rest, network, guardREST int }
	for _, tc := range []struct {
		name   string
		args   []string
		answer bool
		stderr string
		want   want
	}{
		{name: "a read GitHub refuses", args: []string{"api", "repos/acme/widgets/pulls/9"}, stderr: wantStderr, want: want{rest: 1, network: 1, guardREST: 1}},
		{name: "a cacheable read", args: []string{"api", "--cache", "1h", "repos/acme/widgets/issues/1"}, answer: true, want: want{rest: 1, network: 1, guardREST: 1}},
		{name: "the same read again", args: []string{"api", "--cache", "1h", "repos/acme/widgets/issues/1"}, answer: true, want: want{rest: 1, network: 0, guardREST: 1}},
	} {
		if tc.answer {
			proxy.answer("GET /repos/acme/widgets/issues/1", `{"number":1,"title":"a title"}`)
		}
		_, wait := ghShim(t, home, "", env, "", tc.args...)
		run := wait()
		sent := proxy.take()
		proxy.clearAnswers()
		if run.stderr != tc.stderr {
			t.Errorf("%s: the caller read %q on its standard error, want gh's own, %q", tc.name, run.stderr, tc.stderr)
		}
		lines := run.lines(t)
		if len(lines) != 1 {
			t.Fatalf("%s: the container's log holds %d lines of the call, want 1: %q", tc.name, len(lines), run.log.String())
		}
		line := lines[0]
		guardREST := max(0, number(line, "guard_rest"))
		got := want{rest: number(line, "rest"), network: len(sent) - guardREST, guardREST: guardREST}
		if got != tc.want || number(line, "graphql") != 0 || number(line, "other_hosts") != 0 {
			t.Errorf("%s: the line counts REST %d and the guard's %d, GraphQL %d, other hosts %d, and the proxy received %d of gh's; want %+v and none: %v %+v",
				tc.name, got.rest, got.guardREST, number(line, "graphql"), number(line, "other_hosts"), got.network, tc.want, line, sent)
		}
		if cached := number(line, "cached"); cached < 0 || cached > got.rest {
			t.Errorf("%s: the line counts %d cached of %d REST requests", tc.name, cached, got.rest)
		}
		t.Logf("%s: cached %d", tc.name, number(line, "cached"))
	}
}

// A `legion gh` under a `worker-shim` writes its line there only where the shim is the role's:
// in the legion binary one above a role's process (ghRoleShim), and in this package's tests only
// the stand-in the test names, so a test run in a role's pod writes nothing on that pod's log. A
// stand-in the test does not name takes no line.
func TestALegionGhCallWritesOnlyOnTheShimItIsGiven(t *testing.T) {
	t.Parallel()
	if !ghRoleShim(map[string]string{"LEGION_ROLE": "tester"}, 2) || ghRoleShim(map[string]string{}, 2) {
		t.Errorf("ghRoleShim takes a shim above a role's process %v and above another %v; want the first alone",
			ghRoleShim(map[string]string{"LEGION_ROLE": "tester"}, 2), ghRoleShim(map[string]string{}, 2))
	}
	env, _ := ghCountRig(t, ghCheckAt(t, ghCheckPasses))
	env["LEGION_TEST_SHIM_UNNAMED"] = "1"
	_, wait := ghShim(t, t.TempDir(), "", env, "", "pr", "view", "1", "-R", "acme/widgets")
	run := wait()
	if run.code != 7 || run.stderr != ghOwnStderrOf {
		t.Fatalf("legion gh = exit %d, stderr %q; want gh's exit 7 and %q", run.code, run.stderr, ghOwnStderrOf)
	}
	if log := run.log.String(); log != "" {
		t.Errorf("a shim the test did not name took %q", log)
	}
}

// A caller whose standard output and standard error are one file, as under `2>&1`, reads gh's two
// streams in the order gh wrote them: gh is handed no GH_DEBUG and writes both itself, and the
// call's line says its count is missing and why.
func TestALegionGhCallWhoseTwoStreamsAreOneFileIsNotCounted(t *testing.T) {
	t.Parallel()
	env, seen := ghCountRig(t, ghCheckAt(t, ghCheckPasses))
	env["LEGION_TEST_SHIM_MERGE"] = "1"
	_, wait := ghShim(t, t.TempDir(), "", env, "", "pr", "view", "1", "-R", "acme/widgets")
	run := wait()
	if run.code != 7 || run.stdout != ghOwnStderrOf {
		t.Fatalf("legion gh 2>&1 = exit %d, output %q; want gh's exit 7 and %q", run.code, run.stdout, ghOwnStderrOf)
	}
	if got := strings.TrimSpace(readRecord(t, seen)); got != "unset" {
		t.Errorf("gh was handed GH_DEBUG=%q under 2>&1, want none", got)
	}
	lines := run.lines(t)
	if len(lines) != 1 {
		t.Fatalf("the container's log holds %d lines of the call, want 1: %q", len(lines), run.log.String())
	}
	if line := lines[0]; line["counted"] != false || !strings.Contains(line["uncounted"].(string), "one file") || line["rest"] != nil {
		t.Errorf("the line of a call under 2>&1 is %v, want counted false, why naming the one file, and no count", line)
	}
}

// `legion gh auth git-credential` writes a line only where it reads a fork from GitHub, for a
// fork whose owner the bundle holds no directory for: one REST read of the fork with
// GH_CONFIG_DIR's token. A repository the bundle serves is answered from its files, with no read
// and no line.
func TestTheCredentialHelpersForkReadIsCountedOnItsLine(t *testing.T) {
	t.Parallel()
	root, acme := gitCredentialBundle(t)
	github := newFakeGitHub(t, "ghs_acme_write", printsAnswer(forkReadFixture(t, "fork-of-a-served-repository.http"), 0))
	env := map[string]string{
		"LEGION_GH_PATH": filepath.Join(t.TempDir(), "gh"), "GH_CONFIG_DIR": acme, "LEGION_GH_OWNERS_DIR": root,
		testCurlEnv: github.program, "LEGION_ROLE": "implementer", "LEGION_ISSUE": "ACME-9",
	}
	for _, tc := range []struct {
		name, path string
		lines      int
	}{
		{name: "a fork", path: "outside-author/sample-project.git", lines: 1},
		{name: "a served repository", path: "acme/widgets.git", lines: 0},
	} {
		_, wait := ghShim(t, t.TempDir(), "", env, forkRequest(tc.path), "auth", "git-credential", "get")
		run := wait()
		if run.code != 0 || run.stdout != "username=x-access-token\npassword=ghs_acme_write\n" {
			t.Fatalf("%s: legion gh auth git-credential get = exit %d, stdout %q, stderr %q; want acme's token", tc.name, run.code, run.stdout, run.stderr)
		}
		lines := run.lines(t)
		if len(lines) != tc.lines {
			t.Fatalf("%s: the container's log holds %d lines, want %d: %q", tc.name, len(lines), tc.lines, run.log.String())
		}
		for _, line := range lines {
			paths, _ := line["rest_paths"].(map[string]any)
			if line["command"] != "auth git-credential" || line["repository"] != "outside-author/sample-project" || line["owner"] != "acme" ||
				number(line, "rest") != 1 || !maps.Equal(paths, map[string]any{"repo": float64(1)}) || number(line, "status") != 0 {
				t.Errorf("%s: the fork read's line is %v, want `auth git-credential` with one REST read of the fork by acme's token, status 0", tc.name, line)
			}
		}
	}
	if runs := github.runs(t); len(runs) != 1 {
		t.Errorf("the fake GitHub ran %d times, want the fork's one read", len(runs))
	}
}

// A guard's visibility read that ran past ghCallReportEvery wrote a line of its own with what it
// had made by then; its hand-over to the call that ran the guard carries only what that line did
// not, so the sum of the two counts each request once.
func TestAVisibilityReadHandsOverOnlyWhatNoLineCarried(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "guard-reads")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	read := &ghCallRecord{env: map[string]string{ghGuardCountsVar: path}, visibilityRead: true}
	read.gh = ghRequests{rest: map[string]int{"repo": 2}, graphql: 1}
	read.sentGh = ghRequests{rest: map[string]int{"repo": 1}, graphql: 1}
	if !read.handGuardCounts() {
		t.Fatal("the hand-over was not taken")
	}
	if got, want := strings.TrimSpace(readRecord(t, path)), `{"rest":1,"graphql":0,"other_hosts":0,"cached":0}`; got != want {
		t.Errorf("the read handed over %s, want what its own line did not carry, %s", got, want)
	}
}
