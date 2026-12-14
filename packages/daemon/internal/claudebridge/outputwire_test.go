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
// is recorded, naming the frame, its response and the tool, and forwarded only once that record
// is durable; the turn's later lines wait behind it in order.
func TestOutputOfAnUnsealedTurnIsForwardedOnlyOnceItsRecordIsDurable(t *testing.T) {
	files := &journalFiles{}
	files.holdSyncs(t)
	r := journalRig(t, files, nil, readAhead, nil, "-p", "--resume", sessionID)
	journalStarts(t, files)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,echo,tool:toolu_1,result:self:1,completed"))
	heldSync(t, files, "the handover's sync").free()
	r.expect("agent_start", nil)
	heldSync(t, files, "the take's sync").free()
	if got := inbox.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
		t.Fatalf("answer = %+v, want taken", got)
	}
	output := heldSync(t, files, "the output record's sync")
	r.quiet()
	records := r.journalOf(JournalOutput)
	want := JournalRecord{Kind: JournalOutput, Handovers: []JournalAttempt{{ID: "send", UUID: dispatchUUID}}, MessageID: "msg_toolu_1", ToolUseIDs: []string{"toolu_1"}}
	if len(records) != 1 || !slices.Equal(records[0].Handovers, want.Handovers) || records[0].MessageID != want.MessageID || !slices.Equal(records[0].ToolUseIDs, want.ToolUseIDs) {
		t.Fatalf("output records %+v, want one like %+v", records, want)
	}
	output.free()
	if name := r.tool(); name != "toolu_1" {
		t.Fatalf("the bridge forwarded tool %q, want toolu_1", name)
	}
	r.expect("agent_end", nil)
	heldSync(t, files, "the sealed record's sync").free()
	r.waitFor("the turn's sealed record", func() bool {
		sealed := r.journalOf(JournalSealed)
		return len(sealed) == 1 && slices.Equal(sealed[0].Handovers, want.Handovers)
	})
}

// B: the output record names every frame of the turn that was not answered not taken: here a frame
// whose step ended with a result that named no input, taken by its transcript row, and the next
// frame Claude Code ran after it.
func TestAnOutputRecordNamesEveryFrameOfItsTurn(t *testing.T) {
	r := journalRig(t, &journalFiles{}, nil, readAhead, nil, "-p", "--resume", sessionID)
	first := r.dialInbox()
	first.writeLine(marked("first", dispatchUUID, "script init,row,result:empty:1"))
	r.expect("agent_start", nil)
	second := r.dialInbox()
	second.writeLine(marked("second", exactUUID, "script init,echo,tool:toolu_2,result:both:1"))
	want := []JournalAttempt{{ID: "first", UUID: dispatchUUID}, {ID: "second", UUID: exactUUID}}
	r.waitFor("the output record of toolu_2 naming both frames", func() bool {
		return slices.ContainsFunc(r.journalOf(JournalOutput), func(record JournalRecord) bool {
			return slices.Equal(record.ToolUseIDs, []string{"toolu_2"}) && slices.Equal(record.Handovers, want)
		})
	})
}

// B: while the journal cannot be written during a turn that holds a hand-over, whether that frame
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
				if got := inbox.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
					t.Fatalf("answer = %+v, want taken", got)
				}
			}
			failNextSync(t, files, heldSync(t, files, "the output record's sync"))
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
		})
	}
}

// C3 with C1's coverage: output observed while the journal could not be written, then the journal
// writable again before the bridge ends: the held output's records are in the journal, so the
// restart does not hand the frame over again; with no take it is undecided and owned.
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
	data, err := os.ReadFile(JournalPath(filepath.Dir(first.record), sessionID))
	if err != nil {
		t.Fatal(err)
	}
	first.end()
	second := restartRig(t, &journalFiles{}, nil, readAhead, nil, func(config string) {
		path := JournalPath(config, sessionID)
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
	if got := inbox.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
		t.Fatalf("the sealed turn answered %+v", got)
	}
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

// B, past the cap: while the journal cannot record, the bridge holds at most recordingBacklogLimit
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

// B and C, a held sync and a kill: with the journal healthy, Claude Code's model answer reaches it
// through the capture, recorded first, and the bridge reads a tool_use whose output record's sync
// is held. Nothing of it is forwarded; the bridge is killed and the restore drops every byte not
// synced, so the journal holds the hand-over and the answer recorded after it, and no output
// record. The restart does not hand the frame over again: undecided and owned (B3).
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
	data, err := os.ReadFile(JournalPath(filepath.Dir(first.record), sessionID))
	if err != nil {
		t.Fatal(err)
	}
	output.free()
	first.end()
	if strings.Contains(string(data), `"kind":"output"`) || !strings.Contains(string(data), `"kind":"response"`) {
		t.Fatalf("the restored journal holds an output record or no answer:\n%s", data)
	}
	second := restartRig(t, &journalFiles{}, nil, readAhead, nil, func(config string) {
		path := JournalPath(config, sessionID)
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
	j, err := OpenJournal(context.Background(), JournalOptions{Path: JournalPath(t.TempDir(), "session"), Sink: sink, openFile: files.open})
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
// the store is blocked. Stop still reaches Claude Code and answers at its existing bound; once
// the store returns, every chunk and the completion record precede normal handling.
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
	stopped := r.requestStop("stop", turn)
	r.waitFor("a stop bound to be armed", func() bool {
		clock.mu.Lock()
		defer clock.mu.Unlock()
		return slices.ContainsFunc(clock.waiting, func(timer stopTimer) bool { return timer.length == turnStopTimeout })
	})
	r.waitInterrupts(1)
	clock.mu.Lock()
	for _, timer := range clock.waiting {
		if timer.length == turnStopTimeout {
			timer.fires <- time.Unix(0, 0)
			break
		}
	}
	clock.mu.Unlock()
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
	expected := sha256.New()
	_, _ = io.WriteString(expected, `{"type":"user","message":{"content":[{"type":"tool_result","content":"`)
	part := strings.Repeat("x", 32<<10)
	for n := size; n > 0; n -= len(part) {
		_, _ = io.WriteString(expected, part)
	}
	_, _ = io.WriteString(expected, "\"}]}}\n")
	actual, count := sha256.New(), 0
	for _, record := range sink.stored(t) {
		if record.Kind == JournalOutput && len(record.Data) > 0 {
			if record.Bytes != len(record.Data) || len(record.Data) > nativeReadBuffer {
				t.Fatalf("output chunk has Bytes=%d and %d data bytes", record.Bytes, len(record.Data))
			}
			_, _ = actual.Write(record.Data)
			count += len(record.Data)
		}
	}
	if !bytes.Equal(actual.Sum(nil), expected.Sum(nil)) || count <= size {
		t.Fatalf("released native bytes = %d, sha256 %x, want full line sha256 %x", count, actual.Sum(nil), expected.Sum(nil))
	}
	_, peak := storage.memory()
	t.Logf("native bytes=%d sha256=%x peak unconfirmed budget including reader=%d", count, actual.Sum(nil), peak)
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
				j, err := OpenJournal(context.Background(), JournalOptions{Path: JournalPath(t.TempDir(), "session"), Sink: sink, openFile: files.open})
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
			script := "script queued,started,init,"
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
			if got := inbox.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
				t.Fatalf("the named result answered %+v, want taken", got)
			}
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
