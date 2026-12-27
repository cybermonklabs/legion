package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/streamfloor"
)

// ErrBelowFloor is a stored-message read by subject that NextStoredMessageAbove refused unsent
// (BelowFloorError).
var ErrBelowFloor = errors.New("bus: a stored-message read by subject would start below the read floor")

// BelowFloorError refuses a read of Subject by subject from Start, which lies above Floor's first
// sequence and below the floor (streamfloor.Floor.Admits): the caller decides what the stretch
// below the floor becomes.
type BelowFloorError struct {
	Subject string
	Start   uint64
	Floor   streamfloor.Floor
}

func (e *BelowFloorError) Error() string {
	return fmt.Sprintf("bus: a read of %s by subject from %d would start below the read floor %d, above the stream's first sequence %d", e.Subject, e.Start, e.Floor.Seq, e.Floor.First)
}

func (e *BelowFloorError) Is(target error) bool { return target == ErrBelowFloor }

// NextStoredMessageAbove is the first message the notification stream holds on subject at or after
// start. The server walks blocks from start under the stream's read lock, so a start floor
// does not admit returns *BelowFloorError without sending a request. On a miss, the read checks
// the leader's subject index. If it still lists a match after one retry, the read returns
// ErrUnreadableSubject.
func (c *Client) NextStoredMessageAbove(ctx context.Context, floor streamfloor.Floor, subject string, start uint64) (StoredMessage, error) {
	if !floor.Admits(start) {
		return StoredMessage{}, &BelowFloorError{Subject: subject, Start: start, Floor: floor}
	}
	return c.storedPastMiss(ctx, storedRead{subject: subject, read: "next", from: start}, func() (StoredMessage, error) {
		return c.storedMessage(ctx, struct {
			Seq     uint64 `json:"seq"`
			NextFor string `json:"next_by_subj"`
		}{Seq: start, NextFor: subject})
	}, func(end storedEnd) bool { return end.seq != 0 && end.seq >= start })
}

// SequenceAt is the sequence and store time of the first message the notification stream stored
// at or after t, nats.ErrMsgNotFound when it stored none since. The read names no subject, so the
// server finds it by each block's time range and loads one block.
func (c *Client) SequenceAt(ctx context.Context, t time.Time) (uint64, time.Time, error) {
	type sequenceAndTime struct {
		Sequence uint64    `json:"seq"`
		Time     time.Time `json:"time"`
	}
	found, err := requestStoredMessage[sequenceAndTime](ctx, c, struct {
		StartTime time.Time `json:"start_time"`
		NoHeader  bool      `json:"no_hdr"`
	}{StartTime: t.UTC(), NoHeader: true})
	if err != nil {
		return 0, time.Time{}, err
	}
	return found.Sequence, found.Time, nil
}

// ReadFloorNow reads the notification stream's read floor within bounds (streamfloor.Default when
// zero) and keeps it for CachedReadFloor.
func (c *Client) ReadFloorNow(ctx context.Context, bounds streamfloor.Bounds) (streamfloor.Floor, error) {
	return c.readFloors.Fresh(ctx, floorReads{c}, bounds, time.Now())
}

// CachedReadFloor is the read floor within bounds that this client read within streamfloor.Reuse,
// or one ReadFloorNow reads.
func (c *Client) CachedReadFloor(ctx context.Context, bounds streamfloor.Bounds) (streamfloor.Floor, error) {
	return c.readFloors.Floor(ctx, floorReads{c}, bounds, time.Now())
}

type floorReads struct{ c *Client }

// FloorReader reads the notification stream's floor for a streamfloor.Cache of the caller's own.
func (c *Client) FloorReader() streamfloor.Reader { return floorReads{c} }

func (r floorReads) State(ctx context.Context) (streamfloor.State, error) {
	state, err := r.c.readStreamState(ctx)
	if err != nil {
		return streamfloor.State{}, err
	}
	return streamfloor.State{Stream: state.id, First: state.firstSeq, Last: state.lastSeq, LastTime: state.lastTime,
		Messages: state.messages, Bytes: state.bytes}, nil
}

func (r floorReads) SequenceAt(ctx context.Context, t time.Time) (uint64, time.Time, bool, error) {
	seq, at, err := r.c.SequenceAt(ctx, t)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return 0, time.Time{}, false, nil
	}
	return seq, at, err == nil, err
}

func (r floorReads) TimeAt(ctx context.Context, seq uint64) (time.Time, bool, error) {
	type sequenceAndTime struct {
		Sequence uint64    `json:"seq"`
		Time     time.Time `json:"time"`
	}
	stored, err := requestStoredMessage[sequenceAndTime](ctx, r.c, struct {
		Seq      uint64 `json:"seq"`
		NoHeader bool   `json:"no_hdr"`
	}{Seq: seq, NoHeader: true})
	if errors.Is(err, nats.ErrMsgNotFound) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	if stored.Sequence != seq {
		return time.Time{}, false, fmt.Errorf("bus: the stored-message answer from %s for sequence %d names sequence %d", Stream, seq, stored.Sequence)
	}
	return stored.Time, true, nil
}
