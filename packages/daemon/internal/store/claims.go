package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

var _ supervise.Store = (*Store)(nil)

// ErrStaleWriter refuses a claim write that is older than the claim's row: the row is of a later
// launch generation, or the write would take the row to a tree that the claim's issue is not in.
var ErrStaleWriter = errors.New("the claim's row is newer than this write")

const claimColumnsHead = `select c.token, c.project, c.tree, c.issue, c.role, c.generation, `

// A claim that holds no operator_tree, as each claim of an earlier release does, joined its tree
// under the tree's current authority.
const (
	claimOperatorTree             = `coalesce(c.operator_tree, (select l.authority = 'operator' from tree_lifecycles l where l.project = c.project and l.tree = c.tree), false)`
	claimOperatorTreeBeforeColumn = `coalesce((select l.authority = 'operator' from tree_lifecycles l where l.project = c.project and l.tree = c.tree), false)`
)

const claimColumnsTail = `, c.session,
	c.session_file, c.locator, c.working_repository, c.working_repository_incarnation,
	c.state, c.failure, c.pod_end, c.failure_cause, c.failed_at, c.pending_cause, c.leak_check_cause,
	c.launch_failures, c.deaths, c.prompt_failures, c.prompt_retires,
	c.boot_token_hash, c.capability_hash, c.terminal_capability_hash, c.terminal_capability_generation,
	c.uncertain_streak, c.last_start_row, c.stopped_start_row, c.serving_generation,
	c.given_entry, c.served_entry, c.role_entries, c.handshake_entry, c.handshake_generation, c.handshake_queued_at,
	c.handshake_confirmed_at, c.serving_check_look, c.serving_check_opened_at, c.serving_retro_run,
	c.agent_secrets_enrollment, c.agent_secrets_enrollment_incarnation,
	coalesce(c.agent_secrets_registered_incarnation, ''),
	c.plugin_contract, c.plugin_relaunch_for, c.agent_resume_generation,
	coalesce(c.review_launch_head, ''), coalesce(c.review_launch_generation, 0), c.delivered_rows,
	c.last_turn_start, c.last_turn_end, c.message_mark_at, coalesce(c.sign_off_mark_row, 0), c.sign_off_mark_at,
	coalesce(c.sign_off_mark_entry, 0),
	c.last_death_cause, c.last_death_at, c.last_death_digest,
	c.last_start_failure, c.last_start_failure_at, c.last_start_failure_digest, c.last_ready,
	c.turn_outcomes, c.abandoned_session, c.ended_work, c.end_kept_task, c.release_stopped, c.session_run,
	c.update_round, c.update_reasons, c.update_repository, c.update_repository_round,
	c.update_opened_at, c.update_tasked_at, c.update_signalled_at, c.update_head, c.update_told_at,
	c.update_left_round, c.provider_error_run, c.death_charged,
	c.step_at, c.turn_started_at, c.step_tool, c.step_call_id, c.step_args_bytes,
	c.step_args_hash, c.step_started_at, c.step_ended_at,
	c.activity_at, c.activity_background, c.activity_background_since, c.activity_kinds, c.activity_next_reminder_at,
	c.start_phase, c.start_generation, c.start_plan_task, c.session_agent, c.launch_failure_times, c.readmissions,
	c.completed_phase_session, c.completed_phase_generation, c.completed_phase_name, c.completed_phase_task, c.completed_phase_entry,
	c.work_revision, c.work_revision_op, c.completed_phase_revision,
	c.process_ended_at, c.process_ended_generation, c.process_turn_start, c.process_turn_closed_at,
	c.process_turn_end_before, c.start_owed_since, c.process_ended_incarnation, c.start_owed_generation,
	c.pod_replacement_operation, c.pod_replacement_incarnation, c.pod_replacement_pod_uid,
	coalesce((select l.role_profile from claim_launches l where l.claim = c.token order by l.generation desc limit 1), ''),
	d.delivery_id, d.task, d.phase, d.generation, d.entry, d.check_look, d.check_opened_at, d.retro_run,
	d.queued_at, d.delivered_at, d.marked_by, d.confirmed_at, d.interrupted, d.prompted, d.out_of_memory,
	d.send_failures, d.last_send_failure_at, d.last_send_error,
	d.kept_decisions, d.provider_error_retries, d.provider_error_note, d.resume, d.design_news,
	d.carried_news, coalesce(d.carried_ran, false), coalesce(d.news_only, false), d.round_named, d.start_at, coalesce(d.look_id, ''), coalesce(d.agent, ''),
	coalesce(d.plan_task, ''), coalesce(d.branch, ''), coalesce(d.role, ''), coalesce(d.wait_id, ''),
	coalesce(d.phase_assignment_id, ''), coalesce(d.phase_assignment_entry, 0), coalesce(d.phase_assignment_revision, 0), c.wake_place,
	c.answered_model, c.start_obligation, d.shim_record, d.plugin_contract_floor, d.owner_step, coalesce(d.prompt_reason, ''), c.over,
	d.answered_failures, d.task_launch, coalesce(c.native_task_start_binding::text, '')`

const claimColumns = claimColumnsHead + claimOperatorTree + claimColumnsTail + `, c.boot_relaunch_owed, c.exhausted_at, c.architect_exit_streak, c.architect_exit_step, c.end_cause`
const claimFrom = ` from claims c left join pending_task_deliveries d on d.claim_token = c.token`
const claimSelect = claimColumns + claimFrom

// The write may join an outer transaction, including one carrying worker
// events. A successful savepoint alone cannot authorize a credential.
func guardClaimCommit(ctx context.Context) {
	if valid := runtime.HarnessRetirementFrom(ctx); valid != nil {
		// A joined write's own deadline context ends with its savepoint.
		// Use the committing transaction's lifetime and the original proof.
		pg.CheckAtCommit(ctx, func(committing context.Context) error {
			return runtime.CheckHarnessRetirement(runtime.WithHarnessRetirement(committing, valid))
		})
	}
}

// Unmarked rows retain their original session JSON. The handoff has no
// boot authority and is never indexed as a credential.
type storedSessionRun struct {
	supervise.SessionRun
	Handoff                *runtime.HarnessHandoff      `json:"prepared_handoff,omitempty"`
	BoundHarness           *runtime.HarnessHandoff      `json:"bound_harness,omitempty"`
	PendingEnrollment      *supervise.EnrollmentReceipt `json:"pending_enrollment,omitempty"`
	OwnerRevision          string                       `json:"owner_revision,omitempty"`
	EnrollmentCompensating bool                         `json:"enrollment_compensating,omitempty"`
}

func (s *Store) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	var over bool
	var wrote error
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		guardClaimCommit(ctx)
		over, wrote = s.putClaim(ctx, tx, c)
		return wrote
	}); err != nil {
		if wrote == nil {
			return false, fmt.Errorf("put claim %s: %w", c.Token, err)
		}
		return false, err
	}
	return over, nil
}

func (s *Store) PutClaimActivity(ctx context.Context, token claim.Token, generation uint64, a claim.SessionActivity) (bool, error) {
	if generation > math.MaxInt64 {
		return false, nil
	}
	var reminder *time.Time
	if a.Phase.NextReminderAt != nil && !a.Phase.NextReminderAt.IsZero() {
		at := a.Phase.NextReminderAt.UTC()
		reminder = &at
	}
	at := a.At.UTC()
	if received := time.Now().UTC(); at.After(received) {
		at = received
	}
	var known bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `with reported as (
			update claims set activity_at = $2, activity_background = $3,
				activity_background_since = case when not $3 then null
					when activity_background then coalesce(activity_background_since, activity_at, $2) else $2 end,
				activity_kinds = $4, activity_next_reminder_at = $5, updated_at = now()
			where token = $1 and generation = $6 and (activity_at is null or activity_at <= $2) returning token),
		ended as (
			update claims set activity_background_since = activity_at
			where token = $1 and generation = $6 and not $3 and activity_at > $2
				and activity_background and activity_background_since <= $2 returning token)
			select exists (select 1 from claims where token = $1 and generation = $6)`,
			string(token), at, a.BackgroundWork.Running,
			strings.Join(a.BackgroundWork.KnownKinds(), ","), reminder, int64(generation),
		).Scan(&known)
	})
	if err != nil {
		return false, fmt.Errorf("put the activity of claim %s: %w", token, err)
	}
	return known, nil
}

func (s *Store) PutClaimStep(ctx context.Context, token claim.Token, step supervise.StepRecord) (bool, error) {
	var known bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `with stepped as (
			update claims set step_at = coalesce($2, step_at),
				turn_started_at = coalesce($3, turn_started_at),
				step_tool = case when $5 = '' then step_tool else $4 end,
				step_call_id = case when $5 = '' then step_call_id else $5 end,
				step_args_bytes = case when $5 = '' then step_args_bytes else $6 end,
				step_args_hash = case when $5 = '' then step_args_hash else $7 end,
				step_started_at = case when $5 = '' then step_started_at else $8 end,
				step_ended_at = case when $5 = '' then step_ended_at else $9 end,
				updated_at = now()
			where token = $1 and ($2::timestamptz is null or step_at is null or step_at <= $2)
			returning token)
			select exists (select 1 from claims where token = $1)`,
			string(token), instant(step.At.UTC()), instant(step.TurnStartedAt.UTC()),
			step.Tool, step.CallID, step.ArgsBytes, step.ArgsHash,
			instant(step.StartedAt.UTC()), instant(step.EndedAt.UTC()),
		).Scan(&known)
	})
	if err != nil {
		return false, fmt.Errorf("put the step of claim %s: %w", token, err)
	}
	return known, nil
}

func (s *Store) ClaimStep(ctx context.Context, token claim.Token) (supervise.StepRecord, error) {
	var (
		step                   supervise.StepRecord
		stepAt, turnStarted    *time.Time
		stepStarted, stepEnded *time.Time
	)
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select step_at, turn_started_at, step_tool, step_call_id,
			step_args_bytes, step_args_hash, step_started_at, step_ended_at from claims where token = $1`,
			string(token)).Scan(&stepAt, &turnStarted, &step.Tool, &step.CallID,
			&step.ArgsBytes, &step.ArgsHash, &stepStarted, &stepEnded)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return supervise.StepRecord{}, nil
	}
	if err != nil {
		return supervise.StepRecord{}, fmt.Errorf("read the step of claim %s: %w", token, err)
	}
	step.At, step.TurnStartedAt = orZero(stepAt), orZero(turnStarted)
	step.StartedAt, step.EndedAt = orZero(stepStarted), orZero(stepEnded)
	return step, nil
}

func (s *Store) ClaimActivity(ctx context.Context, token claim.Token, generation uint64) (supervise.ActivityReport, bool, error) {
	if generation > math.MaxInt64 {
		return supervise.ActivityReport{}, false, nil
	}
	var (
		reportedAt, since *time.Time
		report            supervise.ActivityReport
		kinds             string
	)
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select activity_at, activity_background, activity_background_since, activity_kinds from claims
			where token = $1 and generation = $2`, string(token), int64(generation)).Scan(&reportedAt, &report.Background, &since, &kinds)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return supervise.ActivityReport{}, false, nil
	}
	if err != nil {
		return supervise.ActivityReport{}, false, fmt.Errorf("read the activity of claim %s at generation %d: %w", token, generation, err)
	}
	if reportedAt == nil {
		return supervise.ActivityReport{}, false, nil
	}
	report.At, report.BackgroundSince = *reportedAt, orZero(since)
	if kinds != "" {
		report.Kinds = strings.Split(kinds, ",")
	}
	return report, true, nil
}

func (s *Store) putClaim(ctx context.Context, tx pgx.Tx, c supervise.Claim) (bool, error) {
	over, _, err := s.putClaimRow(ctx, tx, c, true)
	return over, err
}

func (s *Store) architectFailureAtLimit(c supervise.Claim) *architectFailurePublication {
	p := s.architectFailures.Load()
	if p == nil || p.limit <= 0 || c.Role != claim.RoleArchitect || c.Issue == "" ||
		!p.atLimit(c.Budgets.LaunchFailures) && !p.atLimit(c.Budgets.Deaths) {
		return nil
	}
	return p
}

func (p *architectFailurePublication) atLimit(count int) bool {
	return count > 0 && count%p.limit == 0
}

type lockedOwnerKey struct{}

func (s *Store) putClaimRow(ctx context.Context, tx pgx.Tx, c supervise.Claim, oldEndIsDone bool) (over, stale bool, err error) {
	if err := clearAtEpoch(ctx, tx, c); err != nil {
		return false, false, err
	}
	row, err := lockedEnrollmentClaim(ctx, tx, c.Token)
	missing := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !missing {
		return false, false, err
	}
	if missing {
		row = supervise.Claim{}
	} else {
		if supervise.NeedsSocketCheck(ctx, c) {
			if err := supervise.CheckSocketWrite(ctx, c, row); err != nil {
				return false, false, err
			}
		}
		// A concurrent first insert cannot turn an absent-row read into
		// permission to overwrite the winner of the insert race.
		ctx = context.WithValue(ctx, lockedOwnerKey{}, true)
	}
	save := upsertClaimAndWork
	if c.Issue != "" {
		var taskClaim bool
		err := tx.QueryRow(ctx, `select exists (select 1 from task_agent_launches where claim_token = $1)`, c.Token).Scan(&taskClaim)
		if err != nil {
			return false, false, err
		}
		if taskClaim {
			save = saveTaskClaimProcess
		}
	}
	holders, left := s.queuesRoleHolders(c), s.queuesLeftSessionRelease(c)
	worker := s.queuesWorker(c)
	failure := s.architectFailureAtLimit(c)
	news := s.newsLookOf(c)
	fast := !holders && !left && worker == nil && failure == nil && news == nil && c.Locator != nil && c.ProcessEndedAt().IsZero() && c.Generation >= row.Generation
	var stored storedClaim
	if !fast {
		stored, err = lockedClaim(ctx, tx, c)
		if err != nil {
			return false, false, fmt.Errorf("put claim %s: %w", c.Token, err)
		}
		// A completed process may report its stop again after a replacement.
		// A delivery or socket write still needs its original owner.
		staleEnd := staleProcessEnd(c, stored)
		if oldEndIsDone && !supervise.NeedsSocketCheck(ctx, c) && runtime.HarnessRetirementFrom(ctx) == nil &&
			(staleEnd && c.RunsNothing() || c.Generation < stored.generation && replaysPauseStop(ctx, c)) {
			return stored.over, true, nil
		}
		if c.Generation < stored.generation {
			return false, false, errors.Join(staleWriter(c, stored), runtime.ErrHarnessRetirementChanged)
		}
		if staleEnd {
			return false, false, runtime.ErrHarnessRetirementChanged
		}
	}
	committed, err := supervise.PrepareClaimOwner(ctx, &c, row)
	if err != nil {
		return false, false, err
	}
	over, err = save(ctx, tx, c)
	if err != nil {
		return false, false, err
	}
	if fast {
		if committed != nil {
			pg.OnCommitFirst(ctx, committed)
		}
		return over, false, nil
	}
	if failure != nil && stored.role == claim.RoleArchitect && !over {
		if stored.launchFailures < c.Budgets.LaunchFailures && failure.atLimit(c.Budgets.LaunchFailures) {
			if err := failure.queue(ctx, tx, c, false); err != nil {
				return false, false, fmt.Errorf("queue the launch failure notice of %s: %w", c.Token, err)
			}
		}
		if stored.deaths < c.Budgets.Deaths && failure.atLimit(c.Budgets.Deaths) {
			if err := failure.queue(ctx, tx, c, true); err != nil {
				return false, false, fmt.Errorf("queue the death notice of %s: %w", c.Token, err)
			}
		}
	}
	if news != nil && supervise.IsGone(stored.state) && !over {
		if err := news(ctx, tx, c.Tree); err != nil {
			return false, false, fmt.Errorf("put claim %s: queue the look at the news of tree %s, since the claim left %s: %w", c.Token, c.Tree, stored.state, err)
		}
	}
	if holders && (roleHolder(c.State, c.Session) != roleHolder(stored.state, stored.session) || over != stored.over) {
		queued, err := EnqueueRoleHolders(ctx, tx, c.Project, c.Issue, time.Now().UTC())
		if err != nil {
			return false, false, fmt.Errorf("put claim %s: %w", c.Token, err)
		}
		if queued {
			pg.OnCommit(ctx, func() { s.wakeRoleHolders(c.Issue) })
		}
	}
	if worker != nil {
		if err := queueClaimWorker(ctx, tx, worker, c, stored); err != nil {
			return false, false, err
		}
	}
	if left && stored.session != "" && c.Session != stored.session {
		if err := enqueueLeftSessionRelease(ctx, tx, c.Issue, stored.session, time.Now().UTC()); err != nil {
			return false, false, fmt.Errorf("put claim %s: %w", c.Token, err)
		}
		pg.OnCommit(ctx, func() { s.wakeLeftSessionRelease(c.Issue) })
	}
	if committed != nil {
		pg.OnCommitFirst(ctx, committed)
	}
	return over, false, nil
}

type storedClaim struct {
	state          supervise.ClaimState
	session        string
	over           bool
	hasProcess     bool
	role           claim.Role
	generation     uint64
	tree           string
	incarnation    string
	launchFailures int
	deaths         int
}

func lockedClaim(ctx context.Context, tx pgx.Tx, c supervise.Claim) (storedClaim, error) {
	var stored storedClaim
	var storedState, session *string
	err := tx.QueryRow(ctx, `select state, session, over, locator is not null, role, generation, tree,
		coalesce(locator->>'incarnation', ''), launch_failures, deaths from claims where token = $1 for update`,
		string(c.Token)).Scan(&storedState, &session, &stored.over, &stored.hasProcess, &stored.role, &stored.generation, &stored.tree,
		&stored.incarnation, &stored.launchFailures, &stored.deaths)
	if errors.Is(err, pgx.ErrNoRows) {
		return stored, nil
	}
	if err != nil {
		return storedClaim{}, fmt.Errorf("read the row of %s: %w", c.Token, err)
	}
	if storedState != nil {
		stored.state = supervise.ClaimState(*storedState)
	}
	if session != nil {
		stored.session = *session
	}
	return stored, nil
}

func staleWriter(c supervise.Claim, stored storedClaim) error {
	return refusedRow(supervise.RuleStaleWriter, "put claim %s at generation %d in tree %s over generation %d in tree %s: %w",
		c.Token, c.Generation, c.Tree, stored.generation, stored.tree, ErrStaleWriter)
}

func upsertClaim(ctx context.Context, tx pgx.Tx, c supervise.Claim) (bool, error) {
	if replaysPauseStop(ctx, c) {
		c.BootRelaunchOwed, c.BootRelaunchCancelled = false, false
	}
	for _, fit := range []struct {
		what  string
		value uint64
	}{
		{"generation", c.Generation},
		{"serving generation", c.ServingGeneration},
		{"handshake's generation", c.Handshake.Generation},
		{"generation of its resume by Oh My Pi's own lookup", c.AgentResumeGeneration},
		{"generation of its reviewer's launch head", c.ReviewLaunchGeneration},
		{"serving retro run", uint64(c.ServingRetroRun)},
		{"start's run", c.Start.Generation},
		{"generation of the process whose end it records", c.ProcessEnded.Generation},
		{"generation of the start it is owed", c.StartOwedGeneration},
	} {
		if fit.value > math.MaxInt64 {
			return false, refusedRow(supervise.RuleBigintFit, "put claim %s: its %s %d does not fit a bigint", c.Token, fit.what, fit.value)
		}
	}
	if column, unfit := unfitInt4(claimInt4Columns(c)); unfit {
		return false, refusedRow(supervise.RuleInt4Fit, "put claim %s: %s %d does not fit an integer column", c.Token, column.name, column.value)
	}
	var locator []byte
	if c.Locator != nil {
		encoded, err := json.Marshal(c.Locator)
		if err != nil {
			return false, refusedRow(supervise.RuleJSONEncode, "put claim %s: encode its locator: %w", c.Token, err)
		}
		locator = encoded
	}
	outcomes := []byte("[]")
	if len(c.TurnOutcomes) > 0 {
		encoded, err := json.Marshal(c.TurnOutcomes)
		if err != nil {
			return false, refusedRow(supervise.RuleJSONEncode, "put claim %s: encode its turn outcomes: %w", c.Token, err)
		}
		outcomes = encoded
	}
	var abandoned []byte
	if c.Abandoned.Session != "" {
		encoded, err := json.Marshal(c.Abandoned)
		if err != nil {
			return false, refusedRow(supervise.RuleJSONEncode, "put claim %s: encode its abandoned session: %w", c.Token, err)
		}
		abandoned = encoded
	}
	var endedWork []byte
	if c.EndedWork.Cause != "" {
		encoded, err := json.Marshal(c.EndedWork)
		if err != nil {
			return false, refusedRow(supervise.RuleJSONEncode, "put claim %s: encode what its last let-go ended: %w", c.Token, err)
		}
		endedWork = encoded
	}
	var endCause []byte
	if c.EndCause.Kind != "" {
		encoded, err := json.Marshal(c.EndCause)
		if err != nil {
			return false, refusedRow(supervise.RuleJSONEncode, "put claim %s: encode the cause of its last end: %w", c.Token, err)
		}
		endCause = encoded
	}
	sessionRun, err := json.Marshal(storedSessionRun{SessionRun: c.SessionRun, OwnerRevision: c.OwnerRevision, Handoff: c.Handoff, BoundHarness: c.BoundHarness})
	if err != nil {
		return false, refusedRow(supervise.RuleJSONEncode, "put claim %s: encode its session's run: %w", c.Token, err)
	}
	roleEntries, err := supervise.EncodeRoleEntries(c.RoleEntries)
	if err != nil {
		return false, refusedRow(supervise.RuleJSONEncode, "put claim %s: encode the entries of its other roles: %w", c.Token, err)
	}
	var enrollmentID, enrollmentIncarnation *string
	if c.Enrollment != nil {
		enrollmentID = &c.Enrollment.ID
		if c.Enrollment.Incarnation != "" {
			enrollmentIncarnation = &c.Enrollment.Incarnation
		}
	}
	var retiringID, retiringIncarnation *string
	if prior := c.RetiringEnrollment; prior != nil {
		retiringID, retiringIncarnation = &prior.ID, &prior.Incarnation
	}
	receipt, attach := supervise.EnrollmentAttachment(ctx)
	previousRegistration := supervise.PreviousRegistration(ctx, c)
	delivered := c.DeliveredRows
	if delivered == nil {
		delivered = []int64{}
	}
	launchFailureTimes := c.LaunchFailureTimes
	if launchFailureTimes == nil {
		launchFailureTimes = []time.Time{}
	}
	readmissions := []byte("{}")
	if len(c.Readmissions) > 0 {
		if readmissions, err = json.Marshal(c.Readmissions); err != nil {
			return false, fmt.Errorf("put claim %s: encode its re-admissions: %w", c.Token, err)
		}
	}
	var wakePlace []byte
	if c.WakePlace != nil {
		wakePlace, err = json.Marshal(storedWakePlace{SavedPlace: *c.WakePlace, ClaimState: string(c.State), ClaimGeneration: int64(c.Generation)})
		if err != nil {
			return false, refusedRow(supervise.RuleJSONEncode, "put claim %s: encode its wake position: %w", c.Token, err)
		}
	}
	var answeredModel []byte
	if c.AnsweredModel != "" {
		answeredModel, err = json.Marshal(storedAnswer{Model: c.AnsweredModel, ClaimSession: c.Session,
			ClaimState: string(c.State), ClaimGeneration: int64(c.Generation)})
		if err != nil {
			return false, refusedRow(supervise.RuleJSONEncode, "put claim %s: encode its answered model: %w", c.Token, err)
		}
	}
	startObligation := []byte("{}")
	if c.Start.Obligation != (supervise.StartObligation{}) {
		if !c.Start.Obligation.Valid() {
			return false, fmt.Errorf("put claim %s: incomplete start obligation", c.Token)
		}
		if startObligation, err = json.Marshal(c.Start.Obligation); err != nil {
			return false, fmt.Errorf("put claim %s: encode its start obligation: %w", c.Token, err)
		}
	}
	repository, repositoryRound := roundRepositoryColumns(c)
	working, workingIncarnation := workingRepositoryColumns(c)
	var endedSignOff int64
	if c.SignOffMarkAt.IsZero() {
		endedSignOff = c.SignOffMarkRow
	}
	var over bool
	err = tx.QueryRow(ctx, `with launched as (insert into claim_launches (claim, generation, role_profile)
		select $1::text, $6::bigint, nullif($87::text, '') where $10::jsonb is not null and $6::bigint > 0 on conflict do nothing)
		insert into claims (token, project, tree, issue, role, generation, operator_tree,
		session, session_file, locator, state, failure, launch_failures, deaths, prompt_failures, prompt_retires,
		boot_token_hash, capability_hash, uncertain_streak, last_start_row,
		serving_generation, given_entry, served_entry, agent_secrets_enrollment, agent_secrets_enrollment_incarnation,
		agent_secrets_registered_incarnation,
		plugin_contract, plugin_relaunch_for, agent_resume_generation, delivered_rows,
		last_turn_start, last_turn_end,
		last_death_cause, last_start_failure, last_ready, turn_outcomes, abandoned_session,
		update_round, update_reasons, update_opened_at, update_tasked_at, update_signalled_at,
		update_head, update_told_at,
		update_left_round, provider_error_run, serving_check_look, serving_check_opened_at, serving_retro_run, death_charged,
		pod_end, failure_cause, failed_at, pending_cause, leak_check_cause, ended_work,
		handshake_entry, handshake_generation, handshake_queued_at, handshake_confirmed_at,
		update_repository, update_repository_round,
		working_repository, working_repository_incarnation,
		last_death_at, last_start_failure_at, last_death_digest, last_start_failure_digest, session_run,
		review_launch_head, review_launch_generation,
		start_phase, start_generation, start_plan_task, session_agent, role_entries, launch_failure_times, readmissions,
		starting_since,
		process_ended_at, process_ended_generation, process_turn_start, process_turn_closed_at, process_turn_end_before,
		start_owed_since, process_ended_incarnation, start_owed_generation, end_kept_task, wake_place, answered_model, start_obligation,
		release_stopped, terminal_capability_hash, terminal_capability_generation, stopped_start_row, native_task_start_binding, boot_relaunch_owed,
		exhausted_at, architect_exit_streak, architect_exit_step, end_cause)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, nullif($89::text, ''),
		$26, $27, $28, $29, $30, $31, $32, $33, $34, $35, $36, $37, $38, $39, $40, $41, $42, $43, $44, $45, $46, $47, $48, $49, $50, $51, $52, $53,
		$54, $55, $56, $57, $58, $59, $60, $61, $62, $63, $64, $65, $66, $67, $68, $69, $70, $71, $72, $73, $74, $75::jsonb, $76, $77,
		case when $11 = any($78::text[]) then now() end,
		$79, $80, $81, $82, $83, $84, $85, $86, $90, $91::jsonb, $92::jsonb, $93::jsonb, $94, $95, $96, $97, nullif($98::text, '')::uuid, $99, $101, $102, $103, $104::jsonb)
		on conflict (token) do update set
		-- Of the six columns an index of claims reads that this write sets, the five below keep their
		-- stored datum where the write sends the same value: PostgreSQL makes an update HOT only
		-- where each indexed column's stored and new datum are equal byte for byte, and a long
		-- session, issue or tree is stored out of line, so the same text sent again differs from the
		-- stored toast pointer and would make every whole-row write of that claim non-HOT
		-- (TestALongSessionsWholeRowWriteStaysHOT). A changed value, such as a tree the claim is moved
		-- to, is written. role, which claims_architect reads, is written as sent: a role's name is a
		-- short word, which PostgreSQL stores inline, so the same role sent again is the same datum.
		project = case when claims.project = excluded.project then claims.project else excluded.project end,
		tree = case when claims.tree = excluded.tree then claims.tree else excluded.tree end,
		-- The mark says that the claim's own tree was opened again, so it does not follow the claim into another.
		tree_left = case when claims.tree = excluded.tree then claims.tree_left else false end,
		issue = case when claims.issue = excluded.issue then claims.issue else excluded.issue end,
		role = excluded.role, generation = excluded.generation, operator_tree = excluded.operator_tree,
		session = case when claims.session = excluded.session then claims.session else excluded.session end,
		session_file = excluded.session_file,
		locator = excluded.locator, state = excluded.state, failure = excluded.failure,
		pod_end = excluded.pod_end,
		launch_failures = excluded.launch_failures, deaths = excluded.deaths,
		prompt_failures = excluded.prompt_failures,
		prompt_retires = excluded.prompt_retires,
		boot_token_hash = case when claims.boot_token_hash is not distinct from excluded.boot_token_hash
			then claims.boot_token_hash else excluded.boot_token_hash end,
		capability_hash = excluded.capability_hash, uncertain_streak = excluded.uncertain_streak,
		terminal_capability_hash = excluded.terminal_capability_hash,
		terminal_capability_generation = excluded.terminal_capability_generation,
		last_start_row = excluded.last_start_row,
		-- The workflow can record a stop while the machine still holds an older snapshot, so a write keeps
		-- the greater mark, and a lift is its own write (LiftClaimStop). A claim that no stop holds (0) takes
		-- the write's mark, so that -1, the mark of a stop with no outbox row and no start row
		-- (supervise.stopMarkOf), is stored and not read as no stop.
		stopped_start_row = case when claims.stopped_start_row = 0 then excluded.stopped_start_row
			else greatest(claims.stopped_start_row, excluded.stopped_start_row) end,
		-- When the claim's start began, for a claim in a state of a start that has not reached its
		-- agent's ready (record.HolderClaim.StartingSince): this write's own time on the move into
		-- one of them from a state that is none of them, the moment already held on a move between
		-- two of them, and nothing once it is ready, in a turn or stopped (this function's doc).
		starting_since = case when excluded.state <> all($78::text[]) then null
			when claims.state = any($78::text[]) then claims.starting_since else now() end,
		serving_generation = excluded.serving_generation,
		given_entry = excluded.given_entry,
		served_entry = excluded.served_entry,
		agent_secrets_enrollment = excluded.agent_secrets_enrollment,
		agent_secrets_enrollment_incarnation = excluded.agent_secrets_enrollment_incarnation,
		agent_secrets_registered_incarnation = excluded.agent_secrets_registered_incarnation,
		plugin_contract = excluded.plugin_contract,
		plugin_relaunch_for = excluded.plugin_relaunch_for,
		agent_resume_generation = excluded.agent_resume_generation,
		review_launch_head = excluded.review_launch_head,
		review_launch_generation = excluded.review_launch_generation,
		delivered_rows = (select coalesce(array_agg(distinct delivered order by delivered), '{}'::bigint[])
			from unnest(claims.delivered_rows || excluded.delivered_rows) as delivered),
		last_turn_start = excluded.last_turn_start, last_turn_end = excluded.last_turn_end,
		message_mark_at = case when excluded.state = 'queued' and claims.state <> 'queued' then null else claims.message_mark_at end,
		-- The row stays as the tombstone of an ended mark, which no retry of that row marks again
		-- (markClaimSignOffTx). The time ends where the machine ended the mark of the row the store
		-- still holds ($88): never a newer mark it has not read.
		sign_off_mark_at = case when claims.sign_off_mark_row = nullif($88::bigint, 0) then null else claims.sign_off_mark_at end,
		last_death_cause = excluded.last_death_cause, last_death_at = excluded.last_death_at,
		last_death_digest = excluded.last_death_digest,
		last_start_failure = excluded.last_start_failure, last_start_failure_at = excluded.last_start_failure_at,
		last_start_failure_digest = excluded.last_start_failure_digest,
		last_ready = excluded.last_ready, turn_outcomes = excluded.turn_outcomes,
		abandoned_session = excluded.abandoned_session,
		update_round = excluded.update_round, update_reasons = excluded.update_reasons,
		update_opened_at = excluded.update_opened_at, update_tasked_at = excluded.update_tasked_at,
		update_signalled_at = excluded.update_signalled_at, update_head = excluded.update_head,
		update_told_at = excluded.update_told_at,
		update_left_round = excluded.update_left_round,
		update_repository = excluded.update_repository,
		update_repository_round = excluded.update_repository_round,
		working_repository = excluded.working_repository,
		working_repository_incarnation = excluded.working_repository_incarnation,
		provider_error_run = excluded.provider_error_run,
		serving_check_look = excluded.serving_check_look,
		serving_check_opened_at = excluded.serving_check_opened_at,
		serving_retro_run = excluded.serving_retro_run,
		death_charged = excluded.death_charged,
		failure_cause = excluded.failure_cause,
		failed_at = excluded.failed_at,
		exhausted_at = excluded.exhausted_at,
		pending_cause = excluded.pending_cause,
		leak_check_cause = excluded.leak_check_cause,
		ended_work = excluded.ended_work,
		end_kept_task = excluded.end_kept_task,
		end_cause = excluded.end_cause,
		release_stopped = excluded.release_stopped,
		session_run = case when claims.session_run ? 'pending_enrollment'
			then excluded.session_run || jsonb_build_object('pending_enrollment', claims.session_run->'pending_enrollment')
				|| case when claims.session_run ? 'enrollment_compensating'
					then jsonb_build_object('enrollment_compensating', claims.session_run->'enrollment_compensating')
					else '{}'::jsonb end
			else excluded.session_run end,
		handshake_entry = excluded.handshake_entry,
		handshake_generation = excluded.handshake_generation,
		handshake_queued_at = excluded.handshake_queued_at,
		handshake_confirmed_at = excluded.handshake_confirmed_at,
		start_phase = excluded.start_phase,
		start_generation = excluded.start_generation,
		start_plan_task = excluded.start_plan_task,
		start_obligation = excluded.start_obligation,
		session_agent = excluded.session_agent,
		role_entries = excluded.role_entries,
		launch_failure_times = excluded.launch_failure_times,
		architect_exit_streak = excluded.architect_exit_streak,
		architect_exit_step = excluded.architect_exit_step,
		readmissions = excluded.readmissions,
		wake_place = excluded.wake_place,
		answered_model = excluded.answered_model,
		-- The record of the end of the process the claim records and the start the claim is owed
		-- (supervise.Claim.ProcessEnded, StartOwedSince): the claim's own, as its machine holds
		-- them, which NormalizeClaim has held to the process and the state this write records.
		process_ended_at = excluded.process_ended_at,
		process_ended_generation = excluded.process_ended_generation,
		process_turn_start = excluded.process_turn_start,
		process_turn_closed_at = excluded.process_turn_closed_at,
		process_turn_end_before = excluded.process_turn_end_before,
		start_owed_since = excluded.start_owed_since,
		process_ended_incarnation = excluded.process_ended_incarnation,
		start_owed_generation = excluded.start_owed_generation,
		native_task_start_binding = excluded.native_task_start_binding,
		-- The release mark stays set while pacing holds a replacement launch.
		boot_relaunch_owed = not $100::boolean and excluded.generation = claims.generation and not claims.over
			and excluded.state in ('queued', 'launching') and excluded.locator is null
			and not ((claims.stopped_start_row <> 0 or excluded.stopped_start_row <> 0)
				and excluded.last_start_row <= greatest(claims.stopped_start_row, excluded.stopped_start_row, 0))
			and (claims.boot_relaunch_owed or
				(excluded.boot_relaunch_owed and claims.state <> 'queued' and excluded.state = 'queued')),
		-- Preparation has a narrow writer: a stale same-process snapshot must not erase it.
		pod_replacement_operation = case when excluded.locator->>'incarnation' = claims.pod_replacement_incarnation
			and excluded.locator#>>'{sandbox,podUid}' = claims.pod_replacement_pod_uid
			then claims.pod_replacement_operation else '' end,
		pod_replacement_incarnation = case when excluded.locator->>'incarnation' = claims.pod_replacement_incarnation
			and excluded.locator#>>'{sandbox,podUid}' = claims.pod_replacement_pod_uid
			then claims.pod_replacement_incarnation else '' end,
		pod_replacement_pod_uid = case when excluded.locator->>'incarnation' = claims.pod_replacement_incarnation
			and excluded.locator#>>'{sandbox,podUid}' = claims.pod_replacement_pod_uid
			then claims.pod_replacement_pod_uid else '' end,
		-- The five activity columns (activity_at, activity_background, activity_background_since,
		-- activity_kinds, activity_next_reminder_at) and the eight step columns (step_at, turn_started_at,
		-- step_tool, step_call_id, step_args_bytes, step_args_hash, step_started_at,
		-- step_ended_at) are no part of a claim's write: PutClaimActivity and PutClaimStep own
		-- them, and a machine's write carries whatever its in-memory claim last read, so a
		-- report the session sent, or a step the stream reported, since that read would be
		-- erased by the next state it persists.
		--
		-- The one exception: a write that moves the generation is a launch (supervise's
		-- launchNow), and it clears the report. The report describes the process that made it,
		-- and the launch replaces that process; a Claude Code worker reports only at its Stop
		-- hook, so its dead process's report would otherwise stand, background work and all.
		-- This is the one place the rule lives. Two readers check the generation as well, each
		-- because it holds a launch apart from the row: ClaimActivity answers only the launch it
		-- is asked of, and the update round (internal/daemon's roundGroup) takes a row's report
		-- onto a machine's view only where the view is of the row's own generation, because a
		-- view of another launch is a process the row's report does not describe.
		activity_at = case when claims.generation <> excluded.generation
			then null else claims.activity_at end,
		activity_background = case when claims.generation <> excluded.generation
			then false else claims.activity_background end,
		activity_background_since = case when claims.generation <> excluded.generation
			then null else claims.activity_background_since end,
		activity_kinds = case when claims.generation <> excluded.generation
			then '' else claims.activity_kinds end,
		activity_next_reminder_at = case when claims.generation <> excluded.generation
			then null else claims.activity_next_reminder_at end,
		updated_at = now()
		where claims.generation <= excluded.generation
			-- A claim follows its issue to another tree by this write too, so a changed tree alone is no sign of an older write.
			and (claims.tree = excluded.tree or not exists (select 1 from issues i
				where i.key = $4 and lower(i.project) = $2 and i.tree <> $3))
		-- Older generations cannot write even when both identities match.
		-- Within one generation a changed pair must name the exact prior
		-- pair. Only an attachment that consumes its receipt may install one.
		and $109::boolean and (claims.generation < excluded.generation
		   or (claims.generation = excluded.generation
		       and (claims.agent_secrets_enrollment is not distinct from excluded.agent_secrets_enrollment
		            and claims.agent_secrets_enrollment_incarnation is not distinct from excluded.agent_secrets_enrollment_incarnation
		            or (claims.agent_secrets_enrollment is not distinct from $105::text
		                and claims.agent_secrets_enrollment_incarnation is not distinct from nullif($106::text, '')
		                and (excluded.agent_secrets_enrollment is null or $107::boolean)))
		       and (claims.agent_secrets_registered_incarnation is not distinct from excluded.agent_secrets_registered_incarnation
		            or coalesce(claims.agent_secrets_registered_incarnation, '') = $108::text)))
		returning claims.over`,
		string(c.Token), c.Project, c.Tree, c.Issue, string(c.Role), int64(c.Generation), c.OperatorTree,
		c.Session, c.SessionFile, locator, storedClaimState(c.State), c.Failure,
		c.Budgets.LaunchFailures, c.Budgets.Deaths, c.Budgets.PromptFailures, c.Budgets.PromptRetires,
		c.BootTokenHash, c.CapabilityHash, c.UncertainStreak, c.LastStartRow, int64(c.ServingGeneration), c.GivenEntry, c.ServedEntry,
		enrollmentID, enrollmentIncarnation,
		c.PluginContract, c.PluginRelaunchFor, int64(c.AgentResumeGeneration), delivered,
		instant(c.LastTurnStart), instant(c.LastTurnEnd),
		c.LastDeathCause, c.LastStartFailure, instant(c.LastReady), outcomes, abandoned,
		c.UpdateRound, c.UpdateReasons, c.UpdateOpenedAt, c.UpdateTaskedAt, c.UpdateSignalledAt,
		c.UpdateHead, c.UpdateToldAt,
		c.UpdateLeftRound, c.ProviderErrorRun, c.ServingCheckLook.Look, instant(c.ServingCheckLook.OpenedAt), int64(c.ServingRetroRun), c.DeathCharged,
		c.PodEnd, string(c.FailureCause), instant(c.FailedAt), string(c.PendingCause), c.LeakCheckCause, endedWork,
		c.Handshake.Entry, int64(c.Handshake.Generation), instant(c.Handshake.QueuedAt), instant(c.Handshake.ConfirmedAt),
		repository, repositoryRound,
		working, workingIncarnation,
		instant(c.LastDeathAt), instant(c.LastStartFailureAt),
		causeDigest(c.LastDeathCause, c.LastDeathAt), causeDigest(c.LastStartFailure, c.LastStartFailureAt), sessionRun,
		c.ReviewLaunchHead, int64(c.ReviewLaunchGeneration),
		string(c.Start.Phase), int64(c.Start.Generation), c.Start.PlanTask, string(c.SessionAgent), roleEntries,
		launchFailureTimes, readmissions, launchingStates(),
		instant(c.ProcessEnded.At), int64(c.ProcessEnded.Generation), instant(c.ProcessEnded.TurnStart),
		instant(c.ProcessEnded.TurnClosedAt), instant(c.ProcessEnded.TurnEndBefore), instant(c.StartOwedSince),
		c.ProcessEnded.Incarnation, int64(c.StartOwedGeneration), c.LaunchProfile, endedSignOff, c.PodSessionRegistered, c.EndKeptTask, wakePlace,
		answeredModel, startObligation, c.ProjectReleaseStopped, c.TerminalCapabilityHash, int64(c.TerminalCapabilityGeneration),
		c.StoppedStartRow, c.NativeTaskStartBinding, c.BootRelaunchOwed, c.BootRelaunchCancelled, exhaustedAtOf(c),
		c.ArchitectExitStreak, string(c.ArchitectExitStep), endCause,
		retiringID, retiringIncarnation, attach, previousRegistration, ctx.Value(lockedOwnerKey{}) == true,
	).Scan(&over)
	if errors.Is(err, pgx.ErrNoRows) {
		stored, err := lockedClaim(ctx, tx, c)
		if err != nil {
			return false, fmt.Errorf("put claim %s: %w", c.Token, err)
		}
		if stored.generation > c.Generation || stored.tree != c.Tree {
			return false, errors.Join(staleWriter(c, stored), runtime.ErrHarnessRetirementChanged)
		}
		return false, runtime.ErrHarnessRetirementChanged
	}
	if err != nil {
		return false, fmt.Errorf("put claim %s: %w", c.Token, err)
	}
	if attach {
		encoded, err := json.Marshal(receipt)
		if err != nil {
			return false, err
		}
		tag, err := tx.Exec(ctx, `update claims set session_run = session_run - 'pending_enrollment'
			where token = $1 and session_run->'pending_enrollment' = $2::jsonb
			and agent_secrets_enrollment = $3 and agent_secrets_enrollment_incarnation = $4`,
			string(c.Token), encoded, c.Enrollment.ID, receipt.Incarnation)
		if err != nil {
			return false, err
		}
		if tag.RowsAffected() != 1 {
			return false, runtime.ErrHarnessRetirementChanged
		}
	}
	return over, nil
}

// A claim that spent its budget is stored as 'failed' with exhausted_at set, so that a released daemon
// that knows no 'exhausted' state reads it as the failed claim it was before.
func storedClaimState(state supervise.ClaimState) string {
	if state == supervise.StateExhausted {
		return string(supervise.StateFailed)
	}
	return string(state)
}

func exhaustedAtOf(c supervise.Claim) *time.Time {
	if c.State != supervise.StateExhausted {
		return nil
	}
	return instant(c.FailedAt)
}

// A released daemon that fails the claim again writes its own failed_at and leaves exhausted_at as it was, so
// the mark names the failure it was written with only while the two times agree.
func claimStateOf(state string, exhaustedAt, failedAt *time.Time) supervise.ClaimState {
	if state == string(supervise.StateFailed) && exhaustedAt != nil && failedAt != nil && exhaustedAt.Equal(*failedAt) {
		return supervise.StateExhausted
	}
	return supervise.ClaimState(state)
}

func refusedRow(rule, format string, args ...any) error {
	return &supervise.RowRefusedError{Rule: rule, Err: fmt.Errorf(format, args...)}
}

type int4Column struct {
	name  string
	value int
}

func claimInt4Columns(c supervise.Claim) []int4Column {
	return []int4Column{
		{"launch_failures", c.Budgets.LaunchFailures},
		{"architect_exit_streak", c.ArchitectExitStreak},
		{"deaths", c.Budgets.Deaths},
		{"prompt_failures", c.Budgets.PromptFailures},
		{"prompt_retires", c.Budgets.PromptRetires},
		{"uncertain_streak", c.UncertainStreak},
		{"plugin_contract", c.PluginContract},
		{"plugin_relaunch_for", c.PluginRelaunchFor},
		{"provider_error_run", c.ProviderErrorRun},
		{"serving_check_look", c.ServingCheckLook.Look},
	}
}

func deliveryInt4Columns(d supervise.Delivery) []int4Column {
	return []int4Column{
		{"check_look", d.CheckLook.Look},
		{"send_failures", d.SendFailures},
		{"provider_error_retries", d.ProviderErrorRetries},
	}
}

func unfitInt4(columns []int4Column) (int4Column, bool) {
	for _, column := range columns {
		if column.value < math.MinInt32 || column.value > math.MaxInt32 {
			return column, true
		}
	}
	return int4Column{}, false
}

const ClaimsPageLimit = 1000

func (s *Store) ShownClaims(ctx context.Context, project, dispatchProject string, now time.Time) ([]supervise.Claim, error) {
	return ReadOnly(ctx, s.pool, "read shown claims of project "+project, func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return s.ShownClaimsTx(ctx, tx, project, dispatchProject, now)
	})
}

func (s *Store) ShownClaimsTx(ctx context.Context, tx pgx.Tx, project, dispatchProject string, now time.Time) ([]supervise.Claim, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	return storetext.LiveRead(ctx, tx, func() ([]supervise.Claim, error) {
		query := `with over_tokens as materialized (` + storetext.ShownOverTokens + `)
			select * from ((` + claimSelect + ` where c.project = $1 and not c.over)
			union all (` + claimColumns + ` from over_tokens r
				cross join lateral (select * from claims where token = r.token offset 0) c
				left join pending_task_deliveries d on d.claim_token = c.token)) shown
			order by token collate "C"`
		return queryClaims(ctx, tx, query, project, dispatchProject, now)
	})
}

func (s *Store) ShownClaimsPage(ctx context.Context, project, dispatchProject string, now time.Time, after claim.Token, limit int) ([]supervise.Claim, bool, error) {
	if limit < 1 || limit > ClaimsPageLimit {
		return nil, false, fmt.Errorf("a page of claims holds 1 to %d claims, not %d", ClaimsPageLimit, limit)
	}
	claims, err := ReadOnly(ctx, s.pool, "read a page of shown claims of project "+project, func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		if err := treelock.ProjectRead(ctx); err != nil {
			return nil, err
		}
		return storetext.LiveRead(ctx, tx, func() ([]supervise.Claim, error) {
			query := `with live_claims as materialized (
				select * from claims where project = $1 and not over
			), over_tokens as materialized (` + storetext.ShownOverTokens + `)
			select * from ((` + claimColumns + ` from live_claims c
				left join pending_task_deliveries d on d.claim_token = c.token
				where c.token > $4 collate "C" order by c.token collate "C" limit $5)
				union all (` + claimColumns + ` from over_tokens r
				cross join lateral (select * from claims where token = r.token offset 0) c
				left join pending_task_deliveries d on d.claim_token = c.token
				where c.token > $4 collate "C" order by c.token collate "C" limit $5)) shown
				order by token collate "C" limit $5`
			return queryClaims(ctx, tx, query, project, dispatchProject, now, string(after), limit+1)
		})
	})
	if err != nil {
		return nil, false, err
	}
	if len(claims) > limit {
		return claims[:limit], true, nil
	}
	return claims, false, nil
}

func claimLive(alias string) string {
	return `not ` + alias + `.over`
}

func (s *Store) LiveClaims(ctx context.Context, project string) ([]supervise.Claim, error) {
	return ReadOnly(ctx, s.pool, "read the live claims of project "+project, func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return s.LiveClaimsTx(ctx, tx, project)
	})
}

func (s *Store) LiveClaimsTx(ctx context.Context, tx pgx.Tx, project string) ([]supervise.Claim, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	read := func(selection string) ([]supervise.Claim, error) {
		return storetext.LiveRead(ctx, tx, func() ([]supervise.Claim, error) {
			return queryClaims(ctx, tx, selection+" where c.project = $1 and not c.over order by c.token", project)
		})
	}
	claims, err := read(claimSelect)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42703" {
		return claims, err
	}
	rows, checkErr := tx.Query(ctx, `select attname::text from pg_attribute where attrelid = 'claims'::regclass and not attisdropped`)
	if checkErr != nil {
		return nil, errors.Join(err, fmt.Errorf("check the live claims schema: %w", checkErr))
	}
	stored, checkErr := pgx.CollectRows(rows, pgx.RowTo[string])
	if checkErr != nil {
		return nil, errors.Join(err, fmt.Errorf("check the live claims schema: %w", checkErr))
	}
	older, missing := claimColumnsStored(stored)
	if !missing {
		return nil, err
	}
	return read(older + claimFrom)
}

// claimColumnsStored selects a claim from a claims table that lacks some of the newest columns, as
// the table of an earlier release does until this release's migrations run. missing is false where
// the table has them all.
func claimColumnsStored(stored []string) (columns string, missing bool) {
	operatorTree := claimOperatorTree
	if !slices.Contains(stored, "operator_tree") {
		operatorTree, missing = claimOperatorTreeBeforeColumn, true
	}
	columns = claimColumnsHead + operatorTree + claimColumnsTail
	for _, column := range []struct{ name, absent string }{
		{"boot_relaunch_owed", "false"}, {"exhausted_at", "null::timestamptz"},
		{"architect_exit_streak", "0"}, {"architect_exit_step", "''"}, {"end_cause", "null::jsonb"},
	} {
		if slices.Contains(stored, column.name) {
			columns += ", c." + column.name
			continue
		}
		columns, missing = columns+", "+column.absent, true
	}
	return columns, missing
}

func (s *Store) EveryClaimOfProject(ctx context.Context, project string) ([]supervise.Claim, error) {
	return s.readClaimsOnly(ctx, "read every claim of project "+project, " where c.project = $1", project)
}

func (s *Store) TreeLiveClaims(ctx context.Context, project, tree string) ([]supervise.Claim, error) {
	return s.readClaimsOnly(ctx, "read the live claims of tree "+tree,
		" where c.project = $1 and c.tree = $2 and not c.over", project, tree)
}

func (s *Store) IssueClaims(ctx context.Context, project, issue string) ([]supervise.Claim, error) {
	return ReadOnly(ctx, s.pool, "read the claims of issue "+issue, func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return s.IssueClaimsTx(ctx, tx, project, issue)
	})
}

func (s *Store) IssueClaimsTx(ctx context.Context, tx pgx.Tx, project, issue string) ([]supervise.Claim, error) {
	return readClaims(ctx, tx, " where c.issue = $1 and c.project = $2", issue, project)
}

func (s *Store) IssuesClaims(ctx context.Context, project string, issues []string) ([]supervise.Claim, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	return ReadOnly(ctx, s.pool, "read the claims of issues "+strings.Join(issues, ","), func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return s.IssuesClaimsTx(ctx, tx, project, issues)
	})
}

func (s *Store) IssuesClaimsTx(ctx context.Context, tx pgx.Tx, project string, issues []string) ([]supervise.Claim, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	return readClaims(ctx, tx, " where c.issue = any($1) and c.project = $2", issues, project)
}

// RecordClaimsTx reads the claims that the whole state shows at an instant of the named issues and of the named workers.
func (s *Store) RecordClaimsTx(ctx context.Context, tx pgx.Tx, project, dispatchProject string, now time.Time, issues []string, workers []claim.Token) ([]supervise.Claim, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	return queryClaims(ctx, tx, `with roots as materialized (
			select distinct shown.key from (
				select tree from issues where key = any($4) and project = $2
				union select i.tree from claims w join issues i on i.key = w.issue and i.project = $2 where w.token = any($5) and w.project = $1
			) t cross join lateral (select key from (`+storetext.ShownRoots+`) shown_roots where key = t.tree offset 0) shown
		)
		`+claimSelect+` where (c.issue = any($4) or c.token = any($5)) and c.project = $1 and (not c.over or `+overClaimShownPerClaim+`)
		order by c.token collate "C"`, project, dispatchProject, now, issues, workers)
}

func (s *Store) ClaimOfProject(ctx context.Context, project string, token claim.Token) (supervise.Claim, bool, error) {
	type found struct {
		claim supervise.Claim
		ok    bool
	}
	read, err := ReadOnly(ctx, s.pool, "read claim "+string(token), func(ctx context.Context, tx pgx.Tx) (found, error) {
		c, ok, err := s.ClaimOfProjectTx(ctx, tx, project, token)
		return found{claim: c, ok: ok}, err
	})
	return read.claim, read.ok, err
}

func (s *Store) ClaimOfProjectTx(ctx context.Context, tx pgx.Tx, project string, token claim.Token) (supervise.Claim, bool, error) {
	return firstClaim(readClaims(ctx, tx, " where c.token = $1 and c.project = $2", string(token), project))
}

func firstClaim(claims []supervise.Claim, err error) (supervise.Claim, bool, error) {
	if err != nil || len(claims) == 0 {
		return supervise.Claim{}, false, err
	}
	return claims[0], true, nil
}

// GrantClaim reads the claim that session holds on the issue in the tree. A process sends the tree that its
// registration answered, so the issue's own key also names the claim: a claim can move from that key to its
// issue's tree while its process runs.
func (s *Store) GrantClaim(ctx context.Context, project, issue, tree, session string) (supervise.Claim, bool, error) {
	if storetext.Changes(issue) || storetext.Changes(tree) || session == "" {
		return supervise.Claim{}, false, nil
	}
	claims, err := ReadOnly(ctx, s.pool, "read the claim of a session on "+issue, func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return queryClaims(ctx, tx, `with issue_claims as materialized (
			select * from claims where issue = $1 and project = $2
		) `+claimColumns+` from issue_claims c left join pending_task_deliveries d on d.claim_token = c.token
			where $3 in (c.tree, c.issue) and c.session = $4 and c.session <> '' order by c.token`, issue, project, tree, session)
	})
	return firstClaim(claims, err)
}

func (s *Store) readClaimsOnly(ctx context.Context, what, filter string, args ...any) ([]supervise.Claim, error) {
	return ReadOnly(ctx, s.pool, what, func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return readClaims(ctx, tx, filter, args...)
	})
}

func ClaimTx(ctx context.Context, tx pgx.Tx, token claim.Token) (supervise.Claim, error) {
	claims, err := readClaims(ctx, tx, " where c.token = $1", string(token))
	if err != nil {
		return supervise.Claim{}, err
	}
	if len(claims) == 0 {
		return supervise.Claim{}, fmt.Errorf("no claim holds token %s", token)
	}
	return claims[0], nil
}

func readClaims(ctx context.Context, tx pgx.Tx, filter string, args ...any) ([]supervise.Claim, error) {
	return queryClaims(ctx, tx, claimSelect+filter+" order by c.token", args...)
}

func queryClaims(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]supervise.Claim, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read claims: %w", err)
	}
	defer rows.Close()
	var claims []supervise.Claim
	for rows.Next() {
		c, err := scanClaim(rows)
		if err != nil {
			return nil, err
		}
		claims = append(claims, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read claims: %w", err)
	}
	return claims, nil
}

func (s *Store) ClaimIssue(ctx context.Context, token claim.Token) (string, error) {
	return s.claimColumn(ctx, token, "issue")
}

func (s *Store) ClaimRole(ctx context.Context, token claim.Token) (claim.Role, error) {
	role, err := s.claimColumn(ctx, token, "role")
	return claim.Role(role), err
}

func (s *Store) claimColumn(ctx context.Context, token claim.Token, column string) (string, error) {
	var value string
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select `+column+` from claims where token = $1`, string(token)).Scan(&value)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("no claim holds token %s", token)
	}
	if err != nil {
		return "", fmt.Errorf("read the %s of claim %s: %w", column, token, err)
	}
	return value, nil
}

func (s *Store) LaunchProfile(ctx context.Context, token claim.Token, generation uint64) (string, error) {
	if generation > math.MaxInt64 {
		return "", fmt.Errorf("read the launch profile of claim %s: its generation %d does not fit a bigint", token, generation)
	}
	var profile string
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select coalesce((select role_profile from claim_launches where claim = $1 and generation <= $2 order by generation desc limit 1), '')`,
			string(token), int64(generation)).Scan(&profile)
	})
	if err != nil {
		return "", fmt.Errorf("read the launch profile of claim %s generation %d: %w", token, generation, err)
	}
	return profile, nil
}

func (s *Store) ConfirmLaunch(ctx context.Context, token claim.Token, generation uint64) (bool, error) {
	if generation > math.MaxInt64 {
		return false, fmt.Errorf("confirm the launch of claim %s: its generation %d does not fit a bigint", token, generation)
	}
	var confirmed bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update claim_launches set confirmed_at = now() where claim = $1 and generation = $2 and confirmed_at is null`,
			string(token), int64(generation))
		confirmed = tag.RowsAffected() == 1
		return err
	})
	if err != nil {
		return false, fmt.Errorf("confirm the launch of claim %s generation %d: %w", token, generation, err)
	}
	return confirmed, nil
}

const claimMayRun = `(state not in ('queued', 'failed') or (locator is not null and (
	process_ended_at is null or process_ended_generation <> generation
	or nullif(locator->>'incarnation', '') is distinct from process_ended_incarnation
)))`

func (s *Store) StoredClaimMayRun(ctx context.Context, token claim.Token, row int64) (bool, error) {
	var may bool
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select exists (select 1 from claims where token = $1 and last_start_row <= $2 and `+claimMayRun+`)`,
			string(token), row).Scan(&may)
	})
	if err != nil {
		return false, fmt.Errorf("read stored claim %s: %w", token, err)
	}
	return may, nil
}

func (s *Store) StoredClaimMayRunIn(ctx context.Context, token claim.Token, tree string) (bool, error) {
	var may bool
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select exists (select 1 from claims where token = $1 and tree = $2 and `+claimMayRun+`)`,
			string(token), tree).Scan(&may)
	})
	if err != nil {
		return false, fmt.Errorf("read stored claim %s in tree %s: %w", token, tree, err)
	}
	return may, nil
}

func (s *Store) ClaimLive(ctx context.Context, token claim.Token) (bool, error) {
	var live bool
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select exists (select 1 from claims c where c.token = $1 and `+claimLive("c")+`)`,
			string(token)).Scan(&live)
	})
	if err != nil {
		return false, fmt.Errorf("read whether claim %s is live: %w", token, err)
	}
	return live, nil
}

func runsNothingStates() []string { return claimStateNames(supervise.RunsNothingStates()) }

func launchingStates() []string {
	return claimStateNames(slices.DeleteFunc(supervise.UnreadyStates(), func(s supervise.ClaimState) bool {
		return s == supervise.StateQueued
	}))
}

func claimStateNames(states []supervise.ClaimState) []string {
	names := make([]string, len(states))
	for i, state := range states {
		names[i] = string(state)
	}
	return names
}

const issueRunsElsewhere = `select token || ':' || state from claims where project = $1 and issue = $2 and tree <> $3
	and ` + claimMayRun + ` order by token limit 1`

func (s *Store) IssueRunsElsewhere(ctx context.Context, project, issue, tree string) (string, error) {
	var running string
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, issueRunsElsewhere, project, issue, tree).Scan(&running)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the claims of issue %s outside tree %s: %w", issue, tree, err)
	}
	return running, nil
}

func (s *Store) HasLegacySandboxClaims(ctx context.Context, project string) (bool, error) {
	var legacy bool
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelock.ProjectRead(ctx); err != nil {
			return err
		}
		var hasOver, hasRetired bool
		if err := tx.QueryRow(ctx, `select
			exists (select 1 from pg_attribute where attrelid = to_regclass($1) and attname = 'over' and not attisdropped),
			exists (select 1 from pg_attribute where attrelid = to_regclass($1) and attname = 'retired' and not attisdropped)`,
			"claims").Scan(&hasOver, &hasRetired); err != nil {
			return err
		}
		live := "state <> 'retired'"
		switch {
		case hasOver:
			live = "not over"
		case hasRetired:
			live = "not retired"
		}
		return tx.QueryRow(ctx, `select exists (
			select 1 from claims where project = $1 and `+live+` and locator->>'runtime' = 'sandbox'
			and (locator->'sandbox'->>'podUid' is null or locator->'sandbox'->>'container' is null
				or locator->'sandbox'->>'generation' is null)
		)`, project).Scan(&legacy)
	})
	if err != nil {
		if fault.Postgres(fault.SchemaProbe, err).Class == fault.Gone {
			return false, nil
		}
		return false, fmt.Errorf("census legacy Sandbox claims for %s: %w", project, err)
	}
	return legacy, nil
}

func (s *Store) ClaimByBootTokenHash(ctx context.Context, hash []byte) (supervise.Claim, bool, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return supervise.Claim{}, false, err
	}
	return s.claimWhere(ctx, "c.boot_token_hash = $1", hash)
}

// QueueClaimStop locks the claim before queue takes the stop's outbox row. A start that locks the
// claim before it takes its own row (StartTaskRetryPastStop) then either reads this stop's mark or
// takes a later row than the stop. Taken the other way round, a start could take a later row and
// commit before the stop records its mark, and the stop would no longer hold.
func QueueClaimStop(ctx context.Context, tx pgx.Tx, token claim.Token, queue func() (int64, error)) error {
	if _, err := tx.Exec(ctx, `select 1 from claims where token = $1 for update`, string(token)); err != nil {
		return fmt.Errorf("lock claim %s for its stop: %w", token, err)
	}
	stop, err := queue()
	if err != nil {
		return err
	}
	return RecordClaimStartStop(ctx, tx, token, stop)
}

func RecordClaimStartStop(ctx context.Context, tx pgx.Tx, token claim.Token, stop int64) error {
	if _, err := tx.Exec(ctx, `update claims set stopped_start_row = $2,
		boot_relaunch_owed = boot_relaunch_owed and last_start_row > $2
		where token = $1 and stopped_start_row < $2`, string(token), stop); err != nil {
		return fmt.Errorf("record start stop row %d for claim %s: %w", stop, token, err)
	}
	return nil
}

// LiftClaimStop lowers the claim's stop mark to 0 for a start written after the stop (supervise.Deps.LiftStop). A
// claim write keeps the greater of the stored mark and its own (upsertClaim), so that a save from a snapshot older
// than a stop does not lower it; a lift is this write of its own. It lowers only a stored mark no newer than mark,
// the one the lift read: a stop recorded after it (RecordClaimStartStop, or a later stop's own mark) still holds.
//
// A start at or before the stop finished without acting, so a lift queues again the step of an architect that such a
// start would have brought (QueueStoppedSteps), and the look at the news. The step comes first: its start tells the news.
func (s *Store) LiftClaimStop(ctx context.Context, token claim.Token, mark int64) error {
	steps := s.stoppedStepsOf(token)
	lift := func(ctx context.Context, tx pgx.Tx) error {
		var issue, tree string
		err := tx.QueryRow(ctx, `update claims set stopped_start_row = 0
			where token = $1 and stopped_start_row <> 0 and stopped_start_row <= greatest($2::bigint, 0)
			returning issue, tree`, string(token), mark).Scan(&issue, &tree)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("lift stop mark %d of claim %s: %w", mark, token, err)
		}
		if steps != nil && issue != "" {
			if err := (*steps)(ctx, tx, issue, token); err != nil {
				return fmt.Errorf("lift stop mark %d of claim %s: queue the step of %s that the stop cancelled: %w", mark, token, issue, err)
			}
		}
		if queue := s.newsLooks.Load(); queue != nil && tree != "" {
			if err := (*queue)(ctx, tx, tree); err != nil {
				return fmt.Errorf("lift stop mark %d of claim %s: queue the look at the news of tree %s: %w", mark, token, tree, err)
			}
		}
		return nil
	}
	if steps != nil {
		return TransactKept(ctx, s.pool, "lift the stop of an architect", lift)
	}
	return Transact(ctx, s.pool, lift)
}

const claimStopHolds = `select stopped_start_row <> 0 and last_start_row <= greatest(stopped_start_row, 0) from claims where token = $1`

// ClaimStopHolds reads the stored claim as supervise.Claim.StopHolds does.
func ClaimStopHolds(ctx context.Context, tx pgx.Tx, token claim.Token) (bool, error) {
	return readClaimStopHolds(ctx, tx, token, claimStopHolds)
}

// KeepClaimStop answers as ClaimStopHolds does, and no write lifts the stop before tx ends.
func KeepClaimStop(ctx context.Context, tx pgx.Tx, token claim.Token) (bool, error) {
	return readClaimStopHolds(ctx, tx, token, claimStopHolds+" for share")
}

const claimStopKeepsWait = claimStopHolds + ` and not exists (select 1 from outbox o
	where o.issue = claims.issue and o.id > greatest(claims.stopped_start_row, 0) and o.kind = 'supervise' and o.payload->>'op' = 'start'
		and coalesce(o.payload->>'waitId', '') = '' and coalesce(o.payload->>'news', '') <> 'true'
		and coalesce(nullif(o.payload->>'claim', ''), 'legion-' || claims.project || '-' || lower(o.issue) || '-' || (o.payload->>'role')) = claims.token)`

// ClaimStopKeepsWait says whether a stop of the claim holds and the outbox has no start of it after that stop. Such a start
// ends the stop once it runs, and it can need the admission slot that the issue gave up for the wait. The start that brings
// the word of a wait ends no stop, and one that brings only news can end without an act.
func ClaimStopKeepsWait(ctx context.Context, tx pgx.Tx, token claim.Token) (bool, error) {
	return readClaimStopHolds(ctx, tx, token, claimStopKeepsWait)
}

// ClaimWasGivenRow says whether the claim took a task or a message from that row of the outbox.
func ClaimWasGivenRow(ctx context.Context, tx pgx.Tx, token claim.Token, row int64) (given bool, err error) {
	err = tx.QueryRow(ctx, `select $2 = any(delivered_rows) from claims where token = $1`, string(token), row).Scan(&given)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether claim %s was given outbox row %d: %w", token, row, err)
	}
	return given, nil
}

func readClaimStopHolds(ctx context.Context, tx pgx.Tx, token claim.Token, query string) (holds bool, err error) {
	err = tx.QueryRow(ctx, query, string(token)).Scan(&holds)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether the stop of claim %s holds: %w", token, err)
	}
	return holds, nil
}

const claimStartStop = `select stopped_start_row from claims
	where token = $1 and stopped_start_row > 0 and stopped_start_row >= $2`

func ClaimStartStop(ctx context.Context, tx pgx.Tx, token claim.Token, start int64) (int64, error) {
	return readClaimStartStop(ctx, tx, claimStartStop, token, start)
}

// KeepClaimStartStop answers as ClaimStartStop does, and no write lifts that stop before tx ends.
func KeepClaimStartStop(ctx context.Context, tx pgx.Tx, token claim.Token, start int64) (int64, error) {
	return readClaimStartStop(ctx, tx, claimStartStop+" for share", token, start)
}

func readClaimStartStop(ctx context.Context, tx pgx.Tx, query string, token claim.Token, start int64) (int64, error) {
	var stop int64
	err := tx.QueryRow(ctx, query, string(token), start).Scan(&stop)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read stop of claim %s for start row %d: %w", token, start, err)
	}
	return stop, nil
}

func lockedEnrollmentClaim(ctx context.Context, tx pgx.Tx, token claim.Token) (supervise.Claim, error) {
	return scanClaim(tx.QueryRow(ctx, claimSelect+" where c.token = $1 for update of c", string(token)))
}

// WithSocketClaim orders one bounded secret publication against claim writers.
// A joined transaction could expose an owner that has not committed. The
// callback must not wait for a reply or call the broker.
func (s *Store) WithSocketClaim(ctx context.Context, token claim.Token, use func(supervise.Claim) error) error {
	if pg.CommitScoped(ctx) || use == nil {
		return runtime.ErrTokenRefused
	}
	return TransactWith(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(ctx context.Context, tx pgx.Tx) error {
		row, err := lockedEnrollmentClaim(ctx, tx, token)
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return use(row)
	})
}

// Coalesce concurrent cleanup of the same immutable attempt in this process.
// The durable reservation survives a restart or an ambiguous delete reply.
var settlingEnrollments sync.Map

func (s *Store) EnrollmentReceipt(ctx context.Context, receipt supervise.EnrollmentReceipt, revoke func(context.Context, string) error) error {
	if revoke == nil {
		return s.updateEnrollment(ctx, receipt, nil, false)
	}
	if pg.CommitScoped(ctx) {
		// Compensation must not run inside a caller's open transaction.
		return runtime.ErrHarnessUnconfirmed
	}
	if _, busy := settlingEnrollments.LoadOrStore(receipt, struct{}{}); busy {
		return runtime.ErrHarnessUnconfirmed
	}
	defer settlingEnrollments.Delete(receipt)
	var id string
	reserve := func(_ context.Context, created string) error {
		id = created
		return nil
	}
	if err := s.updateEnrollment(ctx, receipt, reserve, false); err != nil || id == "" {
		return err
	}
	// No claim lock or open transaction crosses the remote call. The
	// reservation prevents attaching this ID while the answer is uncertain.
	if err := revoke(ctx, id); err != nil {
		return err
	}
	return s.updateEnrollment(ctx, receipt, reserve, true)
}

func (s *Store) updateEnrollment(ctx context.Context, receipt supervise.EnrollmentReceipt, reserve func(context.Context, string) error, finish bool) error {
	return TransactWith(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(ctx context.Context, tx pgx.Tx) error {
		token := receipt.Claim
		row, err := lockedEnrollmentClaim(ctx, tx, token)
		if err != nil {
			return err
		}
		var requested bool
		var plan func(context.Context, string) error
		if reserve != nil {
			plan = func(ctx context.Context, id string) error {
				requested = true
				return reserve(ctx, id)
			}
		}
		next, err := receipt.Next(ctx, row, plan)
		if err != nil {
			return err
		}
		if finish && (!row.EnrollmentCompensating || !requested) {
			return runtime.ErrHarnessRetirementChanged
		}
		if requested && !finish {
			if row.EnrollmentCompensating {
				return nil
			}
			_, err = tx.Exec(ctx, `update claims set session_run = jsonb_set(session_run, '{enrollment_compensating}', 'true'::jsonb)
				where token = $1`, string(token))
			return err
		}
		if next == nil {
			if row.PendingEnrollment == nil {
				return nil
			}
			_, err = tx.Exec(ctx, `update claims set session_run = session_run - 'pending_enrollment' - 'enrollment_compensating' where token = $1`, string(token))
			return err
		}
		if row.PendingEnrollment != nil && *row.PendingEnrollment == *next {
			return nil
		}
		encoded, err := json.Marshal(next)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update claims set session_run = jsonb_set(session_run, '{pending_enrollment}', $2::jsonb)
			where token = $1`, string(token), encoded)
		return err
	})
}

func (s *Store) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	if supervise.AwaitingClaimCommit(ctx) {
		return s.readAfterClaimWrite(ctx, token)
	}
	c, found, err := s.claimWhere(ctx, "c.token = $1", string(token))
	if err != nil {
		return supervise.Claim{}, false, fmt.Errorf("read claim %s: %w", token, err)
	}
	return c, found, nil
}

// Wait for the uncertain update, then start a separate READ COMMITTED
// statement so registration, enrollment and any pending delivery agree.
func (s *Store) readAfterClaimWrite(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	var row supervise.Claim
	err := TransactWith(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := lockedClaim(ctx, tx, supervise.Claim{Token: token}); err != nil {
			return err
		}
		var err error
		row, err = scanClaim(tx.QueryRow(ctx, claimSelect+" where "+"c.token = $1", string(token)))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return supervise.Claim{}, false, nil
	}
	return row, err == nil, err
}

func (s *Store) claimWhere(ctx context.Context, where string, arg any) (supervise.Claim, bool, error) {
	var c supervise.Claim
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		c, err = scanClaim(tx.QueryRow(ctx, claimSelect+" where "+where, arg))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return supervise.Claim{}, false, nil
	}
	if err != nil {
		return supervise.Claim{}, false, err
	}
	return c, true, nil
}

func (s *Store) PutDelivery(ctx context.Context, token claim.Token, d supervise.Delivery) error {
	return s.TransactTask(ctx, token, d.Kept, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.lookOnceTaken(ctx, tx, token, d); err != nil {
			return err
		}
		return putDelivery(ctx, tx, token, d)
	})
}

type storedTaskLaunch struct {
	DeliveryID string `json:"delivery_id"`
	claim.TaskLaunch
	claim.TaskLaunchProof
}

func putDelivery(ctx context.Context, tx pgx.Tx, token claim.Token, d supervise.Delivery) error {
	if d.Generation > math.MaxInt64 {
		return refusedRow(supervise.RuleBigintFit, "put delivery %s on %s: generation %d does not fit a bigint", d.ID, token, d.Generation)
	}
	if d.RetroRun > math.MaxInt64 {
		return refusedRow(supervise.RuleBigintFit, "put delivery %s on %s: retro run %d does not fit a bigint", d.ID, token, d.RetroRun)
	}
	if uint64(d.PhaseAssignmentRevision) > math.MaxInt64 {
		return refusedRow(supervise.RuleBigintFit, "put delivery %s on %s: work revision %d does not fit a bigint", d.ID, token, d.PhaseAssignmentRevision)
	}
	if column, unfit := unfitInt4(deliveryInt4Columns(d)); unfit {
		return refusedRow(supervise.RuleInt4Fit, "put delivery %s on %s: %s %d does not fit an integer column", d.ID, token, column.name, column.value)
	}
	kept, news, carried := keptDecisions(d.Kept), designNews(d.News), designNews(d.Carried)
	var startAt []byte
	if d.StartAt.Set() {
		encoded, err := json.Marshal(d.StartAt)
		if err != nil {
			return fmt.Errorf("put delivery %s on %s: encode its start at the branch: %w", d.ID, token, err)
		}
		startAt = encoded
	}
	resume, err := resumeColumn(d)
	if err != nil {
		return refusedRow(supervise.RuleJSONEncode, "put delivery %s on %s: %w", d.ID, token, err)
	}
	shimRecord, err := shimRecordColumn(d)
	if err != nil {
		return refusedRow(supervise.RuleJSONEncode, "put delivery %s on %s: %w", d.ID, token, err)
	}
	floor, err := pluginContractFloorColumn(d)
	if err != nil {
		return refusedRow(supervise.RuleJSONEncode, "put delivery %s on %s: %w", d.ID, token, err)
	}
	ownerStep, err := supervise.OwnerStepColumn(d)
	if err != nil {
		return refusedRow(supervise.RuleJSONEncode, "put delivery %s on %s: %w", d.ID, token, err)
	}
	answered, err := answeredFailuresColumn(d)
	if err != nil {
		return refusedRow(supervise.RuleJSONEncode, "put delivery %s on %s: %w", d.ID, token, err)
	}
	var taskLaunch *storedTaskLaunch
	if d.TaskLaunch != nil {
		taskLaunch = &storedTaskLaunch{DeliveryID: d.ID, TaskLaunch: *d.TaskLaunch, TaskLaunchProof: d.TaskLaunchProof}
	}
	unconfirmed := d.ConfirmedAt.IsZero()
	if unconfirmed {
		if err := putBackARetakenConfirmation(ctx, tx, token, d.ID, kept); err != nil {
			return err
		}
	}
	newsMark, carriedMark, err := deliveryMarks(ctx, tx, token, news, carried)
	if err != nil {
		return fmt.Errorf("put delivery %s on %s: %w", d.ID, token, err)
	}
	if err := settleDesignNews(ctx, tx, token, d, carried, carriedMark); err != nil {
		return err
	}
	assignmentID := ""
	var assignmentRevision int64
	if d.PhaseAssignment {
		assignmentID = d.ID
		assignmentRevision = int64(d.PhaseAssignmentRevision)
	}
	_, err = tx.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task,
		phase, generation, entry, check_look, check_opened_at, queued_at, delivered_at, marked_by,
		confirmed_at, interrupted, prompted, out_of_memory,
		send_failures, last_send_failure_at, last_send_error, kept_decisions,
		provider_error_retries, provider_error_note, resume, design_news, carried_news, carried_ran,
		news_only, round_named, start_at, retro_run, look_id, agent, news_mark, carried_mark, plan_task, branch, role, wait_id,
		phase_assignment_id, phase_assignment_entry, phase_assignment_revision, shim_record, plugin_contract_floor, owner_step, prompt_reason,
		answered_failures, task_launch)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18,
		coalesce($19::jsonb, '{}'::jsonb), $20, $21, $22::jsonb, $23::jsonb, $24::jsonb, $25, $26, $27, $28::jsonb, $29, nullif($30::text, ''),
		$31, $32, $33, $34, $35, $36, $37, $38, $39, $40, $41::jsonb, $42::jsonb, $43::jsonb, $44, $45::jsonb, $46)
		on conflict (claim_token) do update set delivery_id = excluded.delivery_id,
		task = excluded.task, phase = excluded.phase, generation = excluded.generation,
		entry = excluded.entry, check_look = excluded.check_look,
		check_opened_at = excluded.check_opened_at, retro_run = excluded.retro_run, queued_at = excluded.queued_at,
		delivered_at = excluded.delivered_at, marked_by = excluded.marked_by, confirmed_at = excluded.confirmed_at,
		interrupted = excluded.interrupted, prompted = excluded.prompted,
		out_of_memory = excluded.out_of_memory, send_failures = excluded.send_failures,
		last_send_failure_at = excluded.last_send_failure_at, last_send_error = excluded.last_send_error,
		kept_decisions = excluded.kept_decisions,
		provider_error_retries = excluded.provider_error_retries,
		provider_error_note = excluded.provider_error_note, resume = excluded.resume,
		design_news = excluded.design_news, carried_news = excluded.carried_news,
		carried_ran = excluded.carried_ran, news_only = excluded.news_only,
		round_named = excluded.round_named, start_at = excluded.start_at, look_id = excluded.look_id, agent = excluded.agent,
		news_mark = excluded.news_mark, carried_mark = excluded.carried_mark, plan_task = excluded.plan_task,
		branch = excluded.branch, role = excluded.role, wait_id = excluded.wait_id, phase_assignment_id = excluded.phase_assignment_id,
		phase_assignment_entry = excluded.phase_assignment_entry, phase_assignment_revision = excluded.phase_assignment_revision,
		shim_record = excluded.shim_record, plugin_contract_floor = excluded.plugin_contract_floor, owner_step = excluded.owner_step,
		prompt_reason = excluded.prompt_reason,
		answered_failures = case
			when pending_task_deliveries.answered_failures->>'delivery' = excluded.delivery_id
				and coalesce((pending_task_deliveries.answered_failures->>'told')::boolean, false)
			then coalesce(excluded.answered_failures, pending_task_deliveries.answered_failures) || '{"told": true}'::jsonb
			else excluded.answered_failures end,
		task_launch = excluded.task_launch`,
		string(token), d.ID, d.Task, string(d.Phase), int64(d.Generation), d.Entry,
		d.CheckLook.Look, instant(d.CheckLook.OpenedAt), d.QueuedAt, instant(d.DeliveredAt), d.MarkedBy,
		instant(d.ConfirmedAt), d.Interrupted, d.Prompted, d.OutOfMemory,
		d.SendFailures, instant(d.LastSendFailureAt), d.LastSendError, kept,
		d.ProviderErrorRetries, d.ProviderErrorNote, resume, news, carried, d.Ran, d.NewsOnly, d.RoundNamed,
		startAt, int64(d.RetroRun), d.LookID, string(d.Agent), newsMark, carriedMark, d.PlanTask, d.Branch, string(d.Role), d.WaitID,
		assignmentID, d.PhaseAssignmentEntry, assignmentRevision, shimRecord, floor, ownerStep, d.Reason, answered, taskLaunch,
	)
	if err != nil {
		return fmt.Errorf("put delivery %s on %s: %w", d.ID, token, err)
	}
	if unconfirmed {
		return holdKeptDecisions(ctx, tx, token, d.ID, kept)
	}
	return tellKeptDecisions(ctx, tx, token, d.ID)
}

func (s *Store) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	var over bool
	err := s.TransactTask(ctx, c.Token, d.Kept, func(ctx context.Context, tx pgx.Tx) (err error) {
		over, err = s.PutClaimAndDeliveryTx(ctx, tx, c, d)
		return err
	})
	if err != nil {
		return false, err
	}
	return over, nil
}

func (s *Store) PutClaimAndDeliveryTx(ctx context.Context, tx pgx.Tx, c supervise.Claim, d supervise.Delivery) (bool, error) {
	over, _, err := s.PutClaimAndDeliveryResultTx(ctx, tx, c, d)
	return over, err
}

// PutClaimAndDeliveryResultTx reports whether the delivery was written under the claim-row lock.
func (s *Store) PutClaimAndDeliveryResultTx(ctx context.Context, tx pgx.Tx, c supervise.Claim, d supervise.Delivery) (over, delivered bool, err error) {
	guardClaimCommit(ctx)
	replay := replaysPauseStop(ctx, c)
	over, stale, err := s.putClaimRow(ctx, tx, c, replay)
	if err != nil {
		return false, false, err
	}
	if stale && replay {
		return over, false, nil
	}
	if err := s.lookOnceTaken(ctx, tx, c.Token, d); err != nil {
		return over, false, err
	}
	if err := putDelivery(ctx, tx, c.Token, d); err != nil {
		return false, false, err
	}
	return over, true, nil
}

func (s *Store) RetireDelivery(ctx context.Context, c supervise.Claim, deliveryID string) (bool, error) {
	var over bool
	err := s.TransactTask(ctx, c.Token, nil, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockCompletionTarget(ctx, tx, &c); err != nil {
			return err
		}
		var err error
		if over, _, err = s.putClaimRow(ctx, tx, c, false); err != nil {
			return err
		}
		var assignmentID, phaseName, planTask string
		var assignmentRevision, issueGeneration, assignmentEntry int64
		var untaken bool
		err = tx.QueryRow(ctx,
			`delete from pending_task_deliveries where claim_token=$1 and delivery_id=$2
			 returning phase_assignment_id, phase_assignment_revision, generation, phase, plan_task, phase_assignment_entry, confirmed_at is null`,
			string(c.Token), deliveryID,
		).Scan(&assignmentID, &assignmentRevision, &issueGeneration, &phaseName, &planTask, &assignmentEntry, &untaken)
		if errors.Is(err, pgx.ErrNoRows) {
			return fencedRefusal(ctx, tx, c.Token, fmt.Sprintf("retire delivery %s on %s", deliveryID, c.Token))
		}
		if err != nil {
			return fmt.Errorf("retire delivery %s on %s: %w", deliveryID, c.Token, err)
		}
		if news := s.newsLookOf(c); news != nil && untaken {
			if err := news(ctx, tx, c.Tree); err != nil {
				return fmt.Errorf("retire delivery %s on %s: queue the look at the news of tree %s: %w", deliveryID, c.Token, c.Tree, err)
			}
		}
		if completion := c.CompletionWrite; completion.Revision != 0 &&
			(assignmentID != deliveryID || uint64(completion.Revision) != uint64(assignmentRevision) ||
				issueGeneration < 0 || completion.Generation != uint64(issueGeneration) ||
				string(completion.Phase) != phaseName || completion.PlanTask != planTask || completion.Entry != assignmentEntry) {
			c.CompletionWrite = supervise.PhaseCompletion{}
		}
		if err := writePhaseCompletion(ctx, tx, c); err != nil {
			return err
		}
		return releaseKeptDecisions(ctx, tx, c.Token, deliveryID)
	})
	if err != nil {
		return false, err
	}
	return over, nil
}

func (s *Store) MarkDeliveryRan(ctx context.Context, token claim.Token, deliveryID string) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var (
			confirmed *time.Time
			carried   []byte
			mark      int64
		)
		err := tx.QueryRow(ctx, `update pending_task_deliveries set carried_ran = true
			where claim_token = $1 and delivery_id = $2
			returning confirmed_at, carried_news, carried_mark`,
			string(token), deliveryID,
		).Scan(&confirmed, &carried, &mark)
		if errors.Is(err, pgx.ErrNoRows) {
			return fencedRefusal(ctx, tx, token, fmt.Sprintf("mark delivery %s ran on %s", deliveryID, token))
		}
		if err != nil {
			return fmt.Errorf("mark delivery %s ran on %s: %w", deliveryID, token, err)
		}
		marked := supervise.Delivery{ID: deliveryID, ConfirmedAt: orZero(confirmed), Ran: true}
		return settleDesignNews(ctx, tx, token, marked, designNews(carried), mark)
	})
}

func fencedRefusal(ctx context.Context, tx pgx.Tx, token claim.Token, write string) error {
	var stored string
	switch err := tx.QueryRow(ctx,
		"select delivery_id from pending_task_deliveries where claim_token = $1",
		string(token),
	).Scan(&stored); {
	case errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("%s: %w", write, supervise.ErrNoSuchDelivery)
	case err != nil:
		return fmt.Errorf("read the pending delivery of %s: %w", token, err)
	default:
		return fmt.Errorf("%s: the row holds delivery %s: %w", write, stored, supervise.ErrOtherDelivery)
	}
}

type storedWakePlace struct {
	wakepace.SavedPlace
	ClaimState      string `json:"claim_state"`
	ClaimGeneration int64  `json:"claim_generation"`
}

type storedAnswer struct {
	Model           string `json:"model"`
	ClaimSession    string `json:"claim_session"`
	ClaimState      string `json:"claim_state"`
	ClaimGeneration int64  `json:"claim_generation"`
}

func scanClaim(row pgx.Row) (supervise.Claim, error) {
	var (
		c                                                    supervise.Claim
		token, role, state                                   string
		cause, pendingCause                                  string
		failedAt                                             *time.Time
		generation                                           int64
		agentResumeGeneration                                int64
		reviewLaunchGeneration                               int64
		locator                                              []byte
		working                                              *string
		workingIncarnation                                   string
		deliveryID, task                                     *string
		markedBy                                             *string
		deliveryPhase                                        *string
		deliveryGeneration                                   *int64
		deliveryEntry                                        *int64
		assignmentID                                         string
		assignmentEntry                                      int64
		completedGeneration                                  int64
		workRevision, completionRevision, assignmentRevision int64
		shimRecord                                           []byte
		completedPhase                                       string
		deliveryCheckLook                                    *int
		deliveryCheckOpened                                  *time.Time
		deliveryRetroRun                                     *int64
		servingGeneration                                    int64
		servingCheckLook                                     int
		servingCheckOpened                                   *time.Time
		servingRetroRun                                      int64
		handshakeGeneration                                  int64
		handshakeQueued                                      *time.Time
		handshakeConfirmed                                   *time.Time
		enrollmentID, enrollmentIC                           *string
		queuedAt, delivered                                  *time.Time
		confirmed                                            *time.Time
		interrupted, prompted                                *bool
		outOfMemory                                          *bool
		sendFailures                                         *int64
		lastSendFailure                                      *time.Time
		lastSendError                                        *string
		turnStart, turnEnd                                   *time.Time
		messageMark, signOffMark                             *time.Time
		lastReady                                            *time.Time
		deathAt, startFailureAt                              *time.Time
		deathDigest, failureDigest                           []byte
		outcomes                                             []byte
		abandoned                                            []byte
		endedWork, endCause                                  []byte
		sessionRun                                           []byte
		updateOpened, updateTasked                           *time.Time
		updateSignalled, updateTold                          *time.Time
		repository, repositoryRound                          string
		kept, news, carried                                  []byte
		ran, newsOnly                                        bool
		retries                                              *int64
		note                                                 *string
		resume                                               []byte
		roundNamed                                           *bool
		startAt                                              []byte
		stepAt, turnStarted                                  *time.Time
		stepStarted, stepEnded                               *time.Time
		reportedAt, reminderAt, backgroundSince              *time.Time
		kinds, lookID, planTask                              string
		branch, deliveryAgent, promptReason                  string
		startPhase                                           string
		startGeneration                                      int64
		startPlanTask                                        string
		startObligation                                      []byte
		pluginContractFloor                                  []byte
		answeredFailures                                     []byte
		ownerStep                                            []byte
		taskLaunch                                           *storedTaskLaunch
		sessionAgent                                         string
		roleEntries                                          []byte
		deliveryRole                                         string
		waitID                                               string
		readmissions                                         []byte
		processEnded, endedTurn                              *time.Time
		endedGeneration                                      int64
		startOwedGeneration                                  int64
		endedTurnClosed, turnBefore                          *time.Time
		startOwed                                            *time.Time
		wakePlace, answeredModel                             []byte
		terminalCapabilityGeneration                         int64
		exhaustedAt                                          *time.Time
	)
	err := row.Scan(&token, &c.Project, &c.Tree, &c.Issue, &role, &generation, &c.OperatorTree, &c.Session,
		&c.SessionFile, &locator, &working, &workingIncarnation,
		&state, &c.Failure, &c.PodEnd, &cause, &failedAt, &pendingCause, &c.LeakCheckCause,
		&c.Budgets.LaunchFailures, &c.Budgets.Deaths, &c.Budgets.PromptFailures,
		&c.Budgets.PromptRetires, &c.BootTokenHash, &c.CapabilityHash, &c.TerminalCapabilityHash, &terminalCapabilityGeneration,
		&c.UncertainStreak,
		&c.LastStartRow, &c.StoppedStartRow, &servingGeneration, &c.GivenEntry, &c.ServedEntry, &roleEntries,
		&c.Handshake.Entry, &handshakeGeneration, &handshakeQueued, &handshakeConfirmed,
		&servingCheckLook, &servingCheckOpened, &servingRetroRun,
		&enrollmentID, &enrollmentIC, &c.PodSessionRegistered,
		&c.PluginContract, &c.PluginRelaunchFor, &agentResumeGeneration, &c.ReviewLaunchHead, &reviewLaunchGeneration, &c.DeliveredRows,
		&turnStart, &turnEnd, &messageMark, &c.SignOffMarkRow, &signOffMark, &c.SignOffMarkEntry,
		&c.LastDeathCause, &deathAt, &deathDigest, &c.LastStartFailure, &startFailureAt, &failureDigest, &lastReady,
		&outcomes, &abandoned, &endedWork, &c.EndKeptTask, &c.ProjectReleaseStopped, &sessionRun,
		&c.UpdateRound, &c.UpdateReasons, &repository, &repositoryRound, &updateOpened, &updateTasked, &updateSignalled,
		&c.UpdateHead, &updateTold,
		&c.UpdateLeftRound, &c.ProviderErrorRun, &c.DeathCharged,
		&stepAt, &turnStarted, &c.Step.Tool, &c.Step.CallID, &c.Step.ArgsBytes,
		&c.Step.ArgsHash, &stepStarted, &stepEnded,
		&reportedAt, &c.ActivityBackground, &backgroundSince, &kinds, &reminderAt,
		&startPhase, &startGeneration, &startPlanTask, &sessionAgent, &c.LaunchFailureTimes, &readmissions,
		&c.CompletedPhase.Session, &completedGeneration, &completedPhase, &c.CompletedPhase.PlanTask, &c.CompletedPhase.Entry,
		&workRevision, &c.WorkRevisionOp, &completionRevision,
		&processEnded, &endedGeneration, &endedTurn, &endedTurnClosed, &turnBefore, &startOwed,
		&c.ProcessEnded.Incarnation, &startOwedGeneration,
		&c.PodReplacement.Operation, &c.PodReplacement.Incarnation, &c.PodReplacement.PodUID, &c.LaunchProfile,
		&deliveryID, &task, &deliveryPhase, &deliveryGeneration, &deliveryEntry, &deliveryCheckLook, &deliveryCheckOpened, &deliveryRetroRun,
		&queuedAt, &delivered, &markedBy, &confirmed, &interrupted, &prompted, &outOfMemory,
		&sendFailures, &lastSendFailure, &lastSendError, &kept, &retries, &note, &resume, &news, &carried, &ran,
		&newsOnly, &roundNamed, &startAt, &lookID, &deliveryAgent, &planTask, &branch, &deliveryRole, &waitID,
		&assignmentID, &assignmentEntry, &assignmentRevision, &wakePlace, &answeredModel, &startObligation, &shimRecord, &pluginContractFloor,
		&ownerStep, &promptReason, &c.Over, &answeredFailures, &taskLaunch, &c.NativeTaskStartBinding, &c.BootRelaunchOwed, &exhaustedAt,
		&c.ArchitectExitStreak, &c.ArchitectExitStep, &endCause)
	if errors.Is(err, pgx.ErrNoRows) {
		return supervise.Claim{}, err
	}
	if err != nil {
		return supervise.Claim{}, fmt.Errorf("read claim: %w", err)
	}
	c.TerminalCapabilityGeneration = uint64(terminalCapabilityGeneration)
	c.WorkRevision = supervise.WorkRevision(workRevision)
	c.CompletedPhase.Revision = supervise.WorkRevision(completionRevision)
	if len(wakePlace) != 0 {
		var stored storedWakePlace
		if err := json.Unmarshal(wakePlace, &stored); err != nil {
			return supervise.Claim{}, fmt.Errorf("read claim %s wake position: %w", token, err)
		}
		if stored.ClaimState == state && stored.ClaimGeneration == generation {
			c.WakePlace = &stored.SavedPlace
		}
	}
	if len(answeredModel) != 0 {
		var stored storedAnswer
		if err := json.Unmarshal(answeredModel, &stored); err != nil {
			return supervise.Claim{}, fmt.Errorf("read claim %s answered model: %w", token, err)
		}
		if stored.ClaimSession == c.Session && stored.ClaimState == state && stored.ClaimGeneration == generation {
			c.AnsweredModel = stored.Model
		}
	}
	if len(c.DeliveredRows) == 0 {
		c.DeliveredRows = nil
	}
	if len(c.LaunchFailureTimes) == 0 {
		c.LaunchFailureTimes = nil
	}
	if err := json.Unmarshal(readmissions, &c.Readmissions); err != nil {
		return supervise.Claim{}, fmt.Errorf("read the re-admissions of claim %s: %w", token, err)
	}
	if len(c.Readmissions) == 0 {
		c.Readmissions = nil
	}
	c.Token, c.Role, c.State = claim.Token(token), claim.Role(role), claimStateOf(state, exhaustedAt, failedAt)
	c.FailureCause, c.PendingCause = supervise.FailureCause(cause), supervise.FailureCause(pendingCause)
	c.FailedAt = orZero(failedAt)
	c.Generation, c.ServingGeneration = uint64(generation), uint64(servingGeneration)
	c.AgentResumeGeneration = uint64(agentResumeGeneration)
	c.CompletedPhase.Generation, c.CompletedPhase.Phase = uint64(completedGeneration), phase.Phase(completedPhase)
	c.ReviewLaunchGeneration = uint64(reviewLaunchGeneration)
	c.ServingCheckLook = supervise.CheckLook{Look: servingCheckLook, OpenedAt: orZero(servingCheckOpened)}
	c.ServingRetroRun = supervise.RetroRun(servingRetroRun)
	c.Handshake.Generation = uint64(handshakeGeneration)
	c.Handshake.QueuedAt, c.Handshake.ConfirmedAt = orZero(handshakeQueued), orZero(handshakeConfirmed)
	if c.RoleEntries, err = supervise.DecodeRoleEntries(roleEntries); err != nil {
		return supervise.Claim{}, fmt.Errorf("read claim %s: %w", token, err)
	}
	if len(outcomes) > 0 {
		if err := json.Unmarshal(outcomes, &c.TurnOutcomes); err != nil {
			return supervise.Claim{}, fmt.Errorf("read claim %s: decode its turn outcomes: %w", token, err)
		}
		if len(c.TurnOutcomes) == 0 {
			c.TurnOutcomes = nil
		}
	}
	if abandoned != nil {
		if err := json.Unmarshal(abandoned, &c.Abandoned); err != nil {
			return supervise.Claim{}, fmt.Errorf("read claim %s: decode its abandoned session: %w", token, err)
		}
	}
	if endedWork != nil {
		if err := json.Unmarshal(endedWork, &c.EndedWork); err != nil {
			return supervise.Claim{}, fmt.Errorf("read claim %s: decode what its last let-go ended: %w", token, err)
		}
	}
	if endCause != nil {
		if err := json.Unmarshal(endCause, &c.EndCause); err != nil {
			return supervise.Claim{}, fmt.Errorf("read claim %s: decode the cause of its last end: %w", token, err)
		}
	}
	var savedRun storedSessionRun
	if err := json.Unmarshal(sessionRun, &savedRun); err != nil {
		return supervise.Claim{}, fmt.Errorf("read claim %s: decode its session's run: %w", token, err)
	}
	c.SessionRun, c.Handoff = savedRun.SessionRun, savedRun.Handoff
	c.BoundHarness = savedRun.BoundHarness
	c.PendingEnrollment = savedRun.PendingEnrollment
	c.OwnerRevision, c.EnrollmentCompensating = savedRun.OwnerRevision, savedRun.EnrollmentCompensating
	c.LastTurnStart, c.LastTurnEnd, c.LastReady = orZero(turnStart), orZero(turnEnd), orZero(lastReady)
	c.MessageMarkAt, c.SignOffMarkAt = orZero(messageMark), orZero(signOffMark)
	c.LastDeathAt = causeTime(c.LastDeathCause, deathAt, deathDigest)
	c.LastStartFailureAt = causeTime(c.LastStartFailure, startFailureAt, failureDigest)
	if c.LastStartFailureAt.Before(c.LastReady) {
		c.LastStartFailureAt = time.Time{}
	}
	c.UpdateOpenedAt, c.UpdateTaskedAt, c.UpdateSignalledAt, c.UpdateToldAt = updateOpened, updateTasked, updateSignalled, updateTold
	if c.UpdateRepository, err = roundRepositoryOf(repository, repositoryRound, c.UpdateRound); err != nil {
		return supervise.Claim{}, fmt.Errorf("read claim %s: %w", token, err)
	}
	c.Step.At, c.Step.TurnStartedAt = orZero(stepAt), orZero(turnStarted)
	c.Step.StartedAt, c.Step.EndedAt = orZero(stepStarted), orZero(stepEnded)
	c.ActivityAt, c.ActivityNextReminderAt = orZero(reportedAt), orZero(reminderAt)
	c.ActivityBackgroundSince = orZero(backgroundSince)
	c.Start = supervise.StartWork{Phase: phase.Phase(startPhase), Generation: uint64(startGeneration), PlanTask: startPlanTask}
	if err := json.Unmarshal(startObligation, &c.Start.Obligation); err != nil {
		return supervise.Claim{}, fmt.Errorf("read claim %s start obligation: %w", token, err)
	}
	if c.Start.Obligation != (supervise.StartObligation{}) && !c.Start.Obligation.Valid() {
		return supervise.Claim{}, fmt.Errorf("read claim %s: incomplete start obligation", token)
	}
	c.SessionAgent = plan.AgentID(sessionAgent)
	c.ProcessEnded = supervise.EndedProcess{At: orZero(processEnded), Generation: uint64(endedGeneration),
		Incarnation: c.ProcessEnded.Incarnation,
		TurnStart:   orZero(endedTurn), TurnClosedAt: orZero(endedTurnClosed), TurnEndBefore: orZero(turnBefore)}
	c.StartOwedSince, c.StartOwedGeneration = orZero(startOwed), uint64(startOwedGeneration)
	if kinds != "" {
		c.ActivityKinds = strings.Split(kinds, ",")
	}
	if locator != nil {
		var loc runtime.Locator
		if err := json.Unmarshal(locator, &loc); err != nil {
			return supervise.Claim{}, fmt.Errorf("read claim %s: decode its locator: %w", token, err)
		}
		if err := loc.Validate(); err != nil {
			return supervise.Claim{}, fmt.Errorf("read claim %s: %w", token, err)
		}
		c.Locator = &loc
	}
	if c.WorkingRepository, err = workingRepositoryOf(working, workingIncarnation, c.Locator); err != nil {
		return supervise.Claim{}, fmt.Errorf("read claim %s: %w", token, err)
	}
	if enrollmentID != nil && enrollmentIC != nil {
		c.Enrollment = &supervise.Enrollment{ID: *enrollmentID, Incarnation: *enrollmentIC}
	}
	if deliveryID != nil {
		wait, err := resumeOf(resume, *deliveryID)
		if err != nil {
			return supervise.Claim{}, fmt.Errorf("read claim %s: %w", token, err)
		}
		shim, err := shimRecordOf(shimRecord, *deliveryID)
		if err != nil {
			return supervise.Claim{}, fmt.Errorf("read claim %s: %w", token, err)
		}
		floor, err := pluginContractFloorOf(pluginContractFloor, *deliveryID)
		if err != nil {
			return supervise.Claim{}, fmt.Errorf("read claim %s: %w", token, err)
		}
		step, err := supervise.OwnerStepOf(ownerStep, *deliveryID)
		if err != nil {
			return supervise.Claim{}, fmt.Errorf("read claim %s: %w", token, err)
		}
		answered, err := answeredFailuresOf(answeredFailures, *deliveryID)
		if err != nil {
			return supervise.Claim{}, fmt.Errorf("read claim %s: %w", token, err)
		}
		c.Pending = &supervise.Delivery{
			ID:                      *deliveryID,
			Reason:                  promptReason,
			Task:                    *task,
			Phase:                   phase.Phase(*deliveryPhase),
			Generation:              uint64(orZeroInt(deliveryGeneration)),
			Entry:                   orZeroInt(deliveryEntry),
			Role:                    claim.Role(deliveryRole),
			PhaseAssignment:         assignmentID != "" && assignmentID == *deliveryID,
			PhaseAssignmentEntry:    assignmentEntry,
			PhaseAssignmentRevision: supervise.WorkRevision(assignmentRevision),
			ShimRecord:              shim,
			MinPluginContract:       floor,
			OwnerStep:               step,
			CheckLook:               supervise.CheckLook{Look: *deliveryCheckLook, OpenedAt: orZero(deliveryCheckOpened)},
			RetroRun:                supervise.RetroRun(orZeroInt(deliveryRetroRun)),
			QueuedAt:                *queuedAt,
			DeliveredAt:             orZero(delivered),
			MarkedBy:                *markedBy,
			ConfirmedAt:             orZero(confirmed),
			Interrupted:             orFalse(interrupted),
			Prompted:                orFalse(prompted),
			OutOfMemory:             orFalse(outOfMemory),
			SendFailures:            int(orZeroInt(sendFailures)),
			LastSendFailureAt:       orZero(lastSendFailure),
			LastSendError:           *lastSendError,
			AnsweredFailures:        answered.Failures,
			AnsweredTold:            answered.Told,
			IssuedSends:             answered.issuedSends(),
			Kept:                    keptDecisions(kept),
			Resume:                  wait,
			News:                    designNews(news),
			Carried:                 designNews(carried),
			Ran:                     ran,
			NewsOnly:                newsOnly,
			ProviderErrorRetries:    int(orZeroInt(retries)),
			ProviderErrorNote:       *note,
			RoundNamed:              orFalse(roundNamed),
			LookID:                  lookID,
			Agent:                   plan.AgentID(deliveryAgent),
			PlanTask:                planTask,
			Branch:                  branch,
			WaitID:                  waitID,
		}
		if taskLaunch != nil && taskLaunch.DeliveryID == *deliveryID {
			c.Pending.TaskLaunch = &taskLaunch.TaskLaunch
			c.Pending.TaskLaunchProof = taskLaunch.TaskLaunchProof
		}
		if !c.Pending.PhaseAssignment {
			c.Pending.PhaseAssignmentRevision = 0
		}
		if startAt != nil {
			if err := json.Unmarshal(startAt, &c.Pending.StartAt); err != nil {
				return supervise.Claim{}, fmt.Errorf("read claim %s: decode its delivery's start at the branch: %w", token, err)
			}
		}
	}
	return c, nil
}

func roundRepositoryColumns(c supervise.Claim) (repository, round string) {
	repository = c.UpdateRepository.StringOrEmpty()
	if repository != "" {
		round = c.UpdateRound
	}
	return repository, round
}

func roundRepositoryOf(repository, written, round string) (ghrepo.Repository, error) {
	if repository == "" || written != round {
		return ghrepo.Repository{}, nil
	}
	return ghrepo.Parse("its update round's repository", repository)
}

func workingRepositoryColumns(c supervise.Claim) (repository *string, incarnation string) {
	if c.WorkingRepository == nil || c.Locator == nil {
		return nil, ""
	}
	name := c.WorkingRepository.StringOrEmpty()
	return &name, c.Locator.Incarnation
}

func workingRepositoryOf(repository *string, written string, loc *runtime.Locator) (*ghrepo.Repository, error) {
	if repository == nil || loc == nil || written != loc.Incarnation {
		return nil, nil
	}
	if *repository == "" {
		return &ghrepo.Repository{}, nil
	}
	repo, err := ghrepo.Parse("the repository its process works", *repository)
	if err != nil {
		return nil, err
	}
	return &repo, nil
}

type storedResume struct {
	Delivery string          `json:"delivery"`
	Wait     json.RawMessage `json:"wait"`
}

func resumeColumn(d supervise.Delivery) ([]byte, error) {
	if len(d.Resume) == 0 {
		return nil, nil
	}
	column, err := json.Marshal(storedResume{Delivery: d.ID, Wait: d.Resume})
	if err != nil {
		return nil, fmt.Errorf("encode the wait its resume task answers: %w", err)
	}
	return column, nil
}

func resumeOf(column []byte, id string) ([]byte, error) {
	if len(column) == 0 {
		return nil, nil
	}
	var stored storedResume
	if err := json.Unmarshal(column, &stored); err != nil {
		return nil, fmt.Errorf("decode the wait its resume task answers: %w", err)
	}
	if stored.Delivery != id || len(stored.Wait) == 0 {
		return nil, nil
	}
	return []byte(stored.Wait), nil
}

type storedPluginContractFloor struct {
	Delivery string `json:"delivery"`
	Minimum  int    `json:"minimum"`
}

func pluginContractFloorColumn(d supervise.Delivery) ([]byte, error) {
	switch {
	case d.MinPluginContract == 0:
		return nil, nil
	case d.MinPluginContract < 0:
		return nil, fmt.Errorf("negative plugin contract floor %d", d.MinPluginContract)
	default:
		return json.Marshal(storedPluginContractFloor{Delivery: d.ID, Minimum: d.MinPluginContract})
	}
}

func pluginContractFloorOf(column []byte, delivery string) (int, error) {
	if len(column) == 0 {
		return 0, nil
	}
	var stored storedPluginContractFloor
	if err := json.Unmarshal(column, &stored); err != nil {
		return 0, fmt.Errorf("decode the delivery's plugin contract floor: %w", err)
	}
	if stored.Delivery != delivery {
		return 0, nil
	}
	if stored.Minimum <= 0 {
		return 0, fmt.Errorf("invalid floor %d for delivery %s", stored.Minimum, delivery)
	}
	return stored.Minimum, nil
}

type storedAnsweredFailures struct {
	Delivery string             `json:"delivery"`
	Failures int                `json:"failures"`
	Told     bool               `json:"told,omitempty"`
	Sends    []storedIssuedSend `json:"sends,omitempty"`
}

type storedIssuedSend struct {
	Request    string `json:"request"`
	Generation uint64 `json:"generation"`
	Answered   bool   `json:"answered,omitempty"`
}

func (s storedAnsweredFailures) issuedSends() []supervise.IssuedSend {
	var sends []supervise.IssuedSend
	for _, send := range s.Sends {
		sends = append(sends, supervise.IssuedSend{Request: send.Request, Generation: send.Generation, Answered: send.Answered})
	}
	return sends
}

func answeredFailuresColumn(d supervise.Delivery) ([]byte, error) {
	if d.AnsweredFailures == 0 && !d.AnsweredTold && len(d.IssuedSends) == 0 {
		return nil, nil
	}
	if d.AnsweredFailures < 0 {
		return nil, fmt.Errorf("negative answered failures %d", d.AnsweredFailures)
	}
	stored := storedAnsweredFailures{Delivery: d.ID, Failures: d.AnsweredFailures, Told: d.AnsweredTold}
	for _, send := range d.IssuedSends {
		stored.Sends = append(stored.Sends, storedIssuedSend{Request: send.Request, Generation: send.Generation, Answered: send.Answered})
	}
	return json.Marshal(stored)
}

func answeredFailuresOf(column []byte, delivery string) (storedAnsweredFailures, error) {
	if len(column) == 0 {
		return storedAnsweredFailures{}, nil
	}
	var stored storedAnsweredFailures
	if err := json.Unmarshal(column, &stored); err != nil {
		return storedAnsweredFailures{}, fmt.Errorf("decode the delivery's answered failures: %w", err)
	}
	if stored.Delivery != delivery {
		return storedAnsweredFailures{}, nil
	}
	return stored, nil
}

// TellAnsweredFailures marks delivery d of the claim token as told of its answered failures and runs
// tell in the same transaction, only where the claim's row holds d and its mark is not set. It
// answers whether it set the mark, and an error wrapping supervise.ErrNoSuchDelivery or
// supervise.ErrOtherDelivery where the row holds no d. The mark and what tell writes commit together
// or not at all, so a delivery is told once, however often the caller asks again after a failure or a
// restart.
func (s *Store) TellAnsweredFailures(ctx context.Context, token claim.Token, d supervise.Delivery, tell func(context.Context) error) (bool, error) {
	told := d
	told.AnsweredTold = true
	column, err := answeredFailuresColumn(told)
	if err != nil {
		return false, refusedRow(supervise.RuleJSONEncode, "mark delivery %s on %s told: %w", d.ID, token, err)
	}
	marked := false
	err = Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var before bool
		err := tx.QueryRow(ctx, `select coalesce(answered_failures->>'delivery' = $2 and (answered_failures->>'told')::boolean, false)
			from pending_task_deliveries where claim_token = $1 and delivery_id = $2 for update`,
			string(token), d.ID).Scan(&before)
		if errors.Is(err, pgx.ErrNoRows) {
			return fencedRefusal(ctx, tx, token, fmt.Sprintf("mark delivery %s on %s told", d.ID, token))
		}
		if err != nil {
			return fmt.Errorf("mark delivery %s on %s told: %w", d.ID, token, err)
		}
		if before {
			return nil
		}
		if _, err := tx.Exec(ctx, `update pending_task_deliveries set answered_failures = $3::jsonb
			where claim_token = $1 and delivery_id = $2`, string(token), d.ID, column); err != nil {
			return fmt.Errorf("mark delivery %s on %s told: %w", d.ID, token, err)
		}
		marked = true
		return tell(ctx)
	})
	if err != nil {
		return false, err
	}
	return marked, nil
}

type storedShimRecord struct {
	Delivery   string `json:"delivery"`
	Generation uint64 `json:"generation"`
	News       []byte `json:"news,omitempty"`
	Known      bool   `json:"known,omitempty"`
}

func shimRecordColumn(d supervise.Delivery) ([]byte, error) {
	r := d.ShimRecord
	if r.Generation == 0 {
		return nil, nil
	}
	column, err := json.Marshal(storedShimRecord{Delivery: d.ID, Generation: r.Generation, News: r.News, Known: r.Known})
	if err != nil {
		return nil, fmt.Errorf("encode what it knew of the shim's record: %w", err)
	}
	return column, nil
}

func shimRecordOf(column []byte, id string) (supervise.ShimRecord, error) {
	if len(column) == 0 {
		return supervise.ShimRecord{}, nil
	}
	var stored storedShimRecord
	if err := json.Unmarshal(column, &stored); err != nil {
		return supervise.ShimRecord{}, fmt.Errorf("decode what it knew of the shim's record: %w", err)
	}
	if stored.Delivery != id {
		return supervise.ShimRecord{}, nil
	}
	return supervise.ShimRecord{Generation: stored.Generation, News: stored.News, Known: stored.Known}, nil
}

func instant(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func keptDecisions(kept []byte) []byte {
	if len(kept) == 0 || string(kept) == "{}" {
		return nil
	}
	return kept
}

func orFalse(value *bool) bool {
	return value != nil && *value
}

func orZeroInt(value *int64) int64 {
	if value == nil {
		return 0
	}
	return *value
}

func orZero(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

func causeTime(cause string, at *time.Time, digest []byte) time.Time {
	if cause == "" || at == nil || !bytes.Equal(digest, causeDigest(cause, *at)) {
		return time.Time{}
	}
	return *at
}

func causeDigest(cause string, at time.Time) []byte {
	if at.IsZero() {
		return nil
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(cause))
	return h.Sum(nil)
}
