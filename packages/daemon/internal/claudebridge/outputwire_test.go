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
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// journalOf is every record of kind the journal file holds, durable or not.
func (r *rig) journalOf(kind JournalKind) []JournalRecord {
	r.t.Helper()
	var records []JournalRecord
	for _, record := range r.journal() {
		if record.Kind == kind {
			records = append(records, record)
		}
	}
	return records
}

// tool is the name of the tool the next frame the bridge wrote starts, failing where that frame
// starts none.
func (r *rig) tool() string {
	r.t.Helper()
	frame := r.nextWithSummaries()
	if frame["type"] != "tool_execution_start" {
		r.t.Fatalf("got %v, want a tool_execution_start frame; the bridge logged:\n%s", frame, r.log)
	}
	name, _ := frame["toolName"].(string)
	return name
}

// failNextSync makes the sync the test holds fail, and frees it, leaving later syncs unheld.
func failNextSync(t *testing.T, files *journalFiles, held journalHeld) {
	t.Helper()
	files.mu.Lock()
	files.failSync = errors.New("the disk refused the sync")
	files.hold = false
	files.mu.Unlock()
	held.free()
}

// B, output after a hand-over: the first assistant line after a frame is handed over, a tool_use,
// is recorded, naming the frame, its response and the tool, by its id and its name, and forwarded
// only once that record is durable; the turn's later lines wait behind it in order.
func TestOutputOfAnUnsealedTurnIsForwardedOnlyOnceItsRecordIsDurable(t *testing.T) {
	files := &journalFiles{}
	files.holdSyncs(t)
	r := journalRig(t, files, nil, readAhead, nil, "-p", "--resume", sessionID)
	journalStarts(t, files)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,echo,tool:toolu_1=Bash,result:self:1,completed"))
	heldSync(t, files, "the handover's sync").free()
	r.expect("agent_start", nil)
	heldSync(t, files, "the take's sync").free()
	output := heldSyncWith(t, files, "the output record's sync", func() bool { return len(r.journalOf(JournalOutput)) > 0 })
	r.quiet()
	records := r.journalOf(JournalOutput)
	want := JournalRecord{Kind: JournalOutput, Handovers: []JournalAttempt{{ID: "send", UUID: dispatchUUID}}, MessageID: "msg_toolu_1", ToolUseIDs: []string{"toolu_1"}, ToolNames: []string{"Bash"}}
	if len(records) != 1 || !slices.Equal(records[0].Handovers, want.Handovers) || records[0].MessageID != want.MessageID || !slices.Equal(records[0].ToolUseIDs, want.ToolUseIDs) || !slices.Equal(records[0].ToolNames, want.ToolNames) {
		t.Fatalf("output records %+v, want one like %+v", records, want)
	}
	output.free()
	if name := r.tool(); name != "Bash" {
		t.Fatalf("the bridge forwarded tool %q, want Bash", name)
	}
	r.expect("agent_end", nil)
	heldSyncWith(t, files, "the sealed record's sync", func() bool { return len(r.journalOf(JournalSealed)) > 0 }).free()
	r.waitFor("the turn's sealed record", func() bool {
		sealed := r.journalOf(JournalSealed)
		return len(sealed) == 1 && slices.Equal(sealed[0].Handovers, want.Handovers)
	})
	freeHeldSyncs(files)
	r.takenOnceSynced(inbox, "send")
}

// The output record names every frame of the turn that was not answered not taken: here a frame
// whose step ended with a result that named no input, taken by its transcript row, and the next
// frame Claude Code ran after it.
func TestAnOutputRecordNamesEveryFrameOfItsTurn(t *testing.T) {
	r := journalRig(t, &journalFiles{}, nil, readAhead, nil, "-p", "--resume", sessionID)
	first := r.dialInbox()
	first.writeLine(marked("first", dispatchUUID, "script started,init,row,result:empty:1"))
	r.expect("agent_start", nil)
	// The second frame is another message's: a UUID of dispatchUUID's family, such as exactUUID,
	// is superseded once a read records the first frame's row (superseded).
	const secondUUID = "44444444-4444-4444-8444-444444444444"
	second := r.dialInbox()
	second.writeLine(marked("second", secondUUID, "script init,echo,tool:toolu_2,result:both:1"))
	want := []JournalAttempt{{ID: "first", UUID: dispatchUUID}, {ID: "second", UUID: secondUUID}}
	r.waitFor("the output record of toolu_2 naming both frames", func() bool {
		return slices.ContainsFunc(r.journalOf(JournalOutput), func(record JournalRecord) bool {
			return slices.Equal(record.ToolUseIDs, []string{"toolu_2"}) && slices.Equal(record.Handovers, want)
		})
	})
}

// While the journal cannot be written during a turn that holds a hand-over, whether that frame
// is decided or not, the bridge reads on, forwards none of the turn's output and says why; once
// it records again, the held output's records and a failed_write marker are written, then the
// output is forwarded in order, once.
func TestOutputHeldWhileTheJournalCannotRecordIsForwardedOnceItCan(t *testing.T) {
	for _, row := range []struct {
		name  string
		taken bool
	}{
		{name: "an undecided hand-over"},
		{name: "every hand-over decided", taken: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := &journalFiles{}
			files.holdSyncs(t)
			clock := &stopClock{}
			r := journalRig(t, files, clock, readAhead, nil, "-p", "--resume", sessionID)
			journalStarts(t, files)
			script := "script queued,started,init,tool:toolu_a,tool:toolu_b,gate:end,result:other:1"
			if row.taken {
				script = "script queued,started,init,echo,tool:toolu_a,tool:toolu_b,gate:end,result:other:1"
			}
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, script))
			heldSync(t, files, "the handover's sync").free()
			r.expect("agent_start", nil)
			if row.taken {
				heldSync(t, files, "the take's sync").free()
			}
			failNextSync(t, files, heldSyncWith(t, files, "the output record's sync", func() bool { return len(r.journalOf(JournalOutput)) > 0 }))
			r.logged("the journal cannot record")
			r.quiet()
			files.holdSyncs(t)
			clock.raise(rereadDelay)
			retried := heldSync(t, files, "the retried records' sync")
			r.quiet()
			retried.free()
			if a, b := r.tool(), r.tool(); a != "toolu_a" || b != "toolu_b" {
				t.Fatalf("the bridge forwarded %q then %q, want toolu_a then toolu_b", a, b)
			}
			attempt := []JournalAttempt{{ID: "send", UUID: dispatchUUID}}
			marks := r.journalOf(JournalFailedWrite)
			if len(marks) != 1 || !slices.Equal(marks[0].Handovers, attempt) {
				t.Fatalf("failed_write records %+v, want one naming %+v", marks, attempt)
			}
			var tools []string
			for _, record := range r.journalOf(JournalOutput) {
				tools = append(tools, record.ToolUseIDs...)
			}
			if !slices.Equal(tools, []string{"toolu_a", "toolu_b"}) {
				t.Fatalf("the output records name tools %q, want toolu_a then toolu_b", tools)
			}
			r.quiet()
			if row.taken {
				freeHeldSyncs(files)
				r.takenOnceSynced(inbox, "send")
			}
		})
	}
}

// Output after the handover, where the capture's witness alone would replay the frame: output
// observed while the journal could not be written, then the journal writable again before the
// bridge ends: the held output's records are in the journal, so the restart does not hand the
// frame over again; with no take it is undecided and owned.
func TestARestartAfterHeldOutputWasRecordedDoesNotHandTheFrameOverAgain(t *testing.T) {
	files := &journalFiles{}
	files.holdSyncs(t)
	clock := &stopClock{}
	first := journalRig(t, files, clock, readAhead, nil, "-p", "--resume", sessionID)
	journalStarts(t, files)
	inbox := first.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,tool:toolu_a,gate:never"))
	heldSync(t, files, "the handover's sync").free()
	first.expect("agent_start", nil)
	failNextSync(t, files, heldSync(t, files, "the output record's sync"))
	first.logged("the journal cannot record")
	clock.raise(rereadDelay)
	if name := first.tool(); name != "toolu_a" {
		t.Fatalf("the bridge forwarded tool %q, want toolu_a", name)
	}
	data, err := os.ReadFile(claudelaunch.JournalPath(filepath.Dir(first.record), sessionID))
	if err != nil {
		t.Fatal(err)
	}
	first.end()
	second := restartRig(t, &journalFiles{}, nil, readAhead, nil, func(config string) {
		path := claudelaunch.JournalPath(config, sessionID)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}, "-p", "--resume", sessionID)
	again := second.dialInbox()
	again.writeLine(marked("send", dispatchUUID, sendScript))
	again.undecidedAnswer("send")
	second.quiet()
	if n := second.writes(dispatchUUID); n != 0 {
		t.Fatalf("the restart handed the frame over %d times", n)
	}
}

// A later unrelated append failure cannot re-open a sealed turn's output barrier.
func TestOutputAfterTheTurnIsSealedDoesNotWaitForTheJournal(t *testing.T) {
	files := &journalFiles{}
	clock := &stopClock{}
	r := journalRig(t, files, clock, readAhead, nil, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,echo,result:self:1,completed"))
	r.stepEnds()
	r.takenOnceSynced(inbox, "send")
	barrier := r.watch("sealed")
	barrier.turnState("sealed", false)
	files.holdSyncs(t)
	receipts := r.receiptClient("ack")
	receipts.writeLine(map[string]any{"kind": "ack", "id": "send", "uuid": dispatchUUID, "of": JournalAckSettled})
	failNextSync(t, files, heldSync(t, files, "the later append's sync"))
	r.logged("the journal cannot record")
	r.prompt("prompt", "script init,tool:toolu_after,result:none:1")
	r.expect("agent_start", nil)
	if name := r.tool(); name != "toolu_after" {
		t.Fatalf("the bridge forwarded tool %q, want toolu_after", name)
	}
	if strings.Contains(r.log.String(), "the journal records again") {
		t.Fatal("the journal recorded again before the sealed turn's output was forwarded")
	}
}

// Past the cap: while the journal cannot record, the bridge holds at most recordingBacklogLimit
// of an unsealed turn's output and then stops reading Claude Code's stdout, so Claude Code's writes
// wait on the pipe; once the journal records again the output is forwarded in order and reading
// goes on.
func TestHeldOutputStopsReadingAtItsCap(t *testing.T) {
	files := &journalFiles{}
	files.holdSyncs(t)
	clock := &stopClock{}
	r := journalRig(t, files, clock, readAhead, nil, "-p", "--resume", sessionID)
	journalStarts(t, files)
	lines := recordingBacklogLimit/1024 + 1024
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,tool:toolu_first,flood:"+strconv.Itoa(lines)+",tool:toolu_last,gate:never"))
	heldSync(t, files, "the handover's sync").free()
	r.expect("agent_start", nil)
	failNextSync(t, files, heldSync(t, files, "the output record's sync"))
	r.logged("the journal cannot record")
	r.waitFor("the bridge to stop reading at its cap", func() bool {
		return strings.Contains(r.log.String(), "its cap")
	})
	r.quiet()
	if strings.Contains(r.recorded(), "flooded") {
		t.Fatalf("Claude Code wrote all %d lines while the bridge held its output", lines)
	}
	clock.raise(rereadDelay)
	if name := r.tool(); name != "toolu_first" {
		t.Fatalf("the bridge forwarded tool %q, want toolu_first", name)
	}
	if name := r.tool(); name != "toolu_last" {
		t.Fatalf("the bridge forwarded tool %q, want toolu_last", name)
	}
	r.waitFor("Claude Code to write every line", func() bool { return strings.Contains(r.recorded(), "flooded") })
}

// A held sync and a kill: with the journal healthy, Claude Code's model answer reaches it
// through the capture, recorded first, and the bridge reads a tool_use whose output record's sync
// is held. Nothing of it is forwarded; the bridge is killed and the restore drops every byte not
// synced, so the journal holds the hand-over and the answer recorded after it, and no output
// record. The restart does not hand the frame over again: undecided and owned.
func TestAKillBeforeAToolUsesRecordIsSyncedLeavesTheFrameUndecided(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()
	files := &journalFiles{}
	files.holdSyncs(t)
	first := journalRig(t, files, nil, append([]string{"ANTHROPIC_BASE_URL=" + upstream.URL}, readAhead...), nil, "-p", "--resume", sessionID)
	journalStarts(t, files)
	inbox := first.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,model,tool:toolu_1,gate:never"))
	var output journalHeld
	for {
		held := heldSync(t, files, "a sync of the hand-over's turn")
		if len(first.journalOf(JournalOutput)) > 0 {
			output = held
			break
		}
		held.free()
	}
	first.expect("agent_start", nil)
	first.quiet()
	files.restore(t)
	data, err := os.ReadFile(claudelaunch.JournalPath(filepath.Dir(first.record), sessionID))
	if err != nil {
		t.Fatal(err)
	}
	output.free()
	first.end()
	if strings.Contains(string(data), `"kind":"output"`) || !strings.Contains(string(data), `"kind":"response"`) {
		t.Fatalf("the restored journal holds an output record or no answer:\n%s", data)
	}
	second := restartRig(t, &journalFiles{}, nil, readAhead, nil, func(config string) {
		path := claudelaunch.JournalPath(config, sessionID)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}, "-p", "--resume", sessionID)
	again := second.dialInbox()
	again.writeLine(marked("send", dispatchUUID, sendScript))
	again.undecidedAnswer("send")
	second.quiet()
	if n := second.writes(dispatchUUID); n != 0 {
		t.Fatalf("the restart handed the frame over %d times", n)
	}
}

// Lines read while one batch is syncing share the next batch, in both durable copies. The
// first line may proceed when its own batch finishes; neither later line may proceed then.
func TestOutputReadDuringASyncSharesTheNextBatch(t *testing.T) {
	files, sink := &journalFiles{}, &journalStore{}
	j, err := OpenJournal(context.Background(), JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), Sink: sink, openFile: files.open})
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	t.Cleanup(func() {
		freeHeldSyncs(files)
		close(stop)
		if err := j.Close(); err != nil {
			t.Error(err)
		}
	})
	b := &bridge{journal: j, journalDone: make(chan error), stop: stop, recovered: true}
	b.handedOver(delivery{id: "send", uuid: dispatchUUID})
	tool := func(id string) *nativeLine {
		data := []byte(`{"type":"assistant","message":{"id":"msg","content":[{"type":"tool_use","id":"` + id + `","name":"tool"}]}}`)
		return &nativeLine{data: data, size: int64(len(data))}
	}
	files.holdSyncs(t)
	files.mu.Lock()
	before := files.completed
	files.mu.Unlock()
	b.readClaude(tool("first"))
	first := heldSync(t, files, "the first output batch's sync")
	b.readClaude(tool("second"))
	b.readClaude(tool("third"))
	first.free()
	settleJournal(t, b)
	second := heldSync(t, files, "the next output batch's sync")
	if l := b.nextOutput(); l == nil || !strings.Contains(string(l.line.data), `"first"`) {
		t.Fatalf("the first batch released %+v, want the first line", l)
	}
	if l := b.nextOutput(); l != nil {
		t.Fatalf("the second batch released %s before its sync", l.line.data)
	}
	second.free()
	settleJournal(t, b)
	for _, id := range []string{"second", "third"} {
		if l := b.nextOutput(); l == nil || !strings.Contains(string(l.line.data), `"`+id+`"`) {
			t.Fatalf("the second batch released %+v, want %s", l, id)
		}
	}
	files.mu.Lock()
	syncs := files.completed - before
	files.mu.Unlock()
	calls := sink.snapshot()
	if syncs != 2 || len(calls) != 2 {
		t.Fatalf("three lines used %d syncs and %d store appends, want two of each", syncs, len(calls))
	}
	for i, want := range []int{1, 2} {
		if records := bytes.Count(calls[i], []byte(`"kind":"output"`)); records != want {
			t.Fatalf("batch %d holds %d output records, want %d", i, records, want)
		}
	}
}

type heldOutputStore struct {
	journalStore
	once             sync.Once
	entered, release chan struct{}
}

func (s *heldOutputStore) Append(ctx context.Context, data []byte) error {
	if bytes.Contains(data, []byte(`"kind":"output"`)) {
		s.once.Do(func() { close(s.entered) })
		select {
		case <-s.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s.journalStore.Append(ctx, data)
}

// A whole tool-result line larger than the memory cap stays byte-exact in private scratch while
// the store is blocked. While the Stop waits, the reader reads on past the cap into the spool, so
// Claude Code finishes the line and answers the interrupt; its result, a prompt check's, shows no
// interrupt ending the turn, so the Stop answers at its existing bound. Once the store returns,
// every chunk and each completion record precede normal handling, and the journal holds the bytes
// of every spooled line exactly as Claude Code wrote them.
func TestOversizedNativeOutputIsBoundedWhileStoreAndStopWait(t *testing.T) {
	const size = 12 << 20
	sink := &heldOutputStore{entered: make(chan struct{}), release: make(chan struct{})}
	storage, clock := &nativeLines{}, &stopClock{}
	r := startRigWith(t, readAhead, clock, func(cfg *Config) {
		cfg.JournalSink, cfg.outputLines = sink, storage
	}, "-p", "--resume", sessionID)
	release := sync.OnceFunc(func() { close(sink.release) })
	t.Cleanup(release)
	watch := r.idleWatch()
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,tool:first,blob:"+strconv.Itoa(size)+",waitinterrupt,result:self:0:pc,cancelled"))
	turn := watch.turnState("watch", true)
	r.expect("agent_start", nil)
	testwait.Receive(t, "the store to hold the first output", sink.entered)
	r.waitFor("the native reader to reach its pending-byte cap", func() bool {
		_, peak := storage.memory()
		return peak > recordingBacklogLimit || strings.Contains(r.log.String(), "its cap")
	})
	if _, peak := storage.memory(); peak > recordingBacklogLimit {
		t.Fatalf("pending native output used %d bytes, cap %d", peak, recordingBacklogLimit)
	}
	if strings.Contains(r.recorded(), "blob complete") {
		t.Fatal("Claude Code finished a line larger than the cap while its store append was blocked")
	}
	r.quiet()
	armed := func(length time.Duration) func() bool {
		return func() bool {
			clock.mu.Lock()
			defer clock.mu.Unlock()
			return slices.ContainsFunc(clock.waiting, func(timer stopTimer) bool { return timer.length == length })
		}
	}
	fire := func(length time.Duration) {
		clock.mu.Lock()
		defer clock.mu.Unlock()
		for _, timer := range clock.waiting {
			if timer.length == length {
				timer.fires <- time.Unix(0, 0)
				return
			}
		}
	}
	timers := func(length time.Duration) []chan time.Time {
		clock.mu.Lock()
		defer clock.mu.Unlock()
		var fires []chan time.Time
		for _, timer := range clock.waiting {
			if timer.length == length {
				fires = append(fires, timer.fires)
			}
		}
		return fires
	}
	// The frame's started state armed the read gap for its row (seekRow), a timer of the press
	// bound's length: the press bound is the timer of that length armed after the stop.
	gaps := timers(pressBound)
	stopped := r.requestStop("stop", turn)
	r.waitFor("a stop bound to be armed", armed(stopBound))
	// The store holds the first output, so the stop's records of its turn are not durable: it
	// sends its interrupt at pressBound with them pending.
	var press chan time.Time
	r.waitFor("the stop's press bound to be armed", func() bool {
		for _, fires := range timers(pressBound) {
			if !slices.Contains(gaps, fires) {
				press = fires
				return true
			}
		}
		return false
	})
	press <- time.Unix(0, 0)
	r.waitInterrupts(1)
	// One spool file for the long line and one for each of the three lines Claude Code writes
	// after it, each read past the cap: all four lines are read before the Stop's bound.
	r.waitFor("the lines after the long one to be spooled", func() bool {
		storage.mu.Lock()
		defer storage.mu.Unlock()
		return len(storage.files) == 4
	})
	fire(stopBound)
	stopped.stopAnswer("stop", "not_taken")
	r.quiet()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	release()
	if tool := r.tool(); tool != "first" {
		t.Fatalf("first released tool %q, want first", tool)
	}
	r.expect("message_end", nil)
	r.expect("agent_end", nil)
	inbox.deliveryAnswer("send", errNotTaken.Error(), "")
	runtime.ReadMemStats(&after)
	t.Logf("post-release TotalAlloc delta: %d bytes (journal work and normal handling, not RSS)", after.TotalAlloc-before.TotalAlloc)
	line := func(v any) string {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(data) + "\n"
	}
	want := []string{
		`{"type":"user","message":{"content":[{"type":"tool_result","content":"` + strings.Repeat("x", size) + "\"}]}}\n",
		line(map[string]any{"type": "control_response", "response": map[string]any{"request_id": interruptPrefix + "1", "subtype": "success"}}),
		line(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "num_turns": 0,
			"user_message_uuids": []string{dispatchUUID}, "errors": []string{"prompt_check: the turn was stopped before its prompt was checked"}}),
		line(map[string]any{"type": "command_lifecycle", "command_uuid": dispatchUUID, "state": "cancelled"}),
	}
	for _, source := range []struct {
		name    string
		records []JournalRecord
	}{{"the store", sink.stored(t)}, {"the journal file", r.journal()}} {
		got := spooledLines(t, source.records)
		if len(got) != len(want) {
			t.Fatalf("%s holds the bytes of %d lines, want the long line and the 3 after it", source.name, len(got))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s holds line %d as %d bytes, sha256 %x, want the %d bytes Claude Code wrote, sha256 %x",
					source.name, i, len(got[i]), sha256.Sum256([]byte(got[i])), len(want[i]), sha256.Sum256([]byte(want[i])))
			}
		}
	}
	_, peak := storage.memory()
	t.Logf("long line sha256=%x peak unconfirmed budget including reader=%d", sha256.Sum256([]byte(want[0])), peak)
	r.end()
	storage.mu.Lock()
	dir := storage.dir
	storage.mu.Unlock()
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("bridge spool directory remains after exit: %s: %v", dir, err)
	}
}

func nativeTestLine(text string) *nativeLine {
	return &nativeLine{data: []byte(text), size: int64(len(text))}
}

// A later line with no new output metadata still waits behind an unrelated failed append.
// Its normal side effect, not merely its own metadata record, must wait for both copies.
func TestNonOutputMetadataLinesWaitAfterAnUnrelatedAppendFails(t *testing.T) {
	for _, local := range []bool{true, false} {
		for _, kind := range []string{"plain assistant", "lifecycle", "control response"} {
			t.Run(fmt.Sprintf("local_failure_%t/%s", local, kind), func(t *testing.T) {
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
				b := &bridge{cfg: Config{Clock: &stopClock{}}, journal: j, journalDone: make(chan error), stop: stop, recovered: true, log: log.New(logged, "", 0),
					handed: map[string]*handedFrame{dispatchUUID: {}}}
				b.handedOver(delivery{id: "send", uuid: dispatchUUID})
				b.readClaude(nativeTestLine(`{"type":"assistant","message":{"id":"first","content":[]}}`))
				settleJournal(t, b)
				b.actOn(b.nextOutput())
				failure := errors.New("unrelated append failed")
				if local {
					files.mu.Lock()
					files.failSync = failure
					files.mu.Unlock()
				} else {
					sink.mu.Lock()
					sink.failure = failure
					sink.mu.Unlock()
				}
				b.record(&journalOp{records: []JournalRecord{{Kind: JournalAck, ID: "another", UUID: otherUUID, Of: JournalAckSettled}}, durable: func() {}, unwritable: keepTrying})
				settleJournal(t, b)
				var text string
				var acted func() bool
				switch kind {
				case "plain assistant":
					text = `{"type":"assistant","message":{"id":"later","content":[{"type":"text","text":"later"}]}}`
					acted = func() bool { return b.lastResponse == "later" }
				case "lifecycle":
					text = `{"type":"command_lifecycle","command_uuid":"` + dispatchUUID + `","state":"started"}`
					acted = func() bool { return b.handed[dispatchUUID].state == "started" }
				case "control response":
					text = `{"type":"control_response","response":{"request_id":"` + interruptPrefix + `later","subtype":"success"}}`
					acted = func() bool { return strings.Contains(logged.String(), interruptPrefix+"later") }
				}
				b.readClaude(nativeTestLine(text))
				if acted() {
					t.Fatal("later stdout was acted on while the unrelated append was unconfirmed")
				}
				sink.mu.Lock()
				sink.failure = nil
				sink.mu.Unlock()
				files.holdSyncs(t)
				b.retryJournal(context.Background())
				if !local {
					settleJournal(t, b)
				}
				sync := heldSync(t, files, "the recovery batch's local sync")
				if l := b.nextOutput(); l != nil || acted() {
					t.Fatal("later stdout passed the recovery batch before its local sync")
				}
				sync.free()
				settleJournal(t, b)
				l := b.nextOutput()
				if l == nil {
					t.Fatal("durable recovery did not release the later stdout line")
				}
				b.actOn(l)
				if !acted() {
					t.Fatal("released stdout did not have its normal effect")
				}
			})
		}
	}
}

// After durability, valid large retained fields use the ordinary native handlers unchanged.
// The tool arguments and provider failure must survive outbound shim framing too.
func TestDurableOversizedNativeFieldsRetainTheirContent(t *testing.T) {
	const size = 9 << 20
	checkText := func(t *testing.T, got, prefix string) {
		t.Helper()
		if !strings.HasPrefix(got, prefix) || len(got) != len(prefix)+size || strings.Count(got[len(prefix):], "x") != size {
			t.Fatalf("retained text: %d bytes, want prefix %q and %d exact payload bytes", len(got), prefix, size)
		}
	}
	for _, kind := range []string{"toolblob", "errorblob", "responseblob"} {
		t.Run(kind, func(t *testing.T) {
			sink := &heldOutputStore{entered: make(chan struct{}), release: make(chan struct{})}
			r := startRigWith(t, readAhead, nil, func(cfg *Config) { cfg.JournalSink = sink }, "-p", "--resume", sessionID)
			release := sync.OnceFunc(func() { close(sink.release) })
			t.Cleanup(release)
			script := "script queued,started,init,row,"
			if kind != "toolblob" {
				script += "tool:before,"
			}
			script += kind + ":" + strconv.Itoa(size)
			if kind != "errorblob" {
				script += ",tool:after,result:self:1"
			}
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, script))
			r.expect("agent_start", nil)
			testwait.Receive(t, "the store to hold native output", sink.entered)
			r.quiet()
			release()
			switch kind {
			case "toolblob":
				frame := r.nextWithSummaries()
				if frame["type"] != "tool_execution_start" || frame["toolName"] != "big_tool" {
					t.Fatalf("first released frame is %v, want the oversized big_tool call", frame["type"])
				}
				args, _ := frame["args"].(map[string]any)
				value, _ := args["value"].(string)
				checkText(t, value, "")
				if tool := r.tool(); tool != "after" {
					t.Fatalf("next tool %q, want after", tool)
				}
			case "errorblob":
				if tool := r.tool(); tool != "before" {
					t.Fatalf("first tool %q, want before", tool)
				}
				frame := r.expect("message_end", nil)
				message, _ := frame["message"].(map[string]any)
				failure, _ := message["errorMessage"].(string)
				checkText(t, failure, "Claude Code: error_during_execution ")
			case "responseblob":
				if tool := r.tool(); tool != "before" {
					t.Fatalf("first tool %q, want before", tool)
				}
				if tool := r.tool(); tool != "after" {
					t.Fatalf("next tool %q, want after", tool)
				}
				logged := r.log.String()
				prefix := "interrupt control response " + interruptPrefix + "large-"
				start := strings.Index(logged, prefix)
				if start < 0 {
					t.Fatal("the durable oversized response never reached its normal handler")
				}
				rest := logged[start+len(prefix):]
				end := strings.Index(rest, ": success\n")
				if end < 0 {
					t.Fatal("the oversized response lost its success subtype")
				}
				checkText(t, rest[:end], "")
			}
			r.expect("agent_end", nil)
			r.takenOnceSynced(inbox, "send")
			if kind == "errorblob" {
				r.prompt("prompt", "script init,errorblob:"+strconv.Itoa(size))
				r.expect("agent_start", nil)
				frame := r.expect("message_end", nil)
				message, _ := frame["message"].(map[string]any)
				failure, _ := message["errorMessage"].(string)
				checkText(t, failure, "Claude Code: error_during_execution ")
				r.expect("agent_end", nil)
				result := r.expect("prompt_result", map[string]any{"id": "prompt", "status": "error"})
				detail, _ := result["error"].(map[string]any)
				text, _ := detail["message"].(string)
				checkText(t, text, "Claude Code: error_during_execution ")
			}
		})
	}
}

func TestNativeOutputWaitsForTheStoreNotOnlyLocalSync(t *testing.T) {
	sink := &heldOutputStore{entered: make(chan struct{}), release: make(chan struct{})}
	r := startRigWith(t, readAhead, nil, func(cfg *Config) { cfg.JournalSink = sink }, "-p", "--resume", sessionID)
	release := sync.OnceFunc(func() { close(sink.release) })
	t.Cleanup(release)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,tool:first,gate:end,result:self:1"))
	r.expect("agent_start", nil)
	select {
	case <-sink.entered:
	case frame := <-r.frames:
		t.Fatalf("native output reached the shim without entering its store append: %v", frame["type"])
	case <-time.After(deadlineWait(t)):
		t.Fatal("neither the store append nor output forwarding occurred")
	}
	r.quiet()
	release()
	if name := r.tool(); name != "first" {
		t.Fatalf("released tool %q, want first", name)
	}
}

func TestNativeMetadataSkipsUnretainedValidShapes(t *testing.T) {
	for _, line := range []string{
		`{"type":"user","isReplay":true,"uuid":"u","message":{"content":"echo text"}}`,
		`{"type":"user","message":null}`,
		`{"type":"assistant","message":{"id":"msg","content":[null,"text",{"type":"tool_use","id":"kept","name":"tool","input":{"value":"argument"}}]}}`,
	} {
		projected, err := projectNative(strings.NewReader(line))
		if err != nil {
			t.Fatalf("valid native line rejected by metadata projection: %v", err)
		}
		var head struct {
			Type    string `json:"type"`
			Message struct {
				Content []struct {
					ID string `json:"id"`
				} `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal(projected, &head); err != nil {
			t.Fatal(err)
		}
		if head.Type == "assistant" && !slices.ContainsFunc(head.Message.Content, func(block struct {
			ID string `json:"id"`
		}) bool {
			return block.ID == "kept"
		}) {
			t.Fatal("metadata projection lost the tool-use identity")
		}
	}
}

// stoppedSend is the fixture interruptedSend's lines are played from, as the turn of the Send
// "stoppable stopped-send.jsonl unechoed" (playStopFixture).
const stoppedSend = "stopped-send.jsonl"

// interruptedSend is the lines Claude Code 2.1.310 wrote for a tool call a Stop's interrupt ended
// (testdata/interrupt-tool.jsonl), in a turn the person's Send of dispatchUUID started: its echo
// names that UUID, its tool call has an id, and results, the tool call's output, come before
// Claude Code's answer to the interrupt.
func interruptedSend(t *testing.T, results []string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(packageTestdata, "interrupt-tool.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	recorded := strings.Split(strings.TrimSpace(string(raw)), "\n")
	lines := []string{recorded[0],
		`{"type":"user","isReplay":true,"uuid":"` + dispatchUUID + `","message":{"role":"user","content":[{"type":"text","text":"stoppable ` + stoppedSend + ` unechoed"}]}}`,
		`{"type":"assistant","message":{"id":"msg_stopped","content":[{"type":"tool_use","id":"toolu_stopped","name":"Bash"}]}}`}
	lines = append(lines, results...)
	return append(lines, recorded[3:]...)
}

// stoppedSendRig runs a bridge whose journal syncs through files, each sync held until the test
// frees it, and appends to sink, over a fake that plays lines as the turn of stoppedSend and reads
// the package's other fixtures as they are. storage, where set, holds Claude Code's unconfirmed
// output (Config.outputLines), and held, where set, takes its held reports (Config.Held).
func stoppedSendRig(t *testing.T, files *journalFiles, sink *journalStore, clock *stopClock, storage *nativeLines, held *fakeHeld, lines []string) *rig {
	t.Helper()
	testdata := t.TempDir()
	entries, err := os.ReadDir(packageTestdata)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if err := os.Symlink(filepath.Join(packageTestdata, entry.Name()), filepath.Join(testdata, entry.Name())); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(testdata, stoppedSend), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	files.holdSyncs(t)
	r := startRigWith(t, append([]string{fakeClaudeTestdataEnv + "=" + testdata}, readAhead...), clock, func(cfg *Config) {
		cfg.journalFile, cfg.JournalSink = files.open, sink
		if storage != nil {
			cfg.outputLines = storage
		}
		if held != nil {
			cfg.Held = held
		}
	}, "-p", "--resume", sessionID)
	// A row that fails while the store refuses leaves held output the bridge cannot drain: the
	// store takes appends again, and every bound runs out, so the rig's cleanup can end it.
	t.Cleanup(func() {
		storeRecordsAgain(files, sink, clock)
		clock.raise(time.Hour)
	})
	return r
}

// refuse has the store refuse every append with err from now on, or take appends again where err
// is nil.
func (s *journalStore) refuse(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failure = err
}

// storeRecordsAgain has the store take appends again, syncs no longer held, and lets the bridge's
// journal try again on its clock.
func storeRecordsAgain(files *journalFiles, sink *journalStore, clock *stopClock) {
	freeHeldSyncs(files)
	sink.refuse(nil)
	clock.raise(rereadDelay)
}

// stopAnsweredOrBound gives the stop id until its bound to be answered, and fires that bound on
// clock where nothing answered it, so that a stop only its bound answers is answered not_taken.
func (r *rig) stopAnsweredOrBound(clock *stopClock, id string) {
	r.t.Helper()
	if testwait.Holds(stopBound, 5*time.Millisecond, func() bool { return strings.Contains(r.log.String(), "stop "+id+" of turn ") }) {
		return
	}
	clock.mu.Lock()
	defer clock.mu.Unlock()
	for _, timer := range clock.waiting {
		if timer.length == stopBound {
			timer.fires <- time.Unix(0, 0)
			return
		}
	}
	r.t.Fatalf("stop %s has no bound armed", id)
}

// heldUntilMargin holds that the stop id, settled from lines held behind its pending records, has
// no answer and, within a few seconds, says it waits for those lines, its press being past; and
// then fires its margin, pendingMargin before its bound, alone on clock, so that the stop's next
// answer is the one its margin gives.
func (r *rig) heldUntilMargin(clock *stopClock, stop *inboxClient, id string) {
	r.t.Helper()
	stop.noAnswer()
	loggedWithin(r.t, r, "stop "+id+" answers once the lines it settled from are acted on")
	clock.mu.Lock()
	defer clock.mu.Unlock()
	for i, timer := range clock.waiting {
		if timer.length == stopMargin {
			clock.waiting = slices.Delete(clock.waiting, i, i+1)
			timer.fires <- time.Unix(0, 0)
			return
		}
	}
	r.t.Fatalf("stop %s has no margin armed", id)
}

// stopTook is how long the bridge logged the stop id took to be answered.
func (r *rig) stopTook(id string) time.Duration {
	r.t.Helper()
	for _, line := range strings.Split(r.log.String(), "\n") {
		_, answer, found := strings.Cut(line, "stop "+id+" of turn ")
		if !found {
			continue
		}
		var ms int64
		if _, took, found := strings.Cut(answer, " in "); found {
			if _, err := fmt.Sscanf(took, "%d ms", &ms); err == nil {
				return time.Duration(ms) * time.Millisecond
			}
		}
	}
	r.t.Fatalf("the bridge logged no answer of stop %s:\n%s", id, r.log)
	return 0
}

// abortedTurnEnds reads the frames of the held lines of stoppedSend's turn, acted on in order: its
// tool call, then the aborted step's end and the turn's.
func (r *rig) abortedTurnEnds() {
	r.t.Helper()
	if name := r.tool(); name != "Bash" {
		r.t.Fatalf("the bridge forwarded tool %q, want Bash", name)
	}
	if message, _ := r.expect("message_end", nil)["message"].(map[string]any); message["stopReason"] != "aborted" {
		r.t.Fatalf("the step ended %v, want aborted", message)
	}
	r.expect("agent_end", nil)
}

// spooledLines is the lines records hold the bytes of: the data of their output records, in
// order, cut after each newline.
func spooledLines(t *testing.T, records []JournalRecord) []string {
	t.Helper()
	var data []byte
	for _, record := range records {
		if record.Kind != JournalOutput || len(record.Data) == 0 {
			continue
		}
		if record.Bytes != len(record.Data) || len(record.Data) > nativeReadBuffer {
			t.Fatalf("output part has Bytes=%d and %d data bytes", record.Bytes, len(record.Data))
		}
		data = append(data, record.Data...)
	}
	lines := strings.SplitAfter(string(data), "\n")
	return lines[:len(lines)-1]
}

// A Stop while the store refuses the turn's output: Claude Code's result, which says the interrupt
// ended the turn, waits behind the tool call whose output record the store refuses. Two person's
// Sends wait queued behind the turn, never handed over: claude-envoy 7.3.0's own line, which stays
// pending, and a current client's line, which is refused frame_unrecorded and held record_unsaved
// as the store begins to refuse, as a Send that comes then is. The Stop is answered stopped from
// that held result within its bound, and withdraws both, naming each. Claude Code is handed
// neither once the store records again and the held lines are acted on in order, nor the current
// client's Send when its plugin offers it again, which is answered withdrawn. Once the journal
// holds the withdrawals, a restarted bridge answers each Send's line, and 7.3.0's card of its
// Send, withdrawn again, and hands none over.
func TestAStopIsAnsweredFromAHeldResultAndWithdrawsTheQueuedSends(t *testing.T) {
	const second = "77777777-7777-4777-8777-777777777772"
	files, sink, clock, held := &journalFiles{}, &journalStore{}, &stopClock{}, &fakeHeld{}
	r := stoppedSendRig(t, files, sink, clock, nil, held, interruptedSend(t, nil))
	journalStarts(t, files)
	w := r.idleWatch()
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "stoppable "+stoppedSend+" unechoed"))
	heldSync(t, files, "the handover's sync").free()
	turn := w.turnState("watch", true)
	r.expect("agent_start", nil)
	take := heldSync(t, files, "the take's sync")
	sends := []map[string]any{releasedSendLine(releasedCardMessage, "say must not run"), marked("second", second, "say must not run either")}
	person := r.dialInbox()
	for _, send := range sends {
		person.writeLine(send)
	}
	r.logged("Envoy delivery second waits")
	sink.refuse(errors.New("the store stopped"))
	take.free()
	r.logged("the journal cannot record")
	r.reported(held, heldCall{method: "Message", message: "dispatch-second", reason: HeldRecordUnsaved})
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.release("stop-result")
	r.stopAnsweredOrBound(clock, "stop")
	stop.stopAnswer("stop", "stopped", releasedCardMessage, "dispatch-second")
	if took := r.stopTook("stop"); took >= stopBound {
		t.Fatalf("the stop was answered in %v, past its bound of %v", took, stopBound)
	}
	withdrawn := "withdrawn by a stop of turn " + turn
	person.deliveryAnswer(releasedCardMessage, withdrawn, "withdrawn")
	person.refusedAs("second", codeFrameUnrecorded)
	r.quiet()
	storeRecordsAgain(files, sink, clock)
	r.abortedTurnEnds()
	w.turnState("watch", false)
	if got := inbox.answer(); got.ID != "send" || got.Code != codeTakeUnrecorded {
		t.Fatalf("the Send was answered %+v, want its take, which the store refused, %s", got, codeTakeUnrecorded)
	}
	r.waitFor("the journal to hold both withdrawals", func() bool { return len(r.journalOf(JournalWithdrawn)) == 2 })
	person.writeLine(sends[1])
	person.deliveryAnswer("second", withdrawn, "withdrawn")
	r.quiet()
	if strings.Contains(r.recorded(), "must not run") || r.journalHolds(JournalHandover, second) != nil {
		t.Fatalf("Claude Code read a withdrawn Send, or the journal holds its handover:\n%s", r.recorded())
	}
	again := r.restarted()
	sent := again.dialInbox()
	for _, send := range sends {
		sent.writeLine(send)
	}
	sent.deliveryAnswer(releasedCardMessage, withdrawn, "withdrawn")
	sent.deliveryAnswer("second", withdrawn, "withdrawn")
	cards := again.dialInbox()
	cards.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, releasedCardBody)))
	cards.deliveryAnswer(releasedCardEvent, withdrawn, "withdrawn")
	again.quiet()
	if strings.Contains(again.recorded(), "must not run") || again.writes(heldTag(releasedCardEvent)) != 0 || userWritesIn(again.recorded()) != 0 {
		t.Fatalf("after the restart Claude Code read a withdrawn Send or its card:\n%s", again.recorded())
	}
}

// restarted ends r and runs a bridge of the same session from the journal r left, with its
// syncs free and no store.
func (r *rig) restarted() *rig {
	r.t.Helper()
	return r.restartedWith(nil)
}

// restartedWith is restarted with prepare, where set, readying the Claude configuration directory
// of the restarted bridge, the restored transcript among it, before Run starts.
func (r *rig) restartedWith(prepare func(config string)) *rig {
	r.t.Helper()
	r.end()
	data, err := os.ReadFile(claudelaunch.JournalPath(filepath.Dir(r.record), sessionID))
	if err != nil {
		r.t.Fatal(err)
	}
	return restartRig(r.t, &journalFiles{}, nil, readAhead, nil, func(config string) {
		path := claudelaunch.JournalPath(config, sessionID)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			r.t.Fatal(err)
		}
		if prepare != nil {
			prepare(config)
		}
	}, "-p", "--resume", sessionID)
}

// The Stop at the 8 MiB bound: with the store refusing, Claude Code's tool results fill the
// bridge's cap of unconfirmed output, and Claude Code waits on its stdout with its answer to the
// interrupt and its result behind them. While the Stop waits, the bridge reads on past the cap into
// its spool, and logs how far, so the Stop is answered stopped from the held result within its
// bound. Once the store records again every line is acted on in order, and the journal holds the
// bytes of each line the bridge spooled exactly as Claude Code wrote it.
func TestAStopAtTheReadCapReadsOnIntoTheSpool(t *testing.T) {
	results := make([]string, 72)
	for i := range results {
		results[i] = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_stopped","content":"` +
			fmt.Sprintf("%02d ", i) + strings.Repeat("x", 150<<10) + `"}]}}`
	}
	lines := interruptedSend(t, results)
	files, sink, clock, storage := &journalFiles{}, &journalStore{}, &stopClock{}, &nativeLines{}
	r := stoppedSendRig(t, files, sink, clock, storage, nil, lines)
	journalStarts(t, files)
	w := r.idleWatch()
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "stoppable "+stoppedSend+" unechoed"))
	heldSync(t, files, "the handover's sync").free()
	turn := w.turnState("watch", true)
	r.expect("agent_start", nil)
	take := heldSync(t, files, "the take's sync")
	sink.refuse(errors.New("the store stopped"))
	take.free()
	r.logged("unconfirmed native bytes reached its cap")
	if _, peak := storage.memory(); peak > recordingBacklogLimit {
		t.Fatalf("unconfirmed native output reached %d bytes before the stop, cap %d", peak, recordingBacklogLimit)
	}
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	// The fake takes the release only as it reaches its result, behind every line before it.
	if err := os.WriteFile(filepath.Join(filepath.Dir(r.record), "stop-result"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.stopAnsweredOrBound(clock, "stop")
	stop.stopAnswer("stop", "stopped")
	if took := r.stopTook("stop"); took >= stopBound {
		t.Fatalf("the stop was answered in %v, past its bound of %v", took, stopBound)
	}
	r.logged(fmt.Sprintf("past its cap of %d bytes, into the spool", recordingBacklogLimit))
	r.logged("bytes read past the cap wait in the spool")
	r.quiet()
	if _, peak := storage.memory(); peak > recordingBacklogLimit+stopSpoolLimit {
		t.Fatalf("unconfirmed native output reached %d bytes, past the cap and the spool's bound of %d", peak, recordingBacklogLimit+stopSpoolLimit)
	}
	storeRecordsAgain(files, sink, clock)
	r.abortedTurnEnds()
	w.turnState("watch", false)
	if got := inbox.answer(); got.ID != "send" || got.Code != codeTakeUnrecorded {
		t.Fatalf("the Send was answered %+v, want its take, which the store refused, %s", got, codeTakeUnrecorded)
	}
	// Each tool result is spooled for its length, and each line after them for being read past
	// the cap: the journal holds their bytes, and those of no line kept in memory. The fake writes
	// its answer to the interrupt with the interrupt's request id (fakeClaudeReply), and names the
	// Send in its result, as Claude Code 2.1.310 does (named).
	want := make([]string, 0, len(lines)-3)
	for _, line := range lines[3:] {
		switch {
		case strings.Contains(line, `"type":"control_response"`):
			fakeClaudeReply(func(reply []byte) { line = string(reply) }, []byte(line), interruptPrefix+"1")
		case strings.Contains(line, `"type":"result"`):
			var result map[string]any
			if err := json.Unmarshal([]byte(line), &result); err != nil {
				t.Fatal(err)
			}
			result["user_message_uuids"], result["user_message_uuid"] = []string{dispatchUUID}, dispatchUUID
			named, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			line = string(named)
		}
		want = append(want, line+"\n")
	}
	for _, source := range []struct {
		name    string
		records []JournalRecord
	}{{"the store", sink.stored(t)}, {"the journal file", r.journal()}} {
		got := spooledLines(t, source.records)
		if len(got) != len(want) {
			t.Fatalf("%s holds the bytes of %d lines, want Claude Code's %d from its first tool result on", source.name, len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s holds line %d as %d bytes unlike the %d Claude Code wrote", source.name, i+3, len(got[i]), len(want[i]))
			}
		}
	}
}
