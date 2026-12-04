package store

import (
	"errors"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const taskNumbersVersion = 20261202105859

const taskNumbersRelease = "the release that adds task numbers"

// Store and reopen each claim and delivery field, including the window's watermark.
func TestTaskNumberSurvivesAStoreRestartWithEveryColumn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-implementer")
	want.State = supervise.StateWorking
	want.TaskWritten, want.TaskTaken, want.TaskFinished, want.TaskFinishedSession = 7, 7, 6, "ses_implementer"
	want.TaskSeenRevision = supervise.TaskRevision{Epoch: "first-epoch", Revision: 41}
	want.TaskWrittenRevision = supervise.TaskRevision{Epoch: "next-epoch", Revision: 42}
	want.TaskTakeState = supervise.TakeAccepted
	want.TurnOutcomes = []supervise.TurnOutcome{{Generation: 4, Sequence: 3}}
	want.TurnOutcomeMark = supervise.TurnOutcomeKey{Generation: 4, Sequence: 2}
	want.Pending = &supervise.Delivery{
		ID: "outbox:71", Task: "Implement the change.", Phase: phase.Implementing,
		Generation: 4, Entry: 3, QueuedAt: at(1), ConfirmedAt: at(2),
		Number: 7, Origin: "phase-start", TakenText: "Your last turn was interrupted.\n\nImplement the change.",
		TurnStarted: true, TakeTold: supervise.Sentences{Abandoned: true, Ended: true},
	}
	if err := st.PutClaimAndDelivery(ctx, want, *want.Pending); err != nil {
		t.Fatal(err)
	}
	sameClaim(t, onlyClaim(t, reopenStore(t, st)), want)

	queued := *want.Pending
	queued.ID, queued.Number, queued.Origin, queued.TakenText = "outbox:72", 8, "wake", ""
	queued.ConfirmedAt, queued.TurnStarted, queued.TakeTold = time.Time{}, false, supervise.Sentences{}
	want.Pending = &queued
	want.TaskWritten, want.TaskTakeState = 8, supervise.TakeMade
	if err := st.PutClaimAndDelivery(ctx, want, queued); err != nil {
		t.Fatal(err)
	}
	sameClaim(t, onlyClaim(t, reopenStore(t, st)), want)

	over := want
	over.TaskWritten = math.MaxUint64
	var refused *supervise.RowRefusedError
	if err := st.PutClaim(ctx, over); !errors.As(err, &refused) || refused.Rule != supervise.RuleBigintFit {
		t.Fatalf("PutClaim with a task number outside bigint = %v, want a row refusal", err)
	}
	queued.Number = math.MaxUint64
	if err := st.PutDelivery(ctx, want.Token, queued); !errors.As(err, &refused) || refused.Rule != supervise.RuleBigintFit {
		t.Fatalf("PutDelivery with a task number outside bigint = %v, want a row refusal", err)
	}
	queued.Number = 8
	sameClaim(t, onlyClaim(t, st), want)
}

func TestDeathOutOfMemorySurvivesAStoreRestart(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-implementer")
	want.DeathCharged = true
	for _, tc := range []struct {
		name, cause string
	}{
		{"without a cause", ""},
		{"with a cause", "the roles container reached its memory limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want.EndedWork = supervise.EndedWork{Cause: tc.cause, DeathOutOfMemory: true}
			if err := st.PutClaim(t.Context(), want); err != nil {
				t.Fatal(err)
			}
			reopened := reopenStore(t, st)
			got, found, err := reopened.ReadClaim(t.Context(), want.Token)
			if err != nil || !found {
				t.Fatalf("ReadClaim = found %t, err %v", found, err)
			}
			if e := got.EndedWork; e.Cause != tc.cause || !e.DeathOutOfMemory || e.Tells() != (tc.cause != "") {
				t.Fatalf("stored end = %+v; want cause %q, out-of-memory mark and no telling without a cause", e, tc.cause)
			}
		})
	}
}

func TestMigrationTaskNumbersAddsTheTakeColumnsAndFillsOnlyTurnStarted(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateAllButTaskNumbers(t, st)
	execTaskNumbersSQL(t, st, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('confirmed', 'legion', 'LEGION-209', 'LEGION-209', 'implementer', 1, 'ses_done', '', 'working', 1, 0, 0, 0, 0),
		       ('queued', 'legion', 'LEGION-209', 'LEGION-209', 'tester', 1, 'ses_waiting', '', 'ready', 1, 0, 0, 0, 0),
		       ('served', 'legion', 'LEGION-209', 'LEGION-209', 'reviewer', 1, 'ses_review', '', 'idle', 1, 0, 0, 0, 0)`)
	execTaskNumbersSQL(t, st, `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, queued_at, confirmed_at, delivered_at, marked_by, prompted)
		values ('confirmed', 'outbox:1', 'Implement.', 'implementing', 1, now(), now(), now(), 'outbox:1', true),
		       ('queued', 'outbox:2', 'Test.', 'testing', 1, now(), null, null, '', false)`)
	execTaskNumbersSQL(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', 'LEGION-209', '{}', 0, now(), '')`)
	applyTaskNumbers(t, st)

	const claims = `select row(token, task_written, task_taken, task_finished, task_finished_session, task_seen_epoch,
		task_seen_revision, task_take_state, task_written_epoch, task_written_revision)::text from claims order by token`
	if got, want := rowsAsText(t, st, claims), []string{`(confirmed,0,0,0,"","",0,"","",0)`, `(queued,0,0,0,"","",0,"","",0)`, `(served,0,0,0,"","",0,"","",0)`}; !slices.Equal(got, want) {
		t.Errorf("claims after migration = %v, want %v", got, want)
	}
	const deliveries = `select row(claim_token, number, origin, taken_text, turn_started, take_told, delivered_at is not null, marked_by, prompted)::text
		from pending_task_deliveries order by claim_token`
	if got, want := rowsAsText(t, st, deliveries), []string{`(confirmed,0,"","",t,{},t,outbox:1,t)`, `(queued,0,"","",f,{},f,"",f)`}; !slices.Equal(got, want) {
		t.Errorf("deliveries after migration = %v, want %v", got, want)
	}
	if got := rowsAsText(t, st, `select origin from outbox`); !slices.Equal(got, []string{""}) {
		t.Errorf("outbox origins = %q, want one empty origin", got)
	}
}

func TestMigrationTaskNumbersWayBackLetsTheReleaseBeforeReadAndReArmsTheFill(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateAllButTaskNumbers(t, st)
	execTaskNumbersSQL(t, st, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, failure_cause, pending_cause, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('failed', 'legion', 'LEGION-209', 'LEGION-209', 'implementer', 1, 'ses_failed', '', 'failed', 'never_registered', '', 0, 0, 0, 0),
		       ('launching', 'legion', 'LEGION-209', 'LEGION-209', 'tester', 1, 'ses_launching', '', 'launching', '', 'never_registered', 0, 0, 0, 0)`)
	execTaskNumbersSQL(t, st, `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, queued_at, confirmed_at, delivered_at, marked_by, prompted)
		values ('failed', 'outbox:1', 'Implement.', 'implementing', 1, now(), now(), now(), 'outbox:1', true)`)
	execTaskNumbersSQL(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('supervise', 'LEGION-209', '{"op":"start","tree":"LEGION-209","role":"implementer","generation":1,"phase":"implementing","task":"Implement."}', 0, now(), ''),
		('merge_forward', 'LEGION-209', '{"role":"implementer","step":"ask","head":"c0de","base":"main","phase":"testing","pullRequest":42,"why":"required-check-not-green","sentLaunch":1}', 0, now(), '')`)

	// Compare the complete rows against the schema immediately before the migration. The
	// current binary's claim read names the added columns; it cannot run after they are dropped.
	const claims = `select row_to_json(c)::text from claims c order by token`
	const deliveries = `select row_to_json(d)::text from pending_task_deliveries d order by claim_token`
	const outbox = `select row_to_json(o)::text from outbox o order by id`
	beforeClaims, beforeDeliveries, beforeOutbox := rowsAsText(t, st, claims), rowsAsText(t, st, deliveries), rowsAsText(t, st, outbox)
	applyTaskNumbers(t, st)
	execTaskNumbersSQL(t, st, `update claims set failure_cause = 'never_reconnected', task_written = 7 where token = 'failed'`)
	execTaskNumbersSQL(t, st, `update claims set pending_cause = 'never_reconnected' where token = 'launching'`)
	execTaskNumbersSQL(t, st, `update pending_task_deliveries set number = 7, turn_started = false, origin = 'wake'`)
	execTaskNumbersSQL(t, st, `update outbox set origin = 'phase-start' where kind = 'supervise'`)
	back := wayBackOf(t, taskNumbersVersion, taskNumbersRelease)
	for range 2 {
		if _, err := st.pool.Exec(ctx, back, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run the task numbers way back: %v", err)
		}
	}
	for _, check := range []struct {
		query string
		want  []string
	}{{claims, beforeClaims}, {deliveries, beforeDeliveries}, {outbox, beforeOutbox}} {
		if got := rowsAsText(t, st, check.query); !slices.Equal(got, check.want) {
			t.Errorf("%s after way back = %q, want %q", check.query, got, check.want)
		}
	}

	rows, err := st.pool.Query(ctx, `select kind, issue, payload from outbox order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatal(err)
		}
		if _, err := record.DecodeOutboxPayload(row); err != nil {
			t.Fatalf("decode %s after way back: %v", row.Kind, err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	applyTaskNumbers(t, st)
	if got, want := rowsAsText(t, st, `select row(number, origin, turn_started)::text from pending_task_deliveries`), []string{`(0,"",t)`}; !slices.Equal(got, want) {
		t.Errorf("delivery after roll forward = %v, want %v", got, want)
	}
}

// migrateAllButTaskNumbers applies every embedded migration but 20261202105859_task_numbers, in
// version order: the schema a database holds in the release before this one, whose migrations
// with higher version numbers it already holds.
func migrateAllButTaskNumbers(t *testing.T, st *Store) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version == taskNumbersVersion {
			continue
		}
		if _, err := st.apply(t.Context(), migration); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
}

// runTheTaskNumbersWayBack runs the way back of 20261202105859_task_numbers on conn, as a rollback
// to a release below it runs it after the ways back of the migrations above it and before those
// below it.
func runTheTaskNumbersWayBack(t *testing.T, conn *wayBackConn) {
	t.Helper()
	if _, err := conn.run(t, wayBackOf(t, taskNumbersVersion, taskNumbersRelease), ""); err != nil {
		t.Fatalf("run the way back of %s: %v", taskNumbersRelease, err)
	}
}

func execTaskNumbersSQL(t *testing.T, st *Store, statement string) {
	t.Helper()
	if _, err := st.pool.Exec(t.Context(), statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func applyTaskNumbers(t *testing.T, st *Store) {
	t.Helper()
	if got, err := st.Migrate(t.Context()); err != nil || got != 1 {
		t.Fatalf("Migrate = %d, %v; want just migration %d", got, err, taskNumbersVersion)
	}
}
