package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func audienceRig(t *testing.T, opened *store.Store) *inventoryRig {
	t.Helper()
	rig := enterPostAttemptRig(t, opened)
	rig.served.deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: rig.database}, ids)
	}
	return rig
}

type keyedWrite struct {
	path, key string
	agent     bool
	body      map[string]any
}

func (w keyedWrite) send(t *testing.T, rig *inventoryRig) *httptest.ResponseRecorder {
	t.Helper()
	if !w.agent {
		return keyedRequest(t, rig.handler, http.MethodPost, w.path, w.body, "alice", w.key)
	}
	data, err := json.Marshal(w.body)
	if err != nil {
		t.Fatalf("encode the write to %s: %v", w.path, err)
	}
	request := httptest.NewRequest(http.MethodPost, w.path, bytes.NewReader(data))
	request.Header.Set("Authorization", "Bearer agent-token")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(contracts.IdempotencyKeyHeader, w.key)
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	return response
}

func keyedError(route, post, session string, attempt int, target string) keyedWrite {
	body := map[string]any{
		"actor": map[string]any{"kind": "session", "id": session}, "attempt": attempt, "error": "I cannot take it.",
	}
	if target != "" {
		body["target"] = target
	}
	return keyedWrite{path: "/api/v1/" + route + "/" + post + "/reply", key: uuid.NewString(), agent: true, body: body}
}

func requireRecordedAttempts(t *testing.T, what string, response *httptest.ResponseRecorder, posts []string, want ...string) []int64 {
	t.Helper()
	recipients := decodeBody[struct {
		Recipients *model.WriteRecipients `json:"write_recipients"`
	}](t, response).Recipients
	if recipients == nil {
		t.Fatalf("%s names no recipients: status=%d body=%s", what, response.Code, response.Body.String())
	}
	got := []string{}
	for _, item := range recipients.Items {
		for _, attempt := range item.Attempts {
			if !slices.Contains(posts, attempt.ItemID) {
				t.Errorf("%s names an attempt of %s, want attempts of %v", what, attempt.ItemID, posts)
			}
			got = append(got, fmt.Sprintf("%s/%d %s %s to %s, kept %t",
				attempt.Target, attempt.Attempt, attempt.Delivery, attempt.State, deref(attempt.SessionID), attempt.Kept))
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("%s records the attempts\n  %q\nwant\n  %q", what, got, want)
	}
	return recipients.EventIDs
}

func requireReplayedAttempts(t *testing.T, rig *inventoryRig, write keyedWrite, first *httptest.ResponseRecorder, posts []string, want ...string) {
	t.Helper()
	again := write.send(t, rig)
	if again.Code != first.Code || !replayed(again) {
		t.Fatalf("the repeat of %s: status=%d replayed=%t body=%s, want the stored %d", write.path, again.Code, replayed(again), again.Body.String(), first.Code)
	}
	events := decodeBody[struct {
		Recipients model.WriteRecipients `json:"write_recipients"`
	}](t, first).Recipients.EventIDs
	if got := requireRecordedAttempts(t, "the repeat of "+write.path, again, posts, want...); len(events) == 0 || !slices.Equal(got, events) {
		t.Errorf("the repeat of %s names the events %v, want the first answer's %v", write.path, got, events)
	}
}

func settleAttempt(t *testing.T, database *store.Store, post, target string, number int, state, session string) {
	t.Helper()
	execRows(t, database, 1, `
		update comment_deliveries set state = $4, session_id = nullif($5, '') where comment_id = $1 and target = $2 and attempt = $3
	`, post, target, number, state, session)
}

func release1Attempt(t *testing.T, database *store.Store, post, target string) int {
	t.Helper()
	ctx := testwait.Context(t)
	var attempt int
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := store.EnterPostAttemptWrite(ctx, tx, []string{post}); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
			insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, state, claimed_at)
			select $1, $2, p.comment_attempt, p.post_attempt, 'steer', 'pending', now()
			from public.reserve_post_attempt($1, $2) p
			returning post_attempt
		`, post, target).Scan(&attempt)
	}); err != nil {
		t.Fatalf("write release 1's attempt of %s at %s: %v", post, target, err)
	}
	return attempt
}

func partlyCarried(t *testing.T, database *store.Store, post string, through int, current string) {
	t.Helper()
	execRows(t, database, 1, `
		insert into comments (id, issue_key, author, body, created_at, moved, send_key_form, attempt_import_target, attempt_import_through)
		select id, issue_key, author, body, created_at, true, 'message', target, $2::int from messages where id = $1
	`, post, through)
	execRows(t, database, 1, `update messages set target = $2 where id = $1`, post, current)
}

func TestAReplayedCreationNamesEachAttemptAtItsOwnTarget(t *testing.T) {
	t.Parallel()
	rig := audienceRig(t, storetest.OpenRelease1Mapping(t))
	issue := "/api/v1/issues/" + rig.issue
	message := keyedWrite{path: issue + "/messages", key: uuid.NewString(), body: map[string]any{
		"body": "Please check the release notes.", "target": "session:s-alpha", "delivery": "steer",
	}}
	broadcast := keyedWrite{path: "/api/v1/broadcasts", key: uuid.NewString(), body: map[string]any{
		"body": "The release starts now.", "delivery": "steer", "session_ids": []string{"s-alpha", "s-beta"},
	}}
	sent, announced := message.send(t, rig), broadcast.send(t, rig)
	post := writtenPostID(t, "the message", sent, http.StatusCreated)
	if announced.Code != http.StatusCreated {
		t.Fatalf("the broadcast: status=%d body=%s, want 201", announced.Code, announced.Body.String())
	}
	var copies []string
	for _, recipient := range decodeBody[struct {
		Recipients []struct {
			Message struct {
				ID string `json:"id"`
			} `json:"message"`
		} `json:"recipients"`
	}](t, announced).Recipients {
		copies = append(copies, recipient.Message.ID)
	}
	if len(copies) != 2 {
		t.Fatalf("the broadcast answered the copies %v, want two", copies)
	}
	storetest.ArmRelease1Mapping(t, rig.database)
	storetest.CarryRelease1Posts(t, rig.database, append([]string{post}, copies...)...)

	comment := keyedWrite{path: issue + "/comments", key: uuid.NewString(), body: map[string]any{
		"body": "Can you take the second part?", "reply_to": post, "delivery": "btw",
		"mentions": []map[string]any{{"target": "session:s-alpha"}, {"target": "role:r-alpha"}},
	}}
	answered := comment.send(t, rig)
	reply := writtenPostID(t, "the comment", answered, http.StatusCreated)

	t.Run("a message that an edit gave a mention", func(t *testing.T) {
		settleAttempt(t, rig.database, post, "session:s-alpha", 1, "sent", "s-alpha")
		addMentions(t, rig, post, "s-beta")
		settleAttempt(t, rig.database, post, "session:s-beta", 1, "queued", "s-alpha")
		if attempt := pressRetry(t, rig, messagePath, post, "aside"); attempt != 3 {
			t.Fatalf("the message Retry answered attempt %d, want the post's third", attempt)
		}
		settleAttempt(t, rig.database, post, "session:s-alpha", 2, "failed", "s-alpha")
		requireReplayedAttempts(t, rig, message, sent, []string{post},
			"session:s-alpha/1 steer sent to s-alpha, kept false",
			"session:s-alpha/2 aside failed to s-alpha, kept false",
			"session:s-beta/1 steer queued to s-alpha, kept true")
	})
	t.Run("each copy of a broadcast", func(t *testing.T) {
		settleAttempt(t, rig.database, copies[0], "session:s-alpha", 1, "sent", "s-alpha")
		settleAttempt(t, rig.database, copies[1], "session:s-beta", 1, "queued", "s-alpha")
		requireReplayedAttempts(t, rig, broadcast, announced, copies,
			"session:s-alpha/1 steer sent to s-alpha, kept false",
			"session:s-beta/1 steer queued to s-alpha, kept true")
	})
	t.Run("a comment with a role and its holder's session", func(t *testing.T) {
		settleAttempt(t, rig.database, reply, "session:s-alpha", 1, "sent", "s-alpha")
		settleAttempt(t, rig.database, reply, "role:r-alpha", 1, "queued", "s-alpha")
		if retried := enterPostAttemptCommentRetry(t, rig.handler, reply, "session:s-alpha"); retriedAttempt(t, retried) != 2 {
			t.Fatalf("the comment Retry answered %s, want the target's second attempt", retried.Body.String())
		}
		settleAttempt(t, rig.database, reply, "session:s-alpha", 2, "failed", "s-alpha")
		requireReplayedAttempts(t, rig, comment, answered, []string{reply},
			"role:r-alpha/1 btw queued to s-alpha, kept true",
			"session:s-alpha/1 btw sent to s-alpha, kept false",
			"session:s-alpha/2 steer failed to s-alpha, kept false")
	})
}

func TestAReceiptsAudienceIsItsAttemptAtTheStoredTarget(t *testing.T) {
	t.Parallel()
	rig := audienceRig(t, storetest.OpenRelease1Mapping(t))
	const first, second = "session:s-alpha", "session:s-beta"
	moved := movedMessages(t, rig, first)[0]
	reached := func(t *testing.T) string {
		reply := movedReply(t, rig, moved, "steer", first, second)
		execRows(t, rig.database, 2, `update comment_deliveries set state = 'sent', session_id = 's-alpha' where comment_id = $1`, reply)
		return reply
	}
	for _, route := range []struct {
		path   string
		write  func(t *testing.T) string
		number func(address int) (attempt int, target string)
	}{
		{messagePath, func(t *testing.T) string {
			reply := reached(t)
			execRows(t, rig.database, 1, `delete from comment_mentions where comment_id = $1 and target = $2`, reply, first)
			if attempt := pressRetry(t, rig, messagePath, reply, "steer"); attempt != 3 {
				t.Fatalf("the message Retry answered attempt %d, want the post's third", attempt)
			}
			return reply
		}, func(address int) (int, string) { return address, "" }},
		{commentPath, func(t *testing.T) string {
			reply := reached(t)
			if attempt := retriedAttempt(t, enterPostAttemptCommentRetry(t, rig.handler, reply, second)); attempt != 2 {
				t.Fatalf("the comment Retry answered attempt %d, want the target's second", attempt)
			}
			return reply
		}, func(address int) (int, string) {
			return []int{1, 1, 2}[address-1], []string{first, second, second}[address-1]
		}},
	} {
		t.Run(route.path, func(t *testing.T) {
			reply := route.write(t)
			settleAttempt(t, rig.database, reply, second, 2, "sent", "s-alpha")
			for address, want := range []string{first + "/1", second + "/1", second + "/2"} {
				attempt, target := route.number(address + 1)
				write := keyedError(route.path, reply, "s-alpha", attempt, target)
				errored := write.send(t, rig)
				if errored.Code != http.StatusOK {
					t.Fatalf("the error of %s: status=%d body=%s, want 200", want, errored.Code, errored.Body.String())
				}
				want += " steer failed to s-alpha, kept false"
				requireRecordedAttempts(t, "the error's answer", errored, []string{reply}, want)
				requireReplayedAttempts(t, rig, write, errored, []string{reply}, want)
			}
		})
	}
}

func TestARecordedAudienceLeavesOutAnAttemptWithNoStoredTarget(t *testing.T) {
	t.Parallel()
	rig := audienceRig(t, storetest.OpenRelease1Mapping(t))
	message := keyedWrite{path: "/api/v1/issues/" + rig.issue + "/messages", key: uuid.NewString(), body: map[string]any{
		"body": "Please check the release notes.", "target": "session:s-alpha", "delivery": "steer",
	}}
	sent := message.send(t, rig)
	post := writtenPostID(t, "the message", sent, http.StatusCreated)
	if attempt := pressRetry(t, rig, messagePath, post, "steer"); attempt != 2 {
		t.Fatalf("the Retry answered attempt %d, want 2", attempt)
	}
	execRows(t, rig.database, 2, `update message_deliveries set state = 'sent', session_id = 's-alpha' where message_id = $1`, post)
	partlyCarried(t, rig.database, post, 1, "session:s-beta")
	storetest.ArmRelease1Mapping(t, rig.database)
	requireReplayedAttempts(t, rig, message, sent, []string{post}, "session:s-alpha/1 steer sent to s-alpha, kept false")
}

func TestRecordedAudiencesStayAsTheyAreWithNoStoredPairs(t *testing.T) {
	t.Parallel()
	for _, schema := range []struct {
		name string
		open func(testing.TB) *store.Store
	}{
		{"without release 1's migrations", storetest.Open},
		{"with release 1's migrations before the arm", storetest.OpenRelease1Mapping},
	} {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			rig := audienceRig(t, schema.open(t))
			message := keyedWrite{path: "/api/v1/issues/" + rig.issue + "/messages", key: uuid.NewString(), body: map[string]any{
				"body": "Please check the release notes.", "target": "session:s-alpha", "delivery": "steer",
			}}
			sent := message.send(t, rig)
			post := writtenPostID(t, "the message", sent, http.StatusCreated)
			if attempt := pressRetry(t, rig, messagePath, post, "aside"); attempt != 2 {
				t.Fatalf("the Retry answered attempt %d, want 2", attempt)
			}
			execRows(t, rig.database, 2, `update message_deliveries set state = 'sent', session_id = 's-alpha' where message_id = $1`, post)
			errored := keyedError(messagePath, post, "s-alpha", 1, "").send(t, rig)
			if errored.Code != http.StatusOK {
				t.Fatalf("the session's error: status=%d body=%s, want 200", errored.Code, errored.Body.String())
			}
			requireRecordedAttempts(t, "the error's answer", errored, []string{post}, "session:s-alpha/1 steer failed to s-alpha, kept false")
			requireReplayedAttempts(t, rig, message, sent, []string{post},
				"session:s-alpha/1 steer failed to s-alpha, kept false",
				"session:s-alpha/2 aside sent to s-alpha, kept false")
		})
	}
}
