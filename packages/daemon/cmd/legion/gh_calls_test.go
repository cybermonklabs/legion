package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net/http"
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
if [ -n "$LEGION_TEST_SHIM_QUOTA_OTHER_ROOT" ]; then
  LEGION_GH_OWNERS_DIR=$LEGION_TEST_SHIM_QUOTA_OTHER_ROOT
  GH_CONFIG_DIR=$LEGION_GH_OWNERS_DIR/acme
  export LEGION_GH_OWNERS_DIR GH_CONFIG_DIR
fi
if [ "$LEGION_TEST_SHIM_CREDENTIAL" = 1 ]; then
  set -- git-credential "$@"
elif [ "$LEGION_TEST_SHIM_PRE_PUSH" = 1 ]; then
  set -- leak-check pre-push "$@"
else
  set -- gh "$@"
fi
if [ -n "$LEGION_TEST_SHIM_MERGE" ]; then
  (exec "$LEGION_TEST_SHIM_LEGION" "$@" >"$LEGION_TEST_SHIM_OUT" 2>&1)
else
  (exec "$LEGION_TEST_SHIM_LEGION" "$@" >"$LEGION_TEST_SHIM_OUT" 2>"$LEGION_TEST_SHIM_ERR")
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
// "", which the run then reads), and returns a wait for its end. The shim is killed at the end of
// testwait.Context's span from this call, and the wait then fails the test naming it.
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
	shimEnd := testwait.Context(t)
	shim := exec.CommandContext(shimEnd, "/bin/sh", append([]string{"worker-shim"}, args...)...)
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
		if shimEnd.Err() != nil {
			t.Fatalf("the stand-in shim had not ended at the end of its span: %v", err)
		}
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

// ghStandInOwn is the stand-in's output, part by part, around its actual HTTP requests.
var ghStandInOwn = [][]ghStandInPart{
	{{err: true, text: "gh: a line of its own\n"}},
	{{text: "first output\n"}, {err: true, text: "Waiting"}},
	{{err: true, text: " and done\n"}},
	{{err: true, text: "progress "}, {text: "out\n"}, {err: true, text: "continues\n"}},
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
const ghVerboseExchange = "* Request at 2026-11-29 21:20:21.669212072 +0000 UTC m=+0.108311120\n" +
	"* Request to https://api.github.com/repos/acme/widgets/pulls/1\n" +
	"> GET /repos/acme/widgets/pulls/1 HTTP/1.1\n> Accept: */*\n\n" +
	"< HTTP/2.0 200 OK\n< Content-Type: application/json\n\n" +
	"{\"number\":1}\n" +
	"* Request took 120ms\n"

// ghCountingStandIn sends real requests through the stand-in's socket transport, interleaved
// with its own output. It waits for GH_STANDIN_RELEASE before its last REST read, and exits 7.
func ghCountingStandIn(t *testing.T) string {
	t.Helper()
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	program := ghRelayStandInProgram(t)
	request := func(host, path string) string {
		data, err := json.Marshal([]ghRelayRequest{{Method: "GET", Host: host, URI: path}})
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(t.TempDir(), "request.json")
		if err := os.WriteFile(file, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return "GH_STANDIN_RELAY_REQUESTS=" + shellWord(file) + " " + shellWord(program) + " api fixture >/dev/null || exit $?\n"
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
		ghVisibilityReadArgv + ") exec " + shellWord(program) + " \"$@\";;\n" +
		"*\" api --verbose \"*)\n" +
		indent(request("api.github.com", "/repos/acme/widgets/pulls/1")) +
		"  printf '%s' '" + ghVerboseExchange + "'\n" +
		"  printf 'gh: a line of its own\\n' >&2\n" +
		"  exit 0;;\n" +
		"esac\n" +
		own(0) +
		request("api.github.com", "/repos/acme/widgets/pulls/1") +
		own(1) +
		request("api.github.com", "/graphql") +
		own(2) +
		request("api.github.com", "/graphql") +
		own(3) +
		"if [ -n \"$GH_STANDIN_RELEASE\" ]; then\n" +
		"  while [ ! -e \"$GH_STANDIN_RELEASE\" ]; do sleep 0.05; done\n" +
		"fi\n" +
		request("api.github.com", "/repos/acme/widgets/actions/runs/7/jobs?per_page=100") +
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
func ghCountRig(t *testing.T, check string) (env map[string]string, proxy *captureProxy) {
	t.Helper()
	root, defaultDir := gitCredentialBundle(t)
	records := t.TempDir()
	proxy = startCaptureProxy(t)
	env = map[string]string{
		"LEGION_GH_PATH": ghCountingStandIn(t), "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
		"PUBLIC_LEAK_CHECK": check, leakguard.CheckerVar: ghManifestOf(t, check), testProvenCheckEnv: ghProvenProgramSHA256,
		"GH_STANDIN_RECORD": filepath.Join(records, "gh"),
		"LEAK_CHECK_RECORD": filepath.Join(records, "check"), "XDG_STATE_HOME": filepath.Join(records, "state"),
		"XDG_CACHE_HOME": filepath.Join(records, "cache"),
		"LEGION_ROLE":    "tester", "LEGION_ISSUE": "ACME-9", "LEAK_CHECK_STANDIN_TARGET": "acme/widgets",
		"GIT_AUTHOR_NAME": "legion-reviewer[bot]",
	}
	env["HTTPS_PROXY"], env["https_proxy"] = proxy.url, proxy.url
	env["NO_PROXY"], env["no_proxy"] = "", ""
	env[testGhChildEnv] = "SSL_CERT_FILE=" + proxy.caFile
	env["GH_STANDIN_RELAY_SEEN"] = filepath.Join(records, "relay-seen")
	capture, err := filepath.Abs("testdata/gh-relay/gh-2.98.0-request.txt")
	if err != nil {
		t.Fatal(err)
	}
	env["GH_STANDIN_RELAY_CAPTURE"] = capture
	for _, uri := range []string{"/repos/acme/widgets", "/repos/acme/widgets/pulls/1", "/repos/acme/widgets/actions/runs/7/jobs?per_page=100", "/graphql"} {
		proxy.relayReplies("api.github.com", "GET", uri, ghRelayReply{Body: ghRelayBody})
	}
	return env, proxy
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

// A process gh left holding its output cannot delay the wrapper's final line.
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

// wantStandInCounts checks the two REST and two GraphQL requests the stand-in actually sent.
func wantStandInCounts(t *testing.T, line map[string]any) {
	t.Helper()
	for key, want := range map[string]int{"rest": 2, "graphql": 2, "other_hosts": 0, "charged": 2, "revalidated": 0, "refused": 0, "cache_errors": 0} {
		if got := number(line, key); got != want {
			t.Errorf("the line's %s is %d, want %d: %v", key, got, want, line)
		}
	}
	wantRouteCounts(t, line, map[string]ghRouteCounts{"pulls/*": {Charged: 1}, "actions/runs/*/jobs": {Charged: 1}})
}

// The relay counts requests while stdout, stderr and exit status remain the caller's own.
// The line identifies the role, issue, App, owner, repository and command without leaking into
// either output stream.
func TestLegionGhLogsEachCallsRequestsOnTheContainersLog(t *testing.T) {
	t.Parallel()
	env, _ := ghCountRig(t, ghCheckAt(t, ghCheckPasses))
	before := time.Now()
	_, wait := ghShim(t, t.TempDir(), "", env, "", "pr", "view", "1", "-R", "acme/widgets")
	run := wait()
	if want, wantOut := ghOwnOf(true), ghOwnOf(false); run.code != 7 || run.stderr != want || run.stdout != wantOut {
		t.Fatalf("legion gh = exit %d, stdout %q, stderr %q; want gh's own: exit 7, %q, %q", run.code, run.stdout, run.stderr, wantOut, want)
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
}

// Verbose output passes unchanged; its text neither adds nor removes requests.
func TestLegionGhCountsGhAPIVerboseAtTheRelay(t *testing.T) {
	t.Parallel()
	const ownErr = "gh: a line of its own\n"
	for _, merge := range []bool{false, true} {
		t.Run(map[bool]string{false: "two files", true: "one file"}[merge], func(t *testing.T) {
			t.Parallel()
			env, _ := ghCountRig(t, ghCheckAt(t, ghCheckPasses))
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
			line := ghOneCallLine(t, run)
			if line["counted"] != true || number(line, "rest") != 1 || number(line, "graphql") != 0 || number(line, "charged") != 1 {
				t.Errorf("the line of gh api --verbose is %v, want its one upstream REST read", line)
			}
			wantRouteCounts(t, line, map[string]ghRouteCounts{"pulls/*": {Charged: 1}})
		})
	}
}

// Each `legion gh` of a pod is a process of its own, and they share the record of the finished
// objects the pod read: the second read of one job's log counts on its route as repeated, and a
// read of another job's log as first, with no repeated.
func TestLegionGhCountsARepeatedLogReadAcrossThePodsCalls(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	redirect := ghRelayReply{Status: http.StatusFound, Headers: http.Header{"Location": {"https://results-receiver.actions.githubusercontent.com/fixture/log"}}}
	read := func(job string) map[string]any {
		t.Helper()
		path := "/repos/acme/widgets/actions/jobs/" + job + "/logs"
		proxy.relayReplies("api.github.com", "GET", path, redirect)
		ghRelaySetRequests(t, env, ghRelayRequest{URI: path})
		run := ghRelayRun(t, env, "api", strings.TrimPrefix(path, "/"))
		if run.code != 0 {
			t.Fatalf("legion gh api %s = exit %d, stderr %q", path, run.code, run.stderr)
		}
		return ghOneCallLine(t, run)
	}
	for _, step := range []struct {
		job  string
		want map[string]int
	}{
		{"7", map[string]int{"charged": 1, "first": 1}},
		{"8", map[string]int{"charged": 1, "first": 1}},
		{"7", map[string]int{"charged": 1, "repeated": 1}},
	} {
		wantRoute(t, read(step.job), "actions/jobs/*/logs", step.want)
	}
}

// If this test fails because it is brittle, delete it.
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
		for _, key := range []string{"rest", "graphql", "other_hosts", "charged", "revalidated", "refused", "cache_errors"} {
			sum[key] += number(line, key)
		}
	}
	if want := map[string]int{"rest": 2, "graphql": 2, "other_hosts": 0, "charged": 2, "revalidated": 0, "refused": 0, "cache_errors": 0}; !maps.Equal(sum, want) {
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

// In-process guard reads belong to the enclosing call even without a hand-over file.
// Their attempts stay in guard_rest, and their outcomes share the call's totals and routes.
//
// The call log is under the state home (xdgstate.StateHome): a call told no XDG_STATE_HOME, or a
// relative one, under a HOME keeps its call log under `$HOME/.local/state` and makes nothing
// beside its working directory.
func TestTheGuardsOwnVisibilityReadIsCountedOnTheCallsLine(t *testing.T) {
	t.Parallel()
	write := []string{"pr", "comment", "1", "-R", "acme/widgets", "--body", "a plain comment"}
	for _, tc := range []struct {
		name          string
		args          []string
		noState       bool
		relativeState string
		home          bool
		guard, source string
		guardREST     int
	}{
		{name: "a write guarded whole", args: write, guard: ghGuardWhole, source: "github", guardREST: 1},
		{name: "a read the check alone cleared", args: []string{"pr", "view", "1", "-R", "acme/widgets"}, guard: ghCheckedOnlyVisibility},
		{name: "a write with no state directory", args: write, noState: true, guard: ghGuardWhole, source: "github", guardREST: 1},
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
			if len(reads) != 0 {
				t.Fatalf("the in-process guard wrote %d duplicate lines: %q", len(reads), run.log.String())
			}
			if number(line, "rest") != 2 || number(line, "charged") != 2+tc.guardREST {
				t.Errorf("guard and caller outcomes are not counted once: %v", line)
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
	read.gh = ghRequests{REST: 2, GraphQL: 1, Charged: 2, RESTPaths: map[string]ghRouteCounts{"repo": {Charged: 2}}}
	read.sent = ghRequests{REST: 1, GraphQL: 1, Charged: 1, RESTPaths: map[string]ghRouteCounts{"repo": {Charged: 1}}}
	if !read.handGuardCounts() {
		t.Fatal("the hand-over was not taken")
	}
	var counts ghRequests
	if err := json.Unmarshal([]byte(readRecord(t, path)), &counts); err != nil {
		t.Fatal(err)
	}
	if counts.REST != 1 || counts.GraphQL != 0 || counts.Charged != 1 || counts.RESTPaths["repo"] != (ghRouteCounts{Charged: 1}) {
		t.Errorf("the hand-over includes already reported counts: %+v", counts)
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
			wantRouteCounts(t, line, map[string]ghRouteCounts{"repo": {Charged: 1}})
			if line["command"] != "auth git-credential" || line["repository"] != tc.logged || line["owner"] != "acme" ||
				number(line, "rest") != 1 || number(line, "charged") != 1 || number(line, "status") != 0 {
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

// If this test fails because it is brittle, delete it.
// The real gh's upstream requests, including guard reads and gh's own on-disk cache hits,
// are counted exactly as the capture proxy received them. Output is unchanged.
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

	// gh's own --cache answers never reach the relay or GitHub and are not counted.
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
		{name: "the same read again", args: []string{"api", "--cache", "1h", "repos/acme/widgets/issues/1"}, answer: true, want: want{rest: 0, network: 0, guardREST: 1},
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
		if number(line, "charged") != got.rest+got.guardREST || number(line, "revalidated") != 0 || number(line, "refused") != 0 {
			t.Errorf("%s: upstream outcomes do not match the proxy's answers: %v", tc.name, line)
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

// wantRouteCounts compares outcome objects without pinning JSON's formatting or member order.
func wantRouteCounts(t *testing.T, line map[string]any, want map[string]ghRouteCounts) {
	t.Helper()
	data, err := json.Marshal(line["rest_paths"])
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]ghRouteCounts
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, want) {
		t.Errorf("rest_paths=%v, want %v", got, want)
	}
}

// wantRoute compares every member of one route's object on the line with want; an empty want is a
// line with no such route.
func wantRoute(t *testing.T, line map[string]any, route string, want map[string]int) {
	t.Helper()
	got := map[string]int{}
	paths, _ := line["rest_paths"].(map[string]any)
	if counts, ok := paths[route].(map[string]any); ok {
		for name := range counts {
			got[name] = number(counts, name)
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("rest_paths[%q]=%v, want %v: %v", route, got, want, line["rest_paths"])
	}
}

// A REST request is counted by its path after the repository, up to four segments, each segment
// that holds a digit (an id, a number, a commit) written *, and a request outside a repository by
// its first two segments after a slash.
func TestGhRESTKeyNamesThePathAfterTheRepository(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]string{
		"/repos/acme/widgets":                                 "repo",
		"/repos/acme/widgets/pulls":                           "pulls",
		"/repos/acme/widgets/pulls/12/files":                  "pulls/*/files",
		"/repos/acme/widgets/actions/runs/123/jobs":           "actions/runs/*/jobs",
		"/repos/acme/widgets/actions/runs/123/attempts/2/log": "actions/runs/*/attempts",
		"/repos/acme/widgets/commits/main/check-runs":         "commits/main/check-runs",
		"/search/issues":                                      "/search/issues",
		"/rate_limit":                                         "/rate_limit",
		"/repositories/123456/pulls":                          "/repositories/*",
	} {
		if got := ghRESTKey(path); got != want {
			t.Errorf("ghRESTKey(%q) = %q, want %q", path, got, want)
		}
	}
}

func ghCountRequest(t *testing.T, method, host, path string) *http.Request {
	t.Helper()
	request, err := http.NewRequest(method, "https://"+host+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func ghCallForTest(t *testing.T, env map[string]string) *ghCallRecord {
	t.Helper()
	call := newGhCall(env, &testlog.Buffer{})
	t.Cleanup(call.relays.close)
	return call
}

// ghReportLine uses a real pipe, so the production atomic-write bound applies.
func ghReportLine(t *testing.T, record *ghCallRecord, final bool) map[string]any {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	record.sinkOnce.Do(func() {})
	record.sink = write
	record.report(final, 0)
	_ = write.Close()
	record.sink = nil
	data, err := io.ReadAll(read)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > ghLineMax {
		t.Errorf("line has %d bytes, want at most %d", len(data), ghLineMax)
	}
	lines := ghCallLines(t, string(data))
	if len(lines) != 1 {
		t.Fatalf("report wrote %q, want one line", data)
	}
	return lines[0]
}

// If this test fails because it is brittle, delete it.
func TestGhObservationsSeparateUpstreamAttemptsFromLocalOutcomes(t *testing.T) {
	t.Parallel()
	record := ghCallForTest(t, nil)
	record.guardAnswered(leakguard.VisibilityFromCurl)
	if record.guardREST != 0 || record.gh.Charged != 0 {
		t.Fatal("a visibility source guessed a curl request or answer")
	}
	for _, row := range []struct {
		kind   ghCallKind
		method string
		host   string
		path   string
		status int
	}{
		{ghKindRun, "GET", "api.github.com", "/repos/acme/widgets/issues/1", 200},
		{ghKindRun, "GET", "api.github.com", "/repos/acme/widgets/issues/2", 404},
		{ghKindRun, "GET", "api.github.com", "/repos/acme/widgets/issues/3", 304},
		{ghKindRun, "GET", "api.github.com", "/repos/acme/widgets/issues/4", 0},
		{ghKindRun, "GET", "api.github.com", "/rate_limit", 200},
		{ghKindRun, "POST", "api.github.com", "/rate_limit", 200},
		{ghKindRun, "POST", "api.github.com", "/graphql", 200},
		{ghKindRun, "GET", "uploads.github.com", "/assets", 200},
		{ghKindGuardRead, "GET", "api.github.com", "/repos/acme/widgets", 200},
		{ghKindGuardRead, "GET", "api.github.com", "/repos/acme/widgets", 304},
		{ghKindGuardRead, "POST", "api.github.com", "/graphql", 200},
	} {
		var response *http.Response
		var err error
		if row.status == 0 {
			err = errors.New("no upstream answer")
		} else {
			response = &http.Response{StatusCode: row.status}
		}
		record.observe(row.kind, ghCountRequest(t, row.method, row.host, row.path), response, err)
	}
	record.cacheError()
	record.cacheError()
	line := ghReportLine(t, record, true)
	for key, want := range map[string]int{
		"rest": 6, "graphql": 1, "other_hosts": 1, "guard_rest": 2, "guard_graphql": 1,
		"charged": 4, "revalidated": 2, "refused": 0, "cache_errors": 2,
	} {
		if got := number(line, key); got != want {
			t.Errorf("%s=%d, want %d: %v", key, got, want, line)
		}
	}
	wantRouteCounts(t, line, map[string]ghRouteCounts{
		"issues/*":    {Charged: 2, Revalidated: 1},
		"/rate_limit": {Charged: 1},
		"repo":        {Charged: 1, Revalidated: 1},
	})
	for _, removed := range []string{"cached", "uncounted"} {
		if _, ok := line[removed]; ok {
			t.Errorf("obsolete field %q remains", removed)
		}
	}
	paths := line["rest_paths"].(map[string]any)
	rate := paths["/rate_limit"].(map[string]any)
	if len(rate) != 1 || number(rate, "charged") != 1 {
		t.Errorf("zero route members were not omitted: %v", rate)
	}
}

func TestGhPeriodicLinesCountGuardAndCallerOutcomesOnce(t *testing.T) {
	t.Parallel()
	record := ghCallForTest(t, nil)
	repo := ghCountRequest(t, "GET", "api.github.com", "/repos/acme/widgets")
	issues := ghCountRequest(t, "GET", "api.github.com", "/repos/acme/widgets/issues/1")
	graph := ghCountRequest(t, "POST", "api.github.com", "/graphql")
	record.observe(ghKindGuardRead, repo, &http.Response{StatusCode: 200}, nil)
	record.observe(ghKindGuardRead, graph, &http.Response{StatusCode: 200}, nil)
	record.observe(ghKindRun, issues, &http.Response{StatusCode: 304}, nil)
	record.cacheError()
	first := ghReportLine(t, record, false)
	record.observe(ghKindGuardRead, repo, nil, errors.New("no answer"))
	record.observe(ghKindRun, graph, &http.Response{StatusCode: 200}, nil)
	record.cacheError()
	last := ghReportLine(t, record, true)
	for key, want := range map[string]int{
		"rest": 1, "graphql": 1, "other_hosts": 0, "guard_rest": 2, "guard_graphql": 1,
		"charged": 1, "revalidated": 1, "refused": 0, "cache_errors": 2,
	} {
		got := max(0, number(first, key)) + max(0, number(last, key))
		if got != want {
			t.Errorf("sum of %s=%d, want %d: %v, %v", key, got, want, first, last)
		}
	}
	wantRouteCounts(t, first, map[string]ghRouteCounts{"repo": {Charged: 1}, "issues/*": {Revalidated: 1}})
	wantRouteCounts(t, last, map[string]ghRouteCounts{})
	if first["final"] != false || first["status"] != nil || last["final"] != true || number(last, "status") != 0 {
		t.Errorf("periodic/final metadata is wrong: %v, %v", first, last)
	}
}

func TestGhLinesIdentifyTheSameSessionAsCommitTrailers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"omp", map[string]string{"DISPATCH_HOST": "omp", "DISPATCH_SESSION_ID": "omp-session"}, "omp-session"},
		{"claude envoy", map[string]string{"DISPATCH_HOST": "claude", "ENVOY_SESSION_ID": "envoy-session", "CLAUDE_CODE_SESSION_ID": "fallback"}, "envoy-session"},
		{"claude fallback", map[string]string{"DISPATCH_HOST": "claude", "CLAUDE_CODE_SESSION_ID": "claude-session"}, "claude-session"},
		{"claude child", map[string]string{"CLAUDE_CODE_CHILD_SESSION": "1", "ENVOY_SESSION_ID": "child-session"}, "child-session"},
		{"none", nil, ""},
		{"unknown host", map[string]string{"DISPATCH_HOST": "other", "DISPATCH_SESSION_ID": "not-ours"}, ""},
		{"invalid", map[string]string{"DISPATCH_HOST": "omp", "DISPATCH_SESSION_ID": "not/a/session"}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			line := ghReportLine(t, ghCallForTest(t, row.env), true)
			id, present := line["session"].(string)
			if id != row.want || present != (row.want != "") {
				t.Errorf("session=%v, want %q, omitted when empty", line["session"], row.want)
			}
			trailers := gitTrailers(row.env)
			if row.want == "" {
				if len(trailers) != 0 {
					t.Errorf("no count session but trailers=%v", trailers)
				}
			} else if len(trailers) != 1 || trailers[0].value != id {
				t.Errorf("count session %q differs from commit trailers %v", id, trailers)
			}
		})
	}
}

func TestGhLinesKeepRoutesWhenEscapingWouldExceedOneWrite(t *testing.T) {
	t.Parallel()
	for _, text := range []string{strings.Repeat("<&\n", 256), strings.Repeat("\xff", 256)} {
		record := ghCallForTest(t, map[string]string{"LEGION_ROLE": text, "LEGION_ISSUE": text})
		record.owner, record.repository, record.command, record.appSlug = text, text, text, text
		for i := range 40 {
			path := "/repos/acme/widgets/" + string(rune('a'+i/26)) + string(rune('a'+i%26)) + strings.Repeat("&", 60)
			record.observe(ghKindRun, ghCountRequest(t, "GET", "api.github.com", path), &http.Response{StatusCode: 200}, nil)
		}
		if len(record.gh.RESTPaths) > 17 {
			t.Fatalf("stored %d route counters, want at most 17", len(record.gh.RESTPaths))
		}
		line := ghReportLine(t, record, true)
		paths := line["rest_paths"].(map[string]any)
		sum := 0
		for _, raw := range paths {
			counts := raw.(map[string]any)
			sum += number(counts, "charged")
		}
		if sum != 40 || number(line, "charged") != 40 || len(paths) > 17 || paths[ghRESTOther] == nil {
			t.Errorf("bounded routes lost counts: %v", line)
		}
		last := ghReportLine(t, record, true)
		if number(last, "charged") != 0 || last["rest_paths"] != nil {
			t.Errorf("folded routes were reported again: %v", last)
		}
	}
}

func TestGhFailedLogWriteKeepsCountsForTheNextLine(t *testing.T) {
	t.Parallel()
	record := ghCallForTest(t, nil)
	record.observe(ghKindGuardRead, ghCountRequest(t, "GET", "api.github.com", "/repos/acme/widgets"), &http.Response{StatusCode: 200}, nil)
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = read.Close()
	_ = write.Close()
	record.sinkOnce.Do(func() {})
	record.sink = write
	record.report(false, 0)
	line := ghReportLine(t, record, true)
	if number(line, "guard_rest") != 1 || number(line, "charged") != 1 || number(line, "unwritten") != 1 {
		t.Errorf("failed write consumed counts: %v", line)
	}
	wantRouteCounts(t, line, map[string]ghRouteCounts{"repo": {Charged: 1}})
}

// ghFinishedRead is one GET of path, after /repos/acme/widgets/, through record, which status
// answered, or none answered where status is 0.
func ghFinishedRead(t *testing.T, record *ghCallRecord, path string, status int) {
	t.Helper()
	var response *http.Response
	var err error
	if status == 0 {
		err = errors.New("no upstream answer")
	} else {
		response = &http.Response{StatusCode: status}
	}
	record.observe(ghKindRun, ghCountRequest(t, "GET", "api.github.com", "/repos/acme/widgets/"+path), response, err)
}

// ghCallInPod is a call whose record of the finished objects its pod read is under dir, the pod's
// cache directory.
func ghCallInPod(t *testing.T, dir string) *ghCallRecord {
	t.Helper()
	record := ghCallForTest(t, nil)
	record.relays.cache.dir = dir
	return record
}

// A read of a finished object, which GitHub never changes once it exists (a job's log, an
// attempt's logs, an artifact's archive, a blob), counts on its route as first where no call of
// the pod read that exact path before, and as repeated where one did, in the same call or an
// earlier one. A read GitHub refused or never answered is no read, a read in another pod is no
// repeat, and no other route counts either, a run's logs among them, which a re-run replaces.
func TestGhLinesCountRepeatedReadsOfFinishedObjects(t *testing.T) {
	t.Parallel()
	pod := filepath.Join(t.TempDir(), "legion-gh")
	earlier := ghCallInPod(t, pod)
	ghFinishedRead(t, earlier, "actions/jobs/7/logs", http.StatusFound)
	ghFinishedRead(t, earlier, "actions/jobs/7/logs", http.StatusFound)
	ghFinishedRead(t, earlier, "actions/jobs/8/logs", http.StatusNotFound)
	ghFinishedRead(t, earlier, "actions/jobs/7", http.StatusOK)
	ghFinishedRead(t, earlier, "actions/runs/9/logs", http.StatusFound)
	ghFinishedRead(t, earlier, "actions/runs/9/attempts/2/logs", http.StatusFound)
	ghFinishedRead(t, earlier, "actions/artifacts/10/zip", http.StatusFound)
	ghFinishedRead(t, earlier, "git/blobs/0f1e2d3c", http.StatusOK)
	line := ghReportLine(t, earlier, true)
	for route, want := range map[string]map[string]int{
		"actions/jobs/*/logs":     {"charged": 3, "first": 1, "repeated": 1},
		"actions/jobs/*":          {"charged": 1},
		"actions/runs/*/logs":     {"charged": 1},
		"actions/runs/*/attempts": {"charged": 1, "first": 1},
		"actions/artifacts/*/zip": {"charged": 1, "first": 1},
		"git/blobs/*":             {"charged": 1, "first": 1},
	} {
		wantRoute(t, line, route, want)
	}
	later := ghCallInPod(t, pod)
	ghFinishedRead(t, later, "actions/jobs/8/logs", http.StatusFound)
	ghFinishedRead(t, later, "actions/runs/9/attempts/2/logs", http.StatusFound)
	ghFinishedRead(t, later, "actions/runs/9/attempts/3/logs", http.StatusFound)
	ghFinishedRead(t, later, "git/blobs/0f1e2d3c", http.StatusNotModified)
	ghFinishedRead(t, later, "actions/artifacts/10/zip", 0)
	line = ghReportLine(t, later, true)
	for route, want := range map[string]map[string]int{
		"actions/jobs/*/logs":     {"charged": 1, "first": 1},
		"actions/runs/*/attempts": {"charged": 2, "first": 1, "repeated": 1},
		"git/blobs/*":             {"revalidated": 1, "repeated": 1},
		"actions/artifacts/*/zip": {},
	} {
		wantRoute(t, line, route, want)
	}
	if number(line, "cache_errors") != 0 {
		t.Errorf("cache_errors=%d, want 0: %v", number(line, "cache_errors"), line)
	}
	elsewhere := ghCallInPod(t, filepath.Join(t.TempDir(), "legion-gh"))
	ghFinishedRead(t, elsewhere, "actions/jobs/7/logs", http.StatusFound)
	wantRoute(t, ghReportLine(t, elsewhere, true), "actions/jobs/*/logs", map[string]int{"charged": 1, "first": 1})
}

// A read the pod's record cannot be checked against, where its directory or its file is not this
// user's alone or is a link, counts as a cache error and as neither first nor repeated, so its
// route shows a read that nobody can say was repeated; nothing outside the record is written.
func TestGhLinesCountNoRepeatWhereThePodsRecordCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, obstruction := range []string{"directory", "link", "non-private"} {
		t.Run(obstruction, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "legion-gh")
			outside := filepath.Join(t.TempDir(), "outside")
			const untouched = "not a record of reads"
			if err := os.WriteFile(outside, []byte(untouched), 0o600); err != nil {
				t.Fatal(err)
			}
			if obstruction == "directory" {
				if err := os.WriteFile(dir, []byte(untouched), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				if !ghStateDir(dir, os.Getuid()) {
					t.Fatal("cache directory")
				}
				record := filepath.Join(dir, ".reads")
				if obstruction == "link" {
					if err := os.Symlink(outside, record); err != nil {
						t.Fatal(err)
					}
				} else if err := os.WriteFile(record, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			call := ghCallInPod(t, dir)
			ghFinishedRead(t, call, "actions/jobs/7/logs", http.StatusFound)
			ghFinishedRead(t, call, "actions/jobs/7/logs", http.StatusFound)
			line := ghReportLine(t, call, true)
			wantRoute(t, line, "actions/jobs/*/logs", map[string]int{"charged": 2})
			if number(line, "cache_errors") != 2 {
				t.Errorf("cache_errors=%d, want 2: %v", number(line, "cache_errors"), line)
			}
			if data, err := os.ReadFile(outside); err != nil || string(data) != untouched {
				t.Errorf("the record wrote outside its directory: %q, %v", data, err)
			}
		})
	}
}

// The pod's record keeps at most its bound of paths and drops the least recently read first, as
// the cache drops its least recently used answers: a path read again stays, and a path every other
// path was read after is read as first again.
func TestThePodsRecordOfFinishedReadsDropsTheLeastRecentlyRead(t *testing.T) {
	t.Parallel()
	call := ghCallInPod(t, filepath.Join(t.TempDir(), "legion-gh"))
	call.relays.cache.readsBound = 2
	// 1 and 2 are first; 1 again is repeated and newest; 3 is first and drops 2; 1 again is
	// repeated; 2 is first again.
	for _, job := range []string{"1", "2", "1", "3", "1", "2"} {
		ghFinishedRead(t, call, "actions/jobs/"+job+"/logs", http.StatusFound)
	}
	wantRoute(t, ghReportLine(t, call, true), "actions/jobs/*/logs", map[string]int{"charged": 6, "first": 4, "repeated": 2})
	if info, err := os.Stat(filepath.Join(call.relays.cache.dir, ghCacheReadsFile)); err != nil || info.Size() != 2*sha256.Size {
		t.Errorf("the record holds more than its bound of two paths: %v, %v", info, err)
	}
}

// A record that is no whole list of digests, as no writer of it leaves one, says nothing of the
// read that finds it, which counts as a cache error; the record is replaced, so the next read of
// that path is repeated.
func TestAMalformedRecordOfFinishedReadsIsReplaced(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "legion-gh")
	if !ghStateDir(dir, os.Getuid()) {
		t.Fatal("cache directory")
	}
	if err := os.WriteFile(filepath.Join(dir, ghCacheReadsFile), []byte("torn"), 0o600); err != nil {
		t.Fatal(err)
	}
	call := ghCallInPod(t, dir)
	ghFinishedRead(t, call, "actions/jobs/7/logs", http.StatusFound)
	ghFinishedRead(t, call, "actions/jobs/7/logs", http.StatusFound)
	line := ghReportLine(t, call, true)
	wantRoute(t, line, "actions/jobs/*/logs", map[string]int{"charged": 2, "repeated": 1})
	if number(line, "cache_errors") != 1 {
		t.Errorf("cache_errors=%d, want 1: %v", number(line, "cache_errors"), line)
	}
}
