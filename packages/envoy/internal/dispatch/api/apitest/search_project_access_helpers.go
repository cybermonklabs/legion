//go:build testhooks

package apitest

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var EveryProjectViewer = *model.ServerViewer

func WithoutViewer[T any](arguments []T) []T {
	return slices.Clone(arguments[:len(arguments)-1])
}

func AccessWrite(t testing.TB, database *store.Store, what string, write func(tx pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin %s: %v", what, err)
	}
	defer tx.Rollback(ctx)
	if err := write(tx); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v", what, err)
	}
}

func SeedConversationFileComment(t testing.TB, database *store.Store) string {
	t.Helper()
	var file string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'photo-png', 'photo.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, ConversationSession).Scan(&file); err != nil {
		t.Fatalf("store a conversation's file: %v", err)
	}
	const fileComment = "00000000-0000-4000-8000-000000000542"
	SeedExec(t, database, "a comment on the conversation's file", `
		insert into comments (id, artifact_id, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', 'Zebraquill wording here.')
	`, fileComment, file)
	return fileComment
}

const ConversationSession = "session-0123456789abcdef"
