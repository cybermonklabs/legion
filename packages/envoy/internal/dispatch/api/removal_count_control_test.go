package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The query of dispatch://INFRA-9354/comment/bfc8c1e5-1ade-415e-b0c6-bf8d2074798d, word for word.
const removalCountQuery = `select type, count(*), min(created_at), max(created_at) from public.events where type in ('subscription.removed', 'subscription.removal_requested', 'subscription.remove_requested') and created_at >= now() - interval '90 days' group by 1`

func TestTheRemovalCountSeesARemoval(t *testing.T) {
	database := storetest.Open(t)
	bootstrap := newSubscribersHandler(t, database, "")
	key := createTestIssue(t, bootstrap, "TEST", "Issue")
	envoyURL, listener := newFakeListener(t, map[string][]string{
		"planner": {"notifications.dispatch.issue." + key, "notifications.dispatch.issue." + key + ".>"},
	}, nil)
	handler := newSubscribersHandler(t, database, envoyURL)
	count := func(when string) map[string]int {
		rows, err := database.Pool.Query(t.Context(), `select type, count from (`+removalCountQuery+`) c(type, count, first, last)`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		seen := map[string]int{}
		for rows.Next() {
			var kind string
			var n int
			if err := rows.Scan(&kind, &n); err != nil {
				t.Fatal(err)
			}
			seen[kind] = n
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		t.Logf("CONTROL %s: %d rows %v", when, len(seen), seen)
		return seen
	}
	if seen := count("before any removal"); len(seen) != 0 {
		t.Fatalf("before a removal the query returns %v", seen)
	}
	response := dispatchRequest(t, handler, http.MethodDelete, "/api/v2/issues/"+key+"/subscribers/planner", nil, "alice")
	t.Logf("CONTROL DELETE /api/v2/issues/%s/subscribers/planner by a person: %d", key, response.Code)
	if seen := count("after one removal"); seen["subscription.removed"] != 1 || seen["subscription.remove_requested"] != 1 {
		t.Fatalf("after one removal the query returns %v", seen)
	}
	envoyURL, listener = newFakeListener(t, map[string][]string{
		"builder": {"notifications.dispatch.issue." + key + ".>"},
	}, nil)
	listener.failUnsubscribe = true
	handler = newSubscribersHandler(t, database, envoyURL)
	response = dispatchRequest(t, handler, http.MethodDelete, "/api/v2/issues/"+key+"/subscribers/builder", nil, "alice")
	t.Logf("CONTROL DELETE whose listener call fails: %d", response.Code)
	if seen := count("after a removal that failed at the listener"); seen["subscription.removed"] != 1 || seen["subscription.remove_requested"] != 2 {
		t.Fatalf("after a failed removal the query returns %v", seen)
	}
}
