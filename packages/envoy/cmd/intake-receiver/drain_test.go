package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
)

// heldLinesEnv, set in the environment of a copy of this test binary, makes TestMain run the
// receiver in that copy with the Log's output held (receiverWithItsLinesHeld) in place of the
// tests.
const heldLinesEnv = "INTAKE_RECEIVER_TEST_HELD_LINES"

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

// With its Log's output taking nothing, a receiver stopped by a signal exits from half a second
// before Cloud Run's kill until the kill, whether its drain ends in time or at its limit: the Log
// writes its queue until then (stopGrace, exitAfterLines) and no longer. The receiver runs in a
// copy of this test binary with the Log's writer blocked (receiverWithItsLinesHeld).
//
//nolint:paralleltest // it asserts a real process's exit against Cloud Run's kill.
func TestAReceiverWhoseLogTakesNothingExitsBeforeCloudRunsKill(t *testing.T) {
	for _, row := range []struct {
		name   string
		silent bool
	}{
		{name: "a drain that ends in time"},
		{name: "a drain that ends at its limit", silent: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			server, url := testnats.Start(t)
			conn := testnats.Connect(t, url)
			intaketest.MakeStores(t, conn)
			process, _, observations := receiverProcessOf(t, receiverCopy(t), url, false, heldLinesEnv+"=1", "GORACE="+copyGORACE())
			awaitCLIHealth(t, process, observations, "/readyz", 200)
			if row.silent {
				resume := server.Freeze(t)
				defer resume()
			}
			at := process.Terminate(t)
			testwait.Receive(t, "the receiver to exit after its signal", process.Exited)
			took := time.Since(at)
			if from := stopGrace - exitAfterLines; took < from || took >= stopGrace {
				t.Fatalf("receiver exited %s after its signal, want from %s to %s: %s", took, from, stopGrace, process.Output.String())
			}
			if row.silent {
				require.NotZero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
				require.Contains(t, process.Output.String(), "receiver stop failed")
			} else {
				require.Zero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
				require.Contains(t, process.Output.String(), "intake receiver stopped")
			}
		})
	}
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

// receiverWithItsLinesHeld runs the receiver as main does, in a copy of this test binary, with the
// Log's output held: os.Stderr, which eventline.Start writes the Log to, is a pipe that is full and
// that nothing reads, so the Log's writer waits in its first mark's write from the start. The
// receiver's own log goes to the copy's standard error, which the test reads.
func receiverWithItsLinesHeld() int {
	logs := os.Stderr
	read, held, err := fullPipe()
	if err != nil {
		fmt.Fprintln(logs, "hold the Log's output:", err)
		return 2
	}
	os.Stderr = held
	// The receiver refuses a setting it does not own, and these two are the copy's, not its.
	environ := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return key == heldLinesEnv || key == "GORACE"
	})
	ctx, stop := serviceboot.SignalContext(context.Background())
	code := run(ctx, nil, environ, os.Stdout, logs)
	stop()
	runtime.KeepAlive(read)
	return code
}

// fullPipe is a pipe whose write end holds as many bytes as the pipe takes, so each later write to
// it waits while its read end, which the caller keeps open, is not read.
func fullPipe() (read, write *os.File, err error) {
	if read, write, err = os.Pipe(); err != nil {
		return nil, nil, err
	}
	raw, err := write.SyscallConn()
	if err != nil {
		return nil, nil, err
	}
	fill := make([]byte, 1<<20)
	var failed error
	// os.Pipe's ends do not block, so a write the pipe has no room for fails with EAGAIN. Writes
	// of one byte take the room a larger write's last page left.
	if err := raw.Control(func(fd uintptr) {
		for _, size := range []int{len(fill), 1} {
			for failed == nil {
				_, err := syscall.Write(int(fd), fill[:size])
				if errors.Is(err, syscall.EAGAIN) {
					break
				}
				if err != nil && !errors.Is(err, syscall.EINTR) {
					failed = err
				}
			}
		}
	}); err != nil {
		return nil, nil, err
	}
	return read, write, failed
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
