//go:build pulumilive

package host_test

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The live tests apply Pulumi YAML programs with the pulumi CLI against this machine's Docker. Each
// listener runs pulumitest.HeldPortImage on the host's network, with a container name of its own,
// on a loopback port the test holds from before the stack exists until after it is destroyed, and
// reaches only a loopback NATS from testnats.

// TestMain removes the plugin build and the PULUMI_HOME the live tests share once they have run.
func TestMain(m *testing.M) { os.Exit(cmdtest.Run(func() int { return pulumitest.Main(m) })) }

// plugin returns the plugin binary the live programs load: under Bazel the one
// //packages/envoy/infra:pulumi-resource-envoy-infra_live declares (ENVOY_TEST_BINARIES), and
// elsewhere the host go's build of this module, made once per test binary and shared, since a
// program only reads it.
func plugin(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{
		Name:   pulumitest.PluginName,
		Target: pulumitest.PluginTarget,
		Flags:  pulumitest.PluginFlags(),
	})
}

// healthWindow is how long a listener has to answer "healthy", and how long a negative control
// watches one that must not.
const healthWindow = 60 * time.Second

// dockerProvider is the explicit docker provider each program passes its listener, at the version
// the first consumer pins, the one the test binary installs (pulumitest.DockerPluginVersion).
var dockerProvider = map[string]any{
	"type":    "pulumi:providers:docker",
	"options": map[string]any{"version": pulumitest.DockerPluginVersion},
}

// holdListenerPort holds a loopback port the kernel chooses for one listener container and hands
// its listening socket to every start and restart of the container (pulumitest.HoldPort), so no
// other program can take the port while the test runs. Call it before pulumitest.NewStack: the
// cleanups run in reverse, so the stack's destroy removes the container before the port is let go.
func holdListenerPort(t *testing.T) int {
	t.Helper()
	return pulumitest.HoldPort(t).Addr().(*net.TCPAddr).Port
}

// containerName returns a container name no other run uses.
func containerName(t *testing.T) string {
	t.Helper()
	b := make([]byte, 4)
	_, err := rand.Read(b)
	require.NoError(t, err)
	return "envoy-listener-live-" + hex.EncodeToString(b)
}

// health returns the status /healthz answers on port, or the error that kept it from answering.
func health(port int) (string, error) {
	client := http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", port))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var body struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", err
	}
	return body.Status, nil
}

// requireHealthy waits up to healthWindow for /healthz on port to answer "healthy".
func requireHealthy(t *testing.T, port int) {
	t.Helper()
	deadline := time.Now().Add(healthWindow)
	var status string
	var err error
	for time.Now().Before(deadline) {
		if status, err = health(port); err == nil && status == "healthy" {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("listener on port %d did not answer \"healthy\" within %s: last status %q, error %v",
		port, healthWindow, status, err)
}

// requireNeverHealthy watches /healthz on port for healthWindow and fails the test if it ever
// answers "healthy".
func requireNeverHealthy(t *testing.T, port int) {
	t.Helper()
	deadline := time.Now().Add(healthWindow)
	for time.Now().Before(deadline) {
		if status, err := health(port); err == nil && status == "healthy" {
			t.Fatalf("listener on port %d answered \"healthy\"", port)
		}
		time.Sleep(time.Second)
	}
}

// dockerCLI runs the docker CLI and returns its combined output and error.
func dockerCLI(args ...string) (string, error) {
	out, err := exec.Command("docker", args...).CombinedOutput()
	return string(out), err
}

// listener is an envoy-infra:host:Listener resource of a program, with the explicit docker
// provider.
func listener(properties map[string]any) map[string]any {
	return map[string]any{
		"type":       "envoy-infra:host:Listener",
		"properties": properties,
		"options":    map[string]any{"providers": []string{"${docker}"}},
	}
}

// The listener reaches "healthy" through the explicit docker provider, serves on the same held port
// again once Docker restarts its container (the wrapper takes the held socket anew), and is gone
// after destroy.
func TestLiveListenerRunsAHealthyListenerWithTheExplicitProvider(t *testing.T) {
	image := pulumitest.HeldPortImage(t)
	_, natsURL := testnats.Start(t)
	bustest.ProvisionURL(t, natsURL, 1)
	port := holdListenerPort(t)
	name := containerName(t)

	s := pulumitest.NewStack(t, plugin(t), "listener-live")
	s.SetProgram(map[string]any{"resources": map[string]any{
		"docker": dockerProvider,
		"live": listener(map[string]any{
			"machineId":     "live-test",
			"natsUrls":      []string{natsURL},
			"image":         image,
			"port":          port,
			"containerName": name,
		}),
	}})
	s.Up()
	requireHealthy(t, port)

	// The test holds the port throughout, so a listener that bound it itself would fail: healthy
	// again on it means the restarted container took the held socket.
	out, err := dockerCLI("restart", name)
	require.NoError(t, err, "docker restart %s:\n%s", name, out)
	requireHealthy(t, port)

	var providerURN, containerProvider string
	for _, r := range s.Export() {
		switch r.Type {
		case "pulumi:providers:docker":
			providerURN = r.URN
		case "docker:index/container:Container":
			containerProvider = r.Provider
		}
	}
	require.Equal(t, s.URN("pulumi:providers:docker", "docker"), providerURN)
	require.True(t, strings.HasPrefix(containerProvider, providerURN+"::"),
		"the container's provider is %q, not the explicit docker provider %q", containerProvider, providerURN)

	s.Destroy()
	out, err = dockerCLI("container", "inspect", name)
	require.Error(t, err, "container %s is still there after destroy:\n%s", name, out)
	require.Contains(t, out, "No such container")
}

// TestLiveAdoptionPreviewsClean applies the Docker-host program's two root-level resources, then
// previews the same values as a listener that adopts them.
func TestLiveAdoptionPreviewsClean(t *testing.T) {
	image := pulumitest.HeldPortImage(t)
	_, natsURL := testnats.Start(t)
	bustest.ProvisionURL(t, natsURL, 1)
	port := holdListenerPort(t)
	name := containerName(t)
	healthURL := fmt.Sprintf("http://127.0.0.1:%d/healthz", port)

	s := pulumitest.NewStack(t, plugin(t), "adopt-live")
	// Program A: the table's inputs, written out as the Docker-host program writes them.
	s.SetProgram(map[string]any{"resources": map[string]any{
		"docker": dockerProvider,
		"envoy-image-live": map[string]any{
			"type":       "docker:index/remoteImage:RemoteImage",
			"properties": map[string]any{"name": image, "keepLocally": true},
			"options":    map[string]any{"provider": "${docker}"},
		},
		"listener-live": map[string]any{
			"type": "docker:index/container:Container",
			"properties": map[string]any{
				"name":                name,
				"image":               "${envoy-image-live.imageId}",
				"command":             []string{"/usr/local/bin/envoy-listener"},
				"restart":             "unless-stopped",
				"stopTimeout":         30,
				"destroyGraceSeconds": 30,
				"networkMode":         "host",
				"logOpts":             map[string]string{"max-file": "5", "max-size": "20m"},
				"envs": []string{
					fmt.Sprintf("PORT=%d", port),
					"ENVOY_MACHINE_ID=live-test",
					"NATS_URLS=" + natsURL,
					"ENVOY_LISTENER_ROLE=host",
				},
				"healthcheck": map[string]any{
					"tests":       []string{"CMD", "curl", "-f", healthURL},
					"interval":    "10s",
					"timeout":     "3s",
					"retries":     3,
					"startPeriod": "30s",
				},
				"wait":        true,
				"waitTimeout": 90,
			},
			"options": map[string]any{"provider": "${docker}", "deleteBeforeReplace": true},
		},
	}})
	s.Up()

	// Program B: the same provider and values, as a listener that adopts both resources. Program
	// A's container renders the host role, so B is a host user's listener (hostUser), and the
	// input reaches the container's environment through the plugin's schema.
	s.SetProgram(map[string]any{"resources": map[string]any{
		"docker": dockerProvider,
		"live": listener(map[string]any{
			"machineId":     "live-test",
			"natsUrls":      []string{natsURL},
			"image":         image,
			"port":          port,
			"containerName": name,
			"hostUser":      true,
			"adopt":         map[string]any{"container": "listener-live", "image": "envoy-image-live"},
		}),
	}})
	steps := s.Preview()

	component := s.URN("envoy-infra:host:Listener", "live")
	childURN := func(typ, name string) string { return s.URN("envoy-infra:host:Listener$"+typ, name) }
	ops := map[string]string{}
	for _, step := range steps {
		t.Logf("preview step: %-6s %s", step.Op, step.URN)
		ops[step.URN] = step.Op
	}
	require.Equal(t, "same", ops[childURN("docker:index/container:Container", "live-container")])
	require.Equal(t, "same", ops[childURN("docker:index/remoteImage:RemoteImage", "live-image")])
	require.Equal(t, "same", ops[s.URN("pulumi:providers:docker", "docker")])
	require.Equal(t, "create", ops[component])
	for urn, op := range ops {
		if op == "same" || urn == component {
			continue
		}
		// The plugin's own default provider exists only in state, so its create is allowed.
		require.True(t, op == "create" && strings.HasPrefix(urn, s.URN("pulumi:providers:envoy-infra", "default")),
			"step %s %s: the only steps besides same are the component's create and the plugin's default provider's", op, urn)
	}
	for _, old := range []string{
		s.URN("docker:index/container:Container", "listener-live"),
		s.URN("docker:index/remoteImage:RemoteImage", "envoy-image-live"),
	} {
		require.NotContains(t, ops, old, "the adopted root-level resource %s has a step of its own", old)
	}
}

func TestLiveSeedReachesNATS(t *testing.T) {
	image := pulumitest.HeldPortImage(t)
	seed, public := testnats.User(t)
	natsURL := testnats.StartNkeyAuthorized(t, public)
	// No listener creates a bucket it copies, so the server holds them before the seeded listener
	// starts, which waits for them and answers 503 meanwhile. The server admits only the seed's
	// user, so the provisioning connection presents the seed too.
	bustest.ProvisionURL(t, natsURL, 1, bus.WithEnvironment(testnats.SeedOnly(seed)))
	ports := []int{holdListenerPort(t), holdListenerPort(t)}
	seeded, unseeded := containerName(t), containerName(t)

	s := pulumitest.NewStack(t, plugin(t), "seed-live")
	s.SetProgram(map[string]any{"resources": map[string]any{
		"docker": dockerProvider,
		"seeded": listener(map[string]any{
			"machineId":     "live-seeded",
			"natsUrls":      []string{natsURL},
			"image":         image,
			"port":          ports[0],
			"containerName": seeded,
			"seed":          map[string]any{"fn::secret": seed},
		}),
		// The negative control: Docker restarts it while NATS refuses it, so nothing waits on its
		// health.
		"unseeded": listener(map[string]any{
			"machineId":      "live-unseeded",
			"natsUrls":       []string{natsURL},
			"image":          image,
			"port":           ports[1],
			"containerName":  unseeded,
			"waitForHealthy": false,
		}),
	}})
	s.Up()

	requireHealthy(t, ports[0])
	requireNeverHealthy(t, ports[1])
	logs, err := dockerCLI("logs", unseeded)
	require.NoError(t, err, "docker logs %s:\n%s", unseeded, logs)
	require.Contains(t, strings.ToLower(logs), "authorization violation",
		"the unseeded listener's log shows NATS refusing it:\n%s", logs)
}

// pulumiSDK is the module of the Pulumi Go SDK, which the SDK consumer resolves at the version
// this module's go.mod requires.
const pulumiSDK = "github.com/pulumi/pulumi/sdk/v3"

// goOutput runs the go command in dir and returns its stdout, failing the test with its stderr
// when it exits non-zero.
func goOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	var stderr strings.Builder
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	require.NoError(t, err, "go %s in %s:\n%s", strings.Join(args, " "), dir, stderr.String())
	return string(out)
}

// writeConsumerModule writes the SDK consumer's go.mod and go.sum in dir from this module's own,
// and returns the version of pulumiSDK that this module's go.mod requires. The go.mod takes the go
// line of ../go.mod and every module it requires, at its version, but each module it replaces,
// since the consumer copies none of its replace directives. The go.sum is the union of the sums
// the workspace this module is tested in keeps, each line once and in sorted order, as a go.sum
// is: that workspace is the repository's go.work (four directories up), and it keeps the sums of
// its modules' graphs in the go.sum of each module it uses and in its go.work.sum.
func writeConsumerModule(t *testing.T, dir string) string {
	t.Helper()
	var mod struct {
		Go      string
		Require []struct{ Path, Version string }
		Replace []struct{ Old struct{ Path string } }
	}
	edit := goOutput(t, ".", "mod", "edit", "-json", filepath.Join("..", "go.mod"))
	require.NoError(t, json.Unmarshal([]byte(edit), &mod), "go mod edit -json ../go.mod:\n%s", edit)
	replaced := map[string]bool{}
	for _, r := range mod.Replace {
		replaced[r.Old.Path] = true
	}
	var goMod strings.Builder
	fmt.Fprintf(&goMod, "module example.com/sdkconsumer\n\ngo %s\n\nrequire (\n", mod.Go)
	var pinned string
	for _, r := range mod.Require {
		if replaced[r.Path] {
			continue
		}
		fmt.Fprintf(&goMod, "\t%s %s\n", r.Path, r.Version)
		if r.Path == pulumiSDK {
			pinned = r.Version
		}
	}
	goMod.WriteString(")\n")
	require.NotEmpty(t, pinned, "../go.mod requires no %s", pulumiSDK)
	root := filepath.Join("..", "..", "..", "..")
	work := goOutput(t, ".", "work", "edit", "-json", filepath.Join(root, "go.work"))
	var workspace struct{ Use []struct{ DiskPath string } }
	require.NoError(t, json.Unmarshal([]byte(work), &workspace), "go work edit -json %s:\n%s", filepath.Join(root, "go.work"), work)
	sumFiles := []string{filepath.Join(root, "go.work.sum")}
	for _, use := range workspace.Use {
		sumFiles = append(sumFiles, filepath.Join(root, use.DiskPath, "go.sum"))
	}
	var sums []string
	for _, file := range sumFiles {
		b, err := os.ReadFile(file)
		require.NoError(t, err)
		for line := range strings.Lines(string(b)) {
			if line = strings.TrimSpace(line); line != "" {
				sums = append(sums, line)
			}
		}
	}
	slices.Sort(sums)
	sums = slices.Compact(sums)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod.String()), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.sum"), []byte(strings.Join(sums, "\n")+"\n"), 0o600))
	return pinned
}

// TestLiveGoConsumersCanUseTheSDK generates the Go SDK from the plugin, as a consumer's
// `pulumi package add` does, and builds a program that constructs a listener through it.
func TestLiveGoConsumersCanUseTheSDK(t *testing.T) {
	binary := plugin(t)
	dir := t.TempDir()
	pinned := writeConsumerModule(t, dir)
	for file, content := range map[string]string{
		"Pulumi.yaml": "name: sdk-consumer\nruntime: go\n",
		"main.go": `package main

import (
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/sdk/go/envoyinfra/host"
)

func main() {
	pulumi.Run(func(ctx *pulumi.Context) error {
		_, err := host.NewListener(ctx, "example-host-a", &host.ListenerArgs{
			MachineId: "example-host-a",
			NatsUrls:  pulumi.StringArray{pulumi.String("nats://127.0.0.1:4222")},
			Image:     "ghcr.io/cybermonklabs/legion/envoy:example",
			Seed:      pulumi.String("SUEXAMPLESEED"),
			Adopt:     host.AdoptArgs{Container: pulumi.String("listener-example-host-a")},
		})
		return err
	})
}
`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600))
	}

	// package add writes the SDK under sdks/, points go.mod at it and resolves the program's
	// imports with go mod tidy. The program is a module of its own, outside this workspace. It
	// starts from this module's requirements and from every sum the workspace keeps for this
	// module's graph, in the go.sum of each module of the repository's go.work and its
	// go.work.sum, so tidy resolves this module's pinned graph and needs no read of the checksum
	// database.
	t.Setenv("GOWORK", "off")
	pulumitest.NewCLI(t, dir).Run("package", "add", binary)
	// A consumer that loses the pin builds against a Pulumi SDK this module never built with.
	resolved := strings.TrimSpace(goOutput(t, dir, "list", "-m", "-f", "{{.Version}}", pulumiSDK))
	require.Equal(t, pinned, resolved, "the SDK consumer resolved %s %s, not this module's %s %s",
		pulumiSDK, resolved, pulumiSDK, pinned)
	build := exec.Command("go", "build", "./...")
	build.Dir = dir
	out, err := build.CombinedOutput()
	require.NoError(t, err, "go build ./... of the SDK consumer:\n%s", out)
}
