package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestEveryWriteThatMovesAnAnswerNameAnnouncesIt drives the triggers of migration
// 20261215143138_answer_names_notify: a session's pair, a session's owner, the stored roster's
// records, the filled marker and a person's row each announce the name they move on
// dispatch_answer_names, and a rewrite of the roster that changes no session's projects announces
// nothing, as does a sign-in that writes no member kind. Each silence is read by order: a marker
// sent after it is the next notification heard, since Postgres delivers them in commit order.
//
// Control: drop one trigger of the migration (for example session_projects_answer_names_insert):
// the write it follows announces nothing, and its line fails with the marker read in its place.
func TestEveryWriteThatMovesAnAnswerNameAnnouncesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	conn, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open the LISTEN connection: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `listen `+answerNamesChannel); err != nil {
		t.Fatalf("listen on %s: %v", answerNamesChannel, err)
	}
	next := func() string {
		t.Helper()
		wait, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		notification, err := conn.WaitForNotification(wait)
		if err != nil {
			t.Fatalf("wait for a notification on %s: %v", answerNamesChannel, err)
		}
		return notification.Payload
	}
	write := func(what, statement string, arguments ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, arguments...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	announced := func(what, want string) {
		t.Helper()
		if payload := next(); payload != want {
			t.Fatalf("%s announced %q, want %q", what, payload, want)
		}
	}
	silent := func(what string) {
		t.Helper()
		write("send the marker", `select pg_notify($1, 'marker')`, answerNamesChannel)
		if payload := next(); payload != "marker" {
			t.Fatalf("%s announced %q before the marker; want no notification", what, payload)
		}
	}

	write("record a person", `insert into people (email) values ('ann@example.com')`)
	announced("a person's row", "p:ann@example.com")
	write("sign the person in", `update people set signed_in_at = now() where email = 'ann@example.com'`)
	silent("a sign-in that moves no member kind")
	write("narrow the person", `update people set member_kind = 'restricted' where email = 'ann@example.com'`)
	announced("a person's member kind", "p:ann@example.com")

	write("record a session's project", `insert into session_projects (session_id, project_key) values ('ses_one', 'PRIV')`)
	announced("a session's first pair", "s:ses_one")
	write("record a session's owner", `insert into session_owners (session_id, login) values ('ses_two', 'ann@example.com')`)
	announced("a session's owner", "s:ses_two")
	write("end a session's project", `delete from session_projects where session_id = 'ses_one'`)
	announced("a session's pair removed", "s:ses_one")

	write("store the listener's sessions", `insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '[{"session_id":"ses_three","projects":["PRIV"]}]', now(), now() + interval '1 hour')`)
	announced("the roster's first record", "s:ses_three")
	write("store the listener's sessions again", `update route_roster set sessions = '[{"session_id":"ses_three","projects":["PRIV"]}]',
		sent_at = now(), expires_at = now() + interval '1 hour'`)
	silent("a roster rewrite that changes nothing")
	write("change a session's projects", `update route_roster set sessions = '[{"session_id":"ses_three","projects":["PUB"]}]'`)
	announced("a session's listed projects", "s:ses_three")
	write("list another session", `update route_roster set sessions =
		'[{"session_id":"ses_three","projects":["PUB"]},{"session_id":"ses_four","projects":["PUB"]}]'`)
	announced("a session the roster now names", "s:ses_four")

	write("write the filled marker", `insert into session_projects_filled default values`)
	announced("the filled marker", "")
}

// TestTheAnswerHoldKeepsWhatItDecidedUntilAWriteMovesIt drives the fast path's memory against a
// live listener. A session of SEEN alone is visible to sightOutsider, and the answer that names it
// is decided once: the next answer reads nothing. Then the session takes a pair in HIDDEN, a real
// write whose trigger notifies, and once this process has heard it the next answer reads the name
// again and masks it.
//
// The wait for that notification reads the hub's own delivery (runningAnswerNames' heard), not the
// memory's record of handling it: a memory that drops nothing still reaches the line below, which
// is what that line is for.
//
// Controls, each a scratch change that fails the test:
//   - make AnswerNames.changedName return before it records the name (its first statement):
//     nothing is dropped, and "once the pair in HIDDEN is announced" fails with the session still
//     named;
//   - make it return after the known set and the viewer memory are updated, before the loop that
//     drops each sight's decision: the same line fails the same way.
func TestTheAnswerHoldKeepsWhatItDecidedUntilAWriteMovesIt(t *testing.T) {
	t.Parallel()
	const session = "ses_answer_names_fresh"
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	database := f.rig.database
	// The fixture marks the pairs filled already (sight_test.go), so the session needs only its
	// own rows: a pair in SEEN, which every viewer sees, and an owner, which makes it a session
	// the store knows and so a candidate of the scan.
	for what, statement := range map[string]string{
		"place the session in SEEN":  `insert into session_projects (session_id, project_key) values ($1, '` + sightSeen + `')`,
		"record the session's owner": `insert into session_owners (session_id, login) values ($1, '` + brokerTestPerson + `')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement, session); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	names, heard, stop := runningAnswerNamesHeard(t, database)
	defer stop()
	counter := &storetest.StatementCounter{}
	held := &server{deps: Deps{Store: &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}, AnswerNames: names}}
	viewer := resolvedViewer(t, database, sightOutsider)
	body := answerNamingSession(t, session)
	answer := func(what string) string {
		t.Helper()
		bytes, _, err := held.holdAnswer(context.Background(), viewer, false, "", body)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return string(bytes)
	}

	if first := answer("the first answer"); !strings.Contains(first, session) {
		t.Fatalf("the answer of a session of SEEN alone is %s, want the session named", first)
	}
	warm := counter.Count()
	if again := answer("the second answer"); !strings.Contains(again, session) {
		t.Fatalf("the second answer is %s, want the session named", again)
	}
	if read := counter.Count() - warm; read != 0 {
		t.Errorf("the second answer sent %d statements, want none: the name was decided already", read)
	}

	if _, err := database.Pool.Exec(t.Context(),
		`insert into session_projects (session_id, project_key) values ($1, $2)`, session, sightHidden); err != nil {
		t.Fatalf("place the session in HIDDEN: %v", err)
	}
	heard(t, "s:"+session)
	if after := answer("the answer after the pair"); strings.Contains(after, session) {
		t.Errorf("once the pair in HIDDEN is announced the answer is %s, want no name of the session", after)
	}
}

// runningAnswerNames is an AnswerNames registered on a hub of its own, running on database until
// the test ends, and the stop that ends it, for a test that waits on no notification of its own.
func runningAnswerNames(t *testing.T, database *store.Store) (*AnswerNames, func()) {
	t.Helper()
	names, _, stop := runningAnswerNamesHeard(t, database)
	return names, stop
}

// runningAnswerNamesHeard is runningAnswerNames with a wait for one notification of the
// answer-names channel. It returns once the hub's first LISTEN stands, so what follows runs with
// the memory live.
//
// The wait reads a handler of the test's own, registered on the same hub beside the memory's
// (pglisten.Hub.Handle takes several handlers for one channel, each called in registration
// order), so it says that the hub delivered the payload, whatever the memory then did with it.
func runningAnswerNamesHeard(t *testing.T, database *store.Store) (*AnswerNames, func(*testing.T, string), func()) {
	t.Helper()
	hub := &pglisten.Hub{Owner: "answer names test", Dial: database.Pool.Listener}
	var delivered sync.Mutex
	payloads := map[string]int{}
	hub.Handle(answerNamesChannel, func(payload string) {
		delivered.Lock()
		defer delivered.Unlock()
		payloads[payload]++
	})
	names := ListenForAnswerNames(hub)
	connected := make(chan struct{})
	hub.OnConnected(sync.OnceFunc(func() { close(connected) }))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); hub.Run(ctx) }()
	stop := func() {
		cancel()
		<-done
	}
	select {
	case <-connected:
	case <-time.After(30 * time.Second):
		stop()
		t.Fatal("the listener hub did not connect")
	}
	// heard waits until the hub has delivered payload, or a drop of everything, which every
	// handler of the channel sees alike.
	heard := func(t *testing.T, payload string) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			delivered.Lock()
			arrived := payloads[payload] > 0 || payloads[""] > 0
			delivered.Unlock()
			if arrived {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the notification %q did not reach this process", payload)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	return names, heard, stop
}

// resolvedViewer is login's viewer, as the sight gate resolves one.
func resolvedViewer(t *testing.T, database *store.Store, login string) model.Viewer {
	t.Helper()
	viewer, err := access.Resolve(context.Background(), database.Pool, model.BrowserActor(login))
	if err != nil {
		t.Fatalf("resolve %s's viewer: %v", login, err)
	}
	return viewer
}

// answerNamingSession is one JSON answer that names session as an actor's id, as a route target
// and as a bare string, for the tests that hold it.
func answerNamingSession(t *testing.T, session string) []byte {
	t.Helper()
	recorder := httptest.NewRecorder()
	WriteJSON(recorder, http.StatusOK, []map[string]any{{
		"created_by": map[string]any{"kind": "session", "id": session},
		"route":      sessionTargetPrefix + session,
		"recorder":   session,
		"title":      "A row of the answer",
	}})
	return recorder.Body.Bytes()
}
