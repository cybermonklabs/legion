//go:build testhooks

// mention_edges_test.go holds the readings of a key's edges and backlinks that the tests of the
// one source of a mention share (ask_block_mention_test.go): every stored edge pointing at a key,
// and the issue read's referenced_by_count of it against its baseline.
package apitest

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// edgeRowsTo is every stored edge pointing at the issue key, each as "<table> <source> <kind>",
// so a failure names what still cites it rather than only how many do.
func EdgeRowsTo(t *testing.T, database *store.Store, key string) string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select 'refs ' || from_kind || ' ' || from_id from refs where to_kind = 'issue' and to_id = $1
		union all
		select 'block_refs ' || artifact_id::text || '#' || block_id || ' ' || kind
		from block_refs where to_kind = 'issue' and to_id = $1
		union all
		select 'comment_block_refs ' || comment_id::text || '#' || block_id || ' ' || kind
		from comment_block_refs where to_kind = 'issue' and to_id = $1
		union all
		select 'message_block_refs ' || message_id::text || '#' || block_id || ' ' || kind
		from message_block_refs where to_kind = 'issue' and to_id = $1
		union all
		select 'ask_block_refs ' || ask_id::text || '#' || block_id || ' ' || kind
		from ask_block_refs where to_kind = 'issue' and to_id = $1
		order by 1
	`, key)
	if err != nil {
		t.Fatalf("read the edges pointing at %s: %v", key, err)
	}
	defer rows.Close()
	listed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the edges pointing at %s: %v", key, err)
	}
	if len(listed) == 0 {
		return "no stored edge"
	}
	return strings.Join(listed, "; ")
}

// backlinkBaselines is the referenced_by_count of each key before any text of the test cites it.
// An issue carries the inbound edges of its own content whatever cites it - its spec document is
// about it - so a test that counts the mentions of a key counts them above this.
func BacklinkBaselines(t *testing.T, handler http.Handler, keys ...string) map[string]int {
	t.Helper()
	base := make(map[string]int, len(keys))
	for _, key := range keys {
		base[key] = IssueBacklinkCount(t, handler, key)
	}
	return base
}

// issueBacklinkCount is the referenced_by_count the issue read carries.
func IssueBacklinkCount(t *testing.T, handler http.Handler, key string) int {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read issue %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	return DecodeBody[struct {
		ReferencedByCount int `json:"referenced_by_count"`
	}](t, response).ReferencedByCount
}

// requireBacklinkCount fails unless the issue read counts want mentions above the key's own
// baseline, naming the stored edges when it does.
func RequireBacklinkCount(t *testing.T, handler http.Handler, database *store.Store, base map[string]int, key string, want int) {
	t.Helper()
	count := IssueBacklinkCount(t, handler, key)
	if count != base[key]+want {
		t.Fatalf("issue %q referenced_by_count = %d, want %d (%d before anything cited it, and %d mention); its stored edges are %s",
			key, count, base[key]+want, base[key], want, EdgeRowsTo(t, database, key))
	}
}

// mentionTargetIssue is an issue a test's texts name, with a title of its own so the duplicate
// check lets each of a set through (it compares the words of the titles).
func MentionTargetIssue(t *testing.T, handler http.Handler, project, title string) model.Issue {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "force": true,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the target issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return DecodeBody[model.Issue](t, response)
}
