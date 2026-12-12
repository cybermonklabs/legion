package intake

import (
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	// CheckpointEvery is how often each durable's acknowledged prefix is recorded; a test may set
	// ConsumerSpec.CheckpointEvery shorter.
	CheckpointEvery = 5 * time.Second
	// ReceiveHeartbeat is the heartbeat of each durable's pull, by which a durable JetStream lost
	// is noticed; a test may set ConsumerSpec.ReceiveHeartbeat shorter.
	ReceiveHeartbeat = 5 * time.Second
)

// checkpointLoop records each consumer's acknowledged prefix without holding a fact transaction.
func (c *Consumers) checkpointLoop(ctx context.Context) error {
	ctx = pg.Worker(ctx, pg.ClassFacts)
	ticker := time.NewTicker(c.spec.CheckpointEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			for _, d := range c.durables {
				if err := c.checkpointConsumer(ctx, d); err != nil && ctx.Err() == nil {
					c.spec.Logger.Warn("intake: a consumer checkpoint could not be recorded", "consumer", d.name, "error", err)
				}
			}
		}
	}
}

// checkpointConsumer records d's ack floor as its latest epoch's checkpoint, with the floor
// message's time and Dispatch event id. An epoch with an unresolved gap is left alone (its repair
// has not covered what lies below the floor), and so is one whose durable was never created. A
// floor message that cannot be read keeps the checkpoint's time and cursor.
func (c *Consumers) checkpointConsumer(ctx context.Context, d *durable) error {
	epoch, found, err := c.latestEpoch(ctx, d.name)
	if err != nil || !found || epoch.OpenedAt.IsZero() {
		return err
	}
	if epoch.Gap != nil && epoch.Gap.ResolvedAt.IsZero() {
		return nil
	}
	stream, err := c.js.Stream(ctx, notificationStream)
	if err != nil {
		return err
	}
	consumer, err := stream.Consumer(ctx, d.name)
	if err != nil {
		return err
	}
	seq := consumer.CachedInfo().AckFloor.Stream
	if seq == epoch.CheckpointSeq {
		return nil
	}
	at, id, read := c.checkpointMetadata(ctx, stream, d, seq)
	if !read {
		at = epoch.CheckpointTime
	}
	return writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		return record.PutIntakeCheckpoint(ctx, tx, d.name, epoch.Epoch, seq, at, id)
	})
}
