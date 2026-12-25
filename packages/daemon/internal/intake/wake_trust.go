package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/fault"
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

var errNoWakeTrustMount = errors.New("a project wake boundary is committed, but no wake trust record is mounted to give the project's privacy, so project wake intake stays closed")

type wakeTrustRefusal struct {
	committed WakeTrustRecord
	mounted   *WakeTrustRecord
	reason    error
}

func (r *wakeTrustRefusal) Error() string {
	mounted := "unreadable"
	if m := r.mounted; m != nil {
		mounted = fmt.Sprintf("project=%s stream=%s envoy_stream_id=%s last_sequence=%d private=%t", m.Project, m.Stream, m.StreamID, m.Sequence, m.Private)
	}
	return fmt.Sprintf("mounted project wake trust record refused, so project wake intake stays closed: %v (committed project=%s stream_id=%s boundary=%d; mounted %s)",
		r.reason, r.committed.Project, r.committed.StreamID, r.committed.Sequence, mounted)
}

func (r *wakeTrustRefusal) Unwrap() error { return r.reason }

func wakeTrustFor(ctx context.Context, pool store.TxPool, project, file string, info *jetstream.StreamInfo) (WakeTrustRecord, error) {
	input, mountErr := readWakeTrustFile(file)
	if mountErr == nil && input != nil {
		mountErr = input.validate(project, info)
	}
	mounted := input
	if mountErr != nil {
		input = nil
	}
	id := consumernames.StreamIdentity(info)
	record := WakeTrustRecord{Project: project, Stream: notificationStream, StreamID: id}
	err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if input != nil {
			if _, err := tx.Exec(ctx, `insert into wake_trust (project, stream_id, boundary)
				values ($1, $2, $3) on conflict (project, stream_id) do nothing`,
				project, id, int64(input.Sequence)); err != nil {
				return err
			}
		}
		var seq int64
		if err := tx.QueryRow(ctx, `select boundary from wake_trust where project = $1 and stream_id = $2`, project, id).
			Scan(&seq); err != nil {
			return err
		}
		record.Sequence = uint64(seq)
		return record.validate(project, info)
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows) && mountErr != nil:
		return WakeTrustRecord{}, mountErr
	case err != nil:
		return WakeTrustRecord{}, err
	case mountErr != nil:
		return WakeTrustRecord{}, &wakeTrustRefusal{committed: record, mounted: mounted, reason: mountErr}
	case input == nil:
		return WakeTrustRecord{}, errNoWakeTrustMount
	case input.Sequence != record.Sequence:
		return WakeTrustRecord{}, &wakeTrustRefusal{committed: record, mounted: mounted, reason: errors.New("wake trust record differs from the committed boundary")}
	}
	record.Private = input.Private
	return record, nil
}

func projectWakeConsumerName(project string) string { return WakeConsumerName(project) + "-project" }

func (c *Consumers) openProjectWake(ctx context.Context, info *jetstream.StreamInfo) (*projectWake, error) {
	if c.spec.WakeTrustFile == "" {
		return nil, nil
	}
	trust, err := wakeTrustFor(ctx, c.pool, c.spec.Project, c.spec.WakeTrustFile, info)
	c.waitingForWakeTrustMount = errors.Is(err, pgx.ErrNoRows) || errors.Is(err, errNoWakeTrustMount)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	var refused *wakeTrustRefusal
	if errors.As(err, &refused) && refused.mounted != nil {
		closed := refused.committed
		closed.Private = refused.mounted.Private
		if _, _, pointErr := c.openProjectWakeDurable(ctx, closed); pointErr != nil {
			err = errors.Join(err, fmt.Errorf("point the closed project wake durable at the mounted privacy: %w", pointErr))
		}
	}
	if err != nil {
		return nil, fmt.Errorf("validate and commit the project wake trust record: %w", err)
	}
	consumer, subject, err := c.openProjectWakeDurable(ctx, trust)
	if err != nil {
		return nil, err
	}
	name := projectWakeConsumerName(trust.Project)
	p := &projectWake{trust: trust, subject: subject, consumer: consumer,
		progress: &consumerProgress{name: name, opened: c.spec.Clock.Now()}}
	c.projectWake.Store(p)
	c.spec.Logger.Info("intake: project wake durable opened", "consumer", name, "stream_id", trust.StreamID, "boundary", trust.Sequence,
		"private", trust.Private)
	return p, nil
}

func (c *Consumers) openProjectWakeDurable(ctx context.Context, trust WakeTrustRecord) (jetstream.Consumer, string, error) {
	subject, err := listenerwire.ProjectWakeSubject(trust.Project, trust.Private)
	if err != nil {
		return nil, "", err
	}
	consumer, err := c.open(ctx, jetstream.ConsumerConfig{Durable: projectWakeConsumerName(trust.Project), FilterSubject: subject,
		AckPolicy: jetstream.AckExplicitPolicy, AckWait: c.spec.AckWait, DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
		OptStartSeq: trust.Sequence + 1})
	if err != nil {
		return nil, "", fmt.Errorf("open the project wake durable: %w", err)
	}
	return consumer, subject, nil
}

func projectWakeFilterMoved(project string, held, config jetstream.ConsumerConfig) bool {
	return config.Durable == projectWakeConsumerName(project) && held.FilterSubject != config.FilterSubject
}

const projectWakeDeleteBound = 10 * time.Second

func recreateProjectWake(ctx context.Context, js jetstream.JetStream, stream jetstream.Stream, pool store.TxPool, spec ConsumerSpec, remade *remadeFailures,
	held, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update wake_ack_floors set stream_seq = $3 where consumer = $1 and stream_id = $2 and stream_seq > $3`,
			config.Durable, consumernames.StreamIdentity(stream.CachedInfo()), int64(config.OptStartSeq-1))
		return err
	}); err != nil {
		return nil, fmt.Errorf("lower the stored floor of %s to its boundary before its subject moves: %w", config.Durable, err)
	}
	deleting, cancel := context.WithTimeout(ctx, projectWakeDeleteBound)
	err := stream.DeleteConsumer(deleting, config.Durable)
	cancel()
	if err != nil && fault.NATS(fault.NATSConsumerDelete, err).Class != fault.Gone {
		return nil, fmt.Errorf("delete %s (%s) to move it to subject family %s, which NATS does not answer when the daemon's NATS user lacks the grant: %w",
			config.Durable, consumerDeleteSubject(config.Durable), projectWakeFamily(config.FilterSubject), err)
	}
	spec.Logger.Warn("intake: the project wake durable's privacy changed, so it was deleted and is created again on the other subject from the first sequence after the boundary; each wake it already applied is dropped by its event identity",
		"consumer", config.Durable, "from_family", projectWakeFamily(held.FilterSubject), "to_family", projectWakeFamily(config.FilterSubject), "start", config.OptStartSeq)
	return createConsumer(ctx, js, stream, pool, spec, remade, config)
}

// An absent mount neither establishes nor revokes a boundary, and project wake intake waits for a mount to give the project's privacy.
func (c *Consumers) runProjectWake(ctx context.Context, handlers []Handler) error {
	if p := c.projectWake.Load(); p != nil {
		return c.consumeConsumer(ctx, p.consumer, p.progress, handlers)
	}
	c.spec.Logger.Info("intake: shared wake intake only; waiting to open the project wake durable")
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		project, err := c.retryProjectWake(ctx)
		if err != nil {
			c.spec.Logger.Error("intake: project wake intake refused", "error", err)
			continue
		}
		if project != nil {
			return c.consumeConsumer(ctx, project.consumer, project.progress, handlers)
		}
	}
}

func (c *Consumers) retryProjectWake(ctx context.Context) (*projectWake, error) {
	if c.waitingForWakeTrustMount {
		if _, err := os.Stat(c.spec.WakeTrustFile); errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		c.waitingForWakeTrustMount = false
	}
	work, cancel := context.WithTimeout(pg.Worker(ctx, pg.ClassSupervise), c.spec.AckWait)
	defer cancel()
	stream, err := c.js.Stream(work, notificationStream)
	if err != nil {
		return nil, err
	}
	return c.openProjectWake(work, stream.CachedInfo())
}

func projectWakeFamily(subject string) string {
	if strings.HasPrefix(subject, "private.") {
		return "private.*.notifications.legion.*.wake"
	}
	return "notifications.legion.*.wake"
}

func logProjectWake(ctx context.Context, logger *slog.Logger, level slog.Level, text, consumer, subject string, metadata *jetstream.MsgMetadata, err error) {
	var fields [6]slog.Attr
	fields[0], fields[1] = slog.String("consumer", consumer), slog.String("subject_family", projectWakeFamily(subject))
	attrs := fields[:2]
	if metadata != nil {
		attrs = append(attrs, slog.Uint64("stream_seq", metadata.Sequence.Stream),
			slog.Uint64("delivery_seq", metadata.Sequence.Consumer), slog.Uint64("deliveries", metadata.NumDelivered))
	}
	if err != nil {
		attrs = append(attrs, slog.Any("error", err))
	}
	logger.LogAttrs(ctx, level, text, attrs...)
}

func ownProjectWake(subject, project string) bool {
	if !strings.HasSuffix(subject, ".wake") || subject == legionWakeSubject ||
		(!strings.HasPrefix(subject, "notifications.legion.") && !strings.HasPrefix(subject, "private.")) {
		return false
	}
	want, err := listenerwire.ProjectWakeSubject(project, strings.HasPrefix(subject, "private."))
	return err == nil && subject == want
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
	return p.trust.StreamID, nil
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
	if p.trust.validate(c.spec.Project, info) != nil {
		return
	}
	name, id := p.progress.name, p.trust.StreamID
	consumer, err := c.consumerInfo(ctx, name)
	if err != nil {
		c.spec.Logger.Warn("intake: cannot read wake acknowledgement floor", "consumer", name, "error", err)
		return
	}
	floor, key := consumer.AckFloor.Stream, name+"/"+id
	if floor <= seen[key] || floor > info.State.LastSeq || floor >= math.MaxInt64 {
		return
	}
	switch names := c.names.(type) {
	case *durableNames:
		err = names.recordLastFloor(ctx, name, consumer.Name, consumer)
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
		return
	}
	seen[key] = floor
}
