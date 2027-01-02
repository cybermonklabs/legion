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
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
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

type CloseDecisionDetails struct {
	Verification   *IssueCloseVerification
	HeldChildReady bool
}

type IssueCloseVerificationDelivery struct {
	Repository            string                  `json:"repository"`
	PullRequest           int                     `json:"pull_request,omitempty" minimum:"1"`
	MergeCommit           string                  `json:"merge_commit"`
	HasResult             bool                    `json:"has_result" description:"A current recorded result of an applicable check tested a build containing this merge."`
	AssignedChecksPending bool                    `json:"assigned_checks_pending" description:"At least one check assigned to this delivery has not settled."`
	Checks                []IssueOutstandingCheck `json:"checks" nullable:"false"`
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
		blockers, err := s.VerifiedCloseBlockers(ctx, tx, before, read, c.Sees, c.Inclusions, true, nil)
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
		blockers, err := s.VerifiedCloseBlockers(ctx, tx, before, read, c.Sees, c.Inclusions, true, nil)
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
	inclusions map[workflowstore.MergeInclusion]bool, writing bool, details *CloseDecisionDetails,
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
	var heldChild bool
	var childProofs []heldChildCloseProof
	var childUnproved []string
	if before.Parent != nil && heldPlanlessChild(workflow) {
		heldChild, childProofs, childUnproved, err = readHeldChildCloseProofs(ctx, q, workflow)
		if err != nil {
			return nil, err
		}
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
	missing, deliveryReasons := undeliveredPlannedMerges(workflow)
	var deliveryBlock *closeBlock
	switch {
	case len(missing) > 0:
		deliveryBlock = &closeBlock{code: apicode.CloseDeliveryMissing, keys: missing,
			reason: fmt.Sprintf("%s stays open: %s", before.Key, strings.Join(deliveryReasons, " "))}
	case heldChild && (len(childProofs) == 0 || len(childUnproved) != 0):
		deliveryBlock = &closeBlock{code: apicode.CloseDeliveryMissing, keys: childUnproved,
			reason: fmt.Sprintf("%s stays open: its pull request delivery into a protected branch is not verified.", before.Key)}
	case heldChild || protected:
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
	merges := selectedCloseCheckMerges(workflow, workflow.TaskCloseMerge)
	assigned, err := readAuthoredCloseChecks(ctx, q, workflow, writing)
	if err != nil {
		return nil, err
	}
	if details != nil && details.Verification != nil {
		verification := details.Verification
		verification.Deliveries, err = verificationDeliveries(read, workflow, merges, assigned, verification.Selection)
		if err != nil {
			return nil, err
		}
	}
	if heldChild {
		for _, proof := range childProofs {
			merge := proof.merge()
			compared := slices.Contains(read.heldChildProofs, proof)
			for _, check := range checks {
				if !checkAppliesAtDelivery(check, merge) {
					continue
				}
				if !compared {
					return nil, core.ErrStaleCloseChecks
				}
				if err := checkkit.CloseDeliveryCoverageError(check, merge.repository, merge.commit, read.coverage); err != nil {
					return nil, err
				}
			}
			if !slices.Contains(merges, merge) {
				merges = append(merges, merge)
			}
		}
	}
	failed, pending, err := closeCheckVerdicts(read, merges, assigned)
	if err != nil {
		return nil, err
	}
	if len(failed.keys) > 0 {
		blocks = append(blocks, closeBlock{code: apicode.CloseCheckFailed, keys: failed.keys, checks: failed.deliveries,
			reason: fmt.Sprintf("%s stays open: its checks %s stand failed.", before.Key, strings.Join(failed.named, ", "))})
	}
	if len(pending.keys) > 0 {
		blocks = append(blocks, closeBlock{code: apicode.CloseCheckPending, keys: pending.keys, checks: pending.deliveries,
			reason: fmt.Sprintf("%s stays open: its checks %s have no standing pass.", before.Key, strings.Join(pending.named, ", "))})
	} else if heldChild && deliveryBlock == nil &&
		(read.inputs.ApprovedVersion == 0 || slices.ContainsFunc(merges, func(merge closeCheckMerge) bool {
			return !slices.ContainsFunc(checks, func(check displaymodel.CheckBlock) bool {
				return checkAppliesAtDelivery(check, merge) && hasRecordedCloseResult(check, merge, read.coverage)
			})
		})) {
		blocks = append(blocks, closeBlock{code: apicode.CloseCheckPending,
			reason: fmt.Sprintf("%s stays open: its protected delivery needs a result of its approved Verification checks.", before.Key)})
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
	if details != nil {
		details.HeldChildReady = heldChild && len(blocks) == 0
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
		if !workflow.EffectiveSeparatelyMerges(task) {
			continue
		}
		slot := workflow.Slot(task.TaskKey())
		if merge := workflow.Plan.MergeTaskFor(task); merge != nil {
			if occurrence := workflow.Slot(merge.TaskKey()); occurrence != nil && occurrence.DeliveryReady != nil && *occurrence.DeliveryReady {
				continue
			}
		}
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
	if len(absent) > 0 {
		reasons = append(reasons, fmt.Sprintf("Its tasks %s have no delivered pull request merge into the default branch with a merge commit.",
			strings.Join(absent, ", ")))
	}
	return missing, reasons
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
	inputs          core.CloseCheckInputs
	comparisons     core.CloseCheckComparisons
	exactCommits    map[[3]string]delivery.BranchAnswer
	confirmed       map[[3]string]bool
	checks          []displaymodel.CheckBlock
	merges          []closeCheckMerge
	heldChildProofs []heldChildCloseProof
	coverage        map[[3]string]core.HoldRead
}

// ReadVerifiedCloseChecks reads what a verified close judges the issue's checks from: the checks, compared, and
// which commits of their results hold each selected delivery. A protected delivery of a held child
// can count without a task receipt; other unplanned merges are read only for a verification view.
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
		read.merges, read.heldChildProofs, err = s.readCloseCheckMerges(ctx, issueKey, selection)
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
	sees func(string) bool, inclusions map[workflowstore.MergeInclusion]bool, writing bool, details *CloseDecisionDetails,
) ([]closeBlock, error) {
	if err := s.confirmVerifiedCloseInputs(ctx, q, issue.Key, read); err != nil {
		return nil, err
	}
	if err := s.confirmCloseCheckComparisons(ctx, q, read.comparisons); err != nil {
		return nil, err
	}
	return closeBlockers(ctx, q, issue, read, sees, inclusions, writing, details)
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

type heldChildCloseProof struct {
	sourceRepo string
	sourcePull int
	workflowstore.UnplannedDelivery
}

func (proof heldChildCloseProof) merge() closeCheckMerge {
	return closeCheckMerge{repository: proof.Repository, branch: proof.Branch, pull: proof.PullRequest, commit: proof.Merge}
}

func heldPlanlessChild(workflow *workflowstore.TaskWorkflow) bool {
	return workflow.Status == "backlog" && workflow.Plan == nil
}

func readHeldChildCloseProofs(ctx context.Context, q store.Queryer, workflow *workflowstore.TaskWorkflow) (applies bool, proofs []heldChildCloseProof, missing []string, err error) {
	pulls := workflow.PullRequestsForClose()
	rows, err := q.Query(ctx, `
		select distinct lower(parts[1] || '/' || parts[2]), parts[3]::int
		from issue_external_links x
		cross join lateral regexp_match(x.url, $2) as link(parts)
		where x.issue_key = $1 and parts[2] not in ('.', '..')
		order by 1, 2`, workflow.Issue, refs.PullRequestURLPattern)
	if err != nil {
		return false, nil, nil, err
	}
	links, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (delivery.LinkedPullRequest, error) {
		var link delivery.LinkedPullRequest
		err := row.Scan(&link.Repo, &link.Number)
		return link, err
	})
	if err != nil {
		return false, nil, nil, err
	}
	applies = len(links) != 0 || slices.ContainsFunc(pulls, func(pull workflowstore.TaskPull) bool {
		return pull.State == "open" || pull.State == "merged"
	})
	if !applies || len(workflow.Attempts) != 0 || workflow.PlanCustody.Attempt != "" {
		return applies, nil, nil, nil
	}
	for _, link := range links {
		if !slices.ContainsFunc(pulls, func(pull workflowstore.TaskPull) bool {
			return pull.Number == link.Number && strings.EqualFold(pull.Repository, link.Repo)
		}) {
			missing = append(missing, fmt.Sprintf("%s#%d", link.Repo, link.Number))
		}
	}
	for _, pull := range pulls {
		if pull.State != "merged" {
			continue
		}
		proof, err := workflow.UnplannedCloseDelivery(ctx, q, &pull)
		if err != nil {
			return false, nil, nil, err
		}
		if proof == nil {
			missing = append(missing, fmt.Sprintf("%s#%d", pull.Repository, pull.Number))
		} else {
			proofs = append(proofs, heldChildCloseProof{sourceRepo: pull.Repository, sourcePull: pull.Number, UnplannedDelivery: *proof})
		}
	}
	return true, proofs, missing, nil
}

func lockHeldChildCloseProofs(ctx context.Context, tx pgx.Tx, proofs []heldChildCloseProof) error {
	if len(proofs) == 0 {
		return nil
	}
	repositories := make([]string, 0, 2*len(proofs))
	pulls := make([]int, 0, 2*len(proofs))
	identities := make([]store.PullRequestObservationID, 0, len(proofs))
	for _, proof := range proofs {
		repositories = append(repositories, proof.sourceRepo, proof.Repository)
		pulls = append(pulls, proof.sourcePull, proof.PullRequest)
		identities = append(identities, store.PullRequestObservationID{Repository: proof.SourceRepoID, PullRequest: proof.SourceID})
	}
	if err := delivery.LockRepositoryDeliveryReads(ctx, tx, repositories); err != nil {
		return err
	}
	if _, err := advisorystore.LockPullRequestLinkReadPairs(repositories, pulls).Exec(ctx, tx); err != nil {
		return err
	}
	return store.LockPullRequestObservations(ctx, tx, identities...)
}

func (s *Server) readCloseCheckMerges(ctx context.Context, issueKey, selection string) ([]closeCheckMerge, []heldChildCloseProof, error) {
	var merges []closeCheckMerge
	var proofs []heldChildCloseProof
	err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		merges = selectedCloseCheckMerges(workflow, workflow.ExpectedTaskCloseMerge)
		if heldPlanlessChild(workflow) {
			var hasParent bool
			if err := tx.QueryRow(ctx, `select parent_key is not null from issues where key = $1`, issueKey).Scan(&hasParent); err != nil {
				return err
			}
			if hasParent {
				_, proofs, _, err = readHeldChildCloseProofs(ctx, tx, workflow)
				if err != nil {
					return err
				}
				for _, proof := range proofs {
					merge := proof.merge()
					if !slices.Contains(merges, merge) {
						merges = append(merges, merge)
					}
				}
			}
		}
		if selection != "" {
			merges = verificationCloseMerges(workflow, merges, selection)
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("read the delivered merges of %s: %w", issueKey, err)
	}
	return merges, proofs, nil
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

type authoredCloseCheck struct {
	check    report.PlanCheck
	delivery report.TaskDependencyResult
	decision report.TaskDecision
	resultID string
}

func (assigned authoredCloseCheck) at(merge closeCheckMerge) bool {
	return assigned.delivery.Revision == merge.commit && assigned.delivery.PullRequest == merge.pull &&
		strings.EqualFold(assigned.delivery.Repository, merge.repository)
}

func hasAuthoredCloseCheck(assigned []authoredCloseCheck, check displaymodel.CheckBlock, merge closeCheckMerge) bool {
	return slices.ContainsFunc(assigned, func(work authoredCloseCheck) bool {
		return work.at(merge) && work.check.Artifact == check.ArtifactID && work.check.Issue == check.IssueKey &&
			work.check.Block == check.BlockID && (work.check.BlockVersion == check.Version || work.check.Words == check.SHA256)
	})
}

func readAuthoredCloseChecks(ctx context.Context, q core.Queryer, workflow *workflowstore.TaskWorkflow, writing bool) ([]authoredCloseCheck, error) {
	if !workflow.Plan.TaskForm() {
		return nil, nil
	}
	var result []authoredCloseCheck
	for _, task := range workflow.Plan.Tasks {
		slot := workflow.Slot(task.TaskKey())
		if slot == nil || slot.Cancelled {
			continue
		}
		attempt := workflow.TaskResultAttempt(slot)
		assigned := task.Check
		var bound *report.TaskDependencyResult
		if attempt != nil {
			assigned = attempt.Definition.Check
			bound = report.CheckDelivery(attempt.Definition.DependencyInputs)
		}
		if assigned == nil {
			continue
		}
		delivery, err := workflow.AuthoredCheckDelivery(ctx, q, *assigned, bound)
		if err != nil {
			return nil, err
		}
		if delivery == nil {
			continue
		}
		decision, id, err := authoredCloseDecision(ctx, q, workflow, attempt, bound, *delivery, writing)
		if err != nil {
			return nil, err
		}
		result = append(result, authoredCloseCheck{check: *assigned, delivery: *delivery, decision: decision, resultID: id})
	}
	return result, nil
}

func authoredCloseDecision(ctx context.Context, q core.Queryer, workflow *workflowstore.TaskWorkflow,
	attempt *workflowstore.TaskAttempt, bound *report.TaskDependencyResult, delivery report.TaskDependencyResult, writing bool,
) (report.TaskDecision, string, error) {
	if attempt == nil || attempt.Report == nil || attempt.Report.Commit != delivery.Revision || bound == nil || *bound != delivery {
		return report.TaskWaiting, "", nil
	}
	switch attempt.Decision {
	case report.TaskPass:
		if !attempt.PassStands {
			return report.TaskWaiting, "", nil
		}
	case report.TaskFail:
	default:
		return report.TaskWaiting, "", nil
	}
	recorder := workflow.AuthoredCheckRecorder(attempt)
	if recorder == "" {
		return report.TaskWaiting, "", nil
	}
	assigned := attempt.Definition.Check
	if writing && assigned.Issue != workflow.Issue {
		// An ancestor's result can be withdrawn under its owner lock alone. The closing
		// issue is already locked, so do not wait on a writer that may need both issues.
		held, err := store.TryLockOwners(ctx, q, store.IssueOwner(assigned.Issue))
		if err != nil {
			return "", "", err
		}
		if len(held) == 0 {
			return "", "", core.ErrStaleCloseChecks
		}
	}
	decision, result, err := checkkit.AuthoredCheckDecision(ctx, q, workflow.Issue, recorder, *assigned, delivery)
	if decision != attempt.Decision {
		return report.TaskWaiting, "", err
	}
	return decision, result, err
}

func closeCheckVerdicts(read *verifiedCloseCheckRead, merges []closeCheckMerge, assigned []authoredCloseCheck) (failed, pending closeCheckList, err error) {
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
			if hasAuthoredCloseCheck(assigned, check, merge) {
				continue
			}
			subject := &IssueCloseCheckDelivery{
				Check: check.BlockID, Repository: merge.repository, PullRequest: merge.pull, MergeCommit: merge.commit,
			}
			stands := checkkit.ClosePassAtDelivery(check, merge.repository, merge.branch, merge.commit, read.coverage)
			subject.ResultID = newestOutstandingResult(check, stands)
			add(check, stands, subject)
		}
		if len(judging) == 0 {
			add(check, check.PassStands, nil)
		}
	}
	for _, work := range assigned {
		if work.decision == report.TaskPass {
			continue
		}
		check := displaymodel.CheckBlock{BlockID: work.check.Block}
		subject := &IssueCloseCheckDelivery{Check: work.check.Block, Repository: work.delivery.Repository,
			PullRequest: work.delivery.PullRequest, MergeCommit: work.delivery.Revision, ResultID: work.resultID}
		if work.decision == report.TaskFail {
			add(check, displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: model.PassStandsReasonFail}, subject)
		} else {
			pending.add(check, displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: "the assigned task has no standing pass"}, subject)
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

func newestOutstandingResult(check displaymodel.CheckBlock, stands displaymodel.CheckPassStands) string {
	for _, result := range check.Results {
		if slices.Contains(stands.Results, result.ID) {
			return result.ID
		}
	}
	if len(stands.Results) != 0 {
		return stands.Results[0]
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

func verificationDeliveries(read *verifiedCloseCheckRead, workflow *workflowstore.TaskWorkflow, merges []closeCheckMerge, assigned []authoredCloseCheck, selection string) ([]IssueCloseVerificationDelivery, error) {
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
				for _, result := range check.Results {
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
			if hasAuthoredCloseCheck(assigned, check, merge) {
				continue
			}
			stands := checkkit.ClosePassAtDelivery(check, merge.repository, merge.branch, merge.commit, read.coverage)
			if stands.Answer != model.PassStandsYes {
				answer.Checks = append(answer.Checks, IssueOutstandingCheck{Check: check.BlockID, ResultID: newestOutstandingResult(check, stands)})
			}
		}
		for _, work := range assigned {
			if !work.at(merge) || work.decision == report.TaskPass {
				continue
			}
			answer.AssignedChecksPending = answer.AssignedChecksPending || work.decision == report.TaskWaiting
			check := IssueOutstandingCheck{Check: work.check.Block, ResultID: work.resultID}
			if !slices.Contains(answer.Checks, check) {
				answer.Checks = append(answer.Checks, check)
			}
		}
		deliveries = append(deliveries, answer)
	}
	return deliveries, nil
}

func hasRecordedCloseResult(check displaymodel.CheckBlock, merge closeCheckMerge, coverage map[[3]string]core.HoldRead) bool {
	return slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
		return result.Retracted == nil && !strings.HasPrefix(result.ID, core.CiResultIDPrefix) &&
			checkkit.CloseResultDeliveryCoverage(check, result, merge.repository, merge.commit, coverage) == delivery.Holds
	})
}
