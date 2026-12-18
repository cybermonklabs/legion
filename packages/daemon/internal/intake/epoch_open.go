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

func consumerFilters(config jetstream.ConsumerConfig) []string {
	filters := slices.Clone(config.FilterSubjects)
	if config.FilterSubject != "" {
		filters = append(filters, config.FilterSubject)
	}
	slices.Sort(filters)
	return filters
}

// openConsumer creates d's durable at its checkpoint when JetStream lost it (createConsumer), or
// gives the one JetStream holds config, keeping the policy that created it. An unresolved gap of d
// closes its gate first (closeForGap).
func (c *Consumers) openConsumer(ctx context.Context, d *durable, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	gaps, err := c.unresolvedGaps(ctx, d.name)
	if err != nil {
		return nil, err
	}
	if len(gaps) != 0 {
		c.closeForGap(d)
	}
	fresh, err := c.js.Stream(ctx, notificationStream)
	if err != nil {
		return nil, err
	}
	existing, err := c.stream.Consumer(ctx, d.name)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return c.createConsumer(ctx, d, fresh, config)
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
	info := fresh.CachedInfo()
	ack := existing.CachedInfo().AckFloor.Stream
	epoch, found, err := c.latestEpoch(ctx, d.name)
	if err != nil {
		return nil, err
	}
	at, id, read := c.checkpointMetadata(ctx, fresh, d, ack)
	switch {
	case !found:
		if !read {
			at = info.State.LastTime
		}
		if at.IsZero() {
			at = c.spec.Now()
		}
		if err := writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
			var err error
			epoch, err = record.AdoptIntakeEpoch(ctx, tx, record.IntakeEpoch{Consumer: d.name, StreamCreated: info.Created,
				Filters: consumerFilters(config), StartSeq: max(uint64(1), created.OptStartSeq), CheckpointSeq: ack,
				CheckpointTime: at, CheckpointDispatchID: id})
			return err
		}); err != nil {
			return nil, err
		}
	case epoch.StreamCreated.IsZero() && read:
		// An epoch carried from the position the release before kept, read at the durable's ack
		// floor, so it has the floor's Dispatch cursor from this first open.
		if err := writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
			return record.PutIntakeCheckpoint(ctx, tx, d.name, epoch.Epoch, ack, at, id)
		}); err != nil {
			return nil, err
		}
	}
	if err := writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		_, err := record.AdoptIntakeStream(ctx, tx, d.name, epoch.Epoch, info.Created, consumerFilters(config))
		return err
	}); err != nil {
		return nil, err
	}
	return updated, nil
}

// checkpointMetadata reads the message at stream sequence seq: the time JetStream stored it and,
// for the Dispatch durable, the Dispatch event id its envelope names (0 for none). read is false
// when there is no such message to read (seq 0) or the read failed, and then both are zero.
func (c *Consumers) checkpointMetadata(ctx context.Context, stream jetstream.Stream, d *durable, seq uint64) (at time.Time, id int64, read bool) {
	if seq == 0 {
		return time.Time{}, 0, false
	}
	reading, cancel := context.WithTimeout(ctx, consumerOldestBound)
	message, err := stream.GetMsg(reading, seq)
	cancel()
	if err != nil {
		return time.Time{}, 0, false
	}
	if d.kind == dispatchDurable {
		id, _ = dispatchEnvelopeEventID(message.Data)
	}
	return message.Time.Truncate(time.Microsecond), id, true
}

// dispatchEnvelopeEventID is the Dispatch event id the envelope data names (dispatchEventNumber),
// and whether it names one.
func dispatchEnvelopeEventID(data []byte) (int64, bool) {
	var envelope struct {
		EventID string `json:"event_id"`
	}
	if json.Unmarshal(data, &envelope) != nil {
		return 0, false
	}
	return dispatchEventNumber(envelope.EventID)
}

// newestDispatchID is the Dispatch event id of the newest Dispatch message the stream holds that
// names one (0 for none, or a read that fails): the cursor a consumer's first epoch starts at. A
// message that names no event, Dispatch's announcement of a fleet start, is passed over to the one
// before it (dispatchBefore), as the repair's read of the newest does (newestPastGap).
func (c *Consumers) newestDispatchID(ctx context.Context) int64 {
	reading, cancel := context.WithTimeout(ctx, consumerOldestBound)
	defer cancel()
	message, err := c.stream.GetLastMsgForSubject(reading, dispatchSubjects)
	for err == nil && message != nil {
		if id, ok := dispatchEnvelopeEventID(message.Data); ok {
			return id
		}
		message, err = c.dispatchBefore(reading, 1, message.Sequence)
	}
	return 0
}

// createConsumer creates d's durable again, after the epoch that measures where it starts. The
// epoch is measured against the latest epoch whose durable JetStream created (an epoch whose create
// failed is abandoned, and measured again here): with none, the consumer's first epoch starts at
// the next message, with the newest Dispatch message's id as its cursor. Otherwise it
// starts after the latest epoch's checkpoint, recording a gap where the stream no longer holds that
// start (measureEpoch). A gap closes the durable's gate before the durable exists, so no fetch runs
// ahead of its repair. A durable made at the next message, or past a gap, may have missed events
// the stream passed before it, which the spec's DispatchGap is told of (toldOfGap). Its caller
// holds mu, or runs before Run: the stream's creation time it reads, which a stream made again
// changes, is what each message's position names from then on (consumeConsumer).
func (c *Consumers) createConsumer(ctx context.Context, d *durable, fresh jetstream.Stream, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	var previous record.IntakeEpoch
	var found bool
	if err := readTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		var err error
		previous, found, err = record.LatestOpenedIntakeEpoch(ctx, tx, d.name)
		return err
	}); err != nil {
		return nil, err
	}
	epoch := c.measureEpoch(ctx, d, fresh, config, previous, found)
	if found {
		if err := readRemadeFailures(ctx, c.pool, c.spec.Project, d.name, c.remade); err != nil {
			return nil, err
		}
		config.DeliverPolicy, config.OptStartSeq = jetstream.DeliverByStartSequencePolicy, epoch.StartSeq
	} else {
		config.DeliverPolicy, config.OptStartSeq = jetstream.DeliverNewPolicy, 0
	}
	if err := writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		var err error
		epoch, err = record.StartIntakeEpoch(ctx, tx, epoch)
		return err
	}); err != nil {
		return nil, err
	}
	if epoch.Gap != nil {
		c.closeForGap(d)
		c.spec.Logger.Warn("intake: a consumer lost a stream range; repair is pending", "consumer", d.name, "epoch", epoch.Epoch,
			"from", epoch.Gap.From, "to", epoch.Gap.To, "reason", epoch.Gap.Reason)
	}
	consumer, err := c.stream.CreateConsumer(ctx, config)
	if err != nil {
		return nil, err
	}
	if err := writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		return record.MarkIntakeEpochOpened(ctx, tx, d.name, epoch.Epoch)
	}); err != nil {
		return nil, err
	}
	c.created = fresh.CachedInfo().Created
	if !found || epoch.Gap != nil {
		c.spec.toldOfGap(d.name)
	}
	c.spec.Logger.Info("intake: a durable consumer is created at its checkpoint", "consumer", d.name, "epoch", epoch.Epoch, "start", epoch.StartSeq)
	return consumer, nil
}

// measureEpoch is the epoch d's durable is created at, read against the stream as it is now.
//
// With no previous epoch it is the consumer's first: it starts at the next message, its checkpoint
// the stream's last message, its cursor the newest Dispatch message's id.
//
// Otherwise it starts after the previous epoch's checkpoint and keeps its cursor. A stream made
// again since (a different creation time) or reset below the checkpoint is a restored stream: the
// old stream's messages after the checkpoint went with it, so the epoch starts at the new stream's
// first message, its checkpoint just below that start, and records a gap whose range is nominal,
// the old checkpoint's next sequence, since the repair reads by Dispatch cursor and time, not by
// sequence. A start the stream no longer holds is retention: the epoch starts at the stream's
// first message and records the range between as its gap.
func (c *Consumers) measureEpoch(ctx context.Context, d *durable, fresh jetstream.Stream, config jetstream.ConsumerConfig, previous record.IntakeEpoch, found bool) record.IntakeEpoch {
	info := fresh.CachedInfo()
	epoch := record.IntakeEpoch{Consumer: d.name, StreamCreated: info.Created, Filters: consumerFilters(config)}
	if !found {
		epoch.StartSeq, epoch.CheckpointSeq, epoch.CheckpointTime = info.State.LastSeq+1, info.State.LastSeq, info.State.LastTime
		if epoch.CheckpointTime.IsZero() {
			epoch.CheckpointTime = c.spec.Now()
		}
		if d.kind == dispatchDurable {
			epoch.CheckpointDispatchID = c.newestDispatchID(ctx)
		}
		return epoch
	}
	epoch.CheckpointSeq, epoch.CheckpointTime, epoch.CheckpointDispatchID = previous.CheckpointSeq, previous.CheckpointTime, previous.CheckpointDispatchID
	epoch.StartSeq = previous.CheckpointSeq + 1
	// PostgreSQL stores the stream's creation time to microsecond precision.
	madeAgain := !previous.StreamCreated.IsZero() && !previous.StreamCreated.Equal(info.Created.Truncate(time.Microsecond))
	reset := info.State.LastSeq < previous.CheckpointSeq
	switch {
	case madeAgain || reset:
		epoch.StartSeq = max(uint64(1), info.State.FirstSeq)
		epoch.CheckpointSeq = epoch.StartSeq - 1
		epoch.Gap = &record.IntakeGap{From: previous.CheckpointSeq + 1, To: previous.CheckpointSeq + 1,
			Reason: record.IntakeGapStreamRestored, Filters: previous.Filters}
	case info.State.FirstSeq > epoch.StartSeq:
		epoch.Gap = &record.IntakeGap{From: epoch.StartSeq, To: info.State.FirstSeq - 1, Reason: record.IntakeGapRetention, Filters: previous.Filters}
		epoch.StartSeq = info.State.FirstSeq
	}
	return epoch
}
