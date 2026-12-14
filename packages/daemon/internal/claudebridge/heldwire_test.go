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
)

// heldCall is one call a fakeHeld took: Attempt, Message, Session or Close, with its arguments.
type heldCall struct {
	method  string
	attempt HeldAttempt
	message string
	count   int
	reason  HeldReason
}

// fakeHeld is a HeldReporter that keeps every call, in order.
type fakeHeld struct {
	mu    sync.Mutex
	calls []heldCall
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
	return startRigWith(t, readAhead, clock, func(cfg *Config) {
		cfg.journalFile, cfg.Held = files.open, held
		if prepare != nil {
			prepare(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"))
		}
		seedJournal(t, *cfg, seed)
	}, "-p", "--resume", sessionID)
}

// reported waits for held to have taken want, and answers every call it took.
func (r *rig) reported(held *fakeHeld, want heldCall) []heldCall {
	r.t.Helper()
	r.waitFor(fmt.Sprintf("the held report %+v", want), func() bool { return slices.Contains(held.taken(), want) })
	return held.taken()
}

// B, the held state: a person's Send whose take the journal cannot record yet is answered
// take_unrecorded and reported held, record_unsaved, as an attempt where its line names one and
// by its message otherwise, and the session counts it; the hold ends only once the take is
// durable, and the count with it.
func TestAnUnrecordedTakeHoldsThePersonsSendUntilTheTakeIsDurable(t *testing.T) {
	for _, guarded := range []bool{true, false} {
		t.Run(map[bool]string{true: "a line naming its attempt", false: "a line naming its message alone"}[guarded], func(t *testing.T) {
			held, files, clock := &fakeHeld{}, &journalFiles{}, &stopClock{}
			files.holdSyncs(t)
			r := heldRig(t, held, files, clock, nil, nil)
			journalStarts(t, files)
			line, attempt := guardedSend(t, "send", "dispatch-send", 1, sendScript)
			report := heldCall{method: "Attempt", attempt: attempt}
			if !guarded {
				delete(line, "legacy_uuid")
				line["uuid"] = dispatchUUID
				report = heldCall{method: "Message", message: "dispatch-send"}
			}
			inbox := r.dialInbox()
			inbox.writeLine(line)
			heldSync(t, files, "the handover's sync").free()
			take := heldSync(t, files, "the take's sync")
			files.mu.Lock()
			files.failSync = errors.New("the take's sync failed")
			files.hold = false
			files.mu.Unlock()
			take.free()
			inbox.refusedAs("send", codeTakeUnrecorded)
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
// one queued for the next step before that frame's step ended.
func TestAPersonsSendBehindAnUndecidedFrameIsHeldUntilItsTake(t *testing.T) {
	for _, row := range []struct {
		name, script string
		queuedFirst  bool
	}{
		{name: "arriving behind it", script: "script queued,init,assistant,result:none:1,gate:start,started,init,echo,gate:end,result:self:1,completed"},
		{name: "queued before its step ended", script: "script queued,gate:arrive,init,assistant,result:none:1,gate:start,started,init,echo,gate:end,result:self:1,completed", queuedFirst: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			held := &fakeHeld{}
			r := heldRig(t, held, &journalFiles{}, nil, nil, nil)
			first := r.dialInbox()
			first.writeLine(marked("first", exactUUID, row.script))
			line, attempt := guardedSend(t, "send", "dispatch-send", 2, sendScript)
			send := r.dialInbox()
			if row.queuedFirst {
				r.waitFor("the first frame to reach Claude Code", func() bool { return r.writes(exactUUID) == 1 })
				send.writeLine(line)
				r.logged("Envoy delivery send waits for the next step")
				r.release("arrive")
			} else {
				r.stepEnds()
				send.writeLine(line)
				r.logged("Envoy delivery send waits behind an input Claude Code has not decided")
			}
			r.reported(held, heldCall{method: "Attempt", attempt: attempt, reason: HeldBehindUndecided})
			r.reported(held, heldCall{method: "Session", count: 1, reason: HeldBehindUndecided})
			r.release("start")
			r.release("end")
			if got := send.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
				t.Fatalf("the held Send was answered %+v, want taken", got)
			}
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
	handover := JournalRecord{Kind: JournalHandover, ID: "send", UUID: uuid, LegacyUUID: legacy, Message: "dispatch-send", Line: frame, ReceiptRequired: true}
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
// once more until its take is durable, behind_undecided for one the restart leaves undecided or
// owed.
func TestARestartReportsEachUnsettledSendHeld(t *testing.T) {
	start := []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture"}}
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
		{name: "left undecided", reason: HeldBehindUndecided},
		{name: "owed by a failed read", before: start, prepare: unreadable, reason: HeldBehindUndecided},
		{name: "handed over once more", before: start, reason: HeldRecordUnsaved},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, _ := earlierHandover(t, row.before, nil, nil)
			held := &fakeHeld{}
			r := heldRig(t, held, &journalFiles{}, nil, seed, row.prepare)
			r.reported(held, heldCall{method: "Message", message: "dispatch-send", reason: row.reason})
			calls := r.reported(held, heldCall{method: "Session", count: 1, reason: row.reason})
			if slices.Contains(calls, heldCall{method: "Session", count: 0, reason: HeldNone}) {
				t.Fatalf("the restart reported a count of 0 beside an unsettled Send:\n%s", heldCallsString(calls))
			}
			if row.reason != HeldRecordUnsaved {
				return
			}
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, sendScript))
			r.stepEnds()
			if got := inbox.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
				t.Fatalf("the replayed Send's resubmission got %+v, want taken", got)
			}
			r.reported(held, heldCall{method: "Message", message: "dispatch-send", reason: HeldNone})
			r.reported(held, heldCall{method: "Session", count: 0, reason: HeldNone})
		})
	}
}

// heldBehindFirst starts a rig whose first frame Claude Code leaves queued at its step's end, so
// the person's Send line that follows it is held behind_undecided; Claude Code runs the first
// frame once the test releases "start" and "end". It answers the rig, the Send's client and its
// attempt.
func heldBehindFirst(t *testing.T, held *fakeHeld, script string) (*rig, *inboxClient, HeldAttempt) {
	t.Helper()
	r := heldRig(t, held, &journalFiles{}, nil, nil, nil)
	first := r.dialInbox()
	first.writeLine(marked("first", exactUUID, "script queued,init,assistant,result:none:1,gate:start,started,init,echo,gate:end,result:self:1,completed"))
	r.stepEnds()
	line, attempt := guardedSend(t, "send", "dispatch-send", 5, script)
	send := r.dialInbox()
	send.writeLine(line)
	r.reported(held, heldCall{method: "Attempt", attempt: attempt, reason: HeldBehindUndecided})
	r.reported(held, heldCall{method: "Session", count: 1, reason: HeldBehindUndecided})
	return r, send, attempt
}

// A final non-take answer retires the bridge's local hold. Only Dispatch's settlement clears the
// attempt: clearing it here could make a receipt-less plugin's card falsely say Delivered.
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
		r.release("start")
		r.release("end")
		if got := send.answer(); got != notTaken("send") {
			t.Fatalf("the Send was answered %+v, want not taken", got)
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
	for _, row := range []struct {
		name    string
		after   []JournalRecord
		prepare func(config string)
		answer  func(inbox *inboxClient)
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
			answer: func(inbox *inboxClient) { inbox.refusedAs("send", codeTranscriptUnread) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, _ := earlierHandover(t, nil, row.after, nil)
			held := &fakeHeld{}
			r := heldRig(t, held, &journalFiles{}, nil, seed, row.prepare)
			report := heldCall{method: "Message", message: "dispatch-send", reason: HeldBehindUndecided}
			r.reported(held, report)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, sendScript))
			row.answer(inbox)
			retired(r, held, report)
		})
	}
}

// Stop retires local holds without clearing attempts before Dispatch stores the withdrawal.
func TestAStopRetiresTheLocalHoldWithoutClearingTheAttempt(t *testing.T) {
	for _, row := range []struct {
		name    string
		queued  bool
		aborted bool
		want    InboxAnswer
	}{
		{name: "withdrawn from the queue", queued: true, aborted: true, want: InboxAnswer{ID: "send", Error: "withdrawn by a stop of turn turn", Code: "withdrawn"}},
		{name: "not taken by the stopped step", want: notTaken("send")},
	} {
		t.Run(row.name, func(t *testing.T) {
			held := &fakeHeld{}
			b := &bridge{cfg: Config{Held: held}, log: log.New(io.Discard, "", 0)}
			line, attempt := guardedSend(t, "send", "dispatch-send", 6, sendScript)
			answer := make(chan InboxAnswer, 1)
			d := delivery{id: "send", uuid: line["uuid"].(string), legacy: line["legacy_uuid"].(string), message: "dispatch-send", answer: answer}
			b.hold(d, HeldBehindUndecided)
			p := &turnStop{requests: []stopRequest{{id: "stop", turn: "turn", answer: make(chan InboxAnswer, 1)}}, before: 1, aborted: row.aborted}
			if row.queued {
				b.queue = []delivery{d}
			} else {
				p.taking = []delivery{d}
			}
			b.settleStop(p)
			if got := <-answer; got != row.want {
				t.Fatalf("the Send was answered %+v, want %+v", got, row.want)
			}
			want := []heldCall{
				{method: "Attempt", attempt: attempt, reason: HeldBehindUndecided},
				{method: "Session", count: 1, reason: HeldBehindUndecided},
				{method: "Session", count: 0, reason: HeldNone},
			}
			if calls := held.taken(); !slices.Equal(calls, want) {
				t.Fatalf("the reporter took:\n%s\nwant:\n%s", heldCallsString(calls), heldCallsString(want))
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
			r.reported(held, heldCall{method: "Session", count: 1, reason: HeldBehindUndecided})
			if calls := held.taken(); slices.Contains(calls, heldCall{method: "Message", message: "dispatch-send", reason: HeldNone}) {
				t.Fatalf("a restart cleared an attempt without positive take:\n%s", heldCallsString(calls))
			}
		})
	}
}
