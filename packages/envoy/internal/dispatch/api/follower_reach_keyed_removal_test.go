package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	keyedRemovalSession          = "ses_keyed_removal_retry"
	keyedRemovalScope            = "keyed-removal-registration"
	keyedRemovalProject          = "KEYREACH"
	keyedRemovalInterestRevision = uint64(41)
)

type keyedRemovalListener struct {
	mu       sync.Mutex
	topic    string
	requests []listenerwire.GuardedUnsubscribeRequest
	applied  *listenerwire.GuardedUnsubscribeRequest
}

func (l *keyedRemovalListener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/legion/agents/sessions/"):
		id := strings.TrimPrefix(r.URL.Path, "/v1/legion/agents/sessions/")
		WriteJSON(w, http.StatusNotFound, listenerwire.APIError{Error: "unknown legion agent " + id})
	case r.Method == http.MethodGet && r.URL.Query().Get("view") == listenerwire.SessionReachView:
		if r.URL.Path != "/v1/registry/"+keyedRemovalSession {
			WriteJSON(w, http.StatusNotFound, listenerwire.APIError{Code: listenerwire.CodeDispatchReachNotFound, Error: "no proved registration"})
			return
		}
		topics, revision := []string{l.topic}, keyedRemovalInterestRevision
		if l.applied != nil {
			topics, revision = []string{}, keyedRemovalInterestRevision+1
		}
		WriteJSON(w, http.StatusOK, listenerwire.SessionReach{
			SessionID: keyedRemovalSession, Projects: []string{keyedRemovalProject}, Roles: []string{},
			Revision: keyedRemovalScope, Topics: topics, InterestRevision: revision,
		})
	case r.Method == http.MethodPost && r.URL.Path == listenerwire.GuardedUnsubscribeRoute:
		var request listenerwire.GuardedUnsubscribeRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid guarded request", http.StatusBadRequest)
			return
		}
		l.requests = append(l.requests, request)
		answer := listenerwire.GuardedUnsubscribeResponse{OperationID: request.OperationID, ScopeRevision: request.ScopeRevision}
		if request.OperationID > 0 && request.SessionID == keyedRemovalSession && request.ScopeRevision == keyedRemovalScope &&
			request.InterestRevision == keyedRemovalInterestRevision && slices.Equal(request.Topics, []string{l.topic}) {
			if l.applied == nil {
				l.applied = &request
			}
			answer.Applied = request.OperationID == l.applied.OperationID && request.InterestRevision == l.applied.InterestRevision
		}
		WriteJSON(w, http.StatusOK, answer)
	default:
		http.NotFound(w, r)
	}
}

func (l *keyedRemovalListener) snapshot() (requests []listenerwire.GuardedUnsubscribeRequest, applied int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.applied != nil {
		applied = l.applied.OperationID
	}
	return slices.Clone(l.requests), applied
}

func TestKeyedSubscriberRemovalResumesAppliedOperation(t *testing.T) {
	for _, row := range []struct {
		name   string
		revoke bool
	}{
		{name: "original_author_still_allowed"},
		{name: "broader_credential_cannot_replace_original_author", revoke: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const key = "pending-subscriber-removal"
			listener := &keyedRemovalListener{}
			wire := httptest.NewServer(listener)
			t.Cleanup(wire.Close)
			handler, database, deps := newTestServer(t, testServerOptions{envoyURL: wire.URL})
			issue := createInteractionIssue(t, handler, "TEST", "Issue with a keyed removal", "# Issue")
			target := createInteractionIssue(t, handler, keyedRemovalProject, "Proved target project", "# Target")
			listener.mu.Lock()
			listener.topic = "notifications.dispatch.issue." + issue.Key + ".>"
			listener.mu.Unlock()

			by := model.Actor{Kind: "user", ID: "alice"}
			accessWrite(t, database, "make Alice the target project's owner", func(tx pgx.Tx) error {
				_, _, err := access.SetOwner(t.Context(), tx, deps.Events, keyedRemovalProject, "alice", by)
				return err
			})
			token := personalTokenHolding(t, database, model.ScopePerson)
			remove := func(sessionID, requestKey string, browser bool) *httptest.ResponseRecorder {
				t.Helper()
				login := ""
				if browser {
					login = "alice"
				}
				path := "/api/v2/issues/" + issue.Key + "/subscribers/" + sessionID
				request := newDispatchRequest(t, http.MethodDelete, path, nil, login)
				request.Header.Set(contracts.IdempotencyKeyHeader, requestKey)
				if !browser {
					request.Header.Set("Authorization", "Bearer "+token)
				}
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				return response
			}
			readTarget := func(browser bool, want int) {
				t.Helper()
				login := ""
				if browser {
					login = "alice"
				}
				request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+target.Key, nil, login)
				if !browser {
					request.Header.Set("Authorization", "Bearer "+token)
				}
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				if response.Code != want {
					t.Fatalf("target-project read as browser=%t = %d %s, want %d", browser, response.Code, response.Body.String(), want)
				}
			}
			events := func() (pendingCount, completionCount int, pendingID, completedRequestID int64) {
				t.Helper()
				err := database.Pool.QueryRow(t.Context(), `
					select count(*) filter (where type = 'subscription.remove_requested'),
					       count(*) filter (where type = 'subscription.removed'),
					       coalesce(max(id) filter (where type = 'subscription.remove_requested'), 0),
					       coalesce(max((payload->>'request_event_id')::bigint) filter (where type = 'subscription.removed'), 0)
					from events where issue_key = $1 and payload->>'session_id' = $2`, issue.Key, keyedRemovalSession).
					Scan(&pendingCount, &completionCount, &pendingID, &completedRequestID)
				if err != nil {
					t.Fatal(err)
				}
				return pendingCount, completionCount, pendingID, completedRequestID
			}

			readTarget(false, http.StatusOK)
			seedExec(t, database, "inject completion failure after the listener commits", `
				create function keyed_removal_reject_completion() returns trigger language plpgsql as $$
				begin
					if new.type = 'subscription.removed' then
						raise exception 'injected keyed subscription completion failure';
					end if;
					return new;
				end;
				$$`)
			seedExec(t, database, "install the completion failure", `
				create trigger keyed_removal_reject_completion before insert on events
				for each row execute function keyed_removal_reject_completion()`)
			first := remove(keyedRemovalSession, key, false)
			if first.Code != http.StatusInternalServerError {
				t.Fatalf("initial DELETE = %d %s, want failed SQL completion after listener applied the operation", first.Code, first.Body.String())
			}
			requests, applied := listener.snapshot()
			pendingCount, completionCount, pendingID, _ := events()
			if len(requests) != 1 || applied <= 0 || applied != pendingID || pendingCount != 1 || completionCount != 0 {
				t.Fatalf("initial DELETE calls = %+v, applied %d, pending %d for event %d, completions %d", requests, applied, pendingCount, pendingID, completionCount)
			}
			var committed, unanswered, released bool
			if err := database.Pool.QueryRow(t.Context(), `select committed_at is not null, status is null, leased_at is null
				from request_keys where login = 'alice' and idempotency_key = $1`, key).Scan(&committed, &unanswered, &released); err != nil || !committed || !unanswered || !released {
				t.Fatalf("original key committed=%t, unanswered=%t, released=%t (%v), want all true", committed, unanswered, released, err)
			}
			seedExec(t, database, "restore completion inserts", `drop trigger keyed_removal_reject_completion on events`)

			if row.revoke {
				accessWrite(t, database, "withdraw the original token's public project reach", func(tx pgx.Tx) error {
					_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, keyedRemovalProject, model.ProjectPrivate, by)
					return err
				})
				readTarget(false, http.StatusNotFound)
				readTarget(true, http.StatusOK)
			}
			absent := remove("ses_unknown_keyed_removal", "absent-subscriber", row.revoke)
			if code, _ := refusalOf(t, absent); absent.Code != http.StatusNotFound || code != apicode.SubscriberNotFound.Name() {
				t.Fatalf("unknown target = %d %s, want ordinary subscriber 404", absent.Code, absent.Body.String())
			}

			retry := remove(keyedRemovalSession, key, row.revoke)
			requests, applied = listener.snapshot()
			pendingCount, completionCount, currentPendingID, completedRequestID := events()
			if row.revoke {
				if retry.Code != absent.Code || retry.Body.String() != absent.Body.String() || len(requests) != 1 ||
					applied != pendingID || pendingCount != 1 || currentPendingID != pendingID || completionCount != 0 {
					t.Fatalf("revoked original key = %d %s, calls %+v, applied %d, pending %d, completions %d. Want ordinary 404 and no new work",
						retry.Code, retry.Body.String(), requests, applied, pendingCount, completionCount)
				}
				return
			}
			if retry.Code != http.StatusNoContent || len(requests) != 2 || requests[1].OperationID != pendingID ||
				requests[1].InterestRevision != keyedRemovalInterestRevision || applied != pendingID || pendingCount != 1 ||
				currentPendingID != pendingID || completionCount != 1 || completedRequestID != pendingID {
				t.Fatalf("allowed original key = %d %s, calls %+v, applied %d, pending %d, completions %d for %d. Want one completion of the original operation",
					retry.Code, retry.Body.String(), requests, applied, pendingCount, completionCount, completedRequestID)
			}
		})
	}
}
