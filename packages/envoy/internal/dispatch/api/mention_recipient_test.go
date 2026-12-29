package api

import (
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (rig *messageRecipientRig) mentionAttempts(t *testing.T, commentID string) []model.CommentDelivery {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `
		select `+inboxsql.CommentDeliveryColumns+` from comment_deliveries where comment_id = $1 order by target, attempt
	`, commentID)
	if err != nil {
		t.Fatalf("read the attempts of comment %s: %v", commentID, err)
	}
	attempts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.CommentDelivery, error) { return scanCommentDelivery(row) })
	if err != nil {
		t.Fatalf("read the attempts of comment %s: %v", commentID, err)
	}
	return attempts
}

func mentioning(targets ...string) map[string]any {
	mentions := make([]map[string]string, len(targets))
	for index, target := range targets {
		mentions[index] = map[string]string{"target": target}
	}
	return map[string]any{"body": "Please look at this.", "mentions": mentions}
}

func requireComment(t *testing.T, response *httptest.ResponseRecorder, status int) model.Comment {
	t.Helper()
	if response.Code != status {
		t.Fatalf("write a comment: %d %s, want %d", response.Code, response.Body.String(), status)
	}
	return decodeBody[model.Comment](t, response)
}
