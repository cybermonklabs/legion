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

const (
	laterSend    = "f7000000-0000-4000-8000-000000000001"
	neverPrinted = "f8000000-0000-4000-8000-000000000001"
)

const (
	laterWithinStep = "2026-12-16T10:00:07.800Z"
	laterPastStep   = "2026-12-16T10:00:33.000Z"
	gapBeforeLater  = "2026-12-16T10:00:32.999Z"
)

func gapRowID(row string) string {
	return uuid.NewSHA1(uuid.MustParse("ac30e1cd-f0c8-4d4b-b17e-33c77f2ee981"), []byte(row)).String()
}

func laterSendRow(at string) string {
	return `{"parentUuid":"` + neverPrinted + `","isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
		`","gitBranch":"main","type":"user","message":{"role":"user","content":[{"type":"text","text":"the later Send"}]},"uuid":"` + laterSend +
		`","timestamp":"` + at + `"}` + "\n"
}

func claudeLastPrompt(leaf string) string {
	return `{"type":"last-prompt","lastPrompt":"the later Send","leafUuid":"` + leaf + `","sessionId":"` + sessionID + `"}` + "\n"
}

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

func leafLines(lines []transcriptLine) []transcriptLine {
	var rows []transcriptLine
	for _, l := range lines {
		if l.Type == "last-prompt" && l.Legion != nil {
			rows = append(rows, l)
		}
	}
	return rows
}

func gapLines(lines []transcriptLine) []transcriptLine {
	var rows []transcriptLine
	for _, l := range lines {
		if l.Legion["repair"] == "gap_row" {
			rows = append(rows, l)
		}
	}
	return rows
}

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

const claudeWithdrawn = `{"type":"last-prompt","leafUuid":null,"explicit":true,"sessionId":"` + sessionID + `"}` + "\n"

const timelessSendRow = `{"parentUuid":null,"isSidechain":false,"userType":"external","cwd":"/work/repo","sessionId":"` + sessionID +
	`","gitBranch":"main","type":"user","message":{"role":"user","content":[{"type":"text","text":"the later Send"}]},"uuid":"` + laterSend + `","timestamp":""}` + "\n"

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

var turnRows = []string{dispatchUUID, observedCall, observedResult, observedAnswer}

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

var probeNames = map[string]string{probeQuestion: "Q", probeAnswer: "A", probeLost: "LOST", probeRepaired: "REPAIRED", probeLater: "LATER"}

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

func TestTheLeafRuleGivesTheRowClaudeCodeResumedFromBehindAStaleLastPromptRow(t *testing.T) {
	c := resumeOf(t, probeHead(t)+probeLastPrompt(probeAnswer, false, false)+probeLaterAt(t, 9900)+probeLostTurn(t))
	if got, _ := c.leaf(); got != probeRepaired {
		t.Fatalf("the leaf rule resumes from %s, want REPAIRED %s, the row Claude Code resumed from", cmpOr(probeNames[got], got), probeRepaired)
	}
	if got := c.rightLeaf(map[string]bool{probeLost: true, probeRepaired: true}); got != probeLater {
		t.Fatalf("the newest row whose resume holds LOST and REPAIRED is %s, want LATER %s", cmpOr(probeNames[got], got), probeLater)
	}
}

func TestALastPromptRowNamingTheRepairedAnswerDropsTheLaterSend(t *testing.T) {
	file := probeHead(t) + probeLastPrompt(probeAnswer, false, false) + probeLaterAt(t, 9900) + probeLostTurn(t)
	if got := resumedConversation(resumeOf(t, file+probeLastPrompt(probeRepaired, false, true)), probeNames); slices.Contains(got, "LATER") {
		t.Fatalf("a resume from Legion's last-prompt row naming REPAIRED holds %q, want the later Send dropped", got)
	}
	if got, want := resumedConversation(resumeOf(t, file+probeLastPrompt(probeLater, false, true)), probeNames), []string{"Q", "A", "LOST", "REPAIRED", "LATER"}; !slices.Equal(got, want) {
		t.Fatalf("a resume from Legion's last-prompt row naming the later Send holds %q, want %q", got, want)
	}
}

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
