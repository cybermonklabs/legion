package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestSubscriptionRemovalRetryRechecksTheOriginalWriter(t *testing.T) {
	for _, row := range []struct {
		name   string
		revoke bool
		keyed  bool
	}{
		{name: "authorized"},
		{name: "original_writer_revoked", revoke: true},
		{name: "same_key_confirms_applied_operation", keyed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newFollowerReachFixture(t, false)
			const issue = "TEST-1"
			const topic = "notifications.dispatch.issue.TEST-1.>"
			listenerURL, listener := newRemovalRetryListener(t, topic)
			handler, _, deps := newTestServer(t, testServerOptions{store: f.database, envoyURL: listenerURL})
			setPrivateAccess := func(allowed bool) {
				t.Helper()
				ctx := t.Context()
				tx, err := f.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				by := model.Actor{Kind: "user", ID: followerOwner}
				if allowed {
					_, _, err = access.AddPrincipal(ctx, tx, deps.Events, privateTestProject, access.PrincipalPerson, followerReader, by)
				} else {
					_, _, err = access.RemovePrincipal(ctx, tx, deps.Events, privateTestProject, access.PrincipalPerson, followerReader, by)
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			readIssue := func(actor, key string, want int) {
				t.Helper()
				r := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, actor)
				if r.Code != want {
					t.Fatalf("%s reads %s: %d %s, want %d", actor, key, r.Code, r.Body.String(), want)
				}
			}
			remove := func(actor, id string) *httptest.ResponseRecorder {
				t.Helper()
				path := "/issues/" + issue + "/subscribers/" + id
				if !row.keyed {
					return dispatchRequest(t, handler, http.MethodDelete, "/api/v1"+path, nil, actor)
				}
				request := newDispatchRequest(t, http.MethodDelete, "/api/v2"+path, nil, actor)
				request.Header.Set(contracts.IdempotencyKeyHeader, "remove-"+id)
				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, request)
				return answer
			}
			setPrivateAccess(true)
			readIssue(followerReader, privateTestProject+"-1", http.StatusOK)
			seedExec(t, f.database, "reject only the subscription completion insert", `
				create function reach_retry_reject_completion() returns trigger language plpgsql as $$
				begin
					if new.type = 'subscription.removed' then
						raise exception 'injected pending removal completion failure';
					end if;
					return new;
				end;
				$$`)
			seedExec(t, f.database, "install the completion fault", `
				create trigger reach_retry_reject_completion before insert on events
				for each row execute function reach_retry_reject_completion()`)

			faulted := remove(followerReader, privateFollower)
			if faulted.Code != http.StatusInternalServerError {
				t.Fatalf("first DELETE returned %d %s, want failed completion after the listener applied the removal", faulted.Code, faulted.Body.String())
			}
			if held, calls := listener.snapshot(); held || calls != 1 {
				t.Fatalf("after the injected failure the interest is present=%t and removal calls=%d, want absent and one", held, calls)
			}
			var requestID int64
			if err := f.database.Pool.QueryRow(t.Context(), `
				select id from events where issue_key = $1 and type = 'subscription.remove_requested'
				  and payload->>'session_id' = $2 and payload->>'pending' = 'true'
				  and actor->>'id' = $3 and payload->'topics' = jsonb_build_array($4::text)`,
				issue, privateFollower, followerReader, topic).Scan(&requestID); err != nil {
				t.Fatalf("first DELETE must leave its original pending request: %v", err)
			}
			completionCounts := func() (int, int) {
				t.Helper()
				var all, notifying int
				err := f.database.Pool.QueryRow(t.Context(), `
					select count(*), count(*) filter (where notify) from events
					where issue_key = $1 and type = 'subscription.removed' and payload->>'session_id' = $2`,
					issue, privateFollower).Scan(&all, &notifying)
				if err != nil {
					t.Fatal(err)
				}
				return all, notifying
			}
			if all, notifying := completionCounts(); all != 0 || notifying != 0 {
				t.Fatalf("after the injected failure found %d completions and %d eligible for notification", all, notifying)
			}
			seedExec(t, f.database, "restore completion writes", `drop trigger reach_retry_reject_completion on events`)

			retryActor := followerReader
			wantStatus, wantCompletion := http.StatusNoContent, 1
			if row.revoke {
				setPrivateAccess(false)
				readIssue(followerReader, privateTestProject+"-1", http.StatusNotFound)
				readIssue(followerReader, issue, http.StatusOK)
				// Another caller still reaches the target. Its authority cannot stand in for the original writer's.
				retryActor = followerOwner
				readIssue(retryActor, privateTestProject+"-1", http.StatusOK)
				wantStatus, wantCompletion = http.StatusNotFound, 0
			}
			absent := remove(retryActor, unregisteredFollower)
			if code, _ := refusalOf(t, absent); absent.Code != http.StatusNotFound || code != apicode.SubscriberNotFound.Name() {
				t.Fatalf("absent DELETE = %d %s, want 404 SUBSCRIBER_NOT_FOUND", absent.Code, absent.Body.String())
			}
			published, unsubscribe := deps.Events.Subscribe()
			defer unsubscribe()
			retry := remove(retryActor, privateFollower)
			if retry.Code != wantStatus || (row.revoke && retry.Body.String() != absent.Body.String()) {
				t.Errorf("retry returned %d %s, want status %d and ordinary no-match body on refusal", retry.Code, retry.Body.String(), wantStatus)
			}
			if row.keyed {
				if held, calls := listener.snapshot(); held || calls != 2 {
					t.Fatalf("same-key retry left interest present=%t and %d removal calls, want one confirmation after the first application", held, calls)
				}
				again := remove(retryActor, privateFollower)
				if again.Code != http.StatusNoContent || again.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
					t.Fatalf("completed same key = %d %s with header %q", again.Code, again.Body.String(), again.Header().Get(contracts.IdempotencyReplayedHeader))
				}
				if held, calls := listener.snapshot(); held || calls != 2 {
					t.Fatalf("completed key left interest present=%t and %d removal calls, want no additional call", held, calls)
				}
				var pendingCount int
				if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from events
					where issue_key = $1 and type = 'subscription.remove_requested' and payload->>'session_id' = $2`,
					issue, privateFollower).Scan(&pendingCount); err != nil || pendingCount != 1 {
					t.Fatalf("same-key removal has %d pending events (%v), want only event %d", pendingCount, err, requestID)
				}
			}
			if held, calls := listener.snapshot(); held || (row.revoke && calls != 1) {
				t.Errorf("retry left interest present=%t and %d removal calls, want absent and no further listener call after revocation", held, calls)
			}
			if all, notifying := completionCounts(); all != wantCompletion || notifying != wantCompletion {
				t.Errorf("retry left %d completions and %d eligible for notification, want %d of each", all, notifying, wantCompletion)
			}
			var completionCopies int
			// The handler publishes inline before sending its response.
			for range len(published) {
				event := <-published
				if event.Type != "subscription.removed" || event.IssueKey == nil || *event.IssueKey != issue {
					continue
				}
				completionCopies++
				raw, err := json.Marshal(event.Payload)
				if err != nil {
					t.Fatalf("encode published completion payload: %v", err)
				}
				var payload subscriptionRemovedPayload
				if err := json.Unmarshal(raw, &payload); err != nil || payload.SessionID != privateFollower ||
					payload.RequestEventID != requestID || payload.Pending || !slices.Equal(payload.Topics, []string{topic}) {
					t.Errorf("published completion payload = %s (%v), want completion of request %d for %s", raw, err, requestID, topic)
				}
			}
			if completionCopies != wantCompletion {
				t.Errorf("retry published %d completion events to the Dispatch event stream, want %d", completionCopies, wantCompletion)
			}
		})
	}
}

type removalRetryListener struct {
	mu              sync.Mutex
	held            bool
	calls           int
	applied         int64
	appliedRevision uint64
}

func (l *removalRetryListener) snapshot() (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.held, l.calls
}

func newRemovalRetryListener(t *testing.T, topic string) (string, *removalRetryListener) {
	t.Helper()
	const scopeRevision = "private-scope-revision"
	listener := &removalRetryListener{held: true}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		listener.mu.Lock()
		defer listener.mu.Unlock()
		topics, interestRevision := []string{}, uint64(2)
		if listener.held {
			topics, interestRevision = []string{topic}, 1
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Query().Get("view") == "dispatch_reach":
			if r.URL.Path != "/v1/registry/"+privateFollower {
				WriteJSON(w, http.StatusNotFound, map[string]string{"code": "dispatch_reach_not_found", "error": "no proved registration"})
				return
			}
			WriteJSON(w, http.StatusOK, map[string]any{"session_id": privateFollower, "projects": []string{privateTestProject},
				"roles": []string{privateFollowerRole}, "revision": scopeRevision, "topics": topics, "interest_revision": interestRevision})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/legion/agents/sessions/"+privateFollower:
			WriteJSON(w, http.StatusNotFound, map[string]string{"error": "unknown legion agent " + privateFollower})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/interests/"+privateFollower && listener.held:
			WriteJSON(w, http.StatusOK, map[string]any{"session_id": privateFollower, "topics": topics})
		case r.Method == http.MethodPost && (r.URL.Path == "/v1/interests/unsubscribe" || r.URL.Path == "/v1/dispatch/subscribers/unsubscribe"):
			listener.calls++
			var input struct {
				OperationID      int64    `json:"operation_id"`
				SessionID        string   `json:"session_id"`
				Topics           []string `json:"topics"`
				ScopeRevision    string   `json:"scope_revision"`
				InterestRevision uint64   `json:"interest_revision"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.SessionID != privateFollower || !slices.Equal(input.Topics, []string{topic}) {
				t.Errorf("listener got invalid unsubscribe %+v (%v)", input, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if r.URL.Path == "/v1/dispatch/subscribers/unsubscribe" {
				authorizedRevision := interestRevision
				if listener.applied != 0 {
					authorizedRevision = listener.appliedRevision
				}
				if input.OperationID <= 0 || input.ScopeRevision != scopeRevision || input.InterestRevision != authorizedRevision ||
					(listener.applied != 0 && input.OperationID != listener.applied) {
					t.Errorf("listener got invalid guarded retry or revisions %+v (previous operation %d)", input, listener.applied)
					w.WriteHeader(http.StatusConflict)
					return
				}
				listener.applied = input.OperationID
				listener.appliedRevision = input.InterestRevision
				WriteJSON(w, http.StatusOK, map[string]any{"applied": true, "operation_id": input.OperationID, "scope_revision": scopeRevision})
			} else {
				WriteJSON(w, http.StatusOK, map[string][]string{"removed": {topic}})
			}
			listener.held = false
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, srv.Close)
	return srv.URL, listener
}
