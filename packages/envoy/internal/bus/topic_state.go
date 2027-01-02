package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// TopicState is what a stream's leader says at one moment of a topic and of the numbers that hold nothing.
type TopicState struct {
	FirstSeq, LastSeq uint64
	// Messages is how many messages the leader's index has on the topic, those that it cannot read included.
	Messages uint64
	// Partial means that Messages is too low, since the topic has more subjects than the server names in one answer.
	Partial bool
	// Missing are the numbers between FirstSeq and LastSeq without an entry, in order. A damaged entry stands among
	// them only once the leader has built its index anew.
	Missing []uint64
}

// Holds reports whether the leader has an entry at seq.
func (s TopicState) Holds(seq uint64) bool {
	_, missing := slices.BinarySearch(s.Missing, seq)
	return s.FirstSeq <= seq && seq <= s.LastSeq && !missing
}

// ReadTopicState reads the state of topic from the leader of stream. Without a topic it counts no messages.
func ReadTopicState(ctx context.Context, api JetStreamAPI, stream, topic string) (TopicState, error) {
	info, err := leaderInfo(ctx, api, stream, struct {
		DeletedDetails bool   `json:"deleted_details"`
		SubjectsFilter string `json:"subjects_filter,omitempty"`
	}{true, topic})
	if err != nil {
		return TopicState{}, fmt.Errorf("bus: read stream %s's state of %q: %w", stream, topic, err)
	}
	state := TopicState{
		FirstSeq: info.State.FirstSeq, LastSeq: info.State.LastSeq, Missing: info.State.Deleted,
		Partial: info.Total > len(info.State.Subjects),
	}
	for _, messages := range info.State.Subjects {
		state.Messages += messages
	}
	return state, nil
}

// FirstValueSince reads the first message that the leader of stream stored at since or later. It answers ErrNoMessage
// where the leader finds none, which proves nothing: it steps over a message that it cannot read. A message with a
// broken header comes together with ErrBrokenHeader.
func FirstValueSince(ctx context.Context, api JetStreamAPI, stream string, since time.Time) (StreamValue, error) {
	stored, _, err := storedValue(ctx, api, stream, struct {
		StartTime time.Time `json:"start_time"`
	}{since})
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return StreamValue{}, fmt.Errorf("%w: stream %s, since %s", ErrNoMessage, stream, since)
	}
	if err != nil {
		return stored, fmt.Errorf("bus: read stream %s's first message since %s: %w", stream, since, err)
	}
	return stored, nil
}

// NothingStored reports whether err is the leader's answer that a number has no message to give: it was deleted, it has
// expired or it is damaged. One such answer proves nothing, as ErrNoMessage says.
func NothingStored(err error) bool {
	const generalError = jetstream.ErrorCode(10051)
	var refused *jetstream.APIError
	return errors.Is(err, ErrNoMessage) ||
		errors.As(err, &refused) && refused.ErrorCode == generalError && strings.HasPrefix(refused.Description, "malformed or corrupt message")
}
