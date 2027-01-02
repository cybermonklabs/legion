package driver

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

type lease struct {
	sid             uuid.UUID
	epoch           int64
	ctx             context.Context
	stop            context.CancelFunc
	lost            chan struct{}
	renewed         chan struct{}
	once            sync.Once
	r               *renewer
	suspect         bool
	last            time.Time
	resumed, stored bool
	changed, landed uint64
	stores          chan struct{}
	slot            slot
	admit           *admission
}

type renewer struct {
	mu      sync.Mutex
	held    map[*lease]struct{}
	running bool
	left    chan struct{}
	now     chan struct{}
	cancel  context.CancelFunc
}

func (d *Driver) hold(parent context.Context, sid uuid.UUID, taken sessionlog.Taken, at time.Time, held slot) *lease {
	ctx, stop := context.WithCancel(parent)
	l := &lease{
		sid: sid, epoch: taken.Epoch, suspect: taken.Suspect, ctx: ctx, stop: stop,
		lost: make(chan struct{}), renewed: make(chan struct{}, 1), last: at, r: &d.renewer,
		stores: make(chan struct{}), slot: held, admit: &d.admit,
	}
	r := &d.renewer
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.held == nil {
		r.held, r.left, r.now = map[*lease]struct{}{}, make(chan struct{}, 1), make(chan struct{}, 1)
	}
	r.held[l] = struct{}{}
	if !r.running {
		r.running = true
		d.wg.Add(1)
		go d.renew()
	}
	return l
}

func (d *Driver) renew() {
	defer d.wg.Done()
	c, r := d.cfg.Clock, &d.renewer
	due := c.Now().Add(d.cfg.Renew)
	for {
		r.mu.Lock()
		if len(r.held) == 0 {
			r.running = false
			r.mu.Unlock()
			return
		}
		wake := due
		for l := range r.held {
			wake = earliest(wake, l.last.Add(d.cfg.Stop))
		}
		r.mu.Unlock()
		if wait := wake.Sub(c.Now()); wait > 0 {
			timer := c.NewTimer(wait)
			select {
			case <-timer.C():
			case <-r.left:
				timer.Stop()
				continue
			case <-r.now:
				timer.Stop()
				due = c.Now()
			}
		}
		now := c.Now()
		var batch []*lease
		r.mu.Lock()
		for l := range r.held {
			switch {
			case l.ctx.Err() != nil:
				delete(r.held, l)
			case !now.Before(l.last.Add(d.cfg.Stop)):
				delete(r.held, l)
				d.cfg.Logger.Warn("driver: lease lost: no renewal landed within Stop", "session", l.sid, "epoch", l.epoch,
					"since_renewal", now.Sub(l.last).Round(time.Millisecond))
				l.lose()
			case !now.Before(due):
				batch = append(batch, l)
			}
		}
		r.mu.Unlock()
		if now.Before(due) {
			continue
		}
		due = now.Add(d.cfg.Renew)
		d.renewBatch(batch)
	}
}

func (d *Driver) renewBatch(batch []*lease) {
	if len(batch) == 0 {
		return
	}
	c := d.cfg.Clock
	held := make([]sessionlog.Held, len(batch))
	changes := make([]uint64, len(batch))
	deadline := batch[0].last.Add(d.cfg.Stop)
	r := &d.renewer
	r.mu.Lock()
	for i, l := range batch {
		held[i] = sessionlog.Held{Session: l.sid, Epoch: l.epoch, Resumed: l.resumed}
		changes[i] = l.changed
		deadline = earliest(deadline, l.last.Add(d.cfg.Stop))
	}
	r.mu.Unlock()
	ctx, cancel := c.WithDeadline(context.Background(), deadline)
	r.mu.Lock()
	r.cancel = cancel
	if len(r.held) == 0 {
		cancel()
	}
	r.mu.Unlock()
	sent := c.Now()
	fenced, err := d.cfg.Log.Renew(ctx, held...)
	r.mu.Lock()
	r.cancel = nil
	r.mu.Unlock()
	cancel()
	if err != nil {
		d.cfg.Logger.Warn("driver: renewal failed; trying again", "leases", len(batch), "error", err)
		return
	}
	refused := make(map[uuid.UUID]bool, len(fenced))
	for _, sid := range fenced {
		refused[sid] = true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, l := range batch {
		if _, ok := r.held[l]; !ok {
			continue
		}
		if refused[l.sid] {
			delete(r.held, l)
			d.cfg.Logger.Warn("driver: lease lost: the log refused its renewal", "session", l.sid, "epoch", l.epoch)
			l.lose()
			continue
		}
		l.last = sent
		if changes[i] > l.landed {
			l.landed, l.stored = changes[i], held[i].Resumed
			close(l.stores)
			l.stores = make(chan struct{})
			if l.stored && l.landed == l.changed {
				l.admit.leave(l.slot)
				l.slot = noSlot
			}
		}
		select {
		case l.renewed <- struct{}{}:
		default:
		}
	}
}

func (l *lease) mark(ctx context.Context) error {
	change := l.setResumed(true)
	if !l.suspect {
		return nil
	}
	return l.store(ctx, change)
}

func (l *lease) unmark(ctx context.Context) error {
	r := l.r
	r.mu.Lock()
	if !l.resumed {
		r.mu.Unlock()
		return nil
	}
	if l.slot == noSlot {
		r.mu.Unlock()
		want := shared
		if l.suspect {
			want = exclusive
		}
		if err := l.admit.enter(ctx, want); err != nil {
			return err
		}
		r.mu.Lock()
		l.slot = want
	}
	l.resumed = false
	l.changed++
	change := l.changed
	r.mu.Unlock()
	return l.store(ctx, change)
}

func (l *lease) setResumed(resumed bool) uint64 {
	l.r.mu.Lock()
	defer l.r.mu.Unlock()
	if l.resumed != resumed {
		l.resumed = resumed
		l.changed++
	}
	return l.changed
}

func (l *lease) store(ctx context.Context, change uint64) error {
	select {
	case l.r.now <- struct{}{}:
	default:
	}
	for {
		l.r.mu.Lock()
		landed, stores := l.landed, l.stores
		l.r.mu.Unlock()
		if landed >= change {
			return nil
		}
		select {
		case <-stores:
		case <-l.lost:
			return errLeaseLost
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (l *lease) markStored() bool {
	l.r.mu.Lock()
	defer l.r.mu.Unlock()
	return l.stored && l.landed == l.changed
}

func earliest(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func (l *lease) lose() {
	l.once.Do(func() { close(l.lost) })
	l.stop()
}

func (l *lease) isLost() bool {
	select {
	case <-l.lost:
		return true
	default:
		return false
	}
}

func (l *lease) end() {
	l.stop()
	l.r.mu.Lock()
	delete(l.r.held, l)
	if len(l.r.held) == 0 && l.r.cancel != nil {
		l.r.cancel()
	}
	l.admit.leave(l.slot)
	l.slot = noSlot
	l.r.mu.Unlock()
	select {
	case l.r.left <- struct{}{}:
	default:
	}
}
