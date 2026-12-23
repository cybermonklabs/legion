package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// olderBuildRegistration is a registration below the native removal step's protocol, as the
// release before the step writes it (its processes.admit): an insert … on conflict … do update of
// server_processes that names its columns, native_removal_protocol not among them, so the row
// takes the column's default, 0. The same statement is a fresh registration and the return of a
// lapsed row.
const olderBuildRegistration = `
	insert into server_processes (instance, commit, dashboard_build, signing_keys, schema_version,
		schema_creatable, embedder_identity, file_store, owner_lock_protocol, legion_state_intake)
	values ($1, $2, '', '{an-older-build-key}', $3, $4, '', false, $5, $6)
	on conflict (instance) do update set heartbeat_at = now()`

// olderBuildCommit is the commit an older build's registration names.
const olderBuildCommit = "fedcba9876543210fedcba9876543210fedcba98"

// execer is what registerOlderBuild writes through: the pool, or a transaction a test holds.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// registerOlderBuild registers instance through db as an older build does (olderBuildRegistration),
// and answers the statement's error.
func registerOlderBuild(ctx context.Context, db execer, instance string) error {
	_, err := db.Exec(ctx, olderBuildRegistration, instance, olderBuildCommit,
		pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol, processes.LegionStateIntake)
	return err
}

// registeredRow is a row of server_processes as the registration tests read it.
type registeredRow struct {
	Protocol    int
	HeartbeatAt time.Time
}

// readRegisteredRow answers instance's row of server_processes, and whether the table holds one.
func readRegisteredRow(t *testing.T, database *store.Store, instance string) (registeredRow, bool) {
	t.Helper()
	var row registeredRow
	var found bool
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(max(native_removal_protocol), 0), coalesce(max(heartbeat_at), 'epoch'), count(*) = 1
		from server_processes where instance = $1`, instance).Scan(&row.Protocol, &row.HeartbeatAt, &found); err != nil {
		t.Fatalf("read the registration of %s: %v", instance, err)
	}
	return row, found
}

// requireRefusedRegistration requires err, a registration's error after it took took, to be the
// refusal of the native removal step's trigger: check_violation naming server_processes and the
// turn-on record, within the trigger's 5 second bound.
func requireRefusedRegistration(t *testing.T, what string, err error, took time.Duration) {
	t.Helper()
	var refusal *pgconn.PgError
	if !errors.As(err, &refusal) || refusal.Code != pgerrcode.CheckViolation ||
		!strings.Contains(refusal.Message, "server_processes") || !strings.Contains(refusal.Message, "native_removal_latch") {
		t.Fatalf("%s answered %v, want check_violation naming server_processes and native_removal_latch", what, err)
	}
	if took >= 5*time.Second {
		t.Fatalf("%s was refused after %v, want within the trigger's 5 s bound", what, took)
	}
}

// Once the native removal step's turn-on record exists, a registration below the step's protocol
// is refused by server_processes' BEFORE INSERT trigger, both as a new row and as the return of a
// lapsed one, within 5 seconds, while a registration of this build is admitted; with no record the
// same older registration is admitted. Each row runs on a database of its own.
func TestABelowProtocolRegistrationIsRefusedWhileTheRecordExists(t *testing.T) {
	t.Parallel()

	// The record exists: an older build's first registration is refused, and the table holds no
	// row for it.
	t.Run("fresh_refused", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		writeTurnOnRecord(t, database)
		instance := uuid.NewString()
		started := time.Now()
		err := registerOlderBuild(t.Context(), database.Pool, instance)
		requireRefusedRegistration(t, "an older build's first registration beside the record", err, time.Since(started))
		if _, found := readRegisteredRow(t, database, instance); found {
			t.Fatalf("server_processes holds the refused registration %s", instance)
		}
	})

	// The record exists, and an older build's row whose heartbeat lapsed out of the live window
	// returns through the same insert, as its heartbeat's renew writes it: the return is refused,
	// and the row keeps its old heartbeat.
	t.Run("lapsed_return_refused", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		instance := uuid.NewString()
		if err := registerOlderBuild(t.Context(), database.Pool, instance); err != nil {
			t.Fatalf("register an older build before the record exists: %v", err)
		}
		var lapsed time.Time
		if err := database.Pool.QueryRow(t.Context(), `
			update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1 returning heartbeat_at`,
			instance, 4*processes.LiveWindow.Seconds()).Scan(&lapsed); err != nil {
			t.Fatalf("lapse the older build's heartbeat: %v", err)
		}
		writeTurnOnRecord(t, database)
		started := time.Now()
		err := registerOlderBuild(t.Context(), database.Pool, instance)
		requireRefusedRegistration(t, "the return of an older build's lapsed row beside the record", err, time.Since(started))
		if row, found := readRegisteredRow(t, database, instance); !found || !row.HeartbeatAt.Equal(lapsed) {
			t.Fatalf("after the refused return the row is %+v (found %t), want its heartbeat kept at %s",
				row, found, lapsed.Format(time.RFC3339Nano))
		}
	})

	// No record exists: the older build's registration is admitted at protocol 0.
	t.Run("no_record_admitted", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		instance := uuid.NewString()
		if err := registerOlderBuild(t.Context(), database.Pool, instance); err != nil {
			t.Fatalf("an older build's registration with no record: %v, want it admitted", err)
		}
		if row, found := readRegisteredRow(t, database, instance); !found || row.Protocol != 0 {
			t.Fatalf("after the admitted registration the row is %+v (found %t), want it at protocol 0", row, found)
		}
	})

	// The record exists: a registration of this build, as processes.Register makes it, is
	// admitted at the step's protocol.
	t.Run("this_build_admitted", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		writeTurnOnRecord(t, database)
		registration := registerThisBuild(t, database)
		if row, found := readRegisteredRow(t, database, registration.ID); !found || row.Protocol != processes.NativeRemovalProtocol {
			t.Fatalf("this build's registration reads %+v (found %t), want it at protocol %d", row, found, processes.NativeRemovalProtocol)
		}
	})
}

// registerThisBuild registers a live process of this build on database, as processes.Register
// registers one, deregistered at the test's end.
func registerThisBuild(t *testing.T, database *store.Store) *processes.Registration {
	t.Helper()
	registration, err := processes.Register(t.Context(), database.Pool, processes.Instance{
		Commit: turnOnRecordCommit, SigningKeys: []string{"this-build-key"},
		SchemaVersion: pmdoc.SchemaVersion(), SchemaCreatable: pmdoc.SchemaCreatable(),
	}, nil)
	if err != nil {
		t.Fatalf("register a process of this build: %v, want it admitted", err)
	}
	testcleanup.Add(t, func() {
		if err := registration.Deregister(context.Background()); err != nil {
			t.Errorf("deregister this build: %v", err)
		}
	})
	return registration
}

// day is a day of the record of unproven session removals' ages.
const day = 24 * time.Hour

// seedRecording writes the start row of the record of unproven session removals with its start
// time startedAgo, its span's start spanAgo and its newest heartbeat heartbeatAgo before the
// database's now(), since R7's ages are taken on the database's clock, and answers the row.
func seedRecording(t *testing.T, database *store.Store, startedAgo, spanAgo, heartbeatAgo time.Duration) recordingSince {
	t.Helper()
	var since recordingSince
	if err := database.Pool.QueryRow(t.Context(), `
		insert into unproven_session_removals_since (started_at, span_started_at, heartbeat_at)
		values (now() - make_interval(secs => $1), now() - make_interval(secs => $2), now() - make_interval(secs => $3))
		on conflict (id) do update set started_at = excluded.started_at, span_started_at = excluded.span_started_at,
			heartbeat_at = excluded.heartbeat_at
		returning started_at, span_started_at, heartbeat_at, now()`,
		startedAgo.Seconds(), spanAgo.Seconds(), heartbeatAgo.Seconds()).
		Scan(&since.StartedAt, &since.SpanStartedAt, &since.HeartbeatAt, &since.Now); err != nil {
		t.Fatalf("seed the record of unproven session removals: %v", err)
	}
	return since
}

// seedFactsHeld seeds the record of unproven session removals so that its facts of the turn-on
// hold against the database's now(): the start time and the span's start 2 days old, so at or
// before 00:00 UTC of the last complete UTC day whatever the hour, and the newest heartbeat a minute
// old, so a tick's heartbeat keeps the span.
func seedFactsHeld(t *testing.T, database *store.Store) {
	t.Helper()
	seedRecording(t, database, 2*day, 2*day, time.Minute)
}

// turnOnWriteAt is the write's time of TestTheTurnOnRecordWaitsForDispatchsOwnFacts, set as its
// latches' factsAt: 12:00 UTC, the hour of every write of c-step-gate's rows, whose last complete
// UTC day starts at 00:00 UTC of 20 December 2026.
var turnOnWriteAt = time.Date(2026, time.December, 21, 12, 0, 0, 0, time.UTC)

// heldAtWrite is held with the latch's facts and heartbeat at turnOnWriteAt.
var heldAtWrite = latchOptions{setting: true, inboxPrefixSet: true, at: &turnOnWriteAt}

// utc is the instant text names, in RFC 3339.
func utc(t *testing.T, text string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, text)
	if err != nil {
		t.Fatalf("parse %s: %v", text, err)
	}
	return at
}

// seedRecordingAt writes the start row of the record of unproven session removals with its start
// time, its span's start and its newest heartbeat at the instants given, and answers the row.
func seedRecordingAt(t *testing.T, database *store.Store, startedAt, spanStartedAt, heartbeatAt time.Time) recordingSince {
	t.Helper()
	var since recordingSince
	if err := database.Pool.QueryRow(t.Context(), `
		insert into unproven_session_removals_since (started_at, span_started_at, heartbeat_at) values ($1, $2, $3)
		on conflict (id) do update set started_at = excluded.started_at, span_started_at = excluded.span_started_at,
			heartbeat_at = excluded.heartbeat_at
		returning started_at, span_started_at, heartbeat_at, now()`,
		startedAt, spanStartedAt, heartbeatAt).
		Scan(&since.StartedAt, &since.SpanStartedAt, &since.HeartbeatAt, &since.Now); err != nil {
		t.Fatalf("seed the record of unproven session removals: %v", err)
	}
	return since
}

// seedFactsHeldAt is seedFactsHeld against at: the start time and the span's start 2 days before
// it, and the newest heartbeat a minute before it.
func seedFactsHeldAt(t *testing.T, database *store.Store, at time.Time) {
	t.Helper()
	seedRecordingAt(t, database, at.Add(-2*day), at.Add(-2*day), at.Add(-time.Minute))
}

// seedUnprovenRemoval sets kind's time of the last subscriber DELETE by a credential that names a
// session but proves none ago before the database's now(), and answers it.
func seedUnprovenRemoval(t *testing.T, database *store.Store, kind string, ago time.Duration) time.Time {
	t.Helper()
	var at time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		insert into unproven_session_removals (kind, last_at) values ($1, now() - make_interval(secs => $2))
		on conflict (kind) do update set last_at = excluded.last_at
		returning last_at`, kind, ago.Seconds()).Scan(&at); err != nil {
		t.Fatalf("seed the %s time of the record of unproven session removals: %v", kind, err)
	}
	return at
}

// seedUnprovenRemovalAt sets kind's time of the last such DELETE to at.
func seedUnprovenRemovalAt(t *testing.T, database *store.Store, kind string, at time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into unproven_session_removals (kind, last_at) values ($1, $2)
		on conflict (kind) do update set last_at = excluded.last_at`, kind, at); err != nil {
		t.Fatalf("seed the %s time of the record of unproven session removals: %v", kind, err)
	}
}

// turnOnFrame is a server of the native removal step with its latch running (startLatchWith), on a
// database of the test's: an issue, a session that follows it at the listener, and the database
// the test reads.
type turnOnFrame struct {
	latchFrame
	database *store.Store
	serving  *servingLatch
}

// newTurnOnFrame builds the frame's issue through database, and its server and its latch on served,
// a store on database's own database that may be one of a database user with fewer grants.
func newTurnOnFrame(t *testing.T, database, served *store.Store, options latchOptions) turnOnFrame {
	t.Helper()
	serving := startLatchWith(t, served, options)
	return turnOnFrame{latchFrame: newLatchFrameWith(t, database, served, serving.latch, nil), database: database, serving: serving}
}

// held is the latch of a server whose setting is on and whose DISPATCH_INBOX_PREFIX is set.
var held = latchOptions{setting: true, inboxPrefixSet: true}

// turnOnHealthz is latch's /healthz object as a request reads it: Latch.Healthz given that
// request's read of the record through ReadTurnOnRecord.
func turnOnHealthz(t *testing.T, latch *Latch, database *store.Store) NativeRemovalState {
	t.Helper()
	state, err := ReadTurnOnRecord(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("read the turn-on record for /healthz: %v", err)
	}
	return latch.Healthz(RecordRead{State: state, Read: true})
}

// requireTurnOnRecord requires the record's table to hold the record a latch of these tests
// writes, naming turnOnRecordCommit and the setting on, where written is true, and no record
// otherwise.
func requireTurnOnRecord(t *testing.T, database *store.Store, written bool, when string) {
	t.Helper()
	var records int
	var commit string
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*), coalesce(max(build_commit) filter (where setting_seen = 'on'), '') from native_removal_latch`).Scan(&records, &commit); err != nil {
		t.Fatalf("read the turn-on record %s: %v", when, err)
	}
	if written && (records != 1 || commit != turnOnRecordCommit) {
		t.Fatalf("%s the table holds %d records, naming commit %q, want the one record the write writes, naming %s with the setting on",
			when, records, commit, turnOnRecordCommit)
	}
	if !written && records != 0 {
		t.Fatalf("%s the table holds %d turn-on records, want none", when, records)
	}
}

// requireHealthz requires got, a /healthz object, to report the step on, the record present and
// nothing pending, where step is true, and otherwise the step off, the record absent and pending
// exactly as want lists it, each entry's fact, kind, time, process and commit, in that order, and
// the list an array on the wire, never null.
func requireHealthz(t *testing.T, what string, got NativeRemovalState, step bool, want ...TurnOnFact) {
	t.Helper()
	record := turnOnRecordAbsent
	if step {
		record = turnOnRecordPresent
	}
	listed, ok := healthzObject(t, got)["pending"].([]any)
	if got.Step != step || got.Record != record || !ok || !samePending(got.Pending, want) {
		t.Fatalf("%s: /healthz native_removal = %+v (pending on the wire %#v), want step %t, record %s and pending %+v",
			what, got, healthzObject(t, got)["pending"], step, record, want)
	}
	if len(listed) != len(want) {
		t.Fatalf("%s: /healthz lists %d pending facts on the wire, want %d", what, len(listed), len(want))
	}
}

// requirePending requires got, a list TurnOn answered, to be exactly want (samePending).
func requirePending(t *testing.T, what string, got TurnOnPending, want ...TurnOnFact) {
	t.Helper()
	if !samePending(got, want) {
		t.Fatalf("%s: pending = %+v, want %+v", what, got, want)
	}
}

// samePending reports whether got lists the facts of want, in its order: each one's fact, kind,
// process and commit, and its time at the same instant or absent in both.
func samePending(got TurnOnPending, want []TurnOnFact) bool {
	return slices.EqualFunc(got, want, func(a, b TurnOnFact) bool {
		sameAt := (a.At == nil) == (b.At == nil) && (a.At == nil || a.At.Equal(*b.At))
		return a.Fact == b.Fact && a.Kind == b.Kind && a.Process == b.Process && a.Commit == b.Commit && sameAt
	})
}

// requireRemovalAsAtMain requires a person's subscriber DELETE of the frame's session to answer as
// at main while the turn-on is pending: 204, with the session's legacy follow of the issue gone.
func (f latchFrame) requireRemovalAsAtMain(t *testing.T, what string) {
	t.Helper()
	follow := issueSubscriberBase(f.key) + ".>"
	f.listener.mu.Lock()
	f.listener.interests[f.session] = []string{follow}
	f.listener.mu.Unlock()
	path := "/api/v1/issues/" + f.key + "/subscribers/" + f.session
	response := dispatchRequest(t, f.handler, http.MethodDelete, path, nil, "alice")
	f.listener.mu.Lock()
	kept := slices.Contains(f.listener.interests[f.session], follow)
	f.listener.mu.Unlock()
	if response.Code != http.StatusNoContent || kept {
		t.Fatalf("%s: a person's DELETE %s answered %d %s and left the follow kept %t, want 204 with the follow gone, as at main",
			what, path, response.Code, response.Body.String(), kept)
	}
}

// requireNoRecordBesideALiveOlderRow fails the test where the turn-on record exists beside a live
// row of server_processes below the native removal step's protocol.
func requireNoRecordBesideALiveOlderRow(t *testing.T, database *store.Store) {
	t.Helper()
	var recorded, olderLive bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select from native_removal_latch),
			exists (select from server_processes where native_removal_protocol < $1 and heartbeat_at > now() - make_interval(secs => $2))`,
		processes.NativeRemovalProtocol, processes.LiveWindow.Seconds()).Scan(&recorded, &olderLive); err != nil {
		t.Fatalf("read the record and the live older rows: %v", err)
	}
	if recorded && olderLive {
		t.Fatal("the turn-on record exists beside a live row below the native removal step's protocol")
	}
}

// waitsOnAdvisoryLock reports whether the backend pid waits on an advisory lock.
func waitsOnAdvisoryLock(t *testing.T, database *store.Store, pid uint32) bool {
	t.Helper()
	var waiting bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select from pg_stat_activity where pid = $1 and `+lockwaittest.WaitingOn("advisory")+`)`, pid).Scan(&waiting); err != nil {
		t.Fatalf("read whether backend %d waits on an advisory lock: %v", pid, err)
	}
	return waiting
}

// pendingProcess is the pending fact of the live row instance of an older build, whose heartbeat is
// heartbeatAt.
func pendingProcess(instance string, heartbeatAt time.Time) TurnOnFact {
	return TurnOnFact{Fact: turnOnFactBelowProtocol, Process: instance, Commit: olderBuildCommit, At: &heartbeatAt}
}

// Dispatch writes the turn-on record only once every fact of the turn-on holds, at a scheduled try
// of the latch's minute tick after the process serves: each row starts a server whose latch has the
// setting on, on a database of its own with no record, seeds the record of unproven session
// removals as fixed instants against the write's time, turnOnWriteAt, 12:00 UTC of 21 December
// 2026, at which its latch judges the facts and writes its heartbeat, moves the latch's fake clock
// past its next try, and reads the /healthz object (Latch.Healthz given a read of the record) and
// the database. The write's last complete UTC day starts at 00:00 UTC of 20 December. Where a fact
// does not hold, the record is not written, /healthz names the fact as pending and the step stays
// off, and a person's subscriber DELETE answers as at main.
func TestTheTurnOnRecordWaitsForDispatchsOwnFacts(t *testing.T) {
	t.Parallel()

	// (a) Every fact holds: the prefix is set, only one kind's DELETE is recorded, at 23:59:59 UTC
	// of 19 December, a second before the day, the start time and the span's start are 2 days old,
	// and the one live process is of this build. The first answer once the process serves reports
	// the step off, and the first scheduled try writes the record, after which /healthz reports the
	// step on.
	t.Run("a_every_fact_holds", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		seedFactsHeldAt(t, database, turnOnWriteAt)
		seedUnprovenRemovalAt(t, database, unprovenRemovalTransition, utc(t, "2026-12-19T23:59:59Z"))
		registerThisBuild(t, database)
		frame := newTurnOnFrame(t, database, database, heldAtWrite)
		requireHealthz(t, "the first answer once the process serves", turnOnHealthz(t, frame.latch, database), false)
		requireTurnOnRecord(t, database, false, "before the first scheduled try")
		frame.serving.tick(t)
		requireTurnOnRecord(t, database, true, "after the first scheduled try")
		requireHealthz(t, "the answer after the write", turnOnHealthz(t, frame.latch, database), true)
	})

	// (b) DISPATCH_INBOX_PREFIX is unset.
	t.Run("b_prefix_unset", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		seedFactsHeldAt(t, database, turnOnWriteAt)
		frame := newTurnOnFrame(t, database, database, latchOptions{setting: true, at: &turnOnWriteAt})
		frame.serving.tick(t)
		requireTurnOnRecord(t, database, false, "with the prefix unset")
		requireHealthz(t, "with the prefix unset", turnOnHealthz(t, frame.latch, database), false, TurnOnFact{Fact: turnOnFactInboxPrefix})
		frame.requireRemovalAsAtMain(t, "with the prefix unset")
	})

	// (c) For each kind of credential, the pod's own store holds such a DELETE, made through the
	// server and its time then set to 00:00:00 UTC of 20 December, the start of the last complete
	// UTC day, which a restarted latch reads back and names with its kind and time.
	for _, kind := range []struct {
		name   string
		origin map[string]any
		other  bool
	}{
		{name: unprovenRemovalTransition},
		{name: unprovenRemovalTmux, origin: tmuxPaneOrigin},
		{name: unprovenRemovalOther, other: true},
	} {
		t.Run("c_"+kind.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedFactsHeldAt(t, database, turnOnWriteAt)
			frame := newTurnOnFrame(t, database, database, heldAtWrite)
			token := "agent-token"
			if kind.other {
				token = personalTokenHolding(t, database)
			}
			frame.listener.mu.Lock()
			frame.listener.interests[frame.session] = []string{issueSubscriberBase(frame.key) + ".>"}
			frame.listener.mu.Unlock()
			path := "/api/v1/issues/" + frame.key + "/subscribers/" + frame.session
			if response := agentRequest(t, frame.handler, http.MethodDelete, path, namingSession(frame.session, kind.origin), token); response.Code != http.StatusNoContent {
				t.Fatalf("the %s DELETE: status=%d body=%s, want 204 as at main", kind.name, response.Code, response.Body.String())
			}
			at := utc(t, "2026-12-20T00:00:00Z")
			if tag, err := database.Pool.Exec(t.Context(), `update unproven_session_removals set last_at = $2 where kind = $1`, kind.name, at); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("set the %s DELETE's time to the day's start: %v, %d rows", kind.name, err, tag.RowsAffected())
			}
			frame.serving.stop()
			restarted := startLatchWith(t, database, heldAtWrite)
			restarted.tick(t)
			requireTurnOnRecord(t, database, false, "with a "+kind.name+" DELETE at the day's start")
			requireHealthz(t, "with a "+kind.name+" DELETE at the day's start", turnOnHealthz(t, restarted.latch, database), false,
				TurnOnFact{Fact: turnOnFactUnprovenRemoval, Kind: kind.name, At: &at})
			frame.requireRemovalAsAtMain(t, "with a "+kind.name+" DELETE at the day's start")
		})
	}

	// (d) The start time is an hour old, and no kind's time is recorded: the start time and the
	// span, which started with it, are named with their times.
	t.Run("d_started_an_hour_ago", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		since := seedRecordingAt(t, database, turnOnWriteAt.Add(-time.Hour), turnOnWriteAt.Add(-time.Hour), turnOnWriteAt.Add(-time.Minute))
		frame := newTurnOnFrame(t, database, database, heldAtWrite)
		frame.serving.tick(t)
		requireTurnOnRecord(t, database, false, "with the start time an hour old")
		requireHealthz(t, "with the start time an hour old", turnOnHealthz(t, frame.latch, database), false,
			TurnOnFact{Fact: turnOnFactStartTime, At: &since.StartedAt}, TurnOnFact{Fact: turnOnFactSpan, At: &since.SpanStartedAt})
		frame.requireRemovalAsAtMain(t, "with the start time an hour old")
	})

	// (d), its second row: the release first served 2 days ago and every process has restarted
	// since. The start time read back from the store is 2 days old, and the record is written.
	t.Run("d_restarted_since", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		seeded := seedRecordingAt(t, database, turnOnWriteAt.Add(-2*day), turnOnWriteAt.Add(-2*day), turnOnWriteAt.Add(-time.Minute))
		startLatchWith(t, database, heldAtWrite).stop()
		frame := newTurnOnFrame(t, database, database, heldAtWrite)
		if read := readRecordingSince(t, database); read == nil || !read.StartedAt.Equal(seeded.StartedAt) {
			t.Fatalf("after the restarts the start row is %+v, want the start time %s read back", read, seeded.StartedAt.Format(time.RFC3339Nano))
		}
		frame.serving.tick(t)
		requireTurnOnRecord(t, database, true, "after a restart with the start time 2 days old")
		requireHealthz(t, "after a restart with the start time 2 days old", turnOnHealthz(t, frame.latch, database), true)
	})

	// (d), its third row: the start time is 00:00:01 UTC of 20 December, a second into the day, and
	// no kind's time is recorded: the start time, which gives the release's day, and the span, which
	// started with it, are named with that time.
	t.Run("d_started_one_second_into_the_day", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		started := utc(t, "2026-12-20T00:00:01Z")
		seedRecordingAt(t, database, started, started, turnOnWriteAt.Add(-time.Minute))
		frame := newTurnOnFrame(t, database, database, heldAtWrite)
		frame.serving.tick(t)
		requireTurnOnRecord(t, database, false, "with the start time a second into the day")
		requireHealthz(t, "with the start time a second into the day", turnOnHealthz(t, frame.latch, database), false,
			TurnOnFact{Fact: turnOnFactStartTime, At: &started}, TurnOnFact{Fact: turnOnFactSpan, At: &started})
		frame.requireRemovalAsAtMain(t, "with the start time a second into the day")
	})

	// (e) The release first served 3 days ago, and a rollback below it left a 2-hour gap in its
	// heartbeats from 02:00 to 04:00 UTC of 20 December, so its latest span starts at 04:00, named;
	// in its second row the gap is from 08:00 to 10:00 UTC of 21 December, the write's own day, so
	// the span starts at 10:00, named.
	for _, row := range []struct {
		name, span string
	}{
		{name: "e_gap", span: "2026-12-20T04:00:00Z"},
		{name: "e_gap_on_the_writes_day", span: "2026-12-21T10:00:00Z"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			span := utc(t, row.span)
			seedRecordingAt(t, database, turnOnWriteAt.Add(-3*day), span, turnOnWriteAt.Add(-time.Minute))
			frame := newTurnOnFrame(t, database, database, heldAtWrite)
			frame.serving.tick(t)
			requireTurnOnRecord(t, database, false, "with the span started at "+row.span)
			requireHealthz(t, "with the span started at "+row.span, turnOnHealthz(t, frame.latch, database), false,
				TurnOnFact{Fact: turnOnFactSpan, At: &span})
			frame.requireRemovalAsAtMain(t, "with the span started at "+row.span)
		})
	}

	// (f) One live row of server_processes is below the step's protocol, as an older build's
	// registration leaves it: it holds the write back, named with its process id and commit; once it
	// lapses out of processes.LiveWindow, the next scheduled try writes the record.
	t.Run("f_live_older_row", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		seedFactsHeldAt(t, database, turnOnWriteAt)
		instance := uuid.NewString()
		if err := registerOlderBuild(t.Context(), database.Pool, instance); err != nil {
			t.Fatalf("register an older build: %v", err)
		}
		row, _ := readRegisteredRow(t, database, instance)
		frame := newTurnOnFrame(t, database, database, heldAtWrite)
		frame.serving.tick(t)
		requireTurnOnRecord(t, database, false, "beside a live older row")
		requireHealthz(t, "beside a live older row", turnOnHealthz(t, frame.latch, database), false, pendingProcess(instance, row.HeartbeatAt))
		frame.requireRemovalAsAtMain(t, "beside a live older row")

		if _, err := database.Pool.Exec(t.Context(), `
			update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1`,
			instance, (processes.LiveWindow + time.Second).Seconds()); err != nil {
			t.Fatalf("lapse the older row: %v", err)
		}
		frame.serving.tick(t)
		requireTurnOnRecord(t, database, true, "once the older row lapsed")
		requireHealthz(t, "once the older row lapsed", turnOnHealthz(t, frame.latch, database), true)
	})

	// (g) A registration below the step's protocol races the write, through the write's test
	// hooks, as a raw insert … on conflict … do update of an older build's form that takes no
	// registry lock, so the gate alone orders the two. The registration first: it holds the gate
	// uncommitted, the write waits for it, and once it commits the write's fleet read finds its row
	// and writes nothing.
	t.Run("g_registration_first", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		seedFactsHeldAt(t, database, turnOnWriteAt)
		begun, read := make(chan uint32, 1), make(chan struct{}, 1)
		options := heldAtWrite
		options.hooks = turnOnHooks{begun: func(pid uint32) { begun <- pid }, read: func() { read <- struct{}{} }}
		frame := newTurnOnFrame(t, database, database, options)
		ctx := t.Context()
		registration, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the racing registration: %v", err)
		}
		testcleanup.Add(t, func() { _ = registration.Rollback(context.Background()) })
		instance := uuid.NewString()
		if err := registerOlderBuild(ctx, registration, instance); err != nil {
			t.Fatalf("the racing registration before the record: %v, want it admitted", err)
		}

		move := moveToTicks(t, frame.serving.fake, 1)
		pid := testwait.Receive(t, "the turn-on write to begin its transaction", begun)
		if _, answered := storetest.WaitForQueuedBehind(t, registration, pid, read); answered {
			t.Log("the turn-on write read the fleet without waiting on the registration's gate")
		}
		if err := registration.Commit(ctx); err != nil {
			t.Fatalf("commit the racing registration: %v", err)
		}
		move.awaitDone(t)
		requireNoRecordBesideALiveOlderRow(t, database)
		requireTurnOnRecord(t, database, false, "after a registration that took the gate first")
		row, _ := readRegisteredRow(t, database, instance)
		requireHealthz(t, "after a registration that took the gate first", turnOnHealthz(t, frame.latch, database), false,
			pendingProcess(instance, row.HeartbeatAt))
	})

	// (g) The write first: it holds its transaction after its fleet read, the raw registration
	// starts and waits on the gate, and the hook lets the write go, all within the write's 1 s
	// bound; the write commits the record, and the trigger then reads it and refuses the
	// registration.
	t.Run("g_write_first", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		seedFactsHeldAt(t, database, turnOnWriteAt)
		entered, release := make(chan struct{}, 1), make(chan struct{})
		options := heldAtWrite
		options.hooks = turnOnHooks{read: func() {
			entered <- struct{}{}
			<-release
		}}
		frame := newTurnOnFrame(t, database, database, options)
		conn, err := database.Pool.Acquire(t.Context())
		if err != nil {
			t.Fatalf("acquire the racing registration's connection: %v", err)
		}
		registrationPID := conn.Conn().PgConn().PID()
		instance := uuid.NewString()
		registered := make(chan error, 1)

		move := moveToTicks(t, frame.serving.fake, 1)
		testwait.Receive(t, "the turn-on write to read the fleet", entered)
		started := time.Now()
		go func(conn *pgxpool.Conn) {
			defer conn.Release()
			registered <- registerOlderBuild(context.Background(), conn, instance)
		}(conn)
		var registrationErr error
		answered := false
		for !answered && !waitsOnAdvisoryLock(t, database, registrationPID) {
			select {
			case registrationErr = <-registered:
				answered = true
			case <-time.After(2 * time.Millisecond):
			}
			if time.Since(started) > turnOnWriteBound {
				close(release)
				t.Fatalf("the racing registration neither waited on the gate nor answered within the write's %v bound", turnOnWriteBound)
			}
		}
		close(release)
		move.awaitDone(t)
		if !answered {
			registrationErr = testwait.Receive(t, "the racing registration to answer", registered)
		}
		requireNoRecordBesideALiveOlderRow(t, database)
		requireRefusedRegistration(t, "a registration that waited on the write's gate", registrationErr, 0)
		requireTurnOnRecord(t, database, true, "after the write that took the gate first")
		if _, found := readRegisteredRow(t, database, instance); found {
			t.Fatalf("server_processes holds the refused registration %s", instance)
		}
	})

	// A gap that a tick's heartbeat has not yet followed: the newest heartbeat is 11 minutes before
	// the write, while the start time and the span's start are 2 days before it. TurnOn, called with
	// no clock move so no tick's heartbeat starts a new span first, names the span with that
	// heartbeat as its time, on its answer and on /healthz, and writes nothing.
	t.Run("stale_heartbeat", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		since := seedRecordingAt(t, database, turnOnWriteAt.Add(-2*day), turnOnWriteAt.Add(-2*day), turnOnWriteAt.Add(-11*time.Minute))
		frame := newTurnOnFrame(t, database, database, heldAtWrite)
		pending, err := frame.latch.TurnOn(t.Context())
		if err != nil {
			t.Fatalf("TurnOn: %v", err)
		}
		span := TurnOnFact{Fact: turnOnFactSpan, At: &since.HeartbeatAt}
		requirePending(t, "TurnOn with the heartbeat 11 minutes old", pending, span)
		requireHealthz(t, "with the heartbeat 11 minutes old", turnOnHealthz(t, frame.latch, database), false, span)
		requireTurnOnRecord(t, database, false, "with the heartbeat 11 minutes old")
	})
}

// The turn-on's one boundary is 00:00 UTC of the UTC calendar day before the write's own, across a
// month's and a leap year's end and whatever zone the write's time is in: the database hands its
// now() back in the process's zone.
func TestTheLastCompleteUTCDayStartsAtMidnightTheDayBefore(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		at   time.Time
		want string
	}{
		{at: utc(t, "2026-12-21T12:00:00Z"), want: "2026-12-20T00:00:00Z"},
		{at: utc(t, "2027-01-01T00:00:00Z"), want: "2026-12-31T00:00:00Z"},
		{at: utc(t, "2028-03-01T23:59:59Z"), want: "2028-02-29T00:00:00Z"},
		{at: utc(t, "2026-12-21T12:00:00Z").In(time.FixedZone("UTC+14", 14*60*60)), want: "2026-12-20T00:00:00Z"},
	} {
		if got := lastCompleteUTCDayStart(row.at); !got.Equal(utc(t, row.want)) {
			t.Errorf("lastCompleteUTCDayStart(%s) = %s, want %s", row.at.Format(time.RFC3339), got.Format(time.RFC3339), row.want)
		}
	}
}

// Where the setting is off, Dispatch never writes the turn-on record: with no record and every
// other fact holding, the scheduled try writes nothing, and /healthz lists nothing pending.
func TestNoTurnOnRecordIsWrittenWithTheSettingOff(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedFactsHeld(t, database)
	frame := newTurnOnFrame(t, database, database, latchOptions{inboxPrefixSet: true})
	frame.serving.tick(t)
	requireTurnOnRecord(t, database, false, "after a scheduled try with the setting off")
	got := turnOnHealthz(t, frame.latch, database)
	if got.Setting {
		t.Fatalf("/healthz native_removal = %+v, want the setting off", got)
	}
	requireHealthz(t, "with the setting off", got, false)
}

// Two servers, each with a latch of its own and a pool of its own, start at once against one
// database with the setting on, no record and every fact holding, and their first tries come in
// one move of their shared fake clock: the database holds exactly one record, each /healthz object
// reports the step on, and neither logs a failure or lists write_failed.
func TestTwoReplicasStartingAtOnceWriteOneTurnOnRecord(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedFactsHeld(t, database)
	fake := clocktest.New(time.Date(2026, time.December, 21, 9, 0, 0, 0, time.UTC))
	logA, loggerA := serverLog()
	logB, loggerB := serverLog()
	second := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	a := startLatchWith(t, database, latchOptions{setting: true, inboxPrefixSet: true, logger: loggerA, fake: fake})
	b := startLatchWith(t, second, latchOptions{setting: true, inboxPrefixSet: true, logger: loggerB, fake: fake})
	moveToTicks(t, fake, 2).awaitDone(t)

	requireTurnOnRecord(t, database, true, "once both replicas tried")
	for _, replica := range []struct {
		name  string
		latch *Latch
		log   *logBuffer
	}{{"A", a.latch, logA}, {"B", b.latch, logB}} {
		requireHealthz(t, "replica "+replica.name, turnOnHealthz(t, replica.latch, database), true)
		if listed := replica.latch.pending.Load(); listed != nil && len(*listed) != 0 {
			t.Fatalf("replica %s's last try lists %+v pending, want nothing", replica.name, *listed)
		}
		for _, level := range []string{"level=WARN", "level=ERROR"} {
			if strings.Contains(replica.log.String(), level) {
				t.Fatalf("replica %s logged a failure:\n%s", replica.name, replica.log.String())
			}
		}
	}
}

// A failed insert of the turn-on record stops nothing and leaves the step off: with the setting on,
// every fact holding and a database user without insert on the record's table, the scheduled try
// writes no record, /healthz names the failed write by its class, write_failed, with no text of the
// database's error, which the log holds whole, and a person's subscriber DELETE answers as at main.
// Once the grant is restored, the next scheduled try writes the record.
func TestAFailedTurnOnRecordInsertLeavesTheStepOff(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedFactsHeld(t, database)
	served := storeOfRoleWithout(t, database, "insert on native_removal_latch")
	logged, logger := serverLog()
	options := held
	options.logger = logger
	frame := newTurnOnFrame(t, database, served, options)
	frame.serving.tick(t)
	requireTurnOnRecord(t, database, false, "after a try whose insert was refused")
	got := turnOnHealthz(t, frame.latch, database)
	requireHealthz(t, "after a try whose insert was refused", got, false, TurnOnFact{Fact: turnOnWriteFailed})
	if encoded := healthzObject(t, got); strings.Contains(strings.ToLower(encodedString(t, encoded)), "permission denied") {
		t.Fatalf("/healthz carries the database's error: %v", encoded)
	}
	if !strings.Contains(logged.String(), "permission denied for table native_removal_latch") {
		t.Fatalf("the failed write's error is not in the log whole:\n%s", logged.String())
	}
	frame.requireRemovalAsAtMain(t, "after a try whose insert was refused")

	role := served.Pool.Config().ConnConfig.User
	if _, err := database.Pool.Exec(t.Context(), "grant insert on native_removal_latch to "+role); err != nil {
		t.Fatalf("restore the insert grant to %s: %v", role, err)
	}
	frame.serving.tick(t)
	requireTurnOnRecord(t, database, true, "once the grant was restored")
	requireHealthz(t, "once the grant was restored", turnOnHealthz(t, frame.latch, database), true)
}

// encodedString is members as JSON text.
func encodedString(t *testing.T, members map[string]any) string {
	t.Helper()
	encoded, err := json.Marshal(members)
	if err != nil {
		t.Fatalf("encode %v: %v", members, err)
	}
	return string(encoded)
}
