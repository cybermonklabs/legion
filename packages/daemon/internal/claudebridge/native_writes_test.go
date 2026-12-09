package claudebridge

import (
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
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

func TestNativeWritesIgnoresOnlyUnterminatedRows(t *testing.T) {
	complete := `{"type":"user","uuid":"` + dispatchUUID + `","message":{"role":"user"}}`
	for _, row := range []struct {
		name    string
		text    string
		written bool
		wantErr bool
	}{
		{name: "empty"},
		{name: "complete row", text: complete + "\n", written: true},
		{name: "complete row before fragment", text: complete + "\n" + `{"type":`, written: true},
		{name: "fragment alone", text: `{"type":`},
		{name: "valid JSON without newline", text: complete},
		{name: "malformed completed row", text: "{invalid}\n", wantErr: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			written := make(map[string]struct{})
			err := readNativeWrites(strings.NewReader(row.text), written)
			if (err != nil) != row.wantErr {
				t.Fatalf("readNativeWrites error = %v, want error %t", err, row.wantErr)
			}
			_, found := written[dispatchUUID]
			if found != row.written || len(written) > 1 {
				t.Fatalf("native UUIDs = %v, want target written %t", written, row.written)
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
			answer := make(chan InboxAnswer, 1)
			deliverReconciled(t, bridge, delivery{id: "envelope", uuid: dispatchUUID, content: "words", answer: answer})
			if row.written {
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

func TestDispatchSendWrittenNativeUUIDSuppressesAReplayCardAfterRestart(t *testing.T) {
	cfg := nativeFixture(t, `{"type":"user","uuid":"`+dispatchUUID+`","message":{"role":"user","content":"original words"}}`+"\n")
	bridge := &bridge{cfg: cfg, turn: "turn", log: log.New(io.Discard, "", 0)}
	answer := make(chan InboxAnswer, 1)
	deliverReconciled(t, bridge, delivery{id: "new-envelope-id", uuid: dispatchUUID, content: "envoy: a replay card with other text", answer: answer})
	if got := <-answer; !got.OK {
		t.Fatal(got.Error)
	}
	if len(bridge.queue) != 0 || len(bridge.taking) != 0 {
		t.Fatal("the native turn was queued a second time as a card")
	}
}

func TestDispatchSendWithoutItsNativeUUIDStillArrivesAndOnlyItsExactEchoAcknowledgesIt(t *testing.T) {
	cfg := nativeFixture(t, `{"type":"user","uuid":"another-native-turn","message":{"role":"user","content":"same words"}}`+"\n")
	bridge := &bridge{cfg: cfg, turn: "turn", log: log.New(io.Discard, "", 0)}
	answer := make(chan InboxAnswer, 1)
	deliverReconciled(t, bridge, delivery{id: "envelope", uuid: dispatchUUID, content: "same words", answer: answer})
	if len(bridge.queue) != 1 {
		t.Fatal("an unwritten Send was suppressed by matching text")
	}
	bridge.taking, bridge.queue = bridge.queue, nil
	message := json.RawMessage(`{"role":"user","content":[{"type":"text","text":"same words"}]}`)
	bridge.echoed(message, "another-native-turn")
	select {
	case <-answer:
		t.Fatal("another UUID acknowledged this Send")
	default:
	}
	bridge.echoed(message, dispatchUUID)
	if got := <-answer; !got.OK {
		t.Fatal(got.Error)
	}
	if len(bridge.taking) != 0 {
		t.Fatal("the exact native echo did not settle its Send")
	}
}

func TestDispatchSendDoesNotSuppressOrInjectWhenNativeReconciliationFails(t *testing.T) {
	cfg := nativeFixture(t, "{incomplete native row\n")
	bridge := &bridge{cfg: cfg, turn: "turn", log: log.New(io.Discard, "", 0)}
	answer := make(chan InboxAnswer, 1)
	deliverReconciled(t, bridge, delivery{id: "envelope", uuid: dispatchUUID, content: "words", answer: answer})
	if got := <-answer; got.OK {
		t.Fatal("an unreadable native transcript was acknowledged")
	}
	if len(bridge.queue) != 0 {
		t.Fatal("a failed native read injected a possibly duplicated turn")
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
	// Neither file is a transcript: a read that took either for one would fail on its line.
	writeFile(file, "{not a native row\n")
	writeFile(filepath.Join(projects, sessionID+".jsonl"), "{not a native row\n")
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
	inbox.writeLine(InboxDelivery{ID: "unwritten", UUID: "44444444-4444-4444-8444-444444444444", Message: "dispatch-unwritten", Content: "say not yet written"})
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
	directory := filepath.Join(filepath.Dir(r.record), "projects", "project")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		r.t.Fatal(err)
	}
	path := filepath.Join(directory, sessionID+".jsonl")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		r.t.Fatal(err)
	}
	return path
}

// transcriptRead waits for the bridge to open the held transcript at path and answers its write
// end, which the test holds open so that the bridge's read waits on it. A write-only open that
// does not wait succeeds only once a reader holds the pipe, so its success is the bridge's read
// under way. The cleanup closes the write end, which ends a read still waiting whatever the test's
// outcome, so the rig's own cleanup can end the bridge.
func (r *rig) transcriptRead(path string) *os.File {
	r.t.Helper()
	var writer *os.File
	r.waitFor("the bridge to open the native transcript", func() bool {
		file, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return false
		}
		writer = file
		return true
	})
	r.t.Cleanup(func() { _ = writer.Close() })
	return writer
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
// Code never reads it. A read that fails proves neither: the Send is refused, not withdrawn, and
// the Stop names nothing.
func TestDispatchSendReconciledAfterItsStopsTurnEndedIsTheStopsToWithdraw(t *testing.T) {
	for _, row := range []struct {
		name      string
		rows      string
		withdrawn bool
	}{
		{name: "unwritten", rows: nativeRow("another-native-turn"), withdrawn: true},
		{name: "unreadable", rows: "{not a native row\n"},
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
			finishTranscript(t, reading, row.rows)
			if row.withdrawn {
				inbox.deliveryAnswer("native", "withdrawn by a stop of turn "+turn, "withdrawn")
				c.stopAnswer("stop", "stopped", "dispatch-native")
			} else {
				var got stopWireAnswer
				inbox.readLine(&got)
				if got.ID != "native" || got.OK || got.Code != "" || !strings.HasPrefix(got.Error, "cannot reconcile this delivery with the native transcript") {
					t.Fatalf("the Send an unreadable transcript could not reconcile was answered %+v, want it refused", got)
				}
				c.stopAnswer("stop", "stopped")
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

// A Stop whose turn ended keeps its three-second bound while the transcript's read decides what
// it withdraws. The bound passing first answers it not_taken, as for a Stop no result answered in
// time, and it withdraws nothing: the Send it captured runs once the transcript shows it unwritten.
func TestDispatchSendReconciledPastItsStopsBoundIsNotTheStops(t *testing.T) {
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
	clock.raise(turnStopTimeout)
	c.stopAnswer("stop", "not_taken")
	finishTranscript(t, reading, nativeRow("another-native-turn"))
	r.expect("agent_start", nil)
	inbox.deliveryAnswer("native", "", "")
	r.expect("agent_end", nil)
	if !strings.Contains(r.recorded(), `"text":"say kept past the bound"`) {
		t.Fatalf("Claude Code never read the Send a Stop past its bound left queued:\n%s", r.recorded())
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
