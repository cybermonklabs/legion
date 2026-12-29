package launcher

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func stubTestPG(t *testing.T) (program, calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	script := "#!/bin/sh\nif [ -f \"$" + testPGLogVariable + "\" ]; then log=present; else log=absent; fi\n" +
		"printf '%s %s %s %s %s\\n' \"$1\" \"$" + TestPGVariable + "\" \"$" + testPGDirVariable + "\" \"$" + testPGLogVariable + "\" \"$log\" >> " + shellprefix.Literal(calls) +
		"\nexit $(cat " + shellprefix.Literal(filepath.Join(dir, "exit")) + ")\n"
	program = filepath.Join(dir, testPGProgram)
	if err := testexec.WriteFile(program, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "exit"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return program, calls
}

func (g *rig) toldTestPG(generation uint64, env []string) string {
	g.t.Helper()
	return g.told(generation, "${"+TestPGVariable+"-unset}|${"+TestPGLogVariable+"-unset}", env, "")
}

func TestEveryGenerationIsToldTheDSNItsOwnLauncherServes(t *testing.T) {
	t.Parallel()
	const fromTheDaemon = "postgres://legion_test@127.0.0.1:5433/postgres?sslmode=disable"
	const fromElsewhere = "/somewhere/else.log"
	carried := []string{TestPGVariable + "=" + fromTheDaemon, TestPGLogVariable + "=" + fromElsewhere}
	want := TestPGDSN + "|" + filepath.Join(FixedRoot, RoleTestPGLog)
	serving := newSessionRig(t, Config{TestPostgres: true})
	if got := serving.toldTestPG(1, carried); got != want {
		t.Errorf("a generation whose start command carried %s=%q and %s=%q ran with %s|%s=%q, want this launcher's own %q",
			TestPGVariable, fromTheDaemon, TestPGLogVariable, fromElsewhere, TestPGVariable, TestPGLogVariable, got, want)
	}
	if got := serving.toldTestPG(2, nil); got != want {
		t.Errorf("a generation whose start command named neither ran with %s|%s=%q, want this launcher's own %q",
			TestPGVariable, TestPGLogVariable, got, want)
	}
	none := newSessionRig(t, Config{})
	if got := none.toldTestPG(1, carried); got != "unset|unset" {
		t.Errorf("a generation of a launcher that serves no test database ran with %s|%s=%q, want neither variable",
			TestPGVariable, TestPGLogVariable, got)
	}
}

func TestTheLauncherServesTheTestDatabaseBeforeAnyRoleAndKeepsAsking(t *testing.T) {
	t.Parallel()
	program, calls := stubTestPG(t)
	rolesDir := t.TempDir()
	var log bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	done := serveTestPG(ctx, Config{RolesDir: rolesDir, TestPostgres: true, testPG: testPGConfig{program: program, interval: 20 * time.Millisecond}},
		&roleLog{stdout: &log, stderr: &log}, &pidGuard{})
	t.Cleanup(func() { cancel(); testwait.Receive(t, "serveTestPG's loop to return", done) })
	first, err := os.ReadFile(calls)
	if err != nil {
		t.Fatalf("serveTestPG returned before its first ensure ran: %v", err)
	}
	want := "ensure " + TestPGDSN + " " + filepath.Join(rolesDir, TestPGDirName) + " " + testPGLog(rolesDir) + " present\n"
	if string(first) != want {
		t.Errorf("the first call is %q, want %q", first, want)
	}
	var again []byte
	if !testwait.Holds(waitBound(t), 5*time.Millisecond, func() bool {
		var err error
		again, err = os.ReadFile(calls)
		return err == nil && strings.Count(string(again), "ensure ") > 1
	}) {
		t.Fatalf("the launcher asked once and never again: %q", again)
	}
	if got := strings.ReplaceAll(string(again), want, ""); got != "" {
		t.Errorf("a later call is %q, want every call to be %q", got, want)
	}
}

func TestATestDatabaseLogIsKeptAndOneThatCannotBeMadeOnlyLogs(t *testing.T) {
	t.Parallel()
	program, calls := stubTestPG(t)
	serve := func(rolesDir string) string {
		t.Helper()
		log := &lockedBuffer{}
		ctx, cancel := context.WithCancel(context.Background())
		done := serveTestPG(ctx, Config{RolesDir: rolesDir, TestPostgres: true, testPG: testPGConfig{program: program, interval: time.Hour}},
			&roleLog{stdout: log, stderr: log}, &pidGuard{})
		cancel()
		testwait.Receive(t, "serveTestPG's loop to return", done)
		return log.String()
	}
	rolesDir := t.TempDir()
	const earlier = "an earlier server's line\n"
	if err := os.MkdirAll(testPGDir(rolesDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(testPGLog(rolesDir), []byte(earlier), 0o600); err != nil {
		t.Fatal(err)
	}
	if said := serve(rolesDir); strings.Contains(said, "launcher: test database:") {
		t.Errorf("over a log already there the container log holds %q, want no refusal", said)
	}
	if kept, err := os.ReadFile(testPGLog(rolesDir)); err != nil || string(kept) != earlier {
		t.Errorf("the log the launcher found holds %q (%v), want it kept as %q", kept, err, earlier)
	}
	blocked := filepath.Join(t.TempDir(), "roles")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(calls); err != nil {
		t.Fatal(err)
	}
	if said := serve(blocked); !strings.Contains(said, "launcher: test database: make the server's directory:") {
		t.Errorf("over a log that cannot be made the container log holds %q, want the refusal named", said)
	}
	want := "ensure " + TestPGDSN + " " + testPGDir(blocked) + " " + testPGLog(blocked) + " absent\n"
	if ran, err := os.ReadFile(calls); err != nil || string(ran) != want {
		t.Errorf("after a log that could not be made the script ran %q (%v), want %q", ran, err, want)
	}
}

func TestATestDatabaseThatCannotStartOnlyLogs(t *testing.T) {
	t.Parallel()
	program, calls := stubTestPG(t)
	if err := os.WriteFile(filepath.Join(filepath.Dir(calls), "exit"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	log := &lockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	done := serveTestPG(ctx, Config{RolesDir: t.TempDir(), TestPostgres: true, testPG: testPGConfig{program: program, interval: time.Hour}},
		&roleLog{stdout: log, stderr: log}, &pidGuard{})
	t.Cleanup(func() { cancel(); testwait.Receive(t, "serveTestPG's loop to return", done) })
	if !strings.Contains(log.String(), "launcher: test database:") {
		t.Errorf("the container log holds %q, want the refusal named", log.String())
	}
}

func TestTheGuardForgetsAChildOnceItsWaitHasRead(t *testing.T) {
	t.Parallel()
	program, calls := stubTestPG(t)
	guard := &pidGuard{}
	cfg := Config{RolesDir: t.TempDir(), TestPostgres: true, testPG: testPGConfig{program: program}}
	if err := runTestPG(context.Background(), cfg, &roleLog{}, guard, ensureRun(cfg)); err != nil {
		t.Fatalf("runTestPG: %v", err)
	}
	if held := guard.held(); len(held) != 0 {
		t.Errorf("the guard still holds %v", held)
	}
	if _, err := os.Stat(calls); err != nil {
		t.Errorf("the script never ran: %v", err)
	}
}

func TestATestDatabaseRunThatHangsIsBounded(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	script := "#!/bin/sh\nsleep 30\n"
	program := filepath.Join(dir, testPGProgram)
	if err := testexec.WriteFile(program, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := Config{RolesDir: t.TempDir(), TestPostgres: true, testPG: testPGConfig{program: program, bound: 200 * time.Millisecond}}
	started := time.Now()
	err := runTestPG(context.Background(), cfg, &roleLog{}, &pidGuard{}, ensureRun(cfg))
	if err == nil || !strings.Contains(err.Error(), "did not finish within") {
		t.Fatalf("runTestPG = %v, want the bound named", err)
	}
	if waited := time.Since(started); waited > 10*time.Second {
		t.Errorf("runTestPG waited %s on a script that hangs", waited)
	}
}

func TestCheckTestPostgresRunsEveryStepAndStopsTheServer(t *testing.T) {
	// Not parallel: it sets PATH of the whole process (t.Setenv), where CheckTestPostgres, which
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	for _, program := range []string{testPGProgram, "psql"} {
		script := "#!/bin/sh\nprintf '%s %s\\n' \"$(basename \"$0\")\" \"$*\" >> " + shellprefix.Literal(calls) + "\nexit $(cat " + shellprefix.Literal(filepath.Join(dir, "exit")) + ")\n"
		if err := testexec.WriteFile(filepath.Join(dir, program), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "exit"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := CheckTestPostgres(filepath.Join(dir, "cluster")); err != nil {
		t.Fatalf("CheckTestPostgres: %v", err)
	}
	ran, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		testPGProgram + " check\n", testPGProgram + " ensure\n",
		"psql -X -q " + TestPGDSN + " -c create database legion_probe_testpg strategy file_copy\n",
		"psql -X -q " + TestPGDSN + " -c drop database legion_probe_testpg with (force)\n",
		testPGProgram + " stop\n",
	} {
		if !strings.Contains(string(ran), want) {
			t.Errorf("the probe ran %q, want a %q among them", ran, want)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "exit"), []byte("3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(calls); err != nil {
		t.Fatal(err)
	}
	err = CheckTestPostgres(filepath.Join(dir, "cluster"))
	if err == nil || !strings.Contains(err.Error(), "the pod's own test database") {
		t.Fatalf("CheckTestPostgres on a failing step = %v, want the failure named", err)
	}
	if again, readErr := os.ReadFile(calls); readErr != nil || !strings.Contains(string(again), testPGProgram+" stop\n") {
		t.Errorf("a failed probe ran %q (%v), want the server stopped all the same", again, readErr)
	}
}

func TestTheGuardHoldsATestDatabaseChildWhileItRunsAndForgetsItOnceItsWaitHasRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	program, marker, release := filepath.Join(dir, testPGProgram), filepath.Join(dir, "pid"), filepath.Join(dir, "release")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$$\" > %s\nwhile [ ! -f %s ]; do sleep .02; done\n", shellprefix.Literal(marker), shellprefix.Literal(release))
	if err := testexec.WriteFile(program, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	guard := &pidGuard{}
	cfg := Config{RolesDir: t.TempDir(), TestPostgres: true, testPG: testPGConfig{program: program}}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	ran := make(chan struct{})
	var runErr error
	go func() {
		defer close(ran)
		runErr = runTestPG(ctx, cfg, &roleLog{}, guard, resetRun(pgDiskUnder, pgDiskSize))
	}()
	t.Cleanup(func() {
		cancel()
		<-ran
	})
	var pid int
	if !testwait.Holds(30*time.Second, 5*time.Millisecond, func() bool {
		written, _ := os.ReadFile(marker)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(written)))
		return pid > 1
	}) {
		t.Fatal("the reset's child never wrote its PID")
	}
	guard.mu.Lock()
	held := guard.held()
	guard.mu.Unlock()
	if !slices.Contains(held, pid) {
		t.Errorf("while the reset's child %d runs, the guard holds %v, so a reap of the namespace would take it for an orphan", pid, held)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ran:
		if runErr != nil {
			t.Fatalf("runTestPG: %v", runErr)
		}
	case <-ctx.Done():
		t.Fatal("runTestPG did not return once its child was released")
	}
	guard.mu.Lock()
	defer guard.mu.Unlock()
	if held := guard.held(); len(held) != 0 {
		t.Errorf("the reset's child has ended, but the guard still holds %v", held)
	}
}

const (
	scriptPGClosed = `psql: error: connection to server at "127.0.0.1", port 5433 failed: server closed the connection unexpectedly`
	// What psql prints when the server closes the connection: the line the script matches and the
	// two lines that follow it, which must reach the step's own destination with it.
	scriptPGClosedWhole = scriptPGClosed + "\n\tThis probably means the server terminated abnormally\n\tbefore or while processing the request."
	scriptPGFATAL       = "2026-01-01 00:00:00 UTC [42] FATAL:  setsid() failed: Operation not permitted"
	scriptPGCtl         = "pg_ctl: could not start server due to setsid() failure: Operation not permitted"
)

type scriptPGFixture struct {
	dir, bin, log, script string
}

func newScriptPGFixture(t *testing.T) scriptPGFixture {
	t.Helper()
	dir := t.TempDir()
	r := scriptPGFixture{dir, filepath.Join(dir, "bin"), filepath.Join(dir, "server.log"), pgDiskScript(t)}
	for _, name := range []string{"bin", "data"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "data", "PG_VERSION"), []byte("18\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.fake(t, "psql", `
for sql do :; done
case $sql in
  "select has_parameter_privilege"*)
    if [ "$TARGET" != serving ] && [ ! -f "$LEGION_TESTPG_DIR/granted" ]; then exit 1; fi
    operation=serving ;;
  "grant usage on schema pg_toast"*) operation=grant ;;
  "select 1 from "*) printf '1\n'; exit 0 ;;
  *) exit 0 ;;
esac
if [ "$TARGET" = "$operation" ]; then
  count "$operation"
  if [ "$attempt" -le "$FAILURES" ]; then printf '%s\n' "$DIAGNOSTIC" >&2; exit "$STATUS"; fi
fi
case $operation in
  serving) printf 't\n' ;;
  grant) : > "$LEGION_TESTPG_DIR/granted" ;;
esac
`)
	r.fake(t, "pg_isready", `
count ready
if [ "$attempt" -le "$PROBE_FAILURES" ]; then
  if [ -n "$PROBE_DIAGNOSTIC" ] && { [ -z "$PROBE_DIAGNOSTIC_AT" ] || [ "$attempt" -eq "$PROBE_DIAGNOSTIC_AT" ]; }; then
    printf "%s$PROBE_END" "$PROBE_DIAGNOSTIC" >> "$LEGION_TESTPG_LOG"
  fi
  exit 2
fi
`)
	r.fake(t, "stat", `
size=$("$REAL_STAT" "$@") || exit
count stat
if [ "$attempt" -eq 1 ] && [ -n "$STAT_FIRST_LESS" ]; then size=$((size - STAT_FIRST_LESS)); fi
printf '%s\n' "$size"
if [ "$attempt" -eq 2 ] && [ -n "$STAT_SECOND_APPENDS" ]; then printf '%s\n' "$STAT_SECOND_APPENDS" >> "$LEGION_TESTPG_LOG"; fi
`)
	r.fake(t, "pg_ctl", `
for operation do :; done
[ "$operation" = start ] || exit 0
count start
printf '%s\n' "$$" >> "$LEGION_TESTPG_DIR/start.pids"
if [ "$attempt" -le "$START_FAILURES" ]; then
  if [ "$START_STREAM" = stdout ]; then printf '%s\n' "$START_DIAGNOSTIC"; else printf '%s\n' "$START_DIAGNOSTIC" >&2; fi
  exit "$START_STATUS"
fi
`)
	// The script's waits are for a server, which no row here runs: a fake sleep keeps a row's real
	// time off the run's own bound and records every wait the script asks for.
	r.fake(t, "sleep", `
for seconds do :; done
count sleep
printf '%s\n' "$seconds" >> "$LEGION_TESTPG_DIR/sleep.seconds"
`)
	return r
}

func (r scriptPGFixture) fake(t *testing.T, name, body string) {
	t.Helper()
	const prologue = `#!/bin/sh
set -eu
count() {
  file=$LEGION_TESTPG_DIR/$1.attempts
  printf '%s\n' "$1" >> "$file"
  attempt=$(wc -l < "$file")
}
`
	if err := testexec.WriteFile(filepath.Join(r.bin, name), []byte(prologue+body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (r scriptPGFixture) run(t *testing.T, directGrant bool, command string, env ...string) (string, int) {
	t.Helper()
	ctx := testwait.Context(t)
	cmd := exec.CommandContext(ctx, r.script, command)
	if directGrant {
		cmd = exec.CommandContext(ctx, "sh", "-c", `script=$1; set -- stop; . "$script"; need_dsn; super -d template1 -c "grant usage on schema pg_toast to legion_test"`, "sh", r.script)
	}
	cmd.WaitDelay = time.Second
	realStat, err := exec.LookPath("stat")
	if err != nil {
		t.Fatal(err)
	}
	cmd.Env = mergeEnv(os.Environ(), append([]string{
		"PATH=" + r.bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"PGBIN=" + r.bin, TestPGVariable + "=" + TestPGDSN, testPGDirVariable + "=" + r.dir, testPGLogVariable + "=" + r.log,
		"TEST_UNDECLARED_OUTPUTS_DIR=", "TARGET=", "FAILURES=0", "PROBE_FAILURES=0", "PROBE_DIAGNOSTIC=", "PROBE_DIAGNOSTIC_AT=", "PROBE_END=\\n", "START_FAILURES=0", "START_STATUS=1", "START_STREAM=stderr",
		"REAL_STAT=" + realStat, "STAT_FIRST_LESS=", "STAT_SECOND_APPENDS=",
	}, env...))
	out, err := cmd.CombinedOutput()
	if err == nil {
		return string(out), 0
	}
	var exit *exec.ExitError
	if ctx.Err() != nil || !errors.As(err, &exit) {
		t.Fatalf("%s %s: %v: %s", r.script, command, err, out)
	}
	return string(out), exit.ExitCode()
}

func (r scriptPGFixture) attempts(t *testing.T, name string, want int) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, name+".attempts"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if got := strings.Count(string(b), "\n"); got != want {
		t.Errorf("%s made %d attempts, want %d", name, got, want)
	}
}

func (r scriptPGFixture) serverLog(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(r.log)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func assertScriptPGRetries(t *testing.T, log, phrase string, n int) {
	t.Helper()
	if got := strings.Count(log, phrase); got != n {
		t.Errorf("%d retry lines with %q, want %d in:\n%s", got, phrase, n, log)
	}
	for i := 2; i <= n+1; i++ {
		if want := fmt.Sprintf("%s, %d of 3", phrase, i); !strings.Contains(log, want) {
			t.Errorf("no %q in:\n%s", want, log)
		}
	}
}

func TestTheTestDatabaseScriptRetriesOnlyAConnectionClosedBeforeItsStatement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, diagnostic            string
		failures, code, exit, tries int
	}{
		{"closed_once", scriptPGClosedWhole, 1, 2, 0, 2},
		{"closed_twice", scriptPGClosedWhole, 2, 2, 0, 3},
		{"closed_every_time", scriptPGClosedWhole, 4, 2, 2, 3},
		{"exit_one", scriptPGClosed, 1, 1, 1, 1},
		{"socket_missing", "psql: error: connection to server on socket failed: No such file or directory", 1, 2, 2, 1},
		{"refused", "psql: error: connection to server on socket failed: Connection refused", 1, 2, 2, 1},
		{"diagnostic_on_second_line", "psql: error: other failure\n" + scriptPGClosed, 1, 2, 2, 1},
		{"closed_after_connect", "server closed the connection unexpectedly", 1, 2, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newScriptPGFixture(t)
			out, code := r.run(t, true, "", "TARGET=grant", "DIAGNOSTIC="+tc.diagnostic,
				fmt.Sprintf("STATUS=%d", tc.code), fmt.Sprintf("FAILURES=%d", tc.failures))
			if code != tc.exit {
				t.Errorf("grant exit %d, want %d:\n%s", code, tc.exit, out)
			}
			r.attempts(t, "grant", tc.tries)
			assertScriptPGRetries(t, out, "trying a fresh connection", tc.tries-1)
			if got, want := strings.Count(out, tc.diagnostic+"\n"), min(tc.tries, tc.failures); got != want {
				t.Errorf("stderr held %d copies of the diagnostic, want %d:\n%s", got, want, out)
			}
			if got, want := strings.Contains(out, "giving up after 3 attempts"), tc.name == "closed_every_time"; got != want {
				t.Errorf("give-up message present = %t, want %t:\n%s", got, want, out)
			}
		})
	}
}

func TestTheTestDatabaseScriptFinishesEnsureAfterTheTemplateGrantConnectionCloses(t *testing.T) {
	t.Parallel()
	r := newScriptPGFixture(t)
	out, code := r.run(t, false, "ensure", "TARGET=grant", "DIAGNOSTIC="+scriptPGClosedWhole, "STATUS=2", "FAILURES=1")
	log := r.serverLog(t)
	if code != 0 || !strings.Contains(out, "serving "+TestPGDSN) {
		t.Errorf("ensure exit %d:\n%s\nserver log:\n%s", code, out, log)
	}
	r.attempts(t, "grant", 2)
	// The server answers at the first check after the start, so ensure waits for no second one.
	r.attempts(t, "sleep", 0)
	assertScriptPGRetries(t, log, "trying a fresh connection", 1)
	if got := strings.Count(log, scriptPGClosedWhole+"\n"); got != 1 || strings.Contains(out, scriptPGClosed) {
		t.Errorf("the grant's whole stderr must reach the server log alone, once for its one refused attempt; the log held %d copies of it:\n%s\nserver log:\n%s", got, out, log)
	}
}

func TestTheTestDatabaseScriptChecksServingAgainBeforeStarting(t *testing.T) {
	t.Parallel()
	r := newScriptPGFixture(t)
	out, code := r.run(t, false, "ensure", "TARGET=serving", "DIAGNOSTIC="+scriptPGClosedWhole, "STATUS=2", "FAILURES=1")
	if code != 0 || !strings.Contains(out, "a server already serves") {
		t.Errorf("ensure exit %d:\n%s", code, out)
	}
	r.attempts(t, "serving", 2)
	r.attempts(t, "ready", 0)
	r.attempts(t, "start", 0)
	// A server that already serves is found at the first check, so ensure waits for none.
	r.attempts(t, "sleep", 0)
	for _, line := range strings.Split(scriptPGClosedWhole, "\n") {
		if strings.Contains(out, line) {
			t.Errorf("serving's caller sent stderr to /dev/null, so no line of the diagnostic reaches the output; %q did:\n%s", line, out)
		}
	}
}

func TestTheTestDatabaseScriptRetriesAProbeOnlyForANewRefusal(t *testing.T) {
	t.Parallel()
	fragment := strings.TrimPrefix(scriptPGFATAL, "2026-01-01 00:00:00 ") + "\n"
	for _, tc := range []struct {
		name, added, earlier   string
		tries, starts, retries int
		env                    []string
	}{
		{"new_refusal", scriptPGFATAL, "", 2, 0, 1, nil},
		{"new_refusal_after_earlier_lines", scriptPGFATAL, "an earlier line\n", 2, 0, 1, nil},
		{"no_refusal", "", "", 1, 1, 0, nil},
		{"refusal_on_every_attempt", scriptPGFATAL, "", 3, 1, 2, []string{"PROBE_FAILURES=10"}},
		{"another_new_line", "2026-01-01 00:00:00 [77] LOG:  connection received: host=[local]", "", 1, 1, 0, nil},
		{"another_new_fatal", "2026-01-01 00:00:00 [77] FATAL:  the database system is starting up", "", 1, 1, 0, nil},
		{"refusal_without_its_newline", scriptPGFATAL, "", 1, 1, 0, []string{"PROBE_END="}},
		{"old_refusal", "", scriptPGFATAL + "\n", 1, 1, 0, nil},
		{"old_refusal_and_a_new_line", "an unrelated line", scriptPGFATAL + "\n", 1, 1, 0, nil},
		{"refusal_with_more_after_it", scriptPGFATAL + " and more", "", 1, 1, 0, nil},
		{"refusal_written_after_the_probe", "an unrelated line", "", 1, 1, 0, []string{"STAT_SECOND_APPENDS=" + scriptPGFATAL}},
		{"tail_of_a_line_begun_before_the_probe", "an unrelated line", scriptPGFATAL + "\n", 1, 1, 0, []string{fmt.Sprintf("STAT_FIRST_LESS=%d", len(fragment))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newScriptPGFixture(t)
			if err := os.WriteFile(r.log, []byte(tc.earlier), 0o600); err != nil {
				t.Fatal(err)
			}
			out, code := r.run(t, false, "start-locked", append([]string{"PROBE_FAILURES=1", "PROBE_DIAGNOSTIC=" + tc.added}, tc.env...)...)
			if code != 0 {
				t.Errorf("start-locked exit %d:\n%s", code, out)
			}
			r.attempts(t, "ready", tc.tries)
			r.attempts(t, "start", tc.starts)
			assertScriptPGRetries(t, out, "trying pg_isready again", tc.retries)
		})
	}
}

// A server whose postmaster.pid is still there is asked once more through answering, the probe's
// other caller, after listening's own probe: a new refusal there runs pg_isready again, at most
// three attempts in all, and an answer keeps the file.
func TestTheTestDatabaseScriptAsksAServerThatLeftItsPIDFileAgainAfterANewRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		env            []string
		ready, retries int
		lastRetries    int
		keeps          bool
	}{
		{"refused_once_then_answered", []string{"PROBE_FAILURES=2", "PROBE_DIAGNOSTIC_AT=2"}, 3, 1, 0, true},
		{"refused_every_time", []string{"PROBE_FAILURES=10"}, 6, 4, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newScriptPGFixture(t)
			pidFile := filepath.Join(r.dir, "data", "postmaster.pid")
			if err := os.WriteFile(pidFile, []byte("1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			out, code := r.run(t, false, "start-locked", append([]string{"PROBE_DIAGNOSTIC=" + scriptPGFATAL}, tc.env...)...)
			if code != 0 {
				t.Errorf("start-locked exit %d:\n%s", code, out)
			}
			r.attempts(t, "ready", tc.ready)
			r.attempts(t, "start", 1)
			if got := strings.Count(out, "trying pg_isready again"); got != tc.retries {
				t.Errorf("%d retry lines, want %d:\n%s", got, tc.retries, out)
			}
			if got := strings.Count(out, "trying pg_isready again, 3 of 3"); got != tc.lastRetries {
				t.Errorf("%d retry lines name the third attempt, want %d:\n%s", got, tc.lastRetries, out)
			}
			if _, err := os.Stat(pidFile); (err == nil) != tc.keeps {
				t.Errorf("after the probes %s is there: %v, want %v\n%s", pidFile, err == nil, tc.keeps, out)
			}
		})
	}
}

func TestTheTestDatabaseScriptStartsTheServerAgainOnlyWhenPgCtlSaysSetsidRefusedItsServerProcess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, diagnostic               string
		failures, tries, retries, exit int
		env                            []string
	}{
		{"refused_once", scriptPGCtl, 1, 2, 1, 0, nil},
		{"refused_every_time", scriptPGCtl, 4, 3, 2, 1, nil},
		{"other_failure", "pg_ctl: could not start server", 1, 1, 0, 1, nil},
		{"quoted_refusal", "detail: \"" + scriptPGCtl + "\"", 1, 1, 0, 1, nil},
		{"refusal_line_from_a_start_that_succeeded", scriptPGCtl, 1, 1, 0, 0, []string{"START_STATUS=0"}},
		{"refusal_line_on_standard_output", scriptPGCtl, 1, 1, 0, 1, []string{"START_STREAM=stdout"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newScriptPGFixture(t)
			out, code := r.run(t, false, "start-locked", append([]string{"PROBE_FAILURES=1",
				fmt.Sprintf("START_FAILURES=%d", tc.failures), "START_DIAGNOSTIC=" + tc.diagnostic}, tc.env...)...)
			if code != tc.exit || strings.Contains(out, "pg_ctl start failed; "+r.log+" holds its output") != (tc.exit != 0) {
				t.Errorf("start-locked exit %d, want %d:\n%s", code, tc.exit, out)
			}
			r.attempts(t, "start", tc.tries)
			log := r.serverLog(t)
			assertScriptPGRetries(t, log, "trying pg_ctl start again", tc.retries)
			if got, want := strings.Count(log, tc.diagnostic+"\n"), min(tc.failures, tc.tries); got != want {
				t.Errorf("log held %d copies of pg_ctl's stderr, want %d:\n%s", got, want, log)
			}
		})
	}
}

func TestTheTestDatabaseScriptKeepsPgCtlTimingAndItsWriteFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		blocked bool
	}{{"records_timing", false}, {"cannot_write_timing", true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newScriptPGFixture(t)
			outputs := t.TempDir()
			timing := filepath.Join(outputs, "services-start.jsonl")
			if tc.blocked {
				if err := os.Mkdir(timing, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			out, code := r.run(t, false, "start-locked", "TEST_UNDECLARED_OUTPUTS_DIR="+outputs, "PROBE_FAILURES=1")
			if code != 0 {
				t.Errorf("start-locked exit %d:\n%s", code, out)
			}
			r.attempts(t, "start", 1)
			if tc.blocked {
				if log := r.serverLog(t); !strings.Contains(log, "cannot append pg_ctl startup command") || !strings.Contains(log, timing) {
					t.Errorf("no timing failure in server log:\n%s", log)
				}
				return
			}
			b, err := os.ReadFile(timing)
			if err != nil || !strings.Contains(string(b), `"part":"process-start"`) || !strings.Contains(string(b), `"part":"process-ready"`) {
				t.Errorf("pg_ctl timing records: %v:\n%s", err, b)
			}
			pids, err := os.ReadFile(filepath.Join(r.dir, "start.pids"))
			if pid := strings.TrimSpace(string(pids)); err != nil || strings.Count(string(b), `"pid":`+pid+"}") != 2 {
				t.Errorf("pg_ctl ran as PID %q (%v), want both timing records to name it:\n%s", pid, err, b)
			}
		})
	}
}
