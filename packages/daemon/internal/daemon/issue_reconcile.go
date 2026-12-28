package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	legionclock "github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

const (
	issueReconcileOnGiveUp = "give-up"
	issueReconcileOnGap    = "consumer gap"
)

type issueReconcileOwed struct {
	issues map[string]bool
	all    bool
	after  string
}

func (w *workflowRuntime) wakeIssueReconcile(issue string) {
	w.issueReconcileMu.Lock()
	if w.issueReconcileOwed.issues == nil {
		w.issueReconcileOwed.issues = map[string]bool{}
	}
	w.issueReconcileOwed.issues[issue] = true
	w.flowReasonVersion.Add(1)
	w.issueReconcileMu.Unlock()
	wake(w.issueReconcileWake)
}

func (w *workflowRuntime) wakeIssueRelist() {
	w.issueReconcileMu.Lock()
	w.issueReconcileOwed.all = true
	w.flowReasonVersion.Add(1)
	w.issueReconcileMu.Unlock()
	wake(w.issueReconcileWake)
}

func (w *workflowRuntime) relistCovered() {
	w.issueReconcileMu.Lock()
	defer w.issueReconcileMu.Unlock()
	w.issueReconcileOwed.all = false
	w.flowReasonVersion.Add(1)
}

func (w *workflowRuntime) owesIssueReconcile() bool {
	w.issueReconcileMu.Lock()
	defer w.issueReconcileMu.Unlock()
	return w.issueReconcileOwed.all || len(w.issueReconcileOwed.issues) != 0
}

func (w *workflowRuntime) runIssueReconciliation(ctx context.Context, clock legionclock.Clock, now func() time.Time) {
	retry := w.reads().retry
	var work retrying
	for ctx.Err() == nil {
		at := now()
		work.stand(w.owesIssueReconcile() || w.taskIssues != nil && w.taskIssues.owesRetry(), at, retry)
		var timer <-chan time.Time
		var armed legionclock.Timer
		switch {
		case work.due.IsZero():
		case w.recheckAfter != nil:
			timer = w.recheckAfter(max(0, work.due.Sub(at)))
		default:
			armed = clock.NewTimer(max(0, work.due.Sub(at)))
			timer = armed.C()
		}
		select {
		case <-ctx.Done():
		case <-w.issueReconcileWake:
			w.reconcileOwed(ctx)
		case <-timer:
			if isDue(work.due, now()) {
				if w.taskIssues != nil {
					w.taskIssues.retry(ctx)
				}
				w.reconcileOwed(ctx)
				work.ran(retry)
			}
		}
		if armed != nil {
			armed.Stop()
		}
	}
}

func (w *workflowRuntime) reconcileOwed(ctx context.Context) {
	w.issueReconcileMu.Lock()
	owed := w.issueReconcileOwed
	w.issueReconcileOwed = issueReconcileOwed{}
	w.issueReconcileReading = owed
	w.issueReconcileMu.Unlock()
	defer func() {
		w.issueReconcileMu.Lock()
		w.issueReconcileReading = issueReconcileOwed{}
		w.flowReasonVersion.Add(1)
		w.issueReconcileMu.Unlock()
	}()
	var left issueReconcileOwed
	switch {
	case owed.all:
		left = w.reconcileIssues(ctx, issueReconcileOnGap, nil)
	case len(owed.issues) != 0:
		keys := slices.Sorted(maps.Keys(owed.issues))
		if owed.after != "" {
			at, _ := slices.BinarySearch(keys, owed.after)
			if at < len(keys) && keys[at] == owed.after {
				at++
			}
			keys = slices.Concat(keys[at:], keys[:at])
		}
		left = w.reconcileIssues(ctx, issueReconcileOnGiveUp, keys)
	default:
		return
	}
	if !left.all && len(left.issues) == 0 {
		return
	}
	w.issueReconcileMu.Lock()
	defer w.issueReconcileMu.Unlock()
	w.issueReconcileOwed.all = w.issueReconcileOwed.all || left.all
	w.flowReasonVersion.Add(1)
	if left.after != "" {
		w.issueReconcileOwed.after = left.after
	}
	for issue := range left.issues {
		if w.issueReconcileOwed.issues == nil {
			w.issueReconcileOwed.issues = map[string]bool{}
		}
		w.issueReconcileOwed.issues[issue] = true
	}
}

func issueStale(recorded record.Issue, summary dispatch.IssueSummary) bool {
	if !recorded.Behind(summary.LastSeq) {
		return false
	}
	return summary.Status != recorded.DispatchStatus || summary.HandedOver != recorded.HandedOver ||
		storetext.Text(intake.ParentKey(summary.Parent)) != intake.ParentKey(recorded.Parent) || recorded.Status != recorded.DispatchStatus
}

func summaryOf(issue dispatch.Issue) dispatch.IssueSummary {
	return dispatch.IssueSummary{Key: issue.Key, CreatedAt: issue.CreatedAt, Title: issue.Title, Status: issue.Status, Parent: issue.Parent, Rank: issue.Rank,
		HandedOver: issue.HandedOver, Priority: issue.Priority, Resolved: issue.Resolved, Labels: issue.Labels,
		PrimaryArtifactID: issue.PrimaryArtifactID, LastSeq: issue.LastSeq, RankRevision: issue.RankRevision, ResolvedRepo: issue.ResolvedRepo,
		BlockedBy: issue.BlockedBy, ClaimedBy: issue.Claim.Holder(), ClaimUnread: issue.ClaimUnread}
}

func (w *workflowRuntime) reconcileIssues(ctx context.Context, cause string, keys []string) issueReconcileOwed {
	var issues []dispatch.IssueSummary
	var left issueReconcileOwed
	if keys == nil {
		listing, cancel := context.WithTimeout(ctx, w.callBounds().attempt)
		listed, err := w.dispatch.ListIssues(listing, w.dispatchProject, nil)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				w.log.Warn("workflow: the issue reconcile could not read Dispatch's listing; it reads it again", "cause", cause, "error", err)
			}
			return issueReconcileOwed{all: true}
		}
		issues = listed
		if err := w.readRankOrder(ctx); err != nil {
			if ctx.Err() == nil {
				w.log.Warn("could not read the committed order during issue reconciliation", "cause", cause, "error", err)
			}
			return issueReconcileOwed{all: true}
		}
	}
	owe := func(key string) {
		if left.issues == nil {
			left.issues = map[string]bool{}
		}
		left.issues[key] = true
	}
	reads := map[string]intake.DispatchIssue{}
	for at, key := range keys {
		read, cancel := context.WithTimeout(ctx, w.callBounds().attempt)
		issue, err := w.dispatch.IssueRow(read, key)
		cancel()
		if err != nil {
			var transient *dispatch.TransientError
			answered := !errors.As(err, &transient)
			if ctx.Err() == nil {
				w.log.Warn("workflow: the issue reconcile could not read an issue from Dispatch; it reads it again", "cause", cause,
					"issue", key, "answered", answered, "left", len(keys)-at-1, "error", err)
			}
			owe(key)
			if answered {
				continue
			}
			for _, rest := range keys[at+1:] {
				owe(rest)
			}
			left.after = key
			break
		}
		issues = append(issues, summaryOf(issue))
		reads[key] = intake.ObservedIssue(issue)
	}
	failed := func() issueReconcileOwed {
		if keys == nil {
			return issueReconcileOwed{all: true}
		}
		owed := issueReconcileOwed{issues: maps.Clone(left.issues), after: left.after}
		if owed.issues == nil {
			owed.issues = map[string]bool{}
		}
		for _, summary := range issues {
			owed.issues[summary.Key] = true
		}
		return owed
	}
	if err := w.reconcileTaskAdmission(ctx, issues, false); err != nil {
		w.log.Warn("could not reconcile current admission work", "cause", cause, "error", err)
		return failed()
	}
	return left
}

func (w *workflowRuntime) issueRecords(ctx context.Context) (map[string]*record.Issue, error) {
	var issues []record.Issue
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issues, err = w.records.Issues(ctx, tx)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the records: %w", err)
	}
	return recordsByKey(issues), nil
}

func (w *workflowRuntime) recordsOfFacts(ctx context.Context, tx pgx.Tx, facts []intake.DispatchIssue) (map[string]*record.Issue, error) {
	records := make(map[string]*record.Issue, len(facts))
	for _, fact := range facts {
		issue, err := w.records.Issue(ctx, tx, fact.Key)
		if err != nil {
			return nil, fmt.Errorf("read the record of %s in the listing's transaction: %w", fact.Key, err)
		}
		records[fact.Key] = issue
	}
	return records, nil
}
