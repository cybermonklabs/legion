// Package bodybudget bounds raw HTTP bodies before authentication.
package bodybudget

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

// DefaultBodyBudget is the default total budget, 64 MiB. A BodyBudget keeps the listener's rule:
// one read may exceed it, by at most twice the largest route's cap while growing its buffer. The
// partitions of NewPartitioned instead hold a hard total bound (Partition).
// With the listener's 25 MiB largest route, the budget plus that growth can hold
// 114 MiB before verification. Decoding verified bodies can take about two and a
// half times their size again, about 400 MiB in all. A deployment sizes the
// listener's memory for that beside its other resident memory, or lowers the budget.
const DefaultBodyBudget = 64 << 20

const bodyRetryAfter = "1"

// ErrNoRoom is a read whose room wait ended before its next buffer fit.
var ErrNoRoom = errors.New("no room in the webhook body budget")

const bodyFirstRead = 512

// BodyBudget is a byte budget that concurrent requests read their bodies against: the listener
// holds one configured total and every webhook route reads against it. A request
// charges its read buffer as the buffer grows, which is as its body arrives, starting at the bytes
// its first read delivered and doubling as it fills, and never past its route's cap or its
// declared length: a sender that sends only headers holds no room, and one that trickles its body
// holds at most twice what it has sent, never what it declared. A request whose next piece does
// not fit waits for room, at most its route's room wait in all and then refused 503 (ReadBody),
// except one request at a time, which may take the total past the limit. That right goes to a
// request whose piece does not fit while the total is within the limit, which is every moment no
// request holds it, so another request can take it as soon as the total is back within the limit,
// and a request waits on the holder only while the total is past it. The holder can take the total
// past the limit by at most its own body (twice its buffer for the moment the buffer grows).
//
// The holder need not be reading. A connection that has sent nothing never asks for room, but a
// request asks as soon as its buffer is full, before its next byte arrives, and any sender can
// stop once its request holds the right. If that request's growth took the total past the limit,
// no request can charge a byte, however small, until the others give back enough to bring the
// total within it or the stalled request ends at its route's body deadline
// or the server's read timeout; a request that waits longer than its room wait meanwhile is
// answered 503 rather than kept.
type BodyBudget struct {
	mu      sync.Mutex
	limit   int64
	held    int64
	most    int64
	over    *bodyRead
	room    chan struct{}
	refused *metrics.Counter
}

// NewBodyBudget returns a budget of limit bytes, which must be positive, that counts the
// deliveries it refuses for want of room in refused (nil counts nothing).
func NewBodyBudget(limit int64, refused *metrics.Counter) *BodyBudget {
	return &BodyBudget{limit: limit, room: make(chan struct{}), refused: refused}
}

// Stats reports current and peak charged bytes and whether a read holds the right to exceed
// the limit. It takes the same lock as charging and releasing.
func (b *BodyBudget) Stats() (held, peak int64, over bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.held, b.most, b.over != nil
}

type bodyRead struct {
	budget  *BodyBudget
	charged int64
	wait    time.Duration
}

func (b *BodyBudget) begin(wait time.Duration) *bodyRead {
	return &bodyRead{budget: b, wait: wait}
}

func (r *bodyRead) charge(ctx context.Context, n int64) error {
	b := r.budget
	for {
		b.mu.Lock()
		fits := b.held+n <= b.limit
		if !fits && (b.over == r || b.held <= b.limit) {
			b.over = r
			fits = true
		}
		if fits {
			b.held += n
			b.most = max(b.most, b.held)
			r.charged += n
			b.mu.Unlock()
			return nil
		}
		room := b.room
		b.mu.Unlock()
		if err := waitForRoom(ctx, room, &r.wait); err != nil {
			return err
		}
	}
}

func waitForRoom(ctx context.Context, room <-chan struct{}, wait *time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if *wait <= 0 {
		return ErrNoRoom
	}
	started := time.Now()
	timer := time.NewTimer(*wait)
	defer timer.Stop()
	select {
	case <-room:
		*wait -= time.Since(started)
		return nil
	case <-timer.C:
		*wait = 0
		return ErrNoRoom
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *bodyRead) refund(n int64) {
	b := r.budget
	b.mu.Lock()
	defer b.mu.Unlock()
	b.held -= n
	r.charged -= n
	b.signalLocked()
}

func (r *bodyRead) release() {
	b := r.budget
	b.mu.Lock()
	defer b.mu.Unlock()
	if r.charged == 0 && b.over != r {
		return
	}
	b.held -= r.charged
	r.charged = 0
	if b.over == r {
		b.over = nil
	}
	b.signalLocked()
}

func (b *BodyBudget) signalLocked() {
	close(b.room)
	b.room = make(chan struct{})
}

// ReadBody is how every webhook route of the listener reads its body: body, r's body or a reader
// over it, at most limit bytes and never past r's declared length, against the budget, waiting at
// most wait in all for room. It runs before the route checks the sender or parses anything, and it
// returns the body with the release the route must defer whatever the outcome, so a body stays
// charged until the handler that read it returns, a refusal included. A body it does not take is
// answered here (refuseBody) and its error returned, so the route only returns, or logs and
// returns. A panic inside the read gives back what the read charged before it unwinds: net/http
// recovers a handler's panic, and a charge it kept would shrink the budget for the life of the
// process.
func (b *BodyBudget) ReadBody(ctx context.Context, w http.ResponseWriter, r *http.Request, body io.Reader, limit int64, wait time.Duration) ([]byte, func(), error) {
	read := b.begin(wait)
	handed := false
	defer func() {
		if !handed {
			read.release()
		}
	}()
	data, err := read.readAll(ctx, body, r.ContentLength, limit)
	if err != nil {
		b.refuseBody(w, r, err)
	}
	handed = true
	return data, read.release, err
}

// Read is ReadBody without the HTTP answer: body, of declared length (-1 when unknown), read as
// ReadBody reads it. Call release on every return, after the caller no longer holds the body. The
// reader must honor a connection deadline or unblock when its body is closed.
func (b *BodyBudget) Read(ctx context.Context, body io.Reader, declared, limit int64, wait time.Duration) ([]byte, func(), error) {
	read := b.begin(wait)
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

func (b *BodyBudget) refuseBody(w http.ResponseWriter, r *http.Request, err error) {
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		http.Error(w, BodyTooLarge(tooLarge.Limit), http.StatusRequestEntityTooLarge)
	case errors.Is(err, ErrNoRoom):
		log.Printf("webhook body refused path=%s content_length=%d: %v; answered 503", r.URL.Path, r.ContentLength, err)
		b.refused.Inc([2]string{"path", r.URL.Path})
		w.Header().Set("Retry-After", bodyRetryAfter)
		http.Error(w, "webhook body budget full", http.StatusServiceUnavailable)
	default:
		http.Error(w, "invalid body", http.StatusBadRequest)
	}
}

func (r *bodyRead) readAll(ctx context.Context, body io.Reader, declared, limit int64) ([]byte, error) {
	if declared > limit {
		return nil, &http.MaxBytesError{Limit: limit}
	}
	target := declared
	if target < 0 {
		target = limit + 1
	}
	head := make([]byte, min(bodyFirstRead, target))
	var buf []byte
	for {
		if declared >= 0 && int64(len(buf)) == declared {
			return buf, nil
		}
		var n int
		var err error
		if buf == nil {
			n, err = body.Read(head)
			if n > 0 {
				charged, growErr := r.grow(ctx, nil, int64(n))
				if growErr != nil {
					return nil, growErr
				}
				buf = append(charged, head[:n]...)
			}
		} else {
			if len(buf) == cap(buf) {
				grown, growErr := r.grow(ctx, buf, min(2*int64(cap(buf)), target))
				if growErr != nil {
					return nil, growErr
				}
				buf = grown
			}
			n, err = body.Read(buf[len(buf):cap(buf)])
			buf = buf[:len(buf)+n]
		}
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

func (r *bodyRead) grow(ctx context.Context, buf []byte, size int64) ([]byte, error) {
	if err := r.charge(ctx, size); err != nil {
		return nil, err
	}
	grown := make([]byte, len(buf), size)
	copy(grown, buf)
	r.refund(int64(cap(buf)))
	return grown, nil
}

// BodyTooLarge is the common 413 text for a route's byte limit.
func BodyTooLarge(limit int64) string {
	return fmt.Sprintf("body too large: the limit is %d bytes (%d MiB)", limit, limit>>20)
}
