package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/intaketest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue/queuetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/receiver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
)

func loggedLines(process *cmdtest.Process, message string) int {
	count := 0
	for line := range strings.Lines(process.Output.String()) {
		var logged struct {
			Msg string `json:"msg"`
		}
		if json.Unmarshal([]byte(line), &logged) == nil && logged.Msg == message {
			count++
		}
	}
	return count
}

func TestCloudRunPlatformVariablesAreNotSettings(t *testing.T) {
	t.Parallel()
	fixture := queuetest.NewPubSub(t, nil)
	env := append(queueEnvironment(t, fixture),
		"K_SERVICE=receiver",
		"K_REVISION=revision",
		"K_CONFIGURATION=configuration",
		"CLOUD_RUN_TIMEOUT_SECONDS=10",
	)
	process, public, _ := receiverProcessOf(t, cmdtest.Build(t, name), true, env...)
	awaitCLIHealth(t, process, public, "/readyz", http.StatusOK)
}

func TestThePublicPortAnswersReadyz(t *testing.T) {
	t.Parallel()
	fixture := queuetest.NewPubSub(t, nil)
	process, public, observations := receiverProcess(t, fixture)
	awaitCLIHealth(t, process, observations, "/readyz", http.StatusOK)
	awaitCLIHealth(t, process, public, "/readyz", http.StatusOK)
	client := &http.Client{Timeout: time.Second}
	for _, row := range []struct {
		method, path, allow string
		want                int
	}{
		{http.MethodGet, "/healthz", "", 200},
		{http.MethodPost, "/readyz", "GET", 405},
		{http.MethodGet, "/metrics", "", 404},
		{http.MethodGet, "/webhook/github", "POST", 405},
	} {
		req, err := http.NewRequest(row.method, public+row.path, nil)
		require.NoError(t, err)
		resp, err := client.Do(req)
		require.NoError(t, err)
		resp.Body.Close()
		require.Equal(t, row.want, resp.StatusCode, row.path)
		require.Equal(t, row.allow, resp.Header.Get("Allow"), row.path)
	}
}

func TestBuiltReceiverSecondSignalEndsDrain(t *testing.T) {
	t.Parallel()
	fixture, held := holdWrites(t, builtBackends[0])
	process, public, observations := receiverProcess(t, fixture)
	awaitCLIHealth(t, process, observations, "/readyz", 200)
	request := intaketest.GitHubRequest(t, public+"/webhook/github", "push", "held-for-signal", []byte(`{}`), nil)
	startWebhook(http.DefaultClient, request)
	testwait.Receive(t, "the queue to hold the write", held.entered)
	process.Terminate(t)
	awaitCLIHealth(t, process, observations, "/readyz", 503)
	require.NoError(t, process.Cmd.Process.Signal(syscall.SIGTERM))
	process.WaitExit(t, "second signal")
	require.NotZero(t, process.Cmd.ProcessState.ExitCode())
	require.Zero(t, loggedLines(process, receiver.StoppedLine), process.Output.String())
}

func h2cClient(t *testing.T) *http.Client {
	t.Helper()
	var protocols http.Protocols
	protocols.SetUnencryptedHTTP2(true)
	transport := &http.Transport{Protocols: &protocols, MaxConnsPerHost: 1}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 12 * time.Second}
}

func h2Answer(client *http.Client, req *http.Request) (int, error) {
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.ProtoMajor != 2 {
		return resp.StatusCode, fmt.Errorf("received %s, want HTTP/2", resp.Proto)
	}
	_, err = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, err
}

func TestAnH2CRequestIsStoredAndAnswered(t *testing.T) {
	t.Parallel()
	fixture := queuetest.NewPubSub(t, nil)
	process, public, observations := receiverProcess(t, fixture)
	awaitCLIHealth(t, process, observations, "/readyz", 200)
	client := h2cClient(t)
	payload := []byte(`{"ref":"refs/heads/main"}`)
	for _, id := range []string{"invalid", "signed", "signed"} {
		req := intaketest.GitHubRequest(t, public+"/webhook/github", "push", id, payload, map[string]string{"X-GitHub-Hook-Installation-Target-ID": "123456"})
		want := http.StatusOK
		if id == "invalid" {
			req.Header.Del("X-Hub-Signature-256")
			req.Header.Set("X-GitHub-Hook-Installation-Target-ID", "forged-target-id")
			want = http.StatusUnauthorized
		}
		status, err := h2Answer(client, req)
		require.NoError(t, err)
		require.Equal(t, want, status, id)
	}
	_, other := fixture.Queue(t, "other")
	for range 2 {
		stored := readQueued(t, other)
		require.Equal(t, "signed", stored.ID())
		require.Equal(t, payload, stored.Body)
		require.Equal(t, "123456", stored.Header.Get("X-GitHub-Hook-Installation-Target-ID"))
	}
	require.NotContains(t, process.Output.String(), "forged-target-id")
}

func TestTwoH2CRequestsOnOneConnectionEachGetTheirOwnBound(t *testing.T) {
	t.Parallel()
	fixture := queuetest.NewPubSub(t, nil)
	process, public, observations := receiverProcess(t, fixture)
	awaitCLIHealth(t, process, observations, "/readyz", 200)
	type answer struct {
		status int
		err    error
	}
	client := h2cClient(t)
	start := func(req *http.Request) (net.Conn, *io.PipeWriter, <-chan answer) {
		t.Helper()
		body, send := io.Pipe()
		t.Cleanup(func() { send.Close() })
		req.Body = body
		connections, headers, done := make(chan net.Conn, 1), make(chan struct{}, 1), make(chan answer, 1)
		trace := &httptrace.ClientTrace{
			GotConn:      func(info httptrace.GotConnInfo) { connections <- info.Conn },
			WroteHeaders: func() { headers <- struct{}{} },
		}
		go func() {
			status, err := h2Answer(client, req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
			done <- answer{status, err}
		}()
		select {
		case <-headers:
			return <-connections, send, done
		case result := <-done:
			t.Fatalf("stream did not write headers: %+v", result)
		}
		panic("unreachable")
	}
	conn1, _, first := start(intaketest.SlackRequest(t, public+"/webhook/slack", []byte(`{"type":"event_callback","event_id":"too-slow"}`), time.Now()))
	conn2, send, second := start(intaketest.GitHubRequest(t, public+"/webhook/github", "push", "in-time", []byte(`{}`), nil))
	require.Same(t, conn1, conn2, "requests were not multiplexed on one socket")
	got := testwait.Receive(t, "the Slack stream to reach its shorter bound", first)
	require.NoError(t, got.err)
	require.Equal(t, http.StatusServiceUnavailable, got.status)
	select {
	case got := <-second:
		t.Fatalf("the first stream's bound ended the second stream: %+v", got)
	default:
	}
	_, err := io.WriteString(send, `{}`)
	require.NoError(t, err)
	require.NoError(t, send.Close())
	got = testwait.Receive(t, "second stream to store its body", second)
	require.NoError(t, got.err)
	require.Equal(t, http.StatusOK, got.status)
	_, other := fixture.Queue(t, "other")
	require.Equal(t, "in-time", readQueued(t, other).ID())
}
