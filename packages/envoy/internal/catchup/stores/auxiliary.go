package stores

import (
	"context"
	"errors"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// BucketReading retains a key's exact value under leader-confirmed identity and bounds.
type BucketReading struct {
	Key   string
	Value bus.StreamValue
	Info  bus.StreamInfo
}

func (s *Store) readBucket(ctx context.Context, bucket, key string) (BucketReading, error) {
	if err := concreteKey(key); err != nil {
		return BucketReading{}, err
	}
	reading, err := s.readNewest(ctx, "KV_"+bucket, "$KV."+bucket+"."+key)
	return BucketReading{Key: key, Value: reading.Value, Info: reading.Info}, err
}

// ReadTransfer reuses the move tool's key and codec rather than interpreting a missing move as open.
func (s *Store) ReadTransfer(ctx context.Context, session string) (BucketReading, native.Transfer, error) {
	key, err := native.TransferKey(session)
	if err != nil {
		return BucketReading{}, native.Transfer{}, err
	}
	reading, err := s.readBucket(ctx, native.TransfersBucket, key)
	if err != nil || reading.Value.Data == nil {
		return reading, native.Transfer{}, err
	}
	value, err := native.DecodeTransfer(reading.Value.Data)
	if err == nil && value.SessionID != session {
		return reading, native.Transfer{}, errors.New("stores: the transfer belongs to another session")
	}
	return reading, value, err
}

// ReadFanoutInfo reads the identity and bounds of fan-out's bucket at its leader. A bucket that names
// no identity is an error: it tells the caller nothing, and is no new store that calls for a gap.
func (s *Store) ReadFanoutInfo(ctx context.Context) (bus.StreamInfo, error) {
	connection := s.connection()
	info, err := s.afterInfo(ctx, "KV_"+native.FanoutBucket)
	if changed := s.sameConnection(connection); changed != nil {
		return bus.StreamInfo{}, changed
	}
	return info, err
}

// ReadFanoutAnswer reads fan-out's response to an owner's stopped-agent mark.
func (s *Store) ReadFanoutAnswer(ctx context.Context, owner, session string) (BucketReading, native.Answer, error) {
	key, err := native.MailKey(owner, session)
	return readFanoutValue(ctx, s, key, err, native.DecodeAnswer)
}

// ReadFanoutProjects retains the mark identity beside the projects fan-out observed.
func (s *Store) ReadFanoutProjects(ctx context.Context, owner, session string) (BucketReading, native.Projects, error) {
	key, err := native.ProjectsKey(owner, session)
	return readFanoutValue(ctx, s, key, err, native.DecodeProjects)
}

// RecordKeys lists one named kind from the leader's index, never from a watcher cache.
func (s *Store) RecordKeys(ctx context.Context, kind string) ([]string, error) {
	if _, known := recordKinds[kind]; !known {
		return nil, errors.New("stores: unknown session record kind")
	}
	subjects, _, err := settledRead(ctx, s, recordsStream, func(api bus.JetStreamAPI, _ bus.StreamInfo) (readFacts[[]string], error) {
		subjects, indexed, err := bus.ListSubjectsInfo(ctx, api, recordsStream, recordsSubject+kind+".*")
		return readFacts[[]string]{value: subjects, index: indexed}, err
	})
	if err != nil {
		return nil, err
	}
	for i, subject := range subjects {
		subjects[i] = strings.TrimPrefix(subject, recordsSubject)
	}
	return subjects, nil
}
