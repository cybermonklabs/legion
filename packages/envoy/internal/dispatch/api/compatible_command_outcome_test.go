package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func callbackState(t *testing.T, database *store.Store) string {
	t.Helper()
	return readText(t, database, `
		select jsonb_build_object(
			'message attempts', (select jsonb_agg(to_jsonb(d) order by d.message_id, d.attempt) from message_deliveries d),
			'comment attempts', (select jsonb_agg(to_jsonb(d) order by d.comment_id, d.target, d.attempt) from comment_deliveries d),
			'intents', (select jsonb_agg(to_jsonb(i) order by i.id) from delivery_intents i),
			'messages', (select jsonb_agg(to_jsonb(m) order by m.id) from messages m),
			'comments', (select jsonb_agg(to_jsonb(c) order by c.id) from comments c),
			'events', (select count(*) from events)
		)::text
	`)
}

func requireCallbackRefused(t *testing.T, rig *inventoryRig, what, post, session string, attempt int, answer map[string]any) {
	t.Helper()
	before := callbackState(t, rig.database)
	refused := answerAttempt(t, rig, messagePath, post, session, attempt, answer)
	if refused.Code != http.StatusForbidden || responseCode(t, refused) != "REPLY_FORBIDDEN" {
		t.Errorf("%s: status=%d body=%s, want 403 REPLY_FORBIDDEN", what, refused.Code, refused.Body.String())
	}
	if after := callbackState(t, rig.database); after != before {
		t.Errorf("%s changed what Dispatch stores from\n  %s\nto\n  %s", what, before, after)
	}
}

func answeredAttempts(t *testing.T, database *store.Store, post string) []string {
	t.Helper()
	return enterPostAttemptAddresses(t, database, `
		select format('comment %s=%s/%s %s', post_attempt, target, attempt, coalesce(command_outcome, 'no outcome')) from comment_deliveries
		where comment_id = $1 and (reply_id is not null or command_outcome is not null)
		union all
		select format('message %s=%s/%s %s', attempt, comment_target, comment_attempt, coalesce(command_outcome, 'no outcome')) from message_deliveries
		where message_id = $1 and (reply_id is not null or command_outcome is not null)
		order by 1
	`, post)
}

func TestACommandsOutcomeIsRecordedOnTheAttemptItsSessionAccepted(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	const target, decoy = "session:s-alpha", "role:r-alpha"
	rig.listened.answerWith(func(path string, _ []byte) (int, any) {
		if path != "/v1/sessions/s-alpha/successors" {
			return 0, nil
		}
		return http.StatusOK, map[string]any{"session_id": "s-alpha", "principal": "", "successors": []string{"s-gamma"}}
	})
	command := createdID(t, postAgentMessage(t, rig.handler, "s-alpha", map[string]any{"body": "/cost", "delivery": "steer"}, "alice"))
	storetest.ArmRelease1Mapping(t, rig.database)
	storetest.CarryRelease1Posts(t, rig.database, command)
	settleAttempt(t, rig.database, command, target, 1, "sent", "s-alpha")
	if attempt := release1Attempt(t, rig.database, command, decoy); attempt != 2 {
		t.Fatalf("the attempt at the other target is %d, want the post's second", attempt)
	}
	settleAttempt(t, rig.database, command, decoy, 1, "sent", "s-alpha")
	if retried := pressRetry(t, rig, messagePath, command, "steer"); retried != 3 {
		t.Fatalf("the Retry answered attempt %d, want 3", retried)
	}
	settleAttempt(t, rig.database, command, target, 2, "sent", "s-alpha")
	if accepted := acceptDelivery(t, rig.handler, command, 3, "s-alpha"); accepted.Code != http.StatusOK {
		t.Fatalf("the accept: status=%d body=%s, want 200", accepted.Code, accepted.Body.String())
	}
	if retried := pressRetry(t, rig, messagePath, command, "steer"); retried != 4 {
		t.Fatalf("the Retry after the accept answered attempt %d, want 4", retried)
	}
	settleAttempt(t, rig.database, command, target, 3, "sent", "s-alpha")
	before := callbackState(t, rig.database)
	if again := acceptDelivery(t, rig.handler, command, 4, "s-alpha"); again.Code != http.StatusConflict || responseCode(t, again) != "ACCEPT_ALREADY_ACCEPTED" {
		t.Errorf("a second accept of the command: status=%d body=%s, want 409 ACCEPT_ALREADY_ACCEPTED", again.Code, again.Body.String())
	}
	if after := callbackState(t, rig.database); after != before {
		t.Errorf("the refused accept changed what Dispatch stores from\n  %s\nto\n  %s", before, after)
	}

	outcome := map[string]any{"body": "123 tokens; 0 errors.", "command_outcome": "ran"}
	for _, refused := range []struct {
		name, session string
		attempt       int
	}{
		{"the outcome from a third session", "s-beta", 3},
		{"the outcome from the session that replaced the original", "s-gamma", 3},
		{"the outcome of the same session's attempt at another target", "s-alpha", 2},
		{"the outcome of an earlier attempt", "s-alpha", 1},
		{"the outcome of a later attempt", "s-alpha", 4},
	} {
		requireCallbackRefused(t, rig, refused.name, command, refused.session, refused.attempt, outcome)
	}
	if recorded := answerAttempt(t, rig, messagePath, command, "s-alpha", 3, outcome); recorded.Code != http.StatusCreated {
		t.Fatalf("the outcome from the session that accepted: status=%d body=%s, want 201", recorded.Code, recorded.Body.String())
	}
	if got, want := answeredAttempts(t, rig.database, command), []string{
		"comment 3=session:s-alpha/2 ran", "message 3=session:s-alpha/2 ran",
	}; !slices.Equal(got, want) {
		t.Errorf("the outcome is on the attempts %q, want %q", got, want)
	}
	if plain := answerAttempt(t, rig, messagePath, command, "s-gamma", 1, map[string]any{"body": "I can explain the output."}); plain.Code != http.StatusCreated {
		t.Fatalf("the successor's plain reply: status=%d body=%s, want 201", plain.Code, plain.Body.String())
	}
	if got, want := answeredAttempts(t, rig.database, command), []string{
		"comment 1=session:s-alpha/1 no outcome", "comment 3=session:s-alpha/2 ran",
		"message 1=session:s-alpha/1 no outcome", "message 3=session:s-alpha/2 ran",
	}; !slices.Equal(got, want) {
		t.Errorf("after the successor's reply the answered attempts are %q, want %q", got, want)
	}
}

func TestAMessageCallbackKeepsToItsAttemptsStoredTarget(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	const first, second = "session:s-alpha", "session:s-beta"
	written := func(target string) string {
		return createIssueMessage(t, rig.handler, rig.issue, map[string]any{
			"body": "Please check the release notes.", "target": target, "delivery": "steer",
		}, "alice").ID
	}
	uncopied, frozen, unknown := written("role:r-alpha"), written(first), written(first)
	execRows(t, rig.database, 1, `update message_deliveries set state = 'sent', session_id = 's-alpha' where message_id = $1`, uncopied)
	execRows(t, rig.database, 2, `
		update message_deliveries set state = 'failed', error = 'refused' where message_id = any($1::uuid[])
	`, []string{frozen, unknown})
	partlyCarried(t, rig.database, frozen, 1, second)
	partlyCarried(t, rig.database, unknown, 0, second)
	moved := movedMessages(t, rig, first)[0]
	oneMentionLeft := func(t *testing.T) string {
		reply := movedReply(t, rig, moved, "steer", first, second)
		execRows(t, rig.database, 1, `delete from comment_mentions where comment_id = $1 and target = $2`, reply, first)
		return reply
	}
	answer := map[string]any{"body": "I took it."}

	for _, row := range []struct {
		name    string
		post    func(t *testing.T) string
		answers bool
	}{
		{"an attempt with both stored addresses", func(t *testing.T) string {
			reply := oneMentionLeft(t)
			failFirstAttempts(t, rig, reply, 2)
			return reply
		}, true},
		{"an attempt whose comment side is lost", func(t *testing.T) string {
			reply := oneMentionLeft(t)
			failFirstAttempts(t, rig, reply, 2)
			execRows(t, rig.database, 1, `delete from comment_deliveries where comment_id = $1 and target = $2`, reply, first)
			return reply
		}, false},
		{"an attempt that the copy has not reached", func(*testing.T) string { return frozen }, true},
		{"an attempt with no stored target", func(*testing.T) string { return unknown }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			post := row.post(t)
			requireCallbackRefused(t, rig, "the answer of the session that the message names now", post, "s-beta", 1, answer)
			if !row.answers {
				return
			}
			if taken := answerAttempt(t, rig, messagePath, post, "s-alpha", 1, answer); taken.Code != http.StatusCreated {
				t.Fatalf("the answer of the session that the attempt names: status=%d body=%s, want 201", taken.Code, taken.Body.String())
			}
			if got, want := answeredAttempts(t, rig.database, post), []string{
				"comment 1=session:s-alpha/1 no outcome", "message 1=session:s-alpha/1 no outcome",
			}; !slices.Equal(got, want) {
				t.Errorf("the answer is on the attempts %q, want %q", got, want)
			}
		})
	}

	severalTargets, direct := movedReply(t, rig, moved, "steer", first, second), enterPostAttemptDirectMessage(t, rig)
	release1CommentRetry(t, rig, direct, "role:s-alpha", "agent:s-alpha", false)
	for _, row := range []struct {
		name, post, session, code string
		status                    int
	}{
		{"an accept of an issue post's attempt by its own session", severalTargets, "s-beta", "ACCEPT_NOT_DIRECT", http.StatusConflict},
		{"an accept of an issue post's attempt by another target's session", severalTargets, "s-alpha", "ACCEPT_FORBIDDEN", http.StatusForbidden},
		{"an accept of a role's attempt by the session that has the role's name", direct, "s-alpha", "ACCEPT_FORBIDDEN", http.StatusForbidden},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := callbackState(t, rig.database)
			refused := acceptDelivery(t, rig.handler, row.post, 2, row.session)
			if refused.Code != row.status || responseCode(t, refused) != row.code {
				t.Errorf("status=%d body=%s, want %d %s", refused.Code, refused.Body.String(), row.status, row.code)
			}
			if after := callbackState(t, rig.database); after != before {
				t.Errorf("the accept changed what Dispatch stores from\n  %s\nto\n  %s", before, after)
			}
		})
	}

	t.Run("a message that has no comment is answered by its role's holder", func(t *testing.T) {
		rig.listened.answerWith(func(path string, _ []byte) (int, any) {
			if path != "/v1/roles/r-alpha" {
				return 0, nil
			}
			return http.StatusOK, map[string]any{"role": "r-alpha", "holder": "s-beta", "title": "beta", "holder_state": envoy.StateLive}
		})
		requireCallbackRefused(t, rig, "the answer of a session that holds no role", uncopied, "s-gamma", 1, answer)
		if taken := answerAttempt(t, rig, messagePath, uncopied, "s-beta", 1, answer); taken.Code != http.StatusCreated {
			t.Fatalf("the holder's answer: status=%d body=%s, want 201", taken.Code, taken.Body.String())
		}
		enterPostAttemptRequireMessage(t, rig.database, uncopied, "1=role:r-alpha/1")
	})

	for _, row := range []struct {
		name string
		act  func(t *testing.T, reply string) *httptest.ResponseRecorder
		want []string
	}{
		{"an error's receipt", func(t *testing.T, reply string) *httptest.ResponseRecorder {
			settleAttempt(t, rig.database, reply, first, 1, "sent", "s-alpha")
			return answerAttempt(t, rig, messagePath, reply, "s-alpha", 1, map[string]any{"error": "I cannot take it."})
		}, []string{"message.delivery 1 session:s-alpha failed"}},
		{"a delete's receipts", func(t *testing.T, reply string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodDelete, "/api/v1/messages/"+reply, nil, "alice")
		}, []string{"message.delivery 1 session:s-alpha failed", "message.delivery 2 session:s-beta failed"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			reply := oneMentionLeft(t)
			if acted := row.act(t, reply); acted.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s, want 200", acted.Code, acted.Body.String())
			}
			if got := enterPostAttemptAddresses(t, rig.database, `
				select format('%s %s %s %s', type, payload ->> 'attempt', payload ->> 'target', payload ->> 'state') from events
				where type in ('comment.delivery', 'message.delivery') and coalesce(payload ->> 'comment_id', payload ->> 'message_id') = $1
				order by id
			`, reply); !slices.Equal(got, row.want) {
				t.Errorf("the receipts are %q, want %q", got, row.want)
			}
		})
	}
}
