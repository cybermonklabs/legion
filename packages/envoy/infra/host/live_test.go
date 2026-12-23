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
	"github.com/sjawhar/envoy/testnkeys"
)

// The live tests apply Pulumi YAML programs with the pulumi CLI against this machine's Docker. Each
// listener runs pulumitest.HeldPortImage on the host's network, with a container name of its own,
// on a loopback port the test holds from before the stack exists until after it is destroyed, and
// reaches only a loopback NATS from testnats.

// TestMain removes the PULUMI_HOME the live tests share once they have run.
func TestMain(m *testing.M) { os.Exit(pulumitest.Main(m)) }

// dockerProvider is the explicit docker provider each program passes its listener, at the version
// the first consumer pins, the one the test binary installs (pulumitest.DockerPluginVersion).
var dockerProvider = map[string]any{
	"type":    "pulumi:providers:docker",
	"options": map[string]any{"version": pulumitest.DockerPluginVersion},
}

// holdListenerPort holds a loopback port the kernel chooses for one listener container and hands
// its listening socket to every start and restart of the container (heldport.HoldPort), so no
// other program can take the port while the test runs. Call it before pulumitest.NewStack: the
// cleanups run in reverse, so the stack's destroy removes the container before the port is let go.
func holdListenerPort(t *testing.T) int {
	t.Helper()
	return heldport.HoldPort(t).Addr().(*net.TCPAddr).Port
}

// containerName returns a container name no other run uses.
func containerName(t *testing.T) string {
	t.Helper()
	b := make([]byte, 4)
	_, err := rand.Read(b)
	require.NoError(t, err)
	return "envoy-listener-live-" + hex.EncodeToString(b)
}

// healthResult is one read of a listener's /healthz: the HTTP code, and the status and error its
// body names (listenerwire.Health), or err, what kept the read or the decode of its body from
// ending. code is 0 when no answer came.
type healthResult struct {
	code    int
	status  string
	errText string
	err     error
}

// healthAnswer reads url, a listener's /healthz, once, with a 3-s client, and decodes the status
// and the error of its body whatever the HTTP code: the answer that names a refusal of the
// listener's NATS credential is a 503 with the body every answer has (natsStart.healthz in
// cmd/listener).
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

// healthVerdict is what one /healthz answer tells the negative control of a listener whose NATS
// credential the server refuses (requireRefused).
type healthVerdict int

const (
	// verdictWait: the answer proves neither outcome, so the control reads /healthz again.
	verdictWait healthVerdict = iota
	// verdictRefused: the answer names the server's refusal of the credential, so the control ends.
	verdictRefused
	// verdictHealthy: the listener answers healthy, so the control fails at once.
	verdictHealthy
)

// natsCredentialRefused opens the error of the 503 a listener answers while its start waits out a
// refusal of its NATS credential (natsStart.healthz in cmd/listener).
const natsCredentialRefused = "nats credential refused: "

// refusalVerdict reads one /healthz answer of a listener whose NATS credential the server refuses.
// An answer whose status is healthy fails the control whatever its code: a listener answers
// healthy only once its NATS connection is up. A 503 unhealthy whose error names the refusal of
// the credential ends it. Every other answer, a dial or read that failed and a body that does not
// decode prove neither, so the control reads again: starting comes before the first refusal, and
// a degraded answer or an unhealthy one that names another fault is no proof that NATS refused
// the credential.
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

// healthLogger returns a function that logs a /healthz reading of the listener on port when it
// differs from the reading before it, so the output names the last one, which Eventually's failure
// does not, without a line for each of Eventually's 10-ms questions.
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

// requireHealthy waits until /healthz on port answers 200 "healthy". It gives up after
// Eventually's one minute and logs each new reading (healthLogger).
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

// requireRefused waits until /healthz on port answers that the NATS server refused the listener's
// credential (refusalVerdict), and fails the test at once on a healthy answer. The listener's start
// waits out such a refusal (listenerCredentialWait in cmd/listener, 180 s) and answers 503 naming
// it the whole time, so the wait ends at the first refusal, long before Docker restarts the
// container. It gives up after Eventually's one minute and logs each new reading (healthLogger).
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
	t.Parallel()
	image := pulumitest.HeldPortImage(t)
	_, natsURL := testnats.Start(t)
	bustest.ProvisionURL(t, natsURL, 1)
	// The container renders the host role, whose listener owns no stream and ends its start on a
	// server without one, so a client that owns the stream makes it first, as a hub's own listener
	// does.
	owner, err := bus.ConnectOwningStream([]string{natsURL}, bus.WithReplicas(1))
	require.NoError(t, err, "make %s", bus.Stream)
	owner.Close()
	port := holdListenerPort(t)
	name := containerName(t)
	healthURL := fmt.Sprintf("http://127.0.0.1:%d/healthz", port)

	s := pulumitest.NewStack(t, pulumitest.Plugin(t), "adopt-live")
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

// The seeded listener reaches NATS and answers healthy. The unseeded one connects with no
// credential to a server that admits only the seed's user, so it answers /healthz 503 naming the
// server's refusal of its credential and never healthy (requireRefused), and its log shows the
// authorization violation.
func TestLiveSeedReachesNATS(t *testing.T) {
	t.Parallel()
	image := pulumitest.HeldPortImage(t)
	seed, public := testnkeys.User(t)
	natsURL := testnats.StartNkeyAuthorized(t, public)
	// No listener creates a bucket it copies, so the server holds them before the seeded listener
	// starts, which waits for them and answers 503 meanwhile. The server admits only the seed's
	// user, so the provisioning connection presents the seed too.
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
		// The negative control: NATS refuses it, so it never answers healthy, and the resource does
		// not wait for that (waitForHealthy false); requireRefused reads its /healthz instead.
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
	// Docker may hand over the log a moment after /healthz names the refusal, so the log is read
	// until it shows the violation, up to Eventually's one minute. Eventually's failure prints no
	// reading, so each read logs what the log gained since the read before, or the whole log when it
	// does not extend that one.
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
// is. The repository's go.work (four directories up) names the modules. A module with no required
// dependencies has no go.sum to contribute; a missing sum from a module with requirements fails.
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

// TestLiveGoConsumersCanUseTheSDK generates the Go SDK from the plugin, as a consumer's
// `pulumi package add` does, and builds a program that constructs a listener through it.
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

	// package add writes the SDK under sdks/, points go.mod at it and resolves the program's
	// imports with go mod tidy. The program is a module of its own, outside this workspace. It
	// starts from this module's requirements and from every sum the workspace keeps for this
	// module's graph, in the go.sum of each module of the repository's go.work and its
	// go.work.sum, so tidy resolves this module's pinned graph and needs no read of the checksum
	// database.
	t.Setenv("GOWORK", "off")
	pulumitest.NewCLI(t, dir).Run("package", "add", plugin)
	// A consumer that loses the pin builds against a Pulumi SDK this module never built with.
	resolved := strings.TrimSpace(goOutput(t, dir, "list", "-m", "-f", "{{.Version}}", pulumiSDK))
	require.Equal(t, pinned, resolved, "the SDK consumer resolved %s %s, not this module's %s %s",
		pulumiSDK, resolved, pulumiSDK, pinned)
	build := exec.Command("go", "build", "./...")
	build.Dir = dir
	out, err := build.CombinedOutput()
	require.NoError(t, err, "go build ./... of the SDK consumer:\n%s", out)
}
