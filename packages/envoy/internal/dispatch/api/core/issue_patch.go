package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const issueUpdatedNow = "greatest(updated_at, clock_timestamp())"

type UpdateIssueInput struct {
	issues.Patch
	Title         *string               `json:"title"`
	FoldedInto    *string               `json:"folded_into,omitempty"`
	FoldReason    *string               `json:"fold_reason,omitempty"`
	Rank          *RankInput            `json:"rank"`
	Labels        *[]string             `json:"labels"`
	Priority      json.RawMessage       `json:"priority"`
	Route         *string               `json:"route"`
	ExternalLinks *[]model.ExternalLink `json:"external_links"`
	Assignee      json.RawMessage       `json:"assignee"`
	Parent        json.RawMessage       `json:"parent"`
	Needs         json.RawMessage       `json:"needs"`
	BlockedBy     json.RawMessage       `json:"blocked_by"`
	Waits         IssueWaitsInput       `json:"-" dispatch:"private"`
	NeedsAdd      *[]string             `json:"needs_add"`
	NeedsRemove   *[]string             `json:"needs_remove"`
	// may change at most one relation (refuseAdvancesRevision).
	Advances         *[]string       `json:"advances"`
	AdvancesRevision *int64          `json:"advances_revision"`
	Components       json.RawMessage `json:"components"`
	Repo             json.RawMessage `json:"repo"`
	DueDate          json.RawMessage `json:"due_date"`
	Actor            *model.Actor    `json:"actor"`
	// while a child of another project is open (refuseOpenForeignChildren). The Legion daemon's
	RefuseOpenForeignChildren bool `json:"refuse_open_foreign_children"`
}

type IssuePatchAnswer struct {
	model.Issue
	NeedsChange      *issueNeedsChange `json:"needs_change,omitempty"`
	AdmissionChecked bool              `json:"admission_checked,omitempty"`
}

type IssueAdmissionRecovery struct {
	Reply    string  `json:"admission_reply"`
	Issue    string  `json:"admission_issue"`
	Project  string  `json:"admission_project"`
	Revision int     `json:"admission_revision"`
	EventIDs []int64 `json:"event_ids"`
}

type IssueWriteCall struct {
	Writer         IssueWriter         `json:"-" dispatch:"private"`
	Key            string              `json:"-" dispatch:"private"`
	Fields         UpdateIssueInput    `json:"-" dispatch:"private"`
	Gates          []IssueDesignGate   `json:"-" dispatch:"private"`
	GatesOpen      *GatesOpen          `json:"-" dispatch:"private"`
	CloseRead      *CloseCheckRead     `json:"-" dispatch:"private"`
	Outliving      context.Context     `json:"-" dispatch:"private"`
	AdviceRoute    string              `json:"-" dispatch:"private"`
	Comment        *IssueComment       `json:"-" dispatch:"private"`
	Step           *IssueWriteCallStep `json:"-" dispatch:"private"`
	outageEnd      *outageEndWrite
	Close          *issueCloseRequest `json:"-" dispatch:"private"`
	WriteID        string             `json:"-" dispatch:"private"`
	rankVisibility []byte
	firstRead      *firstIssueRead
}

type IssueWriteCallStep struct {
	Named       string                                                                 `json:"-" dispatch:"private"`
	Fence       *IssueWriteFence                                                       `json:"-" dispatch:"private"`
	Claim       *RequestKeyClaim                                                       `json:"-" dispatch:"private"`
	Leaves      func(ctx context.Context, q Queryer, before model.Issue) (bool, error) `json:"-" dispatch:"private"`
	Moved       func(before model.Issue) StatusChangeMove                              `json:"-" dispatch:"private"`
	SweepsLater bool                                                                   `json:"-" dispatch:"private"`
}

type IssueWriteFence struct {
	sequence int64
	Own      map[int64]bool `json:"-" dispatch:"private"`
}

// refuseForeignEvents is the fence of one step, which holds the named issue's owner lock: 409
func (fence *IssueWriteFence) RefuseForeignEvents(ctx context.Context, q Queryer, named string) error {
	rows, err := q.Query(ctx, `select id from events where issue_key = $1 and seq > $2 order by id`, named, fence.sequence)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !fence.Own[id] {
			return ErrIssueChanged()
		}
	}
	return nil
}

func ErrIssueChanged() error {
	return Errorf(apicode.IssueChanged, "issue changed since the hand-over read")
}

func issueSequenceRefusal(expected *int64, before model.Issue, step bool) error {
	if expected == nil || *expected == int64(before.LastSeq) {
		return nil
	}
	if !step {
		return Errorf(apicode.IssueChanged, "the issue changed since the sequence you read")
	}
	return ErrIssueChanged()
}

func closedIssueWriteRefusal(call IssueWriteCall, read issueWriteRead, before model.Issue) (closedIssueFields, error) {
	if before.ClosedAt == nil {
		return 0, nil
	}
	fields := fieldsOnClosedIssue(call, before, read)
	if !fields.permits(call.Fields.Status != nil && !read.closes) {
		return fields, Errorf(apicode.IssueClosed, "issue is closed")
	}
	return fields, nil
}

func (s *Server) patchStatusRights(
	ctx context.Context, q Queryer, call IssueWriteCall, before model.Issue, plan IssueWritePlan, provenSessions bool,
	labels []string, labelsAfter *[]string, reopen patchReopenDecision, read issueWriteRead,
) (statusAuthorization, bool, error) {
	var authority statusAuthorization
	if call.Close.needsManagingParent() {
		authority.marked = true
	} else {
		var err error
		if authority, err = s.AuthorizeManagementWrite(ctx, q, call.Writer, plan.Steps[0], provenSessions, labelsAfter, true); err != nil {
			return statusAuthorization{}, false, err
		}
	}
	if read.fold != nil {
		if err := read.fold.verifyTarget(ctx, q, call.Writer); err != nil {
			return statusAuthorization{}, false, err
		}
	}
	if reopen == reopenAsController {
		authority.controller = true
	}
	if call.Fields.Status != nil && !read.closes && before.ClosedAt != nil && before.Parent != nil && before.CancelledCloseSeq > 0 {
		authority.marked = true
		if call.Writer.Actor.Kind != "user" && call.Writer.Credential.IsPerson() {
			authority.parkRole = personParkRole
		}
	}
	if call.Fields.Labels == nil {
		return authority, false, nil
	}
	labelController, err := checkLegionLabelRemoval(ctx, q, call.Writer, before.Key, before.Project, before.Labels, labels, authority.controller)
	if err != nil {
		return statusAuthorization{}, false, err
	}
	return authority, labelController, nil
}

type IssueWriteResult struct {
	Issue           model.Issue               `json:"-" dispatch:"private"`
	Advice          *displaymodel.WriteAdvice `json:"-" dispatch:"private"`
	PreviousLastSeq int                       `json:"-" dispatch:"private"`
	Wrote           bool                      `json:"-" dispatch:"private"`
	Appended        []*model.Event            `json:"-" dispatch:"private"`
	NamedEvents     []int64                   `json:"-" dispatch:"private"`
	Closed          bool                      `json:"-" dispatch:"private"`
	Withdrawn       []asks.Ask                `json:"-" dispatch:"private"`
	Moved           *StatusChangeMove         `json:"-" dispatch:"private"`
	NeedsChange     *issueNeedsChange         `json:"-" dispatch:"private"`
	ReopenedAbove   reopenedIssues            `json:"-" dispatch:"private"`
	Displays        map[string]string         `json:"-" dispatch:"private"`
	AdmissionReply  json.RawMessage           `json:"-" dispatch:"private"`
}

type PreparedIssueWrite func() (IssueWriteResult, error)

type OpenedIssueWrite struct {
	Tx          pgx.Tx          `json:"-" dispatch:"private"`
	Ledger      *docs.Ledger    `json:"-" dispatch:"private"`
	DocumentCtx context.Context `json:"-" dispatch:"private"`
	verified    *verifiedCloseCheckRead
}

// parkPlansStop answers whether a status write to status, from the status prior its issue stood in
// when the write read it before any lock, is planned as a stop. A park is a stop only from a status
// that is not parked (stopCauseOf): a move between two parked statuses, backlog to icebox, stops
// nothing, so it plans no stop and takes no lock for one. A park this read misses, of an issue that
// left the parked statuses before the write locked it, is refused 409 PARENT_CONTENDED under the
// locks. A status the write could not read ("") is not parked, so a park from it plans a stop.
func ParkPlansStop(prior, status string) bool {
	return isBacklogStatus(status) && !isBacklogStatus(prior)
}

func StatusWriteLocksDependencies(prior string, open bool, status string) bool {
	return status == "done" || !open || ParkPlansStop(prior, status)
}

// IssuesWaitingOn is every issue, closed ones too, that a blocked_by link makes wait on one of
// blockers. A write that can change what they wait for locks their owners with its own: a closed one
// that reopens beside it then reads the blocker after this write, or gets its notice.
func IssuesWaitingOn(ctx context.Context, q Queryer, blockers []string) ([]string, error) {
	rows, err := q.Query(ctx, `
		select distinct issue_key from issue_links where kind = 'blocked_by' and target_key = any($1) order by issue_key
	`, blockers)
	if err != nil {
		return nil, fmt.Errorf("read the issues that wait on %v: %w", blockers, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// issueEligibilityActor writes the issue.eligibility_changed notice on each open issue a blocker
// waits: the notice is Dispatch's, never the blocker's writer's, whose project a reader of the
// waiting issue may not see.
var IssueEligibilityActor = model.Actor{Kind: "system", ID: "issue-eligibility"}

type issueWriteRead struct {
	changesBlockers               bool
	waits                         IssueWaitsInput
	blockerAdds, blockerRemoves   []string
	advances                      []string
	status                        string
	labels, labelsAdd             []string
	priority                      *int
	priorityProvided              bool
	assignee                      *string
	assigneeProvided              bool
	parent                        *string
	parentNamed, parentProvided   bool
	components                    *componentsInput
	componentsProvided            bool
	repo, dueDate                 *string
	repoProvided, dueDateProvided bool
	parentKey                     string
	parentAbsent                  bool
	targets                       IssueWaitsInput
	closes                        bool
	fold                          *issueFold
}

func (read issueWriteRead) p0() p0Write {
	write := p0Write{priority: read.priority, namesPriority: read.priorityProvided, parent: read.parent, namesParent: read.parentProvided}
	if read.parentAbsent {
		write.parent = nil
	}
	return write
}

func (read issueWriteRead) ordinaryClose() bool {
	return read.closes && read.fold == nil
}

func (read issueWriteRead) writesGraph(input UpdateIssueInput) bool {
	return read.waits.Provided || read.changesBlockers || read.parentProvided || read.priorityProvided || input.RefuseOpenForeignChildren
}

func (read issueWriteRead) setsTreeFields(input UpdateIssueInput) bool {
	return input.Advances != nil || read.componentsProvided || read.repoProvided
}

func (read issueWriteRead) dropsLegion(input UpdateIssueInput) bool {
	return input.Labels != nil && !carriesLegion(read.labels)
}

func (read issueWriteRead) mayLockTrees(input UpdateIssueInput) bool {
	return read.writesGraph(input) || input.Status != nil || read.dropsLegion(input) || read.setsTreeFields(input) || input.CheckAdmission
}

// ReadIssueWrite reads and checks the fields of one issue write before the write takes a lock.
func ReadIssueWrite(ctx context.Context, q Queryer, call IssueWriteCall) (issueWriteRead, error) {
	input := call.Fields
	var read issueWriteRead
	read.changesBlockers = input.NeedsAdd != nil || input.NeedsRemove != nil
	if input.Waits.Provided && read.changesBlockers {
		return issueWriteRead{}, Errorf(apicode.BlockedByInput, "%s cannot be set beside needs_add or needs_remove", input.Waits.field)
	}
	var err error
	if read.waits, err = resolveIssueWaits(input.Waits); err != nil {
		return issueWriteRead{}, err
	}
	if read.blockerAdds, read.blockerRemoves, err = normalizeNeedsChange(input.NeedsAdd, input.NeedsRemove); err != nil {
		return issueWriteRead{}, err
	}
	if input.Advances != nil {
		if read.advances, err = normalizeIssueAdvances(*input.Advances); err != nil {
			return issueWriteRead{}, err
		}
	}
	if input.Title != nil {
		*input.Title = strings.TrimSpace(lineending.ToLF(*input.Title))
		if *input.Title == "" {
			return issueWriteRead{}, Errorf(apicode.InvalidIssue, "title must not be blank")
		}
		if length := text.Units16(*input.Title); length > contracts.IssueTitleMax {
			return issueWriteRead{}, apiform.CapExceeded("title", length, contracts.IssueTitleMax)
		}
	}
	if input.Status != nil {
		read.status = strings.TrimSpace(*input.Status)
		if read.status == "" {
			return issueWriteRead{}, Errorf(apicode.InvalidIssue, "status must not be blank")
		}
		if !model.IsIssueStatus(read.status) {
			return issueWriteRead{}, Errorf(apicode.InvalidStatus, "status is not in the Legion lifecycle")
		}
	}
	if input.RefuseOpenForeignChildren && read.status != "retro" && read.status != "done" {
		return issueWriteRead{}, Errorf(apicode.InvalidIssue, "refuse_open_foreign_children goes only with status retro or done")
	}
	if input.Route != nil && *input.Route != "" {
		if _, err := model.ParseRoute(*input.Route); err != nil {
			return issueWriteRead{}, Errorf(apicode.RouteInvalid, "invalid route")
		}
	}
	if input.Labels != nil && input.LabelsAdd != nil {
		return issueWriteRead{}, Errorf(apicode.LabelsInput, "labels and labels_add cannot both be set")
	}
	if input.Labels != nil {
		own := ""
		if slices.ContainsFunc(*input.Labels, func(value string) bool {
			return strings.HasPrefix(strings.ToLower(strings.TrimSpace(value)), repoLabelPrefix)
		}) {
			if own, err = heldOwnRepoLabel(ctx, q, call.Key); err != nil {
				return issueWriteRead{}, err
			}
		}
		if read.labels, err = NormalizeLabels(*input.Labels, replacementLabelLimit(own)); err != nil {
			return issueWriteRead{}, err
		}
	}
	if input.LabelsAdd != nil {
		if read.labelsAdd, err = normalizeIssueLabels(*input.LabelsAdd); err != nil {
			return issueWriteRead{}, err
		}
	}
	if read.priority, read.priorityProvided, err = parseIssuePriority(input.Priority); err != nil {
		return issueWriteRead{}, err
	}
	if read.assignee, read.assigneeProvided, err = parseIssueAssignee(ctx, q, input.Assignee, call.Key); err != nil {
		return issueWriteRead{}, err
	}
	if read.parent, read.parentNamed, err = parseIssueParent(input.Parent); err != nil {
		return issueWriteRead{}, err
	}
	if read.components, read.componentsProvided, err = parseIssueComponents(input.Components); err != nil {
		return issueWriteRead{}, err
	}
	if read.repo, read.repoProvided, err = ParseIssueRepo(input.Repo, "repo", apicode.InvalidIssue); err != nil {
		return issueWriteRead{}, err
	}
	if read.dueDate, read.dueDateProvided, err = parseIssueDueDate(input.DueDate); err != nil {
		return issueWriteRead{}, err
	}
	if input.ExternalLinks != nil {
		for i := range *input.ExternalLinks {
			link := &(*input.ExternalLinks)[i]
			link.Kind = lineending.ToLF(link.Kind)
		}
	}
	if read.parent != nil {
		read.parentKey = *read.parent
	}
	if read.parentProvided, err = movesSeenParent(ctx, q, call.Key, read.parent, read.parentNamed); err != nil {
		return issueWriteRead{}, err
	}
	read.targets = read.waits
	if input.NeedsAdd != nil {
		read.targets = needsAddWaits(read.blockerAdds)
	}
	callerProject := call.Writer.CallerProject
	if (callerProject.Tied() || ViewerHidesRows(ctx)) && (read.parentKey != "" || len(read.targets.targets) > 0) {
		if err := RefuseUnseenDependencies(ctx, q, callerProject, read.targets, read.parentKey); err != nil {
			return issueWriteRead{}, err
		}
	}
	read.closes = input.Status != nil && read.status == "done"
	if read.fold, err = parseIssueFold(input, call.Key, read.status); err != nil {
		return issueWriteRead{}, err
	}
	return read, nil
}

func (s *Server) writeIssueAttempt(ctx context.Context, call IssueWriteCall) (IssueWriteResult, error) {
	read, err := ReadIssueWrite(ctx, s.Database(), call)
	if err != nil {
		return IssueWriteResult{}, err
	}
	if read.mayLockTrees(call.Fields) {
		MarkDependencyWrite(ctx)
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return IssueWriteResult{}, err
	}
	if err := call.firstRead.once(ctx, pool, call.Writer, &read); err != nil {
		return IssueWriteResult{}, err
	}
	key, p0 := call.Key, read.p0()
	readsChecks := read.ordinaryClose()
	if readsChecks {
		if err := probeEqualMove(ctx, pool, call); err != nil {
			return IssueWriteResult{}, err
		}
		if err := refuseP0BeforeSettlement(ctx, pool, call.Writer, key, p0); err != nil {
			return IssueWriteResult{}, err
		}
		if !call.Close.needsManagingParent() {
			if err := s.refuseUnauthorizedCloseBeforeSettlement(ctx, call, read); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if call.Close != nil {
			if err := s.SettleIssueBeforeClose(call.Outliving, key); err != nil {
				return IssueWriteResult{}, err
			}
		}
	}
	facts := newGitHubFacts()
	if call.CloseRead != nil {
		facts = call.CloseRead.Facts
	}
	var branchesConfirmed time.Time
	return docs.UnderTransactionSchema(ctx, func(schemaCtx context.Context) (IssueWriteResult, error) {
		var verifiedRead *verifiedCloseCheckRead
		if readsChecks {
			var err error
			if verifiedRead, err = s.readChecksOfClose(WithGitHubFacts(ctx, facts), &call, read); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if branchesConfirmed.IsZero() {
			branchesConfirmed = s.Clock().Now()
		}
		return s.writeIssueTransaction(schemaCtx, call, read, verifiedRead, branchesConfirmed)
	})
}

func (s *Server) readChecksOfClose(ctx context.Context, call *IssueWriteCall, write issueWriteRead) (*verifiedCloseCheckRead, error) {
	if call.Close != nil {
		read, err := s.readChecksOfVerifiedClose(ctx, call)
		if refused := FenceRefusal(ctx); refused != nil {
			return nil, refused
		}
		return read, err
	}
	if call.CloseRead != nil && call.CloseRead.Schema == pmdoc.ServedSchema() {
		return nil, nil
	}
	edit, err := newCloseBasisEdit(call.Fields.ExternalLinks, write.repo, write.repoProvided, write.parent, write.parentProvided)
	if err != nil {
		return nil, err
	}
	read, err := s.ReadCloseChecks(ctx, call.Key, edit, false)
	if err != nil {
		return nil, err
	}
	call.CloseRead = read
	if read != nil && read.Refusal == nil {
		if err := s.SettleIssueBeforeClose(call.Outliving, call.Key); err != nil {
			return nil, err
		}
		s.Hooks.afterCloseSettlement(ctx, call.Key)
	}
	return nil, nil
}

func (s *Server) readChecksOfVerifiedClose(ctx context.Context, call *IssueWriteCall) (*verifiedCloseCheckRead, error) {
	call.Close.cancelled, call.Close.Record = false, nil
	read, err := s.ReadVerifiedCloseChecks(ctx, call.Key)
	if err == nil && read != nil {
		s.settleCheckDefectsOf(store.WithoutBeforeCommit(ctx), call.Key, read.checks)
	}
	if err != nil || !read.readsExactBranches() {
		return read, err
	}
	if err := s.confirmVerifiedCloseExactBranches(ctx, read); err != nil {
		return nil, err
	}
	return read, nil
}

func (s *Server) writeIssueTransaction(
	ctx context.Context, call IssueWriteCall, read issueWriteRead, verifiedRead *verifiedCloseCheckRead, branchesConfirmed time.Time,
) (IssueWriteResult, error) {
	var opening issueWriteOpening
	var lone *loneIssueWrite
	open := func(_ context.Context, tx pgx.Tx) (err error) {
		opening, lone = issueWriteOpening{}, &loneIssueWrite{server: s}
		if err := GoingMutation(ctx).PrepareIssueWrite(ctx, tx); err != nil {
			return err
		}
		if verifiedRead != nil {
			err = lockCloseDeploys(ctx, tx, verifiedRead.comparisons.deploys)
		} else {
			err = LockCloseReads(ctx, tx, call.CloseRead)
		}
		if err != nil {
			return err
		}
		opening, err = s.openIssueWrite(ctx, tx, call, read, lone)
		return err
	}
	var tx pgx.Tx
	var err error
	if verifiedRead.readsExactBranches() {
		tx, err = s.openWhileBranchesAreFresh(ctx, branchesConfirmed, open)
	} else {
		tx, err = s.BeginInTurnAt(ctx, pgx.ReadCommitted, open)
	}
	if err != nil {
		return IssueWriteResult{}, err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	opened := OpenedIssueWrite{Tx: tx, Ledger: ledger, DocumentCtx: documentCtx, verified: verifiedRead}
	return s.prepareOpenedIssue(ctx, call, read, opening, opened, lone, func(apply PreparedIssueWrite) (IssueWriteResult, error) {
		return apply()
	})
}

// The close waits for its locks as long as any write does. GitHub's answer about its branches must
// be fresh once it holds the last one: an older answer gives the locks back, and the next try asks
// GitHub again before it stands at its place in the queue. A write that a schema install repeats
// takes GitHub's answer from the first try, so its age counts from there.
func (s *Server) openWhileBranchesAreFresh(
	ctx context.Context, confirmed time.Time, open func(ctx context.Context, tx pgx.Tx) error,
) (pgx.Tx, error) {
	left := closeSampleAge - s.Clock().Now().Sub(confirmed)
	if left <= 0 {
		return nil, errCloseBranchesOld
	}
	fresh, stop := s.Clock().WithTimeout(ctx, left)
	defer stop()
	tx, err := s.BeginInTurnAt(store.WithAcquireBound(ctx, fresh), pgx.ReadCommitted, func(ctx context.Context, tx pgx.Tx) error {
		if err := open(ctx, tx); err != nil {
			return err
		}
		if fresh.Err() != nil {
			return errCloseBranchesOld
		}
		return nil
	})
	if err != nil && ctx.Err() == nil && fresh.Err() != nil && errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, store.ErrAcquireWait) {
		return nil, errCloseBranchesOld
	}
	return tx, err
}

// PrepareIssueWrite prepares one write of a state write that holds the locks of them all, which
// scope names. It takes no lock of its own.
func (s *Server) PrepareIssueWrite(
	ctx context.Context, call IssueWriteCall, read issueWriteRead, opened OpenedIssueWrite, scope issueWriteScope,
	prepared func(PreparedIssueWrite) (IssueWriteResult, error),
) (IssueWriteResult, error) {
	opening, err := s.openIssueWrite(ctx, opened.Tx, call, read, scope)
	if err != nil {
		return IssueWriteResult{}, err
	}
	return s.prepareOpenedIssue(ctx, call, read, opening, opened, scope, prepared)
}

type issueWriteOpening struct {
	mayStop, changesGraph             bool
	trees                             *treelocks.Trees
	checkStatusRights, provenSessions bool
	rankPlan                          boardrank.Plan
	move                              priorityMove
	inheriting                        []refs.IssueDescendant
	named, chain                      []string
	before                            model.Issue
	rankProjects                      []string
}

func (s *Server) openIssueWrite(
	ctx context.Context, tx pgx.Tx, call IssueWriteCall, read issueWriteRead, scope issueWriteScope,
) (opening issueWriteOpening, err error) {
	input, status, fold := call.Fields, read.status, read.fold
	mutation := GoingMutation(ctx)
	restoreRank := mutation != nil && mutation.Rank != nil
	waitsProvided, changesBlockers, priorityProvided := read.waits.Provided, read.changesBlockers, read.priorityProvided
	parent, parentProvided, closes, p0 := read.parent, read.parentProvided, read.closes, read.p0()
	key, parentKey, targets, callerProject := call.Key, read.parentKey, read.targets, call.Writer.CallerProject
	if err := s.nameIssueWrite(ctx, tx); err != nil {
		return opening, err
	}
	if opening.rankPlan, err = planBoardMove(ctx, tx, call); err != nil {
		return opening, err
	}

	// A write that may stop its issue is planned here, before any lock, because a stop locks more
	// than its own write needs. The plan must hold whenever stopCauseOf can stop the issue below; a
	// stop it misses is refused 409 PARENT_CONTENDED there. A reasoned close is read by its reason,
	// not by `call.close.cancelled`: judgeVerifiedClose sets that flag only after the locks, and only
	// a close with a reason can be cancelled (issue_close.go). A label list without legion is a stop
	// only when the issue carries legion now; read unlocked, a label a concurrent write adds is the
	// stop the plan misses.
	mayCancel := closes && (fold != nil || call.Close != nil && call.Close.reason != "")
	// A status write locks the tree of its issue when it can open or close it: a close, or a move
	// out of an issue that is not open now (stopFanoutOpenSQL), read unlocked here as the labels are
	// below; a reopen this read misses is refused once the issue is locked. A blocker is met by its
	// done status (issue_unmet_blockers), so a reopen can unmeet the blocker a checked admission reads,
	// and must not commit between that read and the admission's commit. A move between two open
	// statuses changes no blocker and no stop's open descendants, and locks no tree. The same read gives
	// the status a park moves out of (parkPlansStop).
	mayReopen, prior := false, ""
	if input.Status != nil && !closes {
		if err := tx.QueryRow(ctx, `select not (`+stopFanoutOpenSQL+`), i.status from issues i where i.key = $1`, key).Scan(&mayReopen, &prior); err != nil &&
			!errors.Is(err, pgx.ErrNoRows) {
			return opening, err
		}
	}
	mayPark := input.Status != nil && ParkPlansStop(prior, status)
	mayRemoveLegion := false
	if read.dropsLegion(input) {
		var current []string
		if err := tx.QueryRow(ctx, `select labels from issues where key = $1`, key).Scan(&current); err != nil &&
			!errors.Is(err, pgx.ErrNoRows) {
			return opening, err
		}
		mayRemoveLegion = carriesLegion(current)
	}
	opening.mayStop = mayCancel || mayPark || mayRemoveLegion
	// A planned stop takes the tree lock that every parent write and every status write that opens
	// or closes an issue of the tree takes, so no issue joins or leaves the stopped issue's open descendants
	// while the stop runs: the recipients it reads below are the ones it commits with. A park or a
	// label removal need not open or close its issue, so it takes it as a planned stop; without
	// it a reparent under a closed descendant, whose owner the stop does not lock, could land
	// between the stop's last read of its recipients and its commit.
	opening.changesGraph = read.writesGraph(input) || opening.mayStop || input.Status != nil && StatusWriteLocksDependencies(prior, !mayReopen, status)
	ruleStatus := input.Status != nil && s.Deps.ParentStatusRule.On()
	var project string
	readsProject := opening.changesGraph || input.CheckAdmission || input.Status != nil || input.Rank != nil || restoreRank
	if readsProject {
		if err := tx.QueryRow(ctx, `select project_key from issues where key = $1`, key).Scan(&project); err != nil {
			return opening, err
		}
		if input.Status != nil || parentProvided {
			if opening.provenSessions, err = scope.readProvenSessions(ctx, tx, key, project); err != nil {
				return opening, err
			}
		}
	}
	// The GitHub link reservations follow the proven-sessions setting, so that no write holds a
	// reservation while it waits on the setting's writer.
	if input.ExternalLinks != nil {
		var lockKeys []string
		for _, link := range *input.ExternalLinks {
			if github, ok := githubLinkForms(link.URL); ok {
				lockKeys = append(lockKeys, github.lockKey)
			}
		}
		if err := lockGitHubIssueLinks(ctx, tx, lockKeys); err != nil {
			return opening, err
		}
	}
	if write, takesTrees := issueTreesOf(key, read, input, opening.changesGraph); takesTrees {
		if err := RefuseUnseenDependencies(ctx, tx, callerProject, targets, parentKey); err != nil {
			return opening, err
		}
		if opening.trees, err = scope.lockDependencies(ctx, tx, key, write); err != nil {
			return opening, err
		}
	}
	opening.checkStatusRights = ruleStatus && s.Deps.ParentStatusRule.Holds(project)
	authorityChain := opening.checkStatusRights || opening.provenSessions || fold != nil

	if err := RefuseMissingIssue(ctx, tx, key); err != nil {
		return opening, err
	}
	if priorityProvided || parentProvided {
		if opening.move, err = readPriorityMove(ctx, tx, key, p0); err != nil {
			return opening, err
		}
		if len(opening.move.changed) > 0 {
			if opening.inheriting, err = refs.IssueInheritingDescendantRows(ctx, tx, key); err != nil {
				return opening, err
			}
		}
	}

	named := make([]string, 0, 3+len(opening.inheriting))
	unseenFold := fold != nil && fold.unseen
	if fold != nil && !unseenFold {
		named = append(named, fold.target)
	}
	if parent != nil && !read.parentAbsent {
		named = append(named, *parent)
		if authorityChain {
			var ancestors []string
			if err := tx.QueryRow(ctx, `select `+sameProjectAncestorsTerm("$1", "$2"), *parent, project).Scan(&ancestors); err != nil {
				return opening, err
			}
			named = append(named, ancestors...)
		}
	}
	if input.Rank != nil {
		if input.Rank.After != nil {
			named = append(named, *input.Rank.After)
		}
		if input.Rank.Before != nil {
			named = append(named, *input.Rank.Before)
		}
		named = append(named, opening.rankPlan.Owners...)
	}
	step := call.Step
	if step != nil && step.Fence != nil {
		named = append(named, step.Named)
	}
	for _, below := range opening.inheriting {
		named = append(named, below.Key)
	}
	// verifyTarget refuses an unseen fold once this issue is locked, so the write locks no issue that only a
	// fold which lands would touch.
	if !unseenFold {
		// A planned stop reads its recipients here, before the first owner lock, so that they join the one
		// sorted set of owners this write locks rather than being locked one at a time after it.
		reached, err := scope.reachedOwners(ctx, tx, key, issueWriteReach{stops: opening.mayStop, closes: closes, reopens: mayReopen})
		if err != nil {
			return opening, err
		}
		named = append(named, reached...)
		if input.CheckAdmission {
			// checkIssueAdmission reads the blockers at READ COMMITTED. Their owner locks, taken here in
			// the one lock order with the issue's own (store.LockOwners), make a write of a blocker -
			// every status write takes its issue's owner lock - either commit before that read, which
			// then sees it, or wait for this write's commit. The issue's tree, taken above, holds the
			// blocker set itself, so a write of a blocker needs no lock of that tree.
			blockers, err := readAdmissionBlockerKeys(ctx, tx, key)
			if err != nil {
				return opening, err
			}
			named = append(named, blockers...)
		}
	}
	opening.named = named
	opening.chain, err = scope.lockOwners(ctx, tx, key, issueOwnerChain{
		parent: input.Status != nil || parentProvided, onReopen: ruleStatus && !closes,
		authority: authorityChain || call.Close.needsManagingParent(),
	}, named)
	if err != nil {
		return opening, err
	}
	if call.outageEnd != nil {
		if err := store.LockOwner(ctx, tx, store.ProjectOwner(call.outageEnd.project)); err != nil {
			return opening, err
		}
	}
	if step != nil && step.Fence != nil {
		if err := step.Fence.RefuseForeignEvents(ctx, tx, step.Named); err != nil {
			return opening, err
		}
	}
	if opening.before, err = s.LoadIssue(ctx, tx, key); err != nil || !scope.commits() {
		return opening, err
	}
	before := opening.before
	statusChanged := input.Status != nil && before.Status != status
	reopens := input.Status != nil && !closes && (before.ClosedAt != nil || before.Status == "done")
	var changesAsks []string
	if closes || reopens {
		changesAsks = append(changesAsks, key)
	}
	if reopens {
		changesAsks = append(changesAsks, opening.chain...)
	}
	if err := docs.ClaimIssueDocuments(ctx, tx, changesAsks...); err != nil {
		return opening, err
	}
	if statusChanged || input.Rank != nil || restoreRank || priorityProvided || waitsProvided || changesBlockers ||
		parentProvided && !StringPointersEqual(before.Parent, parent) {
		seeds := slices.Concat([]string{key}, before.BlockedBy, targets.targets, opening.rankPlan.Owners)
		if reopens {
			seeds = append(seeds, opening.chain...)
		}
		for _, below := range opening.inheriting {
			seeds = append(seeds, below.Key)
		}
		if opening.rankProjects, err = s.LockRankProjects(ctx, tx, seeds); err != nil {
			return opening, err
		}
	}
	var feed ControllerFeed
	if closes {
		feed.Closed = []string{key}
	}
	if priorityProvided || input.Advances != nil || parentProvided && !StringPointersEqual(before.Parent, parent) {
		feed.Changed = []string{key}
	}
	if err := feed.LockProjects(ctx, tx); err != nil {
		return opening, err
	}
	if input.Rank != nil {
		return opening, boardrank.Lock(ctx, tx, opening.rankPlan.RankProjects...)
	}
	if restoreRank {
		return opening, boardrank.Lock(ctx, tx, project)
	}
	return opening, nil
}

func (s *Server) prepareOpenedIssue(
	ctx context.Context, call IssueWriteCall, read issueWriteRead, opening issueWriteOpening, opened OpenedIssueWrite, scope issueWriteScope,
	prepared func(PreparedIssueWrite) (IssueWriteResult, error),
) (IssueWriteResult, error) {
	input, actor := call.Fields, call.Writer.Actor
	mutation := GoingMutation(ctx)
	restoreRank := mutation != nil && mutation.Rank != nil
	waitsProvided, changesBlockers := read.waits.Provided, read.changesBlockers
	advances, status := read.advances, read.status
	priority, priorityProvided, assignee, assigneeProvided := read.priority, read.priorityProvided, read.assignee, read.assigneeProvided
	parent, parentProvided, components, componentsProvided := read.parent, read.parentProvided, read.components, read.componentsProvided
	repo, repoProvided, dueDate, dueDateProvided := read.repo, read.repoProvided, read.dueDate, read.dueDateProvided
	key, callerProject := call.Key, call.Writer.CallerProject
	closes, p0 := read.closes, read.p0()
	fold, verifiedRead := read.fold, opened.verified
	tx, ledger, documentCtx := opened.Tx, opened.Ledger, opened.DocumentCtx
	before, step, move, inheriting, chain, trees := opening.before, call.Step, opening.move, opening.inheriting, opening.chain, opening.trees
	if call.outageEnd != nil {
		replayed, err := call.outageEnd.prepare(ctx, tx, key)
		if err != nil {
			return IssueWriteResult{}, err
		}
		if replayed {
			return IssueWriteResult{}, tx.Commit(ctx)
		}
	}
	if err := mutation.CheckIssue(before); err != nil {
		return IssueWriteResult{}, err
	}
	if trees != nil {
		if err := trees.Hold(ctx, []string{key}); err != nil {
			return IssueWriteResult{}, err
		}
	}
	s.Hooks.afterIssueLoad(ctx, key)
	if read.parentNamed && parent == nil && before.Parent != nil && parentProvided != parentSeen(ctx, before.Parent) {
		return IssueWriteResult{}, Errorf(apicode.ParentContended,
			"%s changed while this request waited to lock it, so nothing was applied: read the issue and retry", key)
	}
	if fold != nil && before.Status == "done" {
		if err := fold.verifyRetry(ctx, tx, key, call.Writer); err != nil {
			return IssueWriteResult{}, err
		}
		return IssueWriteResult{Issue: before, PreviousLastSeq: before.LastSeq}, nil
	}
	if call.Close != nil {
		answered, err := s.judgeVerifiedClose(ctx, tx, before, call.Close, verifiedRead, call.Writer)
		if err != nil {
			return IssueWriteResult{}, err
		}
		if answered {
			return IssueWriteResult{Issue: before, PreviousLastSeq: before.LastSeq}, nil
		}
	}
	p0Decision, err := decidePatchP0(ctx, tx, call.Writer, before.Project, key, p0, before.Priority, move)
	if err != nil {
		return IssueWriteResult{}, err
	}
	if err := issueSequenceRefusal(input.ExpectedSeq, before, call.Step != nil); err != nil {
		return IssueWriteResult{}, err
	}
	if err := checkIssueAdmission(ctx, tx, call, before); err != nil {
		return IssueWriteResult{}, err
	}
	if step != nil && step.Leaves != nil {
		leaves, err := step.Leaves(ctx, tx, before)
		if err != nil {
			return IssueWriteResult{}, err
		}
		if leaves {
			return IssueWriteResult{Issue: before, PreviousLastSeq: before.LastSeq}, nil
		}
	}
	namedLastSeq, holdsNamed := 0, false
	if step != nil {
		switch {
		case step.Fence == nil && step.Claim == nil:
		case step.Named == key:
			namedLastSeq, holdsNamed = before.LastSeq, true
		case step.Fence != nil || (before.Parent != nil && *before.Parent == step.Named):
			if err := tx.QueryRow(ctx, `select last_seq from issues where key = $1`, step.Named).Scan(&namedLastSeq); err != nil {
				return IssueWriteResult{}, err
			}
			holdsNamed = true
		}
	}
	var commentBody string
	if call.Comment != nil {
		commentBody = call.Comment.Words(before)
	}
	var moved *StatusChangeMove
	if step != nil && step.Moved != nil {
		move := step.Moved(before)
		moved = &move
	}
	if parentProvided && parent != nil {
		if read.parentAbsent {
			return IssueWriteResult{}, parentNotFound(*parent)
		}
		if err := validateIssueParent(ctx, tx, key, callerProject, *parent); err != nil {
			return IssueWriteResult{}, err
		}
	}
	closing := closes && before.ClosedAt == nil
	reopening := input.Status != nil && !closes && before.ClosedAt != nil
	// A status write that opens its issue holds its tree exclusive (mayReopen). One that read its
	// issue open before the locks, and finds it closed under them, does not, so it is refused with
	// 409 PARENT_CONTENDED and the retry plans the reopen.
	if input.Status != nil && !opening.changesGraph && (before.ClosedAt != nil || before.Status == "done") {
		return IssueWriteResult{}, Errorf(apicode.ParentContended,
			"%s closed while this request read it, so its reopen was not locked. Read the issue and retry.", key)
	}
	fields, err := closedIssueWriteRefusal(call, read, before)
	if err != nil {
		return IssueWriteResult{}, err
	}
	var reopen patchReopenDecision
	if reopening {
		reopen, err = s.Deps.ParentStatusRule.decidePatchReopen(ctx, tx, call, before, chain, fields)
		if err != nil {
			return IssueWriteResult{}, err
		}
		if reopen == reopenUndoKept {
			return IssueWriteResult{Issue: before, PreviousLastSeq: before.LastSeq}, nil
		}
	}
	var recheckCloseBasis bool
	if closing && call.Close == nil && read.ordinaryClose() {
		recheckCloseBasis, err = s.ConfirmCloseCheckRead(ctx, tx, key, call.CloseRead)
		if err != nil {
			return IssueWriteResult{}, err
		}
	}
	blockersMoved, err := blockerChangeOf(ctx, tx, callerProject, before, read)
	if err != nil {
		return IssueWriteResult{}, err
	}
	var needsChange *issueNeedsChange
	if changesBlockers {
		needsChange = &blockersMoved
	}
	labels, labelsAfter, labelsMerged, err := patchLabelsOf(call, read, before)
	if err != nil {
		return IssueWriteResult{}, err
	}
	afterParent := before.Parent
	if parentProvided {
		afterParent = parent
	}
	statusChanged := input.Status != nil && before.Status != status
	parentChanged := parentProvided && !StringPointersEqual(before.Parent, afterParent)
	plan := issueWritePlanOfPatch(call, read, before)
	statusAuthority, labelController, err := s.patchStatusRights(ctx, tx, call, before, plan, opening.provenSessions, labels, labelsAfter, reopen, read)
	if err != nil {
		return IssueWriteResult{}, err
	}
	if err := scope.judgeParentStatus(ctx, tx, plan, callerProject); err != nil {
		return IssueWriteResult{}, err
	}
	if input.RefuseOpenForeignChildren {
		if err := refuseOpenForeignChildren(ctx, tx, key, before.Project, callerProject, status); err != nil {
			return IssueWriteResult{}, err
		}
	}
	var heldAdvances []string
	if input.Advances != nil {
		heldAdvances = ownAdvances(before.Advances)
		if err := refuseAdvancesRevision(heldAdvances, before.AdvancesRevision, input.AdvancesRevision, advances); err != nil {
			return IssueWriteResult{}, err
		}
	}
	var projectDefault string
	if assigneeProvided && (before.Assignee == nil) != (assignee == nil) {
		if err := tx.QueryRow(ctx, `select default_assignee from projects where key = $1`, before.Project).Scan(&projectDefault); err != nil {
			return IssueWriteResult{}, err
		}
	}
	var previousClaim *model.IssueClaim
	if closing {
		previousClaim = before.Claim
	}
	var sets []string
	args := []any{key}
	set := func(column string, value any) {
		args = append(args, value)
		sets = append(sets, column+" = $"+strconv.Itoa(len(args)))
	}
	if input.Title != nil {
		set("title", *input.Title)
	}
	writeStatus := input.Status != nil && (!statusAuthority.repeatParkNoop || call.WriteID != "")
	if (opening.checkStatusRights || opening.provenSessions) && status == "todo" && !statusChanged && before.Parent != nil && call.WriteID == "" {
		managed, err := legionManagedStatus(ctx, tx, key)
		if err != nil {
			return IssueWriteResult{}, err
		}
		writeStatus = !managed
	}
	if writeStatus {
		args = append(args, status)
		placeholder := "$" + strconv.Itoa(len(args))
		sets = append(sets, "status = "+placeholder, "closed_at = case when "+placeholder+" = 'done' then now() else null end")
	}
	var rankPlaced boardrank.Placed
	if restoreRank {
		set("rank", *mutation.Rank)
	} else if input.Rank != nil {
		if rankPlaced, err = boardrank.Allocate(ctx, tx, call.rankVisibility, opening.rankPlan); err != nil {
			return IssueWriteResult{}, err
		}
		set("rank", rankPlaced.Rank)
	}
	if priorityProvided {
		set("priority", priority)
	}
	if assigneeProvided {
		set("assignee", assignee)
	}
	if read.parentNamed {
		var parentValue any
		if afterParent != nil {
			parentValue = *afterParent
		}
		set("parent_key", parentValue)
	}
	if input.LabelsAdd != nil {
		if labelsMerged != nil {
			return IssueWriteResult{}, labelsMerged
		}
		set("labels", labels)
	}
	if input.Labels != nil {
		set("labels", labels)
	}
	if input.Route != nil {
		var route any
		if *input.Route != "" {
			route = *input.Route
		}
		set("route", route)
	}
	if repoProvided {
		set("repo", repo)
	}
	if dueDateProvided {
		set("due_date", dueDate)
	}
	linksMoved := needsChange != nil && needsChange.moved()
	changed := len(sets) > 0 || componentsProvided || waitsProvided || linksMoved || input.Advances != nil
	var closingAsks *asking.Withdrawal
	var restored asking.Restoration
	switch {
	case closing:
		closingAsks, err = s.prepareWithdrawal(documentCtx, tx, ledger, key, actor)
	case reopening:
		restored, err = s.restoreAsks(documentCtx, tx, ledger, key, actor)
	}
	if err != nil {
		return IssueWriteResult{}, err
	}
	restoredEvents := restored.Events
	var above reopenAbove
	if reopening && s.Deps.ParentStatusRule.On() {
		if above, err = s.planReopenAbove(documentCtx, tx, ledger, s.Deps.ParentStatusRule, key, chain); err != nil {
			return IssueWriteResult{}, err
		}
		if err := scope.prepareReopenAbove(documentCtx, tx, &above); err != nil {
			return IssueWriteResult{}, err
		}
		restoredEvents = append(restoredEvents, above.restoredEvents()...)
	}
	afterRow := adviceIssueRow{project: before.Project, parent: afterParent, labels: before.Labels}
	afterStatus := before.Status
	if input.Status != nil {
		afterStatus = status
	}
	if labelsAfter != nil {
		afterRow.labels = *labelsAfter
	}
	advice := s.writeAdviceBefore(ctx, tx, call.AdviceRoute, key, actor, afterStatus, afterRow, adviceAsks{
		excluded: closingAsks.AskIDs(),
		opened:   restored.Restored,
	})
	if input.ExternalLinks != nil {
		if err := refuseTakenExternalLinks(ctx, tx, key, before.ExternalLinks, *input.ExternalLinks); err != nil {
			return IssueWriteResult{}, err
		}
	}
	var preparedComment *PreparedIssueComment
	if call.Comment != nil {
		preparedComment, err = s.PrepareIssueComment(documentCtx, tx, IssueOwner(key), call.Comment.Author, commentBody)
		if err != nil {
			return IssueWriteResult{}, err
		}
	}
	var rankOrdersBefore rankOrders
	if statusChanged || input.Rank != nil || restoreRank || priorityProvided || parentChanged || waitsProvided || linksMoved || len(above.moves) > 0 {
		seeds := slices.Concat([]string{key}, before.BlockedBy, read.targets.targets, above.keys())
		for _, position := range rankPlaced.Rewritten {
			seeds = append(seeds, position.Key)
		}
		for _, descendant := range inheriting {
			seeds = append(seeds, descendant.Key)
		}
		if rankOrdersBefore, err = scope.rankOrdersBefore(ctx, tx, opening.rankProjects, seeds); err != nil {
			return IssueWriteResult{}, err
		}
	}
	if call.Close != nil {
		// A write of the project's gated steps takes only the project's owner lock, and it changes which
		// checks verified close counts without a new revision of the issue. The close now holds that lock
		// (the issue is among the rank orders' seeds), so the checks it judged hold through its write.
		if err := s.confirmVerifiedCloseInputs(ctx, tx, key, verifiedRead); err != nil {
			return IssueWriteResult{}, err
		}
	}
	return prepared(func() (IssueWriteResult, error) {
		p0Role, err := recheckPatchP0(ctx, tx, LockProjectP0ControllerMatch, p0Decision, before.Project, key, actor.ID, p0, move)
		if err != nil {
			return IssueWriteResult{}, err
		}
		if statusAuthority, err = recheckStatusController(ctx, tx, lockProjectStatusControllerMatch, call.Writer, before, reopen, statusAuthority, labelController); err != nil {
			return IssueWriteResult{}, err
		}
		if err := boardrank.WriteRun(ctx, tx, rankPlaced.Rewritten); err != nil {
			return IssueWriteResult{}, err
		}
		if changed {
			sets = append(sets, "updated_at = "+issueUpdatedNow)
			if _, err := tx.Exec(ctx, `update issues set `+strings.Join(sets, ", ")+` where key = $1`, args...); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if closing || reopening {
			ledger.IssueOpenChanged(key)
		}
		if err := writeReopenedAbove(ctx, tx, above); err != nil {
			return IssueWriteResult{}, err
		}
		ledger.IssueOpenChanged(above.keys()...)
		if previousClaim != nil {
			if err := writeIssueClaim(ctx, tx, key, nil); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if componentsProvided {
			if err := writeIssueComponents(ctx, tx, key, before.Project, *components); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if waitsProvided {
			if err := writeBlockedBy(ctx, tx, trees, key, before.Project, callerProject, read.targets, blockersMoved.Removed); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if needsChange != nil {
			if err := writeNeedsChange(ctx, tx, trees, key, before.Project, callerProject, read.targets, *needsChange); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if statusAuthority.managingResume {
			if err := requireRunnableChild(ctx, tx, key); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if input.Advances != nil {
			if err := writeIssueAdvances(ctx, tx, key, heldAdvances, advances, actor, s.Clock().Now().UTC()); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if parentProvided && parent != nil {
			if err := assertParentLeavesNoDependencyCycle(ctx, tx, trees, key, *parent); err != nil {
				return IssueWriteResult{}, err
			}
		}

		if input.ExternalLinks != nil {
			if err := writeExternalLinks(ctx, tx, key, *input.ExternalLinks); err != nil {
				return IssueWriteResult{}, err
			}
			changed = true
		}
		if recheckCloseBasis {
			after, err := s.readCloseCheckInputs(ctx, tx, key)
			if err != nil {
				return IssueWriteResult{}, err
			}
			if after.artifact != "" && !call.CloseRead.inputs.basis.equal(after.basis) {
				return IssueWriteResult{}, closeBasisChanged(key)
			}
			if after.artifact != "" && !call.CloseRead.inputs.equalBesideApproval(after) {
				return IssueWriteResult{}, ErrStaleCloseChecks
			}
		}
		if call.Gates != nil {
			publication := DesignGatePublication{By: actor}
			if call.GatesOpen != nil && call.Writer.ProvesProjectDaemon(before.Project) {
				publication.Daemon, publication.Open, publication.OpenPresent = true, call.GatesOpen.Open, true
			}
			if _, _, err := WriteDesignGates(ctx, tx, key, call.Gates, publication); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if !changed {
			if call.outageEnd != nil {
				if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
					return call.outageEnd.queue(ctx, b)
				}); err != nil {
					return IssueWriteResult{}, err
				}
			}
			if scope.commits() {
				if err := ledger.CommitReading(ctx, s.GoingIssueCommit(ctx, "field", before, key, http.StatusOK)); err != nil {
					return IssueWriteResult{}, err
				}
			}
			return IssueWriteResult{Issue: before, Advice: advice, PreviousLastSeq: before.LastSeq, NeedsChange: needsChange}, nil
		}
		owners := []model.Event{IssueOwner(key).Event(actor)}
		ownerKeys := map[string]bool{key: true}
		addOwner := func(parentKey *string) {
			if parentKey == nil || ownerKeys[*parentKey] {
				return
			}
			ownerKeys[*parentKey] = true
			owners = append(owners, IssueOwner(*parentKey).Event(actor))
		}
		if statusChanged {
			addOwner(afterParent)
		}
		if parentChanged {
			addOwner(before.Parent)
			addOwner(afterParent)
		}
		for _, below := range inheriting {
			addOwner(&below.Key)
		}
		for _, owner := range above.owners() {
			addOwner(owner)
		}
		var blockers []string
		if statusChanged && (before.Status == "done") != (status == "done") {
			blockers = append(blockers, before.Key)
		}
		for _, move := range above.moves {
			if move.before.Status == "done" {
				blockers = append(blockers, move.before.Key)
			}
		}
		eligibility, err := scope.eligibilityNotices(ctx, tx, blockers)
		if err != nil {
			return IssueWriteResult{}, err
		}
		for _, notice := range eligibility {
			if !slices.Contains(opening.named, *notice.IssueKey) {
				return IssueWriteResult{}, Errorf(apicode.ParentContended,
					"the issues that wait for %s changed while this request took its locks. Read the issue and retry.", key)
			}
			addOwner(notice.IssueKey)
		}
		if len(owners) > 1 {
			if err := scope.lockEventOwners(ctx, tx, owners); err != nil {
				return IssueWriteResult{}, err
			}
		}
		var withdrawn []asks.Ask
		appended := append([]*model.Event{}, restoredEvents...)
		if closing {
			if withdrawn, appended, err = closingAsks.Write(documentCtx, ledger); err != nil {
				return IssueWriteResult{}, err
			}
		}
		after, err := s.LoadIssue(ctx, tx, key)
		if err != nil {
			return IssueWriteResult{}, err
		}
		kind := model.IssueUpdated
		if statusChanged && after.Status == "done" {
			kind = model.IssueClosed
		}
		changedFields := IssueChangedFields(before, after)
		payload, err := buildIssueWriteEventPayload(ctx, tx, before, after, changedFields)
		if err != nil {
			return IssueWriteResult{}, err
		}
		payload.P0Role = p0Role
		switch {
		case statusAuthority.marked:
			payload.StatusRights = new(true)
		case input.Status == nil || statusAuthority.repeatParkNoop:
			markParkUnchanged(&payload)
		}
		payload.StatusRole = statusAuthority.parkRole
		if statusAuthority.controller && statusChanged || labelController {
			payload.StatusRole = controllerStatusRole
		}
		payload.WriteID = call.WriteID
		payload.AcceptancePreviousStatus = call.acceptancePreviousStatus(before, after, closing)
		payload.ClosedByPerson = closing && call.Writer.Credential.IsPerson()
		if kind == model.IssueClosed {
			if fold != nil {
				if err := workflowstore.RevokeFoldedTaskAttempts(ctx, tx, key); err != nil {
					return IssueWriteResult{}, err
				}
				payload.Close = fold.mark(actor)
			} else {
				payload.Close = call.Close.mark(actor)
			}
		}
		if statusChanged {
			scope.explain(&payload)
		}
		var movedAssignees []string
		if slices.Contains(changedFields, "assignee") {
			reached := func(side *string) string {
				if side == nil {
					return projectDefault
				}
				return *side
			}
			movedAssignees = []string{reached(before.Assignee), reached(after.Assignee)}
		}
		var logins *events.Logins
		if statusChanged || movedAssignees != nil {
			if statusChanged && slices.Contains(changedFields, "closed_at") {
				logins = events.IssueLoginsOf(askrows.RowOpenAsksUnchecked, key, events.MovedLogins(nil, movedAssignees...)...)
			} else {
				payload.ThreadLogins = events.MovedLogins(nil, movedAssignees...)
			}
		}
		var issueNode graphstore.Uncaused
		if len(changedFields) > 0 {
			issueNode, err = graphstore.PlanChangedForRun(ctx, time.Now().UTC(), actor, func() (graphstore.Node, error) {
				var creator model.Actor
				if before.CreatedBy != nil {
					creator = *before.CreatedBy
				}
				return graphstore.IssueNode(key, before.Project, creator, before.CreatedAt), nil
			})
			if err != nil {
				return IssueWriteResult{}, err
			}
			if err := ledger.Queue(func(b *store.WriteBatch) error {
				graphstore.QueueNodes(b, issueNode)
				return nil
			}); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if parentChanged {
			if err := s.Deps.SpecForm.lockSpecTermsOfMove(ctx, tx, before.Parent, after.Parent); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if closing {
			if err := ledger.Queue(func(b *store.WriteBatch) error {
				b.Queue("", `
				update issues set closed_at = clock_timestamp() where key = $1 and closed_at is not null returning closed_at
			`, key).QueryRow(func(row pgx.Row) error { return row.Scan(&after.ClosedAt) })
				return nil
			}); err != nil {
				return IssueWriteResult{}, err
			}
		}
		event, err := s.queueIssueChangeEvent(ledger, kind, actor, payload, logins)
		if err != nil {
			return IssueWriteResult{}, err
		}
		if call.WriteID != "" {
			if err := queueWriteID(ledger, call.WriteID, key); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueCaused(b, issueNode, graphstore.LatestEvent)
			return nil
		}); err != nil {
			return IssueWriteResult{}, err
		}
		appended = append(appended, event)
		if kind == model.IssueClosed && payload.Reason != nil {
			supplement := payload
			supplement.Changed = []string{}
			supplement.WriteID = ""
			supplement.Close = nil
			supplement.FinalClosedAt = true
			updated, err := s.queueIssueChangeEvent(ledger, model.IssueUpdated, actor, supplement, nil)
			if err != nil {
				return IssueWriteResult{}, err
			}
			appended = append(appended, updated)
		}
		// R36's fan-out. The transaction this runs in opens at `pool.BeginTx` and commits at
		// `ledger.CommitReading`; every statement between them, this one included, commits or rolls
		// back together, so no daemon is told of a stop that did not happen. It sits **after** the
		// stopping event is queued (appended above) because the notification's `by_seq` is that
		// event's own sequence, read from the stopped issue's row when the notification inserts.
		//
		// It re-derives no authority. `stopCauseOf` reads the issue's state before and after this
		// write, and the close disposition this same write records on its `issue.closed` event, and
		// nothing else. By the time it runs, a status move has passed `statusAuthority`, a label
		// removal has passed `checkLegionLabelRemoval`, and a close has passed its own authorization:
		// `judgeVerifiedClose` for a reasoned close, `authorizeChildFold` for a fold. So a write that
		// was refused never reaches here, and a write that was permitted is not judged a second time.
		//
		// Cancellation is read from the recorded disposition rather than from `call.close.cancelled`
		// because two writers cancel a close here and only one of them sets that flag: a fold carries
		// its cancellation in `fold.mark`, with `call.close` nil. Reading the flag would stop the
		// descendants of a reasoned cancellation and leave a folded child's running.
		//
		// A stop runs only as planned before the locks (mayStop): with its tree held exclusive and its
		// recipients locked in the one sorted set of owners, with the stopped issue. A stop the plan
		// missed, a label removal from an issue that gained legion after the plan read it, holds neither,
		// so it is refused with 409 PARENT_CONTENDED and the retry plans it. The recipients are read
		// again under the locks. Every Dispatch writer that moves an issue into or out of the set, or
		// opens or closes one, takes the tree lock this stop holds, so the two reads agree; a
		// writer that skipped it would change the set here, and the stop is then refused the same way
		// rather than lock the new recipient late, out of the owner order a concurrent writer takes.
		cancelled := payload.Close != nil && payload.Close.Disposition == model.IssueCloseCancelled
		if cause, stops := stopCauseOf(before, after, cancelled); stops {
			if !opening.mayStop {
				return IssueWriteResult{}, Errorf(apicode.ParentContended,
					"%s changed while this request read it, so its stop was not locked. Read the issue and retry.", key)
			}
			recipients, err := StopFanoutRecipients(ctx, tx, key)
			if err != nil {
				return IssueWriteResult{}, err
			}
			if err := scope.refuseUnlockedStop(key, recipients); err != nil {
				return IssueWriteResult{}, err
			}
			stopEvents, err := s.queueDescendantStops(ledger, actor, key, cause, recipients)
			if err != nil {
				return IssueWriteResult{}, err
			}
			appended = append(appended, stopEvents...)
		}
		if previousClaim != nil {
			released, err := s.QueueEvent(ledger, ClaimEvent(model.IssueReleased, key, actor, after, previousClaim, "closed", payload.Ancestors))
			if err != nil {
				return IssueWriteResult{}, err
			}
			appended = append(appended, released)
		}
		if statusChanged && after.Parent != nil {
			childEvent, err := s.queueChildStatusEvent(ledger, actor, before.Status, after)
			if err != nil {
				return IssueWriteResult{}, err
			}
			appended = append(appended, childEvent)
		}
		movedAbove, aboveEvents, aboveComments, err := s.queueReopenAboveEvents(ctx, tx, ledger, above, scope)
		if err != nil {
			return IssueWriteResult{}, err
		}
		appended = append(appended, aboveEvents...)
		for _, notice := range eligibility {
			event, err := s.QueueEvent(ledger, notice)
			if err != nil {
				return IssueWriteResult{}, err
			}
			appended = append(appended, event)
		}
		if err := s.QueueRankOrderChanges(ctx, tx, ledger, actor, rankOrdersBefore, &appended); err != nil {
			return IssueWriteResult{}, err
		}
		if parentChanged {
			if before.Parent != nil {
				removedEvent, err := s.QueueEvent(ledger, model.ChildRemoved.New(
					IssueOwner(*before.Parent).Event(actor), actor, model.ChildEventPayload{ChildKey: after.Key},
				))
				if err != nil {
					return IssueWriteResult{}, err
				}
				appended = append(appended, removedEvent)
			}
			if after.Parent != nil {
				addedEvent, err := s.QueueEvent(ledger, model.ChildAdded.New(
					IssueOwner(*after.Parent).Event(actor), actor, model.ChildEventPayload{ChildKey: after.Key},
				))
				if err != nil {
					return IssueWriteResult{}, err
				}
				appended = append(appended, addedEvent)
			}
		}
		if len(inheriting) > 0 {
			inherited, err := s.queueInheritedPriorityEvents(ctx, tx, ledger, actor, key, payload.Ancestors, inheriting, move.changed)
			if err != nil {
				return IssueWriteResult{}, err
			}
			appended = append(appended, inherited...)
		}
		if appended, err = s.appendRankRunEvents(ctx, tx, ledger, actor, key, rankPlaced.Rewritten, appended); err != nil {
			return IssueWriteResult{}, err
		}
		if preparedComment != nil {
			commented, stored, err := s.QueuePreparedIssueComment(ctx, tx, ledger, preparedComment)
			if err != nil {
				return IssueWriteResult{}, err
			}
			appended = append(appended, commented)
			commentBody = stored
		}
		var namedEvents []int64
		if step != nil {
			switch {
			case step.Claim != nil:
				var closedAsks []string
				if closing && key == step.Named {
					closedAsks = AskIDs(withdrawn)
				}
				if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
					answered := after
					answered.LastSeq = appendedIssueLastSeq(key, appended)
					entries := []StatusChangeEntry{AnsweredStatusChangeEntry(answered, before.LastSeq)}
					entries = movedAbove.AppendEntries(ctx, entries, call.Writer.CallerProject, func(key string) int {
						return appendedIssueLastSeq(key, appended)
					})
					return queueStatusChangeStep(b, step, entries, moved, namedLastSeq, holdsNamed, closedAsks, &namedEvents)
				}); err != nil {
					return IssueWriteResult{}, err
				}
			case holdsNamed:
				if err := ledger.Queue(func(b *store.WriteBatch) error {
					b.Queue("read back the events of the named issue", `
					select coalesce(array_agg(id order by id), '{}') from events where issue_key = $1 and seq > $2
				`, step.Named, namedLastSeq).QueryRow(func(row pgx.Row) error { return row.Scan(&namedEvents) })
					return nil
				}); err != nil {
					return IssueWriteResult{}, err
				}
			}
		}
		var changedLinks []string
		if input.ExternalLinks != nil {
			changedLinks = changedLinkURLs(before.ExternalLinks, after.ExternalLinks)
			if len(changedLinks) > 0 {
				if err := ledger.Queue(func(b *store.WriteBatch) error {
					s.Deps.Attributor.QueueLinkedReads(b, changedLinks)
					return nil
				}); err != nil {
					return IssueWriteResult{}, err
				}
			}
		}
		if call.outageEnd != nil {
			if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
				return call.outageEnd.queue(ctx, b)
			}); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if !scope.commits() {
			displays := aboveComments
			if call.Comment != nil {
				displays[key] = commentBody
			}
			return IssueWriteResult{
				Issue: after, Advice: advice, PreviousLastSeq: before.LastSeq, Wrote: true, Appended: appended,
				NamedEvents: namedEvents, Closed: closing, Withdrawn: withdrawn, Moved: moved, NeedsChange: needsChange,
				ReopenedAbove: movedAbove, Displays: displays,
			}, nil
		}
		if call.Close != nil {
			if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
				call.Close.queueClosed(b, key)
				return nil
			}); err != nil {
				return IssueWriteResult{}, err
			}
		}
		goingCommit := s.GoingIssueCommit(ctx, "field", before, key, http.StatusOK)
		var admissionReply json.RawMessage
		if _, keyed := ctx.Value(RequestKeyClaimKey{}).(RequestKeyClaim); keyed && input.CheckAdmission && statusChanged {
			priorCommit := goingCommit
			goingCommit = func(ctx context.Context, tx pgx.Tx) error {
				if priorCommit != nil {
					if err := priorCommit(ctx, tx); err != nil {
						return err
					}
				}
				issue := after
				issue.LastSeq = appendedIssueLastSeq(key, appended)
				ProjectWrittenIssue(ctx, tx, &issue)
				reply, err := json.Marshal(displaymodel.WithAdvice(IssuePatchAnswer{Issue: issue, NeedsChange: needsChange, AdmissionChecked: true}, advice))
				if err != nil {
					return fmt.Errorf("encode the checked admission reply: %w", err)
				}
				admissionReply = reply
				point := IssueAdmissionRecovery{Reply: string(reply), Issue: issue.Key, Project: issue.Project, Revision: issue.LastSeq}
				for _, event := range appended {
					if event.ID != 0 && !slices.Contains(point.EventIDs, event.ID) {
						point.EventIDs = append(point.EventIDs, event.ID)
					}
				}
				return BindRequestKeyRecovery(ctx, tx, point)
			}
		}
		if err := ledger.CommitReading(ctx, goingCommit); err != nil {
			return IssueWriteResult{}, writeIDTaken(err, call.WriteID)
		}
		after.LastSeq = appendedIssueLastSeq(key, appended)
		for index, moved := range movedAbove {
			movedAbove[index].issue.LastSeq = appendedIssueLastSeq(moved.issue.Key, appended)
		}
		s.Publish(ctx, AppendedEvents(appended...)...)
		if input.ExternalLinks != nil {
			s.leaveRelinkedHeadsUnread(call.Outliving, changedLinks)
		}
		if call.Comment != nil {
			s.StoreBodyDisplayTrees(ctx, key, commentBody)
		}
		for _, moved := range above.keys() {
			s.StoreBodyDisplayTrees(ctx, moved, aboveComments[moved])
		}
		if closing && (step == nil || !step.SweepsLater) {
			s.SweepClosedIssueAsks(call.Outliving, key, withdrawn, actor)
		}
		return IssueWriteResult{
			Issue: after, Advice: advice, PreviousLastSeq: before.LastSeq, Wrote: true, Appended: appended,
			NamedEvents: namedEvents, Closed: closing, Withdrawn: withdrawn, Moved: moved, NeedsChange: needsChange,
			ReopenedAbove: movedAbove, AdmissionReply: admissionReply,
		}, nil
	})
}

func writeReopenedAbove(ctx context.Context, tx pgx.Tx, above reopenAbove) error {
	if len(above.moves) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		update issues set status = 'in_progress', closed_at = null, updated_at = `+issueUpdatedNow+`
		where key = any($1)
	`, above.keys()); err != nil {
		return fmt.Errorf("reopen the closed issues above %s: %w", above.cause, err)
	}
	return nil
}

var githubIssueLink = regexp.MustCompile(`^https://github\.com/([^/]+/[^/]+)/issues/[0-9]+$`)

const repoLabelPrefix = "repo:"

func ownRepoLabel(labels []string, links []model.ExternalLink) string {
	for _, label := range labels {
		key := strings.ToLower(label)
		repo, isRepoLabel := strings.CutPrefix(key, repoLabelPrefix)
		if !isRepoLabel {
			continue
		}
		for _, link := range links {
			if match := githubIssueLink.FindStringSubmatch(link.URL); match != nil && strings.ToLower(match[1]) == repo {
				return key
			}
		}
	}
	return ""
}

func heldOwnRepoLabel(ctx context.Context, q Queryer, key string) (string, error) {
	var labels []string
	if err := q.QueryRow(ctx, `select labels from issues where key = $1`, key).Scan(&labels); errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	rows, err := q.Query(ctx, IssueExternalLinksStatement, key)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	links, err := ScanExternalLinks(rows)
	if err != nil {
		return "", err
	}
	return ownRepoLabel(labels, links), nil
}

func replacementLabelLimit(own string) labelLimit {
	return func(key string) (int, bool) {
		if own != "" && key == own {
			return 0, false
		}
		return contracts.IssueLabelMax, true
	}
}

func patchLabelsOf(call IssueWriteCall, read issueWriteRead, before model.Issue) (labels []string, after *[]string, merged, err error) {
	input := call.Fields
	own := ownRepoLabel(before.Labels, before.ExternalLinks)
	labels = read.labels
	if input.LabelsAdd != nil {
		labels, merged = mergeIssueLabels(before.Labels, read.labelsAdd, own)
	}
	if input.Labels != nil {
		if labels, err = NormalizeLabels(*input.Labels, replacementLabelLimit(own)); err != nil {
			return nil, nil, nil, err
		}
	}
	if input.Labels != nil || (input.LabelsAdd != nil && merged == nil) {
		after = &labels
	}
	return labels, after, merged, nil
}

func mergeIssueLabels(existing, added []string, own string) ([]string, error) {
	counted := len(existing) + len(added)
	if own != "" {
		counted--
	}
	if counted > contracts.MaxIssueLabels {
		return nil, apiform.CountExceeded(apicode.LabelsInput, "labels", counted, contracts.MaxIssueLabels)
	}
	labels := append(make([]string, 0, len(existing)+len(added)), existing...)
	seen := make(map[string]struct{}, len(existing)+len(added))
	for _, label := range existing {
		seen[LabelKey(label)] = struct{}{}
	}
	for _, label := range added {
		key := LabelKey(label)
		if _, held := seen[key]; held {
			continue
		}
		seen[key] = struct{}{}
		labels = append(labels, label)
	}
	return labels, nil
}

func appendedIssueLastSeq(key string, appended []*model.Event) int {
	last := 0
	for _, event := range appended {
		if event.IssueKey != nil && *event.IssueKey == key && event.Seq > last {
			last = event.Seq
		}
	}
	return last
}

func (s *Server) queueInheritedPriorityEvents(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, written string, ancestors []string,
	inheriting []refs.IssueDescendant, changed []string,
) ([]*model.Event, error) {
	chains := make(map[string][]string, len(inheriting)+1)
	chains[written] = ancestors
	keys := make([]string, 0, len(inheriting))
	for _, below := range inheriting {
		if _, seen := chains[below.Key]; seen {
			continue
		}
		above := chains[below.Parent]
		above = above[:min(len(above), refs.IssueDepthCap-1)]
		chain := make([]string, 0, len(above)+1)
		chains[below.Key] = append(append(chain, below.Parent), above...)
		keys = append(keys, below.Key)
	}
	issues, err := s.loadIssues(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	queued := make([]*model.Event, 0, len(keys))
	for _, key := range keys {
		issue, stored := issues[key]
		if !stored {
			continue
		}
		payload := model.NewIssueEventPayload(issue, model.ReferenceChanges{})
		payload.Changed = changed
		payload.Ancestors = chains[key]
		markParkUnchanged(&payload)
		event, err := s.QueueEvent(ledger, model.IssueUpdated.New(IssueOwner(key).Event(actor), actor, payload))
		if err != nil {
			return nil, err
		}
		queued = append(queued, event)
	}
	return queued, nil
}

func AskIDs(asks []asks.Ask) []string {
	ids := make([]string, 0, len(asks))
	for _, ask := range asks {
		ids = append(ids, ask.ID)
	}
	return ids
}

func isExternalLinksSubset(requested, existing []model.ExternalLink) bool {
	existingURLs := make(map[string]bool, len(existing))
	for _, link := range existing {
		existingURLs[link.URL] = true
	}
	for _, link := range requested {
		if !existingURLs[link.URL] {
			return false
		}
	}
	return true
}

// githubIssueLinkPattern captures the GitHub repository, repository name, number and trailing slash.
var githubIssueLinkPattern = regexp.MustCompile(`^(?i:https?://github\.com/)((?:` + refs.GitHubOwnerPattern + `)/(` + refs.GitHubNamePattern + `))/(?i:issues|pull)/([1-9][0-9]*)(/?)$`)

type githubExternalLink struct {
	lockKey    string
	comparison string
	issuesURL  string
	pullURL    string
}

// githubLinkForms identifies the GitHub number and both URL forms. The comparison retains the
// scheme, trailing slash and exact suffix, and the stored link keeps its original spelling.
func githubLinkForms(linkURL string) (githubExternalLink, bool) {
	end := strings.IndexAny(linkURL, "?#")
	if end < 0 {
		end = len(linkURL)
	}
	address, suffix := linkURL[:end], linkURL[end:]
	match := githubIssueLinkPattern.FindStringSubmatch(address)
	if match == nil || match[2] == "." || match[2] == ".." {
		return githubExternalLink{}, false
	}
	scheme, _, _ := strings.Cut(address, "://")
	base, path := scheme+"://github.com/"+match[1]+"/", match[3]+match[4]
	issuesURL := base + "issues/" + path
	return githubExternalLink{
		lockKey:    githubIssueLockKey(match[1], match[3]),
		comparison: strings.ToLower(issuesURL) + suffix,
		issuesURL:  issuesURL + suffix,
		pullURL:    base + "pull/" + path + suffix,
	}, true
}

// githubIssueLockKey names the reservation shared by imports and patches of one GitHub number.
func githubIssueLockKey(repo, number string) string {
	return strings.ToLower(repo) + "#" + number
}

// lockGitHubIssueLinks takes reservations before the caller reads ownership in a new snapshot.
func lockGitHubIssueLinks(ctx context.Context, tx pgx.Tx, keys []string) error {
	return store.LockAdvisories(ctx, tx, `hashtextextended('external-link:' || $1, 0)`, keys)
}

// refuseTakenExternalLinks checks committed owners in request order. A write holds the GitHub
// link reservations, and an issue may retain any exact spelling it already holds.
func refuseTakenExternalLinks(ctx context.Context, q Queryer, key string, existing, links []model.ExternalLink) error {
	if len(links) == 0 {
		return nil
	}
	var exactURLs, foldedURLs []string
	for _, link := range links {
		if github, ok := githubLinkForms(link.URL); ok {
			foldedURLs = append(foldedURLs, github.issuesURL, github.pullURL)
		} else {
			exactURLs = append(exactURLs, link.URL)
		}
	}
	rows, err := q.Query(ctx, `select l.url, l.issue_key, i.project_key from issue_external_links l join issues i on i.key = l.issue_key
		where (l.url = any($1) or lower(l.url) = any(array(select lower(url) from unnest($2::text[]) as input(url))))
			and l.issue_key <> $3
		order by l.issue_key`, exactURLs, foldedURLs, key)
	if err != nil {
		return err
	}
	viewer, held := ViewerFrom(ctx)
	hides := held && !access.SeesEveryRow(viewer)
	exactOwners := make(map[string]string, len(links))
	foldedOwners := make(map[string]string, len(foldedURLs))
	var url, owner, project string
	if _, err := pgx.ForEachRow(rows, []any{&url, &owner, &project}, func() error {
		if hides && !slices.Contains(viewer.Sees, project) {
			owner = hiddenLinkHolder
		}
		exactOwners[url] = owner
		if github, ok := githubLinkForms(url); ok {
			if prior := foldedOwners[github.comparison]; prior == "" || prior == hiddenLinkHolder {
				foldedOwners[github.comparison] = owner
			}
		}
		return nil
	}); err != nil {
		return err
	}
	retained := make(map[string]bool, len(existing))
	for _, link := range existing {
		retained[link.URL] = true
	}
	for _, link := range links {
		if err := validateExternalURL(link.URL); err != nil {
			return err
		}
		owner := exactOwners[link.URL]
		if (owner == "" || owner == hiddenLinkHolder) && !retained[link.URL] {
			if github, ok := githubLinkForms(link.URL); ok {
				owner = cmp.Or(foldedOwners[github.comparison], owner)
			}
		}
		if owner != "" {
			return Errorf(apicode.ExternalLinkTaken, "%s is already linked from %s", link.URL, owner)
		}
		exactOwners[link.URL] = key
	}
	return nil
}

// transaction holds its id. refuseTakenExternalLinks refused a URL another issue held before the
func writeExternalLinks(ctx context.Context, tx pgx.Tx, key string, links []model.ExternalLink) error {
	urls := make([]string, len(links))
	kinds := make([]string, len(links))
	for index, link := range links {
		urls[index] = link.URL
		kinds[index] = cmp.Or(link.Kind, "url")
	}
	if _, err := tx.Exec(ctx, `delete from issue_external_links where issue_key = $1`, key); err != nil {
		return err
	}
	if len(links) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `
		insert into issue_external_links (issue_key, url, kind)
		select $1, link.url, link.kind from unnest($2::text[], $3::text[]) as link(url, kind)
		order by link.url
		on conflict (url) do nothing
		returning url
	`, key, urls, kinds)
	if err != nil {
		return err
	}
	written, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, url := range slices.Sorted(slices.Values(urls)) {
		if !slices.Contains(written, url) {
			return Errorf(apicode.ExternalLinkTaken, "%s is already linked from another issue", url)
		}
	}
	return nil
}

func (s *Server) leaveRelinkedHeadsUnread(ctx context.Context, changed []string) {
	if len(changed) == 0 {
		return
	}
	if err := s.Deps.Attributor.LeaveLinkedHeadsUnread(ctx, s.Deps.Store.Pool, changed); err != nil {
		slog.Warn("dispatch: leave the pull request heads of changed links unread", "links", len(changed), "error", err)
	}
}

func changedLinkURLs(before, after []model.ExternalLink) []string {
	held := make(map[string]bool, len(before))
	for _, link := range before {
		held[link.URL] = true
	}
	var changed []string
	for _, link := range after {
		if held[link.URL] {
			delete(held, link.URL)
			continue
		}
		changed = append(changed, link.URL)
	}
	for url := range held {
		changed = append(changed, url)
	}
	return changed
}
