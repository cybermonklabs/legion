package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
)

// heldLinesEnv, set in the environment of a copy of this test binary, makes TestMain run the
// receiver in that copy with the Log's output held (receiverWithItsLinesHeld) in place of the
// tests.
const heldLinesEnv = "INTAKE_RECEIVER_TEST_HELD_LINES"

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

// With its Log's output taking nothing, a receiver stopped by a signal exits from half a second
// before Cloud Run's kill until the kill, 10 seconds after the signal, whether its drain ends in
// time or at its limit, and whether the signal came while it served or while its start read its
// settings: the kill goes into the receiver's stop window as the signal arrives (stopWindowOf), and
// the Log's write ends half a second before it (eventline.StopWindow). The receiver runs in a copy
// of this test binary with the Log's writer blocked (receiverWithItsLinesHeld). A start is held in
// its settings read by a FIFO as its GitHub secret's file, which the row writes heldStart after the
// signal.
//
//nolint:paralleltest // it asserts real processes' exits against Cloud Run's kill, so it runs beside no other test; its rows, each with its own NATS server and process, run beside each other.
func TestAReceiverWhoseLogTakesNothingExitsBeforeCloudRunsKill(t *testing.T) {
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
			server, url := testnats.Start(t)
			intaketest.MakeStores(t, testnats.Connect(t, url))
			var process *cmdtest.Process
			var at time.Time
			if row.held {
				process, at = signalWhileSettingsRead(t, url, heldStart)
			} else {
				var public, observations string
				process, public, observations = receiverProcessOf(t, receiverCopy(t), url, false, heldLinesEnv+"=1", "GORACE="+copyGORACE())
				awaitCLIHealth(t, process, observations, "/readyz", 200)
				// Its envoy.webhook line queues behind the held writer, beside the marks.
				require.Equal(t, 200, intaketest.Send(t, intaketest.GitHubRequest(t, public+"/webhook/github", "push", "held-over-stop", []byte(`{}`), nil)))
				if row.silent {
					resume := server.Freeze(t)
					defer resume()
				}
				at = process.Terminate(t)
			}
			testwait.Receive(t, "the receiver to exit after its signal", process.Exited)
			took := time.Since(at)
			// eventline.StopWindow keeps half a second of the grace for the exit.
			if from := stopGrace - 500*time.Millisecond; took < from || took >= stopGrace {
				t.Fatalf("receiver exited %s after its signal, want from %s to %s: %s", took, from, stopGrace, process.Output.String())
			}
			if row.silent {
				require.NotZero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
				require.Contains(t, process.Output.String(), "receiver stop failed")
			} else {
				require.Zero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
				require.Contains(t, process.Output.String(), receiver.StoppedLine)
			}
		})
	}
}

// failedStopWrite is how long the Log's write of a stop no signal began may last from that stop's
// start (eventline.StopWindow.Begin).
const failedStopWrite = 5 * time.Second

// With its Log's output taking nothing, a receiver whose stop a failure began writes its Log's queue
// until failedStopWrite after the failure at the latest, and a SIGTERM a second later does not give
// the write the window to Cloud Run's kill that a stop the signal began would have. A start that
// finds no intake stores fails at once. A listener fails once the receiver serves, as the copy's
// SIGUSR2 closes the socket it is served on (serveFailureBuild), while a delivery whose
// acknowledgement the proxy withholds holds the drain until heldDrain after the failure, past the
// signal, so the write's end is the failure's only where the failure opened the window. The
// receiver runs in a copy of this test binary with the Log's writer blocked
// (receiverWithItsLinesHeld), so the write runs to its end. The failure's time is the one the
// receiver's line of it carries.
//
//nolint:paralleltest // it asserts a real process's exit against its stop window, so it runs beside no other test.
func TestAReceiversStopAFailureBeganEndsItsWriteByTheFailureThoughASignalFollows(t *testing.T) {
	const heldDrain = 2 * time.Second
	for _, row := range []struct {
		name, line string
		// fail starts the receiver and makes it fail, and answers what lets its drain end.
		fail func(t *testing.T) (*cmdtest.Process, func())
	}{
		{name: "a failed start", line: "receiver start failed", fail: func(t *testing.T) (*cmdtest.Process, func()) {
			_, url := testnats.Start(t)
			process, _, _ := receiverProcessOf(t, receiverCopy(t), url, false, heldLinesEnv+"=1", "GORACE="+copyGORACE())
			return process, func() {}
		}},
		{name: "a listener that failed while a delivery held its drain", line: "receiver listener failed", fail: func(t *testing.T) (*cmdtest.Process, func()) {
			rig := intaketest.NewRig(t)
			proxy := testnats.StartProxy(t, rig.URL)
			process, public, observations := receiverProcessOf(t, receiverCopy(t), proxy.URL(), false, heldLinesEnv+"=1", "GORACE="+copyGORACE())
			awaitCLIHealth(t, process, observations, "/readyz", 200)
			held := proxy.WithholdPublishAck(bus.IntakeDeliveriesStream, 1)
			t.Cleanup(held.Release)
			req := intaketest.GitHubRequest(t, public+"/webhook/github", "push", "held-over-failure", []byte(`{}`), nil)
			go func() {
				client := &http.Client{Timeout: 20 * time.Second}
				if resp, err := client.Do(req); err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
			}()
			testwait.Receive(t, "JetStream to acknowledge the stored delivery at the proxy", held.Held())
			if err := process.Cmd.Process.Signal(syscall.SIGUSR2); err != nil {
				t.Fatalf("send the receiver SIGUSR2: %v", err)
			}
			return process, held.Release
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
			if took < failedStopWrite || took >= failedStopWrite+500*time.Millisecond {
				t.Fatalf("receiver exited %s after its failure, want from %s to %s: %s", took, failedStopWrite, failedStopWrite+500*time.Millisecond, process.Output.String())
			}
			require.Equal(t, 1, process.Cmd.ProcessState.ExitCode(), process.Output.String())
		})
	}
}

// signalWhileSettingsRead starts the receiver's copy with its GitHub secret's file a FIFO, sends it
// SIGTERM once its settings read has opened the FIFO, and writes the secret held after the signal,
// which lets the start go on to its stop. It answers the process and when the signal was sent.
func signalWhileSettingsRead(t *testing.T, url string, held time.Duration) (*cmdtest.Process, time.Time) {
	t.Helper()
	fifo := filepath.Join(t.TempDir(), "github-secret")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	host, ports, err := testport.LoopbackPorts(2)
	require.NoError(t, err)
	command := exec.Command(receiverCopy(t))
	command.Env = []string{
		heldLinesEnv + "=1", "GORACE=" + copyGORACE(),
		"ENVOY_GITHUB_WEBHOOK_SECRET_FILE=" + fifo, "ENVOY_SLACK_SIGNING_SECRET=" + intaketest.SlackSecret, "NATS_URLS=" + url,
		"ENVOY_INTAKE_LISTEN=" + net.JoinHostPort(host, strconv.Itoa(ports[0])), "ENVOY_INTAKE_METRICS_LISTEN=" + net.JoinHostPort(host, strconv.Itoa(ports[1])),
	}
	process := cmdtest.Start(t, name, command)
	// A FIFO opened to write without blocking opens only once a reader has it open.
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
	testwait.Span(t, held, "the start must stay held past the signal by more than the window's half second, so a kill stamped when the start ends would show, and the receiver marks no moment of it")
	_, err = secret.WriteString(intaketest.GitHubSecret)
	require.NoError(t, err)
	require.NoError(t, secret.Close())
	return process, at
}

// receiverCopy is this test binary, which a test starts with heldLinesEnv set to run the receiver
// (receiverWithItsLinesHeld). It fails t where receiverCopyRefusal refuses.
func receiverCopy(t *testing.T) string {
	t.Helper()
	if err := receiverCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	require.NoError(t, err)
	return self
}

// receiverCopyRefusal is why this process may start no copy of this test binary, nil when it may.
// A process that has heldLinesEnv set was started as the receiver, and TestMain runs such a process
// as the receiver, so one that runs the tests runs in a build without that TestMain, and a copy
// started there would run the tests again.
func receiverCopyRefusal() error {
	if value, ok := os.LookupEnv(heldLinesEnv); ok {
		return fmt.Errorf("this process has %s=%s, so a test started it as the receiver, but it runs the tests: this build of the tests has no TestMain that runs the receiver, and a copy started here would run the tests again", heldLinesEnv, value)
	}
	return nil
}

// copyGORACE is the GORACE of a copy of this test binary: this process's, and atexit_sleep_ms=0,
// since a race build otherwise sleeps a second as it exits, past the drain limit the row reads.
func copyGORACE() string {
	options := strings.Fields(os.Getenv("GORACE"))
	if !slices.Contains(options, "atexit_sleep_ms=0") {
		options = append(options, "atexit_sleep_ms=0")
	}
	return strings.Join(options, " ")
}

// receiverWithItsLinesHeld runs the receiver as main does (serve), in a copy of this test binary,
// with the Log's output held: os.Stderr, which eventline.Start writes the Log to, is a pipe that is
// full and that nothing reads, so the Log's writer waits in its first mark's write from the start,
// and every line after it, a mark every tenth of a second among them, queues behind it. The
// receiver's own log goes to the copy's standard error, which the test reads, and SIGUSR2 closes the
// socket it is served on (serveFailureBuild).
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
	// The receiver refuses a setting it does not own, and these two are the copy's, not its.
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
