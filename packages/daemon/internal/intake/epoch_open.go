package intake

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"

	"github.com/sjawhar/legion/daemon/internal/fault"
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
	var previous record.IntakeEpoch
	var found bool
	if err := readTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		var err error
		previous, found, err = record.LatestOpenedIntakeEpoch(ctx, tx, d.name)
		return err
	}); err != nil {
		return nil, err
	}
	var consumer jetstream.Consumer
	switch names := c.names.(type) {
	case *fixedNaming:
		if err := names.rereadMarker(ctx); err != nil {
			return nil, err
		}
		consumer, err = c.openFixedEpoch(ctx, d, fresh, config, previous, found)
	case *durableNames:
		consumer, err = c.openFreshEpoch(ctx, d, names, fresh, config, previous, found)
	default:
		return nil, errors.New("the intake consumer naming is not initialized")
	}
	if err != nil {
		return nil, err
	}
	c.created = fresh.CachedInfo().Created
	d.progress.unfinished.openStream(c.created)
	// JetStream already took the configuration. Live filter setters must use it even if
	// recording the new epoch or filter generation fails and must be retried.
	return consumer, c.bindEpoch(ctx, d, fresh, consumer.CachedInfo())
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

func (c *Consumers) openFixedEpoch(ctx context.Context, d *durable, stream jetstream.Stream, config jetstream.ConsumerConfig,
	previous record.IntakeEpoch, found bool) (jetstream.Consumer, error) {
	existing, err := c.stream.Consumer(ctx, d.name)
	if err == nil {
		keepConsumerStart(&config, existing.CachedInfo())
		return c.stream.UpdateConsumer(ctx, config)
	}
	if fault.NATS(fault.NATSConsumerGet, err).Class != fault.Gone {
		return nil, err
	}
	epoch := c.measureEpoch(ctx, d, stream, config, previous, found)
	if found {
		if err := readRemadeFailures(ctx, c.pool, c.spec.Project, d.name, c.remade); err != nil {
			return nil, err
		}
		config.DeliverPolicy, config.OptStartSeq = jetstream.DeliverByStartSequencePolicy, epoch.StartSeq
	} else {
		config.DeliverPolicy = jetstream.DeliverNewPolicy
	}
	if _, err := c.prepareEpoch(ctx, d, epoch, d.name); err != nil {
		return nil, err
	}
	consumer, err := c.stream.CreateConsumer(ctx, config)
	if err == nil && (!found || epoch.Gap != nil) {
		c.spec.toldOfGap(d.name)
	}
	if err == nil {
		c.spec.Logger.Info("intake: a durable consumer is created at its checkpoint", "consumer", d.name, "start", epoch.StartSeq)
	}
	return consumer, err
}

func (c *Consumers) openFreshEpoch(ctx context.Context, d *durable, names *durableNames, stream jetstream.Stream,
	config jetstream.ConsumerConfig, previous record.IntakeEpoch, found bool) (jetstream.Consumer, error) {
	req := consumernames.CreateRequest{First: names.first}
	imported := found && previous.Physical == ""
	switch {
	case imported:
		// The imported position is the greatest applied sequence, not an acknowledged prefix.
		// Ensure must obtain the start from the selection record and never go past this cap.
		req.MaxProvenStart = previous.CheckpointSeq + 1
	case found:
		req.Lower = c.measureEpoch(ctx, d, stream, config, previous, true).StartSeq
		identity, err := names.streamID(ctx)
		if err != nil {
			return nil, err
		}
		req.First = func(ctx context.Context) (consumernames.Start, error) {
			current, _, err := names.store.Read(ctx, d.name)
			if err != nil {
				return consumernames.Start{}, err
			}
			state, err := names.store.State(ctx)
			if err != nil {
				return consumernames.Start{}, err
			}
			if current.Current != previous.Physical || state.StreamID != identity {
				return names.first(ctx)
			}
			if state.ReplayFrom > 0 {
				return consumernames.Start{Seq: min(req.Lower, state.ReplayFrom)}, nil
			}
			return consumernames.Start{Seq: req.Lower}, nil
		}
	}
	return names.openWithStart(ctx, config, req, func(ctx context.Context, physical string, reserved consumernames.Start) error {
		// A reservation can wait for another name operation. Read retention again before
		// creating the durable; the earlier snapshot only chose its reserved start.
		fresh, err := c.js.Stream(ctx, notificationStream)
		if err != nil {
			return err
		}
		if !fresh.CachedInfo().Created.Equal(stream.CachedInfo().Created) {
			return errors.New("the notification stream changed during the durable reservation")
		}
		prior := previous
		if imported && reserved.Native == "" && reserved.Seq-1 < prior.CheckpointSeq {
			prior.CheckpointSeq = reserved.Seq - 1
			if at, _, ok := c.checkpointMetadata(ctx, fresh, d, prior.CheckpointSeq); ok {
				prior.CheckpointTime = at
			}
		}
		epoch := c.measureEpoch(ctx, d, fresh, config, prior, found)
		if reserved.Native == "" {
			// The reserved start includes an operator's earlier replay boundary.
			epoch.StartSeq = reserved.Seq
			epoch.CheckpointSeq = min(epoch.CheckpointSeq, reserved.Seq-1)
		}
		if _, err := c.prepareEpoch(ctx, d, epoch, physical); err != nil {
			return err
		}
		if reserved.Native == consumernames.NativeNew || epoch.Gap != nil {
			c.spec.toldOfGap(d.name)
		}
		return nil
	})
}

func (c *Consumers) prepareEpoch(ctx context.Context, d *durable, epoch record.IntakeEpoch, physical string) (int64, error) {
	epoch.Physical = physical
	var number int64
	if err := writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		var err error
		number, err = record.StartIntakeEpoch(ctx, tx, epoch)
		return err
	}); err != nil {
		return 0, err
	}
	if epoch.Gap != nil {
		c.closeForGap(d)
		c.spec.Logger.Warn("intake: a consumer lost a stream range; repair is pending", "consumer", d.name,
			"from", epoch.Gap.From, "to", epoch.Gap.To, "reason", epoch.Gap.Reason)
	}
	return number, nil
}

// bindEpoch completes the prepared epoch of the selected consumer, including a create that
// reached JetStream before the daemon could publish the selection. An existing durable from
// before epochs takes its actual floor, not the old greatest-applied position.
func (c *Consumers) bindEpoch(ctx context.Context, d *durable, stream jetstream.Stream, info *jetstream.ConsumerInfo) error {
	created := stream.CachedInfo().Created
	epoch, found, err := c.latestEpoch(ctx, d.name)
	if err != nil {
		return err
	}
	sameName := found && epoch.Physical == info.Name && epoch.StreamCreated.Equal(created.Truncate(time.Microsecond))
	bound := sameName && epoch.ConsumerCreated.Equal(info.Created.Truncate(time.Microsecond))
	prepared := sameName && epoch.ConsumerCreated.IsZero()
	filters := consumerFilters(info.Config)
	if bound {
		if !epoch.OpenedAt.IsZero() && slices.Equal(epoch.Filters, filters) {
			return nil
		}
		return writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
			_, err := record.AdoptIntakeStream(ctx, tx, d.name, epoch.Epoch, created, filters)
			return err
		})
	}
	legacy := found && epoch.Physical == ""
	if !prepared && !legacy && found {
		epoch = c.measureEpoch(ctx, d, stream, info.Config, epoch, true)
		epoch.Physical, epoch.ConsumerCreated = info.Name, info.Created
		epoch.Epoch, err = c.prepareEpoch(ctx, d, epoch, info.Name)
		if err != nil {
			return err
		}
	}
	if !prepared || info.Config.DeliverPolicy == jetstream.DeliverNewPolicy {
		ack := info.AckFloor.Stream
		at, id, read := c.checkpointMetadata(ctx, stream, d, ack)
		if !read {
			at = stream.CachedInfo().State.LastTime
			if at.IsZero() {
				at = c.spec.Clock.Now()
			}
		}
		epoch.StartSeq = info.Config.OptStartSeq
		if epoch.StartSeq == 0 {
			epoch.StartSeq = max(uint64(1), info.Delivered.Stream+1)
		}
		if epoch.Gap == nil {
			epoch.CheckpointSeq, epoch.CheckpointTime = ack, at
			if id != 0 {
				epoch.CheckpointDispatchID = id
			}
		}
	}
	epoch.Consumer, epoch.Physical, epoch.ConsumerCreated, epoch.StreamCreated = d.name, info.Name, info.Created, created
	epoch.Filters = filters
	return writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		if !found {
			return record.AdoptIntakeEpoch(ctx, tx, epoch)
		}
		return record.BindIntakeConsumer(ctx, tx, epoch)
	})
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
			epoch.CheckpointTime = c.spec.Clock.Now()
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
