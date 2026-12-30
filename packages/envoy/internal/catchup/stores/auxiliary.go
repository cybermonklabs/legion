package stores

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/privacyentry"
	"github.com/sjawhar/envoy/listenerwire"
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

// PrivateProjects is one complete leader reading, including the writer's synced key. Channels has the Slack channels of
// each project, and nil for one whose channels nobody knows.
type PrivateProjects struct {
	Info     bus.StreamInfo
	Projects []string
	Channels map[string][]string
	Synced   bus.StreamValue
}

// ErrPrivateProjectsUnsynced means that the private projects have no synced key, so their list may be short.
var ErrPrivateProjectsUnsynced = errors.New("stores: private projects have no synced key")

// ErrPrivateProjectsProvenance refuses completion or deletion without its stored conditional-write headers.
var ErrPrivateProjectsProvenance = errors.New("stores: private project completion or deletion has no valid conditional-write proof")

func privateProjectsProvenance(value bus.StreamValue) error {
	if !value.Marker {
		if err := listenerwire.CheckOperatorEndKey(value.Header); err != nil {
			return fmt.Errorf("%w: %w", ErrPrivateProjectsProvenance, err)
		}
		return nil
	}
	const expected = "Nats-Expected-Last-Subject-Sequence"
	header, err := listenerwire.CheckStoredHeaderBlock(value.Header, []string{"KV-Operation", expected})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPrivateProjectsProvenance, err)
	}
	if len(header) != 2 || len(header["KV-Operation"]) != 1 || header["KV-Operation"][0] != "DEL" || len(header[expected]) != 1 {
		return ErrPrivateProjectsProvenance
	}
	if _, err := strconv.ParseUint(header[expected][0], 10, 62); err != nil {
		return fmt.Errorf("%w: %w", ErrPrivateProjectsProvenance, err)
	}
	return nil
}

// ReadPrivateProjects returns no partial list if any indexed key or the completion key is unreadable, or
// if an indexed key holds neither a value nor a deletion marker when it is read.
func (s *Store) ReadPrivateProjects(ctx context.Context) (PrivateProjects, error) {
	const stream = "KV_" + bus.PrivateProjectsBucket
	const prefix = "$KV." + bus.PrivateProjectsBucket + "."
	reading, after, err := settledRead(ctx, s, stream, func(api bus.JetStreamAPI, _ bus.StreamInfo) (readFacts[PrivateProjects], error) {
		subjects, indexed, err := bus.ListSubjectsInfo(ctx, api, stream, prefix+">")
		if err != nil {
			return readFacts[PrivateProjects]{}, err
		}
		facts := readFacts[PrivateProjects]{index: indexed}
		facts.value.Channels = make(map[string][]string, len(subjects))
		for _, subject := range subjects {
			key, ok := strings.CutPrefix(subject, prefix)
			if !ok {
				return readFacts[PrivateProjects]{}, fmt.Errorf("stores: private project index returned %q", subject)
			}
			value, err := bus.LastValue(ctx, api, stream, subject, "catchup")
			if err != nil {
				return readFacts[PrivateProjects]{}, err
			}
			if value.Seq == 0 {
				return readFacts[PrivateProjects]{}, fmt.Errorf("stores: the index of private projects lists %s, which holds neither a value nor a marker", subject)
			}
			facts.last = max(facts.last, value.Seq)
			if value.Marker || key == bus.PrivateProjectsSyncedKey {
				if err := privateProjectsProvenance(value); err != nil {
					return readFacts[PrivateProjects]{}, err
				}
			}
			if value.Marker {
				continue
			}
			if key == bus.PrivateProjectsSyncedKey {
				facts.value.Synced = value
				continue
			}
			entry, ok := privacyentry.Decode(value.Data)
			if !ok {
				return readFacts[PrivateProjects]{}, fmt.Errorf("stores: private project %s has an unknown value", key)
			}
			facts.value.Projects = append(facts.value.Projects, key)
			facts.value.Channels[key] = entry.SlackChannels
		}
		if facts.value.Synced.Seq == 0 {
			return readFacts[PrivateProjects]{}, ErrPrivateProjectsUnsynced
		}
		facts.value.Info = indexed
		return facts, nil
	})
	if err != nil {
		return PrivateProjects{}, err
	}
	if reading.Info.State.LastSeq != after.State.LastSeq {
		return PrivateProjects{}, errors.New("stores: private projects changed during the reading")
	}
	reading.Info = after
	return reading, nil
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
