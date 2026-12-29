package launcher

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// unshownAgentArgument makes the agent program of a run the one of unshownAgentProgram.
const unshownAgentArgument = "--unshown"

const (
	unshownPrompt = "the message of the stopped turn"
	waitingPrompt = "the message after the stop"
)

// unshownAgentProgram is the scripted agent whose first turn for unshownPrompt writes nothing into
// the conversation and runs until it is cancelled, as Claude Code does when a person stops it very
// early. A later turn for it is an ordinary one. The turn for waitingPrompt shows its prompt and
// then runs until the file release stands in CLAUDE_CONFIG_DIR.
func unshownAgentProgram() {
	config := os.Getenv("CLAUDE_CONFIG_DIR")
	var held atomic.Bool
	agent := &agentruntest.Agent{ConfigDir: config, Play: func(turn *agentruntest.Turn) agentruntest.Outcome {
		switch {
		case strings.Contains(turn.Text(), unshownPrompt) && !held.Swap(true):
			return turn.Hold()
		case strings.Contains(turn.Text(), waitingPrompt):
			turn.Show()
			for turnRuns(turn) {
				if _, err := os.Stat(filepath.Join(config, "release")); err == nil {
					turn.Say("OK")
					return agentruntest.Outcome{}
				}
				time.Sleep(testwait.Poll)
			}
			return turn.Hold()
		}
		return turn.Reply("OK")
	}}
	if err := agent.Serve(struct {
		io.Reader
		io.Writer
	}{os.Stdin, os.Stdout}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func turnRuns(turn *agentruntest.Turn) bool {
	select {
	case <-turn.Done():
		return false
	default:
		return true
	}
}

type livePlugin struct {
	t    *testing.T
	a    *agentLive
	conn net.Conn
	read *bufio.Reader
}

func (a *agentLive) plugin(t *testing.T, generation uint64) *livePlugin {
	t.Helper()
	socket := a.socket(generation)
	var conn net.Conn
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		dialed, err := net.Dial("unix", socket)
		if err != nil {
			return false
		}
		conn = dialed
		return true
	}) {
		t.Fatalf("the agent's socket %s never took a connection; the launcher's log:\n%s", socket, a.log.String())
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &livePlugin{t: t, a: a, conn: conn, read: bufio.NewReader(conn)}
}

func (p *livePlugin) write(line []byte, err error) {
	p.t.Helper()
	if err != nil {
		p.t.Fatal(err)
	}
	if _, err := p.conn.Write(append(line, '\n')); err != nil {
		p.t.Fatal(err)
	}
}

func (p *livePlugin) line() []byte {
	p.t.Helper()
	if err := p.conn.SetReadDeadline(time.Now().Add(waitBound(p.t))); err != nil {
		p.t.Fatal(err)
	}
	answer, err := p.read.ReadBytes('\n')
	if err != nil {
		p.t.Fatalf("the answer of the agent's socket: %v; the launcher's log:\n%s", err, p.a.log.String())
	}
	return answer
}

func (p *livePlugin) turn(conversation, message, text string) launcherwire.TurnAnswer {
	p.t.Helper()
	p.send(conversation, message, text)
	return p.turnAnswer()
}

func (p *livePlugin) send(conversation, message, text string) {
	p.t.Helper()
	p.write(launcherwire.TurnRequest{ID: randomID(), Conversation: conversation, Message: message,
		Blocks: []acp.ContentBlock{acp.TextBlock(text)}}.MarshalJSON())
}

func (p *livePlugin) turnAnswer() launcherwire.TurnAnswer {
	p.t.Helper()
	answer, err := launcherwire.DecodeTurnAnswer(p.line())
	if err != nil {
		p.t.Fatal(err)
	}
	return answer
}

func (p *livePlugin) stop(conversation, turn string) launcherwire.StopOutcome {
	p.t.Helper()
	p.write(launcherwire.StopRequest{ID: randomID(), Conversation: conversation, Turn: turn}.MarshalJSON())
	answer, err := launcherwire.DecodeStopAnswer(p.line())
	if err != nil {
		p.t.Fatal(err)
	}
	result, ok := answer.(launcherwire.StopResult)
	if !ok {
		p.t.Fatalf("the stop of turn %s = %#v, want its result", turn, answer)
	}
	return result.State
}

func (a *agentLive) openTurn(t *testing.T) string {
	t.Helper()
	for range 200 {
		if child := a.conn.latest.Child; child != nil && child.Agent != nil && child.Agent.Turn != "" {
			return child.Agent.Turn
		}
		a.conn.next()
	}
	t.Fatalf("the launcher never told an open turn; its log:\n%s", a.log.String())
	return ""
}

func (a *agentLive) shows(t *testing.T, conversation, text string) int {
	t.Helper()
	shown := (&agentruntest.Agent{ConfigDir: a.configDir()}).Shown(conversation)
	count := 0
	for _, said := range shown {
		if strings.Contains(said, text) {
			count++
		}
	}
	return count
}

// TestAStoppedMessageIsKeptAndArrivesOnceAfterTheNextMessagesTurn holds the launcher's side of the
// contract for a message whose turn a person stops before the conversation shows it. The message is
// refused as stopped, and so is its repeat while no turn has started since. The next message gets a
// turn at once. From then on a repeat of the first one is not stopped: it is busy while that turn
// runs, gets a turn with its proof afterwards, and stands in the conversation once.
func TestAStoppedMessageIsKeptAndArrivesOnceAfterTheNextMessagesTurn(t *testing.T) {
	t.Parallel()
	a := newAgentLive(t)
	const generation = 11
	order := a.order("tester", generation)
	order.Argv = append(order.Argv, unshownAgentArgument)
	if result := a.conn.start(order); !result.OK {
		t.Fatalf("the start of the agent run: %q; the launcher's log:\n%s", result.Error, a.log.String())
	}
	conversation := a.conversation(t)
	first, person, next := a.plugin(t, generation), a.plugin(t, generation), a.plugin(t, generation)
	m, n := randomID(), randomID()
	wantStopped := func(when string, answer launcherwire.TurnAnswer) {
		t.Helper()
		if refused, ok := answer.(launcherwire.TurnRefused); !ok || refused.Code != launcherwire.RefusalStopped {
			t.Fatalf("the stopped message %s got %#v, want the refusal %q", when, answer, launcherwire.RefusalStopped)
		}
	}
	wantEnd := func(turn string, reason launcherwire.EndReason) {
		t.Helper()
		if ended := a.turnEnd(t); ended.End.Turn != turn || ended.End.Reason != reason {
			t.Fatalf("the turn %s ended as %q, want the turn %s ended as %q", ended.End.Turn, ended.End.Reason, turn, reason)
		}
	}

	first.send(conversation, m, unshownPrompt)
	stopped := a.openTurn(t)
	if state := person.stop(conversation, stopped); state != launcherwire.StopOutcomeStopped {
		t.Fatalf("the stop of the turn %s = %q, want %q", stopped, state, launcherwire.StopOutcomeStopped)
	}
	wantStopped("on the request that was open during the stop", first.turnAnswer())
	wantEnd(stopped, launcherwire.EndReasonStopped)
	if count := a.shows(t, conversation, unshownPrompt); count != 0 {
		t.Fatalf("the conversation shows the stopped message %d times, so this is not the case of a message that it never showed", count)
	}
	wantStopped("before a turn started since the stop", first.turn(conversation, m, unshownPrompt))

	after, ok := next.turn(conversation, n, waitingPrompt).(launcherwire.TurnStarted)
	if !ok || after.Turn == stopped {
		t.Fatalf("the message after the stop got %#v, want a turn of its own", after)
	}
	if busy, ok := first.turn(conversation, m, unshownPrompt).(launcherwire.TurnBusy); !ok || busy.Turn != after.Turn {
		t.Fatalf("the repeat of the stopped message while the next turn runs got %#v, want busy with the turn %s", busy, after.Turn)
	}
	if err := os.WriteFile(filepath.Join(a.configDir(), "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	wantEnd(after.Turn, launcherwire.EndReasonCompleted)

	kept, ok := first.turn(conversation, m, unshownPrompt).(launcherwire.TurnStarted)
	if !ok || kept.Turn == after.Turn || kept.Proof != launcherwire.ProofTurn {
		t.Fatalf("the repeat of the stopped message after the next turn got %#v, want a turn of its own with its proof", kept)
	}
	wantEnd(kept.Turn, launcherwire.EndReasonCompleted)
	if again, ok := first.turn(conversation, m, unshownPrompt).(launcherwire.TurnStarted); !ok || again.Turn != kept.Turn {
		t.Errorf("one more repeat got %#v, want the turn %s that the message already had", again, kept.Turn)
	}
	for _, text := range []string{unshownPrompt, waitingPrompt} {
		if count := a.shows(t, conversation, text); count != 1 {
			t.Errorf("the conversation shows %q %d times, want once", text, count)
		}
	}
}
