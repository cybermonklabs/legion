package main

import (
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/intaketest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/receiver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
)

func TestBuiltReceiverStopsAtItsDeadlineWhenNATSIsSilent(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	intaketest.MakeStores(t, conn)
	process, _, observations := shortBoundsProcess(t, url)
	awaitCLIHealth(t, process, observations, "/readyz", 200)
	resume := server.Freeze(t)
	defer resume()
	process.Terminate(t)
	process.WaitExit(t, "drain deadline")
	require.NotZero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
	require.Equal(t, 1, loggedLines(process, "receiver stop failed"), process.Output.String())
	require.Zero(t, loggedLines(process, receiver.StoppedLine), process.Output.String())
}

func TestBuiltReceiverDrainsAnAcknowledgementInFlight(t *testing.T) {
	t.Parallel()
	for _, protocol := range []string{"HTTP/1.1", "h2c"} {
		t.Run(protocol, func(t *testing.T) {
			t.Parallel()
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
			process.Terminate(t)
			address := strings.TrimPrefix(public, "http://")
			testwait.Until(t, "receiver to close its public listener", func() (string, bool) {
				conn, err := net.DialTimeout("tcp", address, time.Second)
				if err != nil {
					return err.Error(), true
				}
				_ = conn.Close()
				return "", false
			})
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
		})
	}
}
