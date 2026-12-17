package claudebridge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The journal kinds of the observed rows and their repair, as their lines name them.
const (
	observedRowKind JournalKind = "observed_row"
	repairOwedKind  JournalKind = "repair_owed"
	repairDoneKind  JournalKind = "repair_done"
)

// The rows of observed-rows-turn.jsonl, a turn written by hand in the shape of Claude Code
// 2.1.310's lines: the Send's echo, an answer that calls a tool, the tool's result, and an answer
// that names no message id.
const (
	observedCall   = "a1000000-0000-4000-8000-000000000001"
	observedResult = "b1000000-0000-4000-8000-000000000001"
	observedAnswer = "a2000000-0000-4000-8000-000000000002"
	observedLater  = "c1000000-0000-4000-8000-000000000001"
)

// observedDisplay is the display identity a repair gives observedAnswer, which names no message id.
var observedDisplay = uuid.NewSHA1(uuid.MustParse("c41b7f59-02de-4e83-9a6c-5d2e8f3b1a47"), []byte(observedAnswer)).String()

// observedLines is the stdout lines of the turn of the Send of dispatchUUID, as Claude Code wrote
// them and the bridge recorded them: the echo, the call, its result and the answer.
func observedLines(t *testing.T) (echo, call, result, answer []byte) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(packageTestdata, "observed-rows-turn.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	var frame map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &frame); err != nil {
		t.Fatal(err)
	}
	frame["uuid"] = dispatchUUID
	echo, err = json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	return echo, []byte(lines[2]), []byte(lines[3]), []byte(lines[4])
}

// rawRecord is a record of the journal as its line holds it, for a record whose kind or field
// an older build of the journal does not know.
type rawRecord map[string]any

// observedSeed is the journal an earlier bridge left after Claude Code showed the Send's turn on
// its stdout and a result ended it: the Send's handover and take, an observed_row record of each
// row, each after the row Claude Code showed before it, the echo after repairParent, and the
// record of the turn's result.
func observedSeed(t *testing.T) []rawRecord {
	t.Helper()
	echo, call, result, answer := observedLines(t)
	line, err := userLine(sendScript, nil, dispatchUUID)
	if err != nil {
		t.Fatal(err)
	}
	turn := []JournalAttempt{{ID: "send", UUID: dispatchUUID}}
	observed := func(uuid, row, reason string, data []byte) rawRecord {
		return rawRecord{"kind": observedRowKind, "handovers": turn, "row_uuid": uuid, "row": row, "line": data, "shown": reason}
	}
	return []rawRecord{
		{"kind": JournalCaptureStart, "capture_id": "capture", "claude_version": fakeClaudeVersion},
		{"kind": JournalHandover, "id": "send", "uuid": dispatchUUID, "message": "dispatch-send", "line": line, "receipt_required": true, "capture_id": "capture"},
		{"kind": JournalTake, "id": "send", "uuid": dispatchUUID, "evidence": JournalEvidenceEcho},
		observed(dispatchUUID, repairParent, "echo", echo),
		observed(observedCall, dispatchUUID, "assistant", call),
		observed(observedResult, observedCall, "tool_result", result),
		observed(observedAnswer, observedResult, "assistant", answer),
		{"kind": JournalSealed, "handovers": turn},
	}
}

// seedJournalLines writes lines as the journal file of cfg's session, each with its seq and time.
func seedJournalLines(t *testing.T, cfg Config, lines []rawRecord) {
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
	for i, line := range lines {
		record := rawRecord{"seq": i + 1, "at": at.Add(time.Duration(i) * time.Millisecond)}
		for k, v := range line {
			record[k] = v
		}
		raw, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		data = append(append(data, raw...), '\n')
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// lostRig runs a resumed bridge from a journal file holding lines, prepare readying the
// configuration directory before Run starts.
func lostRig(t *testing.T, clock Clock, lines []rawRecord, prepare func(config string)) *rig {
	t.Helper()
	files := &journalFiles{}
	r := startRigWith(t, readAhead, clock, func(cfg *Config) {
		cfg.journalFile = files.open
		if prepare != nil {
			prepare(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"))
		}
		seedJournalLines(t, *cfg, lines)
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	return r
}

// lostRow is what a test reads of a row a repair wrote.
type lostRow struct {
	UUID                    string          `json:"uuid"`
	ParentUUID              string          `json:"parentUuid"`
	Type                    string          `json:"type"`
	SessionID               string          `json:"sessionId"`
	Timestamp               string          `json:"timestamp"`
	Message                 json.RawMessage `json:"message"`
	ToolUseResult           json.RawMessage `json:"toolUseResult"`
	ToolDenialKind          string          `json:"toolDenialKind"`
	SourceToolAssistantUUID string          `json:"sourceToolAssistantUUID"`
	Legion                  *struct {
		Repair    string `json:"repair"`
		Row       string `json:"row"`
		Parent    string `json:"parent"`
		DisplayID string `json:"display_id"`
	} `json:"legion"`
}

func lostRowsAt(t *testing.T, path string) []lostRow {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rows []lostRow
	for _, line := range strings.Split(string(data), "\n") {
		var row lostRow
		if json.Unmarshal([]byte(line), &row) == nil && row.UUID != "" {
			rows = append(rows, row)
		}
	}
	return rows
}

// repairedTurn fails t unless rows, after the restored ones, are the Send's turn written back:
// each row of the uuid its line carried and its exact message, labelled as Legion's, the echo after
// repairParent, the call after the echo, its result after the call by the call it answers, and the
// answer after the result with a display identity in place of a message id.
func repairedTurn(t *testing.T, rows []lostRow, restored int, log string) {
	t.Helper()
	echo, call, result, answer := observedLines(t)
	want := []struct {
		uuid, parent, row, source, kind string
		line                            []byte
	}{
		{dispatchUUID, repairParent, "echo", "observed", "user", echo},
		{observedCall, dispatchUUID, "assistant", "observed", "assistant", call},
		{observedResult, observedCall, "tool_result", "tool_use", "user", result},
		{observedAnswer, observedResult, "assistant", "observed", "assistant", answer},
	}
	if len(rows) < restored+len(want) {
		t.Fatalf("the transcript holds %d rows, want the %d restored ones and the %d of the turn: %+v; the bridge logged:\n%s", len(rows), restored, len(want), rows, log)
	}
	for i, w := range want {
		got := rows[restored+i]
		var line struct {
			Message json.RawMessage `json:"message"`
		}
		if err := json.Unmarshal(w.line, &line); err != nil {
			t.Fatal(err)
		}
		switch {
		case got.UUID != w.uuid || got.ParentUUID != w.parent || got.Type != w.kind || got.SessionID != sessionID || got.Timestamp == "":
			t.Fatalf("row %d is %+v, want the %s row %s after %s of the session, with a time", i, got, w.kind, w.uuid, w.parent)
		case got.Legion == nil || got.Legion.Repair != "lost_row" || got.Legion.Row != w.row || got.Legion.Parent != w.source:
			t.Fatalf("row %s is labelled %+v, want Legion's lost %s row whose parent comes from %s", w.uuid, got.Legion, w.row, w.source)
		case !jsonEqual(t, got.Message, line.Message):
			t.Fatalf("row %s holds %s, want the exact message its line held, %s", w.uuid, got.Message, line.Message)
		}
	}
	if got := rows[restored+2]; got.SourceToolAssistantUUID != observedCall || len(got.ToolUseResult) == 0 {
		t.Fatalf("the tool result names %q as its call's answer and keeps result %s, want %s and the line's tool_use_result", got.SourceToolAssistantUUID, got.ToolUseResult, observedCall)
	}
	if got := rows[restored+3]; got.Legion.DisplayID != observedDisplay || strings.Contains(string(got.Message), `"id"`) {
		t.Fatalf("the answer with no message id is %+v, want display identity %s and no message id made up", got, observedDisplay)
	}
}

// resumedLeaf is the row a resume of Claude Code starts from: of the rows of the main chain that
// no row names as its parent, the one of the latest time.
func resumedLeaf(t *testing.T, path string) string {
	t.Helper()
	rows := lostRowsAt(t, path)
	parents := make(map[string]bool)
	for _, r := range rows {
		parents[r.ParentUUID] = true
	}
	var leaf string
	var at time.Time
	for _, r := range rows {
		stamp, err := time.Parse(time.RFC3339Nano, r.Timestamp)
		if err == nil && !parents[r.UUID] && (r.Type == "user" || r.Type == "assistant") && !stamp.Before(at) {
			leaf, at = r.UUID, stamp
		}
	}
	return leaf
}

// A write of the transcript lost the rows of a turn that Claude Code showed on its stdout, while
// it lived or at a crash. The next start writes them back before Claude Code starts, in the order
// Claude Code showed them, from the journal's observed rows: it records the repair it owes first,
// then writes each row under the uuid its line carried, with its exact message, labelled as
// Legion's, then records the repair done once a read of the file holds every row after its parent.
// Claude Code starts on the repaired turn, the restart takes the Send on its row, and nothing is
// handed over again. Where a later row Claude Code wrote rests on the lost answer, the written rows
// end under it, so the later row stays the one a resume starts from.
func TestAStartWritesBackTheRowsALostWriteTookFromTheTranscript(t *testing.T) {
	later := `{"parentUuid":"` + observedAnswer + `","isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","type":"user","message":{"role":"user","content":[{"type":"text","text":"the next Send"}]},"uuid":"` + observedLater + `","timestamp":"2026-12-16T10:05:00.000Z"}` + "\n"
	for _, row := range []struct {
		name  string
		after string
	}{
		{name: "the end of the conversation"},
		{name: "a later row resting on the lost answer", after: later},
	} {
		t.Run(row.name, func(t *testing.T) {
			restored := claudeRow(repairParent, "") + row.after
			r := lostRig(t, nil, observedSeed(t), func(config string) {
				writeRestored(t, restoredTranscript(config), restored)
			})
			started := startedOn(r)
			want := []string{repairParent + " - -"}
			if row.after != "" {
				want = append(want, observedLater+" "+observedAnswer+" -")
			}
			want = append(want, startedOnTurn...)
			if !slices.Equal(started, want) {
				t.Fatalf("Claude Code started on rows %q, want %q; the bridge logged:\n%s", started, want, r.log)
			}
			restoredRows := 1
			if row.after != "" {
				restoredRows = 2
			}
			repairedTurn(t, lostRowsAt(t, rigTranscript(r)), restoredRows, r.log.String())
			owed, done := r.journalOf(repairOwedKind), r.journalOf(repairDoneKind)
			switch {
			case len(owed) != 1 || !slices.Equal(owed[0].Rows, []string{dispatchUUID, observedCall, observedResult, observedAnswer}):
				t.Fatalf("the journal holds owed repairs %+v, want one naming the four rows before the write", owed)
			case len(done) != 1 || done[0].Seq < owed[0].Seq || !slices.Equal(done[0].Rows, []string{dispatchUUID, observedCall, observedResult, observedAnswer}) || done[0].Size == 0:
				t.Fatalf("the journal holds done repairs %+v, want one after the owed one naming the four rows written and the file's size", done)
			}
			if leaf, want := resumedLeaf(t, rigTranscript(r)), map[bool]string{false: observedAnswer, true: observedLater}[row.after != ""]; leaf != want {
				t.Fatalf("a resume starts from %s, want %s: a written row took the place of a later one", leaf, want)
			}
			r.logged("the restart takes attempt " + dispatchUUID)
			r.quiet()
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("the Send was handed over %d times; the bridge logged:\n%s", n, r.log)
			}
		})
	}
}

// neverShownRow is a row of the shape Claude Code writes and never shows on its stdout, of type
// kind ("attachment" or "system"), after parent.
func neverShownRow(kind, uuid, parent, at string) string {
	body := `"attachment":{"type":"prompt_snapshot"}`
	if kind == "system" {
		body = `"subtype":"local_command","content":"<local-command-stdout></local-command-stdout>"`
	}
	return `{"parentUuid":"` + parent + `","isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","gitBranch":"main","type":"` + kind + `",` + body + `,"uuid":"` + uuid + `","timestamp":"` + at + `"}` + "\n"
}

const (
	neverShownAttachment = "4b1d7a52-6c3e-4f80-9a1b-2c3d4e5f6a73"
	neverShownSystem     = "4b1d7a52-6c3e-4f80-9a1b-2c3d4e5f6a74"
)

// Claude Code writes rows it never shows on its stdout after the row it showed before a lost turn,
// an attachment at the end of a turn and a local system row among them, and continues the
// conversation from the newest. The start writes the lost turn's first row on that newest row, so
// the turn continues Claude Code's own branch rather than forking it at the row shown before it,
// and a resume holds the turn.
func TestAStartWritesALostTurnAfterTheRowsClaudeCodeNeverShowedPastItsPredecessor(t *testing.T) {
	restored := claudeRow(repairParent, "") + neverShownRow("attachment", neverShownAttachment, repairParent, "2026-12-16T09:00:01.000Z") +
		neverShownRow("system", neverShownSystem, neverShownAttachment, "2026-12-16T09:00:02.000Z")
	r := lostRig(t, nil, observedSeed(t), func(config string) { writeRestored(t, restoredTranscript(config), restored) })
	started := startedOn(r)
	want := []string{repairParent + " - -", neverShownAttachment + " " + repairParent + " -", neverShownSystem + " " + neverShownAttachment + " -",
		dispatchUUID + " " + neverShownSystem + " echo"}
	want = append(want, startedOnTurn[1:]...)
	if !slices.Equal(started, want) {
		t.Fatalf("Claude Code started on rows %q, want %q; the bridge logged:\n%s", started, want, r.log)
	}
	if leaf := resumedLeaf(t, rigTranscript(r)); leaf != observedAnswer {
		t.Fatalf("a resume starts from row %s, want the written answer %s", leaf, observedAnswer)
	}
}

// Where the chain from the row Claude Code showed before a lost turn forks, which row the turn
// continues cannot be told: the start writes nothing, the repair stays owed and is not done, and
// the next start tries again. A start whose transcript holds one chain from that row writes each
// row of the turn once, on the chain's newest row, and records the repair done.
func TestALostTurnWhoseChainForksStaysOwedUntilAStartReadsOneChain(t *testing.T) {
	attachment := neverShownRow("attachment", neverShownAttachment, repairParent, "2026-12-16T09:00:01.000Z")
	forked := claudeRow(repairParent, "") + attachment + neverShownRow("system", neverShownSystem, repairParent, "2026-12-16T09:00:02.000Z")
	r := lostRig(t, nil, observedSeed(t), func(config string) { writeRestored(t, restoredTranscript(config), forked) })
	startedOn(r)
	for _, want := range []string{"the conversation forks at row " + repairParent, "the repair stays owed, and the next start tries again"} {
		if !strings.Contains(r.log.String(), want) {
			t.Fatalf("the bridge did not log %q:\n%s", want, r.log)
		}
	}
	for _, row := range lostRowsAt(t, rigTranscript(r)) {
		if row.Legion != nil {
			t.Fatalf("the start wrote %+v on a forked chain", row)
		}
	}
	if owed, done := r.journalOf(repairOwedKind), r.journalOf(repairDoneKind); len(owed) != 1 || len(done) != 0 {
		t.Fatalf("the journal holds owed repairs %+v and done ones %+v, want one owed and none done", owed, done)
	}
	second := r.restartedWith(func(config string) {
		writeRestored(t, restoredTranscript(config), claudeRow(repairParent, "")+attachment)
	})
	started := startedOn(second)
	want := append([]string{repairParent + " - -", neverShownAttachment + " " + repairParent + " -", dispatchUUID + " " + neverShownAttachment + " echo"}, startedOnTurn[1:]...)
	if !slices.Equal(started, want) {
		t.Fatalf("the next start began Claude Code on rows %q, want %q; the bridge logged:\n%s", started, want, second.log)
	}
	if done := second.journalOf(repairDoneKind); len(done) != 1 {
		t.Fatalf("the journal holds done repairs %+v, want one", done)
	}
}

// A crash during the repair leaves the next start to finish it, writing each row once: after some
// of the rows, the rest; after a row cut short with no newline, that row whole on a line of its own
// and those after it; after every row, the repair's record alone.
func TestALostRowRepairACrashCutShortIsFinishedAtTheNextStartWritingEachRowOnce(t *testing.T) {
	echo, call, _, _ := observedLines(t)
	written := func(uuid, parent, row, source string, data []byte) string {
		var line map[string]json.RawMessage
		if err := json.Unmarshal(data, &line); err != nil {
			t.Fatal(err)
		}
		kind := "user"
		if row == "assistant" {
			kind = "assistant"
		}
		out, err := json.Marshal(map[string]any{"parentUuid": parent, "isSidechain": false, "userType": "external", "sessionId": sessionID, "type": kind,
			"message": line["message"], "uuid": uuid, "timestamp": "2026-12-16T10:00:00.000Z",
			"legion": map[string]string{"repair": "lost_row", "row": row, "parent": source}})
		if err != nil {
			t.Fatal(err)
		}
		return string(out) + "\n"
	}
	echoRow := written(dispatchUUID, repairParent, "echo", "observed", echo)
	callRow := written(observedCall, dispatchUUID, "assistant", "observed", call)
	owed := rawRecord{"kind": repairOwedKind, "rows": []string{dispatchUUID, observedCall, observedResult, observedAnswer}}
	for _, row := range []struct {
		name     string
		restored string
		wrote    bool
	}{
		{name: "after two of its rows", restored: echoRow + callRow, wrote: true},
		{name: "within a row", restored: echoRow + callRow[:len(callRow)/2], wrote: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := lostRig(t, nil, append(observedSeed(t), owed), func(config string) {
				owed["path"] = restoredTranscript(config)
				writeRestored(t, restoredTranscript(config), claudeRow(repairParent, "")+row.restored)
			})
			startedOn(r)
			rows := lostRowsAt(t, rigTranscript(r))
			repairedTurn(t, rows, 1, r.log.String())
			if len(rows) != 5 {
				t.Fatalf("the transcript holds %d rows, want the restored one and each row of the turn once: %+v", len(rows), rows)
			}
			if done := r.journalOf(repairDoneKind); len(done) != 1 {
				t.Fatalf("the journal holds done repairs %+v, want one", done)
			}
			if got := strings.Contains(r.log.String(), "lost rows into"); got != row.wrote {
				t.Fatalf("the start wrote rows %t, want %t:\n%s", got, row.wrote, r.log)
			}
		})
	}
}

// The start writes no row whose place no source shows, and says why with what wrote it, what was
// read and what the person loses: a row Claude Code showed with no row recorded before it. It
// reports a row of Claude Code's own whose parent no source keeps the same way.
func TestTheStartReportsARowNoSourcePlaces(t *testing.T) {
	lines := observedSeed(t)
	for _, line := range lines {
		if line["kind"] == observedRowKind && line["row_uuid"] == dispatchUUID {
			line["row"] = ""
		}
	}
	orphan := `{"parentUuid":"d1000000-0000-4000-8000-000000000001","isSidechain":false,"userType":"external","sessionId":"` + sessionID +
		`","type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"after a reminder no source keeps"}]},"uuid":"` + observedLater + `","timestamp":"2026-12-16T10:05:00.000Z"}` + "\n"
	r := lostRig(t, nil, lines, func(config string) {
		writeRestored(t, restoredTranscript(config), claudeRow(repairLater, "")+orphan)
	})
	startedOn(r)
	for _, want := range []string{
		"the start writes no lost row " + dispatchUUID + ": the row Claude Code showed before it, none, is in no source",
		"producer: Claude Code's echo row; sources inspected: the restored transcript and the journal's observed rows; consequence:",
		"row " + observedLater + " of ",
		"names parent d1000000-0000-4000-8000-000000000001, which no source keeps",
	} {
		if !strings.Contains(r.log.String(), want) {
			t.Fatalf("the bridge did not log %q:\n%s", want, r.log)
		}
	}
	for _, row := range lostRowsAt(t, rigTranscript(r)) {
		if row.Legion != nil {
			t.Fatalf("the start wrote %+v, a row whose place no source shows", row)
		}
	}
}

// Claude Code writes rows for an interrupted tool call when it resumes a turn that a kill cut during
// the call, and never shows them on its stdout. Where their write failed with the next Send's rows
// and the journal does not show that a kill cut the call, as where it holds no answer of the call,
// the start writes the Send's rows back on the call, writes no result row, and reports the call's
// rows as missing once, with their producer, the sources it read, and what the person and the
// resumed agent lose: the resumed session holds nothing in their place, and Claude Code leaves the
// call with no result out of the next model request.
func TestTheStartReportsTheInterruptedToolRowsNoSourceKeeps(t *testing.T) {
	lines := afterKilledCall(observedSeed(t))
	r := lostRig(t, nil, lines, func(config string) {
		writeRestored(t, restoredTranscript(config), claudeRow(repairParent, "")+killedCallRow)
	})
	startedOn(r)
	want := "the start finds rows missing that no source keeps: Claude Code's interrupted-tool rows for call toolu_killed of row " + killedCall +
		", and the journal does not show that a kill cut the call, so the start writes no result in their place;" +
		" producer: Claude Code, which writes them when it resumes a turn that a kill cut during a tool call, and never shows them on its stdout;" +
		" sources inspected: the restored transcript and the journal's observed rows; consequence: the person's view, its reload and history show" +
		" the call with no result, the resumed agent loses the call as well as its result, since Claude Code leaves a call with no result out of" +
		" the next model request, and the resumed session holds nothing in their place: the row " + dispatchUUID + " that the repair writes rests" +
		" on the call; that row fails until it is reviewed"
	if got := strings.Count(r.log.String(), want); got != 1 {
		t.Fatalf("the bridge logged the missing rows %d times, want once as %q:\n%s", got, want, r.log)
	}
	if strings.Count(r.log.String(), "interrupted-tool rows") != 1 {
		t.Fatalf("the bridge reported rows of another call:\n%s", r.log)
	}
	rows := lostRowsAt(t, rigTranscript(r))
	if len(rows) < 3 || rows[2].UUID != dispatchUUID || rows[2].ParentUUID != killedCall || rows[2].Legion == nil {
		t.Fatalf("the transcript holds %+v, want the Send's echo written back on the call", rows)
	}
}

// killedCall is an answer of Claude Code's whose call, toolu_killed, a kill cut: killedCallLine is
// its stdout line and killedCallRow its row of the transcript, after repairParent.
const (
	killedCall     = "4b1d7a52-6c3e-4f80-9a1b-2c3d4e5f6a72"
	killedCallLine = `{"type":"assistant","message":{"id":"msg_killed","type":"message","role":"assistant","model":"claude-haiku-4-5","content":[{"type":"tool_use","id":"toolu_killed","name":"Bash","input":{"command":"sleep 20"}}]},"parent_tool_use_id":null,"session_id":"s","uuid":"` +
		killedCall + `","timestamp":"2026-12-16T09:30:00.000Z"}`
	killedCallRow = `{"parentUuid":"` + repairParent + `","isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","gitBranch":"main","type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_killed","name":"Bash","input":{"command":"sleep 20"}}]},"uuid":"` +
		killedCall + `","timestamp":"2026-12-16T09:30:00.000Z"}` + "\n"
)

// claudeCutCallText is the result Claude Code 2.1.310 and 2.1.311 write for a call when they resume
// a turn a kill cut during it, copied from their transcripts.
const claudeCutCallText = "[Tool call interrupted: the session ended before this call's result was recorded, so its outcome is unknown. Check whether it took effect before relying on it or running it again.]"

// afterKilledCall is lines with the Send's echo shown after killedCall.
func afterKilledCall(lines []rawRecord) []rawRecord {
	for _, line := range lines {
		if line["kind"] == observedRowKind && line["row_uuid"] == dispatchUUID {
			line["row"] = killedCall
		}
	}
	return lines
}

// cutCallRowOf is the id of the result row a repair writes for call, which a kill cut: the
// name-based UUID of the call's id.
func cutCallRowOf(call string) string {
	return uuid.NewSHA1(uuid.MustParse("0c1f66ff-66a6-4a8d-bd3d-394ae319280b"), []byte(call)).String()
}

// requireCutCallRow fails t unless rows hold the result row of call, which a kill cut in the answer
// of row answer, once, after parent: a user row in the form Claude Code writes, the tool result
// claudeCutCallText as an error, the same text as toolUseResult, toolDenialKind "interrupted" and
// the answer as sourceToolAssistantUUID, labelled as Legion's with its parent's source.
func requireCutCallRow(t *testing.T, rows []lostRow, call, answer, parent, source, log string) {
	t.Helper()
	message, err := json.Marshal(map[string]any{"role": "user", "content": []map[string]any{{"type": "tool_result", "content": claudeCutCallText, "is_error": true, "tool_use_id": call}}})
	if err != nil {
		t.Fatal(err)
	}
	text, err := json.Marshal(claudeCutCallText)
	if err != nil {
		t.Fatal(err)
	}
	id := cutCallRowOf(call)
	var cut []lostRow
	for _, row := range rows {
		if row.UUID == id {
			cut = append(cut, row)
		}
	}
	switch {
	case len(cut) != 1:
		t.Fatalf("the transcript holds the result row %s of call %s %d times, want once: %+v; the bridge logged:\n%s", id, call, len(cut), rows, log)
	case cut[0].Type != "user" || cut[0].ParentUUID != parent || cut[0].SessionID != sessionID || cut[0].Timestamp == "":
		t.Fatalf("the result row is %+v, want a user row of the session after %s, with a time", cut[0], parent)
	case !jsonEqual(t, cut[0].Message, message) || !jsonEqual(t, cut[0].ToolUseResult, text) || cut[0].ToolDenialKind != "interrupted" || cut[0].SourceToolAssistantUUID != answer:
		t.Fatalf("the result row is %+v, want message %s, toolUseResult %s, toolDenialKind interrupted and answer %s, as Claude Code writes it", cut[0], message, text, answer)
	case cut[0].Legion == nil || cut[0].Legion.Repair != "lost_row" || cut[0].Legion.Row != "interrupted_tool" || cut[0].Legion.Parent != source:
		t.Fatalf("the result row is labelled %+v, want Legion's lost interrupted_tool row whose parent comes from %s", cut[0].Legion, source)
	}
}

// A kill cut a turn during a tool call, and the next Send's rows were lost in a failed write with
// the result row Claude Code writes for the call as it resumes the turn, which it never shows on
// its stdout. The journal holds the call's answer, no result of the call, and no result of its
// turn. The next start writes that result row first, in Claude Code's own interrupted form,
// labelled as Legion's under a uuid of Legion's own, on the call, and the Send's rows after it, so
// a resume holds the call and its result once and reports no loss. A crash after the result row
// leaves the next start to write the rest, each row once.
func TestAStartWritesTheResultRowOfACallAKillCutBeforeTheRowsAfterIt(t *testing.T) {
	cutRow := cutCallRowOf("toolu_killed")
	written, err := json.Marshal(map[string]any{"parentUuid": killedCall, "isSidechain": false, "userType": "external", "sessionId": sessionID, "type": "user",
		"message":       map[string]any{"role": "user", "content": []map[string]any{{"type": "tool_result", "content": claudeCutCallText, "is_error": true, "tool_use_id": "toolu_killed"}}},
		"toolUseResult": claudeCutCallText, "toolDenialKind": "interrupted", "sourceToolAssistantUUID": killedCall, "uuid": cutRow, "timestamp": "2026-12-16T09:30:00.000Z",
		"legion": map[string]string{"repair": "lost_row", "row": "interrupted_tool", "parent": "tool_use"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name     string
		restored string
		crashed  bool
	}{
		{name: "the next Send's rows lost"},
		{name: "after a crash that wrote the result row", restored: string(written) + "\n", crashed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := afterKilledCall(observedSeed(t))
			killed := rawRecord{"kind": observedRowKind, "handovers": []JournalAttempt{{ID: "killed", UUID: "attempt-killed"}}, "row_uuid": killedCall, "row": repairParent,
				"line": []byte(killedCallLine), "shown": "assistant"}
			lines = append([]rawRecord{lines[0], killed}, lines[1:]...)
			owed := rawRecord{"kind": repairOwedKind, "rows": []string{cutRow, dispatchUUID, observedCall, observedResult, observedAnswer}}
			if row.crashed {
				lines = append(lines, owed)
			}
			r := lostRig(t, nil, lines, func(config string) {
				owed["path"] = restoredTranscript(config)
				writeRestored(t, restoredTranscript(config), claudeRow(repairParent, "")+killedCallRow+row.restored)
			})
			started := startedOn(r)
			want := append([]string{repairParent + " - -", killedCall + " " + repairParent + " -", cutRow + " " + killedCall + " interrupted_tool",
				dispatchUUID + " " + cutRow + " echo"}, startedOnTurn[1:]...)
			if !slices.Equal(started, want) {
				t.Fatalf("Claude Code started on rows %q, want %q; the bridge logged:\n%s", started, want, r.log)
			}
			requireCutCallRow(t, lostRowsAt(t, rigTranscript(r)), "toolu_killed", killedCall, killedCall, "tool_use", r.log.String())
			if strings.Contains(r.log.String(), "interrupted-tool rows") {
				t.Fatalf("the bridge reported the call's rows as missing, though the start wrote its result:\n%s", r.log)
			}
			if wrote := strings.Contains(r.log.String(), "labelled result row "+cutRow+" for call toolu_killed of row "+killedCall); wrote == row.crashed {
				t.Fatalf("the start wrote the result row %t, want %t:\n%s", wrote, !row.crashed, r.log)
			}
			if done := r.journalOf(repairDoneKind); len(done) != 1 || !slices.Contains(done[0].Rows, cutRow) || !slices.Contains(done[0].Rows, dispatchUUID) {
				t.Fatalf("the journal holds done repairs %+v, want one naming the result row and the Send's echo", done)
			}
			if leaf := resumedLeaf(t, rigTranscript(r)); leaf != observedAnswer {
				t.Fatalf("a resume starts from %s, want the written answer %s", leaf, observedAnswer)
			}
		})
	}
}

// A kill cut a turn during a tool call after the call reached the view and the bridge, and before
// its rows: the transcript holds none of the turn, and the journal holds the echo and the call. The
// next start writes them back, then the call's result row in Claude Code's own interrupted form,
// then the interrupt row a stop leaves, on that result row, so a resume holds the call, its result
// and the stop.
func TestAStartEndsATurnAKillCutDuringACallWithTheCallsResultRowThenTheInterruptRow(t *testing.T) {
	lines := slices.DeleteFunc(observedSeed(t), func(line rawRecord) bool {
		return line["kind"] == JournalSealed || line["row_uuid"] == observedResult || line["row_uuid"] == observedAnswer
	})
	r := lostRig(t, nil, lines, func(config string) { writeRestored(t, restoredTranscript(config), claudeRow(repairParent, "")) })
	cutRow := cutCallRowOf("toolu_observed_1")
	want := []string{repairParent + " - -", startedOnTurn[0], startedOnTurn[1], cutRow + " " + observedCall + " interrupted_tool",
		interruptRowOf(observedCall) + " " + cutRow + " interrupt"}
	if got := startedOn(r); !slices.Equal(got, want) {
		t.Fatalf("Claude Code started on rows %q, want %q; the bridge logged:\n%s", got, want, r.log)
	}
	rows := lostRowsAt(t, rigTranscript(r))
	requireCutCallRow(t, rows, "toolu_observed_1", observedCall, observedCall, "tool_use", r.log.String())
	if got := rows[len(rows)-1]; got.UUID != interruptRowOf(observedCall) || got.ParentUUID != cutRow || !jsonEqual(t, got.Message, json.RawMessage(interrupted)) {
		t.Fatalf("the last row is %+v, want Legion's interrupt row on the result row %s", got, cutRow)
	}
	if done := r.journalOf(repairDoneKind); len(done) != 1 {
		t.Fatalf("the journal holds done repairs %+v, want one", done)
	}
}

// pluginAnswer is the last row of a turn with no hand-over, a plugin's prompt or the agent's own,
// which the bridge does not record, and pluginPrompt its first. Their first 24 characters differ,
// so neither stands for the other as a block line would (blockRow).
const (
	pluginAnswer = "e1000000-0000-4000-8000-000000000001"
	pluginPrompt = "e2000000-0000-4000-8000-000000000002"
)

// afterUnrecordedTurn is lines with the Send's echo shown after pluginAnswer, which no source
// holds: a failed write lost the turn's rows, and the journal holds none.
func afterUnrecordedTurn(lines []rawRecord) []rawRecord {
	for _, line := range lines {
		if line["kind"] == observedRowKind && line["row_uuid"] == dispatchUUID {
			line["row"] = pluginAnswer
		}
	}
	return lines
}

// A turn with no hand-over ran before the Send's turn, and a failed write lost both: the row Claude
// Code showed before the Send is in no source. The next start writes the Send's turn on the
// transcript's own chain end, the newest row nothing rests on, with a label that says so, and
// reports the turn before it as the accepted loss of a turn with no hand-over, naming its last row.
func TestAStartWritesATurnAfterAnUnrecordedOneOnTheTranscriptsOwnChainEnd(t *testing.T) {
	restored := claudeRow(repairParent, "") + neverShownRow("attachment", neverShownAttachment, repairParent, "2026-12-16T09:00:01.000Z")
	r := lostRig(t, nil, afterUnrecordedTurn(observedSeed(t)), func(config string) { writeRestored(t, restoredTranscript(config), restored) })
	want := append([]string{repairParent + " - -", neverShownAttachment + " " + repairParent + " -", dispatchUUID + " " + neverShownAttachment + " echo"}, startedOnTurn[1:]...)
	if got := startedOn(r); !slices.Equal(got, want) {
		t.Fatalf("Claude Code started on rows %q, want %q; the bridge logged:\n%s", got, want, r.log)
	}
	rows := lostRowsAt(t, rigTranscript(r))
	if echo := rows[2]; echo.UUID != dispatchUUID || echo.Legion == nil || echo.Legion.Parent != "chain_end" {
		t.Fatalf("the echo is %+v, want it labelled as resting on the transcript's own chain end", echo)
	}
	report := "the start writes lost row " + dispatchUUID + " on the transcript's own chain end, row " + neverShownAttachment + ": the row Claude Code showed before it, " +
		pluginAnswer + ", is in no source, not the transcript and not the journal's observed rows, so the rows of the turn that ends at row " + pluginAnswer +
		" are not written; producer: Claude Code's rows of a turn that holds no hand-over, the agent's own or a plugin's, which the bridge does not record;" +
		" sources inspected: the restored transcript and the journal's observed rows; consequence: the view, its reload and history and the resumed agent" +
		" lack that turn, the accepted loss of a turn with no hand-over"
	if got := strings.Count(r.log.String(), report); got != 1 {
		t.Fatalf("the bridge logged the unrecorded turn %d times, want once as %q:\n%s", got, report, r.log)
	}
	if strings.Contains(r.log.String(), "the start writes no lost row") {
		t.Fatalf("the start left a row of the Send's turn unwritten:\n%s", r.log)
	}
	if done := r.journalOf(repairDoneKind); len(done) != 1 {
		t.Fatalf("the journal holds done repairs %+v, want one", done)
	}
	if leaf := resumedLeaf(t, rigTranscript(r)); leaf != observedAnswer {
		t.Fatalf("a resume starts from %s, want the written answer %s", leaf, observedAnswer)
	}
}

// Where the chain from the newest row the journal places before such a turn forks, or a line on it
// cannot be read, the transcript's own chain end cannot be told: the start writes nothing, the
// repair stays owed and is not done, and the next start tries again. A start whose transcript holds
// one chain from that row writes each row of the turn once on its end, past a row of the
// unrecorded turn that survived.
func TestATurnAfterAnUnrecordedOneStaysOwedWhereTheTranscriptsChainForksOrCannotBeRead(t *testing.T) {
	earlierLine := `{"type":"assistant","message":{"id":"msg_earlier","type":"message","role":"assistant","model":"claude-haiku-4-5","content":[{"type":"text","text":"an earlier answer"}]},"parent_tool_use_id":null,"session_id":"s","uuid":"` +
		repairParent + `","timestamp":"2026-12-16T09:00:00.000Z"}`
	earlier := []JournalAttempt{{ID: "earlier", UUID: "attempt-earlier"}}
	// The rows of these uuids share no 24-character prefix with an observed row's, which would mark
	// them as blocks of an answer Claude Code showed.
	const forkAttachment, forkSystem = "f1000000-0000-4000-8000-000000000001", "f1000000-0000-4000-8000-000000000002"
	attachment := neverShownRow("attachment", forkAttachment, repairParent, "2026-12-16T09:00:01.000Z")
	for _, row := range []struct {
		name, restored, why string
	}{
		{name: "a fork", restored: attachment + neverShownRow("system", forkSystem, repairParent, "2026-12-16T09:00:02.000Z"), why: "the conversation forks at row " + repairParent},
		{name: "an unreadable line", restored: attachment + "not a row\n", why: "after row " + repairParent + " cannot be read"},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := afterUnrecordedTurn(observedSeed(t))
			lines = append([]rawRecord{lines[0],
				{"kind": observedRowKind, "handovers": earlier, "row_uuid": repairParent, "line": []byte(earlierLine), "shown": "assistant"},
				{"kind": JournalSealed, "handovers": earlier}}, lines[1:]...)
			r := lostRig(t, nil, lines, func(config string) {
				writeRestored(t, restoredTranscript(config), claudeRow(repairParent, "")+row.restored)
			})
			startedOn(r)
			for _, want := range []string{"is in no source, and the transcript's own chain end cannot be told: ", row.why, "the repair stays owed, and the next start tries again"} {
				if !strings.Contains(r.log.String(), want) {
					t.Fatalf("the bridge did not log %q:\n%s", want, r.log)
				}
			}
			for _, got := range lostRowsAt(t, rigTranscript(r)) {
				if got.Legion != nil {
					t.Fatalf("the start wrote %+v where the transcript's chain end cannot be told", got)
				}
			}
			if owed, done := r.journalOf(repairOwedKind), r.journalOf(repairDoneKind); len(owed) != 1 || len(done) != 0 {
				t.Fatalf("the journal holds owed repairs %+v and done ones %+v, want one owed and none done", owed, done)
			}
			prompt := claudeUserRow(pluginPrompt, forkAttachment, json.RawMessage(`{"role":"user","content":[{"type":"text","text":"a plugin's prompt"}]}`))
			second := r.restartedWith(func(config string) {
				writeRestored(t, restoredTranscript(config), claudeRow(repairParent, "")+attachment+prompt)
			})
			want := append([]string{repairParent + " - -", forkAttachment + " " + repairParent + " -", pluginPrompt + " " + forkAttachment + " -",
				dispatchUUID + " " + pluginPrompt + " echo"}, startedOnTurn[1:]...)
			if got := startedOn(second); !slices.Equal(got, want) {
				t.Fatalf("the next start began Claude Code on rows %q, want %q; the bridge logged:\n%s", got, want, second.log)
			}
			if done := second.journalOf(repairDoneKind); len(done) != 1 {
				t.Fatalf("the journal holds done repairs %+v, want one", done)
			}
		})
	}
}

// fallbackAnswer is a row Claude Code writes on the non-streaming fallback, which answers with the
// whole response at once: one row holding a text block and a tool call. Claude Code shows each of
// its blocks on a line of its own, under the row's uuid cut to its first 24 characters and the
// block's index (fallbackText, fallbackCall). fallbackOther is another row of that prefix.
const (
	fallbackAnswer = "d4000000-0000-4000-8000-5c3a9e1f0b27"
	fallbackText   = "d4000000-0000-4000-8000-000000000000"
	fallbackCall   = "d4000000-0000-4000-8000-000000000001"
	fallbackOther  = "d4000000-0000-4000-8000-77e1c2a9d6f4"
)

// A fallback answer that calls a tool, shown as two block lines, then a kill during the call, then
// the next Send lost in a failed write. The block lines stand for the answer's row, the one row
// sharing their first 24 characters: the next start writes the call's result row on that row,
// naming it as the call's answer, and the Send's rows after it. Where two rows share that prefix,
// which row the lines stand for cannot be told: the start writes nothing and the repair stays owed.
func TestAStartPlacesTheRowsAfterAFallbackAnswerShownAsBlockLinesOnItsRow(t *testing.T) {
	message := func(blocks string) string {
		return `{"id":"msg_fallback","type":"message","role":"assistant","model":"claude-haiku-4-5","content":[` + blocks + `]}`
	}
	text := `{"type":"text","text":"a fallback answer"}`
	call := `{"type":"tool_use","id":"toolu_fallback","name":"Bash","input":{"command":"sleep 20"}}`
	line := func(uuid, block string) []byte {
		return []byte(`{"type":"assistant","message":` + message(block) + `,"parent_tool_use_id":null,"session_id":"s","uuid":"` + uuid + `","timestamp":"2026-12-16T09:30:00.000Z"}`)
	}
	row := `{"parentUuid":"` + repairParent + `","isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","gitBranch":"main","type":"assistant","message":` + message(text+","+call) + `,"uuid":"` + fallbackAnswer + `","timestamp":"2026-12-16T09:30:00.000Z"}` + "\n"
	killed := []JournalAttempt{{ID: "killed", UUID: "attempt-killed"}}
	cutRow := cutCallRowOf("toolu_fallback")
	for _, c := range []struct {
		name, restored string
		ambiguous      bool
	}{
		{name: "one row of the block lines' prefix", restored: claudeRow(repairParent, "") + row},
		{name: "two rows of that prefix", restored: claudeRow(repairParent, "") + row + neverShownRow("system", fallbackOther, fallbackAnswer, "2026-12-16T09:30:01.000Z"), ambiguous: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			lines := observedSeed(t)
			for _, l := range lines {
				if l["kind"] == observedRowKind && l["row_uuid"] == dispatchUUID {
					l["row"] = fallbackCall
				}
			}
			lines = append([]rawRecord{lines[0],
				{"kind": observedRowKind, "handovers": killed, "row_uuid": fallbackText, "row": repairParent, "line": line(fallbackText, text), "shown": "assistant"},
				{"kind": observedRowKind, "handovers": killed, "row_uuid": fallbackCall, "row": fallbackText, "line": line(fallbackCall, call), "shown": "assistant"}}, lines[1:]...)
			r := lostRig(t, nil, lines, func(config string) { writeRestored(t, restoredTranscript(config), c.restored) })
			started := startedOn(r)
			if c.ambiguous {
				for _, want := range []string{"rows " + fallbackAnswer + ", " + fallbackOther + " of the transcript share the first 24 characters of row " + fallbackCall,
					"the repair stays owed, and the next start tries again"} {
					if !strings.Contains(r.log.String(), want) {
						t.Fatalf("the bridge did not log %q:\n%s", want, r.log)
					}
				}
				for _, got := range lostRowsAt(t, rigTranscript(r)) {
					if got.Legion != nil {
						t.Fatalf("the start wrote %+v where two rows share the block lines' prefix", got)
					}
				}
				if owed, done := r.journalOf(repairOwedKind), r.journalOf(repairDoneKind); len(owed) != 1 || len(done) != 0 {
					t.Fatalf("the journal holds owed repairs %+v and done ones %+v, want one owed and none done", owed, done)
				}
				return
			}
			want := append([]string{repairParent + " - -", fallbackAnswer + " " + repairParent + " -", cutRow + " " + fallbackAnswer + " interrupted_tool",
				dispatchUUID + " " + cutRow + " echo"}, startedOnTurn[1:]...)
			if !slices.Equal(started, want) {
				t.Fatalf("Claude Code started on rows %q, want %q; the bridge logged:\n%s", started, want, r.log)
			}
			requireCutCallRow(t, lostRowsAt(t, rigTranscript(r)), "toolu_fallback", fallbackAnswer, fallbackAnswer, "tool_use", r.log.String())
			if strings.Contains(r.log.String(), "is in no source") {
				t.Fatalf("the start reported a row whose place the block lines show:\n%s", r.log)
			}
			if done := r.journalOf(repairDoneKind); len(done) != 1 {
				t.Fatalf("the journal holds done repairs %+v, want one", done)
			}
		})
	}
}

// A user row of several blocks, a tool result with a text block beside it, is one row of the
// transcript, which Claude Code shows as one line per block under the row's uuid cut to its first
// 24 characters and the block's index (userResult, userText).
const (
	userRow    = "c5000000-0000-4000-8000-3e9b1d7a2c64"
	userResult = "c5000000-0000-4000-8000-000000000000"
	userText   = "c5000000-0000-4000-8000-000000000001"
	userBlocks = `{"type":"tool_result","tool_use_id":"toolu_observed_1","content":"ok","is_error":false},{"type":"text","text":"beside the result"}`
)

// A start whose transcript holds a user row of several blocks writes nothing for its block lines:
// each block line's row is there.
func TestAStartWritesNothingForAUserRowOfSeveralBlocksTheTranscriptHolds(t *testing.T) {
	blockLine := func(uuid, block string) []byte {
		return []byte(`{"type":"user","message":{"role":"user","content":[` + block + `]},"parent_tool_use_id":null,"session_id":"s","uuid":"` + uuid + `","timestamp":"2026-12-16T10:00:02.000Z"}`)
	}
	blocks := strings.SplitN(userBlocks, "},{", 2)
	lines := observedSeed(t)
	turn := lines[5]["handovers"]
	lines[5] = rawRecord{"kind": observedRowKind, "handovers": turn, "row_uuid": userResult, "row": observedCall, "line": blockLine(userResult, blocks[0]+"}"), "shown": "tool_result"}
	lines[6]["row"] = userText
	lines = slices.Insert(lines, 6, rawRecord{"kind": observedRowKind, "handovers": turn, "row_uuid": userText, "row": userResult, "line": blockLine(userText, "{"+blocks[1]), "shown": "user"})
	echo, _, _, _ := observedLines(t)
	transcript := claudeRow(repairParent, "") + claudeUserRow(dispatchUUID, repairParent, frameMessage(t, echo)) + claudeRow(observedCall, dispatchUUID) +
		claudeUserRow(userRow, observedCall, json.RawMessage(`{"role":"user","content":[`+userBlocks+`]}`)) + claudeRow(observedAnswer, userRow)
	r := lostRig(t, nil, lines, func(config string) { writeRestored(t, restoredTranscript(config), transcript) })
	startedOn(r)
	for _, got := range lostRowsAt(t, rigTranscript(r)) {
		if got.Legion != nil {
			t.Fatalf("the start wrote %+v, a block of a row the transcript holds; the bridge logged:\n%s", got, r.log)
		}
	}
	if owed := r.journalOf(repairOwedKind); len(owed) != 0 || strings.Contains(r.log.String(), "lost rows into") {
		t.Fatalf("the journal holds owed repairs %+v; the bridge logged:\n%s", owed, r.log)
	}
}

// A rewrite of the journal drops an observed row's record once a read found its row and a sync
// covered it, and a block line's record once that holds for the one row sharing its first 24
// characters. The record of a line no read found a row for stays, and so does that of a uuid of
// another form sharing those characters, as the attempts of one Dispatch message do.
func TestAnObservedBlockLinesRecordLeavesTheJournalOnceItsRowIsSynced(t *testing.T) {
	t.Parallel()
	const unfound, attempt = "c6000000-0000-4000-8000-000000000000", "c5000000-0000-4000-8000-3e9b1d7a2c65"
	cfg := nativeFixture(t, `{"parentUuid":null,"isSidechain":false,"type":"user","message":{"role":"user","content":[`+userBlocks+`]},"uuid":"`+userRow+
		`","timestamp":"2026-12-16T10:00:02.000Z"}`+"\n")
	j := journalOpen(t, JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session")})
	var rows transcriptRows
	rows.opened(j)
	turn := []JournalAttempt{{ID: "send", UUID: "attempt-send"}}
	for _, uuid := range []string{userResult, userText, attempt, unfound} {
		journalAppend(t, j, JournalRecord{Kind: JournalObservedRow, Handovers: turn, RowUUID: uuid, Line: []byte(`{"type":"user"}`), Shown: observedUser})
	}
	var scan rowScan
	scan.read(cfg, &rows)
	if !testwait.Holds(10*time.Second, 5*time.Millisecond, func() bool {
		held, err := rows.holds(JournalAttempt{UUID: userText})
		return err == nil && held
	}) {
		t.Fatalf("the rewrite's query of block line %s does not hold 10s after its row %s was found: want the row's sync to count for the line", userText, userRow)
	}
	if err := j.Rewrite(rows.holds); err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, r := range j.Records() {
		if r.Kind == JournalObservedRow {
			kept = append(kept, r.RowUUID)
		}
	}
	if !slices.Equal(kept, []string{attempt, unfound}) {
		t.Fatalf("the rewrite kept observed rows %q, want %s, which is no block line, and %s, whose row no read found", kept, attempt, unfound)
	}
}

// No repair writes under a live Claude Code: while the Claude Code the Send was handed to runs
// (the test's own process stands for it), the start writes no lost row and says why.
func TestAStartWritesNoLostRowWhileTheClaudeCodeThatShowedItLives(t *testing.T) {
	old := os.Getpid()
	live, err := (Config{}).processStart(old)
	if err != nil {
		t.Fatal(err)
	}
	lines := observedSeed(t)
	lines[1]["claude_pid"], lines[1]["claude_start"] = old, live
	r := lostRig(t, &stopClock{}, lines, func(config string) {
		writeRestored(t, restoredTranscript(config), claudeRow(repairParent, ""))
	})
	if got := startedOn(r); !slices.Equal(got, []string{repairParent + " - -"}) {
		t.Fatalf("Claude Code started on rows %q, want the restored row alone", got)
	}
	if !strings.Contains(r.log.String(), "the start writes no lost row: Claude Code ") {
		t.Fatalf("the start did not say it writes no lost row while the Claude Code that showed it runs:\n%s", r.log)
	}
}

// answersShown waits, for 20 s at most, for the bridge to act on n answer lines: it tells the shim
// of each answer's model (message_end), which it does only once the line's records are durable. It
// fails with the frames it saw, what the fake recorded and the journal otherwise.
func answersShown(r *rig, n int) {
	r.t.Helper()
	var seen []string
	bound := time.After(20 * time.Second)
	for n > 0 {
		select {
		case frame := <-r.frames:
			data, err := json.Marshal(frame)
			if err != nil {
				r.t.Fatal(err)
			}
			seen = append(seen, string(data))
			if frame["type"] == "message_end" {
				n--
			}
		case <-bound:
			var kinds []string
			for _, record := range r.journal() {
				kinds = append(kinds, string(record.Kind))
			}
			r.t.Fatalf("the bridge acted on %d answer lines too few in 20s; frames:\n%s\nthe fake recorded:\n%s\nthe journal holds %v; the bridge logged:\n%s",
				n, strings.Join(seen, "\n"), r.recorded(), kinds, r.log)
		}
	}
}

// The cuts the next start repairs, each in a turn that holds a hand-over: a write that failed
// while Claude Code lived, whose turn a result then ended, and a kill after the step's answer
// reached the view and the bridge, and before its row, which ended the turn before its result. In
// each the bridge recorded the rows of the turn Claude Code showed on its stdout, and the
// transcript holds none of them. The next start writes them back before Claude Code starts, and
// after the turn the kill cut the interrupt row a stop leaves; the restart hands nothing over
// again; and a start after that writes nothing more, so the step comes back once.
func TestAStartWritesBackTheStepAFailedWriteOrAKillCutFromTheTranscript(t *testing.T) {
	for _, killed := range []bool{false, true} {
		t.Run(map[bool]string{false: "a write that failed while Claude Code lived", true: "a kill after the step reached the view"}[killed], func(t *testing.T) {
			restored := claudeRow(repairParent, "")
			prepare := func(config string) { writeRestored(t, restoredTranscript(config), restored) }
			r := restartRig(t, &journalFiles{}, nil, readAhead, nil, prepare, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, "replay observed-rows-turn.jsonl"))
			answersShown(r, 2)
			if got := r.journalOf(observedRowKind); len(got) != 4 {
				t.Fatalf("the journal holds observed rows %+v as the answer reached the bridge, want four", got)
			}
			if !killed {
				r.open()
				if !testwait.Holds(20*time.Second, 5*time.Millisecond, func() bool { return len(r.journalOf(JournalSealed)) > 0 }) {
					t.Fatalf("the journal holds no record of the turn's result 20s after the gate opened; the bridge logged:\n%s", r.log)
				}
			}
			second := r.restartedWith(prepare)
			want := append([]string{repairParent + " - -"}, startedOnTurn...)
			cut := interruptRowOf(observedAnswer)
			if killed {
				want = append(want, cut+" "+observedAnswer+" interrupt")
			}
			if got := startedOn(second); !slices.Equal(got, want) {
				t.Fatalf("Claude Code started on rows %q, want %q; the bridge logged:\n%s", got, want, second.log)
			}
			rows := lostRowsAt(t, rigTranscript(second))
			repairedTurn(t, rows, 1, second.log.String())
			if killed {
				if got := rows[5]; got.UUID != cut || got.ParentUUID != observedAnswer || got.Legion == nil || got.Legion.Repair != "lost_row" || got.Legion.Row != "interrupt" ||
					!jsonEqual(t, got.Message, json.RawMessage(interrupted)) {
					t.Fatalf("the row after the cut turn is %+v, want Legion's interrupt row after the answer", got)
				}
			}
			second.quiet()
			if n := second.writes(dispatchUUID); n != 0 {
				t.Fatalf("the restart handed the Send over %d times; the bridge logged:\n%s", n, second.log)
			}
			repaired, err := os.ReadFile(rigTranscript(second))
			if err != nil {
				t.Fatal(err)
			}
			third := second.restartedWith(func(config string) { writeRestored(t, restoredTranscript(config), string(repaired)) })
			startedOn(third)
			if data, err := os.ReadFile(rigTranscript(third)); err != nil || string(data) != string(repaired) || strings.Contains(third.log.String(), "lost rows into") {
				t.Fatalf("a later start wrote again (%v):\n%s\nthe bridge logged:\n%s", err, data, third.log)
			}
		})
	}
}

// interruptRowOf is the id of the interrupt row a repair writes after row: the name-based UUID of
// that row's id.
func interruptRowOf(row string) string {
	return uuid.NewSHA1(uuid.MustParse("5f0c2b8e-3d61-4a9e-b7c4-1e8d9a2f6c30"), []byte(row)).String()
}

// Each line of a turn that holds a hand-over and shows a row of the conversation under a uuid of
// Claude Code's, the call, its result and the answer, gets an observed_row record of its exact
// bytes, each after the row Claude Code showed before it, and the Send's echo goes with the first
// of them, after the transcript's last row as Claude Code started. Each is durable before the bridge
// acts on its line.
func TestTheBridgeRecordsEachRowClaudeCodeShowsBeforeItActsOnIt(t *testing.T) {
	r := restartRig(t, &journalFiles{}, nil, readAhead, nil, func(config string) {
		writeRestored(t, restoredTranscript(config), claudeRow(repairParent, ""))
	}, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "replay observed-rows-turn.jsonl"))
	if !testwait.Holds(10*time.Second, 5*time.Millisecond, func() bool { return len(r.journalOf(observedRowKind)) == 4 }) {
		t.Fatalf("the journal holds observed rows %+v, want four before the turn's result; the bridge logged:\n%s", r.journalOf(observedRowKind), r.log)
	}
	echo, call, result, answer := observedLines(t)
	want := []struct {
		uuid, row, reason string
		line              []byte
	}{
		{dispatchUUID, repairParent, "echo", echo},
		{observedCall, dispatchUUID, "assistant", call},
		{observedResult, observedCall, "tool_result", result},
		{observedAnswer, observedResult, "assistant", answer},
	}
	for i, got := range r.journalOf(observedRowKind) {
		w := want[i]
		if got.RowUUID != w.uuid || got.Row != w.row || got.Shown != w.reason || !slices.Equal(got.Handovers, []JournalAttempt{{ID: "send", UUID: dispatchUUID}}) {
			t.Fatalf("observed row %d is %+v, want %s after %s showing %s, of the Send's turn", i, got, w.uuid, w.row, w.reason)
		}
		if w.reason != "echo" && !jsonEqual(t, got.Line, w.line) {
			t.Fatalf("observed row %s holds %s, want its exact line %s", w.uuid, got.Line, w.line)
		}
	}
	r.open()
	if !testwait.Holds(20*time.Second, 5*time.Millisecond, func() bool { return len(r.journalOf(JournalSealed)) > 0 }) {
		t.Fatalf("the journal holds no record of the turn's result 20s after the gate opened; the bridge logged:\n%s", r.log)
	}
}

// A row whose line fills the 64 KiB read buffer is spooled, and gets its observed_row record all
// the same, of its exact bytes, after the row Claude Code showed before it: here the tool's result
// of 70 KB. The answer after it names that result as its predecessor. A bridge that records no
// spooled line leaves the repair the call without its result, and the answer after a row that
// is in no source.
func TestTheBridgeRecordsARowWhoseLineIsSpooled(t *testing.T) {
	r := restartRig(t, &journalFiles{}, nil, readAhead, nil, func(config string) {
		writeRestored(t, restoredTranscript(config), claudeRow(repairParent, ""))
	}, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "replay observed-rows-big-result.jsonl"))
	if !testwait.Holds(10*time.Second, 5*time.Millisecond, func() bool { return len(r.journalOf(observedRowKind)) == 4 }) {
		t.Fatalf("the journal holds observed rows %+v, want four before the turn's result; the bridge logged:\n%s", r.journalOf(observedRowKind), r.log)
	}
	raw, err := os.ReadFile(filepath.Join(packageTestdata, "observed-rows-big-result.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	result := []byte(strings.Split(strings.TrimSpace(string(raw)), "\n")[3])
	rows := r.journalOf(observedRowKind)
	if got := rows[2]; got.RowUUID != observedResult || got.Row != observedCall || got.Shown != "tool_result" || !jsonEqual(t, got.Line, result) {
		t.Fatalf("observed row 2 is %s after %s showing %s with %d bytes, want the spooled result %s after %s with its exact line", got.RowUUID, got.Row, got.Shown, len(got.Line), observedResult, observedCall)
	}
	if got := rows[3]; got.RowUUID != observedAnswer || got.Row != observedResult {
		t.Fatalf("observed row 3 is %s after %s, want %s after the spooled result %s", got.RowUUID, got.Row, observedAnswer, observedResult)
	}
	r.open()
}

// An observed_row record stays through every rewrite of the journal until a read finds, and a sync
// covers, its row, and while an owed repair names its row; an owed repair goes with the done repair
// that follows it, and the done one with it.
func TestTheObservedRowsAndTheirRepairStayThroughARewriteUntilTheirRowsAreSynced(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	turn := []JournalAttempt{{ID: "send", UUID: "attempt-send"}}
	write := func(lines []rawRecord) {
		var data []byte
		for i, line := range lines {
			line["seq"], line["at"] = i+1, time.Now().UTC()
			raw, err := json.Marshal(line)
			if err != nil {
				t.Fatal(err)
			}
			data = append(append(data, raw...), '\n')
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	observed := func(row string) rawRecord {
		return rawRecord{"kind": observedRowKind, "handovers": turn, "row_uuid": row, "row": "before", "line": []byte(`{"type":"assistant"}`), "shown": "assistant"}
	}
	kinds := func(j *Journal) []string {
		var got []string
		for _, r := range j.Records() {
			got = append(got, string(r.Kind)+":"+r.RowUUID+strings.Join(r.Rows, ","))
		}
		return got
	}
	for _, row := range []struct {
		name  string
		lines []rawRecord
		held  string
		want  []string
	}{
		{name: "an observed row whose row no read found", lines: []rawRecord{observed("row-1")}, want: []string{"observed_row:row-1"}},
		{name: "an observed row whose row is synced", lines: []rawRecord{observed("row-1")}, held: "row-1"},
		{name: "an observed row an owed repair names", held: "row-1", lines: []rawRecord{observed("row-1"), {"kind": repairOwedKind, "rows": []string{"row-1"}, "path": "/t"}},
			want: []string{"observed_row:row-1", "repair_owed:row-1"}},
		{name: "a repair done", held: "row-1", lines: []rawRecord{observed("row-1"), {"kind": repairOwedKind, "rows": []string{"row-1"}, "path": "/t"},
			{"kind": repairDoneKind, "rows": []string{"row-1"}, "path": "/t", "size": 10}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			write(row.lines)
			j, err := OpenJournal(context.Background(), JournalOptions{Path: path})
			if err != nil {
				t.Fatal(err)
			}
			defer j.Close()
			if err := j.Rewrite(func(a JournalAttempt) (bool, error) { return a.ID == "" && a.UUID == row.held, nil }); err != nil {
				t.Fatal(err)
			}
			got := kinds(j)
			got = slices.DeleteFunc(got, func(k string) bool { return strings.HasPrefix(k, "checkpoint") })
			if !slices.Equal(got, row.want) {
				t.Fatalf("the rewrite kept %q, want %q", got, row.want)
			}
		})
	}
}

// A journal refuses an observed row without its line, what it shows or its turn's hand-overs, and a
// repair without its rows or its file.
func TestTheJournalRefusesAnObservedRowOrARepairWithoutWhatItNames(t *testing.T) {
	t.Parallel()
	j, err := OpenJournal(context.Background(), JournalOptions{Path: filepath.Join(t.TempDir(), "journal.jsonl")})
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	turn := []JournalAttempt{{ID: "send", UUID: "attempt-send"}}
	for _, record := range []JournalRecord{
		{Kind: observedRowKind, Handovers: turn, RowUUID: "row", Shown: "assistant"},
		{Kind: observedRowKind, Handovers: turn, RowUUID: "row", Line: []byte("{}")},
		{Kind: observedRowKind, Handovers: turn, RowUUID: "row", Line: []byte("{}"), Reason: "assistant"},
		{Kind: observedRowKind, RowUUID: "row", Line: []byte("{}"), Shown: "assistant"},
		{Kind: repairOwedKind},
		{Kind: repairDoneKind, Rows: []string{"row"}},
	} {
		if err := j.Append(record); err == nil || !strings.Contains(err.Error(), "needs") {
			t.Fatalf("Append(%+v) = %v, want a refusal that names what it needs", record, err)
		}
	}
	if err := j.Append(JournalRecord{Kind: observedRowKind, Handovers: turn, RowUUID: "row", Line: []byte("{}"), Shown: "assistant"}); err != nil {
		t.Fatalf("an observed row with what it names: %v", err)
	}
}

// startedOnTurn is the rows of the Send's turn written back, as the fake records them at its
// start: each row's uuid, its parent and the part its Legion label names.
var startedOnTurn = []string{dispatchUUID + " " + repairParent + " echo", observedCall + " " + dispatchUUID + " assistant",
	observedResult + " " + observedCall + " tool_result", observedAnswer + " " + observedResult + " assistant"}

// A frame Claude Code echoed while a stop was pending gets a recovery record of its row, and the
// stopped-turn repair owns its turn only where that turn shows nothing past the stop. Here the
// stop did not end the turn: Claude Code showed the turn's rows, with output naming the frame,
// and a lost write took them from the transcript. The stopped-turn repair writes nothing for such
// a turn, so the lost-row repair writes its rows back. A repair that leaves every row of a frame
// with a recovery record to the stopped-turn repair writes neither, and logs nothing.
func TestAStartWritesBackTheRowsOfAFrameWithARecoveryRecordWhoseTurnRanOn(t *testing.T) {
	turn := []JournalAttempt{{ID: "send", UUID: dispatchUUID}}
	seed := append(observedSeed(t),
		rawRecord{"kind": JournalRecoveryRow, "id": "send", "uuid": dispatchUUID, "row_uuid": dispatchUUID, "row": repairParent},
		rawRecord{"kind": JournalOutput, "handovers": turn, "message_id": "msg-ran-on"})
	r := lostRig(t, nil, seed, func(config string) {
		writeRestored(t, restoredTranscript(config), claudeRow(repairParent, ""))
	})
	if started, want := startedOn(r), append([]string{repairParent + " - -"}, startedOnTurn...); !slices.Equal(started, want) {
		t.Fatalf("Claude Code started on rows %q, want %q; the bridge logged:\n%s", started, want, r.log)
	}
}
