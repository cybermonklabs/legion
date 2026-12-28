package store

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const suspensionIssue = "PROOF-1"

const suspensionOther = "PROOF-2"

func lossyStore(t *testing.T) *Store {
	t.Helper()
	st := notConverted(t, storeBefore(t, int(versionIdleReleaseRemoved)-1))
	recordBoot(t, st, precheckProject)
	return st
}

func claimSeed(token, issue, state, columns, values string) string {
	return fmt.Sprintf(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak%s)
		values ('%s', 'proof', '%s', '%s', 'implementer', 1, 'ses-%s', '', '%s', 0, 0, 0, 0%s)`,
		columns, token, issue, issue, token, state, values)
}

func outboxSeed(kind, issue, payload string) string {
	return fmt.Sprintf(`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('%s', '%s', '%s'::jsonb, 0, now(), '')`, kind, issue, payload)
}

func releaseSeed(issue string, committed bool, wake int, rows string) string {
	return fmt.Sprintf(`insert into issue_releases (project, issue, generation, boundary_row, started_row, role,
		first_row, last_row, kind, committed, wake_row)
		values ('%s', '%s', 1, %s, 0, 'implementer', %s, %s, 'idle', %t, %d)`,
		precheckProject, issue, rows, rows, rows, committed, wake)
}

func findingsOf(precheck UpgradePrecheck, version int64) []UpgradeFinding {
	var found []UpgradeFinding
	for _, finding := range precheck.Findings {
		if finding.Migration == version {
			found = append(found, finding)
		}
	}
	return found
}

// A store whose rows the upgrade rewrites without losing stored work migrates: the rows are
// reported, each under its own class, and no class refuses. The version this build does not embed,
// which keeps the store from converting, leaves the precheck unknown with the schema code, as the
// boot is.
func TestAStoreWhoseRowsTheUpgradeRewritesWithoutLossUpgrades(t *testing.T) {
	t.Parallel()
	st := lossyStore(t)
	execAll(t, st,
		claimSeed("legion-proof-proof-2-implementer", suspensionOther, "suspended", ", suspended_by, step_suspended", ", 'daemon', true"),
		outboxSeed("supervise", suspensionOther, `{"op":"start","exitWake":true}`),
		`insert into pod_wake_backstops (project, issue, role, due_at) values ('proof', '`+suspensionOther+`', 'implementer', now())`)

	precheck := precheckRead(t, st, precheckProject)
	check := checkStatus(t, precheck, CheckSuspensionPreservation)
	if found := findingsBesideTheUnembeddedVersion(precheck); check.Status != UpgradeClean || len(found) != 0 {
		t.Fatalf("over a store the upgrade rewrites without loss the preservation check is %q with %+v; want %q and no finding",
			check.Status, found, UpgradeClean)
	}
	wantTheBootsAnswerOverTheUnembeddedVersion(t, precheck, "unknown", "schema")
	for _, class := range []struct {
		version int64
		name    string
	}{
		{versionClaimSuspensionRemoved, "claim.suspended.daemon"},
		{versionClaimSuspensionRemoved, "claim.suspended.step_suspended"},
		{versionClaimSuspensionRemoved, "wake.exit_start"},
		{versionIdleReleaseRemoved, "wake.backstop_armed"},
	} {
		notes := notesOfClass(precheck, class.version, class.name)
		if len(notes) != 2 || notes[0].Rows != 1 || !slices.Equal(notes[0].Issues, []string{suspensionOther}) {
			t.Fatalf("%s reports %+v; want one row of %s in the workflow", class.name, notes, suspensionOther)
		}
	}
	if _, err := st.migrate(t.Context(), migrationsThrough(t, int(versionUnownedReleaseRemoved))); err != nil {
		t.Fatalf("run the migrations of every reported class: %v", err)
	}
}

func TestAnUpgradedStoreReportsNoHistoryOfWhatTheMigrationsTook(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	recordBoot(t, st, precheckProject)

	precheck := precheckRead(t, st, precheckProject)
	if check := checkStatus(t, precheck, CheckSuspensionPreservation); check.Status != CheckAlreadyApplied || precheck.Status != UpgradeClean {
		t.Fatalf("over an upgraded store the preservation check is %q and the precheck %q; want %q and %q",
			check.Status, precheck.Status, CheckAlreadyApplied, UpgradeClean)
	}
	for _, version := range precheck.SuspensionVersions {
		if !version.Applied || version.History != HistoryUnavailable {
			t.Fatalf("over an upgraded store version %d reads applied %t with history %q; want applied and %q",
				version.Migration, version.Applied, version.History, HistoryUnavailable)
		}
	}
}

// A class is read only while its own migration is pending: with the version that holds it
// recorded, the same row is neither refused nor reported.
func TestOnlyThePendingVersionsAreRead(t *testing.T) {
	t.Parallel()
	st := lossyStore(t)
	execAll(t, st, claimSeed("legion-proof-proof-1-implementer", suspensionIssue, "suspended", ", suspended_by", ", 'operator'"))

	precheck := precheckRead(t, st, precheckProject)
	if check := checkStatus(t, precheck, CheckSuspensionPreservation); check.Status != UpgradeRefused {
		t.Fatalf("with a claim the operator stopped and %d pending the preservation check is %q; want %q",
			versionSuspensionRemoved, check.Status, UpgradeRefused)
	}
	for _, finding := range findingsBesideTheUnembeddedVersion(precheck) {
		if finding.Migration != versionSuspensionRemoved {
			t.Fatalf("the precheck refuses migration %d over %+v; want only %d", finding.Migration, finding, versionSuspensionRemoved)
		}
	}
	wantTheBootsAnswerOverTheUnembeddedVersion(t, precheck, "refused", "")

	execAll(t, st, fmt.Sprintf(`insert into schema_version (version) values (%d)`, versionSuspensionRemoved))

	skipped := precheckRead(t, st, precheckProject)
	check := checkStatus(t, skipped, CheckSuspensionPreservation)
	if found := findingsBesideTheUnembeddedVersion(skipped); check.Status != UpgradeClean || len(found) != 0 {
		t.Fatalf("with %d recorded the same claim leaves the preservation check %q with %+v; want %q and no finding",
			versionSuspensionRemoved, check.Status, found, UpgradeClean)
	}
	wantTheBootsAnswerOverTheUnembeddedVersion(t, skipped, "unknown", "schema")
	if notes := notesOfClass(skipped, versionSuspensionRemoved, "claim.suspended.operator"); len(notes) != 0 {
		t.Fatalf("with %d recorded its classes still report %+v; want none", versionSuspensionRemoved, notes)
	}
	recorded := rowsAsText(t, st, `select version::text from schema_version order by version`)
	for _, version := range skipped.SuspensionVersions {
		applied := slices.Contains(recorded, strconv.FormatInt(version.Migration, 10))
		if version.Applied != applied {
			t.Fatalf("version %d reads applied %t; schema_version records it %t", version.Migration, version.Applied, applied)
		}
	}
}

// A class whose needed column is absent while a migration pending before its own version may still
// build that column waits for that version's own transaction: it marks neither the whole check
// unknown nor another class's answer, so a class that cannot be read for another reason still
// names its own code. On a store before 20261102002500, which builds pod_holds.reason, the class
// that needs that column marks nothing, a refusing class the reader may read leaves the read
// clean, and the same class once the reader may not read its table makes it unknown with the
// permission code, while a class that reports still reports. A class of the first pending version,
// whose column a damaged store lacks and nothing pending before it can build, still makes the check
// unknown with the schema code. Every read runs as a login role that is no superuser and does not
// bypass row security, so a revoke binds it whatever role runs the test.
func TestAColumnAPendingMigrationCanStillBuildMarksOnlyItsOwnClassUnread(t *testing.T) {
	t.Parallel()
	const building = 20261102002500
	later, refused, exit := classNamed(t, "release.unowned_operator_hold"), classNamed(t, "claim.suspended.kept_phase_task"),
		classNamed(t, "claim.suspended.exit")
	firstClass := classNamed(t, "pause.replacement_hold")
	first := embeddedVersionAfter(t, int(versionIdleReleaseRemoved)-1)
	if later.version <= building || !slices.Contains(later.needs, "pod_holds.reason") || refused.version <= building ||
		!slices.Contains(refused.reads, "pending_task_deliveries") || refused.rowsBeforeBuilt || exit.refuses ||
		firstClass.version != first || !slices.Contains(firstClass.needs, "pod_replacements.issue") {
		t.Fatalf("the classes %s (%d, needs %v), %s (%d, reads %v), %s and %s (%d, needs %v) no longer stand as this test needs them beside %d and %d",
			later.name, later.version, later.needs, refused.name, refused.version, refused.reads, exit.name,
			firstClass.name, firstClass.version, firstClass.needs, building, first)
	}

	t.Run("a column a pending migration builds, beside a class the reader may or may not read", func(t *testing.T) {
		t.Parallel()
		st := storeBefore(t, building-1)
		if columnHeld(t, st, "pod_holds", "reason") || embeddedVersionAfter(t, building-1) != building {
			t.Fatalf("the store before %d already holds pod_holds.reason, or %d is not the next version pending, so nothing pending builds the column",
				building, building)
		}
		for _, class := range []upgradeClass{refused, exit} {
			for _, need := range append(slices.Clone(class.needs), class.guarded...) {
				relation, column, _ := strings.Cut(need, ".")
				if !columnHeld(t, st, relation, column) {
					t.Fatalf("the store before %d lacks %s, which %s reads, so this test cannot read that class", building, need, class.name)
				}
			}
		}
		reader, role := precheckReader(t, st)

		clean := suspensionClassesRead(t, reader, later, refused, exit)
		if clean.check.Status != UpgradeClean || clean.check.Code() != "" {
			t.Fatalf("as %s, with %s readable, the classes read %q with code %q; want %q", role, refused.name, clean.check.Status, clean.check.Code(), UpgradeClean)
		}
		assertClassesReport(t, clean, later, exit)

		execAll(t, st, "revoke select on pending_task_deliveries from "+role)
		unreadable := suspensionClassesRead(t, reader, later, refused, exit)

		if unreadable.check.Status != UpgradeUnknown || unreadable.check.Code() != PrecheckErrorPermission {
			t.Fatalf("as %s, with pending_task_deliveries unreadable, the classes read %q with code %q; want %q with code %q",
				role, unreadable.check.Status, unreadable.check.Code(), UpgradeUnknown, PrecheckErrorPermission)
		}
		assertClassesReport(t, unreadable, later, exit)
	})

	t.Run("a column a class of the first pending version needs", func(t *testing.T) {
		t.Parallel()
		st := lossyStore(t)
		execAll(t, st, `alter table pod_replacements rename column issue to issue_kept`)
		reader, role := precheckReader(t, st)

		tx, err := reader.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatalf("begin the precheck's read as %s: %v", role, err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		precheck := PrecheckUpgrade(t.Context(), tx, precheckProject)

		if check := checkStatus(t, precheck, CheckSuspensionPreservation); check.Status != UpgradeUnknown || check.Code() != PrecheckErrorSchema {
			t.Fatalf("as %s, with pod_replacements.issue renamed, the preservation check is %q with code %q; want %q with code %q",
				role, check.Status, check.Code(), UpgradeUnknown, PrecheckErrorSchema)
		}
		if notes := notesOfClass(precheck, versionUnownedReleaseRemoved, "release.history"); len(notes) != 2 {
			t.Fatalf("as %s, with pod_replacements.issue renamed, a class read after it reports %+v; want its two notes", role, notes)
		}
	})
}

func assertClassesReport(t *testing.T, outcome upgradeCheckOutcome, deferred, reporting upgradeClass) {
	t.Helper()
	var named []string
	for _, note := range outcome.notes {
		named = append(named, note.Condition)
	}
	if slices.Contains(named, deferred.name) || slices.Index(named, reporting.name) < 0 || len(outcome.findings) != 0 {
		t.Fatalf("the classes report %v with the findings %+v; want %s reported, %s not, and no finding", named, outcome.findings, reporting.name, deferred.name)
	}
}

func precheckReader(t *testing.T, st *Store) (*pgx.Conn, string) {
	t.Helper()
	ctx := t.Context()
	role := fmt.Sprintf("precheck_reader_%d", rand.Uint64())
	schema := pgx.Identifier{schemaOf(t, st)}.Sanitize()
	execAll(t, st, "create role "+role+" login nosuperuser nobypassrls password 'fixture-password'")
	t.Cleanup(func() {
		done, cancel := testwait.TeardownContext(t)
		defer cancel()
		for _, statement := range []string{
			"revoke all on all tables in schema " + schema + " from " + role,
			"revoke usage on schema " + schema + " from " + role,
			"drop role " + role,
		} {
			if _, err := st.Pool().Exec(done, statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
	})
	execAll(t, st, "grant usage on schema "+schema+" to "+role, "grant select on all tables in schema "+schema+" to "+role)
	config := st.Pool().Config().ConnConfig.Copy()
	config.User, config.Password = role, "fixture-password"
	reader, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("log in as %s: %v", role, err)
	}
	t.Cleanup(func() {
		done, cancel := testwait.TeardownContext(t)
		defer cancel()
		_ = reader.Close(done)
	})
	var privileged bool
	if err := reader.QueryRow(ctx, `select rolsuper or rolbypassrls from pg_roles where rolname = current_user`).Scan(&privileged); err != nil {
		t.Fatalf("read the attributes of %s: %v", role, err)
	}
	if privileged {
		t.Fatalf("the reader %s is a superuser or bypasses row security, so a revoke does not bind it", role)
	}
	return reader, role
}

func schemaOf(t *testing.T, st *Store) string {
	t.Helper()
	schema := rowsAsText(t, st, `select current_schema()::text`)
	if len(schema) != 1 {
		t.Fatalf("read the schema of the store: %v", schema)
	}
	return schema[0]
}

func columnHeld(t *testing.T, st *Store, relation, column string) bool {
	t.Helper()
	return slices.Equal(rowsAsText(t, st, `select count(*)::text from information_schema.columns
		where table_schema = current_schema() and table_name = $1 and column_name = $2`, relation, column), []string{"1"})
}

type txBeginner interface {
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

func suspensionClassesRead(t *testing.T, on txBeginner, classes ...upgradeClass) upgradeCheckOutcome {
	t.Helper()
	ctx := t.Context()
	tx, err := on.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the read of the suspension classes: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	applied, _, err := appliedVersions(ctx, tx)
	if err != nil {
		t.Fatalf("read the recorded versions: %v", err)
	}
	firstPending, err := firstPendingVersion(applied)
	if err != nil {
		t.Fatalf("read the first pending version: %v", err)
	}
	columns, err := readColumns(ctx, tx, precheckRelations)
	if err != nil {
		t.Fatalf("read the columns: %v", err)
	}
	return suspensionCheck(ctx, tx, applied, columns, classes, true, firstPending, false)
}

// A refusing class whose rows the store already holds before a pending migration builds the
// columns it reads cannot be read yet, and it keeps the check unknown with the schema code: a held
// issue before 20261207052831_step_runs adds issues.issue_state is a person's hold, and once the
// real migrations before hold.person's own version have run, the class counts it. A clean answer
// would have told the operator nothing could be lost.
func TestAHeldIssueBeforeItsClassCanBeReadLeavesThePrecheckUnknown(t *testing.T) {
	t.Parallel()
	const building = 20261207052831
	class := classNamed(t, "hold.person")
	st := storeBefore(t, building-1)
	if columnHeld(t, st, "issues", "issue_state") || !slices.Contains(class.needs, "issues.issue_state") {
		t.Fatalf("before %d the store holds issues.issue_state, or %s does not need it, so this store cannot show the class unread", building, class.name)
	}
	execAll(t, st, issueRow(classIssue, "in_progress", "held", "", ""))

	precheck := precheckRead(t, st, precheckProject)

	if check := checkStatus(t, precheck, CheckSuspensionPreservation); check.Status != UpgradeUnknown || check.Code() != PrecheckErrorSchema {
		t.Fatalf("with a held issue before %d the preservation check is %q with code %q; want %q with %q",
			building, check.Status, check.Code(), UpgradeUnknown, PrecheckErrorSchema)
	}
	if _, err := st.migrate(t.Context(), migrationsThrough(t, int(class.version)-1)); err != nil {
		t.Fatalf("run the migrations before %d: %v", class.version, err)
	}
	if counted := countClassRows(t, st, class); counted.inWorkflow == 0 || !slices.Equal(counted.issues, []string{classIssue}) {
		t.Fatalf("after the migrations before %d, %s counts %+v; want rows of the held issue %s", class.version, class.name, counted, classIssue)
	}
}

// A refusing class whose column a pending migration builds with values no such class counts reads
// clean before that migration: a suspended claim before 0038_claim_suspended_by gets the value
// unknown, which neither the operator's nor the controller's class counts, so once the real
// migrations before their own version have run they count nothing. The whole check on that store
// is still unknown, because hold.person cannot be read there.
func TestASuspendedClaimBeforeItsReasonColumnLeavesTheClassesOfAStopperClean(t *testing.T) {
	t.Parallel()
	const building = 38
	classes := []upgradeClass{classNamed(t, "claim.suspended.operator"), classNamed(t, "claim.suspended.controller")}
	st := storeBefore(t, building-1)
	if columnHeld(t, st, "claims", "suspended_by") {
		t.Fatalf("before %d the store holds claims.suspended_by, so this store cannot show the classes unread", building)
	}
	execAll(t, st, issueRow(classIssue, "in_progress", "implementing", "", ""),
		claimSeed(claimOf(classIssue), classIssue, "suspended", "", ""))

	if read := suspensionClassesRead(t, st.Pool(), classes...); read.check.Status != UpgradeClean || len(read.findings) != 0 {
		t.Fatalf("before %d the classes of a stopper read %q with %+v; want them clean", building, read.check.Status, read.findings)
	}
	if check := checkStatus(t, precheckRead(t, st, precheckProject), CheckSuspensionPreservation); check.Status != UpgradeUnknown || check.Code() != PrecheckErrorSchema {
		t.Fatalf("before %d the whole preservation check is %q with code %q; want %q with %q from hold.person",
			building, check.Status, check.Code(), UpgradeUnknown, PrecheckErrorSchema)
	}
	if _, err := st.migrate(t.Context(), migrationsThrough(t, int(versionSuspensionRemoved)-1)); err != nil {
		t.Fatalf("run the migrations before %d: %v", versionSuspensionRemoved, err)
	}
	if got := rowsAsText(t, st, `select state || ' ' || suspended_by from claims`); !slices.Equal(got, []string{"suspended unknown"}) {
		t.Fatalf("after the migrations before %d the claim stands %v; want it suspended with the value 0038 gives it", versionSuspensionRemoved, got)
	}
	for _, class := range classes {
		if counted := countClassRows(t, st, class); counted.inWorkflow+counted.outOfWorkflow != 0 {
			t.Fatalf("after the migrations before %d, %s counts %+v; want nothing", versionSuspensionRemoved, class.name, counted)
		}
	}
}

func recheckOf(t *testing.T, st *Store, ctx context.Context, version int64) (UpgradePrecheck, error) {
	t.Helper()
	session, err := st.PG().Session(ctx)
	if err != nil {
		return UpgradePrecheck{}, err
	}
	defer session.Release(ctx)
	var precheck UpgradePrecheck
	err = session.Migrate(ctx, func(ctx context.Context, tx *pg.MigrationTx) error {
		precheck = RecheckUpgradeVersion(ctx, tx, precheckProject, version)
		return nil
	})
	return precheck, err
}

// The recheck inside a version's own migration transaction reads that version's refusing classes,
// and reads nothing for a version no check guards.
func TestARecheckInTheMigrationTransactionReadsTheVersionItIsAbout(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := lossyStore(t)

	clean, err := recheckOf(t, st, ctx, versionSuspensionRemoved)
	if err != nil || clean.Stops() {
		t.Fatalf("the recheck of a store with no claim the operator stopped is %q (%v); want it clean", clean.Status, err)
	}
	another, err := recheckOf(t, st, ctx, int64(claimStartObligationVersion))
	if err != nil || another.Stops() || len(another.Checks) != 0 {
		t.Fatalf("the recheck of a version no check guards is %q with %d checks (%v); want clean with none",
			another.Status, len(another.Checks), err)
	}

	execAll(t, st, claimSeed("legion-proof-proof-1-implementer", suspensionIssue, "suspended", ", suspended_by", ", 'operator'"))

	refused, err := recheckOf(t, st, ctx, versionSuspensionRemoved)
	if err != nil || refused.Status != UpgradeRefused || len(findingsOf(refused, versionSuspensionRemoved)) == 0 {
		t.Fatalf("the recheck over a claim the operator stopped is %q with %+v (%v); want %q with its findings",
			refused.Status, refused.Findings, err, UpgradeRefused)
	}
	if len(refused.Reported) != 0 {
		t.Fatalf("the recheck reports %+v; want it to read the refusing classes alone", refused.Reported)
	}
}

func TestARecheckWaitsForAWriterOfTheRelationsItReads(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := lossyStore(t)
	writer := sessionOn(t, st.Pool().Config().ConnConfig, "a writer of claims")
	tx, err := writer.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writer's transaction: %v", err)
	}
	if _, err := tx.Exec(ctx, claimSeed("legion-proof-proof-1-implementer", suspensionIssue, "suspended", ", suspended_by", ", 'operator'")); err != nil {
		t.Fatalf("write the suspended claim: %v", err)
	}

	answered := make(chan UpgradePrecheck, 1)
	failed := make(chan error, 1)
	go func() {
		precheck, err := recheckOf(t, st, context.WithoutCancel(ctx), versionSuspensionRemoved)
		if err != nil {
			failed <- err
			return
		}
		answered <- precheck
	}()

	testwait.Eventually(t, "the recheck waits for the lock the writer holds on claims", func() bool {
		return len(rowsAsText(t, st, `select 'waiting' from pg_locks
			where relation = 'claims'::regclass and mode = 'ShareLock' and not granted`)) == 1
	})
	select {
	case precheck := <-answered:
		t.Fatalf("the recheck answered %q while the writer held its transaction open", precheck.Status)
	case err := <-failed:
		t.Fatalf("the recheck failed while the writer held its transaction open: %v", err)
	default:
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the writer's claim: %v", err)
	}
	select {
	case precheck := <-answered:
		if precheck.Status != UpgradeRefused {
			t.Fatalf("the recheck after the writer committed is %q with %+v; want %q",
				precheck.Status, precheck.Findings, UpgradeRefused)
		}
	case err := <-failed:
		t.Fatalf("the recheck after the writer committed failed: %v", err)
	case <-testwait.Context(t).Done():
		t.Fatal("the recheck gave no answer once the writer committed")
	}
}

type boundedRecheck struct {
	precheck UpgradePrecheck
	after    string
	took     time.Duration
}

// The recheck waits for a writer of what it reads no longer than its bound, and then answers
// unknown with the timeout code, so a boot behind a writer that does not end stops with a reason
// rather than at the migration's own bound. Only the check whose relations it could not lock is
// unknown: the writer census it read before the locks keeps its answer, and it names no check it
// did not run. It hands the migration's own SQL back the lock bound the transaction had. The
// control is the same recheck with no writer, which answers clean.
func TestARecheckWaitsForAWriterNoLongerThanItsBound(t *testing.T) {
	t.Parallel()
	const own, bound = "7s", 2 * time.Second
	for _, row := range []struct {
		name   string
		writer bool
	}{
		{name: "a writer holds claims", writer: true},
		{name: "no writer"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			st := lossyStore(t)
			if row.writer {
				tx, err := sessionOn(t, st.Pool().Config().ConnConfig, "a writer that does not end").Begin(ctx)
				if err != nil {
					t.Fatalf("begin the writer's transaction: %v", err)
				}
				for _, statement := range []string{`set local idle_in_transaction_session_timeout = 0`,
					claimSeed("legion-proof-proof-1-implementer", suspensionIssue, "suspended", ", suspended_by", ", 'operator'")} {
					if _, err := tx.Exec(ctx, statement); err != nil {
						t.Fatalf("hold the suspended claim uncommitted: %v", err)
					}
				}
			}
			answered := make(chan boundedRecheck, 1)
			go func() {
				var got boundedRecheck
				session, err := st.PG().Session(ctx)
				if err != nil {
					answered <- got
					return
				}
				defer session.Release(context.WithoutCancel(ctx))
				_ = session.Migrate(ctx, func(ctx context.Context, tx *pg.MigrationTx) error {
					if !row.writer {
						if _, err := tx.Exec(ctx, "set local lock_timeout = '"+own+"'"); err != nil {
							return err
						}
					}
					began := time.Now()
					got.precheck = recheckUpgradeVersion(ctx, tx, precheckProject, versionSuspensionRemoved, bound)
					got.took = time.Since(began)
					if !row.writer {
						return tx.QueryRow(ctx, "select current_setting('lock_timeout')").Scan(&got.after)
					}
					return nil
				})
				answered <- got
			}()

			got := testwait.ReceiveWithin(t, bound+20*time.Second, "the recheck to answer",
				"the recheck waited past its bound for the writer", answered)
			if !row.writer {
				if got.precheck.Stops() || got.after != own {
					t.Fatalf("the recheck with no writer is %q and leaves the lock bound %q; want it clean and the bound %q back",
						got.precheck.Status, got.after, own)
				}
				return
			}
			if got.precheck.Status != UpgradeUnknown || got.precheck.Error == nil || *got.precheck.Error != PrecheckErrorTimeout {
				t.Fatalf("the recheck behind a writer that does not end is %q with error %v; want %q with %q",
					got.precheck.Status, got.precheck.Error, UpgradeUnknown, PrecheckErrorTimeout)
			}
			var checks []string
			for _, check := range got.precheck.Checks {
				checks = append(checks, strings.TrimSpace(check.Name+" "+check.Status+" "+check.Code()))
			}
			if want := []string{CheckWriterCensus + " " + UpgradeClean,
				CheckSuspensionPreservation + " " + UpgradeUnknown + " " + PrecheckErrorTimeout}; !slices.Equal(checks, want) {
				t.Fatalf("the recheck behind a writer that does not end reads the checks %q; want the census it read clean and the suspension classes it could not lock %q",
					checks, want)
			}
			if got.took < bound {
				t.Fatalf("the recheck gave up on the writer after %s, before its bound of %s", got.took, bound)
			}
		})
	}
}
