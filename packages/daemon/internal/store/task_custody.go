package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

var ErrTaskCustodyChanged = errors.New("the saved task take or launch no longer matches")

type SavedTaskTake struct {
	Issue             string
	Task              string
	TeamRun           string
	RequestID         string
	ReadinessRevision int64
	Attempt           string
	OutsideBasis      string
}

func (s *Store) ReserveTaskTake(ctx context.Context, issue, task string, revision int64) (SavedTaskTake, error) {
	return s.reserveTaskTake(ctx, issue, "", issue, task, revision, "")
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
		err := tx.QueryRow(ctx, `select team_run::text from task_issue_custody where issue = $1`, teamIssue).Scan(&saved.TeamRun)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && teamRun != "" && saved.TeamRun != teamRun {
			return ErrTaskCustodyChanged
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into task_take_requests (issue, task_key, team_run, readiness_revision, outside_basis)
			values ($1, $2, $3::uuid, $4, nullif($5, '')::jsonb) on conflict do nothing`,
			issue, task, saved.TeamRun, revision, basis); err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `select request_id::text, readiness_revision, coalesce(attempt::text, ''), coalesce(outside_basis::text, '')
			from task_take_requests where issue = $1 and task_key = $2 and team_run = $3::uuid
			  and not refused and (readiness_revision = $4 or attempt is null)
			order by (attempt is null) desc limit 1`, issue, task, saved.TeamRun, revision).
			Scan(&saved.RequestID, &saved.ReadinessRevision, &saved.Attempt, &saved.OutsideBasis)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTaskCustodyChanged
		}
		return err
	})
	return saved, err
}

type TaskTeam struct {
	Tree     string
	Status   string
	Admitted bool
}

func ReadTaskTeam(ctx context.Context, pool *Pool, project, issue, run string) (TaskTeam, error) {
	return ReadOnly(pg.WithFirst(ctx), pool, "read the executing task team", func(ctx context.Context, tx pgx.Tx) (TaskTeam, error) {
		var team TaskTeam
		err := tx.QueryRow(ctx, `select i.tree, i.status,
			i.status in ('in_progress', 'testing', 'needs_review', 'retro') and exists (select 1 from slots where issue = i.key)
			from task_issue_custody c join issues i on i.key = c.issue
			where i.project = $1 and i.key = $2 and c.team_run::text = $3`,
			project, issue, run).Scan(&team.Tree, &team.Status, &team.Admitted)
		if errors.Is(err, pgx.ErrNoRows) {
			return TaskTeam{}, nil
		}
		return team, err
	})
}

type PendingOutsideTask struct {
	Source string
	Team   string
}

func PendingOutsideTasks(ctx context.Context, pool *Pool, project, source string) ([]PendingOutsideTask, error) {
	return ReadOnly(pg.WithFirst(ctx), pool, "read unanswered outside takes", func(ctx context.Context, tx pgx.Tx) ([]PendingOutsideTask, error) {
		rows, err := tx.Query(ctx, `select distinct r.issue, c.issue from task_take_requests r
			join task_issue_custody c on c.team_run = r.team_run join issues i on i.key = c.issue
			where r.attempt is null and not r.refused and r.outside_basis is not null
			  and i.project = $1 and ($2 = '' or r.issue = $2)`, project, source)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var pending []PendingOutsideTask
		for rows.Next() {
			var task PendingOutsideTask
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
	Placement         *report.Placement
	Session           string
	ProcessGeneration uint64
	EndedAt           *time.Time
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
		var ended *time.Time
		err := tx.QueryRow(ctx, `select launch, ended_at from task_agent_launches where issue = $1 and attempt = $2::uuid
			and team_run = $3::uuid order by launch desc limit 1 for update`, launch.Issue, launch.Attempt, team).Scan(&previous, &ended)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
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
	err := tx.QueryRow(ctx, `select binding_id::text, claim_token, placement, session, process_generation, ended_at
		from task_agent_launches where issue = $1 and attempt = $2::uuid and launch = $3 and team_run = $4::uuid and task_key = $5`,
		launch.Issue, launch.Attempt, launch.Launch, team, launch.Task).
		Scan(&saved.BindingID, &saved.Claim, &saved.Placement, &saved.Session, &saved.ProcessGeneration, &saved.EndedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return SavedTaskLaunch{}, ErrTaskCustodyChanged
	}
	return saved, err
}

func (s *Store) RecordTaskConfirmation(ctx context.Context, saved SavedTaskLaunch, placement report.Placement, session string) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches l set placement = $7::jsonb, session = $8
			where l.issue = $1 and l.attempt = $2::uuid and l.launch = $3 and l.task_key = $4 and l.team_run = $5::uuid
			  and l.binding_id = $6::uuid and l.ended_at is null and (l.placement is null or l.placement = $7::jsonb)
			  and (l.session = '' or l.session = $8) and l.claim_token = $9`,
			saved.Issue, saved.Attempt, saved.Launch, saved.Task, saved.TeamRun, saved.BindingID, placement, session, saved.Claim)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}

func (s *Store) BindTaskProcess(ctx context.Context, saved SavedTaskLaunch, generation uint64) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches l set process_generation = $5
			from claims c, task_issue_custody team join issues i on i.key = team.issue
			where c.token = l.claim_token and c.issue = l.issue and c.generation = $5 and $5 > 0
			  and c.project = lower(i.project) and c.tree = i.tree and team.team_run = l.team_run
			  and l.issue = $1 and l.attempt = $2::uuid and l.launch = $3 and l.binding_id = $4::uuid
			  and l.task_key = $6 and l.team_run = $7::uuid and l.claim_token = $8
			  and l.placement is not null and l.ended_at is null and l.process_generation in (0, $5)`,
			saved.Issue, saved.Attempt, saved.Launch, saved.BindingID, generation, saved.Task, saved.TeamRun, saved.Claim)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}

func (s *Store) EndUnstartedTaskLaunch(ctx context.Context, saved SavedTaskLaunch) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches set ended_at = coalesce(ended_at, clock_timestamp())
			where issue = $1 and task_key = $2 and attempt = $3::uuid and launch = $4 and team_run = $5::uuid
			  and binding_id = $6::uuid and claim_token = $7 and process_generation = 0`,
			saved.Issue, saved.Task, saved.Attempt, saved.Launch, saved.TeamRun, saved.BindingID, saved.Claim)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}

func (s *Store) RecordTaskProcessExit(ctx context.Context, saved SavedTaskLaunch) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches l set ended_at = coalesce(l.ended_at, c.process_ended_at)
			from claims c where c.token = l.claim_token and c.issue = l.issue
			  and l.issue = $1 and l.attempt = $2::uuid and l.launch = $3 and l.binding_id = $4::uuid
			  and l.task_key = $5 and l.team_run = $6::uuid and l.claim_token = $7
			  and (l.ended_at is not null or (l.process_generation > 0 and l.process_generation = c.process_ended_generation
			    and c.process_ended_at is not null and c.process_ended_incarnation <> ''))`,
			saved.Issue, saved.Attempt, saved.Launch, saved.BindingID, saved.Task, saved.TeamRun, saved.Claim)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}
