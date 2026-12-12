package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
)

// CIRevisionsEnv is the setting that turns on the publishing of each head's CI evidence revisions
// (R8, D4). On, the revision loop sends each revision a head owes on the revisions stream, and a head
// is activated at its own first frozen send in the current epoch. Off, the loop keeps the owed
// revisions and their counts and sends nothing, and each head's later changes join its eligible
// unsent revision (D3). Unset is off. The listener reads it at its start only, beside
// ENVOY_CI_VERIFY, so a change of it is a restart, which keeps every owed revision.
const CIRevisionsEnv = "ENVOY_CI_REVISIONS"

// The values of the setting, as the publishing state (publishingState.Setting) and each head
// transition (headLedger.Setting) record them.
const (
	settingOn  = "on"
	settingOff = "off"
)

// CIRevisionsSetting reads CIRevisionsEnv's value: "on" or "off", and off when unset. Anything else
// refuses the start, naming the variable, as ENVOY_CI_VERIFY's setting does: a misspelt value would
// otherwise turn publishing off without a word.
func CIRevisionsSetting(value string) (bool, error) {
	switch value {
	case "", settingOff:
		return false, nil
	case settingOn:
		return true, nil
	}
	return false, fmt.Errorf("%s=%q: the setting is on or off", CIRevisionsEnv, value)
}

// LogCIRevisionsSetting logs the listener's start line of the setting (D11): "ci revisions setting",
// with its value, on or off.
func LogCIRevisionsSetting(logger *logging.Logger, on bool) {
	logger.Slog().Info("ci revisions setting", "value", settingWord(on))
}

// settingWord is the setting's value as the publishing state records it.
func settingWord(on bool) string {
	if on {
		return settingOn
	}
	return settingOff
}

// publishingSubject is the publishing state's subject in the evidence bucket's stream.
const publishingSubject = "$KV." + cievidence.EvidenceBucketName + "." + publishingKey

// readPublishing is the publishing state as the evidence bucket's stream leader holds it. The head
// fence reads it inside each head snapshot, after the head's values (readHead, D3). Where none is
// stored, it answers the zero state, whose setting is off and whose epoch is 0.
func (s *Store) readPublishing(ctx context.Context) (publishingState, error) {
	msg, ok, err := s.lastOnLeader(ctx, publishingSubject)
	if err != nil {
		return publishingState{}, err
	}
	var state publishingState
	if ok && len(msg.Data) > 0 {
		if err := json.Unmarshal(msg.Data, &state); err != nil || state.Kind != publishingKind {
			return publishingState{}, fmt.Errorf("cistore: invalid publishing state at %s", msg.Subject)
		}
	}
	if s.publishingHook != nil {
		state = s.publishingHook(state)
	}
	return state, nil
}

// recordSetting records on, the setting the process started with, in the publishing state at the
// start of its revision loop (D3, D4, D15). It writes by a compare-and-swap of the publishing key and
// answers the state as it stands after.
//
// Turning the setting on starts a new epoch, in which no head is activated until its own first frozen
// send. It also clears the eligibility boundary, which the stream's first acknowledgement in the new
// epoch sets (markPublishing). Turning the setting off keeps the epoch and the boundary. A start with
// the setting the state already holds writes nothing, so a restart keeps the epoch, each head's
// activation and the boundary.
//
// A new epoch is above the one before and at least the store's time in Unix microseconds, as a head's
// sequence is (headSnapshot.nextSeq). So a state that the bucket's age removed and a start made again
// starts no epoch below one that a head's state still names. A write that another start's write beat
// reads the state again, until ctx ends. Each write is sent under ctx (bus.KeyValue.CreateWithin and
// UpdateWithin).
func (s *Store) recordSetting(ctx context.Context, on bool) (publishingState, error) {
	kv := s.evidence
	setting := settingWord(on)
	for ctx.Err() == nil {
		var state publishingState
		var revision uint64
		entry, err := kv.GetFromLeader(ctx, publishingKey)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound), errors.Is(err, jetstream.ErrKeyNotFound):
		case err != nil:
			return publishingState{}, fmt.Errorf("cistore: read the publishing state: %w", err)
		default:
			if err := json.Unmarshal(entry.Value(), &state); err != nil || state.Kind != publishingKind {
				return publishingState{}, fmt.Errorf("cistore: invalid publishing state at revision %d", entry.Revision())
			}
			revision = entry.Revision()
		}
		if revision != 0 && state.Setting == setting && state.Epoch != 0 {
			return state, nil
		}
		next := state
		next.Kind, next.Setting = publishingKind, setting
		if on || next.Epoch == 0 {
			next.Epoch = max(state.Epoch+1, uint64(max(s.clock.Now().UnixMicro(), 0)))
		}
		if on {
			next.EligibleFrom, next.RefusingSince = time.Time{}, time.Time{}
		}
		data, err := json.Marshal(next)
		if err != nil {
			return publishingState{}, err
		}
		if revision == 0 {
			_, err = kv.CreateWithin(ctx, publishingKey, data)
		} else {
			_, err = kv.UpdateWithin(ctx, publishingKey, data, revision)
		}
		if err == nil {
			s.logger.Slog().Info("ci revisions setting recorded", "setting", next.Setting, "epoch", next.Epoch, "new_epoch", next.Epoch != state.Epoch)
			return next, nil
		}
		if !bus.IsCASConflict(err) && !errors.Is(err, nats.ErrKeyExists) {
			return publishingState{}, fmt.Errorf("cistore: write the publishing state: %w", err)
		}
	}
	return publishingState{}, fmt.Errorf("cistore: record the publishing state: %w", ctx.Err())
}
