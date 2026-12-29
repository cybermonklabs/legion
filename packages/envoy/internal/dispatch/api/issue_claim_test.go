package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

type liveRegistry struct {
	mu  sync.Mutex
	ids []string
}

func (r *liveRegistry) set(ids ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ids = ids
}

func (r *liveRegistry) snapshot() []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	sessions := make([]map[string]any, 0, len(r.ids))
	for _, id := range r.ids {
		sessions = append(sessions, map[string]any{"session_id": id, "title": "worker " + id})
	}
	return sessions
}

func claimListener(t *testing.T, live *liveRegistry, gate func(lookup int)) *httptest.Server {
	t.Helper()
	var lookups atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sessions := live.snapshot()
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			sessionID := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
			if gate != nil {
				gate(int(lookups.Add(1)))
			}
			for _, session := range sessions {
				if session["session_id"] == sessionID {
					_ = json.NewEncoder(w).Encode(session)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "no live session " + sessionID})
		case r.URL.Path == "/v1/sessions":
			_ = json.NewEncoder(w).Encode(sessions)
		default:
			http.NotFound(w, r)
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener
}

func claimHandler(t *testing.T, live *liveRegistry) (http.Handler, *store.Store, Deps) {
	t.Helper()
	return claimHandlerOn(t, live, testServerOptions{claimWalkBound: pastTheRun})
}

func claimHandlerOn(t *testing.T, live *liveRegistry, options testServerOptions) (http.Handler, *store.Store, Deps) {
	t.Helper()
	options.envoyURL = claimListener(t, live, nil).URL
	return newTestServer(t, options)
}

func awaitLookup(t *testing.T, lookups <-chan int, want int) {
	t.Helper()
	if got := testwait.Receive(t, fmt.Sprintf("the request's listener lookup %d", want), lookups); got != want {
		t.Fatalf("listener lookup %d, want lookup %d", got, want)
	}
}

func claimIssueKey(t *testing.T, handler http.Handler, status string) string {
	t.Helper()
	project := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice")
	if project.Code != http.StatusCreated && project.Code != http.StatusConflict {
		t.Fatalf("create project: status=%d body=%s", project.Code, project.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Claimable work",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	key := decodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	moved := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{
		"status": status,
	}, "alice")
	if moved.Code != http.StatusOK {
		t.Fatalf("move issue to %s: status=%d body=%s", status, moved.Code, moved.Body.String())
	}
	return key
}

type claimedIssue struct {
	Status string `json:"status"`
	Claim  *struct {
		Actor struct {
			Kind   string `json:"kind"`
			ID     string `json:"id"`
			Origin *struct {
				SessionTitle string `json:"session_title"`
			} `json:"origin"`
		} `json:"actor"`
		At string `json:"at"`
	} `json:"claim"`
	LegionManagedStatus *bool `json:"legion_managed_status,omitempty"`
}

func claimActorBody(id, title string) map[string]any {
	return map[string]any{
		"kind":   "session",
		"id":     id,
		"origin": map[string]any{"session_title": title},
	}
}

type claimEventRow struct {
	Type    string         `json:"type"`
	Payload map[string]any `json:"payload"`
}

func claimEvents(t *testing.T, handler http.Handler, key string) []claimEventRow {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/events", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read events: status=%d body=%s", response.Code, response.Body.String())
	}
	all := decodeBody[[]claimEventRow](t, response)
	claims := all[:0]
	for _, event := range all {
		if event.Type == "issue.claimed" || event.Type == "issue.released" {
			claims = append(claims, event)
		}
	}
	return claims
}

func TestClaimRecordsTheTokensMarkOwner(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		authority string
		want      *string
	}{
		{name: "named", authority: "legion-test", want: new("legion-test")},
		{name: "none", want: new("")},
		{name: "absent"},
		{name: "malformed"},
		{name: "unproven"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBrokerTokenRig(t)
			key := claimIssueKey(t, rig.handler, "todo")
			path := "/api/v1/issues/" + key + "/claim"
			if tc.name == "unproven" {
				wantStatus(t, "claim", bearerRequest(t, rig.handler, http.MethodPost, path, map[string]any{
					"actor": claimActorBody(brokerTestSession, "worker"),
				}), http.StatusOK)
			} else {
				caller := newBrokerCaller(t)
				answer := personScopedTokenAnswer(caller.jkt)
				switch tc.name {
				case "absent":
				case "malformed":
					answer.Authority = json.RawMessage(`{"owner":"legion-test"}`)
				default:
					answer.Authority = issueClaimAuthority(t, answer, tc.authority)
				}
				rig.broker.Says("claim-token", answer)
				wantStatus(t, "claim", rig.serve(caller.presenting(t, http.MethodPost, path, "claim-token", map[string]any{})), http.StatusOK)
			}
			assertIssueClaimMarkOwner(t, rig.database, key, tc.want)
		})
	}
}

func TestClaimRenewalRecordsTheNewTokensMarkOwner(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	key := claimIssueKey(t, rig.handler, "todo")
	path := "/api/v2/issues/" + key + "/claim"
	take := func(token, owner string) claimedIssue {
		t.Helper()
		answer := personScopedTokenAnswer(caller.jkt)
		answer.Authority = issueClaimAuthority(t, answer, owner)
		rig.broker.Says(token, answer)
		response := rig.serve(caller.presenting(t, http.MethodPut, path, token, map[string]any{}))
		wantStatus(t, "claim", response, http.StatusOK)
		return decodeBody[claimedIssue](t, response)
	}
	initial := take("first-token", "legion-test")
	assertIssueClaimMarkOwner(t, rig.database, key, new("legion-test"))
	renewed := take("second-token", "theorem-session")
	assertIssueClaimMarkOwner(t, rig.database, key, new("theorem-session"))
	if initial.Claim == nil || renewed.Claim == nil || *renewed.Claim != *initial.Claim {
		t.Fatalf("renewal claim = %+v, want the original claim %+v", renewed.Claim, initial.Claim)
	}
	if events := claimEvents(t, rig.handler, key); len(events) != 1 {
		t.Fatalf("renewal changed the issue's claim events: %+v", events)
	}
}

func TestClaimRenewalTakesTheIssueRowBeforeItsMarkOwner(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	key := claimIssueKey(t, rig.handler, "todo")
	path := "/api/v2/issues/" + key + "/claim"
	for _, token := range []string{"first-token", "second-token"} {
		answer := personScopedTokenAnswer(caller.jkt)
		answer.Authority = issueClaimAuthority(t, answer, "legion-test")
		rig.broker.Says(token, answer)
	}
	wantStatus(t, "claim", rig.serve(caller.presenting(t, http.MethodPut, path, "first-token", map[string]any{})), http.StatusOK)

	holder, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(t.Context(), `select 1 from issues where key = $1 for update`, key); err != nil {
		t.Fatal(err)
	}
	renewal := caller.presenting(t, http.MethodPut, path, "second-token", map[string]any{})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.serve(renewal) }()
	testwait.UntilBeforeAnswer(t, "the renewal waits for the issue row before it writes the mark owner", "renewal", answered, func() (bool, bool) {
		var waiting bool
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select exists (select 1 from pg_stat_activity where datname = current_database()
			and wait_event_type = 'Lock' and query like 'insert into issue_claim_mark_owners%')
		`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "renew", testwait.Receive(t, "the renewal to answer", answered), http.StatusOK)
	assertIssueClaimMarkOwner(t, rig.database, key, new("legion-test"))
}

func TestClaimTakeoverRechecksTheMarkOwnerIfTheHolderRenews(t *testing.T) {
	const holder = "ses_73a1e4b92c60"
	listener := httptest.NewServer(http.NotFoundHandler())
	testcleanup.Add(t, listener.Close)
	handler, db, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	key := claimIssueKey(t, handler, "todo")
	path := "/api/v1/issues/" + key + "/claim"
	wantStatus(t, "initial claim", bearerRequest(t, handler, http.MethodPost, path, map[string]any{
		"actor": claimActorBody(holder, "Holder"),
	}), http.StatusOK)
	seedExec(t, db, "record the first claim's owner", `update issue_claim_mark_owners set mark_owner = 'legion' where key = $1`, key)
	served.deps.MarkOwners = marks.Owners{"legion": {}, testMarkOwner: {}}
	next := readTestMark(t, holder, native.MarkStateStands)
	complete := testComplete(t, testMarksStore)
	var readOwners []string
	served.deps.ReadMark = func(ctx context.Context, owner, session string) (markstore.Reading, error) {
		readOwners = append(readOwners, owner)
		if owner == "legion" {
			seedExec(t, db, "the holder renews while Dispatch reads the old owner's mark",
				`update issue_claim_mark_owners set mark_owner = $2 where key = $1`, key, testMarkOwner)
			return markstore.Reading{Owner: owner, Session: session, Store: testMarksStore,
				Complete: markstore.Value{Data: complete}}, nil
		}
		return next(ctx, owner, session)
	}
	taken := bearerRequest(t, handler, http.MethodPost, path, map[string]any{
		"actor": claimActorBody("ses_73a1e4b92c62", "Contender"),
	})
	wantStatus(t, "takeover while the claim owner changes", taken, http.StatusConflict)
	if got := currentHolder(t, handler, key); got != holder {
		t.Fatalf("holder = %s, want %s", got, holder)
	}
	if !slices.Equal(readOwners, []string{"legion", testMarkOwner}) {
		t.Fatalf("mark readers checked %v, want the original owner followed by the renewed owner", readOwners)
	}
}

func TestClaimTakeoverRecordsTheNewHoldersMarkOwner(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	key := claimIssueKey(t, rig.handler, "todo")
	path := "/api/v1/issues/" + key + "/claim"
	first := personScopedTokenAnswer(caller.jkt)
	first.Authority = issueClaimAuthority(t, first, "legion-test")
	rig.broker.Says("first-token", first)
	wantStatus(t, "take the claim", rig.serve(caller.presenting(t, http.MethodPost, path, "first-token", map[string]any{})), http.StatusOK)
	assertIssueClaimMarkOwner(t, rig.database, key, new("legion-test"))

	second := personScopedTokenAnswer(caller.jkt)
	second.Session = "ses_73a1e4b92c60"
	second.Authority = issueClaimAuthority(t, second, "theorem-session")
	rig.broker.Says("second-token", second)
	taken := rig.serve(caller.presenting(t, http.MethodPost, path, "second-token", map[string]any{"force": true}))
	wantStatus(t, "take over the claim", taken, http.StatusOK)
	if issue := decodeBody[claimedIssue](t, taken); issue.Claim == nil || issue.Claim.Actor.ID != second.Session {
		t.Fatalf("takeover claim = %+v, want holder %s", issue.Claim, second.Session)
	}
	assertIssueClaimMarkOwner(t, rig.database, key, new("theorem-session"))
}

func TestClaimClearsItsMarkOwner(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"release", "close"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			rig := newBrokerTokenRig(t)
			caller := newBrokerCaller(t)
			key := claimIssueKey(t, rig.handler, "todo")
			path := "/api/v1/issues/" + key + "/claim"
			answer := personScopedTokenAnswer(caller.jkt)
			answer.Authority = issueClaimAuthority(t, answer, "legion-test")
			rig.broker.Says("claim-token", answer)
			wantStatus(t, "claim", rig.serve(caller.presenting(t, http.MethodPost, path, "claim-token", map[string]any{})), http.StatusOK)
			assertIssueClaimMarkOwner(t, rig.database, key, new("legion-test"))

			var cleared *httptest.ResponseRecorder
			if action == "release" {
				cleared = rig.serve(caller.presenting(t, http.MethodDelete, path, "claim-token", map[string]any{}))
			} else {
				cleared = dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": "done"}, "alice")
			}
			wantStatus(t, action, cleared, http.StatusOK)
			if issue := decodeBody[claimedIssue](t, cleared); issue.Claim != nil {
				t.Fatalf("%s left the issue claimed: %+v", action, issue.Claim)
			}
			var exists bool
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select exists (select 1 from issue_claim_mark_owners where key = $1)
			`, key).Scan(&exists); err != nil {
				t.Fatal(err)
			}
			if exists {
				t.Fatalf("%s left a mark-owner row for %s", action, key)
			}
		})
	}
}

func issueClaimAuthority(t *testing.T, answer oauthwire.Introspection, owner string) json.RawMessage {
	t.Helper()
	authority, err := oauthwire.Authority(oauthwire.Claims{
		Person:       answer.Person,
		ProjectScope: answer.ProjectScope,
		Projects:     answer.Projects,
		Owner:        owner,
	}, strings.Fields(answer.Scope))
	if err != nil {
		t.Fatalf("encode token authority: %v", err)
	}
	return authority
}

func assertIssueClaimMarkOwner(t *testing.T, database *store.Store, key string, want *string) {
	t.Helper()
	var owner *string
	var sameHolder, sameTime bool
	err := database.Pool.QueryRow(t.Context(), `
		select m.mark_owner, m.claimed_by is not distinct from i.claimed_by,
		       m.claimed_at is not distinct from i.claimed_at
		from issue_claim_mark_owners m join issues i using (key)
		where m.key = $1
	`, key).Scan(&owner, &sameHolder, &sameTime)
	if err != nil {
		t.Fatalf("read the mark owner of %s: %v", key, err)
	}
	if owner == nil && want != nil {
		t.Fatalf("mark_owner = NULL, want %q", *want)
	}
	if owner != nil {
		if want == nil {
			t.Fatalf("mark_owner = %q, want NULL", *owner)
		}
		if *owner != *want {
			t.Fatalf("mark_owner = %q, want %q", *owner, *want)
		}
	}
	if !sameHolder || !sameTime {
		t.Fatalf("mark-owner row matches issue holder=%t and claimed_at=%t, want both true", sameHolder, sameTime)
	}
}

func TestClaimRefusesALiveHolderAndPassesOnWhenThatSessionEnds(t *testing.T) {
	t.Parallel()
	live := &liveRegistry{}
	live.set("session-one", "session-two")
	handler, _, _ := claimHandler(t, live)
	key := claimIssueKey(t, handler, "todo")

	first := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-one", "Implementer"),
	})
	if first.Code != http.StatusOK {
		t.Fatalf("first claim: status=%d body=%s", first.Code, first.Body.String())
	}
	claimed := decodeBody[claimedIssue](t, first)
	if claimed.Claim == nil || claimed.Claim.Actor.ID != "session-one" {
		t.Fatalf("first claim holder: %+v", claimed)
	}

	contested := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-two", "Second agent"),
	})
	if contested.Code != http.StatusConflict {
		t.Fatalf("contested claim: status=%d body=%s", contested.Code, contested.Body.String())
	}
	conflict := decodeBody[struct {
		Code  string            `json:"code"`
		Error string            `json:"error"`
		Claim *model.IssueClaim `json:"claim"`
	}](t, contested)
	if conflict.Code != "ISSUE_CLAIMED" {
		t.Fatalf("contested claim code: %+v", conflict)
	}
	if conflict.Claim == nil || conflict.Claim.Actor.ID != "session-one" || conflict.Claim.At.IsZero() {
		t.Fatalf("the refusal must carry the claim: %+v", conflict.Claim)
	}
	if !strings.Contains(conflict.Error, "session-one") || !strings.Contains(conflict.Error, "worker session-one") {
		t.Fatalf("the refusal must name the live holder and its live title: %q", conflict.Error)
	}
	if strings.Contains(conflict.Error, "Implementer") {
		t.Fatalf("the refusal must not name the stamped title: %q", conflict.Error)
	}

	live.set("session-two")
	takeover := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-two", "Second agent"),
	})
	if takeover.Code != http.StatusOK {
		t.Fatalf("takeover: status=%d body=%s", takeover.Code, takeover.Body.String())
	}
	took := decodeBody[claimedIssue](t, takeover)
	if took.Claim == nil || took.Claim.Actor.ID != "session-two" {
		t.Fatalf("takeover holder: %+v", took)
	}
	events := claimEvents(t, handler, key)
	if len(events) != 2 {
		t.Fatalf("claim events: %+v", events)
	}
	last := events[1]
	if last.Type != "issue.claimed" || last.Payload["reason"] != "takeover" {
		t.Fatalf("takeover event: %+v", last)
	}
	previous, ok := last.Payload["previous_claim"].(map[string]any)
	if !ok {
		t.Fatalf("takeover event must carry the previous claim: %+v", last)
	}
	actor, _ := previous["actor"].(map[string]any)
	if actor["id"] != "session-one" {
		t.Fatalf("previous claimant: %+v", previous)
	}
}

func TestClaimRefusalNamesTheHolderAndOnlyWhatTheRouteOffers(t *testing.T) {
	t.Parallel()
	live := &liveRegistry{}
	live.set("session-one")
	lookups := make(chan int, 8)
	listener := claimListener(t, live, func(lookup int) { lookups <- lookup })
	handler, _, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL})
	key := claimIssueKey(t, handler, "todo")
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("human claim: status=%d body=%s", response.Code, response.Body.String())
	}
	refusal := func(method string) string {
		t.Helper()
		response := bearerRequest(t, handler, method, "/api/v1/issues/"+key+"/claim", map[string]any{
			"actor": claimActorBody("session-one", "Implementer"),
		})
		if response.Code != http.StatusConflict {
			t.Fatalf("%s over a human's claim: status=%d body=%s", method, response.Code, response.Body.String())
		}
		body := decodeBody[struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}](t, response)
		if body.Code != "ISSUE_CLAIMED" {
			t.Fatalf("%s code = %q, want ISSUE_CLAIMED: %s", method, body.Code, body.Error)
		}
		return body.Error
	}

	claiming := refusal(http.MethodPost)
	if !strings.Contains(claiming, "alice") {
		t.Fatalf("a human holder is named: %q", claiming)
	}
	for _, session := range []string{"is still running", "ask that session"} {
		if strings.Contains(claiming, session) {
			t.Fatalf("a human holder has no session running and none to message: %q", claiming)
		}
	}
	if !strings.Contains(claiming, "force the claim") {
		t.Fatalf("POST /claim takes {force: true}, so its refusal says so: %q", claiming)
	}

	releasing := refusal(http.MethodDelete)
	if !strings.Contains(releasing, "alice") {
		t.Fatalf("a human holder is named on the release route too: %q", releasing)
	}
	if strings.Contains(releasing, "force") {
		t.Fatalf("DELETE /claim has no force to offer: %q", releasing)
	}
	if taken := len(lookups); taken != 0 {
		t.Fatalf("a human holder has no liveness to look up, took %d lookups", taken)
	}
}

// TestClaimRecordsTheRequestsOwnActor holds a claim to the actor its request proves, with that
// actor's origin whole, among them a session title of 3,000 bytes that no compression shrinks,
// which an index row of claimed_by could not hold.
func TestClaimRecordsTheRequestsOwnActor(t *testing.T) {
	t.Parallel()
	live := &liveRegistry{}
	live.set("session-one")
	handler, _, _ := claimHandler(t, live)
	key := claimIssueKey(t, handler, "todo")

	human := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-one", "Someone else"),
	}, "alice")
	if human.Code != http.StatusOK {
		t.Fatalf("human claim: status=%d body=%s", human.Code, human.Body.String())
	}
	held := decodeBody[claimedIssue](t, human)
	if held.Claim == nil || held.Claim.Actor.Kind != "user" || held.Claim.Actor.ID != "alice" {
		t.Fatalf("a human claim must record the human: %+v", held.Claim)
	}

	release := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/claim", nil, "alice")
	if release.Code != http.StatusOK {
		t.Fatalf("human release: status=%d body=%s", release.Code, release.Body.String())
	}
	sessionTitle := "Implementer " + distinctIdeographs(3)
	session := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor":      claimActorBody("session-one", sessionTitle),
		"session_id": "session-two",
	})
	if session.Code != http.StatusOK {
		t.Fatalf("session claim: status=%d body=%s", session.Code, session.Body.String())
	}
	took := decodeBody[claimedIssue](t, session)
	if took.Claim == nil || took.Claim.Actor.Kind != "session" || took.Claim.Actor.ID != "session-one" {
		t.Fatalf("a bearer claim must record the requesting session: %+v", took.Claim)
	}
	if took.Claim.Actor.Origin == nil || took.Claim.Actor.Origin.SessionTitle != sessionTitle {
		t.Fatalf("the claim keeps the session's title for the surfaces that name it: %+v", took.Claim)
	}
}

func TestClaimAndStatusMoveIndependently(t *testing.T) {
	t.Parallel()
	live := &liveRegistry{}
	live.set("session-one")
	handler, _, _ := claimHandler(t, live)
	key := claimIssueKey(t, handler, "todo")

	claimed := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-one", "Implementer"),
	})
	if claimed.Code != http.StatusOK {
		t.Fatalf("claim: status=%d body=%s", claimed.Code, claimed.Body.String())
	}
	if got := decodeBody[claimedIssue](t, claimed); got.Status != "todo" {
		t.Fatalf("claiming must not move the status: got %q, want todo", got.Status)
	}

	released := bearerRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-one", "Implementer"),
	})
	if released.Code != http.StatusOK {
		t.Fatalf("release: status=%d body=%s", released.Code, released.Body.String())
	}
	moved := bearerRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
		"status": "in_progress",
		"actor":  claimActorBody("session-one", "Implementer"),
	})
	if moved.Code != http.StatusOK {
		t.Fatalf("move to in_progress: status=%d body=%s", moved.Code, moved.Body.String())
	}
	after := decodeBody[claimedIssue](t, moved)
	if after.Status != "in_progress" {
		t.Fatalf("status after the move: %q", after.Status)
	}
	if after.Claim != nil {
		t.Fatalf("a status move must not claim the issue: %+v", after.Claim)
	}
}

func labelledIssueKey(t *testing.T, handler http.Handler, project, title string, labels []string, parent string) string {
	t.Helper()
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": project, "name": project + " project",
	}, "alice")
	if created.Code != http.StatusCreated && created.Code != http.StatusConflict {
		t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
	}
	body := map[string]any{"project": project, "title": title, "force": true}
	if labels != nil {
		body["labels"] = labels
	}
	if parent != "" {
		body["parent"] = parent
	}
	issue := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
	if issue.Code != http.StatusCreated {
		t.Fatalf("create issue %s: status=%d body=%s", title, issue.Code, issue.Body.String())
	}
	return decodeBody[struct {
		Key string `json:"key"`
	}](t, issue).Key
}

func TestClaimAnswersWhoOwnsTheIssuesStatus(t *testing.T) {
	t.Parallel()
	live := &liveRegistry{}
	live.set("session-one")
	handler, _, _ := claimHandler(t, live)

	lowercase := labelledIssueKey(t, handler, "TEST", "Rotate the staging certificates", []string{"legion"}, "")
	uppercase := labelledIssueKey(t, handler, "TEST", "Back up the metrics volume", []string{"Legion"}, "")
	parent := labelledIssueKey(t, handler, "TEST", "Split the billing worker", []string{"legion"}, "")
	child := labelledIssueKey(t, handler, "TEST", "Draft an invoice renderer", nil, parent)
	grandchild := labelledIssueKey(t, handler, "TEST", "Number the invoices", nil, child)
	thirdCase := labelledIssueKey(t, handler, "TEST", "Drain the delivery queue", []string{"LEGION"}, "")
	plain := labelledIssueKey(t, handler, "TEST", "Tidy the onboarding checklist", []string{"infra"}, "")

	for _, want := range []struct {
		name    string
		key     string
		managed bool
	}{
		{"the legion label", lowercase, true},
		{"the label as Legion", uppercase, true},
		{"a child under a labelled parent", child, true},
		{"a grandchild under a labelled root", grandchild, true},
		{"the label as LEGION", thirdCase, true},
		{"no such label on it or above it", plain, false},
	} {
		t.Run(want.name, func(t *testing.T) {
			t.Parallel()
			claimed := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+want.key+"/claim", map[string]any{
				"actor": claimActorBody("session-one", "Implementer"),
			})
			if claimed.Code != http.StatusOK {
				t.Fatalf("claim: status=%d body=%s", claimed.Code, claimed.Body.String())
			}
			answer := decodeBody[claimedIssue](t, claimed)
			if answer.LegionManagedStatus == nil || *answer.LegionManagedStatus != want.managed {
				t.Fatalf("claim legion_managed_status=%v, want %v", answer.LegionManagedStatus, want.managed)
			}
			if answer.Claim == nil {
				t.Fatalf("the claim answer must still carry the issue it wrote: %s", claimed.Body.String())
			}

			released := bearerRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+want.key+"/claim", map[string]any{
				"actor": claimActorBody("session-one", "Implementer"),
			})
			if released.Code != http.StatusOK {
				t.Fatalf("release: status=%d body=%s", released.Code, released.Body.String())
			}
			if got := decodeBody[claimedIssue](t, released).LegionManagedStatus; got == nil || *got != want.managed {
				t.Fatalf("release legion_managed_status=%v, want %v", got, want.managed)
			}
			again := bearerRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+want.key+"/claim", map[string]any{
				"actor": claimActorBody("session-one", "Implementer"),
			})
			if again.Code != http.StatusOK {
				t.Fatalf("release an unclaimed issue: status=%d body=%s", again.Code, again.Body.String())
			}
			if got := decodeBody[claimedIssue](t, again).LegionManagedStatus; got == nil || *got != want.managed {
				t.Fatalf("second release legion_managed_status=%v, want %v", got, want.managed)
			}
		})
	}
}

func TestClaimSurvivesAFailingLegionLabelWalk(t *testing.T) {
	t.Parallel()
	live := &liveRegistry{}
	live.set("session-one")
	handler, _, _ := claimHandlerOn(t, live, testServerOptions{
		claimWalkStatement: `select from no_such_relation_for_the_legion_walk`,
		claimWalkBound:     pastTheRun,
	})
	key := claimIssueKey(t, handler, "triage")

	claimed := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-one", "Implementer"),
	})
	if claimed.Code != http.StatusOK {
		t.Fatalf("claim with a failing label walk: status=%d body=%s", claimed.Code, claimed.Body.String())
	}
	if answer := decodeBody[claimedIssue](t, claimed); answer.Claim == nil || answer.Claim.Actor.ID != "session-one" {
		t.Fatalf("the claim was discarded by the failed walk: %s", claimed.Body.String())
	}
	if _, answered := rawClaimFields(t, claimed)["legion_managed_status"]; answered {
		t.Fatalf("a failed walk must omit legion_managed_status rather than answer it: %s", claimed.Body.String())
	}
	read := bearerRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil)
	if read.Code != http.StatusOK {
		t.Fatalf("read the issue back: status=%d body=%s", read.Code, read.Body.String())
	}
	if issue := decodeBody[claimedIssue](t, read); issue.Claim == nil || issue.Claim.Actor.ID != "session-one" {
		t.Fatalf("the issue holds no claim after a failed walk: %s", read.Body.String())
	}
}

func TestClaimSurvivesAHangingLegionLabelWalk(t *testing.T) {
	t.Parallel()
	live := &liveRegistry{}
	live.set("session-one")
	handler, _, _ := claimHandlerOn(t, live, testServerOptions{
		claimWalkStatement: `select count(*) > 0 from (select pg_sleep(5)) slow where $1 <> ''`,
		claimWalkBound:     10 * time.Millisecond,
	})
	key := claimIssueKey(t, handler, "triage")

	claimed := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-one", "Implementer"),
	})
	if claimed.Code != http.StatusOK {
		t.Fatalf("claim under a hanging walk: status=%d body=%s", claimed.Code, claimed.Body.String())
	}
	if answer := decodeBody[claimedIssue](t, claimed); answer.Claim == nil || answer.Claim.Actor.ID != "session-one" {
		t.Fatalf("the hanging walk cost the claim: %s", claimed.Body.String())
	}
	if _, answered := rawClaimFields(t, claimed)["legion_managed_status"]; answered {
		t.Fatalf("a timed-out walk must omit legion_managed_status rather than answer it: %s", claimed.Body.String())
	}
	read := bearerRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil)
	if read.Code != http.StatusOK {
		t.Fatalf("read the issue back: status=%d body=%s", read.Code, read.Body.String())
	}
	if issue := decodeBody[claimedIssue](t, read); issue.Claim == nil || issue.Claim.Actor.ID != "session-one" {
		t.Fatalf("the issue holds no claim after a hanging walk: %s", read.Body.String())
	}
	released := bearerRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-one", "Implementer"),
	})
	if released.Code != http.StatusOK {
		t.Fatalf("release after a hanging walk: status=%d body=%s", released.Code, released.Body.String())
	}
}

func rawClaimFields(t *testing.T, response *httptest.ResponseRecorder) map[string]json.RawMessage {
	t.Helper()
	var body map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode claim answer: %v body=%s", err, response.Body.String())
	}
	return body
}

func releasedHolder(t *testing.T, handler http.Handler, key string) string {
	t.Helper()
	events := claimEvents(t, handler, key)
	for index := len(events) - 1; index >= 0; index-- {
		if events[index].Type != "issue.released" {
			continue
		}
		previous, ok := events[index].Payload["previous_claim"].(map[string]any)
		if !ok {
			t.Fatalf("a release must name the claim it cleared: %+v", events[index].Payload)
		}
		actor, ok := previous["actor"].(map[string]any)
		if !ok {
			t.Fatalf("a release's previous claim must carry its actor: %+v", previous)
		}
		id, _ := actor["id"].(string)
		return id
	}
	t.Fatalf("no issue.released event on %s", key)
	return ""
}

func TestClaimReleaseBelongsToItsHolderAHumanOrAnEndedSession(t *testing.T) {
	t.Parallel()
	live := &liveRegistry{}
	live.set("session-one", "session-two")
	handler, _, _ := claimHandler(t, live)
	key := claimIssueKey(t, handler, "todo")
	claim := func(id string) *httptest.ResponseRecorder {
		return bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
			"actor": claimActorBody(id, "worker "+id),
		})
	}
	release := func(id string) *httptest.ResponseRecorder {
		return bearerRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/claim", map[string]any{
			"actor": claimActorBody(id, "worker "+id),
		})
	}

	if response := claim("session-one"); response.Code != http.StatusOK {
		t.Fatalf("claim: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := release("session-two"); response.Code != http.StatusConflict {
		t.Fatalf("another live session must not release the claim: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := release("session-one"); response.Code != http.StatusOK {
		t.Fatalf("the holder releases its own claim: status=%d body=%s", response.Code, response.Body.String())
	}
	if holder := releasedHolder(t, handler, key); holder != "session-one" {
		t.Fatalf("the holder's own release names its claim: got %q", holder)
	}

	if response := claim("session-one"); response.Code != http.StatusOK {
		t.Fatalf("re-claim: status=%d body=%s", response.Code, response.Body.String())
	}
	humanRelease := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/claim", nil, "alice")
	if humanRelease.Code != http.StatusOK {
		t.Fatalf("a human releases any claim: status=%d body=%s", humanRelease.Code, humanRelease.Body.String())
	}
	if got := decodeBody[claimedIssue](t, humanRelease); got.Claim != nil {
		t.Fatalf("claim after release: %+v", got.Claim)
	}
	if holder := releasedHolder(t, handler, key); holder != "session-one" {
		t.Fatalf("a human's release names whose claim it cleared: got %q", holder)
	}

	if response := claim("session-one"); response.Code != http.StatusOK {
		t.Fatalf("claim before the session ends: status=%d body=%s", response.Code, response.Body.String())
	}
	live.set("session-two")
	if response := release("session-two"); response.Code != http.StatusOK {
		t.Fatalf("an ended session's claim may be cleared by anyone: status=%d body=%s", response.Code, response.Body.String())
	}
	if holder := releasedHolder(t, handler, key); holder != "session-one" {
		t.Fatalf("clearing an ended session's claim names that session: got %q", holder)
	}
}

func TestClosingAnIssueReleasesItsClaimAndAClosedIssueTakesNone(t *testing.T) {
	t.Parallel()
	live := &liveRegistry{}
	live.set("session-one")
	handler, _, _ := claimHandler(t, live)
	key := claimIssueKey(t, handler, "todo")
	if response := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-one", "Implementer"),
	}); response.Code != http.StatusOK {
		t.Fatalf("claim: status=%d body=%s", response.Code, response.Body.String())
	}

	closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{
		"status": "done",
	}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	if got := decodeBody[claimedIssue](t, closed); got.Claim != nil {
		t.Fatalf("closing an issue releases its claim: %+v", got.Claim)
	}
	events := claimEvents(t, handler, key)
	if len(events) != 2 || events[1].Type != "issue.released" || events[1].Payload["reason"] != "closed" {
		t.Fatalf("close must record the release: %+v", events)
	}
	previous, _ := events[1].Payload["previous_claim"].(map[string]any)
	actor, _ := previous["actor"].(map[string]any)
	if actor["id"] != "session-one" {
		t.Fatalf("the release names whose claim it was: %+v", events[1].Payload)
	}

	released := bearerRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-one", "Implementer"),
	})
	if released.Code != http.StatusOK {
		t.Fatalf("release on a closed issue: status=%d body=%s", released.Code, released.Body.String())
	}
	if got := decodeBody[claimedIssue](t, released); got.Claim != nil {
		t.Fatalf("a closed issue has no claim to release: %+v", got.Claim)
	}

	reclaim := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-one", "Implementer"),
	})
	if reclaim.Code != http.StatusConflict {
		t.Fatalf("claiming a closed issue: status=%d body=%s", reclaim.Code, reclaim.Body.String())
	}
	if code := decodeBody[struct {
		Code string `json:"code"`
	}](t, reclaim).Code; code != "ISSUE_CLOSED" {
		t.Fatalf("claiming a closed issue code: %q", code)
	}
}

func claimEventAncestors(t *testing.T, event claimEventRow) []string {
	t.Helper()
	raw, ok := event.Payload["ancestors"].([]any)
	if !ok {
		t.Fatalf("%s (%v) carries no ancestors list: %+v", event.Type, event.Payload["reason"], event.Payload)
	}
	ancestors := make([]string, 0, len(raw))
	for _, key := range raw {
		text, ok := key.(string)
		if !ok {
			t.Fatalf("%s ancestors holds a non-string %v: %+v", event.Type, key, event.Payload)
		}
		ancestors = append(ancestors, text)
	}
	return ancestors
}

func TestClaimAndReleaseEventsNameTheIssuesAncestors(t *testing.T) {
	t.Parallel()
	live := &liveRegistry{}
	live.set("session-one")
	handler, _, _ := claimHandler(t, live)
	root := labelledIssueKey(t, handler, "TEST", "Move the billing ledger to the new store", nil, "")
	parent := labelledIssueKey(t, handler, "TEST", "Copy the ledger's history", nil, root)
	grandchild := labelledIssueKey(t, handler, "TEST", "Check the copied balances", nil, parent)
	claim := func(key string) {
		t.Helper()
		if response := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
			"actor": claimActorBody("session-one", "Implementer"),
		}); response.Code != http.StatusOK {
			t.Fatalf("claim %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
	}
	release := func(key string) {
		t.Helper()
		if response := bearerRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/claim", map[string]any{
			"actor": claimActorBody("session-one", "Implementer"),
		}); response.Code != http.StatusOK {
			t.Fatalf("release %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
	}

	claim(grandchild)
	release(grandchild)
	claim(grandchild)
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+grandchild, map[string]string{
		"status": "done",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close %s: status=%d body=%s", grandchild, response.Code, response.Body.String())
	}
	claim(root)
	release(root)

	for _, want := range []struct {
		key       string
		types     []string
		reasons   []string
		ancestors []string
	}{
		{
			key:       grandchild,
			types:     []string{"issue.claimed", "issue.released", "issue.claimed", "issue.released"},
			reasons:   []string{"claimed", "released", "claimed", "closed"},
			ancestors: []string{parent, root},
		},
		{
			key:       root,
			types:     []string{"issue.claimed", "issue.released"},
			reasons:   []string{"claimed", "released"},
			ancestors: []string{},
		},
	} {
		events := claimEvents(t, handler, want.key)
		if len(events) != len(want.types) {
			t.Fatalf("%s claim events: %+v, want %v", want.key, events, want.types)
		}
		for index, event := range events {
			if event.Type != want.types[index] || event.Payload["reason"] != want.reasons[index] {
				t.Fatalf("%s event %d: %s (%v), want %s (%s)", want.key, index, event.Type, event.Payload["reason"], want.types[index], want.reasons[index])
			}
			if got := claimEventAncestors(t, event); !slices.Equal(got, want.ancestors) {
				t.Errorf("%s %s (%s) ancestors %q, want %q", want.key, event.Type, want.reasons[index], got, want.ancestors)
			}
		}
	}
}

func TestClaimIsOnEveryIssueRead(t *testing.T) {
	t.Parallel()
	live := &liveRegistry{}
	live.set("session-one")
	handler, _, _ := claimHandler(t, live)
	key := claimIssueKey(t, handler, "todo")
	if response := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-one", "Implementer"),
	}); response.Code != http.StatusOK {
		t.Fatalf("claim: status=%d body=%s", response.Code, response.Body.String())
	}

	detail := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if detail.Code != http.StatusOK {
		t.Fatalf("read issue: status=%d body=%s", detail.Code, detail.Body.String())
	}
	if got := decodeBody[claimedIssue](t, detail); got.Claim == nil || got.Claim.Actor.ID != "session-one" {
		t.Fatalf("the issue detail carries the claim: %+v", got.Claim)
	}

	list := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST", nil, "alice")
	if list.Code != http.StatusOK {
		t.Fatalf("list issues: status=%d body=%s", list.Code, list.Body.String())
	}
	rows := decodeBody[[]claimedIssue](t, list)
	if len(rows) != 1 || rows[0].Claim == nil || rows[0].Claim.Actor.ID != "session-one" {
		t.Fatalf("a list row carries the claim: %+v", rows)
	}
	if rows[0].Claim.Actor.Origin == nil || rows[0].Claim.Actor.Origin.SessionTitle != "Implementer" {
		t.Fatalf("a list row can label the holder: %+v", rows[0].Claim)
	}
}

func TestClaimRedoesTheCycleWhenTheHolderChangesBeforeTheLock(t *testing.T) {
	t.Parallel()
	live := &liveRegistry{}
	live.set("session-one", "session-two", "session-three")
	held, release := heldUntilReleased(t)
	lookups := make(chan int, 8)
	listener := claimListener(t, live, func(lookup int) {
		lookups <- lookup
		if lookup == 1 {
			<-held
		}
	})
	handler, _, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL})
	key := claimIssueKey(t, handler, "todo")

	first := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-one", "First holder"),
	})
	if first.Code != http.StatusOK {
		t.Fatalf("first claim: status=%d body=%s", first.Code, first.Body.String())
	}

	contested := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		contested <- bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
			"actor": claimActorBody("session-two", "Second agent"),
		})
	}()
	awaitLookup(t, lookups, 1)

	live.set("session-three")
	moved := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-three", "Third agent"),
	})
	if moved.Code != http.StatusOK {
		t.Fatalf("the third session takes the ended holder's claim: status=%d body=%s", moved.Code, moved.Body.String())
	}
	live.set()
	release()

	response := testwait.Receive(t, "the contested claim's answer once its first lookup was let go", contested)
	if response.Code != http.StatusOK {
		t.Fatalf("the redone claim must take the ended holder's claim: status=%d body=%s", response.Code, response.Body.String())
	}
	took := decodeBody[claimedIssue](t, response)
	if took.Claim == nil || took.Claim.Actor.ID != "session-two" {
		t.Fatalf("the redone claim's holder: %+v", took.Claim)
	}
	events := claimEvents(t, handler, key)
	last := events[len(events)-1]
	previous, _ := last.Payload["previous_claim"].(map[string]any)
	actor, _ := previous["actor"].(map[string]any)
	if last.Payload["reason"] != "takeover" || actor["id"] != "session-three" {
		t.Fatalf("the redo records what it took over: %+v", last.Payload)
	}
	if holder := currentHolder(t, handler, key); holder != "session-two" {
		t.Fatalf("the row is the arbiter: holder = %q", holder)
	}
}

func TestClaimNeverTakesALiveHoldersClaimFoundAfterTheSnapshot(t *testing.T) {
	t.Parallel()
	live := &liveRegistry{}
	live.set("session-one", "session-two")
	held, release := heldUntilReleased(t)
	lookups := make(chan int, 8)
	listener := claimListener(t, live, func(lookup int) {
		lookups <- lookup
		if lookup == 1 {
			<-held
		}
	})
	handler, _, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL})
	key := claimIssueKey(t, handler, "todo")

	if response := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-one", "First holder"),
	}); response.Code != http.StatusOK {
		t.Fatalf("first claim: status=%d body=%s", response.Code, response.Body.String())
	}

	contested := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		contested <- bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
			"actor": claimActorBody("session-two", "Second agent"),
		})
	}()
	awaitLookup(t, lookups, 1)

	if response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/claim", nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("human release: status=%d body=%s", response.Code, response.Body.String())
	}
	live.set("session-two", "session-three")
	if response := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-three", "Third agent"),
	}); response.Code != http.StatusOK {
		t.Fatalf("the third session claims the free issue: status=%d body=%s", response.Code, response.Body.String())
	}
	release()

	response := testwait.Receive(t, "the contested claim's answer once its lookup was let go", contested)
	if response.Code != http.StatusConflict {
		t.Fatalf("a live holder found after the snapshot must not lose its claim: status=%d body=%s", response.Code, response.Body.String())
	}
	if holder := currentHolder(t, handler, key); holder != "session-three" {
		t.Fatalf("the live holder keeps the claim: holder = %q", holder)
	}
}

func currentHolder(t *testing.T, handler http.Handler, key string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read issue: status=%d body=%s", response.Code, response.Body.String())
	}
	issue := decodeBody[claimedIssue](t, response)
	if issue.Claim == nil {
		return ""
	}
	return issue.Claim.Actor.ID
}

func TestContendedClaimEndsTheCycleAtTheBound(t *testing.T) {
	t.Parallel()
	changes := []string{"session-two", "session-three"}
	live := &liveRegistry{}
	live.set("session-one", "session-two", "session-three", "session-nine")
	lookups := make(chan int, 8)
	held := make([]<-chan struct{}, len(changes))
	releases := make([]func(), len(changes))
	for attempt := range changes {
		held[attempt], releases[attempt] = heldUntilReleased(t)
	}
	listener := claimListener(t, live, func(lookup int) {
		lookups <- lookup
		if lookup <= len(changes) {
			<-held[lookup-1]
		}
	})
	handler, _, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL})
	key := claimIssueKey(t, handler, "todo")
	claim := func(id string) *httptest.ResponseRecorder {
		return bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
			"actor": claimActorBody(id, "worker "+id),
		})
	}
	if response := claim("session-one"); response.Code != http.StatusOK {
		t.Fatalf("first claim: status=%d body=%s", response.Code, response.Body.String())
	}

	contested := make(chan *httptest.ResponseRecorder, 1)
	go func() { contested <- claim("session-nine") }()
	for attempt, next := range changes {
		awaitLookup(t, lookups, attempt+1)
		if response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/claim", nil, "alice"); response.Code != http.StatusOK {
			t.Fatalf("human release: status=%d body=%s", response.Code, response.Body.String())
		}
		if response := claim(next); response.Code != http.StatusOK {
			t.Fatalf("%s takes the free issue: status=%d body=%s", next, response.Code, response.Body.String())
		}
		releases[attempt]()
	}

	response := testwait.Receive(t, "the contested claim's answer once every attempt's lookup was let go", contested)
	if response.Code != http.StatusConflict {
		t.Fatalf("a claim whose holder changed at every attempt: status=%d body=%s", response.Code, response.Body.String())
	}
	body := decodeBody[struct {
		Code  string            `json:"code"`
		Error string            `json:"error"`
		Claim *model.IssueClaim `json:"claim"`
	}](t, response)
	if body.Code != "CLAIM_CONTENDED" {
		t.Fatalf("code = %q, want CLAIM_CONTENDED: %s", body.Code, body.Error)
	}
	if body.Claim == nil || body.Claim.Actor.ID != "session-three" {
		t.Fatalf("the answer names the holder of the moment: %+v", body.Claim)
	}
	if !strings.Contains(body.Error, "session-three") {
		t.Fatalf("the answer names the holder it read: %q", body.Error)
	}
	if extra := len(lookups); extra != 0 {
		t.Fatalf("the cycle took %d listener lookups past the bound of %d", extra, resolutionAttempts)
	}
	if holder := currentHolder(t, handler, key); holder != "session-three" {
		t.Fatalf("nothing was applied: holder = %q", holder)
	}
}

func TestClaimJudgedAgainstNobodyNeverTakesALiveHoldersClaim(t *testing.T) {
	t.Parallel()
	t.Run("a stale self-release", func(t *testing.T) {
		t.Parallel()
		live := &liveRegistry{}
		live.set("session-one", "session-two")
		handler, database, deps := claimHandler(t, live)
		key := claimIssueKey(t, handler, "todo")
		if response := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
			"actor": claimActorBody("session-one", "First holder"),
		}); response.Code != http.StatusOK {
			t.Fatalf("first claim: status=%d body=%s", response.Code, response.Body.String())
		}
		answer := whileTheRowIsHeld(t, database, deps, key, "session-two", func(callHandler http.Handler) *httptest.ResponseRecorder {
			return bearerRequest(t, callHandler, http.MethodDelete, "/api/v1/issues/"+key+"/claim", map[string]any{
				"actor": claimActorBody("session-one", "First holder"),
			})
		})
		assertLiveHolderKeptItsClaim(t, handler, key, "session-two", answer)
	})

	t.Run("a claim judged against nobody", func(t *testing.T) {
		t.Parallel()
		live := &liveRegistry{}
		live.set("session-one", "session-two")
		handler, database, deps := claimHandler(t, live)
		key := claimIssueKey(t, handler, "todo")
		answer := whileTheRowIsHeld(t, database, deps, key, "session-two", func(callHandler http.Handler) *httptest.ResponseRecorder {
			return bearerRequest(t, callHandler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
				"actor": claimActorBody("session-one", "First holder"),
			})
		})
		assertLiveHolderKeptItsClaim(t, handler, key, "session-two", answer)
	})
}

func whileTheRowIsHeld(
	t *testing.T, database *store.Store, deps Deps, key string, holder string,
	request func(http.Handler) *httptest.ResponseRecorder,
) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := store.LockOwner(ctx, tx, store.IssueOwner(key)); err != nil {
		t.Fatalf("hold the issue's owner lock: %v", err)
	}
	callHandler, callPID := oneConnectionHandler(t, deps)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- request(callHandler) }()
	if response, early := storetest.WaitForQueuedBehind(t, tx, callPID, answered); early {
		t.Fatalf("the request answered %d before it queued behind the issue's owner lock: %s", response.Code, response.Body.String())
	}
	holderActor := model.Actor{
		Kind:   "session",
		ID:     holder,
		Origin: &model.ActorOrigin{SessionTitle: "worker " + holder},
	}
	if err := writeIssueClaim(ctx, tx, key, &holderActor); err != nil {
		t.Fatalf("move the claim to %s: %v", holder, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the holder change: %v", err)
	}
	return testwait.Receive(t, "the request's answer once the issue's owner lock was free", answered)
}

func TestAClaimWriteThatWaitedNeverMovesUpdatedAtBackward(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		name   string
		method string
		body   any
	}{
		{name: "a claim", method: http.MethodPost, body: map[string]any{}},
		{name: "a release", method: http.MethodDelete},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			live := &liveRegistry{}
			live.set("session-one")
			handler, database, deps := claimHandler(t, live)
			key := claimIssueKey(t, handler, "todo")
			if write.method == http.MethodDelete {
				if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{}, "alice"); response.Code != http.StatusOK {
					t.Fatalf("claim before the release: status=%d body=%s", response.Code, response.Body.String())
				}
			}
			ctx := context.Background()
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if err := holder.QueryRow(ctx, `select key from issues where key = $1 for no key update`, key).Scan(new(string)); err != nil {
				t.Fatalf("hold the issue row: %v", err)
			}
			callHandler, callPID := oneConnectionHandler(t, deps)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- dispatchRequest(t, callHandler, write.method, "/api/v1/issues/"+key+"/claim", write.body, "alice")
			}()
			if response, early := storetest.WaitForQueuedBehind(t, holder, callPID, answered); early {
				t.Fatalf("%s answered %d before it queued behind the issue row: %s", write.name, response.Code, response.Body.String())
			}
			var stamped time.Time
			if err := holder.QueryRow(ctx, `
				update issues set updated_at = clock_timestamp() where key = $1 returning updated_at
			`, key).Scan(&stamped); err != nil {
				t.Fatalf("stamp updated_at under the row lock: %v", err)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("commit the stamp: %v", err)
			}
			response := awaitResponse(t, answered)
			if response.Code != http.StatusOK {
				t.Fatalf("%s after the wait: status=%d body=%s", write.name, response.Code, response.Body.String())
			}
			var stored time.Time
			if err := database.Pool.QueryRow(ctx, `select updated_at from issues where key = $1`, key).Scan(&stored); err != nil {
				t.Fatalf("read the stored updated_at: %v", err)
			}
			if stored.Before(stamped) {
				t.Fatalf("%s moved updated_at back from %s, stamped during its wait, to %s", write.name, stamped, stored)
			}
			if got := decodeBody[model.Issue](t, response).UpdatedAt; !got.Equal(stored) {
				t.Fatalf("%s answered updated_at %s, the row holds %s", write.name, got, stored)
			}
			read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
			if read.Code != http.StatusOK {
				t.Fatalf("read after %s: status=%d body=%s", write.name, read.Code, read.Body.String())
			}
			if got := decodeBody[model.Issue](t, read).UpdatedAt; !got.Equal(stored) {
				t.Fatalf("a read after %s answered updated_at %s, the row holds %s", write.name, got, stored)
			}
		})
	}
}

func TestAnIssueWriteKeepsAnUpdatedAtAheadOfItsClock(t *testing.T) {
	t.Parallel()
	live := &liveRegistry{}
	live.set("session-one")
	handler, database, _ := claimHandler(t, live)
	key := claimIssueKey(t, handler, "todo")
	future := databaseNow(t, database.Pool).Add(pastTheRun)
	if _, err := database.Pool.Exec(context.Background(), `update issues set updated_at = $2 where key = $1`, key, future); err != nil {
		t.Fatalf("set a future updated_at: %v", err)
	}
	for _, write := range []struct {
		name   string
		method string
		target string
		body   any
	}{
		{name: "a PATCH", method: http.MethodPatch, target: "/api/v1/issues/" + key, body: map[string]string{"title": "Retitled"}},
		{name: "a claim", method: http.MethodPost, target: "/api/v1/issues/" + key + "/claim", body: map[string]any{}},
		{name: "a release", method: http.MethodDelete, target: "/api/v1/issues/" + key + "/claim"},
	} {
		response := dispatchRequest(t, handler, write.method, write.target, write.body, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", write.name, response.Code, response.Body.String())
		}
		if got := decodeBody[model.Issue](t, response).UpdatedAt; !got.Equal(future) {
			t.Fatalf("%s answered updated_at %s, want the later %s the row held", write.name, got, future)
		}
	}
}

func assertLiveHolderKeptItsClaim(
	t *testing.T, handler http.Handler, key string, holder string, answer *httptest.ResponseRecorder,
) {
	t.Helper()
	if answer.Code != http.StatusConflict {
		t.Fatalf("a live holder found under the lock keeps its claim: status=%d body=%s", answer.Code, answer.Body.String())
	}
	body := decodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, answer)
	if body.Code != "ISSUE_CLAIMED" {
		t.Fatalf("code = %q, want ISSUE_CLAIMED: %s", body.Code, body.Error)
	}
	if !strings.Contains(body.Error, holder) {
		t.Fatalf("the refusal must name the live holder: %q", body.Error)
	}
	if got := currentHolder(t, handler, key); got != holder {
		t.Fatalf("the live session keeps the claim: holder = %q", got)
	}
}
