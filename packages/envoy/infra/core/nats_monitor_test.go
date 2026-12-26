package core_test

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/envoy/topology"
)

func runStartScript(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	require.NoError(t, testexec.WriteFile(filepath.Join(bin, "nats-server"), []byte("#!/bin/sh\nexit 0\n"), 0o755))
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "the start script: %s", out)
}

func startFromScript(t *testing.T, script, configPath string, serverArgs []string) *net.TCPAddr {
	t.Helper()
	runStartScript(t, script)

	fs := flag.NewFlagSet("nats-server", flag.ContinueOnError)
	opts, err := natsserver.ConfigureOptions(fs, append([]string{"--config", configPath}, serverArgs...), nil, nil, nil)
	natsserver.FlagSnapshot = nil
	require.NoError(t, err)
	opts.NoSigs, opts.Port = true, natsserver.RANDOM_PORT
	s, err := natsserver.NewServer(opts)
	require.NoError(t, err)
	go s.Start()
	t.Cleanup(func() {
		s.Shutdown()
		s.WaitForShutdown()
	})
	testwait.Until(t, "nats-server to accept connections", func() (bool, bool) {
		ready := s.ReadyForConnections(time.Millisecond)
		return ready, ready
	})
	addr := s.MonitorAddr()
	require.NotNil(t, addr, "nats-server serves no monitoring")
	return addr
}

func outsideAddress() net.IP {
	return net.IPv4(127, 0, 0, 2)
}

func monitorHealthz(host net.IP, port int) (bool, error) {
	client := http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://%s/healthz", net.JoinHostPort(host.String(), fmt.Sprint(port))))
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode == http.StatusOK, nil
}

var monitorArgs = []string{"--http_port", "-1"}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // natsserver.ConfigureOptions (startFromScript) writes nats-server's package-level FlagSnapshot, which every in-process server's Reload reads
func TestAPrivateStartScriptServesMonitoringOnLoopbackAlone(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "nats-server.conf")
	script, err := privateOnly().StartScript(nil, monitorArgs, configPath)
	require.NoError(t, err)
	require.Contains(t, script, "\nhttp: \"127.0.0.1:0\"\n")
	addr := startFromScript(t, script, configPath, monitorArgs)
	require.True(t, addr.IP.IsLoopback(), "monitoring is bound to %s", addr)

	ok, err := monitorHealthz(net.IPv4(127, 0, 0, 1), addr.Port)
	require.NoError(t, err)
	require.True(t, ok, "the task's health check reads monitoring on loopback")
	outside := outsideAddress()
	_, err = monitorHealthz(outside, addr.Port)
	require.Error(t, err, "monitoring answered at %s, outside 127.0.0.1", outside)
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // natsserver.ConfigureOptions (startFromScript) writes nats-server's package-level FlagSnapshot, which every in-process server's Reload reads
func TestAStartScriptWithoutPrivateProjectsServesMonitoringAsBefore(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "nats-server.conf")
	script, err := withCallout().StartScript(nil, monitorArgs, configPath)
	require.NoError(t, err)
	require.NotContains(t, script, "http:")
	addr := startFromScript(t, script, configPath, monitorArgs)
	ok, err := monitorHealthz(outsideAddress(), addr.Port)
	require.NoError(t, err)
	require.True(t, ok, "monitoring on every address answers at the outside address")
}

//nolint:paralleltest // natsserver.ConfigureOptions (startFromScript) writes nats-server's package-level FlagSnapshot, which every in-process server's Reload reads
func TestTheHubOfTheRenderedConfigurationSyncsEveryWrite(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "nats-server.conf")
	args := []string{"--jetstream", "--store_dir", filepath.Join(dir, "data"), "--http_port", "-1"}
	script, err := withCallout().StartScript(nil, args, configPath)
	require.NoError(t, err)
	addr := startFromScript(t, script, configPath, args)

	client := http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + addr.String() + "/varz")
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var varz struct {
		JetStream struct {
			Config struct {
				SyncAlways bool  `json:"sync_always"`
				MaxStore   int64 `json:"max_storage"`
			} `json:"config"`
		} `json:"jetstream"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&varz))
	require.True(t, varz.JetStream.Config.SyncAlways, "the hub's /varz reports JetStream's sync_always off: a write it acknowledged can be lost with a power loss")
	require.Equal(t, core.HubFileStoreLimit, varz.JetStream.Config.MaxStore, "the hub's file store limit")
	require.Greater(t, core.HubFileStoreLimit, reconcile.FileStore(topology.Declared()),
		"the hub's file store limit holds the reservation of every store the topology declares")
}

// If this test fails because it is brittle, delete it.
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
