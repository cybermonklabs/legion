//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func AddAskBlock(t *testing.T, handler http.Handler, artifactID, blockID, question string) {
	t.Helper()
	written := SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"actor": SessionActor(),
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": ":::ask{#" + blockID + "}\n" + question + "\n:::\n"}},
	})
	if written.Code != http.StatusOK {
		t.Fatalf("write the ask block %q: status=%d body=%s", blockID, written.Code, written.Body.String())
	}
	AwaitIndexedAskBlock(t, handler, artifactID, blockID, question)
}

func QuestionEdges(t *testing.T, database *store.Store, fromKind, fromID, askID string) int {
	t.Helper()
	var edges int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(distinct (to_kind, to_id)) from text_links
		where from_kind = $1 and from_id = $2 and to_kind = 'ask' and to_id = $3
	`, fromKind, fromID, askID).Scan(&edges); err != nil {
		t.Fatalf("count the `#q1` edges of %s %s: %v", fromKind, fromID, err)
	}
	return edges
}
