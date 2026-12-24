package driver

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// lease is a held session lease. ctx ends when the lease is lost or let go, so a model call, an
// executor command or a write under it stops; lost closes only when it is lost. renewed coalesces
// successful renewals because one read sees the current registry.
type lease struct {
	sid     uuid.UUID
	epoch   int64
	ctx     context.Context
	stop    context.CancelFunc
	lost    chan struct{}
	renewed chan struct{}
	once    sync.Once
	r       *renewer
	// last is when the newest renewal that landed was sent, or when the Acquire that took the
	// lease was: the database runs the lease from when that statement ran, which is no earlier,
	// so Stop counted from last ends before the lease does. Only the renewer reads it once the
	// lease is registered.
	last time.Time
}

// renewer is the one goroutine of a driver that renews every lease it holds, in one
// sessionlog.Log.Renew per interval: a driver that holds many sessions pays one transaction a
// renewal, not one per session. It runs while the driver holds a lease.
type renewer struct {
	mu      sync.Mutex
	held    map[*lease]struct{}
	running bool
	// left wakes the renewer when a lease ends, so a driver that let go of every lease stops
	// renewing at once rather than at its next interval.
	left chan struct{}
	// cancel ends the renewal under way, nil when none is: the end of the last held lease calls
	// it, so a renewal to a database that stopped answering keeps no driver waiting.
	cancel context.CancelFunc
}

// hold registers the lease of epoch, whose Acquire was sent at taken, with the driver's renewer,
// which renews it every Renew. A renewal the log refuses (the lease expired, was released or
// taken) loses it at once; a lease that Stop finds without a renewal since the send of the last
// one that landed, or since the Acquire, is lost then, whether or not a renewal is under way.
func (d *Driver) hold(parent context.Context, sid uuid.UUID, epoch int64, taken time.Time) *lease {
	ctx, stop := context.WithCancel(parent)
	l := &lease{
		sid: sid, epoch: epoch, ctx: ctx, stop: stop,
		lost: make(chan struct{}), renewed: make(chan struct{}, 1), last: taken, r: &d.renewer,
	}
	r := &d.renewer
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.held == nil {
		r.held, r.left = map[*lease]struct{}{}, make(chan struct{}, 1)
	}
	r.held[l] = struct{}{}
	if !r.running {
		r.running = true
		d.wg.Add(1)
		go d.renew()
	}
	return l
}

// renew renews the held leases every Renew, and wakes as well at the earliest Stop a lease reaches
// without a renewal, to lose it then rather than at the next interval. It returns once the driver
// holds no lease.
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

// renewBatch renews batch in one Renew, bounded by the earliest Stop among its leases.
func (d *Driver) renewBatch(batch []*lease) {
	if len(batch) == 0 {
		return
	}
	c := d.cfg.Clock
	held := make([]sessionlog.Held, len(batch))
	deadline := batch[0].last.Add(d.cfg.Stop)
	for i, l := range batch {
		held[i] = sessionlog.Held{Session: l.sid, Epoch: l.epoch}
		deadline = earliest(deadline, l.last.Add(d.cfg.Stop))
	}
	ctx, cancel := c.WithDeadline(context.Background(), deadline)
	r := &d.renewer
	r.mu.Lock()
	r.cancel = cancel
	if len(r.held) == 0 {
		cancel()
	}
	r.mu.Unlock()
	// The database runs each renewed lease from when the statement ran, at or after this.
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
	for _, l := range batch {
		if _, held := r.held[l]; !held {
			continue
		}
		if refused[l.sid] {
			delete(r.held, l)
			d.cfg.Logger.Warn("driver: lease lost: the log refused its renewal", "session", l.sid, "epoch", l.epoch)
			l.lose()
			continue
		}
		l.last = sent
		select {
		case l.renewed <- struct{}{}:
		default:
		}
	}
}

func earliest(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// lose marks the lease lost and ends its context.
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

// end stops the lease's work and its renewals.
func (l *lease) end() {
	l.stop()
	l.r.mu.Lock()
	delete(l.r.held, l)
	if len(l.r.held) == 0 && l.r.cancel != nil {
		l.r.cancel()
	}
	l.r.mu.Unlock()
	select {
	case l.r.left <- struct{}{}:
	default:
	}
}
