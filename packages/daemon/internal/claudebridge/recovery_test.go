package claudebridge

import (
	"bytes"
	"fmt"
	"io/fs"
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
