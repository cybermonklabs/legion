package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type sentEvent struct {
	ID   int64  `json:"id"`
	Seq  int64  `json:"seq"`
	Type string `json:"type"`
}

type sessionFrame struct {
	session, key string
	Event        sentEvent                         `json:"event"`
	Delivery     contracts.DispatchCommentDelivery `json:"delivery"`
}

func sentFrames(t *testing.T, rig *inventoryRig, from int) []sessionFrame {
	t.Helper()
	var frames []sessionFrame
	for _, send := range rig.listened.sentSince(from) {
		frame := sessionFrame{session: send.TargetSession, key: send.IdempotencyKey}
		if send.Payload == nil {
			t.Fatalf("a send to %s under %s has no frame", send.TargetSession, send.IdempotencyKey)
		}
		if err := json.Unmarshal([]byte(*send.Payload), &frame); err != nil {
			t.Fatalf("decode the frame sent to %s: %v", send.TargetSession, err)
		}
		frames = append(frames, frame)
	}
	return frames
}

func requireSentFrames(t *testing.T, what string, got []sessionFrame, want ...sessionFrame) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: the listener was sent\n  %s\nwant\n  %s", what, asJSON(t, describeFrames(got)), asJSON(t, describeFrames(want)))
	}
}

func describeFrames(frames []sessionFrame) []map[string]any {
	described := []map[string]any{}
	for _, frame := range frames {
		described = append(described, map[string]any{
			"session": frame.session, "key": frame.key, "event": frame.Event, "delivery": frame.Delivery,
		})
	}
	return described
}

func markTuple(prefix, format string, parts ...any) string {
	return prefix + base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, format, parts...))
}

func readText(t *testing.T, database *store.Store, query string, args ...any) string {
	t.Helper()
	var text string
	if err := database.Pool.QueryRow(testwait.Context(t), query, args...).Scan(&text); err != nil {
		t.Fatalf("read: %v\n%s", err, query)
	}
	return text
}

func execRows(t *testing.T, database *store.Store, want int64, statement string, args ...any) {
	t.Helper()
	tag, err := database.Pool.Exec(testwait.Context(t), statement, args...)
	if err != nil {
		t.Fatalf("write: %v\n%s", err, statement)
	}
	if tag.RowsAffected() != want {
		t.Fatalf("a write changed %d rows, want %d\n%s", tag.RowsAffected(), want, statement)
	}
}

func textVersionOf(t *testing.T, database *store.Store, post string) string {
	t.Helper()
	return readText(t, database, `select coalesce((extract(epoch from edited_at) * 1000000)::bigint::text, '') from comments where id = $1`, post)
}

func movedMessages(t *testing.T, rig *inventoryRig, targets ...string) []string {
	t.Helper()
	posts := make([]string, len(targets))
	for index, target := range targets {
		input := map[string]any{"body": fmt.Sprintf("Please check part %d of the release notes.", index+1)}
		if target != "" {
			input["target"], input["delivery"] = target, "steer"
		}
		posts[index] = createIssueMessage(t, rig.handler, rig.issue, input, "alice").ID
	}
	relaySeededIntents(t, rig.served, rig.database, posts...)
	storetest.ArmRelease1Mapping(t, rig.database)
	storetest.CarryRelease1Posts(t, rig.database, posts...)
	return posts
}

func addMentions(t *testing.T, rig *inventoryRig, post string, sessions ...string) int64 {
	t.Helper()
	var body strings.Builder
	body.WriteString("Please check the release notes")
	for _, session := range sessions {
		fmt.Fprintf(&body, ", [%s](dispatch://agent/%s)", session, session)
	}
	edited := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+post, map[string]any{"body": body.String()}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("edit %s to mention %v: status=%d body=%s, want 200", post, sessions, edited.Code, edited.Body.String())
	}
	return postEventID(t, rig.database, post, "comment.edited")
}

func postEventID(t *testing.T, database *store.Store, post, kind string) int64 {
	t.Helper()
	var event int64
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select id from events where type = $2 and payload ->> 'id' = $1 order by id desc limit 1
	`, post, kind).Scan(&event); err != nil {
		t.Fatalf("read the %s event of %s: %v", kind, post, err)
	}
	return event
}

func movedReply(t *testing.T, rig *inventoryRig, parent, mode string, targets ...string) string {
	t.Helper()
	mentions := make([]map[string]any, len(targets))
	for index, target := range targets {
		mentions[index] = map[string]any{"target": target}
	}
	return writtenPostID(t, "reply in the moved thread", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
		map[string]any{"body": "Can you take the second part?", "reply_to": parent, "delivery": mode, "mentions": mentions}, "alice"), http.StatusCreated)
}

func release1CommentRetry(t *testing.T, rig *inventoryRig, post, target, owner string, connectedOnly bool) int {
	t.Helper()
	ctx := testwait.Context(t)
	var attempt int
	if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
		if _, err := store.EnterPostAttemptWrite(ctx, tx, []string{post}); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, state, claimed_at,
			                                requested_by, connected_only, person_retry)
			select $1, $2, p.comment_attempt, p.post_attempt, 'steer', 'pending', now(),
			       '{"kind":"user","id":"alice"}', $3, true
			from public.reserve_post_attempt($1, $2) p
			returning attempt
		`, post, target, model.ConnectedOnlyColumn(connectedOnly)).Scan(&attempt); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee,
			                              reason, delivery, connected_only, dedupe_id, claimed_at)
			select 'comment', $1::uuid, $2, $3, e.id, $4, e.seq, split_part($2, ':', 2), 'mention', 'steer', $5, $6, now()
			from (select id, seq from events where type = 'message.created' and payload ->> 'id' = $1::text order by id limit 1) e
		`, post, target, attempt, owner, connectedOnly, model.MessageIdempotencyKey(post, "steer"))
		return err
	}); err != nil {
		t.Fatalf("write release 1's comment Retry of %s at %s: %v", post, target, err)
	}
	return attempt
}

func lapseAttempt(t *testing.T, database *store.Store, post, target string, attempt int) {
	t.Helper()
	execRows(t, database, 1, `
		update comment_deliveries set claimed_at = now() - interval '2 hours', created_at = now() - interval '2 hours'
		where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
	`, post, target, attempt)
}

func relayIntentsOnce(t *testing.T, rig *inventoryRig, post string, kinds ...string) {
	t.Helper()
	requireRelay(t, rig.served)
	ctx := testwait.Context(t)
	intents, err := readDeliveryIntents(ctx, rig.database.Pool, `post_id = $1 and post_kind = any($2) and state = 'pending'`, post, kinds)
	if err != nil {
		t.Fatalf("read the pending %v intents of %s: %v", kinds, post, err)
	}
	for _, intent := range intents {
		if _, err := rig.served.background().RelayIntent(ctx, intent, nil, model.Fence{}); err != nil {
			t.Fatalf("relay the %s intent of %s to %s, attempt %d: %v", intent.PostKind, post, intent.Target, intent.Attempt, err)
		}
	}
}

func intentStates(t *testing.T, database *store.Store, post string) []string {
	t.Helper()
	return enterPostAttemptAddresses(t, database, `
		select format('%s %s/%s %s', post_kind, target, attempt, state) from delivery_intents
		where post_id = $1 order by target, attempt, post_kind
	`, post)
}

func requireMovedAttempts(t *testing.T, what string, database *store.Store, post string, want ...string) {
	t.Helper()
	comment := enterPostAttemptAddresses(t, database, `
		select format('%s/%s=%s %s %s%s', target, attempt, post_attempt, delivery, state, coalesce(': ' || error, ''))
		from comment_deliveries where comment_id = $1 order by post_attempt
	`, post)
	message := enterPostAttemptAddresses(t, database, `
		select format('%s/%s=%s %s %s%s', comment_target, comment_attempt, attempt, delivery, state, coalesce(': ' || error, ''))
		from message_deliveries where message_id = $1 order by attempt
	`, post)
	if !slices.Equal(comment, want) || !slices.Equal(message, want) {
		t.Errorf("%s: the attempts of %s are\n  comment side %q\n  message side %q\nwant both\n  %q", what, post, comment, message, want)
	}
}

func receiptTypes(t *testing.T, database *store.Store, post string) []string {
	t.Helper()
	var types []string
	for _, receipt := range deliveryReceipts(t, database, post) {
		types = append(types, receipt.Type)
	}
	return types
}

const refusedByTheListener = "the session takes no such message"

func refuseSendsTo(session string) func(string, []byte) (int, any) {
	return func(path string, body []byte) (int, any) {
		var send listenerwire.SendRequest
		if path != "/v1/messages/send" || json.Unmarshal(body, &send) != nil || send.TargetSession != session {
			return 0, nil
		}
		return http.StatusConflict, map[string]any{"error": refusedByTheListener}
	}
}

func TestAnEditMentionOfAMovedMessageIsSentOnceAsItsComment(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	posts := movedMessages(t, rig, "session:s-alpha", "")
	for index, row := range []struct {
		name string
		want []string
	}{
		{"of a message written to another session", []string{"session:s-alpha/1=1 steer sent", "session:s-beta/1=2 steer sent"}},
		{"of a message written to nobody", []string{"session:s-beta/1=1 steer sent"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			post := posts[index]
			edit := addMentions(t, rig, post, "s-beta")
			before, mark := receiptTypes(t, rig.database, post), rig.listened.sentCount()
			for range 2 {
				relayIntentsOnce(t, rig, post, model.IntentPostComment, model.IntentPostMessage)
			}
			requireSentFrames(t, "the mention that the edit gives", sentFrames(t, rig, mark), sessionFrame{
				session: "s-beta", key: post + ":steer", Event: sentEvent{Type: "comment.created"},
				Delivery: contracts.DispatchCommentDelivery{
					Attempt: 1, Mode: "steer", CommentID: post, Target: "session:s-beta", EventKey: fmt.Sprintf("dispatch-%d", edit),
					EventID: markTuple("dispatch-comment:v1:", `["%s","session:s-beta",1,"steer","%s"]`, post, textVersionOf(t, rig.database, post)),
				},
			})
			requireMovedAttempts(t, "after its send", rig.database, post, row.want...)
			if got := receiptTypes(t, rig.database, post)[len(before):]; !slices.Equal(got, []string{"comment.delivery"}) {
				t.Errorf("the mention's send appended the receipts %q, want one comment.delivery", got)
			}
		})
	}
}

func TestACommentRetryOfAnEditMentionNamesTheEdit(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	post := movedMessages(t, rig, "session:s-alpha")[0]
	edit := addMentions(t, rig, post, "s-beta")
	execRows(t, rig.database, 1, `
		update comment_deliveries set state = 'failed', error = 'refused' where comment_id = $1 and target = 'session:s-beta'
	`, post)
	execRows(t, rig.database, 1, `
		update delivery_intents set state = 'failed', settled_at = now() where post_id = $1 and target = 'session:s-beta'
	`, post)
	retried := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+post+"/deliveries",
		map[string]any{"delivery": "btw", "target": "session:s-beta"}, "alice")
	if retried.Code != http.StatusCreated {
		t.Fatalf("the comment Retry of the mention: status=%d body=%s, want 201", retried.Code, retried.Body.String())
	}
	if got := decodeBody[model.CommentDelivery](t, retried); got.Attempt != 2 || got.Delivery != "btw" || got.State != model.DeliveryStatePending {
		t.Errorf("the Retry answered %+v, want attempt 2 pending in btw", got)
	}
	if got, want := readText(t, rig.database, `
		select format('%s %s %s', event_id, delivery, dedupe_id) from delivery_intents
		where post_id = $1 and target = 'session:s-beta' and attempt = 2
	`, post), fmt.Sprintf("%d btw %s:btw", edit, post); got != want {
		t.Errorf("the Retry's intent has the event, mode and key %q, want the edit's %q", got, want)
	}
	mark := rig.listened.sentCount()
	relayIntentsOnce(t, rig, post, model.IntentPostComment)
	version, eventKey := textVersionOf(t, rig.database, post), fmt.Sprintf("dispatch-%d", edit)
	requireSentFrames(t, "the Retry", sentFrames(t, rig, mark), sessionFrame{
		session: "s-beta", key: post + ":btw", Event: sentEvent{Type: "comment.created"},
		Delivery: contracts.DispatchCommentDelivery{
			Attempt: 2, Mode: "btw", CommentID: post, Target: "session:s-beta", EventKey: eventKey,
			EventID: markTuple("dispatch-comment:v1:", `["%s","session:s-beta",2,"btw","%s"]`, post, version),
			Retry:   true, RetryKey: markTuple("dispatch-retry:v1:", `["%s","session:s-beta","btw","%s",null]`, eventKey, version),
		},
	})
}

func TestAMessageRetryTakesNoAttemptAtAnotherTarget(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"steer", "aside"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
			post := movedMessages(t, rig, "session:s-alpha")[0]
			addMentions(t, rig, post, "s-beta")
			lapseAttempt(t, rig.database, post, "session:s-beta", 1)
			reads := []string{
				`select 'the comment side', to_jsonb(d)::text from comment_deliveries d where comment_id = any($1::uuid[]) and target = 'session:s-beta'`,
				`select 'the message side', to_jsonb(d)::text from message_deliveries d where message_id = any($1::uuid[]) and comment_target = 'session:s-beta'`,
				`select 'its intent', to_jsonb(i)::text from delivery_intents i where post_id = any($1::uuid[]) and target = 'session:s-beta'`,
			}
			before := storetest.LaterReleaseRows(t, rig.database, []string{post}, reads...)
			retried := enterPostAttemptMessageRetry(t, rig.handler, post, mode)
			if retried.Code != http.StatusCreated {
				t.Fatalf("the message Retry: status=%d body=%s, want 201", retried.Code, retried.Body.String())
			}
			if got := decodeBody[model.MessageDelivery](t, retried); got.Attempt != 3 || got.Delivery != mode {
				t.Errorf("the message Retry answered attempt %d in %s, want attempt 3 in %s", got.Attempt, got.Delivery, mode)
			}
			if after := storetest.LaterReleaseRows(t, rig.database, []string{post}, reads...); !maps.Equal(after, before) {
				t.Errorf("the message Retry changed the attempt at the edit's target:\n%s", storetest.LaterReleaseDiff(before, after))
			}
			requireMovedAttempts(t, "after the message Retry", rig.database, post,
				"session:s-alpha/1=1 steer sent", "session:s-beta/1=2 steer pending", "session:s-alpha/2=3 "+mode+" pending")
		})
	}
}

func TestAMessageAttemptStandsBesideANewerOneAtAnotherTarget(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	post := createIssueMessage(t, rig.handler, rig.issue, map[string]any{
		"body": "Please check the release notes.", "target": "session:s-alpha", "delivery": "aside",
	}, "alice").ID
	storetest.ArmRelease1Mapping(t, rig.database)
	storetest.CarryRelease1Posts(t, rig.database, post)
	addMentions(t, rig, post, "s-beta")
	execRows(t, rig.database, 1, `update comment_deliveries set state = 'sent' where comment_id = $1 and target = 'session:s-beta'`, post)
	mark := rig.listened.sentCount()
	relayIntentsOnce(t, rig, post, model.IntentPostMessage)
	if frames := sentFrames(t, rig, mark); len(frames) != 1 || frames[0].session != "s-alpha" || frames[0].key != post+":aside" {
		t.Errorf("the message's own attempt was sent as %s, want once to s-alpha under %s:aside", asJSON(t, describeFrames(frames)), post)
	}
	requireMovedAttempts(t, "after the message's send", rig.database, post,
		"session:s-alpha/1=1 aside sent", "session:s-beta/1=2 steer sent")
}

func TestAnAttemptThatBothKindsOfIntentNameIsSentOnce(t *testing.T) {
	t.Parallel()
	for _, outcome := range []struct {
		name, state, attempt string
		script               func(string, []byte) (int, any)
	}{
		{"sent", model.IntentSent, "sent", nil},
		{"refused", model.IntentFailed, "failed: " + refusedByTheListener, refuseSendsTo("s-beta")},
	} {
		t.Run(outcome.name, func(t *testing.T) {
			t.Parallel()
			rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
			moved := movedMessages(t, rig, "session:s-alpha", "session:s-beta")
			reply := movedReply(t, rig, moved[0], "steer", "session:s-beta")
			release1CommentRetry(t, rig, moved[1], "session:s-beta", "issue:"+rig.issue, false)
			created := postEventID(t, rig.database, reply, "comment.created")
			replyKey := fmt.Sprintf("dispatch-%d", created)
			rig.listened.answerWith(outcome.script)
			for _, pair := range []struct {
				name, post     string
				attempt        int
				frame          sessionFrame
				earlier, pairs []string
			}{
				{
					name: "a reply's first attempt", post: reply, attempt: 1,
					frame: sessionFrame{
						session: "s-beta", key: reply + ":steer",
						Event: sentEvent{ID: created, Type: "comment.created"},
						Delivery: contracts.DispatchCommentDelivery{
							Attempt: 1, Mode: "steer", CommentID: reply, Target: "session:s-beta", EventKey: replyKey,
							EventID: markTuple("dispatch-comment:v1:", `["%s","session:s-beta",1,"steer",""]`, reply),
							Retry:   true, RetryKey: markTuple("dispatch-retry:v1:", `["%s","session:s-beta","steer","",null]`, replyKey),
						},
					},
				},
				{
					name: "release 1's Retry at the message's own target", post: moved[1], attempt: 2,
					frame: sessionFrame{
						session: "s-beta", key: moved[1] + ":steer", Event: sentEvent{Type: "message.created"},
						Delivery: contracts.DispatchCommentDelivery{Attempt: 2, Mode: "steer"},
					},
					earlier: []string{"session:s-beta/1=1 steer sent"},
					pairs:   []string{"message session:s-beta/1 sent"},
				},
			} {
				t.Run(pair.name, func(t *testing.T) {
					lapseAttempt(t, rig.database, pair.post, "session:s-beta", pair.attempt)
					retried := enterPostAttemptMessageRetry(t, rig.handler, pair.post, "steer")
					if retried.Code != http.StatusCreated {
						t.Fatalf("the message Retry: status=%d body=%s, want 201", retried.Code, retried.Body.String())
					}
					if got := decodeBody[model.MessageDelivery](t, retried); got.Attempt != pair.attempt {
						t.Fatalf("the message Retry answered attempt %d, want the lapsed attempt %d", got.Attempt, pair.attempt)
					}
					states := func(comment, message string) []string {
						return append(slices.Clone(pair.pairs),
							fmt.Sprintf("comment session:s-beta/%d %s", pair.attempt, comment),
							fmt.Sprintf("message session:s-beta/%d %s", pair.attempt, message))
					}
					attempts := func(state string) []string {
						return append(slices.Clone(pair.earlier), fmt.Sprintf("session:s-beta/%d=%d steer %s", pair.attempt, pair.attempt, state))
					}
					receipts, mark := len(receiptTypes(t, rig.database, pair.post)), rig.listened.sentCount()
					relayIntentsOnce(t, rig, pair.post, model.IntentPostComment)
					requireSentFrames(t, "the comment intent while the attempt is pending", sentFrames(t, rig, mark))
					requireMovedAttempts(t, "after the comment intent alone", rig.database, pair.post, attempts("pending")...)
					if got, want := intentStates(t, rig.database, pair.post), states("pending", "pending"); !slices.Equal(got, want) {
						t.Errorf("before the message intent's send the intents are %q, want %q", got, want)
					}
					relayIntentsOnce(t, rig, pair.post, model.IntentPostMessage)
					relayIntentsOnce(t, rig, pair.post, model.IntentPostComment)
					frames := sentFrames(t, rig, mark)
					for index := range frames {
						if frames[index].Event.Type == "message.created" {
							frames[index].Event = sentEvent{Type: "message.created"}
						}
						frames[index].Event.Seq = 0
					}
					requireSentFrames(t, "both intents", frames, pair.frame)
					requireMovedAttempts(t, "after both intents", rig.database, pair.post, attempts(outcome.attempt)...)
					if got, want := intentStates(t, rig.database, pair.post), states(outcome.state, outcome.state); !slices.Equal(got, want) {
						t.Errorf("after the send the intents are %q, want %q", got, want)
					}
					if got := receiptTypes(t, rig.database, pair.post)[receipts:]; !slices.Equal(got, []string{"message.delivery"}) {
						t.Errorf("the pair appended the receipts %q, want the one message.delivery", got)
					}
				})
			}
		})
	}
}

func TestReleaseOneRetriesAtTheTargetOfTheMessageStayItsOwn(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	direct := enterPostAttemptDirectMessage(t, rig)
	relaySeededIntents(t, rig.served, rig.database, direct)
	moved := movedMessages(t, rig, "session:s-alpha")[0]
	storetest.CarryRelease1Posts(t, rig.database, direct)
	release1CommentRetry(t, rig, moved, "session:s-alpha", "issue:"+rig.issue, true)
	attempt := release1CommentRetry(t, rig, direct, "session:s-alpha", "agent:s-alpha", false)
	execRows(t, rig.database, 1, `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee,
		                              reason, delivery, connected_only, dedupe_id, claimed_at)
		select 'message', i.post_id, i.target, d.attempt, i.event_id, i.event_owner, i.event_seq, i.addressee,
		       'direct', i.delivery, i.connected_only, i.dedupe_id, i.claimed_at
		from delivery_intents i
		join message_deliveries d on d.message_id = i.post_id and d.comment_target = i.target and d.comment_attempt = i.attempt
		where i.post_id = $1 and i.post_kind = 'comment' and i.attempt = $2
	`, direct, attempt)
	for _, post := range []struct{ name, id string }{
		{"a moved issue message under a comment intent alone", moved},
		{"a direct post that both kinds of intent name", direct},
	} {
		t.Run(post.name, func(t *testing.T) {
			reads := slices.Concat(storetest.PostCommentSideReads, storetest.PostMessageSideReads)
			before, mark := storetest.LaterReleaseRows(t, rig.database, []string{post.id}, reads...), rig.listened.sentCount()
			relayIntentsOnce(t, rig, post.id, model.IntentPostComment, model.IntentPostMessage)
			requireSentFrames(t, "release 1's Retry", sentFrames(t, rig, mark))
			if after := storetest.LaterReleaseRows(t, rig.database, []string{post.id}, reads...); !maps.Equal(after, before) {
				t.Errorf("the relay changed release 1's Retry:\n%s", storetest.LaterReleaseDiff(before, after))
			}
		})
	}
}

func TestADeleteFailsAnEditMentionBeforeAnyRelay(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	posts := movedMessages(t, rig, "session:s-alpha", "session:s-alpha")
	for index, row := range []struct {
		name, route string
		attempt     int
	}{
		{"through the comment route", "/api/v1/comments/", 1},
		{"through the message route", "/api/v1/messages/", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			post := posts[index]
			addMentions(t, rig, post, "s-beta")
			deleted := dispatchRequest(t, rig.handler, http.MethodDelete, row.route+post, nil, "alice")
			if deleted.Code != http.StatusOK {
				t.Fatalf("delete %s: status=%d body=%s, want 200", post, deleted.Code, deleted.Body.String())
			}
			type answeredAttempt struct {
				Target  string  `json:"target"`
				Attempt int     `json:"attempt"`
				State   string  `json:"state"`
				Error   *string `json:"error"`
			}
			answered := decodeBody[struct {
				Deliveries []answeredAttempt `json:"deliveries"`
			}](t, deleted).Deliveries
			at := slices.IndexFunc(answered, func(attempt answeredAttempt) bool {
				return attempt.Attempt == row.attempt && (attempt.Target == "session:s-beta" || attempt.Target == "")
			})
			if at < 0 || answered[at].State != model.DeliveryStateFailed || deref(answered[at].Error) != endedByThePostsDelete {
				t.Errorf("the delete answered the attempts %s, want the mention's attempt %d failed with %q",
					asJSON(t, answered), row.attempt, endedByThePostsDelete)
			}
			want := []string{"session:s-alpha/1=1 steer sent", "session:s-beta/1=2 steer failed: " + endedByThePostsDelete}
			requireMovedAttempts(t, "before any relay", rig.database, post, want...)
			mark := rig.listened.sentCount()
			relayIntentsOnce(t, rig, post, model.IntentPostComment, model.IntentPostMessage)
			requireSentFrames(t, "the deleted post", sentFrames(t, rig, mark))
			requireMovedAttempts(t, "after a relay pass", rig.database, post, want...)
			if got, want := intentStates(t, rig.database, post), []string{"message session:s-alpha/1 sent", "comment session:s-beta/1 failed"}; !slices.Equal(got, want) {
				t.Errorf("after a relay pass the intents are %q, want %q", got, want)
			}
		})
	}
}

func TestEnterPostAttemptUpdatesEnterAfterOwnerAndBeforePost(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.Open(t))
	relayedComment := func(t *testing.T) string {
		post := enterPostAttemptComment(t, rig, "session:s-alpha")
		relayIntentsOnce(t, rig, post, model.IntentPostComment)
		return post
	}
	relayedIssueMessage := func(t *testing.T) string {
		post := createIssueMessage(t, rig.handler, rig.issue, map[string]any{
			"body": "Please check the build.", "target": "session:s-alpha", "delivery": "steer",
		}, "alice").ID
		relayIntentsOnce(t, rig, post, model.IntentPostMessage)
		return post
	}
	relayedDirectMessage := func(t *testing.T) string {
		post := enterPostAttemptDirectMessage(t, rig)
		relayIntentsOnce(t, rig, post, model.IntentPostMessage)
		return post
	}
	for _, site := range []struct {
		name   string
		owned  bool
		status int
		setup  func(t *testing.T) string
		send   func(t *testing.T, handler http.Handler, post string) *httptest.ResponseRecorder
	}{
		{
			name: "a comment reply", owned: true, status: http.StatusCreated, setup: relayedComment,
			send: func(t *testing.T, handler http.Handler, post string) *httptest.ResponseRecorder {
				return bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+post+"/reply", map[string]any{
					"actor": map[string]any{"kind": "session", "id": "s-alpha"}, "attempt": 1, "body": "Looks good.",
				})
			},
		},
		{
			name: "a message reply", owned: true, status: http.StatusCreated, setup: relayedIssueMessage,
			send: func(t *testing.T, handler http.Handler, post string) *httptest.ResponseRecorder {
				return bearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+post+"/reply", map[string]any{
					"actor": map[string]any{"kind": "session", "id": "s-alpha"}, "attempt": 1, "body": "Looks good.",
				})
			},
		},
		{
			name: "a direct message accept", status: http.StatusOK, setup: relayedDirectMessage,
			send: func(t *testing.T, handler http.Handler, post string) *httptest.ResponseRecorder {
				return acceptDelivery(t, handler, post, 1, "s-alpha")
			},
		},
		{
			name: "a comment delete", owned: true, status: http.StatusOK,
			setup: func(t *testing.T) string { return enterPostAttemptComment(t, rig, "session:s-alpha") },
			send: func(t *testing.T, handler http.Handler, post string) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+post, nil, "alice")
			},
		},
		{
			name: "a message delete", owned: true, status: http.StatusOK,
			setup: func(t *testing.T) string {
				return createIssueMessage(t, rig.handler, rig.issue, map[string]any{
					"body": "Please check the build.", "target": "session:s-alpha", "delivery": "steer",
				}, "alice").ID
			},
			send: func(t *testing.T, handler http.Handler, post string) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodDelete, "/api/v1/messages/"+post, nil, "alice")
			},
		},
		{
			name: "a comment edit that adds no mention", owned: true, status: http.StatusOK, setup: relayedComment,
			send: func(t *testing.T, handler http.Handler, post string) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+post,
					map[string]any{"body": "Please review the updated plan."}, "alice")
			},
		},
	} {
		t.Run(site.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			post := site.setup(t)
			handler, pid := oneConnectionHandler(t, rig.served.deps)
			arming, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the arming transaction: %v", err)
			}
			testcleanup.Add(t, func() { _ = arming.Rollback(context.Background()) })
			if _, err := arming.Exec(ctx, `select pg_advisory_xact_lock(x'41524D44'::int, 0)`); err != nil {
				t.Fatalf("hold the arm's key: %v", err)
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- site.send(t, handler, post) }()
			if response, early := storetest.WaitForQueuedBehind(t, arming, pid, answered); early {
				t.Fatalf("%s answered %d without waiting for the arm's key: %s", site.name, response.Code, response.Body.String())
			}
			var touched []string
			var owned bool
			if err := arming.QueryRow(ctx, `
				select coalesce(array_agg(relation::regclass::text || ' ' || mode) filter (where locktype = 'relation' and mode <> 'AccessShareLock'
				           and relation = any(array['messages', 'message_deliveries', 'comments', 'comment_mentions', 'comment_deliveries']::regclass[])), '{}'),
				       coalesce(bool_or(locktype = 'advisory' and granted and classid = x'4F574E52'::int::oid), false)
				from pg_locks where pid = $1
			`, pid).Scan(&touched, &owned); err != nil {
				t.Fatalf("read the locks of backend %d: %v", pid, err)
			}
			if len(touched) != 0 {
				t.Errorf("%s entered after it locked or wrote %v, want no post, mention or attempt row touched first", site.name, touched)
			}
			if site.owned && !owned {
				t.Errorf("%s entered without its owner's lock, want the owner locked first", site.name)
			}
			if err := arming.Rollback(ctx); err != nil {
				t.Fatalf("release the arm's key: %v", err)
			}
			if response := awaitResponse(t, answered); response.Code != site.status {
				t.Fatalf("%s answered %d %s once the key was free, want %d", site.name, response.Code, response.Body.String(), site.status)
			}
		})
	}
}
