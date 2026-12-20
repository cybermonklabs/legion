package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The broker keeps, in 0065's github_event_subscriptions, which secret, slot and installation made
// each GitHub Event Streams subscription whose create the airlock proxy carried, so a later call by
// the subscription's id goes under that installation on every broker pod (the proxy's
// chooseBySubscription).

// GitHubEventSubscriptionsKept is how long a subscription's row is kept from the write that made
// it: a day past GitHub's own expiry of a subscription, 24 hours. Each write deletes the rows older
// than this.
const GitHubEventSubscriptionsKept = 48 * time.Hour

// GitHubEventSubscription is one subscription's row: its id as GitHub answered it, the secret and
// slot of the grant the create went out under, the account and repository the create named
// (OWNER/REPO), the installation the slot's token is of (0 for a token secret's), and when GitHub
// said it expires (zero where its answer did not say).
type GitHubEventSubscription struct {
	ID, Secret, Slot, Account, Repository string
	Installation                          int64
	ExpiresAt                             time.Time
}

// recordGitHubEventSubscriptionSQL writes one subscription's row, replacing the row of its id, and
// in the same statement deletes every row recorded before $8: GitHub answers the create of a
// subscription that exists with that subscription, so one id is one row.
const recordGitHubEventSubscriptionSQL = `with ended as (delete from github_event_subscriptions where recorded_at < $8)
	insert into github_event_subscriptions (id, secret, slot, account, repository, installation, expires_at, recorded_at)
	values ($1, $2, $3, $4, $5, $6, $7, $9)
	on conflict (id) do update set secret = excluded.secret, slot = excluded.slot, account = excluded.account,
		repository = excluded.repository, installation = excluded.installation, expires_at = excluded.expires_at,
		recorded_at = excluded.recorded_at`

// RecordGitHubEventSubscription writes subscription's row at now, and ends every row recorded more
// than GitHubEventSubscriptionsKept before now.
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

// GitHubEventSubscriptionOf is the row of subscription id. found is false where none is kept,
// which is no error.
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
