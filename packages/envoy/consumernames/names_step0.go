package consumernames

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

type settleWait struct {
	candidate string
	since     time.Time
}

func (w *settleWait) begins(candidate string, now time.Time) bool {
	if w.candidate == candidate {
		return false
	}
	w.candidate, w.since = candidate, now
	return true
}

func (n *Names) settleOp(ctx context.Context, sel Selection, req CreateRequest, current currentRead, absent *settleWait) (Selection, error) {
	op := sel.Record.Op
	if op.Kind == OpReplace && op.Candidate != "" && op.Candidate == sel.Record.Current && op.Old == n.fixed(sel.Logical) {
		return n.finishFixedDelete(ctx, sel)
	}
	if op.Kind == OpDelete {
		return n.settleDelete(ctx, sel, current)
	}
	if op.Kind == OpReplace && (op.StartPending || sel.Record.Start == 0) {
		if req.Create == nil {
			return n.abandon(ctx, sel)
		}
		next, err := n.rereserve(ctx, sel, "")
		if err != nil {
			return next, err
		}
		if next, err = n.saveReplaceStart(ctx, next); err != nil {
			return next, err
		}
		return n.launch(ctx, next, req.Create, OperationRecover)
	}
	info, err := n.info(ctx, sel.Logical, op.Candidate)
	if err == nil {
		return n.adopt(ctx, sel, info, OperationRecover)
	}
	if !errors.Is(err, ErrNotFound) {
		return sel, stepError(sel.Logical, OperationRecover, op.Candidate, err)
	}
	if op.Kind == OpReplace && req.Create == nil && current != deleteCurrent && op.Old != n.fixed(sel.Logical) {
		return sel, nil
	}
	if absent.begins(op.Candidate, n.cfg.Now()) && op.Kind == OpCreate {
		n.gone(ctx, sel, op.Candidate)
	}
	if now := n.cfg.Now(); now.Sub(op.ReservedAt) < n.cfg.SettleAge && now.Sub(absent.since) < n.cfg.SettleAge {
		return sel, errSettleLater
	}
	abandons := req.Create == nil
	if req.StartDoubted && !abandons {
		if abandons, err = n.startUnsure(ctx, sel); err != nil {
			return sel, err
		}
	}
	if abandons {
		return n.abandon(ctx, sel)
	}
	next, err := n.rereserve(ctx, sel, retryNative(sel))
	if err != nil {
		return next, err
	}
	n.observe(OperationRecover, OutcomeRetired)
	return n.launch(ctx, next, req.Create, OperationRecover)
}

// startUnsure reports whether the start that an open operation saved can be of a stream that is gone. A
// replace read its start from the consumer it replaces, so while that consumer stands the start is of this
// stream, and it is the only record of mail that the consumer passed for lack of a topic.
func (n *Names) startUnsure(ctx context.Context, sel Selection) (bool, error) {
	op := sel.Record.Op
	if op.Kind != OpReplace {
		return true, nil
	}
	_, err := n.info(ctx, sel.Logical, op.Old)
	if err == nil || errors.Is(err, ErrNotFound) {
		return err != nil, nil
	}
	return false, stepError(sel.Logical, OperationRecover, op.Old, err)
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
	record := sel.Record.clone()
	record.Start = n.cfg.Floor(info) + 1
	record.Op.StartPending = false
	return n.write(ctx, sel, record)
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

func (n *Names) settleDelete(ctx context.Context, sel Selection, current currentRead) (Selection, error) {
	op := sel.Record.Op
	if !op.FloorRecorded {
		next, _, err := n.recordDeleteFloor(ctx, sel, nil, current)
		if err != nil {
			return next, err
		}
		sel = next
	}
	info, deleted, err := n.deleteOwnedRead(ctx, sel.Logical, op.Old)
	if info != nil && current == deleteCurrent {
		n.found(ctx, info)
	}
	if err != nil {
		return sel, stepError(sel.Logical, OperationDelete, op.Old, err)
	}
	if info == nil {
		n.gone(ctx, sel, op.Old)
	}
	next, err := n.clearDeleted(ctx, sel)
	if deleted {
		next.Deleted = &Deletion{Floor: max(sel.Record.Start, 1) - 1, Deleted: true, Info: info}
	}
	n.observeErr(OperationRecover, err)
	return next, err
}

func (n *Names) recordDeleteFloor(ctx context.Context, sel Selection, info *jetstream.ConsumerInfo, current currentRead) (Selection, *jetstream.ConsumerInfo, error) {
	op := sel.Record.Op
	record := sel.Record.clone()
	if info == nil {
		read, err := n.info(ctx, sel.Logical, op.Old)
		switch {
		case err == nil:
			if info = read; current == deleteCurrent {
				n.found(ctx, read)
			}
		case errors.Is(err, ErrNotFound):
			n.gone(ctx, sel, op.Old)
		default:
			return sel, nil, stepError(sel.Logical, OperationDelete, op.Old, err)
		}
	}
	if info != nil {
		floor, err := n.recordFloor(ctx, sel.Logical, info)
		if err != nil {
			return sel, nil, stepError(sel.Logical, OperationDelete, op.Old, err)
		}
		record.Start = floor + 1
	} else if start, ok, err := n.lastFloorStart(ctx, record, op.Old); err != nil {
		return sel, nil, err
	} else if ok {
		record.Start = start
	}
	record.Op.FloorRecorded = true
	next, err := n.write(ctx, sel, record)
	return next, info, err
}

func (n *Names) recordFloor(ctx context.Context, logical string, info *jetstream.ConsumerInfo) (uint64, error) {
	floor := n.cfg.Floor(info)
	if n.cfg.RecordFloor == nil {
		return floor, nil
	}
	return n.cfg.RecordFloor(ctx, logical, floor, info.Created)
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
