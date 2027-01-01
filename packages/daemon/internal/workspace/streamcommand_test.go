package workspace

import (
	"bufio"
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
)

func startStreamShell(t *testing.T, timeout time.Duration, script string) *streamCommand {
	t.Helper()
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	run := NewRunnerIn(procgroup.NoReaper, []string{"LC_ALL=C"}, timeout, map[string]string{"sh": shell}).(execRunner)
	stream, err := run.startStream(t.Context(), Command{Argv: []string{"sh", "-c", script}, Dir: t.TempDir(), Timeout: timeout})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stream.end)
	return stream
}

func streamAnswer(t *testing.T, stream *streamCommand, request string, lines int) ([]string, error) {
	t.Helper()
	var got []string
	answered := make(chan error, 1)
	go func() {
		answered <- stream.exchange(t.Context(), request, func(out *bufio.Reader) error {
			for range lines {
				line, err := streamLine(out)
				if err != nil {
					return err
				}
				got = append(got, line)
			}
			return nil
		})
	}()
	select {
	case err := <-answered:
		return got, err
	case <-time.After(20 * time.Second):
		t.Fatal("the exchange did not end within 20s")
		return nil, nil
	}
}

func TestStreamCommandAnswersEveryRequestFromOneStart(t *testing.T) {
	t.Parallel()
	stream := startStreamShell(t, time.Minute, `echo $$; while read line; do echo "read $line"; done`)
	first, err := streamAnswer(t, stream, "one\ntwo\n", 3)
	if err != nil {
		t.Fatal(err)
	}
	second, err := streamAnswer(t, stream, "three\n", 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(append(first[1:], second...), ","); got != "read one,read two,read three" {
		t.Fatalf("answers = %q", got)
	}
	if stream.child.Process == nil || first[0] != strconv.Itoa(stream.child.Process.Pid) {
		t.Fatalf("the answers came from process %s, want the one process started (%v)", first[0], stream.child.Process)
	}
	stream.end()
	if stream.child.ProcessState == nil || !stream.child.ProcessState.Exited() {
		t.Fatalf("the stream process did not end with its input: %v", stream.child.ProcessState)
	}
}

func TestStreamCommandStopsAProcessThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	stream := startStreamShell(t, 300*time.Millisecond, `read line; exec sleep 60`)
	started := time.Now()
	_, err := streamAnswer(t, stream, "one\n", 1)
	if err == nil || !strings.Contains(err.Error(), "did not answer within 300ms") {
		t.Fatalf("exchange with a silent process = %v, want its timeout", err)
	}
	if took := time.Since(started); took > 10*time.Second {
		t.Fatalf("the silent process held the exchange for %s", took)
	}
	if stream.child.ProcessState == nil {
		t.Fatal("the silent process was not stopped")
	}
}

func TestStreamCommandSaysWhatAProcessThatEndedWrote(t *testing.T) {
	t.Parallel()
	stream := startStreamShell(t, time.Minute, `read line; echo "fatal: object is broken" >&2; exit 3`)
	_, err := streamAnswer(t, stream, "one\n", 1)
	if err == nil || !strings.Contains(err.Error(), "fatal: object is broken") {
		t.Fatalf("exchange with a process that ended = %v, want what it wrote to stderr", err)
	}
}

func TestStreamCommandEndsWithItsCallersContext(t *testing.T) {
	t.Parallel()
	stream := startStreamShell(t, time.Minute, `read line; exec sleep 60`)
	ctx, cancel := context.WithCancel(t.Context())
	answered := make(chan error, 1)
	go func() {
		answered <- stream.exchange(ctx, "one\n", func(out *bufio.Reader) error {
			cancel()
			_, err := streamLine(out)
			return err
		})
	}()
	select {
	case err := <-answered:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("exchange whose caller ended = %v, want context.Canceled", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the exchange outlived its caller by 20s")
	}
	if stream.child.ProcessState == nil {
		t.Fatal("the process outlived its caller's exchange")
	}
}

func TestStreamCommandStopsItsProcessForACallerThatEndedBeforeAsking(t *testing.T) {
	t.Parallel()
	stream := startStreamShell(t, time.Minute, `while read line; do echo "$line"; done`)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := stream.exchange(ctx, "one\n", func(out *bufio.Reader) error {
		_, err := streamLine(out)
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("exchange whose caller had ended = %v, want context.Canceled", err)
	}
	if stream.child.ProcessState == nil {
		t.Fatal("the process outlived an exchange whose caller had ended before it asked")
	}
}

func TestStreamCommandRefusesABufferedAnswerLongerThanAsked(t *testing.T) {
	t.Parallel()
	stream := startStreamShell(t, time.Minute, `read line; printf 'one\ntwo\n'; exec sleep 60`)
	_, err := streamAnswer(t, stream, "one\n", 1)
	if err == nil || !strings.Contains(err.Error(), "answered more than was asked") {
		t.Fatalf("exchange with a surplus answer = %v, want a refusal", err)
	}
	if stream.child.ProcessState == nil {
		t.Fatal("the process that answered too much was not stopped")
	}
}

func TestStreamCommandSaysOnlyWhatTheFailedRequestWrote(t *testing.T) {
	t.Parallel()
	stream := startStreamShell(t, time.Minute, `read line; echo "warning: request $((4200+42))" >&2; echo ok; read line; echo "fatal: this request" >&2; exit 3`)
	if _, err := streamAnswer(t, stream, "one\n", 1); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(stream.stderr.String(), "request 4242"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the first request's warning never reached the stderr capture: %q", stream.stderr.String())
		}
	}
	_, err := streamAnswer(t, stream, "two\n", 1)
	if err == nil || !strings.Contains(err.Error(), "fatal: this request") || strings.Contains(err.Error(), "request 4242") {
		t.Fatalf("second exchange = %v, want only what the second request wrote to stderr", err)
	}
}

func TestStreamCommandSaysWhatAProcessWroteBeforeItsFirstRequest(t *testing.T) {
	t.Parallel()
	stream := startStreamShell(t, time.Minute, `echo "fatal: not a $((40+2)) repository" >&2; exit 3`)
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(stream.stderr.String(), "not a 42 repository"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the startup error never reached the stderr capture: %q", stream.stderr.String())
		}
	}
	_, err := streamAnswer(t, stream, "one\n", 1)
	if err == nil || !strings.Contains(err.Error(), "fatal: not a 42 repository") {
		t.Fatalf("first exchange with a process that failed at startup = %v, want what it wrote to stderr", err)
	}
}
