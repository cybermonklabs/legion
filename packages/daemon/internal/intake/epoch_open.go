package intake

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// repairGate holds the fetch stop and the signal to a durable's repairer. The consumer mutex protects it.
type repairGate struct {
	wait       chan struct{}
	signal     chan struct{}
	stop       func()
	generation uint64
}

func consumerFilters(config jetstream.ConsumerConfig) []string {
	filters := slices.Clone(config.FilterSubjects)
	if config.FilterSubject != "" {
		filters = append(filters, config.FilterSubject)
	}
	slices.Sort(filters)
	return filters
}

func (c *Consumers) closeForGap(name string) {
	gate := c.gates[name]
	if name == dispatchConsumerName(c.spec.Project) {
		gate.generation++
		if gate.wait == nil {
			gate.wait = make(chan struct{})
		}
		if gate.stop != nil {
			gate.stop()
			gate.stop = nil
		}
	}
	select {
	case gate.signal <- struct{}{}:
	default:
	}
}

func (c *Consumers) latestEpoch(ctx context.Context, name string) (epoch record.IntakeEpoch, found bool, err error) {
	err = readTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		epoch, found, err = record.LatestIntakeEpoch(ctx, tx, name)
		return err
	})
	return
}

func (c *Consumers) openConsumer(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	name := config.Durable
	epoch, found, err := c.latestEpoch(ctx, name)
	if err != nil {
		return nil, err
	}
	var gaps []record.IntakeEpoch
	if err := readTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		var err error
		gaps, err = record.UnresolvedIntakeGaps(ctx, tx, []string{name})
		return err
	}); err != nil {
		return nil, err
	}
	if len(gaps) != 0 {
		c.closeForGap(name)
	}
	fresh, err := c.js.Stream(ctx, notificationStream)
	if err != nil {
		return nil, err
	}
	info := fresh.CachedInfo()
	existing, err := c.stream.Consumer(ctx, name)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return c.createConsumer(ctx, fresh, config, epoch, found)
	}
	if err != nil {
		return nil, err
	}
	created := existing.CachedInfo().Config
	config.DeliverPolicy, config.OptStartSeq, config.OptStartTime = created.DeliverPolicy, created.OptStartSeq, created.OptStartTime
	updated, err := c.stream.UpdateConsumer(ctx, config)
	if err != nil {
		return nil, err
	}
	ack := existing.CachedInfo().AckFloor.Stream
	if !found {
		epoch = record.IntakeEpoch{Consumer: name, StreamCreated: info.Created, StartSeq: max(uint64(1), created.OptStartSeq),
			CheckpointSeq: ack, CheckpointTime: info.State.LastTime, Filters: consumerFilters(config)}
		if epoch.CheckpointTime.IsZero() {
			epoch.CheckpointTime = c.spec.Now()
		}
		if err := writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
			var err error
			epoch, err = record.StartIntakeEpoch(ctx, tx, epoch)
			return err
		}); err != nil {
			return nil, err
		}
	}
	if epoch.StreamCreated.IsZero() {
		at, id := c.checkpointMetadata(ctx, fresh, name, ack, time.Time{}, 0)
		if err := writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
			return record.PutIntakeCheckpoint(ctx, tx, name, epoch.Epoch, ack, at, id)
		}); err != nil {
			return nil, err
		}
	}
	if err := writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		_, err := record.AdoptIntakeStream(ctx, tx, name, epoch.Epoch, info.Created, consumerFilters(config))
		return err
	}); err != nil {
		return nil, err
	}
	return updated, nil
}

func (c *Consumers) checkpointMetadata(ctx context.Context, stream jetstream.Stream, name string, seq uint64, at time.Time, id int64) (time.Time, int64) {
	if seq == 0 {
		return at, id
	}
	read, cancel := context.WithTimeout(ctx, consumerOldestBound)
	message, err := stream.GetMsg(read, seq)
	cancel()
	if err != nil {
		return at, id
	}
	at = message.Time.Truncate(time.Microsecond)
	if name == dispatchConsumerName(c.spec.Project) {
		var envelope struct {
			EventID string `json:"event_id"`
		}
		if json.Unmarshal(message.Data, &envelope) == nil {
			if eventID, ok := dispatchEventNumber(envelope.EventID); ok {
				id = eventID
			}
		}
	}
	return at, id
}

func (c *Consumers) createConsumer(ctx context.Context, fresh jetstream.Stream, config jetstream.ConsumerConfig, previous record.IntakeEpoch, found bool) (jetstream.Consumer, error) {
	name := config.Durable
	info := fresh.CachedInfo()
	start := info.State.LastSeq + 1
	at := info.State.LastTime
	if at.IsZero() {
		at = c.spec.Now()
	}
	epoch := record.IntakeEpoch{Consumer: name, StreamCreated: info.Created, Filters: consumerFilters(config), StartSeq: start,
		CheckpointSeq: info.State.LastSeq, CheckpointTime: at}
	if !found {
		config.DeliverPolicy = jetstream.DeliverNewPolicy
	} else {
		if err := readRemadeFailures(ctx, c.pool, c.spec.Project, name, c.remade); err != nil {
			return nil, err
		}
		epoch.CheckpointSeq, epoch.CheckpointTime, epoch.CheckpointDispatchID = previous.CheckpointSeq, previous.CheckpointTime, previous.CheckpointDispatchID
		start = previous.CheckpointSeq + 1
		// PostgreSQL stores the stream's creation time to microsecond precision.
		restored := !previous.StreamCreated.IsZero() && !previous.StreamCreated.Equal(info.Created.Truncate(time.Microsecond)) || info.State.LastSeq < previous.CheckpointSeq
		if restored {
			start = max(uint64(1), info.State.FirstSeq)
			epoch.Gap = &record.IntakeGap{From: previous.CheckpointSeq + 1, To: max(previous.CheckpointSeq+1, start-1), Reason: record.IntakeGapStreamRestored, Filters: previous.Filters}
		} else if info.State.FirstSeq > start {
			epoch.Gap = &record.IntakeGap{From: start, To: info.State.FirstSeq - 1, Reason: record.IntakeGapRetention, Filters: previous.Filters}
			start = info.State.FirstSeq
		}
		epoch.StartSeq = start
		config.DeliverPolicy, config.OptStartSeq = jetstream.DeliverByStartSequencePolicy, start
	}
	if err := writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		var err error
		epoch, err = record.StartIntakeEpoch(ctx, tx, epoch)
		return err
	}); err != nil {
		return nil, err
	}
	if epoch.Epoch == 1 && epoch.OpenedAt.IsZero() && epoch.Gap == nil {
		config.DeliverPolicy, config.OptStartSeq = jetstream.DeliverNewPolicy, 0
	} else if epoch.StartSeq != 0 {
		config.DeliverPolicy, config.OptStartSeq = jetstream.DeliverByStartSequencePolicy, epoch.StartSeq
	}
	if epoch.Gap != nil && epoch.Gap.ResolvedAt.IsZero() {
		c.closeForGap(name)
		c.spec.Logger.Warn("intake: a consumer lost a stream range; repair is pending", "consumer", name, "from", epoch.Gap.From, "to", epoch.Gap.To, "reason", epoch.Gap.Reason)
	}
	consumer, err := c.stream.CreateConsumer(ctx, config)
	if err != nil {
		return nil, err
	}
	if err := writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		return record.MarkIntakeEpochOpened(ctx, tx, name, epoch.Epoch)
	}); err != nil {
		return nil, err
	}
	c.spec.Logger.Info("intake: a durable consumer is created at its checkpoint", "consumer", name, "epoch", epoch.Epoch, "start", epoch.StartSeq)
	return consumer, nil
}
