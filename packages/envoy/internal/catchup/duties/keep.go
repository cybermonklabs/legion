// Package duties does what one replica at a time does for all sessions.
//
// The replica that last wrote the key of a duty holds it. It writes the key every 5 seconds on the revision of its own
// last write, and stops the work 8 seconds after it sent its last good write, since others can have seen that write long
// before the answer came. Another replica takes the duty once it has seen the key stand still for 10 seconds. Each
// replica goes by its own clock alone, so their clocks may differ.
package duties

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

// LoginStands is the shortest time between two logins. Each new one ends the work that a duty does on the one before.
const LoginStands = 2 * time.Minute

const (
	lookEvery  = 2 * time.Second
	standsFor  = 10 * time.Second
	writeEvery = 5 * time.Second
	writeAgain = time.Second
	holdsFor   = 8 * time.Second
	workAgain  = 5 * time.Second

	leaseTimeout   = 3 * time.Second
	publishTimeout = time.Second
)

var (
	errTaken     = errors.New("another replica has written the duty's key")
	errStale     = errors.New("the last good write of the duty's key is 8 seconds old")
	errUncertain = errors.New("the write of the duty's key is not confirmed")
	errReplaced  = errors.New("another login stands")
)

type Settings struct {
	Clock  clock.Clock
	Logger *slog.Logger
	Places *stores.Places
	// Holder is the replica's word, 32 random hexadecimal digits. Where the key has it, the replica takes the duty at
	// once, since nobody else writes that word.
	Holder string
	// Hold gives the standing storage connections, and keeps their logins open until release is called. Once other
	// logins stand, the older ones are closed some seconds later, whoever still uses them.
	Hold func() (conns stores.Conns, release func())
	// Holds tells whether this replica holds the duty now, and Ran when a run ended.
	Holds func(name string, held bool)
	Ran   func(name string)
	// Open tells how many sessions the comparison has left open, 0 once none is.
	Open func(sessions int)
	// Unread tells once, when it begins, that nobody can tell who holds the duty.
	Unread func(name string, err error)
}

// Work runs until ctx ends or its duty is lost. An error is logged, and the work begins again after 5 seconds. It also
// begins again at once, with new stores and the same Held, when another login stands. A Work belongs to one Keep. Each
// of its passes takes a store of its own from open, since a store remembers that no leader answered (stores.New).
type Work func(ctx context.Context, open func() (*stores.Store, error), held *Held) error

// Keep does the duty name whenever this replica holds it, until ctx ends. It then leaves the key as it is, and another
// replica takes the duty 10 seconds later.
func Keep(ctx context.Context, s Settings, name string, work Work) {
	for {
		held, sent := s.take(ctx, name)
		if held == nil {
			return
		}
		s.hold(ctx, held, sent, work)
	}
}

func (s Settings) on(ctx context.Context, limit time.Duration, call func(ctx context.Context, store *stores.Store) error) error {
	conns, release := s.Hold()
	defer release()
	store, err := stores.New(conns, s.Places, stores.Duties, new(bus.LeaderAsks))
	if err != nil {
		return err
	}
	ctx, cancel := clock.WithShownTimeout(s.Clock, ctx, limit)
	defer cancel()
	return call(ctx, store)
}

func (s Settings) take(ctx context.Context, name string) (held *Held, sent time.Time) {
	type version struct {
		store string
		seq   uint64
	}
	var last version
	var since time.Time
	failing := false
	for {
		err := s.on(ctx, leaseTimeout, func(ctx context.Context, store *stores.Store) error {
			at, duty, err := store.ReadDuty(ctx, name)
			if err != nil {
				return err
			}
			now := s.Clock.Now()
			if read := (version{at.StoreID, at.Value.Seq}); read != last {
				last, since = read, now
			}
			if duty.Holder != "" && duty.Holder != s.Holder && now.Sub(since) < standsFor {
				return nil
			}
			duty.Holder, duty.Since = s.Holder, now.UnixMilli()
			got, err := store.WriteDuty(ctx, publishTimeout, at, duty, false)
			if got.Operation != stores.Stored {
				return err
			}
			held, sent = &Held{settings: s, name: name, at: written(at, got), duty: duty}, now
			return nil
		})
		if held != nil {
			return held, sent
		}
		if err != nil && !failing && ctx.Err() == nil {
			s.Unread(name, err)
		}
		failing = err != nil
		if s.Clock.Sleep(ctx, lookEvery) != nil {
			return nil, time.Time{}
		}
	}
}

func (s Settings) hold(ctx context.Context, held *Held, sent time.Time, work Work) {
	leased, end := context.WithCancelCause(ctx)
	defer end(nil)
	held.end = end
	held.expires = s.Clock.AfterFunc(sent.Add(holdsFor).Sub(s.Clock.Now()), func() { end(errStale) })
	defer held.expires.Stop()
	s.Logger.Info("catch-up holds a duty", "duty", held.name)
	s.Holds(held.name, true)
	defer s.Holds(held.name, false)
	var working sync.WaitGroup
	working.Go(func() { s.keepWorking(leased, held, work) })
	s.keepWriting(leased, held, sent)
	working.Wait()
	if ctx.Err() == nil {
		s.Logger.Warn("catch-up has lost a duty", "duty", held.name, "error", context.Cause(leased))
	}
}

func (s Settings) keepWriting(ctx context.Context, held *Held, sent time.Time) {
	next := sent.Add(writeEvery)
	for s.Clock.Sleep(ctx, next.Sub(s.Clock.Now())) == nil {
		next = s.Clock.Now().Add(writeEvery)
		if err := held.Note(ctx, func(*stores.Duty) {}); err != nil && ctx.Err() == nil {
			s.Logger.Warn("catch-up could not write the key of a duty", "duty", held.name, "error", err)
			next = s.Clock.Now().Add(writeAgain)
		}
	}
}

func (s Settings) keepWorking(ctx context.Context, held *Held, work Work) {
	for ctx.Err() == nil {
		err := s.workOnLogin(ctx, held, work)
		if errors.Is(err, errReplaced) {
			continue
		}
		if err != nil && ctx.Err() == nil {
			s.Logger.Error("catch-up begins the work of a duty again", "duty", held.name, "error", err)
		}
		_ = s.Clock.Sleep(ctx, workAgain)
	}
}

func (s Settings) workOnLogin(ctx context.Context, held *Held, work Work) error {
	conns, release := s.Hold()
	defer release()
	ctx, stop := context.WithCancelCause(ctx)
	var watching sync.WaitGroup
	defer watching.Wait()
	defer stop(nil)
	watching.Go(func() {
		for s.Clock.Sleep(ctx, lookEvery) == nil {
			standing, release := s.Hold()
			release()
			if standing != conns {
				stop(errReplaced)
				return
			}
		}
	})
	err := work(ctx, func() (*stores.Store, error) { return stores.New(conns, s.Places, stores.Duties, new(bus.LeaderAsks)) }, held)
	if errors.Is(context.Cause(ctx), errReplaced) {
		return errReplaced
	}
	return err
}

// Held is a duty that this replica holds. Its key has one writer.
type Held struct {
	settings Settings
	name     string
	end      context.CancelCauseFunc
	expires  clock.Timer

	mu     sync.Mutex
	at     stores.Record
	duty   stores.Duty
	unsure bool
}

// Duty is the value of the last good write.
func (h *Held) Duty() stores.Duty {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.duty
}

// Note changes the duty's key on the lease's own revision. It can call change twice, each time with the stored value.
// After an error the key can hold the change or not. A write waits 1 second for its answer and both together 3, so that
// there is time for the second.
func (h *Held) Note(ctx context.Context, change func(*stores.Duty)) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.settings.on(ctx, leaseTimeout, func(ctx context.Context, store *stores.Store) error {
		err := h.write(ctx, store, change)
		if err != nil && ctx.Err() == nil && !errors.Is(err, errTaken) {
			err = h.write(ctx, store, change)
		}
		return err
	})
}

func (h *Held) write(ctx context.Context, store *stores.Store, change func(*stores.Duty)) error {
	if h.unsure {
		at, duty, err := store.ReadDuty(ctx, h.name)
		if err != nil {
			return err
		}
		if duty.Holder != h.settings.Holder {
			h.end(errTaken)
			return errTaken
		}
		h.at, h.duty, h.unsure = at, duty, false
	}
	duty := h.duty
	change(&duty)
	sent := h.settings.Clock.Now()
	got, err := store.WriteDuty(ctx, publishTimeout, h.at, duty, false)
	if got.Operation != stores.Stored {
		h.unsure = true
		return cmp.Or(err, got.WriteError, errUncertain)
	}
	h.at, h.duty = written(h.at, got), duty
	h.expires.ResetAt(sent.Add(holdsFor))
	return nil
}

func (h *Held) ran() { h.settings.Ran(h.name) }

func written(at stores.Record, got stores.RecordWrite) stores.Record {
	if got.Current.Key != "" {
		return got.Current
	}
	at.Value.Seq = got.Revision
	return at
}
