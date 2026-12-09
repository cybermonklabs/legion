package core_test

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnetns"
	"github.com/sjawhar/envoy/testexec"
)

// runStartScript runs script, a StartScript, with a stub nats-server first on PATH, so the script
// writes its configuration and its exec ends at once.
func runStartScript(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	require.NoError(t, testexec.WriteFile(filepath.Join(bin, "nats-server"), []byte("#!/bin/sh\nexit 0\n"), 0o755))
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "the start script: %s", out)
}

// startFromScript runs script (runStartScript), which writes its configuration to configPath, then
// starts nats-server in this process on that configuration and serverArgs (testnats.StartConfig),
// which nats-server's own command-line parse merges as it does in a task, on a random client port
// of a loopback address of its own, since the box's 4222 may be another program's, with the
// monitoring listener on the host the configuration names (testnats.KeepMonitorHost). The
// configuration's auth callout holds a client with no credential for its authorization timeout, so
// the start waits for the server to admit the auth service's user, whose seed is serviceSeed
// (testnats.AwaitSeed). It returns the address the monitoring listener bound.
func startFromScript(t *testing.T, script, configPath string, serverArgs []string, serviceSeed string) *net.TCPAddr {
	t.Helper()
	runStartScript(t, script)
	config, err := os.ReadFile(configPath)
	require.NoError(t, err)
	server, _ := testnats.StartConfig(t, string(config), serverArgs, false, testnats.KeepMonitorHost(), testnats.AwaitSeed(serviceSeed))
	monitor, err := url.Parse(server.MonitorURL())
	require.NoError(t, err)
	addr, err := net.ResolveTCPAddr("tcp", monitor.Host)
	require.NoError(t, err, "nats-server serves no monitoring")
	return addr
}

// withOwnAuthService is a with the key of its auth service's user replaced by one of the test's
// own, and that user's seed, which startFromScript's start waits on.
func withOwnAuthService(t *testing.T, a core.Authorization) (core.Authorization, string) {
	t.Helper()
	seed, public := testnats.User(t)
	for i := range a.Users {
		if a.Users[i].Name == a.Callout.ServiceUser {
			a.Users[i].NKey = public
		}
	}
	return a, seed
}

// outsideAddress is an IPv4 address of this machine other than loopback: where another host, or
// another container of a task, reaches a listener bound to every address. A machine with none
// fails the test, since no test there can tell a loopback listener from one on every address;
// under Bazel the closed network namespace of block-network is such a machine until
// testnetns.OffLoopbackIPv4 gives it one, and where it cannot, the failure names its error.
func outsideAddress(t *testing.T) net.IP {
	t.Helper()
	ip, err := testnetns.OffLoopbackIPv4()
	require.NoError(t, err, "no test can tell a loopback listener from one on every address")
	return ip
}

// monitorHealthz reports whether GET /healthz at host:port answers 200.
func monitorHealthz(host net.IP, port int) (bool, error) {
	client := http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://%s/healthz", net.JoinHostPort(host.String(), fmt.Sprint(port))))
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode == http.StatusOK, nil
}

// monitorArgs are server arguments that open nats-server's monitoring on a free port, as a
// component's serverArgs open it on 8222 for its health check (aws/rendering/nats.go:50-51).
var monitorArgs = []string{"--http_port", "-1"}

// TestAPrivateStartScriptServesMonitoringOnLoopbackAlone: nats-server's monitoring answers
// /connz, /subsz and /jsz with no authentication, and they name every client's subjects and
// consumers, a private project's among them. So beside privateProjects the start script's
// configuration binds the monitoring listener to loopback: whatever port serverArgs open it on,
// a health check in the task reads it on 127.0.0.1, and nothing outside the task reaches it, what
// ever the task's security group admits.
//
// The control, TestAStartScriptWithoutPrivateProjectsServesMonitoringAsBefore, runs the same
// arguments without privateProjects: the listener is on every address, as before, so the outside
// address reaches it. It shows this test's outside read can succeed.
func TestAPrivateStartScriptServesMonitoringOnLoopbackAlone(t *testing.T) {
	// Not parallel: natsserver.ConfigureOptions (startFromScript) writes nats-server's package-level FlagSnapshot, which every in-process server's Reload reads
	configPath := filepath.Join(t.TempDir(), "nats-server.conf")
	a, serviceSeed := withOwnAuthService(t, privateOnly())
	script, err := a.StartScript(nil, monitorArgs, configPath)
	require.NoError(t, err)
	require.Contains(t, script, "\nhttp: \"127.0.0.1:0\"\n")
	addr := startFromScript(t, script, configPath, monitorArgs, serviceSeed)
	require.True(t, addr.IP.IsLoopback(), "monitoring is bound to %s", addr)

	ok, err := monitorHealthz(net.IPv4(127, 0, 0, 1), addr.Port)
	require.NoError(t, err)
	require.True(t, ok, "the task's health check reads monitoring on loopback")
	outside := outsideAddress(t)
	_, err = monitorHealthz(outside, addr.Port)
	require.Error(t, err, "monitoring answered at %s, outside loopback", outside)
}

// TestAStartScriptWithoutPrivateProjectsServesMonitoringAsBefore is the control above, and R9's
// row for the start script: without privateProjects the configuration sets no monitoring host,
// so the listener is on every address, as before.
func TestAStartScriptWithoutPrivateProjectsServesMonitoringAsBefore(t *testing.T) {
	// Not parallel: natsserver.ConfigureOptions (startFromScript) writes nats-server's package-level FlagSnapshot, which every in-process server's Reload reads
	configPath := filepath.Join(t.TempDir(), "nats-server.conf")
	a, serviceSeed := withOwnAuthService(t, withCallout())
	script, err := a.StartScript(nil, monitorArgs, configPath)
	require.NoError(t, err)
	require.NotContains(t, script, "http:")
	addr := startFromScript(t, script, configPath, monitorArgs, serviceSeed)
	ok, err := monitorHealthz(outsideAddress(t), addr.Port)
	require.NoError(t, err)
	require.True(t, ok, "monitoring on every address answers at the outside address")
}

// Beside privateProjects, with no monitoring flag in serverArgs, the loopback line opens no
// listener: its port, 0, is nats-server's "none", and a flag's port takes its place.
func TestAPrivateStartScriptOpensNoMonitoringOfItsOwn(t *testing.T) {
	t.Parallel()
	configPath := filepath.Join(t.TempDir(), "nats-server.conf")
	script, err := privateOnly().StartScript(nil, nil, configPath)
	require.NoError(t, err)
	runStartScript(t, script)
	opts, err := natsserver.ProcessConfigFile(configPath)
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1", opts.HTTPHost)
	require.Zero(t, opts.HTTPPort)
	require.False(t, strings.Contains(script, "--http_port"))
}
