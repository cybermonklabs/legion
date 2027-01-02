package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/controller"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const (
	controllerStartFirst = time.Second
	controllerStartMost  = time.Minute
)

type controllerByCommand struct {
	records api.ControllerStore
	lock    sync.Locker
	revoke  func(generation uint64)
	send    func(context.Context, notify.Message) error
	sender  string
	opened  <-chan struct{}

	looked               bool
	found                uint64
	launch, registration uint64
	confirmed            uint64
	told, telling        uint64
	gap, again           time.Duration
}

func (by *controllerByCommand) look(c supervise.Claim) {
	if by.looked {
		return
	}
	by.looked = true
	switch c.State {
	case supervise.StateReady, supervise.StateWorking, supervise.StateIdle:
		by.found = c.Generation
	}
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

func (k *controllerKeeper) startByCommand(ctx context.Context, m *supervise.Machine, c supervise.Claim) error {
	by := k.byCommand
	if by.told == c.Generation {
		return nil
	}
	if by.telling != c.Generation {
		if c.Generation == by.found && c.State != supervise.StateReady {
			by.told = c.Generation
			return nil
		}
		by.telling, by.gap = c.Generation, 0
	}
	sent := false
	err := m.SendReportReturn(ctx, "", c.Generation, c.Session, func() error {
		sent = true
		return by.send(ctx, notify.Message{Target: c.Session, SourceSession: by.sender, Text: ControllerStartMessage,
			IdempotencyKey: fmt.Sprintf("legion-controller-start/%s/%s/%d", c.Token, c.Session, c.Generation), LiveOnly: true})
	})
	if err == nil && sent {
		by.told, by.gap = c.Generation, 0
		k.log.Info("controller: sent the controller its start message", "claim", c.Token, "generation", c.Generation, "session", c.Session)
		return nil
	}
	by.later()
	if err != nil && !errors.Is(err, supervise.ErrMachineBusy) {
		k.log.Warn("controller: could not send the controller its start message; trying again", "claim", c.Token,
			"generation", c.Generation, "session", c.Session, "retryIn", by.again, "error", err)
	}
	return nil
}

func (by *controllerByCommand) later() {
	by.gap = min(max(2*by.gap, controllerStartFirst), controllerStartMost)
	by.again = by.gap
}

func (k *controllerKeeper) opensByCommand(s *supervision, w *workflowRuntime, records api.ControllerStore, lock *sync.Mutex) {
	if s.plan.agentRuns == nil || w == nil || w.outbox == nil {
		return
	}
	k.byCommand = &controllerByCommand{records: records, lock: lock, revoke: w.grants.RevokeControllersBelow,
		send: w.outbox.reportSender, sender: dispatch.DaemonSession(w.dispatchProject), opened: s.plan.agentRuns.controllerOpened}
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
