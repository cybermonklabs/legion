package issuekit

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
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

// IssuesWaitingOn is every issue that a blocked_by link makes wait on one of blockers, closed ones and
// those that the writer does not see too. A write that can change what they wait for locks their owners
// with its own: a closed one that reopens beside it then reads the blocker after this write, or gets its
// notice.
func IssuesWaitingOn(ctx context.Context, q store.Queryer, blockers []string) (waiting []string, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerWalksIssueTree, func(q store.Queryer) error {
		rows, err := q.Query(ctx, `
			select distinct issue_key from issue_links where kind = 'blocked_by' and target_key = any($1) order by issue_key
		`, blockers)
		if err != nil {
			return fmt.Errorf("read the issues that wait on %v: %w", blockers, err)
		}
		waiting, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	return waiting, err
}

// EligibilityNotices is the issue.eligibility_changed notice of each open issue that waits on one of blockers, one that the
// writer does not see too: events.IssueEligibilityNotices, read as the tables' owner.
func EligibilityNotices(ctx context.Context, q store.Queryer, blockers []string, writer model.Actor) (notices []model.Event, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerDerivesIssueEvents, func(q store.Queryer) (err error) {
		notices, err = events.IssueEligibilityNotices(ctx, q, blockers, IssueEligibilityActor.After(writer))
		return err
	})
	return notices, err
}

// QueueEligibilityNotice queues a notice of EligibilityNotices as the tables' owner.
func (s *Server) QueueEligibilityNotice(ledger *docs.Ledger, notice model.Event) (*model.Event, error) {
	return s.queueDerivedEvent(ledger, notice)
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
			return strings.HasPrefix(strings.ToLower(strings.TrimSpace(value)), core.RepoLabelPrefix)
		}) {
			if own, err = heldOwnRepoLabel(ctx, q, call.Key); err != nil {
				return core.IssueWriteRead{}, err
			}
		}
		if read.Labels, err = core.NormalizeLabels(*input.Labels, replacementLabelLimit(own)); err != nil {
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
	read, err := ReadIssueWrite(ctx, s.DatabaseOf(ctx), call)
	if err != nil {
		return IssueWriteResult{}, err
	}
	pool, err := s.PoolOf(ctx)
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
		return w.open(ctx)
	}
	var tx pgx.Tx
	var err error
	if verifiedRead.readsExactBranches() {
		tx, err = s.OpenWhileBranchesAreFresh(ctx, branchesConfirmed, open)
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
	recorded     model.Issue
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

func (w *issueWrite) open(ctx context.Context) error {
	for _, step := range []func(context.Context) error{w.planLocks, w.lockOwners, w.lockRest} {
		if err := step(ctx); err != nil {
			return err
		}
	}
	return nil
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

//carry:part issue_write_decide.go

//carry:part issue_write_apply.go

//carry:part issue_patch_labels.go

//carry:part issue_write_apply.go

//carry:part issue_patch_links.go
