package topics

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/visible"
)

// PrivateFor is how long one reading of the private projects may count, by each of two clocks: the monotonic one stands
// still while the machine sleeps, and the wall clock can be set back.
const PrivateFor = 60 * time.Second

const readFor = 5 * time.Second

// Private holds the last reading of the private projects. It counts only on the connection that made it.
type Private struct {
	clock  clock.Clock
	logger *slog.Logger

	mu   sync.Mutex
	last *reading
	said string
}

type reading struct {
	conn       *nats.Conn
	reconnects uint64
	began      time.Time
	ended      chan struct{}
	list       visible.PrivateList
	channels   map[string][]string
}

// NewPrivate holds no reading yet. Where the stored header of synced or of a delete does not show that Dispatch wrote it,
// logger gets one line, and another only for another fault or after a whole list in between.
func NewPrivate(c clock.Clock, logger *slog.Logger) *Private {
	return &Private{clock: c, logger: logger}
}

// List returns the last reading of the private projects, or a new one if that is older than PrivateFor or of another
// connection. Calls that come together share one reading. It has 5 seconds, so that it outlives one lost answer, which
// stores waits two seconds for. An unread list has the state visible.ListUnread. One without its key synced has
// visible.ListPartial, and so has one where the stored header of synced or of a delete does not show that Dispatch
// wrote it. Neither is held for the next call.
//
// List waits for at most half of the time that ctx has left, so that a store that does not answer holds up only the
// topics that need it, and not the whole call.
func (p *Private) List(ctx context.Context, conn *nats.Conn, store *stores.Store) visible.PrivateList {
	list, _ := p.Look(ctx, conn, store)
	return list
}

// Look is List with the Slack channels of each private project, from the same reading. A nil value means that they are
// not known. The map belongs to the reading, so nobody may change it.
func (p *Private) Look(ctx context.Context, conn *nats.Conn, store *stores.Store) (visible.PrivateList, map[string][]string) {
	r := p.reading(ctx, conn, store)
	select {
	case <-r.ended:
		return r.list, r.channels
	default:
	}
	if deadline, limited := ctx.Deadline(); limited {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Until(deadline)/2)
		defer cancel()
	}
	select {
	case <-r.ended:
		return r.list, r.channels
	case <-ctx.Done():
		return visible.PrivateList{State: visible.ListUnread}, nil
	}
}

func (p *Private) reading(ctx context.Context, conn *nats.Conn, store *stores.Store) *reading {
	reconnects, now := conn.Stats().Reconnects, p.clock.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last == nil || !p.last.counts(conn, reconnects, now) {
		p.last = &reading{conn: conn, reconnects: reconnects, began: now, ended: make(chan struct{})}
		go p.read(context.WithoutCancel(ctx), p.last, store)
	}
	return p.last
}

func (r *reading) counts(conn *nats.Conn, reconnects uint64, now time.Time) bool {
	if r.conn != conn || r.reconnects != reconnects {
		return false
	}
	if max(now.Sub(r.began), now.Round(0).Sub(r.began.Round(0))) > PrivateFor {
		return false
	}
	select {
	case <-r.ended:
		return r.list.State == visible.ListWhole
	default:
		return true
	}
}

func (p *Private) read(ctx context.Context, r *reading, store *stores.Store) {
	defer close(r.ended)
	ctx, cancel := context.WithTimeout(ctx, readFor)
	defer cancel()
	got, err := store.ReadPrivateProjects(ctx)
	switch {
	case err == nil:
		r.list, r.channels = visible.PrivateList{State: visible.ListWhole, Projects: got.Projects}, got.Channels
		p.unfinished(nil)
	case errors.Is(err, stores.ErrPrivateProjectsProvenance):
		r.list.State = visible.ListPartial
		p.unfinished(err)
	case errors.Is(err, stores.ErrPrivateProjectsUnsynced):
		r.list.State = visible.ListPartial
	}
}

func (p *Private) unfinished(err error) {
	why := ""
	if err != nil {
		why = err.Error()
	}
	p.mu.Lock()
	told := why == p.said
	p.said = why
	p.mu.Unlock()
	if !told && err != nil {
		p.logger.Warn("catch-up takes the list of private projects as unfinished, since Dispatch did not write one of its keys: topics and mail that name a project wait until Dispatch has written the list", "error", err)
	}
}
