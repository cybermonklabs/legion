package api

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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

// provenAnswerNames is an AnswerNames registered on no hub, standing as one does just after its
// hub's LISTEN: listening, a round trip proven at at, and its clock standing at at until the test
// moves it (the setter returned). Nothing but the test moves it.
func provenAnswerNames(at time.Time) (*AnswerNames, func(time.Time)) {
	names := NewAnswerNames()
	names.proven(at)
	names.connected()
	var now atomic.Int64
	now.Store(at.UnixNano())
	names.clock = func() time.Time { return time.Unix(0, now.Load()) }
	return names, func(to time.Time) { now.Store(to.UnixNano()) }
}

// knownSetLoads is a tracer that counts the reads of the known session set
// (everyKnownSessionStatement) and holds the first one from starting until free is called, so a
// test can meet a load in flight.
type knownSetLoads struct {
	reads   atomic.Int32
	reached chan struct{}
	release chan struct{}
	free    func()
}

func newKnownSetLoads() *knownSetLoads {
	loads := &knownSetLoads{reached: make(chan struct{}), release: make(chan struct{})}
	loads.free = sync.OnceFunc(func() { close(loads.release) })
	return loads
}

func (l *knownSetLoads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == everyKnownSessionStatement && l.reads.Add(1) == 1 {
		close(l.reached)
		<-l.release
	}
	return ctx
}

func (l *knownSetLoads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestTheKnownSetIsScannedWhileNotificationsGrowIt drives the known session set as a serving
// process uses it: scans read it with no lock (scanAnswerCandidates) while notifications of new
// sessions grow it (changedName) - on the hub's goroutine in a process, on one of the test's here.
// Four scanners each take the set and scan an answer naming a session of it, 200 times, while a
// notifier announces 300 new sessions; the set read at the end holds each of them. CI's race legs
// run this package under -race (test_groups.bzl's GROUPS), which reports a write to a map a scan
// may be reading; a build without -race may stop instead on the runtime's "concurrent map read
// and map write".
//
// The memory stands with no hub (provenAnswerNames), so nothing but the test's own notifications
// moves it.
//
// Controls, each a scratch change that fails the test:
//   - make addKnownLocked add the id to the map it holds in place (`(*held)[id] = true` in place
//     of the clone and the Store): the race build reports a data race between that write and a
//     scan's read, and the test fails;
//   - make addKnownLocked publish nothing (return before the clone): "the set after the
//     notifications" fails with every notified session missing.
func TestTheKnownSetIsScannedWhileNotificationsGrowIt(t *testing.T) {
	t.Parallel()
	const seeded, notified, scanners, scans = "ses_race_seeded", 300, 4, 200
	ctx := context.Background()
	database := storetest.Open(t)
	seedExec(t, database, "place a session in a project", `insert into session_projects (session_id, project_key) values ($1, 'PRIV')`, seeded)
	names, _ := provenAnswerNames(time.Now())
	if known, trusted, err := names.knownSessions(ctx, database.Pool); err != nil || !trusted || !known[seeded] {
		t.Fatalf("the first read of the known set answered %v, trusted=%t, %v; want the seeded session, trusted", known, trusted, err)
	}
	body := []byte(`{"recorder":"` + seeded + `","listed":["` + seeded + `","ses_race_0001","ses_race_0150"]}`)
	var group sync.WaitGroup
	for range scanners {
		group.Go(func() {
			for range scans {
				known, trusted, err := names.knownSessions(ctx, database.Pool)
				if err != nil || !trusted {
					t.Errorf("a read of the known set answered trusted=%t, %v; want the set, trusted", trusted, err)
					return
				}
				found, err := scanAnswerCandidates(body, known)
				if err != nil || !found.sessions[seeded] {
					t.Errorf("a scan of the answer found %v, %v; want the seeded session", found.sessions, err)
					return
				}
			}
		})
	}
	group.Go(func() {
		for index := range notified {
			names.changedName(fmt.Sprintf("s:ses_race_%04d", index))
		}
	})
	group.Wait()
	known, _, err := names.knownSessions(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the known set after the notifications: %v", err)
	}
	var missing []string
	for index := range notified {
		if id := fmt.Sprintf("ses_race_%04d", index); !known[id] {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		t.Errorf("the set after the notifications lacks %d of the %d sessions notified: %v", len(missing), notified, missing)
	}
}

// TestTheAnswerHoldReadsItsMemoryOnlyWithinTheTrustWindow drives the memory against its own clock
// (AnswerNames.clock), with no hub: a round trip is proven at one moment, and the clock is moved.
// Within answerNamesTrustWindow of the round trip the memory is read: a second answer naming a
// session sends no statement, and a viewer kept for a credential is answered. Past the window it
// is not: the same answer reads its name again, and the viewer is not answered. Once a round trip
// is proven again, the decision and the viewer kept before are read once more.
//
// The answer names the session as an array entry alone, so the session is its one session-shaped
// string: the slow path, which takes every such string for a candidate, asks about it and nothing
// else, and a count past the window that is not zero is that name read again.
//
// Controls, each a scratch change that fails the test:
//   - make trustedLocked answer a.listening alone (drop its test of provenAt): the answer past the
//     window reads the memory and sends nothing, and "past the window" fails;
//   - make decided read a sight's decisions where a.listening alone holds, as the previous draft
//     did: the same line fails;
//   - make rememberedViewer answer where a.listening alone holds: "the viewer past the window"
//     fails.
func TestTheAnswerHoldReadsItsMemoryOnlyWithinTheTrustWindow(t *testing.T) {
	t.Parallel()
	const session, credential = "ses_trust_window", "a caller's credential"
	database := storetest.Open(t)
	seedExec(t, database, "place a session in a project", `insert into session_projects (session_id, project_key) values ($1, 'PRIV')`, session)
	proven := time.Now()
	names, setClock := provenAnswerNames(proven)
	counter := &storetest.StatementCounter{}
	served := &server{deps: Deps{Store: &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}, AnswerNames: names}}
	body := []byte(`["` + session + `"]`)
	sent := func(what string) int64 {
		t.Helper()
		at := counter.Count()
		if _, _, err := served.holdAnswer(context.Background(), model.Viewer{}, false, "", body); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return counter.Count() - at
	}
	remembered := func() bool {
		_, held := names.rememberedViewer(credential)
		return held
	}

	if first := sent("the first answer"); first == 0 {
		t.Fatalf("the first answer sent no statement, want the known set and the session's decision read")
	}
	names.rememberViewer(credential, model.Viewer{Person: "remembered@example.com"})
	setClock(proven.Add(answerNamesTrustWindow - time.Second))
	if again := sent("the answer within the window"); again != 0 {
		t.Errorf("within the window the answer sent %d statements, want none: the session was decided already", again)
	}
	if !remembered() {
		t.Errorf("the viewer within the window is not remembered, want it answered")
	}

	past := proven.Add(answerNamesTrustWindow + time.Second)
	setClock(past)
	if fresh := sent("the answer past the window"); fresh == 0 {
		t.Errorf("past the window the answer sent no statement, want its name read again")
	}
	if remembered() {
		t.Errorf("the viewer past the window is remembered, want it resolved again")
	}

	names.proven(past)
	if again := sent("the answer once a round trip is proven again"); again != 0 {
		t.Errorf("once a round trip is proven again the answer sent %d statements, want none", again)
	}
	if !remembered() {
		t.Errorf("the viewer once a round trip is proven again is not remembered, want it answered")
	}
}

// TestOneLoadOfTheKnownSetServesTheAnswersThatMeetIt drives the load of the known set that a drop
// of everything leaves to the next answer. A first answer starts the load and is held inside it,
// at the union's statement (knownSetLoads). A second answer meets the load in flight and is
// answered on the slow path without reading the union itself. A session notified while the load
// runs is in the set the load publishes, which the read after it takes with no statement.
//
// Controls, each a scratch change that fails the test:
//   - in knownSessions, drop the `a.loading` arm, so a read that meets a load starts its own: the
//     second answer reads the union too, and "the union was read %d times, want once" fails;
//   - drop the merge (`maps.Copy(loaded, a.loadAdded)`): the published set lacks the session
//     notified during the load, and "the set the load published" fails.
func TestOneLoadOfTheKnownSetServesTheAnswersThatMeetIt(t *testing.T) {
	t.Parallel()
	const loadedSession, notifiedSession = "ses_flight_loaded", "ses_flight_notified"
	ctx := context.Background()
	database := storetest.Open(t)
	seedExec(t, database, "place a session in a project", `insert into session_projects (session_id, project_key) values ($1, 'PRIV')`, loadedSession)
	names, _ := provenAnswerNames(time.Now())
	loads := newKnownSetLoads()
	served := &server{deps: Deps{Store: &store.Store{Pool: storetest.Traced(t, database.Pool, loads, nil)}, AnswerNames: names}}
	// Registered after the traced pool, so it runs first: a load still held is let go before the
	// pool it holds a connection of is closed.
	testcleanup.Add(t, loads.free)
	body := []byte(`["` + loadedSession + `"]`)
	hold := func() <-chan error {
		done := make(chan error, 1)
		go func() {
			_, _, err := served.holdAnswer(ctx, model.Viewer{}, false, "", body)
			done <- err
		}()
		return done
	}

	first := hold()
	testwait.Receive(t, "the first answer's read of the known set", loads.reached)
	if err := testwait.Receive(t, "the second answer, while the first's load runs", hold()); err != nil {
		t.Fatalf("the second answer: %v", err)
	}
	if reads := loads.reads.Load(); reads != 1 {
		t.Errorf("once a second answer met the load in flight, the union was read %d times, want once", reads)
	}
	names.changedName("s:" + notifiedSession)
	loads.free()
	if err := testwait.Receive(t, "the first answer, once its load is let go", first); err != nil {
		t.Fatalf("the first answer: %v", err)
	}
	known, trusted, err := names.knownSessions(ctx, served.deps.Store.Pool)
	if err != nil || !trusted || !known[loadedSession] || !known[notifiedSession] {
		t.Errorf("the set the load published is %v, trusted=%t, %v; want %s, which it read, and %s, notified while it ran",
			known, trusted, err, loadedSession, notifiedSession)
	}
	if reads := loads.reads.Load(); reads != 1 {
		t.Errorf("the union was read %d times in all, want once: the read after the load takes what it published", reads)
	}
}

// TestTwoCredentialsOfOnePersonBindTwoQuestionMapSights drives the key of the viewer memory
// (callerCredential) that a question-map validator binds its caller's sight from
// (questionMapSightAAD), in a process whose memory is live. For each pair of credentials of one
// person that access.Resolve reads apart, the first is resolved and remembered, and the second
// must bind a sight of its own rather than read the first's, so a tag sealed for the first does
// not open for the second. The pairs: two broker tokens of one session of sightControl's whose
// lists differ, one naming HIDDEN (private, and on sightControl's list) and one not;
// sightControl's browser and a token acting for sightControl that names no list; and a broker
// token of a session whose person no people row holds, beside a credential of that session no
// broker proved.
//
// Controls, each a scratch change that fails its row:
//   - drop the project list from callerCredential: "two project lists" fails, the second token's
//     tag binding the first's sight;
//   - drop the broker flag from it: "a broker's proof" fails the same way;
//   - drop the agent flag from it: "a browser and an acting token" fails the same way.
func TestTwoCredentialsOfOnePersonBindTwoQuestionMapSights(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	database := f.rig.database
	names, stop := runningAnswerNames(t, database)
	defer stop()
	served := &server{deps: Deps{Store: database, AnswerNames: names}}
	seal := newQuestionMapETagSeal([][]byte{bytes.Repeat([]byte{7}, 32)})
	control, unfiled := sightControl, "unfiled-owner@example.com"
	listing := func(projects ...string) model.Actor {
		return model.Actor{Kind: "session", ID: "ses-etag-lists", Owner: &control, Proven: true,
			Credential: &model.Credential{Session: "ses-etag-lists", Projects: projects}}
	}
	for _, pair := range []struct {
		what          string
		first, second model.Actor
	}{
		{"two project lists", listing(sightSeen), listing(sightHidden, sightSeen)},
		{"a broker's proof",
			model.Actor{Kind: "session", ID: "ses-etag-broker", Owner: &unfiled, Proven: true, Credential: &model.Credential{Session: "ses-etag-broker"}},
			model.Actor{Kind: "session", ID: "ses-etag-broker", Owner: &unfiled, Credential: &model.Credential{TokenID: "token-of-the-session"}}},
		{"a browser and an acting token", model.BrowserActor(sightControl),
			model.Actor{Kind: "user", ID: sightControl, Act: &model.ActorAct{TokenID: "token-of-control"}, Credential: &model.Credential{TokenID: "token-of-control"}}},
	} {
		var sights [2][]byte
		for index, who := range []model.Actor{pair.first, pair.second} {
			viewer, err := access.Resolve(context.Background(), database.Pool, who)
			if err != nil {
				t.Fatalf("%s: resolve credential %d: %v", pair.what, index+1, err)
			}
			if viewerSeesEveryRow(viewer) {
				t.Fatalf("%s: credential %d sees every row, so its tag binds no sight and this row states nothing", pair.what, index+1)
			}
			sights[index] = access.VisibilityArgument(viewer)
		}
		if bytes.Equal(sights[0], sights[1]) {
			t.Fatalf("%s: the two credentials resolve to one sight %s, so this row states nothing", pair.what, sights[0])
		}
		bound := func(who model.Actor) []byte {
			request := httptest.NewRequest(http.MethodGet, questionMapRoute, nil).
				WithContext(context.WithValue(context.Background(), resolvedCallerKey{}, resolvedCaller{actor: who}))
			return served.questionMapSightAAD(request, who, []byte("a question map's tag\n"))
		}
		first, second := bound(pair.first), bound(pair.second)
		tag, err := seal.seal(first, questionMapTagState{DocID: "a document"})
		if err != nil {
			t.Fatalf("%s: seal a tag for the first credential: %v", pair.what, err)
		}
		opaque := strings.Trim(tag, `"`)
		if _, err := seal.openOpaque(first, opaque); err != nil {
			t.Fatalf("%s: the tag sealed for the first credential does not open for it: %v", pair.what, err)
		}
		if _, err := seal.openOpaque(second, opaque); err == nil {
			t.Errorf("%s: the first credential's tag opens for the second, which binds %q; want a sight of its own", pair.what, second)
		}
	}
}
