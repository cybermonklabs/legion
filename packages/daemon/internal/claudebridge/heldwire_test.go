package claudebridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// heldCall is one call a fakeHeld took: Attempt, Message, Session, Withdrawal, WithdrawalReply,
// GivenUpReply, CannotTellReply or Close, with its arguments.
type heldCall struct {
	method   string
	attempt  HeldAttempt
	message  string
	envelope string
	count    int
	reason   HeldReason
	why      string
}

// fakeHeld is a HeldReporter that keeps every call, in order. Its Withdrawal answers what
// withdrawal answers, and that Dispatch's record shows nothing withdrawn where it is nil.
type fakeHeld struct {
	mu         sync.Mutex
	calls      []heldCall
	withdrawal func(message, envelope string) WithdrawalRead
}

func (f *fakeHeld) add(c heldCall) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
}

func (f *fakeHeld) Attempt(a HeldAttempt, reason HeldReason) {
	f.add(heldCall{method: "Attempt", attempt: a, reason: reason})
}
func (f *fakeHeld) Session(count int, reason HeldReason) {
	f.add(heldCall{method: "Session", count: count, reason: reason})
}
func (f *fakeHeld) Message(message string, reason HeldReason) {
	f.add(heldCall{method: "Message", message: message, reason: reason})
}
func (f *fakeHeld) Withdrawal(message, envelope string) <-chan WithdrawalRead {
	f.mu.Lock()
	read := WithdrawalRead{}
	if f.withdrawal != nil {
		read = f.withdrawal(message, envelope)
	}
	f.mu.Unlock()
	f.add(heldCall{method: "Withdrawal", message: message, envelope: envelope})
	answer := make(chan WithdrawalRead, 1)
	answer <- read
	return answer
}
func (f *fakeHeld) WithdrawalReply(message, reason string) <-chan WithdrawalReplied {
	f.add(heldCall{method: "WithdrawalReply", message: message, why: reason})
	answer := make(chan WithdrawalReplied, 1)
	answer <- WithdrawalReplied{}
	return answer
}
func (f *fakeHeld) GivenUpReply(message, drop string) <-chan WithdrawalReplied {
	f.add(heldCall{method: "GivenUpReply", message: message, why: drop})
	answer := make(chan WithdrawalReplied, 1)
	answer <- WithdrawalReplied{}
	return answer
}
func (f *fakeHeld) CannotTellReply(message string) <-chan WithdrawalReplied {
	f.add(heldCall{method: "CannotTellReply", message: message})
	answer := make(chan WithdrawalReplied, 1)
	answer <- WithdrawalReplied{Attempt: 1}
	return answer
}
func (f *fakeHeld) Close(<-chan time.Time) { f.add(heldCall{method: "Close"}) }

func (f *fakeHeld) taken() []heldCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// guardedSend is a person's Send as a plugin with attempt row ids writes it (heldAttemptOf): its
// attempt's UUID and its message's legacy UUID.
func guardedSend(t *testing.T, id, message string, attempt uint32, content string) (map[string]any, HeldAttempt) {
	t.Helper()
	legacy := heldTag(message)
	low, ok := heldLowBits(legacy[28:])
	if !ok {
		t.Fatalf("message tag %q has no low bits", legacy)
	}
	uuid := legacy[:28] + fmt.Sprintf("%08x", low^attempt)
	a, ok := heldAttemptOf(uuid, legacy, message)
	if !ok || a.Attempt != int(attempt) {
		t.Fatalf("the test's line names attempt %+v, want %d", a, attempt)
	}
	return map[string]any{"id": id, "uuid": uuid, "legacy_uuid": legacy, "message": message, "content": content, "take_receipts": true}, a
}

func heldCallsString(calls []heldCall) string {
	var lines []string
	for _, c := range calls {
		lines = append(lines, fmt.Sprintf("%+v", c))
	}
	return strings.Join(lines, "\n")
}

// heldRig runs a bridge reporting to held, with its journal's file under the test (files), and
// prepare, where set, readying the Claude configuration directory before Run starts.
func heldRig(t *testing.T, held *fakeHeld, files *journalFiles, clock Clock, seed []JournalRecord, prepare func(config string)) *rig {
	t.Helper()
	r := startRigWith(t, readAhead, clock, func(cfg *Config) {
		cfg.journalFile, cfg.Held = files.open, held
		if prepare != nil {
			prepare(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"))
		}
		seedJournal(t, *cfg, seed)
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	return r
}

// quietHeldRig is heldRig on a fresh session whose Claude Code is quietRig's: of unknown version
// and reporting no lifecycle state.
func quietHeldRig(t *testing.T, held *fakeHeld, files *journalFiles, clock Clock) *rig {
	t.Helper()
	r := quietRig(t, clock, func(cfg *Config) { cfg.journalFile, cfg.Held = files.open, held })
	t.Cleanup(func() { freeHeldSyncs(files) })
	return r
}

// quietFirstScript is quietScript with the frame's echo once the test releases "start" and the end
// of Claude Code's own turn once it releases "end".
const quietFirstScript = "script init:self,gate:ends,result:self:0,init,gate:start,echo,gate:end,assistant,result:none:1"

// reported waits for held to have taken want, and answers every call it took.
func (r *rig) reported(held *fakeHeld, want heldCall) []heldCall {
	r.t.Helper()
	r.waitFor(fmt.Sprintf("the held report %+v", want), func() bool { return slices.Contains(held.taken(), want) })
	return held.taken()
}

// reportedWithin is reported for a report that is due, its bound passed on the rig's clock: it
// waits within's few seconds, so a bridge that never reports fails at once rather than at the
// binary's deadline.
func (r *rig) reportedWithin(held *fakeHeld, want heldCall) {
	r.t.Helper()
	within(r.t, r, fmt.Sprintf("the held report %+v", want), func() bool { return slices.Contains(held.taken(), want) })
}

func heldSyncOf(t *testing.T, r *rig, files *journalFiles, kind JournalKind, uuid string) journalHeld {
	t.Helper()
	for {
		h := heldSync(t, files, fmt.Sprintf("%s sync for %s", kind, uuid))
		if r.journalHolds(kind, uuid) != nil {
			return h
		}
		h.free()
	}
}

func TestAnUnrecordedTakeHoldsThePersonsSendUntilTheTakeIsDurable(t *testing.T) {
	for _, row := range []struct {
		name    string
		guarded bool
		marked  bool
	}{
		{name: "marked attempt", guarded: true, marked: true},
		{name: "marked message", marked: true},
		{name: "unmarked attempt", guarded: true},
		{name: "unmarked message"},
	} {
		t.Run(row.name, func(t *testing.T) {
			held, files, clock := &fakeHeld{}, &journalFiles{}, &stopClock{}
			files.holdSyncs(t)
			r := heldRig(t, held, files, clock, nil, nil)
			journalStarts(t, files)
			line, attempt := guardedSend(t, "send", "dispatch-send", 1, sendScript)
			report := heldCall{method: "Attempt", attempt: attempt}
			if !row.guarded {
				delete(line, "legacy_uuid")
				line["uuid"] = dispatchUUID
				report = heldCall{method: "Message", message: "dispatch-send"}
			}
			line["take_receipts"] = row.marked
			inbox := r.dialInbox()
			inbox.writeLine(line)
			heldSync(t, files, "the handover's sync").free()
			take := heldSync(t, files, "the take's sync")
			files.mu.Lock()
			files.failSync = errors.New("the take's sync failed")
			files.hold = false
			files.mu.Unlock()
			take.free()
			if row.marked {
				inbox.refusedAs("send", codeTakeUnrecorded)
			} else {
				inbox.noAnswer()
			}
			hold, holdSession := report, heldCall{method: "Session", count: 1, reason: HeldRecordUnsaved}
			hold.reason = HeldRecordUnsaved
			r.reported(held, hold)
			r.reported(held, holdSession)
			files.holdSyncs(t)
			clock.raise(rereadDelay)
			retry := heldSync(t, files, "the take's retried sync")
			inbox.noAnswer()
			if calls := held.taken(); slices.ContainsFunc(calls, func(c heldCall) bool { return c.reason == HeldNone && c.method != "Session" }) {
				t.Fatalf("the hold ended before the take was durable:\n%s", heldCallsString(calls))
			}
			files.mu.Lock()
			files.hold = false
			files.mu.Unlock()
			retry.free()
			if !row.marked {
				if got := inbox.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
					t.Fatalf("the unmarked Send got %+v, want taken only once durable", got)
				}
			} else {
				// Its take_unrecorded answer owes a settled line, and no read has found its row yet:
				// the hold goes straight to awaiting_take, and only that line, which goes out on a
				// receipts connection once a sync covers the row, ends it.
				awaiting := report
				awaiting.reason = HeldAwaitingTake
				calls := r.reported(held, awaiting)
				var reasons []HeldReason
				for _, c := range calls {
					if c.method == report.method && c.attempt == report.attempt && c.message == report.message {
						reasons = append(reasons, c.reason)
					}
				}
				if !slices.Equal(reasons, []HeldReason{HeldRecordUnsaved, HeldAwaitingTake}) {
					t.Fatalf("once the take was durable the Send was reported %v, want record_unsaved and then awaiting_take, with no none between:\n%s", reasons, heldCallsString(calls))
				}
				r.acknowledgedOnce(JournalAckSettled, "send")
			}
			r.reported(held, report)
			calls := r.reported(held, heldCall{method: "Session", count: 0, reason: HeldNone})
			if r.journalHolds(JournalTake, line["uuid"].(string)) == nil {
				t.Fatalf("the hold ended with no take record:\n%s", heldCallsString(calls))
			}
		})
	}
}

// The held state: a person's Send waiting behind a frame Claude Code may still hold queued is
// reported held, behind_undecided, until its own take is durable: one that arrives behind it, and
// one queued for the next step before that frame was left undecided. Its marked line is answered
// undecided while it waits, and its take sends its settled line. The Send that arrives behind it
// waits behind a frame that a Claude Code of unknown version reporting no lifecycle state ended its
// step on without echoing or writing it, which the read after that step left undecided before its
// bound (quietFirstScript): a frame left undecided at its bound passes it then, and holds nothing
// that arrives later. For the Send queued before, another turn's result leaves the frame's step
// open, and the frame stays queued with no turn running until its bound leaves it undecided.
func TestAPersonsSendBehindAnUndecidedFrameIsHeldUntilItsTake(t *testing.T) {
	for _, row := range []struct {
		name, script string
		queuedFirst  bool
	}{
		{name: "arriving behind it", script: quietFirstScript},
		{name: "queued before it was left undecided", script: "script queued,gate:arrive,init,assistant,result:none:1,gate:start,started,init,echo,gate:end,result:self:1,completed", queuedFirst: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			held, clock := &fakeHeld{}, &stopClock{}
			var r *rig
			if row.queuedFirst {
				r = heldRig(t, held, &journalFiles{}, clock, nil, nil)
			} else {
				r = quietHeldRig(t, held, &journalFiles{}, clock)
			}
			first := r.dialInbox()
			first.writeLine(marked("first", exactUUID, row.script))
			line, attempt := guardedSend(t, "send", "dispatch-send", 2, sendScript)
			send := r.dialInbox()
			if row.queuedFirst {
				r.waitFor("the first frame to reach Claude Code", func() bool { return r.writes(exactUUID) == 1 })
				send.writeLine(line)
				r.logged("Envoy delivery send waits for the next step")
				r.release("arrive")
				r.anotherTurnsResult()
				clock.raise(unreadBound)
				r.logged("Envoy delivery first is undecided")
			} else {
				r.release("ends")
				r.logged("Envoy delivery first is undecided")
				send.writeLine(line)
				r.logged("Envoy delivery send waits behind an input Claude Code has not decided")
			}
			r.reported(held, heldCall{method: "Attempt", attempt: attempt, reason: HeldBehindUndecided})
			// The session counts the undecided first frame and the Send behind it, under the
			// Send's stronger reason.
			r.reported(held, heldCall{method: "Session", count: 2, reason: HeldBehindUndecided})
			send.undecidedAnswer("send")
			receipts := r.receiptClient("receipts")
			r.release("start")
			r.release("end")
			// The first frame was answered undecided too, so its take sends its settled line first.
			receipts.receipt(JournalAckSettled, "first", exactUUID, 0)
			receipts.receipt(JournalAckSettled, "send", line["uuid"].(string), 0)
			send.noAnswer()
			r.reported(held, heldCall{method: "Attempt", attempt: attempt, reason: HeldNone})
			r.reported(held, heldCall{method: "Session", count: 0, reason: HeldNone})
		})
	}
}

// After a restart's decisions the bridge clears the held state of each person's Send its journal
// holds a take of, and of each the restart itself decides taken once that decision is durable,
// and sends the session's count, so a hold an earlier bridge left is not shown for good. The
// reporter is closed once Run returns.
func TestARestartClearsHeldStatesAndRunClosesTheReporter(t *testing.T) {
	line, attempt := guardedSend(t, "send", "dispatch-send", 3, sendScript)
	uuid, legacy := line["uuid"].(string), line["legacy_uuid"].(string)
	frame, err := userLine(sendScript, nil, uuid)
	if err != nil {
		t.Fatal(err)
	}
	handover := JournalRecord{Kind: JournalHandover, ID: "send", UUID: uuid, LegacyUUID: legacy, DispatchMessageID: "dispatch-send", Line: frame, ReceiptRequired: true}
	for _, row := range []struct {
		name     string
		seed     []JournalRecord
		restored bool
	}{
		{name: "a take the journal holds", seed: []JournalRecord{handover, {Kind: JournalTake, ID: "send", UUID: uuid, Evidence: JournalEvidenceEcho}}},
		{name: "a take the restart decides from the transcript", seed: []JournalRecord{handover}, restored: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var prepare func(config string)
			if row.restored {
				prepare = func(config string) {
					writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), nativeRow(uuid))
				}
			}
			held := &fakeHeld{}
			r := heldRig(t, held, &journalFiles{}, nil, row.seed, prepare)
			r.reported(held, heldCall{method: "Attempt", attempt: attempt, reason: HeldNone})
			calls := r.reported(held, heldCall{method: "Session", count: 0, reason: HeldNone})
			// A take the restart decides is held until its decided record is durable; one the
			// journal already holds is never held again.
			unsaved := slices.Index(calls, heldCall{method: "Attempt", attempt: attempt, reason: HeldRecordUnsaved})
			if cleared := slices.Index(calls, heldCall{method: "Attempt", attempt: attempt, reason: HeldNone}); row.restored != (unsaved >= 0 && unsaved < cleared) {
				t.Fatalf("want the Send held record_unsaved before it is cleared: %v; the reporter took:\n%s", row.restored, heldCallsString(calls))
			}
			if row.restored {
				if record := r.journalHolds(JournalDecided, uuid); record == nil || record.Outcome != JournalOutcomeTaken {
					t.Fatalf("the hold was cleared with no durable decision: %+v", record)
				}
			}
			r.end()
			calls = held.taken()
			if len(calls) == 0 || calls[len(calls)-1].method != "Close" || slices.IndexFunc(calls, func(c heldCall) bool { return c.method == "Close" }) != len(calls)-1 {
				t.Fatalf("want the reporter closed once, last:\n%s", heldCallsString(calls))
			}
		})
	}
}

// After a restart's decisions the bridge reports again, held, each person's Send an earlier bridge
// handed over that the journal still leaves unsettled, and the session's count with it, so the
// count shows every Send whose hold Dispatch still shows: record_unsaved for a frame handed over
// once more until its take is durable, undecided_input for one the restart leaves undecided or
// owed, which is itself the input Claude Code has not decided.
func TestARestartReportsEachUnsettledSendHeld(t *testing.T) {
	start := []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}}
	unreadable := func(config string) {
		if err := os.MkdirAll(filepath.Join(config, "projects", "unreadable", sessionID+".jsonl"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		name    string
		before  []JournalRecord
		prepare func(config string)
		reason  HeldReason
	}{
		{name: "left undecided", reason: HeldUndecidedInput},
		{name: "owed by a failed read", before: start, prepare: unreadable, reason: HeldUndecidedInput},
		{name: "handed over once more", before: start, reason: HeldRecordUnsaved},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, _ := earlierHandover(t, row.before, nil, nil)
			held := &fakeHeld{}
			r := heldRig(t, held, &journalFiles{}, nil, seed, row.prepare)
			r.reported(held, heldCall{method: "Message", message: "dispatch-send", reason: row.reason})
			report := heldCall{method: "Session", count: 1, reason: row.reason}
			calls := r.reported(held, report)
			// A replayed frame's take may clear its hold right after the restart's reports, so only
			// the reports up to the restart's count are the restart's own.
			if restart := calls[:slices.Index(calls, report)]; slices.Contains(restart, heldCall{method: "Session", count: 0, reason: HeldNone}) {
				t.Fatalf("the restart reported a count of 0 beside an unsettled Send:\n%s", heldCallsString(calls))
			}
			if row.reason != HeldRecordUnsaved {
				return
			}
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, sendScript))
			r.stepEnds()
			r.takenOnceSynced(inbox, "send")
			r.reported(held, heldCall{method: "Message", message: "dispatch-send", reason: HeldNone})
			r.reported(held, heldCall{method: "Session", count: 0, reason: HeldNone})
		})
	}
}

// heldBehindFirst starts a rig whose first frame Claude Code, of unknown version and reporting no
// lifecycle state, ends its step on without echoing or writing it, so the read after that step
// leaves it undecided before its bound, and the person's Send line that follows it is held
// behind_undecided (quietFirstScript); Claude Code then runs a turn of its own, in which it echoes
// the first frame once the test releases "start", and which it ends once the test releases "end".
// It answers the rig, the Send's client and its attempt.
func heldBehindFirst(t *testing.T, held *fakeHeld, script string) (*rig, *inboxClient, HeldAttempt) {
	t.Helper()
	r := quietHeldRig(t, held, &journalFiles{}, &stopClock{})
	first := r.dialInbox()
	first.writeLine(marked("first", exactUUID, quietFirstScript))
	r.release("ends")
	r.logged("Envoy delivery first is undecided")
	line, attempt := guardedSend(t, "send", "dispatch-send", 5, script)
	send := r.dialInbox()
	send.writeLine(line)
	r.reported(held, heldCall{method: "Attempt", attempt: attempt, reason: HeldBehindUndecided})
	r.reported(held, heldCall{method: "Session", count: 2, reason: HeldBehindUndecided})
	return r, send, attempt
}

// A final non-take retires the bridge's local hold: an answer, or the refused line of a marked line
// answered undecided while it was held. Only Dispatch's settlement clears the attempt: clearing it
// here could make a receipt-less plugin's card falsely say Delivered. The one answer that keeps
// the local hold is transcript_unread to an attempt holding the undecided input.
func TestANonTakeAnswerRetiresOnlyTheLocalHeldCount(t *testing.T) {
	retired := func(r *rig, held *fakeHeld, report heldCall) {
		r.t.Helper()
		r.waitFor("the local held count to return to zero after its hold", func() bool {
			calls := held.taken()
			at := slices.Index(calls, report)
			return at >= 0 && slices.Contains(calls[at+1:], heldCall{method: "Session", count: 0, reason: HeldNone})
		})
		report.reason = HeldNone
		if calls := held.taken(); slices.Contains(calls, report) {
			r.t.Fatalf("a non-take answer cleared the attempt before Dispatch recorded settlement:\n%s", heldCallsString(calls))
		}
	}
	t.Run("answered not taken", func(t *testing.T) {
		held := &fakeHeld{}
		r, send, attempt := heldBehindFirst(t, held, "script init:self,result:self:0:pc")
		send.undecidedAnswer("send")
		receipts := r.receiptClient("receipts")
		r.release("start")
		r.release("end")
		// The first frame's settled line waits for its row's sync, so the two lines come in
		// either order.
		lines := make(map[string]receiptLine)
		for range 2 {
			var line receiptLine
			receipts.readLine(&line)
			lines[line.Kind+" "+line.ID] = line
		}
		if first := lines[JournalAckSettled+" first"]; first.UUID != exactUUID {
			t.Fatalf("the receipts lines are %+v, want the first frame's settled line", lines)
		}
		if refused := lines[JournalAckRefused+" send"]; refused.Count != 1 {
			t.Fatalf("the receipts lines are %+v, want the Send's first refusal", lines)
		}
		retired(r, held, heldCall{method: "Attempt", attempt: attempt, reason: HeldBehindUndecided})
	})
	t.Run("decided by late evidence", func(t *testing.T) {
		held := &fakeHeld{}
		r, send, attempt := heldBehindFirst(t, held, "script init:self,result:self:0,gate:late,result:self:0:pc")
		r.release("start")
		r.release("end")
		send.undecidedAnswer("send")
		if calls := held.taken(); slices.Contains(calls, heldCall{method: "Attempt", attempt: attempt, reason: HeldNone}) {
			t.Fatalf("an undecided Send's hold ended:\n%s", heldCallsString(calls))
		}
		r.release("late")
		retired(r, held, heldCall{method: "Attempt", attempt: attempt, reason: HeldBehindUndecided})
	})
	t.Run("answered at Claude Code's exit", func(t *testing.T) {
		held := &fakeHeld{}
		r, _, attempt := heldBehindFirst(t, held, sendScript)
		r.end()
		calls := held.taken()
		if n := len(calls); n < 2 || calls[n-2] != (heldCall{method: "Session", count: 0, reason: HeldNone}) || calls[n-1].method != "Close" {
			t.Fatalf("want the count 0 reported, then the reporter closed, last:\n%s", heldCallsString(calls))
		}
		if slices.Contains(calls, heldCall{method: "Attempt", attempt: attempt, reason: HeldNone}) {
			t.Fatalf("exiting cleared an unresolved attempt:\n%s", heldCallsString(calls))
		}
	})
	// The restart's owed frame holds the undecided input. An answer that no read of the transcript
	// decided it ends only the transport wait, so it stays in the local count; the frame given up at
	// its third refusal is the control that leaves it.
	for _, row := range []struct {
		name    string
		after   []JournalRecord
		prepare func(config string)
		answer  func(inbox *inboxClient)
		stays   bool
	}{
		{name: "given up at its third refusal",
			after: []JournalRecord{
				{Kind: JournalRefused, ID: "send", UUID: dispatchUUID, Count: 1},
				{Kind: JournalRefused, ID: "send", UUID: dispatchUUID, Count: 2},
				{Kind: JournalRefused, ID: "send", UUID: dispatchUUID, Count: 3},
			},
			answer: func(inbox *inboxClient) {
				if got := inbox.answer(); got.OK || got.Error != givenUpError(relayAttemptsBeforeFailed).Error() {
					inbox.t.Fatalf("the given-up Send was answered %+v, want refused", got)
				}
			}},
		{name: "the restart's owed frame refused unread",
			prepare: func(config string) {
				if err := os.MkdirAll(filepath.Join(config, "projects", "unreadable", sessionID+".jsonl"), 0o700); err != nil {
					t.Fatal(err)
				}
			},
			answer: func(inbox *inboxClient) { inbox.refusedAs("send", codeTranscriptUnread) },
			stays:  true},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, _ := earlierHandover(t, nil, row.after, nil)
			held := &fakeHeld{}
			r := heldRig(t, held, &journalFiles{}, nil, seed, row.prepare)
			report := heldCall{method: "Message", message: "dispatch-send", reason: HeldUndecidedInput}
			r.reported(held, report)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, sendScript))
			row.answer(inbox)
			if !row.stays {
				retired(r, held, report)
				return
			}
			calls := held.taken()
			after := calls[slices.Index(calls, report)+1:]
			if slices.Contains(after, heldCall{method: "Session", count: 0, reason: HeldNone}) ||
				slices.Contains(after, heldCall{method: "Message", message: "dispatch-send", reason: HeldNone}) {
				t.Fatalf("the undecided input left the local count or its attempt at a transcript_unread answer:\n%s", heldCallsString(calls))
			}
		})
	}
}

// Once the frame a Send waited behind is taken, durably, nothing holds the queue: the Send waits
// only behind that frame's running turn in the bridge's own queue. It is re-reported
// awaiting_take, which replaces its stale behind_undecided and leaves the session's count, and
// its attempt is not cleared. Until that take it keeps behind_undecided.
func TestASendBehindAnUndecidedFrameIsReReportedAwaitingTakeAtThatFramesTake(t *testing.T) {
	held := &fakeHeld{}
	r, _, attempt := heldBehindFirst(t, held, sendScript)
	awaiting := heldCall{method: "Attempt", attempt: attempt, reason: HeldAwaitingTake}
	if calls := held.taken(); slices.Contains(calls, awaiting) {
		t.Fatalf("the Send was re-reported before the frame ahead of it was taken:\n%s", heldCallsString(calls))
	}
	r.release("start")
	r.reported(held, awaiting)
	r.waitFor("the session's count to leave the Send awaiting its take", func() bool {
		calls := held.taken()
		at := slices.Index(calls, awaiting)
		return at >= 0 && slices.Contains(calls[at+1:], heldCall{method: "Session", count: 0, reason: HeldNone})
	})
	if calls := held.taken(); slices.Contains(calls, heldCall{method: "Attempt", attempt: attempt, reason: HeldNone}) &&
		slices.Index(calls, heldCall{method: "Attempt", attempt: attempt, reason: HeldNone}) < slices.Index(calls, awaiting) {
		t.Fatalf("the Send's attempt was cleared before its own take:\n%s", heldCallsString(calls))
	}
}

// A stop that does not take a person's Send retires the Send's local hold without clearing its
// attempt where it withdraws the Send from the queue, or where the step it ended left the Send
// unechoed and Claude Code dropped its line unrun (gone): Dispatch clears the attempt once it
// stores the outcome. Where that line left no such sign, Claude Code may still run it, so the Send
// stays undecided and owned, held as the undecided input, its attempt not cleared, and its answer
// owed to later evidence. The line carries no take_receipts mark, so its withdrawal waits for its
// durable record, and its undecided mark answers nothing.
func TestAStopRetiresTheLocalHoldWithoutClearingTheAttempt(t *testing.T) {
	a := HeldAttempt{MessageID: "dispatch-send", Attempt: 6}
	retired := []heldCall{
		{method: "Attempt", attempt: a, reason: HeldBehindUndecided},
		{method: "Session", count: 1, reason: HeldBehindUndecided},
		{method: "Session", count: 0, reason: HeldNone},
	}
	for _, row := range []struct {
		name     string
		queued   bool
		aborted  bool
		dropped  bool
		answered bool
		want     InboxAnswer
		held     []heldCall
	}{
		{name: "withdrawn from the queue", queued: true, aborted: true, answered: true,
			want: InboxAnswer{ID: "send", Error: "withdrawn by a stop of turn turn", Code: "withdrawn"}, held: retired},
		{name: "dropped unrun by Claude Code in the stopped step", dropped: true, answered: true, want: notTaken("send"), held: retired},
		{name: "left by the stopped step with no sign of a drop", held: []heldCall{
			{method: "Attempt", attempt: a, reason: HeldBehindUndecided},
			{method: "Session", count: 1, reason: HeldBehindUndecided},
			{method: "Attempt", attempt: a, reason: HeldUndecidedInput},
			{method: "Session", count: 1, reason: HeldUndecidedInput},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			held := &fakeHeld{}
			b := &bridge{cfg: Config{Held: held}, log: log.New(io.Discard, "", 0)}
			withTestJournal(t, b)
			line, attempt := guardedSend(t, "send", a.MessageID, uint32(a.Attempt), sendScript)
			if attempt != a {
				t.Fatalf("the Send names attempt %+v, want %+v", attempt, a)
			}
			answer := make(chan InboxAnswer, 1)
			d := delivery{id: "send", uuid: line["uuid"].(string), legacy: line["legacy_uuid"].(string), message: a.MessageID, answer: answer}
			b.hold(d, HeldBehindUndecided)
			p := &turnStop{requests: []stopRequest{{id: "stop", turn: "turn", answer: make(chan InboxAnswer, 1)}}, before: 1, aborted: row.aborted}
			if row.queued {
				b.queue = []delivery{d}
			} else {
				// The bridge wrote the Send's line in the step the stop ended (handOver).
				b.handed = map[string]*handedFrame{d.uuid: {}}
				p.taking = []delivery{d}
			}
			if row.dropped {
				b.left = map[string]dropSigns{d.uuid: dropCancelledState}
			}
			b.settleStop(p)
			for b.journalFlight != nil {
				settleJournal(t, b)
			}
			if row.answered {
				if got := testwait.ReceiveWithin(t, 10*time.Second, "the Send's answer", "the stop's settlement answers it at once", answer); got != row.want {
					t.Fatalf("the Send was answered %+v, want %+v", got, row.want)
				}
			} else {
				select {
				case got := <-answer:
					t.Fatalf("the Send was answered %+v, want no answer yet: later evidence owes it one", got)
				default:
				}
			}
			if calls := held.taken(); !slices.Equal(calls, row.held) {
				t.Fatalf("the reporter took:\n%s\nwant:\n%s", heldCallsString(calls), heldCallsString(row.held))
			}
		})
	}
}

// A journal holding refused records of a receipt-less line never clears that attempt on restart:
// only durable positive take evidence can clear it.
func TestARestartRefusedRecordNeverClearsAttempt(t *testing.T) {
	for _, row := range []struct {
		name  string
		after []JournalRecord
	}{
		{name: "refused thrice", after: []JournalRecord{
			{Kind: JournalRefused, ID: "send", UUID: dispatchUUID, Count: 1},
			{Kind: JournalRefused, ID: "send", UUID: dispatchUUID, Count: 2},
			{Kind: JournalRefused, ID: "send", UUID: dispatchUUID, Count: 3},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, _ := earlierHandover(t, nil, row.after, nil)
			held := &fakeHeld{}
			r := heldRig(t, held, &journalFiles{}, nil, seed, nil)
			r.reported(held, heldCall{method: "Session", count: 1, reason: HeldUndecidedInput})
			if calls := held.taken(); slices.Contains(calls, heldCall{method: "Message", message: "dispatch-send", reason: HeldNone}) {
				t.Fatalf("a restart cleared an attempt without positive take:\n%s", heldCallsString(calls))
			}
		})
	}
}

func TestHeldAgentFramesCountWithoutAttemptReportsAndKeepALaterSendPending(t *testing.T) {
	for _, taken := range []bool{true, false} {
		t.Run(fmt.Sprintf("second agent taken=%v", taken), func(t *testing.T) {
			held, files, clock := &fakeHeld{}, &journalFiles{}, &stopClock{}
			files.holdSyncs(t)
			r := heldRig(t, held, files, clock, nil, nil)
			opening := heldSync(t, files, "the journal's open")
			files.mu.Lock()
			files.failSync, files.hold = errors.New("the journal cannot sync"), false
			files.mu.Unlock()
			opening.free()
			r.logged("the journal cannot be opened")

			first := r.dialInbox()
			first.writeLine(InboxDelivery{ID: "agent-one", UUID: settledUUID, Content: sendScript, TakeReceipts: true})
			first.refusedAs("agent-one", codeFrameUnrecorded)
			second := r.dialInbox()
			script := sendScript
			if !taken {
				script = "script queued,started,init,result:self:0:pc,cancelled"
			}
			second.writeLine(InboxDelivery{ID: "agent-two", UUID: otherUUID, Content: script})
			r.reported(held, heldCall{method: "Session", count: 2, reason: HeldRecordUnsaved})
			second.noAnswer()
			for _, c := range held.taken() {
				if c.method == "Attempt" || c.method == "Message" {
					t.Fatalf("an agent frame produced a targeted report: %+v", c)
				}
			}

			refused := r.dialInbox()
			line, refusedAttempt := guardedSend(t, "refused-send", "dispatch-refused", 1, sendScript)
			refused.writeLine(line)
			refused.refusedAs("refused-send", codeFrameUnrecorded)
			r.reported(held, heldCall{method: "Attempt", attempt: refusedAttempt, reason: HeldRecordUnsaved})
			send := r.dialInbox()
			send.writeLine(InboxDelivery{ID: "send", UUID: dispatchUUID, Message: "dispatch-send", Content: sendScript})
			r.reported(held, heldCall{method: "Message", message: "dispatch-send", reason: HeldRecordUnsaved})
			r.reported(held, heldCall{method: "Session", count: 4, reason: HeldRecordUnsaved})
			send.noAnswer()
			if r.writes(settledUUID)+r.writes(otherUUID)+r.writes(dispatchUUID) != 0 {
				t.Fatalf("a retained frame was written without its journal:\n%s", r.recorded())
			}

			files.holdSyncs(t)
			clock.raise(rereadDelay)
			heldSync(t, files, "the journal's reopened sync").free()
			heldSyncOf(t, r, files, JournalHandover, settledUUID).free()
			// The journal records again, and no frame holds the queue: each held frame, and the
			// refused Send's attempt, waits for its own take, out of the session's count.
			r.reported(held, heldCall{method: "Session", count: 0, reason: HeldNone})
			r.reported(held, heldCall{method: "Attempt", attempt: refusedAttempt, reason: HeldAwaitingTake})
			r.reported(held, heldCall{method: "Message", message: "dispatch-send", reason: HeldAwaitingTake})
			take := heldSyncOf(t, r, files, JournalTake, settledUUID)
			second.noAnswer()
			send.noAnswer()
			take.free()
			heldSyncOf(t, r, files, JournalHandover, otherUUID).free()
			if taken {
				heldSyncOf(t, r, files, JournalTake, otherUUID).free()
			}
			personHandover := heldSyncOf(t, r, files, JournalHandover, dispatchUUID)
			want := InboxAnswer{ID: "agent-two", OK: true}
			if !taken {
				want = droppedAtPrompt("agent-two")
			}
			if got := second.answer(); got != want {
				t.Fatalf("the second agent got %+v, want %+v", got, want)
			}
			personHandover.free()
			take = heldSyncOf(t, r, files, JournalTake, dispatchUUID)
			send.noAnswer()
			files.mu.Lock()
			files.hold = false
			files.mu.Unlock()
			take.free()
			if got := send.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
				t.Fatalf("the person's Send got %+v, want taken after its own durable take", got)
			}
			// The refused Send, which its plugin has not offered again, keeps its hold on its
			// attempt, awaiting its take.
			calls := held.taken()
			var last heldCall
			for _, c := range calls {
				if c.method == "Attempt" && c.attempt == refusedAttempt {
					last = c
				}
			}
			if last.reason != HeldAwaitingTake {
				t.Fatalf("the refused Send's attempt was last reported %+v, want held awaiting_take:\n%s", last, heldCallsString(calls))
			}
			var counts []int
			for _, c := range calls {
				switch {
				case c.method == "Session":
					counts = append(counts, c.count)
				case c.method == "Message" && c.message == "dispatch-send":
				case c == heldCall{method: "Attempt", attempt: refusedAttempt, reason: HeldRecordUnsaved}:
				case c == heldCall{method: "Attempt", attempt: refusedAttempt, reason: HeldAwaitingTake}:
				default:
					t.Fatalf("an agent frame produced a targeted report, or a held Send another: %+v", c)
				}
			}
			if !slices.Equal(slices.Compact(counts), []int{1, 2, 3, 4, 0}) {
				t.Fatalf("session counts = %v, want 1,2,3,4,0:\n%s", counts, heldCallsString(calls))
			}
			for _, uuid := range []string{settledUUID, otherUUID, dispatchUUID} {
				if n := r.writes(uuid); n != 1 {
					t.Fatalf("frame %s was written %d times, want once", uuid, n)
				}
			}
		})
	}
}

func TestARestartCountsUnresolvedAgentFramesWithoutAttemptReports(t *testing.T) {
	for _, row := range []struct {
		name    string
		before  []JournalRecord
		prepare func(string)
		reason  HeldReason
		taken   bool
	}{
		{name: "undecided", reason: HeldUndecidedInput},
		{name: "owed", before: []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}}, reason: HeldUndecidedInput,
			prepare: func(config string) {
				if err := os.MkdirAll(filepath.Join(config, "projects", "unreadable", sessionID+".jsonl"), 0o700); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "replayed", before: []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}}, reason: HeldRecordUnsaved},
		{name: "durably taken", taken: true},
		{name: "transcript taken", reason: HeldRecordUnsaved, prepare: func(config string) {
			writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), nativeRow(exactUUID)+nativeRow(otherUUID))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed := slices.Clone(row.before)
			for i, uuid := range []string{exactUUID, otherUUID} {
				line, err := userLine(sendScript, nil, uuid)
				if err != nil {
					t.Fatal(err)
				}
				id := fmt.Sprintf("agent-%d", i)
				seed = append(seed, JournalRecord{Kind: JournalHandover, ID: id, UUID: uuid, Line: line, CaptureID: "capture"})
				if row.taken {
					seed = append(seed, JournalRecord{Kind: JournalTake, ID: id, UUID: uuid, Evidence: JournalEvidenceEcho})
				}
			}
			held := &fakeHeld{}
			r := heldRig(t, held, &journalFiles{}, nil, seed, row.prepare)
			if row.reason != HeldNone {
				r.reported(held, heldCall{method: "Session", count: 2, reason: row.reason})
			}
			if row.taken || row.reason == HeldRecordUnsaved {
				r.reported(held, heldCall{method: "Session", count: 0, reason: HeldNone})
			}
			r.end()
			for _, c := range held.taken() {
				if c.method == "Message" || c.method == "Attempt" {
					t.Fatalf("a recovered agent frame produced a targeted report: %+v", c)
				}
			}
		})
	}
}

// A marked person's Send the bridge cannot record before its handover, while the journal or its
// store refuses, is refused frame_unrecorded and not kept, and its own attempt, the exact one its
// line names, is reported held record_unsaved at the refusal, beside the session's count: a count
// alone leaves the attempt's card saying only that it waits for the session. The plugin offers the
// Send again; once the journal records, the offer is handed over, and the attempt's hold is cleared
// only once its take is durable.
func TestAPersonsSendRefusedUnrecordedIsHeldOnItsOwnAttemptUntilItsTake(t *testing.T) {
	held, files, clock := &fakeHeld{}, &journalFiles{}, &stopClock{}
	files.holdSyncs(t)
	r := heldRig(t, held, files, clock, nil, nil)
	opening := heldSync(t, files, "the journal's open")
	files.mu.Lock()
	files.failSync, files.hold = errors.New("the store stopped"), false
	files.mu.Unlock()
	opening.free()
	r.logged("the journal cannot be opened")
	line, attempt := guardedSend(t, "send", "dispatch-send", 4, sendScript)
	uuid := line["uuid"].(string)
	inbox := r.dialInbox()
	inbox.writeLine(line)
	inbox.refusedAs("send", codeFrameUnrecorded)
	r.reported(held, heldCall{method: "Attempt", attempt: attempt, reason: HeldRecordUnsaved})
	r.reported(held, heldCall{method: "Session", count: 1, reason: HeldRecordUnsaved})
	if n := r.writes(uuid); n != 0 {
		t.Fatalf("Claude Code read the unrecorded Send %d times", n)
	}
	files.mu.Lock()
	synced := files.completed
	files.mu.Unlock()
	clock.raise(rereadDelay)
	r.waitFor("the journal to open again", func() bool {
		files.mu.Lock()
		defer files.mu.Unlock()
		return files.completed > synced
	})
	if calls := held.taken(); slices.Contains(calls, heldCall{method: "Attempt", attempt: attempt, reason: HeldNone}) {
		t.Fatalf("the attempt's hold was cleared before its take:\n%s", heldCallsString(calls))
	}
	inbox.writeLine(line)
	r.stepEnds()
	r.takenOnceSynced(inbox, "send")
	r.reported(held, heldCall{method: "Attempt", attempt: attempt, reason: HeldNone})
	calls := r.reported(held, heldCall{method: "Session", count: 0, reason: HeldNone})
	if r.journalHolds(JournalTake, uuid) == nil {
		t.Fatalf("the hold was cleared with no take record:\n%s", heldCallsString(calls))
	}
	if n := r.writes(uuid); n != 1 {
		t.Fatalf("Claude Code read the Send %d times, want once", n)
	}
}

// While the journal cannot record, each marked agent frame the bridge keeps, and a marked person's
// Send it refuses frame_unrecorded, is held record_unsaved, the Send on its own attempt. Once the
// journal records again, each is held as its frame waits, before any of them is taken: with no
// frame holding the queue, each kept frame and the refused Send's attempt wait for their own
// takes, awaiting_take, outside the session's count, which reads 0; with a frame Claude Code may
// still hold keeping the queue, the kept frames wait behind it, behind_undecided, the count reads
// them and that frame, and the refused Send's attempt waits for its take as before. That frame is
// one a Claude Code of unknown version reporting no lifecycle state ended its step on without
// echoing or writing it, which the read after that step left undecided before its bound
// (quietFirstScript), and the journal records again well within that bound. Each frame is handed
// over once, and the Send, offered again, once after them, its take clearing its attempt's hold. A
// bridge that keeps each hold record_unsaved until its frame's take has the session's line say the
// record cannot be saved long after the journal records.
func TestTheJournalsRecoveryHoldsEachUnsavedFrameAsItWaits(t *testing.T) {
	for _, row := range []struct {
		name    string
		holding bool
	}{
		{name: "no frame holds the queue"},
		{name: "a frame Claude Code may still hold keeps the queue", holding: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			held, files, clock := &fakeHeld{}, &journalFiles{}, &stopClock{}
			var r *rig
			recovery, counted := rereadDelay, 0
			if row.holding {
				r = quietHeldRig(t, held, files, clock)
				first := r.dialInbox()
				first.writeLine(marked("first", exactUUID, quietFirstScript))
				r.release("ends")
				r.logged("Envoy delivery first is undecided")
				files.mu.Lock()
				files.failSync = errors.New("the store stopped")
				files.mu.Unlock()
				counted = 1
			} else {
				files.holdSyncs(t)
				r = heldRig(t, held, files, clock, nil, nil)
				opening := heldSync(t, files, "the journal's open")
				files.mu.Lock()
				files.failSync, files.hold = errors.New("the store stopped"), false
				files.mu.Unlock()
				opening.free()
			}
			agents := []string{settledUUID, otherUUID}
			for i, uuid := range agents {
				r.dialInbox().writeLine(InboxDelivery{ID: fmt.Sprintf("agent-%d", i), UUID: uuid, Content: sendScript, TakeReceipts: true})
				r.logged("the journal cannot record")
			}
			r.waitFor("each agent frame to be held", func() bool {
				return slices.ContainsFunc(held.taken(), func(c heldCall) bool { return c.method == "Session" && c.count == counted+len(agents) })
			})
			line, attempt := guardedSend(t, "send", "dispatch-send", 3, sendScript)
			uuid := line["uuid"].(string)
			send := r.dialInbox()
			send.writeLine(line)
			send.refusedAs("send", codeFrameUnrecorded)
			r.reported(held, heldCall{method: "Attempt", attempt: attempt, reason: HeldRecordUnsaved})
			r.reported(held, heldCall{method: "Session", count: counted + len(agents) + 1, reason: HeldRecordUnsaved})

			clock.raise(recovery)
			awaiting := heldCall{method: "Attempt", attempt: attempt, reason: HeldAwaitingTake}
			now := heldCall{method: "Session", count: 0, reason: HeldNone}
			if row.holding {
				now = heldCall{method: "Session", count: counted + len(agents), reason: HeldBehindUndecided}
			}
			r.waitFor(fmt.Sprintf("the refused Send's attempt held awaiting_take, then the session's count %+v", now), func() bool {
				calls := held.taken()
				at := slices.Index(calls, awaiting)
				return at >= 0 && slices.Contains(calls[at:], now)
			})
			calls := held.taken()
			for _, c := range calls[slices.Index(calls, awaiting):] {
				if c.reason == HeldRecordUnsaved {
					t.Fatalf("a hold still reads record_unsaved once the journal records again: %+v\n%s", c, heldCallsString(calls))
				}
			}
			if row.holding {
				if n := r.writes(settledUUID) + r.writes(otherUUID); n != 0 {
					t.Fatalf("Claude Code read %d agent frames while the frame ahead of them held the queue", n)
				}
				r.release("start")
				r.release("end")
			}
			r.waitFor("each agent frame to reach Claude Code", func() bool { return r.writes(settledUUID) == 1 && r.writes(otherUUID) == 1 })
			if slices.Contains(held.taken(), heldCall{method: "Attempt", attempt: attempt, reason: HeldNone}) {
				t.Fatalf("the refused Send's hold was cleared before its take:\n%s", heldCallsString(held.taken()))
			}
			send.writeLine(line)
			r.takenOnceSynced(send, "send")
			r.reported(held, heldCall{method: "Attempt", attempt: attempt, reason: HeldNone})
			recorded := r.recorded()
			for _, frame := range append(agents, uuid) {
				if n := r.writes(frame); n != 1 {
					t.Fatalf("frame %s was written %d times, want once:\n%s", frame, n, claudeRead(recorded))
				}
			}
			if strings.Index(recorded, uuid) < max(strings.Index(recorded, settledUUID), strings.Index(recorded, otherUUID)) {
				t.Fatalf("the Send reached Claude Code before the agent frames:\n%s", claudeRead(recorded))
			}
		})
	}
}

// A marked person's Send refused frame_unrecorded while the journal could not record holds its own
// attempt record_unsaved. Once the journal records again (journaled), that attempt is held
// awaiting_take, out of the session's count, and so is a kept agent frame: the Send's client offers
// it again, and only that offer's durable take ends the hold (unhold); the take of the agent frame
// leaves it held. A bridge that keeps it record_unsaved has the session's line say the record
// cannot be saved until that take.
func TestARefusedSendsHoldAwaitsItsTakeOnceTheJournalRecordsAgain(t *testing.T) {
	held := &fakeHeld{}
	b := &bridge{cfg: Config{Held: held}, log: log.New(io.Discard, "", 0)}
	withTestJournal(t, b)
	line, attempt := guardedSend(t, "send", "dispatch-send", 2, sendScript)
	send := delivery{id: "send", uuid: line["uuid"].(string), legacy: line["legacy_uuid"].(string), message: "dispatch-send", receipts: true}
	agent := delivery{id: "agent", uuid: otherUUID, content: sendScript, receipts: true}
	b.hold(send, HeldRecordUnsaved)
	b.hold(agent, HeldRecordUnsaved)
	b.journalOutageSince = time.Now()
	b.journaled(nil)
	b.unhold(agent, false, false)
	b.unhold(send, false, false)
	want := []heldCall{
		{method: "Attempt", attempt: attempt, reason: HeldRecordUnsaved},
		{method: "Session", count: 1, reason: HeldRecordUnsaved},
		{method: "Session", count: 2, reason: HeldRecordUnsaved},
		{method: "Attempt", attempt: attempt, reason: HeldAwaitingTake},
		{method: "Session", count: 0, reason: HeldNone},
		{method: "Attempt", attempt: attempt, reason: HeldNone},
	}
	if calls := held.taken(); !slices.Equal(calls, want) {
		t.Fatalf("held reports:\n%s\nwant:\n%s", heldCallsString(calls), heldCallsString(want))
	}
}

// Once Claude Code has ended, the session's held count stays 0: no process of the session holds a
// Send any more. A hold reported after it, as of a take whose record failed while the bridge
// waited for the shim, still reaches its attempt, and the count says nothing of it.
func TestTheSessionsCountStays0OnceClaudeCodeHasEnded(t *testing.T) {
	held := &fakeHeld{}
	b := &bridge{cfg: Config{Held: held}, log: log.New(io.Discard, "", 0)}
	line, attempt := guardedSend(t, "send", "dispatch-send", 6, sendScript)
	d := delivery{id: "send", uuid: line["uuid"].(string), legacy: line["legacy_uuid"].(string), message: "dispatch-send"}
	b.endHeld()
	b.hold(d, HeldRecordUnsaved)
	b.endHeld()
	want := []heldCall{
		{method: "Session", count: 0, reason: HeldNone},
		{method: "Attempt", attempt: attempt, reason: HeldRecordUnsaved},
	}
	if calls := held.taken(); !slices.Equal(calls, want) {
		t.Fatalf("the reporter took:\n%s\nwant:\n%s", heldCallsString(calls), heldCallsString(want))
	}
}

// isSessionCount0 is whether wire is the session's held count of 0, as the reporter posts it.
func isSessionCount0(wire heldWire) bool {
	var body heldSessionBody
	return wire.path == "/api/v2/agents/"+sessionID+"/held-reports" && json.Unmarshal([]byte(wire.body), &body) == nil &&
		body.Count == 0 && body.Reason == HeldNone
}

// exitStore is the journal's store under an exit row: while hold is set, each batch that holds a
// capture's response record waits for release, or, where heedsContext, for the end of its call's
// context, whichever comes first.
type exitStore struct {
	journalStore
	heedsContext     bool
	hold             atomic.Bool
	once             sync.Once
	entered, release chan struct{}
}

func (s *exitStore) Append(ctx context.Context, data []byte) error {
	if s.hold.Load() && bytes.Contains(data, []byte(`"kind":"response"`)) {
		s.once.Do(func() { close(s.entered) })
		ended := ctx.Done()
		if !s.heedsContext {
			ended = nil
		}
		select {
		case <-s.release:
		case <-ended:
			return ctx.Err()
		}
	}
	return s.journalStore.Append(ctx, data)
}

// The bridge sets the session's held count to 0 once Claude Code has ended, beside its inbox's
// removal and before it closes its journal. It closes its journal before it stops the capture,
// whose stop waits for each request's journal append. So a store append that hangs as the bridge
// exits keeps neither the count of 0 from Dispatch nor the bridge from ending. In the first row
// the store ends the call once its context ends, as the journal's Close ends it. In the second
// the store ignores that end, and the row releases it only once the count of 0 has reached
// Dispatch, which a count sent after the journal's Close would never do. The bridge runs on a
// stopClock raised, as it is told to stop, to just under its stop bound, Grace + drainTimeout +
// inboxFlushTimeout + flushTimeout: every bound of its exit can pass but that whole one, and a
// wait of the bridge's on that bound would end only past it.
func TestAStoreAppendHungAtExitKeepsNeitherTheCountOf0NorTheExit(t *testing.T) {
	for _, row := range []struct {
		name         string
		heedsContext bool
	}{
		{name: "a store that ends a call with its context", heedsContext: true},
		{name: "a store that ignores its context"},
	} {
		t.Run(row.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"ok":true}`)
			}))
			t.Cleanup(upstream.Close)
			dispatch, requests := heldDispatch(t, nil)
			clock := &stopClock{}
			sink := &exitStore{heedsContext: row.heedsContext, entered: make(chan struct{}), release: make(chan struct{})}
			var reporter *heldReports
			r := startRigWith(t, append([]string{"ANTHROPIC_BASE_URL=" + upstream.URL}, readAhead...), clock, func(cfg *Config) {
				cfg.JournalSink = sink
				cfg.Held = NewHeldReporter(HeldReporterConfig{DispatchURL: dispatch.URL, SessionID: sessionID, HTTP: dispatch.Client(), Clock: clock})
				reporter = cfg.Held.(*heldReports)
			}, "-p", "--resume", sessionID)
			// The release lets a bridge that waits on the store for ever end once the row is over.
			release := sync.OnceFunc(func() { close(sink.release) })
			t.Cleanup(release)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,gate:model,model,echo,assistant,completed,result:self:1"))
			r.waitFor("the hand-over to reach Claude Code", func() bool { return r.writes(dispatchUUID) == 1 })
			sink.hold.Store(true)
			r.release("model")
			testwait.Receive(t, "the store's append of the capture's answer", sink.entered)
			untilHeldIdle(t, reporter)
			for len(requests) > 0 {
				<-requests
			}
			clock.raise(Grace + drainTimeout + inboxFlushTimeout + flushTimeout - time.Nanosecond)
			r.stopped()
			for !isSessionCount0(testwait.Receive(t, "the session's held count of 0 while the store's append hangs", requests)) {
			}
			if !row.heedsContext {
				release()
			}
			r.done <- testwait.Receive(t, "Run to return", r.done)
		})
	}
}

// Told to stop, the bridge waits for the session's held count of 0 to reach Dispatch only until
// its stop bound, Grace + drainTimeout + inboxFlushTimeout + flushTimeout, counted from the stop,
// has passed on its clock, so a Dispatch that takes the count and never answers keeps the bridge
// no longer than the shim's kill leaves it, however late Claude Code ended. The bridge runs on a
// stopClock: once the bridge has taken its stop's bound, the row lets Grace pass, then all of the
// bound but its end, and the bridge still waits for the count; at the bound's end it returns.
func TestADispatchThatNeverAnswersTheCountOf0HoldsTheExitOnlyUntilTheStopBound(t *testing.T) {
	var hang atomic.Bool
	dispatch, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) {
		if hang.Load() {
			<-r.Context().Done()
		}
	})
	clock := &stopClock{}
	var reporter *heldReports
	r := startRigWith(t, readAhead, clock, func(cfg *Config) {
		cfg.Held = NewHeldReporter(HeldReporterConfig{DispatchURL: dispatch.URL, SessionID: sessionID, HTTP: dispatch.Client(), Clock: clock})
		reporter = cfg.Held.(*heldReports)
	}, "-p", "--resume", sessionID)
	r.prompt("p1", "say WAITING for CI")
	r.expect("agent_start", nil)
	r.expect("agent_end", nil)
	untilHeldIdle(t, reporter)
	for len(requests) > 0 {
		<-requests
	}
	hang.Store(true)
	bound := Grace + drainTimeout + inboxFlushTimeout + flushTimeout
	r.stopped()
	r.waitFor("the bridge to take its stop's bound on its clock", func() bool {
		clock.mu.Lock()
		defer clock.mu.Unlock()
		return slices.ContainsFunc(clock.waiting, func(timer stopTimer) bool { return timer.length == bound })
	})
	clock.raise(Grace)
	for !isSessionCount0(testwait.Receive(t, "the session's held count of 0 that Dispatch holds", requests)) {
	}
	clock.raise(bound - time.Nanosecond)
	if testwait.Holds(300*time.Millisecond, testwait.Poll, func() bool { return len(r.done) > 0 }) {
		t.Fatal("the bridge returned before its stop bound passed, while Dispatch held the count of 0: it gave the count less than the time it had")
	}
	clock.raise(bound)
	r.done <- testwait.Receive(t, "Run to return once its stop bound passed", r.done)
}

// heldTargets is the reports that hold a Send whose line names message, and attempt where it is
// nonzero, awaiting_take and that clear it.
func heldTargets(message string, attempt HeldAttempt) (awaiting, cleared heldCall) {
	target := heldCall{method: "Message", message: message}
	if attempt != (HeldAttempt{}) {
		target = heldCall{method: "Attempt", attempt: attempt}
	}
	awaiting, cleared = target, target
	awaiting.reason = HeldAwaitingTake
	return awaiting, cleared
}

// heldOnlyOn is whether every attempt or message report calls holds is one of reports.
func heldOnlyOn(calls []heldCall, reports ...heldCall) bool {
	return !slices.ContainsFunc(calls, func(c heldCall) bool {
		return (c.method == "Attempt" || c.method == "Message") && !slices.Contains(reports, c)
	})
}

// counted is whether calls hold a session count above 0.
func counted(calls []heldCall) bool {
	return slices.ContainsFunc(calls, func(c heldCall) bool { return c.method == "Session" && c.count > 0 })
}

// A person's Send whose client takes no receipts, as every claude-envoy from 7.3.0 to 10.0.6
// writes it, is held awaiting_take from its handover on: such a client accepts the Send at
// Dispatch before it writes the line and posts no written receipt, so only the hold keeps the Send
// from reading delivered. The hold reaches the reporter before the line reaches Claude Code,
// outside the session's count, stays while the take's record waits for its sync, and ends once
// that record is durable and a sync covers the Send's row. A marked Send's client holds it itself:
// it gets no report before its take.
func TestAnUnmarkedSendIsHeldFromItsHandoverUntilItsDurableTake(t *testing.T) {
	for _, row := range []struct {
		name   string
		line   func(t *testing.T) (map[string]any, HeldAttempt)
		marked bool
	}{
		{name: "claude-envoy 7.3.0's line", line: func(*testing.T) (map[string]any, HeldAttempt) {
			return releasedSendLine("dispatch-send", sendScript), HeldAttempt{}
		}},
		{name: "an unmarked attempt's line", line: func(t *testing.T) (map[string]any, HeldAttempt) {
			line, attempt := guardedSend(t, "send", "dispatch-send", 1, sendScript)
			delete(line, "take_receipts")
			return line, attempt
		}},
		{name: "a marked line", marked: true, line: func(*testing.T) (map[string]any, HeldAttempt) {
			return marked("send", dispatchUUID, sendScript), HeldAttempt{}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			held, files := &fakeHeld{}, &journalFiles{}
			files.holdSyncs(t)
			r := heldRig(t, held, files, nil, nil, nil)
			journalStarts(t, files)
			line, attempt := row.line(t)
			id, uuid := line["id"].(string), heldTag("dispatch-send")
			if u, ok := line["uuid"].(string); ok {
				uuid = u
			}
			awaiting, cleared := heldTargets("dispatch-send", attempt)
			inbox := r.dialInbox()
			inbox.writeLine(line)
			handover := heldSyncOf(t, r, files, JournalHandover, uuid)
			if !row.marked {
				r.reported(held, awaiting)
			}
			if n := r.writes(uuid); n != 0 {
				t.Fatalf("the Send reached Claude Code %d times before its handover was durable", n)
			}
			handover.free()
			take := heldSyncOf(t, r, files, JournalTake, uuid)
			inbox.noAnswer()
			allowed := []heldCall{awaiting}
			if row.marked {
				allowed = nil
			}
			if calls := held.taken(); !heldOnlyOn(calls, allowed...) || counted(calls) {
				t.Fatalf("before the take was durable the reporter took:\n%s\nwant only %+v, and no session count", heldCallsString(calls), allowed)
			}
			freeHeldSyncs(files)
			take.free()
			if row.marked {
				r.takenOnceSynced(inbox, id)
				return
			}
			if got := inbox.answer(); got != (InboxAnswer{ID: id, OK: true}) {
				t.Fatalf("the Send got %+v, want taken", got)
			}
			calls := r.reported(held, cleared)
			if !heldOnlyOn(calls, awaiting, cleared) || counted(calls) || slices.Index(calls, awaiting) > slices.Index(calls, cleared) {
				t.Fatalf("the reporter took:\n%s\nwant the Send held awaiting_take, then cleared, and no session count", heldCallsString(calls))
			}
		})
	}
}

// A person's Send whose client takes no receipts that arrives while another Send's turn runs waits
// in the bridge's queue for that turn, and is held awaiting_take for its whole wait, before it
// reaches Claude Code and outside the session's count, so the session shows only its running turn.
// Nothing clears that hold while it waits: only its own durable take does.
func TestAnUnmarkedSendQueuedBehindARunningTurnIsHeldForItsWholeWait(t *testing.T) {
	held := &fakeHeld{}
	r := heldRig(t, held, &journalFiles{}, nil, nil, nil)
	first := r.dialInbox()
	first.writeLine(releasedSendLine("dispatch-first", "script queued,started,init,echo,gate:run,assistant,completed,result:self:1"))
	r.waitFor("the first Send to reach Claude Code", func() bool { return r.writes(heldTag("dispatch-first")) == 1 })
	send := r.dialInbox()
	send.writeLine(releasedSendLine("dispatch-send", sendScript))
	r.queued("dispatch-send")
	awaiting, cleared := heldTargets("dispatch-send", HeldAttempt{})
	r.reported(held, awaiting)
	if n := r.writes(heldTag("dispatch-send")); n != 0 {
		t.Fatalf("the queued Send reached Claude Code %d times while the first Send's turn ran", n)
	}
	send.noAnswer()
	if calls := held.taken(); slices.Contains(calls, cleared) || counted(calls) {
		t.Fatalf("while the queued Send waited the reporter took:\n%s\nwant its hold kept and no session count", heldCallsString(calls))
	}
	r.release("run")
	if got := first.answer(); got != (InboxAnswer{ID: "dispatch-first", OK: true}) {
		t.Fatalf("the first Send got %+v, want taken", got)
	}
	if got := send.answer(); got != (InboxAnswer{ID: "dispatch-send", OK: true}) {
		t.Fatalf("the queued Send got %+v, want taken", got)
	}
	calls := r.reported(held, cleared)
	if r.journalHolds(JournalTake, heldTag("dispatch-send")) == nil || counted(calls) {
		t.Fatalf("the queued Send's hold ended with no durable take, or a session count was reported:\n%s", heldCallsString(calls))
	}
}

// The durable take of a person's Send whose client takes no receipts ends its hold only once a sync
// covers the Send's row: that client posts no written receipt, so a take whose row Claude Code has
// not written yet keeps the waiting line rather than delivered. The bridge reads the transcript
// again on its clock while the row is missing, and the read that finds it ends the hold once synced.
func TestAnUnmarkedSendsTakeKeepsItsHoldUntilASyncCoversItsRow(t *testing.T) {
	held, clock := &fakeHeld{}, &stopClock{}
	r := heldRig(t, held, &journalFiles{}, clock, nil, nil)
	inbox := r.dialInbox()
	inbox.writeLine(releasedSendLine("dispatch-send", "script queued,started,init,echo:lost,assistant,completed,result:self:1,gate:row,row"))
	if got := inbox.answer(); got != (InboxAnswer{ID: "dispatch-send", OK: true}) {
		t.Fatalf("the Send got %+v, want taken by its echo", got)
	}
	if r.journalHolds(JournalTake, heldTag("dispatch-send")) == nil {
		t.Fatal("the Send was answered taken with no durable take")
	}
	awaiting, cleared := heldTargets("dispatch-send", HeldAttempt{})
	r.reported(held, awaiting)
	reads := func() int { return strings.Count(r.log.String(), "bytes of the native transcript in") }
	before := reads()
	clock.raise(rereadDelay)
	r.logged("the native transcript is read again for a Send an owed mark keeps, or a take whose row waits for its sync")
	r.waitFor("the read again to end", func() bool { return reads() > before })
	if calls := held.taken(); slices.Contains(calls, cleared) {
		t.Fatalf("the hold ended while the Send's row was missing:\n%s", heldCallsString(calls))
	}
	r.release("row")
	r.waitFor("Claude Code to write the Send's row", func() bool {
		data, _ := os.ReadFile(r.transcriptPath())
		return strings.Contains(string(data), `"uuid":"`+heldTag("dispatch-send")+`"`)
	})
	clock.raise(3 * rereadDelay)
	calls := r.reported(held, cleared)
	if counted(calls) {
		t.Fatalf("a Send awaiting its take was counted in the session's holds:\n%s", heldCallsString(calls))
	}
}

// A restart keeps the hold of a person's Send whose client takes no receipts, whose take an earlier
// bridge recorded before a sync covered the Send's row, until a sync covers that row, as the live
// path does: that client posts no written receipt, so a clear at the restart would show the Send
// delivered while its row may still be lost. The restart reports no clear while the row's sync is
// held, and clears the hold once the sync goes on.
func TestARestartKeepsAnUnmarkedTakesHoldUntilASyncCoversItsRow(t *testing.T) {
	const message = "dispatch-send"
	uuid := heldTag(message)
	frame, err := userLine(sendScript, nil, uuid)
	if err != nil {
		t.Fatal(err)
	}
	seed := []JournalRecord{
		{Kind: JournalHandover, ID: message, UUID: uuid, DispatchMessageID: message, Line: frame},
		{Kind: JournalTake, ID: message, UUID: uuid, Evidence: JournalEvidenceEcho},
	}
	held, files, loss := &fakeHeld{}, &journalFiles{}, &powerLoss{hold: make(chan struct{})}
	release := sync.OnceFunc(func() { close(loss.hold) })
	t.Cleanup(release)
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile, cfg.Held, cfg.syncTranscript = files.open, held, loss.sync
		writeRestored(t, filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl"), nativeRow(uuid))
		seedJournal(t, *cfg, seed)
	}, "-p", "--resume", sessionID)
	_, cleared := heldTargets(message, HeldAttempt{})
	if calls := r.reported(held, heldCall{method: "Session", count: 0, reason: HeldNone}); slices.Contains(calls, cleared) {
		t.Fatalf("the restart cleared the Send's hold before a sync covered its row:\n%s", heldCallsString(calls))
	}
	r.logged("bytes of the native transcript in")
	if testwait.Holds(300*time.Millisecond, testwait.Poll, func() bool { return slices.Contains(held.taken(), cleared) }) {
		t.Fatalf("the Send's hold was cleared while its row's sync was held:\n%s", heldCallsString(held.taken()))
	}
	release()
	r.reported(held, cleared)
}

// A held line of a person's Send whose client takes no receipts, waiting in the bridge's queue,
// that another attempt of its message supersedes is never written, so its hold ends there. Here a
// read of the transcript, which the take of the turn ahead of it starts, finds the row of another
// attempt of the message. The Send's next line, an exact line of a client that takes no receipts,
// is then held in its place, and keeps its hold until its own take.
func TestASupersededUnmarkedLineEndsItsHoldAndTheSendsNextLineKeepsItsOwn(t *testing.T) {
	const message = "dispatch-send"
	held := &fakeHeld{}
	r := heldRig(t, held, &journalFiles{}, nil, nil, nil)
	first := r.dialInbox()
	first.writeLine(releasedSendLine("dispatch-first", "script queued,started,init,gate:run,echo,gate:end,assistant,completed,result:self:1"))
	r.waitFor("the first Send to reach Claude Code", func() bool { return r.writes(heldTag("dispatch-first")) == 1 })
	older := r.dialInbox()
	older.writeLine(releasedSendLine(message, sendScript))
	r.queued(message)
	olderHeld, olderCleared := heldTargets(message, HeldAttempt{})
	r.reported(held, olderHeld)
	other, _ := guardedSend(t, "other", message, 3, "")
	if err := os.MkdirAll(filepath.Dir(r.transcriptPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(r.transcriptPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(nativeRow(other["uuid"].(string))); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	r.release("run")
	older.refusedAs(message, codeSuperseded)
	r.reported(held, olderCleared)
	exact, attempt := guardedSend(t, "exact", message, 2, sendScript)
	delete(exact, "take_receipts")
	next := r.dialInbox()
	next.writeLine(exact)
	r.queued("exact")
	exactHeld, exactCleared := heldTargets(message, attempt)
	r.reported(held, exactHeld)
	if calls := held.taken(); slices.Contains(calls, exactCleared) {
		t.Fatalf("the next line's hold ended before its take:\n%s", heldCallsString(calls))
	}
	r.release("end")
	if got := next.answer(); got != (InboxAnswer{ID: "exact", OK: true}) {
		t.Fatalf("the next line got %+v, want taken", got)
	}
	calls := r.reported(held, exactCleared)
	if r.journalHolds(JournalTake, exact["uuid"].(string)) == nil {
		t.Fatalf("the next line's hold ended with no durable take:\n%s", heldCallsString(calls))
	}
	if n := r.writes(heldTag(message)); n != 0 {
		t.Fatalf("the superseded older line reached Claude Code %d times", n)
	}
}

// attemptReasons is the reasons of the Attempt reports calls holds of a, in their order.
func attemptReasons(calls []heldCall, a HeldAttempt) []HeldReason {
	var reasons []HeldReason
	for _, c := range calls {
		if c.method == "Attempt" && c.attempt == a {
			reasons = append(reasons, c.reason)
		}
	}
	return reasons
}

// messageReasons is the reasons of the Message reports calls holds of message, in their order.
func messageReasons(calls []heldCall, message string) []HeldReason {
	var reasons []HeldReason
	for _, c := range calls {
		if c.method == "Message" && c.message == message {
			reasons = append(reasons, c.reason)
		}
	}
	return reasons
}

// handedOver is whether the bridge has handed the frame of uuid to Claude Code: its handover record
// is in the journal's file, and the bridge writes Claude Code the frame once that record is durable.
// A fake Claude Code held by a frozen frame reads one line past it (readAhead) and no more until it
// thaws, so a later frame's write shows only in this record until then.
func handedOver(r *rig, uuid string) bool {
	return r.journalHolds(JournalHandover, uuid) != nil
}

// boundStarted waits for the bridge to start the bound of a frame handed over at clock's time, which
// ends unreadBound on. The bridge starts it as it writes the frame, once the frame's handover record
// is durable (handOver), which comes after handedOver holds: a row that moves the clock on in
// between has the bound start late, past every time the row moves the clock to.
func boundStarted(r *rig, clock *advanceClock) {
	r.t.Helper()
	at := clock.time() + unreadBound
	r.waitFor(fmt.Sprintf("the bridge to start the frame's bound, which ends at %v", at), func() bool { return clock.waiting(at) })
}

// waiting is whether a timer that ends at at waits on the clock.
func (c *advanceClock) waiting(at time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.ContainsFunc(c.timers, func(t advanceTimer) bool { return t.at == at })
}

// A frame F Claude Code reports nothing of after its hand-over, as a Claude Code stopped right then
// does, gets no take answer, and the current claude-envoy writes each later line on its connection
// once the one before it is written, not answered: G, sent a second after F's hand-over, and H, four
// seconds after it, reach the bridge at once. Each is reported held behind_undecided 20 s after its
// own wait starts, G at 21 s and H at 24 s, well before F's 30 s bound, and the session's count reads
// each. G keeps that hold until it goes to Claude Code past F at F's bound, and H, behind G, which
// Claude Code reports nothing of either, keeps its own until it goes past G at G's: each is then
// re-reported awaiting_take, and its own evidence governs it. F, then G, then H are written once each.
func TestSendsBehindAFrozenFrameAreHeldTwentySecondsIntoTheirWaitUntilEachGoes(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r := lifecycleShown(t, held, clock)
	chain := r.dialInbox()
	chain.writeLine(marked("frozen", dispatchUUID, frozenScript))
	r.waitFor("Claude Code to read F", func() bool { return r.writes(dispatchUUID) == 1 })
	gLine, gAttempt := guardedSend(t, "g", "dispatch-g", 2, sendScript)
	hLine, hAttempt := guardedSend(t, "h", "dispatch-h", 3, sendScript)
	gUUID, hUUID := gLine["uuid"].(string), hLine["uuid"].(string)
	clock.advance(time.Second)
	chain.writeLine(gLine)
	r.logged("Envoy delivery g waits")
	clock.advance(3 * time.Second)
	chain.writeLine(hLine)
	r.logged("Envoy delivery h waits")
	clock.advance(untakenReportAfter - 3*time.Second - time.Millisecond)
	if reasons := attemptReasons(held.taken(), gAttempt); len(reasons) != 0 {
		t.Fatalf("G was reported %v before it had waited %v", reasons, untakenReportAfter)
	}
	clock.advance(time.Millisecond)
	r.reported(held, heldCall{method: "Attempt", attempt: gAttempt, reason: HeldBehindUndecided})
	r.reported(held, heldCall{method: "Session", count: 1, reason: HeldBehindUndecided})
	clock.advance(3 * time.Second)
	r.reported(held, heldCall{method: "Attempt", attempt: hAttempt, reason: HeldBehindUndecided})
	r.reported(held, heldCall{method: "Session", count: 2, reason: HeldBehindUndecided})
	chain.noAnswer()
	clock.advance(unreadBound - clock.time())
	chain.undecidedAnswer("frozen")
	r.waitFor("G to go past F at F's bound", func() bool { return r.writes(gUUID) == 1 })
	r.reported(held, heldCall{method: "Attempt", attempt: gAttempt, reason: HeldAwaitingTake})
	clock.advance(2*unreadBound - clock.time() - time.Millisecond)
	if reasons := attemptReasons(held.taken(), hAttempt); !slices.Equal(reasons, []HeldReason{HeldBehindUndecided}) || handedOver(r, hUUID) {
		t.Fatalf("H, still queued behind G, was reported %v and handed over %v, want its hold kept and nothing handed over", reasons, handedOver(r, hUUID))
	}
	clock.advance(time.Millisecond)
	r.waitFor("H to go past G at G's bound", func() bool { return handedOver(r, hUUID) })
	calls := r.reported(held, heldCall{method: "Attempt", attempt: hAttempt, reason: HeldAwaitingTake})
	if reasons := attemptReasons(calls, hAttempt); !slices.Equal(reasons, []HeldReason{HeldBehindUndecided, HeldAwaitingTake}) {
		t.Fatalf("H was reported %v, want behind_undecided until it went, then awaiting_take:\n%s", reasons, heldCallsString(calls))
	}
	r.release("thaw")
	r.waitFor("Claude Code, thawed, to read H", func() bool { return r.writes(hUUID) == 1 })
	writtenInOrder(t, r, dispatchUUID, gUUID, hUUID)
}

// Behind three frames Claude Code reports nothing of, each handed over in turn as the one before it
// goes past at its 30 s bound, the fourth Send S is reported held behind_undecided 20 s after its own
// wait starts, within 30 s of it, and keeps that hold, never re-reported, until it goes to Claude
// Code past the third frame at that frame's bound, 90 s after the first's hand-over: it is then
// re-reported awaiting_take.
func TestTheFourthSendBehindThreeFrozenFramesKeepsItsHeldLineUntilItGoes(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r := lifecycleShown(t, held, clock)
	chain := r.dialInbox()
	chain.writeLine(marked("frozen", dispatchUUID, frozenScript))
	r.waitFor("Claude Code to read the first frame", func() bool { return r.writes(dispatchUUID) == 1 })
	ahead := []string{dispatchUUID}
	for i, id := range []string{"f2", "f3"} {
		line, _ := guardedSend(t, id, "dispatch-"+id, uint32(i+2), sendScript)
		clock.advance(time.Second)
		chain.writeLine(line)
		r.logged("Envoy delivery " + id + " waits")
		ahead = append(ahead, line["uuid"].(string))
	}
	sLine, sAttempt := guardedSend(t, "s", "dispatch-s", 4, sendScript)
	sUUID := sLine["uuid"].(string)
	clock.advance(time.Second)
	chain.writeLine(sLine)
	r.logged("Envoy delivery s waits")
	waits := clock.time()
	clock.advance(untakenReportAfter)
	r.reported(held, heldCall{method: "Attempt", attempt: sAttempt, reason: HeldBehindUndecided})
	if waited := clock.time() - waits; waited > unreadBound {
		t.Fatalf("S was reported held %v after its wait began, past %v", waited, unreadBound)
	}
	for i, uuid := range ahead[1:] {
		clock.advance(time.Duration(i+1)*unreadBound - clock.time())
		r.waitFor("the next frame ahead of S to go at the bound of the one before it", func() bool { return handedOver(r, uuid) })
		boundStarted(r, clock)
		if reasons := attemptReasons(held.taken(), sAttempt); !slices.Equal(reasons, []HeldReason{HeldBehindUndecided}) || handedOver(r, sUUID) {
			t.Fatalf("S, still queued, was reported %v and handed over %v, want its hold kept and nothing handed over", reasons, handedOver(r, sUUID))
		}
	}
	clock.advance(3*unreadBound - clock.time())
	r.waitFor("S to go past the third frame at its bound", func() bool { return handedOver(r, sUUID) })
	calls := r.reported(held, heldCall{method: "Attempt", attempt: sAttempt, reason: HeldAwaitingTake})
	if reasons := attemptReasons(calls, sAttempt); !slices.Equal(reasons, []HeldReason{HeldBehindUndecided, HeldAwaitingTake}) {
		t.Fatalf("S was reported %v, want behind_undecided until it went, then awaiting_take:\n%s", reasons, heldCallsString(calls))
	}
	r.release("thaw")
	r.waitFor("Claude Code, thawed, to read S", func() bool { return r.writes(sUUID) == 1 })
	writtenInOrder(t, r, append(ahead, sUUID)...)
}

// A Send queued behind a frame Claude Code takes within 20 s, by its echo after its started state,
// waits behind that frame's running turn, however long the turn runs, and is never reported held
// behind_undecided, nor counted in the session's holds: the frame had its take before the Send's
// 20 s. Once the turn ends, the Send goes to Claude Code and is taken, after the frame.
func TestASendBehindAFrameTakenWithinTwentySecondsShowsNoHeldLine(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r := lifecycleShown(t, held, clock)
	chain := r.dialInbox()
	chain.writeLine(marked("running", dispatchUUID, "script gate:go,queued,started,init,echo,gate:run,assistant,result:self:1,completed"))
	r.waitFor("Claude Code to read the frame", func() bool { return r.writes(dispatchUUID) == 1 })
	clock.advance(time.Second)
	gLine, gAttempt := guardedSend(t, "g", "dispatch-g", 2, sendScript)
	chain.writeLine(gLine)
	r.logged("Envoy delivery g waits for the next step")
	clock.advance(untakenReportAfter / 2)
	r.release("go")
	r.logged("Envoy delivery running is taken: its echo")
	clock.advance(10 * unreadBound)
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool {
		calls := held.taken()
		return slices.Contains(attemptReasons(calls, gAttempt), HeldBehindUndecided) || counted(calls)
	}) {
		t.Fatalf("a Send behind a running turn was reported held, or counted:\n%s", heldCallsString(held.taken()))
	}
	r.release("run")
	r.takenOnceSynced(chain, "running")
	r.takenOnceSynced(chain, "g")
	r.stepEnds()
	writtenInOrder(t, r, dispatchUUID, gLine["uuid"].(string))
}

// A Send whose client held it in its own queue before writing its line, as behind a card whose
// cut body the client reads whole for 10 s first, gives the start of its person's wait on the line
// (wait_start). Behind a frame Claude Code reports nothing of, the bridge counts its 20 s from that
// start, not from the line's arrival, so the Send is reported held behind_undecided within 30 s
// of being sent, though it reached the bridge 10 s late.
func TestASendWhoseLineCameLateIsHeldTwentySecondsFromItsWaitStart(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r := lifecycleShown(t, held, clock)
	chain := r.dialInbox()
	chain.writeLine(marked("frozen", dispatchUUID, frozenScript))
	r.waitFor("Claude Code to read F", func() bool { return r.writes(dispatchUUID) == 1 })
	gLine, gAttempt := guardedSend(t, "g", "dispatch-g", 2, sendScript)
	sent := clock.time() + time.Second
	gLine["wait_start"] = time.Unix(0, 0).Add(sent).UTC().Format(time.RFC3339Nano)
	clock.advance(sent + 10*time.Second - clock.time())
	chain.writeLine(gLine)
	r.logged("Envoy delivery g waits")
	clock.advance(sent + untakenReportAfter - clock.time())
	r.reported(held, heldCall{method: "Attempt", attempt: gAttempt, reason: HeldBehindUndecided})
	if waited := clock.time() - sent; waited > unreadBound {
		t.Fatalf("G was reported held %v after it was sent, past %v", waited, unreadBound)
	}
	r.release("thaw")
}

// runningScript is a frame the fake Claude Code starts and takes at once, echoing it, and whose
// turn then runs until the test releases "run".
const runningScript = "script queued,started,init,echo,gate:run,assistant,result:self:1,completed"

// A Send G waits behind a running turn and behind the frame queued after that turn. G's own 20 s
// end 3 s after that frame's hand-over, while Claude Code has not started it yet, as Claude Code
// starts each frame it runs in turn some seconds after its hand-over. G is not reported held
// behind_undecided nor counted in the session's holds: its wait behind a message whose arrival is
// not known began only at that hand-over, and Claude Code started the frame 5 s into it. From then
// on G waits behind that frame's running turn, behind which nothing is held, however long the turn
// runs: it is still not reported 20 s past the hand-over. Then the frame, and after it G, are taken
// in turn.
func TestASendWhoseTwentySecondsEndWhileTheNextFrameWaitsToStartShowsNoHeldLine(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r := lifecycleShown(t, held, clock)
	chain := r.dialInbox()
	chain.writeLine(marked("running", dispatchUUID, runningScript))
	r.logged("Envoy delivery running is taken: its echo")
	chain.writeLine(marked("next", otherUUID, "script gate:go,queued,started,init,echo,gate:more,assistant,result:self:1,completed"))
	r.logged("Envoy delivery next waits for the next step")
	clock.advance(time.Second)
	gLine, gAttempt := guardedSend(t, "g", "dispatch-g", 2, sendScript)
	chain.writeLine(gLine)
	r.logged("Envoy delivery g waits for the next step")
	queued := clock.time()
	clock.advance(17 * time.Second)
	r.release("run")
	r.takenOnceSynced(chain, "running")
	r.waitFor("Claude Code to read the next frame as the running turn ends", func() bool { return r.writes(otherUUID) == 1 })
	handed := clock.time()
	shown := func() bool {
		calls := held.taken()
		return slices.Contains(attemptReasons(calls, gAttempt), HeldBehindUndecided) || counted(calls)
	}
	clock.advance(queued + untakenReportAfter - clock.time())
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, shown) {
		t.Fatalf("G was reported held at its own %v, 3 s after the next frame's hand-over:\n%s", untakenReportAfter, heldCallsString(held.taken()))
	}
	clock.advance(2 * time.Second)
	r.release("go")
	r.logged("Envoy delivery next is taken: its echo")
	clock.advance(handed + untakenReportAfter + time.Second - clock.time())
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, shown) {
		t.Fatalf("G was reported held behind the next frame's running turn:\n%s", heldCallsString(held.taken()))
	}
	r.release("more")
	r.takenOnceSynced(chain, "next")
	r.takenOnceSynced(chain, "g")
	writtenInOrder(t, r, dispatchUUID, otherUUID, gLine["uuid"].(string))
}

// A Send G reaches its own 20 s behind a running turn. The frame queued after that turn is then
// handed over, and Claude Code reports nothing of it, as a Claude Code stopped right then does. G
// is reported held behind_undecided 20 s after that hand-over, not before, which is within 30 s of
// the wait the held line explains, and the session's count reads it. G keeps that hold until it
// goes to Claude Code past the frame at the frame's bound, and is then re-reported awaiting_take.
func TestASendBehindAFrameThatNeverStartsIsHeldTwentySecondsAfterItsHandOver(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r := lifecycleShown(t, held, clock)
	chain := r.dialInbox()
	chain.writeLine(marked("running", dispatchUUID, runningScript))
	r.logged("Envoy delivery running is taken: its echo")
	chain.writeLine(marked("frozen", otherUUID, frozenScript))
	r.logged("Envoy delivery frozen waits for the next step")
	clock.advance(time.Second)
	gLine, gAttempt := guardedSend(t, "g", "dispatch-g", 2, sendScript)
	gUUID := gLine["uuid"].(string)
	chain.writeLine(gLine)
	r.logged("Envoy delivery g waits for the next step")
	clock.advance(24 * time.Second)
	r.release("run")
	r.takenOnceSynced(chain, "running")
	r.waitFor("Claude Code to read the frozen frame as the running turn ends", func() bool { return r.writes(otherUUID) == 1 })
	boundStarted(r, clock)
	handed := clock.time()
	clock.advance(untakenReportAfter - time.Millisecond)
	if reasons := attemptReasons(held.taken(), gAttempt); slices.Contains(reasons, HeldBehindUndecided) {
		t.Fatalf("G was reported %v before the frame ahead had gone %v from its hand-over", reasons, untakenReportAfter)
	}
	clock.advance(time.Millisecond)
	r.reportedWithin(held, heldCall{method: "Attempt", attempt: gAttempt, reason: HeldBehindUndecided})
	r.reportedWithin(held, heldCall{method: "Session", count: 1, reason: HeldBehindUndecided})
	clock.advance(handed + unreadBound - clock.time())
	chain.undecidedAnswer("frozen")
	r.waitFor("G to go past the frame at its bound", func() bool { return r.writes(gUUID) == 1 })
	r.reported(held, heldCall{method: "Attempt", attempt: gAttempt, reason: HeldAwaitingTake})
	r.release("thaw")
	writtenInOrder(t, r, dispatchUUID, otherUUID, gUUID)
}

// A person's slash command that its client runs by another way than an inbox line waits in the
// client's own queue behind three lines Claude Code reports nothing of, and the client announces it
// on a connection of its own (a waiting line). The bridge reports it held behind_undecided 20 s
// after its wait starts, within 30 s, and counts it in the session's holds beside the two Sends
// queued behind the first line. Once its client starts it, or withdraws it, the client closes that
// connection, and the hold ends at once, while the Sends keep theirs.
func TestAnAnnouncedCommandBehindFrozenLinesIsHeldUntilItsAnnouncementEnds(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r := lifecycleShown(t, held, clock)
	chain := r.dialInbox()
	chain.writeLine(marked("frozen", dispatchUUID, frozenScript))
	r.waitFor("Claude Code to read the first line", func() bool { return r.writes(dispatchUUID) == 1 })
	var sendAttempts []HeldAttempt
	for i, id := range []string{"f2", "f3"} {
		line, attempt := guardedSend(t, id, "dispatch-"+id, uint32(i+2), sendScript)
		clock.advance(time.Second)
		chain.writeLine(line)
		r.logged("Envoy delivery " + id + " waits")
		sendAttempts = append(sendAttempts, attempt)
	}
	kLine, kAttempt := guardedSend(t, "k", "dispatch-k", 5, "/compact")
	clock.advance(time.Second)
	sent := clock.time()
	announced := r.dialInbox()
	announced.writeLine(waitingLine(kLine, sent))
	r.logged("Envoy delivery k is announced waiting in its client's queue")
	clock.advance(untakenReportAfter)
	r.reported(held, heldCall{method: "Attempt", attempt: kAttempt, reason: HeldBehindUndecided})
	r.reported(held, heldCall{method: "Session", count: 3, reason: HeldBehindUndecided})
	if waited := clock.time() - sent; waited > unreadBound {
		t.Fatalf("the command was reported held %v after its wait began, past %v", waited, unreadBound)
	}
	if err := announced.conn.Close(); err != nil {
		t.Fatal(err)
	}
	calls := r.reported(held, heldCall{method: "Attempt", attempt: kAttempt, reason: HeldNone})
	r.reported(held, heldCall{method: "Session", count: 2, reason: HeldBehindUndecided})
	for _, a := range sendAttempts {
		if reasons := attemptReasons(calls, a); !slices.Equal(reasons, []HeldReason{HeldBehindUndecided}) {
			t.Fatalf("Send %+v was reported %v, want its hold kept:\n%s", a, reasons, heldCallsString(calls))
		}
	}
	if n := r.writes(kLine["uuid"].(string)); n != 0 {
		t.Fatalf("the bridge wrote the announced command to Claude Code %d times", n)
	}
	r.release("thaw")
}

// waitingLine is the waiting line that announces the frame of line, which its client keeps in its
// own queue, under the id and row ids that line carries, its person's wait having begun at
// waitStart on the test's clock.
func waitingLine(line map[string]any, waitStart time.Duration) map[string]any {
	return map[string]any{
		"kind": "waiting", "id": line["id"], "uuid": line["uuid"], "legacy_uuid": line["legacy_uuid"],
		"message": line["message"], "wait_start": time.Unix(0, 0).Add(waitStart).UTC().Format(time.RFC3339Nano),
	}
}

// A person's Send its client keeps unresolved, since that client cannot yet tell whether Claude
// Code has it, is announced on a connection of its own with the reason undecided_input. With
// nothing queued ahead of it, the bridge reports it held undecided_input under its attempt at once,
// with no 20 s wait, and counts it in the session's holds; the hold ends when the client ends the
// announcement, as it does once it has accepted the Send or posted its cannot-tell reply, and the
// bridge writes nothing of it. The control, the same waiting line with no reason, announces a frame
// that waits behind others, which nothing ahead of it holds, so it is held by nothing.
func TestASendAnnouncedUndecidedIsHeldUntilItsAnnouncementEnds(t *testing.T) {
	for _, row := range []struct {
		name   string
		reason string
	}{
		{name: "announced undecided", reason: "undecided_input"},
		{name: "control: announced waiting", reason: ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			held, clock := &fakeHeld{}, &advanceClock{}
			r := lifecycleShown(t, held, clock)
			sLine, sAttempt := guardedSend(t, "s", "dispatch-s", 2, sendScript)
			waiting := waitingLine(sLine, clock.time())
			if row.reason != "" {
				waiting["reason"] = row.reason
			}
			announced := r.dialInbox()
			announced.writeLine(waiting)
			hold := heldCall{method: "Attempt", attempt: sAttempt, reason: HeldUndecidedInput}
			counted := heldCall{method: "Session", count: 1, reason: HeldUndecidedInput}
			if row.reason == "" {
				r.logged("Envoy delivery s is announced waiting in its client's queue")
				announced.noAnswer()
				if reasons := attemptReasons(held.taken(), sAttempt); len(reasons) != 0 {
					t.Fatalf("a frame announced waiting with nothing ahead of it was reported %v", reasons)
				}
				return
			}
			within(t, r, "the Send announced undecided held undecided_input and counted", func() bool {
				calls := held.taken()
				return slices.Contains(calls, hold) && slices.Contains(calls, counted)
			})
			if err := announced.conn.Close(); err != nil {
				t.Fatal(err)
			}
			calls := r.reported(held, heldCall{method: "Attempt", attempt: sAttempt, reason: HeldNone})
			if reasons := attemptReasons(calls, sAttempt); !slices.Equal(reasons, []HeldReason{HeldUndecidedInput, HeldNone}) {
				t.Fatalf("the Send announced undecided was reported %v, want undecided_input until its announcement ended:\n%s", reasons, heldCallsString(calls))
			}
			r.waitFor("the session's count to read nothing held", func() bool {
				calls := held.taken()
				at := slices.Index(calls, counted)
				return at >= 0 && slices.Contains(calls[at:], heldCall{method: "Session", count: 0, reason: HeldNone})
			})
			if n := r.writes(sLine["uuid"].(string)); n != 0 {
				t.Fatalf("the bridge wrote the Send announced undecided to Claude Code %d times", n)
			}
		})
	}
}

// A person's Send its client keeps in its own queue behind a slash command, which waits there behind
// a line Claude Code reports nothing of, is announced on a connection of its own as the command is,
// under the id and row ids its line will carry. The bridge reports both held behind_undecided 20 s
// after their wait starts, and counts both. Once the command starts, its client ends the command's
// announcement and writes the Send's line, and ends the Send's announcement only after that: the
// command's hold ends, and the Send keeps the hold its announcement made, counted once, while its
// line waits queued behind the frozen line. It then goes as a queued line goes: it is re-reported
// awaiting_take as it goes to Claude Code past that line at its bound.
func TestASendAnnouncedBehindAWaitingCommandKeepsItsHoldOnceItsLineComes(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r := lifecycleShown(t, held, clock)
	chain := r.dialInbox()
	chain.writeLine(marked("frozen", dispatchUUID, frozenScript))
	r.waitFor("Claude Code to read the frozen line", func() bool { return r.writes(dispatchUUID) == 1 })
	kLine, kAttempt := guardedSend(t, "k", "dispatch-k", 2, "/compact")
	lLine, lAttempt := guardedSend(t, "l", "dispatch-l", 3, sendScript)
	lUUID := lLine["uuid"].(string)
	clock.advance(time.Second)
	sent := clock.time()
	command := r.dialInbox()
	command.writeLine(waitingLine(kLine, sent))
	r.logged("Envoy delivery k is announced waiting in its client's queue")
	send := r.dialInbox()
	send.writeLine(waitingLine(lLine, sent))
	r.logged("Envoy delivery l is announced waiting in its client's queue")
	clock.advance(untakenReportAfter)
	r.reported(held, heldCall{method: "Attempt", attempt: kAttempt, reason: HeldBehindUndecided})
	r.reported(held, heldCall{method: "Attempt", attempt: lAttempt, reason: HeldBehindUndecided})
	r.reported(held, heldCall{method: "Session", count: 2, reason: HeldBehindUndecided})
	if err := command.conn.Close(); err != nil {
		t.Fatal(err)
	}
	r.reported(held, heldCall{method: "Attempt", attempt: kAttempt, reason: HeldNone})
	r.reported(held, heldCall{method: "Session", count: 1, reason: HeldBehindUndecided})
	lLine["wait_start"] = waitingLine(lLine, sent)["wait_start"]
	chain.writeLine(lLine)
	r.logged("Envoy delivery l waits")
	if err := send.conn.Close(); err != nil {
		t.Fatal(err)
	}
	r.logged("Envoy delivery l is announced no more")
	calls := held.taken()
	if reasons := attemptReasons(calls, lAttempt); !slices.Equal(reasons, []HeldReason{HeldBehindUndecided}) {
		t.Fatalf("the Send, its line queued, was reported %v once its announcement ended, want its hold kept:\n%s", reasons, heldCallsString(calls))
	}
	var session heldCall
	for _, c := range calls {
		if c.method == "Session" {
			session = c
		}
	}
	if session != (heldCall{method: "Session", count: 1, reason: HeldBehindUndecided}) {
		t.Fatalf("the session's held line reads %+v, want the Send counted once:\n%s", session, heldCallsString(calls))
	}
	clock.advance(unreadBound - clock.time())
	chain.undecidedAnswer("frozen")
	r.waitFor("the Send to go past the frozen line at its bound", func() bool { return handedOver(r, lUUID) })
	calls = r.reported(held, heldCall{method: "Attempt", attempt: lAttempt, reason: HeldAwaitingTake})
	if reasons := attemptReasons(calls, lAttempt); !slices.Equal(reasons, []HeldReason{HeldBehindUndecided, HeldAwaitingTake}) {
		t.Fatalf("the Send was reported %v, want behind_undecided until it went, then awaiting_take:\n%s", reasons, heldCallsString(calls))
	}
	if n := r.writes(kLine["uuid"].(string)); n != 0 {
		t.Fatalf("the bridge wrote the announced command to Claude Code %d times", n)
	}
	r.release("thaw")
}

// syncGate holds each fsync of Claude Code's transcript while it is held, as a disk that has not
// caught up does, so a take can come before its row's sync.
type syncGate struct {
	mu   sync.Mutex
	held chan struct{}
}

func (g *syncGate) sync(file *os.File) error {
	g.mu.Lock()
	held := g.held
	g.mu.Unlock()
	if held != nil {
		<-held
	}
	return file.Sync()
}

// hold holds each later fsync until release.
func (g *syncGate) hold() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held = make(chan struct{})
}

// release lets each held fsync and each later one go on.
func (g *syncGate) release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held != nil {
		close(g.held)
		g.held = nil
	}
}

// A person's marked Send queued, or announced while its client keeps it in its own queue and then
// queued once its line comes, behind a frame Claude Code reports nothing of, is held
// behind_undecided at 20 s and counted. An announced Send's line comes while its announcement is
// still open, since its client ends a line's announcement only at the bridge's first answer to
// that line, and the bridge keeps one hold of the attempt: the session's count reads the Send
// once, never twice. Once the frame ahead is taken the Send is re-reported awaiting_take, which
// leaves the count. Claude Code then takes the Send before any sync covers its row, so its take is
// answered take_unrecorded: its hold stays awaiting_take, with no none written between its take
// and that hold, until its settled line clears it once a sync covers the row. Nothing holds it
// again while an announcement is still open, nor once that ends.
func TestASendHeldThenTakenBeforeItsRowsSyncGoesStraightToAwaitingTake(t *testing.T) {
	for _, announced := range []bool{false, true} {
		t.Run(map[bool]string{false: "queued", true: "announced"}[announced], func(t *testing.T) {
			held, clock, gate := &fakeHeld{}, &advanceClock{}, &syncGate{}
			r := lifecycleShownWith(t, clock, func(cfg *Config) { cfg.Held, cfg.syncTranscript = held, gate.sync })
			// Registered after the rig's cleanup, so it runs first: the bridge's end waits on no held fsync.
			t.Cleanup(gate.release)
			chain := r.dialInbox()
			chain.writeLine(marked("frozen", dispatchUUID, frozenScript))
			r.waitFor("Claude Code to read the frozen line", func() bool { return r.writes(dispatchUUID) == 1 })
			lLine, lAttempt := guardedSend(t, "l", "dispatch-l", 2, sendScript)
			clock.advance(time.Second)
			sent := clock.time()
			var announcement *inboxClient
			if announced {
				announcement = r.dialInbox()
				announcement.writeLine(waitingLine(lLine, sent))
				r.logged("Envoy delivery l is announced waiting in its client's queue")
			} else {
				chain.writeLine(lLine)
				r.logged("Envoy delivery l waits")
			}
			clock.advance(untakenReportAfter)
			r.reported(held, heldCall{method: "Attempt", attempt: lAttempt, reason: HeldBehindUndecided})
			r.reported(held, heldCall{method: "Session", count: 1, reason: HeldBehindUndecided})
			if announced {
				clock.advance(4 * time.Second)
				lLine["wait_start"] = waitingLine(lLine, sent)["wait_start"]
				chain.writeLine(lLine)
				r.logged("Envoy delivery l waits")
				if reasons := attemptReasons(held.taken(), lAttempt); !slices.Equal(reasons, []HeldReason{HeldBehindUndecided}) {
					t.Fatalf("the Send, announced and queued, was reported %v, want its one hold kept:\n%s", reasons, heldCallsString(held.taken()))
				}
			}
			gate.hold()
			r.release("thaw")
			if got := chain.answer(); got.ID != "frozen" || got.OK || got.Code != codeTakeUnrecorded {
				t.Fatalf("the frame ahead got %+v before its row's sync, want %s; the bridge logged:\n%s", got, codeTakeUnrecorded, r.log)
			}
			if reasons := attemptReasons(held.taken(), lAttempt); !slices.Equal(reasons, []HeldReason{HeldBehindUndecided, HeldAwaitingTake}) {
				t.Fatalf("once the frame ahead was taken the Send was reported %v, want behind_undecided and then awaiting_take:\n%s", reasons, heldCallsString(held.taken()))
			}
			if got := chain.answer(); got.ID != "l" || got.OK || got.Code != codeTakeUnrecorded {
				t.Fatalf("the Send got %+v before its row's sync, want %s; the bridge logged:\n%s", got, codeTakeUnrecorded, r.log)
			}
			calls := held.taken()
			if reasons := attemptReasons(calls, lAttempt); !slices.Equal(reasons, []HeldReason{HeldBehindUndecided, HeldAwaitingTake}) {
				t.Fatalf("by its take answer, its row unsynced, the Send was reported %v, want its awaiting_take kept with no none between its take and its settled line:\n%s", reasons, heldCallsString(calls))
			}
			var last heldCall
			for _, c := range calls {
				if c.method != "Session" {
					continue
				}
				if c.count > 1 {
					t.Fatalf("the session's held line read %d, want the Send counted once:\n%s", c.count, heldCallsString(calls))
				}
				last = c
			}
			if last != (heldCall{method: "Session", count: 0, reason: HeldNone}) {
				t.Fatalf("the session's held line read %+v by the Send's take answer, want none counted:\n%s", last, heldCallsString(calls))
			}
			gate.release()
			r.acknowledgedOnce(JournalAckSettled, "frozen")
			r.acknowledgedOnce(JournalAckSettled, "l")
			r.waitFor("the Send's hold cleared once its settled line went out", func() bool {
				return slices.Equal(attemptReasons(held.taken(), lAttempt), []HeldReason{HeldBehindUndecided, HeldAwaitingTake, HeldNone})
			})
			if announced {
				if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return len(attemptReasons(held.taken(), lAttempt)) > 3 }) {
					t.Fatalf("the Send was held again after its settled line while its announcement was open:\n%s", heldCallsString(held.taken()))
				}
				if err := announcement.conn.Close(); err != nil {
					t.Fatal(err)
				}
				r.logged("Envoy delivery l is announced no more")
			}
			if reasons := attemptReasons(held.taken(), lAttempt); len(reasons) != 3 {
				t.Fatalf("the Send was reported %v, want nothing after its settled line's none:\n%s", reasons, heldCallsString(held.taken()))
			}
			r.stepEnds()
			writtenInOrder(t, r, dispatchUUID, lLine["uuid"].(string))
		})
	}
}
