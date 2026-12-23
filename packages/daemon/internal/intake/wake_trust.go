package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const WakeTrustPath = "/etc/legion-wake-trust/wake-trust.json"

// WakeTrustRecord is the deployment's retained capture made after all wake publishers are protected.
type WakeTrustRecord struct {
	Project  string `json:"project"`
	Stream   string `json:"stream"`
	StreamID string `json:"envoy_stream_id"`
	Sequence uint64 `json:"last_sequence"`
	Private  bool   `json:"private"`
}

type projectWake struct {
	trust    WakeTrustRecord
	subject  string
	consumer jetstream.Consumer
	progress *consumerProgress
}

func readWakeTrustFile(path string) (*WakeTrustRecord, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	const maxBytes = 8192
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBytes {
		return nil, errors.New("wake trust record is too large")
	}
	var wire struct {
		WakeTrustRecord
		Sequence *uint64 `json:"last_sequence"`
		Private  *bool   `json:"private"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wire); err != nil {
		return nil, err
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return nil, errors.New("wake trust file must contain one JSON object")
	}
	if wire.Sequence == nil || wire.Private == nil {
		return nil, errors.New("wake trust record needs last_sequence and private")
	}
	wire.WakeTrustRecord.Sequence, wire.WakeTrustRecord.Private = *wire.Sequence, *wire.Private
	return &wire.WakeTrustRecord, nil
}

func (r WakeTrustRecord) validate(project string, info *jetstream.StreamInfo) error {
	switch {
	case r.Project != project || r.Stream != notificationStream || r.Stream != info.Config.Name:
		return errors.New("wake trust record names another project or stream")
	case r.StreamID == "" || r.StreamID != consumernames.StreamIdentity(info):
		return errors.New("wake trust record does not name the current stream identity")
	case r.Sequence >= math.MaxInt64 || r.Sequence > info.State.LastSeq:
		return errors.New("wake trust boundary is beyond the current stream")
	}
	_, err := listenerwire.ProjectWakeSubject(project, r.Private)
	return err
}

func wakeTrustFor(ctx context.Context, pool store.TxPool, project, file string, info *jetstream.StreamInfo) (WakeTrustRecord, error) {
	input, err := readWakeTrustFile(file)
	if err != nil {
		return WakeTrustRecord{}, err
	}
	id := consumernames.StreamIdentity(info)
	if input != nil {
		if err := input.validate(project, info); err != nil {
			return WakeTrustRecord{}, err
		}
	}
	var record WakeTrustRecord
	err = store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if input != nil {
			if _, err := tx.Exec(ctx, `insert into wake_trust (project, stream_id, boundary, private)
				values ($1, $2, $3, $4) on conflict (project, stream_id) do nothing`,
				project, id, int64(input.Sequence), input.Private); err != nil {
				return err
			}
		}
		var seq int64
		if err := tx.QueryRow(ctx, `select boundary, private from wake_trust where project = $1 and stream_id = $2`, project, id).
			Scan(&seq, &record.Private); err != nil {
			return err
		}
		record.Project, record.Stream, record.StreamID, record.Sequence = project, notificationStream, id, uint64(seq)
		if input != nil && record != *input {
			return errors.New("wake trust record differs from the committed record")
		}
		return record.validate(project, info)
	})
	return record, err
}

func projectWakeConsumerName(project string) string { return WakeConsumerName(project) + "-project" }

func (c *Consumers) openProjectWake(ctx context.Context, info *jetstream.StreamInfo) (*projectWake, error) {
	if c.spec.WakeTrustFile == "" {
		return nil, nil
	}
	trust, err := wakeTrustFor(ctx, c.pool, c.spec.Project, c.spec.WakeTrustFile, info)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("validate and commit the project wake trust record: %w", err)
	}
	subject, err := listenerwire.ProjectWakeSubject(trust.Project, trust.Private)
	if err != nil {
		return nil, err
	}
	name := projectWakeConsumerName(trust.Project)
	consumer, err := c.open(ctx, jetstream.ConsumerConfig{Durable: name, FilterSubject: subject,
		AckPolicy: jetstream.AckExplicitPolicy, AckWait: c.spec.AckWait, DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
		OptStartSeq: trust.Sequence + 1})
	if err != nil {
		return nil, fmt.Errorf("open the project wake durable: %w", err)
	}
	p := &projectWake{trust: trust, subject: subject, consumer: consumer,
		progress: &consumerProgress{name: name, opened: c.spec.Clock.Now()}}
	c.projectWake.Store(p)
	c.spec.Logger.Info("intake: project wake durable opened", "consumer", name, "stream_id", trust.StreamID, "boundary", trust.Sequence)
	return p, nil
}

// Only the mounted original record can turn on project intake while the daemon keeps reading its
// shared durable. An absent file is not a request to capture a boundary.
func (c *Consumers) runProjectWake(ctx context.Context, handlers []Handler) error {
	if p := c.projectWake.Load(); p != nil {
		return c.consumeConsumer(ctx, p.consumer, p.progress, handlers)
	}
	c.spec.Logger.Info("intake: shared wake intake only; waiting for the retained project wake record")
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if _, err := os.Stat(c.spec.WakeTrustFile); errors.Is(err, os.ErrNotExist) {
			continue
		}
		work, cancel := context.WithTimeout(pg.Worker(ctx, pg.ClassSupervise), c.spec.AckWait)
		stream, err := c.js.Stream(work, notificationStream)
		var project *projectWake
		if err == nil {
			project, err = c.openProjectWake(work, stream.CachedInfo())
		}
		cancel()
		if err != nil {
			c.spec.Logger.Error("intake: project wake intake refused", "error", err)
			continue
		}
		if project != nil {
			return c.consumeConsumer(ctx, project.consumer, project.progress, handlers)
		}
	}
}

func ownProjectWake(subject, project string) bool {
	if !strings.HasSuffix(subject, ".wake") || subject == legionWakeSubject ||
		(!strings.HasPrefix(subject, "notifications.legion.") && !strings.HasPrefix(subject, "private.")) {
		return false
	}
	plain, err := listenerwire.ProjectWakeSubject(project, false)
	if err != nil {
		return false
	}
	if subject == plain {
		return true
	}
	private, err := listenerwire.ProjectWakeSubject(project, true)
	return err == nil && subject == private
}

func (p *projectWake) accepts(subject, streamID string, seq uint64) bool {
	return p != nil && subject == p.subject && streamID == p.trust.StreamID && seq > p.trust.Sequence
}

func (c *Consumers) projectWakeEvidence(ctx context.Context, p *projectWake, metadata *jetstream.MsgMetadata) (string, error) {
	if metadata == nil || metadata.Stream != notificationStream || logicalConsumer(metadata) != p.progress.name {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, c.spec.AckWait)
	defer cancel()
	stream, err := c.js.Stream(ctx, notificationStream)
	if err != nil {
		return "", err
	}
	info := stream.CachedInfo()
	if err := p.trust.validate(c.spec.Project, info); err != nil {
		return "", err
	}
	if metadata.Sequence.Stream > info.State.LastSeq {
		return "", errors.New("project wake is beyond the current stream")
	}
	return consumernames.StreamIdentity(info), nil
}

func wakeFloor(ctx context.Context, pool store.TxPool, stream *jetstream.StreamInfo, consumer string) (uint64, error) {
	id := consumernames.StreamIdentity(stream)
	if id == "" {
		return 0, nil
	}
	floor, err := store.ReadOnly(ctx, pool, "read wake acknowledgement floor", func(ctx context.Context, tx pgx.Tx) (uint64, error) {
		var seq int64
		err := tx.QueryRow(ctx, `select stream_seq from wake_ack_floors where consumer = $1 and stream_id = $2`, consumer, id).Scan(&seq)
		return uint64(seq), err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if floor > stream.State.LastSeq {
		return 0, nil
	}
	return floor, err
}

func (c *Consumers) saveWakeFloors(ctx context.Context, seen map[string]uint64) {
	stream, err := c.js.Stream(ctx, notificationStream)
	if err != nil {
		c.spec.Logger.Warn("intake: cannot read stream for the wake acknowledgement floors", "error", err)
		return
	}
	info := stream.CachedInfo()
	id := consumernames.StreamIdentity(info)
	if id == "" {
		return
	}
	shared := WakeConsumerName(c.spec.Project)
	names := []string{shared}
	if p := c.projectWake.Load(); p != nil && p.trust.validate(c.spec.Project, info) == nil {
		names = append(names, p.progress.name)
	}
	for _, name := range names {
		consumer, err := c.consumerInfo(ctx, name)
		if err != nil {
			c.spec.Logger.Warn("intake: cannot read wake acknowledgement floor", "consumer", name, "error", err)
			continue
		}
		floor := consumer.AckFloor.Stream
		if key := name + "/" + id; floor > seen[key] && floor <= info.State.LastSeq && floor < math.MaxInt64 {
			switch names := c.names.(type) {
			case *durableNames:
				err = names.names.RecordLastFloor(ctx, name, consumer.Name, floor, id)
			case *fixedNaming:
				err = store.Transact(ctx, c.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `insert into wake_ack_floors (consumer, stream_id, stream_seq) values ($1, $2, $3)
						on conflict (consumer, stream_id) do update set stream_seq = greatest(wake_ack_floors.stream_seq, excluded.stream_seq)`,
						name, id, int64(floor))
					return err
				})
			}
			if err != nil {
				c.spec.Logger.Warn("intake: cannot save wake acknowledgement floor", "consumer", name, "error", err)
				continue
			}
			seen[key] = floor
		}
	}
}
