package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
)

// KeptPosition is one kept message: its stream sequence and its stored time, which tells it from
// the message stored at that sequence after the stream lost its newest messages.
type KeptPosition struct {
	Sequence uint64
	Stored   time.Time
}

// KeptMessageAt reads the kept message at, and reports whether the stream still holds it.
func (c *Client) KeptMessageAt(ctx context.Context, at KeptPosition) (StoredMessage, bool, error) {
	if at.Sequence == 0 {
		return StoredMessage{}, false, nil
	}
	stored, err := c.NextStoredMessage(ctx, KeptTopicPrefix+">", at.Sequence)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return StoredMessage{}, false, nil
	}
	if err != nil {
		return StoredMessage{}, false, fmt.Errorf("read back the kept message at %d: %w", at.Sequence, err)
	}
	return stored, stored.Sequence == at.Sequence && stored.Time.Equal(at.Stored), nil
}

// KeptSearch is how far a search for the messages of one kept subject past After got: the stream
// holds none of them up to Last, the last kept message the search crossed.
type KeptSearch struct {
	After uint64
	Last  KeptPosition
}

// Next is the sequence the search goes on from.
func (s KeptSearch) Next() uint64 { return max(s.After, s.Last.Sequence) + 1 }

// ResumeKeptSearch is the search past after that goes on from where searched stopped. It starts at
// after where searched says nothing of the messages there: after lies before searched.After, or the
// stream no longer holds searched.Last, so other messages can stand at the sequences it crossed.
func (c *Client) ResumeKeptSearch(ctx context.Context, searched KeptSearch, after uint64) (KeptSearch, error) {
	search := KeptSearch{After: after}
	if after < searched.After || searched.Last.Sequence <= after {
		return search, nil
	}
	_, stands, err := c.KeptMessageAt(ctx, searched.Last)
	if err != nil {
		return KeptSearch{}, err
	}
	if stands {
		search.Last = searched.Last
	}
	return search, nil
}

// NextKeptMessage answers for subject, a subject or a pattern under KeptTopicPrefix, what
// NextStoredMessage answers from search.Next(), and how far the search got, with an error too.
//
// nats-server answers a search by subject under its stream's lock, which every publish waits for,
// and loads each block from the search's start to its match, however rare the subject. A search from
// the stream's start is no exception: the server's index can still name the block of a message on
// subject that has left. So this reads from one kept message of any subject to the next.
func (c *Client) NextKeptMessage(ctx context.Context, subject string, search KeptSearch) (StoredMessage, KeptSearch, error) {
	if role, _, ok := ParseKeptRoleSubject(subject); ok {
		ctx = WithStoredReadOwner(ctx, KeptRoleReadOwner, role)
	}
	newest, err := c.LastStoredMessage(ctx, subject)
	if err != nil {
		return StoredMessage{}, search, err
	}
	next := search.Next()
	if newest.Sequence < next {
		return StoredMessage{}, search, nats.ErrMsgNotFound
	}
	_, messages, err := c.subjectTotals(ctx, subject, 0)
	if err != nil {
		return StoredMessage{}, search, err
	}
	if messages == 1 {
		next = newest.Sequence
	}
	for {
		stored, err := c.NextStoredMessage(ctx, KeptTopicPrefix+">", next)
		if err != nil {
			return StoredMessage{}, search, err
		}
		if SubjectContains(subject, stored.Subject) {
			return stored, search, nil
		}
		search.Last = KeptPosition{Sequence: stored.Sequence, Stored: stored.Time}
		next = stored.Sequence + 1
	}
}
