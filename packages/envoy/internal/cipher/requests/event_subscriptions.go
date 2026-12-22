// packages/envoy/internal/cipher/requests/event_subscriptions.go
// The record of each GitHub Event Streams subscription whose create the airlock proxy carried:
// which secret, slot and installation made it, in the broker's store every pod reads, so a later
// call by the subscription's id goes under the installation GitHub ties it to.
package requests

import (
	"context"

	"github.com/sjawhar/envoy/internal/cipher/store"
)

// EventSubscription is one subscription's record (store.GitHubEventSubscription): its id, the
// secret and slot the create went out under, the account and repository it named, the slot's
// installation, and GitHub's expiry of it.
type EventSubscription = store.GitHubEventSubscription

// RecordEventSubscription records subscription, which the proxy carried the create of, replacing
// any record of its id, and ends the records older than store.GitHubEventSubscriptionsKept.
func (m *Machine) RecordEventSubscription(ctx context.Context, subscription EventSubscription) error {
	return m.Store.RecordGitHubEventSubscription(ctx, subscription, m.clock().Now())
}

// EventSubscriptionOf is the record of subscription id; found is false where the broker holds
// none, which is no error.
func (m *Machine) EventSubscriptionOf(ctx context.Context, id string) (EventSubscription, bool, error) {
	return m.Store.GitHubEventSubscriptionOf(ctx, id)
}
