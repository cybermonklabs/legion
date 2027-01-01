package launcherconn

import (
	"bufio"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type launcherPeer struct {
	write *shimwire.Writer
	read  *shimwire.Reader
}

func serveAgentLauncher(t *testing.T) *launcherPeer {
	t.Helper()
	launchers := testLaunchers()
	session := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{
		PodUID: "pod", LauncherID: "launcher", AgentPrograms: []string{"claude-code"},
	})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	if err := peer.SetDeadline(time.Now().Add(testwait.Remaining(t))); err != nil {
		t.Fatal(err)
	}
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	return &launcherPeer{write: shimwire.NewWriter(peer), read: shimwire.NewReader(peer)}
}

func answerOf[T shimwire.Frame](t *testing.T, p *launcherPeer) T {
	t.Helper()
	var zero T
	line, err := p.read.ReadLine()
	if err != nil {
		t.Fatalf("read the daemon's answer: %v", err)
		return zero
	}
	frame, err := shimwire.Decode(line)
	if err != nil {
		t.Fatalf("decode the daemon's answer %s: %v", line, err)
		return zero
	}
	answer, ok := frame.(T)
	if !ok {
		t.Fatalf("the daemon answered %T, want %T", frame, zero)
	}
	return answer
}

func TestATurnEndedIsAnsweredAndTheConnectionStaysOpen(t *testing.T) {
	t.Parallel()
	peer := serveAgentLauncher(t)
	end := shimwire.LauncherTurnEnded{ID: "end-1", Generation: 7, Session: "ses-1", End: shimwire.LauncherTurnEnd{
		Turn: "turn-1", Number: 1, Reason: "completed", At: time.Now().UTC(),
	}}
	if err := peer.write.WriteFrame(end); err != nil {
		t.Fatal(err)
	}
	answer := answerOf[shimwire.LauncherTurnEndedAnswer](t, peer)
	if answer.ID != "end-1" {
		t.Fatalf("the answer is %+v, want the end's id", answer)
	}
	if answer.Error == "" {
		t.Error("the daemon saves no end yet and answered without an error: the launcher would drop an end nobody kept")
	}

	if err := peer.write.WriteFrame(end); err != nil {
		t.Fatalf("the connection did not take the end again: %v", err)
	}
	if again := answerOf[shimwire.LauncherTurnEndedAnswer](t, peer); again.ID != "end-1" {
		t.Fatalf("the end sent again was answered %+v, want the same answer", again)
	}
}

func TestARequestTheDaemonDoesNotUnderstandIsAnsweredAndKeepsTheConnection(t *testing.T) {
	t.Parallel()
	peer := serveAgentLauncher(t)
	if err := peer.write.WriteFrame(shimwire.LauncherTurnEnded{ID: "end-1"}); err != nil {
		t.Fatal(err)
	}
	answer := answerOf[shimwire.LauncherTurnEndedAnswer](t, peer)
	if answer.ID != "end-1" || !strings.Contains(answer.Error, "generation") {
		t.Fatalf("an end with no generation was answered %+v, want an error under its id that names it", answer)
	}

	if err := peer.write.WriteFrame(shimwire.LauncherTurnEnded{ID: "end-2"}); err != nil {
		t.Fatalf("the connection ended on a request the daemon did not understand: %v", err)
	}
	if again := answerOf[shimwire.LauncherTurnEndedAnswer](t, peer); again.ID != "end-2" {
		t.Fatalf("after the request it did not understand the daemon answered %+v", again)
	}
}
