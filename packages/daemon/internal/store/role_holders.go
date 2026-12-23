package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const roleHoldersPublishKind = "role_holders_publish"

const queueAgainLeaseSQL = `case when outbox.lease_token = '' or outbox.lease_token like '%+queued-again'
			then outbox.lease_token else outbox.lease_token || '+queued-again' end`

type roleHoldersPublishPayload struct {
	Issue string `json:"issue"`
}

func holdsIssueRole(c supervise.Claim) bool {
	return c.Issue != "" && c.Role != claim.RoleController
}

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
// this upsert would make due and take the lease of.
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
	if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3::jsonb, 0, $4, '')
		on conflict (issue) where kind = 'role_holders_publish'
		do update set next_at = least(outbox.next_at, excluded.next_at), lease_token = `+queueAgainLeaseSQL,
		roleHoldersPublishKind, issue, string(payload), nextAt); err != nil {
		return false, fmt.Errorf("enqueue %s for %s: %w", roleHoldersPublishKind, issue, err)
	}
	return true, nil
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

func (s *Store) queuesRoleHolders(c supervise.Claim) bool {
	return s.roleHoldersQueued.Load() != nil && holdsIssueRole(c) && claim.KeyOfProject(c.Project, c.Issue)
}

func (s *Store) wakeRoleHolders(issue string) {
	if woken := s.roleHoldersQueued.Load(); woken != nil {
		(*woken)(issue)
	}
}
