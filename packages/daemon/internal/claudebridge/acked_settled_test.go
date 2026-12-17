package claudebridge

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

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
