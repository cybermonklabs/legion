package requests

import (
	"crypto/ecdsa"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/podperson"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wake"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The end of a request and the wake its session is owed are one write: after the expiry alone, with
// nothing sent, each wake stands in session_wakes for the request's session, on the path the
// broker's setting names. That is the session the requesting enrollment records, whatever the
// request named; for an enrollment that records none, as a person's sign-in on a machine records
// none, the session the request named, which here no principal holds
// (TestAnExpiryWakesTheNamedSessionUnlessAnotherPrincipalHoldsIt). A request that names none from
// an enrollment that records none owes no wake. A revoked enrollment's request owes none either,
// whatever it named, unless the enrollment ended dormant: a box whose lease lapsed leaves its
// pending request standing for its session, which is still owed the wake. Where the wake cannot be
// recorded, the request stays pending.
func TestAnExpiryRecordsTheWakeItsSessionIsOwed(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	m, named, namedKey, _ := newFixture(t)
	m.Wakes = &wake.Wakes{Pool: m.Store.Pool, OnLane: true}
	m.PendingTTL = -time.Hour
	enrolled, enrolledKey := newEnrollment(t, m.Store, "session", "box-enrolled-"+t.Name(), new(fixtureOperator), nil)
	nobody, nobodyKey := newEnrollment(t, m.Store, "session", "box-nobody-"+t.Name(), new(fixtureOperator), nil)
	signIn, signInKey := newEnrollment(t, m.Store, "session", "box-sign-in-"+t.Name(), new(fixtureOperator), nil)
	revoked, revokedKey := newEnrollment(t, m.Store, "session", "box-revoked-"+t.Name(), new(fixtureOperator), nil)
	dormant, dormantKey := newEnrollment(t, m.Store, "session", "box-dormant-"+t.Name(), new(fixtureOperator), nil)
	if _, err := m.Store.Pool.Exec(ctx, `update enrollments set session_id = 'ses-' || id where id = any($1::uuid[])`, []string{named, enrolled, revoked, dormant}); err != nil {
		t.Fatalf("name the enrollments' sessions: %v", err)
	}
	want := map[string]string{}
	pending := func(enrollment, compact, session, owed string) string {
		t.Helper()
		req, err := m.Create(ctx, fixturePrincipal(t, m, enrollment), compact, session)
		if err != nil || req.State != "pending" {
			t.Fatalf("Create = %+v, %v; want it pending", req, err)
		}
		if owed != "" {
			want[req.ID] = owed
		}
		return req.ID
	}
	first := pending(named, signRequest(t, m, namedKey, "names its own session", "DEEL_API_KEY"), "ses-of-the-request", sessionOf(named))
	pending(enrolled, signRequest(t, m, enrolledKey, "names none", "DEEL_API_KEY"), "", sessionOf(enrolled))
	pending(nobody, signRequest(t, m, nobodyKey, "no session", "DEEL_API_KEY"), "", "")
	pending(signIn, signRequest(t, m, signInKey, "a session signed in on the machine", "DEEL_API_KEY"), "ses-signed-in-on-the-machine", "ses-signed-in-on-the-machine")
	pending(revoked, signRequest(t, m, revokedKey, "names another session and is revoked", "DEEL_API_KEY"), "ses-the-revoked-request-names", "")
	if _, err := m.Store.Pool.Exec(ctx, `update enrollments set revoked_at = now() where id = $1`, revoked); err != nil {
		t.Fatalf("revoke the enrollment: %v", err)
	}
	pending(dormant, signRequest(t, m, dormantKey, "names another session and its box's lease lapsed", "DEEL_API_KEY"), "ses-the-dormant-request-names", sessionOf(dormant))
	endDormant(t, m, dormant)

	if _, err := m.Store.Pool.Exec(ctx, `alter table session_wakes add constraint none check (false)`); err != nil {
		t.Fatalf("have session_wakes refuse every row: %v", err)
	}
	if n, err := m.ExpirePending(ctx, time.Now()); err == nil {
		t.Fatalf("the expiry ended %d requests with no wake recorded; want its failure", n)
	}
	if got, err := m.Get(ctx, first); err != nil || got.State != "pending" {
		t.Fatalf("a request whose wake could not be recorded = %+v, %v; want it still pending", got, err)
	}
	if _, err := m.Store.Pool.Exec(ctx, `alter table session_wakes drop constraint none`); err != nil {
		t.Fatalf("have session_wakes take rows again: %v", err)
	}

	if n, err := m.ExpirePending(ctx, time.Now()); err != nil || n != 6 {
		t.Fatalf("ExpirePending = %d, %v; want all 6 expired", n, err)
	}
	rows, err := m.Store.Pool.Query(ctx, `select request_id::text, session_id, state, lane from session_wakes`)
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
		Request, Session, State string
		Lane                    bool
	}])
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	if len(owed) != len(want) {
		t.Fatalf("the expiry recorded %+v; want one wake for each of %v", owed, want)
	}
	for _, row := range owed {
		if row.Session != want[row.Request] || row.State != "expired" || !row.Lane {
			t.Fatalf("the expiry recorded %+v; want an expired wake on the lane for each of %v", row, want)
		}
	}
}

// A session name stored before the broker held every writer to exchange.ReceiptSession can be a
// name Envoy's listener refuses as the target of the broker's receipt: one holding a '.', takeover,
// or a task subagent address. The expiry records no wake for it, on either of the broker's paths,
// and logs one WARN line for each such request instead, whether the name is the enrollment's or,
// for an enrollment that records none, the request's own. A session the listener takes still gets
// its wake, which shows the read below sees a recorded wake.
func TestAnExpiryRecordsNoWakeForAStoredSessionTheListenerRefuses(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	m, named, namedKey, _ := newFixture(t)
	capture := &logtest.Recorder{}
	m.Log = slog.New(capture)
	m.Wakes = &wake.Wakes{Pool: m.Store.Pool, OnLane: true}
	m.PendingTTL = -time.Hour
	if _, err := m.Store.Pool.Exec(ctx, `update enrollments set session_id = 'ses-' || id where id = $1`, named); err != nil {
		t.Fatalf("name the enrollment's session: %v", err)
	}
	woken, err := m.Create(ctx, fixturePrincipal(t, m, named), signRequest(t, m, namedKey, "its session takes a wake", "DEEL_API_KEY"), "")
	if err != nil || woken.State != "pending" {
		t.Fatalf("Create = %+v, %v; want it pending", woken, err)
	}
	unwakeable := map[string]string{}
	for _, session := range []string{"legacy.dotted", "takeover", "subagent~YQ~worker"} {
		enrollment, key := newEnrollment(t, m.Store, "session", "box-"+session+"-"+t.Name(), new(fixtureOperator), nil)
		if _, err := m.Store.Pool.Exec(ctx, `update enrollments set session_id = $1 where id = $2`, session, enrollment); err != nil {
			t.Fatalf("store the session %s: %v", session, err)
		}
		req, err := m.Create(ctx, fixturePrincipal(t, m, enrollment), signRequest(t, m, key, "its enrollment's session is "+session, "DEEL_API_KEY"), "")
		if err != nil || req.State != "pending" {
			t.Fatalf("Create under the session %s = %+v, %v; want it pending", session, req, err)
		}
		unwakeable[req.ID] = session
	}
	signIn, signInKey := newEnrollment(t, m.Store, "session", "box-sign-in-"+t.Name(), new(fixtureOperator), nil)
	own, err := m.Create(ctx, fixturePrincipal(t, m, signIn), signRequest(t, m, signInKey, "names its own session", "DEEL_API_KEY"), "ses-its-own")
	if err != nil || own.State != "pending" {
		t.Fatalf("Create naming its own session = %+v, %v; want it pending", own, err)
	}
	if _, err := m.Store.Pool.Exec(ctx, `update requests set session_id = 'request.dotted' where id = $1`, own.ID); err != nil {
		t.Fatalf("store the request's own session: %v", err)
	}
	unwakeable[own.ID] = "request.dotted"

	if n, err := m.ExpirePending(ctx, time.Now()); err != nil || n != 5 {
		t.Fatalf("ExpirePending = %d, %v; want all 5 expired", n, err)
	}
	rows, err := m.Store.Pool.Query(ctx, `select request_id::text, session_id from session_wakes`)
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Request, Session string }])
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	if len(owed) != 1 || owed[0].Request != woken.ID || owed[0].Session != sessionOf(named) {
		t.Fatalf("the expiry recorded the wakes %+v; want the one of request %s for %s alone, and none for %v", owed, woken.ID, sessionOf(named), unwakeable)
	}
	logged := map[string]string{}
	for _, record := range capture.Records() {
		if record.Message != unwakeableSessionMessage {
			continue
		}
		attrs := map[string]string{}
		record.Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.String()
			return true
		})
		if record.Level != slog.LevelWarn {
			t.Errorf("the line %q for request %s is at %s, want WARN", record.Message, attrs["request"], record.Level)
		}
		if attrs["state"] != "expired" {
			t.Errorf("the line %q names the state %q, want expired", record.Message, attrs["state"])
		}
		if _, again := logged[attrs["request"]]; again {
			t.Errorf("the expiry logged the line %q for request %s more than once", record.Message, attrs["request"])
		}
		logged[attrs["request"]] = attrs["session"]
	}
	if !maps.Equal(logged, unwakeable) {
		t.Fatalf("the expiry logged no wake for the requests and sessions %v; want %v", logged, unwakeable)
	}
}

// The broker's own lane takes fewer session names than Envoy's listener: its subject names a
// session of [-/_=A-Za-z0-9] alone (native.BrokerWakeSubject), so a name with a ':' is a target of
// the listener's receipt and not of the lane's. On a broker that records its wakes on the lane, the
// expiry records no wake for such a session and logs the WARN line for its request; a broker that
// sends its wakes through the listener records the wake.
func TestAnExpiryOnTheLaneRecordsNoWakeForASessionTheLaneCannotName(t *testing.T) {
	t.Parallel()
	for _, onLane := range []bool{true, false} {
		t.Run(fmt.Sprintf("on the lane %t", onLane), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			m, enrollment, key, _ := newFixture(t)
			capture := &logtest.Recorder{}
			m.Log = slog.New(capture)
			m.Wakes = &wake.Wakes{Pool: m.Store.Pool, OnLane: onLane}
			if !onLane {
				m.Wakes.Listener = &wake.Envoy{}
			}
			m.PendingTTL = -time.Hour
			const session = "ses:colon"
			if _, err := m.Store.Pool.Exec(ctx, `update enrollments set session_id = $1 where id = $2`, session, enrollment); err != nil {
				t.Fatalf("store the session: %v", err)
			}
			req, err := m.Create(ctx, fixturePrincipal(t, m, enrollment), signRequest(t, m, key, "its session holds a colon", "DEEL_API_KEY"), "")
			if err != nil || req.State != "pending" {
				t.Fatalf("Create = %+v, %v; want it pending", req, err)
			}
			if n, err := m.ExpirePending(ctx, time.Now()); err != nil || n != 1 {
				t.Fatalf("ExpirePending = %d, %v; want the request expired", n, err)
			}
			var owed int
			if err := m.Store.Pool.QueryRow(ctx, `select count(*) from session_wakes where request_id = $1 and session_id = $2`, req.ID, session).Scan(&owed); err != nil {
				t.Fatalf("read the owed wakes: %v", err)
			}
			warned := 0
			for _, record := range capture.Records() {
				if record.Message != unwakeableSessionMessage {
					continue
				}
				warned++
				attrs := map[string]string{}
				record.Attrs(func(a slog.Attr) bool {
					attrs[a.Key] = a.Value.String()
					return true
				})
				if record.Level != slog.LevelWarn || attrs["request"] != req.ID || attrs["session"] != session {
					t.Errorf("the line %q is at %s naming request %q and session %q; want WARN naming request %s and session %s",
						record.Message, record.Level, attrs["request"], attrs["session"], req.ID, session)
				}
			}
			if onLane && (owed != 0 || warned != 1) {
				t.Fatalf("on the lane the expiry recorded %d wakes for %s and logged %q %d times; want none and the line once", owed, session, unwakeableSessionMessage, warned)
			}
			if !onLane && (owed != 1 || warned != 0) {
				t.Fatalf("through the listener the expiry recorded %d wakes for %s and logged %q %d times; want one wake and no line", owed, session, unwakeableSessionMessage, warned)
			}
		})
	}
}

// The receipt of a request whose enrollment records no session goes to the session the request
// named, unless another principal holds that name as the sweep runs: a live binding of the name
// to another principal (oauth_session_bindings), or, where the name has no live binding, an
// enrollment of another principal that records it and still carries it: a live one, a dormant
// one, or one whose lease lapsed that still holds a grant for its session, which the end of its
// lease leaves dormant. One whose lease lapsed holding nothing carries the name no longer, since
// that end revokes it. A principal is the one the name binds to: a person's for an enrollment
// under a person's login, where a binding of that person's sign-in (consented:<person>:<sign-in>)
// is the same person, but a pod's account's for a pod, even one under a person's login, unless it
// is a person's pod named for the session its Sandbox recorded. A name no principal holds gets the
// receipt, and so does one the requester's own principal holds. The request stays readable by its
// id either way.
func TestAnExpiryWakesTheNamedSessionUnlessAnotherPrincipalHoldsIt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	m, _, _, _ := newFixture(t)
	m.Wakes = &wake.Wakes{Pool: m.Store.Pool, OnLane: true}
	m.PendingTTL = -time.Hour
	const otherPerson = "ada@example.com"
	otherAccount := "system:serviceaccount:example:another-sa"
	person, personKey := newEnrollment(t, m.Store, "session", "box-person-"+t.Name(), new(fixtureOperator), nil)
	pod, podKey := newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "pod-"+t.Name())
	bind := func(session, principal, expires string) {
		t.Helper()
		if _, err := m.Store.Pool.Exec(ctx, `insert into oauth_session_bindings (session, principal, expires_at) values ($1, $2, now() + $3::interval)`, session, principal, expires); err != nil {
			t.Fatalf("bind %s to %s: %v", session, principal, err)
		}
	}
	record := func(session string, enrollment string, revoked bool) {
		t.Helper()
		if _, err := m.Store.Pool.Exec(ctx, `update enrollments set session_id = $1, revoked_at = case when $3 then now() end where id = $2`, session, enrollment, revoked); err != nil {
			t.Fatalf("have the enrollment %s record %s: %v", enrollment, session, err)
		}
	}
	type row struct {
		name, session string
		requester     string
		key           *ecdsa.PrivateKey
		hold          func(session string)
		woken         bool
	}
	slug := func(name string) string {
		return strings.Map(func(r rune) rune {
			if 'a' <= r && r <= 'z' {
				return r
			}
			return '-'
		}, name)
	}
	byPerson := func(name string, woken bool, hold func(string)) row {
		return row{name: "a person's request: " + name, session: "ses-person-" + slug(name), requester: person, key: personKey, hold: hold, woken: woken}
	}
	byPod := func(name string, woken bool, hold func(string)) row {
		return row{name: "a pod's request: " + name, session: "ses-pod-" + slug(name), requester: pod, key: podKey, hold: hold, woken: woken}
	}
	enrolled := func(operator *string, service, subject *string, revoked bool) func(string) {
		return func(session string) {
			kind := "session"
			if subject != nil {
				kind = "pod"
			}
			id, _ := insertEnrollment(t, m.Store, kind, "box-holding-"+session, operator, service, subject)
			record(session, id, revoked)
		}
	}
	bound := func(principal, expires string) func(string) {
		return func(session string) { bind(session, principal, expires) }
	}
	// lapsed has another person's enrollment record the name, carrying it for its session, with
	// its lease run out an hour ago and, where holding, a live grant still standing.
	lapsed := func(holding bool) func(string) {
		return func(session string) {
			id, _ := insertEnrollment(t, m.Store, "session", "box-lapsed-"+session, new(otherPerson), nil, nil)
			record(session, id, false)
			if _, err := m.Store.Pool.Exec(ctx, `update enrollments set lease_expires_at = now() - interval '1 hour', carry_principal = $2 where id = $1`,
				id, "person:"+otherPerson); err != nil {
				t.Fatalf("lapse the lease of %s: %v", id, err)
			}
			if !holding {
				return
			}
			if _, err := m.Store.Pool.Exec(ctx, `with request as (
					insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds, decided_at)
					values (gen_random_uuid(), $1::uuid, 'held for its session', 'granted', $2, 3600, now()) returning id
				)
				insert into grants (id, request_id, enrollment_id, expires_at) select gen_random_uuid(), id, $1::uuid, now() + interval '1 hour' from request`,
				id, m.Policy.Get().Version); err != nil {
				t.Fatalf("grant the lapsed enrollment %s: %v", id, err)
			}
		}
	}
	dormant := func(session string) {
		id, _ := insertEnrollment(t, m.Store, "session", "box-dormant-"+session, new(otherPerson), nil, nil)
		record(session, id, true)
		if _, err := m.Store.Pool.Exec(ctx, `update enrollments set dormant_since = now(), carry_principal = $2 where id = $1`, id, "person:"+otherPerson); err != nil {
			t.Fatalf("leave %s dormant: %v", id, err)
		}
	}
	rows := []row{
		byPerson("a name no principal holds", true, nil),
		byPerson("its person's binding", true, bound("person:"+fixtureOperator, "1 hour")),
		byPerson("its person's binding written in capitals", true, bound("person:"+strings.ToUpper(fixtureOperator), "1 hour")),
		byPerson("its person's sign-in binding", true, bound("consented:"+fixtureOperator+":"+uuid.NewString(), "1 hour")),
		byPerson("its person's enrollment", true, enrolled(new(fixtureOperator), nil, nil, false)),
		byPerson("another person's binding", false, bound("person:"+otherPerson, "1 hour")),
		byPerson("another person's sign-in binding", false, bound("consented:"+otherPerson+":"+uuid.NewString(), "1 hour")),
		byPerson("another person's enrollment", false, enrolled(new(otherPerson), nil, nil, false)),
		byPerson("a pod's binding", false, bound("account:"+fixtureSubject, "1 hour")),
		byPerson("another person's lapsed binding", true, bound("person:"+otherPerson, "-1 hour")),
		byPerson("another person's revoked enrollment", true, enrolled(new(otherPerson), nil, nil, true)),
		byPerson("another person's dormant enrollment", false, dormant),
		byPerson("another person's enrollment whose lease lapsed holding a grant", false, lapsed(true)),
		byPerson("another person's enrollment whose lease lapsed holding nothing", true, lapsed(false)),
		byPerson("its person's pod named for its recorded session", true, enrolled(new(fixtureOperator), new(podperson.LoginService), &otherAccount, false)),
		byPerson("a pod its person's login launched for a service", false, enrolled(new(fixtureOperator), new(fixtureService), &otherAccount, false)),
		byPod("a name no principal holds", true, nil),
		byPod("its account's binding", true, bound("account:"+fixtureSubject, "1 hour")),
		byPod("its account's enrollment", true, enrolled(nil, new(fixtureService), new(fixtureSubject), false)),
		byPod("another account's binding", false, bound("account:"+otherAccount, "1 hour")),
		byPod("another account's enrollment", false, enrolled(nil, new(fixtureService), &otherAccount, false)),
		byPod("its account's pod under a person's login", true, enrolled(new(fixtureOperator), new(fixtureService), new(fixtureSubject), false)),
		byPod("a person's binding", false, bound("person:"+fixtureOperator, "1 hour")),
	}
	want := map[string]string{}
	names := map[string]string{}
	for _, r := range rows {
		req, err := m.Create(ctx, fixturePrincipal(t, m, r.requester), signRequest(t, m, r.key, r.name, "DEEL_API_KEY"), r.session)
		if err != nil || req.State != "pending" {
			t.Fatalf("Create for %s = %+v, %v; want it pending", r.name, req, err)
		}
		if r.hold != nil {
			r.hold(r.session)
		}
		names[req.ID] = r.name
		if r.woken {
			want[req.ID] = r.session
		}
	}
	if n, err := m.ExpirePending(ctx, time.Now()); err != nil || n != len(rows) {
		t.Fatalf("ExpirePending = %d, %v; want all %d expired", n, err, len(rows))
	}
	got := owedSessions(t, m)
	for id, name := range names {
		if got[id] != want[id] {
			t.Errorf("%s: the expiry recorded the wake %q; want %q", name, got[id], want[id])
		}
		if read, err := m.Get(ctx, id); err != nil || read.State != "expired" {
			t.Errorf("%s: the request reads %+v, %v; want it expired and readable by its id", name, read, err)
		}
	}
}

// Whether another principal holds the name a request named is read as the sweep ends the request,
// not as the request is made: a name no principal held when the request was made, which another
// principal holds by the time the request expires, gets no receipt.
func TestAnExpiryReadsWhoHoldsTheNamedSessionAsItRuns(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	m, _, _, _ := newFixture(t)
	m.Wakes = &wake.Wakes{Pool: m.Store.Pool, OnLane: true}
	m.PendingTTL = -time.Hour
	person, personKey := newEnrollment(t, m.Store, "session", "box-person-"+t.Name(), new(fixtureOperator), nil)
	const session = "ses-held-after-the-request"
	req, err := m.Create(ctx, fixturePrincipal(t, m, person), signRequest(t, m, personKey, "names a session nobody holds yet", "DEEL_API_KEY"), session)
	if err != nil || req.State != "pending" {
		t.Fatalf("Create = %+v, %v; want it pending", req, err)
	}
	if _, err := m.Store.Pool.Exec(ctx, `insert into oauth_session_bindings (session, principal, expires_at) values ($1, 'person:ada@example.com', now() + interval '1 hour')`, session); err != nil {
		t.Fatalf("bind the session to another person: %v", err)
	}
	if n, err := m.ExpirePending(ctx, time.Now()); err != nil || n != 1 {
		t.Fatalf("ExpirePending = %d, %v; want the request expired", n, err)
	}
	if got := owedSessions(t, m); len(got) != 0 {
		t.Fatalf("the expiry recorded the wakes %v; want none, since another person holds %s as the sweep runs", got, session)
	}
}

// owedSessions is the session of each wake session_wakes holds, by request.
func owedSessions(t *testing.T, m *Machine) map[string]string {
	t.Helper()
	rows, err := m.Store.Pool.Query(testwait.Context(t), `select request_id::text, session_id from session_wakes`)
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Request, Session string }])
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	got := map[string]string{}
	for _, w := range owed {
		got[w.Request] = w.Session
	}
	return got
}

// A broker with no wake path, neither its own lane nor a listener, records no wake for any session
// (wake.Wakes.Recording), so a stored session name the listener refuses costs it no wake either, and
// it logs no line that says one was left out.
func TestABrokerThatRecordsNoWakesLogsNoWakeLeftOut(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	m, enrollment, key, _ := newFixture(t)
	capture := &logtest.Recorder{}
	m.Log = slog.New(capture)
	m.Wakes = &wake.Wakes{Pool: m.Store.Pool}
	m.PendingTTL = -time.Hour
	if _, err := m.Store.Pool.Exec(ctx, `update enrollments set session_id = 'legacy.dotted' where id = $1`, enrollment); err != nil {
		t.Fatalf("store the session: %v", err)
	}
	req, err := m.Create(ctx, fixturePrincipal(t, m, enrollment), signRequest(t, m, key, "its enrollment's session is legacy.dotted", "DEEL_API_KEY"), "")
	if err != nil || req.State != "pending" {
		t.Fatalf("Create = %+v, %v; want it pending", req, err)
	}
	if n, err := m.ExpirePending(ctx, time.Now()); err != nil || n != 1 {
		t.Fatalf("ExpirePending = %d, %v; want the request expired", n, err)
	}
	var owed int
	if err := m.Store.Pool.QueryRow(ctx, `select count(*) from session_wakes`).Scan(&owed); err != nil || owed != 0 {
		t.Fatalf("session_wakes holds %d rows (%v), want none", owed, err)
	}
	for _, record := range capture.Records() {
		if record.Message == unwakeableSessionMessage {
			t.Fatalf("a broker that records no wakes logged %q", record.Message)
		}
	}
}

// The sweep that sends the owed wakes is judged on what it sent: with the listener down, a tick that
// has no wake due writes no recovery, and the first tick whose wake the listener stored writes one.
func TestATickWithNoWakeDueIsNoRecovery(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	m, named, namedKey, _ := newFixture(t)
	var up atomic.Bool
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !up.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"event_id":"stored"}`))
	}))
	t.Cleanup(listener.Close)
	capture := &logtest.Recorder{}
	m.Log, m.PendingTTL = slog.New(capture), -time.Hour
	m.Wakes = &wake.Wakes{Pool: m.Store.Pool, Log: m.Log,
		Listener: &wake.Envoy{URL: listener.URL, Account: listenerToken{}, HTTP: listener.Client()}}
	if _, err := m.Create(ctx, fixturePrincipal(t, m, named), signRequest(t, m, namedKey, "outlives the listener", "DEEL_API_KEY"), "ses-of-the-request"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	sweeper := sweeperOf(t, m)
	tick := func(name string, want ...string) {
		t.Helper()
		before := len(capture.Records())
		sweeper.Tick(ctx)
		if got := sweepLines(capture.Records()[before:]); !slices.Equal(got, want) {
			t.Fatalf("%s logged %q, want %q", name, got, want)
		}
	}
	due := func() {
		t.Helper()
		if tag, err := m.Store.Pool.Exec(ctx, `update session_wakes set send_after = recorded_at`); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("make the owed wake due: %v, %v", tag, err)
		}
	}

	tick("the tick whose wake the listener failed", "WARN "+sweeps[sweepOwedWakes].failed+" sweep="+sweeps[sweepOwedWakes].name)
	tick("a tick with no wake due")
	due()
	tick("the tick of a second failed send")
	up.Store(true)
	tick("a tick with no wake due, the listener back")
	due()
	tick("the tick whose wake the listener stored", "INFO "+SweepRecoveredMessage+" sweep="+sweeps[sweepOwedWakes].name)
}

// An adoption moves a box's requests to the enrollment that replaces it in one transaction, its
// requests past their deadline too, and the sweep takes no fence, so the sweep's expiry can wait
// on a request the adoption holds and then end it under the new enrollment. Its wake is for the
// session of the enrollment the request hangs off once the adoption commits, even though that
// enrollment did not exist when the expiry's statement began. The expiry runs on a pool whose
// transactions begin at REPEATABLE READ unless they name a level
// (storetest.RepeatableReadByDefault), since ExpirePending names READ COMMITTED: on that pool an
// expiry that read the session in its own statement finds none, and one at the pool's default
// fails with SQLSTATE 40001. The adoption rolls back in a defer, not a cleanup, so a failed run
// ends it before the cleanups close the REPEATABLE READ pool, whose close waits for the expiry,
// which waits for the adoption; and the cleanup that puts the server's pool back waits for the
// expiry to return first, since the expiry reads the pool that cleanup writes. The wake is
// recorded at the time the expiry was given, however long it waited.
func TestAnExpiryThatWaitsOnAnAdoptionWakesTheAdoptingEnrollmentsSession(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	m, old, oldKey, _ := newFixture(t)
	m.Wakes = &wake.Wakes{Pool: m.Store.Pool, OnLane: true}
	m.PendingTTL = -time.Hour
	if _, err := m.Store.Pool.Exec(ctx, `update enrollments set session_id = 'ses-' || id where id = $1`, old); err != nil {
		t.Fatalf("name the enrollment's session: %v", err)
	}
	req, err := m.Create(ctx, fixturePrincipal(t, m, old), signRequest(t, m, oldKey, "names another session", "DEEL_API_KEY"), "ses-the-request-names")
	if err != nil || req.State != "pending" {
		t.Fatalf("Create = %+v, %v; want it pending", req, err)
	}

	serverDefault := m.Store.Pool
	adoption, err := serverDefault.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer adoption.Rollback(ctx)
	var adopter string
	if err := adoption.QueryRow(ctx, `insert into enrollments (id, kind, runtime_id, operator, thumbprint, subject, launcher_credential_id, lease_expires_at, session_id)
		select gen_random_uuid(), kind, runtime_id || '-next', operator, gen_random_uuid()::text, subject, launcher_credential_id, now() + interval '1 hour', 'ses-of-the-adopter'
		from enrollments where id = $1
		returning id::text`, old).Scan(&adopter); err != nil {
		t.Fatalf("insert the adopting enrollment: %v", err)
	}
	if tag, err := adoption.Exec(ctx, `update requests set enrollment_id = $2 where enrollment_id = $1`, old, adopter); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the request to the adopting enrollment: %v (%d rows)", err, tag.RowsAffected())
	}

	m.Store.Pool = storetest.RepeatableReadByDefault(t, m.Store)
	expiredAt := time.Now().Add(-time.Minute).Truncate(time.Microsecond)
	expired := make(chan error, 1)
	returned := make(chan struct{})
	t.Cleanup(func() {
		<-returned
		m.Store.Pool = serverDefault
	})
	go func() {
		defer close(returned)
		n, err := m.ExpirePending(ctx, expiredAt)
		if err == nil && n != 1 {
			err = fmt.Errorf("ExpirePending ended %d requests; want 1", n)
		}
		expired <- err
	}()
	storetest.AwaitLockWaiters(t, serverDefault, adoption, 1)
	if err := adoption.Commit(ctx); err != nil {
		t.Fatalf("commit the adoption: %v", err)
	}
	if err := testwait.Receive(t, "the expiry to end", expired); err != nil {
		t.Fatal(err)
	}

	rows, err := serverDefault.Query(ctx, `select request_id::text, session_id, recorded_at from session_wakes`)
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
		Request, Session string
		Recorded         time.Time
	}])
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	if len(owed) != 1 || owed[0].Request != req.ID || owed[0].Session != "ses-of-the-adopter" {
		t.Fatalf("the expiry recorded %+v; want one wake of request %s for ses-of-the-adopter, the session of the enrollment the adoption moved it to", owed, req.ID)
	}
	if !owed[0].Recorded.Equal(expiredAt) {
		t.Fatalf("the wake was recorded at %s; want %s, when the request expired", owed[0].Recorded, expiredAt)
	}
}
