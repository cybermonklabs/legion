package main

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghroute/ghroutetest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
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
// output's file, as `2>&1` puts them, under LEGION_TEST_SHIM_MERGE), and keeps its own standard
// error, the container's log, a pipe the test reads. The command runs in a subshell that execs it,
// since dash applies a simple command's redirections in the shell itself before it forks, and the
// shim's own standard error would then be the file; the shell waits for the subshell, so the shim
// stays the command's parent.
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
// output (both streams, under LEGION_TEST_SHIM_MERGE) and standard error, its exit status, and the
// container's log.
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

// ghStandInPart is one write of ghCountingStandIn's own output, to its standard error where err
// is set, else to its standard output.
type ghStandInPart struct {
	err  bool
	text string
}

// ghStandInOwn is ghCountingStandIn's own output, part by part, around its requests, numbered by
// the request each part follows: a line on each stream, a partial line of standard error a debug
// line is glued onto, and a partial line of standard error that ends with the start of a debug
// line (`* Req`), which the filter holds until its line ends.
var ghStandInOwn = [][]ghStandInPart{
	{{err: true, text: "gh: a line of its own\n"}},
	{{text: "{\"number\":1}\n"}, {err: true, text: "Waiting"}},
	{{err: true, text: " and done\n"}},
	{{err: true, text: "progress * Req"}, {text: "out\n"}, {err: true, text: "uest is a word\n"}},
	{{err: true, text: "gh: its last line\n"}},
}

// ghOwnOf is ghStandInOwn's bytes on standard error (err), else on standard output.
func ghOwnOf(err bool) string {
	var b strings.Builder
	for _, parts := range ghStandInOwn {
		for _, part := range parts {
			if part.err == err {
				b.WriteString(part.text)
			}
		}
	}
	return b.String()
}

// ghVerboseExchange is what `gh api --verbose` prints on standard output for one request, as gh
// 2.98.0 prints it (httpretty's request lines, the request's and response's headers, the body).
const ghVerboseExchange = ghDebugAtLine +
	"* Request to https://api.github.com/repos/acme/widgets/pulls/1\n" +
	"> GET /repos/acme/widgets/pulls/1 HTTP/1.1\n> Accept: */*\n\n" +
	"< HTTP/2.0 200 OK\n< Content-Type: application/json\n\n" +
	"{\"number\":1}\n" +
	"* Request took 120ms\n"

// ghCountingStandIn is a stand-in real gh. Under GH_DEBUG it writes the lines gh 2.98.0 writes
// there (ghDebugStream's shapes) on its standard error beside ghStandInOwn's: a git command, then
// two REST reads of acme/widgets, two GraphQL requests, the second answered from gh's cache. It
// records the GH_DEBUG it was handed in GH_STANDIN_DEBUG_SEEN. Where GH_STANDIN_RELEASE names a
// file it waits, before its last REST read, until that file is there. Under `api --verbose` it
// prints ghVerboseExchange on standard output and one line of its own on standard error, and exits
// 0. It answers help and the guard's visibility reads as ghStandInPrefix's stand-ins do, each read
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
	request := func(url, took string) string {
		return debug(strings.TrimSuffix(ghDebugAtLine, "\n"), "* Request to "+url, "* Request took "+took)
	}
	own := func(i int) string {
		var b strings.Builder
		for _, part := range ghStandInOwn[i] {
			b.WriteString("printf '%s' '" + part.text + "'")
			if part.err {
				b.WriteString(" >&2")
			}
			b.WriteString("\n")
		}
		return b.String()
	}
	script := ghStandInHelp(help) +
		"case \" $* \" in\n" +
		ghVisibilityReadArgv + ")\n" +
		"  printf 'visibility %s\\n' \"$*\" >>\"${GH_STANDIN_RECORD:-/dev/null}\"\n" +
		indent(request("https://api.github.com/repos/acme/widgets", "41ms")) +
		"  echo \"${GH_STANDIN_VISIBILITY:-public}\"\n" +
		"  exit 0;;\n" +
		"*\" api --verbose \"*)\n" +
		"  printf '%s\\n' \"${GH_DEBUG-unset}\" >\"${GH_STANDIN_DEBUG_SEEN:-/dev/null}\"\n" +
		"  printf '%s' '" + ghVerboseExchange + "'\n" +
		"  printf 'gh: a line of its own\\n' >&2\n" +
		"  exit 0;;\n" +
		"esac\n" +
		"printf '%s\\n' \"${GH_DEBUG-unset}\" >\"${GH_STANDIN_DEBUG_SEEN:-/dev/null}\"\n" +
		debug("[git remote -v]") +
		own(0) +
		request("https://api.github.com/repos/acme/widgets/pulls/1", "180ms") +
		own(1) +
		request("https://api.github.com/graphql", "300ms") +
		own(2) +
		request("https://api.github.com/graphql", "120µs") +
		own(3) +
		"if [ -n \"$GH_STANDIN_RELEASE\" ]; then\n" +
		"  while [ ! -e \"$GH_STANDIN_RELEASE\" ]; do sleep 0.05; done\n" +
		"fi\n" +
		request("https://api.github.com/repos/acme/widgets/actions/runs/7/jobs?per_page=100", "90ms") +
		own(4) +
		"exit 7\n"
	stub := filepath.Join(t.TempDir(), "gh")
	if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return stub
}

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

// ghOneCallLine is the one line of the call the run's container log holds.
func ghOneCallLine(t *testing.T, run ghShimRun) map[string]any {
	t.Helper()
	lines := run.lines(t)
	if len(lines) != 1 {
		t.Fatalf("the container's log holds %d lines of the call, want 1: %q", len(lines), run.log.String())
	}
	return lines[0]
}

// A gh that exits while a process it started still holds its standard error ends `legion gh` once
// that process has written nothing for ghStreamDrain: everything gh wrote reaches the caller, and
// the call's line is written.
func TestALegionGhCallEndsOnceGhsLeftoverProcessWritesNothing(t *testing.T) {
	t.Parallel()
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	held := filepath.Join(t.TempDir(), "held")
	stub := filepath.Join(t.TempDir(), "gh")
	script := ghStandInHelp(help) + "printf 'gh: its line\\n' >&2\nsleep 3600 &\necho $! >'" + held + "'\nexit 0\n"
	if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if pid, err := strconv.Atoi(strings.TrimSpace(readRecord(t, held))); err == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	env, _ := ghCountRig(t, ghCheckAt(t, ghCheckPasses))
	env["LEGION_GH_PATH"] = stub
	_, wait := ghShim(t, t.TempDir(), "", env, "", "pr", "view", "1", "-R", "acme/widgets")
	ended := make(chan ghShimRun, 1)
	go func() { ended <- wait() }()
	run := testwait.Receive(t, "legion gh's end, gh having left a process holding its standard error", ended)
	if run.code != 0 || run.stderr != "gh: its line\n" {
		t.Fatalf("legion gh = exit %d, stderr %q; want gh's exit 0 and its line", run.code, run.stderr)
	}
	if line := ghOneCallLine(t, run); line["final"] != true || number(line, "status") != 0 {
		t.Errorf("the call's line is %v, want its final line with status 0", line)
	}
}

// wantStandInCounts checks line's counts of ghCountingStandIn's requests: two REST reads, one by
// path each, two GraphQL requests, one of them from gh's cache, and no other host.
func wantStandInCounts(t *testing.T, line map[string]any) {
	t.Helper()
	for key, want := range map[string]int{"rest": 2, "graphql": 2, "cached": 1, "other_hosts": 0} {
		if got := number(line, key); got != want {
			t.Errorf("the line's %s is %d, want %d: %v", key, got, want, line)
		}
	}
	paths, _ := line["rest_paths"].(map[string]any)
	if want := map[string]any{"pulls/*": float64(1), "actions/runs/*/jobs": float64(1)}; !maps.Equal(paths, want) {
		t.Errorf("the line's rest_paths are %v, want %v", paths, want)
	}
}

// A `legion gh` call whose standard output and standard error are two files counts the requests
// its gh made, from the lines gh writes on its standard error under the GH_DEBUG it is handed,
// and writes one JSON line for the call on the container's log — the standard error of the role's
// shim — and nothing of it to the caller: the caller's standard error is byte for byte gh's own,
// without a debug line, and its standard output and exit status are gh's. The line names its time
// and its start, the role, the issue, the App the role's commits name, the owner whose token ran
// it and the repository, gh's command path, the REST requests by path, the GraphQL ones and the
// one gh's cache answered, how much of the guard ran, its seconds and its status. A caller that set
// GH_DEBUG itself reads the same: ghChildKeeps never handed gh a caller's GH_DEBUG, and the call is
// counted.
func TestLegionGhLogsEachCallsRequestsOnTheContainersLog(t *testing.T) {
	t.Parallel()
	for _, callerDebug := range []string{"", "api"} {
		t.Run("caller GH_DEBUG="+callerDebug, func(t *testing.T) {
			t.Parallel()
			env, seen := ghCountRig(t, ghCheckAt(t, ghCheckPasses))
			if callerDebug != "" {
				env["GH_DEBUG"] = callerDebug
			}
			before := time.Now()
			_, wait := ghShim(t, t.TempDir(), "", env, "", "pr", "view", "1", "-R", "acme/widgets")
			run := wait()
			if want, wantOut := ghOwnOf(true), ghOwnOf(false); run.code != 7 || run.stderr != want || run.stdout != wantOut {
				t.Fatalf("legion gh = exit %d, stdout %q, stderr %q; want gh's own: exit 7, %q, %q", run.code, run.stdout, run.stderr, wantOut, want)
			}
			if got := strings.TrimSpace(readRecord(t, seen)); got != ghDebugValue {
				t.Errorf("gh was handed GH_DEBUG=%q, want %q", got, ghDebugValue)
			}
			line := ghOneCallLine(t, run)
			for key, want := range map[string]any{
				"final": true, "counted": true, "role": "tester", "issue": "ACME-9", "app_slug": "legion-reviewer",
				"owner": "acme", "repository": "acme/widgets", "command": "pr view", "guard": ghCheckedOnlyVisibility,
			} {
				if line[key] != want {
					t.Errorf("the line's %s is %v, want %v: %v", key, line[key], want, line)
				}
			}
			wantStandInCounts(t, line)
			if number(line, "status") != 7 {
				t.Errorf("the line's status is %d, want gh's 7: %v", number(line, "status"), line)
			}
			for _, key := range []string{"time", "started"} {
				at, err := time.Parse(time.RFC3339Nano, line[key].(string))
				if err != nil || at.Before(before.Add(-time.Second)) || at.After(time.Now()) {
					t.Errorf("the line's %s is %v (%v), want a time of the call", key, line[key], err)
				}
			}
			if seconds, ok := line["seconds"].(float64); !ok || seconds <= 0 || seconds > time.Since(before).Seconds() {
				t.Errorf("the line's seconds are %v, want the call's time", line["seconds"])
			}
		})
	}
}

// ghStdoutShapes is a standard output of gh's own that holds request text where GH_DEBUG's lines
// would be taken: a body line ending with a `to` line's text, a log line ending with a `took`
// line's, a quoted GH_DEBUG capture whole, and lines shaped as GH_DEBUG's git and error lines.
const ghStdoutShapes = "a body that ends * Request to https://api.github.com/x\n" +
	"2026-11-29T21:20:21Z step one * Request took 312.5ms\n" +
	"> quoting a capture:\n" +
	ghDebugAtLine +
	"* Request to https://api.github.com/y\n" +
	"* a line between\n" +
	"* Request took 3ms\n" +
	"[git remote -v]\n" +
	"no newline at the end"

// ghShapesStandIn is a stand-in real gh that writes ghStdoutShapes on its standard output between
// two requests whose GH_DEBUG lines it writes on its standard error, and no other byte there, and
// exits 0.
func ghShapesStandIn(t *testing.T) string {
	t.Helper()
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	request := func(url string) string {
		return "[ -n \"$GH_DEBUG\" ] && printf '%s' '" + ghDebugAtLine + "* Request to " + url + "\n* Request took 90ms\n' >&2\n"
	}
	script := ghStandInHelp(help) +
		"printf '%s\\n' \"${GH_DEBUG-unset}\" >\"${GH_STANDIN_DEBUG_SEEN:-/dev/null}\"\n" +
		request("https://api.github.com/repos/acme/widgets/pulls/1") +
		"printf '%s' '" + ghStdoutShapes + "'\n" +
		request("https://api.github.com/graphql") +
		"exit 0\n"
	stub := filepath.Join(t.TempDir(), "gh")
	if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return stub
}

// gh's standard output passes through no filter: where the caller's two streams are one file, as
// an agent's shell gives a command, that file holds gh's standard output byte for byte, request
// text, quoted GH_DEBUG lines and all, and none of GH_DEBUG's own lines, which gh wrote on its
// standard error, and the call counts gh's two requests and nothing of its standard output.
func TestAOneFileCallPassesGhsStandardOutputWholeAndCountsNothingOfIt(t *testing.T) {
	t.Parallel()
	env, seen := ghCountRig(t, ghCheckAt(t, ghCheckPasses))
	env["LEGION_GH_PATH"], env["LEGION_TEST_SHIM_MERGE"] = ghShapesStandIn(t), "1"
	_, wait := ghShim(t, t.TempDir(), "", env, "", "pr", "view", "1", "-R", "acme/widgets")
	run := wait()
	if run.code != 0 || run.stdout != ghStdoutShapes {
		t.Fatalf("legion gh 2>&1 = exit %d, output\n%q\nwant gh's exit 0 and its standard output whole\n%q", run.code, run.stdout, ghStdoutShapes)
	}
	if got := strings.TrimSpace(readRecord(t, seen)); got != ghDebugValue {
		t.Errorf("gh was handed GH_DEBUG=%q under 2>&1, want %q", got, ghDebugValue)
	}
	line := ghOneCallLine(t, run)
	paths, _ := line["rest_paths"].(map[string]any)
	if line["counted"] != true || number(line, "rest") != 1 || number(line, "graphql") != 1 || number(line, "cached") != 0 ||
		!maps.Equal(paths, map[string]any{"pulls/*": float64(1)}) {
		t.Errorf("the line is %v, want gh's two requests alone counted: REST pulls/* and one GraphQL", line)
	}
}

// `gh api --verbose` prints each request's HTTP exchange on its standard output, the caller's own
// output, which `legion gh` passes on byte for byte and counts its requests from, with no GH_DEBUG
// for gh. Where the caller's two streams are one file, that file holds gh's standard output byte
// for byte and gh's standard error line, the one placed where it reached the file.
func TestLegionGhCountsGhAPIVerboseFromItsOwnOutput(t *testing.T) {
	t.Parallel()
	const ownErr = "gh: a line of its own\n"
	for _, merge := range []bool{false, true} {
		t.Run(map[bool]string{false: "two files", true: "one file"}[merge], func(t *testing.T) {
			t.Parallel()
			env, seen := ghCountRig(t, ghCheckAt(t, ghCheckPasses))
			if merge {
				env["LEGION_TEST_SHIM_MERGE"] = "1"
			}
			_, wait := ghShim(t, t.TempDir(), "", env, "", "api", "--verbose", "repos/acme/widgets/pulls/1")
			run := wait()
			wrong := diff(run.stdout, ghVerboseExchange) + diff(run.stderr, ownErr)
			if merge {
				wrong = ghOneFileDiff(run.stdout, ghVerboseExchange, ownErr)
			}
			if run.code != 0 || wrong != "" {
				t.Fatalf("legion gh api --verbose = exit %d, stdout %q, stderr %q; want gh's: exit 0, %q, %q: %s", run.code, run.stdout, run.stderr, ghVerboseExchange, ownErr, wrong)
			}
			if got := strings.TrimSpace(readRecord(t, seen)); got != "unset" {
				t.Errorf("gh was handed GH_DEBUG=%q under --verbose, want none", got)
			}
			line := ghOneCallLine(t, run)
			paths, _ := line["rest_paths"].(map[string]any)
			if line["counted"] != true || number(line, "rest") != 1 || !maps.Equal(paths, map[string]any{"pulls/*": float64(1)}) || number(line, "graphql") != 0 {
				t.Errorf("the line of gh api --verbose is %v, want it counted with its one REST read of pulls/*", line)
			}
		})
	}
}

// A call that can make no pipe to read gh's output through runs gh on the caller's own
// descriptors with no GH_DEBUG, so the caller reads gh's own output, and its line says why it is
// not counted.
func TestALegionGhCallWithNoPipeIsNotCounted(t *testing.T) {
	t.Parallel()
	env, seen := ghCountRig(t, ghCheckAt(t, ghCheckPasses))
	env[testGhNoPipeEnv] = "1"
	_, wait := ghShim(t, t.TempDir(), "", env, "", "pr", "view", "1", "-R", "acme/widgets")
	run := wait()
	if run.code != 7 || run.stderr != ghOwnOf(true) || run.stdout != ghOwnOf(false) {
		t.Fatalf("legion gh = exit %d, stdout %q, stderr %q; want gh's own: exit 7, %q, %q", run.code, run.stdout, run.stderr, ghOwnOf(false), ghOwnOf(true))
	}
	if got := strings.TrimSpace(readRecord(t, seen)); got != "unset" {
		t.Errorf("gh was handed GH_DEBUG=%q with no pipe, want none", got)
	}
	if line := ghOneCallLine(t, run); line["counted"] != false || line["uncounted"] != ghUncountedNoPipe || line["rest"] != nil {
		t.Errorf("the line is %v, want counted false, uncounted %q, and no count", line, ghUncountedNoPipe)
	}
}

// testGhNoPipeEnv names, to this package's test binary run as `legion` (TestMain), that its `legion
// gh` can make no pipe to read gh's output through (ghPipe).
const testGhNoPipeEnv = "LEGION_TEST_GH_NO_PIPE"

// ghroute.Target.Verbose reads `gh api`'s --verbose as pflag does, the last value deciding, and
// never another option's value or another command's --verbose.
func TestTargetVerboseIsGhAPIsVerboseAsPflagReadsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"api", "--verbose", "repos/acme/widgets"}, true},
		{[]string{"api", "repos/acme/widgets", "--verbose=true"}, true},
		{[]string{"api", "--verbose", "--verbose=false", "repos/acme/widgets"}, false},
		{[]string{"api", "--verbose=0", "--verbose", "repos/acme/widgets"}, true},
		{[]string{"api", "repos/acme/widgets"}, false},
		{[]string{"api", "-H", "--verbose", "repos/acme/widgets"}, false},
		{[]string{"run", "view", "1", "--verbose", "-R", "acme/widgets"}, false},
	} {
		target, err := ghTargetOfKept(t, tc.args, nil, savedGhHelp, noGitRepository, ghroutetest.OwnersOwnDirectories)
		if err != nil || target.Verbose != tc.want {
			t.Errorf("ghroute.TargetOf(%q) = Verbose %v, %v; want %v", tc.args, target.Verbose, err, tc.want)
		}
	}
}

// A call that runs a while writes its line while it runs, at most ghCallReportEvery apart (set short
// here), each with the requests made since the line before: a line written while gh waits counts
// the requests made before the wait, the lines after it count the one after it, whichever of them
// was written when it was made, and the lines' sum is every request once.
func TestALongLegionGhCallWritesItsLineWhileItRuns(t *testing.T) {
	t.Parallel()
	env, _ := ghCountRig(t, ghCheckAt(t, ghCheckPasses))
	release := filepath.Join(t.TempDir(), "release")
	env["GH_STANDIN_RELEASE"], env[testGhCallReportEveryEnv] = release, "100ms"
	log, wait := ghShim(t, t.TempDir(), "", env, "", "pr", "view", "1", "-R", "acme/widgets")
	waiting := func(line map[string]any) bool { return line["final"] == false && number(line, "rest") == 1 }
	testwait.Until(t, "a line of the call written while gh waits, counting the requests made before it", func() (string, bool) {
		text := log.String()
		return text, slices.ContainsFunc(ghCallLines(t, text), waiting)
	})
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	run := wait()
	if run.code != 7 || run.stderr != ghOwnOf(true) {
		t.Fatalf("legion gh = exit %d, stderr %q; want exit 7 and %q", run.code, run.stderr, ghOwnOf(true))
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
	at := slices.IndexFunc(lines, waiting)
	after := 0
	for _, line := range lines[at+1:] {
		after += max(0, number(line, "rest"))
	}
	if after != 1 {
		t.Errorf("the lines after the one written while gh waited (at %d) count %d REST requests, want the one made after the wait: %v", at, after, lines)
	}
}

// The leak guard's own visibility read of a call guarded whole runs its gh in the call's process,
// where the wrapper is first on PATH (ghGuardRead), and counts itself as a `legion gh` of its own
// does: it hands its count to the call's line (ghGuardCountsVar) and writes none of its own, so the
// call's line names the guard whole, the read's source and its one REST request. A call the shared
// check alone read makes no such read. Where the call can make no file for the hand-over (no state
// directory), the read writes its own line, marked as the guard's read.
//
// The hand-over's file is under the state home the call log is under (leakguard.StateHome): a call
// told no XDG_STATE_HOME, or a relative one, under a HOME hands its counts over all the same, and
// keeps its call log under `$HOME/.local/state` and nothing beside its working directory.
func TestTheGuardsOwnVisibilityReadIsCountedOnTheCallsLine(t *testing.T) {
	t.Parallel()
	write := []string{"pr", "comment", "1", "-R", "acme/widgets", "--body", "a plain comment"}
	for _, tc := range []struct {
		name               string
		args               []string
		noState            bool
		relativeState      string
		home               bool
		guard, source      string
		guardREST, ownRead int
	}{
		{name: "a write guarded whole", args: write, guard: ghGuardWhole, source: "github", guardREST: 1},
		{name: "a read the check alone cleared", args: []string{"pr", "view", "1", "-R", "acme/widgets"}, guard: ghCheckedOnlyVisibility},
		{name: "a write with no state directory", args: write, noState: true, guard: ghGuardWhole, source: "github", ownRead: 1},
		{name: "a write with no XDG_STATE_HOME, under a HOME", args: write, noState: true, home: true, guard: ghGuardWhole, source: "github", guardREST: 1},
		{name: "a write with a relative XDG_STATE_HOME, under a HOME", args: write, relativeState: "state", home: true, guard: ghGuardWhole, source: "github", guardREST: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, _ := ghCountRig(t, ghCheckAt(t, ghCheckPasses))
			env[leakguard.RulesFileVar] = leakguardtest.WriteRules(t, t.TempDir())
			if tc.noState {
				delete(env, "XDG_STATE_HOME")
			}
			if tc.relativeState != "" {
				env["XDG_STATE_HOME"] = tc.relativeState
			}
			home := t.TempDir()
			if tc.home {
				env["HOME"] = home
			}
			dir := t.TempDir()
			_, wait := ghShim(t, dir, "", env, "", tc.args...)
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
			if !tc.home {
				return
			}
			if log := filepath.Join(home, ".local", "state", "legion-gh", "calls.log"); !strings.Contains(readRecord(t, log), `path="pr comment"`) {
				t.Errorf("the call log %s holds no line of the call", log)
			}
			if tc.relativeState != "" {
				if _, err := os.Lstat(filepath.Join(dir, tc.relativeState)); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the call made %s beside its working directory (%v), want nothing there: a relative XDG_STATE_HOME is no state home", tc.relativeState, err)
				}
			}
		})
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
	read := &ghCallRecord{env: map[string]string{ghGuardCountsVar: path}, kind: ghKindGuardRead}
	read.gh = ghRequests{rest: map[string]int{"repo": 2}, graphql: 1}
	read.sent = ghRequests{rest: map[string]int{"repo": 1}, graphql: 1}
	if !read.handGuardCounts() {
		t.Fatal("the hand-over was not taken")
	}
	if got, want := strings.TrimSpace(readRecord(t, path)), `{"rest":1,"graphql":0}`; got != want {
		t.Errorf("the read handed over %s, want what its own line did not carry, %s", got, want)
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
	if run.code != 7 || run.stderr != ghOwnOf(true) {
		t.Fatalf("legion gh = exit %d, stderr %q; want gh's exit 7 and %q", run.code, run.stderr, ghOwnOf(true))
	}
	if log := run.log.String(); log != "" {
		t.Errorf("a shim the test did not name took %q", log)
	}
}

// `legion gh auth git-credential` writes a line only where it reads a fork from GitHub, for a
// fork whose owner the bundle holds no directory for: one REST read of the fork with
// GH_CONFIG_DIR's token, and its line of the call log names the fork as its repository. A
// repository the bundle serves is answered from its files, with no read, no line, and a line of the
// call log naming no repository.
func TestTheCredentialHelpersForkReadIsCountedOnItsLine(t *testing.T) {
	t.Parallel()
	root, acme := gitCredentialBundle(t)
	github := newFakeGitHub(t, "ghs_acme_write", printsAnswer(forkReadFixture(t, "fork-of-a-served-repository.http"), 0))
	for _, tc := range []struct {
		name, path, logged string
		lines              int
	}{
		{name: "a fork", path: "outside-author/sample-project.git", logged: "outside-author/sample-project", lines: 1},
		{name: "a served repository", path: "acme/widgets.git", lines: 0},
	} {
		state := t.TempDir()
		env := map[string]string{
			"LEGION_GH_PATH": filepath.Join(t.TempDir(), "gh"), "GH_CONFIG_DIR": acme, "LEGION_GH_OWNERS_DIR": root,
			testCurlEnv: github.program, "LEGION_ROLE": "implementer", "LEGION_ISSUE": "ACME-9", "XDG_STATE_HOME": state,
		}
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
			if line["command"] != "auth git-credential" || line["repository"] != tc.logged || line["owner"] != "acme" ||
				number(line, "rest") != 1 || !maps.Equal(paths, map[string]any{"repo": float64(1)}) || number(line, "status") != 0 {
				t.Errorf("%s: the fork read's line is %v, want `auth git-credential` with one REST read of the fork by acme's token, status 0", tc.name, line)
			}
		}
		want := " repository=" + ghCallLogValue(tc.logged) + " path=" + ghCallLogValue("auth git-credential") + " "
		if log := readRecord(t, filepath.Join(state, "legion-gh", "calls.log")); strings.Count(log, "\n") != 1 || !strings.Contains(log, want) {
			t.Errorf("%s: the call log is %q, want one line holding %q", tc.name, log, want)
		}
	}
	if runs := github.runs(t); len(runs) != 1 {
		t.Errorf("the fake GitHub ran %d times, want the fork's one read", len(runs))
	}
}

// Through the real gh, against the capture proxy standing in for GitHub, a `legion gh` call's line
// counts the requests gh logged, the guard's own read beside them, and the caller reads what the
// same gh writes run directly: its standard error, where the caller's two streams are two files;
// where they are one, its standard output whole, with its standard error line in it; under `gh
// api --verbose`, a standard output that holds the request's lines. gh's own debug and verbose
// output is what `legion gh` reads, not a stand-in's copy of it. gh's on-disk cache answers a
// second `gh api --cache` of one path with no request, which gh logs as a request all the same. A
// read whose query holds a quote and non-ASCII text is counted with and without --verbose; without
// it, none of its request lines reaches the caller. (A space, which gh's request line holds too, is
// no byte of a valid HTTP request line, so the proxy, an HTTP server, answers 400 and records
// nothing; the filter's and the counter's own tests hold it.)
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
	}}, paneuser.Modes{}); err != nil {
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
	// direct runs gh itself and answers what it wrote on its standard output and its standard
	// error.
	direct := func(gh string, args ...string) (string, string, error) {
		cmd := exec.Command(gh, args...)
		cmd.Dir = home
		for name, value := range env {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
		var out, errOut strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err := cmd.Run()
		return out.String(), errOut.String(), err
	}
	// The real gh is the first candidate that sends acme's token run directly, as
	// TestRealGhAndGitSendTheTargetOwnersToken chooses it.
	gh := ""
	for _, candidate := range candidates {
		_, _, err := direct(candidate, "api", "repos/acme/widgets/pulls/9")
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
	refused := []string{"api", "repos/acme/widgets/pulls/9"}
	wantStdout, wantStderr, _ := direct(gh, refused...)
	// A query of a quote and non-ASCII text, which gh's request line holds as given.
	odd := "repos/acme/widgets/issues?labels=\"bug\",café"
	oddStdout, oddStderr, _ := direct(gh, "api", odd)
	proxy.take()

	// network is how many of gh's logged requests reached the proxy: the second cacheable read is
	// answered from gh's on-disk cache, which gh logs as a request all the same. Whether the line
	// counts it as cached rests on the time gh's cache took, which a loaded machine sets; the
	// filter's own test holds that rule to fixed times.
	type want struct{ rest, network, guardREST int }
	for _, tc := range []struct {
		name   string
		args   []string
		merge  bool
		answer bool
		output func(stdout, stderr string) string
		want   want
	}{
		{name: "a read GitHub refuses", args: refused, want: want{rest: 1, network: 1, guardREST: 1},
			output: func(stdout, stderr string) string { return diff(stdout, wantStdout) + diff(stderr, wantStderr) }},
		{name: "the read under 2>&1", args: refused, merge: true, want: want{rest: 1, network: 1, guardREST: 1},
			output: func(file, _ string) string { return ghOneFileDiff(file, wantStdout, wantStderr) }},
		{name: "the read under --verbose", args: []string{"api", "--verbose", "repos/acme/widgets/pulls/9"}, want: want{rest: 1, network: 1, guardREST: 1},
			output: func(stdout, _ string) string {
				if !strings.Contains(stdout, "* Request to https://api.github.com/repos/acme/widgets/pulls/9\n> GET /repos/acme/widgets/pulls/9 ") {
					return "standard output " + stdout + " holds no request line of the read"
				}
				return ""
			}},
		{name: "a read whose query holds a quote and non-ASCII text", args: []string{"api", odd}, want: want{rest: 1, network: 1, guardREST: 1},
			output: func(stdout, stderr string) string { return diff(stdout, oddStdout) + diff(stderr, oddStderr) }},
		{name: "that read under --verbose", args: []string{"api", "--verbose", odd}, want: want{rest: 1, network: 1, guardREST: 1},
			output: func(stdout, _ string) string {
				if !strings.Contains(stdout, "* Request to https://api.github.com/repos/acme/widgets/issues?labels=") {
					return "standard output " + stdout + " holds no request line of the read"
				}
				return ""
			}},
		{name: "a cacheable read", args: []string{"api", "--cache", "1h", "repos/acme/widgets/issues/1"}, answer: true, want: want{rest: 1, network: 1, guardREST: 1},
			output: func(_, stderr string) string { return diff(stderr, "") }},
		{name: "the same read again", args: []string{"api", "--cache", "1h", "repos/acme/widgets/issues/1"}, answer: true, want: want{rest: 1, network: 0, guardREST: 1},
			output: func(_, stderr string) string { return diff(stderr, "") }},
	} {
		if tc.answer {
			proxy.answer("GET /repos/acme/widgets/issues/1", `{"number":1,"title":"a title"}`)
		}
		runEnv := maps.Clone(env)
		if tc.merge {
			runEnv["LEGION_TEST_SHIM_MERGE"] = "1"
		}
		_, wait := ghShim(t, home, "", runEnv, "", tc.args...)
		run := wait()
		sent := proxy.take()
		proxy.clearAnswers()
		if wrong := tc.output(run.stdout, run.stderr); wrong != "" {
			t.Errorf("%s: what the caller read is not what gh writes itself: %s", tc.name, wrong)
		}
		line := ghOneCallLine(t, run)
		guardREST := max(0, number(line, "guard_rest"))
		got := want{rest: number(line, "rest"), network: len(sent) - guardREST, guardREST: guardREST}
		if got != tc.want || number(line, "graphql") != 0 || number(line, "other_hosts") != 0 {
			t.Errorf("%s: the line counts REST %d and the guard's %d, GraphQL %d, other hosts %d, and the proxy received %d of gh's; want %+v and none: %v %+v",
				tc.name, got.rest, got.guardREST, number(line, "graphql"), number(line, "other_hosts"), got.network, tc.want, line, sent)
		}
		if cached := number(line, "cached"); cached < 0 || cached > got.rest {
			t.Errorf("%s: the line counts %d cached of %d REST requests", tc.name, cached, got.rest)
		}
	}
}

// diff is "" where got is want, and says how they differ otherwise.
func diff(got, want string) string {
	if got == want {
		return ""
	}
	b, _ := json.Marshal(map[string]string{"got": got, "want": want})
	return string(b)
}

// ghOneFileDiff is "" where file, the one file a caller's two streams reach, is gh's standard
// output byte for byte with gh's standard error in it once, at whichever place among the standard
// output it reached the file, and says how they differ otherwise.
func ghOneFileDiff(file, stdout, stderr string) string {
	if !strings.Contains(file, stderr) {
		return diff(file, stdout+stderr)
	}
	return diff(strings.Replace(file, stderr, "", 1), stdout)
}
