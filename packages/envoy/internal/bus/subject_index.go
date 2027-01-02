package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// SubjectIndex is one whole answer of a stream's leader about the subjects under one filter: which of them hold a
// message, in which store, and up to which number. A deleted key holds its marker.
type SubjectIndex struct {
	Info StreamInfo

	filter string
	listed []string
}

// ReadSubjectIndex asks the leader of stream which subjects under filter hold a message. Like ReadSubject it asks at
// most four times until the answer is the leader's, and gives the answer to Indexed. Pages that do not fit together
// are an error, so that no part counts as the whole.
func ReadSubjectIndex(ctx context.Context, api JetStreamAPI, stream, filter string) (SubjectIndex, error) {
	for range leaderRequests {
		listed, info, err := ListSubjectsInfo(ctx, api, stream, filter)
		if errors.Is(err, ErrNotFromLeader) || errors.Is(err, ErrOtherAnswer) {
			continue
		}
		if err != nil {
			return SubjectIndex{}, err
		}
		if api.Indexed != nil {
			api.Indexed(info)
		}
		return SubjectIndex{Info: info, filter: filter, listed: listed}, nil
	}
	return SubjectIndex{}, fmt.Errorf("bus: stream %s, subjects %s: %w", stream, filter, ErrNoLeaderAnswer)
}

// Lacks reports whether the answer proves that subject held nothing, not even a marker. That may stand for the guard's
// ReadSubject before one first write at expected last subject sequence 0: the stream refuses the write where the
// subject was written since, also where its leader cannot read what was. The zero SubjectIndex proves nothing.
func (i SubjectIndex) Lacks(subject string) bool {
	return TokensContain(strings.Split(i.filter, "."), strings.Split(subject, ".")) && !slices.Contains(i.listed, subject)
}

// FindLastValue is LastValue without the leader's index: where the leader returns no message it answers ErrNoMessage,
// which proves nothing.
func FindLastValue(ctx context.Context, api JetStreamAPI, stream, subject string) (StreamValue, error) {
	stored, err := lastStored(ctx, api, stream, subject)
	if LeaderReturnedNoMessage(err) {
		return StreamValue{}, fmt.Errorf("%w: stream %s, %s", ErrNoMessage, stream, subject)
	}
	return stored, err
}
