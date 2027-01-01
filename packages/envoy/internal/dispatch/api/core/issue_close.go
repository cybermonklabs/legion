package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"

	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/access"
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

type IssueCloseInput struct {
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

type IssueCloseRecord struct {
	Issue            string              `json:"issue"`
	RequestID        string              `json:"request_id" format:"uuid"`
	ExpectedRevision int64               `json:"expected_revision" minimum:"0"`
	Actor            issueCloseActor     `json:"actor"`
	Outcome          string              `json:"outcome" enum:"closed,already_closed,refused"`
	Code             *string             `json:"code" enum:"CLOSE_REVISION_STALE,CLOSE_CHILD_OPEN,CLOSE_PULL_REQUEST_OPEN,CLOSE_DELIVERY_MISSING,CLOSE_CHECK_FAILED,CLOSE_CHECK_PENDING,CLOSE_DEFECT_OPEN,CLOSE_ASK_OPEN"`
	Reason           string              `json:"reason"`
	Revision         int64               `json:"revision" minimum:"0"`
	AnsweredAt       time.Time           `json:"answered_at"`
	ReasonDetails    []closeReasonDetail `json:"-" dispatch:"private"`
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

type IssueCloseBlocker struct {
	Rule  string   `json:"rule" enum:"CLOSE_CHILD_OPEN,CLOSE_PULL_REQUEST_OPEN,CLOSE_DELIVERY_MISSING,CLOSE_CHECK_FAILED,CLOSE_CHECK_PENDING,CLOSE_DEFECT_OPEN,CLOSE_ASK_OPEN"`
	Keys  []string `json:"keys" nullable:"false"`
	Count int      `json:"count" minimum:"0"`
}

func closeActorOf(actor model.Actor) issueCloseActor {
	return issueCloseActor{Kind: actor.Kind, ID: actor.ID}
}

const CloseRecordColumns = `issue_key, request_id::text, expected_revision, actor->>'kind', actor->>'id', outcome, code, reason, revision, answered_at, children, request_reason`

func ScanCloseRecord(row pgx.Row) (IssueCloseRecord, error) {
	var record IssueCloseRecord
	err := row.Scan(&record.Issue, &record.RequestID, &record.ExpectedRevision, &record.Actor.Kind, &record.Actor.ID,
		&record.Outcome, &record.Code, &record.Reason, &record.Revision, &record.AnsweredAt, &record.ReasonDetails, &record.requestReason)
	return record, err
}

func legacyCloseDeliveryReason(reason string) string {
	beforeWait, afterWait, waited := strings.Cut(reason, CloseProtectedMergeWait)
	if !waited {
		return reason
	}
	base, links, _ := strings.Cut(beforeWait, ". ")
	hidden := strings.Contains(links, " merged through ")
	return base + "." + CloseJoinWait(hidden) + afterWait
}

func ReaderCloseRecord(ctx context.Context, q Queryer, record IssueCloseRecord) (IssueCloseRecord, error) {
	if record.Code == nil {
		return record, nil
	}
	sees := CloseSight(ctx)
	switch *record.Code {
	case apicode.CloseChildOpen.Name():
		record.Reason, _ = CloseChildReason(record.Issue, record.ReasonDetails, sees)
	case apicode.CloseDefectOpen.Name():
		defects := record.ReasonDetails
		if len(defects) == 0 && ViewerHidesRows(ctx) {
			var err error
			if defects, err = defectsOfOlderRefusal(ctx, q, record); err != nil {
				return IssueCloseRecord{}, err
			}
		}
		if len(defects) > 0 {
			record.Reason, _ = closeDefectReason(record.Issue, defects, sees)
		}
	case apicode.CloseDeliveryMissing.Name():
		if len(record.ReasonDetails) > 0 && record.ReasonDetails[0].Delivery != nil {
			record.Reason = record.ReasonDetails[0].Delivery.Render(sees)
		} else {
			record.Reason = legacyCloseDeliveryReason(record.Reason)
		}
	}
	return record, nil
}

func defectsOfOlderRefusal(ctx context.Context, q Queryer, record IssueCloseRecord) ([]closeReasonDetail, error) {
	defer AuthTimeOf(ctx).Span()()
	rows, err := q.Query(ctx, `
		select listed.id::text, coalesce(result.issue_key, $2)
		from unnest($1::uuid[]) with ordinality listed(id, place)
		left join check_results result on result.id = listed.id
		order by listed.place`, defectID.FindAllString(record.Reason, -1), record.Issue)
	if err != nil {
		return nil, fmt.Errorf("read whose defects the refusal of %s lists: %w", record.Issue, err)
	}
	return pgx.CollectRows(rows, scanDefect)
}

var defectID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

func scanDefect(row pgx.CollectableRow) (closeReasonDetail, error) {
	var id, recordedOn string
	err := row.Scan(&id, &recordedOn)
	return closeReasonDetail{Key: id, Project: LegionProjectOf(recordedOn)}, err
}

func (c *issueCloseRequest) readHeld(ctx context.Context, q Queryer, issue string) (IssueCloseRecord, bool, error) {
	record, err := ScanCloseRecord(q.QueryRow(ctx, `select `+CloseRecordColumns+` from issue_close_requests
		where issue_key = $1 and request_id = $2`, issue, c.requestID))
	if errors.Is(err, pgx.ErrNoRows) {
		return IssueCloseRecord{}, false, nil
	}
	if err != nil {
		return IssueCloseRecord{}, false, fmt.Errorf("read close request %s of %s: %w", c.requestID, issue, err)
	}
	record, err = ReaderCloseRecord(ctx, q, record)
	return record, err == nil, err
}

func (c *issueCloseRequest) refuseChangedRequest(held IssueCloseRecord) error {
	if held.ExpectedRevision == c.Expected && held.Actor == c.actor && held.requestReason == c.reason {
		return nil
	}
	return Errorf(apicode.CloseRequestReused, "request_id %s already named a close of %s at revision %d by %s %s: "+
		"a repeated request_id cannot change its request, so this one changed nothing. Send a new request_id.",
		held.RequestID, held.Issue, held.ExpectedRevision, held.Actor.Kind, held.Actor.ID)
}

type issueCloseRequest struct {
	requestID  string
	Expected   int64 `json:"-" dispatch:"private"`
	actor      issueCloseActor
	reason     string
	parentOnly bool
	cancelled  bool
	Inclusions map[workflowstore.MergeInclusion]bool `json:"-" dispatch:"private"`
	sees       func(project string) bool
	Record     *IssueCloseRecord `json:"-" dispatch:"private"`
	revision   *delivery.IssueRevision
	// RepeatsCheckRefusal is true for a repeat of a request that was refused for the issue's checks
	// (refusedForChecks): such a repeat is judged again instead of returned at once.
	RepeatsCheckRefusal bool `json:"-" dispatch:"private"`
}

// Reached is the revision at which the request may close its issue: the one that the caller expected,
// or the one that the request's own writes of a pull request moved it to.
func (c *issueCloseRequest) Reached() int64 {
	if c.revision == nil {
		return c.Expected
	}
	return c.revision.At
}

// StoredAnswer reads the answer stored for a repeat that is judged again (RepeatsCheckRefusal). A
// repeat that cannot be judged again returns it, as a repeat of any other answer does, so a failed
// read changes no answer the request already had. It reads the store, not the early lookup's copy: a
// close whose commit did not report back may have replaced the refusal.
func (c *issueCloseRequest) StoredAnswer(ctx context.Context, q Queryer, issue string) (IssueCloseRecord, bool) {
	if !c.RepeatsCheckRefusal {
		return IssueCloseRecord{}, false
	}
	held, found, err := c.readHeld(ctx, q, issue)
	return held, found && err == nil
}

func (c *issueCloseRequest) needsManagingParent() bool {
	return c != nil && c.parentOnly
}

func (c *issueCloseRequest) authorize(ctx context.Context, q Queryer, writer IssueWriter, key, project string, parent *string, held IssueCloseRecord, found bool) error {
	if !c.parentOnly || found && held.Actor == c.actor && provesManagingCloseSession(writer, project) {
		return nil
	}
	return authorizeManagingParentClose(ctx, q, writer, key, project, parent)
}

var errCloseRequestAnswered = errors.New("another copy of the close request already answered it")

func (c *issueCloseRequest) authorizeAgain(ctx context.Context, q Queryer, writer IssueWriter, key string, ordinary CloseAuthority) error {
	var project string
	var parent *string
	if err := q.QueryRow(ctx, `select project_key, parent_key from issues where key = $1`, key).Scan(&project, &parent); errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	held, found, err := c.readHeld(ctx, q, key)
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
	if !held.refusedForChecks() {
		c.Record = &held
		return errCloseRequestAnswered
	}
	if c.parentOnly {
		return nil
	}
	return ordinary(ctx)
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

func (s *Server) judgeVerifiedClose(ctx context.Context, tx pgx.Tx, before model.Issue, c *issueCloseRequest,
	read *VerifiedCloseCheckRead, writer IssueWriter,
) (bool, error) {
	held, found, err := c.readHeld(ctx, tx, before.Key)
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
		if held.refusedForChecks() {
			return s.judgeCheckRefusalAgain(ctx, tx, before, c, read, held)
		}
		c.Record = &held
		return true, nil
	}
	record := IssueCloseRecord{Issue: before.Key, RequestID: c.requestID, ExpectedRevision: c.Expected, Actor: c.actor,
		Revision: int64(before.LastSeq), requestReason: c.reason}
	switch {
	case before.Status == "done" && (c.reason == "" || c.Expected == record.Revision):
		record.Outcome = closeOutcomeAlreadyClosed
	case c.Reached() != record.Revision:
		result := "stays open"
		if before.Status == "done" {
			result = "is already closed"
		}
		record.refuse(apicode.CloseRevisionStale, fmt.Sprintf("%s %s: its revision is %d, not the %d this close expected. "+
			"Read the issue again and close it at its current revision under a new request_id.", before.Key, result, record.Revision, c.Expected))
	default:
		blockers, err := s.verifiedCloseBlockers(ctx, tx, before, read, c.sees, c.Inclusions)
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
		record.ReasonDetails = blockers[0].reasonDetails
	}
	details := record.ReasonDetails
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
	c.Record = &record
	return true, nil
}

// refusedForChecks reports a refusal for the issue's checks. A write of the project's gated steps
// can change which checks verified close counts without a new revision of the issue, so a repeat of
// its request is judged again (judgeCheckRefusalAgain).
func (record *IssueCloseRecord) refusedForChecks() bool {
	return record.Outcome == closeOutcomeRefused && record.Code != nil &&
		(*record.Code == apicode.CloseCheckPending.Name() || *record.Code == apicode.CloseCheckFailed.Name())
}

// judgeCheckRefusalAgain answers a repeat of a request that was refused for the issue's checks. When
// the issue is still open at the revision the request reached and nothing blocks the close now, it
// deletes the refusal and lets the close go ahead, and the close's own record replaces the refusal in
// the same transaction. Otherwise the first answer stands.
func (s *Server) judgeCheckRefusalAgain(ctx context.Context, tx pgx.Tx, before model.Issue, c *issueCloseRequest,
	read *VerifiedCloseCheckRead, held IssueCloseRecord,
) (bool, error) {
	if before.Status != "done" && c.Reached() == int64(before.LastSeq) {
		blockers, err := s.verifiedCloseBlockers(ctx, tx, before, read, c.sees, c.Inclusions)
		if err != nil {
			return false, err
		}
		if len(blockers) == 0 {
			if _, err := tx.Exec(ctx, `delete from issue_close_requests where issue_key = $1 and request_id = $2`, before.Key, c.requestID); err != nil {
				return false, fmt.Errorf("judge close request %s of %s again: %w", c.requestID, before.Key, err)
			}
			return false, nil
		}
	}
	c.Record = &held
	return true, nil
}

func (record *IssueCloseRecord) refuse(code apicode.Code, reason string) {
	name := code.Name()
	record.Outcome, record.Code, record.Reason = closeOutcomeRefused, &name, reason
}

func (c *issueCloseRequest) queueClosed(b *store.WriteBatch, key string) {
	record := IssueCloseRecord{Issue: key, RequestID: c.requestID, ExpectedRevision: c.Expected, Actor: c.actor,
		Outcome: closeOutcomeClosed, requestReason: c.reason}
	if c.cancelled {
		record.Reason = c.reason
	}
	b.Queue("record the close request", `
		insert into issue_close_requests (issue_key, request_id, expected_revision, actor, outcome, code, reason, revision, request_reason)
		select key, $2, $3, jsonb_build_object('kind', $4::text, 'id', $5::text), $6, null, $7, last_seq, $8 from issues where key = $1
		returning revision, answered_at
	`, key, c.requestID, c.Expected, c.actor.Kind, c.actor.ID, closeOutcomeClosed, record.Reason, c.reason).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&record.Revision, &record.AnsweredAt); err != nil {
			return err
		}
		c.Record = &record
		return nil
	})
}

type CloseBlock struct {
	code          apicode.Code
	keys          []string
	reason        string
	reasonDetails []closeReasonDetail
	ofChecks      bool
}

func (block CloseBlock) Blocker() IssueCloseBlocker {
	keys := block.keys
	if keys == nil {
		keys = []string{}
	}
	return IssueCloseBlocker{Rule: block.code.Name(), Keys: keys, Count: len(keys)}
}

func namedAndHidden(keys []string, hidden bool) string {
	named := strings.Join(keys, ", ")
	if hidden {
		named += " and at least one of another project"
	}
	return named
}

func CloseBlockers(ctx context.Context, q pgx.Tx, before model.Issue, checks []displaymodel.CheckBlock, sees func(string) bool,
	inclusions map[workflowstore.MergeInclusion]bool,
) ([]CloseBlock, error) {
	var blocks []CloseBlock
	children, err := openChildren(ctx, q, before.Key)
	if err != nil {
		return nil, err
	}
	if len(children) > 0 {
		reason, named := CloseChildReason(before.Key, children, sees)
		blocks = append(blocks, CloseBlock{code: apicode.CloseChildOpen, keys: named, reason: reason, reasonDetails: children})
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
		blocks = append(blocks, CloseBlock{code: apicode.ClosePullRequestOpen, keys: open,
			reason: fmt.Sprintf("%s stays open: its pull requests %s are still open.", before.Key, strings.Join(open, ", "))})
	}
	missing, deliveryReasons := undeliveredPlannedMerges(workflow)
	var deliveryBlock *CloseBlock
	switch {
	case len(missing) > 0:
		deliveryBlock = &CloseBlock{code: apicode.CloseDeliveryMissing, keys: missing,
			reason: fmt.Sprintf("%s stays open: %s", before.Key, strings.Join(deliveryReasons, " "))}
	case protected:
	case len(intermediate) > 0:
		deliveryBlock = &CloseBlock{code: apicode.CloseDeliveryMissing, keys: intermediate,
			reason: fmt.Sprintf("%s stays open: delivery is pending.", before.Key)}
		if len(unprotected) > 0 {
			deliveryBlock.reason = fmt.Sprintf("%s stays open: %s have no recorded merge commit into their repositories' default branches.",
				before.Key, strings.Join(unprotected, ", "))
		}
	case len(checks) == 0:
		deliveryBlock = &CloseBlock{code: apicode.CloseDeliveryMissing, ofChecks: true,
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
		deliveryBlock.reason = delivery.Render(sees)
		blocks = append(blocks, *deliveryBlock)
	}
	failed, pending := closeCheckVerdicts(checks)
	closeProductionChecks(workflow, checks, &failed, &pending)
	if len(failed.keys) > 0 {
		blocks = append(blocks, CloseBlock{code: apicode.CloseCheckFailed, keys: failed.keys, ofChecks: true,
			reason: fmt.Sprintf("%s stays open: its checks %s stand failed.", before.Key, strings.Join(failed.named, ", "))})
	}
	if len(pending.keys) > 0 {
		blocks = append(blocks, CloseBlock{code: apicode.CloseCheckPending, keys: pending.keys, ofChecks: true,
			reason: fmt.Sprintf("%s stays open: its checks %s have no standing pass.", before.Key, strings.Join(pending.named, ", "))})
	}
	lateResults, err := RetainedCheckDefects(ctx, q, before.Key, nil, false)
	if err != nil {
		return nil, err
	}
	openResults, err := OpenCheckDefects(ctx, q, before.Key, checks, nil, false)
	if err != nil {
		return nil, err
	}
	if defects := closeDefectRule(workflow, before.Project, slices.Concat(lateResults, openResults)); len(defects) > 0 {
		reason, named := closeDefectReason(before.Key, defects, sees)
		ofChecks := slices.ContainsFunc(defects, func(defect closeReasonDetail) bool {
			return slices.ContainsFunc(openResults, func(open closeReasonDetail) bool { return open.Key == defect.Key })
		})
		blocks = append(blocks, CloseBlock{code: apicode.CloseDefectOpen, keys: named, ofChecks: ofChecks, reason: reason, reasonDetails: defects})
	}
	asks, err := closeAskRule(ctx, q, before.Key)
	if err != nil {
		return nil, err
	}
	if len(asks) > 0 {
		blocks = append(blocks, CloseBlock{code: apicode.CloseAskOpen, keys: asks,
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

// ConfiguresPostMergeWork reports whether a Verification's checks configure work after the merge:
// an after_merge or default_branch check that names no ci_check. Only then is a generated
// production task ready, and only then does it hold the verified close. The answer does not depend
// on the checks' results: a Verification result is not bound to one merge, and the production
// task's own report is.
func ConfiguresPostMergeWork(checks []displaymodel.CheckBlock) bool {
	return slices.ContainsFunc(checks, func(check displaymodel.CheckBlock) bool {
		return (check.When == CheckWhenAfterMerge || check.When == CheckWhenDefaultBranch) && check.CICheck == ""
	})
}

func closeProductionChecks(workflow *workflowstore.TaskWorkflow, checks []displaymodel.CheckBlock, failed, pending *closeCheckList) {
	if !workflow.Plan.TaskForm() || !ConfiguresPostMergeWork(checks) {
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

const CloseProtectedMergeWait = " Dispatch is waiting for the protected merge."

func readCloseJoinProjects(ctx context.Context, q Queryer, joins []closeDeliveryJoin) error {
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

func (delivery closeDeliveryReason) Render(sees func(string) bool) string {
	reason := delivery.Base
	if len(delivery.Joins) > 0 {
		var named []string
		hidden := false
		for _, join := range delivery.Joins {
			if join.Project != nil && (*join.Project == "" || sees(*join.Project)) {
				named = append(named, join.Input+" merged through "+join.Pull)
			} else {
				hidden = true
			}
		}
		if len(named) > 0 {
			reason += " " + strings.Join(named, ". ") + "."
		}
		reason += CloseJoinWait(hidden)
	}
	if len(delivery.UnknownDefaultBranches) > 0 {
		reason += " In Dispatch, no default branch is recorded for " + strings.Join(delivery.UnknownDefaultBranches, ", ") + "."
	}
	return reason
}

func CloseJoinWait(hidden bool) string {
	if hidden {
		return " Dispatch is waiting for the protected merge of at least one joining pull request it cannot name."
	}
	return CloseProtectedMergeWait
}

func closeUnknownDefaultBranches(ctx context.Context, q Queryer, repositories []string) ([]string, error) {
	rows, err := q.Query(ctx, `select distinct named.repo from unnest($1::text[]) named(repo)
		left join merge_window_repositories r on named.repo = r.repo
		left join repository_default_branches b on named.repo = b.repo
		where coalesce(`+store.RepositoryDefaultBranch+`, '') = '' order by named.repo`, repositories)
	if err != nil {
		return nil, fmt.Errorf("read the default branches of the issue's merged pull requests: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// RetainedCheckDefects are the failing results recorded on issue's checks after its verified close, each by
// its id with the project of the issue that recorded it.
func RetainedCheckDefects(ctx context.Context, q Queryer, issue string, named []string, includeRetracted bool) ([]closeReasonDetail, error) {
	rows, err := q.Query(ctx, `
		select result.id::text, result.issue_key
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
	return pgx.CollectRows(rows, scanDefect)
}

// CheckDefectNoticeKeyPrefix begins the dedupe id of the notice that tells an issue's architect of a
// check defect; the result's id completes it, so each defect is told once.
const CheckDefectNoticeKeyPrefix = "check-defect:"

// OpenCheckDefects returns the failing results of the issue's after_merge checks that Dispatch keeps
// as defects of the open issue: each recorded while the issue was open, on an issue whose workflow
// has task slots, at a commit that the results comparison of checks places at the issue's
// after-merge subject merge (model.CommitAtBasis), or that a task slot of the issue names in
// fixes_defect. The second holds a defect whose fix is planned: the plan can change the subject
// merge, as a child's planned fix does for the merge of its parent that delivered it. checks are
// the issue's checks as its verified close reads them (CheckDefectChecks). A failure recorded after
// a verified close is RetainedCheckDefects' instead. named limits the answer to those results;
// includeRetracted keeps retracted results.
func OpenCheckDefects(
	ctx context.Context, q Queryer, issue string, checks []displaymodel.CheckBlock, named []string, includeRetracted bool,
) ([]closeReasonDetail, error) {
	atBasis := failuresAtBasis(checks)
	rows, err := q.Query(ctx, `
		select result.id::text, result.issue_key
		from check_results result
		join events recorded on recorded.issue_key = result.check_issue_key and recorded.seq = result.event_seq
			and recorded.type = 'result.recorded' and recorded.payload->>'result_id' = result.id::text
		left join lateral (
			select event.type from events event
			where event.issue_key = result.check_issue_key and event.seq < result.event_seq
				and (event.type = 'issue.closed' or
					(event.type = 'issue.updated' and event.payload->'changed' ? 'closed_at'))
			order by event.seq desc limit 1
		) boundary on true
		where result.check_issue_key = $1 and result.verdict = 'fail' and recorded.payload->>'when' = $3
			and (result.id = any($5::uuid[]) or exists (select 1 from workflow_task_slots fix
				where fix.issue_key = result.check_issue_key and fix.fixes_defect = result.id))
			and ($2::uuid[] is null or result.id = any($2::uuid[]))
			and ($4 or not exists (select 1 from check_result_retractions where result_id = result.id))
			and (boundary.type is null or boundary.type = 'issue.updated')
			and exists (select 1 from workflow_task_slots slot where slot.issue_key = result.check_issue_key)
		order by result.event_seq, result.id`, issue, named, CheckWhenAfterMerge, includeRetracted, atBasis)
	if err != nil {
		return nil, fmt.Errorf("read the check failures kept as defects of open %s: %w", issue, err)
	}
	return pgx.CollectRows(rows, scanDefect)
}

func failuresAtBasis(checks []displaymodel.CheckBlock) []string {
	var failures []string
	for _, check := range checks {
		if check.When != CheckWhenAfterMerge {
			continue
		}
		for _, result := range check.Results {
			if result.Verdict == "fail" && result.CommitStands != nil && result.CommitStands.Answer == model.CommitAtBasis {
				failures = append(failures, result.ID)
			}
		}
	}
	return failures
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

func closeDefectReason(issue string, defects []closeReasonDetail, sees func(string) bool) (string, []string) {
	named, hidden := namedOf(defects, sees)
	open := "its defects " + namedAndHidden(named, hidden) + " still need tasks"
	if hidden && len(named) == 0 {
		open = "at least one defect of another project still needs tasks"
	}
	return fmt.Sprintf("%s stays open: %s. Every task naming a defect must be delivered or cancelled with a recorded reason.", issue, open), named
}

func closeDefectRule(workflow *workflowstore.TaskWorkflow, project string, lateResults []closeReasonDetail) []closeReasonDetail {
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
		defects = append(defects, closeReasonDetail{Key: defect.Receipt, Project: project})
	}
	var open []closeReasonDetail
	for _, defect := range defects {
		if !answered(defect.Key) && !slices.ContainsFunc(open, func(listed closeReasonDetail) bool { return listed.Key == defect.Key }) {
			open = append(open, defect)
		}
	}
	return open
}

func closeAskRule(ctx context.Context, q Queryer, key string) ([]string, error) {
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
func openChildren(ctx context.Context, q Queryer, key string) ([]closeReasonDetail, error) {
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

func CloseChildReason(issue string, children []closeReasonDetail, sees func(string) bool) (string, []string) {
	named, hidden := namedOf(children, sees)
	if hidden && len(named) == 0 {
		return fmt.Sprintf("%s stays open: at least one child of another project is not done.", issue), named
	}
	return fmt.Sprintf("%s stays open: its children %s are not done.", issue, namedAndHidden(named, hidden)), named
}

func namedOf(details []closeReasonDetail, sees func(string) bool) (named []string, hidden bool) {
	named = []string{}
	for _, detail := range details {
		if sees(detail.Project) {
			named = append(named, detail.Key)
		} else {
			hidden = true
		}
	}
	return named, hidden
}

type VerifiedCloseCheckRead struct {
	Close        *CloseCheckRead                     `json:"-" dispatch:"private"`
	ExactCommits map[[3]string]delivery.BranchAnswer `json:"-" dispatch:"private"`
	Checks       []displaymodel.CheckBlock           `json:"-" dispatch:"private"`
	mainRefused  bool
}

func (s *Server) verifiedCloseChecksOf(ctx context.Context, pool *store.Pool, issueKey string) (closeCheckInputs, []displaymodel.CheckBlock, error) {
	inputs, artifact, err := s.ReadCloseCheckInputs(ctx, pool, issueKey, true)
	if err != nil || artifact.ID == "" || (inputs.approvalRequired && inputs.approvedVersion == 0) {
		return inputs, nil, err
	}
	projection, err := s.closeVerification(ctx, inputs)
	if err != nil {
		return inputs, nil, err
	}
	checks, err := preparedCheckBlocks(ctx, pool, artifact, nil, projection, inputs.approvedVersion)
	if err != nil || len(checks) == 0 {
		return inputs, nil, err
	}
	results, err := LoadCheckResults(ctx, pool, artifact.ID)
	if err != nil {
		return inputs, nil, err
	}
	retractions, err := LoadCheckResultRetractions(ctx, pool, artifact.ID)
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

func (s *Server) verifiedCloseReader(ctx context.Context, issueKey string, inputs closeCheckInputs) (context.Context, *ComparisonReader, func(), error) {
	if githubrate.CallerOf(ctx) == GitHubCaller {
		ctx = githubrate.WithCaller(ctx, ResultsCaller)
	}
	release := func() {}
	if s.Deps.ResultsGitHubForAPI() != nil {
		taken, err := s.checkReads.take(ctx)
		if err != nil {
			return ctx, nil, release, err
		}
		release = taken
	}
	var repo *string
	if inputs.basis.repo != "" {
		repo = &inputs.basis.repo
	}
	reader := NewComparisonReader(s, NoCommitNamed, true, map[string]RepositoryAnswer{issueKey: {Repo: repo, answered: true}})
	return store.AsideFromRequest(ctx), reader, release, nil
}

// ReadVerifiedCloseState reads the checks of issueKey as its verified close compares them, for a reader
// that closes nothing. It answers nil for a closed issue.
func (s *Server) ReadVerifiedCloseState(ctx context.Context, issueKey string) (*VerifiedCloseCheckRead, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	if _, open, err := IssueStatus(ctx, issueKey, PooledOwnerRead(pool)); err != nil || !open {
		return nil, err
	}
	inputs, checks, err := s.VerifiedCloseChecksOf(ctx, pool, issueKey)
	if err != nil {
		return nil, err
	}
	read := &VerifiedCloseCheckRead{Close: &CloseCheckRead{Inputs: inputs, Verified: true}}
	if len(checks) == 0 {
		return read, nil
	}
	ctx, reader, release, err := s.VerifiedCloseReader(ctx, issueKey, inputs)
	defer release()
	if err != nil {
		return nil, err
	}
	if _, err := DecideChecks(ctx, reader, issueKey, checks, nil); err != nil {
		return nil, err
	}
	read.Checks = checks
	read.Close.Containing = reader.ContainingMerges
	read.Close.Branches = maps.Clone(reader.Live().Observed)
	read.ExactCommits = reader.ExactCommits
	read.Close.Deploys = CheckedDeployReads(checks, reader.Deploys)
	return read, nil
}

// ReadVerifiedCloseState reads the checks of an open issue live, as the verified close decides them
// first, and stores nothing for a close.
func (s *Server) ReadVerifiedCloseState(ctx context.Context, issueKey string) (*VerifiedCloseCheckRead, error) {
	return s.readVerifiedCloseChecks(ctx, issueKey, nil, nil)
}

func (s *Server) readVerifiedCloseChecks(ctx context.Context, issueKey string, authorize CloseAuthority, request *issueCloseRequest) (*VerifiedCloseCheckRead, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	closeRequestOf(ctx).readUnder(pmdoc.ServedSchema())
	if _, open, err := IssueStatus(ctx, issueKey, PooledOwnerRead(pool)); err != nil || !open {
		return nil, err
	}
	inputs, checks, err := s.verifiedCloseChecksOf(ctx, pool, issueKey)
	if err != nil {
		return nil, err
	}
	read := &VerifiedCloseCheckRead{Close: &CloseCheckRead{Inputs: inputs, Verified: true, authorize: authorize}}
	if len(checks) == 0 {
		s.settleCheckDefectsOf(store.AsideFromRequest(ctx), issueKey, nil)
		return read, nil
	}
	settleCtx := store.AsideFromRequest(ctx)
	ctx, reader, release, err := s.VerifiedCloseReader(ctx, issueKey, inputs)
	defer release()
	if err != nil {
		return nil, err
	}
	if request != nil {
		reader.Live().trace = &factTrace{blocks: cloneCheckBlocks(checks)}
		if request.revision == nil {
			request.revision = &delivery.IssueRevision{Issue: issueKey, At: request.Expected}
		}
		reader.Live().revision = request.revision
		reader.asked = &closeKeySet{}
	}
	if _, err := DecideChecks(ctx, reader, issueKey, checks, nil); err != nil {
		return nil, err
	}
	s.settleCheckDefectsOf(settleCtx, issueKey, checks)
	read.Checks = checks
	read.ExactCommits = maps.Clone(reader.ExactCommits)
	read.Close.Deploys = CheckedDeployReads(checks, reader.Deploys)
	read.Close.Containing = reader.ContainingMerges
	read.Close.Branches = maps.Clone(reader.Live().Observed)
	if request == nil {
		return read, nil
	}
	read.Close.Refusal = closeChecksRefusal(issueKey, IssueCheckResults{Checks: checks})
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
	blockers, err := CloseBlockers(ctx, tx, before, checks, request.sees, request.Inclusions)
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
		reader.Live().markRefusedPullsUnread(ctx, issueKey, blockers)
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

func (s *Server) exactBranchAnswer(ctx context.Context, repo, branch, sha string) (delivery.BranchAnswer, error) {
	contains, err := s.ExactResultCommitOnBranch(ctx, repo, branch, sha)
	switch {
	case err != nil:
		return delivery.BranchUnknown, err
	case contains:
		return delivery.BranchCarries, nil
	}
	return delivery.BranchDoesNotCarry, nil
}

func (s *Server) confirmVerifiedCloseExactBranches(ctx context.Context, read *VerifiedCloseCheckRead) error {
	ctx, cancel := s.Clock().WithTimeout(ctx, githubapp.RequestTimeout)
	defer cancel()
	if githubrate.CallerOf(ctx) == GitHubCaller {
		ctx = githubrate.WithCaller(ctx, ResultsCaller)
	}
	request := closeRequestOf(ctx)
	for key, before := range read.ExactCommits {
		if request.confirmed[key] {
			continue
		}
		if now, _ := s.exactBranchAnswer(ctx, key[0], key[1], key[2]); now != before {
			return ErrStaleCloseChecks
		}
		keepAnswer(&request.confirmed, key, true)
	}
	return nil
}

type closeDeployRead struct {
	before   []model.Deploy
	programs []string
	implicit bool
}

type closeDeployReads map[string]closeDeployRead

func (read closeDeployRead) selectPrograms(rows []model.Deploy) []model.Deploy {
	if read.implicit {
		return rows
	}
	return slices.DeleteFunc(slices.Clone(rows), func(deploy model.Deploy) bool {
		return !slices.Contains(read.programs, deploy.Program)
	})
}

// CheckedDeployReads holds, for each repository, the deploys of answers that a check of checks reads.
func CheckedDeployReads(checks []displaymodel.CheckBlock, answers map[string]currentDeploysAnswer) closeDeployReads {
	if len(answers) == 0 {
		return nil
	}
	reads := make(closeDeployReads, len(answers))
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

// LockCloseReads takes the deploy keys of the close check reads that have no refusal, each key once
// and in one order over all of them. A write that closes issues calls it before it locks an issue.
func LockCloseReads(ctx context.Context, tx pgx.Tx, reads ...*CloseCheckRead) error {
	closes := make([]closeDeployReads, 0, len(reads))
	for _, read := range reads {
		if read != nil && read.Refusal == nil {
			closes = append(closes, read.Deploys)
		}
	}
	return lockCloseDeploys(ctx, tx, closes...)
}

func lockCloseDeploys(ctx context.Context, tx pgx.Tx, closes ...closeDeployReads) error {
	type deployKeys struct {
		set      bool
		programs []string
	}
	held := make(map[string]deployKeys)
	for _, reads := range closes {
		for repo, read := range reads {
			keys := held[repo]
			keys.set = keys.set || read.implicit
			keys.programs = append(keys.programs, read.programs...)
			if read.implicit && len(read.before) == 1 {
				keys.programs = append(keys.programs, read.before[0].Program)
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

func (read closeDeployRead) stillCurrent(current []model.Deploy) bool {
	return slices.EqualFunc(read.before, read.selectPrograms(current), func(a, b model.Deploy) bool {
		return a.ID == b.ID && a.Commit == b.Commit && a.DeployedAt.Equal(b.DeployedAt)
	})
}

// Confirm answers ErrStaleCloseChecks where a repository's current deploys are not those of its read.
func (reads closeDeployReads) Confirm(ctx context.Context, q Queryer) error {
	for repo, read := range reads {
		current, err := delivery.CurrentDeploys(ctx, q, repo)
		if err != nil {
			return err
		}
		if !read.stillCurrent(current) {
			return ErrStaleCloseChecks
		}
	}
	return nil
}

// confirmVerifiedCloseInputs compares the check inputs of a verified close with the inputs it read
// before it took its locks.
func (s *Server) confirmVerifiedCloseInputs(ctx context.Context, q Queryer, key string, read *VerifiedCloseCheckRead) error {
	if read == nil {
		return ErrStaleCloseChecks
	}
	inputs, _, err := s.ReadCloseCheckInputs(ctx, q, key, true)
	if err != nil {
		return err
	}
	if !read.Close.Inputs.Equal(inputs) {
		return ErrStaleCloseChecks
	}
	return nil
}

func (s *Server) verifiedCloseBlockers(ctx context.Context, q pgx.Tx, issue model.Issue, read *VerifiedCloseCheckRead,
	sees func(string) bool, inclusions map[workflowstore.MergeInclusion]bool,
) ([]CloseBlock, error) {
	if read == nil {
		return nil, ErrStaleCloseChecks
	}
	stale := s.confirmVerifiedCloseRead(ctx, q, issue.Key, read)
	if stale != nil && !errors.Is(stale, ErrStaleCloseChecks) {
		return nil, stale
	}
	blockers, err := CloseBlockers(ctx, q, issue, read.Checks, sees, inclusions)
	if err != nil {
		return nil, err
	}
	if stale != nil {
		blockers = slices.DeleteFunc(blockers, func(block CloseBlock) bool { return block.ofChecks })
	}
	switch {
	case len(blockers) > 0:
		return blockers, nil
	case read.mainRefused:
		return nil, ErrStaleCloseChecks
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
func (s *Server) ConfirmLiveCloseRead(ctx context.Context, q Queryer, key string, read *CloseCheckRead) error {
	inputs, _, err := s.ReadCloseCheckInputs(ctx, q, key, read.Verified)
	if err != nil {
		return err
	}
	if !read.Inputs.Equal(inputs) {
		return ErrStaleCloseChecks
	}
	if err := read.Deploys.Confirm(ctx, q); err != nil {
		return err
	}
	if err := s.confirmStoredBranches(ctx, q, read.Branches); err != nil {
		return err
	}
	return ConfirmContainingMerges(ctx, q, read.Containing)
}

func (s *Server) confirmStoredBranches(ctx context.Context, q Queryer, read map[delivery.CloseBranchQuery]delivery.BranchAnswer) error {
	now := s.ResultsNow()
	for key, before := range read {
		current, err := delivery.StoredBranchAnswer(ctx, q, key.Repo, key.Branch, key.Commit, now)
		if err != nil {
			return err
		}
		if current != before {
			return ErrStaleCloseChecks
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

func CloseSight(ctx context.Context) func(string) bool {
	viewer, held := ViewerFrom(ctx)
	return func(project string) bool {
		return !held || access.SeesEveryRow(viewer) || viewer.Reads(project)
	}
}
