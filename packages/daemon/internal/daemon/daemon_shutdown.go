package daemon

import (
	"context"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func stampBoot(ctx context.Context, st *store.Store, id int64) error {
	st.Pool().Reset()
	stamp, cancel := context.WithTimeout(context.WithoutCancel(ctx), stampTimeout)
	defer cancel()
	return st.StopBoot(stamp, id, time.Now().UTC())
}

func (s *supervision) awaitStop(lived, failed <-chan error, bootID int64) error {
	<-s.stopping.Done()
	if end := s.endConfirming; end != nil {
		defer end()
		cancelAtDrain := time.AfterFunc(time.Until(s.drainBy), end)
		defer cancelAtDrain.Stop()
	}
	deadline := time.NewTimer(time.Until(s.stopBy))
	defer deadline.Stop()
	select {
	case err := <-lived:
		return err
	case <-deadline.C:
	}
	s.log.Warn("legion daemon stopped waiting for its work", "project", s.cfg.Project, "boot", bootID,
		"after", s.plan.stopBudget.String(), "deciding", s.supervisor.inDecision())
	select {
	case err := <-failed:
		return err
	default:
		return nil
	}
}

func closeWorkflowNATS(workflow *workflowRuntime, log *slog.Logger) {
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		workflow.closeNATS()
	}()
	timer := time.NewTimer(natsCloseTimeout)
	defer timer.Stop()
	select {
	case <-closed:
	case <-timer.C:
		log.Warn("legion daemon stopped waiting for its NATS connection to close", "after", natsCloseTimeout.String())
	}
}

func closeWorkflowConnections(workflow *workflowRuntime, log *slog.Logger) {
	until := time.Now().Add(natsCloseTimeout)
	lane := make(chan struct{})
	go func() {
		defer close(lane)
		workflow.stopGatewayClassMarks()
	}()
	closeWorkflowNATS(workflow, log)
	timer := time.NewTimer(time.Until(until))
	defer timer.Stop()
	select {
	case <-lane:
	case <-timer.C:
		select {
		case <-lane:
		default:
			log.Warn("legion daemon stopped waiting for its gateway-class lane to stop", "after", natsCloseTimeout.String())
		}
	}
}

func closeStore(st *store.Store, log *slog.Logger) {
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		st.Close()
	}()
	timer := time.NewTimer(storeCloseTimeout)
	defer timer.Stop()
	select {
	case <-closed:
	case <-timer.C:
		log.Warn("legion daemon stopped waiting for its store to close", "after", storeCloseTimeout.String())
	}
}

func (p plan) beginStop() {
	if p.stopBegan != nil {
		p.stopBegan()
	}
}

func (s *supervision) halt(cause error) {
	s.haltOnce.Do(func() {
		now := time.Now()
		s.stopBy, s.drainBy = now.Add(s.plan.stopBudget), now.Add(drainOf(s.plan.stopBudget))
		s.plan.beginStop()
		if s.plan.projectHold != nil {
			s.plan.projectHold.stopCheck("stop")
		}
		if cause != nil {
			s.log.Info("legion daemon stopping", "project", s.cfg.Project, "claims", s.supervisor.count(),
				"deciding", s.supervisor.inDecision(), "cause", cause.Error())
		}
		s.beginStop()
		s.supervisor.halt()
		s.stream.Narrow(s.decided.Holds)
		s.cancel()
	})
}

func drainOf(budget time.Duration) time.Duration {
	return budget * 4 / 5
}

func (s *supervision) stop() {
	s.stopOnce.Do(func() {
		s.halt(nil)
		s.endDrain()
		s.supervisor.stop()
		s.supervisor.wait()
		s.confirmMu.Lock()
		s.confirmClosed = true
		s.confirmMu.Unlock()
		s.wg.Wait()
		if reports, ok := s.runtime.(runtime.MemoryKillReportWaiter); ok {
			reports.WaitMemoryKillReports()
		}
		s.sessionStops.wait()
		if s.alerts != nil {
			s.alerts.Wait()
		}
	})
}
