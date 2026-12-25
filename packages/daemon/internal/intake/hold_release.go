package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
	Stamp             uint64
	AppliedSeq        int64
	WorkflowSeq       int64
	ListedSeq         int64
	CheckedSeq        int64
	SnapshotSeq       int64
	Unrecorded        bool
	Child             *DispatchIssue
	State             *DispatchIssue
	InitialReceipts   []string
	Parent            string
	Blockers          []string
	RootParent        string
	NonWorkflowParent *DispatchNonWorkflowParent
}

type DispatchNonWorkflowParent struct {
	Stamp      uint64
	CheckedSeq int64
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
	initialMutation int64
	initialReceipts []string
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
			observed := ObservedIssue(issue)
			if history.initialMutation > hold.WorkflowSeq {
				hold.State = &observed
			}
			if hold.Unrecorded {
				if snapshot == 0 && issue.Status == "" {
					return nil
				}
				hold.Parent = observed.Parent
				hold.Blockers = observed.Blockers
				if hold.State == nil && snapshot == 0 && issue.Status == "todo" && issue.HandedOver {
					if history.appliedMutation == 0 {
						return nil
					}
					hold.State = &observed
				}
				if hold.State == nil && issue.Status == "todo" && hold.Parent != "" {
					if history.appliedMutation > 0 {
						hold.Child = &observed
					} else if snapshot == 0 {
						return nil
					}
				}
			}
			parent := candidates[hold.RootParent]
			var parentSeq int64
			var parentErr error
			if snapshot == 0 && hold.State == nil && parent.Unrecorded &&
				hold.RootParent == observed.Parent && projectIssueKey(observed.Parent, c.spec.Project) &&
				observed.Status == "todo" && observed.HandedOver && !slices.Contains(observed.Blockers, observed.Parent) {
				parentSeq, parentErr = nonWorkflowParentRevision(worker, observed.Parent, parent.ListedSeq, issueRow)
			}
			granted, err := confirm(worker, key, through)
			if err != nil {
				return fmt.Errorf("confirm admission of %s at Dispatch sequence %d: %w", key, through, err)
			}
			if !granted {
				return nil
			}
			if parentSeq > 0 {
				var grantedParent bool
				grantedParent, parentErr = c.confirmNonWorkflowParent(worker, floor, hold.RootParent, parentSeq, confirm)
				if grantedParent {
					hold.NonWorkflowParent = &DispatchNonWorkflowParent{Stamp: parent.Stamp, CheckedSeq: parentSeq}
				}
			}
			hold.CheckedSeq = through
			hold.SnapshotSeq = snapshot
			hold.InitialReceipts = history.initialReceipts
			mu.Lock()
			confirmed.Keys[key] = hold
			mu.Unlock()
			if parentErr != nil {
				return fmt.Errorf("confirm non-workflow parent %s of %s: %w", hold.RootParent, key, parentErr)
			}
			return nil
		})
	}
	err := group.Wait()
	return confirmed, errors.Join(err, read.Err())
}

func nonWorkflowParentRevision(ctx context.Context, key string, listed int64, issueRow func(context.Context, string) (dispatch.Issue, error)) (int64, error) {
	parent, err := issueRow(ctx, key)
	if err != nil {
		return 0, err
	}
	if parent.Key != key || parent.LastSeq < listed || parent.Status == "" || parent.Status == "todo" ||
		parent.HandedOver || parent.Parent != nil || parent.Claim != nil || parent.ClaimUnread {
		return 0, nil
	}
	return parent.LastSeq, nil
}

func (c *Consumers) confirmNonWorkflowParent(ctx context.Context, floor int64, key string, seq int64,
	confirm func(context.Context, string, int64) (bool, error)) (bool, error) {
	pending, err := c.holdEventsPending(ctx, key, uint64(floor))
	if err != nil || pending {
		return false, err
	}
	// Reading the parent before the root's grant and confirming it afterward
	// ensures the checked parent revision was still current at the root's grant.
	return confirm(ctx, key, seq)
}

func (c *Consumers) holdEventsPending(ctx context.Context, key string, floor uint64) (bool, error) {
	filters := dispatchHoldSubjects(c.spec.Project, key)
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

func dispatchHoldSubjects(project, key string) []string {
	prefix := subjectforms.IssueTopicPrefix
	return []string{prefix + project + "." + key + ".>", prefix + key + ".>"}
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
	sequences := make(map[string]int64)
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
				sequences[id] = event.seq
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
	var result dispatchHoldHistory
	var missing []string
	unreceived := make(map[string]int64)
	for _, id := range history {
		mutation := mutations[id]
		if receipts[id] && (mutation <= hold.WorkflowSeq || hold.Unrecorded) {
			result.appliedMutation = max(result.appliedMutation, mutation)
			continue
		}
		if !receipts[id] {
			unreceived[id] = sequences[id]
		}
		missing = append(missing, id)
	}
	initial, err := c.holdInitialEvents(ctx, key, floor, unreceived)
	if err != nil {
		return dispatchHoldHistory{}, err
	}
	var giveUps []string
	for _, id := range missing {
		mutation := mutations[id]
		if initial[id] {
			result.initialReceipts = append(result.initialReceipts, id)
			result.initialMutation = max(result.initialMutation, mutation)
			continue
		}
		if floor < target || mutation > hold.ListedSeq {
			return dispatchHoldHistory{}, nil
		}
		giveUps = append(giveUps, id)
		result.snapshotSeq = max(result.snapshotSeq, mutation)
	}
	if hold.Unrecorded && result.snapshotSeq > 0 && result.appliedMutation > hold.ListedSeq {
		return dispatchHoldHistory{}, nil
	}
	if len(giveUps) > 0 {
		givenUp, err := c.holdGiveUps(ctx, giveUps, floor)
		if err != nil {
			return dispatchHoldHistory{}, err
		}
		for _, id := range giveUps {
			if !givenUp[id] {
				return dispatchHoldHistory{}, nil
			}
		}
	}
	result.through = at
	return result, nil
}

func (c *Consumers) holdInitialEvents(ctx context.Context, key string, floor int64, wanted map[string]int64) (map[string]bool, error) {
	start := c.dispatchStartSeq
	if len(wanted) == 0 || start == 0 || floor < int64(start) || c.dispatchStarted.IsZero() {
		return nil, nil
	}
	confirmed := make(map[string]bool)
	filters := dispatchHoldSubjects(c.spec.Project, key)
	for after := uint64(0); len(confirmed) < len(wanted); {
		message, err := c.firstStoredFor(ctx, after, filters)
		if err != nil {
			return nil, err
		}
		if message == nil || message.Sequence > start {
			break
		}
		after = message.Sequence
		if message.Time.IsZero() || message.Time.After(c.dispatchStarted) {
			continue
		}
		var envelope envoyEnvelope
		if err := json.Unmarshal(message.Data, &envelope); err != nil || envelope.Source != "dispatch" || envelope.valid() != nil {
			continue
		}
		if _, found := wanted[envelope.EventID]; !found {
			continue
		}
		event, err := decodeDispatchIssueEvent(key, c.spec.Project, []byte(envelope.Payload))
		if err == nil && len(event.unread) == 0 && DispatchEventID(event.id) == envelope.EventID &&
			event.seq == wanted[envelope.EventID] {
			confirmed[envelope.EventID] = true
		}
	}
	return confirmed, nil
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
