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
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	controllerStartFirst = time.Second
	controllerStartMost  = time.Minute
)

// controllerByCommand is what the daemon does for a controller whose program the launcher runs: it writes the
// session into the controller's record and sends the first message. A plugin does both for another controller.
type controllerByCommand struct {
	records api.ControllerStore
	lock    *sync.Mutex
	revoke  func(generation uint64)
	send    func(context.Context, notify.Message) error
	sender  string
	opened  <-chan struct{}

	confirmed uint64
	// told is the last generation that needs no first message any more, and telling the one that gets it now.
	told, telling uint64
	gap, again    time.Duration
}

func (k *controllerKeeper) openByCommand(ctx context.Context, m *supervise.Machine) error {
	by := k.byCommand
	if by == nil || !m.TakesTasksByCommand() {
		return nil
	}
	c := m.Claim()
	if c.Session == "" {
		return nil
	}
	if by.confirmed != c.Generation {
		k.confirmLaunch(c)
		by.confirmed = c.Generation
	}
	if err := by.record(ctx, k.project, c); err != nil {
		by.later()
		return err
	}
	return k.startByCommand(ctx, m, c)
}

// record names the session of the claim in the controller's record, if the record names none or another one.
func (by *controllerByCommand) record(ctx context.Context, project string, c supervise.Claim) error {
	by.lock.Lock()
	defer by.lock.Unlock()
	held, _, err := by.records.Controller(ctx, project)
	if err != nil {
		return fmt.Errorf("read the record of the controller that the daemon launched: %w", err)
	}
	if held.Session == c.Session {
		return nil
	}
	if _, err := api.RecordLaunchedController(ctx, by.records, project, c.Session, controller.UnheldCapability(), api.DaemonAPIVersion(), by.revoke); err != nil {
		return fmt.Errorf("record session %s of the controller that the daemon launched: %w", c.Session, err)
	}
	return nil
}

// startByCommand sends the first message of each start once. After a restart of the daemon the state of the claim
// says whether the agent began to work, and the key of the message keeps a second one from the agent.
func (k *controllerKeeper) startByCommand(ctx context.Context, m *supervise.Machine, c supervise.Claim) error {
	by := k.byCommand
	if by.told == c.Generation {
		return nil
	}
	if by.telling != c.Generation {
		if c.State != supervise.StateReady {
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

// opensController tells the keeper of the controller that its agent has a session or is ready.
func (t *taskwayRuns) opensController(c supervise.Claim) {
	if c.Role != claim.RoleController {
		return
	}
	select {
	case t.controllerOpened <- struct{}{}:
	default:
	}
}
