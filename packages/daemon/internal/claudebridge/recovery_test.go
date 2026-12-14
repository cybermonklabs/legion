package claudebridge

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// earlierHandover is the journal of an earlier bridge of the session that handed the marked Send
// over and was killed before anything decided it: its records around the handover's, in order.
func earlierHandover(t *testing.T, before, after []JournalRecord, change func(*JournalRecord)) ([]JournalRecord, []byte) {
	t.Helper()
	line, err := userLine(sendScript, nil, dispatchUUID)
	if err != nil {
		t.Fatal(err)
	}
	handover := JournalRecord{Kind: JournalHandover, ID: "send", UUID: dispatchUUID, Message: "dispatch-send",
		Line: line, ReceiptRequired: true, CaptureID: "capture"}
	if change != nil {
		change(&handover)
	}
	seed := append(append(append([]JournalRecord(nil), before...), handover), after...)
	return seed, line
}

// C1 and B3: a restart hands a frame an earlier bridge left undecided over once more only on the
// journal's positive witness that no model response reached Claude Code after the handover: a
// capture_start of the capture the handover names, before it, and no response, output or
// failed_write record after it. Without that witness the frame is undecided and owned, never
// handed over again: the absence of a record proves nothing.
func TestARestartReplaysAFrameOnlyOnTheCapturesWitness(t *testing.T) {
	start := JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture"}
	attempt := []JournalAttempt{{ID: "send", UUID: dispatchUUID}}
	for _, row := range []struct {
		name          string
		before, after []JournalRecord
		replay        bool
		legacy        bool
	}{
		{name: "capture started before it and no response after", before: []JournalRecord{start}, replay: true},
		{name: "released legacy line", before: []JournalRecord{start}, replay: true, legacy: true},
		{name: "no capture start", replay: false},
		{name: "another capture's start", before: []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "another"}}},
		{name: "the capture started after it", after: []JournalRecord{start}},
		{name: "a response after it", before: []JournalRecord{start},
			after: []JournalRecord{{Kind: JournalResponse, CaptureID: "capture", Request: 1, Bytes: 2, Data: []byte("{}")}}},
		{name: "output after it", before: []JournalRecord{start},
			after: []JournalRecord{{Kind: JournalOutput, Handovers: attempt, MessageID: "assistant-one"}}},
		{name: "a failed write after it", before: []JournalRecord{start},
			after: []JournalRecord{{Kind: JournalFailedWrite, Handovers: attempt}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			id := "send"
			seed, line := earlierHandover(t, row.before, row.after, func(h *JournalRecord) {
				if row.legacy {
					id, h.ID, h.Message, h.ReceiptRequired = dispatchUUID, dispatchUUID, dispatchUUID, false
				}
			})
			r := journalRig(t, &journalFiles{}, nil, readAhead, seed, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			if row.legacy {
				inbox.writeLine(map[string]any{"id": id, "message": dispatchUUID, "content": "a redelivery's changed rendering"})
			} else {
				inbox.writeLine(marked(id, dispatchUUID, sendScript))
			}
			if row.replay {
				r.stepEnds()
				if got := inbox.answer(); got != (InboxAnswer{ID: id, OK: true}) {
					t.Fatalf("the replayed Send's resubmission got %+v, want taken", got)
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
		})
	}
}

// C2 and C4: a restored transcript that holds the frame decides it taken, never handed over
// again, even where the capture's witness alone would replay it: its own row, or a later row of
// a fold that lists it in mergedSendUuids (the promptId probe, 2.1.310 and 2.1.311: a fold's row
// is the last frame's uuid, the earlier frames in mergedSendUuids). Native --resume deduplicates
// such a frame before UserPromptSubmit, so a replay would rerun nothing and prove nothing. The
// same holds after a Stop left it undecided. A read of the transcript that fails keeps the
// delivery owed (B3).
func TestARestartDecidesFromTheRestoredTranscript(t *testing.T) {
	start := []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture"}}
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
			if got := inbox.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
				t.Fatalf("answer = %+v, want taken", got)
			}
			r.quiet()
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("a frame the transcript holds was handed over %d times", n)
			}
			if record := r.journalHolds(JournalDecided, dispatchUUID); record == nil || record.Outcome != JournalOutcomeTaken {
				t.Fatalf("no taken decision recorded: %+v", record)
			}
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

// B and C: a take the journal holds durably decides its attempt taken, whatever else a restart
// reads: the capture's witness never replays it, its absence never leaves it undecided, and a
// failed read of the transcript never leaves it owed.
func TestARestartTakesAnAttemptWhoseTakeTheJournalHolds(t *testing.T) {
	start := []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture"}}
	take := []JournalRecord{{Kind: JournalTake, ID: "send", UUID: dispatchUUID, Evidence: JournalEvidenceEcho}}
	unreadable := func(config string) {
		if err := os.MkdirAll(filepath.Join(config, "projects", "unreadable", sessionID+".jsonl"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		name    string
		before  []JournalRecord
		prepare func(config string)
	}{
		{name: "the capture's witness", before: start},
		{name: "no witness"},
		{name: "a failed read", before: start, prepare: unreadable},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, _ := earlierHandover(t, row.before, take, nil)
			r := restartRig(t, &journalFiles{}, nil, readAhead, seed, row.prepare, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, sendScript))
			if got := inbox.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
				t.Fatalf("answer = %+v, want taken; the bridge logged:\n%s", got, r.log)
			}
			r.quiet()
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("a frame whose take the journal holds was handed over %d times", n)
			}
			for _, kind := range []JournalKind{JournalUndecided, JournalOwed} {
				if record := r.journalHolds(kind, dispatchUUID); record != nil {
					t.Fatalf("the restart recorded %s for a taken attempt: %+v", kind, record)
				}
			}
		})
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

// C2 and B: the restart's take and decided record are one durable decision of the attempt.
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
	if got := inbox.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
		t.Fatalf("the recovered Send was answered %+v, want taken once durable", got)
	}
	if record := r.journalHolds(JournalDecided, dispatchUUID); record == nil || record.Outcome != JournalOutcomeTaken {
		t.Fatalf("the recovered Send has no durable taken decision: %+v", record)
	}
	if r.journalHolds(JournalTake, dispatchUUID) == nil {
		t.Fatal("the recovered Send has no take record")
	}
	receipts.receipt(JournalAckSettled, "send", dispatchUUID, 0)
	receipts.noAnswer()
	files.mu.Lock()
	files.hold = false
	files.mu.Unlock()
	receipts.writeLine(map[string]any{"kind": "ack", "id": "send", "uuid": dispatchUUID, "of": JournalAckSettled})
	r.logged("the settled line of Envoy delivery send is acknowledged")
	reconnected := r.receiptClient("acked recovery")
	reconnected.noAnswer()
	if n := r.writes(dispatchUUID); n != 0 {
		t.Fatalf("the transcript-held frame was handed over %d times", n)
	}
}

// Only /proc's positive answer ends the wait for an earlier Claude Code: no process with its pid,
// or one of another identity. A read of /proc that fails otherwise, or a stat this bridge cannot
// read, says nothing, and so does a handover with no recorded start of a pid that runs.
func TestAProcessIsGoneOnlyOnProcsPositiveAnswer(t *testing.T) {
	const pid = 4242
	const boot = "11111111-2222-4333-8444-555555555555"
	stat := []byte("4242 (claude (code)) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 777 19 20\n")
	denied := &fs.PathError{Op: "open", Path: "/proc", Err: fs.ErrPermission}
	missing := &fs.PathError{Op: "open", Path: "/proc", Err: fs.ErrNotExist}
	for _, row := range []struct {
		name    string
		bootErr error
		stat    []byte
		statErr error
		start   string
		lives   bool
		unknown bool
	}{
		{name: "the same process", stat: stat, start: boot + ":777", lives: true},
		{name: "no such process", statErr: missing, start: boot + ":777"},
		{name: "a reused pid", stat: stat, start: boot + ":776"},
		{name: "another boot", stat: stat, start: "00000000-0000-4000-8000-000000000000:777"},
		{name: "boot id denied", bootErr: denied, stat: stat, start: boot + ":777", unknown: true},
		{name: "boot id missing", bootErr: missing, stat: stat, start: boot + ":777", unknown: true},
		{name: "stat denied", statErr: denied, start: boot + ":777", unknown: true},
		{name: "malformed stat", stat: []byte("4242 (claude) S 1 2\n"), start: boot + ":777", unknown: true},
		{name: "no recorded start", stat: stat, unknown: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg := Config{readProc: func(path string) ([]byte, error) {
				switch path {
				case "/proc/sys/kernel/random/boot_id":
					return []byte(boot + "\n"), row.bootErr
				case "/proc/4242/stat":
					return row.stat, row.statErr
				}
				t.Fatalf("read %s", path)
				return nil, nil
			}}
			lives, err := cfg.processLives(pid, row.start)
			if (err != nil) != row.unknown || lives != row.lives {
				t.Fatalf("processLives = %v, %v; want lives %v, unknown %v", lives, err, row.lives, row.unknown)
			}
		})
	}
}

// A restart whose read of the earlier Claude Code's identity fails waits, as for a live one, and
// decides once /proc shows the process gone.
func TestARestartWaitsWhileTheEarlierProcessIsUnknown(t *testing.T) {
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
	seed, _ := earlierHandover(t, nil, nil, func(h *JournalRecord) {
		h.ClaudePID, h.ClaudeStart = pid, "boot:1"
	})
	clock := &stopClock{}
	files := &journalFiles{}
	r := startRigWith(t, readAhead, clock, func(cfg *Config) {
		cfg.journalFile, cfg.readProc = files.open, readProc
		seedJournal(t, *cfg, seed)
	}, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, sendScript))
	r.logged("still runs is unknown")
	inbox.noAnswer()
	gone.Store(true)
	clock.raise(rereadDelay)
	inbox.undecidedAnswer("send")
	if n := r.writes(dispatchUUID); n != 0 {
		t.Fatalf("the restart handed the frame over %d times", n)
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
// attempt by its own id and never handed to Claude Code: pending while the frame waits for evidence
// or is undecided, and taken once the attempt is taken.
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
				second.noAnswer()
				r.release("late")
			}
			if got := second.answer(); got != (InboxAnswer{ID: releasedCardEvent, OK: true}) {
				t.Fatalf("the card got %+v, want taken by its own id once its Send is taken", got)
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
func TestACardThatNamesAHeldSendOutsideItsHeaderIsHandedOverAsBefore(t *testing.T) {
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
		{Kind: JournalHandover, ID: "first", UUID: exactUUID, Message: releasedCardMessage},
		{Kind: JournalTake, ID: "first", UUID: exactUUID},
		{Kind: JournalHandover, ID: "second", UUID: exactRetryUUID, Message: releasedCardMessage},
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
