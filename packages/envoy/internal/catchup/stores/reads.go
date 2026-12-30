package stores

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/bus"
)

type readFacts[T any] struct {
	value T
	last  uint64
	index bus.StreamInfo
}

func settledRead[T any](ctx context.Context, s *Store, stream string, read func(before bus.StreamInfo) (readFacts[T], error)) (T, bus.StreamInfo, error) {
	var zero T
	connection := s.connection()
	beforeInfo, afterInfo := s.beforeInfo, s.settledInfo
	if stream == recordsStream {
		beforeInfo = func(ctx context.Context, _ string) (bus.StreamInfo, error) { return s.beforeRecordsInfo(ctx) }
		afterInfo = func(ctx context.Context, _ string) (bus.StreamInfo, error) { return s.recordsInfo(ctx) }
	}
	before, err := beforeInfo(ctx, stream)
	if err != nil {
		return zero, bus.StreamInfo{}, err
	}
	got, readErr := read(before)
	if readErr != nil && recoveryStore(stream) == "" {
		return zero, bus.StreamInfo{}, readErr
	}
	after, err := afterInfo(ctx, stream)
	if err != nil {
		return zero, bus.StreamInfo{}, err
	}
	if err := sameStore(before, after); err != nil {
		return zero, after, err
	}
	if got.index.ID != "" {
		if err := errors.Join(sameStore(before, got.index), sameStore(got.index, after)); err != nil {
			return zero, after, err
		}
	}
	if got.last > after.State.LastSeq {
		return zero, after, bus.ErrStreamWentBack
	}
	if err := s.sameConnection(connection); err != nil {
		return zero, bus.StreamInfo{}, err
	}
	return got.value, after, readErr
}
