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
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/claim"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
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
	Project      string
	Repositories []ghrepo.Repository

	RankWatch func(key string, blockers []string) bool

	Renames ghrepo.Renames

	AckWait time.Duration

	NakDelay    time.Duration
	NakDelayCap time.Duration

	GiveUpDeliveries int
	GiveUpAfter      time.Duration

	RetentionMargin time.Duration

	WakeOutbox func(issue string, kind record.OutboxKind)

	DispatchGivenUp func(issue string)

	DispatchGap func()
	GitHubGap   func(context.Context) error

	HandlerLimit time.Duration
	Logger       *slog.Logger

	Clock Clock

	ReviewPermission func(ctx context.Context, review PullRequestReview) (bool, error)

	PrepareRepository func(ctx context.Context, issue DispatchIssue) (DispatchIssue, error)

	PrepareArtifact func(ctx context.Context, artifact DispatchArtifact) (DispatchArtifact, error)

	ReadDispatchEvent func(ctx context.Context, key string, id int64) (json.RawMessage, bool, error)

	ReadDispatchProjectEvent func(ctx context.Context, project string, id int64) (json.RawMessage, bool, error)
	KeptSweepTicks           <-chan time.Time
	Names                    consumernames.Mode
	Scoped                   bool
	Connect                  func(ctx context.Context, name string) (*nats.Conn, error)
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

	maxAge      time.Duration
	created     time.Time
	remade      *remadeFailures
	sweepEvery  time.Duration
	scopedReads scopedReads

	mu             sync.Mutex
	repos          []ghrepo.Repository
	links          *linkIndex
	dispatchTopics []string
	githubTopics   []string
}

type intakeLane struct {
	consumer jetstream.Consumer
	progress *consumerProgress
	dispatch bool
}

type consumerNaming interface {
	open(ctx context.Context, config jetstream.ConsumerConfig, checkExistingGap bool) (jetstream.Consumer, error)
	info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error)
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
		created: stream.CachedInfo().Created, remade: remade, sweepEvery: failureSweepEvery,
		repos: slices.Clone(spec.Repositories), links: newLinkIndex(spec.Renames), names: names}
	opened := false
	defer func() {
		if !opened {
			consumers.Close()
		}
	}()

<<<<<<< conflict 1 of 5
+++++++ wxlkvwxt 75223ff3 "merge: main with #15350, which acts on each answer of the role service"
	dispatch := dispatchConsumerConfig(spec, nil)
	github := githubConsumerConfig(spec, spec.Repositories)
	if spec.Scoped {
		consumers.dispatchTopics, consumers.githubTopics = dispatch.FilterSubjects, github.FilterSubjects
		if err := consumers.openScoped(ctx); err != nil {
			return nil, err
		}
	} else {
		for i, config := range []jetstream.ConsumerConfig{dispatch, github, {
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
%%%%%%% diff from: munuwmuv 3503f5d0, rtrrnymk 517786ed
\\\\\\\        to: osnrsokx d22ce682 "refactor(daemon): one loop opens every consumer, and each read of one asks again"
-	consumers.dispatch, err = consumers.open(ctx, dispatchConsumerConfig(spec, nil))
-	if err != nil {
-		return nil, fmt.Errorf("open the Dispatch durable consumer: %w", err)
-	}
-	consumers.github, err = names.open(ctx, githubConsumerConfig(spec, spec.Repositories), true)
-	if err != nil {
-		return nil, fmt.Errorf("open the GitHub durable consumer: %w", err)
-	}
-	consumers.wake, err = consumers.open(ctx, jetstream.ConsumerConfig{
-		Durable:       WakeConsumerName(spec.Project),
-		FilterSubject: legionWakeSubject,
-		AckPolicy:     jetstream.AckExplicitPolicy,
-		AckWait:       spec.AckWait,
-	})
-	if err != nil {
-		return nil, fmt.Errorf("open the listener wake durable consumer: %w", err)
-	}
-	consumers.kept, err = consumers.open(ctx, jetstream.ConsumerConfig{
-		Durable:       keptConsumerName(spec.Project),
-		FilterSubject: keptNoticeFilter(spec.Project),
-		AckPolicy:     jetstream.AckExplicitPolicy,
-		AckWait:       spec.AckWait,
-	})
-	if err != nil {
-		return nil, fmt.Errorf("open the stored notices' durable consumer: %w", err)
+	dispatch := dispatchConsumerConfig(spec, nil)
+	github := githubConsumerConfig(spec, spec.Repositories)
+	if spec.Scoped {
+		consumers.dispatchTopics, consumers.githubTopics = dispatch.FilterSubjects, github.FilterSubjects
+	}
+	if err := consumers.openLanes(ctx, dispatch, github); err != nil {
+		return nil, err
>>>>>>> conflict 1 of 5 ends
	}
	now := spec.Clock.Now()
	for i := range consumers.lanes {
		consumers.lanes[i].progress.opened = now
	}
	deletePreviousConsumers(ctx, stream, spec)
	opened = true
	return consumers, nil
}

<<<<<<< conflict 2 of 5
%%%%%%% diff from: munuwmuv 3503f5d0, rtrrnymk 517786ed
\\\\\\\        to: wxlkvwxt 75223ff3 "merge: main with #15350, which acts on each answer of the role service"
+func (c *Consumers) openLane(ctx context.Context, config jetstream.ConsumerConfig, dispatch bool) error {
+	consumer, err := c.names.open(ctx, config, config.Durable == githubConsumerName(c.spec.Project))
+	if err != nil {
+		return fmt.Errorf("open the %s durable consumer: %w", config.Durable, err)
+	}
+	c.lanes = append(c.lanes, intakeLane{
+		consumer: consumer, progress: newConsumerProgress(config.Durable), dispatch: dispatch,
+	})
+	return nil
+}
+
+func (c *Consumers) openScoped(ctx context.Context) error {
+	rows, err := natsgrant.DaemonConsumers(c.spec.Project)
+	if err != nil {
+		return err
+	}
+	for _, split := range []bool{true, false} {
+		for _, row := range rows {
+			if !row.Intake || (row.StartsAfter != "") != split {
+				continue
+			}
+			config := jetstream.ConsumerConfig{Durable: row.Name, FilterSubject: row.Filter,
+				AckPolicy: jetstream.AckExplicitPolicy, AckWait: c.spec.AckWait}
+			if split {
+				before := rows[slices.IndexFunc(rows, func(other natsgrant.DaemonConsumer) bool { return other.Name == row.StartsAfter })]
+				if err := c.seedScopedLane(ctx, &config, before); err != nil {
+					return err
+				}
+			}
+			if err := c.openLane(ctx, config, row.Dispatch); err != nil {
+				return err
+			}
+			if row.MoveFailures {
+				if err := c.moveRankFailures(ctx, row); err != nil {
+					return err
+				}
+			}
+		}
+	}
+	return nil
+}
+
+func (c *Consumers) seedScopedLane(ctx context.Context, config *jetstream.ConsumerConfig, predecessor natsgrant.DaemonConsumer) error {
+	_, err := c.infoAtOpen(ctx, config.Durable)
+	switch {
+	case err == nil, errors.Is(err, errSelectedConsumerMissing):
+		return nil
+	case errors.Is(err, errNoConsumerSelection), errors.Is(err, jetstream.ErrConsumerNotFound):
+	default:
+		return fmt.Errorf("read %s before seeding its cursor: %w", config.Durable, err)
+	}
+	before, err := c.infoAtOpen(ctx, predecessor.Name)
+	switch {
+	case err == nil:
+		start := before.AckFloor.Stream + 1
+		if predecessor.Dispatch && before.Config.FilterSubject == predecessor.Filter {
+			start = 1
+		}
+		config.DeliverPolicy, config.OptStartSeq = jetstream.DeliverByStartSequencePolicy, start
+	case errors.Is(err, errSelectedConsumerMissing):
+		config.DeliverPolicy, config.OptStartSeq = jetstream.DeliverByStartSequencePolicy, 1
+	case errors.Is(err, errNoConsumerSelection), errors.Is(err, jetstream.ErrConsumerNotFound):
+	default:
+		return fmt.Errorf("read %s before opening %s: %w", predecessor.Name, config.Durable, err)
+	}
+	return nil
+}
+
+func (c *Consumers) infoAtOpen(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
+	if c.spec.Names != consumernames.ModeFixed {
+		return c.names.info(ctx, name)
+	}
+	return readEachTry(ctx, c.spec.Clock, func(ctx context.Context) (*jetstream.ConsumerInfo, error) { return c.names.info(ctx, name) })
+}
+
+func (c *Consumers) moveRankFailures(ctx context.Context, row natsgrant.DaemonConsumer) error {
+	pattern := "^" + strings.ReplaceAll(regexp.QuoteMeta(row.Filter), `\*`, `[^.]+`) + "$"
+	if err := store.Transact(ctx, c.pool, func(ctx context.Context, tx pgx.Tx) error {
+		return record.NewStore().MoveOpenIntakeFailures(ctx, tx, c.spec.Project, row.StartsAfter, row.Name, pattern, c.created)
+	}); err != nil {
+		return err
+	}
+	return readRemadeFailures(ctx, c.pool, c.spec.Project, row.Name, c.remade)
+}
+
+func (c *Consumers) replaceLane(name string, consumer jetstream.Consumer) {
+	for i := range c.lanes {
+		if c.lanes[i].progress.name == name {
+			c.lanes[i].consumer = consumer
+			return
+		}
+	}
+}
+
+++++++ osnrsokx d22ce682 "refactor(daemon): one loop opens every consumer, and each read of one asks again"
func (c *Consumers) openLane(ctx context.Context, config jetstream.ConsumerConfig, dispatch bool) error {
	consumer, err := c.names.open(ctx, config, config.Durable == githubConsumerName(c.spec.Project))
	if err != nil {
		return fmt.Errorf("open the %s durable consumer: %w", config.Durable, err)
	}
	c.lanes = append(c.lanes, intakeLane{
		consumer: consumer, progress: newConsumerProgress(config.Durable), dispatch: dispatch,
	})
	return nil
}

// openLanes opens a consumer for each intake row of the daemon's grant. A scoped daemon opens one
// for each row, and first those that start where another ends. Any other daemon opens the rows that
// start on their own, with the filters of its Dispatch and GitHub consumers.
func (c *Consumers) openLanes(ctx context.Context, dispatch, github jetstream.ConsumerConfig) error {
	rows, err := natsgrant.DaemonConsumers(c.spec.Project)
	if err != nil {
		return err
	}
	for _, split := range []bool{true, false} {
		for _, row := range rows {
			if !row.Intake || (row.StartsAfter != "") != split || split && !c.spec.Scoped {
				continue
			}
			config := jetstream.ConsumerConfig{Durable: row.Name, FilterSubject: row.Filter,
				AckPolicy: jetstream.AckExplicitPolicy, AckWait: c.spec.AckWait}
			switch {
			case split:
				before := rows[slices.IndexFunc(rows, func(other natsgrant.DaemonConsumer) bool { return other.Name == row.StartsAfter })]
				if err := c.seedScopedLane(ctx, &config, before); err != nil {
					return err
				}
			case c.spec.Scoped:
			case row.Name == dispatch.Durable:
				config = dispatch
			case row.Name == github.Durable:
				config = github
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
	_, err := c.names.info(ctx, config.Durable)
	switch {
	case err == nil, errors.Is(err, errSelectedConsumerMissing):
		return nil
	case errors.Is(err, errNoConsumerSelection), errors.Is(err, jetstream.ErrConsumerNotFound):
	default:
		return fmt.Errorf("read %s before seeding its cursor: %w", config.Durable, err)
	}
	before, err := c.names.info(ctx, predecessor.Name)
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

>>>>>>> conflict 2 of 5 ends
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
	return js.Stream(ctx, notificationStream)
}

func (c *Consumers) Close() {
	if c != nil && c.names != nil {
		c.names.close()
	}
}

func (c *Consumers) open(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	return c.names.open(ctx, config, false)
}

func (c *Consumers) consumerInfo(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	info, err := c.names.info(ctx, name)
	if errors.Is(err, errNoConsumerSelection) {
		c.spec.Logger.Error(nameNotSettledLine, "consumer", name, "physical", "", "op", string(consumernames.OperationSelect), "error", err.Error())
	}
	return info, err
}

const previousConsumerDeleteBound = 2 * time.Second

func deletePreviousConsumers(ctx context.Context, stream jetstream.Stream, spec ConsumerSpec) {
	for _, name := range previousConsumerNames(spec.Project) {
		deleting, cancel := context.WithTimeout(ctx, previousConsumerDeleteBound)
		err := stream.DeleteConsumer(deleting, name)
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
	dispatch, err := c.open(ctx, config)
	if err != nil {
		return fmt.Errorf("update the Dispatch durable consumer's rank projects: %w", err)
	}
	c.replaceLane(config.Durable, dispatch)
	return nil
}

func githubConsumerConfig(spec ConsumerSpec, repositories []ghrepo.Repository) jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:        githubConsumerName(spec.Project),
		FilterSubjects: githubFilters(repositories),
		AckPolicy:      jetstream.AckExplicitPolicy,
		AckWait:        spec.AckWait,
	}
}

func (c *Consumers) SetRepositories(ctx context.Context, repositories []ghrepo.Repository) error {
	if slices.ContainsFunc(repositories, ghrepo.Repository.IsZero) {
		return fmt.Errorf("GitHub intake cannot hear a zero repository")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.spec.Scoped {
		c.repos = slices.Clone(repositories)
		c.githubTopics = githubConsumerConfig(c.spec, repositories).FilterSubjects
		return nil
	}
	github, err := c.open(ctx, githubConsumerConfig(c.spec, repositories))
	if err != nil {
		return fmt.Errorf("update the GitHub durable consumer's repositories: %w", err)
	}
	c.repos = slices.Clone(repositories)
	c.replaceLane(githubConsumerName(c.spec.Project), github)
	return nil
}

func (c *Consumers) repositories() []ghrepo.Repository {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.repos
}

func (c *Consumers) Records() Records {
	return Records{Pool: c.pool, Spec: c.spec, Repositories: c.repositories, links: c.links, created: c.created}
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
		switch {
		case fault.NATS(fault.NATSConsumerGet, err).Class == fault.Gone:
		case err != nil:
			return nil, err
		case consumerHolds(stored.CachedInfo().Config, config):
			return stored, nil
		}
	}
}

func consumerHolds(stored, written jetstream.ConsumerConfig) bool {
<<<<<<< conflict 3 of 5
%%%%%%% diff from: munuwmuv 3503f5d0, rtrrnymk 517786ed
\\\\\\\        to: wxlkvwxt 75223ff3 "merge: main with #15350, which acts on each answer of the role service"
-	return stored.Durable == written.Durable && slices.Equal(filtersOf(stored), filtersOf(written)) &&
+	return stored.Durable == written.Durable && stored.FilterSubject == written.FilterSubject &&
+		slices.Equal(filtersOf(stored), filtersOf(written)) &&
+++++++ osnrsokx d22ce682 "refactor(daemon): one loop opens every consumer, and each read of one asks again"
	return stored.Durable == written.Durable && stored.FilterSubject == written.FilterSubject &&
		slices.Equal(slices.Sorted(slices.Values(consumerFilters(stored))), slices.Sorted(slices.Values(consumerFilters(written)))) &&
>>>>>>> conflict 3 of 5 ends
		stored.AckPolicy == written.AckPolicy && stored.AckWait == written.AckWait &&
		stored.DeliverPolicy == written.DeliverPolicy && stored.OptStartSeq == written.OptStartSeq &&
		sameTime(stored.OptStartTime, written.OptStartTime)
}

func sameTime(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}

func openConsumer(ctx context.Context, js jetstream.JetStream, stream jetstream.Stream, pool store.TxPool, spec ConsumerSpec, remade *remadeFailures, config jetstream.ConsumerConfig, checkExistingGap bool) (jetstream.Consumer, error) {
	existing, err := readEachTry(ctx, spec.Clock, func(ctx context.Context) (jetstream.Consumer, error) { return stream.Consumer(ctx, config.Durable) })
	if fault.NATS(fault.NATSConsumerGet, err).Class == fault.Gone {
		return createConsumer(ctx, js, stream, pool, spec, remade, config)
	}
	if err != nil {
		return nil, err
	}
	if checkExistingGap && spec.GitHubGap != nil && config.Durable == githubConsumerName(spec.Project) {
		if err := recoverExistingGitHubGap(ctx, spec.Clock, js, pool, config.Durable, existing.CachedInfo(), spec.GitHubGap); err != nil {
			return nil, err
		}
	}
	created := existing.CachedInfo().Config
	config.DeliverPolicy, config.OptStartSeq, config.OptStartTime = created.DeliverPolicy, created.OptStartSeq, created.OptStartTime
	return writeEachTry(ctx, spec.Clock, stream, config, func(ctx context.Context) (jetstream.Consumer, error) { return stream.UpdateConsumer(ctx, config) })
}

func recoverExistingGitHubGap(ctx context.Context, clk Clock, js jetstream.JetStream, pool store.TxPool, durable string, info *jetstream.ConsumerInfo, recoverReads func(context.Context) error) error {
	position, stored, err := storedStreamTime(ctx, pool, durable)
	if err != nil {
		return err
	}
	fresh, err := readEachTry(ctx, clk, func(ctx context.Context) (jetstream.Stream, error) { return readNotificationStream(ctx, js) })
	if err != nil {
		return fmt.Errorf("read %s retention before opening %s: %w", notificationStream, durable, err)
	}
	retained := fresh.CachedInfo().State
	floor := info.AckFloor.Stream
	if start := info.Config.OptStartSeq; start > 0 && start-1 > floor {
		floor = start - 1
	}
	hasPosition := floor != 0 || !retained.FirstTime.IsZero() && info.Created.Before(retained.FirstTime)
	pastFloor := hasPosition && retained.FirstSeq > 1 && floor < retained.FirstSeq-1
	pastStored := stored && position.Before(retained.FirstTime.Truncate(time.Microsecond))
	if pastFloor || pastStored {
		if err := recoverReads(ctx); err != nil {
			return fmt.Errorf("record reads owed by GitHub consumer %s after a gap: %w", durable, err)
		}
	}
	return nil
}

func createConsumer(ctx context.Context, js jetstream.JetStream, stream jetstream.Stream, pool store.TxPool, spec ConsumerSpec, remade *remadeFailures, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	logger := spec.Logger
	start, stored, err := storedStreamTime(ctx, pool, config.Durable)
	if err != nil {
		return nil, err
	}
	if !stored {
		if config.OptStartSeq == 0 {
			if err := spec.beforeGitHubGap(ctx, config.Durable); err != nil {
				return nil, err
			}
			config.DeliverPolicy = jetstream.DeliverNewPolicy
		}
		consumer, err := writeEachTry(ctx, spec.Clock, stream, config, func(ctx context.Context) (jetstream.Consumer, error) { return stream.CreateConsumer(ctx, config) })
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
	if gap {
		if err := spec.beforeGitHubGap(ctx, config.Durable); err != nil {
			return nil, err
		}
	}
	config.DeliverPolicy, config.OptStartTime, config.OptStartSeq = jetstream.DeliverByStartTimePolicy, &start, 0
	consumer, err := writeEachTry(ctx, spec.Clock, stream, config, func(ctx context.Context) (jetstream.Consumer, error) { return stream.CreateConsumer(ctx, config) })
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
	if spec.DispatchGap != nil && durable == dispatchConsumerName(spec.Project) {
		spec.DispatchGap()
	}
}

func (spec ConsumerSpec) beforeGitHubGap(ctx context.Context, durable string) error {
	if spec.GitHubGap != nil && durable == githubConsumerName(spec.Project) {
		return spec.GitHubGap(ctx)
	}
	return nil
}

// DispatchTarget is the reconcile target. A scoped daemon's Dispatch lanes each read one filter,
// and a filtered consumer never acknowledges a message on another filter, so its target is the
// last message stored on those filters: a later message of another project or family must not
// hold the reconcile. It reads each lane's last message through the lane's probe, as the scoped
// grant allows no stored-message read.
func (c *Consumers) DispatchTarget(ctx context.Context) (int64, error) {
	if !c.spec.Scoped {
		stream, err := readNotificationStream(ctx, c.js)
		if err != nil {
			return 0, fmt.Errorf("read notification stream info: %w", err)
		}
		return int64(stream.CachedInfo().State.LastSeq), nil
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

func (c *Consumers) DispatchPosition(ctx context.Context) (DispatchConsumerPosition, error) {
	return c.dispatchPosition(ctx, false)
}

// ReconcilePosition treats an idle count the store could not confirm as not idle.
func (c *Consumers) ReconcilePosition(ctx context.Context) (DispatchConsumerPosition, error) {
	return c.dispatchPosition(ctx, true)
}

func (c *Consumers) dispatchPosition(ctx context.Context, reconcile bool) (DispatchConsumerPosition, error) {
	if !c.spec.Scoped {
		return c.dispatchLanePosition(ctx, dispatchConsumerName(c.spec.Project), reconcile)
	}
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
	if c.spec.Scoped && !position.Idle {
		return c.busyLanePosition(ctx, position, info)
	}
	if unconfirmed != nil {
		if reconcile {
			position.Idle = false
			c.spec.Logger.Warn("intake: the Dispatch consumer's next stored message could not be read, so a reconcile reads the consumer as not idle and holds the keys its listing shows behind their log"+c.positionReadDetail(),
				"consumer", name, "error", unconfirmed)
		} else if c.spec.Scoped {
			position.Idle = false
			c.spec.Logger.Warn("intake: the scoped Dispatch probe did not confirm idle",
				"consumer", name, "error", unconfirmed)
		} else {
			c.spec.Logger.Warn("intake: the Dispatch consumer's next stored message could not be read, so its idle is its own count alone, which can miss a message the server stored and has not counted yet"+c.positionReadDetail(),
				"consumer", name, "error", unconfirmed)
		}
	}
	return position, nil
}

func (c *Consumers) busyLanePosition(ctx context.Context, position DispatchConsumerPosition, info *jetstream.ConsumerInfo) (DispatchConsumerPosition, error) {
	read, cancel := c.spec.Clock.WithTimeout(ctx, c.storedReadBound())
	defer cancel()
	first, err := c.firstStoredAfter(read, info, info.AckFloor.Stream)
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

func (c *Consumers) positionReadDetail() string {
	if c.spec.Scoped {
		return ""
	}
	return "; the read's bound passed, on a loaded NATS server or because the daemon's NATS user lacks $JS.API.STREAM.MSG.GET." + notificationStream
}

type GitHubCatchUp struct {
	CaughtUp bool
	Waiting  uint64
}

func (c *Consumers) GitHubCaughtUp(ctx context.Context, through int64) (GitHubCatchUp, error) {
	position, waiting, info, unconfirmed, err := c.consumerPosition(ctx, githubConsumerName(c.spec.Project), "GitHub")
	if err != nil {
		return GitHubCatchUp{}, err
	}
	if unconfirmed != nil {
		position.Idle = false
	}
	if position.Reached(through) {
		return GitHubCatchUp{CaughtUp: true, Waiting: waiting}, nil
	}
	read, cancel := context.WithTimeout(ctx, c.storedReadBound())
	defer cancel()
	first, err := c.firstStoredAfter(read, info, info.AckFloor.Stream)
	if err != nil {
		return GitHubCatchUp{Waiting: waiting}, fmt.Errorf("read the GitHub consumer's first message after its ack floor: %w", err)
	}
	return GitHubCatchUp{CaughtUp: first == nil || int64(first.Sequence) > through, Waiting: waiting}, nil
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
	read, cancel := c.spec.Clock.WithTimeout(ctx, c.storedReadBound())
	defer cancel()
	stored, err := c.firstStoredAfter(read, info, info.Delivered.Stream)
	if err != nil {
		if ctx.Err() != nil {
			return DispatchConsumerPosition{}, 0, nil, nil, fmt.Errorf("read the %s consumer's next stored message: %w", label, err)
		}
		return position, waiting, info, err, nil
	}
	position.Idle = stored == nil
	return position, waiting, info, nil, nil
}

func (c *Consumers) storedReadBound() time.Duration {
	if c.spec.Scoped {
		return scopedProbeReadBound
	}
	return consumerOldestBound
}

type Clock interface {
	Now() time.Time
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

const (
	consumerLagBound = 2 * time.Second

	consumerOldestBound = time.Second

	consumerOldestReads = 8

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
	if metadata == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.held[metadata.Sequence.Stream] = metadata.Timestamp.UTC()
}

func (p *consumerProgress) settle(metadata *jetstream.MsgMetadata, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.handled = at
	if metadata != nil {
		delete(p.held, metadata.Sequence.Stream)
	}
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
	lags := make([]ConsumerLag, len(c.lanes))
	var reads sync.WaitGroup
	for i := range c.lanes {
		progress := c.lanes[i].progress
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
	if fault.NATS(fault.NATSMessageGet, err).Class == fault.Gone {
		return time.Time{}, errOldestNotHeld
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read the oldest waiting message: %w", err)
	}
	if !slices.ContainsFunc(consumerFilters(info.Config), func(filter string) bool { return filterTakes(filter, message.Subject) }) {
		return time.Time{}, errOldestNotHeld
	}
	return message.Time, nil
}

func consumerFilters(config jetstream.ConsumerConfig) []string {
	filters := slices.Clone(config.FilterSubjects)
	if config.FilterSubject != "" {
		filters = append(filters, config.FilterSubject)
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

func (c *Consumers) firstStoredAfter(ctx context.Context, info *jetstream.ConsumerInfo, after uint64) (*jetstream.RawStreamMsg, error) {
<<<<<<< conflict 4 of 5
%%%%%%% diff from: munuwmuv 3503f5d0, rtrrnymk 517786ed
\\\\\\\        to: wxlkvwxt 75223ff3 "merge: main with #15350, which acts on each answer of the role service"
+	if c.spec.Scoped {
+		return c.scopedReads.firstStoredAfter(ctx, c.js, info, after)
+	}
 	filters := consumerFilters(info)
+++++++ osnrsokx d22ce682 "refactor(daemon): one loop opens every consumer, and each read of one asks again"
	if c.spec.Scoped {
		return c.scopedReads.firstStoredAfter(ctx, c.js, info, after)
	}
	filters := consumerFilters(info.Config)
>>>>>>> conflict 4 of 5 ends
	var (
		mu     sync.Mutex
		first  *jetstream.RawStreamMsg
		failed error
	)
	stream := c.stream
	group, reading := errgroup.WithContext(ctx)
	group.SetLimit(consumerOldestReads)
	for _, filter := range filters {
		group.Go(func() error {
			message, err := stream.GetMsg(reading, after+1, jetstream.WithGetMsgSubject(filter))
			if fault.NATS(fault.NATSMessageGet, err).Class == fault.Gone {
				return nil
			}
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err != nil:
				if failed == nil {
					failed = err
				}
			case first == nil || message.Sequence < first.Sequence:
				first = message
			}
			if first != nil && first.Sequence == after+1 {
				return errFirstStoredFound
			}
			return nil
		})
	}
	_ = group.Wait()
	switch {
	case first != nil && first.Sequence == after+1:
		return first, nil
	case failed != nil:
		return nil, failed
	}
	return first, nil
}

var errFirstStoredFound = errors.New("the first stored message was found")

func (c *Consumers) Run(ctx context.Context, handlers ...Handler) error {
	group, consumeContext := errgroup.WithContext(ctx)
	c.mu.Lock()
	for _, lane := range c.lanes {
		group.Go(func() error {
			return c.consumeConsumer(consumeContext, lane.consumer, lane.progress, handlers)
		})
	}
	c.mu.Unlock()
	group.Go(func() error {
		return c.sweepFailures(consumeContext)
	})
	group.Go(func() error {
		return c.sweepKeptFacts(consumeContext)
	})
	group.Go(func() error { return c.names.watch(consumeContext) })
	return group.Wait()
}

func (c *Consumers) consumeConsumer(ctx context.Context, consumer jetstream.Consumer, progress *consumerProgress, handlers []Handler) error {
	lag := &lagWatch{consumer: progress.name, logger: c.spec.Logger, now: c.spec.Clock.Now}
	names := &issueNames{}
	refused := NewRecentKeys[string](DroppedSettlementsKept)
	applied := newAppliedEvents()
	filter := consumer.CachedInfo().Config.FilterSubject
	consuming, err := consumer.Consume(func(message jetstream.Msg) {
		metadata, err := message.Metadata()
		if err != nil {
			metadata = nil
		}
		lag.observe(message, metadata)
		progress.hold(metadata)
		subject := message.Subject()
		inFilter := !c.spec.Scoped || metadata == nil || metadata.NumDelivered < 2 || filterTakes(filter, subject)
		repositories, wanted := c.deliveryScope(subject)
		run := consumerRun{spec: c.spec, repositories: repositories, links: c.links, pool: c.pool, maxAge: c.maxAge, created: c.created, names: names,
			remade: c.remade, refused: refused, applied: applied}
		handle := consumeMessage
		if !inFilter || !wanted {
			handle = skipMessage
		}
		if handle(ctx, message, metadata, run, handlers) {
			progress.settle(metadata, c.spec.Clock.Now())
		}
	}, jetstream.PullMaxMessages(consumerFetchBatch))
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		consuming.Stop()
		<-consuming.Closed()
		return nil
	case <-consuming.Closed():
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("durable consumer %s stopped unexpectedly", consumer.CachedInfo().Name)
	}
}

func (c *Consumers) deliveryScope(subject string) ([]ghrepo.Repository, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.spec.Scoped {
		return c.repos, true
	}
	subject = intakeSubject(c.spec.Project, subject)
	var topics []string
	switch {
	case strings.HasPrefix(subject, githubSubjectPrefix):
		topics = c.githubTopics
	case strings.HasPrefix(subject, "notifications.dispatch."):
		topics = c.dispatchTopics
	default:
		return c.repos, true
	}
	return c.repos, slices.ContainsFunc(topics, func(filter string) bool { return filterTakes(filter, subject) })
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

const unreadFieldLine = "unreadable field taken as absent"

type SettlementIdentity struct {
	Repo       string
	Number     int
	Head       string
	Generation int64
	Snapshot   string
}

func (c PullRequestChecks) Identity() SettlementIdentity {
	return SettlementIdentity{Repo: c.Repo, Number: c.Number, Head: c.HeadSHA, Generation: c.Generation, Snapshot: c.Snapshot}
}

func (s SettlementIdentity) Attributes() []any {
	return []any{"repo", s.Repo, "number", s.Number, "head", s.Head, "generation", s.Generation, "snapshot", s.Snapshot}
}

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
	if metadata == nil || metadata.NumDelivered > 1 {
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
		nakResolve(run.spec, message, deliveredCount(metadata), "",
			nakOutcome("delete the open failure of a message the intake no longer follows", "nak a message the intake no longer follows", err))
		return false
	}
	return acknowledged(ctx, message, metadata, run, mayHaveFailed, true)
}

func consumeMessage(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, run consumerRun, handlers []Handler) bool {
	spec := run.spec
	decoded, err := decodeDelivery(message.Subject(), message.Headers(), message.Data(), spec.Project, run.repositories, run.links, spec.RankWatch)
	if err != nil {
		return run.undecodable(ctx, message, metadata, err)
	}

	if decoded.Source != "dispatch" || decoded.Fact == nil {
		for _, field := range decoded.Unread {
			logMessage(spec.Logger, slog.LevelWarn, unreadFieldLine, message, "event_id", decoded.EventID, "field", field)
		}
	}

	if decoded.Refused != nil && run.refused.Add(decoded.EventID) {
		attributes := append([]any{"event_id", decoded.EventID, "reason", decoded.Refused.reason}, decoded.Refused.settlement.attributes()...)
		logMessage(spec.Logger, slog.LevelWarn, "intake: a checks settlement was dropped: the decoder refused it", message, attributes...)
	}

	if foreign := decoded.ForeignHead; foreign != nil {
		level := slog.LevelInfo
		if foreign.headRepo == "" {
			level = slog.LevelWarn
		}
		logMessage(spec.Logger, level, "intake: a pull request on an issue's branch was dropped: its head is not in the event's repository", message,
			"event_id", decoded.EventID, "branch", foreign.branch, "head_repo", foreign.headRepo)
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
	if metadata != nil && metadata.NumDelivered >= 2 {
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
		logDuplicate(log, decoded, consumerOf(metadata), deliveredCount(metadata))
		return acknowledged(ctx, message, metadata, run, mayHaveFailed, true)
	}
	started := time.Now()
	outcome := handleMessage(run.streamMessage(work, message, metadata), log, position, spec, run.pool, decoded, handlers)
	took := time.Since(started)
	stop()

	outlived := outcome.kind != outcomeNak && took > spec.AckWait

	cut := outcome.kind == outcomeNak && ctx.Err() == nil && errors.Is(work.Err(), context.DeadlineExceeded)
	if outlived || cut {
		if outlived {
			logMessage(spec.Logger, slog.LevelInfo, "an intake fact outlived its acknowledgement window and was held in progress while it ran", message,
				"consumer", consumerOf(metadata), "event_id", decoded.EventID, "delivered", deliveredCount(metadata), "took", took)
		}
		if cut {
			logMessage(spec.Logger, slog.LevelWarn, "an intake handler outran its limit and was cut", message,
				"consumer", consumerOf(metadata), "event_id", decoded.EventID, "fact", fmt.Sprintf("%T", decoded.Fact), "limit", spec.HandlerLimit)
		}
	}

	switch outcome.kind {
	case outcomeNak:

		return run.failed(ctx, message, metadata, decoded, outcome)
	case outcomeApplied:
		run.remember(metadata, decoded)
		return acknowledged(ctx, message, metadata, run, mayHaveFailed, true)
	case outcomeNotStored:
		return acknowledged(ctx, message, metadata, run, mayHaveFailed, true)
	case outcomeDuplicate:
		run.remember(metadata, decoded)
		logDuplicate(log, decoded, consumerOf(metadata), deliveredCount(metadata))
		return acknowledged(ctx, message, metadata, run, mayHaveFailed, true)
	default:
		return acknowledged(ctx, message, metadata, run, mayHaveFailed, false)
	}
}

func acknowledged(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, run consumerRun, mayHaveFailed, deleted bool) bool {
	if !ackMessage(run.spec.Logger, message) {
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
	}

	recorded, err := recordedPullRequest(work, spec, pool, decoded.Fact)
	if err != nil {
		return nakOutcome("read whether the pull request is recorded", "nak the pull request read", err)
	}
	if !recorded {
		if _, keeps := streamMessageOf(work); !keeps {
			log(slog.LevelDebug, "a review of a pull request the daemon does not record, with no stream position, is acknowledged without a fact transaction",
				"event_id", decoded.EventID)
			return ackOutcome()
		}
		work = context.WithValue(work, unresolvedReviewKey{}, true)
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
	if recorded {
		fact, err := resolveReviewPermission(work, spec, decoded.Fact)
		if err != nil {
			return nakOutcome("read the reviewer's repository permission", "nak the reviewer's permission read", err)
		}
		decoded.Fact = fact
	}

	result, err := ApplyFact(withStreamPosition(work, position), pool, decoded.Source, decoded.EventID, decoded.Fact, handlers...)
	if err != nil {
		return nakOutcome("retryable intake processing failure", "nak intake processing failure", err)
	}

	if result.Duplicate {
		return duplicateOutcome()
	}

	if result.OutdatedBy != 0 {
		issue, _ := decoded.Fact.(DispatchIssue)
		log(slog.LevelInfo, OutdatedIssueFactLine,
			"event_id", decoded.EventID, "issue", issue.Key, "seq", issue.Seq, "applied", result.OutdatedBy)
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
	_, projectUpdate := decoded.Fact.(ProjectUpdated)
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
	case ProjectUpdated:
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
	case ProjectUpdated, ForeignIssue:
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

func consumerOf(metadata *jetstream.MsgMetadata) string {
	if metadata == nil {
		return ""
	}
	return metadata.Consumer
}

func recordedPullRequest(ctx context.Context, spec ConsumerSpec, pool store.TxPool, fact Fact) (bool, error) {
	review, ok := fact.(PullRequestReview)
	if !ok {
		return true, nil
	}
	repo, number := review.Repo, review.Number
	read, cancel := context.WithTimeout(ctx, spec.AckWait)
	defer cancel()
	return ghrepo.Under(spec.Renames, repo, func(name string) (bool, error) {
		return store.ReadOnly(read, pool, fmt.Sprintf("read whether %s#%d is recorded", name, number), func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return record.PullRequestRecorded(ctx, tx, name, number)
		})
	})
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

func resolveReviewPermission(ctx context.Context, spec ConsumerSpec, fact Fact) (Fact, error) {
	review, ok := fact.(PullRequestReview)
	if !ok {
		return fact, nil
	}
	read, cancel := context.WithTimeout(ctx, spec.AckWait)
	defer cancel()
	review, err := ResolveAuthorCanWrite(read, review, spec.ReviewPermission)
	if err != nil {
		return nil, err
	}
	return review, nil
}

func ResolveAuthorCanWrite(ctx context.Context, review PullRequestReview, permission func(context.Context, PullRequestReview) (bool, error)) (PullRequestReview, error) {
	if permission == nil || review.Author == "" || !review.Decides() && !strings.EqualFold(review.State, "dismissed") {
		return review, nil
	}
	canWrite, err := permission(ctx, review)
	if err != nil {
		return review, err
	}
	review.AuthorCanWrite = canWrite
	return review, nil
}

func nakResolve(spec ConsumerSpec, message jetstream.Msg, delivered uint64, eventID string, outcome messageOutcome) {
	delay, waiting := retryDelay(delivered, spec, outcome.err)
	level, what := slog.LevelWarn, outcome.what
	if waiting {
		level, what = slog.LevelInfo, "an intake fact waits and is applied again after its delay"
	}
	logMessage(spec.Logger, level, what, message, "event_id", eventID, "retry_in", delay, "delivered", delivered, "error", outcome.err)
	if nakErr := message.NakWithDelay(delay); nakErr != nil {
		logMessage(spec.Logger, slog.LevelError, outcome.nakWhat, message, "event_id", eventID, "error", nakErr)
	}
}

func ackMessage(logger *slog.Logger, message jetstream.Msg) bool {
	if err := message.Ack(); err != nil {
		logMessage(logger, slog.LevelError, "ack intake message", message, "error", err)
		return false
	}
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
	if slices.ContainsFunc(spec.Repositories, ghrepo.Repository.IsZero) {
		return ConsumerSpec{}, fmt.Errorf("intake consumer repository is required")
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

const githubHearsNoRepository = "notifications.github.-.-"

func githubFilters(repositories []ghrepo.Repository) []string {
	if len(repositories) == 0 {
		return []string{githubHearsNoRepository}
	}
	var filters []string
	for _, repo := range repositories {
		prefix := GitHubRepositoryPrefix(repo)
		filters = append(filters, subjectforms.GithubFiltersWithoutNamedOnly(prefix)...)
		filters = append(filters, prefix+"."+subjectforms.GithubEventStreamsKind+".>")
	}
	return filters
}

func GitHubRepositoryPrefix(repo ghrepo.Repository) string {
	return "notifications.github." + strings.ReplaceAll(repo.Owner(), ".", "_") + "." + strings.ReplaceAll(repo.Name(), ".", "_")
}

func dispatchConsumerName(project string) string {
	return consumernames.DaemonConsumerName(project, consumernames.DaemonDispatch)
}

func githubConsumerName(project string) string {
<<<<<<< conflict 5 of 5
+++++++ wxlkvwxt 75223ff3 "merge: main with #15350, which acts on each answer of the role service"
	return consumernames.DaemonConsumerName(project, consumernames.DaemonGitHub)
}

func WakeConsumerName(project string) string {
	return consumernames.DaemonConsumerName(project, consumernames.DaemonWake)
}

func keptConsumerName(project string) string {
	return consumernames.DaemonConsumerName(project, consumernames.DaemonKept)
%%%%%%% diff from: munuwmuv 3503f5d0, rtrrnymk 517786ed
\\\\\\\        to: osnrsokx d22ce682 "refactor(daemon): one loop opens every consumer, and each read of one asks again"
-	return "legion-go-" + project + "-github"
-}
-
-func WakeConsumerName(project string) string {
-	return "legion-go-" + project + "-wake"
-}
-
-func keptConsumerName(project string) string {
-	return "legion-go-" + project + "-kept"
+	return consumernames.DaemonConsumerName(project, consumernames.DaemonGitHub)
>>>>>>> conflict 5 of 5 ends
}

func previousConsumerNames(project string) []string {
	return natsgrant.DaemonEarlierConsumers(project)
}
