package stores

import (
	"context"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks/markstore"
)

// ReadMark retains markstore's complete-before-mark reading and shared mark judgement.
func (s *Store) ReadMark(ctx context.Context, owner, session string) (markstore.Reading, error) {
	const stream = "KV_" + native.MarksBucket
	connection := s.connection()
	before, err := s.beforeInfo(ctx, stream)
	if err != nil {
		return markstore.Reading{}, err
	}
	store, err := markstore.NewWithAPI(s.conn, "catchup", s.api)
	if err != nil {
		return markstore.Reading{}, err
	}
	got, err := store.ReadAt(ctx, owner, session, before)
	if err != nil {
		return markstore.Reading{}, err
	}
	after, err := s.afterInfo(ctx, stream)
	if err != nil {
		return markstore.Reading{}, err
	}
	if err := sameStore(before, after); err != nil {
		return markstore.Reading{}, err
	}
	if err := s.sameConnection(connection); err != nil {
		return markstore.Reading{}, err
	}
	return got, nil
}
