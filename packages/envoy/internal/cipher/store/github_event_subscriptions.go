package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const GitHubEventSubscriptionsKept = 48 * time.Hour

type GitHubEventSubscription struct {
	ID, Secret, Slot, Account, Repository string
	Installation                          int64
	ExpiresAt                             time.Time
}

const recordGitHubEventSubscriptionSQL = `with ended as (delete from github_event_subscriptions where recorded_at < $8)
	insert into github_event_subscriptions (id, secret, slot, account, repository, installation, expires_at, recorded_at)
	values ($1, $2, $3, $4, $5, $6, $7, $9)
	on conflict (id) do update set secret = excluded.secret, slot = excluded.slot, account = excluded.account,
		repository = excluded.repository, installation = excluded.installation, expires_at = excluded.expires_at,
		recorded_at = excluded.recorded_at`

func (s *Store) RecordGitHubEventSubscription(ctx context.Context, subscription GitHubEventSubscription, now time.Time) error {
	var expires *time.Time
	if !subscription.ExpiresAt.IsZero() {
		expires = &subscription.ExpiresAt
	}
	_, err := s.Pool.Exec(ctx, recordGitHubEventSubscriptionSQL, subscription.ID, subscription.Secret, subscription.Slot,
		subscription.Account, subscription.Repository, subscription.Installation, expires, now.Add(-GitHubEventSubscriptionsKept), now)
	if err != nil {
		return fmt.Errorf("record GitHub event subscription %s: %w", subscription.ID, err)
	}
	return nil
}

func (s *Store) GitHubEventSubscriptionOf(ctx context.Context, id string) (subscription GitHubEventSubscription, found bool, err error) {
	var expires *time.Time
	err = s.Pool.QueryRow(ctx, `select id, secret, slot, account, repository, installation, expires_at from github_event_subscriptions where id = $1`, id).
		Scan(&subscription.ID, &subscription.Secret, &subscription.Slot, &subscription.Account, &subscription.Repository, &subscription.Installation, &expires)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return GitHubEventSubscription{}, false, nil
	case err != nil:
		return GitHubEventSubscription{}, false, fmt.Errorf("read GitHub event subscription %s: %w", id, err)
	}
	if expires != nil {
		subscription.ExpiresAt = expires.UTC()
	}
	return subscription, true, nil
}
