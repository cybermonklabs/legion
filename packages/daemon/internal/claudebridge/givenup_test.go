package claudebridge

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// olderSendLines are the inbox lines claude-envoy 7.3.0 and 9.0.x write for a person's Send of
// Dispatch message message: {id, content, message}, with no uuid, no take_receipts and no
// rehand_uuid, 9.0.x's here with a picture.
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

// A person's Send of a claude-envoy that marks no line rehand_uuid, 7.3.0 or 9.0.x, that Claude
// Code drops at every offer, by a prompt_check result or a hook's block at its turn's start, is
// answered not taken naming the drop, and its client, which recorded the Send handled, brings the
// frame again as a card. The line and its cards are one frame, so the card's second offer, which
// goes under a row id of the bridge's own, is the third drop: the bridge gives the Send up there and
// posts that drop's error reply to Dispatch once (GivenUpReply), which replaces "Delivered" with
// the failure, and answers a later copy of the card, which the relay keeps sending after its own
// give-up, refused, unwritten (errGivenUp). A head that counts nothing posts nothing, so the card
// keeps "Delivered", and writes every copy to Claude Code again.
func TestAnOlderPluginsSendDroppedAtEveryOfferIsGivenUpAtItsThirdDrop(t *testing.T) {
	for _, plugin := range olderSendLines {
		for _, drop := range []struct{ name, script, drop string }{
			{name: "a prompt_check result", script: "cancelscript queued,started,init,result:self:0:pc,cancelled", drop: droppedAtPromptCheck},
			{name: "a hook's block at its turn's start", script: "cancelscript queued,started,init:self,blocked,result:self:0,completed", drop: droppedByHook},
		} {
			t.Run(plugin.name+", "+drop.name, func(t *testing.T) {
				held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}
				r := cancelRig(t, &stopClock{}, func(cfg *Config) { cfg.Held = held })
				inbox := r.dialInbox()
				card := releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, releasedCardMessage, drop.script))
				for offer, line := range []map[string]any{plugin.line(releasedCardMessage, drop.script), card, card} {
					if offer == 2 {
						noGiveUp(t, held, "two drops gave the Send up")
					}
					inbox.writeLine(line)
					if got := inbox.lineFor("the offer's answer"); got.OK || got.Error != errNotTaken.Error() || got.Drop != drop.drop {
						t.Fatalf("offer %d got %+v, want not taken naming the drop %q; the bridge logged:\n%s", offer+1, got, drop.drop, r.log)
					}
				}
				givenUpOnce(t, held, heldCall{method: "GivenUpReply", message: releasedCardMessage, why: drop.drop})
				inbox.writeLine(card)
				if got := inbox.lineFor("the answer of the card's copy after the give-up"); got.OK || got.Error != errGivenUp.Error() {
					t.Fatalf("the card's copy after the give-up got %+v, want refused, given up; the bridge logged:\n%s", got, r.log)
				}
				if n := userWritesIn(r.recorded()); n != 3 {
					t.Fatalf("the bridge wrote Claude Code %d lines, want the line and the card twice:\n%s", n, claudeRead(r.recorded()))
				}
			})
		}
	}
}

// A person's Send of claude-envoy 7.3.0 or 9.0.x whose frame a hook removes from Claude Code's
// queue at every offer is undecided before the transcript shows the removal: its line is refused
// plainly, its hold reported under its message (undecided_input, which Dispatch shows as "Held:
// … may run it twice"), and the bridge hands it over once more itself at each removal. At the
// third it gives the Send up and posts the hook's error reply once, after every hold it reported,
// so Dispatch settles the attempt failed and clears that held line. A head that posts nothing leaves
// the held line standing.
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

// A stop's cancel that Claude Code answers cancelled drops a frame for good, but each such drop
// follows a person's Stop, so it counts toward no give-up. Here a claude-envoy 7.3.0 Send F goes
// back to the queue from a stop that did not take, and then goes to Claude Code under a row id of
// the bridge's own; a prompt_check result drops it there and its card at the next offer: two drops
// that count and the stop's, and the Send is not given up. The card's next offer drops it a third
// time that counts, and the bridge gives it up then and posts the prompt_check's error reply once.
// A head that counts the stop's cancel gives the Send up a drop early; one that counts nothing
// never posts the reply.
func TestAStopsCancelOfAnOlderPluginsSendCountsTowardNoGiveUp(t *testing.T) {
	const (
		lineScript = "cancelscript once:queued;started;init;result:self:0:pc;cancelled,queued,init,line:F-queued,cancel:true,waitinterrupt,gate:no-result,aborted"
		cardScript = "cancelscript queued,started,init,result:self:0:pc,cancelled"
	)
	clock := &stopClock{}
	held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}
	r := cancelRig(t, clock, func(cfg *Config) { cfg.Held = held })
	_, turn, fc := queueBehindOwnTurn(t, r, releasedSendLine(cancelF, lineScript))
	stopGivesBack(t, r, clock, turn, []string{"no-result"})
	unannouncedRow(t, r, cancelF)
	if got := fc.lineFor("F's answer"); got.OK || got.Error != errNotTaken.Error() || got.Drop != droppedAtPromptCheck {
		t.Fatalf("F got %+v, want not taken at its prompt check; the bridge logged:\n%s", got, r.log)
	}
	card := releasedCardLine(releasedCardEvent, releasedCard(releasedCardEvent, cancelF, cardScript))
	for offer := 1; offer <= 2; offer++ {
		if offer == 2 {
			noGiveUp(t, held, "a stop's cancel and two prompt_check drops")
		}
		fc.writeLine(card)
		if got := fc.lineFor("the card's answer"); got.OK || got.Error != errNotTaken.Error() || got.Drop != droppedAtPromptCheck {
			t.Fatalf("the card's offer %d got %+v, want not taken at its prompt check; the bridge logged:\n%s", offer, got, r.log)
		}
	}
	givenUpOnce(t, held, heldCall{method: "GivenUpReply", message: cancelF, why: droppedAtPromptCheck})
}

// A restart hands no frame over again whose Send the journal holds given up, though the capture's
// witness that no model response reached Claude Code after its handover would replay it (C1):
// claude-envoy 7.3.0's line of the Send, and its card, whose own attempt the journal counts with the
// Send's, also where a later frame of the Send took the count to three after the card's own
// count. The restart posts the give-up's error reply once, as a bridge that crashed before it
// reached Dispatch left it, and answers the line the client offers again refused, given up. A head
// that reads no count at the restart hands the frame over once more, though the person was told
// the Send never ran.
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
			if got := inbox.lineFor("the line's answer"); got.OK || got.Error != errGivenUp.Error() {
				t.Fatalf("the given-up Send's line got %+v, want refused, given up; the bridge logged:\n%s", got, r.log)
			}
			r.quiet()
			if n := userWritesIn(r.recorded()); n != 0 {
				t.Fatalf("the bridge wrote the given-up Send %d times; the bridge logged:\n%s", n, r.log)
			}
		})
	}
}

// claude-envoy 7.3.0's line of a person's Send that a restart hands over once more (C1), its Send
// dropped twice before the restart, is that client's line still: a hook's removal of it is the
// Send's third drop, so the bridge gives the Send up there, posts the hook's error reply once and
// hands the line over no more. A head that counts no drop of a frame a restart handed over hands
// the line over again at every removal and never posts the reply.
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
// in Dispatch once the take is durable. A head that reads no message off the line reports nothing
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
				r.logged("a read of the restored transcript succeeded")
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
