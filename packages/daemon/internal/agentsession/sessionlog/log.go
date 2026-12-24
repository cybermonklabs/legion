// Package sessionlog is the harness log: a Postgres database of the harness's own, where each
// session is an ordered sequence of events. Postgres keeps the order, refuses a fenced write whose
// lease epoch is not the live one, and wakes listeners with NOTIFY agentsession on every commit
// that adds an event. The log needs PostgreSQL 18 or later; its migration refuses an older server.
package sessionlog

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// Log is the harness log. Create, AppendInput, AppendResult and Write commit their events in one
// transaction each, under the session row's lock, which assigns the session's next seqs.
type Log interface {
	// Create records a new session with no events and no lease, or returns a session with the same key.
	Create(ctx context.Context, creator event.Actor, s SessionSpec) (uuid.UUID, error)
	// CreateTaskChild commits a child and the input waking it together while the parent's
	// lease is live. The specification must name a parent and a stable task key.
	CreateTaskChild(ctx context.Context, s SessionSpec, parentEpoch int64, task string) (uuid.UUID, error)
	// Children are the children of parent that its close reaches: those not started detached, in
	// the order they were created.
	Children(ctx context.Context, parent uuid.UUID) ([]uuid.UUID, error)
	// Head reads the current session state without loading its history.
	Head(ctx context.Context, sid uuid.UUID) (Head, error)
	// AppendInput appends a gateway input (an input, or a cancel, compaction, close or workspace
	// request), unfenced. The actor's permission and any requested workspace are checked before
	// the delivery id. A permitted repeat by the same actor and relay returns the first seq,
	// even after the session ends.
	AppendInput(ctx context.Context, sid uuid.UUID, actor event.Actor, in event.Event, opts AppendOpts) (seq int64, dup bool, err error)
	// AppendResult appends an executor's results and output chunks, unfenced: a result is a fact
	// about a process that did run. A chunk is stored by (call, n) and answers seq 0; a repeated
	// chunk and a second result for one call append nothing, the latter answering the first
	// result's seq.
	// A chunk or result for a call this session never planned is refused with ErrNotPlanned.
	AppendResult(ctx context.Context, sid uuid.UUID, evs ...event.Event) ([]int64, error)
	// Write appends evs only while epoch is the session's lease epoch and the lease has not expired
	// by the database's clock, else it appends nothing and answers ErrFenced. A result for a call
	// that already has one appends nothing and answers the first result's seq.
	// A model reply with a request seq followed by one tool plan commits only if the locked
	// head is still that request seq. If it moved, Write appends neither and returns ErrHeadMoved.
	Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error)
	// WriteChunks stores a driver-side call's exact output as its chunks from, from+1, ..., fenced
	// by epoch as Write is. A chunk already stored under (call, n) stays; a call this session
	// never planned is refused with ErrNotPlanned.
	WriteChunks(ctx context.Context, sid uuid.UUID, epoch int64, callID string, from int, chunks [][]byte) error
	// AcquireLease takes the session's lease for owner under a new epoch. ErrHeld while another
	// lease is live. A driver with another lease not yet marked resumed passes alone false: a
	// suspect session (Taken.Suspect) is then refused with ErrSuspect, and nothing changes, so a
	// death of the process it may cause charges no other session.
	AcquireLease(ctx context.Context, sid uuid.UUID, owner string, alone bool) (Taken, error)
	// Lease is how long a lease lasts from its acquire or renewal, by the database's clock.
	Lease() time.Duration
	// Renew extends each of held's leases that is still live, in one transaction, and answers the
	// sessions of those it did not renew: run out, released, taken under a newer epoch, or gone.
	Renew(ctx context.Context, held ...Held) (fenced []uuid.UUID, err error)
	// Release ends a lease of epoch, so another driver can take it at once; ErrFenced once it
	// expired or was taken.
	Release(ctx context.Context, sid uuid.UUID, epoch int64) error
	// ReleaseUnreadable ends a lease of epoch as Release does, for a driver that found an event
	// or checkpoint layout of a later release: its build takes the session again only after a
	// driver decision or an operator's release. Nothing is counted against the session.
	ReleaseUnreadable(ctx context.Context, sid uuid.UUID, epoch int64, reason string) error
	// ForgetLostLease takes back what a live driver's lost lease of epoch would charge, the lease
	// lost before its holder marked the session resumed: no driver died. It changes nothing when
	// the charge already moved on.
	ForgetLostLease(ctx context.Context, sid uuid.UUID, epoch int64) error
	// RecordSessionFault records one repeatable failure on the current history under the
	// live lease. A stale observation changes nothing. At the limit it sets the session aside.
	RecordSessionFault(ctx context.Context, sid uuid.UUID, epoch, head, failedAt int64, unreadable bool, reason string) error
	// Permit checks an actor's action against the session's owner and ancestry without reading its events.
	Permit(ctx context.Context, sid uuid.UUID, actor event.Actor, action access.Action) error
	// Load reads the head row, the newest checkpoint, the events after the seq it covers, and the
	// unfinished inputs and calls at or before that seq. It never reads all events. Like Range, it
	// answers each event's raw bytes by their size alone (event.Event.RawSize).
	Load(ctx context.Context, sid uuid.UUID) (Snapshot, error)
	// Range reads the events with from <= seq <= to, in order, each with the size of its raw bytes
	// and not the bytes.
	Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error)
	// Raw reads the raw bytes of event seq, such as a model reply's provider output; nil for none.
	Raw(ctx context.Context, sid uuid.UUID, seq int64) ([]byte, error)
	// ToolExecutors names every executor that started a namespaced tool in the session.
	ToolExecutors(ctx context.Context, sid uuid.UUID) ([]string, error)
	// Chunks reads the exact bytes of call's output chunks from <= n < to, in order.
	Chunks(ctx context.Context, sid uuid.UUID, callID string, from, to int) ([]byte, error)
	// Wake yields a Notice for each commit that adds events (Seq is the new head), and one
	// with Seq 0 for each session the sweep finds with unfinished work and no live lease.
	// It yields Notice{} after a redial, before the sweep, because it may have missed commits.
	// The channel closes when ctx ends.
	Wake(ctx context.Context) (<-chan Notice, error)
	// Follow yields a Notice for every commit that adds events, until ctx ends. Like Wake it
	// redials, and after each redial it yields one Notice whose Session is uuid.Nil. subscriber
	// names the component that follows: its connection's application_name ends with it.
	Follow(ctx context.Context, subscriber string) (<-chan Notice, error)
	// PutAgentDefinition stores an agent definition's body under its digest ("sha256:<hex>") and
	// answers the digest; a body stored before keeps its row.
	PutAgentDefinition(ctx context.Context, name string, body []byte) (digest string, err error)
	// AgentDefinition reads the definition stored under digest; ErrNoDefinition for none.
	AgentDefinition(ctx context.Context, digest string) (name string, body []byte, err error)
	// RecordAgentDefinition publishes the driver-resolved definition under its live lease.
	RecordAgentDefinition(ctx context.Context, sid uuid.UUID, epoch int64, origin, digest string) error
	// RegisterExecutor replaces the registration of e.ID and returns a new incarnation,
	// regardless of e.Incarnation.
	RegisterExecutor(ctx context.Context, e Executor) (uuid.UUID, error)
	// ResolveExecutor reads executor id's record; ErrNoExecutor for none.
	ResolveExecutor(ctx context.Context, id string) (Executor, error)
	// ExecutorIncarnations reads all registered ids in one statement, omitting missing ids.
	ExecutorIncarnations(ctx context.Context, ids []string) (map[string]uuid.UUID, error)
	// RemoveExecutor deletes the registration of id, if present.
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
	// RequireRunnable refuses a new input while the session is set aside.
	RequireRunnable bool
	// ObservedQuarantine receives the reason, if any, at an admitted append's row lock.
	ObservedQuarantine *string
	// ValidateInput may refuse a new KindInput after permission, duplicate and state checks.
	// It must do no I/O: it runs under the session row lock.
	ValidateInput func() error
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
	Detached    bool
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
	ID    string
	URL   string
	Token string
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
// that can still start or are waiting for a result, CompactPending a request that no checkpoint or
// compaction_failed has answered, and ClosePending a close request.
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
	UnreadableAt int64
	FaultCount   int
	CreatedAt    time.Time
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
	// ErrHistory marks deterministic corruption found while decoding stored history, not I/O.
	ErrHistory = errors.New("sessionlog: invalid stored history")
	// ErrFenced is a fenced write, renewal or release whose epoch is not the session's live lease.
	ErrFenced = errors.New("sessionlog: the lease epoch is not the session's live lease")
	// ErrHeadMoved refuses a reply-and-plan batch after another event advanced the session.
	ErrHeadMoved = errors.New("sessionlog: the session head moved after the model request")
	// ErrHeld is an Acquire while another owner's lease is live.
	ErrHeld = errors.New("sessionlog: another lease on the session is live")
	// ErrSuspect is an AcquireLease, not alone, of a suspect session: nothing changed.
	ErrSuspect = errors.New("sessionlog: the session is a suspect and the driver holds another unmarked lease")
	// ErrBusy is an AppendInput with IfIdle while a turn is open or a wake input waits for one.
	ErrBusy = errors.New("sessionlog: the session is busy")
	// ErrIdle is an AppendInput with IfBusy while no turn is open and no wake input waits for one.
	ErrIdle = errors.New("sessionlog: the session is idle")
	// ErrSchemaOld is CheckSchema's answer for a database that has not applied every migration the
	// binary embeds: run `legion-harness migrate` first.
	ErrSchemaOld = errors.New("sessionlog: the database's schema is older than this binary's")
	// ErrEnded is an AppendInput to a session that has ended. A repeated delivery id is still
	// answered with its first entry.
	ErrEnded = errors.New("sessionlog: the session has ended")
	// ErrNoSession is a call that names a session the log does not hold.
	ErrNoSession = errors.New("sessionlog: no such session")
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
