package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// outboxKindsRelease names the release whose way back the migration's header carries, as a failure
// to read that block names it.
const outboxKindsRelease = "the release that keeps the outbox's kinds in a table"

// outboxKindKey is the foreign key from outbox.kind to outbox_kinds that 20261203030347 adds in
// place of outbox_kind_check.
const outboxKindKey = "outbox_kind_fkey"

// refusedForItsKind says whether err is the outbox's refusal of a row whose kind outbox_kinds does
// not hold: the foreign key's, SQLSTATE 23503 (outboxKindKey). A database migrated through the
// whole set refuses such a row so, where one below migrations.OutboxKinds refused it by the check
// (23514 on outbox_kind_check).
func refusedForItsKind(err error) bool {
	return refusedBy(err, "23503", outboxKindKey)
}

// runTheOutboxKindsWayBack runs the way back of the outbox kinds' release on conn, as a rollback to
// a release below a migration that writes outbox_kind_check runs it first: migrations.OutboxKinds
// stands above each of them, and the ways back of a rollback run newest first, so the way back of
// the task copies (runTheTaskCopiesWayBack) runs after this one, over the check this one writes
// again from the table's rows.
func runTheOutboxKindsWayBack(t *testing.T, conn *wayBackConn) {
	t.Helper()
	if _, err := conn.run(t, wayBackOf(t, migrations.OutboxKinds, outboxKindsRelease), ""); err != nil {
		t.Fatalf("run the way back of %s, which runs before the way back of every migration below it: %v", outboxKindsRelease, err)
	}
}

// withoutTheKindCheck is shape without its line of outbox_kind_check, whose list the way back
// writes from the table's rows, in the order of their names, so it differs from the list it
// replaced in its order and in each kind a later migration inserted; the test reads the check's
// kinds itself (admittedOutboxKinds).
func withoutTheKindCheck(shape []string) []string {
	return slices.DeleteFunc(slices.Clone(shape), func(line string) bool {
		return strings.HasPrefix(line, "constraint ") && strings.Contains(line, ".outbox_kind_check ")
	})
}

// 20261203030347 puts the outbox's kinds in the table outbox_kinds and holds outbox.kind to it by a
// foreign key, in place of the check outbox_kind_check. The database is one the release before
// wrote, migrated through every version below this one, with a pending row of each kind its check
// admits, each read off the check (admittedOutboxKinds) and each on an issue of its own with a
// payload, an attempt count, a due time and an error of its own. Migrated through this one and no
// later migration, it keeps every row whole, the table holds exactly the kinds the check named,
// forty-one, and the check is gone. After every embedded migration (Migrate) the table holds each
// of the forty-one beside any kind a later migration inserted, the foreign key refuses a row of a
// kind the table does not hold (23503), and a row inserted into the table, as a later migration
// that adds a kind inserts one, admits its kind.
//
// The negative controls are the migration with a kind cut from its rows, which fails the upgrade
// on the pending row of that kind, the migration without the foreign key, where the row of no
// kind is taken, and the migration that keeps the check, which refuses the kind the inserted row
// adds.
func TestMigrationOutboxKindsKeepsEveryRowAndAdmitsTheKindsOfTheTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, migrations.OutboxKinds-1)
	named := admittedOutboxKinds(t, store)
	if len(named) != 41 {
		t.Fatalf("the check below the migration names %d kinds, want the 41 of 20261202072600: %v", len(named), named)
	}
	for i, kind := range named {
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, jsonb_build_object('pending', $1::text), $3, now() + make_interval(mins => $3), $4)`,
			kind, fmt.Sprintf("LEGION-%d", 300+i), i, fmt.Sprintf("attempt %d failed", i)); err != nil {
			t.Fatalf("queue a pending %s row under the release before: %v", kind, err)
		}
	}
	const pendingRows = `select row(id, kind, issue, payload, attempts, next_at, last_error)::text from outbox order by id`
	before := rowsAsText(t, store, pendingRows)

	migrateThrough(t, store, migrations.OutboxKinds)
	if got := rowsAsText(t, store, pendingRows); !slices.Equal(got, before) {
		t.Fatalf("the pending rows after the migration = %v, want the release before's rows whole: %v", got, before)
	}
	held := rowsAsText(t, store, `select kind from outbox_kinds`)
	slices.Sort(held)
	if want := slices.Sorted(slices.Values(named)); !slices.Equal(held, want) {
		t.Fatalf("outbox_kinds after the migration holds %v, want the kinds the check named: %v", held, want)
	}
	const check = `select count(*)::text from pg_constraint where conrelid = 'outbox'::regclass and conname = 'outbox_kind_check'`
	if got := rowsAsText(t, store, check); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("outbox_kind_check after the migration = %v constraints, want none: the foreign key stands in its place", got)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through every embedded migration: %v", err)
	}
	held = rowsAsText(t, store, `select kind from outbox_kinds`)
	for _, kind := range named {
		if !slices.Contains(held, kind) {
			t.Fatalf("outbox_kinds after every embedded migration lacks %s, want each kind the check named among its rows: %v", kind, held)
		}
	}
	if err := queueRowOfKind(store, "nope"); !refusedForItsKind(err) {
		t.Fatalf("queueing a row of a kind that is none = %v, want the foreign key to refuse it (23503)", err)
	}
	const later = "a_later_releases_kind"
	if err := queueRowOfKind(store, later); !refusedForItsKind(err) {
		t.Fatalf("queueing a %s row before the table holds it = %v, want the foreign key to refuse it (23503)", later, err)
	}
	if _, err := store.Pool().Exec(ctx, `insert into outbox_kinds (kind) values ($1) on conflict do nothing`, later); err != nil {
		t.Fatalf("insert the kind %s, as a later migration that adds a kind does: %v", later, err)
	}
	if err := queueRowOfKind(store, later); err != nil {
		t.Fatalf("queue a %s row once the table holds its kind: %v", later, err)
	}
}

// The way back of 20261203030347, the last paragraph of its header (migrations.WayBack), writes
// outbox_kind_check again from the rows of outbox_kinds, so the check admits exactly the kinds the
// table holds, one a later migration inserted among them, and it drops the foreign key, the table
// and the version row. The database is built with every migration below this one, whose shape is
// the store the release before migrated (schemaShape), and then migrated through this one, whose
// shape is the store this migration leaves. Its table then takes a kind a later migration inserts,
// and the outbox a pending row of that kind and one of issue_branch: the check, which validates
// every row of the outbox as it is added, keeps both. The store after the way back is the store the
// release before migrated, but for the check's list, which names the table's kinds in the order of
// their names, the later kind among them. The roll forward applies the file again: the version is
// recorded, and the store is the one this migration left. No step migrates the database above this
// version, so no later migration reaches a shape the test compares.
//
// The negative controls are a way back that writes the task copies' list in place of the table's
// rows, which the pending row of the later kind fails, one that keeps the table, and one that keeps
// the version row, which the roll forward would not apply again.
func TestTheOutboxKindsWayBackWritesTheCheckFromTheTableAndTheMigrationAppliesAgain(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, migrations.OutboxKinds-1)
	released := withoutTheKindCheck(schemaShape(t, store))
	migrateThrough(t, store, migrations.OutboxKinds)
	fresh := schemaShape(t, store)
	const later = "a_later_releases_kind"
	execAll(t, store,
		`insert into outbox_kinds (kind) values ('`+later+`') on conflict do nothing`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('issue_branch', 'LEGION-208', '{"generation": 1}', 0, now(), '')`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('`+later+`', 'LEGION-208', '{}', 0, now(), '')`,
	)
	held := rowsAsText(t, store, `select kind from outbox_kinds`)
	slices.Sort(held)
	if len(held) < 42 || !slices.Contains(held, later) {
		t.Fatalf("outbox_kinds before the way back holds %v, want the migration's 41 kinds and %s", held, later)
	}

	execAll(t, store, wayBackOf(t, migrations.OutboxKinds, outboxKindsRelease))
	admitted := admittedOutboxKinds(t, store)
	slices.Sort(admitted)
	if !slices.Equal(admitted, held) {
		t.Fatalf("the check after the way back admits %v, want exactly the kinds the table held: %v", admitted, held)
	}
	const key = `select count(*)::text from pg_constraint where conrelid = 'outbox'::regclass and conname = $1`
	for _, gone := range []struct {
		what   string
		stands bool
	}{
		{what: "the table outbox_kinds", stands: tableExists(t, store, "outbox_kinds")},
		{what: "the foreign key " + outboxKindKey, stands: !slices.Equal(rowsAsText(t, store, key, outboxKindKey), []string{"0"})},
		{what: "the version row", stands: timesRecorded(t, store, migrations.OutboxKinds) != 0},
	} {
		if gone.stands {
			t.Fatalf("%s stands after the way back, want it gone", gone.what)
		}
	}
	const queued = `select kind || ' ' || issue from outbox order by id`
	if got, want := rowsAsText(t, store, queued), []string{"issue_branch LEGION-208", later + " LEGION-208"}; !slices.Equal(got, want) {
		t.Fatalf("the queued rows after the way back = %v, want %v: the way back deletes no row", got, want)
	}
	if err := queueRowOfKind(store, "nope"); !refusedBy(err, "23514", "outbox_kind_check") {
		t.Fatalf("queueing a row of a kind that is none after the way back = %v, want the check to refuse it (23514), as the release before's does", err)
	}
	if got := withoutTheKindCheck(schemaShape(t, store)); !slices.Equal(got, released) {
		extra, missing := shapeDiff(got, released)
		t.Fatalf("the store after the way back is not the store the release before migrated:\nit holds besides: %q\nit lacks: %q", extra, missing)
	}

	// This later kind has no retained migration to restore it. Its release's way back must
	// remove its pending rows before outbox_kinds is recreated.
	execAll(t, store, `delete from outbox where kind = '`+later+`'`)
	migrateThrough(t, store, migrations.OutboxKinds)
	if got := timesRecorded(t, store, migrations.OutboxKinds); got != 1 {
		t.Fatalf("the version rows after the roll forward = %d, want it recorded again", got)
	}
	if got := schemaShape(t, store); !slices.Equal(got, fresh) {
		extra, missing := shapeDiff(got, fresh)
		t.Fatalf("the store after the roll forward is not the store the migration left:\nit holds besides: %q\nit lacks: %q", extra, missing)
	}
	if got, want := rowsAsText(t, store, queued), []string{"issue_branch LEGION-208"}; !slices.Equal(got, want) {
		t.Fatalf("the queued rows after the roll forward = %v, want %v", got, want)
	}
	if err := queueRowOfKind(store, "nope"); !refusedForItsKind(err) {
		t.Fatalf("queueing a row of a kind that is none after the roll forward = %v, want the foreign key to refuse it (23503)", err)
	}
}

func TestTheOutboxKindsReapplicationKeepsForceStartPublications(t *testing.T) {
	t.Parallel()
	const (
		forceStartVersion = 20261208121431
		requestID         = "b812db76-195c-432d-a076-389a9ce25b14"
		decisions         = `select row(request_id, project, issue, decision)::text from force_start_decisions order by request_id`
		queued            = `select row(o.*)::text from outbox o order by id`
		forceStartRecord  = `select row(v.*)::text from schema_version v where version = $1`
	)
	for _, tc := range []struct {
		name    string
		pending bool
	}{
		{name: "pending_publication", pending: true},
		{name: "no_pending_publication"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := migratedStore(t)
			execAll(t, store, `insert into force_start_decisions (request_id, project, issue, decision) values (
				'`+requestID+`', 'LEGION', 'LEGION-950',
				'{"request":{"request_id":"`+requestID+`","project":"LEGION","issue":"LEGION-950",
					"actor":{"kind":"user","id":"operator@example.test"}},
				  "result":{"request_id":"`+requestID+`","issue":"LEGION-950","state":"started","generation":1},
				  "action":"force-start","decided_at":"2026-12-08T12:14:31Z"}')`)
			beforeDecisions := rowsAsText(t, store, decisions)
			beforeForceStart := rowsAsText(t, store, forceStartRecord, forceStartVersion)
			queue := func(attempts int) int64 {
				t.Helper()
				var id int64
				if err := store.Pool().QueryRow(t.Context(), `insert into outbox
					(kind, issue, payload, attempts, next_at, last_error)
					values ('force_start_publish', 'LEGION-950', jsonb_build_object('request_id', $1::text),
						$2, '2026-12-08T12:14:31Z', 'publication interrupted') returning id`,
					requestID, attempts).Scan(&id); err != nil {
					t.Fatalf("queue force_start_publish: %v", err)
				}
				return id
			}
			var publicationID int64
			if tc.pending {
				publicationID = queue(3)
			}
			beforeOutbox := rowsAsText(t, store, queued)

			conn := openWayBackConn(t, store)
			runTheWaysBackInOrder(t, conn, releaseWayBack{stepCommitsVersion, stepCommitsRelease})
			for _, wayBack := range []releaseWayBack{
				{runPermitVersion, "run permits"},
				{statusWriteIDsVersion, statusWriteIDsRelease},
			} {
				if _, err := conn.run(t, wayBackOf(t, wayBack.version, wayBack.release), "LEGION"); err != nil {
					t.Fatalf("run the way back of %s: %v", wayBack.release, err)
				}
			}
			runTheWaysBackInOrder(t, conn, releaseWayBack{signOffWakeVersion, "sign-off wake"})
			runTheClaimTokenWaysBack(t, conn)
			runTheWaysBackInOrder(t, conn,
				releaseWayBack{checkOfEachMergeVersion, "production check of each merge"},
				releaseWayBack{claimLaunchFailureTimesVersion, claimLaunchFailureTimesRelease},
			)
			runTheReleaseHoldsWayBack(t, conn)
			runTheWaysBackInOrder(t, conn,
				releaseWayBack{claimStartingSinceVersion, claimStartingSinceRelease},
				releaseWayBack{capPromptVersion, capPromptRelease},
				releaseWayBack{stackedMergeSnapshotsVersion, stackedMergeSnapshotsRelease},
				releaseWayBack{treeRunVersion, treeRunRelease},
				releaseWayBack{deliveryBranchVersion, deliveryBranchRelease},
				releaseWayBack{waitedStartsVersion, waitedStartsRelease},
				releaseWayBack{stepWaitVersion, stepWaitRelease},
				releaseWayBack{taskHeldVersion, taskHeldRelease},
				releaseWayBack{claimSessionAgentVersion, claimSessionAgentRelease},
				releaseWayBack{phaseStepKeyVersion, phaseStepKeyRelease},
			)
			runTheOutboxKindsWayBack(t, conn)
			if tableExists(t, store, "outbox_kinds") || timesRecorded(t, store, migrations.OutboxKinds) != 0 {
				t.Fatal("the outbox kinds way back did not remove its table and version")
			}
			checkRetained := func(when string) {
				t.Helper()
				if got := rowsAsText(t, store, decisions); !slices.Equal(got, beforeDecisions) {
					t.Fatalf("immutable decisions %s = %v, want them intact: %v", when, got, beforeDecisions)
				}
				if got := timesRecorded(t, store, forceStartVersion); got != 1 {
					t.Fatalf("Force start version rows %s = %d, want its recorded version retained", when, got)
				}
				if got := rowsAsText(t, store, forceStartRecord, forceStartVersion); !slices.Equal(got, beforeForceStart) {
					t.Fatalf("Force start migration record %s = %v, want the original record: %v", when, got, beforeForceStart)
				}
				if got := rowsAsText(t, store, queued); !slices.Equal(got, beforeOutbox) {
					t.Fatalf("pending publications %s = %v, want them intact: %v", when, got, beforeOutbox)
				}
			}
			checkRetained("after rollback")

			if _, err := store.Migrate(t.Context()); err != nil {
				t.Fatalf("reapply outbox kinds while Force start remains installed: %v", err)
			}
			checkRetained("after reapplication")
			if !tc.pending {
				publicationID = queue(0)
			}
			if err := queueRowOfKind(store, "nope"); !refusedForItsKind(err) {
				t.Fatalf("queue an unknown kind after reapplication: %v, want the foreign key's refusal", err)
			}

			records := record.NewStore()
			if err := Transact(t.Context(), store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var now time.Time
				if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
					return err
				}
				row, claimed, err := records.ClaimRow(ctx, tx, publicationID, now, time.Minute)
				if err != nil {
					return err
				}
				if !claimed {
					return fmt.Errorf("publication %d is not claimable after reapplication", publicationID)
				}
				payload, err := record.DecodeOutboxPayload(row)
				if err != nil {
					return err
				}
				publish, ok := payload.(record.ForceStartPublish)
				if !ok || publish.RequestID != requestID {
					return fmt.Errorf("publication payload = %+v, want request %s", payload, requestID)
				}
				decision, err := records.ForceStartDecision(ctx, tx, publish.RequestID)
				if err != nil {
					return err
				}
				if decision == nil || decision.Request.RequestID != requestID || decision.Result.State != "started" {
					return fmt.Errorf("publication resolved decision %+v, want the retained start", decision)
				}
				return records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken)
			}); err != nil {
				t.Fatalf("consume the Force start publication after reapplication: %v", err)
			}
			if got := rowsAsText(t, store, queued); len(got) != 0 {
				t.Fatalf("publications after consumption = %v, want the consumed row removed", got)
			}
			if got := rowsAsText(t, store, decisions); !slices.Equal(got, beforeDecisions) {
				t.Fatalf("consuming publication changed immutable decisions: got %v, want %v", got, beforeDecisions)
			}
		})
	}
}
