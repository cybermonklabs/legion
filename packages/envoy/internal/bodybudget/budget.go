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

const DefaultBodyBudget = 64 << 20

const bodyRetryAfter = "1"

var ErrNoRoom = errors.New("no room in the webhook body budget")

const bodyFirstRead = 512

type BodyBudget struct {
	mu      sync.Mutex
	limit   int64
	held    int64
	most    int64
	over    *bodyRead
	room    chan struct{}
	refused *metrics.Counter
}

func NewBodyBudget(limit int64, refused *metrics.Counter) *BodyBudget {
	return &BodyBudget{limit: limit, room: make(chan struct{}), refused: refused}
}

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

// refuseBody answers a body read that failed. A body over the route's limit is answered 413 and a
// budget with no room 503, with Retry-After. Any other failure is a read cut short: the sender
// closed or reset the connection, the body ended before its Content-Length, or the read ran past
// its deadline. That is answered 408 Request Timeout, the status HTTP gives a request the server
// did not receive whole, never 400, which says the delivery itself is refused: a sender that
// retries a failed request sends it again soon, and the webhook redelivery sweep asks for a
// delivery the listener answered 400 only on its slow schedule (packages/envoy/internal/redeliver).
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
		http.Error(w, BodyCutShort, http.StatusRequestTimeout)
	}
}

// BodyCutShort is the answer to a body read cut short (refuseBody).
const BodyCutShort = "request body not received whole"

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

func BodyTooLarge(limit int64) string {
	return fmt.Sprintf("body too large: the limit is %d bytes (%d MiB)", limit, limit>>20)
}
