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

func noGiveUp(t *testing.T, held *fakeHeld, why string) {
	t.Helper()
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool {
		return slices.ContainsFunc(held.taken(), func(c heldCall) bool { return c.method == "GivenUpReply" })
	}) {
		t.Fatalf("%s, but the bridge posted a give-up: %+v", why, held.taken())
	}
}

var olderSendDrops = []struct{ name, steps, drop string }{
	{name: "a prompt_check result", steps: "queued,started,init,result:self:0:pc,cancelled", drop: droppedAtPromptCheck},
	{name: "a hook's block at its turn's start", steps: "queued,started,init:self,blocked,result:self:0,completed", drop: droppedByHook},
}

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

func TestAStopsCancelOfAnOlderPluginsSendCountsTowardNoGiveUp(t *testing.T) {
	const lineScript = "cancelscript again:queued;started;init;result:self:0:pc;cancelled,queued,init,line:F-queued,cancel:true,waitinterrupt,gate:no-result,aborted"
	clock := &stopClock{}
	held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}
	r := cancelRig(t, clock, func(cfg *Config) { cfg.Held = held })
	_, turn, fc := queueBehindOwnTurn(t, r, releasedSendLine(cancelF, lineScript))
	stopGivesBack(t, r, clock, turn, []string{"no-result"})
	unannouncedRow(t, r, cancelF)
	got := fc.lineFor("F's answer")
	if offers := userWritesIn(r.recorded()) - 1; got.OK || got.Error != errNotTaken.Error() || got.Drop != droppedAtPromptCheck || offers != 4 {
		t.Fatalf("F got %+v after %d offers, want not taken at its prompt check after four; the bridge logged:\n%s\nClaude Code read:\n%s", got, offers, r.log, claudeRead(r.recorded()))
	}
	givenUpOnce(t, held, heldCall{method: "GivenUpReply", message: cancelF, why: droppedAtPromptCheck})
}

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
