package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestClaimRefusesAHolderTheLiveListDroppedButTheStoreStillHolds(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/registry/session-one":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"session_id": "session-one", "title": "worker session-one",
			})
		case "/v1/sessions":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"session_id": "session-two", "title": "worker session-two"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	testcleanup.Add(t, listener.Close)
	handler, _, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL})
	key := claimIssueKey(t, handler, "todo")

	if response := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-one", "Implementer"),
	}); response.Code != http.StatusOK {
		t.Fatalf("the holder's claim: status=%d body=%s", response.Code, response.Body.String())
	}

	contested := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-two", "Second agent"),
	})
	if contested.Code != http.StatusConflict {
		t.Fatalf("a takeover from a holder the list dropped: status=%d body=%s, want 409",
			contested.Code, contested.Body.String())
	}
	body := decodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, contested)
	if body.Code != "ISSUE_CLAIMED" {
		t.Fatalf("code = %q, want ISSUE_CLAIMED: %s", body.Code, body.Error)
	}
	if !strings.Contains(body.Error, "worker session-one") {
		t.Fatalf("the refusal must name the live holder by the title its record carries: %q", body.Error)
	}
	if holder := currentHolder(t, handler, key); holder != "session-one" {
		t.Fatalf("the working session keeps its claim: holder = %q", holder)
	}
}

func TestClaimRefusesWhenTheHoldersSessionReadDoesNotAnswer(t *testing.T) {
	t.Parallel()
	var refusing atomic.Bool
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/registry/") {
			http.NotFound(w, r)
			return
		}
		if refusing.Load() {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"envoy: the message bus did not answer: no responders"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session_id": strings.TrimPrefix(r.URL.Path, "/v1/registry/"), "title": "worker",
		})
	}))
	testcleanup.Add(t, listener.Close)
	handler, _, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL})
	key := claimIssueKey(t, handler, "todo")

	if response := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-one", "Implementer"),
	}); response.Code != http.StatusOK {
		t.Fatalf("the holder's claim: status=%d body=%s", response.Code, response.Body.String())
	}

	refusing.Store(true)
	contested := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-two", "Second agent"),
	})
	if contested.Code != http.StatusServiceUnavailable {
		t.Fatalf("a takeover while the holder's record cannot be read: status=%d body=%s, want 503",
			contested.Code, contested.Body.String())
	}
	if code := decodeBody[struct {
		Code string `json:"code"`
	}](t, contested).Code; code != "ENVOY_UNAVAILABLE" {
		t.Fatalf("code = %q, want ENVOY_UNAVAILABLE: %s", code, contested.Body.String())
	}
	if holder := currentHolder(t, handler, key); holder != "session-one" {
		t.Fatalf("an unanswered read leaves the claim alone: holder = %q", holder)
	}
}

func unresponsiveHolder(holder *model.IssueClaim, state string, lastSeen time.Time) judgement {
	return judgement{holder: holder, live: holderLiveness{fetched: true, holder: &envoy.Session{
		SessionID: holder.Actor.ID, Title: "worker " + holder.Actor.ID,
		State: state, LastSeen: lastSeen.UnixMilli(),
	}}}
}

func TestAClaimSurvivesItsHoldersSilenceForTheGrace(t *testing.T) {
	t.Parallel()
	lastSeen := time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC)
	holder := &model.IssueClaim{
		Actor: model.Actor{Kind: "session", ID: "ses-stalled"},
		At:    lastSeen.Add(-2 * time.Hour),
	}
	contender := model.Actor{Kind: "session", ID: "ses-two"}
	grace := contracts.IssueClaimUnresponsiveGrace
	for _, rule := range []struct {
		name string
		personRule
	}{
		{name: "a claim", personRule: personRule{forcible: true}},
		{name: "an agent's release", personRule: personRule{}},
	} {
		for _, tc := range []struct {
			name    string
			state   string
			now     time.Time
			blocked bool
		}{
			{name: "while the holder is live", state: envoy.StateLive, now: lastSeen.Add(time.Minute), blocked: true},
			{name: "while it is unresponsive", state: envoy.StateUnresponsive, now: lastSeen.Add(10 * time.Minute), blocked: true},
			{name: "at the last moment of the grace", state: envoy.StateUnresponsive, now: lastSeen.Add(grace), blocked: true},
			{name: "once the silence outlasts the grace", state: envoy.StateUnresponsive, now: lastSeen.Add(grace + time.Second)},
			{name: "once the holder is gone", state: envoy.StateGone, now: lastSeen.Add(2 * time.Hour)},
		} {
			judged := unresponsiveHolder(holder, tc.state, lastSeen)
			blocked := claimBlockedBy(holder, contender, rule.personRule, judged, tc.now)
			if (blocked != nil) != tc.blocked {
				t.Fatalf("%s %s: %v, want blocked=%v", rule.name, tc.name, blocked, tc.blocked)
			}
			if !tc.blocked || tc.state != envoy.StateUnresponsive {
				continue
			}
			text := blocked.Error()
			for _, want := range []string{
				"session ses-stalled (worker ses-stalled)",
				"is unresponsive since " + lastSeen.Format(time.RFC3339),
				"keeps the claim until " + lastSeen.Add(grace).Format(time.RFC3339),
			} {
				if !strings.Contains(text, want) {
					t.Errorf("%s %s: refusal %q, want it to carry %q", rule.name, tc.name, text, want)
				}
			}
			if strings.Contains(text, "is still running") {
				t.Errorf("%s %s: refusal %q claims the holder is running, which no read established",
					rule.name, tc.name, text)
			}
		}
	}
	human := model.Actor{Kind: "user", ID: "alice@example.com"}
	judged := unresponsiveHolder(holder, envoy.StateUnresponsive, lastSeen)
	for _, rule := range []personRule{{override: true, forcible: true}, {override: true}} {
		if blocked := claimBlockedBy(holder, human, rule, judged, lastSeen.Add(time.Minute)); blocked != nil {
			t.Fatalf("a person over an unresponsive holder: %v, want it allowed", blocked)
		}
	}
}

func TestAnUndatedSilenceKeepsTheClaim(t *testing.T) {
	t.Parallel()
	holder := &model.IssueClaim{Actor: model.Actor{Kind: "session", ID: "ses-stalled"}, At: time.Now().UTC()}
	judged := judgement{holder: holder, live: holderLiveness{fetched: true, holder: &envoy.Session{
		SessionID: "ses-stalled", State: envoy.StateUnresponsive,
	}}}
	blocked := claimBlockedBy(holder, model.Actor{Kind: "session", ID: "ses-two"}, personRule{forcible: true}, judged, time.Now())
	if blocked == nil {
		t.Fatal("an unresponsive holder with no last_seen lost its claim; nothing established when it was last seen")
	}
	if !strings.Contains(blocked.Error(), "is unresponsive, not gone") {
		t.Fatalf("refusal %q does not name the state the listener did give", blocked.Error())
	}
	if strings.Contains(blocked.Error(), "since") || strings.Contains(blocked.Error(), "0001-01-01") {
		t.Fatalf("refusal %q dates a silence the listener did not date", blocked.Error())
	}
}

func TestTheRefusalAndTheIssueReadShareTheGracesBoundary(t *testing.T) {
	t.Parallel()
	lastSeen := time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC)
	holder := &model.IssueClaim{
		Actor: model.Actor{Kind: "session", ID: "ses-stalled"},
		At:    lastSeen.Add(-2 * time.Hour),
	}
	contender := model.Actor{Kind: "session", ID: "ses-two"}
	takeableAt := lastSeen.Add(contracts.IssueClaimUnresponsiveGrace)
	roster := buildRouteRoster([]envoy.Session{{
		SessionID: holder.Actor.ID, Title: "worker " + holder.Actor.ID,
		State: envoy.StateUnresponsive, LastSeen: lastSeen.UnixMilli(),
	}})
	for _, tc := range []struct {
		name    string
		now     time.Time
		blocked bool
	}{
		{name: "a millisecond before the grace runs out", now: takeableAt.Add(-time.Millisecond), blocked: true},
		{name: "exactly at the grace", now: takeableAt, blocked: true},
		{name: "a millisecond past it", now: takeableAt.Add(time.Millisecond)},
	} {
		judged := unresponsiveHolder(holder, envoy.StateUnresponsive, lastSeen)
		blocked := claimBlockedBy(holder, contender, personRule{forcible: true}, judged, tc.now)
		if (blocked != nil) != tc.blocked {
			t.Fatalf("%s: a take is refused with %v, want blocked=%v", tc.name, blocked, tc.blocked)
		}
		read := roster.claimLiveness(holder, tc.now)
		if read.HolderState == nil || *read.HolderState != envoy.StateUnresponsive {
			t.Fatalf("%s: holder_state = %v, want unresponsive", tc.name, read.HolderState)
		}
		if read.TakeableAt == nil || !read.TakeableAt.Equal(takeableAt) {
			t.Fatalf("%s: takeable_at = %v, want %s, the heartbeat plus the grace",
				tc.name, read.TakeableAt, takeableAt.Format(time.RFC3339Nano))
		}
		if free := tc.now.After(*read.TakeableAt); free == tc.blocked {
			t.Fatalf("%s: the page reads the claim free=%v while the write answered %v: one rule, two answers",
				tc.name, free, blocked)
		}
		if !tc.blocked {
			continue
		}
		if want := "keeps the claim until " + takeableAt.Format(time.RFC3339); !strings.Contains(blocked.Error(), want) {
			t.Fatalf("%s: refusal %q, want it to name %q, the instant the read names", tc.name, blocked.Error(), want)
		}
	}
}

type stalledListener struct {
	mu       sync.Mutex
	state    string
	lastSeen time.Time
}

func (l *stalledListener) set(state string, lastSeen time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.state, l.lastSeen = state, lastSeen
}

func (l *stalledListener) row() map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	return map[string]any{
		"session_id": "session-one", "title": "worker session-one",
		"state": l.state, "last_seen": l.lastSeen.UnixMilli(),
	}
}

func serveStalledSession(t *testing.T, lastSeen time.Time) (http.Handler, *stalledListener) {
	t.Helper()
	stalled := &stalledListener{state: envoy.StateLive, lastSeen: lastSeen}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		row := stalled.row()
		asked := r.URL.Query().Get("include") == "unresponsive"
		live := row["state"] == envoy.StateLive
		switch {
		case r.URL.Path == "/v1/sessions":
			rows := []map[string]any{}
			if live || asked {
				rows = append(rows, row)
			}
			_ = json.NewEncoder(w).Encode(rows)
		case r.URL.Path == "/v1/registry/session-one" && (live || asked):
			_ = json.NewEncoder(w).Encode(row)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session"}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	served.rosters.ttl, served.rosters.silenceTTL = 0, 0
	return handler, stalled
}

type issueClaimLiveness struct {
	Claim *struct {
		Actor struct {
			ID string `json:"id"`
		} `json:"actor"`
	} `json:"claim"`
	HolderState *string `json:"holder_state"`
	LastSeen    *string `json:"last_seen"`
	TakeableAt  *string `json:"takeable_at"`
}

func readIssueClaimLiveness(t *testing.T, handler http.Handler, key string) issueClaimLiveness {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read issue %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	return decodeBody[issueClaimLiveness](t, response)
}

func TestAnotherAgentCannotTakeOrReleaseAnUnresponsiveHoldersIssue(t *testing.T) {
	t.Parallel()
	handler, stalled := serveStalledSession(t, time.Now())
	key := claimIssueKey(t, handler, "todo")
	if response := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-one", "Implementer"),
	}); response.Code != http.StatusOK {
		t.Fatalf("the holder's claim: status=%d body=%s", response.Code, response.Body.String())
	}

	lastSeen := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Millisecond)
	stalled.set(envoy.StateUnresponsive, lastSeen)
	for _, attempt := range []struct {
		name   string
		method string
	}{
		{name: "a claim", method: http.MethodPost},
		{name: "a release", method: http.MethodDelete},
	} {
		refused := bearerRequest(t, handler, attempt.method, "/api/v1/issues/"+key+"/claim", map[string]any{
			"actor": claimActorBody("session-two", "Second agent"),
		})
		if refused.Code != http.StatusConflict {
			t.Fatalf("%s over an unresponsive holder: status=%d body=%s, want 409",
				attempt.name, refused.Code, refused.Body.String())
		}
		body := decodeBody[struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}](t, refused)
		if body.Code != "ISSUE_CLAIMED" {
			t.Fatalf("%s: code = %q, want ISSUE_CLAIMED: %s", attempt.name, body.Code, body.Error)
		}
		for _, want := range []string{
			"is unresponsive since " + lastSeen.Format(time.RFC3339),
			"keeps the claim until " + lastSeen.Add(contracts.IssueClaimUnresponsiveGrace).Format(time.RFC3339),
		} {
			if !strings.Contains(body.Error, want) {
				t.Fatalf("%s: refusal %q, want it to carry %q", attempt.name, body.Error, want)
			}
		}
		if holder := currentHolder(t, handler, key); holder != "session-one" {
			t.Fatalf("%s: holder = %q, want the stalled session to keep its issue", attempt.name, holder)
		}
	}

	stalled.set(envoy.StateUnresponsive, time.Now().Add(-(contracts.IssueClaimUnresponsiveGrace + time.Minute)))
	taken := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-two", "Second agent"),
	})
	if taken.Code != http.StatusOK {
		t.Fatalf("a claim once the silence outlasted the grace: status=%d body=%s", taken.Code, taken.Body.String())
	}
	if holder := currentHolder(t, handler, key); holder != "session-two" {
		t.Fatalf("holder = %q, want session-two", holder)
	}
}

func TestIssueReadCarriesTheClaimHoldersStateBesideTheClaim(t *testing.T) {
	t.Parallel()
	seen := time.Now().Add(-time.Minute).UTC().Truncate(time.Millisecond)
	handler, stalled := serveStalledSession(t, seen)
	key := claimIssueKey(t, handler, "todo")
	if response := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-one", "Implementer"),
	}); response.Code != http.StatusOK {
		t.Fatalf("the holder's claim: status=%d body=%s", response.Code, response.Body.String())
	}

	live := readIssueClaimLiveness(t, handler, key)
	if live.Claim == nil || live.Claim.Actor.ID != "session-one" {
		t.Fatalf("claim = %#v, want session-one", live.Claim)
	}
	if live.HolderState == nil || *live.HolderState != "live" {
		t.Fatalf("holder_state = %v, want live", live.HolderState)
	}
	if live.LastSeen == nil || *live.LastSeen != seen.Format(time.RFC3339Nano) {
		t.Fatalf("last_seen = %v, want the holder's heartbeat %s", live.LastSeen, seen.Format(time.RFC3339Nano))
	}
	if live.TakeableAt != nil {
		t.Fatalf("takeable_at = %v for a live holder, want null", *live.TakeableAt)
	}

	stalled.set(envoy.StateUnresponsive, seen)
	stale := readIssueClaimLiveness(t, handler, key)
	if stale.HolderState == nil || *stale.HolderState != "unresponsive" {
		t.Fatalf("holder_state = %v, want unresponsive", stale.HolderState)
	}
	takeable := seen.Add(contracts.IssueClaimUnresponsiveGrace).Format(time.RFC3339Nano)
	if stale.TakeableAt == nil || *stale.TakeableAt != takeable {
		t.Fatalf("takeable_at = %v, want %s: the heartbeat plus the grace", stale.TakeableAt, takeable)
	}
}

func TestIssueReadSaysUnknownWhileAClaimWriteRefusesWithNoListener(t *testing.T) {
	t.Parallel()
	var refilling atomic.Bool
	var reachable atomic.Bool
	reachable.Store(true)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case refilling.Load():
			answerListRefilling(w, "7")
		case !reachable.Load():
			http.Error(w, "listener restarting", http.StatusServiceUnavailable)
		case r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(`[{"session_id":"session-one","title":"worker","state":"live","last_seen":1}]`))
		default:
			_, _ = w.Write([]byte(`{"session_id":"session-one","title":"worker","state":"live","last_seen":1}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	served.rosters.ttl, served.rosters.silenceTTL = 0, 0
	key := claimIssueKey(t, handler, "todo")
	if response := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-one", "Implementer"),
	}); response.Code != http.StatusOK {
		t.Fatalf("the holder's claim: status=%d body=%s", response.Code, response.Body.String())
	}

	for _, tc := range []struct {
		name  string
		apply func()
	}{
		{name: "the listener is unreachable", apply: func() { reachable.Store(false) }},
		{name: "the listener is refilling its list", apply: func() { refilling.Store(true) }},
	} {
		refilling.Store(false)
		reachable.Store(true)
		tc.apply()
		read := readIssueClaimLiveness(t, handler, key)
		if read.HolderState == nil || *read.HolderState != "unknown" {
			t.Fatalf("%s: holder_state = %v, want unknown", tc.name, read.HolderState)
		}
		if read.TakeableAt != nil || read.LastSeen != nil {
			t.Fatalf("%s: last_seen=%v takeable_at=%v, want both null when nothing was established",
				tc.name, read.LastSeen, read.TakeableAt)
		}
		refused := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
			"actor": claimActorBody("session-two", "Second agent"),
		})
		if refused.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: a claim write answered status=%d body=%s, want 503",
				tc.name, refused.Code, refused.Body.String())
		}
		if code := decodeBody[struct {
			Code string `json:"code"`
		}](t, refused).Code; code != "ENVOY_UNAVAILABLE" {
			t.Fatalf("%s: code = %q, want ENVOY_UNAVAILABLE: %s", tc.name, code, refused.Body.String())
		}
		if holder := currentHolder(t, handler, key); holder != "session-one" {
			t.Fatalf("%s: holder = %q, want the claim left alone", tc.name, holder)
		}
	}
}

func TestIssueListingCarriesAuthoritativeClaimLiveness(t *testing.T) {
	seen := time.Now().Add(-time.Minute).UTC().Truncate(time.Millisecond)
	handler, stalled := serveStalledSession(t, seen)
	key := claimIssueKey(t, handler, "todo")
	if response := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody("session-one", "Implementer"),
	}); response.Code != http.StatusOK {
		t.Fatalf("the holder's claim: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, state := range []string{envoy.StateUnresponsive, envoy.StateGone} {
		stalled.set(state, seen)
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			response := dispatchRequest(t, handler, http.MethodGet, prefix+"/issues?limit=100", nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("list issue %s: status=%d body=%s", key, response.Code, response.Body.String())
			}
			var row struct {
				Key           string              `json:"key"`
				ClaimLiveness *issueClaimLiveness `json:"claim_liveness"`
			}
			list := decodeBody[struct {
				Issues json.RawMessage `json:"issues"`
				Items  json.RawMessage `json:"items"`
			}](t, response)
			raw := list.Issues
			if len(raw) == 0 {
				raw = list.Items
			}
			var rows []json.RawMessage
			if err := json.Unmarshal(raw, &rows); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, encoded := range rows {
				if err := json.Unmarshal(encoded, &row); err != nil {
					t.Fatal(err)
				}
				if row.Key == key {
					found = true
					break
				}
			}
			if !found || row.ClaimLiveness == nil || row.ClaimLiveness.HolderState == nil || *row.ClaimLiveness.HolderState != state {
				t.Errorf("GET %s: claim liveness for %s = %+v, want %q", prefix, key, row.ClaimLiveness, state)
			}
		}
	}
}

const (
	storedClaimTitle = "title that the claim recorded"
	liveClaimTitle   = "title that the listener reports"
)

type hiddenClaimListener struct {
	mu       sync.Mutex
	sessions map[string]map[string]any
	fail     http.HandlerFunc
	onLookup func(sessionID string)
}

func (l *hiddenClaimListener) set(sessionID, state string, lastSeen time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if state == envoy.StateGone {
		delete(l.sessions, sessionID)
		return
	}
	l.sessions[sessionID] = map[string]any{
		"session_id": sessionID, "title": liveClaimTitle, "state": state, "last_seen": lastSeen.UnixMilli(),
	}
}

func (l *hiddenClaimListener) failWith(fail http.HandlerFunc) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fail = fail
}

func (l *hiddenClaimListener) atLookup(run func(sessionID string)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.onLookup = run
}

func (l *hiddenClaimListener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	sessionID, lookup := strings.CutPrefix(r.URL.Path, "/v1/registry/")
	l.mu.Lock()
	fail, onLookup := l.fail, l.onLookup
	rows := slices.Collect(maps.Values(l.sessions))
	row, held := l.sessions[sessionID]
	l.mu.Unlock()
	switch {
	case r.URL.Path == "/v1/sessions":
		_ = json.NewEncoder(w).Encode(rows)
		return
	case !lookup:
		http.NotFound(w, r)
		return
	case fail != nil:
		fail(w, r)
		return
	}
	if onLookup != nil {
		onLookup(sessionID)
	}
	if !held {
		WriteJSON(w, http.StatusNotFound, map[string]string{"error": "no live session"})
		return
	}
	_ = json.NewEncoder(w).Encode(row)
}

type hiddenClaimRig struct {
	handler    http.Handler
	database   *store.Store
	deps       Deps
	served     *server
	listener   *hiddenClaimListener
	address    string
	statements *statementCounter
	logged     *logBuffer
	key        string
	claimedAt  time.Time
	projects   map[string]string
}

func newHiddenClaimRig(t *testing.T) *hiddenClaimRig {
	t.Helper()
	rig := &hiddenClaimRig{
		listener:   &hiddenClaimListener{sessions: map[string]map[string]any{}},
		statements: &statementCounter{},
		logged:     &logBuffer{},
		claimedAt:  time.Date(2026, 12, 20, 9, 30, 0, 0, time.UTC),
		projects:   map[string]string{plannerSessionID: "VAULT", interruptTestSession: "VAULT", reviewerSessionID: "OPEN"},
	}
	upstream := httptest.NewServer(rig.listener)
	testcleanup.Add(t, upstream.Close)
	rig.address = upstream.Listener.Addr().String()
	rig.handler, rig.database, rig.deps, rig.served = newRegisteredTestServer(t, testServerOptions{
		envoyURL: upstream.URL, tracer: rig.statements, logger: slog.New(slog.NewTextHandler(rig.logged, nil)),
	})
	rig.served.rosters.ttl, rig.served.rosters.silenceTTL = 0, 0
	createPlainIssue(t, rig.handler, "VAULT")
	rig.key = createPlainIssue(t, rig.handler, "OPEN")
	seedMember(t, rig.database, rig.deps, "carol@example.com", "full", "")
	for session, project := range rig.projects {
		if settled, err := store.RecordSessionUse(t.Context(), rig.database.Pool, store.SessionUse{
			Session: session, Person: "alice", Project: project, Projects: []string{project}, Broker: true,
		}); err != nil || !settled {
			t.Fatalf("record the use of %s: settled=%t error=%v", session, settled, err)
		}
	}
	rig.listener.set(reviewerSessionID, envoy.StateLive, time.Now())
	rig.claimFor(t, plannerSessionID)
	return rig
}

// storeClaim stores the claim as a token held to the session's one recorded project writes it.
func (rig *hiddenClaimRig) storeClaim(ctx context.Context, sessionID string) error {
	return rig.storeClaimOf(ctx, model.Actor{Kind: "session", ID: sessionID, Project: new(rig.projects[sessionID])})
}

func (rig *hiddenClaimRig) storeClaimOf(ctx context.Context, holder model.Actor) error {
	holder.Origin = &model.ActorOrigin{SessionTitle: storedClaimTitle}
	actor, err := json.Marshal(holder)
	if err != nil {
		return err
	}
	_, err = rig.database.Pool.Exec(ctx, `update issues set claimed_by = $2::jsonb, claimed_at = $3 where key = $1`,
		rig.key, string(actor), rig.claimedAt)
	return err
}

func (rig *hiddenClaimRig) claimFor(t *testing.T, sessionID string) {
	t.Helper()
	if err := rig.storeClaim(t.Context(), sessionID); err != nil {
		t.Fatalf("claim %s for %s: %v", rig.key, sessionID, err)
	}
}

func (rig *hiddenClaimRig) visibilityReads(since int) int {
	rig.statements.mu.Lock()
	defer rig.statements.mu.Unlock()
	reads := 0
	for _, statement := range rig.statements.sent[since:] {
		if strings.Contains(statement.sql, access.RosterSessionsSQL) {
			reads++
		}
	}
	return reads
}

type claimRead struct {
	target   string
	liveness string
	body     string
}

func claimLivenessText(liveness model.IssueClaimLiveness, before, after time.Time) string {
	at := func(moment *time.Time) string {
		switch {
		case moment == nil:
			return "null"
		case !moment.Before(before) && !moment.After(after):
			return "now"
		}
		return moment.UTC().Format(time.RFC3339Nano)
	}
	state := "null"
	if liveness.HolderState != nil {
		state = *liveness.HolderState
	}
	return state + " " + at(liveness.LastSeen) + " " + at(liveness.TakeableAt)
}

func (rig *hiddenClaimRig) readClaim(t *testing.T, login string, takeable bool) []claimRead {
	t.Helper()
	var reads []claimRead
	read := func(target string, livenessOf func(*httptest.ResponseRecorder) *model.IssueClaimLiveness) {
		t.Helper()
		before := time.Now()
		response := dispatchRequest(t, rig.handler, http.MethodGet, target, nil, login)
		after := time.Now()
		if response.Code != http.StatusOK {
			t.Fatalf("%s reads %s: %d %s", login, target, response.Code, response.Body)
		}
		liveness := livenessOf(response)
		if liveness == nil {
			t.Fatalf("%s reads %s without the state of the claim's holder: %s", login, target, response.Body)
		}
		reads = append(reads, claimRead{target: target, liveness: claimLivenessText(*liveness, before, after), body: response.Body.String()})
	}
	listed := func(response *httptest.ResponseRecorder) *model.IssueClaimLiveness {
		rows, _ := crossRankListed(t, response)
		at := slices.IndexFunc(rows, func(row displaymodel.IssueSummary) bool { return row.Key == rig.key })
		if at < 0 {
			return nil
		}
		return rows[at].ClaimLiveness
	}
	read("/api/v1/issues/"+rig.key, func(response *httptest.ResponseRecorder) *model.IssueClaimLiveness {
		return new(decodeBody[model.IssueClaimLiveness](t, response))
	})
	read("/api/v2/issues/"+rig.key+"?include=reach", func(response *httptest.ResponseRecorder) *model.IssueClaimLiveness {
		return decodeBody[struct {
			Reach *model.IssueClaimLiveness `json:"reach"`
		}](t, response).Reach
	})
	read("/api/v1/issues?project=OPEN", listed)
	read("/api/v2/issues?project=OPEN", listed)

	const filter = "/api/v2/issues?project=OPEN&claim=takeable"
	if takeable {
		read(filter, listed)
		return reads
	}
	response := dispatchRequest(t, rig.handler, http.MethodGet, filter, nil, login)
	if rows, total := crossRankListed(t, response); len(rows) != 0 || total != 0 {
		t.Errorf("%s reads %d issues of %d on %s, want none while the holder keeps its claim: %s", login, len(rows), total, filter, response.Body)
	}
	return reads
}

func requireNoHiddenHolder(t *testing.T, what, body string, lastSeen time.Time) {
	t.Helper()
	takeableAt := lastSeen.Add(contracts.IssueClaimUnresponsiveGrace)
	for _, text := range []string{
		plannerSessionID, interruptTestSession, storedClaimTitle, liveClaimTitle,
		lastSeen.Format("2006-01-02T15:04:05"), takeableAt.Format("2006-01-02T15:04:05"),
	} {
		if strings.Contains(body, text) {
			t.Errorf("%s names %q of a hidden holder: %s", what, text, body)
		}
	}
}

func requireClaimActor(t *testing.T, what string, refusal claimRefusalBody, hidden bool) {
	t.Helper()
	var claim struct {
		Actor json.RawMessage `json:"actor"`
		At    time.Time       `json:"at"`
	}
	if err := json.Unmarshal(refusal.Claim, &claim); err != nil {
		t.Fatalf("decode the claim of %s: %v: %s", what, err, refusal.Claim)
	}
	if hidden && string(claim.Actor) != `{"kind":"system","id":"dispatch"}` {
		t.Errorf("%s names the actor %s of a hidden holder's claim, want the system actor", what, claim.Actor)
	}
	if !hidden && !bytes.Contains(claim.Actor, []byte(plannerSessionID)) {
		t.Errorf("%s changed the claim's actor: %s", what, claim.Actor)
	}
	if claim.At.IsZero() {
		t.Errorf("%s does not say when the issue was claimed: %s", what, refusal.Claim)
	}
}

type claimRefusalBody struct {
	Claim json.RawMessage `json:"claim"`
	Code  string          `json:"code"`
	Error string          `json:"error"`
}

func TestAClaimHeldByAHiddenSessionSaysOnlyWhetherItCanBeTaken(t *testing.T) {
	t.Parallel()
	rig := newHiddenClaimRig(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	recent, stale := now.Add(-10*time.Minute), now.Add(-30*time.Minute)
	grace := contracts.IssueClaimUnresponsiveGrace
	states := []struct {
		name, state  string
		lastSeen     time.Time
		takeable     bool
		seen, hidden string
	}{
		{
			name: "live", state: envoy.StateLive, lastSeen: recent,
			seen: "live " + recent.Format(time.RFC3339Nano) + " null", hidden: "unknown null null",
		},
		{
			name: "unresponsive within the grace", state: envoy.StateUnresponsive, lastSeen: recent,
			seen:   "unresponsive " + recent.Format(time.RFC3339Nano) + " " + recent.Add(grace).Format(time.RFC3339Nano),
			hidden: "unknown null null",
		},
		{
			name: "unresponsive past the grace", state: envoy.StateUnresponsive, lastSeen: stale, takeable: true,
			seen:   "unresponsive " + stale.Format(time.RFC3339Nano) + " " + stale.Add(grace).Format(time.RFC3339Nano),
			hidden: "gone null now",
		},
		{name: "gone", state: envoy.StateGone, lastSeen: stale, takeable: true, seen: "gone null now", hidden: "gone null now"},
	}
	check := func(t *testing.T, private bool) {
		t.Helper()
		refusals := map[string]string{}
		for _, state := range states {
			rig.listener.set(plannerSessionID, state.state, state.lastSeen)
			for _, login := range []string{"alice", "carol@example.com"} {
				hides := private && login != "alice"
				want, wantReads := state.seen, 0
				if hides {
					want = state.hidden
				}
				if private {
					wantReads = 5
				}
				rig.claimFor(t, plannerSessionID)
				since := rig.statements.mark()
				reads := rig.readClaim(t, login, state.takeable)
				if private && !hides {
					// An answer that still names the holder is judged once more where it is written.
					wantReads += len(reads)
				}
				for _, read := range reads {
					if read.liveness != want {
						t.Errorf("%s reads a holder that is %s on %s as %q, want %q", login, state.name, read.target, read.liveness, want)
					}
					if hides {
						requireNoHiddenHolder(t, login+"'s read of "+read.target, read.body, state.lastSeen)
					}
				}
				if got := rig.visibilityReads(since); got != wantReads {
					t.Errorf("%s's 5 reads of a holder that is %s sent %d statements for the sessions they see, want %d", login, state.name, got, wantReads)
				}

				for method, target := range map[string]string{
					http.MethodPost: "/api/v1/issues/" + rig.key + "/claim",
					http.MethodPut:  "/api/v2/issues/" + rig.key + "/claim",
				} {
					what := login + "'s " + method + " over a holder that is " + state.name
					rig.claimFor(t, plannerSessionID)
					since := rig.statements.mark()
					response := dispatchRequest(t, rig.handler, method, target, map[string]any{}, login)
					wantReads := 0
					if private && state.state != envoy.StateGone {
						wantReads = 1
					}
					if got := rig.visibilityReads(since); got != wantReads {
						t.Errorf("%s sent %d statements for the sessions they see, want %d", what, got, wantReads)
					}
					if hides {
						requireNoHiddenHolder(t, what, response.Body.String(), state.lastSeen)
					}
					if state.takeable {
						if response.Code != http.StatusOK {
							t.Fatalf("%s: %d %s, want the claim taken", what, response.Code, response.Body)
						}
						if holder := currentHolder(t, rig.handler, rig.key); holder != login {
							t.Fatalf("%s left the claim with %q", what, holder)
						}
						continue
					}
					refusal := decodeBody[claimRefusalBody](t, response)
					if response.Code != http.StatusConflict || refusal.Code != "ISSUE_CLAIMED" {
						t.Fatalf("%s: %d %s, want 409 ISSUE_CLAIMED", what, response.Code, response.Body)
					}
					requireClaimActor(t, what, refusal, hides)
					if !strings.Contains(refusal.Error, rig.claimedAt.Format(time.RFC3339)) || !strings.Contains(refusal.Error, "force the claim") {
						t.Errorf("%s says neither when the issue was claimed nor what a person can do: %q", what, refusal.Error)
					}
					if hides {
						if earlier, refused := refusals[method]; refused && earlier != refusal.Error {
							t.Errorf("%s tells one hidden state from another: %q, and before %q", what, refusal.Error, earlier)
						}
						refusals[method] = refusal.Error
						continue
					}
					wanted := []string{plannerSessionID, liveClaimTitle}
					if state.state == envoy.StateUnresponsive {
						wanted = append(wanted, state.lastSeen.Format(time.RFC3339), state.lastSeen.Add(grace).Format(time.RFC3339))
					}
					for _, text := range wanted {
						if !strings.Contains(refusal.Error, text) {
							t.Errorf("%s lacks %q of a holder they see: %q", what, text, refusal.Error)
						}
					}
				}
			}
			if state.takeable {
				continue
			}
			rig.claimFor(t, plannerSessionID)
			for _, version := range []string{"v1", "v2"} {
				what := "an agent's " + version + " release over a holder that is " + state.name
				response := bearerRequest(t, rig.handler, http.MethodDelete, "/api/"+version+"/issues/"+rig.key+"/claim", map[string]any{
					"actor": claimActorBody("session-two", "Second agent"),
				})
				refusal := decodeBody[claimRefusalBody](t, response)
				if response.Code != http.StatusConflict || refusal.Code != "ISSUE_CLAIMED" || strings.Contains(refusal.Error, "force") {
					t.Fatalf("%s: %d %s, want 409 ISSUE_CLAIMED that offers no force", what, response.Code, response.Body)
				}
				requireClaimActor(t, what, refusal, private)
				if private {
					requireNoHiddenHolder(t, what, response.Body.String(), state.lastSeen)
				} else if !strings.Contains(refusal.Error, plannerSessionID) || !strings.Contains(refusal.Error, liveClaimTitle) {
					t.Errorf("%s does not name the holder it sees: %q", what, refusal.Error)
				}
			}
		}
	}
	t.Run("nothing private", func(t *testing.T) { check(t, false) })
	makeMessageProjectPrivate(t, rig.deps)
	t.Run("the holder's project private", func(t *testing.T) { check(t, true) })
	t.Run("the holder's project private and absent from the claim", func(t *testing.T) {
		rig.listener.set(plannerSessionID, envoy.StateLive, recent)
		if err := rig.storeClaimOf(t.Context(), model.Actor{Kind: "session", ID: plannerSessionID}); err != nil {
			t.Fatal(err)
		}
		for login, hidden := range map[string]bool{"alice": false, "carol@example.com": true} {
			for _, read := range rig.readClaim(t, login, false) {
				what := login + "'s read of " + read.target
				if hidden {
					requireNoHiddenHolder(t, what, read.body, recent)
				} else if !strings.Contains(read.body, plannerSessionID) {
					t.Errorf("%s names no holder, whom they see: %s", what, read.body)
				}
			}
		}
		for login, hidden := range map[string]bool{"alice": false, "carol@example.com": true} {
			what := login + "'s claim over a holder whose actor names no project"
			response := dispatchRequest(t, rig.handler, http.MethodPut, "/api/v2/issues/"+rig.key+"/claim", map[string]any{}, login)
			refusal := decodeBody[claimRefusalBody](t, response)
			if response.Code != http.StatusConflict || refusal.Code != "ISSUE_CLAIMED" {
				t.Fatalf("%s: %d %s, want 409 ISSUE_CLAIMED", what, response.Code, response.Body)
			}
			requireClaimActor(t, what, refusal, hidden)
			if hidden {
				requireNoHiddenHolder(t, what, response.Body.String(), recent)
			}
		}
	})
}

// claimHolders are those whom an answer names as a claim's holder, at any depth: each claim's actor, whoever wrote an
// issue.claimed event, and each claimant of an ask's thread.
func claimHolders(t *testing.T, body []byte) []string {
	t.Helper()
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	var holders []string
	name := func(actor any) {
		named, _ := actor.(map[string]any)
		holders = append(holders, fmt.Sprintf("%v %v", named["kind"], named["id"]))
	}
	var visit func(any)
	visit = func(value any) {
		switch value := value.(type) {
		case []any:
			for _, item := range value {
				visit(item)
			}
		case map[string]any:
			for _, member := range []string{"claim", "previous_claim"} {
				if claim, held := value[member].(map[string]any); held {
					name(claim["actor"])
				}
			}
			if value["type"] == "issue.claimed" {
				name(value["actor"])
			}
			if claimant, held := value["claimant"]; held {
				holders = append(holders, fmt.Sprintf("claimant %v", claimant))
			}
			for _, member := range value {
				visit(member)
			}
		}
	}
	visit(answer)
	return holders
}

func TestAClaimWithoutAProjectHidesItsHolderInEveryRead(t *testing.T) {
	t.Parallel()
	rig := newHiddenClaimRig(t)
	rig.listener.set(plannerSessionID, envoy.StateLive, time.Now())
	child := createdIssue(t, "file the claimed child", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "OPEN", "title": "A claimed child", "parent": rig.key, "force": true,
	}, "alice")).Key
	ask := openAskAs(t, rig.handler, child, "session-asker", "Which build?")
	requireTaken(t, "the holder's claim", bearerRequest(t, rig.handler, http.MethodPut, "/api/v2/issues/"+child+"/claim", map[string]any{
		"actor": claimActorBody(plannerSessionID, storedClaimTitle),
	}), http.StatusOK)
	var unplaced bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select not (claimed_by ? 'project') from issues where key = $1`, child).Scan(&unplaced); err != nil {
		t.Fatal(err)
	}
	if !unplaced {
		t.Fatal("the claim names its holder's project, so the rule by the actor's project would hide it")
	}
	makeMessageProjectPrivate(t, rig.deps)

	for _, path := range []string{
		"/api/v1/issues/" + child, "/api/v2/issues/" + child, "/api/v1/issues?project=OPEN", "/api/v2/issues?project=OPEN",
		"/api/v1/issues/" + rig.key, "/api/v2/issues/" + rig.key + "?include=children",
		"/api/v1/asks/" + ask, "/api/v2/asks/" + ask + "?include=thread", "/api/v1/inbox", "/api/v2/asks?include=thread",
		"/api/v1/issues/" + child + "/events?limit=200", "/api/v2/issues/" + child + "/events?limit=200",
		"/api/v1/events/log?after=0&limit=200", "/api/v2/events?after=0&limit=200",
	} {
		for login, wants := range map[string][]string{
			"alice":             {"session " + plannerSessionID, "claimant " + plannerSessionID},
			"carol@example.com": {"system dispatch", "claimant <nil>"},
		} {
			t.Run(login+path, func(t *testing.T) {
				holders := awaitHorizonRead(t, rig.database, path, func() []string {
					response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
					requireTaken(t, path+" as "+login, response, http.StatusOK)
					return claimHolders(t, response.Body.Bytes())
				}, func(holders []string) bool { return len(holders) > 0 }, func(holders []string) string { return fmt.Sprint(holders) })
				for _, holder := range holders {
					if !slices.Contains(wants, holder) {
						t.Errorf("%s reads the holder %q on %s, want one of %q", login, holder, path, wants)
					}
				}
			})
		}
	}
}

func TestGoingShowsAHiddenHolderAsTheSystemActor(t *testing.T) {
	t.Parallel()
	rig := newHiddenClaimRig(t)
	if err := rig.storeClaimOf(t.Context(), model.Actor{Kind: "session", ID: plannerSessionID}); err != nil {
		t.Fatal(err)
	}
	makeMessageProjectPrivate(t, rig.deps)
	holder := goingplan.Holder{Kind: "session", ID: plannerSessionID}
	for login, want := range map[string]goingplan.Holder{
		"alice": holder, "carol@example.com": {Kind: "system", ID: "dispatch"},
	} {
		t.Run(login, func(t *testing.T) {
			reader, err := rig.served.goingPlanReader(t.Context(), rig.database.Pool, model.BrowserActor(login))
			if err != nil {
				t.Fatal(err)
			}
			requireHolder := func(what string, shown goingplan.Observation) {
				t.Helper()
				if shown.Claim == nil || *shown.Claim != want {
					t.Errorf("%s names the holder %+v, want %+v", what, shown.Claim, want)
				}
				if slices.Contains(shown.Fields, "claim") && !goingplan.SameValue(shown.Before, goingValue(want)) {
					t.Errorf("%s says that the claim was %s, want %+v", what, shown.Before, want)
				}
			}
			claim := goingValue(map[string]string{"issue": rig.key})
			for tool, arguments := range map[string]json.RawMessage{
				"dispatch_claim": claim, "dispatch_issue_update": goingValue(map[string]string{"issue": rig.key, "title": "Renamed"}),
			} {
				shown, err := reader.Observe(t.Context(), agentwire.PlanChange{Tool: tool, Arguments: arguments})
				if err != nil {
					t.Fatalf("observe %s: %v", tool, err)
				}
				requireHolder("a new row of "+tool, shown)
			}
			stored := goingplan.Row{Tool: "dispatch_claim", Arguments: claim, Observation: goingplan.Observation{
				Item: rig.key, Issue: rig.key, Fields: []string{"claim"}, Before: goingValue(holder), After: goingValue(nil), Claim: &holder,
			}}
			if err := reader.releaseRow(t.Context(), &stored); err != nil {
				t.Fatalf("release a stored row: %v", err)
			}
			requireHolder("a stored row", stored.Observation)

			hit := going.Hit{Kind: "issue", ID: rig.key}
			texts, _, err := goingItemTextProtected(t.Context(), rig.database.Pool, reader.viewer, []going.Hit{hit}, contracts.GoingHitRuneMax)
			if err != nil {
				t.Fatal(err)
			}
			if fields := texts[hit.Key()].Fields; !strings.Contains(fields, "claimed by: "+want.Kind+" "+want.ID+";") {
				t.Errorf("the issue's text reads %q, want it claimed by %+v", fields, want)
			}
		})
	}
}

func TestARepeatedClaimRefusalHidesAHolderHiddenSinceTheFirst(t *testing.T) {
	t.Parallel()
	for version, method := range map[string]string{"v1": http.MethodPost, "v2": http.MethodPut} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newHiddenClaimRig(t)
			lastSeen := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Millisecond)
			rig.listener.set(plannerSessionID, envoy.StateUnresponsive, lastSeen)
			rig.listener.set(interruptTestSession, envoy.StateLive, lastSeen)
			target := "/api/" + version + "/issues/" + rig.key + "/claim"
			claim := func(login string) func(string) *httptest.ResponseRecorder {
				return func(key string) *httptest.ResponseRecorder {
					return keyedRequest(t, rig.handler, method, target, map[string]any{}, login, key)
				}
			}
			contend := func(login string) func(string) *httptest.ResponseRecorder {
				return func(key string) *httptest.ResponseRecorder {
					rig.listener.atLookup(func(sessionID string) {
						next := plannerSessionID
						if sessionID == plannerSessionID {
							next = interruptTestSession
						}
						if err := rig.storeClaim(context.Background(), next); err != nil {
							t.Errorf("move the claim to %s: %v", next, err)
						}
					})
					defer rig.listener.atLookup(nil)
					return claim(login)(key)
				}
			}
			release := func(key string) *httptest.ResponseRecorder {
				request := newDispatchRequest(t, http.MethodDelete, target, map[string]any{
					"actor": claimActorBody("session-two", "Second agent"),
				}, "")
				request.Header.Set("Authorization", "Bearer agent-token")
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				response := httptest.NewRecorder()
				rig.handler.ServeHTTP(response, request)
				return response
			}
			type keptRefusal struct {
				name, code string
				send       func(key string) *httptest.ResponseRecorder
				key, body  string
			}
			byAlice := &keptRefusal{name: "alice's refused claim", code: "ISSUE_CLAIMED", send: claim("alice")}
			byCarol := &keptRefusal{name: "carol's refused claim", code: "ISSUE_CLAIMED", send: claim("carol@example.com")}
			contended := &keptRefusal{name: "carol's contended claim", code: "CLAIM_CONTENDED", send: contend("carol@example.com")}
			byAgent := &keptRefusal{name: "an agent's refused release", code: "ISSUE_CLAIMED", send: release}
			kept := []*keptRefusal{byAlice, byCarol, contended}
			if version == "v2" {
				kept = append(kept, byAgent)
			}
			for _, refusal := range kept {
				refusal.key = "claim-" + uuid.NewString()
				first := refusal.send(refusal.key)
				refusal.body = first.Body.String()
				answer := decodeBody[claimRefusalBody](t, first)
				if first.Code != http.StatusConflict || answer.Code != refusal.code || replayed(first) ||
					!strings.Contains(answer.Error, plannerSessionID) {
					t.Fatalf("%s: %d %s, want a first 409 %s that names the holder", refusal.name, first.Code, first.Body, refusal.code)
				}
			}
			repeat := func(refusal *keptRefusal) *httptest.ResponseRecorder {
				t.Helper()
				again := refusal.send(refusal.key)
				if again.Code != http.StatusConflict || !replayed(again) {
					t.Fatalf("%s sent again: %d %s replayed=%t, want the stored 409", refusal.name, again.Code, again.Body, replayed(again))
				}
				return again
			}
			requireStored := func(when string, refusals ...*keptRefusal) {
				t.Helper()
				for _, refusal := range refusals {
					if again := repeat(refusal); again.Body.String() != refusal.body {
						t.Errorf("%s sent again %s: %s, want the stored %s", refusal.name, when, again.Body, refusal.body)
					}
				}
			}
			requireHidden := func(refusals ...*keptRefusal) {
				t.Helper()
				for _, refusal := range refusals {
					again := repeat(refusal)
					requireNoHiddenHolder(t, refusal.name+" sent again", again.Body.String(), lastSeen)
					if want := withheldAnswer(refusal.code); again.Body.String() != want {
						t.Errorf("%s sent again: %s, want %s", refusal.name, again.Body, want)
					}
				}
			}

			since := rig.statements.mark()
			requireStored("with nothing private", kept...)
			if got := rig.visibilityReads(since); got != 0 {
				t.Errorf("the repeats with nothing private sent %d statements for the sessions their callers see, want none", got)
			}

			makeMessageProjectPrivate(t, rig.deps)
			seedMember(t, rig.database, rig.deps, "carol@example.com", "full", "VAULT")
			requireStored("by a member of the holder's project", byAlice, byCarol, contended)
			if version == "v2" {
				requireHidden(byAgent)
			}

			accessWrite(t, rig.database, "take carol off VAULT", func(tx pgx.Tx) error {
				_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, "VAULT", access.PrincipalPerson, "carol@example.com", model.BrowserActor("alice"))
				return err
			})
			requireHidden(byCarol, contended)
			requireStored("by a member who stayed", byAlice)
		})
	}
}

func TestAnUnreadHiddenHolderIsNamedOnlyInTheLog(t *testing.T) {
	t.Parallel()
	rig := newHiddenClaimRig(t)
	makeMessageProjectPrivate(t, rig.deps)
	route := "/v1/registry/" + plannerSessionID
	requireUnnamed := func(what, text string) {
		t.Helper()
		for _, private := range []string{plannerSessionID, storedClaimTitle, "/v1/registry/", rig.address} {
			if strings.Contains(text, private) {
				t.Errorf("%s names %q of a hidden holder: %q", what, private, text)
			}
		}
	}
	for name, fail := range map[string]http.HandlerFunc{
		"the listener refuses": func(w http.ResponseWriter, _ *http.Request) {
			WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "the message bus did not answer"})
		},
		"the connection drops": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
	} {
		rig.listener.failWith(fail)
		claim := func(login string) string {
			t.Helper()
			response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.key+"/claim", map[string]any{}, login)
			refusal := decodeBody[claimRefusalBody](t, response)
			if response.Code != http.StatusServiceUnavailable || refusal.Code != "ENVOY_UNAVAILABLE" {
				t.Fatalf("%s claims while %s: %d %s, want 503 ENVOY_UNAVAILABLE", login, name, response.Code, response.Body)
			}
			return refusal.Error
		}
		if text := claim("alice"); !strings.Contains(text, route) {
			t.Errorf("a member of the holder's project reads %q while %s, want the listener's failure", text, name)
		}
		before := rig.logged.Len()
		requireUnnamed("an outsider's claim while "+name, claim("carol@example.com"))
		if logged := rig.logged.String()[before:]; !strings.Contains(logged, route) {
			t.Errorf("the log lacks the detail that the outsider's answer leaves out while %s: %s", name, logged)
		}
	}

	run := e4StartRun(t, rig.handler, rig.database, "carol@example.com")
	client, call := e4Lease(t, rig.served, run)
	arguments, err := json.Marshal(map[string]string{"issue": rig.key})
	if err != nil {
		t.Fatal(err)
	}
	call.Proposal = &agentwire.PlanProposal{Summary: "Claim the issue", Changes: []agentwire.PlanChange{
		{Tool: "dispatch_claim", Arguments: arguments},
	}}
	plan := func() string {
		t.Helper()
		_, err := client.Call(t.Context(), call)
		var refusal *agentwire.Error
		if !errors.As(err, &refusal) || refusal.Code != agentwire.CodeCallFailed {
			t.Fatalf("plan a claim while the listener fails: %v, want %s", err, agentwire.CodeCallFailed)
		}
		call.Step++
		return refusal.Message
	}
	requireUnnamed("an outsider's plan", plan())
	seedMember(t, rig.database, rig.deps, "carol@example.com", "full", "VAULT")
	if text := plan(); !strings.Contains(text, route) {
		t.Errorf("a plan of a member of the holder's project reads %q, want the listener's failure", text)
	}

	unconfigured := directServer(Deps{Store: rig.database, Logger: slog.New(slog.NewTextHandler(rig.logged, nil))})
	holder := model.IssueClaim{At: rig.claimedAt, Actor: model.Actor{
		Kind: "session", ID: plannerSessionID, Origin: &model.ActorOrigin{SessionTitle: storedClaimTitle},
	}}
	for login, named := range map[string]bool{"alice": true, "bob": false} {
		viewer, err := access.Resolve(t.Context(), rig.database.Pool, model.BrowserActor(login))
		if err != nil {
			t.Fatalf("resolve what %s sees: %v", login, err)
		}
		_, err = unconfigured.fetchHolderLiveness(t.Context(), rig.database.Pool, viewer, holder)
		switch {
		case err == nil:
			t.Errorf("%s judges a holder with no listener configured, want a refusal", login)
		case !named:
			requireUnnamed(login+"'s refusal with no listener configured", err.Error())
		case !strings.Contains(err.Error(), plannerSessionID) || !strings.Contains(err.Error(), storedClaimTitle):
			t.Errorf("%s's refusal with no listener configured does not name the holder they see: %v", login, err)
		}
	}
}
