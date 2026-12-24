package consumernames

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"
)

func (n *Names) settleOp(ctx context.Context, sel Selection, create CreateFunc, waited func(string) bool) (Selection, error) {
	op := sel.Record.Op
	if op.Kind == OpReplace && op.Candidate != "" && op.Candidate == sel.Record.Current && op.Old == n.fixed(sel.Logical) {
		return n.finishFixedDelete(ctx, sel)
	}
	if op.Kind == OpDelete {
		return n.settleDelete(ctx, sel)
	}
	if op.Kind == OpReplace && (op.StartPending || sel.Record.Start == 0) {
		if create == nil {
			return n.abandon(ctx, sel)
		}
		next, err := n.rereserve(ctx, sel, "")
		if err != nil {
			return next, err
		}
		if next, err = n.saveReplaceStart(ctx, next); err != nil {
			return next, err
		}
		return n.launch(ctx, next, create, OperationRecover)
	}
	info, err := n.info(ctx, sel.Logical, op.Candidate)
	if err == nil {
		return n.adopt(ctx, sel, info, OperationRecover)
	}
	if !errors.Is(err, ErrNotFound) {
		return sel, stepError(sel.Logical, OperationRecover, op.Candidate, err)
	}
	if n.cfg.Now().Sub(op.ReservedAt) < n.cfg.SettleAge && !waited(op.Candidate) {
		return sel, errSettleLater
	}
	if create == nil {
		return n.abandon(ctx, sel)
	}
	native := retryNative(sel)
	if native == "" {
		if sel, err = n.saveStartWithin(ctx, sel); err != nil {
			return sel, err
		}
	}
	next, err := n.rereserve(ctx, sel, native)
	if err != nil {
		return next, err
	}
	n.observe(OperationRecover, OutcomeRetired)
	return n.launch(ctx, next, create, OperationRecover)
}

func (n *Names) abandon(ctx context.Context, sel Selection) (Selection, error) {
	op := sel.Record.Op
	if op.Kind == OpReplace && op.Old == n.fixed(sel.Logical) {
		if sel.Record.Start == 0 {
			return sel, nil
		}
		if err := n.deleteOwned(ctx, sel.Logical, op.Old); err != nil {
			n.observe(OperationCleanup, OutcomeError)
			return sel, stepError(sel.Logical, OperationRecover, op.Old, err)
		}
	}
	record := n.abandonCandidate(n.settleRetired(ctx, sel.Logical, sel.Record.clone(), false), *op)
	record.Op = nil
	next, err := n.write(ctx, sel, record)
	if err != nil {
		return next, err
	}
	n.observe(OperationRecover, OutcomeRetired)
	return next, nil
}

func (n *Names) saveReplaceStart(ctx context.Context, sel Selection) (Selection, error) {
	op := sel.Record.Op
	info, err := n.info(ctx, sel.Logical, op.Old)
	if errors.Is(err, ErrNotFound) {
		return sel, stepError(sel.Logical, OperationReplace, op.Old, fmt.Errorf("the replace reserved no start and its predecessor is absent: %w", err))
	}
	if err != nil {
		return sel, stepError(sel.Logical, OperationReplace, op.Old, err)
	}
	read := n.cfg.Floor(info) + 1
	start, err := n.startWithin(ctx, sel.Logical, read)
	if err != nil {
		return sel, err
	}
	record := sel.Record.clone()
	record.Start = start
	record.Op.StartPending = false
	next, err := n.write(ctx, sel, record)
	if err == nil {
		n.startSaved(sel.Logical, read, start)
	}
	return next, err
}

// saveStartWithin moves sel's saved start inside the stream (startWithin) before Step 0 relaunches
// a create at it, and writes the record with the moved start when it moved, so that create, and
// each later one of the operation, starts there.
func (n *Names) saveStartWithin(ctx context.Context, sel Selection) (Selection, error) {
	read := sel.Record.Start
	start, err := n.startWithin(ctx, sel.Logical, read)
	if err != nil || start == read {
		return sel, err
	}
	record := sel.Record.clone()
	record.Start = start
	next, err := n.write(ctx, sel, record)
	if err == nil {
		n.startSaved(sel.Logical, read, start)
	}
	return next, err
}

func (n *Names) finishFixedDelete(ctx context.Context, sel Selection) (Selection, error) {
	old := sel.Record.Op.Old
	if err := n.deleteOwned(ctx, sel.Logical, old); err != nil {
		n.observe(OperationCleanup, OutcomeError)
		return sel, stepError(sel.Logical, OperationRecover, old, err)
	}
	record := sel.Record.clone()
	record.Op = nil
	return n.write(ctx, sel, record)
}

func (n *Names) settleDelete(ctx context.Context, sel Selection) (Selection, error) {
	op := sel.Record.Op
	var deletion Deletion
	var err error
	if !op.FloorRecorded {
		sel, deletion, err = n.recordDeleteFloor(ctx, sel, nil)
		if err != nil {
			return sel, err
		}
	}
	info, deleted, err := n.deleteOwnedRead(ctx, sel.Logical, op.Old)
	if err != nil {
		return sel, stepError(sel.Logical, OperationDelete, op.Old, err)
	}
	if op.FloorRecorded {
		deletion.Floor = max(sel.Record.Start, 1) - 1
		if n.cfg.StartWithin != nil && info != nil {
			// Start is a resume point and may have been clamped.
			deletion.Floor = n.cfg.Floor(info)
		}
	}
	if deletion.Info == nil {
		deletion.Info = info
	}
	deletion.Deleted = deleted
	next, err := n.clearDeleted(ctx, sel)
	if deletion.Deleted {
		next.Deleted = &deletion
	}
	n.observeErr(OperationRecover, err)
	return next, err
}

func (n *Names) recordDeleteFloor(ctx context.Context, sel Selection, info *jetstream.ConsumerInfo) (Selection, Deletion, error) {
	op := sel.Record.Op
	record := sel.Record.clone()
	if info == nil {
		held, err := n.info(ctx, sel.Logical, op.Old)
		switch {
		case err == nil:
			info = held
		case errors.Is(err, ErrNotFound):
		default:
			return sel, Deletion{}, stepError(sel.Logical, OperationDelete, op.Old, err)
		}
	}
	var read uint64
	if info != nil {
		floor, err := n.recordFloor(ctx, sel.Logical, n.cfg.Floor(info))
		if err != nil {
			return sel, Deletion{}, stepError(sel.Logical, OperationDelete, op.Old, err)
		}
		read = floor + 1
	} else if start, ok, err := n.lastFloorStart(ctx, record, op.Old); err != nil {
		return sel, Deletion{}, err
	} else if ok {
		read = start
	}
	if read > 0 {
		start, err := n.startWithin(ctx, sel.Logical, read)
		if err != nil {
			return sel, Deletion{}, err
		}
		record.Start = start
	}
	record.Op.FloorRecorded = true
	next, err := n.write(ctx, sel, record)
	if err != nil {
		return next, Deletion{}, err
	}
	result := Deletion{Info: info}
	if read > 0 {
		if info != nil || read != sel.Record.Start {
			result.Floor = read - 1
		}
		n.startSaved(sel.Logical, read, record.Start)
	}
	return next, result, nil
}

func (n *Names) recordFloor(ctx context.Context, logical string, floor uint64) (uint64, error) {
	if n.cfg.RecordFloor == nil {
		return floor, nil
	}
	return n.cfg.RecordFloor(ctx, logical, floor)
}

func (n *Names) clearDeleted(ctx context.Context, sel Selection) (Selection, error) {
	record := sel.Record.clone()
	if record.Current == record.Op.Old {
		record.Current = ""
	}
	record.Op, record.LastFloor = nil, nil
	next, err := n.write(ctx, sel, record)
	next.Info = nil
	return next, err
}
