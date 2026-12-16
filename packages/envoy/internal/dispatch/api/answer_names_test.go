package api

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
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
// 20261215143138_answer_names_notify: a session's pair, a session's owner, a pair a session
// reached, the stored roster's records, the filled marker and a person's row each announce the
// name they move on dispatch_answer_names, on insert and on delete alike (session_reached_projects
// has no delete, since nothing removes a pair), and a rewrite of the roster that changes no
// session's projects announces nothing, as does a sign-in that writes no member kind. The roster
// is also written with the statement the server stores each listener answer with
// (storeRouteRosterQuery), an insert whose conflict updates the one row. A statement that moves
// more than 100 names announces the empty payload alone, which drops everything. Each silence is
// read by order: a marker sent after it is the next notification heard, since Postgres delivers
// them in commit order.
//
// Controls, each a scratch change that fails the test:
//   - drop one trigger of the migration (for example session_projects_answer_names_insert,
//     session_owners_answer_names_delete or session_reached_projects_answer_names_insert): the
//     write it follows announces nothing, and no write runs between that write and its line's
//     read, so its line fails once next's 30-second wait for a notification runs out, not with
//     the next notification read in its place;
//   - drop route_roster_answer_names_update: no update of the roster announces anything, so the
//     first one that moves a session's projects fails, at "a session's listed projects", once
//     next's 30-second wait for a notification runs out;
//   - raise announce_answer_names' bound past 101 (`> 1000`): "a statement that moves 101
//     sessions" fails with one session's payload read in place of the empty one.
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
	announcedEach := func(what string, want ...string) {
		t.Helper()
		got := make([]string, 0, len(want))
		for range want {
			got = append(got, next())
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("%s announced %q, want %q in any order", what, got, want)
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

	// What the server stores each listener answer with: a later answer updates the one row.
	stored := func(what, sessions string, sent time.Time) {
		t.Helper()
		write(what, storeRouteRosterQuery, true, []byte(sessions), sent, 60.0, 60.0, "", "")
	}
	stored("store the same answer as the server does",
		`[{"session_id":"ses_three","projects":["PUB"]},{"session_id":"ses_four","projects":["PUB"]}]`, time.Now().Add(time.Hour))
	silent("the server's store of an answer that changes nothing")
	stored("store an answer that moves a session's projects as the server does",
		`[{"session_id":"ses_three","projects":["PUB"]},{"session_id":"ses_four","projects":["PRIV"]}]`, time.Now().Add(2*time.Hour))
	announced("the server's store of a session's listed projects", "s:ses_four")
	write("delete the roster", `delete from route_roster`)
	announcedEach("the roster's delete", "s:ses_four", "s:ses_three")

	write("end a session's owner", `delete from session_owners where session_id = 'ses_two'`)
	announced("a session's owner removed", "s:ses_two")
	write("delete the person", `delete from people where email = 'ann@example.com'`)
	announced("a person's row removed", "p:ann@example.com")
	write("delete the filled marker", `delete from session_projects_filled`)
	announced("the filled marker removed", "")

	write("record a pair a session reached", `insert into session_reached_projects (session_id, project_key) values ('ses_five', 'PRIV')`)
	announced("a session's reached pair", "s:ses_five")

	write("place 101 sessions in one statement", `insert into session_projects (session_id, project_key)
		select 'ses_many_' || n, 'PRIV' from generate_series(1, 101) as n`)
	announced("a statement that moves 101 sessions", "")
}

// TestTheAnswerHoldKeepsWhatItDecidedUntilAWriteMovesIt drives the fast path's memory against a
// live listener. A session of SEEN alone is visible to sightOutsider, and the answer that names it
// is decided once: the next answer reads nothing. Then the session takes a pair in HIDDEN, a real
// write whose trigger notifies, and once this process has heard it the next answer reads the name
// again and masks it.
//
// The wait for that notification reads a handler registered after the memory's on the same hub
// (runningAnswerNamesHeard's heard), which the hub calls once the memory's has returned: so the
// line below reads the memory after it has handled the notification, whatever it did with it, and
// a memory that drops nothing still reaches that line, which is what the line is for.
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
// The wait reads a handler of the test's own, registered on the same hub after the memory's
// (pglisten.Hub.Handle takes several handlers for one channel, each called in registration order
// on the hub's one goroutine), so once it has seen a payload the memory has handled it, whatever
// the memory then did with it.
func runningAnswerNamesHeard(t *testing.T, database *store.Store) (*AnswerNames, func(*testing.T, string), func()) {
	t.Helper()
	hub := &pglisten.Hub{Owner: "answer names test", Dial: database.Pool.Listener}
	names := ListenForAnswerNames(hub)
	var delivered sync.Mutex
	payloads := map[string]int{}
	hub.Handle(answerNamesChannel, func(payload string) {
		delivered.Lock()
		defer delivered.Unlock()
		payloads[payload]++
	})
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
// sessions grow it (changedName, merged at the next read) - on the hub's goroutine in a process, on
// one of the test's here. Four scanners each take the set and scan an answer naming a session of
// it, 200 times, while a notifier announces 300 new sessions; the set read at the end holds each
// of them. CI's race legs run this package under -race (test_groups.bzl's GROUPS), which reports a
// write to a map a scan may be reading; a build without -race may stop instead on the runtime's
// "concurrent map read and map write".
//
// The memory stands with no hub (provenAnswerNames), so nothing but the test's own notifications
// moves it.
//
// Controls, each a scratch change that fails the test:
//   - make knownSessions merge the notified ids into the snapshot it holds in place
//     (`maps.Copy(a.known, a.added)` in place of the copy into merged): the race build reports a
//     data race between that write and another scanner's read, and the test fails;
//   - make addKnownLocked record nothing (return at its start): "the set after the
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

// TestABurstOfNotificationsCopiesTheKnownSetOnceAtTheNextRead drives the cost of the known
// session set's growth: a burst of notifications of new sessions, as one statement that places up
// to 100 of them sends (migration 20261215143138_answer_names_notify), copies the set once, at the
// next read, rather than once per notification on the hub's goroutine. After a first read
// publishes the set, each of 100 notifications leaves the same map published. The read after them
// is handed a new map holding each notified session, the read after that the same map again, and
// the map the first read was handed still holds what it held then, since nothing writes a
// published map. A drop of everything still drops the set: the read after it loads the set again.
//
// The memory stands with no hub (provenAnswerNames), so nothing but the test moves it.
//
// Controls, each a scratch change that fails the test:
//   - make addKnownLocked publish a copy of the snapshot grown by the id, as it did (`grown :=
//     maps.Clone(a.known); grown[id] = true; a.known = grown` where a snapshot stands, in place
//     of the record in added): "after notification 1 the published set is another map" fails;
//   - make knownSessions merge added into the published map in place (`maps.Copy(a.known,
//     a.added)` in place of the copy into merged): "the set the first read was handed now holds"
//     fails;
//   - make knownSessions hand back the snapshot without merging added: "the read after the burst
//     lacks" fails;
//   - make knownSessions merge without emptying added (`a.known = merged` alone): "the second read
//     after the burst was handed another map" fails;
//   - make dropLocked leave a.known as it is: "the read after a drop of everything sent 0
//     statements" fails.
func TestABurstOfNotificationsCopiesTheKnownSetOnceAtTheNextRead(t *testing.T) {
	t.Parallel()
	const seeded, burst = "ses_burst_seeded", 100
	ctx := context.Background()
	database := storetest.Open(t)
	seedExec(t, database, "place a session in a project", `insert into session_projects (session_id, project_key) values ($1, 'PRIV')`, seeded)
	names, _ := provenAnswerNames(time.Now())
	counter := &storetest.StatementCounter{}
	pool := storetest.Traced(t, database.Pool, counter, nil)
	read := func(what string) map[string]bool {
		t.Helper()
		known, trusted, err := names.knownSessions(ctx, pool)
		if err != nil || !trusted {
			t.Fatalf("%s answered trusted=%t, %v; want the set, trusted", what, trusted, err)
		}
		return known
	}
	published := func() map[string]bool {
		names.mu.Lock()
		defer names.mu.Unlock()
		return names.known
	}
	same := func(one, other map[string]bool) bool {
		return reflect.ValueOf(one).UnsafePointer() == reflect.ValueOf(other).UnsafePointer()
	}
	notified := func(index int) string { return fmt.Sprintf("ses_burst_%03d", index) }

	first := read("the first read")
	if !first[seeded] {
		t.Fatalf("the first read was handed %v, want %s among them: this test states nothing", first, seeded)
	}
	held := maps.Clone(first)
	for index := range burst {
		names.changedName("s:" + notified(index))
		if !same(published(), first) {
			t.Fatalf("after notification %d the published set is another map, want the one the first read was handed: a notification copies nothing", index+1)
		}
	}
	after := read("the read after the burst")
	if same(after, first) {
		t.Errorf("the read after the burst was handed the map the first read was, want one of its own")
	}
	var missing []string
	for index := range burst {
		if !after[notified(index)] {
			missing = append(missing, notified(index))
		}
	}
	if len(missing) > 0 || !after[seeded] {
		t.Errorf("the read after the burst lacks %d of the %d sessions notified: %v; and holds %s: %t, want true", len(missing), burst, missing, seeded, after[seeded])
	}
	if again := read("the second read after the burst"); !same(again, after) {
		t.Errorf("the second read after the burst was handed another map, want the one the read before it was: nothing was notified between")
	}
	if !maps.Equal(first, held) {
		t.Errorf("the set the first read was handed now holds %d sessions, want the %d it held: a published map is never written", len(first), len(held))
	}

	names.dropAll()
	at := counter.Count()
	read("the read after a drop of everything")
	if loaded := counter.Count() - at; loaded != 1 {
		t.Errorf("the read after a drop of everything sent %d statements, want 1, the union read again", loaded)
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
	names.rememberViewer(credential, model.Viewer{Person: "remembered@example.com"}, names.viewerMark())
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
//   - drop the merge (`maps.Copy(loaded, a.added)`): the published set lacks the session notified
//     during the load, and "the set the load published" fails.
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
// Each credential is handed to questionMapSightAAD as getReferenceQuestions hands it, the actor
// optionalActor answers with its credential, and is resolved and remembered through the request
// that carries the same actor (resolveViewer), so the store and the lookup read one key. That the
// route hands over that actor is TestAQuestionMapConditionalReadCostsNoStatementOfItsOwn's to
// read: its agent caller misses its own slot where the route hands over anything else.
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
			_, aad, err := served.questionMapSightAAD(request, who, []byte("a question map's tag\n"))
			if err != nil {
				t.Fatalf("%s: bind the sight of a credential: %v", pair.what, err)
			}
			return aad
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

// viewerReadHold is a tracer that holds a resolve of a caller's viewer (access.VisibleProjectsSQL)
// once it has read its row, at TraceQueryEnd, while it is armed: the resolve holds its answer and
// has not yet handed it to the memory (resolveViewer), which is the window a test drives a
// notification into. Each arming holds one resolve, which the test lets go by a send on release;
// free lets every resolve still held go.
type viewerReadHold struct {
	armed   atomic.Bool
	reached chan struct{}
	release chan struct{}
	free    func()
}

// viewerRead marks the context of a statement viewerReadHold may hold.
type viewerRead struct{}

func newViewerReadHold() *viewerReadHold {
	// reached holds one signal, so a resolve held after its test has stopped waiting does not
	// wait to send it.
	hold := &viewerReadHold{reached: make(chan struct{}, 1), release: make(chan struct{})}
	hold.free = sync.OnceFunc(func() { close(hold.release) })
	return hold
}

func (h *viewerReadHold) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == access.VisibleProjectsSQL() {
		return context.WithValue(ctx, viewerRead{}, true)
	}
	return ctx
}

func (h *viewerReadHold) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(viewerRead{}) != nil && h.armed.CompareAndSwap(true, false) {
		h.reached <- struct{}{}
		<-h.release
	}
}

// TestAViewerReadAcrossANotificationIsNotKept drives the viewer memory through the race between a
// caller's resolve and its store (resolveViewer): the resolve's one statement is held once it has
// read its row (viewerReadHold), a notification is handled in that window, and only then does
// resolveViewer go on to keep what it read. What it read may be the viewer before the write that
// notified, so it is not kept: a question-map validator that bound it (questionMapSightAAD) would
// open the caller's old tag until the next notification of any name, however long that is. The
// window is driven with each kind of notification that moves what a caller sees: a write of the
// caller's own person (`p:<login>`), a drop of everything (store.AccessChangedChannel's), and a
// new connection (connected), before which Postgres replays nothing. After each, a resolve of the
// same caller that nothing crosses is kept, so the memory still keeps what such a resolve reads
// and the miss before it was the race's.
//
// The memory stands with no hub (provenAnswerNames), so nothing but the test moves it.
//
// Control: make rememberViewer keep what it is handed whatever the sequence (drop its `a.sequence
// > at` test): each held resolve is kept, and "a viewer read across %s is remembered" fails for
// each kind.
func TestAViewerReadAcrossANotificationIsNotKept(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	names, _ := provenAnswerNames(time.Now())
	hold := newViewerReadHold()
	served := &server{deps: Deps{Store: &store.Store{Pool: storetest.Traced(t, database.Pool, hold, nil)}, AnswerNames: names}}
	// Registered after the traced pool, so it runs first: a resolve still held is let go before
	// the pool it holds a connection of is closed.
	testcleanup.Add(t, hold.free)
	resolve := func(what string, caller model.Actor) <-chan error {
		done := make(chan error, 1)
		go func() {
			request := httptest.NewRequest(http.MethodGet, "/", nil).
				WithContext(context.WithValue(context.Background(), resolvedCallerKey{}, resolvedCaller{actor: caller}))
			_, _, resolved, err := served.resolveViewer(request)
			if err == nil && !resolved {
				err = fmt.Errorf("%s: the caller's viewer did not resolve", what)
			}
			done <- err
		}()
		return done
	}
	remembered := func(caller model.Actor) bool {
		_, held := names.rememberedViewer(callerCredential(caller))
		return held
	}
	for _, crossing := range []struct {
		what, login string
		notify      func(login string)
	}{
		{"a write of the caller's person", "crossed-by-person@example.com", func(login string) { names.changedName("p:" + login) }},
		{"a drop of everything", "crossed-by-drop@example.com", func(string) { names.dropAll() }},
		{"a new connection", "crossed-by-connection@example.com", func(string) { names.connected() }},
	} {
		caller := model.BrowserActor(crossing.login)
		hold.armed.Store(true)
		done := resolve(crossing.what, caller)
		testwait.Receive(t, "the resolve held at its read, "+crossing.what, hold.reached)
		crossing.notify(crossing.login)
		hold.release <- struct{}{}
		if err := testwait.Receive(t, "the resolve once it is let go, "+crossing.what, done); err != nil {
			t.Fatalf("%v", err)
		}
		if remembered(caller) {
			t.Errorf("a viewer read across %s is remembered, want it resolved again", crossing.what)
		}
		if err := testwait.Receive(t, "a resolve nothing crosses, after "+crossing.what, resolve(crossing.what, caller)); err != nil {
			t.Fatalf("%v", err)
		}
		if !remembered(caller) {
			t.Errorf("after %s a viewer read across nothing is not remembered, so the line before states nothing", crossing.what)
		}
	}
}

// TestAPayloadOfNoShapeTheMemoryReadsDropsEverything drives changedName with payloads no trigger
// of the migration sends: no kind and colon, a kind and colon with no name, and a kind the memory
// does not know. A write sent each, and it may have moved anything, so each drops every decision
// and every viewer kept: an answer naming a session decided before it reads that name again, and a
// viewer kept before it is not answered.
//
// The memory stands with no hub (provenAnswerNames), so nothing but the test moves it.
//
// Control: make changedName return on a payload it cannot read, as it did (drop the dropLocked
// call of its shape test): each payload leaves the decision and the viewer kept, and "after the
// payload %q the answer sent no statement" fails for each.
func TestAPayloadOfNoShapeTheMemoryReadsDropsEverything(t *testing.T) {
	t.Parallel()
	const session, credential = "ses_shapeless_payload", "a caller's credential"
	database := storetest.Open(t)
	seedExec(t, database, "place a session in a project", `insert into session_projects (session_id, project_key) values ($1, 'PRIV')`, session)
	names, _ := provenAnswerNames(time.Now())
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
	for _, payload := range []string{session, "s:", "x:ses_another_session"} {
		sent("the answer that decides the session, before the payload " + payload)
		names.rememberViewer(credential, model.Viewer{Person: "remembered@example.com"}, names.viewerMark())
		if again := sent("its repeat"); again != 0 {
			t.Fatalf("before the payload %q the repeat sent %d statements, want none: this row states nothing", payload, again)
		}
		names.changedName(payload)
		if fresh := sent("the answer after the payload " + payload); fresh == 0 {
			t.Errorf("after the payload %q the answer sent no statement, want its name read again", payload)
		}
		if _, held := names.rememberedViewer(credential); held {
			t.Errorf("after the payload %q the viewer kept before it is answered, want it dropped", payload)
		}
	}
}

// TestTheAnswerHoldKeepsNothingAcrossALostConnection drives the memory through the callbacks its
// hub runs when the connection changes, with no hub (provenAnswerNames): a connection lost
// (disconnected) and a new one (connected). While a connection stands, an answer naming a session
// is decided once and its repeat sends nothing. Once the connection is lost no notification can
// reach the memory, so nothing it holds is read and nothing is kept: every answer reads its name
// again, and the viewer kept before is not answered. A second connection with no loss reported
// between drops what the first kept, since Postgres replays nothing sent before a LISTEN.
//
// Controls, each a scratch change that fails the test:
//   - make disconnected return before it drops anything: "the first answer once the connection is
//     lost" fails with no statement sent, and so does "the viewer kept before the loss";
//   - make it leave listening true: the first answer after the loss keeps its decision, and "the
//     second answer while it is lost" fails;
//   - make connected skip its dropLocked: "the first answer after a second connection" fails.
func TestTheAnswerHoldKeepsNothingAcrossALostConnection(t *testing.T) {
	t.Parallel()
	const session, credential = "ses_lost_connection", "a caller's credential"
	database := storetest.Open(t)
	seedExec(t, database, "place a session in a project", `insert into session_projects (session_id, project_key) values ($1, 'PRIV')`, session)
	names, _ := provenAnswerNames(time.Now())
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
	warm := func(what string) {
		t.Helper()
		sent(what + ", the answer that decides the session")
		names.rememberViewer(credential, model.Viewer{Person: "remembered@example.com"}, names.viewerMark())
		if again := sent(what + ", its repeat"); again != 0 {
			t.Fatalf("%s the repeat sent %d statements, want none: this test states nothing", what, again)
		}
		if !remembered() {
			t.Fatalf("%s the viewer kept is not answered: this test states nothing", what)
		}
	}

	warm("while the connection stands")
	names.disconnected()
	if remembered() {
		t.Errorf("the viewer kept before the loss is answered once the connection is lost, want it resolved again")
	}
	for _, what := range []string{"the first answer once the connection is lost", "the second answer while it is lost"} {
		if fresh := sent(what); fresh == 0 {
			t.Errorf("%s sent no statement, want its name read again", what)
		}
	}

	names.connected()
	warm("on the next connection")
	names.connected()
	if fresh := sent("the first answer after a second connection"); fresh == 0 {
		t.Errorf("the first answer after a second connection sent no statement, want its name read again")
	}
	if remembered() {
		t.Errorf("the viewer kept before a second connection is answered after it, want it dropped")
	}
}
