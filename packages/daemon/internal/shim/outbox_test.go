package shim

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type lineConn struct {
	net.Conn
	limit  int
	lines  []string
	closed bool
}

func (c *lineConn) Write(p []byte) (int, error) {
	if len(c.lines) == c.limit {
		return 0, syscall.EPIPE
	}
	c.lines = append(c.lines, strings.TrimSuffix(string(p), "\n"))
	return len(p), nil
}

func (c *lineConn) Close() error {
	c.closed = true
	return nil
}

func outboxShim() *shim {
	s := &shim{log: log.New(io.Discard, "", 0)}
	s.out.log = s.log
	return s
}

func attachConn(s *shim, limit int) *lineConn {
	conn := &lineConn{limit: limit}
	s.out.attach(conn, shimwire.NewWriter(conn), true)
	return conn
}

func TestTaskScopeEndFrameFromWorkerOutputIsDiscarded(t *testing.T) {
	t.Parallel()
	s := outboxShim()
	conn := attachConn(s, 4)
	stdout, pumped := pumpOf(t, s)
	writeStdout(t, stdout, []byte(shimwire.TaskScopeEndedJSON), plain(1))
	_ = stdout.Close()
	testwait.Receive(t, "the pump to finish", pumped)
	if len(conn.lines) != 1 || conn.lines[0] != string(plain(1)) {
		t.Fatalf("the worker's scope end frame reached the daemon or ordinary output was lost: %q", conn.lines)
	}
}

func plain(n int) []byte {
	return fmt.Appendf(nil, `{"type":"fake_frame","n":%d}`, n)
}

func reassembled(t *testing.T, lines []string) []byte {
	t.Helper()
	var r shimwire.Reassembler
	for i, line := range lines {
		frame, err := shimwire.Decode([]byte(line))
		chunk, ok := frame.(shimwire.RPCChunk)
		if err != nil || !ok {
			t.Fatalf("line %d is %.80s, want an rpc_chunk", i, line)
		}
		if chunk.Index != i {
			t.Fatalf("line %d is chunk %d of %d; want the sequence from its chunk 0, in order", i, chunk.Index, chunk.Count)
		}
		whole, err := r.Push(chunk)
		if err != nil {
			t.Fatalf("the daemon's reader refused chunk %d: %v", chunk.Index, err)
		}
		if whole != nil {
			if i != len(lines)-1 {
				t.Fatalf("the sequence ended at line %d of %d", i, len(lines))
			}
			return whole
		}
	}
	t.Fatalf("the %d lines never completed their sequence", len(lines))
	return nil
}

func ompSequence(t *testing.T, id string) (frame []byte, lines [][]byte) {
	t.Helper()
	frame = fmt.Appendf(nil, `{"type":"tool_execution_end","toolCallId":"toolu_1","toolName":"bash","result":{"content":%q}}`, strings.Repeat("x", 3<<20))
	chunks, err := shimwire.SplitChunks(id, frame)
	if err != nil {
		t.Fatalf("chunk Oh My Pi's tool_execution_end: %v", err)
	}
	for _, chunk := range chunks {
		line, err := json.Marshal(chunk)
		if err != nil {
			t.Fatalf("encode an rpc_chunk frame: %v", err)
		}
		lines = append(lines, line)
	}
	return frame, lines
}

func pumpOf(t *testing.T, s *shim) (*os.File, <-chan struct{}) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("make the pipe for Oh My Pi's stdout: %v", err)
	}
	done := make(chan struct{})
	go s.pump(r, done)
	t.Cleanup(func() {
		_ = w.Close()
		_ = r.Close()
	})
	return w, done
}

func writeStdout(t *testing.T, stdout *os.File, lines ...[]byte) {
	t.Helper()
	w := shimwire.NewWriter(stdout)
	for _, line := range lines {
		if err := w.WriteLine(line); err != nil {
			t.Fatalf("write to Oh My Pi's stdout: %v", err)
		}
	}
}

func TestASequenceOhMyPiWritesIsReplayedWholeFromItsFirstChunkAfterABreak(t *testing.T) {
	t.Parallel()
	s := outboxShim()
	frame, sequence := ompSequence(t, "omp-tool-end")

	first := attachConn(s, 3)
	stdout, pumped := pumpOf(t, s)
	writeStdout(t, stdout, plain(1))
	writeStdout(t, stdout, sequence...)
	writeStdout(t, stdout, plain(2))
	_ = stdout.Close()
	testwait.Receive(t, "the pump to finish", pumped)
	if !first.closed {
		t.Fatal("the broken connection was left open; closing it is what tells the daemon's reader")
	}
	if got := len(first.lines); got != 3 {
		t.Fatalf("the first connection took %d lines, want a plain line and two chunks", got)
	}
	if got := first.lines[0]; got != string(plain(1)) {
		t.Fatalf("the first connection took %.80s first, want the plain line written before the sequence", got)
	}
	for i, line := range first.lines[1:] {
		if line != string(sequence[i]) {
			t.Fatalf("the first connection did not take chunk %d of the sequence", i)
		}
	}

	second := attachConn(s, len(sequence)+1)
	if got := len(second.lines); got != len(sequence)+1 || second.closed {
		t.Fatalf("the replay is %d lines (closed: %t), want %d on an open connection: the sequence and the plain line behind it", got, second.closed, len(sequence)+1)
	}
	if got := reassembled(t, second.lines[:len(sequence)]); !bytes.Equal(got, frame) {
		t.Fatalf("the replayed sequence carries %d bytes, want the %d of Oh My Pi's tool_execution_end", len(got), len(frame))
	}
	if got := second.lines[len(sequence)]; got != string(plain(2)) {
		t.Fatalf("the replay ends with %.80s, want the plain line written after the sequence", got)
	}
}

func TestAChunkZeroSendsTheAbandonedLinesBeforeItsOwnWholeSequence(t *testing.T) {
	t.Parallel()
	s := outboxShim()
	_, abandoned := ompSequence(t, "omp-abandoned")
	frame, sequence := ompSequence(t, "omp-tool-end")
	stdout, pumped := pumpOf(t, s)
	writeStdout(t, stdout, abandoned[:2]...)
	writeStdout(t, stdout, sequence...)
	_ = stdout.Close()
	testwait.Receive(t, "the pump to finish", pumped)

	if got := len(s.out.backlog); got != 2 {
		t.Fatalf("the backlog holds %d frames, want the abandoned prefix and the whole second sequence", got)
	}
	if first, second := len(s.out.backlog[0].lines), len(s.out.backlog[1].lines); first != 2 || second != len(sequence) {
		t.Fatalf("the backlog frames hold %d and %d lines, want 2 and %d", first, second, len(sequence))
	}
	conn := attachConn(s, 2+len(sequence))
	if got := len(conn.lines); got != 2+len(sequence) || conn.closed {
		t.Fatalf("the daemon got %d lines (closed: %t), want %d on an open connection", got, conn.closed, 2+len(sequence))
	}
	for i, line := range conn.lines[:2] {
		if line != string(abandoned[i]) {
			t.Fatalf("line %d is %.80s, want chunk %d of the abandoned sequence", i, line, i)
		}
	}
	if got := reassembled(t, conn.lines[2:]); !bytes.Equal(got, frame) {
		t.Fatalf("the second sequence carries %d bytes, want the %d of Oh My Pi's tool_execution_end", len(got), len(frame))
	}
}

func TestATurnEndTheBacklogOverflowedWithIsStillSentAfterTheReconnect(t *testing.T) {
	t.Parallel()
	s := outboxShim()
	s.out.sendTurnEnd(4, []byte(`{"type":"agent_end","turnEnd":4}`))
	for i := range backlogLimit * 2 {
		s.out.send([][]byte{plain(i)})
	}
	conn := attachConn(s, backlogLimit*3)
	ends := 0
	for _, line := range conn.lines {
		if strings.Contains(line, `"agent_end"`) {
			ends++
		}
	}
	if ends != 1 {
		t.Fatalf("agent_end lines after the reconnect = %d, want the one the backlog overflowed with: %d lines waited", ends, len(conn.lines))
	}
}
