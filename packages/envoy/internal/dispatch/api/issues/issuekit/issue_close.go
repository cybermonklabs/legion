package issuekit

import (
	"cmp"
	"context"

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
	case c.Expected != record.Revision:
		result := "stays open"
		if before.Status == "done" {
			result = "is already closed"
		}
		record.Refuse(apicode.CloseRevisionStale, fmt.Sprintf("%s %s: its revision is %d, not the %d this close expected. "+
			"Read the issue again and close it at its current revision under a new request_id.", before.Key, result, record.Revision, c.Expected))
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
	count         int
	reason        string
	reasonDetails []core.CloseReasonDetail
}

func (block closeBlock) Blocker() IssueCloseBlocker {
	keys := block.keys
	if keys == nil {
		keys = []string{}
	}
	return IssueCloseBlocker{Rule: block.code.Name(), Keys: keys, Count: block.count}
}

func closeBlockers(ctx context.Context, q pgx.Tx, before model.Issue, checks []displaymodel.CheckBlock, sees func(string) bool,
	inclusions map[workflowstore.MergeInclusion]bool,
) ([]closeBlock, error) {
	var blocks []closeBlock
	children, err := openChildren(ctx, q, before.Key)
	if err != nil {
		return nil, err
	}
	if len(children) > 0 {
		reason, named := core.CloseChildReason(before.Key, children, sees)
		blocks = append(blocks, closeBlock{code: apicode.CloseChildOpen, keys: named, count: len(children), reason: reason, reasonDetails: children})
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
		blocks = append(blocks, closeBlock{code: apicode.ClosePullRequestOpen, keys: open, count: len(open),
			reason: fmt.Sprintf("%s stays open: its pull requests %s are still open.", before.Key, strings.Join(open, ", "))})
	}
	missing, deliveryReasons := undeliveredPlannedMerges(workflow)
	var deliveryBlock *closeBlock
	switch {
	case len(missing) > 0:
		deliveryBlock = &closeBlock{code: apicode.CloseDeliveryMissing, keys: missing, count: len(missing),
			reason: fmt.Sprintf("%s stays open: %s", before.Key, strings.Join(deliveryReasons, " "))}
	case protected:
	case len(intermediate) > 0:
		deliveryBlock = &closeBlock{code: apicode.CloseDeliveryMissing, keys: intermediate, count: len(intermediate),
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
		blocks = append(blocks, closeBlock{code: apicode.CloseCheckFailed, keys: failed.keys, count: len(failed.keys),
			reason: fmt.Sprintf("%s stays open: its checks %s stand failed.", before.Key, strings.Join(failed.named, ", "))})
	}
	if len(pending.keys) > 0 {
		blocks = append(blocks, closeBlock{code: apicode.CloseCheckPending, keys: pending.keys, count: len(pending.keys),
			reason: fmt.Sprintf("%s stays open: its checks %s have no standing pass.", before.Key, strings.Join(pending.named, ", "))})
	}
	lateResults, err := RetainedCheckDefectIDs(ctx, q, before.Key, nil, false)
	if err != nil {
		return nil, err
	}
	openResults, err := checkkit.OpenCheckDefectIDs(ctx, q, before.Key, checks, nil, false)
	if err != nil {
		return nil, err
	}
	lateResults = append(lateResults, openResults...)
	if defects := closeDefectRule(workflow, lateResults); len(defects) > 0 {
		blocks = append(blocks, closeBlock{code: apicode.CloseDefectOpen, keys: defects, count: len(defects),
			reason: fmt.Sprintf("%s stays open: its defects %s still need tasks. Every task naming a defect must be delivered or cancelled with a recorded reason.", before.Key, strings.Join(defects, ", "))})
	}
	asks, err := closeAskRule(ctx, q, before.Key)
	if err != nil {
		return nil, err
	}
	if len(asks) > 0 {
		blocks = append(blocks, closeBlock{code: apicode.CloseAskOpen, keys: asks, count: len(asks),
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

func RetainedCheckDefectIDs(ctx context.Context, q core.Queryer, issue string, named []string, includeRetracted bool) ([]string, error) {
	rows, err := q.Query(ctx, `
		select result.id::text
		from check_results result
		join events recorded on recorded.issue_key = result.check_issue_key and recorded.seq = result.event_seq
			and recorded.type = 'result.recorded' and recorded.payload->>'result_id' = result.id::text
		join lateral (
			select event.seq, event.type, event.payload from events event
			where event.issue_key = result.check_issue_key and event.seq < result.event_seq
				and (event.type = 'issue.closed' or
					(event.type = 'issue.updated' and event.payload->'changed' ? 'closed_at'))
			order by event.seq desc limit 1
		) boundary on boundary.type = 'issue.closed' and boundary.payload->>'status' = 'done'
			and boundary.payload->>'parent' is null and boundary.payload#>>'{close,disposition}' = $3
		join issue_close_requests receipt on receipt.issue_key = result.check_issue_key
			and receipt.revision = boundary.seq and receipt.request_id::text = boundary.payload#>>'{close,request_id}'
			and receipt.outcome = $4
		where result.check_issue_key = $1 and result.verdict = 'fail'
			and ($2::uuid[] is null or result.id = any($2::uuid[]))
			and ($5 or not exists (select 1 from check_result_retractions where result_id = result.id))
		order by result.event_seq, result.id`, issue, named, model.IssueCloseVerified, core.CloseOutcomeClosed, includeRetracted)
	if err != nil {
		return nil, fmt.Errorf("read the retained verified-close check failures of %s: %w", issue, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// CheckDefectChecks reads the issue's checks as its verified close compares them, the checks that
// OpenCheckDefectIDs judges from. A closed issue answers none.
func (s *Server) CheckDefectChecks(ctx context.Context, issue string) ([]displaymodel.CheckBlock, error) {
	read, err := s.ReadVerifiedCloseChecks(ctx, issue)
	if err != nil || read == nil {
		return nil, err
	}
	return read.checks, nil
}

func closeDefectRule(workflow *workflowstore.TaskWorkflow, resultReceipts []string) []string {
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
	receipts := slices.Clone(resultReceipts)
	for _, defect := range workflow.Defects {
		receipts = append(receipts, defect.Receipt)
	}
	var open []string
	for _, receipt := range receipts {
		if !answered(receipt) && !slices.Contains(open, receipt) {
			open = append(open, receipt)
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
		if err := s.TakeResultsRead(ctx); err != nil {
			return nil, err
		}
		defer func() { <-s.ResultsReads }()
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
