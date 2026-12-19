package claudebridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
)

// Refusing an earlier batch could leave the ack queued behind a fake-clock retry rather than
// written locally, so only the ack's own append starts this store's outage.
type unconfirmedSettledAckStore struct {
	journalStore
	refuseAck bool
}

func (s *unconfirmedSettledAckStore) Append(ctx context.Context, data []byte) error {
	entries, err := parseJournal(data)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.refuseAck {
		for _, entry := range entries {
			r := entry.record
			if r.Kind == JournalAck && r.ID == "send" && r.UUID == dispatchUUID && r.Of == JournalAckSettled {
				s.failure = errors.New("the store cannot confirm the ack")
				break
			}
		}
	}
	s.mu.Unlock()
	return s.journalStore.Append(ctx, data)
}

func ackedSend(t *testing.T) []JournalRecord {
	t.Helper()
	seed, _ := earlierHandover(t, []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}}, []JournalRecord{
		{Kind: JournalTake, ID: "send", UUID: dispatchUUID, Evidence: JournalEvidenceRow, RowFound: true},
		{Kind: JournalOwed, ID: "send", UUID: dispatchUUID, DispatchMessageID: "dispatch-send", ReceiptRequired: true},
		{Kind: JournalAck, ID: "send", UUID: dispatchUUID, Of: JournalAckSettled},
	}, nil)
	return seed
}

func TestADurableSettledAckAnswersARedeliveryWithoutAnotherReceipt(t *testing.T) {
	for _, path := range []string{"restart", "legacy UUID", "row_seen"} {
		t.Run(path, func(t *testing.T) {
			loss := &powerLoss{hold: make(chan struct{})}
			release := sync.OnceFunc(func() { close(loss.hold) })
			seed := ackedSend(t)
			r := startRigWith(t, readAhead, nil, func(cfg *Config) {
				cfg.syncTranscript = loss.sync
				seedJournal(t, *cfg, seed)
				writeRestored(t, filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl"), nativeRow(dispatchUUID))
			}, "-p", "--resume", sessionID)
			t.Cleanup(release)
			line := marked("send", dispatchUUID, sendScript)
			switch path {
			case "legacy UUID":
				line["legacy_uuid"] = "33333333-3333-4333-8333-333333333330"
			case "row_seen":
				line = seenLine("")
			}
			inbox := r.dialInbox()
			inbox.writeLine(line)
			r.takenAlone(inbox, "send")
			r.quiet()
			r.receiptsReading("after the durable ack").noAnswer()
			var ack uint64
			for _, record := range r.journal() {
				if record.ID != "send" || record.UUID != dispatchUUID {
					continue
				}
				if record.Kind == JournalAck && record.Of == JournalAckSettled {
					ack = record.Seq
				}
				if ack != 0 && record.Seq > ack && (record.Kind == JournalTake || record.Kind == JournalOwed) {
					t.Fatalf("the redelivery added %+v after settled ack %d", record, ack)
				}
			}
			if ack == 0 || r.writes(dispatchUUID) != 0 {
				t.Fatalf("ack=%d writes=%d, want a saved ack and no handover; journal=%+v", ack, r.writes(dispatchUUID), r.journal())
			}
		})
	}
}

func TestAnUnconfirmedSettledAckStillOwesARedeliveryItsReceipt(t *testing.T) {
	files, sink, clock := &journalFiles{}, &unconfirmedSettledAckStore{refuseAck: true}, &stopClock{}
	r := startRigWith(t, readAhead, clock, func(cfg *Config) {
		cfg.journalFile, cfg.JournalSink = files.open, sink
	}, "-p", "--resume", sessionID)
	recordsAgain := func() {
		sink.mu.Lock()
		sink.refuseAck = false
		sink.mu.Unlock()
		storeRecordsAgain(files, &sink.journalStore, clock)
	}
	t.Cleanup(recordsAgain)
	inbox := r.dialInbox()
	line := marked("send", dispatchUUID, sendScript)
	inbox.writeLine(line)
	r.stepEnds()
	if got := inbox.answer(); got.ID != "send" || (!got.OK && got.Code != codeTakeUnrecorded) {
		t.Fatalf("initial answer = %+v, want taken or take_unrecorded", got)
	}
	receipts := r.receiptsReading("before the unconfirmed ack")
	receipts.receipt(JournalAckSettled, "send", dispatchUUID, 0)
	receipts.writeLine(map[string]string{"kind": "ack", "id": "send", "uuid": dispatchUUID, "of": JournalAckSettled})
	r.logged("the ack of send's settled line waits for the journal")
	ack := r.journalHolds(JournalAck, dispatchUUID)
	if ack == nil || ack.ID != "send" || ack.Of != JournalAckSettled {
		t.Fatalf("the refused ack was not written locally: %+v", ack)
	}
	for _, record := range sink.stored(t) {
		if record.Kind == JournalAck && record.ID == "send" && record.UUID == dispatchUUID && record.Of == JournalAckSettled {
			t.Fatalf("the store confirmed the ack before the resend: %+v", record)
		}
	}
	inbox.writeLine(line)
	if got := inbox.answer(); got.ID != "send" || got.OK || got.Code != codeTakeUnrecorded {
		t.Fatalf("redelivery with an unconfirmed ack = %+v, want take_unrecorded, not a take from an ack the store lacks", got)
	}
	recordsAgain()
	r.logged("the settled line of Envoy delivery send is acknowledged")
	r.waitFor("the redelivery's owed mark after the ack", func() bool {
		var ack uint64
		for _, record := range r.journal() {
			if record.ID == "send" && record.UUID == dispatchUUID {
				if record.Kind == JournalAck && record.Of == JournalAckSettled {
					ack = record.Seq
				}
				if ack != 0 && record.Seq > ack && record.Kind == JournalOwed {
					return true
				}
			}
		}
		return false
	})
	r.acknowledgedOnce(JournalAckSettled, "send")
	r.receiptsReading("after the redelivery's ack").noAnswer()
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("redelivery handed the frame over %d times, want once", n)
	}
}

func TestANewHandoverOrAttemptOwesItsOwnSettledLine(t *testing.T) {
	for _, next := range []string{"handover", "attempt"} {
		t.Run(next, func(t *testing.T) {
			seed := ackedSend(t)
			id, uuid := "send", dispatchUUID
			if next == "handover" {
				seed = append(seed, seed[1], JournalRecord{Kind: JournalTake, ID: id, UUID: uuid, Evidence: JournalEvidenceRow, RowFound: true})
			} else {
				id, uuid = "next", "44444444-4444-4444-8444-444444444444"
			}
			r := restartRig(t, &journalFiles{}, nil, readAhead, seed, func(config string) {
				writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), nativeRow(uuid))
			}, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(marked(id, uuid, sendScript))
			r.takenOnceSynced(inbox, id)
			r.quiet()
			r.receiptsReading("after the new take's ack").noAnswer()
			if r.writes(uuid) != 0 {
				t.Fatalf("the restored row was handed over again: %s", r.recorded())
			}
		})
	}
}

func TestOnlyAConfirmedAckAfterTheNewestHandoverRetiresASettledLine(t *testing.T) {
	t.Parallel()
	sink := &journalStore{}
	j := journalOpen(t, JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink})
	seed := ackedSend(t)
	journalAppend(t, j, seed[:len(seed)-1]...)
	sink.refuse(errors.New("ack not confirmed"))
	if err := j.Append(seed[len(seed)-1]); !errors.Is(err, ErrJournalUnconfirmed) {
		t.Fatalf("append ack = %v, want unconfirmed", err)
	}
	a := JournalAttempt{ID: "send", UUID: dispatchUUID}
	if j.settledAcked(a) || len(j.Receipts()) != 1 {
		t.Fatalf("an unconfirmed ack retired the line: %+v", j.Receipts())
	}
	sink.refuse(nil)
	restored := journalOpen(t, JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink})
	if restored.settledAcked(a) || len(restored.Receipts()) != 1 {
		t.Fatalf("a restart from the store retired a line whose ack was unconfirmed: %+v", restored.Receipts())
	}
	if err := j.Flush(); err != nil {
		t.Fatal(err)
	}
	if !j.settledAcked(a) || len(j.Receipts()) != 0 {
		t.Fatalf("a durable ack left the line owed: %+v", j.Receipts())
	}
	sink.refuse(errors.New("new handover not confirmed"))
	if err := j.Append(seed[1]); !errors.Is(err, ErrJournalUnconfirmed) {
		t.Fatalf("append new handover = %v, want unconfirmed", err)
	}
	if j.settledAcked(a) {
		t.Fatal("a previous handover's ack retired the newest handover's line")
	}
	sink.refuse(nil)
	if err := j.Flush(); err != nil {
		t.Fatal(err)
	}
}

// A redelivery of a Send whose settled line its client acknowledged, after a rewrite of the journal
// dropped the Send's handover, take, owed mark and ack record, is answered taken from the ack the
// rewrite kept in its read record, with no new take, owed mark or settled line: Envoy may bring the
// frame again long after the rewrite, and a second settled line would settle the Send twice. A
// rewrite that drops the ack with the rest of its attempt leaves the redelivery a second settled line.
func TestARedeliveryAfterARewriteGetsNoSecondSettledLine(t *testing.T) {
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile, cfg.rewriteEvery = (&journalFiles{}).open, 1
	}, "-p", "--resume", sessionID)
	line := marked("send", dispatchUUID, sendScript)
	inbox := r.dialInbox()
	inbox.writeLine(line)
	r.stepEnds()
	r.takenOnceSynced(inbox, "send")
	later := r.dialInbox()
	later.writeLine(marked("later", otherUUID, sendScript))
	r.stepEnds()
	r.takenOnceSynced(later, "later")
	r.waitFor("a rewrite to drop the Send's handover, take and ack record, keeping the ack in its read record", func() bool {
		folded := slices.ContainsFunc(r.journal(), func(record JournalRecord) bool {
			return record.Kind == JournalTranscriptRead && slices.ContainsFunc(record.Acked, func(e JournalAcked) bool { return e.UUID == dispatchUUID })
		})
		return folded && r.journalHolds(JournalHandover, dispatchUUID) == nil && r.journalHolds(JournalTake, dispatchUUID) == nil &&
			r.journalHolds(JournalAck, dispatchUUID) == nil
	})
	again := r.dialInbox()
	again.writeLine(line)
	r.takenAlone(again, "send")
	r.quiet()
	r.receiptsReading("after the redelivery").noAnswer()
	for _, kind := range []JournalKind{JournalTake, JournalOwed} {
		if records := r.journalAll(kind, dispatchUUID); len(records) != 0 {
			t.Fatalf("the redelivery added %+v after the rewrite; the bridge logged:\n%s", records, r.log)
		}
	}
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("the Send was written %d times, want once:\n%s", n, r.recorded())
	}
}

// At a later start, a redelivery of a Send whose settled ack a rewrite kept in its read record, all
// the journal holds of its attempt, is answered taken from that ack with no owed mark or settled
// line, though no sync covers its row: it records one new take on the row the restart's read finds,
// and is never handed over.
func TestARedeliveryAtALaterStartIsAnsweredFromTheAckARewriteKeptInItsReadRecord(t *testing.T) {
	loss := &powerLoss{hold: make(chan struct{})}
	release := sync.OnceFunc(func() { close(loss.hold) })
	seed := []JournalRecord{
		{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion},
		{Kind: JournalTranscriptRead, Acked: []JournalAcked{{ID: "send", UUID: dispatchUUID, At: time.Now().UTC()}}},
	}
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.syncTranscript = loss.sync
		seedJournal(t, *cfg, seed)
		writeRestored(t, filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl"), nativeRow(dispatchUUID))
	}, "-p", "--resume", sessionID)
	t.Cleanup(release)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, sendScript))
	r.takenAlone(inbox, "send")
	r.quiet()
	r.receiptsReading("after the redelivery").noAnswer()
	if owed, takes := r.journalAll(JournalOwed, dispatchUUID), r.journalAll(JournalTake, dispatchUUID); len(owed) != 0 || len(takes) != 1 || r.writes(dispatchUUID) != 0 {
		t.Fatalf("owed=%+v takes=%+v writes=%d, want one take, no owed mark and no handover; the bridge logged:\n%s", owed, takes, r.writes(dispatchUUID), r.log)
	}
}

// A rewrite keeps the settled ack of an attempt it otherwise drops while Envoy may still bring
// that attempt's frame again, also where no read holds the attempt's row, as at a later start;
// once Envoy can bring the frame no more, the ack goes too, also where it is all the journal holds
// of its attempt and no read holds the row. Every record of an attempt the rewrite keeps stays, its
// ack among them, however old.
func TestARewriteKeepsASettledAckWhileEnvoyMayBringItsFrameAgain(t *testing.T) {
	t.Parallel()
	path := claudelaunch.JournalPath(t.TempDir(), "session")
	now, past := time.Now().UTC(), time.Now().Add(-deliveryDuplicateWindow-keptRoleWindowMax-time.Minute).UTC()
	settled := func(id string, at time.Time) []JournalRecord {
		take := journalRow(JournalTake, id)
		take.Evidence = JournalEvidenceRow
		ack := journalRow(JournalAck, id)
		ack.Of = JournalAckSettled
		frame := journalFrame(id)
		frame.At, take.At, ack.At = at, at, at
		return []JournalRecord{frame, take, ack}
	}
	lone := journalRow(JournalAck, "lone")
	lone.Of, lone.At = JournalAckSettled, past
	var data []byte
	for i, record := range slices.Concat(settled("live", now), settled("past", past), settled("open", past), []JournalRecord{lone}) {
		record.Seq = uint64(i + 1)
		line, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		data = append(append(data, line...), '\n')
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	j := journalOpen(t, JournalOptions{Path: path})
	kinds := func() map[string][]JournalKind {
		kept := make(map[string][]JournalKind)
		for _, r := range journalRead(t, path) {
			if r.ID != "" {
				kept[r.ID] = append(kept[r.ID], r.Kind)
			}
		}
		return kept
	}
	want := map[string][]JournalKind{"live": {JournalAck}, "open": {JournalHandover, JournalTake, JournalAck}}
	for _, rewrite := range []struct {
		name  string
		holds JournalHolds
	}{
		{name: "a rewrite whose read holds the rows of live and past", holds: func(a JournalAttempt) (bool, error) { return a.ID == "live" || a.ID == "past", nil }},
		{name: "a rewrite whose read holds no row", holds: func(JournalAttempt) (bool, error) { return false, nil }},
	} {
		if err := j.Rewrite(rewrite.holds); err != nil {
			t.Fatal(err)
		}
		if got := kinds(); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s kept %v, want %v", rewrite.name, got, want)
		}
		if !j.settledAcked(JournalAttempt{ID: "live", UUID: "attempt-live"}) {
			t.Fatalf("after %s the kept ack does not answer settledAcked", rewrite.name)
		}
	}
}

// After a read of the transcript, a rewrite keeps the settled ack of each attempt it otherwise
// drops in the read record it keeps, not in a record of its own, so after any number of settled
// takes the journal holds that read record alone. Each such ack still answers a redelivery
// (settledAcked) after the next rewrite and at a later start, until a later handover of its attempt;
// one Envoy can no longer bring again goes. A rewrite that keeps each such ack as a record leaves
// one record more for each settled take.
func TestARewriteAfterAReadKeepsNoRecordOfEachSettledTake(t *testing.T) {
	t.Parallel()
	gone := JournalAttempt{ID: "gone", UUID: "attempt-gone"}
	past := time.Now().Add(-deliveryDuplicateWindow - keptRoleWindowMax - time.Minute).UTC()
	for _, takes := range []int{1, 40} {
		path := claudelaunch.JournalPath(t.TempDir(), "session")
		j := journalOpen(t, JournalOptions{Path: path})
		journalAppend(t, j, JournalRecord{Kind: JournalTranscriptRead, Rows: []string{"row"}, Acked: []JournalAcked{{ID: gone.ID, UUID: gone.UUID, At: past}}})
		var settled []JournalAttempt
		for i := range takes {
			id := fmt.Sprintf("send-%d", i)
			frame, take, owed, ack := journalFrame(id), journalRow(JournalTake, id), journalRow(JournalOwed, id), journalRow(JournalAck, id)
			frame.DispatchMessageID, frame.ReceiptRequired = "message-"+id, true
			take.Evidence, owed.ReceiptRequired, ack.Of = JournalEvidenceRow, true, JournalAckSettled
			journalAppend(t, j, frame, take, owed, ack)
			settled = append(settled, JournalAttempt{ID: id, UUID: "attempt-" + id})
		}
		answers := func(when string, j *Journal, attempts []JournalAttempt) {
			t.Helper()
			for _, a := range attempts {
				if !j.settledAcked(a) {
					t.Fatalf("after %d settled takes, %s, the ack of %s does not answer settledAcked: %+v", takes, when, a.ID, journalRead(t, path))
				}
			}
			if j.settledAcked(gone) {
				t.Fatalf("after %d settled takes, %s, an ack Envoy can no longer bring again answers settledAcked", takes, when)
			}
		}
		if err := j.Rewrite(func(JournalAttempt) (bool, error) { return true, nil }); err != nil {
			t.Fatal(err)
		}
		if kinds := journalKinds(journalRead(t, path)); !slices.Equal(kinds, []JournalKind{JournalTranscriptRead}) {
			t.Errorf("after %d settled takes the rewrite kept %d records, %v, want the read record alone", takes, len(kinds), kinds)
		}
		answers("the rewrite", j, settled)
		again, rest := settled[0], settled[1:]
		journalAppend(t, j, journalFrame(again.ID))
		if err := j.Rewrite(func(a JournalAttempt) (bool, error) { return a != again, nil }); err != nil {
			t.Fatal(err)
		}
		if j.settledAcked(again) {
			t.Fatalf("after %d settled takes the ack of %s answers settledAcked past its attempt's later handover", takes, again.ID)
		}
		answers("the next rewrite", j, rest)
		if err := j.Close(); err != nil {
			t.Fatal(err)
		}
		restarted := journalOpen(t, JournalOptions{Path: path})
		if restarted.settledAcked(again) {
			t.Fatalf("after %d settled takes the ack of %s answers settledAcked at a later start past its attempt's later handover", takes, again.ID)
		}
		answers("a later start", restarted, rest)
	}
}
