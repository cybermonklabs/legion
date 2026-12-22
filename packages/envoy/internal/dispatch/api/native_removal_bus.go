package api

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/sjawhar/envoy/envoybus"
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

	mu     sync.Mutex
	reader *envoybus.CatchupServedReader
	// connecting is closed when the running connect ends, and nil while none runs.
	connecting chan struct{}
	// failed is the last connect's error, nil before the first connect ends and after one succeeds.
	failed error
	closed bool
}

// errServedReaderClosed answers a read after Close.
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

// connected answers the read's connection, where it holds none starting a connect unless one
// runs, and waiting for the running one within ctx.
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

// connectOnce is one connect, which closes ended once it has kept its connection or its error.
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
