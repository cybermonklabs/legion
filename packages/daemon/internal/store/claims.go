package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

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

const claimColumns = `select c.token, c.project, c.tree, c.issue, c.role, c.generation, c.tree_epoch, c.session,
	c.session_file, c.locator, c.working_repository, c.working_repository_incarnation,
	c.state, c.failure, c.pod_end, c.failure_cause, c.failed_at, c.pending_cause, c.leak_check_cause,
	c.launch_failures, c.deaths, c.prompt_failures, c.prompt_retires,
	c.boot_token_hash, c.capability_hash, c.uncertain_streak, c.last_start_row, c.serving_generation,
	c.given_entry, c.served_entry, c.role_entries, c.handshake_entry, c.handshake_generation, c.handshake_queued_at,
	c.handshake_confirmed_at, c.serving_check_look, c.serving_check_opened_at, c.serving_retro_run,
	c.agent_secrets_enrollment, c.agent_secrets_enrollment_incarnation,
	coalesce(c.agent_secrets_registered_incarnation, ''), c.suspended_by,
	c.plugin_contract, c.plugin_relaunch_for, c.agent_resume_generation,
	coalesce(c.review_launch_head, ''), coalesce(c.review_launch_generation, 0), c.delivered_rows,
	c.last_turn_start, c.last_turn_end, c.message_mark_at, coalesce(c.sign_off_mark_row, 0), c.sign_off_mark_at,
	coalesce(c.sign_off_mark_entry, 0),
	c.last_death_cause, c.last_death_at, c.last_death_digest,
	c.last_start_failure, c.last_start_failure_at, c.last_start_failure_digest, c.last_ready,
	c.turn_outcomes, c.abandoned_session, c.ended_work, c.session_run,
	c.update_round, c.update_reasons, c.update_repository, c.update_repository_round,
	c.update_opened_at, c.update_tasked_at, c.update_signalled_at, c.update_head, c.update_told_at,
	c.update_left_round, c.provider_error_run, c.death_charged,
	c.step_at, c.turn_started_at, c.step_tool, c.step_call_id, c.step_args_bytes,
	c.step_args_hash, c.step_started_at, c.step_ended_at,
	c.activity_at, c.activity_background, c.activity_background_since, c.activity_kinds, c.activity_next_reminder_at,
	c.start_phase, c.start_generation, c.start_plan_task, c.session_agent, c.step_suspended, c.launch_failure_times, c.readmissions,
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
	c.answered_model, c.start_obligation, d.shim_record`

const claimSelect = claimColumns + `
	from claims c left join pending_task_deliveries d on d.claim_token = c.token`

// PutClaim persists an admitted claim's state: every write a claim's machine makes. A claim enters
// the store through AdmitClaim, which binds it to its tree's open lifecycle first; PutClaim alone
// writes historical state in migrations and test fixtures. The write and any role-holder
// publication or state event it queues share one transaction (putClaim).
//
// It never writes the claim's message mark (claims.message_mark_at) or its sign-off mark
// (claims.sign_off_mark_row, sign_off_mark_at, sign_off_mark_entry): a machine writes the whole
// claim it holds in memory, so a mark written here would undo one made since that machine read the
// claim, and MarkClaimMessageTx and MarkClaimSignOff alone write them. It clears the message mark
// as the claim retires. It ends the sign-off mark, nulling its time and keeping its row, as the
// claim moves into retired and where the claim ended the mark of the row the store holds
// (supervise's endSignOffMark), never a newer one. A retired claim takes no message mark
// (MarkClaimMessageTx), but it takes the sign-off mark of the newer start row that brings it back
// (MarkClaimSignOff), and that start's admission writes the claim still retired (AdmitClaim), so
// only the move into retired ends it there.
func (s *Store) PutClaim(ctx context.Context, c supervise.Claim) error {
	var wrote error
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		wrote = s.putClaim(ctx, tx, c)
		return wrote
	}); err != nil {
		if wrote == nil {
			return fmt.Errorf("put claim %s: %w", c.Token, err)
		}
		return err
	}
	return nil
}

// PutClaimTx is PutClaim inside a caller's transaction: the stop a project's pause makes writes
// the claim with the pause's records in one transaction (decision 6 of dispatch://INFRA-3759,
// supervise.Deps.PauseStopped), so a stopped claim never stands without them. Like every claim
// write it goes through putClaim, so the publication of the issue's role sessions and the state
// event it queues are in the same transaction, and so are the wakes of what it queued, which run
// once the caller's transaction commits.
func (s *Store) PutClaimTx(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	return s.putClaim(ctx, tx, c)
}

// PutClaimActivity writes the five activity columns of token's claim row and nothing else: what
// that claim's session last reported of what it is doing (INFRA-945). The report is no part of
// the claim's machine state — it arrives between a machine's writes, and the machine's in-memory
// claim does not carry it — so one write of the whole row would erase every report sent since
// that machine read its claim; the claim's own writes carry no report and leave these columns
// alone but for a launch's, which clears them (putClaim), and the idle rule reads them through
// its own view (IdleClaim).
//
// Four of the columns are the report itself. The fifth, activity_background_since, is when the
// stretch of reports that each said background work runs began (supervise.Claim's
// ActivityBackgroundSince): a report that says work runs keeps the moment the stored report
// carries, or takes its own where the stored report said nothing runs, and a report that says
// nothing runs clears it. The session reports at every turn's end and on each change of what it
// reads, so the newest report's moment is minutes old while one job runs for hours, and only this
// column says how long the work has run. A stored running report with no recorded start, which
// only a row written by something other than this call holds, dates its stretch from itself.
//
// A report that says nothing runs ends the stretch it falls inside even when it arrives late, after
// a newer report of running work (ended): the work it found ended had ended by its reading, so the
// work the newer report names began after it, and the earliest moment of that work the store
// holds is the newer report's own. The stretch then starts there. Left as it stood, one stretch
// would cover two jobs: the second would take the first's notice identity, and a notice told of
// the first would say nothing of the second however long it ran.
//
// It writes only onto the launch the report belongs to, generation: a report of the claim's
// earlier launch — a dead process's, authenticated just before the relaunch — is never written
// over the launch's clear and the new process's empty report, since the update's own condition
// names the generation.
//
// A report older than the one recorded is dropped rather than written: a session fires its
// reports without an in-flight guard, so an earlier reading can land after a later one, and the
// pod would then be released on a reading the session has already replaced. Of such a report only
// a reading that nothing runs inside the stored stretch moves anything, the stretch's start, and
// nothing else of the row, updated_at included.
//
// It answers whether the store held the claim at generation when the statement began, which is
// not always whether it wrote. The answer is the outer select's, read from the snapshot the
// statement took as it began, while an update that waits on a row lock checks its condition
// again against the row the lock's holder committed (Postgres's READ COMMITTED). So a report of
// the earlier launch whose statement began after the launch's write committed finds no row at
// generation and is answered unknown, as the route answers a secret of a launch that is gone;
// and one whose update waited behind that write's row lock writes nothing, since the row it
// reads again is at the next generation, and is answered known all the same, so the route
// answers it 204. A report dropped as older than the one recorded is answered known too.
//
// The report's own clock is bounded to the daemon's, as the listener's is (decodeListenerWake):
// the session chooses every field of what it sends, and one reading dated ahead of the daemon's
// clock — a session whose host stepped its clock forward, corrected back afterwards — would
// drop every honest report after it under that same ordering guard, while the stale reading it
// left behind went on counting as current, background work and all.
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

// PutClaimStep writes the eight step columns of token's claim row and nothing else: what the
// daemon last saw that claim's agent do (INFRA-1274). The record is no part of the claim's
// machine state — it is built from the tool frames that arrive between a machine's writes, and
// the machine's in-memory claim does not carry it — so one write of the whole row would erase
// every step seen since that machine read its claim; the claim's own writes leave these columns
// alone, and the backstop reads them back with the claim (supervise.Claim.Step).
//
// A step older than the one recorded is dropped rather than written, as a session's activity
// report is: a connection hands its unflushed frames to the next one, so an earlier step can
// land after a later one, and a worker that has since gone quiet would read as stepping. It
// answers whether the store holds the claim at all, which a step of a claim the daemon has
// forgotten does not. Nothing bounds the step's clock the way PutClaimActivity bounds a
// session's: no frame carries a time of its own, and the daemon stamps every one of them on
// receipt from its own clock.
//
// Three fields of the record say what the write is for, each by its own zero value, which is how
// this package spells "not yet" to SQL (instant):
//
//   - A zero At records the call and leaves the claim's last-step time where it is. That is the
//     fence on a frame of a connection that is no longer the claim's — it has none now, or the
//     one it has was registered after that frame's (supervise's staleStep) — which is a frame of
//     a process the daemon has already replaced: it says what that agent was doing, and nothing
//     at all about what the claim is doing now. The shim's own backlog is not this case: it is
//     held while no daemon is attached and replayed on the next, live connection (internal/shim's
//     outbox), so those frames are stamped at receipt like any other.
//   - A zero TurnStartedAt leaves the stored turn start alone, so an ordinary step does not
//     erase the turn it belongs to. A turn's start writes it.
//   - An empty CallID carries no call, and the six call columns are left exactly as they stand.
//     The record is overwritten by the next call and never cleared, least of all at a turn's
//     end: the recovery this record exists for ends the hung process and starts a turn on the
//     replacement, and a turn's start that cleared the call would erase the one fact anybody
//     wanted — which call was open when the agent stopped. A write that does carry a call
//     writes all six, so no field of one call is ever read beside a field of another.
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

// ClaimStep is the step record of one claim: what the daemon last saw that claim's agent do, as
// the store holds it (PutClaimStep). It is the read behind every operator answer about one claim
// (internal/api's operatorAnswer), where reading every claim to serve one would be the whole
// table; the listing of them all reads them with their claims (claimSelect, scanClaim).
//
// A token no claim holds answers the zero record, which says the daemon has seen nothing of that
// agent — the same answer a claim that has neither begun a turn nor made a call gives, and the
// truthful one for a row that is gone.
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

// ClaimActivity is the activity report the store holds for launch generation of token's claim
// (PutClaimActivity's columns, the phase reminder aside), and whether it holds one: what a
// machine reads of the process it is letting go, which its own claim carries only as the machine
// read it at boot (supervise.Deps.ClaimActivity, the machine's recordEnd). It is read before the
// launch's own write, which clears the five columns as it moves the generation (putClaim).
//
// Only a report of that launch is answered. The columns hold the report of the launch the row
// records and of no other — a report is written onto the launch it was authenticated for alone
// (PutClaimActivity), and the write that moves the generation clears them — so a row at another
// generation, a row whose launch has reported nothing (activity_at null) and a token no claim
// holds all answer no report.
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

func (s *Store) putClaim(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	holders, state, left := s.queuesRoleHolders(c), s.queuesState(c), s.queuesLeftSessionRelease(c)
	if !holders && state == nil && !left {
		return upsertClaimAndWork(ctx, tx, c)
	}
	stored, err := lockedClaim(ctx, tx, c, state)
	if err != nil {
		return fmt.Errorf("put claim %s: %w", c.Token, err)
	}
	if err := upsertClaimAndWork(ctx, tx, c); err != nil {
		return err
	}
	if holders && roleHolder(c.State, c.SuspendedBy, c.Session) != roleHolder(stored.state, stored.suspendedBy, stored.session) {
		queued, err := EnqueueRoleHolders(ctx, tx, c.Project, c.Issue, time.Now().UTC())
		if err != nil {
			return fmt.Errorf("put claim %s: %w", c.Token, err)
		}
		if queued {
			pg.OnCommit(ctx, func() { s.wakeRoleHolders(c.Issue) })
		}
	}
	if state != nil {
		queued, err := queueClaimState(ctx, tx, state, c, stored)
		if err != nil {
			return fmt.Errorf("put claim %s: %w", c.Token, err)
		}
		if queued {
			pg.OnCommit(ctx, state.woken)
		}
	}
	if left && stored.session != "" && c.Session != stored.session {
		if err := enqueueLeftSessionRelease(ctx, tx, c.Issue, stored.session, time.Now().UTC()); err != nil {
			return fmt.Errorf("put claim %s: %w", c.Token, err)
		}
		pg.OnCommit(ctx, func() { s.wakeLeftSessionRelease(c.Issue) })
	}
	return nil
}

type storedClaim struct {
	state       supervise.ClaimState
	suspendedBy supervise.SuspendSource
	session     string
	unlisted    bool
}

func lockedClaim(ctx context.Context, tx pgx.Tx, c supervise.Claim, state *statePublication) (storedClaim, error) {
	var stored storedClaim
	var storedState, by, session *string
	err := tx.QueryRow(ctx, `select state, suspended_by, session from claims where token = $1 for update`,
		string(c.Token)).Scan(&storedState, &by, &session)
	if errors.Is(err, pgx.ErrNoRows) {
		if state == nil {
			return stored, nil
		}
		if err := tx.QueryRow(ctx, `select case when exists (select 1 from issues where key = $1 and project = $2) then false
			else not exists (select 1 from claims where issue = $1 and project = $3) end`,
			c.Issue, state.project, c.Project).Scan(&stored.unlisted); err != nil {
			return storedClaim{}, fmt.Errorf("read whether %s lists %s first: %w", c.Token, c.Issue, err)
		}
		return stored, nil
	}
	if err != nil {
		return storedClaim{}, fmt.Errorf("read the row of %s: %w", c.Token, err)
	}
	if storedState != nil {
		stored.state = supervise.ClaimState(*storedState)
	}
	if by != nil {
		stored.suspendedBy = supervise.SuspendSource(*by)
	}
	if session != nil {
		stored.session = *session
	}
	return stored, nil
}

func upsertClaim(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	for _, fit := range []struct {
		what  string
		value uint64
	}{
		{"generation", c.Generation},
		{"tree epoch", c.TreeEpoch},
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
			return refusedRow(supervise.RuleBigintFit, "put claim %s: its %s %d does not fit a bigint", c.Token, fit.what, fit.value)
		}
	}
	if column, unfit := unfitInt4(claimInt4Columns(c)); unfit {
		return refusedRow(supervise.RuleInt4Fit, "put claim %s: %s %d does not fit an integer column", c.Token, column.name, column.value)
	}
	var locator []byte
	if c.Locator != nil {
		encoded, err := json.Marshal(c.Locator)
		if err != nil {
			return refusedRow(supervise.RuleJSONEncode, "put claim %s: encode its locator: %w", c.Token, err)
		}
		locator = encoded
	}
	outcomes := []byte("[]")
	if len(c.TurnOutcomes) > 0 {
		encoded, err := json.Marshal(c.TurnOutcomes)
		if err != nil {
			return refusedRow(supervise.RuleJSONEncode, "put claim %s: encode its turn outcomes: %w", c.Token, err)
		}
		outcomes = encoded
	}
	var abandoned []byte
	if c.Abandoned.Session != "" {
		encoded, err := json.Marshal(c.Abandoned)
		if err != nil {
			return refusedRow(supervise.RuleJSONEncode, "put claim %s: encode its abandoned session: %w", c.Token, err)
		}
		abandoned = encoded
	}
	var endedWork []byte
	if c.EndedWork.Cause != "" {
		encoded, err := json.Marshal(c.EndedWork)
		if err != nil {
			return refusedRow(supervise.RuleJSONEncode, "put claim %s: encode what its last let-go ended: %w", c.Token, err)
		}
		endedWork = encoded
	}
	sessionRun, err := json.Marshal(c.SessionRun)
	if err != nil {
		return refusedRow(supervise.RuleJSONEncode, "put claim %s: encode its session's run: %w", c.Token, err)
	}
	roleEntries, err := supervise.EncodeRoleEntries(c.RoleEntries)
	if err != nil {
		return refusedRow(supervise.RuleJSONEncode, "put claim %s: encode the entries of its other roles: %w", c.Token, err)
	}
	var enrollmentID, enrollmentIncarnation *string
	if c.Enrollment != nil {
		enrollmentID = &c.Enrollment.ID
		if c.Enrollment.Incarnation != "" {
			enrollmentIncarnation = &c.Enrollment.Incarnation
		}
	}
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
			return fmt.Errorf("put claim %s: encode its re-admissions: %w", c.Token, err)
		}
	}
	var wakePlace []byte
	if c.WakePlace != nil {
		wakePlace, err = json.Marshal(storedWakePlace{SavedPlace: *c.WakePlace, ClaimState: string(c.State), ClaimGeneration: int64(c.Generation)})
		if err != nil {
			return refusedRow(supervise.RuleJSONEncode, "put claim %s: encode its wake position: %w", c.Token, err)
		}
	}
	var answeredModel []byte
	if c.AnsweredModel != "" {
		answeredModel, err = json.Marshal(storedAnswer{Model: c.AnsweredModel, ClaimSession: c.Session,
			ClaimState: string(c.State), ClaimGeneration: int64(c.Generation)})
		if err != nil {
			return refusedRow(supervise.RuleJSONEncode, "put claim %s: encode its answered model: %w", c.Token, err)
		}
	}
	startObligation := []byte("{}")
	if c.Start.Obligation != (supervise.StartObligation{}) {
		if !c.Start.Obligation.Valid() {
			return fmt.Errorf("put claim %s: incomplete start obligation", c.Token)
		}
		if startObligation, err = json.Marshal(c.Start.Obligation); err != nil {
			return fmt.Errorf("put claim %s: encode its start obligation: %w", c.Token, err)
		}
	}
	repository, repositoryRound := roundRepositoryColumns(c)
	working, workingIncarnation := workingRepositoryColumns(c)
	var endedSignOff int64
	if c.SignOffMarkAt.IsZero() {
		endedSignOff = c.SignOffMarkRow
	}
	_, err = tx.Exec(ctx, `with launched as (insert into claim_launches (claim, generation, role_profile)
		select $1::text, $6::bigint, nullif($89::text, '') where $10::jsonb is not null and $6::bigint > 0 on conflict do nothing)
		insert into claims (token, project, tree, issue, role, generation, tree_epoch,
		session, session_file, locator, state, failure, launch_failures, deaths, prompt_failures, prompt_retires,
		boot_token_hash, capability_hash, uncertain_streak, last_start_row,
		serving_generation, given_entry, served_entry, agent_secrets_enrollment, agent_secrets_enrollment_incarnation,
		agent_secrets_registered_incarnation, suspended_by,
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
		start_phase, start_generation, start_plan_task, session_agent, role_entries, step_suspended, launch_failure_times, readmissions,
		retired_at_write_mark, stopped_at, starting_since,
		process_ended_at, process_ended_generation, process_turn_start, process_turn_closed_at, process_turn_end_before,
		start_owed_since, process_ended_incarnation, start_owed_generation, wake_place, answered_model, start_obligation)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, nullif($91::text, ''), $26,
		$27, $28, $29, $30, $31, $32, $33, $34, $35, $36, $37, $38, $39, $40, $41, $42, $43, $44, $45, $46, $47, $48, $49, $50, $51, $52, $53, $54,
		$55, $56, $57, $58, $59, $60, $61, $62, $63, $64, $65, $66, $67, $68, $69, $70, $71, $72, $73, $74, $75, $76::jsonb, $77, $78, $79,
		case when $11 = 'retired' then nextval('outbox_write_mark_seq') else 0 end,
		case when $11 in ('suspended', 'retired') then now() end,
		case when $11 = any($80::text[]) then now() end,
		$81, $82, $83, $84, $85, $86, $87, $88, $92::jsonb, $93::jsonb, $94::jsonb)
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
		issue = case when claims.issue = excluded.issue then claims.issue else excluded.issue end,
		role = excluded.role, generation = excluded.generation, tree_epoch = excluded.tree_epoch,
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
		last_start_row = excluded.last_start_row,
		-- The number outbox_write_mark_seq hands this write, taken on the transition into
		-- retired and left alone by every other write (this function's doc).
		retired_at_write_mark = case when excluded.state = 'retired' and claims.state <> 'retired'
			then nextval('outbox_write_mark_seq') else claims.retired_at_write_mark end,
		-- When the claim stopped, for a suspended or a retired claim (record.HolderClaim.StoppedAt):
		-- this write's own time on the move into either from a state that is neither, the moment
		-- already held on a move between the two, and nothing once it runs again (this function's
		-- doc).
		stopped_at = case when excluded.state not in ('suspended', 'retired') then null
			when claims.state in ('suspended', 'retired') then claims.stopped_at else now() end,
		-- When the claim's start began, for a claim in a state of a start that has not reached its
		-- agent's ready (record.HolderClaim.StartingSince): this write's own time on the move into
		-- one of them from a state that is none of them, the moment already held on a move between
		-- two of them, and nothing once it is ready, in a turn or stopped (this function's doc).
		starting_since = case when excluded.state <> all($80::text[]) then null
			when claims.state = any($80::text[]) then claims.starting_since else now() end,
		serving_generation = excluded.serving_generation,
		given_entry = excluded.given_entry,
		served_entry = excluded.served_entry,
		agent_secrets_enrollment = excluded.agent_secrets_enrollment,
		agent_secrets_enrollment_incarnation = excluded.agent_secrets_enrollment_incarnation,
		agent_secrets_registered_incarnation = excluded.agent_secrets_registered_incarnation,
		suspended_by = excluded.suspended_by,
		plugin_contract = excluded.plugin_contract,
		plugin_relaunch_for = excluded.plugin_relaunch_for,
		agent_resume_generation = excluded.agent_resume_generation,
		review_launch_head = excluded.review_launch_head,
		review_launch_generation = excluded.review_launch_generation,
		delivered_rows = (select coalesce(array_agg(distinct delivered order by delivered), '{}'::bigint[])
			from unnest(claims.delivered_rows || excluded.delivered_rows) as delivered),
		last_turn_start = excluded.last_turn_start, last_turn_end = excluded.last_turn_end,
		message_mark_at = case when excluded.state = 'retired' then null else claims.message_mark_at end,
		-- The row stays as the tombstone of an ended mark, which no retry of that row marks again
		-- (markClaimSignOffTx). The time ends on the move into retired, and where the machine ended
		-- the mark of the row the store still holds ($90): never a newer mark it has not read.
		sign_off_mark_at = case when excluded.state = 'retired' and claims.state <> 'retired'
			or claims.sign_off_mark_row = nullif($90::bigint, 0) then null else claims.sign_off_mark_at end,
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
		pending_cause = excluded.pending_cause,
		leak_check_cause = excluded.leak_check_cause,
		ended_work = excluded.ended_work,
		session_run = excluded.session_run,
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
		step_suspended = excluded.step_suspended,
		launch_failure_times = excluded.launch_failure_times,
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
		updated_at = now()`,
		string(c.Token), c.Project, c.Tree, c.Issue, string(c.Role), int64(c.Generation), int64(c.TreeEpoch),
		c.Session, c.SessionFile, locator, string(c.State), c.Failure,
		c.Budgets.LaunchFailures, c.Budgets.Deaths, c.Budgets.PromptFailures, c.Budgets.PromptRetires,
		c.BootTokenHash, c.CapabilityHash, c.UncertainStreak, c.LastStartRow, int64(c.ServingGeneration), c.GivenEntry, c.ServedEntry,
		enrollmentID, enrollmentIncarnation, string(c.SuspendedBy),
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
		string(c.Start.Phase), int64(c.Start.Generation), c.Start.PlanTask, string(c.SessionAgent), roleEntries, c.StepSuspended,
		launchFailureTimes, readmissions, unreadyStates(),
		instant(c.ProcessEnded.At), int64(c.ProcessEnded.Generation), instant(c.ProcessEnded.TurnStart),
		instant(c.ProcessEnded.TurnClosedAt), instant(c.ProcessEnded.TurnEndBefore), instant(c.StartOwedSince),
		c.ProcessEnded.Incarnation, int64(c.StartOwedGeneration), c.LaunchProfile, endedSignOff, c.PodSessionRegistered, wakePlace,
		answeredModel, startObligation,
	)
	if err != nil {
		return fmt.Errorf("put claim %s: %w", c.Token, err)
	}
	return nil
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

// ClaimsPageLimit is the most claims one operator page holds (ClaimsPage).
const ClaimsPageLimit = 1000

// ShownClaims reads live claims and retired claims of open or lingering trees.
func (s *Store) ShownClaims(ctx context.Context, project, dispatchProject string, now time.Time) ([]supervise.Claim, error) {
	return ReadOnly(ctx, s.pool, "read shown claims of project "+project, func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return s.ShownClaimsTx(ctx, tx, project, dispatchProject, now)
	})
}

// ShownClaimsTx reads the shown claims through the caller's snapshot.
func (s *Store) ShownClaimsTx(ctx context.Context, tx pgx.Tx, project, dispatchProject string, now time.Time) ([]supervise.Claim, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	return storetext.LiveRead(ctx, tx, func() ([]supervise.Claim, error) {
		query := `with retired_tokens as materialized (` + storetext.ShownRetiredTokens + `)
			select * from ((` + claimSelect + ` where c.project = $1 and not c.retired)
			union all (` + claimColumns + ` from retired_tokens r
				cross join lateral (select * from claims where token = r.token offset 0) c
				left join pending_task_deliveries d on d.claim_token = c.token)) shown
			order by token collate "C"`
		return queryClaims(ctx, tx, query, project, dispatchProject, now)
	})
}

// ShownClaimsPage reads a keyset page of the same claims in byte order.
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
				select * from claims where project = $1 and not retired
			), retired_tokens as materialized (` + storetext.ShownRetiredTokens + `)
			select * from ((` + claimColumns + ` from live_claims c
				left join pending_task_deliveries d on d.claim_token = c.token
				where c.token > $4 collate "C" order by c.token collate "C" limit $5)
				union all (` + claimColumns + ` from retired_tokens r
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

// LiveClaims reads every claim of project that is not retired, with its pending delivery, in token
// order, through claims_live: what the minute sweeps and the pod update request act on. It is
// LiveClaimsTx through a read-only transaction of its own, with the planner cost scoped to that
// read (storetext.LiveRead), since under PostgreSQL's default the planner
// reads the whole table instead once most of the project's claims are retired.
func (s *Store) LiveClaims(ctx context.Context, project string) ([]supervise.Claim, error) {
	return ReadOnly(ctx, s.pool, "read the live claims of project "+project, func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return s.LiveClaimsTx(ctx, tx, project)
	})
}

// LiveClaimsTx is LiveClaims through tx's snapshot, planned as LiveClaims plans, in a savepoint
// of tx that it rolls back and releases. tx keeps its own random_page_cost and savepoint nesting.
func (s *Store) LiveClaimsTx(ctx context.Context, tx pgx.Tx, project string) ([]supervise.Claim, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	return storetext.LiveRead(ctx, tx, func() ([]supervise.Claim, error) {
		return readClaims(ctx, tx, " where c.project = $1 and not c.retired", project)
	})
}

// TreeLiveClaims reads every claim of tree in project that is not retired, in token order, through
// claims_live: the claims an operator's close of the tree stops.
func (s *Store) TreeLiveClaims(ctx context.Context, project, tree string) ([]supervise.Claim, error) {
	return s.readClaimsOnly(ctx, "read the live claims of tree "+tree,
		" where c.project = $1 and c.tree = $2 and not c.retired", project, tree)
}

// IssueClaims reads every claim of issue in project, in any state, in token order, through
// claims_issue: IssueClaimsTx through a read-only transaction of its own. A claim of the issue
// keeps the tree it was made in, so a child carried into a tree of its own still has its claims of
// the tree it left here.
func (s *Store) IssueClaims(ctx context.Context, project, issue string) ([]supervise.Claim, error) {
	return ReadOnly(ctx, s.pool, "read the claims of issue "+issue, func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return s.IssueClaimsTx(ctx, tx, project, issue)
	})
}

// IssueClaimsTx is IssueClaims through tx's snapshot.
func (s *Store) IssueClaimsTx(ctx context.Context, tx pgx.Tx, project, issue string) ([]supervise.Claim, error) {
	return readClaims(ctx, tx, " where c.issue = $1 and c.project = $2", issue, project)
}

// IssuesClaims reads every claim of the named issues in project, in any state, in token order,
// through claims_issue: IssuesClaimsTx through a read-only transaction of its own. No issue named
// reads no claim and opens no transaction.
func (s *Store) IssuesClaims(ctx context.Context, project string, issues []string) ([]supervise.Claim, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	return ReadOnly(ctx, s.pool, "read the claims of issues "+strings.Join(issues, ","), func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return s.IssuesClaimsTx(ctx, tx, project, issues)
	})
}

// IssuesClaimsTx is IssuesClaims through tx's snapshot. No issue named reads no claim and sends no
// statement.
func (s *Store) IssuesClaimsTx(ctx context.Context, tx pgx.Tx, project string, issues []string) ([]supervise.Claim, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	return readClaims(ctx, tx, " where c.issue = any($1) and c.project = $2", issues, project)
}

// RecordClaimsTx reads the project's live claims and shown retired claims of the named issues.
func (s *Store) RecordClaimsTx(ctx context.Context, tx pgx.Tx, project, dispatchProject string, now time.Time, issues []string) ([]supervise.Claim, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	if issues == nil {
		issues = []string{}
	}
	return storetext.LiveRead(ctx, tx, func() ([]supervise.Claim, error) {
		return queryClaims(ctx, tx, `with roots as materialized (select distinct key from (`+
			storetext.ShownRoots+`) shown_roots) select * from ((`+claimSelect+` where c.project = $1 and not c.retired)
			union all (`+claimSelect+` where c.issue = any($4) and c.project = $1 and c.retired
				and (exists (select 1 from issues i where i.key = c.issue and i.project = $2 and i.tree in (select key from roots))
					or exists (select 1 from tree_lifecycles l where l.project = $1 and l.tree = c.tree
						and l.authority = 'operator' and l.cleanup_confirmed_at is null)))) shown
			order by token collate "C"`, project, dispatchProject, now, issues)
	})
}

// ClaimOfProject is the claim of token with its pending delivery, read as ReadClaim reads it, and
// false with no error where no claim of project holds token: the operator's request for one
// token, which answers no claim of another project, as the list of every claim of the project
// does. It is ClaimOfProjectTx through a read-only transaction of its own.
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

// ClaimOfProjectTx is ClaimOfProject through tx's snapshot: the record route's read of the
// controller's claim, which places a caller in the controller's pod.
func (s *Store) ClaimOfProjectTx(ctx context.Context, tx pgx.Tx, project string, token claim.Token) (supervise.Claim, bool, error) {
	return firstClaim(readClaims(ctx, tx, " where c.token = $1 and c.project = $2", string(token), project))
}

func firstClaim(claims []supervise.Claim, err error) (supervise.Claim, bool, error) {
	if err != nil || len(claims) == 0 {
		return supervise.Claim{}, false, err
	}
	return claims[0], true, nil
}

// GrantClaim is the first claim, in token order, of issue in project that stands in tree and holds
// session, and false with no error where none does: the claim a grant's session proves itself
// against (internal/api's claimForGrant). It reads the whole row, so a refused locator on the
// claim it matches still fails the read. session is compared as the store keeps it
// (supervise.Claim.HoldsSession), which the store's codec gives it; a tree or an issue the store's
// text rule would change (a NUL, or bytes UTF-8 cannot read) is no key a stored claim can hold,
// and answers no claim with no statement sent, since the codec would send it as another key.
func (s *Store) GrantClaim(ctx context.Context, project, issue, tree, session string) (supervise.Claim, bool, error) {
	if storetext.Changes(issue) || storetext.Changes(tree) || session == "" {
		return supervise.Claim{}, false, nil
	}
	claims, err := ReadOnly(ctx, s.pool, "read the claim of a session on "+issue, func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return queryClaims(ctx, tx, `with issue_claims as materialized (
			select * from claims where issue = $1 and project = $2
		) `+claimColumns+` from issue_claims c left join pending_task_deliveries d on d.claim_token = c.token
			where c.tree = $3 and c.session = $4 and c.session <> '' order by c.token`, issue, project, tree, session)
	})
	return firstClaim(claims, err)
}

func (s *Store) readClaimsOnly(ctx context.Context, what, filter string, args ...any) ([]supervise.Claim, error) {
	return ReadOnly(ctx, s.pool, what, func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return readClaims(ctx, tx, filter, args...)
	})
}

// ClaimTx is the claim of token through tx, as the boot reads every claim: with its pending
// delivery, the entry it last served and its update round, which is what a rule of the claim's
// own reads where a narrower read of it carries less, such as the entry it serves
// (supervise.Claim.ServingEntry) after the released-claim read (ReleasedClaimsOf). A token no
// claim holds is refused.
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

// ClaimIssue is the issue the claim of token is on, from the daemon's own claims and nothing a pane
// can write: what a tmux pane adopted after a restart is told its own repository by (the daemon's
// claimRepository, the tmux runtime's Options.ClaimRepository), the one its bundle's write token
// reaches, since a token spells its issue lowercased. A token no claim holds is refused.
func (s *Store) ClaimIssue(ctx context.Context, token claim.Token) (string, error) {
	return s.claimColumn(ctx, token, "issue")
}

// ClaimRole reads the claim's stored role, not the agent encoded in its token.
// The tmux refresher uses it for panes whose launches this daemon did not see.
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

// LaunchProfile reads token's latest launch at or below generation, and "" where that row names
// none or no row exists. Every producer writes the profile only when it first inserts the row:
// the actual-start fact, this store's locator write, or the independent final-totals keeper.
// This fallback is for the controller keeper's latest actual launch, never for attributing a
// new generation's first insert.
// It is the record the controller keeper compares with the current role catalog under a runtime
// that keeps no record of its own (tmux), reading "" as legacy (internal/daemon's
// controllerKeeper).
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

// ConfirmLaunch records on the claim_launches row of token at generation that the daemon accepted
// that launch's ready: confirmed_at, this write's own time, set by an update keyed on the claim and
// the generation and only while it is null. A ready of an earlier generation, accepted late,
// writes that generation's own row alone, never a newer one, and a second ready of the same
// launch leaves the first moment. It answers whether this write set the time: false where the
// row was confirmed already or no row of that launch is held. It is the controller's confirmation
// under a runtime that keeps no address record of its own (tmux); the Sandbox runtime confirms
// its address record instead (runtime.LaunchConfirmer).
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

const claimMayRun = `(state not in ('suspended', 'failed', 'retired') or locator is not null)`

// StoredClaimMayRun is whether the stored claim of token may still hold a process and was last
// started no later than row. A stop row that finds no machine for such a claim is a wait: the
// supervisor persists a claim before it publishes its machine, and the stop is for that machine.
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

// StoredClaimMayRunIn is whether the stored claim of token stands in tree and may still hold a
// process. Its caller can wait for the supervising machine rather than treating no machine as no
// process. Unlike StoredClaimMayRun, it has no start-row term: no start of another tree runs
// against a claim still standing in this tree.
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

// ClaimUnretired is whether the store holds token's claim in any state but retired: the claims the
// daemon's orphan sweep knows (knownClaims), read at the moment the runtime decides rather than when
// the sweep read its claims. A token no claim holds is not unretired.
func (s *Store) ClaimUnretired(ctx context.Context, token claim.Token) (bool, error) {
	var unretired bool
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select exists (select 1 from claims where token = $1 and state <> $2)`,
			string(token), string(supervise.StateRetired)).Scan(&unretired)
	})
	if err != nil {
		return false, fmt.Errorf("read whether claim %s is retired: %w", token, err)
	}
	return unretired, nil
}

func runsNothingStates() []string { return claimStateNames(supervise.RunsNothingStates()) }

func goneStates() []string { return claimStateNames(supervise.GoneStates()) }

func unreadyStates() []string { return claimStateNames(supervise.UnreadyStates()) }

func claimStateNames(states []supervise.ClaimState) []string {
	names := make([]string, len(states))
	for i, state := range states {
		names[i] = string(state)
	}
	return names
}

// IssueRunsElsewhere names, as token:state, a stored claim of issue whose tree is not tree and that
// does not run nothing: a claim in a state with a process of its own, running or coming up
// (supervise.RunsNothingStates), or one that still records a locator. It answers "" when none
// does. A child carried into a tree of its own keeps its Sandbox, labelled with the tree it left,
// until a launch of its new tree relabels it: while a claim of the old tree runs there, the relabel
// would end it.
func (s *Store) IssueRunsElsewhere(ctx context.Context, project, issue, tree string) (string, error) {
	var running string
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select token || ':' || state from claims where project = $1 and issue = $2 and tree <> $3
			and not (state = any($4) and locator is null) order by token limit 1`, project, issue, tree, runsNothingStates()).Scan(&running)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the claims of issue %s outside tree %s: %w", issue, tree, err)
	}
	return running, nil
}

// HasLegacySandboxClaims checks the live claims whose locators boot will decode.
// Before the claims_reads migration, the state column supplies the same predicate.
func (s *Store) HasLegacySandboxClaims(ctx context.Context, project string) (bool, error) {
	var legacy bool
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelock.ProjectRead(ctx); err != nil {
			return err
		}
		var hasRetired bool
		if err := tx.QueryRow(ctx, `select exists (
			select 1 from pg_attribute where attrelid = to_regclass($1)
			and attname = 'retired' and not attisdropped
		)`, "claims").Scan(&hasRetired); err != nil {
			return err
		}
		predicate := "state <> 'retired'"
		if hasRetired {
			predicate = "not retired"
		}
		return tx.QueryRow(ctx, `select exists (
			select 1 from claims where project = $1 and `+predicate+` and locator->>'runtime' = 'sandbox'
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

// ClaimByBootTokenHash finds the claim whose current launch minted the boot token with this hash
// — how a shim's hello and an agent's registration find the claim they belong to.
func (s *Store) ClaimByBootTokenHash(ctx context.Context, hash []byte) (supervise.Claim, bool, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return supervise.Claim{}, false, err
	}
	return s.claimWhere(ctx, "c.boot_token_hash = $1", hash)
}

// ReadClaim reads token's claim and pending delivery; a missing token returns found=false.
// A machine uses it after the store refuses a claim write.
func (s *Store) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	c, found, err := s.claimWhere(ctx, "c.token = $1", string(token))
	if err != nil {
		return supervise.Claim{}, false, fmt.Errorf("read claim %s: %w", token, err)
	}
	return c, found, nil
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

// PutDelivery writes the claim's pending delivery, replacing the one it had: a claim has at most
// one. A token no claim carries is refused. It is one transaction, because the write carries what
// the task names of the decisions a person made while nobody in its root's tree could hear them:
// queued or taken back, the delivery holds those rows; confirmed, it tells them (kept_decisions.go).
// The news of the approved design the task carries is held the other way round: confirmed, the
// row is itself the credit of what the prompt its turn answers carried; final, the write folds that
// credit into the told rows (design_news_told.go).
func (s *Store) PutDelivery(ctx context.Context, token claim.Token, d supervise.Delivery) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error { return putDelivery(ctx, tx, token, d) })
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
		phase_assignment_id, phase_assignment_entry, phase_assignment_revision, shim_record)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18,
		coalesce($19::jsonb, '{}'::jsonb), $20, $21, $22::jsonb, $23::jsonb, $24::jsonb, $25, $26, $27, $28::jsonb, $29, nullif($30::text, ''),
		$31, $32, $33, $34, $35, $36, $37, $38, $39, $40, $41::jsonb)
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
		shim_record = excluded.shim_record`,
		string(token), d.ID, d.Task, string(d.Phase), int64(d.Generation), d.Entry,
		d.CheckLook.Look, instant(d.CheckLook.OpenedAt), d.QueuedAt, instant(d.DeliveredAt), d.MarkedBy,
		instant(d.ConfirmedAt), d.Interrupted, d.Prompted, d.OutOfMemory,
		d.SendFailures, instant(d.LastSendFailureAt), d.LastSendError, kept,
		d.ProviderErrorRetries, d.ProviderErrorNote, resume, news, carried, d.Ran, d.NewsOnly, d.RoundNamed,
		startAt, int64(d.RetroRun), d.LookID, string(d.Agent), newsMark, carriedMark, d.PlanTask, d.Branch, string(d.Role), d.WaitID,
		assignmentID, d.PhaseAssignmentEntry, assignmentRevision, shimRecord,
	)
	if err != nil {
		return fmt.Errorf("put delivery %s on %s: %w", d.ID, token, err)
	}
	if unconfirmed {
		return holdKeptDecisions(ctx, tx, token, d.ID, kept)
	}
	return tellKeptDecisions(ctx, tx, token, d.ID)
}

// PutClaimAndDelivery writes a claim and its pending delivery in one transaction: a confirmation
// records both, and a daemon that died between them would leave a claim recorded as working whose
// delivery nothing retires or re-sends — a task the shim has already answered, so its worker is
// never prompted again and the phase waits. It is also where a confirmation tells the decisions
// its delivery holds, in that same transaction and for the same reason.
func (s *Store) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return s.PutClaimAndDeliveryTx(ctx, tx, c, d)
	})
}

// PutClaimAndDeliveryTx is PutClaimAndDelivery inside a caller's transaction, for the stop a
// project's pause makes of a claim that holds a pending delivery (PutClaimTx). The publication of
// the issue's role sessions and the state event the claim's write queues are woken once the
// caller's transaction commits, as every claim write's are (putClaim).
func (s *Store) PutClaimAndDeliveryTx(ctx context.Context, tx pgx.Tx, c supervise.Claim, d supervise.Delivery) error {
	if err := s.putClaim(ctx, tx, c); err != nil {
		return err
	}
	return putDelivery(ctx, tx, c.Token, d)
}

// RetireDelivery removes the claim's pending delivery, fenced on its id: retiring a delivery the
// claim does not hold is refused, and the one it does hold stays. The claim it is given is written
// in the same transaction, because the run a claim serves is set by the retiring of the task that
// ran: a delete that committed without it would leave a daemon crashed in between with a claim
// that has forgotten the run its worker is still working. What the delivery held is left KEPT in
// that same transaction: a retired task tells nothing, so each row waits for the next start or
// catch-up of its own issue's tree to name it. A confirmed delivery whose turn's result never said
// the turn ran ends its credit with its row (pending_task_deliveries.carried_news,
// design_news_told.go), and writes nothing else: a newer task took its place while that turn was
// still running, or the turn ended with no result this daemon was waiting on, and a provider error
// that ends it would be dropped as the result of a task the claim no longer holds. The news is owed
// again, and a later task carries it: told twice, never not at all. A final credit was folded into
// the told rows by the write that made it final, and stays there.
//
// A delete that removes no row is refused two ways, because pending_task_deliveries is keyed on
// the claim: the row holds no delivery at all, or it holds one under another id. The first is
// an earlier retirement whose answer the caller lost. It carries supervise.ErrNoSuchDelivery so
// the caller can retire in memory and write any later claim changes separately. The second is a
// different claim altogether — a write of another delivery committed after its answer was cut
// off, so the row holds that delivery while the caller is retiring the one memory holds — and it
// carries supervise.ErrOtherDelivery, naming both ids, which is not ErrNoSuchDelivery and must
// never be read as one: that would drop the delivery memory holds and leave the stored one behind,
// pending and unretired. Which it is can only be read from the row, so it is read in the same
// transaction as the delete that found nothing (fencedRefusal).
func (s *Store) RetireDelivery(ctx context.Context, c supervise.Claim, deliveryID string) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockCompletionTarget(ctx, tx, &c); err != nil {
			return err
		}
		if err := s.putClaim(ctx, tx, c); err != nil {
			return err
		}
		var assignmentID, phaseName, planTask string
		var assignmentRevision, issueGeneration, assignmentEntry int64
		err := tx.QueryRow(ctx,
			`delete from pending_task_deliveries where claim_token=$1 and delivery_id=$2
			 returning phase_assignment_id, phase_assignment_revision, generation, phase, plan_task, phase_assignment_entry`,
			string(c.Token), deliveryID,
		).Scan(&assignmentID, &assignmentRevision, &issueGeneration, &phaseName, &planTask, &assignmentEntry)
		if errors.Is(err, pgx.ErrNoRows) {
			return fencedRefusal(ctx, tx, c.Token, fmt.Sprintf("retire delivery %s on %s", deliveryID, c.Token))
		}
		if err != nil {
			return fmt.Errorf("retire delivery %s on %s: %w", deliveryID, c.Token, err)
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
}

// MarkDeliveryRan records that the result of the prompt whose turn the claim's delivery's
// confirmation took said that turn ran with no provider error (supervise.Delivery.Ran,
// carried_ran), and writes nothing else of the row: it is the machine's write of a prompt's clean
// result, for every task, news or none. It is fenced on the delivery's id, as RetireDelivery is,
// and refused the same two ways (fencedRefusal), because a write of the whole delivery
// (PutDelivery) is an upsert on the claim: such a write of the mark, made after the store retired
// the delivery, would put the retired task back on the row, and one made after a write of another
// delivery committed would write the delivery memory holds over the one the row holds.
//
// On a confirmed delivery that holds a copy (carried_news), the same transaction makes that credit
// final and folds it into the told rows (settleDesignNews), with the confirmation and the copy's
// mark as the row holds them; on a delivery with no copy or no confirmation it folds nothing. Made
// twice, it sets a mark already set and folds a copy whose second fold changes nothing.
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
		token, role, state, by                               string
		cause, pendingCause                                  string
		failedAt                                             *time.Time
		generation, treeEpoch                                int64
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
		endedWork                                            []byte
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
		branch, deliveryAgent                                string
		startPhase                                           string
		startGeneration                                      int64
		startPlanTask                                        string
		startObligation                                      []byte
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
	)
	err := row.Scan(&token, &c.Project, &c.Tree, &c.Issue, &role, &generation, &treeEpoch, &c.Session,
		&c.SessionFile, &locator, &working, &workingIncarnation,
		&state, &c.Failure, &c.PodEnd, &cause, &failedAt, &pendingCause, &c.LeakCheckCause,
		&c.Budgets.LaunchFailures, &c.Budgets.Deaths, &c.Budgets.PromptFailures,
		&c.Budgets.PromptRetires, &c.BootTokenHash, &c.CapabilityHash, &c.UncertainStreak,
		&c.LastStartRow, &servingGeneration, &c.GivenEntry, &c.ServedEntry, &roleEntries,
		&c.Handshake.Entry, &handshakeGeneration, &handshakeQueued, &handshakeConfirmed,
		&servingCheckLook, &servingCheckOpened, &servingRetroRun,
		&enrollmentID, &enrollmentIC, &c.PodSessionRegistered, &by,
		&c.PluginContract, &c.PluginRelaunchFor, &agentResumeGeneration, &c.ReviewLaunchHead, &reviewLaunchGeneration, &c.DeliveredRows,
		&turnStart, &turnEnd, &messageMark, &c.SignOffMarkRow, &signOffMark, &c.SignOffMarkEntry,
		&c.LastDeathCause, &deathAt, &deathDigest, &c.LastStartFailure, &startFailureAt, &failureDigest, &lastReady,
		&outcomes, &abandoned, &endedWork, &sessionRun,
		&c.UpdateRound, &c.UpdateReasons, &repository, &repositoryRound, &updateOpened, &updateTasked, &updateSignalled,
		&c.UpdateHead, &updateTold,
		&c.UpdateLeftRound, &c.ProviderErrorRun, &c.DeathCharged,
		&stepAt, &turnStarted, &c.Step.Tool, &c.Step.CallID, &c.Step.ArgsBytes,
		&c.Step.ArgsHash, &stepStarted, &stepEnded,
		&reportedAt, &c.ActivityBackground, &backgroundSince, &kinds, &reminderAt,
		&startPhase, &startGeneration, &startPlanTask, &sessionAgent, &c.StepSuspended, &c.LaunchFailureTimes, &readmissions,
		&c.CompletedPhase.Session, &completedGeneration, &completedPhase, &c.CompletedPhase.PlanTask, &c.CompletedPhase.Entry,
		&workRevision, &c.WorkRevisionOp, &completionRevision,
		&processEnded, &endedGeneration, &endedTurn, &endedTurnClosed, &turnBefore, &startOwed,
		&c.ProcessEnded.Incarnation, &startOwedGeneration,
		&c.PodReplacement.Operation, &c.PodReplacement.Incarnation, &c.PodReplacement.PodUID, &c.LaunchProfile,
		&deliveryID, &task, &deliveryPhase, &deliveryGeneration, &deliveryEntry, &deliveryCheckLook, &deliveryCheckOpened, &deliveryRetroRun,
		&queuedAt, &delivered, &markedBy, &confirmed, &interrupted, &prompted, &outOfMemory,
		&sendFailures, &lastSendFailure, &lastSendError, &kept, &retries, &note, &resume, &news, &carried, &ran,
		&newsOnly, &roundNamed, &startAt, &lookID, &deliveryAgent, &planTask, &branch, &deliveryRole, &waitID,
		&assignmentID, &assignmentEntry, &assignmentRevision, &wakePlace, &answeredModel, &startObligation, &shimRecord)
	if errors.Is(err, pgx.ErrNoRows) {
		return supervise.Claim{}, err
	}
	if err != nil {
		return supervise.Claim{}, fmt.Errorf("read claim: %w", err)
	}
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
	c.Token, c.Role, c.State, c.SuspendedBy = claim.Token(token), claim.Role(role), supervise.ClaimState(state), supervise.SuspendSource(by)
	c.FailureCause, c.PendingCause = supervise.FailureCause(cause), supervise.FailureCause(pendingCause)
	c.FailedAt = orZero(failedAt)
	c.Generation, c.TreeEpoch, c.ServingGeneration = uint64(generation), uint64(treeEpoch), uint64(servingGeneration)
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
	if err := json.Unmarshal(sessionRun, &c.SessionRun); err != nil {
		return supervise.Claim{}, fmt.Errorf("read claim %s: decode its session's run: %w", token, err)
	}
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
		c.Pending = &supervise.Delivery{
			ID:                      *deliveryID,
			Task:                    *task,
			Phase:                   phase.Phase(*deliveryPhase),
			Generation:              uint64(orZeroInt(deliveryGeneration)),
			Entry:                   orZeroInt(deliveryEntry),
			Role:                    claim.Role(deliveryRole),
			PhaseAssignment:         assignmentID != "" && assignmentID == *deliveryID,
			PhaseAssignmentEntry:    assignmentEntry,
			PhaseAssignmentRevision: supervise.WorkRevision(assignmentRevision),
			ShimRecord:              shim,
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
