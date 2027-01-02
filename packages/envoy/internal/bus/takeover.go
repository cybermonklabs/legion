package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const TakeoverSubjectPrefix = NotificationTopicPrefix + "envoy.takeover."

func TakeoverSubject(role, previous, attempt string) string {
	return TakeoverSubjectPrefix + role + "." + previous + "." + attempt
}

const handoverAttemptPrefix = "handover-"

func HandoverSubject(role, previous, successor string) string {
	return TakeoverSubject(role, previous, handoverAttemptPrefix+successor)
}

func handoverOf(subject string) (role, previous, successor string, ok bool) {
	rest, found := strings.CutPrefix(subject, TakeoverSubjectPrefix)
	last := strings.LastIndexByte(rest, '.')
	if !found || last < 0 {
		return "", "", "", false
	}
	successor, named := strings.CutPrefix(rest[last+1:], handoverAttemptPrefix)
	rest = rest[:last]
	before := strings.LastIndexByte(rest, '.')
	if !named || successor == "" || before <= 0 || before == len(rest)-1 {
		return "", "", "", false
	}
	return rest[:before], rest[before+1:], successor, true
}

type TakeoverRecord struct {
	Role         string `json:"role"`
	Previous     string `json:"previous"`
	ClaimedAt    int64  `json:"claimed_at"`
	Next         uint64 `json:"next,omitempty"`
	FloorMissed  bool   `json:"floor_missed,omitempty"`
	Finished     bool   `json:"finished,omitempty"`
	HolderSeenAt int64  `json:"holder_seen_at,omitempty"`
}

func takeoverBody(subject string, record TakeoverRecord) ([]byte, error) {
	if _, _, _, handover := handoverOf(subject); handover {
		record.Role, record.Previous = "", ""
	}
	return json.Marshal(record)
}

func (c *Client) WriteTakeoverRecord(ctx context.Context, subject string, record TakeoverRecord) error {
	data, err := takeoverBody(subject, record)
	if err != nil {
		return err
	}
	_, err = c.publishStoredRaw(ctx, subject, data, expectLastSubjectSequence(0))
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrUnacknowledged) && c.heldTakeoverClaim(ctx, subject, record) {
		return nil
	}
	return fmt.Errorf("bus: write the takeover record %s: %w", subject, err)
}

func (c *Client) heldTakeoverClaim(ctx context.Context, subject string, record TakeoverRecord) bool {
	stored, err := c.LastStoredMessage(ctx, subject)
	if err != nil {
		return false
	}
	var held TakeoverRecord
	if err := json.Unmarshal(stored.Data, &held); err != nil {
		return false
	}
	return held.Role == record.Role && held.Previous == record.Previous && held.ClaimedAt == record.ClaimedAt
}

// FirstStoredMessageSince reads the first message on subject stored at or after since, by
// NextStoredMessage's rule: it answers nats.ErrMsgNotFound only where the newest message the
// stream's leader lists on subject was stored before since, or it lists none. It passes by each
// message from before since that it is given: a server can give one request the answer of another,
// and a new leader whose clock is behind stores a message at an earlier time than the one before it.
func (c *Client) FirstStoredMessageSince(ctx context.Context, subject string, since time.Time) (StoredMessage, error) {
	stored, err := c.storedPastMiss(ctx, storedRead{subject: subject, read: "since", since: since}, func() (StoredMessage, error) {
		return c.storedMessage(ctx, struct {
			StartTime time.Time `json:"start_time"`
			NextFor   string    `json:"next_by_subj"`
		}{StartTime: since.UTC(), NextFor: subject}, searchReadTry)
	}, func(end storedEnd) bool { return end.seq != 0 && !end.time.Before(since) })
	for err == nil && stored.Time.Before(since) {
		stored, err = c.NextStoredMessage(ctx, subject, stored.Sequence+1)
	}
	return stored, err
}
