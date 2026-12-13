// What SessionConsumers reads of the notification stream itself, its identity and sequences, read
// once for every call waiting on a read, the identity Client.StreamID reads for Dispatch's outbox,
// and the first sequence Client.FirstStoredSequenceBy reads for the listener's kept-role sweep.

package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/clock"
)

// sessionStreamState is what SessionConsumers reads of the stream: its identity, the first sequence
// it still holds, the last it stored, and how many messages between the two it no longer holds
// (num_deleted), as a DeleteMsg of a message inside the stream leaves one. Its age limit removes
// the oldest messages first, which moves the first sequence and leaves no such hole.
type sessionStreamState struct {
	id                string
	firstSeq, lastSeq uint64
	numDeleted        uint64
}

// streamID is the stream's identity as s read it, and ErrNoStreamID for a stream that carries none:
// the one answer of Client.StreamID and SessionConsumers.StreamID.
func (s sessionStreamState) streamID() (string, error) {
	if s.id == "" {
		return "", ErrNoStreamID
	}
	return s.id, nil
}

// sessionStreamReadWait bounds one read of the stream's state (streamState) on a client that set no
// WithRequestWait (streamReadWait).
const sessionStreamReadWait = 5 * time.Second

// sessionStreamReadOverlap is how long the stream read in flight holds the next one back
// (readStreamStates): the next read starts when the one in flight answers or once it has been out
// this long, whichever comes first. It trades two things. A burst of calls that join while a read
// is out still shares one read, so the stream is sent at most one info per round trip, or per
// sessionStreamReadOverlap while reads stall, rather than one per call: at most 20 over a read's
// whole sessionStreamReadWait. And a read whose request or answer was lost - on a connection that
// stays up, or before ErrRequestLostWithConnection ends it - delays every other call by at most
// this bound rather than by its whole sessionStreamReadWait, which a registration, whose store
// work has a budget of 3.5 s, cannot wait out.
//
// 250 ms sits between the two: a stream info is answered from the server's memory in one round
// trip, a few ms on a pod's network and well under 100 ms on any link a listener runs over, so a
// read that is merely slow answers inside the bound and the burst behind it never sends a second
// one; and a lost read costs a registration behind it a small part of its budget.
const sessionStreamReadOverlap = 250 * time.Millisecond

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
// read: a call waits for the next read to begin, after the one in flight answers or has been out
// sessionStreamReadOverlap, and every call waiting when it begins gets its answer. So no call gets
// a state read before it was made; a burst of calls, such as the restarts of every session at a
// listener's start, sends one stream info per round trip rather than one per call; and a read that
// never answers holds the calls behind it for at most sessionStreamReadOverlap, not for its whole
// sessionStreamReadWait. A call returns ctx's error if ctx ends first, named ErrReconnecting while
// NATS is reconnecting (streamRead.wait).
func (s *SessionConsumers) streamState(ctx context.Context) (sessionStreamState, error) {
	return s.joinStreamRead().wait(ctx)
}

// joinStreamRead returns the next read of the stream's state to begin (streamState), starting the
// goroutine that starts the reads when none runs.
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

// readStreamStates starts the stream reads streamState calls wait for, each in a goroutine of its
// own and within the client's streamReadWait on its own clock (sendStreamRead), until none waits.
// Each read starts once the one before it has answered or has been out sessionStreamReadOverlap, so
// reads overlap only while one stalls, and then at most one starts per sessionStreamReadOverlap.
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

// sendStreamRead makes read, within the client's streamReadWait (WithRequestWait's, or
// sessionStreamReadWait) on the connection's own clock (WithClock), shown to the calls under it as
// the client's other own bounds are, and hands its answer to every call waiting on it.
func (s *SessionConsumers) sendStreamRead(read *streamRead) {
	ctx, cancel := clock.WithShownTimeout(s.client.ownClock(), context.Background(), s.client.streamReadWait())
	defer cancel()
	read.state, read.err = s.client.readStreamState(ctx, CallerStreamState)
	close(read.done)
}

// readStreamState reads the stream's identity and sequences with one stream info: a raw request of
// caller, and what it returns one operation of that caller. caller is stream_state for every read
// but one made by a caller that passes its own (StreamIDAndLastSequenceBy, FirstStoredSequenceBy):
// the listener's kept-role sweep passes CallerKeptLane.
func (c *Client) readStreamState(ctx context.Context, caller JetStreamCaller) (state sessionStreamState, err error) {
	defer func() { c.apiBank().operationReturned(caller, OperationAPI, err) }()
	reply, err := c.requestConfirmed(ctx, caller, "$JS.API.STREAM.INFO."+Stream, nil)
	if err != nil {
		return sessionStreamState{}, err
	}
	return decodeStreamState(reply.Data)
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
	return c.StreamIDAndLastSequenceBy(ctx, CallerStreamState)
}

// StreamIDAndLastSequenceBy is StreamIDAndLastSequence's read made by caller, whose raw request and
// operation count under caller in place of stream_state: the kept-role sweep passes CallerKeptLane.
func (c *Client) StreamIDAndLastSequenceBy(ctx context.Context, caller JetStreamCaller) (string, uint64, error) {
	state, err := c.readStreamState(ctx, caller)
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
// message below the answer left the stream at its age, and no read finds it again.
func (c *Client) FirstStoredSequence(ctx context.Context) (uint64, error) {
	return c.FirstStoredSequenceBy(ctx, CallerStreamState)
}

// FirstStoredSequenceBy is FirstStoredSequence's read made by caller, whose raw request and
// operation count under caller in place of stream_state: the listener's kept-role sweep reads it
// so, with CallerKeptLane (cmd/listener/role_keep_sweep.go, sweepKeptRoleLanes).
func (c *Client) FirstStoredSequenceBy(ctx context.Context, caller JetStreamCaller) (uint64, error) {
	state, err := c.readStreamState(ctx, caller)
	if err != nil {
		return 0, err
	}
	return state.firstSeq, nil
}
