package session_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	session "github.com/sjawhar/envoy/internal/session"
)

func newSessionRegistry(t *testing.T, options ...session.SessionRegistryOption) *session.SessionRegistry {
	t.Helper()
	client := session.SetupNATS(t)
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, append([]session.SessionRegistryOption{session.WithSessionReplicas(1), session.WithSessionTTL(10 * time.Second)}, options...)...)
	if err != nil {
		t.Fatalf("failed to open session registry: %v", err)
	}
	return sessions
}

func TestResolve(t *testing.T) {
	t.Parallel()
	var selfSubscribed session.SessionEntry
	if err := json.Unmarshal([]byte(`{"machine_id":"test-machine","self_subscribed":true}`), &selfSubscribed); err != nil {
		t.Fatalf("decode older session entry: %v", err)
	}
	consumer := &session.SessionEntry{MachineID: "test-machine", Delivery: session.DeliveryConsumer, ConsumerStart: 10}
	for _, tc := range []struct {
		name     string
		entry    *session.SessionEntry
		sequence uint64
		captured bool
		wantErr  error
	}{
		{name: "missing entry", captured: true, wantErr: session.ErrNoSessionRecord},
		{name: "entry with only an old self-subscription", entry: &selfSubscribed, captured: true, wantErr: session.ErrNoSessionRecord},
		{name: "captured topic on the core path", entry: consumer, captured: true},
		{name: "uncaptured topic", entry: consumer, wantErr: session.ErrNoSessionRecord},
		{name: "stored message before consumer start", entry: consumer, sequence: 9, captured: true, wantErr: session.ErrNoSessionRecord},
		{name: "stored message at consumer start", entry: consumer, sequence: 10, captured: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := contracts.Envelope{Topic: "notifications.example.event"}
			if err := session.Resolve(item, "ses_target", tc.entry, tc.sequence, tc.captured); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Resolve() error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}
