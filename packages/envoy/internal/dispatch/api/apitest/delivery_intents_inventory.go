//go:build testhooks

package apitest

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type HeldIntentEvent struct {
	Kind string
	Seq  int64
	Post string
}

type InventoryRow struct {
	Name      string
	Routes    []string
	Prepare   func(t *testing.T) InventoryWrite
	Status    int
	Broadcast bool
}

type InventoryWrite struct {
	Send   func() *httptest.ResponseRecorder
	Expect func(t *testing.T, response *httptest.ResponseRecorder) InventoryExpectation
}

type InventoryExpectation struct {
	PostKind, PostID string
	Intents          []WantIntent
}

type WantIntent struct {
	PostKind, PostID, Target string
	Attempt                  int
	Addressee, Reason        string
	DedupeID                 string
	EventType, EventPost     string
	EventOwner               string
}

func MentionIntent(comment, target string, attempt int, eventType, owner string) WantIntent {
	return WantIntent{
		PostKind: model.IntentPostComment, PostID: comment, Target: target, Attempt: attempt,
		Addressee: addresseeOf(target), Reason: model.IntentReasonMention,
		DedupeID:  model.CommentMentionIdempotencyKey(comment, target, "steer", attempt),
		EventType: eventType, EventPost: comment, EventOwner: owner,
	}
}

func addresseeOf(target string) string {
	if role, ok := strings.CutPrefix(target, "role:"); ok {
		return role
	}
	return strings.TrimPrefix(target, "session:")
}

func InventoryBody(what string) string {
	return what + " (" + uuid.NewString() + ")"
}

type BroadcastAnswer struct {
	ID         string `json:"id"`
	Recipients []struct {
		SessionID string `json:"session_id"`
		Message   struct {
			ID string `json:"id"`
		} `json:"message"`
	} `json:"recipients"`
}

func RequireListenerUntouched(t *testing.T, ending string, broadcast bool, heard []envoytest.Call) {
	t.Helper()
	var refused []string
	for _, call := range heard {
		if !broadcast || call.Sends() || call.Ask == envoytest.AskRole {
			refused = append(refused, call.String())
		}
	}
	if len(refused) > 0 {
		t.Fatalf("%s: the request called Envoy while it ran: %q; a write that makes a delivery sends nothing and resolves no role holder (dispatch://INFRA-7343, R1; its W3)",
			ending, refused)
	}
}

type KeyedRepeatRow struct {
	Name  string
	Write func(t *testing.T, key string) *httptest.ResponseRecorder
	Posts func(t *testing.T, response *httptest.ResponseRecorder) []string
}

func AttemptRowsOf(t *testing.T, database *store.Store, posts []string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select comment_id::text || ' ' || target || ' ' || attempt || ' ' || state from comment_deliveries
		where comment_id = any($1::uuid[])
		order by 1
	`, posts)
	if err != nil {
		t.Fatalf("read the attempts of %v: %v", posts, err)
	}
	attempts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the attempts of %v: %v", posts, err)
	}
	return attempts
}
