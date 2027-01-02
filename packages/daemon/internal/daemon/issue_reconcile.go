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

func (o *issueReconcileOwed) add(issue string) {
	if o.issues == nil {
		o.issues = map[string]bool{}
	}
	o.issues[issue] = true
}

func (w *workflowRuntime) wakeIssueReconcile(issue string) {
	w.wakeIssueReconcileFor(issue, true)
}

func (w *workflowRuntime) wakeIssueReconcileFor(issue string, fresh bool) {
	w.issueReconcileMu.Lock()
	w.issueReconcileOwed.add(issue)
	if fresh {
		w.issueReconcileFresh.add(issue)
	}
	w.flowReasonVersion.Add(1)
	w.issueReconcileMu.Unlock()
	wake(w.issueReconcileWake)
}

func (w *workflowRuntime) wakeIssueRelist() {
	w.issueReconcileMu.Lock()
	w.issueReconcileOwed.all = true
	w.issueReconcileFresh.all = true
	w.flowReasonVersion.Add(1)
	w.issueReconcileMu.Unlock()
	wake(w.issueReconcileWake)
}

func (w *workflowRuntime) relistCovered() {
	w.issueReconcileMu.Lock()
	defer w.issueReconcileMu.Unlock()
	w.issueReconcileOwed.all = false
	w.issueReconcileFresh.all = false
	w.flowReasonVersion.Add(1)
}

func (w *workflowRuntime) owesIssueReconcile() bool {
	w.issueReconcileMu.Lock()
	defer w.issueReconcileMu.Unlock()
	return w.issueReconcileOwed.all || len(w.issueReconcileOwed.issues) != 0
}

func (w *workflowRuntime) runIssueReconciliation(ctx context.Context, clock legionclock.Clock, now func() time.Time) {
	retry := w.reads().retry
	var work, linkWork retrying
	linkReads := w.taskIssues != nil && w.linkDebtWake != nil
	if linkReads {
		w.payLinkDebt(ctx, true)
	}
	reconcile := func() {
		w.reconcileOwed(ctx)
		if w.linkDebtYielded {
			w.payLinkDebt(ctx, false)
		}
	}
	for ctx.Err() == nil {
		at := now()
		work.stand(w.owesIssueReconcile() || w.taskIssues != nil && w.taskIssues.owesRetry(), at, retry)
		linkWork.stand(linkReads, at, retry)
		due := work.due
		if due.IsZero() || !linkWork.due.IsZero() && linkWork.due.Before(due) {
			due = linkWork.due
		}
		var timer <-chan time.Time
		var armed legionclock.Timer
		switch {
		case due.IsZero():
		case w.recheckAfter != nil:
			timer = w.recheckAfter(max(0, due.Sub(at)))
		default:
			armed = clock.NewTimer(max(0, due.Sub(at)))
			timer = armed.C()
		}
		select {
		case <-ctx.Done():
		case <-w.issueReconcileWake:
			reconcile()
		case <-w.linkDebtWake:
			w.payLinkDebt(ctx, false)
		case <-timer:
			if isDue(work.due, now()) {
				if w.taskIssues != nil {
					w.taskIssues.retry(ctx)
				}
				reconcile()
				work.ran(retry)
			}
			if isDue(linkWork.due, now()) {
				w.payLinkDebt(ctx, true)
				linkWork.ran(retry)
			}
		}
		w.keepIssueReconcileFresh()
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
	cause := issueReconcileOnGiveUp
	if owed.all {
		cause = issueReconcileOnGap
	}
	keys := slices.Sorted(maps.Keys(owed.issues))
	if owed.after != "" {
		at, _ := slices.BinarySearch(keys, owed.after)
		if at < len(keys) && keys[at] == owed.after {
			at++
		}
		keys = slices.Concat(keys[at:], keys[:at])
	}
	left := w.reconcileIssues(ctx, cause, keys)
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
		w.issueReconcileOwed.add(issue)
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
		PrimaryArtifactID: issue.PrimaryArtifactID, LastSeq: issue.LastSeq, CancelledCloseSeq: issue.CancelledCloseSeq,
		RankRevision: issue.RankRevision, ResolvedRepo: issue.ResolvedRepo,
		BlockedBy: issue.BlockedBy, ClaimedBy: issue.Claim.Holder(), ClaimUnread: issue.ClaimUnread}
}

func (w *workflowRuntime) reconcileIssues(ctx context.Context, cause string, keys []string) issueReconcileOwed {
	var issues []dispatch.IssueSummary
	var complete []dispatch.IssueSummary
	var left issueReconcileOwed
	reads := map[string]dispatch.Issue{}
	relist := cause == issueReconcileOnGap
	owe := func(key string) {
		left.add(key)
	}
	failed := func() issueReconcileOwed {
		left.all = relist
		for _, key := range keys {
			owe(key)
		}
		return left
	}
	if relist {
		listed, err := w.dispatch.ListIssues(ctx, w.dispatchProject, nil)
		if err != nil {
			if ctx.Err() == nil {
				w.log.Warn("workflow: the issue reconcile could not read Dispatch's listing; it reads it again", "cause", cause, "error", err)
			}
			return failed()
		}
		issues = listed
		complete = slices.Clone(listed)
		w.spreadIssueReconcileFresh(listed)
	}
	listedAt := make(map[string]int)
	if len(keys) != 0 {
		for i, summary := range issues {
			listedAt[summary.Key] = i
		}
	}
	minimum := func(key string) int64 {
		if at, listed := listedAt[key]; listed {
			return issues[at].LastSeq
		}
		return 0
	}
	for at, key := range keys {
		atListed, listed := listedAt[key]
		need := minimum(key)
		issue, err := w.readIssueThrough(ctx, key, need)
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
		if !listed {
			issues = append(issues, summaryOf(issue))
		} else if issue.LastSeq > issues[atListed].LastSeq {
			issues[atListed] = summaryOf(issue)
		}
		reads[key] = issue
	}
	if w.taskIssues != nil {
		if relist {
			if len(left.issues) != 0 {
				issues = slices.DeleteFunc(slices.Clone(issues), func(summary dispatch.IssueSummary) bool {
					return left.issues[summary.Key]
				})
			}
			read, err := w.readListedMoves(ctx, cause, issues, reads, owe)
			if err != nil {
				if ctx.Err() == nil {
					w.log.Warn("workflow: the issue reconcile could not read the records; it reads them again", "cause", cause, "error", err)
				}
				return failed()
			}
			issues = read
		}
		if err := w.reconcileReadTaskAdmission(ctx, issues, reads, false, owe); err != nil {
			w.log.Warn("could not reconcile current admission work", "cause", cause, "error", err)
			return failed()
		}
		if err := w.noteReadLinksOwed(ctx, reads); err != nil {
			w.log.Warn("workflow: could not record link debt from issue details", "cause", cause, "error", err)
			return failed()
		}
		if err := w.noteListedLinksOwed(ctx, complete); err != nil {
			w.log.Warn("workflow: could not record link debt from the full Dispatch listing", "cause", cause, "error", err)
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
		reads[key] = issue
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
	if err := w.noteReadLinksOwed(ctx, reads); err != nil {
		w.log.Warn("workflow: could not record link debt from issue details", "cause", cause, "error", err)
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

type issueDetailBehind struct {
	key         string
	shown, need int64
}

func (e issueDetailBehind) Error() string {
	return fmt.Sprintf("issue detail for %s is at revision %d, need at least %d", e.key, e.shown, e.need)
}

func (w *workflowRuntime) readIssueThrough(ctx context.Context, key string, through int64) (dispatch.Issue, error) {
	ctx, cancel := context.WithTimeout(ctx, w.callBounds().attempt)
	defer cancel()
	issue, err := w.dispatch.IssueRow(ctx, key)
	if err != nil {
		return dispatch.Issue{}, err
	}
	if w.taskIssues != nil && issue.Key != key {
		return dispatch.Issue{}, fmt.Errorf("Dispatch returned issue %q for %s", issue.Key, key)
	}
	if issue.LastSeq < through {
		return dispatch.Issue{}, issueDetailBehind{key: key, shown: issue.LastSeq, need: through}
	}
	return issue, nil
}

func (w *workflowRuntime) readListedMoves(ctx context.Context, cause string, issues []dispatch.IssueSummary,
	reads map[string]dispatch.Issue, owe func(string)) ([]dispatch.IssueSummary, error) {
	records, err := w.issueRecords(ctx)
	if err != nil {
		return nil, err
	}
	moves := map[string]int64{}
	for _, summary := range issues {
		if _, read := reads[summary.Key]; read {
			continue
		}
		recorded := records[summary.Key]
		if recorded != nil && !recorded.Behind(summary.LastSeq) {
			continue
		}
		// Admission can record a new issue or advance one another writer records after this read.
		if intake.ListedIssue(summary).AdmissionBound() || recorded != nil && issueStale(*recorded, summary) {
			moves[summary.Key] = summary.LastSeq
		}
	}
	keys := slices.Sorted(maps.Keys(moves))
	rows := map[string]dispatch.IssueSummary{}
	unread := map[string]bool{}
	for at, key := range keys {
		issue, err := w.readIssueThrough(ctx, key, moves[key])
		if err != nil {
			var transient *dispatch.TransientError
			answered := !errors.As(err, &transient)
			if ctx.Err() == nil {
				w.log.Warn("workflow: the issue reconcile could not read the row of an issue its listing moves; it reads it again",
					"cause", cause, "issue", key, "answered", answered, "left", len(keys)-at-1, "error", err)
			}
			owe(key)
			unread[key] = true
			if answered {
				continue
			}
			for _, rest := range keys[at+1:] {
				owe(rest)
				unread[rest] = true
			}
			break
		}
		reads[key] = issue
		if issue.LastSeq > moves[key] {
			rows[key] = summaryOf(issue)
		}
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
