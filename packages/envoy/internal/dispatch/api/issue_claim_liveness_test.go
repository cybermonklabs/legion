package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	// The holder's live title is a current field; a roster that does not list the holder cannot
	// show it to this caller, so the refusal names the holder alone.
	if !strings.Contains(body.Error, "session session-one") || strings.Contains(body.Error, "worker session-one") {
		t.Fatalf("the refusal must name the holder and no current field the roster does not list: %q", body.Error)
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

// A replica that is behind can answer a mark read with a 404 or an older end while the mark
// stands on the leader. Only the display read may take that answer; the claim takes the leader's.
func TestASuspendedSessionKeepsItsIssueClaimUntilTheLeaderShowsItsMarkEnded(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/sessions" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		http.NotFound(w, r)
	}))
	testcleanup.Add(t, listener.Close)
	marks := &testSessionMarks{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	claim := func(key, sid string) *httptest.ResponseRecorder {
		return bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
			"actor": claimActorBody(sid, sid),
		})
	}
	held := claimIssueKey(t, handler, "todo")
	if response := claim(held, "session-one"); response.Code != http.StatusOK {
		t.Fatalf("the holder's first claim: %d %s", response.Code, response.Body.String())
	}
	if response := claim(held, "session-two"); response.Code != http.StatusOK ||
		currentHolder(t, handler, held) != "session-two" {
		t.Fatalf("registration-only control did not take the gone holder's claim: %d %s", response.Code, response.Body.String())
	}
	served.deps.SessionSuspension = marks.display()
	served.deps.LeaderSuspension = marks.leader()
	marks.set(map[string]bool{}, map[string]bool{"session-two": true}, nil)
	if response := claim(held, "session-three"); response.Code != http.StatusConflict ||
		currentHolder(t, handler, held) != "session-two" {
		t.Fatalf("a replica's stale absence freed a claim whose mark stands on the leader: %d %s", response.Code, response.Body.String())
	}
	if reads := marks.leaderReads(); !slices.Equal(reads, []string{"session-two"}) {
		t.Errorf("leader mark reads = %v, want one of the claim holder", reads)
	}
	for _, unreadable := range []error{
		errors.New("session mark has an unreadable state"),
		&bus.UnreadableSubjectError{Stream: "KV_envoy_session_marks", Subject: "$KV.envoy_session_marks.mark.session-two"},
	} {
		marks.set(map[string]bool{"session-two": true}, map[string]bool{}, unreadable)
		if response := claim(held, "session-three"); response.Code != http.StatusServiceUnavailable ||
			currentHolder(t, handler, held) != "session-two" {
			t.Fatalf("a leader answer the claim cannot trust (%v) freed the claim: %d %s", unreadable, response.Code, response.Body.String())
		}
	}
	marks.set(map[string]bool{"session-two": true}, map[string]bool{}, nil)
	if response := claim(held, "session-three"); response.Code != http.StatusOK ||
		currentHolder(t, handler, held) != "session-three" {
		t.Fatalf("the leader's ended mark still protects the old claim: %d %s", response.Code, response.Body.String())
	}
}

// The leader's mark read guards every write that would free the claim of a holder that is not
// live, whatever the listener's list or the display read says of that holder.
func TestEveryClaimWriteOverAHolderThatIsNotLiveAsksTheLeaderForItsMark(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		state string
	}{
		{"a holder the listener does not list", envoy.StateGone},
		{"a holder the listener lists unresponsive past the grace", envoy.StateUnresponsive},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stalled := &stalledListener{state: envoy.StateLive, lastSeen: time.Now()}
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				holder := stalled.row()
				listed := holder["state"] != envoy.StateGone
				switch {
				case r.URL.Path == "/v1/sessions":
					rows := []map[string]any{}
					if listed {
						rows = append(rows, holder)
					}
					_ = json.NewEncoder(w).Encode(rows)
				case r.URL.Path == "/v1/registry/session-one" && listed:
					_ = json.NewEncoder(w).Encode(holder)
				default:
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":"no live session"}`))
				}
			}))
			testcleanup.Add(t, listener.Close)
			marks := &testSessionMarks{}
			handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, leaderMarks: marks})
			served.rosters.ttl, served.rosters.silenceTTL = 0, 0
			key := claimIssueKey(t, handler, "todo")
			if response := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
				"actor": claimActorBody("session-one", "Holder"),
			}); response.Code != http.StatusOK {
				t.Fatalf("the holder's claim: %d %s", response.Code, response.Body.String())
			}
			stalled.set(row.state, time.Now().Add(-(contracts.IssueClaimUnresponsiveGrace + time.Minute)))
			marks.set(map[string]bool{}, map[string]bool{"session-one": true}, nil)
			for _, method := range []string{http.MethodPost, http.MethodDelete} {
				refused := bearerRequest(t, handler, method, "/api/v1/issues/"+key+"/claim", map[string]any{
					"actor": claimActorBody("session-two", "Contender"),
				})
				if refused.Code != http.StatusConflict || currentHolder(t, handler, key) != "session-one" {
					t.Fatalf("%s over a holder whose mark stands at the leader: %d %s; want 409 and the claim kept", method, refused.Code, refused.Body.String())
				}
			}
			if reads := marks.leaderReads(); !slices.Equal(reads, []string{"session-one", "session-one"}) {
				t.Errorf("leader mark reads = %v, want one for each write", reads)
			}
			marks.set(map[string]bool{}, map[string]bool{}, nil)
			if taken := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
				"actor": claimActorBody("session-two", "Contender"),
			}); taken.Code != http.StatusOK || currentHolder(t, handler, key) != "session-two" {
				t.Fatalf("with no mark at the leader the claim stays held: %d %s", taken.Code, taken.Body.String())
			}
		})
	}
}

// The leader-read grant, not the display switch, decides whether a claim write over a holder that
// is not live reads its mark at the leader, on a take and on a release alike. Without the grant,
// the switch on answers 503, and the switch off leaves claims as they were before marks.
func TestTheLeaderReadGrantGuardsClaimWritesWhateverTheDisplaySwitch(t *testing.T) {
	t.Parallel()
	unreadable := &bus.UnreadableSubjectError{Stream: "KV_envoy_session_marks", Subject: "$KV.envoy_session_marks.mark.session-one"}
	for _, row := range []struct {
		name      string
		grant     bool
		display   bool
		atLeader  bool
		leaderErr error
		status    int
		reads     int
	}{
		{"grant on, switch off: a standing mark at the leader keeps the claim", true, false, true, nil, http.StatusConflict, 1},
		{"grant on, switch on: a replica behind the leader keeps the claim", true, true, true, nil, http.StatusConflict, 1},
		{"grant on, switch off: a listed mark the leader cannot read frees nothing", true, false, false, unreadable, http.StatusServiceUnavailable, 1},
		{"grant on, switch off: no mark at the leader frees the claim", true, false, false, nil, http.StatusOK, 1},
		{"grant off, switch off: claims behave as before marks", false, false, true, nil, http.StatusOK, 0},
		{"grant off, switch on: the write answers 503", false, true, true, nil, http.StatusServiceUnavailable, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, write := range []struct {
				method string
				freed  string
			}{
				{http.MethodPost, "session-two"},
				{http.MethodDelete, ""},
			} {
				t.Run(write.method, func(t *testing.T) {
					t.Parallel()
					listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.URL.Path == "/v1/sessions" {
							_, _ = w.Write([]byte(`[]`))
							return
						}
						http.NotFound(w, r)
					}))
					testcleanup.Add(t, listener.Close)
					marks := &testSessionMarks{}
					marks.set(map[string]bool{}, map[string]bool{"session-one": row.atLeader}, row.leaderErr)
					options := testServerOptions{envoyURL: listener.URL}
					if row.grant {
						options.leaderMarks = marks
					}
					if row.display {
						options.sessionMarks = marks
					}
					handler, _, _, _ := newRegisteredTestServer(t, options)
					key := claimIssueKey(t, handler, "todo")
					if response := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
						"actor": claimActorBody("session-one", "Holder"),
					}); response.Code != http.StatusOK {
						t.Fatalf("the holder's claim: %d %s", response.Code, response.Body.String())
					}
					written := bearerRequest(t, handler, write.method, "/api/v1/issues/"+key+"/claim", map[string]any{
						"actor": claimActorBody("session-two", "Contender"),
					})
					want := "session-one"
					if row.status == http.StatusOK {
						want = write.freed
					}
					if written.Code != row.status || currentHolder(t, handler, key) != want {
						t.Fatalf("a %s over a holder the listener does not list: %d %s; want %d and holder %q", write.method, written.Code, written.Body.String(), row.status, want)
					}
					if reads := marks.leaderReads(); len(reads) != row.reads {
						t.Errorf("leader mark reads = %v, want %d", reads, row.reads)
					}
				})
			}
		})
	}
}

// testSessionMarks answers the two mark reads apart, as a replica behind its leader does.
type testSessionMarks struct {
	mu        sync.Mutex
	replica   map[string]bool
	atLeader  map[string]bool
	leaderErr error
	leaders   []string
	markedAt  string
}

func (m *testSessionMarks) set(replica, atLeader map[string]bool, leaderErr error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.replica, m.atLeader, m.leaderErr = replica, atLeader, leaderErr
}

func (m *testSessionMarks) leaderReads() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.leaders)
}

func (m *testSessionMarks) display() func(context.Context, string) (bool, string, error) {
	if m == nil {
		return nil
	}
	return func(_ context.Context, id string) (bool, string, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.replica[id] {
			return true, m.markedAt, nil
		}
		return false, "", nil
	}
}

func (m *testSessionMarks) leader() func(context.Context, string) (bool, error) {
	if m == nil {
		return nil
	}
	return func(_ context.Context, id string) (bool, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.leaders = append(m.leaders, id)
		return m.atLeader[id], m.leaderErr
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
