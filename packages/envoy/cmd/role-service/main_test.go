package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice/server"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

func get(t testing.TB, url string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, url, nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, err.Error()
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return response.StatusCode, string(body)
}

// TestTheBuiltServiceWaitsForItsStoresAndStopsOnSIGTERM starts the program on a hub that ends no connection.
func TestTheBuiltServiceWaitsForItsStoresAndStopsOnSIGTERM(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte("a token"), 0o600))
	host, ports, err := testport.LoopbackPorts(1)
	require.NoError(t, err)
	address := net.JoinHostPort(host, strconv.Itoa(ports[0]))
	command := exec.Command(cmdtest.Build(t, name))
	command.Env = []string{"NATS_URLS=" + url, "NATS_SERVICE_TOKEN_FILE=" + token, "ENVOY_ROLE_LISTEN_ADDR=" + address}
	process := cmdtest.Start(t, name, command)
	base := "http://" + address
	testwait.Until(t, "the service to say why it is not ready", func() (string, bool) {
		status, body := get(t, base+"/readyz")
		return body + process.Output.String(), status == http.StatusServiceUnavailable && strings.Contains(body, "needs an end within 10m10s")
	})
	status, body := get(t, base+"/healthz")
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, body, `"status":"degraded"`)
	_, metrics := get(t, base+"/metrics")
	require.Contains(t, metrics, server.ReadyMetric+" 0\n")
	_, err = testnats.Connect(t, url).RequestWithContext(testwait.Context(t), native.RoleServicePrefix+native.RoleSendVerb+".session.ses_a.context", nil)
	require.ErrorIs(t, err, nats.ErrNoResponders)

	process.Terminate(t)
	process.WaitExit(t, "SIGTERM")
	require.Zero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
	marks := 0
	for line := range strings.Lines(process.Output.String()) {
		var fields struct{ Event, Program string }
		require.NoError(t, json.Unmarshal([]byte(line), &fields), line)
		if fields.Event == "envoy.mark" && fields.Program == string(eventline.RoleService) {
			marks++
		}
	}
	require.NotZero(t, marks, "the service writes the first mark of its event log at its start: %s", process.Output.String())
}

func TestTheCommandRefusesABadSettingAndPrintsItsSettings(t *testing.T) {
	t.Parallel()
	host, ports, err := testport.LoopbackPorts(1)
	require.NoError(t, err)
	listen := "ENVOY_ROLE_LISTEN_ADDR=" + net.JoinHostPort(host, strconv.Itoa(ports[0]))
	for _, row := range []struct {
		name          string
		args, environ []string
		code          int
		out, err      string
	}{
		{name: "help", args: []string{"--help"}, out: "ENVOY_ROLE_TRUSTED_SCOPES"},
		{name: "argument", args: []string{"serve"}, code: 2, err: "unexpected argument"},
		{name: "flag", args: []string{"--generation"}, code: 2, err: "generation"},
		{name: "no servers", environ: []string{"NATS_SERVICE_TOKEN_FILE=/run/token"}, code: 2, err: "NATS_URLS is required"},
		{name: "dispatch row", environ: []string{"NATS_URLS=nats://127.0.0.1:4222", "NATS_SERVICE_TOKEN_FILE=/run/token",
			`ENVOY_ROLE_TRUSTED_SCOPES=[{"kind":"dispatch","identity":"a","scope":{"scope":"all","read_only":false,"approve_only":false,"projects":[],"binding_generation":0}}]`}, code: 2, err: "ENVOY_ROLE_TRUSTED_SCOPES: row 1: take the row out"},
		{name: "remote server", environ: []string{"NATS_URLS=nats://hub.example:4222", "NATS_SERVICE_TOKEN_FILE=/run/token", listen}, code: 2, err: "ENVOY_ALLOW_REMOTE_NATS=1"},
	} {
		var out, errors bytes.Buffer
		require.Equal(t, row.code, run(t.Context(), row.args, row.environ, &out, &errors), row.name)
		require.Contains(t, out.String(), row.out, row.name)
		require.Contains(t, errors.String(), row.err, row.name)
	}
}
