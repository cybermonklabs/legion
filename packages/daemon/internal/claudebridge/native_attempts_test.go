package claudebridge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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

// refusedAs reads the inbox's next answer, which must refuse delivery id with code and a reason.
func (c *inboxClient) refusedAs(id, code string) {
	c.t.Helper()
	var got stopWireAnswer
	c.readLine(&got)
	if got.ID != id || got.OK || got.Code != code || got.Error == "" || got.Outcome != "" || got.Withdrawn != nil {
		c.t.Fatalf("delivery answer %+v, want %s refused with code %q and a reason", got, id, code)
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
// was answered not taken and left every list the bridge keeps. An exact line of the same message
// that comes then is answered legacy_unknown and not written.
func TestAnExactLineIsNotWrittenAfterTheBridgeWroteItsLegacyUUID(t *testing.T) {
	clock := &stopClock{}
	r := newRigOn(t, clock, "-p", "--resume", sessionID)
	held := r.holdTranscriptIn("held")
	old := r.dialInbox()
	old.attemptLine("old", dispatchUUID, "", "script queued,started,init,result:self:0:pc,cancelled")
	finishTranscript(t, r.transcriptRead(held), "")
	r.expect("agent_start", nil)
	r.expect("message_end", nil)
	r.expect("agent_end", nil)
	if answer := old.answer(); answer != notTaken("old") {
		t.Fatalf("the line Claude Code refused before checking its prompt was answered %+v, want %+v", answer, notTaken("old"))
	}
	exact := r.dialInbox()
	exact.attemptLine("exact", exactUUID, dispatchUUID, "say the message")
	exact.refusedAs("exact", "legacy_unknown")
	r.quiet()
	r.messageWrites(1, 0)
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
// of the legacy UUID leaves an exact line of the message unwritten and legacy_unknown, and still
// answers the older client's line taken. A row of the exact UUID answers the exact line taken and
// claims the legacy UUID before that answer, so an older client's line of it is superseded,
// whether it comes later or waits unsent in the queue when the exact line comes.
func TestTheTranscriptsRowsDecideBetweenAnExactLineAndAnOlderClientsLine(t *testing.T) {
	t.Run("a row of the legacy UUID", func(t *testing.T) {
		r := newRig(t, "-p", "--resume", sessionID)
		r.transcriptHolds(nativeRow(dispatchUUID))
		exact := r.dialInbox()
		exact.attemptLine("exact", exactUUID, dispatchUUID, "say the message")
		exact.refusedAs("exact", "legacy_unknown")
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
// Where the transcript records the older client's own row, that row leaves the exact line
// legacy_unknown and answers the older client's line taken, not superseded. Where the older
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
		exact.refusedAs("exact", "legacy_unknown")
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
// exact line that names it as its legacy UUID once it is written is answered legacy_unknown.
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
		exact.refusedAs("exact", "legacy_unknown")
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
