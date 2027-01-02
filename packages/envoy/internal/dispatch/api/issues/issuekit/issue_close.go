package issuekit

import (
	"cmp"
	"context"

	"fmt"
	"maps"

	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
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
	Rule   string                    `json:"rule" enum:"CLOSE_CHILD_OPEN,CLOSE_PULL_REQUEST_OPEN,CLOSE_DELIVERY_MISSING,CLOSE_CHECK_FAILED,CLOSE_CHECK_PENDING,CLOSE_DEFECT_OPEN,CLOSE_ASK_OPEN"`
	Keys   []string                  `json:"keys" nullable:"false"`
	Count  int                       `json:"count" minimum:"0"`
	Checks []IssueCloseCheckDelivery `json:"checks,omitempty" description:"The check and delivery for each outstanding result at a delivered merge."`
}

type IssueCloseCheckDelivery struct {
	Check       string `json:"check"`
	Repository  string `json:"repository"`
	PullRequest int    `json:"pull_request,omitempty" minimum:"1"`
	MergeCommit string `json:"merge_commit"`
	ResultID    string `json:"result_id,omitempty"`
}

type IssueCloseVerification struct {
	Selection  string                           `json:"-" dispatch:"private"`
	Deliveries []IssueCloseVerificationDelivery `json:"deliveries" nullable:"false"`
}

type IssueCloseVerificationDelivery struct {
	Repository  string                  `json:"repository"`
	PullRequest int                     `json:"pull_request,omitempty" minimum:"1"`
	MergeCommit string                  `json:"merge_commit"`
	HasResult   bool                    `json:"has_result" description:"A current recorded result of an applicable check tested a build containing this merge."`
	Checks      []IssueOutstandingCheck `json:"checks" nullable:"false"`
}

type IssueOutstandingCheck struct {
	Check    string `json:"check"`
	ResultID string `json:"result_id,omitempty"`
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
		if held.RecheckableRefusal() {
			return s.judgeRefusalAgain(ctx, tx, before, c, read, held)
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
		blockers, err := s.VerifiedCloseBlockers(ctx, tx, before, read, c.Sees, c.Inclusions, nil)
		if err != nil {
			return false, err
		}
		c.Cancelled = c.Reason != "" && len(blockers) != 0 && blockers[0].code != apicode.CloseChildOpen
		if c.Cancelled || len(blockers) == 0 {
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

func (s *Server) judgeRefusalAgain(ctx context.Context, tx pgx.Tx, before model.Issue, c *core.IssueCloseRequest,
	read *verifiedCloseCheckRead, held core.IssueCloseRecord,
) (bool, error) {
	if before.Status != "done" && c.Expected == int64(before.LastSeq) {
		blockers, err := s.VerifiedCloseBlockers(ctx, tx, before, read, c.Sees, c.Inclusions, nil)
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
	checks        []IssueCloseCheckDelivery
	reason        string
	reasonDetails []core.CloseReasonDetail
}

func (block closeBlock) Blocker() IssueCloseBlocker {
	keys := block.keys
	if keys == nil {
		keys = []string{}
	}
	return IssueCloseBlocker{Rule: block.code.Name(), Keys: keys, Count: len(keys), Checks: block.checks}
}

func closeBlockers(ctx context.Context, q pgx.Tx, before model.Issue, read *verifiedCloseCheckRead, sees func(string) bool,
	inclusions map[workflowstore.MergeInclusion]bool,
	verification *IssueCloseVerification,
) ([]closeBlock, error) {
	checks := read.checks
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
		reason := fmt.Sprintf("%s stays open: its pull requests %s are still open.", before.Key, strings.Join(open, ", "))
		if refusals := workflow.MergeBindingRefusals(); len(refusals) != 0 {
			reason += " " + strings.Join(refusals, " ")
		}
		blocks = append(blocks, closeBlock{code: apicode.ClosePullRequestOpen, keys: open, reason: reason})
	}
	missing, deliveryReasons, unchanged := undeliveredPlannedMerges(workflow)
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
	case len(checks) == 0 && !unchanged:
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
	merges := selectedCloseCheckMerges(workflow, workflow.TaskCloseMerge)
	if verification != nil {
		verification.Deliveries, err = verificationDeliveries(ctx, read, workflow, merges, verification.Selection)
		if err != nil {
			return nil, err
		}
	}
	failed, pending, err := closeCheckVerdicts(ctx, read, merges)
	if err != nil {
		return nil, err
	}
	if err := addPendingAuthoredCloseChecks(ctx, q, workflow, checks, &pending); err != nil {
		return nil, err
	}
	if len(failed.keys) > 0 {
		blocks = append(blocks, closeBlock{code: apicode.CloseCheckFailed, keys: failed.keys, checks: failed.deliveries,
			reason: fmt.Sprintf("%s stays open: its checks %s stand failed.", before.Key, strings.Join(failed.named, ", "))})
	}
	if len(pending.keys) > 0 {
		blocks = append(blocks, closeBlock{code: apicode.CloseCheckPending, keys: pending.keys, checks: pending.deliveries,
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

func undeliveredPlannedMerges(workflow *workflowstore.TaskWorkflow) (missing, reasons []string, unchanged bool) {
	if !workflow.Plan.TaskForm() {
		missing = workflow.UndeliveredPositionalMerges()
		if len(missing) > 0 {
			reasons = []string{fmt.Sprintf("Its planned steps %s have no verified delivery.", strings.Join(missing, ", "))}
		}
		return missing, reasons, false
	}
	var absent, contributions []string
	onlyUnchanged := true
	for _, task := range workflow.Plan.Tasks {
		merges := workflow.EffectiveSeparatelyMerges(task)
		if !merges && !task.ProducesWork() {
			continue
		}
		slot := workflow.Slot(task.TaskKey())
		if slot != nil && slot.Cancelled {
			continue
		}
		delivered := slot != nil && slot.DeliveryReady != nil && *slot.DeliveryReady
		named := workflow.Plan.MergeTaskFor(task)
		if named != nil {
			occurrence := workflow.Slot(named.TaskKey())
			delivered = occurrence != nil && occurrence.DeliveryReady != nil && *occurrence.DeliveryReady
		}
		attempt := workflow.TaskResultAttempt(slot)
		resultUnchanged, pending := workflow.UnchangedTaskResult(task, attempt)
		if resultUnchanged && (!merges || delivered) {
			unchanged = unchanged || merges
			continue
		}
		onlyUnchanged = false
		if !merges || named != nil && delivered || workflow.TaskCloseMerge(slot) != "" {
			continue
		}
		if len(pending) != 0 {
			contributions = append(contributions, pending...)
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
			if workflow.ReportedPullMergeObserved(attempt) {
				reason := fmt.Sprintf("For task %s, the identity of the reported pull request is not yet known.", task.ID)
				if workflow.UnanchoredLegacyPull(attempt) {
					reason = fmt.Sprintf("For task %s, the identity of the reported pull request is not yet known: its launch recorded no GitHub ids of the pull request.", task.ID)
				}
				reasons = append(reasons, reason)
				continue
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
	slices.Sort(contributions)
	for _, task := range slices.Compact(contributions) {
		if !slices.Contains(missing, task) {
			missing = append(missing, task)
			absent = append(absent, task)
		}
	}
	if len(absent) > 0 {
		reasons = append(reasons, fmt.Sprintf("Its tasks %s have no delivered pull request merge into the default branch with a merge commit.",
			strings.Join(absent, ", ")))
	}
	return missing, reasons, unchanged && onlyUnchanged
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
	read, err := s.compareChecksAsClose(ctx, issue, false, "")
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
	merges       []closeCheckMerge
	coverage     map[[3]string]core.HoldRead
}

// ReadVerifiedCloseChecks reads what a verified close judges the issue's checks from: the checks, compared, and
// which commits of their results hold the merge of each task of the plan. An issue can have far more merged pull
// requests than tasks, and each pair with no stored answer costs a GitHub call, so it asks about no other merge.
// The close can itself record that a merge includes its task's report, so that merge counts here before that.
func (s *Server) ReadVerifiedCloseChecks(ctx context.Context, issueKey string) (*verifiedCloseCheckRead, error) {
	return s.compareChecksAsClose(ctx, issueKey, true, "")
}

// ReadCloseChecksWithVerification also reads coverage for the requested Verification deliveries.
func (s *Server) ReadCloseChecksWithVerification(ctx context.Context, issueKey, selection string) (*verifiedCloseCheckRead, error) {
	return s.compareChecksAsClose(ctx, issueKey, true, selection)
}

func (s *Server) compareChecksAsClose(ctx context.Context, issueKey string, atDeliveries bool, selection string) (*verifiedCloseCheckRead, error) {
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
	if err := reader.PrepareAnswers(ctx, issueKey, checks, nil); err != nil {
		return nil, err
	}
	for i := range checks {
		if _, err := reader.Answer(ctx, &checks[i]); err != nil {
			return nil, err
		}
	}
	if atDeliveries && slices.ContainsFunc(checks, judgedAtDelivery) {
		read.merges, err = s.readCloseCheckMerges(ctx, issueKey, selection)
		if err != nil {
			return nil, err
		}
		for _, check := range checks {
			for _, merge := range mergesJudging(check, read.merges) {
				reader.ReadCloseDeliveryCoverage(ctx, check, merge.repository, merge.commit)
			}
		}
	}
	read.checks = checks
	read.coverage = reader.HoldAnswers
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
	verification *IssueCloseVerification,
) ([]closeBlock, error) {
	if err := s.confirmVerifiedCloseInputs(ctx, q, issue.Key, read); err != nil {
		return nil, err
	}
	if err := s.confirmCloseCheckComparisons(ctx, q, read.comparisons); err != nil {
		return nil, err
	}
	return closeBlockers(ctx, q, issue, read, sees, inclusions, verification)
}

type closeCheckList struct {
	keys, named []string
	deliveries  []IssueCloseCheckDelivery
}

func (list *closeCheckList) add(check displaymodel.CheckBlock, stands displaymodel.CheckPassStands, delivery *IssueCloseCheckDelivery) {
	if delivery != nil && slices.Contains(list.deliveries, *delivery) {
		return
	}
	if !slices.Contains(list.keys, check.BlockID) {
		list.keys = append(list.keys, check.BlockID)
	}
	name := check.BlockID
	if delivery != nil {
		list.deliveries = append(list.deliveries, *delivery)
		if delivery.PullRequest != 0 {
			name += fmt.Sprintf(" for %s#%d", delivery.Repository, delivery.PullRequest)
		}
		name += " at " + delivery.MergeCommit
	}
	list.named = append(list.named, name+" ("+strings.Trim(stands.Answer+", "+stands.Reason, ", ")+")")
}

type closeCheckMerge struct {
	repository, branch, commit string
	pull                       int
}

func (merge closeCheckMerge) key() [2]string {
	return [2]string{strings.ToLower(merge.repository), merge.commit}
}

func judgedAtDelivery(check displaymodel.CheckBlock) bool {
	return check.When == checkkit.CheckWhenAfterMerge || check.When == checkkit.CheckWhenDefaultBranch
}

func mergesJudging(check displaymodel.CheckBlock, merges []closeCheckMerge) []closeCheckMerge {
	if !judgedAtDelivery(check) {
		return nil
	}
	scope := checkkit.CiRepoScope(check)
	if scope == "" && checkkit.ReadsTheLiveDeploy(check) {
		scope = check.Repo
	}
	if scope == "" {
		return merges
	}
	return slices.DeleteFunc(slices.Clone(merges), func(merge closeCheckMerge) bool {
		return !strings.EqualFold(scope, merge.repository)
	})
}

func (s *Server) readCloseCheckMerges(ctx context.Context, issueKey, selection string) ([]closeCheckMerge, error) {
	var merges []closeCheckMerge
	err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		merges = selectedCloseCheckMerges(workflow, workflow.ExpectedTaskCloseMerge)
		if selection != "" {
			merges = verificationCloseMerges(workflow, merges, selection)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the delivered merges of %s: %w", issueKey, err)
	}
	return merges, nil
}

func selectedCloseCheckMerges(workflow *workflowstore.TaskWorkflow, mergeOf func(*workflowstore.TaskSlot) string) []closeCheckMerge {
	if !workflow.Plan.TaskForm() {
		return nil
	}
	var merges []closeCheckMerge
	seen := make(map[[2]string]bool)
	for _, task := range workflow.Plan.Tasks {
		if !workflow.EffectiveSeparatelyMerges(task) {
			continue
		}
		slot := workflow.Slot(task.TaskKey())
		if slot == nil || slot.Cancelled {
			continue
		}
		commit := mergeOf(slot)
		if commit == "" {
			continue
		}
		attempt := workflow.TaskResultAttempt(slot)
		pull := workflow.DeliveryPull(attempt)
		if pull == nil {
			pull = workflow.ReportedPull(attempt)
		}
		merge := closeCheckMerge{repository: workflow.TaskSourceRepository(task), commit: commit}
		if pull != nil {
			merge.repository, merge.branch, merge.pull = pull.Repository, pull.Base, pull.Number
		}
		if key := merge.key(); !seen[key] {
			seen[key] = true
			merges = append(merges, merge)
		}
	}
	return merges
}

func addPendingAuthoredCloseChecks(ctx context.Context, q core.Queryer, workflow *workflowstore.TaskWorkflow,
	checks []displaymodel.CheckBlock, pending *closeCheckList,
) error {
	if len(checks) == 0 || !workflow.Plan.TaskForm() {
		return nil
	}
	for _, task := range workflow.Plan.Tasks {
		slot := workflow.Slot(task.TaskKey())
		if slot == nil || slot.Cancelled {
			continue
		}
		attempt := workflow.TaskResultAttempt(slot)
		assigned := task.Check
		if attempt != nil {
			assigned = attempt.Definition.Check
		}
		if assigned == nil {
			continue
		}
		i := slices.IndexFunc(checks, func(check displaymodel.CheckBlock) bool {
			return assigned.Issue == check.IssueKey && assigned.Artifact == check.ArtifactID && assigned.Block == check.BlockID
		})
		if i < 0 {
			continue
		}
		delivery, err := workflow.AuthoredCheckDelivery(ctx, q, *assigned)
		if err != nil {
			return err
		}
		if delivery == nil || authoredClosePassStands(workflow, checks[i], attempt, *delivery) {
			continue
		}
		pending.add(checks[i], displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: "the assigned task has no standing pass"},
			&IssueCloseCheckDelivery{Check: assigned.Block, Repository: delivery.Repository, PullRequest: delivery.PullRequest, MergeCommit: delivery.Revision})
	}
	return nil
}

func authoredClosePassStands(workflow *workflowstore.TaskWorkflow, check displaymodel.CheckBlock,
	attempt *workflowstore.TaskAttempt, delivery report.TaskDependencyResult,
) bool {
	if attempt == nil || !attempt.PassStands || attempt.Report == nil || attempt.Report.Commit != delivery.Revision {
		return false
	}
	bound := report.CheckDelivery(attempt.Definition.DependencyInputs)
	if bound == nil || *bound != delivery {
		return false
	}
	recorder := workflow.AuthoredCheckRecorder(attempt)
	if recorder == "" {
		return false
	}
	assigned := attempt.Definition.Check
	check.Results = slices.DeleteFunc(slices.Clone(check.Results), func(result displaymodel.CheckResult) bool {
		return result.Session != recorder || result.CIAbsent || result.IssueKey != workflow.Issue ||
			result.CheckIssueKey != assigned.Issue || result.CommitSHA != delivery.Revision ||
			result.CheckVersion != assigned.BlockVersion && result.CheckSHA256 != assigned.Words
	})
	return checkkit.ClosePassAtDelivery(check, delivery.Repository, "", delivery.Revision, nil).Answer == model.PassStandsYes
}

func closeCheckVerdicts(ctx context.Context, read *verifiedCloseCheckRead, merges []closeCheckMerge) (failed, pending closeCheckList, err error) {
	add := func(check displaymodel.CheckBlock, stands displaymodel.CheckPassStands, delivery *IssueCloseCheckDelivery) {
		switch {
		case stands.Answer == model.PassStandsYes:
		case stands.Reason == model.PassStandsReasonFail || slices.ContainsFunc(stands.Subjects, func(subject model.PassStandsSubject) bool {
			return subject.Reason == model.PassSubjectReasonFail
		}):
			failed.add(check, stands, delivery)
		default:
			pending.add(check, stands, delivery)
		}
	}
	for _, check := range read.checks {
		judging := mergesJudging(check, merges)
		for _, merge := range judging {
			if !read.covers(merge) {
				return closeCheckList{}, closeCheckList{}, core.ErrStaleCloseChecks
			}
			subject := &IssueCloseCheckDelivery{
				Check: check.BlockID, Repository: merge.repository, PullRequest: merge.pull, MergeCommit: merge.commit,
			}
			stands := checkkit.ClosePassAtDelivery(check, merge.repository, merge.branch, merge.commit, read.coverage)
			subject.ResultID = newestOutstandingResult(ctx, check, stands)
			add(check, stands, subject)
		}
		if len(judging) == 0 {
			add(check, check.PassStands, nil)
		}
	}
	return failed, pending, nil
}

func (read *verifiedCloseCheckRead) covers(merge closeCheckMerge) bool {
	return slices.ContainsFunc(read.merges, func(covered closeCheckMerge) bool { return covered.key() == merge.key() })
}

func checkAppliesAtDelivery(check displaymodel.CheckBlock, merge closeCheckMerge) bool {
	return len(mergesJudging(check, []closeCheckMerge{merge})) != 0
}

func newestOutstandingResult(ctx context.Context, check displaymodel.CheckBlock, stands displaymodel.CheckPassStands) string {
	withheld := core.WithheldResults(ctx, check.Results)
	for _, result := range check.Results {
		if !withheld[result.ID] && slices.Contains(stands.Results, result.ID) {
			return result.ID
		}
	}
	for _, id := range stands.Results {
		if !withheld[id] {
			return id
		}
	}
	return ""
}

func verificationCloseMerges(workflow *workflowstore.TaskWorkflow, merges []closeCheckMerge, selection string) []closeCheckMerge {
	if !workflow.Plan.TaskForm() || selection == "all" {
		for _, pull := range workflow.PullRequestsForClose() {
			if commit := workflow.DeliveryMerge(&pull); commit != "" {
				merge := closeCheckMerge{repository: pull.Repository, branch: pull.Base, pull: pull.Number, commit: commit}
				if !slices.Contains(merges, merge) {
					merges = append(merges, merge)
				}
			}
		}
	}
	return merges
}

func verificationDeliveries(ctx context.Context, read *verifiedCloseCheckRead, workflow *workflowstore.TaskWorkflow, merges []closeCheckMerge, selection string) ([]IssueCloseVerificationDelivery, error) {
	merges = verificationCloseMerges(workflow, merges, selection)
	if len(merges) == 0 {
		return nil, nil
	}
	deliveries := []IssueCloseVerificationDelivery{}
	for _, merge := range merges {
		if !read.covers(merge) && slices.ContainsFunc(read.checks, func(check displaymodel.CheckBlock) bool { return checkAppliesAtDelivery(check, merge) }) {
			return nil, core.ErrStaleCloseChecks
		}
		selected := selection == "all"
		if !selected {
			for _, check := range read.checks {
				if !checkAppliesAtDelivery(check, merge) {
					continue
				}
				for _, result := range core.SeenResults(ctx, check.Results) {
					if result.ID != selection {
						continue
					}
					switch checkkit.CloseResultDeliveryCoverage(check, result, merge.repository, merge.commit, read.coverage) {
					case delivery.Holds:
						selected = true
					case delivery.HoldUnknown:
						return nil, fmt.Errorf("read whether check result %s on %s in %s contains merge %s", result.ID, result.CommitSHA, merge.repository, merge.commit)
					}
				}
			}
		}
		if !selected {
			continue
		}
		answer := IssueCloseVerificationDelivery{
			Repository: merge.repository, PullRequest: merge.pull, MergeCommit: merge.commit, Checks: []IssueOutstandingCheck{},
		}
		for _, check := range read.checks {
			if !checkAppliesAtDelivery(check, merge) {
				continue
			}
			if err := checkkit.CloseDeliveryCoverageError(check, merge.repository, merge.commit, read.coverage); err != nil {
				return nil, err
			}
			if !answer.HasResult {
				answer.HasResult = slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
					return !strings.HasPrefix(result.ID, core.CiResultIDPrefix) &&
						checkkit.CloseResultDeliveryCoverage(check, result, merge.repository, merge.commit, read.coverage) == delivery.Holds
				})
			}
			stands := checkkit.ClosePassAtDelivery(check, merge.repository, merge.branch, merge.commit, read.coverage)
			if stands.Answer != model.PassStandsYes {
				answer.Checks = append(answer.Checks, IssueOutstandingCheck{Check: check.BlockID, ResultID: newestOutstandingResult(ctx, check, stands)})
			}
		}
		deliveries = append(deliveries, answer)
	}
	return deliveries, nil
}
