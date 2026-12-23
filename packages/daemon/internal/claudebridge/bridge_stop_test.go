package claudebridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	toolStop          = "stoppable interrupt-tool.jsonl"
	earlyStop         = "stoppable interrupt-again-at-init.jsonl"
	beforePromptCheck = "stoppable interrupt-before-prompt-check.jsonl"
)

type stopWireAnswer struct {
	ID        string   `json:"id"`
	OK        bool     `json:"ok"`
	Error     string   `json:"error"`
	Code      string   `json:"code"`
	Outcome   string   `json:"outcome"`
	Withdrawn []string `json:"withdrawn"`
}

func (c *inboxClient) stopAnswer(id, outcome string, withdrawn ...string) {
	c.t.Helper()
	var got stopWireAnswer
	c.readLine(&got)
	if got.ID != id || !got.OK || got.Error != "" || got.Code != "" || got.Outcome != outcome ||
		!slices.Equal(got.Withdrawn, withdrawn) || (got.Withdrawn != nil) != (outcome == "stopped") {
		c.t.Fatalf("stop answer %+v, want %s ok %s, withdrawn %q (present only on stopped)", got, id, outcome, withdrawn)
	}
}

func (c *inboxClient) person(id, message, content string) {
	c.t.Helper()
	c.writeLine(map[string]string{"id": id, "message": message, "content": content})
}

func (c *inboxClient) deliveryAnswer(id, errText, code string) {
	c.t.Helper()
	var got stopWireAnswer
	c.readLine(&got)
	if got.ID != id || got.OK != (errText == "") || got.Error != errText || got.Code != code || got.Outcome != "" || got.Withdrawn != nil {
		c.t.Fatalf("delivery answer %+v, want id %q, error %q, code %q", got, id, errText, code)
	}
}

// stopWait is the wait the current claude-envoy states in its stop line (STOP_ANSWER_MS in
// packages/claude-envoy/src/legion-inbox.ts), stopBound the bound of a stop of that line, and
// stopMargin its margin, where a stop settled from lines held behind its pending records answers.
const (
	stopWait   = 4500 * time.Millisecond
	stopBound  = stopWait - stopAnswerRoom
	stopMargin = stopBound - pendingMargin
)

// requestStop writes the stop line the current claude-envoy writes, which states its wait.
func (r *rig) requestStop(id, turn string) *inboxClient {
	r.t.Helper()
	c := r.dialInbox()
	c.writeLine(map[string]any{"id": id, "kind": "stop", "turn": turn, "wait_ms": stopWait.Milliseconds()})
	return c
}

// requestLegacyStop writes the stop line claude-envoy 7.3.0 writes, which states no wait.
func (r *rig) requestLegacyStop(id, turn string) *inboxClient {
	r.t.Helper()
	c := r.dialInbox()
	c.writeLine(map[string]string{"id": id, "kind": "stop", "turn": turn})
	return c
}

func (r *rig) watch(id string) *inboxClient {
	r.t.Helper()
	c := r.dialInbox()
	c.writeLine(map[string]string{"id": id, "kind": "turns"})
	return c
}

var namedTurn = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (c *inboxClient) turnState(id string, running bool) string {
	c.t.Helper()
	var got struct {
		ID      string `json:"id"`
		Turn    string `json:"turn"`
		Running *bool  `json:"running"`
	}
	c.readLine(&got)
	if got.ID != id || got.Running == nil || *got.Running != running ||
		(running && !namedTurn.MatchString(got.Turn)) || (!running && got.Turn != "") {
		c.t.Fatalf("turn state %+v, want %s running=%t and a turn id only while running", got, id, running)
	}
	return got.Turn
}

func (r *rig) idleWatch() *inboxClient {
	r.t.Helper()
	w := r.watch("watch")
	w.turnState("watch", false)
	return w
}

func (r *rig) interruptCount() int {
	return strings.Count(r.recorded(), `"subtype":"interrupt"`)
}

func (r *rig) expectInterrupts(n int) {
	r.t.Helper()
	if got := r.interruptCount(); got != n {
		r.t.Fatalf("Claude Code read %d interrupts, want %d:\n%s", got, n, r.recorded())
	}
}

// interruptBound is how long waitInterrupts waits. An interrupt the bridge owes reaches Claude
// Code within seconds of the Stop, so a missing one fails its own test within this bound, rather
// than at the test binary's deadline, which every test after it would then fail at too.
const interruptBound = 20 * time.Second

func (r *rig) waitInterrupts(n int) {
	r.t.Helper()
	if !testwait.Holds(interruptBound, 5*time.Millisecond, func() bool { return r.interruptCount() >= n }) {
		r.t.Fatalf("Claude Code read %d interrupts in %v, want %d; the bridge logged:\n%s\nClaude Code recorded:\n%s", r.interruptCount(), interruptBound, n, r.log, r.recorded())
	}
	r.expectInterrupts(n)
}

func (r *rig) sawInput(text string) {
	r.t.Helper()
	r.waitFor("Claude Code to read "+text, func() bool { return strings.Contains(r.recorded(), text) })
}

func (r *rig) endPrompt(id string, aborted bool) map[string]any {
	r.t.Helper()
	if aborted {
		frame := r.expect("message_end", nil)
		message, _ := frame["message"].(map[string]any)
		if message["stopReason"] != "aborted" || message["errorMessage"] != nil {
			r.t.Fatalf("stopped message_end = %v", frame)
		}
	}
	r.expect("agent_end", nil)
	return r.expect("prompt_result", map[string]any{"id": id, "agentInvoked": true})
}

func (r *rig) beginStopPrompt(body string) string {
	r.t.Helper()
	w := r.idleWatch()
	return r.startWatchedPrompt(w, body)
}

func (r *rig) startWatchedPrompt(w *inboxClient, body string) string {
	r.t.Helper()
	r.prompt("prompt", body)
	turn := w.turnState("watch", true)
	r.expect("agent_start", nil)
	switch body {
	case toolStop, "stoppable interrupt-at-init.jsonl", "stoppable interrupt-race-success.jsonl",
		"stoppable interrupt-in-stop-hook.jsonl", "stop-provider":
		// The model frame proves that the bridge has processed the step's init.
		if got := r.nextRaw()["type"]; got != "legion_set_model" {
			r.t.Fatalf("want the step's init before stop, got %s", got)
		}
	}
	return turn
}

// The feature sign is this socket's path; the old delivery shape still works.
func TestTheBridgeTellsClaudeCodeItReadsAStopLine(t *testing.T) {
	t.Parallel()
	for _, inherited := range []string{"", "/different/inbox.sock"} {
		t.Run("inherited="+inherited, func(t *testing.T) {
			t.Parallel()
			r := newRigWithEnv(t, []string{"LEGION_CLAUDE_INBOX_STOP=" + inherited}, "--resume", sessionID)
			r.sawInput(`"subtype":"initialize"`)
			path := inboxPathOf(t, r)
			if !strings.Contains(r.recorded(), "\ninbox-stop "+path+"\n") {
				t.Fatalf("Claude Code did not get the inbox path as the stop sign:\n%s", r.recorded())
			}
		})
	}
}

func TestALineWithNoKindIsADeliveryWhateverElseItCarries(t *testing.T) {
	t.Parallel()
	r := newRig(t, "--resume", sessionID)
	c := r.dialInbox()
	c.writeLine(map[string]string{"id": "delivery", "content": "say legacy shape", "message": "dispatch-id", "unknown": "ignored"})
	r.expect("agent_start", nil)
	c.deliveryAnswer("delivery", "", "")
	r.expect("agent_end", nil)
	if got := strings.Count(r.recorded(), `"type":"user"`); got != 1 || !strings.Contains(r.recorded(), `"text":"say legacy shape"`) {
		t.Fatalf("want one user line for the delivery:\n%s", r.recorded())
	}
}

// One subtest for each state of the bridge a stop line can find that no test of its own holds:
// an exit of Claude Code, a held first line, a second stop of one turn and a stop before or after
// the step's init each have a named test.
func TestAStopLineInEachBridgeState(t *testing.T) {
	t.Parallel()
	for _, command := range []bool{false, true} {
		t.Run(fmt.Sprintf("idle command=%t", command), func(t *testing.T) {
			t.Parallel()
			var env []string
			if command {
				env = append(env, "FAKE_CLAUDE_OPEN_COMMAND=idle")
			}
			r := newRigWithEnv(t, env, "--resume", sessionID)
			if command {
				r.sawInput(`"request_id":"command-open"`)
			}
			r.idleWatch()
			r.requestStop("stop", "old").stopAnswer("stop", "nothing")
			if r.state("idle") {
				t.Fatal("the stop or the command started a turn")
			}
			if command {
				r.release("command-idle")
			}
			r.prompt("next", "say still idle until this prompt")
			r.expect("agent_start", nil)
			r.endPrompt("next", false)
			r.expectInterrupts(0)
		})
	}
	t.Run("another turn runs", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, "--resume", sessionID)
		w := r.idleWatch()
		r.prompt("first", "say first")
		r.expect("agent_start", nil)
		old := w.turnState("watch", true)
		r.endPrompt("first", false)
		w.turnState("watch", false)
		r.prompt("second", "wait finish")
		r.expect("agent_start", nil)
		w.turnState("watch", true)
		r.requestStop("old-stop", old).stopAnswer("old-stop", "nothing")
		if !r.state("still-running") {
			t.Fatal("the stale stop ended the current turn")
		}
		r.release("finish")
		r.endPrompt("second", false)
		r.expectInterrupts(0)
	})
	t.Run("self-started", func(t *testing.T) {
		t.Parallel()
		r := newRigWithEnv(t, []string{"FAKE_CLAUDE_SELF_STARTED=interrupt-self-started.jsonl"}, "--resume", sessionID)
		w := r.idleWatch()
		r.release("self-start")
		turn := w.turnState("watch", true)
		r.expect("agent_start", nil)
		c := r.requestStop("background-stop", turn)
		r.waitInterrupts(1)
		r.release("stop-result")
		c.stopAnswer("background-stop", "stopped")
		r.expect("message_end", nil)
		r.expect("agent_end", nil)
		w.turnState("watch", false)
		r.expectInterrupts(1)
	})
	t.Run("shim holds Claude output", func(t *testing.T) {
		t.Parallel()
		clock := &stopClock{}
		r := startRig(t, []string{"FAKE_CLAUDE_STOP_BURST=1"}, clock, "--resume", sessionID)
		turn := r.beginStopPrompt(toolStop)
		r.logged("Claude Code's output waits")
		c := r.requestStop("held-stop", turn)
		r.logged("held-stop waits for Claude Code's output")
		r.expectInterrupts(0)
		for range 3*framesHighWater + 1 { // the burst plus the tool call of interrupt-tool.jsonl
			if got := r.nextWithSummaries()["type"]; got != "tool_execution_start" {
				t.Fatalf("while draining backpressure, got %s", got)
			}
		}
		r.waitInterrupts(1)
		r.release("stop-result")
		c.stopAnswer("held-stop", "stopped")
		r.endPrompt("prompt", true)
	})
	t.Run("result already written while the shim is behind", func(t *testing.T) {
		t.Parallel()
		r := newRigOn(t, &stopClock{}, "--resume", sessionID)
		turn := r.beginStopPrompt("stop-backpressure")
		r.logged("Claude Code's output waits")
		c := r.requestStop("held-stop", turn)
		r.logged("held-stop waits for Claude Code's output")
		r.release("stop-result")
		r.sawInput("out natural result")
		r.endPrompt("prompt", false) // also drains the tool summaries
		c.stopAnswer("held-stop", "nothing")
		r.prompt("next", "say next")
		r.expect("agent_start", nil)
		r.endPrompt("next", false)
		r.expectInterrupts(0)
	})
}

// A stop put off while the shim is behind sends its interrupt only once the bridge has acted on
// everything Claude Code wrote before the shim caught up. Here the result has reached the bridge
// only in part, as a line written into a pipe the bridge has stopped reading does: the bridge
// holds half a line that no channel offers the loop, and the rest of it ends the step, so the stop
// is nothing and Claude Code reads no interrupt.
func TestADeferredStopWaitsForTheLineClaudeCodeIsWriting(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, &stopClock{}, "--resume", sessionID)
	turn := r.beginStopPrompt("stop-split-result")
	r.logged("Claude Code's output waits")
	c := r.requestStop("held-stop", turn)
	r.logged("held-stop waits for Claude Code's output")
	r.release("stop-result")
	r.sawInput("out half a result")
	for range 3 * framesHighWater {
		if got := r.nextWithSummaries()["type"]; got != "tool_execution_start" {
			t.Fatalf("while draining backpressure, got %s", got)
		}
	}
	// The loop has taken the shim's request with the shim caught up, so it has judged the stop.
	if !r.state("judged") {
		t.Fatal("the turn ended before the rest of its result was written")
	}
	r.release("result-end")
	r.endPrompt("prompt", false)
	c.stopAnswer("held-stop", "nothing")
	r.prompt("next", "say next")
	r.expect("agent_start", nil)
	r.endPrompt("next", false)
	r.expectInterrupts(0)
}

func testEarlyStop(t *testing.T, command bool) {
	t.Helper()
	var env []string
	if command {
		env = append(env, "FAKE_CLAUDE_OPEN_COMMAND=1")
	}
	r := startRig(t, env, &stopClock{}, "--resume", sessionID)
	if command {
		r.sawInput(`"request_id":"command-open"`)
	} else {
		// The dropped interrupt was measured on a turn after the first.
		r.prompt("warmup", "say first")
		r.expect("agent_start", nil)
		r.endPrompt("warmup", false)
	}
	turn := r.beginStopPrompt(earlyStop)
	c := r.requestStop("early", turn)
	if command {
		r.sawInput(`"request_id":"command-result"`)
		r.logged("ignoring the success result of the command Claude Code is running")
	}
	r.waitInterrupts(2)
	r.release("stop-result")
	c.stopAnswer("early", "stopped")
	r.endPrompt("prompt", true)
	r.prompt("next", "say next")
	r.expect("agent_start", nil)
	r.endPrompt("next", false)
	r.expectInterrupts(2)
}

// Only the step's init spends the retry, and no next init inherits it.
func TestAStopBeforeTheStepsInitIsWrittenAgainAtThatInit(t *testing.T) {
	t.Parallel()
	t.Run("a dropped interrupt is written again at the step's init", func(t *testing.T) {
		t.Parallel()
		testEarlyStop(t, false)
	})
	t.Run("command init is not the step's", func(t *testing.T) {
		t.Parallel()
		testEarlyStop(t, true)
	})
	t.Run("a result disarms the retry", func(t *testing.T) {
		t.Parallel()
		r := newRigOn(t, &stopClock{}, "--resume", sessionID)
		turn := r.beginStopPrompt("stop-no-init")
		c := r.requestStop("stop", turn)
		r.waitInterrupts(1)
		r.release("stop-result")
		c.stopAnswer("stop", "nothing")
		r.endPrompt("prompt", false)
		r.prompt("next", "say next")
		r.expect("agent_start", nil)
		r.endPrompt("next", false)
		r.expectInterrupts(1)
	})
	t.Run("a timeout disarms the retry", func(t *testing.T) {
		t.Parallel()
		clock := &stopClock{}
		r := newRigOn(t, clock, "--resume", sessionID)
		turn := r.beginStopPrompt("stoppable interrupt-dropped-before-init.jsonl")
		c := r.requestStop("stop", turn)
		r.waitInterrupts(1)
		clock.raise(stopBound)
		c.stopAnswer("stop", "not_taken")
		r.release("stop-init")
		r.release("stop-result")
		r.endPrompt("prompt", false)
		r.prompt("next", "say next")
		r.expect("agent_start", nil)
		r.endPrompt("next", false)
		r.expectInterrupts(1)
	})
}

func testAbortedResult(t *testing.T, body string, interrupts int) {
	t.Helper()
	r := newRigOn(t, &stopClock{}, "--resume", sessionID)
	turn := r.beginStopPrompt(body)
	c := r.requestStop("proof", turn)
	r.waitInterrupts(interrupts)
	r.logged("interrupt control response")
	c.noAnswer()
	r.release("stop-result")
	c.stopAnswer("proof", "stopped")
	r.endPrompt("prompt", true)
	r.logged("stop proof of turn " + turn + ": stopped in ")
	r.expectInterrupts(interrupts)
}

// The nested control response is never the result, regardless of result subtype.
func TestAStopIsAnsweredStoppedOnlyAtTheAbortedResult(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		file       string
		interrupts int
	}{
		{"interrupt-tool.jsonl", 1}, {"interrupt-at-init.jsonl", 1},
		{"interrupt-race-success.jsonl", 1}, {"interrupt-in-stop-hook.jsonl", 1},
		{"interrupt-before-prompt-check.jsonl", 2},
	} {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()
			testAbortedResult(t, "stoppable "+tc.file, tc.interrupts)
		})
	}
}

// The same process takes the next prompt and delivery in the same session.
func TestAStoppedTurnEndsOnceWithNoProviderFailure(t *testing.T) {
	t.Parallel()
	r := newReportingRig(t, "--resume", sessionID)
	turn := r.beginStopPrompt(toolStop)
	c := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.prompt("next", "say retry")
	r.expect("response", map[string]any{"id": "next", "success": false, "code": shimwire.CodeSessionBusy})
	r.release("stop-result")
	c.stopAnswer("stop", "stopped")
	if frame := r.endPrompt("prompt", true); frame["error"] != nil {
		t.Fatalf("stopped prompt result: %v", frame)
	}
	if got := r.reported(); got.Outcome != claim.TurnClean || got.Unprompted || got.Sequence != 1 || got.Message != "" || got.HTTPStatus != 0 {
		t.Fatalf("stop report = %+v", got)
	}
	if strings.Contains(r.log.String(), "the turn failed") || strings.Contains(r.recorded(), "say retry") {
		t.Fatalf("stop was logged as failure or a busy prompt reached Claude Code")
	}
	r.prompt("next", "say retry")
	r.expect("agent_start", nil)
	r.endPrompt("next", false)
	if got := r.reported(); got.Sequence != 2 || got.Outcome != claim.TurnClean {
		t.Fatalf("retry report = %+v", got)
	}
	inbox := r.dialInbox()
	inbox.deliver("next-delivery", "say next delivery")
	r.expect("agent_start", nil)
	inbox.deliveryAnswer("next-delivery", "", "")
	r.expect("agent_end", nil)
	if got := r.reported(); got.Sequence != 3 || !got.Unprompted || got.Outcome != claim.TurnClean {
		t.Fatalf("delivery report = %+v", got)
	}
	if raw := r.recorded(); strings.Count(raw, "\npid ") != 1 || !strings.Contains(raw, "--resume "+sessionID) {
		t.Fatalf("stop changed the process or session:\n%s", raw)
	}
}

// Only unechoed person deliveries captured for the stop are withdrawn, in delivery order.
func TestAStopWithdrawsThePersonsDeliveriesItHeld(t *testing.T) {
	t.Parallel()
	for _, person := range []bool{true, false} {
		t.Run(fmt.Sprintf("taking is a person=%t", person), func(t *testing.T) {
			t.Parallel()
			r := newRigOn(t, &stopClock{}, "--resume", sessionID)
			w, inbox := r.idleWatch(), r.dialInbox()
			if person {
				inbox.person("taking", "dispatch-taking", beforePromptCheck)
			} else {
				inbox.deliver("taking", beforePromptCheck)
			}
			turn := w.turnState("watch", true)
			r.expect("agent_start", nil)
			inbox.person("queued", "dispatch-queued", "say must not run")
			r.logged("Envoy delivery queued waits")
			// The taking delivery is written before the stop, so its step, not its handover's
			// record, is what the stop meets.
			r.sawInput(beforePromptCheck)
			c := r.requestStop("stop", turn)
			r.waitInterrupts(2)
			r.release("stop-result")
			withdrawn := "withdrawn by a stop of turn " + turn
			if person {
				inbox.deliveryAnswer("taking", withdrawn, "withdrawn")
				c.stopAnswer("stop", "stopped", "dispatch-taking", "dispatch-queued")
			} else {
				inbox.deliveryAnswer("taking", "Claude Code ended the step without taking the delivery", "")
				c.stopAnswer("stop", "stopped", "dispatch-queued")
			}
			inbox.deliveryAnswer("queued", withdrawn, "withdrawn")
			r.expect("message_end", nil)
			r.expect("agent_end", nil)
			w.turnState("watch", false)
			if r.state("withdrawn") || strings.Contains(r.recorded(), "say must not run") {
				t.Fatal("withdrawn delivery ran")
			}
		})
	}
}

// A stop leaves non-person deliveries and post-press deliveries in order.
func TestAStopLeavesAnAgentsDeliveryToStartTheNextTurn(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, &stopClock{}, "--resume", sessionID)
	w := r.idleWatch()
	turn := r.startWatchedPrompt(w, toolStop)
	inbox := r.dialInbox()
	inbox.deliver("agent", "say agent message")
	inbox.deliver("phase", "say phase notice")
	r.logged("Envoy delivery phase waits")
	c := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.release("stop-result")
	c.stopAnswer("stop", "stopped")
	r.endPrompt("prompt", true)
	w.turnState("watch", false)
	if w.turnState("watch", true) == turn {
		t.Fatal("the agent's delivery reused the stopped turn")
	}
	inbox.deliveryAnswer("agent", "", "")
	inbox.deliveryAnswer("phase", "", "")
	r.expect("agent_start", nil)
	r.expect("agent_end", nil)
}

func TestADeliveryAfterTheStopLineIsNotTheStops(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, &stopClock{}, "--resume", sessionID)
	turn := r.beginStopPrompt(toolStop)
	inbox := r.dialInbox()
	inbox.person("before", "dispatch-before", "say before stop")
	r.logged("Envoy delivery before waits")
	c := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	inbox.person("after", "dispatch-after", "say after stop")
	r.logged("Envoy delivery after waits")
	r.release("stop-result")
	c.stopAnswer("stop", "stopped", "dispatch-before")
	inbox.deliveryAnswer("before", "withdrawn by a stop of turn "+turn, "withdrawn")
	inbox.deliveryAnswer("after", "", "")
	r.endPrompt("prompt", true)
	r.expect("agent_start", nil)
	r.expect("agent_end", nil)
	if strings.Contains(r.recorded(), "say before stop") {
		t.Fatal("Claude Code read a withdrawn delivery")
	}
}

// A normal result can stop the bridge's next step, not the model step that ended. A turn Claude
// Code started by itself has no next step of the bridge's, so its stop is nothing and its queue
// starts the next turn.
func TestAStepThatEndsBeforeTheInterruptTakes(t *testing.T) {
	t.Parallel()
	for _, queue := range []string{"none", "person", "agent"} {
		t.Run(queue, func(t *testing.T) {
			t.Parallel()
			r := newRigOn(t, &stopClock{}, "--resume", sessionID)
			w := r.idleWatch()
			turn := r.startWatchedPrompt(w, "stop-no-init")
			inbox := r.dialInbox()
			switch queue {
			case "person":
				inbox.person("queued", "dispatch-id", "say person")
			case "agent":
				inbox.deliver("queued", "say agent")
			}
			if queue != "none" {
				r.logged("Envoy delivery queued waits")
			}
			c := r.requestStop("stop", turn)
			r.waitInterrupts(1)
			r.release("stop-result")
			switch queue {
			case "none":
				c.stopAnswer("stop", "nothing")
			case "person":
				c.stopAnswer("stop", "stopped", "dispatch-id")
				inbox.deliveryAnswer("queued", "withdrawn by a stop of turn "+turn, "withdrawn")
			case "agent":
				c.stopAnswer("stop", "stopped")
			}
			r.endPrompt("prompt", false)
			w.turnState("watch", false)
			if queue == "agent" {
				if w.turnState("watch", true) == turn {
					t.Fatal("agent delivery continued the stopped turn")
				}
				inbox.deliveryAnswer("queued", "", "")
				r.expect("agent_start", nil)
				r.expect("agent_end", nil)
			}
			r.expectInterrupts(1)
		})
	}
	t.Run("provider failure keeps its outcome", func(t *testing.T) {
		t.Parallel()
		r := newReportingRig(t, "--resume", sessionID)
		turn := r.beginStopPrompt("stop-provider")
		inbox := r.dialInbox()
		inbox.person("queued", "dispatch-id", "say must not run")
		r.logged("Envoy delivery queued waits")
		c := r.requestStop("stop", turn)
		r.waitInterrupts(1)
		r.release("stop-result")
		c.stopAnswer("stop", "stopped", "dispatch-id")
		inbox.deliveryAnswer("queued", "withdrawn by a stop of turn "+turn, "withdrawn")
		frame := r.expect("message_end", nil)
		if message, _ := frame["message"].(map[string]any); message["stopReason"] != "error" {
			t.Fatalf("provider failure message_end = %v", frame)
		}
		result := r.endPrompt("prompt", false)
		failure, _ := result["error"].(map[string]any)
		if got := r.reported(); got.Outcome != claim.TurnRefused || got.HTTPStatus != 529 || got.Message == "" || failure["httpStatus"] != float64(529) {
			t.Fatalf("provider failure report %+v, prompt result %v", got, result)
		}
	})
	t.Run("a self-started turn keeps its queue", func(t *testing.T) {
		t.Parallel()
		r := startRig(t, []string{"FAKE_CLAUDE_SELF_STARTED=ends-by-itself"}, &stopClock{}, "--resume", sessionID)
		w := r.idleWatch()
		r.release("self-start")
		turn := w.turnState("watch", true)
		r.expect("agent_start", nil)
		inbox := r.dialInbox()
		inbox.person("queued", "dispatch-id", "say person")
		r.logged("Envoy delivery queued waits")
		c := r.requestStop("stop", turn)
		r.waitInterrupts(1)
		r.release("stop-result")
		c.stopAnswer("stop", "nothing")
		r.expect("agent_end", nil)
		w.turnState("watch", false)
		if w.turnState("watch", true) == turn {
			t.Fatal("the queued delivery continued the self-started turn")
		}
		inbox.deliveryAnswer("queued", "", "")
		r.expect("agent_start", nil)
		r.expect("agent_end", nil)
		r.expectInterrupts(1)
	})
}

// The timer starts when the loop takes the line, not when it writes control.
func TestAStopThatNoResultAnswersByItsBoundDidNotTake(t *testing.T) {
	t.Parallel()
	for _, backpressure := range []bool{false, true} {
		t.Run(fmt.Sprintf("backpressure=%t", backpressure), func(t *testing.T) {
			t.Parallel()
			clock := &stopClock{}
			r := newRigOn(t, clock, "--resume", sessionID)
			body := "stop-no-init"
			if backpressure {
				body = "stop-backpressure"
			}
			turn := r.beginStopPrompt(body)
			if backpressure {
				r.logged("Claude Code's output waits")
			}
			inbox := r.dialInbox()
			inbox.person("keep", "dispatch-keep", "say after timeout")
			r.logged("Envoy delivery keep waits")
			c := r.requestStop("time-out", turn)
			if backpressure {
				r.logged("time-out waits for Claude Code's output")
			} else {
				r.waitInterrupts(1)
			}
			clock.raise(stopBound - time.Nanosecond)
			c.noAnswer()
			clock.raise(stopBound)
			c.stopAnswer("time-out", "not_taken")
			r.release("stop-result")
			if backpressure {
				for range 3 * framesHighWater {
					if got := r.nextWithSummaries()["type"]; got != "tool_execution_start" {
						t.Fatalf("while draining backpressure, got %s", got)
					}
				}
			}
			inbox.deliveryAnswer("keep", "", "")
			r.endPrompt("prompt", false) // kept delivery is a step of the original turn
			if backpressure {
				r.expectInterrupts(0)
			} else {
				r.expectInterrupts(1)
			}
		})
	}
}

// A stop line states how long its plugin waits for the answer, and the stop's bound is that wait
// less the 500 ms the answer needs to reach the plugin. The current claude-envoy waits 4.5 s, so a
// turn whose interrupted result comes 3.5 s after its stop's line is a stop that took: it is
// answered stopped; and its stop whose turn has no result is answered not_taken at 4 s, while the
// plugin still waits. claude-envoy 7.3.0's line states no wait, and that plugin gives the stop up
// at 3.5 s and drops a later answer, so its stop keeps a 3 s bound and is answered not_taken then,
// while the plugin still waits. A bridge with one 3 s bound answers the first not_taken; one that
// leaves the answer no room answers the second only at 4.5 s, as the plugin gives it up; one that
// bounds every stop at 4 s leaves the third unanswered until 7.3.0 has given it up.
func TestAStopsBoundIsTheWaitItsLineStatesLessItsAnswer(t *testing.T) {
	t.Run("the current claude-envoy's line", func(t *testing.T) {
		clock := &stopClock{}
		r := newRigOn(t, clock, "--resume", sessionID)
		turn := r.beginStopPrompt(toolStop)
		c := r.requestStop("stop", turn)
		r.waitInterrupts(1)
		clock.raise(3500 * time.Millisecond)
		c.noAnswer()
		r.release("stop-result")
		c.stopAnswer("stop", "stopped")
		r.endPrompt("prompt", true)
	})
	t.Run("the current claude-envoy's line with no result", func(t *testing.T) {
		clock := &stopClock{}
		r := newRigOn(t, clock, "--resume", sessionID)
		turn := r.beginStopPrompt("stop-no-init")
		c := r.requestStop("stop", turn)
		r.waitInterrupts(1)
		// The plugin's 4.5 s less the 500 ms the answer needs to reach it, stated here rather than
		// taken from the bridge's own constants.
		clock.raise(4*time.Second - time.Nanosecond)
		c.noAnswer()
		clock.raise(4 * time.Second)
		if got, answered := c.answerWithin(time.Second); !answered || got.Outcome != "not_taken" {
			t.Fatalf("the stop got %+v (answered %t) at 4 s, want not_taken: its bound is the 4.5 s its line states less 500 ms", got, answered)
		}
		r.release("stop-result")
		r.endPrompt("prompt", false)
	})
	t.Run("claude-envoy 7.3.0's line", func(t *testing.T) {
		clock := &stopClock{}
		r := newRigOn(t, clock, "--resume", sessionID)
		turn := r.beginStopPrompt("stop-no-init")
		c := r.requestLegacyStop("stop", turn)
		r.waitInterrupts(1)
		// The 3.5 s at which a plugin whose line states no wait gives the stop up, less the 500 ms
		// the answer needs to reach it, stated here rather than taken from the bridge's own constants.
		clock.raise(3*time.Second - time.Nanosecond)
		c.noAnswer()
		clock.raise(3 * time.Second)
		if got, answered := c.answerWithin(time.Second); !answered || got.ID != "stop" || !got.OK || got.Outcome != "not_taken" || got.Withdrawn != nil {
			t.Fatalf("the stop got %+v (answered %t) at 3 s, want stop ok not_taken naming nothing: a line that states no wait is given up at 3.5 s", got, answered)
		}
		r.release("stop-result")
		r.endPrompt("prompt", false)
	})
}

// Both callers get the same outcome and different request ids.
func TestASecondStopOfATurnGetsTheFirstsAnswer(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, &stopClock{}, "--resume", sessionID)
	turn := r.beginStopPrompt(toolStop)
	c := r.requestStop("first", turn)
	r.waitInterrupts(1)
	second := r.requestStop("second", turn)
	r.logged("stop second joins stop first")
	r.release("stop-result")
	c.stopAnswer("first", "stopped")
	second.stopAnswer("second", "stopped")
	r.endPrompt("prompt", true)
	r.expectInterrupts(1)
}

// An earlier delivery awaiting its echo does not share the stop connection's queue.
func TestAStopLineIsAnsweredOnItsOwnConnection(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, &stopClock{}, "--resume", sessionID)
	turn := r.beginStopPrompt(toolStop)
	d := r.dialInbox()
	d.deliver("agent", "held delivery-may-echo")
	r.logged("Envoy delivery agent waits")
	c := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.release("stop-result")
	c.stopAnswer("stop", "stopped")
	r.endPrompt("prompt", true)
	r.expect("agent_start", nil)
	r.release("delivery-may-echo")
	d.deliveryAnswer("agent", "", "")
	r.expect("agent_end", nil)
}

// Two watches see the same edges, a late watch gets the current state, and turns have new ids.
func TestTheTurnsWatchNamesATurnBeforeClaudeCodesInit(t *testing.T) {
	t.Parallel()
	for _, delivery := range []bool{true, false} {
		t.Run(fmt.Sprintf("delivery=%t", delivery), func(t *testing.T) {
			t.Parallel()
			r := newRigWithEnv(t, []string{"FAKE_CLAUDE_INITIALIZE=before-user"}, "--resume", sessionID)
			a, b := r.idleWatch(), r.watch("second")
			b.turnState("second", false)
			inbox := r.dialInbox()
			if delivery {
				inbox.deliver("delivery", "say watched")
			} else {
				r.prompt("prompt", "say watched")
			}
			turn := a.turnState("watch", true)
			late := r.watch("late")
			if second, current := b.turnState("second", true), late.turnState("late", true); second != turn || current != turn {
				t.Fatalf("watches named %s, %s, %s", turn, second, current)
			}
			if strings.Contains(r.recorded(), "say watched") {
				t.Fatal("the test child read the user line before its gate opened")
			}
			r.expect("agent_start", nil)
			r.release("first-user")
			if delivery {
				inbox.deliveryAnswer("delivery", "", "")
				r.expect("agent_end", nil)
			} else {
				r.endPrompt("prompt", false)
			}
			a.turnState("watch", false)
			b.turnState("second", false)
			late.turnState("late", false)
			r.prompt("next", "say next")
			if got := a.turnState("watch", true); got == turn || b.turnState("second", true) != got {
				t.Fatalf("watches did not agree on a new id: %s after %s", got, turn)
			}
			r.expect("agent_start", nil)
			r.endPrompt("next", false)
		})
	}
	t.Run("self-started", func(t *testing.T) {
		t.Parallel()
		r := newRigWithEnv(t, []string{"FAKE_CLAUDE_SELF_STARTED=interrupt-self-started.jsonl"}, "--resume", sessionID)
		a, b := r.idleWatch(), r.watch("second")
		b.turnState("second", false)
		r.release("self-start")
		turn := a.turnState("watch", true)
		if got := b.turnState("second", true); got != turn {
			t.Fatalf("self-started turn %s, second watch got %s", turn, got)
		}
		r.expect("agent_start", nil)
		c := r.requestStop("self", turn)
		r.waitInterrupts(1)
		r.release("stop-result")
		c.stopAnswer("self", "stopped")
		r.expect("message_end", nil)
		r.expect("agent_end", nil)
		a.turnState("watch", false)
		b.turnState("second", false)
	})
	t.Run("a closed watch releases its connection", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, "--resume", sessionID)
		w := r.idleWatch()
		_ = w.conn.Close()
		r.logged("turn watch watch closed")
		r.prompt("next", "say next")
		r.expect("agent_start", nil)
		r.endPrompt("next", false)
	})
	t.Run("an unread watch cannot hold shutdown", func(t *testing.T) {
		t.Parallel()
		clock := &stopClock{}
		r := newRigOn(t, clock, "--resume", sessionID)
		// Fill the socket with one large watch id and verify that the blocked reader does not
		// prevent a turn's edges, or keep its connection open during shutdown.
		w := r.watch(strings.Repeat("w", 1<<20))
		r.logged("turn watch subscribed")
		r.prompt("next", "say next")
		r.expect("agent_start", nil)
		r.endPrompt("next", false)
		clock.raise(Grace + drainTimeout + inboxFlushTimeout + flushTimeout)
		r.stopped()
		if err := w.conn.SetReadDeadline(time.Now().Add(waitBound(t))); err != nil {
			t.Fatal(err)
		}
		select {
		case code := <-r.done:
			r.done <- code
		case <-time.After(waitBound(t)):
			t.Fatal("the unread watch held shutdown")
		}
		if _, err := io.Copy(io.Discard, w.conn); !errors.Is(err, io.EOF) && err != nil {
			t.Fatalf("watch connection did not close: %v", err)
		}
	})
	t.Run("a lagging watch is disconnected during the session", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, "--resume", sessionID)
		w := r.watch(strings.Repeat("w", 1<<20))
		r.logged("turn watch subscribed")
		for range inboxPending/2 + 2 {
			r.prompt("next", "say next")
			r.expect("agent_start", nil)
			r.endPrompt("next", false)
		}
		r.logged("closing a turn watch that stopped reading")
		if err := w.conn.SetReadDeadline(time.Now().Add(waitBound(t))); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, w.conn); err != nil {
			t.Fatalf("lagging watch did not close: %v", err)
		}
	})
}

func TestAnInboxLineOfAnUnknownKindIsRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t, "--resume", sessionID)
	c := r.dialInbox()
	c.writeLine(map[string]string{"id": "other", "kind": "other", "content": "say not a delivery"})
	c.deliveryAnswer("other", "the bridge reads no inbox line of kind other", "")
	if r.state("unchanged") {
		t.Fatal("unknown kind started a turn")
	}
}

// A stop or turns line that lacks what its kind needs is refused naming that line and what it
// lacks, and so is a stop line whose wait leaves the stop no time before its answer, or states
// more than 60 s; the bridge writes no interrupt for any, though the turn it names runs.
func TestAStopOrTurnsLineIsRefusedNamingWhatItLacks(t *testing.T) {
	t.Parallel()
	r := newRig(t, "--resume", sessionID)
	turn := r.beginStopPrompt("wait finish")
	c := r.dialInbox()
	for _, tc := range []struct {
		line    map[string]any
		refusal string
	}{
		{map[string]any{"kind": "stop", "turn": turn}, "an inbox stop line has no id"},
		{map[string]any{"id": "no-turn", "kind": "stop"}, "an inbox stop line has no turn"},
		{map[string]any{"id": "no-wait", "kind": "stop", "turn": turn, "wait_ms": stopAnswerRoom.Milliseconds()},
			"an inbox stop line's wait_ms must be above the 500 ms the bridge keeps for its answer"},
		{map[string]any{"id": "long-wait", "kind": "stop", "turn": turn, "wait_ms": 60_001},
			"an inbox stop line's wait_ms must be 60000 ms at most"},
		{map[string]any{"kind": "turns"}, "an inbox turns line has no id"},
	} {
		c.writeLine(tc.line)
		id, _ := tc.line["id"].(string)
		c.deliveryAnswer(id, tc.refusal, "")
	}
	if !r.state("still-running") {
		t.Fatal("a refused line ended the turn")
	}
	r.release("finish")
	r.endPrompt("prompt", false)
	// Claude Code reads its input in order, so an interrupt written for a refused line is read
	// before the next prompt.
	r.prompt("next", "say next")
	r.expect("agent_start", nil)
	r.endPrompt("next", false)
	r.expectInterrupts(0)
}

func TestTheBridgeStillRefusesClaudeCodesControlRequests(t *testing.T) {
	t.Parallel()
	r := startRig(t, []string{"FAKE_CLAUDE_CONTROL_ON_STOP=1"}, &stopClock{}, "--resume", sessionID)
	turn := r.beginStopPrompt(toolStop)
	c := r.requestStop("stop", turn)
	r.sawInput(`"request_id":"tool-check"`)
	r.release("stop-result")
	c.stopAnswer("stop", "stopped")
	r.endPrompt("prompt", true)
	r.send(shimwire.Raw{Type: "abort", JSON: []byte(`{"type":"abort","id":"shim-abort"}`)})
	r.expect("response", map[string]any{"id": "shim-abort", "command": "abort", "success": false})
	r.expectInterrupts(1)
}

func TestAStopWhenClaudeCodeHasExitedIsAnError(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, &stopClock{}, "--resume", sessionID)
	turn := r.beginStopPrompt(toolStop)
	c := r.requestStop("exited", turn)
	r.waitInterrupts(1)
	// SIGTERM ends the stand-in before it writes a result (the result gate remains closed).
	r.stopped()
	c.deliveryAnswer("exited", "Claude Code has exited", "")
	r.expectInterrupts(1)
}

func TestAResumedSessionHoldsItsFirstLineUntilClaudeCodeAnswersInitialize(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"hold", "error", "timeout", "fresh"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			clock := &stopClock{}
			env, flag := []string{"FAKE_CLAUDE_INITIALIZE=" + mode}, "--resume"
			if mode == "fresh" {
				env, flag = []string{"FAKE_CLAUDE_HOLD_SEED=1"}, "--session-id"
			}
			r := startRig(t, env, clock, flag, sessionID)
			inbox, w := r.dialInbox(), r.idleWatch()
			first := `"subtype":"initialize"`
			if mode == "fresh" {
				first = `"text":"/rename`
			}
			r.sawInput(first)
			var inputs []string
			for _, line := range strings.Split(r.recorded(), "\n") {
				if body, ok := strings.CutPrefix(line, "in "); ok {
					inputs = append(inputs, body)
				}
			}
			if len(inputs) != 1 || !strings.Contains(inputs[0], first) {
				t.Fatalf("first Claude input = %q, want %s only", inputs, first)
			}
			r.send(shimwire.Prompt{ID: "held", DeliveryID: "held-prompt", Message: "held held-prompt"})
			inbox.person("queued", "dispatch-queued", "say after hold")
			r.queued("queued")
			r.requestStop("during-hold", "none").stopAnswer("during-hold", "nothing")
			if r.state("startup") || strings.Contains(r.recorded(), "held held-prompt") || strings.Contains(r.recorded(), "say after hold") {
				t.Fatal("a turn ran during startup")
			}
			switch mode {
			case "fresh":
				r.release("seed")
			case "timeout":
				clock.raise(30*time.Second - time.Nanosecond)
				if r.state("before-timeout") {
					t.Fatal("initialize hold ended early")
				}
				clock.raise(30 * time.Second)
				r.logged("no response to initialize within 30s")
			default:
				r.release("initialize")
			}
			w.turnState("watch", true)
			r.expect("response", map[string]any{"id": "held", "success": true})
			r.expect("agent_start", nil)
			r.sawInput("held held-prompt")
			if strings.Contains(r.recorded(), "say after hold") {
				t.Fatal("the delivery overtook the held prompt")
			}
			r.release("held-prompt")
			inbox.deliveryAnswer("queued", "", "")
			r.endPrompt("held", false)
			w.turnState("watch", false)
			r.expectInterrupts(0)
			if mode == "fresh" && strings.Contains(r.recorded(), `"subtype":"initialize"`) {
				t.Fatal("a fresh session sent initialize")
			}
		})
	}
	t.Run("first delivery stopped before the prompt check", func(t *testing.T) {
		t.Parallel()
		r := startRig(t, []string{"FAKE_CLAUDE_INITIALIZE=hold"}, &stopClock{}, "--resume", sessionID)
		w, inbox := r.idleWatch(), r.dialInbox()
		inbox.person("first", "dispatch-first", "stoppable resume-initialize.jsonl")
		r.logged("Envoy delivery first waits")
		r.release("initialize")
		turn := w.turnState("watch", true)
		// The frame is written before the stop, so its step, not its handover's record, is
		// what the stop meets.
		r.sawInput("stoppable resume-initialize.jsonl")
		c := r.requestStop("first-stop", turn)
		r.waitInterrupts(2)
		r.release("stop-result")
		c.stopAnswer("first-stop", "stopped", "dispatch-first")
		inbox.deliveryAnswer("first", "withdrawn by a stop of turn "+turn, "withdrawn")
	})
}

// heldHandoverStore is a store that, where hold is set, takes no append of a handover record until
// release is closed, as a store that stops answering does.
type heldHandoverStore struct {
	journalStore
	hold             bool
	once             sync.Once
	entered, release chan struct{}
}

func (s *heldHandoverStore) Append(ctx context.Context, data []byte) error {
	if s.hold && bytes.Contains(data, []byte(`"kind":"handover"`)) {
		s.once.Do(func() { close(s.entered) })
		select {
		case <-s.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s.journalStore.Append(ctx, data)
}

// A stop that comes while a Send's handover record is being made durable, before the Send is
// written, withdraws the Send. The record may reach the journal's local file all the same, and a
// restart would then hand the Send over from it, so the stop names the Send only once its
// withdrawal is durable: within its bound, while the journal records nothing,
// the stop is answered stopped naming none, and the Send is answered withdrawn once the journal
// holds the withdrawal. No interrupt reaches Claude Code, which has nothing of the turn, and the
// Send is never written: not once its record is durable or fails, and not after a restart, from
// the withdrawal the journal then holds. The record waits for its local sync, for a store that
// does not answer, or for a store that refuses it. A bridge that names the Send at once fails here.
func TestAStopWhileASendsRecordWaitsWithdrawsTheSend(t *testing.T) {
	for _, hold := range []string{"local sync", "store", "store refusal"} {
		t.Run(hold, func(t *testing.T) {
			files, clock := &journalFiles{}, &stopClock{}
			sink := &heldHandoverStore{hold: hold == "store", entered: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(sink.release) })
			t.Cleanup(release)
			files.holdSyncs(t)
			r := startRigWith(t, readAhead, clock, func(cfg *Config) {
				cfg.journalFile, cfg.JournalSink = files.open, sink
			}, "-p", "--resume", sessionID)
			t.Cleanup(func() {
				release()
				storeRecordsAgain(files, &sink.journalStore, clock)
				clock.raise(time.Hour)
			})
			journalStarts(t, files)
			w, inbox := r.idleWatch(), r.dialInbox()
			send := marked("send", dispatchUUID, "say must not run")
			inbox.writeLine(send)
			handover := heldSync(t, files, "the Send's handover sync")
			switch hold {
			case "store":
				handover.free()
				testwait.Receive(t, "the store to hold the Send's handover", sink.entered)
			case "store refusal":
				sink.refuse(errors.New("the store stopped"))
			}
			turn := w.turnState("watch", true)
			r.expect("agent_start", nil)
			stop := r.requestStop("stop", turn)
			r.stopAnsweredOrBound(clock, "stop")
			stop.stopAnswer("stop", "stopped")
			inbox.noAnswer()
			r.expect("agent_end", nil)
			w.turnState("watch", false)
			r.expectInterrupts(0)
			release()
			freeHeldSyncs(files)
			if hold == "store refusal" {
				r.logged("the journal cannot record")
				storeRecordsAgain(files, &sink.journalStore, clock)
			}
			r.waitFor("the journal to hold the withdrawal", func() bool { return len(r.journalOf(JournalWithdrawn)) == 1 })
			withdrawn := "withdrawn by a stop of turn " + turn
			inbox.deliveryAnswer("send", withdrawn, "withdrawn")
			inbox.noAnswer()
			r.quiet()
			r.expectInterrupts(0)
			if n := r.writes(dispatchUUID); n != 0 || strings.Contains(r.recorded(), "must not run") {
				t.Fatalf("Claude Code read the withdrawn Send %d times:\n%s", n, r.recorded())
			}
			again := r.restarted()
			sent := again.dialInbox()
			sent.writeLine(send)
			sent.deliveryAnswer("send", withdrawn, "withdrawn")
			again.quiet()
			if n := again.writes(dispatchUUID); n != 0 || strings.Contains(again.recorded(), "must not run") {
				t.Fatalf("after the restart Claude Code read the withdrawn Send %d times:\n%s", n, again.recorded())
			}
		})
	}
}

// A stop meets a Send whose handover record is in the journal's file while the
// store refuses it. The journal then writes nothing more until the store confirms that batch, so
// the withdrawal is in neither the file nor the store, and a restart while the store is down finds
// the Send's handover with no withdrawal. The stop therefore names the Send nowhere before the
// withdrawal is durable; once the store returns, a Send the stop did name would have run after the
// restart. A bridge that names the Send at once fails here.
func TestASendAStopNamedNeverRunsAfterARestartWhileTheStoreIsDown(t *testing.T) {
	files, clock := &journalFiles{}, &stopClock{}
	sink := &heldHandoverStore{entered: make(chan struct{}), release: make(chan struct{})}
	files.holdSyncs(t)
	r := startRigWith(t, readAhead, clock, func(cfg *Config) {
		cfg.journalFile, cfg.JournalSink = files.open, sink
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { storeRecordsAgain(files, &sink.journalStore, clock) })
	journalStarts(t, files)
	w, inbox := r.idleWatch(), r.dialInbox()
	send := marked("send", dispatchUUID, "say must not run")
	inbox.writeLine(send)
	heldSync(t, files, "the Send's handover sync")
	sink.refuse(errors.New("the store is down"))
	turn := w.turnState("watch", true)
	r.expect("agent_start", nil)
	stop := r.requestStop("stop", turn)
	r.stopAnsweredOrBound(clock, "stop")
	answer, answered := stop.answerWithin(time.Second)
	named := answered && slices.Contains(answer.Withdrawn, "dispatch-send")
	r.expect("agent_end", nil)
	freeHeldSyncs(files)
	r.logged("the journal cannot record")
	clock.raise(Grace + drainTimeout + inboxFlushTimeout + flushTimeout)
	r.end()
	data, err := os.ReadFile(claudelaunch.JournalPath(filepath.Dir(r.record), sessionID))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(dispatchUUID)) || bytes.Contains(data, []byte(`"kind":"withdrawn"`)) {
		t.Fatalf("the journal's file does not hold the Send's handover alone:\n%s", data)
	}
	againFiles, againClock := &journalFiles{}, &stopClock{}
	again := r.restartFrom(data, againClock, func(cfg *Config) {
		cfg.journalFile, cfg.JournalSink = againFiles.open, sink
	})
	t.Cleanup(func() { freeHeldSyncs(againFiles) })
	offer := again.dialInbox()
	offer.writeLine(send)
	storeRecordsAgain(againFiles, &sink.journalStore, againClock)
	ran := testwait.Holds(2*time.Second, 5*time.Millisecond, func() bool { return again.writes(dispatchUUID) != 0 })
	if named && ran {
		t.Fatalf("the stop named the Send withdrawn, and after a restart while the store was down it ran:\n%s", claudeRead(again.recorded()))
	}
	if !answered || answer.Outcome != "stopped" || named {
		t.Fatalf("the stop answered %v (%+v), want stopped naming no Send while its withdrawal was not durable", answered, answer)
	}
}

// A person's Send that comes while the journal cannot record is refused frame_unrecorded, unkept,
// each time the plugin offers it, and the plugin goes on offering it. A stop then withdraws it as
// it withdraws a Send it holds queued: the stop's answer names it, the journal records the
// withdrawal once it records again, and each later offer of it is answered withdrawn and never
// written, before a restart and after one. So does a relay's notice of it that the bridge holds
// queued, which a relay that gave the frame up after its third refusal sends: the stop withdraws
// it too, and Claude Code never reads it.
func TestAStopWithdrawsASendRefusedUnrecorded(t *testing.T) {
	for _, notice := range []bool{false, true} {
		t.Run(map[bool]string{false: "offered again", true: "with the relay's notice queued"}[notice], func(t *testing.T) {
			files, clock := &journalFiles{}, &stopClock{}
			files.holdSyncs(t)
			r := journalRig(t, files, clock, readAhead, nil, "-p", "--resume", sessionID)
			opening := heldSync(t, files, "the journal's open")
			files.mu.Lock()
			files.failSync, files.hold = errors.New("the store stopped"), false
			files.mu.Unlock()
			opening.free()
			r.logged("the journal cannot be opened")
			turn := r.beginStopPrompt(toolStop)
			inbox := r.dialInbox()
			send, _ := guardedSend(t, "send", "dispatch-send", 1, "say must not run")
			for range 3 {
				inbox.writeLine(send)
				inbox.refusedAs("send", codeFrameUnrecorded)
			}
			noticeLine := map[string]any{"id": releasedNoticeID, "uuid": releasedNoticeID, "take_receipts": true,
				"content": releasedNotice("send", "say must not run", "this frame was not handed over")}
			if notice {
				relay := r.dialInbox()
				relay.writeLine(noticeLine)
				relay.refusedAs(releasedNoticeID, codeFrameUnrecorded)
			}
			stop := r.requestStop("stop", turn)
			r.waitInterrupts(1)
			r.release("stop-result")
			stop.stopAnswer("stop", "stopped", "dispatch-send")
			r.endPrompt("prompt", true)
			clock.raise(rereadDelay)
			r.waitFor("the journal to hold the withdrawal", func() bool { return len(r.journalOf(JournalWithdrawn)) > 0 })
			withdrawn := "withdrawn by a stop of turn " + turn
			inbox.writeLine(send)
			inbox.deliveryAnswer("send", withdrawn, "withdrawn")
			if testwait.Holds(time.Second, 5*time.Millisecond, func() bool { return strings.Contains(claudeRead(r.recorded()), "must not run") }) {
				t.Fatalf("Claude Code read the withdrawn Send or its notice once the journal recorded again:\n%s", claudeRead(r.recorded()))
			}
			again := r.restarted()
			sent := again.dialInbox()
			sent.writeLine(send)
			sent.deliveryAnswer("send", withdrawn, "withdrawn")
			if notice {
				sent.writeLine(noticeLine)
				sent.deliveryAnswer(releasedNoticeID, withdrawn, "withdrawn")
			}
			again.quiet()
			if read := claudeRead(again.recorded()); strings.Contains(read, "must not run") {
				t.Fatalf("after the restart Claude Code read the withdrawn Send or its notice:\n%s", read)
			}
		})
	}
}

// crashed ends r as a crash does, with the held syncs in cut cut short: its journal keeps only what a
// sync completed for (journalFiles.restore), and the next bridge of the session starts from that,
// on clock, with configure, where set, changing its Config.
func (r *rig) crashed(files *journalFiles, clock Clock, configure func(*Config), cut ...journalHeld) *rig {
	r.t.Helper()
	files.restore(r.t)
	data, err := os.ReadFile(claudelaunch.JournalPath(filepath.Dir(r.record), sessionID))
	if err != nil {
		r.t.Fatal(err)
	}
	for _, h := range cut {
		h.free()
	}
	return r.restartFrom(data, clock, configure)
}

// restartFrom ends r and starts the next bridge of the session on clock from data, the journal's
// local file as the crash left it, with configure, where set, changing that bridge's Config.
func (r *rig) restartFrom(data []byte, clock Clock, configure func(*Config)) *rig {
	r.t.Helper()
	r.end()
	return startRigWith(r.t, readAhead, clock, func(cfg *Config) {
		path := claudelaunch.JournalPath(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), sessionID)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			r.t.Fatal(err)
		}
		if configure != nil {
			configure(cfg)
		}
	}, "-p", "--resume", sessionID)
}

// stoppedLegacySend runs a bridge on clock whose journal's syncs files holds, has claude-envoy
// 7.3.0's line of a person's Send F wait behind a turn, and presses a stop that withdraws it, with
// configure, where set, changing the bridge's Config. It answers the rig, the stop's connection,
// F's connection, the held sync of F's withdrawn record, which the stop's result queued, and the
// reason a withdrawal by that stop gives.
func stoppedLegacySend(t *testing.T, files *journalFiles, clock *stopClock, configure func(*Config)) (*rig, *inboxClient, *inboxClient, journalHeld, string) {
	t.Helper()
	files.holdSyncs(t)
	r := startRigWith(t, readAhead, clock, func(cfg *Config) {
		cfg.journalFile = files.open
		if configure != nil {
			configure(cfg)
		}
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	journalStarts(t, files)
	turn := r.beginStopPrompt(toolStop)
	chain := r.dialInbox()
	chain.writeLine(releasedSendLine(releasedCardMessage, "say the stopped Send"))
	r.logged("Envoy delivery " + releasedCardMessage + " waits for the next step")
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.release("stop-result")
	return r, stop, chain, heldSyncOf(t, r, files, JournalWithdrawn, releasedCardMessage), "withdrawn by a stop of turn " + turn
}

// claude-envoy 7.3.0 keeps no withdrawal record of its own, so a stop withdraws its line of a
// person's Send F only once the journal holds F's withdrawal durable. Until then the stop gives no
// answer and F's line none: a crash between the stop's decision and the record's sync leaves F
// neither refused nor withdrawn, the stop names it nowhere, and after the restart F's card, which
// that client sends once its line's connection is gone, reaches Claude Code once. Refused before
// the sync, F would be claimed withdrawn by the stop and still run.
func TestALegacySendIsWithdrawnOnlyOnceItsRecordIsDurable(t *testing.T) {
	files := &journalFiles{}
	r, stop, chain, withdrawal, _ := stoppedLegacySend(t, files, &stopClock{}, nil)
	named, stopped := stop.answerWithin(500 * time.Millisecond)
	refused, answered := chain.answerWithin(100 * time.Millisecond)
	again := r.crashed(files, nil, nil, withdrawal)
	cards := again.dialInbox()
	content := releasedCard(releasedCardEvent, releasedCardMessage, "say the stopped Send")
	cards.writeLine(releasedCardLine(releasedCardEvent, content))
	again.stepEnds()
	if got := cards.answer(); got != (InboxAnswer{ID: releasedCardEvent, OK: true}) {
		t.Fatalf("after the restart F's card got %+v, want taken", got)
	}
	again.quiet()
	ran := again.writes(heldTag(releasedCardEvent))
	claimed := stopped && slices.Contains(named.Withdrawn, releasedCardMessage)
	if claimed || answered || ran != 1 {
		t.Fatalf("before F's withdrawn record was durable the stop answered %v (%+v) and F's line %v (%+v); after the crash Claude Code read F's card %d times, want no answer to either and the card once:\n%s",
			stopped, named, answered, refused, ran, claudeRead(again.recorded()))
	}
}

// A crash after F's withdrawn record is durable: the stop named F and F's line was answered
// withdrawn only once the record's sync completed, and after the restart neither F's own line nor
// its card reaches Claude Code.
func TestALegacySendWithdrawnDurablyIsNeverHandedOverAfterACrash(t *testing.T) {
	files := &journalFiles{}
	r, stop, chain, withdrawal, reason := stoppedLegacySend(t, files, &stopClock{}, nil)
	stop.noAnswer()
	chain.noAnswer()
	files.mu.Lock()
	files.hold = false
	files.mu.Unlock()
	withdrawal.free()
	stop.stopAnswer("stop", "stopped", releasedCardMessage)
	chain.deliveryAnswer(releasedCardMessage, reason, "withdrawn")
	again := r.crashed(files, nil, nil)
	inbox := again.dialInbox()
	inbox.writeLine(releasedSendLine(releasedCardMessage, "say the stopped Send"))
	inbox.deliveryAnswer(releasedCardMessage, reason, "withdrawn")
	inbox.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say the stopped Send")))
	inbox.deliveryAnswer(releasedCardEvent, reason, "withdrawn")
	again.quiet()
	if read := claudeRead(again.recorded()); strings.Contains(read, "the stopped Send") {
		t.Fatalf("after the crash Claude Code read the withdrawn Send or its card:\n%s", read)
	}
}

// F's withdrawn record not durable within the stop's bound: the stop is answered at its bound,
// stopped and naming nothing, and F's line has no answer. F stays owned, and is never put back in
// the queue: whether the record's sync completes late, or fails once and the journal
// records it again, the journal then holds F withdrawn, so F is withdrawn, though the stop's
// answer did not name it, and never reaches Claude Code: claude-envoy 7.3.0 reports a withdrawal
// its stop's answer did not name to Dispatch itself.
func TestALegacySendWhoseRecordMissesTheStopsBoundIsNotNamed(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(map[bool]string{false: "the sync fails once", true: "the sync completes late"}[late], func(t *testing.T) {
			files, clock := &journalFiles{}, &stopClock{}
			r, stop, chain, withdrawal, reason := stoppedLegacySend(t, files, clock, nil)
			clock.raise(stopBound)
			stop.stopAnswer("stop", "stopped")
			r.endPrompt("prompt", true)
			chain.noAnswer()
			files.mu.Lock()
			files.hold = false
			if !late {
				files.failSync = errors.New("the disk refused the sync")
			}
			files.mu.Unlock()
			withdrawal.free()
			if !late {
				r.logged("the journal cannot record")
				chain.noAnswer()
				clock.raise(stopBound + rereadDelay)
			}
			chain.deliveryAnswer(releasedCardMessage, reason, "withdrawn")
			r.quiet()
			if n := r.writes(releasedCardMessage); n != 0 {
				t.Fatalf("Claude Code read F %d times, which the journal holds withdrawn:\n%s", n, claudeRead(r.recorded()))
			}
		})
	}
}

// mirrorDispatch is a stand-in Dispatch for the bridge's session holding one attempt of Send F,
// claude-envoy 7.3.0's line releasedCardMessage, accepted with the fields fields holds; it refuses
// a read while refusals is above zero, counting it down. A reply posted to F's attempt fails the
// attempt with the reply's error, as Dispatch's reply route does, and is kept in replies, and so is
// the time on clock at which it came; every other report is taken.
type mirrorDispatch struct {
	*httptest.Server
	fields    atomic.Pointer[string]
	refusals  atomic.Int32
	replies   chan heldWire
	repliedAt chan time.Duration
}

func newMirrorDispatch(t *testing.T, clock *stopClock) *mirrorDispatch {
	t.Helper()
	m := &mirrorDispatch{replies: make(chan heldWire, 8), repliedAt: make(chan time.Duration, 8)}
	open := `"state":"sent"`
	m.fields.Store(&open)
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		switch {
		case req.Method == http.MethodPost && req.URL.Path == "/api/v1/messages/"+releasedCardMessage+"/reply":
			var reply struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal(body, &reply)
			failed := fmt.Sprintf(`"state":"failed","error":%q`, reply.Error)
			m.fields.Store(&failed)
			clock.mu.Lock()
			m.repliedAt <- clock.now
			clock.mu.Unlock()
			m.replies <- heldWire{req.Method, req.URL.EscapedPath(), req.URL.RawQuery, string(body)}
			_, _ = io.WriteString(w, `{"attempt":1,"state":"failed"}`)
		case req.Method == http.MethodPost:
			w.WriteHeader(http.StatusNoContent)
		case req.URL.Path != "/api/v2/messages/"+releasedCardMessage || req.URL.Query().Get("session") != sessionID:
			t.Errorf("the bridge read %s, want the record of message %s for session %s", req.URL, releasedCardMessage, sessionID)
			http.Error(w, `{"code":"NOT_FOUND"}`, http.StatusNotFound)
		case m.refusals.Add(-1) >= 0:
			http.Error(w, `{"code":"UNAVAILABLE"}`, http.StatusServiceUnavailable)
		default:
			_, _ = fmt.Fprintf(w, `{"id":%q,"deliveries":[{"attempt":1,"session_id":%q,"envelope_id":%q,"accepted_at":"2026-12-14T07:47:18Z","accepted_as":"user_turn",%s}],"replies":[]}`,
				releasedCardMessage, sessionID, releasedCardEvent, *m.fields.Load())
		}
	}))
	t.Cleanup(m.Close)
	return m
}

// reporting has a bridge report to m's Dispatch on clock.
func (m *mirrorDispatch) reporting(clock *stopClock) func(*Config) {
	return func(cfg *Config) {
		cfg.Held = NewHeldReporter(HeldReporterConfig{DispatchURL: m.URL, SessionID: sessionID, HTTP: m.Client(), Clock: clock})
	}
}

// A crash after F's withdrawn record is durable and before Dispatch hears of the withdrawal: the
// stop's answer and F's withdrawn answer reached claude-envoy 7.3.0, which died before passing
// either on, so Dispatch shows F accepted, neither withdrawn nor refused. The bridge that opens the
// journal next never hands F over, and posts 7.3.0's reply for a Send the bridge withdrew to F's
// attempt through Dispatch's reply route, once: at once where Dispatch can be read, and at the
// read that follows a refused one, rereadDelay later on the bridge's clock. A later open posts
// nothing, since Dispatch shows F failed with that reply.
func TestALegacySendWithdrawnBeforeDispatchHeardIsRepliedOnOpen(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(map[bool]string{false: "Dispatch reads", true: "Dispatch refuses the first read"}[refused], func(t *testing.T) {
			files := &journalFiles{}
			r, stop, chain, withdrawal, reason := stoppedLegacySend(t, files, &stopClock{}, nil)
			files.mu.Lock()
			files.hold = false
			files.mu.Unlock()
			withdrawal.free()
			stop.stopAnswer("stop", "stopped", releasedCardMessage)
			chain.deliveryAnswer(releasedCardMessage, reason, "withdrawn")
			clock := &stopClock{}
			dispatch := newMirrorDispatch(t, clock)
			if refused {
				dispatch.refusals.Store(1)
			}
			again := r.crashed(files, clock, dispatch.reporting(clock))
			inbox := again.dialInbox()
			inbox.writeLine(releasedSendLine(releasedCardMessage, "say the stopped Send"))
			inbox.deliveryAnswer(releasedCardMessage, reason, "withdrawn")
			inbox.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say the stopped Send")))
			inbox.deliveryAnswer(releasedCardEvent, reason, "withdrawn")
			want := time.Duration(0)
			if refused {
				again.logged("could not post the withdrawal of Dispatch message " + releasedCardMessage)
				want = rereadDelay
				clock.raise(want)
			}
			var reply heldWire
			select {
			case reply = <-dispatch.replies:
			case <-time.After(5 * time.Second):
				t.Fatalf("Dispatch never got the reply that the bridge withdrew F; the bridge logged:\n%s", again.log)
			}
			if at := <-dispatch.repliedAt; at != want || at > unreadBound {
				t.Fatalf("the reply came at %v on the bridge's clock, want %v, within %v", at, want, unreadBound)
			}
			requireHeldBody(t, reply, fmt.Sprintf(`{"actor":{"id":%q,"kind":"session"},"attempt":1,"error":%q}`, sessionID,
				"Claude Code did not run this message: the Legion bridge withdrew it ("+reason+"). Send it again to run it."))
			again.quiet()
			if read := claudeRead(again.recorded()); strings.Contains(read, "the stopped Send") {
				t.Fatalf("after the crash Claude Code read the withdrawn Send or its card:\n%s", read)
			}
			later := again.crashed(&journalFiles{}, clock, dispatch.reporting(clock))
			later.logged("Dispatch's record of Dispatch message " + releasedCardMessage + " shows")
			later.quiet()
			if len(dispatch.replies) != 0 {
				t.Fatalf("a later open posted the reply again: %+v", <-dispatch.replies)
			}
		})
	}
}

// F's withdrawn record syncs only after the stop's bound answered the stop without F: the journal
// holds F withdrawn, so the bridge answers F's line withdrawn then, and has Dispatch hear of it as
// it does at an open (replyWithdrawals), never relying on claude-envoy 7.3.0 to post its own reply.
// Where Dispatch still shows F accepted, which its card shows as delivered, the bridge posts 7.3.0's
// reply for a Send it withdrew to F's attempt once, within the recovery bound on the bridge's
// clock, and Dispatch then shows F failed with that reply. Where Dispatch shows that reply already,
// as after 7.3.0's own post, the bridge reads it and posts nothing.
func TestALegacySendWithdrawnAfterTheStopsBoundIsRepliedToDispatch(t *testing.T) {
	for _, posted := range []bool{false, true} {
		t.Run(map[bool]string{false: "Dispatch shows F accepted", true: "Dispatch shows the reply already"}[posted], func(t *testing.T) {
			files, clock := &journalFiles{}, &stopClock{}
			dispatch := newMirrorDispatch(t, clock)
			r, stop, chain, withdrawal, reason := stoppedLegacySend(t, files, clock, dispatch.reporting(clock))
			clock.raise(stopBound)
			stop.stopAnswer("stop", "stopped")
			r.endPrompt("prompt", true)
			chain.noAnswer()
			refusal := withdrawalReply(reason)
			if posted {
				failed := fmt.Sprintf(`"state":"failed","error":%q`, refusal)
				dispatch.fields.Store(&failed)
			}
			files.mu.Lock()
			files.hold = false
			files.mu.Unlock()
			withdrawal.free()
			if posted {
				chain.deliveryAnswer(releasedCardMessage, reason, "withdrawn")
				r.logged("Dispatch's record of Dispatch message " + releasedCardMessage + " shows")
				r.quiet()
				if len(dispatch.replies) != 0 {
					t.Fatalf("the bridge posted a reply Dispatch shows already: %+v", <-dispatch.replies)
				}
				return
			}
			var reply heldWire
			select {
			case reply = <-dispatch.replies:
			case <-time.After(5 * time.Second):
				t.Fatalf("Dispatch never got the reply that the bridge withdrew F, and shows F {%s}; the bridge logged:\n%s", *dispatch.fields.Load(), r.log)
			}
			at := <-dispatch.repliedAt
			t.Logf("the reply of F's late withdrawal reached Dispatch at %v on the bridge's clock, the stop's bound", at)
			if at > unreadBound {
				t.Fatalf("the reply came at %v on the bridge's clock, past %v", at, unreadBound)
			}
			requireHeldBody(t, reply, fmt.Sprintf(`{"actor":{"id":%q,"kind":"session"},"attempt":1,"error":%q}`, sessionID, refusal))
			if fields, want := *dispatch.fields.Load(), fmt.Sprintf(`"state":"failed","error":%q`, refusal); fields != want {
				t.Fatalf("Dispatch shows F {%s}, want {%s}", fields, want)
			}
			chain.deliveryAnswer(releasedCardMessage, reason, "withdrawn")
			r.quiet()
			if len(dispatch.replies) != 0 {
				t.Fatalf("the bridge posted the reply twice: %+v", <-dispatch.replies)
			}
			if n := r.writes(releasedCardMessage); n != 0 {
				t.Fatalf("Claude Code read F %d times, which the journal holds withdrawn", n)
			}
		})
	}
}

// The current plugin keeps a withdrawal record of its own, so its line keeps the path it has: the
// stop names it, and the line is answered withdrawn, while the journal's sync of the record is
// still held.
func TestAMarkedSendIsWithdrawnBeforeItsRecordIsDurable(t *testing.T) {
	files := &journalFiles{}
	files.holdSyncs(t)
	r := journalRig(t, files, &stopClock{}, readAhead, nil, "-p", "--resume", sessionID)
	journalStarts(t, files)
	turn := r.beginStopPrompt(toolStop)
	inbox := r.dialInbox()
	send, _ := guardedSend(t, "send", "dispatch-send", 1, "say must not run")
	inbox.writeLine(send)
	r.logged("Envoy delivery send waits for the next step")
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.release("stop-result")
	withdrawal := heldSyncOf(t, r, files, JournalWithdrawn, send["uuid"].(string))
	stop.stopAnswer("stop", "stopped", "dispatch-send")
	inbox.deliveryAnswer("send", "withdrawn by a stop of turn "+turn, "withdrawn")
	withdrawal.free()
}
