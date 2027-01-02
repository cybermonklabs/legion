package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

var ErrTaskCustodyChanged = errors.New("the saved task take or launch no longer matches")

type SavedTaskTake struct {
	Issue             string
	Task              string
	TeamRun           string
	RequestID         string
	ReadinessRevision int64
	Attempt           string
	TakeBasis         string
	ReturnBasis       string
}

func (s *Store) TaskTeamRun(ctx context.Context, issue string) (string, error) {
	return ReadOnly(ctx, s.pool, "read the issue’s task team", func(ctx context.Context, tx pgx.Tx) (string, error) {
		var team string
		err := tx.QueryRow(ctx, `select team_run::text from task_issue_custody where issue = $1`, issue).Scan(&team)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return team, err
	})
}

// IssueStopSource reads the source of the stop that holds this issue's local work (record.Issue.StoppedBy).
func (s *Store) IssueStopSource(ctx context.Context, issue string) (string, error) {
	return ReadIssueStopSource(ctx, s.pool, issue)
}

// ReadIssueStopSource reads the source without acquiring a tree lock.
func ReadIssueStopSource(ctx context.Context, pool TxPool, issue string) (string, error) {
	return ReadOnly(ctx, pool, "read the source of the issue stop", func(ctx context.Context, tx pgx.Tx) (string, error) {
		var source string
		err := tx.QueryRow(ctx, `select stopped_by from issues where key = $1`, issue).Scan(&source)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return source, err
	})
}

// IssueReadmission reads the re-admission that began the issue's current run, a person's move of it or of its
// tree's root back to todo (record.Issue.Readmitted). It reads none for a run no re-admission began, and for
// an issue the store does not hold.
func (s *Store) IssueReadmission(ctx context.Context, issue string) (supervise.Readmission, error) {
	return ReadOnly(ctx, s.pool, "read the re-admission of the issue's run", func(ctx context.Context, tx pgx.Tx) (supervise.Readmission, error) {
		var seq int64
		err := tx.QueryRow(ctx, `select readmitted_seq from issues
			where key = $1 and readmitted_generation <> 0 and readmitted_generation = generation`, issue).Scan(&seq)
		if errors.Is(err, pgx.ErrNoRows) {
			return supervise.Readmission{}, nil
		}
		if err != nil {
			return supervise.Readmission{}, err
		}
		return supervise.Readmission{Issue: issue, Seq: seq}, nil
	})
}

func (s *Store) HeldTaskIssues(ctx context.Context, project string) ([]string, error) {
	return ReadOnly(ctx, s.pool, "read the project’s task custody roster", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, `select c.issue from task_issue_custody c
			where split_part(c.issue, '-', 1) = upper($1) order by c.issue`, project)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
}

func (s *Store) EnsureAdmittedTaskTeamRun(ctx context.Context, project, issue string) (string, error) {
	var run string
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into task_issue_custody (issue)
			select i.key from issues i join slots s on s.issue = i.key where i.key = $1 and i.project = $2
			and i.stopped_by = '' and i.status in ('in_progress', 'testing', 'needs_review', 'retro') on conflict (issue) do nothing`, issue, project); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select team_run::text from task_issue_custody where issue = $1`, issue).Scan(&run)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return run, err
}

func (s *Store) OutsideTaskSources(ctx context.Context, team string) ([]string, error) {
	return ReadOnly(pg.WithFirst(ctx), s.pool, "read outside task custody for a lifecycle release", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, `select r.issue from task_take_requests r
			join task_issue_custody c on c.team_run = r.team_run
			where c.issue = $1 and r.issue <> c.issue and not r.refused
			union select l.issue from task_agent_launches l
			join task_issue_custody c on c.team_run = l.team_run
			where c.issue = $1 and l.issue <> c.issue
			union select g.issue from task_outside_grants g
			join task_issue_custody c on c.team_run = g.team_run
			where c.issue = $1 and g.release_id is null`, team)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
}

type OutsideTaskGrant struct {
	Issue   string `json:"issue"`
	Task    string `json:"task_key"`
	Attempt string `json:"attempt"`
	TeamRun string `json:"team_run"`
	Team    string `json:"team_issue"`
}

func (s *Store) RememberOutsideTaskGrants(ctx context.Context, grants []OutsideTaskGrant) error {
	if len(grants) == 0 {
		return nil
	}
	data, err := json.Marshal(grants)
	if err != nil {
		return err
	}
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into task_outside_grants (team_run, issue, task_key, attempt)
			select c.team_run, g.issue, g.task_key, g.attempt::uuid
			from jsonb_to_recordset($1::jsonb) as g(issue text, task_key text, attempt text, team_run text, team_issue text)
			join task_issue_custody c on c.issue = g.team_issue and c.team_run::text = g.team_run
			where g.issue <> c.issue
			order by c.team_run, g.issue, g.task_key, g.attempt
			on conflict do nothing`, string(data))
		return err
	})
}

func (s *Store) RecordOutsideTaskRelease(ctx context.Context, grant OutsideTaskGrant, releaseID string) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return RecordOutsideTaskReleaseIn(ctx, tx, grant, releaseID)
	})
}

// RecordOutsideTaskReleaseIn is RecordOutsideTaskRelease inside the caller's transaction.
func RecordOutsideTaskReleaseIn(ctx context.Context, tx pgx.Tx, grant OutsideTaskGrant, releaseID string) error {
	tag, err := tx.Exec(ctx, `insert into task_outside_grants as g (team_run, issue, task_key, attempt, release_id)
		select c.team_run, $1, $2, $3::uuid, $4::uuid from task_issue_custody c
		where c.issue = $5 and c.team_run = $6::uuid and c.issue <> $1
		on conflict (team_run, issue, task_key, attempt) do update set release_id = excluded.release_id
		where g.release_id is null or g.release_id = excluded.release_id`,
		grant.Issue, grant.Task, grant.Attempt, releaseID, grant.Team, grant.TeamRun)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrTaskCustodyChanged
	}
	return err
}

// OutsideTaskReleased reports whether the team recorded the release of the outside grant under releaseID.
func (s *Store) OutsideTaskReleased(ctx context.Context, grant OutsideTaskGrant, releaseID string) (bool, error) {
	return ReadOnly(pg.WithFirst(ctx), s.pool, "read whether an outside grant's release is recorded", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var released bool
		err := tx.QueryRow(ctx, `select exists (select 1 from task_outside_grants g join task_issue_custody c on c.team_run = g.team_run
			where c.issue = $1 and g.team_run = $2::uuid and g.issue = $3 and g.task_key = $4 and g.attempt = $5::uuid and g.release_id = $6::uuid)`,
			grant.Team, grant.TeamRun, grant.Issue, grant.Task, grant.Attempt, releaseID).Scan(&released)
		return released, err
	})
}

func (s *Store) UnreleasedOutsideTaskSources(ctx context.Context, team, run string) ([]string, error) {
	return ReadOnly(pg.WithFirst(ctx), s.pool, "read outside grants that still need release evidence", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, `select distinct candidate.issue from (
			select issue, task_key, attempt from task_take_requests where team_run = $2::uuid and issue <> $1 and not refused
			union all
			select issue, task_key, attempt from task_agent_launches where team_run = $2::uuid and issue <> $1
			union all
			select issue, task_key, attempt from task_outside_grants where team_run = $2::uuid and release_id is null
		) candidate where not exists (
			select 1 from task_outside_grants g where g.team_run = $2::uuid and g.issue = candidate.issue
			and g.task_key = candidate.task_key and g.attempt = candidate.attempt and g.release_id is not null
		) order by candidate.issue`, team, run)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
}

// OutsideTaskReceived reports whether the daemon knows the take of the grant: it sent that take itself,
// it recorded the take that the team's architect made in Dispatch, or it has started the task.
func (s *Store) OutsideTaskReceived(ctx context.Context, grant OutsideTaskGrant) (bool, error) {
	return ReadOnly(ctx, s.pool, "read whether an outside take is recorded", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var received bool
		err := tx.QueryRow(ctx, `select exists (select 1 from task_take_requests
				where issue = $1 and task_key = $2 and team_run = $3::uuid and not refused and (attempt is null or attempt = $4::uuid))
			or exists (select 1 from task_agent_launches
				where issue = $1 and task_key = $2 and team_run = $3::uuid and attempt = $4::uuid)`,
			grant.Issue, grant.Task, grant.TeamRun, grant.Attempt).Scan(&received)
		return received, err
	})
}

// ReceiveOutsideTask records a take that the team's architect made in Dispatch like one the daemon
// made, so that the team keeps its slot until the task's first launch. A second call for the same
// attempt records nothing more.
func (s *Store) ReceiveOutsideTask(ctx context.Context, grant OutsideTaskGrant, revision int64) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return ReceiveOutsideTaskIn(ctx, tx, grant, revision)
	})
}

// ReceiveOutsideTaskIn is ReceiveOutsideTask in the caller's transaction.
func ReceiveOutsideTaskIn(ctx context.Context, tx pgx.Tx, grant OutsideTaskGrant, revision int64) error {
	err := tx.QueryRow(ctx, `select team_run::text from task_issue_custody
		where issue = $1 and team_run = $2::uuid and issue <> $3 for update`, grant.Team, grant.TeamRun, grant.Issue).Scan(new(string))
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrTaskCustodyChanged
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `insert into task_take_requests
		(issue, task_key, team_run, readiness_revision, attempt, reserved_outbox_row)
		select $1, $2, $3::uuid, greatest($4::bigint, 1), $5::uuid, nextval(pg_get_serial_sequence('outbox', 'id')::regclass)
		where not exists (select 1 from task_take_requests
			where issue = $1 and task_key = $2 and team_run = $3::uuid and attempt = $5::uuid and not refused)`,
		grant.Issue, grant.Task, grant.TeamRun, revision, grant.Attempt)
	return err
}

const beforeFirstTaskReservation = `not exists (
	select 1 from task_agent_launches l
	where l.issue = r.issue and l.task_key = r.task_key and l.team_run = r.team_run and l.attempt = r.attempt)`

func (s *Store) RecordedOutsideTakesBeforeLaunch(ctx context.Context, issue, team string) ([]SavedTaskTake, error) {
	return ReadOnly(pg.WithFirst(ctx), s.pool, "read recorded outside takes before their first reservation", func(ctx context.Context, tx pgx.Tx) ([]SavedTaskTake, error) {
		rows, err := tx.Query(ctx, `select r.issue, r.task_key, r.team_run::text, r.request_id::text, r.readiness_revision, r.attempt::text
			from task_take_requests r join task_issue_custody c on c.team_run = r.team_run
			where c.issue = $1 and c.team_run::text = $2 and r.issue <> c.issue
			  and r.attempt is not null and not r.refused and `+beforeFirstTaskReservation+`
			order by r.issue, r.task_key, r.request_id`, issue, team)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SavedTaskTake, error) {
			var take SavedTaskTake
			err := row.Scan(&take.Issue, &take.Task, &take.TeamRun, &take.RequestID, &take.ReadinessRevision, &take.Attempt)
			return take, err
		})
	})
}

func TaskWaitReleaseAllowed(ctx context.Context, tx pgx.Tx, issue string, clearedRequests []string) (bool, error) {
	var locked bool
	if err := tx.QueryRow(ctx, `select exists (
		select 1 from task_issue_custody where issue = $1 for update skip locked
	)`, issue).Scan(&locked); err != nil || !locked {
		return false, err
	}
	var active bool
	err := tx.QueryRow(ctx, `select exists (
		select 1 from task_issue_custody team join task_take_requests r on r.team_run = team.team_run
		where team.issue = $1 and not r.refused and (r.attempt is null or
			(r.issue <> team.issue and `+beforeFirstTaskReservation+`
			 and r.request_id::text <> all(coalesce($2::text[], '{}'::text[]))))
		union all
		select 1 from task_issue_custody team join task_agent_launches l on l.team_run = team.team_run
		left join claims c on c.token = l.claim_token and c.issue = team.issue
		where team.issue = $1 and l.ended_at is null and (l.process_generation = 0 or (
			c.generation = l.process_generation and c.process_ended_generation is distinct from c.generation
			and c.state in ('queued', 'launch_uncertain', 'launching', 'shim_connected', 'registered', 'ready', 'working')))
	)`, issue, clearedRequests).Scan(&active)
	return !active, err
}

func (s *Store) PendingTaskTake(ctx context.Context, issue, task string) (SavedTaskTake, bool, error) {
	saved, err := ReadOnly(ctx, s.pool, "read the pending task take", func(ctx context.Context, tx pgx.Tx) (SavedTaskTake, error) {
		saved := SavedTaskTake{Issue: issue, Task: task}
		err := tx.QueryRow(ctx, `select c.team_run::text, r.request_id::text, r.readiness_revision,
			coalesce(r.take_basis::text, ''), coalesce(r.return_basis::text, '')
			from task_take_requests r join task_issue_custody c on c.team_run = r.team_run
			where c.issue = $1 and r.issue = $1 and r.task_key = $2 and r.attempt is null and not r.refused`,
			issue, task).Scan(&saved.TeamRun, &saved.RequestID, &saved.ReadinessRevision, &saved.TakeBasis, &saved.ReturnBasis)
		if errors.Is(err, pgx.ErrNoRows) {
			return SavedTaskTake{}, nil
		}
		return saved, err
	})
	return saved, saved.RequestID != "", err
}

func (s *Store) ReserveTaskTake(ctx context.Context, issue, task string, revision int64) (SavedTaskTake, error) {
	return s.ReserveTaskTakeWithBasis(ctx, issue, task, revision, "")
}

func (s *Store) ReserveTaskTakeWithBasis(ctx context.Context, issue, task string, revision int64, basis string) (SavedTaskTake, error) {
	return s.reserveTaskTake(ctx, issue, "", issue, task, revision, basis, "")
}

func (s *Store) ReserveOutsideTaskTake(ctx context.Context, teamIssue, teamRun, issue, task string, revision int64, basis string) (SavedTaskTake, error) {
	if teamIssue == issue || teamRun == "" || basis == "" {
		return SavedTaskTake{}, ErrTaskCustodyChanged
	}
	return s.reserveTaskTake(ctx, teamIssue, teamRun, issue, task, revision, basis, "")
}

// ReserveTaskReturn saves grouped evidence alongside the ordinary Take basis.
func (s *Store) ReserveTaskReturn(ctx context.Context, teamIssue, teamRun, issue, task string, revision int64, basis, evidence string) (SavedTaskTake, error) {
	return s.reserveTaskTake(ctx, teamIssue, teamRun, issue, task, revision, basis, evidence)
}

func (s *Store) reserveTaskTake(ctx context.Context, teamIssue, teamRun, issue, task string, revision int64, basis, evidence string) (SavedTaskTake, error) {
	saved := SavedTaskTake{Issue: issue, Task: task}
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if teamIssue == issue {
			if _, err := tx.Exec(ctx, `insert into task_issue_custody (issue) values ($1) on conflict (issue) do nothing`, issue); err != nil {
				return err
			}
		}
		err := tx.QueryRow(ctx, `select team_run::text from task_issue_custody where issue = $1 for update`, teamIssue).Scan(&saved.TeamRun)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && teamRun != "" && saved.TeamRun != teamRun {
			return ErrTaskCustodyChanged
		}
		if err != nil {
			return err
		}
		// Keep an unanswered request intact even when the caller has read newer inputs.
		// Once answered, only that exact readiness and input basis can reuse its receipt.
		var refused bool
		err = tx.QueryRow(ctx, `select request_id::text, readiness_revision, coalesce(attempt::text, ''),
			coalesce(take_basis::text, ''), coalesce(return_basis::text, ''), refused
			from task_take_requests where issue = $1 and task_key = $2 and team_run = $3::uuid
			  and (attempt is null and not refused or readiness_revision = $4
			       and return_basis is not distinct from nullif($6, '')::jsonb
			       and ($6 <> '' or coalesce(take_basis, 'null'::jsonb) = coalesce(nullif($5, '')::jsonb, 'null'::jsonb)))
			order by (attempt is null and not refused) desc limit 1`, issue, task, saved.TeamRun, revision, basis, evidence).
			Scan(&saved.RequestID, &saved.ReadinessRevision, &saved.Attempt, &saved.TakeBasis, &saved.ReturnBasis, &refused)
		if refused {
			return ErrTaskCustodyChanged
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return tx.QueryRow(ctx, `insert into task_take_requests
			(issue, task_key, team_run, readiness_revision, take_basis, return_basis, reserved_outbox_row)
			values ($1, $2, $3::uuid, $4, nullif($5, '')::jsonb, nullif($6, '')::jsonb, nextval(pg_get_serial_sequence('outbox', 'id')::regclass))
			returning request_id::text, readiness_revision, coalesce(take_basis::text, ''), coalesce(return_basis::text, '')`,
			issue, task, saved.TeamRun, revision, basis, evidence).
			Scan(&saved.RequestID, &saved.ReadinessRevision, &saved.TakeBasis, &saved.ReturnBasis)
	})
	return saved, err
}

// TaskTakePosition returns the position reserved before asking Dispatch for this attempt.
// Zero means the store has no position for the attempt.
func (s *Store) TaskTakePosition(ctx context.Context, issue, task, team, attempt string) (int64, error) {
	return ReadOnly(ctx, s.pool, "read the task take's outbox position", func(ctx context.Context, tx pgx.Tx) (int64, error) {
		var position int64
		err := tx.QueryRow(ctx, `select coalesce(min(coalesce(reserved_outbox_row, 0)), 0) from task_take_requests
			where issue = $1 and task_key = $2 and team_run = $3::uuid and attempt = $4::uuid and not refused`,
			issue, task, team, attempt).Scan(&position)
		return position, err
	})
}

type TaskTeam struct {
	Tree      string
	Status    string
	StoppedBy string
	Admitted  bool
}

func ReadTaskTeam(ctx context.Context, pool *Pool, project, issue, run string) (TaskTeam, error) {
	return ReadOnly(pg.WithFirst(ctx), pool, "read the executing task team", func(ctx context.Context, tx pgx.Tx) (TaskTeam, error) {
		var team TaskTeam
		err := tx.QueryRow(ctx, `select i.tree, i.status, i.stopped_by,
			i.stopped_by = '' and i.status in ('in_progress', 'testing', 'needs_review', 'retro') and exists (select 1 from slots where issue = i.key)
			from task_issue_custody c join issues i on i.key = c.issue
			where i.project = $1 and i.key = $2 and c.team_run::text = $3`,
			project, issue, run).Scan(&team.Tree, &team.Status, &team.StoppedBy, &team.Admitted)
		if errors.Is(err, pgx.ErrNoRows) {
			return TaskTeam{}, nil
		}
		return team, err
	})
}

func ReadIssueTree(ctx context.Context, pool *Pool, project, issue string) (string, error) {
	return ReadOnly(pg.WithFirst(ctx), pool, "read the tree of a task's issue", func(ctx context.Context, tx pgx.Tx) (string, error) {
		var tree string
		err := tx.QueryRow(ctx, `select tree from issues where project = $1 and key = $2`, project, issue).Scan(&tree)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return tree, err
	})
}

type OutstandingOutsideTask struct {
	Source string
	Team   string
}

func OutstandingOutsideTasks(ctx context.Context, pool *Pool, project, source string) ([]OutstandingOutsideTask, error) {
	return ReadOnly(pg.WithFirst(ctx), pool, "read outside task sources with pending takes or processes", func(ctx context.Context, tx pgx.Tx) ([]OutstandingOutsideTask, error) {
		rows, err := tx.Query(ctx, `select distinct r.issue, c.issue from task_take_requests r
			join task_issue_custody c on c.team_run = r.team_run join issues i on i.key = c.issue
			where r.attempt is null and not r.refused and r.issue <> c.issue
			  and i.project = $1 and ($2 = '' or r.issue = $2)
			union
			select l.issue, c.issue from task_agent_launches l
			join task_issue_custody c on c.team_run = l.team_run
			where l.ended_at is null and l.issue <> c.issue
			  and split_part(c.issue, '-', 1) = upper($1) and ($2 = '' or l.issue = $2)`, project, source)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var pending []OutstandingOutsideTask
		for rows.Next() {
			var task OutstandingOutsideTask
			if err := rows.Scan(&task.Source, &task.Team); err != nil {
				return nil, err
			}
			pending = append(pending, task)
		}
		return pending, rows.Err()
	})
}

func (s *Store) RecordTaskTake(ctx context.Context, saved SavedTaskTake, attempt string) error {
	if attempt == "" {
		return fmt.Errorf("record task take: missing Dispatch attempt")
	}
	return s.settleTaskTake(ctx, saved, attempt, false)
}

func (s *Store) RefuseTaskTake(ctx context.Context, saved SavedTaskTake) error {
	return s.settleTaskTake(ctx, saved, "", true)
}

func (s *Store) settleTaskTake(ctx context.Context, saved SavedTaskTake, attempt string, refused bool) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_take_requests r set attempt = nullif($6, '')::uuid, refused = $7
			where r.issue = $1 and r.task_key = $2 and r.team_run = $3::uuid and r.request_id = $4::uuid and r.readiness_revision = $5
			  and (r.attempt is null and not r.refused or coalesce(r.attempt::text, '') = $6 and r.refused = $7)`,
			saved.Issue, saved.Task, saved.TeamRun, saved.RequestID, saved.ReadinessRevision, attempt, refused)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}

type SavedTaskLaunch struct {
	claim.TaskLaunch
	claim.TaskLaunchProof
	Claim             claim.Token
	Session           string
	ProcessGeneration uint64
	ProcessLocator    *runtime.Locator
	PreparedPod       *runtime.Locator
	EndedAt           *time.Time
	ExecutionEndedAt  *time.Time
	ScopeEnd          *report.TaskScopeEnd
	RecoveryNotice    string
	Settled           bool
	ExecutionModel    *string
	SandboxWorktree   string
}

const taskLaunchColumns = `l.issue, l.task_key, l.attempt::text, l.launch, l.team_run::text, l.binding_id::text,
	l.claim_token, l.session, l.process_generation, l.process_locator, l.ended_at, l.execution_ended_at, l.scope_end, l.recovery_notice, l.settled, l.prepared_pod, l.sandbox_worktree`

const taskLaunchRows = `select ` + taskLaunchColumns + ` from task_agent_launches l `

func readTaskLaunch(row pgx.Row) (SavedTaskLaunch, error) {
	var l SavedTaskLaunch
	err := row.Scan(&l.Issue, &l.Task, &l.Attempt, &l.Launch, &l.TeamRun, &l.BindingID, &l.Claim,
		&l.Session, &l.ProcessGeneration, &l.ProcessLocator, &l.EndedAt, &l.ExecutionEndedAt, &l.ScopeEnd, &l.RecoveryNotice, &l.Settled, &l.PreparedPod, &l.SandboxWorktree)
	if errors.Is(err, pgx.ErrNoRows) {
		return SavedTaskLaunch{}, nil
	}
	return l, err
}

func (s *Store) LatestTaskLaunch(ctx context.Context, issue, task, attempt string) (SavedTaskLaunch, bool, error) {
	return LatestTaskLaunch(ctx, s.pool, issue, task, attempt)
}

// LatestTaskLaunch reads the launch an outbox row can address for the named attempt.
func LatestTaskLaunch(ctx context.Context, pool *Pool, issue, task, attempt string) (SavedTaskLaunch, bool, error) {
	launch, err := ReadOnly(ctx, pool, "read the latest task launch", func(ctx context.Context, tx pgx.Tx) (SavedTaskLaunch, error) {
		return readLatestTaskLaunch(ctx, tx, issue, task, attempt)
	})
	return launch, launch.BindingID != "", err
}

// FirstSandboxTaskWorktree returns the checkout from the attempt's first recorded Sandbox
// process or retained legacy session. Nil means no such record, and an empty name means the shared issue copy.
func (s *Store) FirstSandboxTaskWorktree(ctx context.Context, launch claim.TaskLaunch) (*string, error) {
	return ReadOnly(ctx, s.pool, "read the task attempt's first Sandbox checkout", func(ctx context.Context, tx pgx.Tx) (*string, error) {
		var name string
		err := tx.QueryRow(ctx, `select l.sandbox_worktree from task_agent_launches l
			where l.issue = $1 and l.task_key = $2 and l.attempt = $3::uuid
			  and (l.process_locator is null and l.session <> '' or
			       l.process_locator->>'runtime' = 'sandbox' and exists (select 1 from claim_launches c
			           where c.claim = l.claim_token and c.generation = l.process_generation))
			order by l.launch limit 1`, launch.Issue, launch.Task, launch.Attempt).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return &name, err
	})
}

func readLatestTaskLaunch(ctx context.Context, tx pgx.Tx, issue, task, attempt string) (SavedTaskLaunch, error) {
	return readTaskLaunch(tx.QueryRow(ctx, taskLaunchRows+`where l.issue = $1 and l.task_key = $2 and l.attempt = $3::uuid
		order by l.launch desc limit 1`, issue, task, attempt))
}

// TaskLaunchCanReleaseNotice locks the addressed launch until the outbox settles its notice.
// The notice can move when the process ended or the launch retired and another launch took its process.
func TaskLaunchCanReleaseNotice(ctx context.Context, tx pgx.Tx, sent SavedTaskLaunch) (bool, error) {
	var released bool
	err := tx.QueryRow(ctx, `select sent.execution_ended_at is not null or
		(sent.ended_at is not null and sent.process_generation > 0 and exists (
			select 1 from task_agent_launches successor
			where successor.claim_token = sent.claim_token
			  and successor.process_generation = sent.process_generation
			  and successor.process_locator = sent.process_locator
			  and successor.session <> sent.session
			  and (successor.ended_at is null or
				(successor.issue = sent.issue and successor.attempt = sent.attempt and successor.launch > sent.launch))
		))
		from task_agent_launches sent
		where sent.issue = $1 and sent.task_key = $2 and sent.attempt = $3::uuid and sent.launch = $4
		  and sent.binding_id = $5::uuid and sent.session = $6 for update of sent`,
		sent.Issue, sent.Task, sent.Attempt, sent.Launch, sent.BindingID, sent.Session).Scan(&released)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return released, err
}

// ReportedTaskNoticeEnded checks the launches of the exact role and session the notice targeted.
func ReportedTaskNoticeEnded(ctx context.Context, tx pgx.Tx, issue string, role claim.Token, session string, reported []string, requireExecutionEnd bool) (bool, error) {
	var ended bool
	err := tx.QueryRow(ctx, `select coalesce(bool_or(attempt::text = any($4::text[]))
		and bool_and(execution_ended_at is not null or (not $5 and ended_at is not null)), false)
		from task_agent_launches where issue = $1 and claim_token = $2 and session = $3`,
		issue, role, session, reported, requireExecutionEnd).Scan(&ended)
	return ended, err
}

func (s *Store) TaskLaunches(ctx context.Context, issue, task string) ([]SavedTaskLaunch, error) {
	return taskLaunchList(ctx, s.pool, `where l.issue = $1 and l.task_key = $2`, issue, task)
}

// OwedTurnLaunches reads the launches of the issue's tasks that name the process of a turn that their agent still owes.
func (s *Store) OwedTurnLaunches(ctx context.Context, issue string, tasks []string) ([]SavedTaskLaunch, error) {
	return taskLaunchList(ctx, s.pool, `where l.issue = $1 and l.task_key = any($2) and exists (select 1 from claims c
		where c.token = l.claim_token and (c.session_run->>'owedTurnGeneration')::bigint = l.process_generation)`, issue, tasks)
}

// PodPlaceLaunches reads the issue's launches whose claim has the name of a free place of its pod (claim.PodPlace),
// the newest launch of each claim first.
func (s *Store) PodPlaceLaunches(ctx context.Context, issue string) ([]SavedTaskLaunch, error) {
	return taskLaunchList(ctx, s.pool, `where l.issue = $1 and l.claim_token ~ '-place-[1-9][0-9]*$'
		order by l.claim_token, l.ended_at is null and l.process_generation = 0 desc, l.process_generation desc, l.attempt, l.launch desc`, issue)
}

func (s *Store) ActiveTaskLaunches(ctx context.Context, issue string) ([]SavedTaskLaunch, error) {
	return taskLaunchList(ctx, s.pool, `where l.issue = $1 and l.ended_at is null`, issue)
}

// EndedSessionlessTaskLaunches reads the launches of issue's own team that ended here before any session
// registered and whose end this daemon has not sent to Dispatch.
func (s *Store) EndedSessionlessTaskLaunches(ctx context.Context, issue string) ([]SavedTaskLaunch, error) {
	return taskLaunchList(ctx, s.pool, `join task_issue_custody t on t.team_run = l.team_run and t.issue = l.issue
		where l.issue = $1 and l.session = '' and l.ended_at is not null and l.execution_ended_at is null
		order by l.attempt, l.launch`, issue)
}

// RecordSessionlessTaskExecutionEnd sends Dispatch, once, the local end of a launch of issue's own team that
// ended before any session registered.
func (s *Store) RecordSessionlessTaskExecutionEnd(ctx context.Context, saved SavedTaskLaunch) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var ended time.Time
		err := tx.QueryRow(ctx, `update task_agent_launches l set execution_ended_at = l.ended_at
			from task_issue_custody t where t.team_run = l.team_run and t.issue = l.issue
			  and l.issue = $1 and l.attempt = $2::uuid and l.launch = $3 and l.binding_id = $4::uuid and l.team_run = $5::uuid
			  and l.task_key = $6 and l.claim_token = $7 and l.session = '' and l.ended_at is not null and l.execution_ended_at is null
			returning l.ended_at`, saved.Issue, saved.Attempt, saved.Launch, saved.BindingID, saved.TeamRun, saved.Task, saved.Claim).Scan(&ended)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		ended = ended.UTC().Truncate(time.Microsecond)
		return queueTaskLaunchExecution(ctx, tx, saved.Issue, workerevent.TaskLaunchExecution{SourceIssue: saved.Issue, Attempt: saved.Attempt,
			Launch: saved.Launch, Execution: report.LaunchExecution{BindingID: saved.BindingID, TeamRun: saved.TeamRun, EndedAt: &ended}})
	})
}

type NativeTaskScope struct {
	Claim             claim.Token
	ProcessGeneration uint64
	ProcessLocator    *runtime.Locator
	LaunchRecordedAt  *time.Time
}

// NativeIssueTaskScopes includes ended launches. A stopped process can still
// have descendants in its issue's Sandbox.
func (s *Store) NativeIssueTaskScopes(ctx context.Context, project, issue string) ([]NativeTaskScope, error) {
	return ReadOnly(ctx, s.pool, "read native issue task scopes", func(ctx context.Context, tx pgx.Tx) ([]NativeTaskScope, error) {
		rows, err := tx.Query(ctx, `select l.claim_token, l.process_generation, l.process_locator, e.processed_at
			from task_agent_launches l join task_issue_custody t on t.team_run = l.team_run and t.issue = l.issue
			join claims c on c.token = l.claim_token and c.issue = l.issue and c.generation = l.process_generation
			left join processed_events e on e.source = 'supervise' and e.event_id = 'launch-started:' || l.claim_token || ':' || l.process_generation::text
			where c.project = $1 and l.issue = $2 and l.process_locator->>'runtime' = 'sandbox'
			order by l.claim_token, l.launch`, project, issue)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToStructByPos[NativeTaskScope])
	})
}

// LaunchRecordedAt is the time of the record that a process of the claim started, and nil without one.
func (s *Store) LaunchRecordedAt(ctx context.Context, token claim.Token, generation uint64) (*time.Time, error) {
	return ReadOnly(ctx, s.pool, "read when a launch was recorded", func(ctx context.Context, tx pgx.Tx) (*time.Time, error) {
		var at *time.Time
		err := tx.QueryRow(ctx, `select max(processed_at) from processed_events
			where source = 'supervise' and event_id = 'launch-started:' || $1::text || ':' || $2::bigint::text`, token, generation).Scan(&at)
		return at, err
	})
}

const releasedTaskGrant = `exists (select 1 from task_outside_grants g where g.team_run = l.team_run and g.issue = l.issue
	and g.task_key = l.task_key and g.attempt = l.attempt and g.release_id is not null)`

const unprovedOutsideScope = `(l.process_generation > 0 or l.process_locator is not null or l.session <> '') and l.scope_end is null
	and exists (select 1 from task_issue_custody t where t.team_run = l.team_run and t.issue <> l.issue)`

func (s *Store) TaskGrantLaunches(ctx context.Context, issue, task, team string) ([]SavedTaskLaunch, error) {
	return taskLaunchList(ctx, s.pool, `where l.issue = $1 and l.task_key = $2 and l.team_run = $3::uuid and not `+releasedTaskGrant,
		issue, task, team)
}

func (s *Store) TaskClaimLaunches(ctx context.Context, token claim.Token) ([]SavedTaskLaunch, error) {
	return taskLaunchList(ctx, s.pool, `where l.claim_token = $1 and (l.ended_at is null or (`+unprovedOutsideScope+`))`, token)
}

func (s *Store) TaskProcessLaunches(ctx context.Context, token claim.Token, generation uint64) ([]SavedTaskLaunch, error) {
	return taskLaunchList(ctx, s.pool, `where l.claim_token = $1 and l.process_generation = $2 and $2 > 0`, token, generation)
}

const taskLaunchWriterReceipt = `(coalesce(l.scope_end->>'generation' = l.process_generation::text, false)
	or exists (select from processed_events e where e.source = 'task-start-refusal'
	  and e.event_id = l.binding_id::text || ':' || l.process_generation::text))`

const sameIssueTmuxWriterEnd = `exists (select from execution_scopes s
	where s.claim_token = l.claim_token and s.generation = l.process_generation and s.issue = l.issue
	  and s.ended_at is not null and s.end_kind in ('local-ended', 'scope-ended')
	  and s.locator->>'runtime' = 'tmux' and l.process_locator->>'runtime' = 'tmux'
	  and s.locator->>'claim' = l.process_locator->>'claim'
	  and s.locator->>'incarnation' = l.process_locator->>'incarnation'
	  and s.locator->'tmux' = l.process_locator->'tmux')`

func (s *Store) SettleUnlocatedTaskLaunches(ctx context.Context, token claim.Token, generation uint64, unlocatedAbsent, requireWriterScope bool, absentPods map[string]*runtime.Locator) (bool, error) {
	var cleared bool
	var held error
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		scope := runtime.ExecutionScope{Claim: token, Generation: generation}
		err := tx.QueryRow(ctx, `select issue, project, tree from claims
			where token = $1 and generation = $2 and generation > 0 and locator is null for update`,
			token, generation).Scan(&scope.Issue, &scope.Project, &scope.Tree)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTaskCustodyChanged
		}
		if err != nil {
			return err
		}
		if requireWriterScope && !unlocatedAbsent && len(absentPods) == 0 {
			binding, err := retainHistoricalTaskScope(ctx, tx, scope)
			if err != nil {
				return err
			}
			if binding != "" {
				held = unprovedTaskLaunch(scope, binding)
				return nil
			}
		}
		if err := settlePreparedTaskScopes(ctx, tx, scope, absentPods); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update task_agent_launches l set process_generation = 0, prepared_pod = null,
			ended_at = case when l.checkout_refusal_generation = l.process_generation and l.session = '' then now() end,
			checkout_refusal_generation = null
			where l.claim_token = $1 and l.process_generation = $2 and $2 > 0 and l.issue = $3
			  and l.process_locator is null and l.ended_at is null
			  and (($4 and l.prepared_pod is null)
			    or coalesce(l.prepared_pod, 'null'::jsonb) = ($5::jsonb -> (l.binding_id::text))
			    or exists (select 1 from processed_events e where e.source = 'task-start-refusal'
			      and e.event_id = l.binding_id::text || ':' || l.process_generation::text))`,
			token, generation, scope.Issue, unlocatedAbsent, absentPods)
		if err != nil {
			return err
		}
		cleared = tag.RowsAffected() > 0
		var bound string
		err = tx.QueryRow(ctx, `select l.binding_id::text from task_agent_launches l
			where l.claim_token = $1 and l.process_generation = $2
			  and not (`+taskLaunchWriterReceipt+` or ($3 and `+sameIssueTmuxWriterEnd+`))
			  and ($3 or l.execution_ended_at is null and l.scope_end is null) limit 1`, token, generation, requireWriterScope).Scan(&bound)
		if errors.Is(err, pgx.ErrNoRows) {
			if cleared {
				return recordUnlocatedTaskScopeEnd(ctx, tx, token, generation)
			}
			cleared, err = hasUnlocatedTaskScopeEnd(ctx, tx, token, generation, requireWriterScope)
			return err
		}
		if err != nil {
			return err
		}
		return unprovedTaskLaunch(scope, bound)
	})
	if err == nil {
		err = held
	}
	return cleared && err == nil, err
}

func settlePreparedTaskScopes(ctx context.Context, tx pgx.Tx, scope runtime.ExecutionScope, absentPods map[string]*runtime.Locator) error {
	type preparedEnd struct {
		Binding   string
		Locator   runtime.Locator
		RefusedAt *time.Time
	}
	rows, err := tx.Query(ctx, `select l.binding_id::text, l.prepared_pod, e.processed_at
		from task_agent_launches l left join processed_events e on e.source = 'task-start-refusal'
		  and e.event_id = l.binding_id::text || ':' || l.process_generation::text
		where l.claim_token = $1 and l.process_generation = $2 and l.issue = $3
		  and l.process_locator is null and l.ended_at is null and l.prepared_pod is not null
		  and (e.event_id is not null or l.prepared_pod = ($4::jsonb -> (l.binding_id::text)))
		order by l.binding_id`, scope.Claim, scope.Generation, scope.Issue, absentPods)
	if err != nil {
		return err
	}
	ends, err := pgx.CollectRows(rows, pgx.RowToStructByPos[preparedEnd])
	if err != nil {
		return err
	}
	for _, end := range ends {
		loc := &end.Locator
		if loc.Runtime != runtime.RuntimeSandbox || loc.OutsideTask || !validScopeIdentity(scope.Claim, scope.Generation, loc) {
			continue
		}
		at, refusedBinding := time.Now().UTC(), ""
		if end.RefusedAt != nil {
			at, refusedBinding = *end.RefusedAt, end.Binding
		}
		if err := resolvePreparedExecutionScope(ctx, tx, scope.Claim, loc, at, refusedBinding); err != nil {
			return err
		}
	}
	return nil
}

func unprovedTaskLaunch(scope runtime.ExecutionScope, binding string) error {
	return fmt.Errorf("the task launch %s on claim %s generation %d has no proof that it did not start or that its writer scope ended",
		binding, scope.Claim, scope.Generation)
}

func retainHistoricalTaskScope(ctx context.Context, tx pgx.Tx, scope runtime.ExecutionScope) (string, error) {
	var binding string
	err := tx.QueryRow(ctx, `select l.binding_id::text from task_agent_launches l
		where l.claim_token = $1 and l.process_generation = $2
		  and l.process_locator is null and l.prepared_pod is null
		  and not `+taskLaunchWriterReceipt+`
		order by l.binding_id limit 1`, scope.Claim, scope.Generation).Scan(&binding)
	if err == nil {
		return binding, OpenExecutionScope(ctx, tx, scope)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	_, err = tx.Exec(ctx, `update execution_scopes s set ended_at = now(), end_kind = 'start-refused'
		where s.claim_token = $1 and s.generation = $2 and s.start_binding = ''
		  and s.locator is null and s.ended_at is null
		  and coalesce((select bool_and(exists (select from processed_events e where e.source = 'task-start-refusal'
		    and e.event_id = l.binding_id::text || ':' || l.process_generation::text))
		    from task_agent_launches l where l.claim_token = s.claim_token and l.process_generation = s.generation), false)`,
		scope.Claim, scope.Generation)
	return "", err
}

// SealUnlocatedTaskScope resolves a locator-free claim only with durable proof.
func (s *Store) SealUnlocatedTaskScope(ctx context.Context, c supervise.Claim) (bool, error) {
	ended, err := s.SettleUnlocatedTaskLaunches(ctx, c.Token, c.Generation, false, true, nil)
	if errors.Is(err, ErrTaskCustodyChanged) {
		return false, nil
	}
	return ended, err
}

func recordUnlocatedTaskScopeEnd(ctx context.Context, tx pgx.Tx, token claim.Token, generation uint64) error {
	_, err := tx.Exec(ctx, `insert into processed_events (source, event_id)
		values ('task-process-scope-settled', $1 || ':' || $2::bigint::text)
		on conflict (source, event_id) do nothing`, token, generation)
	return err
}

func hasUnlocatedTaskScopeEnd(ctx context.Context, tx pgx.Tx, token claim.Token, generation uint64, requireWriterScope bool) (bool, error) {
	var ended bool
	err := tx.QueryRow(ctx, `select exists (
		select from processed_events e where e.source = 'task-process-scope-settled'
		  and e.event_id = $1 || ':' || $2::bigint::text
	) or coalesce((
		select bool_and(`+taskLaunchWriterReceipt+` or ($3 and `+sameIssueTmuxWriterEnd+`))
		from task_agent_launches l where l.claim_token = $1 and l.process_generation = $2
	), false)`, token, generation, requireWriterScope).Scan(&ended)
	return ended, err
}

func taskLaunchList(ctx context.Context, pool *Pool, where string, args ...any) ([]SavedTaskLaunch, error) {
	return ReadOnly(ctx, pool, "read task launches", func(ctx context.Context, tx pgx.Tx) ([]SavedTaskLaunch, error) {
		rows, err := tx.Query(ctx, taskLaunchRows+where, args...)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SavedTaskLaunch, error) {
			return readTaskLaunch(row)
		})
	})
}

func (s *Store) HasTaskClaim(ctx context.Context, token claim.Token) (bool, error) {
	return TaskClaimHeld(ctx, s.pool, token)
}

func (s *Store) TaskProcessHeld(ctx context.Context, c supervise.Claim) (bool, error) {
	return ReadOnly(ctx, s.pool, "read the process’s task custody", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var held bool
		err := tx.QueryRow(ctx, `select exists (
			select 1 from task_agent_launches l
			where l.claim_token = $1 and l.process_generation = $2
			  and l.process_locator = $3::jsonb and (l.ended_at is null or (`+unprovedOutsideScope+`))
		)`, c.Token, c.Generation, c.Locator).Scan(&held)
		return held, err
	})
}

func (s *Store) TaskSessionOwed(ctx context.Context, d supervise.Delivery) (bool, error) {
	return ReadOnly(ctx, s.pool, "read whether the task's launch records its session", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var owed bool
		err := tx.QueryRow(ctx, `select exists (
			select 1 from task_agent_launches
			where issue = $1 and task_key = $2 and attempt = $3::uuid and launch = $4
			  and team_run = $5::uuid and binding_id = $6::uuid and ended_at is null and session = ''
		)`, d.TaskLaunch.Issue, d.TaskLaunch.Task, d.TaskLaunch.Attempt, d.TaskLaunch.Launch,
			d.TaskLaunchProof.TeamRun, d.TaskLaunchProof.BindingID).Scan(&owed)
		return owed, err
	})
}

func TaskClaimHeld(ctx context.Context, pool *Pool, token claim.Token) (bool, error) {
	return ReadOnly(ctx, pool, "read the claim’s task custody", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var held bool
		err := tx.QueryRow(ctx, `select exists (select 1 from task_agent_launches where claim_token = $1)`, token).Scan(&held)
		return held, err
	})
}

// TaskClaimsHeld reads which of tokens hold task custody, as HasTaskClaim reads one.
func (s *Store) TaskClaimsHeld(ctx context.Context, tokens []claim.Token) (map[claim.Token]bool, error) {
	names := make([]string, len(tokens))
	for i, token := range tokens {
		names[i] = string(token)
	}
	return ReadOnly(ctx, s.pool, "read the claims’ task custody", func(ctx context.Context, tx pgx.Tx) (map[claim.Token]bool, error) {
		rows, err := tx.Query(ctx, `select distinct claim_token from task_agent_launches where claim_token = any($1::text[])`, names)
		if err != nil {
			return nil, err
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
		custody := make(map[claim.Token]bool, len(held))
		for _, token := range held {
			custody[claim.Token(token)] = true
		}
		return custody, nil
	})
}

// RetroAgent names the agent of an open retro on one issue.
type RetroAgent struct {
	Issue string
	Agent claim.Token
}

// OpenRetroAgents reads which of tokens are the agent of an open retro, a retro after the close or the retro of a plan
// task that has not ended, on each issue, from the open retros the workflow reads (retro_lifecycles). It maps each
// such issue and agent to the time that its first open retro there opened. Only the failure fact of the agent's claim
// ends such a retro without its report, and the workflow ends only the open retros of the claim's own issue
// (endRetroOfFailedClaim).
func (s *Store) OpenRetroAgents(ctx context.Context, tokens []claim.Token) (map[RetroAgent]time.Time, error) {
	names := make([]string, len(tokens))
	for i, token := range tokens {
		names[i] = string(token)
	}
	return ReadOnly(ctx, s.pool, "read the claims that work an open retro", func(ctx context.Context, tx pgx.Tx) (map[RetroAgent]time.Time, error) {
		rows, err := tx.Query(ctx, `select issue, agent, min(opened_at) from retro_lifecycles
			where agent = any($1::text[]) and opened_at is not null and ended_at is null group by issue, agent`, names)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		agents := map[RetroAgent]time.Time{}
		for rows.Next() {
			var issue, agent string
			var opened time.Time
			if err := rows.Scan(&issue, &agent, &opened); err != nil {
				return nil, err
			}
			agents[RetroAgent{Issue: issue, Agent: claim.Token(agent)}] = opened
		}
		return agents, rows.Err()
	})
}

func (s *Store) AdmitTaskClaim(ctx context.Context, c supervise.Claim) error {
	_, err := s.PutClaim(ctx, c)
	return err
}

func TaskDeliveryHeld(ctx context.Context, pool *Pool, launch claim.TaskLaunch, proof claim.TaskLaunchProof, token claim.Token, generation uint64, session string) (bool, error) {
	return ReadOnly(ctx, pool, "read the task delivery’s custody", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var held bool
		err := tx.QueryRow(ctx, `select exists (
			select 1 from task_agent_launches l join task_issue_custody t on t.team_run = l.team_run
			join claims c on c.token = l.claim_token and c.issue = t.issue
			where l.issue = $1 and l.task_key = $2 and l.attempt::text = $3 and l.launch = $4
			and l.claim_token = $5 and c.generation = $6 and l.process_generation = $6
			and l.session = $7 and c.session = $7 and l.session <> ''
			and t.team_run::text = $8 and l.binding_id::text = $9 and l.ended_at is null
			and c.locator = l.process_locator and c.state in ('ready','idle','working')
			and c.process_ended_generation is distinct from c.generation
		)`, launch.Issue, launch.Task, launch.Attempt, launch.Launch, token, generation, session, proof.TeamRun, proof.BindingID).Scan(&held)
		return held, err
	})
}

func sealCutTaskProcessScope(ctx context.Context, tx pgx.Tx, saved SavedTaskLaunch, generation uint64) error {
	tag, err := tx.Exec(ctx, `update execution_scopes s set ended_at = now(), end_kind = 'start-refused'
		where s.claim_token = $1 and s.generation = $2 and s.issue = $3
		  and s.ended_at is null and s.locator is null and s.start_binding in ('', $4)
		  and exists (select from task_agent_launches l join processed_events e
		    on e.source = 'task-start-refusal' and e.event_id = l.binding_id::text || ':' || l.process_generation::text
		    where l.claim_token = s.claim_token and l.process_generation = s.generation
		    and l.binding_id::text = $4)
		  and not exists (select from task_agent_launches l where l.claim_token = s.claim_token
		    and l.process_generation = s.generation and l.binding_id::text <> $4)`,
		saved.Claim, generation, saved.Issue, saved.BindingID)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	return recordUnlocatedTaskScopeEnd(ctx, tx, saved.Claim, generation)
}

func (s *Store) ClearUnstartedTaskProcess(ctx context.Context, saved SavedTaskLaunch, generation uint64) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockTaskClaim(ctx, tx, saved.Claim); err != nil {
			return err
		}
		if err := sealCutTaskProcessScope(ctx, tx, saved, generation); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update task_agent_launches l set process_generation = 0, prepared_pod = null
			from claims c where c.token = l.claim_token and c.token = $7 and c.generation = $8 and $8 > 0
			and c.issue = l.issue and c.locator is null and c.state = any($9)
			and l.issue = $1 and l.task_key = $2 and l.attempt = $3::uuid and l.launch = $4
			and l.binding_id = $5::uuid and l.team_run = $6::uuid and l.claim_token = $7
			and l.process_generation in (0, $8) and l.process_locator is null and l.ended_at is null
			and (not exists (select from execution_scopes s where s.claim_token = c.token
			  and s.generation = $8 and s.locator is null and s.ended_at is null)
			  or exists (select from task_agent_launches kept where kept.claim_token = c.token
			    and kept.process_generation = $8 and kept.binding_id <> l.binding_id and kept.ended_at is null))`,
			saved.Issue, saved.Task, saved.Attempt, saved.Launch, saved.BindingID, saved.TeamRun, saved.Claim, generation,
			claimStateNames(append(supervise.LiveStates(), supervise.RunsNothingStates()...)))
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}

// FollowTaskSession moves a launch that has no recorded process to the generation and process its
// claim now holds the launch's session at, and returns the launch as stored. An import leaves a
// launch at generation 0 where the previous daemon recorded no process for it, and the process that
// resumes its session has a generation of its own. A launch at generation 0 stays there while its claim has no
// process: bound to a generation without a process, it would wait for an end that nothing can prove.
func (s *Store) FollowTaskSession(ctx context.Context, saved SavedTaskLaunch) (SavedTaskLaunch, error) {
	var followed SavedTaskLaunch
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `with worker as (
				select token, issue, session, generation, locator from claims where token = $5 for update
			) update task_agent_launches l set process_generation = c.generation, process_locator = c.locator, prepared_pod = null
			from worker c where c.token = l.claim_token and c.issue = l.issue and c.session = l.session and l.session <> ''
			and l.process_generation < c.generation and l.process_locator is null and l.ended_at is null
			and (l.process_generation > 0 or c.locator is not null)
			and l.issue = $1 and l.attempt = $2::uuid and l.launch = $3 and l.binding_id = $4::uuid`,
			saved.Issue, saved.Attempt, saved.Launch, saved.BindingID, saved.Claim); err != nil {
			return err
		}
		var err error
		followed, err = readSavedTaskLaunch(ctx, tx, saved.TaskLaunch, saved.TeamRun)
		return err
	})
	return followed, err
}

// EndLostTaskSession ends a launch whose session its claim gave up, at the time the claim gave it up.
// Dispatch may be the only record of that session. In that case the launch must still be unbound and
// the claim must have no live process. The end records the session so retirement can be retried.
func (s *Store) EndLostTaskSession(ctx context.Context, saved SavedTaskLaunch, at time.Time) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches l set ended_at = $5, session = $6
			from (select token, issue, session, abandoned_session, `+claimMayRun+` as may_run
				from claims where token = $7 for update) c
			where c.token = l.claim_token and c.issue = l.issue and $6 <> '' and $6 <> c.session
			and $6 = c.abandoned_session->>'session' and l.ended_at is null and l.prepared_pod is null
			and (l.session = $6 or (l.session = '' and l.process_generation = 0 and l.process_locator is null and not c.may_run))
			and l.issue = $1 and l.attempt = $2::uuid and l.launch = $3 and l.binding_id = $4::uuid`,
			saved.Issue, saved.Attempt, saved.Launch, saved.BindingID, at, saved.Session, saved.Claim)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}

func (s *Store) EndUnstartedTaskLaunch(ctx context.Context, saved SavedTaskLaunch) error {
	teamIssue, _ := saved.Claim.Issue()
	outside := teamIssue != "" && teamIssue != saved.Issue
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches
			set ended_at = coalesce(ended_at, now()),
				execution_ended_at = case when $8 then coalesce(execution_ended_at, ended_at, now()) else execution_ended_at end,
				scope_end = case when $8 then coalesce(scope_end, jsonb_build_object('kind', 'not_started', 'at', statement_timestamp())) else scope_end end
			where issue = $1 and task_key = $2 and attempt = $3::uuid and launch = $4 and binding_id = $5::uuid
			and team_run = $6::uuid and claim_token = $7 and process_generation = 0
			and (not $8 or (process_locator is null and session = ''))`,
			saved.Issue, saved.Task, saved.Attempt, saved.Launch, saved.BindingID, saved.TeamRun, saved.Claim, outside)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}

// EndUnstartedOutsideTaskLaunches records the exact never-bound launches in
// the transaction that stopped their executing issue.
// Only the release's confirmed-launch census can distinguish a reservation
// that still needs to be published to Dispatch from one never confirmed there.
func EndUnstartedOutsideTaskLaunches(ctx context.Context, tx pgx.Tx, issue string) ([]SavedTaskLaunch, error) {
	rows, err := tx.Query(ctx, `update task_agent_launches l
		set ended_at = now(), execution_ended_at = coalesce(l.execution_ended_at, now()),
		    scope_end = coalesce(l.scope_end, jsonb_build_object('kind', 'not_started', 'at', statement_timestamp()))
		from task_issue_custody t join issues i on i.key = t.issue
		where t.issue = $1 and i.stopped_by = i.key and l.team_run = t.team_run and l.issue <> t.issue
			and l.process_generation = 0 and l.process_locator is null and l.session = '' and l.ended_at is null
		returning `+taskLaunchColumns, issue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SavedTaskLaunch, error) { return readTaskLaunch(row) })
}

func (s *Store) RecordTaskCheckoutMismatch(ctx context.Context, saved SavedTaskLaunch, generation uint64) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches l set ended_at = coalesce(l.ended_at, c.process_ended_at, now()),
			process_generation = 0, prepared_pod = null
			from claims c join task_issue_custody team on team.issue = c.issue
			where c.token = l.claim_token and c.generation = $6 and team.team_run = l.team_run
			  and l.issue = $1 and l.task_key = $2 and l.attempt = $3::uuid and l.launch = $4 and l.binding_id = $5::uuid
			  and l.team_run = $7::uuid and l.claim_token = $8 and l.process_generation in (0, $6) and l.session = ''
			  and (c.locator is null and l.process_locator is null or
			       (c.issue = l.issue or l.ended_at is not null) and c.locator = l.process_locator and c.process_ended_generation = $6 and
			       c.process_ended_at is not null and l.process_locator->>'incarnation' = c.process_ended_incarnation
			       and c.ended_work->>'death' = $9 and c.ended_work->'generation' = to_jsonb(c.generation))`,
			saved.Issue, saved.Task, saved.Attempt, saved.Launch, saved.BindingID, generation, saved.TeamRun, saved.Claim,
			runtime.DeathMissingCheckout)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}

func (s *Store) ReserveTaskLaunch(ctx context.Context, launch claim.TaskLaunch, team string, worker claim.Token) (SavedTaskLaunch, error) {
	return s.reserveTaskLaunch(ctx, launch, team, worker, 0)
}

// ReserveRunningTaskLaunch reserves launch for the process that its claim runs at generation. It binds the
// two in one transaction, since a process that runs bound to no launch can be stopped as one in another place.
// The launch keeps the branch of the one before it: a bound launch without a branch reads as one whose agent
// chose its own (TaskLaunchBranches), and its brief comes only after the bind.
func (s *Store) ReserveRunningTaskLaunch(ctx context.Context, launch claim.TaskLaunch, team string, worker claim.Token, generation uint64) (SavedTaskLaunch, error) {
	if generation == 0 {
		return SavedTaskLaunch{}, ErrTaskCustodyChanged
	}
	return s.reserveTaskLaunch(ctx, launch, team, worker, generation)
}

func (s *Store) reserveTaskLaunch(ctx context.Context, launch claim.TaskLaunch, team string, worker claim.Token, generation uint64) (SavedTaskLaunch, error) {
	saved := SavedTaskLaunch{TaskLaunch: launch, TaskLaunchProof: claim.TaskLaunchProof{TeamRun: team}}
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if generation != 0 {
			if err := lockTaskClaim(ctx, tx, worker); err != nil {
				return err
			}
		}
		var known bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from task_issue_custody where team_run = $1::uuid)`, team).Scan(&known); err != nil {
			return err
		}
		if !known {
			return ErrTaskCustodyChanged
		}
		var previous uint64
		var priorTask string
		var ended *time.Time
		err := tx.QueryRow(ctx, `select launch, task_key, ended_at from task_agent_launches where issue = $1 and attempt = $2::uuid and team_run = $3::uuid order by launch desc limit 1 for update`,
			launch.Issue, launch.Attempt, team).Scan(&previous, &priorTask, &ended)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if previous != 0 && priorTask != launch.Task {
			return ErrTaskCustodyChanged
		}
		if launch.Launch != previous {
			if launch.Launch != previous+1 || previous != 0 && ended == nil {
				return ErrTaskCustodyChanged
			}
			if _, err := tx.Exec(ctx, `insert into task_agent_launches (issue, task_key, team_run, attempt, launch, claim_token)
				values ($1, $2, $3::uuid, $4::uuid, $5, $6) on conflict do nothing`,
				launch.Issue, launch.Task, team, launch.Attempt, launch.Launch, worker); err != nil {
				return err
			}
		}
		current, err := readSavedTaskLaunch(ctx, tx, launch, team)
		if err != nil {
			return err
		}
		if worker != current.Claim || current.EndedAt != nil {
			return ErrTaskCustodyChanged
		}
		if generation != 0 {
			if _, err := tx.Exec(ctx, `update task_agent_launches l set branch = before.branch from task_agent_launches before
				where l.issue = $1 and l.attempt = $2::uuid and l.launch = $3 and l.branch is null
				  and before.issue = l.issue and before.attempt = l.attempt and before.launch = l.launch - 1`,
				launch.Issue, launch.Attempt, launch.Launch); err != nil {
				return err
			}
			if err := bindTaskProcess(ctx, tx, current, generation, nil, nil); err != nil {
				return err
			}
			if current, err = readSavedTaskLaunch(ctx, tx, launch, team); err != nil {
				return err
			}
		}
		saved = current
		return nil
	})
	return saved, err
}

func (s *Store) ReadTaskLaunch(ctx context.Context, launch claim.TaskLaunch, team string) (SavedTaskLaunch, error) {
	return ReadOnly(pg.WithFirst(ctx), s.pool, "read the exact task launch", func(ctx context.Context, tx pgx.Tx) (SavedTaskLaunch, error) {
		return readSavedTaskLaunch(ctx, tx, launch, team)
	})
}

func readSavedTaskLaunch(ctx context.Context, tx pgx.Tx, launch claim.TaskLaunch, team string) (SavedTaskLaunch, error) {
	saved := SavedTaskLaunch{TaskLaunch: launch, TaskLaunchProof: claim.TaskLaunchProof{TeamRun: team}}
	err := tx.QueryRow(ctx, `select binding_id::text, claim_token, session, process_generation, process_locator, ended_at, execution_ended_at, scope_end, recovery_notice,
		settled, execution_model, prepared_pod, sandbox_worktree from task_agent_launches where issue = $1 and attempt = $2::uuid and launch = $3 and team_run = $4::uuid and task_key = $5`,
		launch.Issue, launch.Attempt, launch.Launch, team, launch.Task).
		Scan(&saved.BindingID, &saved.Claim, &saved.Session, &saved.ProcessGeneration, &saved.ProcessLocator, &saved.EndedAt, &saved.ExecutionEndedAt, &saved.ScopeEnd, &saved.RecoveryNotice,
			&saved.Settled, &saved.ExecutionModel, &saved.PreparedPod, &saved.SandboxWorktree)
	if errors.Is(err, pgx.ErrNoRows) {
		return SavedTaskLaunch{}, ErrTaskCustodyChanged
	}
	return saved, err
}

func (s *Store) RecordTaskSession(ctx context.Context, saved SavedTaskLaunch, session string) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches l set session = $7
			where l.issue = $1 and l.attempt = $2::uuid and l.launch = $3 and l.task_key = $4 and l.team_run = $5::uuid
			  and l.binding_id = $6::uuid and l.ended_at is null and (l.session = '' or l.session = $7) and l.claim_token = $8`,
			saved.Issue, saved.Attempt, saved.Launch, saved.Task, saved.TeamRun, saved.BindingID, session, saved.Claim)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}

func (s *Store) BindTaskProcess(ctx context.Context, saved SavedTaskLaunch, generation uint64) error {
	return s.bindTaskProcess(ctx, saved, generation, nil, nil)
}

// BindTaskProcessSeen binds the launch to generation and to the process seen at that generation before the
// caller confirmed the launch, where the launch holds none yet. An end that clears the claim's locator after
// that read leaves the launch the process it confirmed, which a probe of the launch then ends. A nil seen
// binds as BindTaskProcess does.
func (s *Store) BindTaskProcessSeen(ctx context.Context, saved SavedTaskLaunch, generation uint64, seen *runtime.Locator) error {
	if seen != nil && seen.Claim != saved.Claim {
		return ErrTaskCustodyChanged
	}
	return s.bindTaskProcess(ctx, saved, generation, seen, nil)
}

func (s *Store) BindTaskProcessAt(ctx context.Context, saved SavedTaskLaunch, loc runtime.Locator) error {
	if err := loc.Validate(); err != nil || loc.Claim != saved.Claim || loc.Sandbox == nil {
		return ErrTaskCustodyChanged
	}
	return s.bindTaskProcess(ctx, saved, loc.Sandbox.Generation, &loc, nil)
}

// BindTaskProcessBeforeBrief binds the launch to the live process that takes it, before its brief is written.
// The empty branch says that the brief is still to come, where no branch at all would say that the task ran
// before the daemon recorded branches.
func (s *Store) BindTaskProcessBeforeBrief(ctx context.Context, saved SavedTaskLaunch, loc runtime.Locator) error {
	if err := loc.Validate(); err != nil || loc.Claim != saved.Claim || loc.Sandbox == nil {
		return ErrTaskCustodyChanged
	}
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockTaskClaim(ctx, tx, saved.Claim); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update task_agent_launches set branch = ''
			where issue = $1 and attempt = $2::uuid and launch = $3 and binding_id = $4::uuid and claim_token = $5
			  and branch is null and session = '' and process_generation = 0 and process_locator is null`,
			saved.Issue, saved.Attempt, saved.Launch, saved.BindingID, saved.Claim); err != nil {
			return err
		}
		return bindTaskProcess(ctx, tx, saved, loc.Sandbox.Generation, &loc, nil)
	})
}

func (s *Store) BindPreparedTaskPod(ctx context.Context, saved SavedTaskLaunch, loc runtime.Locator) error {
	if err := loc.Validate(); err != nil || loc.Claim != saved.Claim || loc.Runtime != runtime.RuntimeSandbox || loc.OutsideTask {
		return ErrTaskCustodyChanged
	}
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockTaskClaim(ctx, tx, saved.Claim); err != nil {
			return err
		}
		if err := openPreparedExecutionScope(ctx, tx, saved.Claim, &loc); err != nil {
			return err
		}
		return bindTaskProcess(ctx, tx, saved, loc.Sandbox.Generation, nil, &loc)
	})
}

func openPreparedExecutionScope(ctx context.Context, tx pgx.Tx, token claim.Token, loc *runtime.Locator) error {
	scope := runtime.ExecutionScope{Claim: token, Generation: loc.Sandbox.Generation, Locator: loc}
	if err := tx.QueryRow(ctx, `select project, issue, tree from claims where token = $1`, token).
		Scan(&scope.Project, &scope.Issue, &scope.Tree); err != nil {
		return err
	}
	return OpenExecutionScope(ctx, tx, scope)
}

func resolvePreparedExecutionScope(ctx context.Context, tx pgx.Tx, token claim.Token, loc *runtime.Locator, at time.Time, refusedBinding string) error {
	if err := openPreparedExecutionScope(ctx, tx, token, loc); err != nil {
		return err
	}
	scope, err := lockExecutionScope(ctx, tx, token, loc.Sandbox.Generation)
	if err != nil {
		return err
	}
	kind := runtime.ScopeEnded
	if refusedBinding != "" {
		if scope.StartBinding != "" && scope.StartBinding != refusedBinding {
			return ErrExecutionScopeChanged
		}
		kind = runtime.ScopeStartRefused
	}
	return ResolveExecutionScope(ctx, tx, runtime.ExecutionScopeEnd{
		Claim: scope.Claim, Generation: scope.Generation, StartBinding: scope.StartBinding,
		Locator: loc, Kind: kind, At: at,
	})
}

func (s *Store) RestorePreparedTaskBinding(ctx context.Context, saved SavedTaskLaunch) error {
	pod := saved.PreparedPod
	if pod == nil || pod.Runtime != runtime.RuntimeSandbox || pod.OutsideTask || pod.Claim != saved.Claim || pod.Validate() != nil {
		return ErrTaskCustodyChanged
	}
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockTaskClaim(ctx, tx, saved.Claim); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update task_agent_launches l set process_generation = c.generation
			from claims c, task_issue_custody team
			where l.binding_id = $1::uuid and l.claim_token = $2 and l.issue = c.issue
			  and c.token = l.claim_token and c.generation = $3 and c.state = 'queued' and c.locator is null
			  and team.issue = c.issue and team.team_run = l.team_run
			  and l.process_generation = 0 and l.prepared_pod = $4::jsonb
			  and l.process_locator is null and l.ended_at is null`,
			saved.BindingID, saved.Claim, pod.Sandbox.Generation, pod)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}

// bindTaskProcess binds the launch to the claim's process of generation. A launch takes the process of
// its own generation, or of any generation while it holds none. A launch the task workflow import wrote
// for a run the release before left open carries that release's process generation (LiveTaskLaunches),
// and the new daemon resumes the run's session at a later one: that launch binds too, only while its
// session is the claim's live session and it holds no process of its own, so the resumed run goes on
// under its original attempt.
func (s *Store) bindTaskProcess(ctx context.Context, saved SavedTaskLaunch, generation uint64, loc, prepared *runtime.Locator) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockTaskClaim(ctx, tx, saved.Claim); err != nil {
			return err
		}
		return bindTaskProcess(ctx, tx, saved, generation, loc, prepared)
	})
}

func lockTaskClaim(ctx context.Context, tx pgx.Tx, worker claim.Token) error {
	var locked claim.Token
	err := tx.QueryRow(ctx, `select token from claims where token = $1 for update`, worker).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrTaskCustodyChanged
	}
	return err
}

func bindTaskProcess(ctx context.Context, tx pgx.Tx, saved SavedTaskLaunch, generation uint64, loc, prepared *runtime.Locator) error {
	tag, err := tx.Exec(ctx, `update task_agent_launches l set process_generation = $5,
		process_locator = coalesce(l.process_locator, $9::jsonb, c.locator),
		prepared_pod = case
		  when l.process_locator is not null or $9::jsonb is not null or c.locator is not null then null
		  when l.process_generation <> $5 then $10::jsonb
		  else coalesce(l.prepared_pod, $10::jsonb)
		end,
		sandbox_worktree = coalesce(nullif($11::text, ''), nullif(l.sandbox_worktree, ''),
			(select p.sandbox_worktree from task_agent_launches p where p.claim_token = l.claim_token
			 and p.process_generation = $5 and p.sandbox_worktree <> '' limit 1), '')
		from claims c, task_issue_custody team join issues i on i.key = team.issue
		where c.token = l.claim_token and c.issue = team.issue and c.generation = $5 and $5 > 0
		  and team.team_run = l.team_run
		  and (l.issue = team.issue or (c.project = lower(i.project) and c.tree = i.tree
		    and i.stopped_by = '' and i.status in ('in_progress', 'testing', 'needs_review', 'retro')
		    and exists (select 1 from slots where issue = i.key)))
		  and l.issue = $1 and l.attempt = $2::uuid and l.launch = $3 and l.binding_id = $4::uuid
		  and l.task_key = $6 and l.team_run = $7::uuid and l.claim_token = $8
		  and l.ended_at is null and (l.process_generation in (0, $5) or (l.process_generation < $5
		    and l.process_locator is null and l.session <> '' and l.session = c.session
		    and exists (select 1 from task_workflow_recovery m where m.issue = l.issue and m.imported_at is not null
		      and m.payload->'attempts' @> jsonb_build_array(jsonb_build_object('id', l.attempt::text,
		        'launches', jsonb_build_array(jsonb_build_object('number', l.launch, 'binding_id', l.binding_id::text,
		          'session', l.session, 'retired', false)))))))
		  and ($9::jsonb is null or l.process_locator is null or l.process_locator = $9::jsonb)
		  and ($10::jsonb is null or (l.issue = c.issue and
		    (l.process_generation <> $5 or l.prepared_pod is null or l.prepared_pod = $10::jsonb)))
		  and not exists (select 1 from task_agent_launches held where held.claim_token = l.claim_token
		    and held.binding_id <> l.binding_id and held.ended_at is null and held.process_generation > 0
		    and (held.issue <> c.issue or l.issue <> c.issue))`,
		saved.Issue, saved.Attempt, saved.Launch, saved.BindingID, generation, saved.Task, saved.TeamRun, saved.Claim, loc, prepared, saved.SandboxWorktree)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrTaskCustodyChanged
	}
	return err
}

// ImportedLaunchOfAFailedClaim reports whether saved is the launch the task workflow import wrote
// for a claim the release before failed at its held step, untouched since: the claim is still
// failed at the generation the import recorded, failed before the import completed, and holds no
// process. A launch the import wrote without a process can have generation zero, so its generation
// comes from the failed claim in the retained import source. The launch must still be in its session.
func (s *Store) ImportedLaunchOfAFailedClaim(ctx context.Context, saved SavedTaskLaunch) (bool, error) {
	return ReadOnly(ctx, s.pool, "read whether the import's launch is of a claim the release before failed", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var imported bool
		err := tx.QueryRow(ctx, `select exists (select 1 from task_agent_launches l
			join claims c on c.token = l.claim_token and c.issue = l.issue
			join task_workflow_imports m on m.issue = l.issue
			where l.issue = $1 and l.attempt = $2::uuid and l.launch = $3 and l.binding_id = $4::uuid
			  and l.task_key = $5 and l.team_run = $6::uuid and l.claim_token = $7
			  and l.ended_at is null and l.process_locator is null and l.session <> '' and l.session = c.session
			  and c.state = 'failed' and c.locator is null and c.generation > 0
			  and (l.process_generation = c.generation or (l.process_generation = 0 and l.launch = c.generation
			    and m.legacy->'claims' @> jsonb_build_array(jsonb_build_object('token', c.token, 'session', c.session,
			      'generation', c.generation, 'state', 'failed', 'failure_cause', c.failure_cause))))
			  and c.failure_cause = any($8::text[])
			  and m.imported_at is not null and (c.failed_at is null or c.failed_at < m.imported_at)
			  and m.payload->'attempts' @> jsonb_build_array(jsonb_build_object('id', l.attempt::text, 'team_run', l.team_run::text,
			    'current', true, 'launches', jsonb_build_array(jsonb_build_object('number', l.launch, 'session', l.session,
			      'binding_id', l.binding_id::text, 'agent_key', l.claim_token, 'retired', false)))))`,
			saved.Issue, saved.Attempt, saved.Launch, saved.BindingID, saved.Task, saved.TeamRun, saved.Claim,
			supervise.ImportedFailedLaunchCauses()).Scan(&imported)
		return imported, err
	})
}

// MarkTaskRecoveryNotice binds a reservation to the claim's pending standalone notice.
// The preceding launch must either hold the claim's exact process end or have ended
// without a process while carrying the same notice.
func (s *Store) MarkTaskRecoveryNotice(ctx context.Context, saved SavedTaskLaunch, notice string) error {
	if notice == "" || saved.Launch <= 1 {
		return ErrTaskCustodyChanged
	}
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches l set recovery_notice = $8
			from claims c
			  join pending_task_deliveries d on d.claim_token = c.token and d.delivery_id = $8 and d.task_launch is null
			  join task_agent_launches prior on prior.claim_token = c.token
			where c.token = l.claim_token and c.issue = l.issue and c.state = 'queued'
			  and prior.issue = l.issue and prior.task_key = l.task_key and prior.attempt = l.attempt
			  and prior.team_run = l.team_run and prior.launch = l.launch - 1
			  and (c.locator is not null and c.process_ended_at is not null and c.process_ended_generation = c.generation
			       and prior.ended_at = c.process_ended_at and prior.process_locator = c.locator
			       and prior.process_locator->>'incarnation' = c.process_ended_incarnation
			       and (prior.process_generation = c.generation
			            or (prior.process_generation = 0 and prior.session = '' and prior.recovery_notice = $8
			                and c.locator->>'runtime' = 'sandbox' and c.locator->>'claim' = c.token
			                and c.locator#>'{sandbox,generation}' = to_jsonb(c.generation)
			                and c.ended_work->>'death' = $9 and c.ended_work->'generation' = to_jsonb(c.generation)))
			       or prior.recovery_notice = $8 and prior.ended_at is not null and prior.process_generation = 0
			       and prior.process_locator is null and prior.session = '')
			  and l.issue = $1 and l.task_key = $2 and l.attempt = $3::uuid and l.launch = $4 and l.binding_id = $5::uuid
			  and l.team_run = $6::uuid and l.claim_token = $7
			  and l.ended_at is null and l.process_generation = 0 and l.process_locator is null and l.session = ''
			  and l.recovery_notice in ('', $8)`,
			saved.Issue, saved.Task, saved.Attempt, saved.Launch, saved.BindingID, saved.TeamRun, saved.Claim, notice,
			runtime.DeathMissingCheckout)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}

func (s *Store) RecordTaskProcessExit(ctx context.Context, saved SavedTaskLaunch) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches l set ended_at = coalesce(l.ended_at, c.process_ended_at)
			from claims c where c.token = l.claim_token
			  and l.issue = $1 and l.attempt = $2::uuid and l.launch = $3 and l.binding_id = $4::uuid and l.task_key = $5 and l.team_run = $6::uuid and l.claim_token = $7
			  and (l.ended_at is not null or (l.process_generation > 0 and l.process_generation = c.process_ended_generation
			    and c.process_ended_at is not null and l.process_locator->>'incarnation' = c.process_ended_incarnation))`,
			saved.Issue, saved.Attempt, saved.Launch, saved.BindingID, saved.Task, saved.TeamRun, saved.Claim)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}

func sealRefusedUnboundTaskStart(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	tag, err := tx.Exec(ctx, `update execution_scopes s set ended_at = now(), end_kind = 'start-refused'
		where s.claim_token = $1 and s.generation = $2 and s.issue = $3
		  and s.ended_at is null and s.locator is null and s.start_binding = ''
		  and exists (select from claims c where c.token = s.claim_token and c.generation = s.generation
		    and c.issue = s.issue and c.locator is null)
		  and not exists (select from task_agent_launches l where l.claim_token = s.claim_token
		    and l.process_generation = s.generation)`, c.Token, c.Generation, c.Issue)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	return recordUnlocatedTaskScopeEnd(ctx, tx, c.Token, c.Generation)
}

func saveTaskClaimProcess(ctx context.Context, tx pgx.Tx, c supervise.Claim) (bool, error) {
	adopting := supervise.TaskProcessAdoption(ctx)
	if adopting != nil {
		var held claim.Token
		err := tx.QueryRow(ctx, `select token from claims where token = $1 and generation = $2 and locator is null for update`,
			c.Token, c.Generation).Scan(&held)
		if errors.Is(err, pgx.ErrNoRows) {
			stored, err := lockedClaim(ctx, tx, c)
			if err != nil {
				return false, err
			}
			if c.Generation < stored.generation {
				return false, staleWriter(c, stored)
			}
			return false, ErrTaskCustodyChanged
		}
		if err != nil {
			return false, err
		}
	}
	over, err := upsertClaimAndWork(ctx, tx, c)
	if err != nil {
		return false, err
	}
	if a := c.TaskModelAnswer; a != nil {
		if err := recordTaskExecutionModel(ctx, tx, c.Token, *a); err != nil {
			return false, err
		}
	}
	if c.Locator == nil {
		if binding := supervise.RefusedTaskStartBinding(ctx, c.Generation); binding != "" {
			if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id)
				select 'task-start-refusal', l.binding_id::text || ':' || l.process_generation::text
				from task_agent_launches l
				where l.claim_token = $1 and l.process_generation = $2 and $2 > 0 and l.issue = $3
				  and l.binding_id = $4::uuid and l.process_locator is null and l.ended_at is null
				on conflict (source, event_id) do nothing`, c.Token, c.Generation, c.Issue, binding); err != nil {
				return false, err
			}
		}
		if binding := supervise.UnprovedTaskCheckoutBinding(ctx, c.Generation); binding != "" {
			if _, err := tx.Exec(ctx, `update task_agent_launches l set checkout_refusal_generation = $2
				where l.claim_token = $1 and l.process_generation = $2 and $2 > 0 and l.issue = $3
				  and l.binding_id = $4::uuid and l.process_locator is null and l.prepared_pod is not null
				  and l.ended_at is null and l.session = ''`, c.Token, c.Generation, c.Issue, binding); err != nil {
				return false, err
			}
		}
		return over, nil
	}
	tag, err := tx.Exec(ctx, `update task_agent_launches l set process_locator = $3::jsonb, prepared_pod = null, checkout_refusal_generation = null
		where claim_token = $1 and process_generation = $2 and process_locator is null and ended_at is null
		  and (nullif($4::jsonb, 'null'::jsonb) is null or coalesce(l.prepared_pod, 'null'::jsonb) = ($4::jsonb -> (l.binding_id::text)))`,
		c.Token, c.Generation, c.Locator, adopting)
	if err != nil {
		return false, err
	}
	if adopting != nil {
		var unchecked bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from task_agent_launches
			where claim_token = $1 and process_generation = $2 and process_locator is null and ended_at is null)`,
			c.Token, c.Generation).Scan(&unchecked); err != nil {
			return false, err
		}
		if tag.RowsAffected() != int64(len(adopting)) || unchecked {
			return false, ErrTaskCustodyChanged
		}
	}
	if ended := c.ProcessEnded.ObservedAt; !ended.IsZero() && !c.ProcessEndedAt().IsZero() {
		// A fresh-session transition may clear the session in the same claim write as the end.
		session := c.Session
		if session == "" {
			session = c.Abandoned.Session
		}
		if err := recordTaskExecutionEnd(ctx, tx, c.Token, session, c.ProcessEnded.Generation, c.ProcessEnded.Incarnation, ended); err != nil {
			return false, err
		}
	}
	return over, nil
}

func recordTaskExecutionModel(ctx context.Context, tx pgx.Tx, worker claim.Token, a supervise.TaskModelAnswer) error {
	var teamIssue string
	err := tx.QueryRow(ctx, `update task_agent_launches l set execution_model = $10
		from task_issue_custody t where l.team_run = t.team_run
		  and l.issue = $1 and l.task_key = $2 and l.attempt = $3::uuid and l.launch = $4
		  and l.binding_id = $5::uuid and l.team_run = $6::uuid and l.claim_token = $7
		  and l.session = $8 and l.session <> '' and l.process_generation = $9 and l.execution_model is null
		  and l.process_locator->>'incarnation' = $11 returning t.issue`,
		a.Issue, a.Task, a.Attempt, a.Launch, a.BindingID, a.TeamRun, worker, a.Session, a.Generation, a.Model, a.Incarnation).Scan(&teamIssue)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return queueTaskLaunchExecution(ctx, tx, teamIssue, workerevent.TaskLaunchExecution{SourceIssue: a.Issue, Attempt: a.Attempt, Launch: a.Launch,
		Execution: report.LaunchExecution{BindingID: a.BindingID, TeamRun: a.TeamRun, ExecutionModel: &a.Model}})
}

func recordTaskExecutionEnd(ctx context.Context, tx pgx.Tx, worker claim.Token, session string, generation uint64, incarnation string, ended time.Time) error {
	ended = ended.UTC().Truncate(time.Microsecond)
	if session == "" {
		return nil
	}
	rows, err := tx.Query(ctx, `update task_agent_launches l set execution_ended_at = $4
		from task_issue_custody t where l.team_run = t.team_run and t.issue = l.issue
		  and l.claim_token = $1 and l.session = $2 and l.process_generation = $3
		  and l.process_locator->>'incarnation' = $5 and l.execution_ended_at is null
		returning t.issue, l.issue, l.attempt::text, l.launch, l.team_run::text, l.binding_id::text`,
		worker, session, generation, ended, incarnation)
	if err != nil {
		return err
	}
	type queuedExecution struct {
		teamIssue string
		payload   workerevent.TaskLaunchExecution
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (queuedExecution, error) {
		var q queuedExecution
		p := &q.payload
		p.Execution.EndedAt = &ended
		err := row.Scan(&q.teamIssue, &p.SourceIssue, &p.Attempt, &p.Launch, &p.Execution.TeamRun, &p.Execution.BindingID)
		return q, err
	})
	if err != nil {
		return err
	}
	for _, q := range queued {
		if err := queueTaskLaunchExecution(ctx, tx, q.teamIssue, q.payload); err != nil {
			return err
		}
	}
	return nil
}

func queueTaskLaunchExecution(ctx context.Context, tx pgx.Tx, teamIssue string, payload workerevent.TaskLaunchExecution) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3::jsonb, 0, now(), '')`, workerevent.TaskLaunchExecutionKind, teamIssue, string(body))
	return err
}

func recordOutsideTaskScopeEnd(ctx context.Context, tx pgx.Tx, saved SavedTaskLaunch, session string, ended time.Time) error {
	proof := &report.TaskScopeEnd{
		Kind: report.TaskScopeStopped, Session: session, Generation: saved.ProcessGeneration,
		At: ended.UTC().Truncate(time.Microsecond),
	}
	var teamIssue string
	err := tx.QueryRow(ctx, `update task_agent_launches l
		set execution_ended_at = coalesce(l.execution_ended_at, $8), scope_end = $9::jsonb
		from task_issue_custody t where t.team_run = l.team_run and t.issue <> l.issue
		  and l.issue = $1 and l.task_key = $2 and l.attempt = $3::uuid and l.launch = $4
		  and l.team_run = $5::uuid and l.binding_id = $6::uuid and l.claim_token = $7
		  and l.ended_at is not null and l.scope_end is null
		returning t.issue`, saved.Issue, saved.Task, saved.Attempt, saved.Launch, saved.TeamRun, saved.BindingID, saved.Claim, proof.At, proof).
		Scan(&teamIssue)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return queueTaskLaunchExecution(ctx, tx, teamIssue, workerevent.TaskLaunchExecution{
		SourceIssue: saved.Issue, Attempt: saved.Attempt, Launch: saved.Launch,
		Execution: report.LaunchExecution{TeamRun: saved.TeamRun, BindingID: saved.BindingID, ScopeEnd: proof},
	})
}

func (s *Store) RecordPreparedTaskExit(ctx context.Context, saved SavedTaskLaunch, observed runtime.Observation) error {
	prepared, loc := saved.PreparedPod, observed.Locator
	if observed.Kind != runtime.Gone || observed.Displaced || observed.At.IsZero() || loc.OutsideTask ||
		prepared == nil || prepared.OutsideTask || prepared.Sandbox == nil || loc.Sandbox == nil ||
		loc.Claim != saved.Claim || prepared.Claim != saved.Claim || loc.Incarnation != prepared.Incarnation ||
		*loc.Sandbox != *prepared.Sandbox || loc.Sandbox.Generation != saved.ProcessGeneration {
		return ErrTaskCustodyChanged
	}
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var held claim.Token
		err := tx.QueryRow(ctx, `select token from claims where token = $1 and issue = $2 and generation = $3
			and state = 'queued' and locator is null for update`, saved.Claim, saved.Issue, saved.ProcessGeneration).Scan(&held)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTaskCustodyChanged
		}
		if err != nil {
			return err
		}
		if err := resolvePreparedExecutionScope(ctx, tx, saved.Claim, &loc, observed.At, ""); err != nil {
			return err
		}
		var session string
		err = tx.QueryRow(ctx, `update task_agent_launches set ended_at = coalesce(ended_at, $7),
			process_generation = case when ($12 or checkout_refusal_generation = process_generation) and session = '' then 0 else process_generation end,
			process_locator = $6::jsonb, prepared_pod = null, checkout_refusal_generation = null
			where issue = $1 and attempt = $2::uuid and launch = $3 and binding_id = $4::uuid
			  and process_generation = $5 and task_key = $8 and team_run = $9::uuid and claim_token = $10
			  and ((process_locator is null and prepared_pod = $11::jsonb)
			    or (ended_at is not null and process_locator = $6::jsonb))
			returning session`, saved.Issue, saved.Attempt, saved.Launch, saved.BindingID, saved.ProcessGeneration,
			loc, observed.At, saved.Task, saved.TeamRun, saved.Claim, prepared,
			observed.Cause.Kind == runtime.DeathMissingCheckout).Scan(&session)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTaskCustodyChanged
		}
		if err != nil {
			return err
		}
		if session == "" {
			return nil
		}
		return recordTaskExecutionEnd(ctx, tx, saved.Claim, session, saved.ProcessGeneration, loc.Incarnation, observed.At)
	})
}

func (s *Store) RecordObservedTaskExit(ctx context.Context, saved SavedTaskLaunch, observed runtime.Observation) error {
	return s.recordObservedTaskExit(ctx, saved, observed)
}

// RecordTaskScopeEnd is for observations backed by the runtime's exact scope proof.
// A probe of the worker alone is only a process observation.
func (s *Store) RecordTaskScopeEnd(ctx context.Context, saved SavedTaskLaunch, observed runtime.Observation) error {
	loc := &observed.Locator
	if observed.Kind != runtime.Gone || observed.Displaced || observed.At.IsZero() || saved.ProcessGeneration == 0 ||
		saved.ProcessLocator == nil || !sameScopeLocator(saved.ProcessLocator, loc) {
		return ErrTaskCustodyChanged
	}
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		current, err := readSavedTaskLaunch(ctx, tx, saved.TaskLaunch, saved.TeamRun)
		if err != nil {
			return err
		}
		if current.BindingID != saved.BindingID || current.Claim != saved.Claim ||
			current.ProcessGeneration != saved.ProcessGeneration || !sameScopeLocator(current.ProcessLocator, loc) {
			return ErrTaskCustodyChanged
		}
		scope, err := lockExecutionScope(ctx, tx, saved.Claim, saved.ProcessGeneration)
		if errors.Is(err, ErrExecutionScopeChanged) {
			scope = runtime.ExecutionScope{Claim: saved.Claim, Generation: saved.ProcessGeneration, Locator: loc}
			err = tx.QueryRow(ctx, `select project, issue, tree from claims where token = $1`, saved.Claim).
				Scan(&scope.Project, &scope.Issue, &scope.Tree)
			if err == nil {
				err = OpenExecutionScope(ctx, tx, scope)
			}
		}
		if err != nil {
			return err
		}
		if scope.Locator == nil {
			scope.Locator = loc
			if err := OpenExecutionScope(ctx, tx, scope); err != nil {
				return err
			}
		}
		kind := runtime.ScopeEnded
		if loc.Tmux != nil {
			kind = runtime.ScopeLocalEnded
		}
		if err := ResolveExecutionScope(ctx, tx, runtime.ExecutionScopeEnd{
			Claim: scope.Claim, Generation: scope.Generation, StartBinding: scope.StartBinding, Locator: loc,
			Kind: kind, At: observed.At,
		}); err != nil {
			return err
		}
		ended := scope.EndedAt
		if ended.IsZero() {
			ended = observed.At
		}
		var session string
		err = tx.QueryRow(ctx, `update task_agent_launches set ended_at = coalesce(ended_at, $10)
			where issue = $1 and task_key = $2 and attempt = $3::uuid and launch = $4 and binding_id = $5::uuid
			  and team_run = $6::uuid and claim_token = $7 and process_generation = $8 and process_locator = $9::jsonb
			returning session`, current.Issue, current.Task, current.Attempt, current.Launch, current.BindingID,
			current.TeamRun, current.Claim, current.ProcessGeneration, current.ProcessLocator, observed.At).Scan(&session)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTaskCustodyChanged
		}
		if err != nil {
			return err
		}
		return recordOutsideTaskScopeEnd(ctx, tx, current, session, ended)
	})
}

func (s *Store) recordObservedTaskExit(ctx context.Context, saved SavedTaskLaunch, observed runtime.Observation) error {
	if observed.Kind != runtime.Gone && observed.Kind != runtime.NotRecordedProcess ||
		saved.ProcessLocator == nil || observed.Locator.Claim != saved.Claim ||
		observed.Locator.Incarnation != saved.ProcessLocator.Incarnation || observed.At.IsZero() {
		return ErrTaskCustodyChanged
	}
	checkoutMismatch := observed.Cause.Kind == runtime.DeathMissingCheckout
	if checkoutMismatch && (observed.Kind != runtime.Gone || observed.Displaced || observed.Locator.Sandbox == nil ||
		observed.Locator.Sandbox.Generation != saved.ProcessGeneration || !reflect.DeepEqual(&observed.Locator, saved.ProcessLocator)) {
		return ErrTaskCustodyChanged
	}
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var session string
		err := tx.QueryRow(ctx, `update task_agent_launches set ended_at = coalesce(ended_at, $7),
			process_generation = case when $9 and session = '' then 0 else process_generation end
			where issue = $1 and attempt = $2::uuid and launch = $3 and binding_id = $4::uuid
			  and process_generation = $5 and process_locator = $6::jsonb and task_key = $8 and team_run = $10::uuid
			  and claim_token = $11 returning session`,
			saved.Issue, saved.Attempt, saved.Launch, saved.BindingID, saved.ProcessGeneration, saved.ProcessLocator, observed.At, saved.Task,
			checkoutMismatch, saved.TeamRun, saved.Claim).Scan(&session)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTaskCustodyChanged
		}
		if err != nil {
			return err
		}
		if observed.Kind == runtime.Gone && !observed.Displaced && session != "" {
			return recordTaskExecutionEnd(ctx, tx, saved.Claim, session, saved.ProcessGeneration, observed.Locator.Incarnation, observed.At)
		}
		return nil
	})
}
