//go:build testhooks

package apitest

import (
	"context"
	"maps"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func AwaitNoSettlementOwedOn(t *testing.T, database *store.Store, documentClock *clocktest.Fake) {
	t.Helper()
	var owed []string
	settled := false
	testcleanup.Add(t, func() {
		if !settled {
			t.Logf("the settlements owed at the last read: %v", owed)
		}
	})
	AwaitSettledOn(t, "every document to settle (the settlements owed)", func() ([]string, bool) {
		rows, err := database.Pool.Query(context.Background(),
			`select artifact_id::text || ' marked at ' || marked_at::text from doc_settlements_pending order by marked_at, artifact_id`)
		if err == nil {
			owed, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil {
			t.Fatalf("read the settlements owed: %v", err)
		}
		return owed, len(owed) == 0
	}, documentClock)
	settled = true
}

func StatusChangeOf(key string, body map[string]any) RuleWrite {
	return RuleWrite{http.MethodPost, "/api/v1/issues/" + key + "/status-change", body}
}

func WithMembers(body map[string]any, members map[string]any) map[string]any {
	out := maps.Clone(body)
	maps.Copy(out, members)
	return out
}

type RuleState struct {
	Status string
	Parent *string
}

func IssueEventCount(t *testing.T, database *store.Store, issue, kind string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events where issue_key = $1 and type = $2
	`, issue, kind).Scan(&count); err != nil {
		t.Fatalf("count the %s events of %s: %v", kind, issue, err)
	}
	return count
}

func RequireEachClosedOnce(t *testing.T, database *store.Store, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if closed := IssueEventCount(t, database, key, "issue.closed"); closed != 1 {
			t.Errorf("%s holds %d issue.closed events, want one", key, closed)
		}
	}
}
