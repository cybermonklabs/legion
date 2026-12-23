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

	"github.com/sjawhar/envoy/infra/internal/heldport"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testgo"
	"github.com/sjawhar/envoy/testnkeys"
)

func TestMain(m *testing.M) { os.Exit(pulumitest.Main(m)) }

var dockerProvider = map[string]any{
	"type":    "pulumi:providers:docker",
	"options": map[string]any{"version": pulumitest.DockerPluginVersion},
}

func holdListenerPort(t *testing.T) int {
	t.Helper()
	return heldport.HoldPort(t).Addr().(*net.TCPAddr).Port
}

func containerName(t *testing.T) string {
	t.Helper()
	b := make([]byte, 4)
	_, err := rand.Read(b)
	require.NoError(t, err)
	return "envoy-listener-live-" + hex.EncodeToString(b)
}

type healthResult struct {
	code    int
	status  string
	errText string
	err     error
}

func healthAnswer(url string) healthResult {
	client := http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return healthResult{err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	var body listenerwire.Health
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return healthResult{code: resp.StatusCode, err: err}
	}
	return healthResult{code: resp.StatusCode, status: body.Status, errText: body.Error}
}

type healthVerdict int

const (
	verdictWait healthVerdict = iota

	verdictRefused

	verdictHealthy
)

const natsCredentialRefused = "nats credential refused: "

func refusalVerdict(r healthResult) healthVerdict {
	switch {
	case r.err != nil:
		return verdictWait
	case r.status == listenerwire.HealthHealthy:
		return verdictHealthy
	case r.code == http.StatusServiceUnavailable && r.status == listenerwire.HealthUnhealthy &&
		strings.HasPrefix(r.errText, natsCredentialRefused):
		return verdictRefused
	}
	return verdictWait
}

func healthLogger(t *testing.T, port int) func(healthResult) {
	var last string
	return func(r healthResult) {
		reading := fmt.Sprintf("listener on port %d: /healthz code %d, status %q, error %q, read error %v", port, r.code, r.status, r.errText, r.err)
		if reading != last {
			t.Logf("%s", reading)
			last = reading
		}
	}
}

func requireHealthy(t *testing.T, port int) {
	t.Helper()
	url := fmt.Sprintf("http://127.0.0.1:%d/healthz", port)
	logReading := healthLogger(t, port)
	testwait.Eventually(t, fmt.Sprintf("listener on port %d to answer healthy", port), func() bool {
		r := healthAnswer(url)
		logReading(r)
		return r.code == http.StatusOK && r.status == listenerwire.HealthHealthy
	})
}

func requireRefused(t *testing.T, port int) {
	t.Helper()
	url := fmt.Sprintf("http://127.0.0.1:%d/healthz", port)
	logReading := healthLogger(t, port)
	testwait.Eventually(t, fmt.Sprintf("unseeded listener on port %d to report NATS credential refusal", port), func() bool {
		r := healthAnswer(url)
		logReading(r)
		switch refusalVerdict(r) {
		case verdictHealthy:
			t.Fatalf("unseeded listener on port %d answered healthy: status %q, code %d, error %q", port, r.status, r.code, r.errText)
		case verdictRefused:
			return true
		}
		return false
	})
}

func dockerCLI(args ...string) (string, error) {
	out, err := exec.Command("docker", args...).CombinedOutput()
	return string(out), err
}

func listener(properties map[string]any) map[string]any {
	return map[string]any{
		"type":       "envoy-infra:host:Listener",
		"properties": properties,
		"options":    map[string]any{"providers": []string{"${docker}"}},
	}
}

func TestLiveListenerRunsAHealthyListenerWithTheExplicitProvider(t *testing.T) {
	t.Parallel()
	image := pulumitest.HeldPortImage(t)
	_, natsURL := testnats.Start(t)
	bustest.ProvisionURL(t, natsURL, 1)
	port := holdListenerPort(t)
	name := containerName(t)

	s := pulumitest.NewStack(t, pulumitest.Plugin(t), "listener-live")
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

func TestLiveAdoptionPreviewsClean(t *testing.T) {
	t.Parallel()
	image := pulumitest.HeldPortImage(t)
	_, natsURL := testnats.Start(t)
	bustest.ProvisionURL(t, natsURL, 1)
	owner, err := bus.ConnectOwningStream([]string{natsURL}, bus.WithReplicas(1))
	require.NoError(t, err, "make %s", bus.Stream)
	owner.Close()
	port := holdListenerPort(t)
	name := containerName(t)
	healthURL := fmt.Sprintf("http://127.0.0.1:%d/healthz", port)

	s := pulumitest.NewStack(t, pulumitest.Plugin(t), "adopt-live")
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
	t.Parallel()
	image := pulumitest.HeldPortImage(t)
	seed, public := testnkeys.User(t)
	natsURL := testnats.StartNkeyAuthorized(t, public)
	bustest.ProvisionURL(t, natsURL, 1, bus.WithEnvironment(testnats.SeedOnly(seed)))
	ports := []int{holdListenerPort(t), holdListenerPort(t)}
	seeded, unseeded := containerName(t), containerName(t)

	s := pulumitest.NewStack(t, pulumitest.Plugin(t), "seed-live")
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
	requireRefused(t, ports[1])
	var logged string
	testwait.Eventually(t, fmt.Sprintf("the unseeded listener's log (docker logs %s) to show NATS refusing it", unseeded), func() bool {
		logs, err := dockerCLI("logs", unseeded)
		require.NoError(t, err, "docker logs %s:\n%s", unseeded, logs)
		if gained, _ := strings.CutPrefix(logs, logged); gained != "" {
			t.Logf("docker logs %s, new since the read before:\n%s", unseeded, gained)
		}
		logged = logs
		return strings.Contains(strings.ToLower(logs), "authorization violation")
	})
}

const pulumiSDK = "github.com/pulumi/pulumi/sdk/v3"

func goOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	out, err := testgo.Output(cmd)
	require.NoError(t, err, "go %s in %s", strings.Join(args, " "), dir)
	return string(out)
}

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
	workSum := filepath.Join(root, "go.work.sum")
	sumFiles := []string{workSum}
	for _, use := range workspace.Use {
		sumFiles = append(sumFiles, filepath.Join(root, use.DiskPath, "go.sum"))
	}
	var sums []string
	for _, file := range sumFiles {
		b, err := os.ReadFile(file)
		if os.IsNotExist(err) && file != workSum {
			modPath := filepath.Join(filepath.Dir(file), "go.mod")
			var member struct{ Require []json.RawMessage }
			require.NoError(t, json.Unmarshal([]byte(goOutput(t, ".", "mod", "edit", "-json", modPath)), &member))
			require.Empty(t, member.Require, "%s is missing but %s declares dependencies", file, modPath)
			continue
		}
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

// If this test fails because it is brittle, delete it.
func TestLiveGoConsumersCanUseTheSDK(t *testing.T) {
	// Not parallel: it sets GOWORK=off on the test process with t.Setenv for pulumi package add and go build.
	plugin := pulumitest.Plugin(t)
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

	t.Setenv("GOWORK", "off")
	pulumitest.NewCLI(t, dir).Run("package", "add", plugin)
	resolved := strings.TrimSpace(goOutput(t, dir, "list", "-m", "-f", "{{.Version}}", pulumiSDK))
	require.Equal(t, pinned, resolved, "the SDK consumer resolved %s %s, not this module's %s %s",
		pulumiSDK, resolved, pulumiSDK, pinned)
	build := exec.Command("go", "build", "./...")
	build.Dir = dir
	_, err := testgo.Output(build)
	require.NoError(t, err, "go build ./... of the SDK consumer")
}
