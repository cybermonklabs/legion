//go:build testhooks

package apitest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
)

type CommentCreatedState struct {
	Payload     string
	PublishedAt *time.Time
}

func CommentCreatedRow(t *testing.T, database *store.Store, commentID string) CommentCreatedState {
	t.Helper()
	var row CommentCreatedState
	if err := database.Pool.QueryRow(context.Background(), `
		select payload::text, published_at from event_delivery where type = 'comment.created' and payload->>'id' = $1
	`, commentID).Scan(&row.Payload, &row.PublishedAt); err != nil {
		t.Fatalf("read comment.created of %s: %v", commentID, err)
	}
	return row
}

type ClaimedRole struct{}

func (ClaimedRole) RoleClaim(context.Context, string) (roleresolution.RoleClaim, error) {
	return roleresolution.RoleClaim{HolderSessionID: "role-holder"}, nil
}

// Holder, EntryState and LastSeenEntry are roles.SessionLookup: the holder is always a session that
// registered just now, so every role route this fixture resolves reaches a live holder.
func (ClaimedRole) Holder(context.Context, string) (roleresolution.SessionEntry, error) {
	return roleresolution.SessionEntry{SelfSubscribed: true, UpdatedAt: time.Now().UnixMilli()}, nil
}

func (ClaimedRole) EntryState(entry roleresolution.SessionEntry) listenerwire.SessionState {
	return roleresolution.Windows{}.EntryState(entry)
}

func (ClaimedRole) LastSeenEntry(context.Context, string) roleresolution.SessionEntry {
	return roleresolution.SessionEntry{UpdatedAt: time.Now().UnixMilli()}
}

func (ClaimedRole) TTL() time.Duration { return 5 * time.Minute }

type RecordingOutboxPublisher struct {
	envoybustest.NoBatches
	Mu    sync.Mutex
	Items []contracts.Envelope
}

func (p *RecordingOutboxPublisher) Connected() bool { return true }

func (p *RecordingOutboxPublisher) ConnectionChanged() <-chan struct{} { return nil }

func (p *RecordingOutboxPublisher) WindowUntil(func() time.Time) envoybustest.Sender { return p }

func (p *RecordingOutboxPublisher) Request(_ string, item contracts.Envelope, _ envoybustest.RequestOptions) <-chan error {
	return p.PublishAsync(item)
}

func (*RecordingOutboxPublisher) AcknowledgedAt(<-chan error) time.Time { return time.Time{} }

func (p *RecordingOutboxPublisher) Probe(time.Duration) error { return nil }

// PublishStoredAsync records the copy the outbox keeps on a role's kept lane as a published one:
// the envelope's topic is the role's there too, so a keep shows as that role's topic. These
// tests' roles are all held (claimedRole), so no copy of theirs is kept.
func (p *RecordingOutboxPublisher) PublishStoredAsync(_ string, item contracts.Envelope, _ string, _ *envoybustest.KeptCopyIdentity) <-chan error {
	return p.PublishAsync(item)
}

func (p *RecordingOutboxPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	p.Mu.Lock()
	p.Items = append(p.Items, item)
	p.Mu.Unlock()
	accepted := make(chan error, 1)
	accepted <- nil
	return accepted
}
