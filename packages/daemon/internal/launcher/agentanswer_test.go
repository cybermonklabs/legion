package launcher

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

func endedTurn(id string, generation uint64) shimwire.LauncherTurnEnded {
	return shimwire.LauncherTurnEnded{ID: id, Generation: generation, Session: "ses-1", End: shimwire.LauncherTurnEnd{
		Turn: "turn-1", Number: 1, Reason: "completed", At: time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)}}
}

// TestTheDaemonsAnswerReachesTheRunnerWithoutTheCommandLoop reads the frames of a connection as the
// launcher does and takes no command from the queue at all, as a launcher held by a start or a stop
// does not. The answer of the daemon must still reach the call that waits for it: a runner waiting
// for one while a stop runs is the case the daemon's grace cannot cover.
func TestTheDaemonsAnswerReachesTheRunnerWithoutTheCommandLoop(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	fromDaemon, daemonWrites := io.Pipe()
	toDaemon := shimwire.NewWriter(io.Discard)
	calls := &agentCalls{conn: daemonWrites, waits: map[string]chan shimwire.Frame{}}
	m.mu.Lock()
	m.writer, m.agentRuns, m.agentCalls = toDaemon, true, calls
	m.mu.Unlock()
	commands := newCommandQueue()
	go commands.read(shimwire.NewReader(fromDaemon), m.frameDecoded, m.agentAnswerFrame(calls))
	t.Cleanup(func() { _ = daemonWrites.Close() })

	answered := make(chan shimwire.Frame, 1)
	go func() {
		frame := endedTurn("call-1", 7)
		answer, err := m.agentCall(context.Background(), frame.ID, frame)
		if err != nil {
			t.Errorf("the runner's call: %v", err)
		}
		answered <- answer
	}()
	for waited := 0; ; waited++ {
		m.mu.Lock()
		open := len(calls.waits)
		m.mu.Unlock()
		if open == 1 {
			break
		}
		if waited > 2000 {
			t.Fatal("the runner's call never waited for an answer")
		}
		time.Sleep(10 * time.Millisecond)
	}

	daemon := shimwire.NewWriter(daemonWrites)
	if err := daemon.WriteFrame(shimwire.LauncherTurnEndedAnswer{ID: "call-1", Error: "the store is away"}); err != nil {
		t.Fatal(err)
	}
	select {
	case answer := <-answered:
		said, ok := answer.(shimwire.LauncherTurnEndedAnswer)
		if !ok || said.Error != "the store is away" {
			t.Fatalf("the runner's call was answered with %#v, want the daemon's own answer", answer)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the daemon's answer never reached the runner while no command was taken from the queue")
	}

	if err := daemon.WriteFrame(shimwire.LauncherStop{ID: "stop-1", Generation: 7, GraceMs: 1000}); err != nil {
		t.Fatal(err)
	}
	next := commands.next()
	if next.err != nil {
		t.Fatalf("the queue's next command: %v", next.err)
	}
	if stop, ok := next.frame.(shimwire.LauncherStop); !ok || stop.ID != "stop-1" {
		t.Fatalf("the queue held %#v first, want the stop alone: an answer of the daemon is no command", next.frame)
	}
}
