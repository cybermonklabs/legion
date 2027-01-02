package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/controller"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

const (
	controllerStartFirst = time.Second
	controllerStartMost  = time.Minute
)

// controllerByCommand records the session of a controller that the launcher runs, and tells the launcher that the
// session of the generation is registered: start gives that word. The launcher then gives the controller its start, once
// in the generation, as the agent's own prompt. A restarted daemon gives the word again, which changes nothing.
type controllerByCommand struct {
	records api.ControllerStore
	lock    sync.Locker
	revoke  func(generation uint64)
	start   func(ctx context.Context, token claim.Token, generation uint64) error
	opened  <-chan struct{}

	launch, registration uint64
	confirmed            uint64
	told, telling        uint64
	gap, again           time.Duration
}

func (k *controllerKeeper) openByCommand(ctx context.Context, m *supervise.Machine) error {
	by := k.byCommand
	if by == nil || !m.TakesTasksByCommand() {
		return nil
	}
	c, err := by.record(ctx, k.project, m)
	if c.Session == "" {
		return nil
	}
	if by.confirmed != c.Generation {
		k.confirmLaunch(c)
		by.confirmed = c.Generation
	}
	if err != nil {
		by.later()
		return err
	}
	return k.startByCommand(ctx, m, c)
}

func (by *controllerByCommand) record(ctx context.Context, project string, m *supervise.Machine) (supervise.Claim, error) {
	by.lock.Lock()
	defer by.lock.Unlock()
	c := m.Claim()
	if c.Session == "" {
		return c, nil
	}
	held, _, err := by.records.Controller(ctx, project)
	if err != nil {
		return c, fmt.Errorf("read the record of the controller that the daemon launched: %w", err)
	}
	resumed := by.launch != 0 && by.launch != c.Generation && by.registration == held.Generation
	if held.Session == c.Session && !resumed {
		by.launch, by.registration = c.Generation, held.Generation
		return c, nil
	}
	if _, err := api.RecordLaunchedController(ctx, by.records, project, c.Session, controller.UnheldCapability(), api.DaemonAPIVersion(), func(generation uint64) {
		by.registration = generation
		by.revoke(generation)
	}); err != nil {
		return c, fmt.Errorf("record session %s of the controller that the daemon launched: %w", c.Session, err)
	}
	by.launch = c.Generation
	return c, nil
}

// startByCommand gives the controller's launcher the word that the session of this generation is registered, until the
// launcher takes it. A launcher of an earlier release takes no such word: it is asked once in the generation, and its
// controller gets no start.
func (k *controllerKeeper) startByCommand(ctx context.Context, m *supervise.Machine, c supervise.Claim) error {
	by := k.byCommand
	if by.told == c.Generation {
		return nil
	}
	if by.telling != c.Generation {
		by.telling, by.gap = c.Generation, 0
	}
	given := false
	err := m.SendReportReturn(ctx, "", c.Generation, c.Session, func() error {
		given = true
		return by.start(ctx, c.Token, c.Generation)
	})
	switch {
	case err == nil && given:
		by.told, by.gap = c.Generation, 0
		k.log.Info("controller: told the controller's launcher that its session is registered, so it gives the controller its start",
			"claim", c.Token, "generation", c.Generation, "session", c.Session)
		return nil
	case errors.Is(err, runtime.ErrOrderNotTaken):
		by.told, by.gap = c.Generation, 0
		k.log.Warn("controller: the controller's launcher takes no word that its session is registered, so the controller gets no start; update the launcher",
			"claim", c.Token, "generation", c.Generation, "session", c.Session, "error", err)
		return nil
	}
	by.later()
	if err != nil && !errors.Is(err, supervise.ErrMachineBusy) {
		k.log.Warn("controller: could not tell the controller's launcher that its session is registered; trying again", "claim", c.Token,
			"generation", c.Generation, "session", c.Session, "retryIn", by.again, "error", err)
	}
	return nil
}

func (by *controllerByCommand) later() {
	by.gap = min(max(2*by.gap, controllerStartFirst), controllerStartMost)
	by.again = by.gap
}

func (k *controllerKeeper) opensByCommand(s *supervision, w *workflowRuntime, records api.ControllerStore, lock *sync.Mutex) {
	launcher, ok := s.supervisor.deps.Runtime.(taskway.Launcher)
	if s.plan.agentRuns == nil || s.agentRuns == nil || !ok || w == nil {
		return
	}
	orders := taskway.Orders{Runs: s.agentRuns, Launcher: launcher}
	k.byCommand = &controllerByCommand{records: records, lock: lock, revoke: w.grants.RevokeControllersBelow,
		start: orders.ControllerStart, opened: s.plan.agentRuns.controllerOpened}
}

func (t *taskwayRuns) opensController(c supervise.Claim) {
	if c.Role != claim.RoleController {
		return
	}
	select {
	case t.controllerOpened <- struct{}{}:
	default:
	}
}
