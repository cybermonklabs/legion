package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// heldAnswerTo is what the answer hold (holdAnswers) writes login, whose viewer the gate carried
// on ctx, for the answer write makes: the tour's own server, the request read as the gate leaves it.
func heldAnswerTo(t *testing.T, tour *routeTour, login string, ctx context.Context, write http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	viewer, err := access.Resolve(context.Background(), tour.database.Pool, model.BrowserActor(login))
	if err != nil {
		t.Fatalf("resolve %s's viewer: %v", login, err)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v2/handoffs/x", nil).WithContext(context.WithValue(ctx, viewerKey{}, viewer))
	recorder := httptest.NewRecorder()
	tour.served.holdAnswers(write)(recorder, request)
	return recorder
}

// TestTheAnswerHoldAnswersNoNameItCouldNotHold: an answer naming HIDDEN's session in every shape
// the hold reads - an actor and its origin, a deleter, a person's act and its proof, an actor's
// project, a bare string, a route target, an element of a list and a key of a map - is written to
// sightControl whole, and to sightOutsider with each held: the session's actors with no id and no
// origin, the act with no session and no proof, the project left out, the string and the target
// "", the element and the member left out, and what names no session it knows - a session no
// record holds, a uuid of another row - as it was. A body that is no JSON, and one whose read of
// what sightOutsider sees fails, are answered the server's error, never the body unheld; an answer
// that is no JSON passes as it was written.
//
// Control: make holdAnswers hand next the writer unwrapped for every caller: the answer to
// sightOutsider names HIDDEN's session, and the malformed and the failed reads answer 200.
func TestTheAnswerHoldAnswersNoNameItCouldNotHold(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	hidden, other := sightHidden, uuid.NewString()
	session := model.Actor{Kind: "session", ID: f.hiddenSession, Origin: &model.ActorOrigin{SessionTitle: "HIDDEN's work"}}
	body := struct {
		Author  model.Actor    `json:"author"`
		Deleter *model.Actor   `json:"deleter"`
		Person  model.Actor    `json:"person"`
		Scoped  model.Actor    `json:"scoped"`
		Session string         `json:"recorder"`
		Route   string         `json:"route"`
		Listed  []string       `json:"listed"`
		Titles  map[string]int `json:"titles"`
		Other   string         `json:"other"`
	}{
		Author: session, Deleter: &session,
		Person:  model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{Session: f.hiddenSession, SessionProven: true}},
		Scoped:  model.Actor{Kind: "user", ID: "alice", Project: &hidden},
		Session: f.hiddenSession, Route: sessionTargetPrefix + f.hiddenSession,
		Listed: []string{f.hiddenSession, "a-session-no-record-holds"},
		Titles: map[string]int{f.hiddenSession: 1, "a-session-no-record-holds": 2},
		Other:  other,
	}
	writeBody := func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, http.StatusOK, body) }
	project := `"project":"` + sightHidden + `"`

	whole := heldAnswerTo(t, tour, sightControl, context.Background(), writeBody)
	if got := whole.Body.String(); whole.Code != http.StatusOK || strings.Count(got, f.hiddenSession) != 7 || !strings.Contains(got, project) ||
		!strings.Contains(got, "HIDDEN's work") {
		t.Errorf("the answer to %s: %d %s, want it whole: HIDDEN's session seven times, its title, and HIDDEN as a project", sightControl, whole.Code, got)
	}
	held := heldAnswerTo(t, tour, sightOutsider, context.Background(), writeBody)
	got := held.Body.String()
	if held.Code != http.StatusOK || strings.Contains(got, f.hiddenSession) || strings.Contains(got, project) || strings.Contains(got, "HIDDEN's work") {
		t.Errorf("the answer to %s: %d %s, want no name of HIDDEN's session, its title or HIDDEN as a project", sightOutsider, held.Code, got)
	}
	for _, kept := range []string{
		`"author":{"kind":"session","id":""}`, `"deleter":{"kind":"session","id":""}`,
		`"person":{"kind":"user","id":"alice","act":{"session":""}}`, `"scoped":{"kind":"user","id":"alice"}`,
		`"recorder":""`, `"route":""`, `"listed":["a-session-no-record-holds"]`, `"titles":{"a-session-no-record-holds":2}`,
		`"other":"` + other + `"`,
	} {
		if !strings.Contains(got, kept) {
			t.Errorf("the answer to %s: %s, want it to hold %s", sightOutsider, got, kept)
		}
	}

	malformed := heldAnswerTo(t, tour, sightOutsider, context.Background(), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"recorder":"%s"`, f.hiddenSession)
	})
	if malformed.Code != http.StatusInternalServerError || strings.Contains(malformed.Body.String(), f.hiddenSession) {
		t.Errorf("a body that is no JSON, to %s: %d %s, want the server's error and no name", sightOutsider, malformed.Code, malformed.Body.String())
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if failed := heldAnswerTo(t, tour, sightOutsider, ended, writeBody); failed.Code == http.StatusOK || strings.Contains(failed.Body.String(), f.hiddenSession) {
		t.Errorf("the answer to %s whose sight could not be read: %d %s, want the server's error and no name", sightOutsider, failed.Code, failed.Body.String())
	}
	plain := heldAnswerTo(t, tour, sightOutsider, context.Background(), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = fmt.Fprint(w, f.hiddenSession)
	})
	if plain.Code != http.StatusOK || plain.Body.String() != f.hiddenSession {
		t.Errorf("an answer that is no JSON, to %s: %d %s, want it as it was written", sightOutsider, plain.Code, plain.Body.String())
	}
}

// TestAWriteAnswerNamesNoHiddenSession drives a write's own answer, which the write recipients
// layer encodes itself: sightOutsider and sightControl each retitle an issue of SEEN that HIDDEN's
// session claims and that is routed to it ("session:<id>"). Each is answered the issue,
// sightControl with the session as its claimant and its route, and sightOutsider with no name of
// it.
//
// Control: make holdAnswers hand next the writer unwrapped for every caller: sightOutsider's
// answer names HIDDEN's session.
func TestAWriteAnswerNamesNoHiddenSession(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	seedExec(t, f.rig.database, "let HIDDEN's session claim SEEN's issue and route it there",
		`update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = now(),
			route = 'session:' || $2 where key = $1`,
		f.seen.issue, f.hiddenSession)
	for _, login := range []string{sightControl, sightOutsider} {
		response := dispatchRequest(t, f.rig.handler, http.MethodPatch, "/api/v1/issues/"+f.seen.issue,
			map[string]any{"title": "Retitled by " + login}, login)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Retitled by "+login) {
			t.Fatalf("%s: retitle SEEN's issue: %d %s, want 200 with the new title", login, response.Code, response.Body.String())
		}
		if names := strings.Contains(response.Body.String(), f.hiddenSession); names != (login == sightControl) {
			t.Errorf("%s: the answer to its retitle names HIDDEN's session: %t, want %t: %s", login, names, login == sightControl, response.Body.String())
		}
	}
}

// TestTheAnswerHoldCostOfALargeAnswer measures the hold of a representative large answer for a
// caller it holds: a listing of 500 issues, each with a session that made it, a person it is
// assigned to, a claimant, a project and a title, a fifth of them made by HIDDEN's session. It logs
// the time one answer takes, which the pull request reports, and fails only where the hold leaves a
// name of HIDDEN's session in it.
func TestTheAnswerHoldCostOfALargeAnswer(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	viewer, err := access.Resolve(context.Background(), tour.database.Pool, model.BrowserActor(sightOutsider))
	if err != nil {
		t.Fatalf("resolve %s's viewer: %v", sightOutsider, err)
	}
	type row struct {
		Key       string      `json:"key"`
		Title     string      `json:"title"`
		Project   string      `json:"project"`
		CreatedBy model.Actor `json:"created_by"`
		Assignee  string      `json:"assignee"`
		Claim     model.Actor `json:"claimed_by"`
		Labels    []string    `json:"labels"`
	}
	rows := make([]row, 500)
	for index := range rows {
		maker := fmt.Sprintf("session-of-SEEN-%04d", index)
		if index%5 == 0 {
			maker = f.hiddenSession
		}
		rows[index] = row{
			Key: fmt.Sprintf("SEEN-%d", index+1), Title: fmt.Sprintf("Work item %d of the listing, with words enough to be a title", index),
			Project: sightSeen, CreatedBy: model.Actor{Kind: "session", ID: maker}, Assignee: "alice",
			Claim: model.Actor{Kind: "user", ID: "alice"}, Labels: []string{"backend", "review"},
		}
	}
	body := httptest.NewRecorder()
	WriteJSON(body, http.StatusOK, rows)
	const rounds = 20
	started := time.Now()
	var held []byte
	for range rounds {
		held, _, err = tour.served.holdAnswer(context.Background(), viewer, !viewer.Open && !viewer.All, "", body.Body.Bytes())
		if err != nil {
			t.Fatalf("hold the listing: %v", err)
		}
	}
	per := time.Since(started) / rounds
	t.Logf("the answer hold of a %d-byte listing of %d issues for %s: %s per answer", body.Body.Len(), len(rows), sightOutsider, per)
	if strings.Contains(string(held), f.hiddenSession) {
		t.Errorf("the held listing names HIDDEN's session")
	}
}
