package intake

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/streamfloor"
	"github.com/sjawhar/envoy/subjectforms"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

type DispatchHold struct {
	Stamp      uint64
	AppliedSeq int64
	ListedSeq  int64
}

type DispatchHoldProof struct {
	Target int64
	Keys   map[string]DispatchHold
}

type dispatchHistoryPage func(context.Context, string, int64) (dispatch.EventPage, error)

func (c *Consumers) CheckDispatchHolds(ctx context.Context, ackFloor, target int64, candidates map[string]DispatchHold, page dispatchHistoryPage) (DispatchHoldProof, error) {
	read, cancel := c.spec.Clock.WithTimeout(ctx, consumerOldestBound)
	defer cancel()
	confirmed := DispatchHoldProof{Target: target, Keys: make(map[string]DispatchHold)}
	floor, err := c.readFloor(read)
	if err != nil {
		return confirmed, fmt.Errorf("read the notification stream floor: %w", err)
	}
	throughLatest := ackFloor < target && !floor.Admits(uint64(ackFloor)+1)
	if throughLatest && page == nil {
		return confirmed, errBelowFloor
	}
	var mu sync.Mutex
	var group errgroup.Group
	group.SetLimit(consumerOldestReads)
	for key, hold := range candidates {
		if read.Err() != nil {
			break
		}
		if !projectIssueKey(key, c.spec.Project) {
			continue
		}
		group.Go(func() error {
			worker := pg.ForConcurrentWorker(read)
			if !throughLatest {
				pending, err := c.holdEventsPending(worker, key, floor, uint64(ackFloor), uint64(target))
				if err != nil {
					return fmt.Errorf("read the pending Dispatch events of %s: %w", key, err)
				}
				if pending {
					return nil
				}
			}
			caughtUp, err := c.holdHistoryCaughtUp(worker, key, hold.AppliedSeq, hold.ListedSeq, throughLatest, page)
			if err != nil {
				return fmt.Errorf("read the Dispatch history of %s: %w", key, err)
			}
			if caughtUp {
				mu.Lock()
				confirmed.Keys[key] = hold
				mu.Unlock()
			}
			return nil
		})
	}
	err = group.Wait()
	return confirmed, errors.Join(err, read.Err())
}

func (c *Consumers) holdEventsPending(ctx context.Context, key string, floor streamfloor.Floor, after, target uint64) (bool, error) {
	prefix := subjectforms.IssueTopicPrefix
	filters := []string{prefix + c.spec.Project + "." + key + ".>", prefix + key + ".>"}
	for after < target {
		next, err := c.firstStoredFor(ctx, floor, after+1, filters)
		if err != nil || next == nil || next.Sequence > target {
			return false, err
		}
		pending, err := c.holdEventPending(ctx, key, next)
		if err != nil || pending {
			return pending, err
		}
		after = next.Sequence
	}
	return false, nil
}

func (c *Consumers) holdEventPending(ctx context.Context, key string, message *jetstream.RawStreamMsg) (bool, error) {
	decoded, err := decodeMessage(message.Subject, c.spec.Project, nil, nil, message.Data, nil)
	if err != nil || (decoded.Fact == nil && !decoded.AckOnly) {
		return false, err
	}
	id, ok := dispatchEventNumber(decoded.EnvelopeID)
	if !ok {
		return true, nil
	}
	eventID := DispatchEventID(id)
	applied, err := Applied(ctx, c.pool, "dispatch", []string{eventID})
	if err != nil || applied[eventID] {
		return false, err
	}
	if !decoded.AckOnly {
		return true, nil
	}
	raw, found, err := c.spec.ReadDispatchEvent(ctx, key, id)
	if err != nil || !found {
		return true, err
	}
	stored, err := decodeDispatchIssueEvent(key, c.spec.Project, raw)
	if err != nil {
		return false, err
	}
	return stored.id != id || stored.fact != nil, nil
}

func (c *Consumers) holdHistoryCaughtUp(ctx context.Context, key string, applied, listed int64, throughLatest bool, read dispatchHistoryPage) (bool, error) {
	if !throughLatest && applied >= listed {
		return true, nil
	}
	if read == nil {
		return false, nil
	}
	var needReceipts []string
	for at := applied; throughLatest || at < listed; {
		page, err := read(ctx, key, at)
		if err != nil {
			return false, err
		}
		for _, raw := range page.Events {
			if !throughLatest && at == listed {
				break
			}
			event, err := decodeDispatchIssueEvent(key, c.spec.Project, raw)
			if err != nil || event.seq != at+1 {
				return false, err
			}
			if _, issue := event.fact.(DispatchIssue); issue {
				return false, nil
			}
			if event.fact != nil {
				needReceipts = append(needReceipts, DispatchEventID(event.id))
			}
			at = event.seq
		}
		if !page.More {
			if at < listed {
				return false, nil
			}
			break
		}
		if len(page.Events) == 0 {
			return false, nil
		}
	}
	receipts, err := Applied(ctx, c.pool, "dispatch", needReceipts)
	if err != nil {
		return false, err
	}
	for _, id := range needReceipts {
		if !receipts[id] {
			return false, nil
		}
	}
	return true, nil
}
