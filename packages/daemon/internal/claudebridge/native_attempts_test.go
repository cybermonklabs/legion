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

// The person's message has one legacy UUID, dispatchUUID, which a client that predates attempt
// rows gives its line, and an exact UUID for each attempt, which a newer client's line carries
// with the legacy UUID beside it (legacy_uuid). An attempt's UUID is the legacy UUID with its low
// 31 bits XORed with the attempt's number, every other bit kept. dispatchUUID's low 31 bits are
// 0x33333333, so attempt 1 gives 0x33333332, attempt 2 gives 0x33333331, and attempt 2147483647,
// the highest a delivery's attempt column holds, gives 0x4ccccccc.
const (
	exactUUID       = "33333333-3333-4333-8333-333333333332"
	exactRetryUUID  = "33333333-3333-4333-8333-333333333331"
	lastAttemptUUID = "33333333-3333-4333-8333-33334ccccccc"
)

// attemptLine writes one delivery line of the person's message: uuid is the line's own native
// UUID, and legacy, where not empty, the legacy UUID an exact line names beside it. The line is
// written as a map, the bytes a client writes, so that a bridge that predates the field reads it
// as it reads any line with a field it does not know.
func (c *inboxClient) attemptLine(id, uuid, legacy, content string) {
	c.t.Helper()
	line := map[string]string{"id": id, "uuid": uuid, "message": "dispatch-person", "content": content}
	if legacy != "" {
		line["legacy_uuid"] = legacy
	}
	c.writeLine(line)
}

// refuses is whether a refuses delivery id with code and a reason.
func (a stopWireAnswer) refuses(id, code string) bool {
	return a.ID == id && !a.OK && a.Code == code && a.Error != "" && a.Outcome == "" && a.Withdrawn == nil
}

// refusedAs reads the inbox's next answer, which must refuse delivery id with code and a reason.
func (c *inboxClient) refusedAs(id, code string) {
	c.t.Helper()
	var got stopWireAnswer
	c.readLine(&got)
	if !got.refuses(id, code) {
		c.t.Fatalf("delivery answer %+v, want %s refused with code %q and a reason", got, id, code)
	}
}

// refusedWithin is refusedAs for a refusal that is due, waiting dueWait for it.
func (c *inboxClient) refusedWithin(id, code string) {
	c.t.Helper()
	got, answered := c.answerWithin(dueWait)
	if !answered || !got.refuses(id, code) {
		c.t.Fatalf("delivery answer %+v (answered %t), want %s refused with code %q and a reason", got, answered, id, code)
	}
}

// cannotTellByWords writes line, a card or a person's Send, on a new inbox connection of r, and
// fails r's test unless the bridge answers it transcript_unread and journals that refusal naming a
// row of the first-start rule, row where row is set (JournalWordsMatched), and no take of it, which
// would bring its settled line and the written receipt that follows.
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

// transcriptHolds writes rows as this session's native transcript, in the project directory the
// fake Claude Code appends to, before the bridge reads it: a resumed session's transcript.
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

// messageWrites fails t unless the bridge wrote the message's legacy line to Claude Code legacy
// times and its first attempt's exact line exact times, and answers the one read of the fake
// Claude Code's record it judged, for a caller that counts another line in it.
func (r *rig) messageWrites(legacy, exact int) string {
	r.t.Helper()
	recorded := r.recorded()
	if l, e := writesIn(recorded, dispatchUUID), writesIn(recorded, exactUUID); l != legacy || e != exact {
		r.t.Fatalf("the bridge wrote the legacy line %d times and the exact line %d times, want %d and %d:\n%s", l, e, legacy, exact, recorded)
	}
	return recorded
}

// The bridge names its inbox as the sign that it guards an exact line's legacy UUID, whatever
// value of the variable it inherited, as it names it for stop lines
// (TestTheBridgeTellsClaudeCodeItReadsAStopLine).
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

// A legacy_uuid names another line's UUID, so a line that names one with no uuid of its own, or
// one equal to its uuid, is refused, and nothing is written.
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

// An older client's line stays queued after its client closes, since the bridge has no event for
// a client that is gone. An exact line of the same message that comes while it waits, after the
// first read loaded the snapshot, is not written beside it: it is answered legacy_unknown, never
// taken, since the queued line proves no write, and the queued line is written once.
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
	// The bridge logs what it does with each delivery under that delivery's id.
	r.logged("Envoy delivery exact ")
	r.release("r1")
	exact.refusedAs("exact", "legacy_unknown")
	r.endPrompt("p1", false)
	r.quiet()
	r.messageWrites(1, 0)
}

// A line of the legacy UUID that the bridge wrote to Claude Code stays evidence of a possible
// write for the bridge's life, though Claude Code refused it before checking its prompt and it
// was answered not taken and left every list the bridge keeps. No read finds a row of it, so an
// exact line of the same message that comes then, a person's Send, marked or not, or a card of
// it, is answered legacy_unknown and not written.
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

// An exact line claims its legacy UUID for the bridge's life, whether it still waits in the queue
// or Claude Code already took it: an older client's line of that UUID that comes after it is
// answered superseded and never written. Another attempt's exact line of the same message, which
// names the same legacy UUID, is still written and taken.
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

// The transcript of a resumed session decides between the two families by their own rows. A row
// of the legacy UUID is a write of the message an earlier release made, so an exact line of the
// message is answered taken and not written, and the older client's line is taken too. A row of
// the exact UUID answers the exact line taken and claims the legacy UUID before that answer, so an
// older client's line of it is superseded, whether it comes later or waits unsent in the queue
// when the exact line comes.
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

// Before the first read of the transcript loads the snapshot, an exact line waits in the queue
// undecided. Once the read ends, the lines are decided in the order they came, as later ones are:
// an older client's line queued first leaves the exact line legacy_unknown and is written once,
// and one that comes after the exact line is superseded once the read ends, never written. A row
// of the exact UUID answers the exact line taken and supersedes the older client's line queued
// before it. A first read that fails decides neither line and counts neither written: both wait,
// and the read rereadDelay later on the bridge's clock decides them as the first row does.
//
// Where the reads fail until the exact line's bound, that line, a person's Send, is given up: it
// is refused transcript_unread, unwritten, and the bridge never writes the older client's line of
// the same Send queued behind it either. That line came rereadDelay later, so its own bound ends
// rereadDelay after the exact line's; the read under way at the exact line's bound succeeds before
// it, finds no row of it, and so it is refused transcript_unread too, and Claude Code is written
// neither line.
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
		// That refusal starts a read too, which frees nothing the line is refused for.
		r.readSucceeds(held, "", 2)
		r.quiet()
		r.messageWrites(0, 0)
	})
}

// waitsForTheSnapshot waits for the bridge to take delivery id, which must wait in the queue for
// the first read of the transcript to load the snapshot and not be answered before it. The bridge
// logs what it does with each delivery under that delivery's id, and nothing under it before.
func (r *rig) waitsForTheSnapshot(id string) {
	r.t.Helper()
	r.logged("Envoy delivery " + id + " ")
	if !strings.Contains(r.log.String(), "Envoy delivery "+id+" waits") {
		r.t.Fatalf("delivery %s was decided before the first read of the transcript loaded the snapshot; the bridge logged:\n%s", id, r.log)
	}
}

// Before the first read of the transcript loads the snapshot, an older client's line that comes
// after an exact line naming its UUID waits in the queue beside it, and the loaded snapshot decides
// it as it decides a line that comes later, with the same exceptions to the exact line's claim.
// Where the transcript records the older client's own row, that row, the message's write, answers
// the exact line taken, unwritten, and the older client's line taken, not superseded. Where the older
// client's own earlier line waits ahead of the exact line, that line leaves the exact line
// legacy_unknown, the later line is refused beside it as already waiting, and the earlier line is
// written once. Where neither holds, the exact line claims the UUID and the older client's line is
// superseded once the read ends, never written.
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

// After a restart the bridge knows a person's message only from the transcript, and no line of it
// has claimed anything. A row of one of its attempts, whose UUID matches the message's legacy UUID
// in all but its low 31 bits, is that attempt's write of the message: an older client's line of
// the legacy UUID is then answered superseded and never written, whether it comes before the first
// read ends or after the snapshot loads, and whatever the attempt's number, the highest included.
// claude-envoy 7.3.0's next offer of the message, its card, is answered taken and never written
// either, though the bridge holds no attempt of the message: the journal may have dropped the
// attempt whose row the transcript holds.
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
				// Another message's line loads the snapshot first.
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

// Only UUIDs equal in all but their low 31 bits are one message's. A row of another message's
// attempt, and a row that differs from the legacy UUID in the bit above those 31, leave an older
// client's line to be written once and taken. An ID that is not a UUID has no family: a line of
// one is written beside another such row, and the guard by equality still holds for it, so an
// exact line that names it as its legacy UUID once Claude Code took it is answered taken from
// that take, and not written.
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

// A match of a message's UUIDs leads to legacy_unknown or superseded only where one side is the
// legacy UUID itself. After a restart whose transcript holds attempt 1's exact row and no row of
// the legacy UUID, attempt 2's exact line is decided by its own UUID alone: it is written once and
// taken, and its redelivery is answered taken by its own row, not written again.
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

// legacyRowWords is the words of a person's Send, S1 as they name it: an earlier bridge handed
// claude-envoy 7.3.0's line of it to Claude Code, which took it and wrote its row, and the pane was
// relaunched onto this bridge and the current plugin before the model answered it.
const legacyRowWords = "Upgrade row case A, Send S1: reply with URAS1."

// relaunchedRig is the bridge an upgrade relaunches a pane onto, from the journal the bridge
// before it left holding seed, none where seed is empty, and a restored transcript of rows; fsync,
// where set, is its fsync of the transcript.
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

// sawLegacyRowOnce fails r's test unless the relaunched bridge handed Claude Code nothing of S1:
// neither 7.3.0's line nor the current plugin's exact line or card of it, no handover of the exact
// line, and none of S1's words, which the restored row already gave the model once.
func (r *rig) sawLegacyRowOnce() {
	r.t.Helper()
	if recorded := r.messageWrites(0, 0); strings.Contains(recorded, legacyRowWords) {
		r.t.Fatalf("Claude Code read S1's words a second time:\n%s", recorded)
	}
	if h := r.journalHolds(JournalHandover, exactUUID); h != nil {
		r.t.Fatalf("the journal holds a handover of the exact line: %+v", h)
	}
}

// An upgrade relaunched the pane while claude-envoy 7.3.0's line of S1, which names no legacy UUID
// and carries no receipt mark, had been taken by Claude Code, its row in the transcript under the
// line's UUID, and before the model answered it. The current plugin offers S1 again, an exact line
// naming that UUID as its legacy UUID, or its card of S1's attempt. The relaunched bridge's
// restored transcript holds the row, so Claude Code took the message: either line is taken on that
// row, its take recorded as resting on it, nothing of it is handed over, and the model reads S1
// once. A marked Send is answered as any take of it is: taken once a sync covers the row, before
// that take_unrecorded and then a settled line of its own id and UUID once a sync covers it, and
// transcript_unread where no sync can cover it.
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

// upgradeCard is the current plugin's card of attempt 1 of message, sent as Envoy event event and
// issued at issued: a line that names the attempt's row ids and no message, its content the
// message's envelope, whose at is issued floored to the second, as the plugin's renderer writes it
// (inboundTimestamp in packages/envoy-client).
func upgradeCard(t *testing.T, event, message, words string, issued time.Time) map[string]any {
	t.Helper()
	content := strings.Replace(releasedCard(event, message, words), `at: "2026-12-14T07:47:17Z"`,
		`at: "`+issued.UTC().Truncate(time.Second).Format(time.RFC3339)+`"`, 1)
	line, _ := guardedSend(t, event, message, 1, content)
	delete(line, "message")
	return line
}

// mintedRow is the row Claude Code wrote at at under a UUID of its own, uuid, of a line an earlier
// bridge passed it with no UUID: a user row of content, or, where source is set, the queued_command
// attachment of an input of that UUID that came mid-turn, its words in Claude Code's reminder.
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

// The upgrade again, from a bridge that kept no journal and passed Claude Code no UUID, with the
// times a real upgrade showed: Claude Code wrote S1's row at 11:24:46.023 under a UUID
// of its own, which nothing links to S1, and the current plugin offers S1 as its card, issued at
// 11:24:45.997, so its envelope says 11:24:45. At this bridge's first start, which found no journal
// of the session, the restored row whose words are S1's body, as the line rule reads both, written
// no earlier than 2 s before that time, may be S1's own or another input of those words, which the
// rule cannot tell apart: the card is answered transcript_unread, the cannot-tell answer, and is
// neither written nor taken, so the model reads S1 once and the person is told it cannot be told.
// The refusal is recorded, so after a restart, when a journal exists, the card offered again is
// answered the same way from the journal and still not written. The row may be the attachment
// Claude Code writes for an input that came mid-turn, and a picture's markdown, which reaches
// Claude Code as a block of its own, is no word of the row. A row 1.5 s before the message matches
// the card; one 3 s before matches none, and the card is written. Of two Sends of the same words,
// only one of which Claude Code took, both cards are refused so and neither is written. A journal a
// start left that never read the restored transcript, as one refused before Claude Code started
// leaves, leaves the rule on. A rule that takes a card on a row of its words answers it taken, and
// the person reads it delivered, though the row may be another input's.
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

// refusedStart is the journal a start refused before Claude Code started leaves: its capture's
// start, and no transcript_read record, since it never read the transcript.
func refusedStart() []JournalRecord {
	return []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}}
}

// upgradeSend is the current plugin's line of attempt 1 of message's person's Send of words, as it
// hands it to this bridge: the attempt's row ids, the message, take_receipts and rehand_uuid, and,
// where issued is set, published_at, the time of the frame's envelope floored to the second, as the
// plugin writes it (inboundTimestamp in packages/envoy-client).
func upgradeSend(t *testing.T, message, words string, issued time.Time) map[string]any {
	t.Helper()
	line, _ := guardedSend(t, message, message, 1, words)
	line["rehand_uuid"] = true
	if !issued.IsZero() {
		line["published_at"] = issued.UTC().Truncate(time.Second).Format(time.RFC3339)
	}
	return line
}

// The upgrade once more, for a person's Send rather than its card: a bridge that kept no journal
// and passed Claude Code no UUID handed it claude-envoy 7.3.0's line of the Send, which Claude Code
// wrote at 14:27:45.661 under a UUID of its own, and the pod went before the model answered it,
// taking the plugin's record of the Send with it. The current plugin accepts the Send again and
// hands this bridge the Send's own line, with the time of the frame's envelope, issued at
// 14:27:27.816, as published_at. At this bridge's first start, which found no journal of the
// session, the restored row whose words are the Send's, as the line rule reads both, written no
// earlier than 2 s before that time, may be the Send's own or another input of those words: the
// line is answered transcript_unread, its refusal recorded naming that row, and it is neither
// written nor taken, so no settled line and no written receipt follow, and the model reads the
// Send once. A line that gives no time, as an older plugin's, is handed over. A row 1.5 s
// before the message matches the line; one 3 s before matches none, nor does a row a journal record
// names. Of two Sends of the same words, only one of which Claude Code took, both are refused so
// and neither is written. A journal a start left that never read the restored transcript leaves the
// rule on. A row up to the journal's newest transcript_read record, which a journal-keeping bridge
// read, matches none. A rule that takes the line on a row of its words answers it taken, with its
// settled line, though the row may be another input's.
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

// The Send of that first start, refused by the first-start rule while the journal cannot record the
// refusal: until the refusal is durable its line is not answered, so the Send is reported held
// record_unsaved, which a person reads in place of its plugin's early acceptance. Once the journal
// records again the refusal is durable, the hold ends, and the line is answered transcript_unread,
// as with no outage. A bridge that reports no hold leaves the Send reading accepted with no held
// line for as long as the journal cannot record.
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

// countX1Message and countX2Message are the Dispatch messages of two Sends of the same words, X1
// and X2, that a bridge which kept no journal had in flight when its pod went.
const (
	countX1Message = "5c1a0d7e-2b3f-4a6c-8d9e-0f1a2b3c4d5e"
	countX2Message = "9e8d7c6b-5a49-4382-a716-151413121110"
)

// The upgrade once more, with two Sends of the same words in flight, X1 and X2. The current plugin
// sends a session's frames one after another, so X1's line comes, is answered, and then X2's.
// Whichever of them the bridge that kept no journal had written, the rule cannot tell X1's row from
// X2's, or from another input of those words: each line is answered transcript_unread and never
// written, at equal counts of Sends and rows as where the Sends outnumber the rows, so the model
// reads those words only in the rows it already has, and neither Send is answered taken on the
// other's row. A restart answers X2's line from the journal the same way. A rule that takes at
// equal counts answers X1 taken on X2's row, with its settled line, though X1 never ran; one that
// writes the Send that finds no row free writes X2 twice.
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

// refusedStartJournal runs a bridge of the session on a Claude configuration directory that
// prepare readies, whose Claude Code cannot start, as a first start refused before Claude Code
// starts is, and answers the journal file that start left.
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

// withJournal readies config with the journal file data and the restored transcript rows.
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

// The first start after a bridge that kept no journal, whose Claude Code had taken the person's
// Send S, is refused before Claude Code starts: that start wrote the journal file, and loaded no
// restored transcript. The next start still has the rule: S's line, which gives its frame's time,
// is refused transcript_unread by the restored row of its words and never written, so Claude Code
// runs S once. A rule that ends once a journal file exists hands S to Claude Code a second time.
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
// it was before r was told to stop.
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

// A rollback and a roll forward. A journal-keeping bridge took a person's Send and recorded how
// far its first read of the transcript went; then it was stopped, cleanly or as a crash stops it.
// A bridge of an earlier release, keeping no journal, then ran the person's Send S under a row
// id of its own. The bridge that starts next finds a journal that holds a transcript_read record,
// so the first-start rule matches no row by its words: S's line, of an attempt the journal does not
// know, is handed over once, and S runs a second time, the re-run a roll forward after a rollback
// accepts. A rule that matches the rows past a clean end refuses S cannot-tell, as does one that
// matches every row past the journal's newest record.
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

// An ordinary restart of a journal-keeping bridge: after its last record, text was typed into its
// pane, and then the bridge crashed, or was stopped cleanly. The typed row is its own Claude Code's,
// whichever way it ended, never a row of a run that kept no journal, so a later Send of its words,
// of an attempt the journal does not know, is handed over once. A rule that matches every unnamed
// row written after the journal's newest record refuses that Send by the typed row.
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

// The journal records how far a start's first read of the transcript went before any frame of
// that start is handed over. Here that record is written but its sync waits when a person's Send
// arrives, text of the Send's words is then typed into the pane, and the bridge crashes. Claude
// Code never read the Send, and the next start, whose journal holds the record, matches no row of
// this run by its words: it hands the Send over once. A bridge that journals the handover before
// the read's record writes the Send to Claude Code first, and a crash after that write leaves
// the next start taking this run's rows for those of a run that kept no journal.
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

// A bridge that kept no journal left row R of S's words, and S's frame is still in Envoy's stream,
// which keeps a frame 72 hours. The first journal-keeping start loads R for the first-start rule
// and records it as such a bridge's row (JournalRestoredRows); once that record is durable it
// compacts its journal, here after two appends, recording first how far its own read of the
// transcript went (JournalTranscriptRead), which covers R. S's line comes only after a restart,
// its attempt one the journal does not know: R is still the rule's, so S is refused
// transcript_unread by it and never written. A bridge that drops R from the rule at that record
// writes S, whose words R already gave the model.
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

// handedOverOnce writes line, a person's Send, on a new inbox connection of r, and fails r's test
// unless the bridge handed it to Claude Code and Claude Code was written it once.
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

// A journal-keeping run's own row that no record names, here text typed into its pane after its
// first read of the transcript, is no row of a bridge that kept no journal: the run recorded more
// after it, so a restart's first-start rule does not take it, and a later frame of an attempt the
// journal does not know whose words are that text is written once. A rule that takes every
// unnamed row past the newest transcript_read record takes that frame on the typed row.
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

// A restored_rows record older than Envoy's stream keeps a frame and the rule's skew can no longer
// be needed: no frame a row of it could take is still in the stream. The first compaction drops
// it, and a restart's first-start rule does not take its row, which the journal's transcript_read
// record covers: a frame of that row's words is written once. A journal that keeps such records for
// ever grows with every journal-less run, and its rule takes that frame on the row.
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
