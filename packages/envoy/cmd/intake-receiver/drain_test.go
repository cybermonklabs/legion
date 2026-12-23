package main

import (
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
)

//nolint:paralleltest // it asserts a real process's eight-second drain deadline.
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
	case <-time.After(8500 * time.Millisecond):
		t.Fatalf("receiver outlived its drain limit: %s", process.Output.String())
	}
	require.NotZero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
	require.Less(t, time.Since(at), 8500*time.Millisecond)
	require.Contains(t, process.Output.String(), "receiver stop failed")
}

//nolint:paralleltest // it holds the real publish acknowledgement across a stop signal.
func TestBuiltReceiverDrainsAnAcknowledgementInFlight(t *testing.T) {
	for _, protocol := range []string{"HTTP/1.1", "h2c"} {
		t.Run(protocol, func(t *testing.T) {
			rig := intaketest.NewRig(t)
			proxy := testnats.StartProxy(t, rig.URL)
			process, public, observations := receiverProcess(t, proxy.URL())
			awaitCLIHealth(t, process, observations, "/readyz", 200)
			held := proxy.WithholdPublishAck(bus.IntakeDeliveriesStream, 1)
			defer held.Release()
			client := &http.Client{Timeout: 9 * time.Second}
			if protocol == "h2c" {
				client = h2cClient(t)
			}
			req := intaketest.GitHubRequest(t, public+"/webhook/github", "push", "held-over-signal", []byte(`{}`), nil)
			type result struct {
				status int
				err    error
			}
			answered := make(chan result, 1)
			go func() {
				resp, err := client.Do(req)
				if err != nil {
					answered <- result{err: err}
					return
				}
				defer resp.Body.Close()
				_, err = io.Copy(io.Discard, resp.Body)
				answered <- result{resp.StatusCode, err}
			}()
			testwait.Receive(t, "JetStream to acknowledge the stored delivery at the proxy", held.Held())
			at := process.Terminate(t)
			address := strings.TrimPrefix(public, "http://")
			testwait.Until(t, "receiver to close its public listener", func() (string, bool) {
				conn, err := net.DialTimeout("tcp", address, time.Second)
				if err != nil {
					return err.Error(), true
				}
				_ = conn.Close()
				return "", false
			})
			require.Less(t, time.Since(at), 4*time.Second, "public listener waited before draining")
			awaitCLIHealth(t, process, observations, "/readyz", 503)
			select {
			case reply := <-answered:
				t.Fatalf("delivery answered before its acknowledgement was released: %+v", reply)
			default:
			}
			held.Release()
			reply := testwait.Receive(t, "the held delivery's acknowledged answer", answered)
			require.NoError(t, reply.err)
			require.Equal(t, 200, reply.status)
			process.WaitExit(t, "HTTP and NATS drain")
			require.Zero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
			require.Less(t, time.Since(at), 8*time.Second)
		})
	}
}
