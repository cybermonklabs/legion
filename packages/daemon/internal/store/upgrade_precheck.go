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
// daemon's pool at its boot.
type UpgradePrecheckReader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// UpgradeRecheckTx is the migration transaction a recheck runs in. It also takes the table locks
// that fence a writer between the precheck's read and the migration.
type UpgradeRecheckTx interface {
	UpgradePrecheckReader
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

const (
	versionLegacyAgentWaits       int64 = 20261218200127
	versionObsoleteHolds          int64 = 20261223231252
	versionIdleReleaseRemoved     int64 = 20261225235258
	versionSuspensionRemoved      int64 = 20261225235259
	versionBackstopWakesRemoved   int64 = 20261225235300
	versionClaimSuspensionRemoved int64 = 20261225235301
)

const legacyWaitCondition = "legacy agent wait at a retro its line holds no place for"

const (
	censusHoldCondition   = "another project's daemon holds its hold key on this database"
	censusWriterCondition = "another project holds this database's writer gate"
)

//go:embed obsolete_holds_precheck.sql
var obsoleteHoldsPrecheck string

func suspensionVersions() []int64 {
	return []int64{versionIdleReleaseRemoved, versionSuspensionRemoved, versionBackstopWakesRemoved, versionClaimSuspensionRemoved}
}

// UpgradeGuardedVersions is every version a check guards, ascending.
func UpgradeGuardedVersions() []int64 {
	guarded := append([]int64{versionLegacyAgentWaits, versionObsoleteHolds}, suspensionVersions()...)
	slices.Sort(guarded)
	return guarded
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
		return suspensionVersions()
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
	cutover, err := readCutover(ctx, q, columns)
	if err != nil {
		return unreadablePrecheck(UpgradePrecheckErrorCode(err, PrecheckErrorQuery), versions)
	}
	versions = suspensionVersionReport(applied, cutover.capture)
	return precheckOf([]upgradeCheckOutcome{
		censusCheck(ctx, q, project, columns),
		legacyWaitsCheck(ctx, q, applied, columns),
		obsoleteHoldsCheck(ctx, q, applied),
		suspensionCheck(ctx, q, applied, columns, suspensionVersions(), cutover.converts(applied)),
	}, versions)
}

// RecheckUpgradeVersion runs inside the migration transaction that is about to apply version (a
// *pg.MigrationTx, READ COMMITTED). For a lossy suspension version it takes each relation its
// conditions read in share mode, in a fixed order, and then reruns the writer census and that
// version's conditions; for every other version it reads nothing and answers clean. The caller
// applies the migration only when the answer is clean.
func RecheckUpgradeVersion(ctx context.Context, tx UpgradeRecheckTx, project string, version int64) UpgradePrecheck {
	if !slices.Contains(suspensionVersions(), version) {
		return UpgradePrecheck{
			Status:             UpgradeClean,
			Checks:             []UpgradeCheck{},
			Findings:           []UpgradeFinding{},
			SuspensionVersions: []SuspensionVersion{},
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
	cutover, err := readCutover(ctx, tx, columns)
	if err != nil {
		return unreadablePrecheck(UpgradePrecheckErrorCode(err, PrecheckErrorQuery), versions)
	}
	versions = suspensionVersionReport(applied, cutover.capture)
	return precheckOf([]upgradeCheckOutcome{
		censusCheck(ctx, tx, project, columns),
		suspensionCheck(ctx, tx, applied, columns, []int64{version}, cutover.converts(applied)),
	}, versions)
}

var censusRelations = []string{"daemon_boot", "leader", "writer_retirements"}

func lockRecheckRelations(ctx context.Context, tx UpgradeRecheckTx, version int64, columns relationColumns) error {
	locked := slices.Clone(censusRelations)
	for _, condition := range suspensionConditions {
		if condition.version == version {
			locked = append(locked, condition.reads...)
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
	check    UpgradeCheck
	findings []UpgradeFinding
}

func precheckOf(outcomes []upgradeCheckOutcome, versions []SuspensionVersion) UpgradePrecheck {
	precheck := UpgradePrecheck{
		Status:             UpgradeClean,
		Checks:             make([]UpgradeCheck, 0, len(outcomes)),
		Findings:           []UpgradeFinding{},
		SuspensionVersions: versions,
	}
	decided := false
	for _, outcome := range outcomes {
		precheck.Checks = append(precheck.Checks, outcome.check)
		precheck.Findings = append(precheck.Findings, outcome.findings...)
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

const cutoverStanding = `select state, coalesce(capture, '{}'::jsonb) from upgrade_cutover where state <> 'reversed'`

type cutoverRow struct {
	state   string
	capture map[string]string
}

func readCutover(ctx context.Context, q UpgradePrecheckReader, columns relationColumns) (cutoverRow, error) {
	if !columns.holds("upgrade_cutover.state", "upgrade_cutover.capture") {
		return cutoverRow{}, nil
	}
	var read cutoverRow
	switch err := q.QueryRow(ctx, cutoverStanding).Scan(&read.state, &read.capture); {
	case errors.Is(err, pgx.ErrNoRows):
		return cutoverRow{}, nil
	case err != nil:
		return cutoverRow{}, fmt.Errorf("read the cutover row of this store: %w", err)
	}
	return read, nil
}

func (c cutoverRow) converts(applied map[int64]bool) bool {
	if c.state == cutoverNative || c.state == cutoverConverted {
		return false
	}
	all, err := migrations.All()
	if err != nil {
		return false
	}
	recorded := make(map[int]bool, len(applied))
	for version := range applied {
		recorded[int(version)] = true
	}
	pending, unknown := conversionRecognises(recorded, all)
	return len(unknown) == 0 && survivalPending(pending)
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
	"claims", "daemon_boot", "issue_releases", "issues", "leader", "outbox", "plan_tasks", "pod_holds",
	"pod_releases", "pod_replacements", "pod_resumes", "pod_wake_backstops", "project_pause_pod_holds", "run_retros",
	"upgrade_cutover", "writer_retirements",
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
	for _, candidate := range quiet {
		if !retired[candidate] {
			unknown = true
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
		return unknownCheck(CheckWriterCensus, PrecheckErrorWriterUnknown)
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
			coalesce((select x.retro_beside_merge from run_retros x
				where x.issue = r.issue and x.generation = r.generation), false) as beside
		from running r)
	select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
	from judged where not merges or beside`

func legacyWaitsCheck(ctx context.Context, q UpgradePrecheckReader, applied map[int64]bool, columns relationColumns) upgradeCheckOutcome {
	if applied[versionLegacyAgentWaits] {
		return appliedCheck(CheckLegacyAgentWaits)
	}
	if !columns.holds("plan_tasks.issue", "plan_tasks.generation", "plan_tasks.task", "plan_tasks.state",
		"plan_tasks.step_wait", "plan_tasks.running_kind", "plan_tasks.needs", "issues.key", "issues.generation",
		"run_retros.issue", "run_retros.generation", "run_retros.retro_beside_merge") {
		return uninitializedCheck(CheckLegacyAgentWaits)
	}
	effect := "true"
	if columns.column("plan_tasks", "agent_wait_effect") {
		effect = "p.agent_wait_effect = 0"
	}
	rows, issues, err := countCondition(ctx, q, fmt.Sprintf(legacyWaitsQuery, effect))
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

type suspensionCondition struct {
	version   int64
	condition string
	reads     []string
	needs     []string
	guarded   []string
	query     string
}

var suspensionConditions = []suspensionCondition{{
	version:   versionIdleReleaseRemoved,
	condition: "queued rows of an idle release in flight would be deleted",
	reads:     []string{"outbox", "issue_releases", "pod_releases"},
	needs: []string{"outbox.issue", "outbox.id", "outbox.kind", "outbox.payload", "issue_releases.issue",
		"issue_releases.first_row", "issue_releases.last_row", "issue_releases.kind", "issue_releases.committed",
		"issue_releases.id", "pod_releases.issue_release_id"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct o.issue order by o.issue), '{}'::text[])
		from outbox o join issue_releases m on o.issue = m.issue and o.id between m.first_row and m.last_row
		where (o.kind in ('issue_bundle', 'issue_release') or (o.kind = 'supervise' and o.payload->>'op' = 'release'))
			and m.kind <> 'unowned' and not m.committed
			and not exists (select 1 from pod_releases p where p.issue_release_id = m.id)`,
}, {
	version:   versionIdleReleaseRemoved,
	condition: "a queued start would lose the mark of the release resume it is",
	reads:     []string{"outbox"},
	needs:     []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
		from outbox where kind = 'supervise' and payload ? 'releaseResume'`,
}, {
	version:   versionIdleReleaseRemoved,
	condition: "a claim the idle release stopped would record the daemon as its source",
	reads:     []string{"claims"},
	needs:     []string{"claims.state", "claims.suspended_by", "claims.issue"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
		from claims where state = 'suspended' and suspended_by = 'released'`,
}, {
	version:   versionIdleReleaseRemoved,
	condition: "a queued release of a pod would be deleted",
	reads:     []string{"outbox"},
	needs:     []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
		from outbox where kind = 'supervise' and payload->>'op' = 'release'`,
}, {
	version:   versionIdleReleaseRemoved,
	condition: "a queued workspace check would lose the heads it was to read",
	reads:     []string{"outbox"},
	needs:     []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
		from outbox where kind = 'issue_bundle' and payload ? 'allHeads'`,
}, {
	version:   versionIdleReleaseRemoved,
	condition: "a queued release teardown would lose the scope and the confirmation of its read",
	reads:     []string{"outbox"},
	needs:     []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
		from outbox where kind = 'issue_release' and (payload ? 'readScope' or payload ? 'readConfirmed')`,
}, {
	version:   versionIdleReleaseRemoved,
	condition: "an idle release in flight would be deleted",
	reads:     []string{"issue_releases", "pod_releases"},
	needs: []string{"issue_releases.issue", "issue_releases.kind", "issue_releases.committed", "issue_releases.id",
		"pod_releases.issue_release_id"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct m.issue order by m.issue), '{}'::text[])
		from issue_releases m where m.kind <> 'unowned' and not m.committed
			and not exists (select 1 from pod_releases p where p.issue_release_id = m.id)`,
}, {
	version:   versionIdleReleaseRemoved,
	condition: "an issue release would lose the wake it paired and the claims it stopped",
	reads:     []string{"issue_releases"},
	needs:     []string{"issue_releases.issue"},
	guarded:   []string{"issue_releases.wake_row", "issue_releases.suspended"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
		from issue_releases where wake_row <> 0 or suspended <> '{}'::text[]`,
}, {
	version:   versionIdleReleaseRemoved,
	condition: "a pod replacement would lose the pause hold it names",
	reads:     []string{"pod_replacements"},
	needs:     []string{"pod_replacements.issue"},
	guarded:   []string{"pod_replacements.pause_hold_id"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
		from pod_replacements where pause_hold_id is not null`,
}, {
	version:   versionIdleReleaseRemoved,
	condition: "an open wake of a released pod would be dropped with pod_resumes",
	reads:     []string{"pod_resumes"},
	guarded:   []string{"pod_resumes.first_turn_at", "pod_resumes.closed_at", "pod_resumes.issue"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
		from pod_resumes where first_turn_at is null and closed_at is null`,
}, {
	version:   versionIdleReleaseRemoved,
	condition: "an armed backstop that has not fired would be dropped with pod_wake_backstops",
	reads:     []string{"pod_wake_backstops"},
	guarded:   []string{"pod_wake_backstops.fired", "pod_wake_backstops.issue"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
		from pod_wake_backstops where not fired`,
}, {
	version:   versionIdleReleaseRemoved,
	condition: "an open pod hold of a project pause would be dropped with project_pause_pod_holds",
	reads:     []string{"project_pause_pod_holds"},
	guarded:   []string{"project_pause_pod_holds.ended_at", "project_pause_pod_holds.issue"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
		from project_pause_pod_holds where ended_at is null`,
}, {
	version:   versionSuspensionRemoved,
	condition: "a claim stopped by the operator, the controller or a release would record the daemon as its source",
	reads:     []string{"claims"},
	needs:     []string{"claims.state", "claims.suspended_by", "claims.issue"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
		from claims where state = 'suspended' and suspended_by in ('operator', 'controller', 'released')`,
}, {
	version:   versionSuspensionRemoved,
	condition: "a pod hold of an operator suspension would be deleted",
	reads:     []string{"pod_holds"},
	needs:     []string{"pod_holds.reason", "pod_holds.issue"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
		from pod_holds where reason = 'unowned_operator_suspended'`,
}, {
	version:   versionSuspensionRemoved,
	condition: "a claim would lose when it stopped",
	reads:     []string{"claims"},
	needs:     []string{"claims.state", "claims.issue"},
	guarded:   []string{"claims.stopped_at"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
		from claims where state = 'suspended' and stopped_at is not null`,
}, {
	version:   versionBackstopWakesRemoved,
	condition: "a queued start of a backstop's wake would be deleted",
	reads:     []string{"outbox"},
	needs:     []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
		from outbox where kind = 'supervise' and payload->>'wakeKind' = 'backstop'`,
}, {
	version:   versionClaimSuspensionRemoved,
	condition: "a suspended claim would be queued and lose its process",
	reads:     []string{"claims"},
	needs:     []string{"claims.state", "claims.issue"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
		from claims where state = 'suspended'`,
}, {
	version:   versionClaimSuspensionRemoved,
	condition: "a queued start would lose the mark of the exit wake it is",
	reads:     []string{"outbox"},
	needs:     []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
		from outbox where kind = 'supervise' and payload ? 'exitWake'`,
}, {
	version:   versionClaimSuspensionRemoved,
	condition: "a claim would lose who suspended it",
	reads:     []string{"claims"},
	needs:     []string{"claims.state", "claims.issue"},
	guarded:   []string{"claims.suspended_by"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
		from claims where state = 'suspended' and suspended_by <> ''`,
}, {
	version:   versionClaimSuspensionRemoved,
	condition: "a claim would lose whether a step's preparation suspended it",
	reads:     []string{"claims"},
	needs:     []string{"claims.state", "claims.issue"},
	guarded:   []string{"claims.step_suspended"},
	query: `select count(*)::bigint, coalesce(array_agg(distinct issue order by issue), '{}'::text[])
		from claims where state = 'suspended' and step_suspended`,
}}

func suspensionCheck(ctx context.Context, q UpgradePrecheckReader, applied map[int64]bool, columns relationColumns,
	versions []int64, converting bool) upgradeCheckOutcome {
	var findings []UpgradeFinding
	code := ""
	recorded := false
	for _, version := range versions {
		if applied[version] {
			recorded = true
			continue
		}
		if converting {
			continue
		}
		for _, condition := range suspensionConditions {
			if condition.version != version {
				continue
			}
			if !columns.holds(condition.needs...) {
				if code == "" {
					code = PrecheckErrorSchema
				}
				continue
			}
			if !columns.holds(condition.guarded...) {
				continue
			}
			rows, issues, err := countCondition(ctx, q, condition.query)
			switch {
			case err != nil:
				if code == "" {
					code = UpgradePrecheckErrorCode(err, PrecheckErrorQuery)
				}
			case rows > 0:
				findings = append(findings, UpgradeFinding{
					Migration: version,
					Condition: condition.condition,
					Rows:      rows,
					Issues:    issues,
				})
			}
		}
	}
	switch {
	case len(findings) > 0:
		return refusedCheck(CheckSuspensionPreservation, findings)
	case code != "":
		return unknownCheck(CheckSuspensionPreservation, code)
	case recorded:
		return appliedCheck(CheckSuspensionPreservation)
	}
	return cleanCheck(CheckSuspensionPreservation)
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
