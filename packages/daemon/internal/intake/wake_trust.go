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
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"golang.org/x/sync/errgroup"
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

type projectWakes [2]*projectWake

func (w *projectWakes) all() []*projectWake {
	if w == nil {
		return nil
	}
	return w[:]
}

func (w *projectWakes) reader(private bool) *projectWake {
	if w == nil {
		return nil
	}
	if private {
		return w[1]
	}
	return w[0]
}

func (w *projectWakes) of(progress *consumerProgress) *projectWake {
	if w == nil {
		return nil
	}
	for _, p := range w {
		if p.progress == progress {
			return p
		}
	}
	return nil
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

type wakeTrustLookup struct {
	record        WakeTrustRecord
	rejectedMount error
}

func wakeTrustFor(ctx context.Context, pool store.TxPool, project, file string, info *jetstream.StreamInfo) (wakeTrustLookup, error) {
	input, mountErr := readWakeTrustFile(file)
	if mountErr == nil && input != nil {
		mountErr = input.validate(project, info)
	}
	if mountErr != nil {
		input = nil
	}
	id := consumernames.StreamIdentity(info)
	var record WakeTrustRecord
	err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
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
		return record.validate(project, info)
	})
	if errors.Is(err, pgx.ErrNoRows) && mountErr != nil {
		return wakeTrustLookup{}, mountErr
	}
	if err != nil {
		return wakeTrustLookup{}, err
	}
	if input != nil && record != *input {
		mountErr = errors.New("wake trust record differs from the committed record")
	}
	return wakeTrustLookup{record: record, rejectedMount: mountErr}, nil
}

func (c *Consumers) openProjectWake(ctx context.Context, info *jetstream.StreamInfo) (*projectWakes, error) {
	if c.spec.WakeTrustFile == "" {
		return nil, nil
	}
	lookup, err := wakeTrustFor(ctx, c.pool, c.spec.Project, c.spec.WakeTrustFile, info)
	c.waitingForWakeTrustMount = errors.Is(err, pgx.ErrNoRows)
	if c.waitingForWakeTrustMount {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("validate and commit the project wake trust record: %w", err)
	}
	if lookup.rejectedMount != nil {
		c.spec.Logger.Error("intake: mounted project wake trust record refused; using the committed record", "error", lookup.rejectedMount)
	}
	trust := lookup.record
	var pair projectWakes
	for i, private := range []bool{false, true} {
		if pair[i], err = c.openWakeReader(ctx, trust, private); err != nil {
			return nil, err
		}
	}
	c.projectWake.Store(&pair)
	for _, p := range pair {
		c.spec.Logger.Info("intake: project wake durable opened", "consumer", p.progress.name, "stream_id", trust.StreamID, "boundary", trust.Sequence)
	}
	return &pair, nil
}

func (c *Consumers) openWakeReader(ctx context.Context, trust WakeTrustRecord, private bool) (*projectWake, error) {
	subject, err := listenerwire.ProjectWakeSubject(trust.Project, private)
	if err != nil {
		return nil, err
	}
	name := projectWakeName(trust.Project, private)
	consumer, err := openConsumer(ctx, c.js, c.stream, c.pool, c.spec, c.remade, jetstream.ConsumerConfig{Durable: name, FilterSubject: subject,
		AckPolicy: jetstream.AckExplicitPolicy, AckWait: c.spec.AckWait, DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
		OptStartSeq: trust.Sequence + 1})
	if err != nil {
		return nil, fmt.Errorf("open the project wake durable %s: %w", name, err)
	}
	progress := newConsumerProgress(name)
	progress.opened = c.spec.Clock.Now()
	return &projectWake{trust: trust, subject: subject, consumer: consumer, progress: progress}, nil
}

var errWakeReaderFilter = errors.New("the daemon never changes the filter of a project wake durable")

func checkWakeReader(project, name string, config jetstream.ConsumerConfig) error {
	subject, err := listenerwire.ProjectWakeSubject(project, name == projectWakeName(project, true))
	if err != nil {
		return err
	}
	if filters := filtersOf(config); len(filters) != 1 || filters[0] != subject {
		return fmt.Errorf("project wake durable %s reads %s on the server, not its own subject %s: %w",
			name, strings.Join(filters, " "), subject, errWakeReaderFilter)
	}
	return nil
}

type wakeReaderLookup struct {
	consumerNaming
	stream  jetstream.Stream
	project string
}

func (w wakeReaderLookup) again(ctx context.Context, physical string) (jetstream.Consumer, error) {
	consumer, err := w.stream.Consumer(ctx, physical)
	eventline.APIError("wakeReaderLookup.again", "CONSUMER.INFO", err)
	if err != nil {
		return nil, err
	}
	if err := checkWakeReader(w.project, physical, consumer.CachedInfo().Config); err != nil {
		return nil, err
	}
	return consumer, nil
}

func (c *Consumers) lookup(name string) consumerNaming {
	if isProjectWakeName(c.spec.Project, name) {
		return wakeReaderLookup{consumerNaming: c.names, stream: c.stream, project: c.spec.Project}
	}
	return c.names
}

func (c *Consumers) wakeReaderInfo(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	consumer, err := c.stream.Consumer(ctx, name)
	eventline.APIError("Consumers.wakeReaderInfo", "CONSUMER.INFO", err)
	if err != nil {
		return nil, err
	}
	if err := checkWakeReader(c.spec.Project, name, consumer.CachedInfo().Config); err != nil {
		return nil, err
	}
	return consumer.CachedInfo(), nil
}

func (c *Consumers) runProjectWake(ctx context.Context, handlers []Handler) error {
	pair := c.projectWake.Load()
	if pair == nil {
		c.spec.Logger.Info("intake: shared wake intake only; waiting to open the project wake durable")
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for pair == nil {
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
			}
			var err error
			if pair, err = c.retryProjectWake(ctx); err != nil {
				c.spec.Logger.Error("intake: project wake intake refused", "error", err)
			}
		}
	}
	group, ctx := errgroup.WithContext(ctx)
	for _, p := range pair {
		group.Go(func() error {
			return c.consumeConsumer(ctx, intakeLane{consumer: p.consumer, progress: p.progress}, handlers)
		})
	}
	return group.Wait()
}

const projectWakeRetryBound = 30 * time.Second

func (c *Consumers) retryProjectWake(ctx context.Context) (*projectWakes, error) {
	if c.waitingForWakeTrustMount {
		if _, err := os.Stat(c.spec.WakeTrustFile); errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		c.waitingForWakeTrustMount = false
	}
	work, cancel := context.WithTimeout(pg.Worker(ctx, pg.ClassSupervise), projectWakeRetryBound)
	defer cancel()
	stream, err := readNotificationStream(work, c.js)
	if err != nil {
		return nil, err
	}
	return c.openProjectWake(work, stream.CachedInfo())
}

func wakeSubjectFamily(subject string) string {
	prefix, plain := "", subject
	if rest, private := strings.CutPrefix(subject, "private."); private {
		_, plain, _ = strings.Cut(rest, ".")
		prefix = "private.*."
	}
	if strings.HasPrefix(plain, "notifications.legion.") && strings.HasSuffix(plain, ".wake") && strings.Count(plain, ".") == 3 {
		return prefix + "notifications.legion.*.wake"
	}
	return prefix + eventline.SubjectFamily(plain)
}

func logProjectWake(ctx context.Context, logger *slog.Logger, level slog.Level, text, consumer, subject string, metadata *jetstream.MsgMetadata, err error) {
	var fields [6]slog.Attr
	fields[0], fields[1] = slog.String("consumer", consumer), slog.String("subject_family", wakeSubjectFamily(subject))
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
	stream, err := readNotificationStream(ctx, c.js)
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
	pair := c.projectWake.Load()
	if pair == nil {
		return
	}
	stream, err := readNotificationStream(ctx, c.js)
	if err != nil {
		c.spec.Logger.Warn("intake: cannot read stream for the project wake acknowledgement floor", "error", err)
		return
	}
	info := stream.CachedInfo()
	for _, p := range pair {
		if p.trust.validate(c.spec.Project, info) != nil {
			return
		}
		c.saveWakeFloor(ctx, p, info, seen)
	}
}

func (c *Consumers) saveWakeFloor(ctx context.Context, p *projectWake, info *jetstream.StreamInfo, seen map[string]uint64) {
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
	err = store.Transact(ctx, c.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into wake_ack_floors (consumer, stream_id, stream_seq) values ($1, $2, $3)
			on conflict (consumer, stream_id) do update set stream_seq = greatest(wake_ack_floors.stream_seq, excluded.stream_seq)`,
			name, id, int64(floor))
		return err
	})
	if err != nil {
		c.spec.Logger.Warn("intake: cannot save wake acknowledgement floor", "consumer", name, "error", err)
		return
	}
	seen[key] = floor
}
