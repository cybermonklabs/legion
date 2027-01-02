package issuekit

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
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
	"github.com/sjawhar/envoy/internal/dispatch/legion"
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

func onlyWritesStatus(call core.IssueWriteCall) bool {
	if call.Fields.Status == nil || call.Gates != nil || call.GatesOpen != nil ||
		call.Comment != nil || call.Step != nil || call.OutageEnd != nil || call.Close != nil {
		return false
	}
	fields := call.Fields
	fields.Status, fields.ExpectedSeq, fields.Actor = nil, nil, nil
	// Both PATCH decoders fill Waits even without a dependency member.
	// The raw Needs and BlockedBy fields still participate in the check.
	fields.Waits = core.IssueWaitsInput{}
	return reflect.ValueOf(fields).IsZero()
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
	Tx           pgx.Tx          `json:"-" dispatch:"private"`
	Ledger       *docs.Ledger    `json:"-" dispatch:"private"`
	DocumentCtx  context.Context `json:"-" dispatch:"private"`
	verified     *verifiedCloseCheckRead
	ownersLocked func() error
}

// ParkPlansStop includes a park from filing in Triage: a grant may already hold work.
// A move from Backlog to Icebox needs no stop lock.
func ParkPlansStop(prior, status string) bool {
	return isBacklogStatus(status) && prior != status && (!isBacklogStatus(prior) || prior == "triage")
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
	if read.DueDate, read.DueDateProvided, err = parseIssueDueDate(input.DueDate); err != nil {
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

func (s *Server) writeIssueAttempt(ctx context.Context, call core.IssueWriteCall) (_ IssueWriteResult, attemptErr error) {
	requestCtx := ctx
	if call.CloseRetry != nil && call.CloseRetry.Ctx != nil {
		ctx = call.CloseRetry.Ctx
	}
	readingClose := true
	defer func() {
		if readingClose && call.CloseRetry != nil && call.CloseRetry.Ctx != nil && call.CloseRetry.Ctx.Err() != nil &&
			requestCtx.Err() == nil && errors.Is(attemptErr, context.DeadlineExceeded) {
			attemptErr = errCloseLocksContended
		}
	}()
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
			settleCtx := call.Outliving
			if call.CloseRetry.Ctx != nil {
				settleCtx = ctx
			}
			if err := s.SettleIssueBeforeClose(settleCtx, key); err != nil {
				return IssueWriteResult{}, err
			}
		}
	}
	facts := checkkit.NewGitHubFacts()
	if call.CloseRead != nil {
		facts = call.CloseRead.Facts
	}
	return docs.UnderTransactionSchema(requestCtx, func(schemaCtx context.Context) (IssueWriteResult, error) {
		readingClose = true
		var verifiedRead *verifiedCloseCheckRead
		if readsChecks {
			readCtx := schemaCtx
			if call.Close != nil {
				readCtx = requestCtx
				if call.CloseRetry.Ctx != nil {
					readCtx = call.CloseRetry.Ctx
				}
			}
			var err error
			if verifiedRead, err = s.readChecksOfClose(checkkit.WithGitHubFacts(readCtx, facts), &call, read); err != nil {
				return IssueWriteResult{}, err
			}
		}
		return s.writeIssueTransaction(schemaCtx, call, read, verifiedRead, &readingClose)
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
	if call.CloseRetry.Ctx == nil {
		call.CloseRetry.Ctx, call.CloseRetry.Stop = s.Clock().WithTimeout(ctx, closeLockRetryWindow)
	}
	return read, nil
}

func (s *Server) writeIssueTransaction(
	ctx context.Context, call core.IssueWriteCall, read core.IssueWriteRead, verifiedRead *verifiedCloseCheckRead, readingClose *bool,
) (_ IssueWriteResult, attemptErr error) {
	requestCtx := ctx
	if call.CloseRetry != nil && call.CloseRetry.Ctx != nil {
		ctx = call.CloseRetry.Ctx
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return IssueWriteResult{}, err
	}
	options := pgx.TxOptions{IsoLevel: pgx.ReadCommitted}
	var tx pgx.Tx
	exact := verifiedRead.readsExactBranches()
	if exact {
		tx, err = pool.BeginTxWithAcquireBound(requestCtx, call.CloseRetry.Ctx, options)
		if errors.Is(err, store.ErrAcquireWait) {
			return IssueWriteResult{}, errCloseLocksContended
		}
	} else {
		tx, err = pool.BeginTx(ctx, options)
	}
	if err != nil {
		return IssueWriteResult{}, fmt.Errorf("begin transaction: %w", err)
	}
	*readingClose = false
	ctx = requestCtx
	defer tx.Rollback(ctx)
	tx = docs.FenceTransactionSchema(ctx, tx)
	var oldLockTimeout string
	takingCloseLocks := exact
	if exact {
		if err := tx.QueryRow(ctx, `select current_setting('lock_timeout')`).Scan(&oldLockTimeout); err != nil {
			return IssueWriteResult{}, fmt.Errorf("read the lock timeout for verified close: %w", err)
		}
		if _, err := tx.Exec(ctx, `set local lock_timeout = '1ms'`); err != nil {
			return IssueWriteResult{}, fmt.Errorf("bound locks for verified close: %w", err)
		}
		defer func() {
			var rank *boardrank.Contended
			if takingCloseLocks && (store.ReadSQLState(attemptErr).Is(pgerrcode.LockNotAvailable) || errors.As(attemptErr, &rank)) {
				attemptErr = errCloseLocksContended
			}
		}()
	}
	if err := core.GoingMutation(ctx).PrepareIssueWrite(ctx, tx); err != nil {
		return IssueWriteResult{}, err
	}
	if verifiedRead != nil {
		err = lockCloseDeploys(ctx, tx, verifiedRead.comparisons.Deploys)
	} else {
		err = LockCloseReads(ctx, tx, call.CloseRead)
	}
	if err != nil {
		return IssueWriteResult{}, err
	}
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	opened := OpenedIssueWrite{
		Tx: tx, Ledger: ledger, DocumentCtx: documentCtx, verified: verifiedRead,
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
	return s.PrepareIssueWrite(ctx, call, read, opened, &loneIssueWrite{server: s.Server}, func(apply PreparedIssueWrite) (IssueWriteResult, error) {
		return apply()
	})
}

func (s *Server) PrepareIssueWrite(
	ctx context.Context, call core.IssueWriteCall, read core.IssueWriteRead, opened OpenedIssueWrite, scope issueWriteScope,
	prepared func(PreparedIssueWrite) (IssueWriteResult, error),
) (IssueWriteResult, error) {
	input, actor := call.Fields, call.Writer.Actor
	mutation := core.GoingMutation(ctx)
	restoreRank := mutation != nil && mutation.Rank != nil
	waitsProvided, changesBlockers := read.Waits.Provided, read.ChangesBlockers
	advances, status := read.Advances, read.Status
	priority, priorityProvided, assignee, assigneeProvided := read.Priority, read.PriorityProvided, read.Assignee, read.AssigneeProvided
	parent, parentProvided, components, componentsProvided := read.Parent, read.ParentProvided, read.Components, read.ComponentsProvided
	repo, repoProvided, dueDate, dueDateProvided := read.Repo, read.RepoProvided, read.DueDate, read.DueDateProvided
	key, parentKey, targets, callerProject := call.Key, read.ParentKey, read.Targets, call.Writer.CallerProject
	closes, p0 := read.Closes, read.P0()
	fold, verifiedRead := read.Fold, opened.verified
	tx, ledger, documentCtx := opened.Tx, opened.Ledger, opened.DocumentCtx
	var rankPlan boardrank.Plan
	err := s.nameIssueWrite(ctx, tx)
	if err == nil {
		rankPlan, err = PlanBoardMove(ctx, tx, call)
	}
	if err != nil {
		return IssueWriteResult{}, err
	}

	// A write that may stop its issue is planned here, before any lock, because a stop locks more
	// than its own write needs. The plan must hold whenever stopCauseOf can stop the issue below; a
	// stop it misses is refused 409 PARENT_CONTENDED there. A reasoned close is read by its reason,
	// not by `call.close.cancelled`: judgeVerifiedClose sets that flag only after the locks, and only
	// a close with a reason can be cancelled (issue_close.go). A label list without legion is a stop
	// only when the issue carries legion now; read unlocked, a label a concurrent write adds is the
	// stop the plan misses.
	mayCancel := closes && (fold != nil || call.Close != nil && call.Close.Reason != "")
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
			return IssueWriteResult{}, err
		}
	}
	mayPark := input.Status != nil && ParkPlansStop(prior, status)
	mayRemoveLegion := false
	if read.DropsLegion(input) {
		var current []string
		if err := tx.QueryRow(ctx, labelsQuery, key).Scan(&current); err != nil &&
			!errors.Is(err, pgx.ErrNoRows) {
			return IssueWriteResult{}, err
		}
		mayRemoveLegion = core.CarriesLegion(current)
	}
	mayStop := mayCancel || mayPark || mayRemoveLegion
	// A planned stop takes the tree lock that every parent write and every status write that opens
	// or closes an issue of the tree takes, so no issue joins or leaves the stopped issue's open descendants
	// while the stop runs: the recipients it reads below are the ones it commits with. A park or a
	// label removal need not open or close its issue, so it takes it as a planned stop; without
	// it a reparent under a closed descendant, whose owner the stop does not lock, could land
	// between the stop's last read of its recipients and its commit.
	changesGraph := read.WritesGraph(input) || mayStop || input.Status != nil && StatusWriteLocksDependencies(prior, !mayReopen, status)
	ruleStatus := input.Status != nil && s.Deps.ParentStatusRule.On()
	var provenSessions bool
	var project string
	var trees *treelocks.Trees
	readsProject := changesGraph || input.CheckAdmission || input.Status != nil || input.Rank != nil || restoreRank
	if readsProject {
		if project, err = issues.ProjectOf(ctx, tx, key); err != nil {
			return IssueWriteResult{}, err
		}
		if input.Status != nil || parentProvided {
			if provenSessions, err = scope.readProvenSessions(ctx, tx, key, project); err != nil {
				return IssueWriteResult{}, err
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
			return IssueWriteResult{}, err
		}
	}
	if write, takesTrees := issueTreesOf(key, read, input, changesGraph); takesTrees {
		if err := RefuseUnseenDependencies(ctx, tx, callerProject, targets, parentKey); err != nil {
			return IssueWriteResult{}, err
		}
		if trees, err = scope.lockDependencies(ctx, tx, key, write); err != nil {
			return IssueWriteResult{}, err
		}
	}
	checkStatusRights := ruleStatus && s.Deps.ParentStatusRule.Holds(project)
	authorityChain := checkStatusRights || provenSessions || fold != nil
	if restoreRank || (input.Rank != nil && !rankPlan.Equal) {
		if err := boardrank.Lock(ctx, tx, project); err != nil {
			return IssueWriteResult{}, err
		}
	}

	if err := core.RefuseMissingIssue(ctx, tx, key); err != nil {
		return IssueWriteResult{}, err
	}
	var move PriorityMove
	var inheriting []refs.IssueDescendant
	if priorityProvided || parentProvided {
		if move, err = ReadPriorityMove(ctx, tx, key, p0); err != nil {
			return IssueWriteResult{}, err
		}
		if len(move.changed) > 0 {
			if inheriting, err = refs.IssueInheritingDescendantRows(ctx, tx, key); err != nil {
				return IssueWriteResult{}, err
			}
		}
	}

	named := make([]string, 0, 3+len(inheriting))
	unseenFold := fold != nil && fold.Unseen
	if fold != nil && !unseenFold {
		named = append(named, fold.Target)
	}
	if parent != nil && !read.ParentAbsent {
		named = append(named, *parent)
		if authorityChain {
			var ancestors []string
			if err := tx.QueryRow(ctx, `select `+sameProjectAncestorsTerm("$1", "$2"), *parent, project).Scan(&ancestors); err != nil {
				return IssueWriteResult{}, err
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
	step := call.Step
	if step != nil && step.Fence != nil {
		named = append(named, step.Named)
	}
	for _, below := range inheriting {
		named = append(named, below.Key)
	}
	// VerifyTarget refuses an unseen fold once this issue is locked, so the write locks no issue that only a
	// fold which lands would touch.
	if !unseenFold {
		// A planned stop reads its recipients here, before the first owner lock, so that they join the one
		// sorted set of owners this write locks rather than being locked one at a time after it.
		reached, err := scope.reachedOwners(ctx, tx, key, issueWriteReach{stops: mayStop, closes: closes, reopens: mayReopen})
		if err != nil {
			return IssueWriteResult{}, err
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
				return IssueWriteResult{}, err
			}
			named = append(named, blockers...)
		}
	}
	chain, err := scope.lockOwners(ctx, tx, key, issueOwnerChain{
		parent: input.Status != nil || parentProvided, onReopen: ruleStatus && !closes,
		authority: authorityChain || call.Close.NeedsManagingParent(),
	}, named)
	if err != nil {
		return IssueWriteResult{}, err
	}
	var rankOrdersBefore rankOrders
	if call.OutageEnd != nil {
		blockers, err := legionkit.ReadAdmissionBlockerKeys(ctx, tx, key)
		if err != nil {
			return IssueWriteResult{}, err
		}
		if rankOrdersBefore, err = s.LockRankOrders(ctx, tx, append(blockers, key), actor, call.OutageEnd.Project); err != nil {
			return IssueWriteResult{}, err
		}
		replayed, err := call.OutageEnd.Prepare(ctx, tx, key)
		if err != nil {
			return IssueWriteResult{}, err
		}
		if replayed {
			if err := tx.Commit(ctx); err != nil {
				return IssueWriteResult{}, err
			}
			return IssueWriteResult{}, nil
		}
	}
	if rankPlan.Equal {
		if err := boardrank.TryRankKeys(ctx, tx, rankPlan.RankProjects); err != nil {
			return IssueWriteResult{}, err
		}
	}
	if step != nil && step.Fence != nil {
		if err := step.Fence.RefuseForeignEvents(ctx, tx, step.Named); err != nil {
			return IssueWriteResult{}, err
		}
	}
	before, err := s.LoadIssue(ctx, tx, key)
	if err != nil {
		return IssueWriteResult{}, err
	}
	if err := mutation.CheckIssue(before); err != nil {
		return IssueWriteResult{}, err
	}
	if trees != nil {
		if err := trees.Hold(ctx, []string{key}); err != nil {
			return IssueWriteResult{}, err
		}
	}
	s.Hooks.AfterIssueLoadForAPI(ctx, key)
	if read.ParentNamed && parent == nil && before.Parent != nil && parentProvided != core.ParentSeen(ctx, before.Parent) {
		return IssueWriteResult{}, core.Errorf(apicode.ParentContended,
			"%s changed while this request waited to lock it, so nothing was applied: read the issue and retry", key)
	}
	if fold != nil && before.Status == "done" {
		if err := fold.VerifyRetry(ctx, tx, key, call.Writer); err != nil {
			return IssueWriteResult{}, err
		}
		return IssueWriteResult{Issue: before, PreviousLastSeq: before.LastSeq}, nil
	}
	if call.Close != nil {
		if err := opened.ownersLocked(); err != nil {
			return IssueWriteResult{}, err
		}
		answered, err := s.judgeVerifiedClose(ctx, tx, before, call.Close, verifiedRead, call.Writer)
		if err != nil {
			return IssueWriteResult{}, err
		}
		if answered {
			return IssueWriteResult{Issue: before, PreviousLastSeq: before.LastSeq}, nil
		}
	}
	p0Decision, err := DecidePatchP0(ctx, tx, call.Writer, before.Project, key, p0, before.Priority, move)
	if err != nil {
		return IssueWriteResult{}, err
	}
	if err := IssueSequenceRefusal(input.ExpectedSeq, before, call.Step != nil); err != nil {
		return IssueWriteResult{}, err
	}
	if err := legionkit.CheckIssueAdmission(ctx, tx, call, before); err != nil {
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
	var moved *core.StatusChangeMove
	if step != nil && step.Moved != nil {
		move := step.Moved(before)
		moved = &move
	}
	if parentProvided && parent != nil {
		if read.ParentAbsent {
			return IssueWriteResult{}, parentNotFound(*parent)
		}
		if err := ValidateIssueParent(ctx, tx, key, callerProject, *parent); err != nil {
			return IssueWriteResult{}, err
		}
	}
	closing := closes && before.ClosedAt == nil
	reopening := input.Status != nil && !closes && before.ClosedAt != nil
	// A status write that opens its issue holds its tree exclusive (mayReopen). One that read its
	// issue open before the locks, and finds it closed under them, does not, so it is refused with
	// 409 PARENT_CONTENDED and the retry plans the reopen.
	if input.Status != nil && !changesGraph && (before.ClosedAt != nil || before.Status == "done") {
		return IssueWriteResult{}, core.Errorf(apicode.ParentContended,
			"%s closed while this request read it, so its reopen was not locked. Read the issue and retry.", key)
	}
	fields, err := ClosedIssueWriteRefusal(call, read, before)
	if err != nil {
		return IssueWriteResult{}, err
	}
	var reopen core.PatchReopenDecision
	if reopening {
		reopen, err = s.Deps.ParentStatusRule.DecidePatchReopen(ctx, tx, call, before, chain, fields)
		if err != nil {
			return IssueWriteResult{}, err
		}
		if reopen == core.ReopenUndoKept {
			return IssueWriteResult{Issue: before, PreviousLastSeq: before.LastSeq}, nil
		}
	}
	var recheckCloseBasis bool
	if closing && call.Close == nil && read.OrdinaryClose() {
		recheckCloseBasis, err = s.ConfirmCloseCheckRead(ctx, tx, key, call.CloseRead)
		if err != nil {
			return IssueWriteResult{}, err
		}
	}
	blockersMoved, err := BlockerChangeOf(ctx, tx, callerProject, before, read)
	if err != nil {
		return IssueWriteResult{}, err
	}
	var needsChange *core.IssueNeedsChange
	if changesBlockers {
		needsChange = &blockersMoved
	}
	labels, labelsAfter, labelsMerged, err := PatchLabelsOf(call, read, before)
	if err != nil {
		return IssueWriteResult{}, err
	}
	afterParent := before.Parent
	if parentProvided {
		afterParent = parent
	}
	statusChanged := input.Status != nil && before.Status != status
	parentChanged := parentProvided && !core.StringPointersEqual(before.Parent, afterParent)
	plan := IssueWritePlanOfPatch(call, read, before)
	statusAuthority, labelController, err := s.PatchStatusRights(ctx, tx, call, before, plan, provenSessions, labels, labelsAfter, reopen, read)
	if err != nil {
		return IssueWriteResult{}, err
	}
	if err := scope.judgeParentStatus(ctx, tx, plan, callerProject); err != nil {
		return IssueWriteResult{}, err
	}
	if input.RefuseOpenForeignChildren {
		if err := RefuseOpenForeignChildren(ctx, tx, key, before.Project, callerProject, status); err != nil {
			return IssueWriteResult{}, err
		}
	}
	var heldAdvances []string
	if read.AdvancesProvided {
		heldAdvances = OwnAdvances(before.Advances)
		if err := RefuseAdvancesRevision(heldAdvances, before.AdvancesRevision, input.AdvancesRevision, advances); err != nil {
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
	var todoAfterStop int64
	if status == "todo" && before.Status == status && before.ClosedAt == nil &&
		onlyWritesStatus(call) && call.Writer.Credential.IsPerson() &&
		actor.Kind == "user" && actor.ID != "" && core.CarriesLegion(before.Labels) {
		todoAfterStop, err = legion.UnclearedRootStop(ctx, tx, key, before.LastSeq)
		if err != nil {
			return IssueWriteResult{}, fmt.Errorf("read the outstanding stop of %s for its person's Todo: %w", key, err)
		}
	}
	writeStatus := input.Status != nil && (!statusAuthority.repeatParkNoop || call.WriteID != "")
	if (checkStatusRights || provenSessions) && status == "todo" && !statusChanged && before.Parent != nil && call.WriteID == "" {
		managed, err := core.LegionManagedStatus(ctx, tx, key)
		if err != nil {
			return IssueWriteResult{}, err
		}
		writeStatus = !managed || todoAfterStop != 0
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
		if rankPlaced, err = boardrank.Allocate(ctx, tx, call.RankVisibility, rankPlan); err != nil {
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
	if read.ParentNamed {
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
	linksMoved := needsChange != nil && needsChange.Moved()
	changed := len(sets) > 0 || componentsProvided || waitsProvided || linksMoved || read.AdvancesProvided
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
		if above, err = s.planReopenAbove(documentCtx, tx, ledger, s.Deps.ParentStatusRule, key, chain, actor); err != nil {
			return IssueWriteResult{}, err
		}
		if err := scope.prepareReopenAbove(documentCtx, tx, &above); err != nil {
			return IssueWriteResult{}, err
		}
		restoredEvents = append(restoredEvents, above.restoredEvents()...)
	}
	afterRow := documentkit.AdviceIssueRow{Project: before.Project, Parent: afterParent, Labels: before.Labels}
	afterStatus := before.Status
	if input.Status != nil {
		afterStatus = status
	}
	if labelsAfter != nil {
		afterRow.Labels = *labelsAfter
	}
	advice := documentkit.Of(s.Server).WriteAdviceBefore(ctx, tx, call.AdviceRoute, key, actor, afterStatus, afterRow, documentkit.AdviceAsks{
		Excluded: closingAsks.AskIDs(),
		Opened:   restored.Restored,
	})
	if input.ExternalLinks != nil {
		if err := RefuseTakenExternalLinks(ctx, tx, key, before.ExternalLinks, *input.ExternalLinks); err != nil {
			return IssueWriteResult{}, err
		}
	}
	var preparedComment *conversationkit.PreparedIssueComment
	if call.Comment != nil {
		preparedComment, err = conversationkit.Of(s.Server).PrepareIssueComment(documentCtx, tx, core.IssueOwner(key), call.Comment.Author, commentBody)
		if err != nil {
			return IssueWriteResult{}, err
		}
	}
	if call.OutageEnd == nil && (statusChanged || input.Rank != nil || restoreRank || priorityProvided || parentChanged || waitsProvided || linksMoved || len(above.moves) > 0) {
		seeds := slices.Concat([]string{key}, before.BlockedBy, targets.Targets, above.keys())
		for _, position := range rankPlaced.Rewritten {
			seeds = append(seeds, position.Key)
		}
		for _, descendant := range inheriting {
			seeds = append(seeds, descendant.Key)
		}
		if rankOrdersBefore, err = scope.lockRankOrders(ctx, tx, seeds, actor); err != nil {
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
		p0Role, err := RecheckPatchP0(ctx, tx, core.LockProjectP0ControllerMatch, p0Decision, before.Project, key, actor.ID, p0, move)
		if err != nil {
			return IssueWriteResult{}, err
		}
		if statusAuthority, err = RecheckStatusController(ctx, tx, lockProjectStatusControllerMatch, call.Writer, before, reopen, statusAuthority, labelController); err != nil {
			return IssueWriteResult{}, err
		}
		if err := boardrank.WriteRun(ctx, tx, rankPlaced.Rewritten); err != nil {
			return IssueWriteResult{}, err
		}
		if repoProvided && !closing && before.ClosedAt == nil {
			corrected, err := refs.IssueRepositoryAfter(ctx, tx, key, true, repo, read.ParentNamed, afterParent)
			if err != nil {
				return IssueWriteResult{}, err
			}
			if corrected != nil && (before.ResolvedRepo == nil || !strings.EqualFold(*before.ResolvedRepo, *corrected)) {
				if err := workflowstore.RestartTasksForRepository(ctx, tx, key, *corrected); err != nil {
					return IssueWriteResult{}, err
				}
			}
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
			if err := clearIssueClaim(ctx, tx, key); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if componentsProvided {
			if err := writeIssueComponents(ctx, tx, key, before.Project, *components); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if waitsProvided {
			if err := writeBlockedBy(ctx, tx, trees, key, before.Project, callerProject, targets, blockersMoved.Removed); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if needsChange != nil {
			if err := writeNeedsChange(ctx, tx, trees, key, before.Project, callerProject, targets, *needsChange); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if statusAuthority.ManagingResume {
			if err := RequireRunnableChild(ctx, tx, key); err != nil {
				return IssueWriteResult{}, err
			}
		}
		if read.AdvancesProvided {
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
			if after.Artifact != "" && !call.CloseRead.Inputs.Basis.Equal(after.Basis) {
				return IssueWriteResult{}, closeBasisChanged(key)
			}
			if after.Artifact != "" && !call.CloseRead.Inputs.EqualBesideApproval(after) {
				return IssueWriteResult{}, core.ErrStaleCloseChecks
			}
		}
		var gateEvents []*model.Event
		if call.Gates != nil {
			publication := DesignGatePublication{By: actor}
			if call.GatesOpen != nil && call.Writer.ProvesProjectDaemon(before.Project) {
				publication.Daemon, publication.Open, publication.OpenPresent = true, call.GatesOpen.Open, true
			}
			_, _, moved, err := WriteDesignGates(ctx, tx, key, call.Gates, publication)
			if err != nil {
				return IssueWriteResult{}, err
			}
			for _, change := range DesignGateTaskChanges(key, moved) {
				event, err := s.QueueEvent(ledger, change)
				if err != nil {
					return IssueWriteResult{}, err
				}
				gateEvents = append(gateEvents, event)
			}
		}
		if !changed {
			if call.OutageEnd != nil {
				if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
					return call.OutageEnd.Queue(ctx, b)
				}); err != nil {
					return IssueWriteResult{}, err
				}
			}
			current := before
			if scope.commits() {
				if err := ledger.CommitReading(ctx, s.GoingIssueCommit(ctx, "field", before, key, http.StatusOK)); err != nil {
					return IssueWriteResult{}, err
				}
				if len(gateEvents) > 0 {
					current.LastSeq = appendedIssueLastSeq(key, gateEvents)
					s.PublishAt(ctx, ledger.CommittedAt(), core.AppendedEvents(gateEvents...)...)
				}
			}
			return IssueWriteResult{Issue: current, Advice: advice, PreviousLastSeq: before.LastSeq, Appended: gateEvents, NeedsChange: needsChange}, nil
		}
		owners := []model.Event{core.IssueOwner(key).Event(actor)}
		ownerKeys := map[string]bool{key: true}
		addOwner := func(parentKey *string) {
			if parentKey == nil || ownerKeys[*parentKey] {
				return
			}
			ownerKeys[*parentKey] = true
			owners = append(owners, core.IssueOwner(*parentKey).Event(actor))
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
		eligibility, err := scope.eligibilityNotices(ctx, tx, blockers, actor)
		if err != nil {
			return IssueWriteResult{}, err
		}
		for _, notice := range eligibility {
			if !slices.Contains(named, *notice.IssueKey) {
				return IssueWriteResult{}, core.Errorf(apicode.ParentContended,
					"the issues that wait for %s changed while this request took its locks. Read the issue and retry.", key)
			}
			addOwner(notice.IssueKey)
		}
		if len(owners) > 1 {
			if err := scope.lockEventOwners(ctx, tx, owners); err != nil {
				return IssueWriteResult{}, err
			}
		}
		appended := append([]*model.Event{}, restoredEvents...)
		if closing {
			if appended, err = closingAsks.Write(documentCtx, ledger); err != nil {
				return IssueWriteResult{}, err
			}
		}
		appended = append(appended, gateEvents...)
		reopened := above.keys()
		if reopening {
			reopened = append([]string{key}, reopened...)
		}
		for _, issue := range reopened {
			released, err := s.settleReopenedTaskCI(ctx, tx, issue, call.Writer.CallerProject, actor)
			if err != nil {
				return IssueWriteResult{}, err
			}
			for i := range released {
				appended = append(appended, &released[i])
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
		if len(changedFields) == 0 {
			payload.TodoAfterStop = todoAfterStop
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
		payload.AcceptancePreviousStatus = call.AcceptancePreviousStatus(before, after, closing)
		payload.ClosedByPerson = closing && call.Writer.Credential.IsPerson()
		if kind == model.IssueClosed {
			if fold != nil {
				if err := workflowstore.RevokeFoldedTaskAttempts(ctx, tx, key); err != nil {
					return IssueWriteResult{}, err
				}
				payload.Close = fold.Mark(actor)
			} else {
				payload.Close = call.Close.Mark(actor)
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
			if err := s.Deps.SpecForm.LockSpecTermsOfMove(ctx, tx, before.Parent, after.Parent); err != nil {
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
		cause, stops := stopCauseOf(before, after, cancelled)
		if statusChanged && isBacklogStatus(after.Status) && core.CarriesLegion(before.Labels) && !core.CarriesLegion(after.Labels) {
			cause, stops = contracts.DispatchStopCauseLabelRemoved, true
		} else if statusChanged && ParkPlansStop(before.Status, after.Status) {
			// The event is queued but not yet stored. Use the same rule as the launch guard.
			if err := tx.QueryRow(ctx, `select public.workflow_task_status_stop($1, $2::integer, $3::jsonb)`,
				key, before.LastSeq+1, payload).Scan(&stops); err != nil {
				return IssueWriteResult{}, err
			}
			cause = contracts.DispatchStopCauseBacklog
		}
		if stops {
			if !mayStop {
				return IssueWriteResult{}, core.Errorf(apicode.ParentContended,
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
		if reopening {
			now := s.CheckInClock().Now()
			for _, opened := range append([]string{key}, above.keys()...) {
				restarted, err := checkins.RestartOnReopen(ctx, tx, opened, now)
				if err != nil {
					return IssueWriteResult{}, err
				}
				by := actor
				if opened != key {
					by = core.ParentStatusRuleActor
				}
				for _, change := range restarted {
					event, err := s.QueueEvent(ledger, model.CheckInChangedEvent.New(core.IssueOwner(opened).Event(by), by, change))
					if err != nil {
						return IssueWriteResult{}, err
					}
					appended = append(appended, event)
				}
			}
		}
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
					core.IssueOwner(*before.Parent).Event(actor), actor, model.ChildEventPayload{ChildKey: after.Key},
				))
				if err != nil {
					return IssueWriteResult{}, err
				}
				appended = append(appended, removedEvent)
			}
			if after.Parent != nil {
				addedEvent, err := s.QueueEvent(ledger, model.ChildAdded.New(
					core.IssueOwner(*after.Parent).Event(actor), actor, model.ChildEventPayload{ChildKey: after.Key},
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
			commented, stored, err := conversationkit.Of(s.Server).QueuePreparedIssueComment(ctx, tx, ledger, preparedComment)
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
				if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
					answered := after
					answered.LastSeq = appendedIssueLastSeq(key, appended)
					entries := []core.StatusChangeEntry{AnsweredStatusChangeEntry(answered, before.LastSeq)}
					entries = movedAbove.AppendEntries(ctx, entries, call.Writer.CallerProject, func(key string) int {
						return appendedIssueLastSeq(key, appended)
					})
					return step.Point.QueueStep(b, step, entries, moved, namedLastSeq, holdsNamed, &namedEvents)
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
		if call.OutageEnd != nil {
			if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
				return call.OutageEnd.Queue(ctx, b)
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
				NamedEvents: namedEvents, Moved: moved, NeedsChange: needsChange,
				ReopenedAbove: movedAbove, Displays: displays,
			}, nil
		}
		if call.Close != nil {
			if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
				call.Close.QueueClosed(b, key)
				return nil
			}); err != nil {
				return IssueWriteResult{}, err
			}
		}
		goingCommit := s.GoingIssueCommit(ctx, "field", before, key, http.StatusOK)
		var admissionReply json.RawMessage
		if _, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim); keyed && input.CheckAdmission && statusChanged {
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
				reply, err := json.Marshal(displaymodel.WithAdvice(core.IssuePatchAnswer{Issue: issue, NeedsChange: needsChange, AdmissionChecked: true}, advice))
				if err != nil {
					return fmt.Errorf("encode the checked admission reply: %w", err)
				}
				admissionReply = reply
				point := core.IssueAdmissionRecovery{Reply: string(reply), Issue: issue.Key, Project: issue.Project, Revision: issue.LastSeq}
				for _, event := range appended {
					if event.ID != 0 && !slices.Contains(point.EventIDs, event.ID) {
						point.EventIDs = append(point.EventIDs, event.ID)
					}
				}
				return call.Admission.Bind(ctx, tx, point)
			}
		}
		if err := ledger.CommitReading(ctx, goingCommit); err != nil {
			return IssueWriteResult{}, writeIDTaken(err, call.WriteID)
		}
		after.LastSeq = appendedIssueLastSeq(key, appended)
		for index, moved := range movedAbove {
			movedAbove[index].issue.LastSeq = appendedIssueLastSeq(moved.issue.Key, appended)
		}
		s.PublishAt(ctx, ledger.CommittedAt(), core.AppendedEvents(appended...)...)
		if input.ExternalLinks != nil {
			s.leaveRelinkedHeadsUnread(call.Outliving, changedLinks)
		}
		if call.Comment != nil {
			conversationkit.Of(s.Server).StoreBodyDisplayTrees(ctx, key, commentBody)
		}
		for _, moved := range above.keys() {
			conversationkit.Of(s.Server).StoreBodyDisplayTrees(ctx, moved, aboveComments[moved])
		}
		return IssueWriteResult{
			Issue: after, Advice: advice, PreviousLastSeq: before.LastSeq, Wrote: true, Appended: appended,
			NamedEvents: namedEvents, Moved: moved, NeedsChange: needsChange,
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

func lockGitHubIssueLink(ctx context.Context, tx pgx.Tx, key string) error {
	return store.LockAdvisory(ctx, tx, store.AdvisoryLock{Key: `hashtextextended('external-link:' || $1, 0)`, Arg: key})
}

// lockGitHubIssueLinks takes reservations before the caller reads ownership in a new snapshot.
// Sorting gives patches that write several links the same lock order.
func lockGitHubIssueLinks(ctx context.Context, tx pgx.Tx, keys []string) error {
	slices.Sort(keys)
	for _, key := range slices.Compact(keys) {
		if err := lockGitHubIssueLink(ctx, tx, key); err != nil {
			return err
		}
	}
	return nil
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
