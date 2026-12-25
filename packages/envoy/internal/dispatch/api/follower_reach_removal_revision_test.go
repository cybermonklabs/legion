package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestSubscriptionRemovalRetryKeepsThePendingInterestRevision(t *testing.T) {
	for _, tc := range []struct {
		name   string
		revise bool
	}{
		{name: "same_interest_revision"},
		{name: "new_interest_revision_same_scope_and_topics", revise: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const (
				sessionID = "ses_pending_removal_revision"
				scope     = "public-session-scope"
				original  = uint64(31)
			)
			var mu sync.Mutex
			var topic string
			var requests []listenerwire.GuardedUnsubscribeRequest
			revision, held, failBeforeCAS, applied := original, true, true, 0
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/legion/agents/sessions/"):
					id := strings.TrimPrefix(r.URL.Path, "/v1/legion/agents/sessions/")
					WriteJSON(w, http.StatusNotFound, listenerwire.APIError{Error: "unknown legion agent " + id})
				case r.Method == http.MethodGet && r.URL.Query().Get("view") == listenerwire.SessionReachView:
					if r.URL.Path != "/v1/registry/"+sessionID {
						WriteJSON(w, http.StatusNotFound, listenerwire.APIError{Code: listenerwire.CodeDispatchReachNotFound, Error: "no proved registration"})
						return
					}
					topics := []string{}
					if held {
						topics = append(topics, topic)
					}
					WriteJSON(w, http.StatusOK, listenerwire.SessionReach{
						SessionID: sessionID, Projects: []string{"TEST"}, Roles: []string{}, Revision: scope,
						Topics: topics, InterestRevision: revision,
					})
				case r.Method == http.MethodPost && r.URL.Path == listenerwire.GuardedUnsubscribeRoute:
					var request listenerwire.GuardedUnsubscribeRequest
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.OperationID <= 0 ||
						request.SessionID != sessionID || request.ScopeRevision != scope || !slices.Equal(request.Topics, []string{topic}) {
						t.Errorf("invalid guarded request %+v (%v)", request, err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					requests = append(requests, request)
					if failBeforeCAS {
						WriteJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Error: "injected failure before the interest write"})
						return
					}
					receipt := listenerwire.GuardedUnsubscribeResponse{OperationID: request.OperationID, ScopeRevision: scope}
					if held && request.InterestRevision == revision {
						held = false
						revision++
						applied++
						receipt.Applied = true
					}
					WriteJSON(w, http.StatusOK, receipt)
				default:
					http.NotFound(w, r)
				}
			}))
			defer listener.Close()
			handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL})
			issue := createInteractionIssue(t, handler, "TEST", "A public issue with a pending removal", "A spec")
			mu.Lock()
			topic = "notifications.dispatch.issue." + issue.Key + ".>"
			mu.Unlock()
			remove := func(id string) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+issue.Key+"/subscribers/"+id, nil, "alice")
			}
			snapshot := func() ([]listenerwire.GuardedUnsubscribeRequest, uint64, bool, int) {
				mu.Lock()
				defer mu.Unlock()
				return slices.Clone(requests), revision, held, applied
			}
			events := func() (pending, completed int, lastPending, completedRequest int64) {
				t.Helper()
				err := database.Pool.QueryRow(t.Context(), `
					select count(*) filter (where type = 'subscription.remove_requested'),
					       count(*) filter (where type = 'subscription.removed'),
					       coalesce(max(id) filter (where type = 'subscription.remove_requested'), 0),
					       coalesce(max((payload->>'request_event_id')::bigint) filter (where type = 'subscription.removed'), 0)
					from events where issue_key = $1 and payload->>'session_id' = $2`, issue.Key, sessionID).
					Scan(&pending, &completed, &lastPending, &completedRequest)
				if err != nil {
					t.Fatal(err)
				}
				return pending, completed, lastPending, completedRequest
			}
			absent := remove("ses_no_such_subscriber")
			if code, _ := refusalOf(t, absent); absent.Code != http.StatusNotFound || code != apicode.SubscriberNotFound.Name() {
				t.Fatalf("unknown session DELETE = %d %s", absent.Code, absent.Body.String())
			}
			first := remove(sessionID)
			if code, _ := refusalOf(t, first); first.Code != http.StatusBadGateway || code != apicode.EnvoyUnsubscribeFailed.Name() {
				t.Fatalf("pre-write failure = %d %s, want a listener failure", first.Code, first.Body.String())
			}
			pending, completed, operation, _ := events()
			if pending != 1 || completed != 0 || operation <= 0 {
				t.Fatalf("pre-write failure left %d pending events, %d completions and last pending ID %d", pending, completed, operation)
			}
			if calls, gotRevision, subscribed, mutations := snapshot(); len(calls) != 1 || calls[0].OperationID != operation ||
				calls[0].InterestRevision != original || gotRevision != original || !subscribed || mutations != 0 {
				t.Fatalf("first call = %+v, stored revision %d, subscribed %t, mutations %d", calls, gotRevision, subscribed, mutations)
			}

			mu.Lock()
			if tc.revise {
				revision++
			}
			beforeRetry := revision
			failBeforeCAS = false
			mu.Unlock()
			retry := remove(sessionID)
			calls, gotRevision, subscribed, mutations := snapshot()
			if len(calls) != 2 || calls[1].OperationID != operation || calls[1].InterestRevision != original {
				t.Errorf("retry calls = %+v, want original pending operation %d and interest revision %d", calls, operation, original)
			}
			pending, completed, lastPending, completedRequest := events()
			if !tc.revise {
				if retry.Code != http.StatusNoContent || subscribed || mutations != 1 || pending != 1 || completed != 1 || completedRequest != operation {
					t.Fatalf("unchanged retry = %d %s, subscribed %t, mutations %d, pending %d, completions %d for %d",
						retry.Code, retry.Body.String(), subscribed, mutations, pending, completed, completedRequest)
				}
				return
			}
			if retry.Code != absent.Code || retry.Body.String() != absent.Body.String() || !subscribed || mutations != 0 ||
				gotRevision != beforeRetry || pending != 1 || completed != 0 || lastPending != operation {
				t.Fatalf("stale retry = %d %s, want %d %s with subscription intact and no completion; revision %d, subscribed %t, mutations %d, pending %d, completions %d",
					retry.Code, retry.Body.String(), absent.Code, absent.Body.String(), gotRevision, subscribed, mutations, pending, completed)
			}

			fresh := remove(sessionID)
			calls, _, subscribed, mutations = snapshot()
			pending, completed, lastPending, completedRequest = events()
			if fresh.Code != http.StatusNoContent || len(calls) != 3 || lastPending == operation || calls[2].OperationID != lastPending ||
				calls[2].InterestRevision != beforeRetry || subscribed || mutations != 1 || pending != 2 || completed != 1 || completedRequest != lastPending {
				t.Fatalf("fresh DELETE = %d %s, calls %+v, subscribed %t, mutations %d, pending %d, completions %d for %d",
					fresh.Code, fresh.Body.String(), calls, subscribed, mutations, pending, completed, completedRequest)
			}
		})
	}
}
