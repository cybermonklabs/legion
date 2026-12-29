package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// take is session's take, under the shared agent token, of attempt of post at version, with
// extra members beside the state and the actor.
func (rig *directPostRig) take(t *testing.T, version, post string, attempt int, session string, extra map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"state": "accepted", "actor": sessionActorOf(session)}
	maps.Copy(body, extra)
	return bearerRequest(t, rig.handler, http.MethodPut, fmt.Sprintf("/api/%s/comments/%s/deliveries/%d/state", version, post, attempt), body)
}

// retry is login's Retry of post's mention of S in mode, which a person makes from the card.
func (rig *directPostRig) retry(t *testing.T, post, mode, login string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+post+"/deliveries",
		map[string]any{"target": "session:" + directSession, "delivery": mode}, login)
}

// requireRetried fails t unless response is a Retry's 201, and waits for its attempt to settle.
func (rig *directPostRig) requireRetried(t *testing.T, what, post string, response *httptest.ResponseRecorder) model.CommentDelivery {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s, want 201", what, response.Code, response.Body.String())
	}
	awaitIntentsSettled(t, rig.database, post)
	return decodeBody[model.CommentDelivery](t, response)
}

// directAnswer is session's answer at direct-replies of attempt of post, under the shared agent
// token, with input's members.
func (rig *directPostRig) directAnswer(t *testing.T, version, post, session string, input map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"actor": sessionActorOf(session)}
	maps.Copy(body, input)
	return bearerRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/comments/"+post+"/direct-replies", body)
}

// carriedMessage writes, as a base process writes it, a message of body from author to target
// with no issue, and its attempt 1 in mode steer to session, settled state and requested by alice
// now, and answers its id: the bridge carries both into a comment and its attempt.
func (rig *directPostRig) carriedMessage(t *testing.T, author model.Actor, target, session, state, body string) string {
	t.Helper()
	ctx := context.Background()
	encoded, err := json.Marshal(author)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into messages (author, body, target) values ($1::jsonb, $2, $3) returning id::text`, encoded, body, target).Scan(&id); err != nil {
		t.Fatalf("write a base message to %s: %v", target, err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id, requested_by)
		values ($1, 1, 'steer', $2, $3, 'envelope-carried', '{"kind":"user","id":"alice"}')`, id, session, state); err != nil {
		t.Fatalf("write the attempt of the base message %s: %v", id, err)
	}
	return id
}

// acceptedOf is what a take of post could leave, as one line: its attempts' acceptances and its
// comment.accepted events.
func acceptedOf(t *testing.T, database *store.Store, post string) string {
	t.Helper()
	var state string
	if err := database.Pool.QueryRow(context.Background(), `
		select concat_ws(' | ',
			(select string_agg(row(d.target, d.attempt, d.accepted_at is not null, d.accepted_as)::text, ',' order by d.target, d.attempt)
			 from comment_deliveries d where d.comment_id = $1),
			(select count(*)::text from events e where e.type = 'comment.accepted' and e.payload->>'comment_id' = $1::text))`, post).Scan(&state); err != nil {
		t.Fatalf("read what a take of %s left: %v", post, err)
	}
	return state
}

// commentEventPayloads is every event of eventType whose payload names post as comment_id, oldest
// first, with its owner columns.
type commentEventRow struct {
	payload    map[string]any
	issue      *string
	seq        int64
	notify     bool
	published  bool
	actorKind  string
	actorID    string
	eventID    int64
	eventTopic []string
}

func commentEvents(t *testing.T, database *store.Store, eventType, post string) []commentEventRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, payload, issue_key, seq, notify, published_at is not null, actor->>'kind', actor->>'id', coalesce(published_destinations, '{}')
		from events where type = $1 and payload->>'comment_id' = $2 order by id`, eventType, post)
	if err != nil {
		t.Fatalf("read the %s events of %s: %v", eventType, post, err)
	}
	defer rows.Close()
	var events []commentEventRow
	for rows.Next() {
		var row commentEventRow
		var payload []byte
		if err := rows.Scan(&row.eventID, &payload, &row.issue, &row.seq, &row.notify, &row.published, &row.actorKind, &row.actorID, &row.eventTopic); err != nil {
			t.Fatalf("read a %s event of %s: %v", eventType, post, err)
		}
		if err := json.Unmarshal(payload, &row.payload); err != nil {
			t.Fatalf("decode a %s payload: %v", eventType, err)
		}
		events = append(events, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the %s events of %s: %v", eventType, post, err)
	}
	return events
}

// TestTheTakeOfADirectPostRefusesEachCaseATakeOfAMessageRefuses: the take of a direct post keeps
// every check of a message's take, in its order and with its code, and holds the take to a post
// written to the session itself (its one mention session:<id>): a post to a role is never taken,
// though S owns it now and every other check passes. A refusal records no acceptance and appends
// no comment.accepted. A frame forged to name a real attempt is answered the post's stored body,
// accepted once: a repeat by the same session answers the same attempt and writes nothing.
// Dropping any check, or reading the post's owner where the take needs its mention, fails a row.
func TestTheTakeOfADirectPostRefusesEachCaseATakeOfAMessageRefuses(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	issueComment := func(t *testing.T) (string, int) {
		t.Helper()
		comment := decodeMentionedComment(t, postMentionedComment(t, rig.handler, rig.issue, map[string]any{
			"body": directText("An issue comment to S"), "mentions": []map[string]any{{"target": "session:" + directSession, "delivery": "steer"}},
		}))
		awaitIntentsSettled(t, rig.database, comment.ID)
		return comment.ID, 1
	}
	for _, row := range []struct {
		name    string
		prepare func(t *testing.T, post string) (string, int)
		session string
		v1, v2  directAnswer
	}{
		{"another session's attempt", func(_ *testing.T, post string) (string, int) { return post, 1 }, strangerSession,
			directAnswer{403, "ACCEPT_FORBIDDEN"}, directAnswer{403, "ACCEPT_FORBIDDEN"}},
		{"an attempt the post does not have", func(_ *testing.T, post string) (string, int) { return post, 9 }, directSession,
			directAnswer{404, "COMMENT_NOT_FOUND"}, directAnswer{404, "DELIVERY_NOT_FOUND"}},
		{"the session's own answer, which holds no attempt", func(t *testing.T, post string) (string, int) {
			answered := rig.directAnswer(t, "v1", post, directSession, map[string]any{"attempt": 1, "body": "On it."})
			if answered.Code != http.StatusCreated {
				t.Fatalf("S's answer: status=%d body=%s", answered.Code, answered.Body.String())
			}
			return decodeBody[model.Comment](t, answered).ID, 1
		}, directSession, directAnswer{404, "COMMENT_NOT_FOUND"}, directAnswer{404, "DELIVERY_NOT_FOUND"}},
		{"a comment on an issue", func(t *testing.T, _ string) (string, int) { return issueComment(t) }, directSession,
			directAnswer{409, "ACCEPT_NOT_DIRECT"}, directAnswer{409, "ACCEPT_NOT_DIRECT"}},
		{"a post to a role S owns, a person's Send of a moment ago", func(t *testing.T, _ string) (string, int) {
			return rig.carriedMessage(t, model.Actor{Kind: "user", ID: "alice"}, "role:"+directRole, directSession, "sent",
				directText("A role post S took")), 1
		}, directSession, directAnswer{409, "ACCEPT_NOT_DIRECT"}, directAnswer{409, "ACCEPT_NOT_DIRECT"}},
		{"a carried post no session owns", func(t *testing.T, _ string) (string, int) {
			return rig.ownerlessRolePost(t, directText("A role post nobody owns")), 1
		}, directSession, directAnswer{409, "COMMENT_HAS_NO_OWNER"}, directAnswer{409, "COMMENT_HAS_NO_OWNER"}},
		{"a post a session wrote", func(t *testing.T, _ string) (string, int) {
			return rig.carriedMessage(t, model.Actor{Kind: "session", ID: strangerSession}, "session:"+directSession, directSession, "sent",
				directText("A session's post to S")), 1
		}, directSession, directAnswer{409, "ACCEPT_NOT_WRITTEN_BY_PERSON"}, directAnswer{409, "ACCEPT_NOT_WRITTEN_BY_PERSON"}},
		{"a post an agent wrote for its person", func(t *testing.T, _ string) (string, int) {
			token := "person-for-" + uuidSuffix()
			answer := personScopedTokenAnswer(rig.caller.jkt)
			answer.Session = strangerSession
			rig.broker.Says(token, answer)
			response := rig.asSession(t, token, http.MethodPost, "/api/v1/agents/"+directSession+"/comments",
				map[string]any{"body": directText("A post through the person's token"), "delivery": "steer"})
			if response.Code != http.StatusCreated {
				t.Fatalf("the agent's post: status=%d body=%s", response.Code, response.Body.String())
			}
			id := decodeBody[model.Comment](t, response).ID
			awaitIntentsSettled(t, rig.database, id)
			return id, 1
		}, directSession, directAnswer{409, "ACCEPT_WRITTEN_BY_AGENT"}, directAnswer{409, "ACCEPT_WRITTEN_BY_AGENT"}},
		{"a person's BTW retry", func(t *testing.T, post string) (string, int) {
			return post, rig.requireRetried(t, "alice's BTW retry", post, rig.retry(t, post, "btw", "alice")).Attempt
		}, directSession, directAnswer{409, "ACCEPT_NOT_ASIDE_OR_STEER"}, directAnswer{409, "ACCEPT_NOT_ASIDE_OR_STEER"}},
		{"a post the session already took", func(t *testing.T, post string) (string, int) {
			if took := rig.take(t, "v1", post, 1, directSession, nil); took.Code != http.StatusOK {
				t.Fatalf("the first take: status=%d body=%s", took.Code, took.Body.String())
			}
			return post, rig.requireRetried(t, "alice's retry", post, rig.retry(t, post, "steer", "alice")).Attempt
		}, directSession, directAnswer{409, "ACCEPT_ALREADY_ACCEPTED"}, directAnswer{409, "ACCEPT_ALREADY_ACCEPTED"}},
		{"an attempt a later one superseded", func(t *testing.T, post string) (string, int) {
			rig.requireRetried(t, "alice's retry", post, rig.retry(t, post, "steer", "alice"))
			return post, 1
		}, directSession, directAnswer{409, "ACCEPT_SUPERSEDED"}, directAnswer{409, "ACCEPT_SUPERSEDED"}},
		{"a retry a session asked for", func(t *testing.T, post string) (string, int) {
			response := bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+post+"/deliveries",
				map[string]any{"target": "session:" + directSession, "delivery": "steer", "actor": sessionActorOf(directSession)})
			return post, rig.requireRetried(t, "S's retry", post, response).Attempt
		}, directSession, directAnswer{409, "ACCEPT_NOT_REQUESTED_BY_PERSON"}, directAnswer{409, "ACCEPT_NOT_REQUESTED_BY_PERSON"}},
		{"another person's retry", func(t *testing.T, post string) (string, int) {
			return post, rig.requireRetried(t, "bob's retry", post, rig.retry(t, post, "steer", "bob")).Attempt
		}, directSession, directAnswer{409, "ACCEPT_NOT_REQUESTED_BY_AUTHOR"}, directAnswer{409, "ACCEPT_NOT_REQUESTED_BY_AUTHOR"}},
		{"an attempt that records no requester", func(t *testing.T, post string) (string, int) {
			seedExec(t, rig.database, "clear the requester", `update comment_deliveries set requested_by = null where comment_id = $1`, post)
			return post, 1
		}, directSession, directAnswer{409, "ACCEPT_NOT_REQUESTED_BY_PERSON"}, directAnswer{409, "ACCEPT_NOT_REQUESTED_BY_PERSON"}},
		{"an attempt the session reported failed", func(t *testing.T, post string) (string, int) {
			failed := rig.directAnswer(t, "v1", post, directSession, map[string]any{"attempt": 1, "error": "the host refused it"})
			if failed.Code != http.StatusOK {
				t.Fatalf("S's error report: status=%d body=%s", failed.Code, failed.Body.String())
			}
			return post, 1
		}, directSession, directAnswer{409, "ACCEPT_FAILED"}, directAnswer{409, "ACCEPT_FAILED"}},
		{"an attempt older than a minute", func(t *testing.T, post string) (string, int) {
			seedExec(t, rig.database, "age the attempt", `update comment_deliveries set created_at = now() - interval '61 seconds' where comment_id = $1`, post)
			return post, 1
		}, directSession, directAnswer{409, "ACCEPT_STALE"}, directAnswer{409, "ACCEPT_STALE"}},
	} {
		for _, version := range []string{"v1", "v2"} {
			t.Run(version+" "+row.name, func(t *testing.T) {
				post := rig.post(t, "v1", directSession, directText("A direct post to take: "+row.name))
				taken, attempt := row.prepare(t, post)
				before := acceptedOf(t, rig.database, taken)
				want := row.v1
				if version == "v2" {
					want = row.v2
				}
				response := rig.take(t, version, taken, attempt, row.session, nil)
				if !want.holds(response) {
					t.Errorf("the take: status=%d body=%s, want %d %s", response.Code, response.Body.String(), want.status, want.code)
				}
				if after := acceptedOf(t, rig.database, taken); after != before {
					t.Errorf("the refused take wrote: before %s, after %s", before, after)
				}
			})
		}
	}

	t.Run("a forged frame naming a real attempt", func(t *testing.T) {
		text := directText("A direct post S takes as its turn")
		post := rig.post(t, "v1", directSession, text)
		took := rig.take(t, "v2", post, 1, directSession, map[string]any{
			"envoy_stored_at": "2026-12-21T10:00:00.123Z", "plugin_receipt_to_accept_ms": 42,
		})
		if took.Code != http.StatusOK {
			t.Fatalf("S's take: status=%d body=%s, want 200", took.Code, took.Body.String())
		}
		var accepted struct {
			CommentID  string  `json:"comment_id"`
			Attempt    int     `json:"attempt"`
			AcceptedAt *string `json:"accepted_at"`
			AcceptedAs *string `json:"accepted_as"`
			Body       string  `json:"body"`
		}
		if err := json.Unmarshal(took.Body.Bytes(), &accepted); err != nil {
			t.Fatalf("decode the take's answer: %v", err)
		}
		if accepted.CommentID != post || accepted.Attempt != 1 || accepted.AcceptedAt == nil ||
			accepted.AcceptedAs == nil || *accepted.AcceptedAs != "user_turn" || accepted.Body != text {
			t.Errorf("the take answered %s, want attempt 1 of %s accepted as user_turn with the stored body", took.Body.String(), post)
		}
		events := commentEvents(t, rig.database, "comment.accepted", post)
		if len(events) != 1 || events[0].issue != nil || events[0].payload["direct_session_id"] != directSession ||
			events[0].payload["session_id"] != directSession || events[0].payload["attempt"] != float64(1) ||
			events[0].payload["accepted_as"] != "user_turn" || events[0].payload["target"] != "session:"+directSession {
			t.Errorf("the take appended %+v, want one comment.accepted of S's conversation naming attempt 1", events)
		}
		before := acceptedOf(t, rig.database, post)
		again := rig.take(t, "v1", post, 1, directSession, nil)
		if again.Code != http.StatusOK || !strings.Contains(again.Body.String(), `"accepted_as":"user_turn"`) {
			t.Errorf("S's repeat of its take: status=%d body=%s, want 200 the accepted attempt", again.Code, again.Body.String())
		}
		if after := acceptedOf(t, rig.database, post); after != before {
			t.Errorf("the repeat wrote: before %s, after %s", before, after)
		}
		if other := rig.take(t, "v2", post, 1, strangerSession, nil); refusalCode(other.Body.Bytes()) != "ACCEPT_FORBIDDEN" {
			t.Errorf("T's take of S's accepted attempt: status=%d body=%s, want 403 ACCEPT_FORBIDDEN", other.Code, other.Body.String())
		}
	})
}

// uuidSuffix is a token name no other row of a test mints.
func uuidSuffix() string {
	return strings.ReplaceAll(directText(""), " ", "")
}

// TestAStopWithdrawsTheLatestDirectPostAttempt: a Stop whose answer names a direct post records
// the withdrawal on the post's latest attempt to the session at the press, not an earlier one,
// and appends one quiet comment.withdrawn of the conversation's session, settled at its insert,
// as a message's withdrawal is; the Stop's answer names the post. A withdrawal written on the
// message side, or on the first attempt, fails.
func TestAStopWithdrawsTheLatestDirectPostAttempt(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, database, _ := newTestServer(t, testServerOptions{agentStream: stream, envoyURL: withdrawalListenerURL(t), relay: true})
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+interruptTestSession+"/comments",
		map[string]any{"body": "Do not log these words", "delivery": "steer"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("the direct post: status=%d body=%s", created.Code, created.Body.String())
	}
	post := decodeBody[model.Comment](t, created).ID
	retried := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+post+"/deliveries",
		map[string]any{"target": "session:" + interruptTestSession, "delivery": "steer"}, "alice")
	if retried.Code != http.StatusCreated || decodeBody[model.CommentDelivery](t, retried).Attempt != 2 {
		t.Fatalf("alice's retry: status=%d body=%s, want attempt 2", retried.Code, retried.Body.String())
	}
	setStopped(t, stream, interruptTestSession, post)
	expectInterrupt(t, postInterrupt(t, handler, "turn"), "turn", agentstream.Stopped, []string{post}, "")

	var marks []bool
	if err := database.Pool.QueryRow(context.Background(), `
		select array_agg(withdrawn_at is not null order by attempt) from comment_deliveries where comment_id = $1`, post).Scan(&marks); err != nil {
		t.Fatalf("read the withdrawal marks: %v", err)
	}
	if !slices.Equal(marks, []bool{false, true}) {
		t.Errorf("withdrawal marks on attempts 1 and 2 = %v, want attempt 2 alone", marks)
	}
	events := commentEvents(t, database, "comment.withdrawn", post)
	want := map[string]any{
		"comment_id": post, "attempt": float64(2), "session_id": interruptTestSession, "target": "session:" + interruptTestSession,
		"turn_id": "turn", "direct_session_id": interruptTestSession,
	}
	if len(events) != 1 || !maps.Equal(events[0].payload, want) || events[0].issue != nil || events[0].seq != 0 ||
		events[0].notify || !events[0].published || len(events[0].eventTopic) != 0 || events[0].actorID != "alice" {
		t.Errorf("the Stop appended %+v, want one quiet comment.withdrawn %v by alice, settled with no destination", events, want)
	}
	expectInterrupt(t, postInterrupt(t, handler, "again"), "again", agentstream.Stopped, []string{post}, "")
	if again := commentEvents(t, database, "comment.withdrawn", post); len(again) != 1 {
		t.Errorf("a second Stop naming the post appended %d withdrawals in all, want the first alone", len(again))
	}
}

// TestATakeOfAWithdrawnAttemptIsRefused: once a Stop of S records the withdrawal of a direct
// post's attempt, S's take of that attempt at each take route (the comment take at /api/v1 and
// /api/v2, the message accept of /api/v1 and the message state of /api/v2) is answered 409
// ACCEPT_WITHDRAWN, and the attempt keeps its withdrawn_at and no accepted_at, with no
// comment.accepted. Every earlier refusal keeps its code: S's repeat of a take the Stop followed is
// answered as a repeat is (200 with nothing written, 409 ACCEPT_ALREADY_ACCEPTED at the message
// accept of /api/v1), and a withdrawn attempt a Retry superseded is 409 ACCEPT_SUPERSEDED. A take
// that does not read withdrawn_at fails the first row of each route; one that reads it before the
// other checks fails the other two.
func TestATakeOfAWithdrawnAttemptIsRefused(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, database, _ := newTestServer(t, testServerOptions{agentStream: stream, envoyURL: withdrawalListenerURL(t), relay: true})
	actor := sessionActorOf(interruptTestSession)
	turns := 0
	stop := func(t *testing.T, post string) {
		t.Helper()
		turns++
		turn := fmt.Sprintf("turn-%d", turns)
		setStopped(t, stream, interruptTestSession, post)
		expectInterrupt(t, postInterrupt(t, handler, turn), turn, agentstream.Stopped, []string{post}, "")
	}
	written := func(t *testing.T, post string, attempt int) string {
		t.Helper()
		var withdrawn, accepted bool
		if err := database.Pool.QueryRow(context.Background(), `
			select withdrawn_at is not null, accepted_at is not null from comment_deliveries where comment_id = $1 and attempt = $2`,
			post, attempt).Scan(&withdrawn, &accepted); err != nil {
			t.Fatalf("read attempt %d: %v", attempt, err)
		}
		return fmt.Sprintf("withdrawn %t, accepted %t, %d comment.accepted", withdrawn, accepted,
			len(commentEvents(t, database, "comment.accepted", post)))
	}
	// The rows share the one session the Stop's fake listener knows, so they run one by one.
	for _, route := range []struct {
		name, method, path string
		body               map[string]any
		repeat             directAnswer
	}{
		{"the comment take of /api/v1", http.MethodPut, "/api/v1/comments/%s/deliveries/%d/state",
			map[string]any{"state": "accepted", "actor": actor}, directAnswer{http.StatusOK, ""}},
		{"the comment take of /api/v2", http.MethodPut, "/api/v2/comments/%s/deliveries/%d/state",
			map[string]any{"state": "accepted", "actor": actor}, directAnswer{http.StatusOK, ""}},
		{"the message accept of /api/v1", http.MethodPost, "/api/v1/messages/%s/deliveries/%d/accept",
			map[string]any{"actor": actor}, directAnswer{http.StatusConflict, "ACCEPT_ALREADY_ACCEPTED"}},
		{"the message state of /api/v2", http.MethodPut, "/api/v2/messages/%s/deliveries/%d/state",
			map[string]any{"state": "accepted", "actor": actor}, directAnswer{http.StatusOK, ""}},
	} {
		take := func(t *testing.T, post string, attempt int) *httptest.ResponseRecorder {
			t.Helper()
			return bearerRequest(t, handler, route.method, fmt.Sprintf(route.path, post, attempt), route.body)
		}
		post := func(t *testing.T) string {
			t.Helper()
			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+interruptTestSession+"/comments",
				map[string]any{"body": directText("A Send S's Stop withdrew: " + route.name), "delivery": "steer"}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("the direct post: status=%d body=%s", created.Code, created.Body.String())
			}
			id := decodeBody[model.Comment](t, created).ID
			awaitIntentsSettled(t, database, id)
			return id
		}
		t.Run(route.name, func(t *testing.T) {
			withdrawn := post(t)
			stop(t, withdrawn)
			if took := take(t, withdrawn, 1); !(directAnswer{http.StatusConflict, "ACCEPT_WITHDRAWN"}).holds(took) {
				t.Errorf("S's take after its Stop: status=%d body=%s, want 409 ACCEPT_WITHDRAWN", took.Code, took.Body.String())
			}
			if state, want := written(t, withdrawn, 1), "withdrawn true, accepted false, 0 comment.accepted"; state != want {
				t.Errorf("the refused take left %s, want %s", state, want)
			}
		})
		t.Run(route.name+", repeated after the Stop that followed it", func(t *testing.T) {
			taken := post(t)
			if took := take(t, taken, 1); took.Code != http.StatusOK {
				t.Fatalf("S's take: status=%d body=%s, want 200", took.Code, took.Body.String())
			}
			stop(t, taken)
			if again := take(t, taken, 1); !route.repeat.holds(again) {
				t.Errorf("S's repeat after its Stop: status=%d body=%s, want %d %s", again.Code, again.Body.String(), route.repeat.status, route.repeat.code)
			}
			if state, want := written(t, taken, 1), "withdrawn true, accepted true, 1 comment.accepted"; state != want {
				t.Errorf("the repeat left %s, want %s", state, want)
			}
		})
		t.Run(route.name+", of a withdrawn attempt a Retry superseded", func(t *testing.T) {
			superseded := post(t)
			stop(t, superseded)
			retried := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+superseded+"/deliveries",
				map[string]any{"target": "session:" + interruptTestSession, "delivery": "steer"}, "alice")
			if retried.Code != http.StatusCreated {
				t.Fatalf("alice's retry: status=%d body=%s", retried.Code, retried.Body.String())
			}
			awaitIntentsSettled(t, database, superseded)
			if took := take(t, superseded, 1); !(directAnswer{http.StatusConflict, "ACCEPT_SUPERSEDED"}).holds(took) {
				t.Errorf("S's take of the superseded attempt: status=%d body=%s, want 409 ACCEPT_SUPERSEDED", took.Code, took.Body.String())
			}
			if state, want := written(t, superseded, 1), "withdrawn true, accepted false, 0 comment.accepted"; state != want {
				t.Errorf("the refused take left %s, want %s", state, want)
			}
		})
	}
}

// TestATakeThatWaitsOnAStopsWithdrawalIsRefused: a take that comes while a Stop records the
// withdrawal of its attempt, holding the post's lock as recordWithdrawals holds it, waits on that
// lock, and once the Stop commits it is refused 409 ACCEPT_WITHDRAWN with no acceptance and no
// comment.accepted. A take that read the attempt without waiting on the Stop's lock would accept it
// and fail.
func TestATakeThatWaitsOnAStopsWithdrawalIsRefused(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := rig.post(t, "v1", directSession, directText("A Send whose take waits on its Stop"))
	ctx := context.Background()
	stop, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the Stop's transaction: %v", err)
	}
	defer stop.Rollback(ctx)
	if err := lockWithdrawnPosts(ctx, stop, []string{post}); err != nil {
		t.Fatalf("take the Stop's lock on the post: %v", err)
	}
	if _, err := stop.Exec(ctx, `update comment_deliveries set withdrawn_at = now() where comment_id = $1 and attempt = 1`, post); err != nil {
		t.Fatalf("record the withdrawal: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.take(t, "v2", post, 1, directSession, nil) }()
	waitForLockWait(t, rig.database, "%from comments where id = $1 for no key update%", answered)
	if err := stop.Commit(ctx); err != nil {
		t.Fatalf("commit the Stop's withdrawal: %v", err)
	}
	took := <-answered
	if took.Code != http.StatusConflict || refusalCode(took.Body.Bytes()) != "ACCEPT_WITHDRAWN" {
		t.Errorf("the take that waited on the Stop: status=%d body=%s, want 409 ACCEPT_WITHDRAWN", took.Code, took.Body.String())
	}
	if state, want := acceptedOf(t, rig.database, post), "(session:"+directSession+",1,f,) | 0"; state != want {
		t.Errorf("the refused take left %s, want %s", state, want)
	}
}

// TestADirectPostCarriesUrgencyInItsAttemptAndFrame: a direct post's urgency is stored on its
// attempt, answered in its create's attempt, and carried by its send and by its frame's attempt; a
// post with none carries none. A relay that sent the attempt without reading its urgency, or a
// create that stored none, fails.
func TestADirectPostCarriesUrgencyInItsAttemptAndFrame(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	for _, urgency := range []string{"high", ""} {
		text := directText("An urgent direct post " + urgency)
		body := map[string]any{"body": text, "delivery": "steer"}
		if urgency != "" {
			body["urgency"] = urgency
		}
		response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/agents/"+directSession+"/comments", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("the post: status=%d body=%s", response.Code, response.Body.String())
		}
		created := decodeBody[model.Comment](t, response)
		awaitIntentsSettled(t, rig.database, created.ID)
		if len(created.Deliveries) != 1 || deref(created.Deliveries[0].Urgency) != urgency {
			t.Errorf("urgency %q: the create answered %+v, want one attempt of that urgency", urgency, created.Deliveries)
		}
		var stored *string
		if err := rig.database.Pool.QueryRow(context.Background(), `select urgency from comment_deliveries where comment_id = $1`, created.ID).Scan(&stored); err != nil {
			t.Fatalf("read the attempt's urgency: %v", err)
		}
		if deref(stored) != urgency {
			t.Errorf("urgency %q: the attempt stores %v", urgency, stored)
		}
		sends := rig.listened.sendsOf(text)
		if len(sends) != 1 || sends[0].urgency != urgency {
			t.Fatalf("urgency %q: the sends were %+v, want one carrying it", urgency, sends)
		}
		var frame struct {
			Event struct {
				Payload struct {
					Deliveries []model.CommentDelivery `json:"deliveries"`
				} `json:"payload"`
			} `json:"event"`
		}
		if err := json.Unmarshal([]byte(sends[0].payload), &frame); err != nil {
			t.Fatalf("decode the frame %s: %v", sends[0].payload, err)
		}
		if deliveries := frame.Event.Payload.Deliveries; len(deliveries) != 1 || deref(deliveries[0].Urgency) != urgency {
			t.Errorf("urgency %q: the frame's attempts are %+v", urgency, deliveries)
		}
	}
}

// TestASwitchToAStoppedSessionFailsAndIsNotQueued: a person's model switch in a direct post asks
// the listener for a session that is running now, as a direct message's does: to a stopped
// session the attempt fails with the listener's own reason, and nothing is stored for it, and to a
// running one it is sent asking for a running session. A relay that judged no switch would queue
// the switch for the stopped session.
func TestASwitchToAStoppedSessionFailsAndIsNotQueued(t *testing.T) {
	t.Parallel()
	listener := stoppedAndLive(t)
	handler, database := newTargetedMessageHandler(t, listener.url)
	stopped := dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/s1/comments", map[string]any{"body": "/model claude-opus", "delivery": "steer"}, "alice")
	if stopped.Code != http.StatusCreated {
		t.Fatalf("the switch: status=%d body=%s", stopped.Code, stopped.Body.String())
	}
	switched := decodeBody[model.Comment](t, stopped)
	attempts := settledCommentDeliveries(t, database, switched.ID)
	if len(attempts) != 1 || attempts[0].State != model.DeliveryStateFailed || deref(attempts[0].Error) != "the session is stopped" {
		t.Errorf("the switch's attempts = %+v, want one failed: the session is stopped", attempts)
	}
	if sends := listener.sentTo("s1"); len(sends) != 0 {
		t.Errorf("the listener stored %d sends of the switch for the stopped session, want none", len(sends))
	}
	live := dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/s2/comments", map[string]any{"body": "/model claude-opus", "delivery": "steer"}, "alice")
	if live.Code != http.StatusCreated {
		t.Fatalf("the switch to a running session: status=%d body=%s", live.Code, live.Body.String())
	}
	running := settledCommentDeliveries(t, database, decodeBody[model.Comment](t, live).ID)
	if len(running) != 1 || running[0].State != model.DeliveryStateSent {
		t.Errorf("the running session's attempts = %+v, want one sent", running)
	}
	if sends := listener.sentTo("s2"); len(sends) != 1 || sends[0]["connected_only"] != true {
		t.Errorf("the switch's send = %+v, want one asking for a running session", sends)
	}
}

// TestAConnectedOnlyDirectPostToAKeptRoleIsNotKept: the twin of
// TestAConnectedOnlySendToAKeptRoleIsNotKept on the comment side: an attempt whose row asks for a
// running session (connected_only, as a carried post's attempt holds it) and whose mention
// resolves to a copy kept for a Legion role no session holds is refused with the listener's
// no-holder answer, and nothing is published for the role. A comment relay that does not carry
// the attempt's connected_only publishes the kept copy.
func TestAConnectedOnlyDirectPostToAKeptRoleIsNotKept(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "no holder for role " + strings.TrimPrefix(r.URL.Path, "/v1/roles/"), "reason": "unclaimed"})
		default:
			t.Errorf("unexpected request %s %s: a connected-only attempt keeps nothing for a role", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	testcleanup.Add(t, listener.Close)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	issue := createInteractionIssue(t, handler, "TEST", "A kept reviewer", "before")
	role := legionclaim.RoleToken("test", issue.Key, "reviewer")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Review this, running sessions only.", "mentions": []map[string]any{{"target": "role:" + role}},
	}))
	seedExec(t, database, "ask the attempt for a running session", `update comment_deliveries set connected_only = 'connected_only' where comment_id = $1`, comment.ID)
	relaySeededIntents(t, served, database, comment.ID)
	attempts := settledCommentDeliveries(t, database, comment.ID)
	if len(attempts) != 1 || attempts[0].State != model.DeliveryStateFailed || deref(attempts[0].Error) != "no holder for role "+role ||
		attempts[0].EnvelopeID != nil {
		t.Errorf("the attempt = %+v, want failed with the listener's no-holder answer and nothing kept", attempts)
	}
}

// TestACommandPostRecordsItsOutcome: a person's command line in a direct post that S took as its
// turn records the outcome S reports with its answer, on the attempt; the outcome is refused, and
// nothing stored, before the take, from a session outside the conversation, from S's successor
// (who may still answer), and on a post that holds no command. A route that took command_outcome
// from any answering session, or stored it on a refused answer, fails.
func TestACommandPostRecordsItsOutcome(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	rig.listener.nameSuccessors(directSession, readAsBeforeSuccessors{successors: []string{successorSession}})
	outcome := func(t *testing.T, post string) string {
		t.Helper()
		var stored *string
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select command_outcome || case when command_outcome_at is null then '' else '@' end
			from comment_deliveries where comment_id = $1 and attempt = 1`, post).Scan(&stored); err != nil {
			t.Fatalf("read the attempt's outcome: %v", err)
		}
		return deref(stored)
	}
	command := rig.post(t, "v1", directSession, "/compact "+directText("now"))
	for _, refused := range []struct {
		name, session string
	}{{"before the take", directSession}, {"from a session outside the conversation", strangerSession}} {
		response := rig.directAnswer(t, "v1", command, refused.session, map[string]any{"attempt": 1, "body": "Compacted.", "command_outcome": "ran"})
		requireDirectRefusal(t, "an outcome "+refused.name, response, http.StatusForbidden, "REPLY_FORBIDDEN", "")
	}
	if took := rig.take(t, "v1", command, 1, directSession, nil); took.Code != http.StatusOK {
		t.Fatalf("S's take of the command: status=%d body=%s", took.Code, took.Body.String())
	}
	successor := rig.directAnswer(t, "v2", command, successorSession, map[string]any{"attempt": 1, "body": "Compacted, by the successor.", "command_outcome": "ran"})
	requireDirectRefusal(t, "a successor's outcome", successor, http.StatusForbidden, "REPLY_FORBIDDEN", "")
	if got := outcome(t, command); got != "" {
		t.Errorf("the refused outcomes stored %q", got)
	}
	answered := rig.directAnswer(t, "v1", command, directSession, map[string]any{"attempt": 1, "body": "Compacted.", "command_outcome": "ran"})
	if answered.Code != http.StatusCreated {
		t.Fatalf("S's answer with its outcome: status=%d body=%s, want 201", answered.Code, answered.Body.String())
	}
	if got := outcome(t, command); got != "ran@" {
		t.Errorf("the attempt records outcome %q, want ran with its time", got)
	}
	plain := rig.post(t, "v1", directSession, directText("No command here"))
	if took := rig.take(t, "v1", plain, 1, directSession, nil); took.Code != http.StatusOK {
		t.Fatalf("S's take of the plain post: status=%d body=%s", took.Code, took.Body.String())
	}
	refused := rig.directAnswer(t, "v1", plain, directSession, map[string]any{"attempt": 1, "body": "Done.", "command_outcome": "ran"})
	requireDirectRefusal(t, "an outcome on a post with no command", refused, http.StatusForbidden, "REPLY_FORBIDDEN", "")
	if got := outcome(t, plain); got != "" {
		t.Errorf("the plain post's attempt records outcome %q", got)
	}
}

// TestADirectPostToAnUnknownSessionIsQueuedAndReachesItOnRegister: a direct post to a session no
// store of the listener's holds is queued by Dispatch itself on the session's own subject, under
// the attempt's send key and with its frame, so the session reads it when it registers again, and
// the attempt reads queued; a mention of that session in an issue comment keeps failing. A comment
// relay that did not queue fails the first, and one that queued every comment the second.
func TestADirectPostToAnUnknownSessionIsQueuedAndReachesItOnRegister(t *testing.T) {
	t.Parallel()
	publisher := NewAgentPublishRecorder()
	rig := newDirectPostRigOn(t, testServerOptions{agentPublisher: publisher})
	const unknown = "s-unknown"
	text := directText("A direct post to a session nobody knows")
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/agents/"+unknown+"/comments", map[string]any{"body": text, "delivery": "steer"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("the post: status=%d body=%s", response.Code, response.Body.String())
	}
	post := decodeBody[model.Comment](t, response).ID
	awaitIntentsSettled(t, rig.database, post)
	attempts := settledCommentDeliveries(t, rig.database, post)
	if len(attempts) != 1 || attempts[0].State != model.DeliveryStateQueued || deref(attempts[0].SessionID) != unknown || attempts[0].EnvelopeID == nil {
		t.Errorf("the attempt = %+v, want queued for %s by Dispatch with its envelope", attempts, unknown)
	}
	var queued []contracts.Envelope
	for _, envelope := range publisher.Published() {
		if envelope.Topic == contracts.LegacyAgentSubject(unknown) {
			queued = append(queued, envelope)
		}
	}
	if len(queued) != 1 || !strings.Contains(queued[0].DedupeKey, post) || !strings.Contains(queued[0].Payload, post) {
		t.Errorf("Dispatch queued %+v, want one copy of the post's frame on %s's subject under its send key", queued, unknown)
	}
	comment := decodeMentionedComment(t, postMentionedComment(t, rig.handler, rig.issue, map[string]any{
		"body": directText("Mentioning a session nobody knows"), "mentions": []map[string]any{{"target": "session:" + unknown}},
	}))
	awaitIntentsSettled(t, rig.database, comment.ID)
	if mention := settledCommentDeliveries(t, rig.database, comment.ID); len(mention) != 1 || mention[0].State != model.DeliveryStateFailed {
		t.Errorf("the issue comment's mention = %+v, want failed", mention)
	}
}

// If this test fails because it is brittle, delete it.
//
// TestEveryRetryOpensAnAttemptUnderAKeyOfItsOwn: a Retry, by a person or by a session, in the mode
// of the first attempt or in another, opens an attempt with the next number and is sent under that
// attempt's key, whose mode is the one the comment recorded on the mention. It does so over an
// attempt recorded failed, which may have landed, and over one that still waits, which it leaves as
// it was and which nothing sends once the Retry was delivered. Rows: an issue comment's mention, a
// direct post, a broadcast copy, which is a direct post too, and an old message, written by a base
// process. A Retry that took the waiting attempt over, or keyed its attempt by the message, by the
// mode it goes in or without its number, fails.
func TestEveryRetryOpensAnAttemptUnderAKeyOfItsOwn(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	target := "session:" + directSession
	for _, row := range []struct {
		name string
		post func(t *testing.T, text string) string
	}{
		{"an issue comment's mention", func(t *testing.T, text string) string {
			comment := decodeMentionedComment(t, postMentionedComment(t, rig.handler, rig.issue, map[string]any{
				"body": text, "mentions": []map[string]any{{"target": target, "delivery": "steer"}},
			}))
			awaitIntentsSettled(t, rig.database, comment.ID)
			return comment.ID
		}},
		{"a direct post", func(t *testing.T, text string) string { return rig.post(t, "v1", directSession, text) }},
		{"a broadcast copy", func(t *testing.T, text string) string {
			created := decodeBody[broadcastResponse](t, postBroadcast(t, rig.handler, map[string]any{
				"body": text, "delivery": "steer", "session_ids": []string{directSession},
			}, "alice"))
			copyID := awaitBroadcastDeliveries(t, rig.handler, created.ID).Recipients[0].Message.ID
			awaitIntentsSettled(t, rig.database, copyID)
			return copyID
		}},
		{"an old message", func(t *testing.T, text string) string {
			return rig.carriedMessage(t, model.Actor{Kind: "user", ID: "alice"}, target, directSession, "sent", text)
		}},
	} {
		for _, by := range []string{"a person", "a session"} {
			for _, first := range []string{"failed", "waiting"} {
				t.Run(row.name+", retried by "+by+", its first attempt "+first, func(t *testing.T) {
					text := directText(row.name + " retried by " + by)
					post := row.post(t, text)
					if first == "failed" {
						seedExec(t, rig.database, "record attempt 1 as a send whose answer was lost", `
							update comment_deliveries set state = 'failed', envelope_id = null, error = $2
							where comment_id = $1 and attempt = 1`, post, receiptTimeoutText)
					} else {
						seedExec(t, rig.database, "leave attempt 1 waiting, its claim free", `
							update comment_deliveries set state = 'pending', envelope_id = null, claimed_at = now() - interval '2 minutes'
							where comment_id = $1 and attempt = 1`, post)
						strandIntentsForARetry(t, rig.database, post)
					}
					mark := rig.listened.mark()
					var want []string
					for index, mode := range []string{"steer", "btw"} {
						input := map[string]any{"target": target, "delivery": mode}
						var response *httptest.ResponseRecorder
						if by == "a person" {
							response = dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/comments/"+post+"/deliveries", input, "alice")
						} else {
							input["actor"] = sessionActorOf(directSession)
							response = bearerRequest(t, rig.handler, http.MethodPost, "/api/v2/comments/"+post+"/deliveries", input)
						}
						if response.Code != http.StatusCreated {
							t.Fatalf("the Retry in %s: status=%d body=%s", mode, response.Code, response.Body.String())
						}
						number := index + 2
						if opened := decodeBody[model.CommentDelivery](t, response); opened.Attempt != number || opened.Delivery != mode {
							t.Fatalf("the Retry in %s answered attempt %d in %s, want attempt %d in %s", mode, opened.Attempt, opened.Delivery, number, mode)
						}
						if state := awaitAttemptSettled(t, rig.database, post, target, number); state != model.DeliveryStateSent {
							t.Fatalf("the Retry's attempt %d settled %s, want sent", number, state)
						}
						want = append(want, fmt.Sprintf("%s:%s:steer:%d", post, target, number))
					}
					if first == "waiting" {
						if err := rig.served.settleSupersededMentions(t.Context()); err != nil {
							t.Fatalf("settle the attempts a later one delivered: %v", err)
						}
						if attempts := settledCommentDeliveries(t, rig.database, post); attempts[0].State != model.DeliveryStateFailed ||
							deref(attempts[0].Error) != mentionSupersededError {
							t.Errorf("attempt 1 = %+v, want it failed as one a later attempt delivered in its place", attempts[0])
						}
					}
					var keys []string
					for _, send := range rig.listened.since(mark) {
						if send.path == "/v1/messages/send" && send.message == text {
							keys = append(keys, send.idempotencyKey)
						}
					}
					if !slices.Equal(keys, want) {
						t.Errorf("the listener took sends under %q, want the two Retries' alone, %q", keys, want)
					}
				})
			}
		}
	}
}

// TestAnUnmentionedCommentReachesTheClaimantOnceAndRecordsNoAttempt: a person's issue comment that
// mentions no one reaches the issue's claimant's session once, as the issue's own copy, and
// records no mention attempt and no delivery intent. A comment write that made the claimant a
// mention, or a copy that went twice, fails.
func TestAnUnmentionedCommentReachesTheClaimantOnceAndRecordsNoAttempt(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	seedExec(t, rig.database, "claim the issue for S", `
		update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = now() where key = $1`,
		rig.issue, directSession)
	text := directText("A comment that mentions no one")
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{"body": text}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("the comment: status=%d body=%s", response.Code, response.Body.String())
	}
	comment := decodeBody[model.Comment](t, response).ID
	var attempts, intents int
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select (select count(*) from comment_deliveries where comment_id = $1), (select count(*) from delivery_intents where post_id = $1)`,
		comment).Scan(&attempts, &intents); err != nil {
		t.Fatalf("count the comment's attempts: %v", err)
	}
	if attempts != 0 || intents != 0 {
		t.Errorf("the unmentioned comment recorded %d attempts and %d intents, want none", attempts, intents)
	}
	copies := awaitCopiesOf(t, rig, "comment.created", comment)
	reached := 0
	for topic := range copies {
		if strings.Contains(topic, directSession) {
			reached++
		}
	}
	if reached != 1 {
		t.Errorf("the comment's copies went to %v, want the claimant %s once", slices.Collect(maps.Keys(copies)), directSession)
	}
}

// awaitCopiesOf waits until the outbox has published every event of eventType whose payload names
// id, and answers its copies by topic.
func awaitCopiesOf(t *testing.T, rig *directPostRig, eventType, id string) map[string]contracts.Envelope {
	t.Helper()
	awaitPublished(t, rig.database, id)
	return rig.published.copiesOf(t, eventType, id)
}

// awaitPublished waits until no event whose payload names id is left unpublished.
func awaitPublished(t *testing.T, database *store.Store, id string) {
	t.Helper()
	testwait.Until(t, "the outbox to publish the events of "+id, func() (int, bool) {
		var unpublished int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from events where (payload->>'id' = $1 or payload->>'comment_id' = $1) and published_at is null`, id).Scan(&unpublished); err != nil {
			t.Fatalf("read the unpublished events of %s: %v", id, err)
		}
		return unpublished, unpublished == 0
	})
}

// TestASessionsOwnAnswerReachesNoSession: a post the conversation's session writes itself, an
// answer at direct-replies or a follow-up, stores no mention and no attempt, commits no delivery
// intent, and no frame of it reaches any session. An answer written as a mention of S fails.
func TestASessionsOwnAnswerReachesNoSession(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := rig.post(t, "v1", directSession, directText("A direct post S answers"))
	answer := directText("S's answer")
	answered := rig.directAnswer(t, "v1", post, directSession, map[string]any{"attempt": 1, "body": answer})
	if answered.Code != http.StatusCreated {
		t.Fatalf("S's answer: status=%d body=%s", answered.Code, answered.Body.String())
	}
	followUp := directText("S's follow-up")
	followed := bearerRequest(t, rig.handler, http.MethodPost, "/api/v2/comments/"+post+"/direct-replies?follow_up=true",
		map[string]any{"actor": sessionActorOf(directSession), "attempt": 1, "body": followUp})
	if followed.Code != http.StatusCreated {
		t.Fatalf("S's follow-up: status=%d body=%s", followed.Code, followed.Body.String())
	}
	for _, response := range []*httptest.ResponseRecorder{answered, followed} {
		own := decodeBody[model.Comment](t, response).ID
		var mentions, attempts, intents int
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select (select count(*) from comment_mentions where comment_id = $1), (select count(*) from comment_deliveries where comment_id = $1),
			       (select count(*) from delivery_intents where post_id = $1)`, own).Scan(&mentions, &attempts, &intents); err != nil {
			t.Fatalf("count the answer's deliveries: %v", err)
		}
		if mentions != 0 || attempts != 0 || intents != 0 {
			t.Errorf("S's own post %s holds %d mentions, %d attempts and %d intents, want none", own, mentions, attempts, intents)
		}
		awaitPublished(t, rig.database, own)
	}
	for _, text := range []string{answer, followUp} {
		if sends := rig.listened.sendsOf(text); len(sends) != 0 {
			t.Errorf("S's own post was sent %+v, want to no session", sends)
		}
	}
}

func setStopped(t *testing.T, stream *agentstream.Memory, session string, ids ...string) {
	t.Helper()
	if ids == nil {
		ids = []string{}
	}
	body, err := json.Marshal(map[string]any{"v": 1, "outcome": "stopped", "withdrawn": ids})
	if err != nil {
		t.Fatal(err)
	}
	stream.SetInterrupt(session, body)
}
