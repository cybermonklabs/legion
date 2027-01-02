package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
)

type sessionStreamState struct {
	id                string
	created           time.Time
	firstSeq, lastSeq uint64
	numDeleted        uint64
	lastTime          time.Time
	messages, bytes   uint64
	copies            int
	epoch             int64
	at                time.Time
	stored            *storedTimes
}

func (s sessionStreamState) answer() NotificationStreamState {
	return NotificationStreamState{FirstSeq: s.firstSeq, LastSeq: s.lastSeq, Epoch: s.epoch, Now: s.at, Replicas: s.copies}
}

func (s sessionStreamState) streamID() (string, error) {
	if s.id == "" {
		return "", ErrNoStreamID
	}
	return s.id, nil
}

const sessionStreamReadWait = 5 * time.Second

const sessionStreamReadOverlap = 250 * time.Millisecond

// StreamPresenceWait is the longest that SessionConsumers.StreamPresence waits for the stream's state on a Client whose
// request wait is the default one.
const StreamPresenceWait = sessionStreamReadOverlap + sessionStreamReadWait

type streamRead struct {
	client *Client
	done   chan struct{}
	state  sessionStreamState
	err    error
}

func (s *SessionConsumers) streamState(ctx context.Context) (sessionStreamState, error) {
	return s.joinStreamRead().wait(ctx)
}

func (s *SessionConsumers) joinStreamRead() *streamRead {
	s.streamMu.Lock()
	read := s.streamNext
	if read == nil {
		read = &streamRead{client: s.client, done: make(chan struct{})}
		s.streamNext = read
	}
	start := !s.streamReading
	s.streamReading = true
	s.streamMu.Unlock()
	if start {
		go s.readStreamStates()
	}
	return read
}

func (r *streamRead) wait(ctx context.Context) (sessionStreamState, error) {
	select {
	case <-r.done:
		return r.state, r.err
	case <-ctx.Done():
		return sessionStreamState{}, namedOn(ctx, r.client.Connection(), ctx.Err())
	}
}

func (s *SessionConsumers) readStreamStates() {
	for {
		s.streamMu.Lock()
		read := s.streamNext
		s.streamNext = nil
		if read == nil {
			s.streamReading = false
			s.streamMu.Unlock()
			return
		}
		s.streamMu.Unlock()
		go s.sendStreamRead(read)
		overlap := s.client.overlapClock().NewTimer(sessionStreamReadOverlap)
		select {
		case <-read.done:
		case <-overlap.C():
		}
		overlap.Stop()
	}
}

func (s *SessionConsumers) sendStreamRead(read *streamRead) {
	ctx, cancel := clock.WithShownTimeout(s.client.ownClock(), context.Background(), s.client.streamReadWait())
	defer cancel()
	read.state, read.err = s.client.readStreamState(ctx)
	if read.err == nil {
		read.state = s.afterStreamReadForTest(read.state)
		read.state.stored = &storedTimes{}
	}
	close(read.done)
}

type storedTimes struct {
	mu    sync.Mutex
	reads map[uint64]*storedTime
}

type storedTime struct {
	done chan struct{}
	at   time.Time
	err  error
}

func (s *SessionConsumers) storedAt(times *storedTimes) func(context.Context, uint64) (time.Time, error) {
	return func(ctx context.Context, seq uint64) (time.Time, error) {
		times.mu.Lock()
		read, joined := times.reads[seq]
		if !joined {
			read = &storedTime{done: make(chan struct{})}
			if times.reads == nil {
				times.reads = map[uint64]*storedTime{}
			}
			times.reads[seq] = read
			go s.readStoredTime(read, seq)
		}
		times.mu.Unlock()
		select {
		case <-read.done:
			return read.at, read.err
		case <-ctx.Done():
			return time.Time{}, namedOn(ctx, s.client.Connection(), ctx.Err())
		}
	}
}

func (s *SessionConsumers) readStoredTime(read *storedTime, seq uint64) {
	ctx, cancel := clock.WithShownTimeout(s.client.ownClock(), context.Background(), s.client.streamReadWait())
	defer cancel()
	read.at, read.err = s.client.MessageStoredAt(ctx, seq)
	close(read.done)
}

func (c *Client) readStreamState(ctx context.Context) (sessionStreamState, error) {
	reply, err := c.requestConfirmed(ctx, "$JS.API.STREAM.INFO."+Stream, nil)
	if err != nil {
		return sessionStreamState{}, err
	}
	state, err := decodeStreamState(reply.Data)
	eventline.APIError("Client.readStreamState", "STREAM.INFO", err)
	if err == nil && state.id != "" {
		c.lastStreamID.Store(&state.id)
	}
	return state, err
}

func decodeStreamState(data []byte) (sessionStreamState, error) {
	var response struct {
		Created time.Time `json:"created"`
		At      time.Time `json:"ts"`
		Config  struct {
			Name     string            `json:"name"`
			Metadata map[string]string `json:"metadata"`
			Copies   int               `json:"num_replicas"`
		} `json:"config"`
		State struct {
			FirstSeq   uint64    `json:"first_seq"`
			LastSeq    uint64    `json:"last_seq"`
			NumDeleted uint64    `json:"num_deleted"`
			LastTime   time.Time `json:"last_ts"`
			Messages   uint64    `json:"messages"`
			Bytes      uint64    `json:"bytes"`
		} `json:"state"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return sessionStreamState{}, fmt.Errorf("bus: read the info of %s: %w", Stream, err)
	}
	if response.Error != nil {
		return sessionStreamState{}, fmt.Errorf("bus: read the info of %s: %w", Stream, response.Error)
	}
	if err := RefuseOtherStream(Stream, response.Config.Name); err != nil {
		return sessionStreamState{}, fmt.Errorf("bus: read the info of %s: %w", Stream, err)
	}
	return sessionStreamState{
		id:         response.Config.Metadata[StreamIDMetadataKey],
		created:    response.Created,
		firstSeq:   response.State.FirstSeq,
		lastSeq:    response.State.LastSeq,
		numDeleted: response.State.NumDeleted,
		lastTime:   response.State.LastTime,
		messages:   response.State.Messages,
		bytes:      response.State.Bytes,
		copies:     response.Config.Copies,
		epoch:      StreamEpoch(response.Created),
		at:         response.At,
	}, nil
}

// OnItsStream reads the stream once more for a start whose consumer the restart created, or kept and
// found made again by another process: the restart read the stream before that, and it can have been
// replaced meanwhile. A consumer is created by the stream's name, so it stands on the stream that is
// there, and the start takes that stream's facts. A stream that is newer than the consumer is not the
// consumer's, and a read that fails tells nothing, so both leave the start as it is.
//
// A created start is an UnconfirmedCreateError where one more restart serves the session better. Where
// the consumer starts past the end of another stream than it names, it passes over that stream's
// messages and has given none to anyone, and the next restart makes it again at the first of them.
// Where the start names no stream, or the stream has no identity, nothing says whose sequences the
// start holds.
func (c *Client) OnItsStream(ctx context.Context, start SessionConsumerStart) (SessionConsumerStart, error) {
	refused := func(cause error) (SessionConsumerStart, error) {
		return SessionConsumerStart{}, &UnconfirmedCreateError{Start: start, cause: cause}
	}
	switch {
	case !start.Created && !start.MadeAgain:
		return start, nil
	case start.Created && start.StreamID == "":
		return refused(fmt.Errorf("%w: it names none", ErrStreamUnconfirmed))
	}
	state, err := c.readStreamState(ctx)
	switch {
	case err != nil:
		return start, nil
	case start.Created && state.id == "":
		return refused(ErrNoStreamID)
	case state.id == "" || state.id == start.StreamID || !state.created.Before(start.CreatedAt):
		return start, nil
	case start.Created && start.StartSeq > state.lastSeq+1:
		return refused(fmt.Errorf("%w: it names %q, and the stream is %q", ErrStreamUnconfirmed, start.StreamID, state.id))
	}
	start.StreamID, start.FirstSeq, start.LastSeq = state.id, state.firstSeq, state.lastSeq
	start.Gap, start.readFloor, start.LostDelivered, start.HandedOut = start.StartSeq < state.firstSeq, start.AckFloor, 0, 0
	if start.Created {
		start.PriorDelivered, start.Position = start.AckFloor, SessionPosition{}
	} else {
		start.Position.StreamID = state.id
	}
	return start, nil
}

func (c *Client) StreamID(ctx context.Context) (string, error) {
	id, _, err := c.StreamIDAndLastSequence(ctx)
	return id, err
}

func (c *Client) StreamIDAndLastSequence(ctx context.Context) (string, uint64, error) {
	state, err := c.readStreamState(ctx)
	if err != nil {
		return "", 0, err
	}
	id, err := state.streamID()
	return id, state.lastSeq, err
}

// StreamEnd is the stream's identity (ErrNoStreamID for a stream that carries none), its first and
// last sequences and the last message's store time, from one stream info read.
func (c *Client) StreamEnd(ctx context.Context) (string, uint64, uint64, time.Time, error) {
	state, err := c.readStreamState(ctx)
	if err != nil {
		return "", 0, 0, time.Time{}, err
	}
	id, err := state.streamID()
	return id, state.firstSeq, state.lastSeq, state.lastTime, err
}

// LastReadStreamID returns the stream's id as this client last read it, and reads the stream only where it never has.
func (c *Client) LastReadStreamID(ctx context.Context) (string, error) {
	if id := c.lastStreamID.Load(); id != nil {
		return *id, nil
	}
	return c.StreamID(ctx)
}

func (c *Client) FirstStoredSequence(ctx context.Context) (uint64, error) {
	state, err := c.readStreamState(ctx)
	if err != nil {
		return 0, err
	}
	return state.firstSeq, nil
}
