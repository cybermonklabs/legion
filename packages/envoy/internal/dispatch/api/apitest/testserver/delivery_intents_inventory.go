//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type InventoryRig struct {
	*IntentRig
	Document string
	Commits  *DeliveryCommits
}

type DeliveryCommits struct {
	Database *store.Store

	mu       sync.Mutex
	reading  bool
	rollback bool
	held     []heldDeliveryWrite
}

type heldDeliveryWrite struct {
	write   core.DeliveryWriteForTest
	intents []model.DeliveryIntent
	events  map[int64]apitest.HeldIntentEvent
	claims  map[string]*time.Time
	err     error
}

func (c *DeliveryCommits) BeforeCommit(ctx context.Context, tx pgx.Tx, write core.DeliveryWriteForTest) error {
	c.mu.Lock()
	reading, rollback := c.reading, c.rollback
	c.mu.Unlock()
	if !reading {
		return nil
	}
	held := c.Read(ctx, tx, write)
	c.mu.Lock()
	c.held = append(c.held, held)
	c.mu.Unlock()
	switch {
	case held.err != nil:
		return held.err
	case rollback:
		return core.ErrorfForTest(apicode.DatabaseUnavailable, "the test rolls this write back at its seam before the commit")
	}
	return nil
}

func (c *DeliveryCommits) Read(ctx context.Context, tx pgx.Tx, write core.DeliveryWriteForTest) heldDeliveryWrite {
	held := heldDeliveryWrite{write: write, events: map[int64]apitest.HeldIntentEvent{}, claims: map[string]*time.Time{}}
	inTransaction, err := ReadDeliveryIntents(ctx, tx, `true`)
	if err != nil {
		held.err = fmt.Errorf("read delivery_intents through the write's own transaction: %w", err)
		return held
	}
	committed, err := ReadDeliveryIntents(context.Background(), c.Database.Pool, `true`)
	if err != nil {
		held.err = fmt.Errorf("read the committed delivery_intents: %w", err)
		return held
	}
	for _, intent := range inTransaction {
		if !slices.ContainsFunc(committed, func(before model.DeliveryIntent) bool { return before.ID == intent.ID }) {
			held.intents = append(held.intents, intent)
		}
	}
	for _, intent := range held.intents {
		if intent.EventID != nil {
			var event apitest.HeldIntentEvent
			if err := tx.QueryRow(ctx, `
				select type, seq, coalesce(payload ->> 'id', '') from events where id = $1
			`, *intent.EventID).Scan(&event.Kind, &event.Seq, &event.Post); err != nil {
				held.err = fmt.Errorf("read event %d of intent %s through the write's transaction: %w", *intent.EventID, intent.ID, err)
				return held
			}
			held.events[*intent.EventID] = event
		}
		var claimed *time.Time
		if err = tx.QueryRow(ctx, `
			select claimed_at from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3
		`, intent.PostID, intent.Target, intent.Attempt).Scan(&claimed); err != nil {
			held.err = fmt.Errorf("read the attempt row of intent %s (%s %s attempt %d) through the write's transaction: %w",
				intent.ID, intent.PostID, intent.Target, intent.Attempt, err)
			return held
		}
		held.claims[intent.ID] = claimed
	}
	return held
}

func (rig *InventoryRig) during(rollback bool, send func() *httptest.ResponseRecorder) (*httptest.ResponseRecorder, []heldDeliveryWrite, []apitest.ListenerRequest) {
	c := rig.Commits
	c.mu.Lock()
	c.reading, c.rollback = true, rollback
	mark := len(c.held)
	c.mu.Unlock()
	heard := rig.Listened.Mark()
	response := send()
	c.mu.Lock()
	c.reading, c.rollback = false, false
	held := slices.Clone(c.held[mark:])
	c.mu.Unlock()
	return response, held, rig.Listened.Since(heard)
}

func (rig *InventoryRig) Rows() []apitest.InventoryRow {
	issueOwner, documentOwner := "issue:"+rig.Issue, "artifact:"+rig.Document
	var rows []apitest.InventoryRow
	for _, owner := range []struct {
		name, pattern, path, owner string
	}{
		{"an issue", "/issues/{key}/comments", "/issues/" + rig.Issue + "/comments", issueOwner},
		{"a document", "/artifacts/{id}/comments", "/artifacts/" + rig.Document + "/comments", documentOwner},
	} {
		for _, version := range []string{"v1", "v2"} {
			for _, target := range []string{"session:s-alpha", "role:r-alpha"} {
				rows = append(rows, apitest.InventoryRow{
					Name:    fmt.Sprintf("a comment on %s mentioning %s (%s)", owner.name, target, version),
					Routes:  []string{"POST /api/" + version + owner.pattern},
					Prepare: rig.CommentCreate("/api/"+version+owner.path, target, owner.owner),
					Status:  http.StatusCreated,
				})
			}
		}
	}
	for _, version := range []string{"v1", "v2"} {
		rows = append(rows,
			apitest.InventoryRow{
				Name: "the edit of a comment that adds a mention (" + version + ")", Routes: []string{"PATCH /api/" + version + "/comments/{id}"},
				Prepare: rig.commentEdit(version), Status: http.StatusOK,
			},
			apitest.InventoryRow{
				Name: "a message to a session on the agents route (" + version + ")", Routes: []string{"POST /api/" + version + "/agents/{session_id}/messages"},
				Prepare: rig.sessionPost("/api/" + version + "/agents/s-alpha/messages"), Status: http.StatusCreated,
			},
			apitest.InventoryRow{
				Name: "a direct post to a session (" + version + ")", Routes: []string{"POST /api/" + version + "/agents/{session_id}/comments"},
				Prepare: rig.sessionPost("/api/" + version + "/agents/s-alpha/comments"), Status: http.StatusCreated,
			},
			apitest.InventoryRow{
				Name: "a message to a role on the issue route (" + version + ")", Routes: []string{"POST /api/" + version + "/issues/{key}/messages"},
				Prepare: rig.roleMessage(version), Status: http.StatusCreated,
			},
			apitest.InventoryRow{
				Name: "a broadcast to two sessions (" + version + ")", Routes: []string{"POST /api/" + version + "/broadcasts"},
				Prepare: rig.broadcast(version), Status: http.StatusCreated, Broadcast: true,
			},
			apitest.InventoryRow{
				Name: "a Retry of a mention (" + version + ")", Routes: []string{"POST /api/" + version + "/comments/{id}/deliveries"},
				Prepare: rig.mentionRetry(version), Status: http.StatusCreated,
			},
			apitest.InventoryRow{
				Name: "a Retry of a message (" + version + ")", Routes: []string{"POST /api/" + version + "/messages/{id}/deliveries"},
				Prepare: rig.messageRetry(version), Status: http.StatusCreated,
			},
		)
	}
	return rows
}

func writtenPostID(t *testing.T, what string, response *httptest.ResponseRecorder, want int) string {
	t.Helper()
	if response.Code != want {
		t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), want)
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
}

func (rig *InventoryRig) CommentCreate(path, target, owner string) func(*testing.T) apitest.InventoryWrite {
	return func(t *testing.T) apitest.InventoryWrite {
		body := apitest.InventoryBody("An inventory comment with a mention")
		return apitest.InventoryWrite{
			Send: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path,
					map[string]any{"body": body, "mentions": []map[string]any{{"target": target}}}, "alice")
			},
			Expect: func(t *testing.T, response *httptest.ResponseRecorder) apitest.InventoryExpectation {
				comment := writtenPostID(t, "the comment's create", response, http.StatusCreated)
				return apitest.InventoryExpectation{PostKind: model.IntentPostComment, PostID: comment,
					Intents: []apitest.WantIntent{apitest.MentionIntent(comment, target, 1, "comment.created", owner)}}
			},
		}
	}
}

func (rig *InventoryRig) MentionedComment(t *testing.T, what, target string) string {
	t.Helper()
	return writtenPostID(t, "set up "+what, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/comments",
		map[string]any{"body": apitest.InventoryBody(what), "mentions": []map[string]any{{"target": target}}}, "alice"), http.StatusCreated)
}

func (rig *InventoryRig) commentEdit(version string) func(*testing.T) apitest.InventoryWrite {
	return func(t *testing.T) apitest.InventoryWrite {
		comment := rig.MentionedComment(t, "An inventory comment an edit adds a mention to", "session:s-alpha")
		return apitest.InventoryWrite{
			Send: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/"+version+"/comments/"+comment,
					map[string]any{"body": apitest.InventoryBody("Now for [beta](dispatch://agent/s-beta) as well")}, "alice")
			},
			Expect: func(t *testing.T, response *httptest.ResponseRecorder) apitest.InventoryExpectation {
				if response.Code != http.StatusOK {
					t.Fatalf("the comment's edit: status=%d body=%s, want 200", response.Code, response.Body.String())
				}
				return apitest.InventoryExpectation{PostKind: model.IntentPostComment, PostID: comment,
					Intents: []apitest.WantIntent{apitest.MentionIntent(comment, "session:s-beta", 1, "comment.edited", "issue:"+rig.Issue)}}
			},
		}
	}
}

func (rig *InventoryRig) sessionPost(path string) func(*testing.T) apitest.InventoryWrite {
	return func(t *testing.T) apitest.InventoryWrite {
		body := apitest.InventoryBody("An inventory post to a session")
		return apitest.InventoryWrite{
			Send: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path,
					map[string]any{"body": body, "delivery": "steer"}, "alice")
			},
			Expect: func(t *testing.T, response *httptest.ResponseRecorder) apitest.InventoryExpectation {
				post := writtenPostID(t, "the post's create", response, http.StatusCreated)
				return apitest.InventoryExpectation{PostKind: model.IntentPostComment, PostID: post, Intents: []apitest.WantIntent{
					apitest.MentionIntent(post, "session:s-alpha", 1, "comment.created", "agent:s-alpha"),
				}}
			},
		}
	}
}

func (rig *InventoryRig) roleMessage(version string) func(*testing.T) apitest.InventoryWrite {
	return func(t *testing.T) apitest.InventoryWrite {
		body := apitest.InventoryBody("An inventory message to a role")
		return apitest.InventoryWrite{
			Send: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/"+version+"/issues/"+rig.Issue+"/messages",
					map[string]any{"body": body, "target": "role:r-alpha", "delivery": "steer"}, "alice")
			},
			Expect: func(t *testing.T, response *httptest.ResponseRecorder) apitest.InventoryExpectation {
				message := writtenPostID(t, "the message's create", response, http.StatusCreated)
				return apitest.InventoryExpectation{PostKind: model.IntentPostComment, PostID: message, Intents: []apitest.WantIntent{
					apitest.MentionIntent(message, "role:r-alpha", 1, "comment.created", "issue:"+rig.Issue),
				}}
			},
		}
	}
}

func (rig *InventoryRig) broadcast(version string) func(*testing.T) apitest.InventoryWrite {
	return func(t *testing.T) apitest.InventoryWrite {
		body := apitest.InventoryBody("An inventory broadcast")
		return apitest.InventoryWrite{
			Send: func() *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, rig.Handler, http.MethodPost, "/api/"+version+"/broadcasts",
					map[string]any{"body": body, "delivery": "steer", "session_ids": []string{"s-alpha", "s-beta"}}, "alice", uuid.NewString())
			},
			Expect: func(t *testing.T, response *httptest.ResponseRecorder) apitest.InventoryExpectation {
				if response.Code != http.StatusCreated {
					t.Fatalf("the broadcast's create: status=%d body=%s, want 201", response.Code, response.Body.String())
				}
				answer := apitest.DecodeBody[apitest.BroadcastAnswer](t, response)
				expectation := apitest.InventoryExpectation{PostKind: model.IntentPostBroadcast, PostID: answer.ID}
				for _, recipient := range answer.Recipients {
					expectation.Intents = append(expectation.Intents, apitest.MentionIntent(recipient.Message.ID,
						"session:"+recipient.SessionID, 1, "comment.created", "agent:"+recipient.SessionID))
				}
				if len(expectation.Intents) != 2 {
					t.Fatalf("the broadcast answered %d recipients, want s-alpha and s-beta: %s", len(expectation.Intents), response.Body.String())
				}
				return expectation
			},
		}
	}
}

func (rig *InventoryRig) mentionRetry(version string) func(*testing.T) apitest.InventoryWrite {
	return func(t *testing.T) apitest.InventoryWrite {
		comment := rig.MentionedComment(t, "An inventory comment whose mention is retried", "session:s-alpha")
		return apitest.InventoryWrite{
			Send: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/"+version+"/comments/"+comment+"/deliveries",
					map[string]any{"delivery": "steer", "target": "session:s-alpha"}, "alice")
			},
			Expect: func(t *testing.T, response *httptest.ResponseRecorder) apitest.InventoryExpectation {
				if response.Code != http.StatusCreated {
					t.Fatalf("the mention's Retry: status=%d body=%s, want 201", response.Code, response.Body.String())
				}
				attempt := apitest.DecodeBody[model.CommentDelivery](t, response).Attempt
				return apitest.InventoryExpectation{PostKind: model.IntentPostComment, PostID: comment,
					Intents: []apitest.WantIntent{apitest.MentionIntent(comment, "session:s-alpha", attempt, "comment.created", "issue:"+rig.Issue)}}
			},
		}
	}
}

func (rig *InventoryRig) messageRetry(version string) func(*testing.T) apitest.InventoryWrite {
	return func(t *testing.T) apitest.InventoryWrite {
		message := writtenPostID(t, "set up the message to retry", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/agents/s-alpha/messages",
			map[string]any{"body": apitest.InventoryBody("An inventory message that is retried"), "delivery": "steer"}, "alice"), http.StatusCreated)
		return apitest.InventoryWrite{
			Send: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/"+version+"/messages/"+message+"/deliveries",
					map[string]any{"delivery": "steer"}, "alice")
			},
			Expect: func(t *testing.T, response *httptest.ResponseRecorder) apitest.InventoryExpectation {
				if response.Code != http.StatusCreated {
					t.Fatalf("the message's Retry: status=%d body=%s, want 201", response.Code, response.Body.String())
				}
				attempt := apitest.DecodeBody[model.MessageDelivery](t, response).Attempt
				return apitest.InventoryExpectation{PostKind: model.IntentPostComment, PostID: message, Intents: []apitest.WantIntent{
					apitest.MentionIntent(message, "session:s-alpha", attempt, "comment.created", "agent:s-alpha"),
				}}
			},
		}
	}
}

func (rig *InventoryRig) Check(t *testing.T, row apitest.InventoryRow) {
	for _, rollback := range []bool{false, true} {
		ending := map[bool]string{false: "the committed run", true: "the run rolled back at the seam"}[rollback]
		write := row.Prepare(t)
		response, held, heard := rig.during(rollback, write.Send)
		if len(held) != 1 {
			t.Fatalf("%s: the write ran beforeDeliveryCommit %d times before its commit, want once (answered %d %s): "+
				"a writer of a delivery runs it once its write batch has run (dispatch://INFRA-7343, plan v9 Decision 2; its W3 makes each writer commit its intents there)",
				ending, len(held), response.Code, response.Body.String())
		}
		if held[0].err != nil {
			t.Fatalf("%s: the write's transaction holds no delivery intents to read before its commit (dispatch://INFRA-7343's W2 adds delivery_intents): %v",
				ending, held[0].err)
		}
		apitest.RequireListenerUntouched(t, ending, row.Broadcast, heard)
		if rollback {
			if response.Code >= 200 && response.Code < 300 {
				t.Fatalf("%s: the write answered %d %s, want the seam's failure", ending, response.Code, response.Body.String())
			}
			requireRolledBack(t, rig.Database, held[0])
			continue
		}
		if response.Code != row.Status {
			t.Fatalf("%s: the write answered %d %s, want %d", ending, response.Code, response.Body.String(), row.Status)
		}
		requireHeldIntents(t, held[0], write.Expect(t, response))
	}
}

func requireHeldIntents(t *testing.T, held heldDeliveryWrite, want apitest.InventoryExpectation) {
	t.Helper()
	if held.write.PostKind != want.PostKind || held.write.PostID != want.PostID {
		t.Errorf("the seam named the write %s %s, want %s %s", held.write.PostKind, held.write.PostID, want.PostKind, want.PostID)
	}
	var ids []string
	for _, intent := range held.intents {
		ids = append(ids, intent.ID)
	}
	if named := slices.Sorted(slices.Values(held.write.IntentIDs)); !slices.Equal(named, slices.Sorted(slices.Values(ids))) {
		t.Errorf("the seam named the intents %q, and the write's transaction holds %q of its own", named, ids)
	}
	if len(held.intents) != len(want.Intents) {
		t.Fatalf("the write's transaction holds %d delivery intents of its own before its commit, want %d, one per addressee (dispatch://INFRA-7343's W3): %+v",
			len(held.intents), len(want.Intents), held.intents)
	}
	for _, expected := range want.Intents {
		index := slices.IndexFunc(held.intents, func(intent model.DeliveryIntent) bool {
			return intent.PostID == expected.PostID && intent.Target == expected.Target
		})
		if index < 0 {
			t.Errorf("the write's transaction holds no intent of %s to %s: %+v", expected.PostID, expected.Target, held.intents)
			continue
		}
		intent := held.intents[index]
		got := apitest.WantIntent{
			PostKind: intent.PostKind, PostID: intent.PostID, Target: intent.Target, Attempt: intent.Attempt,
			Addressee: intent.Addressee, Reason: intent.Reason, DedupeID: intent.DedupeID, EventOwner: intent.EventOwner,
		}
		if intent.EventID != nil {
			event := held.events[*intent.EventID]
			got.EventType, got.EventPost = event.Kind, event.Post
			if intent.EventSeq != event.Seq {
				t.Errorf("intent %s orders by seq %d, and its event %d is seq %d of its owner", intent.ID, intent.EventSeq, *intent.EventID, event.Seq)
			}
		}
		if got != expected {
			t.Errorf("the write's intent of %s is\n  %+v\nwant\n  %+v", expected.Target, got, expected)
		}
		if intent.Delivery != "steer" || intent.ConnectedOnly {
			t.Errorf("intent %s goes in mode %q, connected_only %t, want steer with no ask for a running session", intent.ID, intent.Delivery, intent.ConnectedOnly)
		}
		if intent.State != model.IntentPending || intent.AttemptCount != 0 || intent.NextAttemptAt != nil || intent.LastError != nil || intent.SettledAt != nil {
			t.Errorf("intent %s is %s with %d tries (next %v, last error %v, settled %v), want pending and untried",
				intent.ID, intent.State, intent.AttemptCount, intent.NextAttemptAt, intent.LastError, intent.SettledAt)
		}
		claim := held.claims[intent.ID]
		if intent.ClaimedAt == nil || claim == nil || !intent.ClaimedAt.Equal(*claim) {
			t.Errorf("intent %s holds the claim %v and its attempt row %v, want the one claim on both (plan v9, Decision 1)", intent.ID, intent.ClaimedAt, claim)
		}
	}
}

func requireRolledBack(t *testing.T, database *store.Store, held heldDeliveryWrite) {
	t.Helper()
	if len(held.intents) == 0 {
		t.Fatalf("the rolled-back write's transaction held no delivery intent before its commit, want its intents there (dispatch://INFRA-7343's W3)")
	}
	ids := make([]string, 0, len(held.intents))
	for _, intent := range held.intents {
		ids = append(ids, intent.ID)
	}
	left, err := ReadDeliveryIntents(context.Background(), database.Pool, `id = any($1::uuid[])`, ids)
	if err != nil {
		t.Fatalf("read the rolled-back write's intents: %v", err)
	}
	if len(left) > 0 {
		t.Errorf("the write rolled back, and its intents are still there: %+v", left)
	}
	for _, intent := range held.intents {
		var attempts int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3
		`, intent.PostID, intent.Target, intent.Attempt).Scan(&attempts); err != nil {
			t.Fatalf("read the attempt row of the rolled-back intent %s: %v", intent.ID, err)
		}
		if attempts != 0 {
			t.Errorf("the write rolled back, and attempt %d of %s %s is still there", intent.Attempt, intent.PostID, intent.Target)
		}
	}
}

func (rig *InventoryRig) KeyedRows() []apitest.KeyedRepeatRow {
	comment := apitest.InventoryBody("An inventory comment repeated under its key")
	message := apitest.InventoryBody("An inventory message repeated under its key")
	broadcast := apitest.InventoryBody("An inventory broadcast repeated under its key")
	return []apitest.KeyedRepeatRow{
		{
			Name: "the repeat of a keyed comment",
			Write: func(t *testing.T, key string) *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/comments",
					map[string]any{"body": comment, "mentions": []map[string]any{{"target": "session:s-alpha"}}}, "alice", key)
			},
			Posts: func(t *testing.T, response *httptest.ResponseRecorder) []string {
				return []string{writtenPostID(t, "the keyed comment", response, http.StatusCreated)}
			},
		},
		{
			Name: "the repeat of a keyed message",
			Write: func(t *testing.T, key string) *httptest.ResponseRecorder {
				return apitest.PostAgentMessageKeyed(t, rig.Handler, "s-alpha", map[string]any{"body": message, "delivery": "steer"}, "alice", key)
			},
			Posts: func(t *testing.T, response *httptest.ResponseRecorder) []string {
				return []string{writtenPostID(t, "the keyed message", response, http.StatusCreated)}
			},
		},
		{
			Name: "the repeat of a keyed broadcast",
			Write: func(t *testing.T, key string) *httptest.ResponseRecorder {
				return apitest.PostBroadcastKeyed(t, rig.Handler,
					map[string]any{"body": broadcast, "delivery": "steer", "session_ids": []string{"s-alpha", "s-beta"}}, "alice", key)
			},
			Posts: func(t *testing.T, response *httptest.ResponseRecorder) []string {
				if response.Code != http.StatusCreated {
					t.Fatalf("the keyed broadcast: status=%d body=%s, want 201", response.Code, response.Body.String())
				}
				var copies []string
				for _, recipient := range apitest.DecodeBody[apitest.BroadcastAnswer](t, response).Recipients {
					copies = append(copies, recipient.Message.ID)
				}
				return copies
			},
		},
	}
}

func (rig *InventoryRig) CheckRepeat(t *testing.T, row apitest.KeyedRepeatRow) {
	key := uuid.NewString()
	first := row.Write(t, key)
	posts := row.Posts(t, first)
	intents := IntentsOf(t, rig.Database, posts...)
	if len(intents) != len(posts) {
		t.Fatalf("the first run of the keyed write committed %d delivery intents, want one for each of %v (dispatch://INFRA-7343's W3): %+v",
			len(intents), posts, intents)
	}
	attempts := apitest.AttemptRowsOf(t, rig.Database, posts)
	repeat, held, heard := rig.during(false, func() *httptest.ResponseRecorder { return row.Write(t, key) })
	if repeat.Code != first.Code || !apitest.SameJSON(t, first.Body.Bytes(), repeat.Body.Bytes()) {
		t.Errorf("the repeat under the key answered %d %s, want the first run's answer %d %s",
			repeat.Code, repeat.Body.String(), first.Code, first.Body.String())
	}
	for _, write := range held {
		if write.err != nil || len(write.intents) > 0 || len(write.write.IntentIDs) > 0 {
			t.Errorf("the repeat under the key committed a write holding %+v (%v), want none", write.intents, write.err)
		}
	}
	if len(heard) > 0 {
		t.Errorf("the repeat under the key called the listener: %q, want nothing sent and nothing resolved (dispatch://INFRA-7343, R1)", heard)
	}
	if after := IntentsOf(t, rig.Database, posts...); !reflect.DeepEqual(after, intents) {
		t.Errorf("the repeat under the key left the intents\n  %+v\nwhere the first run committed\n  %+v", after, intents)
	}
	if after := apitest.AttemptRowsOf(t, rig.Database, posts); !slices.Equal(after, attempts) {
		t.Errorf("the repeat under the key left the attempts %q, where the first run committed %q", after, attempts)
	}
}
