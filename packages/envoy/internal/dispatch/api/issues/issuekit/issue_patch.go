package issuekit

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
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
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

func IssueSequenceRefusal(expected *int64, before model.Issue, step bool) error {
	if expected == nil || *expected == int64(before.LastSeq) {
		return nil
	}
	if !step {
		return core.Errorf(apicode.IssueChanged, "the issue changed since the sequence you read")
	}
	return core.ErrIssueChanged()
}

func ClosedIssueWriteRefusal(call core.IssueWriteCall, read core.IssueWriteRead, before model.Issue) (core.ClosedIssueFields, error) {
	if before.ClosedAt == nil {
		return 0, nil
	}
	fields := fieldsOnClosedIssue(call, before, read)
	if !fields.Permits(call.Fields.Status != nil && !read.Closes) {
		return fields, core.Errorf(apicode.IssueClosed, "issue is closed")
	}
	return fields, nil
}

func (s *Server) PatchStatusRights(
	ctx context.Context, q core.Queryer, call core.IssueWriteCall, before model.Issue, plan IssueWritePlan, provenSessions bool,
	labels []string, labelsAfter *[]string, reopen core.PatchReopenDecision, read core.IssueWriteRead,
) (statusAuthorization, bool, error) {
	var authority statusAuthorization
	if call.Close.NeedsManagingParent() {
		authority.marked = true
	} else {
		var err error
		if authority, err = s.AuthorizeManagementWrite(ctx, q, call.Writer, plan.Steps[0], provenSessions, labelsAfter, true); err != nil {
			return statusAuthorization{}, false, err
		}
	}
	if read.Fold != nil {
		if err := read.Fold.VerifyTarget(ctx, q, call.Writer); err != nil {
			return statusAuthorization{}, false, err
		}
	}
	if reopen == core.ReopenAsController {
		authority.controller = true
	}
	if call.Fields.Status != nil && !read.Closes && before.ClosedAt != nil && before.Parent != nil && before.CancelledCloseSeq > 0 {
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
	Moved           *core.StatusChangeMove    `json:"-" dispatch:"private"`
	NeedsChange     *core.IssueNeedsChange    `json:"-" dispatch:"private"`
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
func IssuesWaitingOn(ctx context.Context, q store.Queryer, blockers []string) ([]string, error) {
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

// ReadIssueWrite reads and checks the fields of one issue write before the write takes a lock.
func ReadIssueWrite(ctx context.Context, q core.Queryer, call core.IssueWriteCall) (core.IssueWriteRead, error) {
	input := call.Fields
	var read core.IssueWriteRead
	read.ChangesBlockers = input.NeedsAdd != nil || input.NeedsRemove != nil
	if input.Waits.Provided && read.ChangesBlockers {
		return core.IssueWriteRead{}, core.Errorf(apicode.BlockedByInput, "%s cannot be set beside needs_add or needs_remove", input.Waits.Field)
	}
	var err error
	if read.Waits, err = resolveIssueWaits(input.Waits); err != nil {
		return core.IssueWriteRead{}, err
	}
	if read.BlockerAdds, read.BlockerRemoves, err = normalizeNeedsChange(input.NeedsAdd, input.NeedsRemove); err != nil {
		return core.IssueWriteRead{}, err
	}
	_, limited := core.RestrictedPersonViewer(ctx)
	read.AdvancesRevisionProvided = input.AdvancesRevision != nil && !limited
	if input.Advances != nil {
		if read.Advances, err = normalizeIssueAdvances(*input.Advances); err != nil {
			return core.IssueWriteRead{}, err
		}
		read.AdvancesProvided = !limited
	}
	if input.Title != nil {
		*input.Title = strings.TrimSpace(lineending.ToLF(*input.Title))
		if *input.Title == "" {
			return core.IssueWriteRead{}, core.Errorf(apicode.InvalidIssue, "title must not be blank")
		}
		if length := text.Units16(*input.Title); length > contracts.IssueTitleMax {
			return core.IssueWriteRead{}, apiform.CapExceeded("title", length, contracts.IssueTitleMax)
		}
	}
	if input.Status != nil {
		read.Status = strings.TrimSpace(*input.Status)
		if read.Status == "" {
			return core.IssueWriteRead{}, core.Errorf(apicode.InvalidIssue, "status must not be blank")
		}
		if !model.IsIssueStatus(read.Status) {
			return core.IssueWriteRead{}, core.Errorf(apicode.InvalidStatus, "status is not in the Legion lifecycle")
		}
	}
	if input.RefuseOpenForeignChildren && read.Status != "retro" && read.Status != "done" {
		return core.IssueWriteRead{}, core.Errorf(apicode.InvalidIssue, "refuse_open_foreign_children goes only with status retro or done")
	}
	if input.Route != nil && *input.Route != "" {
		if _, err := model.ParseRoute(*input.Route); err != nil {
			return core.IssueWriteRead{}, core.Errorf(apicode.RouteInvalid, "invalid route")
		}
	}
	if input.Labels != nil && input.LabelsAdd != nil {
		return core.IssueWriteRead{}, core.Errorf(apicode.LabelsInput, "labels and labels_add cannot both be set")
	}
	if input.Labels != nil {
		own := ""
		if slices.ContainsFunc(*input.Labels, func(value string) bool {
			return strings.HasPrefix(strings.ToLower(strings.TrimSpace(value)), RepoLabelPrefix)
		}) {
			if own, err = heldOwnRepoLabel(ctx, q, call.Key); err != nil {
				return core.IssueWriteRead{}, err
			}
		}
		if read.Labels, err = NormalizeLabels(*input.Labels, replacementLabelLimit(own)); err != nil {
			return core.IssueWriteRead{}, err
		}
	}
	if input.LabelsAdd != nil {
		if read.LabelsAdd, err = normalizeIssueLabels(*input.LabelsAdd); err != nil {
			return core.IssueWriteRead{}, err
		}
	}
	if read.Priority, read.PriorityProvided, err = parseIssuePriority(input.Priority); err != nil {
		return core.IssueWriteRead{}, err
	}
	if read.Assignee, read.AssigneeProvided, err = parseIssueAssignee(ctx, q, input.Assignee, call.Key); err != nil {
		return core.IssueWriteRead{}, err
	}
	if read.Parent, read.ParentNamed, err = parseIssueParent(input.Parent); err != nil {
		return core.IssueWriteRead{}, err
	}
	if read.Components, read.ComponentsProvided, err = parseIssueComponents(input.Components); err != nil {
		return core.IssueWriteRead{}, err
	}
	if read.Repo, read.RepoProvided, err = core.ParseIssueRepo(input.Repo, "repo", apicode.InvalidIssue); err != nil {
		return core.IssueWriteRead{}, err
	}
	if read.DueDate, read.DueDateProvided, err = ParseIssueDueDate(input.DueDate); err != nil {
		return core.IssueWriteRead{}, err
	}
	if input.ExternalLinks != nil {
		for i := range *input.ExternalLinks {
			link := &(*input.ExternalLinks)[i]
			link.Kind = lineending.ToLF(link.Kind)
		}
	}
	if read.Parent != nil {
		read.ParentKey = *read.Parent
	}
	if read.ParentProvided, err = MovesSeenParent(ctx, q, call.Key, read.Parent, read.ParentNamed); err != nil {
		return core.IssueWriteRead{}, err
	}
	read.Targets = read.Waits
	if input.NeedsAdd != nil {
		read.Targets = NeedsAddWaits(read.BlockerAdds)
	}
	callerProject := call.Writer.CallerProject
	if (callerProject.Tied() || core.ViewerHidesRows(ctx)) && (read.ParentKey != "" || len(read.Targets.Targets) > 0) {
		if err := RefuseUnseenDependencies(ctx, q, callerProject, read.Targets, read.ParentKey); err != nil {
			return core.IssueWriteRead{}, err
		}
	}
	read.Closes = input.Status != nil && read.Status == "done"
	if read.Fold, err = parseIssueFold(input, call.Key, read.Status); err != nil {
		return core.IssueWriteRead{}, err
	}
	return read, nil
}

func (s *Server) writeIssueAttempt(ctx context.Context, call core.IssueWriteCall) (IssueWriteResult, error) {
	read, err := ReadIssueWrite(ctx, s.Database(), call)
	if err != nil {
		return IssueWriteResult{}, err
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return IssueWriteResult{}, err
	}
	if err := call.FirstRead.Once(ctx, pool, call.Writer, &read); err != nil {
		return IssueWriteResult{}, err
	}
	key, p0 := call.Key, read.P0()
	readsChecks := read.OrdinaryClose()
	if readsChecks {
		if err := ProbeEqualMove(ctx, pool, call); err != nil {
			return IssueWriteResult{}, err
		}
		if err := RefuseP0BeforeSettlement(ctx, pool, call.Writer, key, p0); err != nil {
			return IssueWriteResult{}, err
		}
		if !call.Close.NeedsManagingParent() {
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
	facts := checkkit.NewGitHubFacts()
	if call.CloseRead != nil {
		facts = call.CloseRead.Facts
	}
	var branchesConfirmed time.Time
	return docs.UnderTransactionSchema(ctx, func(schemaCtx context.Context) (IssueWriteResult, error) {
		var verifiedRead *verifiedCloseCheckRead
		if readsChecks {
			var err error
			if verifiedRead, err = s.readChecksOfClose(checkkit.WithGitHubFacts(ctx, facts), &call, read); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if branchesConfirmed.IsZero() {
			branchesConfirmed = s.Clock().Now()
		}
		return s.writeIssueTransaction(schemaCtx, call, read, verifiedRead, branchesConfirmed)
	})
}

func (s *Server) readChecksOfClose(ctx context.Context, call *core.IssueWriteCall, write core.IssueWriteRead) (*verifiedCloseCheckRead, error) {
	if call.Close != nil {
		read, err := s.readChecksOfVerifiedClose(ctx, call)
		if refused := core.FenceRefusal(ctx); refused != nil {
			return nil, refused
		}
		return read, err
	}
	if call.CloseRead != nil && call.CloseRead.Schema == pmdoc.ServedSchema() {
		return nil, nil
	}
	edit, err := NewCloseBasisEdit(call.Fields.ExternalLinks, write.Repo, write.RepoProvided, write.Parent, write.ParentProvided)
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
		s.Hooks.AfterCloseSettlementForAPI(ctx, call.Key)
	}
	return nil, nil
}

func (s *Server) readChecksOfVerifiedClose(ctx context.Context, call *core.IssueWriteCall) (*verifiedCloseCheckRead, error) {
	call.Close.Cancelled, call.Close.Record = false, nil
	read, err := s.ReadVerifiedCloseChecks(ctx, call.Key)
	if err == nil && read != nil {
		checkkit.Of(s.Server).SettleCheckDefectsOfForAPI(ctx, call.Key, read.checks)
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
	ctx context.Context, call core.IssueWriteCall, read core.IssueWriteRead, verifiedRead *verifiedCloseCheckRead, branchesConfirmed time.Time,
) (IssueWriteResult, error) {
	var w *issueWrite
	open := func(_ context.Context, tx pgx.Tx) (err error) {
		w = &issueWrite{
			server: s, call: call, read: read, scope: &loneIssueWrite{server: s.Server},
			opened: OpenedIssueWrite{Tx: tx, verified: verifiedRead},
		}
		if err := core.GoingMutation(ctx).PrepareIssueWrite(ctx, tx); err != nil {
			return err
		}
		if verifiedRead != nil {
			err = lockCloseDeploys(ctx, tx, verifiedRead.comparisons.Deploys)
		} else {
			err = LockCloseReads(ctx, tx, call.CloseRead)
		}
		if err != nil {
			return err
		}
<<<<<<< 61c6a7d51cdbfd49bcff0a13d241a4f82b327cae
		if err := w.open(ctx); err != nil {
			return err
		}
		return w.lockAlone(ctx)
=======
		return w.open(ctx)
>>>>>>> 9f814f820cc30fe27817c9fcb79bb6be42e9d7c8
	}
	var tx pgx.Tx
	var err error
	if verifiedRead.readsExactBranches() {
<<<<<<< 61c6a7d51cdbfd49bcff0a13d241a4f82b327cae
		tx, err = s.openWhileBranchesAreFresh(ctx, branchesConfirmed, open)
=======
		tx, err = s.OpenWhileBranchesAreFresh(ctx, branchesConfirmed, open)
>>>>>>> 9f814f820cc30fe27817c9fcb79bb6be42e9d7c8
	} else {
		tx, err = s.BeginInTurnAt(ctx, pgx.ReadCommitted, open)
	}
	if err != nil {
		return IssueWriteResult{}, err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	w.opened.Tx, w.opened.Ledger, w.opened.DocumentCtx = tx, ledger, documentCtx
	return w.prepare(ctx, func(apply PreparedIssueWrite) (IssueWriteResult, error) {
		return apply()
	})
}

type issueWriteStep func(context.Context) (*IssueWriteResult, error)

type issueWrite struct {
	server *Server
	call   core.IssueWriteCall
	read   core.IssueWriteRead
	opened OpenedIssueWrite
	scope  issueWriteScope

	locks       issueWriteLocks
	owners      issueWriteOwners
	found       issueWriteFound
	decided     issueWriteDecided
	columns     issueWriteColumns
	prepared    issueWritePrepared
	rows        issueWriteRows
	eligibility []model.Event
	change      issueWriteChange
	above       issueWriteAbove
	readBack    issueWriteReadBack

	changing issueWriteChanging
}

type issueWriteLocks struct {
	rankPlan          boardrank.Plan
	restoresRank      bool
	mayStop           bool
	mayReopen         bool
	changesGraph      bool
	ruleStatus        bool
	provenSessions    bool
	checkStatusRights bool
	authorityChain    bool
	project           string
	trees             *treelocks.Trees
}

type issueWriteOwners struct {
	move         PriorityMove
	inheriting   []refs.IssueDescendant
	named        []string
	chain        []string
	rankProjects []string
	feed         core.ControllerFeed
}

type issueWriteFound struct {
	before       model.Issue
	p0Decision   patchP0Decision
	namedLastSeq int
	holdsNamed   bool
	moved        *core.StatusChangeMove
}

type issueWriteDecided struct {
	closing           bool
	reopening         bool
	reopen            core.PatchReopenDecision
	recheckCloseBasis bool
	blockersMoved     core.IssueNeedsChange
	needsChange       *core.IssueNeedsChange
	labels            []string
	labelsAfter       *[]string
	labelsMerged      error
	afterParent       *string
	statusChanged     bool
	parentChanged     bool
	labelController   bool
	heldAdvances      []string
	projectDefault    string
	previousClaim     *model.IssueClaim
}

type issueWriteColumns struct {
	args       []any
	rankPlaced boardrank.Placed
	linksMoved bool
}

type issueWritePrepared struct {
	closingAsks    *asking.Withdrawal
	restoredEvents []*model.Event
	above          reopenAbove
	advice         *displaymodel.WriteAdvice
	comment        *conversationkit.PreparedIssueComment
	rankOrders     rankOrders
}

type issueWriteRows struct {
	p0Role     string
	gateEvents []*model.Event
}

type issueWriteChange struct {
	after   model.Issue
	payload model.IssueEventPayload
}

type issueWriteAbove struct {
	moved    reopenedIssues
	comments map[string]string
}

type issueWriteReadBack struct {
	namedEvents  []int64
	changedLinks []string
}

type issueWriteChanging struct {
	statusAuthority statusAuthorization
	sets            []string
	changed         bool
	commentBody     string
	appended        []*model.Event
}

// PrepareIssueWrite prepares one write of a state write that holds the locks of them all, which
// scope names. It takes no lock of its own.
func (s *Server) PrepareIssueWrite(
	ctx context.Context, call core.IssueWriteCall, read core.IssueWriteRead, opened OpenedIssueWrite, scope issueWriteScope,
	prepared func(PreparedIssueWrite) (IssueWriteResult, error),
) (IssueWriteResult, error) {
	w := &issueWrite{server: s, call: call, read: read, opened: opened, scope: scope}
	if err := w.open(ctx); err != nil {
		return IssueWriteResult{}, err
	}
	return w.prepare(ctx, prepared)
}

<<<<<<< 61c6a7d51cdbfd49bcff0a13d241a4f82b327cae
func (w *issueWrite) open(ctx context.Context) (err error) {
	if err := w.planLocks(ctx); err != nil {
		return err
	}
	if err := w.lockOwners(ctx); err != nil {
		return err
	}
	w.found.before, err = w.server.LoadIssue(ctx, w.opened.Tx, w.call.Key)
	return err
=======
func (w *issueWrite) open(ctx context.Context) error {
	for _, step := range []func(context.Context) error{w.planLocks, w.lockOwners, w.lockRest} {
		if err := step(ctx); err != nil {
			return err
		}
	}
	return nil
>>>>>>> 9f814f820cc30fe27817c9fcb79bb6be42e9d7c8
}

func (w *issueWrite) prepare(ctx context.Context, prepared func(PreparedIssueWrite) (IssueWriteResult, error)) (IssueWriteResult, error) {
	answer, err := firstIssueWriteAnswer(ctx, w.endOutage, w.readLocked, w.decide, w.prepareColumns, w.prepareRest)
	if err != nil {
		return IssueWriteResult{}, err
	}
	if answer != nil {
		return *answer, nil
	}
	return prepared(func() (IssueWriteResult, error) {
		applied, err := firstIssueWriteAnswer(ctx, w.writeRows, w.answerUnchanged, w.lockEventOwners, w.queueChange,
			w.queueStop, w.queueFollowing, w.queueReadBacks, w.commitAndPublish)
		if err != nil {
			return IssueWriteResult{}, err
		}
		return *applied, nil
	})
}

func firstIssueWriteAnswer(ctx context.Context, steps ...issueWriteStep) (*IssueWriteResult, error) {
	for _, step := range steps {
		if answer, err := step(ctx); answer != nil || err != nil {
			return answer, err
		}
	}
	return nil, nil
}

func (w *issueWrite) planLocks(ctx context.Context) error {
	call, read, input, key, tx := w.call, w.read, w.call.Fields, w.call.Key, w.opened.Tx
	mutation := core.GoingMutation(ctx)
	w.locks.restoresRank = mutation != nil && mutation.Rank != nil
	err := w.server.nameIssueWrite(ctx, tx)
	if err == nil {
		w.locks.rankPlan, err = PlanBoardMove(ctx, tx, call)
	}
	if err != nil {
		return err
	}

	// A write that may stop its issue is planned here, before any lock, because a stop locks more
	// than its own write needs. The plan must hold whenever stopCauseOf can stop the issue below; a
	// stop it misses is refused 409 PARENT_CONTENDED there. A reasoned close is read by its reason,
	// not by `call.close.cancelled`: judgeVerifiedClose sets that flag only after the locks, and only
	// a close with a reason can be cancelled (issue_close.go). A label list without legion is a stop
	// only when the issue carries legion now; read unlocked, a label a concurrent write adds is the
	// stop the plan misses.
	mayCancel := read.Closes && (read.Fold != nil || call.Close != nil && call.Close.Reason != "")
	// A status write locks the tree of its issue when it can open or close it: a close, or a move
	// out of an issue that is not open now (stopFanoutOpenSQL), read unlocked here as the labels are
	// below; a reopen this read misses is refused once the issue is locked. A blocker is met by its
	// done status (issue_unmet_blockers), so a reopen can unmeet the blocker a checked admission reads,
	// and must not commit between that read and the admission's commit. A move between two open
	// statuses changes no blocker and no stop's open descendants, and locks no tree. The same read gives
	// the status a park moves out of (parkPlansStop).
	prior := ""
	if input.Status != nil && !read.Closes {
		if err := tx.QueryRow(ctx, `select not (`+stopFanoutOpenSQL+`), i.status from issues i where i.key = $1`, key).Scan(&w.locks.mayReopen, &prior); err != nil &&
			!errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	mayPark := input.Status != nil && ParkPlansStop(prior, read.Status)
	mayRemoveLegion := false
	if read.DropsLegion(input) {
		var current []string
		if err := tx.QueryRow(ctx, labelsQuery, key).Scan(&current); err != nil &&
			!errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		mayRemoveLegion = core.CarriesLegion(current)
	}
	w.locks.mayStop = mayCancel || mayPark || mayRemoveLegion
	// A planned stop takes the tree lock that every parent write and every status write that opens
	// or closes an issue of the tree takes, so no issue joins or leaves the stopped issue's open descendants
	// while the stop runs: the recipients it reads below are the ones it commits with. A park or a
	// label removal need not open or close its issue, so it takes it as a planned stop; without
	// it a reparent under a closed descendant, whose owner the stop does not lock, could land
	// between the stop's last read of its recipients and its commit.
	w.locks.changesGraph = read.WritesGraph(input) || w.locks.mayStop || input.Status != nil && StatusWriteLocksDependencies(prior, !w.locks.mayReopen, read.Status)
	w.locks.ruleStatus = input.Status != nil && w.server.Deps.ParentStatusRule.On()
	readsProject := w.locks.changesGraph || input.CheckAdmission || input.Status != nil || input.Rank != nil || w.locks.restoresRank
	if readsProject {
		if w.locks.project, err = issues.ProjectOf(ctx, tx, key); err != nil {
			return err
		}
		if input.Status != nil || read.ParentProvided {
			if w.locks.provenSessions, err = w.scope.readProvenSessions(ctx, tx, key, w.locks.project); err != nil {
				return err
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
			return err
		}
	}
	if write, takesTrees := issueTreesOf(key, read, input, w.locks.changesGraph); takesTrees {
		if err := RefuseUnseenDependencies(ctx, tx, call.Writer.CallerProject, read.Targets, read.ParentKey); err != nil {
			return err
		}
		if w.locks.trees, err = w.scope.lockDependencies(ctx, tx, key, write); err != nil {
			return err
		}
	}
	w.locks.checkStatusRights = w.locks.ruleStatus && w.server.Deps.ParentStatusRule.Holds(w.locks.project)
	w.locks.authorityChain = w.locks.checkStatusRights || w.locks.provenSessions || read.Fold != nil
	return nil
}

func (w *issueWrite) lockOwners(ctx context.Context) error {
	call, read, input, key, tx := w.call, w.read, w.call.Fields, w.call.Key, w.opened.Tx
	var err error
	if err := core.RefuseMissingIssue(ctx, tx, key); err != nil {
		return err
	}
	if read.PriorityProvided || read.ParentProvided {
		if w.owners.move, err = ReadPriorityMove(ctx, tx, key, read.P0()); err != nil {
			return err
		}
		if len(w.owners.move.changed) > 0 {
			if w.owners.inheriting, err = refs.IssueInheritingDescendantRows(ctx, tx, key); err != nil {
				return err
			}
		}
	}

	named := make([]string, 0, 3+len(w.owners.inheriting))
	unseenFold := read.Fold != nil && read.Fold.Unseen
	if read.Fold != nil && !unseenFold {
		named = append(named, read.Fold.Target)
	}
	if read.Parent != nil && !read.ParentAbsent {
		named = append(named, *read.Parent)
		if w.locks.authorityChain {
			var ancestors []string
			if err := tx.QueryRow(ctx, `select `+sameProjectAncestorsTerm("$1", "$2"), *read.Parent, w.locks.project).Scan(&ancestors); err != nil {
				return err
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
		named = append(named, w.locks.rankPlan.Owners...)
	}
	step := call.Step
	if step != nil && step.Fence != nil {
		named = append(named, step.Named)
	}
	for _, below := range w.owners.inheriting {
		named = append(named, below.Key)
	}
	// VerifyTarget refuses an unseen fold once this issue is locked, so the write locks no issue that only a
	// fold which lands would touch.
	if !unseenFold {
		// A planned stop reads its recipients here, before the first owner lock, so that they join the one
		// sorted set of owners this write locks rather than being locked one at a time after it.
		reached, err := w.scope.reachedOwners(ctx, tx, key, issueWriteReach{stops: w.locks.mayStop, closes: read.Closes, reopens: w.locks.mayReopen})
		if err != nil {
			return err
		}
		named = append(named, reached...)
		if input.CheckAdmission {
			// CheckIssueAdmission reads the blockers at READ COMMITTED. Their owner locks, taken here in
			// the one lock order with the issue's own (store.LockOwners), make a write of a blocker -
			// every status write takes its issue's owner lock - either commit before that read, which
			// then sees it, or wait for this write's commit. The issue's tree, taken above, holds the
			// blocker set itself, so a write of a blocker needs no lock of that tree.
			blockers, err := legionkit.ReadAdmissionBlockerKeys(ctx, tx, key)
			if err != nil {
				return err
			}
			named = append(named, blockers...)
		}
	}
	w.owners.named = named
	w.owners.chain, err = w.scope.lockOwners(ctx, tx, key, issueOwnerChain{
		parent: input.Status != nil || read.ParentProvided, onReopen: w.locks.ruleStatus && !read.Closes,
		authority: w.locks.authorityChain || call.Close.NeedsManagingParent(),
	}, named)
	if err != nil {
		return err
	}
	if call.OutageEnd != nil {
		if err := store.LockOwner(ctx, tx, store.ProjectOwner(call.OutageEnd.Project)); err != nil {
			return err
		}
	}
	if step != nil && step.Fence != nil {
		if err := step.Fence.RefuseForeignEvents(ctx, tx, step.Named); err != nil {
			return err
		}
	}
	return nil
}

<<<<<<< 61c6a7d51cdbfd49bcff0a13d241a4f82b327cae
func (w *issueWrite) lockAlone(ctx context.Context) (err error) {
	call, read, input, key, tx, before := w.call, w.read, w.call.Fields, w.call.Key, w.opened.Tx, w.found.before
=======
func (w *issueWrite) lockRest(ctx context.Context) error {
	call, read, input, key, tx := w.call, w.read, w.call.Fields, w.call.Key, w.opened.Tx
	var err error
	if w.found.before, err = w.server.LoadIssue(ctx, tx, key); err != nil || !w.scope.commits() {
		return err
	}
	before := w.found.before
	statusChanged := input.Status != nil && before.Status != read.Status
	parentChanged := read.ParentProvided && !core.StringPointersEqual(before.Parent, read.Parent)
>>>>>>> 9f814f820cc30fe27817c9fcb79bb6be42e9d7c8
	reopens := input.Status != nil && !read.Closes && (before.ClosedAt != nil || before.Status == "done")
	var changesAsks []string
	if read.Closes || reopens {
		changesAsks = append(changesAsks, key)
	}
	if reopens {
		changesAsks = append(changesAsks, w.owners.chain...)
	}
	if err := docs.ClaimIssueDocuments(ctx, tx, changesAsks...); err != nil {
		return err
	}
<<<<<<< 61c6a7d51cdbfd49bcff0a13d241a4f82b327cae
	if w.movesDeliveryOrder() {
=======
	if statusChanged || input.Rank != nil || w.locks.restoresRank || read.PriorityProvided || read.Waits.Provided || read.ChangesBlockers || parentChanged {
>>>>>>> 9f814f820cc30fe27817c9fcb79bb6be42e9d7c8
		seeds := slices.Concat([]string{key}, before.BlockedBy, read.Targets.Targets, w.locks.rankPlan.Owners)
		if reopens {
			seeds = append(seeds, w.owners.chain...)
		}
		for _, below := range w.owners.inheriting {
			seeds = append(seeds, below.Key)
		}
		if w.owners.rankProjects, err = w.server.LockRankProjects(ctx, tx, seeds); err != nil {
			return err
		}
	}
	feed := core.ControllerFeed{Projects: w.owners.rankProjects}
	if read.Closes {
		feed.Closed = []string{key}
	}
<<<<<<< 61c6a7d51cdbfd49bcff0a13d241a4f82b327cae
	if read.PriorityProvided || input.Advances != nil || w.movesParent() {
=======
	if read.PriorityProvided || input.Advances != nil || parentChanged {
>>>>>>> 9f814f820cc30fe27817c9fcb79bb6be42e9d7c8
		feed.Changed = []string{key}
	}
	if read.Closes || reopens || call.Comment != nil {
		w.owners.feed = feed
	} else if err := feed.LockProjects(ctx, tx); err != nil {
		return err
	}
	if input.Rank != nil {
		return boardrank.Lock(ctx, tx, w.locks.rankPlan.RankProjects...)
	}
	if w.locks.restoresRank {
		return boardrank.Lock(ctx, tx, w.locks.project)
	}
	return nil
}

<<<<<<< 61c6a7d51cdbfd49bcff0a13d241a4f82b327cae
func (w *issueWrite) movesParent() bool {
	return w.read.ParentProvided && !core.StringPointersEqual(w.found.before.Parent, w.read.Parent)
}

func (w *issueWrite) movesDeliveryOrder() bool {
	return w.call.Fields.Status != nil && w.found.before.Status != w.read.Status || w.call.Fields.Rank != nil || w.locks.restoresRank ||
		w.read.PriorityProvided || w.read.Waits.Provided || w.read.ChangesBlockers || w.movesParent()
}

=======
>>>>>>> 9f814f820cc30fe27817c9fcb79bb6be42e9d7c8
func (w *issueWrite) endOutage(ctx context.Context) (*IssueWriteResult, error) {
	if w.call.OutageEnd == nil {
		return nil, nil
	}
	replayed, err := w.call.OutageEnd.Prepare(ctx, w.opened.Tx, w.call.Key)
	if err != nil || !replayed {
		return nil, err
	}
	return &IssueWriteResult{}, w.opened.Tx.Commit(ctx)
}

func (w *issueWrite) readLocked(ctx context.Context) (*IssueWriteResult, error) {
	call, read, input, key, tx, step, before := w.call, w.read, w.call.Fields, w.call.Key, w.opened.Tx, w.call.Step, w.found.before
	var err error
	if err := core.GoingMutation(ctx).CheckIssue(before); err != nil {
		return nil, err
	}
	if w.locks.trees != nil {
		if err := w.locks.trees.Hold(ctx, []string{key}); err != nil {
			return nil, err
		}
	}
	w.server.Hooks.AfterIssueLoadForAPI(ctx, key)
	if read.ParentNamed && read.Parent == nil && before.Parent != nil && read.ParentProvided != core.ParentSeen(ctx, before.Parent) {
		return nil, core.Errorf(apicode.ParentContended,
			"%s changed while this request waited to lock it, so nothing was applied: read the issue and retry", key)
	}
	if read.Fold != nil && before.Status == "done" {
		if err := read.Fold.VerifyRetry(ctx, tx, key, call.Writer); err != nil {
			return nil, err
		}
		return &IssueWriteResult{Issue: before, PreviousLastSeq: before.LastSeq}, nil
	}
	if call.Close != nil {
		answered, err := w.server.judgeVerifiedClose(ctx, tx, before, call.Close, w.opened.verified, call.Writer)
		if err != nil {
			return nil, err
		}
		if answered {
			return &IssueWriteResult{Issue: before, PreviousLastSeq: before.LastSeq}, nil
		}
	}
	w.found.p0Decision, err = DecidePatchP0(ctx, tx, call.Writer, before.Project, key, read.P0(), before.Priority, w.owners.move)
	if err != nil {
		return nil, err
	}
	if err := IssueSequenceRefusal(input.ExpectedSeq, before, call.Step != nil); err != nil {
		return nil, err
	}
	if err := legionkit.CheckIssueAdmission(ctx, tx, call, before); err != nil {
		return nil, err
	}
	if step != nil && step.Leaves != nil {
		leaves, err := step.Leaves(ctx, tx, before)
		if err != nil {
			return nil, err
		}
		if leaves {
			return &IssueWriteResult{Issue: before, PreviousLastSeq: before.LastSeq}, nil
		}
	}
	if step != nil {
		switch {
		case step.Fence == nil && step.Claim == nil:
		case step.Named == key:
			w.found.namedLastSeq, w.found.holdsNamed = before.LastSeq, true
		case step.Fence != nil || (before.Parent != nil && *before.Parent == step.Named):
			if err := tx.QueryRow(ctx, `select last_seq from issues where key = $1`, step.Named).Scan(&w.found.namedLastSeq); err != nil {
				return nil, err
			}
			w.found.holdsNamed = true
		}
	}
	if call.Comment != nil {
		w.changing.commentBody = call.Comment.Words(before)
	}
	if step != nil && step.Moved != nil {
		change := step.Moved(before)
		w.found.moved = &change
	}
	if read.ParentProvided && read.Parent != nil {
		if read.ParentAbsent {
			return nil, parentNotFound(*read.Parent)
		}
		if err := ValidateIssueParent(ctx, tx, key, call.Writer.CallerProject, *read.Parent); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (w *issueWrite) decide(ctx context.Context) (*IssueWriteResult, error) {
	call, read, input, key, tx, before := w.call, w.read, w.call.Fields, w.call.Key, w.opened.Tx, w.found.before
	w.decided.closing = read.Closes && before.ClosedAt == nil
	w.decided.reopening = input.Status != nil && !read.Closes && before.ClosedAt != nil
	// A status write that opens its issue holds its tree exclusive (mayReopen). One that read its
	// issue open before the locks, and finds it closed under them, does not, so it is refused with
	// 409 PARENT_CONTENDED and the retry plans the reopen.
	if input.Status != nil && !w.locks.changesGraph && (before.ClosedAt != nil || before.Status == "done") {
		return nil, core.Errorf(apicode.ParentContended,
			"%s closed while this request read it, so its reopen was not locked. Read the issue and retry.", key)
	}
	fields, err := ClosedIssueWriteRefusal(call, read, before)
	if err != nil {
		return nil, err
	}
	if w.decided.reopening {
		w.decided.reopen, err = w.server.Deps.ParentStatusRule.DecidePatchReopen(ctx, tx, call, before, w.owners.chain, fields)
		if err != nil {
			return nil, err
		}
		if w.decided.reopen == core.ReopenUndoKept {
			return &IssueWriteResult{Issue: before, PreviousLastSeq: before.LastSeq}, nil
		}
	}
	if w.decided.closing && call.Close == nil && read.OrdinaryClose() {
		w.decided.recheckCloseBasis, err = w.server.ConfirmCloseCheckRead(ctx, tx, key, call.CloseRead)
		if err != nil {
			return nil, err
		}
	}
	w.decided.blockersMoved, err = BlockerChangeOf(ctx, tx, call.Writer.CallerProject, before, read)
	if err != nil {
		return nil, err
	}
	if read.ChangesBlockers {
		w.decided.needsChange = &w.decided.blockersMoved
	}
	w.decided.labels, w.decided.labelsAfter, w.decided.labelsMerged, err = PatchLabelsOf(call, read, before)
	if err != nil {
		return nil, err
	}
	w.decided.afterParent = before.Parent
	if read.ParentProvided {
		w.decided.afterParent = read.Parent
	}
	w.decided.statusChanged = input.Status != nil && before.Status != read.Status
	w.decided.parentChanged = read.ParentProvided && !core.StringPointersEqual(before.Parent, w.decided.afterParent)
	plan := IssueWritePlanOfPatch(call, read, before)
	w.changing.statusAuthority, w.decided.labelController, err = w.server.PatchStatusRights(
		ctx, tx, call, before, plan, w.locks.provenSessions, w.decided.labels, w.decided.labelsAfter, w.decided.reopen, read,
	)
	if err != nil {
		return nil, err
	}
	if err := w.scope.judgeParentStatus(ctx, tx, plan, call.Writer.CallerProject); err != nil {
		return nil, err
	}
	if input.RefuseOpenForeignChildren {
		if err := RefuseOpenForeignChildren(ctx, tx, key, before.Project, call.Writer.CallerProject, read.Status); err != nil {
			return nil, err
		}
	}
	if read.AdvancesProvided {
		w.decided.heldAdvances = OwnAdvances(before.Advances)
		if err := RefuseAdvancesRevision(w.decided.heldAdvances, before.AdvancesRevision, input.AdvancesRevision, read.Advances); err != nil {
			return nil, err
		}
	}
	if read.AssigneeProvided && (before.Assignee == nil) != (read.Assignee == nil) {
		if err := tx.QueryRow(ctx, `select default_assignee from projects where key = $1`, before.Project).Scan(&w.decided.projectDefault); err != nil {
			return nil, err
		}
	}
	if w.decided.closing {
		w.decided.previousClaim = before.Claim
	}
	return nil, nil
}

func (w *issueWrite) prepareColumns(ctx context.Context) (*IssueWriteResult, error) {
	call, read, input, key, tx, before := w.call, w.read, w.call.Fields, w.call.Key, w.opened.Tx, w.found.before
	var err error
	w.columns.args = []any{key}
	set := func(column string, value any) {
		w.columns.args = append(w.columns.args, value)
		w.changing.sets = append(w.changing.sets, column+" = $"+strconv.Itoa(len(w.columns.args)))
	}
	if input.Title != nil {
		set("title", *input.Title)
	}
	writeStatus := input.Status != nil && (!w.changing.statusAuthority.repeatParkNoop || call.WriteID != "")
	if (w.locks.checkStatusRights || w.locks.provenSessions) && read.Status == "todo" && !w.decided.statusChanged && before.Parent != nil && call.WriteID == "" {
		managed, err := core.LegionManagedStatus(ctx, tx, key)
		if err != nil {
			return nil, err
		}
		writeStatus = !managed
	}
	if writeStatus {
		w.columns.args = append(w.columns.args, read.Status)
		placeholder := "$" + strconv.Itoa(len(w.columns.args))
		w.changing.sets = append(w.changing.sets, "status = "+placeholder, "closed_at = case when "+placeholder+" = 'done' then now() else null end")
	}
	if w.locks.restoresRank {
		set("rank", *core.GoingMutation(ctx).Rank)
	} else if input.Rank != nil {
		if w.columns.rankPlaced, err = boardrank.Allocate(ctx, tx, call.RankVisibility, w.locks.rankPlan); err != nil {
			return nil, err
		}
		set("rank", w.columns.rankPlaced.Rank)
	}
	if read.PriorityProvided {
		set("priority", read.Priority)
	}
	if read.AssigneeProvided {
		set("assignee", read.Assignee)
	}
	if read.ParentNamed {
		var parentValue any
		if w.decided.afterParent != nil {
			parentValue = *w.decided.afterParent
		}
		set("parent_key", parentValue)
	}
	if input.LabelsAdd != nil {
		if w.decided.labelsMerged != nil {
			return nil, w.decided.labelsMerged
		}
		set("labels", w.decided.labels)
	}
	if input.Labels != nil {
		set("labels", w.decided.labels)
	}
	if input.Route != nil {
		var route any
		if *input.Route != "" {
			route = *input.Route
		}
		set("route", route)
	}
	if read.RepoProvided {
		set("repo", read.Repo)
	}
	if read.DueDateProvided {
		set("due_date", read.DueDate)
	}
	w.columns.linksMoved = w.decided.needsChange != nil && w.decided.needsChange.Moved()
	w.changing.changed = len(w.changing.sets) > 0 || read.ComponentsProvided || read.Waits.Provided || w.columns.linksMoved || read.AdvancesProvided
	return nil, nil
}

func (w *issueWrite) prepareRest(ctx context.Context) (*IssueWriteResult, error) {
	call, read, input, key, tx, actor := w.call, w.read, w.call.Fields, w.call.Key, w.opened.Tx, w.call.Writer.Actor
	ledger, documentCtx, before := w.opened.Ledger, w.opened.DocumentCtx, w.found.before
	var err error
	var restored asking.Restoration
	switch {
	case w.decided.closing:
		w.prepared.closingAsks, err = w.server.prepareWithdrawal(documentCtx, tx, ledger, key, actor)
	case w.decided.reopening:
		restored, err = w.server.restoreAsks(documentCtx, tx, ledger, key, actor)
	}
	if err != nil {
		return nil, err
	}
	w.prepared.restoredEvents = restored.Events
	if w.decided.reopening && w.server.Deps.ParentStatusRule.On() {
		if w.prepared.above, err = w.server.planReopenAbove(documentCtx, tx, ledger, w.server.Deps.ParentStatusRule, key, w.owners.chain, actor); err != nil {
			return nil, err
		}
		if err := w.scope.prepareReopenAbove(documentCtx, tx, &w.prepared.above); err != nil {
			return nil, err
		}
		w.prepared.restoredEvents = append(w.prepared.restoredEvents, w.prepared.above.restoredEvents()...)
	}
	afterRow := documentkit.AdviceIssueRow{Project: before.Project, Parent: w.decided.afterParent, Labels: before.Labels}
	afterStatus := before.Status
	if input.Status != nil {
		afterStatus = read.Status
	}
	if w.decided.labelsAfter != nil {
		afterRow.Labels = *w.decided.labelsAfter
	}
	w.prepared.advice = documentkit.Of(w.server.Server).WriteAdviceBefore(ctx, tx, call.AdviceRoute, key, actor, afterStatus, afterRow, documentkit.AdviceAsks{
		Excluded: w.prepared.closingAsks.AskIDs(),
		Opened:   restored.Restored,
	})
	if input.ExternalLinks != nil {
		if err := RefuseTakenExternalLinks(ctx, tx, key, before.ExternalLinks, *input.ExternalLinks); err != nil {
			return nil, err
		}
	}
	if call.Comment != nil {
		w.prepared.comment, err = conversationkit.Of(w.server.Server).PrepareIssueComment(documentCtx, tx, core.IssueOwner(key), call.Comment.Author, w.changing.commentBody)
		if err != nil {
			return nil, err
		}
	}
<<<<<<< 61c6a7d51cdbfd49bcff0a13d241a4f82b327cae
	if w.movesDeliveryOrder() {
=======
	if w.decided.statusChanged || input.Rank != nil || w.locks.restoresRank || read.PriorityProvided ||
		w.decided.parentChanged || read.Waits.Provided || w.columns.linksMoved || len(w.prepared.above.moves) > 0 {
>>>>>>> 9f814f820cc30fe27817c9fcb79bb6be42e9d7c8
		seeds := slices.Concat([]string{key}, before.BlockedBy, read.Targets.Targets, w.prepared.above.keys())
		for _, position := range w.columns.rankPlaced.Rewritten {
			seeds = append(seeds, position.Key)
		}
		for _, descendant := range w.owners.inheriting {
			seeds = append(seeds, descendant.Key)
		}
		if w.prepared.rankOrders, err = w.scope.rankOrdersBefore(ctx, tx, w.owners.rankProjects, seeds); err != nil {
			return nil, err
		}
	}
	if call.Close != nil {
		// A write of the project's gated steps takes only the project's owner lock, and it changes which
		// checks verified close counts without a new revision of the issue. The close now holds that lock
		// (the issue is among the rank orders' seeds), so the checks it judged hold through its write.
		if err := w.server.confirmVerifiedCloseInputs(ctx, tx, key, w.opened.verified); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (w *issueWrite) writeRows(ctx context.Context) (*IssueWriteResult, error) {
	call, read, input, key, tx, actor := w.call, w.read, w.call.Fields, w.call.Key, w.opened.Tx, w.call.Writer.Actor
	ledger, before := w.opened.Ledger, w.found.before
	err := w.owners.feed.LockProjects(ctx, tx)
	if err != nil {
		return nil, err
	}
	w.rows.p0Role, err = RecheckPatchP0(ctx, tx, core.LockProjectP0ControllerMatch, w.found.p0Decision, before.Project, key, actor.ID, read.P0(), w.owners.move)
	if err != nil {
		return nil, err
	}
	if w.changing.statusAuthority, err = RecheckStatusController(ctx, tx, lockProjectStatusControllerMatch, call.Writer, before,
		w.decided.reopen, w.changing.statusAuthority, w.decided.labelController); err != nil {
		return nil, err
	}
	if err := boardrank.WriteRun(ctx, tx, w.columns.rankPlaced.Rewritten); err != nil {
		return nil, err
	}
	if read.RepoProvided && !w.decided.closing && before.ClosedAt == nil {
		corrected, err := refs.IssueRepositoryAfter(ctx, tx, key, true, read.Repo, read.ParentNamed, w.decided.afterParent)
		if err != nil {
			return nil, err
		}
		if corrected != nil && (before.ResolvedRepo == nil || !strings.EqualFold(*before.ResolvedRepo, *corrected)) {
			if err := workflowstore.RestartTasksForRepository(ctx, tx, key, *corrected); err != nil {
				return nil, err
			}
		}
	}
	if w.changing.changed {
		w.changing.sets = append(w.changing.sets, "updated_at = "+issueUpdatedNow)
		if _, err := tx.Exec(ctx, `update issues set `+strings.Join(w.changing.sets, ", ")+` where key = $1`, w.columns.args...); err != nil {
			return nil, err
		}
	}
	if w.decided.closing || w.decided.reopening {
		ledger.IssueOpenChanged(key)
	}
	if err := writeReopenedAbove(ctx, tx, w.prepared.above); err != nil {
		return nil, err
	}
	ledger.IssueOpenChanged(w.prepared.above.keys()...)
	if w.decided.previousClaim != nil {
		if err := clearIssueClaim(ctx, tx, key); err != nil {
			return nil, err
		}
	}
	if read.ComponentsProvided {
		if err := writeIssueComponents(ctx, tx, key, before.Project, *read.Components); err != nil {
			return nil, err
		}
	}
	if read.Waits.Provided {
		if err := writeBlockedBy(ctx, tx, w.locks.trees, key, before.Project, call.Writer.CallerProject, read.Targets, w.decided.blockersMoved.Removed); err != nil {
			return nil, err
		}
	}
	if w.decided.needsChange != nil {
		if err := writeNeedsChange(ctx, tx, w.locks.trees, key, before.Project, call.Writer.CallerProject, read.Targets, *w.decided.needsChange); err != nil {
			return nil, err
		}
	}
	if w.changing.statusAuthority.ManagingResume {
		if err := RequireRunnableChild(ctx, tx, key); err != nil {
			return nil, err
		}
	}
	if read.AdvancesProvided {
		if err := writeIssueAdvances(ctx, tx, key, w.decided.heldAdvances, read.Advances, actor, w.server.Clock().Now().UTC()); err != nil {
			return nil, err
		}
	}
	if read.ParentProvided && read.Parent != nil {
		if err := assertParentLeavesNoDependencyCycle(ctx, tx, w.locks.trees, key, *read.Parent); err != nil {
			return nil, err
		}
	}

	if input.ExternalLinks != nil {
		if err := writeExternalLinks(ctx, tx, key, *input.ExternalLinks); err != nil {
			return nil, err
		}
		w.changing.changed = true
	}
	if w.decided.recheckCloseBasis {
		after, err := w.server.readCloseCheckInputs(ctx, tx, key)
		if err != nil {
			return nil, err
		}
		if after.Artifact != "" && !call.CloseRead.Inputs.Basis.Equal(after.Basis) {
			return nil, closeBasisChanged(key)
		}
		if after.Artifact != "" && !call.CloseRead.Inputs.EqualBesideApproval(after) {
			return nil, core.ErrStaleCloseChecks
		}
	}
	if call.Gates != nil {
		publication := DesignGatePublication{By: actor}
		if call.GatesOpen != nil && call.Writer.ProvesProjectDaemon(before.Project) {
			publication.Daemon, publication.Open, publication.OpenPresent = true, call.GatesOpen.Open, true
		}
		_, _, moved, err := WriteDesignGates(ctx, tx, key, call.Gates, publication)
		if err != nil {
			return nil, err
		}
		for _, change := range DesignGateTaskChanges(key, moved) {
			event, err := w.server.QueueEvent(ledger, change)
			if err != nil {
				return nil, err
			}
			w.rows.gateEvents = append(w.rows.gateEvents, event)
		}
	}
	return nil, nil
}

func (w *issueWrite) answerUnchanged(ctx context.Context) (*IssueWriteResult, error) {
	call, key, ledger, before := w.call, w.call.Key, w.opened.Ledger, w.found.before
	if !w.changing.changed {
		if call.OutageEnd != nil {
			if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
				return call.OutageEnd.Queue(ctx, b)
			}); err != nil {
				return nil, err
			}
		}
		current := before
		if w.scope.commits() {
			if err := ledger.CommitReading(ctx, w.server.GoingIssueCommit(ctx, "field", before, key, http.StatusOK)); err != nil {
				return nil, err
			}
			if len(w.rows.gateEvents) > 0 {
				current.LastSeq = appendedIssueLastSeq(key, w.rows.gateEvents)
				w.server.PublishAt(ctx, ledger.CommittedAt(), core.AppendedEvents(w.rows.gateEvents...)...)
			}
		}
		return &IssueWriteResult{Issue: current, Advice: w.prepared.advice, PreviousLastSeq: before.LastSeq, Appended: w.rows.gateEvents, NeedsChange: w.decided.needsChange}, nil
	}
	return nil, nil
}

func (w *issueWrite) lockEventOwners(ctx context.Context) (*IssueWriteResult, error) {
	read, key, tx, actor, before := w.read, w.call.Key, w.opened.Tx, w.call.Writer.Actor, w.found.before
	var err error
	owners := []model.Event{core.IssueOwner(key).Event(actor)}
	ownerKeys := map[string]bool{key: true}
	addOwner := func(parentKey *string) {
		if parentKey == nil || ownerKeys[*parentKey] {
			return
		}
		ownerKeys[*parentKey] = true
		owners = append(owners, core.IssueOwner(*parentKey).Event(actor))
	}
	if w.decided.statusChanged {
		addOwner(w.decided.afterParent)
	}
	if w.decided.parentChanged {
		addOwner(before.Parent)
		addOwner(w.decided.afterParent)
	}
	for _, below := range w.owners.inheriting {
		addOwner(&below.Key)
	}
	for _, owner := range w.prepared.above.owners() {
		addOwner(owner)
	}
	var blockers []string
	if w.decided.statusChanged && (before.Status == "done") != (read.Status == "done") {
		blockers = append(blockers, before.Key)
	}
	for _, move := range w.prepared.above.moves {
		if move.before.Status == "done" {
			blockers = append(blockers, move.before.Key)
		}
	}
	w.eligibility, err = w.scope.eligibilityNotices(ctx, tx, blockers, actor)
	if err != nil {
		return nil, err
	}
	for _, notice := range w.eligibility {
		if !slices.Contains(w.owners.named, *notice.IssueKey) {
			return nil, core.Errorf(apicode.ParentContended,
				"the issues that wait for %s changed while this request took its locks. Read the issue and retry.", key)
		}
		addOwner(notice.IssueKey)
	}
	if len(owners) > 1 {
		if err := w.scope.lockEventOwners(ctx, tx, owners); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (w *issueWrite) queueChange(ctx context.Context) (*IssueWriteResult, error) {
	call, read, input, key, tx, actor := w.call, w.read, w.call.Fields, w.call.Key, w.opened.Tx, w.call.Writer.Actor
	ledger, documentCtx, before := w.opened.Ledger, w.opened.DocumentCtx, w.found.before
	var err error
	w.changing.appended = append([]*model.Event{}, w.prepared.restoredEvents...)
	if w.decided.closing {
		if w.changing.appended, err = w.prepared.closingAsks.Write(documentCtx, ledger); err != nil {
			return nil, err
		}
	}
	w.changing.appended = append(w.changing.appended, w.rows.gateEvents...)
	reopened := w.prepared.above.keys()
	if w.decided.reopening {
		reopened = append([]string{key}, reopened...)
	}
	for _, issue := range reopened {
		released, err := w.server.settleReopenedTaskCI(ctx, tx, issue, call.Writer.CallerProject, actor)
		if err != nil {
			return nil, err
		}
		for i := range released {
			w.changing.appended = append(w.changing.appended, &released[i])
		}
	}
	w.change.after, err = w.server.LoadIssue(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	kind := model.IssueUpdated
	if w.decided.statusChanged && w.change.after.Status == "done" {
		kind = model.IssueClosed
	}
	changedFields := IssueChangedFields(before, w.change.after)
	w.change.payload, err = buildIssueWriteEventPayload(ctx, tx, before, w.change.after, changedFields)
	if err != nil {
		return nil, err
	}
	w.change.payload.P0Role = w.rows.p0Role
	switch {
	case w.changing.statusAuthority.marked:
		w.change.payload.StatusRights = new(true)
	case input.Status == nil || w.changing.statusAuthority.repeatParkNoop:
		markParkUnchanged(&w.change.payload)
	}
	w.change.payload.StatusRole = w.changing.statusAuthority.parkRole
	if w.changing.statusAuthority.controller && w.decided.statusChanged || w.decided.labelController {
		w.change.payload.StatusRole = controllerStatusRole
	}
	w.change.payload.WriteID = call.WriteID
	w.change.payload.AcceptancePreviousStatus = call.AcceptancePreviousStatus(before, w.change.after, w.decided.closing)
	w.change.payload.ClosedByPerson = w.decided.closing && call.Writer.Credential.IsPerson()
	if kind == model.IssueClosed {
		if read.Fold != nil {
			if err := workflowstore.RevokeFoldedTaskAttempts(ctx, tx, key); err != nil {
				return nil, err
			}
			w.change.payload.Close = read.Fold.Mark(actor)
		} else {
			w.change.payload.Close = call.Close.Mark(actor)
		}
	}
	if w.decided.statusChanged {
		w.scope.explain(&w.change.payload)
	}
	var movedAssignees []string
	if slices.Contains(changedFields, "assignee") {
		reached := func(side *string) string {
			if side == nil {
				return w.decided.projectDefault
			}
			return *side
		}
		movedAssignees = []string{reached(before.Assignee), reached(w.change.after.Assignee)}
	}
	var logins *events.Logins
	if w.decided.statusChanged || movedAssignees != nil {
		if w.decided.statusChanged && slices.Contains(changedFields, "closed_at") {
			logins = events.IssueLoginsOf(askrows.RowOpenAsksUnchecked, key, events.MovedLogins(nil, movedAssignees...)...)
		} else {
			w.change.payload.ThreadLogins = events.MovedLogins(nil, movedAssignees...)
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
			return nil, err
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, issueNode)
			return nil
		}); err != nil {
			return nil, err
		}
	}
	if w.decided.parentChanged {
		if err := w.server.Deps.SpecForm.LockSpecTermsOfMove(ctx, tx, before.Parent, w.change.after.Parent); err != nil {
			return nil, err
		}
	}
	if w.decided.closing {
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			b.Queue("", `
			update issues set closed_at = clock_timestamp() where key = $1 and closed_at is not null returning closed_at
		`, key).QueryRow(func(row pgx.Row) error { return row.Scan(&w.change.after.ClosedAt) })
			return nil
		}); err != nil {
			return nil, err
		}
	}
	event, err := w.server.queueIssueChangeEvent(ledger, kind, actor, w.change.payload, logins)
	if err != nil {
		return nil, err
	}
	if call.WriteID != "" {
		if err := queueWriteID(ledger, call.WriteID, key); err != nil {
			return nil, err
		}
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, issueNode, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return nil, err
	}
	w.changing.appended = append(w.changing.appended, event)
	if kind == model.IssueClosed && w.change.payload.Reason != nil {
		supplement := w.change.payload
		supplement.Changed = []string{}
		supplement.WriteID = ""
		supplement.Close = nil
		supplement.FinalClosedAt = true
		updated, err := w.server.queueIssueChangeEvent(ledger, model.IssueUpdated, actor, supplement, nil)
		if err != nil {
			return nil, err
		}
		w.changing.appended = append(w.changing.appended, updated)
	}
	return nil, nil
}

func (w *issueWrite) queueStop(ctx context.Context) (*IssueWriteResult, error) {
	key, tx, actor, ledger, before := w.call.Key, w.opened.Tx, w.call.Writer.Actor, w.opened.Ledger, w.found.before
	// R36's fan-out. The transaction this runs in commits at `ledger.CommitReading`; every statement
	// before that, this one included, commits or rolls back together, so no daemon is told of a stop
	// that did not happen. It sits **after** the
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
	cancelled := w.change.payload.Close != nil && w.change.payload.Close.Disposition == model.IssueCloseCancelled
	if cause, stops := stopCauseOf(before, w.change.after, cancelled); stops {
		if !w.locks.mayStop {
			return nil, core.Errorf(apicode.ParentContended,
				"%s changed while this request read it, so its stop was not locked. Read the issue and retry.", key)
		}
		recipients, err := StopFanoutRecipients(ctx, tx, key)
		if err != nil {
			return nil, err
		}
		if err := w.scope.refuseUnlockedStop(key, recipients); err != nil {
			return nil, err
		}
		stopEvents, err := w.server.queueDescendantStops(ledger, actor, key, cause, recipients)
		if err != nil {
			return nil, err
		}
		w.changing.appended = append(w.changing.appended, stopEvents...)
	}
	return nil, nil
}

func (w *issueWrite) queueFollowing(ctx context.Context) (*IssueWriteResult, error) {
	key, tx, actor, ledger, before := w.call.Key, w.opened.Tx, w.call.Writer.Actor, w.opened.Ledger, w.found.before
	if w.decided.previousClaim != nil {
		released, err := w.server.QueueEvent(ledger, ClaimEvent(model.IssueReleased, key, actor, w.change.after, w.decided.previousClaim, "closed", w.change.payload.Ancestors))
		if err != nil {
			return nil, err
		}
		w.changing.appended = append(w.changing.appended, released)
	}
	if w.decided.statusChanged && w.change.after.Parent != nil {
		childEvent, err := w.server.queueChildStatusEvent(ledger, actor, before.Status, w.change.after)
		if err != nil {
			return nil, err
		}
		w.changing.appended = append(w.changing.appended, childEvent)
	}
	moved, aboveEvents, comments, err := w.server.queueReopenAboveEvents(ctx, tx, ledger, w.prepared.above, w.scope)
	if err != nil {
		return nil, err
	}
	w.above = issueWriteAbove{moved: moved, comments: comments}
	w.changing.appended = append(w.changing.appended, aboveEvents...)
	if w.decided.reopening {
		now := w.server.CheckInClock().Now()
		for _, opened := range append([]string{key}, w.prepared.above.keys()...) {
			restarted, err := checkins.RestartOnReopen(ctx, tx, opened, now)
			if err != nil {
				return nil, err
			}
			by := actor
			if opened != key {
				by = core.ParentStatusRuleActor
			}
			for _, change := range restarted {
				event, err := w.server.QueueEvent(ledger, model.CheckInChangedEvent.New(core.IssueOwner(opened).Event(by), by, change))
				if err != nil {
					return nil, err
				}
				w.changing.appended = append(w.changing.appended, event)
			}
		}
	}
	for _, notice := range w.eligibility {
		event, err := w.server.QueueEvent(ledger, notice)
		if err != nil {
			return nil, err
		}
		w.changing.appended = append(w.changing.appended, event)
	}
	if err := w.server.QueueRankOrderChanges(ctx, tx, ledger, actor, w.prepared.rankOrders, &w.changing.appended); err != nil {
		return nil, err
	}
	if w.decided.parentChanged {
		if before.Parent != nil {
			removedEvent, err := w.server.QueueEvent(ledger, model.ChildRemoved.New(
				core.IssueOwner(*before.Parent).Event(actor), actor, model.ChildEventPayload{ChildKey: w.change.after.Key},
			))
			if err != nil {
				return nil, err
			}
			w.changing.appended = append(w.changing.appended, removedEvent)
		}
		if w.change.after.Parent != nil {
			addedEvent, err := w.server.QueueEvent(ledger, model.ChildAdded.New(
				core.IssueOwner(*w.change.after.Parent).Event(actor), actor, model.ChildEventPayload{ChildKey: w.change.after.Key},
			))
			if err != nil {
				return nil, err
			}
			w.changing.appended = append(w.changing.appended, addedEvent)
		}
	}
	if len(w.owners.inheriting) > 0 {
		inherited, err := w.server.queueInheritedPriorityEvents(ctx, tx, ledger, actor, key, w.change.payload.Ancestors, w.owners.inheriting, w.owners.move.changed)
		if err != nil {
			return nil, err
		}
		w.changing.appended = append(w.changing.appended, inherited...)
	}
	if w.changing.appended, err = w.server.appendRankRunEvents(ctx, tx, ledger, actor, key, w.columns.rankPlaced.Rewritten, w.changing.appended); err != nil {
		return nil, err
	}
	if w.prepared.comment != nil {
		commented, stored, err := conversationkit.Of(w.server.Server).QueuePreparedIssueComment(ctx, tx, ledger, w.prepared.comment)
		if err != nil {
			return nil, err
		}
		w.changing.appended = append(w.changing.appended, commented)
		w.changing.commentBody = stored
	}
	return nil, nil
}

func (w *issueWrite) queueReadBacks(ctx context.Context) (*IssueWriteResult, error) {
	call, input, key, ledger, before, step := w.call, w.call.Fields, w.call.Key, w.opened.Ledger, w.found.before, w.call.Step
	if step != nil {
		switch {
		case step.Claim != nil:
			if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
				answered := w.change.after
				answered.LastSeq = appendedIssueLastSeq(key, w.changing.appended)
				entries := []core.StatusChangeEntry{AnsweredStatusChangeEntry(answered, before.LastSeq)}
				entries = w.above.moved.AppendEntries(ctx, entries, call.Writer.CallerProject, func(key string) int {
					return appendedIssueLastSeq(key, w.changing.appended)
				})
				return step.Point.QueueStep(b, step, entries, w.found.moved, w.found.namedLastSeq, w.found.holdsNamed, &w.readBack.namedEvents)
			}); err != nil {
				return nil, err
			}
		case w.found.holdsNamed:
			if err := ledger.Queue(func(b *store.WriteBatch) error {
				b.Queue("read back the events of the named issue", `
				select coalesce(array_agg(id order by id), '{}') from events where issue_key = $1 and seq > $2
			`, step.Named, w.found.namedLastSeq).QueryRow(func(row pgx.Row) error { return row.Scan(&w.readBack.namedEvents) })
				return nil
			}); err != nil {
				return nil, err
			}
		}
	}
	if input.ExternalLinks != nil {
		w.readBack.changedLinks = changedLinkURLs(before.ExternalLinks, w.change.after.ExternalLinks)
		if len(w.readBack.changedLinks) > 0 {
			if err := ledger.Queue(func(b *store.WriteBatch) error {
				w.server.Deps.Attributor.QueueLinkedReads(b, w.readBack.changedLinks)
				return nil
			}); err != nil {
				return nil, err
			}
		}
	}
	if call.OutageEnd != nil {
		if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
			return call.OutageEnd.Queue(ctx, b)
		}); err != nil {
			return nil, err
		}
	}
	if !w.scope.commits() {
		displays := w.above.comments
		if call.Comment != nil {
			displays[key] = w.changing.commentBody
		}
		return &IssueWriteResult{
			Issue: w.change.after, Advice: w.prepared.advice, PreviousLastSeq: before.LastSeq, Wrote: true, Appended: w.changing.appended,
			NamedEvents: w.readBack.namedEvents, Moved: w.found.moved, NeedsChange: w.decided.needsChange,
			ReopenedAbove: w.above.moved, Displays: displays,
		}, nil
	}
	if call.Close != nil {
		if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
			call.Close.QueueClosed(b, key)
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (w *issueWrite) commitAndPublish(ctx context.Context) (*IssueWriteResult, error) {
	call, input, key, ledger, before := w.call, w.call.Fields, w.call.Key, w.opened.Ledger, w.found.before
	goingCommit := w.server.GoingIssueCommit(ctx, "field", before, key, http.StatusOK)
	var admissionReply json.RawMessage
	if _, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim); keyed && input.CheckAdmission && w.decided.statusChanged {
		priorCommit := goingCommit
		goingCommit = func(ctx context.Context, tx pgx.Tx) error {
			if priorCommit != nil {
				if err := priorCommit(ctx, tx); err != nil {
					return err
				}
			}
			issue := w.change.after
			issue.LastSeq = appendedIssueLastSeq(key, w.changing.appended)
			ProjectWrittenIssue(ctx, tx, &issue)
			reply, err := json.Marshal(displaymodel.WithAdvice(core.IssuePatchAnswer{Issue: issue, NeedsChange: w.decided.needsChange, AdmissionChecked: true}, w.prepared.advice))
			if err != nil {
				return fmt.Errorf("encode the checked admission reply: %w", err)
			}
			admissionReply = reply
			point := core.IssueAdmissionRecovery{Reply: string(reply), Issue: issue.Key, Project: issue.Project, Revision: issue.LastSeq}
			for _, event := range w.changing.appended {
				if event.ID != 0 && !slices.Contains(point.EventIDs, event.ID) {
					point.EventIDs = append(point.EventIDs, event.ID)
				}
			}
			return call.Admission.Bind(ctx, tx, point)
		}
	}
	if err := ledger.CommitReading(ctx, goingCommit); err != nil {
		return nil, writeIDTaken(err, call.WriteID)
	}
	written := w.change.after
	written.LastSeq = appendedIssueLastSeq(key, w.changing.appended)
	for index, moved := range w.above.moved {
		w.above.moved[index].issue.LastSeq = appendedIssueLastSeq(moved.issue.Key, w.changing.appended)
	}
	w.server.PublishAt(ctx, ledger.CommittedAt(), core.AppendedEvents(w.changing.appended...)...)
	if input.ExternalLinks != nil {
		w.server.leaveRelinkedHeadsUnread(call.Outliving, w.readBack.changedLinks)
	}
	if call.Comment != nil {
		conversationkit.Of(w.server.Server).StoreBodyDisplayTrees(ctx, key, w.changing.commentBody)
	}
	for _, moved := range w.prepared.above.keys() {
		conversationkit.Of(w.server.Server).StoreBodyDisplayTrees(ctx, moved, w.above.comments[moved])
	}
	return &IssueWriteResult{
		Issue: written, Advice: w.prepared.advice, PreviousLastSeq: before.LastSeq, Wrote: true, Appended: w.changing.appended,
		NamedEvents: w.readBack.namedEvents, Moved: w.found.moved, NeedsChange: w.decided.needsChange,
		ReopenedAbove: w.above.moved, AdmissionReply: admissionReply,
	}, nil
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

func (s *Server) settleReopenedTaskCI(ctx context.Context, tx pgx.Tx, issue string, callerProject core.ProjectTie, actor model.Actor) ([]model.Event, error) {
	if tasks, err := workflowstore.HasTaskSlots(ctx, tx, issue); err != nil || !tasks {
		return nil, err
	}
	return legionkit.Of(s.Server).SettleHeldCI(ctx, tx, issue, callerProject, actor, "")
}

var githubIssueLink = regexp.MustCompile(`^https://github\.com/([^/]+/[^/]+)/issues/[0-9]+$`)

const RepoLabelPrefix = "repo:"

func ownRepoLabel(labels []string, links []model.ExternalLink) string {
	for _, label := range labels {
		key := strings.ToLower(label)
		repo, isRepoLabel := strings.CutPrefix(key, RepoLabelPrefix)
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

const labelsQuery = `select labels from issues where key = $1`

func heldOwnRepoLabel(ctx context.Context, q core.Queryer, key string) (string, error) {
	var labels []string
	if err := q.QueryRow(ctx, labelsQuery, key).Scan(&labels); errors.Is(err, pgx.ErrNoRows) {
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

func PatchLabelsOf(call core.IssueWriteCall, read core.IssueWriteRead, before model.Issue) (labels []string, after *[]string, merged, err error) {
	input := call.Fields
	own := ownRepoLabel(before.Labels, before.ExternalLinks)
	labels = read.Labels
	if input.LabelsAdd != nil {
		labels, merged = mergeIssueLabels(before.Labels, read.LabelsAdd, own)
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
		event, err := s.QueueEvent(ledger, model.IssueUpdated.New(core.IssueOwner(key).Event(actor), actor, payload))
		if err != nil {
			return nil, err
		}
		queued = append(queued, event)
	}
	return queued, nil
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

// RefuseTakenExternalLinks checks committed owners in request order. A write holds the GitHub
// link reservations, and an issue may retain any exact spelling it already holds.
func RefuseTakenExternalLinks(ctx context.Context, q core.Queryer, key string, existing, links []model.ExternalLink) error {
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
	viewer, held := core.ViewerFrom(ctx)
	hides := held && !access.SeesEveryRow(viewer)
	exactOwners := make(map[string]string, len(links))
	foldedOwners := make(map[string]string, len(foldedURLs))
	var url, owner, project string
	if _, err := pgx.ForEachRow(rows, []any{&url, &owner, &project}, func() error {
		if hides && !slices.Contains(viewer.Sees, project) {
			owner = core.HiddenLinkHolder
		}
		exactOwners[url] = owner
		if github, ok := githubLinkForms(url); ok {
			if prior := foldedOwners[github.comparison]; prior == "" || prior == core.HiddenLinkHolder {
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
		if (owner == "" || owner == core.HiddenLinkHolder) && !retained[link.URL] {
			if github, ok := githubLinkForms(link.URL); ok {
				owner = cmp.Or(foldedOwners[github.comparison], owner)
			}
		}
		if owner != "" {
			return core.Errorf(apicode.ExternalLinkTaken, "%s is already linked from %s", link.URL, owner)
		}
		exactOwners[link.URL] = key
	}
	return nil
}

// transaction holds its id. RefuseTakenExternalLinks refused a URL another issue held before the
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
			return core.Errorf(apicode.ExternalLinkTaken, "%s is already linked from another issue", url)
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
