package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// tellBoundaryRefused records the notice beside the outbox settlement. A retry
// after a lost commit reply, or another row refused for the same reason, cannot
// enqueue a second notice. The detail is the policy's code, not the remote body.
func (r *outbox) tellBoundaryRefused(ctx context.Context, tx pgx.Tx, target string, failure *fault.Error) error {
	return tellBoundaryRefused(ctx, tx, r.records, r.now().UTC(), target, failure)
}

// writeBoundaryRefused keeps the mark and notice together when there is no outbox
// settlement. Failure to tell does not change what the boundary answered.
func writeBoundaryRefused(ctx context.Context, pool *store.Pool, records record.Store, log *slog.Logger, target string, failure *fault.Error) {
	if failure.Class != fault.Permanent || target == "" {
		return
	}
	// A boundary read can exhaust its own deadline after receiving a refusal.
	// Give the independent write a bounded deadline of its own.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), issueRead)
	defer cancel()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return tellBoundaryRefused(ctx, tx, records, time.Now().UTC(), target, failure)
	}); err != nil {
		if log == nil {
			log = slog.Default()
		}
		log.Error("could not queue a permanent boundary refusal notice", "target", target, "failure", failure.Label(), "error", err)
	}
}

func (w *workflowRuntime) tellRefusal(ctx context.Context, target string, failure *fault.Error) {
	writeBoundaryRefused(ctx, w.pool, w.records, w.log, target, failure)
}

func (w *workflowRuntime) tellGitHubRefusal(ctx context.Context, issue string, err error) {
	tellGitHubStop(ctx, fault.GitHubREST, err, w.boundaryRefusals(issue))
}

// tellGitHubStop is called only when a GitHub operation stops, not when a
// transport receives an answer that the caller can still use or retry.
func tellGitHubStop(ctx context.Context, op fault.Op, err error, tell func(context.Context, *fault.Error)) {
	if tell == nil {
		return
	}
	if failure := githubrest.FaultOf(op, err); failure != nil && failure.Class == fault.Permanent {
		tell(ctx, failure)
	}
}

func (w *workflowRuntime) boundaryRefusals(target string) func(context.Context, *fault.Error) {
	return func(ctx context.Context, failure *fault.Error) {
		w.tellRefusal(ctx, target, failure)
	}
}

// projectRefusals is the project writer for a client that starts before the store opens.
// The runtime opens it with the store and closes it before the store goes away.
type projectRefusals struct {
	project string
	log     *slog.Logger
	pool    atomic.Pointer[store.Pool]
}

func newProjectRefusals(project string, log *slog.Logger) *projectRefusals {
	return &projectRefusals{project: project, log: log}
}

func (p *projectRefusals) open(pool *store.Pool) { p.pool.Store(pool) }
func (p *projectRefusals) close()                { p.pool.Store(nil) }

func (p *projectRefusals) tell(ctx context.Context, failure *fault.Error) {
	if pool := p.pool.Load(); pool != nil {
		writeBoundaryRefused(ctx, pool, record.NewStore(), p.log, p.project, failure)
	}
}

func (w *workflowRuntime) listProjectIssues(ctx context.Context) ([]dispatch.IssueSummary, error) {
	issues, err := w.dispatch.ListIssues(ctx, w.dispatchProject, nil)
	if err != nil {
		w.tellRefusal(ctx, w.dispatchProject, fault.Dispatch(fault.DispatchReach, err))
	}
	return issues, err
}

func tellBoundaryRefused(ctx context.Context, tx pgx.Tx, records record.Store, now time.Time, target string, failure *fault.Error) error {
	if failure.Class != fault.Permanent {
		return nil
	}
	recipient := fault.RecipientOf(failure.Boundary, failure.Op)
	switch recipient {
	case fault.Architect, fault.Controller:
	default:
		return nil
	}
	event := fmt.Sprintf("%q:%q:%q:%q", target, failure.Boundary, failure.Op, failure.Code)
	first, err := records.MarkProcessed(ctx, tx, string(record.BoundaryRefusedNotice), event)
	if err != nil || !first {
		return err
	}
	notice := record.Notice{Kind: record.BoundaryRefusedNotice,
		Reason: fmt.Sprintf("The daemon stopped an operation for %s after a permanent refusal. Boundary: %s. Operation: %s. Class: %s. Code: %s.",
			target, failure.Boundary, failure.Op, failure.Class, failure.Code)}
	var payload record.OutboxPayload = notice
	if recipient == fault.Controller {
		payload = record.ControllerNotice(notice)
	}
	row, err := record.NewOutboxRow(target, payload, now)
	if err != nil {
		return err
	}
	return records.Enqueue(ctx, tx, row)
}
