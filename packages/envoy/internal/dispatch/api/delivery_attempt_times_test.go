package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASendThatIsNeverTriedKeepsNoFirstTry(t *testing.T) {
	t.Parallel()
	steer := []string{"steer"}
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-takes":  {title: "takes", capabilities: steer},
		"s-outage": {title: "outage", capabilities: steer, answer: readAsBeforeOutage},
	}, nil)
	rig := newIntentRig(t, "NVR", listener, nil, testServerOptions{})
	relay := rig.served.background().RelayIntent
	ctx := t.Context()

	intentOf := func(t *testing.T, post string) model.DeliveryIntent {
		t.Helper()
		intents := intentsOf(t, rig.database, post)
		if len(intents) != 1 {
			t.Fatalf("post %s holds the intents %+v, want one", post, intents)
		}
		return intents[0]
	}
	exec := func(t *testing.T, statement string, args ...any) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	passTheLimit := func(t *testing.T, posts ...string) {
		t.Helper()
		exec(t, `
			update delivery_intents
			set created_at = created_at - make_interval(secs => $2), next_attempt_at = null
			where post_id = any($1::uuid[])
		`, posts, (model.IntentMaxRetryAge + time.Minute).Seconds())
	}
	settle := func(t *testing.T, intent model.DeliveryIntent, state string) model.DeliveryIntent {
		t.Helper()
		outcome, err := relay(ctx, intent, nil, model.Fence{})
		if err != nil || !outcome.Settled {
			t.Fatalf("relay the intent %+v: %+v, %v; want it settled", intent, outcome, err)
		}
		settled := intentOf(t, intent.PostID)
		if settled.State != state || settled.SettledAt == nil {
			t.Fatalf("the relayed intent reads %+v, want it %s with the time it stopped", settled, state)
		}
		return settled
	}
	requireNeverTried := func(t *testing.T, intent model.DeliveryIntent, body string) {
		t.Helper()
		if sends := rig.listened.sendsOf(body); len(sends) != 0 {
			t.Fatalf("the listener took %v, want no send", sends)
		}
		if intent.FirstTriedAt != nil {
			t.Errorf("the intent keeps the first try %v, want none: the listener took no send of it", intent.FirstTriedAt)
		}
	}

	for _, kind := range []struct {
		name, table string
		write       func(t *testing.T, body, session string) string
	}{
		{"a comment", "comments", func(t *testing.T, body, session string) string {
			id, _ := rig.mention(t, body, "session:"+session)
			return id
		}},
		{"a message", "messages", func(t *testing.T, body, session string) string {
			return rig.issueMessage(t, body, "session:"+session)
		}},
	} {
		t.Run(kind.name+" whose limit is over at the relay's first look", func(t *testing.T) {
			post := kind.write(t, t.Name(), "s-takes")
			passTheLimit(t, post)
			intent := intentOf(t, post)
			intent.PastBound = true
			requireNeverTried(t, settle(t, intent, model.IntentFailed), t.Name())
		})
		t.Run(kind.name+" whose limit passes after the relay's first look", func(t *testing.T) {
			post := kind.write(t, t.Name(), "s-takes")
			passTheLimit(t, post)
			requireNeverTried(t, settle(t, intentOf(t, post), model.IntentFailed), t.Name())
		})
		t.Run(kind.name+" whose post is deleted before its send", func(t *testing.T) {
			post := kind.write(t, t.Name(), "s-takes")
			exec(t, `update `+kind.table+` set deleted_at = now(), deleted_by = author where id = $1`, post)
			requireNeverTried(t, settle(t, intentOf(t, post), model.IntentRefused), t.Name())
		})
		t.Run(kind.name+" that waits behind a retried one until its limit", func(t *testing.T) {
			first, second := t.Name()+", first", t.Name()+", second"
			retried, waiting := kind.write(t, first, "s-outage"), kind.write(t, second, "s-outage")
			turn := model.NewSendTurn(nil)
			outcome, err := relay(ctx, intentOf(t, retried), turn, model.Fence{})
			if err != nil || !outcome.Retry {
				t.Fatalf("relay the first post: %+v, %v; want its failed send to be tried again", outcome, err)
			}
			turn.Release(false)
			if outcome, err := relay(ctx, intentOf(t, waiting), model.NewSendTurn(turn), model.Fence{}); !errors.Is(err, model.ErrSendTurnStopped) {
				t.Fatalf("relay the second post behind the stopped turn: %+v, %v; want %v", outcome, err, model.ErrSendTurnStopped)
			}
			tried := intentOf(t, retried).FirstTriedAt
			if tried == nil {
				t.Fatal("the first post's intent has no first try, and the listener took its send")
			}
			passTheLimit(t, retried, waiting)
			for post, body := range map[string]string{retried: first, waiting: second} {
				intent := intentOf(t, post)
				intent.PastBound = true
				settled := settle(t, intent, model.IntentFailed)
				if body == second {
					requireNeverTried(t, settled, body)
				} else if settled.FirstTriedAt == nil || !settled.FirstTriedAt.Equal(*tried) {
					t.Errorf("the first post's intent stopped with the first try %v, want %v", settled.FirstTriedAt, tried)
				}
			}
		})
		t.Run(kind.name+" that is sent", func(t *testing.T) {
			settled := settle(t, intentOf(t, kind.write(t, t.Name(), "s-takes")), model.IntentSent)
			if sends := rig.listened.sendsOf(t.Name()); len(sends) != 1 {
				t.Fatalf("the listener took %v, want one send", sends)
			}
			if settled.FirstTriedAt == nil || settled.FirstTriedAt.After(*settled.SettledAt) {
				t.Errorf("the sent intent has the first try %v and stopped at %v, want a first try before the stop",
					settled.FirstTriedAt, settled.SettledAt)
			}
		})
	}
}

func TestAFirstTryThatCannotBeWrittenMakesNoSend(t *testing.T) {
	t.Parallel()
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-takes": {title: "takes", capabilities: []string{"steer"}},
	}, nil)
	rig := newIntentRig(t, "UNW", listener, nil, testServerOptions{})
	for _, statement := range []string{
		`create function refuse_first_try() returns trigger language plpgsql as $$ begin raise exception 'no first try'; end $$`,
		`create trigger refuse_first_try before update of first_tried_at on delivery_intents
			for each row execute function refuse_first_try()`,
	} {
		if _, err := rig.database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("have the database refuse a first try: %v", err)
		}
	}
	comment, _ := rig.mention(t, t.Name(), "session:s-takes")
	intent := intentsOf(t, rig.database, comment)[0]
	if outcome, err := rig.served.background().RelayIntent(t.Context(), intent, nil, model.Fence{}); err == nil {
		t.Fatalf("the relay answered %+v with its first try refused, want the database's error", outcome)
	}
	if sends := rig.listened.sendsOf(t.Name()); len(sends) != 0 {
		t.Errorf("the listener took %v, want no send without a first try", sends)
	}
	attempts := waitForCommentDeliveries(t, rig.database, comment, "the attempt", func([]model.CommentDelivery) bool { return true })
	if held := intentsOf(t, rig.database, comment)[0]; held.State != model.IntentPending || attempts[0].SessionID != nil {
		t.Errorf("the intent reads %+v and its attempt %+v, want it pending and pinned to no session", held, attempts[0])
	}
}

const attemptTimesLeftOut = "first try left out, stop left out"

func attemptTimes(t *testing.T, delivery map[string]any) string {
	t.Helper()
	written := func(member string) string {
		value, held := delivery[member]
		if !held {
			return "left out"
		}
		at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(value))
		if err != nil {
			t.Fatalf("the attempt %v holds no time in %s: %v", delivery, member, err)
		}
		return at.UTC().Format(time.RFC3339Nano)
	}
	return "first try " + written("first_tried_at") + ", stop " + written("stopped_at")
}

func intentTimes(t *testing.T, database *store.Store, post, target string, attempt int) string {
	t.Helper()
	for _, intent := range intentsOf(t, database, post) {
		if intent.Target != target || intent.Attempt != attempt {
			continue
		}
		if intent.FirstTriedAt == nil || intent.SettledAt == nil {
			t.Fatalf("the intent %+v has no first try or no stop", intent)
		}
		return "first try " + intent.FirstTriedAt.UTC().Format(time.RFC3339Nano) +
			", stop " + intent.SettledAt.UTC().Format(time.RFC3339Nano)
	}
	t.Fatalf("post %s has no intent of attempt %d to %s", post, attempt, target)
	return ""
}

func TestAFailedAttemptServesItsTwoTimes(t *testing.T) {
	t.Parallel()
	rig := newAnswersRig(t)
	world := &asOfThreadWorld{handler: rig.handler, served: rig.served, issue: rig.issue}
	const refuses, takes = "session:s-refuses", "session:s-connected"
	exec := func(t *testing.T, statement string, args ...any) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	requireTimes := func(t *testing.T, what string, doc any, post, target string, attempt int, want string) {
		t.Helper()
		held := postsByID(doc)[post]
		if len(held) == 0 {
			t.Fatalf("%s holds no post %s: %v", what, post, doc)
		}
		deliveries, _ := held[0].object["deliveries"].([]any)
		for _, value := range deliveries {
			delivery, _ := value.(map[string]any)
			if fmt.Sprint(delivery["attempt"]) != strconv.Itoa(attempt) || delivery["target"] != nil && delivery["target"] != target {
				continue
			}
			if got := attemptTimes(t, delivery); got != want {
				t.Errorf("%s: attempt %d to %s reads %q, want %q", what, attempt, target, got, want)
			}
			return
		}
		t.Fatalf("%s holds no attempt %d to %s of post %s: %v", what, attempt, target, post, deliveries)
	}

	asked := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/asks", map[string]any{
		"question": "Which session takes this?", "asked_of": "alice", "actor": sessionActor(),
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	ask := decodeBody[model.Ask](t, asked).ID
	comment := createThreadComment(t, rig.handler, rig.issue, map[string]any{
		"body": "A reply that mentions two sessions.", "ask_id": ask,
		"mentions": []map[string]any{{"target": refuses}, {"target": takes}},
	}, "alice").ID
	broadcast := postBroadcast(t, rig.handler, map[string]any{
		"body": "A broadcast that one session refuses.", "delivery": "steer", "session_ids": []string{"s-refuses", "s-connected"},
	}, "alice")
	if broadcast.Code != http.StatusCreated {
		t.Fatalf("broadcast: status=%d body=%s", broadcast.Code, broadcast.Body.String())
	}
	sent := decodeBody[broadcastResponse](t, broadcast)
	refusedCopy, takenCopy := sent.Recipients[0].Message.ID, sent.Recipients[1].Message.ID
	awaitIntentsSettled(t, rig.database, comment, refusedCopy, takenCopy)
	created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/messages",
		map[string]any{"body": "A message that its session refuses.", "target": refuses, "delivery": "steer"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("message: status=%d body=%s", created.Code, created.Body.String())
	}
	refusedMessage := decodeBody[model.Message](t, created).ID
	takenMessage := rig.issueMessage(t, "A message that its session takes.", takes)

	posts := []struct {
		name, refused, taken, retry string
		retried                     map[string]any
		reads                       []string
	}{
		{
			name: "a mention", refused: comment, taken: comment, retry: "/api/v1/comments/" + comment + "/deliveries",
			retried: map[string]any{"delivery": "steer", "target": refuses},
			reads: []string{
				"/api/v1/comments/" + comment, "/api/v2/comments/" + comment,
				"/api/v1/issues/" + rig.issue + "/comments", "/api/v2/issues/" + rig.issue + "/comments?limit=200",
				"/api/v1/asks/" + ask, "/api/v1/inbox?assignee=me", "/api/v2/me/inbox",
			},
		},
		{
			name: "a message", refused: refusedMessage, taken: takenMessage, retry: "/api/v1/messages/" + refusedMessage + "/deliveries",
			retried: map[string]any{"delivery": "steer"},
			reads:   []string{"/api/v1/issues/" + rig.issue + "/messages", "/api/v2/issues/" + rig.issue + "/messages?limit=200"},
		},
		{
			name: "a broadcast's copy", refused: refusedCopy, taken: takenCopy, retry: "/api/v1/messages/" + refusedCopy + "/deliveries",
			retried: map[string]any{"delivery": "steer"},
			reads:   []string{"/api/v1/broadcasts/" + sent.ID, "/api/v2/broadcasts/" + sent.ID},
		},
	}

	doc, err := decodeAsOfBody(created.Body.Bytes())
	if err != nil {
		t.Fatalf("decode the new message's answer: %v", err)
	}
	requireTimes(t, "the new message's answer", doc, refusedMessage, refuses, 1, intentTimes(t, rig.database, refusedMessage, refuses, 1))

	for _, post := range posts {
		t.Run(post.name, func(t *testing.T) {
			for _, read := range post.reads {
				doc := world.readNow(t, read)
				requireTimes(t, "GET "+read, doc, post.refused, refuses, 1, intentTimes(t, rig.database, post.refused, refuses, 1))
				requireTimes(t, "GET "+read, doc, post.taken, takes, 1, attemptTimesLeftOut)
			}
			if post.name != "a mention" {
				for _, version := range []string{"v1", "v2"} {
					read := "/api/" + version + "/messages/" + post.refused
					requireTimes(t, "GET "+read, world.readNow(t, read), post.refused, refuses, 1, intentTimes(t, rig.database, post.refused, refuses, 1))
				}
			}
			answer := dispatchRequest(t, rig.handler, http.MethodPost, post.retry, post.retried, "alice")
			if answer.Code != http.StatusCreated {
				t.Fatalf("POST %s: status=%d body=%s", post.retry, answer.Code, answer.Body.String())
			}
			if got, want := attemptTimes(t, decodeBody[map[string]any](t, answer)), intentTimes(t, rig.database, post.refused, refuses, 2); got != want {
				t.Errorf("the Retry answers %q, want %q", got, want)
			}
		})
	}

	const commentAt, messageAt = "/api/v1/comments/", "/api/v1/messages/"
	t.Run("a message to a role, on no issue", func(t *testing.T) {
		const role, held = "role:reviewer", "s-held-the-role"
		var message string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			insert into messages (author, body, target) values ('{"kind": "user", "id": "alice"}', 'Can this ship?', $1) returning id::text
		`, role).Scan(&message); err != nil {
			t.Fatalf("write the message: %v", err)
		}
		exec(t, `
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, error)
			values ($1, 1, 'steer', $2, 'failed', 'the listener did not answer'), ($1, 2, 'steer', '', 'failed', 'no session holds the role')
		`, message, held)
		exec(t, `
			insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, state,
				created_at, first_tried_at, settled_at)
			select $2, $1, $3::text, attempt, $3::text, 'direct', 'steer', gen_random_uuid()::text, 'failed',
				now() - interval '9 days', now() - interval '8 days', now() - attempt * interval '1 day'
			from generate_series(1, 2) attempt
		`, message, model.IntentPostMessage, role)
		for _, read := range []string{messageAt + message, "/api/v2/messages/" + message, "/api/v1/agents/" + held + "/messages"} {
			doc := world.readNow(t, read)
			for attempt := 1; attempt <= 2; attempt++ {
				requireTimes(t, "GET "+read, doc, message, role, attempt, intentTimes(t, rig.database, message, role, attempt))
			}
		}
	})
	refused := []string{comment, refusedMessage, refusedCopy}
	readsAtACut := map[string][]string{
		comment:        {commentAt + comment, "/api/v2/me/inbox"},
		refusedMessage: {messageAt + refusedMessage},
		refusedCopy:    {messageAt + refusedCopy},
	}
	t.Run("a read of a moment before the stop", func(t *testing.T) {
		world.settle(t)
		before := databaseCut(t, rig.database)
		awaitDatabasePast(t, rig.database, before.Time())
		exec(t, `
			update delivery_intents set settled_at = clock_timestamp()
			where post_id = any($1::uuid[]) and state = 'failed'
		`, refused)
		world.settle(t)
		after := databaseCut(t, rig.database)
		awaitDatabasePast(t, rig.database, after.Time())
		for post, reads := range readsAtACut {
			for _, read := range reads {
				doc, _ := world.readAt(t, read, before)
				requireTimes(t, "GET "+read+" before the stop", doc, post, refuses, 1, attemptTimesLeftOut)
				doc, _ = world.readAt(t, read, after)
				requireTimes(t, "GET "+read+" after the stop", doc, post, refuses, 1, intentTimes(t, rig.database, post, refuses, 1))
			}
		}
	})
	t.Run("a first try that no send made", func(t *testing.T) {
		const stamped = `
			update delivery_intents set last_error = $2, attempt_count = $3 where post_id = $1 and attempt = 1 and state = 'failed'`
		exec(t, stamped, refusedMessage, intentPastBoundText, 0)
		_, stop, _ := strings.Cut(intentTimes(t, rig.database, refusedMessage, refuses, 1), ", stop ")
		requireTimes(t, "the message", world.readNow(t, messageAt+refusedMessage), refusedMessage, refuses, 1, "first try left out, stop "+stop)
		exec(t, stamped, comment, mentionSupersededError, 1)
		requireTimes(t, "the comment, tried once before its Retry was taken", world.readNow(t, commentAt+comment), comment, refuses, 1,
			intentTimes(t, rig.database, comment, refuses, 1))
	})
	t.Run("an attempt that failed after its send ended", func(t *testing.T) {
		exec(t, `update comment_deliveries set state = 'failed', error = 'side turn failed' where comment_id = $1 and target = $2`, comment, takes)
		exec(t, `update message_deliveries set state = 'failed', error = 'side turn failed' where message_id = $1`, takenMessage)
		requireTimes(t, "the comment", world.readNow(t, commentAt+comment), comment, takes, 1, attemptTimesLeftOut)
		requireTimes(t, "the message", world.readNow(t, messageAt+takenMessage), takenMessage, takes, 1, attemptTimesLeftOut)
	})
	t.Run("an attempt with no intent", func(t *testing.T) {
		exec(t, `delete from delivery_intents where post_id = any($1::uuid[])`, refused)
		requireTimes(t, "the comment", world.readNow(t, commentAt+comment), comment, refuses, 1, attemptTimesLeftOut)
		for _, message := range []string{refusedMessage, refusedCopy} {
			requireTimes(t, "the message", world.readNow(t, messageAt+message), message, refuses, 1, attemptTimesLeftOut)
		}
	})
}

func TestAMessageReplacedInAnotherModeSaysWhetherItMayHaveBeenDelivered(t *testing.T) {
	t.Parallel()
	modes := []string{"steer", "btw"}
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-takes":  {title: "takes", capabilities: modes},
		"s-outage": {title: "outage", capabilities: modes, answer: readAsBeforeOutage},
	}, nil)
	rig := newIntentRig(t, "RPL", listener, nil, testServerOptions{})
	relayFirst := func(t *testing.T, message string) model.IntentOutcome {
		t.Helper()
		for _, intent := range intentsOf(t, rig.database, message) {
			if intent.Attempt != 1 {
				continue
			}
			outcome, err := rig.served.background().RelayIntent(t.Context(), intent, nil, model.Fence{})
			if err != nil {
				t.Fatalf("relay the first attempt of %s: %v", message, err)
			}
			return outcome
		}
		t.Fatalf("message %s has no intent of attempt 1", message)
		return model.IntentOutcome{}
	}
	for _, row := range []struct {
		name, session string
		tried, lapsed bool
		reason        string
	}{
		{name: "the relay ends one it never tried", session: "s-takes", reason: replacedUntried},
		{name: "the Retry ends one that was never tried", session: "s-takes", lapsed: true, reason: replacedUntried},
		{name: "the relay ends one it tried", session: "s-outage", tried: true,
			reason: replacedTried},
		{name: "the Retry ends one that was tried", session: "s-outage", tried: true, lapsed: true,
			reason: replacedTried},
	} {
		t.Run(row.name, func(t *testing.T) {
			target := "session:" + row.session
			message := rig.issueMessage(t, t.Name(), target)
			if row.tried {
				if outcome := relayFirst(t, message); !outcome.Retry {
					t.Fatalf("the first try answered %+v, want it to be tried again", outcome)
				}
			}
			if row.lapsed {
				if _, err := rig.database.Pool.Exec(t.Context(), `
					update message_deliveries set session_id = $2, claimed_at = now() - interval '1 hour' where message_id = $1
				`, message, row.session); err != nil {
					t.Fatalf("leave the attempt to no sender: %v", err)
				}
			}
			retried := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+message+"/deliveries",
				map[string]any{"delivery": "btw"}, "alice")
			if retried.Code != http.StatusCreated {
				t.Fatalf("send it as btw instead: status=%d body=%s", retried.Code, retried.Body.String())
			}
			if !row.lapsed {
				if outcome := relayFirst(t, message); !outcome.Settled {
					t.Fatalf("the replaced attempt's relay answered %+v, want it settled", outcome)
				}
			}
			read := decodeBody[struct {
				Message struct {
					Deliveries []map[string]any `json:"deliveries"`
				} `json:"message"`
			}](t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/messages/"+message, nil, "alice"))
			if len(read.Message.Deliveries) != 2 {
				t.Fatalf("the message reads the attempts %v, want two", read.Message.Deliveries)
			}
			replaced := read.Message.Deliveries[0]
			if replaced["state"] != model.DeliveryStateFailed || replaced["error"] != row.reason {
				t.Errorf("the replaced attempt reads %v with the reason %q, want failed with %q", replaced["state"], replaced["error"], row.reason)
			}
			times := attemptTimes(t, replaced)
			if never := strings.HasPrefix(times, "first try left out"); never == row.tried || strings.HasSuffix(times, "stop left out") {
				t.Errorf("the replaced attempt reads %q, want its stop, and its first try only where it was tried", times)
			}
		})
	}
}

const (
	replacedUntried = "not sent: replaced by a retry in another mode"
	replacedTried   = "superseded by a retry in another mode; it may already have been delivered"

	mentionGoneTried  = "the comment no longer mentions this target; the mention may already have been delivered"
	documentGoneTried = "the document is gone; the mention may already have been delivered"
	overtakenTried    = "a later attempt of this mention superseded it; the mention may already have been delivered"
)

func attemptTable(kind string) (table, post, unpinned string) {
	if kind == model.IntentPostComment {
		return "comment_deliveries", "comment_id", "null"
	}
	return "message_deliveries", "message_id", "''"
}

func (rig *intentRig) execute(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func (rig *intentRig) attemptOf(t *testing.T, intent model.DeliveryIntent) (session, whole string) {
	t.Helper()
	table, post, _ := attemptTable(intent.PostKind)
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select coalesce(d.session_id, ''), to_jsonb(d)::text from `+table+` d where d.`+post+` = $1 and d.attempt = $2
	`, intent.PostID, intent.Attempt).Scan(&session, &whole); err != nil {
		t.Fatalf("read attempt %d of post %s: %v", intent.Attempt, intent.PostID, err)
	}
	return session, whole
}

func (rig *intentRig) lapseTheClaim(t *testing.T, intent model.DeliveryIntent) {
	t.Helper()
	table, post, _ := attemptTable(intent.PostKind)
	rig.execute(t, `
		update `+table+` set claimed_at = now() - interval '1 hour', created_at = now() - interval '1 hour'
		where `+post+` = $1 and attempt = $2
	`, intent.PostID, intent.Attempt)
}

func (rig *intentRig) stateOf(t *testing.T, intent model.DeliveryIntent) (state, whole string) {
	t.Helper()
	_, whole = rig.attemptOf(t, intent)
	var read struct{ State string }
	if err := json.Unmarshal([]byte(whole), &read); err != nil {
		t.Fatalf("decode the attempt %s: %v", whole, err)
	}
	return read.State, whole
}

func (rig *intentRig) post(t *testing.T, kind, target string) model.DeliveryIntent {
	t.Helper()
	if kind == model.IntentPostMessage {
		return rig.intentOfAttempt(t, rig.issueMessage(t, t.Name(), target), 1)
	}
	comment, _ := rig.mention(t, t.Name(), target)
	return rig.intentOfAttempt(t, comment, 1)
}

type relayAnswered struct {
	outcome model.IntentOutcome
	err     error
}

func (rig *intentRig) relayToItsTurn(
	t *testing.T, intent model.DeliveryIntent, fence model.Fence,
) (release func(sent bool), answered <-chan relayAnswered) {
	t.Helper()
	table, post, unpinned := attemptTable(intent.PostKind)
	rig.execute(t, `update `+table+` set session_id = `+unpinned+` where `+post+` = $1 and attempt = $2`, intent.PostID, intent.Attempt)
	before := model.NewSendTurn(nil)
	t.Cleanup(func() { before.Release(false) })
	answer := make(chan relayAnswered, 1)
	go func() {
		outcome, err := rig.served.background().RelayIntent(t.Context(), intent, model.NewSendTurn(before), fence)
		answer <- relayAnswered{outcome, err}
	}()
	testwait.UntilBeforeAnswer(t, "the relay to pin its session, which it does last before its turn", "the relay", answer,
		func() (string, bool) {
			session, _ := rig.attemptOf(t, intent)
			return session, session != ""
		})
	return before.Release, answer
}

func (rig *intentRig) intentOfAttempt(t *testing.T, post string, attempt int) model.DeliveryIntent {
	t.Helper()
	for _, intent := range intentsOf(t, rig.database, post) {
		if intent.Attempt == attempt {
			return intent
		}
	}
	t.Fatalf("post %s has no intent of attempt %d", post, attempt)
	return model.DeliveryIntent{}
}

func (rig *intentRig) sendKeysOf(body string) []string {
	var keys []string
	for _, send := range rig.listened.sendsOf(body) {
		keys = append(keys, send.idempotencyKey)
	}
	return keys
}

func TestAnAttemptThatEndsWhileItsRelayWaitsIsNotSent(t *testing.T) {
	t.Parallel()
	modes := []string{"steer", "btw"}
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-takes":  {title: "takes", capabilities: modes},
		"s-outage": {title: "outage", capabilities: modes, answer: readAsBeforeOutage},
	}, nil)
	rig := newIntentRig(t, "END", listener, nil, testServerOptions{})
	for _, row := range []struct {
		name, kind       string
		tried, overtaken bool
		reason           string
	}{
		{"a message replaced before its first try", model.IntentPostMessage, false, false, replacedUntried},
		{"a message replaced before its second try", model.IntentPostMessage, true, false, replacedTried},
		{"a mention removed before its first try", model.IntentPostComment, false, false, undeliverableMentionGone},
		{"a mention removed before its second try", model.IntentPostComment, true, false, mentionGoneTried},
		{"a mention overtaken before its first try", model.IntentPostComment, false, true, mentionSupersededError},
	} {
		t.Run(row.name, func(t *testing.T) {
			session := "s-takes"
			if row.tried {
				session = "s-outage"
			}
			var post string
			if row.kind == model.IntentPostMessage {
				post = rig.issueMessage(t, t.Name(), "session:"+session)
			} else {
				post, _ = rig.mention(t, t.Name(), "session:"+session)
			}
			relay := func(attempt int) model.IntentOutcome {
				t.Helper()
				outcome, err := rig.served.background().RelayIntent(t.Context(), rig.intentOfAttempt(t, post, attempt), nil, model.Fence{})
				if err != nil {
					t.Fatalf("relay attempt %d of %s: %v", attempt, post, err)
				}
				return outcome
			}
			if row.tried {
				if outcome := relay(1); !outcome.Retry {
					t.Fatalf("the first try answered %+v, want it to be tried again", outcome)
				}
			}
			intent := rig.intentOfAttempt(t, post, 1)
			release, answered := rig.relayToItsTurn(t, intent, model.Fence{})

			if row.overtaken {
				retried := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+post+"/deliveries",
					map[string]any{"delivery": "steer"}, "alice")
				if retried.Code != http.StatusCreated {
					t.Fatalf("retry the mention: status=%d body=%s", retried.Code, retried.Body.String())
				}
				relay(2)
			}
			rig.lapseTheClaim(t, intent)
			if row.kind == model.IntentPostMessage {
				retried := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+post+"/deliveries",
					map[string]any{"delivery": "btw"}, "alice")
				if retried.Code != http.StatusCreated {
					t.Fatalf("send it as btw instead: status=%d body=%s", retried.Code, retried.Body.String())
				}
			} else {
				if !row.overtaken {
					rig.execute(t, `delete from comment_mentions where comment_id = $1`, post)
				}
				if err := rig.served.settleOwedDeliveries(t.Context()); err != nil {
					t.Fatalf("sweep the attempt that nothing sends any more: %v", err)
				}
			}
			_, ended := rig.attemptOf(t, intent)
			want := rig.sendKeysOf(t.Name())

			release(true)
			answer := testwait.Receive(t, "the relay whose attempt ended before its turn", answered)
			if got := rig.sendKeysOf(t.Name()); !slices.Equal(got, want) {
				t.Errorf("the listener took the sends %v, want only the %v from before the attempt ended", got, want)
			}
			if answer.err != nil || !answer.outcome.Settled || answer.outcome.State != model.IntentFailed {
				t.Errorf("the relay answered %+v, %v; want its intent settled failed", answer.outcome, answer.err)
			}
			if _, after := rig.attemptOf(t, intent); after != ended {
				t.Errorf("the stopped relay left the attempt as %s, want it as it ended: %s", after, ended)
			}
			var read struct{ State, Error string }
			if err := json.Unmarshal([]byte(ended), &read); err != nil {
				t.Fatalf("decode the ended attempt %s: %v", ended, err)
			}
			if read.State != model.DeliveryStateFailed || read.Error != row.reason {
				t.Errorf("the attempt ended %s with the reason %q, want failed with %q", read.State, read.Error, row.reason)
			}
			settled := rig.intentOfAttempt(t, post, 1)
			if settled.State != model.IntentFailed || deref(settled.LastError) != row.reason {
				t.Errorf("the intent ended %s with the reason %q, want failed with its attempt's %q", settled.State, deref(settled.LastError), row.reason)
			}
			if first := settled.FirstTriedAt; (first != nil) != row.tried {
				t.Errorf("the ended attempt's intent has the first try %v, want one only where it was tried", first)
			}

			if row.kind == model.IntentPostMessage {
				relay(2)
				want = append(want, model.MessageIdempotencyKey(post, "btw"))
			}
			if got := rig.sendKeysOf(t.Name()); !slices.Equal(got, want) {
				t.Errorf("the listener took the sends %v in the end, want %v", got, want)
			}
		})
	}
}

func TestAnAttemptAnotherSenderTookStopsItsRelay(t *testing.T) {
	t.Parallel()
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-takes": {title: "takes", capabilities: []string{"steer"}},
	}, nil)
	rig := newIntentRig(t, "OTH", listener, nil, testServerOptions{})
	for _, kind := range []string{model.IntentPostComment, model.IntentPostMessage} {
		t.Run(kind, func(t *testing.T) {
			intent := rig.post(t, kind, "session:s-takes")
			release, answered := rig.relayToItsTurn(t, intent, model.Fence{})
			table, post, _ := attemptTable(kind)
			rig.execute(t, `update `+table+` set claimed_at = clock_timestamp() where `+post+` = $1`, intent.PostID)
			_, taken := rig.attemptOf(t, intent)

			release(true)
			answer := testwait.Receive(t, "the relay whose attempt another sender took", answered)
			if !errors.Is(answer.err, model.ErrSendTurnStopped) {
				t.Errorf("the relay answered %+v, %v; want %v", answer.outcome, answer.err, model.ErrSendTurnStopped)
			}
			if got := rig.sendKeysOf(t.Name()); len(got) != 0 {
				t.Errorf("the listener took the sends %v, want none of an attempt another sender holds", got)
			}
			if _, after := rig.attemptOf(t, intent); after != taken {
				t.Errorf("the relay left the attempt as %s, want it as the other sender took it: %s", after, taken)
			}
			if held := rig.intentOfAttempt(t, intent.PostID, 1); held.State != model.IntentPending || held.FirstTriedAt != nil {
				t.Errorf("the intent reads %+v, want it pending with no first try", held)
			}
		})
	}
}

func TestATryHoldsItsAttemptThroughItsSend(t *testing.T) {
	t.Parallel()
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-takes": {title: "takes", capabilities: []string{"steer"}},
	}, nil)
	rig := newIntentRig(t, "THR", listener, nil, testServerOptions{})
	requireSentOnce := func(t *testing.T, intent model.DeliveryIntent, answered <-chan relayAnswered) {
		t.Helper()
		answer := testwait.Receive(t, "the relay that sent", answered)
		if answer.err != nil || !answer.outcome.Settled || answer.outcome.State != model.IntentSent {
			t.Errorf("the relay answered %+v, %v; want its intent settled sent", answer.outcome, answer.err)
		}
		if got, want := rig.sendKeysOf(t.Name()), []string{intent.DedupeID}; !slices.Equal(got, want) {
			t.Errorf("the listener took the sends %v, want one: %v", got, want)
		}
		if state, whole := rig.stateOf(t, intent); state != model.DeliveryStateSent {
			t.Errorf("the attempt reads %s, want it sent", whole)
		}
	}
	t.Run("the sweep during the send of an attempt whose claim had lapsed", func(t *testing.T) {
		intent := rig.post(t, model.IntentPostComment, "session:s-takes")
		release, answered := rig.relayToItsTurn(t, intent, model.Fence{})
		rig.lapseTheClaim(t, intent)
		answer := rig.listened.hold(t)
		release(true)
		testwait.UntilBeforeAnswer(t, "the send to reach the listener", "the relay", answered, func() ([]string, bool) {
			keys := rig.sendKeysOf(t.Name())
			return keys, len(keys) > 0
		})
		rig.execute(t, `delete from comment_mentions where comment_id = $1`, intent.PostID)
		if err := rig.served.settleOwedDeliveries(t.Context()); err != nil {
			t.Fatalf("sweep during the send: %v", err)
		}
		if state, whole := rig.stateOf(t, intent); state != model.DeliveryStatePending {
			t.Errorf("the sweep during the send left the attempt as %s, want it pending: its relay holds it", whole)
		}
		answer()
		requireSentOnce(t, intent, answered)
	})
	for _, kind := range []string{model.IntentPostComment, model.IntentPostMessage} {
		t.Run("a renewal of the "+kind+"'s claim that the stamp waits behind", func(t *testing.T) {
			intent := rig.post(t, kind, "session:s-takes")
			release, answered := rig.relayToItsTurn(t, intent, model.Fence{})
			renewal, err := rig.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the renewal: %v", err)
			}
			t.Cleanup(func() { _ = renewal.Rollback(context.Background()) })
			table, post, _ := attemptTable(kind)
			if _, err := renewal.Exec(t.Context(), `
				with renewed as (update `+table+` set claimed_at = now() where `+post+` = $1 returning claimed_at)
				update delivery_intents set claimed_at = (select claimed_at from renewed) where id = $2
			`, intent.PostID, intent.ID); err != nil {
				t.Fatalf("renew the claim: %v", err)
			}
			release(true)
			testwait.UntilBeforeAnswer(t, "the stamp to wait behind the renewal", "the relay", answered, func() (int, bool) {
				waiting, err := storetest.LockWaiters(t.Context(), renewal)
				if err != nil {
					t.Fatalf("count the backends behind the renewal: %v", err)
				}
				return waiting, waiting > 0
			})
			if err := renewal.Commit(t.Context()); err != nil {
				t.Fatalf("commit the renewal: %v", err)
			}
			requireSentOnce(t, intent, answered)
		})
	}
}

//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestARelayThatLosesItsHoldBeforeItsTurnWritesNothing(t *testing.T) {
	logged := captureLog(t)
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-takes": {title: "takes", capabilities: []string{"steer"}},
	}, nil)
	rig := newIntentRig(t, "HLD", listener, nil, testServerOptions{})
	for _, kind := range []string{model.IntentPostComment, model.IntentPostMessage} {
		for turn, sent := range map[string]bool{"its turn comes": true, "the send before it did not go out": false} {
			t.Run(kind+", "+turn, func(t *testing.T) {
				intent := rig.post(t, kind, "session:s-takes")
				errLost := errors.New("the publisher hold was lost")
				var lost atomic.Bool
				release, answered := rig.relayToItsTurn(t, intent, model.Fence{Hold: func(context.Context, pgx.Tx) error {
					if lost.Load() {
						return errLost
					}
					return nil
				}})
				_, pinned := rig.attemptOf(t, intent)
				before := len(logged.String())
				lost.Store(true)
				release(sent)
				answer := testwait.Receive(t, "the relay that lost its hold before its turn", answered)
				if got := rig.sendKeysOf(t.Name()); len(got) != 0 {
					t.Errorf("the listener took the sends %v, want none from a process past its hold", got)
				}
				if !errors.Is(answer.err, errLost) {
					t.Errorf("the relay answered %+v, %v; want %v", answer.outcome, answer.err, errLost)
				}
				held := rig.intentOfAttempt(t, intent.PostID, 1)
				if held.State != model.IntentPending || held.FirstTriedAt != nil {
					t.Errorf("the intent reads %+v, want it pending with no first try", held)
				}
				if _, after := rig.attemptOf(t, intent); after != pinned {
					t.Errorf("a process past its hold left the attempt as %s, want it as the new holder may use it: %s", after, pinned)
				}
				if lines := logged.String()[before:]; strings.Contains(lines, "level=ERROR") {
					t.Errorf("the lost hold logged an error of its own: %s", lines)
				}
			})
		}
	}
}

func TestAMentionThatDispatchGivesUpSaysWhetherItMayHaveBeenDelivered(t *testing.T) {
	t.Parallel()
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-takes": {title: "takes", capabilities: []string{"steer"}},
	}, nil)
	rig := newIntentRig(t, "GVU", listener, nil, testServerOptions{})
	relay := func(t *testing.T, intent model.DeliveryIntent, want string) {
		t.Helper()
		outcome, err := rig.served.background().RelayIntent(t.Context(), intent, nil, model.Fence{})
		if err != nil || !outcome.Settled || outcome.State != want {
			t.Fatalf("relay attempt %d of %s: %+v, %v; want it settled %s", intent.Attempt, intent.PostID, outcome, err, want)
		}
	}
	sweep := func(t *testing.T) {
		t.Helper()
		if err := rig.served.settleOwedDeliveries(t.Context()); err != nil {
			t.Fatalf("sweep: %v", err)
		}
	}
	const writeFirstTry = `update delivery_intents set first_tried_at = now() where id = $1`
	requireReason := func(t *testing.T, intent model.DeliveryIntent, reason string) map[string]any {
		t.Helper()
		if receipts := commentDeliveryReceipts(t, rig.database, intent.PostID, intent.Target, 1); !strings.HasPrefix(receipts, "failed/"+reason+"/") ||
			strings.Contains(receipts, " | ") {
			t.Errorf("the attempt's receipts are %q, want one, failed with %q", receipts, reason)
		}
		read := decodeBody[any](t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/comments/"+intent.PostID, nil, "alice"))
		deliveries, _ := postsByID(read)[intent.PostID][0].object["deliveries"].([]any)
		if len(deliveries) == 0 {
			t.Fatalf("the comment reads no deliveries: %v", read)
		}
		served, _ := deliveries[0].(map[string]any)
		if served["attempt"] != float64(1) || served["state"] != model.DeliveryStateFailed || served["error"] != reason {
			t.Errorf("the comment serves %v, want attempt 1 failed with %q", served, reason)
		}
		return served
	}
	for _, end := range []struct {
		name           string
		by             func(t *testing.T, comment string)
		untried, tried string
	}{
		{"its mention was removed", func(t *testing.T, comment string) {
			rig.execute(t, `delete from comment_mentions where comment_id = $1`, comment)
		}, undeliverableMentionGone, mentionGoneTried},
		{"its Retry was delivered", func(t *testing.T, comment string) {
			retried := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
				map[string]any{"delivery": "steer"}, "alice")
			if retried.Code != http.StatusCreated {
				t.Fatalf("retry the mention: status=%d body=%s", retried.Code, retried.Body.String())
			}
			relay(t, rig.intentOfAttempt(t, comment, 2), model.IntentSent)
		}, mentionSupersededError, overtakenTried},
	} {
		for writer, swept := range map[string]bool{"the sweep": true, "the relay": false} {
			for try, tried := range map[string]bool{"tried": true, "never tried": false} {
				t.Run(end.name+", "+writer+", "+try, func(t *testing.T) {
					intent := rig.post(t, model.IntentPostComment, "session:s-takes")
					reason := end.untried
					if tried {
						rig.execute(t, writeFirstTry, intent.ID)
						reason = end.tried
					}
					end.by(t, intent.PostID)
					ends := model.IntentRefused
					if swept {
						ends = model.IntentFailed
						rig.lapseTheClaim(t, intent)
						sweep(t)
						if state, whole := rig.stateOf(t, intent); state != model.DeliveryStateFailed {
							t.Fatalf("the sweep left the attempt as %s, want it failed", whole)
						}
					}
					relay(t, intent, ends)

					served := requireReason(t, intent, reason)
					settled := rig.intentOfAttempt(t, intent.PostID, 1)
					if deref(settled.LastError) != reason {
						t.Errorf("the intent ended with the reason %q, want %q", deref(settled.LastError), reason)
					}
					want := "first try left out, stop " + settled.SettledAt.UTC().Format(time.RFC3339Nano)
					if tried {
						want = intentTimes(t, rig.database, intent.PostID, intent.Target, 1)
					}
					if got := attemptTimes(t, served); got != want {
						t.Errorf("the comment serves %q, want %q", got, want)
					}
				})
			}
		}
		t.Run(end.name+", an attempt an older build left with no intent", func(t *testing.T) {
			intent := rig.post(t, model.IntentPostComment, "session:s-takes")
			end.by(t, intent.PostID)
			asAnOlderBuildsAttempt(t, rig.database, intent.PostID, 1, time.Hour)
			sweep(t)
			requireReason(t, intent, end.tried)
		})
		t.Run(end.name+", a first try written while the sweep waits for the attempt", func(t *testing.T) {
			intent := rig.post(t, model.IntentPostComment, "session:s-takes")
			end.by(t, intent.PostID)
			rig.lapseTheClaim(t, intent)
			trying, err := rig.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the try: %v", err)
			}
			t.Cleanup(func() { _ = trying.Rollback(context.Background()) })
			if _, err := trying.Exec(t.Context(), `select 1 from comment_deliveries where comment_id = $1 and attempt = 1 for update`, intent.PostID); err != nil {
				t.Fatalf("lock the attempt: %v", err)
			}
			if _, err := trying.Exec(t.Context(), writeFirstTry, intent.ID); err != nil {
				t.Fatalf("write the first try: %v", err)
			}
			swept := make(chan error, 1)
			go func() { swept <- rig.served.settleOwedDeliveries(t.Context()) }()
			testwait.UntilBeforeAnswer(t, "the sweep to wait for the attempt", "the sweep", swept, func() (int, bool) {
				waiting, err := storetest.LockWaiters(t.Context(), trying)
				if err != nil {
					t.Fatalf("count the backends behind the try: %v", err)
				}
				return waiting, waiting > 0
			})
			if err := trying.Commit(t.Context()); err != nil {
				t.Fatalf("commit the first try: %v", err)
			}
			if err := testwait.Receive(t, "the sweep behind the try", swept); err != nil {
				t.Fatalf("sweep: %v", err)
			}
			requireReason(t, intent, end.tried)
		})
	}
	for try, tried := range map[string]bool{"tried": true, "never tried": false} {
		t.Run("its document is no project's, "+try, func(t *testing.T) {
			document := createProjectDocument(t, rig.handler, "GVU", t.Name(), "# Runbook\n\nStep one.\n").ID
			posted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+document+"/comments",
				map[string]any{"body": t.Name(), "mentions": []map[string]any{{"target": "session:s-takes"}}}, "alice")
			if posted.Code != http.StatusCreated {
				t.Fatalf("comment on the document: status=%d body=%s", posted.Code, posted.Body.String())
			}
			intent := rig.intentOfAttempt(t, decodeMentionedComment(t, posted).ID, 1)
			reason := undeliverableDocumentGone
			if tried {
				rig.execute(t, writeFirstTry, intent.ID)
				reason = documentGoneTried
			}
			rig.execute(t, `update artifacts set issue_key = $2 where id = $1::uuid`, document, rig.issue)
			attempt := rig.served.relayedAttemptOf(intent)
			if found, err := attempt.load(t.Context()); err != nil || !found {
				t.Fatalf("load the comment: found %v, %v", found, err)
			}
			if state, err := attempt.inspectAndClaim(t.Context()); err != nil || state.refuseReason != reason {
				t.Errorf("the relay refuses the attempt with %q, %v; want %q", state.refuseReason, err, reason)
			}
		})
	}
}

func TestARetryInAnotherModeWaitsForTheFirstTryBesideIt(t *testing.T) {
	t.Parallel()
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-takes": {title: "takes", capabilities: []string{"steer", "btw"}},
	}, nil)
	rig := newIntentRig(t, "BSD", listener, nil, testServerOptions{})
	retryBehind := func(t *testing.T, message string, holder pgx.Tx) <-chan *httptest.ResponseRecorder {
		t.Helper()
		retried := rig.inBackground(t, http.MethodPost, "/api/v1/messages/"+message+"/deliveries", map[string]any{"delivery": "btw"})
		testwait.UntilBeforeAnswer(t, "the Retry to wait for the first try's transaction", "the Retry", retried, func() (int, bool) {
			waiting, err := storetest.LockWaiters(t.Context(), holder)
			if err != nil {
				t.Fatalf("count the backends behind the first try: %v", err)
			}
			return waiting, waiting > 0
		})
		return retried
	}
	requireReplacedAsTried := func(t *testing.T, message string, retried <-chan *httptest.ResponseRecorder) {
		t.Helper()
		if response := testwait.Receive(t, "the Retry", retried); response.Code != http.StatusCreated {
			t.Fatalf("send it as btw instead: status=%d body=%s", response.Code, response.Body.String())
		}
		replaced := rig.intentOfAttempt(t, message, 1)
		if replaced.LastError == nil || *replaced.LastError != replacedTried || replaced.FirstTriedAt == nil {
			t.Errorf("the replaced attempt's intent ended with the reason %q and the first try %v, want %q and its first try",
				deref(replaced.LastError), replaced.FirstTriedAt, replacedTried)
		}
	}

	t.Run("the relay's own", func(t *testing.T) {
		message := rig.issueMessage(t, t.Name(), "session:s-takes")
		intent := rig.intentOfAttempt(t, message, 1)
		stamping, commit := make(chan pgx.Tx, 1), make(chan struct{})
		release := sync.OnceFunc(func() { close(commit) })
		t.Cleanup(release)
		var first sync.Once
		open, answered := rig.relayToItsTurn(t, intent, model.Fence{Hold: func(_ context.Context, tx pgx.Tx) error {
			first.Do(func() {
				stamping <- tx
				<-commit
			})
			return nil
		}})
		rig.lapseTheClaim(t, intent)
		open(true)
		holder := testwait.UntilBeforeAnswer(t, "the relay to write its first try under its hold", "the relay", answered,
			func() (pgx.Tx, bool) {
				select {
				case tx := <-stamping:
					return tx, true
				default:
					return nil, false
				}
			})
		retried := retryBehind(t, message, holder)
		release()
		if response := testwait.Receive(t, "the Retry", retried); response.Code != http.StatusCreated {
			t.Fatalf("send it as btw instead: status=%d body=%s", response.Code, response.Body.String())
		}
		if answer := testwait.Receive(t, "the relay whose try came first", answered); answer.err != nil {
			t.Errorf("the relay whose try came first answered %+v, %v", answer.outcome, answer.err)
		}
		if first := rig.intentOfAttempt(t, message, 1); first.State != model.IntentSent || first.LastError != nil {
			t.Errorf("the attempt whose try came first ended %s with the reason %q, want it left to its relay, which sent it",
				first.State, deref(first.LastError))
		}
		if second := rig.intentOfAttempt(t, message, 2); second.State != model.IntentPending || second.Delivery != "btw" {
			t.Errorf("the Retry's own intent reads %+v, want it pending as btw", second)
		}
		if got, want := rig.sendKeysOf(t.Name()), []string{model.MessageIdempotencyKey(message, "steer")}; !slices.Equal(got, want) {
			t.Errorf("the listener took the sends %v, want the try that came first: %v", got, want)
		}
	})
	t.Run("one that holds the intent's row alone", func(t *testing.T) {
		message := rig.issueMessage(t, t.Name(), "session:s-takes")
		intent := rig.intentOfAttempt(t, message, 1)
		rig.lapseTheClaim(t, intent)
		rig.execute(t, `update message_deliveries set session_id = 's-takes' where message_id = $1`, message)
		stamping, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin the first try's transaction: %v", err)
		}
		t.Cleanup(func() { _ = stamping.Rollback(context.Background()) })
		if _, err := stamping.Exec(t.Context(), `update delivery_intents set first_tried_at = now() where id = $1`, intent.ID); err != nil {
			t.Fatalf("write the first try: %v", err)
		}
		retried := retryBehind(t, message, stamping)
		if err := stamping.Commit(t.Context()); err != nil {
			t.Fatalf("commit the first try: %v", err)
		}
		requireReplacedAsTried(t, message, retried)
	})
}

func TestAStoredAnchorRefreshHoldsNoAttemptTimes(t *testing.T) {
	t.Parallel()
	documentService, handler, database, _ := browserDocumentServer(t)
	const words = "zarquonrefresh"
	issue := createInteractionIssue(t, handler, "RFR", "A refreshed anchor", "The "+words+" brown fox")
	writeBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
		Kind: docs.MarkSuggestion, ID: "m-refresh", Attrs: browserSuggestionAttrs("m-refresh", "user:alice", "insert"),
	}, words+" ")
	suggestion := createThreadComment(t, handler, issue.Key, map[string]any{
		"body":       "Add this word.",
		"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-refresh"},
		"suggestion": map[string]string{"replace_with": words + " "},
		"mentions":   []map[string]any{{"target": "session:s-nowhere"}},
	}, "alice")
	for _, statement := range []string{
		`update comment_deliveries set state = 'failed', error = 'not sent' where comment_id = $1`,
		`update delivery_intents set state = 'failed', first_tried_at = created_at, settled_at = now() where post_id = $1`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement, suggestion.ID); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	read := decodeBody[any](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+suggestion.ID, nil, "alice"))
	deliveries, _ := postsByID(read)[suggestion.ID][0].object["deliveries"].([]any)
	if len(deliveries) != 1 {
		t.Fatalf("the comment reads the deliveries %v, want one", deliveries)
	}
	served, _ := deliveries[0].(map[string]any)
	if got, want := attemptTimes(t, served), intentTimes(t, database, suggestion.ID, "session:s-nowhere", 1); got != want {
		t.Fatalf("the comment's read serves %q, want %q", got, want)
	}
	writeBrowserDocument(t, documentService, issue.PrimaryArtifactID, "The brown fox\n")
	before := lastEventID(t, database)
	if accepted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+suggestion.ID+"/accept", map[string]any{}, "alice"); accepted.Code != http.StatusConflict {
		t.Fatalf("accept a suggestion whose mark is gone: status=%d body=%s, want 409", accepted.Code, accepted.Body.String())
	}
	refreshed := 0
	for _, event := range storedCommentEvents(t, database, suggestion.ID, before) {
		if event.eventType != "comment.anchor_refreshed" {
			continue
		}
		refreshed++
		var payload struct {
			Deliveries []map[string]any `json:"deliveries"`
		}
		if err := json.Unmarshal([]byte(event.raw), &payload); err != nil || len(payload.Deliveries) != 1 {
			t.Fatalf("the stored refresh %s holds no one attempt (%v)", event.raw, err)
		}
		if got := attemptTimes(t, payload.Deliveries[0]); got != attemptTimesLeftOut {
			t.Errorf("the stored refresh holds %q, want %q", got, attemptTimesLeftOut)
		}
	}
	if refreshed != 1 {
		t.Fatalf("the accept stored %d comment.anchor_refreshed events, want one", refreshed)
	}
}

func TestAnIntentThatEndsAfterItsAttemptMovesTheCommentListsValidator(t *testing.T) {
	t.Parallel()
	for name, unreadable := range map[string]bool{
		"the relay reads its attempt":                       false,
		"the relay cannot read its attempt, past its bound": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
				"s-takes": {title: "takes", capabilities: []string{"steer"}},
			}, nil)
			rig := newIntentRig(t, "LATE", listener, nil, testServerOptions{})
			comment, _ := rig.mention(t, t.Name(), "session:s-takes")
			if _, err := rig.database.Pool.Exec(t.Context(), `
				update comment_deliveries
				set state = 'failed', error = $2, claimed_at = null, requested_by = case when $3 then '5'::jsonb end
				where comment_id = $1
			`, comment, undeliverableMentionGone, unreadable); err != nil {
				t.Fatalf("fail the attempt as the delivery sweep does: %v", err)
			}
			target := commentListOf(rig.issue)
			before := commentListValidator(t, rig.handler, target, "GET "+target+" with the attempt failed")
			intent := intentsOf(t, rig.database, comment)[0]
			intent.PastBound = unreadable
			if _, err := rig.served.background().RelayIntent(t.Context(), intent, nil, model.Fence{}); err != nil {
				t.Fatalf("end the intent of the failed attempt: %v", err)
			}
			requireMovedValidator(t, rig.handler, target, before, "the intent of the failed attempt ended")

			doc, err := decodeAsOfBody(commentListBody(t, listRead(t, rig.handler, target, browserListRead), "GET "+target))
			if err != nil {
				t.Fatalf("decode the comment list: %v", err)
			}
			deliveries, _ := postsByID(doc)[comment][0].object["deliveries"].([]any)
			listed, _ := deliveries[0].(map[string]any)
			want := "first try left out, stop " + intentsOf(t, rig.database, comment)[0].SettledAt.UTC().Format(time.RFC3339Nano)
			if got := attemptTimes(t, listed); got != want {
				t.Errorf("the kept list reads %q, want %q", got, want)
			}
		})
	}
}
