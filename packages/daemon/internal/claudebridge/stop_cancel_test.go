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

const (
	cancelE = "1e1e1e1e-1e1e-4e1e-8e1e-1e1e1e1e1e1e"
	cancelF = "2f2f2f2f-2f2f-4f2f-8f2f-2f2f2f2f2f2f"
	cancelG = "3a3a3a3a-3a3a-4a3a-8a3a-3a3a3a3a3a3a"
	cancelN = "4b4b4b4b-4b4b-4b4b-8b4b-4b4b4b4b4b4b"
	cancelH = "7d7d7d7d-7d7d-4d7d-8d7d-7d7d7d7d7d7d"
)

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

func cancelRig(t *testing.T, clock Clock, configure func(*Config)) *rig {
	t.Helper()
	return startRigWith(t, readAhead, clock, configure, "-p", "--resume", sessionID)
}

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

func cancelledBeforeInterrupt(t *testing.T, r *rig, uuid string) {
	t.Helper()
	recorded := r.recorded()
	cancel := strings.Index(recorded, `"message_uuid":"`+uuid+`"`)
	interrupt := strings.Index(recorded, `"subtype":"interrupt"`)
	if cancel < 0 || interrupt < 0 || cancel > interrupt {
		t.Fatalf("Claude Code read the stop's interrupt with no cancel_async_message of %s before it:\n%s", uuid, claudeRead(recorded))
	}
}

func noCancel(t *testing.T, r *rig) {
	t.Helper()
	if read := claudeRead(r.recorded()); strings.Contains(read, "cancel_async_message") {
		t.Fatalf("Claude Code read a cancel_async_message:\n%s", read)
	}
}

func runsNext(t *testing.T, r *rig) {
	t.Helper()
	n := r.dialInbox()
	n.writeLine(marked("n", cancelN, sendScript))
	r.takenOnceSynced(n, "n")
	if !strings.Contains(r.log.String(), "Envoy delivery n starts a turn") {
		t.Fatalf("N did not start a turn at once; the bridge logged:\n%s", r.log)
	}
}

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
				clock.raise(2*time.Second - pressBound)
			}
			stop.stopAnswer("stop", "stopped")
			if got, answered := f.answerWithin(2 * time.Second); answered && got.Code == "withdrawn" {
				t.Fatalf("the frame whose cancel Claude Code did not answer true was answered %+v, withdrawn; the bridge logged:\n%s", got, r.log)
			}
		})
	}
}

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

func preLifecycleJournalRig(t *testing.T, files *journalFiles, clock Clock) *rig {
	t.Helper()
	r := startRigWith(t, readAhead, clock, func(cfg *Config) {
		cfg.journalFile = files.open
		answerVersion(t, cfg, preLifecycleVersion)
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	return r
}

func cancelledSend(legacy bool, script string) (map[string]any, string, string, string) {
	if legacy {
		return releasedSendLine(releasedCardMessage, script), heldTag(releasedCardMessage), releasedCardMessage, releasedCardMessage
	}
	return marked("f", cancelF, script), cancelF, "f", "dispatch-f"
}

func holding(files *journalFiles, hold bool) {
	files.mu.Lock()
	files.hold = hold
	files.mu.Unlock()
}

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

func TestAStopCancelsNoAgentsMessage(t *testing.T) {
	r := cancelRig(t, &stopClock{}, nil)
	_, turn, ac := queueBehindOwnTurn(t, r, map[string]any{"id": "agent", "uuid": cancelF,
		"content": "cancelscript queued,init,line:F-queued,waitinterrupt,aborted,started,init,echo,waitinterrupt,aborted:self,completed"})
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(2)
	noCancel(t, r)
	stop.stopAnswer("stop", "stopped")
	if got := ac.answer(); got != (InboxAnswer{ID: "agent", OK: true}) {
		t.Fatalf("the agent's message got %+v, want taken", got)
	}
}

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

func TestARestartDoesNotHandOverAFrameAStopTargeted(t *testing.T) {
	for _, row := range []struct {
		name        string
		f           map[string]any
		fUUID, fMsg string
	}{
		{name: "marked line", f: marked("f", cancelF, "cancelscript line:F-queued,cancel:false,waitinterrupt"), fUUID: cancelF, fMsg: "dispatch-f"},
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

const dueWait = 5 * time.Second

func within(t *testing.T, r *rig, what string, holds func() bool) {
	t.Helper()
	if !testwait.Holds(dueWait, 5*time.Millisecond, holds) {
		t.Fatalf("waited %s for %s; the bridge logged:\n%s\nClaude Code read:\n%s", dueWait, what, r.log, claudeRead(r.recorded()))
	}
}

func TestAStopCancelsNoStartedFrame(t *testing.T) {
	r := cancelRig(t, &stopClock{}, nil)
	_, turn, fc := queueBehindOwnTurn(t, r, marked("f", cancelF,
		"cancelscript queued,started,init,line:F-queued,waitinterrupt,echo,aborted:self,cancelled"))
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	noCancel(t, r)
	stop.stopAnswer("stop", "stopped")
	r.takenOnceSynced(fc, "f")
	if testwaitAnswer(fc) {
		t.Fatal("F got a second answer")
	}
}

func testwaitAnswer(c *inboxClient) bool {
	_, answered := c.answerWithin(300 * time.Millisecond)
	return answered
}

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

func withdrawnForGood(r *rig, uuid string) bool {
	return slices.ContainsFunc(r.journal(), func(record JournalRecord) bool {
		return record.Kind == JournalWithdrawn && record.UUID == uuid && !record.Provisional
	})
}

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

func TestAStopWithdrawsEachSendOnce(t *testing.T) {
	for _, after := range []string{"one bridge", "a restart once the withdrawals are durable", "a crash before the withdrawals are confirmed"} {
		t.Run(after, func(t *testing.T) {
			files, clock := &journalFiles{}, &advanceClock{}
			files.holdSyncs(t)
			holding(files, false)
			r := lifecycleShownWith(t, clock, func(cfg *Config) { cfg.journalFile = files.open })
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

func (c *inboxClient) stopAnswerNaming(id, outcome string, withdrawn ...string) {
	c.t.Helper()
	var got stopWireAnswer
	c.readLine(&got)
	if got.ID != id || !got.OK || got.Error != "" || got.Code != "" || got.Outcome != outcome || got.Withdrawn == nil ||
		!slices.Equal(slices.Sorted(slices.Values(got.Withdrawn)), slices.Sorted(slices.Values(withdrawn))) {
		c.t.Fatalf("stop answer %+v, want %s ok %s, withdrawn %q in any order", got, id, outcome, withdrawn)
	}
}

func pressedWithin(r *rig) bool {
	return testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool {
		return r.interruptCount() > 0 || strings.Contains(r.recorded(), "cancel_async_message")
	})
}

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

func TestAStopWhoseInterruptHasNoAnswerAndThatWithdrewNothingIsNotTaken(t *testing.T) {
	clock := &stopClock{}
	r := cancelRig(t, clock, nil)
	w := r.idleWatch()
	e := r.dialInbox()
	e.writeLine(marked("e", cancelE, "script queued,started,init,line:E-started,gate:thaw"))
	turn := w.turnState("watch", true)
	r.waitFor("Claude Code to read E", func() bool { return r.writes(cancelE) == 1 })
	r.logged(notJSONLogged("E-started"))
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	stop.noAnswer()
	clock.raise(stopBound)
	stop.stopAnswer("stop", "not_taken")
	r.release("thaw")
}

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

type stalledStop struct {
	r           *rig
	clock       *stopClock
	sink        *stopStallStore
	release     func()
	w, fc, stop *inboxClient
	turn        string
}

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

func (s *stalledStop) withdrawnOnceTheStoreRecords(t *testing.T) {
	t.Helper()
	s.fc.deliveryAnswer("f", "withdrawn by a stop of turn "+s.turn, "withdrawn")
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

const stoppedInAnOutage = "cancelscript queued,line:F-queued,cancel:true,waitinterrupt"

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

func TestAStopAnsweredInAStoreOutageAnswersNothingTwiceOnceTheStoreRecords(t *testing.T) {
	s := pressWhileTheStoreStalls(t, nil, stoppedInAnOutage)
	s.answeredStopped(t)
	s.release()
	s.withdrawnOnceTheStoreRecords(t)
}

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

type faultedStop struct {
	r           *rig
	clock       *stopClock
	files       *journalFiles
	w, fc, stop *inboxClient
	turn        string
}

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

func TestAStopWhoseJournalFailsFromItsPressIsAnsweredFromTheInterruptedTurnsHeldResult(t *testing.T) {
	s := pressWhileTheJournalFails(t, "cancelscript queued,started,init,line:F-started,gate:press,waitinterrupt,echo,result:self:1:stop", "F-started")
	noCancel(t, s.r)
	s.answeredStopped(t)
	s.fc.noAnswer()
	s.recordsAgain(t)
}

func TestAStopWhoseJournalFailsFromItsPressReadsTheFalseAnswerToItsCancelFromHeldLines(t *testing.T) {
	s := pressWhileTheJournalFails(t, "cancelscript queued,line:F-queued,gate:press,started,cancel:false,init,waitinterrupt,echo,result:self:1:stop", "F-queued")
	cancelledBeforeInterrupt(t, s.r, cancelF)
	s.answeredStopped(t)
	s.fc.noAnswer()
	s.recordsAgain(t)
}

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

type stallOrder struct {
	name, script string
	gates        []string
}

var stallOrders = []stallOrder{
	{"2.1.311 F queued", stoppedInAnOutage, nil},
	{"2.1.310 F started", "cancelscript queued,line:F-queued,gate:start,started,cancel:false,waitinterrupt,init:self,result:self:0:pcstop,cancelled", []string{"start"}},
	{"2.1.310 F started behind a command's rows", "cancelscript queued,line:F-queued,gate:start,command:started,command:completed,started,cancel:false,waitinterrupt,init:self,result:self:0:pcstop,cancelled", []string{"start"}},
	{"2.1.310 F started in a command's block", "cancelscript queued,command:started,line:F-queued,gate:start,started,cancel:false,waitinterrupt,init:self,result:self:0:pcstop,cancelled", []string{"start"}},
}

func stallOrderNamed(t *testing.T, name string) stallOrder {
	t.Helper()
	i := slices.IndexFunc(stallOrders, func(o stallOrder) bool { return o.name == name })
	if i < 0 {
		t.Fatalf("no stall order named %q", name)
	}
	return stallOrders[i]
}

func (s *stalledStop) stoppedAtMargin(t *testing.T) {
	t.Helper()
	s.answeredStopped(t)
	if got, ended := s.w.answerWithin(200 * time.Millisecond); ended {
		t.Fatalf("the turns watch reported %+v before the store returned; the bridge logged:\n%s", got, s.r.log)
	}
	s.fc.noAnswer()
}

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

func TestAStopAnsweredInAStoreStallKeepsItsSendWithdrawnAcrossACrash(t *testing.T) {
	order := stallOrderNamed(t, "2.1.310 F started behind a command's rows")
	s := pressWhileTheStoreStalls(t, nil, order.script, order.gates...)
	s.stoppedAtMargin(t)
	data, err := os.ReadFile(claudelaunch.JournalPath(filepath.Dir(s.r.record), sessionID))
	if err != nil {
		t.Fatal(err)
	}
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

func TestAStopInAStoreStallIsAnsweredByTheStepsOwnResultHeldBeforeItsDrop(t *testing.T) {
	s := pressWhileTheStoreStalls(t, nil, "cancelscript queued,line:F-queued,gate:start,started,result:self:1,cancel:true,waitinterrupt", "start")
	s.stop.noAnswer()
	s.release()
	got, answered := s.stop.answerWithin(interruptBound)
	if !answered || got.ID != "stop" || !got.OK || got.Outcome != stopNothing || len(got.Withdrawn) != 0 {
		t.Fatalf("the stop was answered %+v (%t), want %s by F's own result, naming nothing; the bridge logged:\n%s", got, answered, stopNothing, s.r.log)
	}
}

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
		r.prompt("prompt", floodedTurn)
		turn := w.turnState("watch", true)
		stop := deferStop(r, turn)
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
			if got, ok := offer.answerWithin(10 * time.Second); !ok || got.ID != "a" || !got.OK || got.Error != "" || got.Code != "" {
				t.Fatalf("after the restart the agent's offer was answered %+v (answered %t) within 10s, want taken; the bridge logged:\n%s", got, ok, again.log)
			}
			if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return again.writes(agentUUID) > 1 }) || again.writes(agentUUID) != 1 {
				t.Fatalf("after the restart Claude Code read the agent's message %d times, want once; the bridge logged:\n%s", again.writes(agentUUID), again.log)
			}
		})
	}
}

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

const owedReadSucceeds = rereadDelay + 2*rereadDelay

func owedRestart(t *testing.T) (*rig, *journalFiles, *stopClock) {
	t.Helper()
	r, files, clock, unreadable := owedRestartUnread(t)
	if err := os.RemoveAll(unreadable); err != nil {
		t.Fatal(err)
	}
	return r, files, clock
}

func owedRestartUnread(t *testing.T) (r *rig, files *journalFiles, clock *stopClock, unreadable string) {
	t.Helper()
	seed, _ := earlierHandover(t, []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}}, nil, nil)
	files, clock = &journalFiles{}, &stopClock{}
	files.holdSyncs(t)
	holding(files, false)
	r = startRigWith(t, readAhead, clock, func(cfg *Config) {
		cfg.journalFile = files.open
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

func owedNeverRuns(t *testing.T, r *rig) {
	t.Helper()
	if testwait.Holds(2*time.Second, 5*time.Millisecond, func() bool { return r.writes(dispatchUUID) != 0 }) {
		t.Fatalf("Claude Code read the owed Send the stop targeted:\n%s", claudeRead(r.recorded()))
	}
	r.waitFor("the late withdrawal", func() bool { return r.journalHolds(JournalWithdrawn, dispatchUUID) != nil })
}

var floodedTurn = fmt.Sprintf("cancelscript queued,started,init,echo,burst:%d,gate:own-result,splitresult:result-end,completed,flood:0", floodBurst)

const floodBurst = 3 * framesHighWater

func deferredStop(r *rig, turn string) *inboxClient {
	r.t.Helper()
	stop := deferStop(r, turn)
	endFloodedTurn(r)
	return stop
}

func deferStop(r *rig, turn string) *inboxClient {
	r.t.Helper()
	r.logged("Claude Code's output waits until it reads them")
	stop := r.requestStop("stop", turn)
	r.logged("stop stop waits for Claude Code's output")
	return stop
}

func endFloodedTurn(r *rig) {
	r.t.Helper()
	r.release("own-result")
	r.waitFor("Claude Code to write half its turn's result", func() bool { return strings.Contains(r.recorded(), "half a result") })
	for tools := 0; tools < floodBurst; {
		if r.nextWithSummaries()["type"] == "tool_execution_start" {
			tools++
		}
	}
	if !r.state("judged") {
		r.t.Fatal("the turn ended before the rest of its result was written")
	}
	r.release("result-end")
	r.waitFor("Claude Code to write its turn's result", func() bool { return strings.Contains(r.recorded(), "flooded 0") })
	for r.nextWithSummaries()["type"] != "agent_end" {
	}
	r.expectInterrupts(0)
}

func endsOnCleanup(t *testing.T, r *rig) {
	t.Cleanup(func() {
		for _, gate := range []string{"own-result", "result-end"} {
			_ = os.WriteFile(filepath.Join(filepath.Dir(r.record), gate), nil, 0o600)
		}
	})
}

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

func TestAStopWithNoResultByItsBoundDropsItsIntentForAnOwedSend(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(map[bool]string{false: "the next read", true: "a restart"}[restart], func(t *testing.T) {
			r, files, clock, unreadable := owedRestartUnread(t)
			t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "no-result"), nil, 0o600) })
			w := r.idleWatch()
			r.prompt("prompt", "cancelscript queued,started,init,echo,line:P-started,waitinterrupt,gate:no-result,aborted:self")
			turn := w.turnState("watch", true)
			r.logged(notJSONLogged("P-started"))
			stop := r.requestStop("stop", turn)
			r.waitInterrupts(1)
			r.waitFor("the stop's intent for the owed Send", func() bool { return r.journalHolds(JournalStopTarget, dispatchUUID) != nil })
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

func TestAStopsCardIntentDecidesNothingDuringItsWait(t *testing.T) {
	held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}
	files, clock := &journalFiles{}, &stopClock{}
	var unreadable string
	r := heldRig(t, held, files, clock, nil, func(config string) {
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

func rehanded(id, uuid, content string) map[string]any {
	line := marked(id, uuid, content)
	line["rehand_uuid"] = true
	return line
}

func (r *rig) rehandReceipts(id string) *inboxClient {
	r.t.Helper()
	c := r.dialInbox()
	c.writeLine(map[string]any{"kind": "receipts", "id": id, "reads": []string{codeTranscriptUnread, "rehand"}})
	return c
}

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

func handedAgain(t *testing.T, r *rig, receipts *inboxClient, id, uuid string) string {
	t.Helper()
	row := receipts.rehandLine(id, uuid)
	if n := r.writes(row); n != 0 {
		t.Fatalf("Claude Code read %s under row %s %d times before the plugin acknowledged that row:\n%s", id, row, n, claudeRead(r.recorded()))
	}
	receipts.writeLine(map[string]string{"kind": "ack", "id": id, "uuid": uuid, "of": "rehand"})
	return row
}

func takenUnder(t *testing.T, r *rig, inbox, receipts *inboxClient, id, row string) {
	t.Helper()
	if got := inbox.lineFor("the answer of " + id); got.ID != id || !(got.OK && got.RowUUID == row || !got.OK && got.Code == codeTakeUnrecorded) {
		t.Fatalf("%s got %+v, want taken naming row %s or %s, and then its settled line naming it; the bridge logged:\n%s", id, got, row, codeTakeUnrecorded, r.log)
	}
	settledUnder(t, r, receipts, id, row)
}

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

func ranOnceUnder(t *testing.T, r *rig, uuid, row string) {
	t.Helper()
	if own, again := ownRows(t, rigTranscript(r), uuid), ownRows(t, rigTranscript(r), row); own != 0 || again != 1 {
		t.Fatalf("Claude Code's transcript holds %d rows of the Send under its own uuid and %d under row %s, want none and one", own, again, row)
	}
}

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

func agentsMessage(id, uuid, content string) map[string]any {
	return map[string]any{"id": id, "uuid": uuid, "content": content, "take_receipts": true}
}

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

func promptCheckSend(lifecycle bool, result string) InboxDelivery {
	script := "cancelscript line:F-checked,waitinterrupt,init:self,waitinterrupt," + result
	if lifecycle {
		script = "cancelscript queued,started,line:F-checked,waitinterrupt,init,waitinterrupt," + result + ",cancelled"
	}
	return InboxDelivery{ID: "f", UUID: cancelF, Message: "dispatch-f", Content: script}
}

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

var lifecycleNames = map[bool]string{true: "lifecycle states", false: "no lifecycle states"}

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

func TestAStopLeavesItsStepsSendToTheReadWhereItsResultMissesAPromptCheckCondition(t *testing.T) {
	for _, row := range []struct {
		name, result string
		byResult     bool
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

func TestAStopWithNoResultByItsBoundGivesBackWhatItTookOut(t *testing.T) {
	for _, crash := range []bool{false, true} {
		t.Run(map[bool]string{false: "the release is durable", true: "a crash before the release is durable"}[crash], func(t *testing.T) {
			held, again := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}, &fakeHeld{}
			files, clock := &journalFiles{}, &stopClock{}
			files.holdSyncs(t)
			holding(files, false)
			r := cancelRig(t, clock, func(cfg *Config) { cfg.Held, cfg.journalFile = held, files.open })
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

const legacyLineID = "dispatch-l"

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
	if err := os.WriteFile(filepath.Join(filepath.Dir(restarted.record), "thaw"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	within(t, restarted, "the restart to hand G over", func() bool { return restarted.writes(q.gUUID) == 1 })
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return restarted.writes(q.gUUID) > 1 }) {
		t.Fatalf("the restart handed G over %d times, want once:\n%s", restarted.writes(q.gUUID), claudeRead(restarted.recorded()))
	}
}

func decided(t *testing.T, r *rig, uuid string) {
	t.Helper()
	within(t, r, "the restart to decide attempt "+uuid, func() bool {
		l := r.log.String()
		return slices.ContainsFunc([]string{"leaves", "hands", "takes", "withdraws"}, func(verb string) bool {
			return strings.Contains(l, "the restart "+verb+" attempt "+uuid)
		})
	})
}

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
