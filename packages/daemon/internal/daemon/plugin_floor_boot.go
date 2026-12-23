package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// raisePluginFloors is the boot's step for each session still on a plugin older than the floor a
// phase worker's task needs (api.TaskPluginFloor): such a plugin does not ask the daemon for a
// task its agent missed, and the daemon sends no task again because an agent is silent, so the
// session must be restarted onto a plugin that asks, and its recorded task goes with that restart.
// Each live claim of an issue's role whose registered plugin contract is below the floor and that
// is up between turns (ready or idle) is given its recorded task with the floor:
//
//   - a pending task no turn has confirmed is given the floor where it is a task of the step the
//     claim owes now (supervise's RaisePluginFloor, which judges that under the machine's lock), so
//     it is sent only to a process on a plugin that meets it, and goes with the restart; any other
//     pending task (an operator's, or news alone) is left to go to the older plugin as it would;
//   - a claim holding no task is queued, with the floor, the task the plugin's ask would answer it,
//     the resume task of the phase it owes or the owner step of the acceptance it owes
//     (intake.OlderPluginTask, applied by olderPluginTasks);
//   - a claim holding a task a turn confirmed goes to that same fact, which queues it nothing
//     (the workflow's olderPluginTask passes over a claim that holds a task): its task is retired
//     when its turn ends, and the stale-plugin lane's relaunch, whose ready's catch-up tells an
//     owed owner step, moves its plugin.
//
// The floor itself then holds the task back from the older plugin and the restart brings it
// (supervise's gatePluginTask). A claim in a turn is left for that turn's end; a claim that has not
// registered, or registered at or above the floor, is left alone. A failure is logged, and the
// next boot reads the claims again.
//
// The API starts only once the boot's steps return, so the pass is bounded as a whole by bound
// (the boot's budget, bootTimeout, at the boot), and each machine call and each fact by
// bootCallBound inside it, whatever the fleet's size: every live claim on an older plugin
// qualifies at the boot of the release that raises the floor. One line names how many claims the
// pass did not reach within its bound; the next boot reads them. A stop of the daemon during the
// pass ends it quietly.
func (s *supervision) raisePluginFloors(claims []supervise.Claim, bound time.Duration) {
	pass, end := context.WithTimeout(pg.Worker(s.supervisor.ctx, pg.ClassSupervise), bound)
	defer end()
	floor := api.TaskPluginFloor()
	var owed []supervise.Claim
	for i, c := range claims {
		if err := pass.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				s.log.Warn("supervise: the boot's plugin-floor pass reached its bound; the claims it did not read wait for the next boot",
					"unread", len(claims)-i, "bound", bound)
			}
			return
		}
		if c.Issue == "" || c.Role == "" || c.Role == claim.RoleController || c.Session == "" || !c.NeedsPluginContract(floor) ||
			(c.State != supervise.StateReady && c.State != supervise.StateIdle) {
			continue
		}
		if p := c.Pending; supervise.HoldsTask(p) && p.ConfirmedAt.IsZero() {
			m, supervised := s.supervisor.Machine(c.Token)
			if !supervised || p.Phase == "" || p.NewsOnly {
				continue
			}
			call, done := context.WithTimeout(pass, bootCallBound(pass))
			err := m.RaisePluginFloor(call, floor, p.ID)
			done()
			if err != nil && pass.Err() == nil {
				s.log.Warn("supervise: the boot could not give an older plugin's pending task the plugin floor; the next boot tries again",
					"claim", c.Token, "pluginContract", c.PluginContract, "floor", floor, "error", err)
			}
			continue
		}
		owed = append(owed, c)
	}
	if len(owed) > 0 && s.olderPluginTasks != nil {
		s.olderPluginTasks(pass, owed, floor)
	}
}

// olderPluginTaskEventID is the identity of one boot's step for c below floor: the claim, its
// launch and the floor, so one launch below one floor queues its task once, however many boots
// read it, and a relaunch or a raised floor is a step of its own.
func olderPluginTaskEventID(c supervise.Claim, floor int) string {
	return fmt.Sprintf("older-plugin-task:%s:%d:%d", c.Token, c.Generation, floor)
}

// olderPluginTasks applies, for each of claims, the intake.OlderPluginTask the boot's step owes
// it (supervision.raisePluginFloors), under the source a claim's own facts take (terminalSource),
// each on its own and each bounded by bootCallBound inside ctx; a fact applied already is skipped
// under the fact lock (intake.ApplyFact). A failure is logged and leaves the rest to their turn;
// once ctx's bound passes, the claims left wait for the next boot, as they do, quietly, on a stop.
func (w *workflowRuntime) olderPluginTasks(ctx context.Context, claims []supervise.Claim, floor int) {
	for i, c := range claims {
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				w.log.Warn("the workflow's plugin-floor tasks reached the boot's bound; the claims left wait for the next boot", "unapplied", len(claims)-i)
			}
			return
		}
		fact := intake.OlderPluginTask{Issue: c.Issue, Role: c.Role, Claim: c.Token, Run: c.ServingRun()}
		call, done := context.WithTimeout(ctx, bootCallBound(ctx))
		_, err := intake.ApplyFact(call, w.pool, terminalSource, olderPluginTaskEventID(c, floor), fact, w.handlers...)
		done()
		if err != nil && ctx.Err() == nil {
			w.log.Warn("the workflow could not queue an older plugin's task with the plugin floor; the next boot tries again",
				"claim", c.Token, "floor", floor, "error", err)
		}
	}
}
