package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock"
)

type sessionStreamState struct {
	id                string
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

type streamRead struct {
	client        *Client
	done, checked chan struct{}
	state         sessionStreamState
	lastAt        time.Time
	took          time.Duration
	err           error
}

func (s *SessionConsumers) streamState(ctx context.Context) (sessionStreamState, error) {
	return s.joinStreamRead().wait(ctx)
}

func (s *SessionConsumers) joinStreamRead() *streamRead {
	s.streamMu.Lock()
	read := s.streamNext
	if read == nil {
		read = &streamRead{client: s.client, done: make(chan struct{}), checked: make(chan struct{})}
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
	defer close(read.checked)
	clk := s.client.ownClock()
	began := clk.Now()
	ctx, cancel := clock.WithShownTimeout(clk, context.Background(), s.client.streamReadWait())
	state, lastAt, err := s.client.readStreamState(ctx)
	cancel()
	read.state, read.lastAt, read.err, read.took = state, lastAt, err, clk.Now().Sub(began)
	if err != nil {
		close(read.done)
		return
	}
	read.state = s.trailed(state)
	s.losses.mu.Lock()
	s.losses.answered = read
	s.losses.mu.Unlock()
	close(read.done)
	s.checkLosses(state.id, storedEnd{seq: state.lastSeq, time: lastAt})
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

func (c *Client) readStreamState(ctx context.Context) (sessionStreamState, time.Time, error) {
	reply, err := c.requestConfirmed(ctx, "$JS.API.STREAM.INFO."+Stream, nil)
	if err != nil {
		return sessionStreamState{}, time.Time{}, err
	}
	return decodeStreamState(reply.Data)
}

func decodeStreamState(data []byte) (state sessionStreamState, lastAt time.Time, err error) {
	var response struct {
		Config struct {
			Metadata map[string]string `json:"metadata"`
		} `json:"config"`
		State struct {
			FirstSeq   uint64    `json:"first_seq"`
			LastSeq    uint64    `json:"last_seq"`
			LastTime   time.Time `json:"last_ts"`
			NumDeleted uint64    `json:"num_deleted"`
		} `json:"state"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return sessionStreamState{}, time.Time{}, fmt.Errorf("bus: read the info of %s: %w", Stream, err)
	}
	if response.Error != nil {
		return sessionStreamState{}, time.Time{}, fmt.Errorf("bus: read the info of %s: %w", Stream, response.Error)
	}
	return sessionStreamState{
		id:         response.Config.Metadata[StreamIDMetadataKey],
		firstSeq:   response.State.FirstSeq,
		lastSeq:    response.State.LastSeq,
		numDeleted: response.State.NumDeleted,
	}, response.State.LastTime, nil
}

func (c *Client) StreamID(ctx context.Context) (string, error) {
	id, _, err := c.StreamIDAndLastSequence(ctx)
	return id, err
}

func (c *Client) StreamIDAndLastSequence(ctx context.Context) (string, uint64, error) {
	state, _, err := c.readStreamState(ctx)
	if err != nil {
		return "", 0, err
	}
	id, err := state.streamID()
	return id, state.lastSeq, err
}

func (c *Client) FirstStoredSequence(ctx context.Context) (uint64, error) {
	state, _, err := c.readStreamState(ctx)
	if err != nil {
		return 0, err
	}
	return state.firstSeq, nil
}
