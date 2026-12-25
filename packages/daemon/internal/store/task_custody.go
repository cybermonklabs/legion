package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const TaskLaunchExecutionKind = "task_launch_execution"

type TaskLaunchExecution struct {
	SourceIssue string                 `json:"sourceIssue"`
	Attempt     string                 `json:"attempt"`
	Launch      uint64                 `json:"launch"`
	Execution   report.LaunchExecution `json:"execution"`
}

var ErrTaskCustodyChanged = errors.New("the saved task take or launch no longer matches")

type SavedTaskTake struct {
	Issue             string
	Task              string
	TeamRun           string
	RequestID         string
	ReadinessRevision int64
	Attempt           string
	TakeBasis         string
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

// IssueStopSource reads the exact issue key that holds this issue's local work.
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
			where c.issue = $1 and l.issue <> c.issue`, team)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
}

func (s *Store) PendingTaskTake(ctx context.Context, issue, task string) (SavedTaskTake, bool, error) {
	saved, err := ReadOnly(ctx, s.pool, "read the pending task take", func(ctx context.Context, tx pgx.Tx) (SavedTaskTake, error) {
		saved := SavedTaskTake{Issue: issue, Task: task}
		err := tx.QueryRow(ctx, `select c.team_run::text, r.request_id::text, r.readiness_revision, coalesce(r.take_basis::text, '')
			from task_take_requests r join task_issue_custody c on c.team_run = r.team_run
			where c.issue = $1 and r.issue = $1 and r.task_key = $2 and r.attempt is null and not r.refused`,
			issue, task).Scan(&saved.TeamRun, &saved.RequestID, &saved.ReadinessRevision, &saved.TakeBasis)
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
	return s.reserveTaskTake(ctx, issue, "", issue, task, revision, basis)
}

func (s *Store) ReserveOutsideTaskTake(ctx context.Context, teamIssue, teamRun, issue, task string, revision int64, basis string) (SavedTaskTake, error) {
	if teamIssue == issue || teamRun == "" || basis == "" {
		return SavedTaskTake{}, ErrTaskCustodyChanged
	}
	return s.reserveTaskTake(ctx, teamIssue, teamRun, issue, task, revision, basis)
}

func (s *Store) reserveTaskTake(ctx context.Context, teamIssue, teamRun, issue, task string, revision int64, basis string) (SavedTaskTake, error) {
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
		if _, err := tx.Exec(ctx, `insert into task_take_requests (issue, task_key, team_run, readiness_revision, take_basis)
			values ($1, $2, $3::uuid, $4, nullif($5, '')::jsonb) on conflict do nothing`,
			issue, task, saved.TeamRun, revision, basis); err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `select request_id::text, readiness_revision, coalesce(attempt::text, ''), coalesce(take_basis::text, '')
			from task_take_requests where issue = $1 and task_key = $2 and team_run = $3::uuid
			  and not refused and (readiness_revision = $4 or attempt is null)
			order by (attempt is null) desc limit 1`, issue, task, saved.TeamRun, revision).
			Scan(&saved.RequestID, &saved.ReadinessRevision, &saved.Attempt, &saved.TakeBasis)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTaskCustodyChanged
		}
		return err
	})
	return saved, err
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
	EndedAt           *time.Time
}

const taskLaunchRows = `select l.issue, l.task_key, l.attempt::text, l.launch, l.team_run::text, l.binding_id::text,
	l.claim_token, l.session, l.process_generation, l.process_locator, l.ended_at
	from task_agent_launches l `

func readTaskLaunch(row pgx.Row) (SavedTaskLaunch, error) {
	var l SavedTaskLaunch
	err := row.Scan(&l.Issue, &l.Task, &l.Attempt, &l.Launch, &l.TeamRun, &l.BindingID, &l.Claim,
		&l.Session, &l.ProcessGeneration, &l.ProcessLocator, &l.EndedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return SavedTaskLaunch{}, nil
	}
	return l, err
}

func (s *Store) LatestTaskLaunch(ctx context.Context, issue, task, attempt string) (SavedTaskLaunch, bool, error) {
	launch, err := ReadOnly(ctx, s.pool, "read the latest task launch", func(ctx context.Context, tx pgx.Tx) (SavedTaskLaunch, error) {
		return readTaskLaunch(tx.QueryRow(ctx, taskLaunchRows+`where l.issue = $1 and l.task_key = $2 and l.attempt = $3::uuid
			order by l.launch desc limit 1`, issue, task, attempt))
	})
	return launch, launch.BindingID != "", err
}

func (s *Store) TaskLaunches(ctx context.Context, issue, task string) ([]SavedTaskLaunch, error) {
	return taskLaunchList(ctx, s.pool, `where l.issue = $1 and l.task_key = $2`, issue, task)
}

func (s *Store) ActiveTaskLaunches(ctx context.Context, issue string) ([]SavedTaskLaunch, error) {
	return taskLaunchList(ctx, s.pool, `where l.issue = $1 and l.ended_at is null`, issue)
}

func (s *Store) TaskClaimLaunches(ctx context.Context, token claim.Token) ([]SavedTaskLaunch, error) {
	return taskLaunchList(ctx, s.pool, `where l.claim_token = $1 and l.ended_at is null`, token)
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
			select 1 from task_agent_launches
			where issue = $1 and claim_token = $2 and process_generation = $3
			  and process_locator = $4::jsonb and ended_at is null
		)`, c.Issue, c.Token, c.Generation, c.Locator).Scan(&held)
		return held, err
	})
}

func TaskClaimHeld(ctx context.Context, pool *Pool, token claim.Token) (bool, error) {
	return ReadOnly(ctx, pool, "read the claim’s task custody", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var held bool
		err := tx.QueryRow(ctx, `select exists (select 1 from task_agent_launches where claim_token = $1)`, token).Scan(&held)
		return held, err
	})
}

func (s *Store) AdmitTaskClaim(ctx context.Context, c supervise.Claim) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return upsertClaimAndWork(ctx, tx, c)
	})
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

func (s *Store) ClearUnstartedTaskProcess(ctx context.Context, token claim.Token, generation uint64) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update task_agent_launches l set process_generation = 0
			from claims c where c.token = l.claim_token and c.token = $1 and c.generation = $2
			and c.issue = l.issue and c.locator is null and c.state in ('launch_uncertain', 'failed') and l.process_generation = $2
			and l.session = '' and l.process_locator is null and l.ended_at is null`, token, generation)
		return err
	})
}

func (s *Store) EndUnstartedTaskLaunch(ctx context.Context, saved SavedTaskLaunch) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches set ended_at = coalesce(ended_at, now())
			where issue = $1 and task_key = $2 and attempt = $3::uuid and launch = $4 and binding_id = $5::uuid
			and team_run = $6::uuid and claim_token = $7 and process_generation = 0`,
			saved.Issue, saved.Task, saved.Attempt, saved.Launch, saved.BindingID, saved.TeamRun, saved.Claim)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}

func (s *Store) RecordTaskCheckoutMismatch(ctx context.Context, saved SavedTaskLaunch, generation uint64) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches l set ended_at = coalesce(l.ended_at, c.process_ended_at, now()), process_generation = 0
			from claims c join task_issue_custody team on team.issue = c.issue
			where c.token = l.claim_token and c.generation = $6 and team.team_run = l.team_run
			  and l.issue = $1 and l.task_key = $2 and l.attempt = $3::uuid and l.launch = $4 and l.binding_id = $5::uuid
			  and l.team_run = $7::uuid and l.claim_token = $8 and l.process_generation in (0, $6) and l.session = ''
			  and (c.locator is null and l.process_locator is null or
			       (c.issue = l.issue or l.ended_at is not null) and c.locator = l.process_locator and c.process_ended_generation = $6 and
			       c.process_ended_at is not null and l.process_locator->>'incarnation' = c.process_ended_incarnation)`,
			saved.Issue, saved.Task, saved.Attempt, saved.Launch, saved.BindingID, generation, saved.TeamRun, saved.Claim)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}

func (s *Store) ReserveTaskLaunch(ctx context.Context, launch claim.TaskLaunch, team string, worker claim.Token) (SavedTaskLaunch, error) {
	saved := SavedTaskLaunch{TaskLaunch: launch, TaskLaunchProof: claim.TaskLaunchProof{TeamRun: team}}
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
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
	err := tx.QueryRow(ctx, `select binding_id::text, claim_token, session, process_generation, process_locator, ended_at
		from task_agent_launches where issue = $1 and attempt = $2::uuid and launch = $3 and team_run = $4::uuid and task_key = $5`,
		launch.Issue, launch.Attempt, launch.Launch, team, launch.Task).
		Scan(&saved.BindingID, &saved.Claim, &saved.Session, &saved.ProcessGeneration, &saved.ProcessLocator, &saved.EndedAt)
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
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches l set process_generation = $5, process_locator = coalesce(l.process_locator, c.locator)
			from claims c, task_issue_custody team join issues i on i.key = team.issue
			where c.token = l.claim_token and c.issue = team.issue and c.generation = $5 and $5 > 0
			  and team.team_run = l.team_run
			  and (l.issue = team.issue or (c.project = lower(i.project) and c.tree = i.tree
			    and i.stopped_by = '' and i.status in ('in_progress', 'testing', 'needs_review', 'retro')
			    and exists (select 1 from slots where issue = i.key)))
			  and l.issue = $1 and l.attempt = $2::uuid and l.launch = $3 and l.binding_id = $4::uuid
			  and l.task_key = $6 and l.team_run = $7::uuid and l.claim_token = $8
			  and l.ended_at is null and l.process_generation in (0, $5)`,
			saved.Issue, saved.Attempt, saved.Launch, saved.BindingID, generation, saved.Task, saved.TeamRun, saved.Claim)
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

func saveTaskClaimProcess(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	if err := upsertClaimAndWork(ctx, tx, c); err != nil {
		return err
	}
	if a := c.TaskModelAnswer; a != nil {
		if err := recordTaskExecutionModel(ctx, tx, c.Token, *a); err != nil {
			return err
		}
	}
	if c.Locator == nil {
		return nil
	}
	if _, err := tx.Exec(ctx, `update task_agent_launches set process_locator = $3::jsonb
		where claim_token = $1 and process_generation = $2 and process_locator is null and ended_at is null`,
		c.Token, c.Generation, c.Locator); err != nil {
		return err
	}
	if ended := c.ProcessEnded.ObservedAt; !ended.IsZero() && !c.ProcessEndedAt().IsZero() {
		// A fresh-session transition may clear the session in the same claim write as the end.
		session := c.Session
		if session == "" {
			session = c.Abandoned.Session
		}
		return recordTaskExecutionEnd(ctx, tx, c.Token, session, c.ProcessEnded.Generation, c.ProcessEnded.Incarnation, ended)
	}
	return nil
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
	return queueTaskLaunchExecution(ctx, tx, teamIssue, TaskLaunchExecution{SourceIssue: a.Issue, Attempt: a.Attempt, Launch: a.Launch,
		Execution: report.LaunchExecution{BindingID: a.BindingID, TeamRun: a.TeamRun, ExecutionModel: &a.Model}})
}

func recordTaskExecutionEnd(ctx context.Context, tx pgx.Tx, worker claim.Token, session string, generation uint64, incarnation string, ended time.Time) error {
	ended = ended.UTC().Truncate(time.Microsecond)
	if session == "" {
		return nil
	}
	rows, err := tx.Query(ctx, `update task_agent_launches l set execution_ended_at = $4
		from task_issue_custody t where l.team_run = t.team_run
		  and l.claim_token = $1 and l.session = $2 and l.process_generation = $3
		  and l.process_locator->>'incarnation' = $5 and l.execution_ended_at is null
		returning t.issue, l.issue, l.attempt::text, l.launch, l.team_run::text, l.binding_id::text`,
		worker, session, generation, ended, incarnation)
	if err != nil {
		return err
	}
	type queuedExecution struct {
		teamIssue string
		payload   TaskLaunchExecution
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

func queueTaskLaunchExecution(ctx context.Context, tx pgx.Tx, teamIssue string, payload TaskLaunchExecution) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3::jsonb, 0, now(), '')`, TaskLaunchExecutionKind, teamIssue, string(body))
	return err
}

func (s *Store) RecordObservedTaskExit(ctx context.Context, saved SavedTaskLaunch, observed runtime.Observation) error {
	if observed.Kind != runtime.Gone && observed.Kind != runtime.NotRecordedProcess ||
		saved.ProcessLocator == nil || observed.Locator.Claim != saved.Claim ||
		observed.Locator.Incarnation != saved.ProcessLocator.Incarnation || observed.At.IsZero() {
		return ErrTaskCustodyChanged
	}
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches set ended_at = coalesce(ended_at, $7),
			process_generation = case when $9 and session = '' then 0 else process_generation end
			where issue = $1 and attempt = $2::uuid and launch = $3 and binding_id = $4::uuid
			  and process_generation = $5 and process_locator = $6::jsonb and task_key = $8 and team_run = $10::uuid`,
			saved.Issue, saved.Attempt, saved.Launch, saved.BindingID, saved.ProcessGeneration, saved.ProcessLocator, observed.At, saved.Task,
			observed.Cause.Kind == runtime.DeathMissingCheckout, saved.TeamRun)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		if observed.Kind == runtime.Gone && !observed.Displaced {
			return recordTaskExecutionEnd(ctx, tx, saved.Claim, saved.Session, saved.ProcessGeneration, observed.Locator.Incarnation, observed.At)
		}
		return nil
	})
}
