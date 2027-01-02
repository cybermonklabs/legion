package daemon

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/controller"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	controllerRecordFirst = time.Second
	controllerRecordMost  = time.Minute
)

// controllerByCommand records the session of the controller that the daemon launched by command and
// confirms its launch. The daemon sends that controller no start message: its only automatic work
// is its three feeds, and every message a person or an agent sends it.
type controllerByCommand struct {
	records api.ControllerStore
	lock    sync.Locker
	revoke  func(generation uint64)
	opened  <-chan struct{}

	launch, registration uint64
	confirmed            uint64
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
	by.gap = 0
	return nil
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

func (by *controllerByCommand) later() {
	by.gap = min(max(2*by.gap, controllerRecordFirst), controllerRecordMost)
	by.again = by.gap
}

func (k *controllerKeeper) opensByCommand(s *supervision, w *workflowRuntime, records api.ControllerStore, lock *sync.Mutex) {
	if s.plan.agentRuns == nil || w == nil || w.outbox == nil {
		return
	}
	k.byCommand = &controllerByCommand{records: records, lock: lock, revoke: w.grants.RevokeControllersBelow,
		opened: s.plan.agentRuns.controllerOpened}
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
