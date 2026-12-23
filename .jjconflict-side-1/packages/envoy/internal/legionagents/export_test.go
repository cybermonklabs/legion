package legionagents

import (
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

// WrapBucket replaces the store's legacy bucket handle with the one wrap builds over it and
// installs its jetstream twin when it has one (Watching). Reads go through the legacy handle;
// writes under their caller's context go through the jetstream handle (CreateWithin, UpdateWithin,
// PutWithin), so a write fault must be installed there too.
func (s *Store) WrapBucket(wrap func(nats.KeyValue) nats.KeyValue) {
	s.kvMu.Lock()
	defer s.kvMu.Unlock()
	legacy := wrap(s.kv.Legacy())
	watch := s.kv.WatchHandle()
	if twin, ok := legacy.(interface {
		Watching(jetstream.KeyValue) jetstream.KeyValue
	}); ok {
		watch = twin.Watching(watch)
	}
	s.kv = bus.NewKeyValue(legacy, watch, s.kv.Streams())
}

// WrapWatch replaces the bucket's jetstream handle, used by context-bound writes and a listing's
// watch, with the one wrap builds over it. A test can inspect a write's context or stall a scan
// NATS would answer: a watch that delivers no key and no end-of-existing-keys marker.
func (s *Store) WrapWatch(wrap func(jetstream.KeyValue) jetstream.KeyValue) {
	s.kvMu.Lock()
	defer s.kvMu.Unlock()
	s.kv = bus.NewKeyValue(s.kv.Legacy(), wrap(s.kv.WatchHandle()), s.kv.Streams())
}
