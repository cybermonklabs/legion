package bus

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nats-io/nats.go"
)

// NextKeptMessage answers what NextStoredMessage answers for subject, a subject or a pattern under
// KeptTopicPrefix, and the sequence a later call can go on from: between seq and that sequence the
// stream holds no message on subject. With an error, it is how far the call got.
//
// nats-server answers a search by subject under its stream's lock, which every publish waits for,
// and loads each block from the search's start to its match, however rare the subject. So this
// reads from one kept message of any subject to the next. It searches by subject only from the
// stream's first sequence or before, where the server starts at the subject's first block by its
// index, and at subject's newest message.
func (c *Client) NextKeptMessage(ctx context.Context, subject string, seq uint64) (StoredMessage, uint64, error) {
	if role, _, ok := ParseKeptRoleSubject(subject); ok {
		ctx = WithStoredReadOwner(ctx, KeptRoleReadOwner, role)
	}
	newest, err := c.LastStoredMessage(ctx, subject)
	if err != nil {
		return StoredMessage{}, seq, err
	}
	if newest.Sequence < seq {
		return StoredMessage{}, seq, nats.ErrMsgNotFound
	}
	first, messages, err := c.firstSequenceAndMessagesOn(ctx, subject)
	if err != nil {
		return StoredMessage{}, seq, err
	}
	next := seq
	if messages <= 1 {
		next = newest.Sequence
	}
	for next > first && next < newest.Sequence {
		stored, err := c.nextStored(ctx, KeptTopicPrefix+">", next, leaderReadTry)
		if err != nil {
			return StoredMessage{}, next, err
		}
		if SubjectContains(subject, stored.Subject) {
			return stored, stored.Sequence, nil
		}
		next = stored.Sequence + 1
	}
	next = min(next, newest.Sequence)
	stored, err := c.nextStored(ctx, subject, next, leaderReadTry)
	if err != nil {
		return StoredMessage{}, next, err
	}
	return stored, stored.Sequence, nil
}

func (c *Client) firstSequenceAndMessagesOn(ctx context.Context, subject string) (first, messages uint64, err error) {
	data, err := json.Marshal(nats.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		return 0, 0, err
	}
	reply, err := c.requestRead(ctx, streamInfoSubject, data, leaderReadTry)
	if err != nil {
		return 0, 0, err
	}
	var info struct {
		State struct {
			First    uint64            `json:"first_seq"`
			Subjects map[string]uint64 `json:"subjects"`
		} `json:"state"`
		Error *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &info); err != nil {
		return 0, 0, fmt.Errorf("bus: read the info of %s for %s: %w", Stream, subject, err)
	}
	if info.Error != nil {
		return 0, 0, fmt.Errorf("bus: read the info of %s for %s: %w", Stream, subject, info.Error)
	}
	for _, on := range info.State.Subjects {
		messages += on
	}
	return info.State.First, messages, nil
}
