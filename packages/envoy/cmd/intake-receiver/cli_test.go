package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

func receiverProcess(t *testing.T, url string, environment ...string) (*cmdtest.Process, string, string) {
	t.Helper()
	return receiverProcessWithPort(t, url, false, environment...)
}

func receiverProcessWithPort(t *testing.T, url string, platformPort bool, environment ...string) (*cmdtest.Process, string, string) {
	t.Helper()
	return receiverProcessOf(t, cmdtest.Build(t, name), url, platformPort, environment...)
}

// receiverProcessOf starts binary, a build of the receiver, as receiverProcessWithPort starts the
// plain build.
func receiverProcessOf(t *testing.T, binary, url string, platformPort bool, environment ...string) (*cmdtest.Process, string, string) {
	t.Helper()
	var process *cmdtest.Process
	var public, observations string
	err := testport.RetryAddressInUse(func() error {
		host, ports, err := testport.LoopbackPorts(2)
		if err != nil {
			return err
		}
		addr, metrics := net.JoinHostPort(host, strconv.Itoa(ports[0])), net.JoinHostPort(host, strconv.Itoa(ports[1]))
		listen := "ENVOY_INTAKE_LISTEN=" + addr
		if platformPort {
			listen = "PORT=" + strconv.Itoa(ports[0])
		}
		command := exec.Command(binary)
		command.Env = append([]string{
			"ENVOY_GITHUB_WEBHOOK_SECRET=" + intaketest.GitHubSecret, "ENVOY_SLACK_SIGNING_SECRET=" + intaketest.SlackSecret,
			"NATS_URLS=" + url, listen, "ENVOY_INTAKE_METRICS_LISTEN=" + metrics,
		}, environment...)
		process = cmdtest.Start(t, name, command)
		testwait.Until(t, "receiver to bind or refuse its listeners", func() (string, bool) {
			output := process.Output.String()
			if strings.Contains(output, "intake receiver started") {
				return output, true
			}
			select {
			case <-process.Exited:
				return output, true
			default:
				return output, false
			}
		})
		if strings.Contains(process.Output.String(), "address already in use") {
			<-process.Exited
			return errors.New(process.Output.String())
		}
		public, observations = "http://"+addr, "http://"+metrics
		return nil
	})
	require.NoError(t, err)
	return process, public, observations
}

func cliHealth(t *testing.T, base, path string) (int, listenerwire.Health) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, base+path, nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, listenerwire.Health{}
	}
	defer response.Body.Close()
	var body listenerwire.Health
	require.NoError(t, json.NewDecoder(response.Body).Decode(&body))
	return response.StatusCode, body
}

func awaitCLIHealth(t *testing.T, process *cmdtest.Process, base, path string, status int) {
	t.Helper()
	testwait.Until(t, "receiver "+path+" to answer", func() (int, bool) {
		select {
		case <-process.Exited:
			t.Fatalf("receiver exited early: %s", process.Output.String())
		default:
		}
		code, _ := cliHealth(t, base, path)
		return code, code == status
	})
}

//nolint:paralleltest // it asserts shutdown on a real process.
func TestStopDrainsWithinEightSecondsAndWaitsForNoReadiness(t *testing.T) {
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	intaketest.MakeStores(t, conn)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	advisories, err := conn.SubscribeSync("$JS.EVENT.ADVISORY.CONSUMER.CREATED.>")
	require.NoError(t, err)
	defer advisories.Unsubscribe()
	require.NoError(t, conn.Flush())
	process, public, observations := receiverProcess(t, url)
	awaitCLIHealth(t, process, observations, "/readyz", 200)
	github := intaketest.GitHubRequest(t, public+"/webhook/github", "push", "cli-github", []byte(`{"ref":"refs/heads/main"}`), nil)
	require.Equal(t, 200, intaketest.Send(t, github))
	slack := []byte(`{"type":"event_callback","event_id":"cli-slack","event":{"type":"app_mention"}}`)
	require.Equal(t, 200, intaketest.Send(t, intaketest.SlackRequest(t, public+"/webhook/slack", slack, time.Now())))
	for _, route := range delivery.Routes() {
		messages := intaketest.Take(t, js, route, 1)
		d, err := delivery.Read(testnats.Context(t), messages[0], nil)
		require.NoError(t, err)
		require.Equal(t, "cli-"+string(route), d.SenderID)
	}
	// Exercise object put and duplicate-attempt deletion while the advisory tap
	// is live. The test's own readbacks above use only the existing durables.
	large := bytes.Repeat([]byte("x"), 600<<10)
	for range 2 {
		require.Equal(t, 200, intaketest.Send(t, intaketest.GitHubRequest(t, public+"/webhook/github", "push", "cli-large", large, nil)))
	}
	signalled := process.Terminate(t)
	process.WaitExit(t, "graceful shutdown")
	require.Less(t, time.Since(signalled), 4*time.Second, "idle receiver waited before shutting down")
	require.Zero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
	require.Less(t, time.Since(signalled), 8*time.Second)
	for _, line := range strings.Split(strings.TrimSpace(process.Output.String()), "\n") {
		var record map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &record), line)
	}
	require.Contains(t, process.Output.String(), "intake receiver started")
	require.Contains(t, process.Output.String(), "intake receiver stopped")
	require.NoError(t, conn.Flush())
	pending, _, err := advisories.Pending()
	require.NoError(t, err)
	require.Zero(t, pending, "receiver created a consumer")
}

func TestTheBuiltReceiverRefusesAbsentStoresAndDurables(t *testing.T) {
	t.Parallel()
	for _, absent := range []string{bus.IntakeDeliveriesStream, "OBJ_" + bus.IntakeBodiesBucket, bus.IntakeGitHubDurable, bus.IntakeSlackDurable} {
		t.Run(absent, func(t *testing.T) {
			url := testnats.URL(t)
			conn := testnats.Connect(t, url)
			intaketest.MakeStores(t, conn)
			js, err := conn.JetStream(testnats.MaxWait(t))
			require.NoError(t, err)
			if strings.HasPrefix(absent, "envoy-intake-") {
				require.NoError(t, js.DeleteConsumer(bus.IntakeDeliveriesStream, absent))
			} else {
				require.NoError(t, js.DeleteStream(absent))
			}
			process, _, _ := receiverProcess(t, url)
			process.WaitExit(t, "missing store refusal")
			require.Equal(t, 1, process.Cmd.ProcessState.ExitCode(), process.Output.String())
			require.Contains(t, process.Output.String(), strings.TrimPrefix(absent, "OBJ_"))
			if strings.HasPrefix(absent, "envoy-intake-") {
				_, err = js.ConsumerInfo(bus.IntakeDeliveriesStream, absent)
				require.ErrorIs(t, err, nats.ErrConsumerNotFound)
			} else {
				_, err = js.StreamInfo(absent)
				require.ErrorIs(t, err, nats.ErrStreamNotFound)
			}
		})
	}
}

func TestBuiltReceiverHelpNamesOnlyItsSettings(t *testing.T) {
	t.Parallel()
	command := exec.Command(cmdtest.Build(t, name), "--help")
	command.Env = []string{}
	var out, errors bytes.Buffer
	command.Stdout, command.Stderr = &out, &errors
	require.NoError(t, command.Run())
	require.Equal(t, 1, strings.Count(out.String(), "usage: "+name))
	require.Empty(t, errors.String(), "--help writes usage once, to stdout only")
	require.NotContains(t, out.String(), "ENVOY_VERDICT_APP_ID")
}
