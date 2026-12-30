// Package openanswer closes the HTTP answers that are still open when the operator ends their caller.
//
// A request states the pods and accounts that its authority comes from (State). One goroutine of the process
// (Answers.Run) asks for all open requests at once which of them have ended, and closes the connections of
// those. An answer stays open until net/http has given its last byte to the kernel, which is after its handler
// returned, so the server's connection states end it and not the handler (Answers.Watch).
//
// A reading that fails or runs out of time closes nothing: it says nothing about any caller, and the next one
// asks again.
package openanswer

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

// The times of an open answer. An ended caller's answer closes at most Every, ReadLimit and CloseLimit after
// its end was committed: the reading that was under way can miss the end, the next one starts within Every.
// The sum is below the ten seconds in which an ended caller loses its authority.
const (
	// Every is the time between the starts of two readings.
	Every = 3 * time.Second
	// ReadLimit is the time that one reading has. It is shorter than Every, so no reading delays the next.
	ReadLimit = 2 * time.Second
	// CloseLimit is the time left for the closes after a reading. A close waits for nobody: it drops what the
	// kernel still holds for the caller.
	CloseLimit = time.Second
)

// ClosedMessage is logged, at INFO, for each answer that Look closed, with the pod and the account that ended.
const ClosedMessage = "broker: closed the open answer of a caller that the operator has ended"

// UnreadMessage is logged, at ERROR, for each reading of Run that failed. No answer is closed for it.
const UnreadMessage = "broker: could not read which callers with an open answer have ended"

// Ends says of each origin, in their order, whether it has ended, as serviceends.Store does.
type Ends interface {
	Ended(ctx context.Context, origins ...serviceends.Origin) ([]bool, error)
}

// Answers is the open answers of one process, on all servers that Watch was called for.
type Answers struct {
	ends Ends

	mu   sync.Mutex
	open map[net.Conn]*request
}

type request struct {
	answers *Answers
	conn    net.Conn
	cancel  context.CancelCauseFunc
	origins []serviceends.Origin

	ending sync.Mutex
	over   bool
}

type (
	connKey    struct{}
	requestKey struct{}
)

// New makes the open answers of a process that reads the ends from ends.
func New(ends Ends) *Answers {
	return &Answers{ends: ends, open: map[net.Conn]*request{}}
}

// Watch has server report its connections, before it serves. server speaks HTTP/1.1 alone, so that a connection
// carries one answer at a time and closing it takes no other caller's answer.
func (a *Answers) Watch(server *http.Server) {
	server.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		return context.WithValue(ctx, connKey{}, conn)
	}
	server.ConnState = func(conn net.Conn, state http.ConnState) {
		switch state {
		case http.StateIdle, http.StateClosed, http.StateHijacked:
			a.finish(conn)
		}
	}
}

// Begin gives the request of ctx its place among the open answers, without an origin yet, and its judge
// (serviceends.WithJudge), which asks about the origins that the request has stated by then. done releases the
// context once the handler has returned. On a server without Watch the request has its judge alone.
func (a *Answers) Begin(ctx context.Context) (_ context.Context, done func()) {
	conn, _ := ctx.Value(connKey{}).(net.Conn)
	ctx, cancel := context.WithCancelCause(ctx)
	r := &request{answers: a, conn: conn, cancel: cancel}
	if conn != nil {
		a.mu.Lock()
		a.open[conn] = r
		a.mu.Unlock()
	}
	ctx = context.WithValue(ctx, requestKey{}, r)
	return serviceends.WithJudge(ctx, r.judge), func() { cancel(context.Canceled) }
}

// Check asks whether origin has ended, for a caller whose token was just verified, and states it for ctx's
// request where it has not. It answers serviceends.ErrEnded or serviceends.ErrUnjudged otherwise.
func (a *Answers) Check(ctx context.Context, origin serviceends.Origin) error {
	ended, err := a.ends.Ended(ctx, origin)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", serviceends.ErrUnjudged, err)
	case ended[0]:
		return serviceends.ErrEnded
	}
	State(ctx, origin)
	return nil
}

// State adds origins to those that the request of ctx takes its authority from: its answer closes once one of
// them has ended, and its judge asks about each. An origin without a pod and an account is nobody's and is left
// out. On a context that Begin did not make it does nothing.
func State(ctx context.Context, origins ...serviceends.Origin) {
	r, _ := ctx.Value(requestKey{}).(*request)
	if r == nil {
		return
	}
	r.answers.mu.Lock()
	defer r.answers.mu.Unlock()
	for _, origin := range origins {
		if origin.Pod != "" || origin.Account != "" {
			r.origins = append(r.origins, origin)
		}
	}
}

// Closed reports whether ctx's request was closed because its caller ended.
func Closed(ctx context.Context) bool {
	return context.Cause(ctx) == serviceends.ErrEnded
}

func (r *request) judge(ctx context.Context) error {
	r.answers.mu.Lock()
	origins := r.origins[:len(r.origins):len(r.origins)]
	r.answers.mu.Unlock()
	if len(origins) == 0 {
		return nil
	}
	ended, err := r.answers.ends.Ended(ctx, origins...)
	if err != nil {
		return err
	}
	for _, gone := range ended {
		if gone {
			return serviceends.ErrEnded
		}
	}
	return nil
}

func (a *Answers) finish(conn net.Conn) {
	a.mu.Lock()
	r := a.open[conn]
	delete(a.open, conn)
	a.mu.Unlock()
	if r != nil {
		r.ending.Lock()
		r.over = true
		r.ending.Unlock()
	}
}

func (r *request) close(origin serviceends.Origin) {
	r.ending.Lock()
	defer r.ending.Unlock()
	if r.over {
		return
	}
	r.over = true
	r.cancel(serviceends.ErrEnded)
	if tcp, ok := r.conn.(interface{ SetLinger(seconds int) error }); ok {
		_ = tcp.SetLinger(0)
	}
	_ = r.conn.Close()
	slog.Info(ClosedMessage, "pod", origin.Pod, "account", origin.Account)
}

// Look makes one reading for all open answers and closes those whose caller has ended.
func (a *Answers) Look(ctx context.Context) error {
	var asked []*request
	var origins []serviceends.Origin
	a.mu.Lock()
	for _, r := range a.open {
		for _, origin := range r.origins {
			asked, origins = append(asked, r), append(origins, origin)
		}
	}
	a.mu.Unlock()
	if len(origins) == 0 {
		return nil
	}
	reading, cancel := context.WithTimeout(ctx, ReadLimit)
	defer cancel()
	ended, err := a.ends.Ended(reading, origins...)
	if err != nil {
		return err
	}
	for i, gone := range ended {
		if gone {
			asked[i].close(origins[i])
		}
	}
	return nil
}

// Run makes a reading every Every until ctx ends. ctx outlives the last answer of the process, so that a
// process that is stopping still closes the answers of an ended caller.
func (a *Answers) Run(ctx context.Context) {
	tick := time.NewTicker(Every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := a.Look(ctx); err != nil && ctx.Err() == nil {
				slog.Error(UnreadMessage, "error", err)
			}
		}
	}
}
