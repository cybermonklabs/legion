package main

import (
	"net"
	"net/http/httptrace"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
)

//nolint:paralleltest // it asserts a real process's thirteen-second drain deadline.
func TestBuiltReceiverStopsAtItsDeadlineWhenNATSIsSilent(t *testing.T) {
	server, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	intaketest.MakeStores(t, conn)
	process, _, observations := receiverProcess(t, url)
	awaitCLIHealth(t, process, observations, "/readyz", 200)
	resume := server.Freeze(t)
	defer resume()
	at := process.Terminate(t)
	select {
	case <-process.Exited:
	case <-time.After(14 * time.Second):
		t.Fatalf("receiver outlived its drain limit: %s", process.Output.String())
	}
	require.NotZero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
	require.Less(t, time.Since(at), 14*time.Second)
	require.Contains(t, process.Output.String(), "receiver stop failed")
}

//nolint:paralleltest // it holds the real publish acknowledgement across a stop signal.
func TestBuiltReceiverDrainsAnAcknowledgementInFlight(t *testing.T) {
	server, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	intaketest.MakeStores(t, conn)
	process, public, observations := receiverProcess(t, url)
	awaitCLIHealth(t, process, observations, "/readyz", 200)
	resume := sync.OnceFunc(server.FreezeReplies(t))
	defer resume()
	request := intaketest.GitHubRequest(t, public+"/webhook/github", "push", "held-over-signal", []byte(`{}`), nil)
	wrote, responded := make(chan struct{}), make(chan struct{})
	trace := &httptrace.ClientTrace{
		WroteRequest:         func(httptrace.WroteRequestInfo) { close(wrote) },
		GotFirstResponseByte: sync.OnceFunc(func() { close(responded) }),
	}
	request = request.WithContext(httptrace.WithClientTrace(request.Context(), trace))
	answered := make(chan int, 1)
	go func() { answered <- intaketest.Send(t, request) }()
	testwait.Receive(t, "signed request to be sent in full", wrote)
	at := process.Terminate(t)
	awaitCLIHealth(t, process, observations, "/readyz", 503)
	// The held request stays unanswered through the whole five-second pre-stop, until the receiver
	// closes its public listener to drain HTTP: a new connection is refused only from then.
	address := strings.TrimPrefix(public, "http://")
	testwait.Until(t, "receiver to close its public listener", func() (string, bool) {
		conn, err := net.DialTimeout("tcp", address, time.Second)
		if err != nil {
			return err.Error(), true
		}
		_ = conn.Close()
		return "", false
	})
	// responded closes at the first byte of the answer; Send returns only once the whole body
	// is read, so an answer begun early would hide behind a body finished after the release.
	select {
	case <-responded:
		t.Fatal("request began its answer before its held acknowledgement was released")
	default:
	}
	resume()
	require.Equal(t, 200, testwait.Receive(t, "the held delivery's acknowledged answer", answered))
	process.WaitExit(t, "HTTP and NATS drain")
	require.Zero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
	require.Less(t, time.Since(at), 13*time.Second)
}
