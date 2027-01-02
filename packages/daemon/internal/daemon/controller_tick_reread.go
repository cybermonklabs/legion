package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (w *workflowRuntime) applyControllerTick(ctx context.Context, at time.Time) {
	eventID := fmt.Sprintf("controller-tick:%s:%s:%d", w.dispatchProject, w.bootID, at.UnixNano())
	handlers := append([]intake.Handler{currentReads{w.admission}}, w.handlers...)
	for {
		begun, _ := w.admission.BeginReread(ctx)
		_, err := intake.ApplyFact(begun, w.pool, "controller", eventID, w.observeWaitedOn(begun), handlers...)
		if errors.Is(err, errRereadAsked) {
			continue
		}
		if err != nil {
			w.log.Warn("apply the controller wake tick failed", "error", err)
		}
		break
	}
	if w.logCapabilities != nil {
		w.logCapabilities()
	}
	w.queueBasisSeedsOfOtherProjects(ctx)
	if w.taskIssues != nil {
		w.taskIssues.requestRoster()
	}
}

var errRereadAsked = errors.New("Dispatch asked for a reread after the fact's issues were read")

type currentReads struct{ admission *admit.Admission }

func (c currentReads) Apply(ctx context.Context, _ pgx.Tx, _ intake.Fact) (intake.Result, error) {
	if c.admission.AskedSince(ctx) {
		return intake.Result{}, errRereadAsked
	}
	return intake.Result{}, nil
}

func (w *workflowRuntime) observeWaitedOn(ctx context.Context) intake.ControllerTick {
	reads, err := w.waitedOn(ctx)
	if err != nil {
		w.log.Warn("the controller tick's read of what this project waits on failed", "error", err)
		return intake.ControllerTick{}
	}
	if len(reads.IssueKeys) == 0 && len(reads.ParentKeys) == 0 {
		return intake.ControllerTick{}
	}
	observed := w.readObserved(ctx, reads.IssueKeys, reads.ParentKeys)
	return intake.ControllerTick{Observed: observed}
}

func (w *workflowRuntime) waitedOn(ctx context.Context) (reads blockers.WaitReads, err error) {
	err = store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		reads, err = blockers.WaitedOn(ctx, tx, w.records, w.dispatchProject, w.gatedSteps, w.clockNow())
		return err
	})
	return
}

func (w *workflowRuntime) readObserved(ctx context.Context, keys, parents []string) []intake.IssueStatus {
	observed := w.readWaited(ctx, keys, parents)
	if len(parents) == 0 {
		return observed
	}
	read := make(map[string]struct{}, len(observed))
	for _, status := range observed {
		read[status.Key] = struct{}{}
	}
	var listed []dispatch.IssueSummary
	for _, parent := range parents {
		children, err := w.dispatch.ListChildren(ctx, parent)
		if err != nil {
			w.log.Warn("the controller tick's read of an issue's children in every project failed", "parent", parent, "error", err)
			continue
		}
		for _, child := range children {
			if _, already := read[child.Key]; already || blockers.OwnKey(w.dispatchProject, child.Key) {
				continue
			}
			read[child.Key] = struct{}{}
			listed = append(listed, child)
		}
	}
	closed := w.closedInMirror(ctx, listed)
	for _, child := range listed {
		if _, held := closed[child.Key]; held {
			continue
		}
		if status, ok := w.readBlocker(ctx, child.Key); ok {
			observed = append(observed, status)
		}
	}
	return observed
}

func (w *workflowRuntime) closedInMirror(ctx context.Context, listed []dispatch.IssueSummary) map[string]struct{} {
	parents := make(map[string]string, len(listed))
	var keys []string
	for _, child := range listed {
		if !record.ChildOpen(record.DispatchIssueRow{Status: child.Status}, nil) {
			keys = append(keys, child.Key)
			parents[child.Key] = ""
			if child.Parent != nil {
				parents[child.Key] = *child.Parent
			}
		}
	}
	if len(keys) == 0 {
		return nil
	}
	var rows []record.DispatchIssueRow
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		rows, err = w.records.DispatchIssuesOf(ctx, tx, keys)
		return err
	}); err != nil {
		w.log.Warn("the controller tick could not read the mirror of the closed children of another project it lists; it reads each of them", "error", err)
		return nil
	}
	closed := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		if !record.ChildOpen(row, nil) && row.Parent == parents[row.Key] {
			closed[row.Key] = struct{}{}
		}
	}
	return closed
}

func (w *workflowRuntime) readWaited(ctx context.Context, keys, parents []string) []intake.IssueStatus {
	listProject, all, single := blockers.ReadPlan(w.dispatchProject, keys, parents)
	if all {
		summaries, err := w.dispatch.ListIssues(ctx, w.dispatchProject, nil)
		if err != nil {
			w.log.Warn("the controller tick's re-read of the project's issues failed", "blockers", len(keys), "error", err)
			return nil
		}
		observed := make([]intake.IssueStatus, 0, len(summaries)+len(single))
		for _, summary := range summaries {
			observed = append(observed, w.observedSummary(summary))
		}
		return w.readSingly(ctx, observed, single)
	}
	observed := make([]intake.IssueStatus, 0, len(keys))
	if !listProject {
		return w.readSingly(ctx, observed, single)
	}
	summaries, err := w.dispatch.ListIssues(ctx, w.dispatchProject, nil)
	if err != nil {
		w.log.Warn("the controller tick's read of the children of the issues whose phases have started failed", "parents", len(parents), "error", err)
		var own []string
		for _, key := range keys {
			if blockers.OwnKey(w.dispatchProject, key) {
				own = append(own, key)
			}
		}
		return w.readSingly(ctx, observed, append(own, single...))
	}
	for _, summary := range summaries {
		if blockers.Taken(w.dispatchProject, summary, keys, parents) {
			observed = append(observed, w.observedSummary(summary))
		}
	}
	return w.readSingly(ctx, observed, single)
}

func (w *workflowRuntime) observedSummary(summary dispatch.IssueSummary) intake.IssueStatus {
	return blockers.Observed(w.dispatchProject, summary)
}

func (w *workflowRuntime) readSingly(ctx context.Context, observed []intake.IssueStatus, keys []string) []intake.IssueStatus {
	for _, key := range keys {
		if status, read := w.readBlocker(ctx, key); read {
			observed = append(observed, status)
		}
	}
	return observed
}

func (w *workflowRuntime) forgetUnreadableWaits(ctx context.Context) {
	reads, err := w.waitedOn(ctx)
	if err != nil {
		w.log.Warn("could not read which issues of other projects this project waits on, so the next controller tick reads them", "error", err)
		return
	}
	w.readSingly(ctx, nil, blockers.ForeignKeys(w.dispatchProject, reads.IssueKeys))
}

func (w *workflowRuntime) forgetWaitOn(ctx context.Context, key string) {
	if blockers.OwnKey(w.dispatchProject, key) {
		return
	}
	if err := store.TransactKept(ctx, w.pool, "take an issue that Dispatch does not show out of the project's waits", func(ctx context.Context, tx pgx.Tx) error {
		return w.records.ForgetDispatchIssue(ctx, tx, w.dispatchProject, key)
	}); err != nil {
		w.log.Warn("could not take an issue that Dispatch does not show out of the project's waits, so the next controller tick tries again", "issue", key, "error", err)
	}
}

func (w *workflowRuntime) readBlocker(ctx context.Context, key string) (intake.IssueStatus, bool) {
	issue, err := w.dispatch.IssueRow(ctx, key)
	if err != nil {
		if dispatch.Missing(err) {
			w.log.Info("Dispatch does not show an issue that this project waits on", "issue", key)
			var refusal *dispatch.Error
			if errors.As(err, &refusal) && refusal.Code == dispatch.IssueNotFound {
				w.forgetWaitOn(ctx, key)
			}
			return intake.IssueStatus{}, false
		}
		w.log.Warn("the controller tick's re-read of a blocker failed", "issue", key, "error", err)
		return intake.IssueStatus{}, false
	}
	return w.observedIssue(key, issue)
}

func (w *workflowRuntime) observedIssue(key string, issue dispatch.Issue) (intake.IssueStatus, bool) {
	parent := ""
	if issue.Parent != nil {
		parent = *issue.Parent
	}
	if issue.Project == "" {
		w.log.Warn("the controller tick re-read a blocker whose answer names no project", "issue", key)
		return intake.IssueStatus{}, false
	}
	return intake.IssueStatus{Key: key, Project: issue.Project, Status: issue.Status, Blockers: issue.BlockedBy,
		Seq: issue.LastSeq, RankRevision: issue.RankRevision, ClaimedBy: issue.Claim.Holder(), ClaimKnown: !issue.ClaimUnread, Parent: parent,
		Labels: issue.Labels, Rank: issue.Rank, CancelledCloseSeq: issue.CancelledCloseSeq}, true
}
