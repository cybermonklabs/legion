package store

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

var sliceRoundTripVersions = []int{
	ownerStepsVersion, taskHeldVersion, stepRunWaitsVersion, 20261211130303, savedStartPullVersion,
	idleReleaseRemovedVersion, suspensionRemovedVersion, backstopWakesRemovedVersion,
	claimSuspensionRemovedVersion,
	pauseStopsOfTheControllerVersion, stopRuleMarksRemovedVersion, claimsOverVersion, endKeptTaskVersion,
	claimsReleaseStoppedVersion, unownedReleaseRemovedVersion,
	admissionSlotReservationsVersion,
	roundAndCloseReadNothingVersion,
}

const deliveryShimRecordVersion = 20261215202014

const admissionSlotReservationsVersion = 20261228153518

const (
	suspensionRemovedVersion    = 20261225235259
	backstopWakesRemovedVersion = 20261225235300
	stopRuleMarksRemovedVersion = 20261225235303
)

func databaseState(t *testing.T, store *Store) []string {
	t.Helper()
	state := schemaShape(t, store)
	state = append(state, rowsAsText(t, store, `select 'trigger ' || pg_get_triggerdef(tg.oid) from pg_trigger tg
		join pg_class c on c.oid = tg.tgrelid where c.relnamespace = current_schema()::regnamespace and not tg.tgisinternal`)...)
	tables := rowsAsText(t, store, `select table_name::text from information_schema.tables
		where table_schema = current_schema() and table_type = 'BASE TABLE' and table_name <> 'schema_version' order by 1`)
	if len(tables) == 0 {
		t.Fatal("the database holds no table: the state read nothing")
	}
	for _, table := range tables {
		for _, row := range rowsAsText(t, store, `select row(t.*)::text from `+pgx.Identifier{table}.Sanitize()+` t order by 1`) {
			state = append(state, "row "+table+" "+row)
		}
	}
	slices.Sort(state)
	return state
}

func roundTrip(t *testing.T, store *Store, version int, block string) (backExtra, backMissing, againExtra, againMissing []string) {
	t.Helper()
	before := databaseState(t, store)
	if applied := migrateThrough(t, store, version); applied != 1 {
		t.Fatalf("the migration up applied %d migrations, want %d alone", applied, version)
	}
	after := databaseState(t, store)
	if extra, missing := shapeDiff(after, before); len(missing) == 0 && slices.Equal(extra, []string{"version " + strconv.Itoa(version)}) {
		t.Logf("migration %d changed nothing an empty database holds but its version row: the round trip compares that row alone", version)
	}
	if err := runWayBack(t, store, strings.ReplaceAll(block, "<PROJECT>", "LEGION")); err != nil {
		t.Fatalf("run the way back of %d: %v", version, err)
	}
	backExtra, backMissing = shapeDiff(databaseState(t, store), before)
	if applied := migrateThrough(t, store, version); applied != 1 {
		t.Fatalf("the migration up again applied %d migrations, want %d alone", applied, version)
	}
	againExtra, againMissing = shapeDiff(databaseState(t, store), after)
	return backExtra, backMissing, againExtra, againMissing
}
func TestTheAdmissionReservationWayBackKeepsPendingCapacity(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, admissionSlotReservationsVersion)
	ctx := t.Context()
	if _, err := st.pool.Exec(ctx, `insert into issues
		(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'Waiting for admission', 'admitted', 2, 'todo', 'A', 8)`); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := st.pool.QueryRow(ctx, `insert into admission_slot_reservations
		(issue, tree, generation, dispatch_revision, slot_index, reserved_at)
		values ('LEGION-1', 'LEGION-1', 2, 8, 0, now()) returning id::text`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	back, err := migrations.WayBack(admissionSlotReservationsVersion)
	if err != nil {
		t.Fatal(err)
	}
	if err = runWayBack(t, st, back); err == nil || !strings.Contains(err.Error(), "admission slot reservations are still pending") {
		t.Fatalf("rollback with a pending slot returned %v", err)
	}
	var persisted string
	if err := st.pool.QueryRow(ctx, `select id::text from admission_slot_reservations where issue = 'LEGION-1'`).Scan(&persisted); err != nil || persisted != id {
		t.Fatalf("pending reservation after refusal = %q (%v), want %q", persisted, err, id)
	}
}

func TestEachWayBackRestoresTheDatabaseBeforeItsMigration(t *testing.T) {
	t.Parallel()
	for _, version := range sliceRoundTripVersions {
		t.Run(strconv.Itoa(version), func(t *testing.T) {
			t.Parallel()
			block, err := migrations.WayBack(version)
			if errors.Is(err, migrations.ErrNoWayBack) {
				t.Logf("migration %d carries no way back by its header, so a rollback past it runs nothing for it", version)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			store := emptyStore(t)
			migrateThrough(t, store, version-1)
			backExtra, backMissing, againExtra, againMissing := roundTrip(t, store, version, block)
			if len(backExtra)+len(backMissing) != 0 {
				t.Errorf("after the way back of %d the database holds %q it did not before, and lacks %q", version, backExtra, backMissing)
			}
			if len(againExtra)+len(againMissing) != 0 {
				t.Errorf("after %d up again the database holds %q it did not after the first, and lacks %q", version, againExtra, againMissing)
			}
		})
	}
	t.Run(strconv.Itoa(deliveryShimRecordVersion), func(t *testing.T) {
		t.Parallel()
		block, err := migrations.WayBack(deliveryShimRecordVersion)
		if err != nil {
			t.Fatal(err)
		}
		store := emptyStore(t)
		migrateThrough(t, store, deliveryShimRecordVersion-1)
		backExtra, backMissing, againExtra, againMissing := roundTrip(t, store, deliveryShimRecordVersion, block)
		if len(backExtra)+len(backMissing) != 0 {
			t.Errorf("after the way back of %d the database holds %q it did not before, and lacks %q",
				deliveryShimRecordVersion, backExtra, backMissing)
		}
		if len(againExtra)+len(againMissing) != 0 {
			t.Errorf("after %d up again the database holds %q it did not after the first, and lacks %q",
				deliveryShimRecordVersion, againExtra, againMissing)
		}
	})
	t.Run("control: a way back that leaves shim_record standing", func(t *testing.T) {
		t.Parallel()
		extra, _ := brokenWayBack(t, deliveryShimRecordVersion, "the release whose delivery stores the shim's record",
			"alter table pending_task_deliveries drop column if exists shim_record;")
		if !slices.ContainsFunc(extra, func(line string) bool { return strings.HasPrefix(line, "column pending_task_deliveries.shim_record ") }) {
			t.Fatalf("the broken way back left %q beside the database before it, want the shim_record column reported", extra)
		}
	})
	t.Run("control: a way back that makes pod_resumes again with no clock trigger", func(t *testing.T) {
		t.Parallel()
		_, missing := brokenWayBack(t, idleReleaseRemovedVersion, idleReleaseRemovedRelease,
			"create trigger pod_resumes_clock_from_at before insert on pod_resumes for each row execute function pod_resumes_clock_from_at();")
		if !slices.ContainsFunc(missing, func(line string) bool {
			return strings.HasPrefix(line, "trigger CREATE TRIGGER pod_resumes_clock_from_at ")
		}) {
			t.Fatalf("the broken way back left the database lacking %q of the one before it, want pod_resumes' clock trigger reported", missing)
		}
	})
}

func brokenWayBack(t *testing.T, version int, what, take string) (extra, missing []string) {
	t.Helper()
	block := wayBackOf(t, version, what)
	broken := strings.Replace(block, take, "", 1)
	if broken == block {
		t.Fatalf("the way back of %d holds no %q to cut out", version, take)
	}
	store := emptyStore(t)
	migrateThrough(t, store, version-1)
	before := databaseState(t, store)
	migrateThrough(t, store, version)
	if err := runWayBack(t, store, broken); err != nil {
		t.Fatalf("run the broken way back of %d: %v", version, err)
	}
	return shapeDiff(databaseState(t, store), before)
}

// These ways back forget their migration versions but keep data the old
// release can ignore. Require those catalog entries to survive the rollback.
func keptAfterSliceRollback(line string) bool {
	if cancelledCloseSeqKept(line) {
		return true
	}
	switch line {
	case "column claims.start_kind text NO ''::text",
		"column claims.stopped_start_row bigint NO 0",
		"column issues.stopped_by text NO ''::text",
		"constraint claims.claims_start_kind_not_null NOT NULL start_kind",
		"constraint claims.claims_stopped_start_row_not_null NOT NULL stopped_start_row",
		"constraint issues.issues_stopped_by_not_null NOT NULL stopped_by",
		"constraint dispatch_issues.dispatch_issues_cancelled_close_seq_not_null NOT NULL cancelled_close_seq":
		return true
	default:
		return false
	}
}

func TestTheSlicesWaysBackFromThisReleaseLeaveTheReleaseBeforeAndRollForward(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	releaseBefore := emptyStore(t)
	migrateThrough(t, releaseBefore, idleReleaseRemovedVersion-1)
	applyNoWayBackAbove(t, releaseBefore, idleReleaseRemovedVersion-1, 0)
	want := databaseState(t, releaseBefore)
	// The earlier daemon ignores the recovery version. Keep it recorded so a roll
	// forward does not clear markers for notices the controller already received.
	want = append(want, "version "+strconv.Itoa(quietTreeNoticeRecoveryVersion))

	store := emptyStore(t)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	head := databaseState(t, store)
	if extra, missing := shapeDiff(head, want); !slices.ContainsFunc(slices.Concat(extra, missing), func(line string) bool {
		return !strings.HasPrefix(line, "version ")
	}) {
		t.Fatalf("this release's database differs from the release before's in its versions alone (%q, %q): the comparison cannot see the slice's schema", extra, missing)
	}
	for _, line := range head {
		if keptAfterSliceRollback(line) && !slices.Contains(want, line) {
			want = append(want, line)
		}
	}
	// The retro way back restores the original nullability, constraints and index.
	retroSchema := emptyStore(t)
	migrateThrough(t, retroSchema, migrations.TaskRetros)
	for _, line := range schemaShape(t, retroSchema) {
		if severalMergesRollbackResidue(line) && !slices.Contains(want, line) {
			want = append(want, line)
		}
	}
	// The way back of migrations.GitHubReadRowsRemoved keeps the marks that migration wrote of the merge
	// reads it deleted (source migrations.MergeReadUpgradeCaptureSource), in the columns of the release
	// before's processed_events. That release names no such source. The roll forward needs the marks: the
	// deleted reads do not come back, the migration writes no mark twice, and the boot asks once about
	// each issue that a mark names.
	want = append(want, rowsAsText(t, store, `select 'row processed_events ' || row(source, event_id, processed_at)::text
		from processed_events where source = $1`, migrations.MergeReadUpgradeCaptureSource)...)
	slices.Sort(want)
	runTheWaysBack(t, openWayBackConn(t, store), idleReleaseRemovedVersion-1, 0, "LEGION")
	if extra, missing := shapeDiff(databaseState(t, store), want); len(extra)+len(missing) != 0 {
		t.Fatalf("after the slice's ways back the database holds %q the release before's does not, and lacks %q", extra, missing)
	}
	execAll(t, store, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('supervise', 'LEGION-1',
		'{"op":"start","tree":"LEGION-1","role":"implementer","generation":1,"task":"The backstop came due.","wakeKind":"backstop","wakeDetail":"the backstop of LEGION-1"}',
		0, now(), '')`)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the ways back: %v", err)
	}
	if left := rowsAsText(t, store, `select payload::text from outbox where payload->>'wakeKind' = 'backstop'`); len(left) != 0 {
		t.Fatalf("after the roll forward the outbox still holds the backstop's wake %q, which this release refuses to decode", left)
	}
	if extra, missing := shapeDiff(databaseState(t, store), head); len(extra)+len(missing) != 0 {
		t.Fatalf("after the roll forward the database holds %q this release's does not, and lacks %q", extra, missing)
	}
}

func TestIdleReleaseRemovalAndRollbackAfterTheTreeFence(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, treeFenceVersion-1)
	applyVersion(t, st, treeFenceVersion)
	if got := fenceTriggers(t, st); got != treeFenceTriggers {
		t.Fatalf("before removal: %d fence triggers, want %d", got, treeFenceTriggers)
	}
	applyVersion(t, st, idleReleaseRemovedVersion)
	const afterRemoval = treeFenceTriggers - 5*2
	if got := fenceTriggers(t, st); got != afterRemoval {
		t.Fatalf("after removal: %d fence triggers, want %d", got, afterRemoval)
	}
	execAll(t, st, wayBackOf(t, idleReleaseRemovedVersion, idleReleaseRemovedRelease))
	if got := fenceTriggers(t, st); got != treeFenceTriggers {
		t.Fatalf("after rolling back removal: %d fence triggers, want %d", got, treeFenceTriggers)
	}
}
