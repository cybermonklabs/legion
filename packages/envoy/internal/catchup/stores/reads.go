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

type openedRead[T any] struct {
	got       readFacts[T]
	before    bus.StreamInfo
	consulted []bus.StreamInfo
	err       error
}

func openRead[T any](ctx context.Context, s *Store, stream string, read func(api bus.JetStreamAPI, before bus.StreamInfo) (readFacts[T], error)) (openedRead[T], error) {
	before, err := s.stateBefore(ctx, stream)
	if err != nil {
		return openedRead[T]{}, err
	}
	o := openedRead[T]{before: before}
	api := s.api
	api.Indexed = func(index bus.StreamInfo) { o.consulted = append(o.consulted, index) }
	o.got, o.err = read(api, before)
	if o.err != nil && recoveryStore(stream) == "" {
		return openedRead[T]{}, o.err
	}
	return o, nil
}

func (o openedRead[T]) settledBy(after bus.StreamInfo) error {
	if err := sameStore(o.before, after); err != nil {
		return err
	}
	if o.got.index.ID != "" {
		if err := indexBetween(o.before, o.got.index, after); err != nil {
			return err
		}
	}
	for _, index := range o.consulted {
		if err := indexBetween(o.before, index, after); err != nil {
			return err
		}
	}
	if o.got.last > after.State.LastSeq {
		return bus.ErrStreamWentBack
	}
	return nil
}

func settledRead[T any](ctx context.Context, s *Store, stream string, read func(api bus.JetStreamAPI, before bus.StreamInfo) (readFacts[T], error)) (T, bus.StreamInfo, error) {
	var zero T
	connection := s.connection()
	value, err := openRead(ctx, s, stream, read)
	if err != nil {
		return zero, bus.StreamInfo{}, err
	}
	after, err := s.stateAfter(ctx, stream)
	if err != nil {
		return zero, bus.StreamInfo{}, err
	}
	if err := value.settledBy(after); err != nil {
		return zero, after, err
	}
	if err := s.sameConnection(connection); err != nil {
		return zero, bus.StreamInfo{}, err
	}
	return value.got.value, after, value.err
}

func (s *Store) stateBefore(ctx context.Context, stream string) (bus.StreamInfo, error) {
	if stream == recordsStream {
		return s.beforeRecordsInfo(ctx)
	}
	return s.beforeInfo(ctx, stream)
}

func (s *Store) stateAfter(ctx context.Context, stream string) (bus.StreamInfo, error) {
	if stream == recordsStream {
		return s.recordsInfo(ctx)
	}
	return s.settledInfo(ctx, stream)
}

func indexBetween(before, index, after bus.StreamInfo) error {
	return errors.Join(sameStore(before, index), sameStore(index, after))
}
