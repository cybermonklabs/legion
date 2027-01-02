package shimwire

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestALineLargerThanTheSocketBufferIsDeliveredWhole(t *testing.T) {
	line := []byte(`{"type":"agent_end","text":"` + strings.Repeat("x", MaxFrameBytes-64) + `"}`)
	listener, err := net.Listen("unix", testtmp.Socket(t, "w.sock"))
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer listener.Close()

	written := make(chan error, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			written <- acceptErr
			return
		}
		defer conn.Close()
		written <- NewWriter(conn).WriteLine(line)
	}()

	conn, err := net.Dial("unix", listener.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	got, err := NewReader(conn).ReadLine()
	if err != nil {
		t.Fatalf("ReadLine: %v", err)
	}
	if writeErr := <-written; writeErr != nil {
		t.Fatalf("WriteLine: %v", writeErr)
	}
	if !bytes.Equal(got, line) {
		t.Fatalf("read %d bytes, want the whole %d-byte line", len(got), len(line))
	}
}

func TestConcurrentFramesNeverInterleaveOnTheWire(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	writer := NewWriter(client)

	lines := make(chan string, 256)
	go func() {
		defer close(lines)
		reader := NewReader(server)
		for {
			line, err := reader.ReadLine()
			if err != nil {
				return
			}
			lines <- string(line)
		}
	}()

	var writers sync.WaitGroup
	for w := range 8 {
		writers.Add(1)
		go func() {
			defer writers.Done()
			for i := range 20 {
				frame := LauncherStopResult{ID: fmt.Sprintf("w%d-%d", w, i), Error: strings.Repeat("x", 4096)}
				if err := writer.WriteFrame(frame); err != nil {
					t.Errorf("WriteFrame: %v", err)
					return
				}
			}
		}()
	}
	testwait.Returns(t, "the 8 writers to write their frames", writers.Wait)
	client.Close()

	seen := map[string]bool{}
	for line := range lines {
		frame, err := Decode([]byte(line))
		if err != nil {
			t.Fatalf("Decode(%.80q): %v", line, err)
		}
		result, ok := frame.(LauncherStopResult)
		if !ok {
			t.Fatalf("Decode(%.80q) = %#v, want a LauncherStopResult", line, frame)
		}
		seen[result.ID] = true
	}
	if len(seen) != 8*20 {
		t.Fatalf("read %d distinct frames, want %d", len(seen), 8*20)
	}
}

func TestALineCarryingItsOwnNewlineIsRefused(t *testing.T) {
	var sink bytes.Buffer
	err := NewWriter(&sink).WriteLine([]byte("{\"type\":\"agent_start\"}\n{\"type\":\"agent_end\"}"))
	if !errors.Is(err, ErrEmbeddedNewline) {
		t.Fatalf("WriteLine = %v, want ErrEmbeddedNewline", err)
	}
	if sink.Len() != 0 {
		t.Fatalf("wrote %d bytes for a refused line, want none", sink.Len())
	}
}

func TestAFrameOverThePlainFrameLimitIsRefusedRatherThanSent(t *testing.T) {
	var sink bytes.Buffer
	err := NewWriter(&sink).WriteLine(bytes.Repeat([]byte("x"), MaxFrameBytes))
	if !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("WriteLine = %v, want ErrLineTooLong", err)
	}
	if sink.Len() != 0 {
		t.Fatalf("wrote %d bytes for a refused line, want none", sink.Len())
	}
}

func TestEachFrameIsOneNewlineTerminatedLine(t *testing.T) {
	var sink bytes.Buffer
	writer := NewWriter(&sink)
	for _, frame := range []Frame{LauncherHelloAck{}, LauncherStopResult{ID: "stop-1", OK: true}, LauncherHelloAck{}} {
		if err := writer.WriteFrame(frame); err != nil {
			t.Fatalf("WriteFrame(%#v): %v", frame, err)
		}
	}
	want := "{\"type\":\"launcher_hello_ack\"}\n{\"type\":\"launcher_stop_result\",\"id\":\"stop-1\",\"ok\":true}\n{\"type\":\"launcher_hello_ack\"}\n"
	if sink.String() != want {
		t.Fatalf("wrote %q, want %q", sink.String(), want)
	}
}

func TestAFrameWaitingForTheWriterEndsWithItsContext(t *testing.T) {
	dst := &heldWriter{entered: make(chan struct{}), release: make(chan struct{})}
	writer := NewWriter(dst)
	first := returnOf(func() error { return writer.WriteFrame(LauncherStopResult{ID: "stop-1", OK: true}) })
	select {
	case <-dst.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the first write did not reach its destination")
	}

	ctx, cancel := context.WithCancel(context.Background())
	waiting := newDoneWatch(ctx)
	second := returnOf(func() error { return writer.WriteFrameContext(waiting, LauncherHelloAck{}) })
	select {
	case <-waiting.asked:
	case <-time.After(5 * time.Second):
		t.Fatal("the write did not wait on its context while another frame held the writer")
	}
	cancel()
	err := awaitReturn(t, second, "the write did not return after its context ended")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("WriteFrameContext after its context ended = %v, want context.Canceled", err)
	}
	if got := dst.lines(); len(got) != 1 {
		t.Fatalf("the destination saw %d writes while the first held the writer, want only the first: %q", len(got), got)
	}

	close(dst.release)
	if err := awaitReturn(t, first, "the first write did not return once its destination took it"); err != nil {
		t.Fatalf("WriteFrame: %v", err)
	}
	if err := writer.WriteFrame(LauncherHelloAck{}); err != nil {
		t.Fatalf("WriteFrame after the ended wait: %v", err)
	}
	want := []string{"{\"type\":\"launcher_stop_result\",\"id\":\"stop-1\",\"ok\":true}\n", "{\"type\":\"launcher_hello_ack\"}\n"}
	if got := dst.lines(); !slices.Equal(got, want) {
		t.Fatalf("the destination saw %q, want %q", got, want)
	}
}

type heldWriter struct {
	entered, release chan struct{}
	mu               sync.Mutex
	writes           []string
}

func (w *heldWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.writes = append(w.writes, string(p))
	first := len(w.writes) == 1
	w.mu.Unlock()
	if first {
		close(w.entered)
		<-w.release
	}
	return len(p), nil
}

func (w *heldWriter) lines() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.writes)
}

type doneWatch struct {
	context.Context
	asked chan struct{}
	once  sync.Once
}

func newDoneWatch(ctx context.Context) *doneWatch {
	return &doneWatch{Context: ctx, asked: make(chan struct{})}
}

func (c *doneWatch) Done() <-chan struct{} {
	c.once.Do(func() { close(c.asked) })
	return c.Context.Done()
}

func returnOf(call func() error) <-chan error {
	result := make(chan error, 1)
	go func() { result <- call() }()
	return result
}

func awaitReturn(t *testing.T, result <-chan error, failure string) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal(failure)
		return nil
	}
}

var _ io.Writer = (*bytes.Buffer)(nil)
