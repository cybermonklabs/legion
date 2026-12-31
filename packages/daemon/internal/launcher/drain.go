package launcher

import (
	"context"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// notifyTerm makes each SIGTERM the process gets arrive on terms in place of its default stop, until
// stop is called. A test gives actorSignals in place of os/signal.
func (c Config) notifyTerm() (terms <-chan os.Signal, stop func()) {
	caught := make(chan os.Signal, 1)
	if c.actorSignals != nil {
		return caught, c.actorSignals(caught)
	}
	signal.Notify(caught, syscall.SIGTERM)
	return caught, func() { signal.Stop(caught) }
}

// drainer reports each SIGTERM an actor's launcher gets, which Agent Substrate sends PID 1 when it
// drains or ends the actor's worker, to the actor's owner as launcher_drain on the actor link, so
// that the owner can save the actor before the worker goes. It stops nothing: every role keeps
// running, and SIGINT, or the owner, stops the launcher.
type drainer struct {
	link *poolLink
	logf func(format string, args ...any)

	mu       sync.Mutex
	managers []*manager
}

// setManagers gives the drainer the roles' managers, once the adoption has named them, so that a
// drain counts their running turns.
func (d *drainer) setManagers(managers []*manager) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.managers = managers
}

// activeTurns counts the roles whose agent child runs.
func (d *drainer) activeTurns() int {
	d.mu.Lock()
	managers := d.managers
	d.mu.Unlock()
	active := 0
	for _, m := range managers {
		m.mu.Lock()
		if m.child != nil {
			active++
		}
		m.mu.Unlock()
	}
	return active
}

// serve sends a drain for each SIGTERM on terms until ctx ends, and answers a channel closed once it
// has returned. A drain the link cannot send now is kept for its next connection (poolLink.sendDrain).
func (d *drainer) serve(ctx context.Context, terms <-chan os.Signal) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-terms:
			}
			drain := shimwire.LauncherDrain{Reason: shimwire.LauncherDrainSIGTERM, ActiveTurns: d.activeTurns()}
			switch sent, err := d.link.sendDrain(drain); {
			case err != nil:
				d.logf("launcher: SIGTERM: launcher_drain could not be sent: %v; it is sent at the next actor connection whose daemon takes it; every role keeps running", err)
			case sent:
				d.logf("launcher: SIGTERM: sent launcher_drain (%d active turns); every role keeps running", drain.ActiveTurns)
			default:
				d.logf("launcher: SIGTERM: no actor connection whose daemon takes launcher_drain is open; it is sent at the next one; every role keeps running")
			}
		}
	}()
	return done
}
