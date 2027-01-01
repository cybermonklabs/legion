package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/intaketest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue/queuetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

var shortBounds = []string{"-ldflags", "-X main.drainLimitBuild=1s -X main.githubBoundBuild=2s"}

type backend struct {
	name, write string
	fixture     func(testing.TB, queuetest.Hook) *queuetest.Fixture
}

var builtBackends = []backend{
	{"PubSub", "Publish", queuetest.NewPubSub},
	{"SQS", "SendMessage", func(t testing.TB, hook queuetest.Hook) *queuetest.Fixture {
		return queuetest.NewSQS(t, time.Now, hook)
	}},
}

func queueEnvironment(t *testing.T, fixture *queuetest.Fixture) []string {
	t.Helper()
	ci, _ := fixture.Addresses(t, "ci")
	other, _ := fixture.Addresses(t, "other")
	return append(fixture.Env(), "ENVOY_INTAKE_QUEUE_CI="+ci, "ENVOY_INTAKE_QUEUE_OTHER="+other)
}

func receiverProcess(t *testing.T, fixture *queuetest.Fixture, environment ...string) (*cmdtest.Process, string, string) {
	t.Helper()
	return receiverProcessOf(t, cmdtest.Build(t, name), false, append(queueEnvironment(t, fixture), environment...)...)
}

func shortBoundsProcess(t *testing.T, fixture *queuetest.Fixture, environment ...string) (*cmdtest.Process, string, string) {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: name, Flags: shortBounds})
	return receiverProcessOf(t, binary, false, append(queueEnvironment(t, fixture), environment...)...)
}

func receiverProcessOf(t *testing.T, binary string, platformPort bool, environment ...string) (*cmdtest.Process, string, string) {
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
			everyAddress, err := net.Listen("tcp", ":0")
			if err != nil {
				return err
			}
			port := strconv.Itoa(everyAddress.Addr().(*net.TCPAddr).Port)
			if err := everyAddress.Close(); err != nil {
				return err
			}
			addr, listen = net.JoinHostPort(host, port), "PORT="+port
		}
		command := exec.Command(binary)
		command.Env = append([]string{
			"ENVOY_GITHUB_WEBHOOK_SECRET=" + intaketest.GitHubSecret, "ENVOY_SLACK_SIGNING_SECRET=" + intaketest.SlackSecret,
			listen, "ENVOY_INTAKE_METRICS_LISTEN=" + metrics,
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

func readQueued(t *testing.T, q queue.Queue) delivery.Stored {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 3*time.Second)
	defer cancel()
	taken, err := q.Take(ctx, 1)
	require.NoError(t, err)
	require.Len(t, taken, 1)
	stored, err := delivery.Read(taken[0].Message())
	require.NoError(t, err)
	require.NoError(t, taken[0].Confirm(ctx))
	return stored
}

func TestStopDrainsAndMakesNoConsumer(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	fixture := queuetest.NewPubSub(t, func(_ context.Context, op, _ string) error {
		if op == "Pull" || op == "CreateSubscription" {
			reads.Add(1)
		}
		return nil
	})
	process, public, observations := receiverProcess(t, fixture)
	awaitCLIHealth(t, process, observations, "/readyz", 200)
	github := intaketest.GitHubRequest(t, public+"/webhook/github", "push", "cli-github", []byte(`{"ref":"refs/heads/main"}`), nil)
	require.Equal(t, 200, intaketest.Send(t, github))
	slack := []byte(`{"type":"event_callback","event_id":"cli-slack","event":{"type":"app_mention"}}`)
	require.Equal(t, 200, intaketest.Send(t, intaketest.SlackRequest(t, public+"/webhook/slack", slack, time.Now())))
	process.Terminate(t)
	process.WaitExit(t, "graceful shutdown")
	require.Zero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
	require.Zero(t, reads.Load(), "the receiver tried to read or create a subscription")
	_, other := fixture.Queue(t, "other")
	ids := []string{readQueued(t, other).ID(), readQueued(t, other).ID()}
	require.ElementsMatch(t, []string{"cli-github", "cli-slack"}, ids)
	require.Positive(t, reads.Load(), "the probe did not see the test's receipt read")
	before := reads.Load()
	fixture.RequirePubSubSubscriptionCreationDenied(t, testwait.Context(t), "other")
	require.Equal(t, before+1, reads.Load(), "the probe did not see the refused CreateSubscription")
	for _, line := range strings.Split(strings.TrimSpace(process.Output.String()), "\n") {
		var record map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &record), line)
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
	require.Contains(t, out.String(), "ENVOY_INTAKE_QUEUE_CI")
	require.Contains(t, out.String(), "ENVOY_INTAKE_QUEUE_OTHER")
	require.NotContains(t, out.String(), "NATS_")
	require.Empty(t, errors.String(), "--help writes usage once, to stdout only")
}
