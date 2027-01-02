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
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
)

type ClaimedRole struct{}

func (ClaimedRole) Holder(context.Context, string) (dispatchenvoy.RoleHolder, error) {
	return dispatchenvoy.RoleHolder{SessionID: "role-holder"}, nil
}

func (ClaimedRole) Session(_ context.Context, sessionID string) (dispatchenvoy.Session, error) {
	return liveSession(sessionID), nil
}

// Send answers that the role's holder has the message.
func (ClaimedRole) Send(_ context.Context, request rolesend.Request) rolesend.Answer {
	return rolesend.Answer{Outcome: rolesend.Delivered, EventID: request.Envelope.EventID, Holder: "role-holder"}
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
