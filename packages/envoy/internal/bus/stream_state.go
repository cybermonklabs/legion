package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/clock"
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
		overlap := time.NewTimer(sessionStreamReadOverlap)
		select {
		case <-read.done:
		case <-overlap.C:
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

// decodeStreamState is what readStreamState reads of a stream info answer, data: the stream's
// identity from its metadata, and its first sequence, last sequence and number of messages deleted
// from inside it from its state. The server leaves num_deleted out of an answer whose count is 0.
func decodeStreamState(data []byte) (sessionStreamState, error) {
	var response struct {
		Config struct {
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
		firstSeq:   response.State.FirstSeq,
		lastSeq:    response.State.LastSeq,
		numDeleted: response.State.NumDeleted,
	}, nil
}

// StreamID reads the stream's identity, its StreamIDMetadataKey metadata, with one stream info
// within ctx's bound (the client's confirmedWait when ctx sets none), and answers ErrNoStreamID for
// a stream that carries none, as SessionConsumers.StreamID does. Dispatch's outbox reads it to tell
// the stream its expiry notices' cursor counts in from one created again since
// (internal/dispatch/outbox, keptExpiryStart): a cursor's sequence names a message of the stream
// it was read from and no other, and a stream with no identity cannot be told from another. The
// read is the one SessionConsumers makes (streamState), over a subject the listener's and
// Dispatch's grants both hold.
func (c *Client) StreamID(ctx context.Context) (string, error) {
	id, _, err := c.StreamIDAndLastSequence(ctx)
	return id, err
}

// StreamIDAndLastSequence reads the stream's identity and the scan bound from the same
// STREAM.INFO response. A stream with no identity still returns its sequence with ErrNoStreamID.
func (c *Client) StreamIDAndLastSequence(ctx context.Context) (string, uint64, error) {
	state, err := c.readStreamState(ctx)
	if err != nil {
		return "", 0, err
	}
	id, err := state.streamID()
	return id, state.lastSeq, err
}

// FirstStoredSequence reads the first sequence the notification stream still holds, its state's
// first_seq, with the one stream info StreamID makes (readStreamState), within ctx's bound (the
// client's confirmedWait when ctx sets none). A message leaves the stream only by its age, oldest
// first: a full stream refuses a new message rather than drop a stored one (streamCfg: MaxAge,
// DiscardNew), and nothing deletes a message under the kept prefix (KeptTopicPrefix), so every kept
// message below the answer left the stream at its age, and no read finds it again. The listener's
// kept-role sweep reads it (cmd/listener/role_keep_sweep.go, sweepKeptRoleLanes).
func (c *Client) FirstStoredSequence(ctx context.Context) (uint64, error) {
	state, err := c.readStreamState(ctx)
	if err != nil {
		return 0, err
	}
	return state.firstSeq, nil
}
