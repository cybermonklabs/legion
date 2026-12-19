package claudebridge

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The events of a model answer as the provider streams them, in order.
const (
	eventMessageStart = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_stalled\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"fake\",\"stop_reason\":null,\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n"
	eventBlockStart   = "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"
	eventBlockDelta   = "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"done\"}}\n\n"
	eventBlockStop    = "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"
	eventMessageDelta = "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n"
	eventMessageStop  = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
)

// answerEvents is a whole model answer's event stream.
const answerEvents = eventMessageStart + eventBlockStart + eventBlockDelta + eventBlockStop + eventMessageDelta + eventMessageStop

// stalledProvider is a provider whose answer to the fake Claude Code's model call (modelCall) is an
// event stream that stops after head until the test releases the rest, as a model answer that
// stalls does. It answers every other request at once: an auxiliary one, or a model call of the
// test's own, as a session title's is.
type stalledProvider struct {
	url     string
	release func()
}

func newStalledProvider(t *testing.T, head string) *stalledProvider {
	t.Helper()
	released := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		if req.URL.Path != "/v1/messages" || !bytes.Contains(body, []byte(`"fake"`)) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, head)
		w.(http.Flusher).Flush()
		select {
		case <-released:
		case <-req.Context().Done():
			return
		}
		_, _ = io.WriteString(w, strings.TrimPrefix(answerEvents, head))
	}))
	t.Cleanup(server.Close)
	release := sync.OnceFunc(func() { close(released) })
	// A row that fails with the answer held lets it end before the server's Close waits for it.
	t.Cleanup(release)
	return &stalledProvider{url: server.URL, release: release}
}

// seekRig runs a bridge whose capture forwards Claude Code's model calls to provider, its timers on
// clock, with extra in Claude Code's environment and configure, where set, changing its Config.
func seekRig(t *testing.T, provider *stalledProvider, clock Clock, extra []string, configure func(*Config)) *rig {
	t.Helper()
	return startRigWith(t, slices.Concat([]string{"ANTHROPIC_BASE_URL=" + provider.url}, readAhead, extra), clock, func(cfg *Config) {
		cfg.journalFile = (&journalFiles{}).open
		if configure != nil {
			configure(cfg)
		}
	}, "-p", "--resume", sessionID)
}

// preLifecycle has the fake answer --version with a release before lifecycle rows, under which it
// reports none (noLifecycle): the capture's model request is then the one sign that Claude Code
// started a frame.
func preLifecycle(t *testing.T) func(*Config) {
	return func(cfg *Config) { answerVersion(t, cfg, preLifecycleVersion) }
}

// transcriptReads is how many reads of the native transcript the bridge has logged as succeeding.
func transcriptReads(r *rig) int {
	return strings.Count(r.log.String(), "bytes of the native transcript in")
}

// takenByRowWithin fails t unless the journal comes to hold the take of uuid's frame, on its row,
// within within's few seconds.
func takenByRowWithin(t *testing.T, r *rig, uuid, what string) {
	t.Helper()
	within(t, r, what, func() bool {
		take := r.journalHolds(JournalTake, uuid)
		return take != nil && take.Evidence == JournalEvidenceRow
	})
}

// answerHeld fails t where the fake Claude Code has read the rest of the model answer: the
// provider still holds it.
func answerHeld(t *testing.T, r *rig) {
	t.Helper()
	if recorded := r.recorded(); !strings.Contains(recorded, "model 200 held") || strings.Contains(recorded, "model read") {
		t.Fatalf("the model answer is not held at the provider:\n%s", recorded)
	}
}

// takenOnceOn fails t unless the journal holds one take of uuid's frame, on evidence, and the
// bridge wrote that frame to Claude Code once.
func takenOnceOn(t *testing.T, r *rig, uuid, evidence string) {
	t.Helper()
	if takes := r.journalAll(JournalTake, uuid); len(takes) != 1 || takes[0].Evidence != evidence {
		t.Fatalf("the journal holds the takes %+v of the frame, want one on its %s", takes, evidence)
	}
	if n := r.writes(uuid); n != 1 {
		t.Fatalf("the bridge wrote the frame %d times, want once:\n%s", n, r.recorded())
	}
}

// postThrough sends Claude Code's request to path through the capture, as Claude Code does, and
// reads the answer whole.
func postThrough(t *testing.T, r *rig, path, body string) {
	t.Helper()
	resp, err := http.Post(r.recordedEnv("ANTHROPIC_BASE_URL")+path, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("the capture answered %s with %d: %v", path, resp.StatusCode, err)
	}
}

// writtenMessage is the message of the frame of uuid as the bridge wrote it to Claude Code.
func writtenMessage(t *testing.T, r *rig, uuid string) json.RawMessage {
	t.Helper()
	for _, line := range strings.Split(claudeRead(r.recorded()), "\n") {
		if strings.Contains(line, `"uuid":"`+uuid+`"`) {
			return frameMessage(t, []byte(line))
		}
	}
	t.Fatalf("the bridge wrote no frame of %s:\n%s", uuid, r.recorded())
	return nil
}

// appendRow appends row, one whole line, to the transcript, as Claude Code writes one.
func appendRow(t *testing.T, r *rig, row string) {
	t.Helper()
	path := rigTranscript(r)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(row); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

// stalledScript is a Send's turn as Claude Code 2.1.310 and 2.1.311 run it: started, its model
// request, its user row in the transcript, and its echo only once the model answer's first block
// has ended, which here is once the provider releases the rest of the answer.
const stalledScript = "script queued,started,init,model:hold,row,line:row-written,readmodel,echo,assistant,completed,result:self:1"

// A Send Claude Code started, whose row it wrote to the transcript after its model request, is
// taken on that row while the model answer stalls, after message_start or after the first block's
// delta: the read its start sets off a read gap (rereadDelay) later takes it, on the bridge's clock
// raised by that one gap, and its line is answered and settled while the provider still holds the
// answer. Its echo, once the answer goes on, decides nothing more: the frame has one take, on its
// row, and was written once.
func TestASendIsTakenOnItsRowWhileItsModelAnswerStalls(t *testing.T) {
	for _, row := range []struct{ name, head string }{
		{name: "after message_start", head: eventMessageStart},
		{name: "after the first block's delta", head: eventMessageStart + eventBlockStart + eventBlockDelta},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			provider := newStalledProvider(t, row.head)
			r := seekRig(t, provider, clock, nil, nil)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, stalledScript))
			r.logged(notJSONLogged("row-written"))
			answerHeld(t, r)
			clock.raise(rereadDelay)
			takenByRowWithin(t, r, dispatchUUID, "the Send's take on its row, one read gap after its start")
			r.takenOnceSynced(inbox, "send")
			answerHeld(t, r)
			provider.release()
			r.stepEnds()
			takenOnceOn(t, r, dispatchUUID, JournalEvidenceRow)
		})
	}
}

// An agent's line Claude Code started and wrote to its transcript with no echo, as Claude Code
// 2.1.310 and 2.1.311 run a body that holds <local-command-stdout> or <bash-stdout>, is answered
// taken on its row one read gap after its start, while its model answer is still held, so before
// its step's result: the row alone proves the take. Its one take is on its row, and it was written
// once.
func TestAnUnechoedAgentLineIsAnsweredTakenOnItsRowBeforeItsStepsResult(t *testing.T) {
	clock := &stopClock{}
	provider := newStalledProvider(t, eventMessageStart)
	r := seekRig(t, provider, clock, nil, nil)
	agent := r.dialInbox()
	agent.writeLine(map[string]any{"id": "agent", "uuid": dispatchUUID, "content": "script queued,started,init,model:hold,row,line:row-written,readmodel,assistant,completed,result:self:1"})
	r.logged(notJSONLogged("row-written"))
	agent.noAnswer()
	clock.raise(rereadDelay)
	if got, answered := agent.answerWithin(5 * time.Second); !answered || got.ID != "agent" || !got.OK || got.Error != "" || got.Code != "" {
		t.Fatalf("the line got %+v (answered %t) while its model answer was held, want it taken on its row; the bridge logged:\n%s", got, answered, r.log)
	}
	answerHeld(t, r)
	provider.release()
	r.stepEnds()
	takenOnceOn(t, r, dispatchUUID, JournalEvidenceRow)
}

// Where Claude Code reports no lifecycle states, the capture's first model request since the
// hand-over is what starts the read: an auxiliary request (count_tokens) starts none, however many
// read gaps pass, though the transcript holds the frame's row already; the frame's model request
// then has the read take it on that row while its answer stalls.
func TestTheCapturesModelRequestStartsTheReadAndAnAuxiliaryRequestDoesNot(t *testing.T) {
	clock := &stopClock{}
	provider := newStalledProvider(t, eventMessageStart)
	r := seekRig(t, provider, clock, noLifecycle, preLifecycle(t))
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script init:self,row,line:row-written,gate:model,model:hold,line:requested,readmodel,echo,assistant,result:self:1"))
	r.logged(notJSONLogged("row-written"))
	reads := transcriptReads(r)
	postThrough(t, r, "/v1/messages/count_tokens", `{"model":"fake"}`)
	clock.raise(3 * rereadDelay)
	inbox.noAnswer()
	if n := transcriptReads(r) - reads; n != 0 {
		t.Fatalf("an auxiliary request had the transcript read %d times; the bridge logged:\n%s", n, r.log)
	}
	if take := r.journalHolds(JournalTake, dispatchUUID); take != nil {
		t.Fatalf("the frame was taken before its model request: %+v", take)
	}
	r.release("model")
	r.logged(notJSONLogged("requested"))
	clock.raise(4 * rereadDelay)
	takenByRowWithin(t, r, dispatchUUID, "the Send's take on its row after its model request")
	r.takenOnceSynced(inbox, "send")
	answerHeld(t, r)
	provider.release()
	r.stepEnds()
	takenOnceOn(t, r, dispatchUUID, JournalEvidenceRow)
}

// A model request of another's after the hand-over, as a session title's is, starts the reads
// before Claude Code has written the frame's row, and they decide nothing: not the row of another
// UUID that carries the frame's very words, read gap after read gap. Once Claude Code writes the
// frame's own row, the next read takes it, while its model answer stalls.
func TestReadsBeforeTheFramesRowDecideNothingUntilItsRow(t *testing.T) {
	clock := &stopClock{}
	provider := newStalledProvider(t, eventMessageStart)
	r := seekRig(t, provider, clock, noLifecycle, preLifecycle(t))
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script init:self,line:at-row,gate:row,model:hold,row,line:row-written,readmodel,echo,assistant,result:self:1"))
	r.logged(notJSONLogged("at-row"))
	reads := transcriptReads(r)
	postThrough(t, r, "/v1/messages", `{"model":"title"}`)
	clock.raise(rereadDelay)
	within(t, r, "a read the title's model request sets off", func() bool { return transcriptReads(r) > reads })
	appendRow(t, r, claudeUserRow(otherUUID, repairParent, writtenMessage(t, r, dispatchUUID)))
	for gap := 2; gap <= 4; gap++ {
		clock.raise(time.Duration(gap) * rereadDelay)
		within(t, r, "the next read gap's read", func() bool { return transcriptReads(r) >= reads+gap })
	}
	if take := r.journalHolds(JournalTake, dispatchUUID); take != nil {
		t.Fatalf("the frame was taken before its row, on the row of another UUID with its words: %+v", take)
	}
	inbox.noAnswer()
	r.release("row")
	r.logged(notJSONLogged("row-written"))
	clock.raise(5 * rereadDelay)
	takenByRowWithin(t, r, dispatchUUID, "the Send's take on its own row")
	r.takenOnceSynced(inbox, "send")
	answerHeld(t, r)
	provider.release()
	r.stepEnds()
	takenOnceOn(t, r, dispatchUUID, JournalEvidenceRow)
}

// A Send whose client takes receipts, taken on its row while its model answer stalls, is answered
// only as its row's sync allows: take_unrecorded, which claims no take its client keeps, while that
// sync is held, and its settled line only once the sync covers the row.
func TestASendTakenOnItsRowWhileItsAnswerStallsIsSettledOnlyOnceItsRowIsSynced(t *testing.T) {
	clock := &stopClock{}
	provider := newStalledProvider(t, eventMessageStart)
	synced := make(chan struct{})
	syncs := sync.OnceFunc(func() { close(synced) })
	t.Cleanup(syncs)
	r := seekRig(t, provider, clock, nil, func(cfg *Config) {
		cfg.syncTranscript = func(file *os.File) error {
			<-synced
			return file.Sync()
		}
	})
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, stalledScript))
	r.logged(notJSONLogged("row-written"))
	clock.raise(rereadDelay)
	takenByRowWithin(t, r, dispatchUUID, "the Send's take on its row, one read gap after its start")
	if got, answered := inbox.answerWithin(5 * time.Second); !answered || got.ID != "send" || got.OK || got.Code != codeTakeUnrecorded {
		t.Fatalf("the Send got %+v (answered %t) while its row's sync was held, want %s", got, answered, codeTakeUnrecorded)
	}
	receipts := r.receiptsReading("receipts")
	receipts.noAnswer()
	syncs()
	if line := receipts.receiptsOf(JournalAckSettled, "send")["send"]; line.UUID != dispatchUUID {
		t.Fatalf("the settled line is %+v, want the Send's attempt", line)
	}
	answerHeld(t, r)
	provider.release()
	r.stepEnds()
	takenOnceOn(t, r, dispatchUUID, JournalEvidenceRow)
}

// A Send taken on its row while its model answer stalls, whose echo or result naming it alone then
// comes while no sync covers that row, and whose row's sync then fails, is told taken: its
// transcript_unread line carries the report row_unsaved, which its client posts as the taken
// receipt in place of the cannot-tell reply, since that echo or result proves the take. The journal
// holds that evidence's take after the row's, so a restart reads the same. A bridge that drops
// what comes after a take by row tells the client nothing of the take.
func TestAnEchoOrResultAfterATakeByRowProvesTheTakeWhoseRowsSyncFails(t *testing.T) {
	for _, row := range []struct{ name, script, evidence string }{
		{name: "its echo", script: stalledScript, evidence: JournalEvidenceEcho},
		{name: "a result naming it alone", script: "script queued,started,init,model:hold,row,line:row-written,readmodel,assistant,completed,result:self:1", evidence: JournalEvidenceResult},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			provider := newStalledProvider(t, eventMessageStart)
			held := make(chan struct{})
			syncs := sync.OnceFunc(func() { close(held) })
			t.Cleanup(syncs)
			r := seekRig(t, provider, clock, nil, func(cfg *Config) {
				cfg.syncTranscript = func(file *os.File) error {
					<-held
					return failFileSyncs(file)
				}
			})
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, row.script))
			r.logged(notJSONLogged("row-written"))
			clock.raise(rereadDelay)
			takenByRowWithin(t, r, dispatchUUID, "the Send's take on its row, one read gap after its start")
			provider.release()
			r.stepEnds()
			syncs()
			if taken := r.unreadOnceSynced(inbox, "send"); taken == nil || !reflect.DeepEqual(*taken, takenReport{Reason: takenRowUnsaved}) {
				t.Fatalf("the transcript_unread line of a take its %s proves carries the report %+v, want row_unsaved alone; the bridge logged:\n%s", row.evidence, taken, r.log)
			}
			takes := r.journalAll(JournalTake, dispatchUUID)
			if len(takes) != 2 || takes[0].Evidence != JournalEvidenceRow || takes[1].Evidence != row.evidence {
				t.Fatalf("the journal holds the takes %+v, want one on its row and then one on its %s", takes, row.evidence)
			}
		})
	}
}

// A Send taken on its row while its model answer stalls, whose row no sync can cover before its
// echo comes, is told what that echo proves: the sync of its row fails while the answer stalls, or
// the fsync of the transcript's directory failed before its row, which bars every row of the file.
// Its client gets no transcript_unread line while the step is open and the echo can still come;
// once the echo, or a result naming it alone, comes, the line it gets carries the report
// row_unsaved, and where the step ends with neither, the line goes out then with no report, the
// cannot-tell reply. A bridge that answers such a take, or sends its line, as soon as its row is
// lost tells the client nothing of the take its echo proves a moment later.
func TestARowLostBeforeTheEchoOfATakeByRowWaitsForThatEcho(t *testing.T) {
	const (
		resultAlone = "script queued,started,init,model:hold,row,line:row-written,readmodel,assistant,completed,result:self:1"
		noEcho      = "script queued,started,init,model:hold,row,line:row-written,readmodel,assistant,completed,result:both:1"
	)
	for _, row := range []struct {
		name, script string
		barred       bool
		want         *takenReport
		takes        []string
	}{
		{name: "its row's sync fails before its echo", script: stalledScript,
			want: &takenReport{Reason: takenRowUnsaved}, takes: []string{JournalEvidenceRow, JournalEvidenceEcho}},
		{name: "the directory's sync failed before its row", script: stalledScript, barred: true,
			want: &takenReport{Reason: takenRowUnsaved}, takes: []string{JournalEvidenceRow, JournalEvidenceEcho}},
		{name: "its row's sync fails before a result naming it alone", script: resultAlone,
			want: &takenReport{Reason: takenRowUnsaved}, takes: []string{JournalEvidenceRow, JournalEvidenceResult}},
		{name: "its row's sync fails and its step ends with no echo", script: noEcho,
			takes: []string{JournalEvidenceRow}},
		{name: "the directory's sync failed and its step ends with no echo", script: noEcho, barred: true,
			takes: []string{JournalEvidenceRow}},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			provider := newStalledProvider(t, eventMessageStart)
			held := make(chan struct{})
			syncs := sync.OnceFunc(func() { close(held) })
			t.Cleanup(syncs)
			loss := &powerLoss{failDir: 1}
			r := seekRig(t, provider, clock, nil, func(cfg *Config) {
				cfg.syncTranscript = func(file *os.File) error {
					if row.barred {
						return loss.sync(file)
					}
					<-held
					return failFileSyncs(file)
				}
			})
			if row.barred {
				sendAnswered(t, r, "first", "f1111111-1111-4111-8111-111111111111", sendScript, true)
				r.stepEnds()
			}
			receipts := r.receiptsReading("receipts")
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, row.script))
			r.logged(notJSONLogged("row-written"))
			clock.raise(rereadDelay)
			takenByRowWithin(t, r, dispatchUUID, "the Send's take on its row, one read gap after its start")
			got := inbox.answer()
			if !row.barred {
				syncs()
				r.logged("the native transcript could not be synced at")
			}
			receipts.noAnswer()
			provider.release()
			r.stepEnds()
			var taken *takenReport
			switch {
			case got.ID == "send" && !got.OK && got.Code == codeTranscriptUnread:
				taken = got.Taken
			case got.ID == "send" && !got.OK && got.Code == codeTakeUnrecorded:
				taken = receipts.receiptsOf(codeTranscriptUnread, "send")["send"].Taken
			default:
				t.Fatalf("the Send got %+v, want %s, or %s and then its %s line; the bridge logged:\n%s", got, codeTranscriptUnread, codeTakeUnrecorded, codeTranscriptUnread, r.log)
			}
			if !reflect.DeepEqual(taken, row.want) {
				t.Fatalf("the Send's cannot-tell answer or line carries the report %+v, want %+v; the bridge logged:\n%s", taken, row.want, r.log)
			}
			var takes []string
			for _, take := range r.journalAll(JournalTake, dispatchUUID) {
				takes = append(takes, take.Evidence)
			}
			if !slices.Equal(takes, row.takes) {
				t.Fatalf("the journal holds the takes on %q, want %q", takes, row.takes)
			}
		})
	}
}

// A Send its row took while its step was open, whose row no sync can cover, is told what its echo
// proves where the bridge acts on that echo before the row's take record is durable: the echo,
// read while another batch was in flight, waits for a barrier of its own, the row's take record
// waits behind that barrier, and the echo is acted on once the barrier is durable. The Send's
// answer, or the transcript_unread line after its take_unrecorded answer, carries the report
// row_unsaved. A bridge that stops waiting for the echo once it acts on it, before the echo's take
// record is durable, answers the Send transcript_unread at the row's take record with no report,
// and owes it no line that could carry one.
func TestAnEchoActedOnBeforeTheTakeOfItsRowIsDurableStillReportsTheTake(t *testing.T) {
	b, _ := identityWriter(t)
	b.native = map[string]struct{}{dispatchUUID: {}}
	b.rows.lost = map[string]struct{}{dispatchUUID: {}}
	answer := make(chan InboxAnswer, 1)
	send := delivery{id: "send", uuid: dispatchUUID, message: "dispatch-send", receipts: true, answer: answer}
	b.handedOver(send)
	b.input, b.taking = nativeStep{uuid: dispatchUUID, seek: true}, []delivery{send}
	receipts := newReceiptsWatch("receipts")
	receipts.unsynced = true
	b.receiptConns = map[*receiptsWatch]struct{}{receipts: {}}
	b.acknowledged(receiptAck{ID: "earlier", UUID: otherUUID, Of: JournalAckSettled})
	b.readClaude(nativeTestLine(`{"type":"user","isReplay":true,"uuid":"` + dispatchUUID + `","message":{"content":[{"type":"text","text":"words"}]}}`))
	settleJournal(t, b)
	b.takeSought()
	settleJournal(t, b)
	if len(b.journalFlight) != 1 || len(b.journalFlight[0].records) != 1 || b.journalFlight[0].records[0].Evidence != JournalEvidenceRow {
		t.Fatalf("the batch in flight as the echo is acted on is %+v, want the take record of the Send's row alone", b.journalFlight)
	}
	echo := b.nextOutput()
	if echo == nil {
		t.Fatal("the echo is still held once its barrier is durable")
	}
	b.actOn(echo)
	for b.journalFlight != nil {
		settleJournal(t, b)
	}
	var got InboxAnswer
	select {
	case got = <-answer:
	default:
		t.Fatal("the Send has no answer once the journal is idle")
	}
	var taken *takenReport
	switch {
	case got.ID == "send" && !got.OK && got.Code == codeTranscriptUnread:
		taken = got.Taken
	case got.ID == "send" && !got.OK && got.Code == codeTakeUnrecorded:
		select {
		case line := <-receipts.lines:
			if line.Kind != codeTranscriptUnread || line.ID != "send" {
				t.Fatalf("the receipts connection got %+v, want the Send's %s line", line, codeTranscriptUnread)
			}
			taken = line.Taken
		default:
			t.Fatalf("the Send got %s, and no %s line follows once the journal is idle", codeTakeUnrecorded, codeTranscriptUnread)
		}
	default:
		t.Fatalf("the Send got %+v, want %s, or %s and then its %s line", got, codeTranscriptUnread, codeTakeUnrecorded, codeTranscriptUnread)
	}
	if !reflect.DeepEqual(taken, &takenReport{Reason: takenRowUnsaved}) {
		t.Fatalf("the Send's %s answer, or the line after it, carries the report %+v, want row_unsaved alone", got.Code, taken)
	}
}

// An echo that comes within the read gap after the frame's start takes it as before, though its
// row is in the transcript, and ends the reads for it: read gaps that pass while its step is still
// open start none.
func TestAnEchoWithinTheReadGapTakesTheFrameAndEndsTheReads(t *testing.T) {
	clock := &stopClock{}
	provider := newStalledProvider(t, answerEvents)
	provider.release()
	r := seekRig(t, provider, clock, nil, nil)
	agent := r.dialInbox()
	agent.writeLine(map[string]any{"id": "agent", "uuid": dispatchUUID, "content": "script queued,started,init,model,echo,line:echoed,gate:result,assistant,completed,result:self:1"})
	r.logged(notJSONLogged("echoed"))
	if got := agent.answer(); got != (InboxAnswer{ID: "agent", OK: true}) {
		t.Fatalf("the agent's message got %+v, want taken", got)
	}
	reads := transcriptReads(r)
	clock.raise(3 * rereadDelay)
	agent.noAnswer()
	if n := transcriptReads(r) - reads; n != 0 {
		t.Fatalf("the transcript was read %d times for a frame its echo took; the bridge logged:\n%s", n, r.log)
	}
	r.release("result")
	r.stepEnds()
	takenOnceOn(t, r, dispatchUUID, JournalEvidenceEcho)
}

// A Send its row took while its model answer stalled, whose echo comes while a stop of its turn is
// pending, keeps that take for the stopped turn's repair, as the echo of a frame no row took does:
// once the turn's result is read, the journal holds the recovery record of its row, naming the row
// that row follows. A sync covers the row before the stop, so the echo, which proves nothing a
// synced row does not, adds no take (provesRowTake); an echo that comes before the row's sync
// adds one (TestAnEchoOrResultAfterATakeByRowProvesTheTakeWhoseRowsSyncFails).
func TestASendItsRowTookKeepsItsStoppedTurnsRecordAtAnEchoDuringAStop(t *testing.T) {
	clock := &stopClock{}
	provider := newStalledProvider(t, eventMessageStart)
	r := seekRig(t, provider, clock, nil, nil)
	w := r.idleWatch()
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,model:hold,line:requested,gate:interrupt,waitinterrupt,echo:lost,line:echoed,result:self:1"))
	turn := w.turnState("watch", true)
	r.logged(notJSONLogged("requested"))
	appendRow(t, r, claudeUserRow(dispatchUUID, repairParent, writtenMessage(t, r, dispatchUUID)))
	clock.raise(rereadDelay)
	takenByRowWithin(t, r, dispatchUUID, "the Send's take on its row, one read gap after its start")
	r.takenOnceSynced(inbox, "send")
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.release("interrupt")
	r.logged(notJSONLogged("echoed"))
	if got, answered := stop.answerWithin(5 * time.Second); !answered || got.ID != "stop" || !got.OK {
		t.Fatalf("the stop got %+v (answered %t), want it answered once the turn ended", got, answered)
	}
	if !testwait.Holds(10*time.Second, 5*time.Millisecond, func() bool { return r.journalHolds(recoveryRowKind, dispatchUUID) != nil }) {
		t.Fatalf("the journal holds no recovery record of the Send whose echo came during the stop; the bridge logged:\n%s", r.log)
	}
	if record := r.journalHolds(recoveryRowKind, dispatchUUID); record.RowUUID != dispatchUUID || record.Row != repairParent || record.ID != "send" {
		t.Fatalf("the recovery record is %+v, want the row %s after %s", record, dispatchUUID, repairParent)
	}
	takenOnceOn(t, r, dispatchUUID, JournalEvidenceRow)
}
