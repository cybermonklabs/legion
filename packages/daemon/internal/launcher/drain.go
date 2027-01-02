package launcher

import (
	"context"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func (c Config) notifyTerm() (terms <-chan os.Signal, stop func()) {
	if c.Terms != nil {
		return c.Terms, func() {}
	}
	caught := make(chan os.Signal, 1)
	if c.actorSignals != nil {
		return caught, c.actorSignals(caught)
	}
	signal.Notify(caught, syscall.SIGTERM)
	return caught, func() { signal.Stop(caught) }
}

type drainer struct {
	link *poolLink
	logf func(format string, args ...any)

	mu       sync.Mutex
	managers []*manager
}

func (d *drainer) setManagers(managers []*manager) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.managers = managers
}

func (d *drainer) activeTurns() int {
	d.mu.Lock()
	managers := d.managers
	d.mu.Unlock()
	active := 0
	for _, m := range managers {
		m.mu.Lock()
		if c := m.child; c != nil && (c.shimRun || c.agentRun != nil && c.agentRun.Turn != "") {
			active++
		}
		m.mu.Unlock()
	}
	return active
}

// serve reports each SIGTERM as a drain on the actor link. The link keeps the notice until its
// daemon answers that it has it, and counts the active turns each time it writes the notice.
func (d *drainer) serve(ctx context.Context, terms <-chan os.Signal) <-chan struct{} {
	d.link.countTurns(d.activeTurns)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-terms:
			}
			switch drain, sent, err := d.link.sendDrain(shimwire.LauncherDrainSIGTERM); {
			case err != nil:
				d.logf("launcher: SIGTERM: launcher_drain %s could not be sent: %v; it is sent at the next actor connection whose daemon takes it; every role keeps running", drain.ID, err)
			case sent:
				d.logf("launcher: SIGTERM: sent launcher_drain %s (%d active turns); it is kept until the daemon answers that it has it; every role keeps running", drain.ID, drain.ActiveTurns)
			default:
				d.logf("launcher: SIGTERM: no actor connection whose daemon takes launcher_drain is open; launcher_drain %s is sent at the next one; every role keeps running", drain.ID)
			}
		}
	}()
	return done
}
