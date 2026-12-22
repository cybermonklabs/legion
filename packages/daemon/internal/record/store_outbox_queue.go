package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/noticelog"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// EnqueueGatedSteps writes the one gated_steps_publish row of publish's project, whose issue
// column is the bare project key: it replaces the payload of the row the outbox still holds for
// that project, and inserts one when it holds none. The unique partial index of
// 20261106041346_gated_steps_publish makes that rule the table's, so no path can leave a project
// with two, and the upsert is one statement, so a boot never reads a pending row and then queues
// beside it.
//
// A replacement is what keeps the queued list the booting daemon's own. The row waits on its
// lane until Dispatch takes it, and an operator can change gates.design and restart inside that
// window; a boot that stood down for the pending row would leave the list of the boot before it
// to be written. Replacing the payload keeps the row's attempts and its next_at, because the row
// is the same publish waiting on the same lane and only the list it carries is newer, and a
// payload that already says this list is left alone.
func (s *Postgres) EnqueueGatedSteps(ctx context.Context, tx pgx.Tx, publish GatedStepsPublish, nextAt time.Time) error {
	row, err := NewOutboxRow(publish.Project, publish, nextAt)
	if err != nil {
		return fmt.Errorf("enqueue the gated-steps publish of %s: %w", publish.Project, err)
	}
	if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3::jsonb, 0, $4, '')
		on conflict (issue) where kind = 'gated_steps_publish'
		do update set payload = excluded.payload where outbox.payload is distinct from excluded.payload`,
		string(row.Kind), row.Issue, string(row.Payload), row.NextAt); err != nil {
		return fmt.Errorf("enqueue %s for %s: %w", row.Kind, row.Issue, err)
	}
	return nil
}

// EnqueueProjectController queues one publication for project. A change made during an attempt
// marks its lease rather than clearing it. The attempt finishes first, then finishLease makes
// the row due again so the next attempt reads the new registration.
func (s *Postgres) EnqueueProjectController(ctx context.Context, tx pgx.Tx, project string, nextAt time.Time) error {
	if err := validateOutboxPayload(project, ProjectControllerPublish{}); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, '{}'::jsonb, 0, $3, '')
		on conflict (issue) where kind = 'project_controller_publish'
		do update set next_at = least(outbox.next_at, excluded.next_at), lease_token = `+queueAgainLeaseSQL,
		string(OutboxKindProjectControllerPublish), project, nextAt); err != nil {
		return fmt.Errorf("enqueue %s for %s: %w", OutboxKindProjectControllerPublish, project, err)
	}
	return nil
}

// EnqueueDesignGates writes the one design_gates_publish row of publish's issue: it replaces the
// payload of the row the outbox still holds for that issue, and inserts one when it holds none.
// The unique partial index of 20261110235320_design_gates_publish makes that rule the table's, so
// no path can leave an issue with two, and the upsert is one statement, so two gate changes in
// flight at once never queue beside each other.
//
// A replacement is what keeps the queued set the latest one. The row waits on its issue's board
// lane until Dispatch takes it, and every gate change inside that window writes the whole set
// again; queueing beside the pending row would send Dispatch the older set after the newer one.
// Replacing the payload keeps the row's attempts and its next_at, because the row is the same
// publish waiting on the same lane and only the set it carries is newer, and a payload that
// already says this set is left alone.
//
// The replacement marks the lease of a row a lane holds queued again (queueAgainLeaseSQL), which
// the project's gated-steps publish needs none of: that one is written at boot, before any
// lane claims a row, while an issue's gates change under a running daemon, whose board lane may
// hold this very row and be inside the PUT. That worker read the older set, so its finish must
// not delete the row, which would leave Dispatch holding the older set until something changed a
// gate again. The mark makes its finish free the row instead, due at once, so the lane runs it
// again with the newer payload as soon as a PUT that Dispatch took, or refused for good, ends
// (finishLease); a PUT that failed is retried on the row's backoff (RetryOutbox), and that run
// sends the newer payload. The lease stays the worker's until its run ends, so no other lane sends
// the newer set before the older one lands.
// This publish uses its own conflict target and payload replacement, rather than Enqueue's
// gateway_class coalescing (enqueueGatewayClassConflictSQL).
func (s *Postgres) EnqueueDesignGates(ctx context.Context, tx pgx.Tx, publish DesignGatesPublish, nextAt time.Time) error {
	row, err := NewOutboxRow(publish.Issue, publish, nextAt)
	if err != nil {
		return fmt.Errorf("enqueue the design-gates publish of %s: %w", publish.Issue, err)
	}
	if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3::jsonb, 0, $4, '')
		on conflict (issue) where kind = 'design_gates_publish'
		do update set payload = excluded.payload, lease_token = `+queueAgainLeaseSQL+`
		where outbox.payload is distinct from excluded.payload`,
		string(row.Kind), row.Issue, string(row.Payload), row.NextAt); err != nil {
		return fmt.Errorf("enqueue %s for %s: %w", row.Kind, row.Issue, err)
	}
	return nil
}

// outboxColumns is an outbox row as scanOutbox reads it. held_by_pause is read as 0 for the null
// of a row no pause held (OutboxRow.HeldByPause), awaits_pod_since is null on every row whose last
// try did not end in a wait for its pod (OutboxRow.AwaitsPodSince), and the three state columns
// are null on every row but a committed state row's (OutboxRow.StateSeq).
const outboxColumns = `id, kind, issue, payload, attempts, next_at, last_error, created_at, lease_token, lease_until,
	coalesce(held_by_pause, 0) as held_by_pause, awaits_pod_since, state_seq, state_at, state_tx`

// enqueueOutboxSQL is EnqueueID's insert of an outbox row, created_at its $7 or the column's own
// now() where $7 is null, and enqueueGatewayClassConflictSQL the clause a gateway_class row adds to it.
const (
	enqueueOutboxSQL = `insert into outbox (kind, issue, payload, attempts, next_at, last_error, created_at, lease_token, lease_until)
		values ($1, $2, $3, $4, $5, $6, coalesce($7::timestamptz, now()), $8, $9)`
	enqueueGatewayClassConflictSQL = `
		on conflict (issue, payload) where kind = 'gateway_class'
		do update set next_at = least(outbox.next_at, excluded.next_at), lease_token = ` + queueAgainLeaseSQL
)

// Enqueue inserts row as EnqueueID does.
func (s *Postgres) Enqueue(ctx context.Context, tx pgx.Tx, row OutboxRow) error {
	_, err := s.EnqueueID(ctx, tx, row)
	return err
}

// EnqueueID inserts row and answers its id. It refuses a payload that is not JSON, writes row with
// row.CreatedAt as its created_at, the column's own now() where row.CreatedAt is zero, and hands the
// row to noticelog.Queued, which logs a notice once tx's transaction commits. A task_branch row
// first takes the kept heads off the rows of its task it is newer than (supersedeTaskBranchHeads).
//
// It keeps one unfinished gateway_class row per issue and payload under the unique partial index
// outbox_gateway_class_payload_unique. A trigger of the same target and Sandbox uid moves that row
// to the earlier next_at rather than starting another retry chain. A trigger during a leased run
// marks its lease queued again (queueAgainLeaseSQL): the run may have read the record before the
// trigger committed, so finishLease frees the row due at once instead of deleting the trigger. The
// lease stays that run's until it finishes. A gateway_class upsert answers the existing row's id
// when it coalesces a trigger, including while that row runs under its lease.
func (s *Postgres) EnqueueID(ctx context.Context, tx pgx.Tx, row OutboxRow) (int64, error) {
	var createdAt *time.Time
	if !row.CreatedAt.IsZero() {
		createdAt = &row.CreatedAt
	}
	if !json.Valid(row.Payload) {
		return 0, fmt.Errorf("enqueue %s for %s: payload is not JSON", row.Kind, row.Issue)
	}
	if row.Kind == OutboxKindTaskBranch {
		if err := supersedeTaskBranchHeads(ctx, tx, row); err != nil {
			return 0, err
		}
	}
	statement := enqueueOutboxSQL
	if row.Kind == OutboxKindGatewayClass {
		statement += enqueueGatewayClassConflictSQL
	}
	var id int64
	if err := tx.QueryRow(ctx, statement+" returning id",
		string(row.Kind), row.Issue, string(row.Payload), row.Attempts, row.NextAt, row.LastError, createdAt, row.LeaseToken, row.LeaseUntil).Scan(&id); err != nil {
		return 0, fmt.Errorf("enqueue %s for %s: %w", row.Kind, row.Issue, err)
	}
	noticelog.Queued(ctx, id, string(row.Kind), row.Issue, row.Payload)
	return id, nil
}

// supersedeTaskBranchHeads takes the kept heads (TaskBranch.Heads) off every task_branch row
// already queued for the issue, task and generation of row, a task_branch row about to be
// inserted. The new row joins the needs as they stand when it runs and applies what that join
// found (intake.TaskJoined), so an older row that runs after it must join them as they stand too:
// heads it read before the new row was queued would write a stale join's conflicts over the new
// one's. Each such row is updated whether it keeps heads or not, so tx holds every one's row lock
// until it commits: a checkpoint of one of them (store.CheckpointTaskBranch) that runs meanwhile
// waits for the lock, then reads row and keeps nothing.
func supersedeTaskBranchHeads(ctx context.Context, tx pgx.Tx, row OutboxRow) error {
	if _, err := tx.Exec(ctx, `update outbox set payload = payload - 'heads'
		where kind = $1 and issue = $2 and payload->'task' = $3::jsonb->'task' and payload->'generation' = $3::jsonb->'generation'`,
		string(OutboxKindTaskBranch), row.Issue, string(row.Payload)); err != nil {
		return fmt.Errorf("enqueue %s for %s: take the kept heads off its task's older rows: %w", row.Kind, row.Issue, err)
	}
	return nil
}

// pendingPhaseStart is an issue's queued start of a phase worker: the supervise start row that
// names a phase and carries that phase's task, which workflow.StartOrOwe alone writes and
// refuses to write without either. $1 is the issue. It is the shape of the row an issue holds
// one of per wait, or one for each role of a join, whose starts stand side by side (EnqueueStart),
// so it is what EnqueueStart takes out. The slot mark alone cannot do that work: the start of an
// unbound issue in accepting, retro or merging carries none.
//
// The issue's other supervise starts name no phase or carry no task — a root's architect's
// (admit's promotion), a child's own architect's plain start (workflow's gateOpened and
// reviveArchitect), the roles brought back beside a member's phase worker (admit's
// startMidPhaseMembers), a production check's look, a pod wake and the resume of a cancelled idle
// release — and each of them is a start of its own that must still run. None of them is ever
// taken out here.
const pendingPhaseStart = `issue = $1 and ` + phaseStartRow

// phaseStartRow recognises a phase worker's queued start without selecting its issue.
const phaseStartRow = `kind = 'supervise'
	and payload->>'op' = 'start' and payload ? 'task' and payload ? 'phase'`

// EnqueueStart writes a phase worker's start as a row of its own, in one statement that takes
// out the start the issue already owes its worker for the same wait — its oldest pending start
// of a phase worker (pendingPhaseStart) whose slot mark is the mark row carries and that no live
// lease holds — and writes row in its place, carrying that row's attempts, next_at, last_error
// and created_at. Where the issue owes no such row, row is written with its own values, which is
// the first start of a phase. So two transitions of one task before its worker runs leave one
// start, the later one, and its caller (workflow.StartOrOwe) has one call to make either way. The
// task is the plan task whose step the start starts (SuperviseRequest.PlanTask): a start that
// names one takes out a pending start of the same plan task, or one that names none (a start of a
// run with no plan rows, or one the release before wrote, which names no plan task), and a start
// that names none takes out only one that names none. So the starts of two tasks' steps stand side
// by side, whatever agents work them, while the start of a task's later step takes the place of
// its earlier step's, of another agent and another role as well. The one exception is the steps
// that run together at a task's place (PlanStep.Together): their starts name one plan task, one
// phase, the join's, and each its own role, and this release joins the steps of the tester and the
// reviewer alone (plan.Supported), so the starts of a join are exactly a tester's and a reviewer's
// start of one plan task at one phase. A start leaves a pending start of the same plan task and
// the same phase alone only where the two starts' roles differ and both are roles that run
// together (plan.RolesThatRunTogether, which the statement takes as joinRoles), so the tester's
// and the reviewer's starts of tester+reviewer stand side by side. Every other pending start of
// the same phase is taken out by the rules above: one of the other role of the pair that names no
// plan task or a task the plan no longer holds, and one of any other pair of roles, such as a
// critic's start under a checker's, both of the phase step, where the later step's start takes the
// earlier's place. Either start also takes out a pending start of a task the plan of row's
// generation no longer holds (plan_tasks), whose step never starts.
//
// Two start rows of one issue the outbox cannot tell apart start that issue's worker twice for
// one piece of work, and that is what this keeps to one row. The outbox's fences end a row that
// serves a phase the issue has left, an older generation, or an entry a later entry of the same
// role has passed; what no fence reaches is two rows that serve the phase the issue stands in,
// at its own generation and at one entry, which is the pair the held phase's retry writes
// (workflow's restart sends the entry its row already names, marked ResendEntry) while the
// first start is still queued. While every start of a phase worker was marked for the slot, the
// mark could stand for the row's shape; some starts of accepting, retro or merging carry none,
// so the shape is read from the row itself, and a retro's or a merger's retry is written over
// the queued row as an implementer's is.
//
// The mark is part of what the row must match, because a start that waits for a slot and one
// that waits for none are two different waits and neither may be taken out for the other. A
// start that waits for a slot takes its place in the waiting line from the row it replaces —
// the line is ordered by that row's created_at (OwedStart) — and an unmarked start stands in
// no line at all (OwedStarts lists a marked row alone), so an issue would wait
// from the moment a row it never waited on was queued, ahead of issues that came to wait before
// it. The other way round, a start that waits for nothing is claimable at once, so taking out a
// row that is waiting would move the start ahead of anything its lane has still to run behind
// that row, a close's suspend among them (admit's promotion of a re-admitted tree queues its own
// start behind that suspend, so the worker comes back after the stop rather than before it).
// If a binding ends without a move, ClearSlotBinding removes the mark from the queued start.
// The outbox's phase, generation and entry fences end stale starts, as admission's repair
// does where a row waits in the line.
//
// The row written carries the replaced row's created_at because the waiting line is ordered on
// created_at before id (OwedStart): the issue queued when its work first came back, and a second
// transition arriving while it waits is the same wait carrying a newer task, not a new turn at
// the back of the line. The earlier task is already dead whichever path wrote it — the
// transition raised the role's phase entry on its phases row in its own transaction, so a
// completion of the earlier entry is refused against the entry the record now names — so no
// information is lost with it.
//
// Which row is the oldest is read the same way, created_at before id, and not by id alone: a row
// written here carries a creation time from before its own id, so an issue owing two rows — one
// this replaced and one written behind a lease that has since lapsed — would otherwise have the
// younger of the two replaced next, and the oldest wait left carrying a task nothing would
// replace again.
//
// What the row written does not keep is its place among rows of the very same creation time,
// which the line breaks by id (Waiting): such a tie is two rows written in one transaction's
// now(), and the issue's own age, which is what the line is for, is unmoved.
//
// The id is the one thing it may not keep, and that is what this function is: one outbox row is
// one task. A claim gives its worker nothing from a row it has already queued a task from
// (supervise.Claim.DeliveredRows), so that no retry of a row prompts the same work twice, and
// that record is kept by the row alone. A row rewritten in place could therefore be one whose
// earlier payload had already reached the claim — RetryOutbox clears the lease for any failure
// that follows a delivery, and an unleased row is taken out like any other below — and the lane
// running it then recognised the row and dropped the later task, finishing clean. What that left
// was a phase with no task and nothing saying so: no error and no row behind it, a claim owing
// no task of the new work, so every completion its worker reported was refused, and no restart
// cured it, since the record a restart rebuilds the claim from carries that same row. Only a
// start under a row of its own did (dispatch://INFRA-2800).
//
// A row under a live lease is left where it is: its slot came, its lane has it, and the caller's
// row is the next start, written beside it. A lapsed lease is no lane holding anything — the
// outbox's own due predicate reads it as free (outboxUnleasedDue) and only a finished delivery
// takes the row away — so such a row is still the start this issue is owed and is taken out like
// any other. The lease is tested in the delete's own where clause and not only in the sub-select
// that picks the row: a lane claiming the row while this statement waits on its row lock would
// otherwise have the row taken from under it, and deliver the earlier task while the phases row
// already names the later entry. It is ClaimRow's own shape — one conditional write, never a
// read and then a write — because Postgres rechecks the quals against the row's new version once
// the lock is released, so the claim's lease is seen and nothing is deleted. ClaimRow's advisory
// lock is for the one rule of its own the row lock does not cover, a subquery over other rows;
// this statement's lease test is on the row it takes out, so it needs none. The moment the test
// is made against is the one the caller is acting at, which rides in on the row it hands over
// (NewOutboxRow's nextAt), so one transition reads one clock throughout.
//
// A row whose lease has lapsed is taken out with the rest, which is stronger than the rotated
// lease token a rewrite in place had to take: the lane that wrote that lease may be slow rather
// than dead, and every move it has left is matched on the row it holds — RenewOutboxLease renews
// by the id and the token, and FinishOutbox deletes by the id and the token — so with the row
// gone it renews nothing and finishes nothing. Rewritten in place, that lane could renew its
// lease, deliver the earlier task it had already read, and then finish the row now carrying the
// later one, which would delete the later task with nothing to re-place it: the issue's pending
// delivery holds the resume pass off (StillWorked) and every completion of it is refused.
//
// Every insert takes a fresh number from outbox_write_mark_seq through the column's own default.
// A row written over the one an issue owed keeps the created_at that holds its place in the
// line, so its created_at says when the issue first came to wait and nothing about when this
// payload was written; the write mark says the second, which is what the stop rule needs of it
// (admit's stopOutlivedStart, and store's putClaim for what the sequence orders). A row that
// carried the earlier row's mark would hand that rule a start written after an operator's stop
// under the number the row took before it, and the rule would end the start the retry had just
// written.
//
// Everything else of the replaced row rides over unchanged — its attempts, when it is next due
// and the error it last recorded — so a row backing off keeps its backoff and carries the later
// task into it. Its wait for the issue's pod (outbox.awaits_pod_since, which RetryOutbox writes)
// does not: the insert names no such column, so the row written holds none, whichever role it
// starts. That wait was the replaced start's, and whether the new start waits is its own next
// try's to record. Its last error may still be the text of that wait, which no reader decides on
// (pods.StartWaitsForPodSQL tests the column), so it reads as waiting nowhere until a try of it
// waits.
//
// A row taken out of another claim than row's (by role and named claim), whatever its generation,
// whose claim holds a record stored suspended by the project release (claims.state `suspended`,
// claims.suspended_by `project_release`, matched by claims.token: the claim the taken row names,
// else its role's own token, `legion-<project>-<issue, lower case>-<role>` as claim.NewToken
// spells it from the claim's own project), leaves that claim, in the same statement, the start of
// a claim the project release stopped (ReleaseStoppedStart), due at once. That start names the
// issue's tree, the taken row's role and named claim (omitted when absent), and the generation a
// start of that role serves now (claim.StartGeneration, which the statement states again in SQL),
// whatever generation the taken row served: a next change raises the issue's generation and
// deletes no queued row, so the start of the generation before it may be the claim's one start.
// The outbox's generation fence starts such a claim only where the issue is in the workflow and
// its tree runs (the daemon's releaseStoppedInRun). The statement reads no tree, so it cannot ask
// that, and it does not need to: its caller writes a phase start of this issue, and that start is
// the evidence that the issue runs. A taken row that names no claim stands for its role's own token
// alone (SuperviseRequest.ClaimOf), so it leaves no start to a keyed agent stopped on that role,
// whose start would name no claim and reach the role's own token. A row of row's own claim leaves
// none, since row starts that claim itself.
//
// Where the replaced row starts its working copy (SuperviseRequest.StartAt) rides over too, onto
// a row of the same generation whose payload names no place, so the place stays on the row that
// replaces it: the start at the branch is part of the wait the replaced row held, which the row
// written takes over. The replaced row may already have been queued to its worker — RetryOutbox
// hands a row back after a failure that follows its delivery — so its role may already have
// started its working copy at the branch. That costs nothing: `legion working-copy` moves nothing
// in a working copy already at the branch (workspace.StartAtBranch). It rides over whatever role
// the row written starts, since every phase worker's start of the generation on the issue's own
// branch carries it.
// A row that names a place of its own keeps it, and a replaced row of another generation gives
// none.
//
// The workflow core's owed effect of the replaced row (SuperviseRequest.OwedEffect, with its
// Obligation and ObligationGeneration) rides over onto a row that carries none of its own and
// sends the same work: the same plan task, role, phase, generation and entry. Three writers write
// such a row over the one owed while they send the same run's entry again (workflow's restart, the
// boot's resume and the silence repair), and the outbox tells the core a start was delivered only
// by the effect its row carries (the daemon's owedTaskDelivered), so a row that dropped it left the
// core owing a start whose delivery nothing would report, which the core reads as that step's live
// start. A row of another entry keeps none, and a row with an effect of its own keeps its own.
//
// A partial unique index on the pending start would be the other way to keep one row, and is not
// available: the row taken out is matched on the tasks its generation's plan holds (plan_tasks)
// and on whether a live lease holds it, and an index's predicate can state neither.
func (s *Postgres) EnqueueStart(ctx context.Context, tx pgx.Tx, row OutboxRow) error {
	if !json.Valid(row.Payload) {
		return fmt.Errorf("enqueue the start of %s: payload is not JSON", row.Issue)
	}
	// The row taken out is one that waits for what row waits for, read from the payload the
	// caller hands over rather than asked of the caller again: a payload that names no mark
	// carries the mark's zero (SuperviseRequest.NeedsSlot is omitempty), which is a start that
	// waits for no slot.
	if _, err := tx.Exec(ctx, `with owed as (
			delete from outbox where id = (select id from outbox
				where `+pendingPhaseStart+`
					and coalesce(payload->>'needsSlot', 'false') = coalesce(($2::jsonb)->>'needsSlot', 'false')
					and (coalesce(payload->>'planTask', '') in ('', coalesce(($2::jsonb)->>'planTask', ''))
						or not exists (select from plan_tasks where plan_tasks.issue = $1
							and plan_tasks.generation = coalesce((($2::jsonb)->>'generation')::bigint, 0)
							and plan_tasks.task = outbox.payload->>'planTask'))
					and not coalesce(payload->>'phase' = ($2::jsonb)->>'phase'
						and payload->>'planTask' = ($2::jsonb)->>'planTask'
						and payload->>'role' <> ($2::jsonb)->>'role'
						and payload->>'role' = any($6::text[]) and ($2::jsonb)->>'role' = any($6::text[]), false)
					and (lease_until is null or lease_until <= $3)
				order by created_at, id limit 1)
				and (lease_until is null or lease_until <= $3)
			returning attempts, next_at, last_error, created_at, payload),
		stopped as (
			insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until)
			select 'supervise', $1,
					jsonb_build_object('op', 'start', 'tree', issues.tree, 'role', owed.payload->'role',
						'generation', case
							when owed.payload->>'role' = $9 and issues.key = issues.tree and issues.tree_generation <> 0
								then issues.tree_generation
							else issues.generation end,
						'ruleResume', true)
						|| case when owed.payload ? 'claim' then jsonb_build_object('claim', owed.payload->'claim') else '{}'::jsonb end,
					0, $3, '', '', null
			from owed join issues on issues.key = $1
			where (owed.payload->>'role', coalesce(owed.payload->>'claim', ''))
					is distinct from (($2::jsonb)->>'role', coalesce(($2::jsonb)->>'claim', ''))
				and exists (select 1 from claims where claims.issue = $1
					and claims.token = case when owed.payload ? 'claim' then owed.payload->>'claim'
						else 'legion-' || claims.project || '-' || lower(claims.issue) || '-' || (owed.payload->>'role') end
					and claims.state = $7 and claims.suspended_by = $8))
		insert into outbox (kind, issue, payload, attempts, next_at, last_error, created_at, lease_token, lease_until)
		select 'supervise', $1,
			case when owed.payload ? 'startAt' and not (($2::jsonb) ? 'startAt')
					and owed.payload->'generation' = ($2::jsonb)->'generation'
				then jsonb_set($2::jsonb, '{startAt}', owed.payload->'startAt')
				else $2::jsonb end
			|| case when owed.payload ? 'owedEffect' and not (($2::jsonb) ? 'owedEffect') and owed.payload ? 'entry'
					and owed.payload->'entry' = ($2::jsonb)->'entry'
					and owed.payload->'generation' = ($2::jsonb)->'generation'
					and owed.payload->'role' = ($2::jsonb)->'role'
					and owed.payload->'phase' is not distinct from ($2::jsonb)->'phase'
					and owed.payload->'planTask' is not distinct from ($2::jsonb)->'planTask'
				then jsonb_strip_nulls(jsonb_build_object('owedEffect', owed.payload->'owedEffect', 'obligation', owed.payload->'obligation',
					'obligationGeneration', owed.payload->'obligationGeneration'))
				else '{}'::jsonb end,
			coalesce(owed.attempts, $4), coalesce(owed.next_at, $3), coalesce(owed.last_error, $5),
			coalesce(owed.created_at, now()), '', null
		from (values (1)) as caller(one) left join owed on true`,
		row.Issue, string(row.Payload), row.NextAt, row.Attempts, row.LastError, joinRoles,
		string(supervise.StateSuspended), string(supervise.SuspendedByProjectRelease), string(claim.RoleArchitect)); err != nil {
		return fmt.Errorf("enqueue the start of %s: %w", row.Issue, err)
	}
	return nil
}

// RetreeQueuedStarts points each supervise start queued for left in left's tree, at the generation
// it serves there (Issue.GenerationOf), at moved's tree and the generation it serves there: left is
// the issue before it joined another tree at its own generation, and moved the issue after, whose
// architect's start may serve another generation (claim.StartGeneration). A row a lane holds now is
// not touched, as EnqueueStart touches none: the lane runs what it read.
func (s *Postgres) RetreeQueuedStarts(ctx context.Context, tx pgx.Tx, left, moved Issue) error {
	if _, err := tx.Exec(ctx, `update outbox
		set payload = payload || jsonb_build_object('tree', $3::text,
			'generation', case when payload->>'role' = $4 then $7::bigint else $8::bigint end)
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'tree' = $2
			and (payload->>'generation')::bigint = case when payload->>'role' = $4 then $5::bigint else $6::bigint end
			and (lease_until is null or lease_until <= now())`,
		left.Key, left.Tree, moved.Tree, string(claim.RoleArchitect),
		int64(left.GenerationOf("start", claim.RoleArchitect)), int64(left.Generation),
		int64(moved.GenerationOf("start", claim.RoleArchitect)), int64(moved.Generation)); err != nil {
		return fmt.Errorf("move the starts queued for %s from tree %s to tree %s: %w", left.Key, left.Tree, moved.Tree, err)
	}
	return nil
}

// OwedStarts is every pending worker start of project's issues that waits for its issue's
// admission slot and that no live lease holds, oldest first by the pair the waiting line orders
// them on (OwedStart), with the write mark of the write that last set each row's payload, the
// role, phase and generation each row serves and the lease token it still carries. A row a lane
// holds now is left out: its slot came, so it is neither waiting in the line nor safe for
// admission's repair to finish. A row whose lease has lapsed is not that — the lane that held
// it is gone and only a finished delivery removes a row — so it is listed, exactly as the
// outbox's own due predicate lists it again (outboxUnleasedDue); left out, its issue would
// stand in no part of the line and nothing would ever deliver or repair it.
//
// The lapse is judged against the database's own clock, the one moment a read with no caller's
// now can ask for. The lane that wrote the lease and the rows' other readers compare against the
// daemon's clock, which the deployment keeps on the same time.
// Claim and Stands project the queued payload's actual claim and shared task/run fence without
// filtering stale rows out: admission still needs each stale row's own lease token to finish it.
func (s *Postgres) OwedStarts(ctx context.Context, tx pgx.Tx, project string) ([]OwedStart, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, string(owedStartsSQL), project)
	if err != nil {
		return nil, fmt.Errorf("list the starts %s owes its workers: %w", project, err)
	}
	defer rows.Close()
	var owed []OwedStart
	for rows.Next() {
		var start OwedStart
		if err := rows.Scan(&start.Issue, &start.CreatedAt, &start.ID, &start.WriteMark, &start.Role, &start.Phase,
			&start.Generation, &start.LeaseToken, &start.Claim, &start.Stands, &start.OwedEffect); err != nil {
			return nil, fmt.Errorf("list the starts %s owes its workers: %w", project, err)
		}
		owed = append(owed, start)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the starts %s owes its workers: %w", project, err)
	}
	return owed, nil
}

func (s *Postgres) DropStatusWrites(ctx context.Context, tx pgx.Tx, issue string) error {
	if _, err := tx.Exec(ctx, "delete from outbox where kind = $1 and issue = $2", string(OutboxKindDispatchStatus), issue); err != nil {
		return fmt.Errorf("drop the queued status writes of %s: %w", issue, err)
	}
	return nil
}

func (s *Postgres) DropSetBacksOver(ctx context.Context, tx pgx.Tx, issue, status string) error {
	if _, err := tx.Exec(ctx, "delete from outbox where kind = $1 and issue = $2 and payload->>'kind' = $3 and payload->>'observedStatus' = $4",
		string(OutboxKindDispatchStatus), issue, string(ReassertStatusRow), status); err != nil {
		return fmt.Errorf("drop the set-backs over %s of %s: %w", status, issue, err)
	}
	return nil
}

func (s *Postgres) DropOutboxRow(ctx context.Context, tx pgx.Tx, row OutboxRow) (bool, error) {
	tag, err := tx.Exec(ctx, "delete from outbox where id = $1 and kind = $2 and issue = $3", row.ID, string(row.Kind), row.Issue)
	if err != nil {
		return false, fmt.Errorf("delete %s outbox row %d for %s: %w", row.Kind, row.ID, row.Issue, err)
	}
	return tag.RowsAffected() > 0, nil
}

func (s *Postgres) DropOutboxRows(ctx context.Context, tx pgx.Tx, rows []int64) error {
	if _, err := tx.Exec(ctx, "delete from outbox where id = any($1)", rows); err != nil {
		return fmt.Errorf("delete the outbox rows %v: %w", rows, err)
	}
	return nil
}

func (s *Postgres) DropUnfencedCheckWakes(ctx context.Context, tx pgx.Tx, check ProductionCheck) error {
	if _, err := tx.Exec(ctx, `delete from outbox where kind = $1 and issue = $2 and not payload ? 'wakeAt'
		and ((payload->>'openedAt')::timestamptz = $3 or
			(not payload ? 'openedAt' and $4 and $3 = (select max(opened_at) from production_checks where issue = $2)))`,
		string(OutboxKindCheckWake), check.Issue, check.OpenedAt, check.Generation == 0); err != nil {
		return fmt.Errorf("drop the queued unfenced wakes of %s's check opened at %s: %w", check.Issue, check.OpenedAt, err)
	}
	return nil
}

func (s *Postgres) NameUndeliveredHookPrompt(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, paragraph string, now time.Time, window time.Duration) (time.Time, bool, error) {
	// The window's lock first, held to the end of tx: a transaction that finds no window and
	// opens one commits before the next look at the same window runs, so two finishes never both
	// find none.
	if err := pg.TakeLock(ctx, tx, pg.KeyHookPromptsMessage, issue, string(role)); err != nil {
		return time.Time{}, false, fmt.Errorf("lock the message of %s's undelivered hook prompts on %s: %w", role, issue, err)
	}
	// The lease test is read again once the row's lock is held (READ COMMITTED), so a run that
	// leased the row while this waited for it leaves it out.
	row, err := scanOutbox(tx.QueryRow(ctx, `select `+outboxColumns+` from outbox
		where kind = $1 and issue = $2 and payload->'hook_prompts'->>'role' = $3
			and attempts = 0 and created_at > $5
			and next_at > $4 and (lease_until is null or lease_until <= $4)
		order by id limit 1 for update`,
		string(OutboxKindDispatchMessage), issue, string(role), now, now.Add(-window)))
	if errors.Is(err, pgx.ErrNoRows) {
		opened, err := NewOutboxRow(issue, UndeliveredHookPrompts{Role: role, Paragraphs: []string{paragraph}}.Message(issue), now.Add(window))
		if err != nil {
			return time.Time{}, false, fmt.Errorf("open the message of %s's undelivered hook prompts on %s: %w", role, issue, err)
		}
		opened.CreatedAt = now
		if err := s.Enqueue(ctx, tx, opened); err != nil {
			return time.Time{}, false, err
		}
		return opened.NextAt, true, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read the message of %s's undelivered hook prompts on %s: %w", role, issue, err)
	}
	payload, err := DecodeOutboxPayload(row)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read the message of %s's undelivered hook prompts on %s: %w", role, issue, err)
	}
	// The query took a message row whose payload names role's undelivered prompts, so the payload
	// is such a message.
	prompts := *payload.(MessagePost).HookPrompts
	prompts.Paragraphs = append(prompts.Paragraphs, paragraph)
	joined, err := NewOutboxRow(issue, prompts.Message(issue), row.NextAt)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("name a prompt in the message of %s's undelivered hook prompts on %s, outbox row %d: %w", role, issue, row.ID, err)
	}
	if _, err := tx.Exec(ctx, `update outbox set payload = $2 where id = $1`, row.ID, string(joined.Payload)); err != nil {
		return time.Time{}, false, fmt.Errorf("name a prompt in the message of %s's undelivered hook prompts on %s, outbox row %d: %w", role, issue, row.ID, err)
	}
	return row.NextAt, false, nil
}
