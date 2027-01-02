//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

func WalkJSON(value any, visit func(any)) {
	visit(value)
	switch inner := value.(type) {
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(inner)) {
			WalkJSON(inner[key], visit)
		}
	case []any:
		for _, item := range inner {
			WalkJSON(item, visit)
		}
	}
}

func ReadNaming(t *testing.T, answer any, id, words string) any {
	t.Helper()
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode what the reader gave: %v", err)
	}
	if strings.Contains(string(encoded), words) {
		return map[string]any{"id": id}
	}
	return answer
}

func DecodeAs[T any](t *testing.T, answer any) T {
	t.Helper()
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode an answer: %v", err)
	}
	var decoded T
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("decode an answer as %T: %v", decoded, err)
	}
	return decoded
}

type KeptLaneStandIn struct {
	mu     sync.Mutex
	stored []bus.StoredMessage
}

func (s *KeptLaneStandIn) Store(subject, msgID string, data []byte) bus.StoredMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored := bus.StoredMessage{Sequence: uint64(len(s.stored) + 1), Subject: subject, Time: time.Now(), Data: data, MsgID: msgID}
	s.stored = append(s.stored, stored)
	return stored
}

func (s *KeptLaneStandIn) NextStoredMessage(_ context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, stored := range s.stored {
		wildcard, isWildcard := strings.CutSuffix(subject, ">")
		if stored.Sequence >= seq && (stored.Subject == subject || isWildcard && strings.HasPrefix(stored.Subject, wildcard)) {
			return stored, nil
		}
	}
	return bus.StoredMessage{}, natsgo.ErrMsgNotFound
}

func (s *KeptLaneStandIn) StoredMessageAt(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
	stored, err := s.NextStoredMessage(ctx, subject, seq)
	if err == nil && stored.Sequence != seq {
		return bus.StoredMessage{}, natsgo.ErrMsgNotFound
	}
	return stored, err
}

func (s *KeptLaneStandIn) NextKeptMessage(ctx context.Context, subject string, after uint64, searched bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error) {
	stored, err := s.NextStoredMessage(ctx, subject, after+1)
	return stored, searched, err
}

func (s *KeptLaneStandIn) ReadKeptRoleCursor(context.Context, string) (bus.StoredKeptRoleCursor, error) {
	return bus.StoredKeptRoleCursor{}, nil
}

func (s *KeptLaneStandIn) StreamID(context.Context) (string, error) { return "release-one-stream", nil }
