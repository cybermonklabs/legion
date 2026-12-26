package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runreport"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type reportAdmission struct {
	mu     sync.Mutex
	closed bool
	users  int
	idle   chan struct{}
}

func (a *reportAdmission) begin() (func(), bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return nil, false
	}
	if a.users == 0 {
		a.idle = make(chan struct{})
	}
	a.users++
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.users--
		if a.users == 0 {
			close(a.idle)
			a.idle = nil
		}
	}, true
}

func (a *reportAdmission) close() <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	return a.idle
}

func (a *reportAdmission) reopen() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = false
}

func (w *workflowRuntime) restoreReportAdmission(ctx context.Context) error {
	closed, err := store.ReadOnly(ctx, w.pool, "read report binding admission", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return record.ReportDowngradeStarted(ctx, tx, w.dispatchProject)
	})
	if err == nil && closed {
		w.reportAdmission.close()
		w.log.Info("report binding admission is closed for downgrade", "project", w.dispatchProject, "reopen", "legion cancel-downgrade")
	}
	return err
}

func (w *workflowRuntime) cancelReportDowngrade(ctx context.Context) error {
	if !w.reportDrain.TryLock() {
		return errors.New("report downgrade preparation is already running")
	}
	defer w.reportDrain.Unlock()
	reconciled, err := w.reconcileReportReissueSuccessors(ctx)
	if err != nil {
		return err
	}
	var reissues []record.ReportLaunch
	records := w.records
	if records == nil {
		records = record.NewStore()
	}
	if err := store.TransactScoped(ctx, w.pool, "clear report downgrade", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		launches, err := record.ReportDowngradeReissues(ctx, tx, w.dispatchProject)
		if err != nil {
			return err
		}
		for _, launch := range launches {
			row, err := record.NewOutboxRow(launch.Issue, record.RunReportRead{Run: launch.Run, Launch: launch.Launch, Reissue: true}, w.clockNow())
			if err != nil {
				return err
			}
			if err := records.Enqueue(ctx, tx, row); err != nil {
				return err
			}
		}
		reissues = launches
		return record.EndReportDowngrade(ctx, tx, w.dispatchProject)
	}); err != nil {
		return fmt.Errorf("reopen report binding admission: %w", err)
	}
	w.reportAdmission.reopen()
	for _, launch := range append(reconciled, reissues...) {
		w.wakeOutbox(launch.Issue, record.OutboxKindReportRead)
	}
	w.log.Info("report binding admission reopened", "project", w.dispatchProject)
	return nil
}

func (w *workflowRuntime) reconcileReportReissueSuccessors(ctx context.Context) ([]record.ReportLaunch, error) {
	launches, err := store.ReadOnly(ctx, w.pool, "read unverified report reissue successors before reopening admission", func(ctx context.Context, tx pgx.Tx) ([]record.ReportLaunch, error) {
		return record.UnverifiedReportReissueSuccessors(ctx, tx, w.dispatchProject)
	})
	if err != nil || len(launches) == 0 {
		return nil, err
	}
	client, capable := w.dispatch.(dispatch.DowngradeRunReports)
	if !capable {
		return nil, errors.New("cannot reopen report binding admission while Dispatch retirement verification is unavailable")
	}
	for _, launch := range launches {
		if err := w.verifyReportReissueSuccessor(ctx, client, launch); err != nil {
			return nil, fmt.Errorf("reconcile report reissue successor %s %s/%d before reopening admission: %w", launch.Issue, launch.Run, launch.Launch, err)
		}
	}
	return launches, nil
}

func (w *workflowRuntime) verifyReportReissueSuccessor(ctx context.Context, client dispatch.DowngradeRunReports, launch record.ReportLaunch) error {
	unlock := w.issueLocks.Lock(launch.Issue)
	defer unlock()
	runner := w.outboxWake.Load()
	if runner == nil || runner.supervisor == nil {
		return errors.New("the claim supervisor is unavailable")
	}
	machine, found := runner.supervisor.Machine(claim.Token(launch.Claim))
	if !found {
		return errors.New("the claim is unavailable for retirement verification")
	}
	current := machine.Published()
	if current.Generation >= launch.Launch {
		return fmt.Errorf("the worker has reached generation %d while the successor's retirement is still unverified", current.Generation)
	}
	return machine.ReconcileReportReissueSuccessor(ctx, launch.Issue, current.Generation, launch.Session, func() error {
		run, err := w.reportReissueRun(ctx, launch)
		if err != nil || run.Kept.ID == "" {
			return err
		}
		receipt, err := runreport.RetireForDowngrade(ctx, w.pool, client, launch, "")
		if err != nil {
			return err
		}
		if receipt != nil {
			return fmt.Errorf("Dispatch still holds receipt %s in state %q", receipt.ID, receipt.Status)
		}
		return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.VerifyRetiredReportLaunch(ctx, tx, launch)
		})
	})
}

func (w *workflowRuntime) prepareReportDowngrade(ctx context.Context) error {
	if !w.reportDrain.TryLock() {
		return errors.New("report downgrade preparation is already running")
	}
	defer w.reportDrain.Unlock()
	if w.life != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		stop := context.AfterFunc(w.life, cancel)
		defer cancel()
		defer stop()
	}
	idle := w.reportAdmission.close()
	if err := store.TransactScoped(ctx, w.pool, "mark report downgrade", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		return record.BeginReportDowngrade(ctx, tx, w.dispatchProject)
	}); err != nil {
		return fmt.Errorf("keep report binding admission closed: %w", err)
	}
	if idle != nil {
		select {
		case <-idle:
		case <-ctx.Done():
			return fmt.Errorf("wait for in-flight report bindings: %w", ctx.Err())
		}
	}
	launches, err := w.reportDowngradeInventory(ctx)
	if err != nil {
		return err
	}
	client, capable := w.dispatch.(dispatch.DowngradeRunReports)
	for _, launch := range launches {
		if launch.BindStarted {
			if !capable {
				return errors.New("Dispatch report retirement is unavailable")
			}
			if err := w.drainReportLaunch(ctx, client, launch); err != nil {
				return fmt.Errorf("drain report binding %s %s/%d (session %s): %w", launch.Issue, launch.Run, launch.Launch, launch.Session, err)
			}
			if err := w.reconsiderReportLaunch(ctx, launch, ""); err != nil {
				return err
			}
		}
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.VerifyRetiredReportLaunch(ctx, tx, launch)
		}); err != nil {
			return err
		}
	}
	remaining, err := w.reportDowngradeInventory(ctx)
	if err != nil {
		return err
	}
	if len(remaining) != 0 {
		return fmt.Errorf("%d report bindings still need retirement verification", len(remaining))
	}
	return nil
}

func (w *workflowRuntime) reportDowngradeInventory(ctx context.Context) ([]record.ReportLaunch, error) {
	return store.ReadOnly(ctx, w.pool, "read the report bindings the downgrade must verify", func(ctx context.Context, tx pgx.Tx) ([]record.ReportLaunch, error) {
		return record.ReportDowngradeLaunches(ctx, tx, w.dispatchProject)
	})
}

func (w *workflowRuntime) drainReportLaunch(ctx context.Context, client dispatch.DowngradeRunReports, launch record.ReportLaunch) error {
	unlock := w.issueLocks.Lock(launch.Issue)
	defer unlock()
	obsoleteReceipt := ""
	for ctx.Err() == nil {
		pending, err := store.ReadOnly(ctx, w.pool, "check for notice of a returned report", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return record.ReportReturnPending(ctx, tx, launch)
		})
		if err != nil {
			return err
		}
		if pending {
			return errors.New("the original session is still owed a report return notice; retry after it is sent")
		}
		receipt, err := runreport.RetireForDowngrade(ctx, w.pool, client, launch, obsoleteReceipt)
		if err != nil {
			return err
		}
		if receipt == nil {
			return nil
		}
		err = w.settleRunReport(ctx, client, launch, *receipt)
		switch {
		case errors.Is(err, errNoReportDisposition):
			obsoleteReceipt = receipt.ID
		case err != nil:
			return err
		default:
			obsoleteReceipt = ""
		}
	}
	return ctx.Err()
}
