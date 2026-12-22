package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

func TestCloudRunPlatformVariablesAreNotSettings(t *testing.T) {
	t.Parallel()
	rig := intaketest.NewRig(t)
	process, public, _ := receiverProcessWithPort(t, rig.URL, true, "K_SERVICE=receiver", "K_REVISION=revision", "K_CONFIGURATION=configuration")
	awaitCLIHealth(t, process, public, "/readyz", http.StatusOK)
}

func TestThePublicPortAnswersReadyz(t *testing.T) {
	t.Parallel()
	rig := intaketest.NewRig(t)
	process, public, observations := receiverProcess(t, rig.URL)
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

func TestBuiltReceiverWaitsPastTenSecondsForFirstNATSConnection(t *testing.T) {
	t.Parallel()
	rig := intaketest.NewRig(t)
	proxy := testnats.StartProxy(t, rig.URL)
	proxy.Cut()
	process, public, observations := receiverProcess(t, proxy.URL())
	awaitCLIHealth(t, process, observations, "/readyz", http.StatusServiceUnavailable)
	select {
	case <-process.Exited:
		t.Fatalf("receiver exited waiting for first NATS connection: %s", process.Output.String())
	case <-time.After(11 * time.Second):
	}
	for _, path := range []string{"/healthz", "/readyz"} {
		status, health := cliHealth(t, public, path)
		want := http.StatusOK
		if path == "/readyz" {
			want = http.StatusServiceUnavailable
		}
		require.Equal(t, want, status, path)
		require.Equal(t, listenerwire.HealthStarting, health.Status, path)
	}
	proxy.Restore()
	awaitCLIHealth(t, process, public, "/readyz", http.StatusOK)
	proxy.Cut()
	awaitCLIHealth(t, process, public, "/readyz", http.StatusServiceUnavailable)
	status, health := cliHealth(t, public, "/healthz")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, listenerwire.HealthDegraded, health.Status)
	proxy.Restore()
	awaitCLIHealth(t, process, public, "/readyz", http.StatusOK)
}

func TestBuiltReceiverBoundsStoreChecksAfterConnecting(t *testing.T) {
	t.Parallel()
	rig := intaketest.NewRig(t)
	proxy := testnats.StartProxy(t, rig.URL)
	held := proxy.Withhold("$JS.API.STREAM.INFO."+bus.IntakeDeliveriesStream, "")
	defer held.Release()
	process, _, observations := receiverProcess(t, proxy.URL())
	at := time.Now()
	testwait.Receive(t, "first store check to reach the connected NATS proxy", held.Held())
	awaitCLIHealth(t, process, observations, "/readyz", 503)
	process.WaitExit(t, "bounded store check")
	require.Equal(t, 1, process.Cmd.ProcessState.ExitCode(), process.Output.String())
	require.Less(t, time.Since(at), 9*time.Second)
	require.Contains(t, process.Output.String(), bus.IntakeDeliveriesStream)
}

func TestBuiltReceiverCancelsFirstNATSConnectionOnSignal(t *testing.T) {
	t.Parallel()
	rig := intaketest.NewRig(t)
	proxy := testnats.StartProxy(t, rig.URL)
	proxy.Cut()
	process, _, observations := receiverProcess(t, proxy.URL())
	awaitCLIHealth(t, process, observations, "/readyz", http.StatusServiceUnavailable)
	at := process.Terminate(t)
	process.WaitExit(t, "cancelled first NATS connection")
	require.Zero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
	require.Less(t, time.Since(at), 4*time.Second)
}

//nolint:paralleltest // it asserts the second signal's one-second process exit bound.
func TestBuiltReceiverSecondSignalEndsDrain(t *testing.T) {
	server, url := testnats.Start(t)
	intaketest.MakeStores(t, testnats.Connect(t, url))
	process, _, observations := receiverProcess(t, url)
	awaitCLIHealth(t, process, observations, "/readyz", 200)
	resume := server.Freeze(t)
	defer resume()
	process.Terminate(t)
	awaitCLIHealth(t, process, observations, "/readyz", 503)
	second := time.Now()
	require.NoError(t, process.Cmd.Process.Signal(syscall.SIGTERM))
	process.WaitExit(t, "second signal")
	require.NotZero(t, process.Cmd.ProcessState.ExitCode())
	require.Less(t, time.Since(second), time.Second)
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
	rig := intaketest.NewRig(t)
	process, public, observations := receiverProcess(t, rig.URL)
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
	info, err := rig.JS.StreamInfo(bus.IntakeDeliveriesStream)
	require.NoError(t, err)
	require.EqualValues(t, 1, info.State.Msgs)
	msg := intaketest.Take(t, rig.JS, delivery.GitHub, 1)[0]
	require.Empty(t, msg.Header.Get("X-GitHub-Hook-Installation-Target-ID"))
	receipt, err := delivery.Read(testnats.Context(t), msg, nil)
	require.NoError(t, err)
	require.Equal(t, "signed", receipt.SenderID)
	require.Equal(t, payload, receipt.Body)
	require.NotContains(t, process.Output.String(), "forged-target-id")
}

func TestTwoH2CRequestsOnOneConnectionEachGetSevenSeconds(t *testing.T) {
	t.Parallel()
	rig := intaketest.NewRig(t)
	process, public, observations := receiverProcess(t, rig.URL)
	awaitCLIHealth(t, process, observations, "/readyz", 200)
	type answer struct {
		status int
		err    error
	}
	client := h2cClient(t)
	start := func(id string) (net.Conn, time.Time, *io.PipeWriter, <-chan answer) {
		t.Helper()
		body, send := io.Pipe()
		t.Cleanup(func() { send.Close() })
		req := intaketest.GitHubRequest(t, public+"/webhook/github", "push", id, []byte(`{}`), nil)
		req.Body = body
		connections, headers, done := make(chan net.Conn, 1), make(chan time.Time, 1), make(chan answer, 1)
		trace := &httptrace.ClientTrace{
			GotConn:      func(info httptrace.GotConnInfo) { connections <- info.Conn },
			WroteHeaders: func() { headers <- time.Now() },
		}
		go func() {
			status, err := h2Answer(client, req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
			done <- answer{status, err}
		}()
		select {
		case at := <-headers:
			return <-connections, at, send, done
		case result := <-done:
			t.Fatalf("stream did not write headers: %+v", result)
		case <-time.After(3 * time.Second):
			t.Fatal("stream did not write headers on the shared TCP connection")
		}
		panic("unreachable")
	}
	conn1, at1, _, first := start("too-slow")
	time.Sleep(3 * time.Second)
	conn2, at2, send, second := start("in-time")
	require.Same(t, conn1, conn2, "requests were not multiplexed on one socket")
	got := testwait.Receive(t, "first stream to time out", first)
	require.NoError(t, got.err)
	require.Equal(t, http.StatusServiceUnavailable, got.status)
	require.GreaterOrEqual(t, time.Since(at1), 6500*time.Millisecond)
	require.Less(t, time.Since(at1), 8200*time.Millisecond)
	require.Less(t, time.Since(at2), 6500*time.Millisecond)
	select {
	case got := <-second:
		t.Fatalf("the first stream's deadline ended the second stream: %+v", got)
	default:
	}
	_, err := io.WriteString(send, `{}`)
	require.NoError(t, err)
	require.NoError(t, send.Close())
	got = testwait.Receive(t, "second stream to store its body", second)
	require.NoError(t, got.err)
	require.Equal(t, http.StatusOK, got.status)
	msg := intaketest.Take(t, rig.JS, delivery.GitHub, 1)[0]
	receipt, err := delivery.Read(testnats.Context(t), msg, nil)
	require.NoError(t, err)
	require.Equal(t, "in-time", receipt.SenderID)
}
