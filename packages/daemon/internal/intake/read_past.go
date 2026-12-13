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

	"github.com/sjawhar/legion/daemon/internal/store"
)

// readPastKey is the GitHub durable's metadata key that holds, as JSON, the spans it read past
// that are still to be applied (readPast). JetStream writes it in the update that changes the
// filter, so a span outlives the process that made it.
const readPastKey = "legion.read_past"

// readPast is a span of the notification stream that the GitHub durable passed while its filter
// did not hold Subjects: each message stored on one of them after the stream sequence After, up
// to the sequence the durable has delivered through.
type readPast struct {
	Subjects []string `json:"subjects"`
	After    uint64   `json:"after"`
}

func (s readPast) equal(other readPast) bool {
	return s.After == other.After && slices.Equal(s.Subjects, other.Subjects)
}

// readPastOf is the spans config's metadata holds (readPastKey).
func readPastOf(config jetstream.ConsumerConfig) ([]readPast, error) {
	held, ok := config.Metadata[readPastKey]
	if !ok {
		return nil, nil
	}
	var spans []readPast
	if err := json.Unmarshal([]byte(held), &spans); err != nil {
		return nil, fmt.Errorf("read the spans the GitHub durable read past (its metadata %s): %w", readPastKey, err)
	}
	return spans, nil
}

// keepReadPast is the GitHub durable's keep (openConsumer): the spans existing holds, less
// applied, and a span after after of the subjects config's filter holds that existing's does
// not. The update's metadata is those spans alone.
func keepReadPast(after uint64, applied *readPast) func(existing jetstream.ConsumerConfig, config *jetstream.ConsumerConfig) error {
	return func(existing jetstream.ConsumerConfig, config *jetstream.ConsumerConfig) error {
		spans, err := readPastOf(existing)
		if err != nil {
			return err
		}
		if applied != nil {
			spans = slices.DeleteFunc(spans, applied.equal)
		}
		var gained []string
		for _, subject := range config.FilterSubjects {
			if subject != existing.FilterSubject && !slices.Contains(existing.FilterSubjects, subject) {
				gained = append(gained, subject)
			}
		}
		if len(gained) > 0 {
			spans = append(spans, readPast{Subjects: gained, After: after})
		}
		config.Metadata = nil
		if len(spans) == 0 {
			return nil
		}
		held, err := json.Marshal(spans)
		if err != nil {
			return err
		}
		config.Metadata = map[string]string{readPastKey: string(held)}
		return nil
	}
}

// SeenThrough is a stream sequence that every message the stream stores after the call is above:
// the stream's last at OpenConsumers, or the greatest a consumer has received since. It reads no
// NATS, so a caller takes it inside the transaction that records a repository: no event of that
// repository stored after the commit is at or below it, which makes it the after
// SetRepositories asks for.
func (c *Consumers) SeenThrough() uint64 { return c.seen.Load() }

func (c *Consumers) see(seq uint64) {
	for {
		seen := c.seen.Load()
		if seq <= seen || c.seen.CompareAndSwap(seen, seq) {
			return
		}
	}
}

// applyReadPast applies the GitHub durable's spans (readPast) through the handling a delivery
// takes (handleMessage) until ctx ends: at Run's start, for the spans an earlier process left, and
// at each SetRepositories. A pass reads the spans and the sequence the durable has delivered
// through from one read of its info, since the durable delivers each message after that itself. A
// fact applied already, by the durable or by an earlier pass, is a duplicate under its
// processed_events mark and runs no handler, so each is applied once. A span applied whole is
// taken off the durable (takeOffReadPast). A pass that fails leaves its span on the durable and
// runs again after the delay a failed delivery earns (retryDelay), counting the passes that failed
// in a row.
func (c *Consumers) applyReadPast(ctx context.Context, handlers []Handler) {
	ctx = store.ForConcurrentWorker(ctx)
	dropped := newDroppedSettlements()
	var failed uint64
	for {
		var retry <-chan time.Time
		if err := c.readPastPass(ctx, handlers, dropped); err != nil && ctx.Err() == nil {
			failed++
			delay, _ := retryDelay(failed, c.spec, err)
			c.spec.Logger.Warn("intake: what the GitHub durable read past was not applied; applying it again",
				"retryIn", delay.String(), "error", err)
			retry = time.After(delay)
		} else {
			failed = 0
		}
		select {
		case <-ctx.Done():
			return
		case <-c.readPastWake:
		case <-retry:
		}
	}
}

func (c *Consumers) readPastPass(ctx context.Context, handlers []Handler, dropped *droppedSettlements) error {
	consumer, err := c.stream.Consumer(ctx, githubConsumerName(c.spec.Project))
	if err != nil {
		return fmt.Errorf("read the GitHub durable's info: %w", err)
	}
	info := consumer.CachedInfo()
	spans, err := readPastOf(info.Config)
	if err != nil {
		return err
	}
	for _, span := range spans {
		applied, err := c.applySpan(ctx, span, info.Delivered.Stream, handlers, dropped)
		if err != nil {
			return err
		}
		if err := c.takeOffReadPast(ctx, span); err != nil {
			return err
		}
		c.spec.Logger.Info("intake: the GitHub durable applied what it read past on subjects its filter took in",
			"subjects", span.Subjects, "after", span.After, "through", info.Delivered.Stream, "applied", applied)
	}
	return nil
}

// applySpan handles each message stored on one of span's subjects after span.After and at or
// below through, in stream order on each subject, and answers how many facts it applied.
func (c *Consumers) applySpan(ctx context.Context, span readPast, through uint64, handlers []Handler, dropped *droppedSettlements) (int, error) {
	applied := 0
	for _, subject := range span.Subjects {
		for next := span.After + 1; next <= through; {
			message, err := c.stream.GetMsg(ctx, next, jetstream.WithGetMsgSubject(subject))
			if errors.Is(err, jetstream.ErrMsgNotFound) {
				break
			}
			if err != nil {
				return applied, fmt.Errorf("read the message on %s at or after stream sequence %d: %w", subject, next, err)
			}
			if message.Sequence > through {
				break
			}
			next = message.Sequence + 1
			outcome := c.applyStored(ctx, message, handlers, dropped)
			if outcome.kind == outcomeNak {
				return applied, fmt.Errorf("%s at stream sequence %d: %w", outcome.what, message.Sequence, outcome.err)
			}
			if outcome.kind == outcomeApplied {
				applied++
			}
		}
	}
	return applied, nil
}

// applyStored handles message as its delivery is handled (consumeMessage), with no stream
// position: the durable has moved past it. A message that does not decode is passed by with a
// line that names it.
func (c *Consumers) applyStored(ctx context.Context, message *jetstream.RawStreamMsg, handlers []Handler, dropped *droppedSettlements) messageOutcome {
	decoded, err := decodeMessage(message.Subject, c.spec.Project, c.repositories(), c.links, message.Data, c.spec.RankWatch)
	if err != nil {
		c.spec.Logger.Warn("intake: a message the GitHub durable read past does not decode and is passed by",
			"subject", message.Subject, "stream_seq", message.Sequence, "error", err)
		return ackOutcome()
	}
	if decoded.Fact == nil {
		return ackOutcome()
	}
	log := func(level slog.Level, line string, attributes ...any) {
		c.spec.Logger.Log(context.Background(), level, line,
			append(attributes, "subject", message.Subject, "stream_seq", message.Sequence, "read_past", true)...)
	}
	work, cancel := context.WithTimeout(store.ForConcurrentWorker(ctx), c.spec.HandlerLimit)
	defer cancel()
	return handleMessage(work, log, nil, c.spec, c.pool, decoded, handlers, dropped)
}

// takeOffReadPast takes applied off the GitHub durable, under the lock SetRepositories updates the
// durable under, so neither update loses a span the other wrote.
func (c *Consumers) takeOffReadPast(ctx context.Context, applied readPast) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	github, err := openConsumer(ctx, c.js, c.stream, c.pool, c.spec, c.remade, githubConsumerConfig(c.spec, c.repos), keepReadPast(0, &applied))
	if err != nil {
		return fmt.Errorf("take an applied span off the GitHub durable: %w", err)
	}
	c.github = github
	return nil
}
