package launcher

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/volumestat"
)

// The pod's own PostgreSQL for tests, which an issue pod's launcher serves when the deployment
// sets `runtime.kubernetes.test_postgres` (Config.TestPostgres). TestPGVariable is the variable
// this launcher puts into every generation it starts (testPGEnv), and TestPGDSN its value: a
// loopback server with no password, whose user is a `createdb createrole nosuperuser` role of the
// cluster rather than its superuser, so a test that reaches it can make the roles its own suite
// needs and still cannot run programs as the server's process. The database the DSN names is that
// login's own, which `legion-testpg ensure` creates with the login as its owner, so a test may
// create a schema or a trusted extension in it; an untrusted one still needs the superuser, which
// is why `ensure` puts `vector` in template1, where every database made from it carries it.
// TestPGDirName is the directory the server's data and admin socket live in, under the roles
// directory, which every role's namespace covers (role-init), so no role can edit the cluster's
// configuration and have the launcher load it at the next start. The server's log is the one file
// of that directory a role reads: role-init binds it read-only at RoleTestPGLog under the fixed
// root, and TestPGLogVariable is the variable that names that path to every generation, beside
// the DSN.
//
// The launcher owns the server and no role does: a role's generation runs as the init of its own
// PID namespace, and the kernel kills every process in a PID namespace when its init exits, so a
// server a role's setup step started would die with that generation and take every sibling role's
// database with it.
const (
	TestPGVariable    = "LEGION_TEST_PG_DSN"
	TestPGDSN         = "postgres://legion_test@127.0.0.1:5433/legion_test?sslmode=disable"
	TestPGLogVariable = "LEGION_TEST_PG_LOG"
	TestPGDirName     = "testpg"
	// testPGDirVariable is how the worker image's script is told where the cluster lives.
	testPGDirVariable = "LEGION_TESTPG_DIR"
	// testPGLogVariable is how that script is told which file is the server's log, and
	// testPGLogName is the file's name in the cluster's directory. The launcher names the file
	// rather than leaving the script its default, so the file the script and the server write is
	// the one this launcher made and role-init binds (testPGLog).
	testPGLogVariable = "LEGION_TESTPG_LOG"
	testPGLogName     = "server.log"
	// testPGProgram is that script, on the image's PATH.
	testPGProgram = "legion-testpg"
	// testPGSetAsideName is where, in the cluster's directory, a reset moves the cluster it
	// replaces, in one rename, before it makes the new one. The script names the same path
	// (legion-testpg's aside), and the disk check deletes whatever it finds there
	// (checkTestPGDisk), which is the old cluster whole where a reset was cut after its rename.
	testPGSetAsideName = "data.reset"
	// The variables a reset is told the disk's reading in, in bytes, for the line it writes: the
	// bytes free, the disk's size and the floor they fell under.
	testPGFreeVariable  = "LEGION_TESTPG_FREE_BYTES"
	testPGSizeVariable  = "LEGION_TESTPG_SIZE_BYTES"
	testPGFloorVariable = "LEGION_TESTPG_FLOOR_BYTES"
)

// testPGInterval is how often the launcher asks the script again. `ensure` returns after one
// connection through the DSN while the server serves it, so the poll costs milliseconds, and a
// postmaster that died — killed by the node under memory pressure, or crashed — is replaced
// within it, as is a start that left the server up and its role or database unmade. The
// launcher polls rather than waiting on a child because `pg_ctl` daemonises the postmaster: it is
// reparented to this process, and PID 1's reaper collects it. A test shortens it on its own
// launcher (testPGConfig).
const testPGInterval = 15 * time.Second

// testPGConfig is what a launcher runs the pod's test database's script with (Config.testPG),
// each field's zero value the pod's own (withDefaults): program is the script, testPGProgram on
// the image's PATH; dsn the DSN the script is told to serve, TestPGDSN, the one every generation
// of this launcher is told (testPGEnv); interval, bound and resetBound the loop's tick and the two
// runs' bounds (testPGInterval, testPGBound, testPGResetBound); space the disk's reading
// (testPGDiskSpace); and env what each run is told after the launcher's own environment and
// before the DSN, the directory and the log, nothing in a pod.
//
// A test sets them on its own launcher rather than on the process, so the tests that run the real
// script run beside each other: each names the script's absolute path, a DSN of its own on a
// socket directory of its own that no other server binds, and the variables (PGBIN,
// LEGION_TESTPG_LIST_TIMEOUT) its runs alone are told, so that script never serves, resets or
// stops the server on the machine's own port 5433 nor another test's.
type testPGConfig struct {
	program, dsn                string
	interval, bound, resetBound time.Duration
	space                       func(dir string) (free, size uint64, err error)
	env                         []string
}

// withDefaults is c with each zero field the pod's own value.
func (c testPGConfig) withDefaults() testPGConfig {
	c.program, c.dsn = cmp.Or(c.program, testPGProgram), cmp.Or(c.dsn, TestPGDSN)
	c.interval = cmp.Or(c.interval, testPGInterval)
	c.bound, c.resetBound = cmp.Or(c.bound, testPGBound), cmp.Or(c.resetBound, testPGResetBound)
	if c.space == nil {
		c.space = testPGDiskSpace
	}
	return c
}

// testPGDir is where the server's data and admin socket live for this launcher's roles directory.
func testPGDir(rolesDir string) string { return filepath.Join(rolesDir, TestPGDirName) }

// testPGLog is the server's log for this launcher's roles directory: the file the launcher makes
// (makeTestPGLog), the script and the server write, and role-init binds into every role's
// namespace.
func testPGLog(rolesDir string) string { return filepath.Join(testPGDir(rolesDir), testPGLogName) }

// testPGEnv is what a generation of this launcher is told about the pod's test database: when
// this launcher serves one (serves, from Config.TestPostgres), TestPGVariable is TestPGDSN of
// this binary, over whatever value the daemon's start command carried, and TestPGLogVariable is
// the path the role reads the server's log at, RoleTestPGLog under the fixed root; when it serves
// none both variables are taken out of that environment, so a role is never told of a server its
// pod does not run, nor of a log no server writes. env is the launcher's own environment with the
// start command's values over it (start's mergeEnv), so the removal drops each variable from
// either source. The daemon puts the DSN in a role's start command for an issue pod alone, and
// only while that deployment sets `runtime.kubernetes.test_postgres` (the sandbox package's
// manifest), so from the start command the removal serves a pod started before that key was
// turned on and kept since: its launcher was given no such flag, while the daemon that starts its
// roles now sends the DSN. From the launcher's own environment it serves a launcher that
// inherited the variable, as the idle rig of the daemon package's tests runs one inside a test
// process that holds LEGION_TEST_PG_DSN.
//
// It overrides the start command because the daemon and the worker image are deployed from two
// separately pinned builds, and this launcher, which comes from the image, is the process that
// runs `legion-testpg ensure` and so decides which database the server holds. The process that
// serves the database is therefore the one that names it: a role in a pod whose image predates a
// change of the DSN is told that image's own DSN, rather than a database nothing in its pod
// creates. The log's path is this launcher's alone for the same reason: the daemon sends none,
// and the role-init that binds the file there comes from the same image as this launcher.
//
// It reads whether this launcher was told to serve a database, never whether the server answers:
// the first `ensure` runs before any role starts and a failure of it is logged rather than thrown
// (serveTestPG), so a role whose server is late or dead is still told where that server is, and
// where to read why.
func testPGEnv(env []string, serves bool, fixedRoot string) []string {
	if !serves {
		return shimwire.WithoutEnv(env, TestPGVariable, TestPGLogVariable)
	}
	return mergeEnv(env, []string{
		TestPGVariable + "=" + TestPGDSN,
		TestPGLogVariable + "=" + filepath.Join(fixedRoot, RoleTestPGLog),
	})
}

// serveTestPG starts the pod's test database and keeps it running until ctx ends, and answers a
// channel closed once its ticker goroutine has returned, so a caller that ends ctx can wait for
// it rather than leave it running. The first attempt is this call's, before the launcher serves
// any role, so a role that starts at once finds the server serving its DSN; afterwards each tick
// asks again, which starts a postmaster that has died and finishes a start that left one up.
// A failure is logged and never thrown: a pod whose test database cannot start still runs its
// roles, whose agents then read the refusal in the container's log, where a launcher that failed
// its container would instead cost the issue every role it was serving.
//
// The server's log is made before that first attempt, so every role started after it has a file
// to bind even when the attempt failed before `initdb` wrote one: without it such a role would
// hold the image's empty mount point for its whole generation and see nothing of what the server
// a later tick starts logs. A log that cannot be made is logged as the script's failures are.
//
// Where the cluster is on a disk of its own (Config.TestPostgresDisk), the ticker goroutine runs
// the disk check (checkTestPGDisk) once at once and then at every tick, in place of the tick's
// plain `ensure`. The first attempt stays the plain `ensure`, bounded by testPGBound, because the
// daemon's boot of the pod waits on it; a reset, which takes longer, runs only in the goroutine,
// which no role's start waits on. The tick is testPGInterval, or the configuration's own where a
// test shortens it (testPGConfig).
func serveTestPG(ctx context.Context, cfg Config, log *roleLog, guard *pidGuard) <-chan struct{} {
	if err := makeTestPGLog(cfg.RolesDir); err != nil {
		log.linef("launcher: test database: %v", err)
	}
	tick := func() { ensureTestPG(ctx, cfg, log, guard) }
	if cfg.TestPostgresDisk {
		tick = func() { checkTestPGDisk(ctx, cfg, log, guard) }
	}
	ensureTestPG(ctx, cfg, log, guard)
	done := make(chan struct{})
	go func() {
		defer close(done)
		// At once rather than one interval later: a launcher that restarts in a pod whose disk
		// is already under the floor resets it now, and deletes now what a reset cut by that
		// restart set aside.
		if cfg.TestPostgresDisk {
			tick()
		}
		ticker := time.NewTicker(cfg.testPG.withDefaults().interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				tick()
			}
		}
	}()
	return done
}

// ensureTestPG is one plain `ensure`, bounded by testPGBound, its failure logged.
func ensureTestPG(ctx context.Context, cfg Config, log *roleLog, guard *pidGuard) {
	if err := runTestPG(ctx, cfg, log, guard, ensureRun(cfg)); err != nil {
		log.linef("launcher: test database: %v", err)
	}
}

// testPGResetFloor is the bytes free on the cluster's own disk under which the disk check resets
// the cluster. It is far above what the server needs to go on working, because what the server
// meets at none is worse than a reset: a data-file write that finds no space fails its statement
// and the server stays up, but a WAL write that finds none makes the server panic, end every
// connection and start again, over and over while the disk stays full.
const testPGResetFloor = 2 << 30

// testPGResetBound is how long one `legion-testpg reset` may take. It is not testPGBound, whose
// 60 s are one `ensure`'s inside the daemon's boot of the pod: a reset stops the server, waits for
// its processes, makes and starts a new cluster and deletes the old one, which on a loaded pod
// takes longer, and it runs in the loop's goroutine alone, so no role's start waits on its bound.
// A test shortens it on its own launcher (testPGConfig).
const testPGResetBound = 5 * time.Minute

// testPGDiskSpace reads the disk dir is on as volumestat does, the module's one statfs reader: the
// bytes free to a process that is not root (f_bavail, which leaves out the blocks the filesystem
// keeps for root, as the server, which runs as the launcher's user, finds them) and the disk's
// size. A test gives its own launcher a reading of its own (testPGConfig), so a check reads the
// free bytes its case needs.
func testPGDiskSpace(dir string) (free, size uint64, err error) {
	reading, err := volumestat.Read(dir)
	if err != nil {
		return 0, 0, err
	}
	return reading.AvailableBytes, reading.SizeBytes, nil
}

// checkTestPGDisk is one check of a cluster on a disk of its own (Config.TestPostgresDisk), the
// loop's in place of its plain `ensure`. That disk reports its own size, unlike the pod's
// emptyDir, so the bytes free on it are the cluster's own to fill, and a cluster that fills it
// is reset before the server meets a full disk.
//
// It first deletes the old cluster a reset moved aside and did not delete (testPGSetAsideName),
// which would otherwise hold its bytes for the pod's life and count against the free bytes read
// next. A reset leaves it there when it is cut after its rename, when its new cluster fails to
// start and when its own delete of the old cluster fails; the reset's own lines say which, so the
// words logged here name what the check found and not why it was left. It deletes it without the
// script's lock, because only a reset makes that path, and the launcher runs its resets one at a
// time, from this check alone, each under a bound that kills its whole process group (resetRun),
// so no run of the script still uses it. It leaves alone the directory the script's start makes a
// new cluster in (legion-testpg's init) and renames into place: an `ensure` its bound cut may leave
// a start still filling that directory under the lock (ensureRun), and every start deletes what a
// cut initdb left there before its own initdb. It then reads the disk (testPGDiskSpace, or the
// configuration's own reading). Under testPGResetFloor it runs `legion-testpg reset` (resetRun,
// bounded by testPGResetBound, or the configuration's own bound); at or over the floor, and where
// the disk cannot be read, it runs the plain `ensure`. A failure is logged and never thrown, as
// the plain `ensure`'s is.
func checkTestPGDisk(ctx context.Context, cfg Config, log *roleLog, guard *pidGuard) {
	pg := cfg.testPG.withDefaults()
	dir := testPGDir(cfg.RolesDir)
	aside := filepath.Join(dir, testPGSetAsideName)
	if _, err := os.Lstat(aside); err == nil {
		if err := os.RemoveAll(aside); err != nil {
			log.linef("launcher: test database: delete %s, the old cluster a reset moved aside and did not delete: %v", aside, err)
		} else {
			log.linef("launcher: test database: deleted %s, the old cluster a reset moved aside and did not delete", aside)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		log.linef("launcher: test database: read %s, where a reset moves the old cluster aside: %v", aside, err)
	}
	free, size, err := pg.space(dir)
	if err != nil {
		log.linef("launcher: test database: read the bytes free on the cluster's disk at %s, so this check runs ensure alone: %v", dir, err)
		ensureTestPG(ctx, cfg, log, guard)
		return
	}
	if free >= testPGResetFloor {
		ensureTestPG(ctx, cfg, log, guard)
		return
	}
	if err := runTestPG(ctx, cfg, log, guard, resetRun(free, size, pg.resetBound)); err != nil {
		log.linef("launcher: test database: %v", err)
	}
}

// makeTestPGLog makes the cluster's directory and, where there is none, the server's log in it,
// empty. A log already there is left as it is, never truncated: a launcher that restarts in a pod
// whose server has run finds that server's lines, and they are what a role reads to learn why it
// stopped. The file is the launcher's own and mode 0600: the script and the server it starts run
// as the launcher's user, and so does a role's agent outside its own namespaces (roleUID maps to
// it), which reaches the file through role-init's read-only bind alone.
func makeTestPGLog(rolesDir string) error {
	if err := os.MkdirAll(testPGDir(rolesDir), 0o755); err != nil {
		return fmt.Errorf("make the server's directory: %w", err)
	}
	file, err := os.OpenFile(testPGLog(rolesDir), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("make the server's log: %w", err)
	}
	return file.Close()
}

// testPGBound is how long one `ensure` may take; a reset has a bound of its own
// (testPGResetBound). The first `ensure` runs before the launcher serves any role, and the
// daemon's boot timeout for a pod is 120 s by default, so an `ensure` that hangs — a lock a dead
// holder still owns, a disk that does not answer — must not take the pod's whole boot with it.
// `flock` inside the script waits up to 180 s of its own, which this bound cuts short
// deliberately: a role starting without its test database and a line in the log is better than a
// pod the daemon gives up on. A test shortens it on its own launcher (testPGConfig).
const testPGBound = 60 * time.Second

// testPGRun is one run of the image's script: the command it runs, the bound it runs under, the
// variables it is told after the launcher's own (runTestPG), and whether the bound kills the
// script's whole process group (killGroupAtBound) rather than the script's own process alone.
// ensureRun and resetRun make the two runs the launcher has, so each command is paired with its
// bound and its kill in one place, and no run's kill depends on how its command is spelled.
type testPGRun struct {
	command string
	bound   time.Duration
	env     []string
	group   bool
}

// ensureRun is one plain `ensure`, bounded by testPGBound (or cfg's own, testPGConfig), whose
// bound kills the script's own process alone. The script runs a start as `flock … "$0"
// start-locked`, so that flock and the start-locked it started can outlive the kill, and the
// bound leaves them running on purpose: all they go on to do is that start, under the cluster's
// lock, which the next `ensure` waits for and then finds serving, and it touches nothing the
// launcher deletes, since the disk check deletes the cluster a reset set aside and never the
// directory a start makes its new cluster in (checkTestPGDisk). A start cut anywhere leaves
// nothing broken either, because it renames a new cluster into the data directory only once
// initdb has made it whole (legion-testpg's start).
func ensureRun(cfg Config) testPGRun {
	return testPGRun{command: "ensure", bound: cfg.testPG.withDefaults().bound}
}

// resetRun is one `legion-testpg reset`, bounded by bound and told free, the bytes free on the
// cluster's disk, size, the disk's size, and testPGResetFloor, which free fell under, for the
// line it writes. Its bound kills the script's whole process group: a reset that outlived its
// bound would go on moving and deleting the cluster beside the next check, which deletes the
// cluster a reset set aside without the script's lock.
func resetRun(free, size uint64, bound time.Duration) testPGRun {
	return testPGRun{
		command: "reset",
		bound:   bound,
		env: []string{
			testPGFreeVariable + "=" + strconv.FormatUint(free, 10),
			testPGSizeVariable + "=" + strconv.FormatUint(size, 10),
			testPGFloorVariable + "=" + strconv.FormatUint(testPGResetFloor, 10),
		},
		group: true,
	}
}

// killGroupAtBound makes the bound of cmd, a run of the script, end the run and not only the
// wait for it. The script runs its command as `flock … "$0" <command>-locked`, so the process
// exec.CommandContext kills at the bound is the shell that waits for flock, and flock and the
// child it started would outlive that kill, holding the cluster's lock and working on the
// cluster. So the script starts in a process group of its own, and the bound kills the whole
// group, which leaves what a reset's order of steps makes a cut leave: a cluster the next check
// serves, resets again or rebuilds (legion-testpg's reset_locked). That order is also why the
// kill is a SIGKILL with no SIGTERM before it: no step needs a handler to clean up after itself.
// A postmaster the run started is not in the group, since `pg_ctl` starts it in a session of its
// own, so the kill never takes a server the next check's `ensure` would find serving. A group
// already gone answers ESRCH: the run finished as its bound came, and the cancel reports the
// process done, as exec's own kill does, rather than turn that finish into an error.
func killGroupAtBound(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if f := fault.ProcKillError(err); f == nil || f.Class != fault.Gone {
			return err
		}
		return os.ErrProcessDone
	}
}

// runTestPG runs one run of the image's script with the DSN it must serve, the directory it must
// serve it from and the file it must log to, and the run's own variables after them, writing its
// output to the container's log behind a prefix of its own, so a refusal reads apart from a
// role's lines. It kills the script at the run's bound, and with it the script's whole process
// group where the run asks for that (testPGRun.group, killGroupAtBound). Its process is held out
// of the reaper's pass (pidGuard) until this wait has read its exit. WaitDelay makes the kill at
// the bound final: without it a child that keeps the output pipe open — the postmaster `pg_ctl`
// leaves running, or the flock of an `ensure` its bound cut — would hold this wait past the bound.
// The script, the DSN and what the run is told besides are the pod's own unless cfg names a
// test's (testPGConfig).
func runTestPG(ctx context.Context, cfg Config, log *roleLog, guard *pidGuard, run testPGRun) error {
	pg := cfg.testPG.withDefaults()
	bounded, cancel := context.WithTimeout(ctx, run.bound)
	defer cancel()
	out, _ := log.writers(testPGProgram)
	cmd := exec.CommandContext(bounded, pg.program, run.command)
	cmd.WaitDelay = time.Second
	if run.group {
		killGroupAtBound(cmd)
	}
	cmd.Env = append(append(append(os.Environ(), pg.env...),
		TestPGVariable+"="+pg.dsn,
		testPGDirVariable+"="+testPGDir(cfg.RolesDir),
		testPGLogVariable+"="+testPGLog(cfg.RolesDir),
	), run.env...)
	cmd.Stdout, cmd.Stderr = out, out
	pid, err := guard.start(cmd)
	if err != nil {
		return fmt.Errorf("start %s %s: %w", testPGProgram, run.command, err)
	}
	defer guard.done(pid)
	if err := cmd.Wait(); err != nil {
		if bounded.Err() != nil && ctx.Err() == nil {
			return fmt.Errorf("%s %s did not finish within %s", testPGProgram, run.command, run.bound)
		}
		return fmt.Errorf("%s %s: %w", testPGProgram, run.command, err)
	}
	return nil
}

// CheckTestPostgres proves the pod's own test database where a pod runs it, before any issue pod
// does: `legion probe-image --test-postgres <dir>`, which the daemon's probe Sandbox passes when
// the deployment sets runtime.kubernetes.test_postgres and the image build does not. The probe pod
// runs under the deployment's own runtime (gVisor on the Autopilot cluster), so a runtime the
// server cannot `initdb`, start or connect under refuses the daemon's boot probe rather than every
// pod's first Postgres test. It runs what a pod's launcher runs — check, ensure — then makes and
// drops a database through the DSN every role is told, and stops the server it started, so the
// probe pod leaves nothing running. dir is a directory of the probe's own volume.
func CheckTestPostgres(dir string) error {
	env := append(os.Environ(), TestPGVariable+"="+TestPGDSN, testPGDirVariable+"="+dir)
	run := func(name string, argv ...string) error {
		ctx, cancel := context.WithTimeout(context.Background(), testPGBound)
		defer cancel()
		cmd := exec.CommandContext(ctx, name, argv...)
		cmd.WaitDelay = time.Second
		cmd.Env = env
		output, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("the pod's own test database: %s %s: %w: %s",
				name, strings.Join(argv, " "), err, strings.TrimSpace(string(output)))
		}
		return nil
	}
	// The database is named for the probe alone, and dropped again, so the cluster the probe
	// leaves behind holds nothing of it; the server is stopped whatever the steps answered. It is a
	// file copy of template1, as every database the module's tests make is (docs/testing.md).
	steps := [][]string{
		{testPGProgram, "check"},
		{testPGProgram, "ensure"},
		{"psql", "-X", "-q", TestPGDSN, "-c", "create database legion_probe_testpg strategy file_copy"},
		{"psql", "-X", "-q", TestPGDSN, "-c", "drop database legion_probe_testpg with (force)"},
	}
	for _, step := range steps {
		if err := run(step[0], step[1:]...); err != nil {
			_ = run(testPGProgram, "stop")
			return err
		}
	}
	return run(testPGProgram, "stop")
}
