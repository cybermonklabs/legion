package bodybudget

import (
	"context"
	"io"
	"net/http"
	"sync"
	"time"
)

// Partition is one share of a hard total bound (NewPartitioned), which the intake receiver reads
// one route's bodies against. Unlike a BodyBudget, no read takes a partition past its share: a read
// charges its first buffer before it reads a byte into it, and its old and new buffers together
// while it grows. A read whose next buffer does not fit waits for room, at most its room wait in
// all, and is then refused with ErrNoRoom.
type Partition struct {
	mu    sync.Mutex
	limit int64
	held  int64
	most  int64         // the most held at once
	room  chan struct{} // closed and replaced whenever held falls
}

// NewPartitioned splits one hard total bound of limit bytes into an ordinary partition and a
// priority partition of reserved bytes. The reserved share is clamped to leave the ordinary one at
// least a byte where limit allows, and to the total, including a one-byte total.
func NewPartitioned(limit, reserved int64) (ordinary, priority *Partition) {
	reserved = min(max(reserved, 1), max(limit-1, 1))
	return newPartition(max(limit-reserved, 0)), newPartition(min(reserved, limit))
}

func newPartition(limit int64) *Partition {
	return &Partition{limit: limit, room: make(chan struct{})}
}

// Stats reports the bytes the partition holds now and the most it has held at once. It takes the
// same lock as charging and releasing.
func (p *Partition) Stats() (held, peak int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.held, p.most
}

// Read reads body, at most limit bytes and never past its declared length (-1 when unknown),
// against the partition, waiting at most wait in all for room. A body longer than limit is an
// *http.MaxBytesError: at once, before a byte is read, when its declared length says so, and
// otherwise once a byte past limit arrives. With a declared length a shorter body is
// io.ErrUnexpectedEOF. Call release on every return, once the caller no longer holds the body; a
// panic inside the read gives back what it charged before it unwinds. The reader must honor a
// connection deadline or unblock when its body is closed.
func (p *Partition) Read(ctx context.Context, body io.Reader, declared, limit int64, wait time.Duration) ([]byte, func(), error) {
	read := &partitionRead{partition: p, wait: wait}
	handed := false
	defer func() {
		if !handed {
			read.release()
		}
	}()
	data, err := read.readAll(ctx, body, declared, limit)
	handed = true
	return data, read.release, err
}

// partitionRead is one request's read against a partition.
type partitionRead struct {
	partition *Partition
	charged   int64
	wait      time.Duration // what is left of the most this read waits for room, in all
}

func (r *partitionRead) readAll(ctx context.Context, body io.Reader, declared, limit int64) ([]byte, error) {
	if declared > limit {
		return nil, &http.MaxBytesError{Limit: limit}
	}
	target := declared
	if target < 0 {
		target = limit + 1
	}
	var buf []byte
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if declared >= 0 && int64(len(buf)) == declared {
			return buf, nil
		}
		if int64(len(buf)) == limit {
			return r.readPastLimit(ctx, body, buf, limit)
		}
		if len(buf) == cap(buf) {
			size := min(2*int64(cap(buf)), target)
			if buf == nil {
				size = min(bodyFirstRead, target)
			}
			grown, err := r.grow(ctx, buf, size)
			if err != nil {
				return nil, err
			}
			buf = grown
		}
		n, err := body.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		// An undeclared body whose buffer grew past limit gets here once the byte that says so
		// arrives, with or without the end of the body.
		if int64(len(buf)) > limit {
			return nil, &http.MaxBytesError{Limit: limit}
		}
		if err == io.EOF {
			if declared >= 0 && int64(len(buf)) != declared {
				return nil, io.ErrUnexpectedEOF
			}
			return buf, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// readPastLimit reads what follows an undeclared body that has filled limit bytes: its end, which
// returns buf, or a byte more, which refuses it. That byte goes into a charged byte of its own, so
// a body that fills its cap exactly never needs a second cap-sized buffer beside the first.
func (r *partitionRead) readPastLimit(ctx context.Context, body io.Reader, buf []byte, limit int64) ([]byte, error) {
	if err := r.charge(ctx, 1); err != nil {
		return nil, err
	}
	defer r.refund(1)
	var next [1]byte
	for {
		n, err := body.Read(next[:])
		switch {
		case n > 0:
			return nil, &http.MaxBytesError{Limit: limit}
		case err == io.EOF:
			return buf, nil
		case err != nil:
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
}

// charge waits until n more bytes fit the partition, then holds them.
func (r *partitionRead) charge(ctx context.Context, n int64) error {
	p := r.partition
	for {
		p.mu.Lock()
		if p.held+n <= p.limit {
			p.held += n
			p.most = max(p.most, p.held)
			r.charged += n
			p.mu.Unlock()
			return nil
		}
		room := p.room
		p.mu.Unlock()
		if err := waitForRoom(ctx, room, &r.wait); err != nil {
			return err
		}
	}
}

// grow charges size bytes and only then allocates a buffer of that size holding buf, and gives
// back buf's capacity: a read waiting for room holds no buffer the partition has not charged.
func (r *partitionRead) grow(ctx context.Context, buf []byte, size int64) ([]byte, error) {
	if err := r.charge(ctx, size); err != nil {
		return nil, err
	}
	grown := make([]byte, len(buf), size)
	copy(grown, buf)
	r.refund(int64(cap(buf)))
	return grown, nil
}

// refund gives back n of the bytes this read holds.
func (r *partitionRead) refund(n int64) {
	p := r.partition
	p.mu.Lock()
	defer p.mu.Unlock()
	p.held -= n
	r.charged -= n
	close(p.room)
	p.room = make(chan struct{})
}

// release gives back everything the read holds.
func (r *partitionRead) release() {
	if r.charged != 0 {
		r.refund(r.charged)
	}
}
