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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/volumestat"
)

const (
	TestPGVariable      = "LEGION_TEST_PG_DSN"
	TestPGDSN           = "postgres://legion_test@127.0.0.1:5433/legion_test?sslmode=disable"
	TestPGLogVariable   = "LEGION_TEST_PG_LOG"
	TestPGDirName       = "testpg"
	testPGDirVariable   = "LEGION_TESTPG_DIR"
	testPGLogVariable   = "LEGION_TESTPG_LOG"
	testPGLogName       = "server.log"
	testPGProgram       = "legion-testpg"
	testPGSetAsideName  = "data.reset"
	testPGFreeVariable  = "LEGION_TESTPG_FREE_BYTES"
	testPGSizeVariable  = "LEGION_TESTPG_SIZE_BYTES"
	testPGFloorVariable = "LEGION_TESTPG_FLOOR_BYTES"
)

const testPGInterval = 15 * time.Second

type testPGConfig struct {
	program, dsn    string
	interval, bound time.Duration
	space           func(dir string) (free, size uint64, err error)
	env             []string
	clock           clock.Clock
}

func (c testPGConfig) withDefaults() testPGConfig {
	c.program, c.dsn = cmp.Or(c.program, testPGProgram), cmp.Or(c.dsn, TestPGDSN)
	c.interval = cmp.Or(c.interval, testPGInterval)
	c.bound = cmp.Or(c.bound, testPGBound)
	if c.space == nil {
		c.space = testPGDiskSpace
	}
	if c.clock == nil {
		c.clock = clock.Real()
	}
	return c
}

func testPGDir(rolesDir string) string { return filepath.Join(rolesDir, TestPGDirName) }

func testPGLog(rolesDir string) string { return filepath.Join(testPGDir(rolesDir), testPGLogName) }

func testPGEnv(env []string, serves bool, fixedRoot string) []string {
	if !serves {
		return shimwire.WithoutEnv(env, TestPGVariable, TestPGLogVariable)
	}
	return mergeEnv(env, []string{
		TestPGVariable + "=" + TestPGDSN,
		TestPGLogVariable + "=" + filepath.Join(fixedRoot, RoleTestPGLog),
	})
}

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

func ensureTestPG(ctx context.Context, cfg Config, log *roleLog, guard *pidGuard) {
	if err := runTestPG(ctx, cfg, log, guard, ensureRun(cfg)); err != nil {
		log.linef("launcher: test database: %v", err)
	}
}

const testPGResetFloor = 2 << 30

const testPGResetBound = 5 * time.Minute

func testPGDiskSpace(dir string) (free, size uint64, err error) {
	reading, err := volumestat.Read(dir)
	if err != nil {
		return 0, 0, err
	}
	return reading.AvailableBytes, reading.SizeBytes, nil
}

func checkTestPGDisk(ctx context.Context, cfg Config, log *roleLog, guard *pidGuard) {
	pg := cfg.testPG.withDefaults()
	dir := testPGDir(cfg.RolesDir)
	aside := filepath.Join(dir, testPGSetAsideName)
	if _, err := os.Lstat(aside + ".stale"); err == nil {
		data, err := os.Lstat(filepath.Join(dir, "data"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.linef("launcher: test database: inspect data before deleting %s: %v", aside, err)
		} else if err == nil && data.Mode()&os.ModeSymlink != 0 {
			// The locked reset checks whether the link points into the stage before cleaning it.
			log.linef("launcher: test database: leaving %s for the locked reset because data is a link", aside)
		} else if err := os.RemoveAll(aside); err != nil {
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
	if err := runTestPG(ctx, cfg, log, guard, resetRun(free, size)); err != nil {
		log.linef("launcher: test database: %v", err)
	}
}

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

const testPGBound = 60 * time.Second

type testPGRun struct {
	command string
	bound   time.Duration
	env     []string
	group   bool
}

func ensureRun(cfg Config) testPGRun {
	return testPGRun{command: "ensure", bound: cfg.testPG.withDefaults().bound}
}

func resetRun(free, size uint64) testPGRun {
	return testPGRun{
		command: "reset",
		bound:   testPGResetBound,
		env: []string{
			testPGFreeVariable + "=" + strconv.FormatUint(free, 10),
			testPGSizeVariable + "=" + strconv.FormatUint(size, 10),
			testPGFloorVariable + "=" + strconv.FormatUint(testPGResetFloor, 10),
		},
		group: true,
	}
}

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

type testPGTimeout struct {
	command string
	bound   time.Duration
}

func (e *testPGTimeout) Error() string {
	return fmt.Sprintf("%s %s did not finish within %s", testPGProgram, e.command, e.bound)
}

func runTestPG(ctx context.Context, cfg Config, log *roleLog, guard *pidGuard, run testPGRun) error {
	pg := cfg.testPG.withDefaults()
	bounded, cancel := pg.clock.WithTimeout(ctx, run.bound)
	defer cancel()
	out, _ := log.writers(testPGProgram)
	build := func() *exec.Cmd {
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
		return cmd
	}
	cmd, done, err := procgroup.StartFresh(build, func(cmd *exec.Cmd) (func(), error) {
		pid, err := guard.start(cmd)
		return func() { guard.done(pid) }, err
	}, func(err error) {
		log.linef("launcher: test database: start %s %s: %v", testPGProgram, run.command, err)
	})
	if err != nil {
		return fmt.Errorf("start %s %s: %w", testPGProgram, run.command, err)
	}
	defer done()
	if err := cmd.Wait(); err != nil {
		if bounded.Err() != nil && ctx.Err() == nil {
			return &testPGTimeout{command: run.command, bound: run.bound}
		}
		return fmt.Errorf("%s %s: %w", testPGProgram, run.command, err)
	}
	return nil
}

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
