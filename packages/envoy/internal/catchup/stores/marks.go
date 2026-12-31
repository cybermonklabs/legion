package stores

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks/markstore"
)

// ReadMark retains markstore's complete-before-mark reading and shared mark judgement.
func (s *Store) ReadMark(ctx context.Context, owner, session string) (markstore.Reading, error) {
	const stream = "KV_" + native.MarksBucket
	got, _, err := settledRead(ctx, s, stream, func(api bus.JetStreamAPI, before bus.StreamInfo) (readFacts[markstore.Reading], error) {
		store, err := markstore.NewWithAPI(s.conn, "catchup", api)
		if err != nil {
			return readFacts[markstore.Reading]{}, err
		}
		got, err := store.ReadAt(ctx, owner, session, before)
		return readFacts[markstore.Reading]{value: got, last: max(got.Complete.Revision, got.Mark.Revision)}, err
	})
	return got, err
}
