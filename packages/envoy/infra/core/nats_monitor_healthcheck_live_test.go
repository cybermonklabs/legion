//go:build natslive

package core_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

var healthCheckArgs = []string{"-js", "--http_port", "8222"}

func taskHealthCheck(t *testing.T, a core.Authorization) (command, config string) {
	t.Helper()
	configPath := filepath.Join(t.TempDir(), "nats-server.conf")
	launch, err := rendering.NatsLaunch(&a, nil, healthCheckArgs, configPath)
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

	runStartScript(t, script)
	written, err := os.ReadFile(configPath)
	require.NoError(t, err)
	return check[1].(string), string(written)
}

func runTaskHealthCheck(t *testing.T, config, command string) (int, string) {
	t.Helper()
	binary := coreFixturePath(t, "TESTNATS_SERVER_2_15_4")
	dir := t.TempDir()
	path := filepath.Join(dir, "nats.conf")
	require.NoError(t, os.WriteFile(path, []byte(config), 0o600))
	// Binding clients to 127.0.0.1 also restricts monitoring when the public config omits its host.
	// Keep the task's bind addresses, changing only the ports and store for this fixture.
	server := cmdtest.Start(t, "the task's NATS server", exec.Command(binary, "-c", path, "-p", "-1", "-js", "-sd", filepath.Join(dir, "store"), "-m", "-1"))
	server.WaitForOutput(t, "Server is ready")
	log := server.Output.String()
	monitor := releaseMonitorAddr.FindStringSubmatch(log)
	require.Len(t, monitor, 2, "no monitoring address in:\n%s", log)
	command = strings.Replace(command, ":8222/", ":"+monitor[1]+"/", 1)
	bin, loader, busybox := imageWget(t)
	require.NoError(t, testexec.WriteFile(filepath.Join(bin, "wget"), []byte(`#!/bin/sh
exec "$MUSL" --library-path "$PATH" "$BUSYBOX" wget "$@"
`), 0o700))
	cmd := exec.CommandContext(testwait.Context(t), loader, "--library-path", bin, busybox, "sh", "-c", command)
	cmd.Env = []string{"PATH=" + bin, "MUSL=" + loader, "BUSYBOX=" + busybox}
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
	a := privateOnly()
	command, config := taskHealthCheck(t, a)
	require.Contains(t, config, "\nhttp: \"127.0.0.1:0\"\n", "the private start script binds monitoring to loopback")
	require.Contains(t, command, "http://127.0.0.1:", "the private health probe must not resolve localhost to IPv6")
	code, out := runTaskHealthCheck(t, config, command)
	require.Equal(t, 0, code, "the task's health check %q failed in the private task: %s", command, out)
}

func TestThePublicTasksHealthCheckPasses(t *testing.T) {
	t.Parallel()
	a := privateOnly()
	a.PrivateProjects = false
	command, config := taskHealthCheck(t, a)
	require.NotContains(t, config, "http:")
	code, out := runTaskHealthCheck(t, config+"http: \"0.0.0.0:0\"\n", command)
	require.Equal(t, 0, code, "the task's health check %q failed in the public task: %s", command, out)
}
