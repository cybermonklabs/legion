package api

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// BusServedReader is the read of catch-up's served key over a NATS connection of its own, which it
// makes through connect: envoybus.ConnectCatchupServed in production. A read made while it holds no
// connection starts one connect, unless one already runs, on a goroutine of its own, and waits for
// it only within the read's own context: a connect never holds a read past the read's bound, and
// until one succeeds each read answers the last connect's error or its own context's. The latch
// reads on each tick while no record exists, so a process whose connect failed at its start tries
// again at least once each sweep interval, and its first read once NATS answers connects and reads,
// with no restart.
type BusServedReader struct {
	connect func() (*envoybus.CatchupServedReader, error)

	mu         sync.Mutex
	reader     *envoybus.CatchupServedReader
	connecting chan struct{}
	failed     error
	closed     bool
}

var errServedReaderClosed = errors.New("dispatch: the read of catch-up's served key is closed")

// NewBusServedReader is the read of catch-up's served key over the connection connect makes. It
// connects at Connect or at its first read, whichever comes first.
func NewBusServedReader(connect func() (*envoybus.CatchupServedReader, error)) *BusServedReader {
	return &BusServedReader{connect: connect}
}

// Connect makes the read's connection and waits for it with no bound of its own: the process's
// start calls it before it serves.
func (r *BusServedReader) Connect() error {
	_, err := r.connected(context.Background())
	return err
}

// ReadServed answers true for envoybus.CatchupServedPresent alone, false for
// envoybus.CatchupServedAbsent, and an error for any other answer, a missing bucket among them, and
// for a read that holds no connection within ctx.
func (r *BusServedReader) ReadServed(ctx context.Context) (bool, error) {
	reader, err := r.connected(ctx)
	if err != nil {
		return false, err
	}
	answer, err := reader.Read(ctx)
	if err != nil {
		return false, err
	}
	return answer == envoybus.CatchupServedPresent, nil
}

// Close closes the read's connection. It waits for no running connect, which closes the
// connection it makes once it ends.
func (r *BusServedReader) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	if r.reader == nil {
		return nil
	}
	return r.reader.Close()
}

func (r *BusServedReader) connected(ctx context.Context) (*envoybus.CatchupServedReader, error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, errServedReaderClosed
	}
	if r.reader != nil {
		reader := r.reader
		r.mu.Unlock()
		return reader, nil
	}
	ended := r.connecting
	if ended == nil {
		ended = make(chan struct{})
		r.connecting = ended
		go r.connectOnce(ended)
	}
	r.mu.Unlock()
	select {
	case <-ended:
	case <-ctx.Done():
		r.mu.Lock()
		failed := r.failed
		r.mu.Unlock()
		if failed != nil {
			return nil, fmt.Errorf("dispatch: connect the read of catch-up's served key: %w, and the connect before failed: %w", ctx.Err(), failed)
		}
		return nil, fmt.Errorf("dispatch: connect the read of catch-up's served key: %w", ctx.Err())
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.reader != nil:
		return r.reader, nil
	case r.closed:
		return nil, errServedReaderClosed
	default:
		return nil, fmt.Errorf("dispatch: connect the read of catch-up's served key: %w", r.failed)
	}
}

func (r *BusServedReader) connectOnce(ended chan struct{}) {
	reader, err := r.connect()
	r.mu.Lock()
	defer r.mu.Unlock()
	defer close(ended)
	r.connecting = nil
	switch {
	case err != nil:
		r.failed = err
	case r.closed:
		_ = reader.Close()
	default:
		r.reader, r.failed = reader, nil
	}
}

// BusNativeRemoval implements NativeRemoval through Envoy's published operations.
type BusNativeRemoval struct {
	conn       *envoybus.NativeRemovalClient
	identity   string
	unreadable *metrics.Counter
}

// NewBusNativeRemoval builds the remover over conn and declares its unreadable-transfer series.
func NewBusNativeRemoval(conn *envoybus.NativeRemovalClient, identity string, registry *metrics.Registry) *BusNativeRemoval {
	r := &BusNativeRemoval{conn: conn, identity: identity}
	if registry != nil {
		r.unreadable = registry.NewCounter("envoy_unreadable_subject_total",
			"Transfer subjects listed by their stream leader whose last message it cannot read")
		r.unreadable.Declare([2]string{"stream", "KV_" + native.TransfersBucket}, [2]string{"writer", "dispatch"})
	}
	return r
}

// Connected reports whether the remover is connected to NATS now.
func (r *BusNativeRemoval) Connected() bool { return r.conn.Connected() }

// ConnectionChanged is closed at the remover's next connect or disconnect.
func (r *BusNativeRemoval) ConnectionChanged() <-chan struct{} { return r.conn.ConnectionChanged() }

const nativeRemovalProbeBound = 5 * time.Second

// Probe asks NATS, within 5 seconds and writing nothing, whether it lets the process make a native
// removal's requests: one removal whose change id catch-up refuses before it writes anything, and
// the two requests of the transfer read. No responders to the removal is an answer NATS permitted.
func (r *BusNativeRemoval) Probe(ctx context.Context) NativeRemovalProbes {
	ctx, cancel := context.WithTimeout(ctx, nativeRemovalProbeBound)
	defer cancel()
	var probes NativeRemovalProbes
	var probing sync.WaitGroup
	probing.Go(func() { probes.Unfollow = probed(r.probeUnfollow(ctx)) })
	probing.Go(func() { probes.TransferRead = probed(r.conn.ProbeTransferRead(ctx)) })
	probing.Wait()
	return probes
}

func (r *BusNativeRemoval) probeUnfollow(ctx context.Context) error {
	answer, err := r.conn.DispatchUnfollow(ctx, r.identity, listenerwire.CatchupDispatchUnfollowRequest{
		SessionID: "probe", Topics: []string{"notifications.dispatch.issue.PROBE-1.>"}, Change: "probe",
		Asker: listenerwire.CatchupDispatchAsker{Kind: listenerwire.CatchupAskerPerson, ID: "probe"},
	})
	switch {
	case errors.Is(err, envoybus.ErrNoResponders):
		return nil
	case err != nil:
		return err
	case answer.Refusal == nil:
		return errors.New("catch-up answered the probe with a result")
	case answer.Refusal.Code != listenerwire.CatchupRefusalBadRequest:
		return fmt.Errorf("catch-up answered the probe %s", answer.Refusal.Code)
	default:
		return nil
	}
}

func probed(err error) NativeRemovalProbe {
	probe := NativeRemovalProbe{Result: probePermitted, At: utcTime(time.Now()), err: err}
	switch {
	case err == nil:
	case errors.Is(err, envoybus.ErrNativeRemovalPermission):
		probe.Result = probeRefused
	case errors.Is(err, envoybus.ErrNativeRemovalTimeout):
		probe.Result, probe.Reason = probeUnknown, new(probeTimeout)
	default:
		probe.Result, probe.Reason = probeUnknown, new(probeFailed)
	}
	return probe
}

// TransferBucket returns the transfer stream's creation time, or absent.
func (r *BusNativeRemoval) TransferBucket(ctx context.Context) (time.Time, bool, error) {
	return r.conn.TransferBucket(ctx)
}

// Transfer reads a session's transfer state at the stream leader.
func (r *BusNativeRemoval) Transfer(ctx context.Context, sessionID string) (TransferState, error) {
	state, bucket, err := r.conn.TransferState(ctx, sessionID)
	if err != nil {
		if errors.Is(err, envoybus.ErrTransferUnreadable) {
			r.unreadable.Inc([2]string{"stream", "KV_" + native.TransfersBucket}, [2]string{"writer", "dispatch"})
		}
		return TransferAbsent, fmt.Errorf("%w: %w", ErrTransferUnreadable, err)
	}
	if !bucket {
		return TransferNoBucket, nil
	}
	switch state {
	case "":
		return TransferAbsent, nil
	case native.TransferPrepared:
		return TransferPrepared, nil
	case native.TransferCommitted:
		return TransferCommitted, nil
	case native.TransferOpen:
		return TransferOpen, nil
	case native.TransferActivated:
		return TransferActivated, nil
	case native.TransferAborted:
		return TransferAborted, nil
	default:
		return TransferAbsent, ErrTransferUnreadable
	}
}

// Remove asks catch-up once, under a fresh attempt id and the record's stable change id.
func (r *BusNativeRemoval) Remove(ctx context.Context, request NativeRemovalRequest) (NativeRemovalResult, error) {
	answer, err := r.conn.DispatchUnfollow(ctx, r.identity, listenerwire.CatchupDispatchUnfollowRequest{
		SessionID: request.SessionID, Topics: request.Topics, Change: request.Change,
		Asker: listenerwire.CatchupDispatchAsker{Kind: listenerwire.CatchupDispatchAskerKind(request.Asker.Kind.Wire()), ID: request.Asker.ID},
	})
	switch {
	case errors.Is(err, envoybus.ErrNoResponders):
		return NativeRemovalResult{}, ErrNoResponders
	case errors.Is(err, envoybus.ErrNativeRemovalPermission):
		return NativeRemovalResult{}, ErrNativePermission
	case errors.Is(err, envoybus.ErrNativeRemovalTimeout):
		return NativeRemovalResult{}, ErrNativeTimeout
	case err != nil:
		return NativeRemovalResult{}, err
	case answer.Refusal != nil:
		return NativeRemovalResult{}, nativeRemovalRefusal(answer.Refusal)
	default:
		return NativeRemovalResult{Contexts: answer.Result.Contexts, Seq: answer.Result.Seq}, nil
	}
}

func nativeRemovalRefusal(refusal *listenerwire.CatchupRefusal) error {
	switch refusal.Code {
	case listenerwire.CatchupRefusalNotNative:
		return ErrNotNative
	case listenerwire.CatchupRefusalUnavailable:
		var retry time.Duration
		if refusal.RetryAfterMs != nil {
			retry = time.Duration(*refusal.RetryAfterMs) * time.Millisecond
		}
		return &NativeUnavailableError{RetryAfter: retry}
	default:
		return &NativeRefusedError{Code: string(refusal.Code), Reason: string(refusal.Reason)}
	}
}
