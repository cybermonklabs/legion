package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

var ErrTaskCustodyChanged = errors.New("the saved task take or launch no longer matches")

type SavedTaskTake struct {
	Issue             string
	Task              string
	TeamRun           string
	RequestID         string
	ReadinessRevision int64
	Attempt           string
}

func (s *Store) ReserveTaskTake(ctx context.Context, issue, task string, revision int64) (SavedTaskTake, error) {
	saved := SavedTaskTake{Issue: issue, Task: task}
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into task_issue_custody (issue) values ($1) on conflict (issue) do nothing`, issue); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select team_run::text from task_issue_custody where issue = $1 for update`, issue).Scan(&saved.TeamRun); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into task_take_requests (issue, task_key, readiness_revision) values ($1, $2, $3) on conflict do nothing`,
			issue, task, revision); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `select request_id::text, readiness_revision, coalesce(attempt::text, '')
			from task_take_requests where issue = $1 and task_key = $2 and not refused and (readiness_revision = $3 or attempt is null)
			order by (attempt is null) desc limit 1`, issue, task, revision).Scan(&saved.RequestID, &saved.ReadinessRevision, &saved.Attempt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTaskCustodyChanged
		}
		return err
	})
	return saved, err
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
			from task_issue_custody c where c.issue = r.issue and c.team_run = $3::uuid
			  and r.issue = $1 and r.task_key = $2 and r.request_id = $4::uuid and r.readiness_revision = $5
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
		var held string
		if err := tx.QueryRow(ctx, `select team_run::text from task_issue_custody where issue = $1 for update`, launch.Issue).Scan(&held); err != nil {
			return err
		}
		if held != team {
			return ErrTaskCustodyChanged
		}
		var previous uint64
		var ended *time.Time
		err := tx.QueryRow(ctx, `select launch, ended_at from task_agent_launches where issue = $1 and attempt = $2::uuid order by launch desc limit 1`,
			launch.Issue, launch.Attempt).Scan(&previous, &ended)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if launch.Launch != previous {
			if launch.Launch != previous+1 || previous != 0 && ended == nil {
				return ErrTaskCustodyChanged
			}
			if _, err := tx.Exec(ctx, `insert into task_agent_launches (issue, task_key, attempt, launch, claim_token) values ($1, $2, $3::uuid, $4, $5)`,
				launch.Issue, launch.Task, launch.Attempt, launch.Launch, worker); err != nil {
				return err
			}
		}
		var storedTask string
		if err := tx.QueryRow(ctx, `select task_key, binding_id::text, claim_token, placement, session, process_generation, ended_at
			from task_agent_launches where issue = $1 and attempt = $2::uuid and launch = $3`,
			launch.Issue, launch.Attempt, launch.Launch).Scan(&storedTask, &saved.BindingID, &saved.Claim, &saved.Placement, &saved.Session, &saved.ProcessGeneration, &saved.EndedAt); err != nil {
			return err
		}
		if storedTask != launch.Task || worker != saved.Claim || saved.EndedAt != nil {
			return ErrTaskCustodyChanged
		}
		return nil
	})
	return saved, err
}

func (s *Store) RecordTaskConfirmation(ctx context.Context, saved SavedTaskLaunch, placement report.Placement, session string) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches l set placement = $7::jsonb, session = $8
			from task_issue_custody c where c.issue = l.issue and c.team_run = $5::uuid
			  and l.issue = $1 and l.attempt = $2::uuid and l.launch = $3 and l.task_key = $4 and l.binding_id = $6::uuid
			  and l.ended_at is null and (l.placement is null or l.placement = $7::jsonb) and (l.session = '' or l.session = $8)`,
			saved.Issue, saved.Attempt, saved.Launch, saved.Task, saved.TeamRun, saved.BindingID, placement, session)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}

func (s *Store) BindTaskProcess(ctx context.Context, saved SavedTaskLaunch, generation uint64) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches l set process_generation = $5
			from claims c where c.token = l.claim_token and c.issue = l.issue and c.generation = $5 and $5 > 0
			  and l.issue = $1 and l.attempt = $2::uuid and l.launch = $3 and l.binding_id = $4::uuid
			  and l.placement is not null and l.ended_at is null and l.process_generation in (0, $5)`,
			saved.Issue, saved.Attempt, saved.Launch, saved.BindingID, generation)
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
			  and (l.ended_at is not null or (l.process_generation > 0 and l.process_generation = c.process_ended_generation
			    and c.process_ended_at is not null and c.process_ended_incarnation <> ''))`,
			saved.Issue, saved.Attempt, saved.Launch, saved.BindingID)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}
