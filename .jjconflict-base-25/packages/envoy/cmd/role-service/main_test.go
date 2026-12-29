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

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Run(func() int { return testnats.Main(m) })) }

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

func TestTheBuiltServiceServesASendAndStopsOnSIGTERM(t *testing.T) {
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
	testwait.Until(t, "the service to be ready", func() (string, bool) {
		status, body := get(t, base+"/readyz")
		return body + process.Output.String(), status == http.StatusOK
	})
	status, body := get(t, base+"/healthz")
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, body, `"status":"healthy"`)

	scope := native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{"INFRA"}, OnBehalfOf: "person:ada@example.com"}
	contextID, err := scope.ContextID("ses_a")
	require.NoError(t, err)
	subject, err := native.RoleSendSubject(native.RoleCallerSession, "ses_a", contextID)
	require.NoError(t, err)
	prefix, err := native.RoleServiceReplyPrefix(native.RoleCallerSession, "ses_a", contextID)
	require.NoError(t, err)
	listener := testnats.Connect(t, url)
	_, err = listener.QueueSubscribe(native.RolePassSubject, native.RolePassQueue, func(message *nats.Msg) {
		answer, err := native.EncodeRolePassAnswer(native.RolePassAnswer{Status: http.StatusAccepted, Body: json.RawMessage(`{"event_id":"e","source":"agent","kept":true}`)})
		if err != nil {
			t.Error(err)
			return
		}
		_ = message.Respond(answer)
	})
	require.NoError(t, err)
	require.NoError(t, listener.Flush())
	request, err := native.EncodeRoleSendRequest(native.RoleSendRequest{
		PublicationID: "publish.a", Role: "reviewer", Project: "INFRA", Projects: []string{"INFRA"}, DeliveryMode: native.RoleDeliveryOrdinary,
		Envelope:  []byte(`{"event_id":"e","source":"agent","source_event_id":"s","source_session":"ses_a","topic":"notifications.role.INFRA.reviewer","dedupe_key":"publish.a","issued_at":1,"payload_summary":"read this","trace_id":"t"}`),
		Authority: native.RoleRequestAuthority{Scope: &scope},
	})
	require.NoError(t, err)
	session := testnats.Connect(t, url, nats.CustomInboxPrefix(prefix))
	reply, err := session.RequestWithContext(testwait.Context(t), subject, request)
	require.NoError(t, err)
	answer, err := native.DecodeRoleSendAnswer(reply.Data)
	require.NoError(t, err, "%v", reply.Header)
	require.Equal(t, native.RoleSendAnswer{PublicationID: "publish.a", Outcome: native.RoleSendOutcomeStored, EventID: "e"}, answer)
	_, metrics := get(t, base+"/metrics")
	require.Contains(t, metrics, server.SendsMetric+`{caller_kind="session",outcome="stored",reason=""} 1`)
	require.Contains(t, metrics, server.ReadyMetric+" 1\n")

	process.Terminate(t)
	process.WaitExit(t, "SIGTERM")
	require.Zero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
	for line := range strings.Lines(process.Output.String()) {
		require.True(t, json.Valid([]byte(line)), line)
	}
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
		{name: "remote server", environ: []string{"NATS_URLS=nats://hub.example:4222", "NATS_SERVICE_TOKEN_FILE=/run/token", listen}, code: 1, err: "ENVOY_ALLOW_REMOTE_NATS=1"},
	} {
		var out, errors bytes.Buffer
		require.Equal(t, row.code, run(t.Context(), row.args, row.environ, &out, &errors), row.name)
		require.Contains(t, out.String(), row.out, row.name)
		require.Contains(t, errors.String(), row.err, row.name)
	}
}
