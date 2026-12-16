package claudebridge

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// heldCall is one call a fakeHeld took: Attempt, Message, Session, Withdrawal, WithdrawalReply or
// Close, with its arguments.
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
func (f *fakeHeld) Close() { f.add(heldCall{method: "Close"}) }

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

// reported waits for held to have taken want, and answers every call it took.
func (r *rig) reported(held *fakeHeld, want heldCall) []heldCall {
	r.t.Helper()
	r.waitFor(fmt.Sprintf("the held report %+v", want), func() bool { return slices.Contains(held.taken(), want) })
	return held.taken()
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
			}
			r.reported(held, report)
			calls := r.reported(held, heldCall{method: "Session", count: 0, reason: HeldNone})
			if r.journalHolds(JournalTake, line["uuid"].(string)) == nil {
				t.Fatalf("the hold ended with no take record:\n%s", heldCallsString(calls))
			}
		})
	}
}

// B, the held state: a person's Send waiting behind a frame Claude Code may still hold queued is
// reported held, behind_undecided, until its own take is durable: one that arrives behind it, and
// one queued for the next step before that frame was left undecided. Another turn's result leaves
// the frame's step open, and the frame stays queued with no turn running until its bound leaves it
// undecided. Its marked line is answered undecided while it waits, and its take sends its settled
// line.
func TestAPersonsSendBehindAnUndecidedFrameIsHeldUntilItsTake(t *testing.T) {
	for _, row := range []struct {
		name, script string
		queuedFirst  bool
	}{
		{name: "arriving behind it", script: "script queued,init,assistant,result:none:1,gate:start,started,init,echo,gate:end,result:self:1,completed"},
		{name: "queued before it was left undecided", script: "script queued,gate:arrive,init,assistant,result:none:1,gate:start,started,init,echo,gate:end,result:self:1,completed", queuedFirst: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			held, clock := &fakeHeld{}, &stopClock{}
			r := heldRig(t, held, &journalFiles{}, clock, nil, nil)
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
				r.anotherTurnsResult()
				clock.raise(unreadBound)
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

// heldBehindFirst starts a rig whose first frame Claude Code leaves queued behind another turn's
// result, which leaves its step open (anotherTurnsResult), with no turn running until its bound
// leaves it undecided, so the person's Send line that follows it is held behind_undecided; Claude
// Code runs the first frame once the test releases "start" and "end". It answers the rig, the
// Send's client and its attempt.
func heldBehindFirst(t *testing.T, held *fakeHeld, script string) (*rig, *inboxClient, HeldAttempt) {
	t.Helper()
	clock := &stopClock{}
	r := heldRig(t, held, &journalFiles{}, clock, nil, nil)
	first := r.dialInbox()
	first.writeLine(marked("first", exactUUID, "script queued,init,assistant,result:none:1,gate:start,started,init,echo,gate:end,result:self:1,completed"))
	r.anotherTurnsResult()
	clock.raise(unreadBound)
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
		r, send, attempt := heldBehindFirst(t, held, "script queued,started,init,result:self:0:pc,cancelled")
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
		r, send, attempt := heldBehindFirst(t, held, "script queued,started,init,assistant,completed,result:other:1,gate:late,result:self:0:pc")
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
				if got := inbox.answer(); got.OK || !strings.Contains(got.Error, "three times") {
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
// owed to later evidence (spec v22, "An input offered again to the same process": "A frame with no
// such sign, on any plugin, may still run in that process, so nothing new is written for it: it
// stays undecided and owned, with its truthful hold"). The line carries no take_receipts mark, so
// its withdrawal waits for its durable record, and its undecided mark answers nothing.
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
				if got := testwait.Receive(t, "the Send's answer", answer); got != row.want {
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

// A journal holding a refused or not-taken decision for a receipt-less line never clears that
// attempt on restart: only durable positive take evidence can clear it.
func TestARestartRefusedOrNotTakenRecordNeverClearsAttempt(t *testing.T) {
	for _, row := range []struct {
		name  string
		after []JournalRecord
	}{
		{name: "not taken decision", after: []JournalRecord{{Kind: JournalDecided, ID: "send", UUID: dispatchUUID, Outcome: JournalOutcomeNotTaken}}},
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
			take := heldSyncOf(t, r, files, JournalTake, settledUUID)
			second.noAnswer()
			send.noAnswer()
			take.free()
			r.reported(held, heldCall{method: "Session", count: 3, reason: HeldRecordUnsaved})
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
			r.reported(held, heldCall{method: "Session", count: 2, reason: HeldRecordUnsaved})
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
			// The refused Send, which its plugin has not offered again, stays held on its attempt.
			calls := r.reported(held, heldCall{method: "Session", count: 1, reason: HeldRecordUnsaved})
			var counts []int
			for _, c := range calls {
				switch {
				case c.method == "Session":
					counts = append(counts, c.count)
				case c.method == "Message" && c.message == "dispatch-send":
				case c == heldCall{method: "Attempt", attempt: refusedAttempt, reason: HeldRecordUnsaved}:
				default:
					t.Fatalf("an agent frame produced a targeted report, or a held Send another: %+v", c)
				}
			}
			if !slices.Equal(slices.Compact(counts), []int{1, 2, 3, 4, 3, 2, 1}) {
				t.Fatalf("session counts = %v, want 1,2,3,4,3,2,1:\n%s", counts, heldCallsString(calls))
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
