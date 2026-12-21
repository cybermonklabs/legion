package answerrunner

import (
	"bytes"
	"context"
	"encoding/gob"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

func TestRunnerExitFrameRequiresTheReapedInvocationChild(t *testing.T) {
	// Serve owns a process-wide reaper; don't run alongside another Serve in this binary.
	socket := testtmp.Socket(t, "exit.sock")
	startTestRunner(t, socket, WithMemoryWatch(false))
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	id := invocationID{1, 2, 3}
	var body bytes.Buffer
	if err := gob.NewEncoder(&body).Encode(invocation{
		ID: id, Dir: t.TempDir(), Argv: []string{"/bin/sh", "-c", `
			trap 'exit 42' TERM
			printf 'held\n'
			while :; do /bin/sleep .1; done`},
	}); err != nil {
		t.Fatal(err)
	}
	frames := &frameWriter{out: conn}
	if err := frames.send(frameRun, body.Bytes()); err != nil {
		t.Fatal(err)
	}
	kind, payload, err := readFrame(conn, streamChunk, nil)
	started, valid := decodeChild(payload)
	if err != nil || kind != frameStarted || !valid || started.ID != id {
		t.Fatalf("start = %d %x %v; want this invocation's child identity", kind, payload, err)
	}
	kind, payload, err = readFrame(conn, streamChunk, nil)
	if err != nil || kind != frameStdout || string(payload) != "held\n" {
		t.Fatalf("child readiness = %d %q %v", kind, payload, err)
	}

	// Deliberately emit a structurally valid exit while the real child lives. The independent
	// /proc observation must reject it, even though its identity and status decode correctly.
	var premature bytes.Buffer
	if err := (&frameWriter{out: &premature}).send(frameExit, encodeExit(started, 42)); err != nil {
		t.Fatal(err)
	}
	kind, payload, err = readFrame(&premature, streamChunk, nil)
	claimed, status, valid := decodeExit(payload)
	if err != nil || kind != frameExit || !valid || claimed != started || status != 42 {
		t.Fatalf("premature control was not a valid frame: %d %x %v", kind, payload, err)
	}
	if reaped, err := kernelSaysReaped(claimed); err != nil || reaped {
		t.Fatalf("premature frame: kernel reported reaped=%t, error=%v; want exact live child", reaped, err)
	}

	// RPC normally closes stdin before it falls back to stopping the child. EOF must not
	// prevent the runner from reading the stop request on this same connection.
	if err := frames.send(frameStdin, nil); err != nil {
		t.Fatal(err)
	}
	if err := frames.send(frameStop, id[:]); err != nil {
		t.Fatal(err)
	}
	for {
		kind, payload, err = readFrame(conn, streamChunk, nil)
		if err != nil {
			t.Fatalf("runner closed without the child's exit: %v", err)
		}
		if kind == frameExit {
			break
		}
		if kind != frameStderr {
			t.Fatalf("unexpected frame during stop: %d %q", kind, payload)
		}
	}
	child, status, valid := decodeExit(payload)
	if !valid || child != started || status != 42 {
		t.Fatalf("exit = %v %d %t; want start identity %v and child's status 42", child, status, valid, started)
	}
	if reaped, err := kernelSaysReaped(child); err != nil || !reaped {
		t.Fatalf("real exit frame: kernel reported reaped=%t, error=%v", reaped, err)
	}
}

func TestRelayCancellationReturnsTheRemoteChildStatus(t *testing.T) {
	socket := testtmp.Socket(t, "relay-exit.sock")
	startTestRunner(t, socket, WithMemoryWatch(false))
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var output strings.Builder
	ready := &exitReadyWriter{out: &output, cancel: cancel}
	code, err := Relay(ctx, socket, []string{"/bin/sh", "-c", `
		trap 'exit 43' TERM
		printf 'ready\n'
		while :; do /bin/sleep .1; done`}, strings.NewReader(""), ready, &output)
	if err != nil || code != 43 {
		t.Fatalf("relay after cancellation = %d, %v; want child's exit 43; output: %q", code, err, output.String())
	}
}

type exitReadyWriter struct {
	out    *strings.Builder
	cancel context.CancelFunc
}

func (w *exitReadyWriter) Write(p []byte) (int, error) {
	n, err := w.out.Write(p)
	if strings.Contains(w.out.String(), "ready\n") {
		w.cancel()
	}
	return n, err
}

func kernelSaysReaped(child childIdentity) (bool, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", child.PID))
	if os.IsNotExist(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	// Do not call the runner's identity helper: a wrong field in both would pass the control.
	_, suffix, ok := strings.Cut(string(data), ") ")
	fields := strings.Fields(suffix)
	if !ok || len(fields) < 20 {
		return false, fmt.Errorf("malformed proc stat for %d: %q", child.PID, data)
	}
	ticks, err := strconv.ParseUint(fields[19], 10, 64)
	return ticks != child.StartTicks, err
}
