// Package pulumitest is the components' test harness. Its mock engine (Mocks, mocks.go) records
// what a component registers under pulumi.WithMocks or the plugin's in-process Construct. The rest
// is the live tests': it runs the pulumi CLI on Pulumi YAML programs that use the envoy-infra
// plugin (Plugin), each stack on a file backend of its own in a temporary directory, under a
// PULUMI_HOME the test binary makes for itself.
package pulumitest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testgo"
)

// localRun is how to run the live tests by hand, from the repository root.
const localRun = "From the repository root, build the listener image, then the held-port image the " +
	"live tests run on top of it, and fetch the docker provider plugin v" + DockerPluginVersion +
	", whose address and SHA-256 the `pulumi-docker` row of .github/ci-tools.yaml pins. That fetch " +
	"reads the row with .github/scripts/ci-tools.sh, which parses the manifest with python3 and " +
	"PyYAML, so this machine needs both:\n" +
	"  docker buildx build --load -t legion-envoy-smoke:local -f packages/envoy/docker/Dockerfile .\n" +
	"  docker buildx build --load --build-arg BASE=legion-envoy-smoke:local " +
	"-t legion-envoy-smoke-heldport:local -f packages/envoy/infra/host/heldportwrapper/Dockerfile .\n" +
	"  bash -c '. .github/scripts/ci-tools.sh && ci_tools_fetch pulumi-docker /tmp/" +
	dockerPluginTarball + "'\n" +
	"then, in packages/envoy/infra, with the pulumi CLI on PATH:\n" +
	"  ENVOY_SMOKE_HELD_PORT_IMAGE=legion-envoy-smoke-heldport:local " +
	"ENVOY_INFRA_DOCKER_PLUGIN=/tmp/" + dockerPluginTarball + " " +
	"go test -count=1 -tags pulumilive -v -timeout 15m ./host/\n" +
	"-count=1 because go's test cache cannot see the image behind a fixed tag, and would " +
	"replay a cached PASS against an image that had since changed. In CI, a test-x86_64 leg of " +
	".github/workflows/ci.yaml builds both images (//packages/envoy:smoke_image and " +
	"//packages/envoy/infra/host/heldportwrapper:heldport_image), fetches the plugin " +
	"(.github/actions/install-docker-plugin) and runs the tests as " +
	"//packages/envoy/infra/host:host_pulumilive_test."

// DockerPluginVersion is the docker provider plugin the live programs pin, and so the version of
// the tarball DockerPluginEnv names. The `pulumi-docker` row of .github/ci-tools.yaml carries that
// same version, and .github/scripts/check-ci-tools.sh refuses the two when they disagree, so the
// tarball CI fetches from the row is of the version this constant pins.
const DockerPluginVersion = "4.11.0"

// dockerPluginTarball is the linux/amd64 tarball of DockerPluginVersion, as the docker provider's
// release names it.
const dockerPluginTarball = "pulumi-resource-docker-v" + DockerPluginVersion + "-linux-amd64.tar.gz"

// HeldPortImage returns ENVOY_SMOKE_HELD_PORT_IMAGE, the already-built image a live test runs: the
// smoke image with host/heldportwrapper as its envoy-listener, which serves on the socket HoldPort
// holds for the container's port. Unset, it fails the test at once and prints the build commands:
// a build inside go test spends the test's deadline (LEGION-361), so no live test ever builds an
// image itself.
func HeldPortImage(t testing.TB) string {
	t.Helper()
	image := os.Getenv("ENVOY_SMOKE_HELD_PORT_IMAGE")
	if image == "" {
		t.Fatal("ENVOY_SMOKE_HELD_PORT_IMAGE is unset, and this test never builds the image itself.\n" + localRun)
	}
	return image
}

// DockerPluginEnv names the docker provider plugin tarball, DockerPluginVersion for this machine's
// platform, that the test binary installs into its own PULUMI_HOME. The live programs pin that
// version, so the CLI loads it from there and never downloads a plugin itself.
const DockerPluginEnv = "ENVOY_INFRA_DOCKER_PLUGIN"

var (
	mainRuns   bool
	homeOnce   sync.Once
	home       string
	homeErr    error
	pluginOnce sync.Once
	pluginPath string
	pluginDir  string
	pluginErr  error
)

// Main runs the package's tests, then removes the PULUMI_HOME they shared and the plugin build,
// where the test binary made one, and returns the exit code. A package whose tests use NewCLI or
// Plugin calls it from TestMain: os.Exit(pulumitest.Main(m)).
func Main(m *testing.M) int {
	mainRuns = true
	code := testwait.Run(m)
	for _, shared := range []struct{ what, dir string }{{"PULUMI_HOME", home}, {"plugin build", pluginDir}} {
		if shared.dir == "" {
			continue
		}
		if err := os.RemoveAll(shared.dir); err != nil {
			fmt.Fprintf(os.Stderr, "remove the tests' %s %s: %v\n", shared.what, shared.dir, err)
			if code == 0 {
				code = 1
			}
		}
	}
	return code
}

// requireMain fails the test when no TestMain calls Main, which removes what the tests share.
func requireMain(t testing.TB) {
	t.Helper()
	if !mainRuns {
		t.Fatal("pulumitest: call os.Exit(pulumitest.Main(m)) from the package's TestMain, " +
			"which removes the PULUMI_HOME and the plugin build the tests share")
	}
}

// pulumiHome returns the test binary's PULUMI_HOME, made on first use with the docker plugin
// DockerPluginEnv names installed. It fails the test when that input is unset or the install
// fails, and when no TestMain calls Main, which removes the home.
func pulumiHome(t testing.TB) string {
	t.Helper()
	requireMain(t)
	homeOnce.Do(func() { home, homeErr = newHome() })
	if homeErr != nil {
		t.Fatal(homeErr)
	}
	return home
}

// newHome makes a temporary PULUMI_HOME and installs the docker plugin into it. It refuses a
// tarball whose name is not of DockerPluginVersion before it makes anything, and returns the
// directory even when the install fails, so Main removes it.
func newHome() (string, error) {
	tarball := os.Getenv(DockerPluginEnv)
	if tarball == "" {
		return "", errors.New(DockerPluginEnv + " is unset: it names the docker provider plugin " +
			"tarball the tests install, so the pulumi CLI never downloads one unchecked.\n" + localRun)
	}
	if !strings.Contains(filepath.Base(tarball), "-v"+DockerPluginVersion+"-") {
		return "", fmt.Errorf("%s=%s is not the docker provider plugin v%s the live programs pin, so the "+
			"pulumi CLI would download that one unchecked.\n%s", DockerPluginEnv, tarball, DockerPluginVersion, localRun)
	}
	dir, err := os.MkdirTemp("", "envoy-infra-pulumi-home-")
	if err != nil {
		return "", fmt.Errorf("make the tests' PULUMI_HOME: %w", err)
	}
	install := exec.Command("pulumi", "plugin", "install", "resource", "docker", "v"+DockerPluginVersion, "--file", tarball)
	install.Env = append(os.Environ(), "PULUMI_HOME="+dir, "PULUMI_SKIP_UPDATE_CHECK=true")
	if out, err := install.CombinedOutput(); err != nil {
		return dir, fmt.Errorf("install the docker plugin from %s=%s: %v\n%s", DockerPluginEnv, tarball, err, out)
	}
	return dir, nil
}

// PluginName is the plugin binary's file name, which Pulumi looks for in a plugin directory.
const PluginName = "pulumi-resource-envoy-infra"

// pluginRunfile is the plugin a live test target holds in its data, as a path from the root of its
// runfiles' workspace: the file of
// //packages/envoy/infra/cmd/pulumi-resource-envoy-infra:pulumi-resource-envoy-infra-live.
const pluginRunfile = "packages/envoy/infra/cmd/pulumi-resource-envoy-infra/live/" + PluginName

// Plugin returns the path of the plugin binary all the test binary's tests share: a program only
// reads the binary through its plugin path, and nothing writes beside it. Under Bazel
// ($TEST_SRCDIR is set) it is the target's runfile pluginRunfile, which Bazel built, and a missing
// or unrunnable one fails the test. Outside Bazel the test binary builds the plugin from this
// module on its first call, into a directory of its own, which Main removes.
func Plugin(t testing.TB) string {
	t.Helper()
	requireMain(t)
	pluginOnce.Do(func() {
		if os.Getenv("TEST_SRCDIR") != "" {
			pluginPath, pluginErr = runfilePlugin()
			return
		}
		pluginDir, pluginErr = buildPlugin()
		pluginPath = filepath.Join(pluginDir, PluginName)
	})
	if pluginErr != nil {
		t.Fatal(pluginErr)
	}
	return pluginPath
}

// runfilePlugin returns the path of pluginRunfile, or why it is no executable file. Main leaves it
// in place: it is a link into Bazel's output tree.
func runfilePlugin() (string, error) {
	path := testcheckout.Runfile(pluginRunfile)
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("the envoy-infra plugin of the live tests: %w\n%s", err, pluginTarget)
	}
	if !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return "", fmt.Errorf("the envoy-infra plugin of the live tests, %s, is not an executable file (mode %s)\n%s",
			path, info.Mode(), pluginTarget)
	}
	return path, nil
}

// pluginTarget says where a live test target's plugin comes from, for each refusal of its runfile.
const pluginTarget = "Under Bazel the test target's data holds " +
	"//packages/envoy/infra/cmd/pulumi-resource-envoy-infra:pulumi-resource-envoy-infra-live, " +
	"and the test never builds the plugin itself"

// buildPlugin builds the plugin into a temporary directory, from the test's working directory,
// its package's directory under go test. It returns the directory even when the build fails, so
// Main removes it.
func buildPlugin() (string, error) {
	dir, err := os.MkdirTemp("", "envoy-infra-plugin-")
	if err != nil {
		return "", fmt.Errorf("make the plugin's directory: %w", err)
	}
	build := exec.Command("go", "build", "-ldflags", "-X main.version=0.0.1", "-o", filepath.Join(dir, PluginName),
		"github.com/sjawhar/envoy/infra/cmd/pulumi-resource-envoy-infra")
	if _, err := testgo.Output(build); err != nil {
		return dir, fmt.Errorf("build the plugin: %v", err)
	}
	return dir, nil
}

// CLI runs pulumi in one directory, on a file backend of its own.
type CLI struct {
	t   testing.TB
	dir string
	env []string
}

// NewCLI returns a CLI that runs pulumi in dir with the caller's environment plus the test
// binary's PULUMI_HOME, a file backend in a temporary directory, the test passphrase, and no
// update check.
func NewCLI(t testing.TB, dir string) *CLI {
	t.Helper()
	return &CLI{t: t, dir: dir, env: append(os.Environ(),
		"PULUMI_HOME="+pulumiHome(t),
		"PULUMI_BACKEND_URL=file://"+t.TempDir(),
		"PULUMI_CONFIG_PASSPHRASE=test",
		"PULUMI_SKIP_UPDATE_CHECK=true",
	)}
}

// Run runs pulumi with args and returns its stdout, failing the test with its stderr and stdout
// when it exits non-zero.
func (c *CLI) Run(args ...string) string {
	c.t.Helper()
	stdout, stderr, err := c.exec(args...)
	if err != nil {
		c.t.Fatalf("pulumi %s: %v\nstderr:\n%s\nstdout:\n%s", strings.Join(args, " "), err, stderr, stdout)
	}
	return stdout
}

func (c *CLI) exec(args ...string) (string, string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("pulumi", args...)
	cmd.Dir = c.dir
	cmd.Env = c.env
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

// Stack is the stack "test" of a Pulumi YAML project that loads the plugin from a local path.
type Stack struct {
	*CLI
	project string
	plugin  string
}

// stackName is every Stack's stack.
const stackName = "test"

// NewStack creates the stack of a project named project, whose programs load the plugin binary
// plugin, and destroys whatever the stack holds when the test ends.
func NewStack(t testing.TB, plugin, project string) *Stack {
	t.Helper()
	s := &Stack{CLI: NewCLI(t, t.TempDir()), project: project, plugin: plugin}
	s.SetProgram(map[string]any{})
	s.Run("stack", "init", stackName, "--non-interactive")
	t.Cleanup(func() {
		if stdout, stderr, err := s.exec(s.args("destroy", "--yes", "--skip-preview")...); err != nil {
			t.Errorf("destroy the stack at the end of the test: %v\nstderr:\n%s\nstdout:\n%s", err, stderr, stdout)
		}
	})
	return s
}

// SetProgram writes the project's Pulumi.yaml with the program's top-level sections (resources,
// outputs) after the project's name, runtime and plugin path. It is written as JSON, which YAML
// reads, so no value needs quoting by hand.
func (s *Stack) SetProgram(program map[string]any) {
	s.t.Helper()
	project := map[string]any{
		"name":    s.project,
		"runtime": "yaml",
		"plugins": map[string]any{"providers": []any{
			map[string]any{"name": "envoy-infra", "path": filepath.Dir(s.plugin)},
		}},
	}
	maps.Copy(project, program)
	b, err := json.MarshalIndent(project, "", "  ")
	if err != nil {
		s.t.Fatalf("render Pulumi.yaml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, "Pulumi.yaml"), b, 0o600); err != nil {
		s.t.Fatalf("write Pulumi.yaml: %v", err)
	}
}

// URN returns the URN of the resource name of type typ in this stack: a root-level resource's
// type, or a child's written <parent type>$<type>.
func (s *Stack) URN(typ, name string) string {
	return "urn:pulumi:" + stackName + "::" + s.project + "::" + typ + "::" + name
}

func (s *Stack) args(args ...string) []string {
	return append(args, "--stack", stackName, "--non-interactive")
}

// Up applies the program.
func (s *Stack) Up() {
	s.t.Helper()
	s.Run(s.args("up", "--yes", "--skip-preview")...)
}

// Destroy destroys every resource of the stack.
func (s *Stack) Destroy() {
	s.t.Helper()
	s.Run(s.args("destroy", "--yes", "--skip-preview")...)
}

// Step is one step of a preview: the operation and the resource it applies to.
type Step struct {
	Op  string `json:"op"`
	URN string `json:"urn"`
}

// Preview previews the program, unchanged resources included, and returns its steps.
func (s *Stack) Preview() []Step {
	s.t.Helper()
	out := s.Run(s.args("preview", "--json", "--show-sames")...)
	var preview struct {
		Steps []Step `json:"steps"`
	}
	if err := json.Unmarshal([]byte(out), &preview); err != nil {
		s.t.Fatalf("parse pulumi preview --json: %v\n%s", err, out)
	}
	return preview.Steps
}

// Resource is one resource of an exported deployment.
type Resource struct {
	URN      string `json:"urn"`
	Type     string `json:"type"`
	Provider string `json:"provider"` // <provider URN>::<provider ID>
}

// Export returns the resources of the stack's deployment.
func (s *Stack) Export() []Resource {
	s.t.Helper()
	out := s.Run("stack", "export", "--stack", stackName)
	var export struct {
		Deployment struct {
			Resources []Resource `json:"resources"`
		} `json:"deployment"`
	}
	if err := json.Unmarshal([]byte(out), &export); err != nil {
		s.t.Fatalf("parse pulumi stack export: %v\n%s", err, out)
	}
	return export.Deployment.Resources
}
