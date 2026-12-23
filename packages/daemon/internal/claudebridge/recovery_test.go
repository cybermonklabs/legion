package claudebridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// earlierHandover is the journal of an earlier bridge of the session that handed the marked Send
// over and was killed before anything decided it: its records around the handover's, in order.
func earlierHandover(t *testing.T, before, after []JournalRecord, change func(*JournalRecord)) ([]JournalRecord, []byte) {
	t.Helper()
	line, err := userLine(sendScript, nil, dispatchUUID)
	if err != nil {
		t.Fatal(err)
	}
	handover := JournalRecord{Kind: JournalHandover, ID: "send", UUID: dispatchUUID, DispatchMessageID: "dispatch-send",
		Line: line, ReceiptRequired: true, CaptureID: "capture"}
	if change != nil {
		change(&handover)
	}
	seed := append(append(append([]JournalRecord(nil), before...), handover), after...)
	return seed, line
}

// A restart hands a frame an earlier bridge left undecided over once more only on the
// journal's positive witness that no model response reached Claude Code after the handover: a
// capture_start of the capture the handover names, before it, that names a Claude Code version
// the coverage runs read and no listed setting, and no model answer's response, output or
// failed_write record after it. Without that witness the frame is undecided and owned, never
// handed over again: the absence of a record proves nothing. An auxiliary answer's response, a
// token count's or a sign-in's, carries no model output and is no part of that witness. A
// UserPromptSubmit hook Legion does not own, in the person's own settings, bars nothing: the
// frame goes over once, and the replay's handover record names the settings
// source whose hook runs on it a second time.
func TestARestartReplaysAFrameOnlyOnTheCapturesWitness(t *testing.T) {
	start := JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}
	attempt := []JournalAttempt{{ID: "send", UUID: dispatchUUID}}
	for _, row := range []struct {
		name          string
		before, after []JournalRecord
		replay        bool
		legacy        bool
		hook          bool
		logs          string
	}{
		{name: "capture started before it and no response after", before: []JournalRecord{start}, replay: true},
		{name: "released legacy line", before: []JournalRecord{start}, replay: true, legacy: true},
		{name: "no capture start", replay: false},
		{name: "another capture's start", before: []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "another", ClaudeVersion: fakeClaudeVersion}}},
		{name: "the capture served a version the coverage runs did not read",
			before: []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: "2.1.399"}},
			logs:   "Claude Code 2.1.399 is not a version the coverage runs read"},
		{name: "the capture served an unknown version", before: []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture"}},
			logs: "the Claude Code version is unknown"},
		{name: "the capture started under a listed setting", before: []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture",
			ClaudeVersion: fakeClaudeVersion, Reason: "the bridge's environment sets CLAUDE_CODE_ENTRYPOINT=remote"}},
			logs: "CLAUDE_CODE_ENTRYPOINT=remote"},
		{name: "the capture started after it", after: []JournalRecord{start}},
		{name: "a response after it", before: []JournalRecord{start},
			after: []JournalRecord{{Kind: JournalResponse, CaptureID: "capture", Request: 1, Bytes: 2, Data: []byte("{}")}}},
		{name: "output after it", before: []JournalRecord{start},
			after: []JournalRecord{{Kind: JournalOutput, Handovers: attempt, MessageID: "assistant-one"}}},
		{name: "a failed write after it", before: []JournalRecord{start},
			after: []JournalRecord{{Kind: JournalFailedWrite, Handovers: attempt}}},
		{name: "an auxiliary answer after it", before: []JournalRecord{start}, after: []JournalRecord{journalAuxiliary(t, 1)}, replay: true},
		{name: "a UserPromptSubmit hook Legion does not own", before: []JournalRecord{start}, replay: true, hook: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			id := "send"
			seed, line := earlierHandover(t, row.before, row.after, func(h *JournalRecord) {
				if row.legacy {
					id, h.ID, h.DispatchMessageID, h.ReceiptRequired = dispatchUUID, dispatchUUID, dispatchUUID, false
				}
			})
			var prepare func(config string)
			if row.hook {
				prepare = func(config string) {
					writeRestored(t, filepath.Join(config, "settings.json"), `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"exit 0"}]}]}}`)
				}
			}
			r := restartRig(t, &journalFiles{}, nil, readAhead, seed, prepare, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			if row.legacy {
				inbox.writeLine(map[string]any{"id": id, "message": dispatchUUID, "content": "a redelivery's changed rendering"})
			} else {
				inbox.writeLine(marked(id, dispatchUUID, sendScript))
			}
			if row.replay {
				within(t, r, "the frame handed over once more", func() bool { return r.writes(dispatchUUID) == 1 })
				rerunNamed(t, r, row.hook)
				r.stepEnds()
				if row.legacy {
					// claude-envoy 7.3.0 takes no receipts: its line's take gets no settled line.
					r.takenAlone(inbox, id)
				} else {
					r.takenOnceSynced(inbox, id)
				}
				if n := r.writes(dispatchUUID); n != 1 || !strings.Contains(r.recorded(), "in "+string(bytes.TrimRight(line, "\n"))) {
					t.Fatalf("Claude Code read %d frames of the Send, want the exact recorded line once:\n%s\nthe bridge logged:\n%s", n, r.recorded(), r.log)
				}
				return
			}
			inbox.undecidedAnswer("send")
			r.quiet()
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("a restart without the witness handed the frame over %d times", n)
			}
			if r.journalHolds(JournalUndecided, dispatchUUID) == nil {
				t.Fatal("the restart recorded no undecided mark")
			}
			if row.logs != "" {
				r.logged(row.logs)
			}
		})
	}
}

// A restored transcript that holds the frame decides it taken, never handed over
// again, even where the capture's witness alone would replay it: its own row, or a later row of
// a fold that lists it in mergedSendUuids (Claude Code 2.1.310 and 2.1.311: a fold's row
// is the last frame's uuid, the earlier frames in mergedSendUuids). Native --resume deduplicates
// such a frame before UserPromptSubmit, so a replay would rerun nothing and prove nothing. The
// same holds after a Stop left it undecided, and the decision says row_found once a sync covers
// that row. A read of the transcript that fails keeps the delivery owed.
func TestARestartDecidesFromTheRestoredTranscript(t *testing.T) {
	start := []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}}
	stopped := []JournalRecord{{Kind: JournalUndecided, ID: "send", UUID: dispatchUUID}}
	merged := `{"type":"user","uuid":"` + otherUUID + `","promptId":"prompt","mergedSendUuids":["` + dispatchUUID + `"],"message":{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}}` + "\n"
	for _, row := range []struct {
		name  string
		after []JournalRecord
		rows  string
	}{
		{name: "its row", rows: nativeRow(dispatchUUID)},
		{name: "a fold's row that merged it", rows: merged},
		{name: "its row after a Stop", after: stopped, rows: nativeRow(dispatchUUID)},
		{name: "a fold's merge after a Stop", after: stopped, rows: merged},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, _ := earlierHandover(t, start, row.after, nil)
			r := restartRig(t, &journalFiles{}, nil, readAhead, seed, func(config string) {
				writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), row.rows)
			}, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, sendScript))
			r.takenOnceSynced(inbox, "send")
			r.quiet()
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("a frame the transcript holds was handed over %d times", n)
			}
			if record := r.journalHolds(JournalDecided, dispatchUUID); record == nil || record.Outcome != JournalOutcomeTaken {
				t.Fatalf("no taken decision recorded: %+v", record)
			}
			rowFoundOnceSynced(t, r, true)
		})
	}
	t.Run("a failed read", func(t *testing.T) {
		seed, _ := earlierHandover(t, start, nil, nil)
		r := restartRig(t, &journalFiles{}, nil, readAhead, seed, func(config string) {
			// A directory where the transcript file goes fails every read of it.
			if err := os.MkdirAll(filepath.Join(config, "projects", "unreadable", sessionID+".jsonl"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, "-p", "--resume", sessionID)
		inbox := r.dialInbox()
		inbox.writeLine(marked("send", dispatchUUID, sendScript))
		inbox.refusedAs("send", codeTranscriptUnread)
		if n := r.writes(dispatchUUID); n != 0 {
			t.Fatalf("an owed frame was handed over %d times", n)
		}
		if r.journalHolds(JournalOwed, dispatchUUID) == nil {
			t.Fatal("the restart recorded no owed mark")
		}
	})
}

// sidechainRows is a subagent's transcript file as Claude Code 2.1.310 and 2.1.311 write one: its
// first row, the subagent's prompt, has a null parentUuid, each later row's parent is the row
// before it, and only its promptId and agentId tie it to the turn that started it, through rows
// of the main transcript. Every row is timestamped at, to the millisecond.
func sidechainRows(at time.Time) string {
	stamp := at.UTC().Format("2006-01-02T15:04:05.000Z")
	return `{"parentUuid":null,"isSidechain":true,"promptId":"prompt","agentId":"agent","type":"user","message":{"role":"user","content":"Look around."},"uuid":"sidechain-prompt","timestamp":"` + stamp + `"}` + "\n" +
		`{"parentUuid":"sidechain-prompt","isSidechain":true,"agentId":"agent","type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"done"}]},"uuid":"sidechain-answer","timestamp":"` + stamp + `"}` + "\n"
}

// sidechainFile is where a subagent's transcript of the session lies under config.
func sidechainFile(config string) string {
	return filepath.Join(config, "projects", "project", sessionID, "subagents", "agent-agent.jsonl")
}

// subagentBeforeTheRestart is a prepare for restartRig and heldRig, which then take no seed: it
// leaves the journal holding seed, as an earlier bridge did (seedJournal), and then writes a
// subagent file whose rows carry the time it writes them. So they are written at or after every
// seeded record, and before the start of the restarted bridge's capture, which Run makes after
// prepare: rows the Claude Code that took a seeded handover may have written.
func subagentBeforeTheRestart(t *testing.T, seed []JournalRecord) func(config string) {
	return func(config string) {
		t.Helper()
		seedJournal(t, Config{Env: []string{"CLAUDE_CONFIG_DIR=" + config}, SessionID: sessionID}, seed)
		writeRestored(t, sidechainFile(config), sidechainRows(time.Now()))
	}
}

// restartCapture is the start of the rig's own capture: the restarted bridge's, which it makes
// before its Claude Code starts. Every capture the earlier bridges started is "capture".
func restartCapture(r *rig) JournalRecord {
	r.t.Helper()
	for _, record := range r.journal() {
		if record.Kind == JournalCaptureStart && record.CaptureID != "capture" {
			return record
		}
	}
	r.t.Fatalf("the restarted bridge started no capture; the bridge logged:\n%s", r.log)
	return JournalRecord{}
}

// rerunNamed fails t unless the newest handover record of the Send, its replay's, names the
// person's settings.json as the source of a UserPromptSubmit hook Legion does not own, which runs
// on the replay a second time, and the bridge logged that, where hook; and names nothing
// otherwise.
func rerunNamed(t *testing.T, r *rig, hook bool) {
	t.Helper()
	want := ""
	if hook {
		want = filepath.Join(filepath.Dir(r.record), "settings.json") + " names a UserPromptSubmit hook"
		r.logged("runs a UserPromptSubmit hook Legion does not own a second time, which its handover record states: " + want)
	}
	handovers := r.journalAll(JournalHandover, dispatchUUID)
	if len(handovers) < 2 {
		t.Fatalf("the journal holds no handover record of the replay: %+v", handovers)
	}
	if got := handovers[len(handovers)-1].Reason; got != want {
		t.Fatalf("the replay's handover record names %q as a hook's second run, want %q: %+v", got, want, handovers)
	}
}

// journalAll is every record of kind about uuid that the journal file holds, in seq order.
func (r *rig) journalAll(kind JournalKind, uuid string) []JournalRecord {
	r.t.Helper()
	var records []JournalRecord
	for _, record := range r.journal() {
		if record.Kind == kind && record.UUID == uuid {
			records = append(records, record)
		}
	}
	return records
}

// syncedAnswer reads, on inbox, the answer to the marked person's Send "send" a restart decided
// taken: taken once a sync covers a row of its own that reaches the transcript (takenOnceSynced),
// and transcript_unread where none does, since no sync can cover a row no read found
// (answerSynced).
func syncedAnswer(t *testing.T, r *rig, inbox *inboxClient, ownRow bool) {
	t.Helper()
	if ownRow {
		r.takenOnceSynced(inbox, "send")
		return
	}
	if got := inbox.answer(); got.ID != "send" || got.OK || got.Code != codeTranscriptUnread {
		t.Fatalf("answer = %+v, want %s: no row of its own reaches the transcript; the bridge logged:\n%s", got, codeTranscriptUnread, r.log)
	}
}

// rowFoundOnceSynced fails t unless the journal comes to hold a taken decision of the Send whose
// row the restart's read found that says row_found, once a sync covers that row
// (recordRowsFound), where found, and otherwise holds none.
func rowFoundOnceSynced(t *testing.T, r *rig, found bool) {
	t.Helper()
	rowFound := func() bool {
		return slices.ContainsFunc(r.journalAll(JournalDecided, dispatchUUID), func(d JournalRecord) bool {
			return d.Outcome == JournalOutcomeTaken && d.RowFound
		})
	}
	if found {
		r.waitFor("a taken decision with row_found once a sync covers the row", rowFound)
	} else if rowFound() {
		t.Fatalf("a taken decision says row_found, though the read found no row of the take's own: %+v", r.journalAll(JournalDecided, dispatchUUID))
	}
}

// A take the journal holds keeps its attempt taken, never undecided, and does not bar a replay on
// complete context loss by itself. Where the turn's rows are lost with every trace
// of it and the capture shows that no model response followed the handover, the restart hands
// the exact frame over once more and keeps the take as written, also where a UserPromptSubmit
// hook Legion does not own runs on it again, which the replay's handover record names. The
// transcript's row, output, a failed write or a response of the handover's
// capture after it, a subagent file written after it and before the restart, or no capture's
// witness each keep it taken and never handed over, its turn incomplete where the transcript
// holds no row of it. A redelivery is answered taken once a sync covers a row of its own, and
// transcript_unread where no row of its own survives. A failed read keeps it owed
// (TestARestartAfterAFailedReadJudgesTheTakeAgain).
func TestARestartTakesAnAttemptWhoseTakeTheJournalHolds(t *testing.T) {
	start := []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}}
	take := JournalRecord{Kind: JournalTake, ID: "send", UUID: dispatchUUID, Evidence: JournalEvidenceEcho}
	attempt := []JournalAttempt{{ID: "send", UUID: dispatchUUID}}
	for _, row := range []struct {
		name       string
		before     []JournalRecord
		after      []JournalRecord
		prepare    func(config string)
		subagent   bool
		hook       bool
		replay     bool
		ownRow     bool
		incomplete bool
		why        string
	}{
		{name: "its rows lost under the capture's witness", before: start, replay: true, ownRow: true},
		{name: "no witness", incomplete: true, why: "the journal holds no start of capture capture before its handover"},
		{name: "its row in the transcript", before: start, ownRow: true, why: "the restored transcript holds it or a turn it began",
			prepare: func(config string) {
				writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), nativeRow(dispatchUUID))
			}},
		{name: "a response of its capture after it", before: start, incomplete: true, why: "a model response of capture capture after its handover",
			after: []JournalRecord{{Kind: JournalResponse, CaptureID: "capture", Request: 1, Bytes: 2, Data: []byte("{}")}}},
		{name: "output after it", before: start, incomplete: true, why: "output or a failed write of its turn",
			after: []JournalRecord{{Kind: JournalOutput, Handovers: attempt, MessageID: "assistant-one"}}},
		{name: "a failed write after it", before: start, incomplete: true, why: "output or a failed write of its turn",
			after: []JournalRecord{{Kind: JournalFailedWrite, Handovers: attempt}}},
		{name: "a descendant only in a subagent file", before: start, subagent: true, incomplete: true, why: "a sidechain file of the session holds a row written at or after its handover"},
		{name: "a UserPromptSubmit hook Legion does not own", before: start, hook: true, replay: true, ownRow: true,
			prepare: func(config string) {
				writeRestored(t, filepath.Join(config, "settings.json"), `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"exit 0"}]}]}}`)
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, line := earlierHandover(t, row.before, append([]JournalRecord{take}, row.after...), nil)
			prepare := row.prepare
			if row.subagent {
				prepare, seed = subagentBeforeTheRestart(t, seed), nil
			}
			r := restartRig(t, &journalFiles{}, nil, readAhead, seed, prepare, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, sendScript))
			syncedAnswer(t, r, inbox, row.ownRow)
			if row.replay {
				r.stepEnds()
				if n := r.writes(dispatchUUID); n != 1 || !strings.Contains(r.recorded(), "in "+string(bytes.TrimRight(line, "\n"))) {
					t.Fatalf("Claude Code read %d frames of the Send, want the exact recorded line once:\n%s\nthe bridge logged:\n%s", n, r.recorded(), r.log)
				}
				handovers := r.journalAll(JournalHandover, dispatchUUID)
				if takes := r.journalAll(JournalTake, dispatchUUID); len(handovers) != 2 || len(takes) == 0 || takes[0].Evidence != JournalEvidenceEcho || takes[0].Seq > handovers[1].Seq {
					t.Fatalf("the replay's handover %+v, or the take the journal held kept as written, is missing: %+v", handovers, takes)
				}
				rerunNamed(t, r, row.hook)
				if record := r.journalHolds(JournalDecided, dispatchUUID); record != nil {
					t.Fatalf("the replay recorded a decision: %+v", record)
				}
				return
			}
			r.logged(row.why)
			if row.incomplete {
				r.logged("with its turn incomplete")
			}
			r.quiet()
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("a frame whose take the journal holds was handed over %d times; the bridge logged:\n%s", n, r.log)
			}
			record := r.journalHolds(JournalDecided, dispatchUUID)
			switch {
			case record == nil || record.Outcome != JournalOutcomeTaken:
				t.Fatalf("the restart recorded no taken decision: %+v", record)
			case row.incomplete && record.RowFound:
				// Only a take whose row the read found, its turn whole, may settle in a rewrite.
				t.Fatalf("the decided take of a turn left incomplete says row_found: %+v", record)
			}
			rowFoundOnceSynced(t, r, !row.incomplete)
			if record := r.journalHolds(JournalUndecided, dispatchUUID); record != nil {
				t.Fatalf("the restart recorded %s for a taken attempt: %+v", JournalUndecided, record)
			}
			// The one owed mark of a taken attempt is its answer's, which owes the Send's settled
			// line (holdUnsynced, settleSynced), not the restart's.
			if record := r.journalHolds(JournalOwed, dispatchUUID); record != nil && !strings.Contains(r.log.String(), "Envoy delivery send is taken, and is answered ") {
				t.Fatalf("the restart recorded %s for a taken attempt: %+v", JournalOwed, record)
			}
		})
	}
}

// A failed read, then complete context loss: a read that fails keeps a take whose rows may be
// lost owed and records nothing a later read could not overturn, so the next restart, whose read
// succeeds and shows the Send absent under the capture's witness, hands the exact frame over once.
func TestARestartAfterAFailedReadJudgesTheTakeAgain(t *testing.T) {
	seed, line := earlierHandover(t, []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}},
		[]JournalRecord{{Kind: JournalTake, ID: "send", UUID: dispatchUUID, Evidence: JournalEvidenceEcho}}, nil)
	first := restartRig(t, &journalFiles{}, nil, readAhead, seed, func(config string) {
		// A directory where the transcript file goes fails every read of it.
		if err := os.MkdirAll(filepath.Join(config, "projects", "unreadable", sessionID+".jsonl"), 0o700); err != nil {
			t.Fatal(err)
		}
	}, "-p", "--resume", sessionID)
	inbox := first.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, sendScript))
	inbox.refusedAs("send", codeTranscriptUnread)
	first.waitFor("the owed mark", func() bool { return first.journalHolds(JournalOwed, dispatchUUID) != nil })
	first.quiet()
	if record := first.journalHolds(JournalDecided, dispatchUUID); record != nil {
		t.Fatalf("the restart whose read failed recorded a decision: %+v", record)
	}
	if n := first.writes(dispatchUUID); n != 0 {
		t.Fatalf("the restart whose read failed handed the frame over %d times", n)
	}
	second := first.restartedWith(nil)
	again := second.dialInbox()
	again.writeLine(marked("send", dispatchUUID, sendScript))
	second.takenOnceSynced(again, "send")
	second.stepEnds()
	if n := second.writes(dispatchUUID); n != 1 || !strings.Contains(second.recorded(), "in "+string(bytes.TrimRight(line, "\n"))) {
		t.Fatalf("Claude Code read %d frames of the Send, want the exact recorded line once:\n%s\nthe bridge logged:\n%s", n, second.recorded(), second.log)
	}
}

// rigTranscript is the transcript file of r's session, where the fake writes its rows
// (fakeTranscript).
func rigTranscript(r *rig) string {
	return filepath.Join(filepath.Dir(r.record), "projects", "project", sessionID+".jsonl")
}

// ownRows is how many user rows of uuid the transcript file path holds.
func ownRows(t *testing.T, path, uuid string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(string(data), "\n") {
		var row transcriptRow
		if json.Unmarshal([]byte(line), &row) == nil && row.Type == "user" && row.UUID == uuid {
			n++
		}
	}
	return n
}

// Complete context loss on a replay's own handover: each restart judges the newest handover of an
// attempt by its own capture and the restored transcript, a replay's among them. A crash during
// the replay before its row and any model request leaves complete context loss holding, so the
// frame goes to Claude Code once more, and the transcript ends with one row of it. A replay whose
// row the restore keeps is taken, and one whose turn reached a model, a response of its capture
// after its handover, is not handed over
// again. The Send's redelivery is answered taken once a sync covers the replay's row, is at most
// held while no row of it is written, and is answered transcript_unread where the restart finds
// none.
func TestARestartJudgesAReplayByItsOwnHandover(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()
	takes := func(r *rig) int { return len(r.journalAll(JournalTake, dispatchUUID)) }
	for _, row := range []struct {
		name          string
		script        string
		killed        func(r *rig) bool
		replay        bool
		rowBeforeKill bool
		ownRow        bool
		why           string
	}{
		{name: "a crash before its row and any model request", script: "script queued,started,init,echo:lost,gate:go,row,assistant,completed,result:self:1",
			killed: func(r *rig) bool { return takes(r) == 2 }, replay: true, ownRow: true},
		{name: "its row in the restored transcript", script: "script queued,started,init,echo,row,gate:go",
			// The bridge takes the replay by its echo or by its row, whichever it reads first. Where it
			// reads the row first, the echo that follows records a second take while no sync covers the
			// row (provesRowTake), so the journal holds one or two takes of the replay beside the first
			// life's.
			killed:        func(r *rig) bool { return takes(r) >= 2 && ownRows(r.t, rigTranscript(r), dispatchUUID) == 1 },
			rowBeforeKill: true, ownRow: true, why: "the restored transcript holds it or a turn it began"},
		{name: "a response of its capture after it", script: "script queued,started,init,echo:lost,model,gate:go",
			killed: func(r *rig) bool { return strings.Contains(r.recorded(), `model 200 {"ok":true}`) },
			why:    "the journal holds a model response of capture "},
	} {
		t.Run(row.name, func(t *testing.T) {
			line, err := userLine(row.script, nil, dispatchUUID)
			if err != nil {
				t.Fatal(err)
			}
			first := journalRig(t, &journalFiles{}, nil, append([]string{"ANTHROPIC_BASE_URL=" + upstream.URL}, readAhead...), []JournalRecord{
				{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion},
				{Kind: JournalHandover, ID: "send", UUID: dispatchUUID, DispatchMessageID: "dispatch-send", Line: line, ReceiptRequired: true, CaptureID: "capture"},
				{Kind: JournalTake, ID: "send", UUID: dispatchUUID, Evidence: JournalEvidenceEcho},
			}, "-p", "--resume", sessionID)
			inbox := first.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, row.script))
			first.waitFor("the replay to reach the kill", func() bool { return first.writes(dispatchUUID) == 1 && row.killed(first) })
			if row.rowBeforeKill {
				syncedAnswer(t, first, inbox, true)
			} else if got, ok := inbox.answerWithin(300 * time.Millisecond); ok && (got.ID != "send" || got.OK || got.Code != codeTakeUnrecorded) {
				t.Fatalf("the Send whose row the kill lost got %+v, want no answer or %s", got, codeTakeUnrecorded)
			}
			restored := rigTranscript(first)
			second := first.restartedWith(func(config string) {
				if rows, err := os.ReadFile(restored); err == nil {
					writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), string(rows))
				}
			})
			again := second.dialInbox()
			again.writeLine(marked("send", dispatchUUID, row.script))
			if row.replay {
				second.waitFor("the replay's own handover handed over once more", func() bool { return second.writes(dispatchUUID) == 1 })
				second.release("go")
				second.stepEnds()
				syncedAnswer(t, second, again, true)
				if n := second.writes(dispatchUUID); n != 1 || !strings.Contains(second.recorded(), "in "+string(bytes.TrimRight(line, "\n"))) {
					t.Fatalf("Claude Code read %d frames of the Send, want the exact recorded line once:\n%s", n, second.recorded())
				}
				if n := ownRows(t, rigTranscript(second), dispatchUUID); n != 1 {
					t.Fatalf("the transcript holds %d rows of the Send, want one", n)
				}
				return
			}
			// The first life's client acked the take's settled line durably, after the attempt's
			// newest handover, so the restart answers taken from that ack and owes no second line.
			if row.rowBeforeKill {
				second.takenAlone(again, "send")
			} else {
				syncedAnswer(t, second, again, row.ownRow)
			}
			second.logged(row.why)
			second.quiet()
			if row.rowBeforeKill {
				second.receiptsReading("after the first life's durable ack").noAnswer()
			}
			if n := second.writes(dispatchUUID); n != 0 {
				t.Fatalf("the second restart handed the replayed frame over %d more times; the bridge logged:\n%s", n, second.log)
			}
			if n := ownRows(t, rigTranscript(second), dispatchUUID); n > 1 {
				t.Fatalf("the transcript holds %d rows of the Send", n)
			}
		})
	}
}

// A person's Send a stop targeted meaning to withdraw it (a stop_target that names its message)
// gets an outcome that ends it and is never handed over again. With no take in the journal, no
// row in a transcript that reads, and the capture's witness that its turn reached no model (the
// capture's start before its handover, a version the coverage runs read, no response, output or
// failed write after it, no subagent row written since and before the restart's capture started),
// it gets the stop's withdrawal late, with the stop's words: its lines are answered withdrawn, and
// the current plugin posts the stop's reply itself, so the bridge posts none; for a claude-envoy
// 7.3.0 line the bridge posts that client's reply. Without that witness, the capture off among
// such cases, it is undecided and owned. A row with no take is taken. A take is taken with its
// turn incomplete, its rows kept or lost alike: the bridge does not hand a stopped instruction over
// again; where its rows are lost and the journal holds the recovery record of its row, the start
// writes its stopped turn instead (TestAStartWritesTheStoppedTurnOfATakenFrameWhoseRowsWereLost),
// and a tool_use of its turn before the stop leaves the start nothing to write. A read that fails
// keeps it owed. A crash after the stop's interrupt and before a take of the Send was durable,
// started or not, leaves the first row's journal: withdrawn late.
// A Send an earlier bridge answered undecided gets, with its withdrawal, the refusal a stop's
// withdrawal records, so its client reads one refused receipts line with the stop's words. A
// response of the stopped turn before the Send's handover, or the running turn's last line
// recorded before a Send queued behind it was handed over, proves nothing of the Send; a response
// after its handover keeps it undecided and owned. An agent's message in the stop's turn, whose
// target names no message, is never withdrawn and is decided by complete context loss alone where
// the journal holds no take of it: with no row and the capture's witness it is handed over once
// more, once. With its take, it is taken with its turn incomplete, as a person's Send is.
func TestARestartEndsAFrameAStopTargeted(t *testing.T) {
	const reason = "withdrawn by a stop of turn turn-1"
	start := JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}
	target := JournalRecord{Kind: JournalStopTarget, ID: "send", UUID: dispatchUUID, DispatchMessageID: "dispatch-send", Reason: reason}
	take := JournalRecord{Kind: JournalTake, ID: "send", UUID: dispatchUUID, Evidence: JournalEvidenceEcho}
	response := JournalRecord{Kind: JournalResponse, CaptureID: "capture", Request: 1, Bytes: 2, Data: []byte("{}")}
	output := JournalRecord{Kind: JournalOutput, Handovers: []JournalAttempt{{ID: "send", UUID: dispatchUUID}}, MessageID: "assistant-one"}
	toolUse := JournalRecord{Kind: JournalOutput, Handovers: []JournalAttempt{{ID: "send", UUID: dispatchUUID}}, MessageID: "assistant-tool", ToolUseIDs: []string{"toolu_1"}}
	undecided := JournalRecord{Kind: JournalUndecided, ID: "send", UUID: dispatchUUID}
	runningLine, err := userLine(sendScript, nil, otherUUID)
	if err != nil {
		t.Fatal(err)
	}
	// The Send waits in Claude Code's queue behind a running turn whose last line
	// the bridge read and recorded before it handed the Send over.
	running := []JournalRecord{start,
		{Kind: JournalHandover, ID: "running", UUID: otherUUID, DispatchMessageID: "dispatch-running", Line: runningLine, ReceiptRequired: true, CaptureID: "capture"},
		{Kind: JournalTake, ID: "running", UUID: otherUUID, Evidence: JournalEvidenceEcho}, response,
		{Kind: JournalOutput, Handovers: []JournalAttempt{{ID: "running", UUID: otherUUID}}, MessageID: "assistant-running"}}
	later := JournalRecord{Kind: JournalResponse, CaptureID: "capture", Request: 2, Bytes: 2, Data: []byte("{}")}
	kept := func(config string) {
		writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), nativeRow(dispatchUUID))
	}
	unreadable := func(config string) {
		// A directory where the transcript file goes fails every read of it.
		if err := os.MkdirAll(filepath.Join(config, "projects", "unreadable", sessionID+".jsonl"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		name       string
		before     []JournalRecord
		after      []JournalRecord
		prepare    func(config string)
		subagent   bool
		agent      bool
		captureOff bool
		outcome    string
		incomplete bool
		rowsLost   bool
		why        string
	}{
		{name: "no take, the transcript without it", before: []JournalRecord{start}, after: []JournalRecord{target}, outcome: recoveredWithdrawn},
		{name: "no take, answered undecided before the stop", before: []JournalRecord{start}, after: []JournalRecord{undecided, target}, outcome: recoveredWithdrawn},
		{name: "no take, the running turn's last response before its handover", before: []JournalRecord{start, response}, after: []JournalRecord{target},
			outcome: recoveredWithdrawn},
		{name: "queued behind the running turn's recorded last line", before: running, after: []JournalRecord{target}, outcome: recoveredWithdrawn},
		{name: "queued behind the running turn, a response after its handover", before: running, after: []JournalRecord{later, target},
			outcome: recoveredUndecided, why: "the journal holds output, a failed write or a model response of its capture after its handover"},
		{name: "no take, the capture off", captureOff: true, after: []JournalRecord{target}, outcome: recoveredUndecided,
			why: "a stop targeted it, and its absence proves no withdrawal without the capture's witness: its handover names no capture"},
		{name: "no take and no start of its capture", after: []JournalRecord{target}, outcome: recoveredUndecided,
			why: "a stop targeted it, and its absence proves no withdrawal without the capture's witness: the journal holds no start of capture capture before its handover"},
		{name: "no take, a version the coverage runs did not read", outcome: recoveredUndecided, after: []JournalRecord{target},
			before: []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: "2.1.399"}},
			why:    "a stop targeted it, and its absence proves no withdrawal without the capture's witness: capture capture served a Claude Code whose every model call it is not known to see"},
		{name: "no take, a subagent row written after its handover", before: []JournalRecord{start}, after: []JournalRecord{target}, subagent: true, outcome: recoveredUndecided,
			why: "a stop targeted it, and its absence proves no withdrawal without the capture's witness: a sidechain file of the session holds a row written at or after its handover"},
		{name: "no take, a subagent row a Claude Code started after the restart wrote", before: []JournalRecord{start}, after: []JournalRecord{target}, outcome: recoveredWithdrawn,
			prepare: func(config string) {
				writeRestored(t, sidechainFile(config), sidechainRows(time.Now().Add(time.Minute)))
			}},
		{name: "no take, a response of its capture after its handover", before: []JournalRecord{start}, after: []JournalRecord{response, target},
			outcome: recoveredUndecided, why: "the journal holds output, a failed write or a model response of its capture after its handover"},
		{name: "no take, output of its turn", after: []JournalRecord{output, target},
			outcome: recoveredUndecided, why: "the journal holds output, a failed write or a model response of its capture after its handover"},
		{name: "no take, its row in the transcript", before: []JournalRecord{start}, after: []JournalRecord{target}, prepare: kept, outcome: recoveredTaken},
		{name: "its take and its rows", before: []JournalRecord{start}, after: []JournalRecord{take, target}, prepare: kept, outcome: recoveredTaken, incomplete: true},
		{name: "its take, its rows lost", before: []JournalRecord{start}, after: []JournalRecord{take, target}, outcome: recoveredTaken, incomplete: true, rowsLost: true},
		{name: "its take and a tool_use of its turn before the stop, its rows lost", before: []JournalRecord{start}, after: []JournalRecord{take, toolUse, target},
			outcome: recoveredTaken, incomplete: true, rowsLost: true},
		{name: "an unreadable transcript", before: []JournalRecord{start}, after: []JournalRecord{target}, prepare: unreadable, outcome: recoveredOwed},
		{name: "an agent's message", before: []JournalRecord{start}, agent: true, outcome: recoveredReplayed,
			after: []JournalRecord{{Kind: JournalStopTarget, ID: "send", UUID: dispatchUUID, Reason: reason}}},
		{name: "an agent's message with its take, its rows lost", before: []JournalRecord{start}, agent: true, outcome: recoveredTaken, incomplete: true, rowsLost: true,
			after: []JournalRecord{take, {Kind: JournalStopTarget, ID: "send", UUID: dispatchUUID, Reason: reason}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, line := earlierHandover(t, row.before, row.after, func(h *JournalRecord) {
				if row.agent {
					h.DispatchMessageID = ""
				}
				if row.captureOff {
					h.CaptureID = ""
				}
			})
			held := &fakeHeld{}
			prepare := row.prepare
			if row.subagent {
				prepare, seed = subagentBeforeTheRestart(t, seed), nil
			}
			r := heldRig(t, held, &journalFiles{}, nil, seed, prepare)
			writes := 0
			switch row.outcome {
			case recoveredWithdrawn:
				inbox := r.dialInbox()
				inbox.writeLine(marked("send", dispatchUUID, sendScript))
				// Both plugins render this reason in their bridge-reason reply: "Claude Code did not
				// run this message: the Legion bridge withdrew it (<reason>). Send it again to run it."
				if got := inbox.answer(); got.ID != "send" || got.OK || got.Code != "withdrawn" || got.Error != reason {
					t.Fatalf("answer = %+v, want send withdrawn with the bridge reason %q; the bridge logged:\n%s", got, reason, r.log)
				}
				if record := r.journalHolds(JournalWithdrawn, dispatchUUID); record == nil || record.DispatchMessageID != "dispatch-send" || record.Reason != reason {
					t.Fatalf("the restart recorded no withdrawal of the Send with the stop's words: %+v", record)
				}
				if !slices.ContainsFunc(row.after, func(r JournalRecord) bool { return r.Kind == JournalUndecided }) {
					if record := r.journalHolds(JournalRefused, dispatchUUID); record != nil {
						t.Fatalf("the restart refused a Send whose client waits for no receipts line: %+v", record)
					}
					break
				}
				receipts := r.receiptClient("receipts")
				if got := receipts.receipt("refused", "send", dispatchUUID, 1); got.Error != reason {
					t.Fatalf("the refused receipts line carries %q, want the stop's words %q", got.Error, reason)
				}
			case recoveredTaken:
				inbox := r.dialInbox()
				inbox.writeLine(marked("send", dispatchUUID, sendScript))
				syncedAnswer(t, r, inbox, !row.rowsLost)
				if row.incomplete {
					r.logged("with its turn incomplete")
					r.logged("a stop targeted it")
				}
				if record := r.journalHolds(JournalDecided, dispatchUUID); record == nil || record.Outcome != JournalOutcomeTaken {
					t.Fatalf("the restart recorded no taken decision: %+v", record)
				}
			case recoveredOwed:
				inbox := r.dialInbox()
				inbox.writeLine(marked("send", dispatchUUID, sendScript))
				inbox.refusedAs("send", codeTranscriptUnread)
				r.waitFor("the owed mark", func() bool { return r.journalHolds(JournalOwed, dispatchUUID) != nil })
			case recoveredUndecided:
				inbox := r.dialInbox()
				inbox.writeLine(marked("send", dispatchUUID, sendScript))
				inbox.undecidedAnswer("send")
				r.logged(row.why)
				r.waitFor("the undecided mark", func() bool { return r.journalHolds(JournalUndecided, dispatchUUID) != nil })
			case recoveredReplayed:
				writes = 1
				r.waitFor("the agent's message handed over once more", func() bool { return r.writes(dispatchUUID) == 1 })
				r.stepEnds()
				if !strings.Contains(r.recorded(), "in "+string(bytes.TrimRight(line, "\n"))) {
					t.Fatalf("Claude Code did not read the exact recorded line:\n%s", r.recorded())
				}
			}
			r.quiet()
			if n := r.writes(dispatchUUID); n != writes {
				t.Fatalf("the frame was handed over %d times, want %d; the bridge logged:\n%s", n, writes, r.log)
			}
			if row.outcome != recoveredWithdrawn {
				if record := r.journalHolds(JournalWithdrawn, dispatchUUID); record != nil {
					t.Fatalf("the restart withdrew a frame it should not: %+v", record)
				}
			}
			if slices.ContainsFunc(held.taken(), func(c heldCall) bool { return c.method == "WithdrawalReply" }) {
				t.Fatalf("the bridge posted a withdrawal reply for a line the current plugin answers itself: %+v", held.taken())
			}
		})
	}
}

// A claude-envoy 7.3.0 line a stop targeted meaning to withdraw it, with no take, no row and
// nothing after its handover, gets the stop's withdrawal late, and since that client posts no
// reply of a withdrawal no stop's answer named, the bridge posts its reply with the stop's words,
// once. This is the journal a bridge leaves when the line waited in Claude Code's queue, the cancel
// answered true, and the bridge died before the withdrawal record: the line never runs.
func TestARestartWithdrawsAnOlderClientsStoppedLineAndRepliesForIt(t *testing.T) {
	const reason = "withdrawn by a stop of turn turn-1"
	handover, _ := legacyHandover(t, releasedCardMessage, sendScript)
	held := &fakeHeld{}
	r := heldRig(t, held, &journalFiles{}, nil, []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}, handover,
		{Kind: JournalStopTarget, ID: handover.ID, UUID: handover.UUID, DispatchMessageID: releasedCardMessage, Reason: reason}}, nil)
	reply := heldCall{method: "WithdrawalReply", message: releasedCardMessage, why: reason}
	r.reported(held, reply)
	if record := r.journalHolds(JournalWithdrawn, handover.UUID); record == nil || record.DispatchMessageID != releasedCardMessage || record.Reason != reason {
		t.Fatalf("the restart recorded no withdrawal of the Send with the stop's words: %+v", record)
	}
	r.quiet()
	if n := r.writes(releasedCardMessage); n != 0 {
		t.Fatalf("the stopped 7.3.0 line was handed over %d times", n)
	}
	replies := slices.DeleteFunc(slices.Clone(held.taken()), func(c heldCall) bool { return c.method != "WithdrawalReply" })
	if !slices.Equal(replies, []heldCall{reply}) {
		t.Fatalf("the bridge posted %d withdrawal replies, want one with the stop's words:\n%s", len(replies), heldCallsString(replies))
	}
}

// A later Send an earlier bridge saved behind an input Claude Code had not
// decided is handed over once, its exact frame, after the restart, both where the input is left
// undecided and where a failed read leaves it owed, from the current plugin and from claude-envoy
// 7.3.0 alike. It waits behind no input this Claude Code leaves undecided, so it is reported
// awaiting_take, never behind_undecided, and out of the session's count, which the restart reports
// with the input in it and never 0 before that, until its take clears it. The input itself is
// never handed over by this restart.
func TestARestartHandsARestoredFrameOverAwaitingItsTake(t *testing.T) {
	subagentUnreadable := func(config string) {
		// A directory where a subagent file goes fails the restart's read, not the snapshot's.
		if err := os.MkdirAll(sidechainFile(config), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		name    string
		legacy  bool
		prepare func(config string)
		mark    JournalKind
	}{
		{name: "an undecided input", mark: JournalUndecided},
		{name: "an input owed by a failed read", prepare: subagentUnreadable, mark: JournalOwed},
		{name: "a 7.3.0 line behind an undecided input", legacy: true, mark: JournalUndecided},
		{name: "a 7.3.0 line behind an input owed by a failed read", legacy: true, prepare: subagentUnreadable, mark: JournalOwed},
	} {
		t.Run(row.name, func(t *testing.T) {
			later := delivery{id: "later", message: releasedLaterMessage, receipts: true}
			if row.legacy {
				later = delivery{id: releasedLaterMessage, uuid: heldTag(releasedLaterMessage), message: releasedLaterMessage}
			} else {
				line, _ := guardedSend(t, later.id, later.message, 3, sendScript)
				later.uuid, later.legacy = line["uuid"].(string), line["legacy_uuid"].(string)
			}
			frame, err := userLine(sendScript, nil, later.uuid)
			if err != nil {
				t.Fatal(err)
			}
			seed, _ := earlierHandover(t, nil, []JournalRecord{{Kind: JournalHeld, ID: later.id, UUID: later.uuid, LegacyUUID: later.legacy,
				DispatchMessageID: later.message, Line: frame, ReceiptRequired: later.receipts}}, nil)
			held := &fakeHeld{}
			r := heldRig(t, held, &journalFiles{}, nil, seed, row.prepare)
			target, _ := heldTarget(later)
			reportOf := func(reason HeldReason) heldCall {
				if target.byAttempt {
					return heldCall{method: "Attempt", attempt: target.attempt, reason: reason}
				}
				return heldCall{method: "Message", message: target.message, reason: reason}
			}
			r.stepEnds()
			r.waitFor("the later frame handed over once", func() bool { return r.writes(later.uuid) == 1 })
			if !strings.Contains(r.recorded(), "in "+string(bytes.TrimRight(frame, "\n"))) {
				t.Fatalf("Claude Code did not read the later frame's exact line:\n%s", r.recorded())
			}
			calls := r.reported(held, reportOf(HeldAwaitingTake))
			sessions := slices.DeleteFunc(slices.Clone(calls), func(c heldCall) bool { return c.method != "Session" })
			if len(sessions) == 0 || sessions[0] != (heldCall{method: "Session", count: 1, reason: HeldUndecidedInput}) {
				t.Fatalf("the restart's first count was not the input alone, undecided_input:\n%s", heldCallsString(calls))
			}
			r.reported(held, reportOf(HeldNone))
			r.quiet()
			calls = held.taken()
			if slices.Contains(calls, reportOf(HeldBehindUndecided)) {
				t.Fatalf("the restored frame was reported behind_undecided:\n%s", heldCallsString(calls))
			}
			for _, c := range calls {
				if c.method == "Session" && c != (heldCall{method: "Session", count: 1, reason: HeldUndecidedInput}) {
					t.Fatalf("a count other than the input alone was reported:\n%s", heldCallsString(calls))
				}
			}
			if n := r.writes(later.uuid); n != 1 {
				t.Fatalf("the later frame was handed over %d times", n)
			}
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("the input was handed over %d times", n)
			}
			if r.journalHolds(row.mark, dispatchUUID) == nil {
				t.Fatalf("the restart recorded no %s mark of the input", row.mark)
			}
		})
	}
}

// A person's Send a restart's failed read left owed is decided once a later read of the
// transcript succeeds, on the bridge's own clock, with no other delivery: the Claude Code it went
// to is gone. Where the read finds its row it is taken, never handed over again, and its client,
// which the restart answered transcript_unread, reads one settled receipts line. With no row, the
// capture's witness proves that its turn reached no model: it is handed over once more, once, its
// exact line, or, where a stop's intent names it, withdrawn late, and its client reads one refused
// receipts line. Until that read it stays owed. A subagent row a later turn wrote after the
// restart's capture started is of a Claude Code that never held the frame, so it bars nothing,
// for an agent's message too; one written before that start, or with no capture start after the
// handover, leaves it undecided.
func TestARestartOwedSendIsDecidedOnTheFirstGoodRead(t *testing.T) {
	const reason = "withdrawn by a stop of turn turn-1"
	const sidechain = "a sidechain file of the session holds a row written at or after its handover"
	afterRestart := func(r *rig) time.Time { return restartCapture(r).At.Add(time.Millisecond) }
	inHandover := func(r *rig) time.Time { return r.journalHolds(JournalHandover, dispatchUUID).At }
	for _, row := range []struct {
		name     string
		after    []JournalRecord
		extra    []string
		agent    bool
		subagent func(r *rig) time.Time
		found    bool
		replay   bool
		why      string
	}{
		{name: "its row", found: true},
		{name: "complete context loss", replay: true},
		{name: "a stop's intent names it", after: []JournalRecord{{Kind: JournalStopTarget, ID: "send", UUID: dispatchUUID, DispatchMessageID: "dispatch-send", Reason: reason}}},
		{name: "a subagent row a later turn wrote after the restart's capture started", subagent: afterRestart, replay: true},
		{name: "an agent's message, and a subagent row a later turn wrote after the restart's capture started", agent: true, subagent: afterRestart, replay: true},
		{name: "a subagent row written in its handover's millisecond", subagent: inHandover, why: sidechain},
		{name: "a subagent row, and no capture start after its handover", extra: []string{"CLAUDE_CODE_USE_BEDROCK=1"},
			subagent: func(*rig) time.Time { return time.Now() }, why: sidechain},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, line := earlierHandover(t, []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}}, row.after, func(h *JournalRecord) {
				if row.agent {
					h.DispatchMessageID = ""
				}
			})
			var config, unreadable string
			clock := &stopClock{}
			r := restartRig(t, &journalFiles{}, clock, append(append([]string(nil), readAhead...), row.extra...), seed, func(c string) {
				config = c
				if row.found {
					writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), nativeRow(dispatchUUID))
				}
				// A directory where the transcript file goes fails every read of it.
				unreadable = filepath.Join(config, "projects", "unreadable")
				if err := os.MkdirAll(filepath.Join(unreadable, sessionID+".jsonl"), 0o700); err != nil {
					t.Fatal(err)
				}
			}, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			if !row.agent {
				inbox.writeLine(marked("send", dispatchUUID, sendScript))
				inbox.refusedAs("send", codeTranscriptUnread)
			}
			within(t, r, "the owed mark", func() bool { return r.journalHolds(JournalOwed, dispatchUUID) != nil })
			r.owedWait(1, rereadDelay)
			clock.raise(rereadDelay)
			r.owedReadEnds(1, true)
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("the owed Send was handed over %d times while reads failed", n)
			}
			if row.subagent != nil {
				writeRestored(t, sidechainFile(config), sidechainRows(row.subagent(r)))
			}
			if err := os.RemoveAll(unreadable); err != nil {
				t.Fatal(err)
			}
			r.owedWait(2, 2*rereadDelay)
			clock.raise(rereadDelay + 2*rereadDelay)
			r.owedReadEnds(2, false)
			receipts := r.receiptClient("receipts")
			switch {
			case row.found:
				within(t, r, "the take", func() bool { return r.journalHolds(JournalTake, dispatchUUID) != nil })
				receipts.receipt(JournalAckSettled, "send", dispatchUUID, 0)
			case row.replay:
				within(t, r, "the owed Send handed over once more", func() bool { return r.writes(dispatchUUID) == 1 })
				r.stepEnds()
				if !strings.Contains(r.recorded(), "in "+string(bytes.TrimRight(line, "\n"))) {
					t.Fatalf("Claude Code did not read the Send's exact line:\n%s", r.recorded())
				}
			case row.why != "":
				within(t, r, "the undecided mark", func() bool { return r.journalHolds(JournalUndecided, dispatchUUID) != nil })
				r.logged(row.why)
			default:
				within(t, r, "the late withdrawal", func() bool { return r.journalHolds(JournalWithdrawn, dispatchUUID) != nil })
				if got := receipts.receipt(JournalAckRefused, "send", dispatchUUID, 1); got.Error != reason {
					t.Fatalf("the refused receipts line carries %q, want the stop's words %q", got.Error, reason)
				}
			}
			r.quiet()
			want := 0
			if row.replay {
				want = 1
			}
			if n := r.writes(dispatchUUID); n != want {
				t.Fatalf("the owed Send was handed over %d times, want %d", n, want)
			}
		})
	}
}

// afterNativeRead fails t unless r ends a read of the native transcript within five seconds,
// whether it succeeds or fails.
func afterNativeRead(t *testing.T, r *rig) {
	t.Helper()
	within(t, r, "a read of the native transcript to end", func() bool {
		log := r.log.String()
		return strings.Contains(log, "the read of the native transcript failed after") || strings.Contains(log, "bytes of the native transcript in")
	})
}

// publishedSend is a marked person's Send of uuid, its message message, whose line gives at as its
// message's time (InboxDelivery.PublishedAt).
func publishedSend(id, uuid, message string, at time.Time) map[string]any {
	line := marked(id, uuid, sendScript)
	line["message"], line["published_at"] = message, at.UTC().Format(time.RFC3339)
	return line
}

// seedCaveatUUID and seedRenameUUID are the rows Claude Code writes for the bridge's `/rename` seed
// of a fresh session (seedRows).
const (
	seedCaveatUUID = "0e64e508-1cf9-4d20-a7a2-f9a0ce553b69"
	seedRenameUUID = "2cbdfa99-4a63-4d6f-8db7-3a691c3bc142"
)

// seedRows is what Claude Code 2.1.310 writes to a fresh session's transcript, at about at, for
// the bridge's seed, `/rename` and the rig's title, a local command: a caveat row and the command's
// row, both user rows with words, and neither named by a journal record, so the start's first read
// records them as rows of the first-start rule (recordRestoredRows).
func seedRows(t *testing.T, at time.Time) string {
	t.Helper()
	var rows string
	for _, row := range []map[string]any{
		{"type": "user", "uuid": seedCaveatUUID, "isMeta": true, "timestamp": at.UTC().Format(time.RFC3339Nano),
			"message": map[string]any{"role": "user", "content": "<local-command-caveat>The command below was run directly in Claude Code, not sent to you as a request, and its output goes straight to the user. It's recorded here as context for later messages.</local-command-caveat>"}},
		{"type": "user", "uuid": seedRenameUUID, "parentUuid": seedCaveatUUID, "timestamp": at.Add(-6 * time.Millisecond).UTC().Format(time.RFC3339Nano),
			"message": map[string]any{"role": "user", "content": "<command-name>/rename</command-name>\n            <command-message>rename</command-message>\n            <command-args>Legion implementer · ACME-7</command-args>"}},
	} {
		data, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		rows += string(data) + "\n"
	}
	return rows
}

// After a restart whose read of the restored transcript keeps failing, here on a sibling project
// it cannot read while the owed Send's own project holds its row, that Send stays owed, undecided
// and held, and is not handed over. A later Send the journal proves new, its message published
// after the journal's newest record of a read of the transcript, waits for the read only until the
// owed Send's bound, unreadBound from the restart's decision: there it goes to Claude Code, past
// the owed Send. Claude Code's resume by session id searches the other projects too, so the read
// reads them, and a sibling it cannot read fails it. The first read that succeeds decides the owed
// Send: taken where its row is, never handed over, and otherwise by its own evidence, here handed
// over once more on the capture's witness, after the later Send. So it goes too from the journal
// every fresh session's first start leaves, whose restored_rows record holds the rows Claude Code
// wrote for the bridge's `/rename` seed: a line published after that record's read can match none
// of them.
func TestALaterSendGoesPastARestartsOwedSendAtItsBound(t *testing.T) {
	capture := JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}
	seeded := time.Now().Add(-time.Minute)
	for _, row := range []struct {
		name  string
		found bool
		// searches is whether the row needs a user that permissions bind, which root is not.
		searches bool
		// fresh is whether the session was started fresh: its journal's restored_rows record holds
		// the seed's rows, which the restored transcript holds too.
		fresh bool
	}{
		{name: "its row, beside a sibling project whose transcript is a directory", found: true},
		{name: "its row, beside a sibling project the read may not search", found: true, searches: true},
		{name: "no row of it, on complete context loss"},
		{name: "its row, after a fresh start that recorded its seed's rows as restored rows", found: true, fresh: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.searches && os.Geteuid() == 0 {
				t.Skip("root searches every directory")
			}
			before := []JournalRecord{capture, {Kind: JournalTranscriptRead}}
			if row.fresh {
				before = []JournalRecord{capture, {Kind: JournalRestoredRows, Rows: []string{seedCaveatUUID, seedRenameUUID}}, {Kind: JournalTranscriptRead}}
			}
			seed, line := earlierHandover(t, before, nil, nil)
			held, clock := &fakeHeld{}, &stopClock{}
			var sibling string
			r := heldRig(t, held, &journalFiles{}, clock, seed, func(config string) {
				rows := ""
				if row.fresh {
					rows += seedRows(t, seeded)
				}
				if row.found {
					rows += nativeRow(dispatchUUID)
				}
				if rows != "" {
					writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), rows)
				}
				sibling = filepath.Join(config, "projects", "sibling")
				if !row.searches {
					// A directory where the transcript file goes fails every read of it.
					if err := os.MkdirAll(filepath.Join(sibling, sessionID+".jsonl"), 0o700); err != nil {
						t.Fatal(err)
					}
					return
				}
				if err := os.MkdirAll(sibling, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(sibling, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(sibling, 0o700) })
			})
			within(t, r, "the owed mark", func() bool { return r.journalHolds(JournalOwed, dispatchUUID) != nil })
			r.reported(held, heldCall{method: "Message", message: "dispatch-send", reason: HeldUndecidedInput})
			later := r.dialInbox()
			later.writeLine(publishedSend("later", otherUUID, "dispatch-later", time.Now().Add(time.Minute)))
			afterNativeRead(t, r)
			clock.raise(unreadBound - time.Millisecond)
			if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(otherUUID) > 0 }) {
				t.Fatalf("the later Send was handed over before the owed Send's bound; the bridge logged:\n%s", r.log)
			}
			clock.raise(unreadBound)
			within(t, r, "the later Send handed over at the owed Send's bound", func() bool { return r.writes(otherUUID) == 1 })
			r.stepEnds()
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("the owed Send was handed over %d times while reads failed", n)
			}
			if record := r.journalHolds(JournalTake, dispatchUUID); record != nil {
				t.Fatalf("the owed Send was taken while reads failed: %+v", record)
			}
			if calls := held.taken(); slices.Contains(calls, heldCall{method: "Message", message: "dispatch-send", reason: HeldNone}) {
				t.Fatalf("the owed Send's hold ended while reads failed:\n%s", heldCallsString(calls))
			}
			if row.searches {
				if err := os.Chmod(sibling, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.RemoveAll(sibling); err != nil {
				t.Fatal(err)
			}
			// The owed Send's next read waits unreadBound at most, from no later than its bound.
			clock.raise(2 * unreadBound)
			want := 0
			if row.found {
				// The native read (decideLate) and the read of the restored transcript (owedReadEnded)
				// each take it on its row, and the clock's raise starts both, so either may end first.
				within(t, r, "the owed Send taken on its row", func() bool {
					take := r.journalHolds(JournalTake, dispatchUUID)
					return take != nil && take.Evidence == JournalEvidenceRow
				})
			} else {
				want = 1
				within(t, r, "the owed Send handed over once more", func() bool { return r.writes(dispatchUUID) == 1 })
				r.stepEnds()
				if !strings.Contains(r.recorded(), "in "+string(bytes.TrimRight(line, "\n"))) {
					t.Fatalf("Claude Code did not read the owed Send's exact line:\n%s", r.recorded())
				}
				var order []string
				for _, l := range strings.Split(r.recorded(), "\n") {
					for _, uuid := range []string{otherUUID, dispatchUUID} {
						if strings.HasPrefix(l, "in ") && strings.Contains(l, `"type":"user"`) && strings.Contains(l, `"uuid":"`+uuid+`"`) {
							order = append(order, uuid)
						}
					}
				}
				if !slices.Equal(order, []string{otherUUID, dispatchUUID}) {
					t.Fatalf("Claude Code read the Sends in the order %v, want the later Send before the owed one", order)
				}
			}
			r.quiet()
			if n := r.writes(dispatchUUID); n != want {
				t.Fatalf("the owed Send was handed over %d times, want %d", n, want)
			}
			if n := r.writes(otherUUID); n != 1 {
				t.Fatalf("the later Send was handed over %d times, want once", n)
			}
		})
	}
}

// owedWithAWaitingSend is a restart that left the Send an earlier bridge handed over owed, with its
// whole context lost and no row of it, since every read of the restored transcript fails on a
// sibling project; a Send published before the journal's newest read waits with it past its
// bound; and the clock raised until the owed Send's read starts unreadBound after its last failed
// read, at 61 s, and the native transcript's at 32 s. prepare, where set, readies the Claude
// configuration directory too. It answers the rig, its clock and the sibling project.
func owedWithAWaitingSend(t *testing.T, prepare func(config string)) (*rig, *stopClock, string) {
	t.Helper()
	seed, _ := earlierHandover(t, []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}, {Kind: JournalTranscriptRead}}, nil, nil)
	clock := &stopClock{}
	var sibling string
	r := heldRig(t, &fakeHeld{}, &journalFiles{}, clock, seed, func(config string) {
		sibling = filepath.Join(config, "projects", "sibling")
		// A directory where the transcript file goes fails every read of it.
		if err := os.MkdirAll(filepath.Join(sibling, sessionID+".jsonl"), 0o700); err != nil {
			t.Fatal(err)
		}
		if prepare != nil {
			prepare(config)
		}
	})
	within(t, r, "the owed mark", func() bool { return r.journalHolds(JournalOwed, dispatchUUID) != nil })
	inbox := r.dialInbox()
	inbox.writeLine(publishedSend("old", oldSendUUID, "dispatch-old", time.Now().Add(-time.Hour)))
	afterNativeRead(t, r)
	// The owed Send's reads start at 1, 3, 7, 15 and 31 s, each after the one before it ended; the
	// owed Send's bound passes at 30 s, and the read at 31 s sets the next 30 s on.
	var at time.Duration
	for n := 1; n <= 5; n++ {
		r.owedWait(n, readBackoff(n))
		at += readBackoff(n)
		clock.raise(at)
		r.owedReadEnds(n, true)
	}
	r.owedWait(6, unreadBound)
	r.logged("Envoy delivery old waits with the restart's owed attempts")
	inbox.undecidedAnswer("old")
	return r, clock, sibling
}

// handedInOrder fails t unless Claude Code read the owed Send's replay and then the Send that
// waited with it, each once.
func handedInOrder(t *testing.T, r *rig) {
	t.Helper()
	var order []string
	for _, l := range strings.Split(r.recorded(), "\n") {
		for _, uuid := range []string{dispatchUUID, oldSendUUID} {
			if strings.HasPrefix(l, "in ") && strings.Contains(l, `"type":"user"`) && strings.Contains(l, `"uuid":"`+uuid+`"`) {
				order = append(order, uuid)
			}
		}
	}
	if !slices.Equal(order, []string{dispatchUUID, oldSendUUID}) {
		t.Fatalf("Claude Code read %v, want the owed Send's replay and then the Send that waited with it, each once:\n%s", order, claudeRead(r.recorded()))
	}
}

// After a restart whose read of the restored transcript fails, a Send the journal does not prove
// new waits with the owed Send past its bound. The first read that succeeds decides both, here a
// read of the native transcript while the owed Send's next read is still 30 s off on the bridge's
// clock: that read starts the owed Send's own read at once, so the owed Send, lost with its whole
// context, is handed over once more first, and the Send that waited with it after, each once. A
// build that releases the waiting Send at the native read hands it over then, and leaves the owed
// Send undecided until its read 30 s later.
func TestTheFirstGoodReadDecidesARestartsOwedSendBeforeWhatWaitedWithIt(t *testing.T) {
	r, clock, sibling := owedWithAWaitingSend(t, nil)
	if err := os.RemoveAll(sibling); err != nil {
		t.Fatal(err)
	}
	clock.raise(unreadBound + 2*rereadDelay)
	within(t, r, "the owed Send handed over once more at the first good read", func() bool { return r.writes(dispatchUUID) == 1 })
	within(t, r, "the Send that waited with it handed over", func() bool { return r.writes(oldSendUUID) == 1 })
	// The Send that waited goes to Claude Code queued behind the replay, which runs both in its turn.
	r.stepEnds()
	r.quiet()
	handedInOrder(t, r)
}

// Where the native transcript can be read again while the read of the restored transcript still
// fails, here on a subagent file it cannot read, the owed Send stays owed, and a Send that waits
// with it stays held too: neither reaches Claude Code until a read decides the owed Send. Then the
// owed Send is handed over once more first, and the Send that waited with it after, each once. A
// build that releases the waiting Send at the native read hands it over while the owed Send is
// still undecided.
func TestASendThatWaitsWithARestartsOwedSendStaysHeldUntilARecoveryReadDecidesIt(t *testing.T) {
	var subagent string
	r, clock, sibling := owedWithAWaitingSend(t, func(config string) {
		// A directory where a subagent file goes fails each read of the restored transcript, which
		// reads the subagent files, and no read of the native transcript, which does not.
		subagent = sidechainFile(config)
		if err := os.MkdirAll(subagent, 0o700); err != nil {
			t.Fatal(err)
		}
	})
	if err := os.RemoveAll(sibling); err != nil {
		t.Fatal(err)
	}
	clock.raise(unreadBound + 2*rereadDelay)
	r.logged("bytes of the native transcript in")
	if testwait.Holds(time.Second, 5*time.Millisecond, func() bool { return r.writes(oldSendUUID)+r.writes(dispatchUUID) > 0 }) {
		t.Fatalf("Claude Code read a Send while the owed Send stayed undecided:\n%s", claudeRead(r.recorded()))
	}
	if err := os.RemoveAll(subagent); err != nil {
		t.Fatal(err)
	}
	clock.raise(2*unreadBound + rereadDelay)
	within(t, r, "the owed Send handed over once more", func() bool { return r.writes(dispatchUUID) == 1 })
	within(t, r, "the Send that waited with it handed over", func() bool { return r.writes(oldSendUUID) == 1 })
	r.stepEnds()
	r.quiet()
	handedInOrder(t, r)
}

// Only the lines that waited with a restart's owed Send wait for its decision. A Send the journal
// proves new that comes once a read of the native transcript has loaded the restored transcript,
// while the read that decides the owed Send still fails, goes to Claude Code at once, as any line
// the journal proves new goes past the owed Send at its bound; the owed Send stays owed, and the
// line that waited with it stays held, until a read of the restored transcript decides the owed
// Send. Then the owed Send is handed over once more and the line that waited after it, each once,
// and the new Send is not handed over again. A build that holds the new Send with the waiting
// lines hands it over only after that read.
func TestANewSendGoesPastARestartsOwedSendWhileWhatWaitedWithItStaysHeld(t *testing.T) {
	var subagent string
	r, clock, sibling := owedWithAWaitingSend(t, func(config string) {
		// A directory where a subagent file goes fails each read of the restored transcript, which
		// reads the subagent files, and no read of the native transcript, which does not.
		subagent = sidechainFile(config)
		if err := os.MkdirAll(subagent, 0o700); err != nil {
			t.Fatal(err)
		}
	})
	if err := os.RemoveAll(sibling); err != nil {
		t.Fatal(err)
	}
	clock.raise(unreadBound + 2*rereadDelay)
	r.logged("bytes of the native transcript in")
	// The read of the restored transcript that read starts fails on the subagent file.
	r.owedReadEnds(6, true)
	later := r.dialInbox()
	later.writeLine(publishedSend("later", otherUUID, "dispatch-later", time.Now().Add(time.Minute)))
	within(t, r, "the new Send handed over past the owed Send", func() bool { return r.writes(otherUUID) == 1 })
	r.stepEnds()
	if n := r.writes(dispatchUUID) + r.writes(oldSendUUID); n != 0 || strings.Contains(r.log.String(), "a read of the restored transcript succeeded") {
		t.Fatalf("the owed Send was decided, or the line that waited with it handed over, while the read of the restored transcript failed:\n%s", claudeRead(r.recorded()))
	}
	if err := os.RemoveAll(subagent); err != nil {
		t.Fatal(err)
	}
	clock.raise(2*unreadBound + rereadDelay)
	within(t, r, "the owed Send handed over once more", func() bool { return r.writes(dispatchUUID) == 1 })
	within(t, r, "the Send that waited with it handed over", func() bool { return r.writes(oldSendUUID) == 1 })
	r.stepEnds()
	r.quiet()
	handedInOrder(t, r)
	if n := r.writes(otherUUID); n != 1 {
		t.Fatalf("Claude Code read the new Send %d times, want once:\n%s", n, claudeRead(r.recorded()))
	}
}

// A restart's owed Send lets no later Send past it without the read of the restored transcript
// where the first-start rule may need that read: the journal holds no earlier start's record of
// such a read, so a hand-over before this start's read would make this run's rows the rule's at
// the next start. There the later Send waits for the read within its own bound, and is refused at
// it, unwritten, as any delivery no read decided.
func TestARestartsOwedSendHoldsALaterSendWhereTheFirstStartRuleMayNeedTheRead(t *testing.T) {
	capture := JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}
	for _, row := range []struct {
		name   string
		before []JournalRecord
	}{
		{name: "no record of a read of the transcript", before: []JournalRecord{capture}},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, _ := earlierHandover(t, row.before, nil, nil)
			clock := &stopClock{}
			r := restartRig(t, &journalFiles{}, clock, readAhead, seed, func(config string) {
				// A directory where the transcript file goes fails every read of it.
				if err := os.MkdirAll(filepath.Join(config, "projects", "unreadable", sessionID+".jsonl"), 0o700); err != nil {
					t.Fatal(err)
				}
			}, "-p", "--resume", sessionID)
			within(t, r, "the owed mark", func() bool { return r.journalHolds(JournalOwed, dispatchUUID) != nil })
			later := r.dialInbox()
			later.writeLine(marked("later", otherUUID, sendScript))
			afterNativeRead(t, r)
			clock.raise(unreadBound)
			if testwait.Holds(time.Second, 5*time.Millisecond, func() bool { return r.writes(otherUUID) > 0 }) {
				t.Fatalf("the later Send was handed over while no read of the restored transcript had succeeded; the bridge logged:\n%s", r.log)
			}
			later.refusedAs("later", codeTranscriptUnread)
			r.quiet()
			if n := r.writes(otherUUID); n != 0 {
				t.Fatalf("the later Send was handed over %d times", n)
			}
		})
	}
}

// Past a restart's owed Send's bound, from a journal whose restored_rows record still holds a row
// of a bridge that kept no journal, a person's Send of that row's words, published no later than
// restoredSkew after the row was written, is no Send the journal proves new: it waits with the
// owed Send, answered undecided and never handed over while reads fail. The first read that
// succeeds loads the row, and the first-start rule refuses the Send on it, naming the row, with no
// take, so it is never written. A build that holds every later Send behind such a record refuses
// this one at its own bound before any read succeeds; one that lets it past at the owed Send's
// bound hands it to Claude Code, whose row the restored transcript may already hold.
func TestARestartsOwedSendHoldsASendARestoredRowMayMatchUntilTheFirstStartRuleRefusesIt(t *testing.T) {
	const words = "Load row: a Send a row of a bridge that kept no journal may hold."
	const minted = "b57d6e8f-a091-4c2d-8e3f-5a6b7c8d9e0f"
	issued := time.Now().Add(-time.Minute)
	send := upgradeSend(t, countX1Message, words, issued)
	id, uuid := send["id"].(string), send["uuid"].(string)
	seed, _ := earlierHandover(t, []JournalRecord{{Kind: JournalRestoredRows, Rows: []string{minted}}, {Kind: JournalTranscriptRead}}, nil, nil)
	held, clock := &fakeHeld{}, &stopClock{}
	var sibling string
	r := heldRig(t, held, &journalFiles{}, clock, seed, func(config string) {
		writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"),
			nativeRow(dispatchUUID)+mintedRow(t, minted, "", issued.Add(time.Second), textBlock(words)))
		sibling = filepath.Join(config, "projects", "sibling")
		// A directory where the transcript file goes fails every read of it.
		if err := os.MkdirAll(filepath.Join(sibling, sessionID+".jsonl"), 0o700); err != nil {
			t.Fatal(err)
		}
	})
	within(t, r, "the owed mark", func() bool { return r.journalHolds(JournalOwed, dispatchUUID) != nil })
	inbox := r.dialInbox()
	inbox.writeLine(send)
	afterNativeRead(t, r)
	clock.raise(unreadBound)
	if testwait.Holds(time.Second, 5*time.Millisecond, func() bool { return r.writes(uuid) > 0 }) {
		t.Fatalf("Claude Code read the Send past the owed Send's bound while reads failed:\n%s", claudeRead(r.recorded()))
	}
	within(t, r, "the Send to wait with the owed Send", func() bool {
		return strings.Contains(r.log.String(), "Envoy delivery "+id+" waits with the restart's owed attempts")
	})
	inbox.undecidedAnswer(id)
	if err := os.RemoveAll(sibling); err != nil {
		t.Fatal(err)
	}
	clock.raise(2 * unreadBound)
	within(t, r, "the first-start rule's refusal naming the restored row", func() bool {
		refusal := r.journalHolds(JournalWordsMatched, uuid)
		return refusal != nil && refusal.Row == minted
	})
	r.quiet()
	if take := r.journalHolds(JournalTake, uuid); take != nil {
		t.Fatalf("the journal holds a take of the Send the first-start rule refused: %+v", take)
	}
	if n := r.writes(uuid); n != 0 {
		t.Fatalf("Claude Code read the Send the first-start rule refused %d times:\n%s", n, claudeRead(r.recorded()))
	}
}

// oldSendUUID is the attempt of a person's Send whose message was published before the journal's
// newest record of a read of the transcript, so that the journal does not prove its line new.
const oldSendUUID = "6b6b6b6b-6b6b-4b6b-8b6b-6b6b6b6b6b61"

// owedPastBound starts a restart that leaves the Send of dispatchUUID owed, its read failing on a
// sibling project, from a journal that holds a record of an earlier start's read of the transcript
// and no capture start, so that the first read that succeeds leaves that Send undecided and hands
// it over no more. rows, where set, is the restored transcript. It writes line, which waits for
// the read, raises the clock to the owed Send's bound, and answers the rig, its clock, its held
// reporter, the line's client and the sibling project, which the caller removes to let reads
// succeed.
func owedPastBound(t *testing.T, rows string, line map[string]any) (*rig, *stopClock, *fakeHeld, *inboxClient, string) {
	t.Helper()
	return owedPastBoundAfter(t, JournalRecord{Kind: JournalTranscriptRead}, rows, line)
}

// owedPastBoundAfter is owedPastBound from a journal whose record of the earlier start's read is
// read.
func owedPastBoundAfter(t *testing.T, read JournalRecord, rows string, line map[string]any) (*rig, *stopClock, *fakeHeld, *inboxClient, string) {
	t.Helper()
	seed, _ := earlierHandover(t, []JournalRecord{read}, nil, nil)
	held, clock := &fakeHeld{}, &stopClock{}
	var sibling string
	r := heldRig(t, held, &journalFiles{}, clock, seed, func(config string) {
		if rows != "" {
			writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), rows)
		}
		sibling = filepath.Join(config, "projects", "sibling")
		// A directory where the transcript file goes fails every read of it.
		if err := os.MkdirAll(filepath.Join(sibling, sessionID+".jsonl"), 0o700); err != nil {
			t.Fatal(err)
		}
	})
	within(t, r, "the owed mark", func() bool { return r.journalHolds(JournalOwed, dispatchUUID) != nil })
	inbox := r.dialInbox()
	inbox.writeLine(line)
	afterNativeRead(t, r)
	clock.raise(unreadBound)
	return r, clock, held, inbox, sibling
}

// Past a restart's owed Send's bound, a delivery the journal does not prove new waits with that
// Send: a person's Send published before the journal's newest record of a read of the transcript,
// whose earlier attempt's records a rewrite may have dropped; another attempt of the owed Send's
// own message; and an older plugin's card of a Send the bridge holds no attempt of. A failed read
// proves no absence, so none reaches Claude Code while reads fail: a marked line is answered
// undecided and a card refused as a held line, each held as undecided input. The first read that
// succeeds decides it: one whose row it finds never runs, and one whose row it lacks runs once. A
// marked line its row decides is taken, and its client, which holds it on its undecided answer,
// reads that take's settled line. A build that lets such a delivery go past at the bound hands it
// over while reads fail.
func TestADeliveryTheJournalDoesNotProveNewWaitsWithARestartsOwedSend(t *testing.T) {
	for _, kind := range []struct {
		name                string
		line                func() map[string]any
		id, uuid, row, held string
		card                bool
	}{
		{name: "a Send published before the journal's newest read",
			line: func() map[string]any {
				return publishedSend("old", oldSendUUID, "dispatch-old", time.Now().Add(-time.Hour))
			},
			id: "old", uuid: oldSendUUID, row: oldSendUUID, held: "dispatch-old"},
		{name: "another attempt of the owed Send's message",
			line: func() map[string]any {
				return publishedSend("send-2", exactUUID, "dispatch-send", time.Now().Add(time.Minute))
			},
			id: "send-2", uuid: exactUUID, row: exactUUID},
		{name: "an older plugin's card of a Send the bridge holds no attempt of",
			line: func() map[string]any {
				return releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, releasedCardBody))
			},
			id: releasedCardEvent, uuid: heldTag(releasedCardEvent), row: heldTag(releasedCardMessage), held: releasedCardMessage, card: true},
	} {
		for _, found := range []bool{false, true} {
			t.Run(kind.name+map[bool]string{false: ", no row", true: ", its row"}[found], func(t *testing.T) {
				rows := ""
				if found {
					rows = nativeRow(kind.row)
				}
				r, clock, held, inbox, sibling := owedPastBound(t, rows, kind.line())
				if testwait.Holds(time.Second, 5*time.Millisecond, func() bool { return r.writes(kind.uuid) > 0 }) {
					t.Fatalf("Claude Code read the delivery past the owed Send's bound while reads failed:\n%s", claudeRead(r.recorded()))
				}
				within(t, r, "the delivery to wait with the owed Send", func() bool {
					return strings.Contains(r.log.String(), "Envoy delivery "+kind.id+" waits with the restart's owed attempts")
				})
				if kind.card {
					if got := inbox.answer(); got.ID != kind.id || got.OK || got.Error != errHeldLine.Error() {
						t.Fatalf("the card was answered %+v, want refused as a held line", got)
					}
				} else {
					inbox.undecidedAnswer(kind.id)
				}
				if kind.held != "" {
					r.reported(held, heldCall{method: "Message", message: kind.held, reason: HeldUndecidedInput})
				}
				if err := os.RemoveAll(sibling); err != nil {
					t.Fatal(err)
				}
				clock.raise(2 * unreadBound)
				want := 0
				switch {
				case !found:
					want = 1
					within(t, r, "the delivery handed over once", func() bool { return r.writes(kind.uuid) == 1 })
					r.stepEnds()
				case kind.card:
					// The row is the older client's own line of the Send, whose UUID is the message's
					// tag, so the card is answered from that line's take on its row.
					within(t, r, "the take of the card's Send on its row", func() bool {
						take := r.journalHolds(JournalTake, kind.row)
						return take != nil && take.Evidence == JournalEvidenceRow
					})
				default:
					within(t, r, "the take on its row", func() bool { return r.journalHolds(JournalTake, kind.uuid) != nil })
					r.receiptClient("receipts").receiptsOf(JournalAckSettled, kind.id)
				}
				r.quiet()
				if n := r.writes(kind.uuid); n != want {
					t.Fatalf("Claude Code read the delivery %d times, want %d:\n%s", n, want, claudeRead(r.recorded()))
				}
			})
		}
	}
}

// A stop while a Send waits with a restart's owed Send past its bound records its intent for that
// Send too, as for the owed Send (owedRecords), and the first read that succeeds decides it by
// that intent: taken where its row is, and otherwise withdrawn with the stop's words, late, which
// its client, holding it on its undecided answer, reads as a refused line that says so. Either way
// it never reaches Claude Code, neither told withdrawn where a Claude Code may have run it nor run
// after the person stopped it. A build that records no intent for it hands it over once that read
// finds no row.
func TestAStopTargetsASendThatWaitsWithARestartsOwedSend(t *testing.T) {
	for _, found := range []bool{false, true} {
		t.Run(map[bool]string{false: "no row: withdrawn, late", true: "its row: taken"}[found], func(t *testing.T) {
			rows := ""
			if found {
				rows = nativeRow(oldSendUUID)
			}
			r, clock, _, old, sibling := owedPastBound(t, rows, publishedSend("old", oldSendUUID, "dispatch-old", time.Now().Add(-time.Hour)))
			old.undecidedAnswer("old")
			w := r.idleWatch()
			r.prompt("prompt", "cancelscript queued,started,init,echo,line:P-started,waitinterrupt,aborted:self")
			turn := w.turnState("watch", true)
			r.logged(notJSONLogged("P-started"))
			stop := r.requestStop("stop", turn)
			r.waitInterrupts(1)
			stop.stopAnswer("stop", "stopped")
			within(t, r, "the stop's intent for the waiting Send", func() bool {
				intent := r.journalHolds(JournalStopTarget, oldSendUUID)
				return intent != nil && intent.DispatchMessageID == "dispatch-old"
			})
			if err := os.RemoveAll(sibling); err != nil {
				t.Fatal(err)
			}
			clock.raise(2 * unreadBound)
			if testwait.Holds(2*time.Second, 5*time.Millisecond, func() bool { return r.writes(oldSendUUID) != 0 }) {
				t.Fatalf("Claude Code read the Send the stop targeted:\n%s", claudeRead(r.recorded()))
			}
			if found {
				within(t, r, "the take on its row", func() bool { return r.journalHolds(JournalTake, oldSendUUID) != nil })
				if record := r.journalHolds(JournalWithdrawn, oldSendUUID); record != nil {
					t.Fatalf("the Send whose row the read found was withdrawn: %+v", record)
				}
				return
			}
			within(t, r, "the late withdrawal", func() bool { return r.journalHolds(JournalWithdrawn, oldSendUUID) != nil })
			intent := r.journalHolds(JournalStopTarget, oldSendUUID)
			if got := r.receiptClient("receipts").receiptsOf(JournalAckRefused, "old")["old"]; got.UUID != oldSendUUID || !got.Withdrawn || got.Error != intent.Reason {
				t.Fatalf("the withdrawn Send's refused receipts line is %+v, want a withdrawal with the stop's words %q", got, intent.Reason)
			}
		})
	}
}

// storedAgent is an agent's message of uuid (agentsMessage) whose line gives stored, where set, as
// the time Envoy's stream stored its frame (InboxDelivery.StoredAt), in RFC 3339 with nanoseconds
// as the relay's Envoy-Stored-At header carries it.
func storedAgent(id, uuid string, stored time.Time) map[string]any {
	line := agentsMessage(id, uuid, sendScript)
	if !stored.IsZero() {
		line["stored_at"] = stored.UTC().Format(time.RFC3339Nano)
	}
	return line
}

// Past a restart's owed Send's bound, an agent's message goes past that Send only on a time no
// sending host set: the time Envoy's stream stored its frame, which the NATS server stamps and the
// plugin carries as stored_at. Stored later than the journal's newest record of a read of the
// transcript by more than the clocks may differ, it is new, since any hand-over of it came after
// that record and no rewrite drops such a hand-over, and it goes to Claude Code at the bound.
// Stored before that record, or with no stored time, as a notice or a phase reminder has none, it
// waits with the owed Send, answered undecided, for the first read that succeeds, which hands it
// over once where it finds no row. A bridge that reads no stored time holds every agent's message
// so.
func TestAnAgentsMessageGoesPastARestartsOwedSendOnlyByItsStreamsTime(t *testing.T) {
	for _, row := range []struct {
		name string
		// stored is when the stream stored the frame, from now; zero gives the line no stored time.
		stored time.Duration
		past   bool
	}{
		{name: "stored after the journal's newest read", stored: time.Minute, past: true},
		{name: "stored before the journal's newest read", stored: -time.Hour},
		{name: "no stored time"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var stored time.Time
			if row.stored != 0 {
				stored = time.Now().Add(row.stored)
			}
			r, clock, _, inbox, sibling := owedPastBound(t, "", storedAgent("agent", agentUUID, stored))
			if row.past {
				within(t, r, "the agent's message handed over at the owed Send's bound", func() bool { return r.writes(agentUUID) == 1 })
				r.stepEnds()
				if got := inbox.answer(); got.ID != "agent" || !got.OK {
					t.Fatalf("the agent's message was answered %+v, want taken", got)
				}
				if n := r.writes(dispatchUUID); n != 0 {
					t.Fatalf("the owed Send was handed over %d times while reads failed", n)
				}
			} else {
				if testwait.Holds(time.Second, 5*time.Millisecond, func() bool { return r.writes(agentUUID) > 0 }) {
					t.Fatalf("Claude Code read the agent's message past the owed Send's bound while reads failed:\n%s", claudeRead(r.recorded()))
				}
				within(t, r, "the agent's message to wait with the owed Send", func() bool {
					return strings.Contains(r.log.String(), "Envoy delivery agent waits with the restart's owed attempts")
				})
				inbox.undecidedAnswer("agent")
				if err := os.RemoveAll(sibling); err != nil {
					t.Fatal(err)
				}
				clock.raise(2 * unreadBound)
				within(t, r, "the agent's message handed over once a read succeeds", func() bool { return r.writes(agentUUID) == 1 })
				r.stepEnds()
			}
			r.quiet()
			if n := r.writes(agentUUID); n != 1 {
				t.Fatalf("Claude Code read the agent's message %d times, want once:\n%s", n, claudeRead(r.recorded()))
			}
		})
	}
}

// A marked line that waits with a restart's owed Send past its bound, here another attempt of
// that Send's own message, and that the first read that succeeds finds superseded, since the
// restored transcript holds the owed attempt's row, gets the superseded answer a pending line gets:
// its client, which holds it on its undecided answer, reads it as a refused receipts line with that
// answer's words, which is no withdrawal. It is never written. A build that answers only a pending
// line superseded leaves that client holding it with no line.
func TestASupersededLineThatWaitedWithARestartsOwedSendGetsItsRefusedLine(t *testing.T) {
	r, clock, _, inbox, sibling := owedPastBound(t, nativeRow(dispatchUUID), publishedSend("send-2", exactUUID, "dispatch-send", time.Now().Add(time.Minute)))
	within(t, r, "the line to wait with the owed Send", func() bool {
		return strings.Contains(r.log.String(), "Envoy delivery send-2 waits with the restart's owed attempts")
	})
	inbox.undecidedAnswer("send-2")
	receipts := r.receiptClient("receipts")
	if err := os.RemoveAll(sibling); err != nil {
		t.Fatal(err)
	}
	clock.raise(2 * unreadBound)
	why := "the native transcript records a row of another attempt of the message of " + exactUUID
	r.logged("Envoy delivery send-2 is superseded: " + why)
	if got := receipts.receiptsOf(JournalAckRefused, "send-2")["send-2"]; got.UUID != exactUUID || got.Count != 1 || got.Withdrawn || !strings.HasPrefix(got.Error, why) {
		t.Fatalf("the superseded line's refused receipts line is %+v, want its first refusal, with the superseded answer's words and no withdrawal", got)
	}
	r.quiet()
	if n := r.writes(exactUUID); n != 0 {
		t.Fatalf("Claude Code read the superseded line %d times", n)
	}
}

// After a rewrite dropped the hand-over of an agent's message, Envoy may store its frame again, a
// kept lane's copy, under the same event id and with a stored time of the copy's own, later than
// the journal's newest record of a read of the transcript. That record keeps the event id
// (JournalDropped), so past a restart's owed Send's bound the copy's stored time proves it no
// newer than its hand-over: it waits with the owed Send, answered undecided, and the first read
// that succeeds decides it, taken where its row is and never run again, and handed over once where
// the row is gone. A build that keeps no such id lets the copy past at the bound while reads fail.
func TestACopyOfADroppedHandoverStoredAfterTheReadWaitsWithARestartsOwedSend(t *testing.T) {
	read := JournalRecord{Kind: JournalTranscriptRead, Dropped: []JournalDropped{{ID: "agent", At: time.Now().Add(-time.Hour)}}}
	for _, found := range []bool{false, true} {
		t.Run(map[bool]string{false: "no row: handed over once", true: "its row: never run"}[found], func(t *testing.T) {
			rows := ""
			if found {
				rows = nativeRow(agentUUID)
			}
			r, clock, _, inbox, sibling := owedPastBoundAfter(t, read, rows, storedAgent("agent", agentUUID, time.Now().Add(time.Minute)))
			if testwait.Holds(time.Second, 5*time.Millisecond, func() bool { return r.writes(agentUUID) > 0 }) {
				t.Fatalf("Claude Code read the copy past the owed Send's bound while reads failed:\n%s", claudeRead(r.recorded()))
			}
			within(t, r, "the copy to wait with the owed Send", func() bool {
				return strings.Contains(r.log.String(), "Envoy delivery agent waits with the restart's owed attempts")
			})
			inbox.undecidedAnswer("agent")
			if err := os.RemoveAll(sibling); err != nil {
				t.Fatal(err)
			}
			clock.raise(2 * unreadBound)
			want := 0
			if found {
				within(t, r, "the copy taken on its row", func() bool {
					take := r.journalHolds(JournalTake, agentUUID)
					return take != nil && take.Evidence == JournalEvidenceRow
				})
			} else {
				want = 1
				within(t, r, "the copy handed over once a read succeeds", func() bool { return r.writes(agentUUID) == 1 })
				r.stepEnds()
			}
			r.quiet()
			if n := r.writes(agentUUID); n != want {
				t.Fatalf("Claude Code read the copy %d times, want %d:\n%s", n, want, claudeRead(r.recorded()))
			}
		})
	}
}

// Across a journal rewrite, the first capture start after an owed Send's handover
// ends the subagent rows that count against it, and a rewrite keeps that start, though no
// unsettled handover names its capture and a later capture has started (keptJournal). Here the
// bridge whose read failed left the Send owed, handed a later Send over, whose turn started a
// subagent, and was followed by a third bridge, whose journal, once a read found the later Send's
// row, rewrote itself. The next restart reads a transcript without the owed Send: the subagent's
// rows, written after the second bridge's capture started, bar nothing, and the Send is handed
// over once more, once.
func TestARewriteKeepsTheCaptureStartThatEndsAnOwedSendsSubagentRows(t *testing.T) {
	owed, line := earlierHandover(t, []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}},
		[]JournalRecord{{Kind: JournalOwed, ID: "send", UUID: dispatchUUID}}, nil)
	laterLine, err := userLine(sendScript, nil, otherUUID)
	if err != nil {
		t.Fatal(err)
	}
	later := []JournalRecord{
		{Kind: JournalHandover, ID: "later", UUID: otherUUID, DispatchMessageID: "dispatch-later", Line: laterLine, ReceiptRequired: true, CaptureID: "second"},
		{Kind: JournalTake, ID: "later", UUID: otherUUID, Evidence: JournalEvidenceEcho},
		{Kind: JournalDecided, ID: "later", UUID: otherUUID, Outcome: JournalOutcomeTaken, RowFound: true},
	}
	r := restartRig(t, &journalFiles{}, nil, readAhead, nil, func(config string) {
		cfg := Config{Env: []string{"CLAUDE_CONFIG_DIR=" + config}, SessionID: sessionID}
		path, err := cfg.JournalPath()
		if err != nil {
			t.Fatal(err)
		}
		seedJournal(t, cfg, owed)
		seedJournal(t, cfg, append([]JournalRecord{{Kind: JournalCaptureStart, CaptureID: "second", ClaudeVersion: fakeClaudeVersion}}, later...))
		records := journalRead(t, path)
		laterAt := records[slices.IndexFunc(records, func(r JournalRecord) bool { return r.Kind == JournalHandover && r.UUID == otherUUID })].At
		// The later Send's turn starts a subagent; the third bridge's capture starts after the
		// subagent's rows, at most 2 ms on.
		subagentAt := laterAt.Add(time.Millisecond)
		writeRestored(t, sidechainFile(config), sidechainRows(subagentAt))
		time.Sleep(time.Until(subagentAt.Add(time.Millisecond)))
		seedJournal(t, cfg, []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "third", ClaudeVersion: fakeClaudeVersion}})
		j, err := OpenJournal(context.Background(), JournalOptions{Path: path, Holds: func(a JournalAttempt) (bool, error) { return a.ID == "later", nil }})
		if err != nil {
			t.Fatal(err)
		}
		if err := j.Close(); err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(journalRead(t, path), func(r JournalRecord) bool { return r.UUID == otherUUID }) {
			t.Fatalf("the rewrite kept a record of the later Send, whose row a read found: %+v", journalRead(t, path))
		}
	}, "-p", "--resume", sessionID)
	within(t, r, "the owed Send handed over once more", func() bool { return r.writes(dispatchUUID) == 1 })
	r.stepEnds()
	r.quiet()
	if n := r.writes(dispatchUUID); n != 1 || !strings.Contains(r.recorded(), "in "+string(bytes.TrimRight(line, "\n"))) {
		t.Fatalf("Claude Code read %d frames of the Send, want the exact recorded line once:\n%s\nthe bridge logged:\n%s", n, r.recorded(), r.log)
	}
}

// Complete context loss: only a response of the capture the handover names bars the replay. The
// restarted Claude Code calls its model through the restarted bridge's own capture, here while the
// restart still waits for the dead Claude Code's end: that response went to a Claude Code that
// resumed from a transcript without the frame, and the frame is still handed over once more.
func TestAStartUpResponseOfTheRestartedCaptureBarsNoReplay(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()
	const pid = 4242
	var gone atomic.Bool
	readProc := func(path string) ([]byte, error) {
		if path != fmt.Sprintf("/proc/%d/stat", pid) {
			return os.ReadFile(path)
		}
		if gone.Load() {
			return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
		}
		return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrPermission}
	}
	seed, line := earlierHandover(t, []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}},
		[]JournalRecord{{Kind: JournalTake, ID: "send", UUID: dispatchUUID, Evidence: JournalEvidenceEcho}},
		func(h *JournalRecord) { h.ClaudePID, h.ClaudeStart = pid, "boot:1" })
	r := startRigWith(t, append([]string{"ANTHROPIC_BASE_URL=" + upstream.URL}, readAhead...), nil, func(cfg *Config) {
		cfg.journalFile, cfg.readProc = (&journalFiles{}).open, readProc
		seedJournal(t, *cfg, seed)
	}, "-p", "--resume", sessionID)
	r.logged("still runs is unknown")
	r.waitFor("Claude Code's environment", func() bool { return strings.Contains(r.recorded(), "env ANTHROPIC_BASE_URL=") })
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	resp, err := (&http.Client{Transport: transport}).Post(r.recordedEnv("ANTHROPIC_BASE_URL")+"/v1/messages", "application/json", strings.NewReader(`{"model":"fake"}`))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	handover := r.journalHolds(JournalHandover, dispatchUUID).Seq
	r.waitFor("the start-up call's response record", func() bool {
		for _, record := range r.journal() {
			if record.Kind == JournalResponse && record.CaptureID != "capture" && record.Seq > handover {
				return true
			}
		}
		return false
	})
	if r.journalHolds(JournalDecided, dispatchUUID) != nil {
		t.Fatal("the restart decided before the start-up call's response was recorded")
	}
	gone.Store(true)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, sendScript))
	r.takenOnceSynced(inbox, "send")
	r.stepEnds()
	if n := r.writes(dispatchUUID); n != 1 || !strings.Contains(r.recorded(), "in "+string(bytes.TrimRight(line, "\n"))) {
		t.Fatalf("Claude Code read %d frames of the Send, want the exact recorded line once:\n%s\nthe bridge logged:\n%s", n, r.recorded(), r.log)
	}
}

// Complete context loss and a transcript row across the session's sidechain files
// (<session>/subagents/*.jsonl), for a frame the capture's witness would otherwise hand over once
// more. A row whose parent chain reaches the
// frame, in the main file or a subagent's, and a fold attachment naming it in a subagent's,
// decide it taken. A subagent file Claude Code wrote at or after the handover and before the
// restart's capture started may be of a turn it began, which nothing in that file names, so it
// bars the replay and leaves the frame undecided; one written before the handover, or by a Claude
// Code started after that capture, bars nothing. A subagent file, or the subagents directory, that
// cannot be read fails the whole read, which keeps the frame owed.
func TestARestartReadsTheSessionsSidechainFiles(t *testing.T) {
	start := []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}}
	earlier := time.Now().Add(-time.Minute).UTC().Format("2006-01-02T15:04:05.000Z")
	mainFile := func(rows string) func(string) {
		return func(config string) {
			writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), rows)
		}
	}
	sidechain := func(rows string) func(string) {
		return func(config string) { writeRestored(t, sidechainFile(config), rows) }
	}
	for _, row := range []struct {
		name     string
		prepare  func(config string)
		subagent bool
		outcome  string
		ownRow   bool
	}{
		{name: "a main-file row whose parent chain reaches it", outcome: recoveredTaken,
			prepare: mainFile(`{"type":"assistant","uuid":"reply","parentUuid":"` + dispatchUUID + `","message":{"role":"assistant"}}` + "\n")},
		{name: "a subagent row whose parent chain reaches it", outcome: recoveredTaken,
			prepare: sidechain(`{"type":"user","uuid":"sidechain-prompt","parentUuid":"` + dispatchUUID + `","isSidechain":true,"timestamp":"` + earlier + `","message":{"role":"user","content":"Look around."}}` + "\n")},
		{name: "a fold attachment in a subagent file", outcome: recoveredTaken, ownRow: true,
			prepare: sidechain(`{"type":"attachment","uuid":"fold","parentUuid":null,"isSidechain":true,"timestamp":"` + earlier + `","attachment":{"type":"queued_command","source_uuid":"` + dispatchUUID + `"}}` + "\n")},
		{name: "a subagent file written after the handover", subagent: true, outcome: recoveredUndecided},
		{name: "a subagent file a Claude Code started after the restart wrote", outcome: recoveredReplayed,
			prepare: sidechain(sidechainRows(time.Now().Add(time.Minute)))},
		{name: "a subagent file written before the handover", outcome: recoveredReplayed,
			prepare: sidechain(sidechainRows(time.Now().Add(-time.Minute)))},
		{name: "a subagent file that cannot be read", outcome: recoveredOwed,
			prepare: func(config string) {
				// A directory where the file goes fails every read of it.
				if err := os.MkdirAll(sidechainFile(config), 0o700); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "a subagents directory that cannot be listed", outcome: recoveredOwed,
			prepare: func(config string) { writeRestored(t, filepath.Dir(sidechainFile(config)), "") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, line := earlierHandover(t, start, nil, nil)
			prepare := row.prepare
			if row.subagent {
				prepare, seed = subagentBeforeTheRestart(t, seed), nil
			}
			r := restartRig(t, &journalFiles{}, nil, readAhead, seed, prepare, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, sendScript))
			switch row.outcome {
			case recoveredReplayed:
				within(t, r, "the frame handed over once more", func() bool { return r.writes(dispatchUUID) == 1 })
				r.stepEnds()
				r.takenOnceSynced(inbox, "send")
				if n := r.writes(dispatchUUID); n != 1 || !strings.Contains(r.recorded(), "in "+string(bytes.TrimRight(line, "\n"))) {
					t.Fatalf("Claude Code read %d frames of the Send, want the exact recorded line once:\n%s\nthe bridge logged:\n%s", n, r.recorded(), r.log)
				}
				return
			case recoveredTaken:
				syncedAnswer(t, r, inbox, row.ownRow)
				if record := r.journalHolds(JournalDecided, dispatchUUID); record == nil || record.Outcome != JournalOutcomeTaken {
					t.Fatalf("no taken decision recorded: %+v", record)
				}
				rowFoundOnceSynced(t, r, row.ownRow)
			case recoveredUndecided:
				inbox.undecidedAnswer("send")
				r.logged("a sidechain file of the session holds a row written at or after its handover")
			case recoveredOwed:
				inbox.refusedAs("send", codeTranscriptUnread)
				if r.journalHolds(JournalOwed, dispatchUUID) == nil {
					t.Fatal("the restart recorded no owed mark")
				}
			}
			r.quiet()
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("the frame was handed over %d times; the bridge logged:\n%s", n, r.log)
			}
		})
	}
}

// A restart whose read cannot stat a project directory, for any cause but its absence, fails that
// read: the project may hold the session's transcript, so the read proves no absence, and the
// delivery stays owed, though the capture's witness would hand it over once more. Once the project
// can be read again, the read on the clock finds the turn the delivery began and takes it: Claude
// Code never reads the frame a second time.
func TestARestartsReadFailsOnAProjectItCannotStat(t *testing.T) {
	start := []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}}
	reply := `{"type":"assistant","uuid":"reply","parentUuid":"` + dispatchUUID + `","message":{"role":"assistant"}}` + "\n"
	for _, row := range []struct {
		name string
		// searches is whether the row needs a user that permissions bind, which root is not.
		searches bool
		// hide leaves reply's transcript under config where a stat of its project directory fails,
		// and answers what lets a read reach it again.
		hide func(t *testing.T, config string) (repair func())
	}{
		{name: "a projects directory the read may not search", searches: true, hide: func(t *testing.T, config string) func() {
			writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), reply)
			projects := filepath.Join(config, "projects")
			if err := os.Chmod(projects, 0o600); err != nil {
				t.Fatal(err)
			}
			repair := func() {
				if err := os.Chmod(projects, 0o700); err != nil {
					t.Error(err)
				}
			}
			t.Cleanup(repair)
			return repair
		}},
		{name: "a project link that loops", hide: func(t *testing.T, config string) func() {
			writeRestored(t, filepath.Join(config, "elsewhere", sessionID+".jsonl"), reply)
			link := filepath.Join(config, "projects", "moved")
			if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("moved", link); err != nil {
				t.Fatal(err)
			}
			return func() {
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join("..", "elsewhere"), link); err != nil {
					t.Fatal(err)
				}
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.searches && os.Geteuid() == 0 {
				t.Skip("root searches every directory")
			}
			seed, _ := earlierHandover(t, start, nil, nil)
			clock := &stopClock{}
			var repair func()
			r := restartRig(t, &journalFiles{}, clock, readAhead, seed, func(config string) { repair = row.hide(t, config) }, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, sendScript))
			inbox.refusedAs("send", codeTranscriptUnread)
			if r.journalHolds(JournalOwed, dispatchUUID) == nil {
				t.Fatal("the restart recorded no owed mark")
			}
			repair()
			r.owedWait(1, rereadDelay)
			clock.raise(rereadDelay)
			r.logged("the restart takes attempt " + dispatchUUID + ": the restored transcript holds it or a turn it began")
			r.quiet()
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("the frame was handed over %d times; the bridge logged:\n%s", n, r.log)
			}
		})
	}
}

// The restart's read of the transcript runs apart from the loop, as the native transcript's does:
// while it waits on a file that does not answer, here a subagent file that is a pipe with no
// writer, a stop is answered, and once the read returns its decision applies, here the frame
// handed over once more on the capture's witness. So does a read for an owed mark a failed read
// at the restart left.
func TestARestartsReadOfTheTranscriptHoldsBackNoStop(t *testing.T) {
	start := []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}}
	pipe := func(t *testing.T, path string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, owed := range []bool{false, true} {
		t.Run(map[bool]string{false: "the restart's read", true: "a read for an owed mark"}[owed], func(t *testing.T) {
			seed, line := earlierHandover(t, start, nil, nil)
			clock := &stopClock{}
			var config string
			r := restartRig(t, &journalFiles{}, clock, readAhead, seed, func(dir string) {
				config = dir
				if owed {
					// A directory where the transcript file goes fails every read of it.
					if err := os.MkdirAll(filepath.Join(config, "projects", "unreadable", sessionID+".jsonl"), 0o700); err != nil {
						t.Fatal(err)
					}
					return
				}
				pipe(t, sidechainFile(config))
			}, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			if owed {
				inbox.writeLine(marked("send", dispatchUUID, sendScript))
				inbox.refusedAs("send", codeTranscriptUnread)
				r.owedWait(1, rereadDelay)
				if err := os.RemoveAll(filepath.Join(config, "projects", "unreadable")); err != nil {
					t.Fatal(err)
				}
				pipe(t, sidechainFile(config))
				clock.raise(rereadDelay)
			}
			reading := r.transcriptRead(sidechainFile(config))
			r.idleWatch()
			r.requestStop("stop", "old").stopAnswer("stop", "nothing")
			if !owed {
				inbox.writeLine(marked("send", dispatchUUID, sendScript))
				inbox.noAnswer()
			}
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("the frame was handed over %d times before the read returned", n)
			}
			finishTranscript(t, reading, "")
			r.waitFor("the frame handed over once more", func() bool { return r.writes(dispatchUUID) == 1 })
			r.stepEnds()
			if !owed {
				r.takenOnceSynced(inbox, "send")
			}
			r.quiet()
			if n := r.writes(dispatchUUID); n != 1 || !strings.Contains(r.recorded(), "in "+string(bytes.TrimRight(line, "\n"))) {
				t.Fatalf("Claude Code read %d frames of the Send, want the exact recorded line once:\n%s", n, r.recorded())
			}
		})
	}
}

// A sidechain row's time is Claude Code's, cut to the millisecond, so a row written in the
// handover's millisecond, whose time reads as earlier than the handover's, counts as written at
// or after it; one a millisecond earlier does not, and one with a uuid and no time counts. The
// first capture start after the handover ends what counts: a row in that start's millisecond, cut
// to before it, may have been written before it and counts; one at or after it does not. With no
// such start, every later row counts.
func TestASidechainRowCountsFromTheHandoversMillisecond(t *testing.T) {
	t.Parallel()
	handover := time.Date(2026, 12, 13, 22, 53, 56, 80_900_000, time.UTC)
	cut := handover.Truncate(time.Millisecond)
	until := handover.Add(5*time.Second + 300*time.Microsecond)
	for _, row := range []struct {
		name    string
		read    recoveryRead
		until   time.Time
		between bool
	}{
		{name: "no sidechain row", read: recoveryRead{}},
		{name: "a row in the handover's millisecond", read: recoveryRead{sidechainTimes: []time.Time{cut}}, between: true},
		{name: "a row a millisecond before", read: recoveryRead{sidechainTimes: []time.Time{cut.Add(-time.Millisecond)}}},
		{name: "a row with no time", read: recoveryRead{sidechainUndated: true}, until: until, between: true},
		{name: "a row long after, with no capture start after the handover", read: recoveryRead{sidechainTimes: []time.Time{cut.Add(time.Hour)}}, between: true},
		{name: "a row long after the next capture start", read: recoveryRead{sidechainTimes: []time.Time{cut.Add(time.Hour)}}, until: until},
		{name: "a row in the next capture start's millisecond", read: recoveryRead{sidechainTimes: []time.Time{until.Truncate(time.Millisecond)}}, until: until, between: true},
		{name: "a row a millisecond after", read: recoveryRead{sidechainTimes: []time.Time{until.Truncate(time.Millisecond).Add(time.Millisecond)}}, until: until},
		{name: "a row at a next capture start on a millisecond", read: recoveryRead{sidechainTimes: []time.Time{until.Truncate(time.Millisecond)}}, until: until.Truncate(time.Millisecond)},
		{name: "a row before and a row after the window", read: recoveryRead{sidechainTimes: []time.Time{cut.Add(-time.Minute), cut.Add(time.Hour)}}, until: until},
		{name: "a row after the window and a row in it", read: recoveryRead{sidechainTimes: []time.Time{cut.Add(time.Hour), cut.Add(time.Second)}}, until: until, between: true},
	} {
		if got := row.read.sidechainBetween(handover, row.until); got != row.between {
			t.Errorf("%s: sidechainBetween = %t, want %t", row.name, got, row.between)
		}
	}
}

// Nothing is decided while the Claude Code process a handover names lives: the same pid with the
// same boot and start time. A pid another process reuses (another start time), or one of another
// boot, is not it; and a process that ends while the restart waits lets it decide.
func TestARestartWaitsWhileTheClaudeCodeThatTookTheFrameLives(t *testing.T) {
	for _, row := range []struct {
		name  string
		start func(live string) string
		waits bool
	}{
		{name: "the same process", start: func(live string) string { return live }, waits: true},
		{name: "a reused pid", start: func(live string) string {
			boot, _, _ := strings.Cut(live, ":")
			return boot + ":1"
		}},
		{name: "another boot", start: func(live string) string {
			_, ticks, _ := strings.Cut(live, ":")
			return "00000000-0000-4000-8000-000000000000:" + ticks
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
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
			seed, _ := earlierHandover(t, nil, nil, func(h *JournalRecord) {
				h.ClaudePID, h.ClaudeStart = old.Process.Pid, row.start(live)
			})
			clock := &stopClock{}
			r := journalRig(t, &journalFiles{}, clock, readAhead, seed, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, sendScript))
			if row.waits {
				r.logged("the restart decides nothing yet")
				inbox.noAnswer()
				if err := old.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				<-exited
				clock.raise(rereadDelay)
			}
			inbox.undecidedAnswer("send")
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("the restart handed the frame over %d times", n)
			}
		})
	}
}

// A handover that recorded no start of its Claude Code, as each does where the bridge could not
// read that start, names no process the restart can tell from a later one of its pid: the restart
// decides without waiting on it, and the next Send reaches Claude Code. The pid here is the
// test's own, which runs.
func TestARestartDecidesAHandoverThatRecordedNoStart(t *testing.T) {
	seed, _ := earlierHandover(t, nil, nil, func(h *JournalRecord) { h.ClaudePID = os.Getpid() })
	r := journalRig(t, &journalFiles{}, &stopClock{}, readAhead, seed, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("next", otherUUID, sendScript))
	r.stepEnds()
	r.takenOnceSynced(inbox, "next")
	if n := r.writes(otherUUID); n != 1 {
		t.Fatalf("Claude Code read %d frames of the next Send, want 1", n)
	}
	if r.journalHolds(JournalUndecided, dispatchUUID) == nil {
		t.Fatalf("the restart recorded no decision of the earlier handover; the bridge logged:\n%s", r.log)
	}
	if n := r.writes(dispatchUUID); n != 0 {
		t.Fatalf("the restart handed the earlier frame over %d times", n)
	}
}

// A process is the one a start identity names while it runs with that start, and is gone once it
// has exited and been reaped, whatever start a handover names.
func TestAProcessIsKnownByItsPidAndStart(t *testing.T) {
	t.Parallel()
	process := exec.Command("sleep", "300")
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = process.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = process.Process.Kill()
		<-exited
	})
	var cfg Config
	pid := process.Process.Pid
	start, err := cfg.processStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		start string
		lives bool
	}{{start, true}, {start + "1", false}} {
		if lives, err := cfg.processLives(pid, row.start); err != nil || lives != row.lives {
			t.Fatalf("processLives(%d, %q) of a process that runs with start %q = %v, %v; want %v", pid, row.start, start, lives, err, row.lives)
		}
	}
	if err := process.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-exited
	if lives, err := cfg.processLives(pid, start); err != nil || lives {
		t.Fatalf("processLives(%d, %q) of a reaped process = %v, %v; want gone", pid, start, lives, err)
	}
}

// writeRestored writes rows as the transcript file path a restore left.
func writeRestored(t *testing.T, path, rows string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The restart's take and decided record are one durable decision of the attempt.
// Resubmission ok and a settled receipt for a prior undecided answer both wait for that batch.
func TestARestartTakeWaitsForItsDecisionToBeDurable(t *testing.T) {
	seed, _ := earlierHandover(t, nil, []JournalRecord{{Kind: JournalUndecided, ID: "send", UUID: dispatchUUID}}, nil)
	files := &journalFiles{}
	files.holdSyncs(t)
	r := restartRig(t, files, nil, readAhead, seed, func(config string) {
		writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), nativeRow(dispatchUUID))
	}, "-p", "--resume", sessionID)
	journalStarts(t, files)
	decision := heldSync(t, files, "the restart's take decision")
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, sendScript))
	inbox.noAnswer()
	receipts := r.receiptClient("recovered")
	receipts.noAnswer()
	decision.free()
	// The rest of the journal's syncs go on: the owed mark of a take answered take_unrecorded, and
	// the decided record that says row_found once the row's sync ends (recordRowsFound).
	freeHeldSyncs(files)
	r.takenOnceSynced(inbox, "send")
	if record := r.journalHolds(JournalDecided, dispatchUUID); record == nil || record.Outcome != JournalOutcomeTaken {
		t.Fatalf("the recovered Send has no durable taken decision: %+v", record)
	}
	if r.journalHolds(JournalTake, dispatchUUID) == nil {
		t.Fatal("the recovered Send has no take record")
	}
	receipts.receipt(JournalAckSettled, "send", dispatchUUID, 0)
	receipts.noAnswer()
	receipts.writeLine(map[string]any{"kind": "ack", "id": "send", "uuid": dispatchUUID, "of": JournalAckSettled})
	r.logged("the settled line of Envoy delivery send is acknowledged")
	reconnected := r.receiptClient("acked recovery")
	reconnected.noAnswer()
	if n := r.writes(dispatchUUID); n != 0 {
		t.Fatalf("the transcript-held frame was handed over %d times", n)
	}
}

func TestAReleasedLegacyLineStaysPendingWhileItsRecordsCannotSync(t *testing.T) {
	held, files, clock := &fakeHeld{}, &journalFiles{}, &stopClock{}
	files.holdSyncs(t)
	r := heldRig(t, held, files, clock, nil, nil)
	journalStarts(t, files)
	blocks := []map[string]any{{"type": "text", "text": sendScript}}
	line := map[string]any{"id": dispatchUUID, "content": sendScript, "blocks": blocks, "message": dispatchUUID}
	first := r.dialInbox()
	first.writeLine(map[string]any{"id": "invalid", "message": dispatchUUID})
	if got := first.answer(); got != (InboxAnswer{ID: "invalid", Error: malformedDelivery}) {
		t.Fatalf("an invalid legacy line got %+v, want the existing malformed-delivery answer", got)
	}
	first.writeLine(line)
	handover := heldSync(t, files, "the legacy frame's handover sync")
	first.noAnswer()
	if n := r.writes(dispatchUUID); n != 0 {
		t.Fatalf("the legacy frame was handed over before its record synced: %d writes", n)
	}
	files.mu.Lock()
	files.failSync, files.hold = fmt.Errorf("the handover cannot sync"), false
	files.mu.Unlock()
	handover.free()
	r.reported(held, heldCall{method: "Message", message: dispatchUUID, reason: HeldRecordUnsaved})
	r.reported(held, heldCall{method: "Session", count: 1, reason: HeldRecordUnsaved})
	first.noAnswer()
	_ = first.conn.Close()
	second := r.dialInbox()
	second.writeLine(line)
	second.noAnswer()

	files.holdSyncs(t)
	clock.raise(rereadDelay)
	heldSync(t, files, "the retried legacy handover sync").free()
	take := heldSync(t, files, "the legacy frame's take sync")
	second.noAnswer()
	record := r.journalHolds(JournalHandover, dispatchUUID)
	if record == nil || record.ID != dispatchUUID || record.LegacyUUID != "" || record.ReceiptRequired {
		t.Fatalf("legacy handover = %+v, want a bridge-derived identity with no receipt negotiation", record)
	}
	frame := bytes.Clone(record.Line)
	if !bytes.Contains(frame, []byte(`"uuid":"`+dispatchUUID+`"`)) || !bytes.Contains(frame, []byte(`"text":"`+sendScript+`"`)) {
		t.Fatalf("the stored frame lost its identity or original blocks: %s", frame)
	}
	files.mu.Lock()
	files.failSync, files.hold = fmt.Errorf("the take cannot sync"), false
	files.mu.Unlock()
	take.free()
	r.logged("the take of Envoy delivery " + dispatchUUID + " waits for the journal")
	second.noAnswer()
	for _, c := range held.taken() {
		if c.method == "Message" && c.reason == HeldNone {
			t.Fatalf("the legacy hold cleared before a durable positive take: %+v", c)
		}
	}

	files.holdSyncs(t)
	clock.raise(2 * rereadDelay)
	retry := heldSync(t, files, "the retried legacy take sync")
	second.noAnswer()
	files.mu.Lock()
	files.hold = false
	files.mu.Unlock()
	retry.free()
	if got := second.answer(); got != (InboxAnswer{ID: dispatchUUID, OK: true}) {
		t.Fatalf("the legacy request got %+v, want only the old-supported positive answer after sync", got)
	}
	r.reported(held, heldCall{method: "Message", message: dispatchUUID, reason: HeldNone})
	r.reported(held, heldCall{method: "Session", count: 0, reason: HeldNone})
	r.stepEnds()
	second.writeLine(map[string]any{"id": dispatchUUID, "content": "a redelivery's changed rendering", "message": dispatchUUID})
	if got := second.answer(); got != (InboxAnswer{ID: dispatchUUID, OK: true}) {
		t.Fatalf("the redelivery got %+v, want its original take", got)
	}
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("the same legacy event was written %d times, want once", n)
	}
	r.end()
	seed := r.journal()
	restartedHeld := &fakeHeld{}
	restarted := heldRig(t, restartedHeld, &journalFiles{}, nil, seed, nil)
	reconnected := restarted.dialInbox()
	reconnected.writeLine(line)
	if got := reconnected.answer(); got != (InboxAnswer{ID: dispatchUUID, OK: true}) {
		t.Fatalf("the restarted legacy delivery got %+v, want its durable take", got)
	}
	if n := restarted.writes(dispatchUUID); n != 0 {
		t.Fatalf("the restart rewrote a taken legacy frame %d times", n)
	}
	if got := restarted.journalHolds(JournalHandover, dispatchUUID); got == nil || !bytes.Equal(got.Line, frame) {
		t.Fatalf("the restart did not preserve the exact original frame: %+v", got)
	}

	reconnected.writeLine(map[string]any{"id": otherUUID, "content": sendScript, "blocks": blocks})
	if got := reconnected.answer(); got != (InboxAnswer{ID: otherUUID, OK: true}) {
		t.Fatalf("a distinct event with identical content got %+v, want its own take", got)
	}
	if restarted.writes(otherUUID) != 1 || restarted.writes(dispatchUUID) != 0 {
		t.Fatalf("distinct legacy events did not keep distinct native identities:\n%s", restarted.recorded())
	}

	reconnected.writeLine(map[string]any{"id": settledUUID, "content": "say the refused retry's card"})
	if got := reconnected.answer(); got != (InboxAnswer{ID: settledUUID, OK: true}) {
		t.Fatalf("the refused retry's card got %+v, want its own event's take", got)
	}
	if restarted.writes(settledUUID) != 1 || restarted.writes(dispatchUUID) != 0 {
		t.Fatalf("a refused retry's card reused the accepted Send's identity:\n%s", restarted.recorded())
	}
}

// releasedCardEvent, releasedCardMessage and releasedCardBody are the Envoy event, the Dispatch
// message and the body of a card claude-envoy 7.3.0 wrote to the inbox: its card path writes the
// line {id, content}, id the Envoy event's and content the envelope its renderer lays out.
const (
	releasedCardEvent   = "992aa8e4930428f89d6c00eb1a8ecd0d"
	releasedCardMessage = "ce4c0324-f4eb-46d2-a279-539a8c275e4a"
	releasedCardBody    = "Answer with I3F_8bccfab85dbd."
)

// releasedCard is the content of claude-envoy 7.3.0's card of a person's message, sent as Envoy
// event event, with body as that client's layout writes the string.
func releasedCard(event, message, body string) string {
	return "envoy:\n" +
		"  to: you (1d6eaf7b-09d2-4233-9e1b-a37d723b6995)\n" +
		"  from: dispatch\n" +
		"  at: \"2026-12-14T07:47:17Z\"\n" +
		"  id: " + event + "\n" +
		"  expects_reply: optional\n" +
		"  reply_with:\n" +
		"    command: dispatch message --body ... --in-reply-to " + message + "\n" +
		"  dispatch:\n" +
		"    type: message.created\n" +
		"    actor:\n" +
		"      kind: user\n" +
		"      id: alice\n" +
		"      proven: true\n" +
		"    payload:\n" +
		"      id: " + message + "\n" +
		"      body: " + body
}

// releasedCardLine is the inbox line claude-envoy 7.3.0's card path writes: no UUID, no message.
func releasedCardLine(event, content string) map[string]any {
	return map[string]any{"id": event, "content": content}
}

// releasedSendLine is the inbox line claude-envoy 7.3.0 writes for a person's own message: its id
// and message are the Dispatch message's, and it carries no UUID.
func releasedSendLine(message, content string) map[string]any {
	return map[string]any{"id": message, "message": message, "content": content}
}

// A card of claude-envoy 7.3.0 names its message in its envelope's header alone: each header field
// in its renderer's place, the envelope's id the line's own, the event message.created, and the
// message's id the payload's first field. Text anywhere else names nothing, however it is laid out.
func TestAReleasedCardNamesItsMessageOnlyInItsEnvelopesHeader(t *testing.T) {
	// The content claude-envoy 7.3.0 wrote for event releasedCardEvent of message releasedCardMessage.
	const stored = "envoy:\n  to: you (1d6eaf7b-09d2-4233-9e1b-a37d723b6995)\n  from: dispatch\n  at: \"2026-12-14T07:47:17Z\"\n  id: 992aa8e4930428f89d6c00eb1a8ecd0d\n  expects_reply: optional\n  reply_with:\n    command: dispatch message --body ... --in-reply-to ce4c0324-f4eb-46d2-a279-539a8c275e4a\n  dispatch:\n    type: message.created\n    actor:\n      kind: user\n      id: alice\n      proven: true\n    payload:\n      id: ce4c0324-f4eb-46d2-a279-539a8c275e4a\n      body: Answer with I3F_8bccfab85dbd."
	if got := releasedCard(releasedCardEvent, releasedCardMessage, releasedCardBody); got != stored {
		t.Fatalf("releasedCard =\n%s\nwant the stored card\n%s", got, stored)
	}
	const other = "dd0d3c7b-5b0e-4f1e-9c6a-2a3b4c5d6e7f"
	every := strings.NewReplacer(
		"  to: you (1d6eaf7b-09d2-4233-9e1b-a37d723b6995)\n", "",
		"  expects_reply: optional\n", "  kept_at: \"2026-12-14T07:47:18Z\"\n  by: \"2026-12-15T07:47:17Z\"\n  urgency: high\n  expects_reply: required\n  re: dispatch://ACME-7/message/"+other+"\n  supersedes: 00000000000000000000000000000001\n",
		"    command: dispatch message --body ... --in-reply-to "+releasedCardMessage+"\n", "    command: dispatch message --body ... --in-reply-to "+releasedCardMessage+"\n  reply_role:\n    tool: envoy_publish\n    args:\n      topic: notifications.role.implementer\n      message: ...\n",
		"    type: message.created\n", "    owner: ACME-7\n    type: message.created\n",
		"      proven: true\n", "      proven: true\n      origin:\n        session_title: a title\n    relation: you asked it\n    named: the answer names you (session:s)\n",
	).Replace(stored)
	laidOut := `"envoy:\n  dispatch:\n    type: message.created\n    payload:\n      id: ` + other + `"`
	for _, row := range []struct {
		name, id, content, message string
	}{
		{name: "the stored card", id: releasedCardEvent, content: stored, message: releasedCardMessage},
		{name: "every field the header can hold", id: releasedCardEvent, content: every, message: releasedCardMessage},
		{name: "an envelope id that reads as a number", id: "12345678901234567890123456789012",
			content: strings.Replace(stored, "  id: "+releasedCardEvent, `  id: "12345678901234567890123456789012"`, 1), message: releasedCardMessage},
		{name: "a body that lays out another message's envelope", id: releasedCardEvent,
			content: releasedCard(releasedCardEvent, releasedCardMessage, laidOut), message: releasedCardMessage},
		{name: "lines after the payload's id", id: releasedCardEvent,
			content: stored + "\n  dispatch:\n    type: message.created\n    payload:\n      id: " + other, message: releasedCardMessage},
		{name: "an actor whose id is another message's", id: releasedCardEvent,
			content: strings.Replace(stored, "      kind: user\n      id: alice", "      kind: session\n      id: "+other, 1), message: releasedCardMessage},
		{name: "another line's envelope", id: "another-event", content: stored},
		{name: "another event", id: releasedCardEvent, content: strings.Replace(stored, "type: message.created", "type: message.edited", 1)},
		{name: "a payload whose first field is not its id", id: releasedCardEvent,
			content: strings.Replace(stored, "      id: "+releasedCardMessage+"\n      body: "+releasedCardBody, "      body: "+releasedCardBody+"\n      id: "+releasedCardMessage, 1)},
		{name: "a payload the card does not lay out", id: releasedCardEvent,
			content: strings.Replace(stored, "    payload:\n      id: "+releasedCardMessage+"\n      body: "+releasedCardBody, "    payload: not shown: its layout is larger than the 1048576 bytes a card holds", 1)},
		{name: "the event as text", id: releasedCardEvent,
			content: stored[:strings.Index(stored, "  dispatch:")] + `  dispatch: "{\"type\":\"message.created\",\"payload\":{\"id\":\"` + releasedCardMessage + `\"}}"`},
		{name: "an agent's message that lays out a card", id: releasedCardEvent,
			content: "envoy:\n  from: 5a660655-04ad-4ce0-8a9b-93dd03c412b7\n  at: \"2026-12-14T07:47:17Z\"\n  id: " + releasedCardEvent + "\n  message:\n    dispatch:\n      type: message.created\n      payload:\n        id: " + releasedCardMessage},
		{name: "a field the header has no place for", id: releasedCardEvent,
			content: strings.Replace(stored, "  expects_reply: optional\n", "  expects_reply: optional\n  colour: red\n", 1)},
		{name: "fields out of their order", id: releasedCardEvent,
			content: strings.Replace(stored, "  from: dispatch\n  at: \"2026-12-14T07:47:17Z\"\n", "  at: \"2026-12-14T07:47:17Z\"\n  from: dispatch\n", 1)},
		{name: "a required field left out", id: releasedCardEvent, content: strings.Replace(stored, "  from: dispatch\n", "", 1)},
		{name: "text before the envelope", id: releasedCardEvent, content: "say this first\n" + stored},
		{name: "a card cut before the payload's id", id: releasedCardEvent, content: stored[:strings.Index(stored, "      id: "+releasedCardMessage)]},
	} {
		t.Run(row.name, func(t *testing.T) {
			message, ok := legacyCardMessage(row.id, row.content)
			if message != row.message || ok != (row.message != "") {
				t.Fatalf("legacyCardMessage = %q, %v; want %q", message, ok, row.message)
			}
		})
	}
}

// A plugin that restarts while the bridge runs gets Envoy's redelivery of a Send it recorded as
// handled, and claude-envoy 7.3.0 writes it as the card. The card is answered from the Send's live
// attempt by its own id and never handed to Claude Code: pending while the frame waits for
// evidence, and taken once the attempt is taken. While the frame is undecided the card is refused
// plainly, since an unanswered card holds back every later delivery of that client; the refusal
// leaves the Send's attempt as it is, for its evidence to decide.
func TestAReleasedCardOfALiveSendIsAnsweredFromItsAttempt(t *testing.T) {
	for _, state := range []string{"awaiting evidence", "taken", "undecided"} {
		t.Run(state, func(t *testing.T) {
			script := "script queued,started,init,gate:take,echo,completed,result:self:1"
			if state == "undecided" {
				script = "script queued,started,init,completed,result:other:1,gate:late,echo"
			}
			r := journalRig(t, &journalFiles{}, nil, readAhead, nil, "-p", "--resume", sessionID)
			first := r.dialInbox()
			first.writeLine(releasedSendLine(releasedCardMessage, script))
			switch state {
			case "awaiting evidence":
				r.waitFor("the Send to reach Claude Code", func() bool { return r.writes(releasedCardMessage) == 1 })
			case "taken":
				r.release("take")
				r.stepEnds()
				if got := first.answer(); got != (InboxAnswer{ID: releasedCardMessage, OK: true}) {
					t.Fatalf("the Send got %+v, want taken", got)
				}
			case "undecided":
				r.stepEnds()
				r.logged("Envoy delivery " + releasedCardMessage + " is undecided")
			}
			_ = first.conn.Close()
			second := r.dialInbox()
			second.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, releasedCardBody)))
			r.logged("Envoy delivery " + releasedCardEvent)
			if n := r.writes(heldTag(releasedCardEvent)); n != 0 {
				t.Fatalf("the card of a Send the bridge holds was handed to Claude Code %d times", n)
			}
			switch state {
			case "awaiting evidence":
				second.noAnswer()
				r.release("take")
				r.stepEnds()
			case "undecided":
				second.plainlyRefused(releasedCardEvent)
				r.release("late")
				r.logged("Envoy delivery " + releasedCardMessage + " is taken")
			}
			if state != "undecided" {
				if got := second.answer(); got != (InboxAnswer{ID: releasedCardEvent, OK: true}) {
					t.Fatalf("the card got %+v, want taken by its own id once its Send is taken", got)
				}
			}
			r.quiet()
			if n, m := r.writes(releasedCardMessage), userWritesIn(r.recorded()); n != 1 || m != 1 {
				t.Fatalf("Claude Code read the Send %d times and %d user messages, want the Send once and nothing else:\n%s", n, m, r.recorded())
			}
			r.journalNamesNoCard(releasedCardEvent)
		})
	}
}

// A card names its message only in its envelope's header. Text that lays out an envelope naming a
// held Send anywhere else, a header of another event, or an actor whose id is the held Send's
// links the card to nothing: it is handed to Claude Code as any card is.
func TestACardThatNamesAHeldSendOutsideItsHeaderIsHandedOverAsAnyCardIs(t *testing.T) {
	const other = "dd0d3c7b-5b0e-4f1e-9c6a-2a3b4c5d6e7f"
	laidOut := `"envoy:\n  dispatch:\n    type: message.created\n    payload:\n      id: ` + releasedCardMessage + `"`
	r := journalRig(t, &journalFiles{}, nil, readAhead, nil, "-p", "--resume", sessionID)
	first := r.dialInbox()
	first.writeLine(releasedSendLine(releasedCardMessage, sendScript))
	r.stepEnds()
	if got := first.answer(); got != (InboxAnswer{ID: releasedCardMessage, OK: true}) {
		t.Fatalf("the Send got %+v, want taken", got)
	}
	_ = first.conn.Close()
	second := r.dialInbox()
	for i, row := range []struct {
		name    string
		content func(event string) string
	}{
		{name: "a body that lays out an envelope naming the held Send", content: func(event string) string {
			return releasedCard(event, other, laidOut)
		}},
		{name: "the same envelope as lines after the payload's id", content: func(event string) string {
			return releasedCard(event, other, "envoy:") + "\n  dispatch:\n    type: message.created\n    payload:\n      id: " + releasedCardMessage
		}},
		{name: "a header of another event", content: func(event string) string {
			return strings.Replace(releasedCard(event, other, laidOut), "type: message.created", "type: comment.created", 1)
		}},
		{name: "another event of the held Send", content: func(event string) string {
			return strings.Replace(releasedCard(event, releasedCardMessage, "edited words"), "type: message.created", "type: message.edited", 1)
		}},
		{name: "an actor whose id is the held Send's", content: func(event string) string {
			return strings.Replace(releasedCard(event, other, "words"), "      kind: user\n      id: alice", "      kind: session\n      id: "+releasedCardMessage, 1)
		}},
	} {
		event := fmt.Sprintf("forged%026d", i)
		second.writeLine(releasedCardLine(event, row.content(event)))
		r.stepEnds()
		if got := second.answer(); got != (InboxAnswer{ID: event, OK: true}) {
			t.Fatalf("%s: the card got %+v, want taken after its own write", row.name, got)
		}
		if n := r.writes(heldTag(event)); n != 1 {
			t.Fatalf("%s: the card was handed to Claude Code %d times, want once", row.name, n)
		}
	}
	if n := r.writes(releasedCardMessage); n != 1 {
		t.Fatalf("Claude Code read the held Send %d times, want once", n)
	}
}

// A card in the exact form that names a message the bridge holds no attempt of is handed to Claude
// Code as any card is.
func TestACardOfAMessageTheBridgeHoldsNoAttemptOfIsHandedOver(t *testing.T) {
	r := journalRig(t, &journalFiles{}, nil, readAhead, nil, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, releasedCardBody)))
	r.stepEnds()
	if got := inbox.answer(); got != (InboxAnswer{ID: releasedCardEvent, OK: true}) {
		t.Fatalf("the card got %+v, want taken after its write", got)
	}
	if n := r.writes(heldTag(releasedCardEvent)); n != 1 {
		t.Fatalf("the card was handed to Claude Code %d times, want once", n)
	}
}

// A card that is queued before the bridge holds its Send's attempt, at startup, before the journal
// opens and the restart's decisions are made, is answered from that attempt when it would be handed
// over, whatever the order the two came in: Claude Code reads the Send once and the card never.
func TestACardQueuedBeforeTheFirstRecoveryIsNeverHandedOver(t *testing.T) {
	files := &journalFiles{}
	files.holdSyncs(t)
	clock := &stopClock{}
	r := journalRig(t, files, clock, readAhead, nil, "-p", "--resume", sessionID)
	opening := heldSync(t, files, "the journal's open")
	files.mu.Lock()
	files.failSync = errors.New("the disk cannot sync")
	files.hold = false
	files.mu.Unlock()
	opening.free()
	r.logged("the journal cannot be opened")
	inbox := r.dialInbox()
	inbox.writeLine(releasedSendLine(releasedCardMessage, sendScript))
	r.logged("Envoy delivery " + releasedCardMessage + " waits")
	cards := r.dialInbox()
	cards.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, releasedCardBody)))
	r.logged("Envoy delivery " + releasedCardEvent + " waits")
	files.mu.Lock()
	files.failSync = nil
	files.mu.Unlock()
	clock.raise(rereadDelay)
	r.stepEnds()
	if n, m := r.writes(releasedCardMessage), r.writes(heldTag(releasedCardEvent)); n != 1 || m != 0 {
		t.Fatalf("Claude Code read the Send %d times and its card %d times, want the Send once and the card never:\n%s", n, m, r.recorded())
	}
	if got := inbox.answer(); got != (InboxAnswer{ID: releasedCardMessage, OK: true}) {
		t.Fatalf("the Send got %+v, want taken", got)
	}
	if got := cards.answer(); got != (InboxAnswer{ID: releasedCardEvent, OK: true}) {
		t.Fatalf("the card got %+v, want taken by its own id with its Send", got)
	}
	r.quiet()
}

// A card that comes while its Send's handover is being recorded is answered from that attempt from
// the start, by claude-envoy 7.3.0's own identity of the Send (its message id and tag), and never
// handed over: no answer until the Send is taken, then taken.
func TestACardThatComesWhileItsSendIsRecordedWaitsForItsTake(t *testing.T) {
	files := &journalFiles{}
	files.holdSyncs(t)
	r := journalRig(t, files, nil, readAhead, nil, "-p", "--resume", sessionID)
	journalStarts(t, files)
	inbox := r.dialInbox()
	inbox.writeLine(releasedSendLine(releasedCardMessage, sendScript))
	handover := heldSync(t, files, "the Send's handover sync")
	cards := r.dialInbox()
	cards.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, releasedCardBody)))
	r.logged("Envoy delivery " + releasedCardEvent + " is a card of Dispatch message " + releasedCardMessage)
	cards.noAnswer()
	files.mu.Lock()
	files.hold = false
	files.mu.Unlock()
	handover.free()
	r.stepEnds()
	if n, m := r.writes(releasedCardMessage), r.writes(heldTag(releasedCardEvent)); n != 1 || m != 0 {
		t.Fatalf("Claude Code read the Send %d times and its card %d times, want the Send once and the card never:\n%s", n, m, r.recorded())
	}
	if got := inbox.answer(); got != (InboxAnswer{ID: releasedCardMessage, OK: true}) {
		t.Fatalf("the Send got %+v, want taken", got)
	}
	if got := cards.answer(); got != (InboxAnswer{ID: releasedCardEvent, OK: true}) {
		t.Fatalf("the card got %+v, want taken by its own id with its Send", got)
	}
}

// A stop that withdraws a queued Send answers the card waiting on it withdrawn too, and a later
// redelivery of the card is answered so again: Claude Code reads neither.
func TestACardOfASendAStopWithdrewIsAnsweredWithdrawn(t *testing.T) {
	r := newRigOn(t, &stopClock{}, "--resume", sessionID)
	turn := r.beginStopPrompt(toolStop)
	inbox := r.dialInbox()
	inbox.writeLine(releasedSendLine(releasedCardMessage, "say the stopped Send"))
	r.logged("Envoy delivery " + releasedCardMessage + " waits")
	cards := r.dialInbox()
	card := releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, releasedCardBody))
	cards.writeLine(card)
	r.logged("Envoy delivery " + releasedCardEvent + " is a card of Dispatch message " + releasedCardMessage)
	c := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.release("stop-result")
	c.stopAnswer("stop", "stopped", releasedCardMessage)
	withdrawn := "withdrawn by a stop of turn " + turn
	inbox.deliveryAnswer(releasedCardMessage, withdrawn, "withdrawn")
	cards.deliveryAnswer(releasedCardEvent, withdrawn, "withdrawn")
	r.endPrompt("prompt", true)
	cards.writeLine(card)
	cards.deliveryAnswer(releasedCardEvent, withdrawn, "withdrawn")
	r.quiet()
	if n, m := r.writes(releasedCardMessage), r.writes(heldTag(releasedCardEvent)); n != 0 || m != 0 {
		t.Fatalf("Claude Code read the withdrawn Send %d times and its card %d times, want neither:\n%s", n, m, r.recorded())
	}
}

// A Send a stop withdrew while the store records stays withdrawn after a restart: the journal holds
// its withdrawal, so the restarted bridge answers the Send's line and claude-envoy 7.3.0's card of
// it withdrawn again, and hands neither to Claude Code.
func TestASendAStopWithdrewStaysWithdrawnAfterARestart(t *testing.T) {
	r := newRigOn(t, &stopClock{}, "--resume", sessionID)
	turn := r.beginStopPrompt(toolStop)
	inbox := r.dialInbox()
	send := releasedSendLine(releasedCardMessage, "say the stopped Send")
	inbox.writeLine(send)
	r.logged("Envoy delivery " + releasedCardMessage + " waits")
	c := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.release("stop-result")
	c.stopAnswer("stop", "stopped", releasedCardMessage)
	withdrawn := "withdrawn by a stop of turn " + turn
	inbox.deliveryAnswer(releasedCardMessage, withdrawn, "withdrawn")
	r.endPrompt("prompt", true)
	r.waitFor("the journal to hold the withdrawal", func() bool { return len(r.journalOf(JournalWithdrawn)) == 1 })
	again := r.restarted()
	sent := again.dialInbox()
	sent.writeLine(send)
	sent.deliveryAnswer(releasedCardMessage, withdrawn, "withdrawn")
	cards := again.dialInbox()
	cards.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, releasedCardBody)))
	cards.deliveryAnswer(releasedCardEvent, withdrawn, "withdrawn")
	again.quiet()
	if strings.Contains(again.recorded(), "the stopped Send") || again.writes(heldTag(releasedCardEvent)) != 0 {
		t.Fatalf("after the restart Claude Code read the withdrawn Send or its card:\n%s", again.recorded())
	}
}

// A queued Send refused at its bound, which no read of the transcript decided in time, refuses the
// card waiting on it the same way, and a later redelivery of the card is refused so again: Claude
// Code reads neither.
func TestACardOfASendRefusedAtItsBoundIsRefusedTheSameWay(t *testing.T) {
	clock := &stopClock{}
	r := newRigOn(t, clock, "-p", "--session-id", sessionID)
	held := r.holdTranscriptIn("held")
	inbox := r.dialInbox()
	inbox.writeLine(releasedSendLine(releasedCardMessage, "say never reconciled"))
	r.transcriptRead(held)
	cards := r.dialInbox()
	card := releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, releasedCardBody))
	cards.writeLine(card)
	r.logged("Envoy delivery " + releasedCardEvent + " is a card of Dispatch message " + releasedCardMessage)
	cards.noAnswer()
	clock.raise(unreadBound)
	inbox.neverWritten(releasedCardMessage)
	cards.neverWritten(releasedCardEvent)
	cards.writeLine(card)
	cards.neverWritten(releasedCardEvent)
	r.quiet()
	if n, m := r.writes(releasedCardMessage), r.writes(heldTag(releasedCardEvent)); n != 0 || m != 0 {
		t.Fatalf("Claude Code read the refused Send %d times and its card %d times, want neither:\n%s", n, m, r.recorded())
	}
}

// Of several attempts of a card's message, the card is answered from the one that holds the most,
// whatever order the bridge finds them in: a taken attempt answers it taken although another is
// undecided.
func TestACardIsAnsweredFromTheAttemptOfItsMessageThatHoldsTheMost(t *testing.T) {
	b := &bridge{log: log.New(io.Discard, "", 0)}
	withTestJournal(t, b)
	b.indexJournal([]JournalRecord{
		{Kind: JournalHandover, ID: "first", UUID: exactUUID, DispatchMessageID: releasedCardMessage},
		{Kind: JournalTake, ID: "first", UUID: exactUUID},
		{Kind: JournalHandover, ID: "second", UUID: exactRetryUUID, DispatchMessageID: releasedCardMessage},
	})
	b.attempts[JournalAttempt{ID: "second", UUID: exactRetryUUID}].outcome = recoveredUndecided
	content := releasedCard(releasedCardEvent, releasedCardMessage, releasedCardBody)
	// The bridge finds the attempts in its map's order, which differs from one look to the next.
	for range 32 {
		answer := make(chan InboxAnswer, 1)
		if !b.answeredAsCard(delivery{id: releasedCardEvent, uuid: heldTag(releasedCardEvent), derived: true, content: content, answer: answer}) {
			t.Fatal("the card of a message the bridge holds attempts of was not answered from them")
		}
		select {
		case got := <-answer:
			if !got.OK {
				t.Fatalf("the card got %+v, want taken from the taken attempt", got)
			}
		default:
			t.Fatal("the card waits on the undecided attempt, want taken from the taken one")
		}
	}
	if len(b.pending) != 0 || len(b.undecided) != 0 {
		t.Fatalf("the card waits in pending %v or undecided %v", b.pending, b.undecided)
	}
}

// A Send queued for the first read of the transcript, whose card waits on it, is the frame the card
// waits for: the read that loads the snapshot leaves the Send in the queue rather than joining it to
// the card's wait, so Claude Code reads it once, and the card is taken with it.
func TestASendItsCardWaitsOnIsHandedOverOnceTheFirstReadEnds(t *testing.T) {
	r := newRig(t, "-p", "--resume", sessionID)
	held := r.holdTranscriptIn("held")
	inbox := r.dialInbox()
	inbox.writeLine(releasedSendLine(releasedCardMessage, sendScript))
	// The card comes on a connection of its own, so only the Send's arrival orders the two.
	r.logged("Envoy delivery " + releasedCardMessage + " waits")
	cards := r.dialInbox()
	cards.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, releasedCardBody)))
	r.logged("Envoy delivery " + releasedCardEvent + " is a card of Dispatch message " + releasedCardMessage)
	cards.noAnswer()
	r.readSucceeds(held, "", 1)
	r.stepEnds()
	if n, m := r.writes(releasedCardMessage), r.writes(heldTag(releasedCardEvent)); n != 1 || m != 0 {
		t.Fatalf("Claude Code read the Send %d times and its card %d times, want the Send once and the card never:\n%s", n, m, r.recorded())
	}
	if got := inbox.answer(); got != (InboxAnswer{ID: releasedCardMessage, OK: true}) {
		t.Fatalf("the Send got %+v, want taken", got)
	}
	if got := cards.answer(); got != (InboxAnswer{ID: releasedCardEvent, OK: true}) {
		t.Fatalf("the card got %+v, want taken by its own id with its Send", got)
	}
}

// releasedNoticeID is the id claude-envoy 7.3.0's notifier gives the line of a notice, a random
// UUID of its own; releasedLaterMessage is a Send that comes after the one a row holds; and
// releasedUndecidedScript is a Send the fake Claude Code leaves queued at its step's end and runs,
// echoing it, once the row releases "start" and then "end".
const (
	releasedNoticeID        = "6a8f0e0e-6c1f-4a43-9d2e-0d6f1b1c7a10"
	releasedLaterMessage    = "4b1f9a3e-2c7d-4e8a-9f60-7d3c2b1a0e59"
	releasedUndecidedScript = "script queued,init,assistant,result:none:1,gate:start,started,init,echo,gate:end,result:self:1,completed"
)

// releasedNotice is the content of the notice claude-envoy 7.3.0's relay writes after the third
// failed delivery of the frame of Envoy event event (failureNoticeFields, encode5 in
// dist/envoy-channel.js): summary is the sender's words and refusal the third delivery's refusal.
func releasedNotice(event, summary, refusal string) string {
	return "envoy:\n" +
		"  notice: message not shown\n" +
		"  event_id: " + event + "\n" +
		"  from: dispatch\n" +
		"  summary: " + strconv.Quote(summary) + "\n" +
		"  published_at: \"2026-12-14T07:47:17Z\"\n" +
		"  error: " + strconv.Quote(refusal) + "\n" +
		"  detail: \"This session could not be shown this message, so it is not coming back on its own. Read it with the `dispatch read` command on the issue or ask it concerns.\""
}

// releasedNoticeLine is the inbox line claude-envoy 7.3.0 writes a notice on: an id of its own, and
// no UUID, message or blocks (createInboxNotifier, src/legion-inbox.ts).
func releasedNoticeLine(id, content string) map[string]any {
	return map[string]any{"id": id, "content": content}
}

// claudeRead is every line the bridge wrote to the fake Claude Code, as its record holds them.
func claudeRead(recorded string) string {
	var lines []string
	for _, line := range strings.Split(recorded, "\n") {
		if in, ok := strings.CutPrefix(line, "in "); ok {
			lines = append(lines, in)
		}
	}
	return strings.Join(lines, "\n")
}

// releasedFrame is the record's line of the exact frame the bridge writes Claude Code for content
// under uuid.
func releasedFrame(t *testing.T, content, uuid string) string {
	t.Helper()
	line, err := userLine(content, nil, uuid)
	if err != nil {
		t.Fatal(err)
	}
	return "in " + string(bytes.TrimRight(line, "\n"))
}

// answerWithin is the inbox's next answer where one comes within d, and whether one came.
func (c *inboxClient) answerWithin(d time.Duration) (stopWireAnswer, bool) {
	c.t.Helper()
	if err := c.conn.SetReadDeadline(time.Now().Add(d)); err != nil {
		c.t.Fatal(err)
	}
	line, err := c.answers.ReadBytes('\n')
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() && len(line) == 0 {
		return stopWireAnswer{}, false
	}
	if err != nil {
		c.t.Fatalf("inbox read %q: %v", line, err)
	}
	var got stopWireAnswer
	if err := json.Unmarshal(line, &got); err != nil {
		c.t.Fatalf("inbox answered %q: %v", line, err)
	}
	return got, true
}

// plainlyRefused reads the inbox's next answer, which must refuse delivery id with a reason and no
// code, and answers the reason: claude-envoy 7.3.0 counts such a refusal as a failed delivery and
// goes on to its next (src/legion-inbox.ts). It waits a few seconds: 7.3.0 writes none of its
// later deliveries while it waits for this answer.
func (c *inboxClient) plainlyRefused(id string) string {
	c.t.Helper()
	got, ok := c.answerWithin(5 * time.Second)
	if !ok {
		c.t.Fatalf("delivery %s got no answer: claude-envoy 7.3.0 writes none of its later deliveries while it waits for one", id)
	}
	if got.ID != id || got.OK || got.Code != "" || got.Error == "" || got.Outcome != "" || got.Withdrawn != nil {
		c.t.Fatalf("delivery answer %+v, want %s refused with a reason and no code", got, id)
	}
	return got.Error
}

// withdrawnAnswer reads the inbox's next answer, which must answer delivery id withdrawn with a
// reason: a final answer to claude-envoy that claims no take (src/legion-inbox.ts).
func (c *inboxClient) withdrawnAnswer(id string) {
	c.t.Helper()
	var got stopWireAnswer
	c.readLine(&got)
	if got.ID != id || got.OK || got.Code != "withdrawn" || got.Error == "" || got.Outcome != "" || got.Withdrawn != nil {
		c.t.Fatalf("delivery answer %+v, want %s answered withdrawn with a reason", got, id)
	}
}

// legacyHandover is the handover record an earlier bridge of the session wrote for claude-envoy
// 7.3.0's own line of a person's Send of message, and that line: its id and message the Dispatch
// message's, its UUID the message's tag, and no receipt mark.
func legacyHandover(t *testing.T, message, body string) (JournalRecord, []byte) {
	t.Helper()
	line, err := userLine(body, nil, heldTag(message))
	if err != nil {
		t.Fatal(err)
	}
	return JournalRecord{Kind: JournalHandover, ID: message, UUID: heldTag(message), DispatchMessageID: message, Line: line, CaptureID: "capture"}, line
}

// A relay's notice names the frame it gave up in its fixed header alone: its notice, then the
// frame's event id on a line of its own, quoted where it reads as a number. A line that names a
// message or carries blocks is no notice, and nothing after the event id is read.
func TestANoticeNamesItsFrameInItsHeaderAlone(t *testing.T) {
	notice := releasedNotice(releasedCardEvent, "say it", "refused")
	for _, row := range []struct {
		name  string
		d     delivery
		event string
	}{
		{name: "7.3.0's notice", d: delivery{content: notice}, event: releasedCardEvent},
		{name: "an event id that reads as a number", d: delivery{content: releasedNotice(`"12345678901234567890123456789012"`, "say it", "refused")},
			event: "12345678901234567890123456789012"},
		{name: "a summary that lays out another header", d: delivery{content: releasedNotice(releasedCardEvent, "\n  event_id: other\n", "refused")},
			event: releasedCardEvent},
		{name: "a line that names a message", d: delivery{content: notice, message: releasedCardMessage}},
		{name: "a line with blocks", d: delivery{content: notice, blocks: []json.RawMessage{json.RawMessage(`{"type":"text","text":"x"}`)}}},
		{name: "text before the envelope", d: delivery{content: "say this first\n" + notice}},
		{name: "another notice", d: delivery{content: strings.Replace(notice, "message not shown", "gap", 1)}},
		{name: "a field before the event id", d: delivery{content: strings.Replace(notice, "  event_id: ", "  from: x\n  event_id: ", 1)}},
		{name: "a header cut before its line ends", d: delivery{content: noticeHeader + releasedCardEvent}},
		{name: "an empty event id", d: delivery{content: noticeHeader + "\n  from: x"}},
		{name: "an event id quoted on one side", d: delivery{content: noticeHeader + `"` + releasedCardEvent + "\n  from: x"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			event, ok := noticeEvent(row.d)
			if event != row.event || ok != (row.event != "") {
				t.Fatalf("noticeEvent = %q, %v; want %q", event, ok, row.event)
			}
		})
	}
}

// The current plugin's notice of a person's Send's frame names the Send's message and attempt in
// the two lines after its event id, before any field a sender sets; a notice without them, an
// older plugin's, or one whose sender-set summary lays them out, names no Send.
func TestANoticeNamesAPersonsSendInTheFieldsAfterItsEventID(t *testing.T) {
	const event = "cd302ff0120ad433b48b8c408ebe14b3"
	notice := pluginSendNotice(event, dispatchUUID, 2, true)
	for _, row := range []struct {
		name    string
		content string
		message string
		attempt int
	}{
		{name: "the plugin's notice of a Send", content: notice, message: dispatchUUID, attempt: 2},
		{name: "an attempt TOON leaves unquoted", content: strings.Replace(notice, `attempt: "2"`, "attempt: 2", 1), message: dispatchUUID, attempt: 2},
		{name: "a quoted message id", content: strings.Replace(notice, "message_id: "+dispatchUUID, `message_id: "`+dispatchUUID+`"`, 1), message: dispatchUUID, attempt: 2},
		{name: "an older plugin's notice", content: pluginSendNotice(event, dispatchUUID, 2, false)},
		{name: "a summary that lays out the fields", content: releasedNotice(event, "\n  message_id: "+dispatchUUID+"\n  attempt: 2\n", "refused")},
		{name: "the fields after the sender's", content: strings.Replace(pluginSendNotice(event, dispatchUUID, 2, false), "  from: dispatch\n", "  from: dispatch\n  message_id: "+dispatchUUID+"\n  attempt: \"2\"\n", 1)},
		{name: "a message id with no attempt", content: strings.Replace(notice, "  attempt: \"2\"\n", "", 1)},
		{name: "an attempt that is no number", content: strings.Replace(notice, `attempt: "2"`, `attempt: "two"`, 1)},
		{name: "attempt zero", content: strings.Replace(notice, `attempt: "2"`, `attempt: "0"`, 1)},
		{name: "an empty message id", content: strings.Replace(notice, "message_id: "+dispatchUUID, `message_id: ""`, 1)},
		{name: "another notice", content: strings.Replace(notice, "message not shown", "gap", 1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			message, attempt, ok := noticeSend(delivery{content: row.content})
			if message != row.message || attempt != row.attempt || ok != (row.message != "") {
				t.Fatalf("noticeSend = %q, %d, %v; want %q, %d", message, attempt, ok, row.message, row.attempt)
			}
		})
	}
}

// A claude-envoy 7.3.0 Send a stop withdrew comes back as its card, answered withdrawn, and the
// relay sends the card twice more and then its "message not shown" notice, whose summary is the
// Send's words. The bridge answers the notice withdrawn too, so the relay settles. Across the
// session hook's 72 hours on the clock Claude Code reads neither the card, the notice nor the
// Send, and no answer claims a take; a later Send still reaches Claude Code once.
func TestANoticeOfAWithdrawnSendNeverReachesClaudeCode(t *testing.T) {
	clock := &stopClock{}
	r := newRigOn(t, clock, "--resume", sessionID)
	turn := r.beginStopPrompt(toolStop)
	chain := r.dialInbox()
	chain.writeLine(releasedSendLine(releasedCardMessage, "say the stopped Send"))
	r.logged("Envoy delivery " + releasedCardMessage + " waits")
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.release("stop-result")
	stop.stopAnswer("stop", "stopped", releasedCardMessage)
	withdrawn := "withdrawn by a stop of turn " + turn
	chain.deliveryAnswer(releasedCardMessage, withdrawn, "withdrawn")
	r.endPrompt("prompt", true)
	card := releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say the stopped Send"))
	for range 3 {
		chain.writeLine(card)
		chain.deliveryAnswer(releasedCardEvent, withdrawn, "withdrawn")
	}
	refusal := "the Legion inbox withdrew " + releasedCardEvent + ", which carries no person's message: " + withdrawn
	chain.writeLine(releasedNoticeLine(releasedNoticeID, releasedNotice(releasedCardEvent, "say the stopped Send", refusal)))
	chain.deliveryAnswer(releasedNoticeID, withdrawn, "withdrawn")
	chain.writeLine(releasedSendLine(releasedLaterMessage, "say the later Send"))
	r.stepEnds()
	if got := chain.answer(); got != (InboxAnswer{ID: releasedLaterMessage, OK: true}) {
		t.Fatalf("the later Send got %+v, want taken", got)
	}
	clock.raise(72 * time.Hour)
	r.quiet()
	read := claudeRead(r.recorded())
	if strings.Contains(read, "the stopped Send") || strings.Contains(read, "message not shown") ||
		r.writes(heldTag(releasedCardEvent)) != 0 || r.writes(releasedNoticeID) != 0 {
		t.Fatalf("Claude Code read the withdrawn Send, its card or its notice:\n%s", read)
	}
	if n := r.writes(releasedLaterMessage); n != 1 || !strings.Contains(r.recorded(), releasedFrame(t, "say the later Send", releasedLaterMessage)) {
		t.Fatalf("Claude Code read the later Send %d times, want its exact frame once:\n%s", n, read)
	}
}

// advanceClock is a Config.Clock on which time passes only as a row advances it, and each timer
// fires once the clock reaches the end it was asked for, as on the wall clock, whatever other
// timers run beside it. A row reads a bound against it as the time the clock shows when a fact
// came.
type advanceClock struct {
	mu     sync.Mutex
	now    time.Duration
	timers []advanceTimer
}

type advanceTimer struct {
	at    time.Duration
	fires chan time.Time
}

// Now is the clock's start plus how far it has advanced.
func (c *advanceClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Unix(0, 0).Add(c.now)
}

func (c *advanceClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := advanceTimer{at: c.now + d, fires: make(chan time.Time, 1)}
	c.timers = append(c.timers, timer)
	c.fireDue()
	return timer.fires
}

// advance moves the clock on by d and fires every timer whose end it reaches.
func (c *advanceClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now += d
	c.fireDue()
}

// fireDue fires each timer whose end the clock has reached. The caller holds c.mu.
func (c *advanceClock) fireDue() {
	waiting := c.timers[:0]
	for _, timer := range c.timers {
		if timer.at > c.now {
			waiting = append(waiting, timer)
			continue
		}
		timer.fires <- time.Unix(0, 0).Add(timer.at)
	}
	clear(c.timers[len(waiting):])
	c.timers = waiting
}

// time is the clock's time.
func (c *advanceClock) time() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// undecidedReleasedSend starts a fresh session reporting to held on clock, and hands claude-envoy
// 7.3.0's line of a person's Send to Claude Code, which plays script, leaving it queued behind
// another turn's result that names no input, which leaves its step open (anotherTurnsResult), so
// 30 s on the clock later the evidence rule leaves it undecided. It answers the rig and the one
// connection 7.3.0 writes its deliveries on, one at a time, once the bridge has refused that line,
// with the clock 30 s past that result: 7.3.0 knows no undecided answer, and while its line waits
// for an answer it writes no later delivery.
func undecidedReleasedSend(t *testing.T, held *fakeHeld, clock *advanceClock, script string) (*rig, *inboxClient) {
	t.Helper()
	r := startRigWith(t, readAhead, clock, func(cfg *Config) { cfg.Held = held }, "-p", "--session-id", sessionID)
	chain := r.dialInbox()
	chain.writeLine(releasedSendLine(releasedCardMessage, script))
	r.anotherTurnsResult()
	chain.noAnswer()
	clock.advance(unreadBound)
	r.logged("Envoy delivery " + releasedCardMessage + " is undecided")
	chain.plainlyRefused(releasedCardMessage)
	return r, chain
}

// quietReleasedSend is undecidedReleasedSend on quietRig's Claude Code, of unknown version and
// reporting no lifecycle state: script, which starts as quietScript does, ends the step of
// claude-envoy 7.3.0's line without echoing or writing it once the test releases "ends", so the read
// after that step leaves it undecided, before its bound, and the bridge refuses the line plainly.
// The clock still reads the line's hand-over.
func quietReleasedSend(t *testing.T, held *fakeHeld, clock *advanceClock, script string) (*rig, *inboxClient) {
	t.Helper()
	r := quietRig(t, clock, func(cfg *Config) { cfg.Held = held })
	chain := r.dialInbox()
	chain.writeLine(releasedSendLine(releasedCardMessage, script))
	r.waitFor("Claude Code to read the line", func() bool { return r.writes(releasedCardMessage) == 1 })
	chain.noAnswer()
	r.release("ends")
	r.logged("Envoy delivery " + releasedCardMessage + " is undecided")
	chain.plainlyRefused(releasedCardMessage)
	return r, chain
}

// releasedThirdMessage is a Send that comes after releasedLaterMessage; releasedLaterEvent is the
// Envoy event of claude-envoy 7.3.0's card of releasedLaterMessage; and releasedStuckScript is a
// Send the fake Claude Code leaves queued at its step's end and never runs, so the evidence rule
// leaves it undecided for good.
const (
	releasedThirdMessage = "7c2e5d1a-3b4f-4a6e-8d9c-0e1f2a3b4c5d"
	releasedLaterEvent   = "5d0c2b7a9e8f41c3b6a4d2e0f1c3b5a7"
	releasedStuckScript  = "script queued,init,assistant,result:none:1"
)

// While a claude-envoy 7.3.0 Send F is undecided, the bridge refuses its own line plainly, keeping
// its obligation, so 7.3.0's one chain of deliveries moves on: a later Send G reaches the bridge,
// is reported waiting behind the undecided one, and its line is refused plainly once the journal
// holds G's exact frame durable, so the Send H behind it reaches the bridge in turn and is held the
// same way. F is one the read after its step left undecided before its bound (quietReleasedSend).
// 7.3.0 accepted G and H at the start of F's 30 s wait for evidence, and each is reported waiting
// behind within 30 s of that on the clock. Once evidence decides F, F is taken, never written
// again, and the bridge hands G and then H over from the frames it saved, each once and exactly;
// neither refusal counts toward a give-up. Left pending, G would hold H back in 7.3.0, which would
// show H as delivered.
func TestAnUndecidedReleasedSendIsRefusedSoTheSendsBehindItReachTheBridge(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r, chain := quietReleasedSend(t, held, clock, quietFirstScript)
	accepted := clock.time()
	sends := []struct{ message, body string }{{releasedLaterMessage, "say the later Send"}, {releasedThirdMessage, "say the third Send"}}
	for _, send := range sends {
		chain.writeLine(releasedSendLine(send.message, send.body))
		r.logged("Envoy delivery " + send.message + " waits behind an input Claude Code has not decided")
		r.reported(held, heldCall{method: "Message", message: send.message, reason: HeldBehindUndecided})
		chain.plainlyRefused(send.message)
		waited := clock.time() - accepted
		t.Logf("Send %s reached the bridge and was reported waiting behind %v on the clock after 7.3.0 accepted it at the start of F's wait for evidence", send.message, waited)
		if waited > unreadBound {
			t.Fatalf("Send %s was reported waiting behind %v after its wait began, past %v", send.message, waited, unreadBound)
		}
		frame, err := userLine(send.body, nil, send.message)
		if err != nil {
			t.Fatal(err)
		}
		if record := r.journalHolds(JournalHeld, send.message); record == nil || !bytes.Equal(record.Line, frame) || record.DispatchMessageID != send.message {
			t.Fatalf("the journal holds %+v of Send %s, want its exact frame saved before its line was refused", record, send.message)
		}
	}
	r.reported(held, heldCall{method: "Session", count: 3, reason: HeldBehindUndecided})
	r.release("start")
	r.release("end")
	r.reported(held, heldCall{method: "Message", message: releasedCardMessage, reason: HeldNone})
	r.reported(held, heldCall{method: "Message", message: releasedLaterMessage, reason: HeldNone})
	r.reported(held, heldCall{method: "Message", message: releasedThirdMessage, reason: HeldNone})
	r.reported(held, heldCall{method: "Session", count: 0, reason: HeldNone})
	// F's step, the turn Claude Code runs of its own until "end", and the turn whose two steps hand G
	// and then H over: three turns end.
	for range 3 {
		r.stepEnds()
	}
	r.quiet()
	read := claudeRead(r.recorded())
	later, third := releasedFrame(t, "say the later Send", releasedLaterMessage), releasedFrame(t, "say the third Send", releasedThirdMessage)
	if r.writes(releasedCardMessage) != 1 || !strings.Contains(r.recorded(), releasedFrame(t, quietFirstScript, releasedCardMessage)) ||
		r.writes(releasedLaterMessage) != 1 || r.writes(releasedThirdMessage) != 1 ||
		!strings.Contains(r.recorded(), later) || !strings.Contains(r.recorded(), third) ||
		strings.Index(r.recorded(), later) > strings.Index(r.recorded(), third) {
		t.Fatalf("want each Send's exact frame once, the later Send before the third:\n%s", read)
	}
	for _, message := range []string{releasedCardMessage, releasedLaterMessage, releasedThirdMessage} {
		if refused := r.journalHolds(JournalRefused, message); refused != nil {
			t.Fatalf("a refusal of Send %s's line counted toward its give-up: %+v", message, refused)
		}
	}
}

// A stop while the bridge holds G, a claude-envoy 7.3.0 Send saved behind an undecided one,
// withdraws G once the journal holds that durable, naming it, and G never reaches Claude Code: not
// in that process, and not after a restart, where the journal holds G withdrawn and G's card is
// answered withdrawn. The read after the undecided Send's step left it undecided before its bound
// (quietReleasedSend), and Claude Code then runs a turn of its own, so the stop is of that turn. The
// stop names the undecided Send only on proof that it never ran: Claude Code answers the stop's
// cancel of it true (cancel:true) and drops it from its queue, and the turn its interrupt aborts
// ends, where the stop settles, naming both. A Send that started and was interrupted would be
// decided by its own evidence instead.
func TestAStopWithdrawsAReleasedSendSavedBehindAnUndecidedOne(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r, chain := quietReleasedSend(t, held, clock, "cancelscript init:self,gate:ends,result:self:0,init,cancel:true,waitinterrupt,aborted")
	chain.writeLine(releasedSendLine(releasedLaterMessage, "say must not run"))
	chain.plainlyRefused(releasedLaterMessage)
	turn := r.watch("watch").turnState("watch", true)
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	stop.stopAnswer("stop", "stopped", releasedLaterMessage, releasedCardMessage)
	r.stepEnds()
	r.expect("agent_start", nil)
	r.expect("message_end", map[string]any{"type": "message_end"})
	r.expect("agent_end", nil)
	if r.journalHolds(JournalWithdrawn, releasedLaterMessage) == nil {
		t.Fatal("the stop answered with no withdrawn record of the Send it named")
	}
	r.quiet()
	again := r.restarted()
	cards := again.dialInbox()
	cards.writeLine(releasedCardLine(releasedLaterEvent, releasedCard(releasedLaterEvent, releasedLaterMessage, "say must not run")))
	cards.withdrawnAnswer(releasedLaterEvent)
	again.quiet()
	if read := claudeRead(r.recorded()) + claudeRead(again.recorded()); strings.Contains(read, "must not run") {
		t.Fatalf("Claude Code read the withdrawn Send or its card:\n%s", read)
	}
}

// A crash once the journal holds G, a claude-envoy 7.3.0 Send saved behind an undecided one: G's
// line was refused, and so was its card twice, and 7.3.0's relay settled at its notice, so nothing
// but the bridge's record still holds G. The next bridge hands G over once, its exact frame, with
// the undecided Send held. The read after the undecided Send's step left it undecided before its
// bound, and Claude Code never names it (quietReleasedSend, quietLostScript).
func TestAReleasedSendSavedBehindAnUndecidedOneIsHandedOverOnceAfterACrash(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r, chain := quietReleasedSend(t, held, clock, quietLostScript)
	chain.writeLine(releasedSendLine(releasedLaterMessage, "say the later Send"))
	reason := chain.plainlyRefused(releasedLaterMessage)
	card := releasedCardLine(releasedLaterEvent, releasedCard(releasedLaterEvent, releasedLaterMessage, "say the later Send"))
	for range 2 {
		chain.writeLine(card)
		reason = chain.plainlyRefused(releasedLaterEvent)
	}
	chain.writeLine(releasedNoticeLine(releasedNoticeID, releasedNotice(releasedLaterEvent, "say the later Send", "the Legion inbox refused delivery "+releasedLaterEvent+": "+reason)))
	chain.withdrawnAnswer(releasedNoticeID)
	again := r.crashed(&journalFiles{}, nil, nil)
	if !testwait.Holds(5*time.Second, 5*time.Millisecond, func() bool { return again.writes(releasedLaterMessage) == 1 }) {
		t.Fatalf("after the crash Claude Code never read the Send the bridge saved: it is lost:\n%s\nthe bridge logged:\n%s", claudeRead(again.recorded()), again.log)
	}
	again.stepEnds()
	again.quiet()
	if n := again.writes(releasedLaterMessage); n != 1 || !strings.Contains(again.recorded(), releasedFrame(t, "say the later Send", releasedLaterMessage)) {
		t.Fatalf("after the crash Claude Code read the saved Send %d times, want its exact frame once:\n%s", n, claudeRead(again.recorded()))
	}
	if n := again.writes(releasedCardMessage); n != 0 {
		t.Fatalf("after the crash Claude Code read the undecided Send %d times", n)
	}
}

// The card of an undecided claude-envoy 7.3.0 Send is refused plainly too, each of the times the
// relay sends it, and its notice, whose summary is the Send's words, is answered withdrawn and never
// handed over: the bridge still owes the Send, so handing the notice over would show Claude Code
// the Send twice. Once evidence decides the Send it is taken, and Claude Code has read its words
// once. The card's refusals count nothing toward the Send's give-up.
func TestANoticeOfAnUndecidedReleasedSendIsSettledAndTheSendArrivesOnce(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r, chain := undecidedReleasedSend(t, held, clock, releasedUndecidedScript)
	card := releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, releasedUndecidedScript))
	var reason string
	for range 2 {
		chain.writeLine(card)
		reason = chain.plainlyRefused(releasedCardEvent)
	}
	refusal := "the Legion inbox refused delivery " + releasedCardEvent + ": " + reason
	chain.writeLine(releasedNoticeLine(releasedNoticeID, releasedNotice(releasedCardEvent, releasedUndecidedScript, refusal)))
	r.release("start")
	r.release("end")
	r.reported(held, heldCall{method: "Message", message: releasedCardMessage, reason: HeldNone})
	words := func() int { return strings.Count(claudeRead(r.recorded()), "gate:start,started") }
	if testwait.Holds(time.Second, 5*time.Millisecond, func() bool { return words() > 1 }) || words() != 1 {
		t.Fatalf("Claude Code read the Send's words %d times, want once:\n%s", words(), claudeRead(r.recorded()))
	}
	chain.withdrawnAnswer(releasedNoticeID)
	if r.writes(releasedCardMessage) != 1 || r.writes(heldTag(releasedCardEvent)) != 0 || r.writes(releasedNoticeID) != 0 {
		t.Fatalf("want the Send's frame once and neither its card nor its notice:\n%s", claudeRead(r.recorded()))
	}
	r.journalNamesNoCard(releasedCardEvent)
	if refused := r.journalHolds(JournalRefused, releasedCardMessage); refused != nil {
		t.Fatalf("the card's refusals counted toward its Send's give-up: %+v", refused)
	}
}

// A claude-envoy 7.3.0 card that waits on an attempt of its Send (answeredAsCard) is refused with
// that attempt's line, whatever the refusal: superseded, not taken on evidence, undecided because a
// read of the transcript that succeeded holds no row of it, which decides nothing while Claude Code
// runs (answerUnechoed; the card is refused plainly, holdUndecided), or legacy_unknown because
// which attempt was written is unknown (answeredNatively). It keeps its id as any refused line
// does, so the relay's notice of it, which names it by that id alone, is answered withdrawn while
// another attempt of the Send still holds, never shown to Claude Code.
func TestANoticeOfACardRefusedWithItsAttemptIsAnsweredWhileTheSendIsHeld(t *testing.T) {
	for _, row := range []struct {
		name   string
		refuse func(t *testing.T, b *bridge, line, card delivery)
	}{
		{name: "superseded", refuse: func(_ *testing.T, b *bridge, line, _ delivery) {
			b.supersede(line, "the transcript holds another attempt's row")
		}},
		{name: "not taken", refuse: func(_ *testing.T, b *bridge, _, card delivery) { b.answerNotTaken(card, "") }},
		{name: "undecided by a read that holds no row of it", refuse: func(_ *testing.T, b *bridge, line, _ delivery) {
			// The bridge wrote the line in a step that ended without its echo (handOver).
			b.handed = map[string]*handedFrame{line.uuid: {}}
			b.native, b.unechoed, b.covered = map[string]struct{}{}, []delivery{line}, 1
			b.answerUnechoed(nil)
		}},
		{name: "legacy_unknown", refuse: func(t *testing.T, b *bridge, line, _ delivery) {
			b.native, b.offered = map[string]struct{}{}, map[string]struct{}{line.legacy: {}}
			if !b.answeredNatively(line, nil, true) {
				t.Fatal("the line whose legacy UUID the bridge wrote was not answered")
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			b := &bridge{log: log.New(io.Discard, "", 0)}
			own, _ := guardedSend(t, "send", releasedCardMessage, 2, sendScript)
			later, _ := guardedSend(t, "later", releasedCardMessage, 3, sendScript)
			lineAnswer, cardAnswer, noticeAnswer := make(chan InboxAnswer, 1), make(chan InboxAnswer, 1), make(chan InboxAnswer, 1)
			line := delivery{id: "send", uuid: own["uuid"].(string), legacy: own["legacy_uuid"].(string), message: releasedCardMessage, answer: lineAnswer}
			card := line
			card.card, card.answer = releasedCardEvent, cardAnswer
			b.pending = []delivery{card}
			b.queue = []delivery{{id: "later", uuid: later["uuid"].(string), legacy: later["legacy_uuid"].(string), message: releasedCardMessage}}
			row.refuse(t, b, line, card)
			if got := testwait.ReceiveWithin(t, 10*time.Second, "the card's answer", "its refusal waits on nothing", cardAnswer); got.OK {
				t.Fatalf("the card got %+v, want refused", got)
			}
			notice := delivery{id: releasedNoticeID, uuid: heldTag(releasedNoticeID), derived: true, answer: noticeAnswer,
				content: releasedNotice(releasedCardEvent, "say the message", "the Legion inbox refused delivery "+releasedCardEvent)}
			if !b.answeredNotice(notice) {
				t.Fatal("the relay's notice of the refused card would reach Claude Code while another attempt of its Send is held")
			}
			if got := testwait.ReceiveWithin(t, 10*time.Second, "the notice's answer", "its withdrawal waits on nothing", noticeAnswer); got.ID != releasedNoticeID || got.OK || got.Code != "withdrawn" {
				t.Fatalf("the notice got %+v, want withdrawn", got)
			}
		})
	}
}

// pluginNoticeID is the id the current claude-envoy gives the line of a relay's notice, a random
// UUID of its own, under which it also writes the line's row.
const pluginNoticeID = "7c2d4e1a-5b3f-4c6d-8e9f-0a1b2c3d4e5f"

// pluginSendNotice is the content of the notice the current claude-envoy writes when its relay
// gives up the frame, of Envoy event event, of attempt attempt of the person's Send of Dispatch
// message message (reportFailed, failureNoticeFields): with fields, the Send's message and attempt
// follow the event id, and the summary names them in place of the Send's words. Without fields it
// is the notice of an older plugin, which names the frame's event id alone.
func pluginSendNotice(event, message string, attempt int, fields bool) string {
	send := ""
	if fields {
		send = "  message_id: " + message + "\n  attempt: " + strconv.Quote(strconv.Itoa(attempt)) + "\n"
	}
	return "envoy:\n" +
		"  notice: message not shown\n" +
		"  event_id: " + event + "\n" +
		send +
		"  from: dispatch\n" +
		"  summary: " + strconv.Quote(fmt.Sprintf("a person's message, Dispatch message %s attempt %d; its words are not shown here", message, attempt)) + "\n" +
		"  published_at: \"2026-12-18T00:06:13Z\"\n" +
		"  error: " + strconv.Quote(fmt.Sprintf("Dispatch acceptance of message %s attempt %d remains unresolved; the delivery waits for recovery (this session's transcript has not been read since the restore)", message, attempt)) + "\n" +
		"  detail: \"This session could not be shown this message, so it is not coming back on its own. Read it with the `dispatch read` command on the issue or ask it concerns.\""
}

// pluginNoticeLine is the inbox line the current claude-envoy writes a notice of content on: its
// own id, the row it derives from that id, and its receipts mark, and no message.
func pluginNoticeLine(content string) map[string]any {
	return map[string]any{"id": pluginNoticeID, "uuid": heldTag(pluginNoticeID), "content": content, "take_receipts": true}
}

// withdrawnWithin reads the inbox's answer to id within a few seconds, which must answer it
// withdrawn: a final answer that claims no take (src/legion-inbox.ts).
func (c *inboxClient) withdrawnWithin(id, why string) {
	c.t.Helper()
	got, ok := c.answerWithin(5 * time.Second)
	if !ok || got.ID != id || got.OK || got.Code != "withdrawn" || got.Error == "" {
		c.t.Fatalf("delivery %s got %+v (answered %t), want withdrawn: %s", id, got, ok, why)
	}
}

// The current claude-envoy writes a person's Send's line under the Send's Dispatch message id,
// never under its frame's Envoy event id, which is all an older plugin's notice names, so its
// relay's notice of that frame names the Send's message and attempt in fields of their own after
// the event id. Where the bridge took the Send, that notice, which tells Claude Code the message
// was not shown and is not coming back, is answered withdrawn and never reaches Claude Code. Such
// a notice of a Send the bridge holds nothing of, and an older plugin's notice of the taken Send,
// which names the frame's event id alone, keep their path: each goes to Claude Code once.
func TestAPluginsNoticeOfASendTheBridgeTookNeverReachesClaudeCode(t *testing.T) {
	for _, row := range []struct {
		name    string
		message string
		fields  bool
		shown   bool
	}{
		{name: "its notice names the taken Send", message: "dispatch-send", fields: true},
		{name: "its notice names a Send the bridge holds nothing of", message: "dispatch-other", fields: true, shown: true},
		{name: "an older plugin's notice names the frame's event id alone", message: "dispatch-send", shown: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRigOn(t, &stopClock{}, "-p", "--session-id", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, sendScript))
			r.stepEnds()
			r.takenOnceSynced(inbox, "send")
			inbox.writeLine(pluginNoticeLine(pluginSendNotice("cd302ff0120ad433b48b8c408ebe14b3", row.message, 1, row.fields)))
			if row.shown {
				within(t, r, "the notice handed over", func() bool { return r.writes(heldTag(pluginNoticeID)) == 1 })
				r.stepEnds()
			} else {
				inbox.withdrawnWithin(pluginNoticeID, "the bridge took the Send it names, so it would tell Claude Code that a message it read was not shown")
			}
			r.quiet()
			want := 0
			if row.shown {
				want = 1
			}
			if n := r.writes(heldTag(pluginNoticeID)); n != want {
				t.Fatalf("Claude Code read the notice %d times, want %d:\n%s", n, want, claudeRead(r.recorded()))
			}
			if n := r.writes(dispatchUUID); n != 1 {
				t.Fatalf("Claude Code read the Send %d times, want once:\n%s", n, claudeRead(r.recorded()))
			}
		})
	}
}

// After a restart whose read of the restored transcript fails, the bridge keeps the Send it handed
// over before the restart owed and decides it itself at the first read that succeeds. The plugin,
// whose own read failed too, gives that Send's frame up, and its relay's notice names the Send's
// message and attempt: the notice is answered withdrawn at once, and Claude Code reads the Send
// once, from the bridge's replay, and never the notice. A build that ties a notice to a Send only
// by its event id leaves it waiting for a read, and hands it over once reads work.
func TestAPluginsNoticeOfARestartsOwedSendNeverReachesClaudeCode(t *testing.T) {
	seed, line := earlierHandover(t, []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}}, nil, nil)
	var unreadable string
	clock := &stopClock{}
	r := restartRig(t, &journalFiles{}, clock, readAhead, seed, func(config string) {
		// A directory where the transcript file goes fails every read of it.
		unreadable = filepath.Join(config, "projects", "unreadable")
		if err := os.MkdirAll(filepath.Join(unreadable, sessionID+".jsonl"), 0o700); err != nil {
			t.Fatal(err)
		}
	}, "-p", "--resume", sessionID)
	within(t, r, "the owed mark", func() bool { return r.journalHolds(JournalOwed, dispatchUUID) != nil })
	r.owedWait(1, rereadDelay)
	clock.raise(rereadDelay)
	r.owedReadEnds(1, true)
	inbox := r.dialInbox()
	inbox.writeLine(pluginNoticeLine(pluginSendNotice("cd302ff0120ad433b48b8c408ebe14b3", "dispatch-send", 1, true)))
	inbox.withdrawnWithin(pluginNoticeID, "the bridge owes the Send it names and hands it over itself, so it would tell Claude Code that a message still to come is not coming back")
	if err := os.RemoveAll(unreadable); err != nil {
		t.Fatal(err)
	}
	r.owedWait(2, 2*rereadDelay)
	clock.raise(rereadDelay + 2*rereadDelay)
	r.owedReadEnds(2, false)
	within(t, r, "the owed Send handed over once more", func() bool { return r.writes(dispatchUUID) == 1 })
	r.stepEnds()
	r.quiet()
	if n := r.writes(heldTag(pluginNoticeID)); n != 0 || strings.Contains(claudeRead(r.recorded()), "message not shown") {
		t.Fatalf("Claude Code read the notice of the owed Send %d times, want never:\n%s", n, claudeRead(r.recorded()))
	}
	if n := r.writes(dispatchUUID); n != 1 || !strings.Contains(r.recorded(), "in "+string(bytes.TrimRight(line, "\n"))) {
		t.Fatalf("Claude Code read the owed Send %d times, want its exact line once:\n%s", n, r.recorded())
	}
}

// After a restart, claude-envoy 7.3.0's card of a Send the restart left undecided, kept owed or
// handed over once more is refused plainly, each of the three times the relay sends it, never
// pending and never handed over; its notice is answered withdrawn. 7.3.0's chain moves on, so a
// later Send reaches the bridge, and Claude Code once where the transcript can be read, while the
// earlier Send stays reported held.
// The earlier Send is decided as its evidence says: handed over once more it is taken, its exact
// frame read once; left undecided or owed it is never handed over, and a later restart whose
// transcript holds it decides it taken and answers the card so. None of the card's refusals counts
// toward the Send's give-up.
func TestAReleasedCardOfAnUndecidedOwedOrReplayedSendIsRefused(t *testing.T) {
	start := JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}
	unreadable := func(config string) {
		if err := os.MkdirAll(filepath.Join(config, "projects", "unreadable", sessionID+".jsonl"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const script = "script queued,started,init,gate:take,echo,completed,result:self:1"
	for _, row := range []struct {
		name     string
		witness  bool
		prepare  func(config string)
		reason   HeldReason
		replayed bool
		unread   bool
	}{
		{name: "undecided", reason: HeldUndecidedInput},
		{name: "owed", witness: true, prepare: unreadable, reason: HeldUndecidedInput, unread: true},
		{name: "replayed", witness: true, reason: HeldRecordUnsaved, replayed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			handover, line := legacyHandover(t, releasedCardMessage, script)
			seed := []JournalRecord{handover}
			if row.witness {
				seed = []JournalRecord{start, handover}
			}
			held := &fakeHeld{}
			r := heldRig(t, held, &journalFiles{}, nil, seed, row.prepare)
			r.reported(held, heldCall{method: "Message", message: releasedCardMessage, reason: row.reason})
			r.reported(held, heldCall{method: "Session", count: 1, reason: row.reason})
			if row.replayed {
				r.waitFor("the restart to hand the Send over once more", func() bool { return r.writes(releasedCardMessage) == 1 })
			}
			chain := r.dialInbox()
			card := releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, script))
			var reason string
			for range 3 {
				chain.writeLine(card)
				reason = chain.plainlyRefused(releasedCardEvent)
			}
			refusal := "the Legion inbox refused delivery " + releasedCardEvent + ": " + reason
			chain.writeLine(releasedNoticeLine(releasedNoticeID, releasedNotice(releasedCardEvent, script, refusal)))
			chain.withdrawnAnswer(releasedNoticeID)
			chain.writeLine(releasedSendLine(releasedLaterMessage, "say the later Send"))
			if row.unread {
				// The read that left the earlier Send owed fails for the later one too, which waits
				// in the queue for a read that succeeds.
				r.logged("Envoy delivery " + releasedLaterMessage + " waits")
			} else {
				if row.replayed {
					r.release("take")
				}
				r.stepEnds()
				if got := chain.answer(); got != (InboxAnswer{ID: releasedLaterMessage, OK: true}) {
					t.Fatalf("the later Send got %+v, want taken", got)
				}
			}
			r.quiet()
			recorded := r.recorded()
			want := map[bool]int{true: 1, false: 0}[row.replayed]
			if n := r.writes(releasedCardMessage); n != want || row.replayed && !strings.Contains(recorded, "in "+string(bytes.TrimRight(line, "\n"))) {
				t.Fatalf("Claude Code read the earlier Send %d times, want its exact frame %d times:\n%s", n, want, claudeRead(recorded))
			}
			if !row.unread && (r.writes(releasedLaterMessage) != 1 || !strings.Contains(recorded, releasedFrame(t, "say the later Send", releasedLaterMessage))) {
				t.Fatalf("want the later Send's exact frame once:\n%s", claudeRead(recorded))
			}
			if read := claudeRead(recorded); r.writes(heldTag(releasedCardEvent)) != 0 || r.writes(releasedNoticeID) != 0 || strings.Contains(read, "message not shown") {
				t.Fatalf("Claude Code read the card or its notice:\n%s", read)
			}
			r.journalNamesNoCard(releasedCardEvent)
			if refused := r.journalHolds(JournalRefused, releasedCardMessage); refused != nil {
				t.Fatalf("the card's refusals counted toward its Send's give-up: %+v", refused)
			}
			if row.replayed {
				return
			}
			again := r.restartedWith(func(config string) {
				writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), nativeRow(releasedCardMessage))
			})
			cards := again.dialInbox()
			cards.writeLine(card)
			if got := cards.answer(); got != (InboxAnswer{ID: releasedCardEvent, OK: true}) {
				t.Fatalf("after a restart whose transcript holds the Send, its card got %+v, want taken", got)
			}
			again.quiet()
			if n := userWritesIn(again.recorded()); n != 0 {
				t.Fatalf("after the restart Claude Code read %d user messages, want none:\n%s", n, again.recorded())
			}
		})
	}
}

// releasedDispatch serves Dispatch's record of message releasedCardMessage to the session's
// bridge: its one attempt, whose envelope is card releasedCardEvent's, with the fields record
// holds, or a refusal of the read while record holds none. It takes every held report.
func releasedDispatch(t *testing.T, record *atomic.Pointer[string]) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if req.URL.Path != "/api/v2/messages/"+releasedCardMessage || req.URL.Query().Get("session") != sessionID {
			t.Errorf("the bridge read %s, want the record of message %s for session %s", req.URL, releasedCardMessage, sessionID)
			http.Error(w, `{"code":"NOT_FOUND"}`, http.StatusNotFound)
			return
		}
		fields := record.Load()
		if fields == nil {
			http.Error(w, `{"code":"UNAVAILABLE"}`, http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":%q,"deliveries":[{"attempt":1,"session_id":%q,"envelope_id":%q,"accepted_at":"2026-12-14T07:47:18Z","accepted_as":"user_turn"%s}],"replies":[]}`,
			releasedCardMessage, sessionID, releasedCardEvent, *fields)
	}))
	t.Cleanup(server.Close)
	return server
}

// A claude-envoy 7.3.0 card of a Send the bridge holds no attempt of, as after a bridge that
// withdrew the Send died before the journal's store recorded the withdrawal, is answered from
// Dispatch's own record of that Send before it is handed over: the attempt the card's envelope
// names. Where a stop's answer named it, or 7.3.0 posted the bridge's withdrawal because none did,
// the card is answered withdrawn, each time it comes, and so is its notice: Claude Code reads
// none of them. While Dispatch cannot be read the card is held, unanswered, and read again on the
// clock; once Dispatch answers, the card is answered withdrawn, or, where nothing withdrew it,
// handed over once. A card refused while Dispatch could not be read would be lost: the relay
// writes its notice after the third refusal and never sends the card again.
func TestAReleasedCardOfASendTheBridgeHoldsNoAttemptOfIsDecidedFromDispatchsRecord(t *testing.T) {
	const (
		body          = "say the card's Send"
		stopAnswered  = `,"state":"sent","withdrawn_at":"2026-12-14T07:47:20Z"`
		postedRefusal = `,"state":"failed","error":"Claude Code did not run this message: the Legion bridge withdrew it (withdrawn by a stop of turn t). Send it again to run it."`
		notWithdrawn  = `,"state":"sent"`
	)
	for _, row := range []struct {
		name       string
		unreadable bool
		record     string
		withdrawn  bool
	}{
		{name: "a stop's answer named it", record: stopAnswered, withdrawn: true},
		{name: "7.3.0 posted the bridge's withdrawal", record: postedRefusal, withdrawn: true},
		{name: "unreadable, then withdrawn", unreadable: true, record: stopAnswered, withdrawn: true},
		{name: "unreadable, then not withdrawn", unreadable: true, record: notWithdrawn},
	} {
		t.Run(row.name, func(t *testing.T) {
			var record atomic.Pointer[string]
			if !row.unreadable {
				record.Store(&row.record)
			}
			server := releasedDispatch(t, &record)
			clock := &stopClock{}
			r := startRigWith(t, readAhead, clock, func(cfg *Config) {
				cfg.Held = NewHeldReporter(HeldReporterConfig{DispatchURL: server.URL, SessionID: sessionID, HTTP: server.Client(), Clock: clock})
			}, "-p", "--session-id", sessionID)
			content := releasedCard(releasedCardEvent, releasedCardMessage, body)
			card := releasedCardLine(releasedCardEvent, content)
			chain := r.dialInbox()
			chain.writeLine(card)
			if row.unreadable {
				if got, answered := chain.answerWithin(500 * time.Millisecond); answered {
					// 7.3.0's relay sends a refused card again, and after its third failure writes
					// the notice and never sends the card again.
					for failures := 1; ; failures++ {
						if got.OK || got.Code == "withdrawn" {
							t.Fatalf("while Dispatch could not be read the card got %+v, want it held", got)
						}
						if failures == 3 {
							break
						}
						chain.writeLine(card)
						got, _ = chain.answerWithin(5 * time.Second)
					}
					chain.writeLine(releasedNoticeLine(releasedNoticeID, releasedNotice(releasedCardEvent, body, got.Error)))
				} else {
					r.logged("Envoy delivery " + releasedCardEvent + " is held")
				}
				record.Store(&row.record)
				clock.raise(rereadDelay)
			}
			if !row.withdrawn {
				if !testwait.Holds(5*time.Second, 5*time.Millisecond, func() bool { return r.writes(heldTag(releasedCardEvent)) == 1 }) {
					t.Fatalf("the card's Send never reached Claude Code once Dispatch showed it not withdrawn: it is lost:\n%s\nthe bridge logged:\n%s", claudeRead(r.recorded()), r.log)
				}
				r.stepEnds()
				if got := chain.answer(); got != (InboxAnswer{ID: releasedCardEvent, OK: true}) {
					t.Fatalf("the card got %+v, want taken once handed over", got)
				}
				r.quiet()
				if n := r.writes(heldTag(releasedCardEvent)); n != 1 || !strings.Contains(r.recorded(), releasedFrame(t, content, heldTag(releasedCardEvent))) {
					t.Fatalf("Claude Code read the card %d times, want its exact frame once:\n%s", n, claudeRead(r.recorded()))
				}
				return
			}
			chain.withdrawnAnswer(releasedCardEvent)
			for range 2 {
				chain.writeLine(card)
				chain.withdrawnAnswer(releasedCardEvent)
			}
			chain.writeLine(releasedNoticeLine(releasedNoticeID, releasedNotice(releasedCardEvent, body, "the Legion inbox withdrew "+releasedCardEvent)))
			chain.withdrawnAnswer(releasedNoticeID)
			r.quiet()
			if read := claudeRead(r.recorded()); strings.Contains(read, body) || strings.Contains(read, "message not shown") {
				t.Fatalf("Claude Code read the withdrawn Send's card or notice:\n%s", read)
			}
		})
	}
}

// While Dispatch's record of a claude-envoy 7.3.0 card's Send cannot be read, the card stays held,
// unanswered and unwritten, with no limit, and the record is read again at a rate that backs off
// on the bridge's clock: 1 s after the first failure, doubling to 30 s, and 30 s from then on;
// no read comes before its wait has passed. Once a read succeeds the card is answered as any card
// is: here, no stop withdrew its Send, so it is handed over and taken.
func TestACardWhoseRecordCannotBeReadIsReadAgainBackingOffTo30s(t *testing.T) {
	const failures = 8
	var reads atomic.Int32
	held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead {
		if reads.Add(1) <= failures {
			return WithdrawalRead{Err: errors.New("Dispatch cannot be reached")}
		}
		return WithdrawalRead{}
	}}
	clock := &stopClock{}
	r := startRigWith(t, readAhead, clock, func(cfg *Config) { cfg.Held = held }, "-p", "--session-id", sessionID)
	chain := r.dialInbox()
	chain.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say the card's Send")))
	waits := func() []string {
		var waits []string
		for _, line := range strings.Split(r.log.String(), "\n") {
			if _, wait, ok := strings.Cut(line, "it is read again in "); ok {
				waits = append(waits, wait)
			}
		}
		return waits
	}
	var at time.Duration
	for n := 1; n <= failures; n++ {
		r.waitFor(fmt.Sprintf("read %d of Dispatch's record", n), func() bool { return int(reads.Load()) >= n })
		wait := min(rereadDelay<<(n-1), unreadBound)
		at += wait
		// The bridge sets its wait from the clock's time once read n has ended; a raise before
		// then could fire another timer of the rig's and move that time on.
		r.waitFor(fmt.Sprintf("the wait before read %d", n+1), func() bool { return len(waits()) >= n })
		if got := waits()[n-1]; got != wait.String() {
			t.Fatalf("the bridge waits %s before read %d, want %v", got, n+1, wait)
		}
		clock.raise(at - time.Millisecond)
		if testwait.Holds(200*time.Millisecond, 5*time.Millisecond, func() bool { return int(reads.Load()) > n }) {
			t.Fatalf("read %d came before its wait of %v had passed on the bridge's clock", n+1, wait)
		}
		chain.noAnswer()
		if written := r.writes(heldTag(releasedCardEvent)); written != 0 {
			t.Fatalf("the card was written %d times while Dispatch could not be read", written)
		}
		clock.raise(at)
	}
	r.waitFor("the card handed over once a read succeeds", func() bool { return r.writes(heldTag(releasedCardEvent)) == 1 })
	r.stepEnds()
	if got := chain.answer(); got != (InboxAnswer{ID: releasedCardEvent, OK: true}) {
		t.Fatalf("the card got %+v, want taken once handed over", got)
	}
}

// A claude-envoy 7.3.0 card held while Dispatch's record of its Send cannot be read waits in the
// bridge's own queue, so a stop of the turn running withdraws it as a saved line: once the card's
// withdrawn record is durable, the card is answered withdrawn and the stop's answer names its
// Send. The Send never reaches Claude Code: not the card, not the card offered again in that
// process, and not the card offered after a restart, which answers it withdrawn from the journal.
func TestAStopWithdrawsACardHeldWhileDispatchCannotBeRead(t *testing.T) {
	held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead {
		return WithdrawalRead{Err: errors.New("Dispatch cannot be reached")}
	}}
	files := &journalFiles{}
	r := cancelRig(t, &stopClock{}, func(cfg *Config) { cfg.Held, cfg.journalFile = held, files.open })
	w := r.idleWatch()
	card := releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say must not run"))
	cards := r.dialInbox()
	cards.writeLine(card)
	r.logged("Envoy delivery " + releasedCardEvent + " is held: Dispatch's record of Dispatch message " + releasedCardMessage + " cannot be read")
	fc := r.dialInbox()
	fc.writeLine(marked("f", cancelF, "cancelscript queued,started,init,line:F-started,waitinterrupt,echo,aborted:self"))
	turn := w.turnState("watch", true)
	r.expect("agent_start", nil)
	r.logged(notJSONLogged("F-started"))
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	stop.stopAnswer("stop", "stopped", releasedCardMessage)
	if !slices.ContainsFunc(r.journal(), func(record JournalRecord) bool {
		return record.Kind == JournalWithdrawn && record.DispatchMessageID == releasedCardMessage
	}) {
		t.Fatal("the stop named the card's Send with no withdrawn record of it in the journal")
	}
	cards.withdrawnAnswer(releasedCardEvent)
	r.takenOnceSynced(fc, "f")
	r.expect("message_end", nil)
	r.expect("agent_end", nil)
	cards.writeLine(card)
	cards.withdrawnAnswer(releasedCardEvent)
	r.quiet()
	again := r.restarted()
	offered := again.dialInbox()
	offered.writeLine(card)
	offered.withdrawnAnswer(releasedCardEvent)
	again.quiet()
	if read := claudeRead(r.recorded()) + claudeRead(again.recorded()); strings.Contains(read, "must not run") {
		t.Fatalf("Claude Code read the withdrawn card's Send:\n%s", read)
	}
}

// A stop that comes while a Send's handover record is being made durable (stopRecording), with a
// claude-envoy 7.3.0 card held while Dispatch's record of its Send cannot be read, withdraws that
// card as a saved line too: the stop is answered at its bound naming nothing, since no withdrawal
// is durable yet; once the journal records again, the card and the Send are answered withdrawn.
// Neither reaches Claude Code, in that process or after a restart, which answers each withdrawn
// from the journal.
func TestAStopWhileAHandoverIsRecordedWithdrawsAHeldCard(t *testing.T) {
	held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead {
		return WithdrawalRead{Err: errors.New("Dispatch cannot be reached")}
	}}
	files, clock := &journalFiles{}, &stopClock{}
	files.holdSyncs(t)
	r := startRigWith(t, readAhead, clock, func(cfg *Config) { cfg.Held, cfg.journalFile = held, files.open }, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	journalStarts(t, files)
	w := r.idleWatch()
	card := releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say the card must not run"))
	cards := r.dialInbox()
	cards.writeLine(card)
	r.logged("Envoy delivery " + releasedCardEvent + " is held: Dispatch's record of Dispatch message " + releasedCardMessage + " cannot be read")
	inbox := r.dialInbox()
	send := marked("send", dispatchUUID, "say the Send must not run")
	inbox.writeLine(send)
	heldSync(t, files, "the Send's handover sync")
	turn := w.turnState("watch", true)
	r.expect("agent_start", nil)
	stop := r.requestStop("stop", turn)
	r.logged("stop stop withdraws Envoy delivery send, whose handover record the journal has not made durable")
	r.stopAnsweredOrBound(clock, "stop")
	stop.stopAnswer("stop", "stopped")
	r.expect("agent_end", nil)
	r.expectInterrupts(0)
	freeHeldSyncs(files)
	withdrawn := func(message string) bool {
		return slices.ContainsFunc(r.journal(), func(record JournalRecord) bool {
			return record.Kind == JournalWithdrawn && record.DispatchMessageID == message
		})
	}
	r.waitFor("the journal to hold the card's withdrawal", func() bool { return withdrawn(releasedCardMessage) })
	cards.withdrawnAnswer(releasedCardEvent)
	inbox.withdrawnAnswer("send")
	r.quiet()
	again := r.restarted()
	offered := again.dialInbox()
	offered.writeLine(card)
	offered.withdrawnAnswer(releasedCardEvent)
	offered.writeLine(send)
	offered.withdrawnAnswer("send")
	again.quiet()
	if read := claudeRead(r.recorded()) + claudeRead(again.recorded()); strings.Contains(read, "must not run") {
		t.Fatalf("Claude Code read the withdrawn card's Send or the withdrawn Send:\n%s", read)
	}
}

// A claude-envoy 7.3.0 card that Dispatch's record shows not withdrawn waits in the bridge's queue
// behind F's step, naming its Send only in its envelope. A stop of the turn running withdraws it
// all the same, as a saved line: once the card's withdrawn record is durable the card is answered
// withdrawn and the stop's answer names its Send. The Send never
// reaches Claude Code: not after the stop, not the card the relay offers twice more in that
// process, not the relay's notice once it gives the card up, and not the card offered after a
// restart, which answers it withdrawn from the journal. A head whose stop matches queued lines by
// Dispatch message alone leaves the card queued, and it runs after the stop.
func TestAStopWithdrawsACardQueuedAfterDispatchShowedItNotWithdrawn(t *testing.T) {
	held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}
	files := &journalFiles{}
	r := cancelRig(t, &stopClock{}, func(cfg *Config) { cfg.Held, cfg.journalFile = held, files.open })
	w := r.idleWatch()
	fc := r.dialInbox()
	fc.writeLine(marked("f", cancelF, "cancelscript queued,started,init,line:F-started,waitinterrupt,echo,aborted:self"))
	turn := w.turnState("watch", true)
	r.expect("agent_start", nil)
	r.logged(notJSONLogged("F-started"))
	card := releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say must not run"))
	cards := r.dialInbox()
	cards.writeLine(card)
	r.logged("Envoy delivery " + releasedCardEvent + " is a card of Dispatch message " + releasedCardMessage + ", which Dispatch records no stop withdrew")
	stop := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	var got stopWireAnswer
	stop.readLine(&got)
	if testwait.Holds(500*time.Millisecond, 5*time.Millisecond, func() bool { return strings.Contains(claudeRead(r.recorded()), "must not run") }) {
		t.Fatalf("Claude Code read the queued card's Send after the stop, answered %+v:\n%s", got, claudeRead(r.recorded()))
	}
	if got.ID != "stop" || !got.OK || got.Outcome != "stopped" || !slices.Equal(got.Withdrawn, []string{releasedCardMessage}) {
		t.Fatalf("the stop was answered %+v, want stopped naming the card's Send %s", got, releasedCardMessage)
	}
	if !slices.ContainsFunc(r.journal(), func(record JournalRecord) bool {
		return record.Kind == JournalWithdrawn && record.DispatchMessageID == releasedCardMessage
	}) {
		t.Fatal("the stop named the card's Send with no withdrawn record of it in the journal")
	}
	cards.withdrawnAnswer(releasedCardEvent)
	r.takenOnceSynced(fc, "f")
	r.expect("message_end", nil)
	r.expect("agent_end", nil)
	for range 2 {
		cards.writeLine(card)
		cards.withdrawnAnswer(releasedCardEvent)
	}
	cards.writeLine(releasedNoticeLine(releasedNoticeID, releasedNotice(releasedCardEvent, "say must not run", "the Legion inbox withdrew "+releasedCardEvent)))
	cards.withdrawnAnswer(releasedNoticeID)
	r.quiet()
	again := r.restarted()
	offered := again.dialInbox()
	offered.writeLine(card)
	offered.withdrawnAnswer(releasedCardEvent)
	again.quiet()
	if read := claudeRead(r.recorded()) + claudeRead(again.recorded()); strings.Contains(read, "must not run") || strings.Contains(read, "message not shown") {
		t.Fatalf("Claude Code read the withdrawn card's Send:\n%s", read)
	}
}

// A claude-envoy 7.3.0 card that Dispatch's record shows not withdrawn starts a turn, and a stop
// of that turn comes while the card's own handover record is being made durable (stopRecording).
// The stop withdraws the card as a saved line, identified by its envelope: the card is never
// written, and once its withdrawn record, which names the card's Send, is durable, the card is
// answered withdrawn. Where that record is durable before the stop's bound, the stop's answer names
// the Send, which the plugin shows as a stop's withdrawal, and the bridge posts no reply of its
// own. Where the journal holds the record past the bound, the stop is answered there naming
// nothing, and the withdrawal is late: once the record is durable the bridge posts claude-envoy
// 7.3.0's withdrawal reply, once, so the card never keeps Delivered. The card the relay offers twice
// more, the relay's notice once it gives the card up, and the card offered after a restart are
// each answered withdrawn, and Claude Code reads none of them. A head whose stop knows a Send only
// by its line's message withdraws no card here and names nothing; one that withdraws the card late
// without marking it late posts no reply; one that matches a withdrawal to a restored handover by
// message alone hands the card over again after the restart.
func TestAStopWhileACardsOwnHandoverIsRecordedWithdrawsTheCard(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(map[bool]string{false: "the withdrawal is durable before the bound", true: "the journal holds the withdrawal past the bound"}[late], func(t *testing.T) {
			held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}
			files, clock := &journalFiles{}, &stopClock{}
			files.holdSyncs(t)
			holding(files, false)
			r := cancelRig(t, clock, func(cfg *Config) { cfg.Held, cfg.journalFile = held, files.open })
			t.Cleanup(func() { freeHeldSyncs(files) })
			w := r.idleWatch()
			card := releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say the card must not run"))
			cards := r.dialInbox()
			holding(files, true)
			cards.writeLine(card)
			handover := heldSyncWithin(t, r, files, JournalHandover, heldTag(releasedCardEvent))
			turn := w.turnState("watch", true)
			r.expect("agent_start", nil)
			stop := r.requestStop("stop", turn)
			r.logged("stop stop withdraws Envoy delivery " + releasedCardEvent + ", whose handover record the journal has not made durable")
			handover.free()
			reply := heldCall{method: "WithdrawalReply", message: releasedCardMessage, why: "withdrawn by a stop of turn " + turn}
			if late {
				withdrawal := heldSyncWithin(t, r, files, JournalWithdrawn, heldTag(releasedCardEvent))
				clock.raise(stopBound)
				stop.stopAnswer("stop", "stopped")
				cards.noAnswer()
				withdrawal.free()
			}
			freeHeldSyncs(files)
			if !late {
				stop.stopAnswer("stop", "stopped", releasedCardMessage)
			}
			r.expect("agent_end", nil)
			if withdrawal := r.journalHolds(JournalWithdrawn, heldTag(releasedCardEvent)); withdrawal == nil || withdrawal.DispatchMessageID != releasedCardMessage {
				t.Fatalf("the card's withdrawn record is %+v, want one naming its Send %s:\n%+v", withdrawal, releasedCardMessage, r.journal())
			}
			cards.withdrawnAnswer(releasedCardEvent)
			if late {
				repliedOnce(t, held, reply)
			} else if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return slices.Contains(held.taken(), reply) }) {
				t.Fatalf("the bridge posted a withdrawal the stop's answer named: %+v", held.taken())
			}
			for range 2 {
				cards.writeLine(card)
				cards.withdrawnAnswer(releasedCardEvent)
			}
			cards.writeLine(releasedNoticeLine(releasedNoticeID, releasedNotice(releasedCardEvent, "say the card must not run", "the Legion inbox withdrew "+releasedCardEvent)))
			cards.withdrawnAnswer(releasedNoticeID)
			r.quiet()
			r.expectInterrupts(0)
			again := r.restarted()
			offered := again.dialInbox()
			offered.writeLine(card)
			offered.withdrawnAnswer(releasedCardEvent)
			again.quiet()
			if read := claudeRead(r.recorded()) + claudeRead(again.recorded()); strings.Contains(read, "must not run") || strings.Contains(read, "message not shown") {
				t.Fatalf("Claude Code read the withdrawn card's Send:\n%s", read)
			}
		})
	}
}

// repliedOnce fails t unless held takes reply, the bridge's post of a claude-envoy 7.3.0 Send's
// withdrawal that no stop's answer named, within five seconds, and takes no other post of that
// Send's withdrawal after it. The reply shows the card the bridge's withdrawal, with the stop's
// words (withdrawalReply); a card with none keeps Delivered until the bridge next starts.
func repliedOnce(t *testing.T, held *fakeHeld, reply heldCall) {
	t.Helper()
	replies := func() []heldCall {
		return slices.DeleteFunc(held.taken(), func(c heldCall) bool { return c.method != reply.method || c.message != reply.message })
	}
	if !testwait.Holds(5*time.Second, 5*time.Millisecond, func() bool { return len(replies()) > 0 }) {
		t.Fatalf("the withdrawal of %s, which no stop's answer named, was never posted to Dispatch: %+v", reply.message, held.taken())
	}
	if got := replies(); got[0] != reply || testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return len(replies()) > 1 }) {
		t.Fatalf("the withdrawal of %s was posted as %+v, want %+v once", reply.message, replies(), reply)
	}
}

// After a restart, before any read of the transcript has succeeded, a stop of the turn running
// does not withdraw a claude-envoy 7.3.0 card of a Send the bridge holds no attempt of, held on
// Dispatch's read or queued once read: Claude Code may have run that Send before the restart. The
// stop records its intent for the card, naming its Send, and the card waits for a read. A read
// that finds the Send's row answers the card taken; one that finds none withdraws it with the
// stop's words, late and unnamed, since the stop has answered, and posts that withdrawal to
// Dispatch once, so the card shows the bridge's withdrawal, never Delivered. Claude Code never
// reads the card. A head that withdraws the card at the stop tells the person to send again a Send
// that ran; one that withdraws it at the read without marking it late posts nothing, and the card
// reads Delivered until the bridge next starts.
func TestAStopBeforeTheFirstGoodReadWithdrawsACardOnlyOnceAReadFindsNoRow(t *testing.T) {
	for _, row := range []struct {
		name        string
		queued, ran bool
	}{
		{name: "held on Dispatch's read, the transcript holds its Send's row", ran: true},
		{name: "held on Dispatch's read, no row"},
		{name: "queued once read, the transcript holds its Send's row", queued: true, ran: true},
		{name: "queued once read, no row", queued: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead {
				if row.queued {
					return WithdrawalRead{}
				}
				return WithdrawalRead{Err: errors.New("Dispatch cannot be reached")}
			}}
			files, clock := &journalFiles{}, &stopClock{}
			var unreadable string
			r := heldRig(t, held, files, clock, nil, func(config string) {
				if row.ran {
					writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), nativeRow(heldTag(releasedCardMessage)))
				}
				// A directory where the transcript file goes fails every read of it.
				unreadable = filepath.Join(config, "projects", "unreadable")
				if err := os.MkdirAll(filepath.Join(unreadable, sessionID+".jsonl"), 0o700); err != nil {
					t.Fatal(err)
				}
			})
			w := r.idleWatch()
			r.prompt("prompt", "cancelscript queued,started,init,echo,line:P-started,waitinterrupt,aborted:self")
			turn := w.turnState("watch", true)
			r.logged(notJSONLogged("P-started"))
			cards := r.dialInbox()
			cards.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, "say the card must not run")))
			if row.queued {
				r.logged("Envoy delivery " + releasedCardEvent + " is a card of Dispatch message " + releasedCardMessage + ", which Dispatch records no stop withdrew")
			} else {
				r.logged("Envoy delivery " + releasedCardEvent + " is held: Dispatch's record of Dispatch message " + releasedCardMessage + " cannot be read")
			}
			stop := r.requestStop("stop", turn)
			r.waitInterrupts(1)
			stop.stopAnswer("stop", "stopped")
			if intent := r.journalHolds(JournalStopTarget, heldTag(releasedCardEvent)); intent == nil || intent.DispatchMessageID != releasedCardMessage {
				t.Fatalf("the stop's intent for the card is %+v, want one naming its Send %s:\n%+v", intent, releasedCardMessage, r.journal())
			}
			cards.noAnswer()
			if err := os.RemoveAll(unreadable); err != nil {
				t.Fatal(err)
			}
			clock.raise(10 * rereadDelay)
			if row.ran {
				if got := cards.answer(); got != (InboxAnswer{ID: releasedCardEvent, OK: true}) {
					t.Fatalf("the card got %+v, want taken: the transcript holds its Send's row", got)
				}
			} else {
				cards.withdrawnAnswer(releasedCardEvent)
				repliedOnce(t, held, heldCall{method: "WithdrawalReply", message: releasedCardMessage, why: "withdrawn by a stop of turn " + turn})
			}
			if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return strings.Contains(claudeRead(r.recorded()), "the card must not run") }) {
				t.Fatalf("Claude Code read the card:\n%s", claudeRead(r.recorded()))
			}
		})
	}
}

// A rewrite drops the Sends settled for good and every response record a restart does not read,
// and a restart after it decides each attempt it keeps as a restart on the whole journal does: the
// owed Send with responses of its capture after its handover stays undecided, the Send whose
// context is lost whole under the capture's witness is handed over once more, once, and no Send
// taken and sealed, whose row the transcript holds, is handed over.
func TestARestartAfterARewriteDecidesEachAttemptAsBefore(t *testing.T) {
	handover := func(id, uuid, capture string) JournalRecord {
		line, err := userLine(sendScript, nil, uuid)
		if err != nil {
			t.Fatal(err)
		}
		return JournalRecord{Kind: JournalHandover, ID: id, UUID: uuid, DispatchMessageID: "dispatch-" + id, Line: line, ReceiptRequired: true, CaptureID: capture}
	}
	response := func(capture string, request uint64) JournalRecord {
		return JournalRecord{Kind: JournalResponse, CaptureID: capture, Request: request, Bytes: 2, Data: []byte("{}")}
	}
	whole := []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "old", ClaudeVersion: fakeClaudeVersion}, handover("owed", otherUUID, "old"),
		response("old", 1), response("old", 2), {Kind: JournalOwed, ID: "owed", UUID: otherUUID}, response("old", 3),
		{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}}
	var taken []string
	for i := range 20 {
		uuid := fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
		attempt := []JournalAttempt{{ID: uuid, UUID: uuid}}
		taken = append(taken, uuid)
		whole = append(whole, handover(uuid, uuid, "capture"), response("capture", uint64(2*i+1)),
			JournalRecord{Kind: JournalTake, ID: uuid, UUID: uuid, Evidence: JournalEvidenceEcho},
			JournalRecord{Kind: JournalOutput, Handovers: attempt, MessageID: "assistant-" + uuid}, response("capture", uint64(2*i+2)),
			JournalRecord{Kind: JournalSealed, Handovers: attempt})
	}
	whole, line := earlierHandover(t, whole, nil, nil)
	entries := make([]journalEntry, len(whole))
	for i, r := range whole {
		entries[i] = journalEntry{record: r}
	}
	kept, _, _, err := keptJournal(entries, func(a JournalAttempt) (bool, error) { return slices.Contains(taken, a.UUID), nil })
	if err != nil {
		t.Fatal(err)
	}
	rewritten := make([]JournalRecord, len(kept))
	for i, entry := range kept {
		rewritten[i] = entry.record
	}
	if len(rewritten) != 6 {
		t.Fatalf("the rewrite kept %d of %d records, want 6: %v", len(rewritten), len(whole), journalKinds(rewritten))
	}
	var rows strings.Builder
	for _, uuid := range taken {
		rows.WriteString(nativeRow(uuid))
	}
	transcript := func(config string) {
		writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), rows.String())
	}
	for name, seed := range map[string][]JournalRecord{"the whole journal": whole, "the rewritten journal": rewritten} {
		t.Run(name, func(t *testing.T) {
			r := restartRig(t, &journalFiles{}, nil, readAhead, seed, transcript, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			r.stepEnds()
			if n := r.writes(dispatchUUID); n != 1 || !strings.Contains(r.recorded(), "in "+string(bytes.TrimRight(line, "\n"))) {
				t.Fatalf("Claude Code read %d frames of the lost Send, want its exact line once:\n%s\nthe bridge logged:\n%s", n, r.recorded(), r.log)
			}
			inbox.writeLine(marked("owed", otherUUID, sendScript))
			inbox.undecidedAnswer("owed")
			r.waitFor("the owed Send's undecided mark", func() bool { return r.journalHolds(JournalUndecided, otherUUID) != nil })
			r.quiet()
			for _, uuid := range append(taken, otherUUID) {
				if n := r.writes(uuid); n != 0 {
					t.Fatalf("attempt %s was handed over %d times", uuid, n)
				}
			}
			if n := r.writes(dispatchUUID); n != 1 {
				t.Fatalf("the lost Send was handed over %d times", n)
			}
		})
	}
}

// An agent's message an earlier bridge decided not taken, which its client then offered again
// while input Claude Code had not decided held the queue, was saved behind that input and answered
// undecided: its client holds it and writes no line of it again. The restart hands it over once,
// from its saved frame. A restart that judges the attempt by its earlier handover alone leaves it
// to an offer that never comes, and the message is lost.
func TestARestartHandsOverAFrameSavedAfterItsNotTakenDecision(t *testing.T) {
	line, err := userLine(sendScript, nil, agentUUID)
	if err != nil {
		t.Fatal(err)
	}
	seed := []JournalRecord{
		{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion},
		{Kind: JournalHandover, ID: "a", UUID: agentUUID, Line: line, ReceiptRequired: true, CaptureID: "capture"},
		{Kind: JournalDecided, ID: "a", UUID: agentUUID, Outcome: JournalOutcomeNotTaken},
		{Kind: JournalRefused, ID: "a", UUID: agentUUID, Count: 1, Reason: errNotTaken.Error()},
		{Kind: JournalAck, ID: "a", UUID: agentUUID, Of: JournalAckRefused, Count: 1},
		{Kind: JournalHeld, ID: "a", UUID: agentUUID, Line: line, ReceiptRequired: true},
		{Kind: JournalUndecided, ID: "a", UUID: agentUUID},
	}
	r := restartRig(t, &journalFiles{}, nil, readAhead, seed, nil, "-p", "--resume", sessionID)
	within(t, r, "Claude Code to read the agent's message", func() bool { return r.writes(agentUUID) == 1 })
	twice := testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(agentUUID) > 1 })
	if n := r.writes(agentUUID); twice || n != 1 || !strings.Contains(r.recorded(), "in "+string(bytes.TrimRight(line, "\n"))) {
		t.Fatalf("Claude Code read %d frames of the agent's message, want its saved line once:\n%s\nthe bridge logged:\n%s", n, r.recorded(), r.log)
	}
}

// A Send that a UserPromptSubmit hook removed from Claude Code's queue, which the restored
// transcript records as a queue-operation removal (dropped_by_hook) naming its uuid, never ran,
// though the output of the turn it waited behind follows its handover. With nothing that descends
// from it, the restart decides it not taken and leaves it to its client's next offer, which goes
// to Claude Code once. A removal that names another input, whose words may be the Send's, is no
// evidence of the Send: the output after its handover leaves it undecided, and its next offer is
// answered undecided and not handed over.
func TestARestartLeavesASendAHookDroppedToItsNextOffer(t *testing.T) {
	start := JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}
	output := JournalRecord{Kind: JournalOutput, Handovers: []JournalAttempt{{ID: "send", UUID: dispatchUUID}}, MessageID: "assistant-one"}
	for _, row := range []struct {
		name     string
		command  string
		notTaken bool
	}{
		{name: "a removal of the Send", command: dispatchUUID, notTaken: true},
		{name: "a removal of another input", command: otherUUID},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, _ := earlierHandover(t, []JournalRecord{start}, []JournalRecord{output}, nil)
			// The shape of a hook's removal in Claude Code 2.1.310's transcript.
			removal := `{"type":"queue-operation","operation":"remove","reason":"dropped_by_hook","timestamp":"2026-12-13T18:46:40.512Z","sessionId":"s","commandUuid":"` + row.command + `"}` + "\n"
			r := restartRig(t, &journalFiles{}, nil, readAhead, seed, func(config string) {
				writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), removal)
			}, "-p", "--resume", sessionID)
			offered := r.dialInbox()
			if !row.notTaken {
				loggedWithin(t, r, "the restart leaves attempt "+dispatchUUID+" undecided")
				offered.writeLine(marked("send", dispatchUUID, sendScript))
				offered.answeredUndecidedWithin("send")
				if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return userWritesIn(r.recorded()) != 0 }) {
					t.Fatalf("the restart handed the Send over on another input's removal:\n%s\nthe bridge logged:\n%s", r.recorded(), r.log)
				}
				if record := r.journalHolds(JournalDecided, dispatchUUID); record != nil {
					t.Fatalf("the journal holds %+v, which no evidence of the Send decided", record)
				}
				return
			}
			loggedWithin(t, r, "the restart leaves attempt "+dispatchUUID+" to its next offer")
			within(t, r, "the restart's not-taken record of the Send", func() bool {
				record := r.journalHolds(JournalDecided, dispatchUUID)
				return record != nil && record.Outcome == JournalOutcomeNotTaken
			})
			offered.writeLine(marked("send", dispatchUUID, sendScript))
			within(t, r, "Claude Code to read the Send", func() bool { return userWritesIn(r.recorded()) == 1 })
			if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return userWritesIn(r.recorded()) > 1 }) {
				t.Fatalf("Claude Code read the Send %d times, want once:\n%s\nthe bridge logged:\n%s", userWritesIn(r.recorded()), r.recorded(), r.log)
			}
		})
	}
}

// A person's Send whose client takes receipts, which a restart takes with its turn incomplete and
// finds no row of, is answered transcript_unread with the report of that take: turn_incomplete,
// its history lost, the tool names the output records of its turn carry after its handover, in
// record order and once each, and whether its turn reached its own result. Where those records
// name no tool, the report says none only where the handover's capture started before it, no
// model response of that capture followed it and no append of its turn failed, and unknown
// otherwise, so a turn that may have started a tool never reads as one that recorded none. A turn
// sealed by Claude Code's exit, or one a stop targeted, did not reach its own result.
func TestARestartReportsATakeWithItsTurnIncomplete(t *testing.T) {
	start := []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}}
	take := JournalRecord{Kind: JournalTake, ID: "send", UUID: dispatchUUID, Evidence: JournalEvidenceEcho}
	attempt := []JournalAttempt{{ID: "send", UUID: dispatchUUID}}
	output := func(message string, names ...string) JournalRecord {
		ids := make([]string, len(names))
		for i := range names {
			ids[i] = message + "-" + strconv.Itoa(i)
		}
		return JournalRecord{Kind: JournalOutput, Handovers: attempt, MessageID: message, ToolUseIDs: ids, ToolNames: names}
	}
	// A taken decision of an earlier restart bars the replay where nothing else does.
	decided := JournalRecord{Kind: JournalDecided, ID: "send", UUID: dispatchUUID, Outcome: JournalOutcomeTaken}
	unknown := takenReport{Reason: takenTurnIncomplete, ToolRecord: takenToolsUnknown, HistoryLost: true}
	for _, row := range []struct {
		name          string
		before, after []JournalRecord
		want          takenReport
	}{
		{name: "tools named", before: start, after: []JournalRecord{output("assistant-one", "Bash", "Read"), output("assistant-two", "Bash")},
			want: takenReport{Reason: takenTurnIncomplete, Tools: []string{"Bash", "Read"}, ToolRecord: takenToolsNamed, HistoryLost: true}},
		{name: "no tool recorded", before: start, after: []JournalRecord{decided},
			want: takenReport{Reason: takenTurnIncomplete, ToolRecord: takenToolsNone, HistoryLost: true}},
		{name: "unknown after a model response", before: start, after: []JournalRecord{{Kind: JournalResponse, CaptureID: "capture", Request: 1, Bytes: 2, Data: []byte("{}")}}, want: unknown},
		{name: "unknown with no capture start", want: unknown},
		{name: "unknown after a failed write", before: start, after: []JournalRecord{{Kind: JournalFailedWrite, Handovers: attempt}}, want: unknown},
		{name: "turn ended", before: start, after: []JournalRecord{output("assistant-one", "Bash"), {Kind: JournalSealed, Handovers: attempt}},
			want: takenReport{Reason: takenTurnIncomplete, Tools: []string{"Bash"}, ToolRecord: takenToolsNamed, TurnEnded: true, HistoryLost: true}},
		{name: "sealed by Claude Code's exit", before: start, after: []JournalRecord{output("assistant-one", "Bash"), {Kind: JournalSealed, Handovers: attempt, Cause: sealedByExit}},
			want: takenReport{Reason: takenTurnIncomplete, Tools: []string{"Bash"}, ToolRecord: takenToolsNamed, HistoryLost: true}},
		{name: "sealed after a stop targeted it", before: start, after: []JournalRecord{
			{Kind: JournalStopTarget, ID: "send", UUID: dispatchUUID, DispatchMessageID: "dispatch-send", Reason: "withdrawn by a stop of turn t"},
			output("assistant-one", "Bash"), {Kind: JournalSealed, Handovers: attempt}},
			want: takenReport{Reason: takenTurnIncomplete, Tools: []string{"Bash"}, ToolRecord: takenToolsNamed, HistoryLost: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, _ := earlierHandover(t, row.before, append([]JournalRecord{take}, row.after...), nil)
			r := restartRig(t, &journalFiles{}, nil, readAhead, seed, nil, "-p", "--resume", sessionID)
			r.logged("with its turn incomplete")
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, sendScript))
			got := inbox.answer()
			if got.ID != "send" || got.OK || got.Code != codeTranscriptUnread || got.Taken == nil || !reflect.DeepEqual(*got.Taken, row.want) {
				t.Fatalf("answer = %+v with the report %+v, want %s with the report %+v; the bridge logged:\n%s", got, got.Taken, codeTranscriptUnread, row.want, r.log)
			}
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("a frame whose take the journal holds was handed over %d times", n)
			}
		})
	}
}

// shownTurnSeed is the journal of the Send's turn that Claude Code showed on its stdout
// (observedSeed), with mark, the record of what its client was answered before the crash, a model
// response and the output record of its Bash call after the handover, and the turn's own result
// where ended.
func shownTurnSeed(t *testing.T, mark rawRecord, ended bool) []rawRecord {
	t.Helper()
	seed := observedSeed(t)
	head, take, observed, sealed := seed[:2], seed[2], seed[3:len(seed)-1], seed[len(seed)-1]
	lines := slices.Clone(head)
	if mark["kind"] == JournalUndecided {
		lines = append(lines, mark, take)
	} else {
		lines = append(lines, take, mark)
	}
	lines = append(lines, observed...)
	lines = append(lines,
		rawRecord{"kind": JournalResponse, "capture_id": "capture", "request": 1, "bytes": 2, "data": []byte("{}")},
		rawRecord{"kind": JournalOutput, "handovers": []JournalAttempt{{ID: "send", UUID: dispatchUUID}}, "message_id": "assistant-one",
			"tool_use_ids": []string{"assistant-one-0"}, "tool_names": []string{"Bash"}})
	if ended {
		lines = append(lines, sealed)
	}
	return lines
}

// The marks a client's line of the Send can leave: owed, where its take was answered
// take_unrecorded, and undecided, where its frame was answered undecided before its take.
var (
	owedMarkLine      = rawRecord{"kind": JournalOwed, "id": "send", "uuid": dispatchUUID, "message": "dispatch-send", "receipt_required": true}
	undecidedMarkLine = rawRecord{"kind": JournalUndecided, "id": "send", "uuid": dispatchUUID}
)

// forkedRestore is a restored transcript whose chain forks at repairParent, the row Claude Code
// showed before the Send's turn: a start cannot tell which row that turn continues, so it writes
// none of the turn's rows and its repair stays owed.
func forkedRestore() string {
	return claudeRow(repairParent, "") +
		neverShownRow("attachment", neverShownAttachment, repairParent, "2026-12-16T09:00:01.000Z") +
		neverShownRow("system", neverShownSystem, repairParent, "2026-12-16T09:00:02.000Z")
}

// A person's Send whose client holds its line for a receipts line (an owed or an undecided mark),
// whose take a restart keeps though the restored transcript holds no row of it, gets its
// transcript_unread line on a receipts connection, and no frame of it goes to Claude Code again:
// the start's repairs come before the restart's read, so no sync of that start can cover the row
// its settled line waits for. A turn a kill cut and a turn that reached its own result, whose rows
// the start owes to write back, both read as taken with their turn incomplete, with the tools their
// output records name; a take by a result naming it alone that a later row of Claude Code's
// descends from, whose row no source keeps and no repair owes, reads as a take whose row is not
// saved; and a take the restart makes from such a later row alone, with no take in the journal,
// carries no report, since a later row is no evidence the report names.
func TestARestartSendsTheTranscriptUnreadLineOfATakeWhoseRowItLacks(t *testing.T) {
	cut := takenReport{Reason: takenTurnIncomplete, Tools: []string{"Bash"}, ToolRecord: takenToolsNamed, HistoryLost: true}
	ended := cut
	ended.TurnEnded = true
	byResult := append(slices.Clone(observedSeed(t)[:2]),
		rawRecord{"kind": JournalTake, "id": "send", "uuid": dispatchUUID, "evidence": JournalEvidenceResult}, owedMarkLine,
		rawRecord{"kind": JournalResponse, "capture_id": "capture", "request": 1, "bytes": 2, "data": []byte("{}")})
	untaken := append(slices.Clone(observedSeed(t)[:2]), undecidedMarkLine)
	later := claudeRow(repairParent, "") + claudeRow(observedCall, dispatchUUID)
	incomplete := "the restart takes attempt " + dispatchUUID + ", with its turn incomplete"
	for _, row := range []struct {
		name     string
		seed     []rawRecord
		restored string
		repair   bool
		decided  string
		want     *takenReport
	}{
		{name: "a cut turn, an owed mark", seed: shownTurnSeed(t, owedMarkLine, false), restored: forkedRestore(), repair: true, decided: incomplete, want: &cut},
		{name: "a cut turn, an undecided mark", seed: shownTurnSeed(t, undecidedMarkLine, false), restored: forkedRestore(), repair: true, decided: incomplete, want: &cut},
		{name: "an ended turn, an owed mark", seed: shownTurnSeed(t, owedMarkLine, true), restored: forkedRestore(), repair: true, decided: incomplete, want: &ended},
		{name: "an ended turn, an undecided mark", seed: shownTurnSeed(t, undecidedMarkLine, true), restored: forkedRestore(), repair: true, decided: incomplete, want: &ended},
		{name: "a later row of a take by its result, an owed mark", seed: byResult, restored: later,
			decided: "the restart takes attempt " + dispatchUUID + ": the journal holds a take of it, and the restored transcript holds it or a turn it began",
			want:    &takenReport{Reason: takenRowUnsaved}},
		{name: "a later row and no take in the journal, an undecided mark", seed: untaken, restored: later,
			decided: "the restart takes attempt " + dispatchUUID + ": the restored transcript holds it or a turn it began"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := lostRig(t, nil, row.seed, func(config string) { writeRestored(t, restoredTranscript(config), row.restored) })
			r.logged(row.decided)
			if owed, done := r.journalOf(repairOwedKind), r.journalOf(repairDoneKind); (len(owed) == 1) != row.repair || len(owed) > 1 || len(done) != 0 {
				t.Fatalf("the journal holds owed repairs %+v and done ones %+v, want owed %t and none done; the bridge logged:\n%s", owed, done, row.repair, r.log)
			}
			got := r.receiptsReading("receipts").receiptsOf(codeTranscriptUnread, "send")["send"]
			if got.UUID != dispatchUUID || !reflect.DeepEqual(got.Taken, row.want) {
				t.Fatalf("transcript_unread line = %+v with the report %+v, want the report %+v; the bridge logged:\n%s", got, got.Taken, row.want, r.log)
			}
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("a frame the restart took was handed over %d times", n)
			}
		})
	}
}

// A later start whose repair writes back the turn of a take that a restart told its client
// transcript_unread, which that client acknowledged, settles it once: its settled line goes out
// once the row is synced, and no line tells the client of it again, nor does the later restart
// record the take unsynced, so its client posts no second report of the take.
func TestALaterStartsRepairSettlesATakeARestartToldUnsyncedOnce(t *testing.T) {
	r := lostRig(t, nil, shownTurnSeed(t, owedMarkLine, true), func(config string) { writeRestored(t, restoredTranscript(config), forkedRestore()) })
	r.logged("the restart takes attempt " + dispatchUUID + ", with its turn incomplete")
	if got := r.acknowledgedOnce(codeTranscriptUnread, "send"); got.Taken == nil || got.Taken.Reason != takenTurnIncomplete {
		t.Fatalf("the restart's transcript_unread line is %+v, want one with the report of a take with its turn incomplete", got)
	}
	second := r.restartedWith(func(config string) {
		writeRestored(t, restoredTranscript(config), claudeRow(repairParent, "")+
			neverShownRow("attachment", neverShownAttachment, repairParent, "2026-12-16T09:00:01.000Z"))
	})
	second.logged("the restart takes attempt " + dispatchUUID + ": the journal holds a take of it, and the restored transcript holds it or a turn it began")
	if done := second.journalOf(repairDoneKind); len(done) != 1 {
		t.Fatalf("the journal holds done repairs %+v, want the later start's one; the bridge logged:\n%s", done, second.log)
	}
	receipts := second.receiptsReading("receipts")
	for {
		if err := receipts.conn.SetReadDeadline(time.Now().Add(receiptWait)); err != nil {
			t.Fatal(err)
		}
		data, err := receipts.answers.ReadBytes('\n')
		if err != nil {
			t.Fatalf("no settled line of send within %v: %v; the bridge logged:\n%s", receiptWait, err, second.log)
		}
		var line receiptLine
		if err := json.Unmarshal(data, &line); err != nil {
			t.Fatalf("the receipts connection sent %q: %v", data, err)
		}
		if line.ID != "send" {
			continue
		}
		if line.Kind != JournalAckSettled {
			t.Fatalf("the later start sent %+v, want only the settled line of send; the bridge logged:\n%s", line, second.log)
		}
		break
	}
	receipts.writeLine(map[string]string{"kind": "ack", "id": "send", "uuid": dispatchUUID, "of": JournalAckSettled})
	second.logged("the settled line of Envoy delivery send is acknowledged")
	receipts.noAnswer()
	second.receiptsReading("after its ack").noAnswer()
	if strings.Contains(second.log.String(), "Envoy delivery send is taken, but") {
		t.Fatalf("the later restart recorded the take unsynced again; the bridge logged:\n%s", second.log)
	}
}
