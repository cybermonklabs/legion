package claudebridge

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// olderSendLines are the inbox line every claude-envoy from 7.3.0 to 10.0.6 writes for a person's
// Send of Dispatch message message: {id, content, message}, with no uuid, no take_receipts and no
// rehand_uuid; the row named 9.0.x carries a picture's blocks as well.
var olderSendLines = []struct {
	name string
	line func(message, content string) map[string]any
}{
	{name: "7.3.0", line: releasedSendLine},
	{name: "9.0.x", line: func(message, content string) map[string]any {
		return map[string]any{"id": message, "message": message, "content": content, "blocks": []map[string]any{{"type": "text", "text": content},
			{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="}}}}
	}},
}

// givenUpOnce fails t unless held takes reply, the bridge's post of the error reply of a Send it
// gave up, within five seconds, and no other post of that Send's give-up after it.
func givenUpOnce(t *testing.T, held *fakeHeld, reply heldCall) {
	t.Helper()
	replies := func() []heldCall {
		return slices.DeleteFunc(held.taken(), func(c heldCall) bool { return c.method != reply.method || c.message != reply.message })
	}
	if !testwait.Holds(5*time.Second, 5*time.Millisecond, func() bool { return len(replies()) > 0 }) {
		t.Fatalf("the give-up of %s was never posted to Dispatch: %+v", reply.message, held.taken())
	}
	if got := replies(); got[0] != reply || testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return len(replies()) > 1 }) {
		t.Fatalf("the give-up of %s was posted as %+v, want %+v once", reply.message, replies(), reply)
	}
}

// noGiveUp fails t where held takes a post of a give-up within 300 ms.
func noGiveUp(t *testing.T, held *fakeHeld, why string) {
	t.Helper()
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool {
		return slices.ContainsFunc(held.taken(), func(c heldCall) bool { return c.method == "GivenUpReply" })
	}) {
		t.Fatalf("%s, but the bridge posted a give-up: %+v", why, held.taken())
	}
}

// olderSendDrops are the drops of a person's Send's line that Claude Code shows at the line's own
// step, which decide it while that line still waits for its answer: a prompt_check result naming
// it, and a hook's block of it at its turn's start. Each is the steps of a cancel script.
var olderSendDrops = []struct{ name, steps, drop string }{
	{name: "a prompt_check result", steps: "queued,started,init,result:self:0:pc,cancelled", drop: droppedAtPromptCheck},
	{name: "a hook's block at its turn's start", steps: "queued,started,init:self,blocked,result:self:0,completed", drop: droppedByHook},
}

// sameMessageUnder fails t unless the bridge wrote Claude Code the user line under row with the
// message it wrote under uuid: the frame handed over again is the person's own line, not a card.
func sameMessageUnder(t *testing.T, r *rig, uuid, row string) {
	t.Helper()
	messages := make(map[string][]json.RawMessage)
	for _, line := range strings.Split(r.recorded(), "\n") {
		var in struct {
			Type    string          `json:"type"`
			UUID    string          `json:"uuid"`
			Message json.RawMessage `json:"message"`
		}
		if raw, ok := strings.CutPrefix(line, "in "); ok && json.Unmarshal([]byte(raw), &in) == nil && in.Type == "user" {
			messages[in.UUID] = append(messages[in.UUID], in.Message)
		}
	}
	if len(messages[uuid]) != 1 || len(messages[row]) != 1 || !bytes.Equal(messages[uuid][0], messages[row][0]) {
		t.Fatalf("want the message written under %s written once under row %s too:\n%s", uuid, row, claudeRead(r.recorded()))
	}
}

// A person's Send of a claude-envoy that marks no line rehand_uuid, 7.3.0 to 10.0.6, whose line
// Claude Code drops for good at its first offer, by a prompt_check result or a hook's block at its
// turn's start, while that line waits for its answer, goes to Claude Code again as that same line,
// under a row id of the bridge's own with no announcement, and runs once there as the person's own
// turn. The line is answered taken only once that offer is taken, so its client never brings the
// Send back as a card, and Claude Code's row of it carries the person's own message, which that
// client links to the Send by its words. One drop gives nothing up. A bridge that answers the line
// not taken at the drop has that client bring the Send back as a card, which runs as an Envoy card
// naming its sender rather than as the person's turn.
func TestAnOlderPluginsLineDroppedAtItsFirstOfferRunsOnceAsThePersonsTurn(t *testing.T) {
	for _, plugin := range olderSendLines {
		for _, drop := range olderSendDrops {
			t.Run(plugin.name+", "+drop.name, func(t *testing.T) {
				held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}
				r := cancelRig(t, &stopClock{}, func(cfg *Config) { cfg.Held = held })
				inbox := r.dialInbox()
				inbox.writeLine(plugin.line(releasedCardMessage, "cancelscript once,"+drop.steps))
				if got := inbox.lineFor("the line's answer"); got.ID != releasedCardMessage || !got.OK {
					t.Fatalf("the line got %+v, want taken once it ran under a row of the bridge's own; the bridge logged:\n%s", got, r.log)
				}
				row := unannouncedRow(t, r, releasedCardMessage)
				attempt := heldTag(releasedCardMessage)
				if r.journalHolds(JournalTake, attempt) == nil {
					t.Fatalf("the line was answered taken with no durable take:\n%+v", r.journal())
				}
				writtenInOrder(t, r, attempt, row)
				ranOnceUnder(t, r, attempt, row)
				sameMessageUnder(t, r, attempt, row)
				if n := userWritesIn(r.recorded()); n != 2 {
					t.Fatalf("the bridge wrote Claude Code %d lines, want the line and its second offer:\n%s", n, claudeRead(r.recorded()))
				}
				noGiveUp(t, held, "the Send ran at its second offer")
			})
		}
	}
}

// A person's Send of a claude-envoy that marks no line rehand_uuid, 7.3.0 to 10.0.6, whose line
// Claude Code drops for good at every offer, by a prompt_check result or a hook's block at its
// turn's start, goes to Claude Code again under a new row id of the bridge's own after each drop,
// while the line waits for its answer. The third drop gives the Send up: only then is the line
// answered, not taken, naming that drop, and the bridge posts that drop's error reply to Dispatch
// once (GivenUpReply), which replaces "Delivered" with the failure. The card the client then brings,
// which its relay keeps sending after its own give-up, is refused unwritten (givenUpError). A bridge
// that answers the line not taken at its first drop leaves the Send to come back as a card; one
// that counts nothing posts nothing and writes every copy to Claude Code again.
func TestAnOlderPluginsSendDroppedAtEveryOfferIsGivenUpAtItsThirdDrop(t *testing.T) {
	for _, plugin := range olderSendLines {
		for _, drop := range olderSendDrops {
			t.Run(plugin.name+", "+drop.name, func(t *testing.T) {
				held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}
				r := cancelRig(t, &stopClock{}, func(cfg *Config) { cfg.Held = held })
				inbox := r.dialInbox()
				script := "cancelscript " + drop.steps
				inbox.writeLine(plugin.line(releasedCardMessage, script))
				got := inbox.lineFor("the line's answer")
				recorded := r.recorded()
				if got.OK || got.Error != errNotTaken.Error() || got.Drop != drop.drop || userWritesIn(recorded) != 3 || writesIn(recorded, heldTag(releasedCardMessage)) != 1 {
					t.Fatalf("the line got %+v after %d offers, want not taken naming the drop %q after three, the last two under rows of the bridge's own; the bridge logged:\n%s\nClaude Code read:\n%s",
						got, userWritesIn(recorded), drop.drop, r.log, claudeRead(recorded))
				}
				unannouncedRow(t, r, releasedCardMessage)
				givenUpOnce(t, held, heldCall{method: "GivenUpReply", message: releasedCardMessage, why: drop.drop})
				inbox.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, script)))
				if got := inbox.lineFor("the card's answer after the give-up"); got.OK || got.Error != givenUpError(legacyRelayAttemptsBeforeFailed).Error() {
					t.Fatalf("the card after the give-up got %+v, want refused, given up; the bridge logged:\n%s", got, r.log)
				}
				if n := userWritesIn(r.recorded()); n != 3 {
					t.Fatalf("the bridge wrote Claude Code %d lines, want the line's three offers:\n%s", n, claudeRead(r.recorded()))
				}
			})
		}
	}
}

// A person's Send of claude-envoy 7.3.0 to 10.0.6 whose frame a hook removes from Claude Code's
// queue at every offer is undecided before the transcript shows the removal: its line is refused
// plainly, its hold reported under its message (undecided_input, which Dispatch shows as "Held:
// … may run it twice"), and the bridge hands it over once more itself at each removal. At the
// third it gives the Send up and posts the hook's error reply once, after every hold it reported,
// so Dispatch settles the attempt failed and clears that held line. A bridge that posts nothing
// leaves the held line standing.
func TestAnOlderPluginsSendTheBridgeHandsOverItselfIsGivenUpWithItsReply(t *testing.T) {
	const script = "cancelscript queued,started,init,removed:dropped_by_hook,completed,assistant,result:other:1"
	for _, plugin := range olderSendLines {
		t.Run(plugin.name, func(t *testing.T) {
			held := &fakeHeld{}
			r := cancelRig(t, &stopClock{}, func(cfg *Config) { cfg.Held = held })
			inbox := r.dialInbox()
			inbox.writeLine(plugin.line("dispatch-f", script))
			if got := inbox.lineFor("the answer of dispatch-f"); got.OK || got.Error != errHeldLine.Error() {
				t.Fatalf("dispatch-f got %+v, want refused plainly while held; the bridge logged:\n%s", got, r.log)
			}
			hold := heldCall{method: "Message", message: "dispatch-f", reason: HeldUndecidedInput}
			r.reported(held, hold)
			reply := heldCall{method: "GivenUpReply", message: "dispatch-f", why: droppedByHook}
			givenUpOnce(t, held, reply)
			calls := held.taken()
			if slices.Index(calls, reply) < slices.IndexFunc(calls, func(c heldCall) bool { return c == hold }) ||
				slices.Contains(calls[slices.Index(calls, reply):], hold) {
				t.Fatalf("the give-up was posted before a hold of the Send it ends: %s", heldCallsString(calls))
			}
			if n := userWritesIn(r.recorded()); n != 3 {
				t.Fatalf("the bridge wrote Claude Code %d lines of dispatch-f, want three:\n%s", n, claudeRead(r.recorded()))
			}
		})
	}
}

// A person's Send of claude-envoy 7.3.0 to 10.0.6, whose line takes no receipts, is reported held
// under its message from its handover on (awaiting_take), and undecided_input once its line is
// undecided before the transcript shows a hook's removal of it, which Dispatch shows as "Held: …
// may run it twice"; the bridge then hands the line over again itself under a row id of its own,
// where it runs. The take of that offer clears the hold in Dispatch once the take is durable, so
// the person's card reads "Delivered to …'s conversation" for a Send that ran, and the session's
// held count returns to 0. A bridge that retires the hold at the removal clears nothing at the take,
// and the card keeps its held line until a reply, a Stop or the next bridge start.
func TestTheTakeOfAnOlderSendHandedOverAgainClearsTheHoldReportedBeforeItsDrop(t *testing.T) {
	const script = "cancelscript once,queued,started,init,removed:dropped_by_hook,completed,assistant,result:other:1"
	for _, plugin := range olderSendLines {
		t.Run(plugin.name, func(t *testing.T) {
			held := &fakeHeld{}
			r := cancelRig(t, &stopClock{}, func(cfg *Config) { cfg.Held = held })
			inbox := r.dialInbox()
			inbox.writeLine(plugin.line("dispatch-f", script))
			if got := inbox.lineFor("the answer of dispatch-f"); got.OK || got.Error != errHeldLine.Error() {
				t.Fatalf("dispatch-f got %+v, want refused plainly while held; the bridge logged:\n%s", got, r.log)
			}
			row := unannouncedRow(t, r, "dispatch-f")
			awaiting := heldCall{method: "Message", message: "dispatch-f", reason: HeldAwaitingTake}
			hold := heldCall{method: "Message", message: "dispatch-f", reason: HeldUndecidedInput}
			cleared := heldCall{method: "Message", message: "dispatch-f", reason: HeldNone}
			if !testwait.Holds(5*time.Second, 5*time.Millisecond, func() bool { return slices.Contains(held.taken(), cleared) }) {
				t.Fatalf("the bridge never cleared the hold of dispatch-f, which ran under row %s, so its card keeps its held line; it reported:\n%s\nthe bridge logged:\n%s", row, heldCallsString(held.taken()), r.log)
			}
			if r.journalHolds(JournalTake, heldTag("dispatch-f")) == nil {
				t.Fatalf("the hold of dispatch-f was cleared before its take was durable:\n%+v", r.journal())
			}
			calls := held.taken()
			reports := slices.DeleteFunc(slices.Clone(calls), func(c heldCall) bool { return c.method != "Message" })
			if reports[0] != awaiting || !slices.Contains(reports, hold) || slices.Index(reports, cleared) != len(reports)-1 {
				t.Fatalf("want dispatch-f held awaiting_take from its handover, then undecided_input, and that hold cleared last; it reported:\n%s", heldCallsString(calls))
			}
			lastSession := func() heldCall {
				sessions := slices.DeleteFunc(held.taken(), func(c heldCall) bool { return c.method != "Session" })
				return sessions[len(sessions)-1]
			}
			if !testwait.Holds(5*time.Second, 5*time.Millisecond, func() bool { return lastSession() == heldCall{method: "Session", count: 0, reason: HeldNone} }) {
				t.Fatalf("the session's held count did not return to 0: %s", heldCallsString(held.taken()))
			}
			ranOnceUnder(t, r, heldTag("dispatch-f"), row)
		})
	}
}

// A Claude Code that reports no lifecycle states shows a hook's removal of a line from its queue
// only in its transcript, which the read after the line's step finds. A person's Send of
// claude-envoy 7.3.0 to 10.0.6 whose line a hook so removes at its first offer, while the line
// waits for its answer, goes to Claude Code again under a row id of the bridge's own with no
// announcement, runs once there and is answered taken; the removal counts once toward the Send's
// give-up. Where a hook removes the line at every offer, the third removal gives the Send up: only
// then is the line answered, not taken, naming the hook's drop, and the bridge posts the hook's
// error reply once. A bridge that answers the line not taken at the read, naming no drop and
// counting nothing, has that client bring the Send back as a card, which runs as an Envoy card,
// and never gives it up.
func TestAnOlderPluginsLineAHookRemovesOnAClaudeCodeWithNoLifecycleStatesGoesAgainWithItsAnswerOwed(t *testing.T) {
	const removal = "init,removed:dropped_by_hook,assistant,result:none:1"
	for _, plugin := range olderSendLines {
		for _, row := range []struct {
			name, script string
			every        bool
		}{
			{name: "at its first offer", script: "cancelscript once:init:self;echo;assistant;result:self:1," + removal},
			{name: "at every offer", script: "cancelscript " + removal, every: true},
		} {
			t.Run(plugin.name+", "+row.name, func(t *testing.T) {
				held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}
				r := startRigWith(t, slices.Concat(noLifecycle, readAhead), &stopClock{}, func(cfg *Config) {
					answerVersion(t, cfg, preLifecycleVersion)
					cfg.Held = held
				}, "-p", "--resume", sessionID)
				inbox := r.dialInbox()
				inbox.writeLine(plugin.line(releasedCardMessage, row.script))
				got := inbox.lineFor("the line's answer")
				attempt := heldTag(releasedCardMessage)
				recorded := r.recorded()
				if row.every {
					if got.OK || got.Error != errNotTaken.Error() || got.Drop != droppedByHook || userWritesIn(recorded) != 3 || writesIn(recorded, attempt) != 1 {
						t.Fatalf("the line got %+v after %d offers, want not taken naming the hook's drop after three, the last two under rows of the bridge's own; the bridge logged:\n%s\nClaude Code read:\n%s",
							got, userWritesIn(recorded), r.log, claudeRead(recorded))
					}
					unannouncedRow(t, r, releasedCardMessage)
					givenUpOnce(t, held, heldCall{method: "GivenUpReply", message: releasedCardMessage, why: droppedByHook})
					return
				}
				if got.ID != releasedCardMessage || !got.OK {
					t.Fatalf("the line got %+v, want taken once it ran under a row of the bridge's own; the bridge logged:\n%s", got, r.log)
				}
				again := unannouncedRow(t, r, releasedCardMessage)
				ranOnceUnder(t, r, attempt, again)
				sameMessageUnder(t, r, attempt, again)
				if n := userWritesIn(r.recorded()); n != 2 {
					t.Fatalf("the bridge wrote Claude Code %d lines, want the line and its second offer:\n%s", n, claudeRead(r.recorded()))
				}
				if refused := r.journalHolds(JournalRefused, attempt); refused == nil || refused.Count != 1 || refused.Drop != droppedByHook {
					t.Fatalf("the journal holds the Send's drop as %+v, want the hook's drop counted once", refused)
				}
				noGiveUp(t, held, "the Send ran at its second offer")
			})
		}
	}
}

// A claude-envoy 7.3.0 Send G saved behind an undecided Send F is reported held behind_undecided,
// then awaiting_take once F is taken, and goes to Claude Code. F is one a Claude Code of unknown
// version reporting no lifecycle state ended its step on without echoing or writing it, which the
// read after that step left undecided, before its bound, and which its echo takes once Claude Code
// goes on (quietScript). G's card, which that client sends while G runs, waits on G's line,
// answered as G's attempt is (answeredAsCard). A prompt_check result drops G's line, and the bridge
// hands the line over again itself under a row id of its own, where it runs: the card waits for
// that offer as the line does, is answered taken once the offer is taken, and is never written, and
// that take clears G's hold in Dispatch. A bridge that answers the waiting card not taken at the
// drop has that client bring the card again, and the card's answer removes G's hold, so the take
// clears nothing and the person's card of G keeps its waiting line for a Send that ran.
func TestACardWaitingOnAnOlderSendsLineWaitsForTheLinesNextOfferAndLeavesItsHold(t *testing.T) {
	const gScript = "cancelscript once:init:self;echo;assistant;result:self:1,init:self,gate:card,result:self:0:pc"
	held, clock := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}, &advanceClock{}
	r := quietRig(t, clock, func(cfg *Config) { cfg.Held = held })
	f, g := heldTag(releasedCardMessage), heldTag(releasedLaterMessage)
	chain := r.dialInbox()
	chain.writeLine(releasedSendLine(releasedCardMessage, quietScript))
	within(t, r, "Claude Code to read F", func() bool { return r.writes(f) == 1 })
	r.release("ends")
	chain.plainlyRefused(releasedCardMessage)
	chain.writeLine(releasedSendLine(releasedLaterMessage, gScript))
	chain.plainlyRefused(releasedLaterMessage)
	behind := heldCall{method: "Message", message: releasedLaterMessage, reason: HeldBehindUndecided}
	within(t, r, "G reported held behind F", func() bool { return slices.Contains(held.taken(), behind) })
	awaiting := heldCall{method: "Message", message: releasedLaterMessage, reason: HeldAwaitingTake}
	r.release("thaw")
	within(t, r, "G reported awaiting its take", func() bool { return slices.Contains(held.taken(), awaiting) })
	within(t, r, "Claude Code to read G", func() bool { return r.writes(g) == 1 })
	cards := r.dialInbox()
	cards.writeLine(releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedLaterMessage, "say the card must not run")))
	within(t, r, "G's card to wait on G's line", func() bool {
		return strings.Contains(r.log.String(), "Envoy delivery "+releasedCardEvent+" is a card of Dispatch message "+releasedLaterMessage+", whose attempt "+g+" the bridge holds")
	})
	r.release("card")
	row := unannouncedRow(t, r, releasedLaterMessage)
	// The card's answer and G's hold are checked apart, so a bridge that fails both shows each.
	if got := cards.lineFor("the card's answer"); got.ID != releasedCardEvent || !got.OK {
		t.Errorf("G's card got %+v, want taken once G's line ran under row %s; the bridge logged:\n%s", got, row, r.log)
	}
	cleared := heldCall{method: "Message", message: releasedLaterMessage, reason: HeldNone}
	if !testwait.Holds(5*time.Second, 5*time.Millisecond, func() bool { return slices.Contains(held.taken(), cleared) }) {
		t.Fatalf("the bridge never cleared the hold of G, which ran under row %s; it reported:\n%s", row, heldCallsString(held.taken()))
	}
	if calls := held.taken(); slices.Index(calls, cleared) < slices.Index(calls, awaiting) {
		t.Fatalf("G's hold was cleared before it was reported awaiting its take:\n%s", heldCallsString(calls))
	}
	ranOnceUnder(t, r, g, row)
	if n := writesIn(r.recorded(), heldTag(releasedCardEvent)); n != 0 {
		t.Fatalf("the bridge wrote G's card to Claude Code %d times:\n%s", n, claudeRead(r.recorded()))
	}
}

// A stop's cancel that Claude Code answers cancelled drops a frame for good, but each such drop
// follows a person's Stop, so it counts toward no give-up. Here a claude-envoy 7.3.0 Send F goes
// back to the queue from a stop that did not take, and then goes to Claude Code under a row id of
// the bridge's own; a prompt_check result drops it there and at each later offer, which the bridge
// makes itself under a new row id while F's line waits for its answer. The third prompt_check drop
// is the third that counts, so F's line is answered then, at its fourth offer, not taken at its
// prompt check, and the bridge posts the prompt_check's error reply once. A bridge that counts the
// stop's cancel gives the Send up a drop early; one that counts nothing never posts the reply.
func TestAStopsCancelOfAnOlderPluginsSendCountsTowardNoGiveUp(t *testing.T) {
	const lineScript = "cancelscript again:queued;started;init;result:self:0:pc;cancelled,queued,init,line:F-queued,cancel:true,waitinterrupt,gate:no-result,aborted"
	clock := &stopClock{}
	held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}
	r := cancelRig(t, clock, func(cfg *Config) { cfg.Held = held })
	_, turn, fc := queueBehindOwnTurn(t, r, releasedSendLine(cancelF, lineScript))
	stopGivesBack(t, r, clock, turn, []string{"no-result"})
	unannouncedRow(t, r, cancelF)
	got := fc.lineFor("F's answer")
	// E, the bridge's own turn, is the one other line Claude Code read.
	if offers := userWritesIn(r.recorded()) - 1; got.OK || got.Error != errNotTaken.Error() || got.Drop != droppedAtPromptCheck || offers != 4 {
		t.Fatalf("F got %+v after %d offers, want not taken at its prompt check after four; the bridge logged:\n%s\nClaude Code read:\n%s", got, offers, r.log, claudeRead(r.recorded()))
	}
	givenUpOnce(t, held, heldCall{method: "GivenUpReply", message: cancelF, why: droppedAtPromptCheck})
}

// A restart hands no frame over again whose Send the journal holds given up, though the capture's
// witness that no model response reached Claude Code after its handover would replay it on complete
// context loss (replayBar): claude-envoy 7.3.0's line of the Send, and its card, whose own attempt
// the journal counts with the Send's, also where a later frame of the Send took the count to three
// after the card's own count. The restart posts the give-up's error reply once, as a bridge that
// crashed before it reached Dispatch left it, and answers the line the client offers again
// refused, given up. A bridge that reads no count at the restart hands the frame over once more,
// though the person was told the Send never ran.
func TestARestartHandsAGivenUpOlderSendOverNoMore(t *testing.T) {
	start := JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}
	given := func(a JournalAttempt) []JournalRecord {
		var records []JournalRecord
		for count := 1; count <= 3; count++ {
			records = append(records, JournalRecord{Kind: JournalRefused, ID: a.ID, UUID: a.UUID, DispatchMessageID: dispatchUUID, Count: count, Drop: droppedByHook})
		}
		return records
	}
	line, err := userLine("say the given-up Send runs", nil, dispatchUUID)
	if err != nil {
		t.Fatal(err)
	}
	cardUUID := heldTag(releasedCardEvent)
	cardLine, err := userLine(releasedCard(releasedCardEvent, dispatchUUID, "say the given-up Send runs"), nil, cardUUID)
	if err != nil {
		t.Fatal(err)
	}
	own := JournalAttempt{ID: dispatchUUID, UUID: dispatchUUID}
	for _, row := range []struct {
		name    string
		attempt string
		seed    []JournalRecord
	}{
		{name: "its line", attempt: dispatchUUID, seed: append([]JournalRecord{start,
			{Kind: JournalHandover, ID: dispatchUUID, UUID: dispatchUUID, DispatchMessageID: dispatchUUID, Line: line, CaptureID: "capture"}}, given(own)...)},
		{name: "its card", attempt: cardUUID, seed: append(append([]JournalRecord{start,
			{Kind: JournalHandover, ID: releasedCardEvent, UUID: cardUUID, Line: cardLine, CaptureID: "capture"}},
			given(JournalAttempt{ID: releasedCardEvent, UUID: cardUUID})...), given(own)...)},
		{name: "its card, counted before the Send's last drop", attempt: cardUUID, seed: append([]JournalRecord{start,
			{Kind: JournalHandover, ID: releasedCardEvent, UUID: cardUUID, Line: cardLine, CaptureID: "capture"},
			given(JournalAttempt{ID: releasedCardEvent, UUID: cardUUID})[0]}, given(own)...)},
	} {
		t.Run(row.name, func(t *testing.T) {
			held := &fakeHeld{}
			r := heldRig(t, held, &journalFiles{}, nil, row.seed, nil)
			within(t, r, "the restart to decide the given-up attempt", func() bool {
				return userWritesIn(r.recorded()) != 0 || strings.Contains(r.log.String(), "the restart hands attempt "+row.attempt+" over no more")
			})
			if n := userWritesIn(r.recorded()); n != 0 {
				t.Fatalf("the restart handed the given-up frame over %d times; the bridge logged:\n%s", n, r.log)
			}
			givenUpOnce(t, held, heldCall{method: "GivenUpReply", message: dispatchUUID, why: droppedByHook})
			inbox := r.dialInbox()
			inbox.writeLine(releasedSendLine(dispatchUUID, "say the given-up Send runs"))
			if got := inbox.lineFor("the line's answer"); got.OK || got.Error != givenUpError(legacyRelayAttemptsBeforeFailed).Error() {
				t.Fatalf("the given-up Send's line got %+v, want refused, given up; the bridge logged:\n%s", got, r.log)
			}
			r.quiet()
			if n := userWritesIn(r.recorded()); n != 0 {
				t.Fatalf("the bridge wrote the given-up Send %d times; the bridge logged:\n%s", n, r.log)
			}
		})
	}
}

// The line of claude-envoy 7.3.0 to 10.0.6 of a person's Send that a restart hands over once more
// on complete context loss (replayBar), its Send dropped twice before the restart, is that client's
// line still: a hook's removal of it is the Send's third drop, so the bridge gives the Send up
// there, posts the hook's error reply once and hands the line over no more. A bridge that counts no
// drop of a frame a restart handed over hands the line over again at every removal and never posts
// the reply.
func TestAnOlderSendARestartHandsOverAgainCountsTowardItsGiveUp(t *testing.T) {
	const script = "cancelscript queued,started,init,removed:dropped_by_hook,completed,assistant,result:other:1"
	line, err := userLine(script, nil, dispatchUUID)
	if err != nil {
		t.Fatal(err)
	}
	seed := []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion},
		{Kind: JournalHandover, ID: dispatchUUID, UUID: dispatchUUID, DispatchMessageID: dispatchUUID, Line: line, CaptureID: "capture"}}
	for count := 1; count <= 2; count++ {
		seed = append(seed, JournalRecord{Kind: JournalRefused, ID: dispatchUUID, UUID: dispatchUUID, DispatchMessageID: dispatchUUID, Count: count, Drop: droppedByHook})
	}
	held := &fakeHeld{}
	r := heldRig(t, held, &journalFiles{}, nil, seed, nil)
	r.logged("the restart hands attempt " + dispatchUUID + " over once more")
	givenUpOnce(t, held, heldCall{method: "GivenUpReply", message: dispatchUUID, why: droppedByHook})
	if n := userWritesIn(r.recorded()); n != 1 {
		t.Fatalf("the bridge wrote the Send %d times, want the restart's once:\n%s", n, claudeRead(r.recorded()))
	}
}

// A restart reports claude-envoy 7.3.0's card of a person's Send, which a bridge held undecided
// under the message its envelope names, by that message again, though the card's handover names
// none: the restart reads the message off the card's saved line. So the take the restart decides
// from the card's row, at its own read or at a later one after that read failed, clears that hold
// in Dispatch once the take is durable. A bridge that reads no message off the line reports nothing
// under it, so the person's card keeps "Held: … may run it twice" after its take.
func TestARestartClearsAnOlderCardsHoldUnderItsMessage(t *testing.T) {
	cardUUID := heldTag(releasedCardEvent)
	cardLine, err := userLine(releasedCard(releasedCardEvent, releasedCardMessage, "say it"), nil, cardUUID)
	if err != nil {
		t.Fatal(err)
	}
	seed := []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion},
		{Kind: JournalHandover, ID: releasedCardEvent, UUID: cardUUID, Line: cardLine, CaptureID: "capture"},
		{Kind: JournalUndecided, ID: releasedCardEvent, UUID: cardUUID}}
	for _, row := range []struct {
		name      string
		failFirst bool
		reason    HeldReason
	}{
		{name: "the restart's read finds its row", reason: HeldRecordUnsaved},
		{name: "a later read finds its row", failFirst: true, reason: HeldUndecidedInput},
	} {
		t.Run(row.name, func(t *testing.T) {
			var unreadable string
			clock, held := &stopClock{}, &fakeHeld{}
			r := heldRig(t, held, &journalFiles{}, clock, seed, func(config string) {
				writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), nativeRow(cardUUID))
				if !row.failFirst {
					return
				}
				// A directory where the transcript file goes fails every read of it.
				unreadable = filepath.Join(config, "projects", "unreadable")
				if err := os.MkdirAll(filepath.Join(unreadable, sessionID+".jsonl"), 0o700); err != nil {
					t.Fatal(err)
				}
			})
			r.reported(held, heldCall{method: "Message", message: releasedCardMessage, reason: row.reason})
			if row.failFirst {
				r.owedWait(1, rereadDelay)
				if err := os.RemoveAll(unreadable); err != nil {
					t.Fatal(err)
				}
				clock.raise(rereadDelay)
				r.owedReadEnds(1, false)
			}
			calls := r.reported(held, heldCall{method: "Message", message: releasedCardMessage, reason: HeldNone})
			if record := r.journalHolds(JournalDecided, cardUUID); record == nil || record.Outcome != JournalOutcomeTaken {
				t.Fatalf("the hold was cleared with no durable take: %+v; the reporter took:\n%s", record, heldCallsString(calls))
			}
			if n := userWritesIn(r.recorded()); n != 0 {
				t.Fatalf("the restart handed the taken card over %d times; the bridge logged:\n%s", n, r.log)
			}
		})
	}
}
