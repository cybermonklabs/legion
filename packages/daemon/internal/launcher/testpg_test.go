package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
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
	var timeout *testPGTimeout
	if !errors.As(err, &timeout) || timeout.bound != cfg.testPG.bound {
		t.Fatalf("runTestPG = %v, want a timeout naming the bound %s", err, cfg.testPG.bound)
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
	scriptPGClosed      = `psql: error: connection to server at "127.0.0.1", port 5433 failed: server closed the connection unexpectedly`
	scriptPGClosedWhole = scriptPGClosed + "\n\tThis probably means the server terminated abnormally\n\tbefore or while processing the request."
	scriptPGFATAL       = "2026-01-01 00:00:00 UTC [42] FATAL:  setsid() failed: Operation not permitted"
	scriptPGCtl         = "pg_ctl: could not start server due to setsid() failure: Operation not permitted"
)

func scriptPGAssignment(path, name string) (string, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var found []string
	for _, line := range strings.Split(string(body), "\n") {
		value, ok := strings.CutPrefix(line, name+"=")
		if !ok {
			continue
		}
		if len(value) > 1 && (value[0] == '\'' || value[0] == '"') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		found = append(found, strings.ReplaceAll(value, `\n`, "\n"))
	}
	if len(found) != 1 {
		return "", fmt.Errorf("%s assigns %s %d times at its top level, want once: %q", path, name, len(found), found)
	}
	return found[0], nil
}

func scriptPGDeclaredLimit(path, name string) (int, error) {
	declared, err := scriptPGAssignment(path, name)
	if err != nil {
		return 0, err
	}
	limit, err := strconv.Atoi(declared)
	if err != nil {
		return 0, fmt.Errorf("%s declares %s as %q, want a count: %w", path, name, declared, err)
	}
	if limit < 1 {
		return 0, fmt.Errorf("%s declares %s as %d, want a positive count", path, name, limit)
	}
	return limit, nil
}

func scriptPGDeclared(t *testing.T, name string) string {
	t.Helper()
	declared, err := scriptPGAssignment(pgDiskScript(t), name)
	if err != nil {
		t.Fatal(err)
	}
	return declared
}

func scriptPGLimit(t *testing.T, name string) int {
	t.Helper()
	limit, err := scriptPGDeclaredLimit(pgDiskScript(t), name)
	if err != nil {
		t.Fatal(err)
	}
	return limit
}

func scriptPGSays(t *testing.T, name string, args ...any) string {
	t.Helper()
	for i, arg := range args {
		if count, ok := arg.(int); ok {
			args[i] = strconv.Itoa(count)
		}
	}
	return fmt.Sprintf(scriptPGDeclared(t, name), args...)
}

type scriptPGFixture struct {
	dir, bin, log, data, script string
}

func scriptPGDSNNames(t *testing.T) (user, database string) {
	t.Helper()
	parsed, err := url.Parse(TestPGDSN)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.User.Username(), strings.TrimPrefix(parsed.Path, "/")
}

func newScriptPGFixture(t *testing.T) scriptPGFixture {
	t.Helper()
	dir := t.TempDir()
	r := scriptPGFixture{dir, filepath.Join(dir, "bin"), filepath.Join(dir, "server.log"),
		filepath.Join(dir, "data"), pgDiskScript(t)}
	for _, made := range []string{r.bin, r.data} {
		if err := os.Mkdir(made, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(r.data, "PG_VERSION"), []byte("18\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.fake(t, "psql", `
previous= sql=
for arg do previous=$sql; sql=$arg; done
case $sql in
  "$SERVING_SQL")
    if [ "$TARGET" != serving ] && [ ! -f "$FIXTURE_DIR/granted" ]; then exit 1; fi
    operation=serving ;;
  "$GRANT_SQL") operation=grant ;;
  -)
    [ "$previous" = -f ] || exit 0
    operation=grant ;;
  "$ROLE_EXISTS_SQL" | "$DATABASE_EXISTS_SQL") printf '1\n'; exit 0 ;;
  *) exit 0 ;;
esac
if [ "$TARGET" = "$operation" ]; then
  count "$operation"
  if [ "$attempt" -le "$FAILURES" ]; then printf '%s\n' "$DIAGNOSTIC" >&2; exit "$STATUS"; fi
fi
case $operation in
  serving) printf 't\n' ;;
  grant)
    if [ "$sql" = - ] && ! awk -v grant="$GRANT_SQL;" '
      !depth && /^[[:space:]]*--/ { next }
      {
        rest = $0
        while (match(rest, /\/\*|\*\//)) {
          depth += substr(rest, RSTART, RLENGTH) == "/*" ? 1 : -1
          invalid = invalid || depth < 0
          rest = substr(rest, RSTART + RLENGTH)
        }
      }
      !depth && previous == "\\connect template1" && $0 == grant { granted = 1 }
      { previous = depth ? "" : $0 }
      END { exit (invalid || depth || !granted) }
    '; then
      printf '%s\n' "startup SQL did not grant usage on schema pg_toast in template1" >&2
      exit 1
    fi
    : > "$FIXTURE_DIR/granted" ;;
esac
`)
	r.fake(t, "pg_isready", `
count ready
if [ "$attempt" -le "$PROBE_FAILURES" ]; then
  if [ -n "$PROBE_DIAGNOSTIC" ] && { [ -z "$PROBE_DIAGNOSTIC_AT" ] || [ "$attempt" -eq "$PROBE_DIAGNOSTIC_AT" ]; }; then
    printf "%s$PROBE_END" "$PROBE_DIAGNOSTIC" >> "$FIXTURE_LOG"
  fi
  exit 2
fi
`)
	r.fake(t, "stat", `
if [ "$#" -ne 4 ] || [ "$1" != -c ] || [ "$2" != %s ] || [ "$3" != -- ] || [ "$4" != "$FIXTURE_LOG" ]; then
  PATH="${REAL_STAT%/*}" exec stat "$@"
fi
size=$("$REAL_STAT" "$@") || exit
count stat
if [ "$attempt" -eq 1 ] && [ -n "$STAT_FIRST_LESS" ]; then size=$((size - STAT_FIRST_LESS)); fi
printf '%s\n' "$size"
if [ "$attempt" -eq 2 ] && [ -n "$STAT_SECOND_APPENDS" ]; then printf '%s\n' "$STAT_SECOND_APPENDS" >> "$FIXTURE_LOG"; fi
`)
	r.fake(t, "pg_ctl", `
for operation do :; done
[ "$operation" = start ] || exit 0
count start
printf '%s\n' "$$" >> "$FIXTURE_DIR/start.pids"
if [ "$attempt" -le "$START_FAILURES" ]; then
  if [ "$START_STREAM" = stdout ]; then printf '%s\n' "$START_DIAGNOSTIC"; else printf '%s\n' "$START_DIAGNOSTIC" >&2; fi
  exit "$START_STATUS"
fi
`)
	r.fake(t, "sleep", `
for seconds do :; done
count sleep
printf '%s\n' "$seconds" >> "$FIXTURE_DIR/sleep.seconds"
`)
	return r
}

func (r scriptPGFixture) fake(t *testing.T, name, body string) {
	t.Helper()
	const prologue = `#!/bin/sh
set -eu
count() {
  file=$FIXTURE_DIR/$1.attempts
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
	user, database := scriptPGDSNNames(t)
	if directGrant {
		source, err := os.ReadFile(r.script)
		if err != nil {
			t.Fatal(err)
		}
		definitions, _, found := strings.Cut(string(source), "\ncase ${1:-} in\n")
		if !found {
			t.Fatalf("%s has no command dispatcher", r.script)
		}
		cmd = exec.CommandContext(ctx, "sh", "-c", definitions+`
need_dsn
super -d template1 -c "grant usage on schema pg_toast to $user"
`)
	}
	cmd.WaitDelay = procgroup.WaitDelayNow()
	realStat, err := exec.LookPath("stat")
	if err != nil {
		t.Fatal(err)
	}
	cmd.Env = mergeEnv(os.Environ(), append([]string{
		"PATH=" + r.bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"PGBIN=" + r.bin, TestPGVariable + "=" + TestPGDSN, testPGDirVariable + "=" + r.dir, testPGLogVariable + "=" + r.log,
		"FIXTURE_DIR=" + r.dir, "FIXTURE_LOG=" + r.log,
		"SERVING_SQL=select pg_catalog.has_parameter_privilege('deadlock_timeout', 'SET')",
		"GRANT_SQL=grant usage on schema pg_toast to " + user,
		"ROLE_EXISTS_SQL=select 1 from pg_roles where rolname = '" + user + "'",
		"DATABASE_EXISTS_SQL=select 1 from pg_database where datname = '" + database + "'",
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

const (
	scriptPGLastAllowed   = -1
	scriptPGEveryOne      = -2
	scriptPGContractTries = 3
)

var formatVerb = regexp.MustCompile(`%[-+ #0-9.*]*[a-zA-Z]`)

func longestLiteral(format string) string {
	longest := ""
	for _, part := range formatVerb.Split(format, -1) {
		if len(part) > len(longest) {
			longest = part
		}
	}
	return longest
}

func scriptPGMarker(t *testing.T, name string) string {
	t.Helper()
	return longestLiteral(scriptPGDeclared(t, name))
}

func assertScriptPGRetries(t *testing.T, log, format string, n int, line func(attempt int) string) {
	t.Helper()
	if got := strings.Count(log, scriptPGMarker(t, format)); got != n {
		t.Errorf("%d retry lines of %s, want %d in:\n%s", got, format, n, log)
	}
	for i := 2; i <= n+1; i++ {
		if want := line(i); !strings.Contains(log, want) {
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
		{"closed_twice", scriptPGClosedWhole, scriptPGLastAllowed, 2, 0, 0},
		{"closed_every_time", scriptPGClosedWhole, scriptPGEveryOne, 2, 2, 0},
		{"exit_one", scriptPGClosed, 1, 1, 1, 1},
		{"socket_missing", "psql: error: connection to server on socket failed: No such file or directory", 1, 2, 2, 1},
		{"refused", "psql: error: connection to server on socket failed: Connection refused", 1, 2, 2, 1},
		{"diagnostic_on_second_line", "psql: error: other failure\n" + scriptPGClosed, 1, 2, 2, 1},
		{"closed_after_connect", "server closed the connection unexpectedly", 1, 2, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newScriptPGFixture(t)
			limit := scriptPGLimit(t, "psql_tries")
			failures, tries := tc.failures, tc.tries
			switch tc.failures {
			case scriptPGLastAllowed:
				failures, tries = limit-1, limit
			case scriptPGEveryOne:
				failures, tries = scriptPGContractTries+2, scriptPGContractTries
			}
			out, code := r.run(t, true, "", "TARGET=grant", "DIAGNOSTIC="+tc.diagnostic,
				fmt.Sprintf("STATUS=%d", tc.code), fmt.Sprintf("FAILURES=%d", failures))
			if code != tc.exit {
				t.Errorf("grant exit %d, want %d:\n%s", code, tc.exit, out)
			}
			r.attempts(t, "grant", tries)
			assertScriptPGRetries(t, out, "psql_retry_format", tries-1, func(attempt int) string {
				return scriptPGSays(t, "psql_retry_format", testPGProgram, r.log, attempt, limit)
			})
			if got, want := strings.Count(out, tc.diagnostic+"\n"), min(tries, failures); got != want {
				t.Errorf("stderr held %d copies of the diagnostic, want %d:\n%s", got, want, out)
			}
			gaveUp := scriptPGSays(t, "psql_gave_up_format", testPGProgram, limit)
			if got, want := strings.Contains(out, gaveUp), tc.failures == scriptPGEveryOne; got != want {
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
	serving := fmt.Sprintf("%s: serving %s from %s\n", testPGProgram, TestPGDSN, r.data)
	if code != 0 || !strings.Contains(out, serving) {
		t.Errorf("ensure exit %d:\n%s\nserver log:\n%s", code, out, log)
	}
	r.attempts(t, "grant", 2)
	r.attempts(t, "sleep", 0)
	assertScriptPGRetries(t, log, "psql_retry_format", 1, func(attempt int) string {
		return scriptPGSays(t, "psql_retry_format", testPGProgram, r.log, attempt, scriptPGLimit(t, "psql_tries"))
	})
	if got := strings.Count(log, scriptPGClosedWhole+"\n"); got != 1 || strings.Contains(out, scriptPGClosed) {
		t.Errorf("the grant's whole stderr must reach the server log alone, once for its one refused attempt; the log held %d copies of it:\n%s\nserver log:\n%s", got, out, log)
	}
}

func TestTheTestDatabaseScriptChecksServingAgainBeforeStarting(t *testing.T) {
	t.Parallel()
	r := newScriptPGFixture(t)
	out, code := r.run(t, false, "ensure", "TARGET=serving", "DIAGNOSTIC="+scriptPGClosedWhole, "STATUS=2", "FAILURES=1")
	if code != 0 || !strings.Contains(out, testPGProgram+": a server already serves ") {
		t.Errorf("ensure exit %d:\n%s", code, out)
	}
	r.attempts(t, "serving", 2)
	r.attempts(t, "ready", 0)
	r.attempts(t, "start", 0)
	r.attempts(t, "sleep", 0)
	for _, line := range strings.Split(scriptPGClosedWhole, "\n") {
		if strings.Contains(out, line) {
			t.Errorf("serving's caller sent stderr to /dev/null, so no line of the diagnostic reaches the output; %q did:\n%s", line, out)
		}
	}
}

func TestTheTestDatabaseScriptRunsEachStepOnceWhenMktempFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		env    []string
		exit   int
		grants int
	}{
		{"healthy_server", nil, 0, 0},
		{"grant_connection_closed_once", []string{"TARGET=grant", "DIAGNOSTIC=" + scriptPGClosedWhole, "STATUS=2", "FAILURES=1"}, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newScriptPGFixture(t)
			notDir := filepath.Join(r.dir, "not-a-directory")
			if err := os.WriteFile(notDir, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			out, code := r.run(t, false, "ensure", append([]string{"TMPDIR=" + notDir, "PROBE_FAILURES=1"}, tc.env...)...)
			serving := fmt.Sprintf("%s: serving %s from %s\n", testPGProgram, TestPGDSN, r.data)
			if code != tc.exit || strings.Contains(out, serving) != (tc.exit == 0) || strings.Contains(out, "mktemp: ") {
				t.Errorf("ensure with a TMPDIR that is no directory exited %d, want %d, with the serving line only on success and no word from mktemp:\n%s", code, tc.exit, out)
			}
			r.attempts(t, "start", 1)
			r.attempts(t, "grant", tc.grants)
			if strings.Contains(out, scriptPGMarker(t, "psql_retry_format")) {
				t.Errorf("a step whose standard error mktemp could not hold was tried again:\n%s", out)
			}
		})
	}
}

func TestTheTestDatabaseScriptRetriesAProbeOnlyForANewRefusal(t *testing.T) {
	t.Parallel()
	fragment := strings.TrimPrefix(scriptPGFATAL, "2026-01-01 00:00:00 ") + "\n"
	filler := strings.Repeat("an unrelated line that fills the log\n", 1800)
	for _, tc := range []struct {
		name, added, earlier   string
		tries, starts, retries int
		env                    []string
	}{
		{"no_refusal", "", "", 1, 1, 0, nil},
		{"new_refusal", scriptPGFATAL, "", 2, 0, 1, nil},
		{"new_refusal_after_earlier_lines", scriptPGFATAL, "an earlier line\n", 2, 0, 1, nil},
		{"refusal_on_every_attempt", scriptPGFATAL, "", scriptPGEveryOne, 1, 0, []string{"PROBE_FAILURES=10"}},
		{"refusal_with_an_empty_pid", strings.Replace(scriptPGFATAL, "[42]", "[]", 1), "", 1, 1, 0, nil},
		{"another_new_line", "2026-01-01 00:00:00 [77] LOG:  connection received: host=[local]", "", 1, 1, 0, nil},
		{"another_new_fatal", "2026-01-01 00:00:00 [77] FATAL:  the database system is starting up", "", 1, 1, 0, nil},
		{"refusal_without_its_newline", scriptPGFATAL, "", 1, 1, 0, []string{"PROBE_END="}},
		{"old_refusal", "", scriptPGFATAL + "\n", 1, 1, 0, nil},
		{"old_refusal_and_a_new_line", "an unrelated line", scriptPGFATAL + "\n", 1, 1, 0, nil},
		{"refusal_with_more_after_it", scriptPGFATAL + " and more", "", 1, 1, 0, nil},
		{"refusal_written_after_the_probe", "an unrelated line", "", 1, 1, 0, []string{"STAT_SECOND_APPENDS=" + scriptPGFATAL}},
		{"tail_of_a_line_begun_before_the_probe", "an unrelated line", scriptPGFATAL + "\n", 1, 1, 0, []string{fmt.Sprintf("STAT_FIRST_LESS=%d", len(fragment))}},
		{"refusal_in_the_last_64_KiB_of_a_longer_growth", filler + scriptPGFATAL, "", 2, 0, 1, nil},
		{"refusal_before_the_last_64_KiB", scriptPGFATAL + "\n" + filler + "an unrelated line", "", 1, 1, 0, nil},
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
			limit := scriptPGLimit(t, "probe_tries")
			tries, retries := tc.tries, tc.retries
			if tc.tries == scriptPGEveryOne {
				tries, retries = scriptPGContractTries, scriptPGContractTries-1
			}
			r.attempts(t, "ready", tries)
			r.attempts(t, "start", tc.starts)
			assertScriptPGRetries(t, out, "probe_retry_format", retries, func(attempt int) string {
				return scriptPGSays(t, "probe_retry_format", testPGProgram, r.log, attempt, limit)
			})
		})
	}
}

// A server whose postmaster.pid is still there is asked once more through answering, the probe's
// other caller, after listening's own probe: a new refusal there runs pg_isready again, no more
// often than the script allows, and an answer keeps the file.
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
		{"refused_every_time", []string{"PROBE_FAILURES=10"}, scriptPGEveryOne, 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newScriptPGFixture(t)
			pidFile := filepath.Join(r.data, "postmaster.pid")
			if err := os.WriteFile(pidFile, []byte("1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			out, code := r.run(t, false, "start-locked", append([]string{"PROBE_DIAGNOSTIC=" + scriptPGFATAL}, tc.env...)...)
			if code != 0 {
				t.Errorf("start-locked exit %d:\n%s", code, out)
			}
			limit := scriptPGLimit(t, "probe_tries")
			ready, retries, lastRetries := tc.ready, tc.retries, tc.lastRetries
			if tc.ready == scriptPGEveryOne {
				ready, retries, lastRetries = 2*scriptPGContractTries, 2*(scriptPGContractTries-1), 2
			}
			r.attempts(t, "ready", ready)
			r.attempts(t, "start", 1)
			if got := strings.Count(out, scriptPGMarker(t, "probe_retry_format")); got != retries {
				t.Errorf("%d retry lines, want %d:\n%s", got, retries, out)
			}
			last := scriptPGSays(t, "probe_retry_format", testPGProgram, r.log, limit, limit)
			if got := strings.Count(out, last); got != lastRetries {
				t.Errorf("%d retry lines name the last attempt, want %d:\n%s", got, lastRetries, out)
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
		{"refused_every_time", scriptPGCtl, scriptPGEveryOne, 0, 0, 1, nil},
		{"other_failure", "pg_ctl: could not start server", 1, 1, 0, 1, nil},
		{"quoted_refusal", "detail: \"" + scriptPGCtl + "\"", 1, 1, 0, 1, nil},
		{"refusal_line_from_a_start_that_succeeded", scriptPGCtl, 1, 1, 0, 0, []string{"START_STATUS=0"}},
		{"refusal_line_on_standard_output", scriptPGCtl, 1, 1, 0, 1, []string{"START_STREAM=stdout"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newScriptPGFixture(t)
			limit := scriptPGLimit(t, "start_tries")
			failures, tries, retries := tc.failures, tc.tries, tc.retries
			if tc.failures == scriptPGEveryOne {
				failures, tries, retries = scriptPGContractTries+2, scriptPGContractTries, scriptPGContractTries-1
			}
			out, code := r.run(t, false, "start-locked", append([]string{"PROBE_FAILURES=1",
				fmt.Sprintf("START_FAILURES=%d", failures), "START_DIAGNOSTIC=" + tc.diagnostic}, tc.env...)...)
			failed := "pg_ctl start failed; " + r.log + " holds its output"
			if code != tc.exit || strings.Contains(out, failed) != (tc.exit != 0) {
				t.Errorf("start-locked exit %d, want %d:\n%s", code, tc.exit, out)
			}
			r.attempts(t, "start", tries)
			log := r.serverLog(t)
			assertScriptPGRetries(t, log, "start_retry_format", retries, func(attempt int) string {
				return scriptPGSays(t, "start_retry_format", testPGProgram, attempt, limit)
			})
			if got, want := strings.Count(log, tc.diagnostic+"\n"), min(failures, tries); got != want {
				t.Errorf("log held %d copies of pg_ctl's stderr, want %d:\n%s", got, want, log)
			}
		})
	}
}

func TestTheTestDatabaseScriptKeepsPgCtlTimingAndItsWriteFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		blocked    bool
		refused    int
		unrecorded bool
	}{
		{"records_timing", false, 0, false}, {"records_timing_after_a_refused_start", false, 1, false},
		{"cannot_write_timing", true, 0, false}, {"cannot_record_the_timing_failure", true, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newScriptPGFixture(t)
			outputs := t.TempDir()
			timing := filepath.Join(outputs, "services-start.jsonl")
			if tc.blocked {
				if err := os.Mkdir(timing, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			failure := filepath.Join(r.dir, ".process-timing-error")
			if tc.unrecorded {
				if err := os.MkdirAll(failure, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			out, code := r.run(t, false, "start-locked", "TEST_UNDECLARED_OUTPUTS_DIR="+outputs, "PROBE_FAILURES=1",
				fmt.Sprintf("START_FAILURES=%d", tc.refused), "START_DIAGNOSTIC="+scriptPGCtl)
			if tc.unrecorded {
				if code == 0 {
					t.Errorf("start-locked exit 0 when neither the timing nor its failure could be written:\n%s", out)
				}
				r.attempts(t, "start", 1)
				if log := r.serverLog(t); !strings.Contains(log, "recording a timing failure in "+failure+" failed") {
					t.Errorf("the server log does not hold the pg_ctl start's own failure to record its timing failure in %s:\n%s", failure, log)
				}
				return
			}
			if code != 0 {
				t.Errorf("start-locked exit %d:\n%s", code, out)
			}
			r.attempts(t, "start", tc.refused+1)
			if tc.blocked {
				if log := r.serverLog(t); !strings.Contains(log, "cannot append pg_ctl startup command") || !strings.Contains(log, timing) {
					t.Errorf("no timing failure in server log:\n%s", log)
				}
				return
			}
			b, err := os.ReadFile(timing)
			if err != nil {
				t.Fatal(err)
			}
			pids, err := os.ReadFile(filepath.Join(r.dir, "start.pids"))
			if err != nil {
				t.Fatal(err)
			}
			started := strings.Fields(string(pids))
			if len(started) != tc.refused+1 {
				t.Fatalf("pg_ctl recorded the PIDs %q, want %d", pids, tc.refused+1)
			}
			pid, err := strconv.Atoi(started[len(started)-1])
			if err != nil {
				t.Fatalf("the PID the last pg_ctl recorded, %q: %v", pids, err)
			}
			seen := map[string]int{}
			for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
				part, named, err := scriptPGTimingRecord(line)
				if err != nil {
					t.Fatalf("a timing record of %s: %v: %s", timing, err, line)
				}
				seen[part]++
				if named != strconv.Itoa(pid) {
					t.Errorf("the %s record names PID %s, want %d, the pg_ctl that started the server:\n%s", part, named, pid, b)
				}
			}
			if len(seen) != 2 || seen["process-start"] != 1 || seen["process-ready"] != 1 {
				t.Errorf("the timing records name the phases %v, want process-start and process-ready once each:\n%s", seen, b)
			}
		})
	}
}

var scriptPGTimingPID = regexp.MustCompile(`^[1-9][0-9]*$`)

func scriptPGTimingRecord(line string) (part, pid string, err error) {
	dec := json.NewDecoder(strings.NewReader(line))
	dec.UseNumber()
	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		return "", "", fmt.Errorf("want one JSON object, read %v (%v)", open, err)
	}
	seen := map[string]bool{}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return "", "", err
		}
		key, _ := token.(string)
		if seen[key] {
			return "", "", fmt.Errorf("the key %q appears twice", key)
		}
		seen[key] = true
		value, err := dec.Token()
		if err != nil {
			return "", "", err
		}
		switch key {
		case "service":
			if value != "postgres" {
				return "", "", fmt.Errorf("service is %v, want the string postgres", value)
			}
		case "part":
			if part, _ = value.(string); part == "" {
				return "", "", fmt.Errorf("part is %v, want a phase's name", value)
			}
		case "seconds":
			number, _ := value.(json.Number)
			seconds, err := number.Float64()
			if err != nil || seconds < 0 || math.IsInf(seconds, 0) || math.IsNaN(seconds) {
				return "", "", fmt.Errorf("seconds is %v, want a number of 0 or more", value)
			}
		case "pid":
			number, isNumber := value.(json.Number)
			if !isNumber || !scriptPGTimingPID.MatchString(number.String()) {
				return "", "", fmt.Errorf("pid is %#v, want a bare positive integer", value)
			}
			pid = number.String()
		default:
			return "", "", fmt.Errorf("the key %q is none of service, part, seconds and pid", key)
		}
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return "", "", fmt.Errorf("the object does not end: %v (%v)", end, err)
	}
	if extra, err := dec.Token(); err != io.EOF {
		return "", "", fmt.Errorf("more follows the object: %v (%v)", extra, err)
	}
	for _, key := range []string{"service", "part", "seconds", "pid"} {
		if !seen[key] {
			return "", "", fmt.Errorf("the key %q is missing", key)
		}
	}
	return part, pid, nil
}
