package supervise

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	worksession "github.com/sjawhar/legion/daemon/internal/core/workflow/session"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

type ClaimState string

const (
	StateQueued        ClaimState = "queued"
	StateLaunching     ClaimState = "launching"
	StateShimConnected ClaimState = "shim_connected"
	StateRegistered    ClaimState = "registered"
	StateReady         ClaimState = "ready"
	StateWorking       ClaimState = "working"
	StateIdle          ClaimState = "idle"
	StateFailed        ClaimState = "failed"
	StateExhausted     ClaimState = "exhausted"
)

var allStates = []ClaimState{
	StateQueued, StateLaunching, StateShimConnected, StateRegistered, StateReady,
	StateWorking, StateIdle, StateFailed, StateExhausted,
}

func States() []ClaimState {
	return slices.Clone(allStates)
}

type SessionLoss string

const (
	SessionLossGone                   SessionLoss = "gone"
	SessionLossNotResumedByID         SessionLoss = "not-resumed-by-id"
	SessionLossProfileChanged         SessionLoss = "profile-changed"
	SessionLossTaskModelChanged       SessionLoss = "task-model-changed"
	SessionLossResumeDirectoryUnknown SessionLoss = "resume-directory-unknown"

	SessionLossBackendChanged    = SessionLoss(worksession.BackendChanged)
	SessionLossClaudeRoleChanged = SessionLoss(worksession.ClaudeRoleChanged)
)

type Claim struct {
	Token                  claim.Token
	Project                string
	Tree                   string
	Issue                  string
	Role                   claim.Role
	Generation             uint64
	OwnerRevision          string `json:"-"`
	NativeTaskStartBinding string `json:"-"`
	OperatorTree           bool
	WakePlace              *wakepace.SavedPlace `json:"-"`
	Session                string
	SessionFile            string
	AnsweredModel          string           `json:"-"`
	TaskModelAnswer        *TaskModelAnswer `json:"-"`
	CompletedPhase         PhaseCompletion
	WorkRevision           WorkRevision
	WorkRevisionOp         string
	WorkAdvance            WorkAdvance
	CompletionWrite        PhaseCompletion
	ClearedAtEpoch         uint64 `json:"-"`
	SessionAgent           plan.AgentID
	Abandoned              AbandonedSession
	SessionRun             SessionRun
	Handoff                *runtime.HarnessHandoff `json:"-"`
	BoundHarness           *runtime.HarnessHandoff `json:"-"`
	EndedWork              EndedWork
	EndKeptTask            bool
	EndCause               EndCause
	ProjectReleaseStopped  bool
	BootRelaunchOwed       bool `json:"-"`
	BootRelaunchCancelled  bool `json:"-"`
	ServingGeneration      uint64
	GivenEntry             int64
	ServedEntry            int64
	RoleEntries            RoleEntries
	Handshake              EntryHandshake
	ServingCheckLook       CheckLook
	ServingRetroRun        RetroRun
	LastStartRow           int64
	StoppedStartRow        int64
	Start                  StartWork
	DeliveredRows          []int64
	Locator                *runtime.Locator
	WorkingRepository      *ghrepo.Repository
	Enrollment             *Enrollment
	// Only an explicit retirement can replace an attached enrollment in this generation.
	RetiringEnrollment           *Enrollment `json:"-"`
	PodSessionRegistered         string
	PendingEnrollment            *EnrollmentReceipt `json:"-"`
	EnrollmentCompensating       bool               `json:"-"`
	State                        ClaimState
	Over                         bool `json:"-"`
	Budgets                      Budgets
	LaunchFailureTimes           []time.Time
	ArchitectExitStreak          int               `json:"-"`
	ArchitectExitStep            ArchitectExitStep `json:"-"`
	Readmissions                 Readmissions
	Failure                      string
	PodEnd                       string
	FailureCause                 FailureCause
	FailedAt                     time.Time
	LeakCheckCause               string
	PendingCause                 FailureCause
	Pending                      *Delivery
	LastTurnStart                time.Time
	LastTurnEnd                  time.Time
	TurnOutcomes                 []TurnOutcome
	LastDeathCause               string
	LastDeathAt                  time.Time
	LastStartFailure             string
	LastStartFailureAt           time.Time
	LastReady                    time.Time
	BootTokenHash                []byte
	CapabilityHash               []byte
	TerminalCapabilityHash       []byte `json:"-"`
	TerminalCapabilityGeneration uint64 `json:"-"`
	UncertainStreak              int
	SessionLost                  SessionLoss
	Compacting                   bool
	ProcessGone                  bool
	DeathCharged                 bool
	ProcessEnded                 EndedProcess
	StartOwedSince               time.Time
	StartOwedGeneration          uint64
	PodReplacement               PodReplacementHold `json:"-"`
	MessageMarkAt                time.Time
	SignOffMarkRow               int64
	SignOffMarkAt                time.Time
	SignOffMarkEntry             int64
	AwaitsPod                    *runtime.Locator
	AwaitsPodSince               time.Time
	RegisteredPods               RegisteredPods
	PluginContract               int
	PluginRelaunchFor            int
	AgentResumeGeneration        uint64
	ReviewLaunchHead             string
	ReviewLaunchGeneration       uint64
	LaunchProfile                string
	UpdateRound                  string
	UpdateReasons                string
	UpdateRepository             ghrepo.Repository
	UpdateOpenedAt               *time.Time
	UpdateTaskedAt               *time.Time
	UpdateSignalledAt            *time.Time
	UpdateHead                   string
	UpdateToldAt                 *time.Time
	UpdateLeftRound              string
	ProviderErrorRun             int
	Step                         StepRecord
	ActivityAt                   time.Time
	ActivityBackground           bool
	ActivityBackgroundSince      time.Time
	ActivityKinds                []string
	ActivityNextReminderAt       time.Time
}

type EntryHandshake struct {
	Entry       int64
	Generation  uint64
	QueuedAt    time.Time
	ConfirmedAt time.Time
}

func (h EntryHandshake) queued(entry int64, generation uint64, at time.Time) EntryHandshake {
	if h.Entry == entry && h.Generation == generation {
		return h
	}
	return EntryHandshake{Entry: entry, Generation: generation, QueuedAt: at}
}

func (h EntryHandshake) confirmed(d Delivery) EntryHandshake {
	if d.Entry == 0 || d.Role != "" || d.Entry != h.Entry || d.Generation != h.Generation ||
		d.ConfirmedAt.IsZero() || !h.ConfirmedAt.IsZero() {
		return h
	}
	h.ConfirmedAt = d.ConfirmedAt
	return h
}

func (h EntryHandshake) unconfirmed(d Delivery) (EntryHandshake, bool) {
	if d.Entry == 0 || d.Role != "" || d.Entry != h.Entry || d.Generation != h.Generation ||
		d.ConfirmedAt.IsZero() || !d.ConfirmedAt.Equal(h.ConfirmedAt) {
		return h, false
	}
	h.ConfirmedAt = time.Time{}
	return h, true
}

type StepRecord struct {
	At            time.Time
	TurnStartedAt time.Time
	Tool          string
	CallID        string
	ArgsBytes     int
	ArgsHash      string
	StartedAt     time.Time
	EndedAt       time.Time
}

func (s StepRecord) LastStep() time.Time {
	if s.At.Before(s.TurnStartedAt) {
		return s.TurnStartedAt
	}
	return s.At
}

const (
	PodRoundPrefix    = "pod:"
	PluginRoundPrefix = "plugin:"
)

func PodRound(pod string) string { return PodRoundPrefix + pod }

func (c Claim) InPodRound() bool { return IsPodRound(c.UpdateRound) }

func (c Claim) InPluginRound() bool { return IsPluginRound(c.UpdateRound) }

func IsPodRound(round string) bool { return strings.HasPrefix(round, PodRoundPrefix) }

func IsPluginRound(round string) bool { return strings.HasPrefix(round, PluginRoundPrefix) }

func (c Claim) LeftPodRound(round string) bool {
	return IsPodRound(round) && c.UpdateRound == round && c.UpdateLeftRound == round
}

// InOpenPodRound says that this claim is in an open update round, which replaces its pod, and that
// the daemon has not started it again in another pod since.
func (c Claim) InOpenPodRound() bool { return c.InPodRound() && !c.LeftPodRound(c.UpdateRound) }

func (c Claim) HoldsSession(session string) bool { return c.Session == storetext.Text(session) }

func (c Claim) Slot() claim.Agent {
	if slot, ok := c.Token.Slot(); ok {
		return slot
	}
	return claim.Agent(c.Role)
}

func OpenTurnOf(lastTurnStart, lastTurnEnd time.Time) (start time.Time, open bool) {
	return lastTurnStart, lastTurnStart.After(lastTurnEnd)
}

func (c Claim) OpenTurn() (start time.Time, open bool) {
	return OpenTurnOf(c.LastTurnStart, c.LastTurnEnd)
}

type EndedProcess struct {
	At            time.Time
	ObservedAt    time.Time `json:"-"`
	Generation    uint64
	Incarnation   string
	TurnStart     time.Time
	TurnClosedAt  time.Time
	TurnEndBefore time.Time
}

func (c Claim) ProcessEndedAt() time.Time {
	if c.Locator == nil || c.ProcessEnded.Generation != c.Generation || c.ProcessEnded.Incarnation != c.Locator.Incarnation {
		return time.Time{}
	}
	return c.ProcessEnded.At
}

func (c Claim) OwedStartSince() time.Time {
	if IsGone(c.State) || c.StartOwedGeneration != c.Generation {
		return time.Time{}
	}
	return c.StartOwedSince
}

func (c Claim) MessageMarked() bool {
	return !c.MessageMarkAt.IsZero() && c.MessageMarkAt.After(c.LastTurnStart)
}

func (c Claim) SignOffMarked() bool {
	return c.SignOffMarkRow != 0 && !c.SignOffMarkAt.IsZero() && c.SignOffMarkRow == c.LastStartRow &&
		c.SignOffMarkAt.After(c.LastReady) && c.SignOffMarkAt.After(c.LastTurnStart)
}

func (c *Claim) endSignOffMark() {
	c.SignOffMarkAt = time.Time{}
}

func (m *Machine) EndSignOffMark(ctx context.Context, row int64) error {
	m.mu.Lock()
	defer m.unlock()
	if err := m.rereadWait(); err != nil {
		return err
	}
	if row == 0 || m.claim.SignOffMarkRow != row || m.claim.SignOffMarkAt.IsZero() {
		return nil
	}
	m.claim.endSignOffMark()
	return m.persist(ctx)
}

func (c Claim) PassedOverByRound() bool {
	return c.State == StateQueued && c.Launched()
}

func (c Claim) ProjectReleased() bool {
	return c.State == StateQueued && c.ProjectReleaseStopped
}

type ClaimView struct {
	Claim
	Stopping    bool
	WakeWaiting *WakeWaiting
}

func (c Claim) treeRoot() bool { return claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) }

type Event interface{ isEvent() }

type Store interface {
	AdmitClaim(ctx context.Context, c Claim) (Claim, error)
	CheckLaunch(ctx context.Context, c Claim) error
	PutClaim(ctx context.Context, c Claim) (bool, error)
	PutDelivery(ctx context.Context, token claim.Token, d Delivery) error
	PutClaimAndDelivery(ctx context.Context, c Claim, d Delivery) (bool, error)
	RetireDelivery(ctx context.Context, c Claim, deliveryID string) (bool, error)
	MarkDeliveryRan(ctx context.Context, token claim.Token, deliveryID string) error
	PutClaimStep(ctx context.Context, token claim.Token, step StepRecord) (bool, error)
	HoldPodReplacement(ctx context.Context, token claim.Token, round string, opened time.Time, hold PodReplacementHold) (bool, error)
	ReleasePodReplacement(ctx context.Context, token claim.Token, hold PodReplacementHold) error
	HoldSessions(ctx context.Context, project string, token claim.Token, holds []Hold) ([]claim.Token, error)
	ClaimHolds(ctx context.Context, project string, token claim.Token) ([]Hold, error)
	ReleaseHolds(ctx context.Context, c Claim, holds []Hold) ([]Hold, bool, error)
	ReadClaim(ctx context.Context, token claim.Token) (Claim, bool, error)
	HighestRoleEpoch(ctx context.Context, role string) (uint64, error)
	TellAnsweredFailures(ctx context.Context, token claim.Token, d Delivery, tell func(context.Context) error) (bool, error)
}

const LaunchCaller = "launch"

type Specs interface {
	SpawnSpec(ctx context.Context, c Claim) (runtime.SpawnSpec, error)
}

type Clock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) Cancel
	At(at time.Time, f func()) Cancel
	Sleep(ctx context.Context, d time.Duration) error
}

type KindClock interface {
	AfterFuncKind(kind TimerKind, d time.Duration, f func()) Cancel
	AtKind(kind TimerKind, at time.Time, f func()) Cancel
}

type Cancel interface{ Stop() bool }

type RealClock struct{}

func (RealClock) Now() time.Time { return time.Now() }

func (RealClock) AfterFunc(d time.Duration, f func()) Cancel { return time.AfterFunc(d, f) }

func (RealClock) At(at time.Time, f func()) Cancel { return time.AfterFunc(time.Until(at), f) }

func (RealClock) Sleep(ctx context.Context, d time.Duration) error { return backoff.Sleep(ctx, d) }

type Timeouts struct {
	Boot                  time.Duration
	RegistrationIntervals int
	RPC                   time.Duration
	Probe                 time.Duration
	Stop                  time.Duration
	LaunchBackoff         time.Duration
	ClaimWrite            time.Duration
}

const PendingTaskHold = "the claim's pending task"

type Deps struct {
	Runtime                 runtime.Runtime
	Conns                   runtime.Conns
	SocketPermit            func(claim.Token) *runtime.HelloPermit
	WithSocketClaim         func(context.Context, claim.Token, func(Claim) error) error
	Store                   Store
	CheckProcessStart       func(context.Context, Claim) error
	OrderProcessStart       runtime.OrderProcessStart
	AllowHarnessBoot        func(claim.Token, uint64, []byte, runtime.HarnessBoot) func()
	Specs                   Specs
	AgentRun                func(claim.Token, uint64) bool
	TaskByCommand           func(Claim) bool
	Clock                   Clock
	Log                     *slog.Logger
	Limits                  Limits
	Timeouts                Timeouts
	WorkerEvent             func(context.Context, workerevent.Event) error
	WorkerEventsWith        func(context.Context, []workerevent.Event, func(context.Context) error) error
	WorkerPrompt            func(context.Context, workerevent.Event, Delivery, string) error
	WorkerRelease           string
	ControllerSessionMaxAge time.Duration
	WakePace                WakePace
	RefreshGate             RefreshAdmitter
	PodStarts               *PodStarts
	PhaseRole               func(ctx context.Context, issue string) (claim.Role, error)
	WaitsOnChildren         func(ctx context.Context, c Claim) (bool, error)
	ExitAwaits              func(ctx context.Context, c Claim) (bool, error)
	Secrets                 Enroller
	// A nil callback stages the receipt. A non-nil callback settles it
	// against the locked claim and is called only for an uncommitted ID.
	EnrollmentReceipt    func(context.Context, EnrollmentReceipt, func(context.Context, string) error) error
	Registrar            Registrar
	Registered           func(ctx context.Context, c Claim)
	TaskWorkerKeyReady   func(claim.Token)
	RoleCommits          plan.RoleCommits
	DeliveryWaits        func(c Claim, reviews bool, source string) error
	DeliveryHoldEnds     func(c Claim, source string)
	CommentReviews       bool
	FirstMessageKeepEnds func(ctx context.Context, c Claim) (time.Time, error)
	StepStands           func(ctx context.Context, c Claim, d Delivery) (bool, error)
	WaitHolds            func(ctx context.Context, c Claim, d Delivery) (bool, error)
	WaitTaskCurrent      func(ctx context.Context, c Claim, id string) (bool, error)
	LookHolds            func(ctx context.Context, issue string, role claim.Role, look CheckLook, lookID string) (bool, error)
	RetroWakeHolds       func(ctx context.Context, issue string) (bool, error)
	RetroAfterCloseHolds func(ctx context.Context, c Claim, d Delivery) (bool, error)
	RootHears            func(ctx context.Context, c Claim, d Delivery) (bool, error)
	RootTask             func(ctx context.Context, c Claim, d Delivery) (task string, kept, news []byte, err error)
	DesignNews           func(ctx context.Context, c Claim, d Delivery) (task string, news []byte, err error)
	TaskText             func(ctx context.Context, c Claim, d Delivery) (task string, news []byte, err error)
	ReportTaskText       func(context.Context, Claim, Delivery) string
	TaskClaim            func(context.Context, claim.Token) (bool, error)
	TaskProcessHeld      func(context.Context, Claim) (bool, error)
	TaskSessionOwed      func(context.Context, Delivery) (bool, error)
	// TaskStartDue asks the daemon's task roster to run the claim's task launch again: the wake pacing held
	// the claim's task process start (ErrTaskStartPaced) and its turn has come, or the pod update round that the
	// start waited for has ended. It runs on the machine, so it must not wait for the roster's pass. The daemon
	// calls passed once that pass has ended, whatever it started. Nil leaves task process starts unpaced.
	TaskStartDue func(c Claim, passed func())
	// PodRoundWanted asks the daemon to decide the update round of the issue's pod now rather than at its next
	// sweep: a start of the claim waits for that round, the round opened on the claim, or the claim answered it.
	// It runs after the write of that ask lands and the machine's lock is free. Nil leaves rounds to the sweep.
	PodRoundWanted          func(issue string)
	RetireBoundReports      func(context.Context, Claim) (ReportRetirement, error)
	ReadReportRetryStart    func(context.Context, Claim) (StartWork, error)
	WorkingCopy             func(ctx context.Context, c Claim, d Delivery) (task string, news []byte, err error)
	TreeClosable            func(ctx context.Context, c Claim) (bool, error)
	ClaimActivity           func(ctx context.Context, token claim.Token, generation uint64) (ActivityReport, bool, error)
	PluginContract          int
	PluginRelaunchable      bool
	NoPluginInstall         func(c Claim) bool
	RefreshHeld             func(ctx context.Context, c Claim, contract int, since time.Time) error
	ProjectReleaseHolds     func() bool
	PodRoundYields          func(issue string) bool
	PaneDataDirs            func(c Claim) []string
	TaskConfirmed           func(c Claim)
	RecordStartFailure      func(context.Context, claim.Token, StartObligation, uint64, string) (bool, error)
	LaunchStarted           func(c Claim) bool
	SessionLost             func(c Claim, cause SessionLoss, detail string)
	SessionStoreFault       func(c Claim, detail string)
	SessionGone             func(session string)
	RoleHolder              func(ctx context.Context, role string) (notify.Holder, error)
	ProviderErrorRunReached func(c Claim, reason string)
	// RoleFailed takes each failed start and each lost process of the claim's launches once the claim's write
	// that counted it is made, for the issue's record in Dispatch. It runs on the machine, so it must not wait
	// for Dispatch. Nil records nothing.
	RoleFailed           func(RoleFailure)
	PromptAnswersReached func(ctx context.Context, c Claim, reason string) (bool, error)
	ClaimWriteRefused    func(WriteRefusal)
	Paused               func() (int64, bool)
	PausedController     func() (int64, bool)
	PauseStands          func(ctx context.Context, pause int64) error
	PauseLaunchOwed      func(ctx context.Context, c Claim, pause int64, write func(context.Context) error) error
	Worker               func(context.Context) context.Context
	BoundWrite           func(ctx context.Context, acquire, write time.Duration) (context.Context, context.CancelFunc)
	BeforeStartCut       func(ctx context.Context, request RequestEnd)
	BeforeProcessStart   func(ctx context.Context, c Claim)
	// StopRow takes an outbox row id of its own when a person or the controller stops a claim. The stop writes
	// it as Claim.StoppedStartRow, so a start row queued before the stop does not start the stopped claim (R36).
	// Nil takes no row: the mark then holds back only rows up to the claim's own last start row.
	StopRow func(ctx context.Context) (int64, error)
	// LiftStop lowers the stored stop mark to 0 for a start written after the stop (Machine.liftStop). A claim
	// write keeps the greater of the stored mark and its own, so that a save from a snapshot older than a stop
	// does not lower it; the lift is this write of its own, which lowers a stored mark no newer than mark. Nil
	// writes nothing beyond the claim write.
	LiftStop func(ctx context.Context, token claim.Token, mark int64) error
}

func (d Deps) check() error {
	for _, bound := range []struct {
		name  string
		value int
	}{
		{"Limits.LaunchFailures", d.Limits.LaunchFailures},
		{"Limits.PromptFailures", d.Limits.PromptFailures},
		{"Limits.PromptRetires", d.Limits.PromptRetires},
		{"Timeouts.RegistrationIntervals", d.Timeouts.RegistrationIntervals},
		{"PluginContract", d.PluginContract},
	} {
		if bound.value < 1 {
			return fmt.Errorf("supervise: %s must be at least 1, got %d", bound.name, bound.value)
		}
	}
	for _, wait := range []struct {
		name  string
		value time.Duration
	}{
		{"Timeouts.Boot", d.Timeouts.Boot},
		{"Timeouts.RPC", d.Timeouts.RPC},
		{"Timeouts.Probe", d.Timeouts.Probe},
		{"Timeouts.Stop", d.Timeouts.Stop},
		{"Timeouts.LaunchBackoff", d.Timeouts.LaunchBackoff},
	} {
		if wait.value <= 0 {
			return fmt.Errorf("supervise: %s must be positive, got %s", wait.name, wait.value)
		}
	}
	return nil
}

const defaultClaimWrite = 5 * time.Second

const defaultClaimAcquire = 30 * time.Second

func (d *Deps) claimWrite() time.Duration {
	if d.Timeouts.ClaimWrite <= 0 {
		return defaultClaimWrite
	}
	return d.Timeouts.ClaimWrite
}

type RefusedError struct {
	State   ClaimState
	Request string
	Reason  string
	Err     error
}

func (e *RefusedError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s refused: %v", e.Request, e.Err)
	}
	return fmt.Sprintf("%s refused: the claim is %s (%s)", e.Request, e.State, e.Reason)
}

func (e *RefusedError) Unwrap() error { return e.Err }

var ErrDeliveryPending = wait.New("a delivery is already pending")

var ErrForeignUpdateRound = errors.New("the answer names an update round this claim is not in")

var ErrLeftPodRound = errors.New("the answer comes from a process in another pod than the update round's own")

var ErrRetryNotTheController = errors.New("the operator's retry does not relaunch the daemon's controller")

var ErrNoSuchDelivery = errors.New("the claim holds no such delivery")

var ErrOtherDelivery = errors.New("the claim's row holds another delivery")

var ErrEvicted = errors.New("the machine of a claim that is over was evicted")

type Machine struct {
	mu              sync.Mutex
	ctx             context.Context
	deps            Deps
	log             *slog.Logger
	claim           Claim
	owner           claimOwner
	harnessReadback bool
	onDurableState  func(Claim, ClaimState)
	evicted         atomic.Bool
	evictionWaiting atomic.Bool
	onQuiescent     func(*Machine)

	keptPlace wakepace.KeptPlace
	// taskStartLet is the held task process start that the wake pacing let out; the next start spends it.
	taskStartLet *wake
	pacedRetro   bool

	timers                map[TimerKind]armed
	seq                   uint64
	send                  *sending
	lastSend              *sending
	helloDuringSend       bool
	heldSend              string
	refusedEarly          *StreamLateRefusal
	unansweredPrompt      unansweredSend
	asked                 askedTask
	askConfirmed          string
	askRetired            *retiredAsk
	unsaved               bool
	owedWrite             *owedClaimWrite
	rowState              ClaimState
	refusal               *claimRefusal
	rereadOwed            string
	rereadHello           *StreamHello
	retryEnrollmentResult *EnrollmentReceipt
	rereadDropped         map[eventKind]int
	registerOwed          uint64
	readyOwed             uint64
	writesWaitUntil       time.Time
	askDelivered          string
	awaitingRecord        afterRecord
	sentThrough           uint64
	markedThrough         uint64
	prompts               sentPrompts
	openCalls             map[string]openCall
	answer                atomic.Pointer[sessionAnswer]
	sessionFrom           uint64
	lostCause             SessionLoss
	launchProfiles        atomic.Pointer[launchProfileAt]
	refreshCredit         *RefreshCredit
	committing            rolePhase
	refusedEarlierRelease uint64
	outstanding           *awaitedPrompt
	answeredBusy          string
	issued                []issuedSend
	waitedOut             waitedOut
	shimCopy              shimCopy
	sends                 []recordedSend
	owedEvents            []owedEvent
	ranTask               string
	completedTask         string
	passedTask            string
	endUnreported         bool
	endWakes              bool
	workAdvance           WorkAdvance
	leaving               *leavingSession
	restoredDoubt         restoredDoubt
	carryPending          bool
	turnOutcomeFailed     bool
	turnOutcomeDecided    func()
	sendAsked             func()
	askFirst              bool
	restoredTurn          bool
	unnumberedShim        bool
	unansweredTurnAsks    int
	staleRelaunch         *heldPluginRefresh
	floorHeld             string
	turnRepoint           *runtime.Observation
	busyTurn              bool
	turnsDelivery         string
	turnStartRead         bool
	turnEndTaken          takenTurnEnd
	cutTurnOf             string
	replaced              string
	carried               sentences
	compacting            *compacting
	lostCompaction        *compacting
	processGone           bool
	goneDeath             runtime.Observation
	previous              *runtime.Locator
	stopUnconfirmed       bool
	relaunch              *waitingRelaunch
	launchCheckWaiting    bool
	bootReleaseRefused    bool
	startMu               sync.Mutex
	cancelStart           context.CancelCauseFunc
	cancelRow             int64
	startTree             string
	startStopped          bool
	startGeneration       uint64
	cutStartNoProcess     uint64
	startAttempt          string
	cutStartAttempt       string
	stopRow               int64
	storeFaultTold        time.Time
	podRoundWaiting       bool
	podRoundWakeOwed      bool
	podRoundWakeDue       bool
	awaitsPod             *podRoundWait
	credentialWaits       int
	credentialSince       time.Time
	registeredPods        RegisteredPods
	podLoad               *podHold
	podPark               *podHold
	wake                  *wake
	parkedWake            parkedWake
	pluginRelaunch        *pluginIntent
	identity              *heldIdentity
	enrollmentSent        bool
	heldNames             map[Hold]bool
	unheldDelivery        string
	staleHeldDelivery     string
	commandMessageTold    string
	taskBlockedTold       string
	refusalLogged         string
	unagedSession         string
	admitted              atomic.Pointer[admittedSession]
	registration          *podRegistration
	registrationRefused   registrationKey
	helloKey              helloKey
	stale                 map[string]bool
	endRetires            string
	pauseOwed             int64
	cutShortEnd           *RequestEnd
	endAsk                *EndCause
	goroutines            int
	idle                  *sync.Cond
	registrationEvents    atomic.Int64
	view                  atomic.Pointer[publishedView]
	stopping              bool
	decidingMu            sync.Mutex
	deciding              Event
	section               string
	launchWritten         chan struct{}
	answering             *answering
	leftTreeWaitLogged    string
}

type answering struct {
	answer  chan error
	written chan struct{}
}

type sending struct {
	id         string
	request    string
	generation uint64
	resulted   bool
	failed     bool
}

type awaitedPrompt struct {
	id   string
	held bool
	send string
}

func (p *awaitedPrompt) LogValue() slog.Value {
	if p == nil {
		return slog.StringValue("")
	}
	return slog.StringValue(p.id)
}

type restoredDoubt struct {
	delivery string
	event    string
	due      time.Time
}

type unansweredSend struct{ delivery, request string }

const (
	doubtEventRefusedWrite = "refused claim write"
	doubtEventRestart      = "daemon restart"
	doubtEventQuestion     = "restart question"
	doubtEventUnanswered   = "unanswered prompt"
)

type armed struct {
	seq        uint64
	deliveryID string
	cancel     Cancel
	due        time.Time
}

func NewMachine(ctx context.Context, deps Deps, c Claim) (*Machine, error) {
	if err := deps.check(); err != nil {
		return nil, err
	}
	if deps.Log == nil {
		deps.Log = slog.Default()
	}
	m := &Machine{ctx: ctx, deps: deps, log: deps.Log.With("claim", string(c.Token))}
	m.idle = sync.NewCond(&m.mu)
	m.build(c, doubtEventRestart)
	if p := c.Pending; c.State == StateIdle && p != nil && p.Relaunch() && p.Ran {
		m.endUnreported = true
	}
	if c.WakePlace != nil && deps.WakePace.Pacer != nil {
		var err error
		m.keptPlace, err = deps.WakePace.Pacer.Restore(*c.WakePlace)
		if err != nil {
			return nil, fmt.Errorf("restore claim %s wake position: %w", c.Token, err)
		}
	}
	if c.State == StateQueued && c.Launched() && c.AnsweredModel != "" {
		m.answer.Store(&sessionAnswer{Answer: Answer{Model: c.AnsweredModel}, session: c.Session})
	}
	if c.PendingEnrollment != nil {
		m.mu.Lock()
		m.giveBackHeld()
		m.reread(ctx, socketClaimWrite, 0)
		m.mu.Unlock()
	}
	return m, nil
}

func (m *Machine) build(c Claim, event string) {
	m.claim, m.rowState, m.sessionFrom = copyClaim(c), c.State, c.Generation
	m.owner = ownerOf(c)
	m.registeredPods = m.registeredPods.join(bootRegisteredPods(c))
	m.timers, m.stale = map[TimerKind]armed{}, map[string]bool{}
	early := m.refusedEarly
	if s := m.lastSend; early == nil || s == nil || early.DeliveryID != s.id || early.SendID != s.request ||
		s.generation != c.Generation || pendingID(c.Pending) != s.id {
		early = nil
	}
	m.send, m.helloDuringSend, m.heldSend, m.refusedEarly, m.unansweredPrompt, m.unsaved, m.owedWrite = nil, false, "", early, unansweredSend{}, false, nil
	m.lostCause, m.refusedEarlierRelease, m.awaitingRecord = "", 0, afterRecord{}
	m.outstanding, m.answeredBusy, m.waitedOut, m.ranTask, m.carryPending = nil, "", waitedOut{}, "", false
	m.markedThrough = 0
	m.prompts = restoredPrompts(c.Pending)
	m.restoreIssued(m.claim.Pending)
	m.shimCopy = restoredShimCopy(c)
	m.completedTask = ""
	m.workAdvance, m.leaving = WorkAdvance{}, nil
	m.askFirst, m.asked, m.askConfirmed, m.askRetired = false, askedTask{}, "", nil
	m.staleRelaunch, m.turnRepoint, m.busyTurn = nil, nil, false
	m.restoredTurn, m.unansweredTurnAsks = false, 0
	m.turnsDelivery, m.turnStartRead, m.cutTurnOf, m.replaced, m.carried = "", false, "", "", sentences{}
	m.compacting, m.lostCompaction = nil, nil
	m.processGone, m.goneDeath = false, runtime.Observation{}
	m.relaunch, m.launchCheckWaiting, m.podRoundWaiting, m.awaitsPod, m.credentialWaits, m.credentialSince = nil, false, false, nil, 0, time.Time{}
	m.wake, m.pluginRelaunch, m.taskStartLet, m.pacedRetro = nil, nil, nil, false
	if !IsStarting(m.claim.State) && m.claim.ProcessEndedAt().IsZero() {
		m.claim.StartOwedSince, m.claim.StartOwedGeneration = time.Time{}, 0
	}
	m.heldNames, m.unheldDelivery, m.refusalLogged, m.unagedSession = nil, "", "", ""
	if pendingID(c.Pending) != m.staleHeldDelivery {
		m.staleHeldDelivery = ""
	}
	if pendingID(c.Pending) != m.floorHeld {
		m.floorHeld = ""
	}
	m.admitted.Store(nil)
	m.endRetires = endRetiresOf(c)
	m.restoredDoubt = restoredDoubt{}
	if p := c.Pending; p != nil && !p.ConfirmedAt.IsZero() && !p.Ran {
		switch c.State {
		case StateReady, StateIdle, StateWorking:
			m.doubtConfirmation(p.ID, event)
		}
	}
	switch c.State {
	case StateLaunching, StateShimConnected:
		if c.Handoff != nil {
			break
		}
		m.armBoot()
		if m.podLoad == nil {
			m.adoptPodLoad()
		}
	case StateRegistered:
		m.armRegistration()
	case StateReady, StateIdle:
		m.askFirst = c.Pending != nil && c.Pending.ConfirmedAt.IsZero() && !c.openRoundHoldsTask()
	case StateWorking:
		m.restoredTurn = true
	}
	m.publish()
}

func endRetiresOf(c Claim) string {
	if p := c.Pending; p != nil && p.Phase != "" && c.State == StateQueued && c.Launched() && c.Locator == nil && !c.EndKeptTask {
		return p.ID
	}
	return ""
}

func (m *Machine) Handle(ctx context.Context, ev Event) error {
	return m.handle(ctx, ev, nil, nil, nil)
}

type TurnOutcomeAnswer struct {
	RefusedRun int
	Failed     bool
}

func (m *Machine) HandleTurnOutcome(ctx context.Context, r RequestTurnOutcome) (TurnOutcomeAnswer, error) {
	var answer TurnOutcomeAnswer
	err := m.handle(ctx, r, func() {
		c := &m.claim
		if m.rereadOwed != "" {
			published := m.Published()
			c = &published
		}
		answer = TurnOutcomeAnswer{RefusedRun: c.RefusedRun(), Failed: m.turnOutcomeFailed}
		m.turnOutcomeFailed = false
	}, nil, nil)
	if m.turnOutcomeDecided != nil {
		m.turnOutcomeDecided()
	}
	return answer, err
}

func (m *Machine) HandleStart(ctx context.Context, ev Event) (launched <-chan struct{}, done <-chan error) {
	written, answer := make(chan struct{}), make(chan error, 1)
	go func() { answer <- m.handle(ctx, ev, nil, written, nil) }()
	return written, answer
}

func (m *Machine) HandleAnswering(ctx context.Context, ev Event) (answered <-chan error, written func(), done <-chan error) {
	a := &answering{answer: make(chan error, 1), written: make(chan struct{})}
	answer := make(chan error, 1)
	go func() { answer <- m.handle(ctx, ev, nil, nil, a) }()
	return a.answer, sync.OnceFunc(func() { close(a.written) }), answer
}

const earlyAnswerWait = 5 * time.Second

func (m *Machine) answerEarly(ctx context.Context, err error) {
	a := m.answering
	if a == nil {
		return
	}
	m.answering = nil
	a.answer <- err
	m.awaitWritten(ctx, a)
}

func (m *Machine) awaitWritten(ctx context.Context, a *answering) {
	bound := make(chan struct{})
	timer := m.deps.Clock.AfterFunc(earlyAnswerWait, func() { close(bound) })
	defer timer.Stop()
	select {
	case <-a.written:
	case <-bound:
	case <-ctx.Done():
	}
}

func askedByHolder(ev Event) bool {
	var by Asker
	switch r := ev.(type) {
	case RequestStop:
		by = r.By
	case RequestAskedRetry:
		by = r.By
	default:
		return false
	}
	return by == AskedByOperator || by == AskedByController
}

func (m *Machine) handle(ctx context.Context, ev Event, read func(), launched chan struct{}, answered *answering) (err error) {
	if m.evicted.Load() {
		return ErrEvicted
	}
	ev = storetext.Strings(ev)
	if request, ending := ev.(RequestEnd); ending && !endFenced(m.Published(), request) && !m.pauseEnded(request) &&
		!m.endNamesAnotherStart(request) {
		if err := judgeStanding(ctx, claimOf(ev), false); err != nil {
			return err
		}
		if m.deps.BeforeStartCut != nil {
			m.deps.BeforeStartCut(ctx, request)
		}
		cut, err := m.stopStartBefore("an end of the claim's session is waiting for its start", nil, request.StartRow, request.StartAttempt,
			func() error {
				if m.leftTree(request, m.startTree) {
					return errTreeLeft
				}
				return judgeStanding(ctx, claimOf(ev), false)
			})
		if errors.Is(err, errTreeLeft) {
			return nil
		}
		if err != nil {
			return err
		}
		if cut {
			startCancelled(ctx)
		}
	}
	if request, stopping := ev.(RequestStop); stopping && request.Asked && askedByHolder(ev) {
		if m.View().Claim.Role != claim.RoleController {
			if err := judgeStanding(ctx, claimOf(ev), false); err != nil {
				return err
			}
			if m.stopStart("a stop of the claim is waiting for its start", ErrStartStopped) {
				startCancelled(ctx)
			}
		}
	}
	if !m.mu.TryLock() {
		if name, asked := requestName(ev); asked && askedByHolder(ev) {
			deciding := "an event"
			if d := m.Deciding(); d != nil {
				deciding = fmt.Sprintf("%T", d)
			}
			m.log.Info("supervise: this request waits for the decision the claim's machine is making; it acts once that decision ends",
				"claim", claimOf(ev), "request", name, "deciding", deciding)
		}
		m.mu.Lock()
	}
	if m.evicted.Load() {
		m.mu.Unlock()
		return ErrEvicted
	}
	defer m.unlock()
	switch request := ev.(type) {
	case RequestRegister:
		if request.Launcher {
			defer func() {
				if err != nil {
					err = errors.Join(err, m.keepUnopened(ctx, "register", &m.registerOwed, request.Generation, request.Session, err))
				}
			}()
		}
	case RequestReady:
		if request.Launcher {
			defer func() {
				if err != nil {
					err = errors.Join(err, m.keepUnopened(ctx, "make ready", &m.readyOwed, request.Generation, request.Session, err))
				}
			}()
		}
	}
	if read != nil {
		defer read()
	}
	// A turn can have waited behind another event since the stream queued it.
	// Decide admission under the machine lock, before changing any turn state.
	var turnOwner *runtime.HelloPermit
	switch turn := ev.(type) {
	case StreamTurnStart:
		turnOwner = turn.Permit
	case StreamTurnEnd:
		turnOwner = turn.Permit
		if turnOwner != nil && turn.Generation != m.claim.Generation {
			return nil
		}
	}
	if turnOwner != nil && (m.deps.SocketPermit != nil && m.deps.SocketPermit(m.claim.Token) != turnOwner ||
		!turnOwner.PinOwner(m.claim.OwnerRevision) || !turnOwner.Use(m.claim.Token, m.claim.Generation, func() {})) {
		turnOwner.Retire()
		return nil
	}
	if pass, err := m.fenceAgentRequest(ev); !pass {
		return err
	}
	m.launchWritten = launched
	defer func() { m.launchWritten = nil }()
	m.answering = answered
	defer func() { m.answering = nil }()
	defer m.askEnd(nil)
	if stale, ok := ev.(StalePlugin); ok && stale.Credit != nil {
		defer m.settleUntakenCredit(stale.Credit)
	}
	if carried := carriedPlace(ev); carried != nil {
		defer m.leaveUntaken(carried)
	}
	defer func() {
		if m.refusal != nil && !errors.Is(err, m.refusal.err) {
			err = errors.Join(err, m.refusal.err)
		}
		m.settleRefusal(ctx)
	}()
	m.decide(ev)
	if token := claimOf(ev); token != m.claim.Token {
		return fmt.Errorf("supervise: %T for claim %s reached the machine of %s", ev, token, m.claim.Token)
	}
	if hello, ok := ev.(StreamHello); ok && hello.Generation != m.claim.Generation && hello.Permit != nil {
		hello.Permit.Retire()
		return nil
	}
	m.decideOwedResult(ev)
	defer m.writeOwedWorkerEventsAlone(ctx)
	switch fact := ev.(type) {
	case StreamLateRefusal:
		m.recordPromptRefused(ctx, fact)
	case StreamPromptResult:
		if fact.AgentInvoked {
			m.recordPromptConfirmed(ctx, fact.DeliveryID, fact.SendID)
		}
	}
	if m.rereadOwed != "" {
		before := m.claim
		if err := m.awaitRead(ctx, ev); err != nil || m.rereadOwed != "" {
			return err
		}
		hello := m.rereadHello
		m.rereadHello = nil
		if hello == nil || !sameSocketOwner(before, m.claim) || !m.claim.acceptsHelloPermit(hello.Permit) || !hello.Permit.Current() {
			if hello != nil {
				hello.Permit.Retire()
			}
			return nil
		}
		// Resume through the ordinary generation fence, permit admission and
		// transition table while this machine still owns the decision.
		ev = *hello
		m.decide(ev)
	}
	if err := judgeStanding(ctx, m.claim.Token, true); err != nil {
		return err
	}
	m.repair(ctx)
	if m.refusal != nil {
		return m.refusal.err
	}
	if timer, ok := ev.(Timer); ok && timer.Kind == TimerWindowEnd {
		m.windowEnded(timer)
		return nil
	}
	if err := m.settle(ctx); err != nil {
		return err
	}
	if pass, err := m.fence(ctx, ev); !pass {
		return err
	}
	if spawn, ok := ev.(RequestSpawn); ok && spawn.Unfinished && spawn.UnfinishedGeneration != nil &&
		*spawn.UnfinishedGeneration == m.claim.Generation && m.spawnWaitsForAdmission() {
		return wait.Routine(fmt.Errorf("%w: %w", ErrRetryOwedRelaunch, errSpawnAdmissionWaiting))
	}
	if end, ok := ev.(StreamTurnEnd); ok && end.Number != 0 {
		sentBy := m.turnEndGeneration(end)
		defer func() {
			if err == nil && m.refusal == nil {
				m.takeTurnEnd(ctx, sentBy, end.Number)
			}
		}()
	}
	if ready, ok := ev.(RequestReady); ok && ready.Publish != nil {
		if err := ready.Publish(ctx, m.claim); err != nil {
			return err
		}
	}
	if hello, ok := ev.(StreamHello); ok && !m.admitSocket(ctx, hello) {
		return nil
	}
	dropped := m.dropWakeFor(ev)
	if err := m.runParkedLaunchNow(ctx, ev); err != nil {
		return err
	}
	if decided, err := m.retryHeldLaunch(ctx, ev); decided {
		if m.refusal == nil {
			err = errors.Join(err, m.settle(ctx))
		}
		return err
	}
	k := key{m.claim.State, kindOf(ev)}
	r, ok := table[k]
	if !ok {
		return fmt.Errorf("supervise: no row for %s in %s", k.kind, k.state)
	}
	act, ignore := r.act, r.ignore
	parked := retriesParkedLaunch(ev, dropped)
	if act != nil && parked && !m.claim.Launched() {
		act, ignore = nil, parkedLaunchRetry
	}
	if act == nil || parked {
		if ran, err := m.runDroppedLaunchForRetry(ctx, ev, dropped); ran {
			return err
		}
	}
	if act == nil {
		var refusal error
		if name, ok := requestName(ev); ok {
			refusal = &RefusedError{State: m.claim.State, Request: name, Reason: ignore}
		}
		m.reparkWake(ctx, dropped)
		return refusal
	}
	from := m.claim.State
	err = act(m, ctx, ev)
	if m.refusal == nil {
		err = errors.Join(err, m.settle(ctx))
	}
	if m.refusal != nil {
		if dropped != nil {
			dropped.leave()
		}
		return err
	}
	err = errors.Join(err, m.outsideRow(r, from))
	m.reparkWake(ctx, dropped)
	if err != nil {
		return err
	}
	switch request := ev.(type) {
	case RequestRegister:
		m.registerOwed = 0
		if request.Accepted != nil {
			request.Accepted(ctx, m.claim)
		}
	case RequestReady:
		m.readyOwed = 0
		if request.Accepted != nil {
			request.Accepted(ctx, m.claim)
		}
	}
	return nil
}

// keepUnopened keeps why a request ended that the daemon made for the session of an agent's launcher. Where the claim
// has taken the session and only what follows is missing, as after a write the store did not answer, the launch is kept
// in owed, and the request that comes with the launcher's next state is no repeat. Else the refusal becomes the claim's
// last start failure, which the daemon's state shows until the session is ready. The same refusal is written once, and
// none is written over a row that the machine has to read again first.
func (m *Machine) keepUnopened(ctx context.Context, what string, owed *uint64, generation uint64, session string, refused error) error {
	if m.opened(generation, session) && (owed == &m.registerOwed || SaidReady(m.claim.State)) {
		*owed = generation
		return nil
	}
	if generation != m.claim.Generation || !slices.Contains(live, m.claim.State) || m.rereadOwed != "" {
		return nil
	}
	why := storetext.FarSideError(fmt.Sprintf("the daemon did not %s the session %s that the agent's launcher opened: %v", what, session, refused))
	if m.claim.LastStartFailure == why {
		return nil
	}
	m.claim.LastStartFailure, m.claim.LastStartFailureAt = why, m.deps.Clock.Now()
	return m.persist(ctx)
}

// opened says that the launch of that generation runs and the claim has registered its session.
func (m *Machine) opened(generation uint64, session string) bool {
	return generation == m.claim.Generation && m.claim.HoldsSession(session) && HoldsCapability(m.claim.State)
}

func (m *Machine) outsideRow(r rule, from ClaimState) error {
	if to := m.claim.State; to != from && !slices.Contains(r.to, to) {
		return fmt.Errorf("supervise: row %q moved %s from %s to %s, %w %v",
			r.name, m.claim.Token, from, to, errOutsideRow, r.to)
	}
	return nil
}

var errOutsideRow = errors.New("outside the states its row names")

type taskProcessAdoption struct{}

func WithTaskProcessAdoption(ctx context.Context, bindings map[string]*runtime.Locator) context.Context {
	return context.WithValue(ctx, taskProcessAdoption{}, bindings)
}

func TaskProcessAdoption(ctx context.Context) map[string]*runtime.Locator {
	bindings, _ := ctx.Value(taskProcessAdoption{}).(map[string]*runtime.Locator)
	return bindings
}

var ErrTaskProcessAdoptionStale = errors.New("the claim moved before its task process could be adopted")

func (m *Machine) AdoptTaskProcess(ctx context.Context, generation uint64, loc runtime.Locator) error {
	m.mu.Lock()
	defer m.unlock()
	if err := m.rereadWait(); err != nil {
		return err
	}
	if err := m.withheld(); err != nil {
		return err
	}
	if m.claim.Locator != nil || (!m.claim.UnfinishedLaunch() && !IsGone(m.claim.State)) ||
		m.claim.Generation != generation || m.claim.Token != loc.Claim {
		return ErrTaskProcessAdoptionStale
	}
	before := m.claim
	if loc.Sandbox != nil && loc.Sandbox.TaskRepository != "" {
		repo, err := ghrepo.Parse("the bound task repository", loc.Sandbox.TaskRepository)
		if err != nil {
			return err
		}
		m.claim.WorkingRepository = &repo
	}
	m.claim.Locator, m.claim.State = &loc, StateLaunching
	m.claim.BootRelaunchOwed = false
	if TaskProcessAdoption(ctx) != nil {
		method := m.claimWriteMethod()
		if err := m.writeFailed(method, m.putClaim(ctx)); err != nil {
			m.claim = before
			return err
		}
		m.armBoot()
		return nil
	}
	m.armBoot()
	return m.persist(ctx)
}

type taskProcessPreparation struct{}
type refusedTaskStart struct{}

func RefusedTaskStartBinding(ctx context.Context, generation uint64) string {
	refusal, _ := ctx.Value(refusedTaskStart{}).(taskStartRefusal)
	if refusal.generation != generation || refusal.checkoutNeedsScopeProof {
		return ""
	}
	return refusal.binding
}

// UnprovedTaskCheckoutBinding identifies the checkout refusal of a prepared start that still needs scope proof.
func UnprovedTaskCheckoutBinding(ctx context.Context, generation uint64) string {
	refusal, _ := ctx.Value(refusedTaskStart{}).(taskStartRefusal)
	if refusal.generation != generation || !refusal.checkoutNeedsScopeProof {
		return ""
	}
	return refusal.binding
}

var errTaskPreparation = runtime.ErrTaskPreparation

func prepareTaskProcess(ctx context.Context, spec runtime.SpawnSpec) error {
	prepare, _ := ctx.Value(taskProcessPreparation{}).(func(context.Context, uint64, string) error)
	if prepare == nil {
		return nil
	}
	if err := prepare(ctx, spec.Generation, spec.RoleType); err != nil {
		return errors.Join(errTaskPreparation, err)
	}
	return nil
}

// ImportedFailedLaunchCauses lists the failure causes that allow a predecessor's launch to resume.
func ImportedFailedLaunchCauses() []string {
	return []string{string(CauseLaunchRefused), string(CauseNeverRegistered)}
}

// ResumeImportedFailedTaskClaim requeues a failed claim in its kept session.
// It checks that the import still owns the launch while holding the machine's lock.
func (m *Machine) ResumeImportedFailedTaskClaim(ctx context.Context, generation uint64, imported func(context.Context) (bool, error)) (bool, error) {
	m.mu.Lock()
	defer m.unlock()
	if err := m.rereadWait(); err != nil {
		return false, err
	}
	if err := m.withheld(); err != nil {
		return false, err
	}
	before := m.claim
	if generation == 0 || before.Generation != generation || before.State != StateFailed ||
		before.Over || before.Locator != nil || before.Session == "" || before.StopHolds() ||
		!slices.Contains(ImportedFailedLaunchCauses(), string(before.FailureCause)) {
		return false, nil
	}
	if ok, err := imported(ctx); !ok || err != nil {
		return false, err
	}
	m.claim.Budgets, m.claim.PendingCause = Budgets{}, ""
	m.claim.Failure, m.claim.FailureCause, m.claim.FailedAt = "", "", time.Time{}
	m.claim.LeakCheckCause = ""
	m.markTaskProcessQueued()
	if err := m.persist(ctx); err != nil {
		m.claim = before
		return false, err
	}
	m.report(copyClaim(m.claim), StateQueued)
	m.log.Info("supervise: a task claim the release before failed at its launch is queued again in its kept session",
		"generation", generation, "session", m.claim.Session)
	return true, nil
}

// TaskStart says what a close of the task's issue does to the start of its process.
type TaskStart int

const (
	// EndsWithIssue is the start of every task but a retro of its own issue.
	EndsWithIssue TaskStart = iota
	// RetroOfIssue keeps its turn in the wake pacing over the close.
	RetroOfIssue
	// RetroAfterClose starts although the claim is over.
	RetroAfterClose
)

func (s TaskStart) refuses(c *Claim) bool { return ClaimOver(c) && s != RetroAfterClose }

// StartTaskProcess starts the process of a queued task claim in the role that the claim has.
func (m *Machine) StartTaskProcess(ctx context.Context, binding string, nativePod bool, start TaskStart, prepare func(context.Context, uint64, string) error) error {
	return m.startTaskProcess(ctx, "", binding, nativePod, start, nil, nil, prepare)
}

// StartTaskProcessInRole starts the process of a queued task claim in the role of its task.
// A session keeps the role that it started with, so a session of another role is left.
func (m *Machine) StartTaskProcessInRole(ctx context.Context, role claim.Role, binding string, nativePod bool, start TaskStart,
	prepare func(context.Context, uint64, string) error,
) error {
	return m.startTaskProcess(ctx, role, binding, nativePod, start, nil, nil, prepare)
}

// StartTaskProcessWithRecoveryNotice confirms the replacement before clearing its predecessor's process end.
// A claim with no session takes the role of its task.
func (m *Machine) StartTaskProcessWithRecoveryNotice(ctx context.Context, role claim.Role, binding string, nativePod bool, start TaskStart, matches func(Claim) bool,
	confirm func(context.Context, string) error, prepare func(context.Context, uint64, string) error,
) error {
	return m.startTaskProcess(ctx, role, binding, nativePod, start, matches, confirm, prepare)
}

func (m *Machine) startTaskProcess(ctx context.Context, role claim.Role, binding string, nativePod bool, start TaskStart, matches func(Claim) bool,
	confirm func(context.Context, string) error, prepare func(context.Context, uint64, string) error,
) error {
	m.mu.Lock()
	defer m.unlock()
	if err := m.rereadWait(); err != nil {
		return err
	}
	if err := m.withheld(); err != nil {
		return err
	}
	if err := m.stopHeldStart("start task process"); err != nil {
		return err
	}
	if matches != nil && !matches(m.claim) {
		return nil
	}
	if matches != nil && m.claim.Session != "" {
		role = ""
	}
	if IsGone(m.claim.State) || start.refuses(&m.claim) || m.claim.UnfinishedLaunch() {
		return fmt.Errorf("the task claim is %s", m.claim.State)
	}
	if m.claim.Locator != nil && m.claim.ProcessEndedAt().IsZero() {
		return nil
	}
	if !m.claim.ProcessEndedAt().IsZero() && m.owedWrite != nil {
		if err := m.persist(ctx); err != nil {
			return err
		}
	}
	starting, started := m.startable(ctx)
	defer started()
	if m.deps.BeforeProcessStart != nil {
		m.deps.BeforeProcessStart(starting, m.claim)
	}
	if err := m.checkProcessStart(starting); err != nil {
		return err
	}
	charged := m.claim.Budgets.LaunchFailures != 0
	waited := matches != nil && charged
	if waited {
		if err := m.backOff(starting); err != nil {
			return err
		}
	}
	if err := m.paceTaskStart(); err != nil {
		m.pacedRetro = start != EndsWithIssue
		return err
	}
	var prebuilt *runtime.SpawnSpec
	if matches != nil {
		next := m.claim
		next.State, next.Generation, next.Locator = StateLaunching, next.Generation+1, nil
		next.ProcessEnded, next.WorkingRepository = EndedProcess{}, nil
		next.SessionLost = m.lostCause
		if role != "" && next.Role != role {
			next.Role, next.AnsweredModel = role, ""
		}
		spec, err := m.deps.Specs.SpawnSpec(githubrate.WithCaller(starting, LaunchCaller), next)
		if err != nil {
			return fmt.Errorf("build the launch of %s: %w", next.Token, err)
		}
		if err := confirm(starting, spec.RoleType); err != nil {
			return errors.Join(errTaskPreparation, err)
		}
		prebuilt = &spec
		if prepare != nil {
			bind := prepare
			roleConfirmed := true
			prepare = func(ctx context.Context, generation uint64, roleType string) error {
				if !roleConfirmed || roleType != spec.RoleType {
					if err := confirm(ctx, roleType); err != nil {
						return err
					}
				}
				roleConfirmed = false
				return bind(ctx, generation, roleType)
			}
		}
		if err := starting.Err(); err != nil {
			return err
		}
	}
	if loc := m.claim.Locator; loc != nil && loc.Sandbox != nil && loc.Sandbox.TaskRepository != "" {
		m.forgetSession("the shared slot ended its outside task process")
	}
	if role != "" && m.claim.Role != role {
		if m.claim.Session == "" {
			m.claim.Role, m.claim.AnsweredModel = role, ""
		} else {
			epoch, err := m.mayForget(starting, replaceTaskSession)
			if err != nil {
				return err
			}
			why := fmt.Sprintf("the task runs as role %s and the previous session ran as %s", role, m.claim.Role)
			if err := m.leaveForTask(ctx, epoch, role, why); err != nil {
				return err
			}
		}
	}
	var startBinding string
	if nativePod {
		startBinding = binding
	}
	awaited := m.awaitsPod
	if startBinding != "" && m.claim.NativeTaskStartBinding != startBinding {
		awaited = nil
	}
	m.awaitRecord(m.letGo(ctx, noEnd))
	m.awaitsPod = awaited
	boot, err := m.writeTry(starting, launchTry{charged: charged, nativeTaskStartBinding: startBinding}, waited)
	if err != nil {
		return err
	}
	loc, _, repository, err := m.start(context.WithValue(starting, taskProcessPreparation{}, prepare), boot, launchTry{}, prebuilt)
	freshPodWait := m.recordAwaitedPod(err)
	if err == nil {
		m.previous = nil
		m.claim.Locator = &loc
		m.claim.WorkingRepository = m.workingRepository(starting, loc, repository)
		profile := m.launchProfiles.Load()
		m.claim.LaunchProfile = profile.profile
		m.claim.SessionRun.Backend, m.claim.SessionRun.Role = profile.backend, m.claim.Role
		m.armBoot()
		if err := m.persist(starting); err != nil {
			return err
		}
		profile.recorded.Store(true)
		return nil
	}
	preparationRefused := errors.Is(err, errTaskPreparation) ||
		errors.Is(err, runtime.ErrPreviousTreeInUse) || errors.Is(err, runtime.ErrLaunchOfLeftTree)
	noProcessStarted := errors.Is(err, runtime.ErrNoProcessStarted)
	checkoutNeedsScopeProof := binding != "" && errors.Is(err, runtime.ErrPreparedCheckoutNeedsScopeProof)
	refusal := taskStartRefusal{binding: binding, generation: m.claim.Generation, checkoutNeedsScopeProof: checkoutNeedsScopeProof}
	if starting.Err() != nil {
		m.recordCutStartWithoutProcess(starting, err)
		if binding == "" || errors.Is(context.Cause(starting), ErrStartCutShort) ||
			!preparationRefused && !noProcessStarted {
			if checkoutNeedsScopeProof {
				recording := context.WithValue(context.WithoutCancel(starting), refusedTaskStart{}, refusal)
				return errors.Join(err, m.persist(recording))
			}
			return err
		}
		preparationRefused = true
		starting = context.WithoutCancel(starting)
	}
	podFailed := errors.Is(err, runtime.ErrPodFailed)
	if podFailed {
		m.claim.LastStartFailure, m.claim.LastStartFailureAt = storetext.FarSideError(err.Error()), m.deps.Clock.Now()
	}
	held := podFailed || errors.Is(err, ErrLaunchWaits) || preparationRefused || errors.Is(err, runtime.ErrTaskPodHeld) ||
		errors.Is(err, runtime.ErrAwaitingPodRound) || errors.Is(err, runtime.ErrReportsWait) || errors.Is(err, runtime.ErrProcessStartStopped)
	if held {
		ctx = starting
	}
	if binding != "" && (preparationRefused || noProcessStarted || checkoutNeedsScopeProof) {
		ctx = context.WithValue(ctx, refusedTaskStart{}, refusal)
	}
	if held {
		m.claim.State = StateQueued
		if freshPodWait {
			m.wantPodRound()
		}
		if unwritten := m.persist(ctx); unwritten != nil {
			return fmt.Errorf("write the claim of a held start (%v): %w", err, unwritten)
		}
		return err
	}
	var missing runtime.MissingCheckout
	checkoutUnavailable := errors.As(err, &missing)
	if checkoutUnavailable && missing.CheckoutMismatchRevision() == "" {
		m.claim.State = StateQueued
		return errors.Join(err, m.persist(ctx))
	}
	m.claim.LastStartFailure, m.claim.LastStartFailureAt = storetext.FarSideError(err.Error()), m.deps.Clock.Now()
	m.endCauseFailedStart(m.claim.LastStartFailure)
	if m.chargeLaunch(runtime.OutcomeLaunchFailed) {
		return m.exhaustLaunch(ctx, err, fmt.Sprintf("launch failures ran out: %v", err))
	}
	if checkoutUnavailable {
		m.claim.State = StateQueued
	}
	return errors.Join(err, m.persist(ctx))
}

func (m *Machine) StopTaskProcess(ctx context.Context, generation uint64) error {
	m.mu.Lock()
	defer m.unlock()
	if err := m.rereadWait(); err != nil {
		return err
	}
	if err := m.withheld(); err != nil {
		return err
	}
	return m.stopTaskProcess(ctx, generation)
}

// StopReadyTaskProcess ends the expected idle process and keeps its session for resume.
func (m *Machine) StopReadyTaskProcess(ctx context.Context, expected Claim) error {
	m.mu.Lock()
	defer m.unlock()
	if err := m.rereadWait(); err != nil {
		return err
	}
	if err := m.withheld(); err != nil {
		return err
	}
	c := m.claim
	if c.Generation != expected.Generation || c.Session != expected.Session || c.Locator == nil ||
		expected.Locator == nil || c.Locator.Incarnation != expected.Locator.Incarnation {
		return errors.New("the ready task process changed before it could restart")
	}
	if c.ProcessEndedAt().IsZero() && (c.State != StateReady && c.State != StateIdle || m.send != nil || m.awaitsResult()) {
		return errors.New("the task process received work before it could restart")
	}
	return m.stopTaskProcess(ctx, expected.Generation)
}

func (m *Machine) stopTaskProcess(ctx context.Context, generation uint64) error {
	if m.claim.Generation != generation {
		return errors.New("the claim changed before its task process ended")
	}
	loc := m.claim.Locator
	if loc == nil || loc.Claim != m.claim.Token {
		return errors.New("the task process has no recorded locator for this claim")
	}
	if !m.claim.ProcessEndedAt().IsZero() && RunsNothingState(m.claim.State) {
		if m.owedWrite != nil {
			return m.persist(ctx)
		}
		return nil
	}
	if m.claim.ProcessEndedAt().IsZero() {
		observed, err := m.stopAndProbeTaskProcess(ctx, *loc)
		if err != nil {
			return err
		}
		m.markObservedProcessEnd(observed)
		m.recordEndCause(*daemonAsked("end", "the daemon stopped the task's process"))
	}
	m.finishTaskProcessEnd()
	if IsGone(m.claim.State) {
		return m.persist(ctx)
	}
	return m.queueEndedTaskProcess(ctx)
}

// EndIncompatibleTaskSession leaves the old session's report identity intact.
// The caller holds Dispatch's confirmation for a new launch without a session.
// The worker is ready or idle, its process ended, or an end let its process go and kept its session (letGo): that
// queued worker has no process to stop.
// A message that the worker holds stays for the new launch, if expected holds it too and no agent was sent it.
func (m *Machine) EndIncompatibleTaskSession(ctx context.Context, expected Claim, start TaskStart, role claim.Role, why string) error {
	m.mu.Lock()
	defer m.unlock()
	if err := m.rereadWait(); err != nil {
		return err
	}
	if err := m.withheld(); err != nil {
		return err
	}
	c := m.claim
	ended := c.State == StateQueued && !c.ProcessEndedAt().IsZero()
	kept := c.State == StateQueued && c.Locator == nil && expected.Locator == nil
	stays := c.Pending == nil || expected.Pending != nil && c.Pending.ID == expected.Pending.ID && !m.sentOut(*c.Pending)
	if c.Token != expected.Token || c.Generation != expected.Generation || c.Session != expected.Session ||
		c.Session == "" || start.refuses(&c) || !stays ||
		!kept && (c.Locator == nil || expected.Locator == nil ||
			c.Locator.Claim != c.Token || expected.Locator.Claim != c.Token ||
			c.Locator.Incarnation != expected.Locator.Incarnation ||
			!ended && c.State != StateReady && c.State != StateIdle) {
		return errors.New("the task worker changed before its incompatible process could be replaced")
	}
	epoch, err := m.mayForget(ctx, replaceTaskSession)
	if err != nil {
		return err
	}
	if !ended && !kept {
		observed, err := m.stopAndProbeTaskProcess(ctx, *c.Locator)
		if err != nil {
			return err
		}
		m.markObservedProcessEnd(observed)
		m.recordEndCause(*daemonAsked("end", why))
		m.finishTaskProcessEnd()
		m.markTaskProcessQueued()
	}
	return m.leaveForTask(ctx, epoch, role, why)
}

const replaceTaskSession = "replace an incompatible task session"

func (m *Machine) leaveForTask(ctx context.Context, epoch uint64, role claim.Role, why string) error {
	m.leaving = &leavingSession{
		abandoned: m.abandonedSession(why),
		epoch:     epoch,
		task:      &taskSessionReplacement{role: role, detail: why},
	}
	return m.clearRefused(replaceTaskSession, m.persist(ctx))
}

func (m *Machine) stopAndProbeTaskProcess(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	if err := m.makeStop(ctx, processStop{loc: &loc}); err != nil {
		return runtime.Observation{}, err
	}
	observed, err := m.deps.Runtime.Probe(ctx, loc)
	if err == nil && confirmsTaskProcessEnd(loc, observed) {
		m.claim.UncertainStreak = 0
		return observed, nil
	}
	running := err == nil && observed.Kind == runtime.Alive && observesProcess(loc, observed)
	if err == nil {
		err = errors.New("the runtime has not observed the task process end")
	}
	streak := 0
	if !running {
		streak = m.claim.UncertainStreak + 1
	}
	if streak != m.claim.UncertainStreak {
		m.claim.UncertainStreak = streak
		err = errors.Join(err, m.persist(ctx))
	}
	return runtime.Observation{}, err
}

func confirmsTaskProcessEnd(loc runtime.Locator, observed runtime.Observation) bool {
	return (observed.Kind == runtime.Gone || observed.Kind == runtime.NotRecordedProcess) && observesProcess(loc, observed)
}

func observesProcess(loc runtime.Locator, observed runtime.Observation) bool {
	return loc.Incarnation != "" && observed.Locator.Claim == loc.Claim && observed.Locator.Incarnation == loc.Incarnation
}

func (m *Machine) taskProcessHeld(ctx context.Context) (bool, error) {
	c := m.claim
	if m.deps.TaskProcessHeld == nil || c.Locator == nil || (c.Pending != nil && c.Pending.TaskLaunch == nil) {
		return false, nil
	}
	return m.deps.TaskProcessHeld(ctx, c)
}

func (m *Machine) endTaskProcessForRecovery(ctx context.Context, why string) error {
	if m.claim.ProcessEndedAt().IsZero() {
		loc := *m.claim.Locator
		observed, err := m.deps.Runtime.Probe(ctx, loc)
		if err != nil {
			return err
		}
		if observed.Kind == runtime.Alive {
			observed, err = m.stopAndProbeTaskProcess(ctx, loc)
			if err != nil {
				return err
			}
		}
		if !confirmsTaskProcessEnd(loc, observed) {
			return errors.New("the runtime has not observed the task process end")
		}
		m.markObservedProcessEnd(observed)
		m.recordGoneEnd(ctx, why, observed.Cause.Kind, false, false, false)
	}
	m.finishTaskProcessEnd()
	return nil
}

func (m *Machine) finishTaskProcessEnd() {
	m.disarmAll()
	m.wake, m.relaunch, m.launchCheckWaiting = nil, nil, false
	m.staleRelaunch, m.turnRepoint = nil, nil
	m.forgetSend()
	m.forgetOutstanding()
	if _, open := m.claim.OpenTurn(); open {
		m.closeEndedTurn()
	}
	m.releaseRefresh()
	if enrollment := ClearEnrollment(&m.claim); enrollment != nil {
		m.awaitRecord(afterRecord{revoke: []Enrollment{*enrollment}})
	}
}

func (m *Machine) markTaskProcessQueued() {
	if m.claim.State != StateQueued {
		m.claim.MessageMarkAt = time.Time{}
	}
	m.claim.State, m.claim.EndKeptTask, m.claim.ProjectReleaseStopped = StateQueued, true, false
}

func (m *Machine) queueEndedTaskProcess(ctx context.Context) error {
	m.markTaskProcessQueued()
	return m.durableWrite(ctx, StateQueued, m.persist)
}

const parkedLaunchRetry = "an agent whose claim is queued is spawned, not retried: its first launch waits its turn in the pacing"

func retriesParkedLaunch(ev Event, dropped *wake) bool {
	if dropped == nil || dropped.state != StateQueued {
		return false
	}
	switch ev.(type) {
	case RequestRetry, RequestAskedRetry:
		return true
	}
	return false
}

func (m *Machine) ReleaseUnfinishedLaunch(ctx context.Context) (bool, error) {
	return m.releaseUnfinishedLaunch(ctx, nil)
}

// ReleaseUnfinishedLaunchAt requeues only the generation whose process lookup finished.
func (m *Machine) ReleaseUnfinishedLaunchAt(ctx context.Context, generation uint64) (bool, error) {
	return m.releaseUnfinishedLaunch(ctx, func(context.Context) (bool, error) {
		return m.claim.Generation == generation, nil
	})
}

// ReleaseUnfinishedTaskLaunchAt checks the task's current process binding before requeuing its claim.
func (m *Machine) ReleaseUnfinishedTaskLaunchAt(ctx context.Context, generation uint64, unbound func(context.Context) error) (bool, error) {
	return m.releaseUnfinishedLaunch(ctx, func(ctx context.Context) (bool, error) {
		if m.claim.Generation != generation {
			return false, nil
		}
		err := unbound(ctx)
		return err == nil, err
	})
}

// ReleaseUnboundTaskStart requeues its exact native generation if its reservation is still unbound.
func (m *Machine) ReleaseUnboundTaskStart(ctx context.Context, generation uint64, binding string,
	unbound func(context.Context) (bool, error),
) (bool, error) {
	return m.releaseUnfinishedLaunch(ctx, func(ctx context.Context) (bool, error) {
		c := m.claim
		if c.State != StateLaunching || c.Generation != generation || binding == "" || c.NativeTaskStartBinding != binding {
			return false, nil
		}
		return unbound(ctx)
	})
}

func (m *Machine) releaseUnfinishedLaunch(ctx context.Context, check func(context.Context) (bool, error)) (bool, error) {
	m.mu.Lock()
	defer m.unlock()
	m.section = "ReleaseUnfinishedLaunch"
	if err := m.rereadWait(); err != nil {
		return false, err
	}
	if m.claim.Handoff != nil {
		return false, runtime.ErrHarnessUnconfirmed
	}
	requeued := check == nil && m.claim.State == StateQueued && m.claim.BootRelaunchOwed &&
		m.claim.Locator == nil && !m.claim.StopHolds() && !m.claim.Over
	if m.launchMet() || !requeued && !m.claim.UnfinishedLaunch() {
		return false, nil
	}
	if until, waits := m.writesWait(); waits {
		return false, writesHeldUntil(until)
	}
	if requeued && m.rowState == StateQueued {
		return true, nil
	}
	if check != nil {
		if unbound, err := check(ctx); !unbound || err != nil {
			return false, err
		}
	}
	state, owed := m.claim.State, m.claim.BootRelaunchOwed
	m.claim.State, m.claim.BootRelaunchOwed = StateQueued, check == nil || owed
	if err := m.persist(ctx); err != nil && writeFailureOf(err) == WriteRefused {
		m.claim.State, m.claim.BootRelaunchOwed = state, owed
		m.bootReleaseRefused = true
		return false, err
	}
	m.bootReleaseRefused = false
	return true, nil
}

var ErrMachineBusy = errors.New("the claim's machine is busy")

type UpdateAskOutcome int

const (
	UpdateAskDelivered UpdateAskOutcome = iota + 1
	UpdateAskUndelivered
	UpdateAskAlreadyDelivered
	UpdateAskOutOfRound
	UpdateAskSessionEnded
	UpdateAskAnswered
)

func (m *Machine) PublishUpdateAsk(ctx context.Context, round string, publish func(context.Context) (bool, error)) (UpdateAskOutcome, error) {
	if !m.mu.TryLock() {
		return 0, ErrMachineBusy
	}
	defer m.unlock()
	m.section = "PublishUpdateAsk"
	if err := m.askHeld(); err != nil {
		return 0, err
	}
	m.repair(ctx)
	if m.refusal != nil {
		return 0, fmt.Errorf("%w: %w", ErrMachineBusy, writesHeldUntil(m.deps.Clock.Now().Add(m.deps.Timeouts.Probe)))
	}
	switch {
	case m.claim.UpdateRound != round:
		return UpdateAskOutOfRound, nil
	case m.askDelivered == round:
		return UpdateAskAlreadyDelivered, nil
	case m.claim.UpdateTaskedAt != nil && m.owedWrite != nil:
		return UpdateAskAlreadyDelivered, fmt.Errorf("the mark of the ask of round %s that reached the role waits on a claim write the store has not taken", round)
	case m.claim.UpdateTaskedAt != nil:
		return UpdateAskAlreadyDelivered, nil
	case m.claim.UpdateSignalledAt != nil:
		return UpdateAskAnswered, nil
	case m.claim.PassedOverByRound():
		return UpdateAskSessionEnded, nil
	}
	delivered, err := publish(ctx)
	if err != nil {
		return 0, err
	}
	if !delivered {
		return UpdateAskUndelivered, nil
	}
	at := m.deps.Clock.Now()
	m.claim.UpdateTaskedAt = &at
	err = m.persist(context.WithoutCancel(ctx))
	if m.refusal != nil {
		m.askDelivered = round
		return UpdateAskDelivered, nil
	}
	return UpdateAskDelivered, err
}

func (m *Machine) askHeld() error {
	if err := m.rereadWait(); err != nil {
		return fmt.Errorf("%w: %w", ErrMachineBusy, err)
	}
	if until, waits := m.writesWait(); waits {
		return fmt.Errorf("%w: %w", ErrMachineBusy, writesHeldUntil(until))
	}
	return nil
}

func writesHeldUntil(at time.Time) error {
	return wait.Until(at, fmt.Sprintf("its claim writes are held after a claim write the store refused, until %s",
		at.UTC().Format(time.RFC3339)))
}

func (c Claim) Launched() bool { return c.Generation > 0 }

func (c Claim) Unstarted() bool {
	return c.State == StateQueued && !c.Launched() && c.LastStartRow == 0
}

func (c Claim) UnfinishedLaunch() bool {
	return c.Locator == nil && slices.Contains(live, c.State)
}

func sameSocketOwner(before, after Claim) bool {
	return before.OwnerRevision == after.OwnerRevision && before.Token == after.Token && before.Generation == after.Generation &&
		before.Session == after.Session && before.SessionFile == after.SessionFile &&
		before.Locator != nil && reflect.DeepEqual(before.Locator, after.Locator) &&
		before.Handoff == nil && after.Handoff == nil && !after.Over && !after.StopHolds() &&
		bytes.Equal(before.BootTokenHash, after.BootTokenHash) && reflect.DeepEqual(before.BoundHarness, after.BoundHarness)
}

func (c *Claim) acceptsHelloPermit(p *runtime.HelloPermit) bool {
	return c.Handoff == nil && (p == nil && c.BoundHarness == nil ||
		p != nil && (!p.Incumbent || c.BoundHarness == nil) && p.Claim == c.Token && p.Generation == c.Generation && p.PinOwner(c.OwnerRevision))
}

func (m *Machine) acceptHello(hello StreamHello) bool {
	if !m.claim.acceptsHelloPermit(hello.Permit) {
		return false
	}
	// A queued Hello can outlive its socket. Serialize only the in-memory
	// identity change with the launcher, never logging or enrollment I/O.
	var keyChanged bool
	if !hello.Permit.Use(m.claim.Token, m.claim.Generation, func() {
		if hello.AgentSecrets == nil && m.claim.Locator != nil && (hello.Permit != nil || m.deps.Secrets != nil) {
			m.identity = &heldIdentity{incarnation: m.claim.Locator.Incarnation, permit: hello.Permit, withoutSecrets: true}
			m.enrollmentSent = false
			return
		}
		if hello.AgentSecrets == nil || m.claim.Locator == nil {
			return
		}
		keyChanged = m.pinHelloKey(m.claim.Locator.Incarnation, hello.AgentSecrets.Thumbprint)
		if m.deps.Secrets == nil {
			return
		}
		identity := *hello.AgentSecrets
		if e := m.claim.Enrollment; e != nil && e.Incarnation == m.claim.Locator.Incarnation {
			identity.PodToken = ""
		}
		m.identity = &heldIdentity{incarnation: m.claim.Locator.Incarnation, AgentSecretsIdentity: identity, permit: hello.Permit}
		m.enrollmentSent = false
	}) {
		return false
	}
	if hello.AgentSecrets == nil && (hello.Permit != nil || m.deps.Secrets != nil) {
		m.stopRegistration()
	}
	if keyChanged {
		m.log.Warn("supervise: agent-secrets: a later hello of the same process names another key; the one that the first hello named stays",
			"incarnation", m.claim.Locator.Incarnation, "first", m.helloKey.thumbprint, "named", hello.AgentSecrets.Thumbprint)
	}
	return true
}

// HarnessCommitment uses a distinct input from the boot registry. A prior
// command, a locator, or the stored commitment never suffices as a bearer.
func HarnessCommitment(h runtime.HarnessHandoff, token string) []byte {
	return HashBootToken(fmt.Sprintf("prepared-launch\x00%q/%q/%q/%q/%x/%s", h.Target.Claim,
		h.Target.Incarnation, h.Launcher, h.Command, h.Credential, token))
}

// AwaitHarness authorizes one readiness acknowledgement, never a stream or a
// claim update. The client must redial after the launcher records the result.
func (c Claim) AwaitHarness(raw string, owners runtime.HarnessStarts) *runtime.HelloPermit {
	if !c.MatchesHarness(raw) || owners == nil {
		return nil
	}
	h := c.Handoff
	if !h.Fresh && (h.Session != c.Session || h.SessionFile != c.SessionFile || h.Session == "" && h.SessionFile == "") {
		return nil
	}
	proof := owners.WatchStartingHarness(*h)
	if proof.Admit == nil || proof.Terminal || !proof.Current() {
		return nil
	}
	return &runtime.HelloPermit{Claim: c.Token, Generation: c.Generation, Revoked: proof.Revoked, Admit: proof.Admit, AdmitContext: proof.AdmitContext}
}

func (c Claim) MatchesHarness(token string) bool {
	h := c.Handoff
	return h != nil && c.BoundHarness == nil && token != "" && c.State == StateLaunching && !c.Over && !c.StopHolds() &&
		c.Locator == nil && len(c.CapabilityHash) == 0 && len(c.BootTokenHash) == 0 &&
		h.Target.Claim == c.Token && h.Target.Sandbox != nil && h.Target.Sandbox.Generation == c.Generation &&
		subtle.ConstantTimeCompare(h.Commitment, HarnessCommitment(*h, token)) == 1
}

// RecoverHarness runs on a re-presented Hello, never from the claim alone.
func (m *Machine) RecoverHarness(ctx context.Context, token string) error {
	if !m.mu.TryLock() {
		return ErrMachineBusy
	}
	defer m.unlock()
	if m.evicted.Load() || m.rereadOwed != "" || m.claim.Handoff == nil || !m.Published().MatchesHarness(token) {
		return runtime.ErrHarnessUnconfirmed
	}
	if m.harnessReadback {
		// A lost commit reply can leave this process holding the pending
		// handoff while the database already contains the bound launcher.
		row, found, err := ReadAfterSocketWrite(ctx, &m.deps, m.claim)
		if err != nil || !found || row.PendingEnrollment != nil || row.Over || row.StopHolds() {
			return errors.Join(runtime.ErrHarnessUnconfirmed, err)
		}
		if row.Handoff != nil {
			if !row.MatchesHarness(token) || !SameClaimOwner(row, m.claim) {
				return runtime.ErrHarnessUnconfirmed
			}
			m.harnessReadback = false
		} else {
			h := m.claim.Handoff
			owners, ok := m.deps.Runtime.(runtime.HarnessOwners)
			if !ok || row.Token != m.claim.Token || row.Generation != m.claim.Generation || row.Slot() != m.claim.Slot() ||
				row.Project != m.claim.Project || row.Tree != m.claim.Tree || row.Issue != m.claim.Issue ||
				row.Session != m.claim.Session || row.SessionFile != m.claim.SessionFile ||
				!reflect.DeepEqual(row.BoundHarness, h) || !reflect.DeepEqual(row.Locator, &h.Target) ||
				!bytes.Equal(row.BootTokenHash, HashBootToken(token)) {
				return runtime.ErrHarnessUnconfirmed
			}
			valid := owners.HarnessOwner(*h)
			if valid == nil || !valid() || ctx.Err() != nil {
				return runtime.ErrHarnessUnconfirmed
			}
			m.giveBackHeld()
			m.rebuild(ctx, row)
			m.harnessReadback = false
			m.publish()
			return nil
		}
	}
	return m.commitHarness(ctx, token)
}

// RecoverStoppedHarness consumes a final authenticated refusal left by a
// launcher that could not reconnect while it was waiting for the first Hello.
// The marker supplies identity only. A current report must prove the outcome.
func (m *Machine) RecoverStoppedHarness(ctx context.Context) error {
	if !m.mu.TryLock() {
		return ErrMachineBusy
	}
	defer m.unlock()
	c := m.claim
	h := c.Handoff
	owners, ok := m.deps.Runtime.(runtime.HarnessOwners)
	if !ok || ctx.Err() != nil || m.evicted.Load() || m.rereadOwed != "" || m.wake != nil || c.Over || c.StopHolds() ||
		c.State != StateLaunching || c.Locator != nil || c.BoundHarness != nil || len(c.BootTokenHash) != 0 || len(c.CapabilityHash) != 0 ||
		h == nil || h.Target.Sandbox == nil || h.Target.Claim != c.Token || h.Target.Sandbox.Generation != c.Generation ||
		h.Preparation == "" || h.Previous == nil || h.Previous.Sandbox == nil || c.Generation == ^uint64(0) {
		return runtime.ErrHarnessUnconfirmed
	}
	if _, held := m.pauseHolds(); held {
		return runtime.ErrHarnessUnconfirmed
	}
	if until, waits := m.writesWait(); waits {
		return writesHeldUntil(until)
	}
	proof := owners.WatchHarness(*h)
	if !proof.Terminal || !proof.Current() {
		return runtime.ErrHarnessUnconfirmed
	}
	if receipt := proof.Recovery; receipt != nil {
		failedGeneration := c.Generation
		if proof.Unsent {
			prior := h.RetryOf
			if !h.Held || prior == nil || prior.Generation+1 != c.Generation || prior.Command != receipt.PriorCommand ||
				prior.Preparation != receipt.PriorPreparation || prior.Receipt != receipt.Receipt || prior.Receipt.ID != h.Preparation {
				return runtime.ErrHarnessUnconfirmed
			}
			failedGeneration = prior.Generation
		}
		if h.Held != proof.Unsent || h.Fresh || h.Session != c.Session || h.SessionFile != c.SessionFile || c.Session == "" && c.SessionFile == "" ||
			receipt.Claim != c.Token || receipt.FailedGeneration != failedGeneration || receipt.PodUID != h.Target.Sandbox.PodUID ||
			receipt.LauncherID != h.Launcher || receipt.Credential != h.Credential || receipt.Receipt.StoppedGeneration != h.Previous.Sandbox.Generation ||
			receipt.Receipt.ID == "" || receipt.Receipt.Harness.Validate() != nil || receipt.Revoked != proof.Revoked {
			return runtime.ErrHarnessUnconfirmed
		}
		return m.launchTries(ctx, launchTry{sessionKept: true, recoveringHarness: true, restart: h, terminal: &proof,
			harnessContext: func(base context.Context) context.Context { return runtime.WithHarnessRecovery(base, receipt) }}, nil)
	}
	if proof.Fresh && (!h.Fresh || h.Held || c.Role != claim.RoleController || c.Session != "" || c.SessionFile != "") {
		return runtime.ErrHarnessUnconfirmed
	}
	// No previous child is running. Never send a second stop or manufacture
	// a default worker when the launcher cannot supply the previous program.
	m.previous, m.claim.Handoff = nil, nil
	m.claim.LastStartFailure, m.claim.LastStartFailureAt = "prepared launch ended before confirmation", m.deps.Clock.Now()
	guarded := runtime.WithHarnessRetirement(ctx, proof.Current)
	if !proof.Fresh {
		return m.fail(guarded, m.launchFailureCause(runtime.ErrHarnessUnconfirmed), m.claim.LastStartFailure)
	}
	m.recordStartFailure(guarded, runtime.ErrFreshHarnessRefused)
	if m.chargeLaunch(runtime.OutcomeLaunchFailed) {
		return m.exhaust(guarded, m.launchFailureCause(runtime.ErrFreshHarnessRefused), m.claim.LastStartFailure)
	}
	if until, full := m.launchFailuresFull(); full {
		return m.waitOutLaunchFailures(guarded, until, noEnd, true, false)
	}
	if err := m.putClaim(guarded); err != nil {
		m.claim = c
		return errors.Join(runtime.ErrHarnessUnconfirmed, err)
	}
	return m.launchTries(ctx, launchTry{sessionKept: true, charged: true}, nil)
}

func (m *Machine) commitHarness(ctx context.Context, token string) error {
	owners, ok := m.deps.Runtime.(runtime.HarnessOwners)
	if !ok || !m.claim.MatchesHarness(token) || ctx.Err() != nil {
		return runtime.ErrHarnessUnconfirmed
	}
	valid := owners.HarnessOwner(*m.claim.Handoff)
	if valid == nil || !valid() {
		return runtime.ErrHarnessUnconfirmed
	}
	ctx = runtime.WithHarnessRetirement(ctx, valid)
	pending := m.claim
	loc := pending.Handoff.Target
	// A commit may have reached storage even when its answer or ownership
	// was lost. Every restored reader must still prove this exact command.
	m.claim.BoundHarness = pending.Handoff
	m.claim.Locator, m.claim.Start, m.claim.Handoff = &loc, StartWork{}, nil
	m.claim.BootTokenHash = HashBootToken(token)
	// A refused or uncertain transaction must not publish the candidate,
	// arm a replacement timer, or enqueue an unconditional repair write.
	c := m.stored()
	var err error
	carried := m.carriesPending()
	if carried {
		err = m.putClaimAndDelivery(ctx, c, *m.claim.Pending)
	} else {
		err = m.writeClaim(ctx, func(ctx context.Context) (bool, error) { return m.deps.Store.PutClaim(ctx, c) })
	}
	if err != nil || ctx.Err() != nil || !valid() {
		m.harnessReadback = err == nil || errors.Is(err, pg.ErrCommitOutcomeUnknown)
		m.claim = pending
		return errors.Join(runtime.ErrHarnessUnconfirmed, err, ctx.Err())
	}
	m.harnessReadback = false
	if carried {
		m.wroteCarried()
	} else {
		m.confirmWork(c.WorkAdvance)
		m.rowState = c.State
	}
	m.leftPodRoundAt(loc)
	m.armBoot()
	m.publish()
	m.settleOwedWrite(ctx, "")
	m.recorded(ctx, nil)
	return nil
}

func (m *Machine) StartedBy(ctx context.Context, row int64, task *RequestDeliver) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "StartedBy"
	if err := m.rereadWait(); err != nil {
		return err
	}
	if row <= m.claim.LastStartRow {
		return m.releaseHeld(ctx, row, task)
	}
	m.claim.LastStartRow = row
	if err := m.persist(ctx); err != nil {
		return err
	}
	return m.releaseHeld(ctx, row, task)
}

func (m *Machine) releaseHeld(ctx context.Context, row int64, task *RequestDeliver) error {
	if p := m.claim.Pending; p != nil && task != nil && m.supersedes(*p, *task) {
		m.log.Info("supervise: the start's own task supersedes the held task; installing the replacement before releasing the claim lock",
			"row", row, "held", p.ID, "heldGeneration", p.Generation, "heldEntry", p.Entry,
			"generation", task.Generation, "entry", task.Entry)
		return m.queue(ctx, storetext.Strings(*task))
	}
	return m.sendPending(ctx)
}

func (m *Machine) EntryGiven(ctx context.Context, role claim.Role, entry int64) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "EntryGiven"
	if err := m.rereadWait(); err != nil {
		return err
	}
	if entry <= m.claim.GivenEntryOf(role) {
		return nil
	}
	if other := m.claim.otherRole(role); other != "" {
		m.claim.RoleEntries = m.claim.RoleEntries.with(other, RoleEntry{Given: entry, Served: m.claim.RoleEntries[other].Served})
		return m.persist(ctx)
	}
	m.claim.GivenEntry = entry
	if p := m.claim.Pending; p != nil && p.Entry == entry && p.Role == "" {
		m.claim.Handshake = m.claim.Handshake.queued(entry, p.Generation, p.QueuedAt).confirmed(*p)
	}
	return m.persist(ctx)
}

func (c Claim) ServingRun() uint64 {
	return serving(c.Pending, deliveredRun, c.ServingGeneration, c.ServingGeneration != 0, c.openRoundHoldsTask())
}

func (c Claim) ServingEntry(role claim.Role) int64 {
	served := c.servedEntryOf(role)
	return serving(c.pendingOf(role), deliveredEntry, served, served != 0, c.openRoundHoldsTask())
}

func (c Claim) ServingAt(generation uint64, at phase.Phase, role claim.Role) (run uint64, entry int64) {
	if p := c.Pending; c.ServingGeneration == 0 && (p == nil || (p.ConfirmedAt.IsZero() && p.DeliveredAt.IsZero())) {
		if !HoldsTaskOf(p, generation, at) {
			return 0, 0
		}
		if c.pendingOf(role) == nil {
			return p.Generation, c.servedEntryOf(role)
		}
		return p.Generation, p.Entry
	}
	return c.ServingRun(), c.ServingEntry(role)
}

func HoldsTaskOf(pending *Delivery, generation uint64, at phase.Phase) bool {
	return HoldsTask(pending) && pending.Generation == generation && pending.Phase == at
}

func (c Claim) ServingCheck() CheckLook {
	return serving(c.Pending, deliveredCheckLook, c.ServingCheckLook, c.servedAnything(), c.openRoundHoldsTask())
}

func (c Claim) ServingRetro() RetroRun {
	retired := c.ServingRetroRun
	if c.Pending != nil && (c.Pending.takenAsPhase() || c.Pending.takenAsLook()) {
		retired = 0
	}
	return serving(c.Pending, deliveredRetroRun, retired, c.servedAnything(), c.openRoundHoldsTask())
}

func (d Delivery) takenAsPhase() bool { return d.Phase != "" && !d.ConfirmedAt.IsZero() }

func (d Delivery) takenAsLook() bool { return d.CheckLook != (CheckLook{}) && !d.ConfirmedAt.IsZero() }

func (c Claim) servedAnything() bool {
	return c.ServingGeneration != 0 || c.ServedEntry != 0 || c.ServingCheckLook != (CheckLook{}) || c.ServingRetroRun != 0
}

func deliveredRun(d Delivery) uint64 { return d.Generation }

func deliveredEntry(d Delivery) int64 { return d.Entry }

func deliveredCheckLook(d Delivery) CheckLook { return d.CheckLook }

func deliveredRetroRun(d Delivery) RetroRun { return d.RetroRun }

func serving[T comparable](pending *Delivery, carried func(Delivery) T, retired T, servedOlder, held bool) T {
	var none T
	if pending == nil {
		return retired
	}
	value := carried(*pending)
	if value == none {
		return retired
	}
	if !pending.ConfirmedAt.IsZero() {
		return value
	}
	if !servedOlder && (!pending.DeliveredAt.IsZero() || (!pending.Prompted && !held)) {
		return value
	}
	return retired
}

func (m *Machine) Claim() Claim {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rereadOwed != "" {
		return copyClaim(m.Published())
	}
	return m.current()
}

// Decided returns once the decision the machine is in, if any, has ended.
func (m *Machine) Decided() {
	m.mu.Lock()
	defer m.mu.Unlock()
}

// SendReportReturn tells only the session still working under the report's process launch.
func (m *Machine) SendReportReturn(ctx context.Context, issue string, generation uint64, session string, send func() error) error {
	if !m.mu.TryLock() {
		return ErrMachineBusy
	}
	defer m.mu.Unlock()
	c := &m.claim
	if m.evicted.Load() || c.Issue != issue || c.Session != session || c.Generation != generation ||
		c.Locator == nil || !slices.Contains(live, c.State) || m.processGone || !c.ProcessEndedAt().IsZero() {
		return nil
	}
	if m.rereadOwed != "" {
		return wait.Errorf("the report return waits for the record of claim %s to be read again", c.Token)
	}
	if err := m.HoldsItsSession(ctx); err != nil {
		var refusal claim.Refusal
		if errors.As(err, &refusal) {
			return nil
		}
		return err
	}
	return send()
}

func (m *Machine) View() ClaimView {
	p := m.view.Load()
	v := p.ClaimView
	v.Claim = copyClaim(v.Claim)
	if p.WakeWaiting != nil {
		v.WakeWaiting = &WakeWaiting{Kind: p.WakeWaiting.Kind, At: p.due()}
	}
	return v
}

func (m *Machine) Published() Claim {
	return m.view.Load().Claim
}

// TaskWorkerKey returns proof only for the exact live process and conversation the caller read.
func (m *Machine) TaskWorkerKey(seen Claim) string {
	v := m.view.Load()
	c := v.Claim
	if m.evicted.Load() || v.Stopping || c.ProcessGone || !c.ProcessEndedAt().IsZero() ||
		c.Token != seen.Token || c.Session != seen.Session || c.Generation != seen.Generation ||
		c.Locator == nil || seen.Locator == nil || c.Locator.Incarnation != seen.Locator.Incarnation ||
		v.workerPermit.Displaced() || !v.workerKeyExpires.After(m.deps.Clock.Now()) {
		return ""
	}
	return v.workerKey
}

func (m *Machine) SignOffLaunchOwed() bool {
	p := m.view.Load()
	c := p.Claim
	if !c.SignOffMarked() || !slices.Contains(unready, c.State) {
		return false
	}
	return c.State != StateQueued || c.BootRelaunchOwed
}

func (m *Machine) BootRelaunchOwed() bool {
	c := m.Published()
	return c.BootRelaunchOwed || c.UnfinishedLaunch()
}

func (m *Machine) WaitingWake() *WaitingWake {
	p := m.view.Load()
	if p.WakeWaiting == nil {
		return nil
	}
	return &WaitingWake{Claim: p.Token, Issue: p.Issue, Role: p.Role, Kind: p.WakeWaiting.Kind, At: p.due()}
}

type RegistrationWatch struct {
	Claim              claim.Token
	Incarnation        string
	Deadline           time.Time
	LaunchFailureLimit int
}

func (m *Machine) RegistrationWatch() (RegistrationWatch, bool) {
	p := m.view.Load()
	return p.registration, p.watching
}

func (m *Machine) AwaitsPod() (*runtime.Locator, time.Time) {
	view := m.view.Load()
	return cloneLocator(view.AwaitsPod), view.AwaitsPodSince
}

// AwaitsReports says that the pod AwaitsPod names refused the start only for the unsent reports it keeps.
func (m *Machine) AwaitsReports() bool {
	return m.view.Load().awaitsReports
}

// LaunchParkedAt says that the claim still has this generation and that its launch only waits for its next try,
// whatever it waits for; WakeWaiting names only some of these waits.
func (m *Machine) LaunchParkedAt(generation uint64) bool {
	view := m.view.Load()
	return view.launchParked && view.Claim.Generation == generation
}

func (m *Machine) RegisteredPods() RegisteredPods {
	return m.view.Load().RegisteredPods.clone()
}

func (m *Machine) Deciding() Event {
	m.decidingMu.Lock()
	defer m.decidingMu.Unlock()
	return m.deciding
}

func (m *Machine) decide(ev Event) {
	m.decidingMu.Lock()
	defer m.decidingMu.Unlock()
	m.deciding = ev
}

func (m *Machine) current() Claim {
	c := copyClaim(m.claim)
	c.Compacting = m.compacting != nil
	c.ProcessGone = m.processGone
	c.AwaitsPod, c.AwaitsPodSince = nil, time.Time{}
	if awaited := m.awaitsPod; awaited != nil {
		c.AwaitsPod, c.AwaitsPodSince = cloneLocator(&awaited.pod), awaited.since
	}
	c.RegisteredPods = m.registeredPods.clone()
	return c
}

func StoredClaim(c Claim) Claim {
	c.Pending, c.Compacting, c.ProcessGone, c.AwaitsPod, c.AwaitsPodSince, c.RegisteredPods =
		nil, false, false, nil, time.Time{}, RegisteredPods{}
	return c
}

func (m *Machine) publish() {
	view := &publishedView{ClaimView: ClaimView{Claim: m.current(), Stopping: m.stopping},
		awaitsReports: m.awaitsPod != nil && m.awaitsPod.forReports, key: m.helloKey, launchParked: m.launchMet()}
	if w := m.pacedWake(); w != nil {
		view.place, view.WakeWaiting = w.place, &WakeWaiting{Kind: w.kind}
	} else if m.waitsOutLaunchFailures() {
		view.until, view.WakeWaiting = m.relaunch.until, &WakeWaiting{Kind: WakeLaunchHeld}
	}
	if a, watching := m.timers[TimerRegistration]; watching && m.claim.Locator != nil {
		view.registration, view.watching = RegistrationWatch{Claim: m.claim.Token, Incarnation: m.claim.Locator.Incarnation,
			Deadline: a.due, LaunchFailureLimit: m.deps.Limits.LaunchFailures}, true
	}
	if r := m.claimedPodRegistration(); r != nil {
		view.workerKey, view.workerKeyExpires, view.workerPermit = r.thumbprint, r.expires, r.permit
	}
	m.view.Store(view)
}

func (m *Machine) pacedWake() *wake {
	if w := m.wake; w != nil && w.pause == 0 && w.park == nil {
		return w
	}
	return nil
}

type publishedView struct {
	workerKey        string
	workerKeyExpires time.Time
	workerPermit     *runtime.HelloPermit

	ClaimView
	place        *wakepace.Place
	until        time.Time
	registration RegistrationWatch
	watching     bool

	awaitsReports bool
	key           helloKey
	launchParked  bool
}

func (p *publishedView) due() time.Time {
	if p.place == nil {
		return p.until
	}
	return p.place.Estimate()
}

func (m *Machine) stoppingProcess() func() {
	m.stopping = true
	if m.refusal == nil {
		m.publish()
	}
	return func() { m.stopping = false }
}

func (m *Machine) unlock() {
	if m.evicted.Load() {
		m.section = ""
		m.unlockAndWakePodRound()
		return
	}
	if m.refusal != nil {
		m.settleRefusal(m.worker())
	}
	m.armWindowEnd()
	m.armPauseOwedRetry()
	m.armRestoredResult()
	m.endRefreshLane()
	m.endPodPark()
	m.endPodLoad()
	m.endLoggedWake()
	var tellKeyReady func(claim.Token)
	token := m.claim.Token
	if m.rereadOwed == "" {
		m.publish()
		if r := m.claimedPodRegistration(); r != nil && r.wakeTask &&
			(m.claim.State == StateReady || m.claim.State == StateIdle) && m.TaskWorkerKey(m.claim) != "" {
			r.wakeTask = false
			tellKeyReady = m.deps.TaskWorkerKeyReady
		}
	}
	m.decide(nil)
	m.section = ""
	callback := m.quiescentLocked()
	m.unlockAndWakePodRound()
	if tellKeyReady != nil {
		tellKeyReady(token)
	}
	if callback != nil {
		callback(m)
	}
}

func (m *Machine) unlockAndWakePodRound() {
	due, issue := m.podRoundWakeDue, m.claim.Issue
	m.podRoundWakeDue = false
	m.mu.Unlock()
	if due {
		m.deps.PodRoundWanted(issue)
	}
}

func ClaimOver(c *Claim) bool { return c.State == StateQueued && c.Over }

func overMoved(m *Machine, ctx context.Context, _ Event) error {
	return m.rereadOver(ctx)
}

func (m *Machine) rereadOver(ctx context.Context) error {
	reading, cancel := m.bounded(ctx)
	stored, found, err := m.deps.Store.ReadClaim(reading, m.claim.Token)
	cancel()
	switch {
	case err != nil:
		m.claim.Over = false
		return fmt.Errorf("read the over mark of claim %s after its issue moved; the claim is taken as not over: %w", m.claim.Token, err)
	case found:
		m.claim.Over = stored.Over
	}
	return nil
}

func (m *Machine) evictableLocked() bool {
	return ClaimOver(&m.claim) && !m.retroKeepsTurn() && m.relaunch == nil && m.owedWrite == nil && !m.unsaved && m.rereadOwed == "" && m.goroutines == 0
}

func (m *Machine) retroKeepsTurn() bool {
	return m.pacedRetro && (m.taskStartLet != nil || m.wake != nil && m.wake.taskStart)
}

func (m *Machine) quiescentLocked() func(*Machine) {
	if !m.evicted.Load() && m.evictableLocked() {
		return m.onQuiescent
	}
	return nil
}

func (m *Machine) finishGoroutine() {
	m.mu.Lock()
	m.goroutines--
	m.idle.Broadcast()
	callback := m.quiescentLocked()
	m.mu.Unlock()
	if callback != nil {
		callback(m)
	}
}

func (m *Machine) OnQuiescent(callback func(*Machine)) {
	m.mu.Lock()
	m.onQuiescent = callback
	m.mu.Unlock()
}

func (m *Machine) Evict() bool {
	if !m.mu.TryLock() {
		published := m.Published()
		if ClaimOver(&published) && m.evictionWaiting.CompareAndSwap(false, true) {
			go m.retryEvictionAfterUnlock()
		}
		return false
	}
	defer m.mu.Unlock()
	if m.evicted.Load() {
		return true
	}
	if !m.evictableLocked() {
		return false
	}
	m.evicted.Store(true)
	m.dropOwedWorkerEvents(errEvictedWithOwedEvents)
	return true
}

func (m *Machine) retryEvictionAfterUnlock() {
	m.mu.Lock()
	callback := m.quiescentLocked()
	m.evictionWaiting.Store(false)
	m.mu.Unlock()
	if callback != nil {
		callback(m)
	}
}

func (m *Machine) OnDurableState(callback func(Claim, ClaimState)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onDurableState = callback
}

func (m *Machine) report(c Claim, state ClaimState) {
	if m.onDurableState != nil {
		m.onDurableState(c, state)
	}
}

func (m *Machine) durableWrite(ctx context.Context, state ClaimState, write func(context.Context) error) error {
	if err := write(ctx); err != nil {
		m.oweDurableState(state)
		return err
	}
	m.report(copyClaim(m.claim), state)
	return nil
}

const turnStartedLine = "supervise: a turn started"

const turnEndedLine = "supervise: a turn ended"

func (m *Machine) logTurn(line, delivery string, attrs ...any) {
	if delivery != "" {
		attrs = append([]any{"delivery", delivery}, attrs...)
	}
	m.log.Info(line, append([]any{"generation", m.claim.Generation}, attrs...)...)
}

func (m *Machine) startTurn(delivery string) {
	m.clearTurnUndo()
	m.claim.LastTurnStart = m.deps.Clock.Now()
	m.turnsDelivery, m.turnStartRead = delivery, true
	m.logTurn(turnStartedLine, delivery)
	m.restoredDoubt.due = time.Time{}
	m.disarm(TimerRestoredResult)
}

func (m *Machine) endTurn() {
	m.logTurn(turnEndedLine, m.turnsDelivery)
	m.turnsDelivery, m.turnStartRead = "", false
}

func (m *Machine) disownTurn() {
	if m.claim.Pending.ConfirmedAt.IsZero() {
		m.turnsDelivery = ""
	}
}

func (m *Machine) Wait() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx.Err() != nil {
		m.stopRegistration()
	}
	for m.goroutines > 0 || m.registrationEvents.Load() > 0 {
		m.idle.Wait()
	}
}

func (m *Machine) fence(ctx context.Context, ev Event) (bool, error) {
	pending := m.claim.Pending
	switch ev := ev.(type) {
	case RuntimeObservation:
		held := ""
		if m.claim.Locator != nil {
			held = m.claim.Locator.Incarnation
		}
		if got := ev.Observation.Locator.Incarnation; held == "" || got != held {
			m.dropStale("RuntimeObservation", "incarnation", got, held)
			return false, nil
		}
	case StreamHello:
		if ev.Generation != m.claim.Generation {
			m.dropStale("StreamHello", "generation", fmt.Sprint(ev.Generation), fmt.Sprint(m.claim.Generation))
			return false, nil
		}
		if m.launchRecordsNoProcess() {
			ev.Permit.Retire()
			m.dropStale("StreamHello", "process", fmt.Sprint(ev.Generation), "none")
			return false, nil
		}
	case StreamAnswered:
		if ev.Generation < m.sessionFrom || ev.Generation > m.claim.Generation {
			m.dropStale("StreamAnswered", "generation", fmt.Sprint(ev.Generation),
				fmt.Sprintf("%d..%d", m.sessionFrom, m.claim.Generation))
			return false, nil
		}
	case StreamTurnStart:
		if ev.Generation != 0 && ev.Generation != m.claim.Generation {
			m.dropStale("StreamTurnStart", "generation", fmt.Sprint(ev.Generation), fmt.Sprint(m.claim.Generation))
			return false, nil
		}
		if ev.Again && m.claim.State != StateReady {
			return false, nil
		}
		if ev.DeliveryID != "" && (pending == nil || pending.ID != ev.DeliveryID || m.replaced == ev.DeliveryID) {
			m.dropStale("StreamTurnStart", "delivery", ev.DeliveryID, pendingID(pending))
			return false, nil
		}
	case StreamTurnEnd:
		sentBy := m.turnEndGeneration(ev)
		if m.turnEndTaken.took(sentBy, ev.Number) {
			m.log.Info("supervise: the shim sent again a turn end this claim's machine has taken; it ends no later turn",
				"turnEnd", ev.Number, "state", m.claim.State)
			m.ackTurnEnd(ctx, sentBy, ev.Number)
			return false, nil
		}
		if ev.Number != 0 && sentBy < m.claim.Generation {
			m.log.Info("supervise: a turn end of a run this claim has left ends no turn of the run it runs now",
				"turnEnd", ev.Number, "sentBy", sentBy, "generation", m.claim.Generation, "state", m.claim.State)
			m.ackTurnEnd(ctx, sentBy, ev.Number)
			return false, nil
		}
	case StreamPromptResult:
		earlier := ev.Generation != 0 && ev.Generation != m.claim.Generation
		if pending == nil || pending.ID != ev.DeliveryID || m.replaced == ev.DeliveryID || earlier {
			m.dropStale("StreamPromptResult", "delivery", ev.DeliveryID, pendingID(pending))
			return false, nil
		}
	case StreamLateRefusal:
		if send := m.send; ev.unawaited() && ev.SendID != "" && send != nil && send.request == ev.SendID {
			early := ev
			m.refusedEarly = &early
			m.log.Info("supervise: a refusal of the send in flight came before the send's outcome; the outcome reads it",
				"delivery", ev.DeliveryID, "send", ev.SendID, "outcome", string(ev.Outcome))
			return false, nil
		}
		superseded := ev.ConnSequence != 0 && ev.ConnSequence < m.markedThrough
		named := pending != nil && pending.MarkedBy != "" && pending.ID == ev.DeliveryID
		pendingNamed := pending != nil && pending.ID == ev.DeliveryID && (!ev.unawaited() || ev.Unanswered || m.refusesHeldSend(ev))
		issued := pending != nil && pending.ID == ev.DeliveryID && m.issuedUnanswered(ev.DeliveryID, ev.SendID)
		if pending == nil || superseded || !(named || pendingNamed || issued || m.takesBackConfirmed(ev)) {
			m.dropStale("StreamLateRefusal", "delivery", ev.DeliveryID, pendingID(pending))
			return false, nil
		}
	case PromptAcked:
		m.notePrompt(ev.DeliveryID, ev.SendID, false)
		return m.fenceOutcome(ctx, "PromptAcked", ev.Generation, ev.DeliveryID, ev.send, false)
	case PromptRefused:
		m.notePrompt(ev.DeliveryID, ev.SendID, false)
		return m.fenceOutcome(ctx, "PromptRefused", ev.Generation, ev.DeliveryID, ev.send, errors.Is(ev.Err, errSendAnswered))
	case Timer:
		a, ok := m.timers[ev.Kind]
		if !ok || a.seq != ev.Seq || ev.Generation != m.claim.Generation || a.deliveryID != ev.DeliveryID ||
			(timesADelivery(ev.Kind) && pendingID(pending) != ev.DeliveryID) {
			m.dropStale("Timer", "timer", fmt.Sprintf("%s#%d", ev.Kind, ev.Seq), fmt.Sprintf("%s#%d", ev.Kind, a.seq))
			return false, nil
		}
		delete(m.timers, ev.Kind)
	case RequestRegister:
		if pass, err := m.fenceRequest("register", ev.Generation, ev.Session); !pass {
			if errors.Is(err, claim.SameAgentRefusal) {
				m.markRollEdge(ev)
			}
			return false, err
		}
		if m.launchRecordsNoProcess() {
			m.log.Warn("supervise: refused a registration: the launch at its generation records no process",
				"generation", ev.Generation, "session", ev.Session)
			return false, &RefusedError{State: m.claim.State, Request: "register", Reason: "the launch records no process"}
		}
		return true, nil
	case RequestReady:
		return m.fenceRequest("ready", ev.Generation, ev.Session)
	case RequestExit:
		return m.fenceRequest("exit", ev.Generation, ev.Session)
	case PodUpdateSignalled:
		return m.fenceRequest("ready_for_update", ev.Generation, ev.Session)
	case NewTriesSpent:
		if ev.Generation != m.claim.Generation {
			m.dropStale("NewTriesSpent", "generation", fmt.Sprint(ev.Generation), fmt.Sprint(m.claim.Generation))
			return false, nil
		}
	case CompactEnded:
		if !m.ownsCompaction(ev.Generation) {
			if lost := m.lostCompaction; lost != nil && lost.generation == ev.Generation {
				ended := ev
				lost.ended = &ended
			}
			m.log.Warn("supervise: the compaction's end reached a claim that no longer holds it; the claim was not given back and sent nothing",
				"generation", ev.Generation, "claimGeneration", m.claim.Generation, "state", m.claim.State)
			return false, ErrCompactProcessGone
		}
	}
	return true, nil
}

func timesADelivery(kind TimerKind) bool {
	switch kind {
	case TimerTurn, TimerPromptRetry, TimerRestoredResult:
		return true
	default:
		return false
	}
}

func (m *Machine) fenceOutcome(ctx context.Context, event string, generation uint64, deliveryID string, send *sending, unsent bool) (bool, error) {
	current := m.send
	if current == nil {
		current = m.lastSend
	}
	if send != nil && current != nil && send != current {
		m.dropStale(event, "send", deliveryID, current.id)
		return false, nil
	}
	own := m.send != nil && m.send.id == deliveryID && m.send.generation == generation
	failed := own && m.send.failed
	answered := (own && m.send.resulted) || (m.send == nil && send != nil && send == m.lastSend && send.resulted)
	if own {
		m.send = nil
	}
	forgotUnsent := unsent && !own
	p := m.claim.Pending
	ran := p != nil && p.ID == deliveryID && !p.ConfirmedAt.IsZero() && p.Ran
	if !answered && !ran && !forgotUnsent && generation == m.claim.Generation && pendingID(p) == deliveryID {
		return true, nil
	}
	if own {
		m.helloDuringSend = false
		if failed && pendingID(p) == deliveryID {
			return false, nil
		}
		return false, m.sendPending(ctx)
	}
	switch {
	case generation != m.claim.Generation:
		m.dropStale(event, "generation", fmt.Sprint(generation), fmt.Sprint(m.claim.Generation))
	case ran:
		m.dropStale(event, "result", deliveryID, "ran")
	case answered:
		m.dropStale(event, "answered", deliveryID, pendingID(p))
	case forgotUnsent:
		m.dropStale(event, "answered", deliveryID, pendingID(p))
	default:
		m.dropStale(event, "delivery", deliveryID, pendingID(p))
	}
	return false, nil
}

func (m *Machine) fenceRequest(request string, generation uint64, session string) (bool, error) {
	return fenceClaimRequest(&m.claim, request, generation, session)
}

func (m *Machine) fenceAgentRequest(ev Event) (bool, error) {
	switch request := ev.(type) {
	case RequestRegister:
		repeated := m.opened(request.Generation, request.Session) && m.registerOwed != request.Generation
		return !request.Launcher || !repeated, nil
	case RequestReady:
		repeated := SaidReady(m.claim.State) && m.readyOwed != request.Generation
		if request.Launcher && (repeated || !m.opened(request.Generation, request.Session)) {
			return false, nil
		}
		return m.fenceRequest("ready", request.Generation, request.Session)
	case RequestExit:
		return m.fenceRequest("exit", request.Generation, request.Session)
	case PodUpdateSignalled:
		return m.fenceRequest("ready_for_update", request.Generation, request.Session)
	case RequestDeliver:
		if request.ClaimGeneration == 0 {
			return true, nil
		}
		if request.ClaimGeneration != m.claim.Generation {
			return false, fmt.Errorf("deliver for %s at generation %d, the claim is at %d: %w",
				request.Claim, request.ClaimGeneration, m.claim.Generation, claim.StaleGeneration)
		}
		if !SaidReady(m.claim.State) {
			return false, &RefusedError{State: m.claim.State, Request: "deliver",
				Reason: "the ready session for this delivery has ended"}
		}
	}
	return true, nil
}

func fenceClaimRequest(c *Claim, request string, generation uint64, session string) (bool, error) {
	if generation != c.Generation {
		return false, fmt.Errorf("%s for %s at generation %d, the claim is at %d: %w",
			request, c.Token, generation, c.Generation, claim.StaleGeneration)
	}
	if c.Session != "" && !c.HoldsSession(session) {
		return false, fmt.Errorf("%s for %s as session %q, the claim resumes %q: %w",
			request, c.Token, session, c.Session, claim.SameAgentRefusal)
	}
	return true, nil
}

func RetiredRegistrationRefusal(c *Claim, generation uint64, session string) (error, bool) {
	if !ClaimOver(c) {
		return nil, false
	}
	if pass, err := fenceClaimRequest(c, "register", generation, session); !pass {
		return err, true
	}
	return retiredRequestRefusal(c, onRegister, "register"), true
}

func retiredRequestRefusal(c *Claim, kind eventKind, request string) error {
	r, ok := table[key{c.State, kind}]
	if !ok || r.ignore == "" {
		return fmt.Errorf("the %s request of a claim that is over has no refusal in the transition table", request)
	}
	return &RefusedError{State: c.State, Request: request, Reason: r.ignore}
}

func (m *Machine) markRollEdge(ev RequestRegister) {
	if m.claim.SessionFile != "" || m.deps.PluginContract <= 0 || ev.PluginContract >= m.deps.PluginContract ||
		m.claim.Generation == m.claim.AgentResumeGeneration || m.refusedEarlierRelease == m.claim.Generation {
		return
	}
	m.refusedEarlierRelease = m.claim.Generation
	m.log.Warn("supervise: refused the registration of a process an earlier release started for a claim with a session and no file; its end is charged nothing",
		"session", m.claim.Session, "registeringSession", ev.Session, "pluginContract", ev.PluginContract,
		"daemonContract", m.deps.PluginContract, "generation", m.claim.Generation)
}

func (m *Machine) launchRecordsNoProcess() bool {
	return m.claim.State == StateLaunching && m.claim.Locator == nil
}

func (m *Machine) dropStale(event, fence, got, held string) {
	seen := event + "/" + fence + "/" + got
	if m.stale[seen] {
		return
	}
	m.stale[seen] = true
	m.log.Warn("supervise: dropped a stale event", "event", event, "fence", fence, "got", got, "held", held)
}

func (m *Machine) launch(ctx context.Context, cause string) error {
	return m.launchAfter(ctx, false, false, false, nil, cause)
}

func (m *Machine) launchAfter(ctx context.Context, charged, exempt, requested bool, place *wakepace.Place, cause string) error {
	retryingEnded := !requested && m.claim.DeathCharged && !m.claim.ProcessEndedAt().IsZero()
	return m.launchGated(ctx, charged, exempt, requested, place, cause, retryingEnded)
}

func (m *Machine) launchGated(ctx context.Context, charged, exempt, requested bool, place *wakepace.Place, cause string, retryingEnded bool) error {
	if m.deps.TaskClaim != nil {
		exact, err := m.deps.TaskClaim(ctx, m.claim.Token)
		if err != nil {
			return err
		}
		if exact {
			c := m.claim
			// A task's start request makes an exact claim's launches. An architect whose exit left its issue
			// nothing open has no task to start it, so its run of unproductive exits launches it again.
			unproductive := c.Role == claim.RoleArchitect && c.ArchitectExitStep == ArchitectExitRelaunch
			asked := requested && c.Role == claim.RoleArchitect && c.Start.Generation != 0 && !c.ProcessEndedAt().IsZero()
			if !unproductive && !asked || c.Pending != nil && c.Pending.TaskLaunch != nil {
				return nil
			}
			if c.Start.Generation != 0 {
				if err := m.startHolds(ctx, c.Start); err != nil {
					return err
				}
			}
		}
	}
	if m.relaunch != nil && m.relaunch.report != (ReportWait{}) {
		m.relaunch = nil
	}
	again := func(ctx context.Context) error {
		return m.launchGated(ctx, charged, exempt, false, nil, cause, retryingEnded)
	}
	if err := m.checkLaunch(ctx); err != nil {
		return m.relaunchRefused(ctx, m.pluginRelaunch.waitsUnder(), again, err)
	}
	m.launchCheckWaiting = false
	if left, err := m.startLeftWhileParked(ctx, m.pluginRelaunch.waitsUnder(), again); left {
		return err
	}
	if until, full := m.launchFailuresFull(); full {
		return m.waitOutLaunchFailures(ctx, until, cause, charged, exempt)
	}
	if m.deps.RetireBoundReports != nil && m.claim.Launched() {
		retired, err := m.deps.RetireBoundReports(ctx, m.current())
		if err != nil {
			return m.retryLaunchAtProbe(ctx, m.pluginRelaunch.waitsUnder(), again, err)
		}
		if retired.Waiting != (ReportWait{}) {
			return m.waitForReport(ctx, retired.Waiting, again)
		}
		if retryingEnded && retired.WasBound {
			start, err := m.deps.ReadReportRetryStart(ctx, m.current())
			if err == nil {
				err = m.launchWorkStands(ctx, start, true)
			}
			switch {
			case errors.Is(err, ErrStartLeft):
				return m.endCompletedReportLaunch(ctx, err)
			case err != nil:
				return m.retryLaunchAtProbe(ctx, m.pluginRelaunch.waitsUnder(), again, err)
			}
		}
	}
	return m.reserveWake(ctx, exempt, place, func(ctx context.Context) error {
		return m.launchNow(ctx, charged, exempt, requested, cause)
	}, again)
}

func (m *Machine) endCompletedReportLaunch(ctx context.Context, err error) error {
	if m.claim.Locator == nil {
		return m.startLeft(ctx, err)
	}
	if !m.claim.ProcessEndedAt().IsZero() {
		m.claim.Start = StartWork{}
		m.claim.endSignOffMark()
		return errors.Join(err, m.ended(ctx, exitEnd, releaseAfter))
	}
	return err
}

func relaunchAfterReport(m *Machine, ctx context.Context, ev Event) error {
	settled := ev.(ReportSettled)
	if waiting := m.relaunch; waiting != nil {
		report := waiting.report
		if report == (ReportWait{}) || report.Run != settled.Run || report.Generation != settled.Generation ||
			!settled.Retired && report.Receipt != settled.Receipt {
			return nil
		}
		return relaunchAgain(m, ctx, ev)
	}
	if slices.Contains(live, m.claim.State) && m.claim.DeathCharged && m.claim.Generation == settled.Generation && !m.claim.ProcessEndedAt().IsZero() {
		return relaunchRecordedDeath(m, ctx, RecordedDeath{Claim: settled.Claim, Generation: settled.Generation})
	}
	return nil
}

func (m *Machine) startLeftWhileParked(ctx context.Context, kind WakeKind, again func(context.Context) error) (bool, error) {
	if m.claim.Locator != nil || (m.claim.State != StateLaunching && !m.claim.BootRelaunchOwed) {
		return false, nil
	}
	start := m.claim.Start
	switch err := m.launchWorkStands(ctx, start, false); {
	case err == nil:
		return false, nil
	case errors.Is(err, ErrStartLeft):
		return true, m.startLeft(ctx, err)
	default:
		return true, m.startReadFailed(ctx, kind, again, "supervise: the read of the phase of the start this launch waited for failed; trying the launch again at the probe interval", start, err)
	}
}

func (m *Machine) launchWorkStands(ctx context.Context, start StartWork, requireWork bool) error {
	err := ErrStartLeft
	if !requireWork || start != (StartWork{}) {
		err = m.startHolds(ctx, start)
	}
	if !errors.Is(err, ErrStartLeft) {
		return err
	}
	holds, readErr := m.pendingWorkHolds(ctx)
	if readErr != nil {
		return readErr
	}
	if holds {
		p := m.claim.Pending
		m.log.Info("supervise: the launch this start waited for is of work its issue has left, but the claim holds a task of work its issue still holds; the launch goes on for that task",
			"error", err, "delivery", p.ID, "phase", string(p.Phase), "generation", p.Generation)
		return nil
	}
	return err
}

func (m *Machine) startReadFailed(ctx context.Context, kind WakeKind, again func(context.Context) error, line string, start StartWork, err error) error {
	m.log.Warn(line, "phase", string(start.Phase), "generation", start.Generation, "error", err)
	return m.retryLaunchAtProbe(ctx, kind, again, err)
}

func (m *Machine) pendingWorkHolds(ctx context.Context) (bool, error) {
	p := m.claim.Pending
	if !HoldsWork(p) || !p.ConfirmedAt.IsZero() {
		return false, nil
	}
	drop, err := m.pendingDrop(ctx, *p)
	return err == nil && drop == keepsTask, err
}

func (m *Machine) startLeft(ctx context.Context, err error) error {
	m.log.Info("supervise: the launch this start waited for is of work its issue has left; ending the claim's session with no process started", "error", err)
	m.claim.Start = StartWork{}
	m.claim.endSignOffMark()
	m.askEnd(daemonAsked("end", "the work its start waited for has left its issue"))
	return errors.Join(err, m.ended(ctx, daemonEnd, stopOwed))
}

func (m *Machine) launchNow(ctx context.Context, charged, exempt, requested bool, cause string) error {
	if pause, holds := m.pauseHolds(); holds && m.claim.Locator != nil {
		run := func(ctx context.Context) error {
			return m.launchNow(ctx, charged, exempt, requested, cause)
		}
		return m.pauseGate(ctx, &wake{kind: m.pluginRelaunch.waitsUnder(), state: m.claim.State,
			paid: true, ran: true, run: run, again: run, pluginMark: m.takePluginRelaunch()}, pause)
	}
	var harnessContext func(context.Context) context.Context
	var releaseHarness func()
	if preflight, ok := m.deps.Runtime.(runtime.HarnessPreflighter); ok && m.claim.Locator != nil && !m.processGone {
		var err error
		harnessContext, releaseHarness, err = preflight.PrepareHarnessStart(ctx, *m.claim.Locator, m.claim.Generation+1, m.harnessBackend)
		if err != nil {
			m.claim.LastStartFailure, m.claim.LastStartFailureAt = storetext.FarSideError(err.Error()), m.deps.Clock.Now()
			return errors.Join(err, m.persist(ctx))
		}
	}
	var serving *Claim
	if releaseHarness != nil {
		snapshot := Claim{Generation: m.claim.Generation, Locator: cloneLocator(m.claim.Locator), Session: m.claim.Session, SessionFile: m.claim.SessionFile}
		serving = &snapshot
	}
	intent := m.pluginRelaunch
	waiting, awaits, credentialWaits, credentialSince := m.podRoundWaiting, m.awaitsPod, m.credentialWaits, m.credentialSince
	if serving == nil {
		m.commitPluginRelaunch()
		m.awaitRecord(m.letGo(ctx, cause))
	} else {
		m.takePluginRelaunch()
	}
	m.awaitsPod, m.credentialSince = awaits, credentialSince
	m.refusedEarlierRelease = 0
	return m.launchTries(ctx, launchTry{intent: intent, charged: charged, exempt: exempt, requested: requested, waiting: waiting,
		stopFirst: stopsFirst(cause) && releaseHarness == nil, credentialWaits: credentialWaits,
		harnessContext: harnessContext, releaseHarness: releaseHarness, serving: serving, endCause: cause}, nil)
}

func (m *Machine) harnessBackend(ctx context.Context) (runtime.Backend, error) {
	if specs, ok := m.deps.Specs.(interface {
		HarnessBackend(context.Context, Claim) (runtime.Backend, error)
	}); ok {
		return specs.HarnessBackend(ctx, m.claim)
	}
	spec, err := m.deps.Specs.SpawnSpec(ctx, m.claim)
	return spec.Backend, err
}

type launchTry struct {
	intent                                                 *pluginIntent
	charged, exempt, requested, waiting, stopFirst, review bool
	credentialWaits                                        int
	sessionKept                                            bool
	nativeTaskStartBinding                                 string
	harnessContext                                         func(context.Context) context.Context
	recoveringHarness                                      bool
	restart                                                *runtime.HarnessHandoff
	terminal                                               *runtime.HarnessObservation
	releaseHarness                                         func()
	serving                                                *Claim
	endCause                                               string
	leaving                                                *leavingSession
}

var ErrLaunchWaits = wait.New("the launch waits for what its spec reads to catch up")

// ErrTaskStartPaced says the wake pacing holds the task process start: the claim keeps its place as a waiting
// launch wake, and at its turn the wake asks the roster (Deps.TaskStartDue) to start it.
var ErrTaskStartPaced = wait.New("the task process start waits for its turn in the wake pacing")

var ErrNoReviewPullRequest = errors.New("a reviewer reviews only commits the record holds")

var ErrReviewPullRequestWaits = fmt.Errorf("the reviewer waits for a recorded pull request: %w", ErrLaunchWaits)

func (m *Machine) firstMessageWaits(ctx context.Context) (bool, error) {
	if m.deps.FirstMessageKeepEnds == nil {
		return false, nil
	}
	ends, err := m.deps.FirstMessageKeepEnds(ctx, m.current())
	if err != nil || ends.IsZero() {
		return false, err
	}
	return m.deps.Clock.Now().Before(ends), nil
}

func (m *Machine) reviewRefusal(ctx context.Context, err error) error {
	switch waits, read := m.firstMessageWaits(ctx); {
	case read != nil:
		return errors.Join(err, read)
	case waits:
		return fmt.Errorf("%w: %w", err, ErrReviewPullRequestWaits)
	}
	return err
}

const reviewPullRequestRetry = 30 * time.Second

type AssignedHeadMoved struct{ Refusal string }

func (e *AssignedHeadMoved) Error() string { return e.Refusal }

const launchWaitsLine = "supervise: the launch waits for what its spec reads; trying it again after retryAfter, charging nothing"

const podFailedLine = "supervise: the pod of the issue failed this launch; the failure counts for the pod and is charged to no agent, and the launch is tried again after retryAfter"

type podGrant struct {
	token string
	hold  *podHold
}

func (m *Machine) launchTries(ctx context.Context, l launchTry, granted *podGrant) (err error) {
	var beforeRestart Claim
	if l.restart != nil {
		beforeRestart = copyClaim(m.claim)
		if !l.recoveringHarness || l.terminal == nil || !l.terminal.Terminal || !l.terminal.Current() ||
			m.claim.Handoff != l.restart || m.claim.Generation != l.restart.Target.Sandbox.Generation ||
			m.claim.Session != l.restart.Session || m.claim.SessionFile != l.restart.SessionFile {
			if granted != nil {
				m.podStartFailed(granted.hold)
			}
			return runtime.ErrHarnessUnconfirmed
		}
	} else if m.claim.Handoff != nil {
		return runtime.ErrHarnessUnconfirmed
	}
	starting, started := m.startable(ctx)
	defer started()
	var parked bool
	defer func() {
		if !parked && l.releaseHarness != nil {
			l.releaseHarness()
		}
	}()
	defer func() {
		if err != nil && !errors.Is(err, ErrStartStopped) && errors.Is(context.Cause(starting), ErrStartStopped) {
			err = errors.Join(err, ErrStartStopped)
		}
	}()
	stopAsked := false
	for {
		var token string
		var hold *podHold
		if granted != nil && l.serving == nil && l.restart == nil {
			token, hold, granted = granted.token, granted.hold, nil
		} else {
			if l.restart != nil {
				if granted != nil {
					hold, granted = granted.hold, nil
				} else if hold, parked = m.askPod(starting, l, ""); parked {
					return nil
				}
				m.previous = cloneLocator(l.restart.Previous)
			}
			if l.serving != nil {
				if granted != nil {
					hold, granted = granted.hold, nil
				} else if hold, parked = m.askPod(starting, l, ""); parked {
					return nil
				}
				if m.claim.Generation != l.serving.Generation || m.claim.Locator == nil ||
					l.serving.Locator == nil || m.claim.Locator.Incarnation != l.serving.Locator.Incarnation ||
					m.claim.Session != l.serving.Session || m.claim.SessionFile != l.serving.SessionFile || m.processGone {
					m.podStartFailed(hold)
					return runtime.ErrHarnessUnconfirmed
				}
				*l.serving = copyClaim(m.claim)
				m.previous = cloneLocator(l.serving.Locator)
				if l.intent != nil {
					m.claim.PluginRelaunchFor = l.intent.contract
				}
			}
			if !l.sessionKept && m.leaving == nil {
				leaving := m.replacedSession(starting, l.exempt)
				l.sessionKept = leaving == nil
				if l.serving == nil {
					m.leaving = leaving
				} else {
					l.leaving = leaving
				}
			}
			var err error
			token, err = m.writeTry(starting, l, false)
			if m.owedWrite == nil {
				m.leaving = nil
			}
			if err != nil {
				if l.serving != nil {
					m.podStartFailed(hold)
					return m.keepHarnessServing(ctx, &l, err)
				}
				return err
			}
			if l.charged && l.serving == nil {
				if left, err := m.startLeftWhileParked(ctx, l.intent.waitsUnder(), m.launchFromTop(l)); left {
					return err
				}
			}
			if pause, holds := m.pauseHolds(); holds {
				m.podStartFailed(hold)
				m.retireHarnessServing(ctx, &l)
				return m.pauseHeldTry(starting, l, pause)
			}
			if l.serving == nil && l.restart == nil {
				if hold, parked = m.askPod(starting, l, token); parked {
					return nil
				}
			}
			if l.stopFirst {
				l.stopFirst, stopAsked = false, true
				if err := m.stopPrevious(starting); err != nil {
					m.log.Warn("supervise: the runtime did not confirm the stop of the running process this launch replaces; its start waits that process out",
						"generation", m.claim.Generation, "error", err)
				}
			}
		}
		m.markStartGeneration()
		launching := starting
		if l.harnessContext != nil {
			launching = l.harnessContext(starting)
		}
		previous := l.serving
		provisional := previous != nil || l.recoveringHarness
		var finishBoot func(bool)
		bootCommitted := false
		var handoff *runtime.HarnessHandoff
		var restartWritten bool
		if provisional {
			launching = runtime.WithHarnessHandoff(launching, func(h runtime.HarnessHandoff) error {
				if handoff != nil || h.Target.Claim != m.claim.Token || h.Target.Sandbox == nil ||
					h.Target.Sandbox.Generation != m.claim.Generation || h.Target.Validate() != nil {
					return runtime.ErrHarnessUnconfirmed
				}
				h.Previous = cloneLocator(m.previous)
				if previous != nil {
					h.Previous = cloneLocator(previous.Locator)
				}
				h.Fresh = h.Fresh && l.leaving != nil && previous != nil && previous.Session != ""
				if !h.Fresh {
					h.Session, h.SessionFile = m.claim.Session, m.claim.SessionFile
				}
				if h.Agent && !h.Fresh && h.Conversation == "" {
					h.Conversation = h.Session
				}
				if recovery := runtime.HarnessRecoveryFrom(launching); recovery != nil {
					if !h.Held || h.Preparation != recovery.Receipt.ID || recovery.FailedGeneration+1 != m.claim.Generation ||
						recovery.PriorCommand == "" || recovery.PriorPreparation == "" || recovery.Credential != h.Credential ||
						h.Previous == nil || h.Previous.Sandbox == nil || h.Previous.Sandbox.Generation != recovery.Receipt.StoppedGeneration {
						return runtime.ErrHarnessUnconfirmed
					}
					h.RetryOf = &runtime.HarnessPredecessor{Command: recovery.PriorCommand, Preparation: recovery.PriorPreparation,
						Generation: recovery.FailedGeneration, Receipt: recovery.Receipt}
				}
				h.Commitment = HarnessCommitment(h, token)
				handoff = &h
				if previous != nil {
					return nil // The stopped-owner transaction publishes this marker.
				}
				publication := starting
				if l.restart != nil {
					if !l.terminal.Current() || h.Launcher != l.restart.Launcher || h.Credential != l.restart.Credential ||
						l.terminal.Unsent && (h.Command != l.restart.Command || h.RetryOf == nil || l.restart.RetryOf == nil || *h.RetryOf != *l.restart.RetryOf) ||
						h.Preparation != l.terminal.Recovery.Receipt.ID || !h.Held || h.Target.Sandbox.PodUID != l.restart.Target.Sandbox.PodUID {
						return runtime.ErrHarnessUnconfirmed
					}
					publication = runtime.WithHarnessRetirement(starting, l.terminal.Current)
				}
				m.claim.Handoff = handoff
				if err := m.putClaim(publication); err != nil {
					restartWritten = errors.Is(err, pg.ErrCommitOutcomeUnknown)
					return errors.Join(runtime.ErrHarnessUnconfirmed, err)
				}
				restartWritten = true
				m.signalLaunchWritten()
				return nil
			})
		}
		if allow := m.deps.AllowHarnessBoot; provisional && allow != nil {
			owner, generation := m.claim.Token, m.claim.Generation
			launching = runtime.WithHarnessBoot(launching, func(permit runtime.HarnessBoot) func() {
				stop := context.AfterFunc(starting, func() { permit.Finish(false) })
				release := allow(owner, generation, HashBootToken(token), permit)
				finishBoot = func(committed bool) {
					permit.Finish(stop() && starting.Err() == nil && committed)
					release()
				}
				return func() {} // The machine now owns the registry entry.
			})
		}
		var publicationRefused, retirementChanged error
		if previous != nil {
			attempted := false
			launching = runtime.WithHarnessCredential(launching, func(ctx context.Context) error {
				if attempted {
					return runtime.ErrHarnessUnconfirmed
				}
				attempted = true
				if retirementChanged = runtime.CheckHarnessRetirement(ctx); retirementChanged != nil {
					return retirementChanged
				}
				if _, sandbox := m.deps.Runtime.(runtime.HarnessOwners); sandbox && handoff == nil {
					return runtime.ErrHarnessUnconfirmed
				}
				m.claim.Handoff = handoff
				candidate := m.claim
				finish := m.stageHarnessServing(ctx, &l)
				retirement := m.awaitingRecord
				method := m.claimWriteMethod()
				err := runtime.CheckHarnessRetirement(ctx)
				if err == nil {
					err = m.putClaim(ctx)
				}
				if errors.Is(err, runtime.ErrHarnessRetirementChanged) && !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
					finish(false)
					// Roll back the staged release but keep the attempted generation
					// until readback distinguishes preservation from held recovery.
					m.claim = candidate
					retirementChanged = err
					return err
				}
				finish(true)
				if err != nil {
					if errors.Is(err, pg.ErrCommitOutcomeUnknown) {
						retirementChanged = errors.Join(runtime.ErrHarnessUnconfirmed, err)
						return retirementChanged
					}
					if writeFailureOf(err) != WriteRefused {
						return m.claimWriteFailed(method, err)
					}
					m.leaving = nil
					m.awaitRecord(retirement)
					m.claim.Handoff = nil
					m.claim.BootTokenHash, m.claim.CapabilityHash = nil, nil
					m.claim.LastStartFailure, m.claim.LastStartFailureAt = storetext.FarSideError(err.Error()), m.deps.Clock.Now()
					writing, cancel := m.bounded(context.WithoutCancel(starting))
					defer cancel()
					publicationRefused = m.failLaunch(writing, err, "the replacement credential could not be recorded")
					m.refusedWrite(method, err)
					return publicationRefused
				}
				if retirementChanged = runtime.CheckHarnessRetirement(ctx); retirementChanged != nil {
					return retirementChanged
				}
				m.signalLaunchWritten()
				return nil
			})
		}
		fresh := l.leaving != nil
		loc, way, specRepository, err := m.start(launching, token, l, nil)
		if finishBoot != nil {
			if err != nil {
				finishBoot(false)
			} else {
				defer func() { finishBoot(bootCommitted) }()
			}
		}
		if retirementChanged != nil {
			resolved := errors.As(err, new(*runtime.HarnessStartRecovery)) ||
				fresh && previous != nil && previous.Role == claim.RoleController && errors.Is(err, runtime.ErrFreshHarnessRefused)
			if !errors.Is(retirementChanged, runtime.ErrHarnessRetirementChanged) ||
				errors.Is(retirementChanged, pg.ErrCommitOutcomeUnknown) || !resolved {
				err = errors.Join(retirementChanged, err)
			}
		}
		m.recordCutStartWithoutProcess(starting, err)
		if errors.Is(err, runtime.ErrProcessStartStopped) || errors.Is(err, runtime.ErrReportsWait) {
			err = errors.Join(ErrLaunchWaits, err)
		}
		if starting.Err() != nil && previous != nil && errors.Is(context.Cause(starting), context.DeadlineExceeded) {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(starting), m.deps.Timeouts.Boot)
			defer cancel()
			starting = ctx
		}
		if l.releaseHarness != nil {
			l.releaseHarness()
			l.releaseHarness = nil
		}
		l.harnessContext = nil
		if !errors.Is(err, runtime.ErrAwaitingPodRound) {
			m.awaitsPod = nil
		}
		m.claim.LeakCheckCause = ""
		if starting.Err() == nil {
			m.claim.LeakCheckCause = storetext.FarSideText(runtime.LeakCheckCause(err))
		}
		if err == nil {
			m.retireHarnessServing(ctx, &l)
			m.previous = nil
			m.stopUnconfirmed = false
			m.leftTreeWaitLogged = ""
			m.credentialSince = time.Time{}
			if handoff != nil {
				if m.claim.Handoff == nil || loc.Sandbox == nil || loc.Claim != handoff.Target.Claim ||
					loc.Incarnation != handoff.Target.Incarnation || *loc.Sandbox != *handoff.Target.Sandbox {
					return runtime.ErrHarnessUnconfirmed
				}
				m.claim.WorkingRepository = m.workingRepository(starting, loc, specRepository)
				profile := m.launchProfiles.Load()
				m.claim.LaunchProfile = profile.profile
				m.claim.SessionRun.Backend, m.claim.SessionRun.Role = profile.backend, m.claim.Role
				if err := m.commitHarness(starting, token); err != nil {
					return err
				}
				bootCommitted = true
				m.podStarted(hold, loc)
				if m.deps.LaunchStarted != nil {
					m.deps.LaunchStarted(m.current())
				}
				profile.recorded.Store(true)
				return nil
			}
			if provisional {
				m.claim.BootTokenHash = HashBootToken(token)
			}
			m.claim.Locator, m.claim.Start = &loc, StartWork{}
			m.claim.WorkingRepository = m.workingRepository(starting, loc, specRepository)
			profile := m.launchProfiles.Load()
			m.claim.LaunchProfile = profile.profile
			m.claim.SessionRun.Backend, m.claim.SessionRun.Role = profile.backend, m.claim.Role
			m.leftPodRoundAt(loc)
			m.armBoot()
			m.log.Info("supervise: launched", "generation", m.claim.Generation, "incarnation", loc.Incarnation,
				"resumed", way != wayNone, "resumedBy", string(way))
			m.podStarted(hold, loc)
			recorded := false
			if m.deps.LaunchStarted != nil {
				recorded = m.deps.LaunchStarted(m.current())
			}
			err := m.persist(starting)
			if recorded || err == nil {
				profile.recorded.Store(true)
			}
			return err
		}
		m.podStartFailed(hold)
		if l.restart != nil && !restartWritten && (starting.Err() != nil || !l.terminal.Current() || errors.Is(err, runtime.ErrHarnessUnconfirmed)) {
			m.claim, m.previous = beforeRestart, nil
			return errors.Join(runtime.ErrHarnessUnconfirmed, err)
		}
		if publicationRefused != nil {
			return errors.Join(publicationRefused, err)
		}
		var preserved *runtime.HarnessStartPreserved
		if l.serving != nil && errors.As(err, &preserved) && preserved.Previous.Claim == l.serving.Token &&
			preserved.Previous.Sandbox != nil && l.serving.Locator != nil && l.serving.Locator.Sandbox != nil &&
			preserved.Previous.Sandbox.PodUID == l.serving.Locator.Sandbox.PodUID &&
			preserved.Previous.Sandbox.Generation == l.serving.Locator.Sandbox.Generation {
			return m.keepHarnessServing(ctx, &l, err)
		}
		var recovery *runtime.HarnessStartRecovery
		if starting.Err() == nil && previous != nil && !errors.Is(err, runtime.ErrHarnessUnconfirmed) && errors.As(err, &recovery) && recovery.Claim == previous.Token &&
			recovery.PodUID != "" && recovery.PodUID == locatorPod(previous.Locator) && recovery.FailedGeneration == m.claim.Generation &&
			recovery.Receipt.StoppedGeneration == previous.Generation && recovery.LauncherID != "" &&
			recovery.Receipt.ID != "" && recovery.Receipt.Harness.Validate() == nil {
			m.retireHarnessServing(ctx, &l)
			m.claim.LastStartFailure, m.claim.LastStartFailureAt = storetext.FarSideError(err.Error()), m.deps.Clock.Now()
			m.logFarSideError(ctx, slog.LevelWarn, "supervise: the replacement failed after stop, resuming the session with its previous executable", err,
				"generation", m.claim.Generation, "version", recovery.Receipt.Harness.Version)
			l.recoveringHarness = true
			l.harnessContext = func(ctx context.Context) context.Context { return runtime.WithHarnessRecovery(ctx, recovery) }
			l.charged, l.stopFirst = false, false
			continue
		}
		if previous != nil && previous.Role == claim.RoleController && previous.Session != "" &&
			fresh &&
			errors.Is(err, runtime.ErrFreshHarnessRefused) && !errors.Is(err, runtime.ErrHarnessUnconfirmed) {
			m.retireHarnessServing(ctx, &l)
			m.previous = nil
			previous = nil
		} else if l.serving != nil {
			return m.keepHarnessServing(ctx, &l, errors.Join(runtime.ErrHarnessUnconfirmed, err))
		}
		if m.claim.Handoff != nil && errors.Is(err, runtime.ErrHarnessUnconfirmed) {
			return err
		}
		m.claim.Handoff = nil
		if previous != nil || errors.Is(err, runtime.ErrHarnessUnconfirmed) || errors.As(err, new(*runtime.HarnessStartRecovery)) || errors.As(err, new(*runtime.HarnessStartPreserved)) {
			m.claim.BootTokenHash, m.claim.CapabilityHash = nil, nil
			m.claim.LastStartFailure, m.claim.LastStartFailureAt = storetext.FarSideError(err.Error()), m.deps.Clock.Now()
			writing, cancel := m.bounded(context.WithoutCancel(ctx))
			defer cancel()
			return m.failLaunch(writing, err, "the recorded client replacement was not confirmed")
		}
		m.retireHarnessServing(ctx, &l)
		if starting.Err() != nil {
			if !stopAsked {
				m.stopUnconfirmed = true
			}
			m.log.Info("supervise: launch cut short; its context ended", "generation", m.claim.Generation, "error", err)
			return err
		}
		if runtime.HarnessRecoveryFrom(launching) != nil {
			m.claim.BootTokenHash, m.claim.CapabilityHash = nil, nil
			m.claim.LastStartFailure, m.claim.LastStartFailureAt = storetext.FarSideError(err.Error()), m.deps.Clock.Now()
			m.recordStartFailure(starting, err)
			return m.failLaunch(ctx, err, fmt.Sprintf("the previous harness could not resume its recorded session: %v", err))
		}
		if errors.Is(err, errForgetUnwritten) {
			return m.tryUnwritten(starting, l, err)
		}
		if errors.Is(err, errHoldUnanswered) {
			err = errors.Join(err, m.stopPrevious(starting))
			m.log.Warn("supervise: the store did not answer the session's hold; trying the launch again at the probe interval, charging nothing",
				"generation", m.claim.Generation, "error", err)
			m.relaunchAtProbe(l)
			return errors.Join(err, m.persist(starting))
		}
		if errors.Is(err, ErrNoReviewPullRequest) {
			err = m.reviewRefusal(starting, err)
		}
		m.claim.LastStartFailure, m.claim.LastStartFailureAt = storetext.FarSideError(err.Error()), m.deps.Clock.Now()
		var trouble *runtime.CredentialWaits
		if errors.As(err, &trouble) {
			return m.credentialRetry(ctx, starting, l, err, trouble)
		}
		if errors.As(err, new(*runtime.CredentialRefused)) {
			m.recordStartFailure(starting, err)
			return m.credentialRetry(ctx, starting, l, err, nil)
		}
		if errors.Is(err, runtime.ErrPreviousTreeInUse) || errors.Is(err, runtime.ErrSiblingInUse) {
			m.logFarSideError(ctx, slog.LevelWarn, "supervise: launch waits for a busy Sandbox", err,
				"generation", m.claim.Generation, "retryAfter", m.deps.Timeouts.Probe)
			m.relaunchAtProbe(l)
			return m.persist(starting)
		}
		if errors.Is(err, runtime.ErrLaunchOfLeftTree) {
			level := slog.LevelWarn
			if m.leftTreeWaitLogged == m.claim.Tree {
				level = slog.LevelDebug
			}
			m.leftTreeWaitLogged = m.claim.Tree
			m.logFarSideError(ctx, level, "supervise: launch waits: its issue left the tree the launch names", err,
				"generation", m.claim.Generation, "tree", m.claim.Tree, "retryAfter", m.deps.Timeouts.Probe)
			m.relaunchAtProbe(l)
			return m.persist(starting)
		}
		if errors.Is(err, ErrLaunchWaits) {
			err = errors.Join(err, m.stopPrevious(starting))
			delay := m.deps.Timeouts.Probe
			if errors.Is(err, ErrReviewPullRequestWaits) {
				delay = min(delay, reviewPullRequestRetry)
			}
			m.logFarSideError(ctx, slog.LevelWarn, launchWaitsLine, err, "generation", m.claim.Generation, "retryAfter", delay)
			m.relaunchAfter(l, delay)
			return errors.Join(err, m.persist(starting))
		}
		if errors.Is(err, runtime.ErrSessionStore) {
			return m.startWaitsForStore(starting, err, l.charged, l.exempt)
		}
		if errors.Is(err, runtime.ErrProjectReleased) {
			return m.startWaitsForRelease(starting, err, l.charged, l.exempt)
		}
		if errors.Is(err, runtime.ErrAwaitingPodRound) {
			return m.startWaitsForPodRound(starting, err, l.charged, l.exempt, l.waiting)
		}
		var tooLarge *runtime.PromptTooLarge
		if errors.As(err, &tooLarge) {
			return m.promptRefused(ctx, starting, err)
		}
		if errors.Is(err, runtime.ErrPodFailed) {
			m.recordStartFailure(starting, err)
			m.stopLetGo(starting, "the next try of its issue's pod")
			m.endCauseFailedStart(m.claim.LastStartFailure)
			m.credentialSince = time.Time{}
			m.logFarSideError(ctx, slog.LevelWarn, podFailedLine, err, "generation", m.claim.Generation, "retryAfter", m.deps.Timeouts.Probe)
			m.relaunchAtProbe(l)
			return m.persist(starting)
		}
		if !errors.Is(err, wait.ErrWaiting) {
			m.recordStartFailure(starting, err)
		}
		err = errors.Join(err, m.stopPrevious(starting))
		m.endCauseFailedStart(m.claim.LastStartFailure)
		spent := m.chargeLaunch(runtime.OutcomeLaunchFailed)
		m.credentialSince = time.Time{}
		m.logFarSideError(ctx, slog.LevelWarn, "supervise: launch failed", err,
			"generation", m.claim.Generation, "launchFailures", m.claim.Budgets.LaunchFailures, "limit", m.deps.Limits.LaunchFailures)
		if spent {
			return m.exhaustLaunch(ctx, err, fmt.Sprintf("launch failures ran out: %v", err))
		}
		if until, full := m.launchFailuresFull(); full {
			return errors.Join(err, m.waitOutLaunchFailures(starting, until, noEnd, true, l.exempt))
		}
		l.charged = true
		l.waiting = false
	}
}

func (m *Machine) heldTryWake(l launchTry, token string) *wake {
	held := &wake{kind: l.intent.waitsUnder(), state: m.claim.State, paid: true, ran: true, again: m.launchFromTop(l)}
	held.run = func(ctx context.Context) error {
		if held.park == nil {
			if l.serving != nil {
				return held.again(ctx)
			}
			return m.launchTries(ctx, l, nil)
		}
		return m.launchTries(ctx, l, &podGrant{token: token, hold: held.park})
	}
	return held
}

func (m *Machine) stopLetGo(ctx context.Context, waitsFor string) {
	if stopped := m.stopPrevious(ctx); stopped != nil {
		m.log.Warn("supervise: the runtime did not confirm the stop of the process this launch let go; the launch waits for "+waitsFor+" all the same",
			"generation", m.claim.Generation, "error", stopped)
	}
}

func (m *Machine) writeTry(starting context.Context, l launchTry, waited bool) (token string, err error) {
	if l.serving != nil {
		ClearEnrollment(&m.claim)
		m.claim.Locator, m.claim.WorkingRepository = nil, nil
	}
	if m.owedWrite != nil && m.owedWrite.startRefusal.binding != "" {
		if err := m.persist(starting); err != nil {
			return "", err
		}
	}
	m.claim.State, m.claim.BootRelaunchOwed = StateLaunching, false
	if m.claim.ArchitectExitStep == ArchitectExitRead {
		m.claim.ArchitectExitStep = ""
	}
	m.claim.StartOwedSince = m.claim.OwedStartSince()
	// A proven unconsumed attempt already owns its generation. Rotate only
	// its non-persisted boot secret and replace the commitment before sending.
	if l.restart == nil || !l.terminal.Unsent {
		m.claim.Generation++
	}
	m.nameStart()
	m.claim.NativeTaskStartBinding = l.nativeTaskStartBinding
	m.claim.CapabilityHash = nil
	if !m.claim.StartOwedSince.IsZero() {
		m.claim.StartOwedGeneration = m.claim.Generation
	} else {
		m.claim.StartOwedGeneration = 0
	}
	m.claim.Handoff, m.claim.BoundHarness = nil, nil
	token = rand.Text()
	if l.serving != nil || l.recoveringHarness {
		m.claim.BootTokenHash = nil
	} else {
		m.claim.BootTokenHash = HashBootToken(token)
	}

	m.claim.Failure, m.claim.FailureCause, m.claim.FailedAt, m.claim.PodEnd = "", "", time.Time{}, ""
	if m.claim.SessionRun.Profile == "" && (m.claim.Session != "" || m.claim.SessionFile != "") {
		m.claim.SessionRun.Profile = cmp.Or(m.claim.LaunchProfile, runtime.LegacyRoleProfile)
	}
	releaseStopped := m.claim.ProjectReleaseStopped
	m.claim.ProjectReleaseStopped = false
	if l.serving == nil && !l.recoveringHarness {
		if err = m.publishTry(starting); err != nil {
			m.claim.ProjectReleaseStopped = releaseStopped
			return "", m.tryUnwritten(starting, l, err)
		}
	}
	if l.charged && !waited {
		if err = m.backOff(starting); err != nil {
			return "", err
		}
	}
	return token, nil
}

func (m *Machine) publishTry(ctx context.Context) error {
	if err := m.persist(ctx); err != nil {
		return err
	}
	m.signalLaunchWritten()
	return nil
}

func (m *Machine) signalLaunchWritten() {
	m.pauseOwed = 0
	if m.launchWritten != nil {
		close(m.launchWritten)
		m.launchWritten = nil
	}
}

func (m *Machine) keepHarnessServing(ctx context.Context, l *launchTry, cause error) error {
	m.claim = copyClaim(*l.serving)
	if profile := m.launchProfiles.Load(); profile != nil && profile.generation > m.claim.Generation {
		m.launchProfiles.Store(profile.previous)
	}
	m.previous = nil
	m.stopUnconfirmed = false
	m.claim.LastStartFailure, m.claim.LastStartFailureAt = storetext.FarSideError(cause.Error()), m.deps.Clock.Now()
	m.watchAgain()
	writing, cancel := m.bounded(context.WithoutCancel(ctx))
	defer cancel()
	return errors.Join(cause, m.persist(writing))
}

func (m *Machine) retireHarnessServing(ctx context.Context, l *launchTry) {
	if l.serving == nil {
		return
	}
	finish := m.stageHarnessServing(ctx, l)
	finish(true)
}

// A revoked precommit hook guarantees rollback. All other write errors
// follow the existing refusal or uncertain-write handling. Never restore a
// potentially committed generation or its prior credentials.
func (m *Machine) stageHarnessServing(ctx context.Context, l *launchTry) func(bool) {
	prior, leaving, pending := m.previous, m.leaving, m.awaitingRecord
	advance, completed, carried := m.workAdvance, m.completedTask, m.carried
	unsaved, carryPending := m.unsaved, m.carryPending
	codex := l.serving.RecordedSessionBackend() == runtime.BackendCodex
	candidate := m.claim
	m.claim = copyClaim(*l.serving)
	m.claim.WorkRevision, m.claim.WorkRevisionOp, m.claim.CompletedPhase = candidate.WorkRevision, candidate.WorkRevisionOp, candidate.CompletedPhase
	after := m.prepareLetGo(ctx, l.endCause)
	m.leaving = l.leaving
	ended := m.claim.EndedWork
	retiredPending := m.claim.Pending
	candidate.WorkRevision, candidate.WorkRevisionOp, candidate.CompletedPhase = m.claim.WorkRevision, m.claim.WorkRevisionOp, m.claim.CompletedPhase
	m.claim = candidate
	m.claim.EndedWork = ended
	if pendingID(m.claim.Pending) == pendingID(retiredPending) {
		m.claim.Pending = retiredPending
	}
	m.awaitRecord(after)
	return func(commit bool) {
		if !commit {
			m.previous, m.leaving, m.awaitingRecord = prior, leaving, pending
			m.workAdvance, m.completedTask, m.carried = advance, completed, carried
			m.unsaved, m.carryPending = unsaved, carryPending
			m.claim = copyClaim(*l.serving)
			return
		}
		m.finishLetGo(codex)
		l.serving, l.leaving = nil, nil
	}
}

func (m *Machine) tryUnwritten(starting context.Context, l launchTry, err error) error {
	switch {
	case writeFailureOf(err) == WriteRefused:
		return m.clearRefused("the replacement of the controller's session", err)
	case errors.Is(err, errWritesWait):
		if m.previous != nil {
			m.stopUnconfirmed = true
			m.holdAfterRecord(afterRecord{stopPrevious: true})
		}
	default:
		err = errors.Join(err, m.stopPrevious(starting))
	}
	if starting.Err() == nil {
		m.log.Warn("supervise: the launch could not be written; trying it again at the probe interval",
			"generation", m.claim.Generation, "error", err)
		m.relaunchAtProbe(l)
	}
	return err
}

func (m *Machine) relaunchAtProbe(l launchTry) {
	m.relaunchAfter(l, m.deps.Timeouts.Probe)
}

func (m *Machine) relaunchAfter(l launchTry, delay time.Duration) {
	m.relaunchLater(delay, l.intent.waitsUnder(), m.launchFromTop(l))
}

func (m *Machine) launchFromTop(l launchTry) func(context.Context) error {
	return m.retryHolding(l.intent, func(ctx context.Context) error {
		return m.launchGated(ctx, l.charged, l.exempt, false, nil, noEnd, false)
	})
}

func (m *Machine) promptRefused(ctx, starting context.Context, refusal error) error {
	err := errors.Join(refusal, m.stopPrevious(starting))
	m.endCauseFailedStart(m.claim.LastStartFailure)
	m.log.Error("supervise: the role's system prompt is too large to launch; failing the claim, charging no launch failure",
		"generation", m.claim.Generation, "error", err, "launchFailures", m.claim.Budgets.LaunchFailures)
	return m.failLaunch(ctx, err, fmt.Sprintf("launch refused, charged no launch failure: %v", refusal))
}

func (m *Machine) failLaunch(ctx context.Context, err error, detail string) error {
	return errors.Join(err, m.fail(ctx, m.launchFailureCause(err), detail))
}

// ErrLaunchesRanOut marks the error of a start whose failure spent the claim's last launch.
var ErrLaunchesRanOut = errors.New("launch failures ran out")

type launchesRanOut struct{ error }

func (e launchesRanOut) Unwrap() error { return e.error }

func (launchesRanOut) Is(target error) bool { return target == ErrLaunchesRanOut }

func (m *Machine) exhaustLaunch(ctx context.Context, err error, detail string) error {
	return launchesRanOut{errors.Join(err, m.exhaust(ctx, m.launchFailureCause(err), detail))}
}

func (m *Machine) launchFailureCause(err error) FailureCause {
	cause := m.claim.PendingCause
	var moved *AssignedHeadMoved
	switch {
	case errors.As(err, &moved):
		cause = CauseAssignedHeadMoved
	case cause == "":
		cause = failureCause(runtime.OutcomeLaunchFailed)
	}
	return cause
}

func (m *Machine) startable(ctx context.Context) (context.Context, func()) {
	starting, cancel := context.WithCancelCause(ctx)
	m.startMu.Lock()
	m.cancelStart, m.cancelRow, m.startTree, m.startStopped, m.startGeneration = cancel, m.claim.LastStartRow, m.claim.Tree, false, 0
	m.startMu.Unlock()
	return starting, func() {
		m.startMu.Lock()
		m.cancelStart, m.startGeneration = nil, 0
		m.startMu.Unlock()
		cancel(nil)
	}
}

var ErrStartStopped = errors.New("a stop of the claim cut its start short")

func (m *Machine) stopStart(why string, cause error) bool {
	cut, _ := m.stopStartBefore(why, cause, 0, "", nil)
	return cut
}

// stopStartBefore cancels the start in flight unless it began from a later outbox row than row or attempt names
// another start. stands, where given, is judged under startMu right before the cancel, which a start takes to
// begin (startable): a start that began after the request was first judged, such as one in the tree its issue
// moved to, is cancelled only while the request still stands, and an error from stands cancels nothing.
func (m *Machine) stopStartBefore(why string, cause error, row int64, attempt string, stands func() error) (bool, error) {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	if m.cancelStart == nil {
		return false, nil
	}
	if row > 0 && row < m.cancelRow {
		m.log.Info("supervise: this end comes from an outbox row older than the start in flight, so that start goes on", "why", why,
			"row", row, "startRow", m.cancelRow)
		return false, nil
	}
	if m.namesAnotherStart(attempt) {
		m.log.Info("supervise: this end names a start other than the one in flight, so that start goes on", "why", why)
		return false, nil
	}
	if stands != nil {
		if err := stands(); err != nil {
			return false, err
		}
	}
	m.log.Info("supervise: cancelling the start in flight", "why", why)
	m.cancelStart(cause)
	m.startStopped = true
	return true, nil
}

func (m *Machine) stoppedAStart() bool {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	stopped := m.startStopped
	m.startStopped = false
	return stopped
}

const (
	sessionStoreRetry  = time.Minute
	sessionStoreReport = time.Hour
)

func (m *Machine) startWaitsForStore(ctx context.Context, cause error, charged, exempt bool) error {
	err := errors.Join(cause, m.stopPrevious(ctx))
	m.logFarSideError(ctx, slog.LevelError, "supervise: the session store could not answer this start; trying it again every minute, charging nothing",
		err, "generation", m.claim.Generation, "retry", sessionStoreRetry)
	m.tellStoreFault(cause)
	m.relaunchLater(sessionStoreRetry, WakeLaunch, func(ctx context.Context) error {
		return m.launchAfter(ctx, charged, exempt, false, nil, noEnd)
	})
	return errors.Join(err, m.persist(ctx))
}

func (m *Machine) startWaitsForRelease(ctx context.Context, cause error, charged, exempt bool) error {
	stopped := m.stopPrevious(ctx)
	m.log.Info("supervise: the project release holds every pod of the project; this start charges nothing and waits",
		"generation", m.claim.Generation, "retry", m.deps.Timeouts.Probe, "error", errors.Join(cause, stopped))
	m.relaunchLater(m.deps.Timeouts.Probe, WakeLaunch, func(ctx context.Context) error {
		return m.launchAfter(ctx, charged, exempt, false, nil, noEnd)
	})
	if failed := errors.Join(stopped, m.persist(ctx)); failed != nil {
		return errors.Join(cause, failed)
	}
	return wait.Routine(cause)
}

const podRoundRetry = time.Minute

const podRoundWaitLine = "supervise: this start waits for its pod's update round; trying it again every minute, charging nothing"

func (m *Machine) startWaitsForPodRound(ctx context.Context, cause error, charged, exempt, waiting bool) error {
	err := errors.Join(cause, m.stopPrevious(ctx))
	var refusal *runtime.AwaitingPodRound
	if !waiting || errors.As(cause, &refusal) && m.awaitsPod != nil && m.awaitsPod.reason != refusal.Reason {
		m.log.Warn(podRoundWaitLine, "generation", m.claim.Generation, "retry", podRoundRetry, "error", err)
	}
	m.relaunchLater(podRoundRetry, WakeLaunch, func(ctx context.Context) error {
		return m.launchAfter(ctx, charged, exempt, false, nil, noEnd)
	})
	m.podRoundWaiting = true
	if m.recordAwaitedPod(cause) {
		m.wantPodRound()
	}
	return errors.Join(err, m.persist(ctx))
}

// recordAwaitedPod records the pod whose update round the start waits for, and says whether that wait is new.
func (m *Machine) recordAwaitedPod(cause error) bool {
	prior := m.awaitsPod
	m.awaitsPod = nil
	var refusal *runtime.AwaitingPodRound
	if !errors.As(cause, &refusal) {
		return false
	}
	since := m.deps.Clock.Now()
	kept := prior != nil && locatorPod(&prior.pod) == locatorPod(&refusal.Pod)
	if kept {
		since = prior.since
	}
	m.awaitsPod = &podRoundWait{pod: refusal.Pod, since: since, reason: refusal.Reason, forReports: refusal.ForReports}
	return !kept
}

// wantPodRound asks for the decision of the issue's pod update round once the claim's next whole write lands
// and the lock is free, so that the decision reads that write and finds no decision of the claim running.
func (m *Machine) wantPodRound() {
	if m.deps.PodRoundWanted != nil && m.claim.Issue != "" {
		m.podRoundWakeOwed = true
	}
}

func (m *Machine) rowWritten(state ClaimState) {
	m.rowState = state
	m.confirmPodRegistration()
	if m.podRoundWakeOwed {
		m.podRoundWakeOwed = false
		m.podRoundWakeDue = true
	}
}

type podRoundWait struct {
	pod        runtime.Locator
	since      time.Time
	reason     string
	forReports bool
}

const credentialHoldRetry = time.Minute

const credentialHeldLine = "supervise: GitHub refused this launch's GitHub token; holding the launch, charging nothing, and trying it again after retryAfter"

const credentialWaitLine = "supervise: this launch's GitHub token could not be minted yet; trying it again after retryAfter, charging nothing"

func (m *Machine) credentialRetry(ctx, starting context.Context, l launchTry, answer error, trouble *runtime.CredentialWaits) error {
	stopped := m.stopPrevious(starting)
	if m.credentialSince.IsZero() {
		m.credentialSince = m.deps.Clock.Now()
	}
	if m.credentialWaitEnds() {
		return m.credentialWaitFails(ctx, answer, stopped)
	}
	delay := credentialHoldRetry
	report := errors.Join(answer, stopped)
	if trouble == nil {
		m.logFarSideError(ctx, slog.LevelWarn, credentialHeldLine, report, "generation", m.claim.Generation, "retryAfter", delay)
	} else {
		waits := l.credentialWaits + 1
		delay = max(backoff.Wait(m.deps.Timeouts.LaunchBackoff, waits), trouble.RetryAfter)
		m.logFarSideError(ctx, slog.LevelWarn, credentialWaitLine, report, "generation", m.claim.Generation, "retryAfter", delay, "waits", waits)
		m.credentialWaits = waits
	}
	m.relaunchLater(delay, WakeLaunch, func(ctx context.Context) error {
		return m.launchAfter(ctx, l.charged, l.exempt, false, nil, noEnd)
	})
	return errors.Join(stopped, m.persist(starting))
}

const credentialWaitBound = launchFailureWindow

func (m *Machine) credentialWaitEnds() bool {
	return !m.claim.Start.Obligation.Valid() && !m.deps.Clock.Now().Before(m.credentialSince.Add(credentialWaitBound))
}

func (m *Machine) credentialWaitFails(ctx context.Context, answer, stopped error) error {
	return m.failLaunch(ctx, errors.Join(answer, stopped),
		fmt.Sprintf("the launch's GitHub token was not minted within %s of its first hold or wait: %v", credentialWaitBound, answer))
}

func (m *Machine) recordStartFailure(ctx context.Context, err error) {
	if !m.claim.Start.Obligation.Valid() || m.deps.RecordStartFailure == nil {
		return
	}
	if _, recordErr := m.deps.RecordStartFailure(ctx, m.claim.Token, m.claim.Start.Obligation, m.claim.Generation, err.Error()); recordErr != nil {
		m.log.Warn("supervise: the start-failure record did not commit", "claim", m.claim.Token)
	}
}

type RegisteredPods struct {
	Pods    []string
	Unknown bool
}

func (s *RegisteredPods) add(pod string) {
	if pod != "" && !slices.Contains(s.Pods, pod) {
		s.Pods = append(s.Pods, pod)
	}
}

func (s RegisteredPods) join(o RegisteredPods) RegisteredPods {
	joined := s.clone()
	for _, pod := range o.Pods {
		joined.add(pod)
	}
	joined.Unknown = joined.Unknown || o.Unknown
	return joined
}

func (s RegisteredPods) clone() RegisteredPods {
	s.Pods = slices.Clone(s.Pods)
	return s
}

func bootRegisteredPods(c Claim) RegisteredPods {
	return RegisteredPods{Unknown: c.Session != "" || c.Abandoned.Session != ""}
}

func locatorPod(loc *runtime.Locator) string {
	if loc == nil || loc.Sandbox == nil {
		return ""
	}
	return loc.Sandbox.PodUID
}

func (m *Machine) tellStoreFault(cause error) {
	if m.deps.SessionStoreFault == nil {
		return
	}
	now := m.deps.Clock.Now()
	if !m.storeFaultTold.IsZero() && now.Sub(m.storeFaultTold) < sessionStoreReport {
		return
	}
	m.storeFaultTold = now
	m.deps.SessionStoreFault(m.current(), storetext.FarSideError(cause.Error()))
}

func (m *Machine) launchWaits() bool {
	return m.wake != nil && StartsProcess(m.wake.kind)
}

func (m *Machine) leftPodRoundAt(loc runtime.Locator) {
	if !m.claim.InPodRound() || m.claim.LeftPodRound(m.claim.UpdateRound) {
		return
	}
	if loc.Sandbox == nil || PodRound(loc.Sandbox.PodUID) == m.claim.UpdateRound {
		return
	}
	m.claim.UpdateLeftRound = m.claim.UpdateRound
	m.log.Warn("supervise: this claim's process came up in another pod than its update round's; its part in that round stands as the round's own pod left it",
		"round", m.claim.UpdateRound, "pod", loc.Sandbox.PodUID, "answered", m.claim.UpdateSignalledAt != nil)
}

func (m *Machine) backOff(ctx context.Context) error {
	wait := backoff.Wait(m.deps.Timeouts.LaunchBackoff, m.claim.Budgets.LaunchFailures)
	m.log.Info("supervise: waiting before the next launch", "after", wait, "launchFailures", m.claim.Budgets.LaunchFailures)
	if err := m.deps.Clock.Sleep(ctx, wait); err != nil {
		m.log.Info("supervise: the wait before the next launch was cut short; its context ended", "error", err)
		return err
	}
	return nil
}

type resumeWay string

const (
	wayFile        resumeWay = "file"
	wayID          resumeWay = "id"
	wayAgentLookup resumeWay = "agent-lookup"
	wayNone        resumeWay = "none"
)

func keepRecordedSession(ctx context.Context, err error) bool {
	return runtime.HarnessCredentialFrom(ctx) != nil || runtime.HarnessRecoveryFrom(ctx) != nil || errors.Is(err, runtime.ErrHarnessUnconfirmed) ||
		errors.As(err, new(*runtime.HarnessStartPreserved)) || errors.As(err, new(*runtime.HarnessStartRecovery))
}

func preserveServingBeforeStart(serving *Claim, err error) error {
	if serving == nil || serving.Locator == nil || serving.Locator.Sandbox == nil {
		return err
	}
	return &runtime.HarnessStartPreserved{Previous: *serving.Locator, Cause: err}
}

func (m *Machine) start(ctx context.Context, token string, l launchTry, prebuilt *runtime.SpawnSpec) (runtime.Locator, resumeWay, ghrepo.Repository, error) {
	serving := l.serving
	ctx = githubrate.WithCaller(ctx, LaunchCaller)
	launched := cmp.Or(m.claim.SessionRun.Profile, m.claim.LaunchProfile, runtime.LegacyRoleProfile)
	spec, err := m.spawnSpec(ctx, token, false, prebuilt, l.leaving)
	if err != nil {
		return runtime.Locator{}, wayNone, ghrepo.Repository{}, preserveServingBeforeStart(serving, err)
	}
	recovering := runtime.HarnessRecoveryFrom(ctx) != nil
	if spec.TaskScope && (m.claim.Session != "" || m.claim.SessionFile != "") {
		if serving != nil || recovering {
			return runtime.Locator{}, wayNone, spec.Repository, preserveServingBeforeStart(serving,
				errors.New("a task requiring a fresh workspace cannot take over the recorded session"))
		}
		m.forgetSession("the outside task requires a new session in its own workspace")
		if err := m.persist(ctx); err != nil {
			return runtime.Locator{}, wayNone, ghrepo.Repository{}, err
		}
	}
	if l.leaving != nil || m.claim.SessionFile == "" && m.claim.Session == "" {
		if recovering {
			return runtime.Locator{}, wayNone, spec.Repository, errors.New("the recorded session is missing during harness recovery")
		}
		loc, err := m.spawn(ctx, spec)
		return loc, wayNone, spec.Repository, err
	}
	if m.claim.SessionFile != "" {
		if err := m.holdRecorded(ctx, m.claim.Session, m.claim.SessionFile); err != nil {
			return runtime.Locator{}, wayFile, ghrepo.Repository{}, preserveServingBeforeStart(serving, err)
		}
	}
	backend := runtime.Of(spec.Backend)
	claude := backend == runtime.BackendClaude
	recorded := worksession.Launch{Backend: string(m.claim.RecordedSessionBackend()), Role: string(m.claim.SessionRun.Role)}
	next := worksession.Launch{Backend: string(backend), Role: string(spec.Role)}
	if change := worksession.ChangeOfLaunch(recorded, next, claude); change != "" {
		if serving != nil || recovering {
			return runtime.Locator{}, wayNone, spec.Repository, preserveServingBeforeStart(serving,
				errors.New("the selected harness cannot change the backend or role of a live recorded session"))
		}
		if change == worksession.BackendChanged &&
			(recorded.Backend == string(runtime.BackendCodex) || backend == runtime.BackendCodex) {
			m.claim.SessionRun.resetCodexHome(m.claim.Generation)
		}
		return m.startFresh(ctx, token, SessionLoss(change), nil,
			"sessionBackend", recorded.Backend, "launchBackend", next.Backend,
			"sessionRole", recorded.Role, "launchRole", next.Role)
	}
	bridge := backend == runtime.BackendCodex && spec.AgentProgram == ""
	if bridge && m.claim.SessionFile == "" {
		return runtime.Locator{}, wayFile, spec.Repository, fmt.Errorf("only the launcher goes on with the Codex conversation %s: put the role %s back into acp_roles, or start a new one with `legion claims retry --claim %s --fresh-session`",
			m.claim.Session, m.claim.Role, m.claim.Token)
	}
	if profile := spec.RoleProfile(); claude && profile != launched {
		if serving != nil || recovering {
			return runtime.Locator{}, wayNone, spec.Repository, preserveServingBeforeStart(serving,
				errors.New("the selected Claude Code replacement must keep the live session's role profile"))
		}
		return m.startFresh(ctx, token, SessionLossProfileChanged, nil,
			"generation", m.claim.Generation, "sessionProfile", launched, "launchProfile", profile)
	}
	if m.claim.SessionFile == "" {
		return m.resumeByID(ctx, token, spec, serving)
	}
	spec.ResumeSessionFile, spec.ResumeSessionID = m.claim.SessionFile, m.claim.Session
	loc, err := m.resumeProcess(ctx, spec)
	if bridge {
		return loc, wayFile, spec.Repository, err
	}
	switch {
	case keepRecordedSession(ctx, err):
		return loc, wayFile, spec.Repository, err
	case errors.Is(err, runtime.ErrSessionFileMissing):
		return m.startFresh(ctx, token, SessionLossGone, err)
	case errors.Is(err, runtime.ErrResumeDirectoryUnknown):
		return m.startFresh(ctx, token, SessionLossResumeDirectoryUnknown, err)
	}
	return loc, wayFile, spec.Repository, err
}

func (m *Machine) resumeByID(ctx context.Context, token string, spec runtime.SpawnSpec, serving *Claim) (runtime.Locator, resumeWay, ghrepo.Repository, error) {
	if err := m.holdByID(ctx, m.claim.Session); err != nil {
		return runtime.Locator{}, wayID, ghrepo.Repository{}, preserveServingBeforeStart(serving, err)
	}
	spec.ResumeSession = m.claim.Session
	loc, err := m.resumeProcess(ctx, spec)
	switch {
	case keepRecordedSession(ctx, err):
		return loc, wayID, spec.Repository, err
	case errors.Is(err, runtime.ErrSessionFileMissing):
		return m.startFresh(ctx, token, SessionLossGone, err)
	case errors.Is(err, runtime.ErrResumeDirectoryUnknown):
		return m.startFresh(ctx, token, SessionLossResumeDirectoryUnknown, err)
	case !errors.Is(err, runtime.ErrSessionLookupUnavailable):
		return loc, wayID, spec.Repository, err
	case m.claim.AgentResumeGeneration != 0:
		return m.startFresh(ctx, token, SessionLossNotResumedByID, err)
	}
	spec, err = m.spawnSpec(ctx, token, true, nil, nil)
	if err != nil {
		return runtime.Locator{}, wayAgentLookup, ghrepo.Repository{}, err
	}
	spec.ResumeSession, spec.ResumeByAgent = m.claim.Session, true
	loc, err = m.resumeProcess(ctx, spec)
	if errors.Is(err, runtime.ErrResumeDirectoryUnknown) && !keepRecordedSession(ctx, err) {
		return m.startFresh(ctx, token, SessionLossResumeDirectoryUnknown, err)
	}
	if err != nil {
		return loc, wayAgentLookup, spec.Repository, err
	}
	m.claim.AgentResumeGeneration = m.claim.Generation
	return loc, wayAgentLookup, spec.Repository, nil
}

func (m *Machine) spawnSpec(ctx context.Context, token string, byAgent bool, prebuilt *runtime.SpawnSpec, leaving *leavingSession) (runtime.SpawnSpec, error) {
	var spec runtime.SpawnSpec
	if prebuilt != nil {
		spec = *prebuilt
	} else {
		building := m.claim
		if leaving != nil {
			forgetStored(&building, leaving.abandoned)
		}
		building.SessionLost = m.lostCause
		if byAgent {
			building.AgentResumeGeneration = m.claim.Generation
		}
		var err error
		spec, err = m.deps.Specs.SpawnSpec(ctx, building)
		if err != nil {
			return runtime.SpawnSpec{}, fmt.Errorf("build the launch of %s: %w", m.claim.Token, err)
		}
		if spec.AgentProgram == "" && m.deps.TaskByCommand != nil {
			next := building
			next.Pending, next.Locator, next.ProcessEnded = nil, nil, EndedProcess{}
			if p := building.Pending; p != nil && p.TaskLaunch == nil && !p.Relaunch() &&
				m.deps.TaskByCommand(next) && m.commandMessageTold != p.ID {
				m.commandMessageTold = p.ID
				m.log.Warn("supervise: the held message starts a legacy process before the role takes tasks by command",
					"claim", building.Token, "delivery", p.ID, "sender", p.Reason, "queuedAt", p.QueuedAt, "issue", building.Issue)
			}
		}
	}
	m.claim.SessionRun.WorkerModel = spec.Model
	if runtime.Of(spec.Backend) == runtime.BackendOmp {
		m.claim.SessionRun.WorkerModel = spec.OhMyPiModel()
	}
	if m.deps.WorkerEvent != nil {
		m.claim.SessionRun.WorkerRelease = m.deps.WorkerRelease
	}
	spec.Claim, spec.Project, spec.Tree, spec.Issue, spec.Role = m.claim.Token, m.claim.Project, m.claim.Tree, m.claim.Issue, m.claim.Role
	spec.Generation, spec.BootToken = m.claim.Generation, token
	spec.ResumeSessionFile, spec.ResumeSessionID = "", ""
	spec.ResumeSession, spec.ResumeByAgent = "", false
	if runtime.Of(spec.Backend) == runtime.BackendCodex {
		spec.CodexFreshGeneration = m.claim.SessionRun.CodexFreshGeneration
	}
	spec.InPlaceOfResume = spec.InPlaceOfResume || m.lostCause == SessionLossResumeDirectoryUnknown
	m.tryOn(spec.RoleProfile(), runtime.Of(spec.Backend))
	if spec.PhaseCommits.Known {
		m.committing = rolePhase{generation: m.claim.Generation, entry: m.roleEntry(), commits: spec.PhaseCommits.Commits, read: true}
	}
	commits, err := m.roleCommits(ctx)
	if err != nil {
		return runtime.SpawnSpec{}, fmt.Errorf("build the launch of %s: %w", m.claim.Token, err)
	}
	spec.PhaseCommits = runtime.PhaseCommits{Known: true, Commits: commits}
	if spec.ReviewsRecordedCommits() {
		m.claim.ReviewLaunchHead, m.claim.ReviewLaunchGeneration = spec.ReviewHead, m.claim.Generation
	}
	return spec, nil
}

type launchProfileAt struct {
	generation uint64
	profile    string
	backend    runtime.Backend
	previous   *launchProfileAt
	recorded   atomic.Bool
}

func (m *Machine) tryOn(profile string, backend runtime.Backend) {
	previous := m.launchProfiles.Load()
	for previous != nil && previous.recorded.Load() {
		previous = previous.previous
	}
	if previous != nil && previous.generation == m.claim.Generation {
		if previous.profile == profile && previous.backend == backend {
			return
		}
		previous = previous.previous
	}
	m.launchProfiles.Store(&launchProfileAt{generation: m.claim.Generation, profile: profile, backend: backend, previous: previous})
}

func (m *Machine) LaunchProfileAt(generation uint64) string {
	for held := m.launchProfiles.Load(); held != nil; held = held.previous {
		if held.generation == generation {
			return held.profile
		}
	}
	return ""
}

var errForgetUnwritten = errors.New("the session forget was not written before its replacement")

func (m *Machine) startFresh(ctx context.Context, token string, cause SessionLoss, answer error, fields ...any) (runtime.Locator, resumeWay, ghrepo.Repository, error) {
	line, kept := forgetLine(cause), ""
	fields = append([]any{"session", m.claim.Session, "sessionFile", m.claim.SessionFile}, fields...)
	if answer != nil {
		kept = m.logFarSideError(ctx, slog.LevelWarn, line, answer, fields...)
	} else {
		m.log.Warn(line, fields...)
	}
	why, detail := forgetWords(cause, m.claim.Session, kept)
	m.forgetSession(why)
	m.lostCause = cause
	if m.deps.SessionLost != nil {
		m.awaitRecord(afterRecord{lost: &lostSession{claim: m.current(), cause: cause, detail: detail}})
	}
	if cause == SessionLossProfileChanged || cause == SessionLossBackendChanged {
		if err := m.persist(ctx); err != nil {
			return runtime.Locator{}, wayNone, ghrepo.Repository{}, fmt.Errorf("%w: %w", errForgetUnwritten, err)
		}
	}
	spec, err := m.spawnSpec(ctx, token, false, nil, nil)
	if err != nil {
		return runtime.Locator{}, wayNone, ghrepo.Repository{}, err
	}
	loc, err := m.spawn(ctx, spec)
	return loc, wayNone, spec.Repository, err
}

func (m *Machine) workingRepository(ctx context.Context, loc runtime.Locator, launched ghrepo.Repository) *ghrepo.Repository {
	if loc.Sandbox != nil && loc.Sandbox.TaskRepository != "" {
		return &launched
	}
	named, err := m.deps.Runtime.PodRepository(ctx, runtime.Known{Claim: m.claim.Token, Locator: &loc})
	if err == nil && named == "" {
		return &launched
	}
	var place ghrepo.Repository
	if err == nil {
		place, err = ghrepo.Parse("the repository the launched process's place names", named)
	}
	if err != nil {
		m.log.Warn("supervise: the runtime did not say which repository the place of the launched process was built from; the claim records the repository its launch named",
			"incarnation", loc.Incarnation, "podRepository", named, "specRepository", launched.StringOrEmpty(), "error", err)
		return &launched
	}
	return &place
}

func forgetLine(cause SessionLoss) string {
	switch cause {
	case SessionLossNotResumedByID:
		return "supervise: the pod's launcher cannot look the recorded session up by its id, and Oh My Pi did not resume it by that id, so the claim forgets it and starts a fresh agent, charged nothing"
	case SessionLossProfileChanged:
		return "supervise: this Claude Code claim's recorded session ran another role profile than this launch, and a resumed Claude Code session keeps the system prompt of its earlier launch, so the claim forgets the session and starts a fresh agent, charged nothing"
	case SessionLossResumeDirectoryUnknown:
		return "supervise: the pod cannot show that its Oh My Pi takes --resume-in-cwd, so the claim does not resume the recorded session there, forgets it and starts a fresh agent in the pod's launch directory, charged nothing"
	case SessionLossBackendChanged, SessionLossClaudeRoleChanged:
		return "supervise: the launch cannot continue the recorded session on its current backend or Claude Code role, so the claim forgets it"
	}
	return "supervise: the recorded session is found nowhere the runtime can resume it, so the claim starts a fresh agent, charged nothing"
}

func forgetWords(cause SessionLoss, session, answer string) (why, detail string) {
	switch cause {
	case SessionLossNotResumedByID:
		return fmt.Sprintf("the pod's launcher, which is older than this release, could not look the session %s up by its id, and Oh My Pi did not resume it by that id", session),
			fmt.Sprintf("the pod's launcher, which is older than this release, could not look the session %s this claim recorded up by its id, and Oh My Pi did not resume it by that id, so it runs a fresh agent that has read none of its own earlier work", session)
	case SessionLossProfileChanged:
		return "Legion's role instructions changed since this recorded session ran, and a resumed Claude Code session keeps the system prompt of its earlier launch, so the launch starts a new session on the role's current instructions",
			fmt.Sprintf("Legion's role instructions changed since this Claude Code session ran, and a resumed Claude Code session keeps the system prompt of its earlier launch, so the launch left the session %s behind, and it runs a fresh agent that has read none of its own earlier work", session)
	case SessionLossResumeDirectoryUnknown:
		return fmt.Sprintf("the pod, which an earlier release made on another worker image, cannot show that its Oh My Pi takes --resume-in-cwd, so the session %s was not resumed there: without that option it could run in the directory it was saved in rather than the workspace", session),
			fmt.Sprintf("the pod this claim runs in, which an earlier release made on another worker image, cannot show that its Oh My Pi takes --resume-in-cwd, so the session %s this claim recorded was not resumed there, since without that option it could run in the directory it was saved in rather than the workspace; the session and the workspace's files are kept, and it runs a fresh agent in the workspace that has read none of its own earlier turns", session)
	case SessionLossBackendChanged:
		why := "the next launch uses a different agent backend, which cannot resume this session"
		return why, why
	case SessionLossClaudeRoleChanged:
		why := "the session does not belong to this Claude Code role; resuming it would keep the earlier role's instructions"
		return why, why
	}
	return "no session store the runtime could resume it from holds it any more: " + answer,
		fmt.Sprintf("the session %s this claim recorded is in no session store the runtime could resume it from, so it runs a fresh agent that has read none of its own earlier work: %s", session, answer)
}

func (m *Machine) spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := m.prepareProcessStart(ctx, &spec); err != nil {
		return runtime.Locator{}, err
	}
	if runtime.Of(spec.Backend) == runtime.BackendCodex {
		if m.claim.SessionRun.CodexHomeGeneration == 0 {
			m.claim.SessionRun.CodexHomeGeneration = spec.Generation
			if err := m.persist(ctx); err != nil {
				return runtime.Locator{}, fmt.Errorf("record the Codex claim's home before launch: %w", err)
			}
		}
		spec.CodexHomeGeneration = m.claim.SessionRun.CodexHomeGeneration
	}
	m.sessionFrom = m.claim.Generation
	loc, err := m.deps.Runtime.Spawn(ctx, spec)
	if err == nil {
		m.claim.SessionRun.RoleType, m.claim.SessionRun.ServesAs = spec.RoleType, spec.ServesAs
	}
	return loc, err
}

func (m *Machine) resumeProcess(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := m.prepareProcessStart(ctx, &spec); err != nil {
		return runtime.Locator{}, err
	}
	loc, err := m.deps.Runtime.Resume(ctx, m.previous, spec)
	if err == nil {
		m.claim.SessionRun.RoleType, m.claim.SessionRun.ServesAs = spec.RoleType, spec.ServesAs
	}
	return loc, err
}

func (m *Machine) prepareProcessStart(ctx context.Context, spec *runtime.SpawnSpec) error {
	if err := m.checkProcessStart(ctx); err != nil {
		return err
	}
	issueArchitect := !spec.TaskScope && spec.Role == claim.RoleArchitect
	nativeTask := !spec.TaskScope && m.claim.NativeTaskStartBinding != "" && spec.PrepareTaskPodStart != nil
	if check := m.deps.CheckProcessStart; check != nil && (issueArchitect || nativeTask) {
		if issueArchitect {
			spec.OrderProcessStart = m.deps.OrderProcessStart
		}
		standing := m.claim
		spec.CheckProcessStart = func(ctx context.Context) error {
			return check(ctx, standing)
		}
	}
	return prepareTaskProcess(ctx, *spec)
}

func (m *Machine) checkProcessStart(ctx context.Context) error {
	if m.deps.CheckProcessStart != nil {
		return m.deps.CheckProcessStart(ctx, m.claim)
	}
	return nil
}

func (m *Machine) stopPrevious(ctx context.Context) error {
	if m.previous == nil {
		return nil
	}
	if err := m.deps.Runtime.Stop(ctx, *m.previous); err != nil {
		m.stopUnconfirmed = true
		return fmt.Errorf("stop the process %s let go before its relaunch: %w", m.previous.Incarnation, err)
	}
	m.stopUnconfirmed = false
	return nil
}

func (m *Machine) endsWhileChildrenWait(ctx context.Context) bool {
	if m.claim.Role == claim.RoleArchitect || m.claim.Role == claim.RoleController || m.deps.WaitsOnChildren == nil {
		return false
	}
	waits, err := m.deps.WaitsOnChildren(ctx, m.claim)
	if err != nil {
		m.log.Warn("supervise: the read of whether the claim's issue waits on its open children failed; deciding the end as for an issue that does not wait", "error", err)
		return false
	}
	if !waits {
		return false
	}
	holds, err := m.pendingWorkHolds(ctx)
	if err != nil {
		m.log.Warn("supervise: the read of whether the task the claim holds is still its issue's work failed; deciding the end as for an issue that does not wait", "error", err)
		return false
	}
	return !holds
}

func (m *Machine) endWhileChildrenWait(ctx context.Context) (bool, error) {
	if !m.endsWhileChildrenWait(ctx) {
		return false, nil
	}
	m.log.Info("supervise: the claim's process ended while its issue waits on its open children, and the claim works none of the issue's running steps; the claim is queued with its session kept, nothing charged")
	return true, m.ended(ctx, exitEnd, releaseAfter)
}

func (m *Machine) died(ctx context.Context, observation runtime.Observation) error {
	m.log.Warn("supervise: process died", "incarnation", m.claim.Locator.Incarnation, "observed", string(observation.Kind),
		"detail", observation.Detail, "podEnd", observation.PodEnd, "chargedBefore", m.claim.DeathCharged)
	m.claim.LastDeathCause, m.claim.LastDeathAt = deathCause(observation), m.deps.Clock.Now()
	m.processEnded(m.claim.LastDeathCause)
	m.claim.PodEnd = storetext.FarSideText(observation.PodEnd)
	ended := endDied(observation)
	m.recordGoneEnd(ctx, ended, observation.Cause.Kind, false, false, true)
	if held := m.unjudgedRecord(); held != nil && !m.claim.DeathCharged {
		held.retype(m.deps.Clock.Now(), ended, observation.Cause.Kind)
		held.Died = true
		m.carried.ended = false
	}
	m.sessionGone(ctx)
	if err := m.interrupted(ctx, "the process died in the task's turn", observation.OutOfMemory); err != nil {
		return err
	}
	if m.deps.TaskClaim != nil {
		exact, err := m.deps.TaskClaim(ctx, m.claim.Token)
		if err != nil || exact {
			return errors.Join(err, m.taskProcessDied(ctx, observation.Cause.Kind))
		}
	}
	if ended, err := m.endWhileChildrenWait(ctx); ended {
		return err
	}
	o := m.deathOutcome(observation.Cause.Kind)
	if m.claim.DeathCharged {
		return m.relaunchDeath(func() error { return m.relaunchAfterFailure(ctx, o, ended, nil) })
	}
	m.claim.DeathCharged = true
	if Charges(o) {
		m.sessionEnded(diedEnding(slices.Contains(unready, m.claim.State), m.claim.LastDeathCause))
	}
	spent := m.chargeDeath(o)
	m.processLost(o)
	if spent {
		return m.exhaust(ctx, failureCause(o), "deaths with work outstanding ran out")
	}
	if Charges(o) {
		m.claim.PendingCause = ""
	}
	return errors.Join(m.persist(ctx), m.relaunchDeath(func() error { return m.relaunchAfterFailure(ctx, o, ended, nil) }))
}

func (m *Machine) taskProcessDied(ctx context.Context, cause runtime.DeathCauseKind) error {
	m.finishTaskProcessEnd()
	if cause == runtime.DeathMissingCheckout {
		return m.finishTaskLaunchFailure(ctx, runtime.OutcomeLaunchFailed)
	}
	if !m.claim.DeathCharged {
		m.claim.DeathCharged = true
		o := m.deathOutcome(cause)
		if Charges(o) && slices.Contains(unready, m.claim.State) {
			// Its start failed, so it counts, and the next one waits, as after each other failed start.
			m.claim.PendingCause = ""
			return m.finishTaskLaunchFailure(ctx, o)
		}
		spent := m.chargeDeath(o)
		m.processLost(o)
		if spent {
			return m.persistEndedClaim(ctx, StateExhausted, CauseDied, "deaths with work outstanding ran out")
		}
	}
	return m.queueEndedTaskProcess(ctx)
}

func (m *Machine) relaunchDeath(raise func() error) error {
	before := m.wake
	err := raise()
	if w := m.wake; w != nil && w != before {
		w.deathRelaunch = true
	}
	return err
}

func relaunchRecordedDeath(m *Machine, ctx context.Context, ev Event) error {
	recorded := ev.(RecordedDeath)
	outside := m.claim.decidedFromOutside()
	relaunching := func() {
		attrs := []any{"incarnation", m.claim.Locator.Incarnation, "generation", m.claim.Generation}
		if !outside {
			attrs = append(attrs, "lastDeathCause", m.claim.LastDeathCause)
		}
		m.log.Warn("supervise: relaunching a process the previous daemon found dead; its relaunch did not survive the restart",
			append(attrs, "endedFromOutside", outside)...)
	}
	switch {
	case m.claim.Generation != recorded.Generation || !m.claim.DeathCharged || m.claim.Locator == nil:
		m.log.Info("supervise: the claim's record moved on from the death the boot read; nothing is relaunched for it",
			"generation", m.claim.Generation, "read", recorded.Generation, "deathCharged", m.claim.DeathCharged)
		return nil
	case m.takeEarlierPlace(recorded.Place):
		relaunching()
		return nil
	case m.launchMet():
		m.log.Info("supervise: the recorded death already has its relaunch; the boot raises nothing",
			"launchWaiting", m.launchMet())
		return nil
	}
	if ended, err := m.endWhileChildrenWait(ctx); ended {
		return err
	}
	relaunching()
	if outside {
		return m.launchAfter(ctx, false, false, false, recorded.Place, endFromOutside)
	}
	return m.relaunchDeath(func() error {
		return m.relaunchAfterFailure(ctx, m.deathOutcome(m.claim.EndedWork.Death), noEnd, recorded.Place)
	})
}

func (m *Machine) deathOutcome(cause runtime.DeathCauseKind) runtime.Outcome {
	if cause == runtime.DeathPodFroze {
		return runtime.OutcomePodFailed
	}
	return m.endOutcome(runtime.OutcomeProcessDied, "died")
}

func (m *Machine) endOutcome(named runtime.Outcome, ended string) runtime.Outcome {
	o := m.processOutcome(named)
	switch o {
	case runtime.OutcomeEarlierReleaseProcessEnded:
		m.log.Info("supervise: the process an earlier release started, whose registration was refused, ended; its end is charged nothing",
			"session", m.claim.Session, "generation", m.claim.Generation, "ended", ended)
	case runtime.OutcomeResumeByAgentUnregistered:
		m.log.Warn("supervise: a start that had Oh My Pi resume the recorded session by its id did not register; its end is charged nothing, and the next try forgets the session",
			"session", m.claim.Session, "generation", m.claim.Generation, "ended", ended)
	}
	return o
}

func (m *Machine) processOutcome(named runtime.Outcome) runtime.Outcome {
	g := m.claim.Generation
	switch {
	case g == 0 || m.claim.SessionFile != "":
		return named
	case g == m.refusedEarlierRelease:
		return runtime.OutcomeEarlierReleaseProcessEnded
	case g == m.claim.AgentResumeGeneration:
		return runtime.OutcomeResumeByAgentUnregistered
	}
	return named
}

func deathCause(observation runtime.Observation) string {
	account := deathAccount(observation)
	if plain := plainCause(observation.Cause); plain != "" {
		return plain + ". " + runtimeDetail + account
	}
	return account
}

func deathAccount(observation runtime.Observation) string {
	if observation.Detail == "" {
		return string(observation.Kind)
	}
	return storetext.FarSideText(fmt.Sprintf("%s: %s", observation.Kind, observation.Detail))
}

type AbandonedSession struct {
	Session     string       `json:"session"`
	SessionFile string       `json:"sessionFile,omitempty"`
	Why         string       `json:"why"`
	At          time.Time    `json:"at"`
	Agent       plan.AgentID `json:"agent,omitempty"`
	Told        bool         `json:"told,omitempty"`
	ToldBy      string       `json:"toldBy,omitempty"`
	Released    time.Time    `json:"released,omitzero"`
	ReadyNamed  bool         `json:"readyNamed,omitempty"`
}

func (a AbandonedSession) Tells() bool { return a.Session != "" && !a.Told }

func (a AbandonedSession) OfAnotherAgent(agent plan.AgentID) bool {
	return otherAgent(a.Agent, agent)
}

func (m *Machine) sessionGone(ctx context.Context) {
	m.sessionGoneOf(ctx, m.claim.Session, m.claim.SessionFile)
}

func (m *Machine) sessionGoneOf(ctx context.Context, session, file string) {
	if m.deps.SessionGone == nil || session == "" {
		return
	}
	if err := m.holdRecorded(context.WithoutCancel(ctx), session, file); err != nil {
		if errors.Is(err, errHoldUnanswered) {
			m.log.Warn("supervise: no clean stop of the Envoy session: the store did not answer whether the claim holds it",
				"session", session, "error", err)
			return
		}
		m.log.Info("supervise: no clean stop of the Envoy session of a claim that does not hold it",
			"session", session, "error", err)
		return
	}
	m.deps.SessionGone(session)
}

func (m *Machine) forgetSession(why string) {
	m.forget(m.abandonedSession(why))
}

func (m *Machine) forget(abandoned AbandonedSession) {
	m.forgetMemory(abandoned)
	forgetStored(&m.claim, abandoned)
}

func (m *Machine) abandonedSession(why string) AbandonedSession {
	if m.claim.Session == "" {
		return AbandonedSession{}
	}
	return AbandonedSession{
		Session: m.claim.Session, SessionFile: m.claim.SessionFile, Why: storetext.FarSideError(why), At: m.deps.Clock.Now(),
		Agent: m.claim.SessionAgent,
	}
}

func (m *Machine) forgetMemory(abandoned AbandonedSession) {
	if abandoned.Session != "" {
		m.lostCause = ""
		if e := m.claim.EndedWork; e.Tells() {
			m.log.Info("supervise: the claim abandons its session, so the record of what the old session's process ended is not told to the fresh agent; the abandoned session's sentence says that work is gone",
				"session", m.claim.Session, "cause", e.Cause, "ended", e.Generation)
		}
	}
	m.heldNames = nil
	m.admitted.Store(nil)
}

func forgetStored(c *Claim, abandoned AbandonedSession) {
	if abandoned.Session != "" {
		c.Abandoned = abandoned
		if e := &c.EndedWork; e.Tells() {
			e.Told, e.ToldBy = true, ""
		}
	}
	c.Session, c.SessionFile = "", ""
	c.AgentResumeGeneration = 0
	c.TurnOutcomes = nil
	c.ProviderErrorRun = 0
	c.SessionRun = SessionRun{
		ServesAs:             c.SessionRun.ServesAs,
		TurnFinishedAt:       c.SessionRun.TurnFinishedAt,
		CodexFreshGeneration: c.SessionRun.CodexFreshGeneration,
		CodexHomeGeneration:  c.SessionRun.CodexHomeGeneration,
	}
}

func (m *Machine) fail(ctx context.Context, cause FailureCause, why string) error {
	return m.endClaim(ctx, StateFailed, cause, why)
}

func (m *Machine) exhaust(ctx context.Context, cause FailureCause, why string) error {
	return m.endClaim(ctx, StateExhausted, cause, why)
}

func (m *Machine) endClaim(ctx context.Context, state ClaimState, cause FailureCause, why string) error {
	why = storetext.FarSideError(why)
	loc := cloneLocator(m.claim.Locator)
	after := m.letGo(ctx, endFailed(why))
	if loc != nil {
		after.stops = []processStop{{loc: loc}}
	}
	m.awaitRecord(after)
	return m.persistEndedClaim(ctx, state, cause, why)
}

func (m *Machine) persistEndedClaim(ctx context.Context, state ClaimState, cause FailureCause, why string) error {
	m.claim.State, m.claim.Failure = state, why
	m.claim.BootRelaunchOwed = false
	m.claim.ArchitectExitStep = ""
	m.claim.FailureCause, m.claim.FailedAt = cause, m.deps.Clock.Now()
	m.claim.PendingCause = ""
	m.claim.endSignOffMark()
	m.log.Error("supervise: claim "+string(state), "cause", string(cause), "why", why,
		"launchFailures", m.claim.Budgets.LaunchFailures,
		"deaths", m.claim.Budgets.Deaths, "promptFailures", m.claim.Budgets.PromptFailures,
		"promptRetires", m.claim.Budgets.PromptRetires)
	return m.durableWrite(ctx, state, m.persist)
}

const farSideErrorInFull = "supervise: a far side's error in full; the line it is of keeps its start"

func (m *Machine) logFarSideError(ctx context.Context, level slog.Level, msg string, err error, args ...any) string {
	text := err.Error()
	kept := storetext.FarSideError(text)
	args = slices.Clip(args)
	m.log.Log(ctx, level, msg, append(args, "error", kept)...)
	storetext.LogWhole(m.log, farSideErrorInFull, text, append([]any{"of", msg}, args...)...)
	return kept
}

func (m *Machine) release(ctx context.Context) error {
	defer m.stoppingProcess()()
	if err := m.deps.Runtime.Release(ctx, runtime.Known{Claim: m.claim.Token, Locator: m.claim.Locator}); err != nil {
		return fmt.Errorf("release %s: %w", m.claim.Token, err)
	}
	return nil
}

func (m *Machine) stopProcess(ctx context.Context, cause string) error {
	if err := m.deps.Runtime.Stop(ctx, *m.claim.Locator); err != nil {
		return err
	}
	m.awaitRecord(m.letGo(ctx, cause))
	return nil
}

func (m *Machine) letGo(ctx context.Context, cause string) afterRecord {
	codex := m.claim.RecordedSessionBackend() == runtime.BackendCodex
	after := m.prepareLetGo(ctx, cause)
	m.finishLetGo(codex)
	return after
}

// Prepare the data to persist without cutting off the live process, its
// outstanding request, registration or timers. The final carried news is
// empty because a retired run no longer has an outstanding request.
func (m *Machine) prepareLetGo(ctx context.Context, cause string) afterRecord {
	if keepsWakePlace(cause) {
		m.keepWakePlace()
	}
	if m.claim.Locator != nil && !m.endsRecorded() {
		m.recordEndCause(*daemonAsked("end", cmp.Or(cause, endEnded)))
	}
	mayHaveLostBackground := m.recordEnd(ctx, cause, "", false, false, false)
	if m.claim.Locator != nil && mayHaveLostBackground {
		m.invalidateWork(fmt.Sprintf("loss:%d:%s", m.claim.Generation, m.claim.Locator.Incarnation))
	}
	if m.sendUnproven() {
		cleared, _ := m.unconfirmDelivery(m.claim.Pending)
		m.unsaved = true
		m.carryTakeBack(cleared)
	}
	if p := m.claim.Pending; p != nil && p.ConfirmedAt.IsZero() {
		m.unsaved = m.unsaved || len(p.Carried) != 0
		p.credit(nil)
	}
	m.claim.EndedWork.SentAgain = ""
	m.claim.DeathCharged = false
	m.claim.ProcessEnded = EndedProcess{}
	m.claim.PodReplacement = PodReplacementHold{}
	after := afterRecord{forgetProcess: true}
	if enrollment := ClearEnrollment(&m.claim); enrollment != nil {
		after.revoke = []Enrollment{*enrollment}
	}
	if m.claim.Locator != nil {
		m.previous, m.claim.Locator = m.claim.Locator, nil
	}
	m.claim.WorkingRepository = nil
	return after
}

func (m *Machine) finishLetGo(codex bool) {
	m.disarmAll()
	m.relaunch, m.launchCheckWaiting, m.podRoundWaiting, m.awaitsPod, m.credentialWaits, m.credentialSince = nil, false, false, nil, 0, time.Time{}
	m.wake, m.taskStartLet = nil, nil
	m.forgetSend()
	m.forgetOutstanding()
	m.clearRestoredDoubt()
	m.staleRelaunch, m.turnRepoint = nil, nil
	m.busyTurn = false
	m.restoredTurn, m.unnumberedShim, m.unansweredTurnAsks = false, false, 0
	if codex {
		m.askConfirmed, m.askRetired = "", nil
	}
	m.turnsDelivery, m.turnStartRead, m.cutTurnOf, m.carried = "", false, "", sentences{}
	m.compacting, m.lostCompaction = nil, nil
	m.processGone, m.goneDeath = false, runtime.Observation{}
}

func (m *Machine) judge(ctx context.Context, observation runtime.Observation, alive func(context.Context) error, again TimerKind, after time.Duration) (err error) {
	waitingRelaunch := m.launchWaits() && m.wake.deathRelaunch && m.claim.chargedDeath()
	cleared, delivery, outlived := m.recordProcessVerdict(observation)
	marked := processReadOf(observation.Kind) == ProcessGone && m.markObservedProcessEnd(observation)
	defer func() {
		if marked && err != nil && m.refusal == nil && !m.claim.ProcessEndedAt().IsZero() {
			err = errors.Join(err, m.persistEndedObservation(ctx))
		}
	}()
	if cleared || outlived {
		if cleared && waitingRelaunch {
			m.dropOutlivedRelaunch()
		} else if cleared {
			m.spendStart()
		}
		if err := m.writeCleared(ctx, delivery); err != nil {
			return err
		}
	}
	incarnation := m.claim.Locator.Incarnation
	if err := m.returnDroppedCompaction(ctx, observation.Kind, false); err != nil {
		return err
	}
	if loc := m.claim.Locator; loc == nil || loc.Incarnation != incarnation {
		return nil
	}
	if m.launchWaits() {
		m.log.Info("supervise: an observation of the process a waiting launch replaces decides nothing; its turn replaces that process",
			"incarnation", observation.Locator.Incarnation, "observed", string(observation.Kind),
			"detail", observation.Detail, "due", m.wake.due())
		if marked {
			return m.persist(ctx)
		}
		return nil
	}
	switch observation.Kind {
	case runtime.Alive:
		if m.claim.UncertainStreak > 0 {
			m.log.Info("supervise: process alive again", "after", m.claim.UncertainStreak)
			m.claim.UncertainStreak = 0
			if err := m.persist(ctx); err != nil {
				return err
			}
		}
		return alive(ctx)
	case runtime.Gone, runtime.NotRecordedProcess:
		m.compactionLostProcess()
		m.disarm(TimerTurn)
		if observation.Displaced {
			return m.displaced(ctx, observation)
		}
		if (observation.EndReading == runtime.PodEndNotOurs || m.claim.recordedFromOutside()) && !m.claim.judgedDeath() {
			return m.endedFromOutside(ctx, observation)
		}
		if (m.claim.recordedDisplaced() || m.podReplacementHolds()) && !m.claim.judgedDeath() {
			return m.displaced(ctx, observation)
		}
		return m.died(ctx, observation)
	case runtime.StaleAddress:
		if observation.AfterTurn && m.claim.State == StateWorking {
			m.holdRepoint(observation)
			return nil
		}
		return m.repoint(ctx, observation)
	case runtime.Uncertain:
		m.claim.UncertainStreak++
		m.log.Warn("supervise: process uncertain", "streak", m.claim.UncertainStreak, "detail", observation.Detail)
		m.arm(again, after, "")
		return m.persist(ctx)
	}
	return fmt.Errorf("supervise: an observation of kind %q", observation.Kind)
}

func (m *Machine) recordProcessVerdict(observation runtime.Observation) (cleared, delivery, outlived bool) {
	cleared, delivery = m.reportedProcess(observation)
	if processReadOf(observation.Kind) == ProcessRuns {
		outlived = m.outlivedEnd()
	}
	return cleared, delivery, outlived
}

func (m *Machine) reportedProcess(observation runtime.Observation) (cleared, delivery bool) {
	switch processReadOf(observation.Kind) {
	case ProcessGone:
		m.processGone, m.goneDeath = true, observation
	case ProcessRuns:
		ended := &m.claim.EndedWork
		judged := ended.Died && ended.Generation == m.claim.Generation
		cleared = m.claim.DeathCharged || judged
		m.processGone, m.goneDeath, m.claim.DeathCharged = false, runtime.Observation{}, false
		sentAgain := ended.SentAgain
		if p := m.claim.Pending; judged && p != nil {
			taken := ended.TaskTurn && p.Interrupted && p.ConfirmedAt.IsZero()
			if ended.Earlier != nil {
				taken = p.ID == ended.TookBack
			}
			if taken {
				p.Interrupted, p.OutOfMemory, delivery = false, false, true
				if ended.TookBackEarlierTask {
					p.Interrupted, p.OutOfMemory = true, ended.TookBackEarlierOutOfMemory
				}
				sentAgain = p.ID
			}
		}
		if judged {
			if earlier := ended.Earlier; earlier != nil {
				*ended = *earlier
			} else {
				ended.Died, ended.Outlived, ended.Turn, ended.TaskTurn = false, true, false, false
				ended.Background, ended.Kinds, ended.Reported = false, nil, false
				ended.Told, ended.ToldBy = true, ""
			}
			ended.SentAgain = sentAgain
		}
		if cleared {
			m.cutTurnOf = ""
		}
	}
	return cleared, delivery
}

func (m *Machine) markObservedProcessEnd(observation runtime.Observation) bool {
	marked := m.markProcessEnded()
	if observation.Kind == runtime.Gone && !observation.Displaced && !observation.At.IsZero() &&
		m.claim.Locator != nil && observation.Locator.Claim == m.claim.Token &&
		observation.Locator.Incarnation == m.claim.Locator.Incarnation && m.claim.ProcessEnded.ObservedAt.IsZero() {
		m.claim.ProcessEnded.ObservedAt = observation.At
		return true
	}
	return marked
}

func (m *Machine) markProcessEnded() bool {
	if m.claim.Locator == nil || !m.claim.ProcessEndedAt().IsZero() {
		return false
	}
	if !m.launchMet() && !IsStarting(m.claim.State) {
		m.claim.StartOwedSince, m.claim.StartOwedGeneration = time.Time{}, 0
	}
	m.claim.ProcessEnded = EndedProcess{At: m.deps.Clock.Now(), Generation: m.claim.Generation,
		Incarnation: m.claim.Locator.Incarnation}
	return true
}

func (m *Machine) persistEndedObservation(ctx context.Context) error {
	observed, token := m.claim.ProcessEnded, m.claim.Token
	ended := EndedProcess{At: observed.At, ObservedAt: observed.ObservedAt, Generation: observed.Generation, Incarnation: observed.Incarnation}
	owed, owedGeneration := m.claim.OwedStartSince(), m.claim.StartOwedGeneration
	err := m.writeClaim(ctx, func(ctx context.Context) (bool, error) {
		stored, found, err := m.deps.Store.ReadClaim(ctx, token)
		if err != nil {
			return false, fmt.Errorf("read claim %s before recording its observed process end: %w", token, err)
		}
		if !found {
			return m.claim.Over, nil
		}
		recorded := stored.ProcessEnded
		already := !stored.ProcessEndedAt().IsZero()
		stored.ProcessEnded = ended
		if stored.ProcessEndedAt().IsZero() {
			return stored.Over, nil
		}
		if already {
			recorded.ObservedAt = ended.ObservedAt
			stored.ProcessEnded = recorded
		}
		stored.StartOwedSince, stored.StartOwedGeneration = owed, owedGeneration
		return m.deps.Store.PutClaim(ctx, StoredClaim(stored))
	})
	return m.claimWriteFailed("PutClaim", err)
}

func (m *Machine) outlivedEnd() bool {
	e := m.claim.ProcessEnded
	if e == (EndedProcess{}) {
		return false
	}
	if !m.claim.ProcessEndedAt().IsZero() && !e.TurnClosedAt.IsZero() &&
		m.claim.LastTurnStart.Equal(e.TurnStart) && m.claim.LastTurnEnd.Equal(e.TurnClosedAt) {
		m.claim.LastTurnEnd = e.TurnEndBefore
	}
	m.claim.ProcessEnded = EndedProcess{}
	return true
}

func (m *Machine) closeEndedTurn() {
	now := m.deps.Clock.Now()
	if e := &m.claim.ProcessEnded; !m.claim.ProcessEndedAt().IsZero() && e.TurnClosedAt.IsZero() {
		e.TurnStart, e.TurnClosedAt, e.TurnEndBefore = m.claim.LastTurnStart, now, m.claim.LastTurnEnd
	}
	m.claim.LastTurnEnd = now
}

func (m *Machine) clearTurnUndo() {
	e := &m.claim.ProcessEnded
	e.TurnStart, e.TurnClosedAt, e.TurnEndBefore = time.Time{}, time.Time{}, time.Time{}
}

func (m *Machine) writeCleared(ctx context.Context, delivery bool) error {
	if delivery {
		return m.saved(m.claimWriteFailed(m.pendingWriteMethod(), m.putClaimAndPending(ctx)))
	}
	return m.persist(ctx)
}

func (m *Machine) probe(ctx context.Context, alive func(context.Context) error, again TimerKind, after time.Duration) error {
	if m.claim.Locator == nil {
		m.log.Info("supervise: probed with no process to probe; nothing to do")
		return nil
	}
	if m.launchWaits() {
		m.log.Info("supervise: the process a waiting launch replaces is not probed; its turn replaces that process",
			"incarnation", m.claim.Locator.Incarnation, "due", m.wake.due())
		return nil
	}
	return m.probeProcess(ctx, *m.claim.Locator, alive, again, after)
}

func (m *Machine) probeProcess(ctx context.Context, loc runtime.Locator, alive func(context.Context) error, again TimerKind, after time.Duration) error {
	observation, err := m.deps.Runtime.Probe(ctx, loc)
	if err == nil && observation.Kind == runtime.Alive && m.claim.UncertainStreak > 0 && !observesProcess(loc, observation) {
		err = errors.New("the runtime answered for a different process")
	}
	if err != nil {
		m.log.Warn("supervise: the runtime could not probe the process; probing again", "error", err)
		m.arm(again, after, "")
		return nil
	}
	return m.judge(ctx, observation, alive, again, after)
}

func nothing(context.Context) error { return nil }

func (m *Machine) armBoot() {
	m.arm(TimerBoot, m.deps.Timeouts.Boot, "")
	m.armRegistration()
}

func (m *Machine) armRegistration() {
	grace := time.Duration(0)
	if m.claim.State == StateLaunching {
		grace = m.deps.Runtime.ProvisionBound()
	}
	m.arm(TimerRegistration, runtime.RegistrationDeadline(m.deps.Timeouts.Boot, m.deps.Timeouts.RegistrationIntervals, grace), "")
}

func (m *Machine) arm(kind TimerKind, after time.Duration, deliveryID string) {
	ev := m.nextTimer(kind, deliveryID)
	f := func() { m.fire(ev) }
	var cancel Cancel
	if clock, ok := m.deps.Clock.(KindClock); ok {
		cancel = clock.AfterFuncKind(kind, after, f)
	} else {
		cancel = m.deps.Clock.AfterFunc(after, f)
	}
	m.timers[kind] = armed{seq: ev.Seq, deliveryID: deliveryID, cancel: cancel, due: m.deps.Clock.Now().Add(after)}
}

func (m *Machine) armAt(kind TimerKind, at time.Time, deliveryID string) {
	ev := m.nextTimer(kind, deliveryID)
	f := func() { m.fire(ev) }
	var cancel Cancel
	if clock, ok := m.deps.Clock.(KindClock); ok {
		cancel = clock.AtKind(kind, at, f)
	} else {
		cancel = m.deps.Clock.At(at, f)
	}
	m.timers[kind] = armed{seq: ev.Seq, deliveryID: deliveryID, cancel: cancel, due: at}
}

func (m *Machine) nextTimer(kind TimerKind, deliveryID string) Timer {
	m.disarm(kind)
	m.seq++
	return Timer{Claim: m.claim.Token, Kind: kind, Generation: m.claim.Generation, Seq: m.seq, DeliveryID: deliveryID}
}

func (m *Machine) fire(ev Timer) {
	ctx := m.worker()
	switch err := m.Handle(ctx, ev); {
	case err == nil:
	case StartLeftAlone(err):
		m.log.Debug("supervise: a timer's decision ended its launch for a start its issue left", "timer", string(ev.Kind), "error", err)
	case errors.Is(err, ErrLaunchWaits):
		m.log.Warn("supervise: a timer's relaunch waits again", "timer", string(ev.Kind), "error", err)
	default:
		m.log.Log(ctx, DecisionErrorLevel(err), timerLine, "timer", string(ev.Kind), "error", err)
	}
}

const timerLine = "supervise: timer"

func DecisionErrorLevel(err error) slog.Level {
	switch {
	case wait.OnlyRoutine(err):
		return slog.LevelDebug
	case wait.OnlyWaits(err, runtime.ErrProcessStartStopped) && errors.Is(err, ErrLaunchWaits):
		return slog.LevelWarn
	default:
		return slog.LevelError
	}
}

func StartLeftAlone(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range joined.Unwrap() {
			if !StartLeftAlone(e) {
				return false
			}
		}
		return len(joined.Unwrap()) > 0
	}
	return errors.Is(err, ErrStartLeft)
}

func (m *Machine) worker() context.Context {
	if m.deps.Worker == nil {
		return m.ctx
	}
	return m.deps.Worker(m.ctx)
}

func (m *Machine) disarm(kind TimerKind) {
	if a, ok := m.timers[kind]; ok {
		if a.cancel != nil {
			a.cancel.Stop()
		}
		delete(m.timers, kind)
	}
}

func (m *Machine) disarmAll() {
	for kind := range m.timers {
		m.disarm(kind)
	}
}

func (m *Machine) forgetSend() {
	m.send, m.helloDuringSend, m.askFirst, m.heldSend, m.refusedEarly, m.unansweredPrompt = nil, false, false, "", nil, unansweredSend{}
	m.asked = askedTask{}
}

func (m *Machine) write(ctx context.Context, call func(context.Context) error) error {
	if err := m.refused(); err != nil {
		return err
	}
	for try := 1; ; try++ {
		writing, cancel := m.bounded(ctx)
		err := call(writing)
		cancel()
		// A retry that later rolls back cannot disprove an earlier commit.
		if (runtime.HarnessRetirementFrom(ctx) != nil || ctx.Value(ownerWriteKey{}) != nil) && errors.Is(err, pg.ErrCommitOutcomeUnknown) {
			return err
		}
		if err == nil || try == claimWriteTries || !cutByBound(ctx, err) {
			return err
		}
		m.log.Warn(claimWriteAgainLine, "try", try, "bound", m.deps.claimWrite(), "error", err)
	}
}

const claimWriteTries = 2

func cutByBound(ctx context.Context, err error) bool {
	var begun pg.BegunWriteError
	return ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) && errors.As(err, &begun) && begun.WriteBegun()
}

func (m *Machine) bounded(ctx context.Context) (context.Context, context.CancelFunc) {
	return boundClaimWrite(ctx, &m.deps)
}

func boundClaimWrite(ctx context.Context, deps *Deps) (context.Context, context.CancelFunc) {
	if deps.BoundWrite == nil {
		return context.WithTimeout(ctx, deps.claimWrite())
	}
	return deps.BoundWrite(ctx, defaultClaimAcquire, deps.claimWrite())
}

func (m *Machine) cutByStop(err error) bool {
	return errors.Is(err, context.Canceled) && m.ctx.Err() != nil
}

type storeFailureLines struct{ failed, stopped string }

func (m *Machine) storeFailureLine(err error, level slog.Level, lines storeFailureLines) (slog.Level, string) {
	if m.cutByStop(err) {
		return slog.LevelInfo, lines.stopped
	}
	return level, lines.failed
}

func (m *Machine) logStoreFailure(ctx context.Context, err error, level slog.Level, lines storeFailureLines, args ...any) {
	level, msg := m.storeFailureLine(err, level, lines)
	m.log.Log(ctx, level, msg, append(slices.Clip(args), "error", err)...)
}

func (m *Machine) putClaim(ctx context.Context) error {
	if m.rereadOwed == socketClaimWrite {
		return m.rereadWait()
	}
	if m.carriesPending() {
		return m.putClaimAndPending(ctx)
	}
	c := m.stored()
	err := m.writeClaim(ctx, func(ctx context.Context) (bool, error) { return m.deps.Store.PutClaim(ctx, c) })
	if err != nil && TaskProcessAdoption(ctx) != nil {
		return err
	}
	if errors.Is(err, runtime.ErrHarnessRetirementChanged) {
		return err
	}
	if err == nil {
		m.confirmWork(c.WorkAdvance)
		m.rowWritten(c.State)
	}
	m.publishAnswered(err)
	if err == nil {
		m.settleOwedWrite(ctx, "PutClaim")
	}
	m.recorded(ctx, err)
	return err
}

func (m *Machine) publishAnswered(err error) {
	if err == nil || writeFailureOf(err) != WriteRefused {
		m.publish()
	}
}

func (m *Machine) carriesPending() bool {
	return m.carryPending && m.claim.Pending != nil
}

func (m *Machine) wroteCarried() {
	m.unsaved, m.carryPending = false, false
}

func (m *Machine) writeCarried(ctx context.Context) error {
	if !m.carriesPending() {
		return nil
	}
	return m.writeFailed(m.pendingWriteMethod(), m.putClaimAndPending(ctx))
}

func (m *Machine) forStore(d Delivery) Delivery {
	d.ShimRecord, d.IssuedSends = m.shimRecord(d), m.issuedOf(d.ID)
	return d
}

func (m *Machine) putDelivery(ctx context.Context, d Delivery) error {
	d = m.forStore(d)
	return m.writeDelivery(ctx, m.withOwedEvents(func(ctx context.Context) error { return m.deps.Store.PutDelivery(ctx, m.claim.Token, d) }))
}

func (m *Machine) markDeliveryRan(ctx context.Context) error {
	if m.unsaved {
		return nil
	}
	token, id := m.claim.Token, m.claim.Pending.ID
	err := m.writeDelivery(ctx, func(ctx context.Context) error { return m.deps.Store.MarkDeliveryRan(ctx, token, id) })
	if err == nil || errors.Is(err, ErrNoSuchDelivery) || errors.Is(err, ErrOtherDelivery) {
		return nil
	}
	return m.saved(m.writeFailed("MarkDeliveryRan", err))
}

func (m *Machine) putClaimAndDelivery(ctx context.Context, c Claim, d Delivery) error {
	d = m.forStore(d)
	var over bool
	write := m.withOwedEvents(func(ctx context.Context) (err error) {
		over, err = m.deps.Store.PutClaimAndDelivery(ctx, c, d)
		return err
	})
	if err := m.writeClaim(ctx, func(ctx context.Context) (bool, error) {
		err := write(ctx)
		return over, err
	}); err != nil {
		return err
	}
	m.confirmWork(c.WorkAdvance)
	m.rowWritten(c.State)
	return nil
}

func (m *Machine) putClaimAndPending(ctx context.Context) error {
	c, pending := m.stored(), *m.claim.Pending
	err := m.putClaimAndDelivery(ctx, c, pending)
	if err != nil && TaskProcessAdoption(ctx) != nil {
		return err
	}
	if errors.Is(err, runtime.ErrHarnessRetirementChanged) {
		return err
	}
	m.publishAnswered(err)
	if err == nil {
		m.wroteCarried()
		m.settleOwedWrite(ctx, "PutClaimAndDelivery")
	}
	m.recorded(ctx, err)
	return err
}

func (m *Machine) persist(ctx context.Context) error {
	if m.rereadOwed == socketClaimWrite {
		return m.rereadWait()
	}
	method := m.claimWriteMethod()
	err := m.claimWriteFailed(method, m.putClaim(ctx))
	if writeFailureOf(err) == WriteOwed {
		if refusal, ok := ctx.Value(refusedTaskStart{}).(taskStartRefusal); ok && refusal.generation == m.claim.Generation {
			m.owedWrite.startRefusal = refusal
		}
	}
	return err
}

func (m *Machine) claimWriteMethod() string {
	switch {
	case m.carriesPending():
		return "PutClaimAndDelivery"
	default:
		return "PutClaim"
	}
}

func (m *Machine) pendingWriteMethod() string {
	return "PutClaimAndDelivery"
}

func (m *Machine) registered(ctx context.Context) {
	if m.deps.Registered == nil {
		return
	}
	writing, cancel := m.bounded(ctx)
	defer cancel()
	m.deps.Registered(writing, StoredClaim(m.claim))
}

func (m *Machine) putStep(ctx context.Context, step StepRecord) error {
	known, err := m.deps.Store.PutClaimStep(ctx, m.claim.Token, step)
	if err != nil {
		return err
	}
	if !known {
		m.log.Warn("supervise: the store holds no claim for a step its agent reported", "tool", step.Tool, "call", step.CallID)
	}
	return nil
}

type openCall struct {
	argsBytes int
	argsHash  string
	startedAt time.Time
}

const openCallsHeld = 64

func (m *Machine) holdOpenCall(callID string, open openCall) {
	if m.openCalls == nil {
		m.openCalls = map[string]openCall{}
	}
	if _, held := m.openCalls[callID]; !held && len(m.openCalls) >= openCallsHeld {
		oldest, at := "", time.Time{}
		for id, call := range m.openCalls {
			if oldest == "" || call.startedAt.Before(at) {
				oldest, at = id, call.startedAt
			}
		}
		delete(m.openCalls, oldest)
		m.log.Warn("supervise: more tool calls are open than this claim holds starts for; the oldest is dropped",
			"dropped", oldest, "held", openCallsHeld)
	}
	m.openCalls[callID] = open
}

func (m *Machine) takeOpenCall(callID string) (openCall, bool) {
	open, held := m.openCalls[callID]
	delete(m.openCalls, callID)
	return open, held
}

func NormalizeClaim(c *Claim) (enrollment *Enrollment, changed bool) {
	if !HoldsCapability(c.State) && len(c.CapabilityHash) != 0 {
		c.TerminalCapabilityHash = c.CapabilityHash
		c.TerminalCapabilityGeneration = c.Generation
		c.CapabilityHash, changed = nil, true
	}
	if c.TerminalCapabilityGeneration != c.Generation &&
		(c.TerminalCapabilityGeneration != 0 || len(c.TerminalCapabilityHash) != 0) {
		c.TerminalCapabilityHash, c.TerminalCapabilityGeneration, changed = nil, 0, true
	}
	if c.Locator != nil && c.Start != (StartWork{}) {
		c.Start, changed = StartWork{}, true
	}
	if c.ArchitectExitStep != "" && (c.Locator != nil || c.StopHolds() || c.Over) {
		c.ArchitectExitStep, changed = "", true
	}
	if c.Locator == nil {
		if c.DeathCharged {
			c.DeathCharged, changed = false, true
		}
		if enrollment = ClearEnrollment(c); enrollment != nil {
			changed = true
		}
	}
	if c.ProcessEnded != (EndedProcess{}) && c.ProcessEndedAt().IsZero() {
		c.ProcessEnded, changed = EndedProcess{}, true
	}
	if c.PodReplacement != (PodReplacementHold{}) && !c.PodReplacement.Matches(c.Locator) {
		c.PodReplacement, changed = PodReplacementHold{}, true
	}
	if c.OwedStartSince().IsZero() &&
		(!c.StartOwedSince.IsZero() || c.StartOwedGeneration != 0) {
		c.StartOwedSince, c.StartOwedGeneration, changed = time.Time{}, 0, true
	}
	return enrollment, changed
}

func DropStaleStartFailure(c *Claim) bool {
	if !SaidReady(c.State) || c.LastStartFailure == "" {
		return false
	}
	c.LastStartFailure, c.LastStartFailureAt = "", time.Time{}
	return true
}

func ClearEnrollment(c *Claim) *Enrollment {
	if c.Enrollment == nil {
		return nil
	}
	enrollment := *c.Enrollment
	c.RetiringEnrollment = &enrollment
	c.Enrollment = nil
	return &enrollment
}

func (m *Machine) stored() Claim {
	if enrollment, _ := NormalizeClaim(&m.claim); enrollment != nil {
		m.awaitRecord(afterRecord{revoke: []Enrollment{*enrollment}})
	}
	m.claim.AnsweredModel = m.endedAnswer()
	c := StoredClaim(m.claim)
	if c.State == StateLaunching && m.spawnWaitsForAdmission() {
		c.State = m.relaunch.beforeAdmission
	}
	c.WorkAdvance = m.workAdvance
	if leaving := m.leaving; leaving != nil {
		forgetStored(&c, leaving.abandoned)
		c.ClearedAtEpoch = leaving.epoch
		if task := leaving.task; task != nil {
			c.Role, c.AnsweredModel = task.role, ""
		}
	}
	if m.deps.WakePace.Pacer != nil {
		c.WakePlace = m.keptPlace.Save()
	}
	return c
}

func HoldsCapability(state ClaimState) bool {
	switch state {
	case StateRegistered, StateReady, StateWorking, StateIdle:
		return true
	default:
		return false
	}
}

func HoldsRole(state ClaimState) bool {
	switch state {
	case "", StateFailed, StateExhausted:
		return false
	}
	return true
}

func SaidReady(state ClaimState) bool {
	return state == StateReady || state == StateWorking || state == StateIdle
}

func StartedWithoutTurn(state ClaimState) bool {
	return slices.Contains(unready, state) || slices.Contains(prompted, state)
}

func claimOf(ev Event) claim.Token {
	switch ev := ev.(type) {
	case RuntimeObservation:
		return ev.Observation.Locator.Claim
	case StreamHello:
		return ev.Claim
	case StreamTurnStart:
		return ev.Claim
	case StreamTurnEnd:
		return ev.Claim
	case ProjectReleaseCleared:
		return ev.Claim
	case StreamToolStep:
		return ev.Claim
	case StreamAnswered:
		return ev.Claim
	case StreamPromptResult:
		return ev.Claim
	case StreamClosed:
		return ev.Claim
	case StreamLateRefusal:
		return ev.Claim
	case PromptAcked:
		return ev.Claim
	case PromptRefused:
		return ev.Claim
	case Timer:
		return ev.Claim
	case StalePlugin:
		return ev.Claim
	case RecordedDeath:
		return ev.Claim
	case ReportSettled:
		return ev.Claim
	case PodUpdateOpen:
		return ev.Claim
	case PodUpdateEnded:
		return ev.Claim
	case RoundHoldReleased:
		return ev.Claim
	case PodUpdateSignalled:
		return ev.Claim
	case RequestSpawn:
		return ev.Claim
	case RequestRegister:
		return ev.Claim
	case RequestReady:
		return ev.Claim
	case RequestEnd:
		return ev.Claim
	case RequestFreshSession:
		return ev.Claim
	case RequestStop:
		return ev.Claim
	case RequestTreeClose:
		return ev.Claim
	case RequestSpawnRetire:
		return ev.Claim
	case RequestIssueClose:
		return ev.Claim
	case RequestOperatorClose:
		return ev.Claim
	case RequestRetry:
		return ev.Claim
	case RequestAskedRetry:
		return ev.Claim
	case RequestDeliver:
		return ev.Claim
	case RequestExit:
		return ev.Claim
	case RequestTurnOutcome:
		return ev.Claim
	case RequestCompact:
		return ev.Claim
	case CompactEnded:
		return ev.Claim
	case ResumePause:
		return ev.Claim
	case MessageMarked:
		return ev.Claim
	case OverMoved:
		return ev.Claim
	case SignOffMarked:
		return ev.Claim
	case PodSessionTaken:
		return ev.Claim
	case SessionConflict:
		return ev.Claim
	case NewTriesSpent:
		return ev.Claim
	}
	return ""
}

func copyClaim(c Claim) Claim {
	c.WorkAdvance.IDs = slices.Clone(c.WorkAdvance.IDs)
	for _, field := range []**runtime.HarnessHandoff{&c.Handoff, &c.BoundHarness} {
		if *field != nil {
			h := **field
			h.Target = *cloneLocator(&h.Target)
			h.Previous = cloneLocator(h.Previous)
			if h.RetryOf != nil {
				prior := *h.RetryOf
				h.RetryOf = &prior
			}
			h.Commitment = slices.Clone(h.Commitment)
			*field = &h
		}
	}
	c.Locator = cloneLocator(c.Locator)
	c.AwaitsPod = cloneLocator(c.AwaitsPod)
	c.RegisteredPods = c.RegisteredPods.clone()
	if c.WakePlace != nil {
		place := *c.WakePlace
		c.WakePlace = &place
	}
	if c.WorkingRepository != nil {
		repo := *c.WorkingRepository
		c.WorkingRepository = &repo
	}
	if c.PendingEnrollment != nil {
		r := *c.PendingEnrollment
		c.PendingEnrollment = &r
	}
	if c.Enrollment != nil {
		e := *c.Enrollment
		c.Enrollment = &e
	}
	if c.Pending != nil {
		d := *c.Pending
		if d.TaskLaunch != nil {
			launch := *d.TaskLaunch
			d.TaskLaunch = &launch
		}
		c.Pending = &d
	}
	c.BootTokenHash = bytes.Clone(c.BootTokenHash)
	c.CapabilityHash = bytes.Clone(c.CapabilityHash)
	c.TerminalCapabilityHash = bytes.Clone(c.TerminalCapabilityHash)
	c.RoleEntries = maps.Clone(c.RoleEntries)
	c.LaunchFailureTimes = slices.Clone(c.LaunchFailureTimes)
	c.Readmissions = maps.Clone(c.Readmissions)
	c.TurnOutcomes = slices.Clone(c.TurnOutcomes)
	c.EndedWork = c.EndedWork.clone()
	c.SessionRun.Endings = slices.Clone(c.SessionRun.Endings)
	return c
}

func cloneLocator(loc *runtime.Locator) *runtime.Locator {
	if loc == nil {
		return nil
	}
	copied := *loc
	return &copied
}
