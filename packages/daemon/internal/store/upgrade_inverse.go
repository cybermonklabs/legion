package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The targets `legion store downgrade --to` names: the compatibility image, which serves the
// converted store as it is, and 6ca8f1c4, the release a conversion converts from.
const (
	DowngradeToCompat = "compat"
	DowngradeToOld    = "6ca8f1c4"
)

// Downgraded is the status of a store `legion store downgrade --to 6ca8f1c4` took back to the
// release a conversion converted it from. UpgradeClean, the status of a store the compatibility
// image serves as it is, UpgradeRefused and UpgradeUnknown are the other statuses it prints.
const Downgraded = "downgraded"

// StoreDowngrade is what `legion store downgrade` prints: the versions whose schema the inverse
// took back, newest first, and the versions it left recorded; for the compatibility image, the
// recorded versions it does not embed; and each condition that refused, or the code of a store
// that could not be read. Its field order is the printed key order.
type StoreDowngrade struct {
	Status   string           `json:"status"`
	Project  string           `json:"project"`
	Target   string           `json:"target"`
	Reversed []int64          `json:"reversed"`
	Standing []int64          `json:"standing"`
	Lacking  []int64          `json:"lacking"`
	Findings []UpgradeFinding `json:"findings"`
	Error    *string          `json:"error"`
}

// StoreDowngradeFailure is the downgrade of a store that could not be reached or read: unknown
// with code, nothing reversed and no finding.
func StoreDowngradeFailure(project, target, code string) StoreDowngrade {
	result := newStoreDowngrade(project, target)
	result.Status, result.Error = UpgradeUnknown, &code
	return result
}

func newStoreDowngrade(project, target string) StoreDowngrade {
	return StoreDowngrade{Project: project, Target: target, Reversed: []int64{}, Standing: []int64{}, Lacking: []int64{},
		Findings: []UpgradeFinding{}}
}

const (
	compatLacksCondition     = "the compatibility image does not embed this version"
	compatNoCutoverCondition = "no converted or native cutover row stands, so the compatibility image refuses the store at its boot"
	compatContractCondition  = "the standing cutover row names an admission contract the compatibility image does not set, so it takes no epoch"
)

// CheckDowngradeToCompat reads, in the one REPEATABLE READ READ ONLY transaction q is, whether the
// compatibility image serves this store as it is: every version the store records is one that
// image embeds, a converted or native cutover row stands with the admission contract that image
// sets, and no fenced start of project is owed. The compatibility image embeds the versions of
// 6ca8f1c4 and the 45 versions an upgrade from 6ca8f1c4 applies, the repair migration the newest
// of them; a version a later build adds beyond those refuses here until a compatibility image that
// embeds it is pinned. It writes nothing.
func CheckDowngradeToCompat(ctx context.Context, q UpgradePrecheckReader, project string) StoreDowngrade {
	result := newStoreDowngrade(project, DowngradeToCompat)
	applied, recorded, err := appliedVersions(ctx, q)
	switch {
	case err != nil:
		return StoreDowngradeFailure(project, DowngradeToCompat, UpgradePrecheckErrorCode(err, PrecheckErrorQuery))
	case !recorded:
		return StoreDowngradeFailure(project, DowngradeToCompat, PrecheckErrorSchema)
	}
	compat := make(map[int64]bool, len(sOldVersions)+len(compatImageVersions))
	for _, version := range slices.Concat(sOldVersions, compatImageVersions) {
		compat[int64(version)] = true
	}
	for _, version := range sortedVersions(applied) {
		if compat[version] {
			continue
		}
		result.Lacking = append(result.Lacking, version)
		result.Findings = append(result.Findings, UpgradeFinding{Migration: version, Condition: compatLacksCondition, Rows: 1, Issues: []string{}})
	}
	cutover, err := readCutover(ctx, q)
	if err != nil {
		return StoreDowngradeFailure(project, DowngradeToCompat, UpgradePrecheckErrorCode(err, PrecheckErrorQuery))
	}
	switch {
	case cutover.state != cutoverConverted && cutover.state != cutoverNative:
		result.Findings = append(result.Findings, UpgradeFinding{Migration: migrations.UpgradeRepair, Condition: compatNoCutoverCondition, Rows: 0, Issues: []string{}})
	case cutover.contract != pg.LeaderAdmissionContract:
		result.Findings = append(result.Findings, UpgradeFinding{Migration: migrations.UpgradeRepair, Condition: compatContractCondition, Rows: 1, Issues: []string{}})
	}
	fenced, err := conditionFinding(ctx, q, fencedStartOfProjectCondition(), project)
	if err != nil {
		return StoreDowngradeFailure(project, DowngradeToCompat, UpgradePrecheckErrorCode(err, PrecheckErrorQuery))
	}
	if fenced != nil {
		result.Findings = append(result.Findings, *fenced)
	}
	result.Status = UpgradeClean
	if len(result.Findings) > 0 {
		result.Status = UpgradeRefused
	}
	return result
}

var compatImageVersions = []int{
	20261223231252, 20261224023049, 20261224031636, 20261224031757, 20261224031758, 20261224034600,
	20261224053600, 20261224055525, 20261224064840, 20261224080503, 20261224110445, 20261224115612,
	20261224115613, 20261224115614, 20261224171038, 20261224173145, 20261224173806, 20261224210017,
	20261225032803, 20261225041905, 20261225051501, 20261225052556, 20261225065108, 20261225095322,
	20261225111443, 20261225162633, 20261225183748, 20261225205550, 20261225210611, 20261225235258,
	20261225235259, 20261225235300, 20261225235301, 20261225235302, 20261225235303, 20261225235304,
	20261225235305, 20261225235306, 20261225235355, 20261225235356, 20261226022227, 20261226061849,
	20261226075643, 20261226171259, 20261227053450,
}

func sortedVersions(applied map[int64]bool) []int64 {
	versions := make([]int64, 0, len(applied))
	for version := range applied {
		versions = append(versions, version)
	}
	slices.Sort(versions)
	return versions
}

var inverseStanding = map[int]string{
	20261224023049: "6ca8f1c4 reads and writes no messages table",
	20261224031757: "no task workflow import left this store, so nothing of it waits to be projected back, and 6ca8f1c4 names each column of pending_task_deliveries it reads and writes",
	20261224034600: "6ca8f1c4 reads and writes no worker_event_ids table",
	20261224171038: "6ca8f1c4 writes only 40-digit heads, which the widened checks admit",
	20261225032803: "6ca8f1c4 reads and writes no task custody table, and every one of them is empty",
	20261225065108: "it changes only the empty task custody tables",
	20261225111443: "it adds a column only to the empty task_take_requests",
	20261225162633: "it adds columns only to the empty task_agent_launches, and no task_launch_execution row is queued",
	20261225205550: "it changes only the empty task_take_requests",
	20261225210611: "6ca8f1c4 reads and writes no task_outside_grants table, and it is empty",
}

type inverseStep struct {
	version int64
	wayBack string
}

type inversePlan struct {
	conversion string
	steps      []inverseStep
	standing   []int64
}

const inverseVersionsNewestFirst = `select version::bigint from schema_version order by applied_at desc, version desc`

const (
	inverseUnembeddedCondition = "the store records a version this build does not embed, so its way back is unknown"
	inverseNoWayBackCondition  = "the version carries no way back and the inverse has no step of its own for it"
)

func planInverse(ctx context.Context, q UpgradePrecheckReader, standing map[int]string) (inversePlan, []UpgradeFinding, error) {
	all, err := migrations.All()
	if err != nil {
		return inversePlan{}, nil, err
	}
	embedded := make(map[int]bool, len(all))
	for _, migration := range all {
		embedded[migration.Version] = true
	}
	old := make(map[int]bool, len(sOldVersions))
	for _, version := range sOldVersions {
		old[version] = true
	}
	rows, err := q.Query(ctx, inverseVersionsNewestFirst)
	if err != nil {
		return inversePlan{}, nil, fmt.Errorf("read the versions the store records: %w", err)
	}
	recorded, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return inversePlan{}, nil, fmt.Errorf("read the versions the store records: %w", err)
	}
	var plan inversePlan
	var unknown []UpgradeFinding
	for _, version := range recorded {
		switch {
		case old[int(version)]:
		case !embedded[int(version)]:
			unknown = append(unknown, UpgradeFinding{Migration: version, Condition: inverseUnembeddedCondition, Rows: 1, Issues: []string{}})
		case version == migrations.UpgradeRepair:
			plan.steps = append(plan.steps, inverseStep{version: version})
		case standing[int(version)] != "":
			plan.standing = append(plan.standing, version)
		default:
			block, err := migrations.WayBack(int(version))
			if err != nil {
				unknown = append(unknown, UpgradeFinding{Migration: version, Condition: inverseNoWayBackCondition, Rows: 1, Issues: []string{}})
				continue
			}
			plan.steps = append(plan.steps, inverseStep{version: version, wayBack: inTransaction(block) + "\n" + inverseSupplements[version]})
		}
	}
	return plan, unknown, nil
}

var inverseSupplements = map[int64]string{
	20261225052556: `create or replace trigger status_write_ids_tree_fence after insert or update or delete on status_write_ids
	for each row execute function legion_tree_fence('issue', 'issue');
create or replace trigger status_write_ids_truncate_fence before truncate on status_write_ids
	for each statement execute function legion_tree_fence();`,
}

func inTransaction(block string) string {
	var kept []string
	for line := range strings.SplitSeq(block, "\n") {
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "begin;", "commit;":
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

const (
	inverseNoConversionCondition         = "no converted cutover row stands, so no capture of a 6ca8f1c4 store is left to restore"
	inverseUncapturedCondition           = "a lossy version was applied with no capture this inverse can restore from"
	inverseClaimHoldCondition            = "a standing claim hold the downgrade cannot put back: its claim is no longer queued with the identity the hold captured, so 6ca8f1c4 would run the start the hold holds"
	inverseClaimHoldUnrestoredCondition  = "a standing claim hold the downgrade chose to put back is not back on its claim: a way back left the claim neither queued nor retired, so 6ca8f1c4 could run the start the hold holds"
	inversePersonHoldUnrestoredCondition = "a standing person hold the downgrade chose to put back is not back on its task or its issue: a way back moved the task or the issue the hold captured, so 6ca8f1c4 could run the work the hold holds"
	inversePersonHoldCondition           = "a standing person hold the downgrade cannot put back: its task is no longer the one the hold captured, in its plan version and state, or its issue's phase was not captured, so 6ca8f1c4 would run the work the hold holds"
	inverseUnreadWriterCondition         = "the census cannot tell that the writer of each project named is gone: the store records the project and no retirement at its current epoch, so retire its writer with legion store retire-writer once its daemon has stopped"
	inverseUnnamedWriterCondition        = "a session holds this database's writer gate under a key no project the store records owns, so the census cannot tell which daemon writes: stop that daemon, or the session holding the gate, before the downgrade"
	inverseUnnamedHoldCondition          = "a session that names no daemon holds the hold key of each project named, so the census cannot tell whether that project's daemon runs: stop that session before the downgrade"
	inverseOldContract                   = 411
)

type inverseCondition struct {
	migration int64
	condition string
	relations []string
	sql       string
}

const fencedStartClass = "fenced start"

func fencedStartCondition() inverseCondition {
	return inverseCondition{
		condition: "a " + fencedStartClass + " is still owed in this database: a queued supervise start whose payload holds roundFence, which the target release's outbox decoder refuses as an unknown field",
		relations: []string{"outbox"},
		sql: `select count(*), coalesce(array_agg(distinct issue order by issue), '{}') from outbox
			where kind = 'supervise' and payload->>'op' = 'start' and payload ? 'roundFence'`,
	}
}

func fencedStartOfProjectCondition() inverseCondition {
	condition := fencedStartCondition()
	condition.condition = "a " + fencedStartClass + " of the project is still owed: a queued supervise start whose payload holds roundFence, which the target release's outbox decoder refuses as an unknown field"
	condition.sql += ` and project = $1`
	return condition
}

func conditionFinding(ctx context.Context, q UpgradePrecheckReader, condition inverseCondition, args ...any) (*UpgradeFinding, error) {
	present, err := relationsPresent(ctx, q, condition.relations)
	if err != nil || !present {
		return nil, err
	}
	rows, issues, err := countCondition(ctx, q, condition.sql, args...)
	if err != nil {
		return nil, fmt.Errorf("read whether %s: %w", condition.condition, err)
	}
	if rows == 0 {
		return nil, nil
	}
	return &UpgradeFinding{Migration: condition.migration, Condition: condition.condition, Rows: rows, Issues: issues}, nil
}

func inverseConditions() []inverseCondition {
	return []inverseCondition{
		{
			migration: 20261225235302,
			condition: "an open pause holds the controller, which 6ca8f1c4 runs under every pause",
			relations: []string{"project_pauses"},
			sql:       `select count(*), '{}'::text[] from project_pauses where ended_at is null and holds_controller`,
		},
		{
			migration: 20261226022227,
			condition: "owed work needs a plugin contract above " + strconv.Itoa(inverseOldContract) + ", the newest 6ca8f1c4 knows",
			relations: []string{"outbox", "pending_task_deliveries", "claims"},
			sql: `with floored as (
					select o.issue from outbox o where o.kind = 'supervise'
						and jsonb_typeof(o.payload->'minPluginContract') = 'number'
						and (o.payload->>'minPluginContract')::numeric > ` + strconv.Itoa(inverseOldContract) + `
					union all
					select c.issue from pending_task_deliveries d join claims c on c.token = d.claim_token
					where jsonb_typeof(d.plugin_contract_floor->'minimum') = 'number'
						and (d.plugin_contract_floor->>'minimum')::numeric > ` + strconv.Itoa(inverseOldContract) + `
					union all
					select c.issue from claims c where jsonb_typeof(c.start_obligation->'minPluginContract') = 'number'
						and (c.start_obligation->>'minPluginContract')::numeric > ` + strconv.Itoa(inverseOldContract) + `)
				select count(*), coalesce(array_agg(distinct issue order by issue) filter (where issue <> ''), '{}') from floored`,
		},
		{
			migration: migrations.UpgradeRepair,
			condition: "a standing claim hold names a start it owes, and 6ca8f1c4 keeps no hold that holds that start back",
			relations: []string{"claim_holds"},
			sql: `select count(*), coalesce(array_agg(distinct issue order by issue) filter (where issue <> ''), '{}')
				from claim_holds where consumed_at is null and owed_start_row is not null`,
		},
		{
			migration: 20261224115613,
			condition: "an issue in verifying stands over a task that is no longer its plan's sink, and 6ca8f1c4 reads verifying over the sink alone",
			relations: []string{"issues", "plan_tasks"},
			sql: `select count(*), coalesce(array_agg(i.key order by i.key), '{}') from issues i
				where (i.issue_state = 'verifying' or i.phase = 'verifying')
					and exists (select 1 from plan_tasks v where v.issue = i.key and v.generation = i.generation and v.verifying_over
						and exists (select 1 from plan_tasks n where n.issue = v.issue and n.generation = v.generation
							and v.task = any(n.needs)))`,
		},
		{
			migration: 20261224115614,
			condition: "a carried change has not opened its gate and holds a task waiting on a need that passed, which 6ca8f1c4 starts nothing for",
			relations: []string{"issues", "issue_plans", "plan_tasks", "run_retros"},
			sql: `select count(*), coalesce(array_agg(i.key order by i.key), '{}') from issues i
				where exists (select 1 from issue_plans p where p.issue = i.key and p.generation = i.generation
						and p.carried_task_attestations is not null)
					and not exists (select 1 from run_retros r where r.issue = i.key and r.generation = i.generation)
					and exists (select 1 from plan_tasks t join plan_tasks n on n.issue = t.issue and n.generation = t.generation
							and n.task = any(t.needs)
						where t.issue = i.key and t.generation = i.generation and t.state = 'waiting' and n.state = 'passed')`,
		},
		{
			migration: 20261224031757,
			condition: "the task engine wrote task work 6ca8f1c4 cannot read: an import sent to Dispatch, a report, a task launch or custody, or a queued task_launch_execution row",
			relations: []string{"task_workflow_imports", "task_workflow_import_reports", "task_workflow_continuations",
				"pending_task_deliveries", "claims", "task_issue_custody", "task_take_requests", "task_agent_launches",
				"task_outside_grants", "outbox"},
			sql: `with written as (
					select issue from task_workflow_imports where payload is not null or receipt is not null or imported_at is not null
					union all select issue from task_workflow_import_reports
					union all select issue from task_workflow_continuations
					union all select c.issue from pending_task_deliveries d join claims c on c.token = d.claim_token
						where d.task_launch is not null
					union all select issue from task_issue_custody
					union all select issue from task_take_requests
					union all select issue from task_agent_launches
					union all select issue from task_outside_grants
					union all select issue from outbox where kind = 'task_launch_execution')
				select count(*), coalesce(array_agg(distinct issue order by issue), '{}') from written`,
		},
		{
			migration: migrations.UpgradeRepair,
			condition: "an effect that may have been sent is not reconciled",
			relations: []string{"effect_reconciliations"},
			sql: `select count(*), coalesce(array_agg(distinct issue order by issue) filter (where issue <> ''), '{}')
				from effect_reconciliations where state = 'pending'`,
		},
		{
			migration: 20261226171259,
			condition: "admission slot reservations are still pending, which the way back of 20261226171259 refuses",
			relations: []string{"admission_slot_reservations"},
			sql:       `select count(*), coalesce(array_agg(distinct issue order by issue), '{}') from admission_slot_reservations`,
		},
	}
}

func inverseHoldConditions() []inverseCondition {
	obsoleteHolds := strconv.FormatInt(versionObsoleteHolds, 10)
	return []inverseCondition{
		{
			migration: migrations.UpgradeRepair,
			condition: inverseClaimHoldCondition,
			relations: []string{"claim_holds", "claims", "issues", "pending_task_deliveries", "upgrade_captured_rows"},
			sql: `with cap as (` + firstCapturedClaim + `)
				select count(*), coalesce(array_agg(distinct h.issue order by h.issue) filter (where h.issue <> ''), '{}')
				from claim_holds h where h.consumed_at is null
					and not exists (select 1 from claims c, cap where ` + heldClaimRestores + `)`,
		},
		{
			migration: versionObsoleteHolds,
			condition: inversePersonHoldCondition,
			relations: []string{"person_holds", "issues", "plan_tasks", "upgrade_captured_rows"},
			sql: `select count(*), coalesce(array_agg(distinct h.issue order by h.issue), '{}')
				from person_holds h join issues i on i.key = h.issue and i.generation = h.generation
				where h.consumed_at is null and not (h.conversion_id = $1::uuid and case when h.task = ''
					then exists (select 1 from upgrade_captured_rows cap where cap.conversion_id = h.conversion_id
						and cap.version = ` + obsoleteHolds + ` and cap.relation = 'issues' and cap.row_key = h.issue
						and (cap.row_image->>'generation')::bigint = h.generation)
					else exists (select 1 from upgrade_captured_rows cap, plan_tasks t where cap.conversion_id = h.conversion_id
						and cap.version = ` + obsoleteHolds + ` and cap.relation = 'plan_tasks'
						and cap.row_key = jsonb_build_array(h.issue, h.generation, h.task)::text and ` + heldTaskRestores + `) end)`,
		},
	}
}

const inverseOwnLocks = `select
		exists (select 1 from pg_catalog.pg_locks l where l.locktype = 'advisory' and l.granted and l.pid <> pg_backend_pid()
			and l.database = (select oid from pg_catalog.pg_database where datname = current_database()) and l.objsubid = 1
			and ((l.classid::bigint << 32) | l.objid::bigint) = hashtextextended('legion.daemon:' || $1::text, 0)),
		exists (select 1 from pg_catalog.pg_locks l where l.locktype = 'advisory' and l.granted and l.pid <> pg_backend_pid()
			and l.database = (select oid from pg_catalog.pg_database where datname = current_database()) and l.objsubid = 2
			and l.classid = $2::oid and l.objid = (hashtext($1::text)::bigint & 4294967295)::oid)`

type inverseCheck struct {
	plan    inversePlan
	refused []UpgradeFinding
	unknown []UpgradeFinding
	code    string
}

func (c inverseCheck) settled() bool {
	return len(c.refused) == 0 && len(c.unknown) == 0 && c.code == ""
}

func (c inverseCheck) result(project string) StoreDowngrade {
	result := newStoreDowngrade(project, DowngradeToOld)
	result.Findings = append(append(result.Findings, c.refused...), c.unknown...)
	switch {
	case len(c.refused) > 0:
		result.Status = UpgradeRefused
	default:
		code := cmp.Or(c.code, PrecheckErrorSchema)
		result.Status, result.Error = UpgradeUnknown, &code
	}
	return result
}

func checkInverse(ctx context.Context, q UpgradePrecheckReader, project string) (inverseCheck, error) {
	var check inverseCheck
	var err error
	if check.plan, check.unknown, err = planInverse(ctx, q, inverseStanding); err != nil {
		return check, err
	}
	cutover, err := readCutover(ctx, q)
	if err != nil {
		return check, err
	}
	check.plan.conversion = cutover.id
	if cutover.state != cutoverConverted {
		check.refused = append(check.refused, UpgradeFinding{Migration: migrations.UpgradeRepair, Condition: inverseNoConversionCondition, Issues: []string{}})
		return check, nil
	}
	var lossy []int64
	if err := q.QueryRow(ctx, `select coalesce(array_agg(version::bigint order by version), '{}') from schema_version
		where version = any($1::bigint[])`, migrations.LossyVersions).Scan(&lossy); err != nil {
		return check, fmt.Errorf("read the lossy versions the store records: %w", err)
	}
	for _, version := range lossy {
		if cutover.capture[strconv.FormatInt(version, 10)] != HistoryCaptured {
			check.refused = append(check.refused, UpgradeFinding{Migration: version, Condition: inverseUncapturedCondition, Rows: 1, Issues: []string{}})
		}
	}
	for _, condition := range inverseHoldConditions() {
		found, err := conditionFinding(ctx, q, condition, cutover.id)
		if err != nil {
			return check, err
		}
		if found != nil {
			check.refused = append(check.refused, *found)
		}
	}
	var hold, writer bool
	if err := q.QueryRow(ctx, inverseOwnLocks, project, pg.NamespaceLeader).Scan(&hold, &writer); err != nil {
		return check, fmt.Errorf("read whether the project's daemon runs: %w", err)
	}
	for _, own := range []struct {
		held      bool
		condition string
	}{{hold, retireHoldCondition}, {writer, retireWriterCondition}} {
		if own.held {
			check.refused = append(check.refused, UpgradeFinding{Condition: own.condition, Rows: 1, Issues: []string{}, Projects: []string{project}})
		}
	}
	columns, err := readColumns(ctx, q, precheckRelations)
	if err != nil {
		return check, err
	}
	census := censusCheck(ctx, q, project, columns)
	switch census.check.Status {
	case UpgradeRefused:
		check.refused = append(check.refused, census.findings...)
	case UpgradeUnknown, CheckUninitialized:
		check.code = census.check.Code()
		if len(census.unreadProjects) > 0 {
			check.unknown = append(check.unknown, UpgradeFinding{Condition: inverseUnreadWriterCondition,
				Rows: int64(len(census.unreadProjects)), Issues: []string{}, Projects: census.unreadProjects})
		}
		if census.unnamedWriters > 0 {
			check.unknown = append(check.unknown, UpgradeFinding{Condition: inverseUnnamedWriterCondition,
				Rows: census.unnamedWriters, Issues: []string{}})
		}
		if len(census.unnamedHolds) > 0 {
			check.unknown = append(check.unknown, UpgradeFinding{Condition: inverseUnnamedHoldCondition,
				Rows: int64(len(census.unnamedHolds)), Issues: []string{}, Projects: census.unnamedHolds})
		}
	}
	for _, condition := range append(inverseConditions(), fencedStartCondition()) {
		found, err := conditionFinding(ctx, q, condition)
		if err != nil {
			return check, err
		}
		if found != nil {
			check.refused = append(check.refused, *found)
		}
	}
	return check, nil
}

func relationsPresent(ctx context.Context, q UpgradePrecheckReader, relations []string) (bool, error) {
	var missing int
	if err := q.QueryRow(ctx, `select count(*) from unnest($1::text[]) r where to_regclass(r) is null`, relations).Scan(&missing); err != nil {
		return false, fmt.Errorf("look for the relations a downgrade condition reads: %w", err)
	}
	return missing == 0, nil
}

type inverseRefusedError struct{ check inverseCheck }

func (e *inverseRefusedError) Error() string {
	conditions := make([]string, 0, len(e.check.refused)+len(e.check.unknown))
	for _, finding := range slices.Concat(e.check.refused, e.check.unknown) {
		conditions = append(conditions, finding.Condition)
	}
	return "store: the downgrade refuses under its locks: " + strings.Join(conditions, "; ")
}

// DowngradeTo6ca8f1c4 takes the store pool serves back to the schema and the stored facts the
// 6ca8f1c4 daemon reads, with no daemon of project running. A REPEATABLE READ READ ONLY
// transaction first refuses, writing nothing, where the conversion's capture is gone, where a
// standing hold could not be put back, or where the store holds a fact 6ca8f1c4 cannot keep; it
// answers unknown, writing nothing, where a version has no way back or this build does not embed
// it, and where the writer census cannot tell that another project's writer is gone, naming that
// project or the lock it cannot name. One transaction then takes the conversion's locks, checks
// again, chooses the standing holds and the captured suspensions it puts back, runs each recorded
// version's way back newest first, restores each captured fact still owed, fences every epoch
// under the admission contract, retires the repair and commits; it commits all of that or none of
// it. Each chosen claim comes back suspended by its hold's class, or by its captured source where
// no hold stands for it and it has not started since the conversion, with its captured stop,
// whether the ways back left it queued or retired it because its issue left the workflow. A way
// back whose guard raises refuses the downgrade, naming the version and the guard's message, and
// leaves the store as it was; so does a chosen hold the restores did not put back, naming the
// hold's issue. The retired repair keeps each consumed claim and person hold, with the consumption
// that took it.
func DowngradeTo6ca8f1c4(ctx context.Context, pool *pg.Pool, project string) StoreDowngrade {
	ctx = pg.InClass(ctx, pg.ClassBoot)
	for {
		var check inverseCheck
		if err := pg.TransactRaw(ctx, wrapPool(pool), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
			func(ctx context.Context, tx pgx.Tx) error {
				var err error
				check, err = checkInverse(ctx, tx, project)
				return err
			}); err != nil {
			return StoreDowngradeFailure(project, DowngradeToOld, UpgradePrecheckErrorCode(err, PrecheckErrorQuery))
		}
		if !check.settled() {
			return check.result(project)
		}
		var done inverseCheck
		err := pool.MigrateInOneTransaction(ctx, func(ctx context.Context, tx *pg.MigrationTx) error {
			var err error
			done, err = reverseOnce(ctx, tx, project)
			return err
		})
		var unknown *pg.CommitUnknownError
		var refused *inverseRefusedError
		var census *UpgradeRefusedError
		switch {
		case err == nil:
			return reversedResult(project, done.plan)
		case errors.As(err, &refused):
			return refused.check.result(project)
		case errors.As(err, &census):
			result := newStoreDowngrade(project, DowngradeToOld)
			result.Status, result.Findings = UpgradeRefused, census.Result.Findings
			return result
		case !errors.As(err, &unknown):
			return StoreDowngradeFailure(project, DowngradeToOld, UpgradePrecheckErrorCode(err, PrecheckErrorQuery))
		}
		reversed, readErr := inverseLanded(ctx, pool, done.plan.conversion)
		if readErr != nil {
			return StoreDowngradeFailure(project, DowngradeToOld, UpgradePrecheckErrorCode(readErr, PrecheckErrorQuery))
		}
		if reversed {
			return reversedResult(project, done.plan)
		}
	}
}

func reversedResult(project string, plan inversePlan) StoreDowngrade {
	result := newStoreDowngrade(project, DowngradeToOld)
	result.Status = Downgraded
	for _, step := range plan.steps {
		if step.version != migrations.UpgradeRepair {
			result.Reversed = append(result.Reversed, step.version)
		}
	}
	result.Reversed = append(result.Reversed, migrations.UpgradeRepair)
	result.Standing = append(result.Standing, plan.standing...)
	return result
}

func inverseLanded(ctx context.Context, pool *pg.Pool, conversion string) (bool, error) {
	var reversed bool
	err := pg.TransactRaw(ctx, wrapPool(pool), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := pg.TakeLock(ctx, tx, pg.KeyMigrate); err != nil {
			return err
		}
		cutover, err := readCutover(ctx, tx)
		reversed = cutover.id != conversion
		return err
	})
	return reversed, err
}

const raiseException = "P0001"

func reverseOnce(ctx context.Context, tx *pg.MigrationTx, project string) (inverseCheck, error) {
	run := &upgradeConversion{project: project}
	run.reach(ctx, "inverse:attempt")
	if err := lockForConversion(ctx, tx, project); err != nil {
		return inverseCheck{}, err
	}
	var free bool
	if err := tx.QueryRow(ctx, tryRetireHold, project).Scan(&free); err != nil {
		return inverseCheck{}, fmt.Errorf("take the hold key of %s: %w", project, err)
	}
	check, err := checkInverse(ctx, tx, project)
	if err != nil {
		return check, err
	}
	if !free {
		check.refused = append(check.refused, UpgradeFinding{Condition: retireHoldCondition, Rows: 1, Issues: []string{}, Projects: []string{project}})
	}
	if !check.settled() {
		return check, &inverseRefusedError{check: check}
	}
	run.id = check.plan.conversion
	run.reach(ctx, "inverse:locked")
	for _, step := range []struct {
		name string
		run  func(ctx context.Context, tx *pg.MigrationTx, conversion string) error
	}{
		{"reconcile the claims the way back of 20261225235304 retires", reconcileRetiredClaims},
		{"filter spent work from the preparation archives", filterSpentArchives},
		{"choose the holds and the suspensions the downgrade puts back", chooseRestores},
	} {
		if err := step.run(ctx, tx, run.id); err != nil {
			return check, fmt.Errorf("%s: %w", step.name, err)
		}
	}
	for _, step := range check.plan.steps {
		if step.version == migrations.UpgradeRepair {
			continue
		}
		if _, err := tx.Exec(ctx, step.wayBack); err != nil {
			var guard *pgconn.PgError
			if errors.As(err, &guard) && guard.Code == raiseException {
				check.refused = append(check.refused, UpgradeFinding{Migration: step.version, Condition: guard.Message, Rows: 1, Issues: []string{}})
				return check, &inverseRefusedError{check: check}
			}
			return check, fmt.Errorf("run the way back of %d: %w", step.version, err)
		}
		run.reach(ctx, "inverse:reversed:"+strconv.FormatInt(step.version, 10))
	}
	for _, step := range inverseRestoreSteps() {
		if err := step.run(ctx, tx, run.id); err != nil {
			return check, fmt.Errorf("restore the %s: %w", step.name, err)
		}
	}
	for _, unrestored := range []inverseCondition{
		{migration: migrations.UpgradeRepair, condition: inverseClaimHoldUnrestoredCondition, sql: claimHoldsNotPutBack},
		{migration: versionObsoleteHolds, condition: inversePersonHoldUnrestoredCondition, sql: personHoldsNotPutBack},
	} {
		found, err := conditionFinding(ctx, tx, unrestored)
		if err != nil {
			return check, err
		}
		if found != nil {
			check.refused = append(check.refused, *found)
		}
	}
	if !check.settled() {
		return check, &inverseRefusedError{check: check}
	}
	run.reach(ctx, "inverse:restored")
	if err := pg.AdmitLeaderWrites(ctx, tx); err != nil {
		return check, err
	}
	if _, err := tx.Exec(ctx, fenceLeaderEpochs, ""); err != nil {
		return check, fmt.Errorf("fence every project's leader epoch: %w", err)
	}
	run.reach(ctx, "inverse:fenced")
	if err := retireRepair(ctx, tx, run.id); err != nil {
		return check, err
	}
	run.reach(ctx, "inverse:commit")
	return check, nil
}

type inverseRestoreStep struct {
	name string
	run  func(ctx context.Context, tx *pg.MigrationTx, conversion string) error
}

func inverseRestoreSteps() []inverseRestoreStep {
	return []inverseRestoreStep{
		{"person holds", restoreHeldTasksAndIssues},
		{"suspended claims", restoreSuspendedClaims},
		{"stopped claims", restoreStoppedClaims},
		{"outbox payloads", restoreOutboxPayloads},
		{"controller notices", restoreUndeliveredNotices},
		{"write marks", restoreWriteMarks},
		{"repository records", restoreRepositoryRecords},
		{"pause records", restorePauseRecords},
		{"recreated sequences", advanceRecreatedSequences},
	}
}

func reconcileRetiredClaims(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	if _, err := tx.Exec(ctx, `with cap as (`+firstCapturedClaim+`)
		delete from claims_queued_from_retired q
		where not exists (select 1 from claims c join cap on cap.token = c.token
			where c.token = q.token and `+claimUnstartedSinceCapture+`)`, conversion); err != nil {
		return err
	}
	return nil
}

const archivedTaskWriteSpent = `not exists (select 1 from issues i where i.key = a.issue
		and (not (a.payload ? 'generation') or i.generation::text = a.payload->>'generation'))
	or ((a.payload ? 'task') and not exists (select 1 from plan_tasks t where t.issue = a.issue
		and t.generation::text = a.payload->>'generation' and t.task = a.payload->>'task'
		and t.state not in ('done', 'left')))`

func filterSpentArchives(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	for _, archive := range []string{"daemon_task_writes_removed", "task_branch_rows_removed"} {
		var held bool
		if err := tx.QueryRow(ctx, `select to_regclass($1) is not null`, archive).Scan(&held); err != nil {
			return err
		}
		if !held {
			continue
		}
		if _, err := tx.Exec(ctx, `delete from `+pgx.Identifier{archive}.Sanitize()+` a where `+archivedTaskWriteSpent); err != nil {
			return fmt.Errorf("delete the spent rows of %s: %w", archive, err)
		}
	}
	return nil
}

const firstCapturedClaim = `select distinct on (row_key) row_key as token, row_image
	from upgrade_captured_rows where conversion_id = $1::uuid and relation = 'claims'
	order by row_key, version, statement`

const claimUnstartedSinceCapture = claimIdentityHolds + `
	and c.last_start_row = coalesce((cap.row_image->>'last_start_row')::bigint, 0)`

const heldClaimRestores = `cap.token = h.token and cap.row_image->>'state' = 'suspended'
	and c.token = h.token and h.consumed_at is null and h.conversion_id = $1::uuid and c.state = 'queued'
	and c.serving_generation = (cap.row_image->>'serving_generation')::bigint
	and (h.role = 'controller' and h.issue = '' and h.tree = '' and c.tree = h.tree
		or c.tree_epoch = h.tree_epoch and c.generation = h.claim_generation and c.served_entry is not distinct from h.entry
			and (coalesce(h.delivery_id, '') = ''
				or h.delivery_id is not distinct from (select d.delivery_id from pending_task_deliveries d where d.claim_token = c.token)))
	and (h.issue = '' or coalesce(h.issue_generation, 0) = coalesce((select i.generation from issues i where i.key = h.issue), 0))
	and (h.incarnation = '' or c.locator is null or c.locator->>'incarnation' = h.incarnation)`

const heldTaskRestores = `t.issue = h.issue and t.generation = h.generation and t.task = h.task and t.plan_version = h.plan_version
	and t.state = case when t.running_kind = '' then 'waiting' else 'running' end and t.hold_reason = ''`

func restoreHeldTasksAndIssues(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	if _, err := tx.Exec(ctx, `create temporary table inverse_person_holds (issue text not null, task text not null)
		on commit drop`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `with captured as (
			select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1::uuid and version = $2 and relation = 'plan_tasks'
			order by row_key, statement),
		restored as (
			update plan_tasks t set state = img.state, hold_reason = img.hold_reason, hold_origin_unknown = img.hold_origin_unknown,
				step_wait = img.step_wait, step_wait_since = img.step_wait_since, agent_wait_effect = img.agent_wait_effect
			from person_holds h, captured cap cross join lateral jsonb_populate_record(null::plan_tasks, cap.row_image) img, issues i
			where h.conversion_id = $1::uuid and h.consumed_at is null and h.task <> ''
				and cap.row_key = jsonb_build_array(h.issue, h.generation, h.task)::text
				and i.key = h.issue and i.generation = h.generation and `+heldTaskRestores+`
			returning t.issue, t.task)
		insert into inverse_person_holds (issue, task) select issue, task from restored`,
		conversion, versionObsoleteHolds); err != nil {
		return fmt.Errorf("hold each task a person holds again: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into inverse_person_holds (issue, task)
		select h.issue, '' from person_holds h join issues i on i.key = h.issue and i.generation = h.generation
		where h.conversion_id = $1::uuid and h.consumed_at is null and h.task = ''`, conversion); err != nil {
		return fmt.Errorf("list each issue a person holds at its own phase: %w", err)
	}
	if _, err := tx.Exec(ctx, `with captured as (
			select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1::uuid and version = $2 and relation = 'issues'
			order by row_key, statement)
		update issues i set phase = img.phase, held_from = img.held_from, hold_reason = img.hold_reason,
			observed_step_role = img.observed_step_role
		from captured cap cross join lateral jsonb_populate_record(null::issues, cap.row_image) img
		where cap.row_key = i.key and i.generation = (cap.row_image->>'generation')::bigint
			and exists (select 1 from inverse_person_holds h where h.issue = i.key)`,
		conversion, versionObsoleteHolds); err != nil {
		return fmt.Errorf("put each held issue back at the phase it was held from: %w", err)
	}
	if _, err := tx.Exec(ctx, `delete from outbox o using upgrade_inserted_rows r
		where r.conversion_id = $1::uuid and r.version = $2 and r.relation = 'outbox' and o.id::text = r.row_key
			and exists (select 1 from inverse_person_holds h where h.issue = o.issue
				and (h.task = '' or h.task = o.payload->>'planTask'))`,
		conversion, versionObsoleteHolds); err != nil {
		return fmt.Errorf("delete each start the upgrade queued for a task a person holds again: %w", err)
	}
	return nil
}

const claimHoldsNotPutBack = `select count(*), coalesce(array_agg(distinct k.issue order by k.issue) filter (where k.issue <> ''), '{}')
	from inverse_chosen_suspensions k
	where k.held and not exists (select 1 from claims c where c.token = k.token and c.state = 'suspended' and c.suspended_by = k.class
		and c.stopped_at is not distinct from (k.image->>'stopped_at')::timestamptz)`

const personHoldsNotPutBack = `select count(*), coalesce(array_agg(distinct k.issue order by k.issue), '{}')
	from inverse_chosen_person_holds k
	where (k.task <> '' and not exists (select 1 from plan_tasks t
			where t.issue = k.issue and t.generation = k.generation and t.task = k.task
				and t.state::text = k.task_image->>'state' and t.hold_reason::text is not distinct from k.task_image->>'hold_reason'))
		or (k.issue_image is not null and not exists (select 1 from issues i where i.key = k.issue and i.generation = k.generation
			and i.phase::text is not distinct from k.issue_image->>'phase'
			and i.held_from::text is not distinct from k.issue_image->>'held_from'
			and i.hold_reason::text is not distinct from k.issue_image->>'hold_reason'))`

var unheldSuspensionSources = []string{"daemon", "exit", "", "unknown"}

func chooseRestores(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	for _, statement := range []string{
		`create temporary table inverse_chosen_suspensions (token text primary key, issue text not null,
			class text not null, image jsonb not null, held boolean not null) on commit drop`,
		`create temporary table inverse_chosen_person_holds (issue text not null, generation bigint not null,
			task text not null, task_image jsonb, issue_image jsonb) on commit drop`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `insert into inverse_chosen_suspensions (token, issue, class, image, held)
		with cap as (`+firstCapturedClaim+`)
		select h.token, h.issue, h.class, cap.row_image, true from claims c, claim_holds h, cap
		where `+heldClaimRestores, conversion); err != nil {
		return fmt.Errorf("choose each claim hold the downgrade puts back: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into inverse_chosen_suspensions (token, issue, class, image, held)
		with cap as (`+firstCapturedClaim+`)
		select c.token, c.issue, cap.row_image->>'suspended_by', cap.row_image, false from claims c join cap on cap.token = c.token
		where cap.row_image->>'state' = 'suspended' and cap.row_image->>'suspended_by' = any($2::text[])
			and c.state = 'queued' and `+claimUnstartedSinceCapture+`
			and not exists (select 1 from claim_holds h where h.token = c.token and h.conversion_id = $1::uuid)`,
		conversion, unheldSuspensionSources); err != nil {
		return fmt.Errorf("choose each suspension no hold stands for that the downgrade puts back: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into inverse_chosen_person_holds (issue, generation, task, task_image, issue_image)
		with tasks as (
			select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1::uuid and version = $2 and relation = 'plan_tasks'
			order by row_key, statement),
		held_issues as (
			select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1::uuid and version = $2 and relation = 'issues'
			order by row_key, statement)
		select h.issue, h.generation, h.task, tc.row_image,
			(select ic.row_image from held_issues ic where ic.row_key = h.issue and (ic.row_image->>'generation')::bigint = h.generation)
		from person_holds h join issues i on i.key = h.issue and i.generation = h.generation
		left join tasks tc on h.task <> '' and tc.row_key = jsonb_build_array(h.issue, h.generation, h.task)::text
		where h.conversion_id = $1::uuid and h.consumed_at is null
			and (h.task = '' or exists (select 1 from plan_tasks t where tc.row_key is not null and `+heldTaskRestores+`))`,
		conversion, versionObsoleteHolds); err != nil {
		return fmt.Errorf("choose each person hold the downgrade puts back: %w", err)
	}
	return nil
}

func restoreSuspendedClaims(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	if _, err := tx.Exec(ctx, `update claims c set state = 'suspended', suspended_by = k.class,
			stopped_at = (k.image->>'stopped_at')::timestamptz,
			step_suspended = coalesce((k.image->>'step_suspended')::boolean, false),
			locator = case when k.image->'locator' = 'null'::jsonb then null else k.image->'locator' end
		from inverse_chosen_suspensions k
		where c.token = k.token and c.state in ('queued', 'retired')`); err != nil {
		return fmt.Errorf("suspend again each claim a hold or a suspension the downgrade chose holds: %w", err)
	}
	if _, err := tx.Exec(ctx, `with cap as (`+firstCapturedClaim+`)
		update claims c set state = 'suspended', suspended_by = 'released',
			stopped_at = (cap.row_image->>'stopped_at')::timestamptz,
			step_suspended = coalesce((cap.row_image->>'step_suspended')::boolean, false),
			locator = case when cap.row_image->'locator' = 'null'::jsonb then null else cap.row_image->'locator' end
		from cap
		where cap.token = c.token and cap.row_image->>'state' = 'suspended' and cap.row_image->>'suspended_by' = 'released'
			and c.state = 'queued' and `+claimIdentityHolds+`
			and exists (select 1 from project_pause_stops s join project_pauses p on p.id = s.pause_id
				where s.claim = c.token and s.ended_as = 'stopped' and p.ended_at is null)`, conversion); err != nil {
		return fmt.Errorf("suspend again each claim an open pause stopped: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into pod_holds (id, project, issue, reason, detail, first_at, at, passes)
		select r.id, r.project, r.issue, r.reason, r.detail, r.first_at, r.at, r.passes
		from upgrade_captured_rows k cross join lateral jsonb_populate_record(null::pod_holds, k.row_image) r
		where k.conversion_id = $1::uuid and k.relation = 'pod_holds'
			and exists (select 1 from claims c where c.issue = r.issue and c.state = 'suspended' and c.suspended_by = 'operator')
		on conflict do nothing`, conversion); err != nil {
		return fmt.Errorf("hold again the pod of each issue an operator suspended: %w", err)
	}
	return nil
}

func restoreStoppedClaims(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	if _, err := tx.Exec(ctx, `with cap as (`+firstCapturedClaim+`)
		update claims c set retired_at_write_mark = coalesce((cap.row_image->>'retired_at_write_mark')::bigint, 0),
			stopped_at = (cap.row_image->>'stopped_at')::timestamptz
		from cap
		where cap.token = c.token and cap.row_image->>'state' = 'retired' and c.state = 'retired'
			and `+claimUnstartedSinceCapture, conversion); err != nil {
		return fmt.Errorf("put back the stop mark and the stop time of each claim retired again: %w", err)
	}
	return nil
}

var outboxPayloadStatements = []struct {
	statement string
	keys      []string
}{
	{"231252:485-512", []string{"owedEffect", "obligationGeneration", "obligation", "resendEntry", "planTask", "resumeTask", "ruleResume"}},
	{"031636:76-77", []string{"readAttestations", "heads"}},
	{"258:160", []string{"releaseResume"}},
	{"258:184", []string{"allHeads"}},
	{"258:185", []string{"readScope", "readConfirmed"}},
	{"300:18", []string{"wakeKind", "wakeDetail"}},
	{"301:53", []string{}},
	{"301:54", []string{"exitWake"}},
}

var outboxKeysWaysBackStrip = []string{"cutsTurn", "release"}

func restoreOutboxPayloads(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	statements := make([]string, 0, len(outboxPayloadStatements))
	keys := make([]string, 0, len(outboxPayloadStatements))
	for _, s := range outboxPayloadStatements {
		statements = append(statements, s.statement)
		keys = append(keys, strings.Join(s.keys, ","))
	}
	if _, err := tx.Exec(ctx, `with stripped (statement, keys) as (
			select s, case when k = '' then '{}'::text[] else string_to_array(k, ',') end
			from unnest($2::text[], $3::text[]) as u(s, k)),
		captured as (
			select u.row_key, u.version, u.statement, u.row_image, s.keys from upgrade_captured_rows u
			join stripped s on s.statement = u.statement
			where u.conversion_id = $1::uuid and u.relation = 'outbox'),
		earliest as (
			select distinct on (row_key) row_key, row_image from captured order by row_key, version, statement),
		touched as (
			select row_key, array_agg(distinct k) filter (where k is not null) || $4::text[] as keys
			from captured left join lateral unnest(captured.keys) k on true group by row_key)
		update outbox o set payload = e.row_image->'payload'
		from earliest e join touched t on t.row_key = e.row_key
		where o.id::text = e.row_key and o.kind = e.row_image->>'kind' and o.issue = e.row_image->>'issue'
			and (o.payload - t.keys) = ((e.row_image->'payload') - t.keys)`,
		conversion, statements, keys, outboxKeysWaysBackStrip); err != nil {
		return fmt.Errorf("put back the encoding of each queued row the upgrade rewrote: %w", err)
	}
	return nil
}

func restoreUndeliveredNotices(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	columns, err := insertableColumns(ctx, tx, "outbox")
	if err != nil {
		return err
	}
	columns = slices.DeleteFunc(columns, func(column string) bool { return column == "write_mark" })
	if _, err := tx.Exec(ctx, `insert into outbox (`+columns.into()+`)
		select `+columns.selected("restored")+`
		from (select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1::uuid and version = $2 and relation = 'outbox' order by row_key, statement) n
		cross join lateral jsonb_populate_record(null::outbox, n.row_image) as restored
		where not exists (select 1 from outbox o where o.id = restored.id)`,
		conversion, versionControllerNoticesDropped); err != nil {
		return fmt.Errorf("queue again each controller notice the upgrade dropped: %w", err)
	}
	return nil
}

func restoreWriteMarks(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	if _, err := tx.Exec(ctx, `create temporary table inverse_write_marks (id bigint primary key, mark bigint not null) on commit drop`); err != nil {
		return fmt.Errorf("make the table of write marks: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into inverse_write_marks (id, mark)
		with images as (
			select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1::uuid and relation = 'outbox' and row_image ? 'write_mark'
			order by row_key, version, statement),
		restored as (
			select o.id, (i.row_image->>'write_mark')::bigint as mark from outbox o join images i on o.id::text = i.row_key
				and o.kind = i.row_image->>'kind' and o.issue = i.row_image->>'issue'),
		base as (
			select greatest(
				coalesce((select (value->>'last_value')::bigint from upgrade_captured_values
					where conversion_id = $1::uuid and name = 'outbox_write_mark_seq'), 0),
				coalesce((select max(mark) from restored), 0),
				coalesce((select max(retired_at_write_mark) from claims), 0)) as mark)
		select id, mark from restored
		union all
		select o.id, (select mark from base) + row_number() over (order by o.id)
		from outbox o where not exists (select 1 from restored r where r.id = o.id)`, conversion); err != nil {
		return fmt.Errorf("read the write mark of each queued row: %w", err)
	}
	if _, err := tx.Exec(ctx, `update outbox o set write_mark = m.mark from inverse_write_marks m where o.id = m.id`); err != nil {
		return fmt.Errorf("put back the write mark of each queued row: %w", err)
	}
	if _, err := tx.Exec(ctx, `select setval('outbox_write_mark_seq', greatest(
			coalesce((select max(mark) from inverse_write_marks), 0),
			coalesce((select (value->>'last_value')::bigint from upgrade_captured_values
				where conversion_id = $1::uuid and name = 'outbox_write_mark_seq'), 0),
			coalesce((select max(retired_at_write_mark) from claims), 0), 1))`, conversion); err != nil {
		return fmt.Errorf("move outbox_write_mark_seq past every write mark: %w", err)
	}
	return nil
}

func restoreRepositoryRecords(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	if _, err := tx.Exec(ctx, `insert into branch_refusals
		select r.* from upgrade_captured_rows k cross join lateral jsonb_populate_record(null::branch_refusals, k.row_image) r
		where k.conversion_id = $1::uuid and k.relation = 'branch_refusals'
			and exists (select 1 from issues i where i.key = r.issue and i.generation = r.generation)
		on conflict do nothing`, conversion); err != nil {
		return fmt.Errorf("put back each branch refusal of a current generation: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into close_comments
		select r.* from upgrade_captured_rows k cross join lateral jsonb_populate_record(null::close_comments, k.row_image) r
		where k.conversion_id = $1::uuid and k.relation = 'close_comments'
			and exists (select 1 from issues i where i.key = r.issue)
		on conflict do nothing`, conversion); err != nil {
		return fmt.Errorf("put back each close comment with its attempt: %w", err)
	}
	return nil
}

func restorePauseRecords(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	if _, err := tx.Exec(ctx, `update project_pause_stops s set launch_owed = (k.row_image->>'launch_owed')::boolean
		from upgrade_captured_rows k, project_pauses p
		where k.conversion_id = $1::uuid and k.relation = 'project_pause_stops' and k.row_key = s.id::text
			and p.id = s.pause_id and p.ended_at is null and s.ended_as = 'stopped'`, conversion); err != nil {
		return fmt.Errorf("put back what each open pause's stop owed: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into project_pause_pod_holds
		select r.* from upgrade_captured_rows k cross join lateral jsonb_populate_record(null::project_pause_pod_holds, k.row_image) r
		where k.conversion_id = $1::uuid and k.relation = 'project_pause_pod_holds'
			and (r.ended_at is not null
				or exists (select 1 from project_pauses p where p.id = r.pause_id and p.project = r.project and p.ended_at is null))
		on conflict do nothing`, conversion); err != nil {
		return fmt.Errorf("put back the pod holds of each open pause and each pause pod hold that ended: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into pod_resumes
		select r.* from upgrade_captured_rows k cross join lateral jsonb_populate_record(null::pod_resumes, k.row_image) r
		where k.conversion_id = $1::uuid and k.relation = 'pod_resumes' and r.closed_at is null and r.pause_id is not null
			and exists (select 1 from project_pauses p where p.id = r.pause_id and p.ended_at is null)
		on conflict do nothing`, conversion); err != nil {
		return fmt.Errorf("put back the held wakes of each open pause: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into pod_release_give_ups
		select r.* from upgrade_captured_rows k cross join lateral jsonb_populate_record(null::pod_release_give_ups, k.row_image) r
		where k.conversion_id = $1::uuid and k.relation = 'pod_release_give_ups'
		on conflict do nothing`, conversion); err != nil {
		return fmt.Errorf("put back each release give-up: %w", err)
	}
	if _, err := tx.Exec(ctx, `update pod_replacements p set pause_hold_id = (k.row_image->>'pause_hold_id')::bigint
		from upgrade_captured_rows k
		where k.conversion_id = $1::uuid and k.relation = 'pod_replacements'
			and k.row_key = jsonb_build_array(p.project, p.operation)::text and p.pause_hold_id is null
			and exists (select 1 from project_pause_pod_holds h where h.id = (k.row_image->>'pause_hold_id')::bigint)`,
		conversion); err != nil {
		return fmt.Errorf("put back the pause hold of each pod replacement: %w", err)
	}
	return nil
}

var recreatedSequences = []string{
	"issue_releases", "pod_releases", "pod_resumes", "pod_wake_backstops", "pod_release_give_ups", "project_pause_pod_holds",
}

func advanceRecreatedSequences(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	for _, relation := range recreatedSequences {
		if _, err := tx.Exec(ctx, `select setval(pg_get_serial_sequence($2, 'id'), held) from (select greatest(
				coalesce((select max((row_image->>'id')::bigint) from upgrade_captured_rows
					where conversion_id = $1::uuid and relation = $2), 0),
				coalesce((select max(id) from `+pgx.Identifier{relation}.Sanitize()+`), 0)) as held) ids
			where held > 0`,
			conversion, relation); err != nil {
			return fmt.Errorf("move the id sequence of %s past every id the store held: %w", relation, err)
		}
	}
	return nil
}

func retireRepair(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	for _, statement := range []string{
		`drop trigger if exists leader_admission on leader`,
		`drop function if exists legion_leader_admission()`,
		`alter table project_pauses drop column if exists holds_controller`,
		`drop table if exists release_obligations, effect_reconciliations`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("retire the repair: %w", err)
		}
	}
	for _, holds := range []string{"claim_holds", "person_holds"} {
		if _, err := tx.Exec(ctx, `delete from `+pgx.Identifier{holds}.Sanitize()+` where conversion_id = $1::uuid and consumed_at is null`,
			conversion); err != nil {
			return fmt.Errorf("delete each hold of %s the downgrade put back: %w", holds, err)
		}
	}
	if _, err := tx.Exec(ctx, `update upgrade_cutover set state = 'reversed', state_at = now() where conversion_id = $1::uuid`,
		conversion); err != nil {
		return fmt.Errorf("mark conversion %s reversed: %w", conversion, err)
	}
	if _, err := tx.Exec(ctx, `delete from schema_version where version = $1::bigint`, migrations.UpgradeRepair); err != nil {
		return fmt.Errorf("delete the version row of the repair: %w", err)
	}
	return nil
}
