package launcher

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	pgDiskSize  = 20 << 30
	pgDiskUnder = 512 << 20
)

const pgDiskInitName = "data.init"

const pgDiskBrokenName = "data.broken"

const pgDiskWait = testPGResetBound

type pgDiskRig struct {
	cfg       Config
	dir       string
	dsn       string
	port      int
	superuser string
	bin       string
	link      string
	log       *lockedBuffer
	psqlPath  string
}

func newPGDiskRig(t *testing.T) *pgDiskRig {
	t.Helper()
	r := newStoppedPGDiskRig(t)
	r.unpackCluster(t, r.dir)
	r.start(t, 5432)
	return r
}

func newStoppedPGDiskRig(t *testing.T) *pgDiskRig {
	t.Helper()
	return newStoppedPGDiskRigWithRolesDir(t, "roles")
}

func newStoppedPGDiskRigWithRolesDir(t *testing.T, rolesDir string) *pgDiskRig {
	t.Helper()
	link := filepath.Join(t.TempDir(), testPGProgram)
	if err := os.Symlink(pgDiskScript(t), link); err != nil {
		t.Fatal(err)
	}
	env := requirePGDisk(t, link)
	superuser, err := exec.Command("id", "-un").Output()
	if err != nil {
		t.Fatalf("id -un: %v", err)
	}
	root := testtmp.Dir(t, filepath.Join(rolesDir, TestPGDirName, "sockets", ".s.PGSQL.65535.lock"))
	r := &pgDiskRig{
		cfg:       Config{RolesDir: filepath.Join(root, rolesDir), TestPostgres: true, TestPostgresDisk: true},
		superuser: strings.TrimSpace(string(superuser)),
		bin:       pgDiskServerBin(t),
		link:      link,
		log:       &lockedBuffer{},
	}
	r.dir = testPGDir(r.cfg.RolesDir)
	r.cfg.testPG = testPGConfig{program: link, env: env}
	t.Cleanup(func() { r.stop(t) })
	if err := makeTestPGLog(r.cfg.RolesDir); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *pgDiskRig) start(t *testing.T, port int) {
	t.Helper()
	r.port = port
	r.dsn = r.databaseDSN("legion_test")
	r.cfg.testPG.dsn = r.dsn
	if err := r.ensure(); err != nil {
		t.Fatalf("the first ensure: %v\n%s", err, r.log)
	}
}

func (r *pgDiskRig) ensure() error {
	return runTestPG(context.Background(), r.cfg, r.roleLog(), &pidGuard{}, ensureRun(r.cfg))
}

func (r *pgDiskRig) serverLog(t *testing.T) string {
	t.Helper()
	held, err := os.ReadFile(testPGLog(r.cfg.RolesDir))
	if err != nil {
		t.Fatal(err)
	}
	return string(held)
}

const pgDiskClusterVariable = "LEGION_TEST_TESTPG_CLUSTER"

func (r *pgDiskRig) unpackCluster(t *testing.T, dir string) {
	t.Helper()
	runfiles := os.Getenv("TEST_SRCDIR")
	if runfiles == "" {
		return
	}
	cluster := filepath.Join(runfiles, os.Getenv(pgDiskClusterVariable))
	if out, err := exec.Command("tar", "--no-same-owner", "-C", dir, "-xf", cluster).CombinedOutput(); err != nil {
		t.Fatalf("unpack the cluster Bazel built, %s (%s): %v: %s", cluster, pgDiskClusterVariable, err, out)
	}
	admit := exec.Command(filepath.Join(r.bin, "postgres"), "--single", "-D", filepath.Join(dir, "data"),
		"-c", "exit_on_error=on", "-c", "fsync=off", "-c", "dynamic_shared_memory_type=mmap", "postgres")
	admit.Env = mergeEnv(os.Environ(), r.cfg.testPG.env)
	admit.Stdin = strings.NewReader(fmt.Sprintf(`do $$begin if not exists (select from pg_roles where rolname = '%[1]s') then create role "%[1]s" superuser login; end if; end$$
alter database template1 refresh collation version
alter database postgres refresh collation version
alter database legion_test refresh collation version
`, r.superuser))
	if out, err := admit.CombinedOutput(); err != nil {
		t.Fatalf("fit the cluster Bazel built to this machine, its user %s and its C library: %v: %s", r.superuser, err, out)
	}
}

func copyPGDiskCluster(t *testing.T, cluster, dir string) {
	t.Helper()
	left, err := os.ReadDir(cluster)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) == 0 {
		return
	}
	args := []string{"-a"}
	for _, entry := range left {
		args = append(args, filepath.Join(cluster, entry.Name()))
	}
	if out, err := exec.Command("cp", append(args, dir)...).CombinedOutput(); err != nil {
		t.Fatalf("copy the cluster in %s to %s: %v: %s", cluster, dir, err, out)
	}
}

const pgDiskInitdbRefuses = "the stand-in initdb refuses"

func (r *pgDiskRig) initdbTakes(t *testing.T, cluster string) {
	t.Helper()
	data := filepath.Join(cluster, "data")
	if !pgDiskExists(t, data) {
		return
	}
	const initdb = `#!/bin/sh
[ "$*" = "$TESTPG_INITDB_ARGUMENTS" ] || {
	printf '%s\n' "` + pgDiskInitdbRefuses + ` [$*], want [$TESTPG_INITDB_ARGUMENTS]"
	exit 1
}
exec mv -- "$TESTPG_INITDB_CLUSTER" "$2"
`
	r.cfg.testPG.env = append(r.cfg.testPG.env, "PGBIN="+r.binWithInitdb(t, initdb),
		"TESTPG_INITDB_CLUSTER="+data,
		"TESTPG_INITDB_ARGUMENTS=--pgdata "+filepath.Join(r.dir, pgDiskInitName)+" --username "+r.superuser+
			" --auth-local=trust --auth-host=trust --encoding=UTF8 --locale-provider=libc --locale=en_US.UTF-8 --no-sync")
}

func requirePGDisk(t *testing.T, script string) []string {
	t.Helper()
	return requirePGDiskBy(t.Context(), t, script)
}

func requirePGDiskBy(ctx context.Context, t *testing.T, script string) []string {
	t.Helper()
	env := []string{}
	if os.Getenv("TEST_SRCDIR") != "" {
		bin := os.Getenv("PGBIN")
		if bin == "" {
			t.Fatal("the Bazel PostgreSQL server tool did not set PGBIN")
		}
		locale, err := filepath.Abs(filepath.Join("testdata", "testpg-locale"))
		if err != nil {
			t.Fatal(err)
		}
		env = append(env, "LOCPATH="+filepath.Join(bin, "..", "share", "locale"), "TZ=UTC",
			"PATH="+locale+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	var missing []string
	for _, program := range []string{"psql", "pg_isready", "flock"} {
		if _, err := exec.LookPath(program); err != nil {
			missing = append(missing, program)
		}
	}
	if len(missing) > 0 {
		skipOutsideCI(t, "TestPGDisk needs %s on PATH, for the real %s", strings.Join(missing, ", "), testPGProgram)
	}
	var said strings.Builder
	check, _, err := procgroup.StartFresh(func() *exec.Cmd {
		check := exec.CommandContext(ctx, script, "check")
		procgroup.Configure(check)
		check.Env = mergeEnv(os.Environ(), env)
		check.Stdout, check.Stderr = &said, &said
		return check
	}, procgroup.NoReaper, func(err error) {
		t.Logf("%s check: %v", testPGProgram, err)
	})
	if err == nil {
		err = check.Wait()
	}
	if err != nil {
		if ctx.Err() != nil {
			t.Fatalf("%s check did not finish within the case's deadline: %v: %s", testPGProgram, err, said.String())
		}
		skipOutsideCI(t, "TestPGDisk needs a PostgreSQL server under /usr/lib/postgresql/*/bin (or PGBIN) with pgvector and pg_textsearch: %s check: %v: %s",
			testPGProgram, err, strings.Join(strings.Fields(said.String()), " "))
	}
	return env
}

func pgDiskScriptPath() string {
	script, err := filepath.Abs(filepath.Join("..", "..", "docker", testPGProgram))
	if err != nil {
		return testPGProgram
	}
	return script
}

func pgDiskScript(t *testing.T) string {
	t.Helper()
	script := pgDiskScriptPath()
	if _, err := os.Stat(script); err != nil {
		t.Fatalf("the worker image's %s: %v", testPGProgram, err)
	}
	return script
}

func pgDiskServerBin(t *testing.T) string {
	t.Helper()
	if bin := os.Getenv("PGBIN"); bin != "" {
		return bin
	}
	dirs, _ := filepath.Glob("/usr/lib/postgresql/*/bin")
	newest, major := "", -1
	for _, dir := range dirs {
		version, err := strconv.Atoi(filepath.Base(filepath.Dir(dir)))
		if err != nil {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "postgres")); err == nil && version > major {
			newest, major = dir, version
		}
	}
	if newest == "" {
		t.Fatal("legion-testpg check passed, yet no /usr/lib/postgresql/*/bin holds a postgres")
	}
	return newest
}

func (r *pgDiskRig) stop(t *testing.T) {
	for _, data := range []string{r.data(), filepath.Join(r.dir, testPGSetAsideName)} {
		if _, err := os.Stat(filepath.Join(data, "postmaster.pid")); err != nil {
			continue
		}
		out, err := exec.Command(filepath.Join(r.bin, "pg_ctl"), "--pgdata", data, "--mode", "immediate", "--wait", "--timeout", "60", "stop").CombinedOutput()
		if err != nil {
			t.Logf("stopping the test's own server in %s: %v: %s", data, err, out)
		}
	}
}

func (r *pgDiskRig) roleLog() *roleLog { return &roleLog{stdout: r.log, stderr: r.log} }

func pgDiskSpace(free uint64) func(string) (uint64, uint64, error) {
	return func(string) (uint64, uint64, error) { return free, pgDiskSize, nil }
}

func (r *pgDiskRig) check(free uint64) { r.checkUntil(context.Background(), free) }

func (r *pgDiskRig) checkUntil(ctx context.Context, free uint64) {
	cfg := r.cfg
	cfg.testPG.space = pgDiskSpace(free)
	checkTestPGDisk(ctx, cfg, r.roleLog(), &pidGuard{})
}

func (r *pgDiskRig) checkInBackground(t *testing.T, free uint64) <-chan struct{} {
	ctx, cancel := context.WithCancel(context.Background())
	checked := make(chan struct{})
	go func() {
		defer close(checked)
		r.checkUntil(ctx, free)
	}()
	t.Cleanup(func() { cancel(); testwait.Receive(t, "the disk check to return", checked) })
	return checked
}

func (r *pgDiskRig) script(t *testing.T, command string) {
	t.Helper()
	if err := runTestPG(context.Background(), r.cfg, r.roleLog(), &pidGuard{}, testPGRun{command: command, bound: testPGBound}); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
}

func (r *pgDiskRig) psql(sql string, connection ...string) (string, error) {
	args := append([]string{"-X", "-w", "-tAq"}, connection...)
	var out, stderr strings.Builder
	err := runPGDiskPSQL(context.Background(), cmp.Or(r.psqlPath, "psql"), &out, io.MultiWriter(r.log, &stderr), append(args, "-c", sql)...)
	if err != nil {
		return "", fmt.Errorf("psql %s -c %q: %w: %s%s", strings.Join(connection, " "), sql, err, out.String(), strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

var pgDiskClosedConnection = regexp.MustCompile(`^psql: error: connection to server .* failed: server closed the connection unexpectedly$`)

var pgDiskPSQLAttempts = sync.OnceValues(func() (int, error) {
	return scriptPGDeclaredLimit(pgDiskScriptPath(), "psql_tries")
})

const pgDiskPSQLRetryFormat = "test database rig: %s, trying a fresh connection, %d of %d\n"

func runPGDiskPSQL(ctx context.Context, program string, stdout, stderr io.Writer, args ...string) error {
	attempts, err := pgDiskPSQLAttempts()
	if err != nil {
		return err
	}
	for attempt := 1; ; attempt++ {
		var said strings.Builder
		cmd := exec.CommandContext(ctx, program, args...)
		cmd.Env = append(os.Environ(), "PGCONNECT_TIMEOUT=10")
		cmd.Stdout, cmd.Stderr = stdout, &said
		err := cmd.Run()
		_, _ = io.WriteString(stderr, said.String())
		first, _, _ := strings.Cut(said.String(), "\n")
		var exit *exec.ExitError
		if attempt == attempts || !errors.As(err, &exit) || exit.ExitCode() != 2 || !pgDiskClosedConnection.MatchString(first) {
			return err
		}
		_, _ = fmt.Fprintf(stderr, pgDiskPSQLRetryFormat, first, attempt+1, attempts)
	}
}

func TestPGDiskPSQLRetriesOnlyAClosedInitialConnection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, stderr          string
		failures, exit, tries int
	}{
		{"closed_once", scriptPGClosed, 1, 2, 2},
		{"closed_with_more_lines_once", scriptPGClosed + "\n\tThis probably means the server terminated abnormally\n\tbefore or while processing the request.", 1, 2, 2},
		{"closed_every_time", scriptPGClosed, scriptPGEveryOne, 2, 0},
		{"other_first_line", "another failure\n" + scriptPGClosed, 1, 2, 1},
		{"exit_one", scriptPGClosed, 1, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts, err := pgDiskPSQLAttempts()
			if err != nil {
				t.Fatal(err)
			}
			failures, tries := tc.failures, tc.tries
			if tc.failures == scriptPGEveryOne {
				failures, tries = scriptPGContractTries+2, scriptPGContractTries
			}
			dir := t.TempDir()
			calls := filepath.Join(dir, "calls")
			program := filepath.Join(dir, "psql")
			script := `#!/bin/sh
set -eu
printf 'called\n' >> "$1"
if [ "$(wc -l < "$1")" -le "$2" ]; then
  printf '%s\n' "$3" >&2
  exit "$4"
fi
printf 'answer\n'
printf 'notice\n' >&2
`
			if err := testexec.WriteFile(program, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr strings.Builder
			err = runPGDiskPSQL(t.Context(), program, &stdout, &stderr,
				calls, strconv.Itoa(failures), tc.stderr, strconv.Itoa(tc.exit))
			written, readErr := os.ReadFile(calls)
			if count := strings.Count(string(written), "\n"); readErr != nil || count != tries {
				t.Errorf("psql calls = %d, %v, want %d", count, readErr, tries)
			}
			first, _, _ := strings.Cut(tc.stderr, "\n")
			var want strings.Builder
			for attempt := 1; attempt <= min(failures, tries); attempt++ {
				want.WriteString(tc.stderr + "\n")
				if attempt < tries {
					_, _ = fmt.Fprintf(&want, pgDiskPSQLRetryFormat, first, attempt+1, attempts)
				}
			}
			if tries > failures {
				want.WriteString("notice\n")
			}
			if stderr.String() != want.String() {
				t.Errorf("psql's standard error went out as %q, want each attempt's whole standard error in order, with one retry line after each attempt that runs again: %q", stderr.String(), want.String())
			}
			if tries > failures {
				if err != nil || stdout.String() != "answer\n" {
					t.Errorf("psql returned stdout %q and error %v, want the answer alone and no error", stdout.String(), err)
				}
				return
			}
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != tc.exit || stdout.Len() != 0 {
				t.Errorf("psql returned stdout %q and error %v, want no output and exit %d", stdout.String(), err, tc.exit)
			}
		})
	}
}

func (r *pgDiskRig) sockets() string { return filepath.Join(r.dir, "sockets") }

func (r *pgDiskRig) data() string { return filepath.Join(r.dir, "data") }

var pgDiskProbeAttempts = sync.OnceValue(func() int {
	limit, err := scriptPGDeclaredLimit(pgDiskScriptPath(), "probe_tries")
	if err != nil {
		panic(err.Error())
	}
	return limit
})

func (r *pgDiskRig) superuserSocket() []string {
	return []string{"-h", r.sockets(), "-p", strconv.Itoa(r.port), "-U", r.superuser, "-d", "postgres"}
}

// superuserSocketDSN names what superuserSocket names, for a connection of the test's own process.
func (r *pgDiskRig) superuserSocketDSN() string {
	return fmt.Sprintf("postgres://%s@/postgres?host=%s&port=%d", url.PathEscape(r.superuser), url.QueryEscape(filepath.Join(r.dir, "sockets")), r.port)
}

// connect opens a connection of the test's own process. The rig's setup and its own reads of the
// cluster go through it, since each is a statement and not what a case checks: a psql process per
// statement costs a process start, which on a loaded machine is most of a case's time. What a
// case checks of the DSN, that a client given it reaches the rig's server, stays with psql (made,
// answers, assertReset).
func (r *pgDiskRig) connect(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse %s: %v", dsn, err)
	}
	config.ConnectTimeout = 10 * time.Second
	conn, err := pgx.ConnectConfig(testwait.Context(t), config)
	if err != nil {
		t.Fatalf("connect to %s: %v\n%s", dsn, err, r.log)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// setup runs statements in order over one connection of the test's own process.
func (r *pgDiskRig) setup(t *testing.T, dsn string, statements ...string) {
	t.Helper()
	conn := r.connect(t, dsn)
	defer func() { _ = conn.Close(context.Background()) }()
	for _, sql := range statements {
		if _, err := conn.Exec(testwait.Context(t), sql); err != nil {
			t.Fatalf("%s over %s: %v\n%s", sql, dsn, err, r.log)
		}
	}
}

const madeSQL = `select coalesce(string_agg(datname, ' ' order by datname), '') from pg_database where datname like 'tpg\_%'`

func (r *pgDiskRig) makeDatabases(t *testing.T, names ...string) {
	t.Helper()
	statements := make([]string, 0, 2*len(names))
	for _, name := range names {
		statements = append(statements, "create database "+name+" strategy file_copy", testdb.WithoutJIT(name))
	}
	r.setup(t, r.dsn, statements...)
}

func (r *pgDiskRig) made(t *testing.T) []string {
	t.Helper()
	out, err := r.psql(madeSQL, r.dsn)
	if err != nil {
		t.Fatalf("the DSN does not answer: %v\n%s", err, r.log)
	}
	return strings.Fields(out)
}

func (r *pgDiskRig) answers(t *testing.T) {
	t.Helper()
	for _, sql := range []string{"create database tpg_after strategy file_copy", testdb.WithoutJIT("tpg_after"), "drop database tpg_after with (force)"} {
		if _, err := r.psql(sql, r.dsn); err != nil {
			t.Fatalf("the DSN does not serve a database: %v\n%s", err, r.log)
		}
	}
}

func (r *pgDiskRig) listening() bool {
	attempts := pgDiskProbeAttempts()
	for attempt := 1; ; attempt++ {
		err := exec.Command("pg_isready", "-q", "-h", r.sockets(), "-p", strconv.Itoa(r.port)).Run()
		var exit *exec.ExitError
		if attempt == attempts || !errors.As(err, &exit) || exit.ExitCode() != 2 {
			return err == nil
		}
		_, _ = fmt.Fprintf(r.log, "test database rig: pg_isready gave no response, trying again, %d of %d\n", attempt+1, attempts)
	}
}

func (r *pgDiskRig) resetLines() []string {
	var lines []string
	for _, line := range strings.Split(r.log.String(), "\n") {
		if rest, ok := strings.CutPrefix(line, testPGProgram+": "); ok && strings.HasPrefix(rest, testPGProgram+": reset") {
			lines = append(lines, rest)
		}
	}
	return lines
}

func pgDiskExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func (r *pgDiskRig) assertReset(t *testing.T) string {
	t.Helper()
	own := r.data()
	out, err := r.psql("select current_setting('data_directory'), ("+madeSQL+")", r.dsn)
	if err != nil {
		t.Fatalf("after the reset the DSN's login cannot read its server's data directory, want %s, and the databases made: %v\n%s", own, err, r.log)
	}
	serves, made, _ := strings.Cut(out, "|")
	if serves != own {
		t.Errorf("after the reset the DSN reaches the server of %s, want the rig's own %s", serves, own)
	}
	if made != "" {
		t.Errorf("after the reset the cluster still holds %s, want none of the databases made before it", made)
	}
	r.answers(t)
	for _, name := range []string{testPGSetAsideName, pgDiskBrokenName} {
		if aside := filepath.Join(r.dir, name); pgDiskExists(t, aside) {
			t.Errorf("after the reset %s is still there, want the old cluster deleted", aside)
		}
	}
	lines := r.resetLines()
	if len(lines) != 1 {
		t.Fatalf("the container's log holds %d reset lines, want one:\n%s", len(lines), r.log)
	}
	server := r.serverLog(t)
	if !strings.Contains(server, lines[0]+"\n") {
		t.Errorf("the server's log holds no line %q:\n%s", lines[0], server)
	}
	if !strings.Contains(lines[0], "reset of the cluster in "+own+":") {
		t.Errorf("the reset line %q does not name the rig's cluster in %s", lines[0], own)
	}
	if !strings.Contains(lines[0], "512.0 MiB free of 20.0 GiB") || !strings.Contains(lines[0], "floor of 2.0 GiB") {
		t.Errorf("the reset line %q does not give the disk's use, 512.0 MiB free of 20.0 GiB, and the 2.0 GiB floor", lines[0])
	}
	t.Logf("the reset's line: %s", lines[0])
	return lines[0]
}

func TestPGDiskUnderTheFloorResetsAServerThatAnswersAndNamesWhatItHeld(t *testing.T) {
	t.Parallel()
	r := newStoppedPGDiskRig(t)
	port, rival := pgDiskCompetitor(t, pgDiskScript(t), r.cfg.testPG.env, t.TempDir())
	r.start(t, port)
	apart := r.apartFrom(t, rival)
	apart(t)
	if uses, err := r.psql("select pg_has_role('pg_signal_backend', 'usage')", rival); err != nil || uses != "t" {
		t.Errorf("the login of the first ensure over TCP can use pg_signal_backend: %q (%v), want \"t\"", uses, err)
	}
	r.makeDatabases(t, "tpg_one", "tpg_two")
	r.check(pgDiskUnder)
	assertHeld(t, r.assertReset(t), "tpg_one", "tpg_two", "legion_test")
	apart(t)
}

func assertHeld(t *testing.T, line string, names ...string) {
	t.Helper()
	for _, name := range names {
		held := regexp.MustCompile(`\b` + name + ` \(owner legion_test, [0-9]+ (bytes|kB|MB|GB|TB)\)`)
		if !held.MatchString(line) {
			t.Errorf("the reset line %q does not name %s with its owner, legion_test, and its size", line, name)
		}
	}
}

const pgDiskNamed = 20

func (r *pgDiskRig) databaseDSN(name string) string {
	return fmt.Sprintf("postgres://legion_test@/%s?host=%s&port=%d", name, url.QueryEscape(r.sockets()), r.port)
}

const pgDiskListTimeoutVariable = "LEGION_TESTPG_LIST_TIMEOUT"

func TestPGDiskAResetWhoseListIsCutByItsTimeLimitStillResetsAndSaysTheListFailed(t *testing.T) {
	t.Parallel()
	r := newPGDiskRig(t)
	r.makeDatabases(t, "tpg_one", "tpg_two")
	psql, err := exec.LookPath("psql")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	delayed := filepath.Join(dir, "list-delayed")
	const script = `#!/bin/bash
set -eu
args=("$@")
last=$((${#args[@]} - 1))
if (( last > 0 )) && [[ ${args[last-1]} == -c && ${args[last]} == *'pg_database_size('* ]]; then
	: > "$TESTPG_DELAYED_LIST"
	args[last]="select pg_sleep(2); ${args[last]}"
fi
exec "$TESTPG_REAL_PSQL" "${args[@]}"
`
	if err := testexec.WriteFile(filepath.Join(dir, "psql"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("PATH")
	for _, entry := range r.cfg.testPG.env {
		if value, ok := strings.CutPrefix(entry, "PATH="); ok {
			path = value
		}
	}
	r.cfg.testPG.env = mergeEnv(r.cfg.testPG.env, []string{
		pgDiskListTimeoutVariable + "=1s",
		"PATH=" + dir + string(os.PathListSeparator) + path,
		"TESTPG_REAL_PSQL=" + psql,
		"TESTPG_DELAYED_LIST=" + delayed,
	})
	r.check(pgDiskUnder)
	if _, err := os.Stat(delayed); err != nil {
		t.Fatalf("the reset did not run the delayed database list: %v\n%s", err, r.log)
	}
	line := r.assertReset(t)
	if want := "; the server answered but the list of its databases failed, so it read none"; !strings.HasSuffix(line, want) {
		t.Errorf("the reset line %q, of a list its time limit cut, does not end %q", line, want)
	}
	if want := "canceling statement due to statement timeout"; !strings.Contains(r.log.String(), want) {
		t.Errorf("the container's log holds no %q, so the list failed by another cause than its time limit:\n%s", want, r.log)
	}
}

func TestPGDiskUnderTheFloorResetsAServerThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	r := newStoppedPGDiskRig(t)
	r.start(t, 5432)
	r.makeDatabases(t, "tpg_one", "tpg_two")
	r.script(t, "stop")
	if err := os.MkdirAll(filepath.Join(r.dir, pgDiskBrokenName, "base"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.check(pgDiskUnder)
	line := r.assertReset(t)
	if !strings.Contains(line, "read no databases") || strings.Contains(line, "tpg_one") {
		t.Errorf("the reset line %q, of a server that did not answer, does not say it read no databases", line)
	}
}

func TestPGDiskAtOrOverTheFloorChangesNothing(t *testing.T) {
	t.Parallel()
	r := newPGDiskRig(t)
	r.makeDatabases(t, "tpg_one", "tpg_two")
	want := []string{"tpg_one", "tpg_two"}
	kept := func(t *testing.T, made []string) {
		t.Helper()
		if !slices.Equal(made, want) {
			t.Errorf("after the check the cluster holds %v, want %v kept", made, want)
		}
		if lines := r.resetLines(); len(lines) != 0 {
			t.Errorf("over the floor the check reset the cluster: %q", lines)
		}
		if aside := filepath.Join(r.dir, testPGSetAsideName); pgDiskExists(t, aside) {
			t.Errorf("over the floor the check set the cluster aside at %s", aside)
		}
	}
	t.Run("up", func(t *testing.T) {
		r.check(testPGResetFloor)
		kept(t, r.made(t))
	})
	t.Run("down", func(t *testing.T) {
		r.script(t, "stop")
		r.check(pgDiskSize)
		kept(t, r.made(t))
	})
	t.Run("out of connections", func(t *testing.T) {
		r.setup(t, r.superuserSocketDSN(), "alter role legion_test connection limit 0")
		r.check(pgDiskSize)
		out, err := r.psql(madeSQL, r.superuserSocket()...)
		if err != nil {
			t.Fatal(err)
		}
		kept(t, strings.Fields(out))
		r.setup(t, r.superuserSocketDSN(), "alter role legion_test connection limit -1")
		kept(t, r.made(t))
	})
}

func TestPGDiskServingAsksTheBuiltInPrivilegeCheckBeforeOneOnTheLoginsSearchPath(t *testing.T) {
	t.Parallel()
	r := newPGDiskRig(t)
	inDatabase := append(r.superuserSocket()[:6:6], "-d", "legion_test")
	for _, sql := range []string{
		"create schema shadow authorization legion_test",
		"create function shadow.has_parameter_privilege(text, text) returns boolean language sql as 'select false'",
		"alter role legion_test set search_path = shadow, pg_catalog",
	} {
		if _, err := r.psql(sql, inDatabase...); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := r.psql("select has_parameter_privilege('deadlock_timeout', 'SET')", r.dsn); err != nil || got != "f" {
		t.Fatalf("the login's unqualified privilege check answered %q (%v), want \"f\" from shadow.has_parameter_privilege", got, err)
	}
	if got, err := r.psql("select pg_catalog.has_parameter_privilege('deadlock_timeout', 'SET')", r.dsn); err != nil || got != "t" {
		t.Fatalf("the built-in privilege check answered %q (%v), want \"t\"", got, err)
	}
	r.log.Reset()
	if err := r.ensure(); err != nil {
		t.Fatalf("ensure with shadow.has_parameter_privilege first on the login's search path: %v\n%s", err, r.log)
	}
	if out := r.log.String(); !strings.Contains(out, "a server already serves") {
		t.Errorf("ensure did not find the running server serving: %q, want a line holding \"a server already serves\"", out)
	}
}

func pgDiskHolder(t *testing.T, cmd *exec.Cmd) (release func()) {
	t.Helper()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_ = cmd.Wait()
		})
	}
}

func TestPGDiskAResetWaitsForTheStartLock(t *testing.T) {
	t.Parallel()
	r := newPGDiskRig(t)
	r.makeDatabases(t, "tpg_one", "tpg_two")
	lock := filepath.Join(r.dir, ".lock")
	release := pgDiskHolder(t, exec.Command("flock", "--close", lock, "sleep", "600"))
	defer release()
	testwait.Eventually(t, "the start lock to be held", func() bool {
		var exit *exec.ExitError
		err := exec.Command("flock", "--nonblock", "--conflict-exit-code", "99", lock, "true").Run()
		return errors.As(err, &exit) && exit.ExitCode() == 99
	})
	checked := r.checkInBackground(t, pgDiskUnder)
	var changed string
	if testwait.Holds(5*time.Second, 250*time.Millisecond, func() bool {
		select {
		case <-checked:
			changed = "the check returned"
			return true
		default:
		}
		out, err := r.psql(madeSQL, r.dsn)
		if err != nil {
			changed = err.Error()
			return true
		}
		if made := strings.Fields(out); !slices.Equal(made, []string{"tpg_one", "tpg_two"}) {
			changed = fmt.Sprintf("the cluster holds %v", made)
			return true
		}
		return false
	}) {
		t.Fatalf("while a start held the lock the reset went ahead: %s\n%s", changed, r.log)
	}
	release()
	select {
	case <-checked:
	case <-time.After(pgDiskWait):
		t.Fatalf("the reset had not finished %s after the lock was released\n%s", pgDiskWait, r.log)
	}
	r.assertReset(t)
}

func TestPGDiskAResetMovesNothingAProcessStillHolds(t *testing.T) {
	t.Parallel()
	newPGDiskRig(t).assertMovesNothingAProcessStillHolds(t, nil)
}

func TestPGDiskAResetMovesNothingAProcessStillHoldsWhenTheHolderScanDiesHalfWay(t *testing.T) {
	t.Parallel()
	r := newPGDiskRig(t)
	bin := t.TempDir()
	realStat, err := exec.LookPath("stat")
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(bin, "interrupted")
	const interrupt = `#!/bin/sh
set -eu
if [ "${1:-}" = --cached=always ] && [ ! -e "$LEGION_TEST_PG_INTERRUPTED_SCAN" ]; then
	for entry do
		[ "$entry" = "$LEGION_TEST_PG_HELD_CWD" ] || continue
		"$LEGION_TEST_PG_REAL_STAT" "$1" "$2" "$3" "$4" "$5"
		printf '%s\n' "$entry" > "$LEGION_TEST_PG_INTERRUPTED_SCAN"
		kill -KILL "$$"
	done
fi
PATH="${LEGION_TEST_PG_REAL_STAT%/*}" exec stat "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "stat"), []byte(interrupt), 0o700); err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("PATH")
	for _, pair := range r.cfg.testPG.env {
		if value, ok := strings.CutPrefix(pair, "PATH="); ok {
			path = value
		}
	}
	r.assertMovesNothingAProcessStillHolds(t, func(pid int) {
		r.cfg.testPG.env = append(r.cfg.testPG.env, "PATH="+bin+string(os.PathListSeparator)+path,
			"LEGION_TEST_PG_REAL_STAT="+realStat,
			"LEGION_TEST_PG_INTERRUPTED_SCAN="+marker,
			fmt.Sprintf("LEGION_TEST_PG_HELD_CWD=/proc/%d/cwd", pid))
	})
	interrupted, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("the test did not interrupt the scan of the live holder: %v", err)
	}
	t.Logf("interrupted the metadata batch containing %s", strings.TrimSpace(string(interrupted)))
}

func (r *pgDiskRig) assertMovesNothingAProcessStillHolds(t *testing.T, beforeReset func(int)) {
	t.Helper()
	r.makeDatabases(t, "tpg_one", "tpg_two")
	data := r.data()
	holder := exec.Command("sleep", "600")
	holder.Dir = data
	release := pgDiskHolder(t, holder)
	defer release()
	if beforeReset != nil {
		beforeReset(holder.Process.Pid)
	}
	checked := r.checkInBackground(t, pgDiskUnder)
	testwait.WithinPolling(t, 2*time.Minute, 100*time.Millisecond, "the reset to stop the server", func() bool { return !r.listening() })
	aside := filepath.Join(r.dir, testPGSetAsideName)
	var moved string
	if testwait.Holds(5*time.Second, 250*time.Millisecond, func() bool {
		select {
		case <-checked:
			moved = "the check returned"
			return true
		default:
		}
		switch {
		case !pgDiskExists(t, filepath.Join(data, "PG_VERSION")):
			moved = data + " holds no PG_VERSION"
		case pgDiskExists(t, aside):
			moved = aside + " is there"
		default:
			return false
		}
		return true
	}) {
		t.Fatalf("with a process in %s the reset moved the cluster: %s\n%s", data, moved, r.log)
	}
	release()
	select {
	case <-checked:
	case <-time.After(pgDiskWait):
		t.Fatalf("the reset had not finished %s after the process left the data directory\n%s", pgDiskWait, r.log)
	}
	r.assertReset(t)
}

func TestPGDiskAResetWaitsForNoForeignHolderOfADifferentInode(t *testing.T) {
	t.Parallel()
	requireUserNamespaces(t)
	r := newPGDiskRig(t)
	r.makeDatabases(t, "tpg_one", "tpg_two")
	_, release := r.foreignHolder(t)
	defer release()
	r.check(pgDiskUnder)
	if log := r.log.String(); strings.Contains(log, "still runs in") {
		t.Errorf("the reset waited for a foreign process on a different directory inode:\n%s", log)
	}
	r.assertReset(t)
}

func TestPGDiskAResetGoesOnBesideAProcessWhoseDirectoryNamesTheDataDirectoryOnALineOfItsOwn(t *testing.T) {
	t.Parallel()
	requireUserNamespaces(t)
	r := newPGDiskRig(t)
	r.makeDatabases(t, "tpg_one", "tpg_two")
	data, err := filepath.EvalSymlinks(r.data())
	if err != nil {
		t.Fatal(err)
	}
	named := fmt.Sprintf("%s/a\n/proc/1 %s\n/proc/%d %s", t.TempDir(), data, os.Getpid(), data)
	if err := os.MkdirAll(named, 0o700); err != nil {
		t.Fatal(err)
	}
	if named, err = filepath.EvalSymlinks(named); err != nil {
		t.Fatal(err)
	}
	_, release := pgDiskForeignHolder(t, data, named, `cd "$1" && exec sleep 600`)
	defer release()
	r.check(pgDiskUnder)
	if log := r.log.String(); strings.Contains(log, "still runs in") {
		t.Errorf("the reset waited for a process whose directory's name holds new lines, /proc/1 and %s:\n%s", data, log)
	}
	r.assertReset(t)
}

func TestPGDiskAResetSendsNoStopToAForeignHolderOfADifferentInode(t *testing.T) {
	t.Parallel()
	requireUserNamespaces(t)
	r := newPGDiskRig(t)
	r.makeDatabases(t, "tpg_one", "tpg_two")
	data, err := filepath.EvalSymlinks(r.data())
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(data, "postmaster.pid")
	written, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	first, rest, _ := strings.Cut(string(written), "\n")
	postmaster, err := strconv.Atoi(first)
	if err != nil {
		t.Fatalf("%s names no pid on its first line: %q", pidFile, first)
	}
	if err := syscall.Kill(postmaster, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, time.Minute, 100*time.Millisecond, "every process of the killed server to leave the data directory", func() bool {
		return !r.listening() && len(processesIn(t, data)) == 0
	})
	pid, release := r.foreignHolder(t)
	defer release()
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(pid)+"\n"+rest), 0o600); err != nil {
		t.Fatal(err)
	}
	r.check(pgDiskUnder)
	if state, err := pgDiskProcessState(pid); err != nil || state == "Z" {
		t.Errorf("the foreign process on a different directory inode that %s named is no longer running after the reset (state %q, %v): the reset stopped it\n%s", pidFile, state, err, r.log)
	}
	if log := r.log.String(); strings.Contains(log, "neither a fast nor an immediate stop") || strings.Contains(log, "still runs in") {
		t.Errorf("the reset sent its stop to, or waited for, the foreign process on a different directory inode that %s named:\n%s", pidFile, log)
	}
	if line := r.assertReset(t); !strings.Contains(line, "read no databases") {
		t.Errorf("the reset line %q, of a server that was killed, does not say it read no databases", line)
	}
}

func requireUserNamespaces(t *testing.T) {
	t.Helper()
	userNamespaces.once.Do(func() {
		if out, err := exec.Command("unshare", "-Urm", "true").CombinedOutput(); err != nil {
			userNamespaces.refusal = fmt.Sprintf("unshare -Urm true: %v: %s", err, strings.TrimSpace(string(out)))
		}
	})
	if userNamespaces.refusal != "" {
		skipOutsideCI(t, "TestPGDisk's process of another mount namespace needs unprivileged user namespaces, which every CI test leg allows (setup-bazel's sysctl step): %s",
			userNamespaces.refusal)
	}
}

var userNamespaces struct {
	once    sync.Once
	refusal string
}

func (r *pgDiskRig) foreignHolder(t *testing.T) (pid int, release func()) {
	t.Helper()
	data, err := filepath.EvalSymlinks(r.data())
	if err != nil {
		t.Fatal(err)
	}
	return pgDiskForeignHolder(t, data, data, `mount -t tmpfs tmpfs "$1" && cd "$1" && exec sleep 600`)
}

func pgDiskForeignHolder(t *testing.T, data, dir, script string) (pid int, release func()) {
	t.Helper()
	own, err := os.Readlink("/proc/self/ns/mnt")
	if err != nil {
		t.Fatal(err)
	}
	holder := exec.Command("unshare", "-Urm", "sh", "-c", script, "_", dir)
	holderLog := &lockedBuffer{}
	holder.Stdout, holder.Stderr = holderLog, holderLog
	release = pgDiskHolder(t, holder)
	proc := fmt.Sprintf("/proc/%d", holder.Process.Pid)
	var read string
	if !testwait.Holds(time.Minute, 100*time.Millisecond, func() bool {
		cwd, cwdErr := os.Readlink(proc + "/cwd")
		mnt, mntErr := os.Readlink(proc + "/ns/mnt")
		read = fmt.Sprintf("cwd %q (%v), ns/mnt %q (%v)", cwd, cwdErr, mnt, mntErr)
		return cwdErr == nil && mntErr == nil && cwd == dir && mnt != own
	}) {
		release()
		t.Fatalf("the process in a mount namespace of its own never read as working in %q from a namespace other than the test's %s: it read %s; its output: %s", dir, own, read, holderLog)
	}
	cluster, err := os.Stat(data)
	if err != nil {
		release()
		t.Fatal(err)
	}
	cwd, err := os.Stat(proc + "/cwd")
	if err != nil {
		release()
		t.Fatal(err)
	}
	if os.SameFile(cluster, cwd) {
		release()
		t.Fatalf("the foreign holder directory %q has the same inode as the cluster at %q", dir, data)
	}
	t.Logf("foreign holder pid=%d has a different directory inode at %q", holder.Process.Pid, dir)
	return holder.Process.Pid, release
}

func processesIn(t *testing.T, dir string) []int {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	entries = slices.CompactFunc(entries, func(a, b os.DirEntry) bool { return a.Name() == b.Name() })
	var in []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		if cwd, err := os.Readlink(filepath.Join("/proc", entry.Name(), "cwd")); err == nil && cwd == dir {
			in = append(in, pid)
		}
	}
	return in
}

func pgDiskProcessState(pid int) (string, error) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	closing := strings.LastIndex(string(stat), ") ")
	if closing < 0 {
		return "", fmt.Errorf("/proc/%d/stat names no state: %q", pid, stat)
	}
	state, _, _ := strings.Cut(string(stat)[closing+2:], " ")
	if state == "" {
		return "", fmt.Errorf("/proc/%d/stat names no state: %q", pid, stat)
	}
	return state, nil
}

func (r *pgDiskRig) binWithInitdb(t *testing.T, initdb string) string {
	t.Helper()
	bin := t.TempDir()
	programs, err := os.ReadDir(r.bin)
	if err != nil {
		t.Fatal(err)
	}
	for _, program := range programs {
		if program.Name() != "initdb" {
			if err := os.Symlink(filepath.Join(r.bin, program.Name()), filepath.Join(bin, program.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := testexec.WriteFile(filepath.Join(bin, "initdb"), []byte(initdb), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func (r *pgDiskRig) initdbThatKillsItsStart() string {
	return "#!/bin/sh\n" +
		"pgdata= previous=\n" +
		"for arg in \"$@\"; do\n" +
		"\t[ \"$previous\" != --pgdata ] || pgdata=$arg\n" +
		"\tprevious=$arg\n" +
		"done\n" +
		"'" + filepath.Join(r.bin, "initdb") + "' \"$@\" &\n" +
		"real=$!\n" +
		"while [ ! -f \"$pgdata/PG_VERSION\" ]; do\n" +
		"\tkill -0 \"$real\" 2> /dev/null || exit 1\n" +
		"\tsleep 0.01\n" +
		"done\n" +
		"kill -KILL \"$real\" \"$PPID\"\n" +
		"exit 1\n"
}

func (r *pgDiskRig) running(t *testing.T) map[int]string {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	entries = slices.CompactFunc(entries, func(a, b os.DirEntry) bool { return a.Name() == b.Name() })
	running := map[int]string{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil {
			continue
		}
		args := strings.TrimSpace(strings.ReplaceAll(string(cmdline), "\x00", " "))
		if strings.Contains(args, r.dir) || strings.Contains(args, r.link) {
			running[pid] = args
		}
	}
	return running
}

func (r *pgDiskRig) assertCutAfterTheRename(t *testing.T) string {
	t.Helper()
	aside := filepath.Join(r.dir, testPGSetAsideName)
	if !pgDiskExists(t, filepath.Join(aside, "PG_VERSION")) || !pgDiskExists(t, filepath.Join(aside, "base")) {
		t.Fatalf("the cut reset left no whole cluster at %s\n%s", aside, r.log)
	}
	if data := r.data(); pgDiskExists(t, filepath.Join(data, "PG_VERSION")) {
		t.Fatalf("the cut reset left a PG_VERSION in %s, past which no later start makes a cluster\n%s", data, r.log)
	}
	lines := r.resetLines()
	if len(lines) != 1 {
		t.Fatalf("the container's log holds %d reset lines after the cut reset, want the one it writes before its rename:\n%s", len(lines), r.log)
	}
	return lines[0]
}

func (r *pgDiskRig) assertNextCheckServesAnEmptyCluster(t *testing.T) {
	t.Helper()
	r.cfg.testPG.env = append(r.cfg.testPG.env, "PGBIN="+r.bin)
	r.check(pgDiskSize)
	aside := filepath.Join(r.dir, testPGSetAsideName)
	if said := r.log.String(); !strings.Contains(said, "launcher: test database: deleted "+aside+",") {
		t.Errorf("the check that followed the cut does not say it deleted %s:\n%s", aside, said)
	}
	if pgDiskExists(t, aside) {
		t.Errorf("the check that followed the cut left %s", aside)
	}
	if init := filepath.Join(r.dir, pgDiskInitName); pgDiskExists(t, init) {
		t.Errorf("the check that followed the cut left %s", init)
	}
	if made := r.made(t); len(made) != 0 {
		t.Errorf("after the cut and a check the cluster holds %v, want an empty one", made)
	}
	r.answers(t)
}

func TestPGDiskACheckAfterAResetCutAtItsRenameDeletesTheOldClusterAndServesAnEmptyOne(t *testing.T) {
	t.Parallel()
	r := newStoppedPGDiskRig(t)
	r.start(t, 5432)
	r.makeDatabases(t, "tpg_one", "tpg_two")
	initdb := "#!/bin/sh\n# The reset's own shell runs initdb: killing it here cuts the reset right after its rename.\nkill -KILL \"$PPID\"\nexit 1\n"
	r.cfg.testPG.env = append(r.cfg.testPG.env, "PGBIN="+r.binWithInitdb(t, initdb))
	r.check(pgDiskUnder)
	assertHeld(t, r.assertCutAfterTheRename(t), "tpg_one", "tpg_two")
	r.assertNextCheckServesAnEmptyCluster(t)
}

func TestPGDiskAResetCutDuringItsInitdbLeavesNoClusterAndTheNextCheckServesAnEmptyOne(t *testing.T) {
	t.Parallel()
	r := newPGDiskRig(t)
	r.makeDatabases(t, "tpg_one", "tpg_two")
	r.cfg.testPG.env = append(r.cfg.testPG.env, "PGBIN="+r.binWithInitdb(t, r.initdbThatKillsItsStart()))
	r.check(pgDiskUnder)
	assertHeld(t, r.assertCutAfterTheRename(t), "tpg_one", "tpg_two")
	if init := filepath.Join(r.dir, pgDiskInitName); !pgDiskExists(t, filepath.Join(init, "PG_VERSION")) {
		t.Fatalf("the cut initdb left no PG_VERSION in %s, so the cut did not come after initdb wrote it\n%s", init, r.log)
	}
	r.assertNextCheckServesAnEmptyCluster(t)
}

func TestPGDiskAResetCutByItsBoundLeavesNoProcessAndTheNextCheckServesAnEmptyCluster(t *testing.T) {
	t.Parallel()
	r := newPGDiskRig(t)
	r.makeDatabases(t, "tpg_one", "tpg_two")
	r.script(t, "stop")
	initdbStarted := filepath.Join(t.TempDir(), "initdb-started")
	initdb := "#!/bin/sh\n: > '" + initdbStarted + "'\ni=0\nwhile [ \"$i\" -lt 600 ]; do sleep 1; i=$((i + 1)); done\n"
	r.cfg.testPG.env = append(r.cfg.testPG.env, "PGBIN="+r.binWithInitdb(t, initdb))
	clock := clocktest.New(time.Now())
	bound := clock.Now().Add(testPGResetBound)
	r.cfg.testPG.clock = clock
	checked := r.checkInBackground(t, pgDiskUnder)
	returned := func() bool {
		select {
		case <-checked:
			return true
		default:
			return false
		}
	}
	testwait.Eventually(t, "the reset to start initdb, which comes after its rename", func() bool {
		if returned() {
			t.Fatalf("the check returned before its reset started initdb\n%s", r.log)
		}
		return pgDiskExists(t, initdbStarted)
	})
	clock.Set(bound.Add(-time.Nanosecond))
	if armed := clock.Armed(); !slices.ContainsFunc(armed, bound.Equal) {
		t.Fatalf("just before the reset's bound of %s, at %s, the check waits for the deadlines %v, want that one among them\n%s", testPGResetBound, bound, armed, r.log)
	}
	if testwait.Holds(2*time.Second, 100*time.Millisecond, returned) {
		t.Fatalf("the check returned before its reset's bound of %s had passed\n%s", testPGResetBound, r.log)
	}
	passed := time.Now()
	clock.Set(bound)
	testwait.Receive(t, "the check to return once its reset's bound has passed", checked)
	if took := time.Since(passed); took > 10*time.Second {
		t.Errorf("the check returned %s after its reset's bound of %s had passed, want it within 10s", took, testPGResetBound)
	}
	r.cfg.testPG.clock = nil
	if cut := (&testPGTimeout{command: resetRun(0, 0).command, bound: testPGResetBound}).Error(); !strings.Contains(r.log.String(), cut) {
		t.Fatalf("the check's log does not say %q\n%s", cut, r.log)
	}
	var left map[int]string
	if !testwait.Holds(5*time.Second, 100*time.Millisecond, func() bool {
		left = r.running(t)
		return len(left) == 0
	}) {
		for pid := range left {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		t.Fatalf("after its bound cut the reset, these of its processes still run: %v\n%s", left, r.log)
	}
	lock := filepath.Join(r.dir, ".lock")
	if out, err := exec.Command("flock", "--nonblock", lock, "true").CombinedOutput(); err != nil {
		t.Fatalf("after its bound cut the reset, %s cannot be taken at once: %v: %s", lock, err, out)
	}
	r.assertCutAfterTheRename(t)
	r.assertNextCheckServesAnEmptyCluster(t)
}

func stubPGDisk(t *testing.T) (program, calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	script := "#!/bin/sh\nprintf '%s %s %s %s\\n' \"$1\" \"${" + testPGFreeVariable + "-unset}\" \"${" + testPGSizeVariable + "-unset}\" \"${" +
		testPGFloorVariable + "-unset}\" >> " + calls + "\n"
	program = filepath.Join(dir, testPGProgram)
	if err := testexec.WriteFile(program, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return program, calls
}

func callLines(calls string) []string {
	got, _ := os.ReadFile(calls)
	lines := strings.SplitAfter(string(got), "\n")
	return slices.DeleteFunc(lines, func(line string) bool { return !strings.HasSuffix(line, "\n") })
}

func TestPGDiskTheLoopChecksTheDiskAtOnceAndAtEveryTick(t *testing.T) {
	t.Parallel()
	program, calls := stubPGDisk(t)
	rolesDir := t.TempDir()
	aside := filepath.Join(testPGDir(rolesDir), testPGSetAsideName)
	if err := os.MkdirAll(filepath.Join(aside, "base"), 0o700); err != nil {
		t.Fatal(err)
	}
	log := &lockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	done := serveTestPG(ctx, Config{RolesDir: rolesDir, TestPostgres: true, TestPostgresDisk: true, testPG: testPGConfig{
		program: program, interval: 20 * time.Millisecond, space: pgDiskSpace(1 << 30),
	}}, &roleLog{stdout: log, stderr: log}, &pidGuard{})
	t.Cleanup(func() { cancel(); testwait.Receive(t, "serveTestPG's loop to return", done) })
	if first := callLines(calls); len(first) == 0 || first[0] != "ensure unset unset unset\n" {
		t.Fatalf("serveTestPG returned with the calls %q, want the plain ensure first", first)
	}
	reset := fmt.Sprintf("reset %d %d %d\n", 1<<30, pgDiskSize, testPGResetFloor)
	testwait.Eventually(t, "two resets", func() bool { return len(callLines(calls)) >= 3 })
	if later := callLines(calls)[1:]; slices.ContainsFunc(later, func(line string) bool { return line != reset }) {
		t.Errorf("the loop's calls are %q, want every one %q", later, reset)
	}
	if pgDiskExists(t, aside) {
		t.Errorf("the loop's first check left %s", aside)
	}
	if said := log.String(); !strings.Contains(said, "launcher: test database: deleted "+aside+",") {
		t.Errorf("the container log holds %q, want the deletion of %s named", said, aside)
	}
}

func TestPGDiskACheckThatCannotReadTheDiskLogsAndEnsures(t *testing.T) {
	t.Parallel()
	program, calls := stubPGDisk(t)
	rolesDir := t.TempDir()
	if err := makeTestPGLog(rolesDir); err != nil {
		t.Fatal(err)
	}
	log := &lockedBuffer{}
	unread := func(string) (uint64, uint64, error) { return 0, 0, syscall.EIO }
	checkTestPGDisk(context.Background(), Config{RolesDir: rolesDir, TestPostgres: true, TestPostgresDisk: true, testPG: testPGConfig{program: program, space: unread}},
		&roleLog{stdout: log, stderr: log}, &pidGuard{})
	if got := callLines(calls); !slices.Equal(got, []string{"ensure unset unset unset\n"}) {
		t.Errorf("the check ran %q, want the plain ensure alone", got)
	}
	if said := log.String(); !strings.Contains(said, "launcher: test database: read the bytes free") || !strings.Contains(said, syscall.EIO.Error()) {
		t.Errorf("the container log holds %q, want the failed reading named", said)
	}
}

func (r *pgDiskRig) apartFrom(t *testing.T, rival string) func(*testing.T) {
	t.Helper()
	query := func(t *testing.T, sql, dsn string) string {
		t.Helper()
		out, err := r.psql(sql, dsn)
		if err != nil {
			t.Fatalf("%v\n%s", err, r.log)
		}
		return out
	}
	for _, sql := range []string{"create database tpg_rival strategy file_copy", testdb.WithoutJIT("tpg_rival")} {
		query(t, sql, rival)
	}
	const startedSQL = "select pg_postmaster_start_time()"
	started := query(t, startedSQL, rival)
	const serverSQL = "select format('%s|%s|%s|%s', current_user, current_setting('listen_addresses'), inet_server_addr() is null, current_setting('data_directory'))"
	data := r.data()
	return func(t *testing.T) {
		if got, want := query(t, serverSQL, r.dsn), "legion_test||t|"+data; got != want {
			t.Errorf("the rig's DSN reaches the server %q (login, addresses, no address, data directory), want %q", got, want)
		}
		pid, err := os.ReadFile(filepath.Join(data, "postmaster.pid"))
		if err != nil {
			t.Fatalf("the rig's ensure started no postmaster of its own: %v\n%s", err, r.log)
		}
		first, _, _ := strings.Cut(string(pid), "\n")
		resolved, err := filepath.EvalSymlinks(data)
		if err != nil {
			t.Fatal(err)
		}
		if cwd, err := os.Readlink(filepath.Join("/proc", first, "cwd")); err != nil || cwd != resolved {
			t.Errorf("the postmaster %s names, pid %s, works in %q (%v), want the rig's own data directory %s", filepath.Join(data, "postmaster.pid"), first, cwd, err, resolved)
		}
		if got := query(t, serverSQL, rival); !strings.HasPrefix(got, "legion_test|127.0.0.1|f|") || strings.HasSuffix(got, "|"+data) {
			t.Errorf("the other server answers %q, want legion_test on 127.0.0.1 from a data directory not the rig's", got)
		}
		query(t, "create database tpg_rig strategy file_copy", r.dsn)
		query(t, "create database tpg_other strategy file_copy", rival)
		if made := r.made(t); !slices.Equal(made, []string{"tpg_rig"}) {
			t.Errorf("through the rig's DSN the cluster holds %v, want tpg_rig alone and nothing the other server made", made)
		}
		if made := strings.Fields(query(t, madeSQL, rival)); !slices.Equal(made, []string{"tpg_other", "tpg_rival"}) {
			t.Errorf("through the other server's DSN the cluster holds %v, want tpg_other and tpg_rival and nothing the rig made", made)
		}
		query(t, "drop database tpg_rig with (force)", r.dsn)
		query(t, "drop database tpg_other with (force)", rival)
		if again := query(t, startedSQL, rival); again != started {
			t.Errorf("the other server started at %s and now says %s: the rig's script stopped or started it", started, again)
		}
	}
}

func TestPGDiskUnixSocketIgnoresCompetingLoopbackServer(t *testing.T) {
	t.Parallel()
	r := newStoppedPGDiskRig(t)
	cluster := t.TempDir()
	r.unpackCluster(t, cluster)
	port, rival := pgDiskCompetitor(t, pgDiskScript(t), r.cfg.testPG.env, cluster)
	copyPGDiskCluster(t, cluster, r.dir)
	r.start(t, port)
	apart := r.apartFrom(t, rival)
	t.Run("after the rig's ensure", apart)
	data := r.data()
	old := filepath.Join(data, "written-before-the-reset")
	if err := os.WriteFile(old, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.initdbTakes(t, cluster)
	r.check(pgDiskUnder)
	server := r.serverLog(t)
	if strings.Contains(server, pgDiskInitdbRefuses) {
		t.Fatalf("the reset made no cluster: %s", server)
	}
	if lines := r.resetLines(); len(lines) != 1 || !strings.Contains(lines[0], "reset of the cluster in "+data+":") {
		t.Fatalf("the reset lines are %q, want one, of the rig's cluster in %s\n%s", lines, data, r.log)
	}
	if pgDiskExists(t, old) {
		t.Errorf("after the reset %s is still there, want a new cluster without the test's file", old)
	}
	r.assertReset(t)
	t.Run("after the rig's reset", apart)
}

func pgDiskCompetitor(t *testing.T, script string, env []string, cluster string) (int, string) {
	t.Helper()
	const tries = 5
	for try := 1; ; try++ {
		probe, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := probe.Addr().(*net.TCPAddr).Port
		if err := probe.Close(); err != nil {
			t.Fatal(err)
		}
		dir := testtmp.Dir(t, filepath.Join("sockets", ".s.PGSQL.65535.lock"))
		dsn := fmt.Sprintf("postgres://legion_test@127.0.0.1:%d/legion_test?sslmode=disable", port)
		run := func(command string) error {
			cmd := exec.Command(script, command)
			cmd.Env = mergeEnv(os.Environ(), slices.Concat(env, []string{TestPGVariable + "=" + dsn, testPGDirVariable + "=" + dir, testPGLogVariable + "=" + filepath.Join(dir, "server.log")}))
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("%s %s: %w: %s", testPGProgram, command, err, strings.TrimSpace(string(out)))
			}
			return nil
		}
		stop := func() error {
			pid := filepath.Join(dir, "data", "postmaster.pid")
			if _, err := os.Stat(pid); errors.Is(err, os.ErrNotExist) {
				return nil
			} else if err != nil {
				return fmt.Errorf("read the other server's pid file %s: %w", pid, err)
			}
			return run("stop")
		}
		t.Cleanup(func() {
			if err := stop(); err != nil {
				t.Errorf("stopping the other server in %s: %v", dir, err)
			}
		})
		copyPGDiskCluster(t, cluster, dir)
		err = run("ensure")
		if err == nil {
			return port, dsn
		}
		if stopErr := stop(); stopErr != nil {
			t.Fatalf("the other server on 127.0.0.1:%d, try %d of %d: %v; stopping its cluster in %s: %v", port, try, tries, err, dir, stopErr)
		}
		if logged, _ := os.ReadFile(filepath.Join(dir, "server.log")); try == tries || !strings.Contains(string(logged), "Address already in use") {
			t.Fatalf("the other server on 127.0.0.1:%d, try %d of %d: %v\n%s", port, try, tries, err, logged)
		}
	}
}

// libpq can redirect a hostless DSN through query parameters, so refusal must precede any
// cluster creation or reset.
func TestLegionTestPGRefusesNonLoopbackAndForeignSocketHost(t *testing.T) {
	t.Parallel()
	script := pgDiskScript(t)
	for _, tc := range []struct{ dsn, refusal string }{
		{"postgres://legion_test@10.0.0.1:5432/legion_test", "names host 10.0.0.1, which is no loopback address"},
		{"postgres://legion_test@/legion_test?host=/tmp", "names the socket directory /tmp, which is not this cluster's own"},
		{"postgres://legion_test@/legion_test?host=<sockets>&hostaddr=10.0.0.1", "names hostaddr in its query"},
	} {
		dir := t.TempDir()
		dsn := strings.ReplaceAll(tc.dsn, "<sockets>", url.QueryEscape(filepath.Join(dir, "sockets")))
		for _, command := range []string{"ensure", "reset"} {
			cmd := exec.Command(script, command)
			cmd.Env = append(os.Environ(), TestPGVariable+"="+dsn, testPGDirVariable+"="+dir, testPGLogVariable+"="+filepath.Join(dir, "server.log"))
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), tc.refusal) {
				t.Errorf("%s %s with %s = %v: %q, want it refused, saying it %s", testPGProgram, command, dsn, err, out, tc.refusal)
			}
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Errorf("after refusing %s the script left %v in the cluster's directory (%v), want nothing", dsn, entries, err)
		}
	}
}
