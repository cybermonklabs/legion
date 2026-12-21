package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type forceStartAPIRig struct {
	*controllerAPIRig
	clock *clocktest.Fake
	issue string
}

func newForceStartAPIRig(t *testing.T, configured bool, options testServerOptions) *forceStartAPIRig {
	t.Helper()
	fake := clocktest.New(fakeClockEpoch)
	options.clock = fake
	base := newControllerAPIRig(t, options)
	if _, err := base.database.SeedForceStartOwner(t.Context(), forceStartOwner); err != nil {
		t.Fatal(err)
	}
	created := dispatchRequest(t, base.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": brokerTestProject, "title": "Force start transport", "labels": []string{"legion", "raw-label"},
	}, "alice")
	requireTaken(t, "create Force start issue", created, http.StatusCreated)
	issue := decodeBody[model.Issue](t, created).Key
	if configured {
		if _, err := legion.PutSettings(t.Context(), base.database.Pool, brokerTestProject, "https://daemon.example", model.Actor{Kind: "user", ID: "alice"}); err != nil {
			t.Fatal(err)
		}
	}
	testcleanup.Add(t, func() { fake.Advance(contracts.ForceStartRequestWindow) })
	return &forceStartAPIRig{controllerAPIRig: base, clock: fake, issue: issue}
}

func forceStartPath(issue string) string { return "/api/v2/issues/" + issue + "/force-start-requests" }
func forceStartRequestPath(issue, id string) string {
	return "/api/v2/issues/" + issue + "/force-start-requests/" + id
}

func (rig *forceStartAPIRig) request(t *testing.T, key string, body any) *http.Request {
	t.Helper()
	r := newDispatchRequest(t, http.MethodPost, forceStartPath(rig.issue), body, forceStartOwner)
	if key != "" {
		r.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return r
}

func startForceStartRequest(rig *forceStartAPIRig, r *http.Request) <-chan *httptest.ResponseRecorder {
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() { answers <- rig.serve(r) }()
	return answers
}

func (rig *forceStartAPIRig) pending(t *testing.T) model.ForceStartRequestState {
	t.Helper()
	id := testwait.Until(t, "the authorized Force start request to commit", func() (string, bool) {
		var id string
		err := rig.database.Pool.QueryRow(t.Context(), `select request_id::text from force_start_requests where issue_key = $1 order by created_at limit 1`, rig.issue).Scan(&id)
		return id, err == nil
	})
	return rig.read(t, rig.handler, rig.issue, id)
}

func (rig *forceStartAPIRig) read(t *testing.T, handler http.Handler, issue, id string) model.ForceStartRequestState {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, forceStartRequestPath(issue, id), nil, "alice")
	requireTaken(t, "recover Force start request", response, http.StatusOK)
	return decodeBody[model.ForceStartRequestState](t, response)
}

// pendingAndDisconnect goes through the real POST, then cancels only its client's
// wait. Its committed authorization survives for the daemon and the recovery GET.
func (rig *forceStartAPIRig) pendingAndDisconnect(t *testing.T) model.ForceStartRequestState {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	answers := startForceStartRequest(rig, rig.request(t, "", nil).WithContext(ctx))
	state := rig.pending(t)
	cancel()
	answer := awaitResponse(t, answers)
	if strings.Contains(answer.Body.String(), `"state":"started"`) || strings.Contains(answer.Body.String(), `"state":"refused"`) {
		t.Fatalf("disconnect invented a terminal outcome: %s", answer.Body.String())
	}
	return state
}

func forceStartCounts(t *testing.T, rig *forceStartAPIRig) [3]int {
	t.Helper()
	var counts [3]int
	if err := rig.database.Pool.QueryRow(t.Context(), `select
		(select count(*) from force_start_requests),
		(select count(*) from force_start_decisions),
		(select count(*) from events where type in ('issue.force_start_requested', 'issue.force_start_decided'))
	`).Scan(&counts[0], &counts[1], &counts[2]); err != nil {
		t.Fatal(err)
	}
	return counts
}

// publishUnderKey sends body as token's decision PUT to path under the Idempotency-Key key, with
// a fresh proof of the rig's caller.
func (rig *forceStartAPIRig) publishUnderKey(t *testing.T, token, path, key string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	request := rig.caller.presenting(t, http.MethodPut, path, token, body)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	return rig.serve(request)
}

// keyRows is how many request_keys rows hold key, under any login.
func (rig *forceStartAPIRig) keyRows(t *testing.T, key string) int {
	t.Helper()
	var rows int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestForceStartTransportRequiresExplicitScopeAndConfiguredDaemon(t *testing.T) {
	t.Parallel()
	rig := newForceStartAPIRig(t, false, testServerOptions{})
	for _, row := range []struct {
		name    string
		request *http.Request
	}{
		{"non-holder browser", newDispatchRequest(t, http.MethodPost, forceStartPath(rig.issue), nil, "alice")},
		{"shared credential", newAgentForceStartRequest(t, rig, "agent-token")},
		{"p0 is not Force start", newAgentForceStartRequest(t, rig, personalTokenOwnedBy(t, rig.database, forceStartOwner, model.ScopeP0))},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireForceStartRefusal(t, rig.serve(row.request))
			if counts := forceStartCounts(t, rig); counts != [3]int{} {
				t.Fatalf("unauthorized call created request/decision/event: %v", counts)
			}
		})
	}
	reader := mintPersonalToken(t, rig.handler, forceStartOwner, "read only", []string{model.ScopeRead})
	requireRefused(t, rig.serve(newAgentForceStartRequest(t, rig, reader.Token)), http.StatusForbidden, apicode.ReadOnlyToken.Name())
	noDaemon := rig.serve(rig.request(t, "unconfigured", nil))
	requireRefused(t, noDaemon, http.StatusNotFound, apicode.LegionNotConfigured.Name())
	if strings.Contains(noDaemon.Body.String(), "request_id") || forceStartCounts(t, rig) != [3]int{} {
		t.Fatalf("no-daemon response created or named an operation: %s", noDaemon.Body.String())
	}
	unauthenticated := rig.serve(newDispatchRequest(t, http.MethodPost, forceStartPath(rig.issue), nil, ""))
	if unauthenticated.Code != http.StatusUnauthorized || forceStartCounts(t, rig) != [3]int{} {
		t.Fatalf("unauthenticated Force start: %d %s", unauthenticated.Code, unauthenticated.Body.String())
	}
}

func newAgentForceStartRequest(t *testing.T, rig *forceStartAPIRig, token string) *http.Request {
	t.Helper()
	r := newDispatchRequest(t, http.MethodPost, forceStartPath(rig.issue), nil, "")
	r.Header.Set("Authorization", "Bearer "+token)
	return r
}

func TestForceStartRecordsResolvedCredentialAttribution(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"cookie", "personal_token", "broker_token", "personal query session", "personal body session"} {
		t.Run(kind, func(t *testing.T) {
			rig := newForceStartAPIRig(t, true, testServerOptions{})
			request := rig.request(t, "", map[string]any{"owner": "forged@example.com", "scopes": []string{"approve"}})
			var token agentTokenResponse
			if strings.HasPrefix(kind, "personal") {
				token = mintPersonalToken(t, rig.handler, forceStartOwner, "force-only", []string{model.ScopeForceStart})
				request.Header.Set("Authorization", "Bearer "+token.Token)
			}
			if kind == "personal query session" {
				request.URL.RawQuery = "session=unproven-session"
			}
			if kind == "personal body session" {
				request = newDispatchRequest(t, http.MethodPost, forceStartPath(rig.issue), map[string]any{
					"actor": map[string]any{"kind": "session", "id": "unproven-session", "owner": "forged@example.com", "proven": true},
				}, "")
				request.Header.Set("Authorization", "Bearer "+token.Token)
			}
			if kind == "broker_token" {
				answer := consentedToken(rig.caller.jkt, model.ScopeForceStart)
				answer.Person = forceStartOwner
				rig.broker.Says("force-consent", answer)
				request = rig.caller.presenting(t, http.MethodPost, forceStartPath(rig.issue), "force-consent", nil)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			answers := startForceStartRequest(rig, request.WithContext(ctx))
			state := rig.pending(t)
			if state.Result != nil {
				t.Fatalf("an authorization became a terminal result: %+v", state)
			}
			authorized := state.Request
			if authorized.Actor.Kind != "user" || authorized.Actor.ID != forceStartOwner || !authorized.Actor.Proven ||
				!slices.Contains(authorized.Scopes, model.ScopeForceStart) || !slices.Equal(authorized.Labels, []string{"legion", "raw-label"}) ||
				authorized.Deadline.Sub(authorized.CreatedAt) != contracts.ForceStartRequestWindow {
				t.Fatalf("resolved authorization: %+v", authorized)
			}
			if kind == "cookie" {
				if authorized.Actor.Act != nil || authorized.CredentialKind != "cookie" {
					t.Fatalf("cookie fabricated a session or act: %+v", authorized)
				}
			} else {
				act := authorized.Actor.Act
				if act == nil || slices.Contains(act.Scopes, model.ScopeForceStart) {
					t.Fatalf("missing act or incompatible historical scopes: %+v", act)
				}
				if kind == "broker_token" {
					if act.Session != brokerTestSession || !act.SessionProven || authorized.CredentialKind != kind {
						t.Fatalf("broker session was not proven: %+v", authorized)
					}
				} else if act.TokenID != token.ID || act.TokenName != token.Name || act.SessionProven || authorized.CredentialKind != "personal_token" {
					t.Fatalf("personal token attribution: %+v", authorized)
				} else if strings.Contains(kind, "session") != (act.Session == "unproven-session") || (kind == "personal_token" && act.Session != "") {
					t.Fatalf("personal token session became proven or was lost: %+v", act)
				}
			}
			var seq int
			var payload json.RawMessage
			var eventActor json.RawMessage
			var notify bool
			if err := rig.database.Pool.QueryRow(t.Context(), `select seq, payload, actor, notify from events where issue_key = $1 and type = $2`, rig.issue, model.ForceStartRequested).Scan(&seq, &payload, &eventActor, &notify); err != nil {
				t.Fatal(err)
			}
			var carried model.ForceStartRequest
			if err := json.Unmarshal(payload, &carried); err != nil || seq != authorized.LastSeq || !reflect.DeepEqual(carried, authorized) || notify {
				t.Fatalf("event and row disagree (actual seq=%d): event=%s record=%+v notify=%v err=%v", seq, payload, authorized, notify, err)
			}
			if strings.Contains(string(payload), "dsp_") || strings.Contains(string(payload), "token_hash") || strings.Contains(string(payload), "forged@example.com") {
				t.Fatalf("authorization copied credential material or caller authority: %s", payload)
			}
			var attributed model.Actor
			if err := json.Unmarshal(eventActor, &attributed); err != nil || !reflect.DeepEqual(attributed, authorized.Actor) {
				t.Fatalf("event attribution differs: %s, %v", eventActor, err)
			}
			decision := map[string]any{"state": "refused", "generation": 3, "code": "DESIGN_GATE_CLOSED", "message": "design approval is required"}
			published := rig.send(t, "daemon-"+brokerTestProject, http.MethodPut, forceStartRequestPath(rig.issue, authorized.RequestID)+"/state", decision)
			requireTaken(t, "publish refused decision", published, http.StatusOK)
			answer := awaitResponse(t, answers)
			requireTaken(t, "created request has terminal prerequisite refusal", answer, http.StatusCreated)
			result := decodeBody[model.ForceStartResult](t, answer)
			if result.RequestID != authorized.RequestID || result.Issue != rig.issue || result.State != "refused" || result.Code != "DESIGN_GATE_CLOSED" || result.Message != "design approval is required" {
				t.Fatalf("refusal was not the daemon result: %+v", result)
			}
		})
	}
}

func TestForceStartWaitReadsCrossProcessDecisionAndSurvivesRelayEnd(t *testing.T) {
	t.Parallel()
	rig := newForceStartAPIRig(t, true, testServerOptions{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	answers := startForceStartRequest(rig, rig.request(t, "", nil).WithContext(ctx))
	state := rig.pending(t)
	testwait.Until(t, "the Force start wait's database relay subscription", func() (int, bool) {
		n := relaySubscribers(rig.served.eventRelay)
		return n, n == 1
	})
	endRelayGeneration(rig.served.eventRelay)
	testwait.Until(t, "the wait to resubscribe after its relay ended", func() (int, bool) {
		rig.served.eventRelay.mu.Lock()
		starts := rig.served.eventRelay.startsRead
		rig.served.eventRelay.mu.Unlock()
		return starts, starts >= 2 && relaySubscribers(rig.served.eventRelay) == 1
	})
	select {
	case got := <-answers:
		t.Fatalf("relay end fabricated an answer: %d %s", got.Code, got.Body.String())
	default:
	}
	// Another registered server has another in-process broker. Only the database
	// event notification can wake the original server's pending HTTP call.
	other := newBrokerTokenRigOn(t, testServerOptions{store: rig.database})
	caller := newBrokerCaller(t)
	other.broker.Says("own-daemon", liveDaemonToken(caller.jkt))
	publication := other.serve(caller.presenting(t, http.MethodPut,
		forceStartRequestPath(rig.issue, state.Request.RequestID)+"/state", "own-daemon",
		map[string]any{"state": "started", "generation": 7}))
	requireTaken(t, "other process publishes started", publication, http.StatusOK)
	answer := awaitResponse(t, answers)
	requireTaken(t, "cross-process wait returns the created request", answer, http.StatusCreated)
	result := decodeBody[model.ForceStartResult](t, answer)
	if result.State != "started" || result.RequestID != state.Request.RequestID || result.Generation == nil || *result.Generation != 7 {
		t.Fatalf("wait did not reread the correlated decision: %+v", result)
	}
	// A notification is not the authority: the GET recovers exactly the stored result.
	recovered := rig.read(t, other.handler, rig.issue, state.Request.RequestID)
	if !reflect.DeepEqual(recovered.Result, &result) {
		t.Fatalf("another process recovered %+v, want %+v", recovered.Result, result)
	}
}

func TestForceStartPendingReplayReadsTheSameRequestAndLateDecision(t *testing.T) {
	t.Parallel()
	rig := newForceStartAPIRig(t, true, testServerOptions{})
	answers := startForceStartRequest(rig, rig.request(t, "one-force-action", nil))
	state := rig.pending(t)
	rig.clock.AwaitArmedAt(t, "the persisted Force start deadline", state.Request.Deadline)
	rig.clock.Set(state.Request.Deadline)
	answer := awaitResponse(t, answers)
	requireTaken(t, "deadline returns the created pending request", answer, http.StatusCreated)
	created := decodeBody[model.ForceStartResponse](t, answer)
	if created.RequestID != state.Request.RequestID || created.Issue != rig.issue || created.State != "pending" ||
		strings.Contains(answer.Body.String(), `"outcome"`) || created.Code != "" || created.Generation != nil {
		t.Fatalf("timeout lost correlation or invented a terminal outcome: %s", answer.Body.String())
	}
	if counts := forceStartCounts(t, rig); counts != [3]int{1, 0, 1} {
		t.Fatalf("publisher acknowledgement or timeout created a decision: %v", counts)
	}
	pending := rig.read(t, rig.handler, rig.issue, created.RequestID)
	if pending.Result != nil {
		t.Fatalf("GET invented an expired refusal: %+v", pending)
	}
	var point forceStartRecoveryRequestID
	var raw, kept []byte
	var status int
	if err := rig.database.Pool.QueryRow(t.Context(), `select recovery, status, response from request_keys where idempotency_key = 'one-force-action'`).Scan(&raw, &status, &kept); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &point); err != nil || point.RequestID != created.RequestID ||
		status != http.StatusCreated || !strings.Contains(string(kept), `"state":"pending"`) {
		t.Fatalf("stored pending answer lost its transactional recovery point: point=%s status=%d answer=%s err=%v", raw, status, kept, err)
	}
	repeat := rig.serve(rig.request(t, "one-force-action", nil))
	requireTaken(t, "pending replay", repeat, http.StatusCreated)
	if !replayed(repeat) || decodeBody[model.ForceStartResponse](t, repeat).RequestID != created.RequestID ||
		forceStartCounts(t, rig) != [3]int{1, 0, 1} {
		t.Fatalf("pending replay made another operation: %s counts=%v", repeat.Body.String(), forceStartCounts(t, rig))
	}
	other := newBrokerTokenRigOn(t, testServerOptions{store: rig.database, clock: rig.clock})
	late := rig.send(t, "daemon-"+brokerTestProject, http.MethodPut,
		forceStartRequestPath(rig.issue, created.RequestID)+"/state", map[string]any{"state": "started", "generation": 2})
	requireTaken(t, "delayed committed decision after deadline", late, http.StatusOK)
	if _, err := rig.database.Pool.Exec(t.Context(), `update issues set labels = array['legion', 'later-generation'] where key = $1`, rig.issue); err != nil {
		t.Fatal(err)
	}
	recovered := rig.read(t, other.handler, rig.issue, created.RequestID)
	if recovered.Result == nil || recovered.Result.State != "started" ||
		recovered.Result.Generation == nil || *recovered.Result.Generation != 2 {
		t.Fatalf("later generation or deadline replaced committed started: %+v", recovered.Result)
	}
	response := other.serve(rig.request(t, "one-force-action", nil))
	requireTaken(t, "stored 201 pending replays the later terminal decision", response, http.StatusCreated)
	if !replayed(response) || !reflect.DeepEqual(decodeBody[model.ForceStartResult](t, response), *recovered.Result) {
		t.Fatalf("a stored pending answer froze the keyed replay: %s", response.Body.String())
	}
	// Model a process that committed the request and point, but lost its first
	// answer. The recovery callback must work without any kept success bytes.
	if _, err := rig.database.Pool.Exec(t.Context(), `update request_keys set status = null, headers = null, response = null, leased_at = null where idempotency_key = 'one-force-action'`); err != nil {
		t.Fatal(err)
	}
	lost := other.serve(rig.request(t, "one-force-action", nil))
	requireTaken(t, "restart recovery with no kept answer", lost, http.StatusCreated)
	if !replayed(lost) || !reflect.DeepEqual(decodeBody[model.ForceStartResult](t, lost), *recovered.Result) ||
		forceStartCounts(t, rig) != [3]int{1, 1, 2} {
		t.Fatalf("restart replay did not return the original request's durable result: %s counts=%v", lost.Body.String(), forceStartCounts(t, rig))
	}
}

func TestForceStartDecisionIsOwnProjectDaemonOnlyAndWriteOnce(t *testing.T) {
	t.Parallel()
	t.Run("private issue existence is not disclosed", func(t *testing.T) {
		rig := newForceStartAPIRig(t, true, testServerOptions{})
		state := rig.pendingAndDisconnect(t)
		tag, err := rig.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = $1`, brokerTestProject)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("make the issue's project private: %s, %v", tag, err)
		}
		decision := map[string]any{"state": "started", "generation": 4}
		const outsider = "outsider@example.com"
		for _, key := range []string{rig.issue, "NOPE-404"} {
			path := forceStartRequestPath(key, state.Request.RequestID) + "/state"
			resp := dispatchRequest(t, rig.handler, http.MethodPut, path, decision, outsider)
			requireRefused(t, resp, http.StatusNotFound, apicode.IssueNotFound.Name())
		}
		if counts := forceStartCounts(t, rig); counts != [3]int{1, 0, 1} {
			t.Fatalf("the outsider changed durable state: %v", counts)
		}
		path := forceStartRequestPath(rig.issue, state.Request.RequestID) + "/state"
		requireTaken(t, "own daemon of a private project", rig.send(t, "daemon-"+brokerTestProject, http.MethodPut, path, decision), http.StatusOK)
	})
	t.Run("own-project daemon only", func(t *testing.T) {
		rig := newForceStartAPIRig(t, true, testServerOptions{})
		state := rig.pendingAndDisconnect(t)
		path := forceStartRequestPath(rig.issue, state.Request.RequestID) + "/state"
		decision := map[string]any{"state": "started", "generation": 4}
		rig.saySession("operator", brokerTestProject, "operator-session")
		rig.saySession("phase-worker", brokerTestProject, "phase-worker-session")
		for _, token := range []string{"daemon-" + otherControllerProject, "operator", "phase-worker"} {
			answer := rig.send(t, token, http.MethodPut, path, decision)
			requireRefused(t, answer, http.StatusForbidden, apicode.RoleHolderForbidden.Name())
		}
		asserted := map[string]any{"state": "started", "actor": map[string]any{
			"kind": "session", "id": "legion-daemon:" + brokerTestProject, "proven": true, "owner": forceStartOwner,
		}}
		shared := agentRequest(t, rig.handler, http.MethodPut, path, asserted, "agent-token")
		requireRefused(t, shared, http.StatusForbidden, apicode.RoleHolderForbidden.Name())
		personal := personalTokenOwnedBy(t, rig.database, forceStartOwner, model.ScopePerson, model.ScopeApprove)
		requireRefused(t, agentRequest(t, rig.handler, http.MethodPut, path, asserted, personal), http.StatusForbidden, apicode.RoleHolderForbidden.Name())
		if counts := forceStartCounts(t, rig); counts != [3]int{1, 0, 1} {
			t.Fatalf("forged decision changed durable state: %v", counts)
		}
		missing := forceStartRequestPath(rig.issue, uuid.NewString()) + "/state"
		requireRefused(t, rig.send(t, "daemon-"+brokerTestProject, http.MethodPut, missing, decision), http.StatusNotFound, apicode.ForceStartRequestNotFound.Name())
		created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": brokerTestProject, "title": "Another issue"}, "alice")
		requireTaken(t, "another issue", created, http.StatusCreated)
		foreignIssue := decodeBody[model.Issue](t, created).Key
		requireRefused(t, rig.send(t, "daemon-"+brokerTestProject, http.MethodPut, forceStartRequestPath(foreignIssue, state.Request.RequestID)+"/state", decision), http.StatusNotFound, apicode.ForceStartRequestNotFound.Name())
		firstRequest := rig.caller.presenting(t, http.MethodPut, path, "daemon-"+brokerTestProject, decision)
		firstRequest.Header.Set(contracts.IdempotencyKeyHeader, "daemon-decision")
		first := rig.serve(firstRequest)
		requireTaken(t, "own-project daemon decision", first, http.StatusOK)
		decisionAndEvents := func(reply *httptest.ResponseRecorder) (map[string]json.RawMessage, []int64) {
			t.Helper()
			body := decodeBody[map[string]json.RawMessage](t, reply)
			var receipt *model.WriteRecipients
			if err := json.Unmarshal(body["write_recipients"], &receipt); err != nil || receipt == nil {
				t.Fatalf("decision carried no write receipt: %s", reply.Body)
			}
			delete(body, "write_recipients")
			return body, receipt.EventIDs
		}
		want, events := decisionAndEvents(first)
		if len(events) != 1 {
			t.Fatalf("first decision reports %d events, want one: %v", len(events), events)
		}
		for range 2 {
			again := rig.send(t, "daemon-"+brokerTestProject, http.MethodPut, path, decision)
			requireTaken(t, "same decision unchanged", again, http.StatusOK)
			got, appended := decisionAndEvents(again)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("same decision changed: %s vs %s", again.Body, first.Body)
			}
			if len(appended) != 0 {
				t.Fatalf("repeated publication reported new events: %v", appended)
			}
		}
		keyed := rig.caller.presenting(t, http.MethodPut, path, "daemon-"+brokerTestProject, decision)
		keyed.Header.Set(contracts.IdempotencyKeyHeader, "daemon-decision")
		keyedReply := rig.serve(keyed)
		requireTaken(t, "keyed decision replay", keyedReply, http.StatusOK)
		got, replayEvents := decisionAndEvents(keyedReply)
		if !replayed(keyedReply) || !reflect.DeepEqual(got, want) {
			t.Fatalf("keyed decision replay: %d %s", keyedReply.Code, keyedReply.Body.String())
		}
		if !slices.Equal(replayEvents, events) {
			t.Fatalf("keyed replay lost the original event: got %v, want %v", replayEvents, events)
		}
		conflict := map[string]any{"state": "refused", "generation": 4, "code": "PAUSED", "message": "project pause prevents the run"}
		requireRefused(t, rig.send(t, "daemon-"+brokerTestProject, http.MethodPut, path, conflict), http.StatusConflict, apicode.ForceStartDecisionConflict.Name())
		if counts := forceStartCounts(t, rig); counts != [3]int{1, 1, 2} {
			t.Fatalf("same/conflicting publication appended another decision: %v", counts)
		}
		stored := rig.read(t, rig.handler, rig.issue, state.Request.RequestID)
		if stored.Result == nil || stored.Result.State != "started" {
			t.Fatalf("conflicting refusal replaced started: %+v", stored)
		}
	})
}

// TestForceStartDecisionRefusesTheOwnersOtherSessionBeforeItsKey holds a keyed decision PUT to the
// issue's project's own daemon before the keyed layer reads its key (gateForceStartPublisher). The
// daemon publishes under legion-force-start:<request id> (packages/daemon/internal/dispatch/
// force_start.go), and a key is its caller's owner's, not its session's (requestKeyLogin): the
// phase worker below is a session of the daemon's own person. Its PUT under that key, with a
// decision of its own, is refused and leaves no request_keys row, so the daemon's own PUT under
// the key then publishes. The daemon's repeat of that PUT, as after an answer it lost, passes the
// same check to the keyed layer's replay and writes no second decision.
func TestForceStartDecisionRefusesTheOwnersOtherSessionBeforeItsKey(t *testing.T) {
	t.Parallel()
	rig := newForceStartAPIRig(t, true, testServerOptions{})
	state := rig.pendingAndDisconnect(t)
	path := forceStartRequestPath(rig.issue, state.Request.RequestID) + "/state"
	key := "legion-force-start:" + state.Request.RequestID

	rig.saySession("phase-worker", brokerTestProject, "phase-worker-session")
	forged := rig.publishUnderKey(t, "phase-worker", path, key, map[string]any{"state": "refused", "code": "PAUSED", "message": "project pause prevents the run"})
	requireRefused(t, forged, http.StatusForbidden, apicode.RoleHolderForbidden.Name())
	if rows := rig.keyRows(t, key); rows != 0 {
		t.Fatalf("the refused session left %d request_keys rows under the daemon's key %s, want none", rows, key)
	}

	decision := map[string]any{"state": "started", "generation": 5}
	first := rig.publishUnderKey(t, "daemon-"+brokerTestProject, path, key, decision)
	requireTaken(t, "the daemon's own decision under its key", first, http.StatusOK)
	if replayed(first) {
		t.Fatalf("the daemon's first decision was answered from its key: %s", first.Body.String())
	}
	stored := rig.read(t, rig.handler, rig.issue, state.Request.RequestID)
	if stored.Result == nil || stored.Result.State != "started" || stored.Result.Generation == nil || *stored.Result.Generation != 5 {
		t.Fatalf("the daemon's decision was not stored: %+v", stored.Result)
	}
	if counts := forceStartCounts(t, rig); counts != [3]int{1, 1, 2} {
		t.Fatalf("the daemon's decision wrote requests, decisions and events %v, want [1 1 2]", counts)
	}

	again := rig.publishUnderKey(t, "daemon-"+brokerTestProject, path, key, decision)
	if again.Code != http.StatusOK || !replayed(again) || again.Body.String() != first.Body.String() {
		t.Fatalf("the daemon's repeat under its key: %d replayed=%v %s, want the first answer %s replayed",
			again.Code, replayed(again), again.Body.String(), first.Body.String())
	}
	if counts := forceStartCounts(t, rig); counts != [3]int{1, 1, 2} {
		t.Fatalf("the daemon's repeat wrote requests, decisions and events %v, want [1 1 2]", counts)
	}
	if recovered := rig.read(t, rig.handler, rig.issue, state.Request.RequestID); !reflect.DeepEqual(recovered.Result, stored.Result) {
		t.Fatalf("the daemon's repeat changed the stored decision: %+v, want %+v", recovered.Result, stored.Result)
	}
}

// TestForceStartDecisionWhoseCallerLookupFailsClaimsNoKeyAndItsResendPublishes holds the daemon's
// keyed decision PUT to what every keyed write keeps when its caller lookup fails
// (TestAKeyedWriteNeverRunsUnkeyed, whose probe person is not the daemon, so its resend of this
// row is refused before the key): the PUT runs no handler and claims no key, and its resend
// under the same key, once the lookup works, publishes once. The daemon's lookup is its broker
// token's verification (brokerTokenActor), which the stub broker fails here with a 503. The
// verifier keeps only an answer that holds the token live, so the resend is verified afresh.
func TestForceStartDecisionWhoseCallerLookupFailsClaimsNoKeyAndItsResendPublishes(t *testing.T) {
	t.Parallel()
	rig := newForceStartAPIRig(t, true, testServerOptions{})
	state := rig.pendingAndDisconnect(t)
	path := forceStartRequestPath(rig.issue, state.Request.RequestID) + "/state"
	key := "legion-force-start:" + state.Request.RequestID
	daemon := "daemon-" + brokerTestProject
	decision := map[string]any{"state": "started", "generation": 6}

	rig.broker.Answers(daemon, func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) })
	failed := rig.publishUnderKey(t, daemon, path, key, decision)
	requireRefused(t, failed, http.StatusServiceUnavailable, apicode.BrokerUnavailable.Name())
	if rows := rig.keyRows(t, key); rows != 0 {
		t.Fatalf("the failed lookup left %d request_keys rows under the daemon's key %s, want none", rows, key)
	}
	if counts := forceStartCounts(t, rig); counts != [3]int{1, 0, 1} {
		t.Fatalf("the failed lookup wrote requests, decisions and events %v, want [1 0 1]", counts)
	}

	rig.broker.Answers(daemon, nil)
	resent := rig.publishUnderKey(t, daemon, path, key, decision)
	requireTaken(t, "the daemon's resend under its key once its lookup works", resent, http.StatusOK)
	if replayed(resent) {
		t.Fatalf("the daemon's resend was answered from its key: %s", resent.Body.String())
	}
	stored := rig.read(t, rig.handler, rig.issue, state.Request.RequestID)
	if stored.Result == nil || stored.Result.State != "started" || stored.Result.Generation == nil || *stored.Result.Generation != 6 {
		t.Fatalf("the daemon's resend did not store its decision: %+v", stored.Result)
	}
	if counts := forceStartCounts(t, rig); counts != [3]int{1, 1, 2} {
		t.Fatalf("the daemon's resend wrote requests, decisions and events %v, want [1 1 2]", counts)
	}
}

func TestForceStartWaitKeepsTheOuterKeyedRunBound(t *testing.T) {
	t.Parallel()
	rig := newForceStartAPIRig(t, true, testServerOptions{})
	rig.served.requestKeyRunLimit = contracts.ForceStartRequestWindow / 2
	answers := startForceStartRequest(rig, rig.request(t, "bounded-force-action", nil))
	state := rig.pending(t)
	outerDeadline := fakeClockEpoch.Add(rig.served.requestKeyRunLimit)
	rig.clock.AwaitArmedAt(t, "the outer keyed run's earlier bound", outerDeadline)
	rig.clock.AwaitArmedAt(t, "the Force start wait to arm its request deadline", state.Request.Deadline)
	rig.clock.Set(outerDeadline)
	answer := awaitResponse(t, answers)
	requireTaken(t, "outer keyed bound returns pending without a daemon outcome", answer, http.StatusCreated)
	if pending := decodeBody[model.ForceStartResponse](t, answer); pending.RequestID != state.Request.RequestID || pending.State != "pending" ||
		forceStartCounts(t, rig) != [3]int{1, 0, 1} {
		t.Fatalf("outer bound lost the authorized request or invented a decision: %s", answer.Body.String())
	}
}

func TestForceStartRecoveryUsesIssueReadAccessAndNeverWrites(t *testing.T) {
	t.Parallel()
	rig := newForceStartAPIRig(t, true, testServerOptions{})
	state := rig.pendingAndDisconnect(t)
	reader := mintPersonalToken(t, rig.handler, "alice", "Force start recovery reader", []string{model.ScopeRead})
	before := forceStartCounts(t, rig)
	read := agentRequest(t, rig.handler, http.MethodGet, forceStartRequestPath(rig.issue, state.Request.RequestID), nil, reader.Token)
	requireTaken(t, "a non-holder read-only credential recovers pending", read, http.StatusOK)
	if recovered := decodeBody[model.ForceStartRequestState](t, read); recovered.Result != nil || !reflect.DeepEqual(recovered.Request, state.Request) {
		t.Fatalf("pending read changed the authorized request: %+v", recovered)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = $1`, brokerTestProject); err != nil {
		t.Fatal(err)
	}
	// A named daemon of another project cannot read the now-private issue.
	hidden := rig.send(t, "daemon-"+otherControllerProject, http.MethodGet, forceStartRequestPath(rig.issue, state.Request.RequestID), nil)
	requireRefused(t, hidden, http.StatusNotFound, apicode.IssueNotFound.Name())
	missing := dispatchRequest(t, rig.handler, http.MethodGet, forceStartRequestPath(rig.issue, uuid.NewString()), nil, "alice")
	requireRefused(t, missing, http.StatusNotFound, apicode.ForceStartRequestNotFound.Name())
	malformed := dispatchRequest(t, rig.handler, http.MethodGet, forceStartRequestPath(rig.issue, "not-an-operation-id"), nil, "alice")
	requireRefused(t, malformed, http.StatusNotFound, apicode.ForceStartRequestNotFound.Name())
	if after := forceStartCounts(t, rig); after != before {
		t.Fatalf("recovery read created a request, result or event: before=%v after=%v", before, after)
	}
}

// Cancel only the first post-commit result query, not its HTTP request. This
// produces a real handler 5xx after authorization commits without a production hook.
type failFirstForceStartRead struct{ failed atomic.Bool }

func (tracer *failFirstForceStartRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "from force_start_requests r") && tracer.failed.CompareAndSwap(false, true) {
		failed, cancel := context.WithCancel(ctx)
		cancel()
		return failed
	}
	return ctx
}

func (*failFirstForceStartRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestForceStartRecoversItsCommittedRequestAfterAFirstAnswer5xx(t *testing.T) {
	t.Parallel()
	tracer := &failFirstForceStartRead{}
	rig := newForceStartAPIRig(t, true, testServerOptions{tracer: tracer})
	answers := startForceStartRequest(rig, rig.request(t, "first-answer-failed", nil))
	first := awaitResponse(t, answers)
	if !tracer.failed.Load() || first.Code < 500 {
		t.Fatalf("the first answer did not fail after the real request committed: %d %s", first.Code, first.Body.String())
	}
	state := rig.pending(t)
	rig.clock.Set(state.Request.Deadline)
	repeat := rig.serve(rig.request(t, "first-answer-failed", nil))
	requireTaken(t, "5xx recovery returns the original created request", repeat, http.StatusCreated)
	pending := decodeBody[model.ForceStartResponse](t, repeat)
	if !replayed(repeat) || pending.RequestID != state.Request.RequestID || pending.State != "pending" ||
		forceStartCounts(t, rig) != [3]int{1, 0, 1} {
		t.Fatalf("5xx recovery lost the committed request or created another: %s counts=%v", repeat.Body.String(), forceStartCounts(t, rig))
	}
}

func TestForceStartStateTransitionRequiresATerminalDecisionAndPrerequisite(t *testing.T) {
	t.Parallel()
	rig := newForceStartAPIRig(t, true, testServerOptions{})
	state := rig.pendingAndDisconnect(t)
	path := forceStartRequestPath(rig.issue, state.Request.RequestID) + "/state"
	pending := rig.send(t, "daemon-"+brokerTestProject, http.MethodPut, path, map[string]any{"state": "pending"})
	requireRefused(t, pending, http.StatusBadRequest, apicode.StateInvalid.Name())
	for _, body := range []map[string]any{
		{"state": "refused"},
		{"state": "refused", "code": "CLOSED", "message": " "},
		{"state": "refused", "code": " ", "message": "design approval is required"},
	} {
		refused := rig.send(t, "daemon-"+brokerTestProject, http.MethodPut, path, body)
		requireRefused(t, refused, http.StatusBadRequest, apicode.ForceStartDecisionInput.Name())
	}
	if forceStartCounts(t, rig) != [3]int{1, 0, 1} {
		t.Fatalf("an invalid transition created a decision: %v", forceStartCounts(t, rig))
	}
}
