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
	Issue    string                  `json:"issue"`
	Failures []supervise.RoleFailure `json:"failures,omitempty"`
}

func holdsIssueRole(c supervise.Claim) bool {
	return c.Issue != "" && c.Role != claim.RoleController
}

func roleHolder(state supervise.ClaimState, session string) string {
	if !supervise.HoldsRole(state) {
		return ""
	}
	return session
}

// EnqueueRoleHolders queues the publication of the issue's role holders. A queued row is one per
// issue, so the failures of each queueing are added to the failures it already carries: a failure
// stays on the row until a publication sends it, whatever the claim's later writes clear.
func EnqueueRoleHolders(ctx context.Context, tx pgx.Tx, project, issue string, nextAt time.Time, failures ...supervise.RoleFailure) (bool, error) {
	if !claim.KeyOfProject(project, issue) {
		return false, nil
	}
	payload, err := json.Marshal(roleHoldersPublishPayload{Issue: issue, Failures: failures})
	if err != nil {
		return false, fmt.Errorf("enqueue the role-holders publish of %s: %w", issue, err)
	}
	if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3::jsonb, 0, $4, '')
		on conflict (issue) where kind = 'role_holders_publish'
		do update set next_at = least(outbox.next_at, excluded.next_at),
			payload = case when excluded.payload ? 'failures'
				then jsonb_set(outbox.payload, '{failures}',
					coalesce(outbox.payload->'failures', '[]'::jsonb) || (excluded.payload->'failures'))
				else outbox.payload end,
			lease_token = `+queueAgainLeaseSQL,
		roleHoldersPublishKind, issue, string(payload), nextAt); err != nil {
		return false, fmt.Errorf("enqueue %s for %s: %w", roleHoldersPublishKind, issue, err)
	}
	return true, nil
}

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
