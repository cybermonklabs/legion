package claudebridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func journalFrame(id string) JournalRecord {
	return JournalRecord{Kind: JournalHandover, ID: id, UUID: "attempt-" + id, Line: []byte("stdin " + id + "\n")}
}

func journalRow(kind JournalKind, id string) JournalRecord {
	return JournalRecord{Kind: kind, ID: id, UUID: "attempt-" + id}
}

func journalOpen(t *testing.T, opts JournalOptions) *Journal {
	t.Helper()
	j, err := OpenJournal(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := j.Close(); err != nil {
			t.Error(err)
		}
	})
	return j
}

func journalAppend(t *testing.T, j *Journal, records ...JournalRecord) {
	t.Helper()
	if err := j.Append(records...); err != nil {
		t.Fatal(err)
	}
}

// journalRead is the journal file as a reader that knows only the line format sees it.
func journalRead(t *testing.T, path string) []JournalRecord {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var records []JournalRecord
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var record JournalRecord
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatalf("invalid stored line %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

func journalKinds(records []JournalRecord) []JournalKind {
	kinds := make([]JournalKind, len(records))
	for i, record := range records {
		kinds[i] = record.Kind
	}
	return kinds
}

func TestJournalPrivateModesOnCreationAndRewrite(t *testing.T) {
	t.Parallel()
	path := claudelaunch.JournalPath(t.TempDir(), "session")
	files := &journalFiles{}
	opts := JournalOptions{Path: path, openFile: files.open}
	j := journalOpen(t, opts)
	journalAppend(t, j, journalFrame("one"))
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		for name, want := range map[string]os.FileMode{filepath.Dir(path): 0o700, path: 0o600} {
			info, err := os.Stat(name)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != want {
				t.Fatalf("%s mode = %o, want %o", name, info.Mode().Perm(), want)
			}
		}
	}
	check()
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	journalOpen(t, opts)
	check()
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Fatal("start did not replace the journal with a rewrite")
	}
	files.mu.Lock()
	defer files.mu.Unlock()
	if len(files.tempModes) != 2 {
		t.Fatalf("temporary files created = %v, want one per start", files.tempModes)
	}
	for _, mode := range files.tempModes {
		if mode != 0o600 {
			t.Fatalf("temporary file created %o, want 600 before the rename", mode)
		}
	}
}

func TestJournalSettledThousandShrinkAndOwedSurvives(t *testing.T) {
	t.Parallel()
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Holds: func(a JournalAttempt) (bool, error) { return a.ID != "owed", nil }}
	j := journalOpen(t, opts)
	journalAppend(t, j, journalFrame("owed"), journalRow(JournalOwed, "owed"))
	owed := journalRead(t, opts.Path)
	for batch := range 10 {
		var rows []JournalRecord
		for i := range 50 {
			id := fmt.Sprintf("settled-%d", batch*50+i)
			rows = append(rows, journalFrame(id), JournalRecord{Kind: JournalTake, ID: id, UUID: "attempt-" + id, Evidence: JournalEvidenceRow, RowFound: true})
		}
		journalAppend(t, j, rows...)
	}
	if got := len(journalRead(t, opts.Path)); got >= 2+256 {
		t.Fatalf("no rewrite after 256 appends: the file holds %d records", got)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j = journalOpen(t, opts)
	if got := journalRead(t, opts.Path); len(got) != 3 || !reflect.DeepEqual(got[:2], owed) || got[2].Kind != JournalCheckpoint || got[2].Seq <= 1002 {
		t.Fatalf("1,000 settled records did not shrink to the owed delivery and one checkpoint above every seq used: %+v", got)
	}
	if got := j.Records(); !reflect.DeepEqual(got, owed) {
		t.Fatalf("records after the start = %+v, want the owed delivery's", got)
	}
}

// A held record of a line saved behind undecided input stays while its attempt is unsettled and
// its message withdrawn by no record, and a rewrite drops it once a withdrawn record names its
// message, keeping the withdrawn record, or once its attempt is settled. A marked one, the only
// record of its attempt that carries receipt_required, stays past its withdrawal while the refused
// line it owes waits for its ack, so the plugin still gets that line, and goes once that ack is
// durable. So does a marked one whose handoff record Dispatch refused for good: its held,
// undecided and refused records stay while that refused line waits for its ack, and a rewrite
// drops every record of its attempt once the ack is durable, so the journal keeps no given-up Send
// for good. A held record without its exact frame or its message is refused.
func TestJournalHeldRecordRetiresOnceWithdrawnOrSettled(t *testing.T) {
	t.Parallel()
	held := func(id string) JournalRecord {
		return JournalRecord{Kind: JournalHeld, ID: id, UUID: "attempt-" + id, DispatchMessageID: "message-" + id, Line: []byte("stdin " + id + "\n")}
	}
	withdrawn := func(id string) JournalRecord {
		return JournalRecord{Kind: JournalWithdrawn, ID: id, UUID: "attempt-" + id, DispatchMessageID: "message-" + id, Reason: "withdrawn by a stop of turn t"}
	}
	marked := held("marked")
	marked.ReceiptRequired = true
	refused := JournalRecord{Kind: JournalRefused, ID: "marked", UUID: "attempt-marked", Count: 1, Reason: "withdrawn by a stop of turn t"}
	handoff := held("handoff")
	handoff.ReceiptRequired, handoff.HandoffRecord = true, true
	handoffRefused := JournalRecord{Kind: JournalRefused, ID: "handoff", UUID: "attempt-handoff", Count: 1, Reason: errHandoffRefused.Error(), Outcome: receiptHandoffRefused}
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Holds: func(a JournalAttempt) (bool, error) { return a.ID == "taken", nil }}
	j := journalOpen(t, opts)
	journalAppend(t, j, held("waiting"), held("withdrawn"), held("taken"), marked, journalRow(JournalUndecided, "marked"),
		withdrawn("withdrawn"), withdrawn("marked"), refused, handoff, journalRow(JournalUndecided, "handoff"), handoffRefused)
	for _, bad := range []JournalRecord{{Kind: JournalHeld, ID: "x", UUID: "attempt-x", DispatchMessageID: "message-x"}, {Kind: JournalHeld, ID: "x", UUID: "attempt-x", Line: []byte("stdin x\n")}} {
		if err := j.Append(bad); err == nil {
			t.Fatalf("a held record was taken without its frame or message: %+v", bad)
		}
	}
	kept := func() []string {
		t.Helper()
		if err := j.Rewrite(opts.Holds); err != nil {
			t.Fatal(err)
		}
		var kept []string
		for _, r := range journalRead(t, opts.Path) {
			if r.Kind != JournalCheckpoint {
				kept = append(kept, string(r.Kind)+" "+r.ID)
			}
		}
		return kept
	}
	got := kept()
	handoffOwed := JournalReceipt{Attempt: JournalAttempt{ID: "handoff", UUID: "attempt-handoff"}, Of: JournalAckRefused, Count: 1, Reason: errHandoffRefused.Error(), Outcome: receiptHandoffRefused}
	owed := []JournalReceipt{{Attempt: JournalAttempt{ID: "marked", UUID: "attempt-marked"}, Of: JournalAckRefused, Count: 1, Reason: "withdrawn by a stop of turn t"}, handoffOwed}
	if receipts := j.Receipts(); !reflect.DeepEqual(receipts, owed) {
		t.Fatalf("receipts after the rewrite = %+v, want the withdrawn marked line's and the refused handoff's refused lines %+v", receipts, owed)
	}
	handoffKept := []string{"held handoff", "undecided handoff", "refused handoff"}
	if want := append([]string{"held waiting", "held marked", "undecided marked", "withdrawn withdrawn", "withdrawn marked", "refused marked"}, handoffKept...); !slices.Equal(got, want) {
		t.Fatalf("the rewrite kept %q, want %q", got, want)
	}
	journalAppend(t, j, JournalRecord{Kind: JournalAck, ID: "marked", UUID: "attempt-marked", Of: JournalAckRefused, Count: 1})
	if got, want := kept(), append([]string{"held waiting", "withdrawn withdrawn", "withdrawn marked"}, handoffKept...); !slices.Equal(got, want) {
		t.Fatalf("the rewrite after the refused line's ack kept %q, want %q", got, want)
	}
	if got := j.Receipts(); !reflect.DeepEqual(got, []JournalReceipt{handoffOwed}) {
		t.Fatalf("receipts after the withdrawn line's ack = %+v, want the refused handoff's %+v", got, handoffOwed)
	}
	journalAppend(t, j, JournalRecord{Kind: JournalAck, ID: "handoff", UUID: "attempt-handoff", Of: JournalAckRefused, Count: 1})
	if got, want := kept(), []string{"held waiting", "withdrawn withdrawn", "withdrawn marked"}; !slices.Equal(got, want) {
		t.Fatalf("the rewrite after the refused handoff's ack kept %q, want no record of its attempt: %q", got, want)
	}
	if got := j.Receipts(); len(got) != 0 {
		t.Fatalf("receipts after both acks = %+v, want none", got)
	}
}

// A not-taken decision settles its attempt only up to the frame's next save: a marked frame
// offered again after that decision, its refused line acknowledged, and saved behind input
// Claude Code had not decided is owned once more, so a rewrite keeps its held record and its
// handover until a take or a withdrawal ends it. A rewrite that still reads the attempt as
// decided not taken drops the saved frame, and no later bridge can hand it over.
func TestJournalHeldRecordSavedAfterANotTakenDecisionStays(t *testing.T) {
	t.Parallel()
	line := []byte("stdin again\n")
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Holds: func(JournalAttempt) (bool, error) { return false, nil }}
	j := journalOpen(t, opts)
	journalAppend(t, j,
		JournalRecord{Kind: JournalHandover, ID: "again", UUID: "attempt-again", Line: line, ReceiptRequired: true},
		JournalRecord{Kind: JournalDecided, ID: "again", UUID: "attempt-again", Outcome: JournalOutcomeNotTaken},
		JournalRecord{Kind: JournalRefused, ID: "again", UUID: "attempt-again", Count: 1, Reason: errNotTaken.Error()},
		JournalRecord{Kind: JournalAck, ID: "again", UUID: "attempt-again", Of: JournalAckRefused, Count: 1},
		JournalRecord{Kind: JournalHeld, ID: "again", UUID: "attempt-again", Line: line, ReceiptRequired: true},
		journalRow(JournalUndecided, "again"))
	if err := j.Rewrite(opts.Holds); err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, r := range journalRead(t, opts.Path) {
		if r.Kind != JournalCheckpoint {
			kept = append(kept, string(r.Kind))
		}
	}
	if !slices.Contains(kept, string(JournalHeld)) {
		t.Fatalf("the rewrite kept %q, want the held record of the frame saved after its not-taken decision", kept)
	}
}

// A rewrite keeps, while a take is unsettled, the output records of its turn with the tool names
// they carry, which a restart's report of that take reads (incompleteTake), and drops them once the
// take settles.
func TestJournalRewriteKeepsTheToolNamesOfAnUnsettledTake(t *testing.T) {
	t.Parallel()
	settled := false
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Holds: func(JournalAttempt) (bool, error) { return settled, nil }}
	j := journalOpen(t, opts)
	attempt := JournalAttempt{ID: "send", UUID: "attempt-send"}
	journalAppend(t, j,
		JournalRecord{Kind: JournalHandover, ID: attempt.ID, UUID: attempt.UUID, DispatchMessageID: "message-send", Line: []byte("stdin send\n"), ReceiptRequired: true},
		JournalRecord{Kind: JournalTake, ID: attempt.ID, UUID: attempt.UUID, Evidence: JournalEvidenceEcho},
		JournalRecord{Kind: JournalOutput, Handovers: []JournalAttempt{attempt}, MessageID: "assistant", ToolUseIDs: []string{"toolu_1"}, ToolNames: []string{"Bash"}})
	names := func() []string {
		t.Helper()
		if err := j.Rewrite(opts.Holds); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, r := range j.Records() {
			if r.Kind == JournalOutput {
				names = append(names, r.ToolNames...)
			}
		}
		return names
	}
	if got := names(); !slices.Equal(got, []string{"Bash"}) {
		t.Fatalf("the rewrite kept the tool names %q of the unsettled take, want [Bash]", got)
	}
	// The take settles once its client acknowledges its settled line.
	journalAppend(t, j, JournalRecord{Kind: JournalAck, ID: attempt.ID, UUID: attempt.UUID, Of: JournalAckSettled})
	settled = true
	if got := names(); len(got) != 0 {
		t.Fatalf("the rewrite kept the tool names %q of a settled take, want none", got)
	}
}

func TestJournalFailingPredicateDropsNothing(t *testing.T) {
	t.Parallel()
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session")}
	j := journalOpen(t, opts)
	taken := journalRow(JournalDecided, "first")
	taken.Outcome, taken.RowFound = JournalOutcomeTaken, true
	journalAppend(t, j, journalFrame("first"), taken, journalFrame("second"), journalRow(JournalOwed, "second"))
	before := journalRead(t, opts.Path)
	readFailed := errors.New("transcript read failed")
	asked := map[string]bool{}
	err := j.Rewrite(func(a JournalAttempt) (bool, error) {
		asked[a.ID] = true
		if a.ID == "second" {
			return false, readFailed
		}
		return true, nil
	})
	if !errors.Is(err, readFailed) {
		t.Fatalf("rewrite error = %v, want the transcript read's", err)
	}
	if !asked["second"] || !reflect.DeepEqual(journalRead(t, opts.Path), before) {
		t.Fatalf("a rewrite whose read failed dropped records: %+v", journalRead(t, opts.Path))
	}
	var rows []JournalRecord
	for i := range 150 {
		id := fmt.Sprintf("more-%d", i)
		rows = append(rows, journalFrame(id), journalRow(JournalTake, id))
	}
	j.Close()
	opts.Holds = func(JournalAttempt) (bool, error) { return true, readFailed }
	j = journalOpen(t, opts)
	journalAppend(t, j, rows...)
	if got := len(journalRead(t, opts.Path)); got != 4+300 {
		t.Fatalf("rewrites with a failing read left %d of %d records", got, 4+300)
	}
	if got := j.Records()[:4]; !reflect.DeepEqual(got, before) {
		t.Fatalf("start with a failing read changed records: %+v", got)
	}
}

func TestJournalRestartReadFailsOwedRewriteKillRestart(t *testing.T) {
	t.Parallel()
	files := &journalFiles{}
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), openFile: files.open}
	j := journalOpen(t, opts)
	frame := journalFrame("kept")
	output := JournalRecord{Kind: JournalOutput, Handovers: []JournalAttempt{{ID: frame.ID, UUID: frame.UUID}}, MessageID: "assistant-one", ToolUseIDs: []string{"tool-one"}}
	journalAppend(t, j, frame, output)
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	opts.Holds = func(JournalAttempt) (bool, error) { return false, errors.New("transcript unavailable") }
	j = journalOpen(t, opts)
	journalAppend(t, j, journalRow(JournalOwed, "kept"))
	journalAppend(t, j, journalFrame("settled"))
	if err := j.Rewrite(func(a JournalAttempt) (bool, error) { return a.ID == "settled", nil }); err != nil {
		t.Fatal(err)
	}
	if got := journalKinds(journalRead(t, opts.Path)); !reflect.DeepEqual(got, []JournalKind{JournalHandover, JournalOutput, JournalOwed, JournalCheckpoint}) {
		t.Fatalf("the forced rewrite did not run, or lost the owed delivery or its output: %v", got)
	}
	files.restore(t)
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	opts.openFile = nil
	j = journalOpen(t, opts)
	got := j.Records()
	if len(got) != 3 || got[0].ID != "kept" || !bytes.Equal(got[0].Line, frame.Line) || got[1].MessageID != "assistant-one" || !reflect.DeepEqual(got[1].ToolUseIDs, []string{"tool-one"}) || got[2].Kind != JournalOwed {
		t.Fatalf("restart lost the owed delivery or its output: %+v", got)
	}
}

func TestJournalRestoreDiscardsOnlyUnconfirmedSync(t *testing.T) {
	t.Parallel()
	files := &journalFiles{}
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), openFile: files.open}
	j := journalOpen(t, opts)
	journalAppend(t, j, journalFrame("answered"), journalRow(JournalOwed, "answered"))
	files.restore(t)
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	files = &journalFiles{}
	opts.openFile = files.open
	j = journalOpen(t, opts)
	if got := j.Records(); len(got) != 2 || got[0].ID != "answered" {
		t.Fatalf("records whose append returned were lost on restore: %+v", got)
	}
	files.holdSyncs(t)
	answer := make(chan error, 1)
	go func() { answer <- j.Append(journalRow(JournalTake, "answered")) }()
	held := journalHeldOrAnswer(t, files.held, answer)
	select {
	case err := <-answer:
		t.Fatalf("append returned before its sync completed: %v", err)
	default:
	}
	files.restore(t)
	held.free()
	if err := testwait.Receive(t, "the append whose unsynced bytes were lost", answer); err == nil {
		t.Fatal("an append whose sync never completed returned nil")
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	opts.openFile = nil
	j = journalOpen(t, opts)
	if got := journalKinds(j.Records()); !reflect.DeepEqual(got, []JournalKind{JournalHandover, JournalOwed}) {
		t.Fatalf("restore kept an unsynced take or lost an answered record: %v", got)
	}
}

func TestJournalGroupCommitNextBatchDuringSync(t *testing.T) {
	t.Parallel()
	files := &journalFiles{}
	sink := &journalStore{}
	j := journalOpen(t, JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink, openFile: files.open})
	files.holdSyncs(t)
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- j.Append(journalFrame("first")) }()
	one := journalHeldOrAnswer(t, files.held, first)
	go func() { second <- j.Append(journalFrame("second")) }()
	testwait.Eventually(t, "the second record to queue behind the sync in flight", func() bool {
		j.mu.Lock()
		defer j.mu.Unlock()
		return len(j.pending) == 1
	})
	one.free()
	if err := testwait.Receive(t, "the first batch", first); err != nil {
		t.Fatal(err)
	}
	two := journalHeldOrAnswer(t, files.held, second)
	if got := sink.snapshot(); len(got) != 1 || !bytes.Contains(got[0], []byte(`"id":"first"`)) || bytes.Contains(got[0], []byte(`"id":"second"`)) {
		t.Fatalf("the record that came during the sync joined the batch in flight: %q", got)
	}
	select {
	case err := <-second:
		t.Fatalf("the second record returned before its own batch synced: %v", err)
	default:
	}
	two.free()
	if err := testwait.Receive(t, "the second batch", second); err != nil {
		t.Fatal(err)
	}
	got := sink.snapshot()
	if len(got) != 2 || bytes.Contains(got[1], []byte(`"id":"first"`)) || !bytes.Contains(got[1], []byte(`"id":"second"`)) {
		t.Fatalf("the store did not get two batches in order: %q", got)
	}
	files.mu.Lock()
	syncs := files.completed
	files.mu.Unlock()
	if syncs != 3 {
		t.Fatalf("completed file syncs = %d, want the start's rewrite and one per batch", syncs)
	}
}

func TestJournalSinkErrorFailsAppendAndRetryKeepsBatchIdentity(t *testing.T) {
	t.Parallel()
	sink := &journalStore{failure: errors.New("store unavailable"), commitOnFailure: true}
	j := journalOpen(t, JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink})
	if err := j.Append(journalFrame("first")); !errors.Is(err, ErrJournalUnconfirmed) {
		t.Fatalf("an append the store failed returned %v, want unconfirmed", err)
	}
	if err := j.Append(journalFrame("must-not-overtake")); !errors.Is(err, ErrJournalNotWritten) {
		t.Fatalf("an append behind an unconfirmed batch returned %v, want not written", err)
	}
	calls := sink.snapshot()
	if len(calls) != 2 || !bytes.Equal(calls[0], calls[1]) {
		t.Fatalf("the resend changed the batch: %q", calls)
	}
	if err := j.Flush(); !errors.Is(err, ErrJournalUnconfirmed) {
		t.Fatalf("flush with the store still failing returned %v", err)
	}
	sink.mu.Lock()
	sink.failure = nil
	sink.mu.Unlock()
	if err := j.Flush(); err != nil {
		t.Fatal(err)
	}
	journalAppend(t, j, journalFrame("second"))
	calls = sink.snapshot()
	if len(calls) != 5 || !bytes.Equal(calls[0], calls[3]) || bytes.Contains(calls[4], []byte(`"id":"first"`)) {
		t.Fatalf("the unconfirmed batch was not resent unchanged before later records: %q", calls)
	}
	if got := j.Records(); len(got) != 2 || got[0].Seq != 1 || got[1].Seq != 2 || got[1].ID != "second" {
		t.Fatalf("the refused later append took a seq or changed the order: %+v", got)
	}
	stored := sink.stored(t)
	if len(stored) != 2 || stored[0].ID != "first" || stored[1].ID != "second" {
		t.Fatalf("the store holds %+v, want first once, then second", stored)
	}
}

func TestJournalLocalSyncErrorDoesNotReachSink(t *testing.T) {
	t.Parallel()
	files := &journalFiles{}
	sink := &journalStore{}
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink, openFile: files.open}
	j := journalOpen(t, opts)
	files.mu.Lock()
	files.failSync = errors.New("disk sync failed")
	files.mu.Unlock()
	if err := j.Append(journalFrame("failed")); !errors.Is(err, ErrJournalNotWritten) {
		t.Fatalf("an append whose local sync failed returned %v", err)
	}
	if calls := sink.snapshot(); len(calls) != 0 {
		t.Fatalf("an unsynced batch reached the store: %q", calls)
	}
	if got := journalRead(t, opts.Path); len(got) != 0 {
		t.Fatalf("a failed local write left a frame to replay: %+v", got)
	}
	journalAppend(t, j, journalFrame("next"))
	if got := j.Records(); len(got) != 1 || got[0].Seq != 1 || got[0].ID != "next" {
		t.Fatalf("records after a failed local write = %+v", got)
	}
}

// A rewrite of the journal's own that renamed its file over the journal but whose directory sync
// failed leaves the rename able to vanish at a power loss, and with it every record appended to
// the renamed file, which with no store nothing else holds. The journal logs that failure once,
// and refuses each later append, writing nothing, until the sync of the directory it tries first
// succeeds.
func TestJournalAFailedDirectorySyncAfterARewriteRefusesAppendsUntilOneSucceeds(t *testing.T) {
	t.Parallel()
	failing := errors.New("directory sync failed")
	var mu sync.Mutex
	var fail error
	succeeded := 0
	setFail := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		fail, succeeded = err, 0
	}
	var logged bytes.Buffer
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), rewriteEvery: 2, Log: log.New(&logged, "", 0),
		Holds: func(a JournalAttempt) (bool, error) { return a.ID == "settled", nil },
		syncDir: func(dir string) error {
			mu.Lock()
			defer mu.Unlock()
			if fail != nil {
				return fail
			}
			succeeded++
			return syncJournalDir(dir)
		}}
	j := journalOpen(t, opts)
	setFail(failing)
	journalAppend(t, j, journalFrame("settled"), JournalRecord{Kind: JournalTake, ID: "settled", UUID: "attempt-settled", Evidence: JournalEvidenceRow, RowFound: true})
	for _, id := range []string{"refused-1", "refused-2"} {
		if err := j.Append(journalFrame(id)); !errors.Is(err, ErrJournalNotWritten) || !errors.Is(err, failing) {
			t.Fatalf("an append after a rewrite whose directory sync failed returned %v, want ErrJournalNotWritten with the sync's error", err)
		}
	}
	if got := journalKinds(journalRead(t, opts.Path)); !slices.Equal(got, []JournalKind{JournalCheckpoint}) {
		t.Fatalf("the file holds %v, want the rewrite's checkpoint alone", got)
	}
	if n := strings.Count(logged.String(), failing.Error()); n != 1 {
		t.Fatalf("the journal logged the failed directory sync %d times, want once: %q", n, logged.String())
	}
	setFail(nil)
	journalAppend(t, j, journalFrame("after"))
	mu.Lock()
	synced := succeeded
	mu.Unlock()
	if synced != 1 {
		t.Fatalf("the append after the failure synced the directory %d times, want once before it wrote", synced)
	}
	if got := j.Records(); len(got) != 1 || got[0].ID != "after" || got[0].Seq != 4 {
		t.Fatalf("records once the directory synced = %+v, want the later append alone at seq 4", got)
	}
}

func TestJournalTornFinalTakeSkippedEarlierObligationSurvives(t *testing.T) {
	t.Parallel()
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session")}
	j := journalOpen(t, opts)
	journalAppend(t, j, journalFrame("earlier"), journalRow(JournalOwed, "earlier"))
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(opts.Path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.WriteString(`{"seq":3,"kind":"take","at":"2026-01-01T00:00:00Z","id":"earlier","uuid":"attempt-earlier"`)
	if closeErr := file.Close(); err != nil || closeErr != nil {
		t.Fatalf("write the torn tail: %v, close: %v", err, closeErr)
	}
	j = journalOpen(t, opts)
	if got := journalKinds(j.Records()); !reflect.DeepEqual(got, []JournalKind{JournalHandover, JournalOwed}) {
		t.Fatalf("the torn tail made a take or erased the obligation: %v", got)
	}
	journalAppend(t, j, journalRow(JournalUndecided, "earlier"))
	if got := journalRead(t, opts.Path); len(got) != 3 || got[2].Seq != 3 || got[2].Kind != JournalUndecided {
		t.Fatalf("an append after the torn tail did not continue cleanly: %+v", got)
	}
}

func TestJournalDamagedFinalLineSkippedDamageBeforeRecordRefused(t *testing.T) {
	t.Parallel()
	later := `{"seq":4,"kind":"owed","at":"2026-01-01T00:00:00Z","id":"later","uuid":"attempt-later"}` + "\n"
	for _, row := range []struct {
		name    string
		tail    string
		refused bool
	}{
		{name: "damaged final line", tail: "\x00\x00{\"seq\":3,\"kind\":\n"},
		{name: "damaged line before a record", tail: "\x00\x00{\"seq\":3,\"kind\":\n" + later, refused: true},
		{name: "mistyped field before a record", tail: `{"seq":3,"kind":"handover","at":"2026-01-01T00:00:00Z","id":"x","uuid":"attempt-x","line":"eA==","claude_pid":"12"}` + "\n" + later, refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session")}
			j := journalOpen(t, opts)
			journalAppend(t, j, journalFrame("earlier"), journalRow(JournalOwed, "earlier"))
			if err := j.Close(); err != nil {
				t.Fatal(err)
			}
			file, err := os.OpenFile(opts.Path, os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			_, err = file.WriteString(row.tail)
			if closeErr := file.Close(); err != nil || closeErr != nil {
				t.Fatalf("write the tail: %v, close: %v", err, closeErr)
			}
			reopened, err := OpenJournal(context.Background(), opts)
			if row.refused {
				if err == nil {
					reopened.Close()
					t.Fatal("a damaged record before a valid one was dropped in silence")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			if got := journalKinds(reopened.Records()); !reflect.DeepEqual(got, []JournalKind{JournalHandover, JournalOwed}) {
				t.Fatalf("records after a damaged final line = %v", got)
			}
		})
	}
}

func TestJournalRewriteKeepsResultOnlyFrameAndUndecidedEffectsWhole(t *testing.T) {
	t.Parallel()
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session")}
	j := journalOpen(t, opts)
	frame := journalFrame("result-only")
	frame.Line = []byte("{\"uuid\":\"attempt-result-only\",\"content\":[{\"type\":\"image\",\"data\":\"AAH/\"}]}\n\x00\xff")
	frame.LegacyUUID, frame.DispatchMessageID = "original-uuid", "dispatch-message"
	take := journalRow(JournalTake, "result-only")
	take.Evidence = JournalEvidenceResult
	second := journalFrame("unanswered")
	output := JournalRecord{Kind: JournalOutput, Handovers: []JournalAttempt{{ID: second.ID, UUID: second.UUID}}, MessageID: "assistant", ToolUseIDs: []string{"tool"}}
	journalAppend(t, j, frame, take, second, output, journalFrame("settled"))
	before := journalRead(t, opts.Path)[:4]
	if err := j.Rewrite(func(a JournalAttempt) (bool, error) { return a.ID == "settled", nil }); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j = journalOpen(t, opts)
	if got := j.Records(); !reflect.DeepEqual(got, before) {
		t.Fatalf("the rewrite did not keep the undecided frames and their records whole: %+v", got)
	}
	got := j.Records()[0]
	if !bytes.Equal(got.Line, frame.Line) || got.LegacyUUID != "original-uuid" || got.DispatchMessageID != "dispatch-message" || got.UUID != "attempt-result-only" {
		t.Fatalf("the persisted frame changed: %+v", got)
	}
}

// A found row settles its delivery, and so does a restart's decided take whose read found the
// take's own row (row_found). A decided take without row_found settles nothing: the restart took
// it with its turn incomplete, or found only a descendant of it, and the next restart judges it.
func TestJournalADecidedTakeSettlesOnlyWhereItsRowWasFound(t *testing.T) {
	t.Parallel()
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session")}
	j := journalOpen(t, opts)
	taken := journalRow(JournalDecided, "taken")
	taken.Outcome, taken.RowFound = JournalOutcomeTaken, true
	incomplete := journalRow(JournalDecided, "incomplete")
	incomplete.Outcome = JournalOutcomeTaken
	journalAppend(t, j, journalFrame("open"), journalFrame("taken"), taken, journalFrame("incomplete"), incomplete,
		journalFrame("found"), JournalRecord{Kind: JournalTake, ID: "found", UUID: "attempt-found", Evidence: JournalEvidenceEcho})
	if err := j.Rewrite(func(a JournalAttempt) (bool, error) { return a.ID == "found", nil }); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, record := range j.Records() {
		ids = append(ids, record.ID)
	}
	if want := []string{"open", "incomplete", "incomplete"}; !slices.Equal(ids, want) {
		t.Fatalf("the rewrite kept the records of %v, want %v: the open delivery and the decided take without row_found", ids, want)
	}
}

func TestJournalRestoresMissingAndOlderLocalFromSink(t *testing.T) {
	t.Parallel()
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprintf("missing=%t", missing), func(t *testing.T) {
			t.Parallel()
			sink := &journalStore{}
			opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink}
			j := journalOpen(t, opts)
			journalAppend(t, j, journalFrame("one"))
			old, err := os.ReadFile(opts.Path)
			if err != nil {
				t.Fatal(err)
			}
			journalAppend(t, j, journalRow(JournalOwed, "one"), journalFrame("two"))
			want := j.Records()
			if err := j.Close(); err != nil {
				t.Fatal(err)
			}
			if missing {
				err = os.RemoveAll(filepath.Dir(opts.Path))
			} else {
				err = os.WriteFile(opts.Path, old, 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			j = journalOpen(t, opts)
			if got := j.Records(); !reflect.DeepEqual(got, want) || !reflect.DeepEqual(journalRead(t, opts.Path), want) {
				t.Fatalf("the store's restore lost records: %+v, want %+v", got, want)
			}
			journalAppend(t, j, journalFrame("three"))
			for i, record := range j.Records() {
				if record.Seq != uint64(i+1) || record.At.IsZero() {
					t.Fatalf("an append after the restore is not contiguous or has no time: %+v", record)
				}
			}
		})
	}
}

func journalCapable(id string) JournalRecord {
	frame := journalFrame(id)
	frame.ReceiptRequired = true
	return frame
}

func journalAck(id, of string) JournalRecord {
	ack := journalRow(JournalAck, id)
	ack.Of = of
	return ack
}

func journalRefusedAck(id string, count int) JournalRecord {
	ack := journalAck(id, JournalAckRefused)
	ack.Count = count
	return ack
}

func journalRefusal(id string, count int) JournalRecord {
	refused := journalRow(JournalRefused, id)
	refused.Count = count
	return refused
}

func TestJournalRefusedLinesOwedOncePerCount(t *testing.T) {
	t.Parallel()
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Holds: func(JournalAttempt) (bool, error) { return false, nil }}
	j := journalOpen(t, opts)
	journalAppend(t, j, journalCapable("held"), journalRow(JournalOwed, "held"), journalRefusal("held", 1))
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j = journalOpen(t, opts)
	line := func(count int) JournalReceipt {
		return JournalReceipt{Attempt: JournalAttempt{ID: "held", UUID: "attempt-held"}, Of: JournalAckRefused, Count: count}
	}
	if got := j.Receipts(); !reflect.DeepEqual(got, []JournalReceipt{line(1)}) {
		t.Fatalf("a refusal whose ack was lost is not owed again, once, after the restart: %+v", got)
	}
	journalAppend(t, j, journalRefusedAck("held", 2))
	if got := j.Receipts(); !reflect.DeepEqual(got, []JournalReceipt{line(1)}) {
		t.Fatalf("an ack of another refusal number released refusal 1: %+v", got)
	}
	journalAppend(t, j, journalRefusedAck("held", 1))
	journalAppend(t, j, journalCapable("held"), journalRefusal("held", 2), journalRefusal("held", 2), journalCapable("held"), journalRefusal("held", 3))
	if got := j.Receipts(); !reflect.DeepEqual(got, []JournalReceipt{line(2), line(3)}) {
		t.Fatalf("receipts for three distinct refusals = %+v, want refusals 2 and 3 once each", got)
	}
	found := func(JournalAttempt) (bool, error) { return true, nil }
	journalAppend(t, j, journalRefusedAck("held", 3))
	if err := j.Rewrite(found); err != nil {
		t.Fatal(err)
	}
	if got := j.Receipts(); !reflect.DeepEqual(got, []JournalReceipt{line(2)}) || len(j.Records()) == 0 {
		t.Fatalf("the delivery whose row a read found retired while refusal 2 had no ack: receipts %+v", got)
	}
	journalAppend(t, j, journalRefusedAck("held", 2))
	if err := j.Rewrite(found); err != nil {
		t.Fatal(err)
	}
	if got := j.Records(); len(j.Receipts()) != 0 || len(got) != 0 {
		t.Fatalf("every refusal acked and the row found still left %+v", got)
	}
	if got := journalRead(t, opts.Path); !journalOnlyCheckpoint(got) {
		t.Fatalf("the file still holds %+v", got)
	}
}

func TestJournalDirectOkTakeRetiresDeferredTakeSurvivesUntilAck(t *testing.T) {
	t.Parallel()
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Holds: func(JournalAttempt) (bool, error) { return true, nil }}
	j := journalOpen(t, opts)
	refusal := journalRow(JournalRefused, "held")
	refusal.Count = 1
	journalAppend(t, j,
		journalCapable("direct"), journalRow(JournalTake, "direct"),
		journalCapable("deferred"), journalRow(JournalUndecided, "deferred"), journalRow(JournalTake, "deferred"),
		journalCapable("held"), journalRow(JournalOwed, "held"), refusal,
		journalCapable("late-marker"), journalRow(JournalTake, "late-marker"), journalRow(JournalOwed, "late-marker"),
		journalCapable("pending"), journalRow(JournalUndecided, "pending"),
		journalFrame("legacy"), journalRow(JournalUndecided, "legacy"), journalRow(JournalTake, "legacy"),
	)
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j = journalOpen(t, opts)
	want := []JournalReceipt{
		{Attempt: JournalAttempt{ID: "deferred", UUID: "attempt-deferred"}, Of: JournalAckSettled},
		{Attempt: JournalAttempt{ID: "held", UUID: "attempt-held"}, Of: JournalAckRefused, Count: 1},
		{Attempt: JournalAttempt{ID: "late-marker", UUID: "attempt-late-marker"}, Of: JournalAckSettled},
	}
	if got := j.Receipts(); !reflect.DeepEqual(got, want) {
		t.Fatalf("the restart cannot resend each owed line once: %+v", got)
	}
	var ids []string
	for _, record := range j.Records() {
		if record.Kind == JournalHandover {
			ids = append(ids, record.ID)
		}
	}
	if !reflect.DeepEqual(ids, []string{"deferred", "held", "late-marker", "pending"}) || len(j.Records()) != 11 || !bytes.Equal(j.Records()[0].Line, journalCapable("deferred").Line) {
		t.Fatalf("frames kept = %v of %+v, want each marked delivery whole and no direct or legacy one", ids, j.Records())
	}
	journalAppend(t, j, journalRefusedAck("deferred", 1))
	if err := j.Rewrite(opts.Holds); err != nil {
		t.Fatal(err)
	}
	if got := j.Receipts(); !reflect.DeepEqual(got, want) {
		t.Fatalf("an ack of another line released a receipt: %+v", got)
	}
	journalAppend(t, j, journalAck("deferred", JournalAckSettled), journalRefusedAck("held", 1), journalAck("late-marker", JournalAckSettled))
	if err := j.Rewrite(opts.Holds); err != nil {
		t.Fatal(err)
	}
	// A settled ack stays while Envoy may bring its frame again, so a redelivery owes no second
	// settled line; every other record of an acknowledged delivery goes.
	settledAcks := func(records []JournalRecord) (acked []string, rest []JournalRecord) {
		for _, r := range records {
			if r.Kind == JournalAck && r.Of == JournalAckSettled {
				acked = append(acked, r.ID)
				continue
			}
			if r.Kind != JournalCheckpoint {
				rest = append(rest, r)
			}
		}
		return acked, rest
	}
	if acked, got := settledAcks(j.Records()); len(j.Receipts()) != 0 || len(got) != 2 || got[0].ID != "pending" || got[1].Kind != JournalUndecided ||
		!slices.Equal(acked, []string{"deferred", "late-marker"}) {
		t.Fatalf("acks released the wrong records, or a marker with no result yet was retired: %+v", j.Records())
	}
	journalAppend(t, j, journalRow(JournalTake, "pending"))
	if got := j.Receipts(); len(got) != 1 || got[0].Attempt.ID != "pending" || got[0].Of != JournalAckSettled {
		t.Fatalf("receipts after the pending take = %+v", got)
	}
	journalAppend(t, j, journalAck("pending", JournalAckSettled))
	if err := j.Rewrite(opts.Holds); err != nil {
		t.Fatal(err)
	}
	acked, rest := settledAcks(journalRead(t, opts.Path))
	if len(j.Receipts()) != 0 || len(rest) != 0 || !slices.Equal(acked, []string{"deferred", "late-marker", "pending"}) {
		t.Fatalf("durable acks did not release every marked delivery but its settled ack: %+v", j.Records())
	}
}

func TestJournalLateMarkerOwesReceiptOnceDurable(t *testing.T) {
	t.Parallel()
	sink := &journalStore{}
	j := journalOpen(t, JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink})
	journalAppend(t, j, journalCapable("late"), journalRow(JournalTake, "late"))
	if got := j.Receipts(); len(got) != 0 {
		t.Fatalf("a direct take owes a receipt from its capability alone: %+v", got)
	}
	sink.mu.Lock()
	sink.failure = errors.New("store unavailable")
	sink.mu.Unlock()
	if err := j.Append(journalRow(JournalOwed, "late")); !errors.Is(err, ErrJournalUnconfirmed) {
		t.Fatalf("marker with the store down = %v", err)
	}
	if got := j.Receipts(); len(got) != 0 {
		t.Fatalf("a marker that is not durable made a receipt owed: %+v", got)
	}
	sink.mu.Lock()
	sink.failure = nil
	sink.mu.Unlock()
	if err := j.Flush(); err != nil {
		t.Fatal(err)
	}
	want := []JournalReceipt{{Attempt: JournalAttempt{ID: "late", UUID: "attempt-late"}, Of: JournalAckSettled}}
	if got := j.Receipts(); !reflect.DeepEqual(got, want) {
		t.Fatalf("receipts after the durable marker = %+v, want %+v", got, want)
	}
	if err := j.Rewrite(func(JournalAttempt) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	if got := len(j.Records()); got != 3 {
		t.Fatalf("the rewrite retired a take whose late receipt is owed: %d records left", got)
	}
}

func TestJournalReceiptRequiresStoreDurabilityForTakeAndAck(t *testing.T) {
	t.Parallel()
	sink := &journalStore{}
	j := journalOpen(t, JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink})
	frame := journalFrame("marked")
	frame.ReceiptRequired = true
	journalAppend(t, j, frame, journalRow(JournalUndecided, "marked"))
	fail := func(err error) {
		sink.mu.Lock()
		sink.failure = err
		sink.mu.Unlock()
	}
	fail(errors.New("store unavailable"))
	if err := j.Append(journalRow(JournalTake, "marked")); !errors.Is(err, ErrJournalUnconfirmed) {
		t.Fatalf("append with store down = %v", err)
	}
	if got := j.Receipts(); len(got) != 0 {
		t.Fatalf("an unconfirmed take produced a settled receipt: %+v", got)
	}
	fail(nil)
	if err := j.Flush(); err != nil {
		t.Fatal(err)
	}
	want := []JournalReceipt{{Attempt: JournalAttempt{ID: "marked", UUID: "attempt-marked"}, Of: JournalAckSettled}}
	if got := j.Receipts(); !reflect.DeepEqual(got, want) {
		t.Fatalf("confirmed take receipts = %+v, want %+v", got, want)
	}
	ack := journalRow(JournalAck, "marked")
	ack.Of = JournalAckSettled
	fail(errors.New("store unavailable"))
	if err := j.Append(ack); !errors.Is(err, ErrJournalUnconfirmed) {
		t.Fatalf("ack with store down = %v", err)
	}
	if got := j.Receipts(); !reflect.DeepEqual(got, want) {
		t.Fatalf("an ack that was not durable released a receipt: %+v", got)
	}
	if err := j.Rewrite(func(JournalAttempt) (bool, error) { return true, nil }); !errors.Is(err, ErrJournalUnconfirmed) {
		t.Fatalf("rewrite with an unconfirmed ack = %v", err)
	}
	fail(nil)
	if err := j.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := j.Receipts(); len(got) != 0 {
		t.Fatalf("durable ack left receipts: %+v", got)
	}
	if err := j.Rewrite(func(JournalAttempt) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	if got := j.Records(); len(got) != 1 || got[0].Kind != JournalAck || got[0].Of != JournalAckSettled {
		t.Fatalf("durable ack did not release the settled records but itself, which answers a redelivery: %+v", got)
	}
}

func TestJournalFailedReadKeepsEvenDecidedRecords(t *testing.T) {
	t.Parallel()
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session")}
	j := journalOpen(t, opts)
	decision := journalRow(JournalDecided, "decided")
	decision.Outcome, decision.RowFound = JournalOutcomeTaken, true
	journalAppend(t, j, journalFrame("decided"), decision)
	readFailed := errors.New("transcript read failed")
	err := j.Rewrite(func(JournalAttempt) (bool, error) { return false, readFailed })
	if !errors.Is(err, readFailed) || len(journalRead(t, opts.Path)) != 2 {
		t.Fatalf("a failed read dropped a decided delivery: error=%v records=%+v", err, j.Records())
	}
}

func TestJournalStoreStaysBoundedToTheKeptRecords(t *testing.T) {
	t.Parallel()
	sink := &journalStore{}
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink, Holds: func(a JournalAttempt) (bool, error) {
		return a.ID[0] != 'k', nil
	}}
	j := journalOpen(t, opts)
	most := 0
	for batch := range 12 {
		var rows []JournalRecord
		for i := range 50 {
			id := fmt.Sprintf("settled-%d", batch*50+i)
			if i%10 == 0 {
				id = fmt.Sprintf("kept-%d", batch*50+i)
			}
			rows = append(rows, journalFrame(id), journalRow(JournalTake, id))
		}
		journalAppend(t, j, rows...)
		most = max(most, len(sink.stored(t)))
	}
	if most >= 2*60+256+100 {
		t.Fatalf("the store held %d records, past the kept set and one rewrite's span", most)
	}
	if err := j.Rewrite(opts.Holds); err != nil {
		t.Fatal(err)
	}
	stored, err := sink.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	local, err := os.ReadFile(opts.Path)
	if err != nil {
		t.Fatal(err)
	}
	file := journalRead(t, opts.Path)
	if !bytes.Equal(stored, local) || len(file) != 2*60+1 || file[2*60].Kind != JournalCheckpoint {
		t.Fatalf("after the rewrite the store holds %d bytes and the file %d records; want both the 120 kept lines and one checkpoint", len(stored), len(file))
	}
	journalAppend(t, j, journalFrame("kept-after"))
	if got := sink.stored(t); got[len(got)-1].ID != "kept-after" || got[len(got)-1].Seq <= file[2*60].Seq {
		t.Fatalf("the store did not take the next record above the checkpoint: %+v", got[len(got)-1])
	}
}

// A rewrite keeps, in the transcript_read record it keeps, the event id of each hand-over it drops
// of a line that names no Dispatch message, at that hand-over's time, and each id an earlier such
// record kept, while Envoy may still store a copy of its frame: its stream's 72 hours and its kept
// lane's 3 hours from the hand-over (droppedLive). An id past that goes at the next rewrite, also
// one that drops no record. A person's Send's hand-over leaves no id: Dispatch's time of its
// message, which every copy of its frame carries, proves its line new or not. A rewrite that keeps
// no such id lets a later bridge read a copy of a dropped hand-over as new by its stored time.
func TestARewriteKeepsTheEventIDOfEachHandoverItDropsWhileEnvoyMayStoreItAgain(t *testing.T) {
	t.Parallel()
	fresh := JournalDropped{ID: "evt-fresh", At: time.Now().Add(-time.Hour).UTC()}
	past := JournalDropped{ID: "evt-past", At: time.Now().Add(-deliveryDuplicateWindow - keptRoleWindowMax - time.Minute).UTC()}
	reads := func(path string) []JournalRecord {
		return slices.DeleteFunc(journalRead(t, path), func(r JournalRecord) bool { return r.Kind != JournalTranscriptRead })
	}
	same := func(got, want []JournalDropped) bool {
		return slices.EqualFunc(got, want, func(x, y JournalDropped) bool { return x.ID == y.ID && x.At.Equal(y.At) })
	}

	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Holds: func(a JournalAttempt) (bool, error) {
		return a.ID != "kept", nil
	}}
	j := journalOpen(t, opts)
	send := journalFrame("dispatch-send")
	send.DispatchMessageID = "dispatch-send"
	journalAppend(t, j, JournalRecord{Kind: JournalTranscriptRead, Rows: []string{"row-1"}, Dropped: []JournalDropped{past, fresh}},
		journalFrame("evt-agent"), journalRow(JournalTake, "evt-agent"), send, journalRow(JournalTake, "dispatch-send"), journalFrame("kept"),
		JournalRecord{Kind: JournalTranscriptRead, Rows: []string{"row-2"}})
	agent := j.Records()[slices.IndexFunc(j.Records(), func(r JournalRecord) bool { return r.Kind == JournalHandover && r.ID == "evt-agent" })]
	if err := j.Rewrite(opts.Holds); err != nil {
		t.Fatal(err)
	}
	want := []JournalDropped{fresh, {ID: "evt-agent", At: agent.At}}
	if got := reads(opts.Path); len(got) != 1 || !slices.Equal(got[0].Rows, []string{"row-2"}) || !same(got[0].Dropped, want) {
		t.Fatalf("the rewrite kept the transcript_read records %+v, want the newest alone, keeping %+v", got, want)
	}
	if kinds := journalKinds(journalRead(t, opts.Path)); !reflect.DeepEqual(kinds, []JournalKind{JournalHandover, JournalTranscriptRead}) {
		t.Fatalf("the rewrite kept %v, want the unsettled hand-over and the transcript_read record", kinds)
	}

	lapsed := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Holds: func(JournalAttempt) (bool, error) { return false, nil }}
	j = journalOpen(t, lapsed)
	journalAppend(t, j, journalFrame("kept"), JournalRecord{Kind: JournalTranscriptRead, Rows: []string{"row"}, Dropped: []JournalDropped{past, fresh}})
	if err := j.Rewrite(lapsed.Holds); err != nil {
		t.Fatal(err)
	}
	if got := reads(lapsed.Path); len(got) != 1 || !same(got[0].Dropped, []JournalDropped{fresh}) || len(journalRead(t, lapsed.Path)) != 2 {
		t.Fatalf("a rewrite that drops no record kept the transcript_read record %+v, want it without the id past Envoy's window", got)
	}
}

// The journal's own rewrites, each after the record of how far its read went (JournalOptions.Mark),
// keep the event ids of the agent hand-overs they drop, and a lapsed one goes, in a journal kept in
// a store, which refuses a line whose seq it holds with other bytes. Each rewrite keeps every kept
// line byte for byte under its seq and records the newest read again at the next seq with the ids,
// so after each the store holds exactly the file's lines, and no rewrite fails: the first drops an
// agent's and a person's settled hand-overs, the second another agent's, the third no hand-over,
// and only carries the ids onto its own read. A rewrite that writes the kept ids into the record it
// keeps, under that record's seq, is refused by the store and drops nothing.
func TestEveryRewriteLeavesTheStoreHoldingExactlyTheKeptLines(t *testing.T) {
	t.Parallel()
	fresh := JournalDropped{ID: "evt-fresh", At: time.Now().Add(-time.Hour).UTC()}
	past := JournalDropped{ID: "evt-past", At: time.Now().Add(-deliveryDuplicateWindow - keptRoleWindowMax - time.Minute).UTC()}
	sink := &journalStore{}
	var logged bytes.Buffer
	reads := 0
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink, rewriteEvery: 4, Log: log.New(&logged, "", 0),
		Holds: func(a JournalAttempt) (bool, error) { return !strings.HasPrefix(a.ID, "kept"), nil },
		Mark: func() (*JournalRecord, bool) {
			reads++
			return &JournalRecord{Kind: JournalTranscriptRead, Rows: []string{fmt.Sprintf("row-%d", reads)}}, true
		}}
	j := journalOpen(t, opts)
	handedOver := func(id string) time.Time {
		t.Helper()
		i := slices.IndexFunc(j.Records(), func(r JournalRecord) bool { return r.Kind == JournalHandover && r.ID == id })
		if i < 0 {
			t.Fatalf("the journal holds no hand-over of %s", id)
		}
		return j.Records()[i].At
	}
	rewritten := func(step string, frames, rows []string, want []JournalDropped) {
		t.Helper()
		if err := j.Flush(); err != nil {
			t.Fatal(err)
		}
		stored, err := sink.Load(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		local, err := os.ReadFile(opts.Path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(stored, local) {
			t.Fatalf("%s: the store holds\n%s\nthe file\n%s", step, stored, local)
		}
		file := journalRead(t, opts.Path)
		var kept []string
		for i, r := range file {
			if i > 0 && r.Seq <= file[i-1].Seq {
				t.Fatalf("%s: seq %d follows seq %d", step, r.Seq, file[i-1].Seq)
			}
			if i < len(file)-1 {
				kept = append(kept, r.ID)
			}
		}
		read := file[len(file)-1]
		if !slices.Equal(kept, frames) || read.Kind != JournalTranscriptRead || !slices.Equal(read.Rows, rows) ||
			!slices.EqualFunc(read.Dropped, want, func(x, y JournalDropped) bool { return x.ID == y.ID && x.At.Equal(y.At) }) {
			t.Fatalf("%s: the file holds %+v, want the hand-overs %v and then the read of %v keeping %+v", step, file, frames, rows, want)
		}
		if strings.Contains(logged.String(), "rewrite of the journal failed") {
			t.Fatalf("%s: a rewrite failed: %s", step, logged.String())
		}
	}

	send := journalFrame("dispatch-1")
	send.DispatchMessageID = "dispatch-1"
	journalAppend(t, j, JournalRecord{Kind: JournalTranscriptRead, Rows: []string{"row-0"}, Dropped: []JournalDropped{past, fresh}},
		journalFrame("evt-1"), journalRow(JournalTake, "evt-1"))
	first := handedOver("evt-1")
	journalAppend(t, j, send, journalRow(JournalTake, "dispatch-1"), journalFrame("kept-1"))
	rewritten("the first rewrite", []string{"kept-1"}, []string{"row-1"}, []JournalDropped{fresh, {ID: "evt-1", At: first}})

	journalAppend(t, j, journalFrame("evt-2"), journalRow(JournalTake, "evt-2"))
	second := handedOver("evt-2")
	journalAppend(t, j, journalFrame("kept-2"), journalFrame("kept-3"))
	rewritten("the second rewrite", []string{"kept-1", "kept-2", "kept-3"}, []string{"row-2"},
		[]JournalDropped{fresh, {ID: "evt-1", At: first}, {ID: "evt-2", At: second}})

	journalAppend(t, j, journalFrame("kept-4"), journalFrame("kept-5"), journalFrame("kept-6"), journalFrame("kept-7"))
	rewritten("a rewrite that drops no hand-over", []string{"kept-1", "kept-2", "kept-3", "kept-4", "kept-5", "kept-6", "kept-7"},
		[]string{"row-3"}, []JournalDropped{fresh, {ID: "evt-1", At: first}, {ID: "evt-2", At: second}})
}

func TestJournalFailedStoreReplaceDropsNothing(t *testing.T) {
	t.Parallel()
	sink := &journalStore{}
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink}
	j := journalOpen(t, opts)
	journalAppend(t, j, journalFrame("kept"), journalRow(JournalOwed, "kept"), journalFrame("settled"), journalRow(JournalTake, "settled"))
	local, err := os.ReadFile(opts.Path)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := sink.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	failed := errors.New("store unavailable")
	sink.mu.Lock()
	sink.replaceFailure = failed
	sink.mu.Unlock()
	holds := func(a JournalAttempt) (bool, error) { return a.ID == "settled", nil }
	if err := j.Rewrite(holds); !errors.Is(err, failed) {
		t.Fatalf("a rewrite whose store replace failed returned %v", err)
	}
	nowLocal, _ := os.ReadFile(opts.Path)
	nowStored, _ := sink.Load(context.Background())
	if !bytes.Equal(nowLocal, local) || !bytes.Equal(nowStored, stored) || len(j.Records()) != 4 {
		t.Fatalf("a failed store replace dropped records: file %q, store %q", nowLocal, nowStored)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	opts.Holds = holds
	if _, err := OpenJournal(context.Background(), opts); !errors.Is(err, failed) {
		t.Fatalf("an open whose store replace failed returned %v", err)
	}
	if nowLocal, _ := os.ReadFile(opts.Path); !bytes.Equal(nowLocal, local) {
		t.Fatalf("a failed open dropped records from the file: %q", nowLocal)
	}
	sink.mu.Lock()
	sink.replaceFailure = nil
	sink.mu.Unlock()
	j = journalOpen(t, opts)
	if got := journalKinds(sink.stored(t)); !reflect.DeepEqual(got, []JournalKind{JournalHandover, JournalOwed, JournalCheckpoint}) || len(journalRead(t, opts.Path)) != 3 {
		t.Fatalf("the rewrite after the store came back left the store with %v", got)
	}
}

// A rewrite of the journal's own that its store refuses drops nothing: the file keeps every line it
// held, the store keeps its own, and both stay one copy of the journal. No caller waits on such a
// rewrite, so the journal logs the refusal, once, with the store's own words; a later append goes
// on at the next seq. A journal that says nothing of a refused rewrite hides a journal that has
// stopped compacting.
func TestARewriteTheStoreRefusesIsLoggedAndLeavesTheFileAsItWas(t *testing.T) {
	t.Parallel()
	refused := errors.New("the store refused the replace")
	sink := &journalStore{}
	var logged bytes.Buffer
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink, rewriteEvery: 3, Log: log.New(&logged, "", 0),
		Holds: func(a JournalAttempt) (bool, error) { return a.ID == "settled", nil }}
	j := journalOpen(t, opts)
	sink.mu.Lock()
	sink.replaceFailure = refused
	sink.mu.Unlock()
	journalAppend(t, j, journalFrame("kept"), journalFrame("settled"), journalRow(JournalTake, "settled"))
	if err := j.Flush(); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(logged.String(), refused.Error()); n != 1 || !strings.Contains(logged.String(), "rewrite of the journal failed") {
		t.Fatalf("the journal logged %q, want the refused rewrite once, with the store's words", logged.String())
	}
	local, err := os.ReadFile(opts.Path)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := sink.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if kinds := journalKinds(journalRead(t, opts.Path)); !bytes.Equal(local, stored) || !slices.Equal(kinds, []JournalKind{JournalHandover, JournalHandover, JournalTake}) {
		t.Fatalf("after the refused rewrite the file holds %v and %q, the store %q; want the three records appended, in both", kinds, local, stored)
	}
	// The refused rewrite's checkpoint took seq 4, which the store may hold (newEntry).
	journalAppend(t, j, journalFrame("after"))
	if got := j.Records(); len(got) != 4 || got[3].ID != "after" || got[3].Seq != 5 {
		t.Fatalf("records after the refused rewrite = %+v, want the later append at seq 5", got)
	}
}

func TestJournalCrashBetweenStoreReplaceAndRenameRestoresUnsettled(t *testing.T) {
	t.Parallel()
	sink := &journalStore{}
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink}
	j := journalOpen(t, opts)
	journalAppend(t, j, journalFrame("row-old"))
	if err := j.Rewrite(func(a JournalAttempt) (bool, error) { return a.ID == "row-old", nil }); err != nil {
		t.Fatal(err)
	}
	journalAppend(t, j, journalFrame("kept"), journalRow(JournalOwed, "kept"), journalFrame("unanswered"))
	for i := range 5 {
		id := fmt.Sprintf("row-%d", i)
		journalAppend(t, j, journalFrame(id), JournalRecord{Kind: JournalTake, ID: id, UUID: "attempt-" + id, Evidence: JournalEvidenceRow, RowFound: true})
	}
	want := j.Records()
	sink.mu.Lock()
	sink.replaceFailure, sink.replaceCommits = errors.New("killed after the store replace"), true
	sink.mu.Unlock()
	if err := j.Rewrite(func(a JournalAttempt) (bool, error) { return a.ID[0] == 'r', nil }); err == nil {
		t.Fatal("the rewrite reported success though the process died before the rename")
	}
	if got := journalKinds(sink.stored(t)); !reflect.DeepEqual(got, []JournalKind{JournalHandover, JournalOwed, JournalHandover, JournalCheckpoint}) {
		t.Fatalf("the store holds %v, want the 3 records the replace kept and its checkpoint", got)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	sink.mu.Lock()
	sink.replaceFailure, sink.replaceCommits = nil, false
	sink.mu.Unlock()
	opts.Holds = func(JournalAttempt) (bool, error) { return false, nil }
	j = journalOpen(t, opts)
	if got := j.Records(); !reflect.DeepEqual(got, want) {
		t.Fatalf("records after the restart = %+v, want every record the restored transcript leaves unsettled: %+v", got, want)
	}
	stored := sink.stored(t)
	if len(stored) != len(want)+1 || !reflect.DeepEqual(stored[:len(want)], want) || stored[len(want)].Kind != JournalCheckpoint {
		t.Fatalf("the store after the restart holds %+v, want %+v and the checkpoint", stored, want)
	}
	journalAppend(t, j, journalRow(JournalUndecided, "unanswered"))
	if got := j.Records(); got[len(got)-1].Seq <= stored[len(want)].Seq {
		t.Fatalf("the append after the restart took seq %d, not above the checkpoint %d", got[len(got)-1].Seq, stored[len(want)].Seq)
	}
}

func journalOnlyCheckpoint(records []JournalRecord) bool {
	return len(records) == 1 && records[0].Kind == JournalCheckpoint
}

func TestJournalReopenEmptyAfterCompactionNeverReusesASeq(t *testing.T) {
	t.Parallel()
	for _, withStore := range []bool{false, true} {
		t.Run(fmt.Sprintf("store=%t", withStore), func(t *testing.T) {
			t.Parallel()
			opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Holds: func(JournalAttempt) (bool, error) { return true, nil }}
			sink := &journalStore{}
			if withStore {
				opts.Sink = sink
			}
			var used uint64
			appendAbove := func(j *Journal, id string) {
				t.Helper()
				journalAppend(t, j, journalFrame(id), journalRow(JournalTake, id))
				got := j.Records()
				if first := got[len(got)-2].Seq; first <= used {
					t.Fatalf("%s took seq %d, not above every seq used before (%d)", id, first, used)
				}
				used = got[len(got)-1].Seq
			}
			j := journalOpen(t, opts)
			appendAbove(j, "one")
			appendAbove(j, "two")
			if err := j.Rewrite(opts.Holds); err != nil {
				t.Fatal(err)
			}
			file := journalRead(t, opts.Path)
			if !journalOnlyCheckpoint(file) || len(j.Records()) != 0 {
				t.Fatalf("after every delivery settled the file holds %+v", file)
			}
			used = file[0].Seq
			if withStore && !reflect.DeepEqual(sink.stored(t), file) {
				t.Fatalf("the store holds %+v, want the file's one checkpoint", sink.stored(t))
			}
			for _, id := range []string{"after-reopen", "after-second-reopen"} {
				if err := j.Close(); err != nil {
					t.Fatal(err)
				}
				j = journalOpen(t, opts)
				if file := journalRead(t, opts.Path); !journalOnlyCheckpoint(file) || file[0].Seq < used {
					t.Fatalf("the reopened journal holds %+v, want one checkpoint at or above seq %d", file, used)
				}
				used = journalRead(t, opts.Path)[0].Seq
				appendAbove(j, id)
			}
		})
	}
}

func TestJournalCrashBeforeLocalRenameNeverReusesASeq(t *testing.T) {
	t.Parallel()
	sink := &journalStore{}
	holds := func(a JournalAttempt) (bool, error) { return a.ID[0] == 's', nil }
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink, Holds: holds}
	j := journalOpen(t, opts)
	for _, id := range []string{"s1", "s2", "s3"} {
		journalAppend(t, j, journalFrame(id), journalRow(JournalTake, id))
	}
	local, err := os.ReadFile(opts.Path)
	if err != nil {
		t.Fatal(err)
	}
	sink.mu.Lock()
	sink.replaceFailure, sink.replaceCommits = errors.New("killed after the store replace"), true
	sink.mu.Unlock()
	if err := j.Rewrite(holds); err == nil {
		t.Fatal("the rewrite reported success though the process died before the rename")
	}
	stored := sink.stored(t)
	if !journalOnlyCheckpoint(stored) || stored[0].Seq <= 6 {
		t.Fatalf("the store holds %+v, want one checkpoint above seq 6", stored)
	}
	if now, _ := os.ReadFile(opts.Path); !bytes.Equal(now, local) {
		t.Fatalf("the file changed though its rename never ran: %q", now)
	}
	sink.mu.Lock()
	sink.replaceFailure, sink.replaceCommits = nil, false
	sink.mu.Unlock()
	journalAppend(t, j, journalFrame("kept"), journalRow(JournalOwed, "kept"))
	got := j.Records()
	if got[len(got)-2].Seq <= stored[0].Seq {
		t.Fatalf("the next append took seq %d, at or below the store's checkpoint %d", got[len(got)-2].Seq, stored[0].Seq)
	}
	top := got[len(got)-1].Seq
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j = journalOpen(t, opts)
	if got := journalKinds(j.Records()); !reflect.DeepEqual(got, []JournalKind{JournalHandover, JournalOwed}) {
		t.Fatalf("records after the restart = %v, want the kept delivery", got)
	}
	journalAppend(t, j, journalRow(JournalUndecided, "kept"))
	if got := j.Records(); got[len(got)-1].Seq <= top {
		t.Fatalf("the append after the restart took seq %d, not above %d", got[len(got)-1].Seq, top)
	}
}

func journalResponse(request uint64, toolUse bool) JournalRecord {
	data := []byte("shown words\n")
	return JournalRecord{Kind: JournalResponse, CaptureID: "capture", Request: request, Bytes: len(data), Data: data, ToolUse: toolUse, MessageID: "msg_probe_1"}
}

func TestJournalResponseSinceCountsOnlyItsCapturesResponsesAfterTheHandover(t *testing.T) {
	t.Parallel()
	after := journalOpen(t, JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session")})
	journalAppend(t, after, journalFrame("handed"), journalResponse(1, true))
	if forwarded, toolUse := after.ResponseSince("capture", after.Records()[0].Seq); !forwarded || !toolUse {
		t.Fatalf("a tool-use response after the handover: forwarded=%t toolUse=%t, want both", forwarded, toolUse)
	}
	if forwarded, toolUse := after.ResponseSince("another", after.Records()[0].Seq); forwarded || toolUse {
		t.Fatalf("another capture's response after the handover: forwarded=%t toolUse=%t, want neither", forwarded, toolUse)
	}
	before := journalOpen(t, JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session")})
	journalAppend(t, before, journalResponse(1, true), journalFrame("handed"))
	handover := before.Records()[1].Seq
	if forwarded, toolUse := before.ResponseSince("capture", handover); forwarded || toolUse {
		t.Fatalf("a response only before the handover: forwarded=%t toolUse=%t, want neither", forwarded, toolUse)
	}
	journalAppend(t, before, journalResponse(2, false))
	if forwarded, toolUse := before.ResponseSince("capture", handover); !forwarded || toolUse {
		t.Fatalf("a plain response after the handover beside a tool use before it: forwarded=%t toolUse=%t, want forwarded alone", forwarded, toolUse)
	}
}

func TestJournalResponseSinceSkipsAnUnconfirmedBatch(t *testing.T) {
	t.Parallel()
	sink := &journalStore{}
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink}
	j := journalOpen(t, opts)
	journalAppend(t, j, journalFrame("handed"))
	handover := j.Records()[0].Seq
	sink.mu.Lock()
	sink.failure = errors.New("store unavailable")
	sink.mu.Unlock()
	if err := j.Append(journalResponse(1, true)); !errors.Is(err, ErrJournalUnconfirmed) {
		t.Fatalf("a response with the store down = %v", err)
	}
	if forwarded, toolUse := j.ResponseSince("capture", handover); forwarded || toolUse {
		t.Fatalf("an unconfirmed response counted: forwarded=%t toolUse=%t", forwarded, toolUse)
	}
	sink.mu.Lock()
	sink.failure = nil
	sink.mu.Unlock()
	if err := j.Flush(); err != nil {
		t.Fatal(err)
	}
	if forwarded, toolUse := j.ResponseSince("capture", handover); !forwarded || !toolUse {
		t.Fatalf("the confirmed response did not count: forwarded=%t toolUse=%t", forwarded, toolUse)
	}
}

// journalLine is a record as a bridge reads it from a journal line.
func journalLine(t *testing.T, line string) JournalRecord {
	t.Helper()
	var record JournalRecord
	if err := json.Unmarshal([]byte(line), &record); err != nil {
		t.Fatal(err)
	}
	return record
}

// journalAuxiliary is the head record of the capture's answer to request, a call whose answer
// carries no model output, as the capture writes it.
func journalAuxiliary(t *testing.T, request uint64) JournalRecord {
	t.Helper()
	return journalLine(t, fmt.Sprintf(`{"kind":"response","capture_id":"capture","request":%d,"auxiliary":true}`, request))
}

// An auxiliary answer's record follows the handover and carries no model output, so ResponseSince
// counts it for nothing, also once the journal opens again from its file.
func TestJournalResponseSinceCountsNoAuxiliaryAnswerAlsoAfterAReopen(t *testing.T) {
	t.Parallel()
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session")}
	j := journalOpen(t, opts)
	journalAppend(t, j, journalFrame("handed"), journalAuxiliary(t, 1))
	handover := j.Records()[0].Seq
	if forwarded, toolUse := j.ResponseSince("capture", handover); forwarded || toolUse {
		t.Fatalf("an auxiliary answer after the handover: forwarded=%t toolUse=%t, want neither", forwarded, toolUse)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j = journalOpen(t, opts)
	if forwarded, toolUse := j.ResponseSince("capture", handover); forwarded || toolUse {
		t.Fatalf("an auxiliary answer after the handover, read again from the file: forwarded=%t toolUse=%t, want neither", forwarded, toolUse)
	}
}

// A response record without the auxiliary field is a model answer's, so it keeps the handover
// before it from a replay, and a rewrite keeps it.
func TestJournalResponseSinceCountsAResponseWithoutTheAuxiliaryMark(t *testing.T) {
	t.Parallel()
	holds := func(JournalAttempt) (bool, error) { return false, nil }
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Holds: holds}
	if err := os.MkdirAll(filepath.Dir(opts.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	records := `{"seq":1,"kind":"capture_start","at":"2026-01-01T00:00:00Z","capture_id":"capture"}` + "\n" +
		`{"seq":2,"kind":"handover","at":"2026-01-01T00:00:00Z","id":"x","uuid":"attempt-x","line":"eA==","capture_id":"capture"}` + "\n" +
		`{"seq":3,"kind":"response","at":"2026-01-01T00:00:01Z","request":1,"capture_id":"capture"}` + "\n"
	if err := os.WriteFile(opts.Path, []byte(records), 0o600); err != nil {
		t.Fatal(err)
	}
	j := journalOpen(t, opts)
	if forwarded, _ := j.ResponseSince("capture", 2); !forwarded {
		t.Fatal("a response without the auxiliary mark after the handover does not count as a model response")
	}
	if err := j.Rewrite(holds); err != nil {
		t.Fatal(err)
	}
	if forwarded, _ := j.ResponseSince("capture", 2); !forwarded {
		t.Fatal("a rewrite dropped the response without the auxiliary mark after an unsettled handover")
	}
}

// A rewrite keeps, after an unsettled handover, the first model answer's response record, which is
// what ResponseSince reads, whatever auxiliary answers come before it, and keeps none of theirs.
func TestJournalRewriteKeepsTheFirstModelAnswerAfterAnAuxiliaryOne(t *testing.T) {
	t.Parallel()
	holds := func(JournalAttempt) (bool, error) { return false, nil }
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Holds: holds}
	j := journalOpen(t, opts)
	frame := journalFrame("unsettled")
	frame.CaptureID = "capture"
	journalAppend(t, j, JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture"}, frame,
		journalAuxiliary(t, 1), journalResponse(2, false), journalAuxiliary(t, 3), journalResponse(4, true))
	handover := j.Records()[1].Seq
	if err := j.Rewrite(holds); err != nil {
		t.Fatal(err)
	}
	var requests []uint64
	for _, record := range journalRead(t, opts.Path) {
		if record.Kind == JournalResponse {
			requests = append(requests, record.Request)
		}
	}
	if !slices.Equal(requests, []uint64{2}) {
		t.Fatalf("responses kept = %v, want the first model answer's after the unsettled handover alone", requests)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if forwarded, _ := journalOpen(t, opts).ResponseSince("capture", handover); !forwarded {
		t.Fatal("after the rewrite and a restart no model response follows the unsettled handover")
	}
}

// A rewrite keeps, of the responses, the first one of its capture after an unsettled handover,
// which is all a restart reads of them (ResponseSince), and drops the others, before it and after.
func TestJournalRewriteKeepsTheFirstResponseAfterAnUnsettledHandover(t *testing.T) {
	t.Parallel()
	holds := func(a JournalAttempt) (bool, error) { return a.ID != "unsettled", nil }
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Holds: holds}
	j := journalOpen(t, opts)
	settledFrame, unsettledFrame := journalFrame("settled-first"), journalFrame("unsettled")
	settledFrame.CaptureID, unsettledFrame.CaptureID = "old-capture", "capture"
	journalAppend(t, j,
		JournalRecord{Kind: JournalCaptureStart, CaptureID: "old-capture"},
		journalResponse(1, true),
		settledFrame, journalResponse(2, true),
		JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture"},
		unsettledFrame, journalResponse(3, false),
		journalFrame("settled-later"), journalResponse(4, true),
	)
	unsettled := j.Records()[5].Seq
	if err := j.Rewrite(holds); err != nil {
		t.Fatal(err)
	}
	var captures []string
	for _, record := range journalRead(t, opts.Path) {
		if record.Kind == JournalCaptureStart {
			captures = append(captures, record.CaptureID)
		}
	}
	if !reflect.DeepEqual(captures, []string{"capture"}) {
		t.Fatalf("capture starts kept = %v, want only the unsettled handover's", captures)
	}
	if !j.CaptureStarted("capture", unsettled) {
		t.Fatal("the rewrite lost the capture start of an unsettled handover")
	}
	var requests []uint64
	for _, record := range journalRead(t, opts.Path) {
		if record.Kind == JournalResponse {
			requests = append(requests, record.Request)
		}
	}
	if !reflect.DeepEqual(requests, []uint64{3}) {
		t.Fatalf("responses kept = %v, want the first after the unsettled handover alone", requests)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j = journalOpen(t, opts)
	if forwarded, _ := j.ResponseSince("capture", unsettled); !forwarded {
		t.Fatal("after the rewrite and a restart no response follows the unsettled handover")
	}
	decided := journalRow(JournalDecided, "unsettled")
	decided.Outcome, decided.RowFound = JournalOutcomeTaken, true
	journalAppend(t, j, decided)
	if err := j.Rewrite(holds); err != nil {
		t.Fatal(err)
	}
	got := journalRead(t, opts.Path)
	if len(got) != 2 || got[0].Kind != JournalCaptureStart || got[0].CaptureID != "capture" || got[1].Kind != JournalCheckpoint {
		t.Fatalf("once the delivery settled the file holds %+v, want the newest capture start and the checkpoint", got)
	}
}

// The capture outlives the deliveries it serves: a rewrite between a settled hand-over and the
// next one keeps its start, or the next hand-over would name a capture with no durable start and
// a kill would leave it undecided rather than replayed.
func TestJournalRewriteKeepsTheRunningCapturesStart(t *testing.T) {
	t.Parallel()
	sink := &journalStore{}
	holds := func(a JournalAttempt) (bool, error) { return a.ID == "settled", nil }
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink, Holds: holds}
	j := journalOpen(t, opts)
	settled, next := journalFrame("settled"), journalFrame("next")
	settled.CaptureID, next.CaptureID = "capture", "capture"
	journalAppend(t, j, JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture"}, settled, journalResponse(1, true))
	if err := j.Rewrite(holds); err != nil {
		t.Fatal(err)
	}
	journalAppend(t, j, next)
	records := j.Records()
	handover := records[len(records)-1].Seq
	if !j.CaptureStarted("capture", handover) {
		t.Fatalf("after the rewrite the journal holds %+v, with no capture start before the next hand-over", records)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := journalOpen(t, opts)
	if !reopened.CaptureStarted("capture", handover) {
		t.Fatal("a reopened journal lost the running capture's start")
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	local, err := os.ReadFile(opts.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(opts.Path); err != nil {
		t.Fatal(err)
	}
	if !journalOpen(t, opts).CaptureStarted("capture", handover) {
		t.Fatalf("a journal restored from the store lost the running capture's start; the local file held %s", local)
	}
}

func TestJournalResponseDataSurvivesLocalAndStoreRestore(t *testing.T) {
	t.Parallel()
	sink := &journalStore{}
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink}
	j := journalOpen(t, opts)
	data := []byte("{\"type\":\"content_block_delta\",\"delta\":{\"text\":\"already shown\"}}\n\x00\xff\r\n")
	response := JournalRecord{Kind: JournalResponse, CaptureID: "capture", Request: 1, Bytes: len(data), Data: data, Final: true}
	journalAppend(t, j, JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture"}, journalFrame("handed"), response)
	check := func(where string) {
		t.Helper()
		got := j.Records()
		if len(got) != 3 || got[2].Kind != JournalResponse || !bytes.Equal(got[2].Data, data) || got[2].Bytes != len(data) || !got[2].Final {
			t.Fatalf("after %s the response is %+v, want its exact bytes", where, got[len(got)-1])
		}
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j = journalOpen(t, opts)
	check("a restart on the local file")
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Dir(opts.Path)); err != nil {
		t.Fatal(err)
	}
	j = journalOpen(t, opts)
	check("a restore from the store")
}

func TestJournalCaptureStartIsThePositiveWitness(t *testing.T) {
	t.Parallel()
	sink := &journalStore{}
	j := journalOpen(t, JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink})
	frame := journalFrame("handed")
	frame.CaptureID = "capture"
	journalAppend(t, j, JournalRecord{Kind: JournalCaptureStart, CaptureID: "another"}, frame, JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture"})
	handover := j.Records()[1].Seq
	if j.CaptureStarted("capture", handover) {
		t.Fatal("a capture start after the handover, or of another capture, counted as its witness")
	}
	if forwarded, _ := j.ResponseSince("capture", handover); forwarded {
		t.Fatal("a response was counted where none was appended")
	}
	covered := journalFrame("covered")
	covered.CaptureID = "capture"
	journalAppend(t, j, covered)
	coveredSeq := j.Records()[3].Seq
	if !j.CaptureStarted("capture", coveredSeq) {
		t.Fatal("the durable capture start before the handover was not found")
	}
	if forwarded, toolUse := j.ResponseSince("capture", coveredSeq); forwarded || toolUse {
		t.Fatalf("with the capture started and no response after the handover: forwarded=%t toolUse=%t, want neither", forwarded, toolUse)
	}
	sink.mu.Lock()
	sink.failure = errors.New("store unavailable")
	sink.mu.Unlock()
	if err := j.Append(JournalRecord{Kind: JournalCaptureStart, CaptureID: "unconfirmed"}); !errors.Is(err, ErrJournalUnconfirmed) {
		t.Fatalf("a capture start with the store down = %v", err)
	}
	if j.CaptureStarted("unconfirmed", ^uint64(0)) {
		t.Fatal("an unconfirmed capture start counted as a witness")
	}
}

func TestJournalResponseLineFormat(t *testing.T) {
	t.Parallel()
	path := claudelaunch.JournalPath(t.TempDir(), "session")
	j := journalOpen(t, JournalOptions{Path: path})
	final := JournalRecord{Kind: JournalResponse, CaptureID: "capture", Request: 7, Bytes: 4, Data: []byte("hi\n\x00"), ToolUse: true, MessageID: "msg_probe_1", Final: true}
	empty := JournalRecord{Kind: JournalResponse, CaptureID: "capture", Request: 8}
	journalAppend(t, j, JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture"}, final, empty)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSuffix(data, []byte{'\n'}), []byte{'\n'})
	if len(lines) != 3 {
		t.Fatalf("want three lines, got %q", data)
	}
	for i, suffix := range []string{
		`"kind":"capture_start","at":`,
		`"message_id":"msg_probe_1","request":7,"bytes":4,"tool_use":true,"final":true,"data":"aGkKAA==","capture_id":"capture"}`,
		`"request":8,"capture_id":"capture"}`,
	} {
		if i == 0 {
			if !bytes.Contains(lines[0], []byte(suffix)) || !bytes.HasSuffix(lines[0], []byte(`"capture_id":"capture"}`)) {
				t.Fatalf("capture start line = %s", lines[0])
			}
			continue
		}
		if !bytes.HasSuffix(lines[i], []byte(suffix)) {
			t.Fatalf("line %d = %s, want suffix %s", i+1, lines[i], suffix)
		}
	}
}

func TestJournalLineFormat(t *testing.T) {
	t.Parallel()
	path := claudelaunch.JournalPath(t.TempDir(), "session")
	j := journalOpen(t, JournalOptions{Path: path})
	frame := journalFrame("format")
	frame.ReceiptRequired = true
	journalAppend(t, j, frame)
	journalAppend(t, j, JournalRecord{Kind: JournalTake, ID: "format", UUID: "attempt-format", Evidence: JournalEvidenceEcho})
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSuffix(data, []byte{'\n'}), []byte{'\n'})
	if len(lines) != 2 {
		t.Fatalf("want one object per line, got %q", data)
	}
	for i, prefix := range []string{`{"seq":1,"kind":"handover","at":"`, `{"seq":2,"kind":"take","at":"`} {
		if !bytes.HasPrefix(lines[i], []byte(prefix)) {
			t.Fatalf("line %d = %s, want prefix %s", i+1, lines[i], prefix)
		}
		var fields map[string]any
		if err := json.Unmarshal(lines[i], &fields); err != nil {
			t.Fatal(err)
		}
		if _, err := time.Parse(time.RFC3339, fields["at"].(string)); err != nil {
			t.Fatalf("line %d's at is not RFC 3339: %v", i+1, err)
		}
	}
	if !bytes.HasSuffix(lines[0], []byte(`"id":"format","uuid":"attempt-format","line":"c3RkaW4gZm9ybWF0Cg==","receipt_required":true}`)) {
		t.Fatalf("handover fields = %s", lines[0])
	}
	if !bytes.HasSuffix(lines[1], []byte(`"id":"format","uuid":"attempt-format","evidence":"echo"}`)) {
		t.Fatalf("take fields = %s", lines[1])
	}
}

func TestJournalHandoverProcessFieldsRoundTrip(t *testing.T) {
	t.Parallel()
	path := claudelaunch.JournalPath(t.TempDir(), "session")
	j := journalOpen(t, JournalOptions{Path: path})
	frame := journalFrame("process")
	frame.ClaudePID, frame.ClaudeStart, frame.ClaudeVersion = 4242, "8a2c1f0e-boot:123456789", "2.1.311"
	journalAppend(t, j, frame, journalFrame("plain"))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSuffix(data, []byte{'\n'}), []byte{'\n'})
	want := `"line":"c3RkaW4gcHJvY2Vzcwo=","claude_pid":4242,"claude_start":"8a2c1f0e-boot:123456789","claude_version":"2.1.311"}`
	if len(lines) != 2 || !bytes.HasSuffix(lines[0], []byte(want)) {
		t.Fatalf("handover line = %s, want suffix %s", lines[0], want)
	}
	if !bytes.HasSuffix(lines[1], []byte(`"line":"c3RkaW4gcGxhaW4K"}`)) {
		t.Fatalf("a handover with no process fields wrote some: %s", lines[1])
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j = journalOpen(t, JournalOptions{Path: path})
	got := j.Records()[0]
	if got.ClaudePID != 4242 || got.ClaudeStart != frame.ClaudeStart || got.ClaudeVersion != frame.ClaudeVersion {
		t.Fatalf("process fields after a reopen = %+v", got)
	}
}

func TestJournalWrongInputRejectedWithoutConsumingSequence(t *testing.T) {
	t.Parallel()
	j := journalOpen(t, JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session")})
	for _, bad := range []JournalRecord{
		{Kind: "not-a-record", ID: "id", UUID: "uuid"},
		{Kind: JournalHandover, ID: "id", UUID: "uuid"},
		{Kind: JournalTake, ID: "id"},
		{Kind: JournalOutput},
		{Kind: JournalOutput, Handovers: []JournalAttempt{{UUID: "uuid"}}},
		{Kind: JournalRefused, ID: "id", UUID: "uuid"},
		{Kind: JournalAck, ID: "id", UUID: "uuid", Of: JournalAckRefused},
		{Kind: JournalAck, ID: "id", UUID: "uuid", Of: JournalAckSettled, Count: 1},
		{Kind: JournalAck, ID: "id", UUID: "uuid", Of: "written"},
		{Kind: JournalAck, ID: "id", UUID: "uuid", Of: JournalAckTaken, Count: 1},
		{Kind: JournalCheckpoint},
		{Kind: JournalResponse, Request: 1, Bytes: -1},
		{Kind: JournalResponse, Request: 1, Bytes: 2, Data: []byte("x")},
		{Kind: JournalResponse, Data: []byte("x"), Bytes: 1},
		{Kind: JournalCaptureStart},
	} {
		if err := j.Append(journalFrame("valid"), bad); err == nil {
			t.Fatalf("an invalid record was accepted: %+v", bad)
		}
	}
	journalAppend(t, j, journalFrame("valid"))
	if got := j.Records(); len(got) != 1 || got[0].Seq != 1 {
		t.Fatalf("invalid input wrote records or took a seq: %+v", got)
	}
}

type journalHeld struct {
	release chan struct{}
	once    *sync.Once
}

func (h journalHeld) free() { h.once.Do(func() { close(h.release) }) }

// journalHeldOrAnswer waits for the next held sync, and fails the test where the append answers
// first, which only an append that skipped its sync can do.
func journalHeldOrAnswer(t *testing.T, held <-chan journalHeld, answer <-chan error) journalHeld {
	t.Helper()
	type result struct {
		held journalHeld
		err  error
		done bool
	}
	ch := make(chan result, 1)
	go func() {
		select {
		case h := <-held:
			ch <- result{held: h}
		case err := <-answer:
			ch <- result{err: err, done: true}
		}
	}()
	r := testwait.Receive(t, "a held sync or the append's answer", ch)
	if r.done {
		t.Fatalf("the append answered without a sync: %v", r.err)
	}
	return r.held
}

// journalFiles is the journal's writer under the test: it can hold or fail a sync, hold the sync
// of a batch whose bytes holdOf answers true for, fail once the sync of a batch whose bytes hold
// failSyncOf, fail every sync while failing is set, and restore drops every byte each open file
// holds past its last completed sync, as a restored disk does.
type journalFiles struct {
	mu         sync.Mutex
	files      []*journalTestFile
	held       chan journalHeld
	parked     []journalHeld
	hold       bool
	holdReads  bool
	holdOf     func(unsynced []byte) bool
	failSync   error
	failSyncOf string
	failedOf   bool
	failing    error
	completed  int
	tempModes  []os.FileMode
}

// failSyncs has every later sync fail with err, no later one held, as a disk that refuses each
// sync does, or, where err is nil, sync again.
func (fs *journalFiles) failSyncs(err error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.failing, fs.hold = err, false
}

// failedOnce is whether the sync of a batch holding failSyncOf has failed.
func (fs *journalFiles) failedOnce() bool {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.failedOf
}

type journalTestFile struct {
	*os.File
	owner  *journalFiles
	synced int64
	dead   bool
	closed bool
}

func (fs *journalFiles) open(name string, flag int, perm os.FileMode) (journalFile, error) {
	file, err := os.OpenFile(name, flag, perm&^0o111)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	f := &journalTestFile{File: file, owner: fs, synced: info.Size()}
	fs.files = append(fs.files, f)
	if flag&os.O_EXCL != 0 {
		fs.tempModes = append(fs.tempModes, info.Mode().Perm())
	}
	return f, nil
}

// holdSyncs makes each later sync wait until the test frees it, and frees every one still
// waiting when the test ends, so a test that fails during a hold still closes its journal. The
// sync of a batch of transcript_read records alone is not held: the bridge appends one once its
// first read of the transcript ends, before it hands over the frame that read waited for, and the
// tests that hold syncs free them by the records of frames.
func (fs *journalFiles) holdSyncs(t *testing.T) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.hold, fs.held = true, make(chan journalHeld, 8)
	t.Cleanup(func() {
		fs.mu.Lock()
		fs.hold = false
		parked := fs.parked
		fs.mu.Unlock()
		for _, h := range parked {
			h.free()
		}
	})
}

// holdEverySync is holdSyncs holding the sync of a batch of transcript_read records too.
func (fs *journalFiles) holdEverySync(t *testing.T) {
	fs.holdSyncs(t)
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.holdReads = true
}

// holdSyncsOf makes each later sync whose unsynced bytes holds answers true for wait until the test
// frees it, sends each such sync on the channel it answers, and frees every one still waiting when
// the test ends.
func (fs *journalFiles) holdSyncsOf(t *testing.T, holds func(unsynced []byte) bool) <-chan journalHeld {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.holdOf, fs.held = holds, make(chan journalHeld, 8)
	t.Cleanup(func() {
		fs.mu.Lock()
		fs.holdOf = nil
		parked := fs.parked
		fs.mu.Unlock()
		for _, h := range parked {
			h.free()
		}
	})
	return fs.held
}

func (f *journalTestFile) WriteAt(p []byte, off int64) (int, error) {
	f.owner.mu.Lock()
	defer f.owner.mu.Unlock()
	if f.dead {
		return 0, errors.New("the file was restored")
	}
	return f.File.WriteAt(p, off)
}

func (f *journalTestFile) Truncate(n int64) error {
	f.owner.mu.Lock()
	defer f.owner.mu.Unlock()
	if f.dead {
		return errors.New("the file was restored")
	}
	return f.File.Truncate(n)
}

func (f *journalTestFile) Sync() error {
	fs := f.owner
	fs.mu.Lock()
	var h journalHeld
	if fs.hold && (fs.holdReads || !f.readRecordAlone()) || fs.holdOf != nil && fs.holdOf(f.unsynced()) {
		h = journalHeld{release: make(chan struct{}), once: &sync.Once{}}
		fs.parked = append(fs.parked, h)
	}
	held := fs.held
	fs.mu.Unlock()
	if h.release != nil {
		held <- h
		<-h.release
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if f.dead {
		return errors.New("the sync was cut by the restore")
	}
	if fs.failing != nil {
		return fs.failing
	}
	if fs.failSync != nil {
		err := fs.failSync
		fs.failSync = nil
		return err
	}
	// Through the handle: a rewrite's file was renamed after it was opened, so its name is gone.
	if fs.failSyncOf != "" && bytes.Contains(f.unsynced(), []byte(fs.failSyncOf)) {
		fs.failSyncOf, fs.failedOf = "", true
		return errors.New("the disk refused the sync")
	}
	if err := f.File.Sync(); err != nil {
		return err
	}
	info, err := f.File.Stat()
	if err != nil {
		return err
	}
	f.synced = info.Size()
	fs.completed++
	return nil
}

// readRecordAlone is whether the bytes f's next sync makes durable are transcript_read records
// alone. The caller holds the owner's lock.
func (f *journalTestFile) readRecordAlone() bool {
	entries, err := parseJournal(f.unsynced())
	return err == nil && len(entries) > 0 && !slices.ContainsFunc(entries, func(e journalEntry) bool {
		return e.record.Kind != JournalTranscriptRead
	})
}

// unsynced is what f holds past its last completed sync, read through its handle. The caller holds
// the owner's lock.
func (f *journalTestFile) unsynced() []byte {
	info, err := f.File.Stat()
	if err != nil || info.Size() <= f.synced {
		return nil
	}
	data := make([]byte, info.Size()-f.synced)
	if _, err := f.File.ReadAt(data, f.synced); err != nil {
		return nil
	}
	return data
}

func (f *journalTestFile) Close() error {
	f.owner.mu.Lock()
	defer f.owner.mu.Unlock()
	if f.closed {
		return nil
	}
	f.closed = true
	return f.File.Close()
}

func (fs *journalFiles) restore(t *testing.T) {
	t.Helper()
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for _, f := range fs.files {
		if f.closed {
			continue
		}
		if err := f.File.Truncate(f.synced); err != nil {
			t.Fatal(err)
		}
		f.dead = true
	}
}

// journalStore is the launcher's store as the journal relies on it: it holds each record once,
// by seq; it skips a record it holds already, refusing one that differs, and refuses a record
// whose seq is not above every seq it holds; Replace makes it hold exactly the lines given, in
// rising seq order, refusing a line whose seq it holds with other bytes, as
// ompsessions.JournalStore does.
type journalStore struct {
	mu              sync.Mutex
	held            map[uint64][]byte
	calls           [][]byte
	failure         error
	commitOnFailure bool
	replaceFailure  error
	replaceCommits  bool
}

func journalStoreLines(data []byte) (map[uint64][]byte, []uint64, error) {
	lines := make(map[uint64][]byte)
	var order []uint64
	for _, line := range bytes.SplitAfter(data, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var record JournalRecord
		if err := json.Unmarshal(line, &record); err != nil {
			return nil, nil, err
		}
		lines[record.Seq] = bytes.Clone(line)
		order = append(order, record.Seq)
	}
	return lines, order, nil
}

func (s *journalStore) highest() uint64 {
	var top uint64
	for seq := range s.held {
		top = max(top, seq)
	}
	return top
}

func (s *journalStore) Append(_ context.Context, batch []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, bytes.Clone(batch))
	if s.failure != nil && !s.commitOnFailure {
		return s.failure
	}
	lines, order, err := journalStoreLines(batch)
	if err != nil {
		return err
	}
	top := s.highest()
	for _, seq := range order {
		if held, ok := s.held[seq]; ok {
			if !bytes.Equal(held, lines[seq]) {
				return fmt.Errorf("seq %d sent again with other content", seq)
			}
			continue
		}
		if seq <= top {
			return fmt.Errorf("seq %d lands behind seq %d", seq, top)
		}
		top = seq
	}
	if s.held == nil {
		s.held = make(map[uint64][]byte)
	}
	for seq, line := range lines {
		s.held[seq] = line
	}
	return s.failure
}

func (s *journalStore) Replace(_ context.Context, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.replaceFailure != nil && !s.replaceCommits {
		return s.replaceFailure
	}
	lines, order, err := journalStoreLines(data)
	if err != nil {
		return err
	}
	for i := 1; i < len(order); i++ {
		if order[i] <= order[i-1] {
			return fmt.Errorf("replace put seq %d after seq %d", order[i], order[i-1])
		}
	}
	for seq, line := range lines {
		if held, ok := s.held[seq]; ok && !bytes.Equal(held, line) {
			return fmt.Errorf("replace rewrote seq %d", seq)
		}
	}
	s.held = lines
	return s.replaceFailure
}

func (s *journalStore) Load(context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	seqs := slices.Sorted(maps.Keys(s.held))
	var data []byte
	for _, seq := range seqs {
		data = append(data, s.held[seq]...)
	}
	return data, nil
}

func (s *journalStore) stored(t *testing.T) []JournalRecord {
	t.Helper()
	data, err := s.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var records []JournalRecord
	for _, line := range bytes.SplitAfter(data, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var record JournalRecord
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	return records
}

func (s *journalStore) snapshot() [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls := make([][]byte, len(s.calls))
	for i, call := range s.calls {
		calls[i] = bytes.Clone(call)
	}
	return calls
}

// takenTurn is the records of one Send Claude Code took by its echo in a turn of capture: its
// handover, its take, its turn's output and two responses, and the seal of that turn.
func takenTurn(id, capture string, request uint64) []JournalRecord {
	frame := journalFrame(id)
	frame.CaptureID = capture
	attempt := []JournalAttempt{{ID: id, UUID: "attempt-" + id}}
	first, second := journalResponse(request, true), journalResponse(request+1, false)
	first.CaptureID, second.CaptureID = capture, capture
	take := journalRow(JournalTake, id)
	take.Evidence = JournalEvidenceEcho
	return []JournalRecord{frame, first, take, {Kind: JournalOutput, Handovers: attempt, MessageID: "msg-" + id}, second,
		{Kind: JournalSealed, Handovers: attempt}}
}

// A Send taken by its echo whose turn is sealed stays whole until a read of the transcript finds
// its row, since Claude Code can drop a transcript append that fails: then a rewrite drops every
// record of it, so the file and the store's row hold the newest capture's start and the
// checkpoint alone, however many such Sends came before.
func TestJournalRewriteDropsATakenSealedTurnOnlyOnceItsRowIsFound(t *testing.T) {
	t.Parallel()
	sink := &journalStore{}
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink}
	j := journalOpen(t, opts)
	journalAppend(t, j, JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture"})
	for i := range 50 {
		journalAppend(t, j, takenTurn(fmt.Sprintf("send-%d", i), "capture", uint64(2*i+1))...)
	}
	if err := j.Rewrite(func(JournalAttempt) (bool, error) { return false, nil }); err != nil {
		t.Fatal(err)
	}
	for where, records := range map[string][]JournalRecord{"file": journalRead(t, opts.Path), "store": sink.stored(t)} {
		if takes := slices.ContainsFunc(records, func(r JournalRecord) bool { return r.Kind == JournalTake }); !takes || len(records) < 50*5 {
			t.Fatalf("with no row found the %s holds %d records, want every sealed take kept", where, len(records))
		}
	}
	if err := j.Rewrite(func(JournalAttempt) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	for where, records := range map[string][]JournalRecord{"file": journalRead(t, opts.Path), "store": sink.stored(t)} {
		if kinds := journalKinds(records); !slices.Equal(kinds, []JournalKind{JournalCaptureStart, JournalCheckpoint}) {
			t.Fatalf("with every row found the %s holds %v, want the capture's start and the checkpoint alone", where, kinds)
		}
	}
}

// An owed Send stays whole across rewrites, with the start of the capture its handover names and
// the first response of that capture after it, which bars its replay; so does a Send taken by its
// echo whose row Claude Code never wrote. Every later response, and every record of the Sends
// taken and sealed after them whose rows a read found, goes. The journal's size then holds however
// many turns follow, and a reopened journal still shows a response after the owed handover.
func TestJournalRewriteKeepsAnOwedSendAndOneResponseAfterIt(t *testing.T) {
	t.Parallel()
	sink := &journalStore{}
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink}
	j := journalOpen(t, opts)
	owed := journalCapable("owed")
	owed.CaptureID = "old"
	journalAppend(t, j, JournalRecord{Kind: JournalCaptureStart, CaptureID: "old"}, owed)
	handover := j.Records()[1].Seq
	for request := uint64(1); request <= 3; request++ {
		response := journalResponse(request, request == 3)
		response.CaptureID = "old"
		journalAppend(t, j, response)
	}
	journalAppend(t, j, journalRow(JournalOwed, "owed"), JournalRecord{Kind: JournalCaptureStart, CaptureID: "new"})
	journalAppend(t, j, takenTurn("lost", "new", 1)...)
	found := func(a JournalAttempt) (bool, error) { return a.ID != "owed" && a.ID != "lost", nil }
	sizes := map[int]int{}
	for _, turns := range []int{20, 200} {
		for i := range turns {
			journalAppend(t, j, takenTurn(fmt.Sprintf("send-%d-%d", turns, i), "new", uint64(10+2*i))...)
		}
		if err := j.Rewrite(found); err != nil {
			t.Fatal(err)
		}
		records := journalRead(t, opts.Path)
		sizes[turns] = len(records)
		want := []JournalKind{JournalCaptureStart, JournalHandover, JournalResponse, JournalOwed, JournalCaptureStart,
			JournalHandover, JournalResponse, JournalTake, JournalOutput, JournalSealed, JournalCheckpoint}
		if kinds := journalKinds(records); !slices.Equal(kinds, want) || records[2].Request != 1 || records[5].ID != "lost" {
			t.Fatalf("after %d turns the file holds %+v, want %v: the owed Send with the first response after it, and the lost take whole", turns, records, want)
		}
		if stored := sink.stored(t); !slices.Equal(journalKinds(stored), want) {
			t.Fatalf("after %d turns the store holds %v, want %v", turns, journalKinds(stored), want)
		}
	}
	if sizes[200] != sizes[20] {
		t.Fatalf("the journal holds %d records after 200 turns and %d after 20", sizes[200], sizes[20])
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if forwarded, _ := journalOpen(t, opts).ResponseSince("old", handover); !forwarded {
		t.Fatal("the reopened journal lost the response after the owed handover")
	}
}

// The first capture start after an unsettled handover ends the subagent rows recovery counts
// against that handover (absenceUnproved), so a rewrite keeps it, in the file and the store, though
// no unsettled handover names its capture and a later capture has started; a reopened journal
// still holds it as written. Once that handover settles, a rewrite drops it.
func TestJournalRewriteKeepsTheFirstCaptureStartAfterAnUnsettledHandover(t *testing.T) {
	t.Parallel()
	sink := &journalStore{}
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink}
	j := journalOpen(t, opts)
	open := journalFrame("open")
	open.CaptureID = "first"
	journalAppend(t, j, JournalRecord{Kind: JournalCaptureStart, CaptureID: "first"}, open)
	journalAppend(t, j, JournalRecord{Kind: JournalCaptureStart, CaptureID: "second"})
	journalAppend(t, j, takenTurn("later", "second", 1)...)
	journalAppend(t, j, JournalRecord{Kind: JournalCaptureStart, CaptureID: "third"})
	starts := func(records []JournalRecord) (ids []string, second JournalRecord) {
		for _, record := range records {
			if record.Kind == JournalCaptureStart {
				ids = append(ids, record.CaptureID)
				if record.CaptureID == "second" {
					second = record
				}
			}
		}
		return ids, second
	}
	_, written := starts(j.Records())
	if err := j.Rewrite(func(a JournalAttempt) (bool, error) { return a.ID == "later", nil }); err != nil {
		t.Fatal(err)
	}
	want := []string{"first", "second", "third"}
	for where, records := range map[string][]JournalRecord{"file": journalRead(t, opts.Path), "store": sink.stored(t)} {
		if ids, _ := starts(records); !slices.Equal(ids, want) {
			t.Fatalf("after the rewrite the %s holds the capture starts %v, want %v: the first after the unsettled handover among them", where, ids, want)
		}
		if slices.ContainsFunc(records, func(r JournalRecord) bool { return r.ID == "later" }) {
			t.Fatalf("the rewrite kept a record of a settled delivery in the %s: %+v", where, records)
		}
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j = journalOpen(t, opts)
	if ids, second := starts(j.Records()); !slices.Equal(ids, want) || second.Seq != written.Seq || !second.At.Equal(written.At) {
		t.Fatalf("the reopened journal holds the capture starts %v, the second %+v, want %v with the second as written, %+v", ids, second, want, written)
	}
	if err := j.Rewrite(func(JournalAttempt) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	if ids, _ := starts(journalRead(t, opts.Path)); !slices.Equal(ids, []string{"third"}) {
		t.Fatalf("with every handover settled the file holds the capture starts %v, want the newest alone", ids)
	}
}

// A take whose row Claude Code never wrote stays whole after a restart decides it taken without
// finding that row, its turn incomplete or only a descendant of it found: the launcher restores
// the journal from the store (Load), the restart records its decision, and the journal's next
// rewrite of its own, whose read finds no row of the take, keeps the take's handover, the take and
// its output in the file and the store. A decision whose read found the take's row (row_found)
// settles it, and that rewrite drops every record of it.
func TestJournalKeepsATakeARestartDecidedWithoutItsRow(t *testing.T) {
	for _, row := range []struct {
		name  string
		found bool
	}{
		{name: "its row not found"},
		{name: "its row found", found: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sink := &journalStore{}
			path := claudelaunch.JournalPath(t.TempDir(), "session")
			earlier := journalOpen(t, JournalOptions{Path: path, Sink: sink})
			journalAppend(t, earlier, JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture"})
			journalAppend(t, earlier, takenTurn("lost", "capture", 1)...)
			if err := earlier.Close(); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			var reads atomic.Int32
			j := journalOpen(t, JournalOptions{Path: path, Sink: sink, rewriteEvery: 1,
				Holds: func(JournalAttempt) (bool, error) { return false, nil },
				Read:  func() { reads.Add(1) }})
			decided := journalRow(JournalDecided, "lost")
			decided.Outcome, decided.RowFound = JournalOutcomeTaken, row.found
			journalAppend(t, j, decided)
			if err := j.Close(); err != nil {
				t.Fatal(err)
			}
			if reads.Load() == 0 {
				t.Fatal("the journal made no rewrite of its own after the restart's decision")
			}
			want := []JournalKind{JournalHandover, JournalTake, JournalOutput, JournalSealed, JournalDecided}
			if row.found {
				want = nil
			}
			for where, records := range map[string][]JournalRecord{"file": journalRead(t, path), "store": sink.stored(t)} {
				var kinds []JournalKind
				for _, record := range records {
					if record.ID == "lost" || slices.ContainsFunc(record.Handovers, func(a JournalAttempt) bool { return a.ID == "lost" }) {
						kinds = append(kinds, record.Kind)
					}
				}
				if !slices.Equal(kinds, want) {
					t.Fatalf("after the rewrite the %s holds %v of the take, want %v", where, kinds, want)
				}
			}
		})
	}
}

// The journal reads the transcript (Read) before each rewrite it makes every rewriteEvery appends,
// so the Sends taken by their echo whose rows that read finds go without a Rewrite call, and the
// journal stays bounded, while a take whose row Claude Code never wrote stays. The open reads
// nothing: a restart decides what the journal holds from its own read.
func TestJournalReadsTheTranscriptBeforeEachRewriteOfItsOwn(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	written, found := make(map[string]bool), make(map[string]bool)
	reads := 0
	opts := JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), rewriteEvery: 12,
		Holds: func(a JournalAttempt) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			return found[a.UUID], nil
		},
		Read: func() {
			mu.Lock()
			defer mu.Unlock()
			reads++
			maps.Copy(found, written)
		}}
	j := journalOpen(t, opts)
	mu.Lock()
	atOpen := reads
	mu.Unlock()
	if atOpen != 0 {
		t.Fatalf("the open read the transcript %d times, want none", atOpen)
	}
	journalAppend(t, j, JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture"})
	for i := range 100 {
		id := fmt.Sprintf("send-%d", i)
		journalAppend(t, j, takenTurn(id, "capture", uint64(2*i+1))...)
		if i > 0 {
			mu.Lock()
			written["attempt-"+id] = true
			mu.Unlock()
		}
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	records := journalRead(t, opts.Path)
	if i := slices.IndexFunc(records, func(r JournalRecord) bool { return r.Kind == JournalTake }); i < 0 || records[i].ID != "send-0" {
		t.Fatalf("the take whose row was never written is not the oldest kept take: %v", journalKinds(records))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(records) > 6+2+12+6 || reads < 2 {
		t.Fatalf("after 100 turns and %d reads the journal holds %d records, want the lost take, the capture's start, the checkpoint and the turns since the last rewrite", reads, len(records))
	}
}

// The journal's goroutine reads the transcript before a rewrite (transcriptRows.read) while the
// loop keeps the rows its own reads find and the rewrite asks for them: all of them go through the
// one lock, a read goes on from where the last one ended, so a row written between two reads is
// found by the second, and each row counts once the journal is open and the sync of its file has
// run.
func TestTranscriptRowsReadOnTheJournalsGoroutineBesideTheLoop(t *testing.T) {
	t.Parallel()
	cfg := nativeFixture(t, nativeRow(dispatchUUID))
	var rows transcriptRows
	rows.opened(journalOpen(t, JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session")}))
	loop := make(chan struct{})
	go func() {
		defer close(loop)
		for range 200 {
			rows.found(nil)
			_, _ = rows.holds(JournalAttempt{UUID: dispatchUUID})
		}
	}()
	for range 20 {
		rows.read(cfg)
	}
	<-loop
	path := filepath.Join(strings.TrimPrefix(cfg.Env[0], "CLAUDE_CONFIG_DIR="), "projects", "project", "session.jsonl")
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(nativeRow(otherUUID)); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	rows.read(cfg)
	for _, uuid := range []string{dispatchUUID, otherUUID} {
		if !testwait.Holds(10*time.Second, 5*time.Millisecond, func() bool {
			held, err := rows.holds(JournalAttempt{UUID: uuid})
			return err == nil && held
		}) {
			t.Fatalf("holds(%s) is not true once its file's sync could run: want the row found and synced", uuid)
		}
	}
}

// The bridge reads the transcript before each rewrite of the journal's own (journalOptions), so a
// Send taken by its echo whose row Claude Code wrote leaves the journal, though no delivery after
// it made the loop read the transcript again, and the journal stays bounded; a Send whose row
// Claude Code never wrote stays.
func TestTheBridgesJournalForgetsATakenSendOnceItsRowIsWritten(t *testing.T) {
	r := startRigWith(t, readAhead, nil, func(cfg *Config) { cfg.rewriteEvery = 4 }, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	uuids := make([]string, 20)
	for i := range uuids {
		// Each Send its own message: UUIDs that differ only in their low bits are one message's
		// attempts, and a later one would be refused as superseded beside an earlier one's echo.
		uuids[i] = fmt.Sprintf("%08x-0000-4000-8000-000000000000", i+1)
		id := fmt.Sprintf("send-%d", i)
		if i == 0 {
			// Claude Code's append of the first Send's row fails. Its client takes no receipts,
			// so its answer waits for no sync of a row, and no settled line follows it.
			inbox.writeLine(InboxDelivery{ID: id, UUID: uuids[i], Message: "dispatch-" + id, Content: "script queued,started,init,echo:lost,assistant,completed,result:self:1"})
			r.stepEnds()
			r.takenAlone(inbox, id)
			continue
		}
		inbox.writeLine(marked(id, uuids[i], sendScript))
		r.stepEnds()
		r.takenOnceSynced(inbox, id)
	}
	kept := func() []string {
		var handed []string
		for _, record := range r.journal() {
			if record.Kind == JournalHandover {
				handed = append(handed, record.UUID)
			}
		}
		return handed
	}
	r.waitFor("the journal to keep the lost Send and the newest turns alone", func() bool {
		handed := kept()
		return len(handed) <= 3 && slices.Contains(handed, uuids[0])
	})
	r.quiet()
	if handed := kept(); !slices.Contains(handed, uuids[0]) {
		t.Fatalf("the journal dropped the Send whose row Claude Code never wrote; it holds %v", handed)
	}
}

// A rewrite keeps, of the sync_failed records of each transcript file, the one that bars the most,
// also where every delivery has settled, so a later bridge bars that file's rows by it; a record
// that names no file is refused.
func TestJournalRewriteKeepsTheSyncFailureThatBarsTheMostOfEachFile(t *testing.T) {
	t.Parallel()
	path := claudelaunch.JournalPath(t.TempDir(), "session")
	j := journalOpen(t, JournalOptions{Path: path})
	if err := j.Append(JournalRecord{Kind: JournalSyncFailed, Size: 100}); !errors.Is(err, ErrJournalNotWritten) {
		t.Fatalf("a sync_failed record with no inode: err = %v, want ErrJournalNotWritten", err)
	}
	journalAppend(t, j, journalFrame("settled"),
		JournalRecord{Kind: JournalSyncFailed, Dev: 1, Ino: 10, Size: 100},
		JournalRecord{Kind: JournalSyncFailed, Dev: 1, Ino: 10, Size: 400},
		JournalRecord{Kind: JournalSyncFailed, Dev: 1, Ino: 10, Size: 200},
		JournalRecord{Kind: JournalSyncFailed, Dev: 1, Ino: 20, Size: 50, DirectoryFailed: true},
		JournalRecord{Kind: JournalSyncFailed, Dev: 1, Ino: 20, Size: 900},
		JournalRecord{Kind: JournalSyncFailed, Dev: 2, Ino: 10, Size: 7})
	if err := j.Rewrite(func(JournalAttempt) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, r := range journalRead(t, path) {
		kept = append(kept, fmt.Sprintf("%s %d:%d %d %t", r.Kind, r.Dev, r.Ino, r.Size, r.DirectoryFailed))
	}
	if want := []string{"sync_failed 1:10 400 false", "sync_failed 1:20 50 true", "sync_failed 2:10 7 false"}; !slices.Equal(kept, want) {
		t.Fatalf("the rewrite kept %q, want %q", kept, want)
	}
}

// syncRig is transcriptRows over one transcript file of the test's own, with the journal open:
// each fsync of the file waits for the test's answer (answer), and running counts those under way.
type syncRig struct {
	t                      *testing.T
	rows                   *transcriptRows
	journal                *Journal
	path                   string
	inode                  transcriptInode
	end                    int64
	entered                chan struct{}
	release                chan error
	done                   chan struct{}
	mu                     sync.Mutex
	running, most, entries int
}

func newSyncRig(t *testing.T) *syncRig {
	t.Helper()
	s := &syncRig{t: t, path: filepath.Join(t.TempDir(), "session.jsonl"), entered: make(chan struct{}, 8), release: make(chan error), done: make(chan struct{})}
	if err := os.WriteFile(s.path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(s.path)
	if err != nil {
		t.Fatal(err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	s.inode = transcriptInode{dev: uint64(stat.Dev), ino: stat.Ino}
	s.rows = &transcriptRows{fsync: s.sync}
	s.journal = journalOpen(t, JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session")})
	s.rows.opened(s.journal)
	t.Cleanup(func() {
		close(s.done)
		s.rows.close()
	})
	return s
}

func (s *syncRig) sync(file *os.File) error {
	info, err := file.Stat()
	if err != nil || info.IsDir() {
		return err
	}
	s.mu.Lock()
	s.running++
	s.entries++
	s.most = max(s.most, s.running)
	s.mu.Unlock()
	s.entered <- struct{}{}
	select {
	case err = <-s.release:
	case <-s.done:
	}
	s.mu.Lock()
	s.running--
	s.mu.Unlock()
	return err
}

// write appends the row of uuid to the file, as Claude Code does, and answers where it lies.
func (s *syncRig) write(uuid string) transcriptFile {
	s.t.Helper()
	line := nativeRow(uuid)
	file, err := os.OpenFile(s.path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := file.WriteString(line); err != nil {
		s.t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		s.t.Fatal(err)
	}
	span := rowSpan{start: s.end, end: s.end + int64(len(line))}
	s.end = span.end
	return transcriptFile{path: s.path, dir: filepath.Dir(s.path), inode: s.inode, rows: map[string]rowSpan{uuid: span}}
}

func (s *syncRig) found(f transcriptFile) { s.rows.found([]transcriptFile{f}) }

// began waits for the next fsync of the file to begin.
func (s *syncRig) began(what string) {
	s.t.Helper()
	select {
	case <-s.entered:
	case <-time.After(10 * time.Second):
		s.t.Fatalf("waited 10s for %s to begin", what)
	}
}

func (s *syncRig) answer(err error) {
	s.t.Helper()
	select {
	case s.release <- err:
	case <-time.After(10 * time.Second):
		s.t.Fatal("no fsync waited for its answer")
	}
}

func (s *syncRig) synced(uuid string) bool {
	synced, _, _ := s.rows.rowSync(uuid)
	return synced
}

func (s *syncRig) waitSynced(uuid string) {
	s.t.Helper()
	if !testwait.Holds(10*time.Second, 5*time.Millisecond, func() bool { return s.synced(uuid) }) {
		s.t.Fatalf("the row %s never counted as synced", uuid)
	}
}

// An fsync covers the rows whose bytes end within the file's size, taken by fstat before it began:
// a row a read finds while that fsync runs, appended after it began, counts only once a later fsync
// succeeds, though the first one returned after the read.
func TestAnFsyncCoversTheRowsItsFileHeldWhenItBegan(t *testing.T) {
	t.Parallel()
	s := newSyncRig(t)
	s.found(s.write("a"))
	s.began("the fsync of a")
	s.found(s.write("b"))
	s.answer(nil)
	s.waitSynced("a")
	if s.synced("b") {
		t.Fatal("the fsync that began before b was written counted b")
	}
	s.began("the fsync after it, for b")
	s.answer(nil)
	s.waitSynced("b")
}

// One fsync of a transcript file runs at a time: rows a read finds while one runs wait for it, and
// the next fsync, which covers them, begins once it has returned.
func TestOneFsyncOfATranscriptFileRunsAtATime(t *testing.T) {
	t.Parallel()
	s := newSyncRig(t)
	s.found(s.write("a"))
	s.began("the fsync of a")
	s.found(s.write("b"))
	s.found(s.write("c"))
	select {
	case <-s.entered:
		t.Fatal("a second fsync of the file began while the first ran")
	case <-time.After(500 * time.Millisecond):
	}
	s.answer(nil)
	s.began("the fsync of b and c")
	s.answer(nil)
	s.waitSynced("b")
	s.waitSynced("c")
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.most != 1 || s.entries != 2 {
		t.Fatalf("the file had %d fsyncs, %d at most at once; want 2, one at a time", s.entries, s.most)
	}
}

// The size that bars rows after a failed fsync is the file's, taken by fstat once the fsync
// returned: a row appended after the read and before the failure never counts, while a row written
// after the failure counts once a later fsync covers it.
func TestARowAppendedBeforeAFailedFsyncReturnedNeverCounts(t *testing.T) {
	t.Parallel()
	s := newSyncRig(t)
	s.found(s.write("a"))
	s.began("the fsync of a")
	b := s.write("b")
	s.answer(errors.New("input/output error"))
	if !testwait.Holds(10*time.Second, 5*time.Millisecond, func() bool {
		return slices.ContainsFunc(s.journal.Records(), func(r JournalRecord) bool { return r.Kind == JournalSyncFailed })
	}) {
		t.Fatal("the failed fsync was never recorded")
	}
	s.rows.found([]transcriptFile{b, s.write("c")})
	s.began("the fsync after the failure")
	s.answer(nil)
	s.waitSynced("c")
	for _, uuid := range []string{"a", "b"} {
		if synced, _, lost := s.rows.rowSync(uuid); synced || !lost {
			t.Fatalf("the row %s, which lay in the file when its fsync failed: synced %t, lost %t; want lost", uuid, synced, lost)
		}
	}
}
