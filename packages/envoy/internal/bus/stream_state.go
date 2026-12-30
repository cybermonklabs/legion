package bus

import (
	"context"
	"encoding/json"
	"fmt"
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
		read.state = s.trailed(read.state)
	}
	close(read.done)
}

func (s *SessionConsumers) trailed(state sessionStreamState) sessionStreamState {
	s.streamMu.Lock()
	until, by := s.trailUntil, s.trailBy
	s.streamMu.Unlock()
	if until.IsZero() || !s.client.ownClock().Now().Before(until) {
		return state
	}
	state.lastSeq -= min(by, state.lastSeq)
	return state
}

func (c *Client) readStreamState(ctx context.Context) (sessionStreamState, error) {
	reply, err := c.requestConfirmed(ctx, "$JS.API.STREAM.INFO."+Stream, nil)
	if err != nil {
		return sessionStreamState{}, err
	}
	state, err := decodeStreamState(reply.Data)
	eventline.APIError("Client.readStreamState", "STREAM.INFO", err)
	return state, err
}

func decodeStreamState(data []byte) (sessionStreamState, error) {
	var response struct {
		Created time.Time `json:"created"`
		Config  struct {
			Metadata map[string]string `json:"metadata"`
		} `json:"config"`
		State struct {
			FirstSeq   uint64 `json:"first_seq"`
			LastSeq    uint64 `json:"last_seq"`
			NumDeleted uint64 `json:"num_deleted"`
		} `json:"state"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return sessionStreamState{}, fmt.Errorf("bus: read the info of %s: %w", Stream, err)
	}
	if response.Error != nil {
		return sessionStreamState{}, fmt.Errorf("bus: read the info of %s: %w", Stream, response.Error)
	}
	return sessionStreamState{
		id:         response.Config.Metadata[StreamIDMetadataKey],
		created:    response.Created,
		firstSeq:   response.State.FirstSeq,
		lastSeq:    response.State.LastSeq,
		numDeleted: response.State.NumDeleted,
	}, nil
}

// OnItsStream gives a start that keeps a consumer that another process made again the facts of the
// stream that the consumer stands on: the restart read the stream first, and it can have been replaced
// before that process made the consumer. A stream that is newer than the consumer is not the consumer's,
// and a read that fails tells nothing, so both leave the start as it is.
func (c *Client) OnItsStream(ctx context.Context, start SessionConsumerStart) SessionConsumerStart {
	if !start.MadeAgain {
		return start
	}
	state, err := c.readStreamState(ctx)
	if err != nil || state.id == "" || state.id == start.StreamID || !state.created.Before(start.CreatedAt) {
		return start
	}
	start.StreamID, start.FirstSeq, start.LastSeq, start.Position.StreamID = state.id, state.firstSeq, state.lastSeq, state.id
	start.Gap, start.readFloor, start.LostDelivered = start.StartSeq < state.firstSeq, start.AckFloor, 0
	return start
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

func (c *Client) FirstStoredSequence(ctx context.Context) (uint64, error) {
	state, err := c.readStreamState(ctx)
	if err != nil {
		return 0, err
	}
	return state.firstSeq, nil
}
