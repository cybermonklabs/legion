package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// The causes of an issue reconcile's pass (reconcileIssues), which each of its lines names: the
// intake's give-up of a Dispatch event (wakeIssueReconcile), the Dispatch consumer created past a
// gap (wakeIssueRelist), and a parent's entry into its tree, which the todo children waiting on it
// follow (readWaitingChildren).
const (
	issueReconcileOnGiveUp      = "give-up"
	issueReconcileOnGap         = "consumer gap"
	issueReconcileOnParentEntry = "parent entry"
)

// issueRepairedLine is the Warn line the issue reconcile writes for each field of a record its
// listing's transaction changed: each one is a move whose event the daemon never applied.
const issueRepairedLine = "workflow: the issue reconcile repaired the daemon's copy of an issue from Dispatch"

// issueLeftLine is the Info line the issue reconcile writes for a record it found behind Dispatch
// and whose record its transaction changed nothing of: admission held the summary for the Dispatch
// consumer to reach the stream (admit's Recover), the move's own path keeps the record where it
// stands, or a newer fact had already moved the record past what the reconcile read.
const issueLeftLine = "workflow: the issue reconcile changed nothing of a record behind what Dispatch showed it"

// leftOutOfAdmissionLine is the Info line the issue reconcile writes for a stale issue its listing
// left out of admission's decision, which it owes a read of again.
const leftOutOfAdmissionLine = "workflow: the issue reconcile's listing left a stale issue out of admission's decision; it reads it again"

// waitingChildRecordedLine is the Info line the issue reconcile writes for each unrecorded todo
// child it applied (waitingChild), saying whether the listing's transaction recorded it.
const waitingChildRecordedLine = "workflow: the issue reconcile applied a todo child the daemon held no record of"

// waitingChild says whether summary, Dispatch's reading of an issue the daemon holds no record of
// (recorded nil), shows a todo child: a child set todo while its parent had no record, which only
// a listing records once its parent has entered the tree (readWaitingChildren).
func waitingChild(recorded *record.Issue, summary dispatch.IssueSummary) bool {
	return recorded == nil && summary.Status == "todo" && intake.ParentKey(summary.Parent) != ""
}

// issueReconcileOwed is what the issue reconcile's next pass owes (reconcileOwed): the issues whose
// Dispatch event the intake gave up, by key, the todo children waiting on a parent that entered its
// tree (waiting), by key, and whether every issue of the project is owed a read. after is the key a
// pass stopped on at a read Dispatch did not answer, empty for none: the next pass reads the keys
// sorted after it first, so one issue whose read never answers does not keep every issue sorted
// after it unread.
type issueReconcileOwed struct {
	issues  map[string]bool
	waiting map[string]bool
	all     bool
	after   string
}

// wakeIssueReconcile owes the issue reconcile a read of issue and asks the refresher for its pass
// at once: the intake gave up a Dispatch event of issue (intake.ConsumerSpec.DispatchGivenUp),
// whose move no other event would tell the daemon.
func (w *workflowRuntime) wakeIssueReconcile(issue string) {
	w.issueReconcileMu.Lock()
	if w.issueReconcileOwed.issues == nil {
		w.issueReconcileOwed.issues = map[string]bool{}
	}
	w.issueReconcileOwed.issues[issue] = true
	w.issueReconcileMu.Unlock()
	wake(w.issueReconcileWake)
}

// readWaitingChildren is the workflow's Config.ReadWaitingChildren: it owes the issue reconcile a
// read of each of keys, a todo child that waits on a parent that has entered its tree, and asks the
// refresher for its pass at once. The reconcile applies each such child as the boot's listing does,
// its todo's writer read from its log (listedTodo), so the engine records it under its parent by the
// rule its own todo meets.
func (w *workflowRuntime) readWaitingChildren(keys []string) {
	w.issueReconcileMu.Lock()
	if w.issueReconcileOwed.waiting == nil {
		w.issueReconcileOwed.waiting = map[string]bool{}
	}
	for _, key := range keys {
		w.issueReconcileOwed.waiting[key] = true
	}
	w.issueReconcileMu.Unlock()
	wake(w.issueReconcileWake)
}

// wakeIssueRelist owes the issue reconcile a read of every issue of the project and asks the
// refresher for its pass at once: the Dispatch consumer was created where the stream may have
// passed events it never delivered (intake.ConsumerSpec.DispatchGap), of issues nobody can name.
func (w *workflowRuntime) wakeIssueRelist() {
	w.issueReconcileMu.Lock()
	w.issueReconcileOwed.all = true
	w.issueReconcileMu.Unlock()
	wake(w.issueReconcileWake)
}

// relistCovered says the read of every issue the reconcile owes is made elsewhere: the boot's own
// listing (reconcile), read after the consumers were opened, holds every move a consumer created past
// a gap at that open may have missed.
func (w *workflowRuntime) relistCovered() {
	w.issueReconcileMu.Lock()
	defer w.issueReconcileMu.Unlock()
	w.issueReconcileOwed.all = false
}

// owesIssueReconcile says whether the issue reconcile owes any read: the cause of the refresher's
// ninth job (refreshRepositories), which runs again on the refresher's retry while a pass leaves a
// read owed.
func (w *workflowRuntime) owesIssueReconcile() bool {
	w.issueReconcileMu.Lock()
	defer w.issueReconcileMu.Unlock()
	return w.issueReconcileOwed.all || len(w.issueReconcileOwed.issues) != 0 || len(w.issueReconcileOwed.waiting) != 0
}

// reconcileOwed is the refresher's ninth job: one pass of the issue reconcile over what it owes,
// taken whole under issueReconcileMu, so what is owed after is owed to the next pass. A read of
// every issue covers each owed issue, and each waiting child, too. A read the pass could not make
// is owed again, and the keys are read from the one after the key the last pass stopped on
// (issueReconcileOwed.after).
func (w *workflowRuntime) reconcileOwed(ctx context.Context) {
	w.issueReconcileMu.Lock()
	owed := w.issueReconcileOwed
	w.issueReconcileOwed = issueReconcileOwed{}
	w.issueReconcileMu.Unlock()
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
	}
	if !owed.all && len(owed.waiting) != 0 {
		waiting := w.reconcileIssues(ctx, issueReconcileOnParentEntry, slices.Sorted(maps.Keys(owed.waiting)))
		left.all = left.all || waiting.all
		left.waiting = waiting.issues
	}
	if !left.all && len(left.issues) == 0 && len(left.waiting) == 0 {
		return
	}
	w.issueReconcileMu.Lock()
	defer w.issueReconcileMu.Unlock()
	w.issueReconcileOwed.all = w.issueReconcileOwed.all || left.all
	if left.after != "" {
		w.issueReconcileOwed.after = left.after
	}
	for issue := range left.issues {
		if w.issueReconcileOwed.issues == nil {
			w.issueReconcileOwed.issues = map[string]bool{}
		}
		w.issueReconcileOwed.issues[issue] = true
	}
	for issue := range left.waiting {
		if w.issueReconcileOwed.waiting == nil {
			w.issueReconcileOwed.waiting = map[string]bool{}
		}
		w.issueReconcileOwed.waiting[issue] = true
	}
}

// issueStale says whether recorded, the daemon's copy of an issue, may hold less than summary,
// Dispatch's reading of it, shows: the reading has run past the record (record.Issue.Behind), and
// either it shows another status than the one the record last saw Dispatch show (DispatchStatus),
// another legion label (HandedOver) or another parent, compared as the store keeps one
// (storetext.Text), or the record's own status differs from that Dispatch status. The last is a
// record whose status a move can change with no difference in the three: a closed issue a person
// moved away and back while the daemon lost both events shows the same status at both ends, and
// only the issue's log, which the listing's preparation reads (listedWrite), proves the move. A
// reading at or below the record's sequence is never stale: the record has applied all it shows. A
// title, a rank or a priority makes no record stale: none of them starts or stops work.
func issueStale(recorded record.Issue, summary dispatch.IssueSummary) bool {
	if !recorded.Behind(summary.LastSeq) {
		return false
	}
	return summary.Status != recorded.DispatchStatus || summary.HandedOver != recorded.HandedOver ||
		storetext.Text(intake.ParentKey(summary.Parent)) != intake.ParentKey(recorded.Parent) || recorded.Status != recorded.DispatchStatus
}

// issueChange is one field of an issue's record the reconcile's transaction changed: the field's
// name, as the reconcile's lines name it, and its value before and after.
type issueChange struct {
	field, before, after string
}

// issueChanges is each field of before, an issue's record as the listing's transaction found it, that
// after, the record as the transaction left it, holds otherwise: the status the record saw Dispatch
// show (status), the daemon's own status of the issue (workflow status), the legion label (label)
// and the Dispatch parent (parent). It is none where either is nil.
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

// summaryOf is issue, Dispatch's row of one issue (dispatch.Client.IssueRow), as the listing would
// show it, for the listing's path to apply.
func summaryOf(issue dispatch.Issue) dispatch.IssueSummary {
	return dispatch.IssueSummary{Key: issue.Key, Title: issue.Title, Status: issue.Status, Parent: issue.Parent, Rank: issue.Rank,
		HandedOver: issue.HandedOver, Priority: issue.Priority, Resolved: issue.Resolved, Labels: issue.Labels,
		PrimaryArtifactID: issue.PrimaryArtifactID, LastSeq: issue.LastSeq, RankRevision: issue.RankRevision, ResolvedRepo: issue.ResolvedRepo,
		BlockedBy: issue.BlockedBy, ClaimedBy: issue.Claim.Holder(), ClaimUnread: issue.ClaimUnread}
}

// reconcileIssues is one pass of the issue reconcile: it repairs the daemon's copy of issues (each
// record's Dispatch status, label and parent) from Dispatch, the one source of all three, where the
// intake knows it lost an event. The copy moves only on Dispatch's events, the boot's listing and
// the daemon's own writes, so a lost event left the record wrong until the issue's next edit or the
// next boot, and every decision on it meanwhile — stop, start, re-admit — was made on the stale
// copy. Each loss is repaired where the intake detects it, and nowhere else: keys names the issues
// whose Dispatch event the intake gave up, each read singly (dispatch.Client.IssueRow), and no keys
// asks for every issue of the project, read in the boot's own listing (dispatch.Client.ListIssues),
// since the Dispatch consumer created past a gap may have missed events of any issue. No clock runs
// it: a stale record found with no such cause would name a loss the intake does not yet detect,
// which is to be fixed where it happens.
//
// Each record the reading shows stale (issueStale) is applied as a recovery's listing is
// (reconcileListing, boot false), scoped to the issues still behind once the catch-up of their own
// writes has applied: through admission's reconcile (admit's Recover), which runs a status move
// through the engine's own transition table as the move's event would, the move's author read from
// the issue's event log (listedWrite), and records a label or parent as that event's observation.
// That is the path the boot's listing takes, so the reconcile adds no second writer and no second
// decision: a lost backlog stops the issue, a lost done closes it in the record, a lost label removal
// takes a waiting root out of the line, and a session's lost status is set back, each as the
// delivered event would. The reconcile makes no Dispatch write of its own; the writes the path
// makes are the delivered event's own, queued through the outbox (a session's set-back queues a
// record.ReassertStatusWrite row, as workflow's sessionStatusWrite does for that event).
//
// Each record the reading has run past (record.Issue.Behind) that shows Dispatch's status, label
// and parent already is level, not stale, and is applied through the same listing: admission
// records the reading's sequence and its title, rank and priority on it at once (admit's
// applyListed), also while it holds the key for the Dispatch consumer to catch up (admit's
// summaryLevel). A level record left at its old sequence would let an older event of the issue,
// delivered after the read or replayed from its give-up (`legion intake replay`), apply above that
// sequence and move the record back to a status Dispatch has left. A replay of an issue admission
// holds waits for the release (intake.ReplayHeldError).
//
// The read's sequence fences the events it passed, so the record takes from the row what those
// events carry past their sequence fence and the listing does not (workflow.Engine.TakeRead): the
// row's links, and the refresh of a request that waits for its merge read. Every row the pass applies
// is a row it read singly (dispatch.Client.IssueRow), which names the issue's links: a gap's pass
// lists summaries, which carry none, so it reads the row of each record its listing has run past
// and applies that row in place of the summary, and the sequence and the links come from one read.
// A pass with no record behind its reading opens no transaction and reads no event log.
//
// Only the reads of what Dispatch shows take the attempt bound, each its own. The reads of the
// issues' event logs and the transaction run under ctx, the refresher's, as the boot's listing runs
// under the boot's: each Dispatch read is bounded by the client's own request bound
// (dispatch.HTTPClient), so a pass with many stale issues reads each in its turn and commits.
//
// The repairs are what the listing's transaction changed (listingWatch, issueChanges), never what a
// fact applied before or after it, for each issue the listing found stale on the record it read
// (an issue level at the pass's first read that an event made stale before the listing is one):
// each field changed is logged at Warn (issueRepairedLine), naming the issue, the field and both
// values, and counted (issueRepairs), the count riding on the line. A stale record the transaction
// changed nothing of is logged at Info (issueLeftLine): a summary admission holds for the consumer
// is applied at its release, which counts no repair.
//
// An unrecorded todo child the reading shows (waitingChild) is applied the same way: its todo,
// applied while its parent had no record, recorded nothing, and makes no event again, so only a
// listing records it now its parent has entered the tree, its todo's writer read from its log
// (listedTodo). The line says whether the transaction recorded it (waitingChildRecordedLine).
//
// It answers what the pass could not read or apply, for the refresher to owe again: every issue,
// where the listing, the records or the apply failed; each issue whose own read failed, and, where
// a read answered nothing at all (a dispatch.TransientError, which is no answer about that issue),
// each issue after it, since the reads that follow would meet the same outage and hold the
// refresher's one goroutine through a bound each, with the key it stopped on, which the next pass
// reads the keys after first (issueReconcileOwed.after); and each issue behind its reading the
// listing kept for admission's decision and then left out of it, whose own event log it could not
// read (listedWriteLeftOut) or whose own status write has not settled (outsidePendingOwnWrites),
// which the transaction therefore holds no record of (listingWatch). A stale issue the listing's
// own catch-up made level before that decision is level, and owed nothing once the decision takes
// its sequence. cause names what started it.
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
	}
	owe := func(key string) {
		if left.issues == nil {
			left.issues = map[string]bool{}
		}
		left.issues[key] = true
	}
	// reads is each issue's row as Dispatch answered it, by key: the listing takes from it what a
	// Dispatch event of the issue carries past its sequence fence (workflow.Engine.TakeRead). A
	// gap's pass lists summaries, which carry no links, so it reads the row of each record the
	// listing has run past below.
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
			// Dispatch answered nothing at all, which says nothing of this issue: every read after
			// it would meet the same outage and spend a bound of the refresher's one goroutine.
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
	records, err := w.issueRecords(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("workflow: the issue reconcile could not read the records; it reads them again", "cause", cause, "error", err)
		}
		return failed()
	}
	// behind is each record the reading has run past, and stale the ones of them whose status,
	// label or parent the reading changes: the rest are level, and take the reading's sequence.
	stale := map[string]dispatch.IssueSummary{}
	behind := map[string]dispatch.IssueSummary{}
	for _, summary := range issues {
		recorded := records[summary.Key]
		if waitingChild(recorded, summary) {
			// An unrecorded todo child has no record to be behind: the reading is all there is of it.
			behind[summary.Key] = summary
			stale[summary.Key] = summary
			continue
		}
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
	// A gap's pass has only the listing's summaries, which carry no links, so each record the
	// listing has run past is read as a row of its own, and that row stands in for the summary:
	// the sequence admission records and what TakeRead takes under it then come from one read. An
	// issue whose row the pass cannot read is owed and left out of this pass, so no record takes a
	// sequence under links nobody read.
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
			// Dispatch answered nothing at all, which says nothing of this issue: every read after
			// it would meet the same outage and spend a bound of the refresher's one goroutine, as
			// the key-scoped reads above stop for. The pass applies the rows it read and owes the
			// rest.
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
		if recorded == nil {
			// An unrecorded issue is behind only as a todo child that waits on its parent's entry,
			// which its row still shows or no longer does.
			if waitingChild(nil, summary) {
				behind[key], stale[key] = summary, summary
			} else {
				delete(behind, key)
				delete(stale, key)
			}
			continue
		}
		if !recorded.Behind(summary.LastSeq) {
			// The row the listing ran past is the row the record holds: Dispatch moved it back, or
			// an event of it landed between the listing and this read.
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
	// kept is each issue the listing found stale on the record it read once its catch-up had
	// applied, whatever the pass's first read found, and level each other issue it found behind the
	// reading then: each one it kept for admission's decision. An issue level at the first read that
	// an event made stale before the listing read it is stale here, so its repair is logged.
	kept, level := map[string]bool{}, map[string]bool{}
	if _, _, err := w.reconcileListing(ctx, issues, func(records map[string]*record.Issue, summary dispatch.IssueSummary) bool {
		_, isBehind := behind[summary.Key]
		recorded := records[summary.Key]
		if isBehind && waitingChild(recorded, summary) {
			kept[summary.Key] = true
			return true
		}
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
	// Every issue the listing kept for admission's decision, stale or level: one left out of the
	// decision is owed again; the repairs of one decided are what the transaction changed of its
	// record (issueChanges), whatever the pass's earlier reads found, so a record an event made stale
	// after them is repaired with its line.
	for _, key := range slices.Sorted(maps.Keys(behind)) {
		if !kept[key] && !level[key] {
			continue
		}
		summary := behind[key]
		if _, decided := watch.before[key]; !decided {
			// The listing kept the issue for admission's decision and then left it out of it, so
			// nothing applied what it showed, its record keeps its old sequence, and no later listing
			// is due: the pass owes it again.
			if kept[key] {
				w.log.Info(leftOutOfAdmissionLine, "issue", key, "dispatch", summary.Status, "sequence", summary.LastSeq, "cause", cause)
			} else {
				w.log.Debug("workflow: the issue reconcile's listing left a level issue behind Dispatch out of admission's decision; it reads it again",
					"issue", key, "sequence", summary.LastSeq, "cause", cause)
			}
			owe(key)
			continue
		}
		if watch.before[key] == nil {
			w.log.Info(waitingChildRecordedLine, "issue", key, "recorded", watch.after[key] != nil, "sequence", summary.LastSeq, "cause", cause)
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

// issueRecords is every record, by key, read in one read-only transaction.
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

// recordsOfFacts is the record of each issue of facts, by key, read in tx, nil for one the workflow
// does not record (listingWatch).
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
