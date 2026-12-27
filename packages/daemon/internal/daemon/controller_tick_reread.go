package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (w *workflowRuntime) applyReconcileTick(ctx context.Context, at time.Time) {
	eventID := fmt.Sprintf("reconcile-tick:%s:%s:%d", w.dispatchProject, w.bootID, at.UnixNano())
	fact := w.observeWaitedOn(ctx)
	if _, err := intake.ApplyFact(ctx, w.pool, "controller", eventID, fact, w.handlers...); err != nil {
		w.log.Warn("apply the reconciliation tick failed", "error", err)
	}
	w.queueBasisSeedsOfOtherProjects(ctx)
	if w.reconcileCapabilities != nil {
		w.reconcileCapabilities()
	}
	if err := store.ExpirePublishedControllerNotices(ctx, w.pool, w.dispatchProject, at); err != nil {
		w.log.Warn("expire historical controller notices failed", "project", w.dispatchProject, "error", err)
	}
}

func (w *workflowRuntime) observeWaitedOn(ctx context.Context) intake.ReconcileTick {
	reads, mergeOrder, err := w.waitedOn(ctx)
	if err != nil {
		w.log.Warn("the reconciliation tick's read of what this project waits on failed", "error", err)
		return intake.ReconcileTick{}
	}
	if len(reads.IssueKeys) == 0 && len(reads.ParentKeys) == 0 {
		return intake.ReconcileTick{}
	}
	readings := make(map[string]intake.DispatchIssue)
	observed := w.readObserved(ctx, reads.IssueKeys, reads.ParentKeys, readings)
	var merges []record.BlockerMerge
	if len(mergeOrder) != 0 {
		byKey := make(map[string]int, len(observed))
		for i := range observed {
			byKey[observed[i].Key] = i
		}
		merges = w.readBlockerMerges(ctx, mergeOrder, reads.MergeReads, func(issue dispatch.Issue) {
			i, present := byKey[issue.Key]
			if present && observed[i].Seq >= issue.LastSeq {
				return
			}
			status, ok := w.observedIssue(issue.Key, issue, readings)
			if !ok {
				return
			}
			if status.Status != "todo" {
				delete(readings, issue.Key)
			}
			if present {
				observed[i] = status
			} else {
				observed = append(observed, status)
			}
		})
	}
	observed = w.sourceTodoReadings(ctx, observed, readings)
	return intake.ReconcileTick{Observed: observed, BlockerMerges: merges}
}

func (w *workflowRuntime) waitedOn(ctx context.Context) (reads blockers.WaitReads, mergeOrder []string, err error) {
	err = store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		reads, err = blockers.WaitedOn(ctx, tx, w.records, w.dispatchProject, w.gatedSteps, w.clockNow(), w.blockerEvidence != nil)
		if err == nil && len(reads.MergeReads) != 0 {
			mergeOrder, err = w.recordStore.BlockerMergeReadOrder(ctx, tx, slices.Collect(maps.Keys(reads.MergeReads)))
		}
		return err
	})
	return
}

func (w *workflowRuntime) readObserved(ctx context.Context, keys, parents []string, readings map[string]intake.DispatchIssue) []intake.IssueStatus {
	observed := w.readWaited(ctx, keys, parents, readings)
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
			w.log.Warn("the reconciliation tick's read of an issue's children in every project failed", "parent", parent, "error", err)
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
		if status, ok := w.readBlocker(ctx, child.Key, readings); ok {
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

func (w *workflowRuntime) readWaited(ctx context.Context, keys, parents []string, readings map[string]intake.DispatchIssue) []intake.IssueStatus {
	listProject, all, single := blockers.ReadPlan(w.dispatchProject, keys, parents)
	if all {
		summaries, err := w.dispatch.ListIssues(ctx, w.dispatchProject, nil)
		if err != nil {
			w.log.Warn("the controller tick's re-read of the project's issues failed", "blockers", len(keys), "error", err)
			return nil
		}
		observed := make([]intake.IssueStatus, 0, len(summaries)+len(single))
		for _, summary := range summaries {
			observed = append(observed, w.observedSummary(summary, readings))
		}
		return w.readSingly(ctx, observed, single, readings)
	}
	observed := w.readSingly(ctx, make([]intake.IssueStatus, 0, len(keys)), single, readings)
	if !listProject {
		return observed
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
		return w.readSingly(ctx, observed, own, readings)
	}
	for _, summary := range summaries {
		if blockers.Taken(w.dispatchProject, summary, keys, parents) {
			observed = append(observed, w.observedSummary(summary, readings))
		}
	}
	return observed
}

func (w *workflowRuntime) observedSummary(summary dispatch.IssueSummary, readings map[string]intake.DispatchIssue) intake.IssueStatus {
	if summary.Status == "todo" {
		readings[summary.Key] = intake.ListedIssue(summary)
	}
	return blockers.Observed(w.dispatchProject, summary)
}

func (w *workflowRuntime) readSingly(ctx context.Context, observed []intake.IssueStatus, keys []string, readings map[string]intake.DispatchIssue) []intake.IssueStatus {
	for _, key := range keys {
		if status, read := w.readBlocker(ctx, key, readings); read {
			observed = append(observed, status)
		}
	}
	return observed
}

func (w *workflowRuntime) readBlocker(ctx context.Context, key string, readings map[string]intake.DispatchIssue) (intake.IssueStatus, bool) {
	issue, err := w.dispatch.IssueRow(ctx, key)
	if err != nil {
		if dispatch.Missing(err) {
			w.log.Info("the controller tick re-read a blocker Dispatch no longer serves", "issue", key)
			return intake.IssueStatus{}, false
		}
		w.log.Warn("the controller tick's re-read of a blocker failed", "issue", key, "error", err)
		return intake.IssueStatus{}, false
	}
	return w.observedIssue(key, issue, readings)
}

func (w *workflowRuntime) observedIssue(key string, issue dispatch.Issue, readings map[string]intake.DispatchIssue) (intake.IssueStatus, bool) {
	parent := ""
	if issue.Parent != nil {
		parent = *issue.Parent
	}
	if issue.Project == "" {
		w.log.Warn("the controller tick re-read a blocker whose answer names no project", "issue", key)
		return intake.IssueStatus{}, false
	}
	if issue.Status == "todo" {
		readings[key] = intake.ObservedIssue(issue)
	}
	return intake.IssueStatus{Key: key, Project: issue.Project, Status: issue.Status, Blockers: issue.BlockedBy,
		Seq: issue.LastSeq, RankRevision: issue.RankRevision, ClaimedBy: issue.Claim.Holder(), ClaimKnown: !issue.ClaimUnread, Parent: parent,
		Labels: issue.Labels, Rank: issue.Rank}, true
}

func (w *workflowRuntime) sourceTodoReadings(ctx context.Context, observed []intake.IssueStatus, readings map[string]intake.DispatchIssue) []intake.IssueStatus {
	if len(readings) == 0 {
		return observed
	}
	var issues []record.Issue
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issues, err = w.records.IssuesOf(ctx, tx, w.dispatchProject, slices.Sorted(maps.Keys(readings)))
		return err
	}); err != nil {
		w.log.Warn("the controller tick could not read the records behind the todos it read; each closed member's newer todo holds its parent", "error", err)
		return observed
	}
	recorded := make(map[string]record.Issue, len(issues))
	for _, issue := range issues {
		recorded[issue.Key] = issue
	}
	for i := range observed {
		status := &observed[i]
		reading, kept := readings[status.Key]
		issue, held := recorded[status.Key]
		if !kept || !held || reading.Seq != status.Seq || !record.ClosedMemberTodo(issue, status.Status, status.Seq) {
			continue
		}
		delete(readings, status.Key)
		events, err := w.dispatch.EventsAfter(ctx, issue.Key, 0)
		var source *intake.TodoSource
		if err == nil {
			source, err = w.todoReadingSource(reading, issue.LastDispatchSeq, events)
		}
		if err != nil {
			w.log.Warn("the controller tick could not read the event log behind a closed member's newer todo; the todo holds its parent",
				"issue", issue.Key, "seq", status.Seq, "error", err)
			continue
		}
		status.Source = source
	}
	return observed
}

func (w *workflowRuntime) todoReadingSource(reading intake.DispatchIssue, after int64, events []json.RawMessage) (*intake.TodoSource, error) {
	change, err := intake.NewestStatusChange(events, reading.Seq)
	if err != nil {
		return nil, err
	}
	detailLinks := reading.LinksKnown
	var reached int64
	var status string
	for _, raw := range events {
		var mark struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &mark); err != nil {
			return nil, err
		}
		reached = mark.Seq
		if mark.Seq > reading.Seq {
			break
		}
		if mark.Seq <= after && (change == nil || mark.Seq != change.Seq) {
			continue
		}
		decoded, unread, err := intake.DecodeDispatchEvent(w.dispatchProject, reading.Key, raw)
		if err != nil {
			return nil, err
		}
		if mark.Seq > after && slices.ContainsFunc(unread, func(field string) bool { return strings.HasPrefix(field, intake.UnreadExternalLinksPrefix) }) {
			return nil, fmt.Errorf("the event of %s at %d names unreadable links", reading.Key, mark.Seq)
		}
		if fact, ok := decoded.(intake.DispatchIssue); ok {
			status = fact.Status
			if mark.Seq > after && fact.LinksKnown && !detailLinks {
				reading.Links, reading.LinksKnown = fact.Links, true
			}
		}
	}
	if reached < reading.Seq {
		return nil, fmt.Errorf("the event log of %s ends at %d, before its reading at %d", reading.Key, reached, reading.Seq)
	}
	if status != "" && status != reading.Status {
		return nil, fmt.Errorf("the bounded event log of %s shows %s, not the reading's %s", reading.Key, status, reading.Status)
	}
	return &intake.TodoSource{Reading: reading, LinksAfter: after, Change: change}, nil
}
