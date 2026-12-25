package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

func (s *Store) PendingTaskTake(ctx context.Context, issue, task string) (SavedTaskTake, bool, error) {
	saved, err := ReadOnly(ctx, s.pool, "read the pending task take", func(ctx context.Context, tx pgx.Tx) (SavedTaskTake, error) {
		saved := SavedTaskTake{Issue: issue, Task: task}
		err := tx.QueryRow(ctx, `select c.team_run::text, r.request_id::text, r.readiness_revision, coalesce(r.take_basis::text, '')
			from task_take_requests r join task_issue_custody c using (issue)
			where r.issue = $1 and r.task_key = $2 and r.attempt is null and not r.refused`,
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
	saved := SavedTaskTake{Issue: issue, Task: task}
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into task_issue_custody (issue) values ($1) on conflict (issue) do nothing`, issue); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select team_run::text from task_issue_custody where issue = $1 for update`, issue).Scan(&saved.TeamRun); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into task_take_requests (issue, task_key, readiness_revision, take_basis)
			values ($1, $2, $3, nullif($4, '')::jsonb) on conflict do nothing`, issue, task, revision, basis); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `select request_id::text, readiness_revision, coalesce(attempt::text, ''), coalesce(take_basis::text, '')
			from task_take_requests where issue = $1 and task_key = $2 and not refused and (readiness_revision = $3 or attempt is null)
			order by (attempt is null) desc limit 1`, issue, task, revision).
			Scan(&saved.RequestID, &saved.ReadinessRevision, &saved.Attempt, &saved.TakeBasis)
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
	Session           string
	ProcessGeneration uint64
	ProcessLocator    *runtime.Locator
	EndedAt           *time.Time
}

const taskLaunchRows = `select l.issue, l.task_key, l.attempt::text, l.launch, c.team_run::text, l.binding_id::text,
	l.claim_token, l.session, l.process_generation, l.process_locator, l.ended_at
	from task_agent_launches l join task_issue_custody c using (issue) `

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
			select 1 from task_agent_launches l join task_issue_custody t using (issue)
			join claims c on c.token = l.claim_token and c.issue = l.issue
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
			and c.locator is null and c.state in ('launch_uncertain', 'failed') and l.process_generation = $2
			and l.session = '' and l.process_locator is null and l.ended_at is null`, token, generation)
		return err
	})
}

func (s *Store) EndUnstartedTaskLaunch(ctx context.Context, saved SavedTaskLaunch) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches set ended_at = coalesce(ended_at, now())
			where issue = $1 and task_key = $2 and attempt = $3::uuid and launch = $4 and binding_id = $5::uuid
			and process_generation = 0 and session = ''`, saved.Issue, saved.Task, saved.Attempt, saved.Launch, saved.BindingID)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}

func (s *Store) RecordTaskCheckoutMismatch(ctx context.Context, saved SavedTaskLaunch, generation uint64) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches l set ended_at = coalesce(l.ended_at, c.process_ended_at, now()), process_generation = 0
			from claims c where c.token = l.claim_token and c.issue = l.issue and c.generation = $6
			  and l.issue = $1 and l.task_key = $2 and l.attempt = $3::uuid and l.launch = $4 and l.binding_id = $5::uuid
			  and l.process_generation in (0, $6) and l.session = ''
			  and (c.locator is null and l.process_locator is null or
			       c.locator = l.process_locator and c.process_ended_generation = $6 and
			       c.process_ended_at is not null and l.process_locator->>'incarnation' = c.process_ended_incarnation)`,
			saved.Issue, saved.Task, saved.Attempt, saved.Launch, saved.BindingID, generation)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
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
		var priorTask string
		var ended *time.Time
		err := tx.QueryRow(ctx, `select launch, task_key, ended_at from task_agent_launches where issue = $1 and attempt = $2::uuid order by launch desc limit 1`,
			launch.Issue, launch.Attempt).Scan(&previous, &priorTask, &ended)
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
			if _, err := tx.Exec(ctx, `insert into task_agent_launches (issue, task_key, attempt, launch, claim_token) values ($1, $2, $3::uuid, $4, $5)`,
				launch.Issue, launch.Task, launch.Attempt, launch.Launch, worker); err != nil {
				return err
			}
		}
		var storedTask string
		if err := tx.QueryRow(ctx, `select task_key, binding_id::text, claim_token, session, process_generation, process_locator, ended_at
			from task_agent_launches where issue = $1 and attempt = $2::uuid and launch = $3`,
			launch.Issue, launch.Attempt, launch.Launch).Scan(&storedTask, &saved.BindingID, &saved.Claim, &saved.Session,
			&saved.ProcessGeneration, &saved.ProcessLocator, &saved.EndedAt); err != nil {
			return err
		}
		if storedTask != launch.Task || worker != saved.Claim || saved.EndedAt != nil {
			return ErrTaskCustodyChanged
		}
		return nil
	})
	return saved, err
}

func (s *Store) RecordTaskSession(ctx context.Context, saved SavedTaskLaunch, session string) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches l set session = $7
			from task_issue_custody c where c.issue = l.issue and c.team_run = $5::uuid
			  and l.issue = $1 and l.attempt = $2::uuid and l.launch = $3 and l.task_key = $4 and l.binding_id = $6::uuid
			  and l.ended_at is null and (l.session = '' or l.session = $7)`,
			saved.Issue, saved.Attempt, saved.Launch, saved.Task, saved.TeamRun, saved.BindingID, session)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}

func (s *Store) BindTaskProcess(ctx context.Context, saved SavedTaskLaunch, generation uint64) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches l set process_generation = $5, process_locator = coalesce(l.process_locator, c.locator)
			from claims c where c.token = l.claim_token and c.issue = l.issue and c.generation = $5 and $5 > 0
			  and l.issue = $1 and l.attempt = $2::uuid and l.launch = $3 and l.binding_id = $4::uuid
			  and l.ended_at is null and l.process_generation in (0, $5) and l.task_key = $6`,
			saved.Issue, saved.Attempt, saved.Launch, saved.BindingID, generation, saved.Task)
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
			  and l.issue = $1 and l.attempt = $2::uuid and l.launch = $3 and l.binding_id = $4::uuid and l.task_key = $5
			  and (l.ended_at is not null or (l.process_generation > 0 and l.process_generation = c.process_ended_generation
			    and c.process_ended_at is not null and l.process_locator->>'incarnation' = c.process_ended_incarnation))`,
			saved.Issue, saved.Attempt, saved.Launch, saved.BindingID, saved.Task)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}

func saveTaskClaimProcess(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	if err := upsertClaimAndWork(ctx, tx, c); err != nil || c.Locator == nil {
		return err
	}
	_, err := tx.Exec(ctx, `update task_agent_launches set process_locator = $3::jsonb
		where claim_token = $1 and process_generation = $2 and process_locator is null and ended_at is null`,
		c.Token, c.Generation, c.Locator)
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
			  and process_generation = $5 and process_locator = $6::jsonb and task_key = $8`,
			saved.Issue, saved.Attempt, saved.Launch, saved.BindingID, saved.ProcessGeneration, saved.ProcessLocator, observed.At, saved.Task,
			observed.Cause.Kind == runtime.DeathMissingCheckout)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return err
	})
}
