package consumernames

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

type Operation string

const (
	OperationSelect         Operation = "select"
	OperationCreate         Operation = "create"
	OperationReplace        Operation = "replace"
	OperationDelete         Operation = "delete"
	OperationRecover        Operation = "recover"
	OperationMissingCurrent Operation = "missing_current"
	OperationLastFloor      Operation = "last_floor"
	OperationCleanup        Operation = "cleanup"
)

type Outcome string

const (
	OutcomeOK       Outcome = "ok"
	OutcomeAdopted  Outcome = "adopted"
	OutcomeRetired  Outcome = "retired"
	OutcomeRefused  Outcome = "refused"
	OutcomeConflict Outcome = "conflict"
	OutcomeLimit    Outcome = "limit"
	// OutcomeKept is a retired name a cleanup did not delete, because its read reported a pull
	// request waiting on it (Config.RequestWaiting).
	OutcomeKept  Outcome = "kept"
	OutcomeError Outcome = "error"
)

type Config struct {
	Store                Store
	Server               Server
	Prefix               func(logical string) string
	Fixed                func(logical string) string
	Metadata             func(logical string) map[string]string
	Adopt                func(ctx context.Context, logical string, info *jetstream.ConsumerInfo) error
	Floor                func(*jetstream.ConsumerInfo) uint64
	StreamID             func(ctx context.Context) (string, error)
	RecordFloor          func(ctx context.Context, logical string, floor uint64) (uint64, error)
	MissingRecord        func(ctx context.Context, logical string) error
	Owner                string
	Observe              func(Operation, Outcome)
	Now                  func() time.Time
	SettleAge            time.Duration
	Poll                 time.Duration
	CreateBound          time.Duration
	CheckKey             func(logical string) error
	NativeFirstCreate    bool
	NativeMissingCurrent bool
	NoDelete             bool
	// RequestWaiting, when set, is the family's reading of a retired name's info as a consumer a
	// pull request still waits on, which another process can be pulling. Cleanup and a launch at
	// the stream's max_consumers delete a retired name only after a read of it that succeeded and
	// that this reports false for: one it reports true for stays retired for a later cleanup, and a
	// name whose read failed stays too.
	RequestWaiting func(*jetstream.ConsumerInfo) bool
	Reserved       func(ctx context.Context, logical string, op Op) error
}

type StepError struct {
	Logical   string
	Operation Operation
	Physical  string
	Err       error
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

func (n *Names) reserved(ctx context.Context, sel Selection) error {
	if n.cfg.Reserved == nil {
		return nil
	}
	return n.cfg.Reserved(ctx, sel.Logical, *sel.Record.Op)
}

type Names struct {
	cfg Config
}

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

type Selection struct {
	Logical  string
	Record   Record
	Revision uint64
	Exists   bool
	State    StoreState
	Info     *jetstream.ConsumerInfo
	Missing  bool
	Created  bool
	Deleted  *Deletion
}

func (s Selection) with(record Record, revision uint64) Selection {
	s.Record, s.Revision, s.Exists = record, revision, true
	return s
}

type CreateRequest struct {
	Create CreateFunc
	First  func(ctx context.Context) (Start, error)
	Lower  uint64
}

const MaxConflicts = 16

const defaultSettleAge = 2 * time.Second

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

// observeCleanupDelete counts the answer of Cleanup's delete of a retired name: OutcomeOK, or
// OutcomeError for any error.
func (n *Names) observeCleanupDelete(op Operation, err error) {
	if err != nil {
		n.observe(op, OutcomeError)
		return
	}
	n.observe(op, OutcomeOK)
}

func (n *Names) Select(ctx context.Context, logical string, create CreateFunc) (Selection, error) {
	return n.selectRecord(ctx, logical, create, nil, 0, createMissing)
}

func (n *Names) SelectExisting(ctx context.Context, logical string, create CreateFunc) (Selection, error) {
	return n.selectRecord(ctx, logical, create, nil, 0, markMissing)
}

func (n *Names) Resolve(ctx context.Context, logical string) (Selection, error) {
	return n.selectRecord(ctx, logical, nil, nil, 0, skipCurrent)
}

type currentRead int

const (
	skipCurrent currentRead = iota
	markMissing
	createMissing
)

func (n *Names) selectRecord(ctx context.Context, logical string, create CreateFunc, first func(context.Context) (Start, error), lower uint64, current currentRead) (Selection, error) {
	if err := n.checkKey(logical); err != nil {
		return Selection{}, err
	}
	var waitingSince time.Time
	var waitingFor string
	var settled *Deletion
	for conflicts := 0; ; {
		sel, err := n.read(ctx, logical)
		sel.Deleted = settled
		if err != nil {
			return sel, err
		}
		if op := sel.Record.Op; op != nil {
			next, err := n.settleOp(ctx, sel, create, func(candidate string) bool {
				if candidate != waitingFor {
					waitingFor, waitingSince = candidate, n.cfg.Now()
				}
				return n.cfg.Now().Sub(waitingSince) >= n.cfg.SettleAge
			})
			if next.Deleted != nil {
				settled = next.Deleted
			}
			next.Deleted = settled
			switch {
			case errors.Is(err, errSettleLater):
				if err := sleep(ctx, n.cfg.Poll); err != nil {
					return sel, fmt.Errorf("%w: %s's %s of %s: %w", ErrBusy, logical, op.Kind, op.Candidate, err)
				}
				continue
			case errors.Is(err, ErrConflict):
				if conflicts++; conflicts > MaxConflicts {
					return next, err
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
		created.Deleted = settled
		if errors.Is(err, ErrConflict) {
			if conflicts++; conflicts > MaxConflicts {
				return created, err
			}
			continue
		}
		return created, err
	}
}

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

func (n *Names) write(ctx context.Context, sel Selection, record Record) (Selection, error) {
	revision, err := n.cfg.Store.Write(ctx, sel.Logical, record, sel.Revision)
	if err != nil {
		return sel, err
	}
	return sel.with(record, revision), nil
}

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
		case start.Native != "" || start.Seq > b:
			start = Start{Seq: b}
		}
	}
	return start, nil
}

func (n *Names) reserve(ctx context.Context, sel Selection, start Start, create CreateFunc, operation Operation) (Selection, error) {
	record := sel.Record.clone()
	record.Op = &Op{Kind: OpCreate, Owner: n.cfg.Owner, Candidate: FreshName(n.cfg.Prefix(sel.Logical)), Native: start.Native, CreateWithin: n.cfg.CreateBound, ReservedAt: n.cfg.Now()}
	record.Start = start.Seq
	next, err := n.write(ctx, sel, record)
	if err != nil {
		n.observeErr(operation, err)
		return next, err
	}
	if err := n.reserved(ctx, next); err != nil {
		return next, err
	}
	return n.launch(ctx, next, create, operation)
}

func (n *Names) Replace(ctx context.Context, sel Selection, start uint64, create CreateFunc) (Selection, error) {
	if sel.Record.Current == "" {
		return sel, fmt.Errorf("consumer names: %s has no current to replace: %w", sel.Logical, ErrNotFound)
	}
	record := sel.Record.clone()
	record.Op = &Op{Kind: OpReplace, Owner: n.cfg.Owner, Old: sel.Record.Current, Candidate: FreshName(n.cfg.Prefix(sel.Logical)), StartPending: start == 0, CreateWithin: n.cfg.CreateBound, ReservedAt: n.cfg.Now()}
	if start > 0 {
		record.Start = start
	}
	next, err := n.write(ctx, sel, record)
	if err != nil {
		n.observeErr(OperationReplace, err)
		return next, err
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
			n.observe(operation, OutcomeError)
			return sel, stepError(sel.Logical, operation, op.Candidate, errors.Join(err, infoErr))
		}
		if retried {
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

func (n *Names) rereserve(ctx context.Context, sel Selection, native Native) (Selection, error) {
	record := n.settleRetired(ctx, sel.Logical, sel.Record.clone(), false)
	return n.reserveFresh(ctx, sel, n.abandonCandidate(record, *sel.Record.Op), native)
}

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

func (n *Names) abandonCandidate(record Record, op Op) Record {
	within := op.CreateWithin
	if within <= 0 || within > n.cfg.CreateBound {
		within = n.cfg.CreateBound
	}
	return record.abandon(op.Candidate, n.cfg.Now().Add(within))
}

func retryNative(sel Selection) Native {
	if sel.Record.Start == 0 {
		return sel.Record.Op.Native
	}
	return ""
}

func answered(err error) bool {
	var api *jetstream.APIError
	return errors.As(err, &api) || errors.Is(err, ErrConsumerLimit)
}

func (n *Names) publish(ctx context.Context, sel Selection, info *jetstream.ConsumerInfo, operation Operation, outcome Outcome) (Selection, error) {
	op := sel.Record.Op
	record := sel.Record.clone()
	record.Current = op.Candidate
	if info != nil && info.Config.DeliverPolicy == jetstream.DeliverByStartSequencePolicy && info.Config.OptStartSeq > 0 {
		record.Start = info.Config.OptStartSeq
	} else if info != nil && op.Native != "" && record.Start == 0 {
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

func (n *Names) settleRetired(ctx context.Context, logical string, record Record, deleteHeld bool) Record {
	now := n.cfg.Now()
	for _, name := range slices.Clone(record.Retired) {
		if name == record.Current {
			continue
		}
		record, _, _, _ = n.settleName(ctx, logical, name, record, now, deleteHeld, n.observeErr)
	}
	return record
}

// settleName reads name, one of record's retired names, logical's, and settles it by that read: a
// name the server holds is, with deleteHeld, kept, counted OutcomeKept, where the read reports a
// pull request waiting on it (Config.RequestWaiting), and otherwise deleted to free its slot, the
// delete's answer counted by count, and dropped once the server confirms the delete; a name the
// server does not hold is dropped by DropRetired's rule (an abandoned candidate read absent stays
// until its create can no longer land, and this process's settle age after, the clock skew it
// allows). A name whose read or delete fails stays. It answers record with name dropped or not,
// whether it deleted name, whether it dropped it, and the read's error, ErrMalformedRecord for a
// name another key owns.
func (n *Names) settleName(ctx context.Context, logical, name string, record Record, now time.Time, deleteHeld bool, count func(Operation, error)) (settled Record, deleted, dropped bool, err error) {
	info, err := n.info(ctx, logical, name)
	switch {
	case err == nil && deleteHeld && n.requestWaiting(info):
		n.observe(OperationCleanup, OutcomeKept)
	case err == nil && deleteHeld:
		_, deleteErr := n.cfg.Server.Delete(ctx, name)
		count(OperationCleanup, deleteErr)
		if deleteErr == nil {
			settled, dropped = record.DropRetired(name, true, now)
			return settled, true, dropped, nil
		}
	case errors.Is(err, ErrNotFound):
		settled, dropped = record.dropRetired(name, false, now, n.cfg.SettleAge)
		return settled, false, dropped, err
	}
	return record, false, false, err
}

// requestWaiting reports whether info, a successful read of a retired name, shows a pull request
// waiting on it by the family's rule (Config.RequestWaiting).
func (n *Names) requestWaiting(info *jetstream.ConsumerInfo) bool {
	return n.cfg.RequestWaiting != nil && n.cfg.RequestWaiting(info)
}

// Deletion is what Delete did to a logical name's current.
type Deletion struct {
	Floor   uint64
	Deleted bool
	Info    *jetstream.ConsumerInfo
}

// Delete deletes logical's current consumer: it reserves the delete, reads the consumer's floor
// (from listed when that is the current's info), records it (Config.RecordFloor) and writes the
// start after it, deletes the consumer, and clears the current. The record and its start stay.
// A floor that cannot be read stops the call, and is never taken as 0. It answers the floor it
// recorded, whether the server deleted the current, and the current's info the floor was read
// from (Deletion). An earlier call's open delete that this call's Step 0 finishes (settleDelete)
// is answered as this call's own: the floor that delete recorded, the server's delete Step 0 sent,
// and the info Step 0 read before it. A round the record's conflict sends back after the server
// deleted the current finds no current to delete, so the call answers the round that deleted it.
func (n *Names) Delete(ctx context.Context, logical string, listed *jetstream.ConsumerInfo) (Deletion, error) {
	var deleted Deletion
	for conflicts := 0; ; {
		round, err := n.deleteOnce(ctx, logical, listed)
		if round.Deleted {
			deleted = round
		}
		if errors.Is(err, ErrConflict) {
			if conflicts++; conflicts <= MaxConflicts {
				continue
			}
		}
		n.observeErr(OperationDelete, err)
		if deleted.Deleted {
			return deleted, err
		}
		return round, err
	}
}

func (n *Names) deleteOnce(ctx context.Context, logical string, listed *jetstream.ConsumerInfo) (Deletion, error) {
	sel, err := n.selectRecord(ctx, logical, nil, nil, 0, skipCurrent)
	var settled Deletion
	if sel.Deleted != nil {
		settled = *sel.Deleted
	}
	if err != nil {
		return settled, err
	}
	current := sel.Record.Current
	if current == "" {
		return settled, nil
	}
	if listed != nil && listed.Name == current {
		if err := n.Owns(logical, listed); err != nil {
			return Deletion{}, err
		}
	} else if _, err := n.info(ctx, logical, current); err != nil && !errors.Is(err, ErrNotFound) {
		return Deletion{}, err
	}
	record := sel.Record.clone()
	record.Op = &Op{Kind: OpDelete, Owner: n.cfg.Owner, Old: current, ReservedAt: n.cfg.Now()}
	if sel, err = n.write(ctx, sel, record); err != nil {
		return Deletion{}, err
	}
	var info *jetstream.ConsumerInfo
	if listed != nil && listed.Name == current {
		info = listed
	}
	before := sel.Record.Start
	var deletion Deletion
	if sel, deletion.Info, err = n.recordDeleteFloor(ctx, sel, info); err != nil {
		return Deletion{}, err
	}
	if sel.Record.Start != before || deletion.Info != nil {
		deletion.Floor = sel.Record.Start - 1
	}
	if deletion.Deleted, err = n.cfg.Server.Delete(ctx, current); err != nil {
		return deletion, stepError(logical, OperationDelete, current, err)
	}
	if _, err := n.clearDeleted(ctx, sel); err != nil {
		return deletion, err
	}
	return deletion, nil
}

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
		var deletedName, gone bool
		record, deletedName, gone, err = n.settleName(ctx, logical, name, record, now, true, n.observeCleanupDelete)
		if errors.Is(err, ErrMalformedRecord) {
			n.observe(OperationCleanup, OutcomeRefused)
			return deleted, err
		}
		if deletedName {
			deleted++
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
