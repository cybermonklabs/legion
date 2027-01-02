// Package sessionlog is the harness log: a Postgres database of the harness's own, where each
// session is an ordered sequence of events. Postgres keeps the order, refuses a fenced write whose
// lease epoch is not the live one, and wakes listeners with NOTIFY agentsession on every commit
// that adds an event. The log needs PostgreSQL 18 or later; its migration refuses an older server.
package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpspec"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// Log is the harness log. Create, AppendInput, AppendResult and Write commit their events in one
// transaction each, under the session row's lock, which assigns the session's next seqs.
type Log interface {
	Create(ctx context.Context, creator event.Actor, s SessionSpec) (uuid.UUID, error)
	// CreateFork records a new session and its opening checkpoint in the same transaction.
	// Its first event has seq s.Fork.Seq+1. A key already taken returns that session instead.
	CreateFork(ctx context.Context, id uuid.UUID, creator event.Actor, s SessionSpec, open event.Event) (uuid.UUID, error)
	// CreateTaskChild commits a child and the input waking it together while the parent's
	// lease is live. The specification must name a parent and a stable task key.
	CreateTaskChild(ctx context.Context, s SessionSpec, parentEpoch int64, task string) (uuid.UUID, error)
	// CreateForkTaskChild commits the fork, its opening checkpoint and the task input together
	// under the parent's live lease.
	CreateForkTaskChild(ctx context.Context, id uuid.UUID, s SessionSpec, open event.Event, parentEpoch int64, task string) (uuid.UUID, error)
	// Children are the children of parent that its close reaches: those not started detached, in
	// the order they were created.
	Children(ctx context.Context, parent uuid.UUID) ([]uuid.UUID, error)
	// OpenChildren includes detached children but excludes ended children.
	OpenChildren(ctx context.Context, parent uuid.UUID) ([]ChildRef, error)
	// TaskChild reads a task's child and whether the parent's task input committed, even if the
	// child is detached or ended. A missing child has a zero ID.
	TaskChild(ctx context.Context, parent uuid.UUID, callID string) (TaskChild, error)
	// AppendInput appends an input or request. An initial task input requires its parent's live
	// lease epoch; other inputs are unfenced. Permission is checked before finding
	// repeats. A repeated delivery by the same actor and relay or a repeated rewind request
	// by the same actor returns the first seq, even after the session ends.
	// Delivery ids starting with "rewound:" are reserved for replacements made by the log.
	AppendInput(ctx context.Context, sid uuid.UUID, actor event.Actor, in event.Event, opts AppendOpts) (seq int64, dup bool, err error)
	AppendResult(ctx context.Context, sid uuid.UUID, evs ...event.Event) ([]int64, error)
	Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error)
	Spend(ctx context.Context, key string, day time.Time) (float64, error)
	// WriteFramed appends one fenced checkpoint and its frames in the same transaction.
	WriteFramed(ctx context.Context, sid uuid.UUID, epoch int64, ev event.Event, frames [][]byte) (int64, error)
	// WriteChunks stores a driver-side call's exact output as its chunks from, from+1, ..., fenced
	// by epoch as Write is. A chunk already stored under (call, n) stays; a call this session
	// never planned is refused with ErrNotPlanned.
	WriteChunks(ctx context.Context, sid uuid.UUID, epoch int64, callID string, from int, chunks [][]byte) error
	AcquireLease(ctx context.Context, sid uuid.UUID, owner string, alone bool) (Taken, error)
	Lease() time.Duration
	Renew(ctx context.Context, held ...Held) (fenced []uuid.UUID, err error)
	Release(ctx context.Context, sid uuid.UUID, epoch int64) error
	ReleaseUnreadable(ctx context.Context, sid uuid.UUID, epoch int64, reason string) error
	ForgetLostLease(ctx context.Context, sid uuid.UUID, epoch int64) error
	RecordSessionFault(ctx context.Context, sid uuid.UUID, epoch, head, failedAt int64, unreadable bool, reason string) error
	Permit(ctx context.Context, sid uuid.UUID, actor event.Actor, action access.Action) error
	// Head reads the session row without reading its events.
	Head(ctx context.Context, sid uuid.UUID) (Head, error)
	// Checkpoint reads the latest checkpoint at or before at, else the first, or nil if none.
	Checkpoint(ctx context.Context, sid uuid.UUID, at int64) (*event.Event, error)
	Checkpoints(ctx context.Context, sid uuid.UUID) ([]CheckpointRef, error)
	NewestRewind(ctx context.Context, sid uuid.UUID) (*CheckpointRef, error)
	// Line returns the line at at, including each retained source prefix of a fork.
	// It returns ErrNoSession if sid does not exist.
	Line(ctx context.Context, sid uuid.UUID, at int64) ([]SeqRange, error)
	// ConfirmRewound returns the committed checkpoint's seq or zero under the shared answer lock.
	ConfirmRewound(ctx context.Context, sid uuid.UUID, requestSeq int64) (int64, error)
	// Load reads the head row, the newest checkpoint, the events after the seq it covers, and the
	// unfinished inputs and calls at or before that seq. It never reads all events. Like Range, it
	// answers each event's raw bytes by their size alone (event.Event.RawSize).
	Load(ctx context.Context, sid uuid.UUID) (Snapshot, error)
	// Newest reads the newest event of kind whose seq is at most atOrBefore, with its raw size.
	Newest(ctx context.Context, sid uuid.UUID, kind event.Kind, atOrBefore int64) (event.Event, bool, error)
	// Frames reads the PNG bytes of a checkpoint, in frame number order.
	Frames(ctx context.Context, sid uuid.UUID, checkpointSeq int64) ([][]byte, error)
	// Range reads the events with from <= seq <= to, in order, each with the size of its raw bytes
	// and not the bytes.
	Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error)
	// CallPlanned reports whether the session planned callID by seq at, inclusive.
	CallPlanned(ctx context.Context, sid uuid.UUID, callID string, at int64) (bool, error)
	// Raw reads the raw bytes of event seq, such as a model reply's provider output; nil for none.
	Raw(ctx context.Context, sid uuid.UUID, seq int64) ([]byte, error)
	ToolExecutors(ctx context.Context, sid uuid.UUID) ([]string, error)
	// Chunks reads the exact bytes of call's output chunks from <= n < to, in order.
	Chunks(ctx context.Context, sid uuid.UUID, callID string, from, to int) ([]byte, error)
	Wake(ctx context.Context) (<-chan Notice, error)
	Follow(ctx context.Context, subscriber string) (<-chan Notice, error)
	PutAgentDefinition(ctx context.Context, name string, body []byte) (digest string, err error)
	AgentDefinition(ctx context.Context, digest string) (name string, body []byte, err error)
	// MCPServers reads client-supplied servers, including headers only the driver may read.
	MCPServers(ctx context.Context, sid uuid.UUID) ([]mcpspec.ServerSpec, error)
	// RegisterExecutor replaces the registration of e.ID and returns a new incarnation,
	// regardless of e.Incarnation.
	RegisterExecutor(ctx context.Context, e Executor) (uuid.UUID, error)
	ResolveExecutor(ctx context.Context, id string) (Executor, error)
	// ExecutorWorkdir reads a registry entry's workspace without reading its bearer token.
	ExecutorWorkdir(ctx context.Context, id string) (string, error)
	// ExecutorIncarnations reads all registered ids in one statement, omitting missing ids.
	ExecutorIncarnations(ctx context.Context, ids []string) (map[string]uuid.UUID, error)
	RemoveExecutor(ctx context.Context, id string) error
}

// AppendOpts are AppendInput's conditions, judged under the session row's lock. IfIdle refuses the
// input with ErrBusy while a turn is open or a wake input waits for a turn; IfBusy refuses it with
// ErrIdle otherwise. WakeWhenAllOf makes an input wake the session only when every listed delivery
// id, its own counting as present, is already in the session; otherwise it is kept quiet.
type AppendOpts struct {
	IfIdle        bool
	IfBusy        bool
	WakeWhenAllOf []string
	ParentEpoch   int64 // The parent's lease epoch for a task input; zero for other inputs.
	// RequireRunnable refuses a new input while the session is set aside.
	RequireRunnable bool
	// ObservedQuarantine receives the reason, if any, at an admitted append's row lock.
	ObservedQuarantine *string
	// ValidateInput may refuse a new KindInput after permission, duplicate and state checks.
	// It must do no I/O: it runs under the session row lock.
	ValidateInput func() error
	// IfNotClosing refuses a close with ErrEnded if a close was already requested.
	IfNotClosing bool
	// IfWorktreePending refuses a close with ErrHeadMoved if the worktree decision already committed.
	IfWorktreePending bool
	admitWake         func(ctx context.Context, tx pg.Tx, root, sid uuid.UUID, actor event.Actor, source event.Source, delivery string) (quiet bool, err error)
}

// SessionSpec is what a session is created with. Root is the session itself for a root session
// (uuid.Nil asks Create to use the new id, or the parent's root for a child). Detached children are
// not cancelled when their parent closes. Key names a session uniquely among its parent's children,
// or among roots of the same owner. After the creation checks pass, Create with a key already
// taken there returns that session instead of creating another.
type SessionSpec struct {
	Parent      *uuid.UUID
	Root        uuid.UUID
	Key         string
	BudgetKey   string
	Detached    bool
	Agent       string
	AgentDigest string
	AgentOrigin string
	AgentModels []string
	MCPServers  []mcpspec.ServerSpec
	// TaskHooks is creation-only; it belongs to the first input of a non-fork task child.
	TaskHooks       json.RawMessage
	Workspace       *event.WorkspaceRef
	Depth           int
	Tools           []string
	Env             map[string]string
	Fork            *ForkPoint
	OneTurn         bool
	ParentSeq       int64
	WorktreePending bool
	ParentEpoch     int64 // Creation-only: the parent's lease epoch for a task child.
	// CreationAttempt is the Dispatch run attempt that creates this root. It is write-once.
	CreationAttempt *uuid.UUID
}

// HasClientDefinition distinguishes inline source bytes from a pinned deployment file.
func (s SessionSpec) HasClientDefinition() bool {
	return strings.HasPrefix(s.AgentOrigin, "embedded:")
}

type ForkPoint struct {
	Session uuid.UUID
	Seq     int64
	Keep    []string // nil adds no tool restriction; an empty list withdraws every tool.
}

type ChildRef struct {
	ID        uuid.UUID
	ParentSeq int64 // Zero for a child with no recorded start seq; a rewind keeps it.
	Detached  bool
}

// Executor is an executor's record: where it serves, and the bearer token it accepts. Only the
// driver's role may read the token.
type Executor struct {
	ID      string
	URL     string
	Token   string
	Workdir string
	// Incarnation identifies the process that registered this record.
	Incarnation uuid.UUID
}

// State is a session's state on its head row.
type State string

const (
	StateOpen  State = "open"
	StateEnded State = "ended"
)

// Head is a session's row: its spec, its lease and what its log holds. ExpiresAt is zero when no
// lease was ever taken. PendingInputs are the wake inputs no turn has taken, OpenCalls the calls
// that can still start or are waiting for a result, CompactPending a manual request with no
// matching checkpoint or failure, and ClosePending a close request.
type Head struct {
	ID                uuid.UUID
	Spec              SessionSpec
	DefinitionOrigin  string
	DefinitionDigest  string
	Owner             event.Actor
	Ancestors         []uuid.UUID
	LeaseOwner        string
	Epoch             int64
	ExpiresAt         time.Time
	HeadSeq           int64
	CheckpointSeq     int64
	State             State
	OpenTurn          int
	PendingInputs     []int64
	OpenCalls         []string
	ChildEndPublished bool
	CompactPending    bool
	ClosePending      bool
	// QuarantineReason is nonempty while scheduling is suspended. State still describes
	// the transcript (open or ended); the suspension does not invent a turn or session end.
	QuarantineReason string
	// UnreadableAt is the first event the quarantining driver could not decode, or zero.
	UnreadableAt    int64
	FaultCount      int
	CreatedAt       time.Time
	PendingRewinds  []int64
	WorktreePending bool
}

// ForkDefinitionDigest identifies the source definition, never its mutable deployment name.
func (h Head) ForkDefinitionDigest() string {
	if h.Spec.AgentDigest != "" {
		return h.Spec.AgentDigest
	}
	return h.DefinitionDigest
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
}

var (
	ErrForkPoint     = errors.New("sessionlog: the fork point is not an event of the source's conversation")
	ErrRewinding     = errors.New("sessionlog: the session is rewinding; send the input again after the rewind")
	ErrRewindPoint   = errors.New("sessionlog: the rewind point is not an event of the session's conversation")
	ErrNotRewindable = errors.New("sessionlog: a child or one-turn session cannot be rewound")
	// ErrHistory marks deterministic corruption found while decoding stored history, not I/O.
	ErrHistory = errors.New("sessionlog: invalid stored history")
	// ErrFenced is a fenced write, renewal or release whose epoch is not the session's live lease.
	ErrFenced = errors.New("sessionlog: the lease epoch is not the session's live lease")
	// ErrHeadMoved refuses a rewind or a reply-and-plan batch whose expected head moved.
	ErrHeadMoved = errors.New("sessionlog: the session head moved")
	// ErrHeld is an Acquire while another owner's lease is live.
	ErrHeld = errors.New("sessionlog: another lease on the session is live")
	// ErrSuspect is an AcquireLease, not alone, of a suspect session: nothing changed.
	ErrSuspect = errors.New("sessionlog: the session is a suspect and the driver holds another unmarked lease")
	// ErrBusy is an AppendInput with IfIdle while a turn is open or a wake input waits for one.
	ErrBusy = errors.New("sessionlog: the session is busy")
	// ErrCompactionBusy refuses a distinct manual request while the previous one has no result.
	// A driver ending the session receives it if it still owes such a result.
	ErrCompactionBusy = errors.New("sessionlog: a manual compaction is pending")
	// ErrIdle is an AppendInput with IfBusy while no turn is open and no wake input waits for one.
	ErrIdle = errors.New("sessionlog: the session is idle")
	// ErrSchemaOld is CheckSchema's answer for a database that has not applied every migration the
	// binary embeds: run `legion-harness migrate` first.
	ErrSchemaOld = errors.New("sessionlog: the database's schema is older than this binary's")
	// ErrEnded is an AppendInput to a session that has ended. A repeated delivery id is still
	// answered with its first entry.
	ErrEnded = errors.New("sessionlog: the session has ended")
	// ErrClosing refuses a rewind checkpoint when a close request has already committed.
	ErrClosing = errors.New("sessionlog: the session is closing")
	// ErrNoSession is a call that names a session the log does not hold.
	ErrNoSession = errors.New("sessionlog: no such session")
	// ErrSessionExists is a creation whose id is taken but whose key does not match a session.
	ErrSessionExists = errors.New("sessionlog: session id already exists")
	// ErrNoDefinition is an AgentDefinition of a digest the log does not hold.
	ErrNoDefinition = errors.New("sessionlog: no such agent definition")
	// ErrNoExecutor is a ResolveExecutor of an id the log does not hold.
	ErrNoExecutor = errors.New("sessionlog: no such executor")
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
