// Package testbuild builds a command of this checkout's envoy module once per test process,
// however many of a package's tests run it. A `go build` of cmd/dispatch is seconds on a warm
// build cache and most of a minute on a cold one, and the tests that run a real Dispatch or a real
// listener paid it once each.
//
// It is an ordinary package rather than a _test.go file so every test package can import it; Go
// cannot share test-only code across packages. The binaries go into one directory of the process,
// which Main removes: a test's own temporary directory is gone before the next test runs.
package testbuild

import (
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
)

// RootEnv names the checkout whose packages/envoy is built. A driver that runs one checkout's
// tests against another's sources sets it (internal/daemon's handoff records live proof); unset,
// the checkout the test runs in is built.
const RootEnv = "LEGION_E2E_REPO_ROOT"

// PrebuiltEnv names a directory of commands built elsewhere, one file per command named for the
// command's last path element (dispatch, listener): a live proof run in a box that may not compile
// the envoy module (an issue pod) builds them in a build Job and names where it fetched them.
// Unset, every command is built here.
const PrebuiltEnv = "LEGION_E2E_PREBUILT_ENVOY"

// shared is this test process's build directory and the build of each command. Main sets main
// before the package's tests run; EnvoyBinary refuses to run without it, since only Main removes
// the directory.
var shared struct {
	main bool

	mu     sync.Mutex
	dir    string
	builds map[string]*build
}

// build is one command's binary, built on first use.
type build struct {
	once sync.Once
	path string
	err  error
}

// EnvoyBinary is the path of the envoy module's command — "./cmd/dispatch", "./cmd/listener" —
// built once per test process and gone when the process ends.
func EnvoyBinary(t testing.TB, command string) string {
	t.Helper()
	if !shared.main {
		t.Fatal("testbuild.EnvoyBinary needs the package's TestMain to be: func TestMain(m *testing.M) { os.Exit(testbuild.Main(m.Run)) }")
	}
	built := memo(command)
	built.once.Do(func() { built.path, built.err = buildEnvoy(command) })
	if built.err != nil {
		t.Fatal(built.err)
	}
	return built.path
}

// Main runs a package's tests and removes the directory their binaries were built into, answering
// run's code — 1 instead of 0 when the removal failed, so a directory left behind is a red run.
//
// It takes run rather than *testing.M so a package that has a TestMain of its own composes the
// two:
//
//	func TestMain(m *testing.M) { os.Exit(testbuild.Main(func() int { return testnats.Main(m) })) }
func Main(run func() int) int {
	shared.main = true
	code := run()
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
	if shared.builds == nil {
		shared.builds = map[string]*build{}
	}
	if shared.builds[command] == nil {
		shared.builds[command] = &build{}
	}
	return shared.builds[command]
}

// buildEnvoy builds command into the process's build directory and logs one line naming it and
// how long it took: a run that logs two of one command has lost the memoisation this package
// exists for.
func buildEnvoy(command string) (string, error) {
	// A run that may not compile in its own box (an issue pod's memory rules) builds each command in
	// a build Job and names the directory it fetched them into (PrebuiltEnv); a command found there
	// is taken as built.
	if prebuilt := os.Getenv(PrebuiltEnv); prebuilt != "" {
		binary := filepath.Join(prebuilt, path.Base(command))
		if info, err := os.Stat(binary); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			fmt.Fprintf(os.Stderr, "testbuild: took %s from %s (%s)\n", command, prebuilt, PrebuiltEnv)
			return binary, nil
		}
		return "", fmt.Errorf("%s names %s, which holds no executable %s", PrebuiltEnv, prebuilt, path.Base(command))
	}
	module, err := envoyModule()
	if err != nil {
		return "", err
	}
	dir, err := buildDir()
	if err != nil {
		return "", err
	}
	binary := filepath.Join(dir, path.Base(command))
	started := time.Now()
	build := exec.Command("go", "build", "-C", module, "-o", binary, command)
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
		dir, err := testcheckout.Find()
		if err != nil {
			return "", err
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

// fixtureMaxBytesCap is the largest byte limit a row keeps on a server ProvisionFixtureBuckets
// provisions (fixturebuckets -max-bytes-cap), 256 MiB. The package's NATS containers, the external
// LEGION_TEST_NATS_URL and the rig's nats-server set no file store limit, so each reserves the
// rows' byte limits from 75% of its disk's free space, which the table's own limits exceed, and
// nats-server refuses a store whose limit it cannot reserve; natsd's 1 TiB holds them either way.
// Each test holds its server alone (testnats.URL), so one table's reservations are all it holds.
const fixtureMaxBytesCap = 256 << 20

// FixtureOption is a flag of the fixturebuckets run ProvisionFixtureBuckets makes.
type FixtureOption func(args []string) []string

// FixtureSessionMaxAge applies the table for the session age d (-session-max-age), the table's one
// input, in place of its 2 hours: the session bucket keeps a registration record for d. A listener
// no longer writes the age, so a test that wants one gives it here, before the listener starts.
func FixtureSessionMaxAge(d time.Duration) FixtureOption {
	return func(args []string) []string { return append(args, "-session-max-age", d.String()) }
}

// FixtureSeedFile provisions the server as the user whose nkey seed the file at path holds
// (-seed-file): a server with users is provisioned by one that may make and update every store, an
// admin, never the listener's own user.
func FixtureSeedFile(path string) FixtureOption {
	return func(args []string) []string { return append(args, "-seed-file", path) }
}

// ProvisionFixtureBuckets runs envoy's fixturebuckets command, built once per test process
// (EnvoyBinary), on the NATS server at natsURL, with each option's flag: it applies the topology
// table there, every row's byte limit under fixtureMaxBytesCap, at the server's count of copies,
// and marks the server as a fixture's. No listener creates a store it opens, so a test's own server
// is given them before a listener starts on it. The command applies the table on every run, which
// changes nothing of a server it already provisioned with the same options.
func ProvisionFixtureBuckets(t testing.TB, natsURL string, options ...FixtureOption) {
	t.Helper()
	binary := EnvoyBinary(t, "./internal/testnats/cmd/fixturebuckets")
	args := []string{"-url", natsURL, "-max-bytes-cap", fmt.Sprint(fixtureMaxBytesCap)}
	for _, option := range options {
		args = option(args)
	}
	if output, err := exec.Command(binary, args...).CombinedOutput(); err != nil {
		t.Fatalf("fixturebuckets could not apply the topology table to %s: %v\n%s", natsURL, err, output)
	}
}
