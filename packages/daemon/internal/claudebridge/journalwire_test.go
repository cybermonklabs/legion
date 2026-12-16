package claudebridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// withTestJournal gives b, a bridge a test runs without its loop, an open journal, and answers
// it. The test takes the end of each append as the loop does (settleJournal). b starts with the
// first-start rule's rows loaded, none, so its first read loads the transcript's rows alone and
// queues no record of how far it went: that record would be an append in flight that the test
// never takes, and the append the test does take would wait behind it.
func withTestJournal(t *testing.T, b *bridge) *Journal {
	t.Helper()
	j, err := OpenJournal(context.Background(), JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session")})
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	t.Cleanup(func() {
		close(stop)
		_ = j.Close()
	})
	b.journal, b.journalDone, b.stop, b.recovered, b.restoredLoaded = j, make(chan error), stop, true, true
	return j
}

// settleJournal takes the end of the append in flight, as the loop does (journaled).
func settleJournal(t *testing.T, b *bridge) {
	t.Helper()
	b.journaled(testwait.Receive(t, "the end of the journal's append", b.journalDone))
}

// journalRig runs a bridge whose journal writes through files, and, where seed is set, starts
// from a journal an earlier bridge of the session left holding seed.
func journalRig(t *testing.T, files *journalFiles, clock Clock, extra []string, seed []JournalRecord, args ...string) *rig {
	t.Helper()
	return restartRig(t, files, clock, extra, seed, nil, args...)
}

// restartRig is journalRig with prepare, where set, readying the Claude configuration directory,
// the restored transcript among it, before Run starts.
func restartRig(t *testing.T, files *journalFiles, clock Clock, extra []string, seed []JournalRecord, prepare func(config string), args ...string) *rig {
	t.Helper()
	r := startRigWith(t, extra, clock, func(cfg *Config) {
		cfg.journalFile = files.open
		if prepare != nil {
			prepare(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"))
		}
		seedJournal(t, *cfg, seed)
	}, args...)
	t.Cleanup(func() { freeHeldSyncs(files) })
	return r
}

// freeHeldSyncs stops holding the journal's syncs and frees each one held. A test that ends with
// one held, as one that stops reading at a held record does, lets its bridge end: the cleanup
// runs before the rig's, which waits for Run to return.
func freeHeldSyncs(files *journalFiles) {
	files.mu.Lock()
	files.hold = false
	parked := files.parked
	files.mu.Unlock()
	for _, h := range parked {
		h.free()
	}
}

// seedJournal leaves the journal of cfg's session holding seed, as an earlier bridge did.
func seedJournal(t *testing.T, cfg Config, seed []JournalRecord) {
	t.Helper()
	if len(seed) == 0 {
		return
	}
	path, err := cfg.JournalPath()
	if err != nil {
		t.Fatal(err)
	}
	j, err := OpenJournal(context.Background(), JournalOptions{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Append(seed...); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
}

// journal is every record the bridge's journal file holds, durable or not.
func (r *rig) journal() []JournalRecord {
	r.t.Helper()
	data, err := os.ReadFile(claudelaunch.JournalPath(filepath.Dir(r.record), sessionID))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.t.Fatal(err)
	}
	var records []JournalRecord
	for _, line := range bytes.Split(data, []byte("\n")) {
		var record JournalRecord
		if json.Unmarshal(line, &record) == nil {
			records = append(records, record)
		}
	}
	return records
}

// journalHolds is the first record of kind about uuid that the journal file holds, or nil.
func (r *rig) journalHolds(kind JournalKind, uuid string) *JournalRecord {
	r.t.Helper()
	for _, record := range r.journal() {
		if record.Kind == kind && record.UUID == uuid {
			return &record
		}
	}
	return nil
}

// heldSync is the next sync of the journal's file, which waits until the test frees it.
func heldSync(t *testing.T, files *journalFiles, what string) journalHeld {
	t.Helper()
	return testwait.Receive(t, what, files.held)
}

// heldSyncWith is the first held sync after which holds holds, each held sync before it freed: the
// owed mark a marked Send's take records where no sync covered its row (holdUnsynced) comes in a
// batch of its own or beside the record a test waits for.
func heldSyncWith(t *testing.T, files *journalFiles, what string, holds func() bool) journalHeld {
	t.Helper()
	for {
		h := heldSync(t, files, what)
		if holds() {
			return h
		}
		h.free()
	}
}

// journalStarts frees the syncs of the bridge's start, in order: the journal's open, and the
// capture's start record (StartCapture), both before Claude Code starts.
func journalStarts(t *testing.T, files *journalFiles) {
	t.Helper()
	heldSync(t, files, "the journal's open").free()
	heldSync(t, files, "the capture's start").free()
}

const sendScript = "script queued,started,init,echo,assistant,completed,result:self:1"

// B: a frame with a native UUID reaches Claude Code only once its handover record is durable,
// the record carries the exact line, and receipt_required is the line's own mark.
func TestAFrameIsWrittenOnlyOnceItsHandoverIsDurable(t *testing.T) {
	for _, marked := range []bool{true, false} {
		t.Run(map[bool]string{true: "marked", false: "unmarked"}[marked], func(t *testing.T) {
			files := &journalFiles{}
			files.holdSyncs(t)
			r := journalRig(t, files, nil, readAhead, nil, "-p", "--resume", sessionID)
			journalStarts(t, files)
			inbox := r.dialInbox()
			line := map[string]any{"id": "send", "uuid": dispatchUUID, "message": "dispatch-send", "content": sendScript}
			if marked {
				line["take_receipts"] = true
			}
			inbox.writeLine(line)
			handover := heldSync(t, files, "the handover's sync")
			inbox.noAnswer()
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("Claude Code read the frame before its handover was durable:\n%s", r.recorded())
			}
			record := r.journalHolds(JournalHandover, dispatchUUID)
			want, err := userLine(sendScript, nil, dispatchUUID)
			if err != nil {
				t.Fatal(err)
			}
			if record == nil || !bytes.Equal(record.Line, want) || record.ReceiptRequired != marked || record.ID != "send" {
				t.Fatalf("handover record %+v, want the exact line and receipt_required %v", record, marked)
			}
			handover.free()
			r.waitFor("Claude Code to read the frame", func() bool { return r.writes(dispatchUUID) == 1 })
			heldSync(t, files, "the take's sync").free()
			freeHeldSyncs(files)
			if marked {
				r.takenOnceSynced(inbox, "send")
			} else {
				r.takenAlone(inbox, "send")
			}
		})
	}
}

// B: a frame whose handover record is being made durable is neither queued nor handed over yet.
// A resubmission that arrives then joins it, and the frame is written once.
func TestAResubmissionWhileItsHandoverIsRecordedIsNotWrittenTwice(t *testing.T) {
	files := &journalFiles{}
	files.holdSyncs(t)
	r := journalRig(t, files, nil, readAhead, nil, "-p", "--resume", sessionID)
	journalStarts(t, files)
	first := r.dialInbox()
	first.writeLine(marked("send", dispatchUUID, sendScript))
	handover := heldSync(t, files, "the handover's sync")
	_ = first.conn.Close()
	second := r.dialInbox()
	second.writeLine(marked("send", dispatchUUID, sendScript))
	second.noAnswer()
	files.mu.Lock()
	files.hold = false
	files.mu.Unlock()
	handover.free()
	r.takenOnceSynced(second, "send")
	r.stepEnds()
	r.quiet()
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("Claude Code read the frame %d times, want once:\n%s", n, r.recorded())
	}
}

// B: a take is answered only once its record is durable.
func TestATakeIsAnsweredOnlyOnceItsRecordIsDurable(t *testing.T) {
	files := &journalFiles{}
	files.holdSyncs(t)
	r := journalRig(t, files, nil, readAhead, nil, "-p", "--resume", sessionID)
	journalStarts(t, files)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, sendScript))
	heldSync(t, files, "the handover's sync").free()
	take := heldSync(t, files, "the take's sync")
	inbox.noAnswer()
	if record := r.journalHolds(JournalTake, dispatchUUID); record == nil || record.Evidence != JournalEvidenceEcho {
		t.Fatalf("take record %+v, want the echo's", record)
	}
	take.free()
	freeHeldSyncs(files)
	r.takenOnceSynced(inbox, "send")
}

func TestConfigJournalPathUsesTheTranscriptsConfigDirectory(t *testing.T) {
	for _, row := range []struct {
		name string
		env  []string
		dir  string
	}{
		{name: "explicit config", env: []string{"HOME=/other", "CLAUDE_CONFIG_DIR=/config"}, dir: "/config"},
		{name: "home", env: []string{"HOME=/home/person"}, dir: "/home/person/.claude"},
		{name: "last config wins", env: []string{"CLAUDE_CONFIG_DIR=/old", "CLAUDE_CONFIG_DIR=/new"}, dir: "/new"},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg := Config{SessionID: sessionID, Env: row.env}
			got, err := cfg.JournalPath()
			if err != nil {
				t.Fatal(err)
			}
			if want := claudelaunch.JournalPath(row.dir, sessionID); got != want {
				t.Fatalf("journal path = %q, want %q", got, want)
			}
		})
	}
}

func TestAPreexistingTranscriptTakeWaitsForItsRecord(t *testing.T) {
	files := &journalFiles{}
	files.holdSyncs(t)
	r := restartRig(t, files, nil, readAhead, nil, func(config string) {
		writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), nativeRow(dispatchUUID))
	}, "-p", "--resume", sessionID)
	journalStarts(t, files)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, sendScript))
	take := heldSync(t, files, "the preexisting row's take sync")
	inbox.noAnswer()
	take.free()
	mark := heldSyncWith(t, files, "the owed mark's sync", func() bool { return r.journalHolds(JournalOwed, dispatchUUID) != nil })
	inbox.noAnswer()
	mark.free()
	if got := inbox.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
		t.Fatalf("the transcript-held Send was answered %+v, want taken once durable", got)
	}
	if n := r.writes(dispatchUUID); n != 0 {
		t.Fatalf("Claude Code read a frame its transcript already holds %d times", n)
	}
}
