package claudebridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The journal kinds of the recovery record, as its lines name them.
const (
	recoveryRowKind      JournalKind = "recovery_row"
	recoveryRepairedKind JournalKind = "recovery_repaired"
)

const (
	// repairParent is the row the frame's row followed, the transcript's last row as Claude Code
	// took the frame; repairLater is a row written after it.
	repairParent = "4b1d7a52-6c3e-4f80-9a1b-2c3d4e5f6a70"
	repairLater  = "4b1d7a52-6c3e-4f80-9a1b-2c3d4e5f6a71"
	repairWords  = "withdrawn by a stop of turn turn-1"
	interrupted  = `{"role":"user","content":[{"type":"text","text":"[Request interrupted by user]"}]}`
)

// repairInterrupt is the id of the interrupt row a repair writes after the frame's row of
// dispatchUUID: the name-based UUID of that row id.
var repairInterrupt = uuid.NewSHA1(uuid.MustParse("5f0c2b8e-3d61-4a9e-b7c4-1e8d9a2f6c30"), []byte(dispatchUUID)).String()

// claudeRow is a row of Claude Code's own: an answer of uuid after parent, "" for the first row.
func claudeRow(uuid, parent string) string {
	p := "null"
	if parent != "" {
		p = `"` + parent + `"`
	}
	return `{"parentUuid":` + p + `,"isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","gitBranch":"main","type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"an earlier answer"}]},"uuid":"` +
		uuid + `","timestamp":"2026-12-16T09:00:00.000Z"}` + "\n"
}

// claudeUserRow is the user row of uuid Claude Code writes as it takes a frame of message.
func claudeUserRow(uuid, parent string, message json.RawMessage) string {
	return `{"parentUuid":"` + parent + `","isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","gitBranch":"main","type":"user","message":` + string(message) + `,"uuid":"` + uuid + `","timestamp":"2026-12-16T09:00:01.000Z"}` + "\n"
}

// legionRow is a row of the stopped turn a repair writes, labelled as Legion's: row is "frame" or
// "interrupt".
func legionRow(uuid, parent, row string, message json.RawMessage) string {
	return `{"parentUuid":"` + parent + `","isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","gitBranch":"main","type":"user","message":` + string(message) + `,"uuid":"` + uuid +
		`","timestamp":"2026-12-16T09:00:01.000Z","legion":{"repair":"stopped_turn","row":"` + row + `"}}` + "\n"
}

// frameMessage is the message of the exact frame line holds.
func frameMessage(t *testing.T, line []byte) json.RawMessage {
	t.Helper()
	var frame struct {
		Message json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(line, &frame); err != nil {
		t.Fatal(err)
	}
	return frame.Message
}

// restoredTranscript is the session's main transcript file under config, where a restore leaves
// it and the fake writes its rows (fakeTranscript).
func restoredTranscript(config string) string {
	return filepath.Join(config, "projects", "project", sessionID+".jsonl")
}

// repairSeed is the journal an earlier bridge left after Claude Code took the frame of
// dispatchUUID, a person's Send or an agent's message, and a stop targeted it, and a crash killed
// both: its handover, its take, the stop's record of its turn, and the recovery record of its row,
// which followed repairParent, then after.
func repairSeed(t *testing.T, person bool, after ...JournalRecord) ([]JournalRecord, []byte) {
	t.Helper()
	target := JournalRecord{Kind: JournalStopTarget, ID: "send", UUID: dispatchUUID, Stop: "stop-1", Reason: repairWords}
	if person {
		target.DispatchMessageID = "dispatch-send"
	}
	records := append([]JournalRecord{
		{Kind: JournalTake, ID: "send", UUID: dispatchUUID, Evidence: JournalEvidenceEcho},
		target,
		{Kind: recoveryRowKind, ID: "send", UUID: dispatchUUID, RowUUID: dispatchUUID, Row: repairParent},
	}, after...)
	return earlierHandover(t, []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}}, records,
		func(h *JournalRecord) {
			if !person {
				h.DispatchMessageID = ""
			}
		})
}

// seedJournalFile writes records as the journal file of cfg's session, each line as a journal
// writes it, so a bridge that knows no record kind of them still opens it.
func seedJournalFile(t *testing.T, cfg Config, records []JournalRecord) {
	t.Helper()
	path, err := cfg.JournalPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Minute).UTC()
	var data []byte
	for i, record := range records {
		record.Seq, record.At = uint64(i+1), at.Add(time.Duration(i)*time.Millisecond)
		line, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		data = append(append(data, line...), '\n')
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// repairRig runs a resumed bridge from a journal file holding seed, prepare readying the
// configuration directory, the restored transcript among it, before Run starts.
func repairRig(t *testing.T, clock Clock, seed []JournalRecord, prepare func(config string)) *rig {
	t.Helper()
	files := &journalFiles{}
	r := startRigWith(t, readAhead, clock, func(cfg *Config) {
		cfg.journalFile = files.open
		if prepare != nil {
			prepare(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"))
		}
		seedJournalFile(t, *cfg, seed)
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	return r
}

// startedOn waits for Claude Code to start and answers the rows it started on, as the fake
// recorded them: "<uuid> <parentUuid> <label>" each.
func startedOn(r *rig) []string {
	r.t.Helper()
	r.waitFor("Claude Code to start", func() bool { return strings.Contains(r.recorded(), "\ninbox /") })
	var rows []string
	for _, line := range strings.Split(r.recorded(), "\n") {
		if row, ok := strings.CutPrefix(line, "transcript-at-start "); ok {
			rows = append(rows, row)
		}
	}
	return rows
}

// writtenRow is what a test reads of a transcript row.
type writtenRow struct {
	UUID       string          `json:"uuid"`
	ParentUUID string          `json:"parentUuid"`
	Type       string          `json:"type"`
	SessionID  string          `json:"sessionId"`
	Timestamp  string          `json:"timestamp"`
	Message    json.RawMessage `json:"message"`
	Legion     *repairLabelRow `json:"legion"`
}

type repairLabelRow struct {
	Repair string `json:"repair"`
	Row    string `json:"row"`
}

// rowsAt is each whole row of the transcript file path, in order.
func rowsAt(t *testing.T, path string) []writtenRow {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rows []writtenRow
	for _, line := range bytes.Split(data, []byte("\n")) {
		var row writtenRow
		if json.Unmarshal(line, &row) == nil && row.UUID != "" {
			rows = append(rows, row)
		}
	}
	return rows
}

// stoppedTurnRows fails t unless rows are the restored rows before them, then the frame's row of
// message after repairParent and the interrupt row after it, each labelled as Legion's, of the
// session, with a time.
func stoppedTurnRows(t *testing.T, rows []writtenRow, restored int, message json.RawMessage, log string) {
	t.Helper()
	if len(rows) != restored+2 {
		t.Fatalf("the transcript holds %d rows, want the %d restored ones and the stopped turn: %+v; the bridge logged:\n%s", len(rows), restored, rows, log)
	}
	frame, stop := rows[restored], rows[restored+1]
	switch {
	case frame.UUID != dispatchUUID || frame.ParentUUID != repairParent || frame.Type != "user" || frame.Legion == nil || *frame.Legion != (repairLabelRow{"stopped_turn", "frame"}):
		t.Fatalf("the frame's row is %+v, want the user row %s after %s labelled as Legion's", frame, dispatchUUID, repairParent)
	case !jsonEqual(t, frame.Message, message):
		t.Fatalf("the frame's row holds %s, want the exact message its handover holds, %s", frame.Message, message)
	case stop.UUID != repairInterrupt || stop.ParentUUID != dispatchUUID || stop.Type != "user" || stop.Legion == nil || *stop.Legion != (repairLabelRow{"stopped_turn", "interrupt"}):
		t.Fatalf("the interrupt row is %+v, want the user row %s after the frame's row labelled as Legion's", stop, repairInterrupt)
	case !jsonEqual(t, stop.Message, json.RawMessage(interrupted)):
		t.Fatalf("the interrupt row holds %s, want %s", stop.Message, interrupted)
	case frame.SessionID != sessionID || stop.SessionID != sessionID || frame.Timestamp == "" || stop.Timestamp == "":
		t.Fatalf("a row of the stopped turn names no session or no time: %+v %+v", frame, stop)
	}
}

func jsonEqual(t *testing.T, a, b json.RawMessage) bool {
	t.Helper()
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	ax, _ := json.Marshal(x)
	by, _ := json.Marshal(y)
	return bytes.Equal(ax, by)
}

// The rows the fake records of the stopped turn, as startedOn gives them.
var (
	startedOnParent    = repairParent + " - -"
	startedOnFrame     = dispatchUUID + " " + repairParent + " frame"
	startedOnInterrupt = repairInterrupt + " " + dispatchUUID + " interrupt"
)

// A stopped take, repaired at the next start: Claude Code took a frame
// and a stop targeted it, a crash lost its rows with no model response, output or failed write of
// its turn after its handover, and the journal's recovery record names the row its row followed.
// Before Claude Code starts, the start writes the frame's row, its exact message after that row,
// and the interrupt row a stop leaves after it, each labelled as Legion's, so Claude Code starts on
// the turn stopped; the journal holds the repair once a read of the file holds both rows; and the
// restart takes the frame on its row and hands nothing over again. A person's Send is answered
// taken once a sync covers that row. An agent's message alike, where the head handed it over
// again.
func TestAStartWritesTheStoppedTurnOfATakenFrameWhoseRowsWereLost(t *testing.T) {
	for _, person := range []bool{true, false} {
		t.Run(map[bool]string{true: "a person's Send", false: "an agent's message"}[person], func(t *testing.T) {
			seed, line := repairSeed(t, person)
			r := repairRig(t, nil, seed, func(config string) {
				writeRestored(t, restoredTranscript(config), claudeRow(repairParent, ""))
			})
			if got, want := startedOn(r), []string{startedOnParent, startedOnFrame, startedOnInterrupt}; !slices.Equal(got, want) {
				t.Fatalf("Claude Code started on rows %q, want %q: the turn stopped; the bridge logged:\n%s", got, want, r.log)
			}
			stoppedTurnRows(t, rowsAt(t, rigTranscript(r)), 1, frameMessage(t, line), r.log.String())
			logged := r.log.String()
			if wrote, started := strings.Index(logged, "the start writes the stopped turn of attempt "+dispatchUUID), strings.Index(logged, " (pid "); wrote < 0 || started < wrote {
				t.Fatalf("the repair was not logged before Claude Code started:\n%s", logged)
			}
			if record := r.journalHolds(recoveryRepairedKind, dispatchUUID); record == nil || !slices.Equal(record.Rows, []string{dispatchUUID, repairInterrupt}) || record.Size == 0 {
				t.Fatalf("the journal holds no record of the repair naming both rows before Claude Code started: %+v", record)
			}
			r.logged("the restart takes attempt " + dispatchUUID + ": the journal holds a take of it, and the restored transcript holds the stopped turn the start wrote of it")
			if person {
				inbox := r.dialInbox()
				inbox.writeLine(marked("send", dispatchUUID, sendScript))
				r.takenOnceSynced(inbox, "send")
			}
			r.quiet()
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("the frame was handed over %d times; the bridge logged:\n%s", n, r.log)
			}
			if record := r.journalHolds(JournalDecided, dispatchUUID); record == nil || record.Outcome != JournalOutcomeTaken {
				t.Fatalf("the restart recorded no taken decision: %+v", record)
			}
			if strings.Contains(r.log.String(), "with its turn incomplete") {
				t.Fatalf("the restart took the repaired turn as incomplete:\n%s", r.log)
			}
		})
	}
}

// A crash during the repair leaves the next start to finish it, writing each row once: after the
// frame's row, the interrupt row alone; after a fragment of the frame's row with no newline, the
// whole stopped turn on lines of their own; after both rows, the repair's record alone. A repair
// the journal holds is written no more.
func TestARepairACrashCutShortIsFinishedAtTheNextStartWritingEachRowOnce(t *testing.T) {
	_, line := repairSeed(t, true)
	message := frameMessage(t, line)
	frame := legionRow(dispatchUUID, repairParent, "frame", message)
	stopped := legionRow(repairInterrupt, dispatchUUID, "interrupt", json.RawMessage(interrupted))
	for _, row := range []struct {
		name     string
		restored string
		recorded bool
		same     bool
	}{
		{name: "after its frame's row", restored: frame},
		{name: "within its frame's row", restored: frame[:len(frame)/2]},
		{name: "after both of its rows", restored: frame + stopped, same: true},
		{name: "after its record", restored: frame + stopped, recorded: true, same: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var after []JournalRecord
			if row.recorded {
				after = append(after, JournalRecord{Kind: recoveryRepairedKind, ID: "send", UUID: dispatchUUID, Rows: []string{dispatchUUID, repairInterrupt}, Size: 1})
			}
			seed, _ := repairSeed(t, true, after...)
			restored := claudeRow(repairParent, "") + row.restored
			r := repairRig(t, nil, seed, func(config string) {
				writeRestored(t, restoredTranscript(config), restored)
			})
			if got, want := startedOn(r), []string{startedOnParent, startedOnFrame, startedOnInterrupt}; !slices.Equal(got, want) {
				t.Fatalf("Claude Code started on rows %q, want %q; the bridge logged:\n%s", got, want, r.log)
			}
			stoppedTurnRows(t, rowsAt(t, rigTranscript(r)), 1, message, r.log.String())
			data, err := os.ReadFile(rigTranscript(r))
			if err != nil {
				t.Fatal(err)
			}
			if row.same && string(data) != restored {
				t.Fatalf("the start wrote again rows the transcript held:\n%s", data)
			}
			if records := r.journalAll(recoveryRepairedKind, dispatchUUID); len(records) != 1 {
				t.Fatalf("the journal holds %d records of the repair, want one: %+v", len(records), records)
			}
			if wrote := strings.Contains(r.log.String(), "the start writes the stopped turn"); wrote == row.same {
				t.Fatalf("the start wrote rows %t, want %t:\n%s", wrote, !row.same, r.log)
			}
			r.quiet()
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("the frame was handed over %d times", n)
			}
		})
	}
}

// The start writes no stopped turn where nothing proves where its rows go or that they are lost:
// a row after the one its row followed, which the stopped turn would hide from a resume; no row it
// followed; a row of its turn that survives; or a subagent row written since its handover. Nor
// where the frame is no stopped take: a model response of its capture after its handover, or
// output of its turn. Each frame is taken with its turn incomplete, and none is handed over again,
// an agent's message whose rows' parent the journal does not hold among them.
func TestAStartWritesNoStoppedTurnWithoutItsEvidence(t *testing.T) {
	_, line := repairSeed(t, true)
	native := claudeUserRow(dispatchUUID, repairParent, frameMessage(t, line))
	parent := claudeRow(repairParent, "")
	for _, row := range []struct {
		name      string
		agent     bool
		bare      bool
		after     []JournalRecord
		restored  string
		sidechain bool
		why       string
	}{
		{name: "a row after the one its row followed", restored: parent + claudeRow(repairLater, repairParent),
			why: "the last row of"},
		{name: "no row it followed", restored: claudeRow(repairLater, ""), why: "no transcript file holds row " + repairParent},
		{name: "its row survives", restored: parent + native, why: "a row of its turn survives"},
		{name: "a subagent row since its handover", restored: parent, sidechain: true, why: "a sidechain file of the session holds a row written at or after its handover"},
		{name: "a model response of its capture after its handover", restored: parent,
			after: []JournalRecord{{Kind: JournalResponse, CaptureID: "capture", Request: 1, Bytes: 2, Data: []byte("{}")}}},
		{name: "output of its turn", restored: parent,
			after: []JournalRecord{{Kind: JournalOutput, Handovers: []JournalAttempt{{ID: "send", UUID: dispatchUUID}}, MessageID: "assistant-one"}}},
		{name: "an agent's message with no recovery record", agent: true, bare: true, restored: parent},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, _ := repairSeed(t, !row.agent, row.after...)
			if row.bare {
				seed = slices.DeleteFunc(seed, func(r JournalRecord) bool { return r.Kind == recoveryRowKind })
			}
			r := repairRig(t, nil, seed, func(config string) {
				writeRestored(t, restoredTranscript(config), row.restored)
				if row.sidechain {
					writeRestored(t, sidechainFile(config), sidechainRows(time.Now().Add(time.Minute)))
				}
			})
			for _, got := range startedOn(r) {
				if strings.HasSuffix(got, " frame") || strings.HasSuffix(got, " interrupt") {
					t.Fatalf("Claude Code started on a row of a repair, %q; the bridge logged:\n%s", got, r.log)
				}
			}
			if row.why != "" && !strings.Contains(r.log.String(), "the start writes no stopped turn of attempt "+dispatchUUID+": "+row.why) {
				t.Fatalf("the start did not say it writes no stopped turn because %s:\n%s", row.why, r.log)
			}
			if row.why == "" && strings.Contains(r.log.String(), "stopped turn") {
				t.Fatalf("the start judged a repair of a frame that is no stopped take:\n%s", r.log)
			}
			r.logged("with its turn incomplete")
			r.quiet()
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("the frame was handed over %d times; the bridge logged:\n%s", n, r.log)
			}
			if data, err := os.ReadFile(rigTranscript(r)); err != nil || string(data) != row.restored {
				t.Fatalf("the transcript changed: %q (%v), want %q", data, err, row.restored)
			}
			if record := r.journalHolds(recoveryRepairedKind, dispatchUUID); record != nil {
				t.Fatalf("the journal holds a repair: %+v", record)
			}
		})
	}
}

// No repair writes under a live Claude Code: while the Claude Code the frame was handed to still
// runs, the start writes no stopped turn and says why. Once it ends, the restart decides the frame,
// taken with its turn incomplete and not handed over again, and still writes nothing while this
// start's own Claude Code runs.
func TestAStartWritesNoStoppedTurnWhileTheClaudeCodeThatTookItLives(t *testing.T) {
	old := exec.Command("sleep", "300")
	if err := old.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = old.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = old.Process.Kill()
		<-exited
	})
	live, err := (Config{}).processStart(old.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	seed, _ := repairSeed(t, true)
	for i := range seed {
		if seed[i].Kind == JournalHandover {
			seed[i].ClaudePID, seed[i].ClaudeStart = old.Process.Pid, live
		}
	}
	clock := &stopClock{}
	restored := claudeRow(repairParent, "")
	r := repairRig(t, clock, seed, func(config string) {
		writeRestored(t, restoredTranscript(config), restored)
	})
	if got := startedOn(r); !slices.Equal(got, []string{startedOnParent}) {
		t.Fatalf("Claude Code started on rows %q, want the restored row alone", got)
	}
	if !strings.Contains(r.log.String(), "the start writes no stopped turn: Claude Code ") || !strings.Contains(r.log.String(), "still runs, and no repair writes under a live Claude Code") {
		t.Fatalf("the start did not say it writes no stopped turn while the Claude Code that took the frame runs:\n%s", r.log)
	}
	if err := old.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-exited
	clock.raise(rereadDelay)
	r.logged("the restart takes attempt " + dispatchUUID + ", with its turn incomplete")
	r.quiet()
	if data, err := os.ReadFile(rigTranscript(r)); err != nil || string(data) != restored {
		t.Fatalf("the transcript changed while Claude Code runs: %q (%v)", data, err)
	}
	if n := r.writes(dispatchUUID); n != 0 {
		t.Fatalf("the frame was handed over %d times", n)
	}
}

// The record's write at the take, and the repair from it: Claude Code takes a person's Send while
// a stop of its turn is pending, so the bridge records the parent its transcript row names. A crash
// loses the turn's rows, and the next start writes the stopped turn after that parent before
// Claude Code starts; the start after that writes nothing again.
func TestAFrameTakenDuringAStopIsRepairedFromTheRecordOfItsTake(t *testing.T) {
	restored := claudeRow(repairParent, "")
	r := restartRig(t, &journalFiles{}, nil, readAhead, nil, func(config string) {
		writeRestored(t, restoredTranscript(config), restored)
	}, "-p", "--resume", sessionID)
	w := r.idleWatch()
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "stoppable interrupt-at-init.jsonl"))
	turn := w.turnState("watch", true)
	r.expect("agent_start", nil)
	// The model frame proves that the bridge has processed the step's init.
	for r.nextRaw()["type"] != "legion_set_model" {
	}
	var line []byte
	for _, recorded := range strings.Split(r.recorded(), "\n") {
		if body, ok := strings.CutPrefix(recorded, "in "); ok && strings.Contains(body, `"uuid":"`+dispatchUUID+`"`) {
			line = []byte(body)
		}
	}
	// Claude Code writes the turn's user row as the turn starts, after the conversation's last row.
	file, err := os.OpenFile(rigTranscript(r), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(claudeUserRow(dispatchUUID, repairParent, frameMessage(t, line))); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.release("stop-result")
	stop.stopAnswer("stop", "stopped")
	if got := inbox.answer(); got.ID != "send" || !got.OK && got.Code != codeTakeUnrecorded {
		t.Fatalf("the Send was answered %+v, want taken", got)
	}
	if !testwait.Holds(10*time.Second, 5*time.Millisecond, func() bool { return r.journalHolds(recoveryRowKind, dispatchUUID) != nil }) {
		t.Fatalf("the journal holds no recovery record of the Send taken during the stop; the bridge logged:\n%s", r.log)
	}
	if record := r.journalHolds(recoveryRowKind, dispatchUUID); record.RowUUID != dispatchUUID || record.Row != repairParent || record.ID != "send" {
		t.Fatalf("the recovery record is %+v, want the row %s after %s", record, dispatchUUID, repairParent)
	}

	// The crash loses the Send's rows: the restore holds the row its row followed, and no later one.
	second := r.restartedWith(func(config string) {
		writeRestored(t, restoredTranscript(config), restored)
	})
	if got, want := startedOn(second), []string{startedOnParent, startedOnFrame, startedOnInterrupt}; !slices.Equal(got, want) {
		t.Fatalf("Claude Code started on rows %q, want %q; the bridge logged:\n%s", got, want, second.log)
	}
	stoppedTurnRows(t, rowsAt(t, rigTranscript(second)), 1, frameMessage(t, line), second.log.String())
	second.quiet()
	if n := second.writes(dispatchUUID); n != 0 {
		t.Fatalf("the restart handed the stopped Send over %d times", n)
	}
	repaired, err := os.ReadFile(rigTranscript(second))
	if err != nil {
		t.Fatal(err)
	}
	third := second.restartedWith(func(config string) {
		writeRestored(t, restoredTranscript(config), string(repaired))
	})
	startedOn(third)
	if strings.Contains(third.log.String(), "the start writes the stopped turn") {
		t.Fatalf("the start after the repair wrote the stopped turn again:\n%s", third.log)
	}
	if data, err := os.ReadFile(rigTranscript(third)); err != nil || !bytes.HasPrefix(data, repaired) || bytes.Count(data, []byte(`"uuid":"`+repairInterrupt+`"`)) != 1 {
		t.Fatalf("the transcript after a later start is %q (%v), want the repaired one with one interrupt row", data, err)
	}
}

// The recovery record stays through every rewrite of the journal until a read finds, and a sync
// covers, the frame's row, the one a repair wrote among them, and the repair's record with it.
func TestTheRecoveryRecordStaysThroughARewriteUntilItsRowIsSynced(t *testing.T) {
	t.Parallel()
	j, err := OpenJournal(context.Background(), JournalOptions{Path: filepath.Join(t.TempDir(), "journal.jsonl")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	frame := journalFrame("stopped")
	a := JournalAttempt{ID: frame.ID, UUID: frame.UUID}
	if err := j.Append(frame,
		JournalRecord{Kind: JournalTake, ID: a.ID, UUID: a.UUID, Evidence: JournalEvidenceEcho},
		JournalRecord{Kind: JournalStopTarget, ID: a.ID, UUID: a.UUID, Stop: "stop-1", Reason: repairWords},
		JournalRecord{Kind: recoveryRowKind, ID: a.ID, UUID: a.UUID, RowUUID: a.UUID, Row: repairParent},
		JournalRecord{Kind: recoveryRepairedKind, ID: a.ID, UUID: a.UUID, Rows: []string{a.UUID, "interrupt"}, Size: 10},
	); err != nil {
		t.Fatal(err)
	}
	kinds := func() []JournalKind {
		var kinds []JournalKind
		for _, r := range j.Records() {
			kinds = append(kinds, r.Kind)
		}
		return kinds
	}
	if err := j.Rewrite(func(JournalAttempt) (bool, error) { return false, nil }); err != nil {
		t.Fatal(err)
	}
	if got := kinds(); !slices.Contains(got, recoveryRowKind) || !slices.Contains(got, recoveryRepairedKind) {
		t.Fatalf("a rewrite before the frame's row is synced kept %v, want its recovery record and repair", got)
	}
	if err := j.Rewrite(func(b JournalAttempt) (bool, error) { return b == a, nil }); err != nil {
		t.Fatal(err)
	}
	if got := kinds(); slices.Contains(got, recoveryRowKind) || slices.Contains(got, recoveryRepairedKind) {
		t.Fatalf("a rewrite once the frame's row is synced kept %v", got)
	}
}

// A recovery record names the frame's row and the parent it followed, and a repair's record both
// rows it wrote; the journal refuses either without them.
func TestTheJournalRefusesARecoveryRecordWithoutItsRows(t *testing.T) {
	t.Parallel()
	j, err := OpenJournal(context.Background(), JournalOptions{Path: filepath.Join(t.TempDir(), "journal.jsonl")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	for _, record := range []JournalRecord{
		{Kind: recoveryRowKind, ID: "id", UUID: "uuid", Row: repairParent},
		{Kind: recoveryRowKind, ID: "id", UUID: "uuid", RowUUID: "uuid"},
		{Kind: recoveryRepairedKind, ID: "id", UUID: "uuid", Rows: []string{"uuid"}},
	} {
		if err := j.Append(record); !errors.Is(err, ErrJournalNotWritten) || !strings.Contains(err.Error(), "needs") {
			t.Fatalf("Append(%+v) = %v, want a refusal that names what it needs", record, err)
		}
	}
	for _, record := range []JournalRecord{
		{Kind: recoveryRowKind, ID: "id", UUID: "uuid", RowUUID: "uuid", Row: repairParent},
		{Kind: recoveryRepairedKind, ID: "id", UUID: "uuid", Rows: []string{"uuid", "interrupt"}},
	} {
		if err := j.Append(record); err != nil {
			t.Fatalf("Append(%+v) = %v", record, err)
		}
	}
}

// errStoreDown is what a journal store that went down answers.
var errStoreDown = errors.New("the store went down")

// repairRecordStore is a journal store that goes down at the first batch holding a repair's own
// record (repair_done or recovery_repaired) and answers that batch and every later one as answer
// says: "stored" keeps each and answers an error, as a commit whose answer is lost; "unstored"
// keeps none and answers an error; "none" never answers, as a store the bridge is killed while it
// waits on, until release.
type repairRecordStore struct {
	journalStore
	answer  string
	mu      sync.Mutex
	down    bool
	entered chan struct{}
	release chan struct{}
}

func (s *repairRecordStore) Append(ctx context.Context, batch []byte) error {
	s.mu.Lock()
	first := !s.down && (bytes.Contains(batch, []byte(`"kind":"`+repairDoneKind+`"`)) || bytes.Contains(batch, []byte(`"kind":"`+recoveryRepairedKind+`"`)))
	s.down = s.down || first
	down := s.down
	s.mu.Unlock()
	switch {
	case !down:
		return s.journalStore.Append(ctx, batch)
	case s.answer == "stored":
		if err := s.journalStore.Append(ctx, batch); err != nil {
			return err
		}
	case s.answer == "none":
		if first {
			close(s.entered)
		}
		<-s.release
	}
	return errStoreDown
}

// storeHolding is a journal store that holds data, the lines of a store's Load.
func storeHolding(t *testing.T, data []byte) *journalStore {
	t.Helper()
	lines, _, err := journalStoreLines(data)
	if err != nil {
		t.Fatal(err)
	}
	return &journalStore{held: lines}
}

// unansweredRig runs a resumed bridge, prepare readying its configuration directory before Run
// starts and answering the journal's store.
func unansweredRig(t *testing.T, prepare func(cfg Config, config string) JournalSink) *rig {
	t.Helper()
	files := &journalFiles{}
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile = files.open
		cfg.JournalSink = prepare(*cfg, envValue(cfg.Env, "CLAUDE_CONFIG_DIR"))
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	return r
}

// unansweredBound bounds each wait of a case of the unanswered repair, as within does, far past the
// milliseconds the bridge takes, so a case fails on its own claim and the next is judged on its own.
const unansweredBound = 5 * time.Second

// startedWithin is startedOn, waiting up to unansweredBound for Claude Code to start.
func startedWithin(t *testing.T, r *rig) []string {
	t.Helper()
	within(t, r, "Claude Code to start", func() bool { return strings.Contains(r.recorded(), "\ninbox /") })
	return startedOn(r)
}

// endWithin ends r's bridge, waiting up to unansweredBound for it.
func endWithin(t *testing.T, r *rig) {
	t.Helper()
	r.stopped()
	select {
	case code := <-r.done:
		r.done <- code
	case <-time.After(unansweredBound):
		t.Errorf("the bridge did not end within %s; it logged:\n%s", unansweredBound, r.log)
	}
}

func kindCount(records []JournalRecord, kind JournalKind) int {
	n := 0
	for _, r := range records {
		if r.Kind == kind {
			n++
		}
	}
	return n
}

// A start's repair writes its rows, and the store leaves the repair's own record unanswered: it
// answers an error, having kept the record or not (ErrJournalUnconfirmed: the record is in the
// file), or it never answers and the bridge is killed waiting. The store stays down for the rest of
// that start, so the record is confirmed nowhere but the file. The record the repair writes from,
// the lost rows Claude Code showed or the stopped turn's recovery record, stays in the store. The
// next start repeats the repair from what survives: in a fresh workspace, the store's journal with
// the transcript the repair left, which the launcher's save held, or with the transcript from before
// the repair, which a save before it held; or in the same workspace. Claude Code starts on each row
// of the repaired turn once, the start writes the rows again only where the transcript lacks them,
// the store then holds the repair's record, and the restart takes the Send on its row and hands
// nothing over again.
func TestARepairWhoseRecordTheStoreLeavesUnansweredIsRepeatedAtTheNextStartWritingEachRowOnce(t *testing.T) {
	_, line := repairSeed(t, true)
	restored := claudeRow(repairParent, "")
	repairs := []struct {
		name           string
		seed           func(*testing.T, Config)
		kind, recovery JournalKind
		recoveries     int
		wrote          string
		started        []string
		repaired       func(t *testing.T, path, log string)
	}{
		{
			name: "the lost rows of a failed write",
			seed: func(t *testing.T, cfg Config) { seedJournalLines(t, cfg, observedSeed(t)) },
			kind: repairDoneKind, recovery: observedRowKind, recoveries: 4, wrote: "lost rows into",
			started: append([]string{repairParent + " - -"}, startedOnTurn...),
			repaired: func(t *testing.T, path, log string) {
				rows := lostRowsAt(t, path)
				repairedTurn(t, rows, 1, log)
				if len(rows) != 5 {
					t.Fatalf("the transcript holds %d rows, want the restored one and each row of the turn once: %+v; the bridge logged:\n%s", len(rows), rows, log)
				}
			},
		},
		{
			name: "a stopped turn",
			seed: func(t *testing.T, cfg Config) {
				seed, _ := repairSeed(t, true)
				seedJournalFile(t, cfg, seed)
			},
			kind: recoveryRepairedKind, recovery: recoveryRowKind, recoveries: 1, wrote: "the start writes the stopped turn",
			started: []string{startedOnParent, startedOnFrame, startedOnInterrupt},
			repaired: func(t *testing.T, path, log string) {
				stoppedTurnRows(t, rowsAt(t, path), 1, frameMessage(t, line), log)
			},
		},
	}
	answers := []struct{ name, answer string }{
		{"an error after the store kept it", "stored"},
		{"an error, the store keeping nothing", "unstored"},
		{"no answer before a kill", "none"},
	}
	nexts := []struct {
		name         string
		file, before bool
	}{
		{name: "a fresh workspace with the transcript the repair left"},
		{name: "a fresh workspace with the transcript from before the repair", before: true},
		{name: "the same workspace", file: true},
	}
	for _, repair := range repairs {
		for _, answer := range answers {
			for _, next := range nexts {
				t.Run(repair.name+"/"+answer.name+"/"+next.name, func(t *testing.T) {
					sink := &repairRecordStore{answer: answer.answer, entered: make(chan struct{}), release: make(chan struct{})}
					release := sync.OnceFunc(func() { close(sink.release) })
					first := unansweredRig(t, func(cfg Config, config string) JournalSink {
						writeRestored(t, restoredTranscript(config), restored)
						repair.seed(t, cfg)
						return sink
					})
					t.Cleanup(func() {
						release()
						endWithin(t, first)
					})
					if answer.answer == "none" {
						testwait.ReceiveWithin(t, unansweredBound, "the store's hold of the repair's record",
							"the start appends the repair's record once a read holds its rows", sink.entered)
					} else {
						within(t, first, "the start's word that the repair's record is not durable", func() bool {
							return strings.Contains(first.log.String(), "is not durable, so the next start records it")
						})
						startedWithin(t, first)
					}
					journal, err := os.ReadFile(claudelaunch.JournalPath(filepath.Dir(first.record), sessionID))
					if err != nil {
						t.Fatal(err)
					}
					transcript, err := os.ReadFile(rigTranscript(first))
					if err != nil {
						t.Fatal(err)
					}
					stored, err := sink.Load(context.Background())
					if err != nil {
						t.Fatal(err)
					}
					repair.repaired(t, rigTranscript(first), first.log.String())
					if n := kindCount(first.journal(), repair.kind); n != 1 {
						t.Fatalf("the journal's file holds %d records of the repair, want the one the store left unanswered", n)
					}
					held := sink.stored(t)
					if got, want := kindCount(held, repair.kind), map[bool]int{true: 1}[answer.answer == "stored"]; got != want {
						t.Fatalf("the store holds %d records of the repair, want %d", got, want)
					}
					if n := kindCount(held, repair.recovery); n != repair.recoveries {
						t.Fatalf("the store holds %d records the repair writes from, want all %d while the repair is not durable", n, repair.recoveries)
					}
					if answer.answer != "none" {
						endWithin(t, first)
					}

					seedJournal, seedTranscript := stored, string(transcript)
					if next.file {
						seedJournal = journal
					}
					if next.before {
						seedTranscript = restored
					}
					// Each rig has a configuration directory of its own, and a start in production
					// resumes at the path its workspace had, which the repair's records name: the
					// next start's records are moved to its directory as its workspace is.
					var store *journalStore
					second := unansweredRig(t, func(cfg Config, config string) JournalSink {
						moved := func(data []byte) []byte {
							return bytes.ReplaceAll(data, []byte(filepath.Dir(first.record)), []byte(config))
						}
						path := claudelaunch.JournalPath(config, sessionID)
						if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(path, moved(seedJournal), 0o600); err != nil {
							t.Fatal(err)
						}
						writeRestored(t, restoredTranscript(config), seedTranscript)
						store = storeHolding(t, moved(stored))
						return store
					})
					if got := startedWithin(t, second); !slices.Equal(got, repair.started) {
						t.Fatalf("Claude Code started on rows %q, want %q; the bridge logged:\n%s", got, repair.started, second.log)
					}
					repair.repaired(t, rigTranscript(second), second.log.String())
					if wrote := strings.Contains(second.log.String(), repair.wrote); wrote != next.before {
						t.Fatalf("the next start wrote rows %t, want %t: the transcript it started from held them %t; the bridge logged:\n%s", wrote, next.before, !next.before, second.log)
					}
					within(t, second, "the restart's take of the Send", func() bool {
						return strings.Contains(second.log.String(), "the restart takes attempt "+dispatchUUID)
					})
					within(t, second, "the store to hold the repair's record", func() bool { return kindCount(store.stored(t), repair.kind) > 0 })
					if owing, _ := openRepairs(journalEntriesOf(store.stored(t))); len(owing) != 0 {
						t.Fatalf("the store holds a repair still owed for rows %v", owing)
					}
					second.quiet()
					if n := second.writes(dispatchUUID); n != 0 {
						t.Fatalf("the Send was handed over %d times; the bridge logged:\n%s", n, second.log)
					}
				})
			}
		}
	}
}
