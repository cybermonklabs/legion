package intake

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const WakeTrustPath = "/etc/legion-wake-trust/wake-trust.json"

type projectWake struct {
	trust    listenerwire.WakeTrustRecord
	subject  string
	created  time.Time
	consumer jetstream.Consumer
	progress *consumerProgress
}

func (p *projectWake) failureKey() record.WakeFailureKey {
	return record.WakeFailureKey{StreamID: p.trust.StreamID, Generation: p.trust.RecordGeneration}
}

func projectWakeConsumerName(project string) string { return WakeConsumerName(project) + "-project" }

func (c *Consumers) openProjectWake(ctx context.Context, info *jetstream.StreamInfo, startup bool) (*projectWake, error) {
	if c.spec.WakeTrustFile == "" {
		return nil, nil
	}
	if c.authorizedWakeTrust == nil {
		lookup, err := wakeTrustFor(ctx, c.pool, c.spec.Project, c.spec.WakeTrustFile, info, c.spec.Names != consumernames.ModeFresh, startup)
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
		c.authorizedWakeTrust = &lookup.record
	}
	trust := *c.authorizedWakeTrust
	if err := validateWakeTrust(trust, c.spec.Project, info); err != nil {
		return nil, err
	}
	subject, err := listenerwire.ProjectWakeSubject(trust.Project, trust.Private)
	if err != nil {
		return nil, err
	}
	name := projectWakeConsumerName(trust.Project)
	config := jetstream.ConsumerConfig{Durable: name, FilterSubject: subject,
		AckPolicy: jetstream.AckExplicitPolicy, AckWait: c.spec.AckWait, DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
		OptStartSeq: trust.Sequence + 1}
	if trust.RecordGeneration > 1 {
		config.Metadata = map[string]string{listenerwire.WakeRecordGenerationMetadata: strconv.FormatInt(trust.RecordGeneration, 10)}
	}
	consumer, err := c.open(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("open the project wake durable: %w", err)
	}
	p := &projectWake{trust: trust, subject: subject, created: info.Created, consumer: consumer,
		progress: &consumerProgress{name: name, opened: c.spec.Clock.Now()}}
	if err := readRemadeFailures(ctx, c.pool, trust.Project, name, trust.StreamID, c.remade); err != nil {
		return nil, err
	}
	c.projectWake.Store(p)
	c.spec.Logger.Info("intake: project wake durable opened", "consumer", name, "stream_id", trust.StreamID,
		"boundary", trust.Sequence, "record_generation", trust.RecordGeneration)
	return p, nil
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
	return c.openProjectWake(work, stream.CachedInfo(), false)
}

func logProjectWake(ctx context.Context, logger *slog.Logger, level slog.Level, text, consumer, subject string, metadata *jetstream.MsgMetadata, err error) {
	family := "notifications.legion.*.wake"
	if strings.HasPrefix(subject, "private.") {
		family = "private.*.notifications.legion.*.wake"
	}
	var fields [6]slog.Attr
	fields[0], fields[1] = slog.String("consumer", consumer), slog.String("subject_family", family)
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
	if err := validateWakeTrust(p.trust, c.spec.Project, info); err != nil {
		return "", err
	}
	if metadata.Sequence.Stream > info.State.LastSeq {
		return "", errors.New("project wake is beyond the current stream")
	}
	return p.trust.StreamID, nil
}
