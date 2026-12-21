package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// turnOnRecordCommit is the commit the turn-on records these tests write name.
const turnOnRecordCommit = "0123456789abcdef0123456789abcdef01234567"

// latchFrame is a removal test's server of the native removal step: an issue, a session that
// follows it at the listener (a legacy follow, the listener's interest), and a server whose latch
// holds the setting off.
type latchFrame struct {
	handler  http.Handler
	latch    *Latch
	key      string
	session  string
	listener *fakeListener
}

// newLatchFrame builds the frame's issue through database and its server on served, a store on
// database's own database that may be one of a database user with fewer grants.
func newLatchFrame(t *testing.T, database, served *store.Store) latchFrame {
	t.Helper()
	key := createTestIssue(t, newSubscribersHandler(t, database, ""), "TEST", "Issue")
	const session = "planner"
	envoyURL, listener := newFakeListener(t, map[string][]string{
		session: {"notifications.dispatch.issue." + key, "notifications.dispatch.issue." + key + ".>"},
	}, nil)
	latch := NewLatch(served.Pool, false, false, "", clock.Real())
	return latchFrame{
		handler: newSubscribersHandlerWith(t, served, envoyURL, latch), latch: latch,
		key: key, session: session, listener: listener,
	}
}

// writeTurnOnRecord writes the turn-on record through WriteTurnOnRecord, in a transaction of its
// own, and answers it as its table then holds it.
func writeTurnOnRecord(t *testing.T, database *store.Store) TurnOnRecord {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the turn-on record's write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := WriteTurnOnRecord(ctx, tx, turnOnRecordCommit); err != nil {
		t.Fatalf("write the turn-on record: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the turn-on record: %v", err)
	}
	var written TurnOnRecord
	if err := database.Pool.QueryRow(ctx, `select turned_on_at, build_commit from native_removal_latch`).
		Scan(&written.TurnedOnAt, &written.Commit); err != nil {
		t.Fatalf("read the written turn-on record: %v", err)
	}
	return written
}

// storeWithoutTurnOnRecordReads is a store on database's own database as a login role of the
// test's own, no superuser, since a revoke does not bind a superuser: it may use and create in
// schema public, take every privilege on every table and read every sequence, but not read
// native_removal_latch. A database that refuses to create the role fails the test. The role's
// cleanup, registered as soon as it exists, runs after the store and the server on it close and
// before the database's own drop: on the login that made the grants it revokes each of them, which
// a drop of the role needs, and drops the role.
func storeWithoutTurnOnRecordReads(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	ctx := t.Context()
	role := "native_removal_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	password := strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := database.Pool.Exec(ctx, "create role "+role+" login password '"+password+"'"); err != nil {
		t.Fatalf("create role %s: the database refused it (%v); this test needs a login that may create roles (CREATEROLE) or a superuser", role, err)
	}
	t.Cleanup(func() {
		for _, statement := range []string{
			"revoke all on all tables in schema public from " + role,
			"revoke all on all sequences in schema public from " + role,
			"revoke all on schema public from " + role,
			"drop role " + role,
		} {
			if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
	})
	for _, statement := range []string{
		"grant usage, create on schema public to " + role,
		"grant all on all tables in schema public to " + role,
		"grant usage, select on all sequences in schema public to " + role,
		"revoke select on native_removal_latch from " + role,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.User, config.ConnConfig.Password = role, password
	})
}

// healthzObject is the /healthz object o answers, as its JSON members.
func healthzObject(t *testing.T, o NativeRemovalState) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(o)
	if err != nil {
		t.Fatalf("encode the native removal object: %v", err)
	}
	var members map[string]any
	if err := json.Unmarshal(encoded, &members); err != nil {
		t.Fatalf("decode the native removal object %s: %v", encoded, err)
	}
	return members
}

// A present turn-on record means the native removal step is on, whatever the setting says: a
// server whose setting is off, on a database that holds the record, reports the step on, the record
// present and its time on /healthz, which a test of this package reads as Latch.Healthz given the
// server's read of the record.
func TestARemovalWaitsForCatchUpWhileTheTurnOnRecordExists(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	recorded := writeTurnOnRecord(t, database)
	frame := newLatchFrame(t, database, database)

	state, err := frame.latch.ReadStep(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("read the turn-on record: %v", err)
	}
	got := healthzObject(t, frame.latch.Healthz(RecordRead{State: state, Read: true}))
	want := map[string]any{
		"setting": false, "turned_on_at": recorded.TurnedOnAt.UTC().Format(time.RFC3339Nano), "record": "present", "step": true,
	}
	if len(got) != len(want) {
		t.Fatalf("native_removal = %v, want %v", got, want)
	}
	for member, value := range want {
		if got[member] != value {
			t.Fatalf("native_removal = %v, want %v", got, want)
		}
	}
}

// A removal decides its path from the turn-on record, never from the setting alone, so a read of
// the record that fails answers 503 ENVOY_UNAVAILABLE and never falls back to the setting: a server
// whose setting is off, whose database user may not read the record's table while every other read
// and write answers, refuses a person's subscriber DELETE of a session's legacy follow on both
// versions, asks the listener nothing and records no event of it.
func TestARemovalWhoseRecordReadFailsAnswers503(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	frame := newLatchFrame(t, database, storeWithoutTurnOnRecordReads(t, database))

	for _, path := range []string{
		"/api/v1/issues/" + frame.key + "/subscribers/" + frame.session,
		"/api/v2/issues/" + frame.key + "/subscribers/" + frame.session,
	} {
		response := dispatchRequest(t, frame.handler, http.MethodDelete, path, nil, "alice")
		if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
			t.Fatalf("DELETE %s: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", path, response.Code, response.Body.String())
		}
	}
	if calls := frame.listener.unsubscribeCalls(); len(calls) != 0 {
		t.Fatalf("listener unsubscribe calls = %#v, want none", calls)
	}
	var recorded int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where type like 'subscription.%'`).Scan(&recorded); err != nil {
		t.Fatalf("count the subscription events: %v", err)
	}
	if recorded != 0 {
		t.Fatalf("the store holds %d subscription events, want none", recorded)
	}
}

// The latch's tick makes no pass before the process serves: in a synctest bubble, once Run is
// durably blocked it has armed nothing on its clock, and a move of that clock fires nothing. Once
// serving closes it waits before each pass, the first included, more than 54 seconds and at most a
// minute on the latch's clock, and arms its next wait once a pass is done.
func TestTheLatchTicksOnlyOnceTheProcessServes(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		fake := clocktest.New(time.Date(2026, time.December, 21, 9, 0, 0, 0, time.UTC))
		latch := NewLatch(nil, false, false, "", fake)
		serving := make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			latch.Run(ctx, serving)
		}()
		defer func() {
			cancel()
			<-stopped
		}()

		synctest.Wait()
		fake.Advance(time.Hour)
		synctest.Wait()
		if arms := fake.Arms(); arms != 0 {
			t.Fatalf("before serving closed the latch armed %d waits on its clock (%v pending), want none", arms, fake.Armed())
		}
		close(serving)
		synctest.Wait()
		first := requireLatchWait(t, fake, fake.Now(), 1, "once serving closed")
		fake.Set(first)
		synctest.Wait()
		requireLatchWait(t, fake, first, 2, "after the first pass")
	})
}

// requireLatchWait requires the latch's clock to hold one pending wait, the arms-th it armed, more
// than 54 seconds and at most a minute past from, and answers its deadline.
func requireLatchWait(t testing.TB, fake *clocktest.Fake, from time.Time, arms int, when string) time.Time {
	t.Helper()
	armed := fake.Armed()
	if len(armed) != 1 || fake.Arms() != arms || armed[0].Sub(from) <= 54*time.Second || armed[0].Sub(from) > time.Minute {
		t.Fatalf("%s the latch's clock holds %v after %d arms, want its wait number %d, more than 54 s and at most 60 s past %s",
			when, armed, fake.Arms(), arms, from.Format(time.RFC3339Nano))
	}
	return armed[0]
}
