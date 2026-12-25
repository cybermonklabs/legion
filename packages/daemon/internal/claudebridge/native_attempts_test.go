package claudebridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	exactUUID       = "33333333-3333-4333-8333-333333333332"
	exactRetryUUID  = "33333333-3333-4333-8333-333333333331"
	lastAttemptUUID = "33333333-3333-4333-8333-33334ccccccc"
)

func (c *inboxClient) attemptLine(id, uuid, legacy, content string) {
	c.t.Helper()
	line := map[string]string{"id": id, "uuid": uuid, "message": "dispatch-person", "content": content}
	if legacy != "" {
		line["legacy_uuid"] = legacy
	}
	c.writeLine(line)
}

func (a stopWireAnswer) refuses(id, code string) bool {
	return a.ID == id && !a.OK && a.Code == code && a.Error != "" && a.Outcome == "" && a.Withdrawn == nil
}

func (c *inboxClient) refusedAs(id, code string) {
	c.t.Helper()
	var got stopWireAnswer
	c.readLine(&got)
	if !got.refuses(id, code) {
		c.t.Fatalf("delivery answer %+v, want %s refused with code %q and a reason", got, id, code)
	}
}

func (c *inboxClient) refusedWithin(id, code string) {
	c.t.Helper()
	got, answered := c.answerWithin(dueWait)
	if !answered || !got.refuses(id, code) {
		c.t.Fatalf("delivery answer %+v (answered %t), want %s refused with code %q and a reason", got, answered, id, code)
	}
}

func (r *rig) cannotTellByWords(line map[string]any, row string) {
	r.t.Helper()
	inbox := r.dialInbox()
	inbox.writeLine(line)
	inbox.refusedAs(line["id"].(string), codeTranscriptUnread)
	uuid := line["uuid"].(string)
	if refusal := r.journalHolds(JournalWordsMatched, uuid); refusal == nil || refusal.Row == "" || row != "" && refusal.Row != row {
		r.t.Fatalf("the journal's refusal of %s is %+v, want one naming row %q; the bridge logged:\n%s", line["id"], refusal, row, r.log)
	}
	if take := r.journalHolds(JournalTake, uuid); take != nil {
		r.t.Fatalf("the journal holds a take of %s: %+v", line["id"], take)
	}
}

func (r *rig) transcriptHolds(rows string) {
	r.t.Helper()
	path := filepath.Join(filepath.Dir(r.record), "projects", "project", sessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(rows), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) messageWrites(legacy, exact int) string {
	r.t.Helper()
	recorded := r.recorded()
	if l, e := writesIn(recorded, dispatchUUID), writesIn(recorded, exactUUID); l != legacy || e != exact {
		r.t.Fatalf("the bridge wrote the legacy line %d times and the exact line %d times, want %d and %d:\n%s", l, e, legacy, exact, recorded)
	}
	return recorded
}

func TestTheBridgeTellsClaudeCodeItGuardsAnExactLinesLegacyUUID(t *testing.T) {
	for _, inherited := range []string{"", "/different/inbox.sock"} {
		t.Run("inherited="+inherited, func(t *testing.T) {
			r := newRigWithEnv(t, []string{"LEGION_CLAUDE_INBOX_ATTEMPT_ROWS=" + inherited}, "--resume", sessionID)
			r.sawInput(`"subtype":"initialize"`)
			path := inboxPathOf(t, r)
			if !strings.Contains(r.recorded(), "\ninbox-attempt-rows "+path+"\n") {
				t.Fatalf("Claude Code did not get the inbox path as the sign of the legacy UUID guard:\n%s", r.recorded())
			}
		})
	}
}

func TestALineWhoseLegacyUUIDHasNoOtherUUIDBesideItIsRefused(t *testing.T) {
	for _, row := range []struct {
		name string
		line map[string]string
	}{
		{name: "no uuid", line: map[string]string{"id": "line", "legacy_uuid": dispatchUUID, "content": "say the message"}},
		{name: "the same uuid", line: map[string]string{"id": "line", "uuid": dispatchUUID, "legacy_uuid": dispatchUUID, "content": "say the message"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(row.line)
			inbox.deliveryAnswer("line", "an inbox delivery's legacy_uuid needs a uuid of the line's own that differs from it", "")
			r.quiet()
			if strings.Contains(r.recorded(), "say the message") {
				t.Fatalf("Claude Code was given a line the inbox refused:\n%s", r.recorded())
			}
		})
	}
}

func TestAnExactLineIsNotWrittenBesideAnOlderClientsQueuedLine(t *testing.T) {
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", "wait r1")
	r.expect("agent_start", nil)
	old := r.dialInbox()
	old.attemptLine("old", dispatchUUID, "", "say the message")
	r.logged("Envoy delivery old waits for the next step")
	r.logged("bytes of the native transcript in")
	if err := old.conn.Close(); err != nil {
		t.Fatal(err)
	}
	exact := r.dialInbox()
	exact.attemptLine("exact", exactUUID, dispatchUUID, "say the message")
	r.logged("Envoy delivery exact ")
	r.release("r1")
	exact.refusedAs("exact", "legacy_unknown")
	r.endPrompt("p1", false)
	r.quiet()
	r.messageWrites(1, 0)
}

func TestAnExactLineIsNotWrittenAfterTheBridgeWroteItsLegacyUUID(t *testing.T) {
	const words = "say the message once"
	for _, row := range []struct {
		name string
		id   string
		line map[string]any
	}{
		{name: "an unmarked person's Send", id: "exact", line: map[string]any{"id": "exact", "uuid": exactUUID, "legacy_uuid": dispatchUUID, "message": "dispatch-person", "content": words}},
		{name: "a marked person's Send", id: "exact", line: map[string]any{"id": "exact", "uuid": exactUUID, "legacy_uuid": dispatchUUID, "message": "dispatch-person", "content": words, "take_receipts": true}},
		{name: "a card", id: releasedCardEvent, line: map[string]any{"id": releasedCardEvent, "uuid": exactUUID, "legacy_uuid": dispatchUUID,
			"content": releasedCard(releasedCardEvent, dispatchUUID, words), "take_receipts": true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			r := newRigOn(t, clock, "-p", "--resume", sessionID)
			held := r.holdTranscriptIn("held")
			old := r.dialInbox()
			old.attemptLine("old", dispatchUUID, "", "script queued,started,init,result:self:0:pc,cancelled")
			finishTranscript(t, r.transcriptRead(held), "")
			r.expect("agent_start", nil)
			r.expect("message_end", nil)
			r.expect("agent_end", nil)
			if answer := old.answer(); answer != droppedAtPrompt("old") {
				t.Fatalf("the line Claude Code refused before checking its prompt was answered %+v, want %+v", answer, droppedAtPrompt("old"))
			}
			exact := r.dialInbox()
			exact.writeLine(row.line)
			exact.refusedAs(row.id, "legacy_unknown")
			r.quiet()
			if recorded := r.messageWrites(1, 0); strings.Contains(recorded, words) {
				t.Fatalf("Claude Code read the exact line's words:\n%s", recorded)
			}
		})
	}
}

func TestAnOlderClientsLineAfterAnExactLineIsSuperseded(t *testing.T) {
	t.Run("the exact line waits in the queue", func(t *testing.T) {
		r := newRig(t, "-p", "--resume", sessionID)
		r.prompt("p1", "wait r1")
		r.expect("agent_start", nil)
		exact := r.dialInbox()
		exact.attemptLine("exact", exactUUID, dispatchUUID, "say the message")
		r.logged("Envoy delivery exact waits for the next step")
		r.logged("bytes of the native transcript in")
		old := r.dialInbox()
		old.attemptLine("old", dispatchUUID, "", "say the message")
		r.logged("Envoy delivery old ")
		r.release("r1")
		old.refusedAs("old", "superseded")
		exact.deliveryAnswer("exact", "", "")
		r.endPrompt("p1", false)
		exact.attemptLine("retry", exactRetryUUID, dispatchUUID, "say the message again")
		r.expect("agent_start", nil)
		exact.deliveryAnswer("retry", "", "")
		r.expect("agent_end", nil)
		r.quiet()
		recorded := r.messageWrites(0, 1)
		if n := writesIn(recorded, exactRetryUUID); n != 1 {
			t.Fatalf("the bridge wrote the second attempt's exact line %d times, want once:\n%s", n, recorded)
		}
	})
	t.Run("Claude Code took the exact line", func(t *testing.T) {
		r := newRig(t, "-p", "--resume", sessionID)
		exact := r.dialInbox()
		exact.attemptLine("exact", exactUUID, dispatchUUID, "say the message")
		r.expect("agent_start", nil)
		exact.deliveryAnswer("exact", "", "")
		r.expect("agent_end", nil)
		old := r.dialInbox()
		old.attemptLine("old", dispatchUUID, "", "say the message")
		old.refusedAs("old", "superseded")
		r.quiet()
		r.messageWrites(0, 1)
	})
}

func TestTheTranscriptsRowsDecideBetweenAnExactLineAndAnOlderClientsLine(t *testing.T) {
	t.Run("a row of the legacy UUID", func(t *testing.T) {
		r := newRig(t, "-p", "--resume", sessionID)
		r.transcriptHolds(nativeRow(dispatchUUID))
		exact := r.dialInbox()
		exact.attemptLine("exact", exactUUID, dispatchUUID, "say the message")
		exact.deliveryAnswer("exact", "", "")
		old := r.dialInbox()
		old.attemptLine("old", dispatchUUID, "", "say the message")
		old.deliveryAnswer("old", "", "")
		r.quiet()
		r.messageWrites(0, 0)
	})
	t.Run("a row of the exact UUID, then the older client's line", func(t *testing.T) {
		r := newRig(t, "-p", "--resume", sessionID)
		r.transcriptHolds(nativeRow(exactUUID))
		exact := r.dialInbox()
		exact.attemptLine("exact", exactUUID, dispatchUUID, "say the message")
		exact.deliveryAnswer("exact", "", "")
		old := r.dialInbox()
		old.attemptLine("old", dispatchUUID, "", "say the message")
		old.refusedAs("old", "superseded")
		r.quiet()
		r.messageWrites(0, 0)
	})
	t.Run("a row of the exact UUID, with the older client's line queued unsent", func(t *testing.T) {
		r := newRig(t, "-p", "--resume", sessionID)
		r.transcriptHolds(nativeRow(exactUUID))
		r.prompt("p1", "wait r1")
		r.expect("agent_start", nil)
		old := r.dialInbox()
		old.attemptLine("old", dispatchUUID, "", "say the message")
		r.logged("Envoy delivery old waits for the next step")
		r.logged("bytes of the native transcript in")
		exact := r.dialInbox()
		exact.attemptLine("exact", exactUUID, dispatchUUID, "say the message")
		exact.deliveryAnswer("exact", "", "")
		r.release("r1")
		old.refusedAs("old", "superseded")
		r.endPrompt("p1", false)
		r.quiet()
		r.messageWrites(0, 0)
	})
}

func TestBeforeTheFirstReadNoOrderWritesAnExactLineBesideAnOlderClientsLine(t *testing.T) {
	t.Run("the older client's line first", func(t *testing.T) {
		r := newRig(t, "-p", "--resume", sessionID)
		held := r.holdTranscriptIn("held")
		old := r.dialInbox()
		old.attemptLine("old", dispatchUUID, "", "say the message")
		reading := r.transcriptRead(held)
		r.logged("Envoy delivery old waits")
		exact := r.dialInbox()
		exact.attemptLine("exact", exactUUID, dispatchUUID, "say the message")
		r.logged("Envoy delivery exact waits")
		finishTranscript(t, reading, "")
		exact.refusedAs("exact", "legacy_unknown")
		r.expect("agent_start", nil)
		old.deliveryAnswer("old", "", "")
		r.expect("agent_end", nil)
		r.quiet()
		r.messageWrites(1, 0)
	})
	t.Run("the exact line first", func(t *testing.T) {
		r := newRig(t, "-p", "--resume", sessionID)
		held := r.holdTranscriptIn("held")
		exact := r.dialInbox()
		exact.attemptLine("exact", exactUUID, dispatchUUID, "say the message")
		reading := r.transcriptRead(held)
		r.logged("Envoy delivery exact waits")
		old := r.dialInbox()
		old.attemptLine("old", dispatchUUID, "", "say the message")
		r.logged("Envoy delivery old ")
		finishTranscript(t, reading, "")
		r.expect("agent_start", nil)
		exact.deliveryAnswer("exact", "", "")
		r.expect("agent_end", nil)
		old.refusedAs("old", "superseded")
		r.quiet()
		r.messageWrites(0, 1)
	})
	t.Run("a row of the exact UUID, the older client's line first", func(t *testing.T) {
		r := newRig(t, "-p", "--resume", sessionID)
		r.transcriptHolds(nativeRow(exactUUID))
		held := r.holdTranscriptIn("held")
		old := r.dialInbox()
		old.attemptLine("old", dispatchUUID, "", "say the message")
		reading := r.transcriptRead(held)
		r.logged("Envoy delivery old waits")
		exact := r.dialInbox()
		exact.attemptLine("exact", exactUUID, dispatchUUID, "say the message")
		r.logged("Envoy delivery exact waits")
		finishTranscript(t, reading, "")
		exact.deliveryAnswer("exact", "", "")
		old.refusedAs("old", "superseded")
		r.quiet()
		r.messageWrites(0, 0)
	})
	t.Run("the first read fails", func(t *testing.T) {
		clock := &stopClock{}
		r := newRigOn(t, clock, "-p", "--resume", sessionID)
		held := r.holdTranscriptIn("held")
		old := r.dialInbox()
		old.attemptLine("old", dispatchUUID, "", "say the message")
		reading := r.transcriptRead(held)
		r.logged("Envoy delivery old waits")
		exact := r.dialInbox()
		exact.attemptLine("exact", exactUUID, dispatchUUID, "say the message")
		r.logged("Envoy delivery exact waits")
		r.failRead(held, reading, 1)
		old.noAnswer()
		exact.noAnswer()
		r.quiet()
		r.messageWrites(0, 0)
		clock.raise(rereadDelay)
		finishTranscript(t, r.transcriptRead(held), "")
		exact.refusedAs("exact", "legacy_unknown")
		r.expect("agent_start", nil)
		old.deliveryAnswer("old", "", "")
		r.expect("agent_end", nil)
		r.quiet()
		r.messageWrites(1, 0)
	})
	t.Run("the exact line is given up at its bound", func(t *testing.T) {
		clock := &stopClock{}
		r := newRigOn(t, clock, "-p", "--resume", sessionID)
		held := r.holdTranscriptIn("held")
		exact := r.dialInbox()
		exact.attemptLine("exact", exactUUID, dispatchUUID, "say the message")
		reading := r.transcriptRead(held)
		r.logged("Envoy delivery exact waits")
		r.failRead(held, reading, 1)
		clock.raise(rereadDelay)
		old := r.dialInbox()
		old.attemptLine("old", dispatchUUID, "", "say the message")
		r.waitsForTheSnapshot("old")
		r.readFails(held, 2)
		exact.noAnswer()
		old.noAnswer()
		clock.raise(2 * rereadDelay)
		reading = r.transcriptRead(held)
		clock.raise(unreadBound)
		exact.neverWritten("exact")
		old.noAnswer()
		finishTranscript(t, reading, "")
		old.neverWritten("old")
		r.readSucceeds(held, "", 2)
		r.quiet()
		r.messageWrites(0, 0)
	})
}

func (r *rig) waitsForTheSnapshot(id string) {
	r.t.Helper()
	r.logged("Envoy delivery " + id + " ")
	if !strings.Contains(r.log.String(), "Envoy delivery "+id+" waits") {
		r.t.Fatalf("delivery %s was decided before the first read of the transcript loaded the snapshot; the bridge logged:\n%s", id, r.log)
	}
}

func TestBeforeTheFirstReadAnOlderClientsLineAfterAnExactLineWaitsForTheSnapshot(t *testing.T) {
	t.Run("the transcript records the older client's row", func(t *testing.T) {
		r := newRig(t, "-p", "--resume", sessionID)
		r.transcriptHolds(nativeRow(dispatchUUID))
		held := r.holdTranscriptIn("held")
		exact := r.dialInbox()
		exact.attemptLine("exact", exactUUID, dispatchUUID, "say the message")
		reading := r.transcriptRead(held)
		r.logged("Envoy delivery exact waits")
		old := r.dialInbox()
		old.attemptLine("old", dispatchUUID, "", "say the message")
		r.waitsForTheSnapshot("old")
		finishTranscript(t, reading, "")
		exact.deliveryAnswer("exact", "", "")
		old.deliveryAnswer("old", "", "")
		r.quiet()
		r.messageWrites(0, 0)
	})
	t.Run("the older client's own line waits ahead of the exact line", func(t *testing.T) {
		r := newRig(t, "-p", "--resume", sessionID)
		held := r.holdTranscriptIn("held")
		old := r.dialInbox()
		old.attemptLine("old", dispatchUUID, "", "say the message")
		reading := r.transcriptRead(held)
		r.logged("Envoy delivery old waits")
		exact := r.dialInbox()
		exact.attemptLine("exact", exactUUID, dispatchUUID, "say the message")
		r.logged("Envoy delivery exact waits")
		again := r.dialInbox()
		again.attemptLine("again", dispatchUUID, "", "say the message")
		r.waitsForTheSnapshot("again")
		finishTranscript(t, reading, "")
		exact.refusedAs("exact", "legacy_unknown")
		again.deliveryAnswer("again", "this native turn is already waiting for Claude Code", "")
		r.expect("agent_start", nil)
		old.deliveryAnswer("old", "", "")
		r.expect("agent_end", nil)
		r.quiet()
		r.messageWrites(1, 0)
	})
	t.Run("neither", func(t *testing.T) {
		r := newRig(t, "-p", "--resume", sessionID)
		held := r.holdTranscriptIn("held")
		exact := r.dialInbox()
		exact.attemptLine("exact", exactUUID, dispatchUUID, "say the message")
		reading := r.transcriptRead(held)
		r.logged("Envoy delivery exact waits")
		old := r.dialInbox()
		old.attemptLine("old", dispatchUUID, "", "say the message")
		r.waitsForTheSnapshot("old")
		finishTranscript(t, reading, "")
		old.refusedAs("old", "superseded")
		r.expect("agent_start", nil)
		exact.deliveryAnswer("exact", "", "")
		r.expect("agent_end", nil)
		r.quiet()
		r.messageWrites(0, 1)
	})
}

func TestAnOlderClientsLineAfterARestartIsSupersededByAnAttemptsRow(t *testing.T) {
	for _, row := range []struct {
		name, attempt string
		beforeRead    bool
	}{
		{name: "attempt 1, the line before the first read ends", attempt: exactUUID, beforeRead: true},
		{name: "attempt 1, the line after the snapshot loads", attempt: exactUUID},
		{name: "the highest attempt", attempt: lastAttemptUUID},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, "-p", "--resume", sessionID)
			r.transcriptHolds(nativeRow(row.attempt))
			old := r.dialInbox()
			if row.beforeRead {
				held := r.holdTranscriptIn("held")
				old.attemptLine("old", dispatchUUID, "", "say the message")
				finishTranscript(t, r.transcriptRead(held), "")
			} else {
				other := r.dialInbox()
				other.attemptLine("other", "44444444-4444-4444-8444-444444444444", "", "say another message")
				r.expect("agent_start", nil)
				other.deliveryAnswer("other", "", "")
				r.expect("agent_end", nil)
				old.attemptLine("old", dispatchUUID, "", "say the message")
			}
			old.refusedAs("old", "superseded")
			old.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, dispatchUUID, "say the message")))
			if got := old.answer(); got != (InboxAnswer{ID: releasedCardEvent, OK: true}) {
				t.Fatalf("the card got %+v, want taken; the bridge logged:\n%s", got, r.log)
			}
			r.quiet()
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("the bridge wrote the older client's line %d times beside an attempt's row, want never:\n%s", n, r.recorded())
			}
			if n := r.writes(heldTag(releasedCardEvent)); n != 0 {
				t.Fatalf("the bridge wrote the card %d times beside an attempt's row, want never:\n%s", n, r.recorded())
			}
		})
	}
}

func TestOnlyUUIDsEqualButForTheirLow31BitsAreOneMessages(t *testing.T) {
	for _, row := range []struct{ name, transcript string }{
		{name: "another message's attempt", transcript: "44444444-4444-4444-8444-444444444445"},
		{name: "the bit above the low 31", transcript: "33333333-3333-4333-8333-3333b3333333"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, "-p", "--resume", sessionID)
			r.transcriptHolds(nativeRow(row.transcript))
			old := r.dialInbox()
			old.attemptLine("old", dispatchUUID, "", "say the message")
			r.expect("agent_start", nil)
			old.deliveryAnswer("old", "", "")
			r.expect("agent_end", nil)
			r.quiet()
			r.messageWrites(1, 0)
		})
	}
	t.Run("IDs that are not UUIDs", func(t *testing.T) {
		r := newRig(t, "-p", "--resume", sessionID)
		r.transcriptHolds(nativeRow("opaque-message-2"))
		old := r.dialInbox()
		old.attemptLine("old", "opaque-message-1", "", "say the message")
		r.expect("agent_start", nil)
		old.deliveryAnswer("old", "", "")
		r.expect("agent_end", nil)
		exact := r.dialInbox()
		exact.attemptLine("exact", "opaque-attempt", "opaque-message-1", "say the message")
		exact.deliveryAnswer("exact", "", "")
		r.quiet()
		recorded := r.recorded()
		if l, e := writesIn(recorded, "opaque-message-1"), writesIn(recorded, "opaque-attempt"); l != 1 || e != 0 {
			t.Fatalf("the bridge wrote the older line %d times and the exact line %d times, want once and never:\n%s", l, e, recorded)
		}
	})
}

func TestAnotherAttemptsExactLineAfterARestartIsWrittenBesideTheFirstAttemptsRow(t *testing.T) {
	r := newRig(t, "-p", "--resume", sessionID)
	r.transcriptHolds(nativeRow(exactUUID))
	exact := r.dialInbox()
	exact.attemptLine("retry", exactRetryUUID, dispatchUUID, "say the message again")
	r.expect("agent_start", nil)
	exact.deliveryAnswer("retry", "", "")
	r.expect("agent_end", nil)
	exact.attemptLine("retry", exactRetryUUID, dispatchUUID, "say the message again")
	exact.deliveryAnswer("retry", "", "")
	r.quiet()
	recorded := r.messageWrites(0, 0)
	if n := writesIn(recorded, exactRetryUUID); n != 1 {
		t.Fatalf("the bridge wrote the second attempt's exact line %d times, want once:\n%s", n, recorded)
	}
}

const legacyRowWords = "Upgrade row case A, Send S1: reply with URAS1."

func relaunchedRig(t *testing.T, seed []JournalRecord, rows string, fsync func(*os.File) error) *rig {
	t.Helper()
	files := &journalFiles{}
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile = files.open
		if fsync != nil {
			cfg.syncTranscript = fsync
		}
		writeRestored(t, filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl"), rows)
		seedJournal(t, *cfg, seed)
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	return r
}

func (r *rig) sawLegacyRowOnce() {
	r.t.Helper()
	if recorded := r.messageWrites(0, 0); strings.Contains(recorded, legacyRowWords) {
		r.t.Fatalf("Claude Code read S1's words a second time:\n%s", recorded)
	}
	if h := r.journalHolds(JournalHandover, exactUUID); h != nil {
		r.t.Fatalf("the journal holds a handover of the exact line: %+v", h)
	}
}

func TestAnExactLineWhoseLegacyRowTheRestoredTranscriptHoldsIsTaken(t *testing.T) {
	start := JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}
	released, _ := legacyHandover(t, dispatchUUID, legacyRowWords)
	seed := []JournalRecord{start, released}
	send := map[string]any{"id": "redelivered", "uuid": exactUUID, "legacy_uuid": dispatchUUID, "message": dispatchUUID,
		"content": legacyRowWords, "take_receipts": true}
	restsOnTheLegacyRow := func(t *testing.T, r *rig) {
		t.Helper()
		if take := r.journalHolds(JournalTake, exactUUID); take == nil || take.Row != dispatchUUID {
			t.Fatalf("the journal's take of the exact line is %+v, want one resting on row %s", take, dispatchUUID)
		}
	}
	t.Run("the Send, once a sync covers the row", func(t *testing.T) {
		r := relaunchedRig(t, seed, nativeRow(dispatchUUID), nil)
		rowFoundOnceSynced(t, r, true)
		inbox := r.dialInbox()
		inbox.writeLine(send)
		inbox.deliveryAnswer("redelivered", "", "")
		r.quiet()
		r.sawLegacyRowOnce()
		restsOnTheLegacyRow(t, r)
	})
	t.Run("its card", func(t *testing.T) {
		r := relaunchedRig(t, seed, nativeRow(dispatchUUID), nil)
		cards := r.dialInbox()
		cards.writeLine(map[string]any{"id": releasedCardEvent, "uuid": exactUUID, "legacy_uuid": dispatchUUID,
			"content": releasedCard(releasedCardEvent, dispatchUUID, legacyRowWords), "take_receipts": true})
		cards.deliveryAnswer(releasedCardEvent, "", "")
		r.quiet()
		r.sawLegacyRowOnce()
	})
	t.Run("the Send before a sync covers the row", func(t *testing.T) {
		loss := &powerLoss{hold: make(chan struct{})}
		release := sync.OnceFunc(func() { close(loss.hold) })
		r := relaunchedRig(t, seed, nativeRow(dispatchUUID), loss.sync)
		t.Cleanup(release)
		inbox := r.dialInbox()
		inbox.writeLine(send)
		if got := inbox.answer(); got.ID != "redelivered" || got.OK || got.Code != codeTakeUnrecorded {
			t.Fatalf("before the row's sync the Send got %+v, want %s; the bridge logged:\n%s", got, codeTakeUnrecorded, r.log)
		}
		release()
		r.acknowledgedOnce(JournalAckSettled, "redelivered")
		r.quiet()
		r.sawLegacyRowOnce()
		restsOnTheLegacyRow(t, r)
	})
	t.Run("the Send whose row no sync can cover", func(t *testing.T) {
		r := relaunchedRig(t, seed, nativeRow(dispatchUUID), failFileSyncs)
		inbox := r.dialInbox()
		inbox.writeLine(send)
		r.unreadOnceSynced(inbox, "redelivered")
		r.quiet()
		r.sawLegacyRowOnce()
	})
}

func upgradeCard(t *testing.T, event, message, words string, issued time.Time) map[string]any {
	t.Helper()
	content := strings.Replace(releasedCard(event, message, words), `at: "2026-12-14T07:47:17Z"`,
		`at: "`+issued.UTC().Truncate(time.Second).Format(time.RFC3339)+`"`, 1)
	line, _ := guardedSend(t, event, message, 1, content)
	delete(line, "message")
	return line
}

func mintedRow(t *testing.T, uuid, source string, at time.Time, content []map[string]any) string {
	t.Helper()
	row := map[string]any{"type": "user", "uuid": uuid, "timestamp": at.UTC().Format(time.RFC3339Nano),
		"message": map[string]any{"role": "user", "content": content}}
	if source != "" {
		row = map[string]any{"type": "attachment", "uuid": uuid, "timestamp": at.UTC().Format(time.RFC3339Nano),
			"attachment": map[string]any{"type": "queued_command", "prompt": content, "source_uuid": source},
			"rendered":   []map[string]any{{"content": []map[string]any{{"type": "text", "text": "<system-reminder>\nThe user sent a new message while you were working:\n" + content[0]["text"].(string) + "\n\nThis is how Claude Code surfaces messages the user sends mid-turn - within the running turn, often alongside the next tool result, rather than as a separate conversation turn.\nAddress the message above as you continue this turn.\n</system-reminder>"}}}}}
	}
	data, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + "\n"
}

func TestAtAnUnjournaledStartACardIsRefusedByTheRestoredRowOfItsWords(t *testing.T) {
	issued := time.Date(2026, 12, 15, 11, 24, 45, 997_000_000, time.UTC)
	rowAt := time.Date(2026, 12, 15, 11, 24, 46, 23_000_000, time.UTC)
	const minted, other = "799f5209-bb10-4793-910e-b818636185d2", "dd0d3c7b-5b0e-4f1e-9c6a-2a3b4c5d6e7f"
	card := upgradeCard(t, releasedCardEvent, releasedCardMessage, legacyRowWords, issued)
	cardUUID := card["uuid"].(string)
	restored := func(rows string) func(config string) {
		return func(config string) {
			writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), rows)
		}
	}
	written := func(t *testing.T, r *rig, line map[string]any) {
		t.Helper()
		inbox := r.dialInbox()
		inbox.writeLine(line)
		r.expect("agent_start", nil)
		inbox.deliveryAnswer(line["id"].(string), "", "")
		r.expect("agent_end", nil)
	}
	notWritten := func(t *testing.T, r *rig, line map[string]any) {
		t.Helper()
		r.quiet()
		if n := r.writes(line["uuid"].(string)); n != 0 || userWritesIn(r.recorded()) != 0 {
			t.Fatalf("the card was written %d times, or Claude Code read a user message:\n%s", n, r.recorded())
		}
	}
	writtenOnce := func(t *testing.T, r *rig, line map[string]any) {
		t.Helper()
		if n := r.writes(line["uuid"].(string)); n != 1 {
			t.Fatalf("the card was written %d times, want once:\n%s", n, r.recorded())
		}
	}
	t.Run("Claude Code's own row of the Send, and a restart", func(t *testing.T) {
		rows := mintedRow(t, minted, "", rowAt, textBlock(legacyRowWords))
		r := relaunchedRig(t, nil, rows, nil)
		r.cannotTellByWords(card, minted)
		notWritten(t, r, card)
		again := r.restartedWith(restored(rows))
		again.cannotTellByWords(card, minted)
		notWritten(t, again, card)
	})
	t.Run("the attachment of the Send that came mid-turn", func(t *testing.T) {
		r := relaunchedRig(t, nil, mintedRow(t, minted, "a8b1c2d3-0000-4000-8000-000000000001", rowAt, textBlock(legacyRowWords)), nil)
		r.cannotTellByWords(card, minted)
		notWritten(t, r, card)
	})
	t.Run("a Send with a picture", func(t *testing.T) {
		const asked = "What colour is this picture?"
		pictured := upgradeCard(t, releasedCardEvent, releasedCardMessage, asked+" ![blue](dispatch://agent/a1/artifact/blue-png@v1)", issued)
		r := relaunchedRig(t, nil, mintedRow(t, minted, "", rowAt, append(textBlock(asked),
			map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="}})), nil)
		r.cannotTellByWords(pictured, minted)
		notWritten(t, r, pictured)
	})
	t.Run("a row 1.5 s before the message", func(t *testing.T) {
		r := relaunchedRig(t, nil, mintedRow(t, minted, "", issued.Add(-1500*time.Millisecond), textBlock(legacyRowWords)), nil)
		r.cannotTellByWords(card, minted)
		notWritten(t, r, card)
	})
	t.Run("a row 3 s before the message", func(t *testing.T) {
		r := relaunchedRig(t, nil, mintedRow(t, minted, "", issued.Add(-3*time.Second), textBlock(legacyRowWords)), nil)
		written(t, r, card)
		r.quiet()
		writtenOnce(t, r, card)
	})
	t.Run("two Sends of the same words, one taken", func(t *testing.T) {
		r := relaunchedRig(t, nil, mintedRow(t, minted, "", rowAt, textBlock(legacyRowWords)), nil)
		second := upgradeCard(t, "second-card", other, legacyRowWords, issued)
		r.cannotTellByWords(card, minted)
		r.cannotTellByWords(second, minted)
		notWritten(t, r, second)
		if n := r.writes(cardUUID); n != 0 {
			t.Fatalf("the first card was written %d times, want never:\n%s", n, r.recorded())
		}
	})
	t.Run("a journal a start left that never read the transcript", func(t *testing.T) {
		r := relaunchedRig(t, refusedStart(), mintedRow(t, minted, "", rowAt, textBlock(legacyRowWords)), nil)
		r.cannotTellByWords(card, minted)
		notWritten(t, r, card)
	})
}

func refusedStart() []JournalRecord {
	return []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}}
}

func upgradeSend(t *testing.T, message, words string, issued time.Time) map[string]any {
	t.Helper()
	line, _ := guardedSend(t, message, message, 1, words)
	line["rehand_uuid"] = true
	if !issued.IsZero() {
		line["published_at"] = issued.UTC().Truncate(time.Second).Format(time.RFC3339)
	}
	return line
}

func TestAtAnUnjournaledStartAPersonsSendThatGivesItsTimeIsRefusedByTheRestoredRowOfItsWords(t *testing.T) {
	issued := time.Date(2026, 12, 15, 14, 27, 27, 816_000_000, time.UTC)
	rowAt := time.Date(2026, 12, 15, 14, 27, 45, 661_000_000, time.UTC)
	const words = "Upgrade row case K, Send S3: reply with URKS3."
	const minted, other = "a46d4cc9-1f3e-4c2a-9b7d-5e6f708192a3", "dd0d3c7b-5b0e-4f1e-9c6a-2a3b4c5d6e7f"
	send := upgradeSend(t, releasedCardMessage, words, issued)
	sendUUID := send["uuid"].(string)
	row := mintedRow(t, minted, "", rowAt, textBlock(words))
	handedOver := func(t *testing.T, r *rig, line map[string]any) {
		t.Helper()
		inbox := r.dialInbox()
		inbox.writeLine(line)
		r.takenOnceSynced(inbox, line["id"].(string))
		if h := r.journalHolds(JournalHandover, line["uuid"].(string)); h == nil {
			t.Fatalf("the Send was answered with no handover of it:\n%s", r.log)
		}
		r.stepEnds()
		r.quiet()
		if n := r.writes(line["uuid"].(string)); n != 1 {
			t.Fatalf("the Send was written %d times, want once:\n%s", n, r.recorded())
		}
	}
	seenOnce := func(t *testing.T, r *rig) {
		t.Helper()
		if recorded := r.recorded(); userWritesIn(recorded) != 0 || strings.Contains(recorded, words) {
			t.Fatalf("Claude Code read the Send a second time:\n%s", recorded)
		}
		if h := r.journalHolds(JournalHandover, sendUUID); h != nil {
			t.Fatalf("the journal holds a handover of the Send: %+v", h)
		}
	}
	t.Run("Claude Code's own row of the Send", func(t *testing.T) {
		r := relaunchedRig(t, nil, row, nil)
		r.cannotTellByWords(send, minted)
		r.quiet()
		seenOnce(t, r)
	})
	t.Run("a line that gives no time", func(t *testing.T) {
		r := relaunchedRig(t, nil, row, nil)
		handedOver(t, r, upgradeSend(t, releasedCardMessage, words, time.Time{}))
	})
	t.Run("a row 1.5 s before the message", func(t *testing.T) {
		r := relaunchedRig(t, nil, mintedRow(t, minted, "", issued.Add(-1500*time.Millisecond), textBlock(words)), nil)
		r.cannotTellByWords(send, minted)
		r.quiet()
		seenOnce(t, r)
	})
	t.Run("a row 3 s before the message", func(t *testing.T) {
		r := relaunchedRig(t, nil, mintedRow(t, minted, "", issued.Add(-3*time.Second), textBlock(words)), nil)
		handedOver(t, r, send)
	})
	t.Run("a row a journal record names", func(t *testing.T) {
		r := relaunchedRig(t, nil, row, nil)
		inbox := r.dialInbox()
		inbox.writeLine(map[string]any{"id": "agent", "uuid": minted, "content": "a line of the row's own UUID"})
		inbox.deliveryAnswer("agent", "", "")
		if take := r.journalHolds(JournalTake, minted); take == nil {
			t.Fatalf("the journal holds no take of the line of row %s", minted)
		}
		handedOver(t, r, send)
	})
	t.Run("two Sends of the same words, one taken", func(t *testing.T) {
		r := relaunchedRig(t, nil, row, nil)
		second := upgradeSend(t, other, words, issued)
		r.cannotTellByWords(send, minted)
		r.cannotTellByWords(second, minted)
		r.quiet()
		seenOnce(t, r)
		if n := r.writes(second["uuid"].(string)); n != 0 {
			t.Fatalf("the second Send was written %d times, want never:\n%s", n, r.recorded())
		}
	})
	t.Run("a journal a start left that never read the transcript", func(t *testing.T) {
		r := relaunchedRig(t, refusedStart(), row, nil)
		r.cannotTellByWords(send, minted)
		r.quiet()
		seenOnce(t, r)
	})
	t.Run("a row a journal-keeping bridge read", func(t *testing.T) {
		read := JournalRecord{Kind: JournalTranscriptRead, Rows: []string{minted}}
		r := relaunchedRig(t, append(refusedStart(), read), row, nil)
		handedOver(t, r, send)
	})
}

func TestASendTheFirstStartRuleRefusesWhileTheJournalCannotRecordIsHeldUntilTheRefusalIsDurable(t *testing.T) {
	issued := time.Date(2026, 12, 15, 14, 27, 27, 816_000_000, time.UTC)
	const words = "Upgrade row case K, Send S3: reply with URKS3."
	const minted, agentUUID = "a46d4cc9-1f3e-4c2a-9b7d-5e6f708192a3", "a1111111-1111-4111-8111-111111111111"
	held, files, clock := &fakeHeld{}, &journalFiles{}, &stopClock{}
	r := heldRig(t, held, files, clock, nil, func(config string) {
		writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), mintedRow(t, minted, "", issued.Add(18*time.Second), textBlock(words)))
	})
	agent := r.dialInbox()
	agent.writeLine(map[string]any{"id": "agent", "uuid": agentUUID, "content": sendScript})
	agent.deliveryAnswer("agent", "", "")
	r.stepEnds()
	files.failSyncs(errors.New("the disk cannot sync"))
	send, attempt := guardedSend(t, releasedCardMessage, releasedCardMessage, 1, words)
	send["rehand_uuid"], send["published_at"] = true, issued.UTC().Truncate(time.Second).Format(time.RFC3339)
	inbox := r.dialInbox()
	inbox.writeLine(send)
	r.reportedWithin(held, heldCall{method: "Attempt", attempt: attempt, reason: HeldRecordUnsaved})
	inbox.noAnswer()
	files.failSyncs(nil)
	clock.raise(rereadDelay)
	inbox.refusedAs(releasedCardMessage, codeTranscriptUnread)
	if refusal := r.journalHolds(JournalWordsMatched, send["uuid"].(string)); refusal == nil || refusal.Row != minted {
		t.Fatalf("the journal's refusal of the Send is %+v, want one naming row %s", refusal, minted)
	}
	r.reported(held, heldCall{method: "Attempt", attempt: attempt, reason: HeldNone})
	if n := r.writes(send["uuid"].(string)); n != 0 {
		t.Fatalf("Claude Code read the Send %d times, want never:\n%s", n, r.recorded())
	}
}

const (
	countX1Message = "5c1a0d7e-2b3f-4a6c-8d9e-0f1a2b3c4d5e"
	countX2Message = "9e8d7c6b-5a49-4382-a716-151413121110"
)

func TestAtAnUnjournaledStartEverySendOfARestoredRowsWordsIsRefusedWhateverTheCount(t *testing.T) {
	issued := time.Date(2026, 12, 15, 16, 2, 10, 250_000_000, time.UTC)
	const words = "Upgrade row case N, Send X: reply with URNX."
	const minted1, minted2 = "b1e2c3d4-5f60-4718-8a9b-0c1d2e3f4a51", "c2f3d4e5-6a71-4829-9bac-1d2e3f4a5b62"
	x1 := upgradeSend(t, countX1Message, words, issued)
	x2 := upgradeSend(t, countX2Message, words, issued.Add(4*time.Second))
	rowOf := func(uuid string, at time.Time) string { return mintedRow(t, uuid, "", at, textBlock(words)) }
	nothingWritten := func(t *testing.T, r *rig) {
		t.Helper()
		r.quiet()
		if recorded := r.recorded(); userWritesIn(recorded) != 0 || strings.Contains(recorded, words) {
			t.Fatalf("Claude Code was written a Send of the restored row's words:\n%s", recorded)
		}
	}
	t.Run("X1 never written and X2 written, one after the other", func(t *testing.T) {
		rows := rowOf(minted2, issued.Add(5*time.Second))
		r := relaunchedRig(t, nil, rows, nil)
		r.cannotTellByWords(x1, minted2)
		r.cannotTellByWords(x2, minted2)
		nothingWritten(t, r)
		again := r.restartedWith(func(config string) {
			writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), rows)
		})
		again.cannotTellByWords(x2, minted2)
		nothingWritten(t, again)
	})
	t.Run("both written, one after the other", func(t *testing.T) {
		r := relaunchedRig(t, nil, rowOf(minted1, issued.Add(2*time.Second))+rowOf(minted2, issued.Add(5*time.Second)), nil)
		r.cannotTellByWords(x1, "")
		r.cannotTellByWords(x2, "")
		nothingWritten(t, r)
	})
	t.Run("two waiting together for the read, one row", func(t *testing.T) {
		r := relaunchedRig(t, nil, rowOf(minted2, issued.Add(5*time.Second)), nil)
		held := r.holdTranscriptIn("held")
		inbox := r.dialInbox()
		inbox.writeLine(x1)
		inbox.writeLine(x2)
		r.logged("Envoy delivery " + countX2Message + " waits")
		r.readSucceeds(held, "", 1)
		inbox.refusedAs(countX1Message, codeTranscriptUnread)
		inbox.refusedAs(countX2Message, codeTranscriptUnread)
		nothingWritten(t, r)
	})
}

func refusedStartJournal(t *testing.T, prepare func(config string)) []byte {
	t.Helper()
	t.Setenv("TMPDIR", testtmp.Dir(t, InboxLongestPath))
	dir := t.TempDir()
	prepare(dir)
	env := append(rigEnviron(), "CLAUDE_CONFIG_DIR="+dir, "LEGION_ROLE=implementer", "LEGION_ISSUE=ACME-7")
	for _, name := range providerSwitches {
		env = append(env, name+"=")
	}
	cfg, err := Configure([]string{filepath.Join(dir, "no-claude-code"), "-p", "--resume", sessionID}, env)
	if err != nil {
		t.Fatal(err)
	}
	logged := &lockedBuffer{}
	cfg.Stdin, cfg.Stdout, cfg.Log = strings.NewReader(""), io.Discard, logged
	if _, err := Run(context.Background(), cfg); err == nil {
		t.Fatalf("a bridge whose Claude Code cannot start ran; it logged:\n%s", logged)
	}
	data, err := os.ReadFile(claudelaunch.JournalPath(dir, sessionID))
	if err != nil {
		t.Fatalf("the refused start left no journal file: %v; it logged:\n%s", err, logged)
	}
	return data
}

func withJournal(t *testing.T, data []byte, rows string) func(config string) {
	return func(config string) {
		path := claudelaunch.JournalPath(config, sessionID)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), rows)
	}
}

func TestTheFirstStartRuleOutlivesAStartRefusedBeforeClaudeCodeStarts(t *testing.T) {
	issued := time.Date(2026, 12, 15, 17, 40, 3, 120_000_000, time.UTC)
	const words = "Upgrade row case R, Send S: reply with URRS."
	const minted = "d3a4b5c6-7d8e-49fa-8b1c-2d3e4f5a6b73"
	row := mintedRow(t, minted, "", issued.Add(1500*time.Millisecond), textBlock(words))
	journal := refusedStartJournal(t, func(config string) {
		writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), row)
	})
	r := restartRig(t, &journalFiles{}, nil, readAhead, nil, withJournal(t, journal, row), "-p", "--resume", sessionID)
	send := upgradeSend(t, countX1Message, words, issued)
	r.cannotTellByWords(send, minted)
	r.quiet()
	if recorded := r.recorded(); userWritesIn(recorded) != 0 || strings.Contains(recorded, words) {
		t.Fatalf("Claude Code read S a second time:\n%s", recorded)
	}
}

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

func TestAStartWhoseJournalHoldsAReadMatchesNoRowByItsWords(t *testing.T) {
	const words = "Upgrade row case F, Send S: reply with URFS."
	const ran = "e4b5c6d7-8e9f-4a0b-9c2d-3e4f5a6b7c84"
	for _, clean := range []bool{true, false} {
		t.Run(map[bool]string{true: "a clean stop", false: "a crash"}[clean], func(t *testing.T) {
			before := relaunchedRig(t, nil, "", nil)
			inbox := before.dialInbox()
			inbox.writeLine(upgradeSend(t, countX2Message, "say the Send before the rollback ran", time.Time{}))
			before.takenOnceSynced(inbox, countX2Message)
			before.stepEnds()
			before.quiet()
			issued := time.Now()
			r := rolledForward(before, clean, mintedRow(t, ran, "", issued.Add(900*time.Millisecond), textBlock(words)), nil)
			handedOverOnce(t, r, upgradeSend(t, countX1Message, words, issued))
		})
	}
}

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

func TestNoFrameIsHandedOverBeforeItsStartsReadIsRecorded(t *testing.T) {
	const words = "Upgrade row case R: a Send behind the record of the read."
	const typed = "2e3f4a5b-6c7d-4e8f-9a0b-1c2d3e4f5a6b"
	files := &journalFiles{}
	files.holdEverySync(t)
	r := restartRig(t, files, nil, readAhead, nil, func(config string) {
		writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), "")
	}, "-p", "--resume", sessionID)
	journalStarts(t, files)
	issued := time.Now()
	send := upgradeSend(t, countX1Message, words, issued)
	uuid := send["uuid"].(string)
	inbox := r.dialInbox()
	inbox.writeLine(send)
	heldSyncWith(t, files, "the sync of the read's record", func() bool {
		return slices.ContainsFunc(r.journal(), func(record JournalRecord) bool { return record.Kind == JournalTranscriptRead })
	})
	if r.journalHolds(JournalHandover, uuid) != nil {
		t.Fatalf("the journal holds the Send's handover before the read's record is durable: %v", journalKinds(r.journal()))
	}
	appendRows(r, mintedRow(t, typed, "", issued.Add(time.Second), textBlock(words)))
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(uuid) != 0 }) {
		t.Fatalf("Claude Code read the Send before the read's record was durable:\n%s\nthe journal holds %v", r.recorded(), journalKinds(r.journal()))
	}
	journal, err := os.ReadFile(claudelaunch.JournalPath(filepath.Dir(r.record), sessionID))
	if err != nil {
		t.Fatal(err)
	}
	transcript, err := os.ReadFile(rigTranscript(r))
	if err != nil {
		t.Fatal(err)
	}
	freeHeldSyncs(files)
	r.end()
	next := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile = (&journalFiles{}).open
		withJournal(t, journal, string(transcript))(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"))
	}, "-p", "--resume", sessionID)
	handedOverOnce(t, next, send)
}

func TestAJournalLessBridgesRowStaysTheFirstStartRulesPastACompaction(t *testing.T) {
	issued := time.Date(2026, 12, 15, 19, 12, 30, 400_000_000, time.UTC)
	const words = "Upgrade row case M, Send S: reply with URMS."
	const minted = "f5c6d7e8-9fa0-4b1c-8d3e-4f5a6b7c8d95"
	files := &journalFiles{}
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile, cfg.rewriteEvery = files.open, 2
		writeRestored(t, filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl"),
			mintedRow(t, minted, "", issued.Add(time.Second), textBlock(words)))
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	another := upgradeSend(t, countX2Message, "say another Send ran", time.Time{})
	inbox := r.dialInbox()
	inbox.writeLine(another)
	r.takenOnceSynced(inbox, countX2Message)
	r.stepEnds()
	r.quiet()
	r.waitFor("a transcript_read record", func() bool {
		return slices.ContainsFunc(r.journal(), func(record JournalRecord) bool {
			return record.Kind == JournalTranscriptRead && len(record.Rows) > 0
		})
	})
	transcript, err := os.ReadFile(filepath.Join(filepath.Dir(r.record), "projects", "project", sessionID+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	again := r.restartedWith(func(config string) {
		writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), string(transcript))
	})
	send := upgradeSend(t, countX1Message, words, issued)
	again.cannotTellByWords(send, minted)
	again.quiet()
	if recorded := again.recorded(); userWritesIn(recorded) != 0 || strings.Contains(recorded, words) {
		t.Fatalf("Claude Code read S a second time:\n%s", recorded)
	}
}

func handedOverOnce(t *testing.T, r *rig, line map[string]any) {
	t.Helper()
	inbox := r.dialInbox()
	inbox.writeLine(line)
	r.takenOnceSynced(inbox, line["id"].(string))
	if h := r.journalHolds(JournalHandover, line["uuid"].(string)); h == nil {
		t.Fatalf("%s was answered with no handover of it; the bridge logged:\n%s", line["id"], r.log)
	}
	r.stepEnds()
	r.quiet()
	if n := r.writes(line["uuid"].(string)); n != 1 {
		t.Fatalf("%s was written %d times, want once:\n%s", line["id"], n, r.recorded())
	}
}

func TestAJournalKeepingRunsTypedRowIsNoRowOfTheFirstStartRule(t *testing.T) {
	const words = "Upgrade row case T: text typed into the pane."
	const typed, laterMessage = "0a1b2c3d-4e5f-4a6b-8c7d-8e9f0a1b2c3d", "3e4f5a6b-7c8d-4e9f-a0b1-c2d3e4f5a6b7"
	r := relaunchedRig(t, nil, "", nil)
	inbox := r.dialInbox()
	inbox.writeLine(upgradeSend(t, countX2Message, "say the first Send ran", time.Time{}))
	r.takenOnceSynced(inbox, countX2Message)
	r.stepEnds()
	r.quiet()
	at := time.Now()
	path := filepath.Join(filepath.Dir(r.record), "projects", "project", sessionID+".jsonl")
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(mintedRow(t, typed, "", at, textBlock(words))); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	handedOverOnce(t, r, upgradeSend(t, laterMessage, "say a later Send ran", time.Time{}))
	transcript, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	again := r.restartedWith(func(config string) {
		writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), string(transcript))
	})
	handedOverOnce(t, again, upgradeSend(t, countX1Message, words, at.Add(-time.Second)))
}

func TestARestoredRowsRecordPastEnvoysWindowIsDroppedByACompaction(t *testing.T) {
	const words = "Upgrade row case W: an old journal-less row."
	const minted = "1b2c3d4e-5f60-4a71-8b92-a3b4c5d6e7f8"
	old := time.Now().Add(-deliveryDuplicateWindow - time.Hour)
	row := mintedRow(t, minted, "", old, textBlock(words))
	var journal []byte
	for _, record := range []JournalRecord{
		{Seq: 1, Kind: JournalTranscriptRead, At: old, Rows: []string{minted}},
		{Seq: 2, Kind: JournalRestoredRows, At: old.Add(time.Second), Rows: []string{minted}},
	} {
		line, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		journal = append(append(journal, line...), '\n')
	}
	files := &journalFiles{}
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile, cfg.rewriteEvery = files.open, 2
		withJournal(t, journal, row)(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"))
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	inbox := r.dialInbox()
	inbox.writeLine(upgradeSend(t, countX2Message, "say another Send ran", time.Time{}))
	r.takenOnceSynced(inbox, countX2Message)
	r.stepEnds()
	r.quiet()
	r.waitFor("a compaction that drops the restored_rows record", func() bool {
		records := r.journal()
		return !slices.ContainsFunc(records, func(record JournalRecord) bool { return record.Kind == JournalRestoredRows }) &&
			slices.ContainsFunc(records, func(record JournalRecord) bool { return record.Kind == JournalTranscriptRead && record.Seq > 2 })
	})
	transcript, err := os.ReadFile(filepath.Join(filepath.Dir(r.record), "projects", "project", sessionID+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	again := r.restartedWith(func(config string) {
		writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), string(transcript))
	})
	handedOverOnce(t, again, upgradeSend(t, countX1Message, words, old.Add(-time.Second)))
}
