package api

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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const IssuePatchApplicationName = "dispatch-issue-patch"

const issueUpdatedNow = "greatest(updated_at, clock_timestamp())"

type updateIssueInput struct {
	Title          *string               `json:"title"`
	Status         *string               `json:"status"`
	FoldedInto     *string               `json:"folded_into,omitempty"`
	FoldReason     *string               `json:"fold_reason,omitempty"`
	Rank           *rankInput            `json:"rank"`
	Labels         *[]string             `json:"labels"`
	LabelsAdd      *[]string             `json:"labels_add"`
	ExpectedSeq    *int64                `json:"expected_sequence"`
	CheckAdmission bool                  `json:"check_admission"`
	Priority       json.RawMessage       `json:"priority"`
	Route          *string               `json:"route"`
	ExternalLinks  *[]model.ExternalLink `json:"external_links"`
	Assignee       json.RawMessage       `json:"assignee"`
	Parent         json.RawMessage       `json:"parent"`
	Needs          json.RawMessage       `json:"needs"`
	BlockedBy      json.RawMessage       `json:"blocked_by"`
	waits          issueWaitsInput
	NeedsAdd       *[]string `json:"needs_add"`
	NeedsRemove    *[]string `json:"needs_remove"`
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

func (s *server) patchIssue(w http.ResponseWriter, r *http.Request) {
	var input updateIssueInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.answerIssueWrite(w, r, issueWriteCall{fields: input})
}

func (s *server) answerIssueWrite(w http.ResponseWriter, r *http.Request, call issueWriteCall) {
	writer, err := s.requestWriter(r, call.fields.Actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if call.fields.Labels != nil {
		warnOfALoneCR(r, "labels", (*call.fields.Labels)...)
	}
	if call.fields.LabelsAdd != nil {
		warnOfALoneCR(r, "labels_add", (*call.fields.LabelsAdd)...)
	}
	if call.fields.ExternalLinks != nil {
		for _, link := range *call.fields.ExternalLinks {
			warnOfALoneCR(r, "external_links.url", link.URL)
		}
	}
	call.writer, call.key = writer, r.PathValue("key")
	call.outliving, call.adviceRoute = outlivingTheClient(r), routeName(r.Context())
	written, err := s.writeIssue(r.Context(), call)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if written.admissionReply != nil {
		WriteJSON(w, http.StatusOK, written.admissionReply)
		return
	}
	projectWrittenIssue(r.Context(), s.deps.Store.Pool, &written.issue)
	WriteJSON(w, http.StatusOK, withAdvice(issuePatchAnswer{Issue: written.issue, NeedsChange: written.needsChange,
		AdmissionChecked: call.fields.CheckAdmission}, written.advice))
}

type issuePatchAnswer struct {
	model.Issue
	NeedsChange      *issueNeedsChange `json:"needs_change,omitempty"`
	AdmissionChecked bool              `json:"admission_checked,omitempty"`
}

type issueAdmissionRecovery struct {
	Reply    string  `json:"admission_reply"`
	Issue    string  `json:"admission_issue"`
	Project  string  `json:"admission_project"`
	Revision int     `json:"admission_revision"`
	EventIDs []int64 `json:"event_ids"`
}

func (s *server) replayIssueAdmission(w http.ResponseWriter, r *http.Request, point issueAdmissionRecovery, _ []byte) {
	ctx := r.Context()
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !writer.provesProjectDaemon(point.Project) {
		s.writeHandlerError(w, r, errorf(apicode.StatusWriteNotPermitted, "only the issue project's daemon can recover its admission receipt"))
		return
	}
	reply, _, err := projectKeptIssueAnswer(ctx, s.deps.Store.Pool, http.StatusOK, []byte(point.Reply))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reply, err = projectAdmissionLinks(ctx, s.deps.Store.Pool, reply)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	eventIDs, err := s.visibleAdmissionEventIDs(ctx, point.EventIDs)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, recipientJSON{body: reply, recipients: s.writeRecipients(ctx, eventIDs)})
}

func (s *server) visibleAdmissionEventIDs(ctx context.Context, ids []int64) ([]int64, error) {
	if !viewerHidesRows(ctx) || len(ids) == 0 {
		return ids, nil
	}
	viewer, _ := viewerFrom(ctx)
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select e.id from unnest($1::bigint[]) with ordinality r(id, place)
		join events e on e.id = r.id
		where e.issue_key is not null and `+access.IssueProjectClause("e.issue_key", "$2")+`
		order by r.place`, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read visible admission receipt events: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

type issueWriteCall struct {
	writer         issueWriter
	key            string
	fields         updateIssueInput
	gates          []issueDesignGate
	closeRead      *closeCheckRead
	closeRetry     *closeLockRetry
	outliving      context.Context
	adviceRoute    string
	comment        *issueComment
	step           *issueWriteCallStep
	outageEnd      *outageEndWrite
	close          *issueCloseRequest
	writeID        string
	rankVisibility []byte
}

type issueWriteCallStep struct {
	named       string
	fence       *issueWriteFence
	claim       *requestKeyClaim
	leaves      func(ctx context.Context, tx pgx.Tx, before model.Issue) (bool, error)
	moved       func(before model.Issue) statusChangeMove
	sweepsLater bool
}

type issueWriteFence struct {
	sequence int64
	own      map[int64]bool
}

// refuseForeignEvents is the fence of one step, which holds the named issue's owner lock: 409
func (fence *issueWriteFence) refuseForeignEvents(ctx context.Context, tx pgx.Tx, named string) error {
	rows, err := tx.Query(ctx, `select id from events where issue_key = $1 and seq > $2 order by id`, named, fence.sequence)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !fence.own[id] {
			return errIssueChanged()
		}
	}
	return nil
}

func errIssueChanged() error {
	return errorf(apicode.IssueChanged, "issue changed since the hand-over read")
}

type issueWriteResult struct {
	issue           model.Issue
	advice          *writeAdvice
	previousLastSeq int
	wrote           bool
	appended        []*model.Event
	namedEvents     []int64
	closed          bool
	withdrawn       []model.Ask
	moved           *statusChangeMove
	needsChange     *issueNeedsChange
	reopenedAbove   reopenedIssues
	displays        map[string]string
	admissionReply  json.RawMessage
}

type preparedIssueWrite func() (issueWriteResult, error)

type openedIssueWrite struct {
	tx           pgx.Tx
	ledger       *docs.Ledger
	documentCtx  context.Context
	verified     *verifiedCloseCheckRead
	ownersLocked func() error
}

type issueWriteTransaction struct {
	plan           issueWritePlan
	projected      map[string][]model.Ask
	named          string
	reason         *string
	chains         map[string][]string
	dependencies   []string
	provenSessions map[string]bool
	owners         []string
	rankSeeds      []string
	unblocked      []string
}

func (joined *issueWriteTransaction) holdsOwner(key string) bool {
	_, held := slices.BinarySearch(joined.owners, key)
	return held
}

func (joined *issueWriteTransaction) explain(payload *model.IssueEventPayload) {
	if joined == nil || joined.reason == nil {
		return
	}
	payload.Reason = joined.reason
	if payload.Key != joined.named {
		payload.Cause = &model.IssueEventCause{Kind: model.IssueEventCauseStatus, Issue: joined.named}
	}
}

// parkPlansStop answers whether a status write to status, from the status prior its issue stood in
// when the write read it before any lock, is planned as a stop. A park is a stop only from a status
// that is not parked (stopCauseOf): a move between two parked statuses, backlog to icebox, stops
// nothing, so it plans no stop and takes no lock for one. A park this read misses, of an issue that
// left the parked statuses before the write locked it, is refused 409 PARENT_CONTENDED under the
// locks. A status the write could not read ("") is not parked, so a park from it plans a stop.
func parkPlansStop(prior, status string) bool {
	return isBacklogStatus(status) && !isBacklogStatus(prior)
}

func statusWriteLocksDependencies(prior string, open bool, status string) bool {
	return status == "done" || !open || parkPlansStop(prior, status)
}

func issuesWaitingOn(ctx context.Context, tx pgx.Tx, blockers []string) ([]string, error) {
	notices, err := events.IssueEligibilityNotices(ctx, tx, blockers, issueEligibilityActor)
	if err != nil {
		return nil, err
	}
	waiting := make([]string, 0, len(notices))
	for _, notice := range notices {
		waiting = append(waiting, *notice.IssueKey)
	}
	return waiting, nil
}

// issueEligibilityActor writes the issue.eligibility_changed notice on each open issue a blocker
// waits: the notice is Dispatch's, never the blocker's writer's, whose project a reader of the
// waiting issue may not see.
var issueEligibilityActor = model.Actor{Kind: "system", ID: "issue-eligibility"}

type issueWriteRead struct {
	changesBlockers               bool
	waits                         issueWaitsInput
	blockerAdds, blockerRemoves   []string
	advances                      []string
	status                        string
	labels, labelsAdd             []string
	priority                      *int
	priorityProvided              bool
	assignee                      *string
	assigneeProvided              bool
	parent                        *string
	parentProvided                bool
	components                    *componentsInput
	componentsProvided            bool
	repo, dueDate                 *string
	repoProvided, dueDateProvided bool
	parentKey                     string
	targets                       issueWaitsInput
	closes                        bool
	fold                          *issueFold
	p0                            p0Write
}

func (s *server) readIssueWrite(ctx context.Context, call issueWriteCall) (issueWriteRead, error) {
	input := call.fields
	var read issueWriteRead
	read.changesBlockers = input.NeedsAdd != nil || input.NeedsRemove != nil
	if input.waits.provided && read.changesBlockers {
		return issueWriteRead{}, errorf(apicode.BlockedByInput, "%s cannot be set beside needs_add or needs_remove", input.waits.field)
	}
	var err error
	if read.waits, err = resolveIssueWaits(input.waits); err != nil {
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
			return issueWriteRead{}, errorf(apicode.InvalidIssue, "title must not be blank")
		}
		if length := text.Units16(*input.Title); length > contracts.IssueTitleMax {
			return issueWriteRead{}, capExceededError("title", length, contracts.IssueTitleMax)
		}
	}
	if input.Status != nil {
		read.status = strings.TrimSpace(*input.Status)
		if read.status == "" {
			return issueWriteRead{}, errorf(apicode.InvalidIssue, "status must not be blank")
		}
		if !model.IsIssueStatus(read.status) {
			return issueWriteRead{}, errorf(apicode.InvalidStatus, "status is not in the Legion lifecycle")
		}
	}
	if input.RefuseOpenForeignChildren && read.status != "retro" && read.status != "done" {
		return issueWriteRead{}, errorf(apicode.InvalidIssue, "refuse_open_foreign_children goes only with status retro or done")
	}
	if input.Route != nil && *input.Route != "" {
		if _, err := model.ParseRoute(*input.Route); err != nil {
			return issueWriteRead{}, errorf(apicode.RouteInvalid, "invalid route")
		}
	}
	if input.Labels != nil && input.LabelsAdd != nil {
		return issueWriteRead{}, errorf(apicode.LabelsInput, "labels and labels_add cannot both be set")
	}
	if input.Labels != nil {
		own := ""
		if slices.ContainsFunc(*input.Labels, func(value string) bool {
			return strings.HasPrefix(strings.ToLower(strings.TrimSpace(value)), repoLabelPrefix)
		}) {
			if own, err = heldOwnRepoLabel(ctx, s.deps.Store.Pool, call.key); err != nil {
				return issueWriteRead{}, err
			}
		}
		if read.labels, err = normalizeLabels(*input.Labels, replacementLabelLimit(own)); err != nil {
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
	if read.assignee, read.assigneeProvided, err = s.parseIssueAssignee(ctx, input.Assignee, call.key); err != nil {
		return issueWriteRead{}, err
	}
	if read.parent, read.parentProvided, err = parseIssueParent(input.Parent); err != nil {
		return issueWriteRead{}, err
	}
	if read.components, read.componentsProvided, err = parseIssueComponents(input.Components); err != nil {
		return issueWriteRead{}, err
	}
	if read.repo, read.repoProvided, err = parseIssueRepo(input.Repo, "repo", apicode.InvalidIssue); err != nil {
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
	read.targets = read.waits
	if input.NeedsAdd != nil {
		read.targets = needsAddWaits(read.blockerAdds)
	}
	callerProject := call.writer.callerProject
	if (callerProject != "" || viewerHidesRows(ctx)) && (read.parentKey != "" || len(read.targets.targets) > 0) {
		if _, err := foreignDependencyTargets(ctx, s.deps.Store.Pool, callerProject, callerProject, read.targets, read.parentKey); err != nil {
			return issueWriteRead{}, err
		}
	}
	read.closes = input.Status != nil && read.status == "done"
	read.p0 = p0Write{priority: read.priority, namesPriority: read.priorityProvided, parent: read.parent, namesParent: read.parentProvided}
	return read, nil
}

func (s *server) writeIssueAttempt(ctx context.Context, call issueWriteCall) (_ issueWriteResult, attemptErr error) {
	requestCtx := ctx
	if call.closeRetry != nil && call.closeRetry.ctx != nil {
		ctx = call.closeRetry.ctx
	}
	readingClose := true
	defer func() {
		if readingClose && call.closeRetry != nil && call.closeRetry.ctx != nil && call.closeRetry.ctx.Err() != nil &&
			requestCtx.Err() == nil && errors.Is(attemptErr, context.DeadlineExceeded) {
			attemptErr = errCloseLocksContended
		}
	}()
	read, err := s.readIssueWrite(ctx, call)
	if err != nil {
		return issueWriteResult{}, err
	}
	fold, err := parseIssueFold(call.fields, call.key, read.status)
	if err != nil {
		return issueWriteResult{}, err
	}
	read.fold = fold
	verifiedRead, err := s.readCloseBeforeWrite(ctx, &call, read)
	if err != nil {
		return issueWriteResult{}, err
	}
	pool, err := s.readyPool()
	if err != nil {
		return issueWriteResult{}, err
	}
	options := pgx.TxOptions{IsoLevel: pgx.ReadCommitted}
	var tx pgx.Tx
	exact := verifiedRead.readsExactBranches()
	if exact {
		if err := s.confirmVerifiedCloseExactBranches(ctx, verifiedRead); err != nil {
			return issueWriteResult{}, err
		}
		if call.closeRetry.ctx == nil {
			call.closeRetry.ctx, call.closeRetry.stop = s.clock().WithTimeout(ctx, closeLockRetryWindow)
		}
		tx, err = pool.BeginTxWithAcquireBound(requestCtx, call.closeRetry.ctx, options)
		if errors.Is(err, store.ErrAcquireWait) {
			return issueWriteResult{}, errCloseLocksContended
		}
	} else {
		tx, err = pool.BeginTx(ctx, options)
	}
	if err != nil {
		return issueWriteResult{}, fmt.Errorf("begin transaction: %w", err)
	}
	readingClose = false
	ctx = requestCtx
	defer tx.Rollback(ctx)
	var oldLockTimeout string
	takingCloseLocks := exact
	if exact {
		if err := tx.QueryRow(ctx, `select current_setting('lock_timeout')`).Scan(&oldLockTimeout); err != nil {
			return issueWriteResult{}, fmt.Errorf("read the lock timeout for verified close: %w", err)
		}
		if _, err := tx.Exec(ctx, `set local lock_timeout = '1ms'`); err != nil {
			return issueWriteResult{}, fmt.Errorf("bound locks for verified close: %w", err)
		}
		defer func() {
			var lock *pgconn.PgError
			var rank *boardrank.Contended
			if takingCloseLocks && (errors.As(attemptErr, &lock) && lock.Code == "55P03" || errors.As(attemptErr, &rank)) {
				attemptErr = errCloseLocksContended
			}
		}()
	}
	if err := verifiedRead.lockDeployInputs(ctx, tx); err != nil {
		return issueWriteResult{}, err
	}
	documentCtx, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	opened := openedIssueWrite{
		tx: tx, ledger: ledger, documentCtx: documentCtx, verified: verifiedRead,
		ownersLocked: func() error {
			if !exact {
				return nil
			}
			if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, oldLockTimeout); err != nil {
				return fmt.Errorf("restore the lock timeout for verified close writes: %w", err)
			}
			takingCloseLocks = false
			return nil
		},
	}
	return s.prepareIssueWrite(ctx, call, read, opened, nil, func(apply preparedIssueWrite) (issueWriteResult, error) {
		return apply()
	})
}

func (s *server) readCloseBeforeWrite(ctx context.Context, call *issueWriteCall, read issueWriteRead) (*verifiedCloseCheckRead, error) {
	if !read.closes || read.fold != nil {
		return nil, nil
	}
	if err := s.probeEqualMove(ctx, *call); err != nil {
		return nil, err
	}
	if err := s.refuseP0BeforeSettlement(ctx, call.writer, call.key, read.p0); err != nil {
		return nil, err
	}
	var replacement *[]string
	if call.fields.Labels != nil {
		replacement = &read.labels
	}
	if !call.close.needsManagingParent() {
		if err := s.refuseUnauthorizedCloseBeforeSettlement(ctx, *call, read.parentProvided, read.parent, replacement, read.labelsAdd); err != nil {
			return nil, err
		}
	}
	if call.close != nil {
		settleCtx := call.outliving
		if call.closeRetry.ctx != nil {
			settleCtx = ctx
		}
		s.settleIssueBeforeClose(settleCtx, call.key)
		return s.readVerifiedCloseChecks(ctx, call.key)
	}
	if call.closeRead != nil {
		return nil, nil
	}
	edit, err := newCloseBasisEdit(call.fields.ExternalLinks, read.repo, read.repoProvided, read.parent, read.parentProvided)
	if err != nil {
		return nil, err
	}
	if call.closeRead, err = s.readCloseChecks(ctx, call.key, edit, false); err != nil {
		return nil, err
	}
	if call.closeRead != nil && call.closeRead.refusal == nil {
		s.settleIssueBeforeClose(call.outliving, call.key)
	}
	return nil, nil
}

func (s *server) prepareIssueWrite(
	ctx context.Context, call issueWriteCall, read issueWriteRead, opened openedIssueWrite, joined *issueWriteTransaction,
	prepared func(preparedIssueWrite) (issueWriteResult, error),
) (issueWriteResult, error) {
	input, actor := call.fields, call.writer.actor
	mutation := goingMutation(ctx)
	restoreRank := mutation != nil && mutation.rank != nil
	waits, waitsProvided, changesBlockers := read.waits, read.waits.provided, read.changesBlockers
	blockerAdds, blockerRemoves, advances, status := read.blockerAdds, read.blockerRemoves, read.advances, read.status
	labels, labelsAdd := read.labels, read.labelsAdd
	priority, priorityProvided, assignee, assigneeProvided := read.priority, read.priorityProvided, read.assignee, read.assigneeProvided
	parent, parentProvided, components, componentsProvided := read.parent, read.parentProvided, read.components, read.componentsProvided
	repo, repoProvided, dueDate, dueDateProvided := read.repo, read.repoProvided, read.dueDate, read.dueDateProvided
	key, parentKey, targets, callerProject := call.key, read.parentKey, read.targets, call.writer.callerProject
	closes, p0 := read.closes, read.p0
	fold, verifiedRead := read.fold, opened.verified
	tx, ledger, documentCtx := opened.tx, opened.ledger, opened.documentCtx
	if err := mutation.prepareIssueWrite(ctx, tx); err != nil {
		return issueWriteResult{}, err
	}
	if s.deps.TestHooksEnabled {
		if _, err := tx.Exec(ctx, `select set_config('application_name', $1, true)`, IssuePatchApplicationName); err != nil {
			return issueWriteResult{}, fmt.Errorf("name the transaction: %w", err)
		}
	}
	rankPlan, err := planBoardMove(ctx, tx, call)
	if err != nil {
		return issueWriteResult{}, err
	}

	// A write that may stop its issue is planned here, before any lock, because a stop locks more
	// than its own write needs. The plan must hold whenever stopCauseOf can stop the issue below; a
	// stop it misses is refused 409 PARENT_CONTENDED there. A reasoned close is read by its reason,
	// not by `call.close.cancelled`: judgeVerifiedClose sets that flag only after the locks, and only
	// a close with a reason can be cancelled (issue_close.go). A label list without legion is a stop
	// only when the issue carries legion now; read unlocked, a label a concurrent write adds is the
	// stop the plan misses.
	mayCancel := closes && (fold != nil || call.close != nil && call.close.reason != "")
	// A status write takes the dependency locks when it can open or close an issue: a close, or a move
	// out of an issue that is not open now (stopFanoutOpenSQL), read unlocked here as the labels are
	// below; a reopen this read misses is refused once the issue is locked. A blocker is met by its
	// done status (issue_unmet_blockers), so a reopen can unmeet the blocker a checked admission reads,
	// and must not commit between that read and the admission's commit. A move between two open
	// statuses changes no blocker and no stop's open descendants, and takes none. The same read gives
	// the status a park moves out of (parkPlansStop).
	mayReopen, prior := false, ""
	if input.Status != nil && !closes {
		if err := tx.QueryRow(ctx, `select not (`+stopFanoutOpenSQL+`), i.status from issues i where i.key = $1`, key).Scan(&mayReopen, &prior); err != nil &&
			!errors.Is(err, pgx.ErrNoRows) {
			return issueWriteResult{}, err
		}
	}
	mayPark := input.Status != nil && parkPlansStop(prior, status)
	mayRemoveLegion := false
	if input.Labels != nil && !carriesLegion(labels) {
		var current []string
		if err := tx.QueryRow(ctx, `select labels from issues where key = $1`, key).Scan(&current); err != nil &&
			!errors.Is(err, pgx.ErrNoRows) {
			return issueWriteResult{}, err
		}
		mayRemoveLegion = carriesLegion(current)
	}
	mayStop := mayCancel || mayPark || mayRemoveLegion
	// A planned stop takes the dependency locks that every parent write and every status write that
	// opens or closes an issue takes, so no issue joins or leaves the stopped issue's open descendants
	// while the stop runs: the recipients it reads below are the ones it commits with. A park or a
	// label removal need not open or close its issue, so it takes them as a planned stop; without
	// them a reparent under a closed descendant, whose owner the stop does not lock, could land
	// between the stop's last read of its recipients and its commit.
	dependencyWrite := waitsProvided || changesBlockers || parentProvided || priorityProvided ||
		input.RefuseOpenForeignChildren || input.CheckAdmission || fold != nil || mayStop ||
		input.Status != nil && statusWriteLocksDependencies(prior, !mayReopen, status)
	ruleStatus := input.Status != nil && s.deps.ParentStatusRule.On()
	var checkStatusRights, provenSessions, authorityChain bool
	var project string
	readsProject := dependencyWrite || input.Status != nil || input.Rank != nil || restoreRank
	if readsProject {
		if err := tx.QueryRow(ctx, `select project_key from issues where key = $1`, key).Scan(&project); err != nil {
			return issueWriteResult{}, err
		}
		if input.Status != nil || parentProvided {
			if joined == nil {
				provenSessions, err = readProvenSessionsShared(ctx, tx, project)
				if err != nil {
					return issueWriteResult{}, err
				}
			} else if on, read := joined.provenSessions[project]; read {
				provenSessions = on
			} else {
				return issueWriteResult{}, fmt.Errorf("the state write of %s writes %s without the proven-sessions setting of %s", joined.named, key, project)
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
			return issueWriteResult{}, err
		}
	}
	if readsProject {
		checkStatusRights = ruleStatus && s.deps.ParentStatusRule.holds(project)
		if dependencyWrite {
			if joined == nil {
				if err := lockIssueDependencyWrite(ctx, tx, project, callerProject, targets, parentKey); err != nil {
					return issueWriteResult{}, err
				}
			} else if _, locked := slices.BinarySearch(joined.dependencies, project); !locked {
				return issueWriteResult{}, fmt.Errorf("the state write of %s writes %s without the dependency lock of %s", joined.named, key, project)
			}
		}
		if input.CheckAdmission {
			if err := store.LockDeliveryEvidenceForAdmission(ctx, tx); err != nil {
				return issueWriteResult{}, err
			}
		}
		authorityChain = checkStatusRights || provenSessions || fold != nil
		if restoreRank || (input.Rank != nil && !rankPlan.Equal) {
			if err := boardrank.Lock(ctx, tx, project); err != nil {
				return issueWriteResult{}, err
			}
		}
	}

	if call.outageEnd != nil {
		replayed, err := call.outageEnd.prepare(ctx, tx, key)
		if err != nil {
			return issueWriteResult{}, err
		}
		if replayed {
			if err := tx.Commit(ctx); err != nil {
				return issueWriteResult{}, err
			}
			return issueWriteResult{}, nil
		}
	}

	parentAbsent, err := readPatchIssues(ctx, tx, key, parentKey)
	if err != nil {
		return issueWriteResult{}, err
	}
	moveWrite := p0
	if parentAbsent {
		moveWrite.parent = nil
	}
	var move priorityMove
	var inheriting []refs.IssueDescendant
	if priorityProvided || parentProvided {
		if move, err = readPriorityMove(ctx, tx, key, moveWrite); err != nil {
			return issueWriteResult{}, err
		}
		if len(move.changed) > 0 {
			if inheriting, err = refs.IssueInheritingDescendantRows(ctx, tx, key); err != nil {
				return issueWriteResult{}, err
			}
		}
	}

	named := make([]string, 0, 3+len(inheriting))
	if fold != nil {
		named = append(named, fold.target)
	}
	if parent != nil && !parentAbsent {
		named = append(named, *parent)
		if authorityChain {
			var ancestors []string
			if err := tx.QueryRow(ctx, `select `+sameProjectAncestorsTerm("$1", "$2"), *parent, project).Scan(&ancestors); err != nil {
				return issueWriteResult{}, err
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
		named = append(named, rankPlan.Owners...)
	}
	step := call.step
	if step != nil && step.fence != nil {
		named = append(named, step.named)
	}
	for _, below := range inheriting {
		named = append(named, below.Key)
	}
	// A planned stop reads its recipients here, before the first owner lock, so that they join the one
	// sorted set of owners this write locks rather than being locked one at a time after it.
	var stopOwners []string
	if mayStop && joined == nil {
		stopOwners, err = stopFanoutRecipients(ctx, tx, key)
		if err != nil {
			return issueWriteResult{}, err
		}
		named = append(named, stopOwners...)
	}
	if joined == nil && (closes || mayReopen) {
		blockers := []string{key}
		if mayReopen {
			above, err := refs.IssueAncestors(ctx, tx, key)
			if err != nil {
				return issueWriteResult{}, err
			}
			blockers = append(blockers, above...)
		}
		waiting, err := issuesWaitingOn(ctx, tx, blockers)
		if err != nil {
			return issueWriteResult{}, err
		}
		named = append(named, waiting...)
	}
	if input.CheckAdmission {
		// checkIssueAdmission reads the blockers at READ COMMITTED. Their owner locks, taken here in
		// the one lock order with the issue's own (store.LockOwners), make a write of a blocker -
		// every status write takes its issue's owner lock - either commit before that read, which
		// then sees it, or wait for this write's commit. The dependency lock taken above holds the
		// blocker set itself, so a plain status write needs no dependency lock.
		blockers, err := readAdmissionBlockerKeys(ctx, tx, key)
		if err != nil {
			return issueWriteResult{}, err
		}
		named = append(named, blockers...)
	}
	var chain []string
	if joined != nil {
		chain = joined.chains[key]
	} else if input.Status != nil || parentProvided {
		chain, err = lockPatchOwnersAndParent(ctx, tx, key, ruleStatus && !closes, authorityChain || call.close.needsManagingParent(), named...)
	} else {
		err = lockPatchOwners(ctx, tx, key, named...)
	}
	if err != nil {
		return issueWriteResult{}, err
	}
	if rankPlan.Equal {
		if err := boardrank.TryRankKeys(ctx, tx, rankPlan.RankProjects); err != nil {
			return issueWriteResult{}, err
		}
	}
	if step != nil && step.fence != nil {
		if err := step.fence.refuseForeignEvents(ctx, tx, step.named); err != nil {
			return issueWriteResult{}, err
		}
	}
	before, err := s.loadIssue(ctx, tx, key)
	if err != nil {
		return issueWriteResult{}, err
	}
	if err := mutation.checkIssue(before); err != nil {
		return issueWriteResult{}, err
	}
	if s.afterIssueLoad != nil {
		s.afterIssueLoad(ctx, key)
	}
	if fold != nil && before.Status == "done" {
		if err := fold.verifyRetry(ctx, tx, key, call.writer); err != nil {
			return issueWriteResult{}, err
		}
		return issueWriteResult{issue: before, previousLastSeq: before.LastSeq}, nil
	}
	if call.close != nil {
		if err := opened.ownersLocked(); err != nil {
			return issueWriteResult{}, err
		}
		answered, err := s.judgeVerifiedClose(ctx, tx, before, call.close, verifiedRead, call.writer)
		if err != nil {
			return issueWriteResult{}, err
		}
		if answered {
			return issueWriteResult{issue: before, previousLastSeq: before.LastSeq}, nil
		}
	}
	p0Decision, err := decidePatchP0(ctx, tx, call.writer, before.Project, key, p0, before.Priority, move)
	if err != nil {
		return issueWriteResult{}, err
	}
	if input.ExpectedSeq != nil && *input.ExpectedSeq != int64(before.LastSeq) {
		if call.step == nil {
			return issueWriteResult{}, errorf(apicode.IssueChanged, "the issue changed since the sequence you read")
		}
		return issueWriteResult{}, errIssueChanged()
	}
	if input.CheckAdmission {
		if input.ExpectedSeq == nil {
			return issueWriteResult{}, errorf(apicode.StatusWriteInput, "expected_sequence is required to check issue admission")
		}
		if err := checkIssueAdmission(ctx, tx, before, call.writer); err != nil {
			return issueWriteResult{}, err
		}
	}
	if step != nil && step.leaves != nil {
		leaves, err := step.leaves(ctx, tx, before)
		if err != nil {
			return issueWriteResult{}, err
		}
		if leaves {
			return issueWriteResult{issue: before, previousLastSeq: before.LastSeq}, nil
		}
	}
	namedLastSeq, holdsNamed := 0, false
	if step != nil {
		switch {
		case step.fence == nil && step.claim == nil:
		case step.named == key:
			namedLastSeq, holdsNamed = before.LastSeq, true
		case step.fence != nil || (before.Parent != nil && *before.Parent == step.named):
			if err := tx.QueryRow(ctx, `select last_seq from issues where key = $1`, step.named).Scan(&namedLastSeq); err != nil {
				return issueWriteResult{}, err
			}
			holdsNamed = true
		}
	}
	var commentBody string
	if call.comment != nil {
		commentBody = call.comment.words(before)
	}
	var moved *statusChangeMove
	if step != nil && step.moved != nil {
		move := step.moved(before)
		moved = &move
	}
	if parentProvided && parent != nil {
		if parentAbsent {
			return issueWriteResult{}, parentNotFound(*parent)
		}
		if err := validateIssueParent(ctx, tx, key, callerProject, *parent); err != nil {
			return issueWriteResult{}, err
		}
	}
	closing := closes && before.ClosedAt == nil
	reopening := input.Status != nil && !closes && before.ClosedAt != nil
	// A status write that opens its issue holds the dependency locks (mayReopen). One that read its
	// issue open before the locks, and finds it closed under them, holds none, so it is refused with
	// 409 PARENT_CONTENDED and the retry plans the reopen.
	if input.Status != nil && !dependencyWrite && (before.ClosedAt != nil || before.Status == "done") {
		return issueWriteResult{}, errorf(apicode.ParentContended,
			"%s closed while this request read it, so its reopen was not locked. Read the issue and retry.", key)
	}
	var reopen patchReopenDecision
	if before.ClosedAt != nil {
		fields := fieldsOnClosedIssue(call, before, componentsProvided,
			priorityProvided || assigneeProvided || parentProvided || waitsProvided || changesBlockers || repoProvided || dueDateProvided)
		if !fields.permits(reopening) {
			return issueWriteResult{}, errorf(apicode.IssueClosed, "issue is closed")
		}
		if reopening {
			reopen, err = s.deps.ParentStatusRule.decidePatchReopen(ctx, tx, call, before, chain, fields)
			if err != nil {
				return issueWriteResult{}, err
			}
			if reopen == reopenUndoKept {
				return issueWriteResult{issue: before, previousLastSeq: before.LastSeq}, nil
			}
		}
	}
	var recheckCloseBasis bool
	if closing && call.close == nil && fold == nil {
		recheckCloseBasis, err = s.confirmCloseCheckRead(ctx, tx, key, call.closeRead)
		if err != nil {
			return issueWriteResult{}, err
		}
	}
	var needsChange *issueNeedsChange
	if changesBlockers {
		change, err := mergeNeeds(before.BlockedBy, blockerAdds, blockerRemoves)
		if err != nil {
			return issueWriteResult{}, err
		}
		needsChange = &change
	}
	var labelsMerged error
	if input.LabelsAdd != nil {
		labels, labelsMerged = mergeIssueLabels(before.Labels, labelsAdd, ownRepoLabel(before.Labels, before.ExternalLinks))
	}
	if input.Labels != nil {
		labels, err = normalizeLabels(*input.Labels, replacementLabelLimit(ownRepoLabel(before.Labels, before.ExternalLinks)))
		if err != nil {
			return issueWriteResult{}, err
		}
	}
	afterParent := before.Parent
	if parentProvided {
		afterParent = parent
	}
	statusChanged := input.Status != nil && before.Status != status
	parentChanged := parentProvided && !stringPointersEqual(before.Parent, afterParent)
	var labelsAfter *[]string
	if input.Labels != nil || (input.LabelsAdd != nil && labelsMerged == nil) {
		labelsAfter = &labels
	}
	var statusAfter *string
	if input.Status != nil {
		statusAfter = &status
	}
	plan := issueWritePlanOfPatch(before, statusAfter, parentProvided, parent)
	plan.steps[0].fold = fold != nil
	var statusAuthority statusAuthorization
	if call.close.needsManagingParent() {
		statusAuthority.marked = true
	} else {
		statusAuthority, err = s.authorizeManagementWrite(ctx, tx, call.writer, plan.steps[0], provenSessions, labelsAfter, true)
		if err != nil {
			return issueWriteResult{}, err
		}
	}
	if fold != nil {
		if err := fold.verifyTarget(ctx, tx, call.writer); err != nil {
			return issueWriteResult{}, err
		}
	}
	if reopen == reopenAsController {
		statusAuthority.controller = true
	}
	if reopening && before.Parent != nil && before.CancelledCloseSeq > 0 {
		statusAuthority.marked = true
		if call.writer.actor.Kind != "user" && call.writer.credential.IsPerson() {
			statusAuthority.parkRole = personParkRole
		}
	}
	var labelController bool
	if input.Labels != nil {
		labelController, err = checkLegionLabelRemoval(ctx, tx, call.writer, before.Key, before.Project, before.Labels, labels, statusAuthority.controller)
		if err != nil {
			return issueWriteResult{}, err
		}
	}
	if s.deps.ParentStatusRule.On() {
		judged := plan
		if joined != nil {
			judged = joined.plan
		}
		conflict, err := parentStatusConflictOf(ctx, tx, judged, s.deps.ParentStatusRule.holds, callerProject)
		if err != nil {
			return issueWriteResult{}, err
		}
		if conflict != nil {
			return issueWriteResult{}, conflict
		}
	}
	if input.RefuseOpenForeignChildren {
		if err := refuseOpenForeignChildren(ctx, tx, key, before.Project, callerProject, status); err != nil {
			return issueWriteResult{}, err
		}
	}
	var heldAdvances []string
	if input.Advances != nil {
		heldAdvances = ownAdvances(before.Advances)
		if err := refuseAdvancesRevision(heldAdvances, before.AdvancesRevision, input.AdvancesRevision, advances); err != nil {
			return issueWriteResult{}, err
		}
	}
	var projectDefault string
	if assigneeProvided && (before.Assignee == nil) != (assignee == nil) {
		if err := tx.QueryRow(ctx, `select default_assignee from projects where key = $1`, before.Project).Scan(&projectDefault); err != nil {
			return issueWriteResult{}, err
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
	writeStatus := input.Status != nil && (!statusAuthority.repeatParkNoop || call.writeID != "")
	if (checkStatusRights || provenSessions) && status == "todo" && !statusChanged && before.Parent != nil && call.writeID == "" {
		managed, err := legionManagedStatus(ctx, tx, key)
		if err != nil {
			return issueWriteResult{}, err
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
		set("rank", *mutation.rank)
	} else if input.Rank != nil {
		if rankPlaced, err = boardrank.Allocate(ctx, tx, call.rankVisibility, rankPlan); err != nil {
			return issueWriteResult{}, err
		}
		set("rank", rankPlaced.Rank)
	}
	if priorityProvided {
		set("priority", priority)
	}
	if assigneeProvided {
		set("assignee", assignee)
	}
	if parentProvided {
		var parentValue any
		if parent != nil {
			parentValue = *parent
		}
		set("parent_key", parentValue)
	}
	if input.LabelsAdd != nil {
		if labelsMerged != nil {
			return issueWriteResult{}, labelsMerged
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
	var closingAsks withdrawal
	var restore restoration
	var restoredEvents []*model.Event
	switch {
	case closing:
		if joined == nil {
			closingAsks, err = s.prepareWithdrawal(documentCtx, tx, key, actor)
		} else {
			closingAsks, err = s.prepareProjectedWithdrawal(documentCtx, tx, key, actor, joined.projected[key])
		}
	case reopening:
		if restore, err = s.prepareRestoration(documentCtx, tx, key, actor); err == nil {
			restoredEvents, err = s.recordRestoredAsksTx(documentCtx, tx, ledger, key, restore, actor)
		}
	}
	if err != nil {
		return issueWriteResult{}, err
	}
	var above reopenAbove
	if reopening && s.deps.ParentStatusRule.On() {
		if above, err = s.planReopenAbove(documentCtx, tx, ledger, s.deps.ParentStatusRule, key, chain); err != nil {
			return issueWriteResult{}, err
		}
		if joined != nil {
			if err := s.prepareReopenAboveComments(documentCtx, tx, &above); err != nil {
				return issueWriteResult{}, err
			}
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
	advice := s.writeAdviceBefore(ctx, tx, call.adviceRoute, key, actor, afterStatus, afterRow, adviceAsks{
		excluded: scopedAskIDs(closingAsks.asks),
		opened:   scopedAskIDs(restore.restored),
	})
	if input.ExternalLinks != nil {
		if err := refuseTakenExternalLinks(ctx, tx, key, before.ExternalLinks, *input.ExternalLinks); err != nil {
			return issueWriteResult{}, err
		}
	}
	var preparedComment *preparedIssueComment
	if call.comment != nil {
		preparedComment, err = s.prepareIssueComment(documentCtx, tx, issueOwner(key), call.comment.author, commentBody)
		if err != nil {
			return issueWriteResult{}, err
		}
	}
	var rankOrdersBefore rankOrders
	if statusChanged || input.Rank != nil || restoreRank || priorityProvided || parentChanged || waitsProvided || linksMoved || len(above.moves) > 0 {
		seeds := slices.Concat([]string{key}, before.BlockedBy, targets.targets, above.keys())
		for _, position := range rankPlaced.Rewritten {
			seeds = append(seeds, position.Key)
		}
		for _, descendant := range inheriting {
			seeds = append(seeds, descendant.Key)
		}
		if joined != nil {
			joined.rankSeeds = append(joined.rankSeeds, seeds...)
		} else if rankOrdersBefore, err = s.lockRankOrders(ctx, tx, seeds, actor); err != nil {
			return issueWriteResult{}, err
		}
	}
	return prepared(func() (issueWriteResult, error) {
		p0Role, err := recheckPatchP0(ctx, tx, p0Decision, before.Project, key, actor.ID, p0, move)
		if err != nil {
			return issueWriteResult{}, err
		}
		if err := reopen.recheck(ctx, tx, call.writer, before.Project); err != nil {
			return issueWriteResult{}, err
		}
		if reopen != reopenAsController && (statusAuthority.controller || labelController) {
			matched, err := lockProjectStatusControllerMatch(ctx, tx, call.writer, before.Project)
			if err != nil {
				return issueWriteResult{}, err
			}
			switch {
			case matched:
			case labelController:
				return issueWriteResult{}, legionLabelRefusal(key)
			case statusAuthority.controllerGranted:
				return issueWriteResult{}, statusWriteRefusal(fmt.Sprintf("%s stays %s: the writer no longer holds the project's controller role.", key, before.Status))
			default:
				statusAuthority.controller = false
			}
		}
		if err := boardrank.WriteRun(ctx, tx, rankPlaced.Rewritten); err != nil {
			return issueWriteResult{}, err
		}
		if changed {
			sets = append(sets, "updated_at = "+issueUpdatedNow)
			if _, err := tx.Exec(ctx, `update issues set `+strings.Join(sets, ", ")+` where key = $1`, args...); err != nil {
				return issueWriteResult{}, err
			}
		}
		if err := writeReopenedAbove(ctx, tx, above); err != nil {
			return issueWriteResult{}, err
		}
		if previousClaim != nil {
			if err := writeIssueClaim(ctx, tx, key, nil); err != nil {
				return issueWriteResult{}, err
			}
		}
		if componentsProvided {
			if err := writeIssueComponents(ctx, tx, key, before.Project, *components); err != nil {
				return issueWriteResult{}, err
			}
		}
		if waitsProvided {
			if err := writeBlockedBy(ctx, tx, key, before.Project, callerProject, waits); err != nil {
				return issueWriteResult{}, err
			}
		}
		if needsChange != nil {
			if err := writeNeedsChange(ctx, tx, key, before.Project, callerProject, blockerAdds, *needsChange); err != nil {
				return issueWriteResult{}, err
			}
		}
		if statusAuthority.managingResume {
			if err := requireRunnableChild(ctx, tx, key); err != nil {
				return issueWriteResult{}, err
			}
		}
		if input.Advances != nil {
			if err := writeIssueAdvances(ctx, tx, key, heldAdvances, advances, actor, s.clock().Now().UTC()); err != nil {
				return issueWriteResult{}, err
			}
		}
		if parentProvided && parent != nil {
			if err := assertParentLeavesNoDependencyCycle(ctx, tx, key, *parent); err != nil {
				return issueWriteResult{}, err
			}
		}

		if input.ExternalLinks != nil {
			if err := writeExternalLinks(ctx, tx, key, *input.ExternalLinks); err != nil {
				return issueWriteResult{}, err
			}
			changed = true
		}
		if recheckCloseBasis {
			after, err := s.readCloseCheckInputs(ctx, tx, key)
			if err != nil {
				return issueWriteResult{}, err
			}
			if after.artifact != "" && !call.closeRead.inputs.basis.equal(after.basis) {
				return issueWriteResult{}, closeBasisChanged(key)
			}
			if after.artifact != "" && !call.closeRead.inputs.equal(after) {
				return issueWriteResult{}, errStaleCloseChecks
			}
		}
		if call.gates != nil {
			if _, _, err := writeDesignGates(ctx, tx, key, call.gates, designGatePublication{by: actor}); err != nil {
				return issueWriteResult{}, err
			}
		}
		if !changed {
			if call.outageEnd != nil {
				if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
					return call.outageEnd.queue(ctx, b)
				}); err != nil {
					return issueWriteResult{}, err
				}
			}
			if joined == nil {
				if err := ledger.CommitReading(ctx, s.goingIssueCommit(ctx, "field", before, key, http.StatusOK)); err != nil {
					return issueWriteResult{}, err
				}
			}
			return issueWriteResult{issue: before, advice: advice, previousLastSeq: before.LastSeq, needsChange: needsChange}, nil
		}
		owners := []model.Event{issueOwner(key).event("", actor, nil)}
		ownerKeys := map[string]bool{key: true}
		addOwner := func(parentKey *string) {
			if parentKey == nil || ownerKeys[*parentKey] {
				return
			}
			ownerKeys[*parentKey] = true
			owners = append(owners, issueOwner(*parentKey).event("", actor, nil))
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
		var eligibility []model.Event
		if joined != nil {
			joined.unblocked = append(joined.unblocked, blockers...)
		} else if eligibility, err = events.IssueEligibilityNotices(ctx, tx, blockers, issueEligibilityActor); err != nil {
			return issueWriteResult{}, err
		}
		for _, notice := range eligibility {
			if !slices.Contains(named, *notice.IssueKey) {
				return issueWriteResult{}, errorf(apicode.ParentContended,
					"the issues that wait for %s changed while this request took its locks. Read the issue and retry.", key)
			}
			addOwner(notice.IssueKey)
		}
		if len(owners) > 1 && joined == nil {
			if err := s.deps.Events.LockOwners(ctx, tx, owners...); err != nil {
				return issueWriteResult{}, err
			}
		}
		var withdrawn []model.Ask
		appended := append([]*model.Event{}, restoredEvents...)
		if closing {
			if withdrawn, appended, err = s.recordWithdrawnAsksTx(ledger, key, closingAsks, actor); err != nil {
				return issueWriteResult{}, err
			}
		}
		after, err := s.loadIssue(ctx, tx, key)
		if err != nil {
			return issueWriteResult{}, err
		}
		eventType := "issue.updated"
		if statusChanged && after.Status == "done" {
			eventType = "issue.closed"
		}
		changedFields := issueChangedFields(before, after)
		payload, err := buildIssueWriteEventPayload(ctx, tx, before, after, changedFields)
		if err != nil {
			return issueWriteResult{}, err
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
		payload.WriteID = call.writeID
		payload.AcceptancePreviousStatus = call.acceptancePreviousStatus(before, after, closing)
		payload.ClosedByPerson = closing && call.writer.credential.IsPerson()
		if eventType == "issue.closed" {
			if fold != nil {
				if err := workflowstore.RevokeFoldedTaskAttempts(ctx, tx, key); err != nil {
					return issueWriteResult{}, err
				}
				payload.Close = fold.mark(actor)
			} else {
				payload.Close = call.close.mark(actor)
			}
		}
		if statusChanged {
			joined.explain(&payload)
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
				logins = events.IssueLoginsOf(key, movedLogins(nil, movedAssignees...)...)
			} else {
				payload.ThreadLogins = movedLogins(nil, movedAssignees...)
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
				return issueWriteResult{}, err
			}
			if err := ledger.Queue(func(b *store.WriteBatch) error {
				graphstore.QueueNodes(b, issueNode)
				return nil
			}); err != nil {
				return issueWriteResult{}, err
			}
		}
		if parentChanged {
			if err := s.deps.SpecForm.lockSpecTermsOfMove(ctx, tx, before.Parent, after.Parent); err != nil {
				return issueWriteResult{}, err
			}
		}
		if closing {
			if err := ledger.Queue(func(b *store.WriteBatch) error {
				b.Queue("", `
				update issues set closed_at = clock_timestamp() where key = $1 and closed_at is not null returning closed_at
			`, key).QueryRow(func(row pgx.Row) error { return row.Scan(&after.ClosedAt) })
				return nil
			}); err != nil {
				return issueWriteResult{}, err
			}
		}
		event, err := s.queueIssueChangeEvent(ledger, eventType, actor, payload, logins)
		if err != nil {
			return issueWriteResult{}, err
		}
		if call.writeID != "" {
			if err := queueWriteID(ledger, call.writeID, key); err != nil {
				return issueWriteResult{}, err
			}
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueCaused(b, issueNode, graphstore.LatestEvent)
			return nil
		}); err != nil {
			return issueWriteResult{}, err
		}
		appended = append(appended, event)
		if joined != nil && eventType == "issue.closed" && joined.reason != nil {
			supplement := payload
			supplement.Changed = []string{}
			supplement.WriteID = ""
			supplement.Close = nil
			supplement.FinalClosedAt = true
			updated, err := s.queueIssueChangeEvent(ledger, "issue.updated", actor, supplement, nil)
			if err != nil {
				return issueWriteResult{}, err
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
		// A stop runs only as planned before the locks (mayStop): with the dependency locks held and its
		// recipients locked in the one sorted set of owners, with the stopped issue. A stop the plan
		// missed, a label removal from an issue that gained legion after the plan read it, holds neither,
		// so it is refused with 409 PARENT_CONTENDED and the retry plans it. The recipients are read
		// again under the locks. Every Dispatch writer that moves an issue into or out of the set, or
		// opens or closes one, takes the dependency locks this stop holds, so the two reads agree; a
		// writer that skipped them would change the set here, and the stop is then refused the same way
		// rather than lock the new recipient late, out of the owner order a concurrent writer takes.
		cancelled := payload.Close != nil && payload.Close.Disposition == model.IssueCloseCancelled
		if cause, stops := stopCauseOf(before, after, cancelled); stops {
			if !mayStop {
				return issueWriteResult{}, errorf(apicode.ParentContended,
					"%s changed while this request read it, so its stop was not locked. Read the issue and retry.", key)
			}
			recipients, err := stopFanoutRecipients(ctx, tx, key)
			if err != nil {
				return issueWriteResult{}, err
			}
			if joined != nil {
				if slices.ContainsFunc(recipients, func(recipient string) bool { return !joined.holdsOwner(recipient) }) {
					return issueWriteResult{}, errIssueStatePlanMoved
				}
			} else if !slices.Equal(stopOwners, recipients) {
				return issueWriteResult{}, errorf(apicode.ParentContended,
					"%s's open descendants changed while this request waited to lock them. Read the issue and retry.", key)
			}
			stopEvents, err := s.queueDescendantStops(ledger, actor, key, cause, recipients)
			if err != nil {
				return issueWriteResult{}, err
			}
			appended = append(appended, stopEvents...)
		}
		if previousClaim != nil {
			released, err := s.queueEvent(ledger, claimEvent("issue.released", key, actor, after, previousClaim, "closed", payload.Ancestors))
			if err != nil {
				return issueWriteResult{}, err
			}
			appended = append(appended, released)
		}
		if statusChanged && after.Parent != nil {
			childEvent, err := s.queueChildStatusEvent(ledger, actor, before.Status, after)
			if err != nil {
				return issueWriteResult{}, err
			}
			appended = append(appended, childEvent)
		}
		movedAbove, aboveEvents, aboveComments, err := s.queueReopenAboveEvents(ctx, tx, ledger, above, joined)
		if err != nil {
			return issueWriteResult{}, err
		}
		appended = append(appended, aboveEvents...)
		for _, notice := range eligibility {
			event, err := s.queueEvent(ledger, notice)
			if err != nil {
				return issueWriteResult{}, err
			}
			appended = append(appended, event)
		}
		if err := s.queueRankOrderChanges(ctx, tx, ledger, actor, rankOrdersBefore, &appended); err != nil {
			return issueWriteResult{}, err
		}
		if parentChanged {
			if before.Parent != nil {
				removedEvent, err := s.queueEvent(ledger, issueOwner(*before.Parent).event(
					contracts.DispatchChildRemoved, actor, map[string]any{contracts.DispatchChildKeyField: after.Key},
				))
				if err != nil {
					return issueWriteResult{}, err
				}
				appended = append(appended, removedEvent)
			}
			if after.Parent != nil {
				addedEvent, err := s.queueEvent(ledger, issueOwner(*after.Parent).event(
					contracts.DispatchChildAdded, actor, map[string]any{contracts.DispatchChildKeyField: after.Key},
				))
				if err != nil {
					return issueWriteResult{}, err
				}
				appended = append(appended, addedEvent)
			}
		}
		if len(inheriting) > 0 {
			inherited, err := s.queueInheritedPriorityEvents(ctx, tx, ledger, actor, key, payload.Ancestors, inheriting, move.changed)
			if err != nil {
				return issueWriteResult{}, err
			}
			appended = append(appended, inherited...)
		}
		if appended, err = s.appendRankRunEvents(ctx, tx, ledger, actor, key, rankPlaced.Rewritten, appended); err != nil {
			return issueWriteResult{}, err
		}
		if preparedComment != nil {
			commented, stored, err := s.queuePreparedIssueComment(ctx, tx, ledger, preparedComment)
			if err != nil {
				return issueWriteResult{}, err
			}
			appended = append(appended, commented)
			commentBody = stored
		}
		var namedEvents []int64
		if step != nil {
			switch {
			case step.claim != nil:
				var closedAsks []string
				if closing && key == step.named {
					closedAsks = askIDs(withdrawn)
				}
				if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
					answered := after
					answered.LastSeq = appendedIssueLastSeq(key, appended)
					entries := []statusChangeEntry{answeredStatusChangeEntry(answered, before.LastSeq)}
					entries = movedAbove.appendEntries(ctx, entries, call.writer.callerProject, func(key string) int {
						return appendedIssueLastSeq(key, appended)
					})
					return queueStatusChangeStep(b, step, entries, moved, namedLastSeq, holdsNamed, closedAsks, &namedEvents)
				}); err != nil {
					return issueWriteResult{}, err
				}
			case holdsNamed:
				if err := ledger.Queue(func(b *store.WriteBatch) error {
					b.Queue("read back the events of the named issue", `
					select coalesce(array_agg(id order by id), '{}') from events where issue_key = $1 and seq > $2
				`, step.named, namedLastSeq).QueryRow(func(row pgx.Row) error { return row.Scan(&namedEvents) })
					return nil
				}); err != nil {
					return issueWriteResult{}, err
				}
			}
		}
		var changedLinks []string
		if input.ExternalLinks != nil {
			changedLinks = changedLinkURLs(before.ExternalLinks, after.ExternalLinks)
			if len(changedLinks) > 0 {
				if err := ledger.Queue(func(b *store.WriteBatch) error {
					s.deps.Attributor.QueueLinkedReads(b, changedLinks)
					return nil
				}); err != nil {
					return issueWriteResult{}, err
				}
			}
		}
		if call.outageEnd != nil {
			if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
				return call.outageEnd.queue(ctx, b)
			}); err != nil {
				return issueWriteResult{}, err
			}
		}
		if joined != nil {
			displays := aboveComments
			if call.comment != nil {
				displays[key] = commentBody
			}
			return issueWriteResult{
				issue: after, advice: advice, previousLastSeq: before.LastSeq, wrote: true, appended: appended,
				namedEvents: namedEvents, closed: closing, withdrawn: withdrawn, moved: moved, needsChange: needsChange,
				reopenedAbove: movedAbove, displays: displays,
			}, nil
		}
		if call.close != nil {
			if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
				call.close.queueClosed(b, key)
				return nil
			}); err != nil {
				return issueWriteResult{}, err
			}
		}
		goingCommit := s.goingIssueCommit(ctx, "field", before, key, http.StatusOK)
		var admissionReply json.RawMessage
		if _, keyed := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim); keyed && input.CheckAdmission && statusChanged {
			priorCommit := goingCommit
			goingCommit = func(ctx context.Context, tx pgx.Tx) error {
				if priorCommit != nil {
					if err := priorCommit(ctx, tx); err != nil {
						return err
					}
				}
				issue := after
				issue.LastSeq = appendedIssueLastSeq(key, appended)
				projectWrittenIssue(ctx, tx, &issue)
				reply, err := json.Marshal(withAdvice(issuePatchAnswer{Issue: issue, NeedsChange: needsChange, AdmissionChecked: true}, advice))
				if err != nil {
					return fmt.Errorf("encode the checked admission reply: %w", err)
				}
				reply, err = projectAdmissionLinks(ctx, tx, reply)
				if err != nil {
					return err
				}
				admissionReply = reply
				point := issueAdmissionRecovery{Reply: string(reply), Issue: issue.Key, Project: issue.Project, Revision: issue.LastSeq}
				for _, event := range appended {
					if event.ID != 0 && !slices.Contains(point.EventIDs, event.ID) {
						point.EventIDs = append(point.EventIDs, event.ID)
					}
				}
				return bindRequestKeyRecovery(ctx, tx, point)
			}
		}
		if err := ledger.CommitReading(ctx, goingCommit); err != nil {
			return issueWriteResult{}, writeIDTaken(err, call.writeID)
		}
		after.LastSeq = appendedIssueLastSeq(key, appended)
		for index, moved := range movedAbove {
			movedAbove[index].issue.LastSeq = appendedIssueLastSeq(moved.issue.Key, appended)
		}
		s.publish(ctx, appendedEvents(appended...)...)
		if input.ExternalLinks != nil {
			s.leaveRelinkedHeadsUnread(call.outliving, changedLinks)
		}
		if call.comment != nil {
			s.storeBodyDisplayTrees(ctx, key, commentBody)
		}
		for _, moved := range above.keys() {
			s.storeBodyDisplayTrees(ctx, moved, aboveComments[moved])
		}
		if closing && (step == nil || !step.sweepsLater) {
			s.sweepClosedIssueAsks(call.outliving, key, withdrawn, actor)
		}
		return issueWriteResult{
			issue: after, advice: advice, previousLastSeq: before.LastSeq, wrote: true, appended: appended,
			namedEvents: namedEvents, closed: closing, withdrawn: withdrawn, moved: moved, needsChange: needsChange,
			reopenedAbove: movedAbove, admissionReply: admissionReply,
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

func heldOwnRepoLabel(ctx context.Context, q queryer, key string) (string, error) {
	var labels []string
	if err := q.QueryRow(ctx, `select labels from issues where key = $1`, key).Scan(&labels); errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	rows, err := q.Query(ctx, issueExternalLinksStatement, key)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	links, err := scanExternalLinks(rows)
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

func mergeIssueLabels(existing, added []string, own string) ([]string, error) {
	counted := len(existing) + len(added)
	if own != "" {
		counted--
	}
	if counted > contracts.MaxIssueLabels {
		return nil, countExceededError(apicode.LabelsInput, "labels", counted, contracts.MaxIssueLabels)
	}
	labels := append(make([]string, 0, len(existing)+len(added)), existing...)
	seen := make(map[string]struct{}, len(existing)+len(added))
	for _, label := range existing {
		seen[labelKey(label)] = struct{}{}
	}
	for _, label := range added {
		key := labelKey(label)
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

func (s *server) queueInheritedPriorityEvents(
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
		event, err := s.queueEvent(ledger, issueOwner(key).event("issue.updated", actor, payload))
		if err != nil {
			return nil, err
		}
		queued = append(queued, event)
	}
	return queued, nil
}

func askIDs(asks []model.Ask) []string {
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
// Sorting gives patches that write several links the same lock order.
func lockGitHubIssueLinks(ctx context.Context, tx pgx.Tx, keys []string) error {
	slices.Sort(keys)
	for _, key := range slices.Compact(keys) {
		if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended('external-link:' || $1, 0))`, key); err != nil {
			return err
		}
	}
	return nil
}

// refuseTakenExternalLinks checks committed owners in request order. The caller holds the GitHub
// link reservations, and an issue may retain any exact spelling it already holds.
func refuseTakenExternalLinks(ctx context.Context, tx pgx.Tx, key string, existing, links []model.ExternalLink) error {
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
	rows, err := tx.Query(ctx, `select l.url, l.issue_key, i.project_key from issue_external_links l join issues i on i.key = l.issue_key
		where (l.url = any($1) or lower(l.url) = any(array(select lower(url) from unnest($2::text[]) as input(url))))
			and l.issue_key <> $3
		order by l.issue_key`, exactURLs, foldedURLs, key)
	if err != nil {
		return err
	}
	viewer, held := viewerFrom(ctx)
	hides := held && !access.SeesEveryRow(viewer)
	const hiddenOwner = "an issue of another project"
	exactOwners := make(map[string]string, len(links))
	foldedOwners := make(map[string]string, len(foldedURLs))
	var url, owner, project string
	if _, err := pgx.ForEachRow(rows, []any{&url, &owner, &project}, func() error {
		if hides && !slices.Contains(viewer.Sees, project) {
			owner = hiddenOwner
		}
		exactOwners[url] = owner
		if github, ok := githubLinkForms(url); ok {
			if prior := foldedOwners[github.comparison]; prior == "" || prior == hiddenOwner {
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
		if (owner == "" || owner == hiddenOwner) && !retained[link.URL] {
			if github, ok := githubLinkForms(link.URL); ok {
				owner = cmp.Or(foldedOwners[github.comparison], owner)
			}
		}
		if owner != "" {
			return errorf(apicode.ExternalLinkTaken, "%s is already linked from %s", link.URL, owner)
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
	err := store.RunWrite(ctx, tx, func(write *store.WriteBatch) error {
		write.Queue("", `delete from issue_external_links where issue_key = $1`, key)
		if len(links) > 0 {
			write.Queue("", `
				insert into issue_external_links (issue_key, url, kind)
				select $1, link.url, link.kind from unnest($2::text[], $3::text[]) as link(url, kind)
				order by link.url
			`, key, urls, kinds)
		}
		return nil
	})
	if isUniqueViolation(err) {
		return errorf(apicode.ExternalLinkTaken, "%s is already linked from another issue", takenExternalLink(err, urls))
	}
	return err
}

func (s *server) leaveRelinkedHeadsUnread(ctx context.Context, changed []string) {
	if len(changed) == 0 {
		return
	}
	if err := s.deps.Attributor.LeaveLinkedHeadsUnread(ctx, s.deps.Store.Pool, changed); err != nil {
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

func takenExternalLink(err error, urls []string) string {
	var pgError *pgconn.PgError
	if errors.As(err, &pgError) {
		if url, found := strings.CutPrefix(pgError.Detail, "Key (url)=("); found {
			if url, found = strings.CutSuffix(url, ") already exists."); found {
				return url
			}
		}
	}
	return strings.Join(urls, ", ")
}
