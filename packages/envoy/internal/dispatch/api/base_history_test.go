package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const bodyLeftOut = "left out"

type historyView int

const (
	presently historyView = iota
	atItsCut
	atItsCutOnceDeleted
)

type attemptThen struct {
	target               string
	local, number        int
	mode, state, session string
	cause, reply         string
	duplicate            bool
}

func attemptAddress(route, target, local, number string) string {
	if route == commentPath {
		return target + "/" + local
	}
	return number
}

func attemptText(address string, attempt attemptThen) string {
	text := fmt.Sprintf("%s %s %s to %q", address, attempt.mode, attempt.state, attempt.session)
	if attempt.duplicate {
		text += " duplicate"
	}
	if attempt.cause != "" {
		text += ": " + attempt.cause
	}
	if attempt.reply != "" {
		text += ", answered by " + attempt.reply
	}
	return text
}

func (a attemptThen) text(route string, view historyView) string {
	address := attemptAddress(route, a.target, strconv.Itoa(a.local), strconv.Itoa(a.number))
	switch {
	case a.state != "":
		return attemptText(address, a)
	case view == presently:
		return address + " pending"
	}
	return address + " undated"
}

func attemptSeen(route string, attempt map[string]any) string {
	member := func(name string) string {
		value, _ := attempt[name].(string)
		return value
	}
	number := fmt.Sprint(attempt["attempt"])
	address := attemptAddress(route, member("target"), number, number)
	duplicate, _ := attempt["duplicate"].(bool)
	seen := attemptThen{
		mode: member("delivery"), state: member("state"), session: member("session_id"),
		cause: member("error"), reply: member("reply_id"), duplicate: duplicate,
	}
	switch {
	case seen.state == model.DeliveryStatePending:
		return address + " pending"
	case seen == attemptThen{}:
		return address + " undated"
	}
	return attemptText(address, seen)
}

type postThen struct {
	body     string
	replaced []string
	deleted  bool
	attempts []attemptThen
}

func postText(route, body string, deleted, markedInHistory bool, replaced, attempts []string) string {
	if route == commentPath {
		slices.Sort(attempts)
	}
	return fmt.Sprintf("body %s, deleted %t and in its history %t, replaced %q, attempts %q", body, deleted, markedInHistory, replaced, attempts)
}

func (p postThen) text(route string, view historyView) string {
	body, deleted, replaced := strconv.Quote(p.body), p.deleted, p.replaced
	if view == atItsCutOnceDeleted && !deleted {
		body, deleted = bodyLeftOut, true
	}
	if deleted {
		replaced = make([]string, len(p.replaced))
	}
	attempts := make([]string, len(p.attempts))
	for index, attempt := range p.attempts {
		attempts[index] = attempt.text(route, view)
	}
	return postText(route, body, deleted, deleted, replaced, attempts)
}

type historyStage struct {
	name   string
	at     asof.Cut
	edited string
	want   postThen
}

type mappedHistory struct {
	*inventoryRig
	reads  *asOfThreadWorld
	post   string
	routes []string
	stages []historyStage
}

func newMappedHistory(t *testing.T, opened *store.Store) *mappedHistory {
	t.Helper()
	rig := enterPostAttemptRig(t, opened)
	return &mappedHistory{
		inventoryRig: rig, routes: []string{messagePath, commentPath},
		reads: &asOfThreadWorld{handler: rig.handler, served: rig.served, issue: rig.issue},
	}
}

func (w *mappedHistory) answer(t *testing.T, target string, cut *asof.Cut) (any, []string) {
	t.Helper()
	if cut == nil {
		return w.reads.readNow(t, target), nil
	}
	return w.reads.readAt(t, target, *cut)
}

func (w *mappedHistory) postOn(t *testing.T, route string, cut *asof.Cut) (postAt, []string) {
	t.Helper()
	doc, absent := w.answer(t, "/api/v1/"+route+"/"+w.post, cut)
	posts := postsByID(doc)[w.post]
	if len(posts) != 1 {
		t.Fatalf("the %s route answers the post %d times, want once: %s", route, len(posts), abbreviateValue(doc))
	}
	return posts[0], absent
}

func (w *mappedHistory) historyOn(t *testing.T, route, before string, cut *asof.Cut) (marked bool, bodies, times []string) {
	t.Helper()
	target := "/api/v1/" + route + "/" + w.post + "/history"
	if before != "" {
		target += "?" + url.Values{"before": {before}}.Encode()
	}
	doc, _ := w.answer(t, target, cut)
	read, _ := doc.(map[string]any)
	entries, _ := read["entries"].([]any)
	for _, entry := range entries {
		kept, _ := entry.(map[string]any)
		body, _ := kept["body"].(string)
		at, _ := kept["edited_at"].(string)
		bodies, times = append(bodies, body), append(times, at)
	}
	return read["deleted_at"] != nil, bodies, times
}

func (w *mappedHistory) seen(t *testing.T, route string, cut *asof.Cut) (text, edited string) {
	t.Helper()
	found, absent := w.postOn(t, route, cut)
	body := "missing"
	if given, holds := found.object["body"].(string); holds {
		body = strconv.Quote(given)
	} else if namedAbsent(absent, pointerJoin(found.path, "body")) {
		body = bodyLeftOut
	}
	if given, _ := found.object["edited_at"].(string); given != "" {
		at, err := time.Parse(time.RFC3339Nano, given)
		if err != nil {
			t.Fatalf("the %s route gives the edit time %q: %v", route, given, err)
		}
		edited = at.UTC().Format(time.RFC3339Nano)
	}
	var attempts []string
	deliveries, _ := found.object["deliveries"].([]any)
	for _, delivery := range deliveries {
		attempt, _ := delivery.(map[string]any)
		attempts = append(attempts, attemptSeen(route, attempt))
	}
	marked, replaced, _ := w.historyOn(t, route, "", cut)
	return postText(route, body, found.object["deleted_at"] != nil, marked, replaced, attempts), edited
}

func (w *mappedHistory) cut(t *testing.T) asof.Cut {
	t.Helper()
	w.reads.settle(t)
	at := databaseCut(t, w.database)
	awaitDatabasePast(t, w.database, at.Time())
	return at
}

func (w *mappedHistory) then(t *testing.T, name string, want postThen) {
	t.Helper()
	var edited string
	for _, route := range w.routes {
		text, at := w.seen(t, route, nil)
		if wanted := want.text(route, presently); text != wanted {
			t.Fatalf("%s the %s route reads\n  %s\nwant\n  %s", name, route, text, wanted)
		}
		edited = at
	}
	w.stages = append(w.stages, historyStage{name: name, at: w.cut(t), edited: edited, want: want})
}

func (w *mappedHistory) requireStages(t *testing.T, when string, view historyView) {
	t.Helper()
	for _, route := range []string{messagePath, commentPath} {
		for _, stage := range w.stages {
			t.Run(route+" "+stage.name+when, func(t *testing.T) {
				text, edited := w.seen(t, route, &stage.at)
				if want := stage.want.text(route, view); text != want {
					t.Errorf("at the cut the route reads\n  %s\nwant\n  %s", text, want)
				}
				if edited != stage.edited {
					t.Errorf("at the cut the post's edit time is %q, want %q", edited, stage.edited)
				}
				_, bodies, times := w.historyOn(t, route, "", &stage.at)
				if len(times) < 2 {
					return
				}
				if _, older, _ := w.historyOn(t, route, times[0], &stage.at); !slices.Equal(older, bodies[1:]) {
					t.Errorf("before its newest entry the history at the cut is %q, want %q", older, bodies[1:])
				}
			})
		}
	}
}

func answersSends(state, recipient string, duplicate bool) func(string, []byte) (int, any) {
	return func(path string, body []byte) (int, any) {
		var send listenerwire.SendRequest
		if path != "/v1/messages/send" || json.Unmarshal(body, &send) != nil {
			return 0, nil
		}
		return http.StatusOK, map[string]any{
			"event_id": "stored-" + send.IdempotencyKey, "recipient": send.TargetSession,
			"recipient_state": recipient, "state": state, "duplicate": duplicate,
		}
	}
}

func (w *mappedHistory) relayTo(t *testing.T, target string, answer func(string, []byte) (int, any)) {
	t.Helper()
	requireRelay(t, w.served)
	ctx := testwait.Context(t)
	intents, err := readDeliveryIntents(ctx, w.database.Pool, `post_id = $1 and target = $2 and state = 'pending'`, w.post, target)
	if err != nil || len(intents) != 1 {
		t.Fatalf("read the pending intent to %s: %d rows, %v, want one", target, len(intents), err)
	}
	w.listened.answerWith(answer)
	defer w.listened.answerWith(nil)
	outcome, err := w.served.background().RelayIntent(ctx, intents[0], nil, model.Fence{})
	if err != nil || !outcome.Settled {
		t.Fatalf("relay the intent to %s: %+v, %v, want it settled", target, outcome, err)
	}
}

func (w *mappedHistory) release1Settles(t *testing.T, target string, attempt int, state, cause string, duplicate bool) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := pgx.BeginFunc(ctx, w.database.Pool, func(tx pgx.Tx) error {
		if _, err := w.served.lockIssue(ctx, tx, w.issue); err != nil {
			return err
		}
		if _, err := store.EnterPostAttemptWrite(ctx, tx, nil); err != nil {
			return err
		}
		settled, err := scanCommentDelivery(tx.QueryRow(ctx, `
			update comment_deliveries
			set state = $4, error = nullif($5, ''), duplicate = $6, session_id = split_part($2, ':', 2), claimed_at = null
			where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
			returning `+inboxsql.CommentDeliveryColumns, w.post, target, attempt, state, cause, duplicate))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			update delivery_intents set state = $4, last_error = nullif($5, ''), settled_at = now()
			where post_kind = 'comment' and post_id = $1 and target = $2 and attempt = $3
		`, w.post, target, attempt, state, cause); err != nil {
			return err
		}
		comment, err := w.served.loadComment(ctx, tx, w.post)
		if err != nil {
			return err
		}
		_, err = w.served.appendEvent(ctx, tx, commentDeliveryReceipt(comment, model.Actor{Kind: "user", ID: "alice"}, settled))
		return err
	}); err != nil {
		t.Fatalf("settle attempt %d at %s as release 1 does: %v", attempt, target, err)
	}
}

func (w *mappedHistory) answered(t *testing.T, route, session string, attempt int, answer map[string]any) string {
	t.Helper()
	return writtenPostID(t, "the session's answer", answerAttempt(t, w.inventoryRig, route, w.post, session, attempt, answer), http.StatusCreated)
}

func (w *mappedHistory) editMessageTo(t *testing.T, body string) {
	t.Helper()
	asOfWrite(t, w.handler, http.MethodPatch, "/api/v1/messages/"+w.post, map[string]any{"body": body}, "alice")
}

func (w *mappedHistory) requireReceipts(t *testing.T, want ...string) {
	t.Helper()
	if got := receiptTypes(t, w.database, w.post); !slices.Equal(got, want) {
		t.Fatalf("the post has the receipts %q, want %q", got, want)
	}
}

func TestAnImportedMessageAnswersBothBuildsRecordsAtACut(t *testing.T) {
	t.Parallel()
	const target, refused = "session:s-alpha", "no listener took it"
	const first, second, third, fourth = "First words.", "Second words.", "Third words.", "Fourth words."
	w := newMappedHistory(t, storetest.Open(t))
	w.routes = []string{messagePath}
	before := w.cut(t)
	w.post = createIssueMessage(t, w.handler, w.issue, map[string]any{"body": first, "target": target, "delivery": "btw"}, "alice").ID
	pending := func(number int) attemptThen { return attemptThen{target: target, local: number, number: number} }
	settled := func(number int, mode, state string) attemptThen {
		attempt := pending(number)
		attempt.mode, attempt.state, attempt.session = mode, state, "s-alpha"
		return attempt
	}

	w.then(t, "before the queued receipt", postThen{body: first, attempts: []attemptThen{pending(1)}})
	w.relayTo(t, target, answersSends(envoy.SendStateStopped, envoy.StateGone, false))
	queued := settled(1, "btw", model.DeliveryStateQueued)
	w.then(t, "after the queued receipt", postThen{body: first, attempts: []attemptThen{queued}})
	if number := pressRetry(t, w.inventoryRig, messagePath, w.post, "steer"); number != 2 {
		t.Fatalf("the Retry answered attempt %d, want 2", number)
	}
	w.then(t, "before the sent receipt", postThen{body: first, attempts: []attemptThen{queued, pending(2)}})
	w.relayTo(t, target, nil)
	sent := settled(2, "steer", model.DeliveryStateSent)
	w.then(t, "after the sent receipt", postThen{body: first, attempts: []attemptThen{queued, sent}})
	w.editMessageTo(t, second)
	w.then(t, "after the edit before the mapping", postThen{body: second, replaced: []string{first}, attempts: []attemptThen{queued, sent}})
	w.requireReceipts(t, "message.delivery", "message.delivery")

	storetest.InstallRelease1Mapping(t, w.database)
	storetest.ArmRelease1Mapping(t, w.database)
	storetest.CarryRelease1Posts(t, w.database, w.post)
	w.routes = []string{messagePath, commentPath}
	if created := readText(t, w.database, `
		select count(*)::text from events where type = 'comment.created' and payload ->> 'id' = $1
	`, w.post); created != "0" {
		t.Fatalf("the imported message has %s comment.created events, want none", created)
	}
	w.then(t, "after the import", postThen{body: second, replaced: []string{first}, attempts: []attemptThen{queued, sent}})
	if number := release1CommentRetry(t, w.inventoryRig, w.post, target, "issue:"+w.issue, false); number != 3 {
		t.Fatalf("release 1's Retry has the number %d, want 3", number)
	}
	w.then(t, "before release 1's failed receipt", postThen{body: second, replaced: []string{first}, attempts: []attemptThen{queued, sent, pending(3)}})
	w.release1Settles(t, target, 3, model.DeliveryStateFailed, refused, false)
	failed := settled(3, "steer", model.DeliveryStateFailed)
	failed.cause = refused
	w.then(t, "after release 1's failed receipt", postThen{body: second, replaced: []string{first}, attempts: []attemptThen{queued, sent, failed}})
	if number := release1CommentRetry(t, w.inventoryRig, w.post, target, "issue:"+w.issue, false); number != 4 {
		t.Fatalf("release 1's second Retry has the number %d, want 4", number)
	}
	w.then(t, "before release 1's duplicate receipt", postThen{
		body: second, replaced: []string{first}, attempts: []attemptThen{queued, sent, failed, pending(4)}})
	w.release1Settles(t, target, 4, model.DeliveryStateSent, "", true)
	duplicate := settled(4, "steer", model.DeliveryStateSent)
	duplicate.duplicate = true
	w.then(t, "after release 1's duplicate receipt", postThen{
		body: second, replaced: []string{first}, attempts: []attemptThen{queued, sent, failed, duplicate}})
	answered := duplicate
	answered.reply = w.answered(t, commentPath, "s-alpha", 4, map[string]any{"target": target, "body": "I take it."})
	attempts := []attemptThen{queued, sent, failed, answered}
	w.then(t, "after the answer", postThen{body: second, replaced: []string{first}, attempts: attempts})
	editBody(t, w.inventoryRig, w.post, third)
	w.then(t, "between the comment's edit and the message's", postThen{body: third, replaced: []string{second, first}, attempts: attempts})
	w.editMessageTo(t, fourth)
	w.then(t, "after both edits", postThen{body: fourth, replaced: []string{third, second, first}, attempts: attempts})

	for _, route := range []string{messagePath, commentPath} {
		t.Run(route+" before the message", func(t *testing.T) {
			read := dispatchRequest(t, w.handler, http.MethodGet, withAsOf(t, "/api/v1/"+route+"/"+w.post, before), nil, "alice")
			if read.Code != http.StatusNotFound {
				t.Errorf("a read as of a time before the message: status=%d body=%s, want 404", read.Code, read.Body.String())
			}
		})
	}
	w.requireStages(t, "", atItsCut)
	asOfWrite(t, w.handler, http.MethodDelete, "/api/v1/comments/"+w.post, nil, "alice")
	w.then(t, "after the comment's delete", postThen{deleted: true, replaced: make([]string, 4), attempts: attempts})
	w.requireStages(t, ", once it is deleted", atItsCutOnceDeleted)
}

func TestAReplyWithTwoMentionsAnswersEachAttemptByItsOwnAddressAtACut(t *testing.T) {
	t.Parallel()
	const session, role, body = "session:s-alpha", "role:r-alpha", "Can you take the second part?"
	w := newMappedHistory(t, storetest.OpenRelease1Mapping(t))
	w.post = movedReply(t, w.inventoryRig, movedMessages(t, w.inventoryRig, session)[0], "steer", session, role)
	enterPostAttemptRequireComment(t, w.database, w.post, "1="+session+"/1", "2="+role+"/1")
	bySession, byRole := attemptThen{target: session, local: 1, number: 1}, attemptThen{target: role, local: 1, number: 2}
	retried := attemptThen{target: session, local: 2, number: 3}
	reads := func(attempts ...attemptThen) postThen { return postThen{body: body, attempts: attempts} }

	w.then(t, "before any receipt", reads(bySession, byRole))
	w.relayTo(t, role, nil)
	byRole.mode, byRole.state, byRole.session = "steer", model.DeliveryStateSent, "s-alpha"
	w.then(t, "after the role's receipt alone", reads(bySession, byRole))
	w.relayTo(t, session, refuseSendsTo("s-alpha"))
	bySession.mode, bySession.state, bySession.session = "steer", model.DeliveryStateFailed, "s-alpha"
	bySession.cause = refusedByTheListener
	w.then(t, "after the session's failed receipt", reads(bySession, byRole))
	if number := retriedAttempt(t, enterPostAttemptCommentRetry(t, w.handler, w.post, session)); number != 2 {
		t.Fatalf("the comment Retry answered attempt %d, want the target's second", number)
	}
	enterPostAttemptRequireComment(t, w.database, w.post, "1="+session+"/1", "2="+role+"/1", "3="+session+"/2")
	w.then(t, "before the Retry's receipt", reads(bySession, byRole, retried))
	w.relayTo(t, session, answersSends(envoy.SendStateConnected, envoy.StateLive, true))
	retried.mode, retried.state, retried.session, retried.duplicate = "steer", model.DeliveryStateSent, "s-alpha", true
	w.then(t, "after the Retry's receipt", reads(bySession, byRole, retried))
	byRole.reply = w.answered(t, commentPath, "s-alpha", 1, map[string]any{"target": role, "body": "I take it."})
	w.then(t, "after the role's answer", reads(bySession, byRole, retried))
	w.requireReceipts(t, "comment.delivery", "comment.delivery", "comment.delivery")

	w.requireStages(t, "", atItsCut)
}

func TestAReplyWithOneMentionAnswersTheBasesRetryEditAndDeleteAtACut(t *testing.T) {
	t.Parallel()
	const target = "session:s-beta"
	const first, second, third = "Can you take the second part?", "Can you take it today?", "Can you take it now?"
	w := newMappedHistory(t, storetest.OpenRelease1Mapping(t))
	w.post = movedReply(t, w.inventoryRig, movedMessages(t, w.inventoryRig, "session:s-alpha")[0], "btw", target)
	mentioned, retried := attemptThen{target: target, local: 1, number: 1}, attemptThen{target: target, local: 2, number: 2}

	w.then(t, "before the mention's receipt", postThen{body: first, attempts: []attemptThen{mentioned}})
	w.relayTo(t, target, nil)
	mentioned.mode, mentioned.state, mentioned.session = "btw", model.DeliveryStateSent, "s-beta"
	w.then(t, "after the mention's receipt", postThen{body: first, attempts: []attemptThen{mentioned}})
	if number := pressRetry(t, w.inventoryRig, messagePath, w.post, "steer"); number != 2 {
		t.Fatalf("the message Retry answered attempt %d, want 2", number)
	}
	w.then(t, "before the message Retry's receipt", postThen{body: first, attempts: []attemptThen{mentioned, retried}})
	w.relayTo(t, target, answersSends(envoy.SendStateStopped, envoy.StateGone, false))
	w.requireReceipts(t, "comment.delivery", "message.delivery")
	retried.mode, retried.state, retried.session = "steer", model.DeliveryStateQueued, "s-beta"
	w.then(t, "after the message Retry's receipt", postThen{body: first, attempts: []attemptThen{mentioned, retried}})
	retried.state, retried.reply = model.DeliveryStateSent, w.answered(t, messagePath, "s-beta", 2, map[string]any{"body": "I take it."})
	attempts := []attemptThen{mentioned, retried}
	w.then(t, "after the answer through the message route", postThen{body: first, attempts: attempts})
	w.editMessageTo(t, second)
	w.then(t, "between the message's edit and the comment's", postThen{body: second, replaced: []string{first}, attempts: attempts})
	editBody(t, w.inventoryRig, w.post, third)
	w.then(t, "after both edits", postThen{body: third, replaced: []string{second, first}, attempts: attempts})

	w.requireStages(t, "", atItsCut)
	asOfWrite(t, w.handler, http.MethodDelete, "/api/v1/messages/"+w.post, nil, "alice")
	w.then(t, "after the message's delete", postThen{deleted: true, replaced: make([]string, 3), attempts: attempts})
	w.requireStages(t, ", once it is deleted", atItsCutOnceDeleted)
}

func TestAMessageRetrysReceiptDatesNoAttemptOfThatLocalNumberAtACut(t *testing.T) {
	t.Parallel()
	const removed, kept, body = "session:s-alpha", "session:s-beta", "Can you take the second part?"
	w := newMappedHistory(t, storetest.OpenRelease1Mapping(t))
	w.post = movedReply(t, w.inventoryRig, movedMessages(t, w.inventoryRig, removed)[0], "steer", removed, kept)
	w.relayTo(t, removed, nil)
	w.relayTo(t, kept, nil)
	messageTargetNow := func() string {
		return readText(t, w.database, `select coalesce(target, 'none') from messages where id = $1`, w.post)
	}
	execRows(t, w.database, 1, `delete from comment_mentions where comment_id = $1 and target = $2`, w.post, removed)
	if got := messageTargetNow(); got != kept {
		t.Fatalf("the message names %s, want the one mention left, %s", got, kept)
	}
	for number := 3; number <= 4; number++ {
		if got := pressRetry(t, w.inventoryRig, messagePath, w.post, "steer"); got != number {
			t.Fatalf("the message Retry answered attempt %d, want %d", got, number)
		}
		if number == 3 {
			w.relayTo(t, kept, nil)
			w.requireReceipts(t, "comment.delivery", "comment.delivery", "message.delivery")
		}
	}
	enterPostAttemptRequireMessage(t, w.database, w.post, "1="+removed+"/1", "2="+kept+"/1", "3="+kept+"/2", "4="+kept+"/3")

	first := attemptThen{target: removed, local: 1, number: 1, mode: "steer", state: model.DeliveryStateSent, session: "s-alpha"}
	second := attemptThen{target: kept, local: 1, number: 2, mode: "steer", state: model.DeliveryStateSent, session: "s-beta"}
	third := attemptThen{target: kept, local: 2, number: 3, mode: "steer", state: model.DeliveryStateSent, session: "s-beta"}
	fourth := attemptThen{target: kept, local: 3, number: 4}
	w.then(t, "while the second Retry is pending", postThen{body: body, attempts: []attemptThen{first, second, third, fourth}})
	w.relayTo(t, kept, refuseSendsTo("s-beta"))
	fourth.mode, fourth.state, fourth.session, fourth.cause = "steer", model.DeliveryStateFailed, "s-beta", refusedByTheListener
	w.then(t, "after the second Retry's receipt", postThen{body: body, attempts: []attemptThen{first, second, third, fourth}})
	w.requireStages(t, "", atItsCut)

	execRows(t, w.database, 1, `
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1, $2, 'steer', 's-alpha')
	`, w.post, removed)
	if got := messageTargetNow(); got != "none" {
		t.Fatalf("the message with two mentions names %s, want none", got)
	}
	targetless := enterPostAttemptMessageRetry(t, w.handler, w.post, "steer")
	if targetless.Code != http.StatusNotFound || responseCode(t, targetless) != "MESSAGE_NOT_FOUND" {
		t.Errorf("a message Retry with no one target: status=%d body=%s, want 404 MESSAGE_NOT_FOUND", targetless.Code, targetless.Body.String())
	}
}

func TestASessionsErrorIsInNoReadAsOfATimeBeforeIt(t *testing.T) {
	t.Parallel()
	const target, body = "session:s-beta", "Can you take the second part?"
	for _, row := range []struct {
		name    string
		refused bool
	}{
		{"after the attempt failed", true},
		{"before Dispatch recorded the send", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newMappedHistory(t, storetest.OpenRelease1Mapping(t))
			w.post = movedReply(t, w.inventoryRig, movedMessages(t, w.inventoryRig, "session:s-alpha")[0], "steer", target)
			attempt := attemptThen{target: target, local: 1, number: 1}
			if row.refused {
				w.relayTo(t, target, refuseSendsTo("s-beta"))
				attempt.mode, attempt.state, attempt.session, attempt.cause = "steer", model.DeliveryStateFailed, "s-beta", refusedByTheListener
			}
			w.then(t, "before the error", postThen{body: body, attempts: []attemptThen{attempt}})
			errored := answerAttempt(t, w.inventoryRig, commentPath, w.post, "s-beta", 1, map[string]any{"error": "I cannot take it."})
			if errored.Code != http.StatusOK {
				t.Fatalf("the session's error: status=%d body=%s, want 200", errored.Code, errored.Body.String())
			}
			for _, route := range []string{messagePath, commentPath} {
				named := func(cut *asof.Cut) (session any, given, absent bool) {
					found, left := w.postOn(t, route, cut)
					deliveries, _ := found.object["deliveries"].([]any)
					if len(deliveries) != 1 {
						t.Fatalf("the %s route answers the attempts %s, want one", route, abbreviateValue(deliveries))
					}
					read, _ := deliveries[0].(map[string]any)
					session, given = read["error_session_id"]
					return session, given, namedAbsent(left, found.path+"/deliveries/0/error_session_id")
				}
				if session, _, _ := named(nil); session != "s-beta" {
					t.Fatalf("after the error the %s route names %v, want s-beta", route, session)
				}
				if session, given, absent := named(&w.stages[0].at); given || !absent {
					t.Errorf("as of a time before the error the %s route names %v (given %t, left out %t), want the member left out",
						route, session, given, absent)
				}
			}
			w.requireStages(t, "", atItsCut)
		})
	}
}
