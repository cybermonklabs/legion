//go:build natslive

package core_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

type releaseServer struct {
	*cmdtest.Process
	URL        string
	MonitorURL string
}

var releaseClientAddr = regexp.MustCompile(`Listening for client connections on (127\.0\.0\.1:\d+)`)
var releaseMonitorAddr = regexp.MustCompile(`Starting http monitor on [^\n]*:(\d+)`)

func coreFixturePath(t *testing.T, variable string) string {
	t.Helper()
	path := os.Getenv(variable)
	require.NotEmpty(t, path, "%s must name a test fixture", variable)
	if filepath.IsAbs(path) {
		return path
	}
	runfiles := os.Getenv("TEST_SRCDIR")
	require.NotEmpty(t, runfiles, "TEST_SRCDIR must be set to resolve %s=%q", variable, path)
	return filepath.Join(runfiles, filepath.FromSlash(path))
}

func startRelease(t *testing.T, config, store string) *releaseServer {
	t.Helper()
	binary := coreFixturePath(t, "TESTNATS_SERVER_2_15_4")
	dir := t.TempDir()
	path := filepath.Join(dir, "nats.conf")
	require.NoError(t, os.WriteFile(path, []byte(config), 0o600))
	if store == "" {
		store = filepath.Join(dir, "store")
	}
	p := cmdtest.Start(t, "the pinned NATS server", exec.Command(binary, "-c", path, "-a", "127.0.0.1", "-p", "-1", "-js", "-sd", store, "-m", "-1"))
	p.WaitForOutput(t, "Server is ready")
	log := p.Output.String()
	client := releaseClientAddr.FindStringSubmatch(log)
	require.Len(t, client, 2, "no loopback client address in:\n%s", log)
	monitor := releaseMonitorAddr.FindStringSubmatch(log)
	require.Len(t, monitor, 2, "no monitoring address in:\n%s", log)
	return &releaseServer{p, "nats://" + client[1], "http://127.0.0.1:" + monitor[1]}
}

func startReleaseConfig(t *testing.T, config string, anonymous bool) (*releaseServer, string) {
	t.Helper()
	server := startRelease(t, config, "")
	conn, err := testnats.AwaitConnectSeed(t, server.URL, "")
	if conn != nil {
		conn.Close()
	}
	if anonymous {
		require.NoError(t, err)
	} else {
		require.ErrorIs(t, err, natsgo.ErrAuthorization)
	}
	return server, server.URL
}

func legionPlanted551() {
	x := 551
	x = x // planted 551
	_ = x
}
