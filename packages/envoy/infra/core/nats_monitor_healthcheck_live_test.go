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

func requireTaskHealthCheck(t *testing.T, config, command string) {
	t.Helper()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "nats.conf")
	require.NoError(t, os.WriteFile(configPath, []byte(config), 0o600))
	binary := coreFixturePath(t, "TESTNATS_SERVER_2_15_4")
	// A client-host override also changes monitoring's default bind.
	server := cmdtest.Start(t, "the task's pinned NATS server", exec.Command(binary,
		"-c", configPath, "-p", "-1", "-js", "-sd", filepath.Join(dir, "store"), "-m", "-1"))
	server.WaitForOutput(t, "Server is ready")
	monitor := releaseMonitorAddr.FindStringSubmatch(server.Output.String())
	require.Len(t, monitor, 2, "no monitoring address in:\n%s", server.Output)
	command = strings.Replace(command, ":8222/", ":"+monitor[1]+"/", 1)
	bin, loader, busybox := imageWget(t)
	require.NoError(t, testexec.WriteFile(filepath.Join(bin, "wget"), []byte(`#!/bin/sh
exec "$MUSL" --library-path "$PATH" "$BUSYBOX" wget "$@"
`), 0o700))
	run := func(command string) (int, string) {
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
	code, out := run(command)
	require.Equal(t, 0, code, "the task's health check %q failed: %s", command, out)

	code, out = run(strings.Replace(command, "/healthz", "/not-healthz", 1))
	require.Equal(t, 1, code, "the task's health check accepted an invalid endpoint: %s", out)

	server.Terminate(t)
	server.WaitExit(t, "SIGTERM")
	code, out = run(command)
	require.Equal(t, 1, code, "the task's health check passed without a listener: %s", out)
}

func TestThePrivateTasksHealthCheckPasses(t *testing.T) {
	t.Parallel()
	a := privateOnly()
	command, config := taskHealthCheck(t, a)
	require.Contains(t, config, "\nhttp: \"127.0.0.1:0\"\n", "the private start script binds monitoring to loopback")
	require.Contains(t, command, "http://127.0.0.1:", "the private health probe must not resolve localhost to IPv6")
	requireTaskHealthCheck(t, config, command)
}

func TestThePublicTasksHealthCheckPasses(t *testing.T) {
	t.Parallel()
	a := privateOnly()
	a.PrivateProjects = false
	command, config := taskHealthCheck(t, a)
	require.NotContains(t, config, "http:")
	requireTaskHealthCheck(t, config, command)
}
