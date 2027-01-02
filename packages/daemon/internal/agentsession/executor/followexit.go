//go:build linux

package executor

import (
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
)

// exitPoll is how often the executor asks the reaper what became of an attempt's child. The
// reaper answers from its own record, so this is a read of a durable fact and not a wait on a
// process this executor does not own.
const exitPoll = 20 * time.Millisecond

// followExit waits for the reaper to report what became of the attempt's child. It never waits on
// the process itself: the child belongs to the reaper, so only the reaper can reap it, and this
// executor would otherwise be waiting on a process that is not its child.
//
// A reaper that cannot be reached is not an exit. The follower keeps asking rather than treating
// silence as an ending, because an ending is what releases the call, and releasing a call whose
// tool may still be running is the one answer that cannot be taken back.
func (e *Executor) followExit(gen *generation, attempt uuid.UUID) {
	diagT, polls := time.Now(), 0
	for {
		select {
		case <-e.ctx.Done():
			return
		default:
		}
		polls++
		exit, found, err := gen.launcher.Exit(attempt)
		switch {
		case err == nil && found:
			diagPhase("exit.follow", diagT)
			diagCount("exit.polls", polls)
			if exit.Unknown {
				// The reaper waited but could not read the status. The call ends — the child is
				// gone — and the unknown is recorded rather than dressed as a clean exit.
				e.cfg.Logf("executor: the reaper could not read how attempt %s ended", attempt)
			}
			return
		case err == nil:
			// Still running.
		case errors.Is(err, reaper.ErrNoAnswer):
			// A reaper that did not answer in time is not an ended child. Ask again.
		default:
			e.cfg.Logf("executor: ask the reaper about attempt %s: %v", attempt, err)
		}
		select {
		case <-e.ctx.Done():
			return
		case <-time.After(exitPoll):
		}
	}
}
