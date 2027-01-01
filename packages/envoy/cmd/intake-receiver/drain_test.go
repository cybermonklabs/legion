package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/intaketest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue/queuetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/receiver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
)

const heldLinesEnv = "INTAKE_RECEIVER_TEST_HELD_LINES"

func TestBuiltReceiverStopsAtItsDeadlineWhenTheQueueIsSilent(t *testing.T) {
	t.Parallel()
	fixture, held := holdWrites(t, builtBackends[0])
	process, public, observations := shortBoundsProcess(t, fixture)
	awaitCLIHealth(t, process, observations, "/readyz", 200)
	request := intaketest.GitHubRequest(t, public+"/webhook/github", "push", "silent-at-stop", []byte(`{}`), nil)
	startWebhook(http.DefaultClient, request)
	testwait.Receive(t, "the queue to hold the write", held.entered)
	process.Terminate(t)
	process.WaitExit(t, "drain deadline")
	require.NotZero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
	require.Equal(t, 1, loggedLines(process, "receiver stop failed"), process.Output.String())
	require.Zero(t, loggedLines(process, receiver.StoppedLine), process.Output.String())
}

const lateExit = 2 * time.Second

//nolint:paralleltest // It measures concurrent child processes against the same stop window.
func TestAReceiverWhoseLogTakesNothingEndsItsWriteBeforeCloudRunsKill(t *testing.T) {
	const heldStart = 3 * time.Second
	for _, row := range []struct {
		name   string
		silent bool
		held   bool
	}{
		{name: "a drain that ends in time"},
		{name: "a drain that ends at its limit", silent: true},
		{name: "a signal while its start reads its settings", held: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fixture, held := holdWrites(t, builtBackends[0])
			var process *cmdtest.Process
			var at time.Time
			if row.held {
				process, at = signalWhileSettingsRead(t, fixture, heldStart)
			} else {
				var public, observations string
				env := append(queueEnvironment(t, fixture), heldLinesEnv+"=1", "GORACE="+copyGORACE())
				process, public, observations = receiverProcessOf(t, receiverCopy(t), false, env...)
				awaitCLIHealth(t, process, observations, "/readyz", 200)
				if !row.silent {
					held.release()
				}
				request := intaketest.GitHubRequest(t, public+"/webhook/github", "push", "held-over-stop", []byte(`{}`), nil)
				if row.silent {
					startWebhook(http.DefaultClient, request)
					testwait.Receive(t, "the queue to hold the write", held.entered)
				} else {
					require.Equal(t, 200, intaketest.Send(t, request))
				}
				at = process.Terminate(t)
			}
			testwait.Receive(t, "the receiver to exit after its signal", process.Exited)
			took := time.Since(at)
			t.Logf("receiver exited %s after its signal", took)
			if end := 9500 * time.Millisecond; took < end || took >= end+lateExit {
				t.Fatalf("receiver exited %s after its signal, want from %s, half a second before Cloud Run's kill, to %s: %s", took, end, end+lateExit, process.Output.String())
			}
			if row.silent {
				require.NotZero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
				require.Regexp(t, `"msg":"receiver stop failed"[^\n]*"error":"`+regexp.QuoteMeta(context.DeadlineExceeded.Error())+`"`, process.Output.String())
			} else {
				require.Zero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
				require.Contains(t, process.Output.String(), receiver.StoppedLine)
			}
		})
	}
}

const failedStopWrite = 5 * time.Second

//nolint:paralleltest // it asserts a real process's exit against its stop window, so it runs beside no other test.
func TestAReceiversStopAFailureBeganEndsItsWriteByTheFailureThoughASignalFollows(t *testing.T) {
	const heldDrain = 3 * time.Second
	for _, row := range []struct {
		name, line string
		fail       func(t *testing.T) (*cmdtest.Process, func())
	}{
		{name: "a failed start", line: "receiver start failed", fail: func(t *testing.T) (*cmdtest.Process, func()) {
			queue := "https://queue.example.com/000000000000/no-region"
			process, _, _ := receiverProcessOf(t, receiverCopy(t), false, heldLinesEnv+"=1", "GORACE="+copyGORACE(),
				"ENVOY_INTAKE_QUEUE_CI="+queue, "ENVOY_INTAKE_QUEUE_OTHER="+queue)
			return process, func() {}
		}},
		{name: "a listener that failed while a delivery held its drain", line: "receiver listener failed", fail: func(t *testing.T) (*cmdtest.Process, func()) {
			fixture, held := holdWrites(t, builtBackends[0])
			env := append(queueEnvironment(t, fixture), heldLinesEnv+"=1", "GORACE="+copyGORACE())
			process, public, observations := receiverProcessOf(t, receiverCopy(t), false, env...)
			awaitCLIHealth(t, process, observations, "/readyz", 200)
			req := intaketest.GitHubRequest(t, public+"/webhook/github", "push", "held-over-failure", []byte(`{}`), nil)
			startWebhook(&http.Client{Timeout: 20 * time.Second}, req)
			testwait.Receive(t, "the queue to hold the write", held.entered)
			if err := process.Cmd.Process.Signal(syscall.SIGUSR2); err != nil {
				t.Fatalf("send the receiver SIGUSR2: %v", err)
			}
			return process, held.release
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			process, release := row.fail(t)
			line := testwait.Next(t, "the receiver's line "+row.line, process.Output.Stream(), func(line string) bool {
				return strings.Contains(line, `"msg":"`+row.line+`"`)
			})
			var logged struct {
				Time time.Time `json:"time"`
			}
			require.NoError(t, json.Unmarshal([]byte(line), &logged), line)
			failed := logged.Time
			const stopping = "the drain and the write of the Log's queue after the failure run behind the held delivery and the held writer, which mark no moment of them"
			testwait.Quiet(t, "the receiver's exit", process.Exited, time.Until(failed.Add(time.Second)), stopping)
			signalled := process.Terminate(t)
			testwait.Quiet(t, "the receiver's exit", process.Exited, time.Until(failed.Add(heldDrain)), stopping)
			release()
			testwait.Receive(t, "the receiver to exit after its failure and SIGTERM", process.Exited)
			took := time.Since(failed)
			t.Logf("receiver exited %s after its failure and %s after SIGTERM", took, time.Since(signalled))
			if took < failedStopWrite || took >= failedStopWrite+lateExit {
				t.Fatalf("receiver exited %s after its failure, want from %s to %s: %s", took, failedStopWrite, failedStopWrite+lateExit, process.Output.String())
			}
			require.Equal(t, 1, process.Cmd.ProcessState.ExitCode(), process.Output.String())
		})
	}
}

func signalWhileSettingsRead(t *testing.T, fixture *queuetest.Fixture, held time.Duration) (*cmdtest.Process, time.Time) {
	t.Helper()
	fifo := filepath.Join(t.TempDir(), "github-secret")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	host, ports, err := testport.LoopbackPorts(2)
	require.NoError(t, err)
	command := exec.Command(receiverCopy(t))
	command.Env = append(queueEnvironment(t, fixture),
		heldLinesEnv+"=1", "GORACE="+copyGORACE(),
		"ENVOY_GITHUB_WEBHOOK_SECRET_FILE="+fifo, "ENVOY_SLACK_SIGNING_SECRET="+intaketest.SlackSecret,
		"ENVOY_INTAKE_LISTEN="+net.JoinHostPort(host, strconv.Itoa(ports[0])), "ENVOY_INTAKE_METRICS_LISTEN="+net.JoinHostPort(host, strconv.Itoa(ports[1])),
	)
	process := cmdtest.Start(t, name, command)
	secret := testwait.Until(t, "the receiver's settings read to open its secret's FIFO", func() (*os.File, bool) {
		select {
		case <-process.Exited:
			t.Fatalf("receiver exited before it read its settings: %s", process.Output.String())
		default:
		}
		file, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		return file, err == nil
	})
	at := process.Terminate(t)
	testwait.Span(t, held, "the start must stay held past the signal by more than lateExit, so a kill stamped when the start ends would show, and the receiver marks no moment of it")
	_, err = secret.WriteString(intaketest.GitHubSecret)
	require.NoError(t, err)
	require.NoError(t, secret.Close())
	return process, at
}

func receiverCopy(t *testing.T) string {
	t.Helper()
	if err := receiverCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	require.NoError(t, err)
	return self
}

func receiverCopyRefusal() error {
	if value, ok := os.LookupEnv(heldLinesEnv); ok {
		return fmt.Errorf("this process has %s=%s, so a test started it as the receiver, but it runs the tests: this build of the tests has no TestMain that runs the receiver, and a copy started here would run the tests again", heldLinesEnv, value)
	}
	return nil
}

func copyGORACE() string {
	options := strings.Fields(os.Getenv("GORACE"))
	if !slices.Contains(options, "atexit_sleep_ms=0") {
		options = append(options, "atexit_sleep_ms=0")
	}
	return strings.Join(options, " ")
}

func receiverWithItsLinesHeld() int {
	logs := os.Stderr
	read, held, err := eventlinetest.FullPipe()
	if err != nil {
		fmt.Fprintln(logs, "hold the Log's output:", err)
		return 2
	}
	os.Stderr = held
	eventMarkIntervalBuild = "100ms"
	serveFailureBuild = "on"
	githubBoundBuild = "9s"
	environ := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return key == heldLinesEnv || key == "GORACE"
	})
	code := serve(nil, environ, os.Stdout, logs)
	runtime.KeepAlive(read)
	return code
}

func TestBuiltReceiverDrainsAnAcknowledgementInFlight(t *testing.T) {
	t.Parallel()
	for _, protocol := range []string{"HTTP/1.1", "h2c"} {
		t.Run(protocol, func(t *testing.T) {
			t.Parallel()
			fixture, held := holdWrites(t, builtBackends[0])
			process, public, observations := receiverProcess(t, fixture)
			awaitCLIHealth(t, process, observations, "/readyz", 200)
			client := &http.Client{Timeout: 9 * time.Second}
			if protocol == "h2c" {
				client = h2cClient(t)
			}
			req := intaketest.GitHubRequest(t, public+"/webhook/github", "push", "held-over-signal", []byte(`{}`), nil)
			answered, _ := startWebhook(client, req)
			testwait.Receive(t, "the queue to hold the write", held.entered)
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
			held.release()
			reply := testwait.Receive(t, "the held delivery's acknowledged answer", answered)
			require.NoError(t, reply.err)
			require.Equal(t, 200, reply.status)
			process.WaitExit(t, "HTTP and queue shutdown")
			require.Zero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
		})
	}
}
