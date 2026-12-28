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
	"go test $(../scripts/nats-server-stamp.sh) -count=1 -tags pulumilive -v -timeout 15m ./host/\n" +
	"-count=1 because go's test cache cannot see the image behind a fixed tag. " +
	"Under Bazel, //packages/envoy/infra/host:host_pulumilive_test loads its own image and runs " +
	"the declared Go SDK, Pulumi CLI and provider plugins."

const DockerPluginVersion = "4.11.0"

const dockerPluginTarball = "pulumi-resource-docker-v" + DockerPluginVersion + "-linux-amd64.tar.gz"

func HeldPortImage(t testing.TB) string {
	t.Helper()
	image := os.Getenv("ENVOY_SMOKE_HELD_PORT_IMAGE")
	if image == "" {
		t.Fatal("ENVOY_SMOKE_HELD_PORT_IMAGE is unset, and this test never builds the image itself.\n" + localRun)
	}
	return image
}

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

func requireMain(t testing.TB) {
	t.Helper()
	if !mainRuns {
		t.Fatal("pulumitest: call os.Exit(pulumitest.Main(m)) from the package's TestMain, " +
			"which removes the PULUMI_HOME and the plugin build the tests share")
	}
}

func pulumiHome(t testing.TB) string {
	t.Helper()
	requireMain(t)
	homeOnce.Do(func() { home, homeErr = newHome() })
	if homeErr != nil {
		t.Fatal(homeErr)
	}
	return home
}

func Home(t testing.TB) string {
	t.Helper()
	return pulumiHome(t)
}

func newHome() (string, error) {
	source := os.Getenv(DockerPluginEnv)
	if source == "" {
		return "", errors.New(DockerPluginEnv + " is unset: it names the pinned Docker provider " +
			"that the tests install.\n" + localRun)
	}
	versionedName := filepath.Base(source)
	if runfiles := os.Getenv("TEST_SRCDIR"); runfiles != "" && !filepath.IsAbs(source) {
		source = filepath.Join(runfiles, source)
		versionedName = filepath.Base(filepath.Dir(source))
	}
	if !strings.Contains(versionedName, "-v"+DockerPluginVersion+"-") {
		return "", fmt.Errorf("%s=%s is not the Docker provider v%s the live programs pin.\n%s",
			DockerPluginEnv, source, DockerPluginVersion, localRun)
	}
	dir, err := os.MkdirTemp("", "envoy-infra-pulumi-home-")
	if err != nil {
		return "", fmt.Errorf("make the tests' PULUMI_HOME: %w", err)
	}
	install := exec.Command("pulumi", "plugin", "install", "resource", "docker", "v"+DockerPluginVersion, "--file", source)
	install.Env = append(os.Environ(), "PULUMI_HOME="+dir, "PULUMI_SKIP_UPDATE_CHECK=true")
	if out, err := install.CombinedOutput(); err != nil {
		return dir, fmt.Errorf("install the Docker provider from %s=%s: %v\n%s", DockerPluginEnv, source, err, out)
	}
	return dir, nil
}

const PluginName = "pulumi-resource-envoy-infra"

const pluginRunfile = "packages/envoy/infra/cmd/pulumi-resource-envoy-infra/live/" + PluginName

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

func runfilePlugin() (string, error) {
	return pluginAt(pluginRunfile)
}

func PluginAt(t testing.TB, runfile string) string {
	t.Helper()
	requireMain(t)
	path, err := pluginAt(runfile)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func pluginAt(runfile string) (string, error) {
	path := testcheckout.Runfile(runfile)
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

const pluginTarget = "Under Bazel the test target's data holds " +
	"//packages/envoy/infra/cmd/pulumi-resource-envoy-infra:pulumi-resource-envoy-infra-live, " +
	"and the test never builds the plugin itself"

func buildPlugin() (string, error) {
	pkg, err := testcheckout.Find()
	if err != nil {
		return "", err
	}
	stamp, err := testgo.Output(exec.Command("bash", filepath.Join(pkg, "../../scripts/nats-server-stamp.sh"), "-X main.version=0.0.1"))
	if err != nil {
		return "", fmt.Errorf("the flags of nats-server's stamp: %v", err)
	}
	dir, err := os.MkdirTemp("", "envoy-infra-plugin-")
	if err != nil {
		return "", fmt.Errorf("make the plugin's directory: %w", err)
	}
	args := append([]string{"build"}, strings.Split(strings.TrimSpace(string(stamp)), "\n")...)
	build := exec.Command("go", append(args, "-o", filepath.Join(dir, PluginName), "github.com/sjawhar/envoy/infra/cmd/pulumi-resource-envoy-infra")...)
	if _, err := testgo.Output(build); err != nil {
		return dir, fmt.Errorf("build the plugin: %v", err)
	}
	return dir, nil
}

type CLI struct {
	t   testing.TB
	dir string
	env []string
}

func NewCLI(t testing.TB, dir string) *CLI {
	t.Helper()
	return &CLI{t: t, dir: dir, env: append(os.Environ(),
		"PULUMI_HOME="+pulumiHome(t),
		"PULUMI_BACKEND_URL=file://"+t.TempDir(),
		"PULUMI_CONFIG_PASSPHRASE=test",
		"PULUMI_SKIP_UPDATE_CHECK=true",
	)}
}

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

type Stack struct {
	*CLI
	project string
	plugin  string
}

const stackName = "test"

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

func (s *Stack) URN(typ, name string) string {
	return "urn:pulumi:" + stackName + "::" + s.project + "::" + typ + "::" + name
}

func (s *Stack) args(args ...string) []string {
	return append(args, "--stack", stackName, "--non-interactive")
}

func (s *Stack) Up() {
	s.t.Helper()
	s.Run(s.args("up", "--yes", "--skip-preview")...)
}

func (s *Stack) Destroy() {
	s.t.Helper()
	s.Run(s.args("destroy", "--yes", "--skip-preview")...)
}

type Step struct {
	Op  string `json:"op"`
	URN string `json:"urn"`
}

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

type Resource struct {
	URN      string `json:"urn"`
	Type     string `json:"type"`
	Provider string `json:"provider"`
}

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
