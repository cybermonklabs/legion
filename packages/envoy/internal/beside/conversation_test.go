package beside

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

type running struct {
	*Conversation
	t       testing.TB
	settled testwait.Stream[string]
	ended   chan error
	stop    context.CancelFunc
	probes  int
}

func join(t *testing.T, h *hub) *running {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	r := &running{Conversation: NewConversation(h.dial, nil), t: t, ended: make(chan error, 1), stop: stop}
	go func() { r.ended <- r.Run(ctx) }()
	t.Cleanup(stop)
	return r
}

func (r *running) put(ids ...string) {
	for _, id := range ids {
		r.Put(Message{ID: id, Writer: "agent:other", Blocks: []acp.ContentBlock{acp.TextBlock("text of " + id)}}, func(string) { r.settled.Add(id) })
	}
}

func (r *running) wantSettled(ids ...string) {
	r.t.Helper()
	for _, id := range ids {
		testwait.Next(r.t, id+" to be settled", &r.settled, func(got string) bool { return got == id })
	}
}

func (r *running) wantNotSettled() {
	r.t.Helper()
	testwait.Span(r.t, 50*time.Millisecond, "a settled message would come at once, and nothing else says that none does")
	r.mu.Lock()
	defer r.mu.Unlock()
	require.NotEmpty(r.t, r.open, "a message was settled before it was saved")
}

func TestAMessageDuringATurnIsSettledOnlyWhenItIsSaved(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.begin()
	r := join(t, h)
	r.put("m1")
	h.waitFor("m1")
	r.wantNotSettled()
	h.save()
	r.wantSettled("m1")
	require.Equal(t, []string{"m1"}, h.said())
	require.Equal(t, "text of m1", h.texts["m1"])
}

func TestAMessageWhileIdleStartsATurn(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	r := join(t, h)
	r.put("m1")
	h.waitFor("m1")
	r.wantNotSettled()
	h.save()
	r.wantSettled("m1")
	h.end(acp.StopReasonEndTurn)
	r.put("m2")
	h.waitFor("m1", "m2")
	h.save()
	r.wantSettled("m2")
	require.Equal(t, 2, h.turns)
}

func TestAQuietMessageIsTakenBackBeforeTheLauncherHasIt(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	r := join(t, h)
	r.Put(Message{ID: "news", Blocks: textBlocks("text of news"), Quiet: true}, func(string) { r.settled.Add("news") })
	testwait.Eventually(t, "the launcher to say that it has no turn for it", func() bool { return r.TakeBack("news") })
	r.put("m1")
	h.waitFor("m1")
	h.save()
	r.wantSettled("m1")
	h.end(acp.StopReasonEndTurn)
	require.Equal(t, []string{"m1"}, h.said())
	require.False(t, r.TakeBack("news"), "it is gone")
}

func TestAMessageOnItsWayIsNotTakenBack(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.fates["news"] = "silent"
	r := join(t, h)
	r.Put(Message{ID: "news", Blocks: textBlocks("text of news"), Quiet: true}, func(string) {})
	h.awaitAsked(1)
	require.False(t, r.TakeBack("news"))
}

// The model may have read it, although the launcher holds it back now.
func TestAMessageThatTheLauncherHadIsNotTakenBack(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.begin()
	r := join(t, h)
	r.Put(Message{ID: "news", Blocks: textBlocks("text of news"), Quiet: true}, func(string) { r.settled.Add("news") })
	h.waitFor("news")
	require.False(t, r.TakeBack("news"))
	h.end(acp.StopReasonCancelled)
	testwait.Eventually(t, "the message to wait for the next turn", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return !r.runs && r.entry("news").state == held
	})
	require.False(t, r.TakeBack("news"))
	h.begin()
	h.waitFor("news")
}

func TestATurnThatBeginsInBetween(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.idle = h.begin
	r := join(t, h)
	r.put("m1")
	h.waitFor("m1")
	h.save()
	r.wantSettled("m1")
	require.Equal(t, 1, h.turns)
}

func TestMessagesKeepTheirOrder(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	var want []string
	for i := range 30 {
		want = append(want, fmt.Sprint("m", i))
	}
	r := join(t, h)
	r.put(want...)
	h.waitFor(want...)
	h.save()
	r.wantSettled(want...)
	require.Equal(t, 1, h.turns)
}

func TestADroppedMessageWaitsForTheNextTurn(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.begin()
	r := join(t, h)
	r.put("m1")
	h.waitFor("m1")
	h.end(acp.StopReasonCancelled)
	h.waitFor()
	r.wantNotSettled()
	require.Empty(t, h.turn, "a dropped message started a turn")
	r.put("m2")
	h.waitFor("m2", "m1")
	h.save()
	r.wantSettled("m2", "m1")
	require.Equal(t, 2, h.turns)
}

// The launcher looks for a message for some seconds before it says that a stop dropped it, and lines of
// the next turn can come first.
func TestADropThatIsSaidDuringTheNextTurn(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.begin()
	r := join(t, h)
	r.put("m1")
	h.waitFor("m1")
	h.end(acp.StopReasonCancelled)
	h.mu.Lock()
	h.fates["m2"] = "silent"
	h.mu.Unlock()
	r.put("m2")
	h.awaitAsked(2)
	h.begin()
	h.mu.Lock()
	h.dropLocked("m1")
	h.sayLocked(map[string]any{"sessionUpdate": updateMessageState, "messageId": "m2", "state": messageSaved})
	h.mu.Unlock()
	r.wantSettled("m2")
	h.mu.Lock()
	h.late(wentIn)
	h.mu.Unlock()
	h.waitFor("m1")
	require.Equal(t, 2, h.turns)
}

// offeredAndHeld is the request with a dropped message that the launcher answers with "stopped", so no turn starts.
const offeredAndHeld = legionacp.MethodSteering

// While the launcher looks for a message of a stopped turn, it takes a new offer for one that it has. So it can say
// "dropped" when the next turn is over already, and then nothing else would bring the message.
func TestADropThatIsSaidAfterTheNextTurn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		kept  bool
		then  []acp.StopReason
		comes bool
	}{
		{"which ended well", false, nil, true},
		{"which ended well, and the agent's program kept it", true, nil, true},
		{"and after one that failed", false, []acp.StopReason{legionacp.StopReasonFailed}, true},
		{"and after one that a person stopped", false, []acp.StopReason{acp.StopReasonCancelled}, false},
		{"and after one that a person stopped, and the agent's program kept it", true, []acp.StopReason{acp.StopReasonCancelled}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			h.unsure = true
			h.begin()
			r := join(t, h)
			r.put("m1")
			h.waitFor("m1")
			h.end(acp.StopReasonCancelled)
			h.mu.Lock()
			h.fates["m1"] = "slow"
			h.beginLocked("")
			h.mu.Unlock()
			h.awaitAsked(2)
			h.mu.Lock()
			h.late(wentIn)
			h.mu.Unlock()
			r.catchUp(h)
			h.mu.Lock()
			h.endLocked(acp.StopReasonEndTurn)
			if row.kept {
				h.sayLocked(map[string]any{"sessionUpdate": updateMessageState, "messageId": "m1", "state": messageWaiting})
			}
			for _, reason := range row.then {
				h.beginLocked("")
				h.completeLocked(reason)
			}
			turns := h.turns
			h.held["m1"], h.waiting = !row.comes, nil
			h.dropLocked("m1")
			h.mu.Unlock()
			if !row.comes {
				calls := []string{legionacp.MethodSteering, legionacp.MethodSteering}
				if row.kept {
					calls = append(calls, offeredAndHeld)
				}
				testwait.Eventually(t, "the program to offer the message", func() bool {
					h.mu.Lock()
					defer h.mu.Unlock()
					return len(h.calls["m1"]) >= len(calls)
				})
				testwait.Span(t, 500*time.Millisecond, "the message would start a turn at once, and nothing says that it does not")
				h.wantCalls("m1", calls...)
				h.begin()
			}
			testwait.Eventually(t, "the message to go in again", func() bool {
				h.mu.Lock()
				defer h.mu.Unlock()
				return slices.Contains(h.waiting, "m1")
			})
			h.save()
			r.wantSettled("m1")
			require.Equal(t, turns+1, h.turns)
		})
	}
}

func TestADropThatIsSaidAfterANewJoin(t *testing.T) {
	t.Parallel()
	good := func(h *hub) { h.begin(); h.end(acp.StopReasonEndTurn) }
	for _, row := range []struct {
		name    string
		away    func(*hub)
		program bool
		comes   bool
	}{
		{"a new connection after a turn that ended well", good, false, true},
		{"a new connection after no turn", func(*hub) {}, false, false},
		{"a new program after a turn that ended well", good, true, true},
		{"a new program after no turn", func(*hub) {}, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			h.unsure = true
			h.begin()
			r := join(t, h)
			r.put("m1")
			h.waitFor("m1")
			h.end(acp.StopReasonCancelled)
			h.mu.Lock()
			h.fates["m1"] = "slow"
			h.mu.Unlock()
			h.unseen(func() {
				row.away(h)
				if row.program {
					r.stop()
					testwait.Receive(t, "the earlier program to end", r.ended)
				}
			})
			if row.program {
				r = join(t, h)
				r.put("m1")
			}
			h.awaitAsked(2)
			h.mu.Lock()
			h.late(wentIn)
			turns := h.turns
			h.held["m1"], h.waiting = !row.comes, nil
			h.dropLocked("m1")
			h.mu.Unlock()
			if !row.comes {
				testwait.Span(t, 500*time.Millisecond, "the message would start a turn at once, and nothing says that it does not")
				h.begin()
			}
			testwait.Eventually(t, "the message to go in again", func() bool {
				h.mu.Lock()
				defer h.mu.Unlock()
				return slices.Contains(h.waiting, "m1")
			})
			h.save()
			r.wantSettled("m1")
			require.Equal(t, turns+1, h.turns)
		})
	}
}

func TestADropThatIsSaidAfterANewJoin(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		away  func(*hub)
		comes bool
	}{
		{"and a turn that ended well before it", func(h *hub) { h.begin(); h.end(acp.StopReasonEndTurn) }, true},
		{"and no turn before it", func(*hub) {}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			h.unsure = true
			h.begin()
			r := join(t, h)
			r.put("m1")
			h.waitFor("m1")
			h.end(acp.StopReasonCancelled)
			h.mu.Lock()
			h.fates["m1"] = "slow"
			h.mu.Unlock()
			h.unseen(func() { row.away(h) })
			h.awaitAsked(2)
			h.mu.Lock()
			h.late(wentIn)
			turns := h.turns
			h.held["m1"], h.waiting = !row.comes, nil
			h.dropLocked("m1")
			h.mu.Unlock()
			if !row.comes {
				testwait.Span(t, 500*time.Millisecond, "the message would start a turn at once, and nothing says that it does not")
				h.begin()
			}
			testwait.Eventually(t, "the message to go in again", func() bool {
				h.mu.Lock()
				defer h.mu.Unlock()
				return slices.Contains(h.waiting, "m1")
			})
			h.save()
			r.wantSettled("m1")
			require.Equal(t, turns+1, h.turns)
		})
	}
}

// The program offers a message and has not read yet of a stop and of the next turn. The launcher takes the
// message into that turn, so the stop says nothing of it.
func TestAStopOfBeforeTheLauncherTookTheMessage(t *testing.T) {
	h := startHub(t)
	h.begin()
	h.fates["m1"] = "silent"
	r := join(t, h)
	r.put("m1")
	h.awaitAsked(1)
	h.end(acp.StopReasonCancelled)
	h.begin()
	h.mu.Lock()
	h.takeLocked("m1")
	h.late(wentIn)
	h.mu.Unlock()
	r.catchUp(h)
	h.wantCalls("m1", legionacp.MethodSteering)
	h.save()
	r.wantSettled("m1")
}

// A program that stood still for a moment reads the answer and the lines after it at once, and can come to the
// lines first.
func TestADropThatIsReadBeforeTheAnswer(t *testing.T) {
	for _, repeat := range []bool{false, true} {
		t.Run(fmt.Sprint("a repeat over a new connection=", repeat), func(t *testing.T) {
			h := startHub(t)
			h.begin()
			calls := []string{legionacp.MethodSteering}
			if !repeat {
				h.fates["m1"] = "slow"
			}
			r := join(t, h)
			r.put("m1")
			if repeat {
				h.waitFor("m1")
				h.breakOff("m1", "silent")
				calls = append(calls, legionacp.MethodSteering)
			}
			h.awaitAsked(len(calls))
			h.end(legionacp.StopReasonFailed)
			h.mu.Lock()
			h.late(wentIn)
			h.mu.Unlock()
			calls = append(calls, offeredAndHeld)
			h.awaitAsked(len(calls))
			testwait.Span(t, 200*time.Millisecond, "the message would start a turn at once, and nothing says that it does not")
			h.wantCalls("m1", calls...)
			h.begin()
			h.waitFor("m1")
			h.wantCalls("m1", append(calls, legionacp.MethodSteering)...)
			h.save()
			r.wantSettled("m1")
		})
	}
}

// The launcher gives a message up while no request for it is open.
func TestAMessageThatTheLauncherGivesUpIsSettled(t *testing.T) {
	h := startHub(t)
	h.begin()
	r := join(t, h)
	refused := make(chan string, 1)
	r.Put(Message{ID: "m1", Blocks: []acp.ContentBlock{acp.TextBlock("one")}}, func(reason string) { refused <- reason })
	h.waitFor("m1")
	h.refuse("m1", "program_died")
	require.Equal(t, "program_died", testwait.Receive(t, "m1 to be settled", refused))
	r.catchUp(h)
	h.wantCalls("m1", legionacp.MethodSteering)
}

func TestALineOfASubagentSaysNothingOfTheAgent(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.begin()
	r := join(t, h)
	r.put("m1")
	h.waitFor("m1")
	h.end(acp.StopReasonCancelled)
	h.mu.Lock()
	for _, update := range []map[string]any{
		{"sessionUpdate": legionacp.UpdateTurnStarted, "turn": "of the subagent"},
		{"sessionUpdate": legionacp.UpdateTurnComplete, "stopReason": acp.StopReasonEndTurn},
		{"sessionUpdate": updateMessageState, "messageId": "m1", "state": messageSaved},
	} {
		h.sayOfLocked("subagent", update)
	}
	h.mu.Unlock()
	testwait.Span(t, 500*time.Millisecond, "the message would be offered or settled at once, and nothing says that it is not")
	r.wantNotSettled()
	h.mu.Lock()
	defer h.mu.Unlock()
	require.Equal(t, 1, h.asked, "the message is offered only when the agent's own next turn begins")
}

// Where the launcher is not certain, it says only at the next offer that the stop holds the message.
func TestAStopWithoutAStateForTheMessage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, fate string
		asks       int
		stop       func(*hub)
	}{
		{"while the program is there", "", 1, func(h *hub) { h.end(acp.StopReasonCancelled) }},
		{"while the program is away", "", 2, (*hub).endUnseen},
		{"before the answer that it took the message", "slow", 1, func(h *hub) {
			h.end(acp.StopReasonCancelled)
			h.mu.Lock()
			defer h.mu.Unlock()
			h.late(wentIn)
		}},
		{"while the message is on its way into the turn", "silent", 1, func(h *hub) {
			h.end(acp.StopReasonCancelled)
			h.mu.Lock()
			defer h.mu.Unlock()
			h.tellLocked("m1")
			h.late(wentIn)
		}},
		{"and the launcher restarts", "", 2, func(h *hub) {
			h.end(acp.StopReasonCancelled)
			h.stop()
			h.start()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := startHub(t)
			h.unsure = true
			h.fates["m1"] = row.fate
			h.begin()
			r := join(t, h)
			r.put("m1")
			h.awaitAsked(1)
			row.stop(h)
			testwait.Span(t, 500*time.Millisecond, "the message would start a turn at once, or at the next join, and nothing says that it does not")
			h.waitFor()
			h.wantCalls("m1", slices.Repeat([]string{legionacp.MethodSteering}, row.asks)...)
			require.Equal(t, 1, h.turns)
			h.begin()
			h.waitFor("m1")
			h.save()
			r.wantSettled("m1")
			require.Equal(t, 2, h.turns)
		})
	}
}

// The launcher says that it dropped the message after the end of the turn, or only during the next one, or
// nothing at all. No request may come before the next turn: the launcher would refuse it, and no count of
// turns shows that.
func TestAMessageOfATurnThatEndedBadlyGoesInWithTheNextTurn(t *testing.T) {
	t.Parallel()
	for _, reason := range []acp.StopReason{acp.StopReasonCancelled, acp.StopReasonRefusal, legionacp.StopReasonFailed, legionacp.StopReasonInterrupted} {
		for _, dropped := range []string{"after the turn", "during the next turn", "never"} {
			if reason == legionacp.StopReasonFailed && dropped == "never" {
				continue
			}
			t.Run(fmt.Sprintf("%s, dropped %s", reason, dropped), func(t *testing.T) {
				h := startHub(t)
				h.unsure = dropped != "after the turn"
				r := join(t, h)
				r.put("m1")
				h.waitFor("m1")
				h.end(reason)
				calls := []string{legionacp.MethodSteering, acp.AgentMethodSessionPrompt}
				if reason == legionacp.StopReasonFailed && dropped == "after the turn" {
					calls = append(calls, offeredAndHeld)
				}
				h.awaitAsked(len(calls))
				testwait.Span(t, 500*time.Millisecond, "a request would come at once, and nothing says that none does")
				h.waitFor()
				h.wantCalls("m1", calls...)
				require.Equal(t, 1, h.turns)
				h.mu.Lock()
				h.beginLocked("")
				if dropped == "during the next turn" {
					h.dropLocked("m1")
				}
				h.mu.Unlock()
				h.waitFor("m1")
				r.catchUp(h)
				h.wantCalls("m1", append(calls, legionacp.MethodSteering)...)
				h.save()
				r.wantSettled("m1")
			})
		}
	}
}

func (r *running) catchUp(h *hub) {
	r.t.Helper()
	for range 2 {
		r.probes++
		probe := fmt.Sprint("probe-", r.probes)
		r.put(probe)
		testwait.Eventually(r.t, "the launcher to have "+probe, func() bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return slices.Contains(h.waiting, probe)
		})
		h.saveThose(func(message string) bool { return message == probe })
		r.wantSettled(probe)
	}
}

func (h *hub) wantCalls(message string, methods ...string) {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	require.Equal(h.t, methods, h.calls[message])
}

func TestAMessageThatTheProgramKeepsForItsNextTurnIsSentOnce(t *testing.T) {
	for _, before := range []bool{true, false} {
		t.Run(fmt.Sprint("the launcher says so before the end of the turn=", before), func(t *testing.T) {
			h := startHub(t)
			h.begin()
			r := join(t, h)
			r.put("m1")
			h.waitFor("m1")
			h.endKept(before)
			h.begin()
			r.catchUp(h)
			h.shortTurn()
			h.begin()
			r.catchUp(h)
			h.wantCalls("m1", legionacp.MethodSteering)
			h.save()
			r.wantSettled("m1")
		})
	}
}

// The launcher sends a message again itself after an error of the model.
func TestAMessageWhoseTurnFailsIsSentOnce(t *testing.T) {
	for _, row := range []struct {
		name  string
		inOne bool
		again string
		calls []string
	}{
		{"its own turn", false, "m1", []string{legionacp.MethodSteering, acp.AgentMethodSessionPrompt}},
		{"the turn that it went into", true, "m0", []string{legionacp.MethodSteering}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := startHub(t)
			if row.inOne {
				h.begin()
			}
			r := join(t, h)
			r.put("m1")
			h.waitFor("m1")
			for range 3 {
				h.fail()
				h.retry(row.again)
				r.catchUp(h)
			}
			h.wantCalls("m1", row.calls...)
			h.save()
			r.wantSettled("m1")
		})
	}
}

func TestAStopEndsWhileTheProgramIsAway(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.begin()
	r := join(t, h)
	r.put("m1")
	h.waitFor("m1")
	h.end(acp.StopReasonCancelled)
	h.waitFor()
	h.stop()
	h.shortTurn()
	h.start()
	h.waitFor("m1")
	h.save()
	r.wantSettled("m1")
	require.Equal(t, 3, h.turns, "the message has a turn of its own")
}

func TestALineOfAnEarlierConnectionSaysNothing(t *testing.T) {
	t.Parallel()
	c := NewConversation(nil, nil)
	c.Put(Message{ID: "m1"}, func(string) {})
	c.open[0].state = held
	earlier, current := &handler{c: c}, &handler{c: c}
	c.current = current
	line := acpclient.Update{Kind: legionacp.UpdateTurnComplete, Raw: json.RawMessage(`{"update":{"stopReason":"end_turn"}}`)}
	earlier.Update(line)
	require.Equal(t, held, c.open[0].state)
	current.Update(line)
	require.Equal(t, toSend, c.open[0].state)
}

func TestTheLauncherRestarts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		stop func(h *hub)
	}{
		{"before the message is saved", (*hub).stop},
		{"after it is saved and before it says so", (*hub).saveUnseen},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := startHub(t)
			h.begin()
			r := join(t, h)
			r.put("m1", "m2")
			h.waitFor("m1", "m2")
			row.stop(h)
			r.wantNotSettled()
			h.start()
			h.waitFor("m1", "m2")
			h.save()
			r.wantSettled("m1", "m2")
			require.Equal(t, []string{"m1", "m2"}, h.said())
		})
	}
}

type countedClose struct {
	io.ReadWriteCloser
	closed *atomic.Int32
}

func (c countedClose) Close() error {
	c.closed.Add(1)
	return c.ReadWriteCloser.Close()
}

// The launcher ends a connection, and this side of it stays open until the program closes it.
func TestAnEndedConnectionIsClosed(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	var closed atomic.Int32
	c := NewConversation(func(ctx context.Context) (io.ReadWriteCloser, error) {
		rw, err := h.dial(ctx)
		return countedClose{rw, &closed}, err
	}, nil)
	go func() { _ = c.Run(t.Context()) }()
	joined := func(n int) {
		testwait.Eventually(t, fmt.Sprintf("join %d", n), func() bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return len(h.joins) == n
		})
	}
	joined(1)
	require.Zero(t, closed.Load())
	h.hangUp()
	joined(2)
	require.EqualValues(t, 1, closed.Load())
}

func TestTheConnectionEndsWhileAMessageIsSent(t *testing.T) {
	t.Parallel()
	for _, fate := range []string{"lost", "taken"} {
		t.Run(fate, func(t *testing.T) {
			h := startHub(t)
			h.begin()
			h.fates["m1"] = fate
			r := join(t, h)
			r.put("m1", "m2")
			h.waitFor("m1", "m2")
			h.save()
			r.wantSettled("m1", "m2")
			require.Equal(t, []string{"m1", "m2"}, h.said(), "each message once")
			require.Len(t, h.joins, 2, "the program joined again")
		})
	}
}

func TestAnAnswerThatTheLauncherTookAMessageCanComeAfterTheTurn(t *testing.T) {
	for _, row := range []struct {
		name   string
		repeat bool
		calls  []string
	}{
		{"the first time", false, []string{legionacp.MethodSteering}},
		{"a repeat over a new connection", true, []string{legionacp.MethodSteering, legionacp.MethodSteering}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := startHub(t)
			h.begin()
			if !row.repeat {
				h.fates["m1"] = "slow"
			}
			r := join(t, h)
			r.put("m1")
			if row.repeat {
				h.waitFor("m1")
				h.breakOff("m1", "silent")
			}
			h.awaitAsked(len(row.calls))
			h.fail()
			h.retry("m0")
			h.mu.Lock()
			h.late(wentIn)
			h.mu.Unlock()
			r.catchUp(h)
			h.wantCalls("m1", row.calls...)
			h.save()
			r.wantSettled("m1")
		})
	}
}

// The launcher's answer can come after lines that say more: a stop, and the next turn.
func TestAnAnswerOfBeforeTheNextTurn(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]legionacp.SteeringResult{"went in": wentIn, "stopped": stopped} {
		t.Run(name, func(t *testing.T) {
			h := startHub(t)
			h.begin()
			h.fates["m1"] = "silent"
			r := join(t, h)
			r.put("m1")
			h.awaitAsked(1)
			h.end(acp.StopReasonCancelled)
			h.begin()
			h.mu.Lock()
			h.late(answer)
			h.mu.Unlock()
			h.waitFor("m1")
			h.save()
			r.wantSettled("m1")
			require.Equal(t, 2, h.turns)
		})
	}
}

// The launcher holds the message back for a stop. Before that answer arrives, a person's turn begins.
func TestAnAnswerOfBeforeAPersonsTurnHoldsNothing(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.fates["m1"] = "silent"
	r := join(t, h)
	r.put("m1")
	h.awaitAsked(1)
	h.mu.Lock()
	h.beginLocked("")
	h.late(stopped)
	h.mu.Unlock()
	h.waitFor("m1")
	h.save()
	r.wantSettled("m1")
	require.Equal(t, 1, h.turns)
}

// The message could start a turn when the launcher was asked. A person stopped another turn since.
func TestAnAnswerOfBeforeAStopStartsNoTurn(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.fates["m1"] = "silent"
	r := join(t, h)
	r.put("m1")
	h.awaitAsked(1)
	h.mu.Lock()
	h.beginLocked("")
	h.held["m1"] = true
	h.endLocked(acp.StopReasonCancelled)
	h.late(mayStart)
	h.mu.Unlock()
	h.awaitAsked(2)
	h.mu.Lock()
	turns := h.turns
	h.mu.Unlock()
	require.Equal(t, 1, turns, "the message started a turn after the stop")
	h.begin()
	h.waitFor("m1")
	h.save()
	r.wantSettled("m1")
	require.Equal(t, 2, h.turns)
}

// The launcher can say only now that an earlier stop dropped the message, which it has offered anew
// since. Its answer counts and not that line.
func TestALateDropHoldsNothing(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.fates["m1"] = "silent"
	r := join(t, h)
	r.put("m1")
	h.awaitAsked(1)
	h.mu.Lock()
	h.dropLocked("m1")
	h.late(mayStart)
	h.mu.Unlock()
	h.waitFor("m1")
	h.save()
	r.wantSettled("m1")
	require.Equal(t, 1, h.turns)
}

func TestTheRunEndsWhileAMessageHasNoAnswer(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.begin()
	h.fates["m1"] = "silent"
	r := join(t, h)
	r.put("m1")
	h.awaitAsked(1)
	r.stop()
	require.ErrorIs(t, testwait.Receive(t, "the end of the run", r.ended), context.Canceled)
}

func TestAStopWhileTheProgramIsAway(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.begin()
	r := join(t, h)
	r.put("m1")
	h.waitFor("m1")
	h.endUnseen()
	h.awaitAsked(2)
	r.put("m2")
	h.waitFor("m2", "m1")
	h.save()
	r.wantSettled("m2", "m1")
	require.Equal(t, 2, h.turns)
}

func TestADroppedMessageAfterARestartDuringATurn(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.begin()
	r := join(t, h)
	r.put("m1")
	h.waitFor("m1")
	h.end(acp.StopReasonCancelled)
	h.waitFor()
	h.stop()
	h.begin()
	h.start()
	h.waitFor("m1")
	h.save()
	r.wantSettled("m1")
}

func TestAMessageThatIsNeverTakenIsSettled(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"taken_back", "plan_mode", "program_died"} {
		for _, turn := range []bool{false, true} {
			t.Run(fmt.Sprint(reason, " turn=", turn), func(t *testing.T) {
				h := startHub(t)
				if turn {
					h.begin()
				}
				h.never["m1"] = reason
				r := join(t, h)
				r.put("m1", "m2")
				r.wantSettled("m1")
				h.waitFor("m2")
			})
		}
	}
}

func TestARefusedMessageComesAgainLaterAndHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.refuses["m1"] = true
	r := join(t, h)
	began := time.Now()
	r.put("m1", "m2", "m3")
	h.waitFor("m2", "m3")
	h.save()
	r.wantSettled("m2", "m3")
	r.wantNotSettled()

	h.mu.Lock()
	delete(h.refuses, "m1")
	h.mu.Unlock()
	h.waitFor("m2", "m3", "m1")
	require.GreaterOrEqual(t, time.Since(began), longestWait, "a refused message must not come again at once")
	h.save()
	r.wantSettled("m1")
}

// The second can say that the first is over.
func TestQuietMessagesKeepTheirOrderAlsoAfterARefusal(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.begin()
	h.refuses["loss"] = true
	r := join(t, h)
	for _, id := range []string{"loss", "again"} {
		r.Put(Message{ID: id, Blocks: textBlocks("text of " + id), Quiet: true}, func(string) {})
	}
	r.put("m1")
	h.waitFor("m1")
	h.mu.Lock()
	delete(h.refuses, "loss")
	h.mu.Unlock()
	h.waitFor("m1", "loss", "again")
}

func TestMessagesWaitShortlyWhileAdmissionIsClosed(t *testing.T) {
	for _, when := range []string{"before the steer", "before the prompt"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			asks := 3
			if h.closed = when == "before the steer"; !h.closed {
				asks++
				h.idle = func() {
					h.mu.Lock()
					defer h.mu.Unlock()
					h.closed = true
				}
			}
			r := join(t, h)
			began := time.Now()
			r.put("m1", "m2", "m3")
			h.awaitAsked(asks)
			require.Greater(t, time.Since(began), closedWait, "one message asks for all of them")
			r.wantNotSettled()
			h.mu.Lock()
			h.closed = false
			h.mu.Unlock()
			h.waitFor("m1", "m2", "m3")
			require.Less(t, time.Since(began), longestWait)
			h.save()
			r.wantSettled("m1", "m2", "m3")
		})
	}
}

func TestADroppedMessageMissesAShortTurn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		stop func(*hub)
	}{
		{"a later stop", func(h *hub) { h.end(acp.StopReasonCancelled) }},
		{"a later stop while the program is away", (*hub).endUnseen},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := startHub(t)
			h.begin()
			r := join(t, h)
			r.put("m1")
			h.waitFor("m1")
			h.end(acp.StopReasonCancelled)
			h.shortTurn()
			h.waitFor("m1")
			require.Equal(t, 3, h.turns, "the message has a turn of its own")

			row.stop(h)
			testwait.Span(t, 500*time.Millisecond, "the message would start a turn at once, or at the next join, and nothing says that it does not")
			h.waitFor()
			r.put("m2")
			h.waitFor("m2", "m1")
			h.save()
			r.wantSettled("m2", "m1")
			require.Equal(t, 4, h.turns)
		})
	}
}

func TestAnAgentThatTakesNoPicturesGetsTheTextAlone(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.noPictures = true
	h.begin()
	r := join(t, h)
	r.Put(Message{ID: "m1", Blocks: []acp.ContentBlock{acp.TextBlock("look"), acp.ImageBlock("aGVsbG8=", "image/png")}}, func(string) {})
	h.waitFor("m1")
	h.mu.Lock()
	defer h.mu.Unlock()
	require.Equal(t, []acp.ContentBlock{acp.TextBlock("look")}, h.blocks["m1"])
}

func TestTheLauncherGetsTheKeyThatTheSenderGaveTheMessage(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	r := join(t, h)
	r.Put(Message{ID: "m1", Key: "task-7", Blocks: []acp.ContentBlock{acp.TextBlock("hello")}}, func(string) {})
	h.waitFor("m1")
	r.Put(Message{ID: "m2", Blocks: []acp.ContentBlock{acp.TextBlock("hello")}}, func(string) {})
	h.waitFor("m1", "m2")
	h.mu.Lock()
	defer h.mu.Unlock()
	require.Equal(t, map[string][]string{"m1": {legionacp.MethodSteering + " task-7", acp.AgentMethodSessionPrompt + " task-7"}}, h.keys)
}

func TestTheJoinNamesNoWriterAndEachMessageDoes(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	r := join(t, h)
	r.Put(Message{ID: "m1", Writer: "person:ana@example.com", Blocks: []acp.ContentBlock{acp.TextBlock("hello")}}, func(string) {})
	r.Put(Message{ID: "m2", Blocks: []acp.ContentBlock{acp.TextBlock("hello")}}, func(string) {})
	h.waitFor("m1", "m2")
	require.Equal(t, map[string]string{"m1": "person:ana@example.com", "m2": ""}, h.writers)
	require.Len(t, h.joins, 1)
	require.NotContains(t, h.joins[0].Meta, legionacp.KeyActingFor)
	require.JSONEq(t, `"write"`, string(h.joins[0].Meta[legionacp.KeyAccess]))
	require.Equal(t, legionacp.HistoryPendingOnly, h.joins[0].HistoryPolicy)
}

func TestARepeatOfAnOpenMessageIsPutOnce(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.begin()
	r := join(t, h)
	r.put("m1", "m1")
	h.waitFor("m1")
	h.save()
	r.wantSettled("m1", "m1")
	require.Equal(t, []string{"m1"}, h.said())
}

func TestTheEndOfTheSessionEndsTheRun(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.begin()
	r := join(t, h)
	r.put("m1")
	h.waitFor("m1")
	h.sayEnded()
	h.stop()
	err := testwait.Receive(t, "the run to end", r.ended)
	require.True(t, errors.Is(err, ErrSessionEnded), "the run ended with %v", err)
	require.Empty(t, h.said())
}

// The lines of a connection are handed over after its end too. This launcher stays up, so a program that
// misses the agent's end joins it again and never ends.
func TestTheEndOfTheSessionIsReadBehindTheEndOfTheConnection(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.begin()
	h.refuses["m2"] = true
	const refused, over = "the launcher refused a message", "the connection to the launcher ended"
	seen := logged{refused: make(chan struct{}, 1), over: make(chan struct{}, 1)}
	c := NewConversation(h.dial, slog.New(slog.NewTextHandler(seen, nil)))
	ended := make(chan error, 1)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	go func() { ended <- c.Run(ctx) }()
	c.Put(Message{ID: "m1", Blocks: textBlocks("text")}, func(string) { testwait.Receive(t, "the program to see the end of the connection", seen[over]) })
	h.waitFor("m1")
	c.Put(Message{ID: "m2", Blocks: textBlocks("text")}, func(string) {})
	testwait.Receive(t, "the program to read that m2 is refused", seen[refused])
	h.save()
	h.sayEnded()
	h.hangUp()
	require.ErrorIs(t, testwait.Receive(t, "the run to end", ended), ErrSessionEnded)
}

type logged map[string]chan struct{}

func (l logged) Write(line []byte) (int, error) {
	for text, came := range l {
		if strings.Contains(string(line), text) {
			select {
			case came <- struct{}{}:
			default:
			}
		}
	}
	return len(line), nil
}

func TestTheSessionIsTheOneOfTheJoin(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.stop()
	r := join(t, h)
	ended, stop := context.WithCancel(context.Background())
	stop()
	_, err := r.Session(ended)
	require.ErrorIs(t, err, context.Canceled)
	h.start()
	session, err := r.Session(testwait.Context(t))
	require.NoError(t, err)
	require.Equal(t, hubSession, session)
}

func TestAnotherSessionGetsNoneOfTheMessages(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.begin()
	r := join(t, h)
	r.put("m1")
	h.waitFor("m1")
	h.stop()
	h.startAs("conversation-2")
	err := testwait.Receive(t, "the run to end", r.ended)
	require.ErrorIs(t, err, ErrSessionEnded)
	require.Empty(t, h.said())
	require.Empty(t, h.waiting)
}

func TestTheRegistrationSaysWhereTheConversationComesFrom(t *testing.T) {
	t.Parallel()
	for stated, want := range map[string]string{
		"":                `{"kind":"incomplete","sessions":[]}`,
		`{"kind":"none"}`: `{"kind":"none"}`,
	} {
		h := startHub(t)
		h.sources = stated
		r := join(t, h)
		r.put("m1")
		h.waitFor("m1")
		sent, err := json.Marshal(registration{TranscriptSources: r.Sources(), SubscribeRequest: listenerwire.SubscribeRequest{SessionID: "session-1"}})
		require.NoError(t, err)
		var body map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(sent, &body))
		require.JSONEq(t, want, string(body["transcript_sources"]))
		require.JSONEq(t, `"session-1"`, string(body["session_id"]))
	}
}
