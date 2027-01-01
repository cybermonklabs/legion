package core

import (
	"context"
	"errors"
	"fmt"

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
}

type issueCloseActor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

const (
	CloseOutcomeClosed = "closed"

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
	hidden := map[string]struct{}{}
	for link := range strings.SplitSeq(strings.TrimSuffix(links, "."), ". ") {
		if _, pull, joined := strings.Cut(link, " merged through "); joined {
			hidden[pull] = struct{}{}
		}
	}
	return base + "." + CloseJoinWait(len(hidden)) + afterWait
}

func ReaderCloseRecord(record IssueCloseRecord, sees func(string) bool) IssueCloseRecord {
	if record.Code == nil {
		return record
	}
	switch *record.Code {
	case apicode.CloseChildOpen.Name():
		record.Reason, _ = CloseChildReason(record.Issue, record.ReasonDetails, sees)
	case apicode.CloseDeliveryMissing.Name():
		if len(record.ReasonDetails) > 0 && record.ReasonDetails[0].Delivery != nil {
			record.Reason = record.ReasonDetails[0].Delivery.Render(sees)
		} else {
			record.Reason = legacyCloseDeliveryReason(record.Reason)
		}
	}
	return record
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
	if c.byToken {
		record = ReaderCloseRecord(record, c.Sees)
	}
	return record, true, nil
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
	parentOnly bool
	Cancelled  bool                                  `json:"-" dispatch:"private"`
	Inclusions map[workflowstore.MergeInclusion]bool `json:"-" dispatch:"private"`
	Sees       func(project string) bool             `json:"-" dispatch:"private"`
	byToken    bool
	Record     *IssueCloseRecord `json:"-" dispatch:"private"`
	// RepeatsCheckRefusal is true for a repeat of a request that was refused for the issue's checks
	// (RefusedForChecks): such a repeat is judged again instead of returned at once.
	RepeatsCheckRefusal bool `json:"-" dispatch:"private"`
}

// StoredAnswer reads the answer stored for a repeat that is judged again (RepeatsCheckRefusal). A
// repeat that cannot be judged again returns it, as a repeat of any other answer does, so a failed
// read changes no answer the request already had. It reads the store, not the early lookup's copy: a
// close whose commit did not report back may have replaced the refusal.
func (c *IssueCloseRequest) StoredAnswer(ctx context.Context, q Queryer, issue string) (IssueCloseRecord, bool) {
	if !c.RepeatsCheckRefusal {
		return IssueCloseRecord{}, false
	}
	held, found, err := c.ReadHeld(ctx, q, issue)
	return held, found && err == nil
}

func (c *IssueCloseRequest) NeedsManagingParent() bool {
	return c != nil && c.parentOnly
}

func (c *IssueCloseRequest) Authorize(ctx context.Context, q Queryer, writer IssueWriter, key, project string, parent *string, held IssueCloseRecord, found bool) error {
	if !c.parentOnly || found && held.Actor == c.Actor && provesManagingCloseSession(writer, project) {
		return nil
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

// RefusedForChecks reports a refusal for the issue's checks. A write of the project's gated steps
// can change which checks verified close counts without a new revision of the issue, so a repeat of
// its request is judged again (judgeCheckRefusalAgain).
func (record *IssueCloseRecord) RefusedForChecks() bool {
	return record.Outcome == closeOutcomeRefused && record.Code != nil &&
		(*record.Code == apicode.CloseCheckPending.Name() || *record.Code == apicode.CloseCheckFailed.Name())
}

func (record *IssueCloseRecord) Refuse(code apicode.Code, reason string) {
	name := code.Name()
	record.Outcome, record.Code, record.Reason = closeOutcomeRefused, &name, reason
}

func (c *IssueCloseRequest) QueueClosed(b *store.WriteBatch, key string) {
	record := IssueCloseRecord{Issue: key, RequestID: c.RequestID, ExpectedRevision: c.Expected, Actor: c.Actor,
		Outcome: CloseOutcomeClosed, RequestReason: c.Reason}
	if c.Cancelled {
		record.Reason = c.Reason
	}
	b.Queue("record the close request", `
		insert into issue_close_requests (issue_key, request_id, expected_revision, actor, outcome, code, reason, revision, request_reason)
		select key, $2, $3, jsonb_build_object('kind', $4::text, 'id', $5::text), $6, null, $7, last_seq, $8 from issues where key = $1
		returning revision, answered_at
	`, key, c.RequestID, c.Expected, c.Actor.Kind, c.Actor.ID, CloseOutcomeClosed, record.Reason, c.Reason).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&record.Revision, &record.AnsweredAt); err != nil {
			return err
		}
		c.Record = &record
		return nil
	})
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

const CloseProtectedMergeWait = " Dispatch is waiting for the protected merge."

func (delivery CloseDeliveryReason) Render(sees func(string) bool) string {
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
		reason += CloseJoinWait(len(hidden))
	}
	if len(delivery.UnknownDefaultBranches) > 0 {
		reason += " In Dispatch, no default branch is recorded for " + strings.Join(delivery.UnknownDefaultBranches, ", ") + "."
	}
	return reason
}

func CloseJoinWait(hidden int) string {
	switch hidden {
	case 0:
		return CloseProtectedMergeWait
	case 1:
		return " Dispatch is waiting for the protected merge of 1 joining pull request it cannot name."
	default:
		return fmt.Sprintf(" Dispatch is waiting for the protected merge of %d joining pull requests it cannot name.", hidden)
	}
}

// CheckDefectNoticeKeyPrefix begins the dedupe id of the notice that tells an issue's architect of a
// check defect; the result's id completes it, so each defect is told once.
const CheckDefectNoticeKeyPrefix = "check-defect:"

func CloseChildReason(issue string, children []CloseReasonDetail, sees func(string) bool) (string, []string) {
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
