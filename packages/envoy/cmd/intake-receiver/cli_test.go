package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/queue"
	"github.com/sjawhar/envoy/internal/intake/queue/queuetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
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

type heldPublishDiagnostic struct {
	stream  string
	entered chan<- string
	release <-chan struct{}
	mu      sync.Mutex
	first   sync.Once
}

func (w *heldPublishDiagnostic) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if bytes.Contains(data, []byte(`"msg":"intake Pub/Sub publish unconfirmed"`)) {
		w.first.Do(func() { w.entered <- w.stream })
		<-w.release
	}
	return len(data), nil
}

func TestReceiverPublishDiagnosticDoesNotBlockAnotherDeadline(t *testing.T) {
	const childEnv = "ENVOY_TEST_HELD_PUBLISH_DIAGNOSTIC"
	if os.Getenv(childEnv) == "" {
		self, err := os.Executable()
		require.NoError(t, err)
		command := exec.CommandContext(t.Context(), self, "-test.run=^TestReceiverPublishDiagnosticDoesNotBlockAnotherDeadline$")
		command.Env = append(os.Environ(), childEnv+"=1")
		output, err := command.CombinedOutput()
		require.NoError(t, err, string(output))
		return
	}
	fixture := queuetest.NewPubSub(t, func(ctx context.Context, op, _ string) error {
		if op == "Publish" {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	})
	host, ports, err := testport.LoopbackPorts(2)
	require.NoError(t, err)
	public := net.JoinHostPort(host, strconv.Itoa(ports[0]))
	observations := net.JoinHostPort(host, strconv.Itoa(ports[1]))
	env := append(queueEnvironment(t, fixture),
		"ENVOY_GITHUB_WEBHOOK_SECRET="+intaketest.GitHubSecret, "ENVOY_SLACK_SIGNING_SECRET="+intaketest.SlackSecret,
		"ENVOY_INTAKE_LISTEN="+public, "ENVOY_INTAKE_METRICS_LISTEN="+observations)
	for _, item := range fixture.Env() {
		key, value, ok := strings.Cut(item, "=")
		require.True(t, ok)
		t.Setenv(key, value)
	}
	githubBoundBuild = "300ms"
	entered, release := make(chan string, 2), make(chan struct{})
	defer close(release)
	stdout := &heldPublishDiagnostic{stream: "stdout", entered: entered, release: release}
	stderr := &heldPublishDiagnostic{stream: "stderr", entered: entered, release: release}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := make(chan struct{})
	var code int
	go func() {
		code = run(ctx, stopWindowOf(ctx), nil, env, stdout, stderr)
		close(stopped)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "receiver to stop", stopped)
		require.Zero(t, code)
	})
	testwait.Until(t, "receiver to be ready", func() (int, bool) {
		status, _ := cliHealth(t, "http://"+observations, "/readyz")
		return status, status == http.StatusOK
	})
	webhook := func(id string) webhookAnswer {
		request := intaketest.GitHubRequest(t, "http://"+public+"/webhook/github", "push", id, []byte(`{}`), nil)
		answered, _ := startWebhook(&http.Client{Timeout: time.Second}, request)
		return testwait.Receive(t, "refusal answer", answered)
	}
	first := webhook("diagnostic-that-waits")
	require.NoError(t, first.err)
	require.Equal(t, http.StatusServiceUnavailable, first.status)
	stream := testwait.Receive(t, "first publish diagnostic to block", entered)
	second := webhook("separate-refusal")
	require.NoError(t, second.err, "the second refusal must finish while the first diagnostic is blocked")
	require.Equal(t, http.StatusServiceUnavailable, second.status)
	require.Equal(t, "stdout", stream)
	client := &http.Client{Timeout: 2 * time.Second}
	pending := make([]<-chan webhookAnswer, 66)
	for i := range pending {
		request := intaketest.GitHubRequest(t, "http://"+public+"/webhook/github", "push", "overflow-"+strconv.Itoa(i), []byte(`{}`), nil)
		pending[i], _ = startWebhook(client, request)
	}
	for _, answer := range pending {
		result := testwait.Receive(t, "overflow refusal answer", answer)
		require.NoError(t, result.err)
		require.Equal(t, http.StatusServiceUnavailable, result.status)
	}
	testwait.Until(t, "running receiver to count dropped diagnostics", func() (int, bool) {
		response, err := client.Get("http://" + observations + "/metrics")
		if err != nil {
			return 0, false
		}
		defer response.Body.Close()
		require.Equal(t, http.StatusOK, response.StatusCode)
		body, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		for line := range strings.SplitSeq(string(body), "\n") {
			if number, ok := strings.CutPrefix(line, "envoy_intake_publish_diagnostics_dropped_total "); ok {
				count, err := strconv.Atoi(number)
				require.NoError(t, err)
				return count, count > 0
			}
		}
		return 0, false
	})
	cancel()
	select {
	case <-stopped:
		require.Zero(t, code)
	case <-time.After(time.Second):
		t.Fatal("receiver stop waited for the blocked stdout write")
	}
}

func TestBuiltReceiverAnswersWhenStdoutHasNoReader(t *testing.T) {
	t.Parallel()
	fixture := queuetest.NewPubSub(t, func(ctx context.Context, op, _ string) error {
		if op == "Publish" {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	})
	host, ports, err := testport.LoopbackPorts(2)
	require.NoError(t, err)
	public := net.JoinHostPort(host, strconv.Itoa(ports[0]))
	observations := net.JoinHostPort(host, strconv.Itoa(ports[1]))
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: name, Flags: shortBounds})
	command := exec.Command(binary)
	command.Env = append(queueEnvironment(t, fixture),
		"ENVOY_GITHUB_WEBHOOK_SECRET="+intaketest.GitHubSecret, "ENVOY_SLACK_SIGNING_SECRET="+intaketest.SlackSecret,
		"ENVOY_INTAKE_LISTEN="+public, "ENVOY_INTAKE_METRICS_LISTEN="+observations)
	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	defer writer.Close()
	require.NoError(t, reader.Close())
	command.Stdout, command.Stderr = writer, t.Output()
	require.NoError(t, command.Start())
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	t.Cleanup(func() {
		defer command.Process.Kill()
		_ = command.Process.Signal(os.Interrupt)
		require.NoError(t, testwait.Receive(t, "receiver to stop", exited))
	})
	testwait.Until(t, "receiver with closed stdout to be ready", func() (int, bool) {
		code, _ := cliHealth(t, "http://"+observations, "/readyz")
		return code, code == http.StatusOK
	})
	for i := range 2 {
		request := intaketest.GitHubRequest(t, "http://"+public+"/webhook/github", "push", "closed-stdout-"+strconv.Itoa(i), []byte(`{}`), nil)
		require.Equal(t, http.StatusServiceUnavailable, intaketest.Send(t, request))
	}
}

func TestPublishDiagnosticQueueBoundsPendingLines(t *testing.T) {
	t.Parallel()
	entered, release := make(chan string, 1), make(chan struct{})
	stdout := &heldPublishDiagnostic{stream: "stdout", entered: entered, release: release}
	registry := metrics.New()
	logger, stop := publishDiagnosticLogger(stdout, registry)
	defer func() {
		close(release)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		stop(ctx)
	}()
	const message = "intake Pub/Sub publish unconfirmed"
	testwait.Returns(t, "first diagnostic to queue", func() {
		logger.Warn(message)
	})
	require.Equal(t, "stdout", testwait.Receive(t, "first diagnostic to reach the blocked writer", entered))
	testwait.Returns(t, "remaining diagnostic offers to finish", func() {
		for range 67 {
			logger.Warn(message)
		}
	})
	const metric = "envoy_intake_publish_diagnostics_dropped_total"
	require.Contains(t, string(registry.Text(metric)), "\n"+metric+" 3\n")
}

func TestPublishDiagnosticQueueDrainsPendingLines(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		stdout, sink := io.Pipe()
		defer stdout.Close()
		defer sink.Close()
		registry := metrics.New()
		logger, stop := publishDiagnosticLogger(sink, registry)
		logger.Warn("first diagnostic")
		logger.Warn("second diagnostic")
		before := time.Now()
		done := make(chan struct{})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		go func() {
			stop(ctx)
			close(done)
		}()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("diagnostic drain returned with queued records")
		default:
		}
		timeout := time.AfterFunc(2*time.Second, func() { _ = stdout.CloseWithError(errors.New("missing diagnostic after drain")) })
		defer timeout.Stop()
		decoder := json.NewDecoder(stdout)
		for _, message := range []string{"first diagnostic", "second diagnostic"} {
			var line map[string]any
			require.NoError(t, decoder.Decode(&line))
			require.Equal(t, message, line["msg"])
		}
		<-done
		require.Equal(t, before, time.Now(), "drain waited past the last diagnostic")
		logger.Warn("late diagnostic")
		const metric = "envoy_intake_publish_diagnostics_dropped_total"
		require.Contains(t, string(registry.Text(metric)), "\n"+metric+" 1\n")
	})
}

func TestPublishDiagnosticQueueStopsWithABlockedSink(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		entered, release := make(chan string, 1), make(chan struct{})
		defer close(release)
		sink := &heldPublishDiagnostic{stream: "stdout", entered: entered, release: release}
		logger, stop := publishDiagnosticLogger(sink, metrics.New())
		logger.Warn("intake Pub/Sub publish unconfirmed")
		require.Equal(t, "stdout", <-entered)
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		done := make(chan struct{})
		before := time.Now()
		go func() {
			stop(ctx)
			close(done)
		}()
		select {
		case <-done:
			require.Equal(t, 100*time.Millisecond, time.Since(before))
		case <-time.After(200 * time.Millisecond):
			t.Fatal("diagnostic drain blocked past its deadline")
		}
	})
}
