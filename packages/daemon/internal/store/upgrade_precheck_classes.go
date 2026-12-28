package store

import (
	"context"
	_ "embed"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// A class whose classified query is set reads that query instead of rows: one row per claim it
// counts, with the reason the target build would or would not start the claim again. Only a reason
// in refusing refuses; outOfWorkflow is the reason of a claim whose issue the workflow has left,
// and every other reason is reported in the workflow. rows stays the set the class reads.
type upgradeClass struct {
	version         int64
	name            string
	refuses         bool
	rowsBeforeBuilt bool
	reads           []string
	needs           []string
	guarded         []string
	rows            string
	classified      string
	refusing        []string
	outOfWorkflow   string
}

// stopMarkedQuery is the one query that classifies each stop-marked retired claim. The rig
// (scripts/e2e/store-precheck.sh) reads this same file.
//
//go:embed upgrade_precheck_stop_marked.sql
var stopMarkedQuery string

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

const uncommittedIdleRelease = `m.kind <> 'unowned' and not m.committed
	and not exists (select 1 from pod_releases p where p.issue_release_id = m.id)`

const inUncommittedIdleRelease = `exists (select 1 from issue_releases m
	where m.issue = o.issue and o.id between m.first_row and m.last_row and ` + uncommittedIdleRelease + `)`

const queuedWorkspaceCheck = `o.kind = 'issue_bundle' and not coalesce((o.payload->>'close')::boolean, false)
	and coalesce(jsonb_array_length(o.payload->'closeRoles'), 0) = 0`

const keptPhaseTaskStoppedBy = `select c.issue from claims c join pending_task_deliveries d on d.claim_token = c.token
	where c.state = 'suspended' and d.phase <> '' and c.suspended_by in `

var (
	keptPhaseTaskReads = []string{"claims", "pending_task_deliveries"}
	keptPhaseTaskNeeds = []string{"claims.state", "claims.issue", "claims.token", "pending_task_deliveries.claim_token",
		"pending_task_deliveries.phase"}
	keptPhaseTaskGuarded = []string{"claims.suspended_by"}
	queuedReleaseReads   = []string{"outbox", "issue_releases", "pod_releases"}
	queuedTeardownNeeds  = []string{"outbox.issue", "outbox.id", "outbox.kind", "issue_releases.issue",
		"issue_releases.first_row", "issue_releases.last_row", "issue_releases.kind", "issue_releases.committed",
		"issue_releases.id", "pod_releases.issue_release_id"}
	queuedPayloadNeeds = []string{"outbox.issue", "outbox.id", "outbox.kind", "outbox.payload", "issue_releases.issue",
		"issue_releases.first_row", "issue_releases.last_row", "issue_releases.kind", "issue_releases.committed",
		"issue_releases.id", "pod_releases.issue_release_id"}
)

var upgradeClasses = []upgradeClass{{
	version: versionObsoleteHolds, name: "hold.person", refuses: true, rowsBeforeBuilt: true,
	reads: []string{"issues", "plan_tasks"},
	needs: []string{"issues.key", "issues.issue_state", "issues.phase", "issues.status", "issues.hold_reason",
		"issues.generation", "plan_tasks.issue", "plan_tasks.generation", "plan_tasks.state", "plan_tasks.hold_reason"},
	rows: `select i.key as issue from issues i
		where ` + heldIssue + ` and i.phase = 'held' and coalesce(i.hold_reason, '') in ('', 'escalated')
	union all
	select t.issue from issues i join plan_tasks t on t.issue = i.key and t.generation = i.generation
		where ` + heldIssue + ` and t.state = 'held' and t.hold_reason in ('', 'escalated')`,
}, {
	version: versionObsoleteHolds, name: "hold.daemon",
	reads: []string{"issues", "plan_tasks"},
	needs: []string{"issues.key", "issues.issue_state", "issues.phase", "issues.status", "issues.hold_reason",
		"issues.generation", "plan_tasks.issue", "plan_tasks.generation", "plan_tasks.state", "plan_tasks.hold_reason"},
	rows: `select i.key as issue from issues i
		where ` + heldIssue + ` and i.phase = 'held' and coalesce(i.hold_reason, '') in ('children', 'plan-sinks')
	union all
	select t.issue from issues i join plan_tasks t on t.issue = i.key and t.generation = i.generation
		where ` + heldIssue + ` and t.state = 'held' and t.hold_reason = 'children'`,
}, {
	version: versionObsoleteHolds, name: "notice.hold_notices",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	rows: `select o.issue from outbox o
		where o.kind = 'notice' and o.payload->>'kind' in ('resting-root', 'retro-held')`,
}, {
	version: versionTaskWritesRemoved, name: "task.git_writes",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	rows: `select o.issue from outbox o
		where o.kind in ('issue_branch', 'task_pull_requests_close', 'task_copy_remove')
			or (o.kind in ('notice', 'controller_notice')
				and o.payload->>'kind' in ('branch-refused', 'task-join-failed', 'base-merged'))`,
}, {
	version: versionTaskWritesRemoved, name: "task.join_wait",
	reads: []string{"plan_tasks", "issues"},
	needs: []string{"plan_tasks.issue", "plan_tasks.generation", "plan_tasks.state", "plan_tasks.step_wait",
		"issues.key", "issues.generation"},
	rows: `select t.issue from plan_tasks t join issues i on i.key = t.issue and i.generation = t.generation
		where t.state = 'running' and t.step_wait = 'join'`,
}, {
	version: versionTaskPreparationRemoved, name: "task.branch_prep",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	rows: `select o.issue from outbox o
		where o.kind = 'task_branch' and coalesce(o.payload->>'readAttestations', '') <> 'true'`,
}, {
	version: versionIdleReleaseRemoved, name: "claim.suspended.released_idle",
	reads: []string{"claims", "project_pause_stops", "project_pauses"},
	needs: []string{"claims.state", "claims.suspended_by", "claims.issue", "claims.token",
		"project_pause_stops.claim", "project_pause_stops.pause_id", "project_pauses.id", "project_pauses.ended_at"},
	rows: `select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'released'
		and c.token not in (select s.claim from project_pause_stops s
			join project_pauses p on p.id = s.pause_id where p.ended_at is null)`,
}, {
	version: versionIdleReleaseRemoved, name: "claim.suspended.released_by_open_pause",
	reads: []string{"claims", "project_pause_stops", "project_pauses"},
	needs: []string{"claims.state", "claims.suspended_by", "claims.issue", "claims.token",
		"project_pause_stops.claim", "project_pause_stops.pause_id", "project_pauses.id", "project_pauses.ended_at"},
	rows: `select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'released'
		and c.token in (select s.claim from project_pause_stops s
			join project_pauses p on p.id = s.pause_id where p.ended_at is null)`,
}, {
	version: versionIdleReleaseRemoved, name: "claim.suspended.kept_phase_task", refuses: true,
	reads:   keptPhaseTaskReads,
	needs:   keptPhaseTaskNeeds,
	guarded: keptPhaseTaskGuarded,
	rows:    keptPhaseTaskStoppedBy + `('released')`,
}, {
	version: versionIdleReleaseRemoved, name: "pause.held_wake",
	reads:   []string{"pod_resumes"},
	guarded: []string{"pod_resumes.pause_id", "pod_resumes.closed_at", "pod_resumes.issue"},
	rows:    `select r.issue from pod_resumes r where r.pause_id is not null and r.closed_at is null`,
}, {
	version: versionIdleReleaseRemoved, name: "pause.pod_hold",
	reads:   []string{"project_pause_pod_holds"},
	guarded: []string{"project_pause_pod_holds.ended_at", "project_pause_pod_holds.issue"},
	rows:    `select h.issue from project_pause_pod_holds h where h.ended_at is null`,
}, {
	version: versionIdleReleaseRemoved, name: "pause.replacement_hold",
	reads:   []string{"pod_replacements"},
	needs:   []string{"pod_replacements.issue"},
	guarded: []string{"pod_replacements.pause_hold_id"},
	rows:    `select r.issue from pod_replacements r where r.pause_hold_id is not null`,
}, {
	version: versionIdleReleaseRemoved, name: "release.idle.uncommitted",
	reads: []string{"issue_releases", "pod_releases"},
	needs: []string{"issue_releases.issue", "issue_releases.kind", "issue_releases.committed", "issue_releases.id",
		"pod_releases.issue_release_id"},
	rows: `select m.issue from issue_releases m where ` + uncommittedIdleRelease,
}, {
	version: versionIdleReleaseRemoved, name: "release.idle.uncommitted.start_added",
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
	version: versionIdleReleaseRemoved, name: "release.idle.uncommitted.rows_deleted",
	reads: queuedReleaseReads,
	needs: queuedPayloadNeeds,
	rows: `select o.issue from outbox o
		join issue_releases m on o.issue = m.issue and o.id between m.first_row and m.last_row
		where (o.kind in ('issue_bundle', 'issue_release') or (o.kind = 'supervise' and o.payload->>'op' = 'release'))
			and m.kind <> 'unowned' and not m.committed
			and not exists (select 1 from pod_releases p where p.issue_release_id = m.id)`,
}, {
	version: versionIdleReleaseRemoved, name: "release.queued.teardown",
	reads: queuedReleaseReads,
	needs: queuedTeardownNeeds,
	rows:  `select o.issue from outbox o where o.kind = 'issue_release' and ` + inUncommittedIdleRelease,
}, {
	version: versionIdleReleaseRemoved, name: "release.queued.role_stop",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	rows:  `select o.issue from outbox o where o.kind = 'supervise' and o.payload->>'op' = 'release'`,
}, {
	version: versionIdleReleaseRemoved, name: "release.queued.workspace_check",
	reads: queuedReleaseReads,
	needs: queuedPayloadNeeds,
	rows:  `select o.issue from outbox o where ` + queuedWorkspaceCheck + ` and ` + inUncommittedIdleRelease,
}, {
	version: versionIdleReleaseRemoved, name: "release.resume_mark",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	rows:  `select o.issue from outbox o where o.kind = 'supervise' and o.payload ? 'releaseResume'`,
}, {
	version: versionIdleReleaseRemoved, name: "release.session_snapshot",
	reads:   []string{"issue_release_worker_sessions", "issue_releases", "pod_releases"},
	needs:   []string{"issue_releases.kind", "issue_releases.committed", "pod_releases.issue_release_id"},
	guarded: []string{"issue_release_worker_sessions.issue_release_id", "issue_releases.id", "issue_releases.issue"},
	rows: `select m.issue from issue_release_worker_sessions w join issue_releases m on m.id = w.issue_release_id
		where ` + uncommittedIdleRelease,
}, {
	version: versionIdleReleaseRemoved, name: "release.give_up",
	reads:   []string{"pod_release_give_ups"},
	guarded: []string{"pod_release_give_ups.issue"},
	rows:    `select g.issue from pod_release_give_ups g`,
}, {
	version: versionIdleReleaseRemoved, name: "wake.open",
	reads:   []string{"pod_resumes"},
	guarded: []string{"pod_resumes.pause_id", "pod_resumes.closed_at", "pod_resumes.issue"},
	rows:    `select r.issue from pod_resumes r where r.pause_id is null and r.closed_at is null`,
}, {
	version: versionIdleReleaseRemoved, name: "wake.backstop_armed",
	reads:   []string{"pod_wake_backstops"},
	guarded: []string{"pod_wake_backstops.fired", "pod_wake_backstops.issue"},
	rows:    `select b.issue from pod_wake_backstops b where not b.fired`,
}, {
	version: versionIdleReleaseRemoved, name: "wake.listener_report",
	reads:   []string{"listener_reports"},
	guarded: []string{"listener_reports.project"},
	rows:    `select '' as issue from listener_reports`,
}, {
	version: versionSuspensionRemoved, name: "claim.suspended.operator", refuses: true,
	reads: []string{"claims"},
	needs: []string{"claims.state", "claims.suspended_by", "claims.issue"},
	rows:  `select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'operator'`,
}, {
	version: versionSuspensionRemoved, name: "claim.suspended.controller", refuses: true,
	reads: []string{"claims"},
	needs: []string{"claims.state", "claims.suspended_by", "claims.issue"},
	rows:  `select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'controller'`,
}, {
	version: versionSuspensionRemoved, name: "claim.suspended.kept_phase_task", refuses: true,
	reads:   keptPhaseTaskReads,
	needs:   keptPhaseTaskNeeds,
	guarded: keptPhaseTaskGuarded,
	rows:    keptPhaseTaskStoppedBy + `('operator', 'controller')`,
}, {
	version: versionSuspensionRemoved, name: "release.unowned_operator_hold",
	reads: []string{"pod_holds"},
	needs: []string{"pod_holds.reason", "pod_holds.issue"},
	rows:  `select h.issue from pod_holds h where h.reason = 'unowned_operator_suspended'`,
}, {
	version: versionBackstopWakesRemoved, name: "wake.backstop_start",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	rows:  `select o.issue from outbox o where o.kind = 'supervise' and o.payload->>'wakeKind' = 'backstop'`,
}, {
	version: versionClaimSuspensionRemoved, name: "claim.suspended.project_release",
	reads:   []string{"claims"},
	needs:   []string{"claims.state", "claims.issue"},
	guarded: []string{"claims.suspended_by"},
	rows:    `select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'project_release'`,
}, {
	version: versionClaimSuspensionRemoved, name: "claim.suspended.daemon",
	reads:   []string{"claims"},
	needs:   []string{"claims.state", "claims.issue"},
	guarded: []string{"claims.suspended_by"},
	rows:    `select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'daemon'`,
}, {
	version: versionClaimSuspensionRemoved, name: "claim.suspended.exit",
	reads:   []string{"claims"},
	needs:   []string{"claims.state", "claims.issue"},
	guarded: []string{"claims.suspended_by"},
	rows:    `select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'exit'`,
}, {
	version: versionClaimSuspensionRemoved, name: "claim.suspended.no_source",
	reads:   []string{"claims"},
	needs:   []string{"claims.state", "claims.issue"},
	guarded: []string{"claims.suspended_by"},
	rows: `select c.issue from claims c where c.state = 'suspended'
		and c.suspended_by not in ('operator', 'controller', 'released', 'project_release', 'daemon', 'exit')`,
}, {
	version: versionClaimSuspensionRemoved, name: "claim.suspended.kept_phase_task", refuses: true,
	reads:   keptPhaseTaskReads,
	needs:   keptPhaseTaskNeeds,
	guarded: keptPhaseTaskGuarded,
	rows:    keptPhaseTaskStoppedBy + `('project_release')`,
}, {
	version: versionClaimSuspensionRemoved, name: "claim.suspended.locator",
	reads: []string{"claims"},
	needs: []string{"claims.state", "claims.issue", "claims.locator"},
	rows:  `select c.issue from claims c where c.state = 'suspended' and c.locator is not null`,
}, {
	version: versionClaimSuspensionRemoved, name: "claim.suspended.step_suspended",
	reads:   []string{"claims"},
	needs:   []string{"claims.issue"},
	guarded: []string{"claims.step_suspended"},
	rows:    `select c.issue from claims c where c.step_suspended`,
}, {
	version: versionClaimSuspensionRemoved, name: "wake.exit_start",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	rows:  `select o.issue from outbox o where o.kind = 'supervise' and o.payload ? 'exitWake'`,
}, {
	version: versionClaimSuspensionRemoved, name: "stop.queued_suspend",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	rows:  `select o.issue from outbox o where o.kind = 'supervise' and o.payload->>'op' = 'suspend'`,
}, {
	version: versionPauseStopsOfTheController, name: "pause.open",
	reads: []string{"project_pauses"},
	needs: []string{"project_pauses.ended_at"},
	rows:  `select '' as issue from project_pauses where ended_at is null`,
}, {
	version: versionPauseStopsOfTheController, name: "pause.owed_stop",
	reads: []string{"project_pause_stops", "project_pauses"},
	needs: []string{"project_pause_stops.issue", "project_pause_stops.pause_id", "project_pause_stops.ended_at",
		"project_pause_stops.launch_owed", "project_pauses.id", "project_pauses.ended_at"},
	rows: `select s.issue from project_pause_stops s join project_pauses p on p.id = s.pause_id
		where p.ended_at is null and (s.ended_at is null or s.launch_owed)`,
}, {
	version: versionStopRuleMarksRemoved, name: "claim.retired.stop_marked", refuses: true,
	reads: []string{"claims", "issues", "issue_plans", "plan_tasks", "step_starts"},
	needs: []string{"claims.state", "claims.issue", "claims.token", "claims.role", "claims.project", "claims.session",
		"claims.tree", "issues.key", "issues.status", "issues.generation", "issues.tree", "issues.linger_until",
		"issues.phase", "issues.held_from", "issues.handed_over", "issue_plans.issue", "issue_plans.generation",
		"plan_tasks.issue", "plan_tasks.generation", "plan_tasks.state", "plan_tasks.step_wait", "step_starts.issue",
		"step_starts.run", "step_starts.claim", "step_starts.generation", "step_starts.entry"},
	guarded:    []string{"claims.retired_at_write_mark"},
	rows:       `select c.issue from claims c where c.state = 'retired' and c.retired_at_write_mark > 0`,
	classified: stopMarkedQuery,
	refusing:   []string{"R1", "R2", "R3"}, outOfWorkflow: "S1",
}, {
	version: versionStopRuleMarksRemoved, name: "claim.retired.start_outlived", refuses: true,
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
	version: versionClaimsOver, name: "claim.retired.unmarked",
	reads:   []string{"claims"},
	needs:   []string{"claims.state", "claims.issue"},
	guarded: []string{"claims.retired_at_write_mark"},
	rows:    `select c.issue from claims c where c.state = 'retired' and c.retired_at_write_mark = 0`,
}, {
	version: versionClaimsOver, name: "claim.launch_uncertain",
	reads: []string{"claims"},
	needs: []string{"claims.state", "claims.issue"},
	rows:  `select c.issue from claims c where c.state = 'launch_uncertain'`,
}, {
	version: versionControllerNoticesDropped, name: "notice.controller_provider_errors",
	reads: []string{"outbox"},
	needs: []string{"outbox.kind", "outbox.payload", "outbox.issue"},
	rows: `select o.issue from outbox o
		where o.kind = 'controller_notice' and o.payload->>'kind' = 'provider-errors'`,
}, {
	version: versionUnownedReleaseRemoved, name: "release.idle.committed",
	reads: []string{"issue_releases", "pod_releases"},
	guarded: []string{"issue_releases.issue", "issue_releases.kind", "issue_releases.committed", "issue_releases.id",
		"pod_releases.issue_release_id"},
	rows: `select m.issue from issue_releases m where m.kind <> 'unowned' and m.committed
		and not exists (select 1 from pod_releases p where p.issue_release_id = m.id)`,
}, {
	version: versionUnownedReleaseRemoved, name: "release.idle.recorded",
	reads:   []string{"issue_releases", "pod_releases"},
	guarded: []string{"issue_releases.issue", "issue_releases.kind", "issue_releases.id", "pod_releases.issue_release_id"},
	rows: `select m.issue from issue_releases m where m.kind <> 'unowned'
		and exists (select 1 from pod_releases p where p.issue_release_id = m.id)`,
}, {
	version: versionUnownedReleaseRemoved, name: "release.unowned",
	reads:   []string{"issue_releases"},
	guarded: []string{"issue_releases.issue", "issue_releases.kind"},
	rows:    `select m.issue from issue_releases m where m.kind = 'unowned'`,
}, {
	version: versionUnownedReleaseRemoved, name: "release.queued.teardown",
	reads: queuedReleaseReads,
	needs: queuedTeardownNeeds,
	rows:  `select o.issue from outbox o where o.kind = 'issue_release' and not ` + inUncommittedIdleRelease,
}, {
	version: versionUnownedReleaseRemoved, name: "release.queued.workspace_check",
	reads: queuedReleaseReads,
	needs: queuedPayloadNeeds,
	rows:  `select o.issue from outbox o where ` + queuedWorkspaceCheck + ` and not ` + inUncommittedIdleRelease,
}, {
	version: versionUnownedReleaseRemoved, name: "release.history",
	reads:   []string{"pod_releases"},
	guarded: []string{"pod_releases.issue"},
	rows:    `select p.issue from pod_releases p`,
}, {
	version: versionUnownedReleaseRemoved, name: "release.session_snapshot",
	reads: []string{"issue_release_worker_sessions", "issue_releases", "pod_releases"},
	guarded: []string{"issue_release_worker_sessions.issue_release_id", "issue_releases.id", "issue_releases.issue",
		"issue_releases.kind", "issue_releases.committed", "pod_releases.issue_release_id"},
	rows: `select m.issue from issue_release_worker_sessions w join issue_releases m on m.id = w.issue_release_id
		where not (` + uncommittedIdleRelease + `)`,
}}

// upgradeClassRows is what one class counts. inWorkflow and issues are the rows that refuse (every
// in-workflow row of a refusing class without a classified query); reported and reportedIssues are
// the in-workflow rows a classified class reports. The claims lists carry each classified row with
// its reason, by where it goes.
type upgradeClassRows struct {
	inWorkflow, outOfWorkflow, reported  int64
	issues, leftWorkflow, reportedIssues []string
	refusedClaims, outClaims, keptClaims []UpgradeClaimReason
}

func countUpgradeClass(ctx context.Context, q UpgradePrecheckReader, class upgradeClass) (upgradeClassRows, error) {
	if class.classified != "" {
		return countClassifiedClass(ctx, q, class)
	}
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

func countClassifiedClass(ctx context.Context, q UpgradePrecheckReader, class upgradeClass) (upgradeClassRows, error) {
	rows, err := q.Query(ctx, class.classified)
	if err != nil {
		return upgradeClassRows{}, err
	}
	var counted upgradeClassRows
	var row UpgradeClaimReason
	var stoppedAt *time.Time
	if _, err := pgx.ForEachRow(rows, []any{&row.Token, &row.Issue, &row.Role, &row.Reason, &stoppedAt}, func() error {
		switch {
		case slices.Contains(class.refusing, row.Reason):
			counted.inWorkflow++
			counted.issues = append(counted.issues, row.Issue)
			counted.refusedClaims = append(counted.refusedClaims, row)
		case row.Reason == class.outOfWorkflow:
			counted.outOfWorkflow++
			counted.leftWorkflow = append(counted.leftWorkflow, row.Issue)
			counted.outClaims = append(counted.outClaims, row)
		default:
			counted.reported++
			counted.reportedIssues = append(counted.reportedIssues, row.Issue)
			counted.keptClaims = append(counted.keptClaims, row)
		}
		return nil
	}); err != nil {
		return upgradeClassRows{}, err
	}
	counted.issues = classIssueKeys(counted.issues)
	counted.leftWorkflow = classIssueKeys(counted.leftWorkflow)
	counted.reportedIssues = classIssueKeys(counted.reportedIssues)
	return counted, nil
}

// classIssueKeys is each issue of a class's rows once, in key order, without the empty key, as
// upgradeClassCount's array_agg(distinct issue order by issue) names them.
func classIssueKeys(issues []string) []string {
	keys := slices.DeleteFunc(slices.Clone(issues), func(issue string) bool { return issue == "" })
	slices.Sort(keys)
	keys = slices.Compact(keys)
	if keys == nil {
		return []string{}
	}
	return keys
}
