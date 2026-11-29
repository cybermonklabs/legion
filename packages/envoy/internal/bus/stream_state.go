// What SessionConsumers reads of the notification stream itself, its identity and sequences, read
// once for every call waiting on a read, and the identity Client.StreamID reads for Dispatch's outbox.

package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// sessionStreamState is what SessionConsumers reads of the stream: its identity, the first sequence
// it still holds and the last it stored.
type sessionStreamState struct {
	id                string
	firstSeq, lastSeq uint64
}

// streamID is the stream's identity as s read it, and ErrNoStreamID for a stream that carries none:
// the one answer of Client.StreamID and SessionConsumers.StreamID.
func (s sessionStreamState) streamID() (string, error) {
	if s.id == "" {
		return "", ErrNoStreamID
	}
	return s.id, nil
}

// sessionStreamReadWait bounds one read of the stream's state (streamState).
const sessionStreamReadWait = 5 * time.Second

// streamRead is one read of the stream's state, which every streamState call waiting on it shares.
type streamRead struct {
	// client is the client the read is sent on, whose connection names a wait that ends first
	// (wait).
	client *Client
	// done is closed once state and err are set.
	done  chan struct{}
	state sessionStreamState
	err   error
}

// streamState reads the stream's identity and sequences with its info. Calls made at once share a
// read: a call waits for the next read to begin, after the one in flight answers, and every call
// waiting when it begins gets its answer. So no call gets a state read before it was made, and a
// burst of calls, such as the restarts of every session at a listener's start, sends one stream
// info per round trip rather than one per call. A call returns ctx's error if ctx ends first,
// named ErrReconnecting while NATS is reconnecting (streamRead.wait).
func (s *SessionConsumers) streamState(ctx context.Context) (sessionStreamState, error) {
	return s.joinStreamRead().wait(ctx)
}

// joinStreamRead returns the next read of the stream's state to begin (streamState), starting the
// goroutine that sends the reads when none runs.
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

// wait returns what the read read, once it has answered, or ctx's error if ctx ends first. While
// nats.go connects or reconnects the client's connection, that error is ErrReconnecting (namedOn),
// as the read's own error would be: the read is then waiting for the connection
// (Client.requestConfirmed), and a caller whose ctx ends first is told why.
func (r *streamRead) wait(ctx context.Context) (sessionStreamState, error) {
	select {
	case <-r.done:
		return r.state, r.err
	case <-ctx.Done():
		return sessionStreamState{}, namedOn(ctx, r.client.Connection(), ctx.Err())
	}
}

// readStreamStates sends the stream reads streamState calls wait for, one at a time, each within
// sessionStreamReadWait, until none waits.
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
		ctx, cancel := context.WithTimeout(context.Background(), sessionStreamReadWait)
		read.state, read.err = s.client.readStreamState(ctx)
		cancel()
		close(read.done)
	}
}

// readStreamState reads the stream's identity and sequences with one stream info.
func (c *Client) readStreamState(ctx context.Context) (sessionStreamState, error) {
	reply, err := c.requestConfirmed(ctx, "$JS.API.STREAM.INFO."+Stream, nil)
	if err != nil {
		return sessionStreamState{}, err
	}
	var response struct {
		Config struct {
			Metadata map[string]string `json:"metadata"`
		} `json:"config"`
		State struct {
			FirstSeq uint64 `json:"first_seq"`
			LastSeq  uint64 `json:"last_seq"`
		} `json:"state"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return sessionStreamState{}, fmt.Errorf("bus: read the info of %s: %w", Stream, err)
	}
	if response.Error != nil {
		return sessionStreamState{}, fmt.Errorf("bus: read the info of %s: %w", Stream, response.Error)
	}
	return sessionStreamState{
		id:       response.Config.Metadata[StreamIDMetadataKey],
		firstSeq: response.State.FirstSeq,
		lastSeq:  response.State.LastSeq,
	}, nil
}

// StreamID reads the stream's identity, its StreamIDMetadataKey metadata, with one stream info
// within ctx's bound (storedMessageWait when ctx sets none), and answers ErrNoStreamID for a stream
// that carries none, as SessionConsumers.StreamID does. Dispatch's outbox reads it to tell the
// stream its expiry notices' cursor counts in from one created again since
// (internal/dispatch/outbox, keptExpiryStart): a cursor's sequence names a message of the stream
// it was read from and no other, and a stream with no identity cannot be told from another. The
// read is the one SessionConsumers makes (streamState), over a subject the listener's and
// Dispatch's grants both hold.
func (c *Client) StreamID(ctx context.Context) (string, error) {
	state, err := c.readStreamState(ctx)
	if err != nil {
		return "", err
	}
	return state.streamID()
}

// StreamEnd is the stream's identity and the last sequence it stored, as one stream info read
// them (Client.StreamEnd).
type StreamEnd struct {
	// ID is the stream's identity (StreamIDMetadataKey), empty for a stream that carries none.
	ID string
	// LastSeq is the sequence of the last message the stream stored, which a sequence of a
	// message it holds is never above.
	LastSeq uint64
}

// StreamEnd reads the stream's identity and its last sequence with the one stream info StreamID
// reads (readStreamState), within ctx's bound (storedMessageWait when ctx sets none). A stream that
// carries no identity answers an empty ID and no error, for a caller that goes on without one; a
// caller that must name a cursor by the identity reads StreamID, which refuses it. The listener's
// kept-role sweep reads it before each walk of the kept copies: another identity is a stream created
// again, and a walk start past the sequence after LastSeq is past the stream's end. Neither tells a
// stream that went back under the same identity and stored past the walk start again; the sweep's
// read back of the newest message its walk start rests on does (cmd/listener, sweepKeptRoleLanes).
func (c *Client) StreamEnd(ctx context.Context) (StreamEnd, error) {
	state, err := c.readStreamState(ctx)
	if err != nil {
		return StreamEnd{}, err
	}
	return StreamEnd{ID: state.id, LastSeq: state.lastSeq}, nil
}
