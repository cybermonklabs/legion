package stores

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// PrivateProjects is one complete leader reading, including the writer's synced key. Each other key that holds a value is a
// private project, whatever its value says.
type PrivateProjects struct {
	Info     bus.StreamInfo
	Projects []string
	Synced   bus.StreamValue
}

// ErrPrivateProjectsUnsynced means that the private projects have no synced key, so their list may be short.
var ErrPrivateProjectsUnsynced = errors.New("stores: private projects have no synced key")

// ErrPrivateProjectsProvenance refuses completion or deletion without its stored conditional-write headers.
var ErrPrivateProjectsProvenance = errors.New("stores: private project completion or deletion has no valid conditional-write proof")

func privateProjectsProvenance(value bus.StreamValue) error {
	check := listenerwire.CheckOperatorEndKey
	if value.Marker {
		check = bus.CheckPrivateProjectsDeletion
	}
	if err := check(value.Header); err != nil {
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
					return readFacts[PrivateProjects]{}, fmt.Errorf("stores: the key %s of the private projects: %w", key, err)
				}
			}
			if value.Marker {
				continue
			}
			if key == bus.PrivateProjectsSyncedKey {
				facts.value.Synced = value
				continue
			}
			facts.value.Projects = append(facts.value.Projects, key)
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
