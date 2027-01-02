// Package sessionlog is the harness log: a Postgres database of the harness's own, where each
// session is an ordered sequence of events. Postgres keeps the order, refuses a fenced write whose
// lease epoch is not the live one, and wakes listeners with NOTIFY agentsession on every commit
// that adds an event. The log needs PostgreSQL 18 or later; its migration refuses an older server.
package sessionlog

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// Log is the harness log. Create, AppendInput, AppendResult and Write commit their events in one
// transaction each, under the session row's lock, which assigns the session's next seqs.
type Log interface {
	CreateWithOpts(ctx context.Context, creator event.Actor, s SessionSpec, opts CreateOpts) (uuid.UUID, error)
	Create(ctx context.Context, creator event.Actor, s SessionSpec) (uuid.UUID, error)
	CreateTaskChild(ctx context.Context, s SessionSpec, parentEpoch int64, task string) (uuid.UUID, error)
	Children(ctx context.Context, parent uuid.UUID) ([]uuid.UUID, error)
	Head(ctx context.Context, sid uuid.UUID) (Head, error)
	Activities(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Activity, error)
	StopStatus(ctx context.Context, sid uuid.UUID) (StopStatus, error)
	ModelAttempt(ctx context.Context, sid uuid.UUID, turn int, attemptID string) (event.Event, error)
	OpenReplay(ctx context.Context, sid uuid.UUID, afterSeq *int64) (*Replay, ReplayStart, error)
	StopOutcome(ctx context.Context, sid uuid.UUID, deliveryID string) (StopOutcome, error)
	ReserveAutomaticCompaction(ctx context.Context, sid uuid.UUID, epoch int64, w AutomaticWindow) (AutomaticReservation, error)
	CommitAutomaticCompaction(ctx context.Context, sid uuid.UUID, epoch int64, id uuid.UUID, ev event.Event) (int64, error)
	AbandonAutomaticCompaction(ctx context.Context, sid uuid.UUID, epoch int64, id uuid.UUID) (int64, error)
	StopSettlement(ctx context.Context, sid uuid.UUID, deliveryID string) (StopSettlement, error)
	WaitStopOutcome(ctx context.Context, sid uuid.UUID, deliveryID string) (StopOutcome, error)
	WaitStopSettled(ctx context.Context, sid uuid.UUID, deliveryID string) (StopSettlement, error)
	AppendInput(ctx context.Context, sid uuid.UUID, actor event.Actor, in event.Event, opts AppendOpts) (seq int64, dup bool, err error)
	AppendResult(ctx context.Context, sid uuid.UUID, evs ...event.Event) ([]int64, error)
	AppendEvidence(ctx context.Context, sid uuid.UUID, reporter ExecutorCredential, ev event.Event) (int64, error)
	Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error)
	WriteChunks(ctx context.Context, sid uuid.UUID, epoch int64, callID string, from int, chunks [][]byte) error
	AcquireLease(ctx context.Context, sid uuid.UUID, owner string, alone bool) (Taken, error)
	Lease() time.Duration
	Renew(ctx context.Context, held ...Held) (fenced []uuid.UUID, err error)
	Release(ctx context.Context, sid uuid.UUID, epoch int64) error
	ReleaseUnreadable(ctx context.Context, sid uuid.UUID, epoch int64, reason string) error
	ForgetLostLease(ctx context.Context, sid uuid.UUID, epoch int64) error
	RecordSessionFault(ctx context.Context, sid uuid.UUID, epoch, head, failedAt int64, unreadable bool, reason string) error
	Permit(ctx context.Context, sid uuid.UUID, actor event.Actor, action access.Action) error
	Load(ctx context.Context, sid uuid.UUID) (Snapshot, error)
	Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error)
	Raw(ctx context.Context, sid uuid.UUID, seq int64) ([]byte, error)
	ToolExecutors(ctx context.Context, sid uuid.UUID) ([]string, error)
	Chunks(ctx context.Context, sid uuid.UUID, callID string, from, to int) ([]byte, error)
	Wake(ctx context.Context) (<-chan Notice, error)
	Follow(ctx context.Context, subscriber string) (<-chan Notice, error)
	PutAgentDefinition(ctx context.Context, name string, body []byte) (digest string, err error)
	AgentDefinition(ctx context.Context, digest string) (name string, body []byte, err error)
	RecordAgentDefinition(ctx context.Context, sid uuid.UUID, epoch int64, origin, digest string) error
	RegisterExecutor(ctx context.Context, r Registration) (uuid.UUID, error)
	FenceExecutor(ctx context.Context, f Fence) (int64, []uuid.UUID, error)
	ResolveExecutor(ctx context.Context, id string) (Executor, error)
	ExecutorIncarnations(ctx context.Context, ids []string) (map[string]uuid.UUID, error)
	RemoveExecutor(ctx context.Context, id string) error
}

// AppendOpts are AppendInput's conditions, judged under the session row's lock. IfIdle refuses the
// input with ErrBusy while a turn is open or a wake input waits for a turn; IfBusy refuses it with
// ErrIdle otherwise. WakeWhenAllOf makes an input wake the session only when every listed delivery
// id, its own counting as present, is already in the session; otherwise it is kept quiet.
type AppendOpts struct {
	IfIdle             bool
	IfBusy             bool
	WakeWhenAllOf      []string
	SourceLease        *Held
	RequireRunnable    bool
	ObservedQuarantine *string
	ValidateInput      func() error
}

type CreateOpts struct {
	ParentEpoch *int64
	ToolUser    string
}

// SessionSpec is what a session is created with. Root is the session itself for a root session
// (uuid.Nil asks Create to use the new id, or the parent's root for a child). Key names a session
// uniquely among its parent's children or among roots of the same owner.
type SessionSpec struct {
	Parent      *uuid.UUID
	Root        uuid.UUID
	Key         string
	Agent       string
	AgentDigest string
	AgentOrigin string
	Workspace   *event.WorkspaceRef
	Depth       int
	Tools       []string
	Env         map[string]string
}

// Executor is an executor's record: where it serves, and the bearer token it accepts. Only the
// driver's role may read the token.
type Executor struct {
	ID          string
	URL         string
	Token       string
	Incarnation uuid.UUID
}

type Registration struct {
	Executor
	HostRef         string
	Evidence        string
	EvidenceReasons []string
	RecordDirID     uuid.UUID
	Pod             *PodPlacement
}

type PodPlacement struct {
	Namespace string
	Name      string
	Container string
}

// ExecutorCredential identifies the reporter by its current registration and bearer.
type ExecutorCredential struct {
	ExecutorID  string
	Incarnation uuid.UUID
	Token       string
}

// Fence identifies the incarnation and the proof that it can no longer run.
type Fence struct {
	ExecutorID  string
	Incarnation uuid.UUID
	HostRef     string
	Method      string
	Proof       string
}

type Activity struct {
	Activity string
	Waiting  int
}
type StopOutcome struct {
	RequestSeq       int64
	CompleteSeq      int64
	SettledInputSeqs []int64
	Migrated         bool
}

type StopSettlement struct {
	Outcome  StopOutcome
	Complete bool
	Migrated bool
	Settled  bool
	Held     []string
}

type PendingStop struct {
	Seq        int64
	DeliveryID string
	Since      time.Time
}

type EvidenceWait struct {
	event.Incarnation
	HostRef    string
	Generation int64
	Lost       bool
	Evidence   string
}

type OpenCall struct {
	CallID     string
	ExecutorID string
}

type StopStatus struct {
	Pending          []PendingStop
	HeldBy           []uuid.UUID
	OpenTurn         int
	OpenCalls        []OpenCall
	AwaitingEvidence []EvidenceWait
	Awaiting         []uuid.UUID
	Quarantined      []uuid.UUID
	LegacyNamespaces []string
}

// Head describes the session and the committed facts needed to resume it.
type Head struct {
	ID               uuid.UUID
	Spec             SessionSpec
	DefinitionOrigin string
	DefinitionDigest string
	Owner            event.Actor
	Ancestors        []uuid.UUID
	ToolUser         *string
	LeaseOwner       string
	Epoch            int64
	ExpiresAt        time.Time
	HeadSeq          int64
	CheckpointSeq    int64
	StopPending      []int64
	HeldBy           []uuid.UUID
	Reapers          map[string]ReaperState
	AwaitingEvidence bool
	StopCut          int64
	OpenTurn         int
	PendingInputs    []int64
	OpenCalls        []string
	CompactPending   bool
	CompactSeq       int64
	// AutomaticCompaction is the reservation an automatic compaction worker holds, nil for none.
	// A taker reads it to retire work its holder will not finish.
	AutomaticCompaction *AutomaticReservation
	QuarantineReason    string
	UnreadableAt        int64
	FaultCount          int
	CreatedAt           time.Time
}

type ReaperState struct {
	LastReserved      int64              `json:"last_reserved"`
	SettledReserved   int64              `json:"settled_reserved"`
	Generation        int64              `json:"generation"`
	LastStarted       int64              `json:"last_started"`
	Cutoff            int64              `json:"cutoff"`
	Lost              []int64            `json:"lost"`
	Fenced            bool               `json:"fenced"`
	CgroupIDs         map[int64]uint64   `json:"cgroup_ids"`
	RetiredCgroupIDs  map[uint64][]int64 `json:"retired_cgroup_ids"`
	DrainedGeneration int64              `json:"drained_generation"`
}

// Snapshot is what a driver resumes a session from. Checkpoint is the newest checkpoint event, nil
// for none, and Tail every event after the seq it covers (after seq 0 without one), the checkpoint
// itself included. Inputs and Calls are the unfinished inputs and the unfinished calls' planned
// and started events at or before that seq, which the tail does not hold. BytesRead is the size of
// the bodies the load read.
type Snapshot struct {
	Head       Head
	Checkpoint *event.Event
	Tail       []event.Event
	Inputs     []event.Event
	Calls      []event.Event
	BytesRead  int64
	Rows       int64
	MinSeq     int64
}

// Quarantined refuses a new input to a session that a driver set aside.
type Quarantined struct{ Reason string }

func (e *Quarantined) Error() string { return "session set aside: " + e.Reason }

// Taken is a lease AcquireLease took. Suspect says a death of the holder's process before it
// marks the session resumed may be the session's doing: the lease before ended unmarked and was
// charged, or the holder's build already holds a death on this history.
type Taken struct {
	Epoch   int64
	Suspect bool
	// Holder is the capability of this acquisition, set only by AcquireLeaseAs. It is the
	// authority of the driver's own route; its secret never prints.
	Holder HolderCapability
}

var (
	// ErrHistory marks deterministic corruption found while decoding stored history, not I/O.
	ErrHistory = errors.New("sessionlog: invalid stored history")
	// ErrFenced is a fenced write, renewal or release whose epoch is not the session's live lease.
	ErrFenced               = errors.New("sessionlog: the lease epoch is not the session's live lease")
	ErrCommitOutcomeUnknown = pg.ErrCommitOutcomeUnknown
	// ErrHeld is an Acquire while another owner's lease is live.
	ErrHeld = errors.New("sessionlog: another lease on the session is live")
	// ErrSuspect is an AcquireLease, not alone, of a suspect session: nothing changed.
	ErrSuspect = errors.New("sessionlog: the session is a suspect and the driver holds another unmarked lease")
	// ErrBusy is an AppendInput with IfIdle while a turn is open or a wake input waits for one.
	ErrBusy = errors.New("sessionlog: the session is busy")
	// ErrCompactionBusy refuses a distinct manual request while the previous one has no result.
	ErrCompactionBusy = errors.New("sessionlog: a manual compaction is pending")
	// ErrStaleCompaction refuses an automatic outcome whose reservation is not the session's live one.
	ErrStaleCompaction = errors.New("sessionlog: the automatic compaction reservation is not the live one")
	// ErrRecapture refuses an automatic reservation whose captured head is no longer the session's.
	ErrRecapture = errors.New("sessionlog: the automatic compaction window must be captured again")
	// ErrLaunchConflict is a second reservation of one attempt id with other fields.
	ErrLaunchConflict = errors.New("sessionlog: the attempt is reserved with other fields")
	// ErrWorkspaceChanged refuses a call's reservation for a directory that is not the session's
	// workspace. Nothing was reserved, so nothing of the call can have forked.
	ErrWorkspaceChanged = errors.New("sessionlog: the call's directory is not the session's workspace")
	// ErrNoTicket names a launch ticket the session does not hold for this launcher.
	ErrNoTicket = errors.New("sessionlog: no such launch ticket")
	// ErrNoDrain is a drain of an instance no pending stop sealed.
	ErrNoDrain = errors.New("sessionlog: no pending stop names this drain")
	// ErrNotDrained refuses a challenge while an outside right of the instance can still fork.
	ErrNotDrained = errors.New("sessionlog: an outside launch ticket can still fork")
	// ErrGenerationDrained is an idle drain asked for a generation an authenticated report
	// already drained, whose reaper may end.
	ErrGenerationDrained = errors.New("sessionlog: the generation has drained")
	// ErrAttemptConflict means an attempt already has a different durable outcome or batch.
	ErrAttemptConflict = errors.New("sessionlog: model attempt has a different durable outcome")
	// ErrNoAttempt means no durable outcome exists for the requested model attempt.
	ErrNoAttempt     = errors.New("sessionlog: no such model attempt")
	ErrReplayChanged = errors.New("sessionlog: schema changed during replay")
	// ErrIdle is an AppendInput with IfBusy while no turn is open and no wake input waits for one.
	ErrIdle = errors.New("sessionlog: the session is idle")
	// ErrSchemaOld is CheckSchema's answer for a database that has not applied every migration the
	// binary embeds: run `legion-harness migrate` first.
	ErrSchemaOld   = errors.New("sessionlog: the database's schema is older than this binary's")
	ErrStopping    = fmt.Errorf("sessionlog: a stop of the session or an ancestor is pending: %w", ErrCancelled)
	ErrNoStop      = errors.New("sessionlog: no stop request has this delivery id")
	ErrStopNotDone = errors.New("sessionlog: stop completion still needs evidence")
	// ErrUseBegun is a second MCP use of one call, or one use id begun with another body. It is
	// ambiguous: the caller may not send again, and the call ends may_have_run.
	ErrUseBegun = errors.New("sessionlog: the call already has a use")
	// ErrStaleHelper is a use naming a helper right or generation that is not the current one.
	// Nothing was recorded, so the caller may retry against the new helper under a fresh use id.
	ErrStaleHelper = errors.New("sessionlog: the helper right or generation is not current")
	// ErrHeadMoved is a reply and plan whose expected head is not the session's head.
	ErrHeadMoved         = errors.New("sessionlog: the session head moved after the model request")
	ErrStaleReport       = errors.New("sessionlog: stale reaper report")
	ErrStaleGeneration   = errors.New("sessionlog: stale reaper generation")
	ErrCgroupRetired     = errors.New("sessionlog: cgroup is retired")
	ErrDirectoryRetiring = errors.New("sessionlog: directory is retiring")
	// ErrNoSession is a call that names a session the log does not hold.
	ErrNoSession = errors.New("sessionlog: no such session")
	// ErrNoDefinition is an AgentDefinition of a digest the log does not hold.
	ErrNoDefinition = errors.New("sessionlog: no such agent definition")
	// ErrNoExecutor is a ResolveExecutor of an id the log does not hold.
	ErrNoExecutor       = errors.New("sessionlog: no such executor")
	ErrIncarnationTaken = errors.New("sessionlog: executor incarnation already registered")
	ErrBadRegistration  = errors.New("sessionlog: invalid executor registration")
	// ErrResultExists is a tool_started for a call that already has a result.
	ErrResultExists = errors.New("sessionlog: the call already has a result")
	// ErrNotPlanned refuses a start, result or output for a call the session never planned.
	ErrNotPlanned = errors.New("sessionlog: the call was never planned")
	// ErrStarted is a second tool_started for one call.
	ErrStarted = errors.New("sessionlog: the call was already started")
	// ErrCancelled is a tool_started for a call whose turn already has a cancel_applied.
	ErrCancelled     = errors.New("sessionlog: the call's turn was cancelled")
	ErrForbidden     = errors.New("sessionlog: the actor may not take this action on the session")
	ErrDeliveryTaken = errors.New("sessionlog: another actor already used this delivery id in the session")
	// ErrWriter refuses an invalid actor or an event that does not belong to the caller's write method.
	ErrWriter = errors.New("sessionlog: the call does not take this event")
)
