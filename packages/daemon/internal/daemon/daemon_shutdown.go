package daemon

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// stampBoot stamps the end of the boot id (store.Store.StopBoot) on a context the shutdown did not
// cancel, within stampTimeout: run stamps its boot so at its own stop, and a boot with the
// workflow that returns between its record and its readiness stamps the one it recorded so
// (workflowRuntime.stampRecordedBoot). The stop cancelled store queries in flight, and a pooled
// connection one of them ran on can still carry the read deadline that cancellation set, which
// failed the stamp with `stop boot N: timeout: read tcp …: i/o timeout` (a socket deadline, not
// the stamp's context). The stamp runs on a connection opened after the reset.
func stampBoot(ctx context.Context, st *store.Store, id int64) error {
	st.Pool().Reset()
	stamp, cancel := context.WithTimeout(context.WithoutCancel(ctx), stampTimeout)
	defer cancel()
	return st.StopBoot(stamp, id, time.Now().UTC())
}

// awaitStop waits, once the stop has begun (stopping), for the daemon's own work to end and report
// on lived, until the stop's budget runs out (stopBy). Then it logs each claim still deciding and
// leaves it to the next boot; a start that failed, reported on failed before the stop began, is
// returned either way.
func (s *supervision) awaitStop(lived, failed <-chan error, bootID int64) error {
	<-s.stopping.Done()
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

// closeWorkflowNATS closes the workflow's Envoy NATS connection and nothing else
// (workflowRuntime.closeNATS), waiting for it up to natsCloseTimeout: nats.Conn.Close flushes the
// outbound buffer under the connection's own lock, with a write deadline of a minute by default,
// which the stop has no room for (natsCloseTimeout). It is safe on a nil workflow, as
// workflowRuntime.closeNATS is.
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

// closeWorkflowConnections closes the workflow's NATS connection (closeWorkflowNATS) and stops the
// boot's own runner of the gateway-class lane (stopGatewayClassMarks) side by side, and waits for the
// lane at most until natsCloseTimeout has passed since the call, so the lane's stop spends no time of
// the stop's budget beyond the NATS close's own. The lane's context ended when the stop began
// (supervision.stopping, which halt ends after its project-hold check), so by now it is finishing
// its last row (settleContext); where it has not returned when the time is up, run goes on to close
// the store, and the lane's last commit, if it is still waiting, fails there and leaves its row to
// the next boot, as a row a stop cut short does. It is safe on a nil workflow.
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
		// The NATS close can spend the whole of the time, so the timer and a lane that has stopped
		// can both be ready here; the lane's end wins.
		select {
		case <-lane:
		default:
			log.Warn("legion daemon stopped waiting for its gateway-class lane to stop", "after", natsCloseTimeout.String())
		}
	}
}

// closeStore closes the store, waiting for it up to storeCloseTimeout: the pool's close waits for
// every connection a query holds, and a query the stop stopped waiting for may be waiting on
// Postgres.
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

// halt begins the stop, once. It sets when the stop and the API's drain must end by (stopBy,
// drainBy), tells Run's caller the stop began (plan.stopBegan), and then, before anything else of
// the stop, stops the check of the project's hold (projectHold.stopCheck), whichever way the stop
// begins — the signal, serve's end, or a start that failed: while a deleted pod drains, its
// replacement waits on the hold, and a proxy sidecar that ends during the pod's termination must
// not be read as a lost hold, which would end the process unstamped. It says the daemon is
// stopping, why (cause) and which claims are deciding, and ends stopping, which tells awaitStop
// the stop has begun, and the API's routes too
// (api.Options.Stopping), from when an operator's request that would change a claim is refused.
// Then, in this order:
//
//  1. No machine is fed another event (supervisor.halt).
//  2. The worker stream stops answering a shim's hello and closes every shim connection except
//     those of the claims an API route is deciding (stream.Listener.Narrow), so every other shim
//     keeps what its agent says in its backlog for the next daemon rather than hand it to one that
//     no longer acts on it. A kept connection carries its process's shutdown frame; what else it
//     carries until the drain ends (endDrain) is not acted on, since its claim is being suspended
//     or stopped, or is registering an agent the next boot re-adopts.
//  3. The machines' context is cancelled. Every decision the daemon makes itself runs on it — the
//     machines' own events, the controller keeper, the boot's relaunches — or on serve's context,
//     which ends at the same moment (the workflow's outbox), so it ends now rather than when its
//     runtime call's own wait runs out: a Sandbox relaunch waits minutes for the previous pod to
//     go, the tree's other pods to finish workspace-init and the new pod to appear. A decision an
//     API route asked for runs on until the drain ends. The clean stop of a session registration
//     a decision has already sent (cleanSessionStop) is not cancelled: it runs to its own budget,
//     and stop waits for the ones sessionStopsInFlight counts (sessionStop.send says why).
//
// Three orderings are required. The routes learn the stop has begun before the second step, so an
// operator's request that records its claim too late for Narrow to keep its connection finds the
// stop begun and is refused, rather than decided without the connection. The first step comes
// before the second, so the Closed events of the connections Narrow ends reach no machine. The
// second comes before the third, so a hello whose resolve the cancellation fails is already the
// stop's, and closes unrefused. A launch the cancellation cuts short leaves its claim launching
// with no process recorded, which the next boot relaunches once its orphan reconciliation has run.
// The one wait in halt is the check's stop, which lets a check in flight end, within its bound
// (projectLockCheckBound) and in a few milliseconds where the hold's session answers; the stop's
// budget (stopBudget) runs from the moment halt begins, that wait included. A nil cause is a boot
// that refused before it was recorded, which served nothing and says nothing more.
func (s *supervision) halt(cause error) {
	s.haltOnce.Do(func() {
		now := time.Now()
		s.stopBy, s.drainBy = now.Add(s.plan.stopBudget), now.Add(drainOf(s.plan.stopBudget))
		if s.plan.stopBegan != nil {
			s.plan.stopBegan()
		}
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

// drainOf is how long the API's drain may take within a stop budget: its first four fifths
// (stopBudget).
func drainOf(budget time.Duration) time.Duration {
	return budget * 4 / 5
}

// stop ends supervision without ending a single agent: it halts it, if nothing has yet, ends the
// drain (endDrain: the routes' decisions and the worker stream), then waits until every decision
// in flight has returned and every send already out has its outcome handled, so nothing writes to
// the store once it closes. It also waits for the clean stops of session registrations, which the
// halt does not end (sessionStopsInFlight says which it waits for and what becomes of the rest):
// an idle release decided on serve's context can return just before the halt with its stop in
// flight, and a released claim is the one a wake acts on (sessionStop.send). A runtime that queues
// memory kill reports is joined too, including each pending report's loss warning, whether or not
// Observe began before boot failed. Last it waits for the writer's records of open fleet alert
// lines, so the next boot reads them as open and writes none of them again. The panes and pods keep
// running. The next boot re-adopts them. This wait is unbounded. On the normal serving path,
// awaitStop bounds how long run waits for cleanup. Early boot failures call stop synchronously,
// without that outer stop budget.
func (s *supervision) stop() {
	s.stopOnce.Do(func() {
		s.halt(nil)
		s.endDrain()
		s.supervisor.stop()
		s.supervisor.wait()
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
