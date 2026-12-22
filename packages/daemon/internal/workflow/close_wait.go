package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// closeView is one reading of what a merged issue's close waits for: the facts the predicate
// judged (record.CloseFacts), its answer (record.CloseWaitOf), the newest read's answer where it
// decodes, the issue's tree as the reading found it, which the stored wait names the items
// beneath by, and the links of its set that hold the close (setHolds), which the architect is told
// of once (tellHolds).
type closeView struct {
	facts   record.CloseFacts
	wait    record.CloseWait
	answer  *record.CheckReadAnswer
	members []record.Issue
	holds   []heldLink
}

// closeWait is the one reader of the predicate's inputs: it reads each of them for issue in tx and
// judges them (record.CloseWaitOf), counting a read only after the issue's newest entry into
// verifying, which the stored wait keeps (record.StoredWait.Entered).
func (e *Engine) closeWait(ctx context.Context, tx pgx.Tx, issue record.Issue) (closeView, error) {
	stored, err := storedWaitOf(issue)
	if err != nil {
		return closeView{}, err
	}
	return e.closeWaitFrom(ctx, tx, issue, stored.Entered)
}

// closeWaitFrom is closeWait with entered as the issue's newest entry into verifying: the moment
// of a merge that enters it now, so a read from before the merge does not count. The caller's
// issue can hold a more recent merge than the stored row. The pull requests in the issue's
// set that remain open hold the close as they held the move into verifying.
func (e *Engine) closeWaitFrom(ctx context.Context, tx pgx.Tx, issue record.Issue, entered time.Time) (closeView, error) {
	members, err := e.treeMembers(ctx, tx, issue)
	if err != nil {
		return closeView{}, err
	}
	read, err := e.store.NewestCheckRead(ctx, tx, issue.Key)
	if err != nil {
		return closeView{}, err
	}
	checks, err := e.assessedChecksOf(ctx, tx, issue)
	if err != nil {
		return closeView{}, err
	}
	defects, err := e.store.OpenDefects(ctx, tx, issue.Key)
	if err != nil {
		return closeView{}, err
	}
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key)
	if err != nil {
		return closeView{}, err
	}
	held := make([]record.HeldPullRequest, len(holds))
	for at, hold := range holds {
		held[at] = hold.held()
	}
	facts := record.CloseFacts{
		Repo: issue.Repo, Merge: issue.Merge, Renames: e.cfg.RepositoryRenames,
		Entered: entered, Beneath: record.OpenBeneath(issue, members), PullRequests: held, Read: read,
		Generation: issue.Generation, Production: checks, ProductionOn: e.checkRole() != "",
		Defects: defects, OpenChange: record.OnNextChange(issue),
	}
	view := closeView{facts: facts, members: members, holds: holds}
	if facts.ProductionOn && issue.Merge.Merged() && !facts.OpenChange {
		merges, _, err := e.mergesOfRun(ctx, tx, issue, "the close's required production checks")
		if err != nil {
			return closeView{}, err
		}
		for _, pr := range merges {
			if pr.Number != issue.Merge.Number || !e.sameRepository(pr.Repo, issue.Merge.Repo) {
				view.facts.ProductionMerges = append(view.facts.ProductionMerges, e.mergeOf(issue, *pr))
			}
		}
	}
	if read != nil && read.Failure == "" && len(read.Answer) > 0 {
		var answer record.CheckReadAnswer
		if err := json.Unmarshal(read.Answer, &answer); err == nil {
			view.answer = &answer
			scoped, err := record.CloseCheckFacts(ctx, e.store, tx, issue, e.cfg.RepositoryRenames, answer.Results.Checks)
			if err != nil {
				return closeView{}, err
			}
			view.facts.Merges = scoped.Merges
			if slices.ContainsFunc(answer.Results.Checks, record.UnscopedBeforeMerge) {
				view.facts.EarlierTaskMerges, err = record.EarlierTaskMergesOfRun(ctx, e.store, tx, issue, e.cfg.RepositoryRenames)
				if err != nil {
					return closeView{}, err
				}
			}
			if view.facts.OpenChildren, err = e.openChildren(ctx, tx, answer.Children, members); err != nil {
				return closeView{}, err
			}
		}
	}
	view.wait = record.CloseWaitOf(view.facts)
	return view, nil
}

// openChildren is each child of the read's Dispatch issue that the children-first rule reads as
// open (record.ChildOpen) and that the issues beneath do not already count: a child the record
// holds in the workflow as a member of this tree is an issue beneath (record.OpenBeneath), whose
// own record judges it. A child that is a tree of its own is no member, so OpenBeneath never
// counts it, and it is kept here as ChildOpen answers, its record read from the store whatever
// tree holds it. So no close comes past such a child while its work has still to land; once it
// stands in verifying it holds the close no longer, since its checks are its own tree's (D10).
func (e *Engine) openChildren(ctx context.Context, tx pgx.Tx, children []dispatch.IssueChild, members []record.Issue) ([]string, error) {
	byKey := make(map[string]record.Issue, len(members))
	for _, member := range members {
		byKey[member.Key] = member
	}
	var open []string
	for _, child := range children {
		member, beneath := byKey[child.Key]
		recorded := &member
		if !beneath {
			read, err := e.store.Issue(ctx, tx, child.Key)
			if err != nil {
				return nil, err
			}
			recorded = read
		}
		if !record.ChildOpen(record.DispatchIssueRow{Key: child.Key, Status: child.Status}, recorded) {
			continue
		}
		if beneath && record.InWorkflow(member) {
			continue
		}
		open = append(open, child.Key)
	}
	slices.Sort(open)
	return open, nil
}

// storedWaitOf is the stored wait the issue's row holds (issues.close_wait), the zero wait where
// none was stored.
func storedWaitOf(issue record.Issue) (record.StoredWait, error) {
	var stored record.StoredWait
	if len(issue.CloseWait) == 0 {
		return stored, nil
	}
	if err := json.Unmarshal(issue.CloseWait, &stored); err != nil {
		return record.StoredWait{}, fmt.Errorf("read the stored wait of %s: %w", issue.Key, err)
	}
	return stored, nil
}

// putStoredWait sets the issue's stored wait to stored, as the row's JSON.
func putStoredWait(issue *record.Issue, stored record.StoredWait) error {
	encoded, err := json.Marshal(stored)
	if err != nil {
		return fmt.Errorf("store the wait of %s: %w", issue.Key, err)
	}
	issue.CloseWait = encoded
	return nil
}

// waitOf is the stored wait of view: each item the close waits for, with since when it stands.
// An item that stood in old in the same state keeps its since. The terms only a read gives (its
// checks, open children, unapproved set and Unread) stand whole through the one failed read after
// a counted read (failedRead), and take their since from those kept terms after failed reads. The
// second failed read in a row shows its own Unread. A recovered wait is built from view like any
// other, each of those terms with its since from the kept terms (readTermsOf). Every other item is
// built from view and stands from now unless old held it in the same state. Entered is old's: only
// an entry into verifying sets it (verifyingEntered, endChange). VerificationArtifactID is old's
// while the newest read has no answer: only a failed read sets it (keepVerification), and a read
// that answers names the document itself, so a recovered wait is the one before the failures.
// Closed is set by the close alone, so it is said in one version.
//
// Withdrawn is old's, whole: a withdrawal stays in the wait until a version of close-wait.md
// holding it is uploaded, which is what says it once (daemon's closeWaitPublish clears exactly
// what its version showed). Every writer of the wait goes through this, the entry into verifying
// and a lingering tree's merge among them, so a withdrawal made before a merge reaches the first
// version written after it. A caller with one to add appends it to this. Ended is old's on the
// same rule: the change's end sets it, and it stays until an uploaded version has said it
// (record.Store.ClearWaitShown), so a write of the wait between the end and that upload loses no
// end of a change from the document.
func (e *Engine) waitOf(issue record.Issue, view closeView, old record.StoredWait, now time.Time) record.StoredWait {
	wait := view.wait
	stored := record.StoredWait{Entered: old.Entered, Ended: old.Ended, Withdrawn: slices.Clone(old.Withdrawn)}
	if view.answer == nil {
		stored.VerificationArtifactID = old.VerificationArtifactID
	}
	var keeps bool
	stored.Failed, keeps = failedRead(view, old)
	prior := readTermsOf(old)
	blocks := map[string]dispatch.CheckBlock{}
	if view.answer != nil {
		for _, block := range view.answer.Results.Checks {
			blocks[block.BlockID] = block
		}
	}
	for _, check := range wait.Checks {
		item := record.WaitCheck{ID: check.Check, When: blocks[check.Check].When, Answer: check.Answer, Reason: check.Reason, Since: now}
		for _, was := range prior.Checks {
			if was.ID == item.ID && was.Answer == item.Answer && was.Reason == item.Reason {
				item.Since = was.Since
			}
		}
		stored.Checks = append(stored.Checks, item)
	}
	// The singular term carries an opening exactly when it copies a real blocker from the list.
	// Opening and awaiting_change name a check that does not exist yet, so they carry no opening.
	if wait.Production != "" {
		oldHolds := old.ProductionHolds()
		for _, check := range view.facts.Production {
			state := record.ProductionCheckState(check)
			if state == "" || check.Generation == 0 {
				continue
			}
			item := record.WaitProduction{State: state, Generation: check.Generation, MergeSHA: check.MergeSHA, OpenedAt: &check.OpenedAt, Since: now}
			if check.Open() {
				item.NextLookAt = check.WakeAt
			} else {
				item.Outcome = check.Outcome
			}
			for _, was := range oldHolds {
				if sameProductionHold(was, item) {
					item.Since = was.Since
					break
				}
			}
			stored.ProductionChecks = append(stored.ProductionChecks, item)
		}
		if wait.Production == record.ProductionOpening || wait.Production == record.ProductionAwaitingChange {
			missing := wait.ProductionMissing
			if len(missing) == 0 {
				missing = []record.Merge{issue.Merge}
			}
			for _, merge := range missing {
				item := record.WaitProduction{State: wait.Production, Generation: issue.Generation, MergeSHA: merge.SHA, Since: now}
				for _, was := range oldHolds {
					if sameProductionHold(was, item) {
						item.Since = was.Since
						break
					}
				}
				if stored.Production == nil {
					stored.Production = &item
				} else {
					stored.ProductionChecks = append(stored.ProductionChecks, item)
				}
			}
		} else {
			stored.Production = &stored.ProductionChecks[0]
		}
	}
	statuses := map[string]string{}
	for _, member := range view.members {
		statuses[member.Key] = member.Status
	}
	stored.Beneath = waitIssues(wait.Beneath, statuses, old.Beneath, now)
	children := map[string]string{}
	if view.answer != nil {
		for _, child := range view.answer.Children {
			children[child.Key] = child.Status
		}
	}
	stored.OpenChildren = waitIssues(wait.OpenChildren, children, prior.OpenChildren, now)
	for _, held := range wait.PullRequests {
		item := record.WaitPullRequest{Repo: held.Repo, Number: held.Number, Hold: held.Hold, Since: now}
		for _, was := range old.PullRequests {
			if was.Number == item.Number && strings.EqualFold(was.Repo, item.Repo) && was.Hold == item.Hold {
				item.Since = was.Since
			}
		}
		stored.PullRequests = append(stored.PullRequests, item)
	}
	for _, id := range wait.Defects {
		for _, defect := range view.facts.Defects {
			if strconv.FormatInt(defect.ID, 10) == id {
				stored.Defects = append(stored.Defects, waitReason(defect))
			}
		}
	}
	if wait.OpenChange {
		change := record.WaitChange{Generation: issue.NextChange, Reasons: []record.WaitReason{}, Since: now}
		for _, defect := range view.facts.Defects {
			if defect.CarriedBy == issue.NextChange {
				change.Reasons = append(change.Reasons, waitReason(defect))
			}
		}
		if was := old.NextChange; was != nil && was.Generation == change.Generation {
			change.Since = was.Since
		}
		stored.NextChange = &change
	}
	if wait.Unread && !keeps {
		// A counted read's Unread takes its since from the kept terms (prior), a failed read's from
		// the Unread old shows.
		cause := unreadCause(issue, view)
		item := record.WaitUnread{Cause: cause, Since: now}
		if was := prior.Unread; was != nil && was.Cause == cause {
			item.Since = was.Since
		} else if was := old.Unread; was != nil && was.Cause == cause {
			item.Since = was.Since
		}
		stored.Unread = &item
	}
	if wait.Unapproved && view.answer != nil {
		item := record.WaitUnapproved{Checks: record.UnapprovedChecks(view.answer.Approval), Since: now}
		if was := prior.Unapproved; was != nil && slices.Equal(was.Checks, item.Checks) {
			item.Since = was.Since
		}
		stored.Unapproved = &item
	}
	if keeps {
		stored.Checks = slices.Clone(stored.Failed.Checks)
		stored.OpenChildren = slices.Clone(stored.Failed.OpenChildren)
		stored.Unapproved = stored.Failed.Unapproved
		stored.Unread = stored.Failed.Unread
	}
	return stored
}

// failedRead is the terms only a read gives that old keeps across failed reads of this entry
// (StoredWait.Failed), and whether they stand in place of the newest read's Unread. The first
// failed read in a row keeps them as the wait showed them (keepFailedRead), and they stand in
// place of that one read's Unread where the read it replaced counted (WaitFailed.Counted), so that
// failed read changes no term close-wait.md renders. Judging the same failed read again keeps that
// answer; a later failed read shows Unread and keeps the terms only for their since. No read, a
// read that answered or began before the entry, a wait of another entry, and a wait that kept
// nothing keep no terms.
func failedRead(view closeView, old record.StoredWait) (*record.WaitFailed, bool) {
	read := view.facts.Read
	if read == nil || read.Failure == "" || !read.ReadAt.After(view.facts.Entered) || !old.Entered.Equal(view.facts.Entered) || old.Failed == nil {
		return nil, false
	}
	return old.Failed, old.Failed.Counted && old.Failed.ReadAt.Equal(read.ReadAt)
}

// readTermsOf is the terms only a read gives in old: the kept terms across failed reads when
// present (StoredWait.Failed), otherwise old's own checks, open children, unapproved set and
// Unread.
func readTermsOf(old record.StoredWait) record.WaitFailed {
	if old.Failed != nil {
		return *old.Failed
	}
	return record.WaitFailed{Checks: old.Checks, OpenChildren: old.OpenChildren, Unapproved: old.Unapproved, Unread: old.Unread}
}

// waitIssues is the issues keys name, each with its status in statuses and since when it stands:
// since its entry in old where it stood there in the same status, now otherwise.
func waitIssues(keys []string, statuses map[string]string, old []record.WaitIssue, now time.Time) []record.WaitIssue {
	var issues []record.WaitIssue
	for _, key := range keys {
		item := record.WaitIssue{Key: key, Status: statuses[key], Since: now}
		for _, was := range old {
			if was.Key == key && was.Status == item.Status {
				item.Since = was.Since
			}
		}
		issues = append(issues, item)
	}
	return issues
}

// waitReason is a reason of a next change, or a reported defect, as the stored wait names it: a
// reported defect with the role that reported it and the head it saw it at.
func waitReason(defect record.Defect) record.WaitReason {
	return record.WaitReason{ID: defect.ID, Kind: defect.Kind, Text: defect.Text, Check: defect.Check, Role: defect.Role, Head: defect.Head,
		Since: defect.ReportedAt}
}

// The causes of a newest read of an issue's checks that holds no answer to read, as a look's task
// (lookChecksOf) and the close's wait (unreadCause) both give them: no read stored, a read that
// failed (readFailedCause, with why), and an answer that does not decode. The close's wait
// appends " since the merge" to noReadCause.
const (
	noReadCause        = "no read of the checks"
	undecodedReadCause = "the read's answer does not decode"
)

// readFailedCause is the cause of a stored read that failed, with what the read said of why.
func readFailedCause(failure string) string { return "the read failed: " + failure }

// unreadCause is why the newest read does not count: none since the entry, a failed one,
// one in flight across the entry, an undecodable answer, or a check without a basis that
// counts for the recorded merge. It includes Dispatch's diagnostics where available.
func unreadCause(issue record.Issue, view closeView) string {
	read := view.facts.Read
	switch {
	case read == nil:
		return noReadCause + " since the merge"
	case read.Failure != "":
		return readFailedCause(read.Failure)
	case !read.ReadAt.After(view.facts.Entered):
		return "the read began before the entry into verifying"
	case view.answer == nil:
		return undecodedReadCause
	}
	var said []string
	for _, check := range view.answer.Results.Checks {
		if check.ComparedNothing != "" {
			said = append(said, fmt.Sprintf("%s: %s", check.BlockID, check.ComparedNothing))
		}
	}
	cause := fmt.Sprintf("the read has a check whose basis does not count for recorded merge commit %s", issue.Merge.SHA)
	if len(said) > 0 {
		cause += ". Dispatch said:" + bulleted(said)
	}
	return cause
}

// worksOpenChange says whether issue works its open next change (record.OnNextChange). An issue
// at done works no change (StartRequestedChange): a person's park during the change leaves it
// there, the change still named open, and nothing asks for a read of its checks or judges that
// change until a request starts the next one (R1). A read queued before the park still lands and
// judges nothing (judgeOpenChange), so the park stands as the person left it (R2). Unlike
// runsNextChange, a held issue still works its change: only done stops its judge.
func worksOpenChange(issue record.Issue) bool {
	return record.OnNextChange(issue) && issue.Phase != phase.Done
}

// checksJudged says whether a read of issue's checks lands on a judge: the close of an issue in
// verifying (judgeClose), or the next change it works (worksOpenChange, judgeOpenChange). The
// events that only a fresh read lets a judge decide on, a withdrawal and a new version or approval
// of the Verification document, ask for that read where this holds, and a parked change asks for
// none.
func checksJudged(issue record.Issue) bool {
	return issue.Phase == phase.Verifying || worksOpenChange(issue)
}

// ChecksReadUsed says whether anything will read issue's next read of its checks: a judge of its
// close or of the next change it works (checksJudged), or the next look of an open production
// check of the issue, which reads the newest stored read and asks for a fresh one where that read
// is unusable (lookChecks), whether or not the issue is still in the workflow. Where it answers
// false, a read of the checks would cost Dispatch its calls for nothing: the leave drops such a
// read that waits to run (dropUnreadRows), and the outbox finishes one it runs without reading.
func ChecksReadUsed(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue) (bool, error) {
	if checksJudged(issue) {
		return true, nil
	}
	checks, err := store.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return false, err
	}
	return len(checks) > 0, nil
}

// askCloseRead queues the read of issue's checks (record.CloseRead) where none waits to run: one
// row waits for an issue at a time, and the read it makes when it runs answers every event before
// it. A row that runs already may have read Dispatch before this event, and the read it carries
// back is applied while its row is claimed, so only a row no runner has claimed counts, and that
// row is held until tx ends, so no runner claims it before this event commits
// (record.Store.OutboxWaiting).
func (e *Engine) askCloseRead(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	return e.askCloseReadAt(ctx, tx, issue, e.now())
}

// askCloseReadAt is askCloseRead due at at: now for an event that asks for a read, later for the
// backoff of a read that did not count. A row of the issue that waits is made due at the earlier
// of its own time and at (record.Store.ExpediteOutbox) rather than left where it stands, since a
// backoff can have left it an hour out and an event's read would wait that hour for it. So a
// later ask moves no nearer row out, and no ask queues a second row: the issue keeps one read.
// Once tx commits, one line says what the ask did, by its outcome: a row enqueued due at at, the
// waiting row expedited to at, or the waiting row kept where it stands because ExpediteOutbox moved
// nothing, its own next_at being no later than at.
func (e *Engine) askCloseReadAt(ctx context.Context, tx pgx.Tx, issue record.Issue, at time.Time) error {
	const asked = "workflow: a read of an issue's checks is asked for"
	waiting, found, err := e.store.OutboxWaiting(ctx, tx, issue.Key, record.OutboxKindCloseRead)
	if err != nil {
		return err
	}
	if found {
		moved, err := e.store.ExpediteOutbox(ctx, tx, waiting, at)
		if err != nil {
			return err
		}
		outcome := "kept"
		if moved {
			outcome = "expedited"
		}
		e.logOnCommit(ctx, asked, "issue", issue.Key, "outcome", outcome, "row", waiting.ID, "row_due", waiting.NextAt,
			"attempts", waiting.Attempts, "due", at, "phase", issue.Phase, "generation", issue.Generation, "change", issue.NextChange)
		return nil
	}
	if err := e.enqueueAt(ctx, tx, issue.Key, record.CloseRead{Generation: issue.Generation}, at); err != nil {
		return err
	}
	e.logOnCommit(ctx, asked, "issue", issue.Key, "outcome", "enqueued", "due", at, "phase", issue.Phase,
		"generation", issue.Generation, "change", issue.NextChange)
	return nil
}

// publishWait makes the row that writes issue's stored wait onto close-wait.md due now: the row of
// the issue that waits to run is made due now where it was due later (record.Store.ExpediteOutbox),
// and one is queued where none waits, so the issue keeps one row. The row renders the wait the
// record holds when it runs, so one waiting row stands for every change before it runs, once it is
// due: a row on the backoff of a failed attempt would carry this change to Dispatch only when the
// backoff ran out (D11). A row that runs already may have rendered the wait before this change, so
// it does not count, and the waiting row is held until tx ends, so no lane claims it before this
// change commits (record.Store.OutboxWaiting).
func (e *Engine) publishWait(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	waiting, found, err := e.store.OutboxWaiting(ctx, tx, issue.Key, record.OutboxKindCloseWaitPublish)
	if err != nil {
		return err
	}
	if found {
		_, err := e.store.ExpediteOutbox(ctx, tx, waiting, e.now())
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, record.CloseWaitPublish{Generation: issue.Generation})
}

// ReadAgainMost is the longest wait before a read that failed or did not decide is made again: the
// cap of closeReadAgain's wait, and of the outbox's backoff of a failed read of an issue's checks
// or of a linked pull request. An event that changes what the read waits for makes it at once.
const ReadAgainMost = time.Hour

// closeReadAgain is when a read that did not decide is made again (readAgainSince): one with a
// check whose basis does not count for the recorded merge (record.CloseWait.Unread), or one with a
// check Dispatch could not place or read. It is as long after now as the wait has stood so, between
// a minute and ReadAgainMost, so a merge Dispatch orders soon is read soon and one it never orders
// costs a read an hour.
func closeReadAgain(now time.Time, unreadSince time.Time) time.Time {
	wait := min(max(now.Sub(unreadSince), time.Minute), ReadAgainMost)
	return now.Add(wait)
}

// writeTake writes the workflow core's take of pr, the merge of s's task, the task that merges, as
// the core's final chose it (takeCarried), by one path in a tree that runs and in a lingering tree
// (lingers), where no transition runs. The move out of merging ends the slot binding of the approval
// (endSlotBinding): verifying holds no slot (record.MainRule), and a binding left live there would
// mark a start in retro, an implementer's phase while the issue waits, for a slot no pass gives.
// The issue-final take (final) then ends the change it merged (changeMerged), whose reasons it marks
// merged. Every take records the merger's completion that merge owes, on its task
// (mergedEntry: record.PlanTask.MergerOwedEntry, and the issue's mark of any such debt,
// Issue.MergerCompletionOwed, which a next change waits for, changeDue, and which lets the merger
// report a defect in verifying until it lands, mayReportDefect). The issue-final take then stands the
// issue's own state verifying over its task (standVerifyingOver), the core's choice, read from no
// plan. The move itself follows (arriveKeeping, on the merge, the task done at its merge,
// record.PlaceMerge, named as the move into verifying at the merge): it keeps the issue's own state
// as it stands, so it writes the issue where its tasks and that state put it, with that phase's
// status, and marks its movement.
//
// An early take (final false) is one of several merges and not the issue's last (D2): the issue
// goes on where its other tasks put it, with their status, and its close is not read. In a tree that
// runs each task whose needs that merge made done starts (startReady), as at a task's last step; in
// a lingering tree no task starts. The issue-final take stands the issue in verifying (D1) over this
// task with the status testing, and only then is its close read (verifyingEntered, the tail the
// issue-final move with no take writes too): its stored wait, entered at the moment of the take,
// since when the issue waits (GitHub's merged_at of the merge), its merge forward cleared, the row
// that writes close-wait.md, the first read of the checks, and one close-waits notice to the owning
// architect. A lingering tree's member tells nobody child-closed, since it has not closed. It starts
// nobody and suspends nothing: no role works the wait, the claims and the pod stand, and the idle
// release frees the pod. The judge of the close (judgeClose) follows it, in takeCarried.
func (e *Engine) writeTake(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, lingers, final bool) error {
	if err := e.endSlotBinding(ctx, tx, &s.issue); err != nil {
		return err
	}
	now := e.now()
	var ended *record.WaitChangeEnd
	if final {
		var err error
		if s.issue, ended, err = e.changeMerged(ctx, tx, s.issue, pr, mergedAtOr(s.issue, now)); err != nil {
			return err
		}
	}
	if err := e.mergedEntry(ctx, tx, &s); err != nil {
		return err
	}
	if final {
		if err := e.standVerifyingOver(ctx, tx, &s, s.walk.Task); err != nil {
			return err
		}
	}
	_, written, err := e.arriveKeeping(ctx, tx, &s, TriggerPullRequestMerged, phase.Verifying, record.TaskPlace{Kind: record.PlaceMerge}, nil, record.PhaseRow{}, pr, "", true)
	if err != nil {
		return err
	}
	if final {
		return e.verifyingEntered(ctx, tx, &s, ended, now, pr, func(issue record.Issue) error {
			if lingers {
				e.logOnCommit(ctx, "workflow: a lingering tree's member waits in verifying at its merge", "issue", issue.Key, "tree", issue.Tree,
					"pullRequest", pr.Number, "status", issue.Status)
			}
			return nil
		})
	}
	if lingers {
		e.logOnCommit(ctx, "workflow: a lingering tree's member took a merge before its last; the member goes on with its other tasks", "issue", written.Key,
			"tree", written.Tree, "task", s.walk.Task, "pullRequest", pr.Number)
		return nil
	}
	stored, err := e.store.Plan(ctx, tx, written.Key, written.Generation)
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a task merged before the issue's last merge; the issue goes on with its other tasks", "issue", written.Key,
		"tree", written.Tree, "task", s.walk.Task, "stands", written.Phase)
	return e.startReady(ctx, tx, written, stored, TriggerPullRequestMerged, fmt.Sprintf("task %s merged", s.walk.Task))
}

// mergedAtOr is the moment issue's merge snapshot names (GitHub's merged_at), and now where it names
// none: the moment the issue-final move ends the change at (changeMerged).
func mergedAtOr(issue record.Issue, now time.Time) time.Time {
	if issue.Merge.MergedAt.IsZero() {
		return now
	}
	return issue.Merge.MergedAt
}

// standVerifyingOver stands s's issue's own state verifying over task, the explicit owner state of
// the issue-final move, with a take (writeTake) or with none (EnterVerifyingAtNoTake), chosen by the
// workflow core and read from no plan: the record names task as the one the verifying stands over
// (record.Store.MarkVerifyingOver), which the core reads as verifying while the issue's close waits,
// and s's issue is set verifying for the write of the issue that follows. A run with no plan rows has
// no task row to name.
func (e *Engine) standVerifyingOver(ctx context.Context, tx pgx.Tx, s *TaskScope, task string) error {
	if s.walk.Stored {
		if err := e.store.MarkVerifyingOver(ctx, tx, s.issue.Key, s.issue.Generation, task); err != nil {
			return err
		}
		s.walk.VerifyingOver = s.walk.Task == task
	}
	s.issue.OwnState = record.IssueVerifying
	return nil
}

// verifyingEntered is the one tail of the issue-final move, written once the issue stands in
// verifying (standVerifyingOver, then the write of the issue): the core's final take in either tree
// (writeTake) and its issue-final move with no take (EnterVerifyingAtNoTake). A write that left the
// issue anywhere but verifying fails the fact rather than writing an outcome the core did not choose.
// Then the issue's stored wait (storeEnteredWait, ended as the move ended its change), its merge
// forward cleared (clearMergeForward), what the caller writes then (then: its journal, and the mark
// of its movement where no move marked it), and the row that writes close-wait.md, the first read of
// the checks and one close-waits notice (waitEntered, on pr, the merge the entry happens at, nil for
// none).
func (e *Engine) verifyingEntered(ctx context.Context, tx pgx.Tx, s *TaskScope, ended *record.WaitChangeEnd, now time.Time, pr *record.PullRequest,
	then func(record.Issue) error) error {
	if s.issue.Phase != phase.Verifying {
		return fmt.Errorf("enter %s into verifying over task %s: its tasks put it at %s", s.issue.Key, s.walk.Task, s.issue.Phase)
	}
	issue, view, err := e.storeEnteredWait(ctx, tx, s, ended, now)
	if err != nil {
		return err
	}
	if _, err := e.clearMergeForward(ctx, tx, issue.Key); err != nil {
		return err
	}
	if err := then(issue); err != nil {
		return err
	}
	return e.waitEntered(ctx, tx, issue, view, pr)
}

// storeEnteredWait reads the close's wait of s's issue as a merge's move into verifying wrote it
// (closeWaitFrom over s's issue, the issue as written, entered at now: the issues beneath it are
// read with the issue already standing in verifying, so one held at admitted under it while it
// stood accepted in merging counts), stores that wait on the issue (enterWait, ended as the merge
// ended its change) and writes the issue with it (putScope), answering the issue as written and
// the wait read. The issue-final move stores it so, after its write of the issue, through its one
// tail (verifyingEntered): the core's final take, in either tree, and its move with no take.
func (e *Engine) storeEnteredWait(ctx context.Context, tx pgx.Tx, s *TaskScope, ended *record.WaitChangeEnd, now time.Time) (record.Issue, closeView, error) {
	view, err := e.closeWaitFrom(ctx, tx, s.issue, now)
	if err != nil {
		return record.Issue{}, closeView{}, err
	}
	if err := e.enterWait(&s.issue, view, ended, now); err != nil {
		return record.Issue{}, closeView{}, err
	}
	issue, err := e.putScope(ctx, tx, s)
	return issue, view, err
}

// enterWait writes issue's stored wait as a merge's entry into verifying leaves it: the wait of
// view (waitOf, over the wait the issue stored), entered at now and ended as the merge ended its
// change (ended, changeMerged), and, where the issue names no time since which its close waits, the
// time of its merge snapshot (GitHub's merged_at). The issue-final move writes it, through
// storeEnteredWait.
func (e *Engine) enterWait(issue *record.Issue, view closeView, ended *record.WaitChangeEnd, now time.Time) error {
	old, err := storedWaitOf(*issue)
	if err != nil {
		return err
	}
	stored := e.waitOf(*issue, view, old, now)
	stored.Entered, stored.Ended = now, ended
	if err := putStoredWait(issue, stored); err != nil {
		return err
	}
	if issue.CloseWaitSince == nil && !issue.Merge.MergedAt.IsZero() {
		since := issue.Merge.MergedAt.UTC()
		issue.CloseWaitSince = &since
	}
	return nil
}

// waitEntered is what every entry into verifying queues after its write: the row that writes
// close-wait.md, the first read of the checks, and the close-waits notice. pr is the merge the
// entry happens at, nil for an entry at no merge of its own (the end of a next change, an entry
// again at a later merge of the set): where it is another pull request than the one the issue's
// merge snapshot names, the merge whose checks the close reads (keepMergeOfRun), the notice names
// both.
func (e *Engine) waitEntered(ctx context.Context, tx pgx.Tx, issue record.Issue, view closeView, pr *record.PullRequest) error {
	if err := e.publishWait(ctx, tx, issue); err != nil {
		return err
	}
	if err := e.askCloseRead(ctx, tx, issue); err != nil {
		return err
	}
	applied := ""
	if pr != nil && (pr.Number != issue.Merge.Number || !e.sameRepository(pr.Repo, issue.Merge.Repo)) {
		applied = prName(pr.Repo, pr.Number)
	}
	e.logOnCommit(ctx, "workflow: a merged issue waits in verifying for the checks of its goal", "issue", issue.Key, "tree", issue.Tree,
		"pullRequest", prName(issue.Merge.Repo, issue.Merge.Number), "applied", applied, "beneath", view.wait.Beneath)
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "close-waits", Role: claim.RoleArchitect, Reason: closeWaitsReason(issue, applied, view.wait)})
}

// closeWaitsReason is the close-waits notice of an entry into verifying: the merge, as
// owner/name#number, that the issue waits there with the status testing, each issue beneath it the
// close waits for, and where the wait is read. The merge is the one the issue's merge snapshot
// names, whose checks the close reads; applied, where not empty, is the pull request whose merge
// made the move, another one, and the notice names it as the merge and the snapshot's as the merge
// the checks are read at.
func closeWaitsReason(issue record.Issue, applied string, wait record.CloseWait) string {
	merge := prName(issue.Merge.Repo, issue.Merge.Number)
	reason := fmt.Sprintf("Pull request %s of %s merged. %s now waits in verifying for the checks of its goal, with the status testing.", merge, issue.Key, issue.Key)
	if applied != "" {
		reason = fmt.Sprintf("Pull request %s of %s merged. %s now waits in verifying for the checks of its goal at the merge of %s, the newest merge of its pull requests by GitHub's merge time, with the status testing.",
			applied, issue.Key, issue.Key, merge)
	}
	if len(wait.Beneath) > 0 {
		reason += " Its close also waits for these issues beneath it:" + bulleted(wait.Beneath) + "\n"
	} else {
		reason += " "
	}
	return reason + "Read what the close waits for in close-wait.md and in legion state."
}

// bulleted is items one to a line, each after a dash, so a notice that names many items keeps each
// sentence short: the sentence before it ends in a colon.
func bulleted(items []string) string {
	var text strings.Builder
	for _, item := range items {
		text.WriteString("\n- " + item)
	}
	return text.String()
}

// closeChecksRead applies the read of an issue's checks (intake.CloseChecksRead): it stores the
// read as the issue's newest (record.Store.PutCheckRead), which keeps a read only where no later
// one stands, and judges the close of an issue in verifying on it, with the close-wait-no-result
// judgement each close of a production check still owes (closeNoResultAtRead), which it hands the
// read's answer where the read is usable, with an answer and no failure, and nil otherwise. That
// judgement reads the facts each close kept, not the check as it stands, so the further look this
// read may open (lookAfterNotRunRead) changes nothing it judges. Where the store keeps a failed
// read of an issue it judges (checksJudged), it first keeps in the stored wait the terms only a
// read gives as the wait shows them, and whether the read the failure replaced counted
// (keepFailedRead), and the issue's Verification document (keepVerification). That read is read
// before the put, since the store holds it no more once the failed read replaces it; a failed read
// the store refuses keeps nothing.
func (e *Engine) closeChecksRead(ctx context.Context, tx pgx.Tx, fact intake.CloseChecksRead) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	early := false
	if issue.Phase != phase.Verifying && fact.Generation == issue.Generation {
		if early, err = e.hasEarlyMerge(ctx, tx, *issue, ""); err != nil {
			return intake.Result{}, err
		}
	}
	// The read's moment is kept at the precision close_reads keeps (timestamptz, to the
	// microsecond), so it equals the stored read's when the judge reads that back.
	read := record.CheckRead{Issue: fact.Issue, Generation: fact.Generation, ReadAt: fact.ReadAt.UTC().Truncate(time.Microsecond),
		Failure: fact.Failure, RecordedAt: e.now()}
	var answer *record.CheckReadAnswer
	if fact.Answer != nil && fact.Failure == "" {
		encoded, err := json.Marshal(fact.Answer)
		if err != nil {
			return intake.Result{}, fmt.Errorf("store the read of %s's checks: %w", fact.Issue, err)
		}
		read.Answer = encoded
		answer = fact.Answer
	} else if read.Failure == "" {
		read.Failure = "the read carried no answer"
	}
	keepsFailure := read.Failure != "" && (early || checksJudged(*issue))
	var replaced *record.CheckRead
	if keepsFailure {
		if replaced, err = e.store.NewestCheckRead(ctx, tx, issue.Key); err != nil {
			return intake.Result{}, err
		}
	}
	kept, err := e.store.PutCheckRead(ctx, tx, read)
	if err != nil || !kept {
		return intake.Result{}, err
	}
	if keepsFailure {
		if err := e.keepFailedRead(ctx, tx, issue, replaced, read.ReadAt); err != nil {
			return intake.Result{}, err
		}
		if err := e.keepVerification(ctx, tx, issue, fact.VerificationArtifactID, replaced); err != nil {
			return intake.Result{}, err
		}
	}
	if early {
		return intake.Result{}, e.rememberEarlyCheckWait(ctx, tx, *issue, nil)
	}
	if issue.Phase != phase.Verifying {
		if record.OnNextChange(*issue) {
			return intake.Result{}, e.judgeOpenChange(ctx, tx, *issue, nil)
		}
		return intake.Result{}, nil
	}
	if err := e.closeNoResultAtRead(ctx, tx, *issue, read.ReadAt, answer); err != nil {
		return intake.Result{}, err
	}
	if err := e.openCheckAtRead(ctx, tx, *issue); err != nil {
		return intake.Result{}, err
	}
	if err := e.lookAfterNotRunRead(ctx, tx, *issue, read); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.judgeClose(ctx, tx, *issue)
}

// keepFailedRead keeps in issue's stored wait (StoredWait.Failed), at the first failed read in a
// row, the moment readAt that read began, the terms only a read gives as the wait shows them (its
// checks, open children, unapproved set and Unread), each with its since, and whether replaced,
// the stored read the failure replaced, counted after the wait's entry (readCounted). The judge
// that follows reads them (failedRead): where replaced counted, that one failed read shows them
// whole in place of its Unread, and each later read takes each term's since from them. A wait
// that holds Failed already keeps the first failure's capture, and a wait never stored or a read
// that began no later than the entry keeps nothing. A wait no counted read gave keeps its terms,
// for their since, only where it shows a check, an open child or an unapproved set.
// putStoredWait updates issue's copy, and waitOf carries Failed unchanged, so writeWait compares
// against that updated copy and sees no capture-only difference. The explicit e.WriteIssue here
// persists the capture the judge would not write. No document publish is queued because the
// rendered terms are unchanged.
func (e *Engine) keepFailedRead(ctx context.Context, tx pgx.Tx, issue *record.Issue, replaced *record.CheckRead, readAt time.Time) error {
	if len(issue.CloseWait) == 0 {
		return nil
	}
	stored, err := storedWaitOf(*issue)
	if err != nil || stored.Failed != nil || !readAt.After(stored.Entered) {
		return err
	}
	failed := readTermsOf(stored)
	failed.ReadAt = readAt
	failed.Counted = readCounted(replaced, stored.Entered)
	if !failed.Counted && len(failed.Checks) == 0 && len(failed.OpenChildren) == 0 && failed.Unapproved == nil {
		return nil
	}
	stored.Failed = &failed
	if err := putStoredWait(issue, stored); err != nil {
		return err
	}
	return e.WriteIssue(ctx, tx, *issue)
}

// readCounted says whether read counts for a wait entered at entered, as record.CloseWaitOf counts
// it: it answered, it began after the entry, and its answer decodes.
func readCounted(read *record.CheckRead, entered time.Time) bool {
	if read == nil || read.Failure != "" || len(read.Answer) == 0 || !read.ReadAt.After(entered) {
		return false
	}
	var answer record.CheckReadAnswer
	return json.Unmarshal(read.Answer, &answer) == nil
}

// keepVerification keeps in issue's stored wait the Verification document a failed read leaves
// its reads naming (StoredWait.VerificationArtifactID): learned, the one the failed read learned
// from Dispatch's results, else the one replaced, the stored read the failure replaced, named where
// it answered, else the one the wait keeps. A failed read stores no answer, and while the reads
// fail a version or an approval of that document asks a read by it (verificationChanged): the first
// version of a document whose lack failed each read, or an approval after an outage, would wait out
// the failed read's backoff of up to an hour. A wait never stored keeps nothing, and no document
// publish is queued, since close-wait.md does not render it.
func (e *Engine) keepVerification(ctx context.Context, tx pgx.Tx, issue *record.Issue, learned string, replaced *record.CheckRead) error {
	if len(issue.CloseWait) == 0 {
		return nil
	}
	stored, err := storedWaitOf(*issue)
	if err != nil {
		return err
	}
	known := learned
	if known == "" {
		known = answeredVerification(replaced)
	}
	if known == "" || known == stored.VerificationArtifactID {
		return nil
	}
	stored.VerificationArtifactID = known
	if err := putStoredWait(issue, stored); err != nil {
		return err
	}
	return e.WriteIssue(ctx, tx, *issue)
}

// answeredVerification is the Verification document read's answer names, "" for no read, a failed
// one or an answer that does not decode.
func answeredVerification(read *record.CheckRead) string {
	if read == nil || len(read.Answer) == 0 {
		return ""
	}
	var answer record.CheckReadAnswer
	if err := json.Unmarshal(read.Answer, &answer); err != nil {
		return ""
	}
	return answer.Results.VerificationArtifactID
}

// openCheckAtRead opens the production checks of issue, which waits in verifying, at a fresh read
// (D6): a read that counts, made after the issue's newest entry into verifying with each check's
// basis counting for the recorded merge (record.CloseWait.Unread), an after_merge check's by
// record.CloseFacts.AfterMergeBasis. Nothing beneath it may remain in the workflow, no pull request
// of its set may hold its close (checkHeldBack), no reason of a next change may wait, no check may
// compute as failed, and no change may remain open. It opens the check of each merge of the run
// that no check stands for (openChecksInVerifying). So the bound never counts from a read whose
// basis does not count for the recorded merge, and a fail's next change opens the check of its own
// merge. A read that counts at a later merge opens the checks of the recorded merges all the same.
// A merged root whose children still run opens its checks at the read its last child's leave
// queues, so their bound counts from that open. An issue whose set held its close opens its checks
// at the read the end of that hold queues (judgeVerifyingSet). A project that runs no production
// check opens nothing.
func (e *Engine) openCheckAtRead(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if e.checkRole() == "" {
		return nil
	}
	view, err := e.closeWait(ctx, tx, issue)
	if err != nil {
		return err
	}
	if view.wait.Unread {
		return nil
	}
	failed := slices.ContainsFunc(view.wait.Checks, func(check record.CheckWait) bool { return check.State == record.CheckStateFail })
	if checkHeldBack(view.wait) || len(changeReasons(issue, view)) > 0 || failed || view.facts.OpenChange {
		return nil
	}
	return e.openChecksInVerifying(ctx, tx, issue, view.facts.Production)
}

// openChecksInVerifying opens, for issue, which waits in verifying, the production check of each
// merge of its run that no check of checks, its generation's, stands for (checkStands, openCheck):
// in verifying, only a check the close's production term counts, of the issue's generation and
// merge (record.ProductionCheck.CountsFor), since the opening and the term read one rule, or the
// close would wait for an opening that nothing makes. The merges are its merge snapshot
// (Issue.Merge), whose check the term waits for, and each other merge its record admits as its
// run's (mergesOfRun), with its own merge (mergeOf), so each merge of the set, a linked one
// included, has a check of its own and none replaces another. A merge
// into another issue's branch (record.PullRequest.MergedIntoIssueBase) opens none here: its change
// reaches the default branch only through a later merge, which the leave follows
// (checkPathsAtClose). The read in verifying (openCheckAtRead) and the end of a next change with no
// pull request (endChange) open the checks of an issue in verifying here. No check opens here while
// this process's boot has still to take the links of the running issues (awaitsBoot): until then
// the store lacks each link Dispatch gained while no daemon of this release ran, so the hold of the
// set (checkHeldBack) cannot name an open pull request of such a link, and a check opened then
// would open while that pull request holds the close. The boot's sweep asks a read of each issue in
// verifying (judgeEachOnChecks), and that read opens the checks (openCheckAtRead).
func (e *Engine) openChecksInVerifying(ctx context.Context, tx pgx.Tx, issue record.Issue, checks []record.ProductionCheck) error {
	runs, _, err := e.mergesOfRun(ctx, tx, issue, "the opening in verifying")
	if err != nil {
		return err
	}
	type opening struct {
		merge record.Merge
		task  string
	}
	merges := []opening{{merge: issue.Merge}}
	for _, pr := range runs {
		switch {
		case pr.MergedIntoIssueBase:
			continue
		case pr.Number == issue.Merge.Number && e.sameRepository(pr.Repo, issue.Merge.Repo):
			merges[0].task = pr.Task
		default:
			merges = append(merges, opening{merge: e.mergeOf(issue, *pr), task: pr.Task})
		}
	}
	merges = slices.DeleteFunc(merges, func(open opening) bool {
		return slices.ContainsFunc(checks, func(check record.ProductionCheck) bool { return e.checkStands(issue, check, open.merge) })
	})
	if len(merges) == 0 {
		return nil
	}
	waits, err := e.awaitsBoot(ctx, tx)
	if err != nil {
		return err
	}
	if waits {
		e.logOnCommit(ctx, "workflow: the production checks of an issue in verifying wait until the boot has taken the links of the running issues",
			"issue", issue.Key, "tree", issue.Tree, "merges", len(merges))
		return nil
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
	if err != nil {
		return err
	}
	for _, open := range merges {
		if err := e.openTaskCheck(ctx, tx, issue, open.task, open.merge, lingers); err != nil {
			return err
		}
	}
	return nil
}

// checkHeldBack says whether wait, a reading of the close of an issue in verifying, holds back the
// production checks of its merges whatever its checks answer: an issue beneath it is still in the
// workflow, or a pull request of its set holds its close (record.CloseWait.PullRequests), since
// each place that closes an issue or opens its check holds that condition. It is the one statement
// of that hold for each place that opens the checks of an issue in verifying: the read there
// (openCheckAtRead) and the end of a next change with no pull request (endChange). The hold while
// this process's boot has still to take the links of the running issues is another, read from the
// store (awaitsBoot) where both places open the checks (openChecksInVerifying).
func checkHeldBack(wait record.CloseWait) bool {
	return len(wait.Beneath) > 0 || len(wait.PullRequests) > 0
}

// resultChanged asks for a fresh read after a result, pull-request move or deploy.
// In verifying, a recorded result may also reopen a not_run look. While a next change carries a
// production failure, a recorded result may request that failure's assessment at the retained
// merge. A read alone is no trigger.
// A done issue that this release closed on its checks tells the controller of a fail.
// Once the fact commits, one line says whether the event asked for a read and why: the issue is in
// verifying or works its next change, or it is not recorded, is done, or is judged by neither.
func (e *Engine) resultChanged(ctx context.Context, tx pgx.Tx, fact intake.DispatchResultChanged) (intake.Result, error) {
	const (
		asks   = "workflow: a change of Dispatch's results asks for a read of the issue's checks"
		asksNo = "workflow: a change of Dispatch's results asks for no read of the issue's checks"
	)
	issue, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil {
		return intake.Result{}, err
	}
	if issue == nil {
		e.logOnCommit(ctx, asksNo, "issue", fact.Key, "cause", "no_record", "seq", fact.Seq, "result", fact.ResultID,
			"check", fact.Check, "verdict", fact.Verdict)
		return intake.Result{}, nil
	}
	decided := func(msg, cause string) {
		e.logOnCommit(ctx, msg, "issue", issue.Key, "cause", cause, "phase", issue.Phase, "generation", issue.Generation,
			"change", issue.NextChange, "seq", fact.Seq, "result", fact.ResultID, "check", fact.Check, "verdict", fact.Verdict)
	}
	switch issue.Phase {
	case phase.Done:
		decided(asksNo, "done")
		return intake.Result{}, e.tellClosedCheckFailed(ctx, tx, *issue, fact)
	case phase.Verifying:
		if err := e.lookAfterNotRun(ctx, tx, *issue, fact); err != nil {
			return intake.Result{}, err
		}
		decided(asks, "verifying")
		return intake.Result{}, e.askCloseRead(ctx, tx, *issue)
	}
	if merged, err := e.hasEarlyMerge(ctx, tx, *issue, ""); err != nil {
		return intake.Result{}, err
	} else if merged {
		decided(asks, "early_task_merge")
		return intake.Result{}, e.askCloseRead(ctx, tx, *issue)
	}
	// An open next change ends when each of its reasons is resolved, a check's by its pass, so a
	// result's event reads the checks for it as for an issue in verifying (judgeOpenChange).
	if record.OnNextChange(*issue) {
		if err := e.reassessAfterResult(ctx, tx, *issue, fact); err != nil {
			return intake.Result{}, err
		}
		decided(asks, "next_change")
		return intake.Result{}, e.askCloseRead(ctx, tx, *issue)
	}
	decided(asksNo, "not_judged")
	return intake.Result{}, nil
}

// lookAfterNotRun opens one more look when a result is recorded for a Verification check
// without a pass in the newest read, on an issue in verifying. A result at a merge commit of the
// current generation selects only that merge's check. A result at any other commit selects every
// check of the current generation that closed not_run. This includes results recorded at a later
// build commit or a pull request's final head. An assessment that a corrective merge replaced
// (record.ProductionCheck.ReplacedAssessment) is never selected.
// No timer or deploy opens such a look. The check opens in place, with Last set and the look
// counted on. Earlier rows and reports remain fenced by OpenedAt and look number. RelookSeq
// records the event per check so a redelivery cannot reopen it again.
func (e *Engine) lookAfterNotRun(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchResultChanged) error {
	if fact.Verdict == "" || fact.Check == "" || issue.Generation == 0 {
		return nil
	}
	var candidates []record.ProductionCheck
	if fact.Commit != "" {
		check, err := e.productionCheckOfMerge(ctx, tx, issue, record.Merge{SHA: fact.Commit})
		if err != nil {
			return err
		}
		if check != nil {
			candidates = []record.ProductionCheck{*check}
		}
	}
	if len(candidates) == 0 {
		var err error
		candidates, err = e.assessedChecksOf(ctx, tx, issue)
		if err != nil {
			return err
		}
	}
	reopens := func(c record.ProductionCheck) bool {
		return !c.Open() && c.Outcome == record.CheckNotRun && fact.Seq > c.RelookSeq
	}
	// The no-candidate path reads and decodes no Verification document.
	if !slices.ContainsFunc(candidates, reopens) {
		return nil
	}
	blocks, err := e.newestReadChecks(ctx, tx, issue.Key)
	if err != nil || !slices.ContainsFunc(blocks, func(block dispatch.CheckBlock) bool {
		return block.BlockID == fact.Check && block.PassStands.Answer != dispatch.PassStandsYes
	}) {
		return err
	}
	for _, check := range candidates {
		if !reopens(check) {
			continue
		}
		check.ClosedAt, check.Outcome, check.RelookSeq = nil, "", fact.Seq
		e.logOnCommit(ctx, "workflow: a result after the production check closed as not run opens one more look", "issue", issue.Key,
			"mergeCommit", check.MergeSHA, "check", fact.Check, "result", fact.ResultID, "seq", fact.Seq)
		if err := e.startLook(ctx, tx, issue, &check, wakeResult, fact.Check+", recorded after the check closed as not run", true); err != nil {
			return err
		}
	}
	return nil
}

// reassessAfterResult requests the assessment of the production failures an open next change
// carries, at the merge the change retained, when a result is recorded for a check a production
// look runs (lookRunsCheck) in the newest read. The stored wait supplies the carry
// (record.ProductionCheck.Reassesses).
// A result at or below the report prefix of the merge requests nothing: the greatest result floor
// (record.ProductionCheck.ResultFloor) of the issue's checks of that merge, whatever their
// generation. Each fail, and each last-look pending that closed an assessment, read its floor
// before it was applied. So a result its checking agent recorded before reporting, its own or a
// sibling check's, is no new evidence however late it is delivered, and the failing check the
// change started from fences its own results before any assessment exists. A result above the
// floor may request one look, whatever its verdict. 0, a floor no such report wrote, fences nothing.
// Opening and look IDs still fence each report. A corrective merge replaces the assessment
// (record.ProductionCheck.ReplacedAssessment), and no result reopens it after that.
func (e *Engine) reassessAfterResult(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchResultChanged) error {
	if fact.Verdict == "" || fact.Check == "" || issue.Generation == 0 || e.checkRole() == "" {
		return nil
	}
	checks, err := e.store.ProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	// check is the newest unreplaced check of this generation at the retained merge, the one
	// productionCheckOfMerge picks; floor is the report prefix of every check of that merge.
	var check *record.ProductionCheck
	var floor int64
	for i := range checks {
		if !checks[i].OfMerge(issue.Merge) {
			continue
		}
		floor = max(floor, checks[i].ResultFloor)
		if checks[i].Generation == issue.Generation && !checks[i].ReplacedAssessment(issue) {
			check = &checks[i]
		}
	}
	bound := check
	if bound == nil {
		bound = &record.ProductionCheck{Issue: issue.Key, Generation: issue.Generation,
			Repo: issue.Merge.Repo, Number: issue.Merge.Number, MergeSHA: issue.Merge.SHA}
	}
	if !bound.Reassesses(issue) || check != nil && fact.Seq <= check.RelookSeq {
		return nil
	}
	if fact.Seq <= floor {
		e.logOnCommit(ctx, "workflow: a result recorded before the merge's newest closing report requests no production assessment",
			"issue", issue.Key, "mergeCommit", issue.Merge.SHA, "check", fact.Check, "result", fact.ResultID, "seq", fact.Seq, "resultFloor", floor)
		return nil
	}
	blocks, err := e.newestReadChecks(ctx, tx, issue.Key)
	if err != nil || !slices.ContainsFunc(blocks, func(block dispatch.CheckBlock) bool {
		return block.BlockID == fact.Check && lookRunsCheck(&block)
	}) {
		return err
	}
	if check == nil {
		return e.openCheckWithSeq(ctx, tx, issue, "", issue.Merge, false, fact.Seq, wakeResult,
			fmt.Sprintf("%s, recorded while next change %d carries a production failure", fact.Check, issue.NextChange))
	}
	check.RelookSeq = fact.Seq
	if check.Open() || check.Outcome != record.CheckNotRun && check.Outcome != record.CheckDefect {
		return e.store.PutProductionCheck(ctx, tx, *check)
	}
	check.ClosedAt, check.Outcome = nil, ""
	e.logOnCommit(ctx, "workflow: a recorded result opens another production assessment look", "issue", issue.Key,
		"mergeCommit", check.MergeSHA, "check", fact.Check, "result", fact.ResultID, "seq", fact.Seq)
	return e.startLook(ctx, tx, issue, check, wakeResult, fact.Check+", recorded after the production assessment closed", true)
}

func (e *Engine) newestReadChecks(ctx context.Context, tx pgx.Tx, issue string) ([]dispatch.CheckBlock, error) {
	read, err := e.store.NewestCheckRead(ctx, tx, issue)
	if err != nil || read == nil || read.Failure != "" || len(read.Answer) == 0 {
		return nil, err
	}
	var answer record.CheckReadAnswer
	if json.Unmarshal(read.Answer, &answer) != nil {
		return nil, nil
	}
	return answer.Results.Checks, nil
}

// lookAfterNotRunRead opens one more look, the last, on each check of the issue's generation
// that closed not_run before the read, if that read shows a pass for each Verification check (D6).
// A look whose checking agent recorded each check's pass and ended before it reported
// closes the check not_run with every check passing, so no result after the close is one for a
// check without a pass, and the issue would wait in verifying until a person's done. It opens one
// look after each look something else woke. The look that closed is read from the record
// (ProductionCheck.LastWakeKind), and where this door woke it, the close is that look's own: a
// look that reopens because of its own close is no new look, and opening it again would run close,
// read, look, pending, close without end, every check of each turn already passing. A later look a
// result wakes (lookAfterNotRun) sets LastWakeKind again, so this door may open one more look after
// that one closes: the looks it opens are bounded by the results that arrive, never by reads alone.
// The bound is that fact of the record, not a count.
// The open look fences every read after it. A read in which a check has no pass opens nothing: a
// result for that check opens the look (lookAfterNotRun).
func (e *Engine) lookAfterNotRunRead(ctx context.Context, tx pgx.Tx, issue record.Issue, read record.CheckRead) error {
	if e.checkRole() == "" || read.Failure != "" || len(read.Answer) == 0 {
		return nil
	}
	if issue.Generation == 0 {
		return nil
	}
	var answer record.CheckReadAnswer
	if err := json.Unmarshal(read.Answer, &answer); err != nil || len(answer.Results.Checks) == 0 {
		return nil
	}
	for _, block := range answer.Results.Checks {
		if block.PassStands.Answer != dispatch.PassStandsYes {
			return nil
		}
	}
	checks, err := e.assessedChecksOf(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, check := range checks {
		if check.Outcome != record.CheckNotRun || check.ClosedAt == nil || !read.ReadAt.After(*check.ClosedAt) || check.LastWakeKind == wakeRead {
			continue
		}
		check.ClosedAt, check.Outcome = nil, ""
		e.logOnCommit(ctx, "workflow: a read in which each check passes, after the production check closed as not run, opens one more look",
			"issue", issue.Key, "mergeCommit", check.MergeSHA, "read_at", read.ReadAt)
		if err := e.startLook(ctx, tx, issue, &check, wakeRead, "in which each check passes, made after the check closed as not run", true); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) productionCheckOfMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, merge record.Merge) (*record.ProductionCheck, error) {
	if issue.Generation == 0 {
		return nil, nil
	}
	checks, err := e.assessedChecksOf(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	for i := range slices.Backward(checks) {
		if checks[i].OfMerge(merge) {
			return &checks[i], nil
		}
	}
	return nil, nil
}

// assessedChecksOf is each production check of issue's generation, oldest first, less each
// assessment a corrective merge replaced (record.ProductionCheck.ReplacedAssessment): the close's
// judgment, a reopened look and a result's selection must never read a replaced assessment's
// outcome as the change's.
func (e *Engine) assessedChecksOf(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]record.ProductionCheck, error) {
	checks, err := e.store.ProductionChecksOf(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(checks, func(c record.ProductionCheck) bool { return c.ReplacedAssessment(issue) }), nil
}

// sameProductionHold matches a stored production term to its successor. A legacy term with no opening
// matches by state, generation and merge, the identity fields it carried.
func sameProductionHold(was, item record.WaitProduction) bool {
	return was.State == item.State && was.Generation == item.Generation && was.MergeSHA == item.MergeSHA &&
		(was.OpenedAt == nil || (item.OpenedAt != nil && was.OpenedAt.Equal(*item.OpenedAt)))
}

// closeNoResultAtRead makes, at a read of issue's checks, the close-wait-no-result judgement that
// each close of a production check of issue still owes (record.ProductionCheck.OwedCloses, which
// checkClosed records at a close in verifying), where the read is usable, with an answer and no
// failure, and made after that close. The caller passes answer, the read's answer, only for a
// usable read, and nil for a read that failed or carried no answer. The read's own time (readAt,
// when the read began) decides, not the time the daemon applies it, since a read in flight at the
// close can be applied after it. Each close is judged from the outcome, generation and merge
// commit it kept, not from the check as it stands, which a further look may have reopened
// (lookAfterNotRun, lookAfterNotRunRead), and the closes of one check are judged in the order they
// were made. The write that takes the judged closes off the check's list and the notice each
// queues where one is due (closeWaitNoResult) share this read's transaction, so no later read,
// usable or failed, judges a close again. A close made in an earlier entry into verifying than the
// issue's newest (record.StoredWait.Entered) is taken off unjudged, so no read of a later entry
// judges it. A read that failed, carried no answer or was made at or before a close judges nothing
// and leaves that close owed.
func (e *Engine) closeNoResultAtRead(ctx context.Context, tx pgx.Tx, issue record.Issue, readAt time.Time, answer *record.CheckReadAnswer) error {
	if answer == nil {
		return nil
	}
	stored, err := storedWaitOf(issue)
	if err != nil {
		return err
	}
	checks, err := e.store.ProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	for _, check := range checks {
		owed := check.OwedCloses[:0]
		var due []record.OwedClose
		for _, owedClose := range check.OwedCloses {
			switch {
			case !owedClose.Entered.Equal(stored.Entered):
				// A close of an earlier entry into verifying is taken off unjudged.
			case readAt.After(owedClose.ClosedAt):
				due = append(due, owedClose)
			default:
				owed = append(owed, owedClose)
			}
		}
		if len(owed) == len(check.OwedCloses) {
			continue
		}
		check.OwedCloses = owed
		if err := e.store.PutProductionCheck(ctx, tx, check); err != nil {
			return err
		}
		for _, owedClose := range due {
			if err := e.closeWaitNoResult(ctx, tx, issue, owedClose, *answer); err != nil {
				return err
			}
		}
	}
	return nil
}

// closeWaitNoResult tells the owning architect, from answer, a usable read of issue's checks made
// after owed, a close of its production check (closeNoResultAtRead), where that close was not run
// or a check has no pass in answer: each such check with its answer and reason, and the close's
// outcome, generation and merge commit (D5, D6).
func (e *Engine) closeWaitNoResult(ctx context.Context, tx pgx.Tx, issue record.Issue, owed record.OwedClose, answer record.CheckReadAnswer) error {
	var without []string
	for _, block := range answer.Results.Checks {
		if block.PassStands.Answer != dispatch.PassStandsYes {
			without = append(without, fmt.Sprintf("%s (%s)", block.BlockID, strings.Trim(block.PassStands.Answer+", "+block.PassStands.Reason, ", ")))
		}
	}
	if owed.Outcome != record.CheckNotRun && len(without) == 0 {
		return nil
	}
	reason := fmt.Sprintf("The production check of %s closed as %s, at generation %d and merge commit %s.", issue.Key, owed.Outcome, owed.Generation, owed.MergeSHA)
	if len(without) > 0 {
		reason += " These checks have no pass:" + bulleted(without) + "\n"
	} else {
		reason += " "
	}
	reason += fmt.Sprintf("%s stays open in verifying. Read what its close waits for in close-wait.md.", issue.Key)
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.CloseWaitNoResultNotice, Role: claim.RoleArchitect, Reason: reason})
}

// askAncestorsRead queues a read of the checks of each issue above issue that stands in
// verifying: a change of what stands beneath an issue changes what its close waits for, and the
// read is what reads its children from Dispatch after the change.
func (e *Engine) askAncestorsRead(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	members, err := e.treeMembers(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, ancestor := range record.Above(issue, members) {
		if ancestor.Phase != phase.Verifying {
			continue
		}
		if err := e.askCloseRead(ctx, tx, ancestor); err != nil {
			return err
		}
	}
	return nil
}

// judgeClose is the one judge of a merged issue's close: every door that can write done for a
// merged issue reaches it, and so does every event that changes an input of the predicate. It
// acts on issue as the store holds it in verifying, and on no other issue. Where the close waits
// for nothing and this process's boot has taken the running issues' links (judgeCloseNoting), it
// closes the issue (closeOnChecks). A boot-only hold keeps the last stored terms. Otherwise a change
// of an item writes the stored wait, makes its one close-wait.md row due (publishWait), tells
// the owning architect at once of a check newly failed, newly unknown for a pass and a fail at one
// commit, or newly changed without approval, and reads again later a read that did not decide: a
// check's basis did not count for the recorded merge, or Dispatch could not place or read a check.
func (e *Engine) judgeClose(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	return e.judgeCloseNoting(ctx, tx, issue, nil)
}

// judgeCloseNoting is judgeClose for an event that close-wait.md names once, in a version it
// writes: withdrawn, the defects a withdrawal ended (defectWithdrawal), which the stored wait it
// writes holds as its Withdrawn beside every withdrawal the wait already held (waitOf carries
// those). The wait keeps a withdrawal until a version of the document holding it is uploaded,
// whatever writes the wait first; the row that uploads it takes it out (daemon's
// closeWaitPublish).
//
// Where the close still waits, the architect is told once of each link of the issue's set that
// holds it (tellHolds), the wait is stored, with the notices that come at once, and then a reason
// that waits starts the next change where its moment has come (startChangeIfDue): a check Dispatch
// computes as a fail, a production check's fail, or a reported defect (D2, D7).
//
// Where the close waits for nothing the store holds, the issue does not close while this process's
// boot has still to take the links of the running issues (awaitsBoot): until then the store lacks
// each link Dispatch gained while no daemon of this release ran, whose open pull request holds the
// close, and the boot takes no link of an issue that left the workflow, so a close made then would
// end the issue's work while that pull request is open. Until boot, the last stored wait keeps its
// terms and pending withdrawals, and new withdrawals are retained without queuing a publication.
// An older publication row therefore reads that wait, not an empty non-closed one. The boot's own
// sweep judges the close again over the links the boot took (judgeEachOnChecks).
func (e *Engine) judgeCloseNoting(ctx context.Context, tx pgx.Tx, issue record.Issue, withdrawn []record.WaitWithdrawal) error {
	if issue.Phase != phase.Verifying {
		return nil
	}
	view, err := e.closeWait(ctx, tx, issue)
	if err != nil {
		return err
	}
	if view.wait.Done() {
		waits, err := e.awaitsBoot(ctx, tx)
		if err != nil {
			return err
		}
		if !waits {
			return e.closeOnChecks(ctx, tx, issue, view, withdrawn)
		}
		e.logOnCommit(ctx, "workflow: an issue in verifying whose close waits for nothing the store holds waits until the boot has taken the links of the running issues",
			"issue", issue.Key, "tree", issue.Tree)
		if len(withdrawn) == 0 {
			return nil
		}
		stored, err := storedWaitOf(issue)
		if err != nil {
			return err
		}
		stored.Withdrawn = append(stored.Withdrawn, withdrawn...)
		if err := putStoredWait(&issue, stored); err != nil {
			return err
		}
		return e.WriteIssue(ctx, tx, issue)
	}
	if err := e.tellHolds(ctx, tx, issue, view.holds); err != nil {
		return err
	}
	if err := e.storeWait(ctx, tx, issue, view, withdrawn); err != nil {
		return err
	}
	_, err = e.startChangeIfDue(ctx, tx, issue.Key)
	return err
}

// storeWait writes the stored wait of view where it differs from the one the row holds, with the
// row that publishes it, the notices of D11 that come at once, and the read again on the backoff
// of a read that did not decide (readAgainSince). withdrawn is what judgeCloseNoting or
// judgeOpenChange names once.
func (e *Engine) storeWait(ctx context.Context, tx pgx.Tx, issue record.Issue, view closeView, withdrawn []record.WaitWithdrawal) error {
	now := e.now()
	old, err := storedWaitOf(issue)
	if err != nil {
		return err
	}
	stored := e.waitOf(issue, view, old, now)
	stored.Withdrawn = append(stored.Withdrawn, withdrawn...)
	if err := e.tellAtOnce(ctx, tx, issue, old, stored, view.wait); err != nil {
		return err
	}
	if since, again := readAgainSince(view, stored); again {
		if err := e.askCloseReadAt(ctx, tx, issue, closeReadAgain(now, since)); err != nil {
			return err
		}
	}
	return e.writeWait(ctx, tx, issue, old, stored)
}

// writeWait writes the stored wait where its JSON changed. Only a change of the terms
// close-wait.md renders queues its row: a change of Failed or of VerificationArtifactID alone
// writes no version.
func (e *Engine) writeWait(ctx context.Context, tx pgx.Tx, issue record.Issue, old, stored record.StoredWait) error {
	same, after, err := sameStoredWait(old, stored)
	if err != nil || same {
		return err
	}
	issue.CloseWait = after
	if err := e.WriteIssue(ctx, tx, issue); err != nil {
		return err
	}
	old.Failed, stored.Failed = nil, nil
	old.VerificationArtifactID, stored.VerificationArtifactID = "", ""
	if shownSame, _, err := sameStoredWait(old, stored); err != nil || shownSame {
		return err
	}
	return e.publishWait(ctx, tx, issue)
}

// sameStoredWait marshals both waits and says whether their JSON is equal, returning b's bytes.
func sameStoredWait(a, b record.StoredWait) (bool, json.RawMessage, error) {
	before, err := json.Marshal(a)
	if err != nil {
		return false, nil, err
	}
	after, err := json.Marshal(b)
	if err != nil {
		return false, nil, err
	}
	return string(before) == string(after), after, nil
}

// readAgainSince is since when stored, the stored wait of view, has waited for what only a read
// again decides, and false where it waits for nothing of the kind (D4). That is a read that
// answered after the entry and left the wait unread, a check's basis not counting for the recorded
// merge (Unread), and each check Dispatch answers unknown because it could not place a result or
// could not make the read (not_placed, read_failed). Such a check at a basis that counts is listed
// whether that basis is the recorded merge or a later one (record.CloseFacts.AfterMergeBasis), so
// each is read again alike. The earliest of their since sets the backoff (closeReadAgain).
// storeWait asks it for the close of an issue in verifying and for an open next change
// (judgeOpenChange), which ends with no pull request only at a fresh read.
// A failed read, or no read, answers false: the outbox retries the failed read's own row, its wait
// doubling from a second up to ReadAgainMost, and an event that asks for a read makes it at once.
func readAgainSince(view closeView, stored record.StoredWait) (time.Time, bool) {
	read := view.facts.Read
	if read == nil || read.Failure != "" {
		return time.Time{}, false
	}
	var since time.Time
	found := false
	take := func(at time.Time) {
		if !found || at.Before(since) {
			since, found = at, true
		}
	}
	if stored.Unread != nil && read.ReadAt.After(view.facts.Entered) {
		take(stored.Unread.Since)
	}
	for _, check := range stored.Checks {
		if check.Answer == dispatch.PassStandsUnknown && (check.Reason == dispatch.PassStandsReasonNotPlaced || check.Reason == dispatch.PassStandsReasonReadFailed) {
			take(check.Since)
		}
	}
	return since, found
}

// tellAtOnce tells the owning architect at once of each item of stored that old did not hold in
// that state: a check Dispatch computes as failed, naming its deciding result and its commit; a
// check unknown for a pass and a fail at one commit; and checks changed since the approved version,
// which a person must approve. Under `production_check: off` it also tells, at the first read that
// counts after the entry, each check with no pass, which an eligible agent must run (D5). A read
// before it that counted only in part, some check's basis not counting for the recorded merge,
// told nothing, since it left the wait unread.
func (e *Engine) tellAtOnce(ctx context.Context, tx pgx.Tx, issue record.Issue, old, stored record.StoredWait, wait record.CloseWait) error {
	stood := func(check record.WaitCheck) bool {
		for _, was := range old.Checks {
			if was.ID == check.ID && was.Answer == check.Answer && was.Reason == check.Reason {
				return true
			}
		}
		return false
	}
	for _, check := range stored.Checks {
		if stood(check) {
			continue
		}
		switch {
		case check.Answer == dispatch.PassStandsNo && check.Reason == dispatch.PassStandsReasonFail:
			if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "check-failed", Role: claim.RoleArchitect,
				Reason: checkFailedReason(issue, check.ID, wait)}); err != nil {
				return err
			}
		case check.Answer == dispatch.PassStandsUnknown && check.Reason == dispatch.PassStandsReasonPassAndFail:
			if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "check-unknown", Role: claim.RoleArchitect,
				Reason: fmt.Sprintf("Check %s of %s has a pass and a fail at one commit. Dispatch counts no pass of it, and no later pass at that commit ends it.", check.ID, issue.Key)}); err != nil {
				return err
			}
		}
	}
	if e.checkRole() == "" && old.Unread != nil && stored.Unread == nil && len(stored.Checks) > 0 {
		var ids []string
		for _, check := range stored.Checks {
			ids = append(ids, fmt.Sprintf("%s (%s)", check.ID, strings.Trim(check.Answer+", "+check.Reason, ", ")))
		}
		if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.CloseWaitNoResultNotice, Role: claim.RoleArchitect, Reason: fmt.Sprintf(
			"No role of this project runs a check after the merge of %s. These checks have no pass:%s\nHave an eligible agent run each check and record its result.",
			issue.Key, bulleted(ids))}); err != nil {
			return err
		}
	}
	if stored.Unapproved != nil && (old.Unapproved == nil || !slices.Equal(old.Unapproved.Checks, stored.Unapproved.Checks)) {
		return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "checks-unapproved", Role: claim.RoleArchitect,
			Reason: fmt.Sprintf("These checks of %s changed since the approved Verification document:%s\nA person must approve its current version before %s closes.",
				issue.Key, bulleted(stored.Unapproved.Checks), issue.Key)})
	}
	return nil
}

// checkFailedReason is the check-failed notice of a check Dispatch computes as failed: the check,
// its deciding result and the commit it was recorded at, as the newest read answers them (wait).
func checkFailedReason(issue record.Issue, check string, wait record.CloseWait) string {
	for _, failed := range wait.Checks {
		if failed.Check == check && failed.Result != "" {
			return fmt.Sprintf("Dispatch computes check %s of %s as failed after its merge. Its deciding result is %s, at commit %s.",
				check, issue.Key, failed.Result, failed.Commit)
		}
	}
	return fmt.Sprintf("Dispatch computes check %s of %s as failed after its merge. Read its deciding result with dispatch results %s.", check, issue.Key, issue.Key)
}

// closeOnChecks closes issue, which waits in verifying for nothing any more (judgeClose): the
// stored wait says that it closed and when, and its row is made due, or queued, before the status
// write of done (publishWait). The done write waits behind every older publish row of its issue
// (record's outboxInOrder), so a row the close left on its backoff would hold the done write for
// the backoff, and a row older than the done write is what lets close-wait.md say the close while
// the issue is still open in Dispatch, which refuses an upload to a closed issue. The issue is
// marked closed on its checks (issues.closed_on_checks_at). In a tree that does not linger the
// table's row out of verifying writes done and the issue leaves the workflow (leave), which
// suspends a merged child's pod where its production check closed while it stood in verifying. In
// a lingering tree no transition runs, so the close writes the member's done directly, as a merge
// in a lingering tree did before the wait. withdrawn is what judgeCloseNoting names once: the
// withdrawal that left the close waiting for nothing. The closing row belongs to the task the
// issue's verifying stands over (StoredPlan.VerifyingTask). The task keeps its place.
// In the lingering close, the other tasks end where they stand too (closeLingeringMember).
func (e *Engine) closeOnChecks(ctx context.Context, tx pgx.Tx, issue record.Issue, view closeView, withdrawn []record.WaitWithdrawal) error {
	now := e.now()
	storedPlan, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	s := noPlanScope(issue)
	if storedPlan != nil {
		task, _ := storedPlan.VerifyingTask()
		var ok bool
		if s, ok = scopeOn(issue, storedPlan, task); !ok {
			return fmt.Errorf("close %s on its checks: its plan holds no recorded verifying task", issue.Key)
		}
	}
	old, err := storedWaitOf(s.issue)
	if err != nil {
		return err
	}
	stored := e.waitOf(s.issue, view, old, now)
	stored.Withdrawn = append(stored.Withdrawn, withdrawn...)
	stored.Closed = &now
	if err := putStoredWait(&s.issue, stored); err != nil {
		return err
	}
	closedAt := now
	s.issue.ClosedOnChecksAt = &closedAt
	if err := e.publishWait(ctx, tx, s.issue); err != nil {
		return err
	}
	at := s.at()
	row, ok := s.walk.row(at, TriggerChecksPassed, record.TaskPlace{}, Snapshot{Phase: at})
	if !ok {
		return fmt.Errorf("close %s on its checks: its table holds no row out of %s", issue.Key, at)
	}
	e.logOnCommit(ctx, "workflow: a merged issue closes on the checks of its goal", "issue", issue.Key, "tree", issue.Tree, "generation", issue.Generation)
	lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
	if err != nil {
		return err
	}
	if lingers {
		return e.closeLingeringMember(ctx, tx, s, row)
	}
	_, written, err := e.arrive(ctx, tx, &s, TriggerChecksPassed, row.To, s.walk.Place, nil, record.PhaseRow{}, nil, "")
	if err != nil {
		return err
	}
	return e.leave(ctx, tx, written, "done", "Legion (the checks of its goal passed)")
}

// closeLingeringMember writes the close of the issue of s, its task that merges, a member of a
// lingering tree, on row, the table's row out of verifying: the status done, the move's end named
// at its task's own place (placeNamed), where no step ends, since an issue in verifying runs no
// step and no reader reads that end (standingStep), each task of the run ended where it stands
// (endTasks), as a leave ends them, so a task held for the verifying ends with the rest and the own
// state the last move leaves is done's, the issue written where its tasks put it (putScope), and
// child-closed to the architect above a child. The lingering tree owns worker retirement and pod
// suspension. The production-check and retro handlers suspend the pod only when neither has open
// work.
func (e *Engine) closeLingeringMember(ctx context.Context, tx pgx.Tx, s TaskScope, row Row) error {
	status := PhaseStatus(row.To)
	if err := e.status(ctx, tx, s.issue, status, ""); err != nil {
		return err
	}
	if err := e.nameMoveEnd(ctx, s, TriggerChecksPassed, placeNamed(s.walk.Place, row.To), record.PhaseRow{}); err != nil {
		return err
	}
	if err := e.endTasks(ctx, tx, &s.issue, row.To, record.DoneStatus); err != nil {
		return err
	}
	if status != "" {
		s.issue.Status = status
	}
	issue, err := e.putScope(ctx, tx, &s)
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a lingering tree's member closed on its checks", "issue", issue.Key, "tree", issue.Tree, "status", issue.Status)
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		return nil
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "child-closed", Role: claim.RoleArchitect, Reason: fmt.Sprintf("%s is done", issue.Key)})
}

// judgeEachOnChecks judges, on the controller's tick and at boot, each of issues whose checks
// decide what happens next (checksJudged): the close of an issue in verifying, and the open next
// change of an issue working it in any phase but done, so a change whose last reason was withdrawn
// or passed ends with no other event. A parked change is not judged. The read is queued or made
// due now before the stored read is judged under the existing freshness rules.
func (e *Engine) judgeEachOnChecks(ctx context.Context, tx pgx.Tx, issues []record.Issue) error {
	for _, listed := range issues {
		if !checksJudged(listed) {
			continue
		}
		issue, err := e.store.Issue(ctx, tx, listed.Key)
		if err != nil {
			return err
		}
		if issue == nil || !checksJudged(*issue) {
			continue
		}
		if err := e.askCloseRead(ctx, tx, *issue); err != nil {
			return err
		}
		if issue.Phase != phase.Verifying {
			if err := e.judgeOpenChange(ctx, tx, *issue, nil); err != nil {
				return err
			}
			continue
		}
		if err := e.judgeClose(ctx, tx, *issue); err != nil {
			return err
		}
	}
	return nil
}

// tellEachStanding tells the owning architect of each live issue of the project in verifying, once
// each UTC day at the first controller tick of the day, each term that still holds its close
// (D11, close-wait-standing): the turn's own read is queued by judgeEachOnChecks, and its answer
// opens a production check of the issue's generation where none stands (openCheckAtRead). An
// issue that waits for nothing is not told, and a term that stands no more is not named.
func (e *Engine) tellEachStanding(ctx context.Context, tx pgx.Tx, issues []record.Issue) error {
	now := e.now()
	for _, live := range issues {
		if live.Phase != phase.Verifying {
			continue
		}
		issue, err := e.store.Issue(ctx, tx, live.Key)
		if err != nil {
			return err
		}
		if issue == nil || issue.Phase != phase.Verifying {
			continue
		}
		if told := issue.StandingToldAt; told != nil && told.UTC().Format(time.DateOnly) == now.UTC().Format(time.DateOnly) {
			continue
		}
		view, err := e.closeWait(ctx, tx, *issue)
		if err != nil {
			return err
		}
		if view.wait.Done() {
			continue
		}
		stored, err := storedWaitOf(*issue)
		if err != nil {
			return err
		}
		lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
		if err != nil {
			return err
		}
		terms := standingTerms(*issue, stored, lingers)
		if len(terms) == 0 {
			continue
		}
		if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.CloseWaitStandingNotice, Role: claim.RoleArchitect,
			Reason: fmt.Sprintf("%s still waits in verifying for its close. Each term that holds it:", issue.Key) + bulleted(terms) + "\nRead the whole wait in close-wait.md."}); err != nil {
			return err
		}
		toldAt := now
		issue.StandingToldAt = &toldAt
		if err := e.WriteIssue(ctx, tx, *issue); err != nil {
			return err
		}
	}
	return nil
}

// standingTerms is one sentence for each term of stored, the issue's stored wait, that holds its
// close, with its cause and since when it stands (D11): the read that does not count, the checks
// changed without approval, each issue beneath and each open child, each pull request of its set
// that holds it, each check without a pass, the production check where it holds the close with its
// way out, each reported reason, and a reason that waits in a tree that does not run.
func standingTerms(issue record.Issue, stored record.StoredWait, lingers bool) []string {
	since := func(at time.Time) string { return at.UTC().Format(time.RFC3339) }
	var terms []string
	if unread := stored.Unread; unread != nil {
		terms = append(terms, fmt.Sprintf("Its checks are unread since %s: %s.", since(unread.Since), unread.Cause))
	}
	if unapproved := stored.Unapproved; unapproved != nil {
		terms = append(terms, fmt.Sprintf("Since %s these checks changed without a person's approval: %s.", since(unapproved.Since), strings.Join(unapproved.Checks, ", ")))
	}
	for _, beneath := range stored.Beneath {
		terms = append(terms, fmt.Sprintf("%s beneath it is in the workflow at %s since %s.", beneath.Key, beneath.Status, since(beneath.Since)))
	}
	for _, child := range stored.OpenChildren {
		terms = append(terms, fmt.Sprintf("Its child %s is open in Dispatch at %s since %s.", child.Key, child.Status, since(child.Since)))
	}
	for _, held := range stored.PullRequests {
		terms = append(terms, fmt.Sprintf("Its pull request %s holds it (%s) since %s.", prName(held.Repo, held.Number), held.Hold, since(held.Since)))
	}
	for _, check := range stored.Checks {
		terms = append(terms, fmt.Sprintf("Check %s has no pass since %s: %s.", check.ID, since(check.Since), strings.Trim(check.Answer+", "+check.Reason, ", ")))
	}
	for _, production := range stored.ProductionHolds() {
		state := production.State
		switch {
		case production.Outcome != "":
			state = "closed as " + string(production.Outcome)
		case production.NextLookAt != nil:
			state = "open, its next look at " + since(*production.NextLookAt)
		}
		terms = append(terms, fmt.Sprintf("Its production check of generation %d at merge commit %s is %s since %s.", production.Generation, production.MergeSHA, state, since(production.Since)),
			"Its way out is a pass at its look, one more look after a late result or after a read in which each check passes, or the next change of a fail.")
	}
	for _, defect := range stored.Defects {
		terms = append(terms, fmt.Sprintf("Reason %d waits since %s: %s.", defect.ID, since(defect.Since), defect.Text))
	}
	if lingers && len(stored.Defects) > 0 {
		terms = append(terms, fmt.Sprintf("The tree of %s does not run while its root lingers, so no next change starts.", issue.Key))
	}
	return terms
}

// waitedFor is what a person's done on an issue in verifying, or on one whose next change is open,
// closed past: each item of its stored wait, in the words of close-wait.md's headings, for the
// close's message.
func waitedFor(issue record.Issue) []string {
	stored, err := storedWaitOf(issue)
	if err != nil {
		return nil
	}
	var items []string
	for _, check := range stored.Checks {
		items = append(items, fmt.Sprintf("check %s (%s)", check.ID, strings.Trim(check.Answer+", "+check.Reason, ", ")))
	}
	for _, production := range stored.ProductionHolds() {
		items = append(items, fmt.Sprintf("the production check, %s (merge %s)", production.State, production.MergeSHA))
	}
	for _, beneath := range stored.Beneath {
		items = append(items, fmt.Sprintf("%s beneath it (%s)", beneath.Key, beneath.Status))
	}
	for _, child := range stored.OpenChildren {
		items = append(items, fmt.Sprintf("its open child %s (%s)", child.Key, child.Status))
	}
	for _, held := range stored.PullRequests {
		items = append(items, fmt.Sprintf("its pull request %s (%s)", prName(held.Repo, held.Number), held.Hold))
	}
	for _, defect := range stored.Defects {
		items = append(items, fmt.Sprintf("defect %d", defect.ID))
	}
	if stored.NextChange != nil {
		items = append(items, fmt.Sprintf("its open change %d", stored.NextChange.Generation))
	}
	if stored.Unread != nil {
		items = append(items, "a read of its checks")
	}
	if stored.Unapproved != nil {
		items = append(items, "a person's approval of its Verification document")
	}
	return items
}

// personClosedPast is a person's done on issue, which waits in verifying or whose next change is
// open (D16, door 6): the close stands, as a person's close does. person is the done's person
// (intake.DispatchIssue.DispatchUser), empty for a session's done the daemon takes as a person's
// move (sessionStatusWrite). Its message names what the close waited for, since a closed issue
// still takes a message and Dispatch refuses close-wait.md's next version. The stored wait says
// that the issue closed, and each open reason of a next change that the done ends is marked closed
// by the person (record.Store.CloseDefectsByPerson). A request of a person ends only on that
// person's own done: the person its row names, or any person where it names none (D17). Any other
// done leaves it open, and the message names each request it left open and the act that ends it
// (requestLeftOpen). The done ends that change, so the record names no change open
// (Issue.NextChange) and a later request on the closed issue starts the next one, which
// StartNextChange's guard refuses while a change stands open, carrying each request left open
// (requestedChangeReasons). The leave that follows writes the issue as this leaves it. An open
// production check goes on as for any closed issue (leave). A merged child whose check closed while
// it waited has its pod suspended by the leave, since no check runs on.
func (e *Engine) personClosedPast(ctx context.Context, tx pgx.Tx, issue *record.Issue, person string) error {
	now := e.now()
	members, err := e.treeMembers(ctx, tx, *issue)
	if err != nil {
		return err
	}
	items := waitedFor(*issue)
	for _, member := range record.Beneath(*issue, members) {
		named := fmt.Sprintf("%s beneath it (%s)", member.Key, member.Status)
		if member.Status != record.DoneStatus && !slices.ContainsFunc(items, func(item string) bool { return strings.HasPrefix(item, member.Key+" ") }) {
			items = append(items, named)
		}
	}
	ended, left, err := e.store.CloseDefectsByPerson(ctx, tx, issue.Key, person, now)
	if err != nil {
		return err
	}
	body := fmt.Sprintf("A person closed %s before the checks of its goal closed it.", issue.Key)
	if len(items) > 0 {
		body += " Its close waited for:" + bulleted(items)
	}
	lines, ids := leftOpen(left)
	if err := e.enqueue(ctx, tx, issue.Key, record.MessagePost{Body: body + lines}); err != nil {
		return err
	}
	stored, err := storedWaitOf(*issue)
	if err != nil {
		return err
	}
	stored.Closed = &now
	if err := putStoredWait(issue, stored); err != nil {
		return err
	}
	issue.NextChange = 0
	e.logOnCommit(ctx, "workflow: a person closed an issue whose close waited for its checks", "issue", issue.Key, "waited", items,
		"person", person, "ended", ended, "requests_left_open", ids)
	return e.WriteIssue(ctx, tx, *issue)
}

// doneOnClosed is a done on issue at done (D17) that no wait of the close holds: a closed issue's
// done once a park moved it, the done that ends a request waiting for its merge read
// (closedHistoryMove keeps a person's request first), a done on a child a door kept a request on
// at done with the status todo (KeepRequest), and a done on an issue the record holds closed while
// Dispatch showed another status, which dispatchIssue's status fence lets through to the one path
// of a done, after sessionStatusWrite. It ends each open reason the done may end by the one rule
// personClosedPast follows (record.Store.CloseDefectsByPerson): a request of a person ends only on
// that person's own done, or any person's where its door named none. person is the done's person
// (intake.DispatchIssue.DispatchUser), empty for a session's done the daemon takes as a person's
// move. Where the done leaves a request of a person open, one message names each such request and
// the act that ends it (requestLeftOpen); where it leaves none, it posts nothing. It writes no
// stored wait, no change and no status: the leave that follows, where one does, writes the issue as
// for any done.
func (e *Engine) doneOnClosed(ctx context.Context, tx pgx.Tx, issue record.Issue, person string) error {
	ended, left, err := e.store.CloseDefectsByPerson(ctx, tx, issue.Key, person, e.now())
	if err != nil || len(ended) == 0 && len(left) == 0 {
		return err
	}
	lines, ids := leftOpen(left)
	e.logOnCommit(ctx, "workflow: a done on an issue at done ended the open reasons it may end", "issue", issue.Key, "person", person,
		"ended", ended, "requests_left_open", ids)
	if len(left) == 0 {
		return nil
	}
	return e.enqueue(ctx, tx, issue.Key, record.MessagePost{Body: fmt.Sprintf("A person closed %s while a request for new work on it was open.", issue.Key) + lines})
}

// leftOpen is the lines of a close's message that name each of left, the requests of a person a
// done left open (record.Store.CloseDefectsByPerson), one line each (requestLeftOpen), and their
// ids, which the close's log names.
func leftOpen(left []record.Defect) (string, []int64) {
	var lines strings.Builder
	ids := make([]int64, 0, len(left))
	for _, request := range left {
		lines.WriteString("\n" + requestLeftOpen(request))
		ids = append(ids, request.ID)
	}
	return lines.String(), ids
}

// requestLeftOpen is the sentence of a close's message that names request, a request of a person
// the done left open (record.Store.CloseDefectsByPerson), and the act that ends it with no pull
// request. The issue stands at done once the close applies, and a later done there is no move, so
// the person who asked, or any person where its door named none, sets it to icebox and then to
// done, which the daemon takes (doneOnClosed). The icebox is a park: it ends no request and, unlike
// a person's backlog of a closed issue whose merge is unknown, confirms nothing (closedHistoryMove),
// and a running check goes on through it (leave). The sentence holds at most 25 words and no
// semicolon.
func requestLeftOpen(request record.Defect) string {
	if request.Person == "" {
		return fmt.Sprintf("Request %d stays open: only a person, not a session, ends it with no pull request, by setting %s to icebox, then to done.",
			request.ID, request.Issue)
	}
	return fmt.Sprintf("Request %d stays open: only %s, who asked for it, ends it with no pull request, by setting %s to icebox, then to done.",
		request.ID, request.Person, request.Issue)
}

// closesByChecks says whether issue, a child, closes by its checks and not by its owning
// architect's done: the work of its current generation merged (mergedThisGeneration), so its
// checks or a person close it (D16, door 7). A root is answered false: its own architect closes it
// through close_root, which asks the same rule.
func (e *Engine) closesByChecks(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		return false, nil
	}
	return e.mergedThisGeneration(ctx, tx, issue)
}

// mergedThisGeneration says whether the work of issue's current generation merged, so it closes by
// the checks of its goal or by a person. It reads the generation, not the merge snapshot alone: an
// issue run again keeps the snapshot of an earlier generation's merge (Issue.Merge), which no clear
// touches, and its own work has not merged. The current generation's work merged where the issue
// waits in verifying, where a next change of it runs (record.OnNextChange), or where its own pull
// request row merged in its run. A generation clear deletes ended rows except those whose end was
// written while the issue worked in another repository (record's notOpen), which cannot supply
// the issue's own merge. A tree clear also keeps the own pull request of a member standing at its
// merge (record.Postgres.keptAtMerge): the member keeps its generation.
// No fact records a merge that GitHub's own time places before the run, neither the read of a link
// (earlierRunCause, dispatch://INFRA-5910/comment/4247e846-a1ee-4a26-98d5-7ea34578bc64) nor a
// merge event GitHub delivers late (earlierRunChange), save the merge of the own pull request of a
// task standing at its merge, which is that task's whatever its date, and a change of no known
// time counts in the run; the issue's own merge that GitHub made while its run had no start is
// recorded, and the start its first phase, or its retro step where the record holds no row of the
// run, writes is one at which that merge counts (runStart). The row's merge counts by the leave's
// rule of the issue's own merge (ownMergeOfRun). A merged own row a release before this one wrote
// counts by it too: migration 20261204192929 set merged_as_own on every merged row not into
// another issue's branch, so the door counts it and an architect's done on such a child is set
// back. Where the rule does not count the row, the row counts where the leave would take it: the
// merged row the issue's snapshot names, while the record holds it (heldSnapshotMerge, the one rule
// of the leave and of this door; decision
// dispatch://INFRA-5910/comment/8fb0bf13-1fca-4ec7-ab04-13330c71b03c). A row whose merge was
// recorded as one into another issue's branch
// (record.PullRequest.MergedIntoIssueBase) is no merge of the issue: it moved no phase, and its
// architect ends the issue with done (otherIssueBaseReason). It is the one statement of the rule
// for a child's architect's done (closesByChecks) and a root's close_root (closeRootRefusal, which
// closeRoot and the route's CloseRootRefusal both call).
func (e *Engine) mergedThisGeneration(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	if issue.Phase == phase.Verifying || record.OnNextChange(issue) {
		return true, nil
	}
	rows, err := e.store.PullRequestsOf(ctx, tx, []string{issue.Key})
	if err != nil {
		return false, err
	}
	row, ok := rows[issue.Key]
	if !ok || !record.IssueMerged(&row) {
		return false, nil
	}
	run, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return false, err
	}
	if ownMergeOfRun(&row, issue, run) {
		return true, nil
	}
	return e.heldSnapshotMerge(ctx, issue, e.snapshotRow(issue, &row, nil), "the door of a done or close_root") != nil, nil
}

// architectsDoneSetBack sets back fact, a session's done on issue, a merged child, tells the
// architect whose session wrote it that the done was set back, and judges the child's close, which
// its checks decide. The notice is told on that architect's own issue
// (record.Store.ArchitectIssueOfSession), whose notices reach it: the child's own notices reach the
// child's own architect while it holds its role, which is not the writer where an architect above
// the child wrote the done. A session that holds no architect claim of the tree is named to the
// architect that the child's notices reach.
//
// A child held with its task stopped (record.HoldTaskStopped) before its merge stands in no phase
// its merge moved: it does not await its merge (awaitsMerge), and its checks close an issue in
// verifying alone. Its owning architect's done says that its work is done (architectOwns), so the
// child first stands in verifying at its merge (stoppedMergeVerifies), where its checks decide its
// close as for any merged child; where that move cannot be made, the notice says why the child
// stays held instead. Any other writer's done on such a child is only set back, and its notice says
// that the child stays held and that only the done of the architect that owns it stands it in
// verifying, since nothing reads the checks of a held child and it has no close-wait.md. The done
// on a child held from merging, whose merge the workflow core takes (Engine.TakeMerge), is only
// set back.
//
// The set-back is the daemon's status re-asserted over the done (record.ReassertStatusWrite), at
// the status the child holds once its move is judged: the move's own where the move was made, and
// its status before the done otherwise. It is queued after the move, so where the move was made the
// move's own write, which observes the done Dispatch shows (stoppedMergeVerifies), runs first and
// the re-assert finds Dispatch at its status. That ordinary write finishes unwritten where Dispatch
// refuses it ISSUE_CHANGED for an event that moves no status, such as the upload of close-wait.md
// the move queues, since the done it then reads again is out of the workflow (statusStillWanted);
// the re-assert's own rule writes over that done (setBackOwed). A moved child takes no set-back at
// the status of its hold: the outbox would land that todo before the move's testing, and its echo
// would read as the child set back to todo, which runs it again (ReenterChild).
func (e *Engine) architectsDoneSetBack(ctx context.Context, tx pgx.Tx, key string, fact intake.DispatchIssue) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	writer, held, err := e.store.ArchitectIssueOfSession(ctx, tx, issue.Tree, fact.ActorSession)
	if err != nil {
		return err
	}
	told, set := issue.Key, fmt.Sprintf("Session %s set %s to done, and the daemon set it back.", fact.ActorSession, issue.Key)
	if held {
		told, set = writer, fmt.Sprintf("The daemon set your done on %s back.", issue.Key)
	}
	setBack, closes := issue.Status, " Its pull request merged, so its checks or a person close it. Read what its close waits for in close-wait.md."
	if record.HeldFor(*issue, record.HoldTaskStopped) && !awaitsMerge(*issue) {
		owns := false
		if held {
			if owns, err = e.architectOwns(ctx, tx, *issue, writer); err != nil {
				return err
			}
		}
		if !owns {
			closes = " Its pull request merged, but it stays held with its task stopped. Only the done of the architect that owns it stands it in verifying, where its checks close it, or a person closes it."
		} else {
			moved, stays, err := e.stoppedMergeVerifies(ctx, tx, *issue)
			if err != nil {
				return err
			}
			if moved != nil {
				setBack = moved.Status
			} else {
				closes = fmt.Sprintf(" Its pull request merged, but it stays held with its task stopped: %s. Write done on it again once that has changed, or a person closes it.", stays)
			}
		}
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.ReassertStatusWrite(setBack, fact.Status, fact.Seq)); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the daemon re-asserts its status over a session's done on a merged child", "issue", issue.Key,
		"session", fact.ActorSession, "status", setBack)
	if err := e.notice(ctx, tx, told, record.Notice{Kind: "close-waits", Role: claim.RoleArchitect, Reason: set + closes}); err != nil {
		return err
	}
	// The copy in hand of a held child judges nothing (judgeCloseNoting): one the move stood in
	// verifying queued the read of its checks at its entry (waitEntered).
	return e.judgeClose(ctx, tx, *issue)
}

// stoppedMergeVerifies stands issue, a child held with its task stopped whose current generation's
// work merged (closesByChecks), in verifying at that merge, on its owning architect's done. The
// done names no task, so the merge is the merged pull request of the issue's one task that merges,
// the one that task's run names (record.Store.MergeRunPullRequestRow with no task, which reads none
// where several tasks of the plan merge, so such a child stays held), as the boot's sweep reads it
// (sweepMerged), and takeMerge's explicit take makes the move with that task's walk set at its
// line's merge, wherever its stop left it, through the writer of the issue-final take (takeCarried),
// and keeps the mark of the merge that task took (record.TakenMergeSource). So the task is done
// at its merge, and the child waits in verifying with its stored wait written and a read of its
// checks queued, as after a merge in merging, a lingering tree's member included, and the judge
// (judgeClose) closes it there at once only where its close waits for nothing. Every other task of
// its plan must be done, left, or stand as merged (inputDone) already, since the child stands where
// its tasks put it. A child that awaits its merge never comes here: the workflow core takes its merge
// (Engine.TakeMerge). The move's status write, testing, observes the done Dispatch shows, so it is
// the done's set-back (architectsDoneSetBack).
//
// A child on a next change (record.OnNextChange) moves the same way once the change merged a pull
// request of its own, and the take ends the change at it, marking merged the reasons it carries
// (changeMerged), as a next change's merge in merging does. The clear that started the change
// deleted every pull request row that was not open (record.Store.ClearChangeGeneration), but the
// merge the change follows can come back after it (followedMerge): that row, like none, is no merge
// of the change, so the child stays held.
//
// It answers the child's record as the move left it once the child stands in verifying, or done
// where the judge closed it there, and otherwise why it stays held: its next change has merged no
// pull request of its own, the record holds no merged pull request of that task, another task of
// its plan is neither done nor stands as merged (inputDone), this process's boot has still to take
// the links of the running issues (awaitsBoot), or a pull request of its set holds its close
// (takeMerge tells the architect of each). All but the last write nothing.
func (e *Engine) stoppedMergeVerifies(ctx context.Context, tx pgx.Tx, issue record.Issue) (*record.Issue, string, error) {
	pr, err := e.store.MergeRunPullRequestRow(ctx, tx, issue.Key, "")
	if err != nil {
		return nil, "", err
	}
	if record.OnNextChange(issue) && (!record.IssueMerged(pr) || e.followedMerge(issue, pr)) {
		return nil, "its next change has merged no pull request of its own", nil
	}
	if !record.IssueMerged(pr) {
		return nil, "the record holds no merged pull request of the task of its plan that merges", nil
	}
	s, err := pullRequestScope(ctx, e.store, tx, issue, *pr)
	if err != nil {
		return nil, "", err
	}
	if s.plan != nil {
		var open []string
		for _, task := range s.plan.Tasks {
			if task.Task == s.walk.Task || task.State == record.TaskLeft {
				continue
			}
			done, err := e.inputDone(ctx, tx, issue, s.plan, task)
			if err != nil {
				return nil, "", err
			}
			if !done {
				open = append(open, task.Task)
			}
		}
		if len(open) > 0 {
			return nil, fmt.Sprintf("its plan holds tasks that are not done: %s", strings.Join(open, ", ")), nil
		}
	}
	merge, ok := s.walk.PlaceOf(phase.Merging)
	if !ok {
		return nil, "", fmt.Errorf("stand %s in verifying at the merge of %s: its task %s walks no merge", issue.Key, prName(pr.Repo, pr.Number), s.walk.Task)
	}
	waits, err := e.awaitsBoot(ctx, tx)
	if err != nil {
		return nil, "", err
	}
	if waits {
		return nil, "this daemon's boot has still to take the links of the running issues", nil
	}
	// The copy shows the status Dispatch shows, the done its architect wrote, where the record keeps
	// its own (keepStatus), so the status write of the move observes that done and lands over it.
	s.walk.Place, s.issue.Status = merge, issue.DispatchStatus
	holds, err := e.takeMerge(ctx, tx, s, pr)
	if err != nil {
		return nil, "", err
	}
	if len(holds) > 0 {
		return nil, "pull requests of its set hold its close", nil
	}
	moved, err := e.store.Issue(ctx, tx, issue.Key)
	if err != nil {
		return nil, "", err
	}
	if moved == nil || moved.Phase != phase.Verifying && moved.Phase != phase.Done {
		return nil, "", fmt.Errorf("stand %s in verifying at the merge of %s: the take of the merge left it elsewhere", issue.Key, prName(pr.Repo, pr.Number))
	}
	e.logOnCommit(ctx, "workflow: the owning architect's done stands a merged child held with its task stopped in verifying", "issue", issue.Key,
		"tree", issue.Tree, "pullRequest", prName(pr.Repo, pr.Number), "heldFrom", issue.Hold.From)
	return moved, "", nil
}

// verificationChanged is a version or an approval of an issue's document (intake.DispatchArtifact)
// where that document is the Verification document the issue's newest read names
// (dispatch.IssueResults.VerificationArtifactID), or, where that read failed and so names none, the
// one the stored wait keeps (keepVerification), and its checks are judged (checksJudged): it
// waits in verifying or works its open next change. A new version can reword, add or drop a
// check, and an approval can approve a rewording, so the checks are read again (D9, D15). On an
// open change that read is what can resolve a check's reason the change carries, since the change
// ends with no pull request only at a fresh read (changeUnresolved), which closeChecksRead takes to
// judgeOpenChange. An issue at done gets no read (worksOpenChange). A version of close-wait.md, or
// of any other document, judges nothing.
func (e *Engine) verificationChanged(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact) error {
	if fact.Kind != intake.DispatchArtifactVersion && fact.Kind != intake.DispatchArtifactApproved {
		return nil
	}
	issue, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil || issue == nil || !checksJudged(*issue) {
		return err
	}
	read, err := e.store.NewestCheckRead(ctx, tx, issue.Key)
	if err != nil || read == nil {
		return err
	}
	named := answeredVerification(read)
	if len(read.Answer) == 0 {
		stored, err := storedWaitOf(*issue)
		if err != nil {
			return err
		}
		named = stored.VerificationArtifactID
	}
	if named == "" || named != fact.ArtifactID {
		return nil
	}
	return e.askCloseRead(ctx, tx, *issue)
}
