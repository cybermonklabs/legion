package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const claimReleaseKind = "claim_release"

type claimReleasePayload struct {
	Session string `json:"session"`
}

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
