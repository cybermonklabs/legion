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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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
	pool                    *store.Pool
	records                 record.Store
	dispatch                dispatch.Client
	notices                 outboxNotices
	queueWorkerEvent        workerEventQueue
	owedMu                  sync.Mutex
	owed                    map[int64]roleNotice
	catchUps                *catchUpPacing
	supervisor              *supervisor
	trees                   outboxTrees
	tokens                  appauth.Tokens
	handlers                []intake.Handler
	putProjectController    func(context.Context, string, dispatch.ProjectControllerPublication) (dispatch.ProjectControllerRecord, error)
	controllerP0            bool
	project                 string
	dispatchProject         string
	stateDir                string
	gitOrigin               workspace.GitOrigin
	gatedSteps              []record.DesignStep
	engine                  *workflow.Engine
	log                     *slog.Logger
	alerts                  *alertline.Route
	owedDelivered           func(ctx context.Context, issue string, id core.EffectID, at time.Time) error
	corePoint               func(ctx context.Context, issue string, point record.CorePoint) error
	coreNow                 func() time.Time
	coreClock               supervise.Clock
	backstop                time.Duration
	mergeReads              mergeReadPassCount
	closeReads              closeReadStreaks
	idleReleases            bool
	pauseStopViews          func(issue string) stopViews
	readPullRequest         func(context.Context, record.PullRequest) (githubrest.Client, githubPullRequest, error)
	followHead              func(context.Context, githubrest.Client, record.PullRequest, githubPullRequest) (record.PullRequest, error)
	applyMergeability       func(ctx context.Context, github githubrest.Client, pr record.PullRequest, pull githubPullRequest, readAt time.Time, eventID string) (intake.PullRequestMergeability, error)
	readMergeabilityAnswer  func(context.Context, record.PullRequest, githubPullRequest, time.Time) (githubPullRequest, time.Time)
	applyMergeabilityAnswer func(context.Context, githubrest.Client, record.PullRequest, githubPullRequest, time.Time, string) (intake.PullRequestMergeability, error)
	mergeStateWait          func() time.Duration
	queueMergeStateFollow   func(follow *record.PullRequest)
	readLinkedPullRequest   func(ctx context.Context, issue, repo string, number int) (linkRead, error)
	linkHead                func(repo string, number int, answered, branch string)
	openPullRequestsOn      func(ctx context.Context, repo, branch string) ([]githubrest.PullRequest, error)
	heardSpelling           func(repo string) string
	streamAt                func(ctx context.Context) (intake.StreamPoint, error)
	podEnded                func(context.Context, []string)
	prepareHandover         func(context.Context, intake.Handover) (intake.Handover, error)
	now                     func() time.Time
	clock                   supervise.Clock
	closeReadClock          func() time.Time
	sweepEvery              time.Duration
	acts                    workspaceActs
	provisions              provisionLocks
	githubAPI               string
	repositories            *repositories
	privateNameRules        *leakguard.RuleSet
	limitsMu                sync.Mutex
	limits                  map[githubrest.Budget]rateLimit
	release                 *projectRelease
	releaseStopped          *releaseStoppedClaims
	hold                    func(record.OutboxRow) bool
	beforeStartTask         func(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest)
	beforeStatusWrite       func(record.OutboxRow)
	failFinish              func(record.OutboxRow) error
	issueLocks              *issuelock.Locks
	refreshPause            func(context.Context) error
	unheldWarned            sync.Map
	controllerLaunched      bool
	beforeUndeliveredEnd    func(record.OutboxRow)
	marks                   runtime.GatewayClassWriter
	runs                    func(record.OutboxLane) bool
	mu                      sync.Mutex
	running                 bool
	laneCtx                 context.Context
	lanes                   map[record.LaneKey]*outboxLane
	laneCount               func(int)
	permits                 *lanePermits
	wg                      sync.WaitGroup
}

type outboxNotices interface {
	notify.Publisher
	RoleHolder(ctx context.Context, role string) (holder, state string, err error)
}

type outboxTrees interface {
	Pool() *store.Pool
	IssueSuspension(ctx context.Context, project string, closing store.IssueClose, outOfWorkflow func(status string) bool) (bool, error)
	IssueRelease(ctx context.Context, project string, release store.IssueReleased, outOfWorkflow func(status string) bool) (store.ReleaseDecision, error)
	CommitIssueRelease(ctx context.Context, project string, release store.IssueReleased, fence store.PauseStopFence, outOfWorkflow func(status string) bool) (store.ReleaseDecision, error)
	IssueReleaseStop(ctx context.Context, project, issue string, row int64) (store.ReleaseDecision, error)
	IssueReleaseCheck(ctx context.Context, project, issue string, row int64) (store.ReleaseDecision, error)
	ReleaseSuspendedClaim(ctx context.Context, project, issue string, token claim.Token, row int64) error
	CancelIssueRelease(ctx context.Context, project, issue string, woken store.ReleaseWokenRow, outOfWorkflow func(status string) bool,
		paused store.ReleaseCancelPause) (store.ReleaseCancelled, error)
	DeclineIssueRelease(ctx context.Context, project, issue string, decline store.IdleReleaseDecline, woken store.ReleaseWokenRow,
		outOfWorkflow func(status string) bool, paused store.ReleaseCancelPause) (store.ReleaseCancelled, error)
	ForgetIdleDecline(ctx context.Context, project, issue string) error
	MergedHeads(ctx context.Context, project, issue string) ([]string, error)
	DeclineLeftPodClose(ctx context.Context, project, issue string, decline store.IdleReleaseDecline) (bool, error)
	LeftPodTurned(ctx context.Context, project, issue string, turnStart time.Time) (bool, error)
	PodReleaseConfirmationNow(ctx context.Context, project, issue, pod string) (store.PodReleaseConfirmation, bool, error)
	UsePodReleaseConfirmation(ctx context.Context, project, issue, pod string, id int64, act store.PodReleaseAct, at time.Time) (bool, error)
	ReleaseIdleIssueTx(ctx context.Context, tx pgx.Tx, project, issue string, decide store.IdleReleaseDecide) (bool, error)
	ClearIssueRelease(ctx context.Context, project, issue string) error
	DeleteIssuePodDisks(ctx context.Context, issue string) error
	NoteReleaseTeardown(ctx context.Context, project, issue string, release int64, teardown store.ReleaseTeardown) error
	StoredClaimMayRun(ctx context.Context, token claim.Token, row int64) (bool, error)
	StoredClaimMayRunIn(ctx context.Context, token claim.Token, tree string) (bool, error)
	ReserveWorkflowTreeCleanup(ctx context.Context, project, tree string, rootGeneration uint64) (treelifecycle.Lifecycle, bool, error)
	CleanupReservedTree(ctx context.Context, project, tree string, epoch uint64, releaser store.TreeReleaser) error
	ReopenTreeForRetro(ctx context.Context, project, tree string) (treelifecycle.Lifecycle, bool, error)
	TakeDeliveryWake(ctx context.Context, project, issue string, token claim.Token, role claim.Role, generation uint64, at time.Time, mark int64) (store.DeliveryWake, error)
	OpenPodResume(ctx context.Context, project, issue string, token claim.Token) (id, pause int64, found bool, err error)
	WokenClaim(ctx context.Context, project, issue string, token claim.Token) (bool, error)
	CancelPodBackstopsOf(ctx context.Context, project, issue string, token claim.Token) error
	ReleasedClaimsIn(ctx context.Context, project, issue string) ([]supervise.Claim, error)
	ClaimStatesIn(ctx context.Context, project, issue string) (store.ClaimStates, error)
	ArmPodBackstop(ctx context.Context, backstop store.PodWakeBackstop) error
	PauseByID(ctx context.Context, id int64) (store.Pause, error)
	EndPauseStop(ctx context.Context, pause int64, token claim.Token, end store.PauseStopEnd, at time.Time) (bool, error)
	StoppedByAPause(ctx context.Context, project, issue string, token claim.Token) (int64, error)
	EndPausePodHold(ctx context.Context, project, issue string, end store.PausePodHoldEnd, at time.Time) (bool, error)
}

func newOutbox(pool *store.Pool, records record.Store, client dispatch.Client, publisher outboxNotices, supervisor *supervisor, trees outboxTrees, tokens appauth.Tokens, handlers []intake.Handler,
	owedDelivered func(ctx context.Context, issue string, id core.EffectID, at time.Time) error, corePoint func(ctx context.Context, issue string, point record.CorePoint) error, coreNow func() time.Time,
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

func (r *outbox) publish(ctx context.Context, row record.OutboxRow, topic, message string, payload any, dedupeKey string, roles ...claim.Role) error {
	_, err := r.publishTo(ctx, row, topic, message, payload, dedupeKey, roles...)
	return err
}

func (r *outbox) publishTo(ctx context.Context, row record.OutboxRow, topic, message string, payload any, dedupeKey string, roles ...claim.Role) (string, error) {
	if err := r.heldBack(ctx, topic, dedupeKey); err != nil {
		return "", err
	}
	if err := r.beforeRoleSend(ctx, row); err != nil {
		return "", err
	}
	message, payload, dedupeKey, err := r.firstPublish(ctx, row, message, payload, dedupeKey)
	if err != nil {
		return "", err
	}
	if before, sent := r.sentBefore(ctx, row); sent {
		return before.holder, nil
	}
	holder, err := r.notices.Publish(ctx, topic, message, payload, dedupeKey)
	if err == nil {
		r.recordRoleNotice(ctx, row, topic, message, holder, false, payload, dedupeKey, roles)
	}
	return holder, withListenerRetry(err)
}

func (r *outbox) publishKept(ctx context.Context, row record.OutboxRow, topic, message string, payload any, dedupeKey string, roles ...claim.Role) (bool, error) {
	if err := r.heldBack(ctx, topic, dedupeKey); err != nil {
		return false, err
	}
	if err := r.beforeRoleSend(ctx, row); err != nil {
		return false, err
	}
	message, payload, dedupeKey, err := r.firstPublish(ctx, row, message, payload, dedupeKey)
	if err != nil {
		return false, err
	}
	if before, sent := r.sentBefore(ctx, row); sent {
		return before.kept, nil
	}
	kept, holder, err := r.notices.PublishKept(ctx, topic, message, payload, dedupeKey)
	if err == nil {
		r.recordRoleNotice(ctx, row, topic, message, holder, kept, payload, dedupeKey, roles)
	}
	return kept, withListenerRetry(err)
}

func (r *outbox) firstPublish(ctx context.Context, row record.OutboxRow, message string, payload any, dedupeKey string) (string, any, string, error) {
	if first := row.FirstPublish; first != nil {
		return first.Message, json.RawMessage(first.Payload), first.DedupeKey, nil
	}
	if r.pool == nil || r.records == nil {
		return "", nil, "", fmt.Errorf("outbox row %d: the outbox has no store to keep its first publish in", row.ID)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", nil, "", fmt.Errorf("encode the payload of outbox row %d: %w", row.ID, err)
	}
	composed := record.FirstPublish{Message: message, Payload: string(encoded), DedupeKey: dedupeKey}
	var kept record.FirstPublish
	keeping, cancel := pg.BoundAfterAcquire(ctx, firstPublishAcquire, firstPublishWrite)
	defer cancel()
	if err := store.Transact(keeping, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		kept, err = r.records.KeepFirstPublish(ctx, tx, row.ID, row.LeaseToken, composed)
		return err
	}); err != nil {
		return "", nil, "", fmt.Errorf("keep the first publish of outbox row %d before it is sent: %w", row.ID, err)
	}
	if kept != composed {
		return kept.Message, json.RawMessage(kept.Payload), kept.DedupeKey, nil
	}
	return message, payload, dedupeKey, nil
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
				log := r.log
				if log == nil {
					log = slog.Default()
				}
				log.Warn("outbox: not publishing to a claim that records a session it does not hold",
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
	if !found || c.State != supervise.StateRetired {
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

// roleRefusal is one classified final answer, shared by diagnostics and durable outcomes.
type roleRefusal struct {
	status int
	code   string
	stream bool
	detail string
	cause  error
}

// classifyRoleRefusal is the final answer err carries, nil for none. The listener's refusal of the
// message itself (notify.ErrMessageRefused) is none here: it ends the row by its own rule, with one
// ERROR line and no follow-up of the kind (messageRefused, permanentRefusal, finishRefused), so each
// flow returns it as the run's failure.
func classifyRoleRefusal(err error) *roleRefusal {
	var refused notify.ErrMessageRefused
	if err == nil || errors.As(err, &refused) {
		return nil
	}
	var stream notify.ErrStreamRefused
	refusal := roleRefusal{cause: err}
	if errors.As(err, &stream) {
		refusal.status, refusal.code = http.StatusConflict, listenerwire.CodeStreamRefused
		refusal.stream, refusal.detail = true, stream.Message
	} else if answer, final := notify.FinalRefusal(err); final {
		refusal.status, refusal.code = answer.Status, answer.Code
	} else {
		return nil
	}
	return &refusal
}

// noticeOutcome is what a notice of a pod no path can read writes on the store's record of that
// read for f (noReaderEnd). The stream's refusal is a far side's text, and the record
// outlives the row, so it keeps that text as the row keeps its error (storetext.FarSideError).
func (f *roleRefusal) noticeOutcome() string {
	if f == nil {
		return "not delivered: the listener refuses the notice however often it is sent"
	}
	if f.stream {
		return fmt.Sprintf("not delivered: the message bus stream refused the notice (%s)", storetext.FarSideError(f.detail))
	}
	answer := notify.ErrPublishRefused{Status: f.status, Code: f.code}
	return fmt.Sprintf("not delivered: the listener refused the notice (%s)", answer.Error())
}

func (f *roleRefusal) hookWhy() string {
	why := fmt.Sprintf("the Envoy listener refused it with status %d", f.status)
	if f.code != "" {
		why += " and code " + f.code
	}
	return why
}

// roleRefusalEnd is one run's final answer to a publish to one role, carried from its executor to
// settle, which finishes the row on it (permanentRefusal, finishRefused): cause is the answer,
// outcome what a notice of a pod no path can read writes as its end on the store's record of that
// read (noReaderEnd), and told the answer's one ERROR line. Only the finish that ends the
// row under its lease logs told, once it commits (endRefused, endNotice): after a finish that did
// not land, or under a lease another run took, the row's next run meets the same answer, so a line
// logged with the answer would say the row ended where it had not, and say it twice.
type roleRefusalEnd struct {
	cause   error
	outcome string
	told    func()
}

func newRoleRefusalEnd(cause error, outcome string, told func()) *roleRefusalEnd {
	return &roleRefusalEnd{cause: cause, outcome: outcome, told: told}
}

func (e *roleRefusalEnd) Error() string { return e.cause.Error() }

func (e *roleRefusalEnd) Unwrap() error { return e.cause }

// roleRefusalEndOf is refusal, a classified final answer, as the run's end: its line names noun,
// fields, and the answer's status and code, with the stream's refusal or the answer's error.
func (r *outbox) roleRefusalEndOf(refusal *roleRefusal, noun string, fields ...any) *roleRefusalEnd {
	line := "outbox " + noun + " finished undelivered: "
	fields = append(slices.Clip(fields), "status", refusal.status, "code", refusal.code)
	if refusal.stream {
		line += "the message bus stream refused the message"
		fields = append(fields, "refusal", refusal.detail)
	} else {
		line += "the listener refuses it however often it is sent"
		fields = append(fields, "error", refusal.cause)
	}
	return newRoleRefusalEnd(refusal.cause, refusal.noticeOutcome(), func() { r.log.Error(line, fields...) })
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

const outboxErrorInFull = "outbox row's error in full; the row and the lines about it keep its start"

func (r *outbox) settle(ctx context.Context, row record.OutboxRow, err error) {
	if errors.Is(err, record.ErrOutboxLeaseLost) {
		return
	}
	if errors.Is(err, record.ErrNoticeEnded) {
		if finishErr := r.finishEndedNotice(ctx, row, err); finishErr != nil {
			r.log.Error("outbox notice terminal end not recorded; it runs again when its lease expires", "row", row.ID, "error", finishErr)
		}
		return
	}
	if err != nil {
		r.noteLimit(row, err)
		kept := storetext.FarSideError(err.Error())
		permanent := permanentRefusal(row, err)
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
		if r.endsLeftover(ctx, row, err) {
			return
		}
		if err := r.retry(ctx, row, err); errors.Is(err, record.ErrNoticeEnded) {
			if finishErr := r.finishEndedNotice(ctx, row, err); finishErr != nil {
				r.log.Error("outbox notice terminal end not recorded; it runs again when its lease expires", "row", row.ID, "error", finishErr)
			}
		} else if err != nil {
			r.log.Error("outbox row retry not recorded; it runs again when its lease expires", "row", row.ID, "error", err)
		}
		return
	}
	if record.LaneOf(row.Kind) == record.LaneState || row.Kind == record.OutboxKindGatewayClass {
		return
	}
	if err := r.finish(ctx, row); err != nil {
		r.log.Error("outbox row finish not recorded; it runs again when its lease expires", "row", row.ID, "error", err)
	}
}

func (r *outbox) logWait(ctx context.Context, level slog.Level, row record.OutboxRow, text string) {
	r.log.Log(ctx, level, "outbox row waits", "row", row.ID, "kind", row.Kind, "issue", row.Issue,
		"attempts", row.Attempts, "error", text)
}

const (
	leftoverLinkReadAttempts = 24
	leftoverGateSeedAge      = 24 * time.Hour
)

func (r *outbox) endsLeftover(ctx context.Context, row record.OutboxRow, cause error) bool {
	var bound string
	switch {
	case row.Kind == record.OutboxKindPullRequestLinkRead && row.Attempts+1 >= leftoverLinkReadAttempts:
		bound = fmt.Sprintf("%d failed attempts", leftoverLinkReadAttempts)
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
	switch err := r.finishLeased(ctx, row); {
	case errors.Is(err, record.ErrOutboxLeaseLost):
		return true
	case err != nil:
		r.log.Error("outbox row finish not recorded; it runs again when its lease expires", "row", row.ID, "error", err, "cause", kept)
		return true
	}
	r.log.Error("outbox row ends: its issue is out of the workflow and its read kept failing past its bound",
		"row", row.ID, "kind", row.Kind, "issue", row.Issue, "attempts", row.Attempts+1, "queued_at", row.CreatedAt, "bound", bound, "error", kept)
	return true
}

// finishLeased deletes row where this run's lease still holds it, and answers ErrOutboxLeaseLost
// where it no longer does (FinishLeasedOutbox), after the test seam failFinish, as finish runs it.
func (r *outbox) finishLeased(ctx context.Context, row record.OutboxRow) error {
	if r.failFinish != nil {
		if err := r.failFinish(row); err != nil {
			return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
		}
	}
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken)
	})
}

func (r *outbox) deferral(kind record.OutboxKind, now time.Time) (rateLimit, bool) {
	r.limitsMu.Lock()
	defer r.limitsMu.Unlock()
	return standingLimit(r.limits, kind, now)
}

func (r *outbox) noteLimit(row record.OutboxRow, err error) {
	after, budget := githubrest.RetryAfter(err)
	if after <= 0 {
		return
	}
	until := r.now().UTC().Add(after)
	r.limitsMu.Lock()
	defer r.limitsMu.Unlock()
	if r.limits == nil {
		r.limits = map[githubrest.Budget]rateLimit{}
	}
	if held, ok := r.limits[budget]; !ok || until.After(held.until) {
		r.limits[budget] = rateLimit{row: row.ID, err: err, until: until}
	}
}

func (r *outbox) finish(ctx context.Context, row record.OutboxRow) error {
	if r.failFinish != nil {
		if err := r.failFinish(row); err != nil {
			return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
		}
	}
	step := ownerStepOfRow(row)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.lockOwedNotice(ctx, tx, row, true); err != nil {
			return err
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
		if err := r.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
			return err
		}
		return r.expediteNextRoleMessage(ctx, tx, row)
	}); err != nil {
		return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
	}
	return nil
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

const messageRefusedLine = "outbox row's message refused by the listener and dropped; no retry of the same message is taken, since the listener refuses it however often it is sent"

func (r *outbox) finishRefused(ctx context.Context, row record.OutboxRow, cause error) error {
	kept := storetext.FarSideError(cause.Error())
	if messageRefused(row.Kind, cause) {
		noReader, err := r.noReaderEnd(row, refusedNoReaderOutcome+kept)
		if err != nil {
			return err
		}
		told := func() {
			r.log.Error(messageRefusedLine, "row", row.ID, "kind", row.Kind, "issue", row.Issue, "attempts", row.Attempts, "error", kept)
		}
		if row.Kind == record.OutboxKindNotice {
			// A notice is one telling of its logical notice, which a later report of the same
			// publish could otherwise hold again: its end, the record and the finish commit together
			// as the local end of that telling (endNotice), with no hand-over of what it claims.
			if err := r.endNotice(ctx, row, false, noReader, told); err != nil {
				return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
			}
			return nil
		}
		if noReader != nil {
			return r.endRefusedNoReader(ctx, row, noReader, told)
		}
		var follow func(context.Context, pgx.Tx) error
		if row.Kind == record.OutboxKindRoleMessage {
			follow = func(ctx context.Context, tx pgx.Tx) error { return r.expediteNextRoleMessage(ctx, tx, row) }
		}
		return r.endRefused(ctx, row, follow, told, false)
	}
	var end *roleRefusalEnd
	if errors.As(cause, &end) && row.Kind != record.OutboxKindHookPrompt {
		return r.endRoleRefusal(ctx, row, end)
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
		rule, err := ruleFor(value.Kind)
		if err != nil {
			return fmt.Errorf("outbox row %d: %w", row.ID, err)
		}
		follow, told, dropsFence = rule.refused(r, row, value, cause)
	case record.MessagePost:
		notice, err := record.NewOutboxRow(row.Issue, messagePostRefused(row.Issue, value, cause), r.now().UTC())
		if err != nil {
			return err
		}
		follow = func(ctx context.Context, tx pgx.Tx) error { return r.records.Enqueue(ctx, tx, notice) }
		told = func() {
			r.log.Error("outbox Dispatch message refused and dropped; its architect is told", "row", row.ID, "issue", row.Issue, "error", kept)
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
			posts, err = r.tellHookPromptUndelivered(ctx, tx, row.Issue, value, undelivered.why)
			return err
		}
		warn := func() {
			r.log.Warn("outbox hook prompt finished undelivered; the issue's message names it", "row", row.ID, "issue", row.Issue,
				"hook", value.Hook, "role", value.Role, "message_posts_at", posts, "error", kept)
		}
		told = warn
		if end != nil {
			if r.failFinish != nil {
				if err := r.failFinish(row); err != nil {
					return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
				}
			}
			told = func() {
				end.told()
				warn()
			}
		}
	case record.IssueBranch:
		kind, _ := ghbranch.PermanentRefusal(cause)
		refusal := record.BranchRefusal{Issue: row.Issue, Generation: value.Generation, Row: row.ID, Write: record.BranchWriteCreate,
			Kind: string(kind), Reason: kept, RefusedAt: r.now().UTC()}
		if value.From != nil {
			refusal.Write = record.BranchWriteMove
		}
		var first bool
		follow = func(ctx context.Context, tx pgx.Tx) error {
			var err error
			if first, err = r.records.RefuseBranch(ctx, tx, refusal); err != nil || !first {
				return err
			}
			notice, err := record.NewOutboxRow(row.Issue, branchRefusedNotice(refusal), r.now().UTC())
			if err != nil {
				return err
			}
			return r.records.Enqueue(ctx, tx, notice)
		}
		told = func() {
			r.log.Error("outbox issue branch refused for good and dropped, and its architect is told once a generation",
				"row", row.ID, "issue", row.Issue, "write", refusal.Write, "refusal", refusal.Kind, "told", first, "error", kept)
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
		return store.Transact(ctx, r.pool, write)
	}
	if dropsFence {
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

// endRoleRefusal is finishRefused's finish of a row that publishes to one role, but a hook
// prompt, on the final answer its run carried (end): end's line is logged once the finish
// commits. A notice ends as the local end of its telling, its record of a read of a pod no path
// can read written in the same transaction (endNotice, which runs failFinish itself); a controller
// notice of such a pod writes its end on that record through endRefusedNoReader, since that write
// takes the project barrier; every other kind ends through endRefused, a role message making the
// next one to its role due.
func (r *outbox) endRoleRefusal(ctx context.Context, row record.OutboxRow, end *roleRefusalEnd) error {
	if row.Kind == record.OutboxKindNotice {
		noReader, err := r.noReaderEnd(row, end.outcome)
		if err != nil {
			return err
		}
		if err := r.endNotice(ctx, row, false, noReader, end.told); err != nil {
			return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
		}
		return nil
	}
	if r.failFinish != nil {
		if err := r.failFinish(row); err != nil {
			return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
		}
	}
	var follow func(context.Context, pgx.Tx) error
	switch row.Kind {
	case record.OutboxKindRoleMessage:
		follow = func(ctx context.Context, tx pgx.Tx) error { return r.expediteNextRoleMessage(ctx, tx, row) }
	case record.OutboxKindControllerNotice:
		noReader, err := r.noReaderEnd(row, end.outcome)
		if err != nil {
			return err
		}
		if noReader != nil {
			return r.endRefusedNoReader(ctx, row, noReader, end.told)
		}
	}
	return r.endRefused(ctx, row, follow, end.told, false)
}

// it ended on the store's record of that read (noReaderEnd), which takes the project barrier
func (r *outbox) endRefusedNoReader(ctx context.Context, row record.OutboxRow, end func(context.Context, pgx.Tx) error, told func()) error {
	if err := store.TransactScoped(ctx, r.pool, "finish a refused no-reader notice", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := end(ctx, tx); err != nil {
			return err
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
		Reason: fmt.Sprintf("Dispatch refused the message Legion was posting on %s, so it is on no issue and the daemon will not post it again. The message is %d characters and begins %q. Dispatch answered: %s",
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
	notice, err := record.NewOutboxRow(row.Issue, statusWriteRefused(row.Issue, payload, cause, wrote), r.now().UTC())
	if err != nil {
		return func(context.Context, pgx.Tx) error { return err }, nil, false
	}
	follow := func(ctx context.Context, tx pgx.Tx) error { return r.records.Enqueue(ctx, tx, notice) }
	told := func() {
		r.log.Error("outbox status write refused by Dispatch; its architect is told what the issue holds now",
			"row", row.ID, "issue", row.Issue, "status", payload.Status,
			"status_set", wrote.status, "reason_posted", wrote.reason, "error", storetext.FarSideError(cause.Error()))
	}
	return follow, told, false
}

// outboxRetryScheduler adds an error's timing constraints after the common retry policy.
type outboxRetryScheduler interface {
	scheduleRetry(time.Time, *record.OutboxRetry)
}

func scheduleOutboxRetry(cause error, now time.Time, retry *record.OutboxRetry) {
	var scheduler outboxRetryScheduler
	if errors.As(cause, &scheduler) {
		scheduler.scheduleRetry(now, retry)
	}
}

func (r *outbox) retry(ctx context.Context, row record.OutboxRow, cause error) error {
	now := r.nowFor(row.Kind)
	delay := retryDelay(row.Kind, row.Attempts)
	if meanwhile := (answeredMeanwhile{}); errors.As(cause, &meanwhile) {
		delay = fault.Backoff(row.Attempts)
	}
	if after, _ := githubrest.RetryAfter(cause); after > delay {
		delay = after
	}
	retry := record.OutboxRetry{NextAt: now.Add(delay)}
	if at, ok := wait.UntilAt(cause); ok && at.After(now) {
		due := at.UTC()
		retry.NextAt = due
		retry.EvaluateAt = &due
		r.log.Debug("outbox row waits until", "row", row.ID, "kind", row.Kind, "issue", row.Issue, "until", at)
	}
	scheduleOutboxRetry(cause, now, &retry)
	return r.retryAt(ctx, row, retry, cause)
}

var readAgainKinds = []record.OutboxKind{record.OutboxKindCloseRead, record.OutboxKindPullRequestLinkRead}

func retryDelay(kind record.OutboxKind, attempts int) time.Duration {
	if slices.Contains(readAgainKinds, kind) {
		return fault.BackoffUpTo(attempts, workflow.ReadAgainMost)
	}
	return fault.Backoff(attempts)
}

func (r *outbox) retryAt(ctx context.Context, row record.OutboxRow, retry record.OutboxRetry, cause error) error {
	retry.LastError = cause.Error()
	if errors.Is(cause, runtime.ErrAwaitsPodUpdate) {
		retry.AwaitsPodAt = new(r.now().UTC())
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.lockOwedNotice(ctx, tx, row, false); err != nil {
			return err
		}
		if err := r.recordOwedNotice(ctx, tx, row); err != nil {
			return err
		}
		return r.records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, retry)
	}); err != nil {
		return fmt.Errorf("retry outbox row %d: %w", row.ID, err)
	}
	return nil
}

type rateLimit struct {
	row   int64
	err   error
	until time.Time
}

var githubBudgets = map[record.OutboxKind][]githubrest.Budget{
	record.OutboxKindIssueBranch:           {githubrest.BudgetCore, githubrest.BudgetSecondary},
	record.OutboxKindTaskBranch:            {githubrest.BudgetCore, githubrest.BudgetSecondary},
	record.OutboxKindTaskPullRequestsClose: {githubrest.BudgetCore, githubrest.BudgetSecondary},
	record.OutboxKindMergeRead:             {githubrest.BudgetCore, githubrest.BudgetSecondary},
}

func standingLimit(limits map[githubrest.Budget]rateLimit, kind record.OutboxKind, now time.Time) (rateLimit, bool) {
	var latest rateLimit
	for _, budget := range githubBudgets[kind] {
		if limit, ok := limits[budget]; ok && limit.until.After(now) && limit.until.After(latest.until) {
			latest = limit
		}
	}
	return latest, !latest.until.IsZero()
}

func permanentRefusal(row record.OutboxRow, err error) bool {
	var end *roleRefusalEnd
	if messageRefused(row.Kind, err) || (row.Kind.WaitsForRole() && errors.As(err, &end)) {
		return true
	}
	switch row.Kind {
	case record.OutboxKindDispatchStatus, record.OutboxKindDispatchMessage, record.OutboxKindClaimRelease, record.OutboxKindCoreOutage:
		_, permanent := dispatch.PermanentRefusal(err)
		return permanent
	case record.OutboxKindIssueBranch:
		_, permanent := ghbranch.PermanentRefusal(err)
		return permanent
	case record.OutboxKindDesignGatesPublish:
		var refusal *dispatch.Error
		return errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == dispatch.IssueNotFound
	case record.OutboxKindRoleHoldersPublish:
		var refusal *dispatch.Error
		if !errors.As(err, &refusal) || refusal.Code == "" {
			return false
		}
		return refusal.Status == http.StatusBadRequest || (refusal.Status == http.StatusNotFound && refusal.Code == dispatch.IssueNotFound)
	case record.OutboxKindStateChange, record.OutboxKindStateAdmission, record.OutboxKindStateBoot:
		// The stream's refusal of the message itself (notify.ErrStreamRefused: a sealed stream, a
		// message past its maxima) is answered the same way however often it is sent, as the
		// failure policy's permanent refusals are, and the state lane publishes in sequence order
		// (record.LaneState), so such a row would hold every later state event of the project
		// behind it for ever.
		var stream notify.ErrStreamRefused
		return fault.EnvoyStatePublishFailure(err).Class == fault.Permanent || errors.As(err, &stream)
	case record.OutboxKindWorkerEvent:
		// The stream's refusal, as for a state row: the worker lane publishes a project's rows in
		// their order (record's outboxInOrder), so such a row would hold every later worker event of
		// the project behind it for ever.
		var stream notify.ErrStreamRefused
		return fault.EnvoyWorkerPublishFailure(err).Class == fault.Permanent || errors.As(err, &stream)
	case record.OutboxKindStepRecord, record.OutboxKindPlanRecord:
		return recordRefused(err)
	case record.OutboxKindAttestationRecord:
		return errors.Is(err, errAttestationNoStep) || recordRefused(err)
	case record.OutboxKindHookPrompt:
		var undelivered *keptRoleMessageUndelivered
		return errors.As(err, &undelivered)
	case record.OutboxKindControllerNotice:
		return errors.Is(err, alertline.ErrNoTopic)
	default:
		return false
	}
}

func messageRefused(kind record.OutboxKind, err error) bool {
	var refused notify.ErrMessageRefused
	return kind.WaitsForRole() && errors.As(err, &refused)
}

func (r *outbox) execute(ctx context.Context, row record.OutboxRow) error {
	err := r.run(ctx, row)
	if waitsForTheRoute(row.Kind) && dispatch.NoRoute(err) {
		return wait.Errorf("outbox row %d (%s) of %s waits for a Dispatch that serves the route: %v", row.ID, row.Kind, row.Issue, err)
	}
	return err
}

func waitsForTheRoute(kind record.OutboxKind) bool {
	return record.LaneOf(kind) == record.LaneRecord ||
		kind == record.OutboxKindRoleHoldersPublish || kind == record.OutboxKindProjectControllerPublish ||
		kind == record.OutboxKindCoreOutage
}

func (r *outbox) coreOutage(ctx context.Context, outage record.CoreOutage) error {
	if outage.Action == "end" {
		return r.dispatch.OutageEnd(ctx, outage.Project, outage.Item, outage.Effect)
	}
	_, err := r.dispatch.OutageJoin(ctx, dispatch.OutageJoin{
		Project: outage.Project, Item: outage.Item, Effect: outage.Effect,
		Kind: outage.Obligation.Kind, Subject: outage.Obligation.Subject, Episode: outage.Obligation.Episode,
		LastError: outage.LastError,
	})
	return err
}

func (r *outbox) run(ctx context.Context, row record.OutboxRow) error {
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return fmt.Errorf("decode outbox row %d: %w", row.ID, err)
	}
	switch value := payload.(type) {
	case record.StatusWrite:
		return r.status(ctx, row, value)
	case record.MessagePost:
		return r.message(ctx, row, value)
	case record.ClaimRelease:
		return r.releaseClaim(ctx, row, value)
	case record.Notice:
		return r.notice(ctx, row, value)
	case record.ControllerNotice:
		return r.controllerNotice(ctx, row, value)
	case record.CoreOutage:
		return r.coreOutage(ctx, value)
	case record.CorePoint:
		return r.corePoint(ctx, row.Issue, value)
	case record.SuperviseRequest:
		if err := r.supervise(ctx, row, value); err != nil {
			return err
		}
		return r.settleKept(ctx, row, value, false)
	case record.GateSeed:
		return r.seedGate(ctx, row, value)
	case record.PendingBasisSeed:
		return r.seedPendingBasis(ctx, row, value)
	case record.ReparentSeed:
		return r.seedReparent(ctx, row, value)
	case record.LingerClose:
		return r.linger(ctx, row, value)
	case record.IssueSuspend:
		return r.suspendIssue(ctx, row, value)
	case record.IssueWorkspaceCheck:
		return r.checkIssueWorkspace(ctx, row, value)
	case record.IssueRelease:
		return r.releaseIssue(ctx, row, value)
	case record.WorkspaceRemove:
		return r.removeWorkspace(ctx, row, value)
	case record.TaskCopyRemove:
		return r.removeTaskCopy(ctx, row, value)
	case record.RoleMessage:
		return r.roleMessage(ctx, row, value)
	case record.GatedStepsPublish:
		return r.publishGatedSteps(ctx, value)
	case record.ProjectControllerPublish:
		return r.publishProjectController(ctx, row.Issue)
	case record.DesignGatesPublish:
		return r.publishDesignGates(ctx, value)
	case record.RoleHoldersPublish:
		return r.publishRoleHolders(ctx, value)
	case record.StepRecord:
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
	case record.PlanRecord:
		return r.publishPlanRecord(ctx, row, value)
	case record.AttestationRecord:
		return r.publishAttestationRecord(ctx, row, value)
	case record.IssueBranch:
		return r.issueBranch(ctx, row, value)
	case record.TaskBranch:
		return r.taskBranch(ctx, row, value)
	case record.TaskPullRequestsClose:
		return r.closeTaskPullRequests(ctx, row, value)
	case record.CheckWakeDue:
		return r.checkWake(ctx, row, value)
	case record.CheckLook:
		return r.checkLook(ctx, row, value)
	case record.CheckBound:
		return r.checkBound(ctx, row, value)
	case record.WaitDue:
		_, err := intake.ApplyFact(ctx, r.pool, "outbox", "wait-due:"+value.ID,
			intake.WaitDue{Issue: row.Issue, ID: value.ID}, r.handlers...)
		return err
	case record.RetroBound:
		return r.retroBound(ctx, row, value)
	case record.PhaseEnded:
		return r.phaseEnded(ctx, row, value)
	case record.HookPrompt:
		return r.hookPrompt(ctx, row, value)
	case record.CapPrompt:
		return r.capPrompt(ctx, row, value)
	case record.UpdateAsk:
		return r.updateAsk(ctx, row, value)
	case record.MergeQueueRead:
		return r.mergeQueueRead(ctx, row, value)
	case record.MergeQueueRemoval:
		return r.mergeQueueRemoval(ctx, row, value)
	case record.DesignNewsReconcile:
		return r.designChanges(ctx, row)
	case record.ConflictConfirm:
		return r.conflictConfirm(ctx, row, value)
	case record.MergeForwardMessage:
		return r.mergeForwardMessage(ctx, row, value)
	case record.PullRequestLinkRead:
		return r.pullRequestLinkRead(ctx, row, value)
	case record.PullRequestBranchRead:
		return r.pullRequestBranchRead(ctx, row, value)
	case record.CloseRead:
		return r.closeRead(ctx, row)
	case record.CloseWaitPublish:
		return r.closeWaitPublish(ctx, row, value)
	case record.MergeRead:
		return r.mergeRead(ctx, row, value)
	case record.ForwardMergeRead:
		return r.forwardMergeRead(ctx, row, value)
	case record.StateChange, record.StateAdmission, record.StateBoot:
		return r.stateEvents(ctx, row, payload)
	case record.WorkerEvent:
		if r.notices == nil {
			return errors.New("worker event executor has no Envoy publisher")
		}
		_, err := r.notices.Publish(ctx, notify.WorkerTopic(r.project), value.Project+" worker event", value, record.OutboxPublishKey(row.ID, row.CreatedAt))
		return err
	case record.GatewayClass:
		return r.gatewayClass(ctx, row, value)
	default:
		return fmt.Errorf("outbox row %d: no executor for %T", row.ID, payload)
	}
}

const gatewayClassPace = 5 * time.Second

func (r *outbox) gatewayClass(ctx context.Context, row record.OutboxRow, payload record.GatewayClass) error {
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

func (r *outbox) status(ctx context.Context, row record.OutboxRow, payload record.StatusWrite) error {
	if r.dispatch == nil {
		return errors.New("dispatch status executor has no Dispatch client")
	}
	if r.beforeStatusWrite != nil {
		r.beforeStatusWrite(row)
	}
	rule, err := ruleFor(payload.Kind)
	if err != nil {
		return fmt.Errorf("outbox row %d: %w", row.ID, err)
	}
	defer r.issueLocks.Lock(row.Issue)()
	var held bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, err = r.records.OutboxLeased(ctx, tx, row.ID, row.LeaseToken)
		return err
	}); err != nil {
		return fmt.Errorf("read the lease of outbox row %d after its issue's lock: %w", row.ID, err)
	}
	if !held {
		r.log.Info("outbox status write finished without reading or writing Dispatch: its row was dropped, or another lane leased it, while it waited on its issue's lock",
			"row", row.ID, "issue", row.Issue)
		return nil
	}
	issue, err := r.dispatch.IssueRow(ctx, row.Issue)
	if err != nil {
		return fmt.Errorf("read Dispatch issue %s before status write: %w", row.Issue, err)
	}
	if issue, err = r.fenceUnlanded(ctx, row, payload, issue); err != nil {
		return err
	}
	proceed, err := rule.firstAttempt(ctx, r, row, payload, issue)
	if err != nil || !proceed {
		return err
	}
	if statusMoved(payload, issue) {
		return r.finishUnwrittenReading(ctx, row, payload)
	}
	if over, err := r.overAcceptance(ctx, row, payload, issue); err != nil || over {
		return err
	}
	var refused error
	if payload.Reason != "" {
		if err := r.message(ctx, row, record.MessagePost{Body: payload.Reason}); err != nil {
			if _, permanent := dispatch.PermanentRefusal(err); !permanent {
				return err
			}
			refused = err
		}
		if issue, err = r.dispatch.IssueRow(ctx, row.Issue); err != nil {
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

const statusWriteReads = 3

func (r *outbox) writeStatus(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, rule statusRowRule, read dispatch.Issue) error {
	send := r.patchStatus
	if payload.Kind == record.NextChangeStatusRow {
		send = (&nextChangeWrite{r: r, rule: rule}).send
	}
	for range statusWriteReads {
		if read.Status == payload.Status {
			r.log.Info("outbox status write found Dispatch already at its status and wrote nothing",
				"row", row.ID, "issue", row.Issue, "status", payload.Status)
			return nil
		}
		changed, err := send(ctx, row, payload, read)
		if err != nil || !changed {
			return err
		}
		if read, err = r.dispatch.IssueRow(ctx, row.Issue); err != nil {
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
			return r.finishUnwrittenReading(ctx, row, payload)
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

func (r *outbox) ownWrite(ctx context.Context, row record.OutboxRow, read dispatch.Issue, status string, unlanded func(error) bool, write func() error) error {
	if read.LastSeq < 1 {
		return write()
	}
	err := intake.WriteOwnStatus(ctx, r.pool, r.records, intake.OwnWrite{
		Asker:            record.OwnWriteAsker{Issue: row.Issue, ReadingSeq: read.LastSeq, Status: status, Operation: fmt.Sprintf("legion:outbox:%d", row.ID)},
		RetakesSameWrite: true,
		DropFailed: func(_ record.OwnWriteAsker, err error) {
			r.log.Warn("outbox could not drop the row of a status write Dispatch refused; the issue's next event past its reading takes it",
				"row", row.ID, "issue", row.Issue, "sequence", read.LastSeq, "error", err)
		},
		Send: func(_ record.OwnWriteAsker, recorded bool) (bool, error) {
			err := write()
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
	err := r.ownWrite(ctx, row, read, payload.Status, dispatch.Unlanded, func() error {
		_, err := r.dispatch.SetStatusAt(ctx, read, payload.Status)
		return err
	})
	if err == nil {
		return false, nil
	}
	if payload.Kind == record.ReassertStatusRow && dispatch.Kept(err) {
		r.log.Info("outbox set-back finished without writing: Dispatch kept the issue as it stands, since a person later closed an ancestor", "row", row.ID, "issue", row.Issue)
		return false, r.finishUnwrittenReading(ctx, row, payload)
	}
	var refusal *dispatch.Error
	if !errors.Is(err, errOwnWriteFenced) && (!errors.As(err, &refusal) || refusal.Code != "ISSUE_CHANGED") {
		return false, fmt.Errorf("set Dispatch issue %s to %s: %w", row.Issue, payload.Status, err)
	}
	return true, nil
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
	case record.ReassertStatusRow:
		return reassertRule{}, nil
	case record.HandOverStatusRow:
		return handOverRule{}, nil
	case record.CloseStatusRow:
		return closeRule{}, nil
	case record.NextChangeStatusRow:
		return nextChangeRule{}, nil
	default:
		return nil, fmt.Errorf("status row kind %q has no rule", kind)
	}
}

func statusMoved(payload record.StatusWrite, issue dispatch.Issue) bool {
	return issue.Status != payload.ObservedStatus && issue.Status != payload.Status
}

func (r *outbox) overAcceptance(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, shown dispatch.Issue) (bool, error) {
	if payload.Kind != record.OrdinaryStatusRow && payload.Kind != record.ReassertStatusRow && payload.Kind != record.NextChangeStatusRow ||
		payload.Status == shown.Status {
		return false, nil
	}
	var holds func(record.Issue) bool
	switch shown.Status {
	case workflow.PhaseStatus(phase.Retro):
		holds = record.Accepted
	case record.DoneStatus:
		holds = func(recorded record.Issue) bool { return recorded.Status == record.DoneStatus }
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

func (personHandoverRule) firstAttempt(_ context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (bool, error) {
	if statusMoved(payload, issue) {
		return true, nil
	}
	return r.personHandoverStands(row, issue), nil
}

func (personHandoverRule) stillWanted(_ context.Context, r *outbox, row record.OutboxRow, _ record.StatusWrite, read dispatch.Issue) (bool, error) {
	return r.personHandoverStands(row, read), nil
}

func (personHandoverRule) refused(r *outbox, row record.OutboxRow, payload record.StatusWrite, cause error) (func(context.Context, pgx.Tx) error, func(), bool) {
	return statusRefusalTold(r, row, payload, cause)
}

type reassertRule struct{}

func (reassertRule) firstAttempt(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (bool, error) {
	if issue.LastSeq <= payload.ObservedSeq {
		return true, nil
	}
	return r.setBackStands(ctx, row, payload)
}

func (reassertRule) stillWanted(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, _ dispatch.Issue) (bool, error) {
	return r.setBackStands(ctx, row, payload)
}

func (r *outbox) setBackStands(ctx context.Context, row record.OutboxRow, payload record.StatusWrite) (bool, error) {
	owed, events, err := r.setBackOwed(ctx, row, payload)
	if err != nil || owed {
		return owed, err
	}
	return false, r.finishUnwritten(ctx, row, events)
}

func (r *outbox) setBackOwed(ctx context.Context, row record.OutboxRow, payload record.StatusWrite) (bool, []json.RawMessage, error) {
	if payload.ObservedSeq == 0 {
		return true, nil, nil
	}
	events, err := r.dispatch.EventsAfter(ctx, row.Issue, payload.ObservedSeq)
	if err != nil {
		return false, nil, fmt.Errorf("read the Dispatch events of %s after %d before its set-back: %w", row.Issue, payload.ObservedSeq, err)
	}
	change, err := intake.FirstStatusChange(events, false)
	if err != nil {
		return false, nil, fmt.Errorf("read a Dispatch event of %s after %d before its set-back: %w", row.Issue, payload.ObservedSeq, err)
	}
	if change == nil {
		return true, events, nil
	}
	r.log.Info("outbox set-back finished without writing: the issue's status changed after the write it undoes",
		"row", row.ID, "issue", row.Issue, "seq", change.Seq, "actor", change.Actor.Name())
	return false, events, nil
}

func (r *outbox) finishUnwrittenReading(ctx context.Context, row record.OutboxRow, payload record.StatusWrite) error {
	if payload.Kind != record.ReassertStatusRow || payload.ObservedSeq == 0 {
		return nil
	}
	events, err := r.dispatch.EventsAfter(ctx, row.Issue, payload.ObservedSeq)
	if err != nil {
		r.log.Warn("outbox set-back finished without writing and queued no seed: the issue's events after the write it undoes could not be read",
			"row", row.ID, "issue", row.Issue, "after", payload.ObservedSeq, "error", err)
		return nil
	}
	return r.finishUnwritten(ctx, row, events)
}

func (r *outbox) finishUnwritten(ctx context.Context, row record.OutboxRow, events []json.RawMessage) error {
	change, err := intake.NewestStatusChangeTo(events)
	if err != nil {
		r.log.Warn("outbox set-back finished without writing and queued no seed: an event of the issue after the write it undoes could not be read",
			"row", row.ID, "issue", row.Issue, "error", err)
		return nil
	}
	if change == nil || !change.Actor.Person() || !record.AcceptedStatus(change.Status) {
		return nil
	}
	var deleted bool
	var queued int
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		deleted, queued = false, 0
		if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
			if errors.Is(err, record.ErrOutboxLeaseLost) {
				return nil
			}
			return err
		}
		deleted = true
		var err error
		queued, err = r.queueWaitingSeeds(ctx, tx, row.Issue)
		return err
	}); err != nil {
		return fmt.Errorf("finish the set-back of %s and queue the seeds of the steps waiting on it: %w", row.Issue, err)
	}
	if deleted {
		r.log.Info("outbox set-back finished without writing under a person's move to an accepted status, and queued the seeds of the steps waiting on its issue",
			"row", row.ID, "issue", row.Issue, "seq", change.Seq, "status", change.Status, "actor", change.Actor.Name(), "seeds", queued)
	}
	return nil
}

func (r *outbox) queueWaitingSeeds(ctx context.Context, tx pgx.Tx, issue string) (int, error) {
	gates, err := workflow.PendingOn(ctx, r.records, tx, issue)
	if err != nil || len(gates) == 0 {
		return 0, err
	}
	keys := make([]string, 0, len(gates))
	for _, gate := range gates {
		keys = append(keys, gate.Issue)
	}
	roots, err := r.records.IssuesOf(ctx, tx, r.dispatchProject, slices.Compact(keys))
	if err != nil {
		return 0, err
	}
	generations := make(map[string]uint64, len(roots))
	for _, root := range roots {
		if !record.Stopped(root) {
			generations[root.Key] = root.Generation
		}
	}
	return queueBasisSeeds(ctx, r.records, tx, gates, generations, r.now().UTC())
}

func (reassertRule) refused(r *outbox, row record.OutboxRow, payload record.StatusWrite, cause error) (func(context.Context, pgx.Tx) error, func(), bool) {
	return statusRefusalTold(r, row, payload, cause)
}

type handOverRule struct{}

func (handOverRule) firstAttempt(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (bool, error) {
	if statusMoved(payload, issue) {
		return false, r.dropHandover(ctx, row.Issue, payload)
	}
	if holds, err := r.handOverHolds(ctx, row, payload); err != nil || !holds {
		return false, err
	}
	if issue.Status == payload.Status && issue.HandedOver {
		return false, r.consumeHandover(ctx, row, payload, issue)
	}
	if err := r.ownWrite(ctx, row, issue, payload.Status, dispatch.Unlanded, func() error { return r.dispatch.HandOver(ctx, issue, payload.Status) }); err != nil {
		return false, fmt.Errorf("hand Dispatch issue %s to Legion as %s: %w", row.Issue, payload.Status, err)
	}
	return false, r.consumeHandover(ctx, row, payload, issue)
}

func (handOverRule) stillWanted(_ context.Context, _ *outbox, row record.OutboxRow, _ record.StatusWrite, _ dispatch.Issue) (bool, error) {
	return false, fmt.Errorf("outbox row %d: a hand-over's first attempt finishes its row, so it cannot reach the retry's rule", row.ID)
}

func (handOverRule) refused(r *outbox, row record.OutboxRow, payload record.StatusWrite, _ error) (func(context.Context, pgx.Tx) error, func(), bool) {
	follow := func(ctx context.Context, tx pgx.Tx) error {
		return r.records.DeleteHandoverAt(ctx, tx, row.Issue, payload.HandOverTree, payload.HandOverLinger)
	}
	told := func() {
		r.log.Warn("outbox hand-over refused by Dispatch; its fence is dropped and the child is not handed to Legion",
			"row", row.ID, "issue", row.Issue, "tree", payload.HandOverTree, "linger", payload.HandOverLinger)
	}
	return follow, told, true
}

func (r *outbox) fenceUnlanded(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (dispatch.Issue, error) {
	if payload.Kind != record.ReassertStatusRow || issue.LastSeq != payload.ObservedSeq || issue.Status == payload.ObservedStatus {
		return issue, nil
	}
	fence := fmt.Sprintf("The daemon's %s write of %s may not have landed when it was made: this message ends any chance that it lands later. "+
		"If it landed before this message, the daemon writes %s back.", payload.ObservedStatus, row.Issue, payload.Status)
	if err := r.message(ctx, row, record.MessagePost{Body: fence}); err != nil {
		return issue, fmt.Errorf("post the fence of %s's %s write: %w", row.Issue, payload.ObservedStatus, err)
	}
	read, err := r.dispatch.IssueRow(ctx, row.Issue)
	if err != nil {
		return issue, fmt.Errorf("read Dispatch issue %s after fencing its %s write: %w", row.Issue, payload.ObservedStatus, err)
	}
	return read, nil
}

type closeRule struct{}

func (closeRule) firstAttempt(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, _ dispatch.Issue) (bool, error) {
	return closeStands(ctx, r, row, payload)
}

func (closeRule) stillWanted(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, _ dispatch.Issue) (bool, error) {
	return closeStands(ctx, r, row, payload)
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
		r.log.Info("outbox close finished without writing: the issue was taken back into the workflow in a generation of its own",
			"row", row.ID, "issue", row.Issue, "closed", payload.CloseGeneration, "recorded", issue.Generation)
		return false, nil
	}
	return true, nil
}

func (closeRule) refused(r *outbox, row record.OutboxRow, payload record.StatusWrite, cause error) (func(context.Context, pgx.Tx) error, func(), bool) {
	return statusRefusalTold(r, row, payload, cause)
}

func (r *outbox) personHandoverStands(row record.OutboxRow, issue dispatch.Issue) bool {
	if issue.HandedOver {
		return true
	}
	r.log.Info("outbox: a person's handover is not written; the label is gone", "row", row.ID, "issue", row.Issue)
	return false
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
	if err := r.dispatch.PutStep(ctx, row.Issue, payload.ID, stepWriteOf(payload)); err != nil {
		return fmt.Errorf("write the step record %s of %s: %w", payload.ID, row.Issue, err)
	}
	return nil
}

func (r *outbox) publishStepRating(ctx context.Context, row record.OutboxRow, payload record.StepRecord) error {
	if r.dispatch == nil {
		return errors.New("step record executor has no Dispatch client")
	}
	if err := r.dispatch.PutStepRating(ctx, row.Issue, payload.ID, stepWriteOf(payload), dispatch.PlanRating(*payload.PlanRating)); err != nil {
		return fmt.Errorf("write the rating of the step record %s of %s: %w", payload.ID, row.Issue, err)
	}
	return nil
}

func (r *outbox) publishStepExperiment(ctx context.Context, row record.OutboxRow, payload record.StepRecord) error {
	if r.dispatch == nil {
		return errors.New("step record executor has no Dispatch client")
	}
	if err := r.dispatch.PutStepExperiment(ctx, row.Issue, payload.ID, stepWriteOf(payload), dispatch.StepExperiment(*payload.StepExperiment)); err != nil {
		return fmt.Errorf("write the variant of the step record %s of %s: %w", payload.ID, row.Issue, err)
	}
	return nil
}

func stepWriteOf(payload record.StepRecord) dispatch.StepWrite {
	var answers *[]dispatch.ModelCalls
	if payload.Answers != nil {
		converted := make([]dispatch.ModelCalls, len(*payload.Answers))
		for i, answer := range *payload.Answers {
			converted[i] = dispatch.ModelCalls(answer)
		}
		answers = &converted
	}
	return dispatch.StepWrite{Task: payload.Task, Step: payload.Step, Kind: payload.Kind, Role: payload.Role,
		Type: payload.Type, Agent: payload.Agent, Generation: payload.Generation, Session: payload.Session,
		Model: payload.Model, SetModel: payload.SetModel, Answers: answers, Profile: payload.Profile, StartedAt: payload.StartedAt,
		EndedAt: payload.EndedAt, Result: payload.Result, ReturnedTo: payload.ReturnedTo, Report: payload.Report,
		StepPullRequest: (*dispatch.StepPullRequest)(payload.StepPullRequest)}
}

func (r *outbox) publishPlanRecord(ctx context.Context, row record.OutboxRow, payload record.PlanRecord) error {
	if r.dispatch == nil {
		return errors.New("plan record executor has no Dispatch client")
	}
	tasks := make([]dispatch.PlanTask, len(payload.Tasks))
	for i, task := range payload.Tasks {
		tasks[i] = dispatch.PlanTask{ID: task.ID, BlockID: task.BlockID, Steps: task.Steps, Needs: task.Needs}
		if task.Attesters != nil {
			attesters := make([]dispatch.PlanAttester, len(*task.Attesters))
			for j, attester := range *task.Attesters {
				attesters[j] = dispatch.PlanAttester(attester)
			}
			tasks[i].Attesters = &attesters
		}
	}
	plan := dispatch.PlanWrite{Generation: payload.Generation, Source: payload.Source,
		PlanDocument: (*dispatch.PlanDocument)(payload.PlanDocument), Tasks: tasks}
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
		write := dispatch.AttestationWrite{Step: payload.Step, Entry: payload.Entry, Attempt: payload.Attempt,
			TaskBlockID: payload.TaskBlockID, AttesterBlockID: payload.AttesterBlockID,
			SourceHead: payload.SourceHead, ReadHead: payload.ReadHead, Verdict: payload.Verdict, Report: payload.Report}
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
		return refusal.Code == dispatch.IssueNotFound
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
	fact := intake.Handover{Issue: row.Issue, Tree: payload.HandOverTree, Generation: payload.HandOverLinger,
		ResolvedRepo: read.ResolvedRepo, Seq: read.LastSeq}
	if r.prepareHandover != nil {
		prepared, err := r.prepareHandover(ctx, fact)
		if err != nil {
			return fmt.Errorf("prepare the hand-over of %s: %w", row.Issue, err)
		}
		fact = prepared
	}
	_, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("handover:%s:%d", row.Issue, row.ID), fact, r.handlers...)
	return err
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
	if r.dispatch == nil {
		return errors.New("dispatch message executor has no Dispatch client")
	}
	marker := record.MessageMarker(row.ID)
	bodies, err := r.dispatch.MessageBodiesSince(ctx, row.Issue, row.CreatedAt.Add(-messageReadSkew))
	if err != nil {
		return fmt.Errorf("read Dispatch messages for %s: %w", row.Issue, err)
	}
	for _, body := range bodies {
		if strings.Contains(body, marker) {
			return nil
		}
	}
	if payload.Artifact != nil {
		refusal, err := r.messageArtifact(ctx, row, *payload.Artifact)
		if err != nil {
			return err
		}
		if refusal != nil {
			payload.Body += fmt.Sprintf("\n\nDispatch refused the full list that this message links, with status %d and code %s.", refusal.Status, refusal.Code)
		}
	}
	key := messageKey(r.dispatchProject, row.ID)
	err = r.dispatch.PostMessage(ctx, row.Issue, payload.Posted(row.ID), key)
	switch dispatch.VerdictOf(err) {
	case dispatch.Landed, dispatch.Committed:
		return nil
	case dispatch.Refused:
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && refusal.Code == dispatch.IdempotencyKeyReused {
			return fmt.Errorf("post Dispatch message for %s under %s: %v", row.Issue, key, err)
		}
	}
	return fmt.Errorf("post Dispatch message for %s: %w", row.Issue, err)
}

func messageKey(project string, row int64) string {
	return "legion-" + project + "-outbox-" + strconv.FormatInt(row, 10)
}

func (r *outbox) messageArtifact(ctx context.Context, row record.OutboxRow, artifact record.MessageArtifact) (*dispatch.Error, error) {
	held, err := r.dispatch.Artifacts(ctx, row.Issue)
	if err == nil && slices.ContainsFunc(held, func(document dispatch.Artifact) bool { return document.Slug == artifact.Name }) {
		return nil, nil
	}
	slug := ""
	if err == nil {
		slug, err = r.dispatch.UploadArtifact(ctx, row.Issue, artifact.Name, artifact.Content)
	}
	if refusal, permanent := dispatch.PermanentRefusal(err); permanent {
		r.log.Error("outbox Dispatch message's document refused by Dispatch; the message is posted and says so",
			"row", row.ID, "issue", row.Issue, "artifact", artifact.Name, "status", refusal.Status, "code", refusal.Code, "error", err)
		return refusal, nil
	}
	if err != nil {
		return nil, fmt.Errorf("put the document %s of a Dispatch message on %s: %w", artifact.Name, row.Issue, err)
	}
	if slug != artifact.Name {
		return nil, fmt.Errorf("put the document %s of a Dispatch message on %s: Dispatch filed it under %s, so the message's link would name no document", artifact.Name, row.Issue, slug)
	}
	return nil, nil
}

func (r *outbox) notice(ctx context.Context, row record.OutboxRow, payload record.Notice) error {
	if err := r.deliverNotice(ctx, row, payload); err != nil {
		return err
	}
	return r.settleTold(ctx, row, payload)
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

func (r *outbox) deliverNotice(ctx context.Context, row record.OutboxRow, payload record.Notice) error {
	if r.notices == nil {
		return errors.New("notice executor has no Envoy publisher")
	}
	if r.supervisor == nil {
		return errors.New("notice executor has no claim supervisor")
	}
	issue, tree, recomposed, err := r.readNoticeTree(ctx, row, payload)
	if errors.Is(err, errNoticeRowGone) {
		r.log.Info("outbox notice finished without publishing: its row was deleted under its lease", "row", row.ID, "kind", payload.Kind, "issue", row.Issue)
		return r.noReaderNoticeGone(ctx, row, payload)
	}
	var superseded changesSuperseded
	if errors.As(err, &superseded) {
		r.log.Info("outbox changes request finished without publishing: the person's approval followed it", "row", row.ID, "issue", row.Issue,
			"version", payload.Version, "approved", superseded.approved)
		return noticeEndedLocally{}
	}
	if errors.Is(err, errNoticeUnroutable) {
		r.log.Error("outbox notice finished undelivered: it has no architect", "row", row.ID, "kind", payload.Kind, "issue", row.Issue, "error", err)
		return noticeEndedLocally{outcome: "not delivered: the issue has no architect the notice can reach"}
	}
	if err != nil {
		return err
	}
	architect, err := noticeArchitect(tree.project, tree.issues, issue, payload, r.holdsItsRole)
	if err != nil {
		return fmt.Errorf("the architect of %s: %w", row.Issue, err)
	}
	var withheld bool
	if payload.CatchUp != nil {
		view, err := r.heldClaim(ctx, nil, architect)
		if err != nil {
			return err
		}
		held := view.Claim
		if catchUpSuperseded(*payload.CatchUp, held, &issue) {
			if payload.CatchUp.Kept != nil {
				_, told := payload.Published(row.ID)
				if err := r.leasedSettle(ctx, row, settleLocks{kept: true, handOver: true}, func(ctx context.Context, tx pgx.Tx) error {
					return r.supersededKeptIn(ctx, tx, row.ID, told)
				}); err != nil {
					return fmt.Errorf("settle the decisions outbox row %d named to %s: %w", row.ID, tree.root.Key, err)
				}
			}
			r.log.Info("outbox catch-up finished without publishing: a newer catch-up supersedes it", "row", row.ID, "issue", row.Issue,
				"generation", payload.CatchUp.Generation, "launch", payload.CatchUp.Launch)
			return noticeEndedLocally{}
		}
		if !claim.IsTreeRoot(issue.Key, issue.Tree) && !record.InWorkflow(issue) {
			r.log.Info("outbox catch-up finished undelivered: its issue is out of the workflow", "row", row.ID, "issue", row.Issue,
				"status", issue.Status, "phase", issue.Phase, "generation", payload.CatchUp.Generation, "launch", payload.CatchUp.Launch)
			return noticeEndedLocally{}
		}
		if recomposed != nil {
			delivered := *payload.CatchUp
			delivered.CatchUpTree, delivered.Decided = recomposed.tree, recomposed.decided
			payload.CatchUp, payload.Reason = &delivered, recomposed.reason
			withheld = recomposed.withheld
		}
	}
	if payload.StoppedBy == architect {
		r.log.Info("outbox notice finished without publishing: its architect stopped the task itself",
			"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect)
		return noticeEndedLocally{}
	}
	if payload.OwnerStep != nil {
		runs, err := r.ownerStepRuns(ctx, row.Issue, *payload.OwnerStep)
		if err != nil {
			return err
		}
		if !runs {
			r.log.Info(ownerStepStaleLine, "row", row.ID, "issue", row.Issue, "architect", architect, "phase", payload.Phase,
				"task", payload.OwnerStep.Task, "place", payload.OwnerStep.Place, "starts", payload.OwnerStep.Starts)
			return noticeEndedLocally{}
		}
		if row.FirstPublish == nil {
			if payload.Reason, err = withTextInForce(ctx, r.pool, r.records, row.Issue, issue.Generation, issue.Generation, payload.OwnerStep.Task, payload.Reason, nil); err != nil {
				return fmt.Errorf("read the text of the task of %s's owner-step: %w", row.Issue, err)
			}
		}
	}
	if read := tree.phaseRead; read != nil && !read.holds {
		r.log.Info("outbox notice finished without publishing: its issue left verifying",
			append([]any{"row", row.ID, "kind", payload.Kind, "issue", row.Issue}, read.fields()...)...)
		return noticeEndedLocally{}
	}
	notice, key := payload.Published(row.ID)
	held, err := r.heldClaim(ctx, nil, architect)
	if err != nil {
		return err
	}
	lingers := tree.root.Lingers()
	stopped := stoppedWithTree(lingers, held)
	if lingers && !stopped && held.ProjectReleased() {
		until, starts, err := r.bootStartComing(ctx, held)
		if err != nil {
			return err
		}
		if starts {
			return fmt.Errorf("%w: %w", errNoticeWaits, bootStartWait("a notice of "+row.Issue, held, until))
		}
		stopped = true
	}
	if stopped {
		if err := r.endUndeliveredNotice(ctx, row, tree.root.Key, payload, notice, key, architect, "it stopped with its finished tree"); err != nil {
			return err
		}
		r.log.Info("outbox notice finished undelivered: its architect stopped with its finished tree",
			"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect, "state", held.State, "stopping", held.Stopping)
		return noticeEndedLocally{outcome: "not delivered: its architect stopped with its finished tree"}
	}
	if err := r.wakeForDelivery(ctx, architect, "a notice of "+row.Issue, row.HeldByPause); errors.Is(err, wait.ErrWaiting) {
		waits := fmt.Errorf("%w: %w", errNoticeWaits, err)
		if wait.OnlyRoutine(err) {
			return wait.Routine(waits)
		}
		return waits
	} else if err != nil {
		return err
	}
	if earlier, due, held := earlierNoticeFor(tree, architect, r.holdsItsRole); earlier != 0 {
		if held {
			estimate := r.catchUps.estimate(earlier)
			if !estimate.After(r.now()) {
				estimate = r.now().Add(parkedWakeBound)
			}
			return r.parkedWait(estimate, fmt.Sprintf("%s's notice row %d waits behind its catch-up, row %d, which the wake pacing holds",
				architect, row.ID, earlier))
		}
		if now := r.now().UTC(); due.After(now) {
			return wait.Until(due, fmt.Sprintf("%s's notice row %d waits behind its row %d, due at %s",
				architect, row.ID, earlier, due.Format(time.RFC3339)))
		}
		return fmt.Errorf("%w: %s's notice row %d waits behind its row %d", errNoticeWaits, architect, row.ID, earlier)
	}
	if withheld {
		if err := r.withheldKept(ctx, tree.root.Key, key); err != nil {
			return err
		}
	}
	var told supervise.Claim
	if payload.OwnerStep != nil {
		view, err := r.heldClaim(ctx, nil, architect)
		if err != nil {
			return err
		}
		told = view.Claim
	}
	publishKey := payload.PublishKey(row)
	if first := row.FirstPublish; first != nil {
		publishKey = first.DedupeKey
	}
	if err := store.KeepPublishedNoticeKey(ctx, r.pool, publishKey); err != nil {
		return fmt.Errorf("keep the key of the notice for %s before its publish: %w", row.Issue, err)
	}
	recipient, published := r.publishTo(ctx, row, notify.RoleTopicPrefix+string(architect),
		noticeSummary(payload.Kind, row.Issue), notice, publishKey)
	if published == nil && payload.OwnerStep != nil {
		if err := r.ownerStepTold(ctx, row.Issue, *payload.OwnerStep, told, recipient); err != nil {
			return err
		}
	}
	return r.noticeAnswered(ctx, row, payload, tree, architect, published)
}

func (r *outbox) roleMessage(ctx context.Context, row record.OutboxRow, payload record.RoleMessage) error {
	if r.notices == nil {
		return errors.New("role message executor has no Envoy publisher")
	}
	if payload.Conflict != nil {
		return r.conflictRoleMessage(ctx, row, payload)
	}
	var stopped int64
	var woken bool
	var recipientRole claim.Role
	if r.supervisor != nil {
		var older bool
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			older, err = r.records.OlderRoleMessageQueued(ctx, tx, row.Issue, payload.Role, row.ID)
			return err
		}); err != nil {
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
		if stopped, err = r.heldMessageOwed(ctx, row, held); err != nil {
			return err
		}
		if stopped == 0 && held.Released() {
			if woken, err = r.wokenMessageOwed(ctx, held); err != nil {
				return err
			}
		}
		switch {
		case stopped != 0 || woken:
			if turn, parked := parkedLaunch(held); parked {
				return r.parkedWait(turn, fmt.Sprintf("%s's role message for %s, owed to the role, waits for the role's launch, which the wake pacing holds until %s",
					row.Issue, payload.Role, turn.UTC().Format(time.RFC3339)))
			}
			if woken && held.Released() {
				return wait.Routine(wait.Errorf("%s's role message for %s waits for the role, which a wake's queued start is bringing back",
					row.Issue, payload.Role))
			}
		case held.Released():
			r.log.Info("outbox role message finished undelivered: its role's pod is released, and the message is not worth a wake",
				"row", row.ID, "issue", row.Issue, "role", payload.Role)
			return nil
		}
	}
	err := r.publish(ctx, row, notify.RoleTopicPrefix+payload.Role, payload.Body, payload.Body, record.OutboxPublishKey(row.ID, row.CreatedAt), recipientRole)
	if errors.Is(err, notify.ErrNoHolder) && stopped == 0 && !woken && r.supervisor != nil {
		held, readErr := r.heldClaim(ctx, nil, claim.Token(payload.Role))
		if readErr != nil {
			return readErr
		}
		if !held.Released() {
			owed, readErr := r.wokenMessageOwed(ctx, held)
			if readErr != nil {
				return readErr
			}
			woken = owed
		}
	}
	if errors.Is(err, notify.ErrHolderUnresponsive) {
		return wait.Errorf("%s's role message for %s waits for its holder, whose session the listener reports %s: %w",
			row.Issue, payload.Role, notify.StateUnresponsive, err)
	}
	if (stopped != 0 || woken) && errors.Is(err, notify.ErrNoHolder) {
		return wait.Routine(wait.Errorf("%s's role message for %s waits for the role's session to hold its topic: the role is coming back or has not claimed its topic yet: %w",
			row.Issue, payload.Role, err))
	}
	var refused notify.ErrRefusedByHolder
	var denied notify.ErrPublishDenied
	refusal := classifyRoleRefusal(err)
	switch {
	case errors.Is(err, notify.ErrNoHolder):
		r.log.Info("outbox role message finished undelivered: its role has no live holder, or its claim records a session it does not hold",
			"row", row.ID, "issue", row.Issue, "role", payload.Role, "error", err)
		return nil
	case errors.As(err, &refused):
		return newRoleRefusalEnd(err, "", func() {
			r.log.Error("outbox role message finished undelivered: its role's holder does not advertise the delivery mode",
				"row", row.ID, "issue", row.Issue, "role", payload.Role, "holder", refused.Holder, "error", err)
		})
	case errors.As(err, &denied):
		return newRoleRefusalEnd(err, "", func() {
			r.log.Error("outbox role message finished undelivered: the listener's own NATS grant denied the forward",
				"row", row.ID, "issue", row.Issue, "role", payload.Role, "denial", denied.Message, "error", err)
		})
	case refusal != nil:
		return r.roleRefusalEndOf(refusal, "role message", "row", row.ID, "issue", row.Issue, "role", payload.Role)
	case err != nil:
		return fmt.Errorf("publish %s's message to role %s: %w", row.Issue, payload.Role, err)
	}
	return nil
}

func (r *outbox) heldMessageOwed(ctx context.Context, row record.OutboxRow, view supervise.ClaimView) (int64, error) {
	if row.HeldByPause == 0 || view.Issue == "" {
		return 0, nil
	}
	if view.Gone() && !view.Released() {
		return 0, nil
	}
	pause, err := r.trees.StoppedByAPause(ctx, r.project, view.Issue, view.Token)
	if err != nil || pause == 0 {
		return 0, err
	}
	if view.Released() {
		if _, wakeable, err := r.wakeableIssue(ctx, view.Issue, view.Token); err != nil || !wakeable {
			return 0, err
		}
	}
	return pause, nil
}

func (r *outbox) wokenMessageOwed(ctx context.Context, view supervise.ClaimView) (bool, error) {
	if view.Issue == "" || (view.Gone() && !view.Released()) {
		return false, nil
	}
	if !view.Released() {
		return r.trees.WokenClaim(ctx, r.project, view.Issue, view.Token)
	}
	if _, _, open, err := r.trees.OpenPodResume(ctx, r.project, view.Issue, view.Token); err != nil || !open {
		return false, err
	}
	_, wakeable, err := r.wakeableIssue(ctx, view.Issue, view.Token)
	return wakeable, err
}

func (r *outbox) phaseEnded(ctx context.Context, row record.OutboxRow, payload record.PhaseEnded) error {
	if r.notices == nil {
		return errors.New("phase-ended executor has no Envoy publisher")
	}
	token, err := record.ClaimOrOwn(r.project, row.Issue, payload.Role, payload.Claim)
	if err != nil {
		return fmt.Errorf("the %s of %s: %w", payload.Role, row.Issue, err)
	}
	fields := []any{"row", row.ID, "issue", row.Issue, "role", payload.Role, "from", payload.From, "to", payload.To}
	ended, err := r.publishKeptToRole(ctx, row, token, keptRoleMessage{
		what: "the phase-ended message", noun: "phase-ended message", subject: "the end of " + row.Issue + "'s " + string(payload.From) + " phase",
		who: "the role", after: "the phase ended", took: "the message", role: payload.Role, message: payload.Message(row.Issue),
		kept:   "outbox phase-ended message finished: the listener keeps it for the role's next holder",
		fields: fields,
	})
	if ended != nil && ended.refusal == nil {
		r.log.Info("outbox phase-ended message finished undelivered: no live session holds the role", append(fields, "why", ended.why)...)
		return nil
	}
	if ended != nil {
		return ended.cause
	}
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

func (r *outbox) hookPrompt(ctx context.Context, row record.OutboxRow, payload record.HookPrompt) error {
	if r.notices == nil {
		return errors.New("hook prompt executor has no Envoy publisher")
	}
	token, err := record.ClaimOrOwn(r.project, row.Issue, payload.Role, payload.Claim)
	if err != nil {
		return fmt.Errorf("the %s of %s: %w", payload.Role, row.Issue, err)
	}
	ended, err := r.publishKeptToRole(ctx, row, token, keptRoleMessage{
		what: "the hook prompt", noun: "hook prompt", subject: "the " + payload.Hook + " hook's prompt for " + row.Issue,
		who: "the " + string(payload.Role), after: "the hook fired", took: "it", role: payload.Role, message: payload.Message(row.Issue),
		kept:   "outbox hook prompt finished: the listener keeps it for the role's next holder",
		fields: []any{"row", row.ID, "issue", row.Issue, "hook", payload.Hook, "role", payload.Role, "claim", string(token), "count", payload.Count},
	})
	if ended != nil {
		if ended.refusal != nil {
			ended.why = ended.refusal.hookWhy()
		}
		return &keptRoleMessageUndelivered{what: ended.what, why: ended.why, cause: ended.cause}
	}
	return err
}

func (r *outbox) capPrompt(ctx context.Context, row record.OutboxRow, payload record.CapPrompt) error {
	if r.notices == nil {
		return errors.New("cap prompt executor has no Envoy publisher")
	}
	fields := []any{"row", row.ID, "issue", row.Issue, "role", payload.Role, "claim", payload.Claim}
	ended, err := r.publishKeptToRole(ctx, row, payload.Claim, keptRoleMessage{
		what: "the task agent's prompt", noun: "task agent's prompt", subject: "the task agent's prompt for " + row.Issue,
		who: "the " + string(payload.Role), after: "the prompt was written", took: "it", role: payload.Role, message: payload.Body,
		kept: "outbox cap prompt finished: the listener keeps it for the role's next holder", fields: fields,
	})
	if ended != nil && ended.refusal == nil {
		r.log.Info("outbox cap prompt finished undelivered: no live session holds the role", append(fields, "why", ended.why)...)
		return nil
	}
	if ended != nil {
		return ended.cause
	}
	return err
}

func (r *outbox) updateAsk(ctx context.Context, row record.OutboxRow, payload record.UpdateAsk) error {
	if r.notices == nil {
		return errors.New("update ask executor has no Envoy publisher")
	}
	if r.supervisor == nil {
		return errors.New("update ask executor has no claim supervisor")
	}
	token, err := payload.ClaimOf(r.project, row.Issue)
	if err != nil {
		return fmt.Errorf("the %s of %s: %w", payload.Role, row.Issue, err)
	}
	topic := notify.RoleTopicPrefix + string(token)
	fields := []any{"row", row.ID, "issue", row.Issue, "round", payload.Round, "pod", payload.Pod, "claim", string(token), "role", payload.Role, "topic", topic}
	if hook := r.release.runningHook(); hook != nil && payload.Round == projectReleaseRound(hook.id) {
		return r.publishReleaseAsk(ctx, row, payload, *hook, token, topic, fields)
	}
	machine, found := r.supervisor.Machine(token)
	view, err := r.heldClaim(ctx, nil, token)
	if err != nil {
		return err
	}
	if current := view.UpdateRound; !found || current != payload.Round {
		r.updateAskLeftRound(row, payload, token, current)
		return nil
	}
	outcome, err := machine.PublishUpdateAsk(ctx, payload.Round, func(ctx context.Context) (bool, error) {
		return r.publishToRole(ctx, row, record.UpdateAskKey(token, row.ID, row.CreatedAt), topic, payload.Role, payload.Message(row.Issue), "update ask",
			"outbox update ask finished undelivered: no live session holds the role", fields...)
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
	case supervise.UpdateAskSuspended:
		r.log.Info("outbox update ask finished without a publish: the daemon suspended the claim", fields...)
	case supervise.UpdateAskAnswered:
		r.log.Info("outbox update ask finished without a publish: the role has answered its round", fields...)
	}
	return nil
}

func (r *outbox) publishReleaseAsk(ctx context.Context, row record.OutboxRow, payload record.UpdateAsk, asks releaseAskHook, token claim.Token, topic string, fields []any) error {
	r.log.Info("outbox update ask of the running project release; it is published without the claim's round", fields...)
	now := r.now
	if asks.clockNow != nil {
		now = asks.clockNow
	}
	waits := now().Before(asks.bound)
	noHolder := "outbox update ask of the running project release finished undelivered: no live session held the role by the release's bound"
	if waits {
		noHolder = "outbox update ask of the running project release waits: no live session holds the role yet"
	}
	published, err := r.publishToRole(ctx, row, record.UpdateAskKey(token, row.ID, row.CreatedAt), topic, payload.Role, payload.Message(row.Issue),
		"update ask of the running project release", noHolder, fields...)
	switch {
	case err != nil:
		return fmt.Errorf("publish the ask of round %s for %s to its %s: %w", payload.Round, row.Issue, payload.Role, err)
	case published:
		asks.reached(token)
		r.log.Info("outbox update ask published to the role topic", fields...)
	case waits:
		return wait.Errorf("the ask of round %s for %s waits for a session to hold its %s's topic, until the release's bound %s",
			payload.Round, row.Issue, payload.Role, asks.bound.UTC().Format(time.RFC3339))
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

// (notify.RoleTopicPrefix and the claim's token), under key, the one the caller names for row
// (record.UpdateAskKey), so a retried row is one delivery. It is the publish of updateAsk and
// publishReleaseAsk, with keep: false; each kept role message publishes with keep through
// publishKeptToRole, which also says how each executor that publishes to a role's topic answers
// the publisher.
// project release's ask waits for a holder until the release's bound (publishReleaseAsk). A final
// refusal is false with the answer as the run's end (roleRefusalEndOf), whose one ERROR line names
// noun and the answer's status and code once the row's finish commits (finishRefused). Every other
// failure is returned as the publisher gave it: a message the listener refuses for itself ends the
// row at that run with one ERROR line and no follow-up (messageRefused, permanentRefusal,
// finishRefused), and every other failure keeps its retry. The answer is true only when the
// publisher took the message, which with keep: false is a live holder's taking it and never a copy
// kept for a later holder: the release counts a role as asked on that answer alone
func (r *outbox) publishToRole(ctx context.Context, row record.OutboxRow, key, topic string, role claim.Role, message, noun, noHolder string, fields ...any) (bool, error) {
	err := r.publish(ctx, row, topic, message, message, key, role)
	if errors.Is(err, notify.ErrNoHolder) {
		r.log.Info(noHolder, append(fields, "error", err)...)
		return false, nil
	}
	if refusal := classifyRoleRefusal(err); refusal != nil {
		return false, r.roleRefusalEndOf(refusal, noun, fields...)
	}
	return err == nil, err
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
	if _, asks := record.ChangesRequest(payload); asks {
		read := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
		err := store.TransactWith(ctx, r.pool, read, func(ctx context.Context, tx pgx.Tx) error {
			return r.stillOwed(ctx, tx, row, payload)
		})
		args := []any{"row", row.ID, "issue", row.Issue, "root", payload.Root, "ref", payload.Ref,
			"version", payload.Version}
		var superseded changesSuperseded
		switch {
		case errors.Is(err, errNoticeRowGone):
			r.log.Info("outbox relayed changes request finished without publishing: "+
				"its row was deleted under its lease", args...)
			return nil
		case errors.As(err, &superseded):
			r.log.Info("outbox relayed changes request finished without publishing: "+
				"the person's approval followed it", append(args, "approved", superseded.approved)...)
			return nil
		case err != nil:
			return fmt.Errorf("read whether the changes request relayed for %s is still the "+
				"person's word: %w", row.Issue, err)
		}
	}
	role := claim.ControllerToken(r.project)
	if err := r.controllerHolds(ctx, row, role); err != nil {
		return err
	}
	topic := notify.RoleTopicPrefix + string(role)
	key := record.OutboxPublishKey(row.ID, row.CreatedAt)
	marked := markedNotice{Notice: record.Notice(payload), Origin: noticeOrigin, Class: class, Key: key}
	var encoded []byte
	if first := row.FirstPublish; first != nil {
		key, encoded = first.DedupeKey, []byte(first.Payload)
	} else {
		var err error
		encoded, err = json.Marshal(marked)
		if err != nil {
			return fmt.Errorf("encode the controller notice for %s: %w", row.Issue, err)
		}
	}
	if err := store.RetainControllerNotice(ctx, r.pool, r.dispatchProject, row.ID, row.Issue, encoded, r.now()); err != nil {
		return fmt.Errorf("record the controller notice for %s before its publish: %w", row.Issue, err)
	}
	err := r.publish(ctx, row, topic, noticeSummary(payload.Kind, row.Issue), marked, key, claim.RoleController)
	refusal := classifyRoleRefusal(err)
	switch {
	case errors.Is(err, notify.ErrNoHolder), errors.Is(err, notify.ErrHolderUnresponsive):
		return wait.Errorf("the controller notice for %s waits for a live holder of %s: %w", row.Issue, role, err)
	case refusal != nil:
		return r.roleRefusalEndOf(refusal, "controller notice", "row", row.ID, "kind", payload.Kind, "issue", row.Issue, "topic", topic)
	case err != nil:
		return fmt.Errorf("publish the controller notice for %s to %s: %w", row.Issue, topic, err)
	}
	return r.noReaderRecordEnded(ctx, row.Issue, row.ID, record.Notice(payload), store.NoReaderController, "", store.NoReaderDelivered)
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
	holder, state, err := r.notices.RoleHolder(ctx, string(role))
	if err != nil {
		return fmt.Errorf("read the holder of %s before the controller notice for %s: %w", role, row.Issue, err)
	}
	if holder != session || state != notify.StateLive {
		return wait.Errorf("the controller notice for %s waits for controller session %s to hold %s live (the listener names %s): sent before then, it reaches no live controller",
			row.Issue, session, role, holderNamed(holder, state))
	}
	return nil
}

func holderNamed(holder, state string) string {
	if holder == "" {
		return "no holder"
	}
	return fmt.Sprintf("holder %s, %s", holder, state)
}

const stateMessageBound = 900_000

const stateAtLayout = "2006-01-02T15:04:05.000000Z07:00"

type stateMessage struct {
	Project  string            `json:"project"`
	Run      string            `json:"run"`
	StateID  string            `json:"stateId"`
	FirstSeq int64             `json:"firstSeq"`
	Seq      int64             `json:"seq"`
	At       string            `json:"at"`
	More     bool              `json:"more,omitempty"`
	Events   []json.RawMessage `json:"events"`
}

type stateEvent struct {
	Seq           int64                     `json:"seq"`
	Kind          string                    `json:"kind"`
	Issue         string                    `json:"issue,omitempty"`
	Changes       []record.StateFieldChange `json:"changes,omitempty"`
	Admission     json.RawMessage           `json:"admission,omitempty"`
	Settings      json.RawMessage           `json:"settings,omitempty"`
	SchemaVersion *int64                    `json:"schemaVersion,omitempty"`
}

func stateEventOf(row record.OutboxRow, payload record.OutboxPayload) (json.RawMessage, string, string, error) {
	var event stateEvent
	var project, run string
	switch value := payload.(type) {
	case record.StateChange:
		event = stateEvent{Kind: "change", Issue: value.Issue, Changes: value.Changes}
		project, run = value.Project, value.Run
	case record.StateAdmission:
		event = stateEvent{Kind: "admission", Admission: value.Admission}
		project, run = value.Project, value.Run
	case record.StateBoot:
		version := value.SchemaVersion
		event = stateEvent{Kind: "boot", Settings: value.Settings, SchemaVersion: &version}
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
	message := stateMessage{Project: project, Run: run, StateID: published.StateID, FirstSeq: head.StateSeq, Seq: head.StateSeq,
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
		return fmt.Errorf("publish the state events %d-%d of %s: %w", message.FirstSeq, message.Seq, project, withListenerRetry(err))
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

func startRetry(token claim.Token, payload record.SuperviseRequest, work supervise.StartWork) supervise.RequestRetry {
	return supervise.RequestRetry{Claim: token, FreshSession: payload.FreshSession,
		Readmission: readmissionOf(payload), Start: work}
}

func readmissionOf(payload record.SuperviseRequest) supervise.Readmission {
	if payload.Readmission == nil {
		return supervise.Readmission{}
	}
	return supervise.Readmission{Issue: payload.Readmission.Issue, Seq: payload.Readmission.Seq}
}

func checkerWakeEnded(payload record.SuperviseRequest, state supervise.ClaimState) bool {
	return checkWaitStart(payload) && supervise.FailedOrRetired(state)
}

func (r *outbox) finishRejectedWake(ctx context.Context, row record.OutboxRow, issue string, token claim.Token,
	machine *supervise.Machine, reason string) error {
	if machine != nil && machine.Claim().LastStartRow > row.ID {
		r.log.Info("outbox obsolete wake finished; a newer start keeps its resume",
			"row", row.ID, "issue", issue, "claim", token, "reason", reason)
		return nil
	}
	kept, err := store.FinishRejectedWakeResume(ctx, r.pool, r.project, issue, token, row.ID, r.now().UTC())
	if err != nil {
		return fmt.Errorf("finish rejected wake row %d of claim %s: %w", row.ID, token, err)
	}
	r.log.Info("outbox wake finished without acting", "row", row.ID, "issue", issue,
		"claim", token, "reason", reason, "resumeKeptForNewerWake", kept)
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
			return wait.Routine(wait.Until(r.now().UTC().Add(deliveryWakeInRelease),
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

func (r *outbox) awaitFirstMessageTurn(row record.OutboxRow, issue string, token claim.Token, c supervise.Claim) error {
	if c.LastTurnStart.After(row.CreatedAt) {
		return nil
	}
	if ends := row.CreatedAt.Add(firstMessageKeepBound); r.now().Before(ends) {
		return wait.Routine(wait.Errorf("first message for %s has not started a turn; its keep ends by %s",
			token, ends.UTC().Format(time.RFC3339)))
	}
	r.log.Info("first-message start released: its message's keep has ended and no turn started from it, so the claim's later starts run",
		"row", row.ID, "issue", issue, "claim", string(token), "state", string(c.State), "queuedAt", row.CreatedAt.UTC(),
		"bound", firstMessageKeepBound.String())
	return nil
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

var errStartPredatesRetirement = errors.New("the start was queued before the claim retired")

func (r *outbox) checkStartRetirement(ctx context.Context, rowID int64, token claim.Token) error {
	var stopped bool
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stopped, err = r.records.StartPredatesRetirement(ctx, tx, rowID, token)
		return err
	})
	if err != nil {
		return fmt.Errorf("check whether start row %d of %s predates retirement: %w", rowID, token, err)
	}
	if stopped {
		return errStartPredatesRetirement
	}
	return nil
}

func (r *outbox) startFenceError(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, token claim.Token,
	machine *supervise.Machine, err error) error {
	if !errors.Is(err, errStartPredatesRetirement) {
		return err
	}
	if payload.WakeKind != "" || payload.ReleaseResume {
		if err := r.finishRejectedWake(ctx, row, row.Issue, token, machine, errStartPredatesRetirement.Error()); err != nil {
			return err
		}
	} else {
		r.log.Info("outbox start was queued before its claim retired; finished without starting it",
			"row", row.ID, "issue", row.Issue, "role", payload.Role, "claim", token)
	}
	return r.owedRowDropped(ctx, row.Issue, payload)
}

func (r *outbox) supervise(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) error {
	if r.supervisor == nil {
		return errors.New("supervise executor has no claim supervisor")
	}
	if payload.Op == "pause_stop" {
		return r.pauseStop(ctx, row, payload)
	}
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	var check *record.ProductionCheck
	var whyLookEnded string
	if payload.Op == "start" && payload.CheckLook > 0 {
		var worker claim.Token
		check, worker, whyLookEnded, err = r.checkLookHolds(ctx, row, payload, issue)
		if err != nil {
			return err
		}
		if check != nil {
			payload.Role, payload.Claim = check.Role, worker
		}
	}
	token, targetSlot, err := claim.ResolveSlot(r.project, row.Issue, payload.Role, payload.Claim)
	if err != nil {
		return fmt.Errorf("derive claim for outbox row %d: %w", row.ID, err)
	}
	if err := r.waitForMarkedMergerStart(ctx, row, issue, payload, token); err != nil {
		return err
	}
	if payload.Op == "tree_close" && payload.Tree == issue.Tree {
		if handled, err := r.reservedTreeClose(ctx, row, payload, token); handled || err != nil {
			return err
		}
	}
	if (payload.Op == "suspend" || payload.Op == "tree_close") && payload.Tree != issue.Tree {
		return r.stopInLeftTree(ctx, row, payload, issue, token)
	}
	if payload.Op == "retire_look" {
		return r.retireLookTask(ctx, row, payload, issue, token)
	}
	var roleRun record.Run
	if payload.Op == "start" && workflowStart(payload) {
		if _, err := r.retireUnstartedOfLeftIssue(ctx, row, issue.Key); err != nil {
			return err
		}
	}
	machine, release, found, err := r.supervisor.MachineOf(ctx, token)
	if err != nil {
		return fmt.Errorf("read claim %s: %w", token, err)
	}
	if release != nil {
		defer release()
	}
	switch {
	case check != nil:
		if found && !check.IsReportRole(machine.Published().Role) {
			return fmt.Errorf("start look %d of %s's production check: claim %s cannot report as %s",
				check.Looks, issue.Key, token, check.Role)
		}
	case whyLookEnded != "":
		started, run, err := r.releaseStoppedInRun(ctx, token, payload, issue, "production check start finishes without acting",
			"serves a look that does not hold", "row", row.ID, "issue", row.Issue, "look", payload.CheckLook, "why", whyLookEnded)
		if err != nil || !run {
			return err
		}
		payload = started
	case checkWaitStart(payload):
		var waiting *record.ProductionCheck
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			waiting, err = workflow.CheckWakeOf(ctx, r.records, tx, issue, token, payload.CheckOpenedAt)
			return err
		}); err != nil {
			return err
		}
		if waiting == nil || waiting.Role != payload.Role {
			return r.finishRejectedWake(ctx, row, issue.Key, token, machine, "no matching open check and role")
		}
		if !found {
			return r.finishRejectedWake(ctx, row, issue.Key, token, nil, "no supervising machine")
		}
		if checkerWakeEnded(payload, machine.Claim().State) {
			return r.finishRejectedWake(ctx, row, issue.Key, token, machine, "claim failed or retired")
		}
	case payload.RetroRun > 0:
		if holds, err := r.retroHolds(ctx, row, payload, issue, token); err != nil || !holds {
			return err
		}
	case payload.RetroWake:
		if holds, err := r.retroWakeHolds(ctx, row, payload, issue); err != nil || !holds {
			return err
		}
	default:
		current := issue.GenerationOf(payload.Op, payload.Role)
		if payload.Generation != current {
			started, run, err := r.releaseStoppedInRun(ctx, token, payload, issue, "outbox supervise row serves an earlier generation; finished without acting",
				"serves an earlier generation", "row", row.ID, "issue", issue.Key, "generation", payload.Generation, "current", current, "op", payload.Op,
				"role", payload.Role)
			if err != nil {
				return err
			}
			if err := r.owedRowDropped(ctx, issue.Key, payload); err != nil || !run {
				return err
			}
			payload = started
		}
		if payload.Op == "retire_task" {
			return r.retireStoppedTask(ctx, row, payload, issue, token)
		}
		if payload.Phase != "" {
			var stands bool
			if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				stands, err = outboxStartStands(ctx, tx, r.records, issue.Key, token, payload)
				return err
			}); err != nil {
				return fmt.Errorf("read whether the step of outbox row %d of %s stands: %w", row.ID, issue.Key, err)
			}
			if !stands {
				started, run := r.releaseStoppedStart(token, payload, issue, "serves a phase the issue has left",
					"row", row.ID, "issue", issue.Key, "phase", payload.Phase, "current", issue.Phase, "role", payload.Role)
				if err := r.owedRowDropped(ctx, issue.Key, payload); err != nil || !run {
					return err
				}
				payload = started
			}
		}
		if payload.Entry > 0 && payload.Phase != "" {
			var entry int64
			if entry, roleRun, err = r.startEntry(ctx, issue, payload.Role, token); err != nil {
				return err
			}
			if !entryHolds(payload.Entry, entry) {
				started, run := r.releaseStoppedStart(token, payload, issue, "serves an entry its role has left",
					"row", row.ID, "issue", issue.Key, "phase", payload.Phase, "entry", payload.Entry, "current", entry, "role", payload.Role)
				if err := r.owedRowDropped(ctx, issue.Key, payload); err != nil || !run {
					return err
				}
				payload = started
			}
		}
	}
	if payload.FirstMessage {
		if r.engine == nil {
			return fmt.Errorf("recheck the first-message start %d: no workflow engine", row.ID)
		}
		var valid bool
		err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			current, err := r.records.Issue(ctx, tx, row.Issue)
			if err != nil || current == nil || current.Tree != payload.Tree ||
				current.GenerationOf("start", payload.Role) != payload.Generation {
				return err
			}
			role, agent, found, err := r.engine.FirstMessageWorker(ctx, tx, *current, token)
			valid = found && role == payload.Role && agent == payload.Agent
			return err
		})
		if err != nil {
			return fmt.Errorf("recheck the first-message start %d: %w", row.ID, err)
		}
		if !valid {
			r.log.Info("first-message start no longer names a live task role; finished without acting",
				"row", row.ID, "issue", issue.Key, "role", payload.Role)
			return nil
		}
	}
	if payload.Tree != issue.Tree {
		return fmt.Errorf("supervise row %d tree %s does not match issue %s tree %s", row.ID, payload.Tree, issue.Key, issue.Tree)
	}
	switch payload.Op {
	case "start":
		if found {
			held := machine.Claim()
			if payload.WakeKind != "" && !afterCloseStart(payload) &&
				held.State == supervise.StateSuspended && held.SuspendedBy == supervise.SuspendedByDaemon {
				r.log.Info("outbox wake start of a role the daemon took over; finished without acting", "row", row.ID,
					"issue", issue.Key, "role", payload.Role, "wake", payload.WakeKind, "pause", payload.Pause)
				return nil
			}
			if payload.ExitWake && !held.ExitSuspended() {
				started, run, err := r.releaseStoppedInRun(ctx, token, payload, issue,
					"outbox wake start of a role its own exit no longer holds suspended; finished without acting",
					"serves a wake of a role its own exit no longer holds suspended", "row", row.ID, "issue", issue.Key,
					"role", payload.Role, "wake", payload.WakeKind, "state", held.State, "suspendedBy", held.SuspendedBy)
				if err != nil || !run {
					return err
				}
				payload = started
			}
		}
		if workflowStart(payload) {
			if record.OutOfWorkflow(issue.Status) {
				r.log.Info("outbox start of an issue that has left the workflow; finished without acting", "row", row.ID,
					"issue", issue.Key, "status", issue.Status, "role", payload.Role)
				return r.owedRowDropped(ctx, issue.Key, payload)
			}
			if record.HeldFor(issue, record.HoldTaskStopped) {
				var stopped claim.Role
				if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					stopped, err = workflow.StoppedStepRole(ctx, r.records, tx, issue, payload.PlanTask)
					return err
				}); err != nil {
					return fmt.Errorf("read the stopped step of %s for outbox row %d: %w", issue.Key, row.ID, err)
				}
				if stopped == payload.Role {
					r.log.Info("outbox start of the role of a stopped task's step; finished without acting", "row", row.ID,
						"issue", issue.Key, "role", payload.Role, "from", issue.Hold.From)
					return r.owedRowDropped(ctx, issue.Key, payload)
				}
			}
			first := !found && childArchitectFirstStart(issue, payload)
			root, waitsFor, err := r.startRoot(ctx, issue, first)
			if err != nil {
				return err
			}
			if waitsFor != "" {
				return wait.Routine(wait.Errorf("the first start of the own architect of %s waits for %s", issue.Key, waitsFor))
			}
			if root != nil && root.Lingers() {
				r.log.Info("outbox start of a member of a lingering tree; finished without acting", "row", row.ID, "issue", issue.Key,
					"tree", issue.Tree, "role", payload.Role)
				return r.owedRowDropped(ctx, issue.Key, payload)
			}
		}
		if payload.WaitID != "" {
			current, err := r.waitTimeCurrent(ctx, issue.Key, token, payload.WaitID)
			if err != nil {
				return err
			}
			if !current {
				r.log.Info("outbox wait-time start is stale; finished without a launch or delivery", "row", row.ID, "wait", payload.WaitID, "claim", token)
				return r.owedRowDropped(ctx, issue.Key, payload)
			}
		}
		if finished, err := r.startOnStepSuspension(ctx, row, issue, payload, machine, found); err != nil || finished {
			return err
		}
		news, finished, err := r.startNewsOf(ctx, row, issue, payload, roleRun, machine, found, token)
		if err != nil || finished {
			return err
		}
		if held, err := r.roleWaitsForItsPod(ctx, row, issue, targetSlot, payload.Role, check); err != nil || held {
			return err
		}
		if err := r.stopElsewhere(ctx, issue); err != nil {
			return err
		}
		var checkRetirement func(context.Context) error
		if workflowStart(payload) {
			checkRetirement = func(ctx context.Context) error {
				return r.checkStartRetirement(ctx, row.ID, token)
			}
		}
		if found && (checkRetirement != nil || machine.Claim().Tree != issue.Tree) {
			if err := machine.PrepareStart(ctx, issue.Tree, checkRetirement); err != nil {
				return r.startFenceError(ctx, row, payload, token, machine, err)
			}
		}
		if found {
			held := machine.Claim()
			if held.RuleHolds() {
				if payload.CheckLook > 0 && !payload.LookReissue {
					return r.checkLookHeld(ctx, row, payload, *check, held.Holder())
				}
				return fmt.Errorf("start %s of %s: %w", payload.Role, issue.Key, held.RuleHoldError())
			}
		}
		carriesTask := payload.Task != "" || payload.Awaiting != nil || payload.News
		var startAt supervise.StartAt
		if at := payload.StartAt; at != nil && carriesTask {
			head, err := r.startMergedHead(ctx, issue, *at)
			if err != nil {
				return err
			}
			if head == "" {
				if err := r.noStartMergedHead(ctx, issue, payload, at.Bookmark); err != nil {
					return err
				}
				return mergedHeadWait(issue, payload, at.Bookmark)
			}
			startAt = supervise.StartAt{Bookmark: at.Bookmark, Base: at.Base, MergedHead: head}
		}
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
			if err := r.prepareClaimForStep(ctx, machine, issue, payload, work); err != nil {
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
			}, "")
			if err != nil {
				return r.checkLookStartError(ctx, row, issue, check, fmt.Errorf("create claim %s: %w", token, err))
			}
			defer releaseCreated()
			if workflowStart(payload) {
				left, err := r.retireUnstartedOfLeftIssue(ctx, row, issue.Key)
				if err != nil {
					return err
				}
				if left {
					r.log.Info("outbox start of an issue that left the workflow while it stored its claim; the claim is retired and the start finished without acting",
						"row", row.ID, "issue", issue.Key, "role", payload.Role, "claim", token)
					return r.owedRowDropped(ctx, issue.Key, payload)
				}
			}
			if check != nil && machine.Published().Role != check.Role {
				return fmt.Errorf("start look %d of %s's production check: claim %s cannot report as %s",
					check.Looks, issue.Key, token, check.Role)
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
			generation, id := payload.Generation, fmt.Sprintf("%s%d", outboxDeliveryPrefix, row.ID)
			if payload.RetroWake {
				generation, id = 0, supervise.RetroWakeTaskID(id)
			}
			task = &supervise.RequestDeliver{Claim: token, Task: news.task, Phase: payload.Phase, Generation: generation,
				Entry: payload.Entry, Role: payload.Role, ResendEntry: payload.ResendEntry, RoundNamed: news.roundNamed,
				LookID:   payload.LookID,
				RetroRun: supervise.RetroRun(payload.RetroRun), Agent: agent,
				ID: id, Row: row.ID, Reason: wakeReason(payload.WakeKind, payload.WakeDetail), Kept: kept, Resume: resume, News: news.news, NewsOnly: payload.News, PlanTask: payload.PlanTask, Branch: payload.Branch, WaitID: payload.WaitID,
				StartAt: startAt}
			if payload.CheckLook > 0 {
				task.CheckLook = supervise.CheckLook{Look: payload.CheckLook, OpenedAt: payload.CheckOpenedAt}
			}
			task.PhaseAssignment = payload.Phase != "" && !payload.News && payload.WakeKind == "" &&
				payload.CheckLook == 0 && payload.RetroRun == 0 && !payload.RetroWake &&
				(payload.Entry > 0 || payload.LevelResume())
			if task.PhaseAssignment {
				task.PhaseAssignmentEntry = payload.Entry
			}
			if payload.LevelResume() {
				task.Entry = 0
			}
		}
		if err := machine.StartedBy(ctx, row.ID, task, checkRetirement); err != nil {
			return r.startFenceError(ctx, row, payload, token, machine, fmt.Errorf("record the start of claim %s: %w", token, err))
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
		if checkerWakeEnded(payload, machine.Claim().State) {
			return r.finishRejectedWake(ctx, row, issue.Key, token, machine, "claim failed or retired while the row ran")
		}
		carriesSignOff, err := r.markSignOff(ctx, machine, token, row, payload, issue.Key, machine.Claim())
		if err != nil {
			return err
		}
		if carriesSignOff {
			work.Phase = phase.Merging
		}
		retryClaim := func(retry supervise.RequestRetry) error {
			retry.CheckRetirement = checkRetirement
			return machine.Handle(ctx, retry)
		}
		current := machine.Claim()
		state := current.State
		var brought error
		releasedHold := false
		switch state {
		case supervise.StateQueued:
			if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token, Start: work, Readmission: readmissionOf(payload)}); err != nil {
				brought = fmt.Errorf("start claim %s: %w", token, err)
			}
		case supervise.StateSuspended:
			reason := fmt.Sprintf("start row %d of %s (phase %q)", row.ID, issue.Key, payload.Phase)
			switch {
			case payload.CheckLook > 0:
				reason = fmt.Sprintf("start row %d of %s (production check look %d)", row.ID, issue.Key, payload.CheckLook)
			case payload.RetroRun > 0:
				reason = fmt.Sprintf("start row %d of %s (the %s of run %d)", row.ID, issue.Key, record.RetroName(issue, payload.RetroRun), payload.RetroRun)
			case payload.RetroWake:
				reason = fmt.Sprintf("start row %d of %s (a finding of a retro after a close in its tree)", row.ID, issue.Key)
			}
			if err := machine.Handle(ctx, supervise.RequestRuleResume{Claim: token, Reason: reason, Start: work,
				Readmission: readmissionOf(payload)}); err != nil {
				brought = fmt.Errorf("resume claim %s: %w", token, err)
			}
		case supervise.StateLaunching:
			if wake := machine.View().WakeWaiting; payload.Readmission == nil || wake == nil || wake.Kind != supervise.WakeLaunchHeld {
				break
			}
			if err := retryClaim(startRetry(token, payload, work)); err != nil {
				brought = fmt.Errorf("release the held launch of claim %s: %w", token, err)
			}
			readmission := readmissionOf(payload)
			releasedHold = !current.Readmissions.Took(readmission) && machine.Claim().Readmissions.Took(readmission)
		case supervise.StateFailed:
			if payload.RuleResume {
				r.log.Info("outbox boot rule-resume finished: its claim spent the launch budget", "row", row.ID, "issue", issue.Key, "role", payload.Role)
				return nil
			}
			again := startRetry(token, payload, work)
			again.OneAttemptLeft = payload.CheckLook > 0
			if err := retryClaim(again); err != nil {
				brought = fmt.Errorf("retry claim %s: %w", token, err)
			}
		case supervise.StateRetired:
			retry := startRetry(token, payload, work)
			if checkRetirement != nil {
				if err := machine.PrepareStart(ctx, "", checkRetirement); err != nil {
					return r.startFenceError(ctx, row, payload, token, machine, err)
				}
			}
			if err := r.provisionWorkspace(ctx, issue); err != nil {
				return err
			}
			if err := retryClaim(retry); err != nil {
				brought = fmt.Errorf("relaunch retired claim %s: %w", token, err)
				if !errors.Is(err, supervise.ErrStartLeft) {
					brought = fmt.Errorf("launch again the agent of retired claim %s: %w", token, err)
				}
			}
		}
		if errors.Is(brought, errStartPredatesRetirement) {
			return r.startFenceError(ctx, row, payload, token, machine, brought)
		}
		if errors.Is(brought, supervise.ErrRetryWaitsForRetirement) {
			return brought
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
		if errors.Is(brought, supervise.ErrStartStopped) {
			r.log.Info("outbox start's launch was cut short by a stop of its claim; finished without launching it again",
				"row", row.ID, "issue", issue.Key, "phase", payload.Phase, "role", payload.Role, "error", brought)
			return nil
		}
		if brought != nil {
			return r.checkLookStartError(ctx, row, issue, check, brought)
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
		keeps := (payload.ResumeTask || supervise.FailedOrRetired(state) || releasedHold) && keepsStartTask(held, task)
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
			if err := machine.Handle(ctx, *task); err != nil {
				return fmt.Errorf("deliver to claim %s: %w", token, err)
			}
			gave = true
		}
		if payload.OwedEffect != 0 && (gave || waits || keeps && held.HoldsEntryOf(payload.Role, payload.Entry)) {
			if err := r.owedDelivered(ctx, issue.Key, core.EffectID(payload.OwedEffect), r.coreTime()); err != nil {
				return fmt.Errorf("tell the workflow core that claim %s has the task it owed: %w", token, err)
			}
		}
		if !payload.FirstMessage && !payload.News && !payload.RetroWake && supervise.SaidReady(state) && payload.Role == claim.RoleArchitect {
			if err := r.settleKept(ctx, row, payload, gave); err != nil {
				return err
			}
			if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("start-running:%s:%d", token, row.ID),
				intake.ClaimReady{Issue: issue.Key, Role: payload.Role, Claim: intake.NamedClaim(machine.Claim()), Launch: machine.Claim().Generation,
					Paced: true}, r.handlers...); err != nil {
				return fmt.Errorf("tell the running architect of %s its issues: %w", issue.Key, err)
			}
		}
		if payload.FirstMessage {
			return r.awaitFirstMessageTurn(row, issue.Key, token, machine.Claim())
		}
		return nil
	case "suspend", "step_stop":
		if !found {
			return r.stopWithoutMachine(ctx, row, token)
		}
		held, stoppable := claimToStop(machine)
		if !stoppable {
			return nil
		}
		if last := held.LastStartRow; !workflow.StopActs(row.ID, payload, last, nil) {
			r.log.Info("outbox "+string(payload.Op)+" superseded by a newer start; finished without acting",
				"row", row.ID, "issue", issue.Key, "role", payload.Role, "phase", issue.Phase, "start-row", last)
			return nil
		}
		if fence, turned := payload.TurnStart, machine.Claim().LastTurnStart.Truncate(time.Microsecond); fence != nil && turned.After(*fence) {
			r.log.Info("outbox suspend of a left pod's close held: the claim started a turn after the close's check; finished without acting",
				"row", row.ID, "issue", issue.Key, "role", payload.Role, "turn-start", turned, "check-turn-start", *fence)
			return nil
		}
		if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: token, Reason: payload.Reason, By: supervise.SuspendedByDaemon}); err != nil {
			return fmt.Errorf("suspend claim %s: %w", token, err)
		}
		r.takeOverRelease(ctx, row.Issue, token)
		return nil
	case "release":
		decision, err := r.trees.IssueReleaseStop(ctx, r.project, row.Issue, row.ID)
		if err != nil {
			return err
		}
		switch decision.Act {
		case store.ReleaseOver:
			r.log.Info("outbox release finished without acting: the pod's release is over",
				"row", row.ID, "issue", issue.Key, "role", payload.Role)
			return nil
		case store.ReleaseCancel:
			hold, why := releaseHold(decision.Cause)
			return r.cancelRelease(ctx, row.Issue, payload.Tree, hold, why)
		}
		if !found {
			return r.stopWithoutMachine(ctx, row, token)
		}
		if _, stoppable := claimToStop(machine); !stoppable {
			return nil
		}
		if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: token, Reason: payload.Reason, By: supervise.SuspendedByReleased}); err != nil {
			return fmt.Errorf("release claim %s: %w", token, err)
		}
		return r.trees.ReleaseSuspendedClaim(ctx, r.project, row.Issue, token, row.ID)
	case "issue_close":
		if !found {
			return r.stopWithoutMachine(ctx, row, token)
		}
		if last := machine.View().Claim.LastStartRow; !workflow.StopActs(row.ID, payload, last, nil) {
			r.log.Info("outbox issue close superseded by a newer start; finished without acting",
				"row", row.ID, "issue", issue.Key, "role", payload.Role, "start-row", last)
			return nil
		}
		if err := machine.Handle(ctx, supervise.RequestIssueClose{Claim: token, WriteMark: row.WriteMark}); err != nil {
			return fmt.Errorf("close the issue of claim %s: %w", token, err)
		}
		r.forgetIdleRelease(ctx, row.Issue)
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
		if err := machine.Handle(ctx, supervise.RequestTreeClose{Claim: token, WriteMark: row.WriteMark}); err != nil {
			return fmt.Errorf("close the tree of claim %s: %w", token, err)
		}
		r.forgetIdleRelease(ctx, row.Issue)
		return nil
	default:
		return fmt.Errorf("outbox row %d has unknown supervise operation %q", row.ID, payload.Op)
	}
}

func claimToStop(machine *supervise.Machine) (supervise.Claim, bool) {
	held := machine.View().Claim
	if supervise.FailedOrRetired(held.State) {
		held = machine.Claim()
	}
	return held, !supervise.FailedOrRetired(held.State)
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

func (r *outbox) retireUnstartedOfLeftIssue(ctx context.Context, row record.OutboxRow, issue string) (left bool, err error) {
	unstarted := r.claimsOfIssueWhere(issue, supervise.Claim.Unstarted)
	if len(unstarted) == 0 {
		return false, nil
	}
	var stands bool
	var retroAgent claim.Token
	err = store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if stands, err = store.StandsForUnstartedClaim(ctx, tx, issue, record.OutOfWorkflow); err != nil {
			return err
		}
		retro, err := r.records.OpenRetroOfIssue(ctx, tx, issue)
		if err != nil {
			return err
		}
		if retro != nil {
			retroAgent = retro.Agent
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("read %s again for the %d claims of it no start has run against: %w", issue, len(unstarted), err)
	}
	if stands {
		return false, nil
	}
	for _, machine := range unstarted {
		token := machine.Published().Token
		if retroAgent != "" && token == retroAgent {
			continue
		}
		if err := machine.Handle(ctx, supervise.RequestTreeClose{Claim: token, IfUnstarted: true}); err != nil {
			return false, fmt.Errorf("retire claim %s, stored after %s left the workflow: %w", token, issue, err)
		}
		r.log.Info("outbox start: a claim no start has run against, of an issue that has left the workflow, is retired", "row", row.ID,
			"issue", issue, "claim", token)
	}
	return true, nil
}

func (r *outbox) startAgent(ctx context.Context, issue string, token claim.Token, named stepplan.AgentID, held supervise.Claim) (stepplan.AgentID, error) {
	if named != "" || held.SessionAgent != "" || held.Launched() {
		return named, nil
	}
	return store.ClaimAgentFromSteps(ctx, r.pool, issue, token)
}

func childArchitectFirstStart(issue record.Issue, payload record.SuperviseRequest) bool {
	if payload.Role != claim.RoleArchitect || claim.IsTreeRoot(issue.Key, issue.Tree) || payload.Phase != "" || payload.News {
		return false
	}
	return payload.Task == "" || record.OnNextChange(issue) && strings.Contains(payload.Task, workflow.RequestInstructionLabel)
}

func (r *outbox) stopElsewhere(ctx context.Context, issue record.Issue) error {
	var running []string
	var left []string
	for _, machine := range r.claimsOfIssue(issue.Key) {
		tree := machine.View().Claim.Tree
		if tree == issue.Tree {
			continue
		}
		still, stopped, err := r.stopCarried(ctx, machine, issue)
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

func (r *outbox) stopCarried(ctx context.Context, machine *supervise.Machine, issue record.Issue) (still string, stopped bool, err error) {
	held := machine.Claim()
	token := held.Token
	if held.Tree == issue.Tree || held.RunsNothing() {
		return "", false, nil
	}
	var oldRoot *record.Issue
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		oldRoot, err = r.records.Issue(ctx, tx, held.Tree)
		return err
	}); err != nil {
		return "", false, fmt.Errorf("read the root of tree %s, which claim %s still runs in: %w", held.Tree, token, err)
	}
	held, err = suspendClaim(ctx, machine, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByDaemon,
		Deadline: carriedStopDeadline(oldRoot, r.now(), r.supervisor.deps.Timeouts.Stop),
		Reason:   fmt.Sprintf("%s moved from tree %s to tree %s", issue.Key, held.Tree, issue.Tree)})
	if err != nil {
		return "", false, err
	}
	if !held.RunsNothing() {
		return fmt.Sprintf("%s:%s in tree %s", token, held.State, held.Tree), false, nil
	}
	return "", true, nil
}

func (r *outbox) stopInLeftTree(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue, token claim.Token) error {
	machine, found := r.supervisor.Machine(token)
	if !found {
		may, err := r.trees.StoredClaimMayRunIn(ctx, token, payload.Tree)
		if err != nil {
			return err
		}
		if may {
			return wait.Errorf("%s of tree %s, which %s has left for tree %s, waits for the supervising machine of its stored claim %s",
				payload.Op, payload.Tree, issue.Key, issue.Tree, token)
		}
		return nil
	}
	if machine.View().Claim.Tree != payload.Tree {
		return nil
	}
	still, stopped, err := r.stopCarried(ctx, machine, issue)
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

func carriedStopDeadline(oldRoot *record.Issue, now time.Time, stop time.Duration) time.Time {
	if oldRoot != nil && oldRoot.LingerUntil != nil {
		return *oldRoot.LingerUntil
	}
	return now.Add(stop)
}

func (r *outbox) reservedTreeClose(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, token claim.Token) (bool, error) {
	lifecycle, reserved, err := r.trees.ReserveWorkflowTreeCleanup(ctx, r.project, payload.Tree, payload.Linger)
	if err != nil {
		return true, fmt.Errorf("reserve cleanup of workflow tree %s: %w", payload.Tree, err)
	}
	if !reserved {
		return false, nil
	}
	if machine, found := r.supervisor.Machine(token); found {
		if err := machine.Handle(ctx, supervise.RequestTreeClose{Claim: token, WriteMark: row.WriteMark}); err != nil {
			return true, fmt.Errorf("close the tree of claim %s: %w", token, err)
		}
	}
	r.forgetIdleRelease(ctx, row.Issue)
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
			return nil
		}
		branch, err := r.records.BranchQueued(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		if branch {
			waitsFor = fmt.Sprintf("the branch of %s, which a row of the outbox has still to create", issue.Key)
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

func (r *outbox) suspendIssue(ctx context.Context, row record.OutboxRow, value record.IssueSuspend) error {
	if r.supervisor == nil {
		return errors.New("issue suspension executor has no claim supervisor")
	}
	suspender, ok := r.supervisor.deps.Runtime.(runtime.IssueSuspender)
	if !ok {
		return nil
	}
	closing := store.IssueClose{Issue: row.Issue, Tree: value.Tree, IssueGeneration: value.Generation,
		TreeGeneration: value.TreeGeneration, Row: row.ID, TurnStart: value.TurnStart}
	ended, authorized := true, false
	if err := suspender.SuspendIssue(ctx, row.Issue, value.Tree, func(ctx context.Context) (bool, error) {
		if value.PodUID != "" && !r.holdsPod(row.Issue, value.PodUID) {
			r.log.Info("outbox: the pod the close's check read is no longer the issue's pod; the suspension takes nothing",
				"issue", row.Issue, "readPod", value.PodUID)
			ended = false
			return false, nil
		}
		act, err := r.trees.IssueSuspension(ctx, r.project, closing, record.OutOfWorkflow)
		ended = act
		authorized = act && err == nil
		return act, err
	}); err != nil {
		return err
	}
	if authorized {
		if err := r.podDeleted(ctx, row.Issue, "the issue's close, park, linger or production check deleted its pod"); err != nil {
			return err
		}
	}
	if ended {
		r.endPods(ctx, row.Issue)
	}
	return nil
}

func (r *outbox) podDeleted(ctx context.Context, issue, why string) error {
	ended, err := r.trees.EndPausePodHold(ctx, r.dispatchProject, issue, store.PausePodHoldDeleted, r.now().UTC())
	if err != nil {
		return err
	}
	if ended {
		r.log.Info("pause: a pod's hold ended; the pod was deleted", "issue", issue, "reason", why)
	}
	return nil
}

func (r *outbox) releaseIssue(ctx context.Context, row record.OutboxRow, payload record.IssueRelease) error {
	if r.supervisor == nil {
		return errors.New("issue release executor has no claim supervisor")
	}
	releaser, ok := r.supervisor.deps.Runtime.(runtime.IssueReleaser)
	if !ok {
		return nil
	}
	releasing := store.IssueReleased{Issue: row.Issue, Tree: payload.Tree, IssueGeneration: payload.Generation,
		TreeGeneration: payload.TreeGeneration, Row: row.ID}
	first, err := r.trees.IssueRelease(ctx, r.project, releasing, record.OutOfWorkflow)
	if err != nil {
		return err
	}
	switch first.Act {
	case store.ReleaseOver:
		r.log.Info("outbox release teardown finished without acting: the pod's release is over",
			"row", row.ID, "issue", row.Issue)
		return nil
	case store.ReleaseCancel:
		hold, why := releaseHold(first.Cause)
		return r.cancelRelease(ctx, row.Issue, payload.Tree, hold, why)
	}
	decision := first
	scope := teardownScope(payload, !first.SuspendsNoRole)
	authorize := func(ctx context.Context) (bool, error) {
		pod := payload.PodUID
		if pod != "" && !r.holdsPod(row.Issue, pod) {
			inner, err := r.trees.IssueRelease(ctx, r.project, releasing, record.OutOfWorkflow)
			if err != nil {
				return false, err
			}
			if inner.Act == store.ReleaseActs && !inner.Committed && !inner.PodTaken {
				r.log.Info("outbox: the pod the release was marked over is no longer the issue's pod; the teardown takes nothing and the release is cancelled",
					"issue", row.Issue, "readPod", pod, "workspaceReadScope", scope)
				inner.Act, inner.Cause = store.ReleaseCancel, store.ReleaseCauseOvertaken
			}
			decision = inner
			return inner.Act == store.ReleaseActs, nil
		}
		var fence store.PauseStopFence
		if scope != "" {
			if pod == "" {
				pod = livePod(r.supervisor.deps.Runtime, row.Issue)
			}
			views := r.stopViewsOf(row.Issue)
			if views.deciding.token != "" {
				return false, wait.Errorf("%s: issue %s, pod %q, the machine of claim %s", teardownDecidingWait, row.Issue, pod, views.deciding.token)
			}
			fence = store.PauseStopFence{Pod: pod, AllHeadsClean: scope == shimwire.ReadScopeAllHeads && !payload.ReadConfirmed, Owed: views.owed}
		}
		inner, err := r.trees.CommitIssueRelease(ctx, r.project, releasing, fence, record.OutOfWorkflow)
		if err != nil {
			return false, err
		}
		if inner.Act == store.ReleaseCancel && inner.Cause == store.ReleaseCausePauseStopped {
			r.log.Info(pauseStoppedAfterCheckLine,
				"issue", row.Issue, "pod", pod, "workspaceReadScope", scope, "hold", workflow.IdleHoldPauseStoppedAfterCheck.String())
		}
		decision = inner
		return inner.Act == store.ReleaseActs, nil
	}
	var sandboxName string
	var claims store.ClaimStates
	if decision.SuspendsNoRole {
		sandboxName = r.issueSandboxName(row.Issue)
		if claims, err = r.trees.ClaimStatesIn(ctx, r.project, row.Issue); err != nil {
			return err
		}
	}
	records := first.PodTaken
	if !first.PodTaken {
		recordsAnyway := !decision.SuspendsNoRole || first.Teardown == store.TeardownReached
		var writing func(context.Context) error
		if !recordsAnyway {
			writing = func(ctx context.Context) error {
				return r.trees.NoteReleaseTeardown(ctx, r.project, row.Issue, decision.Release, store.TeardownReached)
			}
		}
		released, err := releaser.ReleaseIssue(ctx, row.Issue, payload.Tree, authorize, writing)
		if err != nil {
			return err
		}
		switch decision.Act {
		case store.ReleaseOver:
			r.log.Info("outbox release teardown finished without acting: the pod's release was over when the runtime asked",
				"row", row.ID, "issue", row.Issue)
			return nil
		case store.ReleaseCancel:
			hold, why := releaseHold(decision.Cause)
			return r.cancelRelease(ctx, row.Issue, payload.Tree, hold, why)
		}
		records = recordsAnyway || released
	}
	var unrecorded error
	var rel store.PodRelease
	if records {
		suspended := decision.Suspended
		if decision.SuspendsNoRole {
			suspended = nil
		}
		rel = r.podRelease(row.Issue, payload.PodUID, decision.Release, payload.Generation, suspended)
		wrote, err := r.recordPodRelease(ctx, rel)
		if err != nil {
			if !r.recordGivenUp(decision) {
				return err
			}
			unrecorded = err
		}
		read := teardownRead(scope, payload.PodUID, payload.ReadConfirmed)
		switch {
		case wrote && decision.SuspendsNoRole:
			r.log.Info("outbox: released the pod of an issue no role can use; the release suspended no role, and a role that a pause or an earlier release stopped comes back at its own next wake, in a new pod",
				append([]any{"issue", row.Issue, "tree", payload.Tree, "generation", payload.Generation,
					"sandbox", sandboxName, "claims", claims}, read...)...)
		case wrote && payload.ReadConfirmed:
			r.log.Info("outbox: released the idle pod of an issue that no path could read, on a person's confirmation that its workspace could go; its roles resume in the same sessions at the next wake",
				append([]any{"issue", row.Issue, "tree", payload.Tree, "generation", payload.Generation}, read...)...)
		case wrote:
			r.log.Info("outbox: released the idle pod of an issue, whose workspace held no unpushed commit on a working copy or a bookmark and no working-copy change; its roles resume in the same sessions at the next wake",
				append([]any{"issue", row.Issue, "tree", payload.Tree, "generation", payload.Generation}, read...)...)
		}
	}
	gone := "a release's teardown deleted the pod"
	if !records {
		gone = "a release's teardown found the pod already gone"
	}
	if err := r.podDeleted(ctx, row.Issue, gone); err != nil {
		return err
	}
	r.endPods(ctx, row.Issue)
	if decision.SuspendsNoRole {
		if !records {
			r.log.Info("outbox: the release found no Sandbox of the issue to release and released nothing",
				"issue", row.Issue, "tree", payload.Tree, "generation", payload.Generation, "claims", claims)
		}
		return r.clearOrSettleRelease(ctx, row.Issue, rel, unrecorded)
	}
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if err := r.armBackstops(ctx, issue); err != nil {
		return err
	}
	return r.clearOrSettleRelease(ctx, row.Issue, rel, unrecorded)
}

func teardownRead(scope, podUID string, confirmed bool) []any {
	switch {
	case scope == "":
		return []any{"workspaceRead", "none"}
	case confirmed:
		return []any{"workspaceRead", "failed", "workspaceReadScope", scope, "workspaceReadPod", podUID,
			"workspaceReadError", "no path of the pod could read its workspace", "workspaceReadConfirmed", true}
	}
	return []any{"workspaceRead", "found no work", "workspaceReadScope", scope, "workspaceReadPod", podUID}
}

const readScopeUnrecorded = "unrecorded"

func teardownScope(payload record.IssueRelease, idle bool) string {
	switch {
	case payload.ReadScope != "":
		return payload.ReadScope
	case idle:
		return shimwire.ReadScopeOrdinary
	case payload.PodUID != "":
		return readScopeUnrecorded
	}
	return ""
}

const pauseStoppedAfterCheck = "a project's pause stopped a role in the pod after the release's workspace check, which did not read every head of its disk"

const pauseStoppedAfterCheckLine = "outbox: " + pauseStoppedAfterCheck + "; the teardown takes nothing and the release is cancelled"

const teardownDecidingWait = "the release's teardown takes nothing while the machine of a claim of its issue is in a decision, which may be a pause's stop that it has not published yet"

func (r *outbox) stopViewsOf(issue string) stopViews {
	if r.pauseStopViews == nil {
		return stopViews{}
	}
	return r.pauseStopViews(issue)
}

func (r *outbox) issueSandboxName(issue string) string {
	podRuntime, ok := r.supervisor.deps.Runtime.(issuePods)
	if !ok {
		return ""
	}
	name, _ := podRuntime.IssueSandbox(issue)
	return name
}

func (r *outbox) cancelRelease(ctx context.Context, issue, tree string, hold workflow.IdleHold, why string) error {
	return store.TransactScoped(ctx, r.trees.Pool(), "cancel an issue release", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		cancelled, err := r.trees.CancelIssueRelease(ctx, r.project, issue, r.releaseResume(issue, tree), record.OutOfWorkflow,
			r.pausedCancel())
		if err != nil {
			return err
		}
		if err := store.RecordPodHoldTx(ctx, tx, store.PodHold{Project: r.project, Issue: issue,
			Reason: hold.String(), At: r.now().UTC()}); err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			switch {
			case cancelled.SuspendsNoRole:
				r.log.Info("outbox: the release of an issue's pod that no role can use did not finish; the pod stands with every claim of it as it was",
					"issue", issue, "hold", hold.String(), "reason", why)
			case cancelled.Pause != 0:
				r.log.Info("outbox: the idle release of an issue's pod did not finish while its project is paused; its roles stay stopped by the pause in the same pod",
					"issue", issue, "hold", hold.String(), "reason", why, "pause", cancelled.Pause, "stopped", cancelled.Stopped)
			default:
				r.log.Info("outbox: the idle release of an issue's pod did not finish; its roles go on in the same pod",
					"issue", issue, "hold", hold.String(), "reason", why, "resumed", cancelled.Resumed)
			}
		})
		return nil
	})
}

func (r *outbox) pausedCancel() store.ReleaseCancelPause {
	return store.ReleaseCancelPause{
		At:       r.now(),
		Backstop: r.backstop,
		OpenWorkers: func(ctx context.Context, tx pgx.Tx, key string) ([]claim.Token, error) {
			issue, err := r.records.Issue(ctx, tx, key)
			if err != nil || issue == nil {
				return nil, err
			}
			steps := workflow.OpenStepsOf(*issue)
			if len(steps) == 0 {
				return nil, nil
			}
			runs, err := r.records.OpenRuns(ctx, tx, []string{key})
			if err != nil {
				return nil, err
			}
			workers := make([]claim.Token, 0, len(steps))
			for _, step := range steps {
				worker, err := workflow.StepWorker(r.project, key, step, runs)
				if err != nil {
					return nil, err
				}
				if !slices.Contains(workers, worker) {
					workers = append(workers, worker)
				}
			}
			return workers, nil
		},
		GetsBackstop:      r.getsBackstop,
		WakeTask:          workflow.PausedWakeTask,
		TakenOverWakeTask: workflow.TakenOverWakeTask,
	}
}

func (r *outbox) releaseResume(issue, tree string) store.ReleaseWokenRow {
	return func(token claim.Token, role claim.Role, run store.IssueRun, wake store.DroppedWake) (store.IdleReleaseRow, error) {
		read := record.Issue{Key: issue, Tree: run.Tree, Generation: run.Generation, TreeGeneration: run.TreeGeneration}
		task := workflow.CancelledWakeTask(wake.Kind, wake.Detail, wake.Task)
		if wake.RetroWake {
			task = workflow.TakenOverWakeTask(wake.Kind, wake.Detail, wake.Task)
		}
		named, err := record.SuperviseClaimNamed(r.project, issue, role, token)
		if err != nil {
			return store.IdleReleaseRow{}, fmt.Errorf("name the claim of %s's resume of %s: %w", issue, token, err)
		}
		start := record.SuperviseRequest{Op: "start", Tree: tree, Role: role, Claim: named, Generation: read.GenerationOf("start", role), Task: task,
			ReleaseResume: true, RoundNamed: task != "" && role == claim.RoleReviewer, RetroRun: wake.RetroRun, CheckOpenedAt: wake.CheckOpenedAt}
		if task != "" {
			start.WaitID = wake.WaitID
		}
		if wake.RetroWake {
			start.RetroWake, start.WakeKind, start.WakeDetail = true, wake.Kind, wake.Detail
		}
		row, err := record.NewOutboxRow(issue, start, r.now())
		if err != nil {
			return store.IdleReleaseRow{}, fmt.Errorf("encode the resume of %s's claim %s: %w", issue, token, err)
		}
		return store.IdleReleaseRow{Kind: string(row.Kind), Payload: row.Payload}, nil
	}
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

func (r *outbox) ensureReviewObjects(ctx context.Context, key string, repo ghrepo.Repository, git, base, head string) error {
	if r.podsProvision() {
		return nil
	}
	located, err := workspace.Location(r.stateDir, repo, key)
	if err != nil {
		return err
	}
	served := r.repositories.serving(repo)
	readToken := func(ctx context.Context) (string, error) {
		if r.tokens == nil {
			return "", errors.New("supervise executor has no GitHub App token manager")
		}
		lease, err := r.tokens.ReadToken(ctx, appauth.Implement, served.Owner())
		if err != nil {
			return "", fmt.Errorf("mint the read token for %s: %w", served, err)
		}
		return lease.Token, nil
	}
	issue, releaseIssue := r.provisions.issues.take(located.Dir)
	defer releaseIssue()
	issue.Lock()
	defer issue.Unlock()
	store, releaseStore := r.provisions.stores.take(located.Clone, r.acts.CloneLockAcross)
	defer releaseStore()
	return r.acts.PrepareReview(ctx, r.stateDir, reviewObjects{located: located, git: git, base: base, head: head, store: store},
		reviewOrigin{URL: reviewFetchURL(r.gitOrigin, repo, served), Token: readToken, Git: r.gitOrigin},
		paneuser.Lines{Log: r.log, Level: slog.LevelWarn, Message: "review objects: ", Attrs: []any{"issue", key}})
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

func (r *outbox) seedGate(ctx context.Context, row record.OutboxRow, payload record.GateSeed) error {
	if r.dispatch == nil {
		return errors.New("gate seed executor has no Dispatch client")
	}
	if err := r.seedGateDocument(ctx, row, payload); err != nil {
		return err
	}
	return r.seedGateBasis(ctx, row, payload)
}

func (r *outbox) seedGateDocument(ctx context.Context, row record.OutboxRow, payload record.GateSeed) error {
	issue, err := r.dispatch.IssueRow(ctx, row.Issue)
	if err != nil {
		return fmt.Errorf("read Dispatch issue %s before the approval of %s: %w", row.Issue, payload.ArtifactID, err)
	}
	since, readAt := issue.LastSeq, r.now().UTC()
	approval, err := r.dispatch.Approval(ctx, payload.ArtifactID)
	if err != nil {
		return fmt.Errorf("read Dispatch approval %s: %w", payload.ArtifactID, err)
	}
	carried := approval.IssueKey != "" && approval.IssueKey != row.Issue
	read := intake.ReadApproval(approval, since, readAt, carried)
	shown := approval
	shown.IssueKey = cmp.Or(approval.IssueKey, row.Issue)
	intake.LogRefusedApproval(r.log, payload.ArtifactID, shown)
	verdict := approval.DigestOwed != nil
	if read.Kind == intake.DispatchArtifactVersion && !verdict && approval.LatestVersion == payload.Version {
		return nil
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
		if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, intake.GateAboveDispatch{Generation: payload.Generation, Above: payload.Version, Read: fact}, r.handlers...); err != nil {
			return fmt.Errorf("reset the gate of %s to the version Dispatch holds: %w", row.Issue, err)
		}
		return nil
	}
	id := fmt.Sprintf("gate-seed:%s:%d:%s:%s:%s:%d:%d", row.Issue, payload.Generation, payload.Step, payload.ArtifactID, fact.Kind, fact.Version, fact.Mark.ID()) + found
	if fact.Kind == intake.DispatchArtifactVersion && fact.RequestWaitsOnAgent {
		id += ":with-agent"
	}
	_, err = intake.ApplyFact(ctx, r.pool, "outbox", id, fact, r.handlers...)
	if err != nil {
		return fmt.Errorf("apply approved gate seed for %s: %w", row.Issue, err)
	}
	return nil
}

func (r *outbox) seedGateBasis(ctx context.Context, row record.OutboxRow, payload record.GateSeed) error {
	step := payload.Step.OrSpec()
	var gate *record.DesignGate
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		gates, err := r.records.GatesOf(ctx, tx, row.Issue)
		if held, ok := gates[step]; ok {
			gate = &held
		}
		return err
	}); err != nil {
		return fmt.Errorf("read the design gate of %s: %w", row.Issue, err)
	}
	if gate == nil || !gate.OnBasis() || gate.ArtifactID != payload.ArtifactID {
		return nil
	}
	basis := *gate.Basis
	reviews, err := r.dispatch.Reviews(ctx, basis.ArtifactID)
	if err != nil {
		return fmt.Errorf("read Dispatch reviews of %s, the basis of %s: %w", basis.ArtifactID, row.Issue, err)
	}
	var asked []dispatch.Review
	for _, review := range slices.Backward(reviews) {
		if workflow.BasisChangesRequest(*gate, review.State == "changes_requested", review.Version, review.Actor, record.EventMark{At: review.At}) {
			asked = append(asked, review)
		}
	}
	if len(asked) == 0 {
		return nil
	}
	approval, err := r.dispatch.Approval(ctx, basis.ArtifactID)
	if err != nil {
		return fmt.Errorf("read Dispatch approval %s, the basis of %s: %w", basis.ArtifactID, row.Issue, err)
	}
	for _, review := range asked {
		read := basisReview(review, approval)
		id := fmt.Sprintf("basis-changes:%s:%d:%s:%s:%d:%d", row.Issue, payload.Generation, step, basis.ArtifactID, basis.Version, read.Mark.ID())
		if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, intake.BasisChangesRead{Issue: row.Issue, Step: step, Generation: payload.Generation,
			BasisArtifactID: basis.ArtifactID, BasisVersion: basis.Version, Changes: read}, r.handlers...); err != nil {
			return fmt.Errorf("apply the gate seed's read of the basis of %s: %w", row.Issue, err)
		}
	}
	return nil
}

func basisReview(review dispatch.Review, approval dispatch.Approval) intake.BasisReview {
	read := intake.BasisReview{Mark: record.EventMark{At: review.At}, Actor: review.Actor, Reason: review.Reason}
	if approval.Version != nil && *approval.Version == review.Version && approval.State == review.State && approval.At.Equal(review.At) {
		read.Mark.Seq = approval.Seq
	}
	return read
}

func (r *outbox) seedPendingBasis(ctx context.Context, row record.OutboxRow, payload record.PendingBasisSeed) error {
	if r.dispatch == nil {
		return errors.New("pending-basis seed executor has no Dispatch client")
	}
	waits, err := r.pendingBasisSeedWaits(ctx, row.Issue, payload)
	if err != nil {
		return err
	}
	if !waits {
		r.log.Info("outbox pending-basis seed finished without reading: no step waits on it",
			"row", row.ID, "issue", row.Issue, "step", payload.Step, "ask", payload.Ask)
		return nil
	}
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
	switch {
	case result.Duplicate:
		r.log.Info("outbox pending-basis seed read what an earlier read of the same wait found, so its fact is a duplicate and changes nothing",
			"row", row.ID, "issue", row.Issue, "step", payload.Step, "ask", payload.Ask, "basis", payload.BasisArtifactID,
			"basis_version", payload.BasisVersion, "ancestor", read.Approval.IssueKey, "ancestor_status", read.Ancestor.Status,
			"found", found)
	case result.Unspent:
		r.log.Info("outbox pending-basis seed read a status the daemon sets back and changed nothing, so its fact is left unspent and the same read is judged again",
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
	if r.dispatch == nil {
		return errors.New("re-parent seed executor has no Dispatch client")
	}
	version, err := r.reparentBasisVersion(ctx, payload.Parent)
	if err != nil {
		return err
	}
	id := fmt.Sprintf("reparent-seed:%s:%d", row.Issue, row.ID)
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, intake.ReparentRead{Issue: row.Issue, Parent: payload.Parent, Tree: payload.Tree,
		Ran: payload.Ran, BasisVersion: version}, r.handlers...); err != nil {
		return fmt.Errorf("apply the re-parent seed of %s: %w", row.Issue, err)
	}
	return nil
}

func (r *outbox) reparentBasisVersion(ctx context.Context, parent string) (int, error) {
	issue, err := r.dispatch.IssueRow(ctx, parent)
	if err != nil {
		return 0, fmt.Errorf("read Dispatch issue %s, a new parent: %w", parent, err)
	}
	if !dispatch.CarriesLegionLabel(issue.Labels) || record.AcceptedStatus(issue.Status) || issue.PrimaryArtifactID == "" {
		return 0, nil
	}
	approval, err := r.dispatch.Approval(ctx, issue.PrimaryArtifactID)
	if err != nil {
		return 0, fmt.Errorf("read Dispatch approval %s, the primary document of %s: %w", issue.PrimaryArtifactID, parent, err)
	}
	if intake.LogRefusedApproval(r.log, issue.PrimaryArtifactID, approval) {
		return 0, nil
	}
	if !approval.Stands() {
		return 0, nil
	}
	version := approval.LatestVersion
	blocks, err := r.dispatch.VersionBlocks(ctx, issue.PrimaryArtifactID, version)
	if err != nil {
		return 0, fmt.Errorf("read version %d of %s, the primary document of %s: %w", version, issue.PrimaryArtifactID, parent, err)
	}
	if len(dispatch.RequirementIDs(blocks)) == 0 {
		return 0, nil
	}
	return version, nil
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

func (r *outbox) designGateClosed(ctx context.Context, issue record.Issue) (bool, error) {
	snapshot, err := r.readGateSnapshot(ctx, issue, false)
	return snapshot.closed, err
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
	if !workflow.StartsWork(payload) {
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
	stands, err := stepStandsIn(ctx, tx, records, issue, payload.Generation, token, payload.Phase)
	if err != nil || stands || payload.Op != "start" || payload.Task != "" ||
		payload.Entry != 0 || payload.News || payload.ResumeTask {
		return stands, err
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
	if payload.News {
		entry, _, err := r.startEntry(ctx, issue, payload.Role, token)
		if err != nil {
			return startNews{}, false, err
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
	if !payload.News && (payload.Entry == 0 || payload.LevelResume()) {
		return startNews{task: payload.Task, roundNamed: payload.RoundNamed}, false, nil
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

func (r *outbox) roleWaitsForItsPod(ctx context.Context, row record.OutboxRow, issue record.Issue, slot claim.Agent, role claim.Role, check *record.ProductionCheck) (bool, error) {
	pod, made, err := r.missingStartPodRole(ctx, issue, slot, role)
	if err != nil {
		if row.AwaitsPodSince == nil {
			return false, err
		}
		r.log.Warn("outbox start that waits for its pod could not read whether its plan defines the role of its step; it keeps its wait, and its next try reads the plan again",
			"row", row.ID, "issue", issue.Key, "role", role, "slot", slot, "error", err)
		return false, wait.Errorf("%w", heldPodWait(row.LastError))
	}
	if made == "" {
		return false, nil
	}
	told := row.AwaitsPodSince != nil && strings.HasPrefix(row.LastError, startWaitToldPrefix)
	mayHoldCheck := check != nil && !record.InWorkflow(issue)
	if !told || mayHoldCheck {
		notice, holdCheck, err := r.podlessWaitNotice(ctx, issue.Key, role, pod, made, mayHoldCheck)
		if err == nil && notice.Kind != "" {
			if holdCheck {
				return true, r.endUnreportedCheckLook(ctx, row, *check, notice.Reason, true)
			}
			if !told {
				err = r.enqueueNotice(ctx, issue.Key, notice.Kind, notice)
				told = err == nil
			}
		}
		if err != nil {
			r.log.Warn("outbox could not handle the pod wait; the next start attempt tries again",
				"row", row.ID, "issue", issue.Key, "role", role, "slot", slot, "pod", pod, "made", made, "error", err)
		}
	}
	prefix := pods.StartWaitsForPodPrefix
	if told {
		prefix = startWaitToldPrefix
	}
	return false, wait.Errorf("%s%s of %s, in the pod %s built %s: %w", prefix, role, issue.Key, pod, made, runtime.ErrAwaitsPodUpdate)
}

func (r *outbox) missingStartPodRole(ctx context.Context, issue record.Issue, slot claim.Agent, role claim.Role) (pod, made string, err error) {
	podRoles, ok := r.supervisor.deps.Runtime.(runtime.IssuePodRoles)
	if !ok {
		return "", "", nil
	}
	judged := role
	if runtime.OtherSlot(slot, role) {
		_, defined, err := planRoleOnPool(r.pool).of(ctx, issue.Key, role)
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

type podStartWait struct {
	idleReleaseOff bool
	decline        workflow.IdleHold
}

func (w podStartWait) holdsCheck(mayHoldCheck bool) bool {
	return mayHoldCheck && (w.idleReleaseOff ||
		w.decline == workflow.IdleHoldUnownedUnpushedWork || w.decline == workflow.IdleHoldUnownedWorkspaceNoReader)
}

func (r *outbox) podlessWaitNotice(ctx context.Context, issue string, role claim.Role, pod, made string, mayHoldCheck bool) (
	record.ControllerNotice, bool, error,
) {
	w, err := r.readPodStartWait(ctx, issue, role, pod)
	if err != nil || !w.idleReleaseOff && w.decline == workflow.IdleHoldNone {
		return record.ControllerNotice{}, false, err
	}
	holdCheck := w.holdsCheck(mayHoldCheck)
	var reason string
	if w.idleReleaseOff {
		reason = podWaitWithNoReleaseWords(issue, pod, role, made, holdCheck)
	} else {
		reason = podWaitDeclinedWords(issue, pod, role, made, w.decline, holdCheck)
	}
	return record.ControllerNotice{Kind: record.PodWaitHeldNotice, Role: role, Reason: reason}, holdCheck, nil
}

func (r *outbox) readPodStartWait(ctx context.Context, issue string, role claim.Role, pod string) (podStartWait, error) {
	claims, err := r.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		return podStartWait{}, fmt.Errorf("read the claims of %s for the wait of its %s: %w", issue, role, err)
	}
	_, byIssue := r.supervisor.podUpdateGroups(claims)
	group := byIssue[issue]
	hold, stands, err := r.supervisor.store.PausePodHoldOf(ctx, r.dispatchProject, issue)
	if err != nil {
		return podStartWait{}, fmt.Errorf("read the pause's hold of the pod of %s for the wait of its %s: %w", issue, role, err)
	}
	var holds podHolds
	if stands {
		holds = podHolds{hold}.lacked(issue, r.supervisor.deps.Runtime)
	}
	if ownership, _ := walkOwnsPod(group, holds.held()); ownership != walkOwnsNoPod {
		return podStartWait{}, nil
	}
	if !r.idleReleases {
		return podStartWait{idleReleaseOff: true}, nil
	}
	declined, err := r.supervisor.store.IdleDeclineOf(ctx, r.project, issue)
	if err != nil {
		return podStartWait{}, fmt.Errorf("read the decline of the pod of %s for the wait of its %s: %w", issue, role, err)
	}
	return podStartWait{decline: r.podlessDeclineHold(issue, pod, claims, declined)}, nil
}

func (r *outbox) podlessDeclineHold(issue, pod string, claims []supervise.Claim, declined pods.IdleDecline) workflow.IdleHold {
	var ofIssue []supervise.Claim
	for _, c := range claims {
		if c.Issue == issue {
			ofIssue = append(ofIssue, c)
		}
	}
	now := r.now().UTC()
	view := declineView(issue, pod, ofIssue)
	view.Declined = declined
	hold := workflow.NoRoleDiskHold(view, now)
	if (workflow.IdleDecision{Hold: hold}).TurnsOnKeptVolume() {
		volumes, ok := r.supervisor.deps.Runtime.(runtime.IssueVolumeReader)
		view.KeptVolume = ok && volumes.IssueKeepsVolume(issue, now)
		hold = workflow.NoRoleDiskHold(view, now)
	}
	return hold
}

const startWaitToldPrefix = pods.StartWaitsForPodPrefix + "the controller is told: "

func podWaitWithNoReleaseWords(issue, pod string, role claim.Role, made string, holdCheck bool) string {
	wait := ""
	if !holdCheck {
		wait = fmt.Sprintf("The start of %s waits until an operator acts. ", role)
	}
	return fmt.Sprintf("%s of %s cannot start. The pod %s of %s was made %s, and no role runs in that pod now. "+
		"The idle release of this deployment is off (idle_minutes: 0), so the daemon keeps that pod. %s"+
		"The disk of that pod can hold work that a role did not push.", role, issue, pod, issue, made, wait)
}

func podWaitDeclinedWords(issue, pod string, role claim.Role, made string, hold workflow.IdleHold, holdCheck bool) string {
	if hold == workflow.IdleHoldUnownedWorkspaceNoReader {
		return fmt.Sprintf("%s of %s cannot start. The pod %s of %s was made %s. "+
			"No path in the pod can read its workspace, so the daemon cannot show that the workspace holds nothing that no branch or tag on origin holds. "+
			"No role runs in the pod, so the daemon keeps the pod and opens no update round for it. "+
			"The workspace-no-reader notice of this pod says what the read found. Follow the steps of that notice. %s",
			role, issue, pod, issue, made, noReaderRules)
	}
	found := "The last read of its workspace that did not fail found work that no branch or tag on origin holds."
	ends := "Have a role push that work first."
	if !holdCheck {
		ends = fmt.Sprintf("The wait ends when a role of %s starts or runs a turn, or when the pod goes. %s", issue, ends)
	}
	then := "Then the idle release reads the workspace again before it releases the pod. " +
		fmt.Sprintf("If no role of %s runs, start one in this pod, for example with `legion claims resume`.", issue)
	if hold == workflow.IdleHoldUnownedWorkspaceUnread {
		found = "The last read of its workspace failed."
		ends = fmt.Sprintf("The wait ends one hour after that read, when a role of %s starts or runs a turn, or when the pod goes.", issue)
	}
	return fmt.Sprintf("%s of %s cannot start. The pod %s of %s was made %s. %s "+
		"No role runs in the pod, so the daemon keeps the pod and opens no update round for it. %s %s You are told this once.",
		role, issue, pod, issue, made, found, ends, then)
}

func (r *outbox) enqueueNotice(ctx context.Context, issue string, kind record.NoticeKind, payload record.OutboxPayload) error {
	row, err := record.NewOutboxRow(issue, payload, r.now().UTC())
	if err != nil {
		return fmt.Errorf("queue the %s notice of %s: %w", kind, issue, err)
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error { return r.records.Enqueue(ctx, tx, row) }); err != nil {
		return fmt.Errorf("queue the %s notice of %s: %w", kind, issue, err)
	}
	r.wake(issue, payload.OutboxKind())
	return nil
}

func (r *outbox) checkLookHolds(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue) (
	check *record.ProductionCheck, worker claim.Token, why string, err error,
) {
	look := supervise.CheckLook{Look: payload.CheckLook, OpenedAt: payload.CheckOpenedAt}
	err = store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		check, err = r.records.ProductionCheckAt(ctx, tx, row.Issue, payload.CheckOpenedAt)
		if err != nil {
			return err
		}
		role := payload.Role
		if check != nil {
			role = check.Role
		}
		why = record.WhyLookDoesNotHold(&issue, check, role, look, payload.LookID)
		if why != "" {
			return nil
		}
		worker, err = record.CheckWorker(ctx, r.records, tx, issue.Key, issue.Project, *check)
		if err != nil || !record.OnNextChange(issue) {
			return err
		}
		run, found, err := r.records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, worker)
		if err != nil {
			return err
		}
		if found && run.Mark == record.RunOpen {
			return fmt.Errorf("production assessment of %s waits for %s's phase work: %w", issue.Key, worker, supervise.ErrDeliveryPending)
		}
		return nil
	})
	if err != nil {
		return nil, "", "", fmt.Errorf("resolve the reporting claim for %s's production check: %w", issue.Key, err)
	}
	if why != "" {
		return nil, "", why, nil
	}
	return check, worker, "", nil
}

func (r *outbox) retroHolds(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue, agent claim.Token) (bool, error) {
	retro, err := r.runRetro(ctx, row.Issue, payload.RetroRun)
	if err != nil {
		return false, err
	}
	var why string
	switch {
	case retro == nil:
		why = "the issue has no record of the run"
	case !record.RetroTaskHolds(issue, payload.RetroRun):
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

func (r *outbox) retroBound(ctx context.Context, row record.OutboxRow, payload record.RetroBound) error {
	retro, err := r.runRetro(ctx, row.Issue, payload.Generation)
	if err != nil {
		return err
	}
	if retro == nil || !retro.Open() {
		r.log.Info("retro bound finishes without acting: the retro of no phase of the run is not open", "row", row.ID, "issue", row.Issue,
			"run", payload.Generation)
		return nil
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("retro-bound:%s:%d", row.Issue, payload.Generation),
		intake.RetroBoundEnded{Issue: row.Issue, Generation: payload.Generation}, r.handlers...); err != nil {
		return fmt.Errorf("end the retro of no phase of %s run %d at its bound: %w", row.Issue, payload.Generation, err)
	}
	return nil
}

func (r *outbox) runRetro(ctx context.Context, issue string, run uint64) (*record.RunRetro, error) {
	var retro *record.RunRetro
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		retro, err = r.records.RunRetro(ctx, tx, issue, run)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the record of run %d of %s: %w", run, issue, err)
	}
	return retro, nil
}

func (r *outbox) checkLookHeld(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, check record.ProductionCheck,
	holds supervise.SuspendSource) error {
	r.log.Info("production check start finishes without acting", "row", row.ID, "issue", row.Issue, "look", payload.CheckLook,
		"why", fmt.Sprintf("the %s suspended the check's role; the look ends", holds))
	return r.endUnreportedCheckLook(ctx, row, check, string(holds)+" hold", false)
}

func (r *outbox) checkLookStartError(ctx context.Context, row record.OutboxRow, issue record.Issue, check *record.ProductionCheck, err error) error {
	if check == nil || record.InWorkflow(issue) ||
		!errors.Is(err, treelifecycle.ErrLifecycleAbsent) && !errors.Is(err, treelifecycle.ErrLifecycleClosed) {
		return err
	}
	cause := fmt.Sprintf("Legion cannot start %s because the issue's tree has no open lifecycle.", check.Role)
	return r.endUnreportedCheckLook(ctx, row, *check, cause, true)
}

func (r *outbox) endUnreportedCheckLook(ctx context.Context, row record.OutboxRow, check record.ProductionCheck, cause string, startHeld bool) error {
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("check-look-hold:%s:%s:%d", row.Issue, check.ID(), check.Looks),
		intake.CheckLookEnded{Issue: row.Issue, Look: check.Looks, Cause: cause, OpenedAt: check.OpenedAt, StartHeld: startHeld}, r.handlers...); err != nil {
		return fmt.Errorf("end look %d of %s's production check (%s): %w", check.Looks, row.Issue, cause, err)
	}
	return nil
}

func (r *outbox) checkLook(ctx context.Context, row record.OutboxRow, payload record.CheckLook) error {
	check, err := r.productionCheck(ctx, row.Issue, payload.OpenedAt)
	if err != nil {
		return err
	}
	var why string
	switch {
	case check == nil:
		why = "the row names no recorded production check"
	case !check.Open():
		why = fmt.Sprintf("the check closed as %s", check.Outcome)
	}
	if why != "" {
		r.log.Info("outbox check look bound finished without acting", "row", row.ID, "issue", row.Issue, "look", payload.Look, "why", why)
		return nil
	}
	if err := r.lookBoundAfterPause(ctx, row, payload.Look, *check); err != nil {
		return err
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("check-look:%s:%s:%d", row.Issue, check.ID(), payload.Look),
		intake.CheckLookEnded{Issue: row.Issue, Look: payload.Look, Cause: "look bound", OpenedAt: check.OpenedAt}, r.handlers...); err != nil {
		return fmt.Errorf("end look %d of %s's production check at its bound: %w", payload.Look, row.Issue, err)
	}
	return nil
}

func (r *outbox) lookBoundAfterPause(ctx context.Context, row record.OutboxRow, look int, check record.ProductionCheck) error {
	if !check.LookOpen || check.Looks != look || check.LookWakeAt == nil {
		return nil
	}
	var latest store.Pause
	var held *record.RoleClaim
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		latest, found, err = store.OpenOrLastPauseTx(ctx, tx, r.dispatchProject)
		if err != nil || !found || !latest.Ended() || !check.LookWakeAt.Before(latest.EndedAt) {
			latest = store.Pause{}
			return err
		}
		token, err := record.CheckWorker(ctx, r.records, tx, row.Issue, r.dispatchProject, check)
		if err != nil || token == "" {
			return err
		}
		claims, err := r.records.RoleClaims(ctx, tx, []claim.Token{token})
		held = claims[token]
		return err
	}); err != nil {
		return fmt.Errorf("read the latest pause of %s and the role of %s's production check: %w", r.dispatchProject, row.Issue, err)
	}
	if latest.ID == 0 {
		return nil
	}
	from, now := latest.EndedAt, r.now().UTC()
	if held != nil {
		if held.LastReady.After(from) {
			from = held.LastReady
		}
		comingUp := !supervise.SaidReady(held.State) && !supervise.IsGone(held.State)
		if comingUp && now.After(from) {
			from = now
		}
	}
	due := from.Add(workflow.CheckLookBound)
	if !now.Before(due) {
		return nil
	}
	return wait.Until(due, fmt.Sprintf("look %d of %s's production check began before pause %d ended at %s, so its bound is counted from %s, when its %s could take a turn again",
		look, row.Issue, latest.ID, latest.EndedAt.UTC().Format(time.RFC3339), from.UTC().Format(time.RFC3339), check.Role))
}

func (r *outbox) checkWake(ctx context.Context, row record.OutboxRow, payload record.CheckWakeDue) error {
	if payload.RecheckHold {
		start, err := r.checkHoldCleared(ctx, row.Issue, payload)
		if err != nil || !start {
			return err
		}
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("check-wake:%s:%d", row.Issue, row.ID),
		intake.CheckWakeOf(row.Issue, payload), r.handlers...); err != nil {
		return fmt.Errorf("wake %s's production check at look %d: %w", row.Issue, payload.Look, err)
	}
	return nil
}

func (r *outbox) checkHoldCleared(ctx context.Context, key string, payload record.CheckWakeDue) (bool, error) {
	if r.supervisor == nil {
		return false, errors.New("cannot recheck the production check without a claim supervisor")
	}
	now := r.now().UTC()
	var check *record.ProductionCheck
	var issue *record.Issue
	var worker claim.Token
	var blocked bool
	_, checksPods := r.supervisor.deps.Runtime.(runtime.IssuePodRoles)
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		check, err = r.records.ProductionCheckAt(ctx, tx, key, payload.OpenedAt)
		if err != nil || !check.CanRecheckHold(payload.Look, now) {
			return err
		}
		issue, err = r.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		if record.RunsAgain(*issue) && !check.Reassesses(*issue) {
			blocked = true
			return nil
		}
		life, found, err := r.records.TreeLifecycle(ctx, tx, r.project, issue.Tree)
		if err != nil {
			return err
		}
		blocked = !found || life.CleanupStarted
		if !blocked && checksPods {
			worker, err = record.CheckWorker(ctx, r.records, tx, key, issue.Project, *check)
		}
		return err
	}); err != nil {
		return false, fmt.Errorf("recheck the start hold of %s's production check: %w", key, err)
	}
	if issue == nil {
		return false, nil
	}
	if !blocked && checksPods {
		_, slot, err := claim.ResolveSlot(r.project, key, check.Role, worker)
		if err != nil {
			return false, err
		}
		pod, made, err := r.missingStartPodRole(ctx, *issue, slot, check.Role)
		if err != nil {
			return false, err
		}
		if made != "" {
			w, err := r.readPodStartWait(ctx, key, check.Role, pod)
			if err != nil {
				return false, err
			}
			blocked = w.holdsCheck(!record.InWorkflow(*issue))
		}
	}
	if !blocked {
		return true, nil
	}
	next := now.Add(workflow.CheckLookBound)
	if !next.Before(check.BoundAt) {
		return false, nil
	}
	return false, wait.Until(next, "the production check's recorded role still cannot start")
}

func (r *outbox) checkBound(ctx context.Context, row record.OutboxRow, payload record.CheckBound) error {
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("check-bound:%s:%d", row.Issue, row.ID),
		intake.CheckBound{Issue: row.Issue, OpenedAt: payload.OpenedAt}, r.handlers...); err != nil {
		return fmt.Errorf("apply the bound of %s's production check: %w", row.Issue, err)
	}
	return nil
}

func (r *outbox) productionCheck(ctx context.Context, issue string, openedAt time.Time) (*record.ProductionCheck, error) {
	var check *record.ProductionCheck
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		check, err = r.records.ProductionCheckAt(ctx, tx, issue, openedAt)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the production check of %s: %w", issue, err)
	}
	return check, nil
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
		stands, err := stepStandsIn(ctx, tx, r.records, key, issue.Generation, held.Token, phase.Merging)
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

func (r *outbox) issueBranch(ctx context.Context, row record.OutboxRow, payload record.IssueBranch) error {
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if payload.Generation != issue.Generation {
		r.log.Info("outbox issue branch serves an earlier generation; finished without acting", "row", row.ID, "issue", issue.Key,
			"generation", payload.Generation, "current", issue.Generation)
		return nil
	}
	root, err := r.root(ctx, issue)
	if err != nil {
		return err
	}
	if root != nil && root.Lingers() {
		r.log.Info("outbox issue branch of a member of a lingering tree; finished without acting", "row", row.ID, "issue", issue.Key, "tree", issue.Tree)
		return nil
	}
	if !record.OnNextChange(issue) {
		merged, err := r.recordedOwnMerge(ctx, issue.Key)
		if err != nil {
			return err
		}
		if merged != nil {
			r.log.Info("outbox issue branch of a run whose own pull request merged; finished without acting", "row", row.ID, "issue", issue.Key,
				"generation", payload.Generation, "pullRequest", merged.Number, "head", merged.HeadSHA)
			return nil
		}
	}
	if payload.From != nil {
		return r.startBranchAtBase(ctx, row, issue, *payload.From)
	}
	if err := r.createBranch(ctx, issue); err != nil {
		return fmt.Errorf("create the branch of %s, which its roles' starts wait for: %w", issue.Key, err)
	}
	return r.branchWritten(ctx, issue.Key)
}

func (r *outbox) recordedOwnMerge(ctx context.Context, key string) (*record.PullRequest, error) {
	var pr *record.PullRequest
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, err = r.records.PullRequestRowOnBranch(ctx, tx, key, claim.IssueBranch(key))
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the pull request of %s before its branch is made: %w", key, err)
	}
	if !record.IssueMerged(pr) {
		return nil, nil
	}
	return pr, nil
}

func (r *outbox) branchWritten(ctx context.Context, issue string) error {
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.ClearBranchRefusals(ctx, tx, issue)
	}); err != nil {
		return fmt.Errorf("the branch of %s was written, and its refusals were not cleared: %w", issue, err)
	}
	return nil
}

func (r *outbox) createBranch(ctx context.Context, issue record.Issue) error {
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err := r.branchClient(ctx, issue)
	if err != nil {
		return err
	}
	return ghbranch.Create(ctx, github, repo, workspace.Bookmark(issue.Key), issue.DefaultBranch, r.privateNameRules)
}

func (r *outbox) startBranchAtBase(ctx context.Context, row record.OutboxRow, issue record.Issue, from record.BranchFrom) error {
	base := from.Base
	if base == "" {
		base = issue.DefaultBranch
	}
	moving, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err := r.branchClient(moving, issue)
	if err != nil {
		return err
	}
	graphql := githubrest.Client{Token: github.Token, API: githubrest.GraphQLEndpoint(r.githubAPI)}
	result, err := ghbranch.Reset(moving, github, graphql, repo, workspace.Bookmark(issue.Key), base, issue.DefaultBranch, from.MergedHead, r.privateNameRules)
	if err != nil {
		return fmt.Errorf("move the branch of %s to %s for its next change, which its roles' starts wait for: %w", issue.Key, base, err)
	}
	r.log.Info("outbox issue branch of a next change", "row", row.ID, "issue", issue.Key, "outcome", string(result.Outcome),
		"base", result.Base, "head", result.Head, "tip", result.Tip, "mergedHead", from.MergedHead)
	switch result.Outcome {
	case ghbranch.Moved, ghbranch.Made:
		return r.branchWritten(ctx, issue.Key)
	case ghbranch.Stands:
		return nil
	case ghbranch.Left:
		notice, err := record.NewOutboxRow(issue.Key, branchLeftNotice(issue.Key, from, result), r.now().UTC())
		if err != nil {
			return err
		}
		return store.TransactWith(ctx, r.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
			fresh, err := r.records.MarkProcessed(ctx, tx, branchLeftSource, fmt.Sprintf("%s:%d", issue.Key, issue.Generation))
			if err != nil || !fresh {
				return err
			}
			return r.records.Enqueue(ctx, tx, notice)
		})
	}
	return fmt.Errorf("move the branch of %s to %s for its next change: the move answered the outcome %q, which the row does not handle",
		issue.Key, result.Base, result.Outcome)
}

const branchLeftSource = "branch-left"

func (r *outbox) startMergedHead(ctx context.Context, issue record.Issue, at record.StartAt) (string, error) {
	if at.MergedHead != "" {
		return at.MergedHead, nil
	}
	if issue.NextChangeStart.Head != "" {
		return issue.NextChangeStart.Head, nil
	}
	head, err := r.mergedHeadFromGitHub(ctx, issue)
	if err != nil || head == "" {
		return head, err
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.FillNextChangeStartHead(ctx, tx, issue.Key, issue.NextChangeStart.Number, head)
		return err
	}); err != nil {
		return "", fmt.Errorf("the start of %s's next change: %w", issue.Key, err)
	}
	return head, nil
}

func (r *outbox) mergedHeadFromGitHub(ctx context.Context, issue record.Issue) (string, error) {
	number := issue.NextChangeStart.Number
	if number == 0 {
		return "", nil
	}
	pull, _, err := r.pullRequestOnGitHub(ctx, issue, number)
	if err != nil {
		return "", fmt.Errorf("read the merged head of %s's pull request #%d for its next change's start: %w", issue.Key, number, err)
	}
	return pull.Head.SHA, nil
}

func (r *outbox) pullRequestOnGitHub(ctx context.Context, issue record.Issue, number int) (githubPullRequest, ghrepo.Repository, error) {
	recorded, err := issue.Repository()
	if err != nil {
		return githubPullRequest{}, ghrepo.Repository{}, err
	}
	return r.pullRequestOnGitHubIn(ctx, recorded, number)
}

func (r *outbox) pullRequestOnGitHubIn(ctx context.Context, recorded ghrepo.Repository, number int) (githubPullRequest, ghrepo.Repository, error) {
	if r.tokens == nil {
		return githubPullRequest{}, ghrepo.Repository{}, errors.New("the outbox has no GitHub App token manager")
	}
	reading, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	repo := r.repositories.serving(recorded)
	github, err := implementClient(reading, r.tokens, r.githubAPI, repo)
	if err != nil {
		return githubPullRequest{}, ghrepo.Repository{}, fmt.Errorf("mint the implement App token for %s: %w", repo, err)
	}
	var pull githubPullRequest
	if err := github.Get(reading, fmt.Sprintf("/pulls/%d", number), &pull); err != nil {
		return githubPullRequest{}, ghrepo.Repository{}, err
	}
	return pull, repo, nil
}

func (r *outbox) noStartMergedHead(ctx context.Context, issue record.Issue, payload record.SuperviseRequest, branch string) error {
	row, err := record.NewOutboxRow(issue.Key, noStartMergedHeadNotice(issue, payload, branch), r.now().UTC())
	if err != nil {
		return err
	}
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := r.records.MarkProcessed(ctx, tx, noStartMergedHeadSource, noStartMergedHeadKey(issue, payload))
		if err != nil || !fresh {
			return err
		}
		return r.records.Enqueue(ctx, tx, row)
	}); err != nil {
		return fmt.Errorf("queue the notice that %s's next change starts no role at %s for want of a merged head: %w", issue.Key, branch, err)
	}
	return nil
}

func mergedHeadWait(issue record.Issue, payload record.SuperviseRequest, branch string) error {
	return wait.Routine(wait.Errorf("the start of %s's %s at %s for its next change waits for the head of the merge the change's branch starts from, which neither the record nor GitHub names",
		issue.Key, payload.Role, branch))
}

const noStartMergedHeadSource = "start-no-merged-head"

func noStartMergedHeadKey(issue record.Issue, payload record.SuperviseRequest) string {
	return fmt.Sprintf("%s:%d", issue.Key, payload.Generation)
}

func noStartMergedHeadNotice(issue record.Issue, payload record.SuperviseRequest, branch string) record.Notice {
	return record.Notice{Kind: "next-change-workspace", Role: claim.RoleArchitect, Phase: payload.Phase,
		Reason: fmt.Sprintf("Legion starts no role of the next change of %s at %s: it knows no head of the merge the change's branch starts from, from the record or from GitHub. Each role's start waits, and runs at %s once that head is recorded on the issue or read from GitHub.", issue.Key, branch, branch)}
}

func branchLeftNotice(issue string, from record.BranchFrom, result ghbranch.Result) record.Notice {
	branch := workspace.Bookmark(issue)
	why := fmt.Sprintf("Its tip is neither the merged head %s nor a commit that head holds, and does not hold the head %s of %s, so Legion did not move it.",
		from.MergedHead, result.Head, result.Base)
	if from.MergedHead == "" {
		why = fmt.Sprintf("Legion does not know the head of the merge the next change's branch starts from. The tip does not hold the head %s of %s, so Legion did not move it.",
			result.Head, result.Base)
	}
	return record.Notice{Kind: "next-change-workspace", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("Legion left branch %s where it stands, at %s. %s",
			branch, result.Tip, why)}
}

func branchRefusedNotice(refusal record.BranchRefusal) record.Notice {
	branch := workspace.Bookmark(refusal.Issue)
	wrote := fmt.Sprintf("Legion could not create branch %s on GitHub, and this create is not retried.", branch)
	start := "The issue's next branch row — its first phase's start or a re-admission — tries the create again, and until one passes a role's first push must create the branch."
	if refusal.Write == record.BranchWriteMove {
		wrote = fmt.Sprintf("Legion could not move branch %s to the head of its base for the next change of %s, and this move is not retried.",
			branch, refusal.Issue)
		start = "The next change starts on the branch as it stands."
	}
	return record.Notice{Kind: record.BranchRefusedNotice, Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("%s The refusal is %s. The error of the write, in quotes, is: %s. %s Ask a person to fix the refusal.",
			wrote, refusal.Kind, strconv.Quote(refusal.Reason), start)}
}

func (r *outbox) removeWorkspace(ctx context.Context, row record.OutboxRow, payload record.WorkspaceRemove) error {
	if r.supervisor == nil {
		return errors.New("workspace removal has no claim supervisor")
	}
	if r.podsProvision() {
		return nil
	}
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if payload.Tree != "" && payload.Tree != issue.Tree {
		r.log.Info("outbox workspace removal of a tree the issue left; finished without acting", "row", row.ID, "issue", issue.Key,
			"tree", payload.Tree, "current", issue.Tree, "linger", payload.Linger)
		return nil
	}
	root, err := r.root(ctx, issue)
	if err != nil {
		return err
	}
	if root == nil || !root.LingersAt(payload.Linger) {
		r.log.Info("outbox workspace removal of a linger that has ended; finished without acting", "row", row.ID, "issue", issue.Key,
			"tree", issue.Tree, "linger", payload.Linger)
		return nil
	}
	for _, machine := range r.claimsOfIssue(row.Issue) {
		if held := machine.Claim(); held.State != supervise.StateRetired {
			return wait.Errorf("workspace removal of %s waits for the tree's close to retire claim %s (%s)", row.Issue, held.Token, held.State)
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
