// Package testbuild builds a command of this checkout's envoy module once per test process,
// however many of a package's tests run it. A `go build` of cmd/dispatch is seconds on a warm
// build cache and most of a minute on a cold one, and the tests that run a real Dispatch or a real
// listener paid it once each. It also keeps one database brought to Dispatch's schema once per
// test process, which each Dispatch database a test takes is a file copy of (DispatchDatabase), so
// a Dispatch server's first start finds its schema in place rather than migrating an empty one.
//
// A package whose tests run such a command can have its builds, and the Dispatch template's
// migration, start as the process starts, so the first test that needs one does not make it on its
// own clock: its test binary is named in one table, startPlans, which Main reads. The table lives
// here rather than in the package's TestMain so that TestMain stays the plain composition of Mains
// every package has (internal/daemon's is main's text): whatever a TestMain calls, every test of
// its package reaches, and a package's tests are compared by what they reach.
//
// It is an ordinary package rather than a _test.go file so every test package can import it; Go
// cannot share test-only code across packages. The binaries go into one directory of the process,
// which Main removes: a test's own temporary directory is gone before the next test runs.
package testbuild

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sync"
	"testing"
	"time"
)

// RootEnv names the checkout whose packages/envoy is built. A driver that runs one checkout's
// tests against another's sources sets it (internal/daemon's handoff records live proof); unset,
// the checkout the test runs in is built.
const RootEnv = "LEGION_E2E_REPO_ROOT"

// shared is this test process's build directory and the build of each command. Main sets main
// before the package's tests run; EnvoyBinary refuses to run without it, since only Main removes
// the directory. prebuilding is prebuild's builds while they run, under the context prebuilds,
// which Main ends (stopPrebuilds) and then waits for before it removes the directory.
var shared struct {
	main bool

	mu            sync.Mutex
	dir           string
	builds        map[string]*build
	prebuilds     context.Context
	stopPrebuilds context.CancelFunc
	prebuilding   sync.WaitGroup
}

// build is one command's binary, built on first use.
type build struct {
	once sync.Once
	path string
	err  error
	// planned is the build prebuild readied for the command before any test ran, nil for a
	// command it was not handed. Whichever caller reaches once first runs it, so the build reads
	// what prebuild read of the process, whoever starts it.
	planned func() (string, error)
}

// make builds command once: its planned build where prebuild readied one, else as the process
// stands now (buildEnvoy).
func (b *build) make(command string) {
	b.once.Do(func() {
		shared.mu.Lock()
		planned := b.planned
		shared.mu.Unlock()
		if planned != nil {
			b.path, b.err = planned()
			return
		}
		b.path, b.err = buildEnvoy(command)
	})
}

// EnvoyBinary is the path of the envoy module's command — "./cmd/dispatch", "./cmd/listener" —
// built once per test process and gone when the process ends.
func EnvoyBinary(t testing.TB, command string) string {
	t.Helper()
	if !shared.main {
		t.Fatal("testbuild.EnvoyBinary needs the package's TestMain to be: func TestMain(m *testing.M) { os.Exit(testbuild.Main(m.Run)) }")
	}
	binary, err := builtBinary(command)
	if err != nil {
		t.Fatal(err)
	}
	return binary
}

// builtBinary is EnvoyBinary for a caller that has no test of its own to fail, such as the
// migration of the Dispatch template that starts before any test does (migrateDispatchTemplate):
// command's binary, waited for where its build is under way and built where none is, or the
// build's error.
func builtBinary(command string) (string, error) {
	if !shared.main {
		return "", errors.New("testbuild needs the package's TestMain to run the package's tests inside testbuild.Main")
	}
	built := memo(command)
	built.make(command)
	return built.path, built.err
}

// builtBinaryWithin is builtBinary for a caller whose wait ends with ctx: it answers ctx's error
// once ctx ends, and the build goes on for the next caller. A build prebuild started is Main's to
// stop and wait for, so the goroutine that waits on it ends with it.
func builtBinaryWithin(ctx context.Context, command string) (string, error) {
	type result struct {
		path string
		err  error
	}
	answer := make(chan result, 1)
	go func() {
		path, err := builtBinary(command)
		answer <- result{path, err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case built := <-answer:
		return built.path, built.err
	}
}

// prebuild starts building each command in the background, one after another in the order given,
// each on the one build of the process that EnvoyBinary waits on: a test that needs one finds it
// built, or waits for the build already under way, rather than starting it in its parallel slot
// while every other test that needs it waits behind. Main calls it, for a test binary its
// startPlans entry names commands for, before the package's tests run, so the builds overlap the
// tests that run first and need none.
//
// It reads now, before any test runs, what a build reads of the process: the checkout it builds
// (RootEnv, else the working directory), the build directory, the go command and the environment it
// runs in. A serial test may change the process's environment or working directory (t.Setenv,
// t.Chdir) while a build is still to start, and a build must not read that. Where it cannot read
// them it starts nothing, and the first test that needs a command builds it and reports the error.
// The builds run at a low CPU priority (nice) where the machine has nice: the serial tests that run
// beside them, some of which hold a wall-clock bound, keep the CPU they need, and the builds take
// what is left. A build still running when the run ends is stopped by Main.
func prebuild(commands ...string) {
	module, err := envoyModule()
	if err != nil {
		return
	}
	dir, err := buildDir()
	if err != nil {
		return
	}
	tool, err := exec.LookPath("go")
	if err != nil {
		return
	}
	argv := []string{tool}
	if nice, err := exec.LookPath("nice"); err == nil {
		argv = []string{nice, "-n", "10", tool}
	}
	environ := os.Environ()
	shared.mu.Lock()
	if shared.prebuilds == nil {
		shared.prebuilds, shared.stopPrebuilds = context.WithCancel(context.Background())
	}
	ctx := shared.prebuilds
	builds := make([]*build, len(commands))
	for i, command := range commands {
		builds[i] = memoLocked(command)
		if builds[i].planned == nil {
			builds[i].planned = func() (string, error) { return goBuild(ctx, argv, module, dir, environ, command) }
		}
	}
	shared.mu.Unlock()
	shared.prebuilding.Go(func() {
		for i, built := range builds {
			built.make(commands[i])
		}
	})
}

// startPlan is what a package's test binary starts as the process starts, before its tests run:
// commands, the envoy commands it starts building (prebuild), and dispatchTemplate, whether it
// starts the Dispatch template's migration too (warmDispatchTemplate).
type startPlan struct {
	commands         []string
	dispatchTemplate bool
}

// startPlans is each package whose tests start something as the process starts, keyed by its test
// binary's import path, the package's own with ".test" after it (runtime/debug's BuildInfo.Path of
// a test binary, testBinary). It is the one place a package asks for that, and it is here, not in
// the package's TestMain, so that TestMain stays one call of Main as every package that builds
// envoy's commands makes it: internal/daemon's TestMain is main's text, and whatever it calls,
// every test of the package reaches. A package it does not name starts nothing: internal/intake's
// and internal/testenvoy's runs build a command, or clone the Dispatch template, only when a test
// of theirs asks.
//
// internal/daemon's tests start a Dispatch server (startScratchDispatchOn) and an Envoy listener
// (startIdleRigListener) from tens of parallel tests, after a phase of serial tests that need
// neither, so the builds and the template's migration run beside that phase.
// Measurement only (INFRA-7828, never merged): no package starts anything, so the commands build
// and the Dispatch template is prepared on first use, as on main.
var startPlans = map[string]startPlan{}

// testBinary is this process's import path as runtime/debug reads it, "" where the binary carries
// no build information.
func testBinary() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	return info.Path
}

// startPlanned starts what plan names, and answers what Main runs once the tests have, before it
// stops the builds: the end of the template's warm-up (warmDispatchTemplate).
func startPlanned(plan startPlan) func() {
	if len(plan.commands) > 0 {
		prebuild(plan.commands...)
	}
	if !plan.dispatchTemplate {
		return func() {}
	}
	return warmDispatchTemplate()
}

// parentProcessEnv marks a test process that has already entered Main. Re-executed test children
// inherit it, including children given a private TMPDIR: none may start its package's background
// builds or template warm-up. fixtureenv.Guard keeps LEGION_TEST_* inputs.
const parentProcessEnv = "LEGION_TEST_BUILD_PARENT"

// Main runs a package's tests and removes the directory their binaries were built into, answering
// run's code — 1 instead of 0 when the removal failed, so a directory left behind is a red run.
// It encloses the run in the Dispatch template's Main (DispatchDatabase), which does nothing where
// no test takes a Dispatch database, and otherwise waits for every clone's drop and then drops the
// template, a failed drop failing a passing run as well. Before run it starts what the test
// binary's startPlans entry names, except when listing tests. A build it started that is still
// running when run returns is interrupted, as a terminal's interrupt stops go build (it ends the
// step it is in and removes its work directory), and waited for before the directory is removed:
// a run whose tests needed none of its commands does not wait out their builds.
//
// It takes run rather than *testing.M so a package that has a TestMain of its own composes the
// two:
//
//	func TestMain(m *testing.M) { os.Exit(testbuild.Main(func() int { return testnats.Main(m) })) }
func Main(run func() int) int {
	if !flag.Parsed() {
		flag.Parse()
	}
	shared.main = true
	var plan startPlan
	if os.Getenv(parentProcessEnv) == "" {
		if err := os.Setenv(parentProcessEnv, fmt.Sprint(os.Getpid())); err != nil {
			fmt.Fprintf(os.Stderr, "testbuild: mark the top-level test process: %v\n", err)
			return 1
		}
		if flag.Lookup("test.list").Value.String() == "" {
			plan = startPlans[testBinary()]
		}
	}
	code := dispatchTemplate.Main("dispatch_scratch", migrateDispatchTemplate, func() int {
		defer startPlanned(plan)()
		return run()
	})
	shared.mu.Lock()
	stop := shared.stopPrebuilds
	shared.mu.Unlock()
	if stop != nil {
		stop()
	}
	shared.prebuilding.Wait()
	shared.mu.Lock()
	dir := shared.dir
	shared.mu.Unlock()
	if dir == "" {
		return code
	}
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintf(os.Stderr, "testbuild: remove the build directory %s: %v\n", dir, err)
		if code == 0 {
			code = 1
		}
	}
	return code
}

// memo is command's build, the same one for every caller of this process.
func memo(command string) *build {
	shared.mu.Lock()
	defer shared.mu.Unlock()
	return memoLocked(command)
}

// memoLocked is memo for a caller that holds shared.mu.
func memoLocked(command string) *build {
	if shared.builds == nil {
		shared.builds = map[string]*build{}
	}
	if shared.builds[command] == nil {
		shared.builds[command] = &build{}
	}
	return shared.builds[command]
}

// buildEnvoy builds command into the process's build directory, reading the checkout to build, the
// go command and its environment from the process as it stands (goBuild).
func buildEnvoy(command string) (string, error) {
	module, err := envoyModule()
	if err != nil {
		return "", err
	}
	dir, err := buildDir()
	if err != nil {
		return "", err
	}
	return goBuild(context.Background(), []string{"go"}, module, dir, nil, command)
}

// goBuild runs `go build` of command in module into dir and logs one line naming it and how long
// it took: a run that logs two of one command has lost the memoisation this package exists for.
// argv is the go command, with what runs it before it (nice), and environ its environment, nil for
// the process's own as it stands. ctx's end interrupts the build as a terminal's interrupt does:
// go build ends the step it is in, removes its work directory and exits.
func goBuild(ctx context.Context, argv []string, module, dir string, environ []string, command string) (string, error) {
	binary := filepath.Join(dir, path.Base(command))
	started := time.Now()
	args := append(slices.Clip(argv[1:]), "build", "-C", module, "-o", binary, command)
	build := exec.CommandContext(ctx, argv[0], args...)
	if environ == nil {
		environ = os.Environ()
	}
	// Main owns this directory and waits for every build before removing it, including work a
	// stopped go build leaves behind. Never leave build work in a test child's private TMPDIR.
	build.Env = append(slices.Clip(environ), "GOTMPDIR="+dir)
	build.Cancel = func() error { return build.Process.Signal(os.Interrupt) }
	if output, err := build.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build %s in %s: %v\n%s", command, module, err, output)
	}
	fmt.Fprintf(os.Stderr, "testbuild: built %s in %s\n", command, time.Since(started).Round(time.Millisecond))
	return binary, nil
}

// buildDir is the one directory this process builds into, made on first use.
func buildDir() (string, error) {
	shared.mu.Lock()
	defer shared.mu.Unlock()
	if shared.dir != "" {
		return shared.dir, nil
	}
	dir, err := os.MkdirTemp("", "legion-testbuild")
	if err != nil {
		return "", fmt.Errorf("make the build directory: %w", err)
	}
	shared.dir = dir
	return dir, nil
}

// envoyModule is the packages/envoy of RootEnv's checkout, or of the one holding the test's
// working directory.
func envoyModule() (string, error) {
	root := os.Getenv(RootEnv)
	if root == "" {
		dir, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("read the working directory: %w", err)
		}
		for {
			if _, err := os.Stat(filepath.Join(dir, "packages", "envoy", "go.mod")); err == nil {
				root = dir
				break
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				return "", fmt.Errorf("no packages/envoy/go.mod above the working directory; set %s to the checkout to build", RootEnv)
			}
			dir = parent
		}
	}
	module, err := filepath.Abs(filepath.Join(root, "packages", "envoy"))
	if err != nil {
		return "", fmt.Errorf("resolve the envoy module: %w", err)
	}
	return module, nil
}
