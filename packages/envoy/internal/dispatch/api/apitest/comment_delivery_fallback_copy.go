//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/session"
	envoystore "github.com/sjawhar/envoy/internal/store"
)

type CommentCreatedState struct {
	Payload     string
	PublishedAt *time.Time
}

func CommentCreatedRow(t *testing.T, database *store.Store, commentID string) CommentCreatedState {
	t.Helper()
	var row CommentCreatedState
	if err := database.Pool.QueryRow(context.Background(), `
		select payload::text, published_at from events where type = 'comment.created' and payload->>'id' = $1
	`, commentID).Scan(&row.Payload, &row.PublishedAt); err != nil {
		t.Fatalf("read comment.created of %s: %v", commentID, err)
	}
	return row
}

type ClaimedRole struct{}

func (ClaimedRole) RoleClaim(context.Context, string) (envoystore.RoleClaim, error) {
	return envoystore.RoleClaim{HolderSessionID: "role-holder"}, nil
}

func (ClaimedRole) ReleaseExpiredRoleClaim(context.Context, string, string, time.Duration) (envoystore.ExpiredRoleClaimRelease, error) {
	return envoystore.ExpiredRoleClaimSuperseded, nil
}

// Holder, EntryState and LastSeen are roles.SessionLookup: the holder is always a session that
// registered just now, so every role route this fixture resolves reaches a live holder.
func (ClaimedRole) Holder(context.Context, string) (session.SessionEntry, error) {
	return session.SessionEntry{SelfSubscribed: true, UpdatedAt: time.Now().UnixMilli()}, nil
}

func (ClaimedRole) EntryState(entry session.SessionEntry) session.State {
	return session.StateOf(entry, time.Now(), session.LiveWindow, session.GoneHorizon)
}

func (ClaimedRole) LastSeen(string) int64 { return time.Now().UnixMilli() }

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
func (p *RecordingOutboxPublisher) PublishStoredAsync(_ string, item contracts.Envelope, _ string) <-chan error {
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

func (p *RecordingOutboxPublisher) TopicsAbout(t *testing.T, commentID string) []string {
	t.Helper()
	p.Mu.Lock()
	defer p.Mu.Unlock()
	var topics []string
	for _, item := range p.Items {
		var event struct {
			Payload struct {
				ID        string `json:"id"`
				CommentID string `json:"comment_id"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
			t.Fatalf("decode the envelope published to %s: %v", item.Topic, err)
		}
		if event.Payload.ID == commentID || event.Payload.CommentID == commentID {
			topics = append(topics, item.Topic)
		}
	}
	return topics
}
