package intake

import (
	"context"
	"encoding/json"
	"time"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	CheckpointEvery  = 5 * time.Second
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
			for _, name := range []string{dispatchConsumerName(c.spec.Project), githubConsumerName(c.spec.Project), wakeConsumerName(c.spec.Project)} {
				if err := c.checkpointConsumer(ctx, name); err != nil && ctx.Err() == nil {
					c.spec.Logger.Warn("intake: a consumer checkpoint could not be recorded", "consumer", name, "error", err)
				}
			}
		}
	}
}

func (c *Consumers) checkpointConsumer(ctx context.Context, name string) error {
	var epoch record.IntakeEpoch
	var found bool
	if err := readTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		var err error
		epoch, found, err = record.LatestIntakeEpoch(ctx, tx, name)
		return err
	}); err != nil || !found {
		return err
	}
	if epoch.Gap != nil && epoch.Gap.ResolvedAt.IsZero() {
		return nil
	}
	stream, err := c.js.Stream(ctx, notificationStream)
	if err != nil {
		return err
	}
	consumer, err := stream.Consumer(ctx, name)
	if err != nil {
		return err
	}
	seq := consumer.CachedInfo().AckFloor.Stream
	if seq == epoch.CheckpointSeq {
		return nil
	}
	at, eventID := epoch.CheckpointTime, epoch.CheckpointDispatchID
	if seq < epoch.CheckpointSeq {
		at, eventID = time.Time{}, 0
	}
	if seq != 0 {
		read, cancel := context.WithTimeout(ctx, consumerOldestBound)
		message, err := stream.GetMsg(read, seq)
		cancel()
		if err == nil {
			at = message.Time.Truncate(time.Microsecond)
			if name == dispatchConsumerName(c.spec.Project) {
				var envelope struct {
					EventID string `json:"event_id"`
				}
				if json.Unmarshal(message.Data, &envelope) == nil {
					if id, ok := dispatchEventNumber(envelope.EventID); ok {
						eventID = id
					}
				}
			}
		}
	}
	return writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		return record.PutIntakeCheckpoint(ctx, tx, name, epoch.Epoch, seq, at, eventID)
	})
}
