package core

import (
	"context"
	"errors"
	"fmt"

	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type IssueCloseInput struct {
	RequestID        string  `json:"request_id" required:"true" format:"uuid"`
	ExpectedRevision *int64  `json:"expected_revision" required:"true" minimum:"0"`
	Reason           *string `json:"reason,omitempty"`
	Comment          *string `json:"comment,omitempty" description:"What the closer says about the verified close. Dispatch posts it as the closer's comment on the issue in the transaction that closes it. A close with a reason takes no comment."`
}

type issueCloseActor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

const (
	closeOutcomeClosed = "closed"

	closeOutcomeRefused = "refused"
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
	ReasonDetails    []CloseReasonDetail `json:"-" dispatch:"private"`
	RequestReason    string              `json:"-" dispatch:"private"`
}

type CloseReasonDetail struct {
	Key      string               `json:"key,omitempty"`
	Project  string               `json:"project,omitempty"`
	Delivery *CloseDeliveryReason `json:"delivery,omitempty"`
}

type CloseDeliveryReason struct {
	Base                   string              `json:"base"`
	Joins                  []CloseDeliveryJoin `json:"joins"`
	UnknownDefaultBranches []string            `json:"unknown_default_branches,omitempty"`
}

type CloseDeliveryJoin struct {
	Input   string  `json:"input"`
	Pull    string  `json:"pull"`
	Project *string `json:"project"`
}

func closeActorOf(actor model.Actor) issueCloseActor {
	return issueCloseActor{Kind: actor.Kind, ID: actor.ID}
}

const CloseRecordColumns = `issue_key, request_id::text, expected_revision, actor->>'kind', actor->>'id', outcome, code, reason, revision, answered_at, children, request_reason`

func ScanCloseRecord(row pgx.Row) (IssueCloseRecord, error) {
	var record IssueCloseRecord
	err := row.Scan(&record.Issue, &record.RequestID, &record.ExpectedRevision, &record.Actor.Kind, &record.Actor.ID,
		&record.Outcome, &record.Code, &record.Reason, &record.Revision, &record.AnsweredAt, &record.ReasonDetails, &record.RequestReason)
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
			record.Reason, _ = CloseDefectReason(record.Issue, defects, sees)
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

func defectsOfOlderRefusal(ctx context.Context, q Queryer, record IssueCloseRecord) ([]CloseReasonDetail, error) {
	defer AuthTimeOf(ctx).Span()()
	defects, err := CollectDefectsAsOwner(ctx, q, `
		select listed.id::text, coalesce(result.issue_key, $2)
		from unnest($1::uuid[]) with ordinality listed(id, place)
		left join check_results result on result.id = listed.id
		order by listed.place`, defectID.FindAllString(record.Reason, -1), record.Issue)
	if err != nil {
		return nil, fmt.Errorf("read whose defects the refusal of %s lists: %w", record.Issue, err)
	}
	return defects, nil
}

var defectID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// CollectDefectsAsOwner are the failing results that sql answers by id and by the issue that recorded each, those that the
// request may not see included (store.OwnerJudgesChecks). A reason names the ones whose project its reader sees.
func CollectDefectsAsOwner(ctx context.Context, q Queryer, sql string, args ...any) (defects []CloseReasonDetail, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerJudgesChecks, func(q store.Queryer) error {
		rows, err := q.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		defects, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (CloseReasonDetail, error) {
			var id, recordedOn string
			err := row.Scan(&id, &recordedOn)
			return CloseReasonDetail{Key: id, Project: LegionProjectOf(recordedOn)}, err
		})
		return err
	})
	return defects, err
}

func (c *IssueCloseRequest) ReadHeld(ctx context.Context, q Queryer, issue string) (IssueCloseRecord, bool, error) {
	record, err := ScanCloseRecord(q.QueryRow(ctx, `select `+CloseRecordColumns+` from issue_close_requests
		where issue_key = $1 and request_id = $2`, issue, c.RequestID))
	if errors.Is(err, pgx.ErrNoRows) {
		return IssueCloseRecord{}, false, nil
	}
	if err != nil {
		return IssueCloseRecord{}, false, fmt.Errorf("read close request %s of %s: %w", c.RequestID, issue, err)
	}
	record, err = ReaderCloseRecord(ctx, q, record)
	return record, err == nil, err
}

func (c *IssueCloseRequest) RefuseChangedRequest(held IssueCloseRecord) error {
	if held.ExpectedRevision == c.Expected && held.Actor == c.Actor && held.RequestReason == c.Reason {
		return nil
	}
	return Errorf(apicode.CloseRequestReused, "request_id %s already named a close of %s at revision %d by %s %s: "+
		"a repeated request_id cannot change its request, so this one changed nothing. Send a new request_id.",
		held.RequestID, held.Issue, held.ExpectedRevision, held.Actor.Kind, held.Actor.ID)
}

type IssueCloseRequest struct {
	RequestID  string          `json:"-" dispatch:"private"`
	Expected   int64           `json:"-" dispatch:"private"`
	Actor      issueCloseActor `json:"-" dispatch:"private"`
	Reason     string          `json:"-" dispatch:"private"`
	Comment    string          `json:"-" dispatch:"private"`
	parentOnly bool
	Cancelled  bool                                  `json:"-" dispatch:"private"`
	Inclusions map[workflowstore.MergeInclusion]bool `json:"-" dispatch:"private"`
	Sees       func(project string) bool             `json:"-" dispatch:"private"`
	Record     *IssueCloseRecord                     `json:"-" dispatch:"private"`
	Branches   CloseBranchReads                      `json:"-" dispatch:"private"`
	// RechecksRefusal reports whether a repeat will judge the stored refusal again.
	RechecksRefusal bool `json:"-" dispatch:"private"`
}

// CloseBranchReads is what a verified close's own reads of default branches found: the repositories
// whose default branch it asked GitHub for, by lower-case name, those whose read failed, the note
// that the close's record gives as its reason, and GitHub's answers to the reads made since the
// close last read its checks, by lower-case name, which its next read of its checks takes
// (GitHubFacts.RepositoriesNow) instead of reading those repositories again.
type CloseBranchReads struct {
	Asked    map[string]bool                   `json:"-" dispatch:"private"`
	Failures map[string]error                  `json:"-" dispatch:"private"`
	Note     string                            `json:"-" dispatch:"private"`
	Answers  map[string]delivery.RepositoryNow `json:"-" dispatch:"private"`
}

// StoredAnswer reads the answer stored for a repeat that is judged again (RechecksRefusal). A
// repeat that cannot be judged again returns it, as a repeat of any other answer does, so a failed
// read changes no answer the request already had. It reads the store, not the early lookup's copy: a
// close whose commit did not report back may have replaced the refusal.
func (c *IssueCloseRequest) StoredAnswer(ctx context.Context, q Queryer, issue string) (IssueCloseRecord, bool) {
	if !c.RechecksRefusal {
		return IssueCloseRecord{}, false
	}
	held, found, err := c.ReadHeld(ctx, q, issue)
	return held, found && err == nil
}

func (c *IssueCloseRequest) NeedsManagingParent() bool {
	return c != nil && c.parentOnly
}

// Admit reads the close stored under the request's ID, checks that writer may make the close, and
// refuses a request_id reused for another close. It returns the stored close when there is one; the
// caller decides whether it answers the request or is judged again (RecheckableRefusal).
func (c *IssueCloseRequest) Admit(ctx context.Context, q Queryer, writer IssueWriter, key, project string, parent *string) (IssueCloseRecord, bool, error) {
	held, found, err := c.ReadHeld(ctx, q, key)
	if err != nil {
		return IssueCloseRecord{}, false, err
	}
	if err := c.Authorize(ctx, q, writer, key, project, parent, held, found); err != nil {
		return IssueCloseRecord{}, false, err
	}
	if !found {
		return IssueCloseRecord{}, false, nil
	}
	if err := c.RefuseChangedRequest(held); err != nil {
		return IssueCloseRecord{}, false, err
	}
	return held, true, nil
}

func (c *IssueCloseRequest) AlreadyClosed(before model.Issue) bool {
	return before.Status == "done" && (c.Reason == "" || c.Expected == int64(before.LastSeq))
}

func (c *IssueCloseRequest) Authorize(ctx context.Context, q Queryer, writer IssueWriter, key, project string, parent *string, held IssueCloseRecord, found bool) error {
	if !c.parentOnly || found && held.Actor == c.Actor && !held.RecheckableRefusal() && provesManagingCloseSession(writer, project) {
		return nil
	}
	if c.Reason == "" {
		return authorizeVerifiedClose(ctx, q, writer, key, project)
	}
	return authorizeManagingParentClose(ctx, q, writer, key, project, parent)
}

func (c *IssueCloseRequest) Mark(actor model.Actor) *model.IssueCloseMark {
	if c == nil {
		return &model.IssueCloseMark{Disposition: model.IssueCloseOrdinary, Actor: actor}
	}
	if c.Cancelled {
		return &model.IssueCloseMark{Disposition: model.IssueCloseCancelled, RequestID: &c.RequestID, Actor: actor, Reason: c.Reason}
	}
	return &model.IssueCloseMark{Disposition: model.IssueCloseVerified, RequestID: &c.RequestID, Actor: actor}
}

// RecheckableRefusal reports whether Dispatch rechecks this refusal on a repeat at the same revision.
func (record *IssueCloseRecord) RecheckableRefusal() bool {
	return record.Outcome == closeOutcomeRefused && record.Code != nil &&
		(*record.Code == apicode.CloseCheckPending.Name() || *record.Code == apicode.CloseCheckFailed.Name() ||
			*record.Code == apicode.CloseDeliveryMissing.Name())
}

func (record *IssueCloseRecord) Refuse(code apicode.Code, reason string) {
	name := code.Name()
	record.Outcome, record.Code, record.Reason = closeOutcomeRefused, &name, reason
}

func CloseRevisionStaleReason(before model.Issue, expected int64) string {
	result := "stays open"
	if before.Status == "done" {
		result = "is already closed"
	}
	return fmt.Sprintf("%s %s: its revision is %d, not the %d this close expected. "+
		"Read the issue again and close it at its current revision under a new request_id.", before.Key, result, before.LastSeq, expected)
}

func (c *IssueCloseRequest) QueueClosed(b *store.WriteBatch, key string) {
	record := IssueCloseRecord{Issue: key, RequestID: c.RequestID, ExpectedRevision: c.Expected, Actor: c.Actor,
		Outcome: closeOutcomeClosed, RequestReason: c.Reason}
	record.Reason = c.Branches.Note
	if c.Cancelled {
		record.Reason = c.Reason
	}
	b.Queue("record the close request", `
		insert into issue_close_requests (issue_key, request_id, expected_revision, actor, outcome, code, reason, revision, request_reason)
		select key, $2, $3, jsonb_build_object('kind', $4::text, 'id', $5::text), $6, null, $7, last_seq, $8 from issues where key = $1
		returning revision, answered_at
	`, key, c.RequestID, c.Expected, c.Actor.Kind, c.Actor.ID, closeOutcomeClosed, record.Reason, c.Reason).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&record.Revision, &record.AnsweredAt); err != nil {
			return err
		}
		c.Record = &record
		return nil
	})
}

func namedAndHidden(keys []string, hidden bool) string {
	named := strings.Join(keys, ", ")
	if hidden {
		named += " and at least one of another project"
	}
	return named
}

const CloseProtectedMergeWait = " Dispatch is waiting for the protected merge."

func (delivery CloseDeliveryReason) Render(sees func(string) bool) string {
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

// RetainedCheckDefects are the failing results recorded on issue's checks after its verified close, each by
// its id with the project of the issue that recorded it.
func RetainedCheckDefects(ctx context.Context, q Queryer, issue string, named []string, includeRetracted bool) ([]CloseReasonDetail, error) {
	defects, err := CollectDefectsAsOwner(ctx, q, `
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
	return defects, nil
}

// CheckDefectNoticeKeyPrefix begins the dedupe id of the notice that tells an issue's architect of a
// check defect; the result's id completes it, so each defect is told once.
const CheckDefectNoticeKeyPrefix = "check-defect:"

func CloseDefectReason(issue string, defects []CloseReasonDetail, sees func(string) bool) (string, []string) {
	named, hidden := namedOf(defects, sees)
	open := "its defects " + namedAndHidden(named, hidden) + " still need tasks"
	if hidden && len(named) == 0 {
		open = "at least one defect of another project still needs tasks"
	}
	return fmt.Sprintf("%s stays open: %s. Every task naming a defect must be delivered or cancelled with a recorded reason.", issue, open), named
}

func CloseChildReason(issue string, children []CloseReasonDetail, sees func(string) bool) (string, []string) {
	named, hidden := namedOf(children, sees)
	if hidden && len(named) == 0 {
		return fmt.Sprintf("%s stays open: at least one child of another project is not done.", issue), named
	}
	return fmt.Sprintf("%s stays open: its children %s are not done.", issue, namedAndHidden(named, hidden)), named
}

func namedOf(details []CloseReasonDetail, sees func(string) bool) (named []string, hidden bool) {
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

type closeDeployRead struct {
	Before   []model.Deploy `json:"-" dispatch:"private"`
	Programs []string       `json:"-" dispatch:"private"`
	Implicit bool           `json:"-" dispatch:"private"`
}

type CloseDeployReads map[string]closeDeployRead

func (read closeDeployRead) SelectPrograms(rows []model.Deploy) []model.Deploy {
	if read.Implicit {
		return rows
	}
	return slices.DeleteFunc(rows, func(deploy model.Deploy) bool {
		return !slices.Contains(read.Programs, deploy.Program)
	})
}

func (reads CloseDeployReads) Confirm(ctx context.Context, q Queryer) error {
	for repo, before := range reads {
		current, err := delivery.CurrentDeploys(ctx, q, repo)
		if err != nil {
			return err
		}
		if !slices.EqualFunc(before.Before, before.SelectPrograms(current), func(a, b model.Deploy) bool {
			return a.ID == b.ID && a.Commit == b.Commit && a.DeployedAt.Equal(b.DeployedAt)
		}) {
			return ErrStaleCloseChecks
		}
	}
	return nil
}

func CloseSight(ctx context.Context) func(string) bool {
	viewer, held := ViewerFrom(ctx)
	return func(project string) bool {
		return !held || access.SeesEveryRow(viewer) || viewer.Reads(project)
	}
}
