package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const precheckProject = "PROOF"

func precheckRead(t *testing.T, st *Store, project string) UpgradePrecheck {
	t.Helper()
	ctx := t.Context()
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the precheck's read-only transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return PrecheckUpgrade(ctx, tx, project)
}

func storeBefore(t *testing.T, version int) *Store {
	t.Helper()
	st := emptyStore(t)
	if _, err := st.migrate(t.Context(), migrationsThrough(t, version)); err != nil {
		t.Fatalf("migrate to the schema before version %d: %v", version, err)
	}
	return st
}

func recordBoot(t *testing.T, st *Store, project string) {
	t.Helper()
	execAll(t, st, `insert into daemon_boot (project, started_at) values ('`+project+`', now())`)
}

func notConverted(t *testing.T, st *Store) *Store {
	t.Helper()
	execAll(t, st, fmt.Sprintf(`insert into schema_version (version) values (%d)`, unembeddedVersion))
	return st
}

func checkStatus(t *testing.T, precheck UpgradePrecheck, name string) UpgradeCheck {
	t.Helper()
	at := slices.IndexFunc(precheck.Checks, func(check UpgradeCheck) bool { return check.Name == name })
	if at < 0 {
		t.Fatalf("the precheck reports no check named %s: %+v", name, precheck.Checks)
	}
	return precheck.Checks[at]
}

func TestAPrecheckOfACleanStoreBeforeTheObsoleteHoldsMigrationPrintsTheContract(t *testing.T) {
	t.Parallel()
	st := notConverted(t, storeBefore(t, obsoleteHoldsVersion-1))
	recordBoot(t, st, precheckProject)

	printed, err := json.Marshal(precheckRead(t, st, precheckProject))
	if err != nil {
		t.Fatalf("marshal the precheck: %v", err)
	}
	const want = `{"status":"clean","checks":[{"name":"writer_census","status":"clean"},{"name":"legacy_agent_waits","status":"already_applied"},{"name":"obsolete_holds","status":"clean"},{"name":"suspension_preservation","status":"clean"}],"findings":[],"error":null,` +
		`"suspension_versions":[` +
		`{"migration":20261223231252,"applied":false,"history":"not_applied"},` +
		`{"migration":20261225235258,"applied":false,"history":"not_applied"},` +
		`{"migration":20261225235259,"applied":false,"history":"not_applied"},` +
		`{"migration":20261225235300,"applied":false,"history":"not_applied"},` +
		`{"migration":20261225235301,"applied":false,"history":"not_applied"},` +
		`{"migration":20261225235303,"applied":false,"history":"not_applied"},` +
		`{"migration":20261225235304,"applied":false,"history":"not_applied"},` +
		`{"migration":20261225235305,"applied":false,"history":"not_applied"}],` +
		`"reported":[` +
		`{"migration":20261223231252,"condition":"hold.person","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261223231252,"condition":"hold.daemon","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261223231252,"condition":"hold.daemon","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261223231252,"condition":"notice.hold_notices","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261223231252,"condition":"notice.hold_notices","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261224031636,"condition":"task.git_writes","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261224031636,"condition":"task.git_writes","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261224031636,"condition":"task.join_wait","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261224031636,"condition":"task.join_wait","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261224031758,"condition":"task.branch_prep","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261224031758,"condition":"task.branch_prep","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235258,"condition":"claim.suspended.released_idle","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235258,"condition":"claim.suspended.released_idle","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235258,"condition":"claim.suspended.released_by_open_pause","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235258,"condition":"claim.suspended.released_by_open_pause","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235258,"condition":"pause.held_wake","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235258,"condition":"pause.held_wake","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235258,"condition":"pause.pod_hold","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235258,"condition":"pause.pod_hold","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235258,"condition":"pause.replacement_hold","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235258,"condition":"pause.replacement_hold","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235258,"condition":"release.idle.uncommitted","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235258,"condition":"release.idle.uncommitted","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235258,"condition":"release.idle.uncommitted.start_added","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235258,"condition":"release.idle.uncommitted.start_added","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235258,"condition":"release.idle.uncommitted.rows_deleted","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235258,"condition":"release.idle.uncommitted.rows_deleted","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235258,"condition":"release.queued.role_stop","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235258,"condition":"release.queued.role_stop","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235258,"condition":"release.resume_mark","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235258,"condition":"release.resume_mark","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235258,"condition":"release.give_up","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235258,"condition":"release.give_up","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235258,"condition":"wake.open","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235258,"condition":"wake.open","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235258,"condition":"wake.backstop_armed","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235258,"condition":"wake.backstop_armed","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235258,"condition":"wake.listener_report","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235258,"condition":"wake.listener_report","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235259,"condition":"claim.suspended.operator","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235259,"condition":"claim.suspended.controller","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235259,"condition":"release.unowned_operator_hold","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235259,"condition":"release.unowned_operator_hold","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235300,"condition":"wake.backstop_start","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235300,"condition":"wake.backstop_start","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235301,"condition":"claim.suspended.project_release","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235301,"condition":"claim.suspended.project_release","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235301,"condition":"claim.suspended.daemon","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235301,"condition":"claim.suspended.daemon","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235301,"condition":"claim.suspended.exit","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235301,"condition":"claim.suspended.exit","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235301,"condition":"claim.suspended.no_source","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235301,"condition":"claim.suspended.no_source","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235301,"condition":"claim.suspended.locator","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235301,"condition":"claim.suspended.locator","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235301,"condition":"claim.suspended.step_suspended","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235301,"condition":"claim.suspended.step_suspended","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235301,"condition":"wake.exit_start","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235301,"condition":"wake.exit_start","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235301,"condition":"stop.queued_suspend","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235301,"condition":"stop.queued_suspend","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235302,"condition":"pause.open","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235302,"condition":"pause.open","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235302,"condition":"pause.owed_stop","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235302,"condition":"pause.owed_stop","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235303,"condition":"claim.retired.stop_marked","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235303,"condition":"claim.retired.start_outlived","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235304,"condition":"claim.retired.unmarked","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235304,"condition":"claim.retired.unmarked","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235304,"condition":"claim.launch_uncertain","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235304,"condition":"claim.launch_uncertain","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235305,"condition":"claim.suspended.kept_phase_task","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235355,"condition":"notice.controller_provider_errors","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235355,"condition":"notice.controller_provider_errors","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235356,"condition":"release.idle.committed","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235356,"condition":"release.idle.committed","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235356,"condition":"release.idle.recorded","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235356,"condition":"release.idle.recorded","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235356,"condition":"release.unowned","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235356,"condition":"release.unowned","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235356,"condition":"release.queued.teardown","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235356,"condition":"release.queued.teardown","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235356,"condition":"release.queued.workspace_check","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235356,"condition":"release.queued.workspace_check","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235356,"condition":"release.history","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235356,"condition":"release.history","rows":0,"issues":[],"out_of_workflow":true},` +
		`{"migration":20261225235356,"condition":"release.session_snapshot","rows":0,"issues":[],"out_of_workflow":false},` +
		`{"migration":20261225235356,"condition":"release.session_snapshot","rows":0,"issues":[],"out_of_workflow":true}]}`
	if string(printed) != want {
		t.Fatalf("the precheck of a clean store prints\n%s\nwant\n%s", printed, want)
	}
}

func TestAPrecheckOfAStoreWithNoMigrationsIsUninitialized(t *testing.T) {
	t.Parallel()
	precheck := precheckRead(t, emptyStore(t), precheckProject)

	if precheck.Status != UpgradeUnknown || precheck.Error == nil || *precheck.Error != PrecheckErrorSchema {
		t.Fatalf("the precheck of a store with no schema_version is %q with error %v; want %q and %q",
			precheck.Status, precheck.Error, UpgradeUnknown, PrecheckErrorSchema)
	}
	for _, check := range precheck.Checks {
		if check.Status != CheckUninitialized || check.Code() != PrecheckErrorSchema {
			t.Fatalf("the check %s of a store with no schema_version is %q with code %q; want %q and %q",
				check.Name, check.Status, check.Code(), CheckUninitialized, PrecheckErrorSchema)
		}
	}
	if len(precheck.Checks) != 4 || len(precheck.Findings) != 0 || len(precheck.SuspensionVersions) != 0 {
		t.Fatalf("the precheck of a store with no schema_version holds %d checks, %d findings and %d suspension versions; want four, none and none",
			len(precheck.Checks), len(precheck.Findings), len(precheck.SuspensionVersions))
	}
}

func TestTheGuardedVersionsAreTheVersionsTheChecksGuard(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	embedded := func(version int64) bool {
		return slices.ContainsFunc(all, func(migration migrations.Migration) bool { return int64(migration.Version) == version })
	}

	guarded := UpgradeGuardedVersions()
	if !slices.IsSorted(guarded) || len(slices.Compact(slices.Clone(guarded))) != len(guarded) {
		t.Fatalf("the guarded versions %v are not ascending and distinct", guarded)
	}
	var union []int64
	for _, check := range []string{CheckWriterCensus, CheckLegacyAgentWaits, CheckObsoleteHolds, CheckSuspensionPreservation} {
		for _, version := range UpgradeCheckVersions(check) {
			if !embedded(version) {
				t.Fatalf("the check %s guards version %d, which no embedded migration has", check, version)
			}
			union = append(union, version)
		}
	}
	slices.Sort(union)
	union = slices.Compact(union)
	if !slices.Equal(union, guarded) {
		t.Fatalf("the checks guard %v; the guarded versions are %v", union, guarded)
	}
	if versions := UpgradeCheckVersions(CheckWriterCensus); versions != nil {
		t.Fatalf("the writer census guards %v; want no version", versions)
	}
	if versions := UpgradeCheckVersions("no such check"); versions != nil {
		t.Fatalf("a check no precheck runs guards %v; want no version", versions)
	}
}

func TestThePrecheckErrorCodeNamesOnlyTheClassOfAFailure(t *testing.T) {
	t.Parallel()
	refused, err := pgx.ParseConfig("postgres://legion@127.0.0.1:1/legion?sslmode=disable")
	if err != nil {
		t.Fatalf("parse the address of a closed port: %v", err)
	}
	_, connect := pgconn.ConnectConfig(t.Context(), &refused.Config)
	var connectError *pgconn.ConnectError
	if !errors.As(connect, &connectError) {
		t.Fatalf("a connection to a closed port gave %v; want a *pgconn.ConnectError, which this test needs", connect)
	}
	var inside *pgconn.PgError
	if errors.As(connect, &inside) {
		t.Fatalf("a connection to a closed port gave the server error %v; want one with no server error inside", inside)
	}

	for name, tc := range map[string]struct {
		err      error
		fallback string
		want     string
	}{
		"a read past its deadline":            {err: fmt.Errorf("read the holds: %w", context.DeadlineExceeded), fallback: PrecheckErrorQuery, want: PrecheckErrorTimeout},
		"a statement the server cancelled":    {err: &pgconn.PgError{Code: "57014"}, fallback: PrecheckErrorQuery, want: PrecheckErrorTimeout},
		"a lock the server would not wait on": {err: &pgconn.PgError{Code: "55P03"}, fallback: PrecheckErrorQuery, want: PrecheckErrorTimeout},
		"a table the role may not read":       {err: &pgconn.PgError{Code: "42501"}, fallback: PrecheckErrorQuery, want: PrecheckErrorPermission},
		"a login the server refused":          {err: &pgconn.PgError{Code: "28000"}, fallback: PrecheckErrorConnect, want: PrecheckErrorPermission},
		"a password the server refused":       {err: &pgconn.PgError{Code: "28P01"}, fallback: PrecheckErrorConnect, want: PrecheckErrorPermission},
		"a relation that is not there":        {err: fmt.Errorf("count the holds: %w", &pgconn.PgError{Code: "42P01"}), fallback: PrecheckErrorQuery, want: PrecheckErrorSchema},
		"a column that is not there":          {err: &pgconn.PgError{Code: "42703"}, fallback: PrecheckErrorQuery, want: PrecheckErrorSchema},
		"a schema that is not there":          {err: &pgconn.PgError{Code: "3F000"}, fallback: PrecheckErrorQuery, want: PrecheckErrorSchema},
		"a function that is not there":        {err: &pgconn.PgError{Code: "42883"}, fallback: PrecheckErrorQuery, want: PrecheckErrorSchema},
		"a database that is not there":        {err: &pgconn.PgError{Code: "3D000"}, fallback: PrecheckErrorQuery, want: PrecheckErrorConnect},
		"a connection the server ended":       {err: &pgconn.PgError{Code: "08006"}, fallback: PrecheckErrorQuery, want: PrecheckErrorConnect},
		"a connection nothing answered":       {err: fmt.Errorf("open a session: %w", connect), fallback: PrecheckErrorQuery, want: PrecheckErrorConnect},
		"a dial that went nowhere":            {err: &net.OpError{Op: "dial", Err: errors.New("no route")}, fallback: PrecheckErrorQuery, want: PrecheckErrorConnect},
		"a server error of no named class":    {err: &pgconn.PgError{Code: "53300"}, fallback: PrecheckErrorQuery, want: PrecheckErrorQuery},
		"an error of no class at all":         {err: errors.New("the rows did not scan"), fallback: PrecheckErrorQuery, want: PrecheckErrorQuery},
		"no error at all":                     {fallback: PrecheckErrorQuery, want: PrecheckErrorQuery},
	} {
		if got := UpgradePrecheckErrorCode(tc.err, tc.fallback); got != tc.want {
			t.Errorf("%s reads as %q; want %q", name, got, tc.want)
		}
	}
}

func TestThePrecheckReadsTheHistoryAConversionCaptured(t *testing.T) {
	t.Parallel()
	st := storeBefore(t, claimSuspensionRemovedVersion)
	recordBoot(t, st, precheckProject)
	execAll(t, st, upgradeRepairMigration(t).SQL)
	histories := func() []string {
		t.Helper()
		read := []string{}
		for _, version := range precheckRead(t, st, precheckProject).SuspensionVersions {
			read = append(read, fmt.Sprintf("%d %t %s", version.Migration, version.Applied, version.History))
		}
		return read
	}
	unavailable := []string{
		"20261223231252 true unavailable_history", "20261225235258 true unavailable_history",
		"20261225235259 true unavailable_history", "20261225235300 true unavailable_history",
		"20261225235301 true unavailable_history", "20261225235303 false not_applied",
		"20261225235304 false not_applied", "20261225235305 false not_applied",
	}
	if got := histories(); !slices.Equal(got, unavailable) {
		t.Fatalf("control: with no cutover row the store applied those versions as %q; want %q", got, unavailable)
	}

	execAll(t, st, fmt.Sprintf(`insert into upgrade_cutover (state, recorded_versions, admission_contract, capture)
		values ('converted', '{}'::bigint[], '%s',
			'{"20261225235258":"captured","20261225235300":"captured"}'::jsonb)`, pg.LeaderAdmissionContract))
	captured := []string{
		"20261223231252 true unavailable_history", "20261225235258 true captured",
		"20261225235259 true unavailable_history", "20261225235300 true captured",
		"20261225235301 true unavailable_history", "20261225235303 false not_applied",
		"20261225235304 false not_applied", "20261225235305 false not_applied",
	}
	if got := histories(); !slices.Equal(got, captured) {
		t.Fatalf("with the conversion's capture the versions read %q; want %q", got, captured)
	}

	execAll(t, st, `update upgrade_cutover set state = 'reversed'`)
	if got := histories(); !slices.Equal(got, unavailable) {
		t.Fatalf("once the conversion is reversed the versions read %q; want %q", got, unavailable)
	}
}

func TestThePrecheckDoesNotRefuseTheSuspendedWorkTheConversionCarries(t *testing.T) {
	t.Parallel()
	st := storeBefore(t, idleReleaseRemovedVersion-1)
	recordBoot(t, st, precheckProject)
	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, state, suspended_by,
		session, session_file, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('stopped', 'legion', 'LEGION-1', 'LEGION-1', 'architect', 1, 'suspended', 'operator',
			'ses_stopped', 'ses_stopped.jsonl', 0, 0, 0, 0)`)
	carried := func(where string) {
		t.Helper()
		precheck := precheckRead(t, st, precheckProject)
		check := checkStatus(t, precheck, CheckSuspensionPreservation)
		if check.Status != UpgradeClean || precheck.Status != UpgradeClean || len(precheck.Findings) != 0 {
			t.Fatalf("%s the check is %q and the precheck %q with %d findings; want both clean and none",
				where, check.Status, precheck.Status, len(precheck.Findings))
		}
	}
	lost := func(where string) {
		t.Helper()
		precheck := precheckRead(t, st, precheckProject)
		check := checkStatus(t, precheck, CheckSuspensionPreservation)
		found := []string{}
		for _, finding := range precheck.Findings {
			found = append(found, fmt.Sprintf("%d %d %v", finding.Migration, finding.Rows, finding.Issues))
		}
		slices.Sort(found)
		want := []string{"20261225235259 1 [LEGION-1]"}
		if check.Status != UpgradeRefused || precheck.Status != UpgradeRefused || !slices.Equal(found, want) {
			t.Fatalf("%s the check is %q and the precheck %q with the findings %q; want both refused and %q",
				where, check.Status, precheck.Status, found, want)
		}
	}
	carried("over a store this build converts")

	execAll(t, st, `insert into schema_version (version) values (20991231235959)`)
	lost("control: over a store that records a version this build does not embed")
	execAll(t, st, `delete from schema_version where version = 20991231235959`)
	carried("once that version is gone again")

	execAll(t, st, upgradeRepairMigration(t).SQL,
		fmt.Sprintf(`insert into upgrade_cutover (state, recorded_versions, admission_contract)
			values ('native', '{}'::bigint[], '%s')`, pg.LeaderAdmissionContract))
	lost("control: over a store that reached this schema with no conversion")
	execAll(t, st, `update upgrade_cutover set state = 'reversed'`)
	carried("once no cutover row stands")
}
