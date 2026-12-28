package store

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// UpgradePrecheckReader is what the four checks read: the CLI's one read-only transaction, or the
// daemon's pool at its boot. Each check and each class reads inside its own savepoint, so Exec
// takes those; the precheck writes nothing else.
type UpgradePrecheckReader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// UpgradeRecheckTx is the migration transaction a recheck runs in. It also takes the table locks
// that fence a writer between the precheck's read and the migration.
type UpgradeRecheckTx interface {
	UpgradePrecheckReader
}

const (
	versionLegacyAgentWaits          int64 = 20261218200127
	versionObsoleteHolds             int64 = 20261223231252
	versionTaskWritesRemoved         int64 = 20261224031636
	versionTaskPreparationRemoved    int64 = 20261224031758
	versionIdleReleaseRemoved        int64 = 20261225235258
	versionSuspensionRemoved         int64 = 20261225235259
	versionBackstopWakesRemoved      int64 = 20261225235300
	versionClaimSuspensionRemoved    int64 = 20261225235301
	versionPauseStopsOfTheController int64 = 20261225235302
	versionStopRuleMarksRemoved      int64 = 20261225235303
	versionClaimsOver                int64 = 20261225235304
	versionClaimsEndKeptTask         int64 = 20261225235305
	versionControllerNoticesDropped  int64 = 20261225235355
	versionUnownedReleaseRemoved     int64 = 20261225235356
)

const legacyWaitCondition = "legacy agent wait at a retro its line holds no place for"

const (
	censusHoldCondition          = "another project's daemon holds its hold key on this database"
	censusWriterCondition        = "another project holds this database's writer gate"
	censusUnreadCondition        = "the store records each project named and no lock shows whether its daemon still runs: stop that project's daemon everywhere it runs and each session another finding names as holding that project's hold key, run the check again, then delete its leader and daemon_boot rows"
	censusUnnamedWriterCondition = "a session holds this database's writer gate under a key no project the store records owns, so nothing shows which daemon writes: stop the session holding the gate"
	censusUnnamedHoldCondition   = "a session that names no daemon holds the hold key of each project named, a project the store names in leader, daemon_boot, issues or claims, so nothing shows whether that project's daemon runs: stop the session holding that key before you delete a row of that project"
)

//go:embed obsolete_holds_precheck.sql
var obsoleteHoldsPrecheck string

func suspensionVersions() []int64 {
	lossy := []int64{versionObsoleteHolds, versionIdleReleaseRemoved, versionSuspensionRemoved,
		versionBackstopWakesRemoved, versionClaimSuspensionRemoved, versionStopRuleMarksRemoved,
		versionClaimsOver, versionClaimsEndKeptTask}
	for _, class := range upgradeClasses {
		if class.refuses {
			lossy = append(lossy, class.version)
		}
	}
	slices.Sort(lossy)
	return slices.Compact(lossy)
}

func suspensionCheckVersions() []int64 {
	versions := make([]int64, 0, len(upgradeClasses))
	for _, class := range upgradeClasses {
		versions = append(versions, class.version)
	}
	slices.Sort(versions)
	return slices.Compact(versions)
}

// UpgradeGuardedVersions is every version a check guards, ascending.
func UpgradeGuardedVersions() []int64 {
	guarded := append([]int64{versionLegacyAgentWaits, versionObsoleteHolds}, suspensionCheckVersions()...)
	slices.Sort(guarded)
	return slices.Compact(guarded)
}

// UpgradeCheckVersions is the versions one check guards, and nil for the writer census, which
// guards the database rather than a migration.
func UpgradeCheckVersions(check string) []int64 {
	switch check {
	case CheckLegacyAgentWaits:
		return []int64{versionLegacyAgentWaits}
	case CheckObsoleteHolds:
		return []int64{versionObsoleteHolds}
	case CheckSuspensionPreservation:
		return suspensionCheckVersions()
	default:
		return nil
	}
}

// PrecheckUpgrade runs the four checks in order against what q reads. The CLI calls it in one
// REPEATABLE READ READ ONLY transaction; the boot calls it the same way through the daemon's pool.
// Over a store the boot would convert but for a version it records that this build does not embed,
// it answers as the boot's refusal does: refused where a check refuses, else unknown with the
// check's code or the schema code, and one finding for each such version.
//
// A class of the suspension check reads only while its own migration is pending, and each
// relation and column it names is either needed or guarded. A needed one is anything whose
// absence leaves the class unable to say what the store holds, including a column that only
// narrows which rows it counts. Where no migration pending before the class's own version could
// build it, or where the store can already hold rows the class will count once a pending
// migration builds it (a held issue before hold.person's columns exist), the check is then unknown
// with the schema code, which stops the upgrade. Otherwise the class is not read here and marks
// nothing: the transaction of each guarded version before its own reads a refusing class again,
// and its own transaction stops the boot if the class still cannot be read. A guarded one is a
// column or relation whose absence means a migration of this upgrade has already taken every row
// the class could count, so the class counts nothing and is not listed. A column that only
// narrows the class would, under guarded, turn "the store cannot say" into "there is nothing to
// lose", so a class takes guarded only with a test that its rows are gone once the column is.
func PrecheckUpgrade(ctx context.Context, q UpgradePrecheckReader, project string) UpgradePrecheck {
	applied, recorded, err := appliedVersions(ctx, q)
	switch {
	case err != nil:
		return UpgradePrecheckFailure(UpgradePrecheckErrorCode(err, PrecheckErrorQuery))
	case !recorded:
		return uninitializedPrecheck()
	}
	versions := suspensionVersionReport(applied, nil)
	firstPending, err := firstPendingVersion(applied)
	if err != nil {
		return unreadablePrecheck(PrecheckErrorQuery, versions)
	}
	columns, err := readColumns(ctx, q, precheckRelations)
	if err != nil {
		return unreadablePrecheck(UpgradePrecheckErrorCode(err, PrecheckErrorQuery), versions)
	}
	cutover, err := readCutover(ctx, q)
	if err != nil {
		return unreadablePrecheck(UpgradePrecheckErrorCode(err, PrecheckErrorQuery), versions)
	}
	versions = suspensionVersionReport(applied, cutover.capture)
	all, err := migrations.All()
	if err != nil {
		return unreadablePrecheck(UpgradePrecheckErrorCode(err, PrecheckErrorQuery), versions)
	}
	decision := conversionDecisionOf(recordedOf(applied), all, cutover.state)
	return refusedAsTheBootRefuses(precheckOf([]upgradeCheckOutcome{
		checkInSavepoint(ctx, q, func() upgradeCheckOutcome { return censusCheck(ctx, q, project, columns) }),
		checkInSavepoint(ctx, q, func() upgradeCheckOutcome { return legacyWaitsCheck(ctx, q, applied, columns) }),
		checkInSavepoint(ctx, q, func() upgradeCheckOutcome { return obsoleteHoldsCheck(ctx, q, applied) }),
		checkInSavepoint(ctx, q, func() upgradeCheckOutcome {
			return suspensionCheck(ctx, q, applied, columns, pendingClasses(applied, false), true, firstPending, decision.converts())
		}),
	}, versions), decision)
}

func refusedAsTheBootRefuses(precheck UpgradePrecheck, decision upgradeConversionDecision) UpgradePrecheck {
	if !decision.attempts() || len(decision.unrecognised) == 0 {
		return precheck
	}
	answer := conversionRefusal(precheck, versionsOf(decision.pending), decision.unrecognised).Result
	for _, version := range decision.unrecognised {
		answer.Findings = append(answer.Findings, UpgradeFinding{
			Migration: int64(version),
			Condition: unrecognisedCondition,
			Rows:      1,
			Issues:    []string{},
		})
	}
	return answer
}

func firstPendingVersion(applied map[int64]bool) (int64, error) {
	all, err := migrations.All()
	if err != nil {
		return 0, err
	}
	for _, migration := range all {
		if !applied[int64(migration.Version)] {
			return int64(migration.Version), nil
		}
	}
	return 0, nil
}

func pendingClasses(applied map[int64]bool, refusingOnly bool) []upgradeClass {
	var classes []upgradeClass
	for _, class := range upgradeClasses {
		if !applied[class.version] && (class.refuses || !refusingOnly) {
			classes = append(classes, class)
		}
	}
	slices.SortStableFunc(classes, func(a, b upgradeClass) int { return cmp.Compare(a.version, b.version) })
	return classes
}

func inSavepoint(ctx context.Context, q UpgradePrecheckReader, name string, read func()) {
	if _, err := q.Exec(ctx, "savepoint "+name); err != nil {
		read()
		return
	}
	read()
	if _, err := q.Exec(ctx, "rollback to savepoint "+name); err != nil {
		return
	}
	_, _ = q.Exec(ctx, "release savepoint "+name)
}

func checkInSavepoint(ctx context.Context, q UpgradePrecheckReader, read func() upgradeCheckOutcome) upgradeCheckOutcome {
	var outcome upgradeCheckOutcome
	inSavepoint(ctx, q, "upgrade_precheck_check", func() { outcome = read() })
	return outcome
}

// RecheckUpgradeVersion runs inside the migration transaction that is about to apply version (a
// *pg.MigrationTx, READ COMMITTED). For a version no check guards it reads nothing and answers
// clean. For a guarded version it reruns the writer census first, which takes no table lock, so a
// live daemon of another project refuses at once. Then it chooses the refusing classes of every
// version still pending, takes each relation they read, in share mode, in a fixed order and within
// recheckLockTimeout, and reads those same classes again: each class is read again in every
// transaction before the one that applies its migration, so a write that lands while an earlier
// version runs is read before a migration erases what the class reads. A class of a later version
// whose columns a pending migration still builds waits for a later transaction. A lock that does
// not come within the bound leaves the census its answer and makes the suspension check unknown
// with the timeout code. The answer names those two checks alone, and the caller applies the
// migration only when it is clean.
func RecheckUpgradeVersion(ctx context.Context, tx UpgradeRecheckTx, project string, version int64) UpgradePrecheck {
	return recheckUpgradeVersion(ctx, tx, project, version, recheckLockTimeout)
}

func recheckUpgradeVersion(ctx context.Context, tx UpgradeRecheckTx, project string, version int64, lockBound time.Duration) UpgradePrecheck {
	if !slices.Contains(UpgradeGuardedVersions(), version) {
		return UpgradePrecheck{
			Status:             UpgradeClean,
			Checks:             []UpgradeCheck{},
			Findings:           []UpgradeFinding{},
			SuspensionVersions: []SuspensionVersion{},
			Reported:           []UpgradeNote{},
		}
	}
	applied, recorded, err := appliedVersions(ctx, tx)
	switch {
	case err != nil:
		return UpgradePrecheckFailure(UpgradePrecheckErrorCode(err, PrecheckErrorQuery))
	case !recorded:
		return uninitializedPrecheck()
	}
	versions := suspensionVersionReport(applied, nil)
	columns, err := readColumns(ctx, tx, precheckRelations)
	if err != nil {
		return unreadablePrecheck(UpgradePrecheckErrorCode(err, PrecheckErrorQuery), versions)
	}
	cutover, err := readCutover(ctx, tx)
	if err != nil {
		return unreadablePrecheck(UpgradePrecheckErrorCode(err, PrecheckErrorQuery), versions)
	}
	versions = suspensionVersionReport(applied, cutover.capture)
	census := checkInSavepoint(ctx, tx, func() upgradeCheckOutcome { return censusCheck(ctx, tx, project, columns) })
	if stopped := precheckOf([]upgradeCheckOutcome{census}, versions); stopped.Stops() {
		return stopped
	}
	classes := pendingClasses(applied, true)
	if err := lockRecheckRelations(ctx, tx, classes, columns, lockBound); err != nil {
		return precheckOf([]upgradeCheckOutcome{
			census,
			unknownCheck(CheckSuspensionPreservation, UpgradePrecheckErrorCode(err, PrecheckErrorQuery)),
		}, versions)
	}
	return precheckOf([]upgradeCheckOutcome{
		census,
		checkInSavepoint(ctx, tx, func() upgradeCheckOutcome {
			return suspensionCheck(ctx, tx, applied, columns, classes, false, version, cutover.converts(applied))
		}),
	}, versions)
}

const recheckLockTimeout = 30 * time.Second

func lockRecheckRelations(ctx context.Context, tx UpgradeRecheckTx, classes []upgradeClass, columns relationColumns, lockBound time.Duration) error {
	var locked []string
	for _, class := range classes {
		locked = append(locked, class.reads...)
	}
	if len(locked) == 0 {
		return nil
	}
	locked = append(locked, "issues")
	slices.Sort(locked)
	var bound string
	if err := tx.QueryRow(ctx, "select current_setting('lock_timeout')").Scan(&bound); err != nil {
		return fmt.Errorf("read the transaction's lock bound: %w", err)
	}
	if _, err := tx.Exec(ctx, "select set_config('lock_timeout', $1, true)",
		fmt.Sprintf("%dms", lockBound.Milliseconds())); err != nil {
		return fmt.Errorf("bound the recheck's lock waits: %w", err)
	}
	for _, relation := range slices.Compact(locked) {
		if !columns.has(relation) {
			continue
		}
		if _, err := tx.Exec(ctx, "lock table "+pgx.Identifier{relation}.Sanitize()+" in share mode"); err != nil {
			return fmt.Errorf("lock %s against a writer: %w", relation, err)
		}
	}
	if _, err := tx.Exec(ctx, "select set_config('lock_timeout', $1, true)", bound); err != nil {
		return fmt.Errorf("restore the transaction's lock bound: %w", err)
	}
	return nil
}

type upgradeCheckOutcome struct {
	check          UpgradeCheck
	findings       []UpgradeFinding
	notes          []UpgradeNote
	unreadProjects []string
	unnamedWriters int64
	unnamedHolds   []string
}

func precheckOf(outcomes []upgradeCheckOutcome, versions []SuspensionVersion) UpgradePrecheck {
	precheck := UpgradePrecheck{
		Status:             UpgradeClean,
		Checks:             make([]UpgradeCheck, 0, len(outcomes)),
		Findings:           []UpgradeFinding{},
		SuspensionVersions: versions,
		Reported:           []UpgradeNote{},
	}
	decided := false
	for _, outcome := range outcomes {
		precheck.Checks = append(precheck.Checks, outcome.check)
		precheck.Findings = append(precheck.Findings, outcome.findings...)
		precheck.Reported = append(precheck.Reported, outcome.notes...)
		switch {
		case decided:
		case outcome.check.Status == UpgradeRefused:
			precheck.Status, decided = UpgradeRefused, true
		case outcome.check.Status == UpgradeUnknown || outcome.check.Status == CheckUninitialized:
			code := outcome.check.Code()
			precheck.Status, precheck.Error, decided = UpgradeUnknown, &code, true
		}
	}
	return precheck
}

func uninitializedPrecheck() UpgradePrecheck {
	precheck := UpgradePrecheckFailure(PrecheckErrorSchema)
	for i := range precheck.Checks {
		precheck.Checks[i].Status = CheckUninitialized
	}
	return precheck
}

func unreadablePrecheck(code string, versions []SuspensionVersion) UpgradePrecheck {
	precheck := UpgradePrecheckFailure(code)
	precheck.SuspensionVersions = versions
	return precheck
}

const (
	cutoverNative    = "native"
	cutoverConverted = "converted"
)

const cutoverTableHeld = `select exists (select 1 from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
	where c.relname = 'upgrade_cutover' and c.relkind in ('r', 'p') and n.nspname = any (current_schemas(true)))`

const cutoverStanding = `select conversion_id::text, state, admission_contract, coalesce(capture, '{}'::jsonb)
	from upgrade_cutover where state <> 'reversed'`

type cutoverRow struct {
	id       string
	state    string
	contract string
	capture  map[string]string
}

func readCutover(ctx context.Context, q UpgradePrecheckReader) (cutoverRow, error) {
	var held bool
	if err := q.QueryRow(ctx, cutoverTableHeld).Scan(&held); err != nil {
		return cutoverRow{}, fmt.Errorf("look for upgrade_cutover: %w", err)
	}
	if !held {
		return cutoverRow{}, nil
	}
	var read cutoverRow
	switch err := q.QueryRow(ctx, cutoverStanding).Scan(&read.id, &read.state, &read.contract, &read.capture); {
	case errors.Is(err, pgx.ErrNoRows):
		return cutoverRow{}, nil
	case err != nil:
		return cutoverRow{}, fmt.Errorf("read the cutover row of this store: %w", err)
	}
	return read, nil
}

func (c cutoverRow) converts(applied map[int64]bool) bool {
	all, err := migrations.All()
	if err != nil {
		return false
	}
	return conversionDecisionOf(recordedOf(applied), all, c.state).converts()
}

func recordedOf(applied map[int64]bool) map[int]bool {
	recorded := make(map[int]bool, len(applied))
	for version := range applied {
		recorded[int(version)] = true
	}
	return recorded
}

func suspensionVersionReport(applied map[int64]bool, capture map[string]string) []SuspensionVersion {
	report := make([]SuspensionVersion, 0, len(suspensionVersions()))
	for _, version := range suspensionVersions() {
		history := HistoryNotApplied
		if applied[version] {
			history = HistoryUnavailable
			if capture[strconv.FormatInt(version, 10)] == HistoryCaptured {
				history = HistoryCaptured
			}
		}
		report = append(report, SuspensionVersion{Migration: version, Applied: applied[version], History: history})
	}
	return report
}

func appliedVersions(ctx context.Context, q UpgradePrecheckReader) (map[int64]bool, bool, error) {
	recorded, err := pg.SchemaVersionExists(ctx, q)
	if err != nil || !recorded {
		return nil, false, err
	}
	rows, err := q.Query(ctx, "select version::bigint from schema_version")
	if err != nil {
		return nil, true, fmt.Errorf("read schema_version: %w", err)
	}
	applied := map[int64]bool{}
	var version int64
	if _, err := pgx.ForEachRow(rows, []any{&version}, func() error {
		applied[version] = true
		return nil
	}); err != nil {
		return nil, true, fmt.Errorf("read schema_version: %w", err)
	}
	return applied, true, nil
}

var precheckRelations = []string{
	"claims", "daemon_boot", "issue_release_worker_sessions", "issue_releases", "issues", "leader", "listener_reports",
	"outbox", "pending_task_deliveries", "plan_tasks", "pod_holds", "pod_release_give_ups", "pod_releases",
	"pod_replacements", "pod_resumes", "pod_wake_backstops", "project_pause_pod_holds", "project_pause_stops",
	"project_pauses", "run_retros", "writer_retirements",
}

type relationColumns map[string]map[string]bool

func (c relationColumns) has(relation string) bool { return len(c[relation]) > 0 }

func (c relationColumns) column(relation, column string) bool { return c[relation][column] }

func (c relationColumns) holds(names ...string) bool {
	for _, name := range names {
		relation, column, qualified := strings.Cut(name, ".")
		if !c.has(relation) || (qualified && !c.column(relation, column)) {
			return false
		}
	}
	return true
}

func readColumns(ctx context.Context, q UpgradePrecheckReader, relations []string) (relationColumns, error) {
	rows, err := q.Query(ctx, `with named as (
			select distinct on (c.relname) c.relname::text as relation, c.oid
			from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
			where c.relname = any($1::text[]) and n.nspname = any (current_schemas(true))
				and c.relkind = any ('{r,p,v,m,f}')
			order by c.relname, array_position(current_schemas(true), n.nspname))
		select named.relation, a.attname::text from named
		join pg_catalog.pg_attribute a on a.attrelid = named.oid
		where a.attnum > 0 and not a.attisdropped`, relations)
	if err != nil {
		return nil, fmt.Errorf("read the columns of the relations the precheck reads: %w", err)
	}
	columns := relationColumns{}
	var relation, column string
	if _, err := pgx.ForEachRow(rows, []any{&relation, &column}, func() error {
		if columns[relation] == nil {
			columns[relation] = map[string]bool{}
		}
		columns[relation][column] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the columns of the relations the precheck reads: %w", err)
	}
	return columns, nil
}

func uninitializedCheck(name string) upgradeCheckOutcome {
	return upgradeCheckOutcome{check: UpgradeCheck{Name: name, Status: CheckUninitialized, code: PrecheckErrorSchema}}
}

func unknownCheck(name, code string) upgradeCheckOutcome {
	return upgradeCheckOutcome{check: UpgradeCheck{Name: name, Status: UpgradeUnknown, code: code}}
}

func cleanCheck(name string) upgradeCheckOutcome {
	return upgradeCheckOutcome{check: UpgradeCheck{Name: name, Status: UpgradeClean}}
}

func appliedCheck(name string) upgradeCheckOutcome {
	return upgradeCheckOutcome{check: UpgradeCheck{Name: name, Status: CheckAlreadyApplied}}
}

func refusedCheck(name string, findings []UpgradeFinding) upgradeCheckOutcome {
	return upgradeCheckOutcome{check: UpgradeCheck{Name: name, Status: UpgradeRefused}, findings: findings}
}

func countCondition(ctx context.Context, q UpgradePrecheckReader, sql string, args ...any) (int64, []string, error) {
	var rows int64
	var issues []string
	if err := q.QueryRow(ctx, sql, args...).Scan(&rows, &issues); err != nil {
		return 0, nil, err
	}
	if issues == nil {
		issues = []string{}
	}
	return rows, issues, nil
}

const censusLocks = `select l.classid::bigint, l.objid::bigint, l.objsubid::int, a.application_name
	from pg_catalog.pg_locks l left join pg_catalog.pg_stat_activity a on a.pid = l.pid
	where l.locktype = 'advisory' and l.granted and l.pid <> pg_backend_pid()
		and l.database = (select oid from pg_catalog.pg_database where datname = current_database())`

type advisoryLock struct {
	key      int64
	classid  int64
	objid    int64
	objsubid int32
	project  string
	parsed   bool
}

func censusCheck(ctx context.Context, q UpgradePrecheckReader, project string, columns relationColumns) upgradeCheckOutcome {
	if !columns.holds("daemon_boot.project") {
		return uninitializedCheck(CheckWriterCensus)
	}
	locks, err := readAdvisoryLocks(ctx, q)
	if err != nil {
		return unknownCheck(CheckWriterCensus, UpgradePrecheckErrorCode(err, PrecheckErrorQuery))
	}
	candidates, err := censusCandidates(ctx, q, project, columns, locks)
	if err != nil {
		return unknownCheck(CheckWriterCensus, UpgradePrecheckErrorCode(err, PrecheckErrorQuery))
	}
	holders, err := censusHolders(ctx, q, project, columns, candidates)
	if err != nil {
		return unknownCheck(CheckWriterCensus, UpgradePrecheckErrorCode(err, PrecheckErrorQuery))
	}
	named := append(slices.Clone(candidates), project)
	keys, err := readProjectKeys(ctx, q, append(slices.Clone(holders), project))
	if err != nil {
		return unknownCheck(CheckWriterCensus, UpgradePrecheckErrorCode(err, PrecheckErrorQuery))
	}

	var held, writing, quiet []string
	unknown := false
	for _, candidate := range candidates {
		key := keys[candidate]
		holds := slices.ContainsFunc(locks, func(lock advisoryLock) bool {
			return lock.objsubid == 1 && lock.key == key.Hold && lock.parsed && lock.project == candidate
		})
		writes := slices.ContainsFunc(locks, func(lock advisoryLock) bool {
			return lock.objsubid == 2 && lock.classid == key.WriterClass && lock.objid == key.Writer
		})
		if holds {
			held = append(held, candidate)
		}
		if writes {
			writing = append(writing, candidate)
		}
		if !holds && !writes {
			quiet = append(quiet, candidate)
		}
	}
	retired, err := readRetirements(ctx, q, quiet, columns)
	if err != nil {
		return unknownCheck(CheckWriterCensus, UpgradePrecheckErrorCode(err, PrecheckErrorQuery))
	}
	var unread, unnamedHolds []string
	var unnamedWriters int64
	for _, candidate := range quiet {
		if !retired[candidate] {
			unknown = true
			unread = append(unread, candidate)
		}
	}
	for _, lock := range locks {
		switch {
		case lock.objsubid == 2 && lock.classid == keys[project].WriterClass:
			if !slices.ContainsFunc(named, func(project string) bool { return keys[project].Writer == lock.objid }) {
				unknown = true
				unnamedWriters++
			}
		case lock.objsubid == 1 && !(lock.parsed && keys[lock.project].Hold == lock.key):
			for _, holder := range holders {
				if keys[holder].Hold == lock.key {
					unknown = true
					unnamedHolds = append(unnamedHolds, holder)
				}
			}
		}
	}

	var findings []UpgradeFinding
	for _, found := range []struct {
		condition string
		projects  []string
	}{{censusHoldCondition, held}, {censusWriterCondition, writing}} {
		if len(found.projects) == 0 {
			continue
		}
		slices.Sort(found.projects)
		findings = append(findings, UpgradeFinding{
			Condition: found.condition,
			Rows:      int64(len(found.projects)),
			Issues:    []string{},
			Projects:  slices.Compact(found.projects),
		})
	}
	switch {
	case len(findings) > 0:
		return refusedCheck(CheckWriterCensus, findings)
	case unknown:
		outcome := unknownCheck(CheckWriterCensus, PrecheckErrorWriterUnknown)
		slices.Sort(unread)
		outcome.unreadProjects = slices.Compact(unread)
		slices.Sort(unnamedHolds)
		outcome.unnamedHolds = slices.Compact(unnamedHolds)
		outcome.unnamedWriters = unnamedWriters
		outcome.findings = censusUnknownFindings(outcome)
		return outcome
	}
	return cleanCheck(CheckWriterCensus)
}

func censusUnknownFindings(outcome upgradeCheckOutcome) []UpgradeFinding {
	var findings []UpgradeFinding
	if len(outcome.unreadProjects) > 0 {
		findings = append(findings, UpgradeFinding{Condition: censusUnreadCondition,
			Rows: int64(len(outcome.unreadProjects)), Issues: []string{}, Projects: outcome.unreadProjects})
	}
	if outcome.unnamedWriters > 0 {
		findings = append(findings, UpgradeFinding{Condition: censusUnnamedWriterCondition,
			Rows: outcome.unnamedWriters, Issues: []string{}})
	}
	if len(outcome.unnamedHolds) > 0 {
		findings = append(findings, UpgradeFinding{Condition: censusUnnamedHoldCondition,
			Rows: int64(len(outcome.unnamedHolds)), Issues: []string{}, Projects: outcome.unnamedHolds})
	}
	return findings
}

func readAdvisoryLocks(ctx context.Context, q UpgradePrecheckReader) ([]advisoryLock, error) {
	rows, err := q.Query(ctx, censusLocks)
	if err != nil {
		return nil, fmt.Errorf("read the advisory locks of this database: %w", err)
	}
	var locks []advisoryLock
	var lock advisoryLock
	var name *string
	if _, err := pgx.ForEachRow(rows, []any{&lock.classid, &lock.objid, &lock.objsubid, &name}, func() error {
		read := lock
		read.key = int64(uint64(uint32(read.classid))<<32 | uint64(uint32(read.objid)))
		if name != nil {
			read.project, _, _, _ = parseHoldName(*name)
			read.parsed = read.project != ""
		}
		locks = append(locks, read)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the advisory locks of this database: %w", err)
	}
	return locks, nil
}

func censusCandidates(ctx context.Context, q UpgradePrecheckReader, project string, columns relationColumns, locks []advisoryLock) ([]string, error) {
	candidates := map[string]bool{}
	for _, lock := range locks {
		if lock.parsed {
			candidates[lock.project] = true
		}
	}
	read := []string{"select distinct project::text from daemon_boot"}
	if columns.holds("leader.project") {
		read = append(read, "select project::text from leader")
	}
	return readCensusProjects(ctx, q, project, candidates, read)
}

func censusHolders(ctx context.Context, q UpgradePrecheckReader, project string, columns relationColumns, candidates []string) ([]string, error) {
	holders := map[string]bool{}
	for _, candidate := range candidates {
		holders[candidate] = true
	}
	var read []string
	if columns.holds("issues.project") {
		read = append(read, "select distinct upper(project::text) from issues")
	}
	if columns.holds("claims.project") {
		read = append(read, "select distinct upper(project::text) from claims")
	}
	return readCensusProjects(ctx, q, project, holders, read)
}

func readCensusProjects(ctx context.Context, q UpgradePrecheckReader, project string, projects map[string]bool, read []string) ([]string, error) {
	for _, sql := range read {
		rows, err := q.Query(ctx, sql)
		if err != nil {
			return nil, fmt.Errorf("read the projects this database records: %w", err)
		}
		var recorded string
		if _, err := pgx.ForEachRow(rows, []any{&recorded}, func() error {
			projects[recorded] = true
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the projects this database records: %w", err)
		}
	}
	delete(projects, project)
	delete(projects, "")
	named := make([]string, 0, len(projects))
	for name := range projects {
		named = append(named, name)
	}
	slices.Sort(named)
	return named, nil
}

func readProjectKeys(ctx context.Context, q UpgradePrecheckReader, projects []string) (map[string]pg.ProjectKeys, error) {
	keys := make(map[string]pg.ProjectKeys, len(projects))
	for _, project := range projects {
		computed, err := pg.ProjectKeysOf(ctx, q, project)
		if err != nil {
			return nil, fmt.Errorf("read the keys of the projects this database records: %w", err)
		}
		keys[project] = computed
	}
	return keys, nil
}

const censusRetired = `select r.project from writer_retirements r join leader l on l.project = r.project
	where r.project = any($1::text[]) and r.fenced_epoch = l.epoch`

func readRetirements(ctx context.Context, q UpgradePrecheckReader, projects []string, columns relationColumns) (map[string]bool, error) {
	retired := map[string]bool{}
	if len(projects) == 0 || !columns.holds("writer_retirements.project", "writer_retirements.fenced_epoch",
		"leader.project", "leader.epoch") {
		return retired, nil
	}
	rows, err := q.Query(ctx, censusRetired, projects)
	if err != nil {
		return nil, fmt.Errorf("read the retired writers this database records: %w", err)
	}
	var project string
	if _, err := pgx.ForEachRow(rows, []any{&project}, func() error {
		retired[project] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the retired writers this database records: %w", err)
	}
	return retired, nil
}

const legacyWaitsQuery = `with running as (
		select p.issue, p.generation, p.task
		from plan_tasks p join issues i on i.key = p.issue and i.generation = p.generation
		where p.state = 'running' and p.step_wait = 'agent' and %s and p.running_kind = 'retro'),
	judged as (
		select r.issue,
			(select case when count(*) = 1 then bool_or(s.task = r.task) else true end from (
				select t.task from plan_tasks t
				where t.issue = r.issue and t.generation = r.generation
					and not exists (select 1 from plan_tasks o
						where o.issue = t.issue and o.generation = t.generation and t.task = any(o.needs))) s) as merges,
			%s as beside
		from running r)
	select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
	from judged where not merges or beside`

func legacyWaitsCheck(ctx context.Context, q UpgradePrecheckReader, applied map[int64]bool, columns relationColumns) upgradeCheckOutcome {
	if applied[versionLegacyAgentWaits] {
		return appliedCheck(CheckLegacyAgentWaits)
	}
	if !columns.holds("plan_tasks.issue", "plan_tasks.generation", "plan_tasks.task", "plan_tasks.state",
		"plan_tasks.step_wait", "plan_tasks.running_kind", "plan_tasks.needs", "issues.key", "issues.generation",
		"run_retros.issue", "run_retros.generation") {
		return uninitializedCheck(CheckLegacyAgentWaits)
	}
	effect := "true"
	if columns.column("plan_tasks", "agent_wait_effect") {
		effect = "p.agent_wait_effect = 0"
	}
	beside := "false"
	if columns.column("run_retros", "retro_beside_merge") {
		beside = `coalesce((select x.retro_beside_merge from run_retros x
			where x.issue = r.issue and x.generation = r.generation), false)`
	}
	rows, issues, err := countCondition(ctx, q, fmt.Sprintf(legacyWaitsQuery, effect, beside))
	if err != nil {
		return unknownCheck(CheckLegacyAgentWaits, UpgradePrecheckErrorCode(err, PrecheckErrorQuery))
	}
	if rows == 0 {
		return cleanCheck(CheckLegacyAgentWaits)
	}
	return refusedCheck(CheckLegacyAgentWaits, []UpgradeFinding{{
		Migration: versionLegacyAgentWaits,
		Condition: legacyWaitCondition,
		Rows:      rows,
		Issues:    issues,
	}})
}

const obsoleteHoldsConditions = 15

type obsoleteHoldsRow struct {
	condition string
	rows      int64
	issues    []string
}

func obsoleteHoldsCheck(ctx context.Context, q UpgradePrecheckReader, applied map[int64]bool) upgradeCheckOutcome {
	if applied[versionObsoleteHolds] {
		return appliedCheck(CheckObsoleteHolds)
	}
	rows, err := q.Query(ctx, obsoleteHoldsPrecheck)
	if err != nil {
		return unknownCheck(CheckObsoleteHolds, UpgradePrecheckErrorCode(err, PrecheckErrorQuery))
	}
	var read []obsoleteHoldsRow
	var row obsoleteHoldsRow
	if _, err := pgx.ForEachRow(rows, []any{&row.condition, &row.rows, &row.issues}, func() error {
		read = append(read, obsoleteHoldsRow{condition: row.condition, rows: row.rows, issues: slices.Clone(row.issues)})
		return nil
	}); err != nil {
		return unknownCheck(CheckObsoleteHolds, UpgradePrecheckErrorCode(err, PrecheckErrorQuery))
	}
	if !obsoleteHoldsShape(read) {
		return unknownCheck(CheckObsoleteHolds, PrecheckErrorQuery)
	}
	var findings []UpgradeFinding
	for _, counted := range read {
		if counted.rows == 0 {
			continue
		}
		issues := counted.issues
		if issues == nil {
			issues = []string{}
		}
		findings = append(findings, UpgradeFinding{
			Migration: versionObsoleteHolds,
			Condition: counted.condition,
			Rows:      counted.rows,
			Issues:    issues,
		})
	}
	if len(findings) == 0 {
		return cleanCheck(CheckObsoleteHolds)
	}
	return refusedCheck(CheckObsoleteHolds, findings)
}

func obsoleteHoldsShape(read []obsoleteHoldsRow) bool {
	if len(read) != obsoleteHoldsConditions {
		return false
	}
	seen := map[string]bool{}
	for _, counted := range read {
		switch {
		case counted.condition == "", seen[counted.condition], counted.rows < 0,
			int64(len(counted.issues)) > counted.rows, counted.rows == 0 && len(counted.issues) > 0:
			return false
		}
		seen[counted.condition] = true
	}
	return true
}

func suspensionCheck(ctx context.Context, q UpgradePrecheckReader, applied map[int64]bool, columns relationColumns,
	classes []upgradeClass, report bool, firstPending int64, converting bool) upgradeCheckOutcome {
	workflow := columns.holds("issues.key", "issues.status")
	if report && !workflow {
		return uninitializedCheck(CheckSuspensionPreservation)
	}
	var findings []UpgradeFinding
	var notes []UpgradeNote
	code := ""
	for _, class := range classes {
		refuses := class.refuses && !converting
		switch {
		case !report && !refuses:
			continue
		case !workflow || !columns.holds(class.needs...):
			if code == "" && (class.version <= firstPending || class.rowsBeforeBuilt) {
				code = PrecheckErrorSchema
			}
			continue
		case !columns.holds(class.guarded...):
			continue
		}
		var counted upgradeClassRows
		var err error
		inSavepoint(ctx, q, "upgrade_precheck_class", func() { counted, err = countUpgradeClass(ctx, q, class) })
		if err != nil {
			if code == "" {
				code = UpgradePrecheckErrorCode(err, PrecheckErrorQuery)
			}
			continue
		}
		if refuses && counted.inWorkflow > 0 {
			findings = append(findings, UpgradeFinding{
				Migration: class.version,
				Condition: class.name,
				Rows:      counted.inWorkflow,
				Issues:    counted.issues,
			})
		}
		if !report {
			continue
		}
		if !refuses {
			notes = append(notes, UpgradeNote{
				Migration: class.version,
				Condition: class.name,
				Rows:      counted.inWorkflow,
				Issues:    counted.issues,
			})
		}
		notes = append(notes, UpgradeNote{
			Migration:     class.version,
			Condition:     class.name,
			Rows:          counted.outOfWorkflow,
			Issues:        counted.leftWorkflow,
			OutOfWorkflow: true,
		})
	}
	pending := slices.ContainsFunc(suspensionCheckVersions(), func(version int64) bool { return !applied[version] })
	outcome := upgradeCheckOutcome{notes: notes}
	switch {
	case len(findings) > 0:
		outcome.check = UpgradeCheck{Name: CheckSuspensionPreservation, Status: UpgradeRefused}
		outcome.findings = findings
	case code != "":
		outcome.check = UpgradeCheck{Name: CheckSuspensionPreservation, Status: UpgradeUnknown, code: code}
	case !pending:
		outcome.check = UpgradeCheck{Name: CheckSuspensionPreservation, Status: CheckAlreadyApplied}
	default:
		outcome.check = UpgradeCheck{Name: CheckSuspensionPreservation, Status: UpgradeClean}
	}
	return outcome
}

// UpgradePrecheckErrorCode maps an error to the bounded code the precheck prints, and to fallback
// for anything it does not name. Nothing of the error itself is ever printed.
func UpgradePrecheckErrorCode(err error, fallback string) string {
	if err == nil {
		return fallback
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return PrecheckErrorTimeout
	}
	var served *pgconn.PgError
	if errors.As(err, &served) {
		switch served.Code {
		case "57014", "55P03":
			return PrecheckErrorTimeout
		case "42501", "28000", "28P01":
			return PrecheckErrorPermission
		case "42P01", "42703", "3F000", "42883":
			return PrecheckErrorSchema
		case "3D000":
			return PrecheckErrorConnect
		}
		if strings.HasPrefix(served.Code, "08") {
			return PrecheckErrorConnect
		}
		return fallback
	}
	var dial *pgconn.ConnectError
	if errors.As(err, &dial) {
		return PrecheckErrorConnect
	}
	var reached net.Error
	if errors.As(err, &reached) {
		return PrecheckErrorConnect
	}
	return fallback
}
