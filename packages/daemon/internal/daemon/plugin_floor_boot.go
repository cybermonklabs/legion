package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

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

func olderPluginTaskEventID(c supervise.Claim, floor int) string {
	return fmt.Sprintf("older-plugin-task:%s:%d:%d", c.Token, c.Generation, floor)
}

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
