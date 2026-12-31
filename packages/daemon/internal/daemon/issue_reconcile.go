package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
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

const issueRepairedLine = "workflow: the issue reconcile repaired the daemon's copy of an issue from Dispatch"

const issueLeftLine = "workflow: the issue reconcile changed nothing of a record behind what Dispatch showed it"

const leftOutOfAdmissionLine = "workflow: the issue reconcile's listing left a stale issue out of admission's decision; it reads it again"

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
	if !owed.all && len(owed.issues) == 0 {
		return
	}
	var left issueReconcileOwed
	if owed.all {
		left = w.reconcileIssues(ctx, issueReconcileOnGap, nil)
	}
	if len(owed.issues) != 0 {
		keys := slices.Sorted(maps.Keys(owed.issues))
		if owed.after != "" {
			at, _ := slices.BinarySearch(keys, owed.after)
			if at < len(keys) && keys[at] == owed.after {
				at++
			}
			keys = slices.Concat(keys[at:], keys[:at])
		}
		read := w.reconcileIssues(ctx, issueReconcileOnGiveUp, keys)
		left.all = left.all || read.all
		left.after = read.after
		for issue := range read.issues {
			if left.issues == nil {
				left.issues = map[string]bool{}
			}
			left.issues[issue] = true
		}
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

type issueChange struct {
	field, before, after string
}

func issueChanges(before, after *record.Issue) []issueChange {
	if before == nil || after == nil {
		return nil
	}
	var changed []issueChange
	if before.DispatchStatus != after.DispatchStatus {
		changed = append(changed, issueChange{field: "status", before: before.DispatchStatus, after: after.DispatchStatus})
	}
	if before.Status != after.Status {
		changed = append(changed, issueChange{field: "workflow status", before: before.Status, after: after.Status})
	}
	if before.HandedOver != after.HandedOver {
		changed = append(changed, issueChange{field: "label", before: strconv.FormatBool(before.HandedOver), after: strconv.FormatBool(after.HandedOver)})
	}
	if was, now := intake.ParentKey(before.Parent), intake.ParentKey(after.Parent); was != now {
		changed = append(changed, issueChange{field: "parent", before: was, after: now})
	}
	return changed
}

func summaryOf(issue dispatch.Issue) dispatch.IssueSummary {
	return dispatch.IssueSummary{Key: issue.Key, CreatedAt: issue.CreatedAt, Title: issue.Title, Status: issue.Status, Parent: issue.Parent, Rank: issue.Rank,
		HandedOver: issue.HandedOver, Priority: issue.Priority, Resolved: issue.Resolved, Labels: issue.Labels,
		PrimaryArtifactID: issue.PrimaryArtifactID, LastSeq: issue.LastSeq, CancelledCloseSeq: issue.CancelledCloseSeq, RankRevision: issue.RankRevision, ResolvedRepo: issue.ResolvedRepo,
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
	if w.taskIssues != nil {
		if keys == nil {
			read, err := w.readListedMoves(ctx, cause, issues, reads, owe)
			if err != nil {
				if ctx.Err() == nil {
					w.log.Warn("workflow: the issue reconcile could not read the records; it reads them again", "cause", cause, "error", err)
				}
				return failed()
			}
			issues = read
		}
		if err := w.reconcileReadTaskAdmission(ctx, issues, reads, false); err != nil {
			w.log.Warn("could not reconcile current admission work", "cause", cause, "error", err)
			return failed()
		}
		return left
	}
	records, err := w.issueRecords(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("workflow: the issue reconcile could not read the records; it reads them again", "cause", cause, "error", err)
		}
		return failed()
	}
	stale := map[string]dispatch.IssueSummary{}
	behind := map[string]dispatch.IssueSummary{}
	for _, summary := range issues {
		recorded := records[summary.Key]
		if recorded == nil || !recorded.Behind(summary.LastSeq) {
			continue
		}
		behind[summary.Key] = summary
		if issueStale(*recorded, summary) {
			stale[summary.Key] = summary
		}
	}
	if len(behind) == 0 {
		w.log.Debug("workflow: the issue reconcile found every record it read level with Dispatch", "cause", cause, "read", len(issues))
		return left
	}
	gapReads := slices.Sorted(maps.Keys(behind))
	for at, key := range gapReads {
		if _, read := reads[key]; read {
			continue
		}
		row, cancel := context.WithTimeout(ctx, w.callBounds().attempt)
		issue, err := w.dispatch.IssueRow(row, key)
		cancel()
		if err != nil {
			var transient *dispatch.TransientError
			answered := !errors.As(err, &transient)
			if ctx.Err() == nil {
				w.log.Warn("workflow: the issue reconcile could not read the row of an issue its listing has run past; it reads it again",
					"cause", cause, "issue", key, "answered", answered, "left", len(gapReads)-at-1, "error", err)
			}
			owe(key)
			delete(behind, key)
			delete(stale, key)
			if answered {
				continue
			}
			for _, rest := range gapReads[at+1:] {
				if _, read := reads[rest]; read {
					continue
				}
				owe(rest)
				delete(behind, rest)
				delete(stale, rest)
			}
			break
		}
		reads[key] = intake.ObservedIssue(issue)
		summary := summaryOf(issue)
		for at, listed := range issues {
			if listed.Key == key {
				issues[at] = summary
			}
		}
		recorded := records[key]
		if !recorded.Behind(summary.LastSeq) {
			delete(behind, key)
			delete(stale, key)
			continue
		}
		behind[key] = summary
		if issueStale(*recorded, summary) {
			stale[key] = summary
		} else {
			delete(stale, key)
		}
	}
	if len(behind) == 0 {
		return left
	}
	var watch listingWatch
	watch.reads = reads
	kept, level := map[string]bool{}, map[string]bool{}
	if _, _, err := w.reconcileListing(ctx, issues, func(records map[string]*record.Issue, summary dispatch.IssueSummary) bool {
		_, isBehind := behind[summary.Key]
		recorded := records[summary.Key]
		if !isBehind || recorded == nil || !recorded.Behind(summary.LastSeq) {
			return false
		}
		if issueStale(*recorded, summary) {
			kept[summary.Key] = true
		} else {
			level[summary.Key] = true
		}
		return true
	}, false, &watch); err != nil {
		if ctx.Err() == nil {
			w.log.Warn("workflow: the issue reconcile's apply did not commit; it reads Dispatch again", "cause", cause, "issues", slices.Sorted(maps.Keys(behind)), "error", err)
		}
		return failed()
	}
	for _, key := range slices.Sorted(maps.Keys(stale)) {
		if !kept[key] {
			w.log.Debug("workflow: the issue reconcile found a stale record level once the listing's catch-up applied", "issue", key, "cause", cause)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(behind)) {
		if !kept[key] && !level[key] {
			continue
		}
		summary := behind[key]
		if _, decided := watch.before[key]; !decided {
			if kept[key] {
				w.log.Info(leftOutOfAdmissionLine, "issue", key, "dispatch", summary.Status, "sequence", summary.LastSeq, "cause", cause)
			} else {
				w.log.Debug("workflow: the issue reconcile's listing left a level issue behind Dispatch out of admission's decision; it reads it again",
					"issue", key, "sequence", summary.LastSeq, "cause", cause)
			}
			owe(key)
			continue
		}
		changed := issueChanges(watch.before[key], watch.after[key])
		if len(changed) == 0 {
			if kept[key] {
				w.log.Info(issueLeftLine, "issue", key, "dispatch", summary.Status, "sequence", summary.LastSeq, "cause", cause)
			}
			continue
		}
		for _, change := range changed {
			w.log.Warn(issueRepairedLine, "issue", key, "field", change.field, "recorded", change.before, "now", change.after,
				"dispatch", summary.Status, "sequence", summary.LastSeq, "cause", cause, "repairs_total", w.issueRepairs.Add(1))
		}
	}
	return left
}

// readListedMoves reads the row of each listed issue whose record the native reconcile may move: a
// recorded issue behind Dispatch whose listing admission takes (an admission-bound todo) or whose
// status, label or parent the listing changes (issueStale). A listing carries no links; the row's go
// with the move (reconcileReadTaskAdmission). An issue whose row Dispatch does not answer is left out
// of this pass and owed a read of its own, as the legacy reconcile's gap reads leave it out, so that
// no listing moves its record without its links.
func (w *workflowRuntime) readListedMoves(ctx context.Context, cause string, issues []dispatch.IssueSummary,
	reads map[string]intake.DispatchIssue, owe func(string)) ([]dispatch.IssueSummary, error) {
	records, err := w.issueRecords(ctx)
	if err != nil {
		return nil, err
	}
	var moves []string
	for _, summary := range issues {
		recorded := records[summary.Key]
		if recorded == nil || !recorded.Behind(summary.LastSeq) {
			continue
		}
		if intake.ListedIssue(summary).AdmissionBound() || issueStale(*recorded, summary) {
			moves = append(moves, summary.Key)
		}
	}
	slices.Sort(moves)
	rows := map[string]dispatch.IssueSummary{}
	unread := map[string]bool{}
	for at, key := range moves {
		row, cancel := context.WithTimeout(ctx, w.callBounds().attempt)
		issue, err := w.dispatch.IssueRow(row, key)
		cancel()
		if err != nil {
			var transient *dispatch.TransientError
			answered := !errors.As(err, &transient)
			if ctx.Err() == nil {
				w.log.Warn("workflow: the issue reconcile could not read the row of an issue its listing moves; it reads it again",
					"cause", cause, "issue", key, "answered", answered, "left", len(moves)-at-1, "error", err)
			}
			owe(key)
			unread[key] = true
			if answered {
				continue
			}
			for _, rest := range moves[at+1:] {
				owe(rest)
				unread[rest] = true
			}
			break
		}
		reads[key] = intake.ObservedIssue(issue)
		rows[key] = summaryOf(issue)
	}
	read := make([]dispatch.IssueSummary, 0, len(issues))
	for _, summary := range issues {
		if unread[summary.Key] {
			continue
		}
		if row, ok := rows[summary.Key]; ok {
			summary = row
		}
		read = append(read, summary)
	}
	return read, nil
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
