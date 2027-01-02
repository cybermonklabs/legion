package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody"
	"github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/notify"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	outboxDeliveryPrefix = "outbox:"
	outboxLease          = 30 * time.Second
	outboxSettleTimeout  = 5 * time.Second
	releaseHoldSpacing   = 30 * time.Second
	heldWarnAfter        = 2 * time.Minute
	messageReadSkew      = 5 * time.Second
	waitWarnAttempts     = 7
	branchRowTimeout     = 30 * time.Second
	firstPublishAcquire  = 30 * time.Second
	firstPublishWrite    = 5 * time.Second
)

type outbox struct {
	pool                  *store.Pool
	planRole              planRoleReader
	records               record.Store
	dispatch              dispatch.Client
	readRunReport         func(context.Context, string, record.RunReportRead) error
	readAffectedIssue     func(context.Context, string) error
	wakeFoldTasks         func(string)
	checkAutomaticClose   func(context.Context, dispatch.Issue) (held, recheck bool, err error)
	readIssueAgain        func(string)
	requestRoster         func()
	releaseOutsideForTeam func(context.Context, record.OutboxRow, bool) error
	// wakeTaskSlot wakes the task reconcile of each issue whose task the claim holds. An issue close ends the
	// claim's process with no task observation, and a done issue is read by no roster pass.
	wakeTaskSlot          func(supervise.Claim)
	prepareReport         func(supervise.Claim)
	notices               notify.Roles
	reportSender          func(context.Context, notify.Message) error
	readNoticeSession     func(context.Context, string) (notify.SessionRegistration, error)
	queueWorkerEvent      workerEventQueue
	owedMu                sync.Mutex
	owed                  map[int64]roleNotice
	catchUps              *catchUpPacing
	readiedMu             sync.Mutex
	readied               map[int64][]claim.Token
	launchSettle          launchSettle
	handoverReadMu        sync.Mutex
	handoverRead          map[int64]string
	supervisor            *supervisor
	trees                 outboxTrees
	tokens                appauth.Tokens
	handlers              []intake.Handler
	putProjectController  func(context.Context, string, dispatch.ProjectControllerPublication) (legion.ProjectControllerRecord, error)
	requestClose          func(context.Context, string, dispatch.CloseRequest) (dispatch.CloseRecord, error)
	closeState            func(context.Context, string) (dispatch.CloseState, error)
	controllerP0          bool
	project               string
	dispatchProject       string
	stateDir              string
	gitOrigin             workspace.GitOrigin
	gatedSteps            []record.DesignStep
	engine                *workflow.Engine
	ownerStepWorkingCopy  func(context.Context, record.Issue, supervise.Claim, string) (string, ownerStepPlacement, error)
	log                   *slog.Logger
	sendAlerts            *fleetalert.Writer
	sendFaultsDropped     bool
	alerts                *alertline.Route
	owedDelivered         func(ctx context.Context, issue string, id core.EffectID, at time.Time) error
	corePoint             func(ctx context.Context, issue string, point record.CorePoint) (bool, error)
	coreNow               func() time.Time
	coreClock             supervise.Clock
	podEnded              func(context.Context, []string)
	prepareHandover       func(ctx context.Context, handover intake.Handover, stored bool) (intake.Handover, error)
	now                   func() time.Time
	refreshSelectedClaims func(context.Context, string, time.Time) error
	clock                 supervise.Clock
	sweepEvery            time.Duration
	acts                  workspaceActs
	provisions            provisionLocks
	githubAPI             string
	repositories          *repositories
	release               *projectRelease
	releaseStopped        *releaseStoppedClaims
	hold                  func(record.OutboxRow) bool
	effectsOnce           sync.Once
	registry              *outboxkit.Registry
	beforeExecute         func(record.OutboxRow)
	beforeStartTask       func(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest)
	passedStartStop       func(ctx context.Context, row record.OutboxRow)
	beforeStartRecord     func(ctx context.Context, row record.OutboxRow)
	beforeStatusWrite     func(record.OutboxRow)
	failFinish            func(record.OutboxRow) error
	issueLocks            *issuelock.Locks
	refreshPause          func(context.Context) error
	unheldWarned          sync.Map
	controllerLaunched    bool
	marks                 runtime.GatewayClassWriter
	callers               callerNotes
	agentRuns             *taskwayRuns
	runs                  func(record.OutboxLane) bool
	mu                    sync.Mutex
	running               bool
	laneCtx               context.Context
	lanes                 map[record.LaneKey]*outboxLane
	laneCount             func(int)
	permits               *lanePermits
	wg                    sync.WaitGroup
}

type outboxTrees interface {
	Pool() *store.Pool
	IssueSuspension(ctx context.Context, project string, closing store.IssueClose, outOfWorkflow func(status string) bool) (bool, error)
	DeleteIssuePodDisks(ctx context.Context, issue string) error
	StoredClaimMayRun(ctx context.Context, token claim.Token, row int64) (bool, error)
	StoredClaimMayRunIn(ctx context.Context, token claim.Token, tree string) (bool, error)
	ReserveWorkflowTreeCleanup(ctx context.Context, project, tree string, rootGeneration uint64) (treelifecycle.Lifecycle, bool, error)
	CleanupReservedTree(ctx context.Context, project, tree string, epoch uint64, releaser store.TreeReleaser) error
	ReopenTreeForRetro(ctx context.Context, project, tree string) (treelifecycle.Lifecycle, bool, error)
	ClaimStatesIn(ctx context.Context, project, issue string) (store.ClaimStates, error)
	PauseByID(ctx context.Context, id int64) (store.Pause, error)
	EndPauseStop(ctx context.Context, pause int64, token claim.Token, end store.PauseStopEnd, at time.Time) (bool, error)
	StoppedByAPause(ctx context.Context, token claim.Token) (int64, error)
}

func newOutbox(pool *store.Pool, records record.Store, client dispatch.Client, publisher notify.Roles, supervisor *supervisor, trees outboxTrees, tokens appauth.Tokens, handlers []intake.Handler,
	owedDelivered func(ctx context.Context, issue string, id core.EffectID, at time.Time) error, corePoint func(ctx context.Context, issue string, point record.CorePoint) (bool, error), coreNow func() time.Time,
	gatedSteps []record.DesignStep, project, dispatchProject, stateDir, githubAPI string, repositories *repositories, acts workspaceActs, controllerLaunched bool, log *slog.Logger) *outbox {
	if log == nil {
		log = slog.Default()
	}
	return &outbox{
		pool: pool, records: records, dispatch: client, notices: publisher, supervisor: supervisor, trees: trees, tokens: tokens,
		handlers: handlers, owedDelivered: owedDelivered, corePoint: corePoint, coreNow: coreNow, gatedSteps: gatedSteps, controllerLaunched: controllerLaunched,
		project: project, dispatchProject: dispatchProject, stateDir: stateDir, githubAPI: githubAPI, repositories: repositories,
		log: log, now: time.Now, clock: supervise.RealClock{}, acts: acts,
	}
}

func (r *outbox) publishTo(ctx context.Context, row record.OutboxRow, topic, message string, payload any, roles ...claim.Role) (notify.Published, error) {
	return r.sendAttempt(ctx, row, topic, message, payload, false, roles, 0)
}

func (r *outbox) publishKept(ctx context.Context, row record.OutboxRow, topic, message string, payload any, roles ...claim.Role) (notify.Published, error) {
	return r.sendAttempt(ctx, row, topic, message, payload, true, roles, 0)
}

func (r *outbox) sendAttempt(ctx context.Context, row record.OutboxRow, topic, message string, payload any, keep bool, roles []claim.Role, launch uint64) (notify.Published, error) {
	return r.sendAttemptTo(ctx, row, topic, message, payload, keep, roles, launch, record.TaskNoticeTarget{}, nil)
}

func (r *outbox) sendAttemptTo(ctx context.Context, row record.OutboxRow, topic, message string, payload any, keep bool, roles []claim.Role, launch uint64, target record.TaskNoticeTarget, selected *record.TaskCheckFailure) (notify.Published, error) {
	if selected != nil {
		row.TaskCheckFailure = selected
	}
	var key string
	if row.TaskCheckFailure != nil && (row.FirstPublish == nil ||
		row.FirstPublish.TaskNoticeTarget.Session == "" && target.Session != "") {
		key = taskCheckFailureSendKey(row, target.Session, row.Refusals)
	} else {
		var err error
		key, err = r.sendKey(ctx, row)
		if err != nil {
			return notify.Published{}, err
		}
	}
	if row.FirstPublish == nil || row.FirstPublish.TaskNoticeTarget.Session == "" {
		if err := r.heldBack(ctx, topic, key); err != nil {
			return notify.Published{}, err
		}
	}
	first, payload, err := r.firstPublish(ctx, row, record.FirstPublish{
		Message: message, DedupeKey: key, Launch: launch, TaskNoticeTarget: target,
	}, payload, nil, selected)
	if err != nil {
		return notify.Published{}, err
	}
	published, err := r.sendPublication(ctx, row, topic, first, payload, keep, roles)
	if first.TaskNoticeTarget.Session != "" && (errors.Is(err, notify.ErrNoHolder) || errors.Is(err, notify.ErrRefused)) {
		if clearErr := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			if first.TaskNoticeTarget.Attempt == "" {
				return record.ClearFirstTaskNoticePublish(ctx, tx, row)
			}
			return record.ClearTaskNoticeTarget(ctx, tx, row)
		}); clearErr != nil {
			return published, clearErr
		}
	}
	return published, err
}

type undecidedTaskNoticeSend struct{ error }

func (e undecidedTaskNoticeSend) Unwrap() error { return e.error }

var errTaskNoticeHeldByAnotherSession = errors.New("another session holds the role")

// sendPublication publishes first, or gives the answer an earlier attempt of the row got where the
// worker lane has not recorded it yet (sentBefore). A task end asks the listener again all the
// same: it settles only on an answer about the end now (keepTaskEnd), and the answer kept from
// before can say the role's store keeps a copy that the store has ended since, unread, which would
// finish the row with no session told. The listener answers a repeat under the same key from the
// copy it holds, and answers that the key ended where that copy has ended, so the row goes on under
// a key of its own.
func (r *outbox) sendPublication(ctx context.Context, row record.OutboxRow, topic string, first record.FirstPublish, payload any, keep bool, roles []claim.Role) (notify.Published, error) {
	target := first.TaskNoticeTarget
	session := target.Session
	if before, sent := r.sentBefore(ctx, row); sent && (session == "" || before.published.Holder == session) && taskEndOutcomeOf(ctx) == nil {
		return before.published, nil
	}
	if row.Kind == record.OutboxKindUpdateAsk {
		if err := store.KeepPublishedNoticeKey(ctx, r.pool, first.DedupeKey); err != nil {
			return notify.Published{}, fmt.Errorf("keep the key of update ask %d before publishing: %w", row.ID, err)
		}
	}
	var published notify.Published
	var err error
	if session != "" {
		topic = notify.RoleTopicPrefix + target.Role
		holder, err := r.notices.RoleHolder(ctx, target.Role)
		if err != nil {
			return notify.Published{}, err
		}
		if holder.Session != "" && holder.Session != session {
			live, err := r.pinnedNoticeSessionExists(ctx, target)
			if err != nil {
				return notify.Published{}, err
			}
			if live {
				return notify.Published{}, wait.Routine(wait.Errorf("the CI notice for %s waits for %s to hold %s again: %w",
					row.Issue, session, target.Role, errTaskNoticeHeldByAnotherSession))
			}
		}
	}
	switch {
	case keep:
		published, err = r.notices.PublishKept(ctx, topic, first.Message, payload, first.DedupeKey)
	default:
		published, err = r.notices.Publish(ctx, topic, first.Message, payload, first.DedupeKey)
	}
	if row.TaskCheckFailure != nil && notify.IsRoleServiceRefusal(err) && row.LeaseToken != "" {
		next := taskCheckFailureSendKey(row, session, row.Refusals+1)
		counting, cancel := pg.BoundAfterAcquire(ctx, firstPublishAcquire, firstPublishWrite)
		defer cancel()
		if countErr := store.Transact(counting, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.CountTaskNoticeRefusal(ctx, tx, row, first.DedupeKey, next)
		}); countErr != nil {
			return published, fmt.Errorf("%w; counting the CI notice refusal on row %d did not confirm its commit: %w", err, row.ID, countErr)
		}
	}
	if target.Session != "" && target.Attempt == "" && row.TaskCheckFailure != nil && err != nil &&
		!refusesMessage(err) && !errors.Is(err, notify.ErrHolderUnresponsive) {
		return published, undecidedTaskNoticeSend{err}
	}
	if err == nil {
		r.recordRoleNotice(ctx, row, topic, first, published, payload, roles)
	}
	if ended := (*notify.EndedError)(nil); errors.As(err, &ended) {
		next := "it is not sent again"
		if taskEndOutcomeOf(ctx) != nil {
			next = "the key is spent, and the task end stays queued for its next attempt under a key of its own"
		}
		r.logger().Warn("outbox message ended: it was kept for its role under its key and no session read it; "+next,
			"row", row.ID, "kind", row.Kind, "issue", row.Issue, "topic", topic, "key", first.DedupeKey, "reason", ended.Reason)
	}
	if session != "" || row.TaskCheckFailure != nil {
		return published, err
	}
	return published, r.noteRefusal(ctx, row, err)
}

func unreadEnd(taken notify.Published, published error) (outcome string, over bool) {
	if ended := (*notify.EndedError)(nil); errors.As(published, &ended) {
		return ended.Error(), true
	}
	return "stored for the role", published == nil && taken.Kept
}

func taskCheckFailureSendKey(row record.OutboxRow, session string, refusals int) string {
	check := row.TaskCheckFailure
	identity := strings.Join([]string{"task-ci-failure", row.Issue, strings.ToLower(check.Repository), check.Head, check.Check, session}, "\x00")
	key := "task-ci:" + uuid.NewSHA1(uuid.NameSpaceOID, []byte(identity)).String()
	return record.AfterRefusals(key, refusals)
}

func (r *outbox) sendKey(ctx context.Context, row record.OutboxRow) (string, error) {
	if row.FirstPublish != nil {
		return row.FirstPublish.DedupeKey, nil
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return "", err
	}
	legacyCopy := false
	if notice, ok := payload.(record.Notice); ok && notice.ResendOf != 0 && row.Refusals == 0 {
		legacyCopy, err = store.ReadOnly(ctx, r.pool, "read a notice copy's legacy key", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return r.records.Processed(ctx, tx, record.LegacyNoticeCopySource, strconv.FormatInt(row.ID, 10))
		})
		if err != nil {
			return "", err
		}
	}
	return record.SendKey(row, payload, r.project, legacyCopy)
}

func (r *outbox) noteRefusal(ctx context.Context, row record.OutboxRow, published error) error {
	if !errors.Is(published, notify.ErrPublishRefused) {
		return published
	}
	if err := r.countAttempt(ctx, row); err != nil {
		return fmt.Errorf("%w; counting the refusal on outbox row %d did not confirm its commit: %w", published, row.ID, err)
	}
	return published
}

func (r *outbox) countAttempt(ctx context.Context, row record.OutboxRow) error {
	if row.LeaseToken == "" {
		return nil
	}
	undecidedBefore := row.FirstPublish != nil && row.Kind.KeptForRole()
	if row.FirstPublish != nil && row.Kind == record.OutboxKindNotice {
		payload, _ := record.DecodeOutboxPayload(row)
		notice, _ := payload.(record.Notice)
		undecidedBefore = notice.Kind == record.ProductionVerificationEndedNotice
	}
	counting, cancel := pg.BoundAfterAcquire(ctx, firstPublishAcquire, firstPublishWrite)
	defer cancel()
	return store.Transact(counting, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.recordOwedNotice(ctx, tx, row); err != nil {
			return err
		}
		return r.records.NoteOutboxRefusal(ctx, tx, row.ID, row.LeaseToken, undecidedBefore)
	})
}

func (r *outbox) firstPublish(ctx context.Context, row record.OutboxRow, composed record.FirstPublish, payload any, withholding *record.Withholding, choice *record.TaskCheckFailure) (record.FirstPublish, any, error) {
	if first := row.FirstPublish; first != nil && (composed.TaskNoticeTarget.Session == "" || first.TaskNoticeTarget.Session != "") {
		return *first, json.RawMessage(first.Payload), nil
	}
	kept, same, err := r.keepFirstPublish(ctx, row, composed, payload, withholding, choice)
	if err != nil {
		return record.FirstPublish{}, nil, err
	}
	if !same {
		return kept, json.RawMessage(kept.Payload), nil
	}
	return kept, payload, nil
}

func (r *outbox) keepFirstPublish(ctx context.Context, row record.OutboxRow, composed record.FirstPublish, payload any, withholding *record.Withholding, choice *record.TaskCheckFailure) (record.FirstPublish, bool, error) {
	if r.pool == nil || r.records == nil {
		return record.FirstPublish{}, false, fmt.Errorf("outbox row %d: the outbox has no store to keep its first publish in", row.ID)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return record.FirstPublish{}, false, fmt.Errorf("encode the payload of outbox row %d: %w", row.ID, err)
	}
	composed.Payload = string(encoded)
	var kept record.FirstPublish
	keeping, cancel := pg.BoundAfterAcquire(ctx, firstPublishAcquire, firstPublishWrite)
	defer cancel()
	if err := store.Transact(keeping, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if choice != nil {
			if err := record.KeepTaskCheckFailureRecipient(ctx, tx, row, choice); err != nil {
				return err
			}
		}
		var err error
		if kept, err = r.records.KeepFirstPublish(ctx, tx, row.ID, row.LeaseToken, composed, withholding); err != nil {
			return err
		}
		// This commit comes before the send, so the row's first attempt is the first time the
		// outbox asks anyone to take it, and a send that never settles keeps it.
		return record.StampFirstAttempt(ctx, tx, row.ID, row.LeaseToken, r.nowFor(row.Kind))
	}); err != nil {
		return record.FirstPublish{}, false, fmt.Errorf("keep the first publish of outbox row %d before it is sent: %w", row.ID, err)
	}
	if kept != composed {
		if err := validateFirstPublish(row, kept); err != nil {
			return record.FirstPublish{}, false, err
		}
		return kept, false, nil
	}
	return kept, true, nil
}

// firstPublishUnreadable is a first publication saved on a row that the row cannot use: its
// first_publish does not have the shape of a saved publication (record.OutboxRow.FirstPublishErr),
// or it has no key or no message, or its payload is not JSON or, on a notice row, is not the row's
// own notice (savedNotice). The outbox refuses such a row before anything is published (execute).
// The row keeps it, so its next attempt meets it again until a person repairs or clears it, unless
// the listener refused that attempt's publish, which drops it (noteRefusal).
type firstPublishUnreadable struct{ error }

func (e firstPublishUnreadable) Unwrap() error { return e.error }

// validateFirstPublish refuses the first publication saved on outbox row row where the row cannot
// use it (firstPublishUnreadable). Its diagnostic names the row and the field and holds no payload
// bytes.
func validateFirstPublish(row record.OutboxRow, first record.FirstPublish) error {
	var field string
	switch {
	case first.DedupeKey == "":
		field = "dedupe_key"
	case first.Message == "":
		field = "message"
	case row.Kind == record.OutboxKindNotice:
		// savedNotice's decode refuses a payload that is not JSON, as json.Valid does.
		if err := savedNotice(row, first); err != nil {
			field = "payload"
		}
	case !json.Valid([]byte(first.Payload)):
		field = "payload"
	}
	if field != "" {
		return firstPublishUnreadable{fmt.Errorf("outbox row %d: saved first publication has missing or invalid %s", row.ID, field)}
	}
	return nil
}

// savedNotice refuses the payload of the first publication saved on notice row row where it is not
// the row's own notice: JSON that does not decode as a notice, or decodes as a notice of no kind, as
// null and an empty object do; a notice of another kind than the row's; or, on a task end, the end
// of another task, whose task, generation, end, cancellation or mark is not the row's. Each attempt
// publishes the saved bytes again (firstPublish), and the listener's answer to them settles the row,
// so bytes that do not carry the row's notice would settle it with its notice never sent.
func savedNotice(row record.OutboxRow, first record.FirstPublish) error {
	var sent, queued record.Notice
	if err := json.Unmarshal([]byte(first.Payload), &sent); err != nil {
		return fmt.Errorf("read the notice outbox row %d sent first: %w", row.ID, err)
	}
	if err := json.Unmarshal(row.Payload, &queued); err != nil {
		return fmt.Errorf("read the notice outbox row %d holds: %w", row.ID, err)
	}
	switch {
	case sent.Kind == "" || sent.Kind != queued.Kind:
		return fmt.Errorf("outbox row %d holds a notice of kind %q and saved one of kind %q", row.ID, queued.Kind, sent.Kind)
	case isTaskEnd(queued) && !sameTaskEnd(sent.TaskFinished, *queued.TaskFinished):
		return fmt.Errorf("outbox row %d holds the end of task %s and saved another end", row.ID, queued.TaskFinished.Task)
	}
	return nil
}

// sameTaskEnd says whether sent names the task end queued names: the same task, generation, end,
// cancellation and mark. Whether its close was freed is no part of the end.
func sameTaskEnd(sent *record.NoticeTaskFinished, queued record.NoticeTaskFinished) bool {
	return sent != nil && sent.Task == queued.Task && sent.Generation == queued.Generation && sent.Ended == queued.Ended &&
		sent.Mark == queued.Mark && (sent.Cancellation == nil) == (queued.Cancellation == nil) &&
		(sent.Cancellation == nil || *sent.Cancellation == *queued.Cancellation)
}

func (r *outbox) heldBack(ctx context.Context, topic, dedupeKey string) error {
	if token, held := r.heldTopic(topic); held && r.supervisor != nil {
		checked, err := r.holdsTopicSession(ctx, token)
		if err != nil {
			var refusal claim.Refusal
			if !errors.As(err, &refusal) {
				return fmt.Errorf("ask whether %s holds its session before publishing to it: %w", token, err)
			}
			if _, seen := r.unheldWarned.LoadOrStore(token, true); !seen {
				r.logger().Warn("outbox: not publishing to a claim that records a session it does not hold",
					"topic", topic, "claim", token, "key", dedupeKey, "error", err)
			}
			return fmt.Errorf("%w: %s records a session it does not hold, so nothing is published to it: %w", notify.ErrNoHolder, token, err)
		}
		if checked {
			r.unheldWarned.Delete(token)
		}
	}
	return nil
}

func (r *outbox) holdsTopicSession(ctx context.Context, token claim.Token) (bool, error) {
	if m, ok := r.supervisor.Machine(token); ok {
		return true, m.HoldsItsSession(ctx)
	}
	if r.supervisor.store == nil {
		return false, nil
	}
	c, found, err := r.supervisor.store.ClaimOfProject(ctx, r.project, token)
	if err != nil {
		return false, fmt.Errorf("read the claim: %w", err)
	}
	if !found || c.State != supervise.StateQueued {
		return false, nil
	}
	return true, supervise.HoldRecordedSession(ctx, &r.supervisor.deps, &c)
}

func (r *outbox) heldTopic(topic string) (claim.Token, bool) {
	role, isRole := strings.CutPrefix(topic, notify.RoleTopicPrefix)
	if !isRole {
		return "", false
	}
	if !r.controllerLaunched && r.project != "" && claim.Token(role) == claim.ControllerToken(r.project) {
		return "", false
	}
	return claim.Token(role), true
}

func (r *outbox) RunOnce(ctx context.Context) error {
	if r.log == nil {
		r.log = slog.Default()
	}
	if r.pool == nil || r.records == nil {
		return errors.New("outbox requires Postgres and its record store")
	}
	rows, err := r.listDue(ctx, "", nil, r.now().UTC())
	if err != nil {
		return fmt.Errorf("list due outbox rows: %w", err)
	}
	for _, row := range rows {
		if (row.Kind == record.OutboxKindProjectControllerPublish && r.putProjectController == nil) || !r.runsLane(record.LaneOf(row.Kind)) {
			continue
		}
		_ = r.runRow(ctx, row)
	}
	return nil
}

func (r *outbox) logger() *slog.Logger {
	if r.log == nil {
		return slog.Default()
	}
	return r.log
}

const outboxErrorInFull = "outbox row's error in full; the row and the lines about it keep its start"

func (r *outbox) settle(ctx context.Context, row record.OutboxRow, err error) {
	if (row.Kind == record.OutboxKindCheckWake || row.Kind == record.OutboxKindDispatchStatus) && errors.Is(err, record.ErrOutboxLeaseLost) {
		return
	}
	var finished *finishedWith
	if errors.As(err, &finished) {
		err := r.finish(ctx, row, finished)
		if errors.Is(err, errStopLifted) {
			err = r.retry(ctx, row, err)
		}
		if err != nil {
			r.log.Error("outbox row finish not recorded; it runs again when its lease expires", "row", row.ID, "error", err)
		}
		return
	}
	if err != nil {
		kept := storetext.FarSideError(err.Error())
		permanent := r.effects().Permanent(row, err)
		if errors.Is(err, wait.ErrWaiting) {
			level := slog.LevelDebug
			switch {
			case row.Attempts == 0:
				level = slog.LevelInfo
			case row.Attempts >= waitWarnAttempts && !wait.OnlyRoutine(err):
				level = slog.LevelWarn
			}
			r.logWait(ctx, level, row, kept)
		} else if !permanent {
			r.log.Log(ctx, supervise.DecisionErrorLevel(err), "outbox row failed", "row", row.ID, "kind", row.Kind, "error", kept)
		}
		storetext.LogWhole(r.log, outboxErrorInFull, err.Error(), "row", row.ID, "kind", row.Kind, "issue", row.Issue)
		if permanent {
			if finishErr := r.finishRefused(ctx, row, err); finishErr != nil {
				r.log.Error("outbox row finish not recorded; it runs again when its lease expires", "row", row.ID, "error", finishErr, "cause", kept)
			}
			return
		}
		r.freeUndeliveredTaskFinishedClose(ctx, row, err)
		if r.endsLeftover(ctx, row, err) {
			return
		}
		if err := r.retry(ctx, row, err); err != nil {
			r.log.Error("outbox row retry not recorded; it runs again when its lease expires", "row", row.ID, "error", err)
		}
		return
	}
	if record.LaneOf(row.Kind) == record.LaneState || row.Kind == record.OutboxKindGatewayClass {
		return
	}
	if err := r.finish(ctx, row, nil); err != nil {
		r.log.Error("outbox row finish not recorded; it runs again when its lease expires", "row", row.ID, "error", err)
	}
}

func (r *outbox) logWait(ctx context.Context, level slog.Level, row record.OutboxRow, text string) {
	r.log.Log(ctx, level, "outbox row waits", "row", row.ID, "kind", row.Kind, "issue", row.Issue,
		"attempts", row.Attempts, "error", text)
}

const leftoverGateSeedAge = 24 * time.Hour

func (r *outbox) endsLeftover(ctx context.Context, row record.OutboxRow, cause error) bool {
	var bound string
	switch {
	case row.Kind == record.OutboxKindGateSeed && r.now().Sub(row.CreatedAt) >= leftoverGateSeedAge:
		bound = fmt.Sprintf("%dh after queueing", int(leftoverGateSeedAge.Hours()))
	default:
		return false
	}
	if errors.Is(cause, wait.ErrWaiting) {
		return false
	}
	issue, err := r.recordedIssue(ctx, row.Issue)
	if err != nil || (issue != nil && record.InWorkflow(*issue)) {
		return false
	}
	kept := storetext.FarSideError(cause.Error())
	if err := r.finish(ctx, row, nil); err != nil {
		r.log.Error("outbox row finish not recorded; it runs again when its lease expires", "row", row.ID, "error", err, "cause", kept)
		return true
	}
	r.log.Error("outbox row ends: its issue is out of the workflow and its read kept failing past its bound",
		"row", row.ID, "kind", row.Kind, "issue", row.Issue, "attempts", row.Attempts+1, "queued_at", row.CreatedAt, "bound", bound, "error", kept)
	return true
}

func (r *outbox) finish(ctx context.Context, row record.OutboxRow, finished *finishedWith) error {
	keepsOtherCloses := finished != nil && (finished.closeHeld || finished.recheckClose)
	if r.failFinish != nil {
		if err := r.failFinish(row); err != nil {
			return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
		}
	}
	step := ownerStepOfRow(row)
	if err := r.finishing(ctx, row, func(ctx context.Context, tx pgx.Tx) error {
		if finished != nil && finished.stopped != "" {
			if err := keepStop(ctx, tx, finished, row.ID); err != nil {
				return err
			}
		}
		if finished == nil || finished.stopped != "" {
			if err := forgetUnsaidWait(ctx, tx, r.project, row); err != nil {
				return err
			}
		}
		if err := r.recordOwedNotice(ctx, tx, row); err != nil {
			return err
		}
		if step != nil {
			err := r.finishOwnerStep(ctx, tx, row, *step)
			if errors.Is(err, record.ErrOutboxLeaseLost) {
				return nil
			}
			return err
		}
		if row.Kind == record.OutboxKindDispatchStatus && !keepsOtherCloses {
			if err := r.records.DropCloseRequestsBeside(ctx, tx, row); err != nil {
				return err
			}
		}
		if err := record.SettleRetiredControllerNotice(ctx, tx, row); err != nil {
			return err
		}
		if finished != nil && finished.keepTaskNotice != nil {
			retry, err := finished.keepTaskNotice(ctx, tx)
			if err != nil {
				return err
			}
			if retry {
				return r.records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, r.now(), "", nil)
			}
		}
		finish := r.records.FinishOutbox
		if finished != nil && (finished.settleTaskNotice != nil || finished.keepTaskNotice != nil) {
			finish = r.records.FinishLeasedOutbox
		}
		if err := finish(ctx, tx, row.ID, row.LeaseToken); err != nil {
			return err
		}
		if finished != nil && !keepsOtherCloses && finished.stopped == "" {
			if finished.successor.Kind != "" {
				if _, err := r.records.EnqueueUnder(ctx, tx, row.ID, finished.successor); err != nil {
					return err
				}
			}
			if finished.settleTaskNotice != nil {
				if err := finished.settleTaskNotice(ctx, tx); err != nil {
					return err
				}
			}
		}
		return r.expediteNextRoleMessage(ctx, tx, row)
	}); err != nil {
		return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
	}
	if finished != nil && finished.recheckClose && r.wakeFoldTasks != nil {
		r.wakeFoldTasks(row.Issue)
	}
	return nil
}

func (r *outbox) finishing(ctx context.Context, row record.OutboxRow, write func(context.Context, pgx.Tx) error) error {
	if record.NamesKept(row) {
		return store.TransactKept(ctx, r.pool, "finish a row that names kept decisions", write)
	}
	return store.Transact(ctx, r.pool, write)
}

func (r *outbox) expediteNextRoleMessage(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if row.Kind != record.OutboxKindRoleMessage {
		return nil
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return fmt.Errorf("decode outbox row %d: %w", row.ID, err)
	}
	message, ok := payload.(record.RoleMessage)
	if !ok || message.Conflict != nil {
		return nil
	}
	next, found, err := r.records.OldestRoleMessage(ctx, tx, row.Issue, message.Role, row.ID)
	if err != nil || !found {
		return err
	}
	_, err = r.records.ExpediteOutbox(ctx, tx, next, r.now().UTC())
	return err
}

const messageRefusedLine = "outbox row's message is refused for what it holds and dropped; it is not sent again, since it is refused however often it is sent"

func (r *outbox) finishRefused(ctx context.Context, row record.OutboxRow, cause error) error {
	kept := storetext.FarSideError(cause.Error())
	if messageRefused(row.Kind, cause) {
		told := func() {
			r.log.Error(messageRefusedLine, "row", row.ID, "kind", row.Kind, "issue", row.Issue, "attempts", row.Attempts, "error", kept)
		}
		var follow func(context.Context, pgx.Tx) error
		if row.Kind == record.OutboxKindRoleMessage {
			follow = func(ctx context.Context, tx pgx.Tx) error { return r.expediteNextRoleMessage(ctx, tx, row) }
		}
		return r.endRefused(ctx, row, follow, told, false)
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return fmt.Errorf("decode outbox row %d: %w", row.ID, err)
	}
	var follow func(context.Context, pgx.Tx) error
	var told func()
	var dropsFence bool
	switch value := payload.(type) {
	case record.StatusWrite:
		refusal, _ := dispatch.PermanentRefusal(cause)
		r.log.Error("outbox status write refused by Dispatch and dropped; the issue's later writes go on",
			"row", row.ID, "issue", row.Issue, "status", refusal.Status, "code", refusal.Code, "error", kept)
		if value.Kind == record.CloseStatusRow {
			follow, told = closeRefusalTold(r, row, value, cause)
			break
		}
		rule, err := ruleFor(value.Kind)
		if err != nil {
			return fmt.Errorf("outbox row %d: %w", row.ID, err)
		}
		follow, told, dropsFence = rule.refused(r, row, value, cause)
	case record.MessagePost:
		if value.NoticeFallback {
			told = func() {
				r.logger().Error("outbox issue notice fallback refused by Dispatch", "row", row.ID, "issue", row.Issue, "error", kept)
			}
			break
		}
		notice, err := record.NewOutboxRow(row.Issue, messagePostRefused(row.Issue, value, cause), r.now().UTC())
		if err != nil {
			return err
		}
		follow = func(ctx context.Context, tx pgx.Tx) error { return r.records.Enqueue(ctx, tx, notice) }
		told = func() {
			r.logger().Error("outbox Dispatch comment refused and dropped; its architect is told", "row", row.ID, "issue", row.Issue, "error", kept)
		}
	case record.ClaimRelease:
		refusal, _ := dispatch.PermanentRefusal(cause)
		holder := ""
		var failure *claimReleaseFailure
		if errors.As(cause, &failure) {
			holder = failure.holder
		}
		follow = func(ctx context.Context, tx pgx.Tx) error {
			return r.recordClaimLeft(ctx, tx, row.Issue, holder, record.ClaimLeftRefused)
		}
		told = func() {
			r.log.Warn("outbox claim release refused by Dispatch and dropped", "row", row.ID, "issue", row.Issue,
				"status", refusal.Status, "code", refusal.Code, "error", kept)
		}
	case record.DesignGatesPublish:
		refusal, _ := dispatch.PermanentRefusal(cause)
		told = func() {
			r.log.Warn("outbox design-gates publish refused by Dispatch and its run ended; the set Dispatch holds for the issue is the last one it took, and a gate change queued during the run runs the row again",
				"row", row.ID, "issue", row.Issue, "status", refusal.Status, "code", refusal.Code, "error", kept)
		}
	case record.RoleHoldersPublish:
		var refusal *dispatch.Error
		errors.As(cause, &refusal)
		log := r.log.Warn
		if refusal.Status == http.StatusBadRequest {
			log = r.log.Error
		}
		told = func() {
			log("outbox role-holders publish refused by Dispatch and its run ended; the set Dispatch holds for the issue is the last one it took; a change of a claim on the issue queued during the run runs the row again, and the next ready or end of one queues it again",
				"row", row.ID, "issue", row.Issue, "status", refusal.Status, "code", refusal.Code, "error", kept)
		}
	case record.StateChange, record.StateAdmission, record.StateBoot:
		told = func() {
			r.log.Error("outbox state event refused by the listener and dropped; its events reach Dispatch at the next whole read of the project",
				"row", row.ID, "project", row.Issue, "seq", row.StateSeq, "kind", row.Kind, "error", cause)
		}
	case record.WorkerEvent:
		told = func() {
			r.log.Error("outbox worker event refused by the listener and dropped",
				"row", row.ID, "project", row.Issue, "kind", row.Kind, "error", cause)
		}
	case record.StepRecord:
		var commits *stepCommitsRefused
		if errors.As(cause, &commits) {
			told = r.stepCommitsDropped(row, value.ID, cause)
		} else {
			told = r.recordDropped(row, "step", value.ID, cause)
		}
	case record.PlanRecord:
		told = r.recordDropped(row, "plan", value.ID, cause)
	case record.RoleFailure:
		told = r.recordDropped(row, "role failure", roleFailureKey(value), cause)
	case record.AttestationRecord:
		key := fmt.Sprintf("%d/%s/%s/%d", value.Generation, value.Task, value.Attester, value.Place)
		if errors.Is(cause, errAttestationNoStep) {
			told = func() {
				r.log.Warn("outbox attestation record names no step record and is dropped; Dispatch does not hold the attestation",
					"row", row.ID, "issue", row.Issue, "attestation", key, "error", kept)
			}
		} else {
			told = r.recordDropped(row, "attestation", key, cause)
		}
	case record.HookPrompt:
		var undelivered *keptRoleMessageUndelivered
		errors.As(cause, &undelivered)
		var posts time.Time
		follow = func(ctx context.Context, tx pgx.Tx) error {
			var err error
			posts, err = r.tellHookPromptUndelivered(ctx, tx, row.Issue, value, undelivered.reason(), undelivered.unknown)
			return err
		}
		told = func() {
			line := "outbox hook prompt finished undelivered; the issue's comment names it"
			if undelivered.unknown {
				line = "outbox hook prompt finished with no word whether it was delivered; the issue's comment names it"
			}
			r.log.Warn(line, "row", row.ID, "issue", row.Issue,
				"hook", value.Hook, "role", value.Role, "comment_posts_at", posts, "error", kept)
		}
	case record.ControllerNotice:
		told = func() {
			r.log.Error("outbox alert finished undelivered: the daemon's alert route has no topic, and the controller is told no alert",
				"row", row.ID, "issue", row.Issue, "kind", value.Kind, "variable", alertline.TopicVariable, "error", kept)
		}
	case record.CoreOutage:
		refusal, _ := dispatch.PermanentRefusal(cause)
		told = func() {
			r.log.Error("outbox outage write refused by Dispatch for good and dropped; the project's outage issue lacks it",
				"row", row.ID, "issue", row.Issue, "project", value.Project, "action", value.Action, "item", value.Item,
				"effect", value.Effect, "status", refusal.Status, "code", refusal.Code, "error", kept)
		}
	}
	return r.endRefused(ctx, row, follow, told, dropsFence)
}

func (r *outbox) endRefused(ctx context.Context, row record.OutboxRow, follow func(context.Context, pgx.Tx) error, told func(), dropsFence bool) error {
	finish := func(ctx context.Context, write func(context.Context, pgx.Tx) error) error {
		return r.finishing(ctx, row, write)
	}
	if dropsFence && !record.NamesKept(row) {
		finish = r.settling
	}
	if err := finish(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if follow != nil {
			if err := follow(ctx, tx); err != nil {
				return err
			}
		}
		return r.finishRefusedRow(ctx, tx, row, told)
	}); err != nil {
		return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
	}
	return nil
}

func (r *outbox) finishRefusedRow(ctx context.Context, tx pgx.Tx, row record.OutboxRow, told func()) error {
	if err := r.recordOwedNotice(ctx, tx, row); err != nil {
		return err
	}
	if step := ownerStepOfRow(row); step != nil {
		if err := r.finishOwnerStep(ctx, tx, row, *step); err != nil {
			return err
		}
	} else if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
		return err
	}
	if told != nil {
		pg.OnCommit(ctx, told)
	}
	return nil
}

func (r *outbox) recordDropped(row record.OutboxRow, kind, id string, cause error) func() {
	return r.refusalDropped("outbox "+kind+" record refused by Dispatch and dropped", row, kind, id, cause)
}

func (r *outbox) refusalDropped(message string, row record.OutboxRow, idKey, id string, cause error) func() {
	var refusal *dispatch.Error
	errors.As(cause, &refusal)
	return func() {
		r.log.Warn(message, "row", row.ID, "issue", row.Issue,
			idKey, id, "status", refusal.Status, "code", refusal.Code, "error", cause)
	}
}

const messageRefusedPreview = 200

func messagePostRefused(issue string, payload record.MessagePost, cause error) record.Notice {
	return record.Notice{Kind: "message-refused", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("Dispatch refused the comment Legion was posting on %s, so it is on no issue and the daemon will not post it again. The comment is %d characters and begins %q. Dispatch answered: %s",
			issue, utf8.RuneCountInString(payload.Body), refusedPreview(payload.Body), storetext.FarSideError(cause.Error()))}
}

func refusedPreview(body string) string {
	first, _, _ := strings.Cut(body, "\n")
	if runes := []rune(first); len(runes) > messageRefusedPreview {
		return string(runes[:messageRefusedPreview]) + "…"
	}
	return first
}

type statusWrites struct {
	status bool
	reason bool
}

type statusWriteFailure struct {
	err   error
	wrote statusWrites
}

func (e *statusWriteFailure) Error() string { return e.err.Error() }

func (e *statusWriteFailure) Unwrap() error { return e.err }

func statusWriteRefused(issue string, payload record.StatusWrite, cause error, wrote statusWrites) record.Notice {
	told := fmt.Sprintf("Dispatch refused a write Legion was making on %s and the daemon will not make it again. Dispatch answered: %s.", issue, storetext.FarSideError(cause.Error()))
	if wrote.status {
		told += fmt.Sprintf(" The status %s was set on the issue all the same.", payload.Status)
	} else {
		told += fmt.Sprintf(" The status %s is not set, so the issue keeps the status it has while the daemon's own record reads %s: the two disagree, and settling that is yours — ask a person with `dispatch ask` to set the status on the issue.",
			payload.Status, payload.Status)
	}
	if payload.Reason != "" {
		if wrote.reason {
			told += " The reason the write posts beside the status is on the issue already, so no one need post it again."
		} else {
			told += fmt.Sprintf(" The reason the write posts beside the status is on no issue. It is %d characters and begins %q; post what a person still needs yourself.",
				utf8.RuneCountInString(payload.Reason), refusedPreview(payload.Reason))
		}
	}
	return record.Notice{Kind: "message-refused", Role: claim.RoleArchitect, Reason: told}
}

func statusRefusalTold(r *outbox, row record.OutboxRow, payload record.StatusWrite, cause error) (func(context.Context, pgx.Tx) error, func(), bool) {
	var failure *statusWriteFailure
	var wrote statusWrites
	if errors.As(cause, &failure) {
		wrote = failure.wrote
	}
	notice := statusWriteRefused(row.Issue, payload, cause, wrote)
	follow := func(ctx context.Context, tx pgx.Tx) error { return r.tellRefusal(ctx, tx, row.Issue, notice) }
	told := func() {
		r.log.Error("outbox status write refused by Dispatch; its architect is told what the issue holds now",
			"row", row.ID, "issue", row.Issue, "status", payload.Status,
			"status_set", wrote.status, "reason_posted", wrote.reason, "error", storetext.FarSideError(cause.Error()))
	}
	return follow, told, false
}

func (r *outbox) tellRefusal(ctx context.Context, tx pgx.Tx, key string, notice record.Notice) error {
	enqueue := func(to string, payload record.OutboxPayload) error {
		row, err := record.NewOutboxRow(to, payload, r.now().UTC())
		if err != nil {
			return err
		}
		return r.records.Enqueue(ctx, tx, row)
	}
	issue, route, err := r.readNoticeRoute(ctx, tx, key, map[string]noticeRoute{})
	if errors.Is(err, errNoticeUnroutable) || err == nil && notice.Kind == "message-refused" && route.root.Lingers() {
		return enqueue(key, notice)
	}
	if err != nil {
		return err
	}
	runs := r.ownerRuns(route.coming)
	var failed error
	reads := func(token claim.Token) bool {
		owner, _ := token.IssueKey()
		run, err := r.records.RoleRun(ctx, tx, token, route.issues[owner], claim.RoleArchitect)
		failed = cmp.Or(failed, err)
		held := r.supervisedClaim(token)
		stop := workflow.ActingStop(run, route.root)
		if slices.ContainsFunc(run.Queued, func(queued record.QueuedSupervise) bool {
			return queued.ID > max(stop, held.StoppedStartRow) && queued.Request.StartsWork()
		}) {
			return true
		}
		return stop == 0 && !held.StopHolds() && !stoppedWithTree(route.root.Lingers(), held) &&
			(runs(token) || owner == route.root.Key && wakesRoot(route.root, held))
	}
	architect := func(issue string) claim.Token {
		token, _ := claim.NewToken(route.project, issue, claim.RoleArchitect)
		return token
	}
	to, payload := key, record.OutboxPayload(notice)
	if !reads(architect(key)) {
		if above := record.OwningIssue(route.project, route.issues, issue, true, reads); above != key && reads(architect(above)) {
			notice.Reason += fmt.Sprintf(" No architect of %[1]s's own runs, so settle what this leaves undone on %[1]s yourself, or ask a person with `dispatch ask`.", key)
			to, payload = above, notice
		}
	}
	if failed != nil {
		return failed
	}
	return enqueue(to, payload)
}

func (r *outbox) retry(ctx context.Context, row record.OutboxRow, cause error) error {
	now := r.nowFor(row.Kind)
	delay := fault.Backoff(row.Attempts)
	if after, _ := githubrest.RetryAfter(cause); after > delay {
		delay = after
	}
	nextAt := now.Add(delay)
	if at, ok := wait.UntilAt(cause); ok && at.After(now) {
		nextAt = at.UTC()
		r.log.Debug("outbox row waits until", "row", row.ID, "kind", row.Kind, "issue", row.Issue, "until", nextAt)
	}
	if undecided := (*notify.UndecidedError)(nil); errors.As(cause, &undecided) && undecided.NotBefore(now).After(nextAt) {
		nextAt = undecided.NotBefore(now)
	}
	return r.retryAt(ctx, row, nextAt, cause)
}

func (r *outbox) retryAt(ctx context.Context, row record.OutboxRow, nextAt time.Time, cause error) error {
	var awaitsPodAt *time.Time
	if errors.Is(cause, runtime.ErrAwaitsPodUpdate) {
		now := r.now().UTC()
		awaitsPodAt = &now
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.recordOwedNotice(ctx, tx, row); err != nil {
			return err
		}
		var undecidedSend undecidedTaskNoticeSend
		if errors.As(cause, &undecidedSend) {
			if err := record.MarkOutboxUndecided(ctx, tx, row); err != nil {
				return err
			}
		}
		if err := r.settleSendFault(ctx, tx, row, cause); err != nil {
			return err
		}
		if errors.Is(cause, errTaskBriefUnread) {
			if err := record.WaitForTaskNoticeBrief(ctx, tx, row); err != nil {
				return err
			}
			if err := r.expediteNextRoleMessage(ctx, tx, row); err != nil {
				return err
			}
		}
		if row.Kind == record.OutboxKindOutstandingDeliveryCheckRead && row.LeaseToken != "" {
			waiting, err := record.HasWaitingFinalizedDeliverySuccessor(ctx, tx, row, r.nowFor(row.Kind))
			if err != nil {
				return err
			}
			if waiting {
				return r.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
			}
		}
		retried, err := r.records.RetryLeasedOutbox(ctx, tx, row.ID, row.LeaseToken, nextAt, cause.Error(), awaitsPodAt)
		if err != nil || !retried {
			return err
		}
		return r.markNoticeFailsForItself(ctx, tx, row, cause)
	}); err != nil {
		return fmt.Errorf("retry outbox row %d: %w", row.ID, err)
	}
	return nil
}

// markNoticeFailsForItself marks what a notice row sends at its next attempt (record's
// MarkNoticeFailsForItself), in the commit that schedules its retry, where its attempt failed for
// what it holds (noticeFailsForItself), so that the later notices to its architect no longer wait
// for it while that stands (earlierNoticeFor). retryAt calls it only where that commit's retry took
// the row: an attempt whose lease was lost or taken by another attempt, or whose row is gone,
// scheduled no retry, and it writes no mark and no log line. The row holds one mark, of what it
// sends next, and the first retry that marks a given state of the row logs it.
func (r *outbox) markNoticeFailsForItself(ctx context.Context, tx pgx.Tx, row record.OutboxRow, cause error) error {
	if !noticeFailsForItself(row, cause) {
		return nil
	}
	first, err := r.records.MarkNoticeFailsForItself(ctx, tx, row.ID)
	if err != nil || !first {
		return err
	}
	pg.OnCommit(ctx, func() {
		r.logger().Warn(noticeFailsForItselfLine, "row", row.ID, "issue", row.Issue, "attempts", row.Attempts+1,
			"error", storetext.FarSideError(cause.Error()))
	})
	return nil
}

const noticeFailsForItselfLine = "outbox notice fails for what it holds: it is retried on its own, " +
	"and the later notices to its architect do not wait for it until it has something else to send"

// noticeFailsForItself says whether a notice row's attempt failed for what the row sent, a failure
// that a later notice to the same architect would not meet: a publish that something on the way to
// the listener refused as too large, with no reason of the listener's (notify.ErrRequestTooLarge; a
// refusal the listener gives a reason for is ErrMessageRefused, which ends the row, or frees the
// close of a task end), or a first publication saved on the row that the row cannot use
// (firstPublishUnreadable). The row is retried on its own, and the notices behind it skip it while
// it would send the same thing again (markNoticeFailsForItself). A refused publish drops the saved
// publication (noteRefusal), so the row's next attempt composes its notice again under a new key.
// That attempt may go, after the notices that passed the row. Once it has saved what it composed,
// the notices behind wait for the row again, until an attempt of it fails for what it holds once
// more. A saved publication the row cannot use stays until a person repairs or clears it. A failure
// that would meet every notice to the architect alike is no such failure: a holder that is gone or
// does not answer, a listener or bus that does not answer, the wake pacing, a read that failed. A
// notice behind such a failure keeps its place.
func noticeFailsForItself(row record.OutboxRow, err error) bool {
	if row.Kind != record.OutboxKindNotice || errors.Is(err, wait.ErrWaiting) {
		return false
	}
	var unreadable firstPublishUnreadable
	return errors.Is(err, notify.ErrRequestTooLarge) || errors.As(err, &unreadable)
}

// messageRefused says whether a row's attempt failed for a refusal of the message itself, which no
// later attempt can change, so the row ends. A notice that the way to its listener refused for its
// length (notify.ErrRequestTooLarge) is no such refusal, also where the refusal is a refusal of the
// message too: it is retried on its own (noticeFailsForItself), as a 413 with no reason of the
// listener's is.
func messageRefused(kind record.OutboxKind, err error) bool {
	if kind == record.OutboxKindReportReturn {
		return errors.Is(err, notify.ErrRefused)
	}
	if kind == record.OutboxKindNotice && errors.Is(err, notify.ErrRequestTooLarge) {
		return false
	}
	var refused notify.ErrMessageRefused
	return (kind.WaitsForRole() || kind == record.OutboxKindAgentMessage) && errors.As(err, &refused)
}

func (r *outbox) execute(ctx context.Context, row record.OutboxRow) error {
	if row.FirstPublishErr != nil {
		return firstPublishUnreadable{fmt.Errorf("outbox row %d: %w", row.ID, row.FirstPublishErr)}
	}
	if row.FirstPublish != nil && row.Kind != record.OutboxKindAgentMessage {
		if err := validateFirstPublish(row, *row.FirstPublish); err != nil {
			return err
		}
	}
	err := r.run(ctx, row)
	if r.effects().RouteWait(row.Kind) && dispatch.NoRoute(err) {
		return wait.Errorf("outbox row %d (%s) of %s waits for a Dispatch that serves the route: %v", row.ID, row.Kind, row.Issue, err)
	}
	return err
}

func (r *outbox) validateCoreOutage(ctx context.Context, _ record.OutboxRow, outage record.CoreOutage) (outboxkit.Verdict, error) {
	var receipt dispatch.OutageReceipt
	var err error
	if outage.Action == "end" {
		receipt, err = r.dispatch.OutageEnd(ctx, outage.Project, outage.Item, outage.Effect)
	} else {
		receipt, err = r.dispatch.OutageJoin(ctx, dispatch.OutageJoin{
			Project: outage.Project, Item: outage.Item, Effect: outage.Effect,
			Kind: outage.Obligation.Kind, Subject: outage.Obligation.Subject, Episode: outage.Obligation.Episode,
			LastError: outage.LastError,
		})
	}
	if err != nil {
		return outboxkit.Verdict{}, err
	}
	switch receipt.Disposition {
	case legion.OutageOnlyRecorded:
		return outboxkit.Verdict{Drop: "Dispatch recorded the outage receipt without applying the effect"}, nil
	case legion.OutageAlreadyRecorded:
		return outboxkit.Verdict{Drop: "Dispatch already recorded this outage effect"}, nil
	}
	return outboxkit.Verdict{}, nil
}

func (r *outbox) run(ctx context.Context, row record.OutboxRow) error {
	if kind, retired := record.RetiredNoticeOf(row); retired {
		r.log.Info("outbox: a queued notice of a kind this daemon no longer sends is settled unsent",
			"row", row.ID, "issue", row.Issue, "notice_kind", kind)
		return nil
	}
	drop, err := r.effects().Run(ctx, row)
	if drop != "" {
		message := "outbox row dropped by its validator"
		if err != nil {
			message = "outbox validator skipped execution; settlement is still owed"
		}
		r.logger().Info(message, "row", row.ID, "kind", row.Kind, "issue", row.Issue, "why", drop)
	}
	return err
}

func (r *outbox) superviseEffect(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, read superviseRead) error {
	done := r.supervise(ctx, row, payload, read)
	var finished *finishedWith
	if done != nil && !errors.As(done, &finished) {
		return done
	}
	if err := r.settleKept(ctx, row, payload, false); err != nil {
		return err
	}
	return done
}

func (r *outbox) stepRecord(ctx context.Context, row record.OutboxRow, value record.StepRecord) error {
	publish := r.publishStepRecord
	if value.PlanRating != nil {
		publish = r.publishStepRating
	}
	if err := publish(ctx, row, value); err != nil {
		return err
	}
	var refused error
	if commits, named := stepCommitsOf(value); named {
		if err := r.publishStepCommits(ctx, row, value, commits); err != nil {
			if !recordRefused(err) {
				return err
			}
			refused = err
		}
	}
	if value.StepExperiment != nil {
		if err := r.publishStepExperiment(ctx, row, value); err != nil {
			if refused != nil {
				return fmt.Errorf("%w; Dispatch refused the record's commits for good before it: %v", err, refused)
			}
			return err
		}
	}
	if refused != nil {
		return &stepCommitsRefused{err: refused}
	}
	return nil
}

func (r *outbox) publishTaskLaunchExecution(ctx context.Context, _ record.OutboxRow, value record.TaskLaunchExecution) error {
	client, ok := r.dispatch.(dispatch.TaskLaunchExecutionClient)
	if !ok {
		return errors.New("Dispatch client cannot write task launch execution")
	}
	return client.PutTaskLaunchExecution(ctx, value.SourceIssue, value.Attempt, value.Launch, value.Execution)
}

type waitDueRead struct {
	task     *taskWaitDelivery
	retained *retainedWaitDelivery
}

func (r *outbox) validateWaitDue(ctx context.Context, row record.OutboxRow, due record.WaitDue) (waitDueRead, outboxkit.Verdict, error) {
	if due.DeclarationEvent != 0 {
		verdict, err := r.validatePersonWaitDue(ctx, row.Issue, due)
		return waitDueRead{}, verdict, err
	}
	task, verdict, err := r.readTaskWaitDue(ctx, row, due)
	if task != nil || verdict.Drop != "" || err != nil {
		return waitDueRead{task: task}, verdict, err
	}
	retained, verdict, err := r.readRetainedWaitDue(ctx, row, due)
	return waitDueRead{retained: retained}, verdict, err
}

func (r *outbox) waitDue(ctx context.Context, row record.OutboxRow, value record.WaitDue, read waitDueRead) error {
	switch {
	case value.DeclarationEvent != 0:
		return r.readAffectedIssue(ctx, row.Issue)
	case read.task != nil:
		return r.deliverTaskWait(ctx, read.task)
	case read.retained != nil:
		return r.deliverRetainedTaskWait(ctx, row, read.retained)
	}
	_, err := intake.ApplyFact(ctx, r.pool, "outbox", "wait-due:"+value.ID,
		intake.WaitDue{Issue: row.Issue, ID: value.ID}, r.handlers...)
	return err
}

func (r *outbox) goalCheckDue(ctx context.Context, row record.OutboxRow, value record.GoalCheckDue) error {
	fact := intake.GoalCheckDue{Issue: row.Issue, Opening: value.Opening, DueAt: value.DueAt}
	_, err := intake.ApplyFact(ctx, r.pool, "outbox", fact.ID(), fact, r.handlers...)
	return err
}

func (r *outbox) publishWorkerEvent(ctx context.Context, row record.OutboxRow, value record.WorkerEvent) error {
	if r.notices == nil {
		return errors.New("worker event executor has no Envoy publisher")
	}
	_, err := r.notices.Publish(ctx, notify.WorkerTopic(r.project), value.Project+" worker event", value, record.OutboxPublishKey(row.ID, row.CreatedAt))
	return err
}

const gatewayClassPace = 5 * time.Second

type callerNotes interface {
	Wake()
}

func (r *outbox) gatewayClass(ctx context.Context, row record.OutboxRow, payload record.GatewayClass) error {
	if r.callers != nil {
		r.callers.Wake()
	}
	if r.marks == nil {
		r.finishGatewayClass(ctx, row, nil)
		return nil
	}
	target := runtime.GatewayClassTarget(payload)
	write, err := r.marks.WriteGatewayClass(ctx, target)
	if err != nil {
		return fmt.Errorf("outbox row %d: write the gateway-class mark of %+v: %w", row.ID, target, err)
	}
	due := r.now().UTC()
	switch write.Outcome {
	case runtime.GatewayClassWritten, runtime.GatewayClassNothingToWrite, runtime.GatewayClassGone:
		r.finishGatewayClass(ctx, row, nil)
		return nil
	case runtime.GatewayClassUnpinned:
	case runtime.GatewayClassRefused:
		due = due.Add(gatewayClassPace)
	default:
		return fmt.Errorf("outbox row %d: the gateway-class write of %+v answered %s, which no run acts on", row.ID, target, write.Outcome)
	}
	target.SandboxUID = write.SandboxUID
	following, err := gatewayClassRow(r.dispatchProject, target, due)
	if err != nil {
		return fmt.Errorf("outbox row %d: the next gateway-class row of %+v: %w", row.ID, target, err)
	}
	r.finishGatewayClass(ctx, row, &following)
	return nil
}

func (r *outbox) finishGatewayClass(ctx context.Context, row record.OutboxRow, following *record.OutboxRow) {
	settling, cancel := settleContext(ctx)
	defer cancel()
	finishing, cancelBudget := context.WithTimeout(settling, gatewayClassFinishBudget)
	defer cancelBudget()
	tries := 1
	if following != nil {
		tries = gatewayClassFinishTries
	}
	finish := func() error {
		attempt := finishing
		if tries > 1 {
			var cancelTry context.CancelFunc
			attempt, cancelTry = context.WithTimeout(finishing, gatewayClassFinishTry)
			defer cancelTry()
		}
		return store.Transact(attempt, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
				return err
			}
			if following == nil {
				return nil
			}
			return r.records.Enqueue(ctx, tx, *following)
		})
	}
	var err error
retry:
	for try := 1; ; try++ {
		err = finish()
		if err == nil || errors.Is(err, record.ErrOutboxLeaseLost) || try == tries || finishing.Err() != nil {
			break
		}
		r.log.Warn("outbox row finish not recorded; trying it again, so the row's follow-up is queued",
			"row", row.ID, "kind", row.Kind, "issue", row.Issue, "try", try, "error", err)
		select {
		case <-finishing.Done():
			break retry
		case <-time.After(gatewayClassFinishPause):
		}
	}
	if err != nil && !errors.Is(err, record.ErrOutboxLeaseLost) {
		r.log.Error("outbox row finish not recorded; it runs again when its lease expires", "row", row.ID, "kind", row.Kind, "issue", row.Issue, "error", err)
	}
}

const (
	gatewayClassFinishTries  = 3
	gatewayClassFinishPause  = 200 * time.Millisecond
	gatewayClassFinishTry    = 1 * time.Second
	gatewayClassFinishBudget = 4 * time.Second
)

func gatewayClassRow(project string, target runtime.GatewayClassTarget, at time.Time) (record.OutboxRow, error) {
	payload := record.GatewayClass(target)
	return record.NewOutboxRow(record.GatewayClassKey(project, payload), payload, at)
}

type statusValidation struct {
	issue   dispatch.Issue
	rule    statusRowRule
	release func()
}

func (r *outbox) validateStatus(ctx context.Context, row record.OutboxRow, payload record.StatusWrite) (read statusValidation, verdict outboxkit.Verdict, err error) {
	if r.dispatch == nil {
		return read, verdict, errors.New("dispatch status executor has no Dispatch client")
	}
	if r.beforeStatusWrite != nil {
		r.beforeStatusWrite(row)
	}
	if payload.Kind != record.CloseStatusRow {
		if read.rule, err = ruleFor(payload.Kind); err != nil {
			return read, verdict, fmt.Errorf("outbox row %d: %w", row.ID, err)
		}
	}
	release := r.issueLocks.Lock(row.Issue)
	defer func() {
		if read.release == nil {
			release()
		}
	}()
	var held bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, err = r.records.OutboxLeased(ctx, tx, row.ID, row.LeaseToken)
		return err
	}); err != nil {
		return read, verdict, fmt.Errorf("read the lease of outbox row %d after its issue's lock: %w", row.ID, err)
	}
	if !held {
		r.log.Info("outbox status write finished without reading or writing Dispatch: its row was dropped, or another lane leased it, while it waited on its issue's lock",
			"row", row.ID, "issue", row.Issue)
		return read, verdict, record.ErrOutboxLeaseLost
	}
	if record.ArchitectDisplayStatus(payload.Status) && payload.Reason == "" {
		return read, outboxkit.Verdict{Drop: "the display status has no reason to post"}, nil
	}
	if !record.ArchitectDisplayStatus(payload.Status) && payload.Kind != record.CloseStatusRow {
		read.issue, err = r.readIssueForStatus(ctx, row, payload.Status)
		if err != nil {
			return read, verdict, fmt.Errorf("read Dispatch issue %s before status write: %w", row.Issue, err)
		}
		proceed, err := read.rule.firstAttempt(ctx, r, row, payload, read.issue)
		if err != nil {
			return read, verdict, err
		}
		if !proceed {
			return read, outboxkit.Verdict{Drop: "the status rule ended the write"}, nil
		}
		if statusMoved(payload, read.issue) {
			return read, outboxkit.Verdict{Drop: "the issue's status moved"}, r.finishWithReason(row, payload)
		}
		over, err := r.overAcceptance(ctx, row, payload, read.issue)
		if err != nil {
			return read, verdict, err
		}
		if over {
			return read, outboxkit.Verdict{Drop: "the acceptance ended"}, r.finishWithReason(row, payload)
		}
	}
	read.release = release
	return read, verdict, nil
}

func (r *outbox) status(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, read statusValidation) error {
	defer read.release()
	if record.ArchitectDisplayStatus(payload.Status) {
		return r.message(ctx, row, record.MessagePost{Body: payload.Reason})
	}
	if payload.Kind == record.CloseStatusRow {
		return r.requestVerifiedClose(ctx, row, payload)
	}
	if payload.Kind == record.HandOverStatusRow {
		return r.writeHandover(ctx, row, payload, read.issue)
	}
	issue, rule := read.issue, read.rule
	var err error
	var refused error
	if payload.Reason != "" {
		if err := r.message(ctx, row, record.MessagePost{Body: payload.Reason}); err != nil {
			if _, permanent := dispatch.PermanentRefusal(err); !permanent {
				return err
			}
			refused = err
		}
		if issue, err = r.readIssueForStatus(ctx, row, payload.Status); err != nil {
			return fmt.Errorf("read Dispatch issue %s after posting the reason of its status write: %w", row.Issue, err)
		}
	}
	if err := r.writeStatus(ctx, row, payload, rule, issue); err != nil {
		return &statusWriteFailure{err: err, wrote: statusWrites{reason: refused == nil && payload.Reason != ""}}
	}
	if refused != nil {
		return &statusWriteFailure{err: refused, wrote: statusWrites{status: true}}
	}
	return nil
}

var closeRequestNamespace = uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-close-request"))

func closeRequestID(project string, row record.OutboxRow, revision int64) string {
	return uuid.NewSHA1(closeRequestNamespace, []byte(fmt.Sprintf("%s/%s/%d/%d", project, row.Issue, row.ID, revision))).String()
}

const closedOutcome = "closed"

// finishedWith is a run that is done, and what its finish adds: a successor of the row, or the check that the stop that
// ended an architect's start still stands. personWait says that such a start carried the word of an ended wait.
type finishedWith struct {
	successor        record.OutboxRow
	settleTaskNotice func(context.Context, pgx.Tx) error
	keepTaskNotice   func(context.Context, pgx.Tx) (bool, error)
	closeHeld        bool
	recheckClose     bool
	stopped          claim.Token
	personWait       bool
}

// errStopLifted keeps a start whose architect's stop was lifted after the stop ended its run. The lift saw the start in
// the outbox and queued no other, so the start runs again.
var errStopLifted = errors.New("the stop that ended this start was lifted meanwhile")

// holdsWaitWord keeps the word of a wait that a run declared in the outbox while a stop of its claim holds: the run's wait
// has ended, so nothing would queue that word again. It answers nil for a word that the wait no longer calls for. The word
// of a wait on a person ends under the stop instead, and the read of the issue after the lift queues it again (keepStop).
func (r *outbox) holdsWaitWord(ctx context.Context, issue string, payload record.SuperviseRequest, token claim.Token) error {
	if payload.WaitID == "" || carriesPersonWait(payload) {
		return nil
	}
	current, err := r.waitTimeCurrent(ctx, issue, token, payload.WaitID)
	if err != nil || !current {
		return err
	}
	return wait.Routine(wait.Errorf("the word that wait %s ended waits until the stop of %s is lifted", payload.WaitID, token))
}

// endsStopped ends the start of an architect that a stop of its claim ended.
func endsStopped(payload record.SuperviseRequest, token claim.Token) error {
	if payload.Role != claim.RoleArchitect {
		return nil
	}
	return &finishedWith{stopped: token, personWait: carriesPersonWait(payload)}
}

// forgetUnsaidWait forgets that the word of an ended wait was queued, where its row ends and the architect was not given it:
// a person stopped the architect, or the issue left the workflow. The read of the issue after that queues the word again, if
// the wait still stands. A word that the architect was given stays known, so it is not said twice.
func forgetUnsaidWait(ctx context.Context, tx pgx.Tx, project string, row record.OutboxRow) error {
	if row.Kind != record.OutboxKindSupervise {
		return nil
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return err
	}
	start, ok := payload.(record.SuperviseRequest)
	if !ok || !carriesPersonWait(start) {
		return nil
	}
	architect, err := claim.NewToken(project, row.Issue, claim.RoleArchitect)
	if err != nil {
		return err
	}
	given, err := store.ClaimWasGivenRow(ctx, tx, architect, row.ID)
	if err != nil || given {
		return err
	}
	return record.NewStore().ForgetProcessed(ctx, tx, personWaitWritten, row.Issue+"/"+start.WaitID)
}

func keepStop(ctx context.Context, tx pgx.Tx, ends *finishedWith, row int64) error {
	var stands bool
	var err error
	if ends.personWait {
		stands, err = store.KeepClaimStop(ctx, tx, ends.stopped)
	} else {
		var stop int64
		stop, err = store.KeepClaimStartStop(ctx, tx, ends.stopped, row)
		stands = stop != 0
	}
	switch {
	case err != nil:
		return err
	case !stands:
		return fmt.Errorf("end the start of claim %s: %w", ends.stopped, errStopLifted)
	}
	return nil
}

func (f *finishedWith) Error() string {
	if f.stopped != "" {
		return fmt.Sprintf("the row's run is done: a stop of %s ended it", f.stopped)
	}
	if f.settleTaskNotice != nil || f.keepTaskNotice != nil {
		return "the task CI notice is ready to settle"
	}
	if f.recheckClose {
		return "the close row's run is done, and its issue needs a new read"
	}
	if f.closeHeld {
		return "the automatic close waits for the reopened root's architect"
	}
	return fmt.Sprintf("the row's run is done, and its finish queues a %s row under its id", f.successor.Kind)
}

func (r *outbox) requestVerifiedClose(ctx context.Context, row record.OutboxRow, payload record.StatusWrite) error {
	if r.requestClose == nil {
		return errors.New("the close request executor has no Dispatch close route")
	}
	asks := !payload.OnlyLooks()
	for range statusWriteReads {
		issue, err := r.dispatch.IssueRow(ctx, row.Issue)
		if err != nil {
			return fmt.Errorf("read Dispatch issue %s before its close request: %w", row.Issue, err)
		}
		if asks {
			asks, err = closeStands(ctx, r, row, payload)
			if err != nil {
				return err
			}
		}
		closed, err := r.closedByRow(ctx, row)
		if err != nil {
			return err
		}
		if closed || !asks || issue.Status == record.DoneStatus {
			r.log.Info("outbox close request asked Dispatch nothing; its reason is posted only where this row had closed the issue",
				"row", row.ID, "issue", row.Issue, "revision", issue.LastSeq, "status", issue.Status, "closed_by_this_row", closed)
			return r.closeTaken(row, payload, closed)
		}
		if payload.Reason == "" && issue.HandedOver && issue.Parent == nil && r.checkAutomaticClose != nil {
			held, recheck, err := r.checkAutomaticClose(ctx, issue)
			if err != nil {
				return err
			}
			if held || recheck {
				return &finishedWith{closeHeld: held, recheckClose: recheck}
			}
		}
		request := dispatch.CloseRequest{RequestID: closeRequestID(r.dispatchProject, row, issue.LastSeq), ExpectedRevision: issue.LastSeq}
		answer, err := r.requestClose(ctx, row.Issue, request)
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && refusal.Code == dispatch.CloseRevisionStale {
			continue
		}
		if err != nil {
			return fmt.Errorf("ask Dispatch to close %s: %w", row.Issue, err)
		}
		closed = answer.Outcome == closedOutcome
		message := closeAnsweredLine + "Dispatch closed the issue at this request, and the daemon takes the close from its event"
		if !closed {
			message = closeAnsweredLine + "another close had closed the issue, and the daemon takes the close from its event"
		}
		r.log.Info(message, "row", row.ID, "issue", row.Issue, "request", request.RequestID, "revision", answer.Revision, "outcome", answer.Outcome)
		return r.closeTaken(row, payload, closed)
	}
	return fmt.Errorf("ask Dispatch to close %s: the issue changed under each of the %d reads this attempt made", row.Issue, statusWriteReads)
}

const closeAnsweredLine = "outbox close request answered: "

func (r *outbox) closedByRow(ctx context.Context, row record.OutboxRow) (bool, error) {
	if r.closeState == nil {
		return false, errors.New("the close request executor has no read of Dispatch's close state")
	}
	state, err := r.closeState(ctx, row.Issue)
	if err != nil {
		return false, fmt.Errorf("read the newest close request of %s: %w", row.Issue, err)
	}
	newest := state.Request
	return newest != nil && newest.Outcome == closedOutcome &&
		newest.RequestID == closeRequestID(r.dispatchProject, row, newest.ExpectedRevision), nil
}

func (r *outbox) closeTaken(row record.OutboxRow, payload record.StatusWrite, closed bool) error {
	if !closed {
		return nil
	}
	return r.finishWithReason(row, payload)
}

func (r *outbox) finishWithReason(row record.OutboxRow, payload record.StatusWrite) error {
	if payload.Reason == "" {
		return nil
	}
	reason, err := record.NewOutboxRow(row.Issue, record.MessagePost{Body: payload.Reason}, r.now().UTC())
	if err != nil {
		return fmt.Errorf("outbox row %d: queue its reason: %w", row.ID, err)
	}
	reason.CreatedAt = row.CreatedAt
	return &finishedWith{successor: reason}
}

func closeRefusalTold(r *outbox, row record.OutboxRow, payload record.StatusWrite, cause error) (func(context.Context, pgx.Tx) error, func()) {
	if payload.OnlyLooks() {
		return nil, func() {
			r.log.Warn("outbox dropped close request could not read whether it had closed the issue; its reason is not posted",
				"row", row.ID, "issue", row.Issue, "reason", refusedPreview(payload.Reason), "error", storetext.FarSideError(cause.Error()))
		}
	}
	told := fmt.Sprintf("Dispatch did not close %s, and the daemon will not ask again: %s. The issue stays open; "+
		"once what blocks the close is gone, ask for the close again.", row.Issue, storetext.FarSideError(cause.Error()))
	if payload.Reason != "" {
		told += fmt.Sprintf(" The reason the close posts is on no issue; it begins %q.", refusedPreview(payload.Reason))
	}
	notice := record.Notice{Kind: "close-refused", Role: claim.RoleArchitect, Reason: told}
	outcome := "its architect is told"
	return func(ctx context.Context, tx pgx.Tx) error {
			asksAgain, err := r.records.CloseRequestBeside(ctx, tx, row, payload.CloseGeneration)
			if err != nil {
				return err
			}
			if asksAgain {
				outcome = "the request queued beside it asks again"
				return nil
			}
			return r.tellRefusal(ctx, tx, row.Issue, notice)
		}, func() {
			r.log.Warn("outbox close request refused by Dispatch; "+outcome, "row", row.ID, "issue", row.Issue,
				"error", storetext.FarSideError(cause.Error()))
		}
}

const statusWriteReads = 3

func (r *outbox) writeStatus(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, rule statusRowRule, read dispatch.Issue) error {
	for range statusWriteReads {
		if read.Status == payload.Status {
			r.log.Info("outbox status write found Dispatch already at its status and wrote nothing",
				"row", row.ID, "issue", row.Issue, "status", payload.Status)
			return nil
		}
		changed, err := r.patchStatus(ctx, row, payload, read)
		if err != nil || !changed {
			return err
		}
		if read, err = r.readIssueForStatus(ctx, row, payload.Status); err != nil {
			return fmt.Errorf("read Dispatch issue %s again after it changed under the status write: %w", row.Issue, err)
		}
		if read.Status == payload.Status {
			r.log.Info("outbox status write found Dispatch already at its status after the issue changed under it",
				"row", row.ID, "issue", row.Issue, "status", payload.Status)
			return nil
		}
		if read.Status != payload.ObservedStatus {
			r.log.Info("outbox status write finished without writing: its issue was moved to another status after the row read it",
				"row", row.ID, "issue", row.Issue, "status", payload.Status, "observed", payload.ObservedStatus, "dispatch", read.Status)
			return nil
		}
		wanted, err := rule.stillWanted(ctx, r, row, payload, read)
		if err != nil || !wanted {
			return err
		}
	}
	return fmt.Errorf("set Dispatch issue %s to %s: it changed under each of the %d reads this attempt made",
		row.Issue, payload.Status, statusWriteReads)
}

var errOwnWriteFenced = errors.New("another status write held the reading, and was fenced")

func (r *outbox) ownWrite(ctx context.Context, row record.OutboxRow, read dispatch.Issue, status, person string, unlanded func(error) bool, write func(record.OwnWriteAsker) error) error {
	asker := record.OwnWriteAsker{Issue: row.Issue, ReadingSeq: read.LastSeq, Status: status, Operation: rowOperation(row)}
	if read.LastSeq < 1 {
		return write(asker)
	}
	if person != "" {
		asker.Requester, asker.Person = record.RequesterPerson, person
		first, err := r.rowFirstReading(ctx, row, status, read.LastSeq)
		if err != nil {
			return err
		}
		if first < read.LastSeq {
			asker.Operation = fmt.Sprintf("%s:%d", asker.Operation, read.LastSeq)
		}
	}
	err := intake.WriteOwnStatus(ctx, r.pool, r.records, intake.OwnWrite{
		Asker:            asker,
		RetakesSameWrite: true,
		DropFailed: func(_ record.OwnWriteAsker, err error) {
			r.log.Warn("outbox could not drop the row of a status write Dispatch refused; the issue's next event past its reading takes it",
				"row", row.ID, "issue", row.Issue, "sequence", read.LastSeq, "error", err)
		},
		Send: func(held record.OwnWriteAsker, recorded bool) (bool, error) {
			err := write(held)
			return err != nil && recorded && unlanded(err), err
		},
	})
	var held *intake.OwnWriteHeld
	if !errors.As(err, &held) {
		return err
	}
	if err := intake.FenceOwnWrite(ctx, r.dispatch, held.Held); err != nil {
		return err
	}
	r.log.Info("outbox status write found another unsettled status write at its reading, fenced it, and reads the issue again",
		"row", row.ID, "issue", row.Issue, "status", status, "sequence", read.LastSeq, "held", held.Held.Status, "requester", string(held.Held.Requester),
		"operation", held.Held.Operation)
	return errOwnWriteFenced
}

func (r *outbox) patchStatus(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (bool, error) {
	person := ""
	if payload.Kind == record.PersonHandoverStatusRow && payload.ApprovalSeq > 0 {
		var err error
		person, err = r.handoverApprover(ctx, row, payload.ApprovalSeq, read)
		if err != nil {
			return false, err
		}
		if person == "" {
			r.log.Info("outbox: the approval no longer authorizes the handover", "row", row.ID, "issue", row.Issue, "approval", payload.ApprovalSeq)
			return false, nil
		}
	}
	err := r.ownWrite(ctx, row, read, payload.Status, person, dispatch.Unlanded, func(asker record.OwnWriteAsker) error {
		if person == "" {
			written, err := r.dispatch.SetStatusAt(ctx, read, payload.Status)
			if err != nil {
				return err
			}
			return r.landUnkeyedWrite(ctx, asker, payload.Status, written)
		}
		written, err := r.dispatch.SetStatusAtKeyed(ctx, read, payload.Status, asker.Operation)
		if err != nil {
			return err
		}
		return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.LandOwnWriteAsker(ctx, tx, asker, written.LastSeq)
		})
	})
	if err == nil {
		return false, nil
	}
	var refusal *dispatch.Error
	if !errors.Is(err, errOwnWriteFenced) && (!errors.As(err, &refusal) || refusal.Code != "ISSUE_CHANGED") {
		return false, fmt.Errorf("set Dispatch issue %s to %s: %w", row.Issue, payload.Status, err)
	}
	return true, nil
}

func (r *outbox) landUnkeyedWrite(ctx context.Context, asker record.OwnWriteAsker, status string, written dispatch.Issue) error {
	if r.pool == nil || asker.ReadingSeq < 1 || (written.Status != "" && written.Status != status) {
		return nil
	}
	landed := max(written.LastSeq, asker.ReadingSeq+1)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), outboxSettleTimeout)
	defer cancel()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.LandOwnWriteAsker(ctx, tx, asker, landed)
	}); err != nil {
		return fmt.Errorf("record that Dispatch took the status write of %s at sequence %d: %w", asker.Issue, asker.ReadingSeq, err)
	}
	return nil
}

func (r *outbox) readIssueForStatus(ctx context.Context, row record.OutboxRow, status string) (dispatch.Issue, error) {
	issue, err := r.dispatch.IssueRow(ctx, row.Issue)
	if err != nil || issue.Status != status {
		return issue, err
	}
	return issue, r.landEarlierReadings(ctx, row, status, issue.LastSeq)
}

func (r *outbox) earlierReadings(ctx context.Context, row record.OutboxRow, status string, below int64) ([]record.OwnWriteAsker, error) {
	if r.pool == nil || below < 1 {
		return nil, nil
	}
	operation := rowOperation(row)
	var earlier []record.OwnWriteAsker
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		earlier, err = r.records.OwnWriteAskersBelow(ctx, tx, row.Issue, below)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the earlier status writes of %s below sequence %d: %w", row.Issue, below, err)
	}
	return slices.DeleteFunc(earlier, func(asker record.OwnWriteAsker) bool {
		return (asker.Operation != operation && !strings.HasPrefix(asker.Operation, operation+":")) || asker.Status != status
	}), nil
}

func rowOperation(row record.OutboxRow) string {
	return fmt.Sprintf("legion:outbox:%d", row.ID)
}

func (r *outbox) earlierAttemptReached(ctx context.Context, row record.OutboxRow, status string, read dispatch.Issue) (int64, error) {
	from, err := r.rowFirstReading(ctx, row, status, read.LastSeq)
	if err != nil {
		return 0, err
	}
	if from < 1 || from >= read.LastSeq {
		return 0, nil
	}
	// The first event that shows the status settles the answer, so the read stops there and asks
	// Dispatch for no later page of the range: a later page that Dispatch cannot answer cannot hold
	// back a write that already landed.
	var reached int64
	if err := dispatch.EachEventBetween(ctx, r.dispatch, row.Issue, from, read.LastSeq, func(_ int64, event json.RawMessage) (bool, error) {
		seq, err := intake.StatusReachedBetween([]json.RawMessage{event}, from, read.LastSeq, status)
		if err != nil {
			return false, err
		}
		reached = seq
		return reached == 0, nil
	}); err != nil {
		return 0, fmt.Errorf("read the events of %s after sequence %d, the reading of this row's first attempt, up to %d: %v", row.Issue, from, read.LastSeq, err)
	}
	if reached == 0 {
		return 0, nil
	}
	return reached, r.landEarlierReadings(ctx, row, status, reached)
}

func (r *outbox) rowFirstReading(ctx context.Context, row record.OutboxRow, status string, reading int64) (int64, error) {
	earlier, err := r.earlierReadings(ctx, row, status, reading)
	if err != nil {
		return 0, err
	}
	if len(earlier) > 0 && earlier[0].ReadingSeq < reading {
		reading = earlier[0].ReadingSeq
	}
	return r.firstReading(ctx, row, reading)
}

func (r *outbox) firstReading(ctx context.Context, row record.OutboxRow, reading int64) (int64, error) {
	if r.pool == nil || reading < 1 {
		return reading, nil
	}
	var first int64
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		first, err = r.records.KeepFirstReading(ctx, tx, row.ID, row.LeaseToken, reading)
		return err
	}); err != nil {
		return 0, fmt.Errorf("keep the reading of the first attempt of outbox row %d: %w", row.ID, err)
	}
	return first, nil
}

func (r *outbox) landEarlierReadings(ctx context.Context, row record.OutboxRow, status string, shown int64) error {
	earlier, err := r.earlierReadings(ctx, row, status, shown)
	if err != nil {
		return err
	}
	type landing struct {
		asker record.OwnWriteAsker
		at    int64
	}
	var landings []landing
	for _, asker := range earlier {
		if asker.LandedSeq > 0 {
			continue
		}
		at := shown
		if asker.Requester != "" {
			var err error
			if at, err = r.recoverKeyedWrite(ctx, row, asker); err != nil {
				return err
			}
		}
		if at > asker.ReadingSeq {
			landings = append(landings, landing{asker: asker, at: at})
		}
	}
	if len(landings) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), outboxSettleTimeout)
	defer cancel()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, landing := range landings {
			if err := r.records.LandOwnWriteAsker(ctx, tx, landing.asker, landing.at); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("record that Dispatch shows %s at %s past the readings of this row's earlier attempts: %w", row.Issue, status, err)
	}
	return nil
}

func (r *outbox) recoverKeyedWrite(ctx context.Context, row record.OutboxRow, asker record.OwnWriteAsker) (int64, error) {
	answered, err := r.dispatch.SetStatusAtKeyed(ctx, dispatch.Issue{Key: asker.Issue, LastSeq: asker.ReadingSeq}, asker.Status, asker.Operation)
	if err == nil {
		if answered.Status != "" && answered.Status != asker.Status {
			return 0, nil
		}
		return answered.LastSeq, nil
	}
	switch verdict := dispatch.VerdictOf(err); {
	case dispatch.Kept(err) || verdict == dispatch.Refused:
		return 0, nil
	case verdict == dispatch.Committed:
		return r.committedWriteSeq(ctx, row, asker)
	}
	return 0, fmt.Errorf("read again the keyed status write of %s at sequence %d: %v", asker.Issue, asker.ReadingSeq, err)
}

func (r *outbox) committedWriteSeq(ctx context.Context, row record.OutboxRow, asker record.OwnWriteAsker) (int64, error) {
	settled, landed := false, int64(0)
	if err := dispatch.EachEventBetween(ctx, r.dispatch, asker.Issue, asker.ReadingSeq, 0, func(seq int64, event json.RawMessage) (bool, error) {
		var head struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(event, &head); err != nil {
			return false, fmt.Errorf("the event at sequence %d does not decode: %v", seq, err)
		}
		if !intake.IsIssueEvent(head.Type) {
			return true, nil
		}
		fact, _, err := intake.DecodeDispatchEvent(r.dispatchProject, asker.Issue, event)
		if err != nil {
			return false, fmt.Errorf("the %s event at sequence %d does not decode: %v", head.Type, seq, err)
		}
		issue, ok := fact.(intake.DispatchIssue)
		if !ok {
			return true, nil
		}
		settled = true
		if intake.OwnStatusEvent(issue, asker.Status) {
			landed = seq
			return false, nil
		}
		r.log.Warn("outbox status write's key is committed with no answer, and the first issue event past its reading is not the daemon's write of its status; it lands nothing",
			"row", row.ID, "issue", asker.Issue, "sequence", asker.ReadingSeq, "status", asker.Status, "event", seq)
		return false, nil
	}); err != nil {
		return 0, fmt.Errorf("read the events of %s after sequence %d, where Dispatch committed the keyed status write with no answer: %v", asker.Issue, asker.ReadingSeq, err)
	}
	if !settled {
		return 0, fmt.Errorf("Dispatch committed the keyed status write of %s at sequence %d with no answer, and holds no issue event past that reading yet", asker.Issue, asker.ReadingSeq)
	}
	return landed, nil
}

func (r *outbox) handoverApprover(ctx context.Context, row record.OutboxRow, seq int64, read dispatch.Issue) (string, error) {
	if seq > read.LastSeq {
		return "", fmt.Errorf("read %s at sequence %d before applying its approval at %d", row.Issue, read.LastSeq, seq)
	}
	events, err := r.dispatch.EventsAfter(ctx, row.Issue, seq-1)
	if err != nil {
		return "", fmt.Errorf("read the approval of %s at sequence %d: %w", row.Issue, seq, err)
	}
	if len(events) == 0 || read.PrimaryArtifactID == "" {
		return "", nil
	}
	fact, _, err := intake.DecodeDispatchEvent(r.dispatchProject, row.Issue, events[0])
	if err != nil {
		return "", err
	}
	approval, ok := fact.(intake.DispatchArtifact)
	if !ok || approval.Mark.Seq != seq || approval.ArtifactID != read.PrimaryArtifactID || !approval.PersonApproval() {
		return "", nil
	}
	change, err := intake.NewestStatusChange(events[1:], read.LastSeq)
	if err != nil || change != nil {
		return "", err
	}
	return approval.Actor.ID, nil
}

type statusRowRule interface {
	firstAttempt(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (proceed bool, err error)
	stillWanted(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (bool, error)
	refused(r *outbox, row record.OutboxRow, payload record.StatusWrite, cause error) (follow func(context.Context, pgx.Tx) error, told func(), dropsFence bool)
}

func ruleFor(kind record.StatusRowKind) (statusRowRule, error) {
	switch kind {
	case record.OrdinaryStatusRow:
		return ordinaryRule{}, nil
	case record.PersonHandoverStatusRow:
		return personHandoverRule{}, nil
	case record.HandOverStatusRow:
		return handOverRule{}, nil
	default:
		return nil, fmt.Errorf("status row kind %q has no rule", kind)
	}
}

func statusMoved(payload record.StatusWrite, issue dispatch.Issue) bool {
	return issue.Status != payload.ObservedStatus && issue.Status != payload.Status
}

func (r *outbox) overAcceptance(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, shown dispatch.Issue) (bool, error) {
	if payload.Kind != record.OrdinaryStatusRow ||
		payload.Status == shown.Status {
		return false, nil
	}
	var holds func(record.Issue) bool
	switch shown.Status {
	case workflow.PhaseStatus(phase.Retro):
		holds = record.Accepted
	case record.DoneStatus:
		holds = record.ClosedByItsRecord
	default:
		return false, nil
	}
	recorded, err := r.recordedIssue(ctx, row.Issue)
	if err != nil {
		return false, fmt.Errorf("judge the status write of %s against its acceptance or close: %w", row.Issue, err)
	}
	if recorded == nil || !holds(*recorded) {
		return false, nil
	}
	r.log.Info("outbox status write finished without writing: the daemon records the acceptance or the close Dispatch shows",
		"row", row.ID, "issue", row.Issue, "status", payload.Status, "dispatch", shown.Status, "phase", recorded.Phase, "recorded", recorded.Status)
	return true, nil
}

type ordinaryRule struct{}

func (ordinaryRule) firstAttempt(context.Context, *outbox, record.OutboxRow, record.StatusWrite, dispatch.Issue) (bool, error) {
	return true, nil
}

func (ordinaryRule) stillWanted(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (bool, error) {
	return r.statusStillWanted(ctx, row, payload, read)
}

func (ordinaryRule) refused(r *outbox, row record.OutboxRow, payload record.StatusWrite, cause error) (func(context.Context, pgx.Tx) error, func(), bool) {
	return statusRefusalTold(r, row, payload, cause)
}

type personHandoverRule struct{}

func (personHandoverRule) firstAttempt(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (bool, error) {
	if statusMoved(payload, issue) {
		_, err := r.earlierAttemptReached(ctx, row, payload.Status, issue)
		return err == nil, err
	}
	return r.personHandoverStands(ctx, row, payload.Status, issue)
}

func (personHandoverRule) stillWanted(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (bool, error) {
	return r.personHandoverStands(ctx, row, payload.Status, read)
}

func (personHandoverRule) refused(r *outbox, row record.OutboxRow, payload record.StatusWrite, cause error) (func(context.Context, pgx.Tx) error, func(), bool) {
	return statusRefusalTold(r, row, payload, cause)
}

type handOverRule struct{}

func (handOverRule) firstAttempt(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (proceed bool, err error) {
	defer func() {
		if err == nil && !proceed {
			r.forgetHandoverRead(row.ID)
		}
	}()
	if statusMoved(payload, issue) {
		return false, r.dropHandover(ctx, row.Issue, payload)
	}
	if holds, err := r.handOverHolds(ctx, row, payload); err != nil || !holds {
		return false, err
	}
	return true, nil
}

func (r *outbox) writeHandover(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (err error) {
	defer func() {
		if err == nil {
			r.forgetHandoverRead(row.ID)
		}
	}()
	if issue.Status == payload.Status && issue.HandedOver {
		return r.consumeHandover(ctx, row, payload, issue)
	}
	if err := r.ownWrite(ctx, row, issue, payload.Status, "", dispatch.Unlanded, func(record.OwnWriteAsker) error { return r.dispatch.HandOver(ctx, issue, payload.Status) }); err != nil {
		return fmt.Errorf("hand Dispatch issue %s to Legion as %s: %w", row.Issue, payload.Status, err)
	}
	return r.consumeHandover(ctx, row, payload, issue)
}

func (handOverRule) stillWanted(_ context.Context, _ *outbox, row record.OutboxRow, _ record.StatusWrite, _ dispatch.Issue) (bool, error) {
	return false, fmt.Errorf("outbox row %d: a hand-over attempt uses its own write and settlement, not the status retry rule", row.ID)
}

func (handOverRule) refused(r *outbox, row record.OutboxRow, payload record.StatusWrite, _ error) (func(context.Context, pgx.Tx) error, func(), bool) {
	follow := func(ctx context.Context, tx pgx.Tx) error {
		return r.records.DeleteHandoverAt(ctx, tx, row.Issue, payload.HandOverTree, payload.HandOverLinger)
	}
	told := func() {
		r.forgetHandoverRead(row.ID)
		r.log.Warn("outbox hand-over refused by Dispatch; its fence is dropped and the child is not handed to Legion",
			"row", row.ID, "issue", row.Issue, "tree", payload.HandOverTree, "linger", payload.HandOverLinger)
	}
	return follow, told, true
}

func closeStands(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite) (bool, error) {
	if payload.CloseGeneration == 0 {
		return true, nil
	}
	issue, err := r.recordedIssue(ctx, row.Issue)
	if err != nil {
		return false, fmt.Errorf("judge the close queued for %s: %w", row.Issue, err)
	}
	if issue != nil && issue.Generation != payload.CloseGeneration {
		r.log.Info("outbox close request will ask for no close: the issue was taken back into the workflow in a generation of its own",
			"row", row.ID, "issue", row.Issue, "closed", payload.CloseGeneration, "recorded", issue.Generation)
		return false, nil
	}
	return true, nil
}

func (r *outbox) personHandoverStands(ctx context.Context, row record.OutboxRow, status string, issue dispatch.Issue) (bool, error) {
	if !issue.HandedOver {
		// An earlier attempt that Dispatch took before the label went lands before the row finishes, so an
		// approval read before that write cannot pass the gate before intake applies its event.
		if _, err := r.earlierAttemptReached(ctx, row, status, issue); err != nil {
			return false, err
		}
		r.log.Info("outbox: a person's handover is not written; the label is gone", "row", row.ID, "issue", row.Issue)
		return false, nil
	}
	if issue.Status == status {
		return true, nil
	}
	reached, err := r.earlierAttemptReached(ctx, row, status, issue)
	if err != nil || reached == 0 {
		return err == nil, err
	}
	r.log.Info("outbox: a person's handover is not written again; Dispatch showed it after an earlier attempt read the issue, and the issue moved since",
		"row", row.ID, "issue", row.Issue, "status", status, "reached", reached, "dispatch", issue.Status)
	return false, nil
}

func (r *outbox) statusStillWanted(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (bool, error) {
	left := record.OutOfWorkflow(read.Status)
	if !left {
		issue, err := r.recordedIssue(ctx, row.Issue)
		if err != nil {
			return false, fmt.Errorf("judge the status write of %s: %w", row.Issue, err)
		}
		left = issue != nil && !workflow.InWorkflow(*issue)
	}
	if left {
		r.log.Info("outbox status write finished without writing: its issue left the workflow while the write was on its way",
			"row", row.ID, "issue", row.Issue, "status", payload.Status, "dispatch", read.Status)
		return false, nil
	}
	return true, nil
}

func (r *outbox) publishGatedSteps(ctx context.Context, payload record.GatedStepsPublish) error {
	if r.dispatch == nil {
		return errors.New("gated steps executor has no Dispatch client")
	}
	if err := r.dispatch.PutGatedSteps(ctx, payload.Project, record.StepNames(payload.Steps)); err != nil {
		return fmt.Errorf("publish the gated steps of %s: %w", payload.Project, err)
	}
	if r.requestRoster != nil {
		r.requestRoster()
	}
	return nil
}

func (r *outbox) publishProjectController(ctx context.Context, project string) error {
	if r.putProjectController == nil {
		return errors.New("project controller publication requires a broker-enabled Dispatch client")
	}
	if project != r.dispatchProject {
		return fmt.Errorf("project controller publication of %s: %w", project, claim.ErrKeyOfAnotherProject)
	}
	var session string
	var revision int64
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		session, revision, err = store.ControllerPublication(ctx, tx, r.project)
		return err
	}); err != nil {
		return err
	}
	publication := dispatch.ProjectControllerPublication{Revision: revision}
	if session != "" {
		publication.StatusSession = &session
		if r.controllerP0 {
			publication.Session = &session
		}
	}
	stored, err := r.putProjectController(ctx, project, publication)
	if err != nil {
		return fmt.Errorf("publish the controller of %s: %w", project, err)
	}
	sameP0 := (publication.Session == nil && stored.Session == nil) ||
		(publication.Session != nil && stored.Session != nil && session == *stored.Session)
	sameStatus := (publication.StatusSession == nil && stored.StatusSession == nil) ||
		(publication.StatusSession != nil && stored.StatusSession != nil && session == *stored.StatusSession)
	if !sameP0 || !sameStatus || stored.Revision == nil || *stored.Revision != revision {
		var sentSession, returnedSession, returnedStatusSession, returnedRevision any
		if publication.Session != nil {
			sentSession = session
		}
		if stored.Session != nil {
			returnedSession = *stored.Session
		}
		if stored.StatusSession != nil {
			returnedStatusSession = *stored.StatusSession
		}
		if stored.Revision != nil {
			returnedRevision = *stored.Revision
		}
		r.log.Warn("Dispatch kept a different project controller publication", "project", project,
			"sent_session", sentSession, "returned_session", returnedSession,
			"sent_status_session", session, "returned_status_session", returnedStatusSession,
			"sent_revision", revision, "returned_revision", returnedRevision)
	}
	return nil
}

func (r *outbox) publishDesignGates(ctx context.Context, payload record.DesignGatesPublish) error {
	if r.dispatch == nil {
		return errors.New("design gates executor has no Dispatch client")
	}
	gates := make([]dispatch.DesignGateDocument, len(payload.Gates))
	for i, gate := range payload.Gates {
		gates[i] = dispatch.DesignGateDocument{Step: string(gate.Step), ArtifactID: gate.ArtifactID, Holds: gate.Holds}
	}
	if err := r.dispatch.PutDesignGates(ctx, payload.Issue, gates, payload.Open); err != nil {
		return fmt.Errorf("publish the design gates of %s: %w", payload.Issue, err)
	}
	return nil
}

func (r *outbox) publishRoleHolders(ctx context.Context, payload record.RoleHoldersPublish) error {
	if r.dispatch == nil {
		return errors.New("role holders executor has no Dispatch client")
	}
	var held []record.RoleHolder
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, err = r.records.RoleHolders(ctx, tx, payload.Issue)
		return err
	}); err != nil {
		return fmt.Errorf("read the role holders of %s: %w", payload.Issue, err)
	}
	holders := make([]dispatch.RoleHolder, len(held))
	for i, holder := range held {
		holders[i] = dispatch.RoleHolder{Role: string(holder.Role), Session: holder.Session, Claim: string(holder.Claim), WorksStep: holder.WorksStep}
	}
	if err := r.dispatch.PutRoleHolders(ctx, payload.Issue, holders); err != nil {
		return fmt.Errorf("publish the role holders of %s: %w", payload.Issue, err)
	}
	return nil
}

func (r *outbox) publishStepRecord(ctx context.Context, row record.OutboxRow, payload record.StepRecord) error {
	if r.dispatch == nil {
		return errors.New("step record executor has no Dispatch client")
	}
	if err := r.dispatch.PutStep(ctx, row.Issue, payload.ID, report.StepWrite{StepRun: stepRunOf(payload)}); err != nil {
		return fmt.Errorf("write the step record %s of %s: %w", payload.ID, row.Issue, err)
	}
	if payload.Reportable && payload.EndedAt == nil && r.prepareReport != nil {
		if machine, ok := r.supervisor.Machine(claim.Token(payload.Agent)); ok {
			r.prepareReport(machine.Claim())
		}
	}
	return nil
}

func (r *outbox) publishStepRating(ctx context.Context, row record.OutboxRow, payload record.StepRecord) error {
	if r.dispatch == nil {
		return errors.New("step record executor has no Dispatch client")
	}
	write := report.StepRatingWrite{StepRun: stepRunOf(payload), Rating: &payload.PlanRating.Rating, RatingReason: &payload.PlanRating.Reason}
	if err := r.dispatch.PutStepRating(ctx, row.Issue, payload.ID, write); err != nil {
		return fmt.Errorf("write the rating of the step record %s of %s: %w", payload.ID, row.Issue, err)
	}
	return nil
}

func (r *outbox) publishStepExperiment(ctx context.Context, row record.OutboxRow, payload record.StepRecord) error {
	if r.dispatch == nil {
		return errors.New("step record executor has no Dispatch client")
	}
	write := report.StepExperimentWrite{StepRun: report.StepRun{StepIdentity: stepIdentityOf(payload)},
		Experiment: &payload.StepExperiment.Experiment, Variant: &payload.StepExperiment.Variant}
	if err := r.dispatch.PutStepExperiment(ctx, row.Issue, payload.ID, write); err != nil {
		return fmt.Errorf("write the variant of the step record %s of %s: %w", payload.ID, row.Issue, err)
	}
	return nil
}

func stepIdentityOf(payload record.StepRecord) report.StepIdentity {
	return report.StepIdentity{Task: &payload.Task, Step: &payload.Step, Kind: &payload.Kind, Role: &payload.Role,
		Type: &payload.Type, Agent: &payload.Agent, Generation: new(int64(payload.Generation))}
}

func stepRunOf(payload record.StepRecord) report.StepRun {
	run := report.StepRun{StepIdentity: stepIdentityOf(payload), Session: payload.Session, Model: payload.Model,
		SetModel: payload.SetModel, Profile: payload.Profile, StartedAt: payload.StartedAt, EndedAt: payload.EndedAt,
		Result: payload.Result, ReturnedTo: payload.ReturnedTo, Report: payload.Report}
	if payload.Answers != nil {
		answers := make([]report.StepAnswerInput, len(*payload.Answers))
		for i, answer := range *payload.Answers {
			answers[i] = report.StepAnswerInput{Model: answer.Model, Calls: int64(answer.Calls)}
		}
		run.Answers = &answers
	}
	if pull := payload.StepPullRequest; pull != nil {
		run.Repo, run.PullRequest = &pull.Repo, &pull.Number
	}
	return run
}

func (r *outbox) publishPlanRecord(ctx context.Context, row record.OutboxRow, payload record.PlanRecord) error {
	if r.dispatch == nil {
		return errors.New("plan record executor has no Dispatch client")
	}
	tasks := make([]report.PlanTaskInput, len(payload.Tasks))
	for i, task := range payload.Tasks {
		tasks[i] = report.PlanTaskInput{ID: task.ID, BlockID: task.BlockID, Steps: task.Steps, Needs: task.Needs}
		if task.Attesters != nil {
			attesters := make([]report.PlanAttester, len(*task.Attesters))
			for j, attester := range *task.Attesters {
				attesters[j] = report.PlanAttester(attester)
			}
			tasks[i].Attesters = &attesters
		}
	}
	plan := report.PlanWrite{Generation: new(int64(payload.Generation)), Source: &payload.Source, Tasks: tasks}
	if document := payload.PlanDocument; document != nil {
		plan.ArtifactID, plan.Version = &document.ArtifactID, &document.Version
	}
	if err := r.dispatch.PutPlan(ctx, row.Issue, payload.ID, plan); err != nil {
		return fmt.Errorf("write the plan record %s of %s: %w", payload.ID, row.Issue, err)
	}
	return nil
}

var errAttestationNoStep = errors.New("the attestation names no step record: no run of its step raised its entry")

func (r *outbox) publishAttestationRecord(ctx context.Context, row record.OutboxRow, payload record.AttestationRecord) error {
	if r.dispatch == nil {
		return errors.New("attestation record executor has no Dispatch client")
	}
	err := errAttestationNoStep
	if payload.Step != "" {
		key := dispatch.AttestationKey{Generation: payload.Generation, Task: payload.Task, Attester: payload.Attester, Place: payload.Place}
		write := report.AttestationWrite{Step: &payload.Step, Entry: &payload.Entry, Attempt: new(int64(payload.Attempt)),
			TaskBlockID: payload.TaskBlockID, AttesterBlockID: payload.AttesterBlockID,
			SourceHead: &payload.SourceHead, ReadHead: &payload.ReadHead, Verdict: &payload.Verdict}
		if payload.Report != "" {
			write.Report = &payload.Report
		}
		err = r.dispatch.PutAttestation(ctx, row.Issue, key, write)
	}
	if err != nil {
		return fmt.Errorf("write the attestation of task %s by %s step %d of %s: %w", payload.Task, payload.Attester, payload.Place, row.Issue, err)
	}
	return nil
}

func recordRefused(err error) bool {
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) {
		return false
	}
	switch refusal.Status {
	case http.StatusNotFound:
		return refusal.Code == dispatch.IssueNotFound || refusal.Code == dispatch.StepNotFound
	case http.StatusBadRequest:
		_, permanent := dispatch.PermanentRefusal(err)
		return permanent
	case http.StatusForbidden:
		return refusal.Code == steprecord.CodeWriter
	case http.StatusConflict:
		return refusal.Code == steprecord.CodeOtherIssue || refusal.Code == steprecord.CodePlanOtherIssue
	}
	return false
}

func (r *outbox) consumeHandover(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) error {
	fact, err := r.handoverFact(ctx, row, payload, read)
	if err != nil {
		return err
	}
	_, err = intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("handover:%s:%d", row.Issue, row.ID), fact, r.handlers...)
	return err
}

func (r *outbox) handoverFact(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (intake.Handover, error) {
	issue := row.Issue
	fact := intake.Handover{Issue: issue, Tree: payload.HandOverTree, Generation: payload.HandOverLinger,
		ResolvedRepo: read.ResolvedRepo, Seq: read.LastSeq}
	move, err := r.handoverTodoMove(ctx, issue, read.LastSeq)
	if err != nil {
		return fact, fmt.Errorf("read the record of the hand-over of %s: %w", issue, err)
	}
	fact.TodoMoveSeq = move
	if r.prepareHandover != nil {
		prepared, err := r.prepareHandover(ctx, fact, r.handoverReadAnswered(row.ID, fact.ResolvedRepo))
		if err != nil {
			return fact, fmt.Errorf("prepare the hand-over of %s: %w", issue, err)
		}
		if prepared.RepositoryRead != nil || prepared.RepositoryRefusalKind == intake.RefusedByGitHub {
			r.markHandoverRead(row.ID, fact.ResolvedRepo)
		}
		fact = prepared
	}
	return fact, nil
}

func (r *outbox) handoverReadAnswered(row int64, repo string) bool {
	r.handoverReadMu.Lock()
	defer r.handoverReadMu.Unlock()
	read, marked := r.handoverRead[row]
	return marked && strings.EqualFold(read, repo)
}

func (r *outbox) markHandoverRead(row int64, repo string) {
	r.handoverReadMu.Lock()
	defer r.handoverReadMu.Unlock()
	if r.handoverRead == nil {
		r.handoverRead = map[int64]string{}
	}
	r.handoverRead[row] = repo
}

func (r *outbox) forgetHandoverRead(row int64) {
	r.handoverReadMu.Lock()
	defer r.handoverReadMu.Unlock()
	delete(r.handoverRead, row)
}

func (r *outbox) handoverTodoMove(ctx context.Context, issue string, read int64) (int64, error) {
	if read <= 0 {
		return 0, nil
	}
	var recorded *record.Issue
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		recorded, err = r.records.Issue(ctx, tx, issue)
		return err
	}); err != nil {
		return 0, err
	}
	if recorded == nil || recorded.StoppedBy != "" || recorded.TodoMoveSeq > 0 && read <= recorded.LastDispatchSeq {
		return 0, nil
	}
	events, err := r.dispatch.EventsAfter(ctx, issue, 0)
	if err == nil {
		var stopped bool
		if stopped, err = intake.StopNoticeBetween(events, recorded.LastDispatchSeq, read); err == nil {
			if stopped {
				return 0, nil
			}
			var move int64
			if move, err = intake.TodoPeriodOpenedUpTo(events, read); err == nil {
				return move, nil
			}
		}
	}
	r.log.Warn("outbox: could not read the event log of a handed-over child for the move that opened its todo; the issue reconcile reads it again",
		"issue", issue, "read", read, "error", err)
	return 0, nil
}

func (r *outbox) handOverHolds(ctx context.Context, row record.OutboxRow, payload record.StatusWrite) (bool, error) {
	var issue, root *record.Issue
	var handover *record.Handover
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(ctx, tx, row.Issue)
		if err != nil || issue == nil {
			return err
		}
		handover, err = r.records.Handover(ctx, tx, row.Issue)
		if err != nil || handover == nil || handover.Cancelled {
			return err
		}
		root, err = r.records.Issue(ctx, tx, handover.Tree)
		return err
	}); err != nil {
		return false, fmt.Errorf("read hand-over of %s: %w", row.Issue, err)
	}
	if handover != nil && handover.Cancelled {
		if err := r.settling(ctx, func(ctx context.Context, tx pgx.Tx) error {
			fence, err := r.records.Handover(ctx, tx, row.Issue)
			if err != nil || fence == nil || !fence.Cancelled {
				return err
			}
			return r.records.DeleteHandoverAt(ctx, tx, row.Issue, payload.HandOverTree, payload.HandOverLinger)
		}); err != nil {
			return false, fmt.Errorf("drop the cancelled hand-over of %s: %w", row.Issue, err)
		}
	}
	if record.HandOverHolds(issue, root, handover, payload) {
		return true, nil
	}
	r.log.Info("outbox hand-over no longer holds; finished without writing", "row", row.ID, "issue", row.Issue,
		"tree", payload.HandOverTree, "linger", payload.HandOverLinger)
	return false, nil
}

func (r *outbox) dropHandover(ctx context.Context, issue string, payload record.StatusWrite) error {
	return r.settling(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.DeleteHandoverAt(ctx, tx, issue, payload.HandOverTree, payload.HandOverLinger)
	})
}

func (r *outbox) settling(ctx context.Context, write func(ctx context.Context, tx pgx.Tx) error) error {
	return store.TransactScoped(ctx, r.pool, "settle an outbox write", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ctx, settle := intake.OpenSettlers(ctx, r.handlers...)
		if err := write(ctx, tx); err != nil {
			return err
		}
		return settle(ctx, tx)
	})
}

func (r *outbox) message(ctx context.Context, row record.OutboxRow, payload record.MessagePost) error {
	_, verdict, err := r.validateMessage(ctx, row, payload)
	if err != nil || verdict.Drop != "" {
		return err
	}
	return r.postMessage(ctx, row, payload)
}

func (r *outbox) validateMessage(ctx context.Context, row record.OutboxRow, _ record.MessagePost) (struct{}, outboxkit.Verdict, error) {
	if r.dispatch == nil {
		return struct{}{}, outboxkit.Verdict{}, errors.New("dispatch message executor has no Dispatch client")
	}
	marker := record.MessageMarker(row.ID)
	posts, err := r.dispatch.NoticeBodiesSince(ctx, row.Issue, row.CreatedAt.Add(-messageReadSkew))
	if err != nil {
		return struct{}{}, outboxkit.Verdict{}, fmt.Errorf("read Dispatch posts for %s: %w", row.Issue, err)
	}
	for _, post := range posts {
		body := strings.TrimRight(post.Body, "\r\n")
		if post.ByWriter && body[strings.LastIndexByte(body, '\n')+1:] == marker {
			r.logger().Info("outbox notice found posted already, so it is not posted again",
				"row", row.ID, "issue", row.Issue, "event", post.Event)
			return struct{}{}, outboxkit.Verdict{Drop: "Dispatch already holds the post"}, nil
		}
	}
	return struct{}{}, outboxkit.Verdict{}, nil
}

func (r *outbox) postMessage(ctx context.Context, row record.OutboxRow, payload record.MessagePost) error {
	var artifactRefusal *dispatchbody.ArtifactRefusal
	if payload.Artifact != nil {
		refusal, err := r.messageArtifact(ctx, row, *payload.Artifact)
		if err != nil {
			return err
		}
		if refusal != nil {
			artifactRefusal = &dispatchbody.ArtifactRefusal{Status: refusal.Status, Code: refusal.Code}
			if err := artifactRefusal.Validate(); err != nil {
				return wait.Errorf("outbox notice %d waits for valid artifact refusal metadata: %v", row.ID, err)
			}
		}
	}
	key := messageKey(r.dispatchProject, row.ID)
	err := r.dispatch.PostNoticeComment(ctx, row.Issue, payload.RawPost(row.ID), key, artifactRefusal)
	var noticeRefusal *dispatch.Error
	if dispatch.NoRoute(err) || (errors.As(err, &noticeRefusal) && noticeRefusal.Code == "NOTICE_ARTIFACT_REFUSAL_INVALID") {
		return wait.Errorf("outbox notice %d waits for Dispatch's notice route: %v", row.ID, err)
	}
	switch dispatch.VerdictOf(err) {
	case dispatch.Landed, dispatch.Committed:
		return nil
	case dispatch.Refused:
		var refusal *dispatch.Error
		if !payload.NoticeFallback && errors.As(err, &refusal) && refusal.Code == dispatch.IdempotencyKeyReused {
			return fmt.Errorf("post Dispatch comment for %s under %s: %v", row.Issue, key, err)
		}
	}
	return fmt.Errorf("post Dispatch comment for %s: %w", row.Issue, err)
}

func messageKey(project string, row int64) string {
	return "legion-" + project + "-outbox-" + strconv.FormatInt(row, 10)
}

func messageDocumentKey(project string, row int64) string {
	return messageKey(project, row) + "-document"
}

func (r *outbox) messageArtifact(ctx context.Context, row record.OutboxRow, artifact record.MessageArtifact) (*dispatch.Error, error) {
	held, err := r.dispatch.Artifacts(ctx, row.Issue)
	if err == nil && slices.ContainsFunc(held, func(document dispatch.Artifact) bool { return document.Slug == artifact.Name }) {
		return nil, nil
	}
	slug, key := "", messageDocumentKey(r.dispatchProject, row.ID)
	if err == nil {
		slug, err = r.dispatch.UploadArtifact(ctx, row.Issue, artifact.Name, artifact.Content, key)
	}
	refusal, permanent := dispatch.PermanentRefusal(err)
	if permanent && refusal.Code == dispatch.IdempotencyKeyReused {
		return nil, fmt.Errorf("put the document %s of a Dispatch comment on %s under %s: %v", artifact.Name, row.Issue, key, err)
	}
	if permanent {
		r.logger().Error("outbox Dispatch comment's document refused by Dispatch; the comment is posted and says so",
			"row", row.ID, "issue", row.Issue, "artifact", artifact.Name, "status", refusal.Status, "code", refusal.Code, "error", err)
		return refusal, nil
	}
	if err != nil {
		return nil, fmt.Errorf("put the document %s of a Dispatch comment on %s: %w", artifact.Name, row.Issue, err)
	}
	if slug != artifact.Name {
		return nil, fmt.Errorf("put the document %s of a Dispatch comment on %s: Dispatch filed it under %s, so the comment's link would name no document", artifact.Name, row.Issue, slug)
	}
	return nil, nil
}

func (r *outbox) wakeRan(row record.OutboxRow, notice record.Notice) {
	architect, _ := claim.NewToken(r.project, row.Issue, claim.RoleArchitect)
	pace := r.supervisor.deps.WakePace
	var waitedFor time.Duration
	if notice.PacedTurns > 0 {
		waitedFor = notice.PacedAt.Sub(notice.PacedFrom)
	}
	fields := append([]any{"claim", string(architect)},
		supervise.WakeRanFields(supervise.WakeCatchUp, true, waitedFor,
			wakepace.Let{At: notice.PacedAt, Queue: wakepace.Second, Turns: notice.PacedTurns, Late: notice.PacedLate}, "", false, pace.Rate, pace.Burst,
			supervise.WakeWait{DueAtJoin: notice.PacedDue, PassedBy: notice.PacedPassedBy, LeftAhead: notice.PacedLeftAhead, RanAt: r.now()})...)
	r.log.Info(supervise.WakeRanMessage, fields...)
}

func (r *outbox) readOrdinaryNotice(ctx context.Context, row record.OutboxRow, payload record.Notice) (noticeValidation, outboxkit.Verdict, error) {
	if r.notices == nil {
		return noticeValidation{}, outboxkit.Verdict{}, errors.New("notice executor has no Envoy publisher")
	}
	if r.supervisor == nil {
		return noticeValidation{}, outboxkit.Verdict{}, errors.New("notice executor has no claim supervisor")
	}
	queued := payload
	drop := func(why string) (noticeValidation, outboxkit.Verdict, error) {
		if err := r.settleTold(ctx, row, queued); err != nil {
			return noticeValidation{}, outboxkit.Verdict{}, err
		}
		return noticeValidation{}, outboxkit.Verdict{Drop: why}, nil
	}
	issue, tree, recomposed, err := r.readNoticeTree(ctx, row, payload)
	if errors.Is(err, errNoticeRowGone) {
		// The row is gone, or this attempt no longer holds its lease: what deleted the row took the
		// end with it, and a row that stands keeps the end for the attempt that holds it or the next.
		taskEndOutcomeOf(ctx).settle()
		r.log.Info("outbox notice finished without publishing: the attempt no longer holds its row's lease, as the row is gone or another attempt took it",
			"row", row.ID, "kind", payload.Kind, "issue", row.Issue)
		return drop("the attempt no longer holds its row's lease")
	}
	if errors.Is(err, errGoalCheckEnded) {
		r.log.Info("outbox goal-check notice finished without publishing: its opening no longer stands",
			"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "opening", payload.GoalCheck.Opening)
		return drop("its goal-check opening no longer stands")
	}
	var superseded changesSuperseded
	if errors.As(err, &superseded) {
		r.log.Info("outbox changes request finished without publishing: the person's approval followed it", "row", row.ID, "issue", row.Issue,
			"version", payload.Version, "approved", superseded.approved)
		return drop("the person's approval followed the changes request")
	}
	if errors.Is(err, errNoticeUnroutable) {
		if taskEndSleeps(ctx, payload, taskEndSleep{cause: "it has no architect: " + err.Error(), level: slog.LevelWarn}) {
			r.log.Error("outbox notice finished undelivered: it has no architect", "row", row.ID, "kind", payload.Kind, "issue", row.Issue, "error", err)
		}
		return drop("it has no architect it can reach")
	}
	if err != nil {
		return noticeValidation{}, outboxkit.Verdict{}, err
	}
	architect, err := noticeArchitect(tree.project, tree.issues, issue, payload, r.ownerRuns(tree.coming))
	if err != nil {
		return noticeValidation{}, outboxkit.Verdict{}, fmt.Errorf("the architect of %s: %w", row.Issue, err)
	}
	if sentTo, ok := taskEndSentTo(row, payload); ok && sentTo != architect {
		return noticeValidation{tree: tree, payload: payload, architect: sentTo, resend: true}, outboxkit.Verdict{}, nil
	}
	var withheld *bool
	if payload.CatchUp != nil {
		unread, err := r.endedUnread(ctx, row, payload)
		if err != nil {
			return noticeValidation{}, outboxkit.Verdict{}, err
		}
		if unread {
			r.log.Info("outbox catch-up finished without publishing: Envoy reported before this send that nobody read it", "row", row.ID, "issue", row.Issue,
				"generation", payload.CatchUp.Generation, "launch", payload.CatchUp.Launch)
			return drop("Envoy reported that nobody read it")
		}
		view, err := r.heldClaim(ctx, nil, architect)
		if err != nil {
			return noticeValidation{}, outboxkit.Verdict{}, err
		}
		held := view.Claim
		if catchUpSuperseded(*payload.CatchUp, held, &issue) {
			if payload.CatchUp.Kept != nil {
				_, told := payload.Published(row.ID)
				if err := r.handOverUntold(ctx, tree.root.Key, row.ID, told); err != nil {
					return noticeValidation{}, outboxkit.Verdict{}, err
				}
			}
			r.log.Info("outbox catch-up finished without publishing: a newer catch-up supersedes it", "row", row.ID, "issue", row.Issue,
				"generation", payload.CatchUp.Generation, "launch", payload.CatchUp.Launch)
			return drop("a newer catch-up supersedes it")
		}
		if !claim.IsTreeRoot(issue.Key, issue.Tree) && !record.InWorkflow(issue) {
			r.log.Info("outbox catch-up finished undelivered: its issue is out of the workflow", "row", row.ID, "issue", row.Issue,
				"status", issue.Status, "phase", issue.Phase, "generation", payload.CatchUp.Generation, "launch", payload.CatchUp.Launch)
			return drop("its issue is out of the workflow")
		}
		if recomposed != nil {
			delivered := *payload.CatchUp
			delivered.CatchUpTree, delivered.Decided = recomposed.tree, recomposed.decided
			payload.CatchUp, payload.Reason = &delivered, recomposed.reason
			withheld = &recomposed.withheld
		}
	}
	if payload.StoppedBy == architect {
		r.log.Info("outbox notice finished without publishing: its architect stopped the task itself",
			"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect)
		return drop("its architect stopped the task itself")
	}
	if recovered, err := r.failedChildRecovered(ctx, tree.project, issue, payload); err != nil {
		return noticeValidation{}, outboxkit.Verdict{}, err
	} else if recovered {
		r.log.Info("outbox notice finished without publishing: the child architect it names started again",
			"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect)
		return drop("the child architect it names started again")
	}
	if payload.OwnerStep != nil {
		runs, err := r.ownerStepRuns(ctx, row.Issue, *payload.OwnerStep)
		if err != nil {
			return noticeValidation{}, outboxkit.Verdict{}, err
		}
		if !runs {
			r.log.Info(ownerStepStaleLine, "row", row.ID, "issue", row.Issue, "architect", architect, "phase", payload.Phase,
				"task", payload.OwnerStep.Task, "place", payload.OwnerStep.Place, "starts", payload.OwnerStep.Starts)
			return drop("the run its owner-step tells ended")
		}
		if row.FirstPublish == nil {
			if payload.Reason, err = withTextInForce(ctx, r.pool, r.records, row.Issue, issue.Generation, issue.Generation, payload.OwnerStep.Task, payload.Reason, nil); err != nil {
				return noticeValidation{}, outboxkit.Verdict{}, fmt.Errorf("read the text of the task of %s's owner-step: %w", row.Issue, err)
			}
		}
		payload.Reason = workflow.WithOwnerAcceptanceGuidance(payload.Reason)
	}
	if read := tree.phaseRead; read != nil && !read.holds {
		r.log.Info("outbox notice finished without publishing: its issue left verifying",
			append([]any{"row", row.ID, "kind", payload.Kind, "issue", row.Issue}, read.fields()...)...)
		return drop("its issue left the phase the notice is of")
	}
	read := noticeValidation{issue: issue, tree: tree, payload: payload, architect: architect, withheld: withheld}
	held, err := r.heldClaim(ctx, nil, architect)
	if err != nil {
		return noticeValidation{}, outboxkit.Verdict{}, err
	}
	read.held = held
	lingers := tree.root.Lingers()
	read.park = stoppedWithTree(lingers, held)
	if lingers && !read.park && held.ProjectReleased() {
		until, starts, err := r.bootStartComing(ctx, held)
		if err != nil {
			return noticeValidation{}, outboxkit.Verdict{}, err
		}
		if starts {
			return noticeValidation{}, outboxkit.Verdict{}, fmt.Errorf("%w: %w", errNoticeWaits, bootStartWait("a notice of "+row.Issue, held, until))
		}
		read.park = true
	}
	if read.park {
		return read, outboxkit.Verdict{}, nil
	}
	if payload.Kind == "carried-gate-opened" && architectEnded(tree, held.State) == "" {
		return drop("the opening of a carried gate asks nothing of its architect")
	}
	if payload.Kind == record.ProductionVerificationEndedNotice {
		launch, err := r.deliveryLaunchOf(ctx, architect)
		if err != nil {
			return noticeValidation{}, outboxkit.Verdict{}, err
		}
		if earlier, _, _ := earlierNoticeFor(tree, architect, r.ownerRuns(tree.coming)); launch.parked || launch.bootStart || earlier != 0 {
			return read, outboxkit.Verdict{}, nil
		}
		key, err := r.sendKey(ctx, row)
		if err != nil {
			return noticeValidation{}, outboxkit.Verdict{}, err
		}
		if err := r.heldBack(ctx, notify.RoleTopicPrefix+string(architect), key); err != nil {
			return read, outboxkit.Verdict{}, nil
		}
		current, err := r.stillOwesVerificationNotice(ctx, row, payload.Reason)
		if err != nil {
			return noticeValidation{}, outboxkit.Verdict{}, err
		}
		if !current {
			return drop("Dispatch no longer reports its list of outstanding checks")
		}
		read.verificationChecked = true
	}
	return read, outboxkit.Verdict{}, nil
}

func (r *outbox) stillOwesVerificationNotice(ctx context.Context, row record.OutboxRow, reason string) (bool, error) {
	current, err := r.verificationNoticeCurrent(ctx, row.Issue, reason)
	var response *dispatch.Error
	if errors.As(err, &response) && (response.Status == http.StatusNotFound || response.Status == http.StatusGone) {
		return false, nil
	}
	return current, err
}

func (r *outbox) deliverNotice(ctx context.Context, row record.OutboxRow, read noticeValidation) error {
	issue, tree, payload, architect, withheld := read.issue, read.tree, read.payload, read.architect, read.withheld
	held := read.held
	if read.resend {
		return r.resendTaskEnd(ctx, row, payload, tree, architect)
	}
	notice, key := payload.Published(row.ID)
	if read.park {
		if err := r.parkDecision(ctx, row.Issue, tree.root.Key, payload, key, row.ID); err != nil {
			return err
		}
		if taskEndSleeps(ctx, payload, taskEndSleep{cause: "its architect stopped with its finished tree", architect: architect, level: slog.LevelInfo}) {
			r.log.Info("outbox notice finished undelivered: its architect stopped with its finished tree",
				"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect, "state", held.State, "stopping", held.Stopping)
		}
		return nil
	}
	launch, err := r.deliveryLaunchOf(ctx, architect)
	if err != nil {
		return err
	}
	var holds error
	switch {
	case launch.parked:
		holds = r.parkedWait(launch.turn, fmt.Sprintf("notice row %d waits for %s's launch, which the wake pacing holds until %s",
			row.ID, architect, launch.turn.UTC().Format(time.RFC3339)))
	case launch.bootStart:
		holds = bootStartWait("a notice of "+row.Issue, launch.view, launch.bootUntil)
	}
	if holds != nil {
		waits := fmt.Errorf("%w: %w", errNoticeWaits, holds)
		if wait.OnlyRoutine(holds) {
			return wait.Routine(waits)
		}
		return waits
	}
	if err := r.waitForEarlierNotice(ctx, row, tree, architect, r.ownerRuns(tree.coming)); err != nil {
		return err
	}
	var withholding *record.Withholding
	if withheld != nil {
		withholding = &record.Withholding{Key: key, Withheld: *withheld}
	}
	dedupeKey, err := r.sendKey(ctx, row)
	if err != nil {
		return err
	}
	var told supervise.Claim
	if payload.OwnerStep != nil {
		view, err := r.heldClaim(ctx, nil, architect)
		if err != nil {
			return err
		}
		told = view.Claim
		if row.FirstPublish == nil && r.ownerStepWorkingCopy != nil {
			reason, placement, err := r.ownerStepWorkingCopy(ctx, issue, told, payload.Reason)
			if err != nil {
				return fmt.Errorf("locate the working copy of %s's owner-step: %w", row.Issue, err)
			}
			switch placement {
			case ownerStepNoHolder:
				return r.noticeAnswered(ctx, row, payload, tree, architect, notify.Published{}, notify.ErrNoHolder)
			case ownerStepWaitsForCheckout:
				if err := r.wakeRootForNotice(ctx, tree, architect); err != nil {
					return fmt.Errorf("start the architect %s for its notice of %s: %w", architect, row.Issue, err)
				}
				return fmt.Errorf("%w: the owner-step of %s waits for the architect %s's receiving checkout", errNoticeWaits, row.Issue, architect)
			}
			payload.Reason, notice.Reason = reason, reason
		}
	}
	if payload.GoalCheck != nil {
		link := tree.goalPlanWords
		if link == "" {
			link = r.goalCheckPlanLink(ctx, row.Issue, tree.goalPlan)
		}
		if link != "" {
			var current *record.GoalCheck
			if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				current, err = r.records.GoalCheckOf(ctx, tx, row.Issue)
				return err
			}); err != nil {
				return err
			}
			if current == nil || current.Opening != payload.GoalCheck.Opening {
				r.log.Info("outbox goal-check notice finished without publishing: its opening no longer stands",
					"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "opening", payload.GoalCheck.Opening)
				return nil
			}
		}
		payload.Reason = workflow.GoalCheckReason(row.Issue, link)
		notice.Reason = payload.Reason
	}
	topic := notify.RoleTopicPrefix + string(architect)
	if err := r.heldBack(ctx, topic, dedupeKey); err != nil {
		if err := r.stampRefusedTaskEnd(ctx, row); err != nil {
			return err
		}
		return r.noticeAnswered(ctx, row, payload, tree, architect, notify.Published{}, err)
	}
	composed := record.FirstPublish{Message: noticeSummary(payload.Kind, row.Issue), DedupeKey: dedupeKey}
	if payload.Kind == record.ProductionVerificationEndedNotice && !read.verificationChecked {
		current, err := r.stillOwesVerificationNotice(ctx, row, payload.Reason)
		if err != nil {
			return err
		}
		if !current {
			r.log.Info("outbox verification notice finished without publishing: Dispatch no longer reports its list of outstanding checks",
				"row", row.ID, "issue", row.Issue)
			return nil
		}
	}
	if payload.Kind == record.ProductionVerificationEndedNotice || isTaskEnd(payload) {
		composed.Topic = topic
	}
	if r.claimByCommand(held.Claim) {
		notice.Reason = claim.CommandWords(notice.Reason)
	}
	first, sent, err := r.firstPublish(ctx, row, composed, notice, withholding, nil)
	if err != nil {
		return err
	}
	if first.Topic != "" {
		topic = first.Topic
	}
	if err := store.KeepPublishedNoticeKey(ctx, r.pool, first.DedupeKey); err != nil {
		return fmt.Errorf("keep the key of the notice for %s before its publish: %w", row.Issue, err)
	}
	taken, published := r.sendPublication(ctx, row, topic, first, sent, false, nil)
	if published == nil && payload.OwnerStep != nil {
		if err := r.ownerStepTold(ctx, row, *payload.OwnerStep, told, architect, taken); err != nil {
			return err
		}
	}
	return r.noticeAnswered(ctx, row, payload, tree, architect, taken, published)
}

type roleMessageRead struct {
	conflict     conflictNoticeRead
	check        *record.TaskCheckFailure
	originalRole string
	role         string
	launch       store.SavedTaskLaunch
	saved        *dispatch.WorkflowSnapshot
	legacy       bool
}

func (r *outbox) validateRoleMessage(ctx context.Context, row record.OutboxRow, payload record.RoleMessage) (roleMessageRead, outboxkit.Verdict, error) {
	if r.notices == nil {
		return roleMessageRead{}, outboxkit.Verdict{}, errors.New("role message executor has no Envoy publisher")
	}
	if payload.Conflict != nil {
		conflict, verdict, err := r.validateConflictNotice(ctx, row, payload)
		return roleMessageRead{conflict: conflict}, verdict, err
	}
	read := roleMessageRead{originalRole: payload.Role, role: payload.Role, check: row.TaskCheckFailure, legacy: row.TaskCheckFailure == nil}
	if row.FirstPublish != nil {
		read.originalRole = cmp.Or(row.FirstPublish.QueuedRole, read.originalRole)
	}
	if read.legacy {
		if parsed, ok := workflow.ReadTaskCheckFailureMessage(row.Issue, payload.Body); ok {
			read.check = &parsed
		}
	}
	if first := row.FirstPublish; first != nil && first.TaskNoticeTarget.Session != "" {
		if read.check == nil {
			return read, outboxkit.Verdict{}, errors.New("the saved CI notice target has no failed check")
		}
		snapshot, pull, err := r.readTaskCheckPull(ctx, row, read.originalRole, *read.check)
		if err != nil {
			return read, taskCheckFailureVerdict(err), err
		}
		read.saved = &snapshot
		if first.TaskNoticeTarget.Attempt != "" {
			return read, outboxkit.Verdict{}, nil
		}
		if err := r.checkTaskFailureStillOwed(ctx, row, read.originalRole, *read.check, snapshot); err != nil {
			return read, taskCheckFailureVerdict(err), err
		}
		if read.check.Attempt == "" && snapshot.Plan != nil && !taskMergerRuns(snapshot, pull) {
			_, named, err := selectTaskCheckFailureRecipient(ctx, r.pool, r.notices, snapshot, pull, read.check.Check)
			if err != nil {
				return read, outboxkit.Verdict{}, err
			}
			if named.Session != "" && named.EndedAt == nil && named.ExecutionEndedAt == nil {
				seen, err := r.taskCheckInLaunchBrief(ctx, named, *read.check)
				if err != nil && !errors.Is(err, errTaskBriefUnread) {
					return read, outboxkit.Verdict{}, err
				}
				if seen {
					done := finishTaskNotice(row, record.TaskNoticeTarget{
						TaskLaunch: named.TaskLaunch, BindingID: named.BindingID, Session: named.Session, Role: string(named.Claim),
					})
					return read, outboxkit.Verdict{Drop: "the current task launch already received the failure"}, done
				}
			}
		}
		return read, outboxkit.Verdict{}, nil
	}
	if read.check == nil {
		return read, outboxkit.Verdict{}, nil
	}
	role, launch, err := r.taskCheckFailureDelivery(ctx, row, read.originalRole, *read.check, read.legacy)
	read.role, read.launch = role, launch
	return read, taskCheckFailureVerdict(err), err
}

func taskCheckFailureVerdict(err error) outboxkit.Verdict {
	var finished *finishedWith
	if errors.As(err, &finished) {
		return outboxkit.Verdict{Drop: "the failure no longer owes this role message"}
	}
	return outboxkit.Verdict{}
}

func (r *outbox) roleMessage(ctx context.Context, row record.OutboxRow, payload record.RoleMessage, read roleMessageRead) error {
	if payload.Conflict != nil {
		return r.deliverConflictNotice(ctx, row, payload, read.conflict)
	}
	originalRole, check, legacy := read.originalRole, read.check, read.legacy
	payload.Role = read.role
	launch := read.launch
	if first := row.FirstPublish; first != nil && first.TaskNoticeTarget.Session != "" {
		target := first.TaskNoticeTarget
		var targetReleased bool
		if target.Attempt != "" {
			if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				targetReleased, err = releaseTaskNoticeTarget(ctx, tx, row, target)
				return err
			}); err != nil {
				return err
			}
		}
		if !targetReleased {
			if check == nil {
				return errors.New("the saved CI notice target has no failed check")
			}
			if target.Attempt != "" {
				if err := r.checkTaskFailureStillOwed(ctx, row, originalRole, *check, *read.saved); err != nil {
					return err
				}
			}
			_, err := r.sendPublication(ctx, row, notify.RoleTopicPrefix+target.Role, *first,
				json.RawMessage(first.Payload), false, nil)
			vacant := errors.Is(err, notify.ErrNoHolder) && errors.Is(err, notify.ErrPublishRefused)
			if target.Attempt == "" && check.Attempt == "" && (vacant || errors.Is(err, errTaskNoticeHeldByAnotherSession)) {
				released, releaseErr := r.releaseReportedTaskNotice(ctx, row, target, *read.saved)
				if releaseErr != nil {
					return releaseErr
				}
				if released {
					return wait.Routine(wait.Errorf("the CI notice for %s will choose a new recipient after its producer ended: %w", row.Issue, err))
				}
			}
			if errors.Is(err, notify.ErrNoHolder) || errors.Is(err, notify.ErrRefused) {
				return wait.Routine(wait.Errorf("the CI notice for %s waits for its holder: %w", row.Issue, err))
			}
			if err != nil {
				return fmt.Errorf("retry CI notice to %s: %w", target.Session, err)
			}
			if target.Attempt == "" {
				return nil
			}
			return finishTaskNotice(row, target)
		}
		released := *first
		released.TaskNoticeTarget = record.TaskNoticeTarget{}
		row.FirstPublish = &released
		if check != nil {
			var err error
			payload.Role, launch, err = r.taskCheckFailureDelivery(ctx, row, originalRole, *check, legacy)
			if err != nil {
				return err
			}
		}
	}
	var selected *record.TaskCheckFailure
	chooseRecipient := !legacy && check.Attempt == "" && row.FirstPublish == nil
	if chooseRecipient && launch.Attempt != "" {
		choice := *check
		choice.Task, choice.Attempt = launch.Task, launch.Attempt
		selected = &choice
	}
	var target record.TaskNoticeTarget
	if chooseRecipient && launch.Session == "" {
		holder, err := r.notices.RoleHolder(ctx, payload.Role)
		if err != nil {
			return err
		}
		if holder.State == notify.StateUnresponsive {
			return wait.Errorf("%s's role message for %s waits for its unresponsive holder: %w", row.Issue, payload.Role, notify.ErrHolderUnresponsive)
		}
		if holder.Session == "" || holder.State != notify.StateLive || holder.Gone {
			return wait.Routine(wait.Errorf("%s's role message for %s waits for its holder: %w", row.Issue, payload.Role, notify.ErrNoHolder))
		}
		target = record.TaskNoticeTarget{Session: holder.Session, Role: payload.Role}
	}
	var heldBy int64
	var recipientRole claim.Role
	if r.supervisor != nil {
		older, err := r.olderRoleMessageQueued(ctx, row, payload.Role, check, cmp.Or(launch.Session, target.Session))
		if err != nil {
			return err
		}
		if older {
			return wait.Routine(wait.Errorf("%s's role message for %s waits for an older role message to the role, which is still in the outbox",
				row.Issue, payload.Role))
		}
		held, err := r.heldClaim(ctx, nil, claim.Token(payload.Role))
		if err != nil {
			return err
		}
		recipientRole = held.Claim.Role
		if err := r.awaitsBootStart(ctx, held, row.Issue+"'s role message for "+payload.Role); err != nil {
			return err
		}
		if heldBy, err = r.heldMessageOwed(ctx, row, held); err != nil {
			return err
		}
		if heldBy != 0 {
			if turn, parked := parkedLaunch(held); parked {
				return r.parkedWait(turn, fmt.Sprintf("%s's role message for %s, held by pause %d, waits for the role's launch, which the wake pacing holds until %s",
					row.Issue, payload.Role, heldBy, turn.UTC().Format(time.RFC3339)))
			}
		}
	}
	if launch.Session != "" {
		target = record.TaskNoticeTarget{
			TaskLaunch: launch.TaskLaunch, BindingID: launch.BindingID,
			Session: launch.Session, Role: payload.Role,
		}
		if check != nil {
			told, err := r.taskCheckInLaunchBrief(ctx, launch, *check)
			if err != nil {
				return err
			}
			if told {
				return finishTaskNotice(row, target)
			}
		}
	}
	taken, err := r.sendAttemptTo(ctx, row, notify.RoleTopicPrefix+payload.Role, payload.Body, payload.Body,
		false, []claim.Role{recipientRole}, launch.Launch, target, selected)
	if _, over := unreadEnd(taken, err); over {
		return nil
	}
	if errors.Is(err, notify.ErrHolderUnresponsive) {
		return wait.Errorf("%s's role message for %s waits for its holder, whose session is %s: %w",
			row.Issue, payload.Role, notify.StateUnresponsive, err)
	}
	if heldBy != 0 && errors.Is(err, notify.ErrNoHolder) {
		return wait.Routine(wait.Errorf("%s's role message for %s, held by pause %d, waits for the role's session to hold its topic: %w",
			row.Issue, payload.Role, heldBy, err))
	}
	var refused notify.ErrRefusedByHolder
	var denied notify.ErrPublishDenied
	switch {
	case errors.Is(err, notify.ErrNoHolder):
		if check != nil {
			open, readErr := r.issueInWorkflow(ctx, row.Issue)
			if readErr != nil {
				return readErr
			}
			if open {
				return wait.Routine(wait.Errorf("%s's role message for %s waits for its holder: %w", row.Issue, payload.Role, err))
			}
			return discardTaskCheckFailure(row, originalRole, *check)
		}
		r.log.Info("outbox role message finished undelivered: its role has no live holder, or its claim records a session it does not hold",
			"row", row.ID, "issue", row.Issue, "role", payload.Role, "error", err)
		return nil
	case errors.As(err, &refused):
		r.log.Info("outbox role message finished undelivered: its role's holder does not advertise the delivery mode",
			"row", row.ID, "issue", row.Issue, "role", payload.Role, "holder", refused.Holder)
		if check != nil {
			return discardTaskCheckFailure(row, originalRole, *check)
		}
		return nil
	case errors.As(err, &denied):
		r.log.Error("outbox role message finished undelivered: the listener's own NATS grant denied the forward",
			"row", row.ID, "issue", row.Issue, "role", payload.Role, "denial", denied.Message)
		if check != nil {
			return discardTaskCheckFailure(row, originalRole, *check)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("publish %s's message to role %s: %w", row.Issue, payload.Role, err)
	}
	if target.Attempt != "" {
		return finishTaskNotice(row, target)
	}
	return nil
}

func (r *outbox) olderRoleMessageQueued(ctx context.Context, row record.OutboxRow, role string, check *record.TaskCheckFailure, session string) (bool, error) {
	read := func(session string) (bool, error) {
		return store.ReadOnly(ctx, r.pool, "read the older role messages", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return r.records.OlderRoleMessageQueued(ctx, tx, row.Issue, role, check, row.ID, session)
		})
	}
	older, err := read(session)
	if err != nil || !older || session != "" {
		return older, err
	}
	holder, err := r.notices.RoleHolder(ctx, role)
	if err != nil || holder.Session == "" || holder.Gone {
		return older, err
	}
	return read(holder.Session)
}

func (r *outbox) releaseReportedTaskNotice(ctx context.Context, row record.OutboxRow, target record.TaskNoticeTarget, snapshot dispatch.WorkflowSnapshot) (bool, error) {
	var reported []string
	for _, attempt := range snapshot.Attempts {
		if attempt.Report != nil {
			reported = append(reported, attempt.ID)
		}
	}
	if len(reported) == 0 {
		return false, nil
	}
	var released bool
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		undecided, err := r.records.UndecidedBefore(ctx, tx, row.ID)
		if err != nil {
			return err
		}
		ended, err := store.ReportedTaskNoticeEnded(ctx, tx, row.Issue, claim.Token(target.Role), target.Session, reported, undecided)
		if err != nil || !ended {
			return err
		}
		if err := record.ClearFirstTaskNoticePublish(ctx, tx, row); err != nil {
			return err
		}
		released = true
		return nil
	})
	return released, err
}

func (r *outbox) pinnedNoticeSessionExists(ctx context.Context, target record.TaskNoticeTarget) (bool, error) {
	if target.Attempt != "" || r.readNoticeSession == nil {
		return true, nil
	}
	registration, err := r.readNoticeSession(ctx, target.Session)
	return registration.Registered && !registration.Gone, err
}

var errTaskBriefUnread = errors.New("waits for its task brief to be read")

func (r *outbox) taskCheckInLaunchBrief(ctx context.Context, launch store.SavedTaskLaunch, check record.TaskCheckFailure) (bool, error) {
	if launch.ProcessGeneration == 0 || r.supervisor == nil || r.supervisor.store == nil {
		return false, nil
	}
	worker, found, err := r.supervisor.store.ClaimOfProject(ctx, r.project, launch.Claim)
	if err != nil {
		return false, fmt.Errorf("read the claim of %s for its CI notice: %w", launch.Claim, err)
	}
	if !found || worker.Session != launch.Session || worker.Generation != launch.ProcessGeneration {
		return false, nil
	}
	if brief := worker.Pending; brief != nil && brief.TaskLaunch != nil && *brief.TaskLaunch == launch.TaskLaunch &&
		brief.TaskLaunchProof == launch.TaskLaunchProof && !brief.Relaunch() &&
		!brief.ConfirmedAt.IsZero() && (brief.Ran || !brief.DeliveredAt.IsZero()) && briefNamesTaskCheck(launch.Issue, brief.Task, check) {
		return true, nil
	}
	client, ok := r.dispatch.(dispatch.TaskLaunchTextClient)
	if !ok || !r.claimByCommand(worker) {
		return false, nil
	}
	word, err := client.TaskLaunchText(ctx, launch.TaskLaunch, launch.Session, launch.TaskLaunchProof)
	var refused *dispatch.Error
	if errors.As(err, &refused) {
		switch refused.Code {
		case "RUN_REPORT_CONFLICT", "RUN_REPORT_FORBIDDEN", "RUN_REPORT_NOT_FOUND":
			return false, nil
		}
	}
	if err != nil {
		return false, fmt.Errorf("read the task brief for the CI notice to %s: %w", launch.Session, err)
	}
	brief := word.TaskText
	if !word.Eligible || brief == nil || brief.BoundAt == nil {
		return false, nil
	}
	text := brief.Text
	if text == "" {
		text, err = store.ReadOnly(ctx, r.pool, "read the reserved task brief", func(ctx context.Context, tx pgx.Tx) (string, error) {
			return r.records.PreparedTaskBrief(ctx, tx, launch.BindingID)
		})
		if err != nil {
			return false, err
		}
	}
	if !briefNamesTaskCheck(launch.Issue, text, check) {
		return false, nil
	}
	if brief.ReadAt == nil || brief.ReadAt.IsZero() {
		return false, wait.Routine(wait.Errorf("the CI notice for %s %w by %s on task %s", launch.Issue, errTaskBriefUnread, launch.Session, launch.Task))
	}
	return true, nil
}

func briefNamesTaskCheck(issue, text string, check record.TaskCheckFailure) bool {
	for paragraph := range strings.SplitSeq(text, "\n\n") {
		told, ok := workflow.ReadTaskCheckFailureMessage(issue, paragraph)
		if ok && told.Check == check.Check && told.Head == check.Head && told.Pull == check.Pull &&
			strings.EqualFold(told.Repository, check.Repository) {
			return true
		}
	}
	return false
}

func finishTaskNotice(row record.OutboxRow, target record.TaskNoticeTarget) *finishedWith {
	return &finishedWith{keepTaskNotice: func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return releaseTaskNoticeTarget(ctx, tx, row, target)
	}}
}

func releaseTaskNoticeTarget(ctx context.Context, tx pgx.Tx, row record.OutboxRow, target record.TaskNoticeTarget) (bool, error) {
	released, err := store.TaskLaunchCanReleaseNotice(ctx, tx, store.SavedTaskLaunch{
		TaskLaunch: target.TaskLaunch, TaskLaunchProof: claim.TaskLaunchProof{BindingID: target.BindingID}, Session: target.Session,
	})
	if err != nil || !released {
		return false, err
	}
	return true, record.ClearTaskNoticeTarget(ctx, tx, row)
}

func (r *outbox) readTaskCheckPull(ctx context.Context, row record.OutboxRow, role string, check record.TaskCheckFailure) (dispatch.WorkflowSnapshot, dispatch.WorkflowPull, error) {
	client, ok := r.dispatch.(interface {
		WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error)
	})
	if !ok {
		return dispatch.WorkflowSnapshot{}, dispatch.WorkflowPull{}, errors.New("cannot read Dispatch's current pull request for a task CI notice")
	}
	snapshot, err := client.WorkflowSnapshot(ctx, row.Issue)
	if dispatch.Missing(err) {
		return dispatch.WorkflowSnapshot{}, dispatch.WorkflowPull{}, discardTaskCheckFailure(row, role, check)
	}
	if err != nil {
		return dispatch.WorkflowSnapshot{}, dispatch.WorkflowPull{}, err
	}
	at := slices.IndexFunc(snapshot.PullRequests, func(pull dispatch.WorkflowPull) bool {
		return pull.State == "open" && pull.Number == check.Pull && strings.EqualFold(pull.Repository, check.Repository) && pull.Head == check.Head
	})
	if !snapshot.Open || at < 0 {
		return dispatch.WorkflowSnapshot{}, dispatch.WorkflowPull{}, discardTaskCheckFailure(row, role, check)
	}
	return snapshot, snapshot.PullRequests[at], nil
}

func (r *outbox) checkTaskFailureStillOwed(ctx context.Context, row record.OutboxRow, role string, check record.TaskCheckFailure, snapshot dispatch.WorkflowSnapshot) error {
	if !taskCheckStillFails(snapshot, check) {
		if first := row.FirstPublish; first != nil && first.TaskNoticeTarget.Session != "" {
			if !first.TaskNoticeTarget.WaitingForFailure {
				if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					return record.WaitForTaskNoticeFailure(ctx, tx, row)
				}); err != nil {
					return err
				}
			}
			return wait.Routine(wait.Errorf("the CI notice for %s waits for %s to fail again at %s", row.Issue, check.Check, check.Head))
		}
		return discardTaskCheckFailure(row, role, check)
	}
	return nil
}

func (r *outbox) currentTaskCheckFailure(ctx context.Context, row record.OutboxRow, role string, check record.TaskCheckFailure) (dispatch.WorkflowSnapshot, dispatch.WorkflowPull, error) {
	snapshot, pull, err := r.readTaskCheckPull(ctx, row, role, check)
	if err == nil {
		err = r.checkTaskFailureStillOwed(ctx, row, role, check, snapshot)
	}
	return snapshot, pull, err
}

func (r *outbox) taskCheckFailureDelivery(ctx context.Context, row record.OutboxRow, oldRole string, check record.TaskCheckFailure, legacy bool) (string, store.SavedTaskLaunch, error) {
	snapshot, pull, err := r.currentTaskCheckFailure(ctx, row, oldRole, check)
	if err != nil {
		return "", store.SavedTaskLaunch{}, err
	}
	discard := discardTaskCheckFailure(row, oldRole, check)
	var launch store.SavedTaskLaunch
	role := oldRole
	switch {
	case !legacy && check.Attempt == "":
		if row.FirstPublish != nil || snapshot.Plan == nil || taskMergerRuns(snapshot, pull) {
			return role, launch, nil
		}
		var fallback claim.Role
		fallback, launch, err = selectTaskCheckFailureRecipient(ctx, r.pool, r.notices, snapshot, pull, check.Check)
		if err == nil && launch.Attempt == "" {
			if launch.Claim != "" {
				holder, err := r.notices.RoleHolder(ctx, string(launch.Claim))
				if err != nil {
					return "", store.SavedTaskLaunch{}, err
				}
				if holder.Session != "" && !holder.Gone && (holder.State == notify.StateLive || holder.State == notify.StateUnresponsive) {
					return string(launch.Claim), launch, nil
				}
				launch.Claim = ""
			}
			role, err = r.taskCheckFailureRoleDelivery(ctx, row.Issue, fallback)
		}
	case !legacy && taskCheckAttemptCurrent(snapshot, check):
		launch, _, err = store.LatestTaskLaunch(ctx, r.pool, row.Issue, check.Task, check.Attempt)
		if launch.Attempt == "" && err == nil {
			launch.Attempt = check.Attempt
		}
	default:
		if snapshot.Plan == nil || taskMergerRuns(snapshot, pull) {
			return "", store.SavedTaskLaunch{}, discard
		}
		var selected claim.Role
		selected, launch, err = selectTaskCheckFailureRecipient(ctx, r.pool, r.notices, snapshot, pull, check.Check)
		if err == nil && launch.Attempt == "" {
			if !legacy {
				if row.FirstPublish == nil && selected == claim.RoleArchitect {
					forget := discard.settleTaskNotice
					discard.settleTaskNotice = func(ctx context.Context, tx pgx.Tx) error {
						if err := forget(ctx, tx); err != nil {
							return err
						}
						_, err := queueTaskCheckFailure(ctx, tx, r.records, row.Issue, pull, check.Check, selected, launch, r.now())
						return err
					}
				}
				return "", store.SavedTaskLaunch{}, discard
			}
			role, err = r.taskCheckFailureRoleDelivery(ctx, row.Issue, selected)
		}
	}
	if err != nil {
		return "", store.SavedTaskLaunch{}, err
	}
	if launch.Attempt != "" && (launch.EndedAt != nil || launch.ExecutionEndedAt != nil || launch.Session == "") {
		return "", store.SavedTaskLaunch{}, wait.Routine(wait.Errorf("the CI notice for %s waits for a session of task attempt %s", row.Issue, launch.Attempt))
	}
	if launch.Claim != "" {
		role = string(launch.Claim)
	}
	if role == "" {
		return "", store.SavedTaskLaunch{}, discard
	}
	return role, launch, nil
}

func taskCheckStillFails(snapshot dispatch.WorkflowSnapshot, check record.TaskCheckFailure) bool {
	return slices.ContainsFunc(snapshot.Checks, func(set dispatch.WorkflowCheckSet) bool {
		return set.Head == check.Head && strings.EqualFold(set.Repository, check.Repository) &&
			slices.ContainsFunc(set.Checks, func(candidate dispatch.WorkflowCheck) bool {
				return candidate.ID == check.Check && workflow.CIFailed(candidate.State, candidate.Reason, candidate.CI)
			})
	})
}

func taskCheckAttemptCurrent(snapshot dispatch.WorkflowSnapshot, check record.TaskCheckFailure) bool {
	attempt, found := taskAttemptOf(snapshot, check.Attempt)
	return found && attempt.TaskKey == check.Task && attempt.Current && attempt.Report == nil &&
		slices.ContainsFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
			return slot.Key == check.Task && slot.Attempt == check.Attempt && !slot.Cancelled && slot.ClosedAt == nil
		})
}

func (r *outbox) taskCheckFailureRoleDelivery(ctx context.Context, issueKey string, role claim.Role) (string, error) {
	worker, err := store.ReadOnly(ctx, r.pool, "read the CI notice's role worker", func(ctx context.Context, tx pgx.Tx) (claim.Token, error) {
		issue, err := r.records.Issue(ctx, tx, issueKey)
		if err != nil || issue == nil || !record.InWorkflow(*issue) {
			return "", err
		}
		return taskCheckFailureRoleWorker(ctx, tx, r.records, *issue, role)
	})
	return string(worker), err
}

func discardTaskCheckFailure(row record.OutboxRow, role string, check record.TaskCheckFailure) *finishedWith {
	return &finishedWith{settleTaskNotice: func(ctx context.Context, tx pgx.Tx) error {
		return workflow.ForgetTaskCheckFailure(ctx, tx, row.Issue, check.Repository, check.Head, check.Check, claim.Token(role))
	}}
}

func (r *outbox) heldMessageOwed(ctx context.Context, row record.OutboxRow, view supervise.ClaimView) (int64, error) {
	if row.HeldByPause == 0 || view.Issue == "" || view.Gone() || view.Over || view.StopHolds() {
		return 0, nil
	}
	pause, err := r.trees.StoppedByAPause(ctx, view.Token)
	if err != nil {
		return 0, err
	}
	starting := view.BootRelaunchOwed || view.WakeWaiting != nil && supervise.StartsProcess(view.WakeWaiting.Kind)
	restartingTask := view.EndKeptTask && !view.ProcessEndedAt().IsZero()
	if pause == 0 && view.RunsNothing() && !starting && !restartingTask {
		return 0, nil
	}
	if pause == 0 || view.RunsNothing() {
		if coming, err := r.issueInWorkflow(ctx, view.Issue); err != nil || !coming {
			return 0, err
		}
	}
	if pause != 0 {
		return pause, nil
	}
	return row.HeldByPause, nil
}

func (r *outbox) issueInWorkflow(ctx context.Context, key string) (bool, error) {
	issue, err := r.recordedIssue(ctx, key)
	if err != nil || issue == nil {
		return false, err
	}
	root, err := r.root(ctx, *issue)
	if err != nil || root == nil {
		return false, err
	}
	return pods.InWorkflowNotLingering(issue.Standing(), root.Standing(), record.OutOfWorkflow), nil
}

func (r *outbox) validatePhaseEnded(ctx context.Context, row record.OutboxRow, payload record.PhaseEnded) (keptRoleMessageRead, outboxkit.Verdict, error) {
	if r.notices == nil {
		return keptRoleMessageRead{}, outboxkit.Verdict{}, errors.New("phase-ended executor has no Envoy publisher")
	}
	token, err := record.ClaimOrOwn(r.project, row.Issue, payload.Role, payload.Claim)
	if err != nil {
		return keptRoleMessageRead{}, outboxkit.Verdict{}, fmt.Errorf("the %s of %s: %w", payload.Role, row.Issue, err)
	}
	fields := []any{"row", row.ID, "issue", row.Issue, "role", payload.Role, "from", payload.From, "to", payload.To}
	read, verdict, err := r.readKeptRoleMessage(ctx, row, token, keptRoleMessage{
		what: "the phase-ended message", subject: "the end of " + row.Issue + "'s " + string(payload.From) + " phase",
		who: "the role", after: "the phase ended", took: "the message", role: payload.Role, message: payload.Message(row.Issue),
		kept: "outbox phase-ended message finished: it is kept for the role's next holder", fields: fields,
		over: func(_ context.Context, _ pgx.Tx, issue record.Issue, _ *record.RunRetro) (string, error) {
			if issue.WaitsOnChildren() {
				return "", nil
			}
			return issue.Key + " no longer waits on its children", nil
		},
	})
	return r.keptRoleMessageDrop(read, verdict, err, "outbox phase-ended message")
}

func (r *outbox) phaseEnded(ctx context.Context, row record.OutboxRow, _ record.PhaseEnded, read keptRoleMessageRead) error {
	_, _, err := r.keptRoleMessageDrop(read, outboxkit.Verdict{}, r.publishKeptToRole(ctx, row, read), "outbox phase-ended message")
	return err
}

func (r *outbox) retireStoppedTask(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue, token claim.Token) error {
	machine, release, found, err := r.supervisor.MachineOf(ctx, token)
	if err != nil {
		return fmt.Errorf("read claim %s: %w", token, err)
	}
	if !found {
		return nil
	}
	defer release()
	retired, err := machine.RetireStoppedTask(ctx, payload.Phase, payload.Generation, payload.Entry)
	if err != nil {
		return fmt.Errorf("retire the %s task of %s's %s: %w", payload.Phase, row.Issue, payload.Role, err)
	}
	r.log.Info("outbox retired the task of a stopped phase", "row", row.ID, "issue", issue.Key, "role", payload.Role,
		"phase", payload.Phase, "entry", payload.Entry, "held", retired)
	return nil
}

func (r *outbox) retireLookTask(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue, token claim.Token) error {
	machine, release, found, err := r.supervisor.MachineOf(ctx, token)
	if err != nil {
		return fmt.Errorf("read claim %s: %w", token, err)
	}
	if !found {
		r.log.Info("outbox look retirement finished without acting: the store holds no claim of the check's role", "row", row.ID,
			"issue", issue.Key, "role", payload.Role, "look", payload.CheckLook)
		return nil
	}
	defer release()
	look := supervise.CheckLook{Look: payload.CheckLook, OpenedAt: payload.CheckOpenedAt}
	retired, err := machine.RetireLookTask(ctx, look, payload.Reported)
	if err != nil {
		return fmt.Errorf("retire the task of look %d of %s's production check from its %s: %w", payload.CheckLook, row.Issue, payload.Role, err)
	}
	r.log.Info("outbox ran the retirement of an ended production check look's task", "row", row.ID, "issue", issue.Key, "role", payload.Role,
		"look", payload.CheckLook, "reported", payload.Reported, "retired", retired)
	return nil
}

func (r *outbox) validateHookPrompt(ctx context.Context, row record.OutboxRow, payload record.HookPrompt) (keptRoleMessageRead, outboxkit.Verdict, error) {
	if r.notices == nil {
		return keptRoleMessageRead{}, outboxkit.Verdict{}, errors.New("hook prompt executor has no Envoy publisher")
	}
	token, err := record.ClaimOrOwn(r.project, row.Issue, payload.Role, payload.Claim)
	if err != nil {
		return keptRoleMessageRead{}, outboxkit.Verdict{}, fmt.Errorf("the %s of %s: %w", payload.Role, row.Issue, err)
	}
	return r.readKeptRoleMessage(ctx, row, token, keptRoleMessage{
		what: "the hook prompt", subject: "the " + payload.Hook + " hook's prompt for " + row.Issue,
		who: "the " + string(payload.Role), after: "the hook fired", took: "it", role: payload.Role, message: payload.Message(row.Issue),
		kept:   "outbox hook prompt finished: it is kept for the role's next holder",
		fields: []any{"row", row.ID, "issue", row.Issue, "hook", payload.Hook, "role", payload.Role, "claim", string(token), "count", payload.Count},
		over: func(ctx context.Context, tx pgx.Tx, issue record.Issue, change *record.RunRetro) (string, error) {
			finished, err := r.finishedStepSince(ctx, tx, issue, change, token, row.CreatedAt)
			if err != nil || !finished {
				return "", err
			}
			return fmt.Sprintf("the %s finished a run of its step that started after the hook fired", payload.Role), nil
		},
	})
}

func (r *outbox) hookPrompt(ctx context.Context, row record.OutboxRow, _ record.HookPrompt, read keptRoleMessageRead) error {
	return r.publishKeptToRole(ctx, row, read)
}

func (r *outbox) validateCapPrompt(ctx context.Context, row record.OutboxRow, payload record.CapPrompt) (keptRoleMessageRead, outboxkit.Verdict, error) {
	if r.notices == nil {
		return keptRoleMessageRead{}, outboxkit.Verdict{}, errors.New("cap prompt executor has no Envoy publisher")
	}
	fields := []any{"row", row.ID, "issue", row.Issue, "role", payload.Role, "claim", payload.Claim}
	read, verdict, err := r.readKeptRoleMessage(ctx, row, payload.Claim, keptRoleMessage{
		what: "the task agent's prompt", subject: "the task agent's prompt for " + row.Issue,
		who: "the " + string(payload.Role), after: "the prompt was written", took: "it", role: payload.Role, message: payload.Body,
		kept: "outbox cap prompt finished: it is kept for the role's next holder", fields: fields,
	})
	return r.keptRoleMessageDrop(read, verdict, err, "outbox cap prompt")
}

func (r *outbox) capPrompt(ctx context.Context, row record.OutboxRow, _ record.CapPrompt, read keptRoleMessageRead) error {
	_, _, err := r.keptRoleMessageDrop(read, outboxkit.Verdict{}, r.publishKeptToRole(ctx, row, read), "outbox cap prompt")
	return err
}

func (r *outbox) keptRoleMessageDrop(read keptRoleMessageRead, verdict outboxkit.Verdict, err error, message string) (keptRoleMessageRead, outboxkit.Verdict, error) {
	var ended *keptRoleMessageUndelivered
	if errors.As(err, &ended) {
		r.logUndelivered(message, ended, read.message.fields)
		return read, outboxkit.Verdict{Drop: ended.why}, nil
	}
	return read, verdict, err
}

type updateAskRead struct {
	token   claim.Token
	machine *supervise.Machine
}

func (r *outbox) validateUpdateAsk(ctx context.Context, row record.OutboxRow, payload record.UpdateAsk) (updateAskRead, outboxkit.Verdict, error) {
	if r.notices == nil {
		return updateAskRead{}, outboxkit.Verdict{}, errors.New("update ask executor has no Envoy publisher")
	}
	if r.supervisor == nil {
		return updateAskRead{}, outboxkit.Verdict{}, errors.New("update ask executor has no claim supervisor")
	}
	token, err := payload.ClaimOf(r.project, row.Issue)
	if err != nil {
		return updateAskRead{}, outboxkit.Verdict{}, fmt.Errorf("the %s of %s: %w", payload.Role, row.Issue, err)
	}
	machine, found := r.supervisor.Machine(token)
	view, err := r.heldClaim(ctx, nil, token)
	if err != nil {
		return updateAskRead{}, outboxkit.Verdict{}, err
	}
	if current := view.UpdateRound; !found || current != payload.Round {
		r.updateAskLeftRound(row, payload, token, current)
		return updateAskRead{}, outboxkit.Verdict{Drop: "the claim no longer records its round"}, nil
	}
	return updateAskRead{token: token, machine: machine}, outboxkit.Verdict{}, nil
}

func (r *outbox) publishUpdateAsk(ctx context.Context, row record.OutboxRow, payload record.UpdateAsk, read updateAskRead) error {
	token, machine := read.token, read.machine
	topic := notify.RoleTopicPrefix + string(token)
	fields := []any{"row", row.ID, "issue", row.Issue, "round", payload.Round, "pod", payload.Pod, "claim", string(token), "role", payload.Role, "topic", topic}
	outcome, err := machine.PublishUpdateAsk(ctx, payload.Round, func(ctx context.Context) (bool, error) {
		answer, err := r.publishToRole(ctx, row, topic, payload.Role, payload.Message(row.Issue),
			"outbox update ask finished undelivered: no live session holds the role", fields...)
		return answer == roleReached, err
	})
	switch {
	case errors.Is(err, supervise.ErrMachineBusy):
		return wait.Errorf("the ask of round %s for %s waits for its %s's machine, whose lock is held; nothing is published yet: %w",
			payload.Round, row.Issue, payload.Role, err)
	case err != nil && (outcome == supervise.UpdateAskDelivered || outcome == supervise.UpdateAskAlreadyDelivered):
		return fmt.Errorf("the ask of round %s for %s reached its %s, and the claim write that marks it asked is not made yet: %w",
			payload.Round, row.Issue, payload.Role, err)
	case err != nil:
		return fmt.Errorf("publish the ask of round %s for %s to its %s: %w", payload.Round, row.Issue, payload.Role, err)
	}
	switch outcome {
	case supervise.UpdateAskDelivered:
		r.log.Info("outbox update ask published to the role topic", fields...)
	case supervise.UpdateAskAlreadyDelivered:
		r.log.Info("outbox update ask finished without a publish: an earlier ask of its round reached the role", fields...)
	case supervise.UpdateAskOutOfRound:
		r.updateAskLeftRound(row, payload, token, machine.View().UpdateRound)
	case supervise.UpdateAskSessionEnded:
		r.log.Info("outbox update ask finished without a publish: the claim's session has ended", fields...)
	case supervise.UpdateAskAnswered:
		r.log.Info("outbox update ask finished without a publish: the role has answered its round", fields...)
	}
	return nil
}

func (r *outbox) updateAskLeftRound(row record.OutboxRow, payload record.UpdateAsk, token claim.Token, current string) {
	r.log.Info("outbox update ask finished without a publish: the claim no longer records its round",
		"row", row.ID, "issue", row.Issue, "round", payload.Round, "pod", payload.Pod, "current", current, "claim", string(token), "role", payload.Role)
}

func (r *outbox) workerToken(ctx context.Context, issue string, role claim.Role) (claim.Token, error) {
	token, err := store.ReadOnly(ctx, r.pool, "read the claim that works its step", func(ctx context.Context, tx pgx.Tx) (claim.Token, error) {
		return roleWorkerTx(ctx, tx, r.records, r.project, issue, role)
	})
	if err != nil {
		return "", fmt.Errorf("the %s of %s: %w", role, issue, err)
	}
	return token, nil
}

func roleWorkerTx(ctx context.Context, tx pgx.Tx, records record.Store, project, issue string, role claim.Role) (claim.Token, error) {
	runs, err := records.OpenRuns(ctx, tx, []string{issue})
	if err != nil {
		return "", fmt.Errorf("read the open runs of %s: %w", issue, err)
	}
	return workflow.RoleWorker(project, issue, role, runs)
}

type roleAnswer int

const (
	roleNotReached roleAnswer = iota
	roleReached
	roleUnread
)

func (r *outbox) publishToRole(ctx context.Context, row record.OutboxRow, topic string, role claim.Role, message, noHolder string, fields ...any) (roleAnswer, error) {
	taken, err := r.publishTo(ctx, row, topic, message, message, role)
	if outcome, over := unreadEnd(taken, err); over {
		r.log.Info("outbox message to a role finished with no session told", append(fields, "outcome", outcome)...)
		return roleUnread, nil
	}
	switch {
	case errors.Is(err, notify.ErrNoHolder):
		r.log.Info(noHolder, append(fields, "error", err)...)
		return roleNotReached, nil
	case err != nil:
		return roleNotReached, err
	}
	return roleReached, nil
}

func (r *outbox) controllerNotice(ctx context.Context, row record.OutboxRow, payload record.ControllerNotice) error {
	class, _ := record.ControllerNoticeClass(payload.Kind)
	if class == record.ClassAlert {
		key := "outbox/" + strconv.FormatInt(row.ID, 10) + "/" + strconv.FormatInt(row.CreatedAt.UnixMicro(), 10)
		alert := alertline.Alert{Project: r.dispatchProject, Kind: string(payload.Kind), Issue: row.Issue,
			Role: string(payload.Role), Key: key, Text: alertText(record.Notice(payload))}
		if err := r.alerts.Deliver(ctx, alert); err != nil {
			return fmt.Errorf("deliver the %s alert for %s: %w", payload.Kind, row.Issue, err)
		}
		return nil
	}
	if r.notices == nil {
		return errors.New("controller notice executor has no Envoy publisher")
	}
	role := claim.ControllerToken(r.project)
	if err := r.controllerHolds(ctx, row, role); err != nil {
		return err
	}
	topic := notify.RoleTopicPrefix + string(role)
	key, err := r.sendKey(ctx, row)
	if err != nil {
		return err
	}
	marked := markedNotice{Notice: record.Notice(payload), Origin: noticeOrigin, Class: class, Key: key}
	var taken notify.Published
	if err = r.heldBack(ctx, topic, key); err == nil {
		var first record.FirstPublish
		var sent any
		first, sent, err = r.firstPublish(ctx, row, record.FirstPublish{Message: noticeSummary(payload.Kind, row.Issue), DedupeKey: key}, marked, nil, nil)
		if err == nil {
			if err := store.RetainControllerNotice(ctx, r.pool, r.dispatchProject, row.ID, row.Issue, []byte(first.Payload), r.now()); err != nil {
				return fmt.Errorf("record the controller notice for %s before its publish: %w", row.Issue, err)
			}
			taken, err = r.sendPublication(ctx, row, topic, first, sent, false, []claim.Role{claim.RoleController})
		}
	}
	if outcome, over := unreadEnd(taken, err); over {
		r.log.Info("outbox controller notice finished with no session told",
			"row", row.ID, "issue", row.Issue, "role", role, "outcome", outcome)
		return nil
	}
	switch {
	case errors.Is(err, notify.ErrNoHolder), errors.Is(err, notify.ErrHolderUnresponsive):
		return wait.Errorf("the controller notice for %s waits for a live holder of %s: %w", row.Issue, role, err)
	case err != nil:
		return fmt.Errorf("publish the controller notice for %s to %s: %w", row.Issue, topic, err)
	}
	return nil
}

func alertText(notice record.Notice) string {
	rest := notice
	rest.Kind, rest.Role, rest.Reason = "", "", ""
	if reflect.ValueOf(rest).IsZero() {
		return notice.Reason
	}
	encoded, err := json.Marshal(notice)
	if err != nil {
		return notice.Reason
	}
	return notice.Reason + "\nnotice: " + string(encoded)
}

func (r *outbox) controllerHolds(ctx context.Context, row record.OutboxRow, role claim.Token) error {
	if r.pool == nil || r.records == nil {
		return errors.New("controller notice executor has no store to read the registered controller from")
	}
	var session string
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		session, err = r.records.ControllerSession(ctx, tx, r.dispatchProject)
		return err
	}); err != nil {
		return fmt.Errorf("read the controller session the controller notice for %s is for: %w", row.Issue, err)
	}
	if session == "" {
		return wait.Routine(wait.Errorf("the controller notice for %s waits for a controller to register", row.Issue))
	}
	holder, err := r.notices.RoleHolder(ctx, string(role))
	if err != nil {
		return fmt.Errorf("read the holder of %s before the controller notice for %s: %w", role, row.Issue, err)
	}
	if holder.Session != session || holder.State != notify.StateLive {
		return wait.Errorf("the controller notice for %s waits for controller session %s to hold %s live (%s): sent before then, it reaches no live controller",
			row.Issue, session, role, holderNamed(holder))
	}
	return nil
}

func holderNamed(holder notify.Holder) string {
	if holder.Session == "" {
		return "no holder"
	}
	return fmt.Sprintf("%s names holder %s, %s", holder.Side, holder.Session, holder.State)
}

const stateMessageBound = 900_000

const stateAtLayout = "2006-01-02T15:04:05.000000Z07:00"

func stateEventOf(row record.OutboxRow, payload record.OutboxPayload) (json.RawMessage, string, string, error) {
	var event stateevent.Event
	var project, run string
	switch value := payload.(type) {
	case record.StateChange:
		changes, err := api.StateChangesAt(value.Changes, api.DaemonAPIVersion())
		if err != nil {
			return nil, "", "", fmt.Errorf("outbox row %d: %w", row.ID, err)
		}
		event = stateevent.Event{Kind: "change", Issue: value.Issue, Changes: changes}
		project, run = value.Project, value.Run
	case record.StateAdmission:
		event = stateevent.Event{Kind: "admission", Admission: value.Admission}
		project, run = value.Project, value.Run
	case record.StateBoot:
		version := value.SchemaVersion
		event = stateevent.Event{Kind: "boot", Settings: value.Settings, SchemaVersion: &version}
		project, run = value.Project, value.Run
	default:
		return nil, "", "", fmt.Errorf("outbox row %d is a %T, which is no state event", row.ID, payload)
	}
	event.Seq = row.StateSeq
	encoded, err := json.Marshal(event)
	if err != nil {
		return nil, "", "", fmt.Errorf("encode the state event of outbox row %d: %w", row.ID, err)
	}
	return encoded, project, run, nil
}

func stateCarried(encoded []byte) int {
	return len(encoded) + bytes.Count(encoded, []byte{'"'}) + bytes.Count(encoded, []byte{'\\'})
}

func (r *outbox) stateEvents(ctx context.Context, head record.OutboxRow, payload record.OutboxPayload) error {
	if r.notices == nil {
		return errors.New("state event executor has no Envoy publisher")
	}
	var after []record.OutboxRow
	var published record.StatePublication
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if after, err = r.records.StateRowsAfter(ctx, tx, head); err != nil {
			return err
		}
		published, err = r.records.StatePublication(ctx, tx, head.Issue)
		return err
	}); err != nil {
		return fmt.Errorf("read the state rows committed with outbox row %d: %w", head.ID, err)
	}
	if published.StateID == "" {
		return fmt.Errorf("outbox row %d is a committed state row of %s, and the project's counter holds no store id", head.ID, head.Issue)
	}
	first, project, run, err := stateEventOf(head, payload)
	if err != nil {
		return err
	}
	message := stateevent.Message{Project: project, Run: run, StateID: published.StateID, FirstSeq: head.StateSeq, Seq: head.StateSeq,
		At: head.StateAt.UTC().Format(stateAtLayout), Events: []json.RawMessage{first}}
	frame := message
	frame.Events, frame.More = nil, true
	if len(after) > 0 {
		frame.Seq = after[len(after)-1].StateSeq
	}
	encodedFrame, err := json.Marshal(frame)
	if err != nil {
		return fmt.Errorf("encode the state message of outbox row %d: %w", head.ID, err)
	}
	size := stateCarried(encodedFrame) + stateCarried(first)
	for _, row := range after {
		decoded, err := record.DecodeOutboxPayload(row)
		if err != nil {
			return fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		event, _, _, err := stateEventOf(row, decoded)
		if err != nil {
			return err
		}
		grown := size + 1 + stateCarried(event)
		if grown > stateMessageBound {
			message.More = true
			break
		}
		message.Events, message.Seq, size = append(message.Events, event), row.StateSeq, grown
	}
	summary := fmt.Sprintf("%s state %d-%d", project, message.FirstSeq, message.Seq)
	if _, err := r.notices.Publish(ctx, notify.StateTopic(r.project), summary, message, record.OutboxPublishKey(head.ID, head.CreatedAt)); err != nil {
		return fmt.Errorf("publish the state events %d-%d of %s: %w", message.FirstSeq, message.Seq, project, err)
	}
	finishCtx, cancel := settleContext(ctx)
	defer cancel()
	if err := store.Transact(finishCtx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.FinishStateRows(ctx, tx, head, message.Seq)
	}); err != nil {
		if errors.Is(err, record.ErrOutboxLeaseLost) {
			return nil
		}
		return fmt.Errorf("finish the state events %d-%d of %s once published: %w", message.FirstSeq, message.Seq, project, err)
	}
	return nil
}

func startRetry(token claim.Token, payload record.SuperviseRequest, work supervise.StartWork, row int64) supervise.RequestRetry {
	return supervise.RequestRetry{Claim: token, FreshSession: payload.FreshSession,
		Readmission: readmissionOf(payload), Start: work, Row: row}
}

func readmissionOf(payload record.SuperviseRequest) supervise.Readmission {
	if payload.Readmission == nil {
		return supervise.Readmission{}
	}
	return supervise.Readmission{Issue: payload.Readmission.Issue, Seq: payload.Readmission.Seq}
}

func (r *outbox) finishCheckerWake(row record.OutboxRow, issue string, token claim.Token, reason string) error {
	r.log.Info("outbox checker wake finished without acting", "row", row.ID, "issue", issue,
		"claim", token, "reason", reason)
	return nil
}

func (r *outbox) waitForMarkedMergerStart(ctx context.Context, row record.OutboxRow, issue record.Issue,
	payload record.SuperviseRequest, token claim.Token) error {
	if payload.Op == "start" && payload.Role == claim.RoleMerger && payload.Generation == issue.Generation &&
		payload.Phase == "" && !payload.AfterSignOff && workflowStart(payload) {
		machine, found := r.supervisor.Machine(token)
		var queued bool
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			queued, err = store.SignOffStartQueued(ctx, tx, row.Issue, token, payload.Generation)
			return err
		}); err != nil {
			return err
		}
		markedLaunch := found && machine.SignOffLaunchOwed()
		if queued || markedLaunch {
			return wait.Routine(wait.Until(r.now().UTC().Add(markedMergerStartWait),
				fmt.Sprintf("start row %d of %s waits for the marked merger start to finish its launch", row.ID, issue.Key)))
		}
	}
	return nil
}

func wakeReason(kind, detail string) string {
	switch {
	case kind == "":
		return ""
	case detail == "":
		return "wake " + kind
	default:
		return "wake " + kind + ": " + detail
	}
}

func (r *outbox) owedRowDropped(ctx context.Context, issue string, payload record.SuperviseRequest) error {
	if payload.OwedEffect == 0 {
		return nil
	}
	if err := r.owedDelivered(ctx, issue, core.EffectID(payload.OwedEffect), r.coreTime()); err != nil {
		return fmt.Errorf("tell the workflow core that the outbox is done with the start of %s's %s it owed: %w", issue, payload.Role, err)
	}
	return nil
}

func (r *outbox) readImportedWorkerStart(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) (bool, error) {
	if payload.Op != "start" || payload.Task == "" || payload.PlanTask == "" || payload.Entry <= 0 || payload.Phase == "" ||
		payload.Role == claim.RoleArchitect || payload.Role == claim.RoleMerger || payload.OwnerStep != nil ||
		!workflowStart(payload) || payload.Phase == phase.Retro || payload.RetroRun != 0 || payload.RetroWake || payload.AfterSignOff ||
		payload.WaitID != "" || payload.WakeKind != "" || payload.News || payload.ResumeTask || payload.ResendEntry ||
		payload.FreshSession || payload.Relaunch || payload.RuleResume || payload.Readmission != nil {
		return false, nil
	}
	ready, err := store.ReadOnly(ctx, r.pool, "read the imported task of an older worker start", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var ready bool
		err := tx.QueryRow(ctx, `
			select i.imported_at is not null and i.pending_run is null
				and (i.receipt->>'import_id' = i.import_id::text) is true
				and (i.receipt->>'plan_id' = i.payload->'plan'->>'id') is true
				and not exists (select from task_workflow_import_reports r where r.issue = i.issue and r.receipt is null)
				and 1 = (
					select count(*) from jsonb_array_elements(i.tasks) source
					join lateral jsonb_array_elements(i.payload->'plan'->'tasks') selected
						on selected->>'id' = source->>'id' and selected->>'role' = source->>'role'
					where source->'generation' = to_jsonb($2::bigint) and source->>'legacy_task' = $5 and source->>'role' = $6
						and (not (i.legacy ? 'runs') or exists (
							select from jsonb_array_elements(i.legacy->'runs') run
							where run->'generation' = source->'generation' and run->>'task' = $5 and run->>'kind' = 'step'
								and run->'place' = source->'legacy_place' and run->'entry' = to_jsonb($7::bigint)
								and ($8::text = '' or run->>'claim' = $8)))
				)
			from task_workflow_recovery i
			where i.issue = $1 and i.generation = $2::bigint and exists (
				select from jsonb_array_elements(i.legacy->'outbox') archived
				where archived->'id' = to_jsonb($3::bigint) and archived->>'kind' = 'supervise' and archived->'payload' = $4::jsonb
			)`, row.Issue, int64(payload.Generation), row.ID, row.Payload, payload.PlanTask, string(payload.Role), payload.Entry, string(payload.Claim)).Scan(&ready)
		return ready, err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err == nil && !ready {
		return false, wait.Routine(wait.Errorf("archived start %d waits for the task import and reports of %s", row.ID, row.Issue))
	}
	return ready, err
}

type superviseRead struct {
	issue     record.Issue
	token     claim.Token
	slot      claim.Agent
	step      superviseStep
	news      startNews
	machine   *supervise.Machine
	release   func()
	retained  *retainedWaitStart
	imported  bool
	stopClaim supervise.Claim
}

func (r *outbox) validateSuperviseEffect(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) (superviseRead, outboxkit.Verdict, error) {
	var read superviseRead
	if payload.FirstMessage {
		return read, outboxkit.Verdict{}, nil
	}
	var err error
	read.retained, err = r.readRetainedWaitWord(ctx, row, payload)
	if read.retained != nil || err != nil {
		return read, outboxkit.Verdict{}, err
	}
	read.imported, err = r.readImportedWorkerStart(ctx, row, payload)
	if read.imported || err != nil {
		return read, outboxkit.Verdict{}, err
	}
	if r.supervisor == nil {
		return read, outboxkit.Verdict{}, errors.New("supervise executor has no claim supervisor")
	}
	if payload.Op == "pause_stop" {
		return read, outboxkit.Verdict{}, nil
	}
	read.issue, err = r.issue(ctx, row.Issue)
	if err != nil {
		return read, outboxkit.Verdict{}, err
	}
	var whyLookEnded string
	if payload.Op == "start" && payload.CheckLook > 0 {
		if whyLookEnded, err = r.whyLookStartActsNot(ctx, row, payload, read.issue); err != nil {
			return read, outboxkit.Verdict{}, err
		}
	}
	read.token, read.slot, err = claim.ResolveSlot(r.project, row.Issue, payload.Role, payload.Claim)
	if err != nil {
		return read, outboxkit.Verdict{}, fmt.Errorf("derive claim for outbox row %d: %w", row.ID, err)
	}
	if err := r.waitForMarkedMergerStart(ctx, row, read.issue, payload, read.token); err != nil {
		return read, outboxkit.Verdict{}, err
	}
	if (payload.Op == "end_session" || payload.Op == "tree_close") && payload.Tree != read.issue.Tree {
		var drop string
		read.machine, drop, err = r.readLeftTreeStop(ctx, payload, read.issue, read.token)
		if drop != "" {
			return r.dropSupervise(ctx, row, payload, drop, err)
		}
		return read, outboxkit.Verdict{}, err
	}
	if payload.Op == "tree_close" || payload.Op == "retire_look" {
		return read, outboxkit.Verdict{}, nil
	}
	read.machine, read.release, _, err = r.supervisor.MachineOf(ctx, read.token)
	if err != nil {
		return read, outboxkit.Verdict{}, fmt.Errorf("read claim %s: %w", read.token, err)
	}
	release := read.release
	defer func() {
		if release != nil {
			release()
		}
	}()
	var act bool
	read.step, act, err = r.readSuperviseStep(ctx, row, payload, read.issue, read.token, whyLookEnded)
	var drop string
	switch {
	case err != nil:
		return superviseRead{}, outboxkit.Verdict{}, err
	case !act:
		drop = "the supervise request no longer applies"
	case read.step.payload.Op == "retire_task":
	case read.step.payload.Tree != read.issue.Tree:
		return superviseRead{}, outboxkit.Verdict{}, fmt.Errorf("supervise row %d tree %s does not match issue %s tree %s", row.ID, read.step.payload.Tree, read.issue.Key, read.issue.Tree)
	case read.step.payload.Op == "start":
		drop, err = r.readSuperviseStart(ctx, row, &read)
	case read.machine != nil:
		drop = r.readCurrentStop(row, &read)
	}
	if drop == "" {
		if err == nil {
			release = nil
		}
		return read, outboxkit.Verdict{}, err
	}
	if release != nil {
		release()
		release = nil
	}
	return r.dropSupervise(ctx, row, payload, drop, err)
}

func (r *outbox) dropSupervise(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, drop string, done error) (superviseRead, outboxkit.Verdict, error) {
	v := outboxkit.Verdict{Drop: drop}
	var finished *finishedWith
	if done != nil && !errors.As(done, &finished) {
		return superviseRead{}, v, done
	}
	if done == nil && r.releaseOutsideForTeam != nil && (payload.Op == "issue_close" || payload.Op == "tree_close") {
		if err := r.releaseOutsideForTeam(ctx, row, false); err != nil {
			return superviseRead{}, v, err
		}
	}
	if err := r.settleKept(ctx, row, payload, false); err != nil {
		return superviseRead{}, v, err
	}
	return superviseRead{}, v, done
}

func (r *outbox) readCurrentStop(row record.OutboxRow, read *superviseRead) string {
	payload, issue, machine := read.step.payload, read.issue, read.machine
	var held supervise.Claim
	switch payload.Op {
	case "end_session", "step_stop":
		var stoppable bool
		held, stoppable = claimToStop(machine)
		if !stoppable && held.State != supervise.StateQueued {
			return "the claim no longer needs to stop"
		}
	case "issue_close":
		held = machine.View().Claim
		read.stopClaim = held
	default:
		return ""
	}
	if !workflow.StopActs(row.ID, payload, held.LastStartRow, nil) {
		r.log.Info("outbox "+string(payload.Op)+" superseded by a newer start; finished without acting",
			"row", row.ID, "issue", issue.Key, "role", payload.Role, "phase", issue.Phase, "start-row", held.LastStartRow)
		return "a newer start superseded the stop"
	}
	return ""
}

func (r *outbox) readSuperviseStart(ctx context.Context, row record.OutboxRow, read *superviseRead) (string, error) {
	issue, token, payload, machine := read.issue, read.token, read.step.payload, read.machine
	found := machine != nil
	var stop int64
	stopped, err := store.ReadOnly(ctx, r.pool, "read the start's stop fence", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		if payload.WaitID != "" {
			return store.ClaimStopHolds(ctx, tx, token)
		}
		var err error
		stop, err = store.ClaimStartStop(ctx, tx, token, row.ID)
		return stop != 0, err
	})
	if err != nil {
		return "", err
	}
	if stopped {
		const drop = "the start is at or before its claim's stop"
		if err := r.holdsWaitWord(ctx, issue.Key, payload, token); err != nil {
			return drop, err
		}
		r.log.Info("outbox start at or before its claim's stop; finished without acting",
			"row", row.ID, "stop-row", stop, "issue", issue.Key, "claim", token)
		if payload.News && found && machine.TakesTasksByCommand() {
			return drop, r.queueStartWords(row, payload, token)
		}
		if err := r.owedRowDropped(ctx, issue.Key, payload); err != nil {
			return drop, err
		}
		return drop, endsStopped(payload, token)
	}
	if r.passedStartStop != nil {
		r.passedStartStop(ctx, row)
	}
	if checkerStart(payload) && !record.CheckerStartsIn(issue) {
		r.log.Info("outbox checker start of a stopped or parked issue; finished without acting", "row", row.ID,
			"issue", issue.Key, "status", issue.Status, "stopped_by", issue.StoppedBy, "role", payload.Role, "look", payload.CheckLook)
		return "the checker belongs to a stopped or parked issue", r.owedRowDropped(ctx, issue.Key, payload)
	}
	if workflowStart(payload) {
		if record.OutOfWorkflow(issue.Status) {
			r.log.Info("outbox start of an issue that has left the workflow; finished without acting", "row", row.ID,
				"issue", issue.Key, "status", issue.Status, "role", payload.Role)
			return "the issue left the workflow", r.owedRowDropped(ctx, issue.Key, payload)
		}
		if (!found || !machine.Claim().Launched()) && ordinaryFirstArchitectStart(issue, payload) {
			stopped, _, err := firstArchitectAdmissionStopped(ctx, r.dispatch, issue, r.now())
			if err != nil {
				return "", err
			}
			if stopped {
				return "the first architect's admission stopped", r.owedRowDropped(ctx, issue.Key, payload)
			}
		}
		if payload.CanStartReleasedAcceptanceArchitect(issue) &&
			(!found && payload.RuleResume || found && machine.Claim().ProjectReleased()) {
			active, err := acceptanceArchitectInWorkflow(ctx, r.dispatch, issue)
			if err != nil {
				return "", err
			}
			if !active {
				r.log.Info("outbox skipped the released architect of an issue outside workflow", "row", row.ID, "issue", issue.Key)
				return "the released architect's issue is outside workflow", r.owedRowDropped(ctx, issue.Key, payload)
			}
		}
		if record.HeldFor(issue, record.HoldTaskStopped) {
			var stopped claim.Role
			if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				stopped, err = workflow.StoppedStepRole(ctx, r.records, tx, issue, payload.PlanTask)
				return err
			}); err != nil {
				return "", fmt.Errorf("read the stopped step of %s for outbox row %d: %w", issue.Key, row.ID, err)
			}
			if stopped == payload.Role {
				r.log.Info("outbox start of the role of a stopped task's step; finished without acting", "row", row.ID,
					"issue", issue.Key, "role", payload.Role, "from", issue.Hold.From)
				return "the task's step is stopped", r.owedRowDropped(ctx, issue.Key, payload)
			}
		}
		first := !found && childArchitectFirstStart(issue, payload)
		root, waitsFor, err := r.startRoot(ctx, issue, first)
		if err != nil {
			return "", err
		}
		if waitsFor != "" {
			return "", wait.Routine(wait.Errorf("the first start of the own architect of %s waits for %s", issue.Key, waitsFor))
		}
		if root != nil && root.Lingers() {
			r.log.Info("outbox start of a member of a lingering tree; finished without acting", "row", row.ID, "issue", issue.Key,
				"tree", issue.Tree, "role", payload.Role)
			return "the tree lingers", r.owedRowDropped(ctx, issue.Key, payload)
		}
	}
	if payload.WaitID != "" {
		current, err := r.waitTimeCurrent(ctx, issue.Key, token, payload.WaitID)
		if err != nil {
			return "", err
		}
		if !current {
			const drop = "the wait-time start is stale"
			const stale = "outbox wait-time start is stale; finished without a launch or delivery"
			if !payload.CanStartReleasedAcceptanceArchitect(issue) {
				r.log.Info(stale, "row", row.ID, "wait", payload.WaitID, "claim", token)
				return drop, r.owedRowDropped(ctx, issue.Key, payload)
			}
			started, resumes, err := r.releaseStoppedInRun(ctx, token, payload, issue, stale,
				"serves an invalidated wait", "row", row.ID, "wait", payload.WaitID, "claim", token)
			if err != nil {
				return "", err
			}
			if err := r.owedRowDropped(ctx, issue.Key, payload); err != nil || !resumes {
				return drop, err
			}
			payload = started
		}
	}
	if finished, err := r.startOnAnotherAgentsSession(ctx, row, issue, payload, machine, found); err != nil || finished {
		if finished {
			return "the session serves a different agent", err
		}
		return "", err
	}
	news, finished, err := r.startNewsOf(ctx, row, issue, payload, read.step.roleRun, machine, found, token)
	if finished {
		return "the news-only start owes no delivery", err
	}
	var forwarded *finishedWith
	if errors.As(err, &forwarded) {
		return "the start's words are queued as a message", err
	}
	read.step.payload, read.news = payload, news
	return "", err
}

func (r *outbox) supervise(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, read superviseRead) (runErr error) {
	var releasedOutside bool
	if r.releaseOutsideForTeam != nil && (payload.Op == "issue_close" || payload.Op == "tree_close") {
		defer func() {
			if runErr == nil && !releasedOutside {
				runErr = r.releaseOutsideForTeam(ctx, row, false)
			}
		}()
	}
	if payload.FirstMessage {
		if r.readAffectedIssue == nil {
			return errors.New("outbox has no current issue reader for a retained role message")
		}
		return r.readAffectedIssue(ctx, row.Issue)
	}
	if read.retained != nil {
		return r.retainedWaitWord(ctx, row, payload, read.retained)
	}
	if read.imported {
		if r.readAffectedIssue == nil {
			return errors.New("outbox has no current issue reader for an imported worker start")
		}
		if err := r.readAffectedIssue(ctx, row.Issue); err != nil {
			return err
		}
		return r.owedRowDropped(ctx, row.Issue, payload)
	}
	if payload.Op == "pause_stop" {
		return r.pauseStop(ctx, row, payload)
	}
	issue, token, targetSlot := read.issue, read.token, read.slot
	if payload.Op == "tree_close" && payload.Tree == issue.Tree {
		if handled, err := r.reservedTreeClose(ctx, row, payload, token); handled || err != nil {
			releasedOutside = handled && err == nil
			return err
		}
	}
	if (payload.Op == "end_session" || payload.Op == "tree_close") && payload.Tree != issue.Tree {
		return r.stopInLeftTree(ctx, payload, issue, read.machine)
	}
	if payload.Op == "retire_look" {
		return r.retireLookTask(ctx, row, payload, issue, token)
	}
	machine, checked := read.machine, read.step
	if read.release != nil {
		defer read.release()
	}
	if payload.Op == "tree_close" {
		var release func()
		var err error
		machine, release, _, err = r.supervisor.MachineOf(ctx, token)
		if err != nil {
			return fmt.Errorf("read claim %s: %w", token, err)
		}
		if release != nil {
			defer release()
		}
		var act bool
		checked, act, err = r.readSuperviseStep(ctx, row, payload, issue, token, "")
		if err != nil || !act {
			return err
		}
	}
	found := machine != nil
	payload = checked.payload
	if payload.Op == "retire_task" {
		return r.retireStoppedTask(ctx, row, payload, issue, token)
	}
	if payload.Tree != issue.Tree {
		return fmt.Errorf("supervise row %d tree %s does not match issue %s tree %s", row.ID, payload.Tree, issue.Key, issue.Tree)
	}
	switch payload.Op {
	case "start":
		news := read.news
		if err := r.roleWaitsForItsPod(ctx, row, issue, targetSlot, payload.Role); err != nil {
			return err
		}
		if err := r.stopElsewhere(ctx, issue); err != nil {
			return err
		}
		if found && machine.Claim().Tree != issue.Tree {
			if err := machine.Retree(ctx, issue.Tree); err != nil {
				return err
			}
		}
		carriesTask := payload.Task != "" || payload.Awaiting != nil || payload.News
		if afterCloseStart(payload) {
			if err := r.reopenTreeForRetro(ctx, row, issue); err != nil {
				return err
			}
		}
		var held supervise.Claim
		if found {
			held = machine.Claim()
		}
		agent, err := r.startAgent(ctx, issue.Key, token, payload.Agent, held)
		if err != nil {
			return err
		}
		work := supervise.StartWork{Phase: payload.Phase, Generation: payload.Generation, Agent: agent, PlanTask: payload.PlanTask}
		if payload.Obligation != nil {
			work.Obligation = supervise.StartObligation{
				Project: issue.Project, Issue: issue.Key, Generation: payload.ObligationGeneration,
				Kind: payload.Obligation.Kind, Subject: payload.Obligation.Subject, Episode: payload.Obligation.Episode,
			}
		}
		if found {
			if finished, err := r.prepareClaimForStep(ctx, machine, row, issue, payload, work); err != nil || finished {
				return err
			}
		}
		if !found {
			if err := r.provisionWorkspace(ctx, issue); err != nil {
				return err
			}
			var releaseCreated func()
			machine, releaseCreated, _, err = r.supervisor.Create(ctx, supervise.Claim{
				Token: token, Project: r.project, Tree: issue.Tree, Issue: issue.Key, Role: payload.Role, State: supervise.StateQueued,
			})
			if err != nil {
				return fmt.Errorf("create claim %s: %w", token, err)
			}
			defer releaseCreated()
			if workflowStart(payload) || checkerStart(payload) {
				left, err := r.leftWithUnstartedClaims(ctx, issue.Key, checkerStart(payload))
				if err != nil {
					return err
				}
				if left {
					r.log.Info("outbox start of an issue that left the workflow while it stored its claim; the claim stays queued and the start finished without acting",
						"row", row.ID, "issue", issue.Key, "role", payload.Role, "claim", token)
					return r.owedRowDropped(ctx, issue.Key, payload)
				}
			}
		}
		var task *supervise.RequestDeliver
		if carriesTask {
			kept, err := keptJSON(payload.Kept)
			if err != nil {
				return err
			}
			resume, err := resumeJSON(payload.Awaiting)
			if err != nil {
				return err
			}
			given := taskOfStartRow(row.ID, token, payload)
			given.Task, given.News, given.RoundNamed = news.task, news.news, news.roundNamed
			given.Kept, given.Resume, given.Agent = kept, resume, agent
			task = &given
		}
		byCommand, typed := machine.TakesTasksByCommand(), task
		if byCommand {
			typed = nil
		} else if news.left {
			return wait.Errorf("the start of claim %s runs again, because the agent no longer gets its tasks by command", token)
		}
		if r.beforeStartRecord != nil {
			r.beforeStartRecord(ctx, row)
		}
		if payload.News && byCommand && machine.Claim().StopHolds() {
			return r.queueStartWords(row, payload, token)
		}
		underStop := machine.Claim().StopHolds()
		if underStop && payload.WaitID != "" {
			// The stop took its number before this word was queued and was stored after the check above, so the record of
			// this start would end it.
			if err := r.holdsWaitWord(ctx, issue.Key, payload, token); err != nil {
				return err
			}
			return endsStopped(payload, token)
		}
		lifts := payload.Role == claim.RoleArchitect && underStop
		if err := machine.StartedBy(ctx, row.ID, typed); err != nil {
			return fmt.Errorf("record the start of claim %s: %w", token, err)
		}
		if lifts && r.readIssueAgain != nil {
			r.readIssueAgain(issue.Key)
		}
		if kind := payload.WakeKind; !payload.RuleResume && (kind == pods.WakeRoleMessage || kind == pods.WakeAgentMessage || kind == pods.WakeFollowedTopic) {
			mark, err := store.MarkClaimMessage(ctx, r.pool, token, row.CreatedAt.UTC())
			if err != nil {
				return err
			}
			if !mark.IsZero() {
				if err := machine.Handle(ctx, supervise.MessageMarked{Claim: token, At: mark}); err != nil {
					return fmt.Errorf("mark claim %s for its waiting message: %w", token, err)
				}
			}
		}
		carriesSignOff, err := r.markSignOff(ctx, machine, token, row, payload, issue.Key, machine.Claim())
		if err != nil {
			return err
		}
		if carriesSignOff {
			work.Phase = phase.Merging
		}
		current := machine.Claim()
		state := current.State
		var brought error
		releasedHold := false
		switch state {
		case supervise.StateQueued:
			if current.Session != "" {
				if err := r.provisionWorkspace(ctx, issue); err != nil {
					return err
				}
			}
			if payload.FreshSession || (current.Session != "" && !payload.RuleResume) {
				if err := machine.Handle(ctx, startRetry(token, payload, work, row.ID)); err != nil {
					brought = fmt.Errorf("retry claim %s: %w", token, err)
				}
			} else if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token, Start: work, Readmission: readmissionOf(payload),
				CallerRetriesAdmission: payload.RuleResume}); err != nil {
				brought = fmt.Errorf("start claim %s: %w", token, err)
			}
		case supervise.StateLaunching:
			if payload.RuleResume && payload.Readmission == nil {
				brought = machine.SpawnAdmissionWait()
				break
			}
			if wake := machine.View().WakeWaiting; payload.Readmission == nil || wake == nil || wake.Kind != supervise.WakeLaunchHeld {
				break
			}
			if err := machine.Handle(ctx, startRetry(token, payload, work, row.ID)); err != nil {
				brought = fmt.Errorf("release the held launch of claim %s: %w", token, err)
			}
			readmission := readmissionOf(payload)
			releasedHold = !current.Readmissions.Took(readmission) && machine.Claim().Readmissions.Took(readmission)
		case supervise.StateFailed, supervise.StateExhausted:
			if payload.RuleResume {
				r.log.Info("outbox boot rule-resume finished: its claim spent the launch budget", "row", row.ID, "issue", issue.Key, "role", payload.Role)
				return nil
			}
			again := startRetry(token, payload, work, row.ID)
			again.OneAttemptLeft = payload.CheckLook > 0
			if err := machine.Handle(ctx, again); err != nil {
				brought = fmt.Errorf("retry claim %s: %w", token, err)
			}
		}
		if payload.Readmission != nil {
			if err := machine.TakeReadmission(ctx, readmissionOf(payload)); err != nil {
				return errors.Join(brought, fmt.Errorf("take the re-admission of %s at sequence %d at claim %s: %w",
					payload.Readmission.Issue, payload.Readmission.Seq, token, err))
			}
		}
		if errors.Is(brought, supervise.ErrStartLeft) {
			if payload.AfterSignOff {
				if err := machine.EndSignOffMark(ctx, row.ID); err != nil {
					return fmt.Errorf("end the sign-off mark of claim %s for the start its issue left: %w", token, err)
				}
			}
			r.log.Info("outbox start serves a phase or a run the issue left before its claim was brought back; it starts no process for it", "row", row.ID,
				"issue", issue.Key, "phase", payload.Phase, "role", payload.Role, "readmissionTaken", payload.Readmission != nil, "error", brought)
			return nil
		}
		if errors.Is(brought, supervise.ErrStartSuperseded) {
			r.log.Info("outbox start of another agent's work reached a claim that holds its task at a newer start; finished without launching it again",
				"row", row.ID, "issue", issue.Key, "phase", payload.Phase, "role", payload.Role, "error", brought)
			return r.owedRowDropped(ctx, issue.Key, payload)
		}
		if errors.Is(brought, supervise.ErrStartStopped) {
			r.log.Info("outbox start's launch was cut short by a stop of its claim; finished without launching it again",
				"row", row.ID, "issue", issue.Key, "phase", payload.Phase, "role", payload.Role, "error", brought)
			if payload.News && byCommand {
				return r.queueStartWords(row, payload, token)
			}
			if err := r.holdsWaitWord(ctx, issue.Key, payload, token); err != nil {
				return err
			}
			return endsStopped(payload, token)
		}
		if brought != nil {
			return brought
		}
		held, gave := machine.Claim(), false
		if task != nil && payload.RuleResume && payload.LevelResume() && !supervise.HoldsWork(held.Pending) {
			revision, completion, err := store.ReadPhaseCompletion(ctx, r.pool, token)
			if err != nil {
				return err
			}
			if revision == held.WorkRevision &&
				completion.Matches(held.Session, payload.Generation, payload.Phase, payload.PlanTask, payload.Entry, held.WorkRevision) {
				task = nil
			}
		}
		keeps := (payload.ResumeTask || current.RunsNothing() || releasedHold) && keepsStartTask(held, task)
		waits := false
		if !keeps && task != nil && (payload.ResumeTask || payload.Entry != 0) {
			waits, err = r.startWaits(ctx, issue, token, payload)
			if err != nil {
				return err
			}
			if waits {
				r.log.Info("outbox start resumes its waiting claim without another task", "row", row.ID, "claim", token, "entry", payload.Entry)
			}
		}
		told, says := false, keeps && byCommand && startCarriesNews(payload)
		if keeps {
			r.log.Info("outbox start of a claim that holds its phase's task; not delivered again", "row", row.ID, "issue", issue.Key,
				"role", payload.Role, "phase", payload.Phase, "held", held.Pending.ID)
			if held.HoldsEntryOf(payload.Role, payload.Entry) {
				if err := machine.EntryGiven(ctx, payload.Role, payload.Entry); err != nil {
					return fmt.Errorf("record entry %d as given to claim %s: %w", payload.Entry, token, err)
				}
			}
		} else if task != nil && !waits {
			if r.beforeStartTask != nil {
				r.beforeStartTask(ctx, row, payload)
			}
			if byCommand {
				says = true
				if err := machine.EntryGiven(ctx, payload.Role, task.Entry); err != nil {
					return fmt.Errorf("record entry %d as given to claim %s: %w", task.Entry, token, err)
				}
			} else {
				if err := machine.Handle(ctx, *task); err != nil {
					return fmt.Errorf("deliver to claim %s: %w", token, err)
				}
				gave = true
			}
			told = true
		}
		if payload.OwedEffect != 0 && (told || waits || keeps && held.HoldsEntryOf(payload.Role, payload.Entry)) {
			if err := r.owedDelivered(ctx, issue.Key, core.EffectID(payload.OwedEffect), r.coreTime()); err != nil {
				return fmt.Errorf("tell the workflow core that claim %s has the task it owed: %w", token, err)
			}
		}
		if !payload.News && !payload.RetroWake && payload.OwnerStep == nil &&
			supervise.SaidReady(state) && payload.Role == claim.RoleArchitect {
			if err := r.settleKept(ctx, row, payload, gave); err != nil {
				return err
			}
			if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("start-running:%s:%d", token, row.ID),
				intake.ClaimReady{Issue: issue.Key, Role: payload.Role, Claim: intake.NamedClaim(machine.Claim()), Launch: machine.Claim().Generation,
					Paced: true}, r.handlers...); err != nil {
				return fmt.Errorf("tell the running architect of %s its issues: %w", issue.Key, err)
			}
		}
		if !says {
			return nil
		}
		if keeps {
			payload.Task, payload.Awaiting, payload.Kept = "", nil, nil
		}
		return r.queueStartWords(row, payload, token)
	case "end_session", "step_stop":
		if !found {
			return r.stopWithoutMachine(ctx, row, token)
		}
		end := supervise.RequestEnd{Claim: token, Reason: payload.Reason, PodUID: payload.PodUID, TurnStart: payload.TurnStart, CutsTurn: payload.CutsTurn, Release: payload.Release}
		if err := machine.Handle(ctx, end); err != nil {
			if errors.Is(err, supervise.ErrInTurn) {
				return wait.Routine(fmt.Errorf("end claim %s: %w", token, err))
			}
			return fmt.Errorf("end claim %s: %w", token, err)
		}
		return nil
	case "issue_close":
		if !found {
			return r.stopWithoutMachine(ctx, row, token)
		}
		request := supervise.RequestIssueClose{Claim: token}
		if payload.FoldedClose {
			request.ExpectedGeneration = &read.stopClaim.Generation
			if err := r.waitForFoldTaskRelease(ctx, row.Issue); err != nil {
				return err
			}
		}
		if r.releaseOutsideForTeam != nil {
			if err := r.releaseOutsideForTeam(ctx, row, true); err != nil {
				return err
			}
			releasedOutside = true
		}
		if err := machine.Handle(ctx, request); err != nil {
			if errors.Is(err, supervise.ErrIssueCloseSuperseded) {
				return nil
			}
			return fmt.Errorf("close the issue of claim %s: %w", token, err)
		}
		if r.wakeTaskSlot != nil {
			r.wakeTaskSlot(read.stopClaim)
		}
		r.forgetIssuePods(ctx, row.Issue)
		return nil
	case "tree_close":
		if !found {
			return nil
		}
		root, err := r.root(ctx, issue)
		if err != nil {
			return err
		}
		if !workflow.StopActs(row.ID, payload, machine.View().Claim.LastStartRow, root) {
			r.log.Info("outbox tree close of a linger that has ended; finished without acting", "row", row.ID, "issue", issue.Key,
				"tree", issue.Tree, "role", payload.Role, "linger", payload.Linger)
			return nil
		}
		if r.releaseOutsideForTeam != nil {
			if err := r.releaseOutsideForTeam(ctx, row, true); err != nil {
				return err
			}
			releasedOutside = true
		}
		if err := machine.Handle(ctx, supervise.RequestTreeClose{Claim: token}); err != nil {
			return fmt.Errorf("close the tree of claim %s: %w", token, err)
		}
		r.forgetIssuePods(ctx, row.Issue)
		return nil
	default:
		return fmt.Errorf("outbox row %d has unknown supervise operation %q", row.ID, payload.Op)
	}
}

type superviseStep struct {
	payload record.SuperviseRequest
	roleRun record.Run
}

func (r *outbox) readSuperviseStep(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue, token claim.Token, whyLookEnded string) (superviseStep, bool, error) {
	var roleRun record.Run
	switch {
	case whyLookEnded != "":
		started, run, err := r.releaseStoppedInRun(ctx, token, payload, issue, "production check start finishes without acting",
			"serves a look that does not hold", "row", row.ID, "issue", row.Issue, "look", payload.CheckLook, "why", whyLookEnded)
		if err != nil || !run {
			return superviseStep{}, false, err
		}
		payload = started
	case checkWaitStart(payload):
		return superviseStep{}, false, r.finishCheckerWake(row, issue.Key, token, "the daemon starts no production look")
	case payload.RetroRun > 0:
		if holds, err := r.retroHolds(ctx, row, payload, issue, token); err != nil || !holds {
			return superviseStep{}, false, err
		}
	case payload.RetroWake:
		if holds, err := r.retroWakeHolds(ctx, row, payload, issue); err != nil || !holds {
			return superviseStep{}, false, err
		}
	default:
		current := issue.GenerationOf(payload.Op, payload.Role)
		if carriesPersonWait(payload) {
			payload.Generation, payload.Tree = current, issue.Tree
		}
		if payload.Generation != current {
			started, run, err := r.releaseStoppedInRun(ctx, token, payload, issue, "outbox supervise row serves an earlier generation; finished without acting",
				"serves an earlier generation", "row", row.ID, "issue", issue.Key, "generation", payload.Generation, "current", current, "op", payload.Op,
				"role", payload.Role)
			if err != nil {
				return superviseStep{}, false, err
			}
			if err := r.owedRowDropped(ctx, issue.Key, payload); err != nil || !run {
				return superviseStep{}, false, err
			}
			payload = started
		}
		if payload.Op == "retire_task" {
			return superviseStep{payload: payload}, true, nil
		}
		if payload.Phase != "" {
			var stands bool
			if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				stands, err = outboxStartStands(ctx, tx, r.records, issue.Key, token, payload)
				return err
			}); err != nil {
				return superviseStep{}, false, fmt.Errorf("read whether the step of outbox row %d of %s stands: %w", row.ID, issue.Key, err)
			}
			if !stands {
				started, run := r.releaseStoppedStart(token, payload, issue, "serves a phase the issue has left",
					"row", row.ID, "issue", issue.Key, "phase", payload.Phase, "current", issue.Phase, "role", payload.Role)
				if err := r.owedRowDropped(ctx, issue.Key, payload); err != nil || !run {
					return superviseStep{}, false, err
				}
				payload = started
			}
		}
		if payload.OwnerStep != nil {
			runs, err := r.ownerStepRuns(ctx, issue.Key, *payload.OwnerStep)
			if err != nil {
				return superviseStep{}, false, err
			}
			if !runs {
				r.log.Info("outbox start of an owner step whose acceptance no longer runs; finished without acting", "row", row.ID, "issue", issue.Key,
					"run", *payload.OwnerStep, "role", payload.Role)
				return superviseStep{}, false, r.owedRowDropped(ctx, issue.Key, payload)
			}
		}
		if payload.Entry > 0 && payload.Phase != "" {
			entry, running, err := r.startEntry(ctx, issue, payload.Role, token)
			if err != nil {
				return superviseStep{}, false, err
			}
			roleRun = running
			if !entryHolds(payload.Entry, entry) {
				started, run := r.releaseStoppedStart(token, payload, issue, "serves an entry its role has left",
					"row", row.ID, "issue", issue.Key, "phase", payload.Phase, "entry", payload.Entry, "current", entry, "role", payload.Role)
				if err := r.owedRowDropped(ctx, issue.Key, payload); err != nil || !run {
					return superviseStep{}, false, err
				}
				payload = started
			}
			if !retroStartTaskHolds(payload, roleRun) {
				r.log.Info("outbox retro start names another task than its claim's run; finished without acting", "row", row.ID, "issue", issue.Key,
					"task", payload.PlanTask, "runTask", roleRun.Ref.Task().String(), "entry", payload.Entry, "role", payload.Role)
				return superviseStep{}, false, r.owedRowDropped(ctx, issue.Key, payload)
			}
		}
	}
	return superviseStep{payload: payload, roleRun: roleRun}, true, nil
}

func claimToStop(machine *supervise.Machine) (supervise.Claim, bool) {
	held := machine.View().Claim
	if held.RunsNothing() {
		held = machine.Claim()
	}
	return held, !held.RunsNothing()
}

func keepsStartTask(held supervise.Claim, start *supervise.RequestDeliver) bool {
	pending := held.Pending
	return pending != nil && start != nil && start.Phase != "" && pending.ID != start.ID &&
		pending.StillWorked(start.Generation, start.Phase, held.State) && !pending.SupersededByPlanTask(*start)
}

func (r *outbox) claimsOfIssue(issue string) []*supervise.Machine {
	return r.claimsOfIssueWhere(issue, func(supervise.Claim) bool { return true })
}

func (r *outbox) claimsOfIssueWhere(issue string, keeps func(supervise.Claim) bool) []*supervise.Machine {
	var machines []*supervise.Machine
	for _, machine := range r.supervisor.supervised() {
		if held := machine.Published(); held.Issue == issue && keeps(held) {
			machines = append(machines, machine)
		}
	}
	slices.SortFunc(machines, func(a, b *supervise.Machine) int {
		return strings.Compare(string(a.Published().Token), string(b.Published().Token))
	})
	return machines
}

func (r *outbox) leftWithUnstartedClaims(ctx context.Context, issue string, checker bool) (bool, error) {
	unstarted := r.claimsOfIssueWhere(issue, supervise.Claim.Unstarted)
	if len(unstarted) == 0 {
		return false, nil
	}
	var stands bool
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if checker {
			at, status, stopped, found, err := store.IssueStartStandingForShare(ctx, tx, issue)
			stands = found && !stopped && !record.VerificationParked(record.Issue{Phase: at, Status: status})
			return err
		}
		var err error
		stands, err = store.StandsForUnstartedClaim(ctx, tx, issue, record.OutOfWorkflow)
		return err
	}); err != nil {
		return false, fmt.Errorf("read %s again for the %d claims of it no start has run against: %w", issue, len(unstarted), err)
	}
	return !stands, nil
}

func (r *outbox) startAgent(ctx context.Context, issue string, token claim.Token, named stepplan.AgentID, held supervise.Claim) (stepplan.AgentID, error) {
	if named != "" || held.SessionAgent != "" || held.Launched() {
		return named, nil
	}
	return store.ClaimAgentFromSteps(ctx, r.pool, issue, token)
}

func ordinaryFirstArchitectStart(issue record.Issue, payload record.SuperviseRequest) bool {
	return issue.Phase == phase.Admitted && payload.Role == claim.RoleArchitect && payload.Phase == "" &&
		payload.Readmission == nil && payload.Awaiting == nil && payload.WaitID == "" && payload.WakeKind == "" && !payload.News &&
		!payload.AfterSignOff && payload.RetroRun == 0
}

func firstArchitectAdmissionStopped(ctx context.Context, client any, issue record.Issue, now time.Time) (stopped, native bool, err error) {
	reader, ok := client.(interface {
		WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error)
	})
	if !ok {
		return false, false, nil
	}
	current, err := reader.WorkflowSnapshot(ctx, issue.Key)
	switch {
	case dispatch.NoRouteAtV2(err):
		return false, false, nil
	case dispatch.Missing(err):
		return true, true, nil
	case err != nil:
		return false, false, fmt.Errorf("check admission before the first architect starts for %s: %w", issue.Key, err)
	}
	if current.Issue != issue.Key || current.Project != issue.Project {
		return false, false, fmt.Errorf("received workflow %s in %s for the first architect of %s in %s",
			current.Issue, current.Project, issue.Key, issue.Project)
	}
	if !current.Open || !current.Labeled || record.OutOfWorkflow(current.Status) {
		return true, true, nil
	}
	if current.Revision < issue.LastDispatchSeq || current.Status == "todo" || current.Status == "" {
		return false, true, wait.Routine(wait.Errorf("the first architect of %s is awaiting current Dispatch admission", issue.Key))
	}
	if awaitingIssueAnswer(current, now) {
		return false, true, wait.Routine(wait.Errorf("the architect of %s is waiting on its declared ask", issue.Key))
	}
	return false, true, nil
}

func childArchitectFirstStart(issue record.Issue, payload record.SuperviseRequest) bool {
	if payload.Role != claim.RoleArchitect || claim.IsTreeRoot(issue.Key, issue.Tree) || payload.Phase != "" || payload.News {
		return false
	}
	return payload.Task == ""
}

func (r *outbox) stopElsewhere(ctx context.Context, issue record.Issue) error {
	return r.stopElsewhereWhile(ctx, issue, nil)
}

func (r *outbox) stopElsewhereWhile(ctx context.Context, issue record.Issue, stands func(context.Context) (bool, error)) error {
	var running []string
	var left []string
	for _, machine := range r.claimsOfIssue(issue.Key) {
		tree := machine.View().Claim.Tree
		if tree == issue.Tree {
			continue
		}
		ending := ctx
		if stands != nil {
			ending = supervise.Standing(ctx, stands)
		}
		still, stopped, err := r.stopCarried(ending, machine, issue, supervise.RequestEnd{Tree: tree})
		if err != nil {
			return err
		}
		if still != "" {
			running = append(running, still)
		} else if stopped && !slices.Contains(left, tree) {
			left = append(left, tree)
		}
	}
	if len(running) > 0 {
		return wait.Errorf("start of %s in tree %s waits for %s to stop", issue.Key, issue.Tree, strings.Join(running, ", "))
	}
	for _, tree := range left {
		if err := r.wakeTreeCloses(ctx, tree); err != nil {
			return err
		}
	}
	return nil
}

const inboxBound = 2 * time.Second

func (r *outbox) inboxDecided(ctx context.Context, token claim.Token) (bool, error) {
	done := make(chan struct{})
	r.supervisor.drained(token, done)
	bound := time.NewTimer(inboxBound)
	defer bound.Stop()
	select {
	case <-done:
		return true, nil
	case <-bound.C:
		return false, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func (r *outbox) stopCarried(ctx context.Context, machine *supervise.Machine, issue record.Issue, request supervise.RequestEnd) (still string, stopped bool, err error) {
	seen := machine.View().Claim
	token := seen.Token
	if seen.Tree == issue.Tree {
		return "", false, nil
	}
	decided, err := r.inboxDecided(ctx, token)
	if err != nil {
		return "", false, err
	}
	if !decided {
		return fmt.Sprintf("%s:%s in tree %s, whose machine has not decided the events in its inbox within %s", token, seen.State,
			seen.Tree, inboxBound), false, nil
	}
	held := machine.Claim()
	if held.Tree == issue.Tree || held.RunsNothing() {
		return "", false, nil
	}
	request.Claim = token
	if request.Reason == "" {
		request.Reason = fmt.Sprintf("%s moved from tree %s to tree %s", issue.Key, held.Tree, issue.Tree)
	}
	why, release := r.settleBeforeMove(ctx, machine)
	if why != "" {
		return why, false, nil
	}
	defer release()
	held, err = endClaim(ctx, machine, request)
	if err != nil {
		return "", false, err
	}
	if !held.RunsNothing() && held.Tree != issue.Tree {
		return fmt.Sprintf("%s:%s in tree %s", token, held.State, held.Tree), false, nil
	}
	return "", true, nil
}

func (r *outbox) readLeftTreeStop(ctx context.Context, payload record.SuperviseRequest, issue record.Issue, token claim.Token) (*supervise.Machine, string, error) {
	if payload.PodUID != "" || payload.TurnStart != nil {
		return nil, "the pod or turn belongs to a tree the issue left", nil
	}
	machine, found := r.supervisor.Machine(token)
	if !found {
		may, err := r.trees.StoredClaimMayRunIn(ctx, token, payload.Tree)
		if err != nil {
			return nil, "", err
		}
		if may {
			return nil, "", wait.Errorf("%s of tree %s, which %s has left for tree %s, waits for the supervising machine of its stored claim %s",
				payload.Op, payload.Tree, issue.Key, issue.Tree, token)
		}
		return nil, "the claim does not run in the tree the issue left", nil
	}
	if machine.View().Claim.Tree != payload.Tree {
		return nil, "the claim now runs in another tree", nil
	}
	return machine, "", nil
}

func (r *outbox) stopInLeftTree(ctx context.Context, payload record.SuperviseRequest, issue record.Issue, machine *supervise.Machine) error {
	still, stopped, err := r.stopCarried(ctx, machine, issue, supervise.RequestEnd{Tree: payload.Tree, Reason: payload.Reason,
		Release: payload.Release})
	if err != nil {
		return err
	}
	if still != "" {
		return wait.Errorf("%s of tree %s, which %s has left for tree %s, waits for %s to stop", payload.Op, payload.Tree,
			issue.Key, issue.Tree, still)
	}
	if !stopped {
		return nil
	}
	return r.wakeTreeCloses(ctx, payload.Tree)
}

func (r *outbox) wakeTreeCloses(ctx context.Context, tree string) error {
	now := r.now()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		closes, err := r.records.TreeCloses(ctx, tx, tree)
		if err != nil {
			return err
		}
		var woken []int64
		for _, due := range closes {
			moved, err := r.records.ExpediteOutbox(ctx, tx, due, now)
			if err != nil {
				return err
			}
			if moved {
				woken = append(woken, due.ID)
			}
		}
		if len(woken) > 0 {
			pg.OnCommit(ctx, func() { r.log.Info("outbox close rows woken", "tree", tree, "rows", woken) })
		}
		return nil
	}); err != nil {
		return fmt.Errorf("wake the close rows of tree %s: %w", tree, err)
	}
	return nil
}

func (r *outbox) reservedTreeClose(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, token claim.Token) (bool, error) {
	lifecycle, reserved, err := r.trees.ReserveWorkflowTreeCleanup(ctx, r.project, payload.Tree, payload.Linger)
	if err != nil {
		return true, fmt.Errorf("reserve cleanup of workflow tree %s: %w", payload.Tree, err)
	}
	if !reserved {
		return false, nil
	}
	if r.releaseOutsideForTeam != nil {
		if err := r.releaseOutsideForTeam(ctx, row, true); err != nil {
			return true, err
		}
	}
	if machine, found := r.supervisor.Machine(token); found {
		if err := machine.Handle(ctx, supervise.RequestTreeClose{Claim: token}); err != nil {
			return true, fmt.Errorf("close the tree of claim %s: %w", token, err)
		}
	}
	r.forgetIssuePods(ctx, row.Issue)
	if err := r.trees.CleanupReservedTree(ctx, r.project, payload.Tree, lifecycle.Epoch, r.supervisor.deps.Runtime); err != nil {
		if errors.Is(err, treelifecycle.ErrLifecycleClosed) {
			return false, nil
		}
		return true, err
	}
	r.endTreePods(ctx, row.Issue, payload.Tree)
	intake.TellCleanupConfirmed(r.handlers...)
	return true, nil
}

func (r *outbox) endPods(ctx context.Context, issues ...string) {
	if r.podEnded != nil {
		r.podEnded(ctx, issues)
	}
}

func (r *outbox) endTreePods(ctx context.Context, issue, tree string) {
	if r.podEnded == nil {
		return
	}
	var members []record.Issue
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		members, err = r.records.TreeIssues(ctx, tx, tree)
		return err
	}); err != nil {
		r.log.Warn("outbox: the issues of a cleaned-up tree could not be read for the end of their pods; the row's own issue's pod is ended alone",
			"tree", tree, "issue", issue, "error", err)
	}
	issues := []string{issue}
	for _, member := range members {
		if member.Key != issue {
			issues = append(issues, member.Key)
		}
	}
	r.podEnded(ctx, issues)
}

func (r *outbox) root(ctx context.Context, issue record.Issue) (*record.Issue, error) {
	var root *record.Issue
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		root, err = r.records.Issue(ctx, tx, issue.Tree)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the tree root of %s: %w", issue.Key, err)
	}
	return root, nil
}

func (r *outbox) startRoot(ctx context.Context, issue record.Issue, first bool) (*record.Issue, string, error) {
	var root *record.Issue
	waitsFor := ""
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if root, err = r.records.Issue(ctx, tx, issue.Tree); err != nil || root == nil || !first {
			return err
		}
		waits := root.Lingers()
		if !waits {
			lifecycle, gate, err := record.RootFacts(ctx, r.records, tx, *root, r.gatedSteps)
			if err != nil {
				return err
			}
			waits = record.QueuedRoot(*root, lifecycle, gate)
		}
		if waits {
			waitsFor = fmt.Sprintf("the tree of %s to run again", root.Key)
		}
		return nil
	}); err != nil {
		return nil, "", fmt.Errorf("read the tree root of %s: %w", issue.Key, err)
	}
	return root, waitsFor, nil
}

func (r *outbox) stopWithoutMachine(ctx context.Context, row record.OutboxRow, token claim.Token) error {
	pending, err := r.trees.StoredClaimMayRun(ctx, token, row.ID)
	if err != nil {
		return err
	}
	if pending {
		return wait.Errorf("stop claim %s: waiting for its stored claim's supervising machine", token)
	}
	return nil
}

func (r *outbox) waitForFoldTaskRelease(ctx context.Context, issue string) error {
	if r.wakeFoldTasks == nil {
		return nil
	}
	launches, err := r.supervisor.store.ActiveTaskLaunches(ctx, issue)
	if err != nil {
		return err
	}
	for _, launch := range launches {
		if launch.ProcessGeneration == 0 || isOutsideTaskLaunch(launch) {
			continue
		}
		if launch.ProcessLocator != nil {
			observed, err := r.supervisor.deps.Runtime.Probe(ctx, *launch.ProcessLocator)
			if err != nil {
				return err
			}
			if observed.Kind == runtime.Gone || observed.Kind == runtime.NotRecordedProcess {
				if err := r.supervisor.store.RecordObservedTaskExit(ctx, launch, observed); err != nil {
					return err
				}
				continue
			}
		}
		r.wakeFoldTasks(issue)
		return wait.Errorf("the folded issue %s waits for its task release before stopping its workers", issue)
	}
	return nil
}

func (r *outbox) holdsPod(issue, pod string) bool {
	pods, ok := r.supervisor.deps.Runtime.(issuePods)
	if !ok {
		return true
	}
	now, read := pods.IssuePod(issue)
	return read && now == pod
}

var errIssueSuspensionSuperseded = errors.New("the issue suspension no longer holds for its task Pod")

func (r *outbox) checkNativeTaskScopes(ctx context.Context, reader runtime.NativeTaskScopeEndReader, issue, target string) (*string, error) {
	if reader == nil {
		return nil, nil
	}
	census, ok := r.trees.(interface {
		NativeIssueTaskScopes(context.Context, string, string) ([]store.NativeTaskScope, error)
	})
	if !ok {
		return nil, errors.New("issue suspension cannot read its native task launches")
	}
	launches, err := census.NativeIssueTaskScopes(ctx, r.project, issue)
	if err != nil || len(launches) == 0 {
		return nil, err
	}
	pod, err := reader.NativeIssuePod(ctx, issue)
	if err != nil {
		return nil, err
	}
	if target != "" && pod != target {
		return nil, errIssueSuspensionSuperseded
	}
	for _, launch := range launches {
		loc := launch.ProcessLocator
		if loc == nil || loc.Claim != launch.Claim || loc.Sandbox == nil || loc.Sandbox.PodUID == "" {
			return nil, wait.Errorf("issue %s suspension cannot read the Pod of native task claim %s", issue, launch.Claim)
		}
		if loc.Sandbox.PodUID != pod {
			continue
		}
		ended, err := reader.NativeTaskScopeEnd(ctx, *loc, launch.ProcessGeneration, launch.LaunchRecordedAt)
		if errors.Is(err, runtime.ErrPodGone) {
			return nil, errIssueSuspensionSuperseded
		}
		if err != nil {
			return nil, err
		}
		if !ended {
			return nil, wait.Errorf("issue %s suspension waits for native task scope of claim %s in Pod %s", issue, launch.Claim, pod)
		}
	}
	return &pod, nil
}

func (r *outbox) suspendIssue(ctx context.Context, row record.OutboxRow, value record.IssueSuspend) (runErr error) {
	var authorized bool
	if r.releaseOutsideForTeam != nil {
		defer func() {
			if runErr == nil && !authorized {
				runErr = r.releaseOutsideForTeam(ctx, row, false)
			}
		}()
	}
	if r.supervisor == nil {
		return errors.New("issue suspension executor has no claim supervisor")
	}
	suspender, ok := r.supervisor.deps.Runtime.(runtime.IssueSuspender)
	if !ok {
		return nil
	}
	closing := store.IssueClose{Issue: row.Issue, Tree: value.Tree, IssueGeneration: value.Generation,
		TreeGeneration: value.TreeGeneration, Row: row.ID, TurnStart: value.TurnStart}
	ended := true
	scopeReader, _ := suspender.(runtime.NativeTaskScopeEndReader)
	var nativePod *string
	reauthorize := func(ctx context.Context) (bool, error) {
		act, err := r.trees.IssueSuspension(ctx, r.project, closing, record.OutOfWorkflow)
		if err != nil || !act {
			ended = false
		}
		return act, err
	}
	authorize := func(ctx context.Context) (bool, error) {
		if value.PodUID != "" && !r.holdsPod(row.Issue, value.PodUID) {
			r.log.Info("outbox suspension finished without acting: the runtime did not confirm the target pod",
				"issue", row.Issue, "pod", value.PodUID)
			ended = false
			return false, nil
		}
		act, err := reauthorize(ctx)
		if err != nil || !act {
			return false, err
		}
		nativePod, err = r.checkNativeTaskScopes(ctx, scopeReader, row.Issue, value.PodUID)
		if err != nil {
			return false, err
		}
		if nativePod != nil {
			act, err = reauthorize(ctx)
			if err != nil || !act {
				return false, err
			}
		}
		authorized = true
		if r.releaseOutsideForTeam != nil {
			if err := r.releaseOutsideForTeam(ctx, row, true); err != nil {
				return false, err
			}
		}
		return true, nil
	}
	settle := func(ctx context.Context, _ runtime.ActRead) error {
		if nativePod == nil {
			return nil
		}
		current, err := scopeReader.NativeIssuePod(ctx, row.Issue)
		if err != nil {
			return err
		}
		if current != *nativePod {
			return errIssueSuspensionSuperseded
		}
		return nil
	}
	var err error
	if resumable, ok := suspender.(runtime.IssueSuspenderWithReceipt); ok && row.LeaseToken != "" {
		receipt := runtime.IssueSuspensionReceipt{
			Key:               fmt.Sprintf("%d/%d", row.ID, row.CreatedAt.UnixMicro()),
			SandboxUID:        value.SandboxUID,
			SandboxGeneration: value.SandboxGeneration,
			BindSandbox: func(ctx context.Context, uid string, generation int64) error {
				return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					return record.BindIssueSuspensionSandbox(ctx, tx, row, uid, generation)
				})
			},
			Reauthorize: reauthorize,
		}
		var resumed bool
		resumed, err = resumable.SuspendIssueWithReceipt(ctx, row.Issue, value.Tree, receipt, authorize, settle)
		authorized = authorized || resumed
	} else {
		err = suspender.SuspendIssue(ctx, row.Issue, value.Tree, authorize, settle)
	}
	switch {
	case errors.Is(err, runtime.ErrSandboxChanged):
		r.log.Info("outbox suspension left a changed Sandbox alone", "issue", row.Issue)
		ended = false
	case errors.Is(err, errIssueSuspensionSuperseded):
		r.log.Info("outbox suspension finished without acting: the native task Pod changed", "issue", row.Issue)
		ended, authorized = false, false
	case err != nil:
		return err
	}
	if ended {
		r.endPods(ctx, row.Issue)
	}
	return nil
}

func (r *outbox) podsProvision() bool { return r.supervisor.deps.Runtime.ProvisionsWorkspaces() }

func (r *outbox) provisionWorkspace(ctx context.Context, issue record.Issue) error {
	if r.podsProvision() {
		return nil
	}
	repo, err := issue.Repository()
	if err != nil {
		return fmt.Errorf("provision workspace for %s: %w", issue.Key, err)
	}
	return r.provisionIn(ctx, issue.Key, repo, issue.DefaultBranch, false)
}

func (r *outbox) ensureWorkspace(ctx context.Context, key string, repo ghrepo.Repository, defaultBranch string) error {
	if r.podsProvision() {
		return nil
	}
	return r.provisionIn(ctx, key, repo, defaultBranch, true)
}

func (r *outbox) provisionTask(ctx context.Context, issue string, repo ghrepo.Repository, defaultBranch string, task runtime.TaskWorktree) (string, error) {
	located, err := workspace.Location(r.stateDir, repo, issue)
	if err != nil {
		return "", err
	}
	located.DefaultBranch = defaultBranch
	store, releaseStore := r.provisions.stores.take(located.Clone, r.acts.CloneLockAcross)
	defer releaseStore()
	return r.acts.ProvisionTask(ctx, r.stateDir, located, task, store, r.reviewOrigin(repo),
		paneuser.Lines{Log: r.log, Level: slog.LevelWarn, Message: "task provisioning: ", Attrs: []any{"issue", issue}})
}

func (r *outbox) ensureReviewObjects(ctx context.Context, key string, repo ghrepo.Repository, git, base, head string) error {
	if r.podsProvision() {
		return nil
	}
	located, err := workspace.Location(r.stateDir, repo, key)
	if err != nil {
		return err
	}
	issue, releaseIssue := r.provisions.issues.take(located.Dir)
	defer releaseIssue()
	issue.Lock()
	defer issue.Unlock()
	store, releaseStore := r.provisions.stores.take(located.Clone, r.acts.CloneLockAcross)
	defer releaseStore()
	return r.acts.PrepareReview(ctx, r.stateDir, reviewObjects{located: located, git: git, base: base, head: head, store: store},
		r.reviewOrigin(repo),
		paneuser.Lines{Log: r.log, Level: slog.LevelWarn, Message: "review objects: ", Attrs: []any{"issue", key}})
}

func (r *outbox) reviewOrigin(repo ghrepo.Repository) reviewOrigin {
	served := r.repositories.serving(repo)
	token := func(ctx context.Context) (string, error) {
		if r.tokens == nil {
			return "", errors.New("supervise executor has no GitHub App token manager")
		}
		lease, err := r.tokens.ReadToken(ctx, appauth.Implement, served.Owner())
		if err != nil {
			return "", fmt.Errorf("mint the read token for %s: %w", served, err)
		}
		return lease.Token, nil
	}
	return reviewOrigin{URL: reviewFetchURL(r.gitOrigin, repo, served), Token: token, Git: r.gitOrigin}
}

func reviewFetchURL(origin workspace.GitOrigin, repo, served ghrepo.Repository) string {
	if origin.IsZero() {
		return workspace.GitHubURL(served)
	}
	return origin.URL(repo)
}

func (r *outbox) unprovisioned(ctx context.Context, key string, working workspace.Workspace) (string, error) {
	found, err := r.acts.Unprovisioned(ctx, working)
	if err != nil {
		return "", fmt.Errorf("read whether the workspace of %s needs a provision: %w", key, err)
	}
	return found, nil
}

func (r *outbox) provisionIn(ctx context.Context, key string, repo ghrepo.Repository, defaultBranch string, onlyMissing bool) error {
	located, err := workspace.Location(r.stateDir, repo, key)
	if err != nil {
		return fmt.Errorf("provision workspace for %s: %w", key, err)
	}
	issue, releaseIssue := r.provisions.issues.take(located.Dir)
	defer releaseIssue()
	issue.Lock()
	defer issue.Unlock()
	if onlyMissing {
		found, err := r.unprovisioned(ctx, key, located)
		if err != nil || found == "" {
			return err
		}
		r.log.Warn("provisioning the workspace a claim's launch found missing, not checked out or still marked", append([]any{"issue", key, "repository", repo.String()}, paneuser.CutAttrs("found", found)...)...)
	}
	if r.tokens == nil {
		return errors.New("supervise executor has no GitHub App token manager")
	}
	if r.acts == nil {
		return errors.New("supervise executor has no workspace acts")
	}
	served := r.repositories.serving(repo)
	mint := func(ctx context.Context) (string, error) {
		lease, err := r.tokens.Token(ctx, appauth.Implement, served.Owner())
		if err != nil {
			return "", fmt.Errorf("mint the implement App token for %s to provision %s: %w", served, key, err)
		}
		return lease.Token, nil
	}
	store, releaseStore := r.provisions.stores.take(located.Clone, r.acts.CloneLockAcross)
	defer releaseStore()
	provisioned, err := r.acts.Provision(ctx, workspace.Request{
		StateDir: r.stateDir, Repo: repo, Issue: key, DefaultBranch: defaultBranch, CredentialHelper: workspace.GitHubCredentialHelper,
		Origin:       r.gitOrigin,
		StoreLock:    store,
		CheckoutSlot: r.provisions.slot,
	}, mint, paneuser.Lines{Log: r.log, Level: slog.LevelWarn, Message: "provisioning: ", Attrs: []any{"issue", key}})
	if err != nil {
		return fmt.Errorf("provision workspace for %s: %w", key, err)
	}
	if err := r.acts.WarmCodegraphIndex(ctx, r.stateDir, provisioned.Dir); err != nil {
		r.log.Warn("the codegraph index of a provisioned workspace could not be warmed as the pane user", "workspace", provisioned.Dir, "error", err.Error())
	}
	return nil
}

type gateSeedRead struct {
	id       string
	document intake.Fact
	basis    gateBasisSeedRead
}

type gateBasisSeedRead struct {
	artifact string
	version  int
	reviews  []dispatch.Review
	approval dispatch.Approval
}

func (r *outbox) validateGateSeed(ctx context.Context, row record.OutboxRow, payload record.GateSeed) (gateSeedRead, outboxkit.Verdict, error) {
	if r.dispatch == nil {
		return gateSeedRead{}, outboxkit.Verdict{}, errors.New("gate seed executor has no Dispatch client")
	}
	id, document, err := r.readGateSeedDocument(ctx, row, payload)
	if err != nil || document != nil {
		return gateSeedRead{id: id, document: document}, outboxkit.Verdict{}, err
	}
	basis, err := r.readGateSeedBasis(ctx, row, payload)
	if err != nil {
		return gateSeedRead{}, outboxkit.Verdict{}, err
	}
	if len(basis.reviews) == 0 {
		return gateSeedRead{}, outboxkit.Verdict{Drop: "the gate needs neither a document update nor a basis review"}, nil
	}
	return gateSeedRead{basis: basis}, outboxkit.Verdict{}, nil
}

func (r *outbox) seedGate(ctx context.Context, row record.OutboxRow, payload record.GateSeed, read gateSeedRead) error {
	basis := read.basis
	if read.document != nil {
		if _, err := intake.ApplyFact(ctx, r.pool, "outbox", read.id, read.document, r.handlers...); err != nil {
			if _, above := read.document.(intake.GateAboveDispatch); above {
				return fmt.Errorf("reset the gate of %s to the version Dispatch holds: %w", row.Issue, err)
			}
			return fmt.Errorf("apply approved gate seed for %s: %w", row.Issue, err)
		}
		var err error
		basis, err = r.readGateSeedBasis(ctx, row, payload)
		if err != nil {
			return err
		}
	}
	for _, review := range basis.reviews {
		read := basisReview(review, basis.approval)
		step := payload.Step.OrSpec()
		id := fmt.Sprintf("basis-changes:%s:%d:%s:%s:%d:%d", row.Issue, payload.Generation, step, basis.artifact, basis.version, read.Mark.ID())
		if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, intake.BasisChangesRead{Issue: row.Issue, Step: step, Generation: payload.Generation,
			BasisArtifactID: basis.artifact, BasisVersion: basis.version, Changes: read}, r.handlers...); err != nil {
			return fmt.Errorf("apply the gate seed's read of the basis of %s: %w", row.Issue, err)
		}
	}
	return nil
}

func (r *outbox) readGateSeedDocument(ctx context.Context, row record.OutboxRow, payload record.GateSeed) (string, intake.Fact, error) {
	issue, err := r.dispatch.IssueRow(ctx, row.Issue)
	if err != nil {
		return "", nil, fmt.Errorf("read Dispatch issue %s before the approval of %s: %w", row.Issue, payload.ArtifactID, err)
	}
	since, readAt := issue.LastSeq, r.now().UTC()
	approval, err := r.dispatch.Approval(ctx, payload.ArtifactID)
	if err != nil {
		return "", nil, fmt.Errorf("read Dispatch approval %s: %w", payload.ArtifactID, err)
	}
	carried := approval.IssueKey != "" && approval.IssueKey != row.Issue
	read := intake.ReadApproval(approval, since, readAt, carried)
	shown := approval
	shown.IssueKey = cmp.Or(approval.IssueKey, row.Issue)
	intake.LogRefusedApproval(r.log, payload.ArtifactID, shown)
	verdict := approval.DigestOwed != nil
	if read.Kind == intake.DispatchArtifactVersion && !verdict && approval.LatestVersion == payload.Version {
		return "", nil, nil
	}
	fact := intake.DispatchArtifact{Key: cmp.Or(approval.IssueKey, row.Issue), ArtifactID: payload.ArtifactID, Kind: read.Kind, Version: read.Version,
		Reason: read.Reason, Mark: read.Mark, Actor: read.Actor, Latest: approval.LatestVersion, RequestWaitsOnAgent: approval.AskID != "" && approval.WaitingOn == "agent",
		DigestOwed: read.DigestOwed, Verdict: read.Verdict, VerdictMark: read.VerdictMark, CurrentSHA256: read.CurrentSHA256,
		ReviewKind: read.ReviewKind, CarriesVersion: read.CarriesVersion, CarryKnown: read.CarryKnown}
	found := ""
	if verdict {
		found = fmt.Sprintf(":latest:%d", approval.LatestVersion) + approval.DigestFound()
	}
	if approval.LatestVersion < payload.Version && !carried {
		id := fmt.Sprintf("gate-above:%s:%d:%s:%s:%d:%s:%d:%d", row.Issue, payload.Generation, payload.Step, payload.ArtifactID, payload.Version, fact.Kind, fact.Version, fact.Mark.ID()) + found
		return id, intake.GateAboveDispatch{Generation: payload.Generation, Above: payload.Version, Read: fact}, nil
	}
	id := fmt.Sprintf("gate-seed:%s:%d:%s:%s:%s:%d:%d", row.Issue, payload.Generation, payload.Step, payload.ArtifactID, fact.Kind, fact.Version, fact.Mark.ID()) + found
	if fact.Kind == intake.DispatchArtifactVersion && fact.RequestWaitsOnAgent {
		id += ":with-agent"
	}
	return id, fact, nil
}

func (r *outbox) readGateSeedBasis(ctx context.Context, row record.OutboxRow, payload record.GateSeed) (gateBasisSeedRead, error) {
	step := payload.Step.OrSpec()
	var gate *record.DesignGate
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		gates, err := r.records.GatesOf(ctx, tx, row.Issue)
		if held, ok := gates[step]; ok {
			gate = &held
		}
		return err
	}); err != nil {
		return gateBasisSeedRead{}, fmt.Errorf("read the design gate of %s: %w", row.Issue, err)
	}
	if gate == nil || !gate.OnBasis() || gate.ArtifactID != payload.ArtifactID {
		return gateBasisSeedRead{}, nil
	}
	basis := *gate.Basis
	reviews, err := r.dispatch.Reviews(ctx, basis.ArtifactID)
	if err != nil {
		return gateBasisSeedRead{}, fmt.Errorf("read Dispatch reviews of %s, the basis of %s: %w", basis.ArtifactID, row.Issue, err)
	}
	var asked []dispatch.Review
	for _, review := range slices.Backward(reviews) {
		if workflow.BasisChangesRequest(*gate, review.State == "changes_requested", review.Version, review.Actor, record.EventMark{At: review.At}) {
			asked = append(asked, review)
		}
	}
	if len(asked) == 0 {
		return gateBasisSeedRead{}, nil
	}
	approval, err := r.dispatch.Approval(ctx, basis.ArtifactID)
	if err != nil {
		return gateBasisSeedRead{}, fmt.Errorf("read Dispatch approval %s, the basis of %s: %w", basis.ArtifactID, row.Issue, err)
	}
	return gateBasisSeedRead{artifact: basis.ArtifactID, version: basis.Version, reviews: asked, approval: approval}, nil
}

func basisReview(review dispatch.Review, approval dispatch.Approval) intake.BasisReview {
	read := intake.BasisReview{Mark: record.EventMark{At: review.At}, Actor: review.Actor, Reason: review.Reason}
	if approval.Version != nil && *approval.Version == review.Version && approval.State == review.State && approval.At.Equal(review.At) {
		read.Mark.Seq = approval.Seq
	}
	return read
}

func (r *outbox) validatePendingBasisSeed(ctx context.Context, row record.OutboxRow, payload record.PendingBasisSeed) (struct{}, outboxkit.Verdict, error) {
	if r.dispatch == nil {
		return struct{}{}, outboxkit.Verdict{}, errors.New("pending-basis seed executor has no Dispatch client")
	}
	waits, err := r.pendingBasisSeedWaits(ctx, row.Issue, payload)
	if err != nil {
		return struct{}{}, outboxkit.Verdict{}, err
	}
	if !waits {
		r.log.Info("outbox pending-basis seed finished without reading: no step waits on it",
			"row", row.ID, "issue", row.Issue, "step", payload.Step, "ask", payload.Ask)
		return struct{}{}, outboxkit.Verdict{Drop: "no step waits on the seed"}, nil
	}
	return struct{}{}, outboxkit.Verdict{}, nil
}

func (r *outbox) seedPendingBasis(ctx context.Context, row record.OutboxRow, payload record.PendingBasisSeed) error {
	read, opens, err := readBasis(ctx, r.dispatch, payload, r.log)
	if err != nil {
		if waits, waitErr := r.pendingBasisSeedWaits(ctx, row.Issue, payload); waitErr == nil && !waits {
			r.log.Info("outbox pending-basis seed finishes after its failed read: no step waits on it now",
				"row", row.ID, "issue", row.Issue, "step", payload.Step, "ask", payload.Ask, "error", storetext.FarSideError(err.Error()))
			return nil
		}
		return err
	}
	fact := intake.PendingBasisRead{Issue: row.Issue, Step: payload.Step, Generation: payload.Generation, RegisteredAt: payload.RegisteredAt,
		ArtifactID: payload.ArtifactID, BasisArtifactID: payload.BasisArtifactID, BasisVersion: payload.BasisVersion, Ask: payload.Ask, Read: read}
	found := basisReadFound(read) + carryFound(opens, payload.BasisVersion)
	id := fmt.Sprintf("pending-basis:%s:%d:%s:%s:%d:%s:%d:%s", row.Issue, payload.Generation, payload.Step, payload.Ask, payload.RegisteredAt.UnixMicro(),
		payload.BasisArtifactID, payload.BasisVersion, found)
	result, err := intake.ApplyFact(ctx, r.pool, "outbox", id, fact, r.handlers...)
	if err != nil {
		return fmt.Errorf("apply the pending-basis seed of %s: %w", row.Issue, err)
	}
	if result.Duplicate {
		r.log.Info("outbox pending-basis seed read what an earlier read of the same wait found, so its fact is a duplicate and changes nothing",
			"row", row.ID, "issue", row.Issue, "step", payload.Step, "ask", payload.Ask, "basis", payload.BasisArtifactID,
			"basis_version", payload.BasisVersion, "ancestor", read.Approval.IssueKey, "ancestor_status", read.Ancestor.Status,
			"found", found)
	}
	return nil
}

func (r *outbox) pendingBasisSeedWaits(ctx context.Context, key string, seed record.PendingBasisSeed) (bool, error) {
	var waits bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		waits, err = workflow.PendingBasisSeedWaits(ctx, r.records, tx, key, seed)
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether a step of %s waits on approval request %s: %w", key, seed.Ask, err)
	}
	return waits, nil
}

func readBasis(ctx context.Context, client dispatch.Client, seed record.PendingBasisSeed, log *slog.Logger) (intake.BasisRead, bool, error) {
	approval, err := client.Approval(ctx, seed.BasisArtifactID)
	if err != nil {
		return intake.BasisRead{}, false, fmt.Errorf("read Dispatch approval %s: %w", seed.BasisArtifactID, err)
	}
	intake.LogRefusedApproval(log, seed.BasisArtifactID, approval)
	var reviews []dispatch.Review
	if dispatch.CarryReadsReviews(approval, seed.BasisVersion) {
		if reviews, err = client.Reviews(ctx, seed.BasisArtifactID); err != nil {
			return intake.BasisRead{}, false, fmt.Errorf("read Dispatch reviews of %s, below its carry to version %d: %w", seed.BasisArtifactID, *approval.Version, err)
		}
		if len(reviews) == 0 || !approval.Shows(reviews[0]) {
			if len(reviews) > 0 {
				intake.LogRefusedReview(log, approval.IssueKey, seed.BasisArtifactID, reviews[0])
			}
			return intake.BasisRead{}, false, fmt.Errorf("Dispatch's reviews of %s moved since its approval read: the newest review is not the carry to version %d that read showed",
				seed.BasisArtifactID, *approval.Version)
		}
	}
	opens, passed := dispatch.CarryOpens(approval, reviews, seed.BasisVersion)
	for _, review := range passed {
		intake.LogRefusedReview(log, approval.IssueKey, seed.BasisArtifactID, review)
	}
	ancestor, err := client.IssueRow(ctx, approval.IssueKey)
	if err != nil {
		return intake.BasisRead{}, false, fmt.Errorf("read Dispatch issue %s, the ancestor whose document %s is: %w", approval.IssueKey, seed.BasisArtifactID, err)
	}
	read := intake.BasisRead{Approval: approval, Ancestor: intake.AncestorRead{Status: ancestor.Status, HandedOver: ancestor.HandedOver}, Reviews: reviews}
	if !workflow.RequestClosed(approval, seed.BasisVersion, seed.Ask) {
		return read, opens, nil
	}
	ask, err := client.Ask(ctx, seed.Ask)
	if err != nil {
		return intake.BasisRead{}, false, fmt.Errorf("read Dispatch ask %s, the approval request of version %d of %s that its approval shows closed: %w",
			seed.Ask, seed.BasisVersion, seed.BasisArtifactID, err)
	}
	if ask.State == "open" {
		return intake.BasisRead{}, false, fmt.Errorf("Dispatch shows approval request %s of version %d of %s open, though the document's approval shows it closed",
			seed.Ask, seed.BasisVersion, seed.BasisArtifactID)
	}
	read.Closed = &intake.BasisClose{Actor: ask.ClosedBy, State: ask.State}
	return read, opens, nil
}

func basisReadFound(read intake.BasisRead) string {
	approval := read.Approval
	version := 0
	if approval.Version != nil {
		version = *approval.Version
	}
	closer, closed := "", ""
	if read.Closed != nil {
		closer, closed = read.Closed.Actor.Name(), read.Closed.State
	}
	return fmt.Sprintf("%s:%d:%d:%d:%s:%s:%s:%t:%s:%s", approval.State, approval.LatestVersion, version, record.EventMark{Seq: approval.Seq, At: approval.At}.ID(),
		approval.By.Name(), approval.AskID, read.Ancestor.Status, read.Ancestor.HandedOver, closer, closed) + approval.DigestFound()
}

func carryFound(opens bool, version int) string {
	if opens {
		return fmt.Sprintf(":carry-opens:%d", version)
	}
	return ""
}

func (r *outbox) seedReparent(ctx context.Context, row record.OutboxRow, payload record.ReparentSeed) error {
	id := fmt.Sprintf("reparent-seed:%s:%d", row.Issue, row.ID)
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, intake.ReparentRead{Issue: row.Issue, Parent: payload.Parent, Tree: payload.Tree,
		Ran: payload.Ran}, r.handlers...); err != nil {
		return fmt.Errorf("apply the re-parent seed of %s: %w", row.Issue, err)
	}
	return nil
}

func (r *outbox) linger(ctx context.Context, row record.OutboxRow, payload record.LingerClose) error {
	id := workflow.LingerEventID(row.Issue, payload.Generation)
	if payload.RetrosEnded != nil {
		id = workflow.LingerAfterRetrosEventID(row.Issue, payload.Generation, *payload.RetrosEnded)
	}
	_, err := intake.ApplyFact(ctx, r.pool, "outbox", id, intake.LingerExpired{
		Issue: row.Issue, Generation: payload.Generation, RetrosEnded: payload.RetrosEnded,
	}, r.handlers...)
	if err != nil {
		return fmt.Errorf("apply linger expiration for %s: %w", row.Issue, err)
	}
	return nil
}

func (r *outbox) selectedClaimRefresh(ctx context.Context, row record.OutboxRow, payload record.SelectedClaimRefresh) error {
	if r.refreshSelectedClaims == nil {
		return fmt.Errorf("selected claim publication is not configured")
	}
	now := r.now().UTC()
	if now.Before(payload.DueAt) {
		return wait.Until(payload.DueAt, "the selected claim refresh deadline has not arrived")
	}
	return r.refreshSelectedClaims(ctx, row.Issue, now)
}

type gateSnapshot struct {
	gates  map[record.DesignStep]record.DesignGate
	closed bool
	root   *record.Issue
}

func (r *outbox) readGateSnapshot(ctx context.Context, issue record.Issue, withRoot bool) (gateSnapshot, error) {
	var snapshot gateSnapshot
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if snapshot.gates, err = r.records.GatesOf(ctx, tx, issue.Tree); err != nil {
			return err
		}
		_, snapshot.closed = classify.StandingGate(r.gatedSteps, snapshot.gates)
		if snapshot.closed || !withRoot {
			return nil
		}
		snapshot.root, err = r.records.Issue(ctx, tx, issue.Tree)
		return err
	}); err != nil {
		return gateSnapshot{}, fmt.Errorf("read the design gate of %s: %w", issue.Tree, err)
	}
	return snapshot, nil
}

func (r *outbox) releaseStoppedStart(token claim.Token, payload record.SuperviseRequest, issue record.Issue, serves string,
	fields ...any) (record.SuperviseRequest, bool) {
	if !r.startsReleaseStopped(token, payload) {
		r.log.Info("outbox start "+serves+"; finished without acting", fields...)
		return payload, false
	}
	r.log.Info("outbox start "+serves+"; it starts the claim the project release stopped with no task", fields...)
	return record.ReleaseStoppedStart(issue.Tree, payload.Role, payload.Claim, issue.GenerationOf("start", payload.Role)), true
}

func (r *outbox) startsReleaseStopped(token claim.Token, payload record.SuperviseRequest) bool {
	if !payload.StartsWork() {
		return false
	}
	machine, found := r.supervisor.Machine(token)
	return found && machine.Claim().ProjectReleased()
}

func (r *outbox) releaseStoppedInRun(ctx context.Context, token claim.Token, payload record.SuperviseRequest, issue record.Issue,
	finished, serves string, fields ...any) (record.SuperviseRequest, bool, error) {
	runs := false
	if record.InWorkflow(issue) && r.startsReleaseStopped(token, payload) {
		var err error
		if runs, err = r.inRunningTree(ctx, issue); err != nil {
			return payload, false, fmt.Errorf("outbox start of the %s: %w", payload.Role, err)
		}
	}
	if !runs {
		r.log.Info(finished, fields...)
		return payload, false, nil
	}
	started, run := r.releaseStoppedStart(token, payload, issue, serves, fields...)
	return started, run, nil
}

func outboxStartStands(ctx context.Context, tx pgx.Tx, records record.Store, issue string, token claim.Token, payload record.SuperviseRequest) (bool, error) {
	stands, err := stepStandsIn(ctx, tx, records, issue, payload.Generation, token, payload.Phase, payload.PlanTask)
	if err != nil || stands || payload.Op != "start" {
		return stands, err
	}
	if payload.News {
		return newsStepStandsIn(ctx, tx, records, issue, payload.Generation, token, payload.Phase, payload.PlanTask)
	}
	if payload.Task != "" || payload.Entry != 0 || payload.ResumeTask {
		return false, nil
	}
	current, err := records.Issue(ctx, tx, issue)
	if err != nil || current == nil || current.Generation != payload.Generation {
		return false, err
	}
	return reportedJoinedStartStands(ctx, tx, records, *current, payload.Generation,
		supervise.Claim{Issue: issue, Role: payload.Role, Token: token},
		supervise.Delivery{Phase: payload.Phase, Generation: payload.Generation, PlanTask: payload.PlanTask})
}

func (r *outbox) startNewsOf(ctx context.Context, row record.OutboxRow, issue record.Issue, payload record.SuperviseRequest,
	roleRun record.Run, machine *supervise.Machine, found bool, token claim.Token) (news startNews, finished bool, err error) {
	byCommand := found && machine.TakesTasksByCommand() ||
		!found && r.claimByCommand(supervise.Claim{Token: token, Role: payload.Role})
	if payload.News {
		entry, _, err := r.startEntry(ctx, issue, payload.Role, token)
		if err != nil {
			return startNews{}, false, err
		}
		if byCommand && found && record.ClaimEnded(machine.Claim().State) && machine.Claim().GivenEntryOf(payload.Role) == entry {
			return startNews{}, false, r.queueStartWords(row, payload, token)
		}
		if why := newsOnlyRefusal(machine, found, payload.Role, entry); why != "" {
			r.log.Info("outbox news-only start reaches no claim; finished without acting", "row", row.ID, "issue", issue.Key,
				"role", payload.Role, "why", why)
			return startNews{}, true, nil
		}
	}
	if err := r.designGateHoldsStart(ctx, issue, payload, roleRun); err != nil {
		return startNews{}, false, err
	}
	if byCommand || !startCarriesNews(payload) {
		return startNews{task: payload.Task, roundNamed: payload.RoundNamed, left: byCommand && startCarriesNews(payload)}, false, nil
	}
	if news, err = r.newsForStart(ctx, issue, payload, token); err != nil {
		return startNews{}, false, err
	}
	if payload.News && !news.says {
		r.log.Info("outbox news-only start finds nothing owed; finished without acting", "row", row.ID, "issue", issue.Key,
			"role", payload.Role)
		return startNews{}, true, nil
	}
	return news, false, nil
}

func (r *outbox) designGateHoldsStart(ctx context.Context, issue record.Issue, payload record.SuperviseRequest, roleRun record.Run) error {
	switch {
	case payload.Role == claim.RoleMerger && payload.News:
		_, err := r.mergerHeldOnTheRecord(ctx, issue, false)
		return err
	case payload.Role == claim.RoleMerger:
		return r.mergerWaitsForTheDesignGate(ctx, issue, payload.Role)
	}
	if !firstPhaseStart(payload, roleRun) {
		return nil
	}
	snapshot, err := r.readGateSnapshot(ctx, issue, true)
	if err != nil {
		return err
	}
	if snapshot.closed {
		return wait.Errorf("the first phase of %s waits for the design gate of %s to open", issue.Key, issue.Tree)
	}
	return r.designGateStandsInDispatch(ctx, issue, snapshot, "the first phase of "+issue.Key)
}

func firstPhaseStart(payload record.SuperviseRequest, run record.Run) bool {
	if payload.Phase == "" || payload.Entry == 0 || payload.ResendEntry {
		return false
	}
	return run.Entry.Entry == payload.Entry && run.Entry.From == phase.Admitted
}

func (r *outbox) mergerWaitsForTheDesignGate(ctx context.Context, issue record.Issue, role claim.Role) error {
	if role != claim.RoleMerger {
		return nil
	}
	snapshot, err := r.mergerHeldOnTheRecord(ctx, issue, true)
	if err != nil {
		return err
	}
	return r.designGateStandsInDispatch(ctx, issue, snapshot, "the merger of "+issue.Key)
}

func (r *outbox) mergerHeldOnTheRecord(ctx context.Context, issue record.Issue, withRoot bool) (gateSnapshot, error) {
	snapshot, err := r.readGateSnapshot(ctx, issue, withRoot)
	if err != nil {
		return gateSnapshot{}, err
	}
	if snapshot.closed {
		return gateSnapshot{}, wait.Errorf("the merger of %s waits for the design gate of %s to open", issue.Key, issue.Tree)
	}
	unrecorded, err := r.mergerNewsUnrecorded(ctx, issue)
	if err != nil {
		return gateSnapshot{}, err
	}
	if unrecorded {
		return gateSnapshot{}, wait.Errorf("the merger of %s waits for what changed in the approved design of %s to be recorded", issue.Key, issue.Tree)
	}
	return snapshot, nil
}

func (r *outbox) designGateStandsInDispatch(ctx context.Context, issue record.Issue, snapshot gateSnapshot, what string) error {
	var read []record.DesignGate
	for _, step := range record.TreeSteps(r.gatedSteps, snapshot.gates) {
		if gate, registered := snapshot.gates[step]; registered && !gate.OnBasis() && !gate.Carried {
			read = append(read, gate)
		}
	}
	if len(read) == 0 {
		return nil
	}
	if r.dispatch == nil {
		return fmt.Errorf("%s waits on a read of Dispatch's approval of the design gate of %s, and the outbox has no Dispatch client", what, issue.Tree)
	}
	root := snapshot.root
	if root == nil {
		return fmt.Errorf("%s waits on the design gate of %s, which the record holds no issue of", what, issue.Tree)
	}
	var held []string
	for _, gate := range read {
		step := gate.Step.OrSpec()
		approval, err := r.dispatch.Approval(ctx, gate.ArtifactID)
		if err != nil {
			return fmt.Errorf("%s waits on Dispatch's approval of %s, the %s document of %s, which it could not read: %w", what, gate.ArtifactID, step, gate.Issue, err)
		}
		if approval.IssueKey != "" && approval.IssueKey != gate.Issue {
			r.log.Info("outbox start passes over a gated step whose document Dispatch names on another issue, as a carried copy's", "issue", issue.Key,
				"tree", issue.Tree, "step", step, "artifact", gate.ArtifactID, "document_issue", approval.IssueKey)
			continue
		}
		if approval.Stands() {
			continue
		}
		var queued bool
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			queued, err = record.EnqueueGateSeed(ctx, tx, r.records, gate.Issue,
				record.GateSeed{ArtifactID: gate.ArtifactID, Step: step, Version: gate.LatestVersion, Generation: root.Generation}, r.now().UTC())
			return err
		}); err != nil {
			return fmt.Errorf("queue the gate seed of the %s step of %s: %w", step, gate.Issue, err)
		}
		owed := approval.OwesDigest()
		r.log.Info("outbox start waits: Dispatch does not show the approval of a gated step standing", "issue", issue.Key, "tree", issue.Tree,
			"step", step, "artifact", gate.ArtifactID, "state", approval.State, "latest_version", approval.LatestVersion, "digest_owed", owed, "seed_queued", queued)
		why := fmt.Sprintf("Dispatch shows the approval of %s, the %s document of %s, %s at its latest version %d", gate.ArtifactID, step, gate.Issue, approval.State, approval.LatestVersion)
		if owed {
			why += ", and owes that version's digest"
		}
		held = append(held, why)
	}
	if len(held) == 0 {
		return nil
	}
	return wait.Errorf("%s waits for Dispatch to show the approval of each gated document standing: %s", what, strings.Join(held, "; "))
}

func (r *outbox) roleWaitsForItsPod(ctx context.Context, row record.OutboxRow, issue record.Issue, slot claim.Agent, role claim.Role) error {
	pod, made, err := r.missingStartPodRole(ctx, issue, slot, role)
	if err != nil {
		if row.AwaitsPodSince == nil {
			return err
		}
		r.log.Warn("outbox start that waits for its pod could not read whether its plan defines the role of its step; it keeps its wait, and its next try reads the plan again",
			"row", row.ID, "issue", issue.Key, "role", role, "slot", slot, "error", err)
		return wait.Errorf("%w", heldPodWait(row.LastError))
	}
	if made == "" {
		return nil
	}
	return wait.Errorf("%s%s of %s, in the pod %s built %s: %w", pods.StartWaitsForPodPrefix, role, issue.Key, pod, made, runtime.ErrAwaitsPodUpdate)
}

func (r *outbox) missingStartPodRole(ctx context.Context, issue record.Issue, slot claim.Agent, role claim.Role) (pod, made string, err error) {
	podRoles, ok := r.supervisor.deps.Runtime.(runtime.IssuePodRoles)
	if !ok {
		return "", "", nil
	}
	judged := role
	if runtime.OtherSlot(slot, role) {
		read := r.planRole
		if read == nil {
			read = planRoleOnPool(r.pool)
		}
		_, defined, err := read.of(ctx, issue.Key, role)
		if err != nil {
			return "", "", fmt.Errorf("start %s of %s: read whether its plan defines the role %s: %w", role, issue.Key, role, err)
		}
		judged = runtime.JudgedRole(defined, slot, role)
	}
	pod, lack := podRoles.PodLacks(issue.Key, slot, judged)
	if !lack.Any() {
		return "", "", nil
	}
	return pod, podMade(runtime.JudgedLack(lack, judged, role), slot, role), nil
}

type heldPodWait string

func (w heldPodWait) Error() string { return string(w) }

func (heldPodWait) Unwrap() error { return runtime.ErrAwaitsPodUpdate }

func podMade(lack runtime.PodLack, slot claim.Agent, role claim.Role) string {
	if lack.Slot {
		return "without " + lack.Names(slot, role)
	}
	return "before the issue's plan named " + string(role)
}

func (r *outbox) whyLookStartActsNot(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue) (string, error) {
	var check *record.ProductionCheck
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		check, err = r.records.ProductionCheckAt(ctx, tx, row.Issue, payload.CheckOpenedAt)
		return err
	}); err != nil {
		return "", fmt.Errorf("read the production check of %s's look start: %w", issue.Key, err)
	}
	look := supervise.CheckLook{Look: payload.CheckLook, OpenedAt: payload.CheckOpenedAt}
	return record.WhyLookDoesNotHold(&issue, check, payload.Role, look, payload.LookID), nil
}

func (r *outbox) retroHolds(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue, agent claim.Token) (bool, error) {
	key := record.TaskRetroKey{Issue: row.Issue, Generation: payload.RetroRun, Task: payload.PlanTask}
	var retro *record.RunRetro
	var held bool
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		retro, err = readTaskRetro(ctx, tx, r.records, key, agent)
		if err != nil || retro == nil {
			return err
		}
		plan, err := r.records.Plan(ctx, tx, key.Issue, key.Generation)
		held = err == nil && record.TaskRetroHolds(issue, plan, *retro)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("read the retro of %s run %d task %q: %w", key.Issue, key.Generation, key.Task, err)
	}
	var why string
	switch {
	case retro == nil:
		why = "the issue has no record of the run"
	case !held:
		why = fmt.Sprintf("the issue stands in %s (%s) at generation %d, where the retro of run %d takes no task", issue.Phase, issue.Status,
			issue.Generation, payload.RetroRun)
	case !retro.AfterClose():
		why = "no retro of no phase, after a close or beside the merge, was opened on the run"
	case !retro.Open():
		why = fmt.Sprintf("the retro ended %s (%s)", retro.Outcome, retro.EndedHow())
	case retro.Agent != agent:
		why = fmt.Sprintf("the retro is %s's", retro.Agent)
	default:
		return true, nil
	}
	r.log.Info("retro start finishes without acting", "row", row.ID, "issue", row.Issue, "run", payload.RetroRun, "role", payload.Role,
		"claim", agent, "wake", payload.WakeKind, "why", why)
	return false, nil
}

func (r *outbox) retroWakeHolds(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue) (bool, error) {
	why := ""
	if current := issue.GenerationOf(payload.Op, payload.Role); payload.Generation != current {
		why = fmt.Sprintf("the root's architect serves run %d", current)
	} else if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		why, err = workflow.RetroWakeStands(ctx, r.records, tx, issue, r.now())
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether the wake of row %d of %s stands: %w", row.ID, issue.Key, err)
	}
	if why == "" {
		return true, nil
	}
	r.log.Info("retro wake of the root architect finishes without acting", "row", row.ID, "issue", row.Issue, "wake", payload.WakeKind,
		"why", why)
	return false, nil
}

func (r *outbox) reopenTreeForRetro(ctx context.Context, row record.OutboxRow, issue record.Issue) error {
	lifecycle, reopened, err := r.trees.ReopenTreeForRetro(ctx, r.project, issue.Tree)
	if err != nil {
		return fmt.Errorf("reopen the lifecycle of tree %s for the retro start of row %d: %w", issue.Tree, row.ID, err)
	}
	if reopened {
		r.log.Info("outbox retro start reopened the lifecycle of a tree past its linger", "row", row.ID, "issue", issue.Key,
			"tree", issue.Tree, "epoch", lifecycle.Epoch)
	}
	return nil
}

func (r *outbox) checkWake(ctx context.Context, row record.OutboxRow, payload record.CheckWakeDue) error {
	fact := intake.CheckWakeOf(row.Issue, payload)
	if payload.WakeAt.IsZero() {
		fact.LegacyRowID, fact.LegacyLeaseToken = row.ID, row.LeaseToken
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("%s%s:%d", record.CheckWakeEventPrefix, row.Issue, row.ID), fact, r.handlers...); err != nil {
		return fmt.Errorf("wake %s's production check at look %d: %w", row.Issue, payload.Look, err)
	}
	return nil
}

func (r *outbox) checkBound(ctx context.Context, row record.OutboxRow, payload record.CheckBound) error {
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("check-bound:%s:%d", row.Issue, row.ID),
		intake.CheckBound{Issue: row.Issue, OpenedAt: payload.OpenedAt}, r.handlers...); err != nil {
		return fmt.Errorf("apply the bound of %s's production check: %w", row.Issue, err)
	}
	return nil
}

func (r *outbox) startEntry(ctx context.Context, issue record.Issue, role claim.Role, token claim.Token) (int64, record.Run, error) {
	var entry int64
	var run record.Run
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if role == claim.RoleArchitect {
			var err error
			entry, run, err = roleEntryTx(ctx, tx, r.records, issue.Key, role)
			return err
		}
		var err error
		run, _, err = r.records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, token)
		entry = run.Entry.Entry
		return err
	}); err != nil {
		return 0, record.Run{}, fmt.Errorf("read the entry of %s's claim %s: %w", issue.Key, token, err)
	}
	return entry, run, nil
}

func roleEntryTx(ctx context.Context, tx pgx.Tx, records record.Store, issue string, role claim.Role) (int64, record.Run, error) {
	if role == claim.RoleArchitect {
		rows, err := records.Phases(ctx, tx, issue)
		if err != nil {
			return 0, record.Run{}, err
		}
		return record.ArchitectRow(rows).Entry, record.Run{}, nil
	}
	runs, err := records.EntryRuns(ctx, tx, []string{issue})
	if err != nil {
		return 0, record.Run{}, err
	}
	run, _ := record.RoleEntryRun(runs, issue, role)
	return run.Entry.Entry, run, nil
}

func (r *outbox) markSignOff(ctx context.Context, machine *supervise.Machine, token claim.Token, row record.OutboxRow,
	payload record.SuperviseRequest, issue string, held supervise.Claim) (bool, error) {
	if !payload.AfterSignOff {
		return false, nil
	}
	entry, carried := payload.Entry, false
	if payload.WakeKind == pods.WakePause {
		entry = held.SignOffMarkEntry
		var err error
		if carried, err = r.signOffCarriedOn(ctx, issue, payload.Generation, held); err != nil {
			return false, err
		}
		if !carried {
			if err := machine.EndSignOffMark(ctx, row.ID); err != nil {
				return false, fmt.Errorf("end the sign-off mark of claim %s for a pause's start of work the issue left: %w", token, err)
			}
			r.log.Info("outbox pause start of the merger carries no sign-off mark: the issue left the work of the start it carries on",
				"row", row.ID, "issue", issue, "entry", entry)
			return false, nil
		}
	}
	mark, err := store.MarkClaimSignOff(ctx, r.pool, token, row.ID, row.CreatedAt.UTC(), entry)
	if err != nil {
		return false, err
	}
	if mark.Row != 0 {
		if err := machine.Handle(ctx, mark); err != nil {
			return false, fmt.Errorf("mark claim %s for the merger's start after the owner's sign-off: %w", token, err)
		}
	}
	return carried, nil
}

func (r *outbox) signOffCarriedOn(ctx context.Context, key string, generation uint64, held supervise.Claim) (bool, error) {
	if held.SignOffMarkAt.IsZero() {
		return false, nil
	}
	var carried bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, key)
		if err != nil || issue == nil || generation != 0 && generation != issue.Generation {
			return err
		}
		stands, err := stepStandsIn(ctx, tx, r.records, key, issue.Generation, held.Token, phase.Merging, "")
		if err != nil || !stands {
			return err
		}
		carried, err = signOffEntryHolds(ctx, r.records, tx, *issue, held.SignOffMarkEntry)
		return err
	}); err != nil {
		return false, fmt.Errorf("read %s for the work of the merger's start a pause carries on: %w", key, err)
	}
	return carried, nil
}

func farSideQuoted(text string) string {
	return strconv.Quote(storetext.FarSideErrorEnds(text))
}

func (r *outbox) validateWorkspaceRemove(ctx context.Context, row record.OutboxRow, payload record.WorkspaceRemove) (record.Issue, outboxkit.Verdict, error) {
	if r.supervisor == nil {
		return record.Issue{}, outboxkit.Verdict{}, errors.New("workspace removal has no claim supervisor")
	}
	if r.podsProvision() {
		return record.Issue{}, outboxkit.Verdict{Drop: "the runtime owns workspace removal"}, nil
	}
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return record.Issue{}, outboxkit.Verdict{}, err
	}
	if payload.Tree != "" && payload.Tree != issue.Tree {
		r.log.Info("outbox workspace removal of a tree the issue left; finished without acting", "row", row.ID, "issue", issue.Key,
			"tree", payload.Tree, "current", issue.Tree, "linger", payload.Linger)
		return record.Issue{}, outboxkit.Verdict{Drop: "the issue left the tree"}, nil
	}
	root, err := r.root(ctx, issue)
	if err != nil {
		return record.Issue{}, outboxkit.Verdict{}, err
	}
	if root == nil || !root.LingersAt(payload.Linger) {
		r.log.Info("outbox workspace removal of a linger that has ended; finished without acting", "row", row.ID, "issue", issue.Key,
			"tree", issue.Tree, "linger", payload.Linger)
		return record.Issue{}, outboxkit.Verdict{Drop: "the linger ended"}, nil
	}
	return issue, outboxkit.Verdict{}, nil
}

func (r *outbox) removeWorkspace(ctx context.Context, row record.OutboxRow, _ record.WorkspaceRemove, issue record.Issue) error {
	for _, machine := range r.claimsOfIssue(row.Issue) {
		if held := machine.Claim(); !held.RunsNothing() {
			return wait.Errorf("workspace removal of %s waits for the tree's close to end claim %s (%s)", row.Issue, held.Token, held.State)
		}
	}
	repo, err := issue.Repository()
	if err != nil {
		return fmt.Errorf("locate workspace for %s: %w", row.Issue, err)
	}
	working, err := workspace.Location(r.stateDir, repo, row.Issue)
	if err != nil {
		return fmt.Errorf("locate workspace for %s: %w", row.Issue, err)
	}
	issueTurn, releaseIssue := r.provisions.issues.take(working.Dir)
	defer releaseIssue()
	issueTurn.Lock()
	defer issueTurn.Unlock()
	store, releaseStore := r.provisions.stores.take(working.Clone, r.acts.CloneLockAcross)
	defer releaseStore()
	if err := r.acts.RemoveIssue(ctx, working, store, r.removalLines(row.Issue)); err != nil {
		return fmt.Errorf("remove workspace for %s: %w", row.Issue, err)
	}
	review, err := workspace.ReviewLocation(r.stateDir, repo, row.Issue)
	if err != nil {
		return fmt.Errorf("locate the review clone of %s: %w", row.Issue, err)
	}
	if err := workspace.RemoveReviewClone(review); err != nil {
		return fmt.Errorf("remove the review clone of %s: %w", row.Issue, err)
	}
	return nil
}

func (r *outbox) removalLines(key string) paneuser.Lines {
	return paneuser.Lines{Log: r.log, Level: slog.LevelWarn, Message: "workspace removal: ", Attrs: []any{"issue", key}}
}

func (r *outbox) recordedIssue(ctx context.Context, key string) (*record.Issue, error) {
	var issue *record.Issue
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(ctx, tx, key)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read workflow issue %s: %w", key, err)
	}
	return issue, nil
}

func (r *outbox) issue(ctx context.Context, key string) (record.Issue, error) {
	issue, err := r.recordedIssue(ctx, key)
	if err != nil {
		return record.Issue{}, err
	}
	if issue == nil {
		return record.Issue{}, fmt.Errorf("workflow issue %s is not recorded", key)
	}
	return *issue, nil
}
