package record

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// AssignTaskBranch gives task its branch at its first start and returns it; a task whose row
// already holds a branch keeps it. The name comes from the task's id, whatever the order the plan's
// tasks start in (taskBranchNames.choose): legion/<KEY> for default, legion/<KEY>.<slug> for any
// other id, the ref a re-admission continues, and legion/<KEY>.default where another task keeps the
// issue's own branch. A ref given before in this generation, or a task ref of an earlier one, gets a
// new allocation, so its start proves the old tip kept before it moves; legion/<KEY> of an earlier
// generation is never such a reuse, since the issue_branch row writes it. The generation's task rows
// are locked first, so two transactions that start two tasks of the issue at one time give their
// names one after the other. A task the plan does not hold, or a name another task of the plan
// holds, is refused, naming it.
func (s *Postgres) AssignTaskBranch(ctx context.Context, tx pgx.Tx, task TaskID) (string, error) {
	describe := fmt.Sprintf("give task %s of %s at generation %d its branch", task.id, task.issue, task.generation)
	if task.zero() {
		return "", fmt.Errorf("%s: %w", describe, errNoTask)
	}
	rows, err := tx.Query(ctx, `select task, branch, state, running_kind, position from plan_tasks
		where issue = $1 and generation = $2 order by task for update`, task.issue, int64(task.generation))
	if err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	type branchRow struct {
		task, branch string
		started      bool
	}
	var claims []branchRow
	var assigned string
	var found bool
	var r PlanTask
	_, err = pgx.ForEachRow(rows, []any{&r.Task, &r.Branch, &r.State, &r.Place.Kind, &r.Place.Position}, func() error {
		if r.Task == task.id {
			assigned, found = r.Branch, true
		}
		claims = append(claims, branchRow{r.Task, r.Branch, !r.unstarted()})
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	if !found {
		return "", fmt.Errorf("%s: the plan holds no such task", describe)
	}
	if assigned != "" {
		return assigned, nil
	}
	readmitted, err := ReadmittedTaskBranches(ctx, tx, task.issue, task.generation)
	if err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	names := taskBranchNames{issue: task.issue, bare: claim.IssueBranch(task.issue), readmitted: readmitted}
	for _, claim := range claims {
		names.observe(claim.task, claim.branch, claim.started)
	}
	choice := names.choose(task.id, "")
	branch := choice.Ref
	for _, claim := range claims {
		if claim.branch == branch && claim.task != task.id {
			return "", fmt.Errorf("%s: branch %s is already held by task %s", describe, branch, claim.task)
		}
	}
	// The issue_branch row writes legion/<KEY> at each generation's start, so only a give of it in
	// this generation makes a reuse.
	// A version can change a waiting task's planned refs. No earlier read vouches for a ref
	// that the task did not plan to use at the time.
	if _, err := tx.Exec(ctx, `update plan_tasks set branch = $4, branch_allocation = case
		when jsonb_typeof(readded_refs) = 'object' or not $5::boolean and exists (select from plan_branches
			where issue = $1 and branch = $4 and (generation = $2 or generation < $2 and $4 <> $6))
		then nextval('task_branch_allocation') else 0 end,
		readded_refs = case when jsonb_typeof(readded_refs) = 'object' then
			jsonb_build_object($4::text, coalesce(readded_refs -> $4::text, '{"unread":true}'::jsonb)) ||
			case when cardinality(needs) > 1 then
				jsonb_build_object($4 || $7::text, coalesce(readded_refs -> ($4 || $7::text), '{"unread":true}'::jsonb))
			else '{}'::jsonb end
		else readded_refs end
		where issue = $1 and generation = $2 and task = $3`,
		task.issue, int64(task.generation), task.id, branch, choice.Kept, names.bare, claim.JoinBranchSuffix); err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	if _, err := tx.Exec(ctx, `insert into plan_branches (issue, generation, branch) values ($1, $2, $3)
		on conflict do nothing`, task.issue, int64(task.generation), branch); err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	noteRecordWrite(ctx)
	return branch, nil
}

// ReadmittedTaskBranches returns the refs tasks held in the preceding run, if they can continue
// there. A legacy task holds legion/<KEY> with no branch written, as the one started task of its run
// without one.
func ReadmittedTaskBranches(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (map[string]string, error) {
	bare := claim.IssueBranch(issue)
	rows, err := tx.Query(ctx, `select prior.task, coalesce(nullif(prior.branch, ''), $3)
		from plan_tasks prior join issues i on i.key = prior.issue
		where prior.issue = $1 and i.generation = $2 and i.readmitted_generation = $2
			and prior.generation = (select max(p.generation) from issue_plans p where p.issue = $1 and p.generation < $2)
			and (prior.branch <> '' or `+legacyTaskOwnsBare("prior", "$3")+`)
			and not exists (select from plan_branches b where b.issue = $1 and b.generation = $2
				and b.branch = coalesce(nullif(prior.branch, ''), $3))`,
		issue, int64(generation), bare)
	if err != nil {
		return nil, err
	}
	var held map[string]string
	var task, branch string
	_, err = pgx.ForEachRow(rows, []any{&task, &branch}, func() error {
		if held == nil {
			held = make(map[string]string)
		}
		held[task] = branch
		return nil
	})
	return held, err
}

func ReaddTaskRefs(branch string, needs int) []string {
	if needs > 1 {
		return []string{branch, branch + claim.JoinBranchSuffix}
	}
	return []string{branch}
}

type RemovedPlanTask struct {
	Branch       string
	Head         string
	Started      bool
	RunSteps     []int
	PullRequests []int
}

// The notice for a re-added ID needs evidence that deleting its task row would erase.
func KeepTaskRemoval(ctx context.Context, tx pgx.Tx, task PlanTask, version int, branch, head string, pulls []int) error {
	if pulls == nil {
		pulls = []int{}
	}
	_, err := tx.Exec(ctx, `with runs as (
		select place, starts, started_at, coalesce(nullif(end_commit, ''), nullif(start_commit, '')) as head
		from step_starts where issue = $1 and generation = $2 and task = $3 and kind = 'step'
			and plan_version >= coalesce((select max(version) from issue_plans
				where issue = $1 and generation = $2 and $3 = any(added)), 0)
	)
	insert into plan_task_removals (issue, generation, task, version, branch, head, started, run_steps, pull_requests)
	select $1, $2, $3, $4, $5,
		coalesce(nullif($6, ''), (select head from runs where head is not null order by started_at desc nulls last, starts desc limit 1), ''),
		$7, array(select distinct place from runs order by place), $8`,
		task.Issue, int64(task.Generation), task.Task, version, branch, head, task.Place.Started(), pulls)
	return err
}

func RemovedPlanTasks(ctx context.Context, tx pgx.Tx, issue string, generation uint64, ids []string) (map[string]RemovedPlanTask, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `with removed as (
		select distinct on (task) task, branch, head, started, run_steps, pull_requests
		from plan_task_removals where issue = $1 and generation <= $2 and task = any($3)
		order by task, generation desc, version desc
	), older as (
		select task, max(branch) as branch, array_agg(distinct place order by place) as run_steps
		from step_starts where issue = $1 and generation = $2 and task = any($3) and kind = 'step'
		group by task
	), prior as (
		select distinct t.task from issue_plans p cross join lateral unnest(p.added) t(task)
		where p.issue = $1 and p.generation = $2 and t.task = any($3)
	)
	select ids.task, coalesce(removed.branch, older.branch, ''), coalesce(removed.head, ''),
		coalesce(removed.started, false), coalesce(removed.run_steps, older.run_steps, '{}'),
		coalesce(removed.pull_requests, '{}')
	from (select task from removed union select task from older union select task from prior) ids
	left join removed using (task) left join older using (task)`, issue, int64(generation), ids)
	if err != nil {
		return nil, err
	}
	tasks := make(map[string]RemovedPlanTask)
	var id string
	var task RemovedPlanTask
	_, err = pgx.ForEachRow(rows, []any{&id, &task.Branch, &task.Head, &task.Started, &task.RunSteps, &task.PullRequests}, func() error {
		tasks[id] = task
		task = RemovedPlanTask{}
		return nil
	})
	return tasks, err
}

type ReaddedRef struct {
	Head   string `json:"head"`
	Start  string `json:"start"`
	Unread bool   `json:"unread,omitempty"`
}

func KeepReaddedRefs(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, refs map[string]ReaddedRef) error {
	_, err := tx.Exec(ctx, `update plan_tasks set readded_refs = $4::jsonb where issue = $1 and generation = $2 and task = $3`,
		issue, int64(generation), task, refs)
	return err
}

func ReaddedTaskRefs(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) (map[string]ReaddedRef, error) {
	var refs map[string]ReaddedRef
	err := tx.QueryRow(ctx, `select readded_refs from plan_tasks where issue = $1 and generation = $2 and task = $3`,
		issue, int64(generation), task).Scan(&refs)
	return refs, err
}

// UnverifiedReaddedTaskRefs lists the unread refs branch preparation still needs.
// Before a branch is assigned, the registration's provisional refs stand.
func (p *StoredPlan) UnverifiedReaddedTaskRefs(ctx context.Context, tx pgx.Tx) (map[string][]string, error) {
	issue := Issue{Key: p.Version.Issue}
	rows, err := tx.Query(ctx, `select t.task, ref.key
		from plan_tasks t cross join lateral jsonb_each(t.readded_refs) ref
		left join task_ref_starts s on s.allocation = t.branch_allocation and s.branch = ref.key
		where t.issue = $1 and t.generation = $2 and ref.value->'unread' = 'true'::jsonb
			and not coalesce(s.written, false)
		order by t.task, ref.key`, issue.Key, int64(p.Version.Generation))
	if err != nil {
		return nil, err
	}
	var task, ref string
	var pending map[string][]string
	_, err = pgx.ForEachRow(rows, []any{&task, &ref}, func() error {
		if branch, isJoin := strings.CutSuffix(ref, claim.JoinBranchSuffix); isJoin {
			if row, ok := p.TaskOf(task); ok && row.Branch != "" && row.Branch == branch {
				join, err := p.JoinOf(issue, row)
				if err != nil {
					return err
				}
				if !join.OnJoinBranch {
					return nil
				}
			}
		}
		if pending == nil {
			pending = make(map[string][]string)
		}
		pending[task] = append(pending[task], ref)
		return nil
	})
	return pending, err
}

// legacyStarted is PlanTask.unstarted negated, in SQL over the plan_tasks row named row.
func legacyStarted(row string) string {
	return row + `.state <> 'waiting' and (` + row + `.state <> 'stopped' or ` + row + `.running_kind <> '')`
}

func legacyTaskOwnsBare(row, bare string) string {
	return legacyStarted(row) + ` and not exists (select from plan_tasks other
		where other.issue = ` + row + `.issue and other.generation = ` + row + `.generation and other.task <> ` + row + `.task
			and (other.branch = ` + bare + ` or other.branch = '' and ` + legacyStarted("other") + `))`
}

func TaskBranchPreparing(ctx context.Context, tx pgx.Tx, task PlanTask) (bool, error) {
	if task.BranchAllocation == 0 || task.StepWait != StepWaitJoin {
		return false, nil
	}
	cp, err := TaskRefStart(ctx, tx, task.BranchAllocation, task.Branch)
	return !cp.Written, err
}

// The checkpoint belongs to one allocation, even if the task joins again.
type TaskRefCheckpoint struct {
	Head    string
	Checked bool
	Written bool
}

func TaskRefStart(ctx context.Context, tx pgx.Tx, allocation int64, branch string) (TaskRefCheckpoint, error) {
	var cp TaskRefCheckpoint
	err := tx.QueryRow(ctx, `select head, checked, written from task_ref_starts where allocation = $1 and branch = $2`,
		allocation, branch).Scan(&cp.Head, &cp.Checked, &cp.Written)
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskRefCheckpoint{}, nil
	}
	return cp, err
}

func KeepTaskRefStart(ctx context.Context, tx pgx.Tx, allocation int64, branch, head string) (TaskRefCheckpoint, error) {
	var cp TaskRefCheckpoint
	err := tx.QueryRow(ctx, `insert into task_ref_starts (allocation, branch, head) values ($1, $2, $3)
		on conflict do nothing returning head, checked, written`, allocation, branch, head).Scan(&cp.Head, &cp.Checked, &cp.Written)
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskRefStart(ctx, tx, allocation, branch)
	}
	return cp, err
}

// CheckTaskRefStart records that preparation reached the ref write with no old pull request open.
func CheckTaskRefStart(ctx context.Context, tx pgx.Tx, allocation int64, branch string) error {
	_, err := tx.Exec(ctx, `update task_ref_starts set checked = true where allocation = $1 and branch = $2 and not checked`, allocation, branch)
	return err
}

func FinishTaskRefStart(ctx context.Context, tx pgx.Tx, allocation int64, branch string) error {
	_, err := tx.Exec(ctx, `update task_ref_starts set written = true where allocation = $1 and branch = $2 and not written`, allocation, branch)
	return err
}

type TaskRefMerge struct {
	Branch        string
	JoinsNeed     bool
	FirstNeedHead string
}

// KeepTaskRefMerge records only a commit GitHub returned from the daemon's merge, not a ref read later.
func KeepTaskRefMerge(ctx context.Context, tx pgx.Tx, issue, sha string, merge TaskRefMerge) error {
	if !commitid.Valid(sha) {
		return fmt.Errorf("record merge on %s: %q is not a full commit id", merge.Branch, sha)
	}
	_, err := tx.Exec(ctx, `insert into task_ref_merges (sha, issue, branch, joins_need, first_need_head)
		values ($1, $2, $3, $4, $5) on conflict (sha) do nothing`, sha, issue, merge.Branch, merge.JoinsNeed, merge.FirstNeedHead)
	return err
}

func TaskRefMerges(ctx context.Context, tx pgx.Tx, issue string) (map[string]TaskRefMerge, error) {
	rows, err := tx.Query(ctx, `select sha, branch, joins_need, first_need_head from task_ref_merges where issue = $1`, issue)
	if err != nil {
		return nil, err
	}
	var sha string
	var merge TaskRefMerge
	merges := make(map[string]TaskRefMerge)
	_, err = pgx.ForEachRow(rows, []any{&sha, &merge.Branch, &merge.JoinsNeed, &merge.FirstNeedHead}, func() error {
		merges[sha] = merge
		return nil
	})
	return merges, err
}

// GitHub can reopen a closed pull request on a reused ref even if its original webhook was lost.
func RetireTaskRefPullRequests(ctx context.Context, tx pgx.Tx, issue, repo string, numbers []int) error {
	_, err := tx.Exec(ctx, `insert into cleared_pull_requests (issue, repo, number, cleared_at, retired_task)
		select $1, $2, number, now(), true from (select distinct unnest($3::integer[]) as number) retired
		on conflict (repo, number) do update set retired_task = true where not cleared_pull_requests.retired_task`, issue, repo, numbers)
	return err
}

type TaskRefPullNoticeKind string

const (
	TaskRefPullEarlierWork TaskRefPullNoticeKind = "earlier-work"
	TaskRefPullOpen        TaskRefPullNoticeKind = "open"
)

// TakeTaskRefPullNotices filters numbers in place. Enqueue the notice in the same transaction
// so a failed enqueue does not mark a pull request as named.
func TakeTaskRefPullNotices(ctx context.Context, s Store, tx pgx.Tx, issue string, generation uint64, repo string, kind TaskRefPullNoticeKind, numbers []int) ([]int, error) {
	repo = strings.ToLower(repo)
	fresh := numbers[:0]
	for _, number := range numbers {
		key := fmt.Sprintf("pull:%s:%d:%s:%d:%s", issue, generation, repo, number, kind)
		take, err := s.MarkProcessed(ctx, tx, "task-ref-kept", key)
		if err != nil {
			return nil, err
		}
		if take {
			fresh = append(fresh, number)
		}
	}
	return fresh, nil
}

// SetJoinResult writes what the end of a join of task of the plan of issue at generation found, in
// place of what the row held, in one write: needs, the needs whose merge into the branch the join
// of its needs is made on GitHub refused as a conflict (the task's branch, or its join branch where
// it has several needs), and unmerged, whether GitHub refused as a conflict the merge of the task's
// join branch into the task's own branch. Only the task's own work on its branch makes that second
// conflict, which a start again of the task meets, and its first step merges the join branch there
// by hand. Each end of a join (the workflow's taskJoined) writes both, so the newest join is the one
// its first step repairs. A task the plan does not hold is refused, naming it.
func (s *Postgres) SetJoinResult(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, needs []string, unmerged bool) error {
	describe := fmt.Sprintf("write the end of the join of task %s of %s at generation %d", task, issue, generation)
	if needs == nil {
		needs = []string{}
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set join_conflicts = $4, join_unmerged = $5 where issue = $1 and generation = $2 and task = $3`,
		issue, int64(generation), task, needs, unmerged)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

// HoldTask writes task of the plan of issue at generation held for reason, at the place it stands:
// "" for the failed claim of the agent at its running step, HoldEscalated where its owner escalated
// that hold, and HoldForChildren where the task waits before its retro for the issues beneath its
// issue. A held task takes the new reason, as the failed claim its owner escalates does, and keeps
// whether its hold's origin is unknown (PlanTask.HoldOriginUnknown): a new reason is no new hold. A
// running task holds no unknown origin, so the hold of one is from its place. The table refuses a
// hold for children of a task whose hold's origin is unknown (plan_tasks_hold_origin_unknown_check):
// that hold stands at the place of the task's retro or merge, never at no act. The reason of a
// stop is StopTask's, and any other reason, a task that is not running or held, and a task the plan
// does not hold are refused, naming it.
func (s *Postgres) HoldTask(ctx context.Context, tx pgx.Tx, task TaskID, reason HoldReason) error {
	describe := fmt.Sprintf("hold task %s of %s at generation %d for %q", task.id, task.issue, task.generation, reason)
	if task.zero() {
		return fmt.Errorf("%s: %w", describe, errNoTask)
	}
	switch reason {
	case "", HoldEscalated, HoldForChildren:
	case HoldTaskStopped:
		return fmt.Errorf("%s: a stop is StopTask's, which records why", describe)
	default:
		return fmt.Errorf("%s: a task is held for no such reason", describe)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set state = 'held', hold_reason = $4
		where issue = $1 and generation = $2 and task = $3 and state in ('running', 'held')`, task.issue, int64(task.generation), task.id, string(reason))
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that is running or held", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

// ReleaseTask writes the held task of the plan of issue at generation free of its hold, with no hold
// reason and no unknown origin of its hold (PlanTask.HoldOriginUnknown), at the place it stands: the
// end of its hold, which moves it nowhere. A task held at an act runs again there. A task held at no
// act, whose first act never went out, waits there for that act again (TaskWaiting), as a task never
// held does, and its first step starts as every first step does (workflow's StartFirstPhase,
// startReady): no act is no place a task runs at (StoredPlan.Running). A release recovers no origin
// of a hold whose origin is unknown; it ends that hold. A task that is not held, and a task the plan
// does not hold, are refused, naming it.
func (s *Postgres) ReleaseTask(ctx context.Context, tx pgx.Tx, task TaskID) error {
	describe := fmt.Sprintf("release task %s of %s at generation %d", task.id, task.issue, task.generation)
	if task.zero() {
		return fmt.Errorf("%s: %w", describe, errNoTask)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set state = case when running_kind = '' then 'waiting' else 'running' end,
		hold_reason = '', hold_origin_unknown = false
		where issue = $1 and generation = $2 and task = $3 and state = 'held'`, task.issue, int64(task.generation), task.id)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that is held", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

// WaitForJoin writes that the step at the place of the running task of the plan of issue at
// generation waits for the join of its task's needs (StepWaitJoin), since at, and answers the
// attempt of that join: the task's last attempt and one more, written in the same statement, so
// each write of the wait names a join of its own. The task_branch row that makes the join carries
// the attempt and the end of the join names it again (record.TaskBranch, intake.TaskJoined), so
// the row and the end of a join that a stop and a later start of the task replaced are told from
// the ones of the join that follows. Every move and every stop of the task ends the wait and keeps
// the attempt (MoveTask, StopTask); SetStepWait with StepWaitNone ends it where the join ends. A
// task that is not running and a task the plan does not hold are refused, naming it.
// The new attempt reads the plan's current attests list.
func (s *Postgres) WaitForJoin(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, at time.Time) (int, error) {
	describe := fmt.Sprintf("write that the step of task %s of %s at generation %d waits for its join", task, issue, generation)
	var attempt int
	err := tx.QueryRow(ctx, `update plan_tasks set step_wait = $4, step_wait_since = $5, join_attempt = join_attempt + 1, attempt_attests = null
		where issue = $1 and generation = $2 and task = $3 and state = 'running' returning join_attempt`,
		issue, int64(generation), task, string(StepWaitJoin), at).Scan(&attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("%s: the plan holds no such task that is running", describe)
	}
	if err != nil {
		return 0, fmt.Errorf("%s: %w", describe, err)
	}
	noteRecordWrite(ctx)
	return attempt, nil
}

// SetStepWait writes what the step at the place of the running task of the plan of issue at
// generation waits for, since at: StepWaitAgent with the moment its wait began, and StepWaitNone
// with a nil at, which ends a wait, the wait for a join (WaitForJoin) among them. A step that waits
// is one whose start was not delivered, which only a running task's place holds, and a later wait
// takes its own moment. A passed task waits only for the verifying of another task
// (StepWaitVerifying), and StepWaitNone ends that wait too; a running task waits for that verifying
// in place of its attestation. A held task that waited for a verifying gets its attestation wait
// back from the settle that finds none verifying (the core's releaseVerifying), which its hold keeps
// for its release (HoldTask, ReleaseTask), and is written no other wait. A wait with no moment, no
// wait with one, a wait of no kind (the wait for a join is WaitForJoin's, which counts its attempt),
// another wait of a passed or a held task, a wait of a task of another state and a task the plan
// does not hold are refused, naming it.
func (s *Postgres) SetStepWait(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, wait StepWait, at *time.Time) error {
	describe := fmt.Sprintf("write what the step of task %s of %s at generation %d waits for, %q", task, issue, generation, wait)
	switch {
	case wait != StepWaitNone && wait != StepWaitAgent && wait != StepWaitAttestation && wait != StepWaitVerifying:
		return fmt.Errorf("%s: a step waits for no such thing", describe)
	case (wait == StepWaitNone) != (at == nil):
		return fmt.Errorf("%s: a wait names the moment it began, and no wait names one", describe)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set step_wait = $4, step_wait_since = $5,
		agent_wait_effect = case when $6 then 0 else agent_wait_effect end
		where issue = $1 and generation = $2 and task = $3
		and (state = 'running' or state = 'passed' and $4 in ('', $7)
			or state = 'held' and step_wait = $7 and $4 = $8)`,
		issue, int64(generation), task, string(wait), at, wait == StepWaitNone, string(StepWaitVerifying), string(StepWaitAttestation))
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that is running", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

// KeepWaitedStart writes start as what the start of the step at the place of the running task of
// the plan of issue at generation kept for after the wait of that step for its join or its agent
// (PlanTask.WaitedStart), in place of what the row kept: the workflow's Engine.start writes it in
// the transaction that finds the step waiting, after its wait (WaitForJoin, SetStepWait), so the
// start after the wait raises the entry and tells the task that start would have. Every move and
// every stop of the task clears it (MoveTask, StopTask), and a carry that carries its run copies it
// (CarryPlan). A task that is not running, whose step waits for neither, or that the plan does not
// hold is refused, naming it.
func (s *Postgres) KeepWaitedStart(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, start WaitedStart) error {
	describe := fmt.Sprintf("keep the start of the step of task %s of %s at generation %d for after its wait", task, issue, generation)
	tag, err := tx.Exec(ctx, `update plan_tasks set step_wait_from = $4, start_report = $5, start_reason = $6, start_task = $7, start_moved_back = $8,
		start_readmission = $9, start_pull_known = $10, start_pull_repo = $11, start_pull_number = $12, start_first = $13, agent_wait_effect = $18,
		start_fresh = $19, start_after_sign_off = $20
		where issue = $1 and generation = $2 and task = $3 and state = $14 and step_wait in ($15, $16, $17)`,
		issue, int64(generation), task, string(start.StepWaitFrom), start.StartReport, start.StartReason, start.StartTask, start.StartMovedBack,
		readmissionColumn(start.Readmission), start.StartPull.Known, start.StartPull.Repo, start.StartPull.Number, start.StartFirst,
		string(TaskRunning), string(StepWaitJoin), string(StepWaitAgent), string(StepWaitAttestation), start.AgentWaitEffect, start.StartFresh,
		start.AfterSignOff)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that is running with a step that waits for its join or its agent", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

// SetMergerOwed writes entry as the entry of the merger's run whose completion the taken merge of
// task of the plan of issue at generation owes (PlanTask.MergerOwedEntry, 0 for none), and answers
// whether any task of that generation still owes one, which the caller keeps as
// Issue.MergerCompletionOwed. A run with no plan rows holds no task row: nothing is written, and the
// answer is entry's alone, its one task's.
func (s *Postgres) SetMergerOwed(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, entry int64) (bool, error) {
	describe := fmt.Sprintf("write the merger's completion task %s of %s at generation %d owes", task, issue, generation)
	if entry < 0 {
		return false, fmt.Errorf("%s: entry %d names no run", describe, entry)
	}
	if _, err := tx.Exec(ctx, `update plan_tasks set merger_owed_entry = $4 where issue = $1 and generation = $2 and task = $3`,
		issue, int64(generation), task, entry); err != nil {
		return false, fmt.Errorf("%s: %w", describe, err)
	}
	var owed bool
	if err := tx.QueryRow(ctx, `select $4::bigint > 0 or exists (select 1 from plan_tasks
		where issue = $1 and generation = $2 and task <> $3 and merger_owed_entry > 0)`,
		issue, int64(generation), task, entry).Scan(&owed); err != nil {
		return false, fmt.Errorf("%s: %w", describe, err)
	}
	noteRecordWrite(ctx)
	return owed, nil
}

// KeepStartAtNoAct writes reason and r as what the next start of task of the plan of issue at
// generation names (PlanTask.WaitedStart.StartReason and Readmission), where the task waits at no
// act: a restart waiting for unfinished needs keeps its reason, and a person's todo on a held root
// keeps that re-admission for a stopped task waiting for its first step or its needs (workflow's
// waitAtNoAct). Admission or a need's completion makes that start on a later fact (workflow's
// startReady), which reads both before the task's arrival clears them (MoveTask). It writes both
// whatever they hold, the empty reason and a nil r included; workflow's waitAtNoAct calls it only
// where one of them holds something. A task that is not waiting at no act, or that the plan does
// not hold, is refused, naming it.
func (s *Postgres) KeepStartAtNoAct(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, reason string, r *Readmission) error {
	describe := fmt.Sprintf("keep the next start of task %s of %s at generation %d at no act", task, issue, generation)
	tag, err := tx.Exec(ctx, `update plan_tasks set start_reason = $4, start_readmission = $5
		where issue = $1 and generation = $2 and task = $3 and state = 'waiting' and running_kind = ''`,
		issue, int64(generation), task, reason, readmissionColumn(r))
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that waits at no act", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

// ReportJoinedStep writes the report of the step at place, a step of the join at the place of the
// running task of the plan of issue at generation, as taken (PlanTask.JoinReported), so that step
// is no running step any longer, and returnTo, the step a failed report named as the one its task
// returns to (0 for none), as the join's return where it is earlier than the one it kept
// (PlanTask.JoinReturnTo). A place taken twice is kept once. A place below 1, a step to return to
// below 0, and a task that is not running or not in the plan are refused.
func (s *Postgres) ReportJoinedStep(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, place, returnTo int) error {
	describe := fmt.Sprintf("take the report of step %d of task %s of %s at generation %d", place, task, issue, generation)
	if place < 1 || returnTo < 0 {
		return fmt.Errorf("%s: step %d returning to %d names no step of a task", describe, place, returnTo)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set
		join_reported = case when $4 = any(join_reported) then join_reported else array_append(join_reported, $4) end,
		join_return_to = case when $5 > 0 and (join_return_to = 0 or $5 < join_return_to) then $5 else join_return_to end
		where issue = $1 and generation = $2 and task = $3 and state = 'running'`, issue, int64(generation), task, place, returnTo)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that is running", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

// RetractJoinedReport takes back the report of the step at place, a step of the join at the place
// of the running task of the plan of issue at generation (PlanTask.JoinReported), so that step runs
// again, and writes returnTo, the step the join returns to (0 for none), in place of the one it
// kept (PlanTask.JoinReturnTo): the caller decides whether the target a report named still holds,
// as the workflow's startJoinedAgain keeps the current-head tester's and drops a stale tester's. A
// place whose report the join has not taken stays untaken. A place below 1, a step to return to
// below 0, and a task that is not running or not in the plan are refused.
func (s *Postgres) RetractJoinedReport(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, place, returnTo int) error {
	describe := fmt.Sprintf("take back the report of step %d of task %s of %s at generation %d", place, task, issue, generation)
	if place < 1 || returnTo < 0 {
		return fmt.Errorf("%s: step %d returning to %d names no step of a task", describe, place, returnTo)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set
		join_reported = array_remove(join_reported, $4), join_return_to = $5
		where issue = $1 and generation = $2 and task = $3 and state = 'running'`, issue, int64(generation), task, place, returnTo)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that is running", describe)
	}
	noteRecordWrite(ctx)
	return nil
}
