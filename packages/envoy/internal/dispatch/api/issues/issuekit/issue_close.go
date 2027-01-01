package issuekit

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	closeOutcomeAlreadyClosed = "already_closed"
)

func (s *Server) judgeVerifiedClose(ctx context.Context, tx pgx.Tx, before model.Issue, c *core.IssueCloseRequest,
	read *VerifiedCloseCheckRead, writer core.IssueWriter,
) (bool, error) {
	held, found, err := c.ReadHeld(ctx, tx, before.Key)
	if err != nil {
		return false, err
	}
	if err := c.Authorize(ctx, tx, writer, before.Key, before.Project, before.Parent, held, found); err != nil {
		return false, err
	}
	if found {
		if err := c.RefuseChangedRequest(held); err != nil {
			return false, err
		}
		if held.RefusedForChecks() {
			return s.judgeCheckRefusalAgain(ctx, tx, before, c, read, held)
		}
		c.Record = &held
		return true, nil
	}
	record := core.IssueCloseRecord{Issue: before.Key, RequestID: c.RequestID, ExpectedRevision: c.Expected, Actor: c.Actor,
		Revision: int64(before.LastSeq), RequestReason: c.Reason}
	switch {
	case before.Status == "done" && (c.Reason == "" || c.Expected == record.Revision):
		record.Outcome = closeOutcomeAlreadyClosed
	case c.Reached() != record.Revision:
		result := "stays open"
		if before.Status == "done" {
			result = "is already closed"
		}
		record.Refuse(apicode.CloseRevisionStale, fmt.Sprintf("%s %s: its revision is %d, not the %d this close expected. "+
			"Read the issue again and close it at its current revision under a new request_id.", before.Key, result, record.Revision, c.Expected))
	default:
		blockers, err := s.verifiedCloseBlockers(ctx, tx, before, read, c.Sees, c.Inclusions)
		if err != nil {
			return false, err
		}
		if len(blockers) == 0 {
			return false, nil
		}
		if c.Reason != "" && blockers[0].Code != apicode.CloseChildOpen {
			c.Cancelled = true
			return false, nil
		}
		record.Refuse(blockers[0].Code, blockers[0].Reason)
		record.ReasonDetails = blockers[0].ReasonDetails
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
// the issue is still open at the revision the request reached and nothing blocks the close now, it
// deletes the refusal and lets the close go ahead, and the close's own record replaces the refusal in
// the same transaction. Otherwise the first answer stands.
func (s *Server) judgeCheckRefusalAgain(ctx context.Context, tx pgx.Tx, before model.Issue, c *core.IssueCloseRequest,
	read *VerifiedCloseCheckRead, held core.IssueCloseRecord,
) (bool, error) {
	if before.Status != "done" && c.Reached() == int64(before.LastSeq) {
		blockers, err := s.verifiedCloseBlockers(ctx, tx, before, read, c.Sees, c.Inclusions)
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

func CloseBlockers(ctx context.Context, q pgx.Tx, before model.Issue, checks []displaymodel.CheckBlock, sees func(string) bool,
	inclusions map[workflowstore.MergeInclusion]bool,
) ([]checkkit.CloseBlock, error) {
	var blocks []checkkit.CloseBlock
	children, err := openChildren(ctx, q, before.Key)
	if err != nil {
		return nil, err
	}
	if len(children) > 0 {
		reason, named := core.CloseChildReason(before.Key, children, sees)
		blocks = append(blocks, checkkit.CloseBlock{Code: apicode.CloseChildOpen, Keys: named, Reason: reason, ReasonDetails: children})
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
		blocks = append(blocks, checkkit.CloseBlock{Code: apicode.ClosePullRequestOpen, Keys: open,
			Reason: fmt.Sprintf("%s stays open: its pull requests %s are still open.", before.Key, strings.Join(open, ", "))})
	}
	missing, deliveryReasons := undeliveredPlannedMerges(workflow)
	var deliveryBlock *checkkit.CloseBlock
	switch {
	case len(missing) > 0:
		deliveryBlock = &checkkit.CloseBlock{Code: apicode.CloseDeliveryMissing, Keys: missing,
			Reason: fmt.Sprintf("%s stays open: %s", before.Key, strings.Join(deliveryReasons, " "))}
	case protected:
	case len(intermediate) > 0:
		deliveryBlock = &checkkit.CloseBlock{Code: apicode.CloseDeliveryMissing, Keys: intermediate,
			Reason: fmt.Sprintf("%s stays open: delivery is pending.", before.Key)}
		if len(unprotected) > 0 {
			deliveryBlock.Reason = fmt.Sprintf("%s stays open: %s have no recorded merge commit into their repositories' default branches.",
				before.Key, strings.Join(unprotected, ", "))
		}
	case len(checks) == 0:
		deliveryBlock = &checkkit.CloseBlock{Code: apicode.CloseDeliveryMissing, OfChecks: true,
			Reason: fmt.Sprintf("%s stays open: no pull request of it merged into its repository's default branch with a merge commit, "+
				"and it has no Verification check that can deliver document-only work.", before.Key)}
	}
	if deliveryBlock != nil {
		delivery := core.CloseDeliveryReason{Base: deliveryBlock.Reason, Joins: waitingForJoin}
		if len(waitingForJoin) > 0 {
			if err := readCloseJoinProjects(ctx, q, waitingForJoin); err != nil {
				return nil, err
			}
			deliveryBlock.ReasonDetails = []core.CloseReasonDetail{{Delivery: &delivery}}
		}
		if len(mergeRepositories) > 0 {
			unknown, err := closeUnknownDefaultBranches(ctx, q, mergeRepositories)
			if err != nil {
				return nil, err
			}
			delivery.UnknownDefaultBranches = unknown
		}
		deliveryBlock.Reason = delivery.Render(sees)
		blocks = append(blocks, *deliveryBlock)
	}
	failed, pending := closeCheckVerdicts(checks)
	closeProductionChecks(workflow, checks, &failed, &pending)
	if len(failed.keys) > 0 {
		blocks = append(blocks, checkkit.CloseBlock{Code: apicode.CloseCheckFailed, Keys: failed.keys, OfChecks: true,
			Reason: fmt.Sprintf("%s stays open: its checks %s stand failed.", before.Key, strings.Join(failed.named, ", "))})
	}
	if len(pending.keys) > 0 {
		blocks = append(blocks, checkkit.CloseBlock{Code: apicode.CloseCheckPending, Keys: pending.keys, OfChecks: true,
			Reason: fmt.Sprintf("%s stays open: its checks %s have no standing pass.", before.Key, strings.Join(pending.named, ", "))})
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
		ofChecks := slices.ContainsFunc(defects, func(defect core.CloseReasonDetail) bool {
			return slices.ContainsFunc(openResults, func(open core.CloseReasonDetail) bool { return open.Key == defect.Key })
		})
		blocks = append(blocks, checkkit.CloseBlock{Code: apicode.CloseDefectOpen, Keys: named, OfChecks: ofChecks, Reason: reason, ReasonDetails: defects})
	}
	asks, err := closeAskRule(ctx, q, before.Key)
	if err != nil {
		return nil, err
	}
	if len(asks) > 0 {
		blocks = append(blocks, checkkit.CloseBlock{Code: apicode.CloseAskOpen, Keys: asks,
			Reason: fmt.Sprintf("%s stays open: its asks %s are neither answered nor resolved.", before.Key, strings.Join(asks, ", "))})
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

func closeProductionChecks(workflow *workflowstore.TaskWorkflow, checks []displaymodel.CheckBlock, failed, pending *closeCheckList) {
	if !workflow.Plan.TaskForm() || !checkkit.ConfiguresPostMergeWork(checks) {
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
		checksMerge := attempt != nil && attempt.Report != nil && attempt.Report.Commit == revision &&
			slices.ContainsFunc(attempt.Inputs, func(input workflowstore.AttemptInput) bool { return input.Attempt == merge.ID })
		switch {
		case checksMerge && attempt.PassStands:
		case checksMerge && attempt.Report != nil && attempt.Decision == "fail":
			failed.keys = append(failed.keys, key)
			failed.named = append(failed.named, key+" (the production check of "+task.ID+"'s merge failed)")
		default:
			pending.keys = append(pending.keys, key)
			pending.named = append(pending.named, key+" (no standing pass of the production check of "+task.ID+"'s delivered merge)")
		}
	}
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
	read, err := s.ReadVerifiedCloseState(ctx, issue)
	if err != nil || read == nil {
		return nil, err
	}
	return read.Checks, nil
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

// openChildren reads the direct children of the closing issue whose status is not done. R41 ("A
// parent cannot close before its children") holds at each level, so the child rule counts direct
// children only, for the verified and the reasoned close alike: a done child with an open issue
// beneath it does not hold its parent's close. Within the parent status rule's projects such a done
// child is a violation the repair reopens. The stop of a reasoned cancellation still reaches every
// open descendant through closed ones (issue_stop_fanout.go).
func openChildren(ctx context.Context, q core.Queryer, key string) ([]core.CloseReasonDetail, error) {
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

type VerifiedCloseCheckRead struct {
	Close        *checkkit.CloseCheckRead            `json:"-" dispatch:"private"`
	ExactCommits map[[3]string]delivery.BranchAnswer `json:"-" dispatch:"private"`
	Checks       []displaymodel.CheckBlock           `json:"-" dispatch:"private"`
	mainRefused  bool
}

func (s *Server) VerifiedCloseChecksOf(ctx context.Context, pool *store.Pool, issueKey string) (core.CloseCheckInputs, []displaymodel.CheckBlock, error) {
	inputs, artifact, err := s.ReadCloseCheckInputs(ctx, pool, issueKey, true)
	if err != nil || artifact.ID == "" || (inputs.ApprovalRequired && inputs.ApprovedVersion == 0) {
		return inputs, nil, err
	}
	projection, err := s.closeVerification(ctx, inputs)
	if err != nil {
		return inputs, nil, err
	}
	checks, err := checkkit.PreparedCheckBlocks(ctx, pool, artifact, nil, projection, inputs.ApprovedVersion)
	if err != nil || len(checks) == 0 {
		return inputs, nil, err
	}
	results, err := checkkit.LoadCheckResults(ctx, pool, artifact.ID)
	if err != nil {
		return inputs, nil, err
	}
	retractions, err := checkkit.LoadCheckResultRetractions(ctx, pool, artifact.ID)
	if err != nil {
		return inputs, nil, err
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
	return inputs, checks, nil
}

// ReadVerifiedCloseState reads the checks of issueKey as its verified close compares them, for a reader
// that closes nothing. It answers nil for a closed issue.
func (s *Server) ReadVerifiedCloseState(ctx context.Context, issueKey string) (*VerifiedCloseCheckRead, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	if _, open, err := core.IssueStatus(ctx, issueKey, core.PooledOwnerRead(pool)); err != nil || !open {
		return nil, err
	}
	inputs, checks, err := s.VerifiedCloseChecksOf(ctx, pool, issueKey)
	if err != nil {
		return nil, err
	}
	read := &VerifiedCloseCheckRead{Close: &checkkit.CloseCheckRead{Inputs: inputs, Verified: true}}
	if len(checks) == 0 {
		return read, nil
	}
	ctx, reader, release, err := checkkit.Of(s.Server).VerifiedCloseReader(ctx, issueKey, inputs)
	defer release()
	if err != nil {
		return nil, err
	}
	if _, err := checkkit.DecideChecks(ctx, reader, issueKey, checks, nil); err != nil {
		return nil, err
	}
	read.Checks = checks
	read.Close.Containing = reader.ContainingMerges
	read.Close.Branches = maps.Clone(reader.Live().Observed)
	read.ExactCommits = reader.ExactCommits
	read.Close.Deploys = checkkit.CheckedDeployReads(checks, reader.Deploys)
	return read, nil
}

func (s *Server) readVerifiedCloseChecks(ctx context.Context, issueKey string, authorize core.CloseAuthority, request *core.IssueCloseRequest) (*VerifiedCloseCheckRead, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	checkkit.CloseRequestOf(ctx).ReadUnder(pmdoc.ServedSchema())
	if _, open, err := core.IssueStatus(ctx, issueKey, core.PooledOwnerRead(pool)); err != nil || !open {
		return nil, err
	}
	inputs, checks, err := s.VerifiedCloseChecksOf(ctx, pool, issueKey)
	if err != nil {
		return nil, err
	}
	read := &VerifiedCloseCheckRead{Close: &checkkit.CloseCheckRead{Inputs: inputs, Verified: true, Authorize: authorize}}
	if len(checks) == 0 {
		checkkit.Of(s.Server).SettleCheckDefectsOfForAPI(store.AsideFromRequest(ctx), issueKey, nil)
		return read, nil
	}
	settleCtx := store.AsideFromRequest(ctx)
	ctx, reader, release, err := checkkit.Of(s.Server).VerifiedCloseReader(ctx, issueKey, inputs)
	defer release()
	if err != nil {
		return nil, err
	}
	reader.Live().Trace = &checkkit.FactTrace{Blocks: checkkit.CloneCheckBlocks(checks)}
	if request.Revision == nil {
		request.Revision = &delivery.IssueRevision{Issue: issueKey, At: request.Expected}
	}
	reader.Live().Revision = request.Revision
	reader.Asked = &checkkit.CloseKeySet{}
	if _, err := checkkit.DecideChecks(ctx, reader, issueKey, checks, nil); err != nil {
		return nil, err
	}
	checkkit.Of(s.Server).SettleCheckDefectsOfForAPI(settleCtx, issueKey, checks)
	read.Checks = checks
	read.ExactCommits = maps.Clone(reader.ExactCommits)
	read.Close.Deploys = checkkit.CheckedDeployReads(checks, reader.Deploys)
	read.Close.Containing = reader.ContainingMerges
	read.Close.Branches = maps.Clone(reader.Live().Observed)
	read.Close.Refusal = closeChecksRefusal(issueKey, checkkit.IssueCheckResults{Checks: checks})
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	before, err := s.LoadIssue(ctx, tx, issueKey)
	if err != nil {
		return nil, err
	}
	if int64(before.LastSeq) != request.Reached() {
		return nil, nil
	}
	blockers, err := CloseBlockers(ctx, tx, before, checks, request.Sees, request.Inclusions)
	if err != nil {
		return nil, err
	}
	if err := tx.Rollback(ctx); err != nil {
		return nil, err
	}
	if len(blockers) > 0 {
		read.mainRefused = true
		if err := authorize(ctx); err != nil {
			return nil, err
		}
		reader.Live().MarkRefusedPullsUnread(ctx, issueKey, blockers)
		return read, nil
	}
	flushed, err := s.runCloseChecks(ctx, pool, issueKey, read.Close, reader, checks)
	if err != nil {
		return nil, err
	}
	if flushed != nil {
		return nil, flushed
	}
	return read, nil
}

func (read *VerifiedCloseCheckRead) readsExactBranches() bool {
	return read != nil && len(read.ExactCommits) != 0
}

func (s *Server) confirmVerifiedCloseExactBranches(ctx context.Context, read *VerifiedCloseCheckRead) error {
	ctx, cancel := s.Clock().WithTimeout(ctx, githubapp.RequestTimeout)
	defer cancel()
	if githubrate.CallerOf(ctx) == core.GitHubCaller {
		ctx = githubrate.WithCaller(ctx, checkkit.ResultsCaller)
	}
	request := checkkit.CloseRequestOf(ctx)
	for key, before := range read.ExactCommits {
		if request.Confirmed[key] {
			continue
		}
		if checkkit.Of(s.Server).ExactBranchAnswer(ctx, key[0], key[1], key[2]) != before {
			return core.ErrStaleCloseChecks
		}
		checkkit.KeepAnswer(&request.Confirmed, key, true)
	}
	return nil
}

// LockCloseReads takes the deploy keys of the close check reads that have no refusal, each key once
// and in one order over all of them. A write that closes issues calls it before it locks an issue.
func LockCloseReads(ctx context.Context, tx pgx.Tx, reads ...*checkkit.CloseCheckRead) error {
	closes := make([]core.CloseDeployReads, 0, len(reads))
	for _, read := range reads {
		if read != nil && read.Refusal == nil {
			closes = append(closes, read.Deploys)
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
func (s *Server) confirmVerifiedCloseInputs(ctx context.Context, q core.Queryer, key string, read *VerifiedCloseCheckRead) error {
	if read == nil {
		return core.ErrStaleCloseChecks
	}
	inputs, _, err := s.ReadCloseCheckInputs(ctx, q, key, true)
	if err != nil {
		return err
	}
	if !read.Close.Inputs.Equal(inputs) {
		return core.ErrStaleCloseChecks
	}
	return nil
}

func (s *Server) verifiedCloseBlockers(ctx context.Context, q pgx.Tx, issue model.Issue, read *VerifiedCloseCheckRead,
	sees func(string) bool, inclusions map[workflowstore.MergeInclusion]bool,
) ([]checkkit.CloseBlock, error) {
	if read == nil {
		return nil, core.ErrStaleCloseChecks
	}
	stale := s.confirmVerifiedCloseRead(ctx, q, issue.Key, read)
	if stale != nil && !errors.Is(stale, core.ErrStaleCloseChecks) {
		return nil, stale
	}
	blockers, err := CloseBlockers(ctx, q, issue, read.Checks, sees, inclusions)
	if err != nil {
		return nil, err
	}
	if stale != nil {
		blockers = slices.DeleteFunc(blockers, func(block checkkit.CloseBlock) bool { return block.OfChecks })
	}
	switch {
	case len(blockers) > 0:
		return blockers, nil
	case read.mainRefused:
		return nil, core.ErrStaleCloseChecks
	}
	return nil, stale
}

func (s *Server) confirmVerifiedCloseRead(ctx context.Context, q pgx.Tx, key string, read *VerifiedCloseCheckRead) error {
	if !read.mainRefused {
		if _, err := s.ConfirmCloseCheckRead(ctx, q, key, read.Close); err != nil {
			return err
		}
		return nil
	}
	return s.ConfirmLiveCloseRead(ctx, q, key, read.Close)
}

// ConfirmLiveCloseRead answers ErrStaleCloseChecks where the stored inputs, deploys, branch answers or
// containing merges that the live read of key's checks took are no longer the stored ones.
func (s *Server) ConfirmLiveCloseRead(ctx context.Context, q core.Queryer, key string, read *checkkit.CloseCheckRead) error {
	inputs, _, err := s.ReadCloseCheckInputs(ctx, q, key, read.Verified)
	if err != nil {
		return err
	}
	if !read.Inputs.Equal(inputs) {
		return core.ErrStaleCloseChecks
	}
	if err := read.Deploys.Confirm(ctx, q); err != nil {
		return err
	}
	if err := checkkit.Of(s.Server).ConfirmStoredBranches(ctx, q, read.Branches); err != nil {
		return err
	}
	return checkkit.ConfirmContainingMerges(ctx, q, read.Containing)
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
