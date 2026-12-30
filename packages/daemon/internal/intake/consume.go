package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/consumernames/pgstore"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsversion"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const notificationStream = "ENVOY_NOTIFICATIONS"

const (
	defaultAckWait  = 30 * time.Second
	defaultNakDelay = 30 * time.Second

	defaultHandlerLimit = 10 * time.Minute

	consumerFetchBatch = 1
)

const boundedReadsPerFact = 2

const HandlerLimitCeiling = time.Hour

const WindowsPerLimit = boundedReadsPerFact + 1

func HandlerLimitFor(ackWait time.Duration) (limit time.Duration, derived bool) {
	bound := WindowsPerLimit * ackWait
	return max(bound, defaultHandlerLimit), bound > defaultHandlerLimit
}

type ConsumerSpec struct {
	Project       string
	WakeTrustFile string

	RankWatch func(key string, blockers []string) bool

	AckWait time.Duration

	NakDelay    time.Duration
	NakDelayCap time.Duration

	GiveUpDeliveries int
	GiveUpAfter      time.Duration

	RetentionMargin time.Duration

	WakeOutbox func(issue string, kind record.OutboxKind)

	DispatchGivenUp func(issue string)

	DispatchGap  func()
	HandoffIssue func(context.Context, IssueHint, func(error)) bool
	OutsideIssue func(string) bool

	HandlerLimit time.Duration
	Logger       *slog.Logger

	Clock Clock

	PrepareRepository func(ctx context.Context, issue DispatchIssue) (DispatchIssue, error)

	PrepareArtifact func(ctx context.Context, artifact DispatchArtifact) (DispatchArtifact, error)

	ReadDispatchEvent func(ctx context.Context, key string, id int64) (json.RawMessage, bool, error)

	ReadDispatchProjectEvent func(ctx context.Context, project string, id int64) (json.RawMessage, bool, error)

	Names   consumernames.Mode
	Scoped  bool
	Connect func(ctx context.Context, name string) (*nats.Conn, error)
}

type RetryLater struct {
	After   time.Duration
	Waiting bool
	Err     error
}

func (r *RetryLater) Error() string { return r.Err.Error() }
func (r *RetryLater) Unwrap() error { return r.Err }

type Consumers struct {
	spec   ConsumerSpec
	pool   store.TxPool
	js     jetstream.JetStream
	stream jetstream.Stream
	lanes  []intakeLane
	names  consumerNaming

	projectWake              atomic.Pointer[projectWakes]
	waitingForWakeTrustMount bool

	maxAge      time.Duration
	created     time.Time
	remade      *remadeFailures
	sweepEvery  time.Duration
	scopedReads scopedReads

	mu             sync.Mutex
	dispatchTopics []string
	dispatchGen    atomic.Uint64
	positionMu     sync.Mutex
	coverage       dispatchCoverage
}

type intakeLane struct {
	consumer jetstream.Consumer
	progress *consumerProgress
	dispatch bool
	started  *ownReading
}

type consumerNaming interface {
	open(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error)
	info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error)
	again(ctx context.Context, physical string) (jetstream.Consumer, error)
	watch(ctx context.Context) error
	close()
}

type Pool interface {
	store.TxPool
	pgstore.Querier
}

func OpenConsumers(ctx context.Context, js jetstream.JetStream, pool store.TxPool, spec ConsumerSpec) (*Consumers, error) {
	if pool == nil {
		return nil, errors.New("intake consumers need the Postgres pool facts are applied on")
	}
	if spec.ReadDispatchEvent == nil {
		return nil, errors.New("intake consumers need ConsumerSpec.ReadDispatchEvent, the reader issue events are read back by before they apply")
	}
	if spec.ReadDispatchProjectEvent == nil {
		return nil, errors.New("intake consumers need ConsumerSpec.ReadDispatchProjectEvent, the reader project updates are read back by before they apply")
	}
	spec, err := normalizedSpec(spec)
	if err != nil {
		return nil, err
	}
	remade := &remadeFailures{}
	stream, names, err := openConsumerNaming(ctx, js, pool, spec, remade, dispatchConsumerName(spec.Project))
	if err != nil {
		return nil, err
	}
	consumers := &Consumers{spec: spec, pool: pool, js: js, stream: stream, maxAge: stream.CachedInfo().Config.MaxAge,
		created: stream.CachedInfo().Created, remade: remade, sweepEvery: failureSweepEvery, names: names}
	opened := false
	defer func() {
		if !opened {
			consumers.Close()
		}
	}()

	dispatch := dispatchConsumerConfig(spec, nil)
	consumers.dispatchTopics = dispatch.FilterSubjects
	if spec.Scoped {
		if err := consumers.openScoped(ctx); err != nil {
			return nil, err
		}
	} else {
		for i, config := range []jetstream.ConsumerConfig{dispatch, {
			Durable: WakeConsumerName(spec.Project), FilterSubject: legionWakeSubject,
			AckPolicy: jetstream.AckExplicitPolicy, AckWait: spec.AckWait,
		}, {
			Durable: keptConsumerName(spec.Project), FilterSubject: keptNoticeFilter(spec.Project),
			AckPolicy: jetstream.AckExplicitPolicy, AckWait: spec.AckWait,
		}} {
			if err := consumers.openLane(ctx, config, i == 0); err != nil {
				return nil, err
			}
		}
	}
	now := spec.Clock.Now()
	for i := range consumers.lanes {
		consumers.lanes[i].progress.opened = now
	}
	if _, err := consumers.openProjectWake(ctx, stream.CachedInfo()); err != nil {
		spec.Logger.Error("intake: project wake intake refused", "error", err)
	}
	deletePreviousConsumers(ctx, stream, spec)
	opened = true
	return consumers, nil
}

func (c *Consumers) openLane(ctx context.Context, config jetstream.ConsumerConfig, dispatch bool) error {
	consumer, err := c.open(ctx, config)
	if err != nil {
		return fmt.Errorf("open the %s durable consumer: %w", config.Durable, err)
	}
	c.lanes = append(c.lanes, intakeLane{
		consumer: consumer, progress: newConsumerProgress(config.Durable), dispatch: dispatch,
	})
	return nil
}

func (c *Consumers) openScoped(ctx context.Context) error {
	rows, err := natsgrant.DaemonConsumers(c.spec.Project)
	if err != nil {
		return err
	}
	for _, split := range []bool{true, false} {
		for _, row := range rows {
			if !row.Intake || row.Name == githubConsumerName(c.spec.Project) || (row.StartsAfter != "") != split {
				continue
			}
			config := jetstream.ConsumerConfig{Durable: row.Name, FilterSubject: row.Filter,
				AckPolicy: jetstream.AckExplicitPolicy, AckWait: c.spec.AckWait}
			if split {
				before := rows[slices.IndexFunc(rows, func(other natsgrant.DaemonConsumer) bool { return other.Name == row.StartsAfter })]
				if err := c.seedScopedLane(ctx, &config, before); err != nil {
					return err
				}
			}
			if err := c.openLane(ctx, config, row.Dispatch); err != nil {
				return err
			}
			if row.MoveFailures {
				if err := c.moveRankFailures(ctx, row); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (c *Consumers) seedScopedLane(ctx context.Context, config *jetstream.ConsumerConfig, predecessor natsgrant.DaemonConsumer) error {
	_, err := c.infoAtOpen(ctx, config.Durable)
	switch {
	case err == nil, errors.Is(err, errSelectedConsumerMissing):
		return nil
	case errors.Is(err, errNoConsumerSelection), errors.Is(err, jetstream.ErrConsumerNotFound):
	default:
		return fmt.Errorf("read %s before seeding its cursor: %w", config.Durable, err)
	}
	before, err := c.infoAtOpen(ctx, predecessor.Name)
	switch {
	case err == nil:
		start := before.AckFloor.Stream + 1
		if predecessor.Dispatch && before.Config.FilterSubject == predecessor.Filter {
			start = 1
		}
		config.DeliverPolicy, config.OptStartSeq = jetstream.DeliverByStartSequencePolicy, start
	case errors.Is(err, errSelectedConsumerMissing):
		config.DeliverPolicy, config.OptStartSeq = jetstream.DeliverByStartSequencePolicy, 1
	case errors.Is(err, errNoConsumerSelection), errors.Is(err, jetstream.ErrConsumerNotFound):
	default:
		return fmt.Errorf("read %s before opening %s: %w", predecessor.Name, config.Durable, err)
	}
	return nil
}

func (c *Consumers) infoAtOpen(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	if c.spec.Names != consumernames.ModeFixed {
		return c.names.info(ctx, name)
	}
	return readEachTry(ctx, c.spec.Clock, func(ctx context.Context) (*jetstream.ConsumerInfo, error) { return c.names.info(ctx, name) })
}

func (c *Consumers) moveRankFailures(ctx context.Context, row natsgrant.DaemonConsumer) error {
	pattern := "^" + strings.ReplaceAll(regexp.QuoteMeta(row.Filter), `\*`, `[^.]+`) + "$"
	if err := store.Transact(ctx, c.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().MoveOpenIntakeFailures(ctx, tx, c.spec.Project, row.StartsAfter, row.Name, pattern, c.created)
	}); err != nil {
		return err
	}
	return readRemadeFailures(ctx, c.pool, c.spec.Project, row.Name, c.remade)
}

func (c *Consumers) replaceLane(name string, consumer jetstream.Consumer) {
	for i := range c.lanes {
		if c.lanes[i].progress.name == name {
			c.lanes[i].consumer = consumer
			return
		}
	}
}

func openConsumerNaming(ctx context.Context, js jetstream.JetStream, pool store.TxPool, spec ConsumerSpec, remade *remadeFailures, logical string) (jetstream.Stream, consumerNaming, error) {
	if err := natsversion.ConnectedRefusal(ctx, js.Conn()); err != nil {
		return nil, nil, fmt.Errorf("open the intake consumers: %w", err)
	}
	if spec.Names == consumernames.ModeFixed {
		if err := refuseConvertedStore(ctx, pool, spec.Project); err != nil {
			return nil, nil, err
		}
	}
	stream, err := readEachTry(ctx, spec.Clock, func(ctx context.Context) (jetstream.Stream, error) { return readNotificationStream(ctx, js) })
	if err != nil {
		return nil, nil, fmt.Errorf("open %s: %w", notificationStream, err)
	}
	if spec.Names == consumernames.ModeFixed {
		return stream, newFixedNaming(js, stream, pool, spec, remade), nil
	}
	records, ok := pool.(Pool)
	if !ok {
		return nil, nil, errors.New("intake consumers on fresh names need a pool that also reads one row outside a transaction (Pool), where their selection records are read and written: the daemon's guarded pool (store.Pool) is one")
	}
	names, err := newDurableNames(js, records, spec, remade)
	if err != nil {
		return nil, nil, err
	}
	if err := names.requireStreamID(ctx, logical); err != nil {
		names.close()
		return nil, nil, err
	}
	return stream, names, nil
}

func readNotificationStream(ctx context.Context, js jetstream.JetStream) (jetstream.Stream, error) {
	stream, err := js.Stream(ctx, notificationStream)
	eventline.APIError("readNotificationStream", "STREAM.INFO", err)
	return stream, err
}

func readDeletedSequences(ctx context.Context, stream jetstream.Stream) (jetstream.StreamState, error) {
	info, err := stream.Info(ctx, jetstream.WithDeletedDetails(true))
	eventline.APIError("readDeletedSequences", "STREAM.INFO", err)
	if err != nil {
		return jetstream.StreamState{}, err
	}
	return info.State, nil
}

func (c *Consumers) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopDispatch()
	if c.names != nil {
		c.names.close()
	}
}

func (c *Consumers) open(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	return c.names.open(ctx, config)
}

func (c *Consumers) consumerInfo(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	if isProjectWakeName(c.spec.Project, name) {
		return c.wakeReaderInfo(ctx, name)
	}
	info, err := c.names.info(ctx, name)
	if errors.Is(err, errNoConsumerSelection) {
		c.spec.Logger.Error(nameNotSettledLine, "consumer", name, "physical", "", "op", string(consumernames.OperationSelect), "error", err.Error())
	}
	return info, err
}

const previousConsumerDeleteBound = 2 * time.Second

func deletePreviousConsumers(ctx context.Context, stream jetstream.Stream, spec ConsumerSpec) {
	for _, name := range previousConsumerNames(spec.Project) {
		if spec.Scoped && name == githubConsumerName(spec.Project) {
			continue
		}
		deleting, cancel := context.WithTimeout(ctx, previousConsumerDeleteBound)
		err := stream.DeleteConsumer(deleting, name)
		eventline.APIError("deletePreviousConsumers", "CONSUMER.DELETE", err)
		cancel()
		failure := fault.NATS(fault.NATSConsumerDelete, err)
		switch {
		case err == nil:
			spec.Logger.Info("intake: an earlier release's durable consumer is deleted", "consumer", name)
		case failure.Class == fault.Gone:
		case errors.Is(ctx.Err(), context.Canceled):
			return
		case failure.RecognizedTransient():
			spec.Logger.Warn("intake: an earlier release's durable consumer's delete was not answered in time, and the daemon starts: NATS does not answer a delete the daemon's NATS user lacks the grant for, and a NATS that is only slow may still delete the consumer; the next start sends the delete again",
				"consumer", name, "subject", consumerDeleteSubject(name), "bound", previousConsumerDeleteBound, "error", err)
		default:
			spec.Logger.Warn("intake: an earlier release's durable consumer could not be deleted, and the daemon starts; the next start sends the delete again",
				"consumer", name, "subject", consumerDeleteSubject(name), "error", err)
		}
	}
}

func consumerDeleteSubject(name string) string {
	return "$JS.API.CONSUMER.DELETE." + notificationStream + "." + name
}

func dispatchConsumerConfig(spec ConsumerSpec, projects []string) jetstream.ConsumerConfig {
	keys := append(slices.Clone(projects), spec.Project)
	slices.Sort(keys)
	filters := []string{"notifications.dispatch.issue.>"}
	for _, project := range slices.Compact(keys) {
		for _, eventType := range projectRankEventTypes {
			filters = append(filters, projectEventSubject(project, eventType))
		}
	}
	return jetstream.ConsumerConfig{
		Durable:        dispatchConsumerName(spec.Project),
		FilterSubjects: filters,
		AckPolicy:      jetstream.AckExplicitPolicy,
		AckWait:        spec.AckWait,
	}
}

func (c *Consumers) SetRankProjects(ctx context.Context, projects []string) error {
	for _, project := range projects {
		if !claim.IsProjectKey(project) {
			return fmt.Errorf("Dispatch intake cannot hear project key %q", project)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	config := dispatchConsumerConfig(c.spec, projects)
	if c.spec.Scoped {
		c.dispatchTopics = config.FilterSubjects
		return nil
	}
	c.dispatchGen.Add(1)
	defer c.dispatchGen.Add(1)
	dispatch, err := c.open(ctx, config)
	if err != nil {
		return fmt.Errorf("update the Dispatch durable consumer's rank projects: %w", err)
	}
	c.dispatchTopics = config.FilterSubjects
	c.replaceLane(config.Durable, dispatch)
	return nil
}

func (c *Consumers) Records() Records {
	return Records{Pool: c.pool, Spec: c.spec, projectWake: c.projectWake.Load, js: c.js}
}

const jetStreamTry = 5 * time.Second

func tryOnce[T any](ctx context.Context, clk Clock, call func(context.Context) (T, error)) (T, bool, error) {
	_, ends := ctx.Deadline()
	try, cancel := clk.WithTimeout(ctx, jetStreamTry)
	defer cancel()
	value, err := call(try)
	return value, ends && err != nil && try.Err() != nil && ctx.Err() == nil, err
}

func readEachTry[T any](ctx context.Context, clk Clock, call func(context.Context) (T, error)) (T, error) {
	for {
		value, unanswered, err := tryOnce(ctx, clk, call)
		if !unanswered {
			return value, err
		}
	}
}

func writeEachTry(ctx context.Context, clk Clock, stream jetstream.Stream, config jetstream.ConsumerConfig, write func(context.Context) (jetstream.Consumer, error)) (jetstream.Consumer, error) {
	for {
		consumer, unanswered, err := tryOnce(ctx, clk, write)
		if !unanswered {
			return consumer, err
		}
		stored, err := readEachTry(ctx, clk, func(ctx context.Context) (jetstream.Consumer, error) { return stream.Consumer(ctx, config.Durable) })
		eventline.APIError("writeEachTry", "CONSUMER.INFO", err)
		switch {
		case fault.NATS(fault.NATSConsumerGet, err).Class == fault.Gone:
		case err != nil:
			return nil, eventline.Written(err)
		case consumerHolds(stored.CachedInfo().Config, config):
			return stored, nil
		}
	}
}

func consumerHolds(stored, written jetstream.ConsumerConfig) bool {
	return stored.Durable == written.Durable && stored.FilterSubject == written.FilterSubject &&
		slices.Equal(filtersOf(stored), filtersOf(written)) &&
		stored.AckPolicy == written.AckPolicy && stored.AckWait == written.AckWait &&
		stored.DeliverPolicy == written.DeliverPolicy && stored.OptStartSeq == written.OptStartSeq &&
		sameTime(stored.OptStartTime, written.OptStartTime)
}

func filtersOf(config jetstream.ConsumerConfig) []string {
	filters := slices.Clone(config.FilterSubjects)
	if config.FilterSubject != "" {
		filters = append(filters, config.FilterSubject)
	}
	slices.Sort(filters)
	return slices.Compact(filters)
}

func sameTime(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}

func openConsumer(ctx context.Context, js jetstream.JetStream, stream jetstream.Stream, pool store.TxPool, spec ConsumerSpec, remade *remadeFailures, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	existing, err := readEachTry(ctx, spec.Clock, func(ctx context.Context) (jetstream.Consumer, error) { return stream.Consumer(ctx, config.Durable) })
	eventline.APIError("openConsumer", "CONSUMER.INFO", err)
	if fault.NATS(fault.NATSConsumerGet, err).Class == fault.Gone {
		return createConsumer(ctx, js, stream, pool, spec, remade, config)
	}
	if err != nil {
		return nil, err
	}
	if isProjectWakeName(spec.Project, config.Durable) {
		if err := checkWakeReader(spec.Project, config.Durable, existing.CachedInfo().Config); err != nil {
			return nil, err
		}
		return existing, nil
	}
	created := existing.CachedInfo().Config
	config.DeliverPolicy, config.OptStartSeq, config.OptStartTime = created.DeliverPolicy, created.OptStartSeq, created.OptStartTime
	consumer, err := writeEachTry(ctx, spec.Clock, stream, config, func(ctx context.Context) (jetstream.Consumer, error) { return stream.UpdateConsumer(ctx, config) })
	eventline.APIError("openConsumer", "CONSUMER.CREATE", err)
	return consumer, err
}

func createConsumer(ctx context.Context, js jetstream.JetStream, stream jetstream.Stream, pool store.TxPool, spec ConsumerSpec, remade *remadeFailures, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	logger := spec.Logger
	if spec.WakeTrustFile != "" && isProjectWakeName(spec.Project, config.Durable) {
		current, err := readEachTry(ctx, spec.Clock, func(ctx context.Context) (jetstream.Stream, error) { return readNotificationStream(ctx, js) })
		if err != nil {
			return nil, err
		}
		floor, err := wakeFloor(ctx, pool, current.CachedInfo(), config.Durable)
		if err != nil {
			return nil, err
		}
		if floor > 0 {
			config.OptStartSeq = max(floor+1, config.OptStartSeq)
			config.DeliverPolicy = jetstream.DeliverByStartSequencePolicy
		}
	}
	if isProjectWakeName(spec.Project, config.Durable) && config.OptStartSeq > 0 {
		if err := readRemadeFailures(ctx, pool, spec.Project, config.Durable, remade); err != nil {
			return nil, err
		}
		consumer, err := writeEachTry(ctx, spec.Clock, stream, config, func(ctx context.Context) (jetstream.Consumer, error) { return stream.CreateConsumer(ctx, config) })
		eventline.APIError("createConsumer", "CONSUMER.CREATE", err)
		return consumer, err
	}
	start, stored, err := storedStreamTime(ctx, pool, config.Durable)
	if err != nil {
		return nil, err
	}
	if !stored {
		if config.OptStartSeq == 0 {
			config.DeliverPolicy = jetstream.DeliverNewPolicy
		}
		consumer, err := writeEachTry(ctx, spec.Clock, stream, config, func(ctx context.Context) (jetstream.Consumer, error) { return stream.CreateConsumer(ctx, config) })
		eventline.APIError("createConsumer", "CONSUMER.CREATE", err)
		if err == nil && config.DeliverPolicy == jetstream.DeliverNewPolicy {
			spec.toldOfGap(config.Durable)
		}
		return consumer, err
	}
	if err := readRemadeFailures(ctx, pool, spec.Project, config.Durable, remade); err != nil {
		return nil, err
	}
	fresh, err := readEachTry(ctx, spec.Clock, func(ctx context.Context) (jetstream.Stream, error) { return readNotificationStream(ctx, js) })
	if err != nil {
		return nil, fmt.Errorf("read %s info: %w", notificationStream, err)
	}
	info := fresh.CachedInfo()
	first := info.State.FirstTime
	gap := start.Before(first.Truncate(time.Microsecond))
	config.DeliverPolicy, config.OptStartTime, config.OptStartSeq = jetstream.DeliverByStartTimePolicy, &start, 0
	consumer, err := writeEachTry(ctx, spec.Clock, stream, config, func(ctx context.Context) (jetstream.Consumer, error) { return stream.CreateConsumer(ctx, config) })
	eventline.APIError("createConsumer", "CONSUMER.CREATE", err)
	if err != nil {
		return nil, err
	}
	logger.Info("intake: a missing durable consumer is created at the last message it applied",
		"consumer", config.Durable, "start", start.UTC().Format(time.RFC3339Nano))
	if gap {
		logger.Warn("intake: a missing durable consumer's last applied message is older than the stream's first message; events published between may have been missed: the daemon applied none of them, and nothing replays them, so an issue one of them would have moved waits for its next event",
			"consumer", config.Durable, "start", start.UTC().Format(time.RFC3339Nano), "stream_first", first.UTC().Format(time.RFC3339Nano))
		spec.toldOfGap(config.Durable)
	}
	return consumer, nil
}

func (spec ConsumerSpec) toldOfGap(durable string) {
	if spec.HandoffIssue == nil && spec.DispatchGap != nil && durable == dispatchConsumerName(spec.Project) {
		spec.DispatchGap()
	}
}

// DispatchTarget reports the last stored sequence on the Dispatch consumer filters.
// Shared intake uses the stream's last sequence if it cannot confirm the filtered target.
func (c *Consumers) DispatchTarget(ctx context.Context) (int64, error) {
	if !c.spec.Scoped {
		return c.sharedDispatchTarget(ctx)
	}
	var group errgroup.Group
	lasts := make([]uint64, len(c.lanes))
	for i := range c.lanes {
		lane := &c.lanes[i]
		if !lane.dispatch {
			continue
		}
		group.Go(func() error {
			info, err := c.consumerInfo(ctx, lane.progress.name)
			if err != nil {
				return fmt.Errorf("read the Dispatch consumer %s: %w", lane.progress.name, err)
			}
			last, err := c.scopedReads.lastStored(ctx, c.js, info)
			if err != nil {
				return fmt.Errorf("read the last message on the Dispatch consumer %s's filter: %w", lane.progress.name, err)
			}
			lasts[i] = last
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return 0, err
	}
	var target uint64
	for _, last := range lasts {
		target = max(target, last)
	}
	return int64(target), nil
}

func (c *Consumers) sharedDispatchTarget(ctx context.Context) (int64, error) {
	name := dispatchConsumerName(c.spec.Project)
	generation := c.dispatchGen.Load()
	read, cancel := c.spec.Clock.WithTimeout(ctx, dispatchTargetBound)
	last, err := c.lastStoredFor(read, name)
	if err == nil {
		err = read.Err()
	}
	cancel()
	if ctx.Err() != nil {
		return 0, fmt.Errorf("read the last message for %s: %w", name, ctx.Err())
	}
	if err == nil {
		if c.dispatchFiltersStable(generation) {
			return int64(last), nil
		}
		err = errDispatchFiltersChanged
	}
	detail := ""
	if errors.Is(err, context.DeadlineExceeded) {
		detail = ". The read's bound passed before NATS answered"
	}
	c.spec.Logger.Warn("intake: the last stored message for the Dispatch consumer could not be read, so a reconcile waits for the stream's last message, which can hold the roots longer"+detail,
		"consumer", name, "error", err)
	stream, err := readNotificationStream(ctx, c.js)
	if err != nil {
		return 0, fmt.Errorf("read notification stream info: %w", err)
	}
	return int64(stream.CachedInfo().State.LastSeq), nil
}

func (c *Consumers) lastStoredFor(ctx context.Context, name string) (uint64, error) {
	info, err := c.consumerInfo(ctx, name)
	if err != nil {
		return 0, fmt.Errorf("read consumer info: %w", err)
	}
	last, err := c.readSharedDispatchLast(ctx, name, info, 0)
	if err != nil {
		return 0, err
	}
	if info.NumPending > 0 && last <= info.Delivered.Stream || info.NumAckPending > 0 && last <= info.AckFloor.Stream {
		return 0, fmt.Errorf("the last message read is %d, although %d wait for delivery after %d and %d for their acknowledgement after %d",
			last, info.NumPending, info.Delivered.Stream, info.NumAckPending, info.AckFloor.Stream)
	}
	return last, nil
}

var errDispatchFiltersChanged = errors.New("the Dispatch consumer's rank filters changed during the read")

func (c *Consumers) dispatchFiltersStable(generation uint64) bool {
	return generation%2 == 0 && generation == c.dispatchGen.Load()
}

// ReconcileDispatch reads the target and position used by repository recovery.
func (c *Consumers) ReconcileDispatch(ctx context.Context) (int64, DispatchConsumerPosition, error) {
	generation := c.dispatchGen.Load()
	target, err := c.DispatchTarget(ctx)
	if err != nil {
		return 0, DispatchConsumerPosition{}, fmt.Errorf("read notification stream target: %w", err)
	}
	position, err := c.ReconcilePosition(ctx, target)
	if err != nil {
		return 0, DispatchConsumerPosition{}, fmt.Errorf("read Dispatch consumer position: %w", err)
	}
	if !c.spec.Scoped && !c.dispatchFiltersStable(generation) {
		return 0, DispatchConsumerPosition{}, errDispatchFiltersChanged
	}
	return target, position, nil
}

// DispatchPosition reports the consumer position and any coverage proved through the requested target.
func (c *Consumers) DispatchPosition(ctx context.Context, target int64) (DispatchConsumerPosition, error) {
	return c.dispatchPosition(ctx, target, false)
}

func (c *Consumers) ReconcilePosition(ctx context.Context, target int64) (DispatchConsumerPosition, error) {
	return c.dispatchPosition(ctx, target, true)
}

func (c *Consumers) dispatchPosition(ctx context.Context, target int64, reconcile bool) (DispatchConsumerPosition, error) {
	if !c.spec.Scoped {
		return c.sharedDispatchPosition(ctx, target)
	}
	return c.scopedDispatchPosition(ctx, reconcile)
}

type dispatchCoverage struct {
	generation uint64
	name       string
	created    time.Time
	filters    []string
	cut        int64
	latest     uint64
	retryAt    time.Time
}

const dispatchCoverageRetry = 10 * time.Second

func (c *Consumers) sharedDispatchPosition(ctx context.Context, target int64) (DispatchConsumerPosition, error) {
	c.positionMu.Lock()
	defer c.positionMu.Unlock()

	generation := c.dispatchGen.Load()
	if !c.dispatchFiltersStable(generation) {
		return DispatchConsumerPosition{}, errDispatchFiltersChanged
	}
	name := dispatchConsumerName(c.spec.Project)
	info, err := c.consumerInfo(ctx, name)
	if err != nil {
		return DispatchConsumerPosition{}, fmt.Errorf("read Dispatch consumer %s info: %w", name, err)
	}
	position := DispatchConsumerPosition{AckFloorStream: int64(info.AckFloor.Stream)}
	if info.NumAckPending == 0 {
		position.CoveredThrough = int64(info.Delivered.Stream)
	}
	if !position.Reached(target) && info.NumPending == 0 && info.NumAckPending == 0 {
		known := max(position.AckFloorStream, position.CoveredThrough)
		if c.dispatchCovers(ctx, name, info, generation, target, known) {
			position.CoveredThrough = target
		}
	}
	if !c.dispatchFiltersStable(generation) {
		return DispatchConsumerPosition{}, errDispatchFiltersChanged
	}
	if ctx.Err() != nil {
		return DispatchConsumerPosition{}, ctx.Err()
	}
	return position, nil
}

func (c *Consumers) dispatchCovers(ctx context.Context, name string, info *jetstream.ConsumerInfo, generation uint64, target, known int64) bool {
	filters := consumerFilters(info)
	if len(filters) == 0 {
		return false
	}
	coverage := &c.coverage
	if coverage.generation != generation || coverage.name != info.Name ||
		!coverage.created.Equal(info.Created) || !slices.Equal(coverage.filters, filters) {
		*coverage = dispatchCoverage{generation: generation, name: info.Name, created: info.Created, filters: filters}
	}
	if target <= coverage.cut && coverage.latest <= uint64(known) {
		return true
	}
	if ctx.Err() != nil || c.spec.Clock.Now().Before(coverage.retryAt) {
		return false
	}
	cut, latest, err := c.readDispatchCoverage(ctx, name, info, target)
	if err != nil {
		if ctx.Err() == nil {
			coverage.retryAt = c.spec.Clock.Now().Add(dispatchCoverageRetry)
			c.spec.Logger.Warn("read Dispatch stream coverage for a quiet consumer",
				"consumer", info.Name, "target", target, "error", err)
		}
		return false
	}
	if cut < target {
		return false
	}
	coverage.cut, coverage.latest = cut, latest
	if latest > uint64(known) {
		coverage.retryAt = c.spec.Clock.Now().Add(dispatchCoverageRetry)
		return false
	}
	coverage.retryAt = time.Time{}
	return true
}

func (c *Consumers) readDispatchCoverage(ctx context.Context, name string, info *jetstream.ConsumerInfo, target int64) (int64, uint64, error) {
	read, cancel := c.spec.Clock.WithTimeout(ctx, consumerOldestBound)
	defer cancel()
	snapshot, err := c.sharedDispatchStream(read)
	if err != nil {
		return 0, 0, err
	}
	cut := int64(snapshot.State.LastSeq)
	if cut < target {
		return cut, 0, nil
	}
	latest, err := c.readSharedDispatchLast(read, name, info, cut)
	return cut, latest, err
}

func (c *Consumers) sharedDispatchStream(ctx context.Context) (*jetstream.StreamInfo, error) {
	stream, err := readNotificationStream(ctx, c.js)
	if err != nil {
		return nil, fmt.Errorf("read notification stream info: %w", err)
	}
	info := stream.CachedInfo()
	if !info.Created.Equal(c.created) {
		return nil, errors.New("the notification stream changed since intake opened")
	}
	return info, nil
}

func (c *Consumers) readSharedDispatchLast(ctx context.Context, name string, consumer *jetstream.ConsumerInfo, cut int64) (uint64, error) {
	last, err := c.scopedReads.lastStoredOnFilters(ctx, c.js, consumer, true)
	if err != nil {
		return 0, err
	}
	after, err := c.sharedDispatchStream(ctx)
	if err != nil {
		return 0, err
	}
	if int64(after.State.LastSeq) < cut {
		return 0, errors.New("the notification stream moved backward during the read")
	}
	current, err := c.consumerInfo(ctx, name)
	if err != nil {
		return 0, fmt.Errorf("confirm Dispatch consumer %s info: %w", name, err)
	}
	if current.Name != consumer.Name || !current.Created.Equal(consumer.Created) ||
		!slices.Equal(consumerFilters(current), consumerFilters(consumer)) {
		return 0, errors.New("the Dispatch consumer changed during the leader read")
	}
	return last, ctx.Err()
}

func (c *Consumers) scopedDispatchPosition(ctx context.Context, reconcile bool) (DispatchConsumerPosition, error) {
	var group errgroup.Group
	var mu sync.Mutex
	var idleFloor, busyFloor int64
	var hasIdle, hasBusy bool
	for i := range c.lanes {
		lane := &c.lanes[i]
		if !lane.dispatch {
			continue
		}
		group.Go(func() error {
			position, err := c.dispatchLanePosition(ctx, lane.progress.name, reconcile)
			if err != nil {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			if position.Idle {
				if !hasIdle || position.AckFloorStream < idleFloor {
					idleFloor, hasIdle = position.AckFloorStream, true
				}
			} else if !hasBusy || position.AckFloorStream < busyFloor {
				busyFloor, hasBusy = position.AckFloorStream, true
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return DispatchConsumerPosition{}, err
	}
	if hasBusy {
		return DispatchConsumerPosition{AckFloorStream: busyFloor}, nil
	}
	return DispatchConsumerPosition{AckFloorStream: idleFloor, Idle: hasIdle}, nil
}

func (c *Consumers) dispatchLanePosition(ctx context.Context, name string, reconcile bool) (DispatchConsumerPosition, error) {
	position, _, info, unconfirmed, err := c.consumerPosition(ctx, name, "Dispatch")
	if err != nil {
		return DispatchConsumerPosition{}, err
	}
	if !position.Idle {
		return c.busyLanePosition(ctx, position, info)
	}
	if unconfirmed != nil {
		if reconcile {
			position.Idle = false
			c.spec.Logger.Warn("intake: the Dispatch consumer's next stored message could not be read, so a reconcile reads the consumer as not idle and holds the keys its listing shows behind their log",
				"consumer", name, "error", unconfirmed)
		} else {
			position.Idle = false
			c.spec.Logger.Warn("intake: the scoped Dispatch probe did not confirm idle",
				"consumer", name, "error", unconfirmed)
		}
	}
	return position, nil
}

func (c *Consumers) busyLanePosition(ctx context.Context, position DispatchConsumerPosition, info *jetstream.ConsumerInfo) (DispatchConsumerPosition, error) {
	read, cancel := c.spec.Clock.WithTimeout(ctx, scopedProbeReadBound)
	defer cancel()
	first, err := c.scopedReads.firstStoredAfter(read, c.js, info, info.AckFloor.Stream)
	switch {
	case ctx.Err() != nil:
		return DispatchConsumerPosition{}, fmt.Errorf("read the first open message of %s: %w", info.Name, ctx.Err())
	case err != nil:
		c.spec.Logger.Warn("intake: a scoped Dispatch consumer's first open message could not be read, so its position is its ack floor, which can hold the roots longer",
			"consumer", info.Name, "error", err)
	case first != nil:
		position.AckFloorStream = int64(first.Sequence) - 1
	}
	return position, nil
}

func (c *Consumers) consumerPosition(ctx context.Context, name, label string) (position DispatchConsumerPosition, waiting uint64, info *jetstream.ConsumerInfo, unconfirmed, err error) {
	info, err = c.consumerInfo(ctx, name)
	if err != nil {
		return DispatchConsumerPosition{}, 0, nil, nil, fmt.Errorf("read %s consumer info: %w", label, err)
	}
	waiting = info.NumPending + uint64(info.NumAckPending)
	position = DispatchConsumerPosition{AckFloorStream: int64(info.AckFloor.Stream), Idle: waiting == 0}
	if !position.Idle {
		return position, waiting, info, nil, nil
	}
	read, cancel := c.spec.Clock.WithTimeout(ctx, scopedProbeReadBound)
	defer cancel()
	stored, err := c.scopedReads.firstStoredAfter(read, c.js, info, info.Delivered.Stream)
	if err != nil {
		if ctx.Err() != nil {
			return DispatchConsumerPosition{}, 0, nil, nil, fmt.Errorf("read the %s consumer's next stored message: %w", label, err)
		}
		return position, waiting, info, err, nil
	}
	position.Idle = stored == nil
	return position, waiting, info, nil, nil
}

type Clock interface {
	Now() time.Time
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

const (
	consumerLagBound = 2 * time.Second

	consumerOldestBound = time.Second

	dispatchTargetBound = 5 * time.Second

	consumerStallAfter = 60 * time.Second
)

// OldestNotHeld is a ConsumerLag's Unavailable where messages wait and the oldest is neither held by
// this process nor named by the stream's number after the consumer's ack floor, which a scoped daemon
// does not read.
const OldestNotHeld = "the age of the oldest waiting message is not known: NATS answers and keeps the waiting messages, and this daemon is still to receive the oldest of them"

var errOldestNotHeld = errors.New(OldestNotHeld)

// ConsumerLag is how far one durable consumer is behind its stream. OldestAt is the stored time of
// the oldest waiting message and OldestAge its age, never an estimate: both are zero where nothing
// waits, and where Unavailable says why the message is not known.
type ConsumerLag struct {
	Name          string
	Waiting       uint64
	OldestAt      time.Time
	OldestAge     time.Duration
	LastHandledAt time.Time
	Stalled       bool
	Unavailable   string
}

type consumerProgress struct {
	name   string
	opened time.Time

	mu      sync.Mutex
	handled time.Time
	held    map[uint64]time.Time
}

func newConsumerProgress(name string) *consumerProgress {
	return &consumerProgress{name: name, held: map[uint64]time.Time{}}
}

func (p *consumerProgress) hold(metadata *jetstream.MsgMetadata) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.held[metadata.Sequence.Stream] = metadata.Timestamp.UTC()
}

func (p *consumerProgress) settle(metadata *jetstream.MsgMetadata, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.handled = at
	delete(p.held, metadata.Sequence.Stream)
}

func (p *consumerProgress) oldestHeld(info *jetstream.ConsumerInfo) (oldest uint64, stored time.Time, delivered int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for seq, at := range p.held {
		if seq <= info.AckFloor.Stream {
			delete(p.held, seq)
			continue
		}
		if oldest == 0 || seq < oldest {
			oldest, stored = seq, at
		}
		if seq <= info.Delivered.Stream {
			delivered++
		}
	}
	return oldest, stored, delivered
}

func (p *consumerProgress) lastHandled() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.handled
}

// Lag is how far each durable consumer is behind its stream. It never searches the stream by
// subject: for a quiet filter the server reads to the stream's end under the stream's lock. The
// oldest waiting message is the oldest this process was delivered and has not settled. Where it
// holds none, or the server counts more unacknowledged messages than it holds, that is the message
// after the consumer's ack floor, if a filter takes it: JetStream keeps the floor just below the
// oldest message it delivered and has not settled, or at the last it delivered once all are settled.
// If no filter takes it, the floor dates from before a quiet time and that message's time says
// nothing. A scoped daemon's grant holds no STREAM.MSG.GET, and it opens no probe for the age, so
// there only a message that this process holds has an age.
func (c *Consumers) Lag(ctx context.Context) []ConsumerLag {
	progress := make([]*consumerProgress, len(c.lanes), len(c.lanes)+len(projectWakes{}))
	for i := range c.lanes {
		progress[i] = c.lanes[i].progress
	}
	for _, p := range c.projectWake.Load().all() {
		progress = append(progress, p.progress)
	}
	lags := make([]ConsumerLag, len(progress))
	var reads sync.WaitGroup
	for i, progress := range progress {
		reads.Go(func() { lags[i] = c.lagOf(ctx, progress) })
	}
	reads.Wait()
	return lags
}

func (c *Consumers) lagOf(ctx context.Context, progress *consumerProgress) ConsumerLag {
	ctx, cancel := c.spec.Clock.WithTimeout(ctx, consumerLagBound)
	defer cancel()
	handled := progress.lastHandled()
	lag := ConsumerLag{Name: progress.name, LastHandledAt: handled}
	info, err := c.consumerInfo(ctx, progress.name)
	if err != nil {
		lag.Unavailable = "read the consumer's info: " + err.Error()
		return lag
	}
	lag.Waiting = info.NumPending + uint64(info.NumAckPending)
	if lag.Waiting == 0 {
		return lag
	}
	now := c.spec.Clock.Now()
	since := handled
	if since.IsZero() {
		since = progress.opened
	}
	lag.Stalled = now.Sub(since) >= consumerStallAfter
	oldest, err := c.oldestWaiting(ctx, progress, info)
	if err != nil {
		lag.Unavailable = err.Error()
		return lag
	}
	lag.OldestAt, lag.OldestAge = oldest, now.Sub(oldest)
	return lag
}

func (c *Consumers) oldestWaiting(ctx context.Context, progress *consumerProgress, info *jetstream.ConsumerInfo) (time.Time, error) {
	next := info.AckFloor.Stream + 1
	oldest, stored, held := progress.oldestHeld(info)
	if oldest == next || oldest != 0 && held >= info.NumAckPending {
		return stored, nil
	}
	if c.spec.Scoped {
		return time.Time{}, errOldestNotHeld
	}
	read, cancel := c.spec.Clock.WithTimeout(ctx, consumerOldestBound)
	defer cancel()
	message, err := c.stream.GetMsg(read, next)
	eventline.APIError("Consumers.oldestWaiting", "STREAM.MSG.GET", err)
	if fault.NATS(fault.NATSMessageGet, err).Class == fault.Gone {
		return time.Time{}, errOldestNotHeld
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read the oldest waiting message: %w", err)
	}
	if !slices.ContainsFunc(consumerFilters(info), func(filter string) bool { return filterTakes(filter, message.Subject) }) {
		return time.Time{}, errOldestNotHeld
	}
	return message.Time, nil
}

func consumerFilters(info *jetstream.ConsumerInfo) []string {
	filters := slices.Clone(info.Config.FilterSubjects)
	if info.Config.FilterSubject != "" {
		filters = append(filters, info.Config.FilterSubject)
	}
	return filters
}

func filterTakes(filter, subject string) bool {
	for {
		wanted, filterRest, filterGoesOn := strings.Cut(filter, ".")
		if wanted == ">" {
			return true
		}
		token, subjectRest, subjectGoesOn := strings.Cut(subject, ".")
		if wanted != "*" && wanted != token || filterGoesOn != subjectGoesOn {
			return false
		}
		if !filterGoesOn {
			return true
		}
		filter, subject = filterRest, subjectRest
	}
}

func (c *Consumers) StartDispatch(ctx context.Context, handlers ...Handler) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, lane := range c.lanes {
		if lane.started != nil {
			return errors.New("the Dispatch receiver is already started")
		}
	}
	for i := range c.lanes {
		lane := &c.lanes[i]
		if !lane.dispatch {
			continue
		}
		consuming, err := c.beginConsumer(ctx, *lane, handlers)
		if err != nil {
			c.stopDispatch()
			return err
		}
		lane.started = consuming
	}
	return nil
}

func (c *Consumers) stopDispatch() {
	for i := range c.lanes {
		if lane := &c.lanes[i]; lane.started != nil {
			lane.started.Stop()
			lane.started = nil
		}
	}
}

func (c *Consumers) Run(ctx context.Context, handlers ...Handler) error {
	group, consumeContext := errgroup.WithContext(ctx)
	c.mu.Lock()
	for _, lane := range c.lanes {
		group.Go(func() error {
			return c.consumeConsumer(consumeContext, lane, handlers)
		})
	}
	c.mu.Unlock()
	if c.spec.WakeTrustFile != "" {
		group.Go(func() error { return c.runProjectWake(consumeContext, handlers) })
	}
	group.Go(func() error {
		return c.sweepFailures(consumeContext)
	})
	group.Go(func() error { return c.names.watch(consumeContext) })
	return group.Wait()
}

func (c *Consumers) consumeConsumer(ctx context.Context, lane intakeLane, handlers []Handler) error {
	if lane.started != nil {
		return lane.started.wait(ctx)
	}
	reading, err := c.beginConsumer(ctx, lane, handlers)
	if err != nil {
		return err
	}
	return reading.wait(ctx)
}

func (c *Consumers) beginConsumer(ctx context.Context, lane intakeLane, handlers []Handler) (*ownReading, error) {
	consumer, progress := lane.consumer, lane.progress
	lag := &lagWatch{consumer: progress.name, logger: c.spec.Logger, now: c.spec.Clock.Now}
	names := &issueNames{}
	applied := newAppliedEvents()
	filter := consumer.CachedInfo().Config.FilterSubject
	run := consumerRun{spec: c.spec, pool: c.pool, maxAge: c.maxAge, created: c.created, names: names,
		remade: c.remade, applied: applied}
	handle := func(message jetstream.Msg, metadata *jetstream.MsgMetadata, wake wakeEvidence) {
		messageRun := run
		messageRun.wake = wake
		if consumeMessage(ctx, message, metadata, messageRun, handlers) {
			progress.settle(metadata, c.spec.Clock.Now())
		}
	}
	type delivery struct {
		message  jetstream.Msg
		metadata *jetstream.MsgMetadata
		wake     wakeEvidence
	}
	var rank chan delivery
	var gaps *taskStreamGaps
	if c.spec.HandoffIssue != nil && lane.dispatch {
		rank = make(chan delivery, consumerFetchBatch)
		if c.spec.DispatchGap != nil {
			gaps = &taskStreamGaps{wake: make(chan struct{}, 1)}
		}
	}
	delivered := consumer.CachedInfo().Delivered.Stream
	reading, err := consumeOwn(consumer, c.lookup(progress.name), c.spec, func(message jetstream.Msg, metadata *jetstream.MsgMetadata) error {
		if p := c.projectWake.Load().of(progress); p != nil && message.Subject() != p.subject {
			logProjectWake(ctx, c.spec.Logger, slog.LevelError, "intake: a project wake durable delivered a message outside its own subject; it is not acknowledged and its reading ends",
				progress.name, message.Subject(), metadata, nil)
			return fmt.Errorf("project wake durable %s delivered stream sequence %d of subject family %s, outside its own subject: %w",
				progress.name, metadata.Sequence.Stream, wakeSubjectFamily(message.Subject()), errWakeReaderFilter)
		}
		lag.observe(message, metadata)
		progress.hold(metadata)
		subject := message.Subject()
		inFilter := !c.spec.Scoped || metadata.NumDelivered < 2 || filterTakes(filter, subject)
		var wake wakeEvidence
		if p := c.projectWake.Load().of(progress); p != nil {
			wake.projectWake = p
			wake.streamID, wake.unverified = c.projectWakeEvidence(ctx, p, metadata)
			if stopped := ctx.Err(); stopped != nil && errors.Is(wake.unverified, stopped) {
				return nil
			}
			if wake.unverified != nil {
				logProjectWake(ctx, c.spec.Logger, slog.LevelWarn, "intake: project wake stream could not be verified",
					progress.name, p.subject, metadata, wake.unverified)
			}
		}
		if !inFilter || !c.wantsDelivery(subject) {
			if skipMessage(ctx, message, metadata, run, handlers) {
				progress.settle(metadata, c.spec.Clock.Now())
			}
			return nil
		}
		if gaps != nil {
			sequence := metadata.Sequence.Stream
			if sequence > delivered+1 {
				gaps.enqueue(delivered+1, sequence-1)
			}
			delivered = max(delivered, sequence)
		}
		if lane.dispatch && c.handoffIssue(ctx, message, metadata, progress) {
			return nil
		}
		if rank == nil {
			handle(message, metadata, wake)
			return nil
		}
		select {
		case rank <- delivery{message, metadata, wake}:
		default:
			c.returnDispatchMessage(message, metadata)
		}
		return nil
	})
	if err != nil || rank == nil {
		return reading, err
	}
	if gaps != nil {
		go c.watchTaskStreamGaps(ctx, reading.closed, gaps)
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-reading.closed:
				return
			case work := <-rank:
				handle(work.message, work.metadata, work.wake)
			}
		}
	}()
	return reading, nil
}

const pinHeader = "Nats-Pin-Id"

type ownReading struct {
	end    context.CancelFunc
	closed chan struct{}
	err    error
}

func consumeOwn(consumer jetstream.Consumer, names consumerNaming, spec ConsumerSpec, take func(jetstream.Msg, *jetstream.MsgMetadata) error) (*ownReading, error) {
	info := consumer.CachedInfo()
	own := natsconn.NewOwnDeliveries(info.Stream, info.Name, spec.Logger, spec.Clock)
	running, end := context.WithCancel(context.Background())
	var pinned atomic.Bool
	var refused atomic.Pointer[error]
	begin := func(consumer jetstream.Consumer) (jetstream.ConsumeContext, error) {
		pinned.Store(false)
		return consumer.Consume(func(message jetstream.Msg) {
			if refused.Load() != nil {
				return
			}
			if message.Headers().Get(pinHeader) != "" {
				pinned.Store(true)
			}
			if metadata, delivered := own.OfJetStream(message); delivered {
				if err := take(message, metadata); err != nil && refused.CompareAndSwap(nil, &err) {
					end()
				}
			}
		}, jetstream.PullMaxMessages(consumerFetchBatch))
	}
	consuming, err := begin(consumer)
	if err != nil {
		end()
		return nil, err
	}
	reading := &ownReading{end: end, closed: make(chan struct{}), err: fmt.Errorf("durable consumer %s stopped unexpectedly", info.Name)}
	go func() {
		defer close(reading.closed)
		defer func() {
			if err := refused.Load(); err != nil {
				reading.err = *err
			}
		}()
		for {
			select {
			case <-running.Done():
				consuming.Stop()
				<-consuming.Closed()
				return
			case <-consuming.Closed():
			}
			if !pinned.Load() {
				return
			}
			consumer, err := lookUpAgain(running, names, info.Name, spec.Logger)
			if running.Err() != nil {
				return
			}
			if err == nil {
				consuming, err = begin(consumer)
			}
			if err != nil {
				reading.err = fmt.Errorf("read durable consumer %s on after a message with the header %s: %w", info.Name, pinHeader, err)
				return
			}
		}
	}()
	return reading, nil
}

func (r *ownReading) Stop() { r.end() }

func (r *ownReading) wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		r.Stop()
		<-r.closed
		return nil
	case <-r.closed:
		if ctx.Err() != nil {
			return nil
		}
		return r.err
	}
}

const (
	lookupWait     = 250 * time.Millisecond
	lookupWaitMost = 5 * time.Second
)

func lookUpAgain(ctx context.Context, names consumerNaming, physical string, logger *slog.Logger) (jetstream.Consumer, error) {
	for wait := lookupWait; ; wait = min(2*wait, lookupWaitMost) {
		consumer, err := names.again(ctx, physical)
		var answer jetstream.JetStreamError
		if err == nil || errors.As(err, &answer) || errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, errWakeReaderFilter) {
			return consumer, err
		}
		logger.Warn("intake: the lookup of a durable consumer got no answer and is tried again", "consumer", physical, "wait", wait, "error", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

func (c *Consumers) wantsDelivery(subject string) bool {
	subject = intakeSubject(c.spec.Project, subject)
	if !strings.HasPrefix(subject, "notifications.dispatch.") {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.ContainsFunc(c.dispatchTopics, func(filter string) bool { return filterTakes(filter, subject) })
}

func intakeSubject(project, subject string) string {
	if private, found := strings.CutPrefix(subject, "private."); found {
		if key, plain, _ := strings.Cut(private, "."); key == project {
			return plain
		}
	}
	return subject
}

type issueNames struct {
	legacy, neither atomic.Uint64

	legacyLogged atomic.Int64
}

const issueNameLogEvery = time.Minute

func (n *issueNames) legacyRead(now time.Time) (uint64, bool) {
	count := n.legacy.Add(1)
	last := n.legacyLogged.Load()
	if last != 0 && now.Sub(time.Unix(0, last)) < issueNameLogEvery {
		return count, false
	}
	return count, n.legacyLogged.CompareAndSwap(last, now.UnixNano())
}

const DroppedSettlementsKept = 4096

const DispatchEventNotStoredLine = "intake: a Dispatch event that Dispatch does not store was dropped"

const OutdatedIssueFactLine = "intake: an issue fact at or below its unrecorded issue's applied sequence left the issue as it was"

const OutdatedStopNoticeLine = "intake: a stop notice older than its issue's readmission stopped nothing"

const unreadFieldLine = "unreadable field taken as absent"

type RecentKeys[K comparable] struct {
	mu    sync.Mutex
	bound int
	held  map[K]struct{}

	order []K
	next  int
}

func NewRecentKeys[K comparable](bound int) *RecentKeys[K] {
	return &RecentKeys[K]{bound: max(bound, 1), held: map[K]struct{}{}}
}

func (r *RecentKeys[K]) Add(key K) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, held := r.held[key]; held {
		return false
	}
	if len(r.order) < r.bound {
		r.order = append(r.order, key)
	} else {
		delete(r.held, r.order[r.next])
		r.order[r.next] = key
		r.next = (r.next + 1) % r.bound
	}
	r.held[key] = struct{}{}
	return true
}

const (
	consumerLagWarn = 5 * time.Minute

	consumerLagEvery = time.Minute
)

type lagWatch struct {
	consumer string
	logger   *slog.Logger
	now      func() time.Time
	last     time.Time
}

func (l *lagWatch) observe(message jetstream.Msg, metadata *jetstream.MsgMetadata) {
	if metadata.NumDelivered > 1 {
		return
	}
	now := l.now()
	behind := now.Sub(metadata.Timestamp)
	if behind < consumerLagWarn || (!l.last.IsZero() && now.Sub(l.last) < consumerLagEvery) {
		return
	}
	l.last = now
	l.logger.Warn("intake: a durable consumer is behind its stream; every event it has not reached yet waits for it",
		"consumer", l.consumer, "behindSeconds", int64(behind/time.Second), "pending", metadata.NumPending, "delivered", metadata.NumDelivered,
		"subject", message.Subject(), "stream_seq", metadata.Sequence.Stream, "published_at", metadata.Timestamp.UTC().Format(time.RFC3339))
}

func skipMessage(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, run consumerRun, _ []Handler) bool {
	mayHaveFailed := run.mayHaveFailed(metadata)
	work, cancel := context.WithTimeout(pg.Worker(ctx, pg.ClassSupervise), run.spec.HandlerLimit)
	defer cancel()
	if err := run.position(metadata, mayHaveFailed).clearFailure(work, run.pool); err != nil {
		nakResolve(run.spec, message, metadata, "",
			nakOutcome("delete the open failure of a message the intake no longer follows", "nak a message the intake no longer follows", err))
		return false
	}
	return acknowledged(ctx, message, metadata, run, mayHaveFailed, true)
}

func consumeMessage(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, run consumerRun, handlers []Handler) bool {
	spec := run.spec
	if run.wake.unverified != nil {
		return run.failed(ctx, message, metadata, decodedMessage{}, nakOutcome("intake: a project wake waits until its stream can be verified",
			"nak the unverifiable project wake", run.wake.unverified))
	}
	if ownProjectWake(message.Subject(), spec.Project) &&
		(metadata == nil || !run.wake.projectWake.accepts(message.Subject(), run.wake.streamID, metadata.Sequence.Stream)) {
		logProjectWake(ctx, spec.Logger, slog.LevelWarn, "intake: refused a project wake outside the committed boundary",
			projectWakeName(spec.Project, strings.HasPrefix(message.Subject(), "private.")), message.Subject(), metadata, nil)
		return acknowledged(ctx, message, metadata, run, run.mayHaveFailed(metadata), false)
	}
	decoded, err := decodeDelivery(message.Subject(), message.Headers(), message.Data(), spec.Project, spec.RankWatch)
	if err != nil {
		return run.undecodable(ctx, message, metadata, err)
	}

	if decoded.Source != "dispatch" || decoded.Fact == nil {
		for _, field := range decoded.Unread {
			logMessage(spec.Logger, slog.LevelWarn, unreadFieldLine, message, "event_id", decoded.EventID, "field", field)
		}
	}

	if decoded.LegacyName {
		if count, due := run.names.legacyRead(spec.Clock.Now()); due {
			logMessage(spec.Logger, slog.LevelInfo, "an issue event named in the old form", message, "legacy_count", count)
		}
	}
	mayHaveFailed := run.mayHaveFailed(metadata)

	if decoded.Fact == nil {
		return acknowledged(ctx, message, metadata, run, mayHaveFailed, false)
	}
	if metadata.NumDelivered >= 2 {
		if decided, handled := run.noteRedelivery(ctx, message, metadata, decoded); decided {
			return handled
		}
	}

	work, cancel := context.WithTimeout(pg.Worker(ctx, pg.ClassSupervise), spec.HandlerLimit)
	defer cancel()
	stop := keepInProgress(work, message, spec.AckWait/3, spec.Logger)
	log := func(level slog.Level, line string, attributes ...any) {
		logMessage(spec.Logger, level, line, message, attributes...)
	}
	position := run.position(metadata, mayHaveFailed)

	if run.appliedCopy(work, metadata, position, decoded) {
		stop()
		logDuplicate(log, decoded, metadata.Consumer, metadata.NumDelivered)
		return run.acknowledgeTaskSource(ctx, message, metadata, decoded, mayHaveFailed)
	}
	started := time.Now()
	outcome := handleMessage(work, log, position, spec, run.pool, decoded, handlers)
	took := time.Since(started)
	stop()

	outlived := outcome.kind != outcomeNak && took > spec.AckWait

	cut := outcome.kind == outcomeNak && ctx.Err() == nil && errors.Is(work.Err(), context.DeadlineExceeded)
	if outlived || cut {
		if outlived {
			logMessage(spec.Logger, slog.LevelInfo, "an intake fact outlived its acknowledgement window and was held in progress while it ran", message,
				"consumer", metadata.Consumer, "event_id", decoded.EventID, "delivered", metadata.NumDelivered, "took", took)
		}
		if cut {
			logMessage(spec.Logger, slog.LevelWarn, "an intake handler outran its limit and was cut", message,
				"consumer", metadata.Consumer, "event_id", decoded.EventID, "fact", fmt.Sprintf("%T", decoded.Fact), "limit", spec.HandlerLimit)
		}
	}

	switch outcome.kind {
	case outcomeNak:

		return run.failed(ctx, message, metadata, decoded, outcome)
	case outcomeApplied:
		run.remember(metadata, decoded)
		return run.acknowledgeTaskSource(ctx, message, metadata, decoded, mayHaveFailed)
	case outcomeNotStored:
		return acknowledged(ctx, message, metadata, run, mayHaveFailed, true)
	case outcomeDuplicate:
		run.remember(metadata, decoded)
		logDuplicate(log, decoded, metadata.Consumer, metadata.NumDelivered)
		return run.acknowledgeTaskSource(ctx, message, metadata, decoded, mayHaveFailed)
	default:
		return acknowledged(ctx, message, metadata, run, mayHaveFailed, false)
	}
}

func acknowledged(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, run consumerRun, mayHaveFailed, deleted bool) bool {
	if !ackMessage(run.spec.Logger, message, metadata) {
		return false
	}
	switch {
	case mayHaveFailed && deleted:
		run.remade.forget(logicalConsumer(metadata), metadata.Sequence.Stream)
	case mayHaveFailed:
		run.cleared(ctx, metadata)
	}
	return true
}

type outcomeKind int

const (
	outcomeAcked outcomeKind = iota

	outcomeApplied

	outcomeDuplicate

	outcomeNotStored
	outcomeNak
)

type messageOutcome struct {
	kind    outcomeKind
	what    string
	nakWhat string
	err     error
}

func ackOutcome() messageOutcome { return messageOutcome{kind: outcomeAcked} }

func appliedOutcome() messageOutcome { return messageOutcome{kind: outcomeApplied} }

func duplicateOutcome() messageOutcome { return messageOutcome{kind: outcomeDuplicate} }

func notStoredOutcome() messageOutcome { return messageOutcome{kind: outcomeNotStored} }

func nakOutcome(what, nakWhat string, err error) messageOutcome {
	return messageOutcome{kind: outcomeNak, what: what, nakWhat: nakWhat, err: err}
}

type messageLog func(level slog.Level, line string, attributes ...any)

func handleMessage(work context.Context, log messageLog, position *streamPosition, spec ConsumerSpec, pool store.TxPool, decoded decodedMessage, handlers []Handler) messageOutcome {

	if decoded.Source == "dispatch" {
		stored, outcome, done := readDispatchFact(work, log, position, spec, pool, decoded)
		if done {
			return outcome
		}
		decoded = stored
		if issue, ok := decoded.Fact.(DispatchIssue); ok {
			if err := settleGivenUpBefore(work, spec, pool, handlers, issue); err != nil {
				return nakOutcome("settle the issue's given-up earlier events", "nak the event behind its issue's given-up event", err)
			}
		}
	}

	prepared, err := prepareRepository(work, spec, decoded.Fact)
	if err != nil {
		return nakOutcome("prepare the issue's repository", "nak the repository preparation", err)
	}
	decoded.Fact = prepared
	prepared, err = prepareArtifact(work, spec, decoded.Fact)
	if err != nil {
		return nakOutcome("prepare the review's issue", "nak the review's issue preparation", err)
	}
	decoded.Fact = prepared

	result, err := ApplyFact(withStreamPosition(work, position), pool, decoded.Source, decoded.EventID, decoded.Fact, handlers...)
	if err != nil {
		return nakOutcome("retryable intake processing failure", "nak intake processing failure", err)
	}

	if result.Duplicate {
		return duplicateOutcome()
	}

	if result.OutdatedBy != 0 {
		line, attributes := outdatedFactLog(decoded.EventID, decoded.Fact, result.OutdatedBy)
		log(slog.LevelInfo, line, attributes...)
	}
	if result.Refusal != nil {
		log(slog.LevelWarn, "committed refusal",
			"event_id", decoded.EventID,
			"status", result.Refusal.Status,
			"code", result.Refusal.Code,
			"error", result.Refusal.Message,
		)
	}
	return appliedOutcome()
}

// outdatedFactLog is the line a consumer logs for a fact that applied nothing because a newer one
// had applied: an issue event at or below its unrecorded issue's applied sequence, or a stop
// notice older than its issue's readmission, which names the stop and the readmission.
func outdatedFactLog(eventID string, fact Fact, outdatedBy int64) (string, []any) {
	if stop, ok := fact.(StopReached); ok {
		return OutdatedStopNoticeLine, []any{"event_id", eventID, "issue", stop.Issue, "seq", stop.Seq,
			"by", stop.By, "by_seq", stop.BySeq, "readmitted", outdatedBy}
	}
	issue, _ := fact.(DispatchIssue)
	return OutdatedIssueFactLine, []any{"event_id", eventID, "issue", issue.Key, "seq", issue.Seq, "applied", outdatedBy}
}

func readDispatchFact(work context.Context, log messageLog, position *streamPosition, spec ConsumerSpec, pool store.TxPool, decoded decodedMessage) (decodedMessage, messageOutcome, bool) {
	id, ok := dispatchEventNumber(decoded.EnvelopeID)
	if !ok {
		outcome := dropNotStored(work, log, position, pool, decoded,
			"reason", "its event_id is not dispatch-<n> with n a Dispatch event id, so it names no event Dispatch stores, and it was not read")
		return decoded, outcome, true
	}
	applied, err := Applied(work, pool, decoded.Source, []string{decoded.EventID})
	if err != nil {
		return decoded, nakOutcome("read whether the Dispatch fact is applied", "nak the Dispatch fact's applied read", err), true
	}
	if applied[decoded.EventID] {
		duplicate, err := recordDuplicate(withStreamPosition(work, position), pool, decoded.Source, decoded.EventID)
		if err != nil {
			return decoded, nakOutcome("record the Dispatch fact applied already", "nak the Dispatch fact applied already", err), true
		}
		if duplicate {
			return decoded, duplicateOutcome(), true
		}
	}
	read, cancel := context.WithTimeout(work, spec.AckWait)
	defer cancel()
	var event json.RawMessage
	var found bool
	projectUpdate := decoded.ProjectKey != ""
	if projectUpdate {
		event, found, err = spec.ReadDispatchProjectEvent(read, decoded.ProjectKey, id)
	} else {
		event, found, err = spec.ReadDispatchEvent(read, decoded.IssueKey, id)
	}
	if err != nil {
		return decoded, nakOutcome("read the Dispatch event back", "nak the Dispatch event read-back", err), true
	}
	if !found {
		answer := "[]"
		if projectUpdate {
			answer = fmt.Sprintf("global log first event has an id higher than %d", id)
		}
		return decoded, dropNotStored(work, log, position, pool, decoded, "dispatch_answer", answer), true
	}
	var stored dispatchDecoded
	switch decoded.Fact.(type) {
	case ProjectUpdated, RankOrder:
		stored, err = decodeProjectReadBack(decoded.ProjectKey, event)
	case ForeignIssue:
		stored, err = decodeForeignIssueEvent(decoded.IssueKey, event, spec.RankWatch)
	default:
		stored, err = decodeDispatchIssueEvent(decoded.IssueKey, spec.Project, event)
	}
	if err != nil {
		return decoded, nakOutcome("decode the Dispatch event read back", "nak the Dispatch event read back", err), true
	}
	if stored.fact == nil {
		return decoded, ackOutcome(), true
	}
	eventID := DispatchEventID(stored.id)
	switch decoded.Fact.(type) {
	case ProjectUpdated, RankOrder, ForeignIssue:
		eventID = rankEventID(spec.Project, eventID)
	}
	decoded.Fact, decoded.Unread, decoded.EventID = stored.fact, stored.unread, eventID
	for _, field := range decoded.Unread {
		log(slog.LevelWarn, unreadFieldLine, "event_id", decoded.EventID, "field", field)
	}
	return decoded, messageOutcome{}, false
}

func dropNotStored(work context.Context, log messageLog, position *streamPosition, pool store.TxPool, decoded decodedMessage, attributes ...any) messageOutcome {
	if err := position.clearFailure(work, pool); err != nil {
		return nakOutcome("delete the open failure of a Dispatch fact Dispatch does not store", "nak the Dispatch fact Dispatch does not store", err)
	}
	log(slog.LevelWarn, DispatchEventNotStoredLine,
		append([]any{"event_id", decoded.EnvelopeID, "issue", decoded.IssueKey, "project", decoded.ProjectKey, "seq", decoded.ClaimedSeq}, attributes...)...)
	return notStoredOutcome()
}

func dispatchEventNumber(eventID string) (int64, bool) {
	digits, ok := strings.CutPrefix(eventID, "dispatch-")
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || id < 1 || strconv.FormatInt(id, 10) != digits {
		return 0, false
	}
	return id, true
}

func DispatchEventID(id int64) string {
	return "dispatch-" + strconv.FormatInt(id, 10)
}

func logDuplicate(log messageLog, decoded decodedMessage, consumer string, delivered uint64) {
	log(slog.LevelInfo, "an intake fact was delivered again and dropped as already applied",
		"consumer", consumer,
		"source", decoded.Source,
		"event_id", decoded.EventID,
		"delivered", delivered,
	)
}

func prepareRepository(ctx context.Context, spec ConsumerSpec, fact Fact) (Fact, error) {
	issue, ok := fact.(DispatchIssue)
	if !ok || spec.PrepareRepository == nil {
		return fact, nil
	}
	read, cancel := context.WithTimeout(ctx, spec.AckWait)
	defer cancel()
	return spec.PrepareRepository(read, issue)
}

func prepareArtifact(ctx context.Context, spec ConsumerSpec, fact Fact) (Fact, error) {
	artifact, ok := fact.(DispatchArtifact)
	if !ok || spec.PrepareArtifact == nil {
		return fact, nil
	}
	read, cancel := context.WithTimeout(ctx, spec.AckWait)
	defer cancel()
	return spec.PrepareArtifact(read, artifact)
}

func nakResolve(spec ConsumerSpec, message jetstream.Msg, metadata *jetstream.MsgMetadata, eventID string, outcome messageOutcome) {
	delivered := metadata.NumDelivered
	delay, waiting := retryDelay(delivered, spec, outcome.err)
	level, what := slog.LevelWarn, outcome.what
	if waiting {
		level, what = slog.LevelInfo, "an intake fact waits and is applied again after its delay"
	}
	logMessage(spec.Logger, level, what, message, "event_id", eventID, "retry_in", delay, "delivered", delivered, "error", outcome.err)
	if nakErr := message.NakWithDelay(delay); nakErr != nil {
		logMessage(spec.Logger, slog.LevelError, outcome.nakWhat, message, "event_id", eventID, "error", nakErr)
		return
	}
	eventline.NewDurableAck(logicalConsumer(metadata), message.Subject(), metadata, eventline.AckNak).Write()
}

func ackMessage(logger *slog.Logger, message jetstream.Msg, metadata *jetstream.MsgMetadata) bool {
	if err := message.Ack(); err != nil {
		logMessage(logger, slog.LevelError, "ack intake message", message, "error", err)
		return false
	}
	eventline.NewDurableAck(logicalConsumer(metadata), message.Subject(), metadata, eventline.AckAck).Write()
	return true
}

func logMessage(logger *slog.Logger, level slog.Level, message string, delivery jetstream.Msg, attributes ...any) {
	metadata, err := delivery.Metadata()
	if err == nil {
		attributes = append(attributes,
			"subject", delivery.Subject(),
			"stream_seq", metadata.Sequence.Stream,
			"delivery_seq", metadata.Sequence.Consumer,
		)
	} else {
		attributes = append(attributes, "subject", delivery.Subject())
	}
	logger.Log(context.Background(), level, message, attributes...)
}

func normalizedSpec(spec ConsumerSpec) (ConsumerSpec, error) {
	if strings.TrimSpace(spec.Project) == "" {
		return ConsumerSpec{}, fmt.Errorf("intake consumer project is required")
	}
	if spec.AckWait <= 0 {
		spec.AckWait = defaultAckWait
	}
	if spec.NakDelay <= 0 {
		spec.NakDelay = defaultNakDelay
	}
	if spec.NakDelayCap <= 0 {
		spec.NakDelayCap = defaultNakDelayCap
	}
	if spec.GiveUpDeliveries <= 0 {
		spec.GiveUpDeliveries = defaultGiveUpDeliveries
	}
	if spec.GiveUpAfter <= 0 {
		spec.GiveUpAfter = defaultGiveUpAfter
	}
	if spec.RetentionMargin <= 0 {
		spec.RetentionMargin = defaultRetentionMargin
	}
	if spec.HandlerLimit <= 0 {
		spec.HandlerLimit, _ = HandlerLimitFor(spec.AckWait)
	}
	if spec.Logger == nil {
		spec.Logger = slog.Default()
	}
	if spec.Clock == nil {
		spec.Clock = clock.Real()
	}
	switch spec.Names {
	case "":
		spec.Names = consumernames.ModeFixed
	case consumernames.ModeFixed, consumernames.ModeFresh:
	default:
		return ConsumerSpec{}, fmt.Errorf("intake consumer naming mode %q is neither %q nor %q", spec.Names, consumernames.ModeFixed, consumernames.ModeFresh)
	}
	if spec.Names == consumernames.ModeFresh && spec.Connect == nil {
		return ConsumerSpec{}, errors.New("intake consumers on fresh names need Connect: each generation's calls go on a connection of its own")
	}
	return spec, nil
}

func dispatchConsumerName(project string) string {
	return consumernames.DaemonConsumerName(project, consumernames.DaemonDispatch)
}

func githubConsumerName(project string) string {
	return consumernames.DaemonConsumerName(project, consumernames.DaemonGitHub)
}

func WakeConsumerName(project string) string {
	return consumernames.DaemonConsumerName(project, consumernames.DaemonWake)
}

func projectWakeName(project string, private bool) string {
	return consumernames.DaemonProjectWakeName(project, private)
}

func isProjectWakeName(project, name string) bool {
	return name == projectWakeName(project, false) || name == projectWakeName(project, true)
}

func keptConsumerName(project string) string {
	return consumernames.DaemonConsumerName(project, consumernames.DaemonKept)
}

func previousConsumerNames(project string) []string {
	return append(natsgrant.DaemonEarlierConsumers(project), githubConsumerName(project))
}
