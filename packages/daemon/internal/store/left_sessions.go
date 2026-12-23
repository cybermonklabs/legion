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

const claimReleaseKind = "claim_release"

type claimReleasePayload struct {
	Session string `json:"session"`
}

// ReleaseLeftSessionClaims turns the release of a left session's claim on: from this call on, each
// claim write that moves a claim of an issue of the claim's own project off a session the stored
// row names queues one claim_release row of that issue, whose payload names that session, in its
// own transaction (queuesLeftSessionRelease, putClaim), and woken is told the issue once the
// transaction commits, where the daemon wakes the issue's claim lane so the row waits for no
// sweep. A transaction that rolls back tells nothing, since it queued nothing.
//
// Until it is called the store queues nothing. Only a daemon with a workflow runs an outbox to
// send the row, and only that daemon calls this, as it calls PublishRoleHolders, which says why a
// row queued anywhere else would be neither sent nor deleted.
func (s *Store) ReleaseLeftSessionClaims(woken func(issue string)) {
	if woken == nil {
		woken = func(string) {}
	}
	s.leftSessionsQueued.Store(&woken)
}

func (s *Store) queuesLeftSessionRelease(c supervise.Claim) bool {
	return s.leftSessionsQueued.Load() != nil && c.Issue != "" && claim.KeyOfProject(c.Project, c.Issue)
}

func enqueueLeftSessionRelease(ctx context.Context, tx pgx.Tx, issue, session string, nextAt time.Time) error {
	payload, err := json.Marshal(claimReleasePayload{Session: session})
	if err != nil {
		return fmt.Errorf("enqueue the claim release of %s's left session %s: %w", issue, session, err)
	}
	if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3::jsonb, 0, $4, '')`,
		claimReleaseKind, issue, string(payload), nextAt); err != nil {
		return fmt.Errorf("enqueue %s for %s: %w", claimReleaseKind, issue, err)
	}
	return nil
}

func (s *Store) wakeLeftSessionRelease(issue string) {
	if woken := s.leftSessionsQueued.Load(); woken != nil {
		(*woken)(issue)
	}
}
