package issuekit

import (
	"cmp"
	"context"

	"fmt"
	"iter"
	"maps"

	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	closeOutcomeAlreadyClosed = "already_closed"
)

type IssueCloseBlocker struct {
	Rule  string   `json:"rule" enum:"CLOSE_CHILD_OPEN,CLOSE_PULL_REQUEST_OPEN,CLOSE_DELIVERY_MISSING,CLOSE_CHECK_FAILED,CLOSE_CHECK_PENDING,CLOSE_DEFECT_OPEN,CLOSE_ASK_OPEN"`
	Keys  []string `json:"keys" nullable:"false"`
	Count int      `json:"count" minimum:"0"`
}

func (s *Server) judgeVerifiedClose(ctx context.Context, tx pgx.Tx, before model.Issue, c *core.IssueCloseRequest,
	read *verifiedCloseCheckRead, writer core.IssueWriter,
) (bool, error) {
	c.Cancelled = false
	held, found, err := c.Admit(ctx, tx, writer, before.Key, before.Project, before.Parent)
	if err != nil {
		return false, err
	}
	if found {
		if held.RefusedForChecks() {
			return s.judgeCheckRefusalAgain(ctx, tx, before, c, read, held)
		}
		c.Record = &held
		return true, nil
	}
	record := core.IssueCloseRecord{Issue: before.Key, RequestID: c.RequestID, ExpectedRevision: c.Expected, Actor: c.Actor,
		Revision: int64(before.LastSeq), RequestReason: c.Reason}
	switch {
	case c.AlreadyClosed(before):
		record.Outcome = closeOutcomeAlreadyClosed
	case c.Expected != record.Revision:
		record.Refuse(apicode.CloseRevisionStale, core.CloseRevisionStaleReason(before, c.Expected))
	default:
		blockers, err := s.VerifiedCloseBlockers(ctx, tx, before, read, c.Sees, c.Inclusions)
		if err != nil {
			return false, err
		}
		if len(blockers) == 0 {
			return false, nil
		}
		if c.Reason != "" && blockers[0].code != apicode.CloseChildOpen {
			c.Cancelled = true
			return false, nil
		}
		record.Refuse(blockers[0].code, blockers[0].reason)
		record.ReasonDetails = blockers[0].reasonDetails
	}
	details := record.ReasonDetails
	if details == nil {
		details = []core.CloseReasonDetail{}
	}
	if err := tx.QueryRow(ctx, `
		insert into issue_close_requests (issue_key, request_id, expected_revision, actor, outcome, code, reason, revision, children, request_reason)
		values ($1, $2, $3, jsonb_build_object('kind', $4::text, 'id', $5::text), $6, $7, $8, $9, $10, $11)
		returning answered_at
	`, record.Issue, record.RequestID, record.ExpectedRevision, record.Actor.Kind, record.Actor.ID, record.Outcome,
		record.Code, record.Reason, record.Revision, details, record.RequestReason).Scan(&record.AnsweredAt); err != nil {
		return false, fmt.Errorf("record close request %s of %s: %w", c.RequestID, before.Key, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("record close request %s of %s: %w", c.RequestID, before.Key, err)
	}
	c.Record = &record
	return true, nil
}

// judgeCheckRefusalAgain answers a repeat of a request that was refused for the issue's checks. When
// the issue is still open at the revision the request expected and nothing blocks the close now, it
// deletes the refusal and lets the close go ahead, and the close's own record replaces the refusal in
// the same transaction. Otherwise the first answer stands.
func (s *Server) judgeCheckRefusalAgain(ctx context.Context, tx pgx.Tx, before model.Issue, c *core.IssueCloseRequest,
	read *verifiedCloseCheckRead, held core.IssueCloseRecord,
) (bool, error) {
	if before.Status != "done" && c.Expected == int64(before.LastSeq) {
		blockers, err := s.VerifiedCloseBlockers(ctx, tx, before, read, c.Sees, c.Inclusions)
		if err != nil {
			return false, err
		}
		if len(blockers) == 0 {
			if _, err := tx.Exec(ctx, `delete from issue_close_requests where issue_key = $1 and request_id = $2`, before.Key, c.RequestID); err != nil {
				return false, fmt.Errorf("judge close request %s of %s again: %w", c.RequestID, before.Key, err)
			}
			return false, nil
		}
	}
	c.Record = &held
	return true, nil
}

type closeBlock struct {
	code          apicode.Code
	keys          []string
	reason        string
	reasonDetails []core.CloseReasonDetail
}

func (block closeBlock) Blocker() IssueCloseBlocker {
	keys := block.keys
	if keys == nil {
		keys = []string{}
	}
	return IssueCloseBlocker{Rule: block.code.Name(), Keys: keys, Count: len(keys)}
}

func closeBlockers(ctx context.Context, q pgx.Tx, before model.Issue, checks []displaymodel.CheckBlock, sees func(string) bool,
	inclusions map[workflowstore.MergeInclusion]bool,
) ([]closeBlock, error) {
	var blocks []closeBlock
	children, err := OpenChildren(ctx, q, before.Key)
	if err != nil {
		return nil, err
	}
	if len(children) > 0 {
		reason, named := core.CloseChildReason(before.Key, children, sees)
		blocks = append(blocks, closeBlock{code: apicode.CloseChildOpen, keys: named, reason: reason, reasonDetails: children})
	}
	workflow, err := workflowstore.ReadTaskWorkflowForClose(ctx, q, before.Key, inclusions)
	if err != nil {
		return nil, fmt.Errorf("read the delivery of %s: %w", before.Key, err)
	}
	var open, intermediate, unprotected []string
	var waitingForJoin []core.CloseDeliveryJoin
	var mergeRepositories []string
	protected := false
	for _, pull := range workflow.PullRequestsForClose() {
		name := fmt.Sprintf("%s#%d", pull.Repository, pull.Number)
		switch {
		case pull.State == "open":
			open = append(open, name)
		case workflow.DeliveryMerge(&pull) != "":
			protected = true
		case pull.State == "merged":
			intermediate = append(intermediate, name)
			if joiner := workflow.PendingJoiner(&pull); joiner != "" {
				waitingForJoin = append(waitingForJoin, core.CloseDeliveryJoin{Input: name, Pull: joiner})
			} else {
				unprotected = append(unprotected, name)
			}
			mergeRepositories = append(mergeRepositories, strings.ToLower(pull.Repository))
		}
	}
	if len(open) > 0 {
		blocks = append(blocks, closeBlock{code: apicode.ClosePullRequestOpen, keys: open,
			reason: fmt.Sprintf("%s stays open: its pull requests %s are still open.", before.Key, strings.Join(open, ", "))})
	}
	missing, deliveryReasons := undeliveredPlannedMerges(workflow)
	var deliveryBlock *closeBlock
	switch {
	case len(missing) > 0:
		deliveryBlock = &closeBlock{code: apicode.CloseDeliveryMissing, keys: missing,
			reason: fmt.Sprintf("%s stays open: %s", before.Key, strings.Join(deliveryReasons, " "))}
	case protected:
	case len(intermediate) > 0:
		deliveryBlock = &closeBlock{code: apicode.CloseDeliveryMissing, keys: intermediate,
			reason: fmt.Sprintf("%s stays open: delivery is pending.", before.Key)}
		if len(unprotected) > 0 {
			deliveryBlock.reason = fmt.Sprintf("%s stays open: %s have no recorded merge commit into their repositories' default branches.",
				before.Key, strings.Join(unprotected, ", "))
		}
	case len(checks) == 0:
		deliveryBlock = &closeBlock{code: apicode.CloseDeliveryMissing,
			reason: fmt.Sprintf("%s stays open: no pull request of it merged into its repository's default branch with a merge commit, "+
				"and it has no Verification check that can deliver document-only work.", before.Key)}
	}
	if deliveryBlock != nil {
		delivery := core.CloseDeliveryReason{Base: deliveryBlock.reason, Joins: waitingForJoin}
		if len(waitingForJoin) > 0 {
			if err := readCloseJoinProjects(ctx, q, waitingForJoin); err != nil {
				return nil, err
			}
			deliveryBlock.reasonDetails = []core.CloseReasonDetail{{Delivery: &delivery}}
		}
		if len(mergeRepositories) > 0 {
			unknown, err := closeUnknownDefaultBranches(ctx, q, mergeRepositories)
			if err != nil {
				return nil, err
			}
			delivery.UnknownDefaultBranches = unknown
		}
		deliveryBlock.reason = delivery.Render(sees)
		blocks = append(blocks, *deliveryBlock)
	}
	failed, pending := closeCheckVerdicts(checks)
	closeProductionChecks(workflow, checks, &failed, &pending)
	if len(failed.keys) > 0 {
		blocks = append(blocks, closeBlock{code: apicode.CloseCheckFailed, keys: failed.keys,
			reason: fmt.Sprintf("%s stays open: its checks %s stand failed.", before.Key, strings.Join(failed.named, ", "))})
	}
	if len(pending.keys) > 0 {
		blocks = append(blocks, closeBlock{code: apicode.CloseCheckPending, keys: pending.keys,
			reason: fmt.Sprintf("%s stays open: its checks %s have no standing pass.", before.Key, strings.Join(pending.named, ", "))})
	}
	lateResults, err := core.RetainedCheckDefects(ctx, q, before.Key, nil, false)
	if err != nil {
		return nil, err
	}
	openResults, err := checkkit.OpenCheckDefects(ctx, q, before.Key, checks, nil, false)
	if err != nil {
		return nil, err
	}
	if defects := closeDefectRule(workflow, before.Project, slices.Concat(lateResults, openResults)); len(defects) > 0 {
		reason, named := core.CloseDefectReason(before.Key, defects, sees)
		blocks = append(blocks, closeBlock{code: apicode.CloseDefectOpen, keys: named, reason: reason, reasonDetails: defects})
	}
	asks, err := closeAskRule(ctx, q, before.Key)
	if err != nil {
		return nil, err
	}
	if len(asks) > 0 {
		blocks = append(blocks, closeBlock{code: apicode.CloseAskOpen, keys: asks,
			reason: fmt.Sprintf("%s stays open: its asks %s are neither answered nor resolved.", before.Key, strings.Join(asks, ", "))})
	}
	return blocks, nil
}

func undeliveredPlannedMerges(workflow *workflowstore.TaskWorkflow) (missing, reasons []string) {
	if !workflow.Plan.TaskForm() {
		missing = workflow.UndeliveredPositionalMerges()
		if len(missing) > 0 {
			reasons = []string{fmt.Sprintf("Its planned steps %s have no verified delivery.", strings.Join(missing, ", "))}
		}
		return missing, reasons
	}
	var absent []string
	for _, task := range workflow.Plan.Tasks {
		if !workflow.SeparatelyMerges(task) {
			continue
		}
		slot := workflow.Slot(task.TaskKey())
		attempt := workflow.TaskResultAttempt(slot)
		if slot != nil && slot.Cancelled || workflow.TaskCloseMerge(slot) != "" {
			continue
		}
		missing = append(missing, task.ID)
		if pull := workflow.DeliveryPull(attempt); pull != nil && attempt.Delivered && !pull.Protected && workflow.DeliveryMerge(pull) != "" {
			reasons = append(reasons, fmt.Sprintf("For task %s, Dispatch has no matching protected finalization of its joined merge.", task.ID))
			continue
		}
		inclusion, _, known := workflow.ReportMergeInclusion(attempt)
		switch {
		case inclusion.Merge == "":
			if pull := workflow.AmbiguousLegacyPull(attempt); pull != nil {
				reasons = append(reasons, fmt.Sprintf("For task %s, more than one attributed pull request matches %s#%d. Resolve the duplicate attribution before retrying.",
					task.ID, pull.Repository, pull.Number))
				continue
			}
			if attempt != nil {
				if pull := workflow.ReportedPull(attempt); pull != nil && workflow.DeliveryMerge(pull) != "" {
					reason := fmt.Sprintf("For task %s, the identity of the reported pull request is not yet known.", task.ID)
					if workflow.UnanchoredLegacyPull(attempt) {
						reason = fmt.Sprintf("For task %s, the identity of the reported pull request is not yet known: its launch recorded no GitHub ids of the pull request.", task.ID)
					}
					reasons = append(reasons, reason)
					continue
				}
			}
			absent = append(absent, task.ID)
		case known:
			reasons = append(reasons, fmt.Sprintf("Task %s reported commit %s, which is not part of the history of finalized pull request head %s. The protected merge is %s.",
				task.ID, inclusion.Reported, inclusion.Head, inclusion.Merge))
		default:
			reasons = append(reasons, fmt.Sprintf("For task %s, inclusion of commit %s at finalized pull request head %s is not yet known. The protected merge is %s.",
				task.ID, inclusion.Reported, inclusion.Head, inclusion.Merge))
		}
	}
	if len(absent) > 0 {
		reasons = append(reasons, fmt.Sprintf("Its tasks %s have no delivered pull request merge into the default branch with a merge commit.",
			strings.Join(absent, ", ")))
	}
	return missing, reasons
}

// heldProductionCheck is a generated production check that holds its issue's close: the check of
// the delivered merge of a task that merges separately, while the Verification configures work after
// the merge (checkkit.ConfiguresPostMergeWork). attempt is the production check's attempt for that
// merge (MergeProductionCheck), or nil; it may be an attempt not taken for that merge, so reported
// says whether it reported at that merge with that merge as an input.
type heldProductionCheck struct {
	key, task string
	attempt   *workflowstore.TaskAttempt
	reported  bool
}

func heldProductionChecks(workflow *workflowstore.TaskWorkflow, postMergeWork bool) iter.Seq[heldProductionCheck] {
	return func(yield func(heldProductionCheck) bool) {
		if !workflow.Plan.TaskForm() || !postMergeWork {
			return
		}
		for _, task := range workflow.Plan.Tasks {
			if !workflow.SeparatelyMerges(task) {
				continue
			}
			key := workflowstore.GeneratedProductionTaskKey(workflow.Plan.Generation, task.TaskKey())
			check := workflow.Slot(key)
			source := workflow.Slot(task.TaskKey())
			if check == nil || check.Cancelled || source == nil || source.Cancelled {
				continue
			}
			merge := workflow.TaskResultAttempt(source)
			revision := workflow.TaskCloseMerge(source)
			if merge == nil || revision == "" {
				continue
			}
			// After a reopen the check of a merge an earlier generation delivered stays that
			// generation's (MergeProductionCheck), and it is named by its own slot.
			attempt := workflow.MergeProductionCheck(key, merge.ID)
			if attempt != nil {
				key = attempt.TaskKey
			}
			reported := attempt != nil && attempt.Report != nil && attempt.Report.Commit == revision &&
				slices.ContainsFunc(attempt.Inputs, func(input workflowstore.AttemptInput) bool { return input.Attempt == merge.ID })
			if !yield(heldProductionCheck{key: key, task: task.ID, attempt: attempt, reported: reported}) {
				return
			}
		}
	}
}

func closeProductionChecks(workflow *workflowstore.TaskWorkflow, checks []displaymodel.CheckBlock, failed, pending *closeCheckList) {
	for check := range heldProductionChecks(workflow, checkkit.ConfiguresPostMergeWork(checks)) {
		switch {
		case check.reported && check.attempt.PassStands:
		case check.reported && check.attempt.Decision == "fail":
			failed.keys = append(failed.keys, check.key)
			failed.named = append(failed.named, check.key+" (the production check of "+check.task+"'s merge failed)")
		default:
			pending.keys = append(pending.keys, check.key)
			pending.named = append(pending.named, check.key+" (no standing pass of the production check of "+check.task+"'s delivered merge)")
		}
	}
}

// RefuseUnreportedProductionClose refuses an ordinary close, a status write to done with no close
// request, by a writer that is not a person while a generated production check that holds the
// issue's close has no report at the merge it checks (#18000: the task needs its own report at its
// merge, whatever the authored verdict of the Verification's check). The refusal holds only until
// that report exists, whatever its verdict, and it adds no wait: the task's report is the one act
// that clears it. A person's close keeps its authority. read is the close's check read, which says
// whether the Verification configures work after the merge. With no merged head attributed to the
// issue that read judges no check (closeCheckInputsFor), while the workflow can still hold a task's
// delivered merge; an unreported production check of it then holds the close when the Verification
// configures work after the merge as the production task reads it (verificationConfiguresPostMergeWork).
// A status change answers the same refusal before it writes any step, and so does its dry run
// (PredictUnreportedProductionClose).
func (s *Server) RefuseUnreportedProductionClose(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, key string, read *core.CloseCheckRead) error {
	if !productionChecksMayHoldClose(writer, read) {
		return nil
	}
	// A production check holds a close only through the result attempt of the task it checks
	// (heldProductionChecks), and the workflow holds the task attempts of this issue alone. An issue
	// with no task attempt holds no production check, so its close reads no workflow: most agent
	// closes judge no check because no merged head is attributed, and the workflow read resolves the
	// issue's repository, which can fail (refs.ErrIssueRepoTooDeep).
	attempts, err := workflowstore.IssueHasTaskAttempts(ctx, tx, key)
	if err != nil {
		return fmt.Errorf("read whether %s holds a task attempt: %w", key, err)
	}
	if !attempts {
		return nil
	}
	workflow, err := workflowstore.ReadTaskWorkflowForClose(ctx, tx, key, nil)
	if err != nil {
		return fmt.Errorf("read the production checks of %s: %w", key, err)
	}
	var unreported []string
	for check := range heldProductionChecks(workflow, true) {
		if !check.reported {
			unreported = append(unreported, check.key)
		}
	}
	if len(unreported) == 0 {
		return nil
	}
	if !read.PostMergeWork {
		configured, err := s.verificationConfiguresPostMergeWork(ctx, tx, key)
		if err != nil {
			return fmt.Errorf("read whether the Verification of %s configures work after the merge: %w", key, err)
		}
		if !configured {
			return nil
		}
	}
	missing := "its generated production task " + unreported[0] + " has no report at the merge it checks"
	clears := "The task's report at the merge clears this refusal."
	if len(unreported) > 1 {
		missing = "its generated production tasks " + strings.Join(unreported, ", ") + " have no report at the merges they check"
		clears = "The refusal clears once each task has its report at the merge it checks."
	}
	return core.Errorf(apicode.IssueChecksNotPassing,
		"%s cannot be done: %s, and only a person can close the issue with a status write to done before that. %s", key, missing, clears)
}

// productionChecksMayHoldClose says whether writer's ordinary close can meet
// RefuseUnreportedProductionClose: the writer is not a person, and its check read found work after
// the merge, or it judged no check because no merged head is attributed to the issue.
func productionChecksMayHoldClose(writer core.IssueWriter, read *core.CloseCheckRead) bool {
	return !writer.Credential.IsPerson() && read != nil && (read.PostMergeWork || !read.Inputs.Basis.Merged)
}

// verificationConfiguresPostMergeWork reads whether the issue's Verification configures work after
// the merge as the generated production task reads it (legion productionTaskHold): the checks of its
// approved version where it has one, none while it needs approval and has no approved version, and
// the checks of its live text while it needs no approval (checkkit.RequiredCheckBlocksOf).
func (s *Server) verificationConfiguresPostMergeWork(ctx context.Context, q core.Queryer, key string) (bool, error) {
	artifact, held, err := checkkit.Of(s.Server).VerificationDocument(ctx, q, key, "")
	if err != nil || !held {
		return false, err
	}
	checks, err := checkkit.RequiredCheckBlocksOf(ctx, q, s.Deps.Docs, artifact)
	if err != nil {
		return false, err
	}
	return checkkit.ConfiguresPostMergeWork(checks), nil
}

// PredictUnreportedProductionClose answers, for a status change to done before it writes any step,
// and for its dry run, the refusal the writer's close meets (RefuseUnreportedProductionClose), read in
// a transaction it rolls back.
func (s *Server) PredictUnreportedProductionClose(ctx context.Context, writer core.IssueWriter, key string, read *core.CloseCheckRead) error {
	if !productionChecksMayHoldClose(writer, read) {
		return nil
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return s.RefuseUnreportedProductionClose(ctx, tx, writer, key, read)
}

func readCloseJoinProjects(ctx context.Context, q core.Queryer, joins []core.CloseDeliveryJoin) error {
	names := make([]string, len(joins))
	for i, join := range joins {
		names[i] = join.Pull
	}
	rows, err := q.Query(ctx, `
		select named.position, coalesce(i.project_key, '')
		from unnest($1::text[]) with ordinality as named(pull, position)
		join pull_request_heads h on h.repo = split_part(named.pull, '#', 1) and h.number = split_part(named.pull, '#', 2)::integer
		left join issues i on i.key = h.issue_key`, names)
	if err != nil {
		return fmt.Errorf("read the projects of joining pull requests: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var position int
		var project string
		if err := rows.Scan(&position, &project); err != nil {
			return fmt.Errorf("read a joining pull request's project: %w", err)
		}
		joins[position-1].Project = &project
	}
	return rows.Err()
}

func closeUnknownDefaultBranches(ctx context.Context, q core.Queryer, repositories []string) ([]string, error) {
	rows, err := q.Query(ctx, `select distinct named.repo from unnest($1::text[]) named(repo)
		left join merge_window_repositories r on named.repo = r.repo
		left join repository_default_branches b on named.repo = b.repo
		where coalesce(`+store.RepositoryDefaultBranch+`, '') = '' order by named.repo`, repositories)
	if err != nil {
		return nil, fmt.Errorf("read the default branches of the issue's merged pull requests: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// CheckDefectChecks reads the issue's checks as its verified close compares them, the checks that
// OpenCheckDefects judges from. A closed issue answers none.
func (s *Server) CheckDefectChecks(ctx context.Context, issue string) ([]displaymodel.CheckBlock, error) {
	read, err := s.ReadVerifiedCloseChecks(ctx, issue)
	if err != nil || read == nil {
		return nil, err
	}
	return read.checks, nil
}

func closeDefectRule(workflow *workflowstore.TaskWorkflow, project string, lateResults []core.CloseReasonDetail) []core.CloseReasonDetail {
	answered := func(receipt string) bool {
		named := false
		for i := range workflow.Tasks {
			slot := &workflow.Tasks[i]
			if !strings.EqualFold(workflow.FixesDefect(slot), receipt) {
				continue
			}
			named = true
			if slot.Cancelled && slot.CancelReason != nil && strings.TrimSpace(*slot.CancelReason) != "" {
				continue
			}
			if workflow.TaskCloseMerge(slot) == "" {
				return false
			}
		}
		return named
	}
	defects := slices.Clone(lateResults)
	for _, defect := range workflow.Defects {
		defects = append(defects, core.CloseReasonDetail{Key: defect.Receipt, Project: project})
	}
	var open []core.CloseReasonDetail
	for _, defect := range defects {
		if !answered(defect.Key) && !slices.ContainsFunc(open, func(listed core.CloseReasonDetail) bool { return listed.Key == defect.Key }) {
			open = append(open, defect)
		}
	}
	return open
}

func closeAskRule(ctx context.Context, q core.Queryer, key string) ([]string, error) {
	rows, err := q.Query(ctx, `select a.id::text from `+askrows.Judged(askrows.ID, askrows.IssueKey, askrows.CreatedAt, askrows.RowOpen)+` a
		where a.issue_key = $1 and a.row_open order by a.created_at, a.id`, key)
	if err != nil {
		return nil, fmt.Errorf("read the open asks of %s: %w", key, err)
	}
	asks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the open asks of %s: %w", key, err)
	}
	return asks, nil
}

// OpenChildren reads the direct children of the closing issue whose status is not done. R41 ("A
// parent cannot close before its children") holds at each level, so the child rule counts direct
// children only, for the verified and the reasoned close alike: a done child with an open issue
// beneath it does not hold its parent's close. Within the parent status rule's projects such a done
// child is a violation the repair reopens. The stop of a reasoned cancellation still reaches every
// open descendant through closed ones (issue_stop_fanout.go).
func OpenChildren(ctx context.Context, q core.Queryer, key string) ([]core.CloseReasonDetail, error) {
	rows, err := q.Query(ctx, `select key, project_key from issues where parent_key = $1 and status <> 'done' order by key`, key)
	if err != nil {
		return nil, fmt.Errorf("read the open children of %s: %w", key, err)
	}
	children, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (core.CloseReasonDetail, error) {
		var child core.CloseReasonDetail
		return child, row.Scan(&child.Key, &child.Project)
	})
	if err != nil {
		return nil, fmt.Errorf("read the open children of %s: %w", key, err)
	}
	return children, nil
}

type verifiedCloseCheckRead struct {
	inputs       core.CloseCheckInputs
	comparisons  core.CloseCheckComparisons
	exactCommits map[[3]string]delivery.BranchAnswer
	confirmed    map[[3]string]bool
	checks       []displaymodel.CheckBlock
}

func (s *Server) ReadVerifiedCloseChecks(ctx context.Context, issueKey string) (*verifiedCloseCheckRead, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	if _, open, err := core.IssueStatus(ctx, issueKey, core.PooledOwnerRead(pool)); err != nil || !open {
		return nil, err
	}
	inputs, artifact, err := s.closeCheckInputsFor(ctx, pool, issueKey, true)
	if err != nil {
		return nil, err
	}
	read := &verifiedCloseCheckRead{inputs: inputs}
	if artifact.ID == "" || (inputs.ApprovalRequired && inputs.ApprovedVersion == 0) {
		return read, nil
	}
	var projection *checkkit.IssueStateVerification
	var checks []displaymodel.CheckBlock
	if inputs.ApprovedVersion != 0 {
		checks, err = checkkit.ApprovedCheckBlocks(ctx, pool, artifact.ID, inputs.ApprovedVersion, "", nil)
	} else if projection, err = liveVerification(ctx, s.Deps.Docs, artifact.ID); err == nil {
		checks, err = checkkit.ProjectedCheckBlocks(ctx, pool, projection, nil)
	}
	if err != nil || len(checks) == 0 {
		return read, err
	}
	checkkit.AddressChecks(checks, artifact)
	results, err := checkkit.LoadCheckResults(ctx, pool, artifact.ID)
	if err != nil {
		return nil, err
	}
	retractions, err := checkkit.LoadCheckResultRetractions(ctx, pool, artifact.ID)
	if err != nil {
		return nil, err
	}
	for i := range checks {
		checks[i].Results = results[checks[i].BlockID]
		for j := range checks[i].Results {
			result := &checks[i].Results[j]
			if retraction, held := retractions[result.ID]; held {
				result.Retracted = &retraction
			}
		}
	}
	if githubrate.CallerOf(ctx) == core.GitHubCaller {
		ctx = githubrate.WithCaller(ctx, checkkit.ResultsCaller)
	}
	if s.Deps.ResultsGitHubForAPI() != nil {
		release, err := s.CheckReads.Take(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	var repo *string
	if inputs.Basis.Repo != "" {
		repo = &inputs.Basis.Repo
	}
	ctx = store.AsideFromRequest(ctx)
	reader := checkkit.NewComparisonReader(s.Server, checkkit.NoCommitNamed, true, map[string]core.RepositoryAnswer{issueKey: {Repo: repo, Answered: true}})
	reader.ShareGitHubFacts(ctx)
	if err := checkkit.SeedPreparedCheckWords(reader, projection, checks); err != nil {
		return nil, err
	}
	reader.Learn(ctx, checks)
	reader.HeadCI, err = checkkit.Of(s.Server).DeriveCIResults(ctx, reader, issueKey, checks, nil)
	if err != nil {
		return nil, err
	}
	for i := range checks {
		if _, err := reader.Answer(ctx, &checks[i]); err != nil {
			return nil, err
		}
	}
	read.checks = checks
	read.comparisons = closeCheckComparisonsOf(reader, checks)
	read.exactCommits, read.confirmed = reader.ExactCommits, reader.ExactConfirmed
	return read, nil
}

func (read *verifiedCloseCheckRead) readsExactBranches() bool {
	return read != nil && len(read.exactCommits) != 0
}

func (s *Server) confirmVerifiedCloseExactBranches(ctx context.Context, read *verifiedCloseCheckRead) error {
	ctx, cancel := s.Clock().WithTimeout(ctx, githubapp.RequestTimeout)
	defer cancel()
	if githubrate.CallerOf(ctx) == core.GitHubCaller {
		ctx = githubrate.WithCaller(ctx, checkkit.ResultsCaller)
	}
	for key, before := range read.exactCommits {
		if read.confirmed[key] {
			continue
		}
		after := delivery.BranchUnknown
		if contains, err := checkkit.Of(s.Server).ExactResultCommitOnBranch(ctx, key[0], key[1], key[2]); err == nil {
			after = delivery.BranchDoesNotCarry
			if contains {
				after = delivery.BranchCarries
			}
		}
		if after != before {
			return core.ErrStaleCloseChecks
		}
		read.confirmed[key] = true
	}
	return nil
}

// The close owns the reader's deployment snapshot after comparison is complete.
func checkedDeployReads(checks []displaymodel.CheckBlock, answers map[string]checkkit.CurrentDeploysAnswer) core.CloseDeployReads {
	if len(answers) == 0 {
		return nil
	}
	reads := make(core.CloseDeployReads, len(answers))
	for _, check := range checks {
		if !checkkit.ReadsTheLiveDeploy(check) {
			continue
		}
		repo := cmp.Or(checkkit.CiRepoScope(check), check.Repo)
		answer, ok := answers[repo]
		if !ok || answer.Err != nil {
			continue
		}
		read := reads[repo]
		switch {
		case check.Program == "":
			read.Implicit = true
			read.Programs = nil
		case !read.Implicit && !slices.Contains(read.Programs, check.Program):
			read.Programs = append(read.Programs, check.Program)
		}
		reads[repo] = read
	}
	for repo, read := range reads {
		slices.Sort(read.Programs)
		read.Before = read.SelectPrograms(answers[repo].Deploys)
		reads[repo] = read
	}
	return reads
}

// LockCloseReads takes the deploy keys of the close check reads that have no refusal, each key once
// and in one order over all of them. A write that closes issues calls it before it locks an issue.
func LockCloseReads(ctx context.Context, tx pgx.Tx, reads ...*core.CloseCheckRead) error {
	closes := make([]core.CloseDeployReads, 0, len(reads))
	for _, read := range reads {
		if read != nil && read.Refusal == nil {
			closes = append(closes, read.Comparisons.Deploys)
		}
	}
	return lockCloseDeploys(ctx, tx, closes...)
}

func lockCloseDeploys(ctx context.Context, tx pgx.Tx, closes ...core.CloseDeployReads) error {
	type deployKeys struct {
		set      bool
		programs []string
	}
	held := make(map[string]deployKeys)
	for _, reads := range closes {
		for repo, read := range reads {
			keys := held[repo]
			keys.set = keys.set || read.Implicit
			keys.programs = append(keys.programs, read.Programs...)
			if read.Implicit && len(read.Before) == 1 {
				keys.programs = append(keys.programs, read.Before[0].Program)
			}
			held[repo] = keys
		}
	}
	for _, repo := range slices.Sorted(maps.Keys(held)) {
		keys := held[repo]
		if keys.set {
			if err := delivery.LockCheckedDeploys(ctx, tx, repo, nil); err != nil {
				return err
			}
		}
		slices.Sort(keys.programs)
		if programs := slices.Compact(keys.programs); len(programs) != 0 {
			if err := delivery.LockCheckedDeploys(ctx, tx, repo, programs); err != nil {
				return err
			}
		}
	}
	return nil
}

// confirmVerifiedCloseInputs compares the check inputs of a verified close with the inputs it read
// before it took its locks.
func (s *Server) confirmVerifiedCloseInputs(ctx context.Context, q core.Queryer, key string, read *verifiedCloseCheckRead) error {
	if read == nil {
		return core.ErrStaleCloseChecks
	}
	inputs, _, err := s.closeCheckInputsFor(ctx, q, key, true)
	if err != nil {
		return err
	}
	if !read.inputs.Equal(inputs) {
		return core.ErrStaleCloseChecks
	}
	return nil
}

func (s *Server) VerifiedCloseBlockers(ctx context.Context, q pgx.Tx, issue model.Issue, read *verifiedCloseCheckRead,
	sees func(string) bool, inclusions map[workflowstore.MergeInclusion]bool,
) ([]closeBlock, error) {
	if err := s.confirmVerifiedCloseInputs(ctx, q, issue.Key, read); err != nil {
		return nil, err
	}
	if err := s.confirmCloseCheckComparisons(ctx, q, read.comparisons); err != nil {
		return nil, err
	}
	return closeBlockers(ctx, q, issue, read.checks, sees, inclusions)
}

type closeCheckList struct {
	keys, named []string
}

func (list *closeCheckList) add(check displaymodel.CheckBlock) {
	stands := check.PassStands
	list.keys = append(list.keys, check.BlockID)
	list.named = append(list.named, check.BlockID+" ("+strings.Trim(stands.Answer+", "+stands.Reason, ", ")+")")
}

func closeCheckVerdicts(checks []displaymodel.CheckBlock) (failed, pending closeCheckList) {
	for _, check := range checks {
		stands := check.PassStands
		switch {
		case stands.Answer == model.PassStandsYes:
		case stands.Reason == model.PassStandsReasonFail || slices.ContainsFunc(stands.Subjects, func(subject model.PassStandsSubject) bool {
			return subject.Reason == model.PassSubjectReasonFail
		}):
			failed.add(check)
		default:
			pending.add(check)
		}
	}
	return failed, pending
}
