//go:build testhooks

package apitest

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func AwaitNoSettlementOwedOn(t *testing.T, database *store.Store, documentClock *clocktest.Fake) {
	t.Helper()
	AwaitSettledOn(t, "every document to settle (the settlements owed)", func() (int, bool) {
		var owed int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_settlements_pending`).Scan(&owed); err != nil {
			t.Fatalf("read the settlements owed: %v", err)
		}
		return owed, owed == 0
	}, documentClock)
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

func ChangedOf(t *testing.T, response *httptest.ResponseRecorder) []string {
	t.Helper()
	answer := DecodeBody[core.StatusChangeAnswerForTest](t, response)
	listed := make([]string, 0, len(answer.Changed))
	for _, entry := range answer.Changed {
		listed = append(listed, entry.Key+" "+entry.Status+" under "+core.DerefForTest(entry.Parent))
	}
	return listed
}

func RequireEachClosedOnce(t *testing.T, database *store.Store, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if closed := IssueEventCount(t, database, key, "issue.closed"); closed != 1 {
			t.Errorf("%s holds %d issue.closed events, want one", key, closed)
		}
	}
}
