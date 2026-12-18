package consumernames

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// Operation names a step of the protocol, for the counters' callback (Config.Observe).
type Operation string

const (
	// OperationSelect is the read that admits a call: its refusals are counted.
	OperationSelect Operation = "select"
	// OperationCreate is Ensure's create of a logical name with no current.
	OperationCreate Operation = "create"
	// OperationReplace is Replace.
	OperationReplace Operation = "replace"
	// OperationDelete is Delete.
	OperationDelete Operation = "delete"
	// OperationRecover is Step 0's settlement of an operation another call left open.
	OperationRecover Operation = "recover"
	// OperationMissingCurrent is the create of a current the server no longer holds.
	OperationMissingCurrent Operation = "missing_current"
	// OperationLastFloor is RecordLastFloor.
	OperationLastFloor Operation = "last_floor"
	// OperationCleanup is the delete of a retired name.
	OperationCleanup Operation = "cleanup"
)

// Outcome is how a step ended.
type Outcome string

const (
	OutcomeOK Outcome = "ok"
	// OutcomeAdopted is a candidate whose create's answer was lost, found by an info and
	// published.
	OutcomeAdopted Outcome = "adopted"
	// OutcomeRetired is an open operation whose candidate never landed, retired.
	OutcomeRetired Outcome = "retired"
	// OutcomeRefused is a call refused before anything changed: the cutover, lost selection
	// state, or no safe start.
	OutcomeRefused Outcome = "refused"
	// OutcomeConflict is a conditional write the store refused.
	OutcomeConflict Outcome = "conflict"
	// OutcomeLimit is a create refused at the stream's max_consumers.
	OutcomeLimit Outcome = "limit"
	OutcomeError Outcome = "error"
)

// Config is what Names runs on.
type Config struct {
	Store  Store
	Server Server
	// Prefix is the part of a physical name before its '~' (FreshName): "session" for a session
	// consumer, the logical name itself for a durable. A record of logical names only consumers of
	// that form, Prefix(logical)~<random>, and Fixed(logical) as an operation's old name alone
	// (check).
	Prefix func(logical string) string
	// Fixed is the name the family gave logical before this package, which the cutover's convert
	// replaces: s-<session id> for a session, the logical name for a durable. A record may name it
	// only as an open operation's old name, the consumer convert replaces or deletes. Required, as
	// Prefix is: a creator takes both from its family's Naming (FamilyNaming).
	Fixed func(logical string) string
	// Metadata is the metadata every consumer of logical carries, which the family's CreateFunc
	// writes: a consumer a record of logical names is logical's only when its own metadata holds
	// each of these (Owns); any other is never read for a floor, bound, updated, adopted or deleted
	// for logical. {LogicalMetadataKey: logical} when nil. The fixed name carries none and is
	// logical's by its name.
	Metadata func(logical string) map[string]string
	// Adopt, when set, checks a candidate the server holds that this call did not see created
	// (Step 0, or a create whose outcome was unknown) before it is published, beside the start
	// the operation reserved (adoptable): every setting the family's create gives that no
	// correction in place reaches, the settings nats-server refuses to update among them. op is
	// the open operation being settled, whose Old names any predecessor the candidate replaces.
	// An error wrapping ErrUnexpectedConsumer, naming the candidate, refuses it; any other error
	// is a read that failed, which the call returns as it is. Either leaves the operation open.
	// The settings an update can change, the filters among them, are the caller's to correct in
	// place before it delivers from the consumer.
	Adopt func(ctx context.Context, logical string, op Op, info *jetstream.ConsumerInfo) error
	// Floor is the family's ack floor of a consumer's info.
	Floor func(*jetstream.ConsumerInfo) uint64
	// StreamID reads the stream's identity, which a last floor must carry to count.
	StreamID func(ctx context.Context) (string, error)
	// RecordFloor, when set, records a floor Delete read before it deletes (the session
	// family's resume record) and answers the floor it recorded, which the record's start is
	// then set after.
	RecordFloor func(ctx context.Context, logical string, floor uint64) (uint64, error)
	// MissingRecord, when set, decides a key never written: an error refuses the call (Dispatch's
	// three durables, a daemon checkpoint with no selection row); nil makes it a new name.
	MissingRecord func(ctx context.Context, logical string) error
	// Owner names this process in each operation it reserves.
	Owner string
	// Observe, when set, hears each step and how it ended: the counters' callback.
	Observe func(Operation, Outcome)
	// Now is the clock; time.Now when nil.
	Now func() time.Time
	// SettleAge is how old an open operation whose candidate the server does not hold must be
	// before another call retires that candidate, and the clock skew this process allows beside an
	// abandoned candidate's until before it drops the name (Record.DropRetired), since another
	// host's clock wrote it: defaultSettleAge, 2 s, when 0.
	SettleAge time.Duration
	// Poll is how often a call waiting on such an operation reads again: 50 ms when 0.
	Poll time.Duration
	// CreateBound is the longest one create of the family's CreateFunc can run, the bound its
	// requests already run under (the creator's own constant). Names ends each create once it has
	// passed since the operation's reservation, the Reserved hook's time included, and sends none
	// past it (boundedCreate); it records it in each operation it reserves (Op.CreateWithin), so a
	// process that retires the candidate without seeing its create end keeps the name in the record
	// until the client's wait for that create has ended (Record.Abandoned, Cleanup). It is the
	// client's deadline only: nats-server serves a queued API request whenever it reaches it, so a
	// create the server applies past it leaves a consumer no record names, a stated limit (README,
	// "Lifetime"). Required.
	CreateBound time.Duration
	// CheckKey refuses a logical name before anything is written: CheckKey when nil. A
	// creator takes it from its family's Naming (FamilyNaming), whose rule is the family's own:
	// CheckDurableKey for a family keyed by DurableKey, Dispatch's three durables, a daemon's
	// legion-go-<project>-<kind>.
	CheckKey func(logical string) error
	// NativeFirstCreate keeps a family's native first create (CreateRequest.First answering a
	// Start with Native set) for a logical name with no record, whatever the cutover boundary: the
	// daemon's durables keep today's deliver policy new. A saved start and replay_from still win.
	// Such a first create may answer Seq 0, so its rule reads no stream; the publish then saves the
	// start the created consumer reports (its delivered stream sequence plus one), and a candidate
	// that never landed is created natively again. Off, the default and the session family's, a
	// native first create starts by start sequence at the boundary when one is set.
	NativeFirstCreate bool
	// NativeMissingCurrent has Ensure create a missing current (a record whose current the server
	// no longer holds: an outside delete, the server's inactivity removal) by the family's
	// first-create rule (CreateRequest.First) when that rule answers a native start, rather than at
	// the start the record proves (safeStart): the listener's durable is created again at deliver
	// policy new, as its fixed-mode create is. The reservation saves the start the rule answers as
	// the record's start, as a native first create's does, so a candidate lost before its publish
	// is created again by start sequence at that start (Step 0, retryNative). Off, the default and
	// the session family's, and for a rule that answers no native start, a missing current is
	// created again at the start by sequence the rule answers for the caller's own start when
	// Ensure is given one (CreateRequest.Lower), else at the start its record proves, or refused
	// (ErrNoSafeStart). Select with a create, and every other path that creates a missing current,
	// keep the start the record proves; SelectExisting creates none.
	NativeMissingCurrent bool
	// NoDelete says the family's Server cannot delete: at the stream's max_consumers a create is
	// answered ErrConsumerLimit at once, with none of the retired names read or deleted to free a
	// slot. Such a family calls no Replace, Delete or Cleanup, each of which needs the server's
	// delete: the daemon's durables, whose grant holds none.
	NoDelete bool
	// Reserved, when set, runs after each write that reserves a candidate (a create, a replace,
	// and Step 0's or a retry's fresh candidate), before any server call or create of that
	// operation, with the operation as written. An error ends the call with the operation open
	// and nothing destroyed: Dispatch opens the connection its generations are granted on here.
	Reserved func(ctx context.Context, logical string, op Op) error
	// StartWithin, when set, moves a start by sequence inside the stream before the protocol saves
	// it in the record: a create's (reserve: the saved start, a replay start, a first-create rule's
	// start by sequence, a missing current's safe start), the start Replace is given, a replace's
	// predecessor's floor + 1 (saveReplaceStart), a delete's floor + 1 (recordDeleteFloor), and the
	// saved start Step 0 relaunches a create at, which it writes again when it moved
	// (saveStartWithin). Every create of the operation reads the saved start, a retry's, the create
	// after a delete at the stream's max_consumers and the next holder's recover among them, so
	// none starts past the messages a stream that lost its tail stored after the loss once the
	// stream has grown back past the old start. An error stops the call before that start is
	// written, and so before anything is created or deleted: a replace reserved with its start
	// pending stays open with it pending, for Step 0. Dispatch's durables read the stream's ends
	// here; with none set, each start is saved as the protocol reads it.
	StartWithin func(ctx context.Context, logical string, start uint64) (uint64, error)
	// StartMoved, when set, hears each start StartWithin moved, once the write that saves it has
	// succeeded: read is the start the protocol read, saved the one the record saves. Dispatch's
	// durables say the move at ERROR here, so the line is written where the move is saved, whichever
	// process later creates or adopts the candidate.
	StartMoved func(logical string, read, saved uint64)
}

// StepError is a step of the protocol that failed on one physical name: a create, a delete, or the
// read of a floor. Every error a call returns from such a step is one.
type StepError struct {
	Logical   string
	Operation Operation
	// Physical is the name the step was on.
	Physical string
	Err      error
}

func (e *StepError) Error() string {
	return fmt.Sprintf("consumer names: %s of %s on %s: %v", e.Operation, e.Logical, e.Physical, e.Err)
}

func (e *StepError) Unwrap() error { return e.Err }

func stepError(logical string, operation Operation, physical string, err error) error {
	if err == nil {
		return nil
	}
	var step *StepError
	if errors.As(err, &step) || errors.Is(err, ErrConflict) {
		return err
	}
	return &StepError{Logical: logical, Operation: operation, Physical: physical, Err: err}
}

// reserved runs Config.Reserved on sel's operation.
func (n *Names) reserved(ctx context.Context, sel Selection) error {
	if n.cfg.Reserved == nil {
		return nil
	}
	return n.cfg.Reserved(ctx, sel.Logical, *sel.Record.Op)
}

// startWithin is start as the record saves it: moved inside the stream by Config.StartWithin, or
// start itself for a family that sets none and for a start of 0, which names no sequence.
func (n *Names) startWithin(ctx context.Context, logical string, start uint64) (uint64, error) {
	if n.cfg.StartWithin == nil || start == 0 {
		return start, nil
	}
	saved, err := n.cfg.StartWithin(ctx, logical, start)
	if err != nil {
		return 0, fmt.Errorf("consumer names: move %s's start %d inside the stream before it is saved: %w", logical, start, err)
	}
	return saved, nil
}

// startSaved runs Config.StartMoved for a start startWithin moved from read to saved, once the
// write that saves it has succeeded.
func (n *Names) startSaved(logical string, read, saved uint64) {
	if read != saved && n.cfg.StartMoved != nil {
		n.cfg.StartMoved(logical, read, saved)
	}
}

// Names runs the protocol for one family.
type Names struct {
	cfg Config
}

// New is Names over cfg. A cfg with no Prefix, no Fixed or no CreateBound is a program's error, so
// New panics on it before any call reads a name.
func New(cfg Config) *Names {
	if cfg.Prefix == nil || cfg.Fixed == nil {
		panic("consumernames: New needs Config.Prefix and Config.Fixed, its family's Naming")
	}
	if cfg.CreateBound <= 0 {
		panic("consumernames: New needs Config.CreateBound, the bound the family's creates run under")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.SettleAge <= 0 {
		cfg.SettleAge = defaultSettleAge
	}
	if cfg.Poll <= 0 {
		cfg.Poll = 50 * time.Millisecond
	}
	return &Names{cfg: cfg}
}

// Selection is a logical name's record as a call settled it.
type Selection struct {
	Logical string
	Record  Record
	// Revision is the record's store revision; 0 with Exists unset.
	Revision uint64
	// Exists says the store holds a record for the key.
	Exists bool
	// State is the store's sentinel as the call read it.
	State StoreState
	// Info is Record.Current's info as the call read it; nil when there is no current, when the
	// call read none (Delete), or when the server does not hold it (Missing).
	Info *jetstream.ConsumerInfo
	// Missing says Record.Current names a consumer the server does not hold, on a call that
	// creates no missing current (Select with no create, SelectExisting).
	Missing bool
	// Created says this call created Record.Current.
	Created bool
}

func (s Selection) with(record Record, revision uint64) Selection {
	s.Record, s.Revision, s.Exists = record, revision, true
	return s
}

// CreateRequest is how Ensure creates a logical name with no current.
type CreateRequest struct {
	Create CreateFunc
	// First is the family's first-create rule, for a key with no record, and for a missing current
	// under Config.NativeMissingCurrent or with the caller's own start (Lower).
	First func(ctx context.Context) (Start, error)
	// Lower, when above 0, is the caller's own start, honoured when it is below the saved one. A
	// missing current starts at the start by sequence First answers for it, rather than at the
	// start the record proves (missingStart).
	Lower uint64
}

// MaxConflicts bounds how often one call reads the record again after a refused write. A caller
// that runs its own loop over Names' steps, as the session family's restart does over
// SelectExisting and Replace, takes the same bound.
const MaxConflicts = 16

// defaultSettleAge is Config.SettleAge when a Config sets none, and the clock skew
// Record.DropRetired allows a dropper beside an abandoned candidate's until.
const defaultSettleAge = 2 * time.Second

// errSettleLater says Step 0 met an open operation too young to settle, and the call reads again.
var errSettleLater = errors.New("consumer names: an operation in flight is younger than the settle age")

func (n *Names) checkKey(logical string) error {
	if n.cfg.CheckKey != nil {
		return n.cfg.CheckKey(logical)
	}
	return CheckKey(logical)
}

func (n *Names) observe(op Operation, outcome Outcome) {
	if n.cfg.Observe != nil {
		n.cfg.Observe(op, outcome)
	}
}

func (n *Names) observeErr(op Operation, err error) {
	switch {
	case err == nil:
		n.observe(op, OutcomeOK)
	case errors.Is(err, ErrConflict):
		n.observe(op, OutcomeConflict)
	case errors.Is(err, ErrConsumerLimit):
		n.observe(op, OutcomeLimit)
	case errors.Is(err, ErrCutoverNotRun), IsSelectionStateLost(err), errors.Is(err, ErrNoSafeStart), errors.Is(err, ErrUnexpectedConsumer):
		n.observe(op, OutcomeRefused)
	default:
		n.observe(op, OutcomeError)
	}
}

// Select settles logical's record and returns it: it admits the call (Admit, lost selection
// state), runs Step 0 on an open operation, and reads the current consumer. A current the server
// does not hold is created again at the start the record proves safe when create is given
// (missing current), and is marked Missing otherwise; with no safe start the call stops with
// ErrNoSafeStart. Select creates no consumer for a key with no current: Ensure does.
func (n *Names) Select(ctx context.Context, logical string, create CreateFunc) (Selection, error) {
	return n.selectRecord(ctx, logical, create, nil, 0, createMissing)
}

// SelectExisting is Select for a caller that settles an open operation with create but creates no
// missing current: Step 0 runs with create as Select runs it, so an open create's or replace's
// candidate is adopted when the server holds it and a fresh one is created at the saved start in
// its place when it does not, and a current the server does not hold is then marked Missing, as
// Select with no create marks it, rather than created again. The session family's restart calls
// it: its fixed mode creates a consumer it finds missing only at a start an earlier restart left
// pending, and the fresh mode's pending start is the record's open operation.
func (n *Names) SelectExisting(ctx context.Context, logical string, create CreateFunc) (Selection, error) {
	return n.selectRecord(ctx, logical, create, nil, 0, markMissing)
}

// Resolve is Select for a call that reads no consumer: it admits the call and runs Step 0 without
// creating anything, and leaves Info unread, for a caller that holds the current's info already.
func (n *Names) Resolve(ctx context.Context, logical string) (Selection, error) {
	return n.selectRecord(ctx, logical, nil, nil, 0, skipCurrent)
}

// currentRead is what selectRecord does with the current once Step 0 has settled the record.
type currentRead int

const (
	// skipCurrent reads no consumer and leaves Info unread (Resolve, Delete, Cleanup).
	skipCurrent currentRead = iota
	// markMissing reads the current and marks one the server does not hold Missing
	// (SelectExisting).
	markMissing
	// createMissing reads the current and creates one the server does not hold again with the
	// call's create, or marks it Missing when the call gives none (Select, Ensure).
	createMissing
)

// selectRecord settles logical's record for every call, as Select documents it; current says what
// it does with the current after Step 0. first, Ensure's first-create rule, and lower, its
// caller's own start (CreateRequest.Lower), nil and 0 for every other call, are what a missing
// current starts by under Config.NativeMissingCurrent or with a caller's own start (missingStart).
func (n *Names) selectRecord(ctx context.Context, logical string, create CreateFunc, first func(context.Context) (Start, error), lower uint64, current currentRead) (Selection, error) {
	if err := n.checkKey(logical); err != nil {
		return Selection{}, err
	}
	var waitingSince time.Time
	var waitingFor string
	for conflicts := 0; ; {
		sel, err := n.read(ctx, logical)
		if err != nil {
			return sel, err
		}
		if op := sel.Record.Op; op != nil {
			next, err := n.settleOp(ctx, sel, create, func(candidate string) bool {
				// The wait is measured on this process's clock too, so a reservation stamped by a
				// clock ahead of this one is settled within one settle age of this call seeing it.
				if candidate != waitingFor {
					waitingFor, waitingSince = candidate, n.cfg.Now()
				}
				return n.cfg.Now().Sub(waitingSince) >= n.cfg.SettleAge
			})
			switch {
			case errors.Is(err, errSettleLater):
				if err := sleep(ctx, n.cfg.Poll); err != nil {
					return sel, fmt.Errorf("%w: %s's %s of %s: %w", ErrBusy, logical, op.Kind, op.Candidate, err)
				}
				continue
			case errors.Is(err, ErrConflict):
				if conflicts++; conflicts > MaxConflicts {
					return sel, err
				}
				continue
			case err != nil:
				return next, err
			}
			sel = next
		}
		if sel.Record.Current == "" || current == skipCurrent || sel.Info != nil {
			return sel, nil
		}
		info, err := n.info(ctx, logical, sel.Record.Current)
		if err == nil {
			sel.Info = info
			return sel, nil
		}
		if !errors.Is(err, ErrNotFound) {
			n.observeErr(OperationSelect, err)
			return sel, err
		}
		if create == nil || current == markMissing {
			sel.Missing = true
			return sel, nil
		}
		start, err := n.missingStart(ctx, sel, first, lower)
		if err != nil {
			n.observeErr(OperationMissingCurrent, err)
			return sel, err
		}
		created, err := n.reserve(ctx, sel, start, create, OperationMissingCurrent)
		if errors.Is(err, ErrConflict) {
			if conflicts++; conflicts > MaxConflicts {
				return created, err
			}
			continue
		}
		return created, err
	}
}

// read admits a call and reads logical's record, refusing one that names a consumer outside
// logical's family (check).
func (n *Names) read(ctx context.Context, logical string) (Selection, error) {
	sel := Selection{Logical: logical}
	state, err := n.cfg.Store.State(ctx)
	if err == nil {
		err = Admit(state)
	}
	if err != nil {
		n.observeErr(OperationSelect, err)
		return sel, err
	}
	sel.State = state
	record, revision, err := n.cfg.Store.Read(ctx, logical)
	if err == nil {
		err = n.check(logical, record)
	}
	switch {
	case err == nil:
		return sel.with(record, revision), nil
	case errors.Is(err, ErrNoRecord):
		if n.cfg.MissingRecord != nil {
			if err := n.cfg.MissingRecord(ctx, logical); err != nil {
				n.observe(OperationSelect, OutcomeRefused)
				return sel, err
			}
		}
		return sel, nil
	default:
		n.observeErr(OperationSelect, err)
		return sel, err
	}
}

// write writes record over sel's revision.
func (n *Names) write(ctx context.Context, sel Selection, record Record) (Selection, error) {
	revision, err := n.cfg.Store.Write(ctx, sel.Logical, record, sel.Revision)
	if err != nil {
		return sel, err
	}
	return sel.with(record, revision), nil
}

// lastFloorStart is the sequence after record's last floor, when that floor was read from name on
// this stream: both identities non-empty and equal, since a stream that carries no identity cannot
// be told from one recreated with its sequences begun again.
func (n *Names) lastFloorStart(ctx context.Context, record Record, name string) (uint64, bool, error) {
	lf := record.LastFloor
	if lf == nil || lf.Name != name || lf.StreamID == "" {
		return 0, false, nil
	}
	id, err := n.cfg.StreamID(ctx)
	if err != nil || id != lf.StreamID {
		return 0, false, err
	}
	return lf.Floor + 1, true, nil
}

// safeStart is the start the record proves for a missing current: the sequence after the record's
// last floor when that was read from the current on this stream (lastFloorStart), else the saved
// start, else ErrNoSafeStart. It never searches the server's other consumers and never uses a
// first-create rule.
func (n *Names) safeStart(ctx context.Context, sel Selection) (uint64, error) {
	record := sel.Record
	if start, ok, err := n.lastFloorStart(ctx, record, record.Current); err != nil || ok {
		return start, err
	}
	if record.Start > 0 {
		return record.Start, nil
	}
	return 0, fmt.Errorf("selection of %s names a missing consumer and no safe start is known: %w", sel.Logical, ErrNoSafeStart)
}

// missingStart is the start of sel's missing current, from one answer at most of first, the
// family's first-create rule (Ensure's): with Config.NativeMissingCurrent, the native start it
// answers; else, with lower, the caller's own start (CreateRequest.Lower), the start by sequence it
// answers for that start, as the family's fixed-mode create starts a missing consumer at the
// caller's start; else, a native answer without the option among it, the start the record proves
// (safeStart).
func (n *Names) missingStart(ctx context.Context, sel Selection, first func(context.Context) (Start, error), lower uint64) (Start, error) {
	if first != nil && (n.cfg.NativeMissingCurrent || lower > 0) {
		start, err := first(ctx)
		switch {
		case err != nil:
			return start, err
		case start.Native != "":
			if n.cfg.NativeMissingCurrent {
				return start, nil
			}
		case lower > 0:
			return start, nil
		}
	}
	start, err := n.safeStart(ctx, sel)
	return Start{Seq: start}, err
}

// Ensure returns logical's current consumer, and creates one when the record selects none: at the
// saved start, or the caller's lower one; for a key with no record at replay_from while the store
// is in replay mode, else at the family's first-create rule, no later than the cutover boundary
// unless the rule is native and Config.NativeFirstCreate keeps it. A current the server no longer
// holds is created again with Config.NativeMissingCurrent at the family's first-create rule when it
// answers a native start, else at the start by sequence the rule answers for the caller's own start
// (req.Lower) when there is one, else as Select creates it, at the start the record proves.
// created says this call created the current.
func (n *Names) Ensure(ctx context.Context, logical string, req CreateRequest) (Selection, bool, error) {
	for conflicts := 0; ; {
		sel, err := n.selectRecord(ctx, logical, req.Create, req.First, req.Lower, createMissing)
		if err != nil || sel.Record.Current != "" {
			return sel, sel.Created, err
		}
		start, err := n.startFor(ctx, sel, req)
		if err != nil {
			return sel, false, err
		}
		created, err := n.reserve(ctx, sel, start, req.Create, OperationCreate)
		if errors.Is(err, ErrConflict) {
			if conflicts++; conflicts > MaxConflicts {
				return created, false, err
			}
			continue
		}
		return created, err == nil, err
	}
}

func (n *Names) startFor(ctx context.Context, sel Selection, req CreateRequest) (Start, error) {
	if sel.Exists && sel.Record.Start > 0 {
		start := sel.Record.Start
		if req.Lower > 0 && req.Lower < start {
			start = req.Lower
		}
		return Start{Seq: start}, nil
	}
	if sel.State.ReplayFrom > 0 {
		return Start{Seq: sel.State.ReplayFrom}, nil
	}
	start, err := req.First(ctx)
	if err != nil {
		return Start{}, err
	}
	if n.cfg.NativeFirstCreate && start.Native != "" {
		return start, nil
	}
	if b := sel.State.Boundary; b > 0 {
		switch {
		case start.Native == NativeAll:
			// Every message the stream holds starts no later than the boundary already.
		case start.Native != "" || start.Seq > b:
			start = Start{Seq: b}
		}
	}
	return start, nil
}

// reserve writes a create of a fresh candidate at start, a start by sequence moved inside the
// stream first (startWithin), then creates and publishes it.
func (n *Names) reserve(ctx context.Context, sel Selection, start Start, create CreateFunc, operation Operation) (Selection, error) {
	read := start.Seq
	if start.Native == "" {
		seq, err := n.startWithin(ctx, sel.Logical, read)
		if err != nil {
			n.observeErr(operation, err)
			return sel, err
		}
		start.Seq = seq
	}
	record := sel.Record.clone()
	record.Op = &Op{Kind: OpCreate, Owner: n.cfg.Owner, Candidate: FreshName(n.cfg.Prefix(sel.Logical)), Native: start.Native, CreateWithin: n.cfg.CreateBound, ReservedAt: n.cfg.Now()}
	record.Start = start.Seq
	next, err := n.write(ctx, sel, record)
	if err != nil {
		n.observeErr(operation, err)
		return next, err
	}
	n.startSaved(sel.Logical, read, start.Seq)
	if err := n.reserved(ctx, next); err != nil {
		return next, err
	}
	return n.launch(ctx, next, create, operation)
}

// Replace replaces sel's current with a fresh consumer at start: it reserves the replace with the
// start, moved inside the stream first (startWithin), creates the candidate, publishes it and
// retires the predecessor, then deletes the predecessor. A start of 0 reserves the replace with its
// start pending (Op.StartPending), keeping the record's saved start, and the start is read from
// the predecessor's floor after the reservation (saveReplaceStart): such a replace has destroyed
// nothing, so a call that closes it without creating leaves the saved start as it was (plan §2,
// Step 0's replace with no start yet). At the stream's max_consumers it deletes the retired names
// the server holds and tries again, and then deletes the predecessor, whose start is saved, and
// creates the candidate: the cap is never updated.
func (n *Names) Replace(ctx context.Context, sel Selection, start uint64, create CreateFunc) (Selection, error) {
	if sel.Record.Current == "" {
		return sel, fmt.Errorf("consumer names: %s has no current to replace: %w", sel.Logical, ErrNotFound)
	}
	record := sel.Record.clone()
	record.Op = &Op{Kind: OpReplace, Owner: n.cfg.Owner, Old: sel.Record.Current, Candidate: FreshName(n.cfg.Prefix(sel.Logical)), StartPending: start == 0, CreateWithin: n.cfg.CreateBound, ReservedAt: n.cfg.Now()}
	if start > 0 {
		saved, err := n.startWithin(ctx, sel.Logical, start)
		if err != nil {
			n.observeErr(OperationReplace, err)
			return sel, err
		}
		record.Start = saved
	}
	next, err := n.write(ctx, sel, record)
	if err != nil {
		n.observeErr(OperationReplace, err)
		return next, err
	}
	if start > 0 {
		n.startSaved(sel.Logical, start, record.Start)
	}
	if err := n.reserved(ctx, next); err != nil {
		return next, err
	}
	if start == 0 {
		if next, err = n.saveReplaceStart(ctx, next); err != nil {
			n.observeErr(OperationReplace, err)
			return next, err
		}
	}
	return n.launch(ctx, next, create, OperationReplace)
}

// launch creates sel's open operation's candidate and publishes it. No name is sent to the
// server's create twice: each retry reserves a fresh candidate. A create whose outcome is unknown
// is settled with an info: a candidate the server holds is adopted, and one it does not is
// retired, kept named while its client may still wait for its create (rereserve), with a fresh
// candidate tried once in its place, by start sequence. At the stream's max_consumers the retired
// names the server holds are deleted and those it does not hold dropped (settleRetired), and a
// fresh candidate tried in place of the refused one, then a replace's predecessor, whose start is
// saved; a family that cannot delete (Config.NoDelete) is answered the cap at once. A candidate the
// server refused at the cap is not retired: the server answered its create, so it names no
// consumer, now or later, and a key whose every call meets the cap keeps a record of one size. A
// refusal the server answered leaves the operation open for Step 0.
func (n *Names) launch(ctx context.Context, sel Selection, create CreateFunc, operation Operation) (Selection, error) {
	predecessorDeleted, retried := false, false
	for attempt := 0; ; attempt++ {
		op := sel.Record.Op
		start := Start{Seq: sel.Record.Start, Native: op.Native}
		info, err := n.boundedCreate(ctx, create, *op, start)
		switch {
		case err == nil:
			return n.publish(ctx, sel, info, operation, OutcomeOK)
		case errors.Is(err, ErrConsumerLimit):
			// The server answered the create, so the candidate is no consumer, now or later: the
			// fresh one takes its place in the operation, and it is not retired.
			record := sel.Record.clone()
			switch {
			case n.cfg.NoDelete:
				n.observe(operation, OutcomeLimit)
				return sel, stepError(sel.Logical, operation, op.Candidate, err)
			case attempt == 0:
				record = n.settleRetired(ctx, sel.Logical, record, true)
			case op.Kind == OpReplace && op.Old != "" && !predecessorDeleted:
				if err := n.deleteOwned(ctx, sel.Logical, op.Old); err != nil {
					n.observe(operation, OutcomeError)
					return sel, stepError(sel.Logical, operation, op.Old, err)
				}
				predecessorDeleted = true
			default:
				n.observe(operation, OutcomeLimit)
				return sel, stepError(sel.Logical, operation, op.Candidate, err)
			}
			next, err := n.reserveFresh(ctx, sel, record, op.Native)
			if err != nil {
				n.observeErr(operation, err)
				return next, err
			}
			sel = next
			continue
		case answered(err):
			n.observe(operation, OutcomeError)
			return sel, stepError(sel.Logical, operation, op.Candidate, err)
		}
		found, infoErr := n.info(ctx, sel.Logical, op.Candidate)
		if infoErr == nil {
			return n.adopt(ctx, sel, found, operation)
		}
		if errors.Is(infoErr, ErrMalformedRecord) {
			n.observe(operation, OutcomeRefused)
			return sel, stepError(sel.Logical, operation, op.Candidate, infoErr)
		}
		if !errors.Is(infoErr, ErrNotFound) {
			// The read of the candidate failed: its error is kept with the create's, so a loss of
			// the connection it met stays one for the caller's retry.
			n.observe(operation, OutcomeError)
			return sel, stepError(sel.Logical, operation, op.Candidate, errors.Join(err, infoErr))
		}
		if retried {
			// The candidate is absent after a second failed create: that absence is the
			// candidate's, not the selected consumer's, so the create's error alone is returned.
			n.observe(operation, OutcomeError)
			return sel, stepError(sel.Logical, operation, op.Candidate, err)
		}
		retried = true
		next, werr := n.rereserve(ctx, sel, retryNative(sel))
		if werr != nil {
			n.observeErr(operation, werr)
			return next, werr
		}
		sel = next
	}
}

// boundedCreate runs create of op's candidate at start until op's create bound (Op.CreateWithin,
// else the family's Config.CreateBound) has passed since op's reservation (Op.ReservedAt), on this
// process's clock. The time the reserver spends after its reservation (its Config.Reserved hook
// among it) spends the create's budget, so the create ends no later than the bound after the
// reservation: a retirement, which comes after the reservation, keeps the candidate until no
// earlier than that (Record.Abandoned). A budget spent before the create is sent sends nothing and
// answers context.DeadlineExceeded, on which launch reads the candidate absent and goes on to a
// fresh one.
func (n *Names) boundedCreate(ctx context.Context, create CreateFunc, op Op, start Start) (*jetstream.ConsumerInfo, error) {
	within := op.CreateWithin
	if within <= 0 {
		within = n.cfg.CreateBound
	}
	left := within - n.cfg.Now().Sub(op.ReservedAt)
	if left <= 0 {
		return nil, fmt.Errorf("consumer names: the create of %s was not sent: its bound %s since its reservation at %s has passed: %w",
			op.Candidate, within, op.ReservedAt.Format(time.RFC3339Nano), context.DeadlineExceeded)
	}
	ctx, cancel := context.WithTimeout(ctx, left)
	defer cancel()
	return create(ctx, op.Candidate, start)
}

// rereserve retires sel's open operation's candidate, whose create may still be in flight, and
// reserves a fresh one, keeping native as the operation's native policy, then runs Config.Reserved
// on it. The retired candidate is kept named until its client's wait for the create has ended
// (abandonCandidate). The write also drops each retired name the server no longer holds, by
// DropRetired's rule (settleRetired), so a key whose every call retires a candidate (Step 0's
// settlement of the operation the call before left open, at a full cap or under a create the
// server keeps refusing) names only those whose create its client may still wait for, and each
// call reads only those.
func (n *Names) rereserve(ctx context.Context, sel Selection, native Native) (Selection, error) {
	record := n.settleRetired(ctx, sel.Logical, sel.Record.clone(), false)
	return n.reserveFresh(ctx, sel, n.abandonCandidate(record, *sel.Record.Op), native)
}

// reserveFresh writes record, sel's record as its caller settled it, with a fresh candidate in
// place of sel's open operation's, keeping native as the operation's native policy, reserved now
// by this process under its own create bound, then runs Config.Reserved on it.
func (n *Names) reserveFresh(ctx context.Context, sel Selection, record Record, native Native) (Selection, error) {
	retry := *sel.Record.Op
	retry.Candidate, retry.Native, retry.ReservedAt, retry.Owner, retry.CreateWithin = FreshName(n.cfg.Prefix(sel.Logical)), native, n.cfg.Now(), n.cfg.Owner, n.cfg.CreateBound
	record.Op = &retry
	next, err := n.write(ctx, sel, record)
	if err != nil {
		return next, err
	}
	return next, n.reserved(ctx, next)
}

// abandonCandidate is record with op's candidate retired and kept until its client's wait for the
// candidate's create has ended: now, on this process's clock, and the bound the reserving
// process's create ran under (op.CreateWithin), no longer than this family's own
// (Config.CreateBound), which is also the bound for an operation that records none. Every process
// of a family runs its creates under the one bound its creator sets, so a longer op.CreateWithin
// is a value a writer of the record chose: taken as it is, it would keep the candidate named, and
// read at every retirement, for as long as that writer said. A reserver whose bound is longer than
// this process's (a build that raised it, beside one that did not) can then land a create after
// the candidate is dropped: a create applied past the bound its retirer knows, the stated limit
// (README, "Lifetime").
func (n *Names) abandonCandidate(record Record, op Op) Record {
	within := op.CreateWithin
	if within <= 0 || within > n.cfg.CreateBound {
		within = n.cfg.CreateBound
	}
	return record.abandon(op.Candidate, n.cfg.Now().Add(within))
}

// retryNative is the native policy a fresh candidate retried in place of sel's open operation's
// keeps: none, so the retry starts by start sequence at the saved start, unless no start is saved
// (a native first create of Config.NativeFirstCreate whose candidate never reported one), where it
// keeps the operation's native policy, as today's first create does.
func retryNative(sel Selection) Native {
	if sel.Record.Start == 0 {
		return sel.Record.Op.Native
	}
	return ""
}

// answered reports whether err is the server's answer to a create rather than a create whose
// outcome is unknown.
func answered(err error) bool {
	var api *jetstream.APIError
	return errors.As(err, &api) || errors.Is(err, ErrConsumerLimit)
}

// publish makes sel's candidate, created as info, the current, and retires and deletes a
// replace's predecessor. Delivery from the candidate begins only after this returns. A predecessor
// whose delete the server confirmed is dropped from the retired names again, so a session replaced
// many times keeps a record of one size; one whose delete failed stays retired, for the cleanup. A
// refused drop leaves it retired too, and the cleanup finds it gone. A predecessor that is the
// fixed name (a convert's replace, settled here) is deleted and never retired, since a record's
// retired names are fresh ones alone (check): the replace stays open, its candidate now the
// current, until the server confirms that delete (finishFixedDelete), so a failed delete leaves the
// fixed name named by an open operation, which the next call's Step 0 deletes before anything else.
func (n *Names) publish(ctx context.Context, sel Selection, info *jetstream.ConsumerInfo, operation Operation, outcome Outcome) (Selection, error) {
	op := sel.Record.Op
	record := sel.Record.clone()
	record.Current = op.Candidate
	if info != nil && info.Config.DeliverPolicy == jetstream.DeliverByStartSequencePolicy && info.Config.OptStartSeq > 0 {
		record.Start = info.Config.OptStartSeq
	} else if info != nil && op.Native != "" && record.Start == 0 {
		// A native first create with no start saved: the consumer's own, the sequence after the
		// last one it reports delivered, which for a consumer that delivered nothing yet is the
		// first it will deliver.
		record.Start = info.Delivered.Stream + 1
	}
	record.LastFloor = nil
	old, fixedOld := "", false
	if op.Kind == OpReplace {
		old = op.Old
		if fixedOld = old == n.fixed(sel.Logical); !fixedOld {
			record = record.retire(old)
		}
	}
	// A convert's replace stays open, as record's own copy of it, until finishFixedDelete confirms
	// its fixed name's delete.
	if !fixedOld {
		record.Op = nil
	}
	next, err := n.write(ctx, sel, record)
	if err != nil {
		n.observeErr(operation, err)
		return next, err
	}
	next.Info, next.Created, next.Missing = info, true, false
	n.observe(operation, outcome)
	if old == "" {
		return next, nil
	}
	if fixedOld {
		// A delete that fails leaves the replace open for Step 0; this call serves the current.
		if done, err := n.finishFixedDelete(ctx, next); err == nil {
			done.Info, done.Created = next.Info, next.Created
			next = done
		}
		return next, nil
	}
	if err := n.deleteOwned(ctx, sel.Logical, old); err != nil {
		n.observe(OperationCleanup, OutcomeError)
		return next, nil
	}
	if !slices.Contains(next.Record.Retired, old) {
		return next, nil
	}
	kept, _ := next.Record.DropRetired(old, true, n.cfg.Now())
	if dropped, err := n.write(ctx, next, kept); err == nil {
		dropped.Info, dropped.Created = next.Info, next.Created
		next = dropped
	}
	return next, nil
}

// settleRetired is record, logical's, with each retired name the server does not hold dropped by
// DropRetired's rule (an abandoned candidate read absent stays until its create can no longer
// land, and this process's settle age after, the clock skew it allows), and, with deleteHeld, each
// name the server holds deleted to free its slot and dropped once the server confirms the delete.
// A name whose read fails, or that another key owns, stays for Cleanup. It reads each retired name
// once, so its reads are as many as the names the record keeps.
func (n *Names) settleRetired(ctx context.Context, logical string, record Record, deleteHeld bool) Record {
	now := n.cfg.Now()
	for _, name := range slices.Clone(record.Retired) {
		if name == record.Current {
			continue
		}
		_, err := n.info(ctx, logical, name)
		switch {
		case err == nil && deleteHeld:
			err := n.cfg.Server.Delete(ctx, name)
			n.observeErr(OperationCleanup, err)
			if err == nil {
				record, _ = record.DropRetired(name, true, now)
			}
		case errors.Is(err, ErrNotFound):
			record, _ = record.dropRetired(name, false, now, n.cfg.SettleAge)
		}
	}
	return record
}

// Delete deletes logical's current consumer: it reserves the delete, reads the consumer's floor
// (from listed when that is the current's info), records it (Config.RecordFloor) and writes the
// start after it, moved inside the stream (startWithin), deletes the consumer, and clears the
// current. The record and its start stay. A floor that cannot be read stops the call, and is never
// taken as 0. It answers the floor it recorded, 0 when it recorded none (no current, or a current
// the server no longer held).
func (n *Names) Delete(ctx context.Context, logical string, listed *jetstream.ConsumerInfo) (uint64, error) {
	for conflicts := 0; ; {
		floor, err := n.deleteOnce(ctx, logical, listed)
		if errors.Is(err, ErrConflict) {
			if conflicts++; conflicts <= MaxConflicts {
				continue
			}
		}
		n.observeErr(OperationDelete, err)
		return floor, err
	}
}

func (n *Names) deleteOnce(ctx context.Context, logical string, listed *jetstream.ConsumerInfo) (uint64, error) {
	sel, err := n.selectRecord(ctx, logical, nil, nil, 0, skipCurrent)
	if err != nil {
		return 0, err
	}
	current := sel.Record.Current
	if current == "" {
		return 0, nil
	}
	// The current must be logical's own before anything is reserved for it: a listed info is
	// checked as it is, and with none the server's info is read.
	if listed != nil && listed.Name == current {
		if err := n.Owns(logical, listed); err != nil {
			return 0, err
		}
	} else if _, err := n.info(ctx, logical, current); err != nil && !errors.Is(err, ErrNotFound) {
		return 0, err
	}
	record := sel.Record.clone()
	record.Op = &Op{Kind: OpDelete, Owner: n.cfg.Owner, Old: current, ReservedAt: n.cfg.Now()}
	if sel, err = n.write(ctx, sel, record); err != nil {
		return 0, err
	}
	var info *jetstream.ConsumerInfo
	if listed != nil && listed.Name == current {
		info = listed
	}
	before := sel.Record.Start
	var read uint64
	if sel, read, err = n.recordDeleteFloor(ctx, sel, info); err != nil {
		return 0, err
	}
	var floor uint64
	if read > 0 && (read != before || info != nil) {
		floor = read - 1
	}
	if err := n.cfg.Server.Delete(ctx, current); err != nil {
		return floor, stepError(logical, OperationDelete, current, err)
	}
	if _, err := n.clearDeleted(ctx, sel); err != nil {
		return floor, err
	}
	return floor, nil
}

// RecordLastFloor writes floor, read from consumer name on the stream streamID, as logical's last
// floor, when name is still the current and no operation is open. A floor of another name changes
// nothing. A key the family's rule refuses (checkKey) is refused before anything is read, as at
// every other entry point.
func (n *Names) RecordLastFloor(ctx context.Context, logical, name string, floor uint64, streamID string) error {
	if err := n.checkKey(logical); err != nil {
		return err
	}
	for conflicts := 0; ; {
		sel, err := n.read(ctx, logical)
		if err != nil {
			return err
		}
		if sel.Record.Current != name || sel.Record.Op != nil {
			return nil
		}
		if lf := sel.Record.LastFloor; lf != nil && *lf == (Floor{Floor: floor, Name: name, StreamID: streamID}) {
			return nil
		}
		record := sel.Record.clone()
		record.LastFloor = &Floor{Floor: floor, Name: name, StreamID: streamID}
		_, err = n.write(ctx, sel, record)
		if errors.Is(err, ErrConflict) {
			if conflicts++; conflicts <= MaxConflicts {
				continue
			}
		}
		n.observeErr(OperationLastFloor, err)
		return err
	}
}

// MissingStart is the start the record gives logical's current once the server no longer holds it
// (safeStart): the sequence after the record's last floor read from the current on this stream,
// else the saved start. Ensure's create saves it, moved inside the stream first where the family
// moves starts (Config.StartWithin), and creates the current there. A creator that finds its
// current gone says so with it before its next take-over. A record with no safe start is
// ErrNoSafeStart, as Ensure's create would be.
func (n *Names) MissingStart(ctx context.Context, logical string) (uint64, error) {
	if err := n.checkKey(logical); err != nil {
		return 0, err
	}
	sel, err := n.read(ctx, logical)
	if err != nil {
		return 0, err
	}
	return n.safeStart(ctx, sel)
}

// Cleanup deletes logical's retired names that the server holds, and drops from the record each
// retired name the server no longer holds. It answers how many it deleted. Only retired names are
// deleted, never the current, never by name pattern, and never a consumer of another key (Owns),
// which refuses the call as a malformed record. A retired candidate whose create may still land
// (Record.Abandoned) is dropped only once it is read absent at or after the time its client's wait
// for the create ends and this process's settle age after it (Config.SettleAge, the skew it allows
// between the retirer's clock, which wrote that time, and its own); until then it stays named, so
// a create that lands within its bound leaves a consumer the record names, which a later cleanup
// deletes. A refused write of the record leaves the names for the next cleanup, which finds them
// gone.
func (n *Names) Cleanup(ctx context.Context, logical string) (int, error) {
	sel, err := n.selectRecord(ctx, logical, nil, nil, 0, skipCurrent)
	if err != nil || len(sel.Record.Retired) == 0 {
		return 0, err
	}
	deleted, dropped := 0, false
	now := n.cfg.Now()
	record := sel.Record.clone()
	for _, name := range sel.Record.Retired {
		if name == sel.Record.Current {
			continue
		}
		_, err := n.info(ctx, logical, name)
		var gone bool
		switch {
		case err == nil:
			if err := n.cfg.Server.Delete(ctx, name); err != nil {
				n.observe(OperationCleanup, OutcomeError)
				continue
			}
			deleted++
			n.observe(OperationCleanup, OutcomeOK)
			record, gone = record.DropRetired(name, true, now)
		case errors.Is(err, ErrMalformedRecord):
			n.observe(OperationCleanup, OutcomeRefused)
			return deleted, err
		case errors.Is(err, ErrNotFound):
			record, gone = record.dropRetired(name, false, now, n.cfg.SettleAge)
		}
		dropped = dropped || gone
	}
	if !dropped {
		return deleted, nil
	}
	if _, err := n.write(ctx, sel, record); err != nil && !errors.Is(err, ErrConflict) {
		return deleted, err
	}
	return deleted, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
