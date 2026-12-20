package claudebridge

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The bridge logs each time its journal cannot record once, at the first failure, and once more at
// the next durable batch, with the outage's length, however many retries fail between: the lines
// that count outages no model answer went through, which the capture's lines miss.
func TestTheBridgeLogsEachJournalOutageOnceWithItsLength(t *testing.T) {
	files := &journalFiles{}
	files.holdSyncs(t)
	clock := &stopClock{}
	r := journalRig(t, files, clock, readAhead, nil, "-p", "--resume", sessionID)
	failNextSync := func() {
		files.mu.Lock()
		defer files.mu.Unlock()
		files.failSync, files.hold = errors.New("the disk cannot sync"), false
	}
	opening := heldSync(t, files, "the journal's open")
	failNextSync()
	opening.free()
	r.logged("bridge: journal outage started: ")
	inbox := r.dialInbox()
	inbox.writeLine(InboxDelivery{ID: "send", UUID: dispatchUUID, Content: sendScript})
	inbox.noAnswer()
	failNextSync()
	clock.raise(rereadDelay)
	testwait.Eventually(t, "the retried open's failure", func() bool { return strings.Count(r.log.String(), "the journal cannot be opened") >= 2 })
	clock.raise(2 * rereadDelay)
	if got := inbox.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
		t.Fatalf("the frame got %+v, want ok once the journal records again", got)
	}
	r.stepEnds()
	ended := regexp.MustCompile(`(?m)bridge: journal outage ended: duration_ms=\d+$`)
	testwait.Eventually(t, "the outage's end", func() bool { return ended.MatchString(r.log.String()) })
	text := r.log.String()
	if started, ends := strings.Count(text, "bridge: journal outage started: "), len(ended.FindAllString(text, -1)); started != 1 || ends != 1 {
		t.Fatalf("the log holds %d outage starts and %d ends across two failed opens, want one of each:\n%s", started, ends, text)
	}
}

// B, the journal cannot be written: no frame with a native UUID is handed over without a durable
// record. A marked person's Send is refused frame_unrecorded, which tells the plugin the bridge
// could not record it, and is not kept: it is never written until the plugin offers it again; a
// marked agent's frame is answered frame_unrecorded, held, answered so again on resubmission,
// handed over once the journal records again and settled on the receipts connection; an unmarked
// line stays pending, today's answer, until its frame is recorded and taken.
func TestAnUnwritableJournalKeepsFramesUntilItCanRecordThem(t *testing.T) {
	for _, row := range []struct {
		name    string
		marked  bool
		person  bool
		initial string
	}{
		{name: "marked person's Send", marked: true, person: true, initial: "refused"},
		{name: "marked agent frame", marked: true, initial: codeFrameUnrecorded},
		{name: "unmarked person's Send", person: true},
		{name: "unmarked agent frame"},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := &journalFiles{}
			files.holdSyncs(t)
			clock := &stopClock{}
			r := journalRig(t, files, clock, readAhead, nil, "-p", "--resume", sessionID)
			opening := heldSync(t, files, "the journal's open")
			files.mu.Lock()
			files.failSync = errors.New("the disk cannot sync")
			files.hold = false
			files.mu.Unlock()
			opening.free()
			r.logged("the journal cannot be opened")
			inbox := r.dialInbox()
			line := InboxDelivery{ID: "send", UUID: dispatchUUID, Content: sendScript, TakeReceipts: row.marked}
			if row.person {
				line.Message = "dispatch-send"
			}
			inbox.writeLine(line)
			switch row.initial {
			case "refused":
				var got stopWireAnswer
				inbox.readLine(&got)
				if got.ID != "send" || got.OK || got.Code != codeFrameUnrecorded || !strings.HasSuffix(got.Error, "; it was not handed over") {
					t.Fatalf("an unwritten Send got %+v, want refused %s, saying it was not handed over", got, codeFrameUnrecorded)
				}
			case codeFrameUnrecorded:
				inbox.refusedAs("send", codeFrameUnrecorded)
				// The plugin resubmits each frame it holds so whenever it reconnects.
				_ = inbox.conn.Close()
				inbox = r.dialInbox()
				inbox.writeLine(line)
				inbox.refusedAs("send", codeFrameUnrecorded)
			default:
				inbox.noAnswer()
			}
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("Claude Code read the unrecorded frame %d times", n)
			}
			clock.raise(rereadDelay)
			if row.initial == "refused" {
				inbox.noAnswer()
				if n := r.writes(dispatchUUID); n != 0 {
					t.Fatalf("Claude Code read the refused Send after recovery: %d writes", n)
				}
				return
			}
			if row.marked {
				receipts := r.dialInbox()
				receipts.writeLine(map[string]string{"kind": "receipts", "id": "receipts"})
				var got receiptLine
				receipts.readLine(&got)
				if got.Kind != JournalAckSettled || got.ID != "send" || got.UUID != dispatchUUID {
					t.Fatalf("recovered held frame got %+v, want settled", got)
				}
			} else if got := inbox.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
				t.Fatalf("the unmarked line got %+v, want ok only after recovery", got)
			}
			r.stepEnds()
			if n := r.writes(dispatchUUID); n != 1 {
				t.Fatalf("Claude Code read the recovered frame %d times, want once", n)
			}
		})
	}
}

// A frame that waits in the bridge's queue when the journal becomes unwritable gets the answer it
// gets when it comes while the journal cannot record: a marked person's Send is refused
// frame_unrecorded once, held record_unsaved and never written, also once the journal records
// again; a marked agent's frame is answered frame_unrecorded once and handed over once the journal
// records again; an unmarked line stays pending until its frame is recorded and taken, and is
// answered ok once. From that answer the session's held count reads the frame, and a person's Send
// its own hold. The frame waits behind an open of the journal tried again after a failed one, which
// fails, or has not ended within untakenReportAfter of its start, so a person reads the held line
// within the 30 s they are promised; or behind a frame ahead of it whose handover record cannot be
// made durable while the journal is open. A bridge that answers only the frames that come once the
// journal is unwritable leaves such a frame unanswered, unreported and uncounted for as long as the
// outage lasts, and one that keeps the journal unwritable once an open that outlasted its bound
// succeeds never hands the kept frame over.
func TestAnUnwritableJournalAnswersTheFramesQueuedBeforeIt(t *testing.T) {
	const (
		failedOpen   = "a retried open fails"
		hungOpen     = "a retried open outlasts its bound"
		failedAppend = "an append fails with the journal open"
	)
	kinds := []struct {
		name           string
		marked, person bool
	}{
		{name: "marked person's Send", marked: true, person: true},
		{name: "marked agent frame", marked: true},
		{name: "unmarked person's Send", person: true},
		{name: "unmarked agent frame"},
	}
	for _, way := range []string{failedOpen, hungOpen, failedAppend} {
		t.Run(way, func(t *testing.T) {
			for _, kind := range kinds {
				t.Run(kind.name, func(t *testing.T) {
					held, files, clock := &fakeHeld{}, &journalFiles{}, &stopClock{}
					files.holdSyncs(t)
					r := heldRig(t, held, files, clock, nil, nil)
					stopped := errors.New("the store stopped")
					completed := func() int {
						files.mu.Lock()
						defer files.mu.Unlock()
						return files.completed
					}
					// heldCount is the frame, and the frame ahead of it, which is held unrecorded too.
					heldCount := 1
					var blocked journalHeld
					if way == failedAppend {
						heldCount = 2
						journalStarts(t, files)
						ahead := r.dialInbox()
						ahead.writeLine(InboxDelivery{ID: "ahead", UUID: otherUUID, Content: sendScript})
						blocked = heldSyncOf(t, r, files, JournalHandover, otherUUID)
					} else {
						opening := heldSync(t, files, "the journal's open")
						files.mu.Lock()
						files.failSync = stopped
						files.mu.Unlock()
						opening.free()
						r.logged("the journal cannot be opened")
						clock.raise(rereadDelay)
						blocked = heldSync(t, files, "the sync of the open tried again")
					}
					inbox := r.dialInbox()
					line := InboxDelivery{ID: "send", UUID: dispatchUUID, Content: sendScript, TakeReceipts: kind.marked}
					if kind.person {
						line.Message = "dispatch-send"
					}
					inbox.writeLine(line)
					r.logged("Envoy delivery send waits")
					inbox.noAnswer()

					if way == hungOpen {
						clock.raise(rereadDelay + untakenReportAfter)
					} else {
						files.failSyncs(stopped)
						blocked.free()
					}
					// Each answer and report is due now: on the failed sync, or at the open's bound,
					// which the clock has passed.
					switch {
					case kind.marked && kind.person:
						got, answered := inbox.answerWithin(5 * time.Second)
						if !answered || got.ID != "send" || got.OK || got.Code != codeFrameUnrecorded || !strings.HasSuffix(got.Error, "; it was not handed over") {
							t.Fatalf("the queued Send got %+v (answered %t), want refused %s, saying it was not handed over", got, answered, codeFrameUnrecorded)
						}
					case kind.marked:
						inbox.refusedWithin("send", codeFrameUnrecorded)
					}
					if kind.person {
						r.reportedWithin(held, heldCall{method: "Message", message: "dispatch-send", reason: HeldRecordUnsaved})
					}
					r.reportedWithin(held, heldCall{method: "Session", count: heldCount, reason: HeldRecordUnsaved})
					inbox.noAnswer()

					switch way {
					case failedOpen:
						clock.raise(2 * rereadDelay)
						r.waitFor("the next open's failure", func() bool { return strings.Count(r.log.String(), "the journal cannot be opened") >= 3 })
					case failedAppend:
						clock.raise(rereadDelay)
						r.waitFor("the next append's failure", func() bool { return strings.Count(r.log.String(), "the journal cannot record") >= 2 })
					}
					inbox.noAnswer()
					if n := r.writes(dispatchUUID); n != 0 {
						t.Fatalf("Claude Code read the unrecorded frame %d times", n)
					}

					synced := completed()
					switch way {
					case failedOpen:
						files.failSyncs(nil)
						clock.raise(3 * rereadDelay)
					case hungOpen:
						freeHeldSyncs(files)
					case failedAppend:
						files.failSyncs(nil)
						clock.raise(2 * rereadDelay)
					}
					r.waitFor("the journal to record again", func() bool { return completed() > synced })
					switch {
					case kind.marked && kind.person:
						if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(dispatchUUID) != 0 }) {
							t.Fatalf("Claude Code read the refused Send once the journal recorded again:\n%s", r.recorded())
						}
					case kind.marked:
						receipts := r.dialInbox()
						receipts.writeLine(map[string]string{"kind": "receipts", "id": "receipts"})
						var got receiptLine
						receipts.readLine(&got)
						if got.Kind != JournalAckSettled || got.ID != "send" || got.UUID != dispatchUUID {
							t.Fatalf("the kept frame got %+v, want settled once the journal records again", got)
						}
					default:
						if got := inbox.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
							t.Fatalf("the unmarked line got %+v, want ok once the journal records again", got)
						}
					}
					inbox.noAnswer()
					if want := map[bool]int{true: 0, false: 1}[kind.marked && kind.person]; r.writes(dispatchUUID) != want {
						t.Fatalf("Claude Code read the frame %d times, want %d:\n%s", r.writes(dispatchUUID), want, r.recorded())
					}
				})
			}
		})
	}
}

// The journal cannot be opened at the first start after a bridge that kept no journal, which left
// row R in the transcript. A person's Send arrives while it is shut: it is refused frame_unrecorded,
// and the read of the transcript it starts loads no restored rows, since no journal is open. An
// open tried again succeeds, and the plugin offers the Send again. A read that loads the restored
// rows comes first, tried again where it fails, and the journal records them and how far that read
// went before any handover. The journal held no record of a read before this start, so the
// first-start rule applies: a Send of R's words is answered transcript_unread and never written,
// and a Send of other words is handed over once. A bridge that hands the Send over on the first
// read's snapshot records no read at this start and matches no row by its words, and one that
// tries a failed read that loads them again only for a frame waiting when it failed never hands
// the Send over.
func TestAJournalOpenedLateLoadsTheRestoredRowsBeforeAnyHandover(t *testing.T) {
	const restoredWords = "Upgrade row case J: the row a bridge that kept no journal wrote."
	const row = "3f4a5b6c-7d8e-4f9a-8b1c-2d3e4f5a6b7c"
	for _, c := range []struct {
		name               string
		matches, failsOnce bool
	}{
		{name: "a Send of other words"},
		{name: "a Send of the row's words", matches: true},
		{name: "a Send of other words after a failed read of the restored rows", failsOnce: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			issued := time.Now()
			files := &journalFiles{}
			files.holdSyncs(t)
			clock := &stopClock{}
			r := restartRig(t, files, clock, readAhead, nil, func(config string) {
				writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"),
					mintedRow(t, row, "", issued.Add(time.Second), textBlock(restoredWords)))
			}, "-p", "--resume", sessionID)
			opening := heldSync(t, files, "the journal's open")
			files.mu.Lock()
			files.failSync = errors.New("the disk cannot sync")
			files.mu.Unlock()
			opening.free()
			r.logged("the journal cannot be opened")
			words := "say the Send ran"
			if c.matches {
				words = restoredWords
			}
			send := upgradeSend(t, countX1Message, words, issued)
			uuid := send["uuid"].(string)
			refused := r.dialInbox()
			refused.writeLine(send)
			refused.refusedAs(send["id"].(string), codeFrameUnrecorded)
			loggedWithin(t, r, "bytes of the native transcript in")
			unreadable := filepath.Join(filepath.Dir(r.record), "projects", unreadableProject, sessionID+".jsonl")
			if c.failsOnce {
				if err := os.MkdirAll(unreadable, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			clock.raise(rereadDelay)
			heldSync(t, files, "the sync of the open tried again")
			freeHeldSyncs(files)
			if c.failsOnce {
				loggedWithin(t, r, "the read of the native transcript failed")
				if err := os.Remove(unreadable); err != nil {
					t.Fatal(err)
				}
				clock.raise(2 * rereadDelay)
			}
			if c.matches {
				r.cannotTellByWords(send, row)
				if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(uuid) != 0 }) {
					t.Fatalf("Claude Code read a Send whose words a restored row holds:\n%s", r.recorded())
				}
				return
			}
			handedOverOnce(t, r, send)
			records := r.journal()
			read := slices.IndexFunc(records, func(record JournalRecord) bool { return record.Kind == JournalTranscriptRead })
			handover := slices.IndexFunc(records, func(record JournalRecord) bool { return record.Kind == JournalHandover && record.UUID == uuid })
			restored := slices.ContainsFunc(records, func(record JournalRecord) bool {
				return record.Kind == JournalRestoredRows && slices.Contains(record.Rows, row)
			})
			if read < 0 || handover < read || !restored {
				t.Fatalf("the journal holds %v, want the restored rows naming %s and the read's record before the Send's handover", journalKinds(records), row)
			}
		})
	}
}

// A take the journal cannot record yet answers a marked line take_unrecorded, which claims no
// write, and owes it a settled line after its owed mark; an unmarked line stays pending until the
// take is durable.
func TestAnUnrecordedTakeStaysPendingOrOwesASettledReceipt(t *testing.T) {
	for _, marked := range []bool{true, false} {
		t.Run(map[bool]string{true: "marked", false: "unmarked"}[marked], func(t *testing.T) {
			files := &journalFiles{}
			files.holdSyncs(t)
			clock := &stopClock{}
			r := journalRig(t, files, clock, readAhead, nil, "-p", "--resume", sessionID)
			journalStarts(t, files)
			inbox := r.dialInbox()
			inbox.writeLine(InboxDelivery{ID: "send", UUID: dispatchUUID, Content: sendScript, TakeReceipts: marked})
			heldSync(t, files, "the handover's sync").free()
			take := heldSync(t, files, "the take's sync")
			files.mu.Lock()
			files.failSync = errors.New("the take's sync failed")
			files.hold = false
			files.mu.Unlock()
			take.free()
			if marked {
				inbox.refusedAs("send", codeTakeUnrecorded)
			} else {
				inbox.noAnswer()
			}
			clock.raise(rereadDelay)
			if marked {
				receipts := r.dialInbox()
				receipts.writeLine(map[string]string{"kind": "receipts", "id": "receipts"})
				var got receiptLine
				receipts.readLine(&got)
				if got != (receiptLine{Kind: JournalAckSettled, ID: "send", UUID: dispatchUUID}) {
					t.Fatalf("receipt = %+v, want settled", got)
				}
				if r.journalHolds(JournalOwed, dispatchUUID) == nil {
					t.Fatal("the settled line preceded its owed record")
				}
			} else if got := inbox.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
				t.Fatalf("unmarked answer = %+v, want ok once durable", got)
			}
			if n := r.writes(dispatchUUID); n != 1 {
				t.Fatalf("the bridge handed the taken frame over %d times", n)
			}
		})
	}
}

// A frame whose handover record waits behind a batch in flight when that batch fails is answered
// as a frame that comes while the journal cannot record is (holdUnrecorded): a marked agent's
// message is refused frame_unrecorded at once, and not handed over while no record can be written.
// The batch here is the sealed record of the turn before, which the turn's end does not wait for,
// and which the journal keeps trying. A bridge that tells only the failed batch's records leaves
// the handover queued behind that record, which goes first at every retry, so the frame waits with
// no answer for as long as the journal cannot record.
func TestAFrameQueuedBehindABatchThatFailsIsAnsweredUnrecorded(t *testing.T) {
	files := &journalFiles{}
	files.holdSyncs(t)
	clock := &stopClock{}
	r := journalRig(t, files, clock, readAhead, nil, "-p", "--resume", sessionID)
	journalStarts(t, files)
	first := r.dialInbox()
	first.writeLine(InboxDelivery{ID: "first", UUID: dispatchUUID, Content: sendScript})
	sealed := heldSyncWith(t, files, "the sync of the first turn's sealed record", func() bool {
		return slices.ContainsFunc(r.journal(), func(record JournalRecord) bool { return record.Kind == JournalSealed })
	})
	first.deliveryAnswer("first", "", "")
	r.stepEnds()
	const secondUUID = "a2222222-2222-4222-8222-222222222222"
	second := r.dialInbox()
	second.writeLine(InboxDelivery{ID: "second", UUID: secondUUID, Content: sendScript, TakeReceipts: true})
	r.logged("Envoy delivery second starts a turn")
	files.failSyncs(errors.New("the disk cannot sync"))
	sealed.free()
	r.logged("the journal cannot record")
	clock.raise(rereadDelay)
	if got, answered := second.answerWithin(10 * time.Second); !answered || got.ID != "second" || got.Code != codeFrameUnrecorded {
		t.Fatalf("the frame queued behind the failed batch got %+v (answered %t), want %s; the bridge logged:\n%s", got, answered, codeFrameUnrecorded, r.log)
	}
	if n := r.writes(secondUUID); n != 0 {
		t.Fatalf("the bridge handed over %d times a frame no record holds:\n%s", n, r.recorded())
	}
}

// A batch in flight fails, with a record the journal keeps trying queued behind it and then a
// person's Send's handover record; behind that Send waits a line of a frame Claude Code ran. The
// Send is refused frame_unrecorded, which ends the turn begun for it, and the line, which Claude
// Code may still run, is held undecided: its undecided mark is recorded while the queue is told.
// Once the journal records again, each record is written once and none is lost: the failed
// batch's, the queued one's and the mark. The Send's handover record never reached the journal's
// file, so it is not filed, and a Stop withdraws the Send at once, waiting for no durable
// withdrawal. The batch fails as the store leaves it unconfirmed, its records in the file, or as
// one not written. A bridge that puts back the queue it read before telling it loses the mark, or
// writes the refused Send's handover and the queued record in the batch the mark starts, and the
// queued record again at the retry; one that tells the queue the batch's unconfirmed error files
// the Send, so its Stop waits for a withdrawal no restart needs.
func TestRecordsTheNoticeOfAFailedBatchMakesAreWrittenOnceAndItsQueuedHandoverIsNotFiled(t *testing.T) {
	const (
		flightUUID = "66666666-6666-4666-8666-666666666661"
		queuedUUID = "66666666-6666-4666-8666-666666666662"
	)
	for _, row := range []struct {
		name        string
		unconfirmed bool
	}{
		{name: "the store leaves the batch unconfirmed", unconfirmed: true},
		{name: "the batch is not written"},
	} {
		t.Run(row.name, func(t *testing.T) {
			files, sink := &journalFiles{}, &journalStore{}
			j, err := OpenJournal(context.Background(), JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink, openFile: files.open})
			if err != nil {
				t.Fatal(err)
			}
			stop := make(chan struct{})
			t.Cleanup(func() {
				freeHeldSyncs(files)
				close(stop)
				_ = j.Close()
			})
			logged := &lockedBuffer{}
			b := &bridge{cfg: nativeFixture(t, ""), log: log.New(logged, "", 0), offered: map[string]struct{}{},
				claimed: map[string]struct{}{}, claudeVersion: fakeClaudeVersion}
			b.cfg.Clock = &stopClock{}
			b.toClaude, b.toShim = &output{writing: true}, &output{writing: true}
			b.frames = shimwire.NewWriter(&b.encoded)
			b.journal, b.journalDone, b.stop, b.recovered, b.restoredLoaded = j, make(chan error), stop, true, true
			settle := func() {
				for b.journalFlight != nil {
					settleJournal(t, b)
				}
			}
			ranAnswer := make(chan InboxAnswer, 1)
			ran := delivery{id: "ran", uuid: otherUUID, content: "words", answer: ranAnswer}
			deliverReconciled(t, b, ran)
			settle()
			identityStart(b, otherUUID)
			identityEcho(b, otherUUID)
			settle()
			identityAnswer(t, ranAnswer, true)
			identityOwnResult(b, otherUUID)
			identityRow(b, otherUUID, "completed")
			settle()

			files.holdSyncs(t)
			b.record(&journalOp{records: []JournalRecord{{Kind: JournalAck, ID: "flight", UUID: flightUUID, Of: JournalAckSettled}}, durable: func() {}, unwritable: keepTrying})
			heldSync(t, files, "the sync of the batch in flight")
			b.record(&journalOp{records: []JournalRecord{{Kind: JournalAck, ID: "queued", UUID: queuedUUID, Of: JournalAckSettled}}, durable: func() {}, unwritable: keepTrying})
			sendAnswer := make(chan InboxAnswer, 1)
			b.deliver(delivery{id: "send", uuid: dispatchUUID, content: "send words", message: "message-send", receipts: true, answer: sendAnswer})
			if b.reading != nil {
				b.reconciled(<-b.reading)
			}
			if b.recordingUUID != dispatchUUID {
				t.Fatalf("the Send's handover record is not queued behind the batch in flight; the bridge logged:\n%s", logged)
			}
			ran.answer = make(chan InboxAnswer, 1)
			b.queue = append(b.queue, ran)

			failure := errors.New("the disk cannot sync")
			if row.unconfirmed {
				failure = errors.New("the store is down")
				sink.refuse(failure)
			} else {
				files.failSyncs(failure)
			}
			freeHeldSyncs(files)
			settleJournal(t, b)
			select {
			case got := <-sendAnswer:
				if got.Code != codeFrameUnrecorded {
					t.Fatalf("the Send queued behind the failed batch got %+v, want %s", got, codeFrameUnrecorded)
				}
			default:
				t.Fatalf("the Send queued behind the failed batch has no answer; the bridge logged:\n%s", logged)
			}
			if !slices.ContainsFunc(b.undecided, func(d delivery) bool { return d.uuid == otherUUID }) {
				t.Fatalf("the line of the frame Claude Code ran is not held undecided: undecided %+v, queue %+v", b.undecided, b.queue)
			}
			stopAnswer := make(chan InboxAnswer, 1)
			b.settleStop(&turnStop{id: "stop", requests: []stopRequest{{id: "stop", turn: "turn", answer: stopAnswer}}, before: b.arrivals, aborted: true})
			select {
			case got := <-stopAnswer:
				if got.Withdrawn == nil || !slices.Contains(*got.Withdrawn, "message-send") {
					t.Errorf("the stop answered %+v, want it to withdraw message-send", got)
				}
			default:
				t.Errorf("the stop waits for a durable withdrawal of the Send refused unrecorded, whose record never reached the journal's file; the bridge logged:\n%s", logged)
			}

			sink.refuse(nil)
			files.failSyncs(nil)
			for i := 0; b.journalFlight != nil || b.journalRetry != nil; i++ {
				if i == 20 {
					t.Fatalf("the journal does not settle once it records again; the bridge logged:\n%s", logged)
				}
				if b.journalFlight != nil {
					settleJournal(t, b)
				} else {
					b.retryJournal(context.Background())
				}
			}
			for _, want := range []struct {
				what string
				kind JournalKind
				uuid string
				n    int
			}{
				{"the failed batch's record", JournalAck, flightUUID, 1},
				{"the record queued behind it", JournalAck, queuedUUID, 1},
				{"the undecided mark recorded while the queue was told", JournalUndecided, otherUUID, 1},
				{"the handover of the Send refused unrecorded", JournalHandover, dispatchUUID, 0},
			} {
				n := 0
				for _, r := range j.Records() {
					if r.Kind == want.kind && r.UUID == want.uuid {
						n++
					}
				}
				if n != want.n {
					t.Errorf("the journal holds %s %d times, want %d", want.what, n, want.n)
				}
			}
		})
	}
}

// An op's unwritable may record (endTurnWithout, holdUndecided), also while the ops queued for an
// open of the journal are told that it failed, or that it has not ended within untakenReportAfter
// of its start: the op tried again goes back to the queue ahead of that record, and once an open
// succeeds each is written once, in that order. The queued op is the test's own, whose unwritable
// records a record the journal keeps trying. A bridge that puts back the queue it read before
// telling it loses that record.
func TestRecordsTheNoticeOfAnOpenThatEndsUnopenedMakesAreWrittenOnce(t *testing.T) {
	const (
		queuedUUID = "66666666-6666-4666-8666-666666666663"
		toldUUID   = "66666666-6666-4666-8666-666666666664"
	)
	for _, outlasts := range []bool{false, true} {
		t.Run(map[bool]string{false: "the open fails", true: "the open outlasts its bound"}[outlasts], func(t *testing.T) {
			files, logged := &journalFiles{}, &lockedBuffer{}
			b := &bridge{cfg: nativeFixture(t, ""), log: log.New(logged, "", 0), offered: map[string]struct{}{},
				claimed: map[string]struct{}{}, claudeVersion: fakeClaudeVersion}
			b.cfg.Clock, b.cfg.journalFile = &stopClock{}, files.open
			b.toClaude, b.toShim = &output{writing: true}, &output{writing: true}
			b.frames = shimwire.NewWriter(&b.encoded)
			stop := make(chan struct{})
			b.journalDone, b.stop, b.recovered, b.restoredLoaded = make(chan error), stop, true, true
			t.Cleanup(func() {
				close(stop)
				if b.journal != nil {
					_ = b.journal.Close()
				}
			})
			ack := func(id, uuid string) []JournalRecord {
				return []JournalRecord{{Kind: JournalAck, ID: id, UUID: uuid, Of: JournalAckSettled}}
			}
			if !outlasts {
				files.failSyncs(errors.New("the disk cannot sync"))
			}
			b.openJournal(context.Background())
			b.record(&journalOp{records: ack("queued", queuedUUID), durable: func() {}, unwritable: func(error) bool {
				b.record(&journalOp{records: ack("told", toldUUID), durable: func() {}, unwritable: keepTrying})
				return true
			}})
			if outlasts {
				b.openOutlasted()
			} else {
				b.journalOpenEnded(testwait.Receive(t, "the end of the open that fails", b.journalOpening))
				files.failSyncs(nil)
				b.retryJournal(context.Background())
			}
			b.journalOpenEnded(testwait.Receive(t, "the end of the open that succeeds", b.journalOpening))
			if b.journal == nil {
				t.Fatalf("the open did not succeed; the bridge logged:\n%s", logged)
			}
			for b.journalFlight != nil {
				settleJournal(t, b)
			}
			var acks []string
			for _, r := range b.journal.Records() {
				if r.Kind == JournalAck {
					acks = append(acks, r.ID)
				}
			}
			if !slices.Equal(acks, []string{"queued", "told"}) {
				t.Fatalf("the journal holds the acks %q, want the queued op's and then the one its unwritable recorded, each once; the bridge logged:\n%s", acks, logged)
			}
		})
	}
}
