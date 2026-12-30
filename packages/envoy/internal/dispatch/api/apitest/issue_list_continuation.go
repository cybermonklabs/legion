//go:build testhooks

package apitest

import (
	"context"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func NextLinkOf(t testing.TB, resp *httptest.ResponseRecorder) (string, continuation.Token) {
	t.Helper()
	var next []string
	for _, value := range resp.Header().Values("Link") {
		if strings.Contains(value, `rel="next"`) {
			next = append(next, value)
		}
	}
	if len(next) != 1 {
		t.Fatalf(`the answer carries %d Link values with rel="next", want one: %q`, len(next), resp.Header().Values("Link"))
	}
	target, ok := strings.CutSuffix(strings.TrimPrefix(next[0], "<"), `>; rel="next"`)
	if !ok {
		t.Fatalf(`Link %q is not <target>; rel="next"`, next[0])
	}
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatalf("Link target %q: %v", target, err)
	}
	token, err := continuation.DecodeToken(parsed.Query().Get("page_token"))
	if err != nil {
		t.Fatalf("Link target %q names no page token that decodes: %v", target, err)
	}
	return next[0], token
}

type storedContinuation struct {
	Owner, Route, Path, Filters string
	Projects                    []string
	Total                       int
	CreatedAt, ExpiresAt        time.Time
	Chunks                      [][]string
}

func ReadStoredContinuation(t testing.TB, database *store.Store, id uuid.UUID) storedContinuation {
	t.Helper()
	ctx := context.Background()
	var stored storedContinuation
	if err := database.Pool.QueryRow(ctx, `
		select owner, route, path, filters, projects, total, created_at, expires_at
		from issue_continuations where id = $1::uuid
	`, id.String()).Scan(&stored.Owner, &stored.Route, &stored.Path, &stored.Filters, &stored.Projects, &stored.Total,
		&stored.CreatedAt, &stored.ExpiresAt); err != nil {
		t.Fatalf("read the continuation %s: %v", id, err)
	}
	rows, err := database.Pool.Query(ctx, `select chunk, keys from issue_continuation_keys where continuation_id = $1::uuid order by chunk`, id.String())
	if err != nil {
		t.Fatalf("read the key rows of %s: %v", id, err)
	}
	defer rows.Close()
	for rows.Next() {
		var chunk int
		var keys []string
		if err := rows.Scan(&chunk, &keys); err != nil {
			t.Fatalf("scan a key row of %s: %v", id, err)
		}
		if chunk != len(stored.Chunks) {
			t.Fatalf("the key rows of %s skip from chunk %d to %d", id, len(stored.Chunks)-1, chunk)
		}
		stored.Chunks = append(stored.Chunks, keys)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the key rows of %s: %v", id, err)
	}
	return stored
}

func (stored storedContinuation) KeptKeys() []string {
	return slices.Concat(stored.Chunks...)
}

func NextTargetOf(t testing.TB, resp *httptest.ResponseRecorder) (string, continuation.Token) {
	t.Helper()
	link, token := NextLinkOf(t, resp)
	return LinkTarget(link), token
}

func LinkTarget(link string) string {
	return strings.TrimSuffix(strings.TrimPrefix(link, "<"), `>; rel="next"`)
}

func ExpireContinuation(t *testing.T, database *store.Store, id uuid.UUID) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `
		update issue_continuations set created_at = created_at - interval '1 hour', expires_at = created_at - interval '45 minutes'
		where id = $1::uuid`, id.String())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the stored expires_at of continuation %s into the past: %v (%d rows)", id, err, tag.RowsAffected())
	}
}
