package claudebridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The frames of the stop-and-cancel rows: E starts the bridge's turn, F is handed over as its next
// step, G waits in the bridge's queue at the stop, and N comes after it; H is a third Send where a
// row needs one. No two share the prefix that makes UUIDs attempts of one message (heldAttemptOf).
const (
	cancelE = "1e1e1e1e-1e1e-4e1e-8e1e-1e1e1e1e1e1e"
	cancelF = "2f2f2f2f-2f2f-4f2f-8f2f-2f2f2f2f2f2f"
	cancelG = "3a3a3a3a-3a3a-4a3a-8a3a-3a3a3a3a3a3a"
	cancelN = "4b4b4b4b-4b4b-4b4b-8b4b-4b4b4b4b4b4b"
	cancelH = "7d7d7d7d-7d7d-4d7d-8d7d-7d7d7d7d7d7d"
)

// playCancelScript plays a turn as playScript does, with seven steps more about msg, the frame it
// read: cancel:<true|false|hold> reads the next input, which must be a cancel_async_message naming
// msg's UUID, and answers it as Claude Code 2.1.310 and 2.1.311 do, true with that frame's
// cancelled state written first (none under noLifecycle, as a Claude Code that reports no lifecycle
// state writes none), false alone, or holds it unanswered; answercancel answers the
// cancel held so, true; aborted[:self] writes the result of a turn an interrupt aborted, which
// lists no input, or msg's alone; burst:<n> writes one assistant line of n tool calls, for which
// the bridge queues n frames for the shim at once;
// splitresult:<gate> writes the result result:self:1 writes in two writes, as Claude Code's line
// reaches a pipe the bridge has stopped reading: its first half, recording "half a result", and the
// rest with its newline once the test releases gate; once[:<steps>] plays the rest of the script
// the first time Claude Code reads msg's message, steps, ";" between them, the second time where it
// names any, and a plain turn of msg each later time, as a frame the bridge hands over again under
// a row id of its own runs; and again:<steps> plays the rest of the script the first time and steps
// each later time. Three steps more are about other frames, which Claude Code reads while msg's
// script holds it: readline:<uuid> reads the next input, which must be the user line of uuid, and
// writes nothing of it; cancels:<uuid>=<true|false>[+<uuid>=<true|false>...] reads one
// cancel_async_message naming each uuid, in whichever order they come, and answers each as cancel:
// does; and dropped:<uuid> writes the cancelled state of uuid, as Claude Code drops at its dispatch
// a line whose cancel it answered false.
func playCancelScript(spec string, msg fakeClaudeInput, emit func(any), released func(string), read func() (fakeClaudeInput, error)) bool {
	held := ""
	dropped := func(uuid string) {
		if os.Getenv("FAKE_CLAUDE_NO_LIFECYCLE") == "" {
			emit(map[string]any{"type": "command_lifecycle", "command_uuid": uuid, "state": "cancelled"})
		}
	}
	answer := func(id, uuid string, cancelled bool) {
		if cancelled {
			dropped(uuid)
		}
		emit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": id,
			"response": map[string]any{"cancelled": cancelled}}})
	}
	for _, step := range strings.Split(spec, ",") {
		name, arg, _ := strings.Cut(step, ":")
		switch name {
		case "once":
			played := fmt.Sprintf("played %x", sha256.Sum256(msg.Message))
			raw, err := os.ReadFile(os.Getenv("FAKE_CLAUDE_RECORD"))
			if err != nil {
				return false
			}
			switch reads := strings.Count(string(raw), played); {
			case reads == 0:
				if fakeRecord(played) != nil {
					return false
				}
			case reads == 1 && arg != "":
				if fakeRecord(played) != nil {
					return false
				}
				return playCancelScript(strings.ReplaceAll(arg, ";", ","), msg, emit, released, read)
			default:
				return playScript("queued,started,init:self,echo,assistant,result:self:1,completed", msg, emit, released, read)
			}
		case "again":
			played := fmt.Sprintf("played %x", sha256.Sum256(msg.Message))
			raw, err := os.ReadFile(os.Getenv("FAKE_CLAUDE_RECORD"))
			if err != nil || fakeRecord(played) != nil {
				return false
			}
			if strings.Contains(string(raw), played) {
				return playCancelScript(strings.ReplaceAll(arg, ";", ","), msg, emit, released, read)
			}
		case "cancel":
			input, err := read()
			if err != nil || input.Type != "control_request" || input.Request.Subtype != "cancel_async_message" || input.Request.MessageUUID != msg.UUID {
				_ = fakeRecord(fmt.Sprintf("expected a cancel_async_message of %s, read %+v (%v)", msg.UUID, input, err))
				return false
			}
			switch arg {
			case "hold":
				held = input.RequestID
			case "true", "false":
				answer(input.RequestID, msg.UUID, arg == "true")
			default:
				return false
			}
		case "answercancel":
			answer(held, msg.UUID, true)
		case "readline":
			input, err := read()
			if err != nil || input.Type != "user" || input.UUID != arg {
				_ = fakeRecord(fmt.Sprintf("expected the user line of %s, read %+v (%v)", arg, input, err))
				return false
			}
		case "cancels":
			want := make(map[string]bool)
			for _, pair := range strings.Split(arg, "+") {
				uuid, word, ok := strings.Cut(pair, "=")
				if !ok || word != "true" && word != "false" {
					return false
				}
				want[uuid] = word == "true"
			}
			for len(want) > 0 {
				input, err := read()
				cancelled, named := want[input.Request.MessageUUID]
				if err != nil || input.Type != "control_request" || input.Request.Subtype != "cancel_async_message" || !named {
					_ = fakeRecord(fmt.Sprintf("expected a cancel_async_message of one of %s, read %+v (%v)", arg, input, err))
					return false
				}
				delete(want, input.Request.MessageUUID)
				answer(input.RequestID, input.Request.MessageUUID, cancelled)
			}
		case "dropped":
			dropped(arg)
		case "aborted":
			line := map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true,
				"terminal_reason": "aborted_streaming", "num_turns": 2}
			if arg == "self" {
				line["user_message_uuids"] = []string{msg.UUID}
			}
			emit(line)
		case "burst":
			n, err := strconv.Atoi(arg)
			if err != nil {
				return false
			}
			blocks := make([]map[string]any, n)
			for i := range blocks {
				blocks[i] = map[string]any{"type": "tool_use", "name": "Bash"}
			}
			emit(map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": blocks}})
		case "splitresult":
			line, err := json.Marshal(map[string]any{"type": "result", "subtype": "success", "is_error": false, "num_turns": 1,
				"user_message_uuids": []string{msg.UUID}})
			if err != nil {
				return false
			}
			if _, err := os.Stdout.Write(line[:len(line)/2]); err != nil || fakeRecord("half a result") != nil {
				return false
			}
			released(arg)
			if _, err := os.Stdout.Write(append(line[len(line)/2:], '\n')); err != nil {
				return false
			}
		default:
			if !playScript(step, msg, emit, released, read) {
				return false
			}
		}
	}
	return true
}

// cancelRig runs a bridge over the fake Claude Code on clock, with configure, where set, changing
// its Config.
func cancelRig(t *testing.T, clock Clock, configure func(*Config)) *rig {
	t.Helper()
	return startRigWith(t, readAhead, clock, configure, "-p", "--resume", sessionID)
}

// queueBehindOwnTurn starts the bridge's turn with E and has f handed over as that turn's next
// step; f's script tells what Claude Code does with it, and has a line:F-queued step. f is handed
// over only once the bridge has read E's result, the turn's last line, and recorded E's output
// (handedAfterTurnRecorded). It answers the turns watch, the bridge's turn, and f's connection
// once the bridge has read up to that step.
func queueBehindOwnTurn(t *testing.T, r *rig, f map[string]any) (*inboxClient, string, *inboxClient) {
	t.Helper()
	w := r.idleWatch()
	e := r.dialInbox()
	e.writeLine(marked("e", cancelE, "script queued,started,init,echo,assistant,gate:e-result,result:self:1,completed"))
	turn := w.turnState("watch", true)
	fc := r.dialInbox()
	fc.writeLine(f)
	r.logged(fmt.Sprintf("Envoy delivery %s waits for the next step", f["id"]))
	r.release("e-result")
	r.takenOnceSynced(e, "e")
	r.logged(notJSONLogged("F-queued"))
	fUUID, _ := f["uuid"].(string)
	handedAfterTurnRecorded(t, r, cancelE, fUUID)
	return w, turn, fc
}

// handedAfterTurnRecorded fails t unless the bridge handed f over after it read and recorded the
// running turn's last line: where the journal holds f's handover, an output record of E precedes
// it, so no output of that turn the bridge reads later is left to name f.
func handedAfterTurnRecorded(t *testing.T, r *rig, eUUID, fUUID string) {
	t.Helper()
	journal := r.journal()
	handover := slices.IndexFunc(journal, func(record JournalRecord) bool {
		return record.Kind == JournalHandover && record.UUID == fUUID
	})
	if handover < 0 {
		return
	}
	eOutput := slices.IndexFunc(journal, func(record JournalRecord) bool {
		return record.Kind == JournalOutput && slices.ContainsFunc(record.Handovers, func(a JournalAttempt) bool { return a.UUID == eUUID })
	})
	if eOutput < 0 || eOutput > handover {
		t.Fatalf("F was handed over before the bridge recorded the running turn's last output:\n%+v", journal)
	}
}

// cancelledBeforeInterrupt fails t unless Claude Code read a cancel_async_message naming uuid
// before the stop's interrupt.
func cancelledBeforeInterrupt(t *testing.T, r *rig, uuid string) {
	t.Helper()
	recorded := r.recorded()
	cancel := strings.Index(recorded, `"message_uuid":"`+uuid+`"`)
	interrupt := strings.Index(recorded, `"subtype":"interrupt"`)
	if cancel < 0 || interrupt < 0 || cancel > interrupt {
		t.Fatalf("Claude Code read the stop's interrupt with no cancel_async_message of %s before it:\n%s", uuid, claudeRead(recorded))
	}
}

// noCancel fails t where Claude Code read any cancel_async_message.
func noCancel(t *testing.T, r *rig) {
	t.Helper()
	if read := claudeRead(r.recorded()); strings.Contains(read, "cancel_async_message") {
		t.Fatalf("Claude Code read a cancel_async_message:\n%s", read)
	}
}

// runsNext delivers N, which must start a turn at once, with no wait behind F, and be taken.
func runsNext(t *testing.T, r *rig) {
	t.Helper()
	n := r.dialInbox()
	n.writeLine(marked("n", cancelN, sendScript))
	r.takenOnceSynced(n, "n")
	if !strings.Contains(r.log.String(), "Envoy delivery n starts a turn") {
		t.Fatalf("N did not start a turn at once; the bridge logged:\n%s", r.log)
	}
}

// A Send F the bridge handed over, which Claude Code holds queued behind a turn of its own, as
// real Claude Code does: the stop records its intent to withdraw F, naming F's Send, writes
// cancel_async_message for F before its interrupt, Claude Code removes F
// unrun, and the stop withdraws F and names it beside G, which it captured. F's line is answered
// withdrawn once, the journal holds F withdrawn, F is never written again, and N, which comes
// after the stop, starts a turn at once: nothing holds it behind F. F may be claude-envoy 7.3.0's
// card, which names its Send only in its envelope; a bridge that knows a Send only by its line's
// message neither cancels nor withdraws that card, and records no intent a restart could read.
func TestAStopCancelsASendClaudeCodeHoldsQueued(t *testing.T) {
	const script = "cancelscript queued,init,line:F-queued,cancel:true,waitinterrupt,aborted"
	for _, row := range []struct {
		name         string
		f, g         map[string]any
		fUUID        string
		fID, gID     string
		fMsg, gMsg   string
		gWrittenUUID string
	}{
		{name: "marked lines", f: marked("f", cancelF, script), g: marked("g", cancelG, "say must not run"),
			fUUID: cancelF, fID: "f", gID: "g", fMsg: "dispatch-f", gMsg: "dispatch-g", gWrittenUUID: cancelG},
		{name: "claude-envoy 7.3.0 lines", f: releasedSendLine(releasedCardMessage, script), g: releasedSendLine("dispatch-g", "say must not run"),
			fUUID: heldTag(releasedCardMessage), fID: releasedCardMessage, gID: "dispatch-g", fMsg: releasedCardMessage, gMsg: "dispatch-g",
			gWrittenUUID: heldTag("dispatch-g")},
		{name: "claude-envoy 7.3.0 card", f: releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, script)),
			g: marked("g", cancelG, "say must not run"), fUUID: heldTag(releasedCardEvent), fID: releasedCardEvent, gID: "g",
			fMsg: releasedCardMessage, gMsg: "dispatch-g", gWrittenUUID: cancelG},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := cancelRig(t, &stopClock{}, nil)
			w, turn, fc := queueBehindOwnTurn(t, r, row.f)
			g := r.dialInbox()
			g.writeLine(row.g)
			r.logged("Envoy delivery " + row.gID + " waits for the next step")
			stop := r.requestStop("stop", turn)
			r.waitInterrupts(1)
			cancelledBeforeInterrupt(t, r, row.fUUID)
			if intent := r.journalHolds(JournalStopTarget, row.fUUID); intent == nil || intent.DispatchMessageID != row.fMsg {
				t.Fatalf("the stop's intent for F is %+v, want one naming F's Send %s:\n%+v", intent, row.fMsg, r.journal())
			}
			stop.stopAnswerNaming("stop", "stopped", row.fMsg, row.gMsg)
			withdrawn := "withdrawn by a stop of turn " + turn
			fc.deliveryAnswer(row.fID, withdrawn, "withdrawn")
			g.deliveryAnswer(row.gID, withdrawn, "withdrawn")
			if r.journalHolds(JournalWithdrawn, row.fUUID) == nil {
				t.Fatalf("the journal holds no withdrawal of F:\n%+v", r.journal())
			}
			w.turnState("watch", false)
			runsNext(t, r)
			if f, g := r.writes(row.fUUID), r.writes(row.gWrittenUUID); f != 1 || g != 0 {
				t.Fatalf("the bridge wrote F %d times and G %d times, want once and never:\n%s", f, g, claudeRead(r.recorded()))
			}
		})
	}
}

// Claude Code answers the cancel false, as it does for an input it has taken off its queue for a
// turn but not yet reported started: F stays the stop's until Claude Code reports it started, and
// then its own evidence decides it. The aborted result names no input before F started, so it is
// another turn's and leaves F's step open (anotherTurnsResult). F starts, so the stop interrupts
// again at F's own init; F's echo takes it, and the stop settles at F's own aborted result, naming
// only G. N waits behind F until F's turn ends.
func TestASendClaudeCodeStartsAfterTheStopsCancelStaysWithItsEvidence(t *testing.T) {
	r := cancelRig(t, &stopClock{}, nil)
	_, turn, fc := queueBehindOwnTurn(t, r, marked("f", cancelF,
		"cancelscript queued,init,line:F-queued,cancel:false,waitinterrupt,aborted,started,init,echo,gate:f-result,waitinterrupt,aborted:self,completed"))
	g := r.dialInbox()
	g.writeLine(marked("g", cancelG, "say must not run"))
	r.logged("Envoy delivery g waits for the next step")
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(2)
	cancelledBeforeInterrupt(t, r, cancelF)
	r.takenOnceSynced(fc, "f")
	n := r.dialInbox()
	n.writeLine(marked("n", cancelN, sendScript))
	r.logged("Envoy delivery n waits")
	n.noAnswer()
	stop.noAnswer()
	if got := r.writes(cancelN); got != 0 {
		t.Fatalf("the bridge wrote N before F's turn ended:\n%s", claudeRead(r.recorded()))
	}
	r.release("f-result")
	stop.stopAnswer("stop", "stopped", "dispatch-g")
	g.deliveryAnswer("g", "withdrawn by a stop of turn "+turn, "withdrawn")
	r.takenOnceSynced(n, "n")
	writtenInOrder(t, r, cancelF, cancelN)
}

// Claude Code answers the cancel only after the stop's bound. The aborted result names no input
// before F started, so it is another turn's and leaves F's step open (anotherTurnsResult), with F
// waiting only on the stop's cancel: once the stop waits no more for that answer
// (cancelAnswerBound, which the stop's bound passes too), it settles as at that result
// (stoppedAnotherTurn), answered stopped, naming G alone, which it captured and which never runs.
// The late answer that Claude Code removed F ends F's step and still withdraws F: its line is
// answered withdrawn, a claude-envoy 7.3.0 Send's withdrawal is posted to Dispatch, since no stop's
// answer named it, and N then starts a turn at once.
func TestACancelAnsweredAfterTheStopsBoundStillWithdrawsTheSend(t *testing.T) {
	const script = "cancelscript queued,init,line:F-queued,cancel:hold,waitinterrupt,aborted,gate:late-cancel,answercancel"
	for _, legacy := range []bool{false, true} {
		t.Run(map[bool]string{false: "marked line", true: "claude-envoy 7.3.0 line"}[legacy], func(t *testing.T) {
			held, clock := &fakeHeld{}, &stopClock{}
			r := cancelRig(t, clock, func(cfg *Config) { cfg.Held = held })
			f, fUUID, fID := marked("f", cancelF, script), cancelF, "f"
			if legacy {
				f, fUUID, fID = releasedSendLine(releasedCardMessage, script), heldTag(releasedCardMessage), releasedCardMessage
			}
			_, turn, fc := queueBehindOwnTurn(t, r, f)
			g := r.dialInbox()
			g.writeLine(marked("g", cancelG, "say must not run"))
			r.logged("Envoy delivery g waits for the next step")
			stop := r.requestStop("stop", turn)
			r.waitInterrupts(1)
			cancelledBeforeInterrupt(t, r, fUUID)
			r.logged("another turn's result")
			stop.noAnswer()
			clock.raise(stopBound)
			stop.stopAnswer("stop", "stopped", "dispatch-g")
			withdrawn := "withdrawn by a stop of turn " + turn
			g.deliveryAnswer("g", withdrawn, "withdrawn")
			fc.noAnswer()
			r.release("late-cancel")
			fc.deliveryAnswer(fID, withdrawn, "withdrawn")
			if legacy {
				r.reported(held, heldCall{method: "WithdrawalReply", message: releasedCardMessage, why: withdrawn})
			}
			runsNext(t, r)
			if f, g := r.writes(fUUID), r.writes(cancelG); f != 1 || g != 0 {
				t.Fatalf("the bridge wrote F %d times and G %d times, want once and never:\n%s", f, g, claudeRead(r.recorded()))
			}
			if !legacy && slices.ContainsFunc(held.taken(), func(c heldCall) bool { return c.method == "WithdrawalReply" }) {
				t.Fatalf("the bridge posted a withdrawal of a marked line, whose plugin keeps its own:\n%s", heldCallsString(held.taken()))
			}
		})
	}
}

// A Claude Code whose version the probe could not tell and that reports no lifecycle state gets a
// stop's cancel of the frame its turn runs, since that frame may still be queued (unstarted). Such
// a Claude Code answers the cancel false, as for an input it started, whose own result the
// interrupt aborts; or it never answers it, and the interrupt aborts a turn whose result names no
// input, so the frame's step stays open with only the cancel's answer left to wait for. Either way
// the stop answers stopped within 2 s of its press on the clock, withdrawing nothing, since Claude
// Code dropped nothing at the cancel: one never answered waits only cancelAnswerBound, not the
// stop's whole bound, and the frame is answered as its own evidence decides, never withdrawn.
func TestAStopsCancelOfAClaudeCodeOfUnknownVersionWithdrawsNothingAndEndsTheTurnWithin2s(t *testing.T) {
	for _, row := range []struct {
		name, steps string
		waits       bool
	}{
		{name: "answered false", steps: "cancel:false,waitinterrupt,aborted:self"},
		{name: "never answered", steps: "cancel:hold,waitinterrupt,aborted", waits: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			r := startRigWith(t, slices.Concat(noLifecycle, readAhead), clock, func(cfg *Config) { answerVersion(t, cfg, "") }, "-p", "--resume", sessionID)
			r.logged("the Claude Code version is unknown")
			w := r.idleWatch()
			f := r.dialInbox()
			f.writeLine(marked("f", cancelF, "cancelscript init,line:F-read,"+row.steps))
			turn := w.turnState("watch", true)
			r.logged(notJSONLogged("F-read"))
			stop := r.requestStop("stop", turn)
			r.waitInterrupts(1)
			cancelledBeforeInterrupt(t, r, cancelF)
			if row.waits {
				r.logged("another turn's result")
				stop.noAnswer()
				// What is left of the 2 s once the press may have waited pressBound for its records.
				clock.raise(2*time.Second - pressBound)
			}
			stop.stopAnswer("stop", "stopped")
			if got, answered := f.answerWithin(2 * time.Second); answered && got.Code == "withdrawn" {
				t.Fatalf("the frame whose cancel Claude Code did not answer true was answered %+v, withdrawn; the bridge logged:\n%s", got, r.log)
			}
		})
	}
}

// F, a person's Send Claude Code removed at the stop's cancel, whose withdrawal record is not
// durable within the stop's bound: the stop is answered without F, and F stays owned, in no queue,
// with N, which comes after, held behind it. Once the journal holds the withdrawal, whether its
// sync completes late or fails once and the journal records it again, F is withdrawn, unnamed: its
// line is answered withdrawn, and a claude-envoy 7.3.0 Send's withdrawal, which no stop's answer
// told Dispatch, is posted to it, while a marked line's plugin posts its own. F is never written
// again, and N then runs once. Where the sync fails, N, queued as the journal becomes unwritable,
// is refused frame_unrecorded and held record_unsaved, as a Send that comes then is, and runs once
// its plugin offers it again.
func TestACancelledSendWhoseRecordMissesTheStopsBoundIsWithdrawnLater(t *testing.T) {
	const script = "cancelscript queued,init,line:F-queued,cancel:true,waitinterrupt,aborted"
	for _, legacy := range []bool{false, true} {
		for _, late := range []bool{true, false} {
			name := map[bool]string{false: "marked line", true: "claude-envoy 7.3.0 line"}[legacy] + ", " +
				map[bool]string{false: "the sync fails once", true: "the sync completes late"}[late]
			t.Run(name, func(t *testing.T) {
				held, files, clock := &fakeHeld{}, &journalFiles{}, &stopClock{}
				files.holdSyncs(t)
				holding(files, false)
				r := heldRig(t, held, files, clock, nil, nil)
				f, fUUID, fID, _ := cancelledSend(legacy, script)
				_, turn, fc := queueBehindOwnTurn(t, r, f)
				holding(files, true)
				stop := r.requestStop("stop", turn)
				// The stop presses once its records' sync, which heldSyncOf frees, completes.
				withdrawal := heldSyncOf(t, r, files, JournalWithdrawn, fUUID)
				r.waitInterrupts(1)
				cancelledBeforeInterrupt(t, r, fUUID)
				stop.noAnswer()
				clock.raise(stopBound)
				stop.stopAnswer("stop", "stopped")
				fc.noAnswer()
				n := r.dialInbox()
				n.writeLine(marked("n", cancelN, sendScript))
				r.logged("Envoy delivery n waits")
				n.noAnswer()
				files.mu.Lock()
				files.hold = false
				if !late {
					files.failSync = errors.New("the disk refused the sync")
				}
				files.mu.Unlock()
				withdrawal.free()
				freeHeldSyncs(files)
				if !late {
					r.logged("the journal cannot record its withdrawal")
					n.refusedAs("n", codeFrameUnrecorded)
					r.reported(held, heldCall{method: "Message", message: "dispatch-n", reason: HeldRecordUnsaved})
					fc.noAnswer()
					clock.raise(stopBound + rereadDelay)
				}
				withdrawn := "withdrawn by a stop of turn " + turn
				fc.deliveryAnswer(fID, withdrawn, "withdrawn")
				if legacy {
					r.reported(held, heldCall{method: "WithdrawalReply", message: releasedCardMessage, why: withdrawn})
				}
				if !late {
					n.writeLine(marked("n", cancelN, sendScript))
				}
				r.takenOnceSynced(n, "n")
				if n := r.writes(fUUID); n != 1 {
					t.Fatalf("the bridge wrote F %d times, want once:\n%s", n, claudeRead(r.recorded()))
				}
				if n := r.writes(cancelN); n != 1 {
					t.Fatalf("the bridge wrote N %d times, want once:\n%s", n, claudeRead(r.recorded()))
				}
				if !legacy && slices.ContainsFunc(held.taken(), func(c heldCall) bool { return c.method == "WithdrawalReply" }) {
					t.Fatalf("the bridge posted a withdrawal of a marked line, whose plugin keeps its own:\n%s", heldCallsString(held.taken()))
				}
			})
		}
	}
}

// The stop names F, a person's Send Claude Code removed at its cancel, and answers F's
// line, only once the journal holds F's withdrawal durable, for a marked line and for claude-envoy
// 7.3.0's alike; its target of F is durable before that. Killed while the withdrawal's sync waits,
// the bridge has answered neither, and the restart, finding the stop's target of F, does not hand F
// over. Killed once the record is durable, the stop has named F, and the restart does not hand F
// over either. A stop that named F first would claim a withdrawal a crash can lose.
func TestAStopNamesACancelledSendOnlyOnceItsWithdrawalIsDurable(t *testing.T) {
	const script = "cancelscript queued,init,line:F-queued,cancel:true,waitinterrupt,aborted"
	for _, legacy := range []bool{false, true} {
		for _, durable := range []bool{false, true} {
			name := map[bool]string{false: "marked line", true: "claude-envoy 7.3.0 line"}[legacy] + ", " +
				map[bool]string{false: "killed before the record is durable", true: "killed once it is durable"}[durable]
			t.Run(name, func(t *testing.T) {
				files := &journalFiles{}
				files.holdSyncs(t)
				holding(files, false)
				r := heldRig(t, &fakeHeld{}, files, &stopClock{}, nil, nil)
				f, fUUID, fID, fMessage := cancelledSend(legacy, script)
				_, turn, fc := queueBehindOwnTurn(t, r, f)
				holding(files, true)
				stop := r.requestStop("stop", turn)
				withdrawal := heldSyncOf(t, r, files, JournalWithdrawn, fUUID)
				r.waitInterrupts(1)
				cancelledBeforeInterrupt(t, r, fUUID)
				if r.journalHolds(JournalStopTarget, fUUID) == nil {
					t.Fatalf("the journal holds no target of F while its withdrawal waits:\n%+v", r.journal())
				}
				stop.noAnswer()
				fc.noAnswer()
				var cut []journalHeld
				if durable {
					holding(files, false)
					withdrawal.free()
					stop.stopAnswer("stop", "stopped", fMessage)
					fc.deliveryAnswer(fID, "withdrawn by a stop of turn "+turn, "withdrawn")
				} else {
					cut = append(cut, withdrawal)
				}
				again := r.crashed(files, nil, nil, cut...)
				restartDecides(t, again, fUUID)
			})
		}
	}
}

// A stop pressed while Claude Code runs F's own turn, before the model answers: Claude Code
// answers the interrupt, echoes F, which takes it, and ends the turn aborted, as
// testdata/interrupt-at-init.jsonl records, so nothing of the turn reaches the capture or the
// journal's output. The stop holds its target of F durable before its answer, so a restart whose
// restored transcript holds nothing of F, as after a crash that lost Claude Code's unflushed row,
// does not hand F over again, though the capture witnessed no model response after F.
func TestARestartDoesNotReplayASendWhoseTurnAStopInterrupted(t *testing.T) {
	files := &journalFiles{}
	r := cancelRig(t, &stopClock{}, func(cfg *Config) { cfg.journalFile = files.open })
	w := r.idleWatch()
	fc := r.dialInbox()
	fc.writeLine(marked("f", cancelF, "cancelscript queued,started,init,line:F-started,waitinterrupt,echo,aborted:self"))
	turn := w.turnState("watch", true)
	r.logged(notJSONLogged("F-started"))
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	stop.stopAnswer("stop", "stopped")
	r.takenOnceSynced(fc, "f")
	noCancel(t, r)
	journal := r.journal()
	restartDecides(t, r.crashed(files, nil, nil), cancelF)
	if !slices.ContainsFunc(journal, func(record JournalRecord) bool { return record.Kind == JournalStopTarget && record.UUID == cancelF }) {
		t.Fatalf("the stop answered with no target of F in the journal:\n%+v", journal)
	}
}

// A stopped step's frame that Claude Code wrote without its echo, which the transcript's read
// after the stop's result finds: the stop answers it taken only once its take record is durable,
// as every taken answer is, so no restart can find it owed with no take. The stop itself is
// answered meanwhile. Claude Code reports no lifecycle states, as a release before them does
// (preLifecycleJournalRig), so the aborted result, which names no input, is F's step's own.
func TestAStopsTakeFromTheTranscriptWaitsForItsRecord(t *testing.T) {
	files := &journalFiles{}
	files.holdSyncs(t)
	holding(files, false)
	r := preLifecycleJournalRig(t, files, &stopClock{})
	w := r.idleWatch()
	fc := r.dialInbox()
	fc.writeLine(InboxDelivery{ID: "f", UUID: cancelF, Message: "dispatch-f", Content: "cancelscript init,row,line:F-row,waitinterrupt,aborted"})
	turn := w.turnState("watch", true)
	r.logged(notJSONLogged("F-row"))
	holding(files, true)
	stop := r.requestStop("stop", turn)
	// The stop presses once its record of F, which holding holds, is durable.
	heldSyncOf(t, r, files, JournalStopTarget, cancelF).free()
	r.waitInterrupts(1)
	take := heldSyncWithin(t, r, files, JournalTake, cancelF)
	r.logged("Envoy delivery f is in the native transcript, so Claude Code took it before stop stop")
	stop.stopAnswer("stop", "stopped")
	fc.noAnswer()
	take.free()
	if got := fc.answer(); got != (InboxAnswer{ID: "f", OK: true}) {
		t.Fatalf("F got %+v, want taken once its take record was durable", got)
	}
}

// The same outside a stop: a Claude Code that reports no lifecycle states, as a release before
// them does (preLifecycleJournalRig), ends F's step without its echo at a result that names no
// input, and the transcript's read after that end finds F's row. F is answered taken only once its
// take record is durable.
func TestATakeFromTheTranscriptWaitsForItsRecord(t *testing.T) {
	files := &journalFiles{}
	files.holdSyncs(t)
	r := preLifecycleJournalRig(t, files, nil)
	journalStarts(t, files)
	inbox := r.dialInbox()
	inbox.writeLine(InboxDelivery{ID: "f", UUID: cancelF, Message: "dispatch-f", Content: "script init,row,assistant,result:none:1"})
	take := heldSyncWithin(t, r, files, JournalTake, cancelF)
	r.logged("Envoy delivery f is in the native transcript, so Claude Code took it")
	inbox.noAnswer()
	take.free()
	if got := inbox.answer(); got != (InboxAnswer{ID: "f", OK: true}) {
		t.Fatalf("F got %+v, want taken once its take record was durable", got)
	}
}

// preLifecycleJournalRig is journalRig over a fake that answers --version with a release before
// command_lifecycle rows (preLifecycleVersion), as a Claude Code that reports none is: a result
// that names no input is its open step's own (anotherTurns).
func preLifecycleJournalRig(t *testing.T, files *journalFiles, clock Clock) *rig {
	t.Helper()
	r := startRigWith(t, readAhead, clock, func(cfg *Config) {
		cfg.journalFile = files.open
		answerVersion(t, cfg, preLifecycleVersion)
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	return r
}

// cancelledSend is the line of a person's Send F with script, a marked line or, where legacy,
// claude-envoy 7.3.0's: the line, the UUID the bridge writes F under, the line's wire id, and F's
// Dispatch message.
func cancelledSend(legacy bool, script string) (map[string]any, string, string, string) {
	if legacy {
		return releasedSendLine(releasedCardMessage, script), heldTag(releasedCardMessage), releasedCardMessage, releasedCardMessage
	}
	return marked("f", cancelF, script), cancelF, "f", "dispatch-f"
}

// holding sets whether files holds each later sync.
func holding(files *journalFiles, hold bool) {
	files.mu.Lock()
	files.hold = hold
	files.mu.Unlock()
}

// heldSyncWithin frees each sync files holds until one whose batch leaves the journal holding a
// record of kind for uuid, and answers that one, held; it fails t where none comes within five
// seconds, so a bridge that never writes the record fails at once rather than at the deadline.
func heldSyncWithin(t *testing.T, r *rig, files *journalFiles, kind JournalKind, uuid string) journalHeld {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case h := <-files.held:
			if r.journalHolds(kind, uuid) != nil {
				return h
			}
			h.free()
		case <-deadline:
			t.Fatalf("waited 5s for a sync of a %s record of %s; the bridge logged:\n%s", kind, uuid, r.log)
		}
	}
}

// restartDecides fails t unless the restarted bridge again decides the attempt uuid and never
// writes it to Claude Code.
func restartDecides(t *testing.T, again *rig, uuid string) {
	t.Helper()
	within(t, again, "the restart to decide attempt "+uuid, func() bool {
		return strings.Contains(again.log.String(), "the restart") && strings.Contains(again.log.String(), "attempt "+uuid)
	})
	again.quiet()
	if n := again.writes(uuid); n != 0 {
		t.Fatalf("after the restart the bridge wrote %s %d times, want never; it logged:\n%s\nClaude Code read:\n%s", uuid, n, again.log, claudeRead(again.recorded()))
	}
}

// An agent's message is no person's Send, which alone a stop withdraws: the stop writes no cancel
// for it, and Claude Code runs it after the turn the stop's interrupt aborted. That aborted result
// names no input before the message started, so it is another turn's and leaves the message's
// step open (anotherTurnsResult): the message starts, so the stop interrupts again at its own
// init, and settles at its own aborted result.
func TestAStopCancelsNoAgentsMessage(t *testing.T) {
	r := cancelRig(t, &stopClock{}, nil)
	_, turn, ac := queueBehindOwnTurn(t, r, map[string]any{"id": "agent", "uuid": cancelF,
		"content": "cancelscript queued,init,line:F-queued,waitinterrupt,aborted,started,init,echo,waitinterrupt,aborted:self,completed"})
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(2)
	// A stop writes its cancels before its interrupt, so Claude Code has read any by now.
	noCancel(t, r)
	stop.stopAnswer("stop", "stopped")
	if got := ac.answer(); got != (InboxAnswer{ID: "agent", OK: true}) {
		t.Fatalf("the agent's message got %+v, want taken", got)
	}
}

// A result that named another input left F's step open while Claude Code held F queued
// (anotherTurnsResult), and Claude Code runs a turn of its own: a final state of F would leave F
// undecided at once. After the stop's cancel, F's cancelled state, which Claude Code writes before
// its answer, is F's drop: it ends F's step, F's line gets one answer, withdrawn, never undecided
// first, and the stop names F.
func TestACancelledStateAfterTheStopsCancelWithdrawsTheSend(t *testing.T) {
	r := cancelRig(t, &stopClock{}, nil)
	_, turn, fc := queueBehindOwnTurn(t, r, marked("f", cancelF,
		"cancelscript queued,init,line:F-queued,assistant,result:other:1,init,line:own-turn,cancel:true,waitinterrupt,aborted"))
	r.logged(notJSONLogged("own-turn"))
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	cancelledBeforeInterrupt(t, r, cancelF)
	stop.stopAnswer("stop", "stopped", "dispatch-f")
	fc.deliveryAnswer("f", "withdrawn by a stop of turn "+turn, "withdrawn")
	fc.noAnswer()
	runsNext(t, r)
}

// The stop's cancel reaches Claude Code before Claude Code has queued F's line, and Claude Code
// acts as it does on a cancel written before the line: it answers false, marks F's uuid, then
// queues F and drops it unrun at its dispatch, reporting F
// cancelled with no started state. The bridge writes no second cancel: that cancelled state, after
// the stop's own cancel was answered false, is F's drop, so the stop withdraws F and ends the step,
// which no turn of Claude Code's ran on, naming F and G. F never runs, the journal holds the stop's
// target of F and its withdrawal, and a restart does not hand F over again.
func TestAStopWhoseCancelPrecedesTheQueuedLineStillWithdrawsTheSend(t *testing.T) {
	files := &journalFiles{}
	r := cancelRig(t, &stopClock{}, func(cfg *Config) { cfg.journalFile = files.open })
	_, turn, fc := queueBehindOwnTurn(t, r, marked("f", cancelF,
		"cancelscript line:F-queued,cancel:false,waitinterrupt,queued,cancelled"))
	g := r.dialInbox()
	g.writeLine(marked("g", cancelG, "say must not run"))
	r.logged("Envoy delivery g waits for the next step")
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	cancelledBeforeInterrupt(t, r, cancelF)
	stop.stopAnswerNaming("stop", "stopped", "dispatch-f", "dispatch-g")
	if n := strings.Count(r.recorded(), `"message_uuid":"`+cancelF+`"`); n != 1 {
		t.Fatalf("Claude Code read %d cancels of F, want the stop's one:\n%s", n, claudeRead(r.recorded()))
	}
	withdrawn := "withdrawn by a stop of turn " + turn
	fc.deliveryAnswer("f", withdrawn, "withdrawn")
	g.deliveryAnswer("g", withdrawn, "withdrawn")
	if r.journalHolds(JournalStopTarget, cancelF) == nil || r.journalHolds(JournalWithdrawn, cancelF) == nil {
		t.Fatalf("the journal holds no target or no withdrawal of F:\n%+v", r.journal())
	}
	runsNext(t, r)
	if n := r.writes(cancelF); n != 1 {
		t.Fatalf("the bridge wrote F %d times, want once:\n%s", n, claudeRead(r.recorded()))
	}
	restartDecides(t, r.crashed(files, nil, nil), cancelF)
}

// A stop targeted F, whose cancel Claude Code answered false before queuing F's line, and the
// bridge ended before Claude Code did anything more with F: the journal holds only the stop's
// target of F, durable before the stop's answer would be, and the restart does not hand F over
// again, though nothing of F's turn survives; it withdraws F late, under F's Send. F may be
// claude-envoy 7.3.0's card, whose handover names no Send: the stop's intent names it, and a bridge
// that records no intent for a card hands it over again after the restart.
func TestARestartDoesNotHandOverAFrameAStopTargeted(t *testing.T) {
	for _, row := range []struct {
		name        string
		f           map[string]any
		fUUID, fMsg string
	}{
		{name: "marked line", f: marked("f", cancelF, "cancelscript line:F-queued,cancel:false,waitinterrupt"), fUUID: cancelF, fMsg: "dispatch-f"},
		// waitinterrupt answers a cancel false, so a bridge that sends the card none still reaches
		// the restart.
		{name: "claude-envoy 7.3.0 card", f: releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "cancelscript line:F-queued,waitinterrupt")),
			fUUID: heldTag(releasedCardEvent), fMsg: releasedCardMessage},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := &journalFiles{}
			r := cancelRig(t, &stopClock{}, func(cfg *Config) { cfg.journalFile = files.open })
			_, turn, _ := queueBehindOwnTurn(t, r, row.f)
			stop := r.requestStop("stop", turn)
			r.waitInterrupts(1)
			r.logged("stop stop holds the records of its turn durable")
			stop.noAnswer()
			again := r.crashed(files, nil, nil)
			restartDecides(t, again, row.fUUID)
			within(t, again, "the late withdrawal under F's Send", func() bool {
				withdrawal := again.journalHolds(JournalWithdrawn, row.fUUID)
				return withdrawal != nil && withdrawal.DispatchMessageID == row.fMsg
			})
		})
	}
}

// dueWait bounds a wait for a step the bridge owes now: five seconds, far past the milliseconds the
// bridge takes, so a bridge that never does it fails at once rather than at the binary's deadline.
const dueWait = 5 * time.Second

// within fails t unless holds comes true within dueWait.
func within(t *testing.T, r *rig, what string, holds func() bool) {
	t.Helper()
	if !testwait.Holds(dueWait, 5*time.Millisecond, holds) {
		t.Fatalf("waited %s for %s; the bridge logged:\n%s\nClaude Code read:\n%s", dueWait, what, r.log, claudeRead(r.recorded()))
	}
}

// A frame Claude Code reports started is a running turn: the stop writes no cancel for it, its
// interrupt aborts F's own turn, and F is taken by its echo, not withdrawn.
func TestAStopCancelsNoStartedFrame(t *testing.T) {
	r := cancelRig(t, &stopClock{}, nil)
	_, turn, fc := queueBehindOwnTurn(t, r, marked("f", cancelF,
		"cancelscript queued,started,init,line:F-queued,waitinterrupt,echo,aborted:self,cancelled"))
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	// A stop writes its cancels before its interrupt, so Claude Code has read any by now.
	noCancel(t, r)
	stop.stopAnswer("stop", "stopped")
	r.takenOnceSynced(fc, "f")
	if testwaitAnswer(fc) {
		t.Fatal("F got a second answer")
	}
}

// testwaitAnswer is whether c gets another answer within a short while.
func testwaitAnswer(c *inboxClient) bool {
	_, answered := c.answerWithin(300 * time.Millisecond)
	return answered
}

// A person's Stop leaves no Send of theirs queued in Claude Code to run after it, however many of
// the frames it handed over Claude Code has not started. Claude Code, frozen since F was handed
// over, reports nothing of F, of the agent's message A or of G: F is undecided at its bound, its
// person told that whether it arrived cannot be told, and A goes past it, with G saved behind A; A
// is undecided at its own bound, which lets G past at once. The Stop, pressed two seconds later,
// records its intent for each frame of its turn and, once those records are durable, sends a
// cancel_async_message for F and one for G, each a person's Send Claude Code has not started, and
// none for A, an agent's message. Claude Code, thawed, answers F's cancel true, which withdraws F,
// and G's true, or false, as for a line it had not queued yet, and then drops G at its dispatch:
// the false answer alone withdraws nothing, and G's cancelled state withdraws it. The Stop ends the
// step no turn ran on and is answered stopped naming F and G, and the client of each, which holds
// its line on its undecided answer, gets one refused line that says the Stop withdrew it. A bridge
// that cancels only where a single frame is unstarted sends no cancel here: its interrupt alone
// leaves G queued in Claude Code, to run after the Stop.
func TestAStopCancelsEachSendClaudeCodeHasNotStarted(t *testing.T) {
	for _, gRemoved := range []bool{true, false} {
		t.Run(map[bool]string{true: "G's cancel answered true", false: "G's cancel answered false, G dropped at its dispatch"}[gRemoved], func(t *testing.T) {
			files, clock := &journalFiles{}, &advanceClock{}
			files.holdSyncs(t)
			holding(files, false)
			r := lifecycleShownWith(t, clock, func(cfg *Config) { cfg.journalFile = files.open })
			t.Cleanup(func() { freeHeldSyncs(files) })
			script := fmt.Sprintf("cancelscript gate:thaw,readline:%s,readline:%s,cancels:%s=true+%s=%t,", agentUUID, cancelG, cancelF, cancelG, gRemoved)
			if !gRemoved {
				script += "gate:g-drop,dropped:" + cancelG + ","
			}
			f := r.dialInbox()
			f.writeLine(marked("f", cancelF, script+"waitinterrupt"))
			r.waitFor("Claude Code to read F", func() bool { return r.writes(cancelF) == 1 })
			a := r.dialInbox()
			a.writeLine(map[string]any{"id": "a", "uuid": agentUUID, "content": "say must not run", "take_receipts": true})
			r.logged("Envoy delivery a waits")
			g := r.dialInbox()
			g.writeLine(marked("g", cancelG, "say must not run"))
			r.logged("Envoy delivery g waits")
			clock.advance(unreadBound)
			f.undecidedAnswer("f")
			a.undecidedAnswer("a")
			g.undecidedAnswer("g")
			r.waitFor("A to go past F at F's bound", func() bool { return handedOver(r, agentUUID) })
			boundStarted(r, clock)
			clock.advance(unreadBound)
			r.waitFor("G to go past A at A's bound", func() bool { return handedOver(r, cancelG) })
			boundStarted(r, clock)
			clock.advance(2 * time.Second)
			// F's turn may have ended at F's pass bound while A's saved frame was still being
			// recorded, so the turn the Stop names is read now.
			turn := r.watch("turns").turnState("turns", true)

			holding(files, true)
			stop := r.requestStop("stop", turn)
			records := heldSyncOf(t, r, files, JournalStopTarget, cancelG)
			if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return strings.Contains(r.log.String(), "stop stop cancels") }) {
				t.Fatalf("the stop cancelled a frame before the records of its turn were durable; the bridge logged:\n%s", r.log)
			}
			for uuid, message := range map[string]string{cancelF: "dispatch-f", cancelG: "dispatch-g", agentUUID: ""} {
				if intent := r.journalHolds(JournalStopTarget, uuid); intent == nil || intent.DispatchMessageID != message {
					t.Fatalf("the stop's record of %s is %+v, want one naming the Send %q:\n%+v", uuid, intent, message, r.journal())
				}
			}
			holding(files, false)
			records.free()
			within(t, r, "the stop's cancel of F and its cancel of G", func() bool {
				log := r.log.String()
				return strings.Contains(log, "stop stop cancels "+cancelF) && strings.Contains(log, "stop stop cancels "+cancelG)
			})
			if strings.Contains(r.log.String(), "stop stop cancels "+agentUUID) {
				t.Fatalf("the stop cancelled the agent's message A; the bridge logged:\n%s", r.log)
			}

			r.release("thaw")
			if !gRemoved {
				loggedWithin(t, r, "of "+cancelG+": success, cancelled false")
				stop.noAnswer()
				if r.journalHolds(JournalWithdrawn, cancelG) != nil {
					t.Fatalf("the bridge withdrew G on its cancel's false answer alone:\n%+v", r.journal())
				}
				r.release("g-drop")
			}
			stop.stopAnswerNaming("stop", "stopped", "dispatch-f", "dispatch-g")
			refusedOnce(r.receiptClient("receipts"), "withdrawn by a stop of turn "+turn,
				JournalAttempt{ID: "f", UUID: cancelF}, JournalAttempt{ID: "g", UUID: cancelG})
			within(t, r, "the journal to hold F and G withdrawn for good", func() bool {
				return withdrawnForGood(r, cancelF) && withdrawnForGood(r, cancelG)
			})
			r.waitInterrupts(1)
			cancelledBeforeInterrupt(t, r, cancelF)
			cancelledBeforeInterrupt(t, r, cancelG)
			recorded := r.recorded()
			for uuid, want := range map[string]int{cancelF: 1, cancelG: 1, agentUUID: 0} {
				if n := strings.Count(recorded, `"message_uuid":"`+uuid+`"`); n != want {
					t.Fatalf("Claude Code read %d cancels of %s, want %d:\n%s", n, uuid, want, claudeRead(recorded))
				}
			}
			for _, uuid := range []string{agentUUID, cancelF, cancelG} {
				if n := r.writes(uuid); n != 1 {
					t.Fatalf("the bridge wrote %s %d times, want once:\n%s", uuid, n, claudeRead(recorded))
				}
			}
		})
	}
}

// A person's Send whose cancel Claude Code answers false, having taken it off its queue for a turn,
// stays the Stop's until a decision of it, and a prompt_check result that names it with no turn,
// the Stop's interrupt having cut that turn, is the Stop's drop: the Send is withdrawn, never
// answered not taken, which would tell its person to send again a Send they stopped. Claude Code,
// frozen since F was handed over, reports nothing of F or G: F is undecided at its bound, its person
// told that whether it arrived cannot be told, and G goes past it. The Stop cancels both. Claude
// Code, thawed, writes F's started state, as Claude Code 2.1.310 and 2.1.311 do for a line they take
// off their queue for a turn, answers F's cancel false and G's true, which withdraws G and ends the
// step no turn ran on, and the Stop waits for what Claude Code does with F. Then Claude Code starts
// a turn of its own and writes F's result and F's cancelled state, in either order. Where the
// result comes within that wait, the Stop is answered stopped naming F and G, and it gives no answer
// at a cancelled state that comes first; where the result comes once the wait has passed, the Stop
// is answered naming G alone, and F is withdrawn late, unnamed. Either way the client of each gets
// one refused line that says the Stop withdrew it. A bridge that answers F not taken at that result
// fails every row, and so does one whose Stop stops waiting at the false answer, one that hands F
// back to its own evidence at its started state, and, where the cancelled state comes first, one
// that does so at that final state.
func TestASendWhoseCancelIsAnsweredFalseAndCutAtItsPromptCheckIsWithdrawn(t *testing.T) {
	for _, row := range []struct {
		name                 string
		late, cancelledFirst bool
	}{
		{name: "the result within the Stop's wait, F's cancelled state after it"},
		{name: "the result within the Stop's wait, F's cancelled state before it", cancelledFirst: true},
		{name: "the result after the Stop's wait", late: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &advanceClock{}
			r := lifecycleShownWith(t, clock, nil)
			end := "init,result:self:0:pcstop,cancelled"
			if row.cancelledFirst {
				end = "init,cancelled,line:F-cancelled,gate:f-check,result:self:0:pcstop"
			}
			f := r.dialInbox()
			f.writeLine(marked("f", cancelF, fmt.Sprintf("cancelscript gate:thaw,readline:%s,started,cancels:%s=false+%s=true,waitinterrupt,gate:f-result,%s",
				cancelG, cancelF, cancelG, end)))
			r.waitFor("Claude Code to read F", func() bool { return r.writes(cancelF) == 1 })
			g := r.dialInbox()
			g.writeLine(marked("g", cancelG, "say must not run"))
			r.logged("Envoy delivery g waits")
			clock.advance(unreadBound)
			f.undecidedAnswer("f")
			g.undecidedAnswer("g")
			r.waitFor("G to go past F at F's bound", func() bool { return handedOver(r, cancelG) })
			boundStarted(r, clock)
			clock.advance(2 * time.Second)
			// F's turn may have ended at F's pass bound while G's saved frame was still being
			// recorded, so the turn the Stop names is read now.
			turn := r.watch("turns").turnState("turns", true)
			stop := r.requestStop("stop", turn)
			within(t, r, "the stop's cancel of F and its cancel of G", func() bool {
				log := r.log.String()
				return strings.Contains(log, "stop stop cancels "+cancelF) && strings.Contains(log, "stop stop cancels "+cancelG)
			})
			r.release("thaw")
			loggedWithin(t, r, "of "+cancelF+": success, cancelled false")
			within(t, r, "G's withdrawal", func() bool { return r.journalHolds(JournalWithdrawn, cancelG) != nil })
			stop.noAnswer()
			switch {
			case row.late:
				clock.advance(cancelAnswerBound)
				stop.stopAnswerNaming("stop", "stopped", "dispatch-g")
				r.release("f-result")
			case row.cancelledFirst:
				r.release("f-result")
				r.logged(notJSONLogged("F-cancelled"))
				stop.noAnswer()
				r.release("f-check")
				stop.stopAnswerNaming("stop", "stopped", "dispatch-f", "dispatch-g")
			default:
				r.release("f-result")
				stop.stopAnswerNaming("stop", "stopped", "dispatch-f", "dispatch-g")
			}
			refusedOnce(r.receiptClient("receipts"), "withdrawn by a stop of turn "+turn,
				JournalAttempt{ID: "f", UUID: cancelF}, JournalAttempt{ID: "g", UUID: cancelG})
			within(t, r, "the journal to hold F and G withdrawn for good", func() bool {
				return withdrawnForGood(r, cancelF) && withdrawnForGood(r, cancelG)
			})
			for _, uuid := range []string{cancelF, cancelG} {
				if n := r.writes(uuid); n != 1 {
					t.Fatalf("the bridge wrote %s %d times, want once:\n%s", uuid, n, claudeRead(r.recorded()))
				}
			}
		})
	}
}

// A frame a Stop cancelled stays that Stop's past its answer, so a drop that comes later is that
// Stop's late withdrawal, whichever Stop's interrupt brought it. Claude Code, frozen since F was
// handed over, reports nothing of F or G: F is undecided at its bound, its person told that whether
// it arrived cannot be told, and G goes past it. The first Stop cancels both. Claude Code, thawed,
// writes F's started state and answers F's cancel false and G's true, which withdraws G; the first
// Stop waits for what Claude Code does with F, and once that wait has passed it is answered stopped
// naming G alone. Claude Code then starts a turn of its own. A second Stop of that turn sends no
// cancel, F being started and the first Stop's, and its interrupt cuts F's turn at its prompt
// check. That result withdraws F once, late, under the first Stop and with its words: one
// withdrawal in the journal and one refused line, and the second Stop is answered stopped naming
// nothing. F is written once and never reads not taken. A bridge that hands F back to its own
// evidence at its started state answers F not taken at that result.
func TestAFrameAStopCancelledIsWithdrawnUnderThatStopAtALaterStopsDrop(t *testing.T) {
	clock := &advanceClock{}
	r := lifecycleShownWith(t, clock, nil)
	f := r.dialInbox()
	f.writeLine(marked("f", cancelF, fmt.Sprintf("cancelscript gate:thaw,readline:%s,started,cancels:%s=false+%s=true,waitinterrupt,gate:own-turn,init,waitinterrupt,result:self:0:pcstop,cancelled",
		cancelG, cancelF, cancelG)))
	r.waitFor("Claude Code to read F", func() bool { return r.writes(cancelF) == 1 })
	g := r.dialInbox()
	g.writeLine(marked("g", cancelG, "say must not run"))
	r.logged("Envoy delivery g waits")
	clock.advance(unreadBound)
	f.undecidedAnswer("f")
	g.undecidedAnswer("g")
	r.waitFor("G to go past F at F's bound", func() bool { return handedOver(r, cancelG) })
	boundStarted(r, clock)
	clock.advance(2 * time.Second)
	// F's turn may have ended at F's pass bound while G's saved frame was still being recorded, so
	// the turn the first Stop names is read now.
	first := r.watch("turns").turnState("turns", true)
	stop := r.requestStop("stop", first)
	within(t, r, "the first stop's cancel of F and its cancel of G", func() bool {
		log := r.log.String()
		return strings.Contains(log, "stop stop cancels "+cancelF) && strings.Contains(log, "stop stop cancels "+cancelG)
	})
	r.release("thaw")
	loggedWithin(t, r, "of "+cancelF+": success, cancelled false")
	within(t, r, "G's withdrawal", func() bool { return r.journalHolds(JournalWithdrawn, cancelG) != nil })
	clock.advance(cancelAnswerBound)
	stop.stopAnswerNaming("stop", "stopped", "dispatch-g")

	r.release("own-turn")
	r.logged("Claude Code started a turn of its own")
	second := r.watch("turns-2").turnState("turns-2", true)
	if second == first {
		t.Fatalf("Claude Code's own turn has the first stop's turn id %s", first)
	}
	later := r.requestStop("stop-2", second)
	later.stopAnswer("stop-2", "stopped")
	if strings.Contains(r.log.String(), "stop stop-2 cancels") {
		t.Fatalf("the second stop cancelled a frame; the bridge logged:\n%s", r.log)
	}
	refusedOnce(r.receiptClient("receipts"), "withdrawn by a stop of turn "+first,
		JournalAttempt{ID: "f", UUID: cancelF}, JournalAttempt{ID: "g", UUID: cancelG})
	withdrawnOnce(t, r, cancelF)
	under := make(map[string]string)
	for _, record := range r.journal() {
		if record.Kind == JournalWithdrawn && !record.Provisional {
			under[record.UUID] = record.Stop
		}
	}
	if under[cancelF] == "" || under[cancelF] != under[cancelG] {
		t.Fatalf("F's withdrawal is under stop %q, want the first stop's, %q, which withdrew G:\n%+v", under[cancelF], under[cancelG], r.journal())
	}
	if n := r.writes(cancelF); n != 1 {
		t.Fatalf("the bridge wrote F %d times, want once:\n%s", n, claudeRead(r.recorded()))
	}
}

// withdrawnForGood is whether the journal's file holds a withdrawal of uuid that is not
// provisional: the stop that made it took.
func withdrawnForGood(r *rig, uuid string) bool {
	return slices.ContainsFunc(r.journal(), func(record JournalRecord) bool {
		return record.Kind == JournalWithdrawn && record.UUID == uuid && !record.Provisional
	})
}

// refusedOnce reads from receipts one refused line of each of attempts, in any order and each
// within receiptWait, each the attempt's first refusal and saying that a stop withdrew it with
// reason, and then no other line.
func refusedOnce(receipts *inboxClient, reason string, attempts ...JournalAttempt) {
	receipts.t.Helper()
	want := make(map[JournalAttempt]receiptLine, len(attempts))
	for _, a := range attempts {
		want[a] = receiptLine{Kind: JournalAckRefused, ID: a.ID, UUID: a.UUID, Error: reason, Count: 1, Withdrawn: true}
	}
	for range len(attempts) {
		if err := receipts.conn.SetReadDeadline(time.Now().Add(receiptWait)); err != nil {
			receipts.t.Fatal(err)
		}
		data, err := receipts.answers.ReadBytes('\n')
		if err != nil {
			receipts.t.Fatalf("no receipts line within %v, want one refused line each of %+v: %q, %v", receiptWait, want, data, err)
		}
		var got receiptLine
		if err := json.Unmarshal(data, &got); err != nil {
			receipts.t.Fatalf("the receipts connection sent %q: %v", data, err)
		}
		a := JournalAttempt{ID: got.ID, UUID: got.UUID}
		if w, ok := want[a]; !ok || got != w {
			receipts.t.Fatalf("receipt %+v, want one each of %+v", got, want)
		}
		delete(want, a)
	}
	receipts.noAnswer()
}

// withdrawnOnce fails t unless the journal's file holds, of each attempt of uuids, one withdrawal
// made for good, at most one provisional withdrawal before it, and one refusal.
func withdrawnOnce(t *testing.T, r *rig, uuids ...string) {
	t.Helper()
	journal := r.journal()
	for _, uuid := range uuids {
		var good, provisional, refused int
		for _, record := range journal {
			switch {
			case record.UUID != uuid:
			case record.Kind == JournalWithdrawn && record.Provisional:
				provisional++
			case record.Kind == JournalWithdrawn:
				good++
			case record.Kind == JournalRefused:
				refused++
			}
		}
		if good != 1 || provisional > 1 || refused != 1 {
			t.Fatalf("the journal holds %d withdrawals made for good, %d provisional ones and %d refusals of %s, want one, at most one, and one:\n%+v", good, provisional, refused, uuid, journal)
		}
	}
}

// confirmationHeld frees each sync files holds until one whose batch confirms a withdrawal of one
// of uuids and makes none provisional, so that every provisional withdrawal of theirs is durable
// before it, and answers that sync, held. The journal appends one batch at a time, so what its file
// holds while a sync waits ends with that sync's batch.
func confirmationHeld(t *testing.T, r *rig, files *journalFiles, uuids ...string) journalHeld {
	t.Helper()
	synced := len(r.journal())
	withdrawal := func(provisional bool) func(JournalRecord) bool {
		return func(record JournalRecord) bool {
			return record.Kind == JournalWithdrawn && record.Provisional == provisional && slices.Contains(uuids, record.UUID)
		}
	}
	for {
		h := heldSync(t, files, fmt.Sprintf("the sync of a batch that confirms a withdrawal of %v", uuids))
		journal := r.journal()
		batch := journal[min(synced, len(journal)):]
		if slices.ContainsFunc(batch, withdrawal(false)) && !slices.ContainsFunc(batch, withdrawal(true)) {
			return h
		}
		synced = len(journal)
		h.free()
	}
}

// A Stop withdraws each Send once, with one withdrawal and one refused line, which its client
// acknowledges once, however many lines of the Send the bridge holds when Claude Code drops its
// frame. Claude Code, frozen since F was handed over, reports nothing of F, G or H. F is undecided at
// its bound, its person told that whether it arrived cannot be told; G and H, saved behind it, are
// answered undecided, and G goes past F at once. G is undecided at its own bound and told so too, and
// H goes past it. The Stop cancels all three, and Claude Code drops each. The bridge then holds F's
// line, handed over and undecided, and the copy of it that its owed mark keeps (lateDropped), and so
// too G's line, saved and later undecided, and its copy. Each of F, G and H gets one withdrawal made
// for good, at most one provisional withdrawal before it, and one refusal, whose refused line goes
// out once. A restart once those records are durable records neither again: the next bridge sends
// each line its client has not acknowledged once more, and once that client acknowledges it, never
// again. A crash once the Stop's provisional withdrawals are durable, and before a batch that
// confirms some of them is, leaves those Sends' refusals unrecorded: the restart confirms each such
// withdrawal and records its one refusal, so each client gets one refused line. A bridge that
// withdraws a held line and its copy each records two withdrawals of F, and two of G with two
// refused lines; a restart that only confirms the withdrawals sends no refused line for a Send
// whose confirmation the crash cut.
func TestAStopWithdrawsEachSendOnce(t *testing.T) {
	for _, after := range []string{"one bridge", "a restart once the withdrawals are durable", "a crash before the withdrawals are confirmed"} {
		t.Run(after, func(t *testing.T) {
			files, clock := &journalFiles{}, &advanceClock{}
			files.holdSyncs(t)
			holding(files, false)
			r := lifecycleShownWith(t, clock, func(cfg *Config) { cfg.journalFile = files.open })
			// Registered after the rig, so that it runs before the rig waits for the bridge to end.
			t.Cleanup(func() { freeHeldSyncs(files) })
			f := r.dialInbox()
			f.writeLine(marked("f", cancelF, fmt.Sprintf("cancelscript gate:thaw,readline:%s,readline:%s,cancels:%s=true+%s=true+%s=true,waitinterrupt",
				cancelG, cancelH, cancelF, cancelG, cancelH)))
			r.waitFor("Claude Code to read F", func() bool { return r.writes(cancelF) == 1 })
			g := r.dialInbox()
			g.writeLine(marked("g", cancelG, "say must not run"))
			r.logged("Envoy delivery g waits")
			h := r.dialInbox()
			h.writeLine(marked("h", cancelH, "say must not run"))
			r.logged("Envoy delivery h waits")
			clock.advance(unreadBound)
			f.undecidedAnswer("f")
			g.undecidedAnswer("g")
			h.undecidedAnswer("h")
			r.waitFor("G to go past F at F's bound", func() bool { return handedOver(r, cancelG) })
			boundStarted(r, clock)
			clock.advance(unreadBound)
			r.waitFor("H to go past G at G's bound", func() bool { return handedOver(r, cancelH) })
			boundStarted(r, clock)
			clock.advance(2 * time.Second)
			// F's turn may have ended at F's pass bound while G's saved frame was still being
			// recorded, so the turn the Stop names is read now.
			turn := r.watch("turns").turnState("turns", true)
			stop := r.requestStop("stop", turn)
			within(t, r, "the stop's cancels of F, G and H", func() bool {
				log := r.log.String()
				return strings.Contains(log, "stop stop cancels "+cancelF) && strings.Contains(log, "stop stop cancels "+cancelG) &&
					strings.Contains(log, "stop stop cancels "+cancelH)
			})
			withdrawn := "withdrawn by a stop of turn " + turn
			attempts := []JournalAttempt{{ID: "f", UUID: cancelF}, {ID: "g", UUID: cancelG}, {ID: "h", UUID: cancelH}}
			var again *rig
			switch after {
			case "a crash before the withdrawals are confirmed":
				holding(files, true)
				r.release("thaw")
				confirmation := confirmationHeld(t, r, files, cancelF, cancelG, cancelH)
				// The provisional withdrawals are durable, so the Stop has named its Sends.
				stop.stopAnswerNaming("stop", "stopped", "dispatch-f", "dispatch-g", "dispatch-h")
				again = r.crashed(files, nil, nil, confirmation)
				for _, a := range attempts {
					restartDecides(t, again, a.UUID)
				}
			default:
				r.release("thaw")
				stop.stopAnswerNaming("stop", "stopped", "dispatch-f", "dispatch-g", "dispatch-h")
				within(t, r, "the withdrawals of F, G and H made for good", func() bool {
					return withdrawnForGood(r, cancelF) && withdrawnForGood(r, cancelG) && withdrawnForGood(r, cancelH)
				})
				withdrawnOnce(t, r, cancelF, cancelG, cancelH)
				refusedOnce(r.receiptClient("receipts"), withdrawn, attempts...)
				if after == "one bridge" {
					return
				}
				again = r.restarted()
			}
			receipts := again.receiptClient("receipts")
			refusedOnce(receipts, withdrawn, attempts...)
			for _, a := range attempts {
				receipts.writeLine(map[string]any{"kind": "ack", "id": a.ID, "uuid": a.UUID, "of": JournalAckRefused, "count": 1})
				loggedWithin(t, again, "the "+JournalAckRefused+" line of Envoy delivery "+a.ID+" is acknowledged")
			}
			withdrawnOnce(t, again, cancelF, cancelG, cancelH)
			again.receiptClient("later").noAnswer()
		})
	}
}

// stopAnswerNaming is stopAnswer for a stop that names several Sends: their withdrawals take
// effect in the order their records' syncs complete, which no test fixes.
func (c *inboxClient) stopAnswerNaming(id, outcome string, withdrawn ...string) {
	c.t.Helper()
	var got stopWireAnswer
	c.readLine(&got)
	if got.ID != id || !got.OK || got.Error != "" || got.Code != "" || got.Outcome != outcome || got.Withdrawn == nil ||
		!slices.Equal(slices.Sorted(slices.Values(got.Withdrawn)), slices.Sorted(slices.Values(withdrawn))) {
		c.t.Fatalf("stop answer %+v, want %s ok %s, withdrawn %q in any order", got, id, outcome, withdrawn)
	}
}

// pressedWithin is whether Claude Code reads a stop's cancel or interrupt within a short while.
func pressedWithin(r *rig) bool {
	return testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool {
		return r.interruptCount() > 0 || strings.Contains(r.recorded(), "cancel_async_message")
	})
}

// While the journal records, the stop sends its cancel and its interrupt only once the records of
// its turn are durable, and logs that wait, and names F once F's withdrawal is durable too. A store
// that does not answer within pressBound has the stop press at that bound anyway, with the records
// pending: Claude Code's answers to the cancel, removing F, and to the interrupt, and the aborted
// result of its own turn wait behind those records, and the stop settles from them (settleHeld) and
// waits for the loop to act on them, with no answer while the store holds the records. The store
// then takes them before the stop's margin, so the loop acts on the lines, F's withdrawal is durable
// by then, and the stop is answered stopped naming F; F's line is answered withdrawn.
func TestAStopPressesOnlyOnceItsRecordsAreDurableWithinItsBound(t *testing.T) {
	for _, slow := range []bool{false, true} {
		t.Run(map[bool]string{false: "the records become durable", true: "the store does not answer"}[slow], func(t *testing.T) {
			files, clock := &journalFiles{}, &stopClock{}
			files.holdSyncs(t)
			holding(files, false)
			r := heldRig(t, &fakeHeld{}, files, clock, nil, nil)
			_, turn, fc := queueBehindOwnTurn(t, r, marked("f", cancelF, "cancelscript queued,init,line:F-queued,cancel:true,waitinterrupt,aborted"))
			holding(files, true)
			stop := r.requestStop("stop", turn)
			records := heldSyncOf(t, r, files, JournalStopTarget, cancelF)
			if pressedWithin(r) {
				t.Fatalf("Claude Code read the stop's cancel or interrupt before the records of its turn were durable:\n%s", claudeRead(r.recorded()))
			}
			if slow {
				clock.raise(pressBound)
				r.logged("they were not durable within " + pressBound.String())
			} else {
				records.free()
				r.logged("stop stop holds the records of its turn durable in")
			}
			r.waitInterrupts(1)
			cancelledBeforeInterrupt(t, r, cancelF)
			if slow {
				stop.noAnswer()
			}
			holding(files, false)
			records.free()
			freeHeldSyncs(files)
			stop.stopAnswer("stop", "stopped", "dispatch-f")
			fc.deliveryAnswer("f", "withdrawn by a stop of turn "+turn, "withdrawn")
		})
	}
}

// A stop whose interrupt Claude Code never answers, as a Claude Code that reads no stdin, has
// no result by its bound, so it did not take: it is answered not_taken, naming nothing, and G, a
// person's Send that waited in the bridge's queue, stays queued, with no withdrawal, and runs once
// Claude Code goes on and ends E's turn. G may be a marked line or claude-envoy 7.3.0's line of a
// person's Send. A bridge that withdraws the queue at such a stop's bound answers it stopped, naming
// G, which never runs.
func TestAStopWhoseInterruptHasNoAnswerIsNotTakenAndLeavesTheQueue(t *testing.T) {
	for _, row := range []struct {
		name  string
		g     map[string]any
		gUUID string
	}{
		{name: "marked line", g: marked("g", cancelG, "say G ran"), gUUID: cancelG},
		{name: "claude-envoy 7.3.0 line", g: releasedSendLine("dispatch-g", "say G ran"), gUUID: heldTag("dispatch-g")},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			r := cancelRig(t, clock, nil)
			t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "thaw"), nil, 0o600) })
			w := r.idleWatch()
			e := r.dialInbox()
			e.writeLine(marked("e", cancelE, "script queued,started,init,line:E-started,gate:thaw,echo,assistant,result:self:1,completed"))
			turn := w.turnState("watch", true)
			g := r.dialInbox()
			g.writeLine(row.g)
			r.logged("waits for the next step")
			// The bridge has read E's started line, so the stop sends E no cancel, only the
			// interrupt, which a Claude Code that reads one line ahead of its script reads at once.
			r.logged(notJSONLogged("E-started"))
			stop := r.requestStop("stop", turn)
			r.waitInterrupts(1)
			stop.noAnswer()
			clock.raise(stopBound)
			stop.stopAnswer("stop", "not_taken")
			g.noAnswer()
			r.release("thaw")
			r.waitFor("Claude Code to read G", func() bool { return r.writes(row.gUUID) == 1 })
			if r.journalHolds(JournalWithdrawn, row.gUUID) != nil {
				t.Fatalf("a stop that did not take withdrew G:\n%+v", r.journal())
			}
		})
	}
}

// The same stop with nothing in the bridge's queue is answered not_taken too, with no withdrawn
// list.
func TestAStopWhoseInterruptHasNoAnswerAndThatWithdrewNothingIsNotTaken(t *testing.T) {
	clock := &stopClock{}
	r := cancelRig(t, clock, nil)
	w := r.idleWatch()
	e := r.dialInbox()
	e.writeLine(marked("e", cancelE, "script queued,started,init,line:E-started,gate:thaw"))
	turn := w.turnState("watch", true)
	// A stop before E is written meets its hand-over record instead, and sends no interrupt; one
	// before the bridge reads E's started line cancels E first, and Claude Code reads that line in
	// the interrupt's place.
	r.waitFor("Claude Code to read E", func() bool { return r.writes(cancelE) == 1 })
	r.logged(notJSONLogged("E-started"))
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	stop.noAnswer()
	clock.raise(stopBound)
	stop.stopAnswer("stop", "not_taken")
	r.release("thaw")
}

// Claude Code stops reading right after it reads a frame, so the stop's cancel and interrupt get no
// answer and the frame's step no result. The stop's bound answers it not_taken, and the intent it
// recorded for the frame goes with that answer. The restart that replaces the frozen process
// decides the frame by the ordinary rules, never by that intent: a person's Send F, or an agent's
// message, with the capture's witness that its turn reached no model (complete context loss,
// replayBar) is handed over once more, once, and taken; F with a model response of its capture
// after its handover stays undecided and owned, never handed over again. Nothing withdraws either.
// A bridge whose intent outlives a not_taken answer withdraws F late at the restart.
func TestARestartAfterAStopOfAFrozenClaudeCodeDecidesTheFrameByItsOwnEvidence(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()
	for _, row := range []struct {
		name   string
		line   map[string]any
		replay bool
	}{
		{name: "a person's Send with the capture's witness", line: marked("frozen", dispatchUUID, frozenScript), replay: true},
		{name: "a person's Send with a model response after its handover",
			line: marked("frozen", dispatchUUID, "script model,"+strings.TrimPrefix(frozenScript, "script "))},
		{name: "an agent's message with the capture's witness", line: map[string]any{"id": "frozen", "uuid": dispatchUUID, "content": frozenScript}, replay: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			files, clock := &journalFiles{}, &stopClock{}
			files.holdSyncs(t)
			holding(files, false)
			r := startRigWith(t, append(slices.Clone(readAhead), "ANTHROPIC_BASE_URL="+upstream.URL), clock,
				func(cfg *Config) { cfg.journalFile = files.open }, "-p", "--session-id", sessionID)
			// Registered after the rig, so that it runs before the rig waits for the bridge to end.
			t.Cleanup(func() {
				freeHeldSyncs(files)
				_ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "thaw"), nil, 0o600)
			})
			first := r.dialInbox()
			first.writeLine(marked("first", settledUUID, sendScript))
			r.stepEnds()
			r.takenOnceSynced(first, "first")
			w := r.idleWatch()
			frozen := r.dialInbox()
			frozen.writeLine(row.line)
			turn := w.turnState("watch", true)
			r.waitFor("Claude Code to read the frame", func() bool { return r.writes(dispatchUUID) == 1 })
			if !row.replay {
				r.waitFor("the frame's model call", func() bool { return strings.Contains(r.recorded(), "model 200") })
			}
			stop := r.requestStop("stop", turn)
			// The frozen Claude Code records one line past the frame and reads no further: the
			// cancel of a person's Send, or the interrupt where the frame, an agent's, gets none.
			r.waitFor("Claude Code to read the stop's cancel or interrupt", func() bool {
				return strings.Contains(r.recorded(), "cancel_async_message") || r.interruptCount() > 0
			})
			r.waitFor("the stop's intent for the frame", func() bool { return r.journalHolds(JournalStopTarget, dispatchUUID) != nil })
			holding(files, true)
			clock.raise(stopBound)
			stop.stopAnswer("stop", "not_taken")
			released := heldSyncWithin(t, r, files, JournalReleased, dispatchUUID)
			holding(files, false)
			completed := func() int {
				files.mu.Lock()
				defer files.mu.Unlock()
				return files.completed
			}
			synced := completed()
			released.free()
			r.waitFor("the released record to be durable", func() bool { return completed() > synced })
			again := r.crashed(files, nil, func(cfg *Config) {
				// Claude Code wrote the first frame's row before it froze, and none of the frame's.
				writeRestored(t, filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl"), nativeRow(settledUUID))
			})
			t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(again.record), "thaw"), nil, 0o600) })
			within(t, again, "the restart to decide the frame", func() bool {
				return strings.Contains(again.log.String(), "the restart") && strings.Contains(again.log.String(), "attempt "+dispatchUUID)
			})
			if again.journalHolds(JournalWithdrawn, dispatchUUID) != nil || strings.Contains(again.log.String(), "the restart withdraws attempt "+dispatchUUID) {
				t.Fatalf("the restart withdrew the frame of a stop that did not take; it logged:\n%s", again.log)
			}
			want := 0
			if row.replay {
				want = 1
				within(t, again, "the frame handed over once more", func() bool { return again.writes(dispatchUUID) == 1 })
				again.release("thaw")
				within(t, again, "the frame's take", func() bool { return again.journalHolds(JournalTake, dispatchUUID) != nil })
			} else {
				again.logged("the restart leaves attempt " + dispatchUUID + " undecided: the journal holds output, a failed write or a model response of its capture after its handover")
			}
			if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return again.writes(dispatchUUID) != want }) {
				t.Fatalf("after the restart Claude Code read the frame %d times, want %d:\n%s", again.writes(dispatchUUID), want, claudeRead(again.recorded()))
			}
		})
	}
}

// G and H, Sends saved behind the frame Claude Code reports nothing of, wait in the bridge's own
// queue when a stop comes. Their withdrawn records join the batch the stop
// makes durable before its cancel and interrupt, beside its record of the frame, so Claude Code
// reads neither before that batch is durable. Killed once it is, the bridge leaves G and H
// withdrawn in the journal, and the restart never hands them over. Under a journal fault the batch
// is not durable: the stop presses at pressBound with it pending, and a bridge killed then leaves G
// saved and not withdrawn: a journal fault can cost the stop that withdrawal.
func TestAStopRecordsTheSavedSendsItWithdrawsBeforeItsInterrupt(t *testing.T) {
	for _, fault := range []bool{false, true} {
		t.Run(map[bool]string{false: "killed once the batch is durable", true: "killed under a journal fault"}[fault], func(t *testing.T) {
			held, clock, files := &fakeHeld{}, &advanceClock{}, &journalFiles{}
			c := chainBehindFrozen(t, held, clock, files)
			gUUID, hUUID := c.g["uuid"].(string), c.h["uuid"].(string)
			files.holdSyncs(t)
			c.r.requestStop("stop", c.turn)
			if pressedWithin(c.r) {
				t.Fatalf("Claude Code read the stop's cancel or interrupt before its batch was durable:\n%s", claudeRead(c.r.recorded()))
			}
			batch := heldSyncOf(t, c.r, files, JournalWithdrawn, gUUID)
			if c.r.journalHolds(JournalStopTarget, dispatchUUID) == nil || c.r.journalHolds(JournalWithdrawn, hUUID) == nil {
				t.Fatalf("the batch of G's withdrawal holds no record of the frame or of H's withdrawal:\n%+v", c.r.journal())
			}
			var cut []journalHeld
			if fault {
				clock.advance(pressBound)
				cut = append(cut, batch)
			} else {
				batch.free()
			}
			c.r.waitFor("Claude Code to read the stop's cancel", func() bool { return strings.Contains(c.r.recorded(), "cancel_async_message") })
			again := c.r.crashed(files, nil, nil, cut...)
			// The restart hands over the agent's message A, which no stop withdraws, so its turn is
			// not quiet. With the batch durable, the frame the stop targeted never runs; under the
			// journal fault the batch was lost, and the restart decides the frame from what is left.
			within(t, again, "the restart to decide attempt "+dispatchUUID, func() bool {
				return strings.Contains(again.log.String(), "the restart") && strings.Contains(again.log.String(), "attempt "+dispatchUUID)
			})
			if !fault && testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return again.writes(dispatchUUID) != 0 }) {
				t.Fatalf("after the restart Claude Code read the frame the stop targeted:\n%s", claudeRead(again.recorded()))
			}
			withdrawn := again.journalHolds(JournalWithdrawn, gUUID) != nil && again.journalHolds(JournalWithdrawn, hUUID) != nil
			if withdrawn == fault {
				t.Fatalf("after the restart the journal holds G and H withdrawn: %v, want %v:\n%+v", withdrawn, !fault, again.journal())
			}
			if !fault && again.writes(gUUID)+again.writes(hUUID) != 0 {
				t.Fatalf("after the restart Claude Code read a Send the stop withdrew:\n%s", claudeRead(again.recorded()))
			}
		})
	}
}

// stopStallStore is a store that takes no append of a batch holding a record of kind until release
// is closed, as a store that stalls at a stop's press does; every other append goes through.
type stopStallStore struct {
	journalStore
	kind             JournalKind
	once             sync.Once
	entered, release chan struct{}
}

func (s *stopStallStore) Append(ctx context.Context, data []byte) error {
	if bytes.Contains(data, []byte(`"kind":"`+s.kind+`"`)) {
		s.once.Do(func() { close(s.entered) })
		select {
		case <-s.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s.journalStore.Append(ctx, data)
}

// F is handed over and Claude Code reports it queued behind a turn of its own. A stop comes, and
// the store stalls on its records, so the stop
// waits up to pressBound before it sends its cancel and interrupt. Meanwhile Claude Code's own turn
// ends and Claude Code starts F. The bridge holds that output behind the stalled records, so at
// its press F still reads as queued: its cancel goes out, and Claude Code, which has started F,
// answers it false. Another turn's result does not end F's step, so the stop is still pending at
// its press, and its interrupt reaches F's own turn, which ends aborted with no model response; F
// is taken by its echo, and the stop is answered stopped, naming nothing. A bridge where Claude
// Code's own result ended F's step answers the stop otherwise.
func TestAStopWhoseStoreStallsWhileClaudeCodeStartsTheQueuedSendInterruptsIt(t *testing.T) {
	clock := &stopClock{}
	sink := &stopStallStore{kind: JournalStopTarget, entered: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(sink.release) })
	t.Cleanup(release)
	r := cancelRig(t, clock, func(cfg *Config) { cfg.JournalSink = sink })
	w := r.idleWatch()
	fc := r.dialInbox()
	fc.writeLine(marked("f", cancelF, "cancelscript queued,init,assistant,line:own-turn,gate:own-end,result:other:1,"+
		"started,init,echo,gate:f-started,waitinterrupt,aborted:self"))
	turn := w.turnState("watch", true)
	r.logged(notJSONLogged("own-turn"))
	stop := r.requestStop("stop", turn)
	testwait.Receive(t, "the store to hold the stop's records", sink.entered)
	r.release("own-end")
	// Claude Code has written F's started state, init and echo once the test releases this gate.
	r.release("f-started")
	clock.raise(pressBound)
	r.waitInterrupts(1)
	release()
	var got stopWireAnswer
	stop.readLine(&got)
	t.Logf("Claude Code read:\n%s", claudeRead(r.recorded()))
	if got.ID != "stop" || !got.OK || got.Outcome != "stopped" || len(got.Withdrawn) != 0 {
		t.Fatalf("the stop was answered %+v, want stopped naming nothing", got)
	}
	r.takenOnceSynced(fc, "f")
}

// stalledStop is a stop pressed while the store takes no append of its records (stopStallStore),
// with F, a person's Send, handed over as the first step of the stop's turn: the rig and its clock,
// the store, release, which has the store take appends again, the turns watch w, F's connection fc,
// the stop's connection, and the turn.
type stalledStop struct {
	r           *rig
	clock       *stopClock
	sink        *stopStallStore
	release     func()
	w, fc, stop *inboxClient
	turn        string
}

// pressWhileTheStoreStalls hands F over with script, which has a line:F-queued step, to a fake
// Claude Code run with env beside readAhead, and requests a stop of F's turn once the bridge has
// read that line. The store holds the stop's records, so the stop waits pressBound for them and
// then writes its cancel of F and its interrupt with them pending; gates are the script's gates,
// released once the store holds those records.
func pressWhileTheStoreStalls(t *testing.T, env []string, script string, gates ...string) *stalledStop {
	t.Helper()
	s := &stalledStop{clock: &stopClock{}, sink: &stopStallStore{kind: JournalStopTarget, entered: make(chan struct{}), release: make(chan struct{})}}
	s.release = sync.OnceFunc(func() { close(s.sink.release) })
	t.Cleanup(s.release)
	s.r = startRigWith(t, slices.Concat(readAhead, env), s.clock, func(cfg *Config) { cfg.JournalSink = s.sink }, "-p", "--resume", sessionID)
	s.w = s.r.idleWatch()
	s.fc = s.r.dialInbox()
	s.fc.writeLine(marked("f", cancelF, script))
	s.turn = s.w.turnState("watch", true)
	s.r.logged(notJSONLogged("F-queued"))
	s.stop = s.r.requestStop("stop", s.turn)
	testwait.Receive(t, "the store to hold the stop's records", s.sink.entered)
	for _, gate := range gates {
		s.r.release(gate)
	}
	s.clock.raise(pressBound)
	s.r.logged("they were not durable within " + pressBound.String())
	s.r.waitInterrupts(1)
	cancelledBeforeInterrupt(t, s.r, cancelF)
	return s
}

// withdrawnOnceTheStoreRecords fails t unless, with the store recording again and the stop
// answered, the bridge acts on Claude Code's held lines in order and answers nothing twice: F's line
// is answered withdrawn once, the turns watch reports the turn's end, the stop gets no second
// answer, and N, which comes after, starts a turn at once. F is never handed over again: the
// journal holds one handover of F, no released record of it and its withdrawal, and the bridge
// wrote F once.
func (s *stalledStop) withdrawnOnceTheStoreRecords(t *testing.T) {
	t.Helper()
	s.fc.deliveryAnswer("f", "withdrawn by a stop of turn "+s.turn, "withdrawn")
	// The watch's next line after the turn's start is its end (publishTurn).
	if got, ended := s.w.answerWithin(interruptBound); !ended || got.ID != "watch" {
		t.Fatalf("the turns watch reported %+v (%t), want the turn's end; the bridge logged:\n%s", got, ended, s.r.log)
	}
	s.stop.noAnswer()
	s.fc.noAnswer()
	runsNext(t, s.r)
	handovers := 0
	for _, record := range s.r.journal() {
		if record.Kind == JournalHandover && record.UUID == cancelF {
			handovers++
		}
	}
	if handovers != 1 || s.r.journalHolds(JournalReleased, cancelF) != nil || s.r.journalHolds(JournalWithdrawn, cancelF) == nil {
		t.Fatalf("the journal holds %d handovers of F, a released record %t and a withdrawal %t; want one, none and one:\n%+v",
			handovers, s.r.journalHolds(JournalReleased, cancelF) != nil, s.r.journalHolds(JournalWithdrawn, cancelF) != nil, s.r.journal())
	}
	if n := s.r.writes(cancelF); n != 1 {
		t.Fatalf("the bridge wrote F %d times, want once:\n%s", n, claudeRead(s.r.recorded()))
	}
}

// answeredStopped fails t unless the stop, which waits for the lines it settled from, has no answer
// before its margin and is answered stopped at that margin, naming nothing, while the store holds
// none of its records.
func (s *stalledStop) answeredStopped(t *testing.T) {
	t.Helper()
	s.r.heldUntilMargin(s.clock, s.stop, "stop")
	got, answered := s.stop.answerWithin(interruptBound)
	if !answered {
		t.Fatalf("the stop got no answer at its margin with its records pending; the bridge logged:\n%s", s.r.log)
	}
	if got.ID != "stop" || !got.OK || got.Outcome != "stopped" || got.Withdrawn == nil || len(got.Withdrawn) != 0 {
		t.Fatalf("the stop was answered %+v, want stopped naming nothing", got)
	}
	if slices.ContainsFunc(s.sink.stored(t), func(record JournalRecord) bool { return record.Kind == JournalStopTarget }) {
		t.Fatalf("the store holds a record of the stop's, which this row needs pending:\n%+v", s.sink.stored(t))
	}
}

// stoppedInAnOutage is how Claude Code 2.1.311 met the Stop of served row stop-stall: it holds F
// queued and runs no turn, removes F at the stop's cancel, answering it true with F's cancelled
// state first, answers the interrupt, and writes no result, having run no turn.
const stoppedInAnOutage = "cancelscript queued,line:F-queued,cancel:true,waitinterrupt"

// A Stop in a store outage, with F handed over and queued in Claude Code: the store stalls on the
// stop's records, so the stop presses at pressBound with them pending, and Claude Code's answers to
// its cancel and interrupt wait behind them. Claude Code drops F unrun, and that drop, with no turn
// run on F's step, ends that step, so the stop settles from those held lines and waits for the loop
// to act on them until its margin, 500 ms before its bound, where it is answered stopped while its
// records stay pending. It names nothing, since F's withdrawal is not durable, and F's line has no
// answer yet; the bridge wrote F once. Claude Code 2.1.311 shows the drop by F's cancelled state and
// then its true answer to the cancel (stoppedInAnOutage); a Claude Code that writes no lifecycle
// state (noLifecycle) shows it by that answer alone. A bridge that reads no held answer to a cancel
// answers the stop that answer alone shows only at its bound, not_taken; one that answers a stop
// settled from held lines at once answers it before its margin; and one that waits for the stop's
// own records answers it only at its bound.
func TestAStopInAStoreOutageWithASendQueuedInClaudeCodeIsAnsweredStopped(t *testing.T) {
	for _, row := range []struct {
		name   string
		env    []string
		script string
	}{
		{"F's cancelled state, then the true answer", nil, stoppedInAnOutage},
		{"the true answer alone, no lifecycle state", noLifecycle, "cancelscript line:F-queued,cancel:true,waitinterrupt"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := pressWhileTheStoreStalls(t, row.env, row.script)
			s.answeredStopped(t)
			s.fc.noAnswer()
			if n := s.r.writes(cancelF); n != 1 {
				t.Fatalf("the bridge wrote F %d times, want once:\n%s", n, claudeRead(s.r.recorded()))
			}
		})
	}
}

// The store of the outage Stop above records again only after the stop's answer at its margin, and
// the bridge acts on Claude Code's held lines in order. Nothing is answered twice: the stop gets no
// second answer, and F's line one, withdrawn, once the journal holds F's withdrawal, which no stop's
// answer named. F's drop ends its step, on which no turn ran, and the turn with it, so the turns
// watch reports the turn ended, and N, which comes after, starts a turn at once. F is never handed
// over again: the journal holds one handover of F and no released record of it, and the bridge
// wrote F once. A bridge that leaves the step of a stop settled from held lines open at that drop
// never ends the turn.
func TestAStopAnsweredInAStoreOutageAnswersNothingTwiceOnceTheStoreRecords(t *testing.T) {
	s := pressWhileTheStoreStalls(t, nil, stoppedInAnOutage)
	s.answeredStopped(t)
	s.release()
	s.withdrawnOnceTheStoreRecords(t)
}

// A short store stall: a Stop settles from Claude Code's held lines while its records are pending,
// and the store records again before the stop's margin, so the stop names the Send the held lines
// withdraw. F waits queued behind Claude Code's own turn; Claude Code removes F at the stop's
// cancel, answering it true, answers the interrupt and ends its own turn aborted, all behind the
// stop's records. With F removed, its step ends with that result, so the stop settles, and waits
// for the loop to act on those lines; the store then takes the stop's records, the bridge acts on
// the lines, and F's withdrawal is durable before the margin, so the stop is answered stopped
// naming F, and F's line is answered withdrawn once. The held result ends the turn, and N starts a
// turn at once. A bridge that answers a stop settled from held lines at once names nothing.
func TestAStopSettledFromHeldLinesNamesASendWhoseWithdrawalIsDurableBeforeItsMargin(t *testing.T) {
	s := pressWhileTheStoreStalls(t, nil, "cancelscript queued,init,line:F-queued,cancel:true,waitinterrupt,aborted")
	s.stop.noAnswer()
	loggedWithin(t, s.r, "stop stop answers once the lines it settled from are acted on")
	s.release()
	s.stop.stopAnswer("stop", "stopped", "dispatch-f")
	s.fc.deliveryAnswer("f", "withdrawn by a stop of turn "+s.turn, "withdrawn")
	s.w.turnState("watch", false)
	s.stop.noAnswer()
	s.fc.noAnswer()
	runsNext(t, s.r)
}

// One frame of the stop's step has no answer to its cancel: F waits queued behind Claude Code's own
// turn, and Claude Code holds the stop's cancel unanswered, answers the interrupt and ends its own
// turn aborted, all behind the stop's stalled records. That held result alone does not settle the
// stop stopped: Claude Code never said it removed F, which may yet run, so the stop has no answer
// before its bound and is not answered stopped at it. A bridge that settles a stop on a held
// interrupted result whatever its step is taking answers it stopped at once.
func TestAHeldResultAloneDoesNotSettleAStopWhoseFrameHasNoCancelAnswer(t *testing.T) {
	s := pressWhileTheStoreStalls(t, nil, "cancelscript queued,init,line:F-queued,cancel:hold,waitinterrupt,aborted")
	if got, answered := s.stop.answerWithin(time.Second); answered {
		t.Fatalf("the stop was answered %+v while F's cancel has no answer; the bridge logged:\n%s", got, s.r.log)
	}
	s.clock.raise(stopBound)
	got, answered := s.stop.answerWithin(interruptBound)
	if !answered || got.ID != "stop" || !got.OK || got.Outcome == "stopped" {
		t.Fatalf("the stop was answered %+v (%t) at its bound, want an answer that is not stopped; the bridge logged:\n%s", got, answered, s.r.log)
	}
	s.release()
}

// The window a held answer to a cancel must not settle: in a writable journal the stop's records
// are durable before its press, so it presses with none pending. Claude Code's own turn, which F
// waits queued behind, then writes an assistant line, whose output record the journal is still
// syncing when Claude Code removes F at the stop's cancel, answering it true, answers the interrupt
// and ends its own turn aborted, so all those lines wait behind that record. A stop whose records
// were durable at its press is not settled from those held lines, also past its margin, where a
// stop pressed with its records pending answers without what is not durable yet: once they are
// acted on, F's withdrawal is durable before the stop answers, and the stop is answered stopped
// naming F, F's line withdrawn, and F written once. A bridge that settles any stop from a held
// answer to its cancel answers this one stopped at its margin, without F.
func TestAStopPressedWithItsRecordsDurableNamesASendWhoseCancelAnswerWaitsBehindAnotherRecord(t *testing.T) {
	files, clock := &journalFiles{}, &stopClock{}
	files.holdSyncs(t)
	holding(files, false)
	r := heldRig(t, &fakeHeld{}, files, clock, nil, nil)
	w, turn, fc := queueBehindOwnTurn(t, r, marked("f", cancelF, "cancelscript queued,init,line:F-queued,gate:own-output,assistant,cancel:true,waitinterrupt,aborted"))
	holding(files, true)
	stop := r.requestStop("stop", turn)
	heldSyncOf(t, r, files, JournalStopTarget, cancelF).free()
	r.logged("stop stop holds the records of its turn durable in")
	r.release("own-output")
	r.waitInterrupts(1)
	cancelledBeforeInterrupt(t, r, cancelF)
	r.waitFor("the own turn's output record, naming F, to wait for its sync", func() bool {
		return slices.ContainsFunc(r.journalOf(JournalOutput), func(record JournalRecord) bool {
			return slices.ContainsFunc(record.Handovers, func(a JournalAttempt) bool { return a.UUID == cancelF })
		})
	})
	if got, answered := stop.answerWithin(time.Second); answered {
		t.Fatalf("the stop was answered %+v while Claude Code's answers wait behind the output record; the bridge logged:\n%s", got, r.log)
	}
	clock.raise(stopMargin)
	if got, answered := stop.answerWithin(time.Second); answered {
		t.Fatalf("the stop was answered %+v at its margin while Claude Code's answers wait behind the output record; the bridge logged:\n%s", got, r.log)
	}
	holding(files, false)
	freeHeldSyncs(files)
	stop.stopAnswer("stop", "stopped", "dispatch-f")
	fc.deliveryAnswer("f", "withdrawn by a stop of turn "+turn, "withdrawn")
	w.turnState("watch", false)
	if n := r.writes(cancelF); n != 1 {
		t.Fatalf("the bridge wrote F %d times, want once:\n%s", n, claudeRead(r.recorded()))
	}
}

// faultedStop is a stop pressed as the journal fails, every sync failing from the stop's records
// on, as the seam of served row stop-fault fails them: the rig and its clock, the journal's files,
// the turns watch w, F's connection fc, the stop's connection, and the turn.
type faultedStop struct {
	r           *rig
	clock       *stopClock
	files       *journalFiles
	w, fc, stop *inboxClient
	turn        string
}

// pressWhileTheJournalFails hands F over with script, which has a line:<read> step and a later
// gate:press step, and requests a stop of F's turn once the bridge has read that line. The sync of
// the stop's records waits until the fake has taken the press release and then fails, as every
// later sync does, so the stop sends its cancel, where it has one, and its interrupt with those
// records pending, and holds every line Claude Code writes from then on behind them.
func pressWhileTheJournalFails(t *testing.T, script, read string) *faultedStop {
	t.Helper()
	s := &faultedStop{clock: &stopClock{}, files: &journalFiles{}}
	s.r = cancelRig(t, s.clock, func(cfg *Config) { cfg.journalFile = s.files.open })
	t.Cleanup(func() { s.files.failSyncs(nil); freeHeldSyncs(s.files) })
	s.w = s.r.idleWatch()
	s.fc = s.r.dialInbox()
	s.fc.writeLine(marked("f", cancelF, script))
	s.turn = s.w.turnState("watch", true)
	s.r.logged(notJSONLogged(read))
	s.files.holdSyncs(t)
	s.stop = s.r.requestStop("stop", s.turn)
	batch := heldSyncOf(t, s.r, s.files, JournalStopTarget, cancelF)
	s.r.release("press")
	s.files.failSyncs(errors.New("the disk refused the sync"))
	batch.free()
	s.r.logged("stop stop presses with the records of its turn pending: the journal cannot record them")
	s.r.waitInterrupts(1)
	return s
}

// answeredStopped fails t unless the stop, which waits for the lines it settled from, has no answer
// before its margin and is answered stopped at that margin, naming nothing, while the journal holds
// none of its records.
func (s *faultedStop) answeredStopped(t *testing.T) {
	t.Helper()
	s.r.heldUntilMargin(s.clock, s.stop, "stop")
	got, answered := s.stop.answerWithin(interruptBound)
	if !answered {
		t.Fatalf("the stop got no answer at its margin with its records pending; the bridge logged:\n%s", s.r.log)
	}
	if got.ID != "stop" || !got.OK || got.Outcome != "stopped" || got.Withdrawn == nil || len(got.Withdrawn) != 0 {
		t.Fatalf("the stop was answered %+v, want stopped naming nothing; the bridge logged:\n%s", got, s.r.log)
	}
	if strings.Contains(s.r.log.String(), "holds the records of its turn durable") || s.r.journalHolds(JournalStopTarget, cancelF) != nil {
		t.Fatalf("the journal holds the stop's records, which this row needs pending; the bridge logged:\n%s", s.r.log)
	}
}

// recordsAgain has the journal record again once the stop is answered: the bridge acts on Claude
// Code's held lines in order, so F's echo takes F and the held result ends the turn. Nothing is
// answered twice: the stop gets no second answer and F's line one, taken, and F is written once
// and never withdrawn.
func (s *faultedStop) recordsAgain(t *testing.T) {
	t.Helper()
	s.files.failSyncs(nil)
	s.clock.raise(rereadDelay)
	s.r.takenOnceSynced(s.fc, "f")
	if got, ended := s.w.answerWithin(interruptBound); !ended || got.ID != "watch" {
		t.Fatalf("the turns watch reported %+v (%t), want the turn's end; the bridge logged:\n%s", got, ended, s.r.log)
	}
	s.stop.noAnswer()
	if n := s.r.writes(cancelF); n != 1 || s.r.journalHolds(JournalWithdrawn, cancelF) != nil {
		t.Fatalf("the bridge wrote F %d times, want once, and the journal holds F withdrawn %t, want not:\n%s",
			n, s.r.journalHolds(JournalWithdrawn, cancelF) != nil, claudeRead(s.r.recorded()))
	}
}

// Served row stop-fault's journal part: F, a person's Send, runs in Claude Code, which has started
// it and has not echoed it, as Claude Code 2.1.310 echoes a frame only with its model answer's
// first line. Every sync of the journal fails from the stop's press, so the stop presses with its
// records pending, sending no cancel, F having started, and Claude Code's answer to its interrupt,
// F's echo and the result of F's turn the interrupt ended wait behind those records. The stop reads
// that held result, waits for the loop to act on the held lines, and is answered stopped at its
// margin, 500 ms before its bound, naming nothing, since no withdrawal of its is durable; F's line
// has no answer yet. Once the journal records again F is taken and the turn ends, with nothing
// answered twice. A bridge that settles a stop from held lines only where its step takes no frame,
// or each frame is one a held answer to its cancel says Claude Code removed, answers the stop
// not_taken at its bound.
func TestAStopWhoseJournalFailsFromItsPressIsAnsweredFromTheInterruptedTurnsHeldResult(t *testing.T) {
	s := pressWhileTheJournalFails(t, "cancelscript queued,started,init,line:F-started,gate:press,waitinterrupt,echo,result:self:1:stop", "F-started")
	noCancel(t, s.r)
	s.answeredStopped(t)
	s.fc.noAnswer()
	s.recordsAgain(t)
}

// The cancel-answer case of the row above: Claude Code starts F, which the bridge holds queued,
// as the stop's records are being made durable, so that F's started state waits behind them and
// the stop cancels F. Every sync of the journal fails from then, and Claude Code answers the cancel
// false, having taken F off its queue for the turn the stop's interrupt then ends, all behind the
// stop's records. The stop reads that answer and the result of F's turn from the held lines and is
// answered stopped at its margin, naming nothing; once the journal records again F is taken, with
// nothing answered twice. A bridge that reads only a held answer saying Claude Code removed the
// frame answers the stop not_taken at its bound.
func TestAStopWhoseJournalFailsFromItsPressReadsTheFalseAnswerToItsCancelFromHeldLines(t *testing.T) {
	s := pressWhileTheJournalFails(t, "cancelscript queued,line:F-queued,gate:press,started,cancel:false,init,waitinterrupt,echo,result:self:1:stop", "F-queued")
	cancelledBeforeInterrupt(t, s.r, cancelF)
	s.answeredStopped(t)
	s.fc.noAnswer()
	s.recordsAgain(t)
}

// The stop's interrupt cuts F's turn at its prompt check: F has started, and every sync of the
// journal fails from the stop's press, so Claude Code's answer to the interrupt, the step's init
// and the result that names F alone with no turn and the prompt_check error wait behind the stop's
// records, and the stop settles from that held result. Where the journal records again only past
// the stop's margin, the stop is answered stopped at that margin, naming nothing, and F is
// withdrawn late, once the journal records again. Where it records again before the margin, the
// bridge acts on the held lines and F's withdrawal is durable by then, so the stop is answered
// stopped naming F. Either way F's line is answered withdrawn with the stop's words, never not
// taken, and the turn ends; F is written once. A bridge that settles a stop from held lines only
// where its step takes no frame, or each frame is one a held answer to its cancel says Claude Code
// removed, answers the stop not_taken at its bound; one that leaves such a Send to a read once its
// stop has answered from held lines answers it not taken, which tells its person to send again a
// Send they stopped; and one that answers a stop settled from held lines at once names nothing.
func TestAStopWhoseJournalFailsFromItsPressWithdrawsTheSendItsHeldPromptCheckResultNames(t *testing.T) {
	for _, lasting := range []bool{true, false} {
		t.Run(map[bool]string{true: "the journal records again past the margin", false: "the journal records again before the margin"}[lasting], func(t *testing.T) {
			s := pressWhileTheJournalFails(t, "cancelscript queued,started,line:F-started,gate:press,waitinterrupt,init,result:self:0:pcstop,cancelled", "F-started")
			noCancel(t, s.r)
			if lasting {
				s.answeredStopped(t)
			} else {
				s.stop.noAnswer()
				loggedWithin(t, s.r, "stop stop answers once the lines it settled from are acted on")
			}
			s.fc.noAnswer()
			s.files.failSyncs(nil)
			s.clock.raise(rereadDelay)
			if !lasting {
				s.stop.stopAnswer("stop", "stopped", "dispatch-f")
			}
			s.fc.deliveryAnswer("f", "withdrawn by a stop of turn "+s.turn, "withdrawn")
			if got, ended := s.w.answerWithin(interruptBound); !ended || got.ID != "watch" {
				t.Fatalf("the turns watch reported %+v (%t), want the turn's end; the bridge logged:\n%s", got, ended, s.r.log)
			}
			s.stop.noAnswer()
			s.fc.noAnswer()
			if n := s.r.writes(cancelF); n != 1 || s.r.journalHolds(JournalWithdrawn, cancelF) == nil {
				t.Fatalf("the bridge wrote F %d times, want once, and the journal holds F withdrawn %t, want so:\n%s",
					n, s.r.journalHolds(JournalWithdrawn, cancelF) != nil, claudeRead(s.r.recorded()))
			}
		})
	}
}

// stallOrder is an order in which Claude Code answers a Stop whose records the store holds, every
// line of it held behind those records: its script, and the gates of the script that open once the
// store holds the records, before the stop presses.
type stallOrder struct {
	name, script string
	gates        []string
}

// stallOrders are the orders of both pins. 2.1.311 still holds F queued at the cancel
// (stoppedInAnOutage). 2.1.310 has taken F off its queue during the Stop's wait for its records
// (gate start), so it answers the cancel false, answers the interrupt and ends F's turn at its
// prompt check, in the order the 2.1.310 binary writes those lines: alone, behind the started and
// completed rows of a command of its own, or with a command's block open from before the stall.
var stallOrders = []stallOrder{
	{"2.1.311 F queued", stoppedInAnOutage, nil},
	{"2.1.310 F started", "cancelscript queued,line:F-queued,gate:start,started,cancel:false,waitinterrupt,init:self,result:self:0:pcstop,cancelled", []string{"start"}},
	{"2.1.310 F started behind a command's rows", "cancelscript queued,line:F-queued,gate:start,command:started,command:completed,started,cancel:false,waitinterrupt,init:self,result:self:0:pcstop,cancelled", []string{"start"}},
	{"2.1.310 F started in a command's block", "cancelscript queued,command:started,line:F-queued,gate:start,started,cancel:false,waitinterrupt,init:self,result:self:0:pcstop,cancelled", []string{"start"}},
}

// stallOrderNamed is the order of stallOrders named name.
func stallOrderNamed(t *testing.T, name string) stallOrder {
	t.Helper()
	i := slices.IndexFunc(stallOrders, func(o stallOrder) bool { return o.name == name })
	if i < 0 {
		t.Fatalf("no stall order named %q", name)
	}
	return stallOrders[i]
}

// stoppedAtMargin is answeredStopped, with nothing else held acted on by then: the turns watch
// reports no end and F's line has no answer.
func (s *stalledStop) stoppedAtMargin(t *testing.T) {
	t.Helper()
	s.answeredStopped(t)
	if got, ended := s.w.answerWithin(200 * time.Millisecond); ended {
		t.Fatalf("the turns watch reported %+v before the store returned; the bridge logged:\n%s", got, s.r.log)
	}
	s.fc.noAnswer()
}

// A Stop whose records the store holds reads Claude Code's answers held behind them by the loop's
// own step-end rules, in either pin's order (stallOrders). Where the store returns after the
// stop's margin, the stop is answered stopped at that margin, naming nothing, before the store
// holds any record of it, and nothing else held is acted on before the store returns; where it
// returns before, the stop names F. Either way F is withdrawn once the store records again, and
// never handed over again (withdrawnOnceTheStoreRecords). A bridge that settles a stop whose cancel
// Claude Code answered false only at a held result that no lifecycle row of another command comes
// before, and no command's block is open at, answers the stop not_taken at its bound in the last
// two orders, and hands F over again.
func TestAStopInAStoreStallSettlesFromClaudeCodesHeldAnswersInEitherPinsOrder(t *testing.T) {
	for _, order := range stallOrders {
		for _, late := range []bool{true, false} {
			name := order.name + map[bool]string{true: ", the store back after the margin", false: ", the store back before the margin"}[late]
			t.Run(name, func(t *testing.T) {
				s := pressWhileTheStoreStalls(t, nil, order.script, order.gates...)
				if late {
					s.stoppedAtMargin(t)
					s.release()
				} else {
					s.stop.noAnswer()
					loggedWithin(t, s.r, "stop stop answers once the lines it settled from are acted on")
					s.release()
					s.stop.stopAnswer("stop", "stopped", "dispatch-f")
				}
				s.withdrawnOnceTheStoreRecords(t)
			})
		}
	}
}

// The bridge of the Stop above, in the order of served row stop-stall's run on 2.1.310, dies after
// the stop's margin and before the store returns, its disk kept. The next bridge starts from the
// journal's local file, which holds the stop's intent for F that the store never took: the restart
// withdraws F rather than hand it over again, F's line, which its client sends again, is answered
// withdrawn, F is never written, and N runs. A bridge whose stop is not answered stopped by its
// margin fails before the crash. With the disk lost too, neither the file nor the store holds the
// intent, and the outage rule for a crash before the stop's records are durable holds instead: F
// may run at the next start.
func TestAStopAnsweredInAStoreStallKeepsItsSendWithdrawnAcrossACrash(t *testing.T) {
	order := stallOrderNamed(t, "2.1.310 F started behind a command's rows")
	s := pressWhileTheStoreStalls(t, nil, order.script, order.gates...)
	s.stoppedAtMargin(t)
	data, err := os.ReadFile(claudelaunch.JournalPath(filepath.Dir(s.r.record), sessionID))
	if err != nil {
		t.Fatal(err)
	}
	// The bridge's end waits for no append the store holds; what it writes past data is lost.
	s.release()
	again := s.r.restartFrom(data, &stopClock{}, nil)
	fc := again.dialInbox()
	fc.writeLine(marked("f", cancelF, sendScript))
	fc.deliveryAnswer("f", "withdrawn by a stop of turn "+s.turn, "withdrawn")
	n := again.dialInbox()
	n.writeLine(marked("n", cancelN, sendScript))
	again.takenOnceSynced(n, "n")
	if n := again.writes(cancelF); n != 0 {
		t.Fatalf("the restarted bridge wrote F %d times, want never:\n%s", n, claudeRead(again.recorded()))
	}
}

// The store stalls on a Stop's records, and Claude Code runs F to a result of its own that names F
// and is no interrupt's, and only then writes F's cancelled state and answers the Stop's cancel
// true, all behind those records. The loop acts on that result first, which ends F's step before
// the drop, so once the store records again the Stop is answered by that result, nothing, naming
// nothing: its interrupt stopped no turn. A bridge that reads the drop ahead of a held result that
// came before it settles the Stop from the held lines and answers it stopped.
func TestAStopInAStoreStallIsAnsweredByTheStepsOwnResultHeldBeforeItsDrop(t *testing.T) {
	s := pressWhileTheStoreStalls(t, nil, "cancelscript queued,line:F-queued,gate:start,started,result:self:1,cancel:true,waitinterrupt", "start")
	s.stop.noAnswer()
	s.release()
	got, answered := s.stop.answerWithin(interruptBound)
	if !answered || got.ID != "stop" || !got.OK || got.Outcome != stopNothing || len(got.Withdrawn) != 0 {
		t.Fatalf("the stop was answered %+v (%t), want %s by F's own result, naming nothing; the bridge logged:\n%s", got, answered, stopNothing, s.r.log)
	}
}

// With the store stalled on a Stop's records, the loop drops F at its held cancelled row, F not
// started, as it drops F at Claude Code's held answer that removed it, whichever comes first
// (heldDrop). Claude Code writes F's cancelled state, then the result of a turn that names no input
// and was no interrupt's, then answers the cancel true; or it answers the cancel false, F not
// queued yet, and drops F at its dispatch with its cancelled state. Either way the drop at that row,
// with no turn run on F's step, ends the step, so the Stop is answered stopped at its margin, naming
// nothing, and F is withdrawn once the store records again, never handed over again. A bridge that
// takes the drop only from a true answer leaves the Stop to its bound in both orders.
func TestAStopInAStoreStallReadsTheDropAtTheFramesCancelledRow(t *testing.T) {
	for _, order := range []stallOrder{
		{"F's cancelled row, a result and the true answer", "cancelscript queued,line:F-queued,gate:start,cancelled,result:none:1,cancel:true,waitinterrupt", []string{"start"}},
		{"a false answer, then F dropped at its dispatch", "cancelscript line:F-queued,cancel:false,waitinterrupt,queued,cancelled", nil},
	} {
		t.Run(order.name, func(t *testing.T) {
			s := pressWhileTheStoreStalls(t, nil, order.script, order.gates...)
			s.stoppedAtMargin(t)
			s.release()
			s.withdrawnOnceTheStoreRecords(t)
		})
	}
}

// A Send a restart's failed read left owed, which a stop then targets with its intent to withdraw
// it, never runs after that stop. The journal stalls on the stop's records past its 1 s wait, so
// the stop presses with them pending, and a read of the restored transcript succeeds while the stop
// still waits for its result: the intent decides nothing yet, so the read leaves the Send held,
// neither withdrawn nor handed over again, though complete context loss (replayBar) holds. Once
// the turn's interrupted result shows the stop took, the next read withdraws the Send late. A
// bridge that knows the intent only once it is durable hands the Send over; one whose intent
// decides from the press withdraws it before the stop's outcome is known.
func TestAStopsIntentHoldsAnOwedSendWhoseReadSucceedsBeforeTheIntentIsDurable(t *testing.T) {
	r, files, clock := owedRestart(t)
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "e-result"), nil, 0o600) })
	w := r.idleWatch()
	e := r.dialInbox()
	e.writeLine(marked("e", cancelE, "cancelscript queued,started,init,waitinterrupt,gate:e-result,aborted:self"))
	turn := w.turnState("watch", true)
	r.waitFor("Claude Code to read E", func() bool { return r.writes(cancelE) == 1 })
	holding(files, true)
	stop := r.requestStop("stop", turn)
	intent := heldSyncWithin(t, r, files, JournalStopTarget, dispatchUUID)
	// The stop presses at pressBound with its records pending; the owed Send's next read comes
	// after it and succeeds, the intent still not durable and E's result still held back.
	clock.raise(owedReadSucceeds)
	r.waitInterrupts(1)
	r.owedReadEnds(2, false)
	r.logged("the stop that targeted it has not answered")
	if r.writes(dispatchUUID) != 0 || r.journalHolds(JournalWithdrawn, dispatchUUID) != nil {
		t.Fatalf("a read before the stop's outcome decided the owed Send:\n%+v", r.journal())
	}
	r.release("e-result")
	intent.free()
	freeHeldSyncs(files)
	if _, answered := stop.answerWithin(time.Second); !answered {
		t.Fatalf("the stop got no answer once its turn's result came; the bridge logged:\n%s", r.log)
	}
	clock.raise(owedReadSucceeds + 8*rereadDelay)
	owedNeverRuns(t, r)
}

// A stop that the bridge settles without sending its interrupt holds its intent for a Send a
// restart left owed as a pressed stop does where it stops the turn, so that Send never runs after
// it: a stop that comes while its step's frame X is being recorded withdraws X and ends the turn,
// and records the intent and holds it from then, so the owed Send's read, which succeeds after the
// stop, decides it withdrawn, late. A bridge that records the intent only at a press hands the Send
// over again. A stop deferred behind output the shim has not read, whose turn ends by its own
// result before the interrupt, did not take: it is answered nothing and records no intent, so the
// owed Send's read decides it as if no stop had come, handing it over once; a bridge that records the
// intent at that result withdraws it late. Such a stop may also reach its bound first: it did not
// take, so it targets nothing, and the owed Send's read hands it over once; a bridge that records the
// intent at that bound withdraws it late.
func TestAStopThatIsNeverPressedHoldsItsIntentForAnOwedSend(t *testing.T) {
	t.Run("its step's frame is being recorded", func(t *testing.T) {
		r, files, clock := owedRestart(t)
		w := r.idleWatch()
		holding(files, true)
		x := r.dialInbox()
		x.writeLine(marked("x", cancelE, "say X must not run"))
		handover := heldSyncWithin(t, r, files, JournalHandover, cancelE)
		turn := w.turnState("watch", true)
		stop := r.requestStop("stop", turn)
		r.logged("stop stop withdraws Envoy delivery x, whose handover record the journal has not made durable")
		// The read comes while the stop waits for X's withdrawal record: its intent decides nothing.
		clock.raise(owedReadSucceeds)
		r.owedReadEnds(2, false)
		r.logged("the stop that targeted it has not answered")
		handover.free()
		freeHeldSyncs(files)
		stop.stopAnswer("stop", "stopped", "dispatch-x")
		clock.raise(owedReadSucceeds + 8*rereadDelay)
		owedNeverRuns(t, r)
		if n := r.writes(cancelE); n != 0 {
			t.Fatalf("Claude Code read X, whose stop came while its handover was recorded, %d times", n)
		}
	})
	t.Run("the turn's own result comes before its interrupt", func(t *testing.T) {
		r, _, clock := owedRestart(t)
		w := r.idleWatch()
		f := r.dialInbox()
		f.writeLine(marked("f", cancelF, floodedTurn))
		turn := w.turnState("watch", true)
		stop := deferredStop(r, turn)
		stop.stopAnswer("stop", "nothing")
		clock.raise(owedReadSucceeds)
		r.owedReadEnds(2, false)
		within(t, r, "the owed Send handed over once more", func() bool { return r.writes(dispatchUUID) == 1 })
		if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(dispatchUUID) > 1 }) || r.journalHolds(JournalWithdrawn, dispatchUUID) != nil {
			t.Fatalf("the owed Send was written %d times, want once, or withdrawn by a stop that did not take:\n%+v", r.writes(dispatchUUID), r.journal())
		}
	})
	t.Run("its bound passes before its interrupt", func(t *testing.T) {
		r, _, clock, unreadable := owedRestartUnread(t)
		endsOnCleanup(t, r)
		w := r.idleWatch()
		// A prompt of the daemon's waits for no read of the transcript, which still fails.
		r.prompt("prompt", floodedTurn)
		turn := w.turnState("watch", true)
		stop := deferStop(r, turn)
		// The owed Send's read at owedReadSucceeds fails, so the stop's bound, just after it,
		// comes before the read that succeeds. That failed read is taken once the clock stands at
		// the bound, so the next comes 4 reread delays after the bound. The project goes only once
		// that failed read has ended, so the next one starts and is the first that can succeed.
		clock.raise(rereadDelay + stopBound)
		stop.stopAnswer("stop", "not_taken")
		r.owedWait(3, 4*rereadDelay)
		r.owedReadEnds(2, true)
		if err := os.RemoveAll(unreadable); err != nil {
			t.Fatal(err)
		}
		clock.raise(rereadDelay + stopBound + 4*rereadDelay)
		r.owedReadEnds(3, false)
		endFloodedTurn(r)
		within(t, r, "the owed Send handed over once more", func() bool { return r.writes(dispatchUUID) == 1 })
		if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(dispatchUUID) > 1 }) || r.journalHolds(JournalWithdrawn, dispatchUUID) != nil {
			t.Fatalf("the owed Send was written %d times, want once, or withdrawn:\n%+v", r.writes(dispatchUUID), r.journal())
		}
	})
}

// A stop that comes while its step's frame is being recorded withdraws that frame, which is never
// written to Claude Code (stopRecording). An agent's message there is answered not taken once the
// decision that Claude Code never took it is durable, behind the handover record, so its sender
// offers it again, and the stop is answered stopped, naming no Send: the rule that leaves a frame
// undecided holds only a frame the bridge wrote, which Claude Code may still take.
func TestAStopWhileAnAgentsFrameIsRecordedAnswersThatFrameNotTaken(t *testing.T) {
	files := &journalFiles{}
	files.holdSyncs(t)
	holding(files, false)
	r := startRigWith(t, readAhead, nil, func(cfg *Config) { cfg.journalFile = files.open }, "-p", "--session-id", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	w := r.idleWatch()
	holding(files, true)
	a := r.dialInbox()
	a.writeLine(InboxDelivery{ID: "a", UUID: agentUUID, Content: "say an agent's message", TakeReceipts: true})
	handover := heldSyncWithin(t, r, files, JournalHandover, agentUUID)
	turn := w.turnState("watch", true)
	stop := r.requestStop("stop", turn)
	r.logged("stop stop withdraws Envoy delivery a, whose handover record the journal has not made durable")
	handover.free()
	freeHeldSyncs(files)
	if err := a.conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	line, err := a.answers.ReadBytes('\n')
	var got stopWireAnswer
	if err != nil || json.Unmarshal(line, &got) != nil {
		t.Fatalf("the agent's line got no answer within 10s of the stop (%q, %v); the bridge logged:\n%s", line, err, r.log)
	}
	if got.ID != "a" || got.OK || got.Error != errNotTaken.Error() {
		t.Fatalf("the agent's line was answered %+v, want not taken", got)
	}
	stop.stopAnswer("stop", "stopped")
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(agentUUID) > 0 }) {
		t.Fatalf("Claude Code read the agent's message, whose stop came while its handover was recorded, %d times", r.writes(agentUUID))
	}
}

// An agent's message a stop withdrew while its handover was recorded is answered not taken, though
// its handover record becomes durable all the same: the frame never reached Claude Code, and the
// answer follows the durable decision that says so. After a crash its sender offers it again, and
// the next bridge hands it over once. Where a later turn of the killed bridge reached the model, a
// restart that judges the handover as one Claude Code may have taken finds that turn's response
// after it and leaves it undecided, so the offer is held undecided and the message never reaches
// the session. Where no later turn reached the model, such a restart hands the frame over itself,
// and the offer joins that hand-over.
func TestARestartHandsOverOnceAnAgentsFrameAStopAnsweredNotTaken(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()
	for _, later := range []bool{true, false} {
		t.Run(map[bool]string{true: "a later turn reached the model", false: "no later turn"}[later], func(t *testing.T) {
			files := &journalFiles{}
			files.holdSyncs(t)
			holding(files, false)
			extra := append([]string{"ANTHROPIC_BASE_URL=" + upstream.URL}, readAhead...)
			r := startRigWith(t, extra, nil, func(cfg *Config) { cfg.journalFile = files.open }, "-p", "--session-id", sessionID)
			t.Cleanup(func() { freeHeldSyncs(files) })
			w := r.idleWatch()
			holding(files, true)
			a := r.dialInbox()
			agent := InboxDelivery{ID: "a", UUID: agentUUID, Content: "say an agent's message", TakeReceipts: true}
			a.writeLine(agent)
			handover := heldSyncWithin(t, r, files, JournalHandover, agentUUID)
			stop := r.requestStop("stop", w.turnState("watch", true))
			r.logged("stop stop withdraws Envoy delivery a, whose handover record the journal has not made durable")
			handover.free()
			freeHeldSyncs(files)
			if got, ok := a.answerWithin(10 * time.Second); !ok || got.ID != "a" || got.OK || got.Error != errNotTaken.Error() {
				t.Fatalf("the agent's line was answered %+v (answered %t), want not taken; the bridge logged:\n%s", got, ok, r.log)
			}
			stop.stopAnswer("stop", "stopped")
			within(t, r, "the agent's handover record durable", func() bool { return r.journalHolds(JournalHandover, agentUUID) != nil })
			if later {
				send := r.dialInbox()
				send.writeLine(marked("send", dispatchUUID, "script queued,started,init,model,echo,assistant,completed,result:self:1"))
				r.takenOnceSynced(send, "send")
				handoverSeq := r.journalHolds(JournalHandover, agentUUID).Seq
				if !slices.ContainsFunc(r.journal(), func(record JournalRecord) bool { return record.Kind == JournalResponse && record.Seq > handoverSeq }) {
					t.Fatalf("the journal holds no model response after the agent's handover:\n%+v", r.journal())
				}
			}
			if n := r.writes(agentUUID); n != 0 {
				t.Fatalf("the killed bridge wrote the agent's message %d times, want never", n)
			}
			again := r.crashed(files, nil, nil)
			offer := again.dialInbox()
			offer.writeLine(agent)
			// An agent's message is answered taken on its line alone: only a person's Send owes a
			// settled line.
			if got, ok := offer.answerWithin(10 * time.Second); !ok || got.ID != "a" || !got.OK || got.Error != "" || got.Code != "" {
				t.Fatalf("after the restart the agent's offer was answered %+v (answered %t) within 10s, want taken; the bridge logged:\n%s", got, ok, again.log)
			}
			if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return again.writes(agentUUID) > 1 }) || again.writes(agentUUID) != 1 {
				t.Fatalf("after the restart Claude Code read the agent's message %d times, want once; the bridge logged:\n%s", again.writes(agentUUID), again.log)
			}
		})
	}
}

// An agent's message a stop withdrew while its handover was recorded is answered not taken only
// once the decision that Claude Code never took it is durable. Killed before that, the bridge has
// answered nothing, and the restart, finding no decision, judges the handover as it judges any an
// earlier bridge left undecided: with no later turn having reached the model, it hands the frame
// over itself, once. A bridge that answers first leaves a sender that offers the frame again while
// the restart may leave it undecided, and then nothing ever writes it.
func TestAnAgentsFrameIsAnsweredNotTakenOnlyOnceItsDecisionIsDurable(t *testing.T) {
	files := &journalFiles{}
	files.holdSyncs(t)
	holding(files, false)
	r := startRigWith(t, readAhead, nil, func(cfg *Config) { cfg.journalFile = files.open }, "-p", "--session-id", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	w := r.idleWatch()
	holding(files, true)
	a := r.dialInbox()
	a.writeLine(InboxDelivery{ID: "a", UUID: agentUUID, Content: "say an agent's message", TakeReceipts: true})
	handover := heldSyncWithin(t, r, files, JournalHandover, agentUUID)
	r.requestStop("stop", w.turnState("watch", true))
	r.logged("stop stop withdraws Envoy delivery a, whose handover record the journal has not made durable")
	handover.free()
	decision := heldSyncWithin(t, r, files, JournalDecided, agentUUID)
	if got, ok := a.answerWithin(300 * time.Millisecond); ok {
		t.Fatalf("the agent's line was answered %+v before its not-taken decision was durable", got)
	}
	again := r.crashed(files, nil, nil, decision)
	within(t, again, "the restart to hand the agent's frame over once more", func() bool {
		return strings.Contains(again.log.String(), "the restart hands attempt "+agentUUID+" over once more")
	})
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return again.writes(agentUUID) > 1 }) || again.writes(agentUUID) != 1 {
		t.Fatalf("after the restart Claude Code read the agent's message %d times, want once; the bridge logged:\n%s", again.writes(agentUUID), again.log)
	}
}

// A person's Send whose first attempt a UserPromptSubmit hook dropped is refused on that drop, so
// its client sends its next attempt under a UUID of its own; the journal holds the first attempt's
// handover. After a crash, Claude Code runs the Send once. A restart that judges that handover as
// one Claude Code may have taken finds no row of it and no model response after it, and hands it
// over once more, while the client's next attempt runs as well. The hook drops the Send only at
// Claude Code's first read of it, so every later read, the restarted Claude Code's among them,
// runs it.
func TestAPersonsSendDecidedNotTakenRunsOnceAcrossARestartAndItsNextAttempt(t *testing.T) {
	const script = "cancelscript once,queued,started,init,removed:dropped_by_hook,completed,result:other:1"
	line := func(uuid string) map[string]any {
		return map[string]any{"id": "dispatch-person", "uuid": uuid, "legacy_uuid": dispatchUUID, "message": "dispatch-person",
			"content": script, "take_receipts": true}
	}
	files := &journalFiles{}
	r := startRigWith(t, readAhead, nil, func(cfg *Config) { cfg.journalFile = files.open }, "-p", "--session-id", sessionID)
	first := r.dialInbox()
	first.writeLine(line(exactUUID))
	// The step ends with a result that does not name the line, which holds the marked line
	// undecided; the read after it finds the hook's removal, which refuses the attempt on the
	// receipts connection, the refusal its client sends the next attempt at.
	first.answeredUndecidedWithin("dispatch-person")
	within(t, r, "the first attempt refused on the hook's drop", func() bool {
		refused := r.journalHolds(JournalRefused, exactUUID)
		return refused != nil && refused.Drop == droppedByHook && r.journalHolds(JournalHandover, exactUUID) != nil
	})
	if take := r.journalHolds(JournalTake, exactUUID); take != nil {
		t.Fatalf("the journal holds a take of the dropped attempt: %+v", take)
	}
	if n := r.writes(exactUUID); n != 1 {
		t.Fatalf("the killed bridge wrote the first attempt %d times, want once", n)
	}
	// The restarted Claude Code starts with the first one's read of the message, so the hook's
	// drop does not come again.
	var played []string
	for _, l := range strings.Split(r.recorded(), "\n") {
		if strings.HasPrefix(l, "played ") {
			played = append(played, l+"\n")
		}
	}
	again := r.crashed(files, nil, func(cfg *Config) {
		if err := os.WriteFile(envValue(cfg.Env, "FAKE_CLAUDE_RECORD"), []byte(strings.Join(played, "")), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	next := again.dialInbox()
	next.writeLine(line(exactRetryUUID))
	if got, ok := next.answerWithin(10 * time.Second); !ok || got.ID != "dispatch-person" || !got.OK && got.Code != codeTakeUnrecorded {
		t.Fatalf("the next attempt was answered %+v (answered %t) within 10s, want taken; the bridge logged:\n%s", got, ok, again.log)
	}
	runs := func() int { return again.writes(exactUUID) + again.writes(exactRetryUUID) }
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return runs() > 1 }) || runs() != 1 {
		t.Fatalf("after the hook dropped its first attempt the restarted Claude Code read the Send %d times, want once; the restarted bridge logged:\n%s\nClaude Code read:\n%s",
			runs(), again.log, claudeRead(again.recorded()))
	}
}

// A stop whose turn ends by its own result, not interrupted, as the stop presses is answered
// nothing: it did not take, so its intent for a Send a restart left owed goes with that answer, and
// the owed Send's read that succeeds after it decides the Send as if no stop had come, handing it
// over once. A bridge whose intent applies at any result withdraws the Send late, with the stop's
// words, though the stop changed nothing.
func TestAStopAnsweredNothingDropsItsIntentForAnOwedSend(t *testing.T) {
	r, _, clock := owedRestart(t)
	w := r.idleWatch()
	e := r.dialInbox()
	e.writeLine(marked("e", cancelE, "cancelscript queued,started,init,echo,line:E-started,waitinterrupt,assistant,result:self:1,completed"))
	turn := w.turnState("watch", true)
	r.logged(notJSONLogged("E-started"))
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	stop.stopAnswer("stop", "nothing")
	clock.raise(owedReadSucceeds)
	r.owedReadEnds(2, false)
	within(t, r, "the owed Send handed over once more", func() bool { return r.writes(dispatchUUID) == 1 })
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(dispatchUUID) > 1 }) || r.journalHolds(JournalWithdrawn, dispatchUUID) != nil {
		t.Fatalf("the owed Send was written %d times, want once, or withdrawn by a stop that did not take:\n%+v", r.writes(dispatchUUID), r.journal())
	}
	if r.journalHolds(JournalReleased, dispatchUUID) == nil {
		t.Fatalf("the journal holds no released record of the intent a stop that did not take dropped, so a restart would withdraw the Send:\n%+v", r.journal())
	}
}

// A stop the turn's own result settles before its deferred interrupt took only where it stopped
// the turn, and only then withdraws each claude-envoy 7.3.0 card of a Send the bridge holds no
// attempt of that came before it, as a pressed stop does. A card queued once Dispatch's record
// showed no withdrawal would have been the next step of the turn the bridge stepped, so the stop
// stopped that turn: the card is answered withdrawn once its withdrawn record is durable, the stop
// is answered stopped naming its Send, and the Send never runs. A card held while Dispatch's record
// of its Send cannot be read is no next step: the turn ended by itself, so the stop is answered
// nothing and the card keeps its wait, and once the record reads with no withdrawal the card runs
// once, with no withdrawal recorded or posted. A bridge that withdraws cards only at a press answers
// the stop of the queued card nothing and leaves that card to run; one that lets a card the stop
// takes decide that it took answers the stop of the held card stopped, naming a card it withdraws.
func TestAStopSettledByItsTurnsOwnResultWithdrawsACardOnlyWhereItStoppedTheTurn(t *testing.T) {
	for _, queued := range []bool{false, true} {
		t.Run(map[bool]string{false: "held on Dispatch's read", true: "queued once read"}[queued], func(t *testing.T) {
			var readable atomic.Bool
			readable.Store(queued)
			held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead {
				if readable.Load() {
					return WithdrawalRead{}
				}
				return WithdrawalRead{Err: errors.New("Dispatch cannot be reached")}
			}}
			files, clock := &journalFiles{}, &stopClock{}
			r := cancelRig(t, clock, func(cfg *Config) { cfg.Held, cfg.journalFile = held, files.open })
			w := r.idleWatch()
			f := r.dialInbox()
			f.writeLine(marked("f", cancelF, floodedTurn))
			turn := w.turnState("watch", true)
			cards := r.dialInbox()
			cards.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say the card ran")))
			if queued {
				r.logged("Envoy delivery " + releasedCardEvent + " is a card of Dispatch message " + releasedCardMessage + ", which Dispatch records no stop withdrew")
			} else {
				r.logged("Envoy delivery " + releasedCardEvent + " is held: Dispatch's record of Dispatch message " + releasedCardMessage + " cannot be read")
			}
			stop := deferredStop(r, turn)
			if !queued {
				stop.stopAnswer("stop", "nothing")
				cards.noAnswer()
				readable.Store(true)
				clock.raise(rereadDelay)
				if got := cards.answer(); got != (InboxAnswer{ID: releasedCardEvent, OK: true}) {
					t.Fatalf("the card got %+v, want taken once Dispatch's record showed no withdrawal", got)
				}
				if n := r.writes(heldTag(releasedCardEvent)); n != 1 || r.journalHolds(JournalWithdrawn, heldTag(releasedCardEvent)) != nil ||
					slices.ContainsFunc(held.taken(), func(c heldCall) bool { return c.method == "WithdrawalReply" }) {
					t.Fatalf("Claude Code read the card %d times, want once, or a stop that did not take withdrew it: %+v\n%+v", n, held.taken(), r.journal())
				}
				return
			}
			stop.stopAnswer("stop", "stopped", releasedCardMessage)
			cards.withdrawnAnswer(releasedCardEvent)
			if !slices.ContainsFunc(r.journal(), func(record JournalRecord) bool {
				return record.Kind == JournalWithdrawn && record.DispatchMessageID == releasedCardMessage
			}) {
				t.Fatal("the stop named the card's Send with no withdrawn record of it in the journal")
			}
			if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return strings.Contains(claudeRead(r.recorded()), "the card ran") }) {
				t.Fatalf("Claude Code read the withdrawn card's Send:\n%s", claudeRead(r.recorded()))
			}
		})
	}
}

// A stop deferred behind output the shim has not read, whose bound passes before it could send its
// interrupt, did not take: it is answered not_taken, naming nothing, and leaves the queue as it
// was. A claude-envoy 7.3.0 card queued behind the turn once Dispatch's record showed no withdrawal
// is neither withdrawn nor posted: it runs once the turn ends. A bridge that withdraws the cards a
// press would have at such a stop's bound withdraws the card late and posts it.
func TestADeferredStopWhoseBoundPassesIsNotTakenAndLeavesTheQueue(t *testing.T) {
	held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}
	clock := &stopClock{}
	r := cancelRig(t, clock, func(cfg *Config) { cfg.Held = held })
	endsOnCleanup(t, r)
	w := r.idleWatch()
	f := r.dialInbox()
	f.writeLine(marked("f", cancelF, floodedTurn))
	turn := w.turnState("watch", true)
	cards := r.dialInbox()
	cards.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say the card ran")))
	r.logged("Envoy delivery " + releasedCardEvent + " is a card of Dispatch message " + releasedCardMessage + ", which Dispatch records no stop withdrew")
	stop := deferStop(r, turn)
	clock.raise(stopBound)
	stop.stopAnswer("stop", "not_taken")
	cards.noAnswer()
	endFloodedTurn(r)
	r.waitFor("Claude Code to read the card", func() bool { return r.writes(heldTag(releasedCardEvent)) == 1 })
	if slices.ContainsFunc(held.taken(), func(c heldCall) bool { return c.method == "WithdrawalReply" }) || r.journalHolds(JournalWithdrawn, heldTag(releasedCardEvent)) != nil {
		t.Fatalf("a stop that did not take withdrew the card: %+v\n%+v", held.taken(), r.journal())
	}
}

// owedReadSucceeds is the time on the clock of an owedRestart at which the owed Send's third read
// of the restored transcript, its second for the owed mark and the first of a readable transcript,
// comes.
const owedReadSucceeds = rereadDelay + 2*rereadDelay

// owedRestart starts a bridge whose restart leaves the Send of dispatchUUID owed: two reads of the
// restored transcript fail, and the transcript is readable from then on, so the Send's next read,
// at owedReadSucceeds on the clock, succeeds. Every sync of files goes through until held.
func owedRestart(t *testing.T) (*rig, *journalFiles, *stopClock) {
	t.Helper()
	r, files, clock, unreadable := owedRestartUnread(t)
	if err := os.RemoveAll(unreadable); err != nil {
		t.Fatal(err)
	}
	return r, files, clock
}

// owedRestartUnread is owedRestart with the transcript left unreadable until the caller removes
// unreadable. The first read for the owed mark has ended, and the second waits for the clock.
func owedRestartUnread(t *testing.T) (r *rig, files *journalFiles, clock *stopClock, unreadable string) {
	t.Helper()
	seed, _ := earlierHandover(t, []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}}, nil, nil)
	files, clock = &journalFiles{}, &stopClock{}
	files.holdSyncs(t)
	holding(files, false)
	r = startRigWith(t, readAhead, clock, func(cfg *Config) {
		cfg.journalFile = files.open
		// A directory where the transcript file goes fails every read of it.
		unreadable = filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "unreadable")
		if err := os.MkdirAll(filepath.Join(unreadable, sessionID+".jsonl"), 0o700); err != nil {
			t.Fatal(err)
		}
		seedJournal(t, *cfg, seed)
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	send := r.dialInbox()
	send.writeLine(marked("send", dispatchUUID, sendScript))
	send.refusedAs("send", codeTranscriptUnread)
	within(t, r, "the owed mark", func() bool { return r.journalHolds(JournalOwed, dispatchUUID) != nil })
	r.owedWait(1, rereadDelay)
	clock.raise(rereadDelay)
	r.owedReadEnds(1, true)
	r.owedWait(2, 2*rereadDelay)
	return r, files, clock, unreadable
}

// owedNeverRuns fails t where Claude Code reads the owed Send of an owedRestart, or the journal
// never holds its late withdrawal.
func owedNeverRuns(t *testing.T, r *rig) {
	t.Helper()
	if testwait.Holds(2*time.Second, 5*time.Millisecond, func() bool { return r.writes(dispatchUUID) != 0 }) {
		t.Fatalf("Claude Code read the owed Send the stop targeted:\n%s", claudeRead(r.recorded()))
	}
	r.waitFor("the late withdrawal", func() bool { return r.journalHolds(JournalWithdrawn, dispatchUUID) != nil })
}

// floodedTurn is a script whose turn writes floodBurst tool calls in one line, so the bridge queues
// more frames for the shim than the shim takes before it reads them and stops reading Claude Code's
// output (framesHighWater). Once the test releases own-result it writes half of its own result,
// and the rest once the test releases result-end (splitresult), recording "flooded 0" once every
// line is written.
var floodedTurn = fmt.Sprintf("cancelscript queued,started,init,echo,burst:%d,gate:own-result,splitresult:result-end,completed,flood:0", floodBurst)

// floodBurst is how many tool calls a floodedTurn makes. The rig's reader takes up to the 100
// frames its channel holds before the test reads them, so the bridge still holds framesHighWater
// of the burst's frames for the shim past them.
const floodBurst = 3 * framesHighWater

// deferredStop requests a stop of turn while the shim has not read the frames of a floodedTurn,
// so the stop waits for Claude Code's output (deferStop), then has the turn end on its own
// (endFloodedTurn): the bridge reads that result before it could send the stop's interrupt.
func deferredStop(r *rig, turn string) *inboxClient {
	r.t.Helper()
	stop := deferStop(r, turn)
	endFloodedTurn(r)
	return stop
}

// deferStop requests a stop of turn while the shim has not read the frames of a floodedTurn, so
// the stop waits for Claude Code's output. The bridge logs that its output waits only once it has
// queued the whole burst, one line, and the shim stays framesHighWater behind until the test reads
// the burst's frames, so the stop comes while the bridge reads none of Claude Code's output.
func deferStop(r *rig, turn string) *inboxClient {
	r.t.Helper()
	r.logged("Claude Code's output waits until it reads them")
	stop := r.requestStop("stop", turn)
	r.logged("stop stop waits for Claude Code's output")
	return stop
}

// endFloodedTurn has a floodedTurn write half of its own result and the shim read every frame of
// its burst, so the bridge, caught up with the shim, holds half a line that no channel offers its
// loop and still holds back a deferred stop's interrupt. The rest of the result then ends the turn,
// and Claude Code reads no interrupt.
func endFloodedTurn(r *rig) {
	r.t.Helper()
	r.release("own-result")
	r.waitFor("Claude Code to write half its turn's result", func() bool { return strings.Contains(r.recorded(), "half a result") })
	for tools := 0; tools < floodBurst; {
		if r.nextWithSummaries()["type"] == "tool_execution_start" {
			tools++
		}
	}
	// The loop has answered the shim's request with the shim caught up, so it has judged the stop.
	if !r.state("judged") {
		r.t.Fatal("the turn ended before the rest of its result was written")
	}
	r.release("result-end")
	r.waitFor("Claude Code to write its turn's result", func() bool { return strings.Contains(r.recorded(), "flooded 0") })
	for r.nextWithSummaries()["type"] != "agent_end" {
	}
	r.expectInterrupts(0)
}

// endsOnCleanup has a floodedTurn of r that a failed test leaves running write its result at the
// test's cleanup, before the rig waits for the bridge to end.
func endsOnCleanup(t *testing.T, r *rig) {
	t.Cleanup(func() {
		for _, gate := range []string{"own-result", "result-end"} {
			_ = os.WriteFile(filepath.Join(filepath.Dir(r.record), gate), nil, 0o600)
		}
	})
}

// A stop pressed with its records pending, settled from held lines while a withdrawal record of it
// is pending, answers at its margin, 500 ms before its bound. A claude-envoy 7.3.0 card waits on
// Dispatch's read, so the stop withdraws it in the batch it makes durable before its interrupt, and
// the store stalls on that batch. The stop presses at pressBound with it pending, and the interrupt
// ends F's turn, whose result, held behind the stalled batch, settles the stop (settleHeld), which
// then waits for the card's withdrawal record and for the loop to act on those lines, past its
// margin. At that margin it is answered stopped, naming nothing, since no withdrawal of it is
// durable. Once the store takes the batch the card is answered withdrawn, its Send's withdrawal is
// posted to Dispatch, which no answer told, and the Send never runs. A bridge that waits for that
// record until its bound answers past the margin, and one that waits on a bound or a margin that
// already fired answers only once the store confirms the batch.
func TestAStopWhoseMarginPassesWhileItSettlesWithARecordPendingAnswersAtItsMargin(t *testing.T) {
	held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead {
		return WithdrawalRead{Err: errors.New("Dispatch cannot be reached")}
	}}
	clock := &stopClock{}
	sink := &stopStallStore{kind: JournalWithdrawn, entered: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(sink.release) })
	t.Cleanup(release)
	r := cancelRig(t, clock, func(cfg *Config) { cfg.Held, cfg.JournalSink = held, sink })
	w := r.idleWatch()
	cards := r.dialInbox()
	cards.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say must not run")))
	r.logged("Envoy delivery " + releasedCardEvent + " is held: Dispatch's record of Dispatch message " + releasedCardMessage + " cannot be read")
	fc := r.dialInbox()
	fc.writeLine(marked("f", cancelF, "cancelscript queued,started,init,echo,line:F-started,waitinterrupt,aborted:self"))
	turn := w.turnState("watch", true)
	r.logged(notJSONLogged("F-started"))
	stop := r.requestStop("stop", turn)
	testwait.Receive(t, "the store to hold the stop's records", sink.entered)
	clock.raise(pressBound)
	r.waitInterrupts(1)
	r.logged("stop stop answers once the journal holds what it withdraws durable")
	stop.noAnswer()
	clock.raise(stopMargin)
	got, answered := stop.answerWithin(time.Second)
	if !answered {
		t.Fatalf("the stop got no answer within 1 s of its margin, its withdrawal record still pending; the bridge logged:\n%s", r.log)
	}
	if got.ID != "stop" || !got.OK || got.Outcome != "stopped" || got.Withdrawn == nil || len(got.Withdrawn) != 0 {
		t.Fatalf("the stop was answered %+v at its margin, want stopped naming nothing", got)
	}
	cards.noAnswer()
	release()
	cards.withdrawnAnswer(releasedCardEvent)
	r.reported(held, heldCall{method: "WithdrawalReply", message: releasedCardMessage, why: "withdrawn by a stop of turn " + turn})
	r.takenOnceSynced(fc, "f")
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return strings.Contains(claudeRead(r.recorded()), "must not run") }) {
		t.Fatalf("Claude Code read the withdrawn card's Send:\n%s", claudeRead(r.recorded()))
	}
}

// A stop that settles at its bound as at the result of the turn it stopped (stoppedAnotherTurn)
// answers at that bound, naming the Sends it withdrew at once and none whose withdrawal record is
// still pending. F waits queued behind Claude Code's
// own turn on the stop's cancel, which Claude Code holds. G, a marked line of a person's Send never
// handed over, and H, claude-envoy 7.3.0's line of another Send, wait in the bridge's queue. The
// interrupt aborts that turn, and at its bound the stop settles as at that turn's result
// (stoppedAnotherTurn): it withdraws G at once, since G's plugin keeps the withdrawal itself, and H
// only once the journal, which has no store, holds H's withdrawal durable (recordsFirst), while its
// syncs are held. The stop is answered at once, stopped, naming G alone; once the sync completes H
// is withdrawn, unnamed, its withdrawal is posted to Dispatch, and neither runs. A bridge that waits
// on the bound that already fired answers only once the sync completes; one that leaves G out of
// that answer, or names H in it, tells the person of a withdrawal that is not what happened.
func TestAStopSettledAtItsBoundAsAtTheTurnItStoppedAnswersWithAWithdrawalPending(t *testing.T) {
	const hMessage = "7a1f3c5e-2b4d-4e6f-8a9b-0c1d2e3f4a5b"
	held, files, clock := &fakeHeld{}, &journalFiles{}, &stopClock{}
	files.holdSyncs(t)
	holding(files, false)
	r := cancelRig(t, clock, func(cfg *Config) { cfg.Held, cfg.journalFile = held, files.open })
	t.Cleanup(func() { freeHeldSyncs(files) })
	_, turn, fc := queueBehindOwnTurn(t, r, marked("f", cancelF, "cancelscript queued,init,line:F-queued,cancel:hold,waitinterrupt,aborted,gate:late-cancel,answercancel"))
	g := r.dialInbox()
	g.writeLine(marked("g", cancelG, "say G must not run"))
	r.logged("Envoy delivery g waits for the next step")
	h := r.dialInbox()
	h.writeLine(releasedSendLine(hMessage, "say H must not run"))
	r.logged("Envoy delivery " + hMessage + " waits for the next step")
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	cancelledBeforeInterrupt(t, r, cancelF)
	r.logged("another turn's result")
	stop.noAnswer()
	holding(files, true)
	clock.raise(stopBound)
	got, answered := stop.answerWithin(time.Second)
	if !answered {
		t.Fatalf("the stop got no answer within 1 s of its bound, H's withdrawal record still pending; the bridge logged:\n%s", r.log)
	}
	if got.ID != "stop" || !got.OK || got.Outcome != "stopped" || !slices.Equal(got.Withdrawn, []string{"dispatch-g"}) {
		t.Fatalf("the stop was answered %+v at its bound, want stopped naming G's Send dispatch-g alone, not H's %s, whose record is pending", got, hMessage)
	}
	withdrawn := "withdrawn by a stop of turn " + turn
	g.deliveryAnswer("g", withdrawn, "withdrawn")
	sync := heldSyncWithin(t, r, files, JournalWithdrawn, heldTag(hMessage))
	h.noAnswer()
	holding(files, false)
	sync.free()
	h.deliveryAnswer(hMessage, withdrawn, "withdrawn")
	r.reported(held, heldCall{method: "WithdrawalReply", message: hMessage, why: withdrawn})
	r.release("late-cancel")
	fc.deliveryAnswer("f", withdrawn, "withdrawn")
	runsNext(t, r)
	if g, h := r.writes(cancelG), r.writes(heldTag(hMessage)); g != 0 || h != 0 {
		t.Fatalf("the bridge wrote G %d times and H %d times, want never:\n%s", g, h, claudeRead(r.recorded()))
	}
}

// A stop whose interrupt Claude Code answered, and whose step has no result by its bound, did not
// take, so its intent for a Send a restart left owed goes with its not_taken answer: the owed
// Send's next read that succeeds decides it as if no stop had come, and hands it over once, after
// the turn, and nothing withdraws it; so does a restart after that answer, which reads the
// released record. A bridge that keeps the intent withdraws the Send late.
func TestAStopWithNoResultByItsBoundDropsItsIntentForAnOwedSend(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(map[bool]string{false: "the next read", true: "a restart"}[restart], func(t *testing.T) {
			r, files, clock, unreadable := owedRestartUnread(t)
			t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "no-result"), nil, 0o600) })
			w := r.idleWatch()
			r.prompt("prompt", "cancelscript queued,started,init,echo,line:P-started,waitinterrupt,gate:no-result,aborted:self")
			turn := w.turnState("watch", true)
			// After the step's init, so the stop's one interrupt is never sent again at that init.
			r.logged(notJSONLogged("P-started"))
			stop := r.requestStop("stop", turn)
			r.waitInterrupts(1)
			r.waitFor("the stop's intent for the owed Send", func() bool { return r.journalHolds(JournalStopTarget, dispatchUUID) != nil })
			// The owed Send's read at owedReadSucceeds fails, so the stop's bound comes before the
			// read that succeeds, 4 reread delays after the bound. The project goes only once that
			// failed read has ended, so the next is the first that can succeed.
			clock.raise(rereadDelay + stopBound)
			stop.stopAnswer("stop", "not_taken")
			r.waitFor("the stop's intent dropped", func() bool { return r.journalHolds(JournalReleased, dispatchUUID) != nil })
			r.owedReadEnds(2, true)
			if err := os.RemoveAll(unreadable); err != nil {
				t.Fatal(err)
			}
			at := r
			if restart {
				at = r.crashed(files, nil, nil)
			} else {
				r.owedWait(3, 4*rereadDelay)
				clock.raise(rereadDelay + stopBound + 4*rereadDelay)
				r.owedReadEnds(3, false)
				r.release("no-result")
			}
			within(t, at, "the owed Send handed over once more", func() bool { return at.writes(dispatchUUID) == 1 })
			if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return at.writes(dispatchUUID) > 1 }) || at.journalHolds(JournalWithdrawn, dispatchUUID) != nil {
				t.Fatalf("the owed Send was written %d times, want once, or withdrawn:\n%+v", at.writes(dispatchUUID), at.journal())
			}
		})
	}
}

// A stop that did not take leaves another stop's intent standing. Stop p1 stops its turn while a
// Send a restart left owed waits for a read that succeeds, so p1's intent to withdraw that Send
// applies; a later turn's stop p2 has no result by its bound and drops what it recorded. p2 neither
// targets the owed Send nor releases it, so the read that then succeeds withdraws the Send late,
// under p1's intent, and it never runs. A bridge that releases every Send p2 found owed voids p1's
// intent, and the read hands the Send over after p1's stopped answer.
func TestAStopThatDidNotTakeLeavesAnotherStopsIntentStanding(t *testing.T) {
	r, _, clock, unreadable := owedRestartUnread(t)
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "no-result"), nil, 0o600) })
	w := r.idleWatch()
	r.prompt("first", "cancelscript queued,started,init,echo,line:P-started,waitinterrupt,aborted:self")
	first := w.turnState("watch", true)
	r.logged(notJSONLogged("P-started"))
	took := r.requestStop("took", first)
	r.waitInterrupts(1)
	took.stopAnswer("took", "stopped")
	r.expect("agent_start", nil)
	r.endPrompt("first", true)
	w.turnState("watch", false)
	r.prompt("second", "cancelscript queued,started,init,echo,line:Q-started,waitinterrupt,gate:no-result,aborted:self")
	second := w.turnState("watch", true)
	r.logged(notJSONLogged("Q-started"))
	untaken := r.requestStop("untaken", second)
	r.waitFor("Claude Code to read the second stop's interrupt", func() bool { return r.interruptCount() >= 2 })
	// The owed Send's read at owedReadSucceeds fails, so the second stop's bound comes before the
	// read that succeeds, 4 reread delays after the bound. The project goes only once that failed
	// read has ended, so the next is the first that can succeed.
	clock.raise(rereadDelay + stopBound)
	untaken.stopAnswer("untaken", "not_taken")
	r.owedWait(3, 4*rereadDelay)
	r.owedReadEnds(2, true)
	if err := os.RemoveAll(unreadable); err != nil {
		t.Fatal(err)
	}
	clock.raise(rereadDelay + stopBound + 4*rereadDelay)
	r.owedReadEnds(3, false)
	r.release("no-result")
	if testwait.Holds(2*time.Second, 5*time.Millisecond, func() bool { return r.writes(dispatchUUID) != 0 }) {
		t.Fatalf("Claude Code read the owed Send a stop that took meant to withdraw:\n%s", claudeRead(r.recorded()))
	}
	within(t, r, "the owed Send's late withdrawal", func() bool { return r.journalHolds(JournalWithdrawn, dispatchUUID) != nil })
	if got := r.journalHolds(JournalWithdrawn, dispatchUUID).Reason; got != "withdrawn by a stop of turn "+first {
		t.Fatalf("the owed Send was withdrawn with %q, want the words of the stop that took", got)
	}
}

// A released record undoes only what its own stop recorded: an intent or a withdrawal whose
// record names the same stop (JournalRecord.Stop). Every stop of one turn gives the same words, so
// each row's records carry the same words. An open that reads a stop's intent and provisional
// withdrawal for an attempt, and then a released record of that attempt by another stop of the
// turn, keeps both and confirms the withdrawal (standingWithdrawals); a released record of the same
// stop voids both. A bridge that matches a release to what it undoes by the stop's words voids both
// in the first row.
func TestAReleasedRecordUndoesOnlyItsOwnStopsRecords(t *testing.T) {
	const words = "withdrawn by a stop of turn turn-1"
	a := JournalAttempt{ID: "send", UUID: dispatchUUID}
	for _, row := range []struct {
		name             string
		placed, released string
		stands           bool
	}{
		{name: "another stop's release", placed: "took", released: "untaken", stands: true},
		{name: "the same stop's release", placed: "took", released: "took"},
	} {
		t.Run(row.name, func(t *testing.T) {
			b := &bridge{}
			records := []JournalRecord{
				{Kind: JournalStopTarget, ID: a.ID, UUID: a.UUID, DispatchMessageID: "dispatch-send", Stop: row.placed, Reason: words},
				{Kind: JournalWithdrawn, ID: a.ID, UUID: a.UUID, DispatchMessageID: "dispatch-send", Stop: row.placed, Reason: words, Provisional: true},
				{Kind: JournalReleased, ID: a.ID, UUID: a.UUID, DispatchMessageID: "dispatch-send", Stop: row.released, Reason: words},
			}
			b.indexJournal(records)
			_, withdrawn := b.withdrawnSends["dispatch-send"]
			if s := b.attempts[a]; (s.stopTarget != nil) != row.stands || s.withdrawn != row.stands || withdrawn != row.stands {
				t.Fatalf("after a release by stop %q the intent stands %t, the attempt is withdrawn %t and the Send %t, want each %t",
					row.released, s.stopTarget != nil, s.withdrawn, withdrawn, row.stands)
			}
			var want []JournalRecord
			if row.stands {
				want = []JournalRecord{{Kind: JournalWithdrawn, ID: a.ID, UUID: a.UUID, DispatchMessageID: "dispatch-send", Stop: row.placed, Reason: words}}
			}
			if got := b.standingWithdrawals(records); !reflect.DeepEqual(got, want) {
				t.Fatalf("the open confirms the withdrawals %+v, want %+v", got, want)
			}
		})
	}
}

// After a restart, before any read of the transcript has succeeded, a stop records its intent for
// a claude-envoy 7.3.0 card queued once Dispatch's record showed no withdrawal (cardIntents). Where
// its step has no result by its bound, the stop did not take, and the intent goes with its
// not_taken answer: the first good read decides the card as any card, answering it taken where the
// transcript holds its Send's row, and handing it over once where it holds none. A bridge that keeps
// the intent withdraws the card late, telling the person to send again a Send that may have run.
func TestAStopWithNoResultByItsBoundLeavesACardToTheFirstGoodRead(t *testing.T) {
	for _, ran := range []bool{false, true} {
		t.Run(map[bool]string{false: "no row", true: "the transcript holds its Send's row"}[ran], func(t *testing.T) {
			held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}
			files, clock := &journalFiles{}, &stopClock{}
			var unreadable string
			r := heldRig(t, held, files, clock, nil, func(config string) {
				if ran {
					writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), nativeRow(heldTag(releasedCardMessage)))
				}
				// A directory where the transcript file goes fails every read of it.
				unreadable = filepath.Join(config, "projects", "unreadable")
				if err := os.MkdirAll(filepath.Join(unreadable, sessionID+".jsonl"), 0o700); err != nil {
					t.Fatal(err)
				}
			})
			t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "no-result"), nil, 0o600) })
			w := r.idleWatch()
			r.prompt("prompt", "cancelscript queued,started,init,echo,line:P-started,waitinterrupt,gate:no-result,aborted:self")
			turn := w.turnState("watch", true)
			r.logged(notJSONLogged("P-started"))
			cards := r.dialInbox()
			cards.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say the card ran")))
			r.logged("Envoy delivery " + releasedCardEvent + " is a card of Dispatch message " + releasedCardMessage + ", which Dispatch records no stop withdrew")
			stop := r.requestStop("stop", turn)
			r.waitInterrupts(1)
			r.waitFor("the stop's intent for the card", func() bool { return r.journalHolds(JournalStopTarget, heldTag(releasedCardEvent)) != nil })
			clock.raise(stopBound)
			stop.stopAnswer("stop", "not_taken")
			cards.noAnswer()
			if err := os.RemoveAll(unreadable); err != nil {
				t.Fatal(err)
			}
			clock.raise(stopBound + 10*rereadDelay)
			r.release("no-result")
			if ran {
				if got := cards.answer(); got != (InboxAnswer{ID: releasedCardEvent, OK: true}) {
					t.Fatalf("the card got %+v, want taken: the transcript holds its Send's row", got)
				}
				if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(heldTag(releasedCardEvent)) != 0 }) {
					t.Fatalf("Claude Code read the card of a Send that ran:\n%s", claudeRead(r.recorded()))
				}
			} else {
				within(t, r, "Claude Code to read the card once", func() bool { return r.writes(heldTag(releasedCardEvent)) == 1 })
			}
			if slices.ContainsFunc(held.taken(), func(c heldCall) bool { return c.method == "WithdrawalReply" }) || r.journalHolds(JournalWithdrawn, heldTag(releasedCardEvent)) != nil {
				t.Fatalf("a stop that did not take withdrew the card: %+v\n%+v", held.taken(), r.journal())
			}
		})
	}
}

// A stop's intent for a claude-envoy 7.3.0 card, recorded before any read of the transcript had
// succeeded (cardIntents), decides nothing while the stop waits: the first good read lands before
// the stop's bound, while its turn still runs, and the card is neither answered, withdrawn nor
// handed over. The stop then has no result by its bound and drops its intent, so the card runs
// once, as any card, with no withdrawal recorded or posted. A bridge that decides a targeted card at
// that read withdraws it while the stop may still give it back.
func TestAStopsCardIntentDecidesNothingDuringItsWait(t *testing.T) {
	held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}
	files, clock := &journalFiles{}, &stopClock{}
	var unreadable string
	r := heldRig(t, held, files, clock, nil, func(config string) {
		// A directory where the transcript file goes fails every read of it.
		unreadable = filepath.Join(config, "projects", "unreadable")
		if err := os.MkdirAll(filepath.Join(unreadable, sessionID+".jsonl"), 0o700); err != nil {
			t.Fatal(err)
		}
	})
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "no-result"), nil, 0o600) })
	w := r.idleWatch()
	r.prompt("prompt", "cancelscript queued,started,init,echo,line:P-started,waitinterrupt,gate:no-result,aborted:self")
	turn := w.turnState("watch", true)
	r.logged(notJSONLogged("P-started"))
	cards := r.dialInbox()
	cards.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say the card ran")))
	r.logged("Envoy delivery " + releasedCardEvent + " is a card of Dispatch message " + releasedCardMessage + ", which Dispatch records no stop withdrew")
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.waitFor("the stop's intent for the card", func() bool { return r.journalHolds(JournalStopTarget, heldTag(releasedCardEvent)) != nil })
	if err := os.RemoveAll(unreadable); err != nil {
		t.Fatal(err)
	}
	clock.raise(stopBound - time.Nanosecond)
	within(t, r, "a read of the native transcript that succeeds", func() bool { return strings.Contains(r.log.String(), "bytes of the native transcript in") })
	cards.noAnswer()
	if r.journalHolds(JournalWithdrawn, heldTag(releasedCardEvent)) != nil || r.writes(heldTag(releasedCardEvent)) != 0 {
		t.Fatalf("a read during the stop's wait decided the card it meant to withdraw:\n%+v", r.journal())
	}
	clock.raise(stopBound)
	stop.stopAnswer("stop", "not_taken")
	r.release("no-result")
	within(t, r, "Claude Code to read the card once", func() bool { return r.writes(heldTag(releasedCardEvent)) == 1 })
	if slices.ContainsFunc(held.taken(), func(c heldCall) bool { return c.method == "WithdrawalReply" }) || r.journalHolds(JournalWithdrawn, heldTag(releasedCardEvent)) != nil {
		t.Fatalf("a stop that did not take withdrew the card: %+v\n%+v", held.taken(), r.journal())
	}
}

// rehanded is a person's Send of the current claude-envoy, whose line is marked rehand_uuid: the
// plugin can take it handed over again under a row id of the bridge's own.
func rehanded(id, uuid, content string) map[string]any {
	line := marked(id, uuid, content)
	line["rehand_uuid"] = true
	return line
}

// rehandReceipts opens the receipts connection the current claude-envoy opens, whose opening line
// lists the transcript_unread and rehand lines it reads.
func (r *rig) rehandReceipts(id string) *inboxClient {
	r.t.Helper()
	c := r.dialInbox()
	c.writeLine(map[string]any{"kind": "receipts", "id": id, "reads": []string{codeTranscriptUnread, "rehand"}})
	return c
}

// wireLine is a line the bridge writes the plugin, an answer or a receipts line, as the plugin
// reads it.
type wireLine struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	UUID    string `json:"uuid"`
	RowUUID string `json:"row_uuid"`
	OK      bool   `json:"ok"`
	Code    string `json:"code"`
	Error   string `json:"error"`
	Drop    string `json:"drop"`
}

// lineFor is c's next line, which must come within five seconds, a bound far past the milliseconds
// the bridge takes, so a bridge that never writes it fails at once; what names it in that failure.
func (c *inboxClient) lineFor(what string) wireLine {
	c.t.Helper()
	if err := c.conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		c.t.Fatal(err)
	}
	data, err := c.answers.ReadBytes('\n')
	if err != nil {
		c.t.Fatalf("no line within 5s for %s: %q, %v", what, data, err)
	}
	var line wireLine
	if err := json.Unmarshal(data, &line); err != nil {
		c.t.Fatalf("the bridge wrote %q for %s: %v", data, what, err)
	}
	return line
}

// rehandLine reads c's receipts lines, past every other one, until the rehand line of the Send id,
// uuid, and answers the row id it names, which must be none of the Send's own.
func (c *inboxClient) rehandLine(id, uuid string) string {
	c.t.Helper()
	for {
		line := c.lineFor("the rehand line of " + id)
		if line.Kind != "rehand" {
			continue
		}
		if line.ID != id || line.UUID != uuid || line.RowUUID == "" || line.RowUUID == uuid {
			c.t.Fatalf("the rehand line %+v, want one of %s/%s that names a row id of its own", line, id, uuid)
		}
		return line.RowUUID
	}
}

// handedAgain reads the rehand line of the Send id, uuid, on receipts, holds that Claude Code read
// nothing under the row id it names, and acknowledges it, as the plugin does once its turn file
// holds that id. It answers the row id.
func handedAgain(t *testing.T, r *rig, receipts *inboxClient, id, uuid string) string {
	t.Helper()
	row := receipts.rehandLine(id, uuid)
	if n := r.writes(row); n != 0 {
		t.Fatalf("Claude Code read %s under row %s %d times before the plugin acknowledged that row:\n%s", id, row, n, claudeRead(r.recorded()))
	}
	receipts.writeLine(map[string]string{"kind": "ack", "id": id, "uuid": uuid, "of": "rehand"})
	return row
}

// takenUnder reads the answer to the person's Send id on inbox as the plugin takes a take under
// row: taken naming row, or take_unrecorded, and either way then its settled line naming row on
// receipts (settledUnder).
func takenUnder(t *testing.T, r *rig, inbox, receipts *inboxClient, id, row string) {
	t.Helper()
	if got := inbox.lineFor("the answer of " + id); got.ID != id || !(got.OK && got.RowUUID == row || !got.OK && got.Code == codeTakeUnrecorded) {
		t.Fatalf("%s got %+v, want taken naming row %s or %s, and then its settled line naming it; the bridge logged:\n%s", id, got, row, codeTakeUnrecorded, r.log)
	}
	settledUnder(t, r, receipts, id, row)
}

// agentTaken reads the answer to the agent's message id on inbox as the plugin takes it: taken
// naming no row, which owes no settled line (syncAnswered), or take_unrecorded and then its settled
// line on receipts (settledUnder).
func agentTaken(t *testing.T, r *rig, inbox, receipts *inboxClient, id string) {
	t.Helper()
	switch got := inbox.lineFor("the answer of " + id); {
	case got.ID == id && got.OK && got.RowUUID == "":
	case got.ID == id && !got.OK && got.Code == codeTakeUnrecorded:
		settledUnder(t, r, receipts, id, "")
	default:
		t.Fatalf("%s got %+v, want taken naming no row, or %s and then its settled line; the bridge logged:\n%s", id, got, codeTakeUnrecorded, r.log)
	}
}

// settledUnder reads receipts, past every other line, until the settled line of the Send id, which
// must name row, and acknowledges it.
func settledUnder(t *testing.T, r *rig, receipts *inboxClient, id, row string) {
	t.Helper()
	for {
		line := receipts.lineFor("the settled line of " + id)
		if line.Kind != JournalAckSettled || line.ID != id {
			continue
		}
		if line.RowUUID != row {
			t.Fatalf("the settled line of %s is %+v, want it to name row %s; the bridge logged:\n%s", id, line, row, r.log)
		}
		receipts.writeLine(map[string]string{"kind": "ack", "id": id, "uuid": line.UUID, "of": JournalAckSettled})
		return
	}
}

// ranOnceUnder fails t unless Claude Code's transcript holds one row of the Send uuid, under row, the
// row id the bridge handed it over again under, and none under uuid itself.
func ranOnceUnder(t *testing.T, r *rig, uuid, row string) {
	t.Helper()
	if own, again := ownRows(t, rigTranscript(r), uuid), ownRows(t, rigTranscript(r), row); own != 0 || again != 1 {
		t.Fatalf("Claude Code's transcript holds %d rows of the Send under its own uuid and %d under row %s, want none and one", own, again, row)
	}
}

// restoredFrom has the next bridge of r's session start from a restore of r's transcript as it is
// now.
func restoredFrom(t *testing.T, r *rig) func(*Config) {
	t.Helper()
	rows, err := os.ReadFile(rigTranscript(r))
	if err != nil {
		t.Fatal(err)
	}
	return func(cfg *Config) {
		writeRestored(t, filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl"), string(rows))
	}
}

// droppedAtCancel is the ways Claude Code drops F, a frame the bridge handed over that it holds
// queued behind a turn of its own, at a stop's cancel, where the turn has no result by the stop's
// bound: each script plays F's first read, and a plain turn of F each later read (once), and after
// is the gates the test releases once the stop is answered.
var droppedAtCancel = []struct {
	name   string
	script string
	after  []string
}{
	{name: "cancelled before the bound", script: "cancelscript once,queued,init,line:F-queued,cancel:true,waitinterrupt,gate:no-result,aborted",
		after: []string{"no-result"}},
	{name: "cancelled after the bound", script: "cancelscript once,queued,init,line:F-queued,cancel:hold,waitinterrupt,gate:late-cancel,answercancel,gate:no-result,aborted",
		after: []string{"late-cancel", "no-result"}},
	{name: "cancel false, dropped unstarted after the bound", script: "cancelscript once,queued,init,line:F-queued,cancel:false,waitinterrupt,gate:late-cancel,cancelled,gate:no-result,aborted",
		after: []string{"late-cancel", "no-result"}},
	{name: "cancel false, dropped unstarted after the result", script: "cancelscript once,queued,init,line:F-queued,cancel:false,waitinterrupt,gate:no-result,aborted,cancelled",
		after: []string{"no-result"}},
}

// stopGivesBack presses a stop of turn whose step has no result by its bound, as droppedAtCancel's
// row script has F's turn end, and releases its gates once the stop is answered not_taken.
func stopGivesBack(t *testing.T, r *rig, clock *stopClock, turn string, after []string) {
	t.Helper()
	t.Cleanup(func() {
		for _, gate := range after {
			_ = os.WriteFile(filepath.Join(filepath.Dir(r.record), gate), nil, 0o600)
		}
	})
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	cancelledBeforeInterrupt(t, r, cancelF)
	r.waitFor("Claude Code to answer the interrupt", func() bool { return strings.Contains(r.recorded(), "interrupt observed") })
	clock.raise(stopBound)
	stop.stopAnswer("stop", "not_taken")
	for _, gate := range after {
		r.release(gate)
	}
}

// A person's Send F of the current claude-envoy, whose line is marked rehand_uuid, that the bridge
// handed over and Claude Code holds queued behind a turn of its own: the stop cancels F and Claude
// Code drops it unrun, but the turn has no result by the stop's bound. Claude Code may drop F before
// the bound, answering the cancel true; after it, answering a held cancel true late; or after it, at
// F's dispatch, reporting F cancelled with no started state though it answered the cancel false,
// before or after its turn's result, as Claude Code drops a line it dequeues for the next turn.
// Either way the stop did not take, so F goes back to the queue, ahead of G, which came after it.
// Claude Code skips a line whose uuid it has read, answering it with its echo alone, so the bridge
// announces a row id of its own for F on the plugin's receipts connection and, once the plugin
// acknowledges it, hands F over again under that id: F's turn runs once, under that id, its init
// and its echo naming the id, which the bridge reads as F's, so the echo after F's started state
// takes F, and F is answered taken naming the id; then G, and N, which comes after the stop, run in
// that order. Nothing withdraws F, and a restart after F's take takes F by that row and hands
// nothing over again. A bridge that hands F over again under its own uuid leaves F unrun, answered
// by its echo alone, and G and N waiting behind it; one that withdraws F late leaves it unrun; one
// that holds nothing while F's released record is pending hands G over first where F is dropped
// after the turn's result; one that reads the echo's id as no frame's takes F by another evidence.
func TestAStopWithNoResultByItsBoundHandsOverAgainAFrameItsCancelDropped(t *testing.T) {
	for _, row := range droppedAtCancel {
		t.Run(row.name, func(t *testing.T) {
			files, clock := &journalFiles{}, &stopClock{}
			r := cancelRig(t, clock, func(cfg *Config) { cfg.journalFile = files.open })
			_, turn, fc := queueBehindOwnTurn(t, r, rehanded("f", cancelF, row.script))
			g := r.dialInbox()
			g.writeLine(rehanded("g", cancelG, "say G ran"))
			r.logged("Envoy delivery g waits for the next step")
			receipts := r.rehandReceipts("receipts")
			stopGivesBack(t, r, clock, turn, row.after)
			fRow := handedAgain(t, r, receipts, "f", cancelF)
			takenUnder(t, r, fc, receipts, "f", fRow)
			r.takenOnceSynced(g, "g")
			n := r.dialInbox()
			n.writeLine(rehanded("n", cancelN, sendScript))
			r.takenOnceSynced(n, "n")
			writtenInOrder(t, r, cancelF, fRow, cancelG, cancelN)
			ranOnceUnder(t, r, cancelF, fRow)
			if record := r.journalHolds(JournalTake, cancelF); record == nil || record.Evidence != JournalEvidenceEcho {
				t.Fatalf("F's take record is %+v, want its echo under row %s", record, fRow)
			}
			if r.journalHolds(JournalReleased, cancelF) == nil {
				t.Fatalf("a stop that did not take left F's withdrawal or intent standing in the journal:\n%+v", r.journal())
			}
			again := r.crashed(files, nil, restoredFrom(t, r))
			within(t, again, "the restart to take F by its row", func() bool {
				return strings.Contains(again.log.String(), "the restart takes attempt "+cancelF+": the journal holds a take of it, and the restored transcript holds it")
			})
			if testwait.Holds(time.Second, 5*time.Millisecond, func() bool {
				l := again.log.String()
				return strings.Contains(l, "attempt "+cancelF+" over no more") || strings.Contains(l, "withdraws attempt "+cancelF) || userWritesIn(again.recorded()) != 0
			}) {
				t.Fatalf("the restart withdrew F or handed a frame over again, though F ran under its row:\n%s\nClaude Code read:\n%s", again.log, claudeRead(again.recorded()))
			}
		})
	}
}

// F, a frame given back, goes to Claude Code again under its row, and Claude Code runs it there
// without echoing it: its init names the row, its turn's result names the row with no turn, which
// decides nothing, and its user row in the transcript is under the row id. The read after F's step
// finds that row, which the bridge reads as F's (asLines), so it takes F by its row, and F is
// answered taken naming the row. A bridge that reads the row id as no attempt's finds no row of F.
func TestARowUnderItsRowIdTakesAFrameHandedOverAgain(t *testing.T) {
	clock := &stopClock{}
	r := cancelRig(t, clock, nil)
	dropped := droppedAtCancel[0]
	script := strings.Replace(dropped.script, "cancelscript once,", "cancelscript once:queued;started;init:self;row;assistant;result:self:0;completed,", 1)
	_, turn, fc := queueBehindOwnTurn(t, r, rehanded("f", cancelF, script))
	receipts := r.rehandReceipts("receipts")
	stopGivesBack(t, r, clock, turn, dropped.after)
	fRow := handedAgain(t, r, receipts, "f", cancelF)
	takenUnder(t, r, fc, receipts, "f", fRow)
	ranOnceUnder(t, r, cancelF, fRow)
	if record := r.journalHolds(JournalTake, cancelF); record == nil || record.Evidence != JournalEvidenceRow {
		t.Fatalf("F's take record is %+v, want its row under row %s", record, fRow)
	}
}

// F, a frame given back, goes to Claude Code again under its row, and a second stop comes after
// Claude Code started F's turn but before that turn's init. Claude Code may drop an interrupt that
// comes before a turn's init, so the stop writes its interrupt again at the step's init: the init
// names F's row, which the bridge reads as F's (lineUUIDs), so it is the step's init and the
// interrupt goes again. F's echo then takes F, the stop is answered stopped, and F is answered taken
// naming the row. A bridge that reads the init's id as no frame's takes it for another turn's and
// never writes the interrupt again.
func TestAStopsInterruptIsWrittenAgainAtTheInitOfAFrameHandedOverAgain(t *testing.T) {
	clock := &stopClock{}
	r := cancelRig(t, clock, nil)
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "row-init"), nil, 0o600) })
	dropped := droppedAtCancel[0]
	script := strings.Replace(dropped.script, "cancelscript once,",
		"cancelscript once:queued;started;line:F-started-again;gate:row-init;init:self;waitinterrupt;waitinterrupt;echo;aborted:self;completed,", 1)
	w, turn, fc := queueBehindOwnTurn(t, r, rehanded("f", cancelF, script))
	receipts := r.rehandReceipts("receipts")
	stopGivesBack(t, r, clock, turn, dropped.after)
	w.turnState("watch", false)
	fRow := handedAgain(t, r, receipts, "f", cancelF)
	r.logged(notJSONLogged("F-started-again"))
	before := r.interruptCount()
	second := r.requestStop("second", w.turnState("watch", true))
	within(t, r, "the second stop's interrupt", func() bool { return r.interruptCount() == before+1 })
	r.release("row-init")
	within(t, r, "the second stop's interrupt written again at F's init under its row", func() bool { return r.interruptCount() == before+2 })
	second.stopAnswer("second", "stopped")
	takenUnder(t, r, fc, receipts, "f", fRow)
}

// F, a frame given back, goes to Claude Code again under its row and is queued there behind a turn
// of Claude Code's own, and a second stop, which has no result by its bound either, cancels it:
// Claude Code knows F only by that row, so the cancel names it, and drops F unrun. The second stop
// did not take, so F goes back again, and since Claude Code has read a line under that row, the
// bridge announces another row id of its own, under which F then runs once. A bridge whose cancel
// names F's own uuid cancels nothing Claude Code holds.
func TestAStopCancelsAFrameHandedOverAgainUnderItsRow(t *testing.T) {
	files, clock := &journalFiles{}, &stopClock{}
	r := cancelRig(t, clock, func(cfg *Config) { cfg.journalFile = files.open })
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "again-no-result"), nil, 0o600) })
	script := "cancelscript once:queued;init;line:F-queued-again;cancel:true;waitinterrupt;gate:again-no-result;aborted," +
		"queued,init,line:F-queued,cancel:true,waitinterrupt,gate:no-result,aborted"
	w, turn, _ := queueBehindOwnTurn(t, r, rehanded("f", cancelF, script))
	receipts := r.rehandReceipts("receipts")
	stopGivesBack(t, r, clock, turn, []string{"no-result"})
	w.turnState("watch", false)
	first := handedAgain(t, r, receipts, "f", cancelF)
	r.logged(notJSONLogged("F-queued-again"))
	second := r.requestStop("second", w.turnState("watch", true))
	within(t, r, "the second stop's cancel of F under its row, and its interrupt", func() bool {
		return strings.Contains(r.recorded(), `"message_uuid":"`+first+`"`) && strings.Count(r.recorded(), "interrupt observed") == 2
	})
	clock.raise(2 * stopBound)
	second.stopAnswer("second", "not_taken")
	r.release("again-no-result")
	again := handedAgain(t, r, receipts, "f", cancelF)
	if again == first {
		t.Fatalf("the bridge handed F over again under row %s, which Claude Code had read already", first)
	}
	within(t, r, "F to run under its second row", func() bool { return ownRows(t, rigTranscript(r), again) == 1 })
	writtenInOrder(t, r, cancelF, first, again)
}

// A frame given back goes to Claude Code again under its row, and the bridge crashes once Claude
// Code has written F's row under that id and before the bridge reads anything that takes F: the
// journal holds F's handover under its row and no take. The restart finds that row by the journal's
// handover record and takes F by it, and answers F's line, offered again, taken naming the row;
// nothing goes to Claude Code again. A restart that reads the transcript for F's own uuid finds no
// row of it, and hands F over once more under the capture's witness: F runs twice.
func TestARestartBeforeTheTakeOfAFrameHandedOverAgainTakesItByItsRow(t *testing.T) {
	files, clock := &journalFiles{}, &stopClock{}
	r := cancelRig(t, clock, func(cfg *Config) { cfg.journalFile = files.open })
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "f-again"), nil, 0o600) })
	script := "cancelscript once:queued;started;init;row;gate:f-again,queued,init,line:F-queued,cancel:true,waitinterrupt,gate:no-result,aborted"
	_, turn, _ := queueBehindOwnTurn(t, r, rehanded("f", cancelF, script))
	receipts := r.rehandReceipts("receipts")
	stopGivesBack(t, r, clock, turn, []string{"no-result"})
	fRow := handedAgain(t, r, receipts, "f", cancelF)
	within(t, r, "Claude Code to write F's row under its row id", func() bool { return ownRows(t, rigTranscript(r), fRow) == 1 })
	if r.journalHolds(JournalTake, cancelF) != nil {
		t.Fatalf("the journal holds a take of F before the crash:\n%+v", r.journal())
	}
	again := r.crashed(files, nil, restoredFrom(t, r))
	within(t, again, "the restart to take F by its row", func() bool {
		return strings.Contains(again.log.String(), "the restart takes attempt "+cancelF+": the restored transcript holds it")
	})
	offered := again.dialInbox()
	offered.writeLine(rehanded("f", cancelF, script))
	takenUnder(t, again, offered, again.rehandReceipts("receipts"), "f", fRow)
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return userWritesIn(again.recorded()) != 0 }) {
		t.Fatalf("the restart handed a frame over again, though F ran under its row:\n%s", claudeRead(again.recorded()))
	}
}

// A started row under the row id a frame given back went to Claude Code under is that frame's
// lifecycle, not a slash command's: it opens no command's block, which would take the frame's own
// init and result for the command's (commandLifecycle). A bridge that reads that row by its id
// alone, which no line it handed over names, opens the block.
func TestAStartedRowOfAFrameHandedOverAgainOpensNoCommandBlock(t *testing.T) {
	const row = "5c5c5c5c-5c5c-4c5c-8c5c-5c5c5c5c5c5c"
	b := &bridge{log: log.New(io.Discard, "", 0), offered: map[string]struct{}{cancelF: {}}, claimed: map[string]struct{}{}}
	b.indexJournal([]JournalRecord{{Kind: JournalHandover, ID: "f", UUID: cancelF, DispatchMessageID: "dispatch-f", Line: []byte("{}"), RowUUID: row}})
	b.handed = map[string]*handedFrame{cancelF: {state: "queued", stepEnded: true, waiting: true, row: row}}
	b.fromClaude([]byte(`{"type":"command_lifecycle","command_uuid":"` + row + `","state":"started"}`))
	if b.command != "" || b.commandInit || b.commandResult {
		t.Fatalf("a started row of F's row %s opened a command's block of %q", row, b.command)
	}
	if h := b.handed[cancelF]; h == nil || !h.started {
		t.Fatalf("F's evidence holds no started state after a started row of its row: %+v", h)
	}
}

// agentsMessage is the line the current claude-envoy writes for an agent's message: no Dispatch
// message, marked take_receipts, never rehand_uuid.
func agentsMessage(id, uuid, content string) map[string]any {
	return map[string]any{"id": id, "uuid": uuid, "content": content, "take_receipts": true}
}

// notTakenOrRefused reads the answer of the line id on inbox as one Claude Code did not take: not
// taken at once, or undecided and then its refused line on receipts.
func notTakenOrRefused(t *testing.T, r *rig, inbox, receipts *inboxClient, id string) {
	t.Helper()
	switch got := inbox.lineFor("the answer of " + id); {
	case got.ID == id && !got.OK && got.Error == errNotTaken.Error():
	case got.ID == id && !got.OK && got.Code == codeUndecided:
		for line := receipts.lineFor("the refused line of " + id); line.Kind != JournalAckRefused || line.ID != id; line = receipts.lineFor("the refused line of " + id) {
		}
	default:
		t.Fatalf("%s got %+v, want not taken, or undecided and then its refused line; the bridge logged:\n%s", id, got, r.log)
	}
}

// unannouncedRow is the row id the bridge hands the line id, which is not marked rehand_uuid, over
// again under, which it tells no client of and so logs alone.
func unannouncedRow(t *testing.T, r *rig, id string) string {
	t.Helper()
	prefix := "Envoy delivery " + id + ", whose line is not marked rehand_uuid and a line of whose uuid Claude Code dropped for good, goes to Claude Code again under row "
	var row string
	within(t, r, "the row "+id+" goes under again", func() bool {
		_, rest, ok := strings.Cut(r.log.String(), prefix)
		row, _, _ = strings.Cut(rest, ",")
		return ok
	})
	if strings.Contains(r.log.String(), "Envoy delivery "+id+", a line of whose uuid Claude Code has read, goes to Claude Code again under row") {
		t.Fatalf("the bridge announced a row of %s, whose line is not marked rehand_uuid:\n%s", id, r.log)
	}
	return row
}

// A stop's interrupt cuts the prompt check of an agent's message F, the bridge's turn's step, so
// Claude Code writes a prompt_check result naming F and never runs F again in the process. A stop
// cancels no agent's message and withdraws none (turnRecords), so F is answered not taken, and its
// redelivery goes to Claude Code under a row id of the bridge's own that no client is told of: F
// runs once, under that id, and is answered taken naming no row; the person's Send G, queued
// behind it, runs after it. A bridge that holds F until the next start leaves G waiting behind it.
func TestAnAgentsMessageWhosePromptCheckAStopCutRunsUnderARowNoClientIsToldOf(t *testing.T) {
	r := cancelRig(t, &stopClock{}, nil)
	w := r.idleWatch()
	receipts := r.rehandReceipts("receipts")
	fc := r.dialInbox()
	fc.writeLine(agentsMessage("f", cancelF, "cancelscript queued,started,line:F-checked,waitinterrupt,init,waitinterrupt,result:self:0:pc,cancelled"))
	turn := w.turnState("watch", true)
	r.logged(notJSONLogged("F-checked"))
	stop := r.requestStop("stop", turn)
	var answer stopWireAnswer
	stop.readLine(&answer)
	if answer.ID != "stop" || !answer.OK || len(answer.Withdrawn) != 0 {
		t.Fatalf("the stop got %+v, want answered with no withdrawal; the bridge logged:\n%s", answer, r.log)
	}
	notTakenOrRefused(t, r, fc, receipts, "f")
	fc.writeLine(agentsMessage("f", cancelF, "say F runs"))
	fRow := unannouncedRow(t, r, "f")
	g := r.dialInbox()
	g.writeLine(rehanded("g", cancelG, "say G ran"))
	agentTaken(t, r, fc, receipts, "f")
	r.takenOnceSynced(g, "g")
	writtenInOrder(t, r, cancelF, fRow, cancelG)
	ranOnceUnder(t, r, cancelF, fRow)
}

// promptCheckSend is F, a person's Send whose script takes it into Claude Code's prompt check,
// where the Stop's interrupt reaches it and then its retry at the step's init, and ends F's step
// with result (playScript's result step): under lifecycle with F's queued and started states
// before the check and its cancelled state after the result, as Claude Code 2.1.310 and 2.1.311
// write them, and otherwise with an init that names F, as a Claude Code that reports no state does.
func promptCheckSend(lifecycle bool, result string) InboxDelivery {
	script := "cancelscript line:F-checked,waitinterrupt,init:self,waitinterrupt," + result
	if lifecycle {
		script = "cancelscript queued,started,line:F-checked,waitinterrupt,init,waitinterrupt," + result + ",cancelled"
	}
	return InboxDelivery{ID: "f", UUID: cancelF, Message: "dispatch-f", Content: script}
}

// promptCheckStop runs a bridge whose journal writes through files over a Claude Code that reports
// lifecycle states or, without lifecycle, answers --version with a release before them
// (preLifecycleVersion); hands it F (promptCheckSend); and stops F's turn once Claude Code checks
// F's prompt, running beforeStop just before the Stop. The session's first read of the transcript
// succeeds, and every later one waits on the held transcript for the test (holdTranscriptIn), so
// none ends unless the test ends it. It answers the rig, the held transcript, F's connection, the
// Stop's connection and the turn.
func promptCheckStop(t *testing.T, files *journalFiles, lifecycle bool, result string, beforeStop func()) (*rig, string, *inboxClient, *inboxClient, string) {
	t.Helper()
	r := cancelRig(t, &stopClock{}, func(cfg *Config) {
		cfg.journalFile = files.open
		if !lifecycle {
			answerVersion(t, cfg, preLifecycleVersion)
		}
	})
	t.Cleanup(func() { freeHeldSyncs(files) })
	held := r.holdTranscriptIn("held")
	w := r.idleWatch()
	fc := r.dialInbox()
	fc.writeLine(promptCheckSend(lifecycle, result))
	finishTranscript(t, r.transcriptRead(held), "")
	turn := w.turnState("watch", true)
	r.logged(notJSONLogged("F-checked"))
	beforeStop()
	return r, held, fc, r.requestStop("stop", turn), turn
}

// lifecycleNames names a row of a test run over a Claude Code that reports lifecycle states and one
// that reports none.
var lifecycleNames = map[bool]string{true: "lifecycle states", false: "no lifecycle states"}

// A Stop pending at the result that ends its step's frame F, a person's Send, settles on that
// result where it names F alone, with no turn and Claude Code's prompt_check error, as Claude Code
// 2.1.310 writes the result of a turn a Stop cut in its prompt check: Claude Code never runs such a
// line again, so the Stop withdraws F, and names it once the journal holds F's withdrawal durable,
// with no read of the transcript; here no read after the session's first ends at all. F's line is
// answered withdrawn, never not taken, which would have Envoy deliver F again after the person's
// Stop, and Envoy's redelivery of it is answered withdrawn too, so Claude Code reads F once. A
// bridge whose Stop waits for a read before it settles writes no withdrawal of F while the reads
// hang.
func TestAStopWithdrawsTheSendItsStepsPromptCheckResultNamesAloneWithNoRead(t *testing.T) {
	for _, lifecycle := range []bool{true, false} {
		t.Run(lifecycleNames[lifecycle], func(t *testing.T) {
			files := &journalFiles{}
			files.holdSyncs(t)
			holding(files, false)
			r, _, fc, stop, turn := promptCheckStop(t, files, lifecycle, "result:self:0:pcstop", func() { holding(files, true) })
			withdrawal := heldSyncWithin(t, r, files, JournalWithdrawn, cancelF)
			fc.noAnswer()
			stop.noAnswer()
			holding(files, false)
			withdrawal.free()
			withdrawn := "withdrawn by a stop of turn " + turn
			fc.deliveryAnswer("f", withdrawn, "withdrawn")
			stop.stopAnswer("stop", "stopped", "dispatch-f")
			if logged := r.log.String(); strings.Count(logged, "bytes of the native transcript in") != 1 || strings.Contains(logged, "the read of the native transcript failed") {
				t.Fatalf("a read of the transcript after the session's first ended before the stop settled; the bridge logged:\n%s", logged)
			}
			fc.writeLine(promptCheckSend(lifecycle, "result:self:0:pcstop"))
			fc.deliveryAnswer("f", withdrawn, "withdrawn")
			if n := r.writes(cancelF); n != 1 {
				t.Fatalf("Claude Code read F %d times, want once:\n%s", n, claudeRead(r.recorded()))
			}
		})
	}
}

// A Stop pending at the result that ends its step's frame F, a person's Send, settles on that
// result only where it names F alone, with no turn and Claude Code's prompt_check error. Where any
// of the three is missing, the result does not show Claude Code dropping F unrun, and the Stop
// withdraws nothing on it: F waits, unanswered, for a read of the transcript, and the read that
// ends with F's row takes it. A result that names F alone with a turn is the take rule's evidence,
// and takes F before any read. Either way the Stop is answered stopped, naming nothing, and Claude
// Code reads F once. A bridge that settles on a result naming F beside another input, or, over a
// Claude Code that reports no lifecycle states, on one with no list or no prompt_check error,
// withdraws F before the read.
func TestAStopLeavesItsStepsSendToTheReadWhereItsResultMissesAPromptCheckCondition(t *testing.T) {
	for _, row := range []struct {
		name, result string
		// byResult is whether the result itself takes F.
		byResult bool
	}{
		{name: "no user_message_uuids", result: "result:none:0:pcstop"},
		{name: "F beside another input", result: "result:both:0:pcstop"},
		{name: "a turn", result: "result:self:1:pcstop", byResult: true},
		{name: "no prompt_check error", result: "result:self:0:stop"},
	} {
		for _, lifecycle := range []bool{true, false} {
			t.Run(row.name+", "+lifecycleNames[lifecycle], func(t *testing.T) {
				r, held, fc, stop, _ := promptCheckStop(t, &journalFiles{}, lifecycle, row.result, func() {})
				r.waitInterrupts(2)
				if !row.byResult {
					fc.noAnswer()
					finishTranscript(t, r.transcriptRead(held), nativeRow(cancelF))
				}
				if got, answered := fc.answerWithin(5 * time.Second); !answered || got.ID != "f" || !got.OK || got.Code != "" || got.Error != "" {
					t.Fatalf("F got %+v (answered %t), want taken; the bridge logged:\n%s", got, answered, r.log)
				}
				stop.stopAnswer("stop", "stopped")
				if n := r.writes(cancelF); n != 1 {
					t.Fatalf("Claude Code read F %d times, want once:\n%s", n, claudeRead(r.recorded()))
				}
			})
		}
	}
}

// An agent's message that a UserPromptSubmit hook drops from Claude Code's queue is answered not
// taken, and Claude Code never runs it again in the process, so its redelivery goes to Claude Code
// under a row id no client is told of: it runs once, under that id, answered taken naming no row,
// and the person's Send N queued behind it runs after it. A bridge that holds it until the next start
// leaves N waiting.
func TestAnAgentsMessageAHookDroppedRunsUnderARowNoClientIsToldOf(t *testing.T) {
	r := cancelRig(t, &stopClock{}, nil)
	receipts := r.rehandReceipts("receipts")
	inbox := r.dialInbox()
	inbox.writeLine(agentsMessage("agent", dispatchUUID, "script queued,started,init,removed:dropped_by_hook,completed,assistant,result:other:1"))
	notTakenOrRefused(t, r, inbox, receipts, "agent")
	inbox.writeLine(agentsMessage("agent", dispatchUUID, "say the agent's message runs"))
	row := unannouncedRow(t, r, "agent")
	n := r.dialInbox()
	n.writeLine(rehanded("n", cancelN, sendScript))
	agentTaken(t, r, inbox, receipts, "agent")
	r.takenOnceSynced(n, "n")
	writtenInOrder(t, r, dispatchUUID, row, cancelN)
	ranOnceUnder(t, r, dispatchUUID, row)
}

// An agent's message a hook dropped goes to Claude Code again under a row id no client is told of,
// Claude Code writes its row under that id, and the bridge crashes before it reads anything that
// takes it: the journal's handover record names the row, so the restart finds it and takes the
// message by it, answers its line, offered again, taken naming no row, and hands nothing over a
// third time. A bridge whose restart reads the transcript for the message's own uuid finds no row
// of it and hands it over again.
func TestARestartTakesAnAgentsMessageByTheRowItWentUnder(t *testing.T) {
	files := &journalFiles{}
	r := cancelRig(t, &stopClock{}, func(cfg *Config) { cfg.journalFile = files.open })
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "agent-again"), nil, 0o600) })
	receipts := r.rehandReceipts("receipts")
	inbox := r.dialInbox()
	inbox.writeLine(agentsMessage("agent", dispatchUUID, "script queued,started,init,removed:dropped_by_hook,completed,assistant,result:other:1"))
	notTakenOrRefused(t, r, inbox, receipts, "agent")
	inbox.writeLine(agentsMessage("agent", dispatchUUID, "script queued,started,init:self,row,gate:agent-again"))
	row := unannouncedRow(t, r, "agent")
	within(t, r, "Claude Code to write the message's row under its row id", func() bool { return ownRows(t, rigTranscript(r), row) == 1 })
	if r.journalHolds(JournalTake, dispatchUUID) != nil {
		t.Fatalf("the journal holds a take of the message before the crash:\n%+v", r.journal())
	}
	again := r.crashed(files, nil, restoredFrom(t, r))
	within(t, again, "the restart to take the message by its row", func() bool {
		return strings.Contains(again.log.String(), "the restart takes attempt "+dispatchUUID+": the restored transcript holds it")
	})
	offered := again.dialInbox()
	offered.writeLine(agentsMessage("agent", dispatchUUID, "say the agent's message must not be written"))
	agentTaken(t, again, offered, again.rehandReceipts("receipts"), "agent")
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return userWritesIn(again.recorded()) != 0 }) {
		t.Fatalf("the restart handed a frame over again, though the message ran under its row:\n%s", claudeRead(again.recorded()))
	}
}

// A line of claude-envoy 7.3.0 to 10.0.6, which marks no line rehand_uuid, that a hook dropped
// from Claude Code's queue for good, goes to Claude Code again: a person's own line ({id, content,
// blocks, message}, here also one with a picture), which its client settled at its refusal, and a
// card whose envelope names its Dispatch message, which the bridge refused plainly while it was
// undecided and holds as that message's own line, as the bridge hands it over once more itself
// (offerAgain), and any other card as its relay brings it again. Such a client acknowledges no
// rehand line and links no row by a line's uuid, so whatever the line is, it goes again under a
// row id no client is told of, runs once under it, taken, and then the 7.3.0 Send G behind it
// runs. That holds for a person's own line or card, an agent's Dispatch message,
// a card past its bound, whose Dispatch event is one line of JSON, a card whose envelope cannot be
// read, a phase reminder, a relay's or a gap notice, and an agent's Envoy card. Each line ends in
// the cancel script the fake plays. A bridge that holds a line of a person's Send until the next
// start leaves G waiting behind it; one that announces the row waits for an ack that never comes.
func TestAnOlderPluginsLineAHookDroppedGoesAgainUnderARowNoClientIsToldOf(t *testing.T) {
	const body = "cancelscript once,queued,started,init,removed:dropped_by_hook,completed,assistant,result:other:1"
	const agentEvent, agentDispatchEvent, oneLineEvent = "7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a", "6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b", "5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c"
	const header = "envoy:\n  to: you (1d6eaf7b-09d2-4233-9e1b-a37d723b6995)\n"
	picture := []map[string]any{{"type": "text", "text": body}, {"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="}}}
	for _, row := range []struct {
		name, id string
		line     map[string]any
		own      bool
	}{
		{name: "a 7.3.0 line of a person's Send", id: "dispatch-f", line: releasedSendLine("dispatch-f", body), own: true},
		{name: "a line of a person's Send with a picture", id: "dispatch-f", line: map[string]any{"id": "dispatch-f", "message": "dispatch-f", "content": body, "blocks": picture}, own: true},
		{name: "a card of a person's Send", id: releasedCardEvent, line: releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, body)), own: true},
		{name: "a card of an agent's Dispatch message", id: agentDispatchEvent, own: true,
			line: releasedCardLine(agentDispatchEvent, header+"  from: dispatch\n  at: \"2026-12-14T07:47:17Z\"\n  id: "+agentDispatchEvent+"\n  dispatch:\n    type: message.created\n    actor:\n      kind: session\n      id: 0b0b0b0b-0b0b-4b0b-8b0b-0b0b0b0b0b0b\n    payload:\n      id: "+releasedCardMessage+"\n      body: "+body)},
		{name: "a card past its bound", id: oneLineEvent,
			line: releasedCardLine(oneLineEvent, header+"  from: dispatch\n  at: \"2026-12-14T07:47:17Z\"\n  id: "+oneLineEvent+"\n  dispatch: \"{\\\"type\\\":\\\"message.created\\\",\\\"payload\\\":{\\\"id\\\":\\\""+releasedCardMessage+"\\\"}}\"\n      body: "+body)},
		{name: "a card whose envelope cannot be read", id: "unreadable", line: releasedCardLine("unreadable", "envoy:\n  this header cannot be read\n      body: "+body)},
		{name: "a phase reminder", id: "reminder", line: releasedCardLine("reminder", body)},
		{name: "a relay's notice", id: "notice", line: releasedCardLine("notice", noticeHeader+"e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0\n  summary: a frame\n      body: "+body)},
		{name: "a gap notice", id: "gap", line: releasedCardLine("gap", "envoy:\n  notice: messages may be missing\n  detail: a retention gap\n      body: "+body)},
		{name: "a card of an agent's message", id: agentEvent,
			line: releasedCardLine(agentEvent, header+"  from: peer (8c8c8c8c-8c8c-4c8c-8c8c-8c8c8c8c8c8c)\n  at: \"2026-12-14T07:47:17Z\"\n  id: "+agentEvent+"\n  expects_reply: optional\n  message:\n      body: "+body)},
	} {
		t.Run(row.name, func(t *testing.T) {
			held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}
			r := cancelRig(t, &stopClock{}, func(cfg *Config) { cfg.Held = held })
			inbox := r.dialInbox()
			inbox.writeLine(row.line)
			if got := inbox.lineFor("the answer of " + row.id); got.ID != row.id || got.OK {
				t.Fatalf("%s got %+v, want not taken; the bridge logged:\n%s", row.id, got, r.log)
			}
			if !row.own {
				inbox.writeLine(row.line)
			}
			again := unannouncedRow(t, r, row.id)
			g := r.dialInbox()
			g.writeLine(releasedSendLine("dispatch-g", "say G ran"))
			if !row.own {
				if got := inbox.lineFor("the answer of " + row.id); got.ID != row.id || !got.OK {
					t.Fatalf("%s got %+v, want taken once it ran under row %s; the bridge logged:\n%s", row.id, got, again, r.log)
				}
			}
			within(t, r, "the take of "+row.id, func() bool { return r.journalHolds(JournalTake, heldTag(row.id)) != nil })
			if got := g.lineFor("G's answer"); got.ID != "dispatch-g" || !got.OK {
				t.Fatalf("G got %+v, want taken after %s; the bridge logged:\n%s", got, row.id, r.log)
			}
			writtenInOrder(t, r, heldTag(row.id), again, heldTag("dispatch-g"))
			ranOnceUnder(t, r, heldTag(row.id), again)
		})
	}
}

// A line of a claude-envoy that marks no line rehand_uuid, a hook dropped, goes to Claude Code
// again under a row id no client is told of, a person's own line as the bridge hands it over once
// more and a card as its relay brings it again; Claude Code writes its row under that id, and the
// bridge crashes before it reads anything that takes it: the journal's handover record names the
// row, so the restart finds it and takes the line's attempt by it, answers the line, offered
// again, taken, and hands nothing over a third time. A bridge whose restart reads the transcript
// for the line's own uuid finds no row of it and hands it over again.
func TestARestartTakesAnOlderPluginsLineByTheRowItWentUnder(t *testing.T) {
	const script = "cancelscript once:queued;started;init:self;row;gate:line-again,queued,started,init,removed:dropped_by_hook,completed,assistant,result:other:1"
	for _, row := range []struct {
		name, id string
		line     func(content string) map[string]any
		own      bool
	}{
		{name: "a 7.3.0 line of a person's Send", id: "dispatch-f", line: func(content string) map[string]any { return releasedSendLine("dispatch-f", content) }, own: true},
		{name: "a card of a person's Send", id: releasedCardEvent, line: func(content string) map[string]any {
			return releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, content))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := &journalFiles{}
			held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}
			r := cancelRig(t, &stopClock{}, func(cfg *Config) { cfg.journalFile, cfg.Held = files.open, held })
			t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "line-again"), nil, 0o600) })
			inbox := r.dialInbox()
			inbox.writeLine(row.line(script))
			if got := inbox.lineFor("the answer of " + row.id); got.ID != row.id || got.OK {
				t.Fatalf("%s got %+v, want not taken; the bridge logged:\n%s", row.id, got, r.log)
			}
			if !row.own {
				inbox.writeLine(row.line(script))
			}
			again := unannouncedRow(t, r, row.id)
			within(t, r, "Claude Code to write the line's row under its row id", func() bool { return ownRows(t, rigTranscript(r), again) == 1 })
			attempt := heldTag(row.id)
			if r.journalHolds(JournalTake, attempt) != nil {
				t.Fatalf("the journal holds a take of the line before the crash:\n%+v", r.journal())
			}
			restore := restoredFrom(t, r)
			restarted := r.crashed(files, nil, func(cfg *Config) { restore(cfg); cfg.Held = held })
			within(t, restarted, "the restart to take the line by its row", func() bool {
				return strings.Contains(restarted.log.String(), "the restart takes attempt "+attempt+": the restored transcript holds it")
			})
			offered := restarted.dialInbox()
			offered.writeLine(row.line("say the line must not be written"))
			if got := offered.lineFor("the answer of " + row.id); got.ID != row.id || !got.OK {
				t.Fatalf("%s offered again got %+v, want taken by its row; the bridge logged:\n%s", row.id, got, restarted.log)
			}
			if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return userWritesIn(restarted.recorded()) != 0 }) {
				t.Fatalf("the restart handed a frame over again, though the line ran under its row:\n%s", claudeRead(restarted.recorded()))
			}
		})
	}
}

// A person's Send F of a claude-envoy that takes receipts but does not mark its line rehand_uuid,
// which Claude Code dropped unrun at the cancel of a stop that did not take: Claude Code skips F's
// own uuid, and that client acknowledges no rehand line, so F goes to Claude Code again under a row
// id of the bridge's own with no announcement and runs once under it, answered taken; then G, which
// the stop gave back, and N, which comes after it, run in that order. A bridge that holds F undecided
// until the next start leaves G and N waiting behind it; one that announces F's row waits for an
// ack that never comes.
func TestAFrameGivenBackOfAPluginThatTakesNoRowGoesAgainUnderARowNoClientIsToldOf(t *testing.T) {
	clock := &stopClock{}
	r := cancelRig(t, clock, nil)
	dropped := droppedAtCancel[0]
	_, turn, fc := queueBehindOwnTurn(t, r, marked("f", cancelF, dropped.script))
	g := r.dialInbox()
	g.writeLine(marked("g", cancelG, "say G ran"))
	r.logged("Envoy delivery g waits for the next step")
	receipts := r.receiptsReading("receipts")
	stopGivesBack(t, r, clock, turn, dropped.after)
	fRow := unannouncedRow(t, r, "f")
	takenUnder(t, r, fc, receipts, "f", fRow)
	r.takenOnceSynced(g, "g")
	n := r.dialInbox()
	n.writeLine(marked("n", cancelN, sendScript))
	r.takenOnceSynced(n, "n")
	writtenInOrder(t, r, cancelF, fRow, cancelG, cancelN)
	ranOnceUnder(t, r, cancelF, fRow)
}

// The plugin does not acknowledge the rehand line of F, a frame given back: once the bound the
// bridge gives that ack passes, F's line is answered undecided, as any undecided input's, and
// nothing goes to Claude Code, neither F under any row nor G behind it. Once the plugin acknowledges
// the row, F goes to Claude Code under it and runs once, its settled line naming the row, and then G
// runs. A bridge with no bound leaves F's line unanswered; one that writes F at the bound gives its
// client a row it cannot map.
func TestAFrameGivenBackWhoseRowIsNotAcknowledgedIsHeldUndecided(t *testing.T) {
	files, clock := &journalFiles{}, &stopClock{}
	r := cancelRig(t, clock, func(cfg *Config) { cfg.journalFile = files.open })
	dropped := droppedAtCancel[0]
	_, turn, fc := queueBehindOwnTurn(t, r, rehanded("f", cancelF, dropped.script))
	g := r.dialInbox()
	g.writeLine(rehanded("g", cancelG, "say G ran"))
	r.logged("Envoy delivery g waits for the next step")
	receipts := r.rehandReceipts("receipts")
	stopGivesBack(t, r, clock, turn, dropped.after)
	fRow := receipts.rehandLine("f", cancelF)
	clock.raise(stopBound + rehandAckBound)
	if got := fc.lineFor("F's answer"); got.ID != "f" || got.OK || got.Code != codeUndecided {
		t.Fatalf("F got %+v past the bound of its row's ack, want undecided; the bridge logged:\n%s", got, r.log)
	}
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(fRow)+r.writes(cancelG) != 0 || r.writes(cancelF) != 1 }) {
		t.Fatalf("the bridge wrote F or G with F's row unacknowledged:\n%s", claudeRead(r.recorded()))
	}
	receipts.writeLine(map[string]string{"kind": "ack", "id": "f", "uuid": cancelF, "of": "rehand"})
	settledUnder(t, r, receipts, "f", fRow)
	within(t, r, "G to run after F", func() bool { return r.writes(cancelG) == 1 })
	r.takenOnceSynced(g, "g")
	writtenInOrder(t, r, cancelF, fRow, cancelG)
	ranOnceUnder(t, r, cancelF, fRow)
}

// The plugin restarts after the stop and before F, a frame given back, is announced: no receipts
// connection that reads rehand is open when F goes back to the queue, so F waits there, unwritten,
// with G behind it. As soon as the restarted plugin opens one, the bridge announces F's row on it,
// and on its ack hands F over under that row: F runs once, before G, and F's line, which the
// restarted plugin offers again, is answered taken naming the row. A bridge that leaves F to its
// next start never hands F or G over in this Claude Code's life.
func TestAFrameGivenBackGoesOnOnceTheRestartedPluginAcknowledgesItsRow(t *testing.T) {
	files, clock := &journalFiles{}, &stopClock{}
	r := cancelRig(t, clock, func(cfg *Config) { cfg.journalFile = files.open })
	dropped := droppedAtCancel[0]
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "no-result"), nil, 0o600) })
	_, turn, fc := queueBehindOwnTurn(t, r, rehanded("f", cancelF, dropped.script))
	g := r.dialInbox()
	g.writeLine(rehanded("g", cancelG, "say G ran"))
	r.logged("Envoy delivery g waits for the next step")
	before := r.rehandReceipts("before the restart")
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.waitFor("Claude Code to answer the interrupt", func() bool { return strings.Contains(r.recorded(), "interrupt observed") })
	_ = before.conn.Close()
	_ = fc.conn.Close()
	clock.raise(stopBound)
	stop.stopAnswer("stop", "not_taken")
	r.release("no-result")
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return userWritesIn(r.recorded()) != 2 }) {
		t.Fatalf("the bridge wrote a frame with no plugin to acknowledge F's row:\n%s", claudeRead(r.recorded()))
	}
	offered := r.dialInbox()
	offered.writeLine(rehanded("f", cancelF, dropped.script))
	after := r.rehandReceipts("after the restart")
	fRow := handedAgain(t, r, after, "f", cancelF)
	takenUnder(t, r, offered, after, "f", fRow)
	within(t, r, "G to run after F", func() bool { return r.writes(cancelG) == 1 })
	r.takenOnceSynced(g, "g")
	writtenInOrder(t, r, cancelF, fRow, cancelG)
	ranOnceUnder(t, r, cancelF, fRow)
}

// A stop whose interrupt Claude Code answered, and whose step has no result by its bound, did not
// take: it is answered not_taken, naming nothing, and the bridge leaves its queue as it was. Before
// its press it took out a claude-envoy 7.3.0 card queued behind F once Dispatch's record showed no
// withdrawal, and withdrew it in the batch it made durable before its interrupt; G, a person's
// Send queued after the card, stays queued. At the bound the stop gives the card back, once its
// released record is durable, so when F's turn ends the card and then G run, each once, and the
// bridge posts no withdrawal reply, nor does a restart. A bridge that crashes before the released
// record is durable leaves the card's withdrawal standing: the restart answers the card withdrawn
// and posts its withdrawal reply once, so the card never runs and never keeps Delivered. That
// restart's transcript holds F's row, which Claude Code wrote when it echoed F: one without it
// would hand F over once more under the capture's witness of complete context loss (replayBar),
// whose script then waits for an interrupt and holds the card behind that turn. A bridge that
// keeps the withdrawal at the bound leaves the card withdrawn while G runs; one that gives the card
// back with no released record posts, after a restart, the withdrawal of a card that ran.
func TestAStopWithNoResultByItsBoundGivesBackWhatItTookOut(t *testing.T) {
	for _, crash := range []bool{false, true} {
		t.Run(map[bool]string{false: "the release is durable", true: "a crash before the release is durable"}[crash], func(t *testing.T) {
			held, again := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}, &fakeHeld{}
			files, clock := &journalFiles{}, &stopClock{}
			files.holdSyncs(t)
			holding(files, false)
			r := cancelRig(t, clock, func(cfg *Config) { cfg.Held, cfg.journalFile = held, files.open })
			// Registered after the rig, so that it runs before the rig waits for the bridge to end.
			t.Cleanup(func() {
				freeHeldSyncs(files)
				_ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "no-result"), nil, 0o600)
			})
			w := r.idleWatch()
			fc := r.dialInbox()
			fc.writeLine(marked("f", cancelF, "cancelscript queued,started,init,echo,line:F-started,waitinterrupt,gate:no-result,aborted:self"))
			turn := w.turnState("watch", true)
			r.logged(notJSONLogged("F-started"))
			card := releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say the card ran"))
			cards := r.dialInbox()
			cards.writeLine(card)
			r.logged("Envoy delivery " + releasedCardEvent + " is a card of Dispatch message " + releasedCardMessage + ", which Dispatch records no stop withdrew")
			g := r.dialInbox()
			g.writeLine(marked("g", cancelG, "say G ran"))
			r.logged("Envoy delivery g waits for the next step")
			stop := r.requestStop("stop", turn)
			r.waitInterrupts(1)
			r.waitFor("Claude Code to answer the interrupt", func() bool { return strings.Contains(r.recorded(), "interrupt observed") })
			r.waitFor("the card's withdrawn record", func() bool { return r.journalHolds(JournalWithdrawn, heldTag(releasedCardEvent)) != nil })
			stop.noAnswer()
			cards.noAnswer()
			holding(files, crash)
			clock.raise(stopBound)
			var got stopWireAnswer
			stop.readLine(&got)
			if got.ID != "stop" || !got.OK || got.Outcome != "not_taken" || got.Withdrawn != nil {
				t.Fatalf("the stop was answered %+v at its bound, want not_taken naming nothing: no result shows its turn stopped", got)
			}
			reply := heldCall{method: "WithdrawalReply", message: releasedCardMessage, why: "withdrawn by a stop of turn " + turn}
			if crash {
				release := heldSyncWithin(t, r, files, JournalReleased, heldTag(releasedCardEvent))
				restarted := r.crashed(files, nil, func(cfg *Config) {
					cfg.Held = again
					writeRestored(t, filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl"), nativeRow(cancelF))
				}, release)
				offered := restarted.dialInbox()
				offered.writeLine(card)
				offered.withdrawnAnswer(releasedCardEvent)
				repliedOnce(t, again, reply)
				if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool {
					return strings.Contains(claudeRead(r.recorded())+claudeRead(restarted.recorded()), "the card ran")
				}) {
					t.Fatalf("Claude Code read the card a crash left withdrawn:\n%s", claudeRead(restarted.recorded()))
				}
				return
			}
			r.release("no-result")
			r.waitFor("Claude Code to read the card and G", func() bool { return r.writes(cancelG) == 1 })
			writtenInOrder(t, r, heldTag(releasedCardEvent), cancelG)
			r.crashed(files, nil, func(cfg *Config) { cfg.Held = again })
			if testwait.Holds(time.Second, 5*time.Millisecond, func() bool {
				return slices.ContainsFunc(append(held.taken(), again.taken()...), func(c heldCall) bool { return c.method == "WithdrawalReply" })
			}) {
				t.Fatalf("the bridge posted a withdrawal of a card a stop that did not take gave back: %+v %+v", held.taken(), again.taken())
			}
		})
	}
}

// pendingReads is a fakeHeld whose reads of Dispatch's record of a Send's withdrawal each answer
// only once the test answers them, in the order the bridge starts them.
type pendingReads struct {
	fakeHeld
	reads chan chan<- WithdrawalRead
}

func (p *pendingReads) Withdrawal(message, envelope string) <-chan WithdrawalRead {
	p.add(heldCall{method: "Withdrawal", message: message, envelope: envelope})
	answer := make(chan WithdrawalRead, 1)
	p.reads <- answer
	return answer
}

// A claude-envoy 7.3.0 card that waits for Dispatch's record of its Send when a stop comes goes
// back to that wait where the stop did not take. The stop takes the card off its read and
// withdraws it in the batch it makes durable before its interrupt; F's step has no result by the
// bound, so the stop is answered not_taken, and once the card's released record is durable
// Dispatch's record is read again, while F's turn still runs. The card waits on that read, not in
// the queue: when F's turn ends, G, a person's Send queued behind the card, runs, and the card
// runs once that read shows no withdrawal, once, with no withdrawal posted. A bridge that puts the
// card back into the queue reads Dispatch's record again only once F's turn ends.
func TestAStopWithNoResultByItsBoundReturnsACardToDispatchsRead(t *testing.T) {
	held, files, clock := &pendingReads{reads: make(chan chan<- WithdrawalRead, 4)}, &journalFiles{}, &stopClock{}
	r := cancelRig(t, clock, func(cfg *Config) { cfg.Held, cfg.journalFile = held, files.open })
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "no-result"), nil, 0o600) })
	w := r.idleWatch()
	fc := r.dialInbox()
	fc.writeLine(marked("f", cancelF, "cancelscript queued,started,init,echo,line:F-started,waitinterrupt,gate:no-result,aborted:self"))
	turn := w.turnState("watch", true)
	r.logged(notJSONLogged("F-started"))
	cards := r.dialInbox()
	cards.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say the card ran")))
	testwait.Receive(t, "the first read of Dispatch's record of the card's Send", held.reads)
	g := r.dialInbox()
	g.writeLine(marked("g", cancelG, "say G ran"))
	r.logged("Envoy delivery g waits for the next step")
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.waitFor("the card's withdrawn record", func() bool { return r.journalHolds(JournalWithdrawn, heldTag(releasedCardEvent)) != nil })
	clock.raise(stopBound)
	stop.stopAnswer("stop", "not_taken")
	r.waitFor("the card given back", func() bool { return r.journalHolds(JournalReleased, heldTag(releasedCardEvent)) != nil })
	var again chan<- WithdrawalRead
	select {
	case again = <-held.reads:
	case <-time.After(5 * time.Second):
		t.Fatalf("Dispatch's record of the card's Send was not read again within 5 s of the card's release, F's turn still running; the bridge logged:\n%s", r.log)
	}
	r.release("no-result")
	r.waitFor("Claude Code to read G", func() bool { return r.writes(cancelG) == 1 })
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(heldTag(releasedCardEvent)) != 0 }) {
		t.Fatalf("Claude Code read the card before Dispatch's record was read again:\n%s", claudeRead(r.recorded()))
	}
	again <- WithdrawalRead{}
	if got := cards.answer(); got != (InboxAnswer{ID: releasedCardEvent, OK: true}) {
		t.Fatalf("the card got %+v, want taken once Dispatch's record showed no withdrawal", got)
	}
	writtenInOrder(t, r, cancelG, heldTag(releasedCardEvent))
	if slices.ContainsFunc(held.taken(), func(c heldCall) bool { return c.method == "WithdrawalReply" }) {
		t.Fatalf("the bridge posted a withdrawal of a card a stop that did not take gave back: %+v", held.taken())
	}
}

// A stop never waits on a read of the transcript. Its turn ends interrupted at once,
// while G, a person's Send it captured from the queue, waits for a read that decides it: before the
// first snapshot, the session's first read having failed, or after a step that ended a delivery
// with no echo; and every read fails, or one never ends. At its bound the stop is answered
// stopped, and G never reaches Claude Code. Before the first snapshot an earlier process may have
// written G, so G stays held until a read decides it. After the step a snapshot is loaded, which G
// was checked against as it came, so G was never written: it is withdrawn where a failed read
// leaves the step's own delivery undecided (withdrawCaptured), and otherwise at the bound, before
// any read ends. The stop names G where it withdrew G before its answer, as it does at once for a
// line whose client keeps the withdrawal itself; claude-envoy 7.3.0's line, here with no journal
// store, is withdrawn once its record is durable, after the answer, unnamed, and the bridge posts
// its withdrawal reply to Dispatch, which no answer told, so the Send never keeps Delivered. A
// bridge that answers such a stop not_taken runs G after the stopped turn; one with no bound on a
// read that never ends leaves G unanswered, held, until a read ends.
func TestAStopWhoseReadsBlockIsAnsweredStoppedAtItsBound(t *testing.T) {
	for _, row := range []struct {
		name                         string
		afterStep, readsFail, marked bool
		withdrawn                    []string
	}{
		{name: "before the first snapshot, every read fails", readsFail: true},
		{name: "before the first snapshot, a read never ends"},
		{name: "after a step with no echo, every read fails", afterStep: true, readsFail: true, withdrawn: []string{"dispatch-g"}},
		{name: "after a step with no echo, a read never ends", afterStep: true},
		{name: "after a step with no echo, a read never ends, a marked Send", afterStep: true, marked: true, withdrawn: []string{"dispatch-g"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock, dispatch := &stopClock{}, &fakeHeld{}
			r := startRigWith(t, nil, clock, func(cfg *Config) { cfg.Held = dispatch }, "--resume", sessionID)
			held := r.holdTranscriptIn("held")
			g := r.dialInbox()
			gLine := InboxDelivery{ID: "g", UUID: cancelG, Message: "dispatch-g", Content: "say G must not run", TakeReceipts: row.marked}
			var turn string
			var c *inboxClient
			failed := 0
			if row.afterStep {
				w, inbox := r.idleWatch(), r.dialInbox()
				inbox.writeLine(InboxDelivery{ID: "pasted", UUID: dispatchUUID, Message: "dispatch-pasted", Content: toolStop + " dropped"})
				finishTranscript(t, r.transcriptRead(held), "")
				turn = w.turnState("watch", true)
				r.expect("agent_start", nil)
				// The model frame proves that the bridge has read the step's init.
				if got := r.nextRaw()["type"]; got != "legion_set_model" {
					t.Fatalf("want the step's init before the stop, got %s", got)
				}
				g.writeLine(gLine)
				r.logged("Envoy delivery g waits for the next step")
				c = r.requestStop("stop", turn)
				r.waitInterrupts(1)
				r.release("stop-result")
				r.expect("message_end", nil)
				r.expect("agent_end", nil)
			} else {
				turn = r.beginStopPrompt(toolStop)
				g.writeLine(gLine)
				failed++
				r.readFails(held, failed)
				c = r.requestStop("stop", turn)
				r.waitInterrupts(1)
				r.release("stop-result")
				r.endPrompt("prompt", true)
			}
			// The step's end starts a read of the transcript at once.
			reading := r.transcriptRead(held)
			if row.readsFail {
				failed++
				r.failRead(held, reading, failed)
			}
			c.noAnswer()
			clock.raise(stopBound)
			c.stopAnswer("stop", "stopped", row.withdrawn...)
			withdrawn := "withdrawn by a stop of turn " + turn
			if row.afterStep {
				g.deliveryAnswer("g", withdrawn, "withdrawn")
			}
			if row.afterStep && !row.readsFail && !row.marked {
				r.reported(dispatch, heldCall{method: "WithdrawalReply", message: "dispatch-g", why: withdrawn})
			}
			g.noAnswer()
			if n := r.writes(cancelG); n != 0 {
				t.Fatalf("Claude Code read G, which the stop took out, %d times after the stopped turn:\n%s", n, claudeRead(r.recorded()))
			}
			// A read that then succeeds without G's row decides it: withdrawn, late. Where reads
			// failed, the clock's raise started the next read.
			if row.readsFail {
				reading = r.transcriptRead(held)
			}
			finishTranscript(t, reading, "")
			if !row.afterStep {
				g.deliveryAnswer("g", withdrawn, "withdrawn")
			}
			r.quiet()
			if n := r.writes(cancelG); n != 0 {
				t.Fatalf("Claude Code read G, which the stop took out, %d times:\n%s", n, claudeRead(r.recorded()))
			}
		})
	}
}

// A stop whose bound passes while a read that decides what it withdraws never ends is answered as
// its result decides. X, a step of the bridge's that Claude Code reports no state of, ends by its
// own result, not interrupted and with no echo, as the stop's interrupt lands, so the stop waits
// for a read that starts after that result, and that read never ends. The stop took nothing out,
// so it did not take: it is answered not_taken and drops its intent for X, so a restart decides X
// by X's own evidence. A bridge that answers such a stop not_taken keeping its intent has the restart
// decide X as a frame a stop targeted.
func TestAStopWhoseReadHangsIsAnsweredAsItsResultDecides(t *testing.T) {
	files, clock := &journalFiles{}, &stopClock{}
	r := cancelRig(t, clock, func(cfg *Config) { cfg.journalFile = files.open })
	hold := r.holdTranscriptIn("held")
	w := r.idleWatch()
	x := r.dialInbox()
	x.writeLine(marked("x", cancelE, "cancelscript init,line:X-started,waitinterrupt,result:self:0"))
	finishTranscript(t, r.transcriptRead(hold), "")
	turn := w.turnState("watch", true)
	r.logged(notJSONLogged("X-started"))
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.logged("stop stop waits for the native transcript to settle what it withdraws")
	r.transcriptRead(hold)
	stop.noAnswer()
	clock.raise(stopBound)
	stop.stopAnswer("stop", "not_taken")
	within(t, r, "the stop's intent for X dropped", func() bool { return r.journalHolds(JournalReleased, cancelE) != nil })
	again := r.crashed(files, nil, nil)
	within(t, again, "the restart to decide X", func() bool {
		l := again.log.String()
		return strings.Contains(l, "the restart leaves attempt "+cancelE) || strings.Contains(l, "the restart hands attempt "+cancelE) ||
			strings.Contains(l, "the restart withdraws attempt "+cancelE) || strings.Contains(l, "the restart takes attempt "+cancelE)
	})
	if strings.Contains(again.log.String(), "a stop targeted it") {
		t.Fatalf("the restart decided X as a frame a stop that did not take targeted:\n%s", again.log)
	}
}

// Bound-durable: one queue holds all three kinds of line a stop takes out or leaves, behind a
// frame that a Claude Code of unknown version reporting no lifecycle state ended its step without
// echoing or writing, which the read after that step leaves undecided, while Claude Code runs a turn
// of its own and reports nothing more (quietScript): G, the current claude-envoy's Send saved
// behind that input (saveBehind), C, claude-envoy 7.3.0's card queued once Dispatch's record
// showed no withdrawal, and P, a plain queued Send. The stop takes G and C out in the batch it
// makes durable before its cancel and interrupt; the quiet Claude Code answers neither, so the
// stop has no result by its bound and is answered not_taken. It gives G and C back once their
// released records are durable, and once Claude Code goes on, G, C and P each run once, in their
// order, with no refused line and no withdrawal reply. Its crash repeat comes after they ran: the
// restart, whose transcript holds their rows, withdraws nothing late and hands nothing over again.
// A bridge without the release rule leaves G and C withdrawn; one that gives them back with no
// released record has the restart withdraw them late.
func TestABoundDurableStopGivesBackEveryKindOfLineInItsQueue(t *testing.T) {
	for _, crash := range []bool{false, true} {
		t.Run(map[bool]string{false: "the released Sends run", true: "a crash after they ran"}[crash], func(t *testing.T) {
			held, again := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}, &fakeHeld{}
			files, clock := &journalFiles{}, &advanceClock{}
			r := quietRig(t, clock, func(cfg *Config) { cfg.Held, cfg.journalFile = held, files.open })
			t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "thaw"), nil, 0o600) })
			w := r.idleWatch()
			frozen := r.dialInbox()
			turn := quietFrame(t, r, w, frozen, "frozen", dispatchUUID, quietScript)
			clock.advance(time.Second)
			gLine, _ := guardedSend(t, "g", "dispatch-g", 2, sendScript)
			gUUID := gLine["uuid"].(string)
			g := r.dialInbox()
			g.writeLine(gLine)
			r.logged("Envoy delivery g waits behind an input Claude Code has not decided")
			g.undecidedAnswer("g")
			cards := r.dialInbox()
			cards.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say the card ran")))
			r.logged("Envoy delivery " + releasedCardEvent + " is a card of Dispatch message " + releasedCardMessage + ", which Dispatch records no stop withdrew")
			p := r.dialInbox()
			p.writeLine(InboxDelivery{ID: "p", UUID: cancelN, Message: "dispatch-p", Content: "say P ran"})
			r.logged("Envoy delivery p waits behind an input Claude Code has not decided")
			stop := r.requestStop("stop", turn)
			r.waitFor("Claude Code to read the stop's cancel", func() bool { return strings.Contains(r.recorded(), "cancel_async_message") })
			for _, uuid := range []string{gUUID, heldTag(releasedCardEvent)} {
				if r.journalHolds(JournalWithdrawn, uuid) == nil {
					t.Fatalf("the stop pressed before the withdrawal of %s was durable:\n%+v", uuid, r.journal())
				}
			}
			clock.advance(stopBound)
			stop.stopAnswer("stop", "not_taken")
			receipts := r.receiptClient("receipts")
			r.release("thaw")
			r.takenByEchoOrRow("frozen")
			receipts.receipt(JournalAckSettled, "frozen", dispatchUUID, 0)
			r.waitFor("Claude Code to read G, C and P", func() bool { return r.writes(cancelN) == 1 })
			writtenInOrder(t, r, dispatchUUID, gUUID, heldTag(releasedCardEvent), cancelN)
			receipts.receipt(JournalAckSettled, "g", gUUID, 0)
			if got := cards.answer(); got != (InboxAnswer{ID: releasedCardEvent, OK: true}) {
				t.Fatalf("the card got %+v, want taken", got)
			}
			if got := p.answer(); got != (InboxAnswer{ID: "p", OK: true}) {
				t.Fatalf("P got %+v, want taken", got)
			}
			replied := func(h *fakeHeld) bool {
				return slices.ContainsFunc(h.taken(), func(c heldCall) bool { return c.method == "WithdrawalReply" })
			}
			if replied(held) || r.journalHolds(JournalRefused, gUUID) != nil {
				t.Fatalf("a stop that did not take refused G or posted a withdrawal: %+v\n%+v", held.taken(), r.journal())
			}
			if !crash {
				return
			}
			transcript := filepath.Join(filepath.Dir(r.record), "projects", "project", sessionID+".jsonl")
			rows, err := os.ReadFile(transcript)
			if err != nil {
				t.Fatal(err)
			}
			restarted := r.crashed(files, nil, func(cfg *Config) {
				cfg.Held = again
				writeRestored(t, filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl"), string(rows))
			})
			within(t, restarted, "the restart to decide G", func() bool {
				return strings.Contains(restarted.log.String(), "the restart takes attempt "+gUUID)
			})
			if testwait.Holds(time.Second, 5*time.Millisecond, func() bool {
				return restarted.writes(dispatchUUID)+restarted.writes(gUUID)+restarted.writes(heldTag(releasedCardEvent))+restarted.writes(cancelN) != 0 ||
					strings.Contains(restarted.log.String(), "the restart withdraws") || strings.Contains(restarted.log.String(), "over no more") || replied(again)
			}) {
				t.Fatalf("the restart withdrew late or handed a line over again; it logged:\n%s\nClaude Code read:\n%s\nDispatch got: %+v", restarted.log, claudeRead(restarted.recorded()), again.taken())
			}
		})
	}
}

// heldQueue is a Bound-durable queue a stop took lines out of: behind a frame that a Claude Code of
// unknown version reporting no lifecycle state ended its step without echoing or writing, which the
// read after that step leaves undecided, while Claude Code runs a turn of its own and reports
// nothing more (quietScript), G, the current claude-envoy's Send saved behind that input, C,
// claude-envoy 7.3.0's card queued once Dispatch's record showed no withdrawal, and P, a plain
// queued Send, wait when the stop of that turn presses; the stop took G and C out in the batch it
// made durable before its cancel, and has no result, the quiet Claude Code answering neither. With
// legacy, L, claude-envoy 7.3.0's own line of a person's Send, which owes its client no receipt, is
// saved behind that input after P, and the stop takes it out with G.
type heldQueue struct {
	r                      *rig
	clock                  *advanceClock
	held                   *fakeHeld
	gLine                  map[string]any
	gUUID                  string
	frozen, g, cards, p, l *inboxClient
	stop                   *inboxClient
	card                   map[string]any
}

// legacyLineID is L's Dispatch message, the wire id of claude-envoy 7.3.0's line of it.
const legacyLineID = "dispatch-l"

// queueBehindFrozen presses a stop of a heldQueue whose journal writes through files, with
// configure, where set, changing the bridge's Config, and L queued where legacy is set, and answers
// that queue once the stop's withdrawals of G and C, and L's, are durable and its bound has not
// passed.
func queueBehindFrozen(t *testing.T, files *journalFiles, configure func(*Config), legacy bool) *heldQueue {
	t.Helper()
	q := &heldQueue{held: &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}, clock: &advanceClock{}}
	q.r = quietRig(t, q.clock, func(cfg *Config) {
		cfg.Held, cfg.journalFile = q.held, files.open
		if configure != nil {
			configure(cfg)
		}
	})
	r := q.r
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "thaw"), nil, 0o600) })
	w := r.idleWatch()
	q.frozen = r.dialInbox()
	turn := quietFrame(t, r, w, q.frozen, "frozen", dispatchUUID, quietScript)
	q.clock.advance(time.Second)
	q.gLine, _ = guardedSend(t, "g", "dispatch-g", 2, sendScript)
	q.gUUID = q.gLine["uuid"].(string)
	q.g = r.dialInbox()
	q.g.writeLine(q.gLine)
	r.logged("Envoy delivery g waits behind an input Claude Code has not decided")
	q.g.undecidedAnswer("g")
	q.card = releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say the card ran"))
	q.cards = r.dialInbox()
	q.cards.writeLine(q.card)
	r.logged("Envoy delivery " + releasedCardEvent + " is a card of Dispatch message " + releasedCardMessage + ", which Dispatch records no stop withdrew")
	q.p = r.dialInbox()
	q.p.writeLine(InboxDelivery{ID: "p", UUID: cancelN, Message: "dispatch-p", Content: "say P ran"})
	r.logged("Envoy delivery p waits behind an input Claude Code has not decided")
	withdrawn := []string{q.gUUID, heldTag(releasedCardEvent)}
	if legacy {
		q.l = r.dialInbox()
		q.l.writeLine(InboxDelivery{ID: legacyLineID, Message: legacyLineID, Content: "say L ran"})
		q.l.deliveryAnswer(legacyLineID, errHeldLine.Error(), "")
		withdrawn = append(withdrawn, heldTag(legacyLineID))
	}
	q.stop = r.requestStop("stop", turn)
	r.waitFor("Claude Code to read the stop's cancel", func() bool { return strings.Contains(r.recorded(), "cancel_async_message") })
	for _, uuid := range withdrawn {
		if r.journalHolds(JournalWithdrawn, uuid) == nil {
			t.Fatalf("the stop pressed before the withdrawal of %s was durable:\n%+v", uuid, r.journal())
		}
	}
	return q
}

// A stop's withdrawal is provisional until its outcome: a line of a Send the stop holds out of
// its queue gets no answer while the stop waits, though the withdrawal's record is durable. G
// offered again, as its client does after a restart, and C offered again once Dispatch's record
// again shows no withdrawal, each wait on the line the stop holds. The stop has no result by its
// bound and gives G and C back, so each runs once, in its order, and every line of it is answered
// taken, with no refused line and no withdrawal reply. A bridge that indexes the withdrawal live
// once its record is durable answers both lines withdrawn during the wait, and then runs G and C.
func TestALineOfASendAStopHoldsWaitsForTheStopsOutcome(t *testing.T) {
	q := queueBehindFrozen(t, &journalFiles{}, nil, false)
	r := q.r
	gAgain := r.dialInbox()
	gAgain.writeLine(q.gLine)
	cardAgain := r.dialInbox()
	cardAgain.writeLine(q.card)
	gAgain.noAnswer()
	cardAgain.noAnswer()
	r.logged("Envoy delivery g is a resubmission of a frame Claude Code has not decided")
	r.waitFor("the card offered again to wait on the card the stop holds", func() bool {
		return strings.Count(r.log.String(), "Envoy delivery "+releasedCardEvent+" is a card of Dispatch message "+releasedCardMessage+", which Dispatch records no stop withdrew") == 2
	})
	q.clock.advance(stopBound)
	q.stop.stopAnswer("stop", "not_taken")
	r.release("thaw")
	r.waitFor("Claude Code to read G, C and P", func() bool { return r.writes(cancelN) == 1 })
	writtenInOrder(t, r, dispatchUUID, q.gUUID, heldTag(releasedCardEvent), cancelN)
	r.takenOnceSynced(gAgain, "g")
	for _, c := range []struct {
		client *inboxClient
		id     string
	}{{q.cards, releasedCardEvent}, {cardAgain, releasedCardEvent}, {q.p, "p"}} {
		if got := c.client.answer(); got != (InboxAnswer{ID: c.id, OK: true}) {
			t.Fatalf("%s got %+v, want taken: the stop did not take", c.id, got)
		}
	}
	if slices.ContainsFunc(q.held.taken(), func(c heldCall) bool { return c.method == "WithdrawalReply" }) || r.journalHolds(JournalRefused, q.gUUID) != nil {
		t.Fatalf("a stop that did not take refused G or posted a withdrawal: %+v\n%+v", q.held.taken(), r.journal())
	}
}

// A journal rewrite during a stop's wait keeps the records of a Send whose withdrawal is still
// provisional: the journal rewrites itself after each append, so after the batch the stop makes
// durable before its cancel. The stop has no result by its bound and gives G and L back, and the
// bridge crashes before G runs: the journal still holds G's and L's saved frames, so the restart
// hands G over once. L owes its client no receipt, so only the withdrawal's being provisional keeps
// its records: a bridge that settles a Send's records on its provisional withdrawal drops L's held
// record at that rewrite.
func TestARewriteDuringAStopsWaitKeepsTheSendItGivesBack(t *testing.T) {
	files := &journalFiles{}
	q := queueBehindFrozen(t, files, func(cfg *Config) { cfg.rewriteEvery = 1 }, true)
	r := q.r
	q.clock.advance(stopBound)
	q.stop.stopAnswer("stop", "not_taken")
	for _, line := range []struct{ name, uuid string }{{"G", q.gUUID}, {"L", heldTag(legacyLineID)}} {
		r.waitFor(line.name+"'s released record", func() bool { return r.journalHolds(JournalReleased, line.uuid) != nil })
		if r.journalHolds(JournalHeld, line.uuid) == nil {
			t.Fatalf("a rewrite during the stop's wait dropped %s's saved frame, which the stop gave back:\n%+v", line.name, r.journal())
		}
	}
	restarted := r.crashed(files, nil, func(cfg *Config) { cfg.Held = &fakeHeld{} })
	// The restart may hand the frozen frame over once more, ahead of G.
	if err := os.WriteFile(filepath.Join(filepath.Dir(restarted.record), "thaw"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	within(t, restarted, "the restart to hand G over", func() bool { return restarted.writes(q.gUUID) == 1 })
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return restarted.writes(q.gUUID) > 1 }) {
		t.Fatalf("the restart handed G over %d times, want once:\n%s", restarted.writes(q.gUUID), claudeRead(restarted.recorded()))
	}
}

// decided waits for the restarted bridge r to decide the attempt uuid an earlier bridge handed over.
func decided(t *testing.T, r *rig, uuid string) {
	t.Helper()
	within(t, r, "the restart to decide attempt "+uuid, func() bool {
		l := r.log.String()
		return slices.ContainsFunc([]string{"leaves", "hands", "takes", "withdraws"}, func(verb string) bool {
			return strings.Contains(l, "the restart "+verb+" attempt "+uuid)
		})
	})
}

// A crash before a stop's outcome leaves its withdrawals standing, and the restart confirms them,
// so the journal stays bounded. The stop has taken G, the current claude-envoy's Send saved behind
// an undecided input, out of the queue, and the bridge crashes before the stop's bound. The restart
// finds G's withdrawal standing: it never hands G over, records G's refusal once, so G's client
// hears of the withdrawal, and records the withdrawal that confirms it. A second restart finds it
// confirmed and records neither again. A restart that leaves the withdrawal unconfirmed keeps G's
// records for good, never settled by any rewrite.
func TestARestartAfterACrashDuringAStopsWaitConfirmsItsWithdrawals(t *testing.T) {
	files := &journalFiles{}
	q := queueBehindFrozen(t, files, nil, false)
	count := func(r *rig, kind JournalKind, provisional bool) int {
		n := 0
		for _, record := range r.journal() {
			if record.Kind == kind && record.UUID == q.gUUID && record.Provisional == provisional {
				n++
			}
		}
		return n
	}
	restarted := q.r.crashed(files, nil, func(cfg *Config) { cfg.Held = &fakeHeld{} })
	decided(t, restarted, dispatchUUID)
	within(t, restarted, "the restart to confirm G's withdrawal", func() bool { return count(restarted, JournalWithdrawn, false) == 1 })
	if n := count(restarted, JournalRefused, false); n != 1 {
		t.Fatalf("the restart recorded %d refusals of G, want one:\n%+v", n, restarted.journal())
	}
	again := restarted.crashed(files, nil, func(cfg *Config) { cfg.Held = &fakeHeld{} })
	decided(t, again, dispatchUUID)
	again.quiet()
	if w, p, f := count(again, JournalWithdrawn, false), count(again, JournalWithdrawn, true), count(again, JournalRefused, false); w != 1 || p != 1 || f != 1 {
		t.Fatalf("after a second restart the journal holds %d confirmed and %d provisional withdrawals and %d refusals of G, want one each:\n%+v", w, p, f, again.journal())
	}
	if n := restarted.writes(q.gUUID) + again.writes(q.gUUID); n != 0 {
		t.Fatalf("a restart handed G over %d times, though a stop withdrew it before the crash", n)
	}
}

// A line of a claude-envoy 7.3.0 card offered again while a stop holds the card gets the held
// card's answer where the stop takes: the turn ends interrupted, so the stop is answered stopped
// naming the card's Send, and the card and the line offered again are both answered withdrawn, and
// neither runs. A bridge whose withdrawal answers only the line it held leaves the line offered
// again with no answer.
func TestALineOfASendAStopHoldsIsWithdrawnWithItWhereTheStopTakes(t *testing.T) {
	held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}
	r := cancelRig(t, &stopClock{}, func(cfg *Config) { cfg.Held = held })
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "e-result"), nil, 0o600) })
	w := r.idleWatch()
	e := r.dialInbox()
	e.writeLine(marked("e", cancelE, "cancelscript queued,started,init,echo,line:E-started,waitinterrupt,gate:e-result,aborted:self"))
	turn := w.turnState("watch", true)
	r.logged(notJSONLogged("E-started"))
	card := releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say the card must not run"))
	cards := r.dialInbox()
	cards.writeLine(card)
	r.logged("Envoy delivery " + releasedCardEvent + " waits for the next step")
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.waitFor("the card's withdrawn record", func() bool { return r.journalHolds(JournalWithdrawn, heldTag(releasedCardEvent)) != nil })
	again := r.dialInbox()
	again.writeLine(card)
	again.noAnswer()
	r.waitFor("the card offered again to wait on the card the stop holds", func() bool {
		return strings.Count(r.log.String(), "Envoy delivery "+releasedCardEvent+" is a card of Dispatch message "+releasedCardMessage+", which Dispatch records no stop withdrew") == 2
	})
	r.release("e-result")
	stop.stopAnswer("stop", "stopped", releasedCardMessage)
	cards.withdrawnAnswer(releasedCardEvent)
	if got, answered := again.answerWithin(5 * time.Second); !answered || got.ID != releasedCardEvent || got.Code != "withdrawn" {
		t.Fatalf("the card offered again got %+v (answered %t), want withdrawn with the card the stop held", got, answered)
	}
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return strings.Contains(claudeRead(r.recorded()), "must not run") }) {
		t.Fatalf("Claude Code read the withdrawn card's Send:\n%s", claudeRead(r.recorded()))
	}
}

// A line of a claude-envoy 7.3.0 card offered again while a stop holds the card, which the stop
// took off Dispatch's read, waits on that card. The stop has no result by its bound and gives the
// card back to Dispatch's read, which now shows the Send withdrawn, by Dispatch itself: the card
// and the line offered again are both answered withdrawn, and neither runs. A bridge that refuses
// only the cards that waited on that read leaves the line offered again with no answer.
func TestALineOfACardAStopGaveBackGetsTheWithdrawalDispatchRecords(t *testing.T) {
	held, files, clock := &pendingReads{reads: make(chan chan<- WithdrawalRead, 4)}, &journalFiles{}, &stopClock{}
	r := cancelRig(t, clock, func(cfg *Config) { cfg.Held, cfg.journalFile = held, files.open })
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "no-result"), nil, 0o600) })
	w := r.idleWatch()
	fc := r.dialInbox()
	fc.writeLine(marked("f", cancelF, "cancelscript queued,started,init,echo,line:F-started,waitinterrupt,gate:no-result,aborted:self"))
	turn := w.turnState("watch", true)
	r.logged(notJSONLogged("F-started"))
	card := releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say the card must not run"))
	cards := r.dialInbox()
	cards.writeLine(card)
	testwait.Receive(t, "the first read of Dispatch's record of the card's Send", held.reads)
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.waitFor("the card's withdrawn record", func() bool { return r.journalHolds(JournalWithdrawn, heldTag(releasedCardEvent)) != nil })
	again := r.dialInbox()
	again.writeLine(card)
	testwait.Receive(t, "the read of Dispatch's record for the card offered again", held.reads) <- WithdrawalRead{}
	r.logged("Envoy delivery " + releasedCardEvent + " is a card of Dispatch message " + releasedCardMessage + ", which Dispatch records no stop withdrew")
	again.noAnswer()
	clock.raise(stopBound)
	stop.stopAnswer("stop", "not_taken")
	testwait.Receive(t, "Dispatch's record read again for the card given back", held.reads) <- WithdrawalRead{Withdrawn: true}
	cards.withdrawnAnswer(releasedCardEvent)
	if got, answered := again.answerWithin(5 * time.Second); !answered || got.ID != releasedCardEvent || got.Code != "withdrawn" {
		t.Fatalf("the card offered again got %+v (answered %t), want withdrawn with the card Dispatch records withdrawn", got, answered)
	}
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return strings.Contains(claudeRead(r.recorded()), "must not run") }) {
		t.Fatalf("Claude Code read the withdrawn card's Send:\n%s", claudeRead(r.recorded()))
	}
}

// A person's Send F of the current claude-envoy, whose line is marked rehand_uuid and which Claude
// Code dropped for good at a prompt_check result, comes again while E's turn runs: it waits in the
// bridge's queue behind that turn, its row announced and acknowledged, and the Stop of the turn
// withdraws it. Once F is withdrawn, nothing of it holds the queue: the person's Send G that then
// waits behind N's running turn, past 20 s, is never reported held behind_undecided, and goes to
// Claude Code once that turn ends. A bridge that keeps the withdrawn frame's row announcement reads
// it as a frame Claude Code may never take, and reports each later Send that waits 20 s behind a
// running turn held behind an earlier message whose arrival is not known.
func TestAStopThatWithdrawsAFrameHandedOverAgainHoldsNoLaterSend(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r := lifecycleShown(t, held, clock)
	w := r.idleWatch()
	receipts := r.rehandReceipts("receipts")
	inbox := r.dialInbox()
	inbox.writeLine(rehanded("f", cancelF, "script queued,started,init,result:self:0:pc,cancelled"))
	switch got := inbox.lineFor("the answer of f"); {
	case got.ID == "f" && !got.OK && got.Error == errNotTaken.Error():
	case got.ID == "f" && !got.OK && got.Code == codeUndecided:
		refused := receipts.lineFor("the refused line of f")
		for refused.Kind != JournalAckRefused || refused.ID != "f" {
			refused = receipts.lineFor("the refused line of f")
		}
	default:
		t.Fatalf("F got %+v, want not taken, or undecided and then its refused line; the bridge logged:\n%s", got, r.log)
	}
	w.turnState("watch", true)
	w.turnState("watch", false)
	e := r.dialInbox()
	e.writeLine(marked("e", cancelE, "cancelscript queued,started,init,echo,waitinterrupt,aborted:self,completed"))
	turn := w.turnState("watch", true)
	r.takenByEchoOrRow("e")
	inbox.writeLine(rehanded("f", cancelF, "say the withdrawn Send ran"))
	row := handedAgain(t, r, receipts, "f", cancelF)
	r.logged("the row " + row + " of Envoy delivery f is acknowledged")
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	stop.stopAnswer("stop", "stopped", "dispatch-f")
	inbox.deliveryAnswer("f", "withdrawn by a stop of turn "+turn, "withdrawn")
	chain := r.dialInbox()
	chain.writeLine(marked("n", cancelN, runningScript))
	r.takenByEchoOrRow("n")
	gLine, gAttempt := guardedSend(t, "g", "dispatch-g", 2, sendScript)
	chain.writeLine(gLine)
	r.logged("Envoy delivery g waits for the next step")
	clock.advance(10 * unreadBound)
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool {
		return slices.Contains(attemptReasons(held.taken(), gAttempt), HeldBehindUndecided)
	}) {
		t.Fatalf("G, behind a running turn after the Stop withdrew F, was reported held behind_undecided:\n%s\nthe bridge logged:\n%s", heldCallsString(held.taken()), r.log)
	}
	r.release("run")
	r.takenOnceSynced(chain, "n")
	r.takenOnceSynced(chain, "g")
	if n := r.writes(row); n != 0 {
		t.Fatalf("Claude Code read the withdrawn Send under row %s %d times:\n%s", row, n, claudeRead(r.recorded()))
	}
	writtenInOrder(t, r, cancelF, cancelE, cancelN, gLine["uuid"].(string))
}
