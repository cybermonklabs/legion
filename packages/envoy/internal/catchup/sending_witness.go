package catchup

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func witnessMessageID(identity string, p uint64, connection string, attempt uint64) bus.PublicationID {
	return bus.PublicationID("catchup-witness:" + identity + ":" + strconv.FormatUint(p, 10) + ":" + connection + ":" + strconv.FormatUint(attempt, 10))
}

// A failed witness needs a fresh read and a new id: a duplicate acknowledgement proves nothing
// about a later attempt's read, even when both attempts read the same validation record. Each
// attempt runs only while the replica may store (mayStore), so one whose hub check came to refuse
// after the dial's check ends the dial.
func (c *sendingConn) witnessed(ctx context.Context) error {
	ctx, cancel := serviceboot.FromStop(ctx, c.done)
	defer cancel()
	for attempt := uint64(1); ; attempt++ {
		if !c.s.mayStore(ctx) {
			return bus.ErrConnectionEnded
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if c.closed.Load() || !c.client.Connected() {
			return bus.ErrConnectionEnded
		}
		if _, err := c.witnessAttempt(ctx, attempt); err == nil {
			return nil
		}
		if !c.s.mayStore(ctx) {
			return bus.ErrConnectionEnded
		}
		if !sendingPause(ctx, storeRetryWait, nil) {
			return ctx.Err()
		}
	}
}

// The read and conditional write use one pinned connection, so a drop cannot carry a prepared
// witness onto another storage connection. Copies are applied only after a new acknowledgement
// and another identity read: a restored stream can reuse the pass sequence under another identity.
func (c *sendingConn) witnessAttempt(ctx context.Context, attempt uint64) (event string, err error) {
	s := c.s
	parent := ctx
	defer func() {
		if err != nil && parent.Err() == nil {
			s.leaseEvent(event, c, err)
		}
	}()
	event = "witness_refused"
	pinned, err := s.pinned()
	if err != nil {
		return event, err
	}
	ctx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	walk, err := s.readPassCopies(ctx, pinned)
	if err != nil {
		return event, err
	}
	if err := witnessReadable(s.applied(), walk); err != nil {
		return "witness_mismatch", err
	}
	witness := listenerwire.CatchupWitness{
		StreamID: walk.identity, PassSeq: walk.newest.Newest,
		Connection: c.connection, Attempt: attempt,
	}
	body, err := listenerwire.EncodeCatchup(witness)
	if err != nil {
		return event, err
	}
	write := bus.SubjectWrite{Subject: native.CatchupWitnessSubject, Data: body}
	publication := witnessMessageID(witness.StreamID, witness.PassSeq, witness.Connection, witness.Attempt)
	var ack bus.StoredAck
	var sent, acknowledged time.Time
	store := func(ctx context.Context, expected uint64) (uint64, error) {
		if expected != witness.PassSeq {
			return 0, fmt.Errorf("the guard found a marker at %d on %s, which names no copy", expected, native.ControlPassSubject)
		}
		if err := s.hooks.conditional(ctx, writeKindAt(witness.PassSeq, kindWitness, kindSendWitness), native.CatchupWitnessSubject, expected); err != nil {
			return 0, err
		}
		sent = s.now()
		ack, err = pinned.PublishIfLastSubjectSequenceWithID(ctx, native.ControlStream, write, native.ControlPassSubject, expected, publication)
		acknowledged = s.now()
		return ack.Sequence, err
	}
	if witness.PassSeq == 0 {
		_, err = s.createIfAbsent(ctx, pinned, native.ControlStream, native.ControlPassSubject, kindWitness, store)
	} else {
		_, err = store(ctx, witness.PassSeq)
	}
	if err != nil {
		switch {
		case errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrSubjectExists):
			return "witness_mismatch", err
		case errors.Is(err, bus.ErrStreamFull), errors.Is(err, bus.ErrBucketFull), errors.Is(err, bus.ErrStreamRefused):
			return "store_refused", err
		default:
			return event, err
		}
	}
	if ack.Duplicate || ack.Sequence == 0 {
		return event, errors.New("the stream answered the witness as a duplicate, which proves nothing of this read")
	}
	after, err := s.readPassStream(ctx, pinned, native.ControlStream)
	if err != nil {
		return event, err
	}
	if after.identity != walk.identity {
		return "witness_mismatch", errPassIdentityChanged
	}
	if _, err := s.applyPasses(ctx, pinned, walk.stream, walk.from, walk.chain, walk.arrivals); err != nil {
		return event, err
	}
	view := s.applied()
	if view.Identity != walk.identity && walk.newest.Seq != 0 || view.Identity == walk.identity && view.Seq < walk.newest.Seq {
		return "witness_mismatch", fmt.Errorf("the walk did not apply every copy up to the witnessed copy %d: the replica's applied copy is %d of %s", walk.newest.Seq, view.Seq, view.Identity)
	}
	c.witness = storedWitness{conn: pinned, seq: ack.Sequence, sent: sent, acknowledged: acknowledged}
	return "", nil
}

type storedWitness struct {
	conn               *bus.Client
	seq                uint64
	sent, acknowledged time.Time
}

func (c *sendingConn) readClockOffset(ctx context.Context) {
	ctx, stop := serviceboot.FromStop(ctx, c.done)
	defer stop()
	read, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	if err := c.s.observeWitness(read, c.witness.conn, c.witness.seq, c.witness.sent, c.witness.acknowledged); err != nil && ctx.Err() == nil {
		c.s.logger.Warn("catch-up could not read its acknowledged witness for the clock offset", "connection", c.connection, "seq", c.witness.seq, "error", err)
	}
}

func witnessReadable(view passView, walk copyWalk) error {
	if walk.newest.Newest != 0 && walk.newest.Seq == 0 {
		return fmt.Errorf("the newest message %d of %s resolves to no copy", walk.newest.Newest, native.ControlPassSubject)
	}
	if view.Identity == walk.identity && view.Seq > walk.newest.Seq {
		return fmt.Errorf("the newest message of %s resolves to the copy %d, below the applied copy %d", native.ControlPassSubject, walk.newest.Seq, view.Seq)
	}
	return nil
}
