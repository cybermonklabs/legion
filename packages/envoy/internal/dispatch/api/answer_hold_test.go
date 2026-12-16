package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

// sessionTargetPrefix is how a route or a mention target names one session ("session:<id>").
const sessionTargetPrefix = "session:"

// TestTheAnswerHoldAnswersNoNameItCouldNotHold: an answer naming HIDDEN's session in every shape
// the hold reads - an actor and its origin, a deleter, an actor with a title and a state beside
// its id (a decision's decided_by), a person's act and its proof, an actor's project, a bare
// string, a route target, an element of a list and a key of a map - is written to sightControl
// whole, and to sightOutsider with each held: the session's actors with no id, no origin and no
// member beside their kind, the act with no session and no proof, the project left out, the
// string and the target "", the element and the member left out, and what names no session it
// knows - a session no record holds, a uuid of another row - as it was. A body that is no JSON,
// and one whose read of what sightOutsider sees fails, are answered the server's error, never the
// body unheld; an answer that is no JSON passes as it was written, and so does one of no bytes
// under this content type, which a write that answers its status alone sends (the snooze write).
//
// Controls, each a scratch change that fails the test:
//   - make holdAnswers hand next the writer unwrapped for every caller: the answer to
//     sightOutsider names HIDDEN's session, and the malformed and the failed reads answer 200;
//   - in answerNames.mask, drop from a hidden session's actor its origin alone, as the hold did
//     before (`hiddenSession && member.key == "origin"`): the decided_by line fails, the title and
//     the state of HIDDEN's session kept beside the blanked id.
func TestTheAnswerHoldAnswersNoNameItCouldNotHold(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	hidden, other := sightHidden, uuid.NewString()
	session := model.Actor{Kind: "session", ID: f.hiddenSession, Origin: &model.ActorOrigin{SessionTitle: "HIDDEN's work"}}
	type sessionDecision struct {
		Kind  string `json:"kind"`
		ID    string `json:"id"`
		Title string `json:"title"`
		State string `json:"state"`
	}
	const decidedTitle = "HIDDEN's decision title"
	body := struct {
		Author  model.Actor     `json:"author"`
		Deleter *model.Actor    `json:"deleter"`
		Person  model.Actor     `json:"person"`
		Scoped  model.Actor     `json:"scoped"`
		Decided sessionDecision `json:"decided_by"`
		Session string          `json:"recorder"`
		Route   string          `json:"route"`
		Listed  []string        `json:"listed"`
		Titles  map[string]int  `json:"titles"`
		Other   string          `json:"other"`
	}{
		Author: session, Deleter: &session,
		Person:  model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{Session: f.hiddenSession, SessionProven: true}},
		Scoped:  model.Actor{Kind: "user", ID: "alice", Project: &hidden},
		Decided: sessionDecision{Kind: "session", ID: f.hiddenSession, Title: decidedTitle, State: "live"},
		Session: f.hiddenSession, Route: sessionTargetPrefix + f.hiddenSession,
		Listed: []string{f.hiddenSession, "a-session-no-record-holds"},
		Titles: map[string]int{f.hiddenSession: 1, "a-session-no-record-holds": 2},
		Other:  other,
	}
	writeBody := func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, http.StatusOK, body) }
	project := `"project":"` + sightHidden + `"`

	whole := heldAnswerTo(t, tour, sightControl, context.Background(), writeBody)
	if got := whole.Body.String(); whole.Code != http.StatusOK || strings.Count(got, f.hiddenSession) != 8 || !strings.Contains(got, project) ||
		!strings.Contains(got, "HIDDEN's work") || !strings.Contains(got, decidedTitle) {
		t.Errorf("the answer to %s: %d %s, want it whole: HIDDEN's session eight times, its two titles, and HIDDEN as a project",
			sightControl, whole.Code, got)
	}
	held := heldAnswerTo(t, tour, sightOutsider, context.Background(), writeBody)
	got := held.Body.String()
	if held.Code != http.StatusOK || strings.Contains(got, f.hiddenSession) || strings.Contains(got, project) ||
		strings.Contains(got, "HIDDEN's work") || strings.Contains(got, decidedTitle) {
		t.Errorf("the answer to %s: %d %s, want no name of HIDDEN's session, either title or HIDDEN as a project", sightOutsider, held.Code, got)
	}
	for _, kept := range []string{
		`"author":{"kind":"session","id":""}`, `"deleter":{"kind":"session","id":""}`,
		`"person":{"kind":"user","id":"alice","act":{"session":""}}`, `"scoped":{"kind":"user","id":"alice"}`,
		`"decided_by":{"kind":"session","id":""}`,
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
	empty := heldAnswerTo(t, tour, sightOutsider, context.Background(), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
	})
	if empty.Code != http.StatusOK || empty.Body.Len() != 0 {
		t.Errorf("a body of no bytes, to %s: %d %q, want 200 and no body", sightOutsider, empty.Code, empty.Body.String())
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

// TestTheAnswerHoldCostOfALargeAnswer measures the answer hold as a route of the table mounts it
// (holdAnswers), the caller's viewer carried on the request as the sight gate leaves it, on a
// representative large answer: a listing of 500 issues, each with a session that made it, a person
// it is assigned to, a claimant, a project and a title. For sightOutsider, whom the hold holds, it
// measures the listing that names no hidden session, which is almost every answer and takes the
// fast path, and the same listing with a fifth of its rows made by HIDDEN's session, which is read
// and masked. Once HIDDEN is public sightOutsider sees every row, and it measures the second
// listing again, which the hold hands to the writer it wraps unread. It logs p50 and p99 of each
// over 200 warm runs. It asserts nothing about time. It fails where the hold leaves a name of
// HIDDEN's session in the held listing, where the listing to the caller who sees every row is not
// the handler's bytes, and where an answer takes the other path: the hold's writer handed to the
// handler for the caller who sees every row, or not handed to it for the caller it holds.
//
// Controls, each a scratch change that fails the test:
//   - in holdAnswers, pass every carried viewer through (drop `&& viewerSeesEveryRow(viewer)`):
//     "the listing that names no hidden session for <sightOutsider>, who does not see HIDDEN, was
//     handed the hold's writer: false, want true" fails, and so does "the held listing names
//     HIDDEN's session";
//   - in holdAnswers, drop the test of the carried viewer, so every answer is held: "the listing
//     that names HIDDEN's session for <sightOutsider> once HIDDEN is public, who sees every row,
//     was handed the hold's writer: true, want false" fails.
func TestTheAnswerHoldCostOfALargeAnswer(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	database := f.rig.database
	names, stop := runningAnswerNames(t, database)
	defer stop()
	held := &server{deps: tour.served.deps}
	held.deps.AnswerNames = names
	listing := func(hidden string) []byte {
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
			if hidden != "" && index%5 == 0 {
				maker = hidden
			}
			rows[index] = row{
				Key: fmt.Sprintf("SEEN-%d", index+1), Title: fmt.Sprintf("Work item %d of the listing, with words enough to be a title", index),
				Project: sightSeen, CreatedBy: model.Actor{Kind: "session", ID: maker}, Assignee: "alice",
				Claim: model.Actor{Kind: "user", ID: "alice"}, Labels: []string{"backend", "review"},
			}
		}
		body := httptest.NewRecorder()
		WriteJSON(body, http.StatusOK, rows)
		return body.Body.Bytes()
	}
	const rounds = 200
	measure := func(what, who string, viewer model.Viewer, holds bool, body []byte) []byte {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/api/v1/issues", nil).WithContext(context.WithValue(context.Background(), viewerKey{}, viewer))
		handedHold := false
		mounted := held.holdAnswers(func(w http.ResponseWriter, _ *http.Request) {
			_, handedHold = w.(*answerHoldWriter)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		})
		var answer []byte
		times := make([]time.Duration, 0, rounds)
		for round := range rounds + 1 {
			recorder := httptest.NewRecorder()
			started := time.Now()
			mounted(recorder, request)
			elapsed := time.Since(started)
			if recorder.Code != http.StatusOK {
				t.Fatalf("hold the %s for %s: %d %s", what, who, recorder.Code, recorder.Body.String())
			}
			// The first run decides the names the rest read off this process's memory, as a
			// warm process answers; its time is not one of the measurements.
			if round > 0 {
				times, answer = append(times, elapsed), recorder.Body.Bytes()
			}
		}
		if handedHold != holds {
			t.Errorf("the %s for %s was handed the hold's writer: %t, want %t", what, who, handedHold, holds)
		}
		slices.Sort(times)
		t.Logf("the answer hold of a %d-byte %s for %s over %d warm runs: p50 %s, p99 %s",
			len(body), what, who, rounds, times[rounds/2], times[rounds*99/100])
		return answer
	}
	outsider, heldReader := resolvedViewer(t, database, sightOutsider), sightOutsider+", who does not see HIDDEN"
	naming := listing(f.hiddenSession)
	measure("listing that names no hidden session", heldReader, outsider, true, listing(""))
	if masked := measure("listing that names a hidden session", heldReader, outsider, true, naming); strings.Contains(string(masked), f.hiddenSession) {
		t.Errorf("the held listing names HIDDEN's session")
	}
	f.hiddenNoLonger(t)
	full := resolvedViewer(t, database, sightOutsider)
	if !viewerSeesEveryRow(full) {
		t.Fatalf("%s's viewer once HIDDEN is public is %+v, which does not see every row: this row states nothing", sightOutsider, full)
	}
	fullReader := sightOutsider + " once HIDDEN is public, who sees every row"
	if whole := measure("listing that names HIDDEN's session", fullReader, full, false, naming); string(whole) != string(naming) {
		t.Errorf("the listing to %s is not the handler's bytes", fullReader)
	}
}

// TestTheAnswerHoldReadsNothingForAnAnswerThatNamesNoName drives the fast path's miss: an answer
// that names no session the store knows, no login and no project the caller cannot see passes
// through byte for byte, and the process sends no statement for it.
//
// The count is taken on the first answer that holds the uuids, not on a repeat of it: a repeat
// reads what the one before kept, so it would send nothing whatever the scan took for a
// candidate. One answer that names nothing at all is held first, which loads the known set, so
// the only statements the counted answer could send are the decisions of its own candidates.
//
// Control: make scanAnswerCandidates take every session-shaped string for a candidate (drop the
// `known == nil` test of sessionCandidate so it reads text.IsSessionID always): the answer's
// member keys, which the scan reads whatever the known set holds and each of which is
// session-shaped, are then asked about, and the count is no longer zero. Its uuids are not: a
// value with no escape and no "@" is read only where the known set names one of its segments.
func TestTheAnswerHoldReadsNothingForAnAnswerThatNamesNoName(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	database := f.rig.database
	names, stop := runningAnswerNames(t, database)
	defer stop()
	counter := &storetest.StatementCounter{}
	held := &server{deps: Deps{Store: &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}, AnswerNames: names}}
	viewer := resolvedViewer(t, database, sightOutsider)
	loading, _, err := held.holdAnswer(context.Background(), viewer, false, "", []byte(`{"words":"nothing here is a name"}`))
	if err != nil {
		t.Fatalf("the answer that loads the known set: %v", err)
	}
	if string(loading) != `{"words":"nothing here is a name"}` {
		t.Fatalf("an answer that names nothing answers %s, want its own bytes", loading)
	}
	at := counter.Count()
	body := answerNamingSession(t, uuid.NewString())
	answer, changed, err := held.holdAnswer(context.Background(), viewer, false, "", body)
	if err != nil {
		t.Fatalf("the answer of uuids: %v", err)
	}
	if changed || string(answer) != string(body) {
		t.Errorf("an answer of uuids answers changed=%t %s, want its own bytes unchanged", changed, answer)
	}
	if read := counter.Count() - at; read != 0 {
		t.Errorf("an answer that names nothing hidden sent %d statements, want none", read)
	}
}

// TestTheAnswerHoldMasksEverySpellingOfAHiddenName drives the fast path's hit in each spelling a
// name can take in an answer: a session id as a value, as a "session:<id>" route, written with \u
// escapes, as an object key, as the "session:<id>" of an object key and as an array entry, and a
// login hidden from a restricted reader. The answer is held in each case, and the names the viewer
// sees stay.
//
// Controls, each a scratch change that fails the test:
//   - in scanAnswerCandidates, read every token as its raw bytes (pass escaped as false to
//     answerString): the escaped spelling is then no candidate, and the "\u escapes" line fails
//     with the session still named;
//   - in answerNames.mask, drop a member by its key as one whole name, as the hold did before
//     (`hidden.sessions[member.key] || hidden.persons[member.key]` in place of
//     `hidden.hides(member.key)`): the "a route target as an object key" line fails with the
//     member kept.
func TestTheAnswerHoldMasksEverySpellingOfAHiddenName(t *testing.T) {
	t.Parallel()
	const collaborator = "hidden-collaborator@example.com"
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	database := f.rig.database
	seedMember(t, database, f.rig.deps, collaborator, "restricted", sightHidden)
	names, stop := runningAnswerNames(t, database)
	defer stop()
	held := &server{deps: Deps{Store: database, AnswerNames: names}}
	session, seen := f.hiddenSession, "ses-the-caller-sees"
	escaped := `\u` + fmt.Sprintf("%04x", session[0]) + session[1:]
	for _, read := range []struct {
		what, body, want string
		persons          bool
	}{
		{"a value", `{"recorder":"` + session + `","kept":"` + seen + `"}`, `{"recorder":"","kept":"` + seen + `"}`, false},
		{"a route target", `{"route":"` + sessionTargetPrefix + session + `"}`, `{"route":""}`, false},
		{"\\u escapes", `{"recorder":"` + escaped + `"}`, `{"recorder":""}`, false},
		{"an object key", `{"titles":{"` + session + `":"Hidden","` + seen + `":"Seen"}}`, `{"titles":{"` + seen + `":"Seen"}}`, false},
		{"a route target as an object key", `{"routes":{"` + sessionTargetPrefix + session + `":1,"` + sessionTargetPrefix + seen + `":2}}`,
			`{"routes":{"` + sessionTargetPrefix + seen + `":2}}`, false},
		{"an array entry", `{"listed":["` + session + `","` + seen + `"]}`, `{"listed":["` + seen + `"]}`, false},
		{"a login", `{"assignee":"` + collaborator + `","owner":"` + brokerTestPerson + `"}`,
			`{"assignee":"","owner":"` + brokerTestPerson + `"}`, true},
	} {
		login := sightOutsider
		if read.persons {
			login = sightRestricted
		}
		viewer := resolvedViewer(t, database, login)
		answer, changed, err := held.holdAnswer(context.Background(), viewer, read.persons, "", []byte(read.body))
		if err != nil {
			t.Errorf("hold a hidden name written as %s: %v", read.what, err)
			continue
		}
		if got := strings.TrimSpace(string(answer)); !changed || got != read.want {
			t.Errorf("a hidden name written as %s answers changed=%t %s, want %s", read.what, changed, got, read.want)
		}
	}
}

// TestASightFilteredRowResolvesNoViewerForAnAnswerItHoldsNothingOf drives the gate's promise of
// the caller's viewer (sight.go's viewerCell) on the row viewerOnFirstRead names, the question
// map: answering 304, as most of its polls do, it reads no row at all, and answering a JSON body it
// reads what its caller sees once. The row is driven through the two layers each one of the table
// is mounted in, the gate and the answer hold.
//
// Controls, each a scratch change that fails the test:
//   - take the question map off viewerOnFirstRead, so its gate resolves the viewer ahead of the
//     handler as it does every other sightFiltered row's: the 304 then sends one statement, and
//     the line "a 304 of a sightFiltered row answered 304 and sent 1 statements, want 304 and
//     none" fails;
//   - in holdAnswers, read the viewer by viewerFrom(r.Context()), which resolves a promise, in
//     place of the viewer the request carries: the 304 then sends the resolve's statement, and
//     the same line fails.
func TestASightFilteredRowResolvesNoViewerForAnAnswerItHoldsNothingOf(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	counter := &storetest.StatementCounter{}
	served := &server{deps: tour.served.deps}
	served.deps.Store = &store.Store{Pool: storetest.Traced(t, f.rig.database.Pool, counter, nil)}
	row := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: questionMapRoute, Sight: sightFiltered}}
	mounted := func(next http.HandlerFunc) http.HandlerFunc { return served.holdToSight(row, served.holdAnswers(next)) }
	request := func() *http.Request {
		return httptest.NewRequest(http.MethodGet, questionMapRoute, nil).
			WithContext(resolvedCallerContext(t, tour, sightOutsider))
	}
	notModified := httptest.NewRecorder()
	at := counter.Count()
	mounted(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotModified) })(notModified, request())
	if read := counter.Count() - at; notModified.Code != http.StatusNotModified || read != 0 {
		t.Errorf("a 304 of a sightFiltered row answered %d and sent %d statements, want 304 and none",
			notModified.Code, read)
	}
	answered := httptest.NewRecorder()
	at = counter.Count()
	mounted(func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]string{"recorder": f.hiddenSession})
	})(answered, request())
	if read := counter.Count() - at; answered.Code != http.StatusOK || read == 0 {
		t.Errorf("a JSON answer of a sightFiltered row answered %d and sent %d statements, want 200 and at least one",
			answered.Code, read)
	}
	if body := answered.Body.String(); strings.Contains(body, f.hiddenSession) {
		t.Errorf("the JSON answer is %s, want no name of HIDDEN's session", body)
	}
}

// TestAnAnswerWhoseCallersSightCannotBeReadIsNotWritten drives the promise's failure: the row
// viewerOnFirstRead names first reads its caller's viewer inside a transaction it holds, under the
// hold mark routeContext puts on every request of the table (store.WithTransactionTracking), where
// the pool refuses the resolve a second connection (store.ErrNestedAcquire); once the transaction
// has ended it answers a JSON body naming HIDDEN's session. The answer hold reads the same promise
// when its scan finds that name (answerHoldWriter.heldBody), and the failed resolve answers the
// server's error in place of the body, which has not been written yet. Nothing else of the hold
// can fail here: its own reads run after the transaction has ended, on a live context.
//
// Control: in answerHoldWriter.heldBody, drop the `case err != nil` arm, so a failed resolve falls
// to the empty viewer the promise answers beside its error: the answer is then held rather than
// refused, and the line "want the server's error" fails with a 200.
func TestAnAnswerWhoseCallersSightCannotBeReadIsNotWritten(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	served := tour.served
	row := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: questionMapRoute, Sight: sightFiltered}}
	request := httptest.NewRequest(http.MethodGet, questionMapRoute, nil).
		WithContext(store.WithTransactionTracking(resolvedCallerContext(t, tour, sightOutsider)))
	recorder := httptest.NewRecorder()
	served.holdToSight(row, served.holdAnswers(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		tx, err := served.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			served.writeHandlerError(w, r, err)
			return
		}
		_, _, _, resolveErr := served.requestViewer(r)
		if err := tx.Rollback(ctx); err != nil {
			served.writeHandlerError(w, r, err)
			return
		}
		if !errors.Is(resolveErr, store.ErrNestedAcquire) {
			t.Errorf("the promise read inside the transaction answered %v, want store.ErrNestedAcquire: this test states nothing", resolveErr)
		}
		WriteJSON(w, http.StatusOK, map[string]string{"recorder": f.hiddenSession})
	}))(recorder, request)
	if recorder.Code == http.StatusOK || strings.Contains(recorder.Body.String(), f.hiddenSession) {
		t.Errorf("an answer whose caller's sight could not be read: %d %s, want the server's error and no name",
			recorder.Code, recorder.Body.String())
	}
}

// TestAFilteredRowThatReadsItsViewerInATransactionAnswersWhatItsCallerSees drives a sightFiltered
// row viewerOnFirstRead does not name, whose handler opens a read-only transaction and only then
// reads its caller's viewer, binding it in a statement of that transaction, as a read that answers
// its rows from one snapshot does. It is driven through the gate and the answer hold under the
// hold mark routeContext puts on every request of the table (store.WithTransactionTracking);
// without that mark the pool refuses no second connection, and this test could not fail.
// sightControl, whose list names HIDDEN, is answered HIDDEN's issue beside SEEN's, and HIDDEN's
// session; sightOutsider is answered SEEN's issue alone, and no name of HIDDEN's session.
//
// Control: carry the promise for every sightFiltered row, as the gate did (`next(w,
// s.promiseViewer(r))` for each, or name this row in viewerOnFirstRead): the viewer is then first
// read inside the transaction, the pool refuses its resolve a second connection
// (store.ErrNestedAcquire), and sightControl's answer is the server's error, which holds nothing of
// HIDDEN; the line "want 200 naming HIDDEN's issue" fails with a 500.
func TestAFilteredRowThatReadsItsViewerInATransactionAnswersWhatItsCallerSees(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	served := tour.served
	row := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v1/sight-filtered-row", Sight: sightFiltered}}
	mounted := served.holdToSight(row, served.holdAnswers(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		tx, err := served.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			served.writeHandlerError(w, r, err)
			return
		}
		defer tx.Rollback(ctx)
		viewer, _ := viewerFrom(ctx)
		seenIn := access.IssueProjectClause("k.key", "$2")
		rows, err := tx.Query(ctx, `select k.key from unnest($1::text[]) k(key) where `+seenIn+` order by k.key`,
			[]string{f.seen.issue, f.hidden.issue}, access.VisibilityArgument(viewer))
		if err != nil {
			served.writeHandlerError(w, r, err)
			return
		}
		issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			served.writeHandlerError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"issues": issues, "recorder": f.hiddenSession})
	}))
	answer := func(login string) (int, string) {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/sight-filtered-row", nil).
			WithContext(store.WithTransactionTracking(resolvedCallerContext(t, tour, login)))
		recorder := httptest.NewRecorder()
		mounted(recorder, request)
		return recorder.Code, recorder.Body.String()
	}
	hiddenIssue, seenIssue, hiddenSession := `"`+f.hidden.issue+`"`, `"`+f.seen.issue+`"`, `"`+f.hiddenSession+`"`
	if code, body := answer(sightControl); code != http.StatusOK || !strings.Contains(body, hiddenIssue) ||
		!strings.Contains(body, seenIssue) || !strings.Contains(body, hiddenSession) {
		t.Errorf("the answer to %s: %d %s, want 200 naming HIDDEN's issue %s beside SEEN's %s, and HIDDEN's session",
			sightControl, code, body, f.hidden.issue, f.seen.issue)
	}
	if code, body := answer(sightOutsider); code != http.StatusOK || !strings.Contains(body, seenIssue) ||
		strings.Contains(body, hiddenIssue) || strings.Contains(body, f.hiddenSession) {
		t.Errorf("the answer to %s: %d %s, want 200 naming SEEN's issue %s and nothing of HIDDEN",
			sightOutsider, code, body, f.seen.issue)
	}
}

// resolvedCallerContext is a context naming login as the request's caller, as the identity the
// tour's server reads names one, so a gate's own resolve reads that caller's projects.
func resolvedCallerContext(t *testing.T, tour *routeTour, login string) context.Context {
	t.Helper()
	return context.WithValue(context.Background(), resolvedCallerKey{}, resolvedCaller{actor: model.BrowserActor(login)})
}

// TestAnOwnRowReadsItsCallersViewerOnlyForAnAnswerThatNamesAName drives the answer hold on a
// sightOwn row, whose gate carries no viewer (holdToSight), in a deployment with no private
// project - HIDDEN made public - where sightOutsider, a full member, sees every row and
// sightRestricted, listed on SEEN alone, does not. An answer that names nothing the hold could
// hide sends no statement for either caller: the hold scans the bytes before it reads anything of
// its caller (answerHoldWriter.heldBody). An answer naming HIDDEN's session reads its caller's
// viewer: sightOutsider is then answered the bytes as written, at the cost of that one statement,
// and sightRestricted is answered the session masked.
//
// The known set is loaded first by an answer of its own, so the counts read the caller's viewer
// and the decisions of the answer's own names alone.
//
// Controls, each a scratch change that fails the test:
//   - in heldBody, read the viewer before the scan, as answerHoldWriter.decide did: move its two
//     lines `request, viewer, held, err := w.server.requestViewer(w.request)` and `w.request =
//     request` above the answerCandidates call, leaving the switch where it stands, since its
//     `case scanErr != nil` reads the scan: each answer naming nothing then sends the resolve's
//     statement, and "an answer naming nothing" fails for both callers;
//   - in heldBody, answer nil in place of body on the viewerSeesEveryRow arm, as the first draft
//     of this change did: sightOutsider's answer naming HIDDEN's session is empty, and "the bytes
//     as written" fails.
func TestAnOwnRowReadsItsCallersViewerOnlyForAnAnswerThatNamesAName(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	database := f.rig.database
	f.hiddenNoLonger(t)
	if viewer := resolvedViewer(t, database, sightOutsider); !viewerSeesEveryRow(viewer) {
		t.Fatalf("%s's viewer once HIDDEN is public is %+v, which does not see every row: this test states nothing", sightOutsider, viewer)
	}
	names, stop := runningAnswerNames(t, database)
	defer stop()
	counter := &storetest.StatementCounter{}
	served := &server{deps: tour.served.deps}
	served.deps.Store = &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	served.deps.AnswerNames = names
	row := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v1/answer-hold-own-row", Sight: sightOwn}}
	answer := func(login string, body []byte) (*httptest.ResponseRecorder, int64) {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, row.Pattern, nil).WithContext(resolvedCallerContext(t, tour, login))
		recorder := httptest.NewRecorder()
		at := counter.Count()
		served.holdToSight(row, served.holdAnswers(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		}))(recorder, request)
		return recorder, counter.Count() - at
	}
	nothing := []byte(`{"scopes":["person","p0"],"read_only":false}` + "\n")
	naming := []byte(`{"recorder":"` + f.hiddenSession + `"}` + "\n")
	if loading, _ := answer(sightOutsider, nothing); loading.Code != http.StatusOK || loading.Body.String() != string(nothing) {
		t.Fatalf("the answer that loads the known set: %d %q, want 200 and its own bytes", loading.Code, loading.Body.String())
	}
	for _, login := range []string{sightOutsider, sightRestricted} {
		if recorder, read := answer(login, nothing); recorder.Code != http.StatusOK || recorder.Body.String() != string(nothing) || read != 0 {
			t.Errorf("an answer naming nothing, to %s: %d %q, and it sent %d statements; want 200, its own bytes and none",
				login, recorder.Code, recorder.Body.String(), read)
		}
	}
	if whole, read := answer(sightOutsider, naming); whole.Code != http.StatusOK || whole.Body.String() != string(naming) || read != 1 {
		t.Errorf("an answer naming HIDDEN's session, to %s, who sees every row: %d %q, and it sent %d statements; want 200, the bytes as written and one statement, its viewer",
			sightOutsider, whole.Code, whole.Body.String(), read)
	}
	if masked, _ := answer(sightRestricted, naming); masked.Code != http.StatusOK || strings.Contains(masked.Body.String(), f.hiddenSession) {
		t.Errorf("an answer naming HIDDEN's session, to %s: %d %s, want 200 and no name of the session",
			sightRestricted, masked.Code, masked.Body.String())
	}
}

// TestAFullViewerIsAnsweredTheBytesTheHoldCannotRead drives the two answers the hold cannot
// read, on a sightOwn row, whose gate carries no viewer to test before the scan (holdToSight), in
// a deployment with no private project - HIDDEN made public - where sightOutsider, a full member,
// sees every row and sightRestricted, listed on SEEN alone, does not: a body under a content
// coding the hold does not read, and a body that is no JSON. Each is answered to sightOutsider as
// the handler wrote it, header and all, since the hold would have handed those bytes through
// unread had the gate carried that viewer, and to sightRestricted as the server's error, which
// names nothing of the body. So no class of route answers a full viewer a 500 of the hold's.
//
// Controls, each a scratch change that fails the test:
//   - in heldBody, answer the scan's error before the viewer is read (`if scanErr != nil { return
//     nil, false, scanErr }` ahead of requestViewer, as the hold read before): sightOutsider's two
//     answers are then the server's error, and both "want the bytes as written" lines fail;
//   - in heldBody, answer the bytes on the scan's error whatever the viewer (in the `case scanErr
//     != nil` arm, write `return body, false, nil` in place of `return nil, false, scanErr`):
//     sightRestricted is then answered 200 and the body the hold could not read, and both "want
//     the server's error and no name of HIDDEN's session" lines fail; the coded body keeps its
//     coding too, failing "kept its content coding "br"". Not by dropping that arm: heldBody would
//     then dereference the nil candidates of the body it could not read, and panic before any line.
func TestAFullViewerIsAnsweredTheBytesTheHoldCannotRead(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	database := f.rig.database
	f.hiddenNoLonger(t)
	if viewer := resolvedViewer(t, database, sightOutsider); !viewerSeesEveryRow(viewer) {
		t.Fatalf("%s's viewer once HIDDEN is public is %+v, which does not see every row: this test states nothing", sightOutsider, viewer)
	}
	if viewer := resolvedViewer(t, database, sightRestricted); viewerSeesEveryRow(viewer) {
		t.Fatalf("%s's viewer is %+v, which sees every row: this test states nothing", sightRestricted, viewer)
	}
	names, stop := runningAnswerNames(t, database)
	defer stop()
	served := &server{deps: tour.served.deps}
	served.deps.AnswerNames = names
	row := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v1/answer-hold-unreadable-row", Sight: sightOwn}}
	answer := func(login string, write http.HandlerFunc) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, row.Pattern, nil).WithContext(resolvedCallerContext(t, tour, login))
		recorder := httptest.NewRecorder()
		served.holdToSight(row, served.holdAnswers(write))(recorder, request)
		return recorder
	}
	// A coding no answer of the table is written under, which the hold refuses rather than read
	// as the bytes it was handed, and a body that is no JSON, which no handler writes.
	coded := []byte("\x1b[not the bytes of a JSON value]")
	codedWrite := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "br")
		_, _ = w.Write(coded)
	}
	malformed := `{"recorder":"` + f.hiddenSession + `"`
	malformedWrite := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(malformed))
	}
	for _, read := range []struct {
		what    string
		write   http.HandlerFunc
		written string
	}{
		{"a body under a coding the hold does not read", codedWrite, string(coded)},
		{"a body that is no JSON", malformedWrite, malformed},
	} {
		if whole := answer(sightOutsider, read.write); whole.Code != http.StatusOK || whole.Body.String() != read.written {
			t.Errorf("%s, to %s, who sees every row: %d %q, want 200 and the bytes as written %q",
				read.what, sightOutsider, whole.Code, whole.Body.String(), read.written)
		}
		refused := answer(sightRestricted, read.write)
		if refused.Code != http.StatusInternalServerError || strings.Contains(refused.Body.String(), f.hiddenSession) {
			t.Errorf("%s, to %s: %d %q, want the server's error and no name of HIDDEN's session",
				read.what, sightRestricted, refused.Code, refused.Body.String())
		}
		if coding := refused.Header().Get("Content-Encoding"); coding != "" {
			t.Errorf("%s, to %s, kept its content coding %q, want it dropped with the body", read.what, sightRestricted, coding)
		}
	}
}

// TestAFullViewersAnswerPassesThroughTheHoldUnread drives a JSON answer to a caller who sees every
// row - sightOutsider once HIDDEN is public - through the sight gate and the answer hold, as every
// route of the table is mounted, on a sightFiltered row whose gate carries the caller's viewer
// resolved: the request carries it already, as a resolve leaves it, so the gate reads nothing
// either. The hold hands the handler the writer it wraps. The first chunk the handler writes and
// flushes reaches the caller before the handler returns, the answer is the handler's bytes, and
// nothing is read for it: no statement, and no load of the known session set, which the memory,
// trusted and holding no set yet, sends for the first answer the hold scans. The answer names
// HIDDEN's session, which the store knows, so a scan of it would find a candidate.
//
// Control: in holdAnswers, drop the test of the carried viewer (`|| carried &&
// viewerSeesEveryRow(viewer)`), so the answer is held and its viewer read after the scan, as
// before: "before the handler returned the caller had" fails with nothing written and nothing
// flushed, and so do "sent 1 statements, want none" and "loaded the known session set".
func TestAFullViewersAnswerPassesThroughTheHoldUnread(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	database := f.rig.database
	f.hiddenNoLonger(t)
	viewer := resolvedViewer(t, database, sightOutsider)
	if !viewerSeesEveryRow(viewer) {
		t.Fatalf("%s's viewer once HIDDEN is public is %+v, which does not see every row: this test states nothing", sightOutsider, viewer)
	}
	names, _ := provenAnswerNames(time.Now())
	knownSet := func() (loaded, trusted bool) {
		names.mu.Lock()
		defer names.mu.Unlock()
		return names.known != nil, names.trustedLocked()
	}
	if loaded, trusted := knownSet(); loaded || !trusted {
		t.Fatalf("the memory holds a known set: %t, and is trusted: %t; want no set and trusted, so a scan would load one: this test states nothing", loaded, trusted)
	}
	counter := &storetest.StatementCounter{}
	served := &server{deps: tour.served.deps}
	served.deps.Store = &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	served.deps.AnswerNames = names
	row := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v1/answer-hold-full-viewer", Sight: sightFiltered}}
	first, rest := `{"recorder":"`+f.hiddenSession+`",`, `"title":"A row of the answer"}`+"\n"
	request := httptest.NewRequest(http.MethodGet, row.Pattern, nil).WithContext(context.WithValue(context.Background(), viewerKey{}, viewer))
	recorder := httptest.NewRecorder()
	at := counter.Count()
	served.holdToSight(row, served.holdAnswers(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(first))
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush the first chunk: %v", err)
		}
		if got := recorder.Body.String(); !recorder.Flushed || got != first {
			t.Errorf("before the handler returned the caller had %q, flushed %t; want the first chunk %q, flushed", got, recorder.Flushed, first)
		}
		_, _ = w.Write([]byte(rest))
	}))(recorder, request)
	if got := recorder.Body.String(); recorder.Code != http.StatusOK || got != first+rest {
		t.Errorf("the answer to %s, who sees every row: %d %q, want 200 and the handler's bytes %q", sightOutsider, recorder.Code, got, first+rest)
	}
	if read := counter.Count() - at; read != 0 {
		t.Errorf("the answer to %s, who sees every row, sent %d statements, want none", sightOutsider, read)
	}
	if loaded, _ := knownSet(); loaded {
		t.Errorf("the answer to %s, who sees every row, loaded the known session set, want the memory unread", sightOutsider)
	}
}

// TestTheAnswerHoldHidesACompositeThatHoldsAHiddenSession drives the three composites an answer
// writes a session's id inside - a link "/agents/<id>/live", a conversation's ref_key
// "agent/<id>/<slug>" and a page id "session/<id>" - held for sightOutsider, once through a
// process whose memory is live, whose scan reads the sessions the store knows, and once through
// one with no memory, which takes every session-shaped segment for a candidate. Each composite
// holding HIDDEN's session answers "" whole; each holding a session of SEEN, which sightOutsider
// sees, is answered as written.
//
// Control: make answerSegments answer the value alone (return segments before the cut on "/", ":"
// and "#"): no composite is then read as naming a session, and each line for HIDDEN's session
// fails, under both memories, with the composite as written.
func TestTheAnswerHoldHidesACompositeThatHoldsAHiddenSession(t *testing.T) {
	t.Parallel()
	const seen = "ses-composite-of-SEEN"
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	database := f.rig.database
	// A pair in SEEN, which every viewer sees, and an owner, as the session of
	// TestTheAnswerHoldKeepsWhatItDecidedUntilAWriteMovesIt has: a session the store knows.
	seedExec(t, database, "place the session in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, seen, sightSeen)
	seedExec(t, database, "record the session's owner", `insert into session_owners (session_id, login) values ($1, $2)`, seen, brokerTestPerson)
	names, stop := runningAnswerNames(t, database)
	defer stop()
	viewer := resolvedViewer(t, database, sightOutsider)
	for _, memory := range []struct {
		what  string
		names *AnswerNames
	}{{"through a live memory", names}, {"through no memory", nil}} {
		held := &server{deps: Deps{Store: database, AnswerNames: memory.names}}
		for _, composite := range []struct{ what, key, before, after string }{
			{"a link", "link", "/agents/", "/live"},
			{"a ref_key", "ref_key", "agent/", "/notes"},
			{"a page id", "page", "session/", ""},
		} {
			for _, session := range []string{f.hiddenSession, seen} {
				body := `{"` + composite.key + `":"` + composite.before + session + composite.after + `"}`
				answer, changed, err := held.holdAnswer(context.Background(), viewer, false, "", []byte(body))
				hidden := `{"` + composite.key + `":""}`
				switch {
				case err != nil:
					t.Errorf("%s, %s holding %s: %v", memory.what, composite.what, session, err)
				case session == f.hiddenSession && (!changed || strings.TrimSpace(string(answer)) != hidden):
					t.Errorf("%s, %s holding HIDDEN's session answers changed=%t %s, want %s", memory.what, composite.what, changed, answer, hidden)
				case session == seen && (changed || string(answer) != body):
					t.Errorf("%s, %s holding a session of SEEN answers changed=%t %s, want %s as written", memory.what, composite.what, changed, answer, body)
				}
			}
		}
	}
}

// TestTheAnswerHoldHidesASessionWhoseIDHoldsAColon drives a session id that holds a colon, which
// text.IsSessionID accepts and the cut on ":" splits apart (answerSegments): HIDDEN's session
// "ses:colon-of-HIDDEN", and beside it "ses:colon-of-SEEN", which sightOutsider sees. Each is
// written as a "session:<id>" route target and inside a link "/agents/<id>/live", and held for
// sightOutsider once through a live memory and once through none, as
// TestTheAnswerHoldHidesACompositeThatHoldsAHiddenSession holds its composites. Each string
// holding HIDDEN's session answers "" whole; each holding SEEN's is answered as written.
//
// It also drives an id that holds a slash, "ses/slash-of-HIDDEN", which a broker's session name
// may hold (exchange.ValidSession accepts one) and the store may then know: written as a
// "session:<id>" route target whole, it answers "" through the live memory. Through no memory the
// hold takes a candidate by text.IsSessionID, which refuses a slash, as every Dispatch route
// refuses such an id, so that case is not read.
//
// Controls, each a scratch change that fails the test:
//   - make answerSegments answer the cut on every separator alone (drop the loop over the parts
//     between slashes and hashes, as the hold read before): no segment of a link is then the
//     colon id whole, and the link lines for HIDDEN's colon session fail, under both memories,
//     with the string as written. Its route-target lines still pass, since answerSegments takes
//     the remainder of a "session:" target whole as a segment, so this control fails the link
//     lines only;
//   - drop answerSegments' "session:" remainder: the slash session's line fails with the target
//     as written.
func TestTheAnswerHoldHidesASessionWhoseIDHoldsAColon(t *testing.T) {
	t.Parallel()
	const hidden, seen = "ses:colon-of-HIDDEN", "ses:colon-of-SEEN"
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	database := f.rig.database
	seedExec(t, database, "place a session in HIDDEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, hidden, sightHidden)
	seedExec(t, database, "place a session in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, seen, sightSeen)
	// Seeded before the memory first reads the known set, so no notification decides whether it
	// is known.
	const slashed = "ses/slash-of-HIDDEN"
	seedExec(t, database, "place a session whose id holds a slash in HIDDEN",
		`insert into session_projects (session_id, project_key) values ($1, $2)`, slashed, sightHidden)
	names, stop := runningAnswerNames(t, database)
	defer stop()
	viewer := resolvedViewer(t, database, sightOutsider)
	for _, memory := range []struct {
		what  string
		names *AnswerNames
	}{{"through a live memory", names}, {"through no memory", nil}} {
		held := &server{deps: Deps{Store: database, AnswerNames: memory.names}}
		for _, written := range []struct{ what, before, after string }{
			{"a route target", sessionTargetPrefix, ""},
			{"a link", "/agents/", "/live"},
		} {
			for _, session := range []string{hidden, seen} {
				body := `{"route":"` + written.before + session + written.after + `"}`
				answer, changed, err := held.holdAnswer(context.Background(), viewer, false, "", []byte(body))
				switch {
				case err != nil:
					t.Errorf("%s, %s holding %s: %v", memory.what, written.what, session, err)
				case session == hidden && (!changed || strings.TrimSpace(string(answer)) != `{"route":""}`):
					t.Errorf("%s, %s holding HIDDEN's session %s answers changed=%t %s, want {\"route\":\"\"}", memory.what, written.what, session, changed, answer)
				case session == seen && (changed || string(answer) != body):
					t.Errorf("%s, %s holding a session of SEEN answers changed=%t %s, want %s as written", memory.what, written.what, changed, answer, body)
				}
			}
		}
	}
	held := &server{deps: Deps{Store: database, AnswerNames: names}}
	body := `{"route":"` + sessionTargetPrefix + slashed + `"}`
	if answer, changed, err := held.holdAnswer(context.Background(), viewer, false, "", []byte(body)); err != nil {
		t.Errorf("a route target holding HIDDEN's session %s: %v", slashed, err)
	} else if !changed || strings.TrimSpace(string(answer)) != `{"route":""}` {
		t.Errorf("through a live memory, a route target holding HIDDEN's session %s answers changed=%t %s, want {\"route\":\"\"}",
			slashed, changed, answer)
	}
}

// TestTheAnswerHoldHidesASessionKnownOnlyByAPairItReached drives a session the store knows only by
// a pair it reached in HIDDEN (session_reached_projects), as a session is known once the listener
// has listed it with HIDDEN's key and then stopped listing it: no session_projects pair, no owner
// and no listener record names it. access.SessionClause hides a session with neither a pair nor a
// listener record from every viewer but its own while a project is private, so the hold answers
// it "" to sightOutsider and to sightControl, whose list names HIDDEN, and as written to the
// session itself (sightControl's viewer naming that session). It is held once through a live
// memory, whose scan reads the sessions the store knows (everyKnownSessionStatement), and once
// through none, which takes every session-shaped string for a candidate and leaves the statement
// (hiddenSessionsStatement) to say whether the store knows it.
//
// Controls, each a scratch change that fails the test:
//   - drop session_reached_projects from everyKnownSessionStatement: through the live memory the
//     scan finds no candidate, and the lines for sightOutsider and sightControl fail with the
//     session named;
//   - drop the session_reached_projects arm of hiddenSessionsStatement: the same lines fail under
//     both memories, the statement taking the session for one the store does not know.
func TestTheAnswerHoldHidesASessionKnownOnlyByAPairItReached(t *testing.T) {
	t.Parallel()
	const session = "ses-reached-only-in-HIDDEN"
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	database := f.rig.database
	seedExec(t, database, "record a pair the session reached in HIDDEN",
		`insert into session_reached_projects (session_id, project_key) values ($1, $2)`, session, sightHidden)
	names, stop := runningAnswerNames(t, database)
	defer stop()
	own := resolvedViewer(t, database, sightControl)
	own.Session = session
	body := `{"recorder":"` + session + `"}`
	for _, memory := range []struct {
		what  string
		names *AnswerNames
	}{{"through a live memory", names}, {"through no memory", nil}} {
		held := &server{deps: Deps{Store: database, AnswerNames: memory.names}}
		for _, reader := range []struct {
			what   string
			viewer model.Viewer
			hidden bool
		}{
			{sightOutsider, resolvedViewer(t, database, sightOutsider), true},
			{sightControl, resolvedViewer(t, database, sightControl), true},
			{"the session itself", own, false},
		} {
			answer, changed, err := held.holdAnswer(context.Background(), reader.viewer, false, "", []byte(body))
			switch {
			case err != nil:
				t.Errorf("%s, to %s: %v", memory.what, reader.what, err)
			case reader.hidden && (!changed || strings.TrimSpace(string(answer)) != `{"recorder":""}`):
				t.Errorf("%s, to %s the session answers changed=%t %s, want {\"recorder\":\"\"}", memory.what, reader.what, changed, answer)
			case !reader.hidden && (changed || string(answer) != body):
				t.Errorf("%s, to %s the session answers changed=%t %s, want %s as written", memory.what, reader.what, changed, answer, body)
			}
		}
	}
}
