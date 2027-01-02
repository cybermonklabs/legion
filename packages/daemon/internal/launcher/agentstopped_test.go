package launcher

import (
	"bufio"
	"errors"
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
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/agentruntest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

const unshownAgentArgument = "--unshown"

const (
	unshownPrompt = "the message of the stopped turn"
	waitingPrompt = "the message after the stop"
	heldFile      = "held"
	releaseFile   = "release"
)

func unshownAgentProgram() {
	config := os.Getenv("CLAUDE_CONFIG_DIR")
	var held atomic.Pointer[agentruntest.Turn]
	agent := &agentruntest.Agent{ConfigDir: config, Play: func(turn *agentruntest.Turn) agentruntest.Outcome {
		switch {
		case strings.Contains(turn.Text(), unshownPrompt) && held.CompareAndSwap(nil, turn):
			if err := errors.Join(os.MkdirAll(config, 0o700), os.WriteFile(filepath.Join(config, heldFile), nil, 0o600)); err != nil {
				fmt.Fprintln(os.Stderr, err)
			}
			return turn.Hold().WithoutRow()
		case strings.Contains(turn.Text(), waitingPrompt):
			held.Load().Show()
			turn.Show()
			for turnRuns(turn) {
				if _, err := os.Stat(filepath.Join(config, releaseFile)); err == nil {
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

// TestAStoppedMessageIsKeptAndArrivesOnceWithTheNextMessage holds the launcher's side of the
// contract for a message that the program took, and whose turn a person stops before the conversation
// shows it. The message is refused as stopped, and so is its repeat while no turn has started since.
// The next message gets a turn at once, and the program writes the first one with it, as Claude Code
// 2.1.355 does. From then on a repeat of the first one gets the turn it already had, starts no other,
// and the message stands in the conversation once.
//
// The launcher tells an open turn before it sends the prompt. A stop in between ends the turn, and the
// program never gets the message. So the test stops the turn only after the program says that it holds
// the message.
func TestAStoppedMessageIsKeptAndArrivesOnceWithTheNextMessage(t *testing.T) {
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
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		_, err := os.Stat(filepath.Join(a.configDir(), heldFile))
		return err == nil
	}) {
		t.Fatalf("the program never took the message of the turn %s; the launcher's log:\n%s", stopped, a.log.String())
	}
	asked := time.Now()
	state, took := person.stop(conversation, stopped), time.Since(asked)
	if state != launcherwire.StopOutcomeStopped && (state != launcherwire.StopOutcomeNotKnown || took < launcherwire.StopTimeout) {
		t.Fatalf("the stop of the turn %s = %q after %s, want %q, or %q where the disk is so slow that the launcher's %s pass",
			stopped, state, took, launcherwire.StopOutcomeStopped, launcherwire.StopOutcomeNotKnown, launcherwire.StopTimeout)
	}
	wantStopped("on the request that was open during the stop", first.turnAnswer())
	wantEnd(stopped, launcherwire.EndReasonStopped)
	if count := a.shows(t, conversation, unshownPrompt); count != 0 {
		t.Fatalf("the conversation shows the stopped message %d times, so this is not the case of a message that it never showed", count)
	}
	wantStopped("before a turn started since the stop", first.turn(conversation, m, unshownPrompt))

	answer := next.turn(conversation, n, waitingPrompt)
	after, ok := answer.(launcherwire.TurnStarted)
	if !ok || after.Turn == stopped {
		t.Fatalf("the message after the stop got %#v, want a turn other than %s; the launcher's log:\n%s", answer, stopped, a.log.String())
	}
	wantItsTurn := func(when string) {
		t.Helper()
		answer := first.turn(conversation, m, unshownPrompt)
		if kept, ok := answer.(launcherwire.TurnStarted); !ok || kept.Turn != stopped || kept.Proof != launcherwire.ProofTurn {
			t.Fatalf("the repeat of the stopped message %s got %#v, want its own turn %s with its proof", when, answer, stopped)
		}
	}
	wantItsTurn("while the next turn runs")
	if err := os.WriteFile(filepath.Join(a.configDir(), releaseFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	wantEnd(after.Turn, launcherwire.EndReasonCompleted)

	wantItsTurn("after the next turn")
	for _, text := range []string{unshownPrompt, waitingPrompt} {
		if count := a.shows(t, conversation, text); count != 1 {
			t.Errorf("the conversation shows %q %d times, want once", text, count)
		}
	}
}
