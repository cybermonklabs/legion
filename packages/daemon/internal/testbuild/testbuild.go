// Package testbuild builds a command of this checkout's envoy module once per test process,
// however many of a package's tests run it. A `go build` of cmd/dispatch is seconds on a warm
// build cache and most of a minute on a cold one, and the tests that run a real Dispatch or a real
// listener paid it once each. A package whose tests run such a command can start its builds as the
// process starts (Prebuild), so the first test that needs one does not make it on its own clock.
//
// It is an ordinary package rather than a _test.go file so every test package can import it; Go
// cannot share test-only code across packages. The binaries go into one directory of the process,
// which Main removes: a test's own temporary directory is gone before the next test runs.
package testbuild

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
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
// the directory. prebuilding is Prebuild's builds while they run, under the context prebuilds,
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
	// planned is the build Prebuild readied for the command before any test ran, nil for a
	// command it was not handed. Whichever caller reaches once first runs it, so the build reads
	// what Prebuild read of the process, whoever starts it.
	planned func() (string, error)
}

// make builds command once: its planned build where Prebuild readied one, else as the process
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
	binary, err := Built(command)
	if err != nil {
		t.Fatal(err)
	}
	return binary
}

// Built is EnvoyBinary for a caller that has no test of its own to fail, such as the migration of
// a template database that runs before any test does: command's binary, waited for where its build
// is under way and built where none is, or the build's error.
func Built(command string) (string, error) {
	if !shared.main {
		return "", errors.New("testbuild.Built needs the package's TestMain to run the package's tests inside testbuild.Main")
	}
	built := memo(command)
	built.make(command)
	return built.path, built.err
}

// Prebuild starts building each command in the background, one after another in the order given,
// each on the one build of the process that EnvoyBinary waits on: a test that needs one finds it
// built, or waits for the build already under way, rather than starting it in its parallel slot
// while every other test that needs it waits behind. A package's TestMain calls it inside Main's
// run, before m.Run, so the builds overlap the tests that run first and need none.
//
// It reads now, before any test runs, what a build reads of the process: the checkout it builds
// (RootEnv, else the working directory), the build directory, the go command and the environment it
// runs in. A serial test may change the process's environment or working directory (t.Setenv,
// t.Chdir) while a build is still to start, and a build must not read that. Where it cannot read
// them it starts nothing, and the first test that needs a command builds it and reports the error.
// The builds run at a low CPU priority (nice) where the machine has nice: the serial tests that run
// beside them, some of which hold a wall-clock bound, keep the CPU they need, and the builds take
// what is left. A build still running when the run ends is stopped by Main.
func Prebuild(commands ...string) {
	if !shared.main {
		panic("testbuild.Prebuild runs inside testbuild.Main's run, which removes what it builds")
	}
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

// Main runs a package's tests and removes the directory their binaries were built into, answering
// run's code — 1 instead of 0 when the removal failed, so a directory left behind is a red run.
// A build Prebuild started that is still running when run returns is interrupted, as a terminal's
// interrupt stops go build (it ends the step it is in and removes its work directory), and waited
// for before the directory is removed: a run whose tests needed none of its commands does not wait
// out their builds.
//
// It takes run rather than *testing.M so a package that has a TestMain of its own composes the
// two:
//
//	func TestMain(m *testing.M) { os.Exit(testbuild.Main(func() int { return testnats.Main(m) })) }
func Main(run func() int) int {
	shared.main = true
	code := run()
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
	build.Env = environ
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
