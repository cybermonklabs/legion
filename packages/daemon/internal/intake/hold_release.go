package intake

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/subjectforms"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type DispatchHold struct {
	Stamp       uint64
	AppliedSeq  int64
	WorkflowSeq int64
	ListedSeq   int64
	CheckedSeq  int64
	SnapshotSeq int64
	Unrecorded  bool
	Child       *DispatchIssue
	Parent      string
	Blockers    []string
}

type DispatchHoldProof struct {
	Target int64
	Keys   map[string]DispatchHold
}

type dispatchHistoryPage func(context.Context, string, int64) (dispatch.EventPage, error)

type dispatchHoldHistory struct {
	through         int64
	snapshotSeq     int64
	appliedMutation int64
}

func (c *Consumers) CheckDispatchHolds(ctx context.Context, floor, target int64, candidates map[string]DispatchHold, page dispatchHistoryPage, issueRow func(context.Context, string) (dispatch.Issue, error), confirm func(context.Context, string, int64) (bool, error)) (DispatchHoldProof, error) {
	read, cancel := c.spec.Clock.WithTimeout(ctx, consumerOldestBound)
	defer cancel()
	confirmed := DispatchHoldProof{Target: target, Keys: make(map[string]DispatchHold)}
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
			pending, err := c.holdEventsPending(worker, key, uint64(floor))
			if err != nil {
				return fmt.Errorf("read the pending Dispatch events of %s: %w", key, err)
			}
			if pending {
				return nil
			}
			history, err := c.holdHistoryThrough(worker, key, hold, floor, target, page)
			if err != nil {
				return fmt.Errorf("read the Dispatch history of %s: %w", key, err)
			}
			through, snapshot := history.through, history.snapshotSeq
			if through == 0 || through < hold.ListedSeq {
				return nil
			}
			issue, err := issueRow(worker, key)
			if err != nil {
				return fmt.Errorf("read the current Dispatch revision of %s: %w", key, err)
			}
			if issue.Key != key || issue.LastSeq != through {
				return nil
			}
			if hold.Unrecorded {
				if snapshot == 0 && (issue.Status == "" || issue.Status == "todo" && issue.HandedOver) {
					return nil
				}
				if issue.Parent != nil {
					hold.Parent = *issue.Parent
				}
				if issue.Status == "todo" && hold.Parent != "" {
					if history.appliedMutation > 0 {
						child := ObservedIssue(issue)
						hold.Child = &child
					} else if snapshot == 0 {
						return nil
					}
				}
				hold.Blockers = issue.BlockedBy
			}
			granted, err := confirm(worker, key, through)
			if err != nil {
				return fmt.Errorf("confirm admission of %s at Dispatch sequence %d: %w", key, through, err)
			}
			if !granted {
				return nil
			}
			hold.CheckedSeq = through
			hold.SnapshotSeq = snapshot
			mu.Lock()
			confirmed.Keys[key] = hold
			mu.Unlock()
			return nil
		})
	}
	err := group.Wait()
	return confirmed, errors.Join(err, read.Err())
}

func (c *Consumers) holdEventsPending(ctx context.Context, key string, floor uint64) (bool, error) {
	prefix := subjectforms.IssueTopicPrefix
	filters := []string{prefix + c.spec.Project + "." + key + ".>", prefix + key + ".>"}
	for {
		next, err := c.firstStoredFor(ctx, floor, filters)
		if err != nil || next == nil {
			return false, err
		}
		pending, err := c.holdEventPending(ctx, key, next)
		if err != nil || pending {
			return pending, err
		}
		floor = next.Sequence
	}
}

func (c *Consumers) holdEventPending(ctx context.Context, key string, message *jetstream.RawStreamMsg) (bool, error) {
	decoded, err := decodeMessage(message.Subject, c.spec.Project, nil, nil, message.Data, nil)
	if err != nil || decoded.Fact == nil {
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
	if _, check := decoded.Fact.(DispatchCheckState); !check {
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
	return stored.id != id || affectsAdmission(stored.fact), nil
}

func (c *Consumers) holdHistoryThrough(ctx context.Context, key string, hold DispatchHold, floor, target int64, read dispatchHistoryPage) (dispatchHoldHistory, error) {
	var history []string
	mutations := make(map[string]int64)
	at := hold.AppliedSeq
	for {
		page, err := read(ctx, key, at)
		if err != nil {
			return dispatchHoldHistory{}, err
		}
		for _, raw := range page.Events {
			event, err := decodeDispatchIssueEvent(key, c.spec.Project, raw)
			if err != nil || event.seq != at+1 || len(event.unread) != 0 {
				return dispatchHoldHistory{}, err
			}
			id := DispatchEventID(event.id)
			if _, issue := event.fact.(DispatchIssue); issue {
				mutations[id] = event.seq
			}
			if affectsAdmission(event.fact) {
				history = append(history, id)
			}
			at = event.seq
		}
		if !page.More {
			break
		}
		if len(page.Events) == 0 {
			return dispatchHoldHistory{}, nil
		}
	}
	receipts, err := Applied(ctx, c.pool, "dispatch", history)
	if err != nil {
		return dispatchHoldHistory{}, err
	}
	var missing []string
	var snapshot int64
	var appliedMutation int64
	for _, id := range history {
		mutation := mutations[id]
		if receipts[id] && (mutation <= hold.WorkflowSeq || hold.Unrecorded) {
			appliedMutation = max(appliedMutation, mutation)
			continue
		}
		if floor < target || mutation > hold.ListedSeq {
			return dispatchHoldHistory{}, nil
		}
		missing = append(missing, id)
		snapshot = max(snapshot, mutation)
	}
	if hold.Unrecorded && snapshot > 0 && appliedMutation > hold.ListedSeq {
		return dispatchHoldHistory{}, nil
	}
	if len(missing) > 0 {
		givenUp, err := c.holdGiveUps(ctx, missing, floor)
		if err != nil {
			return dispatchHoldHistory{}, err
		}
		for _, id := range missing {
			if !givenUp[id] {
				return dispatchHoldHistory{}, nil
			}
		}
	}
	return dispatchHoldHistory{through: at, snapshotSeq: snapshot, appliedMutation: appliedMutation}, nil
}

func (c *Consumers) holdGiveUps(ctx context.Context, eventIDs []string, floor int64) (map[string]bool, error) {
	var givenUp map[string]bool
	err := store.TransactWith(ctx, c.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		givenUp, err = record.NewStore().GivenUpDispatchEvents(ctx, tx, c.spec.Project, dispatchConsumerName(c.spec.Project),
			c.stream.CachedInfo().Created, floor, eventIDs)
		return err
	})
	return givenUp, err
}

func affectsAdmission(fact Fact) bool {
	switch fact.(type) {
	case nil, DispatchCheckState:
		return false
	default:
		return true
	}
}
