package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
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
	binary := cmdtest.Build(t, name)
	var process *cmdtest.Process
	var public, observations string
	err := testport.RetryAddressInUse(func() error {
		host, ports, err := testport.LoopbackPorts(2)
		if err != nil {
			return err
		}
		addr, metrics := net.JoinHostPort(host, strconv.Itoa(ports[0])), net.JoinHostPort(host, strconv.Itoa(ports[1]))
		command := exec.Command(binary)
		command.Env = append([]string{
			"ENVOY_GITHUB_WEBHOOK_SECRET=" + intaketest.GitHubSecret, "ENVOY_SLACK_SIGNING_SECRET=" + intaketest.SlackSecret,
			"NATS_URLS=" + url, "ENVOY_INTAKE_LISTEN=" + addr, "ENVOY_INTAKE_METRICS_LISTEN=" + metrics,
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

//nolint:paralleltest // it asserts the process's five-second pre-stop and 13-second exit bounds.
func TestBuiltReceiverCLIStoresAndStops(t *testing.T) {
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
	awaitCLIHealth(t, process, observations, "/readyz", 503)
	code, health := cliHealth(t, observations, "/readyz")
	require.Equal(t, 503, code)
	require.Equal(t, listenerwire.HealthDegraded, health.Status)
	require.Contains(t, health.Error, "accepting")
	// Out of readiness the receiver keeps storing signed deliveries on new connections for five
	// seconds, then closes its public listener. Each new connection carries one until one is
	// refused: each before it is stored, the last of them near the five-second mark, and the
	// refused one comes before the sixth second.
	fresh := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	type attempt struct {
		began  time.Time
		status int
		err    error
	}
	var stored []time.Time
	refused := testwait.Until(t, "receiver to refuse a new connection", func() (attempt, bool) {
		began := time.Now()
		response, err := fresh.Do(intaketest.SlackRequest(t, public+"/webhook/slack", slack, began))
		if err != nil {
			return attempt{began: began, err: err}, true
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return attempt{began: began, status: response.StatusCode}, true
		}
		stored = append(stored, began)
		return attempt{}, false
	})
	require.Error(t, refused.err, "a signed delivery out of readiness got %d", refused.status)
	require.NotEmpty(t, stored, "no signed delivery was stored out of readiness")
	require.Greater(t, stored[len(stored)-1].Sub(signalled), 4500*time.Millisecond, "the public listener closed before the five-second pre-stop ended")
	require.Less(t, refused.began.Sub(signalled), 6*time.Second, "a new connection was accepted after the five-second pre-stop")
	process.WaitExit(t, "graceful shutdown")
	require.Zero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
	require.Less(t, time.Since(signalled), 13*time.Second)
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

//nolint:paralleltest // it asserts the second signal's one-second process exit bound.
func TestBuiltReceiverSecondSignalEndsBootAndDrain(t *testing.T) {
	for _, boot := range []bool{true, false} {
		t.Run(map[bool]string{true: "boot", false: "drain"}[boot], func(t *testing.T) {
			url := "nats://" + testport.Refused(t)
			if !boot {
				url = testnats.URL(t)
				conn := testnats.Connect(t, url)
				intaketest.MakeStores(t, conn)
			}
			process, _, observations := receiverProcess(t, url)
			wanted := 200
			if boot {
				wanted = 503
			}
			awaitCLIHealth(t, process, observations, "/readyz", wanted)
			process.Terminate(t)
			awaitCLIHealth(t, process, observations, "/readyz", 503)
			// A degraded answer is emitted after SignalContext restored the default
			// disposition, so the second signal cannot be swallowed by registration.
			testwait.Until(t, "receiver to degrade", func() (string, bool) {
				_, body := cliHealth(t, observations, "/readyz")
				return body.Status, body.Status == listenerwire.HealthDegraded
			})
			second := time.Now()
			require.NoError(t, process.Cmd.Process.Signal(syscall.SIGTERM))
			process.WaitExit(t, "second signal")
			require.NotZero(t, process.Cmd.ProcessState.ExitCode())
			require.Less(t, time.Since(second), time.Second)
		})
	}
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
