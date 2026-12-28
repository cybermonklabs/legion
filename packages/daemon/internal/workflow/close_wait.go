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

type closeView struct {
	facts       record.CloseFacts
	wait        record.CloseWait
	answer      *record.CheckReadAnswer
	priorChecks []record.WaitCheck
	assessed    []record.ProductionCheck
	members     []record.Issue
	holds       []heldLink
}

func (e *Engine) closeWait(ctx context.Context, tx pgx.Tx, issue record.Issue) (closeView, error) {
	stored, err := storedWaitOf(issue)
	if err != nil {
		return closeView{}, err
	}
	return e.closeWaitFrom(ctx, tx, issue, stored)
}

func (e *Engine) closeWaitFrom(ctx context.Context, tx pgx.Tx, issue record.Issue, stored record.StoredWait) (closeView, error) {
	members, err := e.treeMembers(ctx, tx, issue)
	if err != nil {
		return closeView{}, err
	}
	read, err := e.store.NewestCheckRead(ctx, tx, issue.Key)
	if err != nil {
		return closeView{}, err
	}
	checks, err := e.store.ProductionChecksOf(ctx, tx, issue.Key, issue.Generation)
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
		Repo: issue.Repo, Merge: issue.Merge,
		Entered: stored.Entered, EnteredGeneration: stored.EnteredGeneration, Beneath: record.OpenBeneath(issue, members), PullRequests: held,
		Read: read, Generation: issue.Generation, Production: checks, ProductionOn: e.checkRole() != "",
		Defects: defects, OpenChange: record.OnNextChange(issue),
		NextChangeFollows: issue.NextChangeFollows, NextChangeFollowsRepo: issue.NextChangeFollowsRepo, Told: stored.UnlistedTold,
	}
	view := closeView{facts: facts, assessed: assessedOf(issue, checks), members: members, holds: holds, priorChecks: readTermsOf(stored).Checks}
	if read != nil && read.Failure == "" {
		if answer, ok := record.DecodeCheckAnswer(read.Answer); ok {
			view.answer = &answer
			err := view.facts.ReadCheckRepositories(ctx, e.store, tx, issue.Key, answer.Results.Checks, answer.ApprovedCheckBlocks())
			if err != nil {
				return closeView{}, err
			}
			if view.facts.OpenChildren, err = e.openChildren(ctx, tx, answer.Children, members); err != nil {
				return closeView{}, err
			}
			if view.facts.ReadCounts() {
				if len(answer.Unmerged) > 0 {
					view.facts.Unmerged = answer.Unmerged
				}
				// A head an open pull request of the issue still holds is pending, not absent: the
				// read classified it as neither, so it holds the close until a read classifies it.
				if len(answer.InFlight) > 0 {
					view.facts.InFlight = answer.InFlight
				}
			}
		}
	}
	view.wait = record.CloseWaitOf(view.facts)
	return view, nil
}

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

func putStoredWait(issue *record.Issue, stored record.StoredWait) error {
	encoded, err := json.Marshal(stored)
	if err != nil {
		return fmt.Errorf("store the wait of %s: %w", issue.Key, err)
	}
	issue.CloseWait = encoded
	return nil
}

func (e *Engine) waitOf(issue record.Issue, view closeView, old record.StoredWait, now time.Time) record.StoredWait {
	wait := view.wait
	stored := record.StoredWait{Entered: old.Entered, EnteredGeneration: old.EnteredGeneration, UnlistedTold: wait.Told, Ended: old.Ended,
		Withdrawn: slices.Clone(old.Withdrawn)}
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
	if wait.Production != "" {
		oldHolds := old.ProductionHolds()
		for _, check := range view.assessed {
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
			item := record.WaitProduction{State: wait.Production, Generation: issue.Generation, MergeSHA: issue.Merge.SHA, Since: now}
			if was := old.Production; was != nil && sameProductionHold(*was, item) {
				item.Since = was.Since
			}
			stored.Production = &item
		} else {
			stored.Production = &stored.ProductionChecks[0]
		}
	}
	for _, pending := range wait.InFlight {
		item := record.WaitHead{Task: pending.Task, Head: pending.Head, Since: now}
		for _, was := range old.InFlight {
			if was.Head == item.Head {
				item.Since = was.Since
			}
		}
		stored.InFlight = append(stored.InFlight, item)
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
		if wait.Unread && len(stored.Checks) == 0 && !view.facts.ReadCounts() {
			for _, check := range prior.Checks {
				if slices.ContainsFunc(change.Reasons, func(reason record.WaitReason) bool {
					return reason.Kind == record.DefectKindCheck && reason.Check == check.ID
				}) {
					stored.Checks = append(stored.Checks, check)
				}
			}
		}
	}
	if wait.Unread && !keeps {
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
		stored.Unapproved = waitCheckList(record.UnapprovedChecks(view.answer.Approval), prior.Unapproved, now)
	}
	if len(wait.Unlisted) > 0 {
		stored.Unlisted = waitCheckList(wait.Unlisted, prior.Unlisted, now)
	}
	if keeps {
		stored.Checks = slices.Clone(stored.Failed.Checks)
		stored.OpenChildren = slices.Clone(stored.Failed.OpenChildren)
		stored.Unapproved = stored.Failed.Unapproved
		stored.Unlisted = stored.Failed.Unlisted
		stored.Unread = stored.Failed.Unread
		stored.InFlight = slices.Clone(stored.Failed.InFlight)
	}
	return stored
}

func waitCheckList(ids []string, previous *record.WaitUnapproved, now time.Time) *record.WaitUnapproved {
	if previous != nil && slices.Equal(previous.Checks, ids) {
		now = previous.Since
	}
	return &record.WaitUnapproved{Checks: ids, Since: now}
}

func failedRead(view closeView, old record.StoredWait) (*record.WaitFailed, bool) {
	read := view.facts.Read
	if read == nil || read.Failure == "" || !read.ReadAt.After(view.facts.Entered) || !old.Entered.Equal(view.facts.Entered) || old.Failed == nil {
		return nil, false
	}
	return old.Failed, old.Failed.Counted && old.Failed.ReadAt.Equal(read.ReadAt)
}

func readTermsOf(old record.StoredWait) record.WaitFailed {
	if old.Failed != nil {
		return *old.Failed
	}
	return record.WaitFailed{Checks: old.Checks, OpenChildren: old.OpenChildren, Unapproved: old.Unapproved, Unlisted: old.Unlisted, Unread: old.Unread,
		InFlight: old.InFlight}
}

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

func waitReason(defect record.Defect) record.WaitReason {
	return record.WaitReason{ID: defect.ID, Kind: defect.Kind, Text: defect.Text, Check: defect.Check, Role: defect.Role, Head: defect.Head,
		Since: defect.ReportedAt}
}

const (
	noReadCause        = "no read of the checks"
	undecodedReadCause = "the read's answer does not decode"
)

func readFailedCause(failure string) string { return "the read failed: " + failure }

func unreadCause(issue record.Issue, view closeView) string {
	read, facts := view.facts.Read, view.facts
	switch {
	case read == nil:
		return noReadCause + " since the merge"
	case read.Failure != "":
		return readFailedCause(read.Failure)
	case facts.Entered.IsZero() || facts.EnteredGeneration != facts.Generation:
		return fmt.Sprintf("no entry into generation %d is stamped yet", facts.Generation)
	case read.Generation != facts.Generation:
		return fmt.Sprintf("the read is of generation %d, not of generation %d", read.Generation, facts.Generation)
	case !read.ReadAt.After(facts.Entered):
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

func worksOpenChange(issue record.Issue) bool {
	return record.OnNextChange(issue) && issue.Phase != phase.Done
}

func checksJudged(issue record.Issue) bool {
	return issue.Phase == phase.Verifying && InWorkflow(issue) || worksOpenChange(issue)
}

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

func (e *Engine) askCloseRead(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	return e.askCloseReadAt(ctx, tx, issue, e.now())
}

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

const ReadAgainMost = time.Hour

func closeReadAgain(now time.Time, unreadSince time.Time) time.Time {
	wait := min(max(now.Sub(unreadSince), time.Minute), ReadAgainMost)
	return now.Add(wait)
}

func (e *Engine) enterVerifying(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, place record.TaskPlace, handoff record.PhaseRow, pr *record.PullRequest) error {
	if err := e.endSlotBinding(ctx, tx, &s.issue); err != nil {
		return err
	}
	now := e.now()
	ended, err := e.mergedEntry(ctx, tx, &s, pr, now)
	if err != nil {
		return err
	}
	if _, _, err := e.arrive(ctx, tx, &s, trigger, phase.Verifying, place, handoff, pr, ""); err != nil {
		return err
	}
	issue, view, err := e.storeEnteredWait(ctx, tx, &s, ended, now)
	if err != nil {
		return err
	}
	if err := e.clearForwardReads(ctx, tx, issue.Key, nil); err != nil {
		return err
	}
	return e.waitEntered(ctx, tx, issue, view, pr)
}

func (e *Engine) storeEnteredWait(ctx context.Context, tx pgx.Tx, s *TaskScope, ended *record.WaitChangeEnd, now time.Time) (record.Issue, closeView, error) {
	entering, err := enteredAt(s.issue, now)
	if err != nil {
		return record.Issue{}, closeView{}, err
	}
	view, err := e.closeWaitFrom(ctx, tx, s.issue, entering)
	if err != nil {
		return record.Issue{}, closeView{}, err
	}
	if err := e.enterWait(&s.issue, view, ended, now); err != nil {
		return record.Issue{}, closeView{}, err
	}
	issue, err := e.putScope(ctx, tx, s)
	return issue, view, err
}

func enteredAt(issue record.Issue, now time.Time) (record.StoredWait, error) {
	stored, err := storedWaitOf(issue)
	stored.Entered, stored.EnteredGeneration = now, issue.Generation
	return stored, err
}

func (e *Engine) EnterCarriedVerification(ctx context.Context, tx pgx.Tx, issue *record.Issue) error {
	if issue.Phase != phase.Verifying {
		return nil
	}
	now := e.now()
	wait, err := enteredAt(*issue, now)
	if err != nil {
		return err
	}
	wait.Failed = nil
	if err := putStoredWait(issue, wait); err != nil {
		return err
	}
	return e.askCloseReadAt(ctx, tx, *issue, now)
}

func (e *Engine) enterWait(issue *record.Issue, view closeView, ended *record.WaitChangeEnd, now time.Time) error {
	old, err := storedWaitOf(*issue)
	if err != nil {
		return err
	}
	stored := e.waitOf(*issue, view, old, now)
	stored.Entered, stored.EnteredGeneration, stored.Ended = view.facts.Entered, view.facts.EnteredGeneration, ended
	if err := putStoredWait(issue, stored); err != nil {
		return err
	}
	if issue.CloseWaitSince == nil && !issue.Merge.MergedAt.IsZero() {
		since := issue.Merge.MergedAt.UTC()
		issue.CloseWaitSince = &since
	}
	return nil
}

func (e *Engine) waitEntered(ctx context.Context, tx pgx.Tx, issue record.Issue, view closeView, pr *record.PullRequest) error {
	if err := e.publishWait(ctx, tx, issue); err != nil {
		return err
	}
	if err := e.askCloseRead(ctx, tx, issue); err != nil {
		return err
	}
	triggeringMerge := ""
	if pr != nil && (pr.Number != issue.Merge.Number || !e.sameRepository(pr.Repo, issue.Merge.Repo)) {
		triggeringMerge = prName(pr.Repo, pr.Number)
	}
	e.logOnCommit(ctx, "workflow: a merged issue waits in verifying for the checks of its goal", "issue", issue.Key, "tree", issue.Tree,
		"pullRequest", prName(issue.Merge.Repo, issue.Merge.Number), "applied", triggeringMerge, "beneath", view.wait.Beneath)
	return nil
}

func bulleted(items []string) string {
	var text strings.Builder
	for _, item := range items {
		text.WriteString("\n- " + item)
	}
	return text.String()
}

func (e *Engine) closeChecksRead(ctx context.Context, tx pgx.Tx, fact intake.CloseChecksRead) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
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
	keepsFailure := read.Failure != "" && checksJudged(*issue)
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
	if answer != nil && len(answer.HeldLiveHeads) > 0 {
		stored, err := storedWaitOf(*issue)
		if err != nil {
			return intake.Result{}, err
		}
		if readCounted(&read, stored, issue.Generation) {
			if err := e.store.ProveUnmergedHeads(ctx, tx, issue.Key, answer.HeldLiveHeads, read.ReadAt); err != nil {
				return intake.Result{}, err
			}
		}
	}
	if keepsFailure {
		if err := e.keepFailedRead(ctx, tx, issue, replaced, read.ReadAt); err != nil {
			return intake.Result{}, err
		}
		if err := e.keepVerification(ctx, tx, issue, fact.VerificationArtifactID, replaced); err != nil {
			return intake.Result{}, err
		}
	}
	if issue.Phase != phase.Verifying {
		if record.OnNextChange(*issue) {
			return intake.Result{}, e.judgeOpenChange(ctx, tx, *issue, nil, false)
		}
		return intake.Result{}, nil
	}
	if !InWorkflow(*issue) {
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
	failed.Counted = readCounted(replaced, stored, issue.Generation)
	if !failed.Counted && len(failed.Checks) == 0 && len(failed.OpenChildren) == 0 && failed.Unapproved == nil && failed.Unlisted == nil {
		return nil
	}
	stored.Failed = &failed
	if err := putStoredWait(issue, stored); err != nil {
		return err
	}
	return e.WriteIssue(ctx, tx, *issue)
}

func readCounted(read *record.CheckRead, stored record.StoredWait, generation uint64) bool {
	return record.CloseFacts{Entered: stored.Entered, EnteredGeneration: stored.EnteredGeneration, Generation: generation, Read: read}.ReadCounts()
}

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
	return e.openChecksInVerifying(ctx, tx, issue, view.assessed)
}

func (e *Engine) openChecksInVerifying(ctx context.Context, tx pgx.Tx, issue record.Issue, checks []record.ProductionCheck) error {
	runs, _, err := e.mergesOfRun(ctx, tx, issue, "the opening in verifying")
	if err != nil {
		return err
	}
	merges := []record.Merge{issue.Merge}
	for _, pr := range runs {
		if pr.Number != issue.Merge.Number || !e.sameRepository(pr.Repo, issue.Merge.Repo) {
			merges = append(merges, e.mergeOf(issue, *pr))
		}
	}
	merges = slices.DeleteFunc(merges, func(merge record.Merge) bool {
		return slices.ContainsFunc(checks, func(check record.ProductionCheck) bool { return e.checkStands(issue, check, merge) })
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
	for _, merge := range merges {
		if err := e.openCheck(ctx, tx, issue, merge, lingers); err != nil {
			return err
		}
	}
	return nil
}

func checkHeldBack(wait record.CloseWait) bool {
	return len(wait.Beneath) > 0 || len(wait.PullRequests) > 0
}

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
	parked := record.VerificationParked(issue)
	reopens := func(c record.ProductionCheck) bool {
		return !c.Open() && c.Outcome == record.CheckNotRun && fact.Seq > c.RelookSeq
	}
	owedAtResume := func(c record.ProductionCheck) bool {
		return parked && c.Open() && c.Last && !c.LookOpen && fact.Seq > c.RelookSeq
	}
	if !slices.ContainsFunc(candidates, func(c record.ProductionCheck) bool { return reopens(c) || owedAtResume(c) }) {
		return nil
	}
	blocks, err := e.newestReadChecks(ctx, tx, issue.Key)
	if err != nil || !slices.ContainsFunc(blocks, func(block dispatch.CheckBlock) bool {
		return block.BlockID == fact.Check && block.PassStands.Answer != dispatch.PassStandsYes
	}) {
		return err
	}
	for _, check := range candidates {
		reopened := reopens(check)
		detail := fact.Check + ", recorded after the check closed as not run"
		switch {
		case reopened:
			check.ClosedAt, check.Outcome = nil, ""
		case owedAtResume(check):
			detail = fact.Check + ", recorded while the issue was parked, after the check's last look ended"
		default:
			continue
		}
		check.RelookSeq = fact.Seq
		if parked {
			now := e.now()
			check.LastWakeKind, check.LastWakeDetail, check.LastWakeAt = wakeResult, detail, &now
			e.logOnCommit(ctx, "workflow: a result while its issue is parked names the production check's last look, which starts when the issue resumes",
				"issue", issue.Key, "status", issue.Status, "mergeCommit", check.MergeSHA, "check", fact.Check, "result", fact.ResultID, "seq", fact.Seq,
				"reopened", reopened)
			if err := e.store.PutProductionCheck(ctx, tx, check); err != nil {
				return err
			}
			continue
		}
		e.logOnCommit(ctx, "workflow: a result after the production check closed as not run opens one more look", "issue", issue.Key,
			"mergeCommit", check.MergeSHA, "check", fact.Check, "result", fact.ResultID, "seq", fact.Seq)
		if err := e.startLook(ctx, tx, issue, &check, wakeResult, detail, true); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) reassessAfterResult(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchResultChanged) error {
	if fact.Verdict == "" || fact.Check == "" || issue.Generation == 0 || e.checkRole() == "" {
		return nil
	}
	checks, err := e.store.ProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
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
		return e.openCheckWithSeq(ctx, tx, issue, issue.Merge, false, fact.Seq, wakeResult,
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

func (e *Engine) assessedChecksOf(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]record.ProductionCheck, error) {
	checks, err := e.store.ProductionChecksOf(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(checks, func(c record.ProductionCheck) bool { return c.ReplacedAssessment(issue) }), nil
}

func assessedOf(issue record.Issue, checks []record.ProductionCheck) []record.ProductionCheck {
	for at, check := range checks {
		if check.ReplacedAssessment(issue) {
			out := append(make([]record.ProductionCheck, 0, len(checks)-1), checks[:at]...)
			for _, later := range checks[at+1:] {
				if !later.ReplacedAssessment(issue) {
					out = append(out, later)
				}
			}
			return out
		}
	}
	return checks
}

func sameProductionHold(was, item record.WaitProduction) bool {
	return was.State == item.State && was.Generation == item.Generation && was.MergeSHA == item.MergeSHA &&
		(was.OpenedAt == nil || (item.OpenedAt != nil && was.OpenedAt.Equal(*item.OpenedAt)))
}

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

func (e *Engine) judgeClose(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	return e.judgeCloseNoting(ctx, tx, issue, nil)
}

func (e *Engine) judgeCloseNoting(ctx context.Context, tx pgx.Tx, issue record.Issue, withdrawn []record.WaitWithdrawal) error {
	if issue.Phase != phase.Verifying || !InWorkflow(issue) {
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
	if err := e.tellOverduePostMergeCheck(ctx, tx, issue, view); err != nil {
		return err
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

func (e *Engine) tellOverduePostMergeCheck(ctx context.Context, tx pgx.Tx, issue record.Issue, view closeView) error {
	if view.answer == nil || !view.facts.ReadIsCurrent() || !strings.EqualFold(issue.Project, e.cfg.Project) {
		return nil
	}
	checks, priorChecks := view.answer.Results.Checks, view.priorChecks
	if view.answer.ApprovedResults != nil {
		checks, priorChecks = view.answer.ApprovedCheckBlocks(), nil
	}
	type mergeID struct {
		repo, sha string
		number    int
	}
	type mergeChecks struct {
		id     mergeID
		merge  record.Merge
		checks []record.CheckWait
	}
	var overdue []mergeChecks
	for _, check := range checks {
		if check.ApprovedVerificationVersion < 1 || check.When != dispatch.CheckAfterMerge && check.When != dispatch.CheckDefaultBranch {
			continue
		}
		merge, known := view.facts.CheckMerge(check)
		if !known || !merge.Merged() || merge.MergedAt.IsZero() || view.facts.Read.ReadAt.Before(merge.MergedAt.Add(24*time.Hour)) {
			continue
		}
		wait, fresh := view.facts.CheckAtNewestMerge(check, *view.answer)
		if !fresh {
			continue
		}
		switch wait.State {
		case record.CheckStateNoResult, record.CheckStateFail:
		case record.CheckStateUnknown:
			if wait.Reason != dispatch.PassStandsReasonPassAndFail {
				continue
			}
		default:
			continue
		}
		id := mergeID{repo: strings.ToLower(merge.Repo), sha: strings.ToLower(merge.SHA), number: merge.Number}
		at := slices.IndexFunc(overdue, func(group mergeChecks) bool { return group.id == id })
		if at < 0 {
			at = len(overdue)
			overdue = append(overdue, mergeChecks{id: id, merge: merge})
		}
		overdue[at].checks = append(overdue[at].checks, wait)
	}
	if len(overdue) == 0 {
		return nil
	}
	for _, group := range overdue {
		merge := group.merge
		source, eventID := record.OverdueCheckReceipt(issue.Project, issue.Key, merge)
		fresh, err := e.store.MarkProcessed(ctx, tx, source, eventID)
		if err != nil {
			return err
		}
		if !fresh {
			continue
		}
		var reason strings.Builder
		fmt.Fprintf(&reason, "Agreed checks of %s still have no pass 24 hours after the merge of %s.", issue.Key, prName(merge.Repo, merge.Number))
		for _, check := range group.checks {
			since := view.facts.Read.ReadAt
			for _, prior := range priorChecks {
				if prior.ID == check.Check && prior.Answer == check.Answer && prior.Reason == check.Reason &&
					!prior.Since.Before(merge.MergedAt) && prior.Since.Before(since) {
					since = prior.Since
				}
			}
			fmt.Fprintf(&reason, "\n- %s: %s (%s), since %s.", check.Check, check.Answer, check.Reason, since.UTC().Format(time.RFC3339))
		}
		reason.WriteString("\nRead their results in Dispatch.")
		if err := e.notice(ctx, tx, issue.Key, record.Notice{
			Kind: record.PostMergeCheckOverdueNotice, Role: claim.RoleArchitect, Reason: reason.String(),
		}); err != nil {
			return err
		}
	}
	return nil
}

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
		if check.Answer == dispatch.PassStandsUnknown && (check.Reason == dispatch.PassStandsReasonNotPlaced || dispatch.ReadsAsReadFailed(check.Reason)) {
			take(check.Since)
		}
	}
	return since, found
}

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
		switch {
		case check.Answer == dispatch.PassStandsNo && check.Reason == dispatch.PassStandsReasonFail && !stood(check):
			if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "check-failed", Role: claim.RoleArchitect,
				Reason: checkFailedReason(issue, check.ID, wait)}); err != nil {
				return err
			}
		case check.Answer == dispatch.PassStandsUnknown && check.Reason == dispatch.PassStandsReasonPassAndFail && !stood(check):
			if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "check-unknown", Role: claim.RoleArchitect,
				Reason: fmt.Sprintf("Check %s of %s has a pass and a fail at one commit. Dispatch counts no pass of it, and no later pass at that commit ends it.", check.ID, issue.Key)}); err != nil {
				return err
			}
		}
	}
	if len(wait.Tell) > 0 {
		if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "close-waits", Role: claim.RoleArchitect, Reason: fmt.Sprintf(
			"Dispatch's answer for %s lists no check of these checks of the approved Verification document, so its close waits for them:%s\nHave Dispatch read each check block, or have a person approve a version without it.",
			issue.Key, bulleted(wait.Tell))}); err != nil {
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

func checkFailedReason(issue record.Issue, check string, wait record.CloseWait) string {
	for _, failed := range wait.Checks {
		if failed.Check == check && failed.Result != "" {
			return fmt.Sprintf("Dispatch computes check %s of %s as failed after its merge. Its deciding result is %s, at commit %s.",
				check, issue.Key, failed.Result, failed.Commit)
		}
	}
	return fmt.Sprintf("Dispatch computes check %s of %s as failed after its merge. Read its deciding result with dispatch results %s.", check, issue.Key, issue.Key)
}

func (e *Engine) closeOnChecks(ctx context.Context, tx pgx.Tx, issue record.Issue, view closeView, withdrawn []record.WaitWithdrawal) error {
	now := e.now()
	s, err := e.mergingScope(ctx, tx, issue)
	if err != nil {
		return err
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
	_, written, err := e.arrive(ctx, tx, &s, TriggerChecksPassed, row.To, s.walk.Place, record.PhaseRow{}, nil, "")
	if err != nil {
		return err
	}
	return e.leave(ctx, tx, written, "done", "Legion (the checks of its goal passed)")
}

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
	if err := e.store.EndFlowRun(ctx, tx, issue, e.now(), status); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a lingering tree's member closed on its checks", "issue", issue.Key, "tree", issue.Tree, "status", issue.Status)
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		return nil
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "child-closed", Role: claim.RoleArchitect, Reason: fmt.Sprintf("%s is done", issue.Key)})
}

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
			if err := e.judgeOpenChange(ctx, tx, *issue, nil, false); err != nil {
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

func (e *Engine) tellEachStanding(ctx context.Context, tx pgx.Tx, issues []record.Issue) error {
	now := e.now()
	for _, live := range issues {
		if live.Phase != phase.Verifying || !InWorkflow(live) {
			continue
		}
		issue, err := e.store.Issue(ctx, tx, live.Key)
		if err != nil {
			return err
		}
		if issue == nil || issue.Phase != phase.Verifying || !InWorkflow(*issue) {
			continue
		}
		if told := issue.StandingToldAt; told != nil && told.UTC().Format(time.DateOnly) == now.UTC().Format(time.DateOnly) {
			continue
		}
		stored, err := storedWaitOf(*issue)
		if err != nil {
			return err
		}
		terms := architectStandingTerms(stored)
		if len(terms) == 0 {
			continue
		}
		view, err := e.closeWaitFrom(ctx, tx, *issue, stored)
		if err != nil {
			return err
		}
		if view.wait.Done() {
			continue
		}
		if len(stored.Defects) > 0 {
			lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
			if err != nil {
				return err
			}
			if lingers {
				terms = append(terms, fmt.Sprintf("The tree of %s does not run while its root lingers, so no next change starts.", issue.Key))
			}
		}
		if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.CloseWaitStandingNotice, Role: claim.RoleArchitect,
			Reason: fmt.Sprintf("%s still waits in verifying for its close. Other terms that hold it:", issue.Key) + bulleted(terms) + "\nRead the whole wait in close-wait.md."}); err != nil {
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

func architectStandingTerms(stored record.StoredWait) []string {
	since := func(at time.Time) string { return at.UTC().Format(time.RFC3339) }
	var terms []string
	if unread := stored.Unread; unread != nil {
		terms = append(terms, fmt.Sprintf("Its checks are unread since %s: %s.", since(unread.Since), unread.Cause))
	}
	if unapproved := stored.Unapproved; unapproved != nil {
		terms = append(terms, fmt.Sprintf("Since %s these checks changed without a person's approval: %s.", since(unapproved.Since), strings.Join(unapproved.Checks, ", ")))
	}
	if unlisted := stored.Unlisted; unlisted != nil {
		terms = append(terms, fmt.Sprintf("Since %s Dispatch's answer lists no check of these approved checks: %s.", since(unlisted.Since), strings.Join(unlisted.Checks, ", ")))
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
	for _, pending := range stored.InFlight {
		task := ""
		if pending.Task != "" {
			task = " of task " + pending.Task
		}
		terms = append(terms, fmt.Sprintf("An open pull request of it holds head %s%s, which no merge holds yet, since %s: a read classifies it once that pull request merges or closes.",
			pending.Head, task, since(pending.Since)))
	}
	if len(stored.Checks) == 0 {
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
	}
	for _, defect := range stored.Defects {
		terms = append(terms, fmt.Sprintf("Reason %d waits since %s: %s.", defect.ID, since(defect.Since), defect.Text))
	}
	return terms
}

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
	for _, pending := range stored.InFlight {
		items = append(items, fmt.Sprintf("head %s, which its open pull request still holds", pending.Head))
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
	if stored.Unlisted != nil {
		items = append(items, "Dispatch's answer for the approved checks "+strings.Join(stored.Unlisted.Checks, ", "))
	}
	return items
}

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

func leftOpen(left []record.Defect) (string, []int64) {
	var lines strings.Builder
	ids := make([]int64, 0, len(left))
	for _, request := range left {
		lines.WriteString("\n" + requestLeftOpen(request))
		ids = append(ids, request.ID)
	}
	return lines.String(), ids
}

func requestLeftOpen(request record.Defect) string {
	if request.Person == "" {
		return fmt.Sprintf("Request %d stays open: only a person, not a session, ends it with no pull request, by setting %s to icebox, then to done.",
			request.ID, request.Issue)
	}
	return fmt.Sprintf("Request %d stays open: only %s, who asked for it, ends it with no pull request, by setting %s to icebox, then to done.",
		request.ID, request.Person, request.Issue)
}

func (e *Engine) closesByChecks(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		return false, nil
	}
	return e.mergedThisGeneration(ctx, tx, issue)
}

func (e *Engine) mergedThisGeneration(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	if issue.Phase == phase.Verifying || record.OnNextChange(issue) {
		return true, nil
	}
	return e.ownPullRequestMergedInRun(ctx, tx, issue)
}

func (e *Engine) ownPullRequestMergedInRun(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	row, err := e.store.MergePullRequestRow(ctx, tx, issue.Key)
	if err != nil || !record.IssueMerged(row) {
		return false, err
	}
	run, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return false, err
	}
	if ownMergeOfRun(row, issue, run) {
		return true, nil
	}
	return e.heldSnapshotMerge(ctx, issue, e.snapshotRow(issue, row, nil), "the close of the issue") != nil, nil
}

func (e *Engine) setBackAndJudge(ctx context.Context, tx pgx.Tx, key string, fact intake.DispatchIssue) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	writer, held := "", false
	if fact.ActorSession != "" {
		if writer, held, err = e.store.ArchitectIssueOfSession(ctx, tx, issue.Tree, fact.ActorSession); err != nil {
			return err
		}
	}
	told, set := issue.Key, fmt.Sprintf("Session %s set %s to %s, and the daemon set it back.", fact.ActorSession, issue.Key, fact.Status)
	switch {
	case held:
		told, set = writer, fmt.Sprintf("The daemon set your %s on %s back.", fact.Status, issue.Key)
	case fact.ActorSession == "":
		set = fmt.Sprintf("The controller set %s to %s, and the daemon set it back.", issue.Key, fact.Status)
	}
	setBack, closes := issue.Status, " Its pull request merged, so its checks or a person close it. Read what its close waits for in close-wait.md."
	if fact.Status == record.DoneStatus && record.HeldFor(*issue, record.HoldTaskStopped) && !awaitsMerge(*issue) {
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
	e.logOnCommit(ctx, "workflow: the daemon re-asserts its status over a status out of the workflow on an issue whose close waits", "issue", issue.Key,
		"session", fact.ActorSession, "requester", fact.Requester, "wrote", fact.Status, "status", setBack)
	if err := e.notice(ctx, tx, told, record.Notice{Kind: "close-waits", Role: claim.RoleArchitect, Reason: set + closes}); err != nil {
		return err
	}
	return e.judgeClose(ctx, tx, *issue)
}

func (e *Engine) stoppedMergeVerifies(ctx context.Context, tx pgx.Tx, issue record.Issue) (*record.Issue, string, error) {
	pr, err := e.store.MergeRunPullRequestRow(ctx, tx, issue.Key)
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
	s.walk.Place, s.issue.Status = merge, issue.DispatchStatus
	holds, err := e.takeMerge(ctx, tx, s, pr, nil)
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
	if moved == nil || moved.Phase != phase.Verifying {
		return nil, "", fmt.Errorf("stand %s in verifying at the merge of %s: the take of the merge left it elsewhere", issue.Key, prName(pr.Repo, pr.Number))
	}
	e.logOnCommit(ctx, "workflow: the owning architect's done stands a merged child held with its task stopped in verifying", "issue", issue.Key,
		"tree", issue.Tree, "pullRequest", prName(pr.Repo, pr.Number), "heldFrom", issue.Hold.From)
	return moved, "", nil
}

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
