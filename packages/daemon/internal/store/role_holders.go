package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store/outboxread"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The publication of an issue's role sessions to Dispatch is an outbox row the daemon's board lane
// runs (record.RoleHoldersPublish, PUT /api/v2/issues/{key}/role-holder-session-set), and it reads from the
// claims when it runs the set of sessions whose claims hold their roles (supervise.HoldsRole): a
// claim the idle release suspended is in it. Once the daemon has turned the publication on
// (PublishRoleHolders), the claim write that changes the session holding a role queues it in that
// write's own transaction (putClaim), where every write of a claim's state and session converges,
// so the change and the obligation to publish it commit together or not at all: no change of a
// holder stands that nothing owes a publication, and a write the store refused leaves neither. An
// end whose own write failed with an error the machine owes is published when the repair that
// makes it good lands, whichever decision makes it. An end whose write the store refused is not
// made: the machine reads the claim again from the store and builds itself again over that row
// (supervise's settleRefusal), so its memory, the store and so Dispatch's set all keep the claim
// holding its role.
//
// A phase worker's entry that moves the step's worker to a different claim queues one too, through
// the daemon's workflowRuntime.enqueueRoleHolders inside the fact's transaction (workflow's enter,
// Config.PublishRoleHolders), so Dispatch's fold reaches the claim that works the step now.
//
// The row is keyed by the issue, so it is queued only for an issue of the claim's own project
// (claim.KeyOfProject): a claim of another project's issue, which the operator's spawn makes under
// this project's token, queues none, since only that project's daemon runs a row keyed by its
// issue, against its own claims (queuesRoleHolders, EnqueueRoleHolders).

// roleHoldersPublishKind is record.OutboxKindRoleHoldersPublish. This package cannot import record,
// whose tests import this package, so the name is written here once, and role_holders_test.go reads
// every row this package queues back through record's decoder, which holds the two to one.
const roleHoldersPublishKind = "role_holders_publish"
const roleHoldersPublishLane = "board"

// queueAgainLeaseSQL is record's queueAgainLeaseSQL, the lease_token an upsert writes over the row
// it queues again: an unleased row stays unleased, and a leased one keeps its run's token with
// record's queuedAgainMark after it, once. This package cannot import record, so the mark is written
// here once, and record's outbox_queued_again_test.go holds the two to one by running record's
// renewal, finish and retry over a row this package queued again.
const queueAgainLeaseSQL = `case when outbox.lease_token = '' or outbox.lease_token like '%+queued-again'
			then outbox.lease_token else outbox.lease_token || '+queued-again' end`

// roleHoldersPublishPayload is the payload of that row, record.RoleHoldersPublish's shape: the
// issue alone, since the executor reads the set when the row runs.
type roleHoldersPublishPayload struct {
	Issue string `json:"issue"`
}

// holdsIssueRole is whether c's session can hold a role of an issue at all: a claim on no issue
// holds none, and neither does the project's controller.
func holdsIssueRole(c supervise.Claim) bool {
	return c.Issue != "" && c.Role != claim.RoleController
}

// roleHolder is the session a claims row names as the holder of its role: its session while its
// state and suspension source hold the role (supervise.HoldsRole), "" otherwise. It is the row's
// part of what a publication sends (record.Postgres.RoleHolders, which reads the same rule), so a
// write that moves the claim between two states that both hold the role, such as the idle
// release's suspension and the launch that resumes its session, changes no holder.
func roleHolder(state supervise.ClaimState, by supervise.SuspendSource, session string) string {
	if !supervise.HoldsRole(state, by) {
		return ""
	}
	return session
}

// EnqueueRoleHolders writes the one role_holders_publish row of issue, due at nextAt, and answers
// whether it wrote it. The payload names the issue alone, since the executor reads the set
// when the row runs, so a row the outbox already holds is made due again rather than queued
// beside: its next_at moves to the earlier of the two, and its attempts and its last error stay.
// The unique partial index of 20261116165926_role_holders_publish makes one row per issue the
// table's rule.
//
// A lane that holds the row now may be inside the PUT with a set it read before the change that
// queues this call. So the row's lease is marked queued again (queueAgainLeaseSQL, record's
// queuedAgainMark): the lease stays that worker's, so no other lane runs the row beside it, and
// where Dispatch takes that PUT, or refuses it for good, its finish frees the row rather than
// delete it, so the lane runs it again with the newer set as soon as that PUT ends; a PUT that
// failed is retried on the row's backoff, and that run reads the newer set. So a role that changes
// mid-publication reaches Dispatch one PUT later, not once that lease lapses and a sweep finds the
// row; until it does, Dispatch reads the older set where it reads a role: the architect whose
// new child of a P0 issue it takes without the p0 scope, and the role a result records.
//
// project is the caller's own project, its Dispatch key or its claim token's spelling. An issue
// of another project is refused (claim.KeyOfProject): it writes nothing, and answers false and no
// error, since a row keyed by it is run only by that project's daemon, whose own row of the issue
// this upsert would make due and take the lease of. A row of the issue this build cannot read
// (outboxread.LockReadable) is left as it is, none is queued beside it, and false is answered.
//
// A claim write that changes a holder calls it in its own transaction (putClaim); the daemon's
// boot pass and the ready route call it in transactions of their own; and a phase worker's entry
// that moves the step's worker reaches it through the daemon's workflowRuntime.enqueueRoleHolders,
// inside the fact's transaction (workflow's enter, Config.PublishRoleHolders).
func EnqueueRoleHolders(ctx context.Context, tx pgx.Tx, project, issue string, nextAt time.Time) (bool, error) {
	if !claim.KeyOfProject(project, issue) {
		return false, nil
	}
	payload, err := json.Marshal(roleHoldersPublishPayload{Issue: issue})
	if err != nil {
		return false, fmt.Errorf("enqueue the role-holders publish of %s: %w", issue, err)
	}
	locked, err := outboxread.LockReadable(ctx, tx, `kind = $1 and issue = $2`, roleHoldersPublishKind, issue)
	if err != nil {
		return false, fmt.Errorf("enqueue %s for %s: %w", roleHoldersPublishKind, issue, err)
	}
	if len(locked.Refused) > 0 {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lane)
		values ($1, $2, $3::jsonb, 0, $4, '', $5)
		on conflict (issue) where kind = 'role_holders_publish'
		do update set next_at = least(outbox.next_at, excluded.next_at), lease_token = `+queueAgainLeaseSQL+`
		where `+outboxReadable,
		roleHoldersPublishKind, issue, string(payload), nextAt, roleHoldersPublishLane)
	if err != nil {
		return false, fmt.Errorf("enqueue %s for %s: %w", roleHoldersPublishKind, issue, err)
	}
	return tag.RowsAffected() == 1, nil
}

// PublishRoleHolders turns the role-holder publication on: from this call on, each claim write
// that changes a role holder of an issue of the claim's own project queues its issue's publication
// in its own transaction (queuesRoleHolders), and woken is told that issue once the transaction
// commits, where the daemon wakes the issue's board lane so the row waits for no sweep. A
// transaction that rolls back tells nothing, since it queued nothing.
//
// Until it is called the store queues nothing. Only a daemon with a workflow runs an outbox to
// send the row, and only that daemon calls this: a daemon with no dispatch_url opens no workflow
// (internal/daemon's openWorkflow) and so builds no outbox runner (workflowRuntime.attach's
// newOutbox), and it queues no row of any other Dispatch kind either, so a row queued there would
// be neither sent nor deleted.
func (s *Store) PublishRoleHolders(woken func(issue string)) {
	if woken == nil {
		woken = func(string) {}
	}
	s.roleHoldersQueued.Store(&woken)
}

// queuesRoleHolders is whether a write of claim c can queue a role-holder publication at all: the
// daemon has turned the publication on (PublishRoleHolders), c's session can hold a role of an
// issue (holdsIssueRole), and that issue is of c's own project (claim.KeyOfProject), whose row of
// the issue this daemon's outbox runs. None depends on the stored row, so putClaim reads it before
// it locks that row (putClaim), and a write for which it is false neither reads the stored holder
// for it nor writes the publication's row.
func (s *Store) queuesRoleHolders(c supervise.Claim) bool {
	return s.roleHoldersQueued.Load() != nil && holdsIssueRole(c) && claim.KeyOfProject(c.Project, c.Issue)
}

// wakeRoleHolders tells the daemon's wake (PublishRoleHolders) issue, whose publication a claim
// write queued, once that write's transaction has committed: the hook putClaim registers, the one
// wake of that publication.
func (s *Store) wakeRoleHolders(issue string) {
	if woken := s.roleHoldersQueued.Load(); woken != nil {
		(*woken)(issue)
	}
}
