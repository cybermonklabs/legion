package stores

import (
	"context"
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

type readFacts[T any] struct {
	value T
	last  uint64
	index bus.StreamInfo
}

func settledRead[T any](ctx context.Context, s *Store, stream string, read func(api bus.JetStreamAPI, before bus.StreamInfo) (readFacts[T], error)) (T, bus.StreamInfo, error) {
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
	var consulted []bus.StreamInfo
	api := s.api
	api.Indexed = func(index bus.StreamInfo) { consulted = append(consulted, index) }
	got, readErr := read(api, before)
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
		if err := indexBetween(before, got.index, after); err != nil {
			return zero, after, err
		}
	}
	for _, index := range consulted {
		if err := indexBetween(before, index, after); err != nil {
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

func indexBetween(before, index, after bus.StreamInfo) error {
	return errors.Join(sameStore(before, index), sameStore(index, after))
}
