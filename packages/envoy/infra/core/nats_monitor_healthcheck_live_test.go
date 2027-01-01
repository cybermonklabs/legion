//go:build natslive

package core_test

import (
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/aws/rendering"
	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

type memberHealthFixture struct {
	command, config, root  string
	tools, loader, busybox string
}

func taskHealthCheck(t *testing.T, auth core.Authorization, member rendering.NatsMemberConfig) memberHealthFixture {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "data"), 0o700))
	const configPath = "nats-server.conf"
	launch, err := rendering.NatsLaunch(&auth, nil, nil, configPath)
	require.NoError(t, err)
	launch, err = launch.Member(member)
	require.NoError(t, err)
	var defs []map[string]any
	require.NoError(t, json.Unmarshal([]byte(rendering.NatsContainerDefinitions(rendering.NatsContainers{
		NatsImage: testnats.HubImage, Launch: launch, TailscaleImage: "example.registry/tailscale:example",
		TailnetHostname: "example-nats", TailnetTags: []string{"tag:example"}, TailnetSecretArn: "arn:example:secret",
		LogGroup: "example-log-group", Region: "example-region",
	})), &defs))
	nats := defs[0]
	check := nats["healthCheck"].(map[string]any)["command"].([]any)
	require.Equal(t, "CMD-SHELL", check[0])
	script := nats["command"].([]any)[0].(string)

	tools, loader, busybox := imageWget(t)
	shell := core.ShellJoin([]string{loader, "--library-path", tools, busybox})
	for _, applet := range []string{"touch", "wget"} {
		launcher := "#!/bin/sh\nexec " + shell + " " + applet + " \"$@\"\n"
		require.NoError(t, testexec.WriteFile(filepath.Join(tools, applet), []byte(launcher), 0o700))
	}
	require.NoError(t, testexec.WriteFile(filepath.Join(tools, "nats-server"), []byte("#!/bin/sh\nexit 0\n"), 0o700))
	script = strings.ReplaceAll(script, "/data", "./data")
	script = strings.ReplaceAll(script, "/bin/busybox", shell)
	cmd := exec.CommandContext(testwait.Context(t), loader, "--library-path", tools, busybox, "sh", "-ec", script)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "PATH="+tools+string(os.PathListSeparator)+os.Getenv("PATH"),
		"ENVOY_NATS_ROUTE_PASSWORD="+strings.Repeat("p", 32))
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "the member's startup script: %s", out)
	config, err := os.ReadFile(filepath.Join(root, configPath))
	require.NoError(t, err)
	return memberHealthFixture{check[1].(string), string(config), root, tools, loader, busybox}
}

func (f memberHealthFixture) start(t *testing.T, config string) *releaseServer {
	t.Helper()
	// The startup script and startRelease both set the store directory. Pass the relocated
	// member path through the helper's flag so NATS takes one declaration.
	const store = "  store_dir: \"./data\"\n"
	require.Contains(t, config, store)
	return startRelease(t, strings.Replace(config, store, "", 1), filepath.Join(f.root, "data"))
}

func (f memberHealthFixture) run(t *testing.T, server *releaseServer) (int, string) {
	t.Helper()
	monitor, err := url.Parse(server.MonitorURL)
	require.NoError(t, err)
	command := strings.ReplaceAll(f.command, ":8222/", ":"+monitor.Port()+"/")
	command = strings.ReplaceAll(command, "/data", "./data")
	cmd := exec.CommandContext(testwait.Context(t), f.loader, "--library-path", f.tools, f.busybox, "sh", "-c", command)
	cmd.Dir = f.root
	cmd.Env = []string{"PATH=" + f.tools}
	out, err := cmd.CombinedOutput()
	if err != nil {
		var exit *exec.ExitError
		require.ErrorAs(t, err, &exit)
		return exit.ExitCode(), string(out)
	}
	return 0, string(out)
}

func TestThePrivateTasksHealthCheckPasses(t *testing.T) {
	t.Parallel()
	member := taskHealthCheck(t, privateOnly(), rendering.NatsMemberConfig{Name: "private", Primary: true})
	require.Contains(t, member.config, "\nhttp: \"127.0.0.1:0\"\n", "the private member binds monitoring to loopback")
	require.Contains(t, member.command, "http://127.0.0.1:", "the private health probe must not resolve localhost to IPv6")
	code, out := member.run(t, member.start(t, member.config))
	require.Equal(t, 0, code, "the private member's health check: %s", out)
}

func TestThePublicTasksHealthCheckPasses(t *testing.T) {
	t.Parallel()
	a := privateOnly()
	a.PrivateProjects = false
	member := taskHealthCheck(t, a, rendering.NatsMemberConfig{Name: "public", Primary: true})
	require.Contains(t, member.config, "\nhttp: \"127.0.0.1:8222\"\n", "the public member binds monitoring to loopback")
	code, out := member.run(t, member.start(t, member.config))
	require.Equal(t, 0, code, "the public member's health check: %s", out)
}

func TestOnlyTheFirstMemberCanBootstrapWithoutJetStreamQuorum(t *testing.T) {
	t.Parallel()
	auth := privateOnly()
	auth.PrivateProjects = false
	settings := rendering.NatsMemberConfig{
		Cluster: "test-cluster", Routes: []string{"127.0.0.2", "127.0.0.3"},
		Name: "first", Primary: true, MaxFileStoreGb: 1,
	}
	first := taskHealthCheck(t, auth, settings)
	settings.Name, settings.Primary = "follower", false
	follower := taskHealthCheck(t, auth, settings)

	// Give the route listener its own port and direct both outgoing routes to closed ports.
	config := strings.Replace(first.config, "listen: 0.0.0.0:6222", "listen: \"127.0.0.1:-1\"", 1)
	config = strings.ReplaceAll(config, ":6222\"", ":1\"")
	server := first.start(t, config)
	code, out := first.run(t, server)
	require.Equal(t, 0, code, "first member without quorum: %s", out)
	code, out = follower.run(t, server)
	require.Equal(t, 1, code, "follower without quorum: %s", out)

	marker := filepath.Join(first.root, "data", ".envoy-cluster-healthy")
	require.NoFileExists(t, marker, "the first member needed its bootstrap path")
	require.NoError(t, os.WriteFile(marker, nil, 0o600))
	code, out = first.run(t, server)
	require.Equal(t, 1, code, "first member without quorum after reaching full health: %s", out)
}
