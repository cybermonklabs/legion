package claudebridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const dispatchUUID = "33333333-3333-4333-8333-333333333333"

func nativeFixture(t *testing.T, text string) Config {
	t.Helper()
	config := t.TempDir()
	directory := filepath.Join(config, "projects", "project")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "session.jsonl"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Config{SessionID: "session", Env: []string{"CLAUDE_CONFIG_DIR=" + config}}
}

// unreadableNativeFixture is a session whose transcript is a directory, which every read of the
// native transcript fails on.
func unreadableNativeFixture(t *testing.T) Config {
	t.Helper()
	config := t.TempDir()
	if err := os.MkdirAll(filepath.Join(config, "projects", "project", "session.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	return Config{SessionID: "session", Env: []string{"CLAUDE_CONFIG_DIR=" + config}}
}

// deliverReconciled hands b d as Run's loop does, and then, as the loop takes it once the read
// ends, the snapshot of the native transcript that d's UUID sent b to read (readNative).
func deliverReconciled(t *testing.T, b *bridge, d delivery) {
	t.Helper()
	b.deliver(d)
	if b.reading == nil {
		t.Fatal("a delivery with a native UUID started no read of the native transcript")
	}
	b.reconciled(<-b.reading)
}

// Only newline-terminated rows are read, and the offset the read answers is just past the last of
// them, which is where the next read starts (readNativeFile): a row still being written is read
// whole there. A complete line that holds no transcript row proves no write, and its bytes count
// as read, so it stops neither this read nor the next. Where a row was appended to a fragment a
// killed process left, the line is the fragment followed by that whole row, and the row is read,
// however many braces the fragment holds and whatever its strings hold.
func TestNativeWritesReadTheRowThatEndsEachTerminatedLine(t *testing.T) {
	complete := `{"type":"user","uuid":"` + dispatchUUID + `","message":{"role":"user"}}`
	fragment := `{"type":"user","uuid":"an-interrupted-row","message":{"role":"us`
	braces := `{"type":"assistant","message":{"content":"` + strings.Repeat("{", 1100)
	quoted := `{"type":"user","uuid":"` + dispatchUUID + `","message":{"role":"user","content":"an open { brace"},` +
		`"toolUseResult":{"stdout":"a close } brace","said":"a \"{\" quoted","cwd":"C:\\"}}`
	cutInString := `{"type":"assistant","message":{"content":"text","note":{ "a cut`
	for _, row := range []struct {
		name    string
		text    string
		written bool
		end     int
	}{
		{name: "empty"},
		{name: "complete row", text: complete + "\n", written: true, end: len(complete) + 1},
		{name: "complete row before fragment", text: complete + "\n" + `{"type":`, written: true, end: len(complete) + 1},
		{name: "fragment alone", text: `{"type":`},
		{name: "valid JSON without newline", text: complete},
		{name: "malformed completed row", text: "{invalid}\n", end: len("{invalid}\n")},
		{name: "malformed completed row before complete row", text: "{invalid}\n" + complete + "\n", written: true, end: len("{invalid}\n") + len(complete) + 1},
		{name: "no part of the line parses, before complete row", text: fragment + "\n" + complete + "\n", written: true, end: len(fragment) + len(complete) + 2},
		{name: "row appended after fragment", text: fragment + complete + "\n", written: true, end: len(fragment) + len(complete) + 1},
		{name: "row appended after fragment cut inside a string", text: `{"type":"user","uuid":"an-inter` + complete + "\n", written: true, end: len(`{"type":"user","uuid":"an-inter`) + len(complete) + 1},
		{name: "row appended after fragment that holds over a thousand braces", text: braces + complete + "\n", written: true, end: len(braces) + len(complete) + 1},
		{name: "row whose strings hold braces, an escaped quote and an escaped backslash, appended after fragment cut inside a string", text: cutInString + quoted + "\n", written: true, end: len(cutInString) + len(quoted) + 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			rows := nativeRows{written: make(map[string]struct{}), dropped: make(map[string]struct{})}
			end, _, err := readNativeWrites(strings.NewReader(row.text), rows)
			if err != nil {
				t.Fatalf("readNativeWrites error = %v, want none", err)
			}
			written := rows.written
			_, found := written[dispatchUUID]
			if found != row.written || len(written) > 1 {
				t.Fatalf("native UUIDs = %v, want target written %t", written, row.written)
			}
			if end != int64(row.end) {
				t.Fatalf("readNativeWrites ended at %d, want %d: just past the last complete row", end, row.end)
			}
		})
	}
}

func TestDispatchSendReconcilesCompleteNativeRowsWhileTheFinalRowIsBeingWritten(t *testing.T) {
	complete := `{"type":"user","uuid":"` + dispatchUUID + `","message":{"role":"user"}}`
	for _, row := range []struct {
		name    string
		text    string
		written bool
	}{
		{name: "written before fragment", text: complete + "\n" + `{"type":`, written: true},
		{name: "partial fragment alone", text: `{"type":"user","uuid":"` + dispatchUUID},
		{name: "valid JSON without newline", text: complete},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg := nativeFixture(t, row.text)
			bridge := &bridge{cfg: cfg, turn: "turn", log: log.New(io.Discard, "", 0)}
			withTestJournal(t, bridge)
			answer := make(chan InboxAnswer, 1)
			deliverReconciled(t, bridge, delivery{id: "envelope", uuid: dispatchUUID, content: "words", answer: answer})
			if row.written {
				settleJournal(t, bridge)
				select {
				case got := <-answer:
					if !got.OK {
						t.Fatal(got.Error)
					}
				default:
					t.Fatal("a complete native write was not acknowledged")
				}
				if len(bridge.queue) != 0 || len(bridge.taking) != 0 {
					t.Fatal("a complete native write was injected again")
				}
			} else {
				select {
				case got := <-answer:
					t.Fatalf("a final fragment settled an unwritten Send: %+v", got)
				default:
				}
				if len(bridge.queue) != 1 || bridge.queue[0].uuid != dispatchUUID {
					t.Fatal("a final fragment prevented the unwritten Send from being queued")
				}
			}
		})
	}
}

// A process killed while it appended a row leaves a fragment with no newline, and the resumed
// process's next row completes that line: a complete row that is not JSON. It proves no write,
// and the read goes on past it, so it finds the delivery's row after it, and the next read starts
// past both.
func TestADeliveryIsTakenWhereACompleteRowThatIsNotJSONComesBeforeItsRow(t *testing.T) {
	malformed := `{"type":"user","uuid":"an-interrupted-row` + `{"type":"assistant","uuid":"the-resumed-row","message":{"role":"assistant"}}` + "\n"
	text := malformed + nativeRow(dispatchUUID)
	bridge := &bridge{cfg: nativeFixture(t, text), turn: "turn", log: log.New(io.Discard, "", 0)}
	withTestJournal(t, bridge)
	answer := make(chan InboxAnswer, 1)
	deliverReconciled(t, bridge, delivery{id: "envelope", uuid: dispatchUUID, content: "words", answer: answer})
	settleJournal(t, bridge)
	select {
	case got := <-answer:
		if !got.OK {
			t.Fatalf("the delivery whose row follows a row that is not JSON was answered %+v, want it taken", got)
		}
	default:
		t.Fatal("a row that is not JSON left the delivery whose row follows it unanswered")
	}
	if len(bridge.queue) != 0 || len(bridge.taking) != 0 {
		t.Fatal("the delivery the transcript records was queued to be written again")
	}
	if len(bridge.nativeFiles) != 1 {
		t.Fatalf("the read ended in %d transcript files, want 1", len(bridge.nativeFiles))
	}
	for path, file := range bridge.nativeFiles {
		if file.end != int64(len(text)) {
			t.Fatalf("the next read of %s starts at %d, want %d: past the row that is not JSON and the row after it", path, file.end, len(text))
		}
	}
}

func TestDispatchSendWrittenNativeUUIDSuppressesAReplayCardAfterRestart(t *testing.T) {
	cfg := nativeFixture(t, `{"type":"user","uuid":"`+dispatchUUID+`","message":{"role":"user","content":"original words"}}`+"\n")
	bridge := &bridge{cfg: cfg, turn: "turn", log: log.New(io.Discard, "", 0)}
	withTestJournal(t, bridge)
	answer := make(chan InboxAnswer, 1)
	deliverReconciled(t, bridge, delivery{id: "new-envelope-id", uuid: dispatchUUID, content: "envoy: a replay card with other text", answer: answer})
	settleJournal(t, bridge)
	if got := <-answer; !got.OK {
		t.Fatal(got.Error)
	}
	if len(bridge.queue) != 0 || len(bridge.taking) != 0 {
		t.Fatal("the native turn was queued a second time as a card")
	}
}

// The test above is a card line that carries its Send's UUID. claude-envoy 7.3.0's card line
// carries neither the UUID nor the message: after a restart its redelivery of a Send whose attempt
// it recorded as handled is the card alone, which names the Send only in its envelope's header. A
// card of a Send whose attempt the restart holds is answered from that attempt, by the card's own
// id, and never handed to Claude Code: refused plainly while the attempt is undecided, so that
// client's later deliveries go on, taken once it is decided taken, and nothing recorded under the
// card's own identity.
func TestAReleasedCardOfARecoveredSendIsAnsweredFromItsAttempt(t *testing.T) {
	line, err := userLine(releasedCardBody, nil, releasedCardMessage)
	if err != nil {
		t.Fatal(err)
	}
	handover := JournalRecord{Kind: JournalHandover, ID: releasedCardMessage, UUID: releasedCardMessage,
		DispatchMessageID: releasedCardMessage, Line: line}
	undecided := JournalRecord{Kind: JournalUndecided, ID: releasedCardMessage, UUID: releasedCardMessage}
	card := releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, releasedCardBody))
	restored := func(config string) {
		writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), nativeRow(releasedCardMessage))
	}
	t.Run("undecided, then taken at the next restart", func(t *testing.T) {
		r := journalRig(t, &journalFiles{}, nil, readAhead, []JournalRecord{handover}, "-p", "--resume", sessionID)
		r.logged("the restart leaves attempt " + releasedCardMessage + " undecided")
		inbox := r.dialInbox()
		inbox.writeLine(card)
		r.cardNotHandedOver(releasedCardEvent, releasedCardMessage)
		inbox.plainlyRefused(releasedCardEvent)
		r.quiet()
		r.journalNamesNoCard(releasedCardEvent)
		seed := r.journal()
		r.end()

		next := restartRig(t, &journalFiles{}, nil, readAhead, seed, restored, "-p", "--resume", sessionID)
		again := next.dialInbox()
		again.writeLine(card)
		next.cardNotHandedOver(releasedCardEvent, releasedCardMessage)
		if got := again.answer(); got != (InboxAnswer{ID: releasedCardEvent, OK: true}) {
			t.Fatalf("the card of the Send the restart took got %+v, want taken by its own id", got)
		}
		next.quiet()
		if n := userWritesIn(next.recorded()); n != 0 {
			t.Fatalf("Claude Code read %d user messages, want none:\n%s", n, next.recorded())
		}
		next.journalNamesNoCard(releasedCardEvent)
	})
	t.Run("taken once the decision is durable", func(t *testing.T) {
		files := &journalFiles{}
		files.holdSyncs(t)
		r := restartRig(t, files, nil, readAhead, []JournalRecord{handover, undecided}, restored, "-p", "--resume", sessionID)
		journalStarts(t, files)
		decision := heldSync(t, files, "the restart's take decision")
		inbox := r.dialInbox()
		inbox.writeLine(card)
		// Every frame waits behind the held decision; what follows its release shows whether the
		// card is handed over.
		r.logged("Envoy delivery " + releasedCardEvent)
		inbox.noAnswer()
		files.mu.Lock()
		files.hold = false
		files.mu.Unlock()
		decision.free()
		if got := inbox.answer(); got != (InboxAnswer{ID: releasedCardEvent, OK: true}) {
			t.Fatalf("the card got %+v once the Send's decision was durable, want taken by its own id", got)
		}
		if n := userWritesIn(r.recorded()); n != 0 {
			t.Fatalf("Claude Code read %d user messages, want none:\n%s", n, r.recorded())
		}
		r.quiet()
		r.journalNamesNoCard(releasedCardEvent)
	})
}

// cardNotHandedOver waits for the bridge to answer the card of Envoy event event from the attempt
// of Dispatch message message, or to hand some user message to Claude Code, and fails on the
// latter.
func (r *rig) cardNotHandedOver(event, message string) {
	r.t.Helper()
	r.waitFor("the card to be answered from its Send's attempt or handed over", func() bool {
		return strings.Contains(r.log.String(), "Envoy delivery "+event+" is a card of Dispatch message "+message) ||
			userWritesIn(r.recorded()) > 0
	})
	if n := userWritesIn(r.recorded()); n != 0 {
		r.t.Fatalf("Claude Code read %d user messages, want none: the card of a Send the bridge holds was handed over:\n%s", n, r.recorded())
	}
}

// journalNamesNoCard holds that the journal records nothing under the identity a card of Envoy
// event event would have of its own: its id, or the UUID the bridge derives from it.
func (r *rig) journalNamesNoCard(event string) {
	r.t.Helper()
	for _, record := range r.journal() {
		if record.ID == event || record.UUID == heldTag(event) {
			r.t.Fatalf("the journal records the card under its own identity: %+v", record)
		}
	}
}

func TestDispatchSendWithoutItsNativeUUIDStillArrivesAndOnlyItsExactEchoAcknowledgesIt(t *testing.T) {
	cfg := nativeFixture(t, `{"type":"user","uuid":"another-native-turn","message":{"role":"user","content":"same words"}}`+"\n")
	bridge := &bridge{cfg: cfg, turn: "turn", log: log.New(io.Discard, "", 0)}
	journal := withTestJournal(t, bridge)
	answer := make(chan InboxAnswer, 1)
	deliverReconciled(t, bridge, delivery{id: "envelope", uuid: dispatchUUID, content: "same words", answer: answer})
	if len(bridge.queue) != 1 {
		t.Fatal("an unwritten Send was suppressed by matching text")
	}
	bridge.taking, bridge.queue = bridge.queue, nil
	bridge.echoed("another-native-turn")
	select {
	case <-answer:
		t.Fatal("another UUID acknowledged this Send")
	default:
	}
	bridge.echoed(dispatchUUID)
	select {
	case got := <-answer:
		t.Fatalf("the Send was answered %+v before its take was durable", got)
	default:
	}
	settleJournal(t, bridge)
	if got := <-answer; !got.OK {
		t.Fatal(got.Error)
	}
	records := journal.Records()
	if len(bridge.taking) != 0 || len(records) != 1 || records[0].Kind != JournalTake || records[0].UUID != dispatchUUID || records[0].Evidence != JournalEvidenceEcho {
		t.Fatalf("the exact native echo did not take its Send durably: taking %v, journal %+v", bridge.taking, records)
	}
}

// A first read of the native transcript that fails proves nothing: it neither acknowledges nor
// refuses the Send that waited for it, which keeps its place in the queue unsent, and the bridge
// reads again on its clock (rereadDelay).
func TestDispatchSendDoesNotSuppressOrInjectWhenNativeReconciliationFails(t *testing.T) {
	cfg := unreadableNativeFixture(t)
	bridge := &bridge{cfg: cfg, turn: "turn", log: log.New(io.Discard, "", 0)}
	answer := make(chan InboxAnswer, 1)
	deliverReconciled(t, bridge, delivery{id: "envelope", uuid: dispatchUUID, content: "words", answer: answer})
	select {
	case got := <-answer:
		t.Fatalf("a failed first read answered the Send it could not reconcile: %+v", got)
	default:
	}
	if len(bridge.queue) != 1 || bridge.queue[0].uuid != dispatchUUID || len(bridge.taking) != 0 {
		t.Fatal("a failed first read dropped the Send or injected a possibly duplicated turn")
	}
	if bridge.retryRead == nil {
		t.Fatal("a failed first read left the Send waiting with no read put off to decide it")
	}
}

func TestDispatchSendNativeLifecycleRunsTheNextQueuedDelivery(t *testing.T) {
	rig := newRig(t, "-p", "--resume", sessionID)
	inbox := rig.dialInbox()
	if err := json.NewEncoder(inbox.conn).Encode(InboxDelivery{ID: "first", UUID: dispatchUUID, Content: "wait first-result"}); err != nil {
		t.Fatal(err)
	}
	rig.expect("agent_start", nil)
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "first", OK: true}) {
		t.Fatalf("first native input: %+v", answer)
	}
	inbox.deliver("next", "say next delivery")
	rig.logged("Envoy delivery next waits for the next step")
	rig.release("first-result")
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "next", OK: true}) {
		t.Fatalf("delivery after the native input: %+v", answer)
	}
	rig.expect("agent_end", nil)
	rig.quiet()
}

// nativeRow is one complete native user row of uuid, as Claude Code appends it to the transcript.
func nativeRow(uuid string) string {
	return `{"type":"user","uuid":"` + uuid + `","message":{"role":"user"}}` + "\n"
}

// Claude Code's own transcript lookup follows a project directory that is a link
// (packages/claude-envoy's findClaudeTranscript), so a Send whose row a transcript there holds is
// written: the bridge must find that UUID and not give the Send to Claude Code again after a
// restart. A regular file in the projects directory, and a link to one, are no project
// directory: the read passes over both, and a Send no transcript records still arrives.
func TestDispatchSendReconcilesATranscriptInALinkedProjectDirectory(t *testing.T) {
	r := newRig(t, "-p", "--resume", sessionID)
	projects := filepath.Join(filepath.Dir(r.record), "projects")
	elsewhere := t.TempDir()
	project, file := filepath.Join(elsewhere, "project"), filepath.Join(elsewhere, "file")
	for _, directory := range []string{projects, project} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeFile := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(filepath.Join(project, sessionID+".jsonl"), nativeRow(dispatchUUID))
	// Neither file is a transcript: a read that took either for one would find the later Send's
	// row there, and never give that Send to Claude Code.
	const unwritten = "44444444-4444-4444-8444-444444444444"
	writeFile(file, nativeRow(unwritten))
	writeFile(filepath.Join(projects, sessionID+".jsonl"), nativeRow(unwritten))
	for link, target := range map[string]string{"linked-project": project, "linked-file": file} {
		if err := os.Symlink(target, filepath.Join(projects, link)); err != nil {
			t.Fatal(err)
		}
	}
	inbox := r.dialInbox()
	inbox.writeLine(InboxDelivery{ID: "written", UUID: dispatchUUID, Message: "dispatch-written", Content: "say written in a linked project"})
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "written", OK: true}) {
		t.Fatalf("the Send its linked transcript records was answered %+v, want it acknowledged", answer)
	}
	if strings.Contains(r.recorded(), "say written in a linked project") || r.state("written") {
		t.Fatalf("Claude Code was given a Send its linked transcript records as written:\n%s", r.recorded())
	}
	inbox.writeLine(InboxDelivery{ID: "unwritten", UUID: unwritten, Message: "dispatch-unwritten", Content: "say not yet written"})
	r.expect("agent_start", nil)
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "unwritten", OK: true}) {
		t.Fatalf("the Send no transcript records was answered %+v, want it taken", answer)
	}
	r.expect("agent_end", nil)
	if !strings.Contains(r.recorded(), `"text":"say not yet written"`) {
		t.Fatalf("Claude Code never read the Send no transcript records:\n%s", r.recorded())
	}
}

// holdTranscript makes this session's native transcript, under the rig's CLAUDE_CONFIG_DIR, a
// named pipe. The bridge's read of it then lasts until the test writes its rows and closes it
// (finishTranscript): a reconciliation as long as the test chooses, whatever the machine's speed,
// where a long transcript would be only as long as the machine makes it.
func (r *rig) holdTranscript() string {
	r.t.Helper()
	return r.holdTranscriptIn("project")
}

// holdTranscriptIn is holdTranscript in the project directory named project. A pipe in a
// directory other than the one the fake Claude Code writes its rows to (fakeTranscript) holds
// each read of the transcript, which reads every project directory in the order of their names,
// while that file stays a file: a read waits on the pipe before it reads the fake's rows where
// project's name sorts before "project", and after it where it sorts after. It also makes the
// empty project directory failRead fails a read in (unreadableProject), here, before any read
// lists the project directories, which a read does once, as it starts (nativeWrites). A read the
// bridge starts that no transcriptRead meets waits in its open of the pipe, so the cleanup opens
// and closes a write end, which ends that read before the rig's own cleanup ends the bridge.
func (r *rig) holdTranscriptIn(project string) string {
	r.t.Helper()
	projects := filepath.Join(filepath.Dir(r.record), "projects")
	directory := filepath.Join(projects, project)
	for _, d := range []string{directory, filepath.Join(projects, unreadableProject)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			r.t.Fatal(err)
		}
	}
	path := filepath.Join(directory, sessionID+".jsonl")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() {
		if end, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = end.Close()
		}
	})
	return path
}

// unreadableProject is the project directory failRead fails a read in: "~" sorts after every
// letter, so a read reaches it after every held transcript.
const unreadableProject = "~unreadable"

// transcriptRead waits for the bridge to open the held transcript at path and answers its write
// end, which the test holds open so that the bridge's read waits on it. It opens that end once,
// write-only and waiting: the open returns once a reader holds the pipe, so its return is the
// bridge's read under way, and it counts as a writer from its start, so the bridge's read never
// finds the pipe without one. A non-blocking open retried until a reader came would not do:
// gVisor before its commit d6786915 counts each one that fails as a writer that opened and closed,
// so a read whose open overlaps one returns at once, reads to EOF and closes, and leaves no reader
// for any later open. The cleanup closes the write end, which ends a read still waiting whatever
// the test's outcome, so the rig's own cleanup can end the bridge; where no reader came, a
// non-blocking read-only open first ends the write-only open's wait.
func (r *rig) transcriptRead(path string) *os.File {
	r.t.Helper()
	type writeEnd struct {
		file *os.File
		err  error
	}
	opened := make(chan writeEnd, 1)
	go func() {
		file, err := os.OpenFile(path, os.O_WRONLY, 0)
		opened <- writeEnd{file, err}
	}()
	var end *writeEnd
	r.t.Cleanup(func() {
		if end == nil {
			reader, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
			if err != nil {
				r.t.Errorf("end the wait of the held transcript's write-only open: %v", err)
				return
			}
			e := <-opened
			_ = reader.Close()
			end = &e
		}
		if end.file != nil {
			_ = end.file.Close()
		}
	})
	r.waitFor("the bridge to open the native transcript", func() bool {
		select {
		case e := <-opened:
			end = &e
			return true
		default:
			return false
		}
	})
	if end.err != nil {
		r.t.Fatal(end.err)
	}
	return end.file
}

// finishTranscript writes rows to the held transcript and closes it, which ends the bridge's read.
func finishTranscript(t *testing.T, transcript *os.File, rows string) {
	t.Helper()
	if _, err := transcript.WriteString(rows); err != nil {
		t.Fatal(err)
	}
	if err := transcript.Close(); err != nil {
		t.Fatal(err)
	}
}

// A Send's native UUID is reconciled against the session's transcript, which can be long. While
// that read is under way the bridge still serves the turn: a Stop reaches Claude Code as its
// interrupt, and Claude Code's output, the stopped turn's end among it, reaches the daemon. Once
// the transcript shows the Send written, the Send is acknowledged and never given to Claude Code
// again, and the Stop names it as no withdrawal: a Stop never names a written Send.
func TestDispatchSendReconciliationLeavesAStopAndClaudeCodesOutputRunning(t *testing.T) {
	r := newRigOn(t, &stopClock{}, "--resume", sessionID)
	transcript := r.holdTranscript()
	turn := r.beginStopPrompt(toolStop)
	inbox := r.dialInbox()
	inbox.writeLine(InboxDelivery{ID: "native", UUID: dispatchUUID, Message: "dispatch-native", Content: "say written before the restart"})
	reading := r.transcriptRead(transcript)
	c := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.release("stop-result")
	r.endPrompt("prompt", true)
	finishTranscript(t, reading, nativeRow(dispatchUUID))
	inbox.deliveryAnswer("native", "", "")
	c.stopAnswer("stop", "stopped")
	if r.state("after the transcript") || strings.Contains(r.recorded(), "say written before the restart") {
		t.Fatalf("Claude Code was given a Send its transcript records as written:\n%s", r.recorded())
	}
}

// A bridge told to stop while it reads the transcript ends within its own bound on its clock, as
// it does at any other moment (TestTheBridgeEndsWithAnInboxClientConnected), and answers the Send
// it could not reconcile with an error: no write of it was proven, so the Send stays owed and
// Claude Code never read it.
//
// The row reads that answer before it raises the clock. The answer waits on no timer of the
// clock: the stop's SIGTERM ends Claude Code, and once its exit and the end of its stdout reach
// the loop, the loop answers the Send and closes the inbox (Run). On a raised clock, the inbox's
// flush bound (inboxFlushTimeout) would fire the moment the close asks for it and pass the
// connection's write deadline, which can come before the inbox writes the answer the loop already
// gave, and the client would read the connection's end instead. Raised once the answer is read,
// the clock still runs every timer of the stop to the full bound, counted from the raise.
func TestDispatchSendReconciliationLeavesTheBridgeFreeToEnd(t *testing.T) {
	clock := &stopClock{}
	r := newRigOn(t, clock, "--resume", sessionID)
	transcript := r.holdTranscript()
	inbox := r.dialInbox()
	inbox.writeLine(InboxDelivery{ID: "native", UUID: dispatchUUID, Message: "dispatch-native", Content: "say never reconciled"})
	r.transcriptRead(transcript)
	r.stopped()
	if answer := inbox.answer(); answer.ID != "native" || answer.OK || answer.Error == "" {
		t.Fatalf("the Send the bridge ended before reconciling was answered %+v, want an error", answer)
	}
	clock.raise(Grace + drainTimeout + inboxFlushTimeout + flushTimeout)
	select {
	case code := <-r.done:
		r.done <- code
	case <-time.After(deadlineWait(t)):
		t.Fatalf("the bridge told to stop while it read the native transcript did not end, %s before the test binary's deadline; the bridge logged:\n%s", deadlineMargin, r.log)
	}
	if strings.Contains(r.recorded(), "say never reconciled") {
		t.Fatalf("Claude Code read a Send whose transcript was never read:\n%s", r.recorded())
	}
}

// A Send whose reconciliation is under way keeps its place: a delivery that comes after it waits
// behind it, starting no turn of its own, while the bridge still answers the daemon. Once the
// transcript shows the Send unwritten, the Send is Claude Code's next user message and the later
// delivery the step after it.
func TestDispatchSendReconciliationKeepsTheDeliveryOrderAndAnswersTheDaemon(t *testing.T) {
	r := newRig(t, "-p", "--resume", sessionID)
	transcript := r.holdTranscript()
	inbox := r.dialInbox()
	inbox.writeLine(InboxDelivery{ID: "first", UUID: dispatchUUID, Message: "dispatch-first", Content: "say the reconciled send"})
	reading := r.transcriptRead(transcript)
	inbox.deliver("second", "say the later delivery")
	r.quiet()
	if r.state("reconciling") {
		t.Fatal("a turn started while the first Send was still being reconciled")
	}
	finishTranscript(t, reading, nativeRow("another-native-turn"))
	r.expect("agent_start", nil)
	for _, id := range []string{"first", "second"} {
		if answer := inbox.answer(); answer != (InboxAnswer{ID: id, OK: true}) {
			t.Fatalf("the inbox answered %+v, want %s taken", answer, id)
		}
	}
	r.expect("agent_end", nil)
	recorded := r.recorded()
	first := strings.Index(recorded, `"text":"say the reconciled send"`)
	if second := strings.Index(recorded, `"text":"say the later delivery"`); first < 0 || second < first {
		t.Fatalf("Claude Code did not read the reconciled Send before the delivery after it:\n%s", recorded)
	}
}

// A Send whose transcript read is still held when its Stop's turn ends stays the Stop's to
// withdraw: once the transcript shows it unwritten, the Stop withdraws it and names it, and Claude
// Code never reads it. A read that fails proves neither: the Send is neither refused nor
// withdrawn, and the Stop waits on for a read that succeeds, as
// TestAStopInTheGapAfterAFailedFirstReadWaitsForAReadThatSucceeds follows to its end.
func TestDispatchSendReconciledAfterItsStopsTurnEndedIsTheStopsToWithdraw(t *testing.T) {
	for _, row := range []struct {
		name      string
		withdrawn bool
	}{
		{name: "unwritten", withdrawn: true},
		{name: "unreadable"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRigOn(t, &stopClock{}, "--resume", sessionID)
			transcript := r.holdTranscript()
			turn := r.beginStopPrompt(toolStop)
			inbox := r.dialInbox()
			inbox.writeLine(InboxDelivery{ID: "native", UUID: dispatchUUID, Message: "dispatch-native", Content: "say captured by the stop"})
			reading := r.transcriptRead(transcript)
			c := r.requestStop("stop", turn)
			r.waitInterrupts(1)
			r.release("stop-result")
			r.endPrompt("prompt", true)
			if row.withdrawn {
				finishTranscript(t, reading, nativeRow("another-native-turn"))
				inbox.deliveryAnswer("native", "withdrawn by a stop of turn "+turn, "withdrawn")
				c.stopAnswer("stop", "stopped", "dispatch-native")
			} else {
				r.failRead(transcript, reading, 1)
				inbox.noAnswer()
				c.noAnswer()
			}
			r.quiet()
			if r.state("after the transcript") || strings.Contains(r.recorded(), "say captured by the stop") {
				t.Fatalf("Claude Code was given the Send its Stop captured:\n%s", r.recorded())
			}
		})
	}
}

// A Stop captures only what was queued before it. A Send the transcript shows written while the
// Stop's turn still runs leaves the capture, and a delivery that comes after the Stop is no
// capture of it, whatever place the written Send held: it starts the next turn.
func TestDispatchSendReconciledBeforeItsStopsTurnEndsLeavesALaterDeliveryToRun(t *testing.T) {
	r := newRigOn(t, &stopClock{}, "--resume", sessionID)
	transcript := r.holdTranscript()
	turn := r.beginStopPrompt(toolStop)
	inbox := r.dialInbox()
	inbox.writeLine(InboxDelivery{ID: "native", UUID: dispatchUUID, Message: "dispatch-native", Content: "say written before the restart"})
	reading := r.transcriptRead(transcript)
	c := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	finishTranscript(t, reading, nativeRow(dispatchUUID))
	inbox.deliveryAnswer("native", "", "")
	inbox.person("after", "dispatch-after", "say after the stop")
	r.logged("Envoy delivery after waits")
	r.release("stop-result")
	c.stopAnswer("stop", "stopped")
	r.endPrompt("prompt", true)
	r.expect("agent_start", nil)
	inbox.deliveryAnswer("after", "", "")
	r.expect("agent_end", nil)
	if recorded := r.recorded(); strings.Contains(recorded, "say written before the restart") || !strings.Contains(recorded, `"text":"say after the stop"`) {
		t.Fatalf("Claude Code did not read only the delivery after the Stop:\n%s", recorded)
	}
}

// A Stop never waits on the transcript's read: its turn ended interrupted, so its bound passing
// while that read decides what it withdraws answers it stopped, naming nothing
// (answerWhileReading). The Send it captured stays its own: once the read shows it unwritten, it is
// withdrawn, late and unnamed, and never reaches Claude Code. The head answered such a Stop
// not_taken and ran the Send after the stopped turn.
func TestDispatchSendReconciledPastItsStopsBoundIsStillTheStops(t *testing.T) {
	clock := &stopClock{}
	r := newRigOn(t, clock, "--resume", sessionID)
	transcript := r.holdTranscript()
	turn := r.beginStopPrompt(toolStop)
	inbox := r.dialInbox()
	inbox.writeLine(InboxDelivery{ID: "native", UUID: dispatchUUID, Message: "dispatch-native", Content: "say kept past the bound"})
	reading := r.transcriptRead(transcript)
	c := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.release("stop-result")
	r.endPrompt("prompt", true)
	clock.raise(stopBound)
	c.stopAnswer("stop", "stopped")
	finishTranscript(t, reading, nativeRow("another-native-turn"))
	inbox.deliveryAnswer("native", "withdrawn by a stop of turn "+turn, "withdrawn")
	r.quiet()
	if strings.Contains(r.recorded(), `"text":"say kept past the bound"`) {
		t.Fatalf("Claude Code read the Send a Stop that stopped its turn took out:\n%s", r.recorded())
	}
}

// A Send still waiting for the transcript's read when the step of a daemon prompt ends is no step
// of that prompt's turn, as a delivery still in flight is none (result): the turn ends there, with
// the prompt's own prompt_result. Once the read shows the Send unwritten, it is Claude Code's next
// user message, after the prompt, in a turn of its own that carries no prompt_result. Once the
// read shows it written, it is acknowledged and starts nothing.
func TestDispatchSendStillReconcilingAtAPromptsResultIsATurnOfItsOwn(t *testing.T) {
	for _, row := range []struct {
		name    string
		rows    string
		written bool
	}{
		{name: "unwritten", rows: nativeRow("another-native-turn")},
		{name: "written", rows: nativeRow(dispatchUUID), written: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, "-p", "--resume", sessionID)
			transcript := r.holdTranscript()
			r.prompt("p1", "wait r1")
			r.expect("agent_start", nil)
			inbox := r.dialInbox()
			inbox.writeLine(InboxDelivery{ID: "native", UUID: dispatchUUID, Message: "dispatch-native", Content: "say queued behind the prompt"})
			reading := r.transcriptRead(transcript)
			r.logged("Envoy delivery native waits for the next step")
			r.release("r1")
			r.endPrompt("p1", false)
			if r.state("reconciling") {
				t.Fatal("the prompt's turn still ran after its prompt_result")
			}
			r.quiet()
			finishTranscript(t, reading, row.rows)
			if !row.written {
				r.expect("agent_start", nil)
			}
			if answer := inbox.answer(); answer != (InboxAnswer{ID: "native", OK: true}) {
				t.Fatalf("the Send was answered %+v, want it taken", answer)
			}
			if !row.written {
				r.expect("agent_end", nil)
			}
			r.quiet()
			recorded := r.recorded()
			prompt := strings.Index(recorded, `"text":"wait r1"`)
			send := strings.Index(recorded, `"text":"say queued behind the prompt"`)
			if prompt < 0 || (send < 0) != row.written || send >= 0 && send < prompt {
				t.Fatalf("Claude Code read the prompt and the Send out of order, or read a written Send:\n%s", recorded)
			}
		})
	}
}

// A daemon prompt that starts a turn while an earlier Stop still waits for the transcript's read
// runs as any other turn. The earlier Stop settles against its own turn and what it captured, and
// names that turn in its withdrawal; the later turn gets no interrupt and no step of the Send, and
// ends with its own prompt_result.
func TestDispatchSendReconciliationLeavesALaterPromptsTurnToItself(t *testing.T) {
	r := newRigOn(t, &stopClock{}, "--resume", sessionID)
	transcript := r.holdTranscript()
	w := r.idleWatch()
	first := r.startWatchedPrompt(w, toolStop)
	inbox := r.dialInbox()
	inbox.writeLine(InboxDelivery{ID: "native", UUID: dispatchUUID, Message: "dispatch-native", Content: "say captured by the first stop"})
	reading := r.transcriptRead(transcript)
	c := r.requestStop("stop", first)
	r.waitInterrupts(1)
	r.release("stop-result")
	r.endPrompt("prompt", true)
	w.turnState("watch", false)
	r.prompt("later", "wait later-result")
	if later := w.turnState("watch", true); later == first {
		t.Fatal("the later prompt's turn reused the stopped turn's id")
	}
	r.expect("agent_start", nil)
	finishTranscript(t, reading, nativeRow("another-native-turn"))
	inbox.deliveryAnswer("native", "withdrawn by a stop of turn "+first, "withdrawn")
	c.stopAnswer("stop", "stopped", "dispatch-native")
	r.release("later-result")
	r.endPrompt("later", false)
	w.turnState("watch", false)
	r.quiet()
	r.expectInterrupts(1)
	if recorded := r.recorded(); strings.Contains(recorded, "say captured by the first stop") || !strings.Contains(recorded, `"text":"wait later-result"`) {
		t.Fatalf("Claude Code did not read the later prompt alone:\n%s", recorded)
	}
}

// writes is how many user messages of uuid the bridge wrote to the fake Claude Code.
func (r *rig) writes(uuid string) int {
	return writesIn(r.recorded(), uuid)
}

// writesIn is how many user messages of uuid recorded, one read of the fake Claude Code's record
// (rig.recorded), shows the bridge wrote.
func writesIn(recorded, uuid string) int {
	n := 0
	for _, line := range strings.Split(recorded, "\n") {
		if strings.HasPrefix(line, "in ") && strings.Contains(line, `"type":"user"`) && strings.Contains(line, `"uuid":"`+uuid+`"`) {
			n++
		}
	}
	return n
}

// userWritesIn is how many user messages of any UUID recorded shows the bridge wrote.
func userWritesIn(recorded string) int {
	n := 0
	for _, line := range strings.Split(recorded, "\n") {
		if strings.HasPrefix(line, "in ") && strings.Contains(line, `"type":"user"`) {
			n++
		}
	}
	return n
}

// stepEnds waits for the turn a delivery started to begin and to end: the step's result has
// reached the bridge.
func (r *rig) stepEnds() {
	r.t.Helper()
	r.expect("agent_start", nil)
	r.expect("agent_end", nil)
}

// notTaken is the inbox's answer to delivery id that Claude Code ended its step without taking.
func notTaken(id string) InboxAnswer {
	return InboxAnswer{ID: id, Error: errNotTaken.Error()}
}

// droppedAtPrompt is the inbox's answer to delivery id that a prompt_check result named, which
// Claude Code never runs again.
func droppedAtPrompt(id string) InboxAnswer {
	return InboxAnswer{ID: id, Error: errNotTaken.Error(), Drop: droppedAtPromptCheck}
}

// Claude Code 2.1.310 writes a user message that holds <local-command-stdout> or <bash-stdout> to
// its transcript and answers it, but echoes none of it (fakeClaude plays it so). Such a delivery
// is answered as taken at its step's end, once the read of the transcript after that end finds
// its row, and Envoy's redelivery of it is answered as taken at once: Claude Code reads it once.
func TestADeliveryClaudeCodeWroteWithoutAnEchoIsTakenAtItsStepsEnd(t *testing.T) {
	for _, row := range []struct{ name, body string }{
		{name: "local-command-stdout", body: "<local-command-stdout>the person pasted this block</local-command-stdout>"},
		{name: "bash-stdout", body: "<bash-stdout>the person pasted this output</bash-stdout>"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			delivery := InboxDelivery{ID: "pasted", UUID: dispatchUUID, Message: "dispatch-pasted", Content: row.body}
			inbox.writeLine(delivery)
			r.stepEnds()
			if answer := inbox.answer(); answer != (InboxAnswer{ID: "pasted", OK: true}) {
				t.Fatalf("the delivery Claude Code wrote to its transcript with no echo was answered %+v, want it taken; the bridge logged:\n%s", answer, r.log)
			}
			inbox.writeLine(delivery)
			if answer := inbox.answer(); answer != (InboxAnswer{ID: "pasted", OK: true}) {
				t.Fatalf("the redelivery of a delivery Claude Code took was answered %+v, want it taken", answer)
			}
			r.quiet()
			if n := r.writes(dispatchUUID); n != 1 {
				t.Fatalf("the bridge wrote the delivery to Claude Code %d times, want once:\n%s", n, r.recorded())
			}
		})
	}
}

// A process killed while it appended a row leaves a fragment with no newline, which a read stops
// before. Where Claude Code then appends the delivery's row to the same file, the next complete
// line is the fragment followed by that whole row: the read after the step finds the row, so the
// delivery is taken, and Claude Code is written it once.
func TestADeliveryWhoseRowCompletesAnInterruptedRowIsTakenAndWrittenOnce(t *testing.T) {
	r := newRig(t, "-p", "--resume", sessionID)
	r.transcriptHolds(nativeRow("an-earlier-native-turn") + `{"type":"user","uuid":"an-interrupted-row","message":{"role":"us`)
	inbox := r.dialInbox()
	inbox.writeLine(InboxDelivery{ID: "pasted", UUID: dispatchUUID, Message: "dispatch-pasted", Content: "<bash-stdout>the person pasted this output</bash-stdout>"})
	r.stepEnds()
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "pasted", OK: true}) {
		t.Fatalf("the delivery whose row followed a fragment on its line was answered %+v, want it taken; the bridge logged:\n%s", answer, r.log)
	}
	r.quiet()
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("the bridge wrote the delivery to Claude Code %d times, want once:\n%s", n, r.recorded())
	}
}

// A Claude Code that reports no lifecycle state of its inputs (A3b(ii-b)) leaves a delivery it
// ended its step without writing or echoing to the read of the transcript after that step. A read
// that finds no row may have passed a write still to come, and absence decides an undecided frame
// only in a restart's recovery, so the delivery is undecided: owned, answered undecided where its
// line is marked take_receipts and left pending where it is not, and never written again. Envoy's
// redelivery of it is answered the same way and never written, and a later delivery waits behind
// it. Where Claude Code reports states, the same delivery is undecided at its bound
// (TestAReadWithoutTheRowLeavesAFrameUndecided). A head that answers it not taken has Envoy deliver
// it again while Claude Code may still run the line it holds.
func TestADeliveryClaudeCodeNeitherWroteNorEchoedIsUndecidedAndItsRedeliveryIsHeld(t *testing.T) {
	for _, row := range []struct {
		name   string
		marked bool
	}{
		{name: "marked take_receipts", marked: true},
		{name: "unmarked"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startRig(t, noLifecycle, nil, "-p", "--resume", sessionID)
			held := r.holdTranscriptIn("held")
			inbox := r.dialInbox()
			delivery := InboxDelivery{ID: "dropped", UUID: dispatchUUID, Message: "dispatch-dropped", Content: "dropped say never taken", TakeReceipts: row.marked}
			inbox.writeLine(delivery)
			finishTranscript(t, r.transcriptRead(held), "")
			r.stepEnds()
			inbox.noAnswer()
			finishTranscript(t, r.transcriptRead(held), "")
			undecidedAndHeld(t, r, inbox, delivery)
		})
	}
}

// undecidedAndHeld fails t unless delivery, whose step ended without its echo and whose read after
// that step found no row of it, is undecided: answered so where its line is marked take_receipts,
// and its request pending where it is not. Envoy's redelivery of it, which it writes on inbox again,
// must be answered the same way, a later delivery must wait behind it, and the bridge must have
// written Claude Code the first line of it alone.
func undecidedAndHeld(t *testing.T, r *rig, inbox *inboxClient, delivery InboxDelivery) {
	t.Helper()
	r.logged("Envoy delivery " + delivery.ID + " is undecided: the read of the native transcript after its step found no row of it")
	answered := func() {
		t.Helper()
		if delivery.TakeReceipts {
			inbox.undecidedAnswer(delivery.ID)
		} else {
			inbox.noAnswer()
		}
	}
	answered()
	inbox.writeLine(delivery)
	answered()
	later := r.dialInbox()
	later.writeLine(InboxDelivery{ID: "later", UUID: "44444444-4444-4444-8444-444444444444", Message: "dispatch-later", Content: "say later", TakeReceipts: delivery.TakeReceipts})
	r.logged("Envoy delivery later waits behind an input Claude Code has not decided")
	if n := userWritesIn(r.recorded()); n != 1 {
		t.Fatalf("the bridge wrote Claude Code %d lines, want the first line of %s alone:\n%s", n, delivery.ID, claudeRead(r.recorded()))
	}
}

// A person's Send of the current claude-envoy, marked rehand_uuid, that a Claude Code reporting no
// lifecycle state ended its step without writing or echoing, and whose read after that step finds
// no row, is answered undecided: nothing shows the line left Claude Code's queue. Envoy's
// redelivery is answered undecided too and goes to Claude Code under no uuid, though its client
// would take a row id of the bridge's own. Claude Code then runs the line it still held, whose echo
// takes the Send, and its settled line follows: the Send ran once, under its own uuid. A bridge
// that hands the redelivery over under a new row id has it run twice, once under each id. A Send E
// taken first gives the read a transcript to find no row in.
func TestARedeliveryOfALineAReadFoundNoRowOfWaitsForThatLinesOwnEvidence(t *testing.T) {
	r := startRig(t, append(slices.Clone(readAhead), noLifecycle...), &stopClock{}, "-p", "--resume", sessionID)
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "late"), nil, 0o600) })
	receipts := r.rehandReceipts("receipts")
	inbox := r.dialInbox()
	inbox.writeLine(rehanded("e", cancelE, "say e"))
	takenUnder(t, r, inbox, receipts, "e", "")
	inbox.writeLine(rehanded("send", dispatchUUID, "script init,result:self:0,gate:late,init,echo,assistant,result:self:1"))
	if got := inbox.lineFor("the answer of send"); got.ID != "send" || got.OK || got.Code != codeUndecided {
		t.Fatalf("answer = %+v, want undecided; the bridge logged:\n%s", got, r.log)
	}
	inbox.writeLine(rehanded("send", dispatchUUID, "say the redelivery must not be written"))
	if got := inbox.lineFor("the redelivery's answer"); got.ID != "send" || got.OK || got.Code != codeUndecided {
		t.Fatalf("the redelivery got %+v, want undecided; the bridge logged:\n%s", got, r.log)
	}
	r.release("late")
	settledUnder(t, r, receipts, "send", "")
	if n, words := ownRows(t, rigTranscript(r), dispatchUUID), strings.Contains(claudeRead(r.recorded()), "must not be written"); n != 1 || words {
		t.Fatalf("Claude Code's transcript holds %d rows of the Send, want one, and the redelivery's words reached it: %t\n%s", n, words, claudeRead(r.recorded()))
	}
}

// Envoy's redelivery of a delivery whose step ended without its echo, coming while the read of the
// transcript after that step is under way, is not written to Claude Code: it waits for that read,
// whose answer answers both, taken where the transcript holds the row and undecided where it does
// not.
func TestARedeliveryDuringTheReadGetsTheReadsAnswerAndIsNotWrittenAgain(t *testing.T) {
	for _, row := range []struct {
		name, body string
		marked     bool
		answered   func(*inboxClient)
	}{
		{name: "written", body: "<local-command-stdout>the person pasted this block</local-command-stdout>",
			answered: func(c *inboxClient) { c.deliveryAnswer("pasted", "", "") }},
		{name: "unwritten", body: "dropped say never taken", marked: true,
			answered: func(c *inboxClient) { c.undecidedAnswer("pasted") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startRig(t, noLifecycle, nil, "-p", "--resume", sessionID)
			held := r.holdTranscriptIn("held")
			inbox := r.dialInbox()
			delivery := InboxDelivery{ID: "pasted", UUID: dispatchUUID, Message: "dispatch-pasted", Content: row.body, TakeReceipts: row.marked}
			inbox.writeLine(delivery)
			finishTranscript(t, r.transcriptRead(held), "")
			r.stepEnds()
			inbox.noAnswer()
			reading := r.transcriptRead(held)
			inbox.writeLine(delivery)
			r.logged("Envoy delivery pasted joins the read of the native transcript its UUID waits for")
			r.quiet()
			inbox.noAnswer()
			finishTranscript(t, reading, "")
			// The delivery's answer, then its redelivery's.
			row.answered(inbox)
			row.answered(inbox)
			r.quiet()
			if n := r.writes(dispatchUUID); n != 1 {
				t.Fatalf("the bridge wrote the delivery to Claude Code %d times, want once:\n%s", n, r.recorded())
			}
		})
	}
}

// Each read of the transcript after a step reads on from where the last one ended. A transcript
// cut shorter than that end, or replaced by another file, is read from its start: an offset kept
// past either would miss the row Claude Code wrote, or start in the middle of one. Last, the test
// rewrites, in place, every byte the reads have read as one row of the same length, the row of a
// delivery Claude Code then drops, neither writing nor echoing it. A read that parsed those bytes
// again would find that row and answer the delivery taken; one that reads on finds none and leaves
// it undecided, which holds every later delivery back. The deliveries' UUIDs differ outside their
// low 31 bits, as different messages' UUIDs do: UUIDs equal in all but those are one message's
// (familyOf).
func TestEachReadOfTheTranscriptStartsWhereTheLastEnded(t *testing.T) {
	r := startRig(t, noLifecycle, nil, "-p", "--resume", sessionID)
	path := filepath.Join(filepath.Dir(r.record), "projects", "project", sessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(nativeRow("an-earlier-native-turn")), 0o600); err != nil {
		t.Fatal(err)
	}
	inbox := r.dialInbox()
	take := func(id, uuid string) {
		t.Helper()
		inbox.writeLine(InboxDelivery{ID: id, UUID: uuid, Content: "<bash-stdout>" + id + "</bash-stdout>"})
		r.stepEnds()
		if answer := inbox.answer(); answer != (InboxAnswer{ID: id, OK: true}) {
			t.Fatalf("delivery %s, which Claude Code wrote to its transcript, was answered %+v, want it taken; the bridge logged:\n%s", id, answer, r.log)
		}
	}
	take("first", "44444441-4444-4444-8444-444444444444")

	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	take("second", "44444443-4444-4444-8444-444444444444")

	replacement := path + ".new"
	if err := os.WriteFile(replacement, []byte(nativeRow("a-replaced-transcript-"+strings.Repeat("p", 4096))), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	take("third", "44444444-4444-4444-8444-444444444444")

	const dropped = "44444445-4444-4444-8444-444444444444"
	read, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	head, tail := `{"type":"user","uuid":"`+dropped+`","message":{"role":"user"},"pad":"`, `"}`+"\n"
	pad := int(read.Size()) - len(head) - len(tail)
	if pad < 0 {
		t.Fatalf("the %d bytes the reads have read are too few to rewrite as a row of %s", read.Size(), dropped)
	}
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt([]byte(head+strings.Repeat("p", pad)+tail), 0); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	inbox.writeLine(InboxDelivery{ID: "dropped", UUID: dropped, Content: "dropped say never taken"})
	r.stepEnds()
	r.logged("Envoy delivery dropped is undecided: the read of the native transcript after its step found no row of it")
	inbox.noAnswer()
}

// readFails ends the bridge's read of the held transcript at path and fails that read (failRead).
func (r *rig) readFails(path string, n int) {
	r.t.Helper()
	r.failRead(path, r.transcriptRead(path), n)
}

// failRead ends the bridge's read of the held transcript at path through its write end, reading,
// and fails that read on a transcript that cannot be read, a directory, in the project directory
// holdTranscriptIn made after every other (unreadableProject). It waits for the bridge to log
// that read's failure, the nth failed read of the rig, and then takes the directory away: the read
// has ended by then, and the next one opens that project directory only once it has read the held
// transcript, which waits for the test (transcriptRead).
func (r *rig) failRead(path string, reading *os.File, n int) {
	r.t.Helper()
	unreadable := filepath.Join(filepath.Dir(filepath.Dir(path)), unreadableProject, sessionID+".jsonl")
	if err := os.Mkdir(unreadable, 0o700); err != nil {
		r.t.Fatal(err)
	}
	finishTranscript(r.t, reading, "")
	within(r.t, r, fmt.Sprintf("failed read %d of the native transcript", n), func() bool {
		return strings.Count(r.log.String(), "the read of the native transcript failed") >= n
	})
	if err := os.Remove(unreadable); err != nil {
		r.t.Fatal(err)
	}
}

// readSucceeds ends the bridge's read of the held transcript at path with rows, and waits for the
// bridge to log that read's end, the nth read of the rig that succeeded.
func (r *rig) readSucceeds(path, rows string, n int) {
	r.t.Helper()
	finishTranscript(r.t, r.transcriptRead(path), rows)
	r.waitFor(fmt.Sprintf("read %d of the native transcript to succeed", n), func() bool {
		return strings.Count(r.log.String(), "bytes of the native transcript in") >= n
	})
}

// unreconciled reads the inbox's next answer, which must refuse delivery id as a delivery a read
// of the transcript that failed leaves: ok:false, no code, and the read's failure.
func (c *inboxClient) unreconciled(id string) {
	c.t.Helper()
	var got stopWireAnswer
	c.readLine(&got)
	if got.ID != id || got.OK || got.Code != "" || !strings.HasPrefix(got.Error, "cannot reconcile this delivery with the native transcript") {
		c.t.Fatalf("delivery answer %+v, want %s refused as a delivery the transcript's reads could not reconcile", got, id)
	}
}

// A read of the transcript after the step that fails proves nothing about the delivery the step
// ended without echoing, though the part it read holds its row: the delivery is not answered, and
// the bridge reads again rereadDelay later on its clock. That read succeeds and finds the row, so
// the delivery is taken, and Claude Code is written it once.
func TestAFailedReadLeavesTheDeliveryToTheNextReadThatFindsItsRow(t *testing.T) {
	clock := &stopClock{}
	r := newRigOn(t, clock, "-p", "--resume", sessionID)
	spoiled := r.holdTranscriptIn("spoiled")
	inbox := r.dialInbox()
	inbox.writeLine(InboxDelivery{ID: "pasted", UUID: dispatchUUID, Message: "dispatch-pasted", Content: "<local-command-stdout>the person pasted this block</local-command-stdout>"})
	r.readSucceeds(spoiled, "", 1)
	r.stepEnds()
	r.readFails(spoiled, 1)
	inbox.noAnswer()
	clock.raise(rereadDelay)
	r.readSucceeds(spoiled, "", 2)
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "pasted", OK: true}) {
		t.Fatalf("the delivery the read after a failed one found was answered %+v, want it taken", answer)
	}
	r.quiet()
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("the bridge wrote the delivery to Claude Code %d times, want once:\n%s", n, r.recorded())
	}
}

// A delivery Claude Code neither wrote nor echoed is not answered at a failed read either: it waits
// for the next read, which succeeds and finds no row of it, so it is undecided, its request pending,
// and Envoy's redelivery is held the same way and never written (undecidedAndHeld).
func TestAFailedReadThenAReadWithoutTheRowLeavesTheDeliveryUndecidedAndHoldsItsRedelivery(t *testing.T) {
	clock := &stopClock{}
	r := startRig(t, noLifecycle, clock, "-p", "--resume", sessionID)
	held := r.holdTranscriptIn("held")
	inbox := r.dialInbox()
	delivery := InboxDelivery{ID: "dropped", UUID: dispatchUUID, Message: "dispatch-dropped", Content: "dropped say never taken"}
	inbox.writeLine(delivery)
	r.readSucceeds(held, "", 1)
	r.stepEnds()
	r.readFails(held, 1)
	inbox.noAnswer()
	clock.raise(rereadDelay)
	r.readSucceeds(held, "", 2)
	undecidedAndHeld(t, r, inbox, delivery)
}

// Reads of the transcript that keep failing hold a person's Send whose step ended without its
// echo for unreadBound from that step's end, on the bridge's clock, and no longer: at the bound
// the Send is refused transcript_unread, which says whether Claude Code wrote it is unknown and
// proves no write. Until a read succeeds, its redelivery is refused the same way, unwritten, and
// starts a read; once one succeeds, the snapshot decides the next redelivery, here taken by the
// row Claude Code wrote. Claude Code is written the Send once.
//
// A fresh session's bridge asks its clock for no initialize bound, so the clock runs the bridge's
// own timers alone, one after another, each to its full length: the second read comes at
// rereadDelay, and the bound the step's end started at rereadDelay + 3*unreadBound, after the
// bound the Send's wait for the first read took, which that read ended, and the bound its
// hand-over started, which its step's end ended, and before the timer of the third read, which
// the clock never reaches.
func TestReadsThatKeepFailingRefuseAPersonsSendTranscriptUnreadAtTheBound(t *testing.T) {
	clock := &stopClock{}
	r := startRig(t, noLifecycle, clock, "-p", "--session-id", sessionID)
	held := r.holdTranscriptIn("held")
	inbox := r.dialInbox()
	send := InboxDelivery{ID: "pasted", UUID: dispatchUUID, Message: "dispatch-pasted", Content: "<bash-stdout>the person pasted this output</bash-stdout>"}
	inbox.writeLine(send)
	r.readSucceeds(held, "", 1)
	r.stepEnds()
	r.readFails(held, 1)
	clock.raise(rereadDelay)
	r.readFails(held, 2)
	inbox.noAnswer()
	clock.raise(rereadDelay + 3*unreadBound)
	inbox.refusedAs("pasted", codeTranscriptUnread)
	inbox.writeLine(send)
	inbox.refusedAs("pasted", codeTranscriptUnread)
	r.readFails(held, 3)
	inbox.writeLine(send)
	inbox.refusedAs("pasted", codeTranscriptUnread)
	r.readSucceeds(held, "", 2)
	inbox.writeLine(send)
	inbox.deliveryAnswer("pasted", "", "")
	r.quiet()
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("the bridge wrote the Send to Claude Code %d times, want once:\n%s", n, r.recorded())
	}
}

// An agent's message, a line that names no Dispatch message, has the same bound, since
// claude-envoy waits for its answer before the session's next delivery: at the bound it is refused
// as a delivery a failed first read leaves is, and the bridge keeps it, reading on rereadDelay
// apart. Each redelivery that comes while no read has decided it is refused so too, unwritten,
// and starts a read, until claude-envoy gives the frame up at its third refusal and delivers it no
// more. The first read that then starts and succeeds decides the kept message, owed no answer:
// where Claude Code wrote it, it is taken and never written again. Where Claude Code did not,
// nothing shows that the line the bridge wrote left Claude Code's queue, so it may still run, and
// Claude Code skips its uuid if it comes again: the bridge writes it no more, and holds it
// undecided until its row or the next start decides it. A head that writes it once more writes a
// line Claude Code skips, and one that writes it under a new uuid may have it run twice.
//
// The clock runs the bridge's timers as in the person's Send's row above: the bound passes at
// rereadDelay + 3*unreadBound, and the third read's timer, which a failed read set before it,
// comes rereadDelay after.
func TestReadsThatKeepFailingRefuseAnAgentsMessageAndKeepItUntilItsRowDecidesIt(t *testing.T) {
	for _, row := range []struct {
		name, content string
		held          bool
	}{
		{name: "Claude Code wrote it", content: "<bash-stdout>an agent's message</bash-stdout>"},
		{name: "Claude Code dropped it", content: "dropped say an agent's message", held: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			r := startRig(t, noLifecycle, clock, "-p", "--session-id", sessionID)
			held := r.holdTranscriptIn("held")
			inbox := r.dialInbox()
			message := InboxDelivery{ID: "agent", UUID: dispatchUUID, Content: row.content}
			inbox.writeLine(message)
			r.readSucceeds(held, "", 1)
			r.stepEnds()
			r.readFails(held, 1)
			clock.raise(rereadDelay)
			r.readFails(held, 2)
			inbox.noAnswer()
			clock.raise(rereadDelay + 3*unreadBound)
			inbox.unreconciled("agent")
			// claude-envoy delivers the frame twice more, and gives it up at the third refusal.
			for failed := 3; failed <= 4; failed++ {
				inbox.writeLine(message)
				inbox.unreconciled("agent")
				r.readFails(held, failed)
			}
			clock.raise(2*rereadDelay + 3*unreadBound)
			r.readSucceeds(held, "", 2)
			if row.held {
				r.logged("Envoy delivery agent is held undecided: the bridge wrote Claude Code a line of it that did not leave Claude Code's queue unrun")
			}
			inbox.noAnswer()
			r.quiet()
			if n := r.writes(dispatchUUID); n != 1 {
				t.Fatalf("the bridge wrote the agent's message to Claude Code %d times, want once:\n%s", n, r.recorded())
			}
		})
	}
}

// claude-envoy writes a session's deliveries on one inbox connection, whose answers come in the
// order of its lines. An agent's message whose step ended without its echo holds its answer while
// the reads of the transcript fail, and the person's Send behind it on that connection still
// reaches Claude Code, which takes it, while those reads keep failing; the Send's answer follows
// the agent's refusal at the bound, which the clock passes as in the rows above. Claude Code
// predates lifecycle rows (preLifecycleVersion), as one that writes none does, so the Send's echo
// alone takes it (echoTakes).
func TestAPersonsSendBehindAnAgentsMessageReachesClaudeCodeWhileReadsFail(t *testing.T) {
	const sendUUID = "44444444-4444-4444-8444-444444444444"
	clock := &stopClock{}
	r := startRigWith(t, noLifecycle, clock, func(cfg *Config) { answerVersion(t, cfg, preLifecycleVersion) }, "-p", "--session-id", sessionID)
	held := r.holdTranscriptIn("held")
	inbox := r.dialInbox()
	inbox.writeLine(InboxDelivery{ID: "agent", UUID: dispatchUUID, Content: "dropped say an agent's message"})
	r.readSucceeds(held, "", 1)
	r.stepEnds()
	r.readFails(held, 1)
	inbox.writeLine(InboxDelivery{ID: "send", UUID: sendUUID, Message: "dispatch-send", Content: "say the person's Send"})
	r.stepEnds()
	clock.raise(rereadDelay)
	r.readFails(held, 2)
	clock.raise(rereadDelay + 3*unreadBound)
	inbox.unreconciled("agent")
	inbox.deliveryAnswer("send", "", "")
	r.quiet()
	if s, a := r.writes(sendUUID), r.writes(dispatchUUID); s != 1 || a != 1 {
		t.Fatalf("the bridge wrote the Send %d times and the agent's message %d times, want each once:\n%s", s, a, r.recorded())
	}
}

// The bound of a delivery's wait for a read starts at its step's end, not at a read that fails: a
// read that never ends, whose open alone can wait, holds the person's Send no longer than
// unreadBound. At the bound the Send is refused transcript_unread, and the person's next Send,
// which claude-envoy writes once it has that answer, reaches Claude Code and is taken while that
// read is still held. Claude Code is written each Send once. The bounds of the first Send's wait
// for the first read, of its hand-over and of its step's end all end unreadBound after it came, and
// the clock lets them run that far and no further: a ceiling past them would end the next Send's
// own hand-over bound, and then its pass bound, as soon as each starts, before Claude Code answers
// it. Claude Code predates lifecycle rows (preLifecycleVersion), as one that writes none does, so
// the next Send's echo alone takes it (echoTakes).
func TestASendWhoseReadNeverEndsIsRefusedAtItsBound(t *testing.T) {
	const laterUUID = "44444444-4444-4444-8444-444444444444"
	clock := &stopClock{}
	r := startRigWith(t, noLifecycle, clock, func(cfg *Config) { answerVersion(t, cfg, preLifecycleVersion) }, "-p", "--session-id", sessionID)
	held := r.holdTranscriptIn("held")
	inbox := r.dialInbox()
	inbox.writeLine(InboxDelivery{ID: "pasted", UUID: dispatchUUID, Message: "dispatch-pasted", Content: "<bash-stdout>the person pasted this output</bash-stdout>"})
	r.readSucceeds(held, "", 1)
	r.stepEnds()
	r.transcriptRead(held)
	inbox.noAnswer()
	clock.raise(unreadBound)
	inbox.refusedAs("pasted", codeTranscriptUnread)
	inbox.writeLine(InboxDelivery{ID: "later", UUID: laterUUID, Message: "dispatch-later", Content: "say the person's next Send"})
	r.stepEnds()
	inbox.deliveryAnswer("later", "", "")
	r.quiet()
	if p, l := r.writes(dispatchUUID), r.writes(laterUUID); p != 1 || l != 1 {
		t.Fatalf("the bridge wrote the first Send %d times and the next %d times, want each once:\n%s", p, l, r.recorded())
	}
}

// A person's Send with a native UUID that waits for the first read of the transcript to load the
// snapshot waits no longer than unreadBound from its arrival, a first read that never ends
// included: at its bound it is refused transcript_unread, with a reason that says the bridge never
// wrote it. A later Send whose line carries no UUID waits for the same read, since the bridge gives
// it a UUID of its own before it decides it (an earlier process may have written it), and is
// refused so at its own bound. Claude Code reads neither.
func TestADeliveryWhoseFirstReadNeverEndsIsRefusedAtItsBound(t *testing.T) {
	clock := &stopClock{}
	r := newRigOn(t, clock, "-p", "--session-id", sessionID)
	held := r.holdTranscriptIn("held")
	inbox := r.dialInbox()
	inbox.writeLine(InboxDelivery{ID: "queued", UUID: dispatchUUID, Message: "dispatch-queued", Content: "say never reconciled"})
	r.transcriptRead(held)
	inbox.noAnswer()
	clock.raise(unreadBound)
	inbox.neverWritten("queued")
	inbox.person("later", "dispatch-later", "say the later delivery")
	r.logged("Envoy delivery later waits for the read of the native transcript")
	inbox.noAnswer()
	clock.raise(2 * unreadBound)
	inbox.neverWritten("later")
	r.quiet()
	if recorded := r.recorded(); strings.Contains(recorded, "say never reconciled") || strings.Contains(recorded, "say the later delivery") {
		t.Fatalf("Claude Code read a delivery refused before the first read ended:\n%s", recorded)
	}
}

// neverWritten reads the inbox's next answer, which must refuse delivery id transcript_unread with
// a reason that says the bridge never wrote it: a person's Send that waited past its bound for a
// read to load the snapshot, or a later delivery of its UUID (expireQueue).
func (c *inboxClient) neverWritten(id string) {
	c.t.Helper()
	var got stopWireAnswer
	c.readLine(&got)
	if got.ID != id || got.OK || got.Code != codeTranscriptUnread || got.Outcome != "" || got.Withdrawn != nil ||
		!strings.HasPrefix(got.Error, "the bridge never wrote this Send to Claude Code") ||
		!strings.Contains(got.Error, "this answer proves no write") {
		c.t.Fatalf("delivery answer %+v, want %s refused %s with a reason that says the bridge never wrote it", got, id, codeTranscriptUnread)
	}
}

// An agent's message, a line that names no Dispatch message, queued before a read of the
// transcript has succeeded waits past a read that fails, since an earlier process may have written
// it, and the bridge reads again rereadDelay later on its clock. Where the reads keep failing until
// unreadBound after its arrival, it is refused so that Envoy delivers it again, and the bridge
// keeps it, owed no other answer. Each redelivery starts a read, and is refused so too, unwritten,
// once that read fails, until claude-envoy gives the frame up at its third refusal. The first read
// that then succeeds decides the kept message: where its row is there, it is taken and Claude Code
// is never written it; where it is not, the bridge writes it once.
//
// A fresh session's bridge asks its clock for no initialize bound, so the clock runs the bridge's
// own timers one after another, each to its full length: the second read's timer at rereadDelay,
// the message's bound at rereadDelay + unreadBound, and then the timer of the read after them,
// which the second read's failure set, rereadDelay later.
func TestAnAgentsMessageQueuedBeforeTheFirstSnapshotIsKeptPastItsBoundWhileReadsFail(t *testing.T) {
	for _, row := range []struct {
		name, rows string
		writes     int
	}{
		{name: "the read that succeeds finds its row", rows: nativeRow(dispatchUUID)},
		{name: "the read that succeeds finds no row", writes: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			r := newRigOn(t, clock, "-p", "--session-id", sessionID)
			held := r.holdTranscriptIn("held")
			inbox := r.dialInbox()
			message := InboxDelivery{ID: "agent", UUID: dispatchUUID, Content: "say an agent's message"}
			inbox.writeLine(message)
			r.readFails(held, 1)
			inbox.noAnswer()
			clock.raise(rereadDelay)
			r.readFails(held, 2)
			inbox.noAnswer()
			clock.raise(rereadDelay + unreadBound)
			inbox.unreconciled("agent")
			// claude-envoy delivers the frame twice more, and gives it up at the third refusal.
			for failed := 3; failed <= 4; failed++ {
				inbox.writeLine(message)
				r.readFails(held, failed)
				inbox.unreconciled("agent")
			}
			clock.raise(2*rereadDelay + unreadBound)
			r.readSucceeds(held, row.rows, 1)
			if row.writes == 1 {
				r.stepEnds()
			} else {
				r.logged("Envoy delivery agent is in the native transcript, so Claude Code took it")
			}
			inbox.noAnswer()
			inbox.writeLine(message)
			inbox.deliveryAnswer("agent", "", "")
			r.quiet()
			if n := r.writes(dispatchUUID); n != row.writes {
				t.Fatalf("the bridge wrote the agent's message to Claude Code %d times, want %d:\n%s", n, row.writes, r.recorded())
			}
		})
	}
}

// A read already under way when a queued agent's message passes its bound decides the kept
// message too: the bridge never wrote it, so the read cannot have passed a row it wrote later.
// Each redelivery is refused at its own bound without another copy kept. The third refusal has
// claude-envoy give up the frame, but the held read still takes the kept message where its row is
// and writes it once where none is, without waiting for another read.
func TestAnAgentsMessageWhoseFirstReadOutlastsItsBoundIsDecidedByThatRead(t *testing.T) {
	for _, row := range []struct {
		name, rows string
		writes     int
	}{
		{name: "the read finds its row", rows: nativeRow(dispatchUUID)},
		{name: "the read finds no row", writes: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			r := newRigOn(t, clock, "-p", "--session-id", sessionID)
			held := r.holdTranscriptIn("held")
			inbox := r.dialInbox()
			message := InboxDelivery{ID: "agent", UUID: dispatchUUID, Content: "say an agent's message"}
			inbox.writeLine(message)
			reading := r.transcriptRead(held)
			inbox.noAnswer()
			for refusal := 1; refusal <= 3; refusal++ {
				clock.raise(time.Duration(refusal) * unreadBound)
				inbox.unreconciled("agent")
				if refusal < 3 {
					inbox.writeLine(message)
				}
			}
			finishTranscript(t, reading, row.rows)
			if row.writes == 1 {
				r.stepEnds()
			} else {
				r.logged("Envoy delivery agent is in the native transcript, so Claude Code took it")
			}
			inbox.noAnswer()
			r.quiet()
			if n := r.writes(dispatchUUID); n != row.writes {
				t.Fatalf("the bridge wrote the agent's message to Claude Code %d times, want %d:\n%s", n, row.writes, r.recorded())
			}
		})
	}
}

// A person's Send, a line that names its Dispatch message, queued before a read of the transcript
// has succeeded waits past a read that fails as an agent's message does. Where the reads keep
// failing until unreadBound after its arrival, it is given up: refused transcript_unread, with a
// reason that says the bridge never wrote it. claude-envoy takes that answer as a write it cannot
// tell, so recovery answers the Send with its error and the person may send it again
// (packages/claude-envoy/tests/restored-attempt-rows.test.ts, "a transcript_unread answer to a
// Send's line holds the Send unknown"). The bridge never writes it afterwards: its redelivery
// while the reads fail is refused so once the read it starts fails, the person's next Send reaches
// Claude Code once a read succeeds without the given-up Send's row, and a redelivery after that
// read is refused so at once. The clock runs as in the agent's message's rows above.
func TestAPersonsSendQueuedBeforeTheFirstSnapshotIsGivenUpUnwrittenAtItsBound(t *testing.T) {
	const laterUUID = "44444444-4444-4444-8444-444444444444"
	clock := &stopClock{}
	r := newRigOn(t, clock, "-p", "--session-id", sessionID)
	held := r.holdTranscriptIn("held")
	inbox := r.dialInbox()
	send := InboxDelivery{ID: "send", UUID: dispatchUUID, Message: "dispatch-send", Content: "say the person's Send"}
	inbox.writeLine(send)
	r.readFails(held, 1)
	inbox.noAnswer()
	clock.raise(rereadDelay)
	r.readFails(held, 2)
	inbox.noAnswer()
	clock.raise(rereadDelay + unreadBound)
	inbox.neverWritten("send")
	inbox.writeLine(send)
	r.readFails(held, 3)
	inbox.neverWritten("send")
	inbox.writeLine(InboxDelivery{ID: "later", UUID: laterUUID, Message: "dispatch-later", Content: "say the person's next Send"})
	r.readSucceeds(held, "", 1)
	r.stepEnds()
	inbox.deliveryAnswer("later", "", "")
	// This redelivery starts a read too, which frees nothing it is refused for.
	inbox.writeLine(send)
	inbox.neverWritten("send")
	r.readSucceeds(held, "", 2)
	r.quiet()
	if s, l := r.writes(dispatchUUID), r.writes(laterUUID); s != 0 || l != 1 {
		t.Fatalf("the bridge wrote the given-up Send %d times and the next Send %d times, want never and once:\n%s", s, l, r.recorded())
	}
}

// A first read of the transcript that fails decides nothing, and the read rereadDelay later on the
// bridge's clock, within the queued delivery's bound, decides it as a first read that succeeds
// does, with no refusal: taken where the transcript records its row, and Claude Code is never
// written it, and written once where it does not.
func TestAReadThatSucceedsAfterAFailedFirstReadDecidesTheQueuedDelivery(t *testing.T) {
	for _, row := range []struct {
		name, rows string
		writes     int
	}{
		{name: "the read finds its row", rows: nativeRow(dispatchUUID)},
		{name: "the read finds no row", writes: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			r := newRigOn(t, clock, "-p", "--session-id", sessionID)
			held := r.holdTranscriptIn("held")
			inbox := r.dialInbox()
			inbox.writeLine(InboxDelivery{ID: "send", UUID: dispatchUUID, Message: "dispatch-send", Content: "say the person's Send"})
			r.readFails(held, 1)
			inbox.noAnswer()
			clock.raise(rereadDelay)
			r.readSucceeds(held, row.rows, 1)
			if row.writes == 1 {
				r.stepEnds()
			}
			inbox.deliveryAnswer("send", "", "")
			r.quiet()
			if n := r.writes(dispatchUUID); n != row.writes {
				t.Fatalf("the bridge wrote the Send to Claude Code %d times, want %d:\n%s", n, row.writes, r.recorded())
			}
		})
	}
}

// A Stop whose turn ends in the gap a failed first read of the transcript leaves, before the next
// read, while a person's Send it captured from the queue still waits for a read that succeeds,
// does not settle at its result: an earlier process may have written that Send, so the Stop
// withdraws it and names it only once a read succeeds without its row (settleStop), and neither
// withdraws nor names it where that read finds its row, which answers it taken. A read that fails
// decides neither. A Stop never waits on a read: its turn ended interrupted, so its bound passing
// first answers it stopped, naming nothing (answerWhileReading), and the Send stays held, the
// Stop's, until the read that then succeeds without its row withdraws it, late and unnamed; it
// never reaches Claude Code. The head answered such a Stop not_taken and wrote the Send.
//
// The Stop's result starts the second read at once. In the last row the clock runs the third
// read's timer, which the first read's failure set, at rereadDelay, the Stop's bound at
// rereadDelay + stopBound, and the fourth read's timer, which the third read's failure set,
// rereadDelay later, all before the initialize bound and the Send's bound.
func TestAStopInTheGapAfterAFailedFirstReadWaitsForAReadThatSucceeds(t *testing.T) {
	for _, row := range []struct{ name, then string }{
		{name: "the next read finds its row", then: "row"},
		{name: "the next read finds no row", then: "none"},
		{name: "the reads fail until the stop's bound", then: "bound"},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			r := newRigOn(t, clock, "--resume", sessionID)
			held := r.holdTranscriptIn("held")
			turn := r.beginStopPrompt(toolStop)
			inbox := r.dialInbox()
			inbox.writeLine(InboxDelivery{ID: "native", UUID: dispatchUUID, Message: "dispatch-native", Content: "say captured by the stop"})
			r.readFails(held, 1)
			inbox.noAnswer()
			c := r.requestStop("stop", turn)
			r.waitInterrupts(1)
			r.release("stop-result")
			r.endPrompt("prompt", true)
			inbox.noAnswer()
			c.noAnswer()
			switch row.then {
			case "row":
				r.readSucceeds(held, nativeRow(dispatchUUID), 1)
				inbox.deliveryAnswer("native", "", "")
				c.stopAnswer("stop", "stopped")
			case "none":
				r.readSucceeds(held, nativeRow("another-native-turn"), 1)
				inbox.deliveryAnswer("native", "withdrawn by a stop of turn "+turn, "withdrawn")
				c.stopAnswer("stop", "stopped", "dispatch-native")
			default:
				r.readFails(held, 2)
				inbox.noAnswer()
				c.noAnswer()
				clock.raise(rereadDelay)
				r.readFails(held, 3)
				c.noAnswer()
				clock.raise(rereadDelay + stopBound)
				c.stopAnswer("stop", "stopped")
				inbox.noAnswer()
				clock.raise(2*rereadDelay + stopBound)
				r.readSucceeds(held, nativeRow("another-native-turn"), 1)
				inbox.deliveryAnswer("native", "withdrawn by a stop of turn "+turn, "withdrawn")
			}
			r.quiet()
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("the bridge wrote the captured Send to Claude Code %d times, want never:\n%s", n, r.recorded())
			}
		})
	}
}

// A read that started before a step ended may have passed the row Claude Code wrote in that step,
// so its success frees no UUID refused at that step's bound. An agent's message ends its step
// unechoed, and the read after it reads the session's transcript and then waits on a later project
// directory. Meanwhile the next delivery is sent, Claude Code writes it or drops it after that read
// passed the transcript, and its step ends without its echo, so the read under way does not cover
// it. At the bounds both are refused; the read then succeeds, finding the agent's message, which is
// taken, and nothing of the later delivery. A later line of the later delivery's UUID is still
// refused and not written, until a read that started after its step's end succeeds:
//   - a person's Send, whose row Claude Code wrote: a card of its attempt is refused, and starts a
//     read, which finds the row, so the card after it is taken. Claude Code is written the Send once.
//   - an agent's message Claude Code dropped, which the bridge keeps: the read that started after
//     its step's end begins at once and is held, and a redelivery that comes meanwhile is refused.
//     Once that read finds no row, nothing shows the line the bridge wrote left Claude Code's
//     queue unrun, and Claude Code skips its uuid if it comes again, so the bridge holds the message
//     undecided and writes it no more. A head that writes it once more writes a line Claude Code
//     skips.
//
// The clock runs the agent's message's bound for the first read first, then, for each step in
// turn, the bound its frame's hand-over started, which the step's end ended, and the bound that
// end started, so the later delivery's bound passes at 5*unreadBound. The fake reports no
// lifecycle state (A3b(ii-b)): where it does, the evidence rule decides the frames instead.
func TestAReadThatStartedBeforeAStepEndedFreesNoUUIDRefusedAtItsBound(t *testing.T) {
	const coveredUUID = "55555555-5555-4555-8555-555555555555"
	for _, row := range []struct {
		name string
		line InboxDelivery
	}{
		{name: "a person's Send", line: InboxDelivery{ID: "pasted", UUID: dispatchUUID, Message: "dispatch-pasted", Content: "<bash-stdout>the person pasted this output</bash-stdout>"}},
		{name: "an agent's message Claude Code dropped is held, not written again", line: InboxDelivery{ID: "pasted", UUID: dispatchUUID, Content: "dropped say an agent's message"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			r := startRig(t, noLifecycle, clock, "-p", "--session-id", sessionID)
			r.transcriptHolds(nativeRow("an-earlier-native-turn"))
			spoiled := r.holdTranscriptIn("spoiled")
			agent, later := r.dialInbox(), r.dialInbox()
			agent.writeLine(InboxDelivery{ID: "covered", UUID: coveredUUID, Content: "<bash-stdout>an agent's message</bash-stdout>"})
			r.readSucceeds(spoiled, "", 1)
			r.stepEnds()
			// The read after that step has read the session's transcript once it opens the later
			// directory's.
			reading := r.transcriptRead(spoiled)
			later.writeLine(row.line)
			r.stepEnds()
			later.noAnswer()
			clock.raise(5 * unreadBound)
			agent.unreconciled("covered")
			if row.line.Message != "" {
				later.refusedAs("pasted", codeTranscriptUnread)
			} else {
				later.unreconciled("pasted")
			}
			finishTranscript(t, reading, "")
			r.waitFor("the read under way at the bounds to succeed", func() bool {
				return strings.Count(r.log.String(), "bytes of the native transcript in") >= 2
			})
			agent.noAnswer()
			if row.line.Message != "" {
				card := InboxDelivery{ID: "card", UUID: dispatchUUID, Content: "envoy: a card of the person's Send"}
				later.writeLine(card)
				later.unreconciled("card")
				r.readSucceeds(spoiled, "", 3)
				later.writeLine(card)
				later.deliveryAnswer("card", "", "")
			} else {
				later.writeLine(row.line)
				later.unreconciled("pasted")
				r.readSucceeds(spoiled, "", 3)
				within(t, r, "the agent's message to be held", func() bool {
					return strings.Contains(r.log.String(), "Envoy delivery pasted is held undecided: the bridge wrote Claude Code a line of it that did not leave Claude Code's queue unrun")
				})
			}
			r.quiet()
			if n := r.writes(dispatchUUID); n != 1 {
				t.Fatalf("the bridge wrote the later delivery's UUID to Claude Code %d times, want once:\n%s", n, r.recorded())
			}
			if n := r.writes(coveredUUID); n != 1 {
				t.Fatalf("the bridge wrote the agent's message %d times, want once:\n%s", n, r.recorded())
			}
		})
	}
}

// A failed read proves nothing by itself, but it takes back nothing a read before it proved. The
// first delivery's step ends with neither its echo nor its row, which starts a read; the second
// delivery, sent as the next step, has its row written before that read ends, and its step ends
// without its echo once that read is under way, so it waits for the next read, which fails. The
// read under way leaves the first delivery undecided, and found the second's row, so the loaded
// snapshot records it and it is taken all the same: with no Stop it is answered taken
// (answerUnechoed), and a Stop that aborted its step neither withdraws it nor names it
// (takeWritten).
//
// The resumed session's transcript exists before the first read, as Claude Code's does. A read
// lists the project directories once, as it starts (nativeWrites), so a transcript whose
// directory only the second delivery's row made would be no file of the read under way. The fake
// reports no lifecycle state (A3b(ii-b)), so the reads decide the first delivery. Its line is
// marked take_receipts, so its undecided answer comes before the second's on the one connection.
func TestADeliveryAnEarlierReadFoundIsTakenThoughTheReadThatAnswersItFails(t *testing.T) {
	for _, row := range []struct {
		name    string
		stopped bool
	}{
		{name: "its step ended by itself"},
		{name: "a Stop aborted its step", stopped: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startRig(t, noLifecycle, &stopClock{}, "--resume", sessionID)
			r.transcriptHolds(nativeRow("an-earlier-native-turn"))
			held := r.holdTranscriptIn("held")
			turn := r.beginStopPrompt("wait r1")
			inbox := r.dialInbox()
			inbox.writeLine(InboxDelivery{ID: "dropped", UUID: "44444444-4444-4444-8444-444444444444", Content: "dropped say never taken", TakeReceipts: true})
			finishTranscript(t, r.transcriptRead(held), "")
			// Once the snapshot is loaded, the prompt's result sends both deliveries as its next steps.
			r.logged("bytes of the native transcript in")
			pasted := "<bash-stdout>the person pasted this output</bash-stdout>"
			if row.stopped {
				pasted = toolStop + " " + pasted
			}
			inbox.writeLine(InboxDelivery{ID: "pasted", UUID: dispatchUUID, Message: "dispatch-pasted", Content: pasted})
			r.logged("Envoy delivery pasted waits for the next step")
			r.release("r1")
			var c *inboxClient
			if row.stopped {
				// The model frame proves that the bridge has read the stopped step's init.
				if got := r.nextRaw()["type"]; got != "legion_set_model" {
					t.Fatalf("want the step's init before stop, got %s", got)
				}
				c = r.requestStop("stop", turn)
				r.waitInterrupts(1)
				r.release("stop-result")
			}
			r.endPrompt("prompt", row.stopped)
			// The read the first delivery's step end started lists the transcript's directory, and
			// waits on the held transcript before it reads the one Claude Code appends to, from
			// where the first read ended, so it finds the second delivery's row.
			finishTranscript(t, r.transcriptRead(held), "")
			inbox.undecidedAnswer("dropped")
			r.readFails(held, 1)
			inbox.deliveryAnswer("pasted", "", "")
			if row.stopped {
				c.stopAnswer("stop", "stopped")
			}
			r.quiet()
			if n := r.writes(dispatchUUID); n != 1 {
				t.Fatalf("the bridge wrote the delivery to Claude Code %d times, want once:\n%s", n, r.recorded())
			}
		})
	}
}

// A Stop whose turn ends while the read of the transcript after an earlier step is under way, once
// a snapshot is loaded, settles at its result: deliver checked the person's delivery with a native
// UUID it captured against that snapshot, so the read under way decides nothing the Stop withdraws
// (awaitsTranscript). The Stop withdraws that delivery and names it while the read is still held,
// Claude Code never reads it, and the read, once it ends, answers the earlier delivery taken.
func TestAStopWaitsForNoReadAfterAStepOnceASnapshotIsLoaded(t *testing.T) {
	clock := &stopClock{}
	r := newRigOn(t, clock, "--resume", sessionID)
	held := r.holdTranscriptIn("held")
	inbox := r.dialInbox()
	inbox.writeLine(InboxDelivery{ID: "pasted", UUID: dispatchUUID, Message: "dispatch-pasted", Content: "<bash-stdout>the person pasted this output</bash-stdout>"})
	finishTranscript(t, r.transcriptRead(held), "")
	r.stepEnds()
	reading := r.transcriptRead(held)
	turn := r.beginStopPrompt(toolStop)
	// The inbox answers a connection's lines in the order they came, so the captured delivery has a
	// connection of its own: the earlier delivery's answer waits for the held read.
	person := r.dialInbox()
	person.writeLine(InboxDelivery{ID: "queued", UUID: "44444444-4444-4444-8444-444444444444", Message: "dispatch-queued", Content: "say must not run"})
	r.logged("Envoy delivery queued waits for the next step")
	c := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.release("stop-result")
	r.endPrompt("prompt", true)
	// The read is still held. A Stop that waited for it passes its bound here and is answered
	// not_taken, withdrawing nothing; one that settled at its result is answered once the journal
	// holds the withdrawal of the delivery's line, which carries no take_receipts mark, durable: a
	// local sync, which a bound raised at once on the clock would outrun (stopAnsweredOrBound).
	r.stopAnsweredOrBound(clock, "stop")
	c.stopAnswer("stop", "stopped", "dispatch-queued")
	person.deliveryAnswer("queued", "withdrawn by a stop of turn "+turn, "withdrawn")
	finishTranscript(t, reading, "")
	inbox.deliveryAnswer("pasted", "", "")
	r.quiet()
	if recorded := r.recorded(); strings.Contains(recorded, "say must not run") || r.writes(dispatchUUID) != 1 {
		t.Fatalf("Claude Code read the withdrawn delivery, or the earlier one twice:\n%s", recorded)
	}
}

// stoppedStep stops the turn a delivery just written to the inbox started, once the bridge has
// read the step's init, and waits for that stopped step's end: it answers the turn and the stop's
// client.
func (r *rig) stoppedStep(w *inboxClient) (string, *inboxClient) {
	r.t.Helper()
	turn := w.turnState("watch", true)
	r.expect("agent_start", nil)
	// The model frame proves that the bridge has read the step's init.
	if got := r.nextRaw()["type"]; got != "legion_set_model" {
		r.t.Fatalf("want the step's init before stop, got %s", got)
	}
	c := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.release("stop-result")
	r.expect("message_end", nil)
	r.expect("agent_end", nil)
	return turn, c
}

// A step a Stop aborts is a step's end too. A delivery of it that Claude Code wrote to its
// transcript with no echo was taken: the Stop waits for the read of the transcript after that
// step, and once the read finds the row the delivery is answered taken, and the Stop neither
// withdraws it nor names it. Envoy's redelivery of it is then answered taken and never written to
// Claude Code again. Of a delivery the read does not find, a person's is withdrawn and named; an
// agent's, which nothing shows Claude Code dropped, stays undecided and owned, unanswered while
// Claude Code runs and never written again (spec v22, "An input offered again to the same
// process": "A frame with no such sign, on any plugin, may still run in that process, so nothing
// new is written for it: it stays undecided and owned").
func TestAStoppedStepsDeliveryClaudeCodeWroteWithoutAnEchoIsTaken(t *testing.T) {
	const pasted = " <bash-stdout>the person pasted this output</bash-stdout>"
	for _, row := range []struct {
		name, message, words string
		// errText is the delivery's answer, the stop's turn id following it for a withdrawal.
		errText, code string
		withdrawn     []string
		// undecided is whether the delivery gets no answer while Claude Code runs.
		undecided bool
	}{
		{name: "an agent's delivery written", words: pasted},
		{name: "a person's delivery written", message: "dispatch-pasted", words: pasted},
		{name: "a person's delivery not written", message: "dispatch-pasted", words: " dropped",
			errText: "withdrawn by a stop of turn ", code: "withdrawn", withdrawn: []string{"dispatch-pasted"}},
		{name: "an agent's delivery not written", words: " dropped", undecided: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRigOn(t, &stopClock{}, "--resume", sessionID)
			w, inbox := r.idleWatch(), r.dialInbox()
			delivery := InboxDelivery{ID: "pasted", UUID: dispatchUUID, Message: row.message, Content: toolStop + row.words}
			inbox.writeLine(delivery)
			turn, c := r.stoppedStep(w)
			want := row.errText
			if row.code == "withdrawn" {
				want += turn
			}
			switch {
			case row.undecided:
				c.stopAnswer("stop", "stopped")
				inbox.noAnswer()
			default:
				inbox.deliveryAnswer("pasted", want, row.code)
				c.stopAnswer("stop", "stopped", row.withdrawn...)
			}
			if row.errText == "" && !row.undecided {
				inbox.writeLine(delivery)
				inbox.deliveryAnswer("pasted", "", "")
			}
			r.quiet()
			if n := r.writes(dispatchUUID); n != 1 {
				t.Fatalf("the bridge wrote the delivery to Claude Code %d times, want once:\n%s", n, r.recorded())
			}
		})
	}
}

// Envoy's redelivery of a delivery whose step a Stop aborted, coming while the Stop waits for the
// read of the transcript after that step, is not written to Claude Code: it joins the Stop's wait,
// and the read's answer answers it with the delivery, taken where the transcript records the row.
// The Stop settles once that read ends, and names neither.
func TestARedeliveryDuringAStopsReadGetsTheReadsAnswerAndIsNotWrittenAgain(t *testing.T) {
	r := newRigOn(t, &stopClock{}, "--resume", sessionID)
	held := r.holdTranscriptIn("held")
	w, inbox := r.idleWatch(), r.dialInbox()
	delivery := InboxDelivery{ID: "pasted", UUID: dispatchUUID, Message: "dispatch-pasted",
		Content: toolStop + " <bash-stdout>the person pasted this output</bash-stdout>"}
	inbox.writeLine(delivery)
	finishTranscript(t, r.transcriptRead(held), "")
	_, c := r.stoppedStep(w)
	inbox.noAnswer()
	reading := r.transcriptRead(held)
	inbox.writeLine(delivery)
	r.logged("Envoy delivery pasted joins the read of the native transcript that settles stop stop")
	c.noAnswer()
	finishTranscript(t, reading, "")
	for _, which := range []string{"the delivery", "its redelivery"} {
		var got stopWireAnswer
		inbox.readLine(&got)
		if got.ID != "pasted" || !got.OK || got.Error != "" || got.Code != "" {
			t.Fatalf("%s was answered %+v, want it taken", which, got)
		}
	}
	c.stopAnswer("stop", "stopped")
	r.quiet()
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("the bridge wrote the delivery to Claude Code %d times, want once:\n%s", n, r.recorded())
	}
}

// A Stop whose bound passes while the read of the transcript after the step it stopped is still
// under way is answered stopped at its bound, naming nothing: its turn ended interrupted, and a
// Stop never waits on a read (answerWhileReading). The delivery that step ended without its echo
// stays the Stop's until a read decides it: Claude Code wrote it, so it is answered taken once a
// read finds its row, never withdrawn nor not taken, and it is never written to Claude Code
// again. The head answered such a Stop not_taken.
func TestADeliveryOfAStopPastItsBoundIsTakenOnceAReadFindsIt(t *testing.T) {
	clock := &stopClock{}
	r := newRigOn(t, clock, "--resume", sessionID)
	held := r.holdTranscriptIn("held")
	w, inbox := r.idleWatch(), r.dialInbox()
	inbox.writeLine(InboxDelivery{ID: "pasted", UUID: dispatchUUID, Message: "dispatch-pasted",
		Content: toolStop + " <bash-stdout>the person pasted this output</bash-stdout>"})
	finishTranscript(t, r.transcriptRead(held), "")
	_, c := r.stoppedStep(w)
	inbox.noAnswer()
	reading := r.transcriptRead(held)
	clock.raise(stopBound)
	c.stopAnswer("stop", "stopped")
	inbox.noAnswer()
	// The read under way started after the step's end, so it decides the delivery the Stop holds.
	finishTranscript(t, reading, "")
	inbox.deliveryAnswer("pasted", "", "")
	r.quiet()
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("the bridge wrote the delivery to Claude Code %d times, want once:\n%s", n, r.recorded())
	}
}

// Claude Code exiting while a Stop waits for the read of the transcript after the step it stopped
// leaves no read to settle the delivery that step ended without its echo, though Claude Code may
// have written it, as here it did. The delivery is answered errClaudeExited, as each delivery
// still waiting for a read then is (unechoed), and never errNotTaken; the Stop is answered
// errClaudeExited too.
func TestADeliveryAStopWaitsToSettleIsAnsweredThatClaudeCodeExitedWhenItExits(t *testing.T) {
	r := newRigOn(t, &stopClock{}, "--resume", sessionID)
	held := r.holdTranscriptIn("held")
	w, inbox := r.idleWatch(), r.dialInbox()
	inbox.writeLine(InboxDelivery{ID: "pasted", UUID: dispatchUUID, Message: "dispatch-pasted",
		Content: toolStop + " <bash-stdout>the person pasted this output</bash-stdout>"})
	finishTranscript(t, r.transcriptRead(held), "")
	_, c := r.stoppedStep(w)
	// The read the Stop waits for is under way and stays held, and the clock is never raised, so
	// neither that read nor the Stop's bound settles the Stop: only Claude Code's exit does.
	r.transcriptRead(held)
	r.stopped()
	inbox.deliveryAnswer("pasted", errClaudeExited.Error(), "")
	c.deliveryAnswer("stop", errClaudeExited.Error(), "")
}

// A Stop that aborts the step of a delivery Claude Code wrote to its transcript with no echo waits
// past a failed read for one that succeeds: the read after the stopped step fails, and neither the
// delivery nor the Stop is answered. The next read, rereadDelay later on the bridge's clock, finds
// the row, so the delivery is taken, and the Stop neither withdraws it nor names it. Claude Code
// is written it once.
func TestAStopWaitsPastAFailedReadAndTakesTheDeliveryTheNextReadFinds(t *testing.T) {
	clock := &stopClock{}
	r := newRigOn(t, clock, "--resume", sessionID)
	held := r.holdTranscriptIn("held")
	w, inbox := r.idleWatch(), r.dialInbox()
	inbox.writeLine(InboxDelivery{ID: "pasted", UUID: dispatchUUID, Message: "dispatch-pasted",
		Content: toolStop + " <bash-stdout>the person pasted this output</bash-stdout>"})
	r.readSucceeds(held, "", 1)
	_, c := r.stoppedStep(w)
	r.readFails(held, 1)
	inbox.noAnswer()
	c.noAnswer()
	clock.raise(rereadDelay)
	r.readSucceeds(held, "", 2)
	inbox.deliveryAnswer("pasted", "", "")
	c.stopAnswer("stop", "stopped")
	r.quiet()
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("the bridge wrote the delivery to Claude Code %d times, want once:\n%s", n, r.recorded())
	}
}

// A Stop that aborts the step of a person's Send Claude Code neither wrote nor echoed waits past a
// failed read too: whether Claude Code wrote the Send is unknown then, so the Stop neither
// withdraws it nor answers. The next read succeeds with no row of it, so the Stop withdraws it and
// names it, and Claude Code is never written it again.
func TestAStopWaitsPastAFailedReadAndWithdrawsTheSendTheNextReadDoesNotFind(t *testing.T) {
	clock := &stopClock{}
	r := newRigOn(t, clock, "--resume", sessionID)
	held := r.holdTranscriptIn("held")
	w, inbox := r.idleWatch(), r.dialInbox()
	inbox.writeLine(InboxDelivery{ID: "pasted", UUID: dispatchUUID, Message: "dispatch-pasted", Content: toolStop + " dropped"})
	r.readSucceeds(held, "", 1)
	turn, c := r.stoppedStep(w)
	r.readFails(held, 1)
	inbox.noAnswer()
	c.noAnswer()
	clock.raise(rereadDelay)
	r.readSucceeds(held, "", 2)
	inbox.deliveryAnswer("pasted", "withdrawn by a stop of turn "+turn, "withdrawn")
	c.stopAnswer("stop", "stopped", "dispatch-pasted")
	r.quiet()
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("the bridge wrote the Send to Claude Code %d times, want once:\n%s", n, r.recorded())
	}
}

// A Stop that captured a person's Send from the queue, and whose step ended a delivery unechoed,
// withdraws the captured Send at once where the read after its step fails: that Send was never
// written, whatever Claude Code did with the step's delivery. The Stop's one answer waits for the
// step's delivery, and names the captured Send. Where the next read succeeds, it finds the step's
// delivery, which is taken, and the Stop answers stopped. Where the reads keep failing until the
// Stop's three-second bound passes, the read under way at that bound among them, the Stop answers
// stopped all the same, naming the captured Send, and the step's delivery waits in unechoed, where
// the next read finds its row and takes it. Where Claude Code exits first, no read will decide the
// step's delivery, which is answered errClaudeExited, and the Stop answers stopped, naming the
// captured Send.
func TestAStopWithdrawsTheSendItCapturedAtOnceWhereTheReadAfterItsStepFails(t *testing.T) {
	for _, row := range []struct{ name, then string }{
		{name: "the next read succeeds", then: "read"},
		{name: "the reads fail until the stop's bound", then: "bound"},
		{name: "Claude Code exits first", then: "exit"},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			r := newRigOn(t, clock, "--resume", sessionID)
			held := r.holdTranscriptIn("held")
			w, inbox := r.idleWatch(), r.dialInbox()
			inbox.writeLine(InboxDelivery{ID: "pasted", UUID: dispatchUUID, Message: "dispatch-pasted",
				Content: toolStop + " <bash-stdout>the person pasted this output</bash-stdout>"})
			r.readSucceeds(held, "", 1)
			turn := w.turnState("watch", true)
			r.expect("agent_start", nil)
			// The model frame proves that the bridge has read the step's init.
			if got := r.nextRaw()["type"]; got != "legion_set_model" {
				t.Fatalf("want the step's init before the Send, got %s", got)
			}
			// The inbox answers a connection's lines in the order they came, so the captured Send has
			// a connection of its own.
			person := r.dialInbox()
			person.writeLine(InboxDelivery{ID: "queued", UUID: "44444444-4444-4444-8444-444444444444", Message: "dispatch-queued", Content: "say must not run"})
			r.logged("Envoy delivery queued waits for the next step")
			c := r.requestStop("stop", turn)
			r.waitInterrupts(1)
			r.release("stop-result")
			r.expect("message_end", nil)
			r.expect("agent_end", nil)
			r.readFails(held, 1)
			person.deliveryAnswer("queued", "withdrawn by a stop of turn "+turn, "withdrawn")
			inbox.noAnswer()
			c.noAnswer()
			switch row.then {
			case "bound":
				clock.raise(rereadDelay)
				r.readFails(held, 2)
				c.noAnswer()
				clock.raise(2 * rereadDelay)
				reading := r.transcriptRead(held)
				clock.raise(stopBound)
				c.stopAnswer("stop", "stopped", "dispatch-queued")
				r.failRead(held, reading, 3)
				clock.raise(stopBound + rereadDelay)
				r.readSucceeds(held, "", 2)
				inbox.deliveryAnswer("pasted", "", "")
			case "exit":
				r.stopped()
				inbox.deliveryAnswer("pasted", errClaudeExited.Error(), "")
				c.stopAnswer("stop", "stopped", "dispatch-queued")
			default:
				clock.raise(rereadDelay)
				r.readSucceeds(held, "", 2)
				inbox.deliveryAnswer("pasted", "", "")
				c.stopAnswer("stop", "stopped", "dispatch-queued")
			}
			r.quiet()
			if recorded := r.recorded(); strings.Contains(recorded, "say must not run") || writesIn(recorded, dispatchUUID) != 1 {
				t.Fatalf("Claude Code read the withdrawn Send, or the step's delivery other than once:\n%s", recorded)
			}
		})
	}
}

// A Stop whose bound passes while the read its step waits for never ends is answered stopped: its
// turn ended interrupted, and a Stop never waits on a read (answerWhileReading). The delivery its
// step ended unechoed, and a redelivery that joined the Stop's wait, are still answered at the
// bound that step's end started, refused transcript_unread, which the clock passes counted from
// the step's end, not from the Stop's bound (expireHeldStep). The Stop keeps the delivery, owed,
// and the read that then succeeds decides it: taken where it finds the row Claude Code wrote,
// which sends its settled line, and otherwise withdrawn, late, with its refused line. Claude Code
// is written the delivery once. The clock runs the initialize bound, the delivery's bound for the
// first read and the bound its hand-over started, which its step's end ended, first, so that
// step's bound passes at stopBound + initializeTimeout + 3*unreadBound. The head handed the
// delivery on to unechoed at the Stop's bound, answered not_taken.
func TestAStopPastItsBoundHandsOnItsStepsDeliveriesWithTheirStepsBound(t *testing.T) {
	for _, row := range []struct {
		name, words string
		written     bool
	}{
		{name: "the read finds its row", words: " <bash-stdout>the person pasted this output</bash-stdout>", written: true},
		{name: "the read finds no row", words: " dropped"},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			r := newRigOn(t, clock, "--resume", sessionID)
			held := r.holdTranscriptIn("held")
			receipts := r.receiptClient("receipts")
			w, inbox := r.idleWatch(), r.dialInbox()
			delivery := InboxDelivery{ID: "pasted", UUID: dispatchUUID, Message: "dispatch-pasted", Content: toolStop + row.words, TakeReceipts: true}
			inbox.writeLine(delivery)
			r.readSucceeds(held, "", 1)
			turn, c := r.stoppedStep(w)
			reading := r.transcriptRead(held)
			inbox.writeLine(delivery)
			r.logged("Envoy delivery pasted joins the read of the native transcript that settles stop stop")
			clock.raise(stopBound)
			c.stopAnswer("stop", "stopped")
			inbox.noAnswer()
			clock.raise(stopBound + initializeTimeout + 3*unreadBound)
			for _, which := range []string{"the delivery", "its redelivery"} {
				var got stopWireAnswer
				inbox.readLine(&got)
				if got.ID != "pasted" || got.OK || got.Code != codeTranscriptUnread || got.Error == "" {
					t.Fatalf("%s was answered %+v, want it refused %s", which, got, codeTranscriptUnread)
				}
			}
			receipts.noAnswer()
			finishTranscript(t, reading, "")
			if row.written {
				receipts.receipt(JournalAckSettled, "pasted", dispatchUUID, 0)
			} else if got := receipts.receipt(JournalAckRefused, "pasted", dispatchUUID, 1); got.Error != "withdrawn by a stop of turn "+turn {
				t.Fatalf("the refused line says %q, want the stop's words", got.Error)
			}
			receipts.noAnswer()
			r.quiet()
			if n := r.writes(dispatchUUID); n != 1 {
				t.Fatalf("the bridge wrote the delivery to Claude Code %d times, want once:\n%s", n, r.recorded())
			}
		})
	}
}

// powerLoss models a machine crash on a disk that survives, for the native transcript: of each
// file it keeps what the file held when the bridge last fsynced it, of each directory the entries
// it held as an fsync of it that succeeded began, and nothing else. failFirst, where set, fails
// that many of the first fsyncs of a file, and failDir that many of the first fsyncs of a
// directory; hold, where set, holds every fsync until it is closed.
type powerLoss struct {
	mu                    sync.Mutex
	failFirst, failDir    int
	hold                  chan struct{}
	synced                map[string][]byte
	dirs                  map[string]map[string]bool
	attempts              map[string]int
	fileFailed, dirFailed int
}

func (p *powerLoss) sync(file *os.File) error {
	if p.hold != nil {
		<-p.hold
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.attempts == nil {
		p.synced, p.dirs, p.attempts = make(map[string][]byte), make(map[string]map[string]bool), make(map[string]int)
	}
	p.attempts[file.Name()]++
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.IsDir() {
		if p.dirFailed < p.failDir {
			p.dirFailed++
			return errors.New("input/output error")
		}
		entries, err := os.ReadDir(file.Name())
		if err != nil {
			return err
		}
		if p.dirs[file.Name()] == nil {
			p.dirs[file.Name()] = make(map[string]bool)
		}
		for _, entry := range entries {
			p.dirs[file.Name()][entry.Name()] = true
		}
		return file.Sync()
	}
	if p.fileFailed < p.failFirst {
		p.fileFailed++
		return errors.New("input/output error")
	}
	data, err := os.ReadFile(file.Name())
	if err != nil {
		return err
	}
	p.synced[file.Name()] = data
	return file.Sync()
}

// after is what path holds once the power is back: what its last fsync kept, where the fsync of
// each directory from its own up to root, the Claude configuration directory, kept the entry below
// it, and no file otherwise.
func (p *powerLoss) after(path, root string) ([]byte, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	data, ok := p.synced[path]
	for entry := path; ok && entry != root && entry != filepath.Dir(entry); entry = filepath.Dir(entry) {
		ok = p.dirs[filepath.Dir(entry)][filepath.Base(entry)]
	}
	return data, ok
}

func (p *powerLoss) failures() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fileFailed + p.dirFailed
}

func (p *powerLoss) syncedAny() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.synced) > 0
}

func (p *powerLoss) attemptsAt(path string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attempts[path]
}

// sendAnswered writes the marked person's Send id of uuid with script to r and reads its answer as
// claude-envoy takes it: taken once a sync covers its row (takenOnceSynced), or, where unread, its
// row being one no sync can cover, transcript_unread (unreadOnceSynced).
func sendAnswered(t *testing.T, r *rig, id, uuid, script string, unread bool) {
	t.Helper()
	inbox := r.dialInbox()
	inbox.writeLine(marked(id, uuid, script))
	if unread {
		r.unreadOnceSynced(inbox, id)
	} else {
		r.takenOnceSynced(inbox, id)
	}
}

// A rewrite of the journal settles a take for good by its row only once a sync of the transcript
// it read that row from, and of each directory from the transcript's up to the Claude
// configuration directory, has covered the row: a power loss on a disk that survives then keeps
// the row, though the rewrite dropped the take, and the restart answers the Send's redelivery
// taken from the row and never hands the Send over again. The control, which fsyncs the
// transcript's own directory alone, loses the entries above it, so the restart finds neither take
// nor row and hands the Send over again. One failed fsync of the file is never tried again: the
// take whose row lay in the file before it stays, its Send answered transcript_unread, and the
// restart answers the redelivery from the take; the later Sends, whose rows the file got after the
// failure, settle once a later fsync covers them, so the journal stays bounded. A failed fsync of
// the directory leaves every take of that file, the later Sends' among them, though the file's own
// fsync succeeded, and each of those Sends is answered transcript_unread, as is the redelivery
// after the power loss, whose row is gone. The journal keeps what its own syncs made durable.
func TestATakeARewriteSettledSurvivesAPowerLoss(t *testing.T) {
	const script = "script queued,started,init,row,echo,assistant,completed,result:self:1"
	for _, row := range []struct {
		name               string
		failFirst, failDir int
	}{
		{name: "the sync succeeds"},
		{name: "one sync fails", failFirst: 1},
		{name: "the directory's sync fails", failDir: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			files, loss := &journalFiles{}, &powerLoss{failFirst: row.failFirst, failDir: row.failDir}
			r := startRigWith(t, readAhead, nil, func(cfg *Config) {
				cfg.journalFile, cfg.rewriteEvery, cfg.syncTranscript = files.open, 1, loss.sync
			}, "-p", "--resume", sessionID)
			transcript := filepath.Join(filepath.Dir(r.record), "projects", "project", sessionID+".jsonl")
			take := func(uuid string) bool { return r.journalHolds(JournalTake, uuid) != nil }
			failed := row.failFirst > 0 || row.failDir > 0
			sendAnswered(t, r, "send", dispatchUUID, script, failed)
			later := []string{"a1111111-1111-4111-8111-111111111111", "a2222222-2222-4222-8222-222222222222", "a3333333-3333-4333-8333-333333333333", "a4444444-4444-4444-8444-444444444444"}
			// The last later Send's rewrite may come before its sync, so only the ones before it
			// are sure to settle.
			settled := func() bool { return !slices.ContainsFunc(later[:len(later)-1], take) }
			switch {
			case row.failFirst > 0:
				r.waitFor("the failed fsync of the Send's row", func() bool { return loss.failures() == 1 })
				for i, uuid := range later {
					sendAnswered(t, r, fmt.Sprintf("later-%d", i), uuid, script, false)
				}
				r.waitFor("the later Sends to settle", settled)
				if !take(dispatchUUID) {
					t.Fatal("a rewrite settled the take whose row lay in the file before the failed fsync")
				}
				if n := len(r.journalOf(JournalHandover)); n > 2 {
					t.Fatalf("the journal holds %d handovers, want the Send's and at most the last later Send's", n)
				}
			case row.failDir > 0:
				r.waitFor("the failed fsync of the transcript's directory", func() bool { return loss.failures() == 1 })
				if !loss.syncedAny() {
					t.Fatal("the file's own fsync did not succeed before its directory's failed")
				}
				for i, uuid := range later {
					sendAnswered(t, r, fmt.Sprintf("later-%d", i), uuid, script, true)
				}
				if testwait.Holds(2*time.Second, 10*time.Millisecond, func() bool {
					return !take(dispatchUUID) || slices.ContainsFunc(later, func(uuid string) bool { return !take(uuid) })
				}) {
					t.Fatalf("a rewrite settled a take of a file whose directory's fsync failed: the journal holds %+v", r.journal())
				}
			default:
				sendAnswered(t, r, "later", otherUUID, script, false)
				r.waitFor("a rewrite to settle the Send's take by its synced row", func() bool { return !take(dispatchUUID) })
			}
			again := r.crashed(files, nil, func(cfg *Config) {
				if data, kept := loss.after(transcript, filepath.Dir(r.record)); kept {
					writeRestored(t, filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl"), string(data))
				}
			})
			sendAnswered(t, again, "send", dispatchUUID, script, row.failDir > 0)
			if n := again.writes(dispatchUUID); n != 0 {
				t.Fatalf("after the power loss the restart handed the Send over %d times: its take and its row were both lost", n)
			}
			again.quiet()
		})
	}
}

// No read, answer, stop or append waits for a transcript fsync, nor does a later line of the
// connection a Send waits on: with every fsync held, a step that ends without its echo is answered
// taken from the row the read found, a stop whose step ended so is answered stopped from that
// read, and a person's Send whose client takes receipts is taken and answered take_unrecorded at
// once, so the next Send its client writes on the same connection, as claude-envoy writes each line
// once the one before is answered, is taken and answered so too. While each such Send waits for
// its row's sync its attempt is reported held awaiting_take, which Dispatch shows as the waiting
// line alone. Meanwhile no rewrite settles a take by those rows and no settled line goes out, none
// being synced; once the fsync goes on, the receipts connection gets each Send's settled line, its
// hold is cleared, and the next rewrite settles the rows' takes. The control, which answers such a
// Send only once a sync covers its row, answers neither Send while the fsync is held; a bridge that
// answers them take_unrecorded with no held report leaves Dispatch nothing to show.
func TestAHeldTranscriptSyncHoldsNoReadAnswerStopOrAppend(t *testing.T) {
	files, loss, reports := &journalFiles{}, &powerLoss{hold: make(chan struct{})}, &fakeHeld{}
	release := sync.OnceFunc(func() { close(loss.hold) })
	t.Cleanup(release)
	r := startRigWith(t, readAhead, &stopClock{}, func(cfg *Config) {
		cfg.journalFile, cfg.rewriteEvery, cfg.syncTranscript, cfg.Held = files.open, 1, loss.sync, reports
		answerVersion(t, cfg, preLifecycleVersion)
	}, "-p", "--resume", sessionID)
	answered := func(c *inboxClient, id, what string) stopWireAnswer {
		t.Helper()
		got, ok := c.answerWithin(10 * time.Second)
		if !ok {
			t.Fatalf("%s waited on the held fsync; the bridge logged:\n%s", what, r.log)
		}
		if got.ID != id || !got.OK {
			t.Fatalf("%s got %+v, want %s answered ok", what, got, id)
		}
		return got
	}
	f := r.dialInbox()
	f.writeLine(InboxDelivery{ID: "f", UUID: cancelF, Message: "dispatch-f", Content: "script init,row,assistant,result:none:1"})
	answered(f, "f", "the step-end answer from F's row")
	w := r.idleWatch()
	g := r.dialInbox()
	g.writeLine(InboxDelivery{ID: "g", UUID: cancelG, Message: "dispatch-g", Content: "cancelscript init,row,line:G-row,waitinterrupt,aborted"})
	turn := w.turnState("watch", true)
	r.logged(notJSONLogged("G-row"))
	stop := r.requestStop("stop", turn)
	if got := answered(stop, "stop", "the stop"); got.Outcome != "stopped" {
		t.Fatalf("the stop got %+v, want stopped", got)
	}
	answered(g, "g", "G's answer from its row")
	e := r.dialInbox()
	held := func(id string) {
		t.Helper()
		got, ok := e.answerWithin(10 * time.Second)
		if !ok {
			t.Fatalf("%s waited on the held fsync; the bridge logged:\n%s", id, r.log)
		}
		if got.ID != id || got.OK || got.Code != codeTakeUnrecorded {
			t.Fatalf("%s got %+v, want %s", id, got, codeTakeUnrecorded)
		}
	}
	const script = "script init,echo,assistant,result:self:1"
	eLine, eAttempt := guardedSend(t, "e", "dispatch-e", 1, script)
	hLine, hAttempt := guardedSend(t, "h", "dispatch-h", 1, script)
	e.writeLine(eLine)
	held("e")
	r.reported(reports, heldCall{method: "Attempt", attempt: eAttempt, reason: HeldAwaitingTake})
	e.writeLine(hLine)
	held("h")
	r.reported(reports, heldCall{method: "Attempt", attempt: hAttempt, reason: HeldAwaitingTake})
	receipts := r.receiptsReading("receipts")
	receipts.noAnswer()
	take := func(uuid string) bool { return r.journalHolds(JournalTake, uuid) != nil }
	eUUID, hUUID := eLine["uuid"].(string), hLine["uuid"].(string)
	if loss.syncedAny() || !take(cancelF) || !take(cancelG) || !take(eUUID) || !take(hUUID) {
		t.Fatalf("a take settled by a row no fsync had covered, or one missing: F's take kept %t, G's %t, E's %t, H's %t", take(cancelF), take(cancelG), take(eUUID), take(hUUID))
	}
	if slices.Contains(reports.taken(), heldCall{method: "Attempt", attempt: eAttempt, reason: HeldNone}) {
		t.Fatalf("E's hold was cleared before its settled line went out:\n%s", heldCallsString(reports.taken()))
	}
	release()
	receipts.receiptsOf(JournalAckSettled, "e", "h")
	r.reported(reports, heldCall{method: "Attempt", attempt: eAttempt, reason: HeldNone})
	r.reported(reports, heldCall{method: "Attempt", attempt: hAttempt, reason: HeldNone})
	r.waitFor("a rewrite to settle F's and G's takes by their synced rows", func() bool { return !take(cancelF) && !take(cancelG) })
}

// A restart decides a take whose row its read of the restored transcript finds taken, and the take
// settles in a rewrite only once a sync covers that row, as every row a read finds: a power loss
// on a disk that survives then keeps the row, though the rewrite dropped the take, and the next
// restart answers the Send's redelivery taken from it. Where the one fsync of that row fails the
// take stays, though a later Send whose row came after the failure settles, and the next restart
// answers the redelivery from the take. Neither restart hands the Send over again: its turn had
// output.
func TestARestartsDecidedTakeSurvivesAPowerLoss(t *testing.T) {
	const script = "script queued,started,init,row,echo,assistant,completed,result:self:1"
	for _, row := range []struct {
		name      string
		failFirst int
	}{
		{name: "the sync succeeds"},
		{name: "one sync fails", failFirst: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, _ := earlierHandover(t, []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}},
				[]JournalRecord{{Kind: JournalTake, ID: "send", UUID: dispatchUUID, Evidence: JournalEvidenceEcho},
					{Kind: JournalOutput, Handovers: []JournalAttempt{{ID: "send", UUID: dispatchUUID}}, MessageID: "assistant-one"}}, nil)
			files, loss := &journalFiles{}, &powerLoss{failFirst: row.failFirst}
			r := startRigWith(t, readAhead, nil, func(cfg *Config) {
				cfg.journalFile, cfg.rewriteEvery, cfg.syncTranscript = files.open, 1, loss.sync
				writeRestored(t, filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl"), nativeRow(dispatchUUID))
				seedJournal(t, *cfg, seed)
			}, "-p", "--resume", sessionID)
			transcript := filepath.Join(filepath.Dir(r.record), "projects", "project", sessionID+".jsonl")
			decided := "the restart takes attempt " + dispatchUUID + ": the journal holds a take of it, and the restored transcript holds it or a turn it began"
			if !testwait.Holds(30*time.Second, 10*time.Millisecond, func() bool { return strings.Contains(r.log.String(), decided) }) {
				t.Fatalf("the restart did not decide the take; the journal holds %+v; the bridge logged:\n%s", r.journal(), r.log)
			}
			take := func(uuid string) bool { return r.journalHolds(JournalTake, uuid) != nil }
			if row.failFirst == 0 {
				r.waitFor("the fsync of the take's row", loss.syncedAny)
			} else {
				r.waitFor("the failed fsync of the take's row", func() bool { return loss.failures() == 1 })
			}
			// The later Send's records give the journal rewrites of its own after the sync.
			later := r.dialInbox()
			later.writeLine(marked("later", otherUUID, script))
			r.takenOnceSynced(later, "later")
			if row.failFirst == 0 {
				r.waitFor("a rewrite to settle the take by its synced row", func() bool { return !take(dispatchUUID) })
			} else {
				r.waitFor("a rewrite to settle the later Send's take by its row, synced after the failure", func() bool { return !take(otherUUID) })
				if !take(dispatchUUID) {
					t.Fatal("a rewrite settled the take whose row lay in the file before the failed fsync")
				}
				if record := r.journalHolds(JournalDecided, dispatchUUID); record == nil || record.RowFound {
					t.Fatalf("the restart decided the take with row_found from a row no sync covered: %+v", record)
				}
			}
			again := r.crashed(files, nil, func(cfg *Config) {
				if data, kept := loss.after(transcript, filepath.Dir(r.record)); kept {
					writeRestored(t, filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl"), string(data))
				}
			})
			offered := again.dialInbox()
			offered.writeLine(marked("send", dispatchUUID, script))
			again.takenOnceSynced(offered, "send")
			if n := again.writes(dispatchUUID); n != 0 {
				t.Fatalf("after the power loss the restart handed the Send over %d times: its take and its row were both lost", n)
			}
			again.quiet()
		})
	}
}

// A failed fsync of a transcript file is recorded in the journal, and a restarted bridge bars the
// rows it barred in the same file, known by its device and inode: no row the file held before the
// failed fsync of the file, and where the directory's fsync failed no row at all, settles a take,
// and each Send with such a row is answered transcript_unread. So the take of the Send whose row
// lay there stays, though no redelivery asks for it, while the take of a Send whose row came after
// a failed fsync of the file settles once a later fsync covers it. The restart's rewrites keep the
// failure's record.
func TestARestartBarsTheRowsAFailedTranscriptSyncBarred(t *testing.T) {
	const (
		script    = "script queued,started,init,row,echo,assistant,completed,result:self:1"
		thirdUUID = "c1111111-1111-4111-8111-111111111111"
	)
	for _, row := range []struct {
		name               string
		failFirst, failDir int
	}{
		{name: "the file's sync fails", failFirst: 1},
		{name: "the directory's sync fails", failDir: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			files, loss := &journalFiles{}, &powerLoss{failFirst: row.failFirst, failDir: row.failDir}
			configure := func(cfg *Config) {
				cfg.journalFile, cfg.rewriteEvery, cfg.syncTranscript = files.open, 1, loss.sync
			}
			r := startRigWith(t, readAhead, nil, configure, "-p", "--resume", sessionID)
			transcript := filepath.Join(filepath.Dir(r.record), "projects", "project", sessionID+".jsonl")
			sendAnswered(t, r, "send", dispatchUUID, script, true)
			r.waitFor("the failed fsync of the Send's row", func() bool { return loss.failures() == 1 })
			r.waitFor("the journal to hold the failure", func() bool { return len(r.journalOf(JournalSyncFailed)) == 1 })
			again := r.crashed(files, nil, func(cfg *Config) {
				configure(cfg)
				restored := filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl")
				if err := os.MkdirAll(filepath.Dir(restored), 0o700); err != nil {
					t.Fatal(err)
				}
				// A link keeps the file's device and inode, as a restart on the same disk does.
				if err := os.Link(transcript, restored); err != nil {
					t.Fatal(err)
				}
			})
			take := func(uuid string) bool { return again.journalHolds(JournalTake, uuid) != nil }
			sendAnswered(t, again, "third", thirdUUID, script, row.failDir > 0)
			if row.failFirst > 0 {
				again.waitFor("the third Send's take to settle by its row, written after the failure", func() bool { return !take(thirdUUID) })
				if !take(dispatchUUID) {
					t.Fatal("after the restart a rewrite settled the take whose row lay in the file before the failed fsync")
				}
			} else if testwait.Holds(2*time.Second, 10*time.Millisecond, func() bool { return !take(dispatchUUID) || !take(thirdUUID) }) {
				t.Fatalf("after the restart a rewrite settled a take of a file whose directory's fsync failed: the journal holds %+v", again.journal())
			}
			if n := len(again.journalOf(JournalSyncFailed)); n != 1 {
				t.Fatalf("after the restart's rewrites the journal holds %d records of the failure, want 1", n)
			}
			if n := again.writes(dispatchUUID); n != 0 {
				t.Fatalf("the restart handed the Send over %d times", n)
			}
			again.stepEnds()
			again.quiet()
		})
	}
}

// No row of a file whose fsync failed counts before the failure's record is durable: while the
// record is held back, the bridge fsyncs that file no more, and the later Sends, whose rows came
// after the failure, are taken, their takes appended and they are answered take_unrecorded, but
// no settled line of theirs goes out and their takes stay; once the record is durable, a later
// fsync covers those rows, their settled lines go out and their takes settle. The Send whose row
// lay before the failure is answered transcript_unread, and its take stays.
func TestALaterRowWaitsForTheRecordOfAFailedTranscriptSync(t *testing.T) {
	const script = "script queued,started,init,row,echo,assistant,completed,result:self:1"
	files, loss := &journalFiles{}, &powerLoss{failFirst: 1}
	recording, release := make(chan struct{}), make(chan struct{})
	entered, released := sync.OnceFunc(func() { close(recording) }), sync.OnceFunc(func() { close(release) })
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile, cfg.rewriteEvery, cfg.syncTranscript = files.open, 1, loss.sync
		cfg.recordingSyncFailure = func() {
			entered()
			<-release
		}
	}, "-p", "--resume", sessionID)
	t.Cleanup(released)
	transcript := filepath.Join(filepath.Dir(r.record), "projects", "project", sessionID+".jsonl")
	take := func(uuid string) bool { return r.journalHolds(JournalTake, uuid) != nil }
	sendAnswered(t, r, "send", dispatchUUID, script, true)
	r.waitFor("the failure's record to be on its way", func() bool {
		select {
		case <-recording:
			return true
		default:
			return false
		}
	})
	const thirdUUID = "d1111111-1111-4111-8111-111111111111"
	later, third := r.dialInbox(), r.dialInbox()
	later.writeLine(marked("later", otherUUID, script))
	third.writeLine(marked("third", thirdUUID, script))
	r.waitFor("the later Sends' takes, or a second fsync of the transcript", func() bool {
		return take(otherUUID) && take(thirdUUID) || loss.attemptsAt(transcript) > 1
	})
	if testwait.Holds(2*time.Second, 10*time.Millisecond, func() bool { return loss.attemptsAt(transcript) > 1 || !take(otherUUID) }) {
		t.Fatalf("before the failure's record was durable the bridge fsynced the transcript %d times, or settled the later Send's take (kept: %t)", loss.attemptsAt(transcript), take(otherUUID))
	}
	later.refusedAs("later", codeTakeUnrecorded)
	third.refusedAs("third", codeTakeUnrecorded)
	receipts := r.receiptsReading("receipts")
	receipts.noAnswer()
	released()
	r.waitFor("the journal to hold the failure", func() bool { return len(r.journalOf(JournalSyncFailed)) == 1 })
	receipts.receiptsOf(JournalAckSettled, "later", "third")
	sendAnswered(t, r, "fourth", "d2222222-2222-4222-8222-222222222222", script, false)
	r.waitFor("the later Send's take to settle once the failure's record is durable", func() bool { return !take(otherUUID) })
	if !take(dispatchUUID) {
		t.Fatal("a rewrite settled the take whose row lay in the file before the failed fsync")
	}
}

// A person's Send whose row no sync covers within unreadBound of its take, every fsync held, is
// answered take_unrecorded at once. At the bound a receipts connection that reads transcript_unread
// lines gets one, with which its client posts the not-yet-known reply, while an older one gets
// none, and the Send's owed mark stays: once the fsync goes on, both get its settled line, with
// which its client posts its write receipt. The control, which answers the Send only once a sync
// covers its row, gives it no answer while the fsync is held.
func TestASendWhoseRowNoSyncCoversWithinTheBoundGetsATranscriptUnreadLine(t *testing.T) {
	files, loss, clock := &journalFiles{}, &powerLoss{hold: make(chan struct{})}, &stopClock{}
	release := sync.OnceFunc(func() { close(loss.hold) })
	t.Cleanup(release)
	r := startRigWith(t, readAhead, clock, func(cfg *Config) {
		cfg.journalFile, cfg.syncTranscript = files.open, loss.sync
	}, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, sendScript))
	if got, ok := inbox.answerWithin(10 * time.Second); !ok || got.ID != "send" || got.OK || got.Code != codeTakeUnrecorded {
		t.Fatalf("the Send got %+v (answered %t), want %s at once; the bridge logged:\n%s", got, ok, codeTakeUnrecorded, r.log)
	}
	reading, older := r.receiptsReading("reading"), r.receiptClient("older")
	reading.noAnswer()
	clock.raise(unreadBound)
	if line := reading.receiptsOf(codeTranscriptUnread, "send")["send"]; !strings.Contains(line.Error, fmt.Sprintf("within %v of its take", unreadBound)) {
		t.Fatalf("the transcript_unread line is %+v, want one that says no sync covered the row within the bound", line)
	}
	older.noAnswer()
	if r.journalHolds(JournalOwed, dispatchUUID) == nil {
		t.Fatal("the Send's owed mark is gone")
	}
	release()
	reading.receiptsOf(JournalAckSettled, "send")
	older.receipt(JournalAckSettled, "send", dispatchUUID, 0)
}

// A transcript file below a directory that cannot be opened has its rows fail as a failed fsync
// of that directory does, and the syncs go on: the Send whose row lies there, answered
// take_unrecorded while its fsync is held, gets a transcript_unread line, and the journal holds the
// failure. The control stops syncing at the failed open, and the Send waits on with no answer.
func TestATranscriptDirectoryThatCannotBeOpenedFailsItsRows(t *testing.T) {
	began, hold := make(chan struct{}, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release)
	r := startRigWith(t, readAhead, &stopClock{}, func(cfg *Config) {
		cfg.journalFile = (&journalFiles{}).open
		cfg.syncTranscript = func(file *os.File) error {
			select {
			case began <- struct{}{}:
			default:
			}
			<-hold
			return file.Sync()
		}
	}, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, sendScript))
	r.stepEnds()
	if got, ok := inbox.answerWithin(10 * time.Second); !ok || got.ID != "send" || got.OK || got.Code != codeTakeUnrecorded {
		t.Fatalf("the Send got %+v (answered %t), want %s; the bridge logged:\n%s", got, ok, codeTakeUnrecorded, r.log)
	}
	testwait.Receive(t, "the held fsync of the Send's row", began)
	project := filepath.Join(filepath.Dir(r.record), "projects", "project")
	if err := os.Rename(project, project+"-moved"); err != nil {
		t.Fatal(err)
	}
	release()
	r.receiptsReading("reading").receiptsOf(codeTranscriptUnread, "send")
	r.waitFor("the journal to hold the failure, which bars every row of the file", func() bool {
		return slices.ContainsFunc(r.journalOf(JournalSyncFailed), func(f JournalRecord) bool { return f.DirectoryFailed })
	})
}

// A failed fsync whose record the journal fails to write once stays unrecorded: no later row of
// its file counts until the journal records again, when the record is appended again, and a
// restart on the same file bars the rows below the failure, so a line marked row_seen of the Send
// whose row lay there is answered transcript_unread. The control marks the failure recorded though
// its append failed: the later Send settles with the journal holding no record of the failure.
func TestASyncFailureWhoseRecordFailsIsRecordedOnceTheJournalRecordsAgain(t *testing.T) {
	const script = "script queued,started,init,row,echo,assistant,completed,result:self:1"
	files, loss := &journalFiles{failSyncOf: `"kind":"sync_failed"`}, &powerLoss{failFirst: 1}
	configure := func(cfg *Config) { cfg.journalFile, cfg.syncTranscript = files.open, loss.sync }
	r := startRigWith(t, readAhead, nil, configure, "-p", "--resume", sessionID)
	transcript := filepath.Join(filepath.Dir(r.record), "projects", "project", sessionID+".jsonl")
	sendAnswered(t, r, "send", dispatchUUID, script, true)
	r.waitFor("the failed append of the failure's record", files.failedOnce)
	sendAnswered(t, r, "later", otherUUID, script, false)
	if len(r.journalOf(JournalSyncFailed)) == 0 {
		t.Fatalf("the later Send's row counted while the journal held no record of the failure: %+v", r.journal())
	}
	again := r.crashed(files, nil, func(cfg *Config) {
		configure(cfg)
		restored := filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl")
		if err := os.MkdirAll(filepath.Dir(restored), 0o700); err != nil {
			t.Fatal(err)
		}
		// A link keeps the file's device and inode, as a restart on the same disk does.
		if err := os.Link(transcript, restored); err != nil {
			t.Fatal(err)
		}
	})
	seen := again.dialInbox()
	seen.writeLine(seenLine(""))
	seen.refusedAs("send", codeTranscriptUnread)
}

// writebackErrors models the kernel's report of a writeback error to the fsyncs of a transcript
// file (lib/errseq.c): an error reaches each handle open when it happened, and a handle opened
// after it only where no fsync has seen it yet. Each handle counts as opened at its first fsync,
// which follows its open at once. Directories sync as they are.
type writebackErrors struct {
	mu      sync.Mutex
	errors  int
	seen    bool
	handles map[*os.File]int
}

func (w *writebackErrors) sync(file *os.File) error {
	if info, err := file.Stat(); err == nil && info.IsDir() {
		return file.Sync()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.handles == nil {
		w.handles = make(map[*os.File]int)
	}
	sample, open := w.handles[file]
	if !open {
		sample = w.errors
		if !w.seen {
			sample = max(w.errors-1, 0)
		}
	}
	if sample < w.errors {
		w.handles[file], w.seen = w.errors, true
		return errors.New("input/output error")
	}
	w.handles[file] = sample
	return file.Sync()
}

// failSeenElsewhere is a writeback error of the file that another process's fsync sees first.
func (w *writebackErrors) failSeenElsewhere() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.errors, w.seen = w.errors+1, true
}

// The bridge keeps one handle of a transcript file open from its first fsync on, so a writeback
// error another process's fsync saw first still reaches the bridge's next fsync, and the Send
// whose row that fsync was for is answered transcript_unread. The control, which opens the file
// again for each fsync, takes no error on its new handle and settles that Send.
func TestTheBridgeKeepsOneHandleOfATranscriptFileForEachError(t *testing.T) {
	errs := &writebackErrors{}
	r := startRigWith(t, readAhead, nil, func(cfg *Config) { cfg.syncTranscript = errs.sync }, "-p", "--resume", sessionID)
	sendAnswered(t, r, "first", otherUUID, sendScript, false)
	errs.failSeenElsewhere()
	sendAnswered(t, r, "second", dispatchUUID, sendScript, true)
}

// fileTail reads back from a file's end the offset and the last row a read of the whole file ends
// at (readNativeFile): past a last line that is not whole, past rows with no UUID, through a line
// longer than its first block, and through a fragment a kill left before a whole row.
func TestAFilesTailIsWhereAReadOfTheWholeFileEnds(t *testing.T) {
	long := `{"type":"user","uuid":"long","message":{"role":"user","content":"` + strings.Repeat("x", 200<<10) + `"}}` + "\n"
	for _, row := range []struct{ name, data, last string }{
		{name: "an empty file"},
		{name: "no whole line", data: `{"type":"user","uuid":"cut"`},
		{name: "a last line not whole", data: nativeRow("one") + nativeRow("two") + `{"type":"user","uuid":"cut"`, last: "two"},
		{name: "rows with no UUID last", data: nativeRow("one") + `{"type":"queue-operation","operation":"remove"}` + "\nnot a row\n", last: "one"},
		{name: "a line longer than a block", data: nativeRow("one") + long, last: "long"},
		{name: "a fragment before a whole row", data: nativeRow("one") + `{"type":"user","uu` + nativeRow("two"), last: "two"},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			if err := os.WriteFile(path, []byte(row.data), 0o600); err != nil {
				t.Fatal(err)
			}
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			whole, _, _, err := readNativeFile(file, nativeFile{}, nativeRows{written: map[string]struct{}{}, dropped: map[string]struct{}{}})
			if err != nil {
				t.Fatal(err)
			}
			end, last, err := fileTail(file, int64(len(row.data)))
			if err != nil || end != whole.end || last != whole.last || last != row.last {
				t.Fatalf("the tail is %d, %q, %v; a whole read ends at %d, %q, and the row is %q", end, last, err, whole.end, whole.last, row.last)
			}
		})
	}
}

// A launch's gaps: every row up to its tails where the journal holds no record; none where it
// holds no start record; the newest start's gaps that no run_gap record decided; and, where that
// start's launch ended cleanly and the transcript ended elsewhere since, the rows after that end.
// An older launch's clean end, or a newest start with no end, adds no gap.
func TestALaunchsGapsComeFromTheNewestStartAndItsCleanEnd(t *testing.T) {
	own := []JournalTail{{Path: "transcript", Size: 30, Row: "now"}}
	ended := []JournalTail{{Path: "transcript", Size: 20, Row: "then"}}
	inherited := JournalGap{From: []JournalTail{{Path: "transcript", Row: "before"}}, UpTo: []JournalTail{{Path: "transcript", Row: "launch"}}}
	start := func(launch string, gaps ...JournalGap) JournalRecord {
		return JournalRecord{Kind: JournalRunStart, Launch: launch, Gaps: gaps}
	}
	end := func(launch string, tails []JournalTail) JournalRecord {
		return JournalRecord{Kind: JournalRunEnd, Launch: launch, Tails: tails}
	}
	capture := JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture"}
	for _, row := range []struct {
		name    string
		records []JournalRecord
		tails   []JournalTail
		want    []JournalGap
	}{
		{name: "no record", tails: own, want: []JournalGap{{UpTo: own}}},
		{name: "no record and no transcript"},
		{name: "no start record", records: []JournalRecord{capture}, tails: own},
		{name: "a start with no end", records: []JournalRecord{start("a")}, tails: own},
		{name: "a start whose gap no record decided", records: []JournalRecord{start("a", inherited)}, tails: own, want: []JournalGap{inherited}},
		{name: "a start whose gap a record decided", records: []JournalRecord{start("a", inherited), {Kind: JournalRunGap, Launch: "a"}}, tails: own},
		{name: "a clean end where the transcript ended", records: []JournalRecord{start("a"), end("a", own)}, tails: own},
		{name: "a clean end the transcript grew past", records: []JournalRecord{start("a"), end("a", ended)}, tails: own,
			want: []JournalGap{{From: ended, UpTo: own}}},
		{name: "a clean end, and no tails of the launch", records: []JournalRecord{start("a"), end("a", ended)}},
		{name: "an older launch's clean end", records: []JournalRecord{start("a"), end("a", ended), start("b")}, tails: own},
		{name: "an undecided gap and a clean end", records: []JournalRecord{start("a", inherited), end("a", ended)}, tails: own,
			want: []JournalGap{inherited, {From: ended, UpTo: own}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := launchGaps(row.records, row.tails); !reflect.DeepEqual(got, row.want) {
				t.Fatalf("the gaps are %+v, want %+v", got, row.want)
			}
		})
	}
}

// A row lies in a gap where it comes after the row of the gap's From that its file holds, and at
// or before the row of its UpTo there; a file From names no row of starts after the end. Where the
// read found no row a tail of From names, no row lies in the gap, and a file UpTo names no row of
// holds the launch's own rows.
func TestARowLiesInAGapByWhereItsReadFoundTheGapsRows(t *testing.T) {
	gap := JournalGap{From: []JournalTail{{Path: "a", Row: "end"}}, UpTo: []JournalTail{{Path: "a", Row: "launch"}, {Path: "b", Row: "launch-b"}}}
	places := map[string][]rowPlace{"end": {{file: 0, offset: 100}}, "launch": {{file: 0, offset: 300}}, "launch-b": {{file: 1, offset: 50}}}
	for _, row := range []struct {
		name   string
		at     rowPlace
		places map[string][]rowPlace
		holds  bool
	}{
		{name: "after the end and before the launch", at: rowPlace{file: 0, offset: 200}, places: places, holds: true},
		{name: "the launch's own last row", at: rowPlace{file: 0, offset: 300}, places: places, holds: true},
		{name: "the end's own row", at: rowPlace{file: 0, offset: 100}, places: places},
		{name: "before the end", at: rowPlace{file: 0, offset: 10}, places: places},
		{name: "after the launch", at: rowPlace{file: 0, offset: 400}, places: places},
		{name: "a file the end names no row of", at: rowPlace{file: 1, offset: 10}, places: places, holds: true},
		{name: "a file made after the launch", at: rowPlace{file: 2, offset: 10}, places: places},
		{name: "the end's row cut from the transcript", at: rowPlace{file: 0, offset: 200},
			places: map[string][]rowPlace{"launch": {{file: 0, offset: 300}}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := gap.holds(row.at, row.places); got != row.holds {
				t.Fatalf("holds is %v, want %v", got, row.holds)
			}
		})
	}
}
