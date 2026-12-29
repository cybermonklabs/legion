package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type issueCloseInput struct {
	RequestID        string  `json:"request_id" required:"true" format:"uuid"`
	ExpectedRevision *int64  `json:"expected_revision" required:"true" minimum:"0"`
	Reason           *string `json:"reason,omitempty"`
}

type issueCloseActor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

const (
	closeOutcomeClosed        = "closed"
	closeOutcomeAlreadyClosed = "already_closed"
	closeOutcomeRefused       = "refused"
)

type issueCloseRecord struct {
	Issue            string          `json:"issue"`
	RequestID        string          `json:"request_id" format:"uuid"`
	ExpectedRevision int64           `json:"expected_revision" minimum:"0"`
	Actor            issueCloseActor `json:"actor"`
	Outcome          string          `json:"outcome" enum:"closed,already_closed,refused"`
	Code             *string         `json:"code" enum:"CLOSE_REVISION_STALE,CLOSE_CHILD_OPEN,CLOSE_PULL_REQUEST_OPEN,CLOSE_DELIVERY_MISSING,CLOSE_CHECK_FAILED,CLOSE_CHECK_PENDING,CLOSE_DEFECT_OPEN,CLOSE_ASK_OPEN"`
	Reason           string          `json:"reason"`
	Revision         int64           `json:"revision" minimum:"0"`
	AnsweredAt       time.Time       `json:"answered_at"`
	reasonDetails    []closeReasonDetail
	requestReason    string
}

type closeReasonDetail struct {
	Key      string               `json:"key,omitempty"`
	Project  string               `json:"project,omitempty"`
	Delivery *closeDeliveryReason `json:"delivery,omitempty"`
}

type closeDeliveryReason struct {
	Base                   string              `json:"base"`
	Joins                  []closeDeliveryJoin `json:"joins"`
	UnknownDefaultBranches []string            `json:"unknown_default_branches,omitempty"`
}

type closeDeliveryJoin struct {
	Input   string  `json:"input"`
	Pull    string  `json:"pull"`
	Project *string `json:"project"`
}

type issueCloseRefusalBody struct {
	issueCloseRecord
	Error string `json:"error"`
}

type issueCloseBlocker struct {
	Rule  string   `json:"rule" enum:"CLOSE_CHILD_OPEN,CLOSE_PULL_REQUEST_OPEN,CLOSE_DELIVERY_MISSING,CLOSE_CHECK_FAILED,CLOSE_CHECK_PENDING,CLOSE_DEFECT_OPEN,CLOSE_ASK_OPEN"`
	Keys  []string `json:"keys" nullable:"false"`
	Count int      `json:"count" minimum:"0"`
}

type issueCloseState struct {
	Issue          string              `json:"issue"`
	Revision       int64               `json:"revision" minimum:"0"`
	State          string              `json:"state" enum:"open,closed"`
	Blockers       []issueCloseBlocker `json:"blockers" nullable:"false"`
	Disposition    *string             `json:"disposition" enum:"verified,ordinary,cancelled"`
	CloseRequestID *string             `json:"close_request_id" format:"uuid"`
	CloseSequence  int64               `json:"close_sequence,omitempty" minimum:"1"`
	FoldedInto     string              `json:"folded_into,omitempty"`
	Reason         string              `json:"reason,omitempty"`
	Request        *issueCloseRecord   `json:"request"`
}

var (
	closeInputRefusal        = apicode.Refusal{Condition: apicode.CloseInputInvalid, Code: apicode.CloseInput}
	closeCallerRefusal       = apicode.Refusal{Condition: apicode.CloseCallerNotPermitted, Code: apicode.CloseCallerForbidden}
	closeRequestRefusal      = apicode.Refusal{Condition: apicode.CloseRequestChanged, Code: apicode.CloseRequestReused}
	closeRevisionRefusal     = apicode.Refusal{Condition: apicode.CloseRevisionMoved, Code: apicode.CloseRevisionStale}
	closeChildRefusal        = apicode.Refusal{Condition: apicode.CloseChildNotDone, Code: apicode.CloseChildOpen}
	closePullRequestRefusal  = apicode.Refusal{Condition: apicode.ClosePullRequestStillOpen, Code: apicode.ClosePullRequestOpen}
	closeDeliveryRefusal     = apicode.Refusal{Condition: apicode.CloseDeliveryAbsent, Code: apicode.CloseDeliveryMissing}
	closeCheckFailedRefusal  = apicode.Refusal{Condition: apicode.CloseCheckStandsFailed, Code: apicode.CloseCheckFailed}
	closeCheckPendingRefusal = apicode.Refusal{Condition: apicode.CloseCheckNotPassed, Code: apicode.CloseCheckPending}
	closeDefectRefusal       = apicode.Refusal{Condition: apicode.CloseDefectRecorded, Code: apicode.CloseDefectOpen}
	closeAskRefusal          = apicode.Refusal{Condition: apicode.CloseAskNotSettled, Code: apicode.CloseAskOpen}
)

func (s *server) writeCloseRecord(w http.ResponseWriter, record issueCloseRecord) {
	if wrapped, ok := w.(*writeRecipientWriter); ok {
		w = wrapped.Unwrap()
	}
	if record.Code == nil {
		WriteJSON(w, http.StatusOK, record)
		return
	}
	WriteJSON(w, http.StatusConflict, issueCloseRefusalBody{issueCloseRecord: record, Error: record.Reason})
}

func closeActorOf(actor model.Actor) issueCloseActor {
	return issueCloseActor{Kind: actor.Kind, ID: actor.ID}
}

const closeRecordColumns = `issue_key, request_id::text, expected_revision, actor->>'kind', actor->>'id', outcome, code, reason, revision, answered_at, children, request_reason`

func scanCloseRecord(row pgx.Row) (issueCloseRecord, error) {
	var record issueCloseRecord
	err := row.Scan(&record.Issue, &record.RequestID, &record.ExpectedRevision, &record.Actor.Kind, &record.Actor.ID,
		&record.Outcome, &record.Code, &record.Reason, &record.Revision, &record.AnsweredAt, &record.reasonDetails, &record.requestReason)
	return record, err
}

func readCloseRecord(ctx context.Context, q queryer, issue, requestID string) (issueCloseRecord, bool, error) {
	record, err := scanCloseRecord(q.QueryRow(ctx, `select `+closeRecordColumns+` from issue_close_requests
		where issue_key = $1 and request_id = $2`, issue, requestID))
	if errors.Is(err, pgx.ErrNoRows) {
		return issueCloseRecord{}, false, nil
	}
	if err != nil {
		return issueCloseRecord{}, false, fmt.Errorf("read close request %s of %s: %w", requestID, issue, err)
	}
	return record, true, nil
}

func readNewestCloseRecord(ctx context.Context, q queryer, issue string) (*issueCloseRecord, error) {
	record, err := scanCloseRecord(q.QueryRow(ctx, `select `+closeRecordColumns+` from issue_close_requests
		where issue_key = $1 order by answered_at desc, request_id desc limit 1`, issue))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the newest close request of %s: %w", issue, err)
	}
	return &record, nil
}

func (c *issueCloseRequest) refuseChangedRequest(held issueCloseRecord) error {
	if held.ExpectedRevision == c.expected && held.Actor == c.actor && held.requestReason == c.reason {
		return nil
	}
	return errorf(apicode.CloseRequestReused, "request_id %s already named a close of %s at revision %d by %s %s: "+
		"a repeated request_id cannot change its request, so this one changed nothing. Send a new request_id.",
		held.RequestID, held.Issue, held.ExpectedRevision, held.Actor.Kind, held.Actor.ID)
}

type issueCloseRequest struct {
	requestID  string
	expected   int64
	actor      issueCloseActor
	reason     string
	parentOnly bool
	cancelled  bool
	inclusions map[workflowstore.MergeInclusion]bool
	sees       func(project string) bool
	record     *issueCloseRecord
}

func (c *issueCloseRequest) needsManagingParent() bool {
	return c != nil && c.parentOnly
}

func (c *issueCloseRequest) authorize(ctx context.Context, q queryer, writer issueWriter, key, project string, parent *string, held issueCloseRecord, found bool) error {
	if !c.parentOnly || found && held.Actor == c.actor && provesManagingCloseSession(writer, project) {
		return nil
	}
	return authorizeManagingParentClose(ctx, q, writer, key, project, parent)
}

var errCloseRequestAnswered = errors.New("another copy of the close request already answered it")

func (c *issueCloseRequest) authorizeAgain(ctx context.Context, q queryer, writer issueWriter, key string, ordinary closeAuthority) error {
	var project string
	var parent *string
	if err := q.QueryRow(ctx, `select project_key, parent_key from issues where key = $1`, key).Scan(&project, &parent); errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	held, found, err := readCloseRecord(ctx, q, key, c.requestID)
	if err != nil {
		return err
	}
	if !found {
		if c.parentOnly {
			return authorizeManagingParentClose(ctx, q, writer, key, project, parent)
		}
		return ordinary(ctx)
	}
	if err := c.authorize(ctx, q, writer, key, project, parent, held, true); err != nil {
		return err
	}
	if err := c.refuseChangedRequest(held); err != nil {
		return err
	}
	c.record = &held
	return errCloseRequestAnswered
}

func (c *issueCloseRequest) mark(actor model.Actor) *model.IssueCloseMark {
	if c == nil {
		return &model.IssueCloseMark{Disposition: model.IssueCloseOrdinary, Actor: actor}
	}
	if c.cancelled {
		return &model.IssueCloseMark{Disposition: model.IssueCloseCancelled, RequestID: &c.requestID, Actor: actor, Reason: c.reason}
	}
	return &model.IssueCloseMark{Disposition: model.IssueCloseVerified, RequestID: &c.requestID, Actor: actor}
}

func (s *server) judgeVerifiedClose(ctx context.Context, tx pgx.Tx, before model.Issue, c *issueCloseRequest,
	read *verifiedCloseCheckRead, writer issueWriter,
) (bool, error) {
	held, found, err := readCloseRecord(ctx, tx, before.Key, c.requestID)
	if err != nil {
		return false, err
	}
	if err := c.authorize(ctx, tx, writer, before.Key, before.Project, before.Parent, held, found); err != nil {
		return false, err
	}
	if found {
		if err := c.refuseChangedRequest(held); err != nil {
			return false, err
		}
		c.record = &held
		return true, nil
	}
	record := issueCloseRecord{Issue: before.Key, RequestID: c.requestID, ExpectedRevision: c.expected, Actor: c.actor,
		Revision: int64(before.LastSeq), requestReason: c.reason}
	switch {
	case before.Status == "done" && (c.reason == "" || c.expected == record.Revision):
		record.Outcome = closeOutcomeAlreadyClosed
	case c.expected != record.Revision:
		result := "stays open"
		if before.Status == "done" {
			result = "is already closed"
		}
		record.refuse(apicode.CloseRevisionStale, fmt.Sprintf("%s %s: its revision is %d, not the %d this close expected. "+
			"Read the issue again and close it at its current revision under a new request_id.", before.Key, result, record.Revision, c.expected))
	default:
		blockers, err := s.verifiedCloseBlockers(ctx, tx, before, read, c.sees, c.inclusions)
		if err != nil {
			return false, err
		}
		if len(blockers) == 0 {
			return false, nil
		}
		if c.reason != "" && blockers[0].code != apicode.CloseChildOpen {
			c.cancelled = true
			return false, nil
		}
		record.refuse(blockers[0].code, blockers[0].reason)
		record.reasonDetails = blockers[0].reasonDetails
	}
	details := record.reasonDetails
	if details == nil {
		details = []closeReasonDetail{}
	}
	if err := tx.QueryRow(ctx, `
		insert into issue_close_requests (issue_key, request_id, expected_revision, actor, outcome, code, reason, revision, children, request_reason)
		values ($1, $2, $3, jsonb_build_object('kind', $4::text, 'id', $5::text), $6, $7, $8, $9, $10, $11)
		returning answered_at
	`, record.Issue, record.RequestID, record.ExpectedRevision, record.Actor.Kind, record.Actor.ID, record.Outcome,
		record.Code, record.Reason, record.Revision, details, record.requestReason).Scan(&record.AnsweredAt); err != nil {
		return false, fmt.Errorf("record close request %s of %s: %w", c.requestID, before.Key, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("record close request %s of %s: %w", c.requestID, before.Key, err)
	}
	c.record = &record
	return true, nil
}

func (record *issueCloseRecord) refuse(code apicode.Code, reason string) {
	name := code.Name()
	record.Outcome, record.Code, record.Reason = closeOutcomeRefused, &name, reason
}

func (c *issueCloseRequest) queueClosed(b *store.WriteBatch, key string) {
	record := issueCloseRecord{Issue: key, RequestID: c.requestID, ExpectedRevision: c.expected, Actor: c.actor,
		Outcome: closeOutcomeClosed, requestReason: c.reason}
	if c.cancelled {
		record.Reason = c.reason
	}
	b.Queue("record the close request", `
		insert into issue_close_requests (issue_key, request_id, expected_revision, actor, outcome, code, reason, revision, request_reason)
		select key, $2, $3, jsonb_build_object('kind', $4::text, 'id', $5::text), $6, null, $7, last_seq, $8 from issues where key = $1
		returning revision, answered_at
	`, key, c.requestID, c.expected, c.actor.Kind, c.actor.ID, closeOutcomeClosed, record.Reason, c.reason).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&record.Revision, &record.AnsweredAt); err != nil {
			return err
		}
		c.record = &record
		return nil
	})
}

type closeBlock struct {
	code          apicode.Code
	keys          []string
	count         int
	reason        string
	reasonDetails []closeReasonDetail
}

func (block closeBlock) blocker() issueCloseBlocker {
	keys := block.keys
	if keys == nil {
		keys = []string{}
	}
	return issueCloseBlocker{Rule: block.code.Name(), Keys: keys, Count: block.count}
}

func namedAndCounted(keys []string, hidden int) string {
	named := strings.Join(keys, ", ")
	switch {
	case hidden == 0:
		return named
	case len(keys) == 0:
		return fmt.Sprintf("%d it cannot name", hidden)
	}
	return fmt.Sprintf("%s and %d more it cannot name", named, hidden)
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
		reason, named := closeChildReason(before.Key, children, sees)
		blocks = append(blocks, closeBlock{code: apicode.CloseChildOpen, keys: named, count: len(children), reason: reason, reasonDetails: children})
	}
	workflow, err := workflowstore.ReadTaskWorkflowForClose(ctx, q, before.Key, inclusions)
	if err != nil {
		return nil, fmt.Errorf("read the delivery of %s: %w", before.Key, err)
	}
	var open, intermediate, unprotected []string
	var waitingForJoin []closeDeliveryJoin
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
				waitingForJoin = append(waitingForJoin, closeDeliveryJoin{Input: name, Pull: joiner})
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
		delivery := closeDeliveryReason{Base: deliveryBlock.reason, Joins: waitingForJoin}
		if len(waitingForJoin) > 0 {
			if err := readCloseJoinProjects(ctx, q, waitingForJoin); err != nil {
				return nil, err
			}
			deliveryBlock.reasonDetails = []closeReasonDetail{{Delivery: &delivery}}
		}
		if len(mergeRepositories) > 0 {
			unknown, err := closeUnknownDefaultBranches(ctx, q, mergeRepositories)
			if err != nil {
				return nil, err
			}
			delivery.UnknownDefaultBranches = unknown
		}
		deliveryBlock.reason = delivery.render(sees)
		blocks = append(blocks, *deliveryBlock)
	}
	failed, pending := closeCheckVerdicts(checks)
	closeProductionChecks(workflow, &failed, &pending)
	if len(failed.keys) > 0 {
		blocks = append(blocks, closeBlock{code: apicode.CloseCheckFailed, keys: failed.keys, count: len(failed.keys),
			reason: fmt.Sprintf("%s stays open: its checks %s stand failed.", before.Key, strings.Join(failed.named, ", "))})
	}
	if len(pending.keys) > 0 {
		blocks = append(blocks, closeBlock{code: apicode.CloseCheckPending, keys: pending.keys, count: len(pending.keys),
			reason: fmt.Sprintf("%s stays open: its checks %s have no standing pass.", before.Key, strings.Join(pending.named, ", "))})
	}
	lateResults, err := retainedCheckDefectIDs(ctx, q, before.Key, nil, false)
	if err != nil {
		return nil, err
	}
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

func closeProductionChecks(workflow *workflowstore.TaskWorkflow, failed, pending *closeCheckList) {
	if !workflow.Plan.TaskForm() {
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
		attempt := workflow.TaskResultAttempt(check)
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

const closeProtectedMergeWait = " Dispatch is waiting for the protected merge."

func readCloseJoinProjects(ctx context.Context, q queryer, joins []closeDeliveryJoin) error {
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

func (delivery closeDeliveryReason) render(sees func(string) bool) string {
	reason := delivery.Base
	if len(delivery.Joins) > 0 {
		var named []string
		hidden := map[string]struct{}{}
		for _, join := range delivery.Joins {
			if join.Project != nil && (*join.Project == "" || sees(*join.Project)) {
				named = append(named, join.Input+" merged through "+join.Pull)
			} else {
				hidden[join.Pull] = struct{}{}
			}
		}
		if len(named) > 0 {
			reason += " " + strings.Join(named, ". ") + "."
		}
		reason += closeJoinWait(len(hidden))
	}
	if len(delivery.UnknownDefaultBranches) > 0 {
		reason += " In Dispatch, no default branch is recorded for " + strings.Join(delivery.UnknownDefaultBranches, ", ") + "."
	}
	return reason
}

func closeJoinWait(hidden int) string {
	switch hidden {
	case 0:
		return closeProtectedMergeWait
	case 1:
		return " Dispatch is waiting for the protected merge of 1 joining pull request it cannot name."
	default:
		return fmt.Sprintf(" Dispatch is waiting for the protected merge of %d joining pull requests it cannot name.", hidden)
	}
}

func legacyCloseDeliveryReason(reason string) string {
	beforeWait, afterWait, waited := strings.Cut(reason, closeProtectedMergeWait)
	if !waited {
		return reason
	}
	base, links, _ := strings.Cut(beforeWait, ". ")
	hidden := map[string]struct{}{}
	for link := range strings.SplitSeq(strings.TrimSuffix(links, "."), ". ") {
		if _, pull, joined := strings.Cut(link, " merged through "); joined {
			hidden[pull] = struct{}{}
		}
	}
	return base + "." + closeJoinWait(len(hidden)) + afterWait
}

func closeUnknownDefaultBranches(ctx context.Context, q queryer, repositories []string) ([]string, error) {
	rows, err := q.Query(ctx, `select distinct named.repo from unnest($1::text[]) named(repo)
		left join merge_window_repositories r on named.repo = r.repo
		left join repository_default_branches b on named.repo = b.repo
		where coalesce(`+store.RepositoryDefaultBranch+`, '') = '' order by named.repo`, repositories)
	if err != nil {
		return nil, fmt.Errorf("read the default branches of the issue's merged pull requests: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func retainedCheckDefectIDs(ctx context.Context, q queryer, issue string, named []string, includeRetracted bool) ([]string, error) {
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
		order by result.event_seq, result.id`, issue, named, model.IssueCloseVerified, closeOutcomeClosed, includeRetracted)
	if err != nil {
		return nil, fmt.Errorf("read the retained verified-close check failures of %s: %w", issue, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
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

func closeAskRule(ctx context.Context, q queryer, key string) ([]string, error) {
	rows, err := q.Query(ctx, `select id::text from asks where issue_key = $1 and state = 'open' order by created_at, id`, key)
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
func openChildren(ctx context.Context, q queryer, key string) ([]closeReasonDetail, error) {
	rows, err := q.Query(ctx, `select key, project_key from issues where parent_key = $1 and status <> 'done' order by key`, key)
	if err != nil {
		return nil, fmt.Errorf("read the open children of %s: %w", key, err)
	}
	children, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (closeReasonDetail, error) {
		var child closeReasonDetail
		return child, row.Scan(&child.Key, &child.Project)
	})
	if err != nil {
		return nil, fmt.Errorf("read the open children of %s: %w", key, err)
	}
	return children, nil
}

func closeChildReason(issue string, children []closeReasonDetail, sees func(string) bool) (string, []string) {
	named := []string{}
	hidden := 0
	for _, child := range children {
		if sees(child.Project) {
			named = append(named, child.Key)
		} else {
			hidden++
		}
	}
	return fmt.Sprintf("%s stays open: its children %s are not done.", issue, namedAndCounted(named, hidden)), named
}

func readerCloseRecord(record issueCloseRecord, sees func(string) bool) issueCloseRecord {
	if record.Code == nil {
		return record
	}
	switch *record.Code {
	case apicode.CloseChildOpen.Name():
		record.Reason, _ = closeChildReason(record.Issue, record.reasonDetails, sees)
	case apicode.CloseDeliveryMissing.Name():
		if len(record.reasonDetails) > 0 && record.reasonDetails[0].Delivery != nil {
			record.Reason = record.reasonDetails[0].Delivery.render(sees)
		} else {
			record.Reason = legacyCloseDeliveryReason(record.Reason)
		}
	}
	return record
}

type verifiedCloseCheckRead struct {
	close        *closeCheckRead
	containing   map[[2]string][]workflowstore.ContainingMerge
	branches     map[delivery.CloseBranchQuery]delivery.BranchAnswer
	exactCommits map[[3]string]delivery.BranchAnswer
	deploys      map[string]closeDeployRead
	checks       []displaymodel.CheckBlock
	mainRefused  bool
}

func (s *server) verifiedCloseChecksOf(ctx context.Context, pool *store.Pool, issueKey string) (closeCheckInputs, []displaymodel.CheckBlock, error) {
	inputs, artifact, err := s.readCloseCheckInputs(ctx, pool, issueKey, true)
	if err != nil || artifact.ID == "" || (inputs.approvalRequired && inputs.approvedVersion == 0) {
		return inputs, nil, err
	}
	checks, err := selectedVerificationChecks(ctx, pool, s.deps.Docs, artifact, nil, inputs.approvedVersion)
	if err != nil || len(checks) == 0 {
		return inputs, nil, err
	}
	results, err := loadCheckResults(ctx, pool, artifact.ID)
	if err != nil {
		return inputs, nil, err
	}
	retractions, err := loadCheckResultRetractions(ctx, pool, artifact.ID)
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

func (s *server) verifiedCloseReader(ctx context.Context, issueKey string, inputs closeCheckInputs) (context.Context, *comparisonReader, func(), error) {
	if githubrate.CallerOf(ctx) == GitHubCaller {
		ctx = githubrate.WithCaller(ctx, ResultsCaller)
	}
	release := func() {}
	if s.deps.resultsGitHub() != nil {
		if err := s.takeResultsRead(ctx); err != nil {
			return ctx, nil, release, err
		}
		release = func() { <-s.resultsReads }
	}
	var repo *string
	if inputs.basis.repo != "" {
		repo = &inputs.basis.repo
	}
	reader := newComparisonReader(s, noCommitNamed, true, map[string]repositoryAnswer{issueKey: {repo: repo, answered: true}})
	return store.WithoutBeforeCommit(ctx), reader, release, nil
}

func (s *server) readVerifiedCloseChecks(ctx context.Context, issueKey string, authorize closeAuthority, request *issueCloseRequest) (*verifiedCloseCheckRead, error) {
	pool, err := s.readyPool()
	if err != nil {
		return nil, err
	}
	if _, open, err := issueStatus(ctx, issueKey, pooledOwnerRead(pool)); err != nil || !open {
		return nil, err
	}
	inputs, checks, err := s.verifiedCloseChecksOf(ctx, pool, issueKey)
	if err != nil {
		return nil, err
	}
	read := &verifiedCloseCheckRead{close: &closeCheckRead{inputs: inputs, verified: true, authorize: authorize}}
	if len(checks) == 0 {
		return read, nil
	}
	ctx, reader, release, err := s.verifiedCloseReader(ctx, issueKey, inputs)
	defer release()
	if err != nil {
		return nil, err
	}
	reader.live().trace = &factTrace{blocks: cloneCheckBlocks(checks)}
	reader.asked = &closeKeySet{}
	if _, err := decideChecks(ctx, reader, issueKey, checks, nil); err != nil {
		return nil, err
	}
	read.checks = checks
	read.exactCommits = maps.Clone(reader.exactCommits)
	read.deploys = checkedDeployReads(checks, reader.deploys)
	read.containing = reader.containingMerges
	read.branches = maps.Clone(reader.live().observed)
	read.close.refusal = closeChecksRefusal(issueKey, issueCheckResults{Checks: checks})
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	before, err := s.loadIssue(ctx, tx, issueKey)
	if err != nil {
		return nil, err
	}
	blockers, err := closeBlockers(ctx, tx, before, checks, request.sees, request.inclusions)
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
		reader.live().markRefusedPullsUnread(ctx, issueKey, blockers)
		held := reader.live().requestOf(ctx)
		if err := held.flushWholeReads(ctx, pool); err != nil {
			s.log().Warn("dispatch: store the whole-read requests of a refused close", "issue", issueKey, "error", err)
		}
		return read, nil
	}
	flushed, err := s.runCloseChecks(ctx, pool, issueKey, read.close, reader, checks)
	if err != nil {
		return nil, err
	}
	if flushed != nil {
		return nil, flushed
	}
	return read, nil
}

func (s *server) readVerifiedCloseState(ctx context.Context, issueKey string) (*verifiedCloseCheckRead, error) {
	pool, err := s.readyPool()
	if err != nil {
		return nil, err
	}
	if _, open, err := issueStatus(ctx, issueKey, pooledOwnerRead(pool)); err != nil || !open {
		return nil, err
	}
	inputs, checks, err := s.verifiedCloseChecksOf(ctx, pool, issueKey)
	if err != nil {
		return nil, err
	}
	read := &verifiedCloseCheckRead{close: &closeCheckRead{inputs: inputs, verified: true}}
	if len(checks) == 0 {
		return read, nil
	}
	ctx, reader, release, err := s.verifiedCloseReader(ctx, issueKey, inputs)
	defer release()
	if err != nil {
		return nil, err
	}
	if _, err := decideChecks(ctx, reader, issueKey, checks, nil); err != nil {
		return nil, err
	}
	read.checks = checks
	read.containing = reader.containingMerges
	read.branches = maps.Clone(reader.live().observed)
	read.exactCommits = reader.exactCommits
	read.deploys = checkedDeployReads(checks, reader.deploys)
	return read, nil
}

func (read *verifiedCloseCheckRead) readsExactBranches() bool {
	return read != nil && len(read.exactCommits) != 0
}

func (s *server) exactBranchAnswer(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer {
	contains, err := s.exactResultCommitOnBranch(ctx, repo, branch, sha)
	switch {
	case err != nil:
		return delivery.BranchUnknown
	case contains:
		return delivery.BranchCarries
	}
	return delivery.BranchDoesNotCarry
}

func (s *server) confirmVerifiedCloseExactBranches(ctx context.Context, read *verifiedCloseCheckRead) error {
	ctx, cancel := s.clock().WithTimeout(ctx, githubapp.RequestTimeout)
	defer cancel()
	if githubrate.CallerOf(ctx) == GitHubCaller {
		ctx = githubrate.WithCaller(ctx, ResultsCaller)
	}
	for key, before := range read.exactCommits {
		if s.exactBranchAnswer(ctx, key[0], key[1], key[2]) != before {
			return errStaleCloseChecks
		}
	}
	return nil
}

type closeDeployRead struct {
	before   []displaymodel.Deploy
	programs []string
	implicit bool
}

func (read closeDeployRead) selectPrograms(rows []displaymodel.Deploy) []displaymodel.Deploy {
	if read.implicit {
		return rows
	}
	return slices.DeleteFunc(slices.Clone(rows), func(deploy displaymodel.Deploy) bool {
		return !slices.Contains(read.programs, deploy.Program)
	})
}

func checkedDeployReads(checks []displaymodel.CheckBlock, answers map[string]currentDeploysAnswer) map[string]closeDeployRead {
	if len(answers) == 0 {
		return nil
	}
	reads := make(map[string]closeDeployRead, len(answers))
	for _, check := range checks {
		if !readsTheLiveDeploy(check) {
			continue
		}
		repo := cmp.Or(ciRepoScope(check), check.Repo)
		answer, ok := answers[repo]
		if !ok || answer.err != nil {
			continue
		}
		read := reads[repo]
		switch {
		case check.Program == "":
			read.implicit = true
			read.programs = nil
		case !read.implicit && !slices.Contains(read.programs, check.Program):
			read.programs = append(read.programs, check.Program)
		}
		reads[repo] = read
	}
	for repo, read := range reads {
		slices.Sort(read.programs)
		read.before = read.selectPrograms(answers[repo].deploys)
		reads[repo] = read
	}
	return reads
}

// Acquire writer exclusion first, then pin the observed rows in the same order
// as deploy fan-out: deployment rows before issue owners.
func (read *verifiedCloseCheckRead) lockDeployInputs(ctx context.Context, tx pgx.Tx) error {
	if read == nil {
		return nil
	}
	var ids []int64
	for _, repo := range slices.Sorted(maps.Keys(read.deploys)) {
		answer := read.deploys[repo]
		if err := delivery.LockCheckedDeploys(ctx, tx, repo, answer.programs); err != nil {
			return err
		}
		for _, deploy := range answer.before {
			ids = append(ids, deploy.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if err := store.ExecLockWait(ctx, tx, `select id from deploys where id = any($1) order by id for share`, ids); err != nil {
		return err
	}
	// Fan-out skips locked rows. Wake it after this transaction releases any
	// pinned rows that still need to announce their deployment.
	_, err := tx.Exec(ctx, `select pg_notify($1, '') where exists (
		select from deploys where id = any($2) and fanned_out_at is null
	)`, delivery.DeployFanOutChannel, ids)
	return err
}

func (read *verifiedCloseCheckRead) confirmDeploys(ctx context.Context, q queryer) error {
	for repo, before := range read.deploys {
		current, err := delivery.CurrentDeploys(ctx, q, repo)
		if err != nil {
			return err
		}
		if !slices.EqualFunc(before.before, before.selectPrograms(current), func(a, b displaymodel.Deploy) bool {
			return a.ID == b.ID && a.Commit == b.Commit && a.DeployedAt.Equal(b.DeployedAt)
		}) {
			return errStaleCloseChecks
		}
	}
	return nil
}

func (s *server) verifiedCloseBlockers(ctx context.Context, q pgx.Tx, issue model.Issue, read *verifiedCloseCheckRead,
	sees func(string) bool, inclusions map[workflowstore.MergeInclusion]bool,
) ([]closeBlock, error) {
	if read == nil {
		return nil, errStaleCloseChecks
	}
	inputs, _, err := s.readCloseCheckInputs(ctx, q, issue.Key, true)
	if err != nil {
		return nil, err
	}
	if !read.close.inputs.equal(inputs) {
		return nil, errStaleCloseChecks
	}
	if err := read.confirmDeploys(ctx, q); err != nil {
		return nil, err
	}
	if read.mainRefused {
		if err := s.confirmStoredBranches(ctx, q, issue.Key, read.branches); err != nil {
			return nil, err
		}
	}
	if err := confirmContainingMerges(ctx, q, read.containing); err != nil {
		return nil, err
	}
	blockers, err := closeBlockers(ctx, q, issue, read.checks, sees, inclusions)
	if err != nil || len(blockers) > 0 {
		return blockers, err
	}
	if read.mainRefused {
		return nil, errStaleCloseChecks
	}
	if _, err := s.confirmCloseCheckRead(ctx, q, issue.Key, read.close); err != nil && !errors.Is(err, read.close.refusal) {
		return nil, err
	}
	if err := read.confirmDeploys(ctx, q); err != nil {
		return nil, err
	}
	return nil, nil
}

func (s *server) verifiedCloseStateBlockers(ctx context.Context, q pgx.Tx, issue model.Issue, read *verifiedCloseCheckRead, sees func(string) bool) ([]closeBlock, error) {
	if read == nil {
		return nil, errStaleCloseChecks
	}
	inputs, _, err := s.readCloseCheckInputs(ctx, q, issue.Key, true)
	if err != nil {
		return nil, err
	}
	if !read.close.inputs.equal(inputs) {
		return nil, errStaleCloseChecks
	}
	if err := read.confirmDeploys(ctx, q); err != nil {
		return nil, err
	}
	if err := confirmContainingMerges(ctx, q, read.containing); err != nil {
		return nil, err
	}
	if err := s.confirmStoredBranches(ctx, q, issue.Key, read.branches); err != nil {
		return nil, err
	}
	return closeBlockers(ctx, q, issue, read.checks, sees, nil)
}

func (s *server) confirmStoredBranches(ctx context.Context, q queryer, _ string, read map[delivery.CloseBranchQuery]delivery.BranchAnswer) error {
	now := s.resultsNow()
	for key, before := range read {
		current, err := delivery.StoredBranchAnswer(ctx, q, key.Repo, key.Branch, key.Commit, now)
		if err != nil {
			return err
		}
		if current != before {
			return errStaleCloseChecks
		}
	}
	return nil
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

func closeSight(ctx context.Context) func(string) bool {
	viewer, held := viewerFrom(ctx)
	return func(project string) bool {
		return !held || access.SeesEveryRow(viewer) || viewerReads(viewer, project)
	}
}
