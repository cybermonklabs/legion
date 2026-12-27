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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const olderBuildRegistration = `
	insert into server_processes (instance, commit, dashboard_build, signing_keys, schema_version,
		schema_creatable, embedder_identity, file_store, owner_lock_protocol, legion_state_intake)
	values ($1, $2, '', '{an-older-build-key}', $3, $4, '', false, $5, $6)
	on conflict (instance) do update set heartbeat_at = now()`

const olderBuildCommit = "fedcba9876543210fedcba9876543210fedcba98"

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func registerOlderBuild(ctx context.Context, db execer, instance string) error {
	_, err := db.Exec(ctx, olderBuildRegistration, instance, olderBuildCommit,
		pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol, processes.LegionStateIntake)
	return err
}

type registeredRow struct {
	Protocol    int
	HeartbeatAt time.Time
}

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

const day = 24 * time.Hour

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

func seedFactsHeld(t *testing.T, database *store.Store) {
	t.Helper()
	seedRecording(t, database, 2*day, 2*day, time.Minute)
}

var turnOnWriteAt = time.Date(2026, time.December, 21, 12, 0, 0, 0, time.UTC)

var heldAtWrite = latchOptions{setting: true, inboxPrefixSet: true, at: &turnOnWriteAt}

func utc(t *testing.T, text string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, text)
	if err != nil {
		t.Fatalf("parse %s: %v", text, err)
	}
	return at
}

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

func seedFactsHeldAt(t *testing.T, database *store.Store, at time.Time) {
	t.Helper()
	seedRecordingAt(t, database, at.Add(-2*day), at.Add(-2*day), at.Add(-time.Minute))
}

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

func seedUnprovenRemovalAt(t *testing.T, database *store.Store, kind string, at time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into unproven_session_removals (kind, last_at) values ($1, $2)
		on conflict (kind) do update set last_at = excluded.last_at`, kind, at); err != nil {
		t.Fatalf("seed the %s time of the record of unproven session removals: %v", kind, err)
	}
}

type turnOnFrame struct {
	latchFrame
	database *store.Store
	serving  *servingLatch
}

func newTurnOnFrame(t *testing.T, database, served *store.Store, options latchOptions) turnOnFrame {
	t.Helper()
	serving := startLatchWith(t, served, options)
	return turnOnFrame{latchFrame: newLatchFrameWith(t, database, served, serving.latch, nil), database: database, serving: serving}
}

var held = latchOptions{setting: true, inboxPrefixSet: true}

func turnOnHealthz(t *testing.T, latch *Latch, database *store.Store) NativeRemovalState {
	t.Helper()
	state, err := ReadTurnOnRecord(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("read the turn-on record for /healthz: %v", err)
	}
	return latch.Healthz(RecordRead{State: state, Read: true})
}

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

func requirePending(t *testing.T, what string, got TurnOnPending, want ...TurnOnFact) {
	t.Helper()
	if !samePending(got, want) {
		t.Fatalf("%s: pending = %+v, want %+v", what, got, want)
	}
}

func samePending(got TurnOnPending, want []TurnOnFact) bool {
	return slices.EqualFunc(got, want, func(a, b TurnOnFact) bool {
		sameAt := (a.At == nil) == (b.At == nil) && (a.At == nil || a.At.Equal(*b.At))
		return a.Fact == b.Fact && a.Kind == b.Kind && a.Process == b.Process && a.Commit == b.Commit && sameAt
	})
}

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
		t.Fatalf("%s: a person's DELETE %s answered %d %s and left the follow kept %t, want 204 with the legacy follow gone",
			what, path, response.Code, response.Body.String(), kept)
	}
}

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

func waitsOnAdvisoryLock(t *testing.T, database *store.Store, pid uint32) bool {
	t.Helper()
	var waiting bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select from pg_stat_activity where pid = $1 and `+lockwaittest.WaitingOn("advisory")+`)`, pid).Scan(&waiting); err != nil {
		t.Fatalf("read whether backend %d waits on an advisory lock: %v", pid, err)
	}
	return waiting
}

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
// off, and a person's subscriber DELETE answers 204 with the legacy follow gone.
func TestTheTurnOnRecordWaitsForDispatchsOwnFacts(t *testing.T) {
	t.Parallel()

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
				t.Fatalf("the %s DELETE: status=%d body=%s, want 204", kind.name, response.Code, response.Body.String())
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

	t.Run("i_refused_probe", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		seedFactsHeldAt(t, database, turnOnWriteAt)
		seedUnprovenRemovalAt(t, database, unprovenRemovalTransition, utc(t, "2026-12-19T23:59:59Z"))
		registerThisBuild(t, database)
		seed, public := testnats.User(t)
		server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: []string{"unrelated"}},
			Subscribe: testnats.GrantRules{Allow: []string{removalBusPrefix + ".>"}},
		}})
		conn, err := envoybus.ConnectNativeRemoval(t.Name(), []string{server.URL()}, testnats.SeedOnly(seed), removalBusPrefix)
		if err != nil {
			t.Fatalf("connect the remover: %v", err)
		}
		testcleanup.Add(t, conn.Close)
		remover := NewBusNativeRemoval(conn, removalBusIdentity, nil)
		probes := remover.Probe(t.Context())
		if probes.Unfollow.Result != probeRefused || probes.Unfollow.At == nil {
			t.Fatalf("unfollow probe = %+v, want refused with its time", probes.Unfollow)
		}
		frame := newTurnOnFrame(t, database, database, heldAtWrite)
		frame.latch.SetProbes(probes)
		frame.serving.tick(t)
		requireTurnOnRecord(t, database, true, "with a refused unfollow probe and every fact of (a) held")
		got := turnOnHealthz(t, frame.latch, database)
		requireHealthz(t, "after the write with a refused unfollow probe", got, true)
		if got.Probe.Result != probeRefused || got.Probe.At == nil {
			t.Fatalf("/healthz probe = %+v, want refused with its time kept", got.Probe)
		}
	})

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
// database's error, which the log holds whole, and a person's subscriber DELETE answers 204.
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

func encodedString(t *testing.T, members map[string]any) string {
	t.Helper()
	encoded, err := json.Marshal(members)
	if err != nil {
		t.Fatalf("encode %v: %v", members, err)
	}
	return string(encoded)
}
