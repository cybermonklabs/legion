package claudebridge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
)

// The rows of decision 17's clean-end marker. A launch of Claude Code records where the
// transcript ended before it started, and, once it has exited and its output is read, where the
// transcript ended then. The first-start rule takes a card or a Send by its words only on a row
// written after such a clean end and before the next launch: a row of a run that kept no journal.
// These rows name only what the bridge did before the marker too, so each runs at the control.

// heldSendScript is the person's Send S of the roll-forward rows: Claude Code queues and starts it
// and then waits at the gate go, so it writes no row of S and its capture records no model answer.
// A launch that ends there leaves S owed, with the capture's witness that no model answered it.
const heldSendScript = "script queued,started,gate:go,echo,assistant,completed,result:self:1"

// appendRows appends rows to r's transcript, as text typed into its pane, or a run that kept no
// journal, writes them.
func appendRows(r *rig, rows string) {
	r.t.Helper()
	file, err := os.OpenFile(rigTranscript(r), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := file.WriteString(rows); err != nil {
		r.t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		r.t.Fatal(err)
	}
}

// rolledForward ends r, cleanly or as a crash does, and runs the next bridge of the session on the
// journal r left and on r's transcript followed by rows, the rows a run that kept no journal wrote
// in between; held, where set, is that bridge's reader of Dispatch. A crash leaves the journal as
// it was before r was told to stop: it holds no record of r's end.
func rolledForward(r *rig, clean bool, rows string, held HeldReporter) *rig {
	r.t.Helper()
	path := claudelaunch.JournalPath(filepath.Dir(r.record), sessionID)
	journal, err := os.ReadFile(path)
	if err != nil {
		r.t.Fatal(err)
	}
	r.end()
	if clean {
		if journal, err = os.ReadFile(path); err != nil {
			r.t.Fatal(err)
		}
	}
	transcript, err := os.ReadFile(rigTranscript(r))
	if err != nil {
		r.t.Fatal(err)
	}
	files := &journalFiles{}
	next := startRigWith(r.t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile = files.open
		if held != nil {
			cfg.Held = held
		}
		withJournal(r.t, journal, string(transcript)+rows)(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"))
	}, "-p", "--resume", sessionID)
	r.t.Cleanup(func() { freeHeldSyncs(files) })
	return next
}

// A rollback and a roll forward after a clean end, as an upgrade round stops a bridge. The head
// bridge handed the person's Send S over, S waited in Claude Code's queue, and text was typed into
// its pane after its last record; then it was stopped. Main's bridge, keeping no journal, ran S
// under a row id of its own and took a kept plugin's Send S1 under another. At the roll forward
// those two rows, past the clean end, are the first-start rule's: S, owed with the capture's
// witness, is taken on main's row and not replayed, and S1's kept card is taken on S1's row. The
// typed row is the head's own, before its end, so a later Send of its words is handed over once.
// A rule that takes every unnamed row written after the journal's newest record takes that Send.
func TestARollForwardAfterACleanEndTakesOnlyTheRowsPastItByTheirWords(t *testing.T) {
	const typedWords = "Upgrade row case G: text typed into the head bridge's pane."
	const typed, ran = "8a9b0c1d-2e3f-4a5b-8c6d-7e8f9a0b1c2d", "9b0c1d2e-3f4a-4b5c-9d6e-7f8a9b0c1d2e"
	head := relaunchedRig(t, nil, "", nil)
	inbox := head.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, heldSendScript))
	head.waitFor("Claude Code to read S", func() bool { return head.writes(dispatchUUID) == 1 })
	at := time.Now()
	appendRows(head, mintedRow(t, typed, "", at, textBlock(typedWords)))
	held := &fakeHeld{withdrawal: dispatchBody(keptCardWords)}
	r := rolledForward(head, true, mintedRow(t, ran, "", time.Now().Add(time.Second), textBlock(heldSendScript))+keptRow, held)
	again := r.dialInbox()
	again.writeLine(marked("send", dispatchUUID, heldSendScript))
	r.takenOnceSynced(again, "send")
	if take := r.journalHolds(JournalTake, dispatchUUID); take == nil || take.Row != ran {
		t.Fatalf("the journal's take of S is %+v, want one resting on main's row %s; the bridge logged:\n%s", take, ran, r.log)
	}
	cards := r.dialInbox()
	cards.writeLine(releasedCardLine(keptCardID, keptCardContent))
	cards.deliveryAnswer(keptCardID, "", "")
	if take := r.journalHolds(JournalTake, heldTag(keptCardMessage)); take == nil || take.Row != keptRowUUID {
		t.Fatalf("the journal's take of S1 is %+v, want one resting on its row %s; the bridge logged:\n%s", take, keptRowUUID, r.log)
	}
	handedOverOnce(t, r, upgradeSend(t, countX1Message, typedWords, at.Add(-time.Second)))
	if recorded := r.recorded(); r.writes(dispatchUUID) != 0 || strings.Contains(recorded, "URFS1-b58e48d43f") {
		t.Fatalf("Claude Code read S or S1 again:\n%s", recorded)
	}
}

// The same rollback and roll forward after an unclean end: the head bridge's launch ended with no
// end record, as a crash, a kill or a lost pod leaves it. Main's rows cannot be told from rows the
// head's own Claude Code wrote, so no row is the first-start rule's: S is replayed once and S1's
// kept card goes to Claude Code as a card. The duplicate is the residual of an unclean end. A rule
// that takes every unnamed row written after the journal's newest record takes S on main's row.
func TestARollForwardAfterAnUncleanEndTakesNoRowByItsWords(t *testing.T) {
	const ran = "0c1d2e3f-4a5b-4c6d-8e7f-8a9b0c1d2e3f"
	head := relaunchedRig(t, nil, "", nil)
	inbox := head.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, heldSendScript))
	head.waitFor("Claude Code to read S", func() bool { return head.writes(dispatchUUID) == 1 })
	held := &fakeHeld{withdrawal: dispatchBody(keptCardWords)}
	r := rolledForward(head, false, mintedRow(t, ran, "", time.Now().Add(time.Second), textBlock(heldSendScript))+keptRow, held)
	again := r.dialInbox()
	again.writeLine(marked("send", dispatchUUID, heldSendScript))
	r.logged("the restart hands attempt " + dispatchUUID + " over once more")
	r.release("go")
	r.takenOnceSynced(again, "send")
	r.stepEnds()
	cards := r.dialInbox()
	cards.writeLine(releasedCardLine(keptCardID, keptCardContent))
	r.stepEnds()
	cards.deliveryAnswer(keptCardID, "", "")
	r.quiet()
	if n, card := r.writes(dispatchUUID), r.writes(heldTag(keptCardID)); n != 1 || card != 1 {
		t.Fatalf("Claude Code read S %d times and S1's card %d times, want each once:\n%s\nthe bridge logged:\n%s", n, card, r.recorded(), r.log)
	}
}

// An ordinary restart of a journal-keeping bridge: after its last record, text was typed into its
// pane, and then the bridge crashed, or was stopped cleanly. The typed row is its own Claude Code's,
// whichever way it ended, never a row of a run that kept no journal, so a later Send of its words,
// of an attempt the journal does not know, is handed over once. A rule that takes every unnamed row
// written after the journal's newest record takes that Send on the typed row.
func TestAnOrdinaryRestartTakesNoRowByItsWords(t *testing.T) {
	const words = "Upgrade row case O: text typed into the pane before the restart."
	const typed = "1d2e3f4a-5b6c-4d7e-8f9a-0b1c2d3e4f5a"
	for _, clean := range []bool{false, true} {
		t.Run(map[bool]string{false: "a crash", true: "a clean stop"}[clean], func(t *testing.T) {
			r := relaunchedRig(t, nil, "", nil)
			inbox := r.dialInbox()
			inbox.writeLine(upgradeSend(t, countX2Message, "say the first Send ran", time.Time{}))
			r.takenOnceSynced(inbox, countX2Message)
			r.stepEnds()
			r.quiet()
			at := time.Now()
			appendRows(r, mintedRow(t, typed, "", at, textBlock(words)))
			handedOverOnce(t, rolledForward(r, clean, "", nil), upgradeSend(t, countX1Message, words, at.Add(-time.Second)))
		})
	}
}

// A journal that holds records but no start record, as a build of the journal before the marker
// wrote one, cannot tell which of the transcript's rows a run that kept no journal wrote, so it
// gives the first-start rule no new row: a Send of a restored row's words is handed over once.
// The rows its restored_rows records hold stay the rule's while Envoy's stream can bring a frame
// of theirs. A rule that takes every row where the journal holds no record but a capture's start
// takes the first Send.
func TestAJournalFromBeforeTheMarkerGivesTheFirstStartRuleNoNewRow(t *testing.T) {
	const words = "Upgrade row case P: a row of a journal before the marker."
	const minted = "2e3f4a5b-6c7d-4e8f-9a0b-1c2d3e4f5a6b"
	issued := time.Now()
	row := mintedRow(t, minted, "", issued.Add(time.Second), textBlock(words))
	start := JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}
	t.Run("a capture's start alone", func(t *testing.T) {
		handedOverOnce(t, relaunchedRig(t, []JournalRecord{start}, row, nil), upgradeSend(t, countX1Message, words, issued))
	})
	t.Run("a restored_rows record of the row", func(t *testing.T) {
		r := relaunchedRig(t, []JournalRecord{start, {Kind: JournalRestoredRows, Rows: []string{minted}}}, row, nil)
		inbox := r.dialInbox()
		inbox.writeLine(upgradeSend(t, countX1Message, words, issued))
		r.takenOnceSynced(inbox, countX1Message)
		if take := r.journalHolds(JournalTake, guardedUUID(t, countX1Message)); take == nil || take.Row != minted {
			t.Fatalf("the journal's take of the Send is %+v, want one resting on row %s", take, minted)
		}
	})
}

// guardedUUID is the row id of attempt 1 of message's person's Send (upgradeSend).
func guardedUUID(t *testing.T, message string) string {
	t.Helper()
	line, _ := guardedSend(t, message, message, 1, "")
	return line["uuid"].(string)
}

// promptRow is the row of a prompt of the daemon's: its UUID carries the bridge's tag, "legion"
// in ASCII in its first six bytes, in a version 4 UUID.
const promptRow = "6c656769-6f6e-4abc-8def-0123456789ab"

// A journal that holds no record at all, as after an upgrade from a bridge that kept none, gives
// the first-start rule every row of the restored transcript, but a row of a prompt of the
// daemon's, which the bridge gives a UUID of its own tag: a Send of a journal-less row's words is
// taken on it, and a Send of the prompt's words is handed over once. The bridge gives each prompt
// of the daemon's such a UUID. A rule that does not tell the bridge's prompts by their UUID takes
// the second Send on the prompt's row.
func TestAnEmptyJournalGivesTheFirstStartRuleEveryRowButTheDaemonsPrompts(t *testing.T) {
	const words, prompted = "Upgrade row case E: a row of a bridge that kept no journal.", "Upgrade row case E: the daemon's task."
	const minted = "3f4a5b6c-7d8e-4f9a-8b1c-2d3e4f5a6b7c"
	issued := time.Now()
	rows := mintedRow(t, minted, "", issued.Add(time.Second), textBlock(words)) + mintedRow(t, promptRow, "", issued.Add(time.Second), textBlock(prompted))
	r := relaunchedRig(t, nil, rows, nil)
	inbox := r.dialInbox()
	inbox.writeLine(upgradeSend(t, countX1Message, words, issued))
	r.takenOnceSynced(inbox, countX1Message)
	if take := r.journalHolds(JournalTake, guardedUUID(t, countX1Message)); take == nil || take.Row != minted {
		t.Fatalf("the journal's take of the Send is %+v, want one resting on row %s; the bridge logged:\n%s", take, minted, r.log)
	}
	handedOverOnce(t, r, upgradeSend(t, countX2Message, prompted, issued))
	r.prompt("task", "say the daemons task")
	var prompt string
	r.waitFor("the prompt's line to Claude Code", func() bool {
		for _, line := range strings.Split(r.recorded(), "\n") {
			if strings.HasPrefix(line, "in ") && strings.Contains(line, `"text":"say the daemons task"`) {
				prompt = line
				return true
			}
		}
		return false
	})
	if !strings.Contains(prompt, `"uuid":"6c656769-6f6e-4`) {
		t.Fatalf("the daemon's prompt went to Claude Code under a UUID without the bridge's tag:\n%s", prompt)
	}
}

// lateStore is a journal store whose first load fails, as a store the launcher cannot reach while
// the bridge starts does, and whose later loads wait until the test opens it.
type lateStore struct {
	journalStore
	loads atomic.Int32
	open  chan struct{}
}

func (s *lateStore) Load(ctx context.Context) ([]byte, error) {
	if s.loads.Add(1) == 1 {
		return nil, errors.New("the store cannot be reached")
	}
	select {
	case <-s.open:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return s.journalStore.Load(ctx)
}

// The journal cannot be opened as the bridge starts, the first after a bridge that kept no journal,
// so Claude Code starts with no start record durable, and text typed into its pane makes a row of
// its own. The journal then opens, and its start record names where the transcript ended before
// Claude Code started, not where it ends at that open. The bridge then crashes before any read
// decided its gap. The next start decides that gap again: the row before the launch, a journal-less
// run's, takes a Send of its words, and the typed row, after the launch, is no row of the rule's,
// so a Send of its words is handed over once. A start record that names the transcript's ends at
// the open counts the typed row a journal-less run's, and takes that Send on it.
func TestALateStartRecordNamesWhereTheTranscriptEndedBeforeClaudeCodeStarted(t *testing.T) {
	const words, typedWords = "Upgrade row case L: a row before the launch.", "Upgrade row case L: text typed before the journal opened."
	const before, typed = "4a5b6c7d-8e9f-4a0b-9c2d-3e4f5a6b7c8d", "5b6c7d8e-9f0a-4b1c-8d3e-4f5a6b7c8d9e"
	issued := time.Now()
	sink := &lateStore{open: make(chan struct{})}
	openStore := sync.OnceFunc(func() { close(sink.open) })
	t.Cleanup(openStore)
	files := &journalFiles{}
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile, cfg.JournalSink = files.open, sink
		writeRestored(t, filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl"),
			mintedRow(t, before, "", issued.Add(time.Second), textBlock(words)))
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	r.logged("the journal cannot be opened")
	at := time.Now()
	appendRows(r, mintedRow(t, typed, "", at, textBlock(typedWords)))
	openStore()
	journal := claudelaunch.JournalPath(filepath.Dir(r.record), sessionID)
	r.waitFor("the journal to open", func() bool {
		_, err := os.Stat(journal)
		return err == nil
	})
	again := rolledForward(r, false, "", nil)
	handedOverOnce(t, again, upgradeSend(t, countX1Message, typedWords, at.Add(-time.Second)))
	inbox := again.dialInbox()
	inbox.writeLine(upgradeSend(t, countX2Message, words, issued))
	again.takenOnceSynced(inbox, countX2Message)
	if take := again.journalHolds(JournalTake, guardedUUID(t, countX2Message)); take == nil || take.Row != before {
		t.Fatalf("the journal's take of the Send is %+v, want one resting on row %s; the bridge logged:\n%s", take, before, again.log)
	}
}
