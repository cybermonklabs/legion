// Package testbuild supplies commands from the Envoy module to daemon tests.
// Bazel tests can use declared executable runfiles; local Go tests build each
// command once per test process unless a prebuilt directory is supplied.
// Main removes the directory of locally built commands after the tests end.
package testbuild

import (
	"debug/buildinfo"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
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
// the envoy module (an issue pod) builds them in a build Job and names where it fetched them. Its
// dispatch must be the testhooks build (`go build -tags testhooks`), which prebuiltBinary reads from
// the binary's build settings. Unset, Bazel tests use declared runfiles when configured; local
// tests build the command.
const PrebuiltEnv = "LEGION_E2E_PREBUILT_ENVOY"

// dispatchCommand is the Dispatch server's command, which a test starts only as the test build:
// `go build -tags dispatchTestTag`, the build that holds the test hooks.
const (
	dispatchCommand = "./cmd/dispatch"
	dispatchTestTag = "testhooks"
)

// shared is this test process's build directory and the build of each command. Main sets main
// before the package's tests run; EnvoyBinary refuses to run without it, since only Main removes
// the directory.
var shared struct {
	main bool

	mu     sync.Mutex
	dir    string
	builds map[string]*build
}

// build is one command's binary, resolved on first use.
type build struct {
	once sync.Once
	path string
	err  error
}

// EnvoyBinary resolves an Envoy command once per test process. Locally built
// commands are removed when the process ends.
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

// buildEnvoy resolves a declared or prebuilt command, or builds it for a local run.
func buildEnvoy(command string) (string, error) {
	if binary, configured, err := bazelBinary(command, os.Getenv); configured {
		if err != nil {
			return "", err
		}
		fmt.Fprintf(os.Stderr, "testbuild: took %s from Bazel runfiles\n", command)
		return binary, nil
	}
	// A run that may not compile in its own box (an issue pod's memory rules) builds each command in
	// a build Job and names the directory it fetched them into (PrebuiltEnv); a command found there
	// is taken as built, but for a Dispatch built without testhooks (prebuiltBinary).
	if prebuilt := os.Getenv(PrebuiltEnv); prebuilt != "" {
		return prebuiltBinary(prebuilt, command)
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
	args := []string{"build", "-C", module, "-o", binary}
	if command == dispatchCommand {
		// A Dispatch server a test starts is the testhooks build, as every launcher of one builds it.
		args = append(args, "-tags", dispatchTestTag)
	}
	build := exec.Command("go", append(args, command)...)
	if output, err := build.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build %s in %s: %v\n%s", command, module, err, output)
	}
	fmt.Fprintf(os.Stderr, "testbuild: built %s in %s\n", command, time.Since(started).Round(time.Millisecond))
	return binary, nil
}

// prebuiltBinary is command's executable in prebuilt, PrebuiltEnv's directory. It refuses a
// Dispatch whose build settings, as `go version -m` prints them, do not hold the testhooks tag:
// such a server is the production build, which compiles out every test hook that builds only under
// the tag, so a test that starts it with the DISPATCH_TEST_* setting of such a hook would run
// against a binary without that hook.
func prebuiltBinary(prebuilt, command string) (string, error) {
	binary := filepath.Join(prebuilt, path.Base(command))
	if info, err := os.Stat(binary); err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return "", fmt.Errorf("%s names %s, which holds no executable %s", PrebuiltEnv, prebuilt, path.Base(command))
	}
	if command == dispatchCommand {
		info, err := buildinfo.ReadFile(binary)
		if err != nil || !builtWithTesthooks(info) {
			reason := "was built without -tags " + dispatchTestTag
			if err != nil {
				reason = fmt.Sprintf("has no build settings to read (%v)", err)
			}
			return "", fmt.Errorf("%s names %s, whose dispatch %s: build it in packages/envoy with `go build -tags %s -o %s %s`",
				PrebuiltEnv, prebuilt, reason, dispatchTestTag, binary, dispatchCommand)
		}
	}
	fmt.Fprintf(os.Stderr, "testbuild: took %s from %s (%s)\n", command, prebuilt, PrebuiltEnv)
	return binary, nil
}

// builtWithTesthooks reports whether info's -tags build setting names dispatchTestTag.
func builtWithTesthooks(info *debug.BuildInfo) bool {
	for _, setting := range info.Settings {
		if setting.Key == "-tags" && slices.Contains(strings.Split(setting.Value, ","), dispatchTestTag) {
			return true
		}
	}
	return false
}

// bazelBinary resolves commands declared by a Bazel test. Once enabled, a missing
// declaration is an error rather than a host build of undeclared source.
func bazelBinary(command string, getenv func(string) string) (string, bool, error) {
	if getenv("LEGION_TEST_BUILD_BAZEL") == "" {
		return "", false, nil
	}
	if getenv(RootEnv) != "" {
		return "", true, fmt.Errorf("%s selects a checkout, but Bazel uses binaries from its own tree; run the live proof outside Bazel", RootEnv)
	}
	if getenv(PrebuiltEnv) != "" {
		return "", true, fmt.Errorf("%s selects other binaries, but Bazel uses binaries from its own tree", PrebuiltEnv)
	}
	var variable string
	switch command {
	case "./cmd/dispatch":
		variable = "LEGION_TEST_BUILD_DISPATCH"
	case "./cmd/listener":
		variable = "LEGION_TEST_BUILD_LISTENER"
	case "./cmd/dev-oidc-issuer":
		variable = "LEGION_TEST_BUILD_OIDC_ISSUER"
	case "./internal/testnats/cmd/natsd":
		variable = "LEGION_TEST_BUILD_NATSD"
	case "./internal/testnats/cmd/fixturebuckets":
		variable = "LEGION_TEST_BUILD_FIXTUREBUCKETS"
	default:
		return "", true, fmt.Errorf("no Bazel runfile declared for %s", command)
	}
	root, relative := getenv("TEST_SRCDIR"), getenv(variable)
	if root == "" || relative == "" {
		return "", true, fmt.Errorf("Bazel runfile for %s requires TEST_SRCDIR and %s", command, variable)
	}
	binary, err := Runfile(root, relative)
	if err != nil {
		return "", true, fmt.Errorf("Bazel runfile for %s: %w", command, err)
	}
	return binary, true, nil
}

// Runfile is the executable file relative names under root, a Bazel test's TEST_SRCDIR: the two
// joined, refused where the file is missing, is no regular file or has no execute bit.
func Runfile(root, relative string) (string, error) {
	binary := filepath.Join(root, filepath.FromSlash(relative))
	info, err := os.Stat(binary)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return "", fmt.Errorf("%s is not an executable file", binary)
	}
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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// ProvisionFixtureBuckets runs Envoy's fixturebuckets command (EnvoyBinary) on
// the NATS server at natsURL, which then holds every bucket a listener copies.
// No listener creates one, so a test's own server is given them before a listener
// starts on it; the command leaves a server it already provisioned as it is.
func ProvisionFixtureBuckets(t testing.TB, natsURL string) {
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// ProvisionFixtureBuckets runs envoy's fixturebuckets command, built once per test process
// (EnvoyBinary), on the NATS server at natsURL, which then holds every bucket a listener copies.
// No listener creates one, so a test's own server is given them before a listener
// starts on it; the command leaves a server it already provisioned as it is.
func ProvisionFixtureBuckets(t testing.TB, natsURL string) {
=======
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
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
