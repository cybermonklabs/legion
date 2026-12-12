package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const repairPage = 1000

// storedDispatchFact gives an event the same semantic mark as a live read-back.
func storedDispatchFact(spec ConsumerSpec, kind, key string, event json.RawMessage) (decodedMessage, error) {
	var stored dispatchDecoded
	var err error
	switch kind {
	case "project":
		stored, err = decodeProjectUpdate(projectUpdatedSubject(key), event)
	case "foreign":
		stored, err = decodeForeignIssueEvent(key, event, spec.RankWatch)
		if err != nil {
			return decodedMessage{}, nil
		}
	default:
		stored, err = decodeDispatchIssueEvent(key, spec.Project, event)
	}
	if err != nil {
		return decodedMessage{}, err
	}
	id := DispatchEventID(stored.id)
	if kind == "project" || kind == "foreign" {
		id = rankEventID(spec.Project, id)
	}
	return decodedMessage{Source: "dispatch", EventID: id, EnvelopeID: DispatchEventID(stored.id), Fact: stored.fact, Unread: stored.unread}, nil
}

// repairLoop serializes repairs of a durable; a Dispatch fetch waits until every gap is resolved.
func (c *Consumers) repairLoop(ctx context.Context, name string, handlers []Handler) error {
	ctx = pg.Worker(ctx, pg.ClassFacts)
	for {
		var gaps []record.IntakeEpoch
		err := readTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
			var err error
			gaps, err = record.UnresolvedIntakeGaps(ctx, tx, []string{name})
			return err
		})
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			c.spec.Logger.Warn("intake: unresolved coverage gaps could not be read", "consumer", name, "error", err)
			if !repairWait(ctx, c.spec.NakDelay) {
				return nil
			}
			continue
		}
		if len(gaps) != 0 {
			if err := c.repairGap(ctx, gaps[0], handlers); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				c.spec.Logger.Warn("intake: coverage repair failed; the gap remains open", "consumer", name, "error", err)
				if !repairWait(ctx, c.spec.NakDelay) {
					return nil
				}
				continue
			}
			if err := writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
				return record.ResolveIntakeGap(ctx, tx, name, gaps[0].Epoch)
			}); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				c.spec.Logger.Warn("intake: the repaired gap could not be resolved", "consumer", name, "error", err)
				if !repairWait(ctx, c.spec.NakDelay) {
					return nil
				}
			}
			continue
		}
		c.mu.Lock()
		// Re-read while holding the same mutex that records and closes a new gap.
		err = readTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
			var err error
			gaps, err = record.UnresolvedIntakeGaps(ctx, tx, []string{name})
			return err
		})
		gate := c.gates[name]
		if err == nil && len(gaps) == 0 && gate.wait != nil {
			close(gate.wait)
			gate.wait = nil
		}
		c.mu.Unlock()
		if err != nil {
			if !repairWait(ctx, c.spec.NakDelay) {
				return nil
			}
			continue
		}
		if len(gaps) != 0 {
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-gate.signal:
		}
	}
}

func repairWait(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (c *Consumers) repairGap(ctx context.Context, epoch record.IntakeEpoch, handlers []Handler) error {
	switch epoch.Consumer {
	case dispatchConsumerName(c.spec.Project):
		if seededDispatchGap(epoch) {
			return errors.New("the seeded Dispatch gap awaits the boot listing and catch-up")
		}
		return c.repairDispatch(ctx, epoch, handlers)
	case githubConsumerName(c.spec.Project):
		if c.spec.RepairGitHub == nil {
			return errors.New("no GitHub coverage repair reader")
		}
		return c.spec.RepairGitHub(ctx)
	default:
		c.spec.Logger.Warn("intake: listener wake reports in a lost stream range cannot be re-read", "consumer", epoch.Consumer, "from", epoch.Gap.From, "to", epoch.Gap.To)
		return nil
	}
}

type repairEvent struct {
	ID        int64     `json:"id"`
	Issue     string    `json:"issue_key"`
	Project   string    `json:"project"`
	Type      string    `json:"type"`
	CreatedAt time.Time `json:"created_at"`
}

func (c *Consumers) repairDispatch(ctx context.Context, epoch record.IntakeEpoch, handlers []Handler) error {
	if c.spec.ReadDispatchLog == nil {
		return errors.New("no Dispatch event log reader")
	}
	filters := epoch.Gap.Filters
	if filters == nil {
		filters = epoch.Filters
		c.spec.Logger.Warn("intake: lost filters were not recorded; repair uses the new filters", "consumer", epoch.Consumer)
	}
	// Stop at a message the new durable can actually receive, not one heard only by the old filters.
	info := &jetstream.ConsumerInfo{Config: jetstream.ConsumerConfig{FilterSubjects: epoch.Filters}}
	first, err := c.firstStoredAfter(ctx, info, epoch.StartSeq-1)
	if err != nil {
		return fmt.Errorf("read the first retained Dispatch event: %w", err)
	}
	var end int64
	if first != nil {
		var envelope struct {
			EventID string `json:"event_id"`
		}
		if err := json.Unmarshal(first.Data, &envelope); err != nil {
			return fmt.Errorf("decode the first retained Dispatch envelope: %w", err)
		}
		var ok bool
		end, ok = dispatchEventNumber(envelope.EventID)
		if !ok {
			return errors.New("the first retained Dispatch envelope has no Dispatch event id")
		}
	}
	after := epoch.CheckpointDispatchID
	if end <= after {
		end = 0
	}
	for {
		page, err := c.spec.ReadDispatchLog(ctx, after, repairPage)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			if end != 0 {
				return fmt.Errorf("Dispatch log has not reached retained event %d", end)
			}
			return nil
		}
		for _, raw := range page {
			var event repairEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				return fmt.Errorf("decode a Dispatch log event: %w", err)
			}
			if event.ID <= after {
				return fmt.Errorf("Dispatch log event id %d does not advance past %d", event.ID, after)
			}
			if end != 0 && event.ID >= end {
				return nil
			}
			kind, key := "", ""
			switch {
			case event.Type == "project.updated" && slices.Contains(filters, projectUpdatedSubject(event.Project)):
				kind, key = "project", event.Project
			case event.Issue != "" && slices.Contains(filters, "notifications.dispatch.issue.>"):
				key = event.Issue
				if projectIssueKey(key, c.spec.Project) {
					kind = "issue"
				} else {
					kind = "foreign"
				}
			}
			if kind != "" {
				if event.CreatedAt.IsZero() {
					return fmt.Errorf("Dispatch event %d has no creation time", event.ID)
				}
				if err := c.repairDispatchEvent(ctx, epoch.Consumer, kind, key, event, raw, handlers); err != nil {
					return err
				}
			}
			after = event.ID
		}
		if len(page) < repairPage {
			if end != 0 {
				return fmt.Errorf("Dispatch log has not reached retained event %d", end)
			}
			return nil
		}
	}
}

func (c *Consumers) repairDispatchEvent(ctx context.Context, consumer, kind, key string, event repairEvent, raw json.RawMessage, handlers []Handler) error {
	message := record.IntakeMessage{Project: c.spec.Project, Consumer: consumer, Origin: record.IntakeOriginRepair,
		Subject: fmt.Sprintf("dispatch-log:%d", event.ID), StreamSeq: uint64(event.ID), StoredAt: event.CreatedAt, Payload: raw,
		EventSource: "dispatch", EventID: DispatchEventID(event.ID)}
	position := &streamPosition{project: c.spec.Project, consumer: consumer, origin: record.IntakeOriginRepair, seq: uint64(event.ID), time: event.CreatedAt, openFailure: true}
	log := func(level slog.Level, text string, attrs ...any) { c.spec.Logger.Log(ctx, level, text, attrs...) }
	dropped := newDroppedSettlements()
	var previous record.IntakeFailure
	var found bool
	if err := readTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		var err error
		previous, found, err = record.IntakeRepairFailure(ctx, tx, c.spec.Project, consumer, uint64(event.ID), event.CreatedAt)
		return err
	}); err != nil {
		return err
	}
	if found && previous.GivenUp() {
		return nil
	}
	attempt := 1
	if found {
		attempt = previous.Deliveries + 1
	}
	for ; ; attempt++ {
		decoded, err := storedDispatchFact(c.spec, kind, key, raw)
		if err == nil && decoded.Fact != nil {
			work, cancel := context.WithTimeout(ctx, c.spec.HandlerLimit)
			outcome := applyStored(work, log, position, c.spec, c.pool, decoded, handlers, dropped)
			cancel()
			if outcome.kind == outcomeNak {
				err = outcome.err
			} else if outcome.kind == outcomeAcked {
				err = position.clearFailure(ctx, c.pool)
			} else {
				return nil
			}
		} else if err == nil {
			return position.clearFailure(ctx, c.pool)
		}
		delay, waiting := retryDelay(uint64(attempt), c.spec, err)
		if !waiting {
			var failure record.IntakeFailure
			giveUp := false
			now := c.spec.Now()
			writeErr := storeRepairFailure(ctx, c, message, attempt, err, now, &failure, &giveUp)
			if writeErr != nil {
				return writeErr
			}
			if giveUp {
				return nil
			}
		}
		if !repairWait(ctx, delay) {
			return ctx.Err()
		}
	}
}
