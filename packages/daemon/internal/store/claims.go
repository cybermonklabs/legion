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
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record/runfence"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

var _ supervise.Store = (*Store)(nil)

// claimSelect reads a claim with the delivery pending on it, if any: the two tables are written
// separately (a delivery changes far more often than the claim it rides on) and read together.
// It does not read workspace_lost: nothing carries a disk forward for a launch to find lost
// (INFRA-80). The column stays unread rather than dropped — migrations here are forward-only, and
// the previous release's daemon still reads its own claims table, so dropping it would make
// rolling the image back need a database restore.
// The two marks of how a claim answered its update round are an exception, dropped by
// migration 20261113110610 once no rule read them: an operator who rolls the image back runs the
// statements in docs/rollbacks/20261113082214_outbox_kinds_with_the_update_ask.md under "Rolling back the release whose update round ends at its
// bound" first, which add them again and let a roll forward run the migration again, and needs no
// restore.
//
// The five activity columns are read here beside the eight step columns and under the same rule
// (putClaim's own comment): PutClaimActivity and PutClaimStep own them, and a machine's write
// leaves them alone, but for a launch's, which clears the five activity columns. Reading them is
// what lets the daemon's minute sweep see what a quiet worker's own session says it is waiting
// on (supervise.Claim's ActivityAt and the four beside it, internal/daemon's
// tellSilentPhaseWorkers).
//
// Whether the delivery is a task of news alone (supervise.Delivery.NewsOnly) is the delivery's own
// column (news_only), written and read beside the news it carries, so no writer of that news can
// drop the mark. What the prompt a confirmation answers carried of that news
// (supervise.Delivery.Carried) is read beside both (carried_news, design_news_told.go), and so is
// whether that turn's result said it ran (supervise.Delivery.Ran, carried_ran). The machine writes
// that mark at every clean result of a task, news or none, by the mark's own fenced write
// (MarkDeliveryRan), so a machine built from this read (a daemon start, the read after a refused
// claim write) tells a confirmation its prompt's result backs from one that rests on its turn
// alone. The column keeps the name of the news it was first written for, and only a delivery with
// a copy holds a credit for the mark to make final (settleDesignNews).
//
// Where the role of a task of a next change on the issue's own branch starts its working copy
// (supervise.Delivery.StartAt) is the delivery's start_at, null for every other task: a restart
// between the queue and the send still names the start. A row an earlier release wrote, which
// also holds what its start answered and whether a refusal was told, reads back with the start
// alone.
//
// The claim's launch profile (supervise.Claim.LaunchProfile) is the role_profile of the claim's
// latest claim_launches row, the one of the highest generation that holds a row, and "" where that
// row holds none (a launch of a release before the profile) or the claim has no row at all: the
// row is the one record of a launch's profile, written only on its first insert: the process-start
// fact (record.Store.KeepLaunch), the locator write here, or a final frame that arrives first
// (record.Store.KeepFinal). A try that starts no process has no row, so a claim read back during a
// failed or held try still names its last actual launch. Unknown older rows stay unknown.
const claimColumns = `select c.token, c.project, c.tree, c.issue, c.role, c.generation, c.tree_epoch, c.session,
	c.session_file, c.locator, c.working_repository, c.working_repository_incarnation,
	c.state, c.failure, c.pod_end, c.failure_cause, c.failed_at, c.pending_cause, c.leak_check_cause,
	c.launch_failures, c.deaths, c.prompt_failures, c.prompt_retires,
	c.boot_token_hash, c.capability_hash, c.uncertain_streak, c.last_start_row, c.serving_generation,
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
	c.turn_outcomes, c.abandoned_session, c.ended_work, c.end_kept_task, c.session_run,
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
	c.process_turn_end_before, c.start_owed_since, c.process_ended_incarnation, c.start_owed_generation, c.relaunch_owed_at,
	c.stopped_start_row, c.launch_origin, c.launch_start_row,
	nullif(c.start_fence, '{}'::jsonb),
	c.pod_replacement_operation, c.pod_replacement_incarnation, c.pod_replacement_pod_uid,
	coalesce((select l.role_profile from claim_launches l where l.claim = c.token order by l.generation desc limit 1), ''),
	d.delivery_id, d.task, d.phase, d.generation, d.entry, d.check_look, d.check_opened_at, d.retro_run,
	d.queued_at, d.delivered_at, d.marked_by, d.confirmed_at, d.interrupted, d.prompted, d.out_of_memory,
	d.send_failures, d.last_send_failure_at, d.last_send_error,
	d.kept_decisions, d.provider_error_retries, d.provider_error_note, d.resume, d.design_news,
	d.carried_news, coalesce(d.carried_ran, false), coalesce(d.news_only, false), d.round_named, d.start_at, coalesce(d.look_id, ''), coalesce(d.agent, ''),
	coalesce(d.plan_task, ''), coalesce(d.branch, ''), coalesce(d.role, ''), coalesce(d.wait_id, ''),
	coalesce(d.phase_assignment_id, ''), coalesce(d.phase_assignment_entry, 0), coalesce(d.phase_assignment_revision, 0), c.wake_place,
	c.answered_model, c.start_obligation, d.shim_record, c.over`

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
// as the claim's session ends (the move into queued from another state), as the machine's own end
// of the session drops it (supervise's ended): the start that brings the claim back marks afresh.
// It ends the sign-off mark, nulling its time and keeping its row, where the claim ended the mark
// of the row the store holds (supervise's endSignOffMark), never a newer one. The move into over
// clears the message mark too (20261222043505_claims_over's triggers). Where the write lands it
// answers the over mark it left on the row (putClaim), and false with its error where it does not.
func (s *Store) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	var over bool
	var wrote error
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var written rowWritten
		written, wrote = s.putClaim(ctx, tx, c)
		over = written.over
		return wrote
	}); err != nil {
		if wrote == nil {
			return false, fmt.Errorf("put claim %s: %w", c.Token, err)
		}
		return false, err
	}
	return over, nil
}

// PutClaimActivity writes the five activity columns of token's claim row and nothing else: what
// that claim's session last reported of what it is doing (INFRA-945). The report is no part of
// the claim's machine state — it arrives between a machine's writes, and the machine's in-memory
// claim does not carry it — so one write of the whole row would erase every report sent since
// that machine read its claim; the claim's own writes carry no report and leave these columns
// alone but for a launch's, which clears them (putClaim).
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
		// No row holds it (putClaim refuses one), so no launch of the claim is this.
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
	var issue, project string
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `with reported as (
			update claims set activity_at = $2, activity_background = $3,
				activity_background_since = case when not $3 then null
					when activity_background then coalesce(activity_background_since, activity_at, $2) else $2 end,
				activity_kinds = $4, activity_next_reminder_at = $5, updated_at = now()
			where token = $1 and generation = $6 and (activity_at is null or activity_at <= $2) returning token),
		ended as (
			update claims set activity_background_since = activity_at
			where token = $1 and generation = $6 and not $3 and activity_at > $2
				and activity_background and activity_background_since <= $2 returning token)
			select exists (select 1 from claims where token = $1 and generation = $6),
				coalesce((select issue from claims where token = $1), ''), coalesce((select project from claims where token = $1), '')`,
			// Only the three known kinds are kept (claim.BackgroundWork.KnownKinds): they reach the
			// architect's worker-background-stalled notice and the daemon's log.
			string(token), at, a.BackgroundWork.Running,
			strings.Join(a.BackgroundWork.KnownKinds(), ","), reminder, int64(generation),
		).Scan(&known, &issue, &project); err != nil {
			return err
		}
		// A report can make its pod quiet, so the issue's quiet replacement row comes due at once
		// and the daemon judges it again.
		if err := pullQuietReplacement(ctx, tx, project, issue); err != nil {
			return err
		}
		s.claimEventOnCommit(ctx, issue)
		return nil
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
		// No row holds it (putClaim refuses one), so no launch of the claim is this.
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
	// Kept comma-joined in the session's order, as scanClaim reads them: no kind is no slice.
	if kinds != "" {
		report.Kinds = strings.Split(kinds, ",")
	}
	return report, true, nil
}

// putClaim writes claim c inside tx, the transaction of a claim write and whatever goes with it,
// and queues in the same transaction what the write owes Dispatch. The publication of c's issue's
// role sessions is queued when the write changes the session the row names as the holder of c's
// role (roleHolder, EnqueueRoleHolders): the agent registers, a new session takes the role, or the
// claim leaves the states that hold it (supervise.HoldsRole) — it fails — or comes back to them;
// and when the write moves the claim into or out of over (claims.over, which the store's trigger
// computes from the claim's state and its issue's status, and which record.Postgres.RoleHolders
// reads), so the end of the session of a claim whose issue has left the workflow takes its session
// out of the set Dispatch holds. The state event is
// queued when the write moves the state the state route serves at c's issue's role, or lists c's
// issue first (storedClaim.unlisted, queueClaimState). The release of a left session's Dispatch
// claim is queued when the write moves the claim off a session the stored row names — a fresh
// session that clears it, or a new session written over it — as one claim_release row of c's
// issue that names that session (enqueueLeftSessionRelease): while c's issue runs, no move's row
// and no boot row releases the Dispatch claim that session holds (left_sessions.go says why). All
// three are read against the row the write replaces, read under its lock (lockedClaim). The three
// switches (queuesRoleHolders, queuesState, queuesLeftSessionRelease) depend on no stored row, so
// putClaim reads them inside tx before it takes that lock: a write for which all three are off
// writes the row without reading it first (upsertClaim) and queues nothing. A write that changes
// none queues nothing either. A write of a claim of another project's issue queues no publication
// and no release, since only that project's daemon runs a row keyed by its issue
// (queuesRoleHolders, queuesLeftSessionRelease).
// A write that queued a row wakes that row's lane once tx commits, as the hook of tx's commit
// (wakeRoleHolders, wakeLeftSessionRelease, and the state events' wake, PublishState): no caller
// wakes it. Every claim write goes through here — PutClaim, PutClaimAndDelivery,
// RetireDelivery, ReleaseHolds and AdmitClaim — so
// whichever decision makes a write, the store holds the change and what it queued together, or
// neither, and each row it queued is woken once for the commit that queued it.
//
// It answers what the write left (rowWritten, upsertClaim's returning clause): the over mark
// (claims.over), which each claim write of a machine answers in turn (supervise.Store), so a claim
// whose session ends after its issue left the workflow is over in memory as in the store, and its
// machine leaves the supervisor, with no read of its own; and the message mark the row holds after
// the write (claims.message_mark_at), which AdmitClaim answers its caller.
func (s *Store) putClaim(ctx context.Context, tx pgx.Tx, c supervise.Claim) (rowWritten, error) {
	written, err := s.putClaimRow(ctx, tx, c)
	if err != nil {
		return rowWritten{}, err
	}
	if err := pullQuietReplacement(ctx, tx, c.Project, c.Issue); err != nil {
		return rowWritten{}, fmt.Errorf("put claim %s: %w", c.Token, err)
	}
	s.claimEventOnCommit(ctx, c.Issue)
	return written, nil
}

// putClaimRow is putClaim's write of the claim's own row and what it queues, answering what the
// write left on the row (rowWritten).
func (s *Store) putClaimRow(ctx context.Context, tx pgx.Tx, c supervise.Claim) (rowWritten, error) {
	holders, state, left := s.queuesRoleHolders(c), s.queuesState(c), s.queuesLeftSessionRelease(c)
	if !holders && state == nil && !left {
		return upsertClaimAndWork(ctx, tx, c)
	}
	stored, err := lockedClaim(ctx, tx, c, state)
	if err != nil {
		return rowWritten{}, fmt.Errorf("put claim %s: %w", c.Token, err)
	}
	written, err := upsertClaimAndWork(ctx, tx, c)
	if err != nil {
		return rowWritten{}, err
	}
	if holders && (roleHolder(c.State, c.Session) != roleHolder(stored.state, stored.session) || written.over != stored.over) {
		queued, err := EnqueueRoleHolders(ctx, tx, c.Project, c.Issue, time.Now().UTC())
		if err != nil {
			return rowWritten{}, fmt.Errorf("put claim %s: %w", c.Token, err)
		}
		if queued {
			pg.OnCommit(ctx, func() { s.wakeRoleHolders(c.Issue) })
		}
	}
	if state != nil {
		queued, err := queueClaimState(ctx, tx, state, c, stored)
		if err != nil {
			return rowWritten{}, fmt.Errorf("put claim %s: %w", c.Token, err)
		}
		if queued {
			pg.OnCommit(ctx, state.woken)
		}
	}
	if left && stored.session != "" && c.Session != stored.session {
		if err := enqueueLeftSessionRelease(ctx, tx, c.Issue, stored.session, time.Now().UTC()); err != nil {
			return rowWritten{}, fmt.Errorf("put claim %s: %w", c.Token, err)
		}
		pg.OnCommit(ctx, func() { s.wakeLeftSessionRelease(c.Issue) })
	}
	return written, nil
}

// storedClaim is what the row of a claim holds before a write replaces it (lockedClaim): its state,
// its session and its over mark, empty and false for a claim the store does not hold yet.
// unlisted is whether the write is the first to list the claim's issue in the state route at all:
// the issue has no issues row of the daemon's Dispatch project, so the route serves it for its
// claims alone, at phase unrecorded (internal/projection's Project, over the issues
// internal/daemon's projectRecords keeps), and no claim of the claim's project names it yet. It is
// false for a claim the store holds a row of, since that row names the issue already, and it is
// read only with the state events on (PublishState).
type storedClaim struct {
	state    supervise.ClaimState
	session  string
	over     bool
	unlisted bool
}

// lockedClaim reads the row of c before c is written, under the row's lock, so that no other write
// of the claim lands between this read and the write that replaces it. A claim's first row is its
// admission (AdmitClaim), which is globally serialized, so two first writes of one claim never race
// past this read. With the state events on (state), a claim the store holds no row of is read for
// whether the write lists c's issue first (storedClaim.unlisted): whether the issue has a record of
// state's project, and, only for an issue that has none, whether any claim of c's project names it.
// That second read is rare, since almost every claim write is of a claim the store already holds.
func lockedClaim(ctx context.Context, tx pgx.Tx, c supervise.Claim, state *statePublication) (storedClaim, error) {
	var stored storedClaim
	var storedState, session *string
	err := tx.QueryRow(ctx, `select state, session, over from claims where token = $1 for update`,
		string(c.Token)).Scan(&storedState, &session, &stored.over)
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
	if session != nil {
		stored.session = *session
	}
	return stored, nil
}

// upsertClaim writes the row of claim c inside tx, putClaim's transaction.
//
// The write that moves a claim into a state of a launch under way that has not reached its agent's
// ready (launchingStates: launch_uncertain, launching, shim_connected, registered), the states the
// slots reading dates a claim's start in, from a state that is none of them, or that inserts the
// claim in one of them, stamps starting_since with this write's own time, Postgres's now(); a move
// between two of them keeps the moment the claim's start first began, so a launch tried again
// after a refusal or a death before ready reads as the one start it is; and every write of a claim
// in any other state clears it, queued among them: a queued claim has no launch under way (its
// session ended, or its start has not launched it yet). It is taken from SQL
// on the transition, as the write mark is, and supervise.Claim holds none: its one reader is the slots
// reading, which dates a starting claim by it alongside any pending task, start row or wake of that
// claim (record.Store.HolderClaims, record.HolderClaimFacts). A claim the upgrade found starting
// holds none until its next move into a start.
//
// The record of the end of the process the claim records (process_ended_at and
// process_ended_generation, with the turn that end's decision closed: process_turn_start,
// process_turn_closed_at and process_turn_end_before) and the moment the launch the claim is owed
// was raised (start_owed_since) are the machine's own, written as it holds them, unlike the two
// stamps above: their moments are the supervisor's verdict and its raise, which no state change
// the store sees dates (supervise.Claim.ProcessEnded, StartOwedSince). Their one reader beside the
// claim's own read is the slots reading, which reads the end only beside the launch it is of
// (record.Store.HolderClaims).
//
// It refuses in Go, before its statement, a row no column of the table can hold, each refusal of
// the type supervise's rule reads as refused (supervise.RowRefusedError): a uint64 past the bigint
// column that holds it (supervise.RuleBigintFit), an int past its integer column (claimInt4Columns,
// supervise.RuleInt4Fit), which pgx would refuse too but with an error the rule could not tell from
// an outage, and a value of a json column that does not encode (supervise.RuleJSONEncode). Each is
// a refusal of the row memory holds, which the same write meets again for as long as memory holds
// it, so the machine must not owe it.
//
// The write that records a claim's process records its launch too, in the same statement: the
// leading insert adds the row of claim_launches at the claim's generation where the write carries
// a locator. A launch is the generation a locator is first written under (supervise's launchNow),
// so a later write of the same launch finds the row and adds none. A write with no locator adds
// none either, and nor does one at generation 0, which no launch has: launchNow raises the
// generation before it starts a process. The rows are what a step's counts read of its agent's
// launches (record.Store.AgentLaunches). The row takes the role profile the launch ran
// (supervise.Claim.LaunchProfile, null for "") in the statement that adds it, and nothing writes
// it after: a later write of the launch, or of a later setting, adds no row and changes none.
// The process-start fact (record.Store.KeepLaunch), or the final-totals keeper if a frame arrives
// first, may have inserted that generation already. This insert preserves its immutable profile.
//
// It never writes claims.over, which the store's trigger computes from the state and the issue the
// row holds (20261222043505_claims_over's claims_over_follows_state), and it answers the mark the
// trigger left, read back by the statement itself (returning over). It answers the message mark
// the row holds after the write in the same returning clause: the write never sets the mark from
// c, ends it on the move into queued from another state (and on the move into over, through that
// trigger), and keeps the row's otherwise, so a caller that needs the row's mark (AdmitClaim) reads
// it with no statement of its own.
func upsertClaim(ctx context.Context, tx pgx.Tx, c supervise.Claim) (rowWritten, error) {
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
			return rowWritten{}, refusedRow(supervise.RuleBigintFit, "put claim %s: its %s %d does not fit a bigint", c.Token, fit.what, fit.value)
		}
	}
	if column, unfit := unfitInt4(claimInt4Columns(c)); unfit {
		return rowWritten{}, refusedRow(supervise.RuleInt4Fit, "put claim %s: %s %d does not fit an integer column", c.Token, column.name, column.value)
	}
	var locator []byte
	if c.Locator != nil {
		encoded, err := json.Marshal(c.Locator)
		if err != nil {
			return rowWritten{}, refusedRow(supervise.RuleJSONEncode, "put claim %s: encode its locator: %w", c.Token, err)
		}
		locator = encoded
	}
	// The window is written as the array it is, never jsonb null: a claim with no report yet reads
	// back as the empty array the column defaults to.
	outcomes := []byte("[]")
	if len(c.TurnOutcomes) > 0 {
		encoded, err := json.Marshal(c.TurnOutcomes)
		if err != nil {
			return rowWritten{}, refusedRow(supervise.RuleJSONEncode, "put claim %s: encode its turn outcomes: %w", c.Token, err)
		}
		outcomes = encoded
	}
	// Null is a claim that has abandoned no session; one that has records the session, why and
	// when, for the fresh agent's first task to name (supervise's abandonedTask).
	var abandoned []byte
	if c.Abandoned.Session != "" {
		encoded, err := json.Marshal(c.Abandoned)
		if err != nil {
			return rowWritten{}, refusedRow(supervise.RuleJSONEncode, "put claim %s: encode its abandoned session: %w", c.Token, err)
		}
		abandoned = encoded
	}
	// Null is a claim no let-go of whose process ended anything worth telling, but in the cases
	// supervise's EndedWork lists; one that did records what it ended, for the next process to be
	// told (supervise's EndedWork, recordEnd).
	var endedWork []byte
	if c.EndedWork.Cause != "" {
		encoded, err := json.Marshal(c.EndedWork)
		if err != nil {
			return rowWritten{}, refusedRow(supervise.RuleJSONEncode, "put claim %s: encode what its last let-go ended: %w", c.Token, err)
		}
		endedWork = encoded
	}
	// The run of the claim's session since it last finished a turn, as JSON: never null, the
	// empty run `{}` for a session that has ended no launch and finished no turn (supervise's
	// SessionRun, dispatch://INFRA-2045 R1).
	sessionRun, err := json.Marshal(c.SessionRun)
	if err != nil {
		return rowWritten{}, refusedRow(supervise.RuleJSONEncode, "put claim %s: encode its session's run: %w", c.Token, err)
	}
	// The entries of each role other than the claim's own whose step it was given a task of
	// (supervise.Claim.RoleEntries), as JSON: never null, `{}` for a claim that works one role.
	roleEntries, err := supervise.EncodeRoleEntries(c.RoleEntries)
	if err != nil {
		return rowWritten{}, refusedRow(supervise.RuleJSONEncode, "put claim %s: encode the entries of its other roles: %w", c.Token, err)
	}
	var enrollmentID, enrollmentIncarnation *string
	if c.Enrollment != nil {
		enrollmentID = &c.Enrollment.ID
		if c.Enrollment.Incarnation != "" {
			enrollmentIncarnation = &c.Enrollment.Incarnation
		}
	}
	// The column holds an array, never NULL, and a claim no row has given a task holds no slice at
	// all, which encodes as NULL: it is written as the empty array those two mean.
	delivered := c.DeliveredRows
	if delivered == nil {
		delivered = []int64{}
	}
	// The moments of the claim's failed launches within the hour (Claim.LaunchFailureTimes): the
	// column holds an array, never NULL, and a claim with none holds no slice, which encodes as NULL,
	// so it is written as the empty array, which scanClaim reads back as no slice.
	launchFailureTimes := c.LaunchFailureTimes
	if launchFailureTimes == nil {
		launchFailureTimes = []time.Time{}
	}
	// The newest re-admission of each issue the claim took (Claim.Readmissions): the column holds
	// an object, never NULL, and a claim that took none holds no map, which encodes as null, so it
	// is written as the empty object, which scanClaim reads back as no map.
	readmissions := []byte("{}")
	if len(c.Readmissions) > 0 {
		if readmissions, err = json.Marshal(c.Readmissions); err != nil {
			return rowWritten{}, fmt.Errorf("put claim %s: encode its re-admissions: %w", c.Token, err)
		}
	}
	var wakePlace []byte
	if c.WakePlace != nil {
		wakePlace, err = json.Marshal(storedWakePlace{SavedPlace: *c.WakePlace, ClaimState: string(c.State), ClaimGeneration: int64(c.Generation)})
		if err != nil {
			return rowWritten{}, refusedRow(supervise.RuleJSONEncode, "put claim %s: encode its wake position: %w", c.Token, err)
		}
	}
	var answeredModel []byte
	if c.AnsweredModel != "" {
		answeredModel, err = json.Marshal(storedAnswer{Model: c.AnsweredModel, ClaimSession: c.Session,
			ClaimState: string(c.State), ClaimGeneration: int64(c.Generation)})
		if err != nil {
			return rowWritten{}, refusedRow(supervise.RuleJSONEncode, "put claim %s: encode its answered model: %w", c.Token, err)
		}
	}
	startObligation := []byte("{}")
	if c.Start.Obligation != (supervise.StartObligation{}) {
		if !c.Start.Obligation.Valid() {
			return rowWritten{}, fmt.Errorf("put claim %s: incomplete start obligation", c.Token)
		}
		if startObligation, err = json.Marshal(c.Start.Obligation); err != nil {
			return rowWritten{}, fmt.Errorf("put claim %s: encode its start obligation: %w", c.Token, err)
		}
	}
	repository, repositoryRound := roundRepositoryColumns(c)
	working, workingIncarnation := workingRepositoryColumns(c)
	// The row whose sign-off mark the machine ended, 0 where it ended none.
	var endedSignOff int64
	if c.SignOffMarkAt.IsZero() {
		endedSignOff = c.SignOffMarkRow
	}
	from := c.LaunchFrom
	if from != (supervise.LaunchFrom{}) && !c.UnfinishedLaunch() && !c.OwedBootRelaunch() {
		from = supervise.LaunchFrom{}
	}
	var startFence []byte
	if fenceBound(from) && c.Start.Fence != (supervise.StartFence{}) {
		held := startFenceRecord{Row: from.StartRow, StartFence: c.Start.Fence}
		if from == supervise.AutomaticLaunch() {
			held.Generation = c.Generation
		}
		if startFence, err = json.Marshal(held); err != nil {
			return rowWritten{}, fmt.Errorf("put claim %s: encode its start fence: %w", c.Token, err)
		}
	}
	var written rowWritten
	var mark *time.Time
	err = tx.QueryRow(ctx, `with launched as (insert into claim_launches (claim, generation, role_profile)
		select $1::text, $6::bigint, nullif($87::text, '') where $10::jsonb is not null and $6::bigint > 0 on conflict do nothing)
		insert into claims (token, project, tree, issue, role, generation, tree_epoch,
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
		relaunch_owed_at, stopped_start_row, launch_origin, launch_start_row, start_fence)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, nullif($89::text, ''),
		$26, $27, $28, $29, $30, $31, $32, $33, $34, $35, $36, $37, $38, $39, $40, $41, $42, $43, $44, $45, $46, $47, $48, $49, $50, $51, $52, $53,
		$54, $55, $56, $57, $58, $59, $60, $61, $62, $63, $64, $65, $66, $67, $68, $69, $70, $71, $72, $73, $74, $75::jsonb, $76, $77,
		case when $11 = any($78::text[]) then now() end,
		$79, $80, $81, $82, $83, $84, $85, $86, $90, $91::jsonb, $92::jsonb, $93::jsonb, $94, $95, $96, $97,
		coalesce($98::jsonb, '{}'::jsonb))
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
		pending_cause = excluded.pending_cause,
		leak_check_cause = excluded.leak_check_cause,
		ended_work = excluded.ended_work,
		end_kept_task = excluded.end_kept_task,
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
		-- The mark of a boot relaunch owed (supervise.Claim.RelaunchOwedAt): the boot's release sets
		-- it and the machine's own writes clear it, so the write carries it as the machine holds it.
		relaunch_owed_at = excluded.relaunch_owed_at,
		-- The newest start an end of the claim's work ended (supervise.Claim.StoppedStartRow), which
		-- only rises in memory, so the write carries it as the machine holds it.
		stopped_start_row = excluded.stopped_start_row,
		launch_origin = excluded.launch_origin, launch_start_row = excluded.launch_start_row,
		start_fence = excluded.start_fence,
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
		returning claims.over, message_mark_at`,
		string(c.Token), c.Project, c.Tree, c.Issue, string(c.Role), int64(c.Generation), int64(c.TreeEpoch),
		c.Session, c.SessionFile, locator, string(c.State), c.Failure,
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
		answeredModel, startObligation, instant(c.RelaunchOwedAt), c.StoppedStartRow, string(from.Origin), from.StartRow, startFence,
	).Scan(&written.over, &mark)
	if err != nil {
		return rowWritten{}, fmt.Errorf("put claim %s: %w", c.Token, err)
	}
	written.mark = orZero(mark)
	return written, nil
}

// rowWritten is what a claim write left on its row, read back by the write's own statement
// (upsertClaim's returning clause): the over mark and the message mark.
type rowWritten struct {
	over bool
	mark time.Time
}

// refusedRow is a claim write the store refuses itself, in Go, before the statement: the error
// format and args spell, under rule, of the type supervise's rule reads as refused
// (supervise.RowRefusedError). A %w in format keeps the error it wraps in the chain.
func refusedRow(rule, format string, args ...any) error {
	return &supervise.RowRefusedError{Rule: rule, Err: fmt.Errorf(format, args...)}
}

// int4Column is one integer column a claim write sends, by its name, with the value it sends.
type int4Column struct {
	name  string
	value int
}

// claimInt4Columns is every integer column of claims that a claim write sends (upsertClaim), each
// with the value c gives it: the one inventory the store's range check reads, which
// TestEveryIntegerColumnOfAClaimWriteIsCheckedBeforeTheStatement holds to the migrated schema.
// step_args_bytes is no column of a claim write: PutClaimStep writes it alone.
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

// deliveryInt4Columns is every integer column of pending_task_deliveries that a delivery write
// sends (putDelivery), each with the value d gives it, as claimInt4Columns is of claims.
func deliveryInt4Columns(d supervise.Delivery) []int4Column {
	return []int4Column{
		{"check_look", d.CheckLook.Look},
		{"send_failures", d.SendFailures},
		{"provider_error_retries", d.ProviderErrorRetries},
	}
}

// unfitInt4 is the first of columns whose value no integer column holds, and false where each
// fits. It is checked before the statement, so pgx's own refusal of such a value (pgtype), which
// carries no SQLSTATE and would be read as an outage, is never what a claim write answers.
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

// ShownClaims reads live claims and the over claims of open or lingering trees.
func (s *Store) ShownClaims(ctx context.Context, project, dispatchProject string, now time.Time) ([]supervise.Claim, error) {
	return ReadOnly(ctx, s.pool, "read shown claims of project "+project, func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return s.ShownClaimsTx(ctx, tx, project, dispatchProject, now)
	})
}

// ShownClaimsTx reads the shown claims through the caller's snapshot.
func (s *Store) ShownClaimsTx(ctx context.Context, tx pgx.Tx, project, dispatchProject string, now time.Time) ([]supervise.Claim, error) {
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

// ShownClaimsPage reads a keyset page of the same claims in byte order.
func (s *Store) ShownClaimsPage(ctx context.Context, project, dispatchProject string, now time.Time, after claim.Token, limit int) ([]supervise.Claim, bool, error) {
	if limit < 1 || limit > ClaimsPageLimit {
		return nil, false, fmt.Errorf("a page of claims holds 1 to %d claims, not %d", ClaimsPageLimit, limit)
	}
	claims, err := ReadOnly(ctx, s.pool, "read a page of shown claims of project "+project, func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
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

// claimLive is the predicate of a live claim of the claims row alias names: one that is not over.
// A claim is over once it is queued and its issue has left the workflow for good: its status is
// done, triage or icebox. The store's triggers keep that in the column over at every write of the
// claim and of its issue's status (20261222043505_claims_over): what the desired state can no
// longer want of it. A claim of no issue, a claim of an issue in the workflow or in backlog, and a
// claim that runs or failed are live.
func claimLive(alias string) string {
	return `not ` + alias + `.over`
}

// LiveClaims reads every live claim of project (claimLive), with its pending delivery, in token
// order, through claims_live: most of what the daemon's start builds a machine for
// (internal/daemon's bootClaims, which also reads the over claims that owe the boot's relaunch,
// OverClaimsOwingRelaunch; any other over claim's machine is built on demand), and what the minute
// sweeps and the pod update request act on. A stored locator that does not validate refuses the
// whole read, naming the claim: a daemon that loaded it would believe in a process it has no way
// to act on. It
// is LiveClaimsTx through a read-only transaction of its own, with the planner cost scoped to that
// read (storetext.LiveRead), since under PostgreSQL's default the planner
// reads the whole table instead once most of the project's claims are over.
func (s *Store) LiveClaims(ctx context.Context, project string) ([]supervise.Claim, error) {
	return ReadOnly(ctx, s.pool, "read the live claims of project "+project, func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return s.LiveClaimsTx(ctx, tx, project)
	})
}

// LiveClaimsTx is LiveClaims through tx's snapshot, planned as LiveClaims plans, in a savepoint
// of tx that it rolls back and releases. tx keeps its own random_page_cost and savepoint nesting.
func (s *Store) LiveClaimsTx(ctx context.Context, tx pgx.Tx, project string) ([]supervise.Claim, error) {
	return storetext.LiveRead(ctx, tx, func() ([]supervise.Claim, error) {
		return readClaims(ctx, tx, " where c.project = $1 and not c.over", project)
	})
}

// TreeLiveClaims reads every live claim of tree in project (claimLive), in token order, through
// claims_live: the claims an operator's close of the tree stops.
func (s *Store) TreeLiveClaims(ctx context.Context, project, tree string) ([]supervise.Claim, error) {
	return s.readClaimsOnly(ctx, "read the live claims of tree "+tree,
		" where c.project = $1 and c.tree = $2 and not c.over", project, tree)
}

// OverClaimsOwingRelaunch reads every claim of project that is over (claimLive) and owes the boot's
// relaunch of a launch the boot released (supervise.Claim.OwedBootRelaunch), with its pending
// delivery, in token order, through claims_relaunch_owed. The boot's release of such a launch
// writes it queued, and where its issue left the workflow for good while the daemon was down, as a
// phase retro that runs on after its issue's close does, that write makes it over, so LiveClaims
// leaves it out: a daemon that restarts before the relaunch reads it here and relaunches it
// (internal/daemon's bootClaims). The launch gate judges it again at that launch.
func (s *Store) OverClaimsOwingRelaunch(ctx context.Context, project string) ([]supervise.Claim, error) {
	return s.readClaimsOnly(ctx, "read the over claims of project "+project+" that owe the boot's relaunch",
		" where c.project = $1 and c.over and c.relaunch_owed_at is not null", project)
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

// RecordClaimsTx reads the project's live claims and the shown over claims of the named issues.
func (s *Store) RecordClaimsTx(ctx context.Context, tx pgx.Tx, project, dispatchProject string, now time.Time, issues []string) ([]supervise.Claim, error) {
	if issues == nil {
		issues = []string{}
	}
	return storetext.LiveRead(ctx, tx, func() ([]supervise.Claim, error) {
		return queryClaims(ctx, tx, `with roots as materialized (select distinct key from (`+
			storetext.ShownRoots+`) shown_roots) select * from ((`+claimSelect+` where c.project = $1 and not c.over)
			union all (`+claimSelect+` where c.issue = any($4) and c.project = $1 and c.over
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

// firstClaim is the first of claims and true, or the zero claim and false where a read answered
// none or failed.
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

// readClaimsOnly is readClaims in a read-only transaction of its own, named what.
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

// readClaims reads the claims filter selects, with their pending deliveries, in
// token order. The store's plan tests exercise its indexed filters.
func readClaims(ctx context.Context, tx pgx.Tx, filter string, args ...any) ([]supervise.Claim, error) {
	return queryClaims(ctx, tx, claimSelect+filter+" order by c.token", args...)
}

// queryClaims runs query, a statement whose every row is claimSelect's, and scans its claims in the
// order it gives.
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

// claimColumn reads a claim by token in a read-only transaction. Callers pass only a fixed
// column name, never user input.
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

// claimMayRun is the stored claim that may still hold a process: one in a state that runs, or one
// that still records a locator. A queued claim runs nothing: its session ended, or its launch has
// not begun (a launch is stored launching before its process starts).
const claimMayRun = `(state not in ('queued', 'failed') or locator is not null)`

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

// The phase work must stand in the same read as the claim, without consulting the issue's
// displayed phase or another task on that claim. Only a fence stored with this launch's identity
// (startFenceRecord: a workflow start's row, or an automatic launch's generation) supplies the role,
// entry and work-free join permission. An automatic launch whose stored start names no plan task
// (a delivery an older daemon stored, which the reopened tree's admission carried over) is fenced
// at the task its claim's history binds it to (runfence.BoundTaskSQL, the daemon's
// boundUnnamedTask), and stands for none where none binds it: its blank task is no wildcard, so a
// task opened on the claim after the start's own task ended does not stand for it. Every other
// launch is fenced at its stored plan task.
var admitTrySQL = func() string {
	scope := runfence.SQLScope{
		Issue: "c.issue", Generation: "i.generation", Claim: "c.token", Phase: "c.start_phase",
		PlanTask: "c.start_plan_task", Role: "w.fence->>'role'", Entry: "w.fence->>'entry'",
		ReportedJoin: "w.fence->>'reportedJoin' = 'true'",
	}
	bound := scope
	bound.PlanTask = "bound.task"
	return `select c.state, c.generation, c.stopped_start_row, c.launch_origin, c.launch_start_row,
		coalesce(i.status, ''), c.start_phase, c.start_generation, c.start_plan_task, nullif(w.fence, '{}'::jsonb),
		case when c.start_phase = '' or c.launch_origin = 'asked' then true
		else i.key is not null and (c.start_generation = 0 or c.start_generation = i.generation)
			and bound.task is not null and coalesce(r.stands, ` + runfence.StandsSQL(bound) + `) end,
		coalesce(r.stands, false)
		from claims c left join issues i on i.key = c.issue
		cross join lateral (select case when c.start_fence->>'row' = c.launch_start_row::text
				and ((c.launch_origin = 'started' and c.launch_start_row > 0)
					or (c.launch_origin = 'automatic' and c.launch_start_row = 0 and c.start_fence->>'generation' = c.generation::text))
			then c.start_fence else '{}'::jsonb end as fence) w
		cross join lateral (select case when c.launch_origin = 'automatic' and c.start_phase <> '' then ` + runfence.BoundTaskSQL(scope) + `
			else coalesce(c.start_plan_task, '') end as task offset 0) bound
		cross join lateral (select case when c.start_phase = 'retro' then ` + runfence.RetainedRetroSQL(bound) + ` end as stands offset 0) r
		where c.token = $1`
}()

// AdmitTry reads the claim's state, generation, launch provenance, stop fence, unfinished work
// and issue status (empty when no issue record exists).
// It is one read-only statement by the claim's token, and a claim no row holds answers
// the zero facts, which the gate refuses.
func (s *Store) AdmitTry(ctx context.Context, token claim.Token) (supervise.TryFacts, error) {
	var facts supervise.TryFacts
	var state string
	var generation int64
	var startPhase string
	var startGeneration int64
	var startFence []byte
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, admitTrySQL, string(token)).
			Scan(&state, &generation, &facts.StoppedStartRow, &facts.LaunchFrom.Origin, &facts.LaunchFrom.StartRow, &facts.IssueStatus,
				&startPhase, &startGeneration, &facts.Start.PlanTask, &startFence, &facts.StartStands, &facts.RetainedPhaseRetro)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return supervise.TryFacts{}, nil
	}
	if err != nil {
		return supervise.TryFacts{}, fmt.Errorf("read the launch of claim %s: %w", token, err)
	}
	facts.State, facts.Generation = supervise.ClaimState(state), uint64(generation)
	facts.Start.Phase, facts.Start.Generation = phase.Phase(startPhase), uint64(startGeneration)
	facts.Start.Fence, err = readStartFence(facts.LaunchFrom, facts.Generation, startFence)
	if err != nil {
		return supervise.TryFacts{}, fmt.Errorf("read the launch of claim %s: %w", token, err)
	}
	return facts, nil
}

// startFenceRecord is the start fence a claim stores (the start_fence column) with the identity of
// the launch it is the work of, so a launch pair an older binary writes over it, which leaves the
// column as it stood, never inherits it: a workflow start's row (Row), and for an automatic launch,
// which names no row (Row 0), the claim's launch generation the fence was written at (Generation),
// which every write of this binary writes again with the claim and an older binary's next try
// moves without it.
type startFenceRecord struct {
	Row        int64  `json:"row"`
	Generation uint64 `json:"generation"`
	supervise.StartFence
}

// fenceBound is whether from is a launch identity a claim's start fence is stored with
// (startFenceRecord): a workflow start's row, and an automatic launch — the launch the machine
// admits for the task of a tree's open run, whose role and entry it takes from that task
// (supervise's openRunTask, admitForOpenRun). A person's asked launch and a legacy one carry no
// fence.
func fenceBound(from supervise.LaunchFrom) bool {
	return (from.StartRow > 0 && from == supervise.WorkflowLaunch(from.StartRow)) || from == supervise.AutomaticLaunch()
}

// readStartFence is the fence raw holds for the launch from at the claim's launch generation, the
// zero fence where raw holds none or holds another launch's (startFenceRecord).
func readStartFence(from supervise.LaunchFrom, generation uint64, raw []byte) (supervise.StartFence, error) {
	if len(raw) == 0 || !fenceBound(from) {
		return supervise.StartFence{}, nil
	}
	var held startFenceRecord
	if err := json.Unmarshal(raw, &held); err != nil {
		return supervise.StartFence{}, fmt.Errorf("decode start fence: %w", err)
	}
	if held.Row != from.StartRow || (from == supervise.AutomaticLaunch() && held.Generation != generation) {
		// An older binary can replace the launch pair without writing the fence column.
		return supervise.StartFence{}, nil
	}
	return held.StartFence, nil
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

// ClaimLive is whether the store holds token's claim live (claimLive): the claims the daemon's
// orphan sweep knows (knownClaims), read at the moment the runtime decides rather than when the
// sweep read its claims. A token no claim holds is not live, and neither is an over claim.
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

// runsNothingStates is supervise's runs-nothing set (supervise.RunsNothingStates), as the text
// array a query binds: the store names no state of that set itself.
func runsNothingStates() []string { return claimStateNames(supervise.RunsNothingStates()) }

// launchingStates is supervise's unready set but queued (supervise.UnreadyStates: launching,
// shim_connected, registered), the states of a launch under way, as the text array a query binds:
// the store names no state of that set itself.
func launchingStates() []string {
	return claimStateNames(slices.DeleteFunc(supervise.UnreadyStates(), func(s supervise.ClaimState) bool {
		return s == supervise.StateQueued
	}))
}

// claimStateNames is states as the text array a query binds.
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

// HasLegacySandboxClaims is a raw JSON census of the live claims of project (claimLive), used
// before the daemon start's read of them (LiveClaims, scanClaim) decodes their locators: an over
// claim's machine is built on demand, as a read of the claim does. A legacy per-claim Sandbox
// locator lacks podUid/container/generation, so the normal strict locator decoder would refuse
// first without naming the layout migration that is needed. The census runs before the start
// migrates the database, so it reads live on the schema it finds: claims.over
// (20261222043505_claims_over), else the column it renamed, retired (20261205105245_claims_reads),
// else the state that column was generated from.
func (s *Store) HasLegacySandboxClaims(ctx context.Context, project string) (bool, error) {
	var legacy bool
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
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
			// A brand-new database has no claims table until the first migration, and therefore
			// cannot contain a legacy locator. This preserves the no-schema-write-before-census
			// ordering for existing databases.
			return false, nil
		}
		return false, fmt.Errorf("census legacy Sandbox claims for %s: %w", project, err)
	}
	return legacy, nil
}

// ClaimByBootTokenHash finds the claim whose current launch minted the boot token with this hash
// — how a shim's hello and an agent's registration find the claim they belong to.
func (s *Store) ClaimByBootTokenHash(ctx context.Context, hash []byte) (supervise.Claim, bool, error) {
	return s.claimWhere(ctx, "c.boot_token_hash = $1", hash)
}

// ReadClaim is the claim of token with its pending delivery, read as the daemon start reads each
// live claim (LiveClaims: claimSelect, scanClaim), and false with no error where no row holds
// token: the read a machine makes after a claim write the store refused, to build itself again
// over the row the store holds (supervise.Store.ReadClaim).
func (s *Store) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	c, found, err := s.claimWhere(ctx, "c.token = $1", string(token))
	if err != nil {
		return supervise.Claim{}, false, fmt.Errorf("read claim %s: %w", token, err)
	}
	return c, found, nil
}

// claimWhere is the one claim, with its pending delivery, that the condition where holds for with
// arg as its $1, read in a read-only transaction as the daemon start reads each live claim
// (LiveClaims: claimSelect, scanClaim), and false with no error where no row does.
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

// putDelivery writes a delivery through the caller's transaction: the one PutDelivery opens, or
// the one that carries the claim the delivery is confirmed against. It takes a transaction
// because it reads the row it is about to replace and holds that reading until it has written
// (kept_decisions.go's putBackARetakenConfirmation), which no autocommit statement can do. The
// rows the task names go with it: a delivery still unconfirmed holds them, under this claim and
// this delivery id, taking each from the start row that claimed it and from whatever id the
// claim's previous delivery held it under; the write that records the confirmation tells them.
// The news a prompt of it carried (Delivery.Carried) is the delivery's credit while the row holds
// a confirmation, which the readers of what an audience took read from the row. The machine
// records the turn's clean result (Delivery.Ran, carried_ran) by the mark's own write
// (MarkDeliveryRan), and a write here of a delivery that holds it — the settle that makes a mark
// the store did not take, or any later write before the retirement — writes the mark beside the
// rest; either makes the credit final and folds it into the told rows (settleDesignNews), and on a
// delivery with no copy folds nothing. Each rendering of its news takes the next mark of the order
// of opening writes when it is first written, and the copy keeps the mark of the rendering it
// copies (deliveryMarks).
// All of it is in the caller's transaction, so no row is ever held by a delivery the store does
// not hold, and no confirmation commits without telling what it confirmed.
//
// It refuses, before any statement, a delivery no column holds, as upsertClaim refuses a claim:
// a generation or retro run past its bigint column, an int past its integer column
// (deliveryInt4Columns) and a resume mark whose JSON does not encode, each a
// supervise.RowRefusedError.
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
// its delivery holds, in that same transaction and for the same reason. Where both land it answers
// the over mark the claim write left (putClaim).
func (s *Store) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	var over bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		over, err = s.PutClaimAndDeliveryTx(ctx, tx, c, d)
		return err
	})
	if err != nil {
		return false, err
	}
	return over, nil
}

// PutClaimAndDeliveryTx is PutClaimAndDelivery inside a caller's transaction. The publication of
// the issue's role sessions and the state event the claim's write queues are woken once the
// caller's transaction commits, as every claim write's are (putClaim).
func (s *Store) PutClaimAndDeliveryTx(ctx context.Context, tx pgx.Tx, c supervise.Claim, d supervise.Delivery) (bool, error) {
	written, err := s.putClaim(ctx, tx, c)
	if err != nil {
		return false, err
	}
	if err := putDelivery(ctx, tx, c.Token, d); err != nil {
		return false, err
	}
	return written.over, nil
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
// transaction as the delete that found nothing (fencedRefusal). Where the retirement lands it
// answers the over mark its claim write left (putClaim).
func (s *Store) RetireDelivery(ctx context.Context, c supervise.Claim, deliveryID string) (bool, error) {
	var over bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockCompletionTarget(ctx, tx, &c); err != nil {
			return err
		}
		written, err := s.putClaim(ctx, tx, c)
		over = written.over
		if err != nil {
			return err
		}
		var assignmentID, phaseName, planTask string
		var assignmentRevision, issueGeneration, assignmentEntry int64
		err = tx.QueryRow(ctx,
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
	if err != nil {
		return false, err
	}
	return over, nil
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

// fencedRefusal is the refusal of write, a write fenced on a delivery's id (RetireDelivery,
// MarkDeliveryRan), whose statement found no row of that id on token's claim. Which refusal it is
// can only be read from the row, so it is read here, in the same transaction as the statement that
// found nothing: supervise.ErrNoSuchDelivery where the row holds no delivery at all, and
// supervise.ErrOtherDelivery, naming the id the row holds, where it holds another.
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

// storedWakePlace is a claim's wake_place column: the saved position, stamped with the state and
// generation the same write gave the claim (upsertClaim). A release before the column leaves it as
// it stands when it moves a claim to another state or generation, so a read drops a position whose
// stamp no longer matches its row (scanClaim). The check is on the read, so a claim write reads
// nothing more for it.
type storedWakePlace struct {
	wakepace.SavedPlace
	ClaimState      string `json:"claim_state"`
	ClaimGeneration int64  `json:"claim_generation"`
}

// storedAnswer is a claim's answered_model column: the model, stamped with the session, the state
// and the generation the same write gave the claim (upsertClaim). A release before the column
// leaves it as it stands when it moves a claim to another session, state or generation, so a read
// drops a model whose stamp no longer matches its row (scanClaim), as it drops a wake position.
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
		startFence                                           []byte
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
		relaunchOwed                                         *time.Time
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
		&enrollmentID, &enrollmentIC, &c.PodSessionRegistered,
		&c.PluginContract, &c.PluginRelaunchFor, &agentResumeGeneration, &c.ReviewLaunchHead, &reviewLaunchGeneration, &c.DeliveredRows,
		&turnStart, &turnEnd, &messageMark, &c.SignOffMarkRow, &signOffMark, &c.SignOffMarkEntry,
		&c.LastDeathCause, &deathAt, &deathDigest, &c.LastStartFailure, &startFailureAt, &failureDigest, &lastReady,
		&outcomes, &abandoned, &endedWork, &c.EndKeptTask, &sessionRun,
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
		&c.ProcessEnded.Incarnation, &startOwedGeneration, &relaunchOwed, &c.StoppedStartRow, &c.LaunchFrom.Origin, &c.LaunchFrom.StartRow,
		&startFence,
		&c.PodReplacement.Operation, &c.PodReplacement.Incarnation, &c.PodReplacement.PodUID, &c.LaunchProfile,
		&deliveryID, &task, &deliveryPhase, &deliveryGeneration, &deliveryEntry, &deliveryCheckLook, &deliveryCheckOpened, &deliveryRetroRun,
		&queuedAt, &delivered, &markedBy, &confirmed, &interrupted, &prompted, &outOfMemory,
		&sendFailures, &lastSendFailure, &lastSendError, &kept, &retries, &note, &resume, &news, &carried, &ran,
		&newsOnly, &roundNamed, &startAt, &lookID, &deliveryAgent, &planTask, &branch, &deliveryRole, &waitID,
		&assignmentID, &assignmentEntry, &assignmentRevision, &wakePlace, &answeredModel, &startObligation, &shimRecord, &c.Over)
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
	// An empty array is a claim no row has given a task, which the supervisor holds as no slice at
	// all: the two read the same everywhere, and a restored claim equals the one that was written.
	if len(c.DeliveredRows) == 0 {
		c.DeliveredRows = nil
	}
	// So is an empty array of failed launches a claim that counts none (upsertClaim).
	if len(c.LaunchFailureTimes) == 0 {
		c.LaunchFailureTimes = nil
	}
	// And an empty object of re-admissions a claim that took none (upsertClaim).
	if err := json.Unmarshal(readmissions, &c.Readmissions); err != nil {
		return supervise.Claim{}, fmt.Errorf("read the re-admissions of claim %s: %w", token, err)
	}
	if len(c.Readmissions) == 0 {
		c.Readmissions = nil
	}
	c.Token, c.Role, c.State = claim.Token(token), claim.Role(role), supervise.ClaimState(state)
	c.FailureCause, c.PendingCause = supervise.FailureCause(cause), supervise.FailureCause(pendingCause)
	c.FailedAt = orZero(failedAt)
	c.Generation, c.TreeEpoch, c.ServingGeneration = uint64(generation), uint64(treeEpoch), uint64(servingGeneration)
	c.AgentResumeGeneration = uint64(agentResumeGeneration)
	c.CompletedPhase.Generation, c.CompletedPhase.Phase = uint64(completedGeneration), phase.Phase(completedPhase)
	c.ReviewLaunchGeneration = uint64(reviewLaunchGeneration)
	c.ServingCheckLook = supervise.CheckLook{Look: servingCheckLook, OpenedAt: orZero(servingCheckOpened)}
	c.ServingRetroRun = supervise.RetroRun(servingRetroRun)
	// The handshake's two moments are nullable (20261114020537_claim_entry_handshake): a claim queued
	// no task carrying an entry has neither, and one whose task of its entry no turn has confirmed
	// has no confirmed moment, each of which the handshake holds as the zero time.
	c.Handshake.Generation = uint64(handshakeGeneration)
	c.Handshake.QueuedAt, c.Handshake.ConfirmedAt = orZero(handshakeQueued), orZero(handshakeConfirmed)
	// The entries of each role other than the claim's own whose step it was given a task of, `{}`
	// for none (20261205170634_claim_role_entries), read back as no map so a claim of one role reads
	// back as the claim that was written.
	if c.RoleEntries, err = supervise.DecodeRoleEntries(roleEntries); err != nil {
		return supervise.Claim{}, fmt.Errorf("read claim %s: %w", token, err)
	}
	if len(outcomes) > 0 {
		if err := json.Unmarshal(outcomes, &c.TurnOutcomes); err != nil {
			return supervise.Claim{}, fmt.Errorf("read claim %s: decode its turn outcomes: %w", token, err)
		}
		if len(c.TurnOutcomes) == 0 {
			// The column's empty array is a claim no turn has been reported for, which is the
			// claim a machine holds before its first report: it reads back as that claim, not as
			// an empty window of its own.
			c.TurnOutcomes = nil
		}
	}
	if abandoned != nil {
		if err := json.Unmarshal(abandoned, &c.Abandoned); err != nil {
			return supervise.Claim{}, fmt.Errorf("read claim %s: decode its abandoned session: %w", token, err)
		}
	}
	// Null is a claim no let-go of whose process ended anything worth telling (putClaim).
	if endedWork != nil {
		if err := json.Unmarshal(endedWork, &c.EndedWork); err != nil {
			return supervise.Claim{}, fmt.Errorf("read claim %s: decode what its last let-go ended: %w", token, err)
		}
	}
	// The run of the session since it last finished a turn, `{}` for none (putClaim).
	if err := json.Unmarshal(sessionRun, &c.SessionRun); err != nil {
		return supervise.Claim{}, fmt.Errorf("read claim %s: decode its session's run: %w", token, err)
	}
	c.LastTurnStart, c.LastTurnEnd, c.LastReady = orZero(turnStart), orZero(turnEnd), orZero(lastReady)
	c.MessageMarkAt, c.SignOffMarkAt = orZero(messageMark), orZero(signOffMark)
	// A cause's time is read only beside a cause whose digest is the one stored with the time
	// (causeTime), and a start failure's time before last_ready is read as none, since this
	// release drops the start failure with its time at every ready; the migration's header
	// (20261124073512_claim_cause_times) says what the two rules leave after a rollback.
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
	// The three activity moments are nullable (migrations 20261101214123_claim_session_activity
	// and 20261220044941_claim_background_since): a session that has reported nothing has no
	// activity_at, one that armed no reminder no activity_next_reminder_at, and one whose newest
	// report says nothing runs no activity_background_since. The kinds are stored comma-joined in
	// the order the session sent them, and a claim that named none keeps the nil slice rather than
	// one empty kind.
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
	// The record of the process's end and the start the claim is owed (supervise.Claim.ProcessEnded,
	// StartOwedSince), each time nullable (the migration's header): read as the claim wrote them, and
	// the record of an end read only beside the launch it is of (supervise.NormalizeClaim, at the
	// boot's restore and at every write).
	c.ProcessEnded = supervise.EndedProcess{At: orZero(processEnded), Generation: uint64(endedGeneration),
		Incarnation: c.ProcessEnded.Incarnation,
		TurnStart:   orZero(endedTurn), TurnClosedAt: orZero(endedTurnClosed), TurnEndBefore: orZero(turnBefore)}
	c.StartOwedSince, c.StartOwedGeneration = orZero(startOwed), uint64(startOwedGeneration)
	c.RelaunchOwedAt = orZero(relaunchOwed)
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
	// The SQL default marks even non-recoverable old rows as legacy. Do not turn that marker
	// into a launch, or write back every such row during boot normalization.
	if c.LaunchFrom != (supervise.LaunchFrom{}) && !c.UnfinishedLaunch() && !c.OwedBootRelaunch() {
		c.LaunchFrom = supervise.LaunchFrom{}
	}
	if c.Start.Fence, err = readStartFence(c.LaunchFrom, c.Generation, startFence); err != nil {
		return supervise.Claim{}, fmt.Errorf("read claim %s: %w", token, err)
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
			ID:         *deliveryID,
			Task:       *task,
			Phase:      phase.Phase(*deliveryPhase),
			Generation: uint64(orZeroInt(deliveryGeneration)),
			Entry:      orZeroInt(deliveryEntry),
			// A delivery a release before 20261205170634_claim_role_entries wrote takes the
			// column's default, "": a task of the claim's own role, as every task of that release
			// was weighed.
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
			// The three the send failures are diagnosed from: a count, the moment of the last
			// failure — null until a send has failed, which the delivery holds as the zero
			// time — and that failure's error.
			SendFailures:         int(orZeroInt(sendFailures)),
			LastSendFailureAt:    orZero(lastSendFailure),
			LastSendError:        *lastSendError,
			Kept:                 keptDecisions(kept),
			Resume:               wait,
			News:                 designNews(news),
			Carried:              designNews(carried),
			Ran:                  ran,
			NewsOnly:             newsOnly,
			ProviderErrorRetries: int(orZeroInt(retries)),
			ProviderErrorNote:    *note,
			// A delivery a release before this one wrote takes the column's default, false: its
			// task names no review round (supervise's Delivery.message).
			RoundNamed: orFalse(roundNamed),
			// A delivery of the release before can hold a look id that its task does not give
			// (docs/rollbacks/20261127171352_production_check_look_id.md, "Rolling back the release whose look report gives its look id"),
			// or none, which reads as none. An id holds the task only where it is the current look
			// id of the look the task names (record.LookHolds).
			LookID: lookID,
			// A delivery a release before this one wrote takes the column's default, the empty
			// string: its task names no step's agent for the acknowledgement to record (the rule
			// supervise.Delivery.Agent owns).
			Agent: plan.AgentID(deliveryAgent),
			// A delivery a release before this one wrote names no plan task, which the send-time
			// read of its text reads as the plan's one task (workflow.SentTask).
			PlanTask: planTask,
			Branch:   branch,
			WaitID:   waitID,
		}
		if !c.Pending.PhaseAssignment {
			c.Pending.PhaseAssignmentRevision = 0
		}
		// Null is a task that starts no working copy (putDelivery).
		if startAt != nil {
			if err := json.Unmarshal(startAt, &c.Pending.StartAt); err != nil {
				return supervise.Claim{}, fmt.Errorf("read claim %s: decode its delivery's start at the branch: %w", token, err)
			}
		}
	}
	return c, nil
}

// roundRepositoryColumns is the repository the pod of the claim's update round was built from
// (supervise.Claim.UpdateRepository) as claims.update_repository and update_repository_round
// hold it: its name and the round it was written with, both empty for no repository
// (20261112012123_issue_repository_correction).
func roundRepositoryColumns(c supervise.Claim) (repository, round string) {
	repository = c.UpdateRepository.StringOrEmpty()
	if repository != "" {
		round = c.UpdateRound
	}
	return repository, round
}

// roundRepositoryOf is the repository the two columns hold for round, the round the claim
// records now, and the zero Repository where they hold none for it: an empty name, and a name
// written with another round. A daemon of an earlier release names neither column, so its write
// of the claim leaves both standing through the end of the round they were written with and the
// open of the next, and this release recorded no repository for that next round's pod. A
// name written with round that is no repository is an error rather than no repository, as a
// locator that does not validate is (scanClaim): the daemon writes only a name it parsed, so such a
// value is a row somebody edited, and read as none it would send the roles of a gone pod to the
// issue branch at origin, which is not where their work is.
func roundRepositoryOf(repository, written, round string) (ghrepo.Repository, error) {
	if repository == "" || written != round {
		return ghrepo.Repository{}, nil
	}
	return ghrepo.Parse("its update round's repository", repository)
}

// workingRepositoryColumns is the repository the claim's process works
// (supervise.Claim.WorkingRepository) as claims.working_repository and
// working_repository_incarnation hold it: its name, the empty name for a launch that named no
// repository, and the incarnation of the process it was recorded for; a null name and an empty
// incarnation where none is recorded, which a claim that records no process never does
// (20261112012123_issue_repository_correction).
func workingRepositoryColumns(c supervise.Claim) (repository *string, incarnation string) {
	if c.WorkingRepository == nil || c.Locator == nil {
		return nil, ""
	}
	name := c.WorkingRepository.StringOrEmpty()
	return &name, c.Locator.Incarnation
}

// workingRepositoryOf is the repository the two columns hold for the process loc names, nil where
// they hold none for it: a null name, no locator, and a name written for another incarnation. A
// daemon of an earlier release names neither column, so its relaunch of the claim writes a locator
// of the new process beside the name this release recorded for the one before, and no launch of
// this release recorded the repository that new process works. An empty name is the zero
// Repository, a launch that named none. A name written for loc's incarnation that is no
// repository is an error rather than none, as a round's repository is (roundRepositoryOf): the
// daemon writes only a name it parsed, so such a value is a row somebody edited, and read as none
// it would send the task's line as composed, from the record, to a process that may not work
// there.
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

// storedResume is pending_task_deliveries.resume (20261112215432_delivery_resume): the wait a
// resume task answers (supervise.Delivery.Resume) under the id of the delivery it was written
// with. The id is what keeps the mark on its own delivery: a daemon of an earlier release writes
// the claim's next delivery over the row without naming the column, which keeps the value, and a
// wait read under another delivery's id is that leftover and marks nothing.
type storedResume struct {
	Delivery string          `json:"delivery"`
	Wait     json.RawMessage `json:"wait"`
}

// resumeColumn is d's resume mark as the column holds it, nil for a task that is no resume.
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

// resumeOf is the wait the column holds for the delivery with id, nil for none: a null column, and
// one written under another delivery's id (storedResume).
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

// storedShimRecord is pending_task_deliveries.shim_record (20261215202014_delivery_shim_record):
// what the delivery's last write knew of the shim's record of its id (supervise.ShimRecord), under
// that delivery's id, for the reason storedResume names its delivery: a daemon of an earlier
// release writes the claim's next delivery over the row without naming the column, and a record
// read under another delivery's id is that leftover and says nothing.
type storedShimRecord struct {
	Delivery   string `json:"delivery"`
	Generation uint64 `json:"generation"`
	News       []byte `json:"news,omitempty"`
	Known      bool   `json:"known,omitempty"`
}

// shimRecordColumn is d's shim record as the column holds it, nil where d records none.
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

// shimRecordOf is the shim record the column holds for the delivery with id, the zero value for
// none: a null column, and one written under another delivery's id (storedShimRecord).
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

// instant is a time as a nullable column: the zero time is "not yet", which SQL says as null.
func instant(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// keptDecisions is a delivery's kept-decision record as the column holds it and as the delivery
// carries it: an empty record ("{}", or nothing at all for a claim with no delivery) is a task that
// names no decision, which the delivery holds as no bytes at all, so a restored delivery equals the
// one that was written.
func keptDecisions(kept []byte) []byte {
	if len(kept) == 0 || string(kept) == "{}" {
		return nil
	}
	return kept
}

// orFalse is a nullable boolean column read as false when null: the left join's delivery columns
// are all null for a claim with no pending delivery.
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

// causeTime is the time a row holds for cause, or the zero time where the cause is empty, the row
// holds no time, or the digest stored with the time is of another text than the cause's.
func causeTime(cause string, at *time.Time, digest []byte) time.Time {
	if cause == "" || at == nil || !bytes.Equal(digest, causeDigest(cause, *at)) {
		return time.Time{}
	}
	return *at
}

// causeDigest is the digest upsertClaim writes beside a cause's time, in the same statement: nil
// where the time is zero, else the 64-bit FNV-1a of the cause's text as the row stores it, in 8
// bytes. It tells the read whether the time is still the cause's, after a daemon of an earlier
// release rewrote the cause and not the time (causeTime), and it protects nothing: the text it is
// taken of stands in plain beside it in the same row.
func causeDigest(cause string, at time.Time) []byte {
	if at.IsZero() {
		return nil
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(cause))
	return h.Sum(nil)
}
