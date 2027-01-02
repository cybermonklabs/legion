//go:build testhooks

package apitest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func (ClaimedRole) Holder(context.Context, string) (dispatchenvoy.RoleHolder, error) {
	return dispatchenvoy.RoleHolder{SessionID: "role-holder"}, nil
}

func (ClaimedRole) Session(_ context.Context, sessionID string) (dispatchenvoy.Session, error) {
	return liveSession(sessionID), nil
}

func liveSession(sessionID string) dispatchenvoy.Session {
	return dispatchenvoy.Session{SessionID: sessionID, State: dispatchenvoy.StateLive, LastSeen: time.Now().UnixMilli()}
}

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
