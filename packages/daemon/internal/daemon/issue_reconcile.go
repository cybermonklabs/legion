package daemon

import (
	"context"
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
// refresher's interval (issueReconcileEvery), and the intake's give-up of a Dispatch event
// (wakeIssueReconcile).
const (
	issueReconcileOnInterval = "interval"
	issueReconcileOnGiveUp   = "give-up"
)

// issueRepairedLine is the Warn line the issue reconcile writes for each field of a record its
// listing's transaction changed: each one is a move whose event the daemon never applied.
const issueRepairedLine = "workflow: the issue reconcile repaired the daemon's copy of an issue from Dispatch's listing"

// issueLeftLine is the Info line the issue reconcile writes for a record it found behind Dispatch's
// listing and whose record its transaction changed nothing of: admission held the summary for the
// Dispatch consumer to reach the stream (admit's Recover), the listing left the issue out of its
// decision (reconcileListing), the move's own path keeps the record where it stands, or a newer fact
// had already moved the record past the listing. The next pass reads it again while it stays behind.
const issueLeftLine = "workflow: the issue reconcile changed nothing of a record behind Dispatch's listing; its next pass reads it again"

// wakeIssueReconcile asks the refresher for one pass of the issue reconcile at once: the intake's
// give-up of a Dispatch event (intake.ConsumerSpec.DispatchGivenUp), whose move nothing else would
// tell the daemon.
func (w *workflowRuntime) wakeIssueReconcile() { wake(w.issueReconcileWake) }

// issueStale says whether recorded, the daemon's copy of an issue, may hold less than summary,
// Dispatch's listing of it, shows: the listing has run past the record (record.Issue.Behind), and
// either it shows another status than the one the record last saw Dispatch show (DispatchStatus),
// another legion label (HandedOver) or another parent, compared as the store keeps one
// (storetext.Text), or the record's own status differs from that Dispatch status. The last is a
// record whose status a move can change with no difference in the three: a closed issue a person
// moved away and back while the daemon lost both events shows the same status at both ends, and
// only the issue's log, which the listing's preparation reads (listedWrite), proves the move. A
// listing at or below the record's sequence is never stale: the record has applied all it shows. A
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

// reconcileIssues is one pass of the issue reconcile, the refresher's ninth job: the controller
// pattern's resync of the daemon's copy of each issue (its record's Dispatch status, label and
// parent) from Dispatch, the one source of all three. The copy moves only on Dispatch's events, the
// boot's listing and the daemon's own writes, so an event the daemon loses (the intake gives it up,
// a durable consumer made fresh skips it, the stream drops it at 72 hours) would leave the record
// wrong until the issue's next edit or the next boot, and every decision on it meanwhile — stop,
// start, re-admit — would be made on the stale copy.
//
// A pass reads the project's listing, the read the boot's reconcile makes (dispatch.Client.ListIssues,
// bounded by the attempt bound), and keeps each recorded issue the listing shows the record stale
// against (issueStale). A pass that keeps none ends there: no event log is read, no transaction is
// opened, nothing is written. Otherwise the whole listing is applied as a recovery's listing is
// (applyListing, boot false), scoped to the issues still stale once the catch-up of their own
// writes has applied: through admission's reconcile (admit's Recover), which runs a status move
// through the engine's own transition table as the move's event would, the move's author read from
// the issue's event log (listedWrite), and records a label or parent as that event's observation.
// That is the path the boot's listing takes, so the reconcile adds no second writer and no second
// decision: a lost backlog stops the issue, a lost done closes it in the record, a lost label
// removal takes a waiting root out of the line, and a session's lost status is set back, each as
// the delivered event would, and the reconcile writes nothing to Dispatch. Its result is the record
// a rebuild from Dispatch's state gives, which the tree model proves is rule 2's running set
// (core/lean/Cores/Tree/Proofs.lean, engine_from_scratch, on infra-6532/tree-model).
//
// Only the listing shares the attempt bound. The reads of the issues' event logs and the
// transaction run under ctx, the refresher's, as the boot's listing runs under the boot's: each
// Dispatch read is bounded by the client's own request bound (dispatch.HTTPClient), so a pass with
// many stale issues reads each in its turn and commits, rather than spending one shared bound
// before its transaction starts and committing nothing at every pass.
//
// The repairs are what the listing's transaction changed (listingWatch, issueChanges), never what a
// fact applied before or after it: each field changed is logged at Warn (issueRepairedLine), naming
// the issue, the field and both values, and counted (issueRepairs), the count riding on the line. A
// stale record the transaction changed nothing of is logged at Info (issueLeftLine): a summary
// admission holds for the consumer is applied at its release, which counts no repair. A listing,
// a read or an apply that fails is logged, and the next pass, on the interval or the next give-up,
// reads again. cause names what started the pass.
func (w *workflowRuntime) reconcileIssues(ctx context.Context, cause string) {
	listing, cancel := context.WithTimeout(ctx, w.callBounds().attempt)
	issues, err := w.dispatch.ListIssues(listing, w.dispatchProject, nil)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("workflow: the issue reconcile could not read Dispatch's listing; its next pass reads it again", "cause", cause, "error", err)
		}
		return
	}
	records, err := w.issueRecords(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("workflow: the issue reconcile could not read the records; its next pass reads them again", "cause", cause, "error", err)
		}
		return
	}
	stale := map[string]dispatch.IssueSummary{}
	for _, summary := range issues {
		if recorded := records[summary.Key]; recorded != nil && issueStale(*recorded, summary) {
			stale[summary.Key] = summary
		}
	}
	if len(stale) == 0 {
		w.log.Debug("workflow: the issue reconcile found every record level with Dispatch's listing", "cause", cause, "listed", len(issues))
		return
	}
	keys := slices.Sorted(maps.Keys(stale))
	var watch listingWatch
	if _, _, err := w.applyListing(ctx, issues, func(records map[string]*record.Issue, summary dispatch.IssueSummary) bool {
		_, kept := stale[summary.Key]
		recorded := records[summary.Key]
		return kept && recorded != nil && issueStale(*recorded, summary)
	}, false, &watch); err != nil {
		if ctx.Err() == nil {
			w.log.Warn("workflow: the issue reconcile's apply did not commit; its next pass reads the listing again", "cause", cause, "issues", keys, "error", err)
		}
		return
	}
	for _, key := range keys {
		summary := stale[key]
		changed := issueChanges(watch.before[key], watch.after[key])
		if len(changed) == 0 {
			w.log.Info(issueLeftLine, "issue", key, "dispatch", summary.Status, "sequence", summary.LastSeq, "cause", cause)
			continue
		}
		for _, change := range changed {
			w.log.Warn(issueRepairedLine, "issue", key, "field", change.field, "recorded", change.before, "now", change.after,
				"dispatch", summary.Status, "sequence", summary.LastSeq, "cause", cause, "repairs_total", w.issueRepairs.Add(1))
		}
	}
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
