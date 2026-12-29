package driver

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/sessionlog"
)

type lease struct {
	sid     uuid.UUID
	epoch   int64
	ctx     context.Context
	stop    context.CancelFunc
	lost    chan struct{}
	renewed chan struct{}
	once    sync.Once
	done    chan struct{}
}

func (d *Driver) hold(parent context.Context, sid uuid.UUID, epoch int64) *lease {
	ctx, stop := context.WithCancel(parent)
	l := &lease{
		sid: sid, epoch: epoch, ctx: ctx, stop: stop,
		lost: make(chan struct{}), renewed: make(chan struct{}, 1), done: make(chan struct{}),
	}
	go d.renew(l)
	return l
}

func (d *Driver) renew(l *lease) {
	defer close(l.done)
	c := d.cfg.Clock
	last := c.Now()
	for {
		wait := c.NewTimer(d.cfg.Renew)
		select {
		case <-l.ctx.Done():
			wait.Stop()
			return
		case <-wait.C():
		}
		deadline := last.Add(d.cfg.Stop)
		renewCtx, cancel := c.WithDeadline(l.ctx, deadline)
		err := d.cfg.Log.Renew(renewCtx, l.sid, l.epoch)
		cancel()
		switch {
		case err == nil:
			last = c.Now()
			select {
			case l.renewed <- struct{}{}:
			default:
			}
		case l.ctx.Err() != nil:
			return
		case errors.Is(err, sessionlog.ErrFenced), errors.Is(err, sessionlog.ErrNoSession), !c.Now().Before(deadline):
			d.cfg.Logger.Warn("driver: lease lost", "session", l.sid, "epoch", l.epoch, "since_renewal", c.Now().Sub(last).Round(time.Millisecond), "error", err)
			l.lose()
			return
		default:
			d.cfg.Logger.Warn("driver: renewal failed; trying again", "session", l.sid, "epoch", l.epoch, "error", err)
		}
	}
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
	<-l.done
}
