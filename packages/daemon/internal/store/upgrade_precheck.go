package store

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"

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
	censusHoldCondition   = "another project's daemon holds its hold key on this database"
	censusWriterCondition = "another project holds this database's writer gate"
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
func PrecheckUpgrade(ctx context.Context, q UpgradePrecheckReader, project string) UpgradePrecheck {
	applied, recorded, err := appliedVersions(ctx, q)
	switch {
	case err != nil:
		return UpgradePrecheckFailure(UpgradePrecheckErrorCode(err, PrecheckErrorQuery))
	case !recorded:
		return uninitializedPrecheck()
	}
	versions := suspensionVersionReport(applied, nil)
	columns, err := readColumns(ctx, q, precheckRelations)
	if err != nil {
		return unreadablePrecheck(UpgradePrecheckErrorCode(err, PrecheckErrorQuery), versions)
	}
	cutover, err := readCutover(ctx, q)
	if err != nil {
		return unreadablePrecheck(UpgradePrecheckErrorCode(err, PrecheckErrorQuery), versions)
	}
	versions = suspensionVersionReport(applied, cutover.capture)
	return precheckOf([]upgradeCheckOutcome{
		checkInSavepoint(ctx, q, func() upgradeCheckOutcome { return censusCheck(ctx, q, project, columns) }),
		checkInSavepoint(ctx, q, func() upgradeCheckOutcome { return legacyWaitsCheck(ctx, q, applied, columns) }),
		checkInSavepoint(ctx, q, func() upgradeCheckOutcome { return obsoleteHoldsCheck(ctx, q, applied) }),
		checkInSavepoint(ctx, q, func() upgradeCheckOutcome {
			return suspensionCheck(ctx, q, applied, columns, suspensionCheckVersions(), true, cutover.converts(applied))
		}),
	}, versions)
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
// *pg.MigrationTx, READ COMMITTED). For a lossy suspension version it takes each relation the
// classes of that version read in share mode, in a fixed order, and then reruns the writer census
// and that version's refusing classes; for every other version it reads nothing and answers
// clean. The caller applies the migration only when the answer is clean.
func RecheckUpgradeVersion(ctx context.Context, tx UpgradeRecheckTx, project string, version int64) UpgradePrecheck {
	if !slices.Contains(suspensionVersions(), version) {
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
	if err == nil {
		err = lockRecheckRelations(ctx, tx, version, columns)
	}
	if err != nil {
		return unreadablePrecheck(UpgradePrecheckErrorCode(err, PrecheckErrorQuery), versions)
	}
	cutover, err := readCutover(ctx, tx)
	if err != nil {
		return unreadablePrecheck(UpgradePrecheckErrorCode(err, PrecheckErrorQuery), versions)
	}
	versions = suspensionVersionReport(applied, cutover.capture)
	return precheckOf([]upgradeCheckOutcome{
		checkInSavepoint(ctx, tx, func() upgradeCheckOutcome { return censusCheck(ctx, tx, project, columns) }),
		checkInSavepoint(ctx, tx, func() upgradeCheckOutcome {
			return suspensionCheck(ctx, tx, applied, columns, []int64{version}, false, cutover.converts(applied))
		}),
	}, versions)
}

var censusRelations = []string{"daemon_boot", "leader", "writer_retirements"}

func lockRecheckRelations(ctx context.Context, tx UpgradeRecheckTx, version int64, columns relationColumns) error {
	locked := append(slices.Clone(censusRelations), "issues")
	for _, class := range upgradeClasses {
		if class.version == version {
			locked = append(locked, class.reads...)
		}
	}
	slices.Sort(locked)
	for _, relation := range slices.Compact(locked) {
		if !columns.has(relation) {
			continue
		}
		if _, err := tx.Exec(ctx, "lock table "+pgx.Identifier{relation}.Sanitize()+" in share mode"); err != nil {
			return fmt.Errorf("lock %s against a writer: %w", relation, err)
		}
	}
	return nil
}

type upgradeCheckOutcome struct {
	check          UpgradeCheck
	findings       []UpgradeFinding
	notes          []UpgradeNote
	unreadProjects []string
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

const censusKeys = `select p, hashtextextended('legion.daemon:' || p, 0)::bigint,
	(hashtext(p)::bigint & 4294967295) from unnest($1::text[]) as p`

type advisoryLock struct {
	key      int64
	classid  int64
	objid    int64
	objsubid int32
	project  string
	parsed   bool
}

type projectKeys struct {
	hold   int64
	writer int64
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
	named := append(slices.Clone(candidates), project)
	keys, err := readProjectKeys(ctx, q, named)
	if err != nil {
		return unknownCheck(CheckWriterCensus, UpgradePrecheckErrorCode(err, PrecheckErrorQuery))
	}

	var held, writing, quiet []string
	unknown := false
	for _, candidate := range candidates {
		key := keys[candidate]
		holds := slices.ContainsFunc(locks, func(lock advisoryLock) bool {
			return lock.objsubid == 1 && lock.key == key.hold && lock.parsed && lock.project == candidate
		})
		writes := slices.ContainsFunc(locks, func(lock advisoryLock) bool {
			return lock.objsubid == 2 && lock.classid == int64(pg.NamespaceLeader) && lock.objid == key.writer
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
	var unread []string
	for _, candidate := range quiet {
		if !retired[candidate] {
			unknown = true
			unread = append(unread, candidate)
		}
	}
	for _, lock := range locks {
		switch {
		case lock.objsubid == 2 && lock.classid == int64(pg.NamespaceLeader):
			if !slices.ContainsFunc(named, func(project string) bool { return keys[project].writer == lock.objid }) {
				unknown = true
			}
		case lock.objsubid == 1 && !(lock.parsed && keys[lock.project].hold == lock.key):
			if slices.ContainsFunc(candidates, func(candidate string) bool { return keys[candidate].hold == lock.key }) {
				unknown = true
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
		return outcome
	}
	return cleanCheck(CheckWriterCensus)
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
	for _, sql := range read {
		rows, err := q.Query(ctx, sql)
		if err != nil {
			return nil, fmt.Errorf("read the projects this database records: %w", err)
		}
		var recorded string
		if _, err := pgx.ForEachRow(rows, []any{&recorded}, func() error {
			candidates[recorded] = true
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the projects this database records: %w", err)
		}
	}
	delete(candidates, project)
	delete(candidates, "")
	named := make([]string, 0, len(candidates))
	for candidate := range candidates {
		named = append(named, candidate)
	}
	slices.Sort(named)
	return named, nil
}

func readProjectKeys(ctx context.Context, q UpgradePrecheckReader, projects []string) (map[string]projectKeys, error) {
	keys := map[string]projectKeys{}
	if len(projects) == 0 {
		return keys, nil
	}
	rows, err := q.Query(ctx, censusKeys, projects)
	if err != nil {
		return nil, fmt.Errorf("read the keys of the projects this database records: %w", err)
	}
	var project string
	var hold, writer int64
	if _, err := pgx.ForEachRow(rows, []any{&project, &hold, &writer}, func() error {
		keys[project] = projectKeys{hold: hold, writer: writer}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the keys of the projects this database records: %w", err)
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

type upgradeClass struct {
	version int64
	order   int
	name    string
	refuses bool
	reads   []string
	needs   []string
	guarded []string
	rows    string
}

const upgradeClassCount = `with counted(issue) as (
%s
), split as (
	select c.issue, coalesce(i.status in ('triage', 'icebox', 'backlog', 'done'), false) as left_workflow
	from counted c left join issues i on i.key = c.issue)
select count(*) filter (where not left_workflow)::bigint,
	coalesce(array_agg(distinct issue order by issue) filter (where not left_workflow and issue <> ''), '{}'::text[]),
	count(*) filter (where left_workflow)::bigint,
	coalesce(array_agg(distinct issue order by issue) filter (where left_workflow and issue <> ''), '{}'::text[])
from split`

const heldIssue = `i.issue_state not in ('done', 'verifying') and i.phase not in ('done', 'verifying') and i.status <> 'done'`

var upgradeClasses = []upgradeClass{{
	version: versionObsoleteHolds, order: 70, name: "hold.person", refuses: true,
	reads: []string{"issues", "plan_tasks"},
	needs: []string{"issues.key", "issues.issue_state", "issues.phase", "issues.status", "issues.hold_reason",
		"issues.generation", "plan_tasks.issue", "plan_tasks.generation", "plan_tasks.state", "plan_tasks.hold_reason"},
	rows: `select i.key as issue from issues i
		where ` + heldIssue + ` and i.phase = 'held' and coalesce(i.hold_reason, '') in ('', 'escalated')
	union all
	select t.issue from issues i join plan_tasks t on t.issue = i.key and t.generation = i.generation
		where ` + heldIssue + ` and t.state = 'held' and t.hold_reason in ('', 'escalated')`,
}, {
	version: versionObsoleteHolds, order: 71, name: "hold.daemon",
	reads: []string{"issues", "plan_tasks"},
	needs: []string{"issues.key", "issues.issue_state", "issues.phase", "issues.status", "issues.hold_reason",
		"issues.generation", "plan_tasks.issue", "plan_tasks.generation", "plan_tasks.state", "plan_tasks.hold_reason"},
	rows: `select i.key as issue from issues i
		where ` + heldIssue + ` and i.phase = 'held' and coalesce(i.hold_reason, '') in ('children', 'plan-sinks')
	union all
	select t.issue from issues i join plan_tasks t on t.issue = i.key and t.generation = i.generation
		where ` + heldIssue + ` and t.state = 'held' and t.hold_reason = 'children'`,
}, {
	version: versionObsoleteHolds, order: 72, name: "notice.hold_notices",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	rows: `select o.issue from outbox o
		where o.kind = 'notice' and o.payload->>'kind' in ('resting-root', 'retro-held')`,
}, {
	version: versionTaskWritesRemoved, order: 81, name: "task.git_writes",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	rows: `select o.issue from outbox o
		where o.kind in ('issue_branch', 'task_pull_requests_close', 'task_copy_remove')
			or (o.kind in ('notice', 'controller_notice')
				and o.payload->>'kind' in ('branch-refused', 'task-join-failed', 'base-merged'))`,
}, {
	version: versionTaskWritesRemoved, order: 82, name: "task.join_wait",
	reads: []string{"plan_tasks", "issues"},
	needs: []string{"plan_tasks.issue", "plan_tasks.generation", "plan_tasks.state", "plan_tasks.step_wait",
		"issues.key", "issues.generation"},
	rows: `select t.issue from plan_tasks t join issues i on i.key = t.issue and i.generation = t.generation
		where t.state = 'running' and t.step_wait = 'join'`,
}, {
	version: versionTaskPreparationRemoved, order: 80, name: "task.branch_prep",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	rows: `select o.issue from outbox o
		where o.kind = 'task_branch' and coalesce(o.payload->>'readAttestations', '') <> 'true'`,
}, {
	version: versionIdleReleaseRemoved, order: 12, name: "claim.suspended.released_idle",
	reads: []string{"claims", "project_pause_stops", "project_pauses"},
	needs: []string{"claims.state", "claims.suspended_by", "claims.issue", "claims.token",
		"project_pause_stops.claim", "project_pause_stops.pause_id", "project_pauses.id", "project_pauses.ended_at"},
	rows: `select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'released'
		and c.token not in (select s.claim from project_pause_stops s
			join project_pauses p on p.id = s.pause_id where p.ended_at is null)`,
}, {
	version: versionIdleReleaseRemoved, order: 13, name: "claim.suspended.released_by_open_pause",
	reads: []string{"claims", "project_pause_stops", "project_pauses"},
	needs: []string{"claims.state", "claims.suspended_by", "claims.issue", "claims.token",
		"project_pause_stops.claim", "project_pause_stops.pause_id", "project_pauses.id", "project_pauses.ended_at"},
	rows: `select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'released'
		and c.token in (select s.claim from project_pause_stops s
			join project_pauses p on p.id = s.pause_id where p.ended_at is null)`,
}, {
	version: versionIdleReleaseRemoved, order: 32, name: "pause.held_wake",
	reads:   []string{"pod_resumes"},
	guarded: []string{"pod_resumes.pause_id", "pod_resumes.closed_at", "pod_resumes.issue"},
	rows:    `select r.issue from pod_resumes r where r.pause_id is not null and r.closed_at is null`,
}, {
	version: versionIdleReleaseRemoved, order: 33, name: "pause.pod_hold",
	reads:   []string{"project_pause_pod_holds"},
	guarded: []string{"project_pause_pod_holds.ended_at", "project_pause_pod_holds.issue"},
	rows:    `select h.issue from project_pause_pod_holds h where h.ended_at is null`,
}, {
	version: versionIdleReleaseRemoved, order: 34, name: "pause.replacement_hold",
	reads:   []string{"pod_replacements"},
	needs:   []string{"pod_replacements.issue"},
	guarded: []string{"pod_replacements.pause_hold_id"},
	rows:    `select r.issue from pod_replacements r where r.pause_hold_id is not null`,
}, {
	version: versionIdleReleaseRemoved, order: 40, name: "release.idle.uncommitted",
	reads: []string{"issue_releases", "pod_releases"},
	needs: []string{"issue_releases.issue", "issue_releases.kind", "issue_releases.committed", "issue_releases.id",
		"pod_releases.issue_release_id"},
	rows: `select m.issue from issue_releases m where m.kind <> 'unowned' and not m.committed
		and not exists (select 1 from pod_releases p where p.issue_release_id = m.id)`,
}, {
	version: versionIdleReleaseRemoved, order: 41, name: "release.idle.uncommitted.start_added",
	reads: []string{"issue_releases", "pod_releases", "claims", "issues", "outbox"},
	needs: []string{"issue_releases.issue", "issue_releases.kind", "issue_releases.committed", "issue_releases.id",
		"pod_releases.issue_release_id", "claims.issue", "claims.token", "claims.state", "claims.suspended_by",
		"claims.role", "claims.project", "issues.key", "outbox.kind", "outbox.payload", "outbox.issue"},
	guarded: []string{"issue_releases.suspended"},
	rows: `select c.issue from issue_releases m
		join claims c on c.issue = m.issue and c.token = any(m.suspended)
		join issues i on i.key = c.issue
		where m.kind <> 'unowned' and not m.committed
			and not exists (select 1 from pod_releases p where p.issue_release_id = m.id)
			and c.state = 'suspended' and c.suspended_by = 'released'
			and not exists (select 1 from outbox o where o.issue = c.issue and o.kind = 'supervise'
				and o.payload->>'op' = 'start' and o.payload->>'role' = c.role
				and coalesce(o.payload->>'claim', 'legion-' || c.project || '-' || lower(c.issue) || '-' || c.role) = c.token)`,
}, {
	version: versionIdleReleaseRemoved, order: 42, name: "release.idle.uncommitted.rows_deleted",
	reads: []string{"outbox", "issue_releases", "pod_releases"},
	needs: []string{"outbox.issue", "outbox.id", "outbox.kind", "outbox.payload", "issue_releases.issue",
		"issue_releases.first_row", "issue_releases.last_row", "issue_releases.kind", "issue_releases.committed",
		"issue_releases.id", "pod_releases.issue_release_id"},
	rows: `select o.issue from outbox o
		join issue_releases m on o.issue = m.issue and o.id between m.first_row and m.last_row
		where (o.kind in ('issue_bundle', 'issue_release') or (o.kind = 'supervise' and o.payload->>'op' = 'release'))
			and m.kind <> 'unowned' and not m.committed
			and not exists (select 1 from pod_releases p where p.issue_release_id = m.id)`,
}, {
	version: versionIdleReleaseRemoved, order: 47, name: "release.queued.role_stop",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	rows:  `select o.issue from outbox o where o.kind = 'supervise' and o.payload->>'op' = 'release'`,
}, {
	version: versionIdleReleaseRemoved, order: 49, name: "release.resume_mark",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	rows:  `select o.issue from outbox o where o.kind = 'supervise' and o.payload ? 'releaseResume'`,
}, {
	version: versionIdleReleaseRemoved, order: 52, name: "release.give_up",
	reads:   []string{"pod_release_give_ups"},
	guarded: []string{"pod_release_give_ups.issue"},
	rows:    `select g.issue from pod_release_give_ups g`,
}, {
	version: versionIdleReleaseRemoved, order: 60, name: "wake.open",
	reads:   []string{"pod_resumes"},
	guarded: []string{"pod_resumes.pause_id", "pod_resumes.closed_at", "pod_resumes.issue"},
	rows:    `select r.issue from pod_resumes r where r.pause_id is null and r.closed_at is null`,
}, {
	version: versionIdleReleaseRemoved, order: 61, name: "wake.backstop_armed",
	reads:   []string{"pod_wake_backstops"},
	guarded: []string{"pod_wake_backstops.fired", "pod_wake_backstops.issue"},
	rows:    `select b.issue from pod_wake_backstops b where not b.fired`,
}, {
	version: versionIdleReleaseRemoved, order: 65, name: "wake.listener_report",
	reads:   []string{"listener_reports"},
	guarded: []string{"listener_reports.project"},
	rows:    `select '' as issue from listener_reports`,
}, {
	version: versionSuspensionRemoved, order: 10, name: "claim.suspended.operator", refuses: true,
	reads: []string{"claims"},
	needs: []string{"claims.state", "claims.suspended_by", "claims.issue"},
	rows:  `select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'operator'`,
}, {
	version: versionSuspensionRemoved, order: 11, name: "claim.suspended.controller", refuses: true,
	reads: []string{"claims"},
	needs: []string{"claims.state", "claims.suspended_by", "claims.issue"},
	rows:  `select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'controller'`,
}, {
	version: versionSuspensionRemoved, order: 53, name: "release.unowned_operator_hold",
	reads: []string{"pod_holds"},
	needs: []string{"pod_holds.reason", "pod_holds.issue"},
	rows:  `select h.issue from pod_holds h where h.reason = 'unowned_operator_suspended'`,
}, {
	version: versionBackstopWakesRemoved, order: 62, name: "wake.backstop_start",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	rows:  `select o.issue from outbox o where o.kind = 'supervise' and o.payload->>'wakeKind' = 'backstop'`,
}, {
	version: versionClaimSuspensionRemoved, order: 14, name: "claim.suspended.project_release",
	reads:   []string{"claims"},
	needs:   []string{"claims.state", "claims.issue"},
	guarded: []string{"claims.suspended_by"},
	rows:    `select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'project_release'`,
}, {
	version: versionClaimSuspensionRemoved, order: 15, name: "claim.suspended.daemon",
	reads:   []string{"claims"},
	needs:   []string{"claims.state", "claims.issue"},
	guarded: []string{"claims.suspended_by"},
	rows:    `select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'daemon'`,
}, {
	version: versionClaimSuspensionRemoved, order: 16, name: "claim.suspended.exit",
	reads:   []string{"claims"},
	needs:   []string{"claims.state", "claims.issue"},
	guarded: []string{"claims.suspended_by"},
	rows:    `select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'exit'`,
}, {
	version: versionClaimSuspensionRemoved, order: 17, name: "claim.suspended.no_source",
	reads:   []string{"claims"},
	needs:   []string{"claims.state", "claims.issue"},
	guarded: []string{"claims.suspended_by"},
	rows: `select c.issue from claims c where c.state = 'suspended'
		and c.suspended_by not in ('operator', 'controller', 'released', 'project_release', 'daemon', 'exit')`,
}, {
	version: versionClaimSuspensionRemoved, order: 19, name: "claim.suspended.locator",
	reads: []string{"claims"},
	needs: []string{"claims.state", "claims.issue", "claims.locator"},
	rows:  `select c.issue from claims c where c.state = 'suspended' and c.locator is not null`,
}, {
	version: versionClaimSuspensionRemoved, order: 20, name: "claim.suspended.step_suspended",
	reads:   []string{"claims"},
	needs:   []string{"claims.issue"},
	guarded: []string{"claims.step_suspended"},
	rows:    `select c.issue from claims c where c.step_suspended`,
}, {
	version: versionClaimSuspensionRemoved, order: 63, name: "wake.exit_start",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	rows:  `select o.issue from outbox o where o.kind = 'supervise' and o.payload ? 'exitWake'`,
}, {
	version: versionClaimSuspensionRemoved, order: 64, name: "stop.queued_suspend",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	rows:  `select o.issue from outbox o where o.kind = 'supervise' and o.payload->>'op' = 'suspend'`,
}, {
	version: versionPauseStopsOfTheController, order: 30, name: "pause.open",
	reads: []string{"project_pauses"},
	needs: []string{"project_pauses.ended_at"},
	rows:  `select '' as issue from project_pauses where ended_at is null`,
}, {
	version: versionPauseStopsOfTheController, order: 31, name: "pause.owed_stop",
	reads: []string{"project_pause_stops", "project_pauses"},
	needs: []string{"project_pause_stops.issue", "project_pause_stops.pause_id", "project_pause_stops.ended_at",
		"project_pause_stops.launch_owed", "project_pauses.id", "project_pauses.ended_at"},
	rows: `select s.issue from project_pause_stops s join project_pauses p on p.id = s.pause_id
		where p.ended_at is null and (s.ended_at is null or s.launch_owed)`,
}, {
	version: versionStopRuleMarksRemoved, order: 21, name: "claim.retired.stop_marked", refuses: true,
	reads:   []string{"claims"},
	needs:   []string{"claims.state", "claims.issue"},
	guarded: []string{"claims.retired_at_write_mark"},
	rows:    `select c.issue from claims c where c.state = 'retired' and c.retired_at_write_mark > 0`,
}, {
	version: versionStopRuleMarksRemoved, order: 22, name: "claim.retired.start_outlived", refuses: true,
	reads: []string{"outbox", "claims"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue", "claims.issue", "claims.role", "claims.token",
		"claims.project", "claims.state"},
	guarded: []string{"claims.retired_at_write_mark", "outbox.write_mark"},
	rows: `select o.issue from outbox o
		join claims c on c.issue = o.issue and c.role = o.payload->>'role'
			and coalesce(o.payload->>'claim', 'legion-' || c.project || '-' || lower(c.issue) || '-' || c.role) = c.token
		where o.kind = 'supervise' and o.payload->>'op' = 'start'
			and c.state = 'retired' and c.retired_at_write_mark > 0 and o.write_mark <= c.retired_at_write_mark`,
}, {
	version: versionClaimsOver, order: 23, name: "claim.retired.unmarked",
	reads:   []string{"claims"},
	needs:   []string{"claims.state", "claims.issue"},
	guarded: []string{"claims.retired_at_write_mark"},
	rows:    `select c.issue from claims c where c.state = 'retired' and c.retired_at_write_mark = 0`,
}, {
	version: versionClaimsOver, order: 24, name: "claim.launch_uncertain",
	reads: []string{"claims"},
	needs: []string{"claims.state", "claims.issue"},
	rows:  `select c.issue from claims c where c.state = 'launch_uncertain'`,
}, {
	version: versionClaimsEndKeptTask, order: 18, name: "claim.suspended.kept_phase_task", refuses: true,
	reads: []string{"claims", "pending_task_deliveries"},
	needs: []string{"claims.state", "claims.issue", "claims.token", "pending_task_deliveries.claim_token",
		"pending_task_deliveries.phase"},
	guarded: []string{"claims.suspended_by"},
	rows: `select c.issue from claims c join pending_task_deliveries d on d.claim_token = c.token
		where c.state = 'suspended' and d.phase <> ''
			and c.suspended_by in ('operator', 'controller', 'released', 'project_release')`,
}, {
	version: versionControllerNoticesDropped, order: 90, name: "notice.controller_provider_errors",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	rows: `select o.issue from outbox o
		where o.kind = 'controller_notice' and o.payload->>'kind' = 'provider-errors'`,
}, {
	version: versionUnownedReleaseRemoved, order: 43, name: "release.idle.committed",
	reads: []string{"issue_releases", "pod_releases"},
	guarded: []string{"issue_releases.issue", "issue_releases.kind", "issue_releases.committed", "issue_releases.id",
		"pod_releases.issue_release_id"},
	rows: `select m.issue from issue_releases m where m.kind <> 'unowned' and m.committed
		and not exists (select 1 from pod_releases p where p.issue_release_id = m.id)`,
}, {
	version: versionUnownedReleaseRemoved, order: 44, name: "release.idle.recorded",
	reads:   []string{"issue_releases", "pod_releases"},
	guarded: []string{"issue_releases.issue", "issue_releases.kind", "issue_releases.id", "pod_releases.issue_release_id"},
	rows: `select m.issue from issue_releases m where m.kind <> 'unowned'
		and exists (select 1 from pod_releases p where p.issue_release_id = m.id)`,
}, {
	version: versionUnownedReleaseRemoved, order: 45, name: "release.unowned",
	reads:   []string{"issue_releases"},
	guarded: []string{"issue_releases.issue", "issue_releases.kind"},
	rows:    `select m.issue from issue_releases m where m.kind = 'unowned'`,
}, {
	version: versionUnownedReleaseRemoved, order: 46, name: "release.queued.teardown",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.issue"},
	rows:  `select o.issue from outbox o where o.kind = 'issue_release'`,
}, {
	version: versionUnownedReleaseRemoved, order: 48, name: "release.queued.workspace_check",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	rows: `select o.issue from outbox o where o.kind = 'issue_bundle'
		and not coalesce((o.payload->>'close')::boolean, false)
		and coalesce(jsonb_array_length(o.payload->'closeRoles'), 0) = 0`,
}, {
	version: versionUnownedReleaseRemoved, order: 50, name: "release.history",
	reads:   []string{"pod_releases"},
	guarded: []string{"pod_releases.issue"},
	rows:    `select p.issue from pod_releases p`,
}, {
	version: versionUnownedReleaseRemoved, order: 51, name: "release.session_snapshot",
	reads:   []string{"issue_release_worker_sessions", "issue_releases"},
	guarded: []string{"issue_release_worker_sessions.issue_release_id", "issue_releases.id", "issue_releases.issue"},
	rows: `select m.issue from issue_release_worker_sessions w
		join issue_releases m on m.id = w.issue_release_id`,
}}

type upgradeClassRows struct {
	inWorkflow, outOfWorkflow int64
	issues, leftWorkflow      []string
}

func countUpgradeClass(ctx context.Context, q UpgradePrecheckReader, class upgradeClass) (upgradeClassRows, error) {
	var counted upgradeClassRows
	if err := q.QueryRow(ctx, fmt.Sprintf(upgradeClassCount, class.rows)).
		Scan(&counted.inWorkflow, &counted.issues, &counted.outOfWorkflow, &counted.leftWorkflow); err != nil {
		return upgradeClassRows{}, err
	}
	if counted.issues == nil {
		counted.issues = []string{}
	}
	if counted.leftWorkflow == nil {
		counted.leftWorkflow = []string{}
	}
	return counted, nil
}

func suspensionCheck(ctx context.Context, q UpgradePrecheckReader, applied map[int64]bool, columns relationColumns,
	versions []int64, report, converting bool) upgradeCheckOutcome {
	if !columns.holds("issues.key", "issues.status") {
		return uninitializedCheck(CheckSuspensionPreservation)
	}
	var findings []UpgradeFinding
	var notes []UpgradeNote
	code := ""
	pending := 0
	for _, version := range versions {
		if applied[version] {
			continue
		}
		pending++
		for _, class := range upgradeClasses {
			refuses := class.refuses && !converting
			switch {
			case class.version != version, !report && !refuses:
				continue
			case !columns.holds(class.needs...):
				if code == "" {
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
					Migration: version,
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
					Migration: version,
					Condition: class.name,
					Rows:      counted.inWorkflow,
					Issues:    counted.issues,
				})
			}
			notes = append(notes, UpgradeNote{
				Migration:     version,
				Condition:     class.name,
				Rows:          counted.outOfWorkflow,
				Issues:        counted.leftWorkflow,
				OutOfWorkflow: true,
			})
		}
	}
	outcome := upgradeCheckOutcome{notes: notes}
	switch {
	case len(findings) > 0:
		outcome.check = UpgradeCheck{Name: CheckSuspensionPreservation, Status: UpgradeRefused}
		outcome.findings = findings
	case code != "":
		outcome.check = UpgradeCheck{Name: CheckSuspensionPreservation, Status: UpgradeUnknown, code: code}
	case pending == 0:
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
