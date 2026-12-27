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
	hold, writer, err := pg.ProjectKeysHeld(ctx, q, project)
	if err != nil {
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
	free, err := pg.TryDaemonKey(ctx, tx, project)
	if err != nil {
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
		found, err := reverseVersion(ctx, tx, step)
		if err != nil {
			return check, err
		}
		if found != nil {
			check.refused = append(check.refused, *found)
			return check, &inverseRefusedError{check: check}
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
	if err := fenceEpochs(ctx, tx); err != nil {
		return check, fmt.Errorf("fence every project's leader epoch: %w", err)
	}
	run.reach(ctx, "inverse:fenced")
	if err := retireRepair(ctx, tx, run.id); err != nil {
		return check, err
	}
	run.reach(ctx, "inverse:commit")
	return check, nil
}

// reverseVersion runs one version's way back. A RAISE in it (SQLSTATE P0001) is that way back refusing
// the downgrade: the finding names the version and the raise's message. Any other error is an
// error, not a refusal.
func reverseVersion(ctx context.Context, tx *pg.MigrationTx, step inverseStep) (*UpgradeFinding, error) {
	if _, err := tx.Exec(ctx, step.wayBack); err != nil {
		var guard *pgconn.PgError
		if errors.As(err, &guard) && guard.Code == raiseException {
			return &UpgradeFinding{Migration: step.version, Condition: guard.Message, Rows: 1, Issues: []string{}}, nil
		}
		return nil, fmt.Errorf("run the way back of %d: %w", step.version, err)
	}
	return nil, nil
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
