package claudebridge

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// keptCardID, keptCardMessage and keptCardWords are a person's Send, S1 as its words name it, of a
// recorded upgrade: a claude-envoy 9.0.2 pane kept across the daemon's upgrade, its Claude Code
// killed with S1's request in flight. After the resume that plugin, which had written S1's attempt
// handled before it accepted it, sent S1 again as the card of Envoy event keptCardID, which names
// Dispatch message keptCardMessage only in its envelope. keptRowUUID is S1's own row, which the
// bridge before the upgrade, keeping no journal, had Claude Code write under a UUID of its own (row
// a8310757).
const (
	keptCardID      = "e17f23a3c03f93b31835fd081bfb3e8f"
	keptCardMessage = "db82e037-7258-4a90-91d6-3749bd80ca98"
	keptCardWords   = "Upgrade row case F, Send S1, taken and in flight when the pane's Claude Code is killed: reply with URFS1-b58e48d43f."
	keptRowUUID     = "a8310757-f9f2-42a3-9108-ab1b6aa11bfe"
)

// keptCardContent is that card's content, byte for byte as the recorded transcript holds it.
const keptCardContent = "envoy:\n  to: you (cd448465-bd31-4b07-8361-352578c6520d)\n  from: dispatch\n  at: \"2026-12-16T01:09:11Z\"\n  id: e17f23a3c03f93b31835fd081bfb3e8f\n  expects_reply: optional\n  reply_with:\n    command: dispatch message --body ... --in-reply-to db82e037-7258-4a90-91d6-3749bd80ca98\n  dispatch:\n    type: message.created\n    actor:\n      kind: user\n      id: upgrade-row\n      proven: true\n    payload:\n      id: db82e037-7258-4a90-91d6-3749bd80ca98\n      body: \"Upgrade row case F, Send S1, taken and in flight when the pane's Claude Code is killed: reply with URFS1-b58e48d43f.\""

// keptRow is S1's row, line 43 of the recorded transcript, byte for byte.
const keptRow = `{"parentUuid":"056fa16c-94b4-42a9-89b4-09ad2a90f6d3","isSidechain":false,"promptId":"33cdb2b5-2e5e-483b-82b2-3672df329526","type":"user","message":{"role":"user","content":[{"text":"Upgrade row case F, Send S1, taken and in flight when the pane's Claude Code is killed: reply with URFS1-b58e48d43f.","type":"text"}]},"uuid":"a8310757-f9f2-42a3-9108-ab1b6aa11bfe","timestamp":"2026-12-16T01:09:12.040Z","permissionMode":"bypassPermissions","promptSource":"sdk","turnOrigin":"sdk","turnPosition":{"promptIndex":0,"turnIndex":2},"userType":"external","entrypoint":"sdk-cli","cwd":"/work/tmp/ur.gLqDs7/case-F/state/workspaces/UPG-2","sessionId":"cd448465-bd31-4b07-8361-352578c6520d","version":"2.1.310","gitBranch":"HEAD"}` + "\n"

// keptCardOf is the card the same plugin writes of message, sent as Envoy event event, its
// payload's body line body.
func keptCardOf(event, message, body string) string {
	card := strings.ReplaceAll(keptCardContent, keptCardID, event)
	card = strings.ReplaceAll(card, keptCardMessage, message)
	head, _, _ := strings.Cut(card, "\n      body: ")
	return head + "\n      body: " + body
}

// keptRig is a bridge an upgrade relaunched a kept plugin's pane onto, at the first start after a
// bridge that kept no journal: no journal, the restored transcript rows, and held its reader of
// Dispatch.
func keptRig(t *testing.T, rows string, held HeldReporter) *rig {
	t.Helper()
	files := &journalFiles{}
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile, cfg.Held = files.open, held
		writeRestored(t, filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl"), rows)
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	return r
}

// dispatchBody is a fakeHeld's read of Dispatch's record of a message that shows nothing
// withdrawn and the message's body.
func dispatchBody(body string) func(message, envelope string) WithdrawalRead {
	return func(string, string) WithdrawalRead { return WithdrawalRead{Body: body} }
}

// reported waits for held to have taken the report of message's hold for reason.
func reported(r *rig, held *fakeHeld, message string, reason HeldReason) {
	r.t.Helper()
	want := heldCall{method: "Message", message: message, reason: reason}
	r.waitFor("the held report "+string(reason)+" of message "+message, func() bool { return slices.Contains(held.taken(), want) })
}

// keptNothingWritten fails r's test where Claude Code was written a user message, the card's or
// the Send's words among them.
func keptNothingWritten(r *rig) {
	r.t.Helper()
	r.quiet()
	if recorded := r.recorded(); userWritesIn(recorded) != 0 || strings.Contains(recorded, "URFS1-b58e48d43f") {
		r.t.Fatalf("Claude Code was written a user message:\n%s", recorded)
	}
}

// heldCallsOf is how many calls of method about message held took.
func heldCallsOf(held *fakeHeld, method, message string) int {
	n := 0
	for _, c := range held.taken() {
		if c.method == method && c.message == message {
			n++
		}
	}
	return n
}

// That upgrade, as it was recorded: a claude-envoy 9.0.2 pane is kept, and
// after the resume its plugin sends S1, which the bridge before the upgrade had already handed to
// Claude Code, as a card. The relaunched bridge, at the first start after that journal-less bridge,
// decides the card by the first-start rule: Dispatch's record, which it reads for the card anyway,
// gives S1's whole body, and the card its time (at), so S1's restored row holds the card's words.
// That row may be S1's or another input of those words, so the card is refused transcript_unread
// and never written, its refusal journaled as S1's own line's (heldTag). S1 is reported held
// undecided_input, and the bridge posts S1's cannot-tell reply to Dispatch, once, which that
// plugin never posts: the person reads that whether S1 arrived cannot be told, not that it was
// delivered. The plugin offers the card twice more, each refused the same way, and its relay then
// gives the card up with a notice that carries S1's words, which is answered withdrawn and never
// reaches Claude Code; no given-up reply goes over the cannot-tell reply. The body is Dispatch's,
// not the card's, which 9.0.2 cuts where it is long. A card the bridge cannot decide (Dispatch's
// record gives no body, or cannot be read) is held: not handed over, its message's attempt
// reported held undecided_input to Dispatch, so the person's card reads held, not delivered; the
// relay's notice that gives the card up is answered withdrawn and never reaches Claude Code, and
// the hold stays. A later read that gives the body decides the card as above. Of two kept cards of
// one text and one row, each is refused so, never written, and reported held, and each Send gets
// its cannot-tell reply. A rule that takes the card on S1's row answers it taken and posts
// nothing, and the person keeps reading S1 delivered from that plugin's early acceptance.
func TestAtAFirstStartAKeptPluginsCardIsDecidedByTheRestoredRowOfDispatchsBody(t *testing.T) {
	cannotTold := func(r *rig, held *fakeHeld, message string) {
		r.t.Helper()
		reported(r, held, message, HeldUndecidedInput)
		r.waitFor("the cannot-tell reply of message "+message, func() bool { return heldCallsOf(held, "CannotTellReply", message) > 0 })
	}
	t.Run("a card of a Send taken just before the kill", func(t *testing.T) {
		held := &fakeHeld{withdrawal: dispatchBody(keptCardWords)}
		r := keptRig(t, keptRow, held)
		for range 3 {
			cards := r.dialInbox()
			cards.writeLine(releasedCardLine(keptCardID, keptCardContent))
			cards.refusedAs(keptCardID, codeTranscriptUnread)
		}
		refusal := r.journalHolds(JournalWordsMatched, heldTag(keptCardMessage))
		if refusal == nil || refusal.ID != keptCardMessage || refusal.Row != keptRowUUID || refusal.DispatchMessageID != keptCardMessage {
			t.Fatalf("the journal's refusal of S1 is %+v, want S1's own line's naming row %s and S1's message; the bridge logged:\n%s", refusal, keptRowUUID, r.log)
		}
		if take := r.journalHolds(JournalTake, heldTag(keptCardMessage)); take != nil {
			t.Fatalf("the journal holds a take of S1: %+v", take)
		}
		cannotTold(r, held, keptCardMessage)
		notices := r.dialInbox()
		notices.writeLine(releasedNoticeLine(releasedNoticeID, releasedNotice(keptCardID, keptCardWords, wordsMatchedReason)))
		notices.withdrawnAnswer(releasedNoticeID)
		keptNothingWritten(r)
		if n, givenUp := heldCallsOf(held, "CannotTellReply", keptCardMessage), heldCallsOf(held, "GivenUpReply", keptCardMessage); n != 1 || givenUp != 0 {
			t.Fatalf("the bridge asked for %d cannot-tell replies and %d given-up replies of S1, want one and none:\n%s", n, givenUp, heldCallsString(held.taken()))
		}
		if slices.Contains(held.taken(), heldCall{method: "Message", message: keptCardMessage, reason: HeldNone}) {
			t.Fatalf("the hold of S1 was cleared though nothing decided it:\n%s", heldCallsString(held.taken()))
		}
	})
	t.Run("a card whose own body is cut", func(t *testing.T) {
		held := &fakeHeld{withdrawal: dispatchBody(keptCardWords)}
		r := keptRig(t, keptRow, held)
		cards := r.dialInbox()
		cards.writeLine(releasedCardLine(keptCardID, keptCardOf(keptCardID, keptCardMessage,
			`"Upgrade row case F, Send S1, taken and in flight when the pane's Claude Code is killed: reply with URFS1-b58…"`+"\n      body_truncated: true")))
		cards.refusedAs(keptCardID, codeTranscriptUnread)
		cannotTold(r, held, keptCardMessage)
		keptNothingWritten(r)
	})
	t.Run("a card of a message whose record gives no body", func(t *testing.T) {
		held := &fakeHeld{withdrawal: dispatchBody("")}
		r := keptRig(t, keptRow, held)
		cards := r.dialInbox()
		cards.writeLine(releasedCardLine(keptCardID, keptCardContent))
		refusal := cards.plainlyRefused(keptCardID)
		reported(r, held, keptCardMessage, HeldUndecidedInput)
		notices := r.dialInbox()
		notices.writeLine(releasedNoticeLine(releasedNoticeID, releasedNotice(keptCardID, keptCardWords, refusal)))
		notices.withdrawnAnswer(releasedNoticeID)
		keptNothingWritten(r)
		if slices.Contains(held.taken(), heldCall{method: "Message", message: keptCardMessage, reason: HeldNone}) {
			t.Fatalf("the hold of S1 was cleared though nothing decided it:\n%s", heldCallsString(held.taken()))
		}
	})
	t.Run("a card whose read fails, then succeeds", func(t *testing.T) {
		var mu sync.Mutex
		reads := 0
		held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead {
			mu.Lock()
			defer mu.Unlock()
			if reads++; reads == 1 {
				return WithdrawalRead{Err: errors.New("Dispatch refused the read: 503")}
			}
			return WithdrawalRead{Body: keptCardWords}
		}}
		r := keptRig(t, keptRow, held)
		cards := r.dialInbox()
		cards.writeLine(releasedCardLine(keptCardID, keptCardContent))
		reported(r, held, keptCardMessage, HeldUndecidedInput)
		notices := r.dialInbox()
		notices.writeLine(releasedNoticeLine(releasedNoticeID, releasedNotice(keptCardID, keptCardWords, "the Legion inbox gave no answer")))
		notices.withdrawnAnswer(releasedNoticeID)
		cards.refusedAs(keptCardID, codeTranscriptUnread)
		cannotTold(r, held, keptCardMessage)
		keptNothingWritten(r)
	})
	t.Run("two kept cards of one text, one row", func(t *testing.T) {
		const otherEvent, otherMessage = "f28e34b4d14fa4c42946ae192cfc4f90", "7c1e5a90-1b2c-4d3e-8f40-5a6b7c8d9e01"
		held := &fakeHeld{withdrawal: dispatchBody(keptCardWords)}
		r := keptRig(t, keptRow, held)
		first := r.dialInbox()
		first.writeLine(releasedCardLine(keptCardID, keptCardContent))
		first.refusedAs(keptCardID, codeTranscriptUnread)
		second := r.dialInbox()
		second.writeLine(releasedCardLine(otherEvent, keptCardOf(otherEvent, otherMessage, `"`+keptCardWords+`"`)))
		second.refusedAs(otherEvent, codeTranscriptUnread)
		cannotTold(r, held, keptCardMessage)
		cannotTold(r, held, otherMessage)
		keptNothingWritten(r)
	})
	t.Run("the cannot-tell reply on Dispatch's reply route", func(t *testing.T) {
		var mu sync.Mutex
		var replies []string
		dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			body, _ := io.ReadAll(req.Body)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case req.Method == http.MethodPost && req.URL.Path == "/api/v1/messages/"+keptCardMessage+"/reply":
				replies = append(replies, string(body))
				_, _ = io.WriteString(w, `{"attempt":1,"state":"sent","reply_reason":"transcript_unread"}`)
			case req.Method == http.MethodPost:
				w.WriteHeader(http.StatusNoContent)
			case req.URL.Path == "/api/v2/messages/"+keptCardMessage && req.URL.Query().Get("session") == sessionID:
				attempt := map[string]any{"attempt": 1, "session_id": sessionID, "envelope_id": keptCardID, "state": "sent",
					"accepted_at": "2026-12-16T01:09:11.802Z", "accepted_as": "user_turn"}
				if len(replies) > 0 {
					attempt["reply_reason"] = "transcript_unread"
				}
				thread, _ := json.Marshal(map[string]any{"id": keptCardMessage, "body": keptCardWords, "replies": []any{}, "deliveries": []any{attempt}})
				_, _ = w.Write(thread)
			default:
				http.Error(w, `{"code":"NOT_FOUND"}`, http.StatusNotFound)
			}
		}))
		t.Cleanup(dispatch.Close)
		files := &journalFiles{}
		r := startRigWith(t, readAhead, nil, func(cfg *Config) {
			cfg.journalFile = files.open
			cfg.Held = NewHeldReporter(HeldReporterConfig{DispatchURL: dispatch.URL, SessionID: sessionID, HTTP: dispatch.Client(), Log: log.New(cfg.Log, "", 0)})
			writeRestored(t, filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl"), keptRow)
		}, "-p", "--resume", sessionID)
		t.Cleanup(func() { freeHeldSyncs(files) })
		for range 2 {
			cards := r.dialInbox()
			cards.writeLine(releasedCardLine(keptCardID, keptCardContent))
			cards.refusedAs(keptCardID, codeTranscriptUnread)
		}
		r.logged("posted to Dispatch that whether Claude Code took attempt 1 of Dispatch message " + keptCardMessage + " cannot be told")
		keptNothingWritten(r)
		mu.Lock()
		defer mu.Unlock()
		if len(replies) != 1 || replies[0] != `{"actor":{"id":"`+sessionID+`","kind":"session"},"attempt":1,"error":"`+cannotTellReply+`","reason":"transcript_unread"}` {
			t.Fatalf("Dispatch's reply route took %q, want S1's cannot-tell reply once, with reason transcript_unread", replies)
		}
	})
}

// The kept card of that first start, refused by the first-start rule while the journal cannot
// record the refusal: until the refusal is durable the card is not answered and the cannot-tell
// reply waits, so only a hold keeps the person from reading S1 delivered from that plugin's early
// acceptance. S1 is reported held within the hold's bound of the card's arrival, while the
// refusal still waits.
func TestAKeptCardRefusedByTheFirstStartRuleIsHeldWhileItsRefusalWaits(t *testing.T) {
	held, files := &fakeHeld{withdrawal: dispatchBody(keptCardWords)}, &journalFiles{}
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile, cfg.Held = files.open, held
		writeRestored(t, filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl"), keptRow)
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	cards := r.dialInbox()
	files.holdSyncs(t)
	cards.writeLine(releasedCardLine(keptCardID, keptCardContent))
	refusal := heldTag(keptCardMessage)
	var waiting journalHeld
	for i := 0; ; i++ {
		if i == 20 {
			t.Fatalf("no sync of the card's refusal came in 20 syncs; the journal holds %v", journalKinds(r.journal()))
		}
		sync := heldSync(t, files, "the next sync of the journal")
		if r.journalHolds(JournalWordsMatched, refusal) != nil {
			waiting = sync
			break
		}
		sync.free()
	}
	r.waitFor("a hold of S1 while its refusal waits", func() bool {
		return slices.ContainsFunc(held.taken(), func(c heldCall) bool {
			return c.method == "Message" && c.message == keptCardMessage && c.reason != HeldNone
		})
	})
	if heldCallsOf(held, "CannotTellReply", keptCardMessage) != 0 {
		t.Fatalf("the cannot-tell reply of S1 was asked for before its refusal was durable:\n%s", heldCallsString(held.taken()))
	}
	cards.noAnswer()
	waiting.free()
}

// The kept card of that first start, refused by the first-start rule while the journal already
// cannot record: S1 is held undecided_input, a Send the rule cannot tell taken or not, and stays so
// once the refusal is durable, when the card is answered transcript_unread and S1's cannot-tell
// reply goes out. A bridge that ends the outage's hold of a refusal by clearing whatever holds its
// Send clears S1's hold there, and the person reads S1 delivered from its plugin's early acceptance.
func TestAKeptCardRefusedByTheFirstStartRuleDuringAJournalOutageKeepsItsSendHeld(t *testing.T) {
	held, files, clock := &fakeHeld{withdrawal: dispatchBody(keptCardWords)}, &journalFiles{}, &stopClock{}
	r := heldRig(t, held, files, clock, nil, func(config string) {
		writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), keptRow)
	})
	agent := r.dialInbox()
	agent.writeLine(map[string]any{"id": "agent", "uuid": "a1111111-1111-4111-8111-111111111111", "content": sendScript})
	agent.deliveryAnswer("agent", "", "")
	r.stepEnds()
	files.failSyncs(errors.New("the disk cannot sync"))
	unrecorded := r.dialInbox()
	unrecorded.writeLine(InboxDelivery{ID: "agent-2", UUID: "a2222222-2222-4222-8222-222222222222", Content: sendScript, TakeReceipts: true})
	if got, answered := unrecorded.answerWithin(10 * time.Second); !answered || got.ID != "agent-2" || got.Code != codeFrameUnrecorded {
		t.Fatalf("the agent's message sent while the journal cannot record got %+v (answered %t), want %s; the bridge logged:\n%s", got, answered, codeFrameUnrecorded, r.log)
	}
	cards := r.dialInbox()
	cards.writeLine(releasedCardLine(keptCardID, keptCardContent))
	reported(r, held, keptCardMessage, HeldUndecidedInput)
	cards.noAnswer()
	files.failSyncs(nil)
	clock.raise(rereadDelay)
	cards.refusedAs(keptCardID, codeTranscriptUnread)
	r.waitFor("the cannot-tell reply of S1", func() bool { return heldCallsOf(held, "CannotTellReply", keptCardMessage) > 0 })
	r.stepEnds()
	var last HeldReason
	for _, c := range held.taken() {
		if c.method == "Message" && c.message == keptCardMessage {
			last = c.reason
		}
	}
	if last != HeldUndecidedInput {
		t.Fatalf("S1's last hold is %q, want %q, which nothing decided:\n%s", last, HeldUndecidedInput, heldCallsString(held.taken()))
	}
}

// unreadKeptRig is keptRig with every read of the transcript failing, as a directory where a
// transcript file goes makes it fail, until the test calls the function it answers.
func unreadKeptRig(t *testing.T, rows string, held HeldReporter) (*rig, func()) {
	t.Helper()
	files := &journalFiles{}
	var unreadable string
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile, cfg.Held = files.open, held
		config := envValue(cfg.Env, "CLAUDE_CONFIG_DIR")
		writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), rows)
		unreadable = filepath.Join(config, "projects", "unreadable")
		if err := os.MkdirAll(filepath.Join(unreadable, sessionID+".jsonl"), 0o700); err != nil {
			t.Fatal(err)
		}
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	return r, func() {
		if err := os.RemoveAll(unreadable); err != nil {
			t.Fatal(err)
		}
	}
}

// A kept plugin's card at that first start, whose Send's record in Dispatch cannot be read while no
// read of the transcript has loaded the snapshot either, so whether the first-start rule may match
// it is not known: the Send is reported held undecided_input, counted in the session's holds, before
// any read succeeds, and the card waits unanswered and unwritten. Once a read loads the snapshot,
// the rule decides the hold: where a restored row holds the card's words, the Send stays held and
// the read of Dispatch's record that then succeeds refuses the card transcript_unread and posts the
// Send's cannot-tell reply; where none does, the hold ends at the next read of Dispatch's record. A
// bridge that holds nothing before the snapshot loads leaves the person's card reading delivered,
// from that plugin's early acceptance, while both reads fail.
func TestAKeptCardIsHeldWhileNeitherDispatchNorTheTranscriptCanBeRead(t *testing.T) {
	otherRow := strings.Replace(keptRow, keptCardWords, "Another input that says something else.", 1)
	for _, row := range []struct {
		name    string
		rows    string
		matched bool
	}{
		{name: "a restored row of its words", rows: keptRow, matched: true},
		{name: "no restored row of its words", rows: otherRow},
	} {
		t.Run(row.name, func(t *testing.T) {
			var dispatchUp atomic.Bool
			held := &fakeHeld{withdrawal: func(string, string) WithdrawalRead {
				if !dispatchUp.Load() {
					return WithdrawalRead{Err: errors.New("Dispatch refused the read: 503")}
				}
				return WithdrawalRead{Body: keptCardWords}
			}}
			r, readable := unreadKeptRig(t, row.rows, held)
			// The restart's first count, which the bridge reports once its journal has decided the
			// restart, before any card is answered from what the journal holds.
			r.reported(held, heldCall{method: "Session", count: 0, reason: HeldNone})
			cards := r.dialInbox()
			cards.writeLine(releasedCardLine(keptCardID, keptCardContent))
			hold := heldCall{method: "Message", message: keptCardMessage, reason: HeldUndecidedInput}
			counted := heldCall{method: "Session", count: 1, reason: HeldUndecidedInput}
			within(t, r, "the kept card's Send held undecided_input and counted while no read succeeds", func() bool {
				calls := held.taken()
				return slices.Contains(calls, hold) && slices.Contains(calls, counted)
			})
			cards.noAnswer()
			readable()
			cleared := heldCall{method: "Message", message: keptCardMessage, reason: HeldNone}
			if !row.matched {
				calls := r.reported(held, cleared)
				if slices.Index(calls, cleared) < slices.Index(calls, hold) {
					t.Fatalf("the hold of the kept card's Send was cleared before it was reported:\n%s", heldCallsString(calls))
				}
				keptNothingWritten(r)
				return
			}
			dispatchUp.Store(true)
			cards.refusedAs(keptCardID, codeTranscriptUnread)
			r.waitFor("the cannot-tell reply of the kept card's Send", func() bool {
				return heldCallsOf(held, "CannotTellReply", keptCardMessage) == 1
			})
			keptNothingWritten(r)
			if slices.Contains(held.taken(), cleared) {
				t.Fatalf("the hold of the kept card's Send was cleared though nothing decided it:\n%s", heldCallsString(held.taken()))
			}
		})
	}
}

// keptDispatch is a stand-in Dispatch of a project that records proven sessions, holding S1's one
// attempt, which this session accepted as a legacy user turn with no write receipt, and S1 with
// no body. Its held-report route refuses the pane's unproven bearer 403 HELD_NOT_PROVEN and stores
// nothing (packages/envoy/internal/dispatch/api/delivery_held.go); held keeps each held-report
// post's path and body.
type keptDispatch struct {
	*httptest.Server
	mu   sync.Mutex
	held []heldWire
}

func newKeptDispatch(t *testing.T) *keptDispatch {
	t.Helper()
	d := &keptDispatch{}
	d.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		switch {
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/deliveries/1/held-reports"):
			d.mu.Lock()
			d.held = append(d.held, heldWire{req.Method, req.URL.EscapedPath(), req.URL.RawQuery, string(body)})
			d.mu.Unlock()
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"code":"HELD_NOT_PROVEN","error":"this project records proven sessions, and this session is not proven"}`)
		case req.Method == http.MethodPost:
			w.WriteHeader(http.StatusNoContent)
		case req.URL.Path == "/api/v2/messages/"+keptCardMessage && req.URL.Query().Get("session") == sessionID:
			thread, _ := json.Marshal(map[string]any{"id": keptCardMessage, "body": "", "replies": []any{},
				"deliveries": []map[string]any{{"attempt": 1, "session_id": sessionID, "envelope_id": keptCardID, "state": "sent",
					"accepted_at": "2026-12-16T01:09:11.802Z", "accepted_as": "user_turn"}}})
			_, _ = w.Write(thread)
		default:
			http.Error(w, `{"code":"NOT_FOUND"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(d.Close)
	return d
}

func (d *keptDispatch) heldPosts() []heldWire {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.held)
}

// A tmux pane's bridge on a project that records proven sessions holds a kept
// card it cannot decide at a first start, here one whose message Dispatch's record gives no body
// of, and reports its attempt held undecided_input. Dispatch refuses the pane's unproven bearer
// 403 HELD_NOT_PROVEN and stores no hold, so the person's card still reads Delivered with no word;
// the bridge logs the refusal and goes on, and Claude Code is written nothing.
func TestAKeptCardsHoldOnAProvenSessionsProjectIsRefusedAndTheCardStillReadsDelivered(t *testing.T) {
	dispatch := newKeptDispatch(t)
	files := &journalFiles{}
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile = files.open
		cfg.Held = NewHeldReporter(HeldReporterConfig{DispatchURL: dispatch.URL, SessionID: sessionID, HTTP: dispatch.Client(), Log: log.New(cfg.Log, "", 0)})
		writeRestored(t, filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl"), keptRow)
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	cards := r.dialInbox()
	cards.writeLine(releasedCardLine(keptCardID, keptCardContent))
	cards.plainlyRefused(keptCardID)
	r.waitFor("the held report of S1's attempt", func() bool { return len(dispatch.heldPosts()) > 0 })
	post := dispatch.heldPosts()[0]
	if post.path != "/api/v2/messages/"+keptCardMessage+"/deliveries/1/held-reports" || !strings.Contains(post.body, `"reason":"undecided_input"`) || !strings.Contains(post.body, `"held":true`) {
		t.Fatalf("the bridge posted %+v, want S1's attempt 1 held undecided_input", post)
	}
	r.logged("Dispatch refused")
	keptNothingWritten(r)
}

// unrowedCardID, unrowedMessage and unrowedWords are a second Send of that upgrade, S2 as its words
// name it: the kept 9.0.2 plugin accepted it while the old pane stopped, after S1, never handed it
// to Claude Code, and its closing relay answered it with the moved Send's reply, movedReplyID.
// After the resume that plugin sends S2 back as the card of Envoy event unrowedCardID.
const (
	unrowedCardID  = "a4c2e6f8091b2d3e4f5a6b7c8d9e0f1a"
	unrowedMessage = "3f6a1b2c-4d5e-4f60-8a7b-9c0d1e2f3a4b"
	unrowedWords   = "Upgrade row case F, Send S2, sent in the stop grace: reply with URFS2-7308136e1f."
	movedReplyID   = "8e9f0a1b-2c3d-4e5f-8061-728394a5b6c7"
)

// unrowedRecord is Dispatch's record of S2 as GET /api/v2/messages/{id}?session= answers it: a
// person's message, body, whose attempt 1 this session accepted under the card's envelope, opened
// a minute ago, with no write receipt, and answered by this session's moved Send's reply. change,
// where set, changes the root, the attempt or the reply before the record is laid out.
func unrowedRecord(body string, change func(root, attempt, reply map[string]any)) []byte {
	attempt := map[string]any{"attempt": 1, "session_id": sessionID, "envelope_id": unrowedCardID, "state": "sent",
		"created_at": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano), "accepted_at": time.Now().UTC().Format(time.RFC3339Nano),
		"accepted_as": "user_turn", "reply_id": movedReplyID, "write_receipt": nil}
	reply := map[string]any{"id": movedReplyID, "author": map[string]any{"kind": "session", "id": sessionID},
		"body": movedAcceptedSendReply, "deliveries": []any{}}
	root := map[string]any{"id": unrowedMessage, "author": map[string]any{"kind": "user", "id": "upgrade-row"}, "body": body,
		"deliveries": []any{attempt}, "replies": []any{reply}}
	if change != nil {
		change(root, attempt, reply)
	}
	data, _ := json.Marshal(root)
	return data
}

// unrowedDispatch is a stand-in Dispatch that answers the read of S2 with record and takes every
// post; reads of any other message are not found.
func unrowedDispatch(t *testing.T, record []byte) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.Method == http.MethodPost:
			w.WriteHeader(http.StatusNoContent)
		case req.URL.Path == "/api/v2/messages/"+unrowedMessage && req.URL.Query().Get("session") == sessionID:
			_, _ = w.Write(record)
		default:
			http.Error(w, `{"code":"NOT_FOUND"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// unrowedRig is the bridge the upgrade relaunched the kept pane onto, whose restored
// transcript holds rows, reading Dispatch's record of S2 from record: at the first start after the
// bridge that kept no journal, or, where journal is set, a later one whose journal file it is.
func unrowedRig(t *testing.T, rows string, record, journal []byte) *rig {
	t.Helper()
	dispatch := unrowedDispatch(t, record)
	files := &journalFiles{}
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile = files.open
		cfg.Held = NewHeldReporter(HeldReporterConfig{DispatchURL: dispatch.URL, SessionID: sessionID, HTTP: dispatch.Client(), Log: log.New(cfg.Log, "", 0)})
		config := envValue(cfg.Env, "CLAUDE_CONFIG_DIR")
		if journal != nil {
			withJournal(t, journal, rows)(config)
			return
		}
		writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), rows)
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	return r
}

// That upgrade with S2 sent in the old pane's stop grace: the kept plugin
// accepted S2 and never handed it over, so no row of the restored transcript holds it, and it sends
// S2 back as a card. At the first start after the bridge that kept no journal, where Dispatch's
// record shows S2's attempt never reached Claude Code, the card goes as the person's own line: S2's
// words under its attempt's row id, written once, and the plugin is answered on the card's id. A
// picture of S2 reaches Claude Code as its link, once, as the card would have carried it. Where any
// check fails, the card goes as a card: a message no person wrote, an attempt with a
// write receipt or no acceptance, one answered by another reply, one opened before Envoy's window,
// a row of the restored transcript that holds S2's words, or a start after the first.
func TestAtAFirstStartAKeptCardOfAnUnrowedSendGoesAsThePersonsOwnLine(t *testing.T) {
	card := releasedCardLine(unrowedCardID, keptCardOf(unrowedCardID, unrowedMessage, `"`+unrowedWords+`"`))
	ownLine := func(t *testing.T, r *rig, words string) {
		t.Helper()
		cards := r.dialInbox()
		cards.writeLine(card)
		r.stepEnds()
		cards.deliveryAnswer(unrowedCardID, "", "")
		r.quiet()
		recorded := r.recorded()
		if n := r.writes(heldTag(unrowedMessage)); n != 1 || r.writes(heldTag(unrowedCardID)) != 0 || strings.Count(recorded, words) != 1 || strings.Contains(recorded, "envoy:") {
			t.Fatalf("Claude Code read S2's own line %d times, want once with its words and no card:\n%s\nthe bridge logged:\n%s", n, recorded, r.log)
		}
	}
	t.Run("the card of an unrowed Send", func(t *testing.T) {
		ownLine(t, unrowedRig(t, keptRow, unrowedRecord(unrowedWords, nil), nil), unrowedWords)
	})
	t.Run("a Send with a picture", func(t *testing.T) {
		const link = "![screen](dispatch://UPG-2/artifact/screen@v1)"
		ownLine(t, unrowedRig(t, keptRow, unrowedRecord(unrowedWords+"\n"+link, nil), nil), link)
	})
	old := time.Now().Add(-deliveryDuplicateWindow - time.Hour).UTC().Format(time.RFC3339Nano)
	at, _ := time.Parse(time.RFC3339, "2026-12-16T01:09:11Z")
	restoredRows, _ := json.Marshal(JournalRecord{Seq: 1, Kind: JournalRestoredRows, At: time.Now(), Rows: []string{keptRowUUID}})
	for _, row := range []struct {
		name    string
		rows    string
		journal []byte
		change  func(root, attempt, reply map[string]any)
	}{
		{name: "a message no person wrote", change: func(root, _, _ map[string]any) { root["author"] = map[string]any{"kind": "session", "id": "ses_other"} }},
		{name: "an attempt with a write receipt", change: func(_, attempt, _ map[string]any) { attempt["write_receipt"] = "written" }},
		{name: "an attempt no session accepted", change: func(_, attempt, _ map[string]any) { attempt["accepted_at"] = nil }},
		{name: "an attempt answered by another reply", change: func(_, _, reply map[string]any) { reply["body"] = "Done." }},
		{name: "an attempt opened before Envoy's window", change: func(_, attempt, _ map[string]any) { attempt["created_at"] = old }},
		{name: "a row of the restored transcript holds its words",
			rows: keptRow + mintedRow(t, "6b7c8d9e-0f1a-4b2c-8d3e-4f5a6b7c8d9e", "", at.Add(-10*time.Second), textBlock(unrowedWords))},
		{name: "a start after the first", journal: append(restoredRows, '\n')},
	} {
		t.Run(row.name, func(t *testing.T) {
			rows := row.rows
			if rows == "" {
				rows = keptRow
			}
			r := unrowedRig(t, rows, unrowedRecord(unrowedWords, row.change), row.journal)
			cards := r.dialInbox()
			cards.writeLine(card)
			r.stepEnds()
			cards.deliveryAnswer(unrowedCardID, "", "")
			r.quiet()
			if r.writes(heldTag(unrowedCardID)) != 1 || r.writes(heldTag(unrowedMessage)) != 0 {
				t.Fatalf("Claude Code did not read S2's card once, as a card:\n%s\nthe bridge logged:\n%s", r.recorded(), r.log)
			}
		})
	}
}
