package envoybus

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/redeliverystate"
)

// RedeliveryEntry is one stored key of the webhook redelivery sweep. A pending scan leaves Value
// empty.
type RedeliveryEntry struct {
	Key      string
	Value    []byte
	Revision uint64
}

// RedeliveryState is the webhook redelivery sweep's bucket on its Publisher's connection.
type RedeliveryState struct {
	state *redeliverystate.State
}

// OpenRedeliveryState opens the sweep's bucket for as long as ctx lasts, creating it on first use
// with replicas copies and raising one found with fewer. It fails at once while the hub is not
// connected.
func (p *Publisher) OpenRedeliveryState(ctx context.Context, replicas int, retention time.Duration) (*RedeliveryState, error) {
	bucket, err := p.client.OpenRedeliveryBucket(ctx, replicas, retention)
	if err != nil {
		return nil, err
	}
	return &RedeliveryState{state: redeliverystate.New(bucket)}, nil
}

// Get reads one key. Its error matches nats.ErrKeyNotFound when the bucket holds none.
func (s *RedeliveryState) Get(key string) (RedeliveryEntry, error) {
	entry, err := s.state.Get(key)
	if err != nil {
		return RedeliveryEntry{}, err
	}
	return RedeliveryEntry{Key: entry.Key, Value: entry.Value, Revision: entry.Revision}, nil
}

// Create writes key where the bucket holds none; IsCASConflict tells that it held one.
func (s *RedeliveryState) Create(key string, value []byte) (uint64, error) {
	return s.state.Create(key, value)
}

// Update writes key over revision alone; IsCASConflict tells that another write came first.
func (s *RedeliveryState) Update(key string, value []byte, revision uint64) (uint64, error) {
	return s.state.Update(key, value, revision)
}

// Put writes key whatever the bucket holds.
func (s *RedeliveryState) Put(key string, value []byte) (uint64, error) {
	return s.state.Put(key, value)
}

// Delete marks key deleted.
func (s *RedeliveryState) Delete(key string) error { return s.state.Delete(key) }

// RefusesRead reports the same client-side key refusal a Get of key returns.
func (s *RedeliveryState) RefusesRead(key string) error { return s.state.RefusesRead(key) }

// RefusesWrite reports the same client-side key refusal a write of key returns.
func (s *RedeliveryState) RefusesWrite(key string) error { return s.state.RefusesWrite(key) }

// ScanRecords visits every stored entry under keys, and returns once its watch has stopped.
func (s *RedeliveryState) ScanRecords(keys string, log *slog.Logger, visit func(RedeliveryEntry) error) error {
	return s.state.ScanRecords(keys, log, func(entry redeliverystate.Entry) error {
		return visit(RedeliveryEntry{Key: entry.Key, Value: entry.Value, Revision: entry.Revision})
	})
}

// ScanPending visits the key of every stored entry under any of filters, returns once its watch has
// stopped, and answers how many it visited.
func (s *RedeliveryState) ScanPending(filters []string, log *slog.Logger, visit func(RedeliveryEntry) error) (int, error) {
	return s.state.ScanPending(filters, log, func(entry redeliverystate.Entry) error {
		return visit(RedeliveryEntry{Key: entry.Key, Value: entry.Value, Revision: entry.Revision})
	})
}


// IsCASConflict reports whether a conditional write lost to another write.
func IsCASConflict(err error) bool { return bus.IsCASConflict(err) }
