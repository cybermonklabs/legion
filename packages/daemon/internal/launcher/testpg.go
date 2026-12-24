package launcher

import (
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

var testPGServedDSN = TestPGDSN

var testPGInterval = 15 * time.Second

func testPGDir(rolesDir string) string { return filepath.Join(rolesDir, TestPGDirName) }

func testPGLog(rolesDir string) string { return filepath.Join(testPGDir(rolesDir), testPGLogName) }

func testPGEnv(env []string, serves bool) []string {
	if !serves {
		return shimwire.WithoutEnv(env, TestPGVariable, TestPGLogVariable)
	}
	return mergeEnv(env, []string{
		TestPGVariable + "=" + TestPGDSN,
		TestPGLogVariable + "=" + filepath.Join(roleFixedRoot, RoleTestPGLog),
	})
}

func serveTestPG(ctx context.Context, cfg Config, log *roleLog, guard *pidGuard) <-chan struct{} {
	interval := testPGInterval
	space := testPGDiskSpace
	resetBound := testPGResetBound
	if err := makeTestPGLog(cfg.RolesDir); err != nil {
		log.linef("launcher: test database: %v", err)
	}
	tick := func() { ensureTestPG(ctx, cfg, log, guard) }
	if cfg.TestPostgresDisk {
		tick = func() { checkTestPGDisk(ctx, cfg, log, guard, space, resetBound) }
	}
	ensureTestPG(ctx, cfg, log, guard)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if cfg.TestPostgresDisk {
			tick()
		}
		ticker := time.NewTicker(interval)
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
	if err := runTestPG(ctx, cfg, log, guard, ensureRun()); err != nil {
		log.linef("launcher: test database: %v", err)
	}
}

const testPGResetFloor = 2 << 30

var testPGResetBound = 5 * time.Minute

var testPGDiskSpace = func(dir string) (free, size uint64, err error) {
	reading, err := volumestat.Read(dir)
	if err != nil {
		return 0, 0, err
	}
	return reading.AvailableBytes, reading.SizeBytes, nil
}

func checkTestPGDisk(ctx context.Context, cfg Config, log *roleLog, guard *pidGuard, space func(dir string) (free, size uint64, err error), resetBound time.Duration) {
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
	free, size, err := space(dir)
	if err != nil {
		log.linef("launcher: test database: read the bytes free on the cluster's disk at %s, so this check runs ensure alone: %v", dir, err)
		ensureTestPG(ctx, cfg, log, guard)
		return
	}
	if free >= testPGResetFloor {
		ensureTestPG(ctx, cfg, log, guard)
		return
	}
	if err := runTestPG(ctx, cfg, log, guard, resetRun(free, size, resetBound)); err != nil {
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

var testPGBound = 60 * time.Second

type testPGRun struct {
	command string
	bound   time.Duration
	env     []string
	group   bool
}

func ensureRun() testPGRun { return testPGRun{command: "ensure", bound: testPGBound} }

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

func runTestPG(ctx context.Context, cfg Config, log *roleLog, guard *pidGuard, run testPGRun) error {
	bounded, cancel := context.WithTimeout(ctx, run.bound)
	defer cancel()
	out, _ := log.writers(testPGProgram)
	cmd := exec.CommandContext(bounded, testPGProgram, run.command)
	cmd.WaitDelay = time.Second
	if run.group {
		killGroupAtBound(cmd)
	}
	cmd.Env = append(append(os.Environ(),
		TestPGVariable+"="+testPGServedDSN,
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
