package claudebridge

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// The later Send after a turn a failed write lost: laterSend is Claude Code's user row of it, which
// names as its parent neverPrinted, the turn's closing row, which Claude Code never shows on its
// stdout and whose write failed while the later row's landed. Their first 24 characters differ from
// every observed row's, so neither reads as a block of an answer Claude Code showed (blockRow).
const (
	laterSend    = "f7000000-0000-4000-8000-000000000001"
	neverPrinted = "f8000000-0000-4000-8000-000000000001"
)

// The times of a later Send 4.8s and 30s after the answer of observed-rows-turn.jsonl, written at
// 10:00:03, and of the gap row before the later one.
const (
	laterWithinStep = "2026-12-16T10:00:07.800Z"
	laterPastStep   = "2026-12-16T10:00:33.000Z"
	gapBeforeLater  = "2026-12-16T10:00:32.999Z"
)

// gapRowID is the uuid of the gap row a repair writes before row: the name-based UUID of row's uuid.
func gapRowID(row string) string {
	return uuid.NewSHA1(uuid.MustParse("ac30e1cd-f0c8-4d4b-b17e-33c77f2ee981"), []byte(row)).String()
}

// laterSendRow is Claude Code's user row of the later Send at time at, after neverPrinted.
func laterSendRow(at string) string {
	return `{"parentUuid":"` + neverPrinted + `","isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","gitBranch":"main","type":"user","message":{"role":"user","content":[{"type":"text","text":"the later Send"}]},"uuid":"` + laterSend +
		`","timestamp":"` + at + `"}` + "\n"
}

// claudeLastPrompt is a last-prompt row as Claude Code writes one with the session's metadata,
// naming leaf.
func claudeLastPrompt(leaf string) string {
	return `{"type":"last-prompt","lastPrompt":"the later Send","leafUuid":"` + leaf + `","sessionId":"` + sessionID + `"}` + "\n"
}

// transcriptLine is what a test reads of a line of a transcript, a last-prompt row's among them.
type transcriptLine struct {
	Type        string            `json:"type"`
	Subtype     string            `json:"subtype"`
	UUID        string            `json:"uuid"`
	ParentUUID  string            `json:"parentUuid"`
	IsSidechain bool              `json:"isSidechain"`
	SessionID   string            `json:"sessionId"`
	CWD         string            `json:"cwd"`
	GitBranch   string            `json:"gitBranch"`
	Timestamp   string            `json:"timestamp"`
	Content     json.RawMessage   `json:"content"`
	Level       string            `json:"level"`
	IsMeta      *bool             `json:"isMeta"`
	LeafUUID    string            `json:"leafUuid"`
	Explicit    bool              `json:"explicit"`
	Legion      map[string]string `json:"legion"`
}

// linesAt is each whole line of the transcript file path that holds a row, in order.
func linesAt(t *testing.T, path string) []transcriptLine {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var lines []transcriptLine
	for _, line := range bytes.Split(data, []byte("\n")) {
		var l transcriptLine
		if json.Unmarshal(line, &l) == nil && l.Type != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

// leafLines is each last-prompt row of lines labelled as Legion's.
func leafLines(lines []transcriptLine) []transcriptLine {
	var rows []transcriptLine
	for _, l := range lines {
		if l.Type == "last-prompt" && l.Legion != nil {
			rows = append(rows, l)
		}
	}
	return rows
}

// gapLines is each row of lines labelled as a repair's gap row.
func gapLines(lines []transcriptLine) []transcriptLine {
	var rows []transcriptLine
	for _, l := range lines {
		if l.Legion["repair"] == "gap_row" {
			rows = append(rows, l)
		}
	}
	return rows
}

// requireGapRow fails t unless lines hold one gap row, before laterSend and after the rows the
// repair wrote back: a system row of subtype informational and level info that is no meta row,
// under the uuid gapRowID(laterSend), of the session and of its parent's working directory and
// branch, after parent and 1ms before the later Send, with string content and labelled
// as Legion's gap row for neverPrinted.
func requireGapRow(t *testing.T, lines []transcriptLine, parent, log string) {
	t.Helper()
	gaps := gapLines(lines)
	if len(gaps) != 1 {
		t.Fatalf("the transcript holds %d gap rows, want one: %+v; the bridge logged:\n%s", len(gaps), lines, log)
	}
	g := gaps[0]
	var content string
	if err := json.Unmarshal(g.Content, &content); err != nil {
		t.Fatalf("the gap row's content is not a string: %s", g.Content)
	}
	switch {
	case g.UUID != gapRowID(laterSend) || g.Type != "system" || g.Subtype != "informational" || g.Level != "info" || g.IsMeta == nil || *g.IsMeta:
		t.Fatalf("the gap row is %+v, want a system row %s of subtype informational and level info, no meta row", g, gapRowID(laterSend))
	case g.ParentUUID != parent || g.Timestamp != gapBeforeLater || g.SessionID != sessionID || g.IsSidechain || g.CWD != "/work/repo" || g.GitBranch != "main":
		t.Fatalf("the gap row is %+v, want it after %s at %s, 1ms before the later Send, in the session's main chain, its parent's working directory and branch", g, parent, gapBeforeLater)
	case !maps.Equal(g.Legion, map[string]string{"repair": "gap_row", "missing": neverPrinted}):
		t.Fatalf("the gap row is labelled %v, want Legion's gap row for the missing row %s", g.Legion, neverPrinted)
	}
	at := slices.IndexFunc(lines, func(l transcriptLine) bool { return l.UUID == g.UUID })
	if answer := slices.IndexFunc(lines, func(l transcriptLine) bool { return l.UUID == observedAnswer }); answer < 0 || at < answer {
		t.Fatalf("the gap row is line %d, before the answer the repair wrote back (line %d)", at, answer)
	}
}

// requireLeafRow fails t unless lines end with one last-prompt row labelled as Legion's, naming
// leaf, of the session, written as Claude Code writes one with no prompt, explicit where explicit.
func requireLeafRow(t *testing.T, lines []transcriptLine, leaf string, explicit bool, log string) {
	t.Helper()
	rows := leafLines(lines)
	switch {
	case len(rows) != 1:
		t.Fatalf("the transcript holds %d last-prompt rows of Legion's, want one: %+v; the bridge logged:\n%s", len(rows), lines, log)
	case rows[0].LeafUUID != leaf || rows[0].SessionID != sessionID || rows[0].Explicit != explicit || !maps.Equal(rows[0].Legion, map[string]string{"repair": "leaf"}):
		t.Fatalf("Legion's last-prompt row is %+v, want one naming %s of the session, explicit %t, labelled as Legion's leaf row; the bridge logged:\n%s", rows[0], leaf, explicit, log)
	case lines[len(lines)-1].Type != "last-prompt" || lines[len(lines)-1].Legion == nil:
		t.Fatalf("the file's last line is %+v, want Legion's last-prompt row", lines[len(lines)-1])
	}
}

// requireDone fails t unless the journal of r holds one done repair, naming rows among the rows it
// wrote.
func requireDone(t *testing.T, r *rig, rows ...string) {
	t.Helper()
	done := r.journalOf(repairDoneKind)
	if len(done) != 1 {
		t.Fatalf("the journal holds done repairs %+v, want one; the bridge logged:\n%s", done, r.log)
	}
	for _, row := range rows {
		if !slices.Contains(done[0].Rows, row) {
			t.Fatalf("the done repair names rows %q, want %s among them", done[0].Rows, row)
		}
	}
}

// A failed write lost a turn's rows while Claude Code lived, its closing row, which Claude Code never
// shows on its stdout, among them, and the row of a later Send landed 30s after the turn's answer,
// naming that closing row as its parent; Claude Code then wrote a last-prompt row naming the later
// Send. Claude Code's resume goes on past a missing parent only to a row at most 5s before it, so
// past the later Send it would hold none of the repaired rows. The start writes the turn back and,
// after it, one gap row before the later Send, labelled as Legion's under a uuid of Legion's own:
// a system row of subtype informational resting on the repaired answer, the row the step back would
// find with no limit in time, 1ms before the later Send. It writes no last-prompt row: Claude Code
// resumes from the later Send already.
func TestAStartWritesAGapRowBeforeALaterRowWhoseParentNoSourceKeeps(t *testing.T) {
	restored := claudeRow(repairParent, "") + laterSendRow(laterPastStep) + claudeLastPrompt(laterSend)
	r := lostRig(t, nil, observedSeed(t), func(config string) { writeRestored(t, restoredTranscript(config), restored) })
	started := startedOn(r)
	want := append([]string{repairParent + " - -", laterSend + " " + neverPrinted + " -"}, startedOnTurn...)
	want = append(want, gapRowID(laterSend)+" "+observedAnswer+" -")
	if !slices.Equal(started, want) {
		t.Fatalf("Claude Code started on rows %q, want %q; the bridge logged:\n%s", started, want, r.log)
	}
	repairedTurn(t, lostRowsAt(t, rigTranscript(r)), 2, r.log.String())
	lines := linesAt(t, rigTranscript(r))
	requireGapRow(t, lines, observedAnswer, r.log.String())
	if last := lines[len(lines)-1]; last.UUID != gapRowID(laterSend) {
		t.Fatalf("the file's last line is %+v, want the gap row after the repaired rows", last)
	}
	if rows := leafLines(lines); len(rows) != 0 {
		t.Fatalf("the start wrote last-prompt rows %+v, though Claude Code's own names the later Send", rows)
	}
	requireDone(t, r, dispatchUUID, observedAnswer, gapRowID(laterSend))
}

// Where the later Send's row lands 4.8s after the turn's answer, Claude Code's resume steps from it
// to the repaired answer by itself: the start writes the turn back, and neither a gap row nor a
// last-prompt row, Claude Code's own naming the later Send.
func TestAStartWritesNoGapRowWhereClaudeCodesStepReachesTheRepairedRows(t *testing.T) {
	restored := claudeRow(repairParent, "") + laterSendRow(laterWithinStep) + claudeLastPrompt(laterSend)
	r := lostRig(t, nil, observedSeed(t), func(config string) { writeRestored(t, restoredTranscript(config), restored) })
	want := append([]string{repairParent + " - -", laterSend + " " + neverPrinted + " -"}, startedOnTurn...)
	if started := startedOn(r); !slices.Equal(started, want) {
		t.Fatalf("Claude Code started on rows %q, want %q; the bridge logged:\n%s", started, want, r.log)
	}
	repairedTurn(t, lostRowsAt(t, rigTranscript(r)), 2, r.log.String())
	lines := linesAt(t, rigTranscript(r))
	if gaps, leaves := gapLines(lines), leafLines(lines); len(gaps) != 0 || len(leaves) != 0 {
		t.Fatalf("the start wrote gap rows %+v and last-prompt rows %+v, though Claude Code's resume steps to the repaired answer 4.8s before the later Send; the bridge logged:\n%s", gaps, leaves, r.log)
	}
	requireDone(t, r, dispatchUUID, observedAnswer)
}

// Claude Code resumes from its last last-prompt row's leaf, moved on to the file's last row where
// that row descends from it by parent, and writes such a row only as it writes the session's
// metadata. Where the last one names a row before the lost turn and no later row comes after it,
// the repaired rows descend from it, and Claude Code resumes from them: the start writes no
// last-prompt row. Where a later Send's row names a missing parent, it descends from no row the
// leaf rule follows, and Claude Code would resume from the repaired answer and drop the later Send:
// the start writes one last-prompt row, labelled as Legion's, naming the later Send, as the file's
// last line, after the gap row where the later Send came 30s after. With no last-prompt row
// Claude Code resumes from the file's last row, where the repair writes, and the start writes one
// too.
func TestTheStartWritesALastPromptRowOnlyWhereClaudeCodeWouldResumeBeforeTheLaterSend(t *testing.T) {
	for _, row := range []struct {
		name, restored string
		leaf, gap      bool
	}{
		{name: "a stale last-prompt row and no later row", restored: claudeRow(repairParent, "") + claudeLastPrompt(repairParent)},
		{name: "a stale last-prompt row and a later row 4.8s after", restored: claudeRow(repairParent, "") + claudeLastPrompt(repairParent) + laterSendRow(laterWithinStep), leaf: true},
		{name: "a stale last-prompt row and a later row 30s after", restored: claudeRow(repairParent, "") + claudeLastPrompt(repairParent) + laterSendRow(laterPastStep), leaf: true, gap: true},
		{name: "no last-prompt row and a later row 30s after", restored: claudeRow(repairParent, "") + laterSendRow(laterPastStep), leaf: true, gap: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := lostRig(t, nil, observedSeed(t), func(config string) { writeRestored(t, restoredTranscript(config), row.restored) })
			startedOn(r)
			restoredRows := 1
			if row.leaf {
				restoredRows = 2
			}
			repairedTurn(t, lostRowsAt(t, rigTranscript(r)), restoredRows, r.log.String())
			lines := linesAt(t, rigTranscript(r))
			if row.leaf {
				requireLeafRow(t, lines, laterSend, false, r.log.String())
			} else if rows := leafLines(lines); len(rows) != 0 {
				t.Fatalf("the start wrote last-prompt rows %+v, though Claude Code resumes from the repaired answer; the bridge logged:\n%s", rows, r.log)
			}
			if row.gap {
				requireGapRow(t, lines, observedAnswer, r.log.String())
			} else if gaps := gapLines(lines); len(gaps) != 0 {
				t.Fatalf("the start wrote gap rows %+v; the bridge logged:\n%s", gaps, r.log)
			}
			requireDone(t, r, dispatchUUID, observedAnswer)
		})
	}
}

// claudeWithdrawn is the last-prompt row Claude Code writes that names no row, explicitly: where it
// ends the file, Claude Code takes the next Send in a fresh conversation, as after a person's clear.
const claudeWithdrawn = `{"type":"last-prompt","leafUuid":null,"explicit":true,"sessionId":"` + sessionID + `"}` + "\n"

// timelessSendRow is Claude Code's user row of the later Send with no parent and no time that
// parses.
const timelessSendRow = `{"parentUuid":null,"isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
	`","gitBranch":"main","type":"user","message":{"role":"user","content":[{"type":"text","text":"the later Send"}]},"uuid":"` + laterSend + `","timestamp":""}` + "\n"

// Where Claude Code's resume of the restored file holds no conversation, the start writes the turn
// back and leaves that as it is. A file that ends with Claude Code's last-prompt row naming no row
// starts a fresh conversation, as after a person's own clear: the start writes no gap row and no
// last-prompt row naming a row, and after the turn, whose rows would end that clear, Legion's
// last-prompt row naming none. A start whose write a crash cut after the turn's answer, before that
// row, leaves the next start to finish the repair: judged without the turn it finds there, the file
// before the repair resumes no earlier row, so that start writes the same row; one that judged the
// file with the turn in it would find the clear ended, write no such row, and leave Claude Code to
// resume the conversation from before the person's clear. A file whose resume exits, as where the
// row Claude Code would resume from has no time, whether its parent is missing or it has none, gets
// no row a resume reads: no gap row and no last-prompt row.
func TestTheStartLeavesAResumeThatHoldsNoConversation(t *testing.T) {
	for _, row := range []struct {
		name, restored string
		restoredRows   int
		want           resumeOutcome
		cut            bool
	}{
		{"a fresh conversation", claudeRow(repairParent, "") + claudeWithdrawn, 1, resumesEmpty, false},
		{"a fresh conversation, the repair write cut after the answer", claudeRow(repairParent, "") + claudeWithdrawn, 1, resumesEmpty, true},
		{"an exit from a row with no time whose parent is missing", claudeRow(repairParent, "") + laterSendRow("") + claudeLastPrompt(laterSend), 2, resumeExits, false},
		{"an exit from a row with no time and no parent", claudeRow(repairParent, "") + timelessSendRow + claudeLastPrompt(laterSend), 2, resumeExits, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := lostRig(t, nil, observedSeed(t), func(config string) { writeRestored(t, restoredTranscript(config), row.restored) })
			startedOn(r)
			repairedTurn(t, lostRowsAt(t, rigTranscript(r)), row.restoredRows, r.log.String())
			done := []string{dispatchUUID, observedAnswer}
			if row.cut {
				r, done = finishingStart(t, cutAfterAnswer(t, r), turnRows...), nil
			}
			lines := linesAt(t, rigTranscript(r))
			if gaps := gapLines(lines); len(gaps) != 0 {
				t.Fatalf("the start wrote gap rows %+v; the bridge logged:\n%s", gaps, r.log)
			}
			leaves := leafLines(lines)
			switch last := lines[len(lines)-1]; row.want {
			case resumesEmpty:
				if len(leaves) != 1 || leaves[0].LeafUUID != "" || !leaves[0].Explicit || last.Type != "last-prompt" || last.Legion == nil {
					t.Fatalf("the start wrote last-prompt rows %+v, want one of Legion's naming no row, explicitly, as the file's last line; the bridge logged:\n%s", leaves, r.log)
				}
			case resumeExits:
				if len(leaves) != 0 {
					t.Fatalf("the start wrote last-prompt rows %+v, though Claude Code's resume exits; the bridge logged:\n%s", leaves, r.log)
				}
			}
			data, err := os.ReadFile(rigTranscript(r))
			if err != nil {
				t.Fatal(err)
			}
			if leaf, got := resumeOf(t, string(data)).leaf(); got != row.want {
				t.Fatalf("a resume of the repaired file resumes from %q with outcome %d, want %d; the bridge logged:\n%s", leaf, got, row.want, r.log)
			}
			requireDone(t, r, done...)
		})
	}
}

// Claude Code's own closing row of a turn, neverPrinted here, names a parent the transcript lacks and
// holds no time, and the later Send rests on it: Claude Code's resume walks from the later Send to
// that row and stops there, since it steps back from no row with no time. The later Send is newer
// than the turn the start writes back, so the start writes the turn and nothing that changes that
// resume: no gap row before the row with no time, which no step could reach, and no last-prompt
// row, which would drop the later Send.
func TestTheStartLeavesAResumeThatStopsAtARowWithNoTime(t *testing.T) {
	timeless := `{"parentUuid":"f9000000-0000-4000-8000-000000000001","isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","gitBranch":"main","type":"system","subtype":"stop_hook_summary","uuid":"` + neverPrinted + `","timestamp":""}` + "\n"
	restored := claudeRow(repairParent, "") + timeless + laterSendRow(laterPastStep) + claudeLastPrompt(laterSend)
	r := lostRig(t, nil, observedSeed(t), func(config string) { writeRestored(t, restoredTranscript(config), restored) })
	startedOn(r)
	repairedTurn(t, lostRowsAt(t, rigTranscript(r)), 3, r.log.String())
	lines := linesAt(t, rigTranscript(r))
	if gaps, leaves := gapLines(lines), leafLines(lines); len(gaps) != 0 || len(leaves) != 0 {
		t.Fatalf("the start wrote gap rows %+v and last-prompt rows %+v; the bridge logged:\n%s", gaps, leaves, r.log)
	}
	data, err := os.ReadFile(rigTranscript(r))
	if err != nil {
		t.Fatal(err)
	}
	resume := resumeOf(t, string(data))
	leaf, outcome := resume.leaf()
	if held := resume.walk(leaf); outcome != resumesRows || !slices.Equal(held, []string{laterSend, neverPrinted}) {
		t.Fatalf("a resume of the repaired file resumes from %q holding %q with outcome %d, want the later Send down to row %s, which has no time; the bridge logged:\n%s", leaf, held, outcome, neverPrinted, r.log)
	}
	requireDone(t, r, dispatchUUID, observedAnswer)
}

// Claude Code's resume of the restored file as it stands can exit where the turn the start writes
// back ends that exit: the row with no time it would resume from, the turn's own parent or Claude
// Code's answer below a later Send whose parent no source keeps, is no longer the file's last row
// once the turn is written after it, and Claude Code resumes from the turn's answer instead. The
// start judges the exit on the file with the turn, so it writes what that resume needs, as for any
// resume: nothing more where the turn rests on the row with no time; past the later Send, the gap
// row before it and Legion's last-prompt row naming it, the newest row whose resume holds the turn.
// It logs no exit and records the repair done. A start that judged the file without the turn would
// log an exit in both and write neither row; past the later Send, its reread, judging the file the
// same way, would record the repair done with a resume from the turn's answer that drops the later
// Send.
func TestTheStartJudgesAnExitWithTheTurnItWritesBack(t *testing.T) {
	timelessParent := `{"parentUuid":null,"isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","gitBranch":"main","type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"an earlier answer"}]},"uuid":"` + repairParent + `"}` + "\n"
	timelessAnswer := `{"parentUuid":"` + laterSend + `","isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","gitBranch":"main","type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"an answer to the later Send"}]},"uuid":"f9000000-0000-4000-8000-000000000003"}` + "\n"
	for _, row := range []struct {
		name, restored string
		restoredRows   int
		leaf           string
	}{
		{"the turn rests on the row with no time", timelessParent, 1, ""},
		{"the turn is written back past a later Send", claudeRow(repairParent, "") + laterSendRow(laterPastStep) + timelessAnswer, 3, laterSend},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := lostRig(t, nil, observedSeed(t), func(config string) { writeRestored(t, restoredTranscript(config), row.restored) })
			startedOn(r)
			repairedTurn(t, lostRowsAt(t, rigTranscript(r)), row.restoredRows, r.log.String())
			lines := linesAt(t, rigTranscript(r))
			if row.leaf == "" {
				if gaps, leaves := gapLines(lines), leafLines(lines); len(gaps) != 0 || len(leaves) != 0 {
					t.Fatalf("the start wrote gap rows %+v and last-prompt rows %+v; the bridge logged:\n%s", gaps, leaves, r.log)
				}
			} else {
				requireGapRow(t, lines, observedAnswer, r.log.String())
				requireLeafRow(t, lines, row.leaf, false, r.log.String())
			}
			requireDone(t, r, dispatchUUID, observedAnswer)
			if strings.Contains(r.log.String(), "finds no conversation and exits") {
				t.Fatalf("the bridge logged an exit of Claude Code's resume, which resumes the repaired file:\n%s", r.log)
			}
			data, err := os.ReadFile(rigTranscript(r))
			if err != nil {
				t.Fatal(err)
			}
			want := cmpOr(row.leaf, observedAnswer)
			if leaf, outcome := resumeOf(t, string(data)).leaf(); leaf != want || outcome != resumesRows {
				t.Fatalf("a resume of the repaired file resumes from %q with outcome %d, want %s; the bridge logged:\n%s", leaf, outcome, want, r.log)
			}
		})
	}
}

// A newer conversation of Claude Code's own after a lost turn: a question with no parent and its
// answer, the file's last rows. Their first 24 characters differ from every observed row's.
const (
	newerQuestion = "f9000000-0000-4000-8000-000000000004"
	newerAnswer   = "f9000000-0000-4000-8000-000000000002"
	newerRows     = `{"parentUuid":null,"isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","gitBranch":"main","type":"user","message":{"role":"user","content":[{"type":"text","text":"a newer question"}]},"uuid":"` + newerQuestion +
		`","timestamp":"` + laterPastStep + `"}` + "\n" +
		`{"parentUuid":"` + newerQuestion + `","isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","gitBranch":"main","type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"a newer answer"}]},"uuid":"` + newerAnswer +
		`","timestamp":"2026-12-16T10:00:33.100Z"}` + "\n"
)

// cutAfterAnswer is the transcript the start r left, cut after the line of the answer it wrote
// back, as a crash before the write's sync or a full disk cuts a repair's write short.
func cutAfterAnswer(t *testing.T, r *rig) string {
	t.Helper()
	written, err := os.ReadFile(rigTranscript(r))
	if err != nil {
		t.Fatal(err)
	}
	at := bytes.Index(written, []byte(`"uuid":"`+observedAnswer+`"`))
	end := bytes.IndexByte(written[max(at, 0):], '\n')
	if at < 0 || end < 0 {
		t.Fatalf("the start wrote no whole line of the answer to cut after:\n%s\nthe bridge logged:\n%s", written, r.log)
	}
	return string(written[:at+end+1])
}

// turnRows is the uuid of each row of the turn the repair writes back, in order.
var turnRows = []string{dispatchUUID, observedCall, observedResult, observedAnswer}

// finishingStart runs the next start on restored, the transcript a cut write left, from the journal
// of the turn with the repair of rows owed, and waits for Claude Code to start.
func finishingStart(t *testing.T, restored string, rows ...string) *rig {
	t.Helper()
	owed := rawRecord{"kind": repairOwedKind, "rows": rows}
	r := lostRig(t, nil, append(observedSeed(t), owed), func(config string) {
		owed["path"] = restoredTranscript(config)
		writeRestored(t, restoredTranscript(config), restored)
	})
	startedOn(r)
	return r
}

// Claude Code's later Send rests on the answer the start writes back, and a newer conversation of
// Claude Code's own ends the file. Claude Code resumes from a file's last row, moved on only to its
// newest descendant, never to a newer row off its chain, so the file as it stands, and as it would
// stand had no row been lost, the turn in its place before the newer conversation, resumes from the
// newer answer (claude-resume-leaf.json, measured on 2.1.310 and 2.1.311). Written back after the
// newer conversation, the answer is the file's last row, and Claude Code would resume the turn's
// branch instead: from the later Send where its time parses, from the answer where it has none, and
// nowhere where its time is empty or does not parse, as the pass below the last row takes it then.
// So the start writes the turn and Legion's last-prompt row naming the newer answer, and records
// the repair done: Claude Code resumes as it would have had no row been lost. A start whose write a
// crash cut after the answer, before that row, leaves the next start to finish the repair the same
// way, judging the file before the repair without the turn it finds there.
func TestTheStartResumesWhatTheFileWouldHoldHadNoRowBeenLost(t *testing.T) {
	for _, row := range []struct {
		name, time string
		timed, cut bool
	}{
		{"a later Send whose time parses", laterWithinStep, true, false},
		{"a later Send with no time", "", false, false},
		{"a later Send with an empty time", "", true, false},
		{"a later Send whose time does not parse", "not-a-time", true, false},
		{"a later Send with an empty time, the repair write cut after the answer", "", true, true},
		{"a later Send whose time does not parse, the repair write cut after the answer", "not-a-time", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			later := `{"parentUuid":"` + observedAnswer + `","isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
				`","gitBranch":"main","type":"user","message":{"role":"user","content":[{"type":"text","text":"the later Send"}]},"uuid":"` + laterSend + `"`
			if row.timed {
				later += `,"timestamp":"` + row.time + `"`
			}
			restored := claudeRow(repairParent, "") + later + "}\n" + newerRows
			if leaf, outcome := resumeOf(t, restored).leaf(); leaf != newerAnswer || outcome != resumesRows {
				t.Fatalf("a resume of the restored file resumes from %q with outcome %d, want the newer answer, %s", leaf, outcome, newerAnswer)
			}
			r := lostRig(t, nil, observedSeed(t), func(config string) { writeRestored(t, restoredTranscript(config), restored) })
			startedOn(r)
			repairedTurn(t, lostRowsAt(t, rigTranscript(r)), 4, r.log.String())
			done := []string{dispatchUUID, observedAnswer}
			if row.cut {
				r, done = finishingStart(t, cutAfterAnswer(t, r), turnRows...), nil
			}
			data, err := os.ReadFile(rigTranscript(r))
			if err != nil {
				t.Fatal(err)
			}
			if leaf, outcome := resumeOf(t, string(data)).leaf(); leaf != newerAnswer || outcome != resumesRows {
				t.Fatalf("a resume of the repaired file resumes from %q with outcome %d, want the newer answer, %s; the bridge logged:\n%s", leaf, outcome, newerAnswer, r.log)
			}
			lines := linesAt(t, rigTranscript(r))
			if gaps := gapLines(lines); len(gaps) != 0 {
				t.Fatalf("the start wrote gap rows %+v; the bridge logged:\n%s", gaps, r.log)
			}
			requireLeafRow(t, lines, newerAnswer, false, r.log.String())
			requireDone(t, r, done...)
		})
	}
}

// An older conversation of Claude Code's own after the lost turn's parent: a question with no
// parent and its answer, older than the turn. Their first 24 characters differ from every observed
// row's.
const (
	olderQuestion = "f9000000-0000-4000-8000-000000000005"
	olderAnswer   = "f9000000-0000-4000-8000-000000000006"
	olderRows     = `{"parentUuid":null,"isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","gitBranch":"main","type":"user","message":{"role":"user","content":[{"type":"text","text":"an older question"}]},"uuid":"` + olderQuestion +
		`","timestamp":"2026-12-16T09:30:00.000Z"}` + "\n" +
		`{"parentUuid":"` + olderQuestion + `","isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","gitBranch":"main","type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"an older answer"}]},"uuid":"` + olderAnswer +
		`","timestamp":"2026-12-16T09:30:00.100Z"}` + "\n"
)

// A later Send whose time does not parse rests on the answer the start writes back, and stands in
// the file before the turn's parent, which an older conversation of Claude Code's own ends. Claude
// Code writes no Send before its turn's parent, so no other input reaches this rule. The file as it
// stands resumes from the older answer, its last row: the pass below the last row finds no row,
// though the later Send's time, as a string, ranks newest. Had no row been lost, the turn would
// stand last in the file, after the older conversation, which is older than the turn, and Claude
// Code would exit, as the pass below the turn's answer takes the later Send. The repaired file
// would exit the same way, so the start names the row the file resumed from before the repair,
// the older answer, in Legion's last-prompt row, and records the repair done: the resume is the one
// the file had, and the repair moves nobody into an exit. A start whose write a crash cut after the
// answer, before that row, leaves the next start to finish the repair the same way.
func TestTheStartKeepsTheResumeTheFileHadWhereTheNeverLostFileWouldExit(t *testing.T) {
	later := `{"parentUuid":"` + observedAnswer + `","isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","gitBranch":"main","type":"user","message":{"role":"user","content":[{"type":"text","text":"the later Send"}]},"uuid":"` + laterSend +
		`","timestamp":"not-a-time"}` + "\n"
	restored := later + claudeRow(repairParent, "") + olderRows
	if leaf, outcome := resumeOf(t, restored).leaf(); leaf != olderAnswer || outcome != resumesRows {
		t.Fatalf("a resume of the restored file resumes from %q with outcome %d, want the older answer, %s", leaf, outcome, olderAnswer)
	}
	for _, row := range []struct {
		name string
		cut  bool
	}{
		{"a whole repair write", false},
		{"the repair write cut after the answer", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := lostRig(t, nil, observedSeed(t), func(config string) { writeRestored(t, restoredTranscript(config), restored) })
			startedOn(r)
			repairedTurn(t, lostRowsAt(t, rigTranscript(r)), 4, r.log.String())
			done := []string{dispatchUUID, observedAnswer}
			if row.cut {
				r, done = finishingStart(t, cutAfterAnswer(t, r), turnRows...), nil
			}
			lines := linesAt(t, rigTranscript(r))
			if gaps := gapLines(lines); len(gaps) != 0 {
				t.Fatalf("the start wrote gap rows %+v; the bridge logged:\n%s", gaps, r.log)
			}
			requireLeafRow(t, lines, olderAnswer, false, r.log.String())
			requireDone(t, r, done...)
			data, err := os.ReadFile(rigTranscript(r))
			if err != nil {
				t.Fatal(err)
			}
			if leaf, outcome := resumeOf(t, string(data)).leaf(); leaf != olderAnswer || outcome != resumesRows {
				t.Fatalf("a resume of the repaired file resumes from %q with outcome %d, want the older answer, %s; the bridge logged:\n%s", leaf, outcome, olderAnswer, r.log)
			}
		})
	}
}

// Claude Code's last-prompt row names the turn's parent, written before the turn as Claude Code
// writes the session's metadata, and a later Send resting on the turn's answer and a newer
// conversation of Claude Code's own follow. Claude Code moves a last-prompt row's leaf on to the
// file's last row only where that row rests on it, so the file as it stands, and as it would stand
// had no row been lost, resumes from the turn's parent: the newer answer, their last row, rests on
// no row before it (claude-resume-leaf.json, measured on 2.1.310 and 2.1.311). Written back after
// the newer conversation, the turn's answer is the file's last row and rests on the parent, so
// Claude Code would resume the turn, and a last-prompt row naming the parent would change nothing.
// So the start writes the turn and Legion's last-prompt row naming the parent, explicit, which
// Claude Code resumes from as named, and records the repair done: Claude Code resumes as it would
// have had no row been lost.
func TestTheStartWritesAnExplicitLastPromptRowWhereClaudeCodeWouldMovePastIt(t *testing.T) {
	later := `{"parentUuid":"` + observedAnswer + `","isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","gitBranch":"main","type":"user","message":{"role":"user","content":[{"type":"text","text":"the later Send"}]},"uuid":"` + laterSend +
		`","timestamp":"` + laterWithinStep + `"}` + "\n"
	restored := claudeRow(repairParent, "") + claudeLastPrompt(repairParent) + later + newerRows
	if leaf, outcome := resumeOf(t, restored).leaf(); leaf != repairParent || outcome != resumesRows {
		t.Fatalf("a resume of the restored file resumes from %q with outcome %d, want the turn's parent, %s", leaf, outcome, repairParent)
	}
	r := lostRig(t, nil, observedSeed(t), func(config string) { writeRestored(t, restoredTranscript(config), restored) })
	startedOn(r)
	repairedTurn(t, lostRowsAt(t, rigTranscript(r)), 4, r.log.String())
	lines := linesAt(t, rigTranscript(r))
	if gaps := gapLines(lines); len(gaps) != 0 {
		t.Fatalf("the start wrote gap rows %+v; the bridge logged:\n%s", gaps, r.log)
	}
	requireLeafRow(t, lines, repairParent, true, r.log.String())
	requireDone(t, r, dispatchUUID, observedAnswer)
	data, err := os.ReadFile(rigTranscript(r))
	if err != nil {
		t.Fatal(err)
	}
	if leaf, outcome := resumeOf(t, string(data)).leaf(); leaf != repairParent || outcome != resumesRows {
		t.Fatalf("a resume of the repaired file resumes from %q with outcome %d, want the turn's parent, %s; the bridge logged:\n%s", leaf, outcome, repairParent, r.log)
	}
}

// An earlier repair wrote back a turn lost below a newer conversation of Claude Code's own, whose
// answer, the turn's parent here, it named in Legion's last-prompt row. Claude Code then resumed
// from that answer, wrote its own last-prompt row naming it with the session's metadata, and took
// the turn a later failed write lost, a later Send resting on that turn's answer, and another
// newer conversation. The earlier repair is recorded done, or its record stayed owed, as where its
// read back failed, and Claude Code started all the same. As in the file without the earlier
// repair, the file as it stands, and as it would stand had no row been lost, resumes from the
// turn's parent, while the turn written back after the newer conversation would move the resume
// onto the turn. The earlier repair's row naming the parent no longer decides Claude Code's resume,
// whether that repair is done or this start finishes it. So the start writes its own last-prompt
// row naming the parent, explicit, after the earlier one, and records the repair done, the earlier
// rows with it where they were owed, and Claude Code resumes as it would have had no row been lost.
func TestASecondRepairWritesItsOwnLastPromptRowWhereAnEarlierRepairNamedTheSameRow(t *testing.T) {
	const (
		earlierParent = "e1000000-0000-4000-8000-000000000001"
		earlierSend   = "e1000000-0000-4000-8000-000000000002"
		earlierAnswer = "e1000000-0000-4000-8000-000000000003"
	)
	line := func(kind, uuid, parent, at, label string) string {
		p := "null"
		if parent != "" {
			p = `"` + parent + `"`
		}
		return `{"parentUuid":` + p + `,"isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
			`","gitBranch":"main","type":"` + kind + `","message":{"role":"` + kind + `","content":[{"type":"text","text":"an earlier turn"}]},"uuid":"` + uuid +
			`","timestamp":"` + at + `"` + label + "}\n"
	}
	earlier := line("assistant", earlierParent, "", "2026-12-16T08:58:00.000Z", "") +
		claudeRow(repairParent, "") +
		line("user", earlierSend, earlierParent, "2026-12-16T08:59:00.000Z", `,"legion":{"repair":"lost_row","parent":"observed","row":"echo"}`) +
		line("assistant", earlierAnswer, earlierSend, "2026-12-16T08:59:01.000Z", `,"legion":{"repair":"lost_row","parent":"observed","row":"assistant"}`) +
		`{"type":"last-prompt","leafUuid":"` + repairParent + `","sessionId":"` + sessionID + `","legion":{"repair":"leaf"}}` + "\n"
	later := `{"parentUuid":"` + observedAnswer + `","isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","gitBranch":"main","type":"user","message":{"role":"user","content":[{"type":"text","text":"the later Send"}]},"uuid":"` + laterSend +
		`","timestamp":"` + laterWithinStep + `"}` + "\n"
	restored := earlier + claudeLastPrompt(repairParent) + later + newerRows
	if leaf, outcome := resumeOf(t, restored).leaf(); leaf != repairParent || outcome != resumesRows {
		t.Fatalf("a resume of the restored file resumes from %q with outcome %d, want the turn's parent, %s", leaf, outcome, repairParent)
	}
	for _, row := range []struct {
		name string
		owed bool
	}{
		{"the earlier repair done", false},
		{"the earlier repair still owed", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, done := observedSeed(t), []string{dispatchUUID, observedAnswer}
			owed := rawRecord{"kind": repairOwedKind, "rows": []string{earlierSend, earlierAnswer}}
			if row.owed {
				seed, done = append(seed, owed), append(done, earlierSend, earlierAnswer)
			}
			r := lostRig(t, nil, seed, func(config string) {
				owed["path"] = restoredTranscript(config)
				writeRestored(t, restoredTranscript(config), restored)
			})
			startedOn(r)
			repairedTurn(t, lostRowsAt(t, rigTranscript(r)), 7, r.log.String())
			lines := linesAt(t, rigTranscript(r))
			leaves, last := leafLines(lines), lines[len(lines)-1]
			switch {
			case len(leaves) != 2 || leaves[0].LeafUUID != repairParent || leaves[0].Explicit:
				t.Fatalf("the transcript holds Legion's last-prompt rows %+v, want the earlier repair's naming %s and the start's own after it; the bridge logged:\n%s", leaves, repairParent, r.log)
			case leaves[1].LeafUUID != repairParent || !leaves[1].Explicit || last.Type != "last-prompt" || last.Legion == nil:
				t.Fatalf("the start's last-prompt row is %+v, and the file's last line %+v, want an explicit row naming %s as the file's last line; the bridge logged:\n%s", leaves[1], last, repairParent, r.log)
			}
			requireDone(t, r, done...)
			data, err := os.ReadFile(rigTranscript(r))
			if err != nil {
				t.Fatal(err)
			}
			if leaf, outcome := resumeOf(t, string(data)).leaf(); leaf != repairParent || outcome != resumesRows {
				t.Fatalf("a resume of the repaired file resumes from %q with outcome %d, want the turn's parent, %s; the bridge logged:\n%s", leaf, outcome, repairParent, r.log)
			}
		})
	}
}

// A start of a bridge before the explicit leaf row wrote the turn back, after Claude Code's own
// last-prompt row naming the turn's parent, a later Send and a newer conversation, and its plain
// last-prompt row naming the parent, and the repair's record stayed owed. That row is the file's
// last last-prompt row with no main row after it, yet Claude Code moves its leaf on to the turn's
// answer, the file's last row, which rests on the parent, so the row decides no resume. The next
// start finishes the repair: it writes an explicit last-prompt row naming the parent after the
// plain one, records the repair done, and Claude Code resumes from the parent, as it would have
// had no row been lost.
func TestAStartFinishingARepairWritesItsLeafRowWhereAnOlderPlainOneDecidesNoResume(t *testing.T) {
	later := `{"parentUuid":"` + observedAnswer + `","isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","gitBranch":"main","type":"user","message":{"role":"user","content":[{"type":"text","text":"the later Send"}]},"uuid":"` + laterSend +
		`","timestamp":"` + laterWithinStep + `"}` + "\n"
	first := lostRig(t, nil, observedSeed(t), func(config string) {
		writeRestored(t, restoredTranscript(config), claudeRow(repairParent, "")+claudeLastPrompt(repairParent)+later+newerRows)
	})
	startedOn(first)
	written, err := os.ReadFile(rigTranscript(first))
	if err != nil {
		t.Fatal(err)
	}
	body := bytes.TrimSuffix(written, []byte("\n"))
	cut := bytes.LastIndexByte(body, '\n') + 1
	if leaf := (transcriptLine{}); json.Unmarshal(body[cut:], &leaf) != nil || leaf.Type != "last-prompt" || leaf.Legion == nil || !leaf.Explicit {
		t.Fatalf("the first start's last line is %s, want its explicit last-prompt row; the bridge logged:\n%s", body[cut:], first.log)
	}
	plain := `{"type":"last-prompt","leafUuid":"` + repairParent + `","sessionId":"` + sessionID + `","legion":{"repair":"leaf"}}` + "\n"
	restored := string(written[:cut]) + plain
	if leaf, outcome := resumeOf(t, restored).leaf(); leaf != observedAnswer || outcome != resumesRows {
		t.Fatalf("a resume of the file with the plain row resumes from %q with outcome %d, want the turn's answer, %s", leaf, outcome, observedAnswer)
	}
	r := finishingStart(t, restored, turnRows...)
	lines := linesAt(t, rigTranscript(r))
	leaves, last := leafLines(lines), lines[len(lines)-1]
	switch {
	case len(leaves) != 2 || leaves[0].LeafUUID != repairParent || leaves[0].Explicit:
		t.Fatalf("the transcript holds Legion's last-prompt rows %+v, want the plain one naming %s and the start's own after it; the bridge logged:\n%s", leaves, repairParent, r.log)
	case leaves[1].LeafUUID != repairParent || !leaves[1].Explicit || last.Type != "last-prompt" || last.Legion == nil:
		t.Fatalf("the start's last-prompt row is %+v, and the file's last line %+v, want an explicit row naming %s as the file's last line; the bridge logged:\n%s", leaves[1], last, repairParent, r.log)
	}
	requireDone(t, r)
	data, err := os.ReadFile(rigTranscript(r))
	if err != nil {
		t.Fatal(err)
	}
	if leaf, outcome := resumeOf(t, string(data)).leaf(); leaf != repairParent || outcome != resumesRows {
		t.Fatalf("a resume of the repaired file resumes from %q with outcome %d, want the turn's parent, %s; the bridge logged:\n%s", leaf, outcome, repairParent, r.log)
	}
}

// A crash after the start wrote the turn back with its gap row or its last-prompt row, before the
// repair's record was durable, or within the gap row, leaves the next start to finish the repair
// from the file: it writes no row the file holds again, writes the gap row cut short whole on a
// line of its own, once, writes no second last-prompt row, and records the repair done.
func TestTheGapRowAndTheLastPromptRowAreWrittenOnceAcrossARepeat(t *testing.T) {
	gapped := claudeRow(repairParent, "") + laterSendRow(laterPastStep) + claudeLastPrompt(laterSend)
	stale := claudeRow(repairParent, "") + claudeLastPrompt(repairParent) + laterSendRow(laterWithinStep)
	for _, row := range []struct {
		name, restored string
		gap, cut       bool
	}{
		{name: "the gap row written and the repair's record not", restored: gapped, gap: true},
		{name: "the gap row cut short", restored: gapped, gap: true, cut: true},
		{name: "the last-prompt row written and the repair's record not", restored: stale},
	} {
		t.Run(row.name, func(t *testing.T) {
			first := lostRig(t, nil, observedSeed(t), func(config string) { writeRestored(t, restoredTranscript(config), row.restored) })
			startedOn(first)
			written, err := os.ReadFile(rigTranscript(first))
			if err != nil {
				t.Fatal(err)
			}
			due := slices.Clone(turnRows)
			if row.gap {
				due = append(due, gapRowID(laterSend))
			}
			if row.cut {
				at := bytes.Index(written, []byte(`"uuid":"`+gapRowID(laterSend)+`"`))
				if at < 0 {
					t.Fatalf("the first start wrote no gap row to cut:\n%s\nthe bridge logged:\n%s", written, first.log)
				}
				written = written[:bytes.LastIndexByte(written[:at], '\n')+40]
			}
			second := finishingStart(t, string(written), due...)
			again, err := os.ReadFile(rigTranscript(second))
			if err != nil {
				t.Fatal(err)
			}
			if !row.cut && !bytes.Equal(again, written) {
				t.Fatalf("the next start changed the file:\n%s\nwant it as the first start left it:\n%s\nthe bridge logged:\n%s", again, written, second.log)
			}
			lines := linesAt(t, rigTranscript(second))
			want := []string{repairParent, laterSend, dispatchUUID, observedCall, observedResult, observedAnswer}
			if row.gap {
				want = append(want, gapRowID(laterSend))
			}
			var got []string
			for _, l := range lines {
				if l.UUID != "" {
					got = append(got, l.UUID)
				}
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("the transcript holds rows %q, want each of %q once; the bridge logged:\n%s", got, want, second.log)
			}
			if row.gap {
				requireGapRow(t, lines, observedAnswer, second.log.String())
			} else {
				requireLeafRow(t, lines, laterSend, false, second.log.String())
			}
			if wrote := strings.Contains(second.log.String(), "writes Legion's gap row"); wrote != row.cut {
				t.Fatalf("the next start wrote the gap row %t, want %t; the bridge logged:\n%s", wrote, row.cut, second.log)
			}
			if strings.Contains(second.log.String(), "lost rows into") || strings.Contains(second.log.String(), "writes Legion's last-prompt row") {
				t.Fatalf("the next start wrote a row the file holds again; the bridge logged:\n%s", second.log)
			}
			requireDone(t, second)
		})
	}
}

// Claude Code's resume rules as the bridge reads them (claudeResume), against transcripts in the
// shape a lost-row repair leaves: a first question and its answer, then a later Send whose parent no
// row holds, then a turn written back after them, LOST and REPAIRED, which the first answer is the
// parent of. Each is checked against the conversation Claude Code 2.1.310 and 2.1.311 resumed from
// the same file, which both resumed alike.
const (
	probeSession  = "0c3b6f6e-0000-4000-8000-000000000001"
	probeQuestion = "11111111-0000-4000-8000-000000000001"
	probeAnswer   = "11111111-0000-4000-8000-000000000002"
	probeLost     = "11111111-0000-4000-8000-000000000003"
	probeRepaired = "11111111-0000-4000-8000-000000000004"
	probeLater    = "11111111-0000-4000-8000-000000000005"
	probeAbsent   = "5f5f5f5f-0000-4000-8000-0000000000ff"
	probeGap      = "6a6a6a6a-0000-4000-8000-0000000000aa"
)

// probeNames names each row of the probe transcripts.
var probeNames = map[string]string{probeQuestion: "Q", probeAnswer: "A", probeLost: "LOST", probeRepaired: "REPAIRED", probeLater: "LATER"}

// probeLine is a row of the probe transcripts: of kind, uuid, after parent ("" for none), ms
// milliseconds after the first, with extra fields.
func probeLine(t *testing.T, kind, uuid, parent string, ms int, extra map[string]any) string {
	t.Helper()
	row := map[string]any{"type": kind, "uuid": uuid, "parentUuid": nil, "isSidechain": false, "sessionId": probeSession, "userType": "external", "cwd": "/work/repo",
		"timestamp": time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(ms) * time.Millisecond).Format("2006-01-02T15:04:05.000Z")}
	if parent != "" {
		row["parentUuid"] = parent
	}
	if kind == "user" || kind == "assistant" {
		row["message"] = map[string]any{"role": kind, "content": []map[string]string{{"type": "text", "text": probeNames[uuid]}}}
	}
	maps.Copy(row, extra)
	data, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + "\n"
}

// probeHead is the first question and its answer; probeLostTurn the turn a repair wrote back, LOST at
// 5000ms and REPAIRED at 5100ms; probeLaterAt the later Send at ms, after the absent row.
func probeHead(t *testing.T) string {
	return probeLine(t, "user", probeQuestion, "", 0, nil) + probeLine(t, "assistant", probeAnswer, probeQuestion, 100, nil)
}

func probeLostTurn(t *testing.T) string {
	label := func(row string) map[string]any {
		return map[string]any{"legion": map[string]string{"parent": "observed", "repair": "lost_row", "row": row}}
	}
	return probeLine(t, "user", probeLost, probeAnswer, 5000, label("echo")) + probeLine(t, "assistant", probeRepaired, probeLost, 5100, label("assistant"))
}

func probeLaterAt(t *testing.T, ms int) string {
	return probeLine(t, "user", probeLater, probeAbsent, ms, nil)
}

// probeLastPrompt is a last-prompt row naming leaf, explicit where set, labelled as Legion's leaf
// row where ours is set.
func probeLastPrompt(leaf string, explicit, ours bool) string {
	row := map[string]any{"type": "last-prompt", "lastPrompt": "words", "leafUuid": leaf, "sessionId": probeSession}
	if explicit {
		row["explicit"] = true
	}
	if ours {
		row["legion"] = map[string]string{"repair": "leaf"}
	}
	data, _ := json.Marshal(row)
	return string(data) + "\n"
}

// probeGapRow is a gap row of kind before the later Send at ms, after REPAIRED.
func probeGapRow(t *testing.T, kind string, ms int) string {
	label := map[string]any{"legion": map[string]string{"repair": "gap_row", "missing": probeAbsent}}
	switch kind {
	case "informational":
		maps.Copy(label, map[string]any{"subtype": "informational", "content": "gap", "level": "info", "isMeta": false})
		return probeLine(t, "system", probeGap, probeRepaired, ms-1, label)
	case "stop_hook_summary":
		maps.Copy(label, map[string]any{"subtype": "stop_hook_summary", "hookCount": 0, "hookErrors": []string{"gap"}, "hasOutput": false, "preventedContinuation": false, "level": "suggestion"})
		return probeLine(t, "system", probeGap, probeRepaired, ms-1, label)
	case "attachment":
		label["attachment"] = map[string]string{"type": "legion_gap", "content": "gap"}
		return probeLine(t, "attachment", probeGap, probeRepaired, ms-1, label)
	}
	label["content"] = "gap"
	return probeLine(t, "legion-gap", probeGap, probeRepaired, ms-1, label)
}

// resumeOf is the transcript of lines as the bridge reads Claude Code's resume of it.
func resumeOf(t *testing.T, lines string) *claudeResume {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := readTranscriptFileAt(path)
	if err != nil {
		t.Fatal(err)
	}
	return newClaudeResume(f, nil)
}

// resumedConversation is the user and assistant rows of c's resume, by names, in conversation
// order: the walk from Claude Code's leaf, reversed.
func resumedConversation(c *claudeResume, names map[string]string) []string {
	leaf, _ := c.leaf()
	held := c.walk(leaf)
	var rows []string
	for i := len(held) - 1; i >= 0; i-- {
		if r := c.rows[c.at[held[i]]]; r.Type == "user" || r.Type == "assistant" {
			rows = append(rows, cmpOr(names[held[i]], held[i]))
		}
	}
	return rows
}

// The leaf rule and the chain walk give the conversation Claude Code resumed from each transcript:
// the later Send 4.8s, 5s and 5.001s after REPAIRED with a last-prompt row naming it, and 4.8s
// after with none; 30s after with a gap row of each kind before it, and with a row of a type that
// is no message; and a last-prompt row older than the repaired turn, explicit or not, with no later
// Send, with one 4.8s after, and with one 30s after behind a gap row, then each with a last-prompt
// row of Legion's after the repaired turn.
func TestTheResumeRuleHoldsTheConversationClaudeCodeResumed(t *testing.T) {
	all := []string{"Q", "A", "LOST", "REPAIRED", "LATER"}
	repaired := []string{"Q", "A", "LOST", "REPAIRED"}
	later := []string{"LATER"}
	head, turn := probeHead(t), probeLostTurn(t)
	stale := probeLastPrompt(probeAnswer, false, false)
	for _, row := range []struct {
		name, lines string
		want        []string
	}{
		{"the later Send 4.8s after, named by a last-prompt row", head + probeLaterAt(t, 9900) + probeLastPrompt(probeLater, false, false) + turn, all},
		{"the later Send 5s after, named by a last-prompt row", head + probeLaterAt(t, 10100) + probeLastPrompt(probeLater, false, false) + turn, all},
		{"the later Send 5.001s after, named by a last-prompt row", head + probeLaterAt(t, 10101) + probeLastPrompt(probeLater, false, false) + turn, later},
		{"the later Send 4.8s after and no last-prompt row", head + probeLaterAt(t, 9900) + turn, repaired},
		{"the later Send 30s after and no gap row", head + probeLaterAt(t, 35100) + probeLastPrompt(probeLater, false, false) + turn, later},
		{"the later Send 30s after an informational gap row", head + probeLaterAt(t, 35100) + probeLastPrompt(probeLater, false, false) + turn + probeGapRow(t, "informational", 35100), all},
		{"the later Send 30s after a stop-hook summary gap row", head + probeLaterAt(t, 35100) + probeLastPrompt(probeLater, false, false) + turn + probeGapRow(t, "stop_hook_summary", 35100), all},
		{"the later Send 30s after an attachment gap row", head + probeLaterAt(t, 35100) + probeLastPrompt(probeLater, false, false) + turn + probeGapRow(t, "attachment", 35100), all},
		{"the later Send 30s after a gap row that is no message", head + probeLaterAt(t, 35100) + probeLastPrompt(probeLater, false, false) + turn + probeGapRow(t, "none", 35100), later},
		{"a stale last-prompt row and no later Send", head + stale + turn, repaired},
		{"a stale explicit last-prompt row and no later Send", head + probeLastPrompt(probeAnswer, true, false) + turn, repaired},
		{"a stale last-prompt row and the later Send 4.8s after", head + stale + probeLaterAt(t, 9900) + turn, repaired},
		{"a stale last-prompt row and the later Send 30s after a gap row", head + stale + probeLaterAt(t, 35100) + turn + probeGapRow(t, "informational", 35100), repaired},
		{"a stale explicit last-prompt row and Legion's naming REPAIRED", head + probeLastPrompt(probeAnswer, true, false) + turn + probeLastPrompt(probeRepaired, false, true), repaired},
		{"a stale last-prompt row, the later Send 4.8s after and Legion's naming it", head + stale + probeLaterAt(t, 9900) + turn + probeLastPrompt(probeLater, false, true), all},
		{"a stale last-prompt row, the later Send 30s after a gap row and Legion's naming it", head + stale + probeLaterAt(t, 35100) + turn + probeGapRow(t, "informational", 35100) + probeLastPrompt(probeLater, false, true), all},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := resumedConversation(resumeOf(t, row.lines), probeNames); !slices.Equal(got, row.want) {
				t.Fatalf("the resume rule holds %q, want %q, the conversation Claude Code resumed", got, row.want)
			}
		})
	}
}

// From a last-prompt row older than the repaired turn and a later Send 4.8s after REPAIRED whose
// parent no row holds, Claude Code resumed from REPAIRED and dropped the later Send: the leaf rule
// gives REPAIRED, and the newest row whose resume holds the repaired rows is the later Send.
func TestTheLeafRuleGivesTheRowClaudeCodeResumedFromBehindAStaleLastPromptRow(t *testing.T) {
	c := resumeOf(t, probeHead(t)+probeLastPrompt(probeAnswer, false, false)+probeLaterAt(t, 9900)+probeLostTurn(t))
	if got, _ := c.leaf(); got != probeRepaired {
		t.Fatalf("the leaf rule resumes from %s, want REPAIRED %s, the row Claude Code resumed from", cmpOr(probeNames[got], got), probeRepaired)
	}
	if got := c.rightLeaf(map[string]bool{probeLost: true, probeRepaired: true}); got != probeLater {
		t.Fatalf("the newest row whose resume holds LOST and REPAIRED is %s, want LATER %s", cmpOr(probeNames[got], got), probeLater)
	}
}

// A last-prompt row of Legion's naming REPAIRED, the row a leaf rule that takes the repaired rows'
// end picks, resumes from REPAIRED and drops the later Send, as Claude Code did from a stale one;
// one naming the later Send holds every row.
func TestALastPromptRowNamingTheRepairedAnswerDropsTheLaterSend(t *testing.T) {
	file := probeHead(t) + probeLastPrompt(probeAnswer, false, false) + probeLaterAt(t, 9900) + probeLostTurn(t)
	if got := resumedConversation(resumeOf(t, file+probeLastPrompt(probeRepaired, false, true)), probeNames); slices.Contains(got, "LATER") {
		t.Fatalf("a resume from Legion's last-prompt row naming REPAIRED holds %q, want the later Send dropped", got)
	}
	if got, want := resumedConversation(resumeOf(t, file+probeLastPrompt(probeLater, false, true)), probeNames), []string{"Q", "A", "LOST", "REPAIRED", "LATER"}; !slices.Equal(got, want) {
		t.Fatalf("a resume from Legion's last-prompt row naming the later Send holds %q, want %q", got, want)
	}
}

// Each transcript the start repairs, with the later Send 30s after the repaired answer behind a
// last-prompt row of Claude Code's naming it, 4.8s after behind one, and 4.8s and 30s after a stale
// one or none, resumes by Claude Code's rules with the row before the turn, the turn and the later
// Send once, in order.
func TestAResumeOfTheRepairedTranscriptHoldsTheTurnAndTheLaterSend(t *testing.T) {
	for _, row := range []struct{ name, restored string }{
		{"the later Send 30s after, named by Claude Code's last-prompt row", claudeRow(repairParent, "") + laterSendRow(laterPastStep) + claudeLastPrompt(laterSend)},
		{"the later Send 4.8s after, named by Claude Code's last-prompt row", claudeRow(repairParent, "") + laterSendRow(laterWithinStep) + claudeLastPrompt(laterSend)},
		{"a stale last-prompt row and the later Send 4.8s after", claudeRow(repairParent, "") + claudeLastPrompt(repairParent) + laterSendRow(laterWithinStep)},
		{"a stale last-prompt row and the later Send 30s after", claudeRow(repairParent, "") + claudeLastPrompt(repairParent) + laterSendRow(laterPastStep)},
		{"no last-prompt row and the later Send 30s after", claudeRow(repairParent, "") + laterSendRow(laterPastStep)},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := lostRig(t, nil, observedSeed(t), func(config string) { writeRestored(t, restoredTranscript(config), row.restored) })
			startedOn(r)
			f, err := readTranscriptFileAt(rigTranscript(r))
			if err != nil {
				t.Fatal(err)
			}
			want := []string{repairParent, dispatchUUID, observedCall, observedResult, observedAnswer, laterSend}
			if got := resumedConversation(newClaudeResume(f, nil), nil); !slices.Equal(got, want) {
				t.Fatalf("a resume of the repaired transcript holds rows %q, want %q; the bridge logged:\n%s", got, want, r.log)
			}
		})
	}
}
