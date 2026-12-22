package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// LockRecoveryClaim holds the exact claim launch while the caller records its recovery.
// A claim write can run without the project barrier, so a scoped reader takes this lock too.
func LockRecoveryClaim(ctx context.Context, tx pgx.Tx, token claim.Token, project, issue, tree string,
	role claim.Role, launch uint64) (supervise.ClaimState, bool, error) {
	var state supervise.ClaimState
	err := tx.QueryRow(ctx, `select state from claims
		where token = $1 and project = $2 and issue = $3 and tree = $4 and role = $5 and generation = $6
		for no key update`, string(token), project, issue, tree, string(role), launch).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("lock recovery claim %s at launch %d: %w", token, launch, err)
	}
	return state, true, nil
}

// RecoveryMark reads an actual recovery step, not a standalone controller receipt.
func (s *Postgres) RecoveryMark(ctx context.Context, tx pgx.Tx, token claim.Token, c RecoveryCase) (RecoveryMark, bool, error) {
	var mark RecoveryMark
	var ended, told *time.Time
	err := tx.QueryRow(ctx, `select step, op, outcome, refusal, acting_launch, failed_launch, queued_at, ended_at, told_at
		from recoveries where claim = $1 and recovery = $2 and outcome is not null`, string(token), string(c)).Scan(
		&mark.Step, &mark.Op, &mark.Outcome, &mark.Refusal, &mark.ActingLaunch, &mark.FailedLaunch, &mark.QueuedAt, &ended, &told)
	if errors.Is(err, pgx.ErrNoRows) {
		return RecoveryMark{}, false, nil
	}
	if err != nil {
		return RecoveryMark{}, false, fmt.Errorf("read %s recovery of %s: %w", c, token, err)
	}
	if ended != nil {
		mark.EndedAt = *ended
	}
	if told != nil {
		mark.ToldAt = *told
	}
	return mark, true, nil
}

// QueueRecovery wins a step over a notice-only or an older finished mark.
// The caller that wins must commit the outbox row in this same transaction.
func (s *Postgres) QueueRecovery(ctx context.Context, tx pgx.Tx, token claim.Token, c RecoveryCase,
	step int, op SuperviseOp, failedLaunch uint64, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `insert into recoveries (claim, recovery, step, op, outcome, failed_launch, queued_at)
		values ($1, $2, $3, $4, 'queued', $5, $6)
		on conflict (claim, recovery) do update set
			step = excluded.step, op = excluded.op, outcome = excluded.outcome, refusal = '',
			acting_launch = 0, failed_launch = excluded.failed_launch, queued_at = excluded.queued_at, ended_at = null
		where (recoveries.outcome is null and excluded.step = 1)
		   or (recoveries.step < excluded.step and recoveries.outcome in ('ran', 'refused'))`,
		string(token), string(c), step, string(op), failedLaunch, at)
	if err != nil {
		return false, fmt.Errorf("queue %s recovery step %d of %s: %w", c, step, token, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) StartRecovery(ctx context.Context, tx pgx.Tx, token claim.Token, c RecoveryCase, step int, launch uint64) error {
	tag, err := tx.Exec(ctx, `update recoveries set outcome = 'acting', acting_launch = $4
		where claim = $1 and recovery = $2 and step = $3 and outcome in ('queued', 'acting')`,
		string(token), string(c), step, launch)
	return recoveryWrite(token, c, step, "start", tag.RowsAffected(), err)
}

// StartFallback records the next step before the first mutation it makes. A
// restart that sees this move must not compact the claim again.
func (s *Postgres) StartFallback(ctx context.Context, tx pgx.Tx, token claim.Token, c RecoveryCase, fromStep, toStep int, launch uint64) error {
	tag, err := tx.Exec(ctx, `update recoveries set step = $4, op = 'fresh_session', outcome = 'acting', acting_launch = $5
		where claim = $1 and recovery = $2 and step = $3 and outcome in ('queued', 'acting')`,
		string(token), string(c), fromStep, toStep, launch)
	return recoveryWrite(token, c, fromStep, "start fallback for", tag.RowsAffected(), err)
}

func (s *Postgres) EndRecovery(ctx context.Context, tx pgx.Tx, token claim.Token, c RecoveryCase,
	queuedStep, endedStep int, op SuperviseOp, outcome RecoveryOutcome, refusal string, endedAt time.Time) error {
	tag, err := tx.Exec(ctx, `update recoveries set step = $4, op = $5, outcome = $6, refusal = $7, ended_at = $8
		where claim = $1 and recovery = $2 and step = $3 and outcome in ('queued', 'acting')`,
		string(token), string(c), queuedStep, endedStep, string(op), string(outcome), refusal, endedAt)
	return recoveryWrite(token, c, queuedStep, "end", tag.RowsAffected(), err)
}

func recoveryWrite(token claim.Token, c RecoveryCase, step int, act string, rows int64, err error) error {
	if err != nil {
		return fmt.Errorf("%s %s recovery step %d of %s: %w", act, c, step, token, err)
	}
	if rows != 1 {
		return fmt.Errorf("%s %s recovery step %d of %s: the recovery no longer owns that step", act, c, step, token)
	}
	return nil
}

func (s *Postgres) SpendRecovery(ctx context.Context, tx pgx.Tx, token claim.Token, c RecoveryCase, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `update recoveries set outcome = 'spent', ended_at = $3
		where claim = $1 and recovery = $2 and outcome <> 'spent'`, string(token), string(c), at)
	if err != nil {
		return false, fmt.Errorf("spend %s recovery of %s: %w", c, token, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) ProviderOutageTold(ctx context.Context, tx pgx.Tx, project string, except claim.Token) (bool, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return false, err
	}
	var told bool
	err := tx.QueryRow(ctx, `select exists (select 1 from claims c join recoveries r on r.claim = c.token
		where c.project = $1 and c.token <> $2 and c.provider_error_run >= $3
		and r.recovery = 'provider-errors' and r.told_at is not null)`, project, string(except), ProviderErrorThreshold).Scan(&told)
	if err != nil {
		return false, fmt.Errorf("read whether another claim already reported the provider outage: %w", err)
	}
	return told, nil
}

// MarkProviderOutageTold records a controller notice that was actually queued.
// A standalone receipt does not advance the ladder if a legacy provider notice
// reported an outage before the first recovery step.
func (s *Postgres) MarkProviderOutageTold(ctx context.Context, tx pgx.Tx, token claim.Token, at time.Time) error {
	_, err := tx.Exec(ctx, `insert into recoveries (claim, recovery, told_at)
		values ($1, 'provider-errors', $2)
		on conflict (claim, recovery) do update set told_at = excluded.told_at`, string(token), at)
	if err != nil {
		return fmt.Errorf("record the provider-outage notice of %s: %w", token, err)
	}
	return nil
}

// EnqueueRecovery queues a non-worker ladder step and records its mark together.
func EnqueueRecovery(ctx context.Context, tx pgx.Tx, store Store, issue Issue, token claim.Token, role claim.Role,
	c RecoveryCase, step int, failedLaunch uint64, at time.Time) error {
	if c == RecoveryFailedWorker {
		return fmt.Errorf("queue recovery of %s: a failed-worker recovery needs the selected run", token)
	}
	ladder := RecoveryLadder(c)
	if step < 1 || step > len(ladder) {
		return fmt.Errorf("%s recovery of %s has no step %d", c, token, step)
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	named, err := SuperviseClaimNamed(project, issue.Key, role, token)
	if err != nil {
		return err
	}
	payload := SuperviseRequest{Op: ladder[step-1], Role: role, Claim: named, Tree: issue.Tree,
		Generation: issue.Generation, Recovery: &RecoveryRef{Case: c, Step: step}}
	return enqueueRecovery(ctx, tx, store, issue.Key, token, payload, failedLaunch, at)
}

// EnqueueFailedWorkerRecovery keeps the selected run, not the claim's last delivered task.
func EnqueueFailedWorkerRecovery(ctx context.Context, tx pgx.Tx, store Store, issue Issue, run Run, planTask string,
	failedLaunch uint64, at time.Time) error {
	if run.Mark != RunOpen || run.Ref.Issue() != issue.Key || run.Ref.Generation() != issue.Generation {
		return fmt.Errorf("queue recovery of %s: the failed worker's run is not open on its issue's generation", issue.Key)
	}
	if planTask != "" && run.Ref.Task().String() != planTask {
		return fmt.Errorf("queue recovery of %s: the failed worker's run is not of task %s", issue.Key, planTask)
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	token, ok := run.ClaimOf(project)
	if !ok {
		return fmt.Errorf("queue recovery of %s: the failed worker's run does not name a claim of its project", issue.Key)
	}
	payload := SuperviseRequest{
		Op: "fresh_session", Role: run.Role, Claim: token, Tree: issue.Tree,
		Generation: run.Ref.Generation(), PlanTask: planTask, Entry: run.Entry.Entry,
		Recovery: &RecoveryRef{Case: RecoveryFailedWorker, Step: 1, FailedLaunch: failedLaunch},
	}
	return enqueueRecovery(ctx, tx, store, issue.Key, token, payload, failedLaunch, at)
}

func enqueueRecovery(ctx context.Context, tx pgx.Tx, store Store, issue string, token claim.Token, payload SuperviseRequest,
	failedLaunch uint64, at time.Time) error {
	row, err := NewOutboxRow(issue, payload, at)
	if err != nil {
		return err
	}
	ref := payload.Recovery
	won, err := store.QueueRecovery(ctx, tx, token, ref.Case, ref.Step, payload.Op, failedLaunch, at)
	if err != nil || !won {
		return err
	}
	return store.Enqueue(ctx, tx, row)
}
