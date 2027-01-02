package testbuild

import (
	"debug/buildinfo"
	"errors"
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
	"github.com/sjawhar/envoy/testgo"
)

const RootEnv = "LEGION_E2E_REPO_ROOT"

const PrebuiltEnv = "LEGION_E2E_PREBUILT_ENVOY"

const (
	dispatchCommand = "./cmd/dispatch"
	dispatchTestTag = "testhooks"
)

var shared struct {
	main bool

	mu     sync.Mutex
	dir    string
	builds map[string]*build
}

type build struct {
	once sync.Once
	path string
	err  error
}

func EnvoyBinary(t testing.TB, command string) string {
	t.Helper()
	if !shared.main {
		t.Fatal("testbuild.EnvoyBinary needs the package's TestMain to be: func TestMain(m *testing.M) { os.Exit(testbuild.Main(func() int { return testwait.Run(m) })) }")
	}
	built := memo(command)
	built.once.Do(func() { built.path, built.err = buildEnvoy(command) })
	if built.err != nil {
		t.Fatal(built.err)
	}
	return built.path
}

func Dir() (string, error) {
	if !shared.main {
		return "", errors.New("testbuild.Dir needs the package's TestMain to be: func TestMain(m *testing.M) { os.Exit(testbuild.Main(m.Run)) }")
	}
	return buildDir()
}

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

func buildEnvoy(command string) (string, error) {
	if binary, configured, err := bazelBinary(command, os.Getenv); configured {
		if err != nil {
			return "", err
		}
		fmt.Fprintf(os.Stderr, "testbuild: took %s from Bazel runfiles\n", command)
		return binary, nil
	}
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
	switch command {
	case dispatchCommand:
		args = append(args, "-tags", dispatchTestTag)
	case "./internal/testnats/cmd/natsd", "./internal/testnats/cmd/fixturebuckets":
		stamp, err := NATSServerStamp(module)
		if err != nil {
			return "", fmt.Errorf("build %s: %w", command, err)
		}
		args = append(args, stamp...)
	}
	build := exec.Command("go", append(args, command)...)
	if _, err := testgo.Output(build); err != nil {
		return "", fmt.Errorf("build %s in %s: %v", command, module, err)
	}
	fmt.Fprintf(os.Stderr, "testbuild: built %s in %s\n", command, time.Since(started).Round(time.Millisecond))
	return binary, nil
}

// NATSServerStamp returns the go flags of the stamp rule in the Envoy module at module. A tree from
// before the rule, which LEGION_E2E_REPO_ROOT may name, holds no helper and takes no flags.
func NATSServerStamp(module string) ([]string, error) {
	helper := filepath.Join(module, "scripts", "nats-server-stamp.sh")
	if _, err := os.Stat(helper); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	out, err := exec.Command("bash", helper).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("%s: %w: %s", helper, err, strings.TrimSpace(string(exit.Stderr)))
		}
		return nil, fmt.Errorf("%s: %w", helper, err)
	}
	return strings.Split(strings.TrimSpace(string(out)), "\n"), nil
}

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

func builtWithTesthooks(info *debug.BuildInfo) bool {
	for _, setting := range info.Settings {
		if setting.Key == "-tags" && slices.Contains(strings.Split(setting.Value, ","), dispatchTestTag) {
			return true
		}
	}
	return false
}

func bazelBinary(command string, getenv func(string) string) (string, bool, error) {
	if getenv("LEGION_TEST_BUILD_BAZEL") == "" {
		return "", false, nil
	}
	if root := getenv(RootEnv); root != "" && !ownTree(root, getenv("TEST_TMPDIR")) {
		return "", true, fmt.Errorf("%s selects the checkout %s, but Bazel uses binaries from its own tree; run the live proof outside Bazel, or name the test's own copy of its files under TEST_TMPDIR", RootEnv, root)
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
	case "./cmd/role-service":
		variable = "LEGION_TEST_BUILD_ROLE_SERVICE"
	case "./cmd/dev-oidc-issuer":
		variable = "LEGION_TEST_BUILD_OIDC_ISSUER"
	case "./cmd/merge-window":
		variable = "LEGION_TEST_BUILD_MERGE_WINDOW"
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

func ownTree(root, tmp string) bool {
	if tmp == "" || !filepath.IsAbs(root) {
		return false
	}
	relative, err := filepath.Rel(filepath.Clean(tmp), filepath.Clean(root))
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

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

var dispatchDocuments sync.Map

// DispatchDocument renders Dispatch's OpenAPI document name (v2 or internal) from the Envoy module
// of this checkout, as `bun run gen:api` in packages/contracts does, once per test binary. A test
// outside Bazel reads it, so it checks this revision's document and never a copy an earlier build
// left in packages/contracts/generated.
func DispatchDocument(name string) ([]byte, error) {
	render, _ := dispatchDocuments.LoadOrStore(name, sync.OnceValues(func() ([]byte, error) {
		module, err := envoyModule()
		if err != nil {
			return nil, err
		}
		return testgo.Output(exec.Command("go", "run", "-C", module, dispatchCommand, "openapi", "--document", name, "--out", "-"))
	}))
	return render.(func() ([]byte, error))()
}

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

func envoyModule() (string, error) {
	root := os.Getenv(RootEnv)
	if root == "" {
		dir, err := testcheckout.Find()
		if err != nil {
			return "", err
		}
		for !envoyCheckout(dir) {
			parent := filepath.Dir(dir)
			if parent == dir {
				return "", fmt.Errorf("no checkout of Envoy's sources (packages/envoy/go.mod, or a go.mod beside packages/envoy/cmd/dispatch) above the working directory; set %s to the checkout to build", RootEnv)
			}
			dir = parent
		}
		root = dir
	}
	module, err := filepath.Abs(filepath.Join(root, "packages", "envoy"))
	if err != nil {
		return "", fmt.Errorf("resolve the envoy module: %w", err)
	}
	return module, nil
}

func envoyCheckout(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, "packages", "envoy", "go.mod")); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, "packages", "envoy", "cmd", "dispatch"))
	return err == nil && info.IsDir()
}

func ProvisionFixtureBuckets(t testing.TB, natsURL string, flags ...string) {
	t.Helper()
	ProvisionFixtureBucketsAs(t, natsURL, "", flags...)
}

// ProvisionFixtureBucketsAs provisions them on a server that takes no login but one of its users': seedFile names the
// file of that user's seed.
func ProvisionFixtureBucketsAs(t testing.TB, natsURL, seedFile string, flags ...string) {
	t.Helper()
	command := exec.Command(EnvoyBinary(t, "./internal/testnats/cmd/fixturebuckets"), append([]string{"-url", natsURL}, flags...)...)
	if seedFile != "" {
		command.Env = append(os.Environ(), "FIXTUREBUCKETS_NKEY_SEED_FILE="+seedFile)
	}
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("fixturebuckets could not provision %s with the operator-managed buckets: %v\n%s", natsURL, err, output)
	}
}
