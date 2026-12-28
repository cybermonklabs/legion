package pulumitest

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

const localRun = "From the repository root, fetch the docker provider plugin v" + DockerPluginVersion +
	", whose address and SHA-256 the `pulumi-docker` row of .github/ci-tools.yaml pins. That fetch " +
	"reads the row with .github/scripts/ci-tools.sh, which parses the manifest with python3 and " +
	"PyYAML, so this machine needs both:\n" +
	"  bash -c '. .github/scripts/ci-tools.sh && ci_tools_fetch pulumi-docker /tmp/" +
	dockerPluginTarball + "'\n" +
	"then run the test with the pulumi CLI on PATH and " +
	DockerPluginEnv + "=/tmp/" + dockerPluginTarball + "."

const DockerPluginVersion = "4.11.0"

const dockerPluginTarball = "pulumi-resource-docker-v" + DockerPluginVersion + "-linux-amd64.tar.gz"

const DockerPluginEnv = "ENVOY_INFRA_DOCKER_PLUGIN"

var (
	mainRuns bool
	homeOnce sync.Once
	home     string
	homeErr  error
)

func Main(m *testing.M) int {
	mainRuns = true
	code := testwait.Run(m)
	if home == "" {
		return code
	}
	if err := os.RemoveAll(home); err != nil {
		fmt.Fprintf(os.Stderr, "remove the tests' PULUMI_HOME %s: %v\n", home, err)
		if code == 0 {
			code = 1
		}
	}
	return code
}

func requireMain(t testing.TB) {
	t.Helper()
	if !mainRuns {
		t.Fatal("pulumitest: call os.Exit(pulumitest.Main(m)) from the package's TestMain, " +
			"which removes the PULUMI_HOME the tests share")
	}
}

func Home(t testing.TB) string {
	t.Helper()
	requireMain(t)
	homeOnce.Do(func() { home, homeErr = newHome() })
	if homeErr != nil {
		t.Fatal(homeErr)
	}
	return home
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
		return "", fmt.Errorf("%s=%s is not the Docker provider v%s.\n%s",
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
