package intake

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func projectDurableGeneration(config jetstream.ConsumerConfig) int64 {
	marker := config.Metadata[listenerwire.WakeRecordGenerationMetadata]
	if marker == "" {
		return 1
	}
	if generation, err := strconv.ParseInt(marker, 10, 64); err == nil && generation > 1 {
		return generation
	}
	return 1
}

// A protected name can still hold the superseded durable. Its start is immutable and an ordinary
// update would leave it unchanged. A replacement must be created at the new sequence, and a later
// recreation can start farther ahead only using a floor of this generation.
func requireProjectWakeGeneration(ctx context.Context, js jetstream.JetStream, pool store.TxPool,
	wanted jetstream.ConsumerConfig, current jetstream.ConsumerConfig) error {
	generation := projectDurableGeneration(wanted)
	if generation == 1 {
		return nil
	}
	if projectDurableGeneration(current) == generation && current.FilterSubject == wanted.FilterSubject &&
		len(current.FilterSubjects) == 0 && current.DeliverPolicy == jetstream.DeliverByStartSequencePolicy {
		if current.OptStartSeq == wanted.OptStartSeq {
			return nil
		}
		if current.OptStartSeq > wanted.OptStartSeq {
			stream, err := js.Stream(ctx, notificationStream)
			if err != nil {
				return err
			}
			floor, err := wakeGenerationFloor(ctx, pool, stream.CachedInfo(), wanted.Durable, generation)
			if err != nil {
				return err
			}
			if floor >= current.OptStartSeq-1 {
				return nil
			}
		}
	}
	return fmt.Errorf("project wake durable %s awaiting retire: held start %d, committed generation %d starts at %d",
		wanted.Durable, current.OptStartSeq, generation, wanted.OptStartSeq)
}

func wakeGenerationFloor(ctx context.Context, pool store.TxPool, stream *jetstream.StreamInfo, consumer string, generation int64) (uint64, error) {
	id := consumernames.StreamIdentity(stream)
	if id == "" {
		return 0, nil
	}
	floor, err := store.ReadOnly(ctx, pool, "read wake acknowledgement floor", func(ctx context.Context, tx pgx.Tx) (uint64, error) {
		var seq int64
		err := tx.QueryRow(ctx, `select stream_seq from wake_ack_floors
			where consumer = $1 and stream_id = $2 and record_generation = $3`, consumer, id, generation).Scan(&seq)
		return uint64(seq), err
	})
	if errors.Is(err, pgx.ErrNoRows) || floor > stream.State.LastSeq {
		return 0, nil
	}
	return floor, err
}

type wakeFloorProgress struct {
	reader *projectWake
	floor  uint64
}

func (c *Consumers) saveWakeFloors(ctx context.Context, seen *wakeFloorProgress) {
	p := c.projectWake.Load()
	if p == nil {
		return
	}
	stream, err := c.js.Stream(ctx, notificationStream)
	if err != nil {
		c.spec.Logger.Warn("intake: cannot read stream for the project wake acknowledgement floor", "error", err)
		return
	}
	info := stream.CachedInfo()
	if validateWakeTrust(p.trust, c.spec.Project, info) != nil {
		return
	}
	name, id := p.progress.name, p.trust.StreamID
	consumer, err := c.consumerInfo(ctx, name)
	if err != nil {
		c.spec.Logger.Warn("intake: cannot read wake acknowledgement floor", "consumer", name, "error", err)
		return
	}
	floor := consumer.AckFloor.Stream
	if floor == 0 || (seen.reader == p && floor <= seen.floor) || floor > info.State.LastSeq || floor >= math.MaxInt64 {
		return
	}
	switch names := c.names.(type) {
	case *durableNames:
		err = names.recordLastFloor(ctx, name, consumer.Name, consumer)
	case *fixedNaming:
		if projectDurableGeneration(consumer.Config) != p.trust.RecordGeneration {
			return
		}
		err = store.Transact(ctx, c.pool, func(ctx context.Context, tx pgx.Tx) error {
			// Lock the activation before the floor, as supersession does, so a last sweep of the old
			// reader cannot repopulate the floor after its transaction deletes it.
			_, err := tx.Exec(ctx, `insert into wake_ack_floors (consumer, stream_id, stream_seq, record_generation)
				select $1, stream_id, $3, record_generation from wake_trust
				where project = $4 and stream_id = $2 and record_generation = $5 for share
				on conflict (consumer, stream_id) do update set stream_seq = greatest(wake_ack_floors.stream_seq, excluded.stream_seq)
				where wake_ack_floors.record_generation = excluded.record_generation`,
				name, id, int64(floor), p.trust.Project, p.trust.RecordGeneration)
			return err
		})
	}
	if err != nil {
		c.spec.Logger.Warn("intake: cannot save wake acknowledgement floor", "consumer", name, "error", err)
		return
	}
	*seen = wakeFloorProgress{reader: p, floor: floor}
}
