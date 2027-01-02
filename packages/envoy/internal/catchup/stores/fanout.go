package stores

import (
	"context"
	"errors"
	"strings"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func readFanoutValue[T any](ctx context.Context, s *Store, key string, keyErr error, decode func([]byte) (T, error)) (BucketReading, T, error) {
	var zero T
	if keyErr != nil {
		return BucketReading{}, zero, keyErr
	}
	reading, err := s.readBucket(ctx, native.FanoutBucket, key)
	if err != nil || reading.Value.Data == nil {
		return reading, zero, err
	}
	value, err := decode(reading.Value.Data)
	return reading, value, err
}

// ReadFanoutRow reads the session's row in its fixed slice without interpreting its list numbers.
func (s *Store) ReadFanoutRow(ctx context.Context, session string) (BucketReading, native.FanoutRow, error) {
	if !validSession(session) {
		return BucketReading{}, native.FanoutRow{}, errors.New("stores: fanout row needs an admitted session id")
	}
	key, err := native.FanoutRowKey(topology.FanoutSliceOf(session), session)
	return readFanoutValue(ctx, s, key, err, native.DecodeFanoutRow)
}

const fanoutKeys = "$KV." + native.FanoutBucket + "."

func sharedByCalls(subject string) bool {
	return strings.HasPrefix(subject, fanoutKeys+"loss.") || strings.HasPrefix(subject, fanoutKeys+"place.")
}

// ReadFanoutPlace retains the log and mailbox positions as separate stored facts. The calls of one kind that ask at one
// time share a reading, which began after each of them had asked.
func (s *Store) ReadFanoutPlace(ctx context.Context, slice int) (BucketReading, native.FanoutPlace, error) {
	key, err := native.FanoutPlaceKey(slice)
	return readFanoutValue(ctx, s, key, err, native.DecodeFanoutPlace)
}

// ReadFanoutOwner reads the process that owns one slice, without deciding its liveness.
func (s *Store) ReadFanoutOwner(ctx context.Context, slice int) (BucketReading, native.FanoutOwner, error) {
	key, err := native.FanoutOwnerKey(slice)
	return readFanoutValue(ctx, s, key, err, native.DecodeFanoutOwner)
}

// ReadFanoutBehind reads why the session's copies wait in its fixed slice.
func (s *Store) ReadFanoutBehind(ctx context.Context, session string) (BucketReading, native.FanoutBehind, error) {
	if !validSession(session) {
		return BucketReading{}, native.FanoutBehind{}, errors.New("stores: fanout behind needs an admitted session id")
	}
	key, err := native.FanoutBehindKey(topology.FanoutSliceOf(session), session)
	return readFanoutValue(ctx, s, key, err, native.DecodeFanoutBehind)
}

// ReadFanoutSign reads one slice's comparison sign with its log and bucket identities.
func (s *Store) ReadFanoutSign(ctx context.Context, slice int) (BucketReading, native.FanoutSign, error) {
	key, err := native.FanoutSignKey(slice)
	return readFanoutValue(ctx, s, key, err, native.DecodeFanoutSign)
}

// ReadFanoutLoss returns the loss chain and recovery cut of the log or mailboxes unchanged. Its reading is shared as that
// of ReadFanoutPlace.
func (s *Store) ReadFanoutLoss(ctx context.Context, store string) (BucketReading, native.FanoutLoss, error) {
	key, err := native.FanoutLossKey(store)
	return readFanoutValue(ctx, s, key, err, native.DecodeFanoutLoss)
}
