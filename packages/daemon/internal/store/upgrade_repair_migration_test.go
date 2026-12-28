package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const oldReleaseNewestVersion = 20261223125516

func upgradeRepairMigration(t *testing.T) migrations.Migration {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == migrations.UpgradeRepair })
	if at < 0 {
		t.Fatalf("no embedded migration is version %d", migrations.UpgradeRepair)
	}
	return all[at]
}

func everyMigrationBut(t *testing.T, version int) []migrations.Migration {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	return slices.DeleteFunc(all, func(m migrations.Migration) bool { return m.Version == version })
}

func cutoverRows(t *testing.T, st *Store) []string {
	t.Helper()
	return rowsAsText(t, st, `select state || ' ' || admission_contract || ' ' ||
		(select string_agg(distinct value, ',') from jsonb_each_text(capture)) || ' ' ||
		(select count(*) from jsonb_object_keys(capture))::text from upgrade_cutover order by written_at`)
}

func leaderAdmissionRefused(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "LGA01"
}

func TestTheUpgradeRepairWritesOneNativeCutoverWhereNoLossyVersionIsPending(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	want := []string{"native " + pg.LeaderAdmissionContract + " unavailable_history 14"}
	if got := cutoverRows(t, st); !slices.Equal(got, want) {
		t.Fatalf("cutover rows of a store migrated from empty = %q, want %q", got, want)
	}
	if _, err := st.pool.pg.Migrate(t.Context(), []migrations.Migration{upgradeRepairMigration(t)}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(t.Context(), upgradeRepairMigration(t).SQL); err != nil {
		t.Fatalf("run the repair migration again at its place: %v", err)
	}
	if got := cutoverRows(t, st); !slices.Equal(got, want) {
		t.Fatalf("cutover rows after the repair ran again = %q, want the one row %q", got, want)
	}
}

func TestTheUpgradeRepairRunsOnTheOldReleasesStoreBeforeItsLossyVersionsAndAgainAfterThem(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, oldReleaseNewestVersion)
	execAll(t, st, `insert into project_pauses (id, project, began_at, by_kind, reason)
		values (1, 'TEST', now() - interval '1 hour', 'operator', 'a pause the old release opened')`)
	repair := upgradeRepairMigration(t)
	if _, err := st.Pool().Exec(ctx, repair.SQL); err != nil {
		t.Fatalf("run the repair migration on the old release's store: %v", err)
	}
	if got := cutoverRows(t, st); len(got) != 0 {
		t.Fatalf("cutover rows while lossy versions are pending = %q, want none: the conversion writes its own", got)
	}
	if got := rowsAsText(t, st, `select holds_controller::text from project_pauses order by id`); !slices.Equal(got, []string{"false"}) {
		t.Fatalf("the old release's operator pause holds the controller = %q, want false", got)
	}
	if _, err := st.migrate(ctx, everyMigrationBut(t, 0)); err != nil {
		t.Fatalf("migrate the rest with the repair at its place: %v", err)
	}
	if got := rowsAsText(t, st, `select holds_controller::text from project_pauses order by id`); !slices.Equal(got, []string{"false"}) {
		t.Fatalf("after the lossy versions the old pause holds the controller = %q, want false still", got)
	}
	if got := cutoverRows(t, st); len(got) != 1 {
		t.Fatalf("cutover rows after the whole set = %q, want one", got)
	}
}

func TestTheUpgradeRepairRunsAheadOnAStoreBeforeTheTreeFenceAndFencesItsTablesAtItsPlace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, 20261222035058-1)
	repairTriggers := `select tg.tgname::text from pg_trigger tg join pg_class c on c.oid = tg.tgrelid
		where not tg.tgisinternal and (c.relname in ('claim_holds', 'person_holds', 'release_obligations', 'effect_reconciliations')
			or tg.tgname = 'leader_admission') order by 1`
	if _, err := st.Pool().Exec(ctx, upgradeRepairMigration(t).SQL); err != nil {
		t.Fatalf("run the repair migration ahead on a store before the tree fence: %v", err)
	}
	if got := rowsAsText(t, st, repairTriggers); len(got) != 0 {
		t.Fatalf("triggers after running ahead with no fence function and no leader table = %q, want none", got)
	}
	if _, err := st.migrate(ctx, everyMigrationBut(t, 0)); err != nil {
		t.Fatalf("migrate the rest with the repair at its place: %v", err)
	}
	want := []string{"claim_holds_tree_fence", "claim_holds_truncate_fence", "effect_reconciliations_tree_fence",
		"effect_reconciliations_truncate_fence", "leader_admission", "person_holds_tree_fence", "person_holds_truncate_fence",
		"release_obligations_tree_fence", "release_obligations_truncate_fence"}
	if got := rowsAsText(t, st, repairTriggers); !slices.Equal(got, want) {
		t.Fatalf("triggers after the repair ran at its place = %q, want %q", got, want)
	}
}

func TestTheUpgradeRepairRunsAheadOnAStoreBeforeProjectPausesAndScopesEachPauseAtItsPlace(t *testing.T) {
	t.Parallel()
	for _, through := range []int{1, 20261109191928} {
		t.Run(strconv.Itoa(through), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := emptyStore(t)
			migrateThrough(t, st, through)
			if _, err := st.Pool().Exec(ctx, upgradeRepairMigration(t).SQL); err != nil {
				t.Fatalf("run the repair migration ahead on a store through %d, before project_pauses: %v", through, err)
			}
			if got := rowsAsText(t, st, `select coalesce(to_regclass('project_pauses')::text, '')`); !slices.Equal(got, []string{""}) {
				t.Fatalf("project_pauses after the run ahead = %q, want no table: 20261115194357 creates it", got)
			}
			if _, err := st.migrate(ctx, everyMigrationBut(t, migrations.UpgradeRepair)); err != nil {
				t.Fatalf("migrate the rest but the repair: %v", err)
			}
			execAll(t, st,
				`update schema_version set applied_at = now() - interval '2 days' where version = 20261225235302`,
				`insert into project_pauses (id, project, began_at, by_kind, reason, ended_at, ended_by_kind, ended_by_session)
				values (1, 'TEST', now() - interval '3 days', 'operator', 'before the controller could be stopped', now() - interval '70 hours', 'operator', ''),
				       (2, 'TEST', now() - interval '30 hours', 'operator', 'after', now() - interval '29 hours', 'operator', '')`,
				`insert into project_pauses (id, project, began_at, by_kind, by_session, reason)
				values (3, 'TEST', now() - interval '1 hour', 'controller', 'ses_controller', 'the controller paused')`)
			if _, err := st.pool.pg.Migrate(ctx, []migrations.Migration{upgradeRepairMigration(t)}); err != nil {
				t.Fatalf("run the repair migration at its place: %v", err)
			}
			want := []string{"1 false", "2 true", "3 false"}
			if got := rowsAsText(t, st, `select id || ' ' || coalesce(holds_controller::text, 'null') from project_pauses order by id`); !slices.Equal(got, want) {
				t.Fatalf("controller scope of each pause after the repair at its place = %q, want %q", got, want)
			}
			if got := rowsAsText(t, st, `select is_nullable::text from information_schema.columns
				where table_schema = current_schema() and table_name = 'project_pauses' and column_name = 'holds_controller'`); !slices.Equal(got, []string{"NO"}) {
				t.Fatalf("holds_controller nullable = %q, want NO: every insert names it", got)
			}
		})
	}
}

func TestEachPauseKeepsTheControllerScopeItBeganWith(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	if _, err := st.migrate(t.Context(), everyMigrationBut(t, migrations.UpgradeRepair)); err != nil {
		t.Fatal(err)
	}
	execAll(t, st,
		`update schema_version set applied_at = now() - interval '2 days' where version = 20261225235302`,
		`insert into project_pauses (id, project, began_at, by_kind, reason, ended_at, ended_by_kind, ended_by_session)
		values (1, 'TEST', now() - interval '3 days', 'operator', 'before the controller could be stopped', now() - interval '70 hours', 'operator', ''),
		       (2, 'TEST', now() - interval '30 hours', 'operator', 'after', now() - interval '29 hours', 'operator', ''),
		       (3, 'TEST', now() - interval '60 hours', 'operator', 'before, with the controller stopped', now() - interval '27 hours', 'operator', '')`,
		`insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at)
		values (3, 'TEST', 'legion-test-controller', '', 'controller', now() - interval '60 hours')`,
		`insert into project_pauses (id, project, began_at, by_kind, by_session, reason)
		values (4, 'TEST', now() - interval '1 hour', 'controller', 'ses_controller', 'the controller paused')`)
	if _, err := st.pool.pg.Migrate(t.Context(), []migrations.Migration{upgradeRepairMigration(t)}); err != nil {
		t.Fatal(err)
	}
	want := []string{"1 false", "2 true", "3 true", "4 false"}
	if got := rowsAsText(t, st, `select id || ' ' || holds_controller from project_pauses order by id`); !slices.Equal(got, want) {
		t.Fatalf("controller scope of each pause = %q, want %q", got, want)
	}
	for id, want := range map[int64]bool{1: false, 2: true, 4: false} {
		pause, err := st.PauseByID(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if pause.HoldsController() != want {
			t.Errorf("pause %d by the %s holds the controller = %t, want %t", id, pause.By.Kind, pause.HoldsController(), want)
		}
	}
}

func TestANewPauseNamesItsControllerScope(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	for _, tc := range []struct {
		by   PauseActor
		want bool
	}{
		{by: PauseActor{Kind: PauseByOperator}, want: true},
		{by: PauseActor{Kind: PauseByController, Session: "ses_controller"}, want: false},
	} {
		pause, _, err := st.Pause(t.Context(), PauseRequest{Project: testProject, By: tc.by, Reason: "a test pause", At: time.Now().UTC(),
			StopRow: func(Pause, PauseStopClaim) (PauseRow, error) { return PauseRow{}, errors.New("no stop expected") }})
		if err != nil {
			t.Fatalf("pause by %s: %v", tc.by.Kind, err)
		}
		stored := rowsAsText(t, st, `select holds_controller::text from project_pauses where id = $1`, pause.ID)
		if pause.HoldsController() != tc.want || !slices.Equal(stored, []string{boolText(tc.want)}) {
			t.Fatalf("a pause by %s holds the controller = %t, stored %q; want %t", tc.by.Kind, pause.HoldsController(), stored, tc.want)
		}
		if _, err := st.Resume(t.Context(), ResumeRequest{Project: testProject, By: PauseActor{Kind: PauseByOperator}, At: time.Now().UTC()}); err != nil {
			t.Fatalf("resume: %v", err)
		}
	}
}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func TestTheLeaderAdmissionTakesOnlyAnEpochWrittenUnderTheMarkerAndTheMigrationLock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	const earlierTake = `insert into leader (project, epoch) values ('TEST', 1) on conflict (project) do update set epoch = leader.epoch + 1, boot = null returning epoch`
	attempt := func(statements ...string) error {
		return pgx.BeginTxFunc(ctx, st.Pool(), pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			for _, statement := range statements {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return err
				}
			}
			var epoch int64
			return tx.QueryRow(ctx, earlierTake).Scan(&epoch)
		})
	}
	marker := `select set_config('legion.leader_admission', '` + pg.LeaderAdmissionContract + `', true)`
	for _, tc := range []struct {
		name       string
		statements []string
	}{
		{name: "an earlier release's take"},
		{name: "the marker without the migration lock", statements: []string{marker}},
		{name: "the migration lock without the marker", statements: []string{`select pg_advisory_xact_lock(1208001)`}},
		{name: "another contract", statements: []string{`select pg_advisory_xact_lock(1208001)`, `select set_config('legion.leader_admission', 'legion-upgrade-repair-0', true)`}},
	} {
		if err := attempt(tc.statements...); !leaderAdmissionRefused(err) {
			t.Errorf("%s = %v, want the leader_admission refusal", tc.name, err)
		}
	}
	if err := attempt(`select pg_advisory_xact_lock(1208001)`, marker); err != nil {
		t.Fatalf("a take under the marker and the migration lock = %v, want it written", err)
	}
	if err := pgx.BeginTxFunc(ctx, st.Pool(), pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update leader set boot = 7 where project = 'TEST'`)
		return err
	}); err != nil {
		t.Fatalf("a boot's update of leader.boot alone = %v, want it written", err)
	}
	gated, err := OpenGated(ctx, st.Pool().Config().ConnString(), pg.Gate{Project: testProject}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gated.Close)
	if epoch, err := gated.PG().TakeEpoch(ctx); err != nil || epoch.Epoch != 2 {
		t.Fatalf("TakeEpoch on the repaired store = %+v, %v; want epoch 2", epoch, err)
	}
}

func TestTheLeaderAdmissionRefusesEveryTakeWhileNoCutoverStands(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, oldReleaseNewestVersion)
	if _, err := st.Pool().Exec(ctx, upgradeRepairMigration(t).SQL); err != nil {
		t.Fatal(err)
	}
	gated, err := OpenGated(ctx, st.Pool().Config().ConnString(), pg.Gate{Project: testProject}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gated.Close)
	if _, err := gated.PG().TakeEpoch(ctx); !leaderAdmissionRefused(err) {
		t.Fatalf("TakeEpoch with no standing cutover = %v, want the leader_admission refusal", err)
	}
}

func TestTheUpgradeRepairsWayBackLeavesTheReleaseBeforeAbleToServeAndRollsForwardAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	execAll(t, st, wayBackOf(t, migrations.UpgradeRepair, "upgrade repair"))
	const earlierTake = `insert into leader (project, epoch) values ('TEST', 1) on conflict (project) do update set epoch = leader.epoch + 1, boot = null`
	execAll(t, st, earlierTake,
		`insert into project_pauses (project, began_at, by_kind, reason) values ('TEST', now(), 'operator', 'the release before pauses')`)
	if got := rowsAsText(t, st, `select coalesce(to_regclass('upgrade_cutover')::text, '') || coalesce(to_regclass('claim_holds')::text, '')`); !slices.Equal(got, []string{""}) {
		t.Fatalf("after the way back the repair's tables %q stand, want none", got)
	}
	if _, err := st.migrate(ctx, everyMigrationBut(t, 0)); err != nil {
		t.Fatalf("roll forward again: %v", err)
	}
	if got := rowsAsText(t, st, `select state from upgrade_cutover order by written_at`); !slices.Equal(got, []string{"native"}) {
		t.Fatalf("cutover after rolling forward again = %q, want one native row", got)
	}
	if got := rowsAsText(t, st, `select holds_controller::text from project_pauses`); !slices.Equal(got, []string{"true"}) {
		t.Fatalf("the operator pause the release before opened after the controller could be stopped = %q, want it to hold the controller", got)
	}
}

func TestTheUpgradeRepairsWayBackRefusesWhatAnEarlierReleaseCannotKeep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		seed   string
		refuse string
	}{
		{name: "an open operator's pause that does not hold the controller", refuse: "controller scope",
			seed: `insert into project_pauses (project, began_at, by_kind, reason, holds_controller) values ('TEST', now(), 'operator', 'down', false)`},
		{name: "an open controller's pause that holds the controller", refuse: "controller scope",
			seed: `insert into project_pauses (project, began_at, by_kind, by_session, reason, holds_controller) values ('TEST', now(), 'controller', 'ses_controller', 'down', true)`},
		{name: "a standing claim hold", seed: `insert into claim_holds (conversion_id, token, class, project, role, tree_epoch, claim_generation, held_at)
			select conversion_id, 'legion-test-test-7-implementer', 'operator', 'TEST', 'implementer', 1, 1, now() from upgrade_cutover`},
		{name: "a standing person hold", seed: `insert into person_holds (conversion_id, issue, generation, plan_version, held_at, captured_seq)
			select conversion_id, 'TEST-7', 1, 1, now(), 1 from upgrade_cutover`},
		{name: "a pending effect", seed: `insert into effect_reconciliations (conversion_id, operation, project, reason)
			select conversion_id, 'suspend', 'TEST', 'the suspend may have been sent' from upgrade_cutover`},
		{name: "a converted store", seed: `update upgrade_cutover set state = 'converted'`},
		{name: "an owed fenced start", seed: `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('supervise', 'TEST-7', '{"op":"start","tree":"TEST-7","role":"implementer","generation":1,"roundFence":1}'::jsonb, 0, now(), '')`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			execAll(t, st, tc.seed)
			_, err := st.Pool().Exec(t.Context(), wayBackOf(t, migrations.UpgradeRepair, "upgrade repair"))
			if err == nil || !strings.Contains(err.Error(), tc.refuse) {
				t.Fatalf("the way back over %s = %v, want a refusal that says %q", tc.name, err, tc.refuse)
			}
			if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = $1`, migrations.UpgradeRepair); !slices.Equal(got, []string{"1"}) {
				t.Fatalf("the refused way back left version rows %q, want the repair still recorded", got)
			}
		})
	}
}

func TestTheUpgradeRepairsWayBackRunsOverOpenPausesWhoseScopeTheReleaseBeforeReadsAlike(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	execAll(t, st,
		`insert into project_pauses (project, began_at, by_kind, reason, holds_controller) values ('TEST', now(), 'operator', 'down', true)`,
		`insert into project_pauses (project, began_at, by_kind, by_session, reason, holds_controller) values ('OTHER', now(), 'controller', 'ses_controller', 'down', false)`,
		`insert into project_pauses (project, began_at, by_kind, reason, holds_controller, ended_at, ended_by_kind, ended_by_session) values ('TEST', now() - interval '2 hours', 'operator', 'inherited', false, now() - interval '1 hour', 'operator', '')`)
	if _, err := st.Pool().Exec(t.Context(), wayBackOf(t, migrations.UpgradeRepair, "upgrade repair")); err != nil {
		t.Fatalf("the way back over an open operator's pause that holds the controller, an open controller's pause that does not, and an ended operator's pause that does not = %v, want it to run", err)
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = $1`, migrations.UpgradeRepair); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("the way back left version rows %q, want the repair's gone", got)
	}
}

func TestTheUpgradeRepairsWayBackRunsOverAnOwedStartWithNoRoundFence(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', 'TEST-7', '{"op":"start","tree":"TEST-7","role":"implementer","generation":1}'::jsonb, 0, now(), '')`)
	if _, err := st.Pool().Exec(t.Context(), wayBackOf(t, migrations.UpgradeRepair, "upgrade repair")); err != nil {
		t.Fatalf("the way back over an owed start with no round fence = %v, want it to run", err)
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = $1`, migrations.UpgradeRepair); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("the way back left version rows %q, want the repair's gone", got)
	}
}
