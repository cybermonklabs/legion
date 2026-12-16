package claudebridge

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// keptCardID, keptCardMessage and keptCardWords are Send S1 of run 20261216T005344Z-e7723dfa1136-64f9
// (Row Upgrade case F): a claude-envoy 9.0.2 pane kept across the daemon's upgrade, its Claude Code
// killed with S1's request in flight. After the resume that plugin, which had written S1's attempt
// handled before it accepted it, sent S1 again as the card of Envoy event keptCardID, which names
// Dispatch message keptCardMessage only in its envelope, and which the head bridge handed to Claude
// Code (row 96695f5b of that run's transcript). keptRowUUID is S1's own row, which the bridge before
// the upgrade, keeping no journal, had Claude Code write under a UUID of its own (row a8310757).
const (
	keptCardID      = "e17f23a3c03f93b31835fd081bfb3e8f"
	keptCardMessage = "db82e037-7258-4a90-91d6-3749bd80ca98"
	keptCardWords   = "Upgrade row case F, Send S1, taken and in flight when the pane's Claude Code is killed: reply with URFS1-b58e48d43f."
	keptRowUUID     = "a8310757-f9f2-42a3-9108-ab1b6aa11bfe"
)

// keptCardContent is that card's content, byte for byte as the run's transcript holds it.
const keptCardContent = "envoy:\n  to: you (cd448465-bd31-4b07-8361-352578c6520d)\n  from: dispatch\n  at: \"2026-12-16T01:09:11Z\"\n  id: e17f23a3c03f93b31835fd081bfb3e8f\n  expects_reply: optional\n  reply_with:\n    command: dispatch message --body ... --in-reply-to db82e037-7258-4a90-91d6-3749bd80ca98\n  dispatch:\n    type: message.created\n    actor:\n      kind: user\n      id: upgrade-row\n      proven: true\n    payload:\n      id: db82e037-7258-4a90-91d6-3749bd80ca98\n      body: \"Upgrade row case F, Send S1, taken and in flight when the pane's Claude Code is killed: reply with URFS1-b58e48d43f.\""

// keptRow is S1's row, line 43 of that run's transcript, byte for byte.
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

// The upgrade of Row Upgrade case F, as the run recorded it: a claude-envoy 9.0.2 pane is kept, and
// after the resume its plugin sends S1, which the bridge before the upgrade had already handed to
// Claude Code, as a card. The relaunched bridge, at the first start after that journal-less bridge,
// decides the card by the first-start rule: Dispatch's record, which it reads for the card anyway,
// gives S1's whole body, and the card its time (at), so S1's restored row takes the card, its take
// journaled as S1's own line's (heldTag), and Claude Code is written nothing. The body is
// Dispatch's, not the card's, which 9.0.2 cuts where it is long. A card the bridge cannot decide
// (Dispatch's record gives no body, or cannot be read) is held: not handed over, its message's
// attempt reported held undecided_input to Dispatch, so the person's card reads held, not
// delivered; the relay's notice that gives the card up, which carries S1's words, is answered
// withdrawn and never reaches Claude Code, and the hold stays. A later read that decides the card
// clears it. Of two kept cards of one text and one row, the first takes the row and the second is
// refused transcript_unread, never written, and reported held.
func TestAtAFirstStartAKeptPluginsCardIsDecidedByTheRestoredRowOfDispatchsBody(t *testing.T) {
	t.Run("a card of a Send taken just before the kill", func(t *testing.T) {
		held := &fakeHeld{withdrawal: dispatchBody(keptCardWords)}
		r := keptRig(t, keptRow, held)
		cards := r.dialInbox()
		cards.writeLine(releasedCardLine(keptCardID, keptCardContent))
		cards.deliveryAnswer(keptCardID, "", "")
		keptNothingWritten(r)
		if take := r.journalHolds(JournalTake, heldTag(keptCardMessage)); take == nil || take.ID != keptCardMessage || take.Row != keptRowUUID {
			t.Fatalf("the journal's take of S1 is %+v, want S1's own line's resting on row %s; the bridge logged:\n%s", take, keptRowUUID, r.log)
		}
		if slices.ContainsFunc(held.taken(), func(c heldCall) bool { return c.method == "Message" && c.reason == HeldUndecidedInput }) {
			t.Fatalf("a card the bridge decided was reported held:\n%s", heldCallsString(held.taken()))
		}
	})
	t.Run("a card whose own body is cut", func(t *testing.T) {
		held := &fakeHeld{withdrawal: dispatchBody(keptCardWords)}
		r := keptRig(t, keptRow, held)
		cards := r.dialInbox()
		cards.writeLine(releasedCardLine(keptCardID, keptCardOf(keptCardID, keptCardMessage,
			`"Upgrade row case F, Send S1, taken and in flight when the pane's Claude Code is killed: reply with URFS1-b58…"`+"\n      body_truncated: true")))
		cards.deliveryAnswer(keptCardID, "", "")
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
		cards.deliveryAnswer(keptCardID, "", "")
		reported(r, held, keptCardMessage, HeldNone)
		keptNothingWritten(r)
	})
	t.Run("two kept cards of one text, one row", func(t *testing.T) {
		const otherEvent, otherMessage = "f28e34b4d14fa4c42946ae192cfc4f90", "7c1e5a90-1b2c-4d3e-8f40-5a6b7c8d9e01"
		held := &fakeHeld{withdrawal: dispatchBody(keptCardWords)}
		r := keptRig(t, keptRow, held)
		first := r.dialInbox()
		first.writeLine(releasedCardLine(keptCardID, keptCardContent))
		first.deliveryAnswer(keptCardID, "", "")
		second := r.dialInbox()
		second.writeLine(releasedCardLine(otherEvent, keptCardOf(otherEvent, otherMessage, `"`+keptCardWords+`"`)))
		second.refusedAs(otherEvent, codeTranscriptUnread)
		reported(r, held, otherMessage, HeldUndecidedInput)
		keptNothingWritten(r)
	})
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

// Decision 8's case: a tmux pane's bridge on a project that records proven sessions holds a kept
// card it cannot decide at a first start, here one whose message Dispatch's record gives no body
// of, and reports its attempt held undecided_input. Dispatch refuses the pane's unproven bearer
// 403 HELD_NOT_PROVEN and stores no hold, so the person's card still reads Delivered with no word;
// the bridge logs the refusal and goes on as before, and Claude Code is written nothing.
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
