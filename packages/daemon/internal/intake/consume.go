package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const notificationStream = "ENVOY_NOTIFICATIONS"

const (
	defaultAckWait      = 30 * time.Second
	defaultNakDelay     = 30 * time.Second
	defaultHandlerLimit = 10 * time.Minute
	consumerFetchBatch  = 1
)

const boundedReadsPerFact = 2

// HandlerLimitCeiling is the derived limit above which a wedged handler's message no longer
// returns to the stream within one operator's look, which is what the limit is for. Nothing
// refuses a configuration whose window derives a limit above it; the daemon's boot line and
// `legion config check` say so instead (daemon.IntakeHandlerLimitLine), which is why it
// is exported.
const HandlerLimitCeiling = time.Hour

// WindowsPerLimit is how many acknowledgement windows HandlerLimitFor gives one fact's handling:
// one for each bounded read a fact may make (boundedReadsPerFact) and one more for the part
// nothing bounds. It is exported because the floor's sentence for the limit says what this window
// alone would derive, which is this many of it (daemon.IntakeHandlerLimitLine). A copy of the
// number written there by hand would go on printing the old one at every boot after a read was
// added here, once the limit rows that the change fails had been brought up to date.
const WindowsPerLimit = boundedReadsPerFact + 1

// HandlerLimitFor is the limit a caller that sets no HandlerLimit gets for a given AckWait:
// WindowsPerLimit * ackWait, floored at defaultHandlerLimit — derived true only when the window
// lifted the limit above that floor. boundedReadsPerFact of those windows are the bounded reads
// one fact may make, each of which handleMessage bounds at ackWait; the one window more is for
// what nothing bounds, ApplyFact's wait on the one advisory lock plus the transaction itself.
// So the bounded reads never take more than two thirds of the limit.
//
// That one window of headroom is a judgement, and what it is a judgement about is the lock wait:
// ApplyFact's wait on the project barrier (treelock) cannot be derived from the window at all,
// because Run works three durable consumers at once and the daemon's own lifecycle writes take the
// same barrier, so what a fact waits for is what else is applying, not how
// long a read is given. The limit therefore states a share — a third of it left for the
// unbounded part — instead of a duration.
//
// The floor is there so that every window at or below 3m20s keeps the ten minutes this daemon has
// always had, which leaves the default configuration unchanged. An
// ackWait of zero or less, which normalizedSpec has defaulted away before it asks, derives a
// bound at or below zero and so yields the floor too.
func HandlerLimitFor(ackWait time.Duration) (limit time.Duration, derived bool) {
	bound := WindowsPerLimit * ackWait
	return max(bound, defaultHandlerLimit), bound > defaultHandlerLimit
}

// ConsumerSpec is the caller-supplied durable-consumer configuration. The daemon owns its project
// and the repositories GitHub intake hears at boot (SetRepositories changes them at runtime);
// intake owns only the fixed stream and consumer identities.
type ConsumerSpec struct {
	Project                  string
	Repositories             []ghrepo.Repository
	RankWatch                func(key string, blockers []string) bool
	Renames                  ghrepo.Renames
	WatchedWorkflows         []config.WatchedWorkflow
	watched                  watchedRuns
	Alerts                   *alertline.Route
	WatchedRunReplaced       func(ctx context.Context, run WatchedRun) (bool, error)
	AckWait                  time.Duration
	NakDelay                 time.Duration
	NakDelayCap              time.Duration
	GiveUpDeliveries         int
	GiveUpAfter              time.Duration
	RetentionMargin          time.Duration
	WakeOutbox               func(issue string, kind record.OutboxKind)
	DispatchGivenUp          func(issue string)
	DispatchGap              func()
	HandlerLimit             time.Duration
	Logger                   *slog.Logger
	Clock                    Clock
	ReviewPermission         func(ctx context.Context, review PullRequestReview) (bool, error)
	PrepareRepository        func(ctx context.Context, issue DispatchIssue) (DispatchIssue, error)
	PrepareArtifact          func(ctx context.Context, artifact DispatchArtifact) (DispatchArtifact, error)
	ReadDispatchEvent        func(ctx context.Context, key string, id int64) (json.RawMessage, bool, error)
	ReadDispatchProjectEvent func(ctx context.Context, project string, id int64) (json.RawMessage, bool, error)
	KeptSweepTicks           <-chan time.Time
	Names                    consumernames.Mode
	Connect                  func(ctx context.Context, name string) (*nats.Conn, error)
}

// RetryLater is an error that asks for the delivery to be nacked with a delay of After, whole, or
// of the nak delay its delivery count earns (nakDelay) when that is longer (retryDelay). The
// daemon's preparations return one when a fact must wait for something outside the daemon, such
// as GitHub's rate limit, a review App token GitHub has not yet accepted, or a repository mapping
// that is being read again (internal/daemon's repositories.go, review_body.go and
// review_permission.go). The workflow returns one, with Waiting set, when a listener's wake report
// finds its claim in a release that has not ended (workflow's listenerWakeInRelease).
//
// Waiting marks a retry that is expected rather than a failure: nakResolve logs it at INFO, and
// every other retry at WARN. A wait that lasts minutes would otherwise write a WARN line each
// delay, and those lines would hide the one WARN that says a wake was dropped. Its delay does
// not grow with the delivery count: it is After, or NakDelay when that is longer, at every
// delivery, so the fact is applied again as soon as the wait it names is over.
type RetryLater struct {
	After   time.Duration
	Waiting bool
	Err     error
}

func (r *RetryLater) Error() string { return r.Err.Error() }
func (r *RetryLater) Unwrap() error { return r.Err }

// Consumers are this project's three durable JetStream consumers, created before intake runs so a
// daemon whose stream is missing refuses to boot instead of booting with no intake. repos is the
// set GitHub intake hears and decodes, which SetRepositories replaces under mu; links is the
// decoder's index of the pull requests the issues link (linkIndex), which LoadLinks, ReplaceLinks
// and SetLinkHead change under its own lock. pool is the Postgres every fact is applied on and
// every consumer's position is kept in (consumer_positions).
// progress is, per durable consumer, what JetStream does not keep: when this daemon opened it and
// when it last handled a message (Lag). js is the JetStream they were opened on, where each read of
// the stream's info opens a handle of its own (DispatchTarget, createConsumer); stream is the
// handle every other call shares. maxAge is how long the stream keeps a message, its own MaxAge (0
// for ever), which the early give-up reads (retentionEnds). remade is the open failures of the
// consumers made again in this boot (remadeFailures). sweepEvery is the failure sweep's period,
// failureSweepEvery, which a test shortens.
type Consumers struct {
	spec     ConsumerSpec
	pool     store.TxPool
	js       jetstream.JetStream
	stream   jetstream.Stream
	dispatch jetstream.Consumer
	github   jetstream.Consumer
	wake     jetstream.Consumer
	names    consumerNaming

	progress struct{ dispatch, github, wake *consumerProgress }

	maxAge     time.Duration
	created    time.Time
	remade     *remadeFailures
	sweepEvery time.Duration

	mu    sync.Mutex
	repos []ghrepo.Repository
	links *linkIndex
}

type consumerNaming interface {
	open(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error)
	info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error)
	watch(ctx context.Context) error
	close()
}

// Pool is the pool the fresh names need of the one OpenConsumers opens on: the transactions facts
// are applied and positions kept in, and the read-only one a checkpoint is read in (store.TxPool,
// durableNames.missingRecord), and the one-statement reads and writes of the selection records
// outside any transaction (pgstore.Querier, durable_names.go). The fixed names need store.TxPool
// alone, since they read the cutover marker in a read-only transaction (refuseConvertedStore). The
// daemon's guarded pool (store.Pool) is a Pool.
type Pool interface {
	store.TxPool
	pgstore.Querier
}

// OpenConsumers creates or updates this project's Dispatch, GitHub and listener-wake durable
// consumers. A consumer created here for the first time starts at the next message, so a first
// daemon on a stream that already holds history (production keeps 72 hours of it) does not replay
// it into admission. Boot opens the consumers before it reads its Dispatch listing, so the listing
// covers the state before them and the consumers everything published since, including what lands
// while the listing is read. A consumer that exists keeps its position and the policy that created
// it, and takes the rest of this boot's configuration. A consumer that applied messages before and
// is now missing starts at the last one it applied (openConsumer). pool is required: it is where
// facts are applied, positions kept and the durables' names read. Both ReadDispatchEvent and
// ReadDispatchProjectEvent are required for read-back before a Dispatch fact applies. A missing
// reader is refused by name, before any consumer opens.
//
// On fresh names (ConsumerSpec.Names) each durable is the consumer its selection record selects,
// opened the same way but never under its fixed name: one the record does not select yet is
// created at a fresh name, at the next message for a new project, and one the record selects and
// the stream no longer holds is created again at the start the record proves, never by time
// (durable_names.go). Each boot writes each consumer's floor into its record. On fixed names the
// boot reads the cutover marker before any consumer call, and refuses a store the operator's
// convert has converted (refuseConvertedStore).
//
// Once the three are open, it deletes the consumers its earlier releases made for this project and
// this one no longer opens (deletePreviousConsumers, previousConsumerNames). A delete that fails,
// which a daemon whose NATS user lacks the grant for it meets at every start, is logged and does
// not stop the start. The deletes come after the opens, not before them: NATS keeps a refused
// delete as the connection's last error, and boot names that error as the cause of a failure of
// this call (natsauth.WithLastError), so a refusal sent before an open that then failed would be
// named as the open's cause. Nothing here fails after the deletes.
//
// A NATS server that can skip a message on a consumer filtering on a wildcard and a literal at the
// same token is refused before any consumer is opened, naming its version and the fixed releases
// (envoy's natsversion.ConnectedRefusal, the rule the listener refuses one by): the stream is the
// listener's, whose session consumers filter so and need such a server. The daemon's boot ends on
// the error.
// The version is decided on one the connection reports: a connection reconnecting or draining when
// the boot reaches this is looked at again, within ctx (the boot attempt's 30 s bootTimeout, the
// bound the stream lookup after this has), and is never read as a server of no version.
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

	consumers.dispatch, err = consumers.open(ctx, dispatchConsumerConfig(spec, nil))
	if err != nil {
		return nil, fmt.Errorf("open the Dispatch durable consumer: %w", err)
	}
	consumers.github, err = consumers.open(ctx, githubConsumerConfig(spec, spec.Repositories))
	if err != nil {
		return nil, fmt.Errorf("open the GitHub durable consumer: %w", err)
	}
	consumers.wake, err = consumers.open(ctx, jetstream.ConsumerConfig{
		Durable:       WakeConsumerName(spec.Project),
		FilterSubject: legionWakeSubject,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       spec.AckWait,
	})
	if err != nil {
		return nil, fmt.Errorf("open the listener wake durable consumer: %w", err)
	}
	now := spec.Clock.Now()
	consumers.progress.dispatch = &consumerProgress{name: dispatchConsumerName(spec.Project), opened: now}
	consumers.progress.github = &consumerProgress{name: githubConsumerName(spec.Project), opened: now}
	consumers.progress.wake = &consumerProgress{name: WakeConsumerName(spec.Project), opened: now}
	deletePreviousConsumers(ctx, stream, spec)
	opened = true
	return consumers, nil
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
	stream, err := js.Stream(ctx, notificationStream)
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

// Close closes the connections Consumers opened of its own: on fresh names, each generation's
// (ConsumerSpec.Connect). The daemon's own connection, the one OpenConsumers was handed, is the
// caller's. It may be called more than once, and from any goroutine.
func (c *Consumers) Close() {
	if c != nil && c.names != nil {
		c.names.close()
	}
}

func (c *Consumers) open(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	return c.names.open(ctx, config)
}

func (c *Consumers) consumerInfo(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	return c.names.info(ctx, name)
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

// SetRankProjects sets which project updates the Dispatch durable hears besides its own.
// It keeps the durable's cursor. A refused update leaves the current filters unchanged.
func (c *Consumers) SetRankProjects(ctx context.Context, projects []string) error {
	for _, project := range projects {
		if !claim.IsProjectKey(project) {
			return fmt.Errorf("Dispatch intake cannot hear project key %q", project)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	dispatch, err := c.open(ctx, dispatchConsumerConfig(c.spec, projects))
	if err != nil {
		return fmt.Errorf("update the Dispatch durable consumer's rank projects: %w", err)
	}
	c.dispatch = dispatch
	return nil
}

func githubConsumerConfig(spec ConsumerSpec, repositories []ghrepo.Repository) jetstream.ConsumerConfig {
	watched := spec.watched.filters(repositories)
	filters := watched
	if len(repositories) > 0 || len(watched) == 0 {
		filters = append(githubFilters(repositories), watched...)
	}
	return jetstream.ConsumerConfig{
		Durable:        githubConsumerName(spec.Project),
		FilterSubjects: filters,
		AckPolicy:      jetstream.AckExplicitPolicy,
		AckWait:        spec.AckWait,
	}
}

// SetRepositories replaces the repositories GitHub intake hears: the GitHub consumer's filters,
// then, once JetStream has taken them, the set the decoder accepts an event's repository from. Both
// change under one lock every decode reads the set under, so no event is decoded against the one
// while the consumer filters on the other: an event of a repository added here is decoded from the
// moment the consumer delivers it, and one of a repository taken out is acknowledged untouched. An
// update JetStream refuses changes neither, so the caller can retry it. No repository is a daemon
// that serves none yet (githubHearsNoRepository); a zero one is refused.
func (c *Consumers) SetRepositories(ctx context.Context, repositories []ghrepo.Repository) error {
	if slices.ContainsFunc(repositories, ghrepo.Repository.IsZero) {
		return fmt.Errorf("GitHub intake cannot hear a zero repository")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	github, err := c.open(ctx, githubConsumerConfig(c.spec, repositories))
	if err != nil {
		return fmt.Errorf("update the GitHub durable consumer's repositories: %w", err)
	}
	c.repos, c.github = slices.Clone(repositories), github
	return nil
}

func (c *Consumers) repositories() []ghrepo.Repository {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.repos
}

// Records is what a replay and a discard of this project's give-ups read of the intake
// (NewGiveUps): the pool, the consumers' spec, the repositories GitHub intake hears now, the
// decoder's index of the pull requests the issues link, and when the stream was made.
func (c *Consumers) Records() Records {
	return Records{Pool: c.pool, Spec: c.spec, Repositories: c.repositories, links: c.links, created: c.created}
}

func openConsumer(ctx context.Context, js jetstream.JetStream, stream jetstream.Stream, pool store.TxPool, spec ConsumerSpec, remade *remadeFailures, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	existing, err := stream.Consumer(ctx, config.Durable)
	if fault.NATS(fault.NATSConsumerGet, err).Class == fault.Gone {
		return createConsumer(ctx, js, stream, pool, spec, remade, config)
	}
	if err != nil {
		return nil, err
	}
	created := existing.CachedInfo().Config
	config.DeliverPolicy, config.OptStartSeq, config.OptStartTime = created.DeliverPolicy, created.OptStartSeq, created.OptStartTime
	return stream.UpdateConsumer(ctx, config)
}

func createConsumer(ctx context.Context, js jetstream.JetStream, stream jetstream.Stream, pool store.TxPool, spec ConsumerSpec, remade *remadeFailures, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	logger := spec.Logger
	start, stored, err := storedStreamTime(ctx, pool, config.Durable)
	if err != nil {
		return nil, err
	}
	if !stored {
		config.DeliverPolicy = jetstream.DeliverNewPolicy
		consumer, err := stream.CreateConsumer(ctx, config)
		if err == nil {
			spec.toldOfGap(config.Durable)
		}
		return consumer, err
	}
	if err := readRemadeFailures(ctx, pool, spec.Project, config.Durable, remade); err != nil {
		return nil, err
	}
	fresh, err := js.Stream(ctx, notificationStream)
	if err != nil {
		return nil, fmt.Errorf("read %s info: %w", notificationStream, err)
	}
	info := fresh.CachedInfo()
	config.DeliverPolicy, config.OptStartTime = jetstream.DeliverByStartTimePolicy, &start
	consumer, err := stream.CreateConsumer(ctx, config)
	if err != nil {
		return nil, err
	}
	logger.Info("intake: a missing durable consumer is created at the last message it applied",
		"consumer", config.Durable, "start", start.UTC().Format(time.RFC3339Nano))
	if first := info.State.FirstTime; start.Before(first.Truncate(time.Microsecond)) {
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

// DispatchTarget is the notification stream's own current last sequence, read fresh from
// JetStream. Boot reads it after Reconcile's own Dispatch listing (not before: a message
// published between an earlier read and the listing would be in the listing but not counted),
// so any record the listing shows behind Dispatch's log is caught up only once the Dispatch
// consumer's ack floor reaches this position — a stream position, not a per-issue or per-message
// count, so it needs no correction for redelivery, a nak, or messages the consumer's filter never
// matches. It reads through a handle of its own (js.Stream: one STREAM.INFO request, the handle's
// cached info that answer) rather than c.stream.Info: nats.go's Info writes the handle's cached
// info under no lock, and the refresher's recovery reads the target while a SetRepositories on
// another goroutine can read the stream's info (createConsumer), so reads on the shared handle
// raced (the race detector's find in the daemon's boot-listing test). A fresh handle shares
// nothing with another read.
func (c *Consumers) DispatchTarget(ctx context.Context) (int64, error) {
	stream, err := c.js.Stream(ctx, notificationStream)
	if err != nil {
		return 0, fmt.Errorf("read notification stream info: %w", err)
	}
	return int64(stream.CachedInfo().State.LastSeq), nil
}

// DispatchPosition is the Dispatch consumer's own current position, read fresh from JetStream:
// the measurement Reconcile holds against DispatchTarget (DispatchConsumerPosition.Reached). It
// reads through a handle of its own (stream.Consumer: one CONSUMER.INFO request, the handle's
// cached info that answer) rather than c.dispatch.Info: nats.go's Info writes the handle's cached
// info under no lock and Run's Consume reads it as it starts, so a position read while Run starts
// raced on the shared handle (the race detector's find in the daemon's retained-event test), and a
// fresh handle shares nothing with the one Run consumes. Nothing here may wait for Run instead:
// the boot's reconcile reads the position before Run starts, and pollHoldRelease beside it.
//
// Idle is the stream's store's answer, not the consumer's counts alone. nats-server answers a
// publish once it has stored the message, and only then queues the message for the stream's
// consumers, where a goroutine of the stream's own adds it to each matching consumer's pending
// count (v2.15.1: stream.go processJetStreamMsgWithBatch sends the PubAck, then pushes to sigq;
// signalConsumersLoop calls consumer.processStreamSignal, which raises npc). Until that goroutine
// runs, CONSUMER.INFO counts the message neither pending nor awaiting an ack, so a reading taken
// just after the publish answered read idle while the message waited on the stream, and Reconcile
// decided at once a key that message would still change. So when the counts say nothing waits,
// the reading asks the store for the first message after the consumer's delivered sequence on its
// filter subjects (firstStoredAfter), within consumerOldestBound, and a message there is waiting
// whatever the counts say.
//
// That read can fail: its bound passes on a loaded server, or the daemon's user lacks the
// stored-message get (STREAM.MSG.GET, which NATS refuses by not answering, so it too ends at the
// bound). DispatchPosition, the reading pollHoldRelease takes on its ticker, then keeps the
// counts' idle, which is what every reading was before this get, and says so at Warn: a daemon
// without the grant must still release its holds, and the poller reads again at its next tick.
// ReconcilePosition, the reading a reconcile decides on at once, reads such a failure as not idle
// instead (unconfirmed), so the keys a listing shows behind their log stay held until the poller
// releases them.
func (c *Consumers) DispatchPosition(ctx context.Context) (DispatchConsumerPosition, error) {
	position, _, _, unconfirmed, err := c.consumerPosition(ctx, dispatchConsumerName(c.spec.Project), "Dispatch")
	if err != nil {
		return DispatchConsumerPosition{}, err
	}
	if unconfirmed != nil {
		c.spec.Logger.Warn("intake: the Dispatch consumer's next stored message could not be read, so its idle is its own count alone, which can miss a message the server stored and has not counted yet; the read's bound passed, on a loaded NATS server or because the daemon's NATS user lacks $JS.API.STREAM.MSG.GET."+notificationStream,
			"consumer", dispatchConsumerName(c.spec.Project), "error", unconfirmed)
	}
	return position, nil
}

// ReconcilePosition is DispatchPosition for a reconcile, which decides on the reading at once:
// a counted idle the store could not confirm reads as not idle.
func (c *Consumers) ReconcilePosition(ctx context.Context) (DispatchConsumerPosition, error) {
	position, _, _, unconfirmed, err := c.consumerPosition(ctx, dispatchConsumerName(c.spec.Project), "Dispatch")
	if err != nil {
		return DispatchConsumerPosition{}, err
	}
	if unconfirmed != nil {
		position.Idle = false
		c.spec.Logger.Warn("intake: the Dispatch consumer's next stored message could not be read, so a reconcile reads the consumer as not idle and holds the keys its listing shows behind their log; the read's bound passed, on a loaded NATS server or because the daemon's NATS user lacks $JS.API.STREAM.MSG.GET."+notificationStream,
			"consumer", dispatchConsumerName(c.spec.Project), "error", unconfirmed)
	}
	return position, nil
}

// GitHubCatchUp is the GitHub consumer's reading against a position of the notification stream
// (GitHubCaughtUp): whether it has applied every message the stream held at that position on its
// filter subjects (CaughtUp), and how many messages on them wait for it (Waiting: not yet
// delivered, and delivered and not yet acknowledged, which a message in its handler is).
type GitHubCatchUp struct {
	CaughtUp bool
	Waiting  uint64
}

// GitHubCaughtUp reads the GitHub consumer against through, a last sequence of the notification
// stream (DispatchTarget): caught up once it has acknowledged every message on its filter subjects
// up to through. That holds once its ack floor reaches through, or nothing on its filter subjects
// waits for it, as DispatchConsumerPosition.Reached judges the Dispatch consumer, or else once the
// first message on its filter subjects after its ack floor (firstStoredAfter, as oldestWaiting
// reads it) is past through: through is almost never a GitHub message, since the stream carries
// Dispatch traffic the consumer does not take, so a GitHub message published after it, delivered
// and naked for a retry, holds the ack floor below through while nothing the start read waits for
// remains. A message at or before through delivered and still in its handler awaits its
// acknowledgement, so it holds the consumer behind. It reads through a handle of its own, as
// DispatchPosition does; an idle count the store could not confirm reads as not idle, and a store
// read that fails is answered as an error with the counts read, which the daemon's start read logs
// once its bound passes (the daemon's awaitGitHubBacklog).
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
	read, cancel := context.WithTimeout(ctx, consumerOldestBound)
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
	read, cancel := c.spec.Clock.WithTimeout(ctx, consumerOldestBound)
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

// Clock is the time Consumers reads, and the clock Lag's reads and the Dispatch position's store
// read are bounded on (ConsumerSpec.Clock): a narrowing of clock.Clock.
type Clock interface {
	Now() time.Time
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

const (
	consumerLagBound    = 2 * time.Second
	consumerOldestBound = time.Second
	consumerOldestReads = 8
	consumerStallAfter  = 60 * time.Second
)

// ConsumerLag is one durable consumer's lag as Lag reads it.
//
// Waiting is the messages the consumer has not handled, JetStream's NumPending (not yet delivered)
// plus NumAckPending (delivered and not yet acknowledged); it counts the messages the daemon will
// acknowledge without a transaction at decode too. OldestAt is the stream time of the oldest of
// them, the first message after the consumer's ack floor on one of its filter subjects, and
// OldestAge how long before the read it was stored; both are zero when nothing waits, and when that
// message could not be read. LastHandledAt is when this daemon last handled a message of the
// consumer — acknowledged it, or terminated it once a give-up record of it committed, with
// JetStream taking either — and is zero before the first; a nak is not handled. Stalled is true
// when messages wait and none was handled for consumerStallAfter, counted from the consumer's open
// while none has been. OldestAt and OldestAge of a consumer whose oldest waiting message keeps
// failing are that message's own: they say nothing of the messages stored after it, which the
// consumer hands on meanwhile.
//
// Unavailable names what NATS did not answer or refused: `read the consumer's info: <error>` when
// CONSUMER.INFO failed, and then Waiting is 0 and Stalled false, since neither is known; `read the
// oldest waiting message: <error>` when only the stored-message read (STREAM.MSG.GET) failed, and
// then Waiting and Stalled stand and OldestAt is zero. Empty when every read answered.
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
}

func (p *consumerProgress) handle(at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.handled = at
}

func (p *consumerProgress) lastHandled() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.handled
}

// Lag is the lag of the Dispatch, GitHub and listener-wake durable consumers, in
// that order (ConsumerLag), read fresh from JetStream: per consumer one CONSUMER.INFO and, while
// messages wait, one STREAM.MSG.GET per filter subject for the first message at or after the
// sequence above its ack floor on that subject, the smallest sequence's time being the oldest; a
// message at that sequence ends the reads, since no filter can give an older one. The consumers are
// read at the same time, each within consumerLagBound of its own, and each consumer's gets within
// consumerOldestBound of their own, so a read that does not answer costs only its own consumer
// its answer: never another consumer's info, nor its own consumer's waiting count.
// Each consumer's info is read through a handle of its own, as DispatchPosition reads, so nothing
// races Run's. A read that fails or runs out of its bound is that consumer's Unavailable; Lag
// itself never fails, so the state that shows it is still served.
func (c *Consumers) Lag(ctx context.Context) []ConsumerLag {
	progress := []*consumerProgress{c.progress.dispatch, c.progress.github, c.progress.wake}
	lags := make([]ConsumerLag, len(progress))
	var reads sync.WaitGroup
	for i, consumer := range progress {
		reads.Go(func() { lags[i] = c.lagOf(ctx, consumer) })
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
	read, cancelRead := c.spec.Clock.WithTimeout(ctx, consumerOldestBound)
	defer cancelRead()
	oldest, err := c.oldestWaiting(read, info)
	if err != nil {
		lag.Unavailable = "read the oldest waiting message: " + err.Error()
		return lag
	}
	if !oldest.IsZero() {
		lag.OldestAt, lag.OldestAge = oldest, now.Sub(oldest)
	}
	return lag
}

func (c *Consumers) oldestWaiting(ctx context.Context, info *jetstream.ConsumerInfo) (time.Time, error) {
	oldest, err := c.firstStoredAfter(ctx, info, info.AckFloor.Stream)
	if err != nil || oldest == nil {
		return time.Time{}, err
	}
	return oldest.Time, nil
}

func (c *Consumers) firstStoredAfter(ctx context.Context, info *jetstream.ConsumerInfo, after uint64) (*jetstream.RawStreamMsg, error) {
	filters := slices.Clone(info.Config.FilterSubjects)
	if info.Config.FilterSubject != "" {
		filters = append(filters, info.Config.FilterSubject)
	}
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

// Run consumes the three durable consumers until ctx ends, and returns the error of the one that
// stops first. Every decoded fact enters ApplyFact on the consumers' pool; a committed transaction
// is acknowledged, a rolled-back transaction is nacked with a delay that grows with each delivery
// until the bound gives the message up, a message that does not decode is given up at its first
// delivery, and a committed refusal is logged then acknowledged; a give-up is terminated once its
// record commits (consumeMessage). Beside the consumers it runs the failure sweep every
// sweepEvery (failureSweep), the deletion pass of kept facts on the same period
// (sweepKeptFacts), and the naming's watch: on fixed names, a read of the cutover marker again
// after each reconnect of the daemon's connection, and a store found converted ends Run with its
// refusal, which stops the daemon. Each message acknowledged or terminated is recorded as its
// consumer's last handled (Lag). The Dispatch consumer's own position, and admission's hold on it,
// are the daemon's boot-owned concern (workflowRuntime.pollHoldRelease), not intake's: this loop
// knows nothing about either.
func (c *Consumers) Run(ctx context.Context, handlers ...Handler) error {
	c.mu.Lock()
	dispatch, github := c.dispatch, c.github
	c.mu.Unlock()
	group, consumeContext := errgroup.WithContext(ctx)
	group.Go(func() error {
		return c.consumeConsumer(consumeContext, dispatch, c.progress.dispatch, handlers)
	})
	group.Go(func() error {
		return c.consumeConsumer(consumeContext, github, c.progress.github, handlers)
	})
	group.Go(func() error {
		return c.consumeConsumer(consumeContext, c.wake, c.progress.wake, handlers)
	})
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
	consuming, err := consumer.Consume(func(message jetstream.Msg) {
		metadata, err := message.Metadata()
		if err != nil {
			metadata = nil
		}
		lag.observe(message, metadata)
		run := consumerRun{spec: c.spec, repositories: c.repositories(), links: c.links, pool: c.pool, maxAge: c.maxAge, created: c.created, names: names,
			remade: c.remade, refused: refused, applied: applied}
		if consumeMessage(ctx, message, metadata, run, handlers) {
			progress.handle(c.spec.Clock.Now())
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

type issueNames struct {
	legacy, neither atomic.Uint64
	legacyLogged    atomic.Int64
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

// DroppedSettlementsKept is how many checks settlements each line that names a dropped settlement
// remembers having logged (RecentKeys): the consumer's for the decoder's refusals, by event id, and
// the workflow engine's for the settlements it does not apply. One settlement delivered many times
// writes one line, and a settlement forgotten past this bound, or after a restart, one more
// (dispatch://INFRA-4135 R6).
const DroppedSettlementsKept = 4096

// DispatchEventNotStoredLine is the warning that names a delivered Dispatch fact dropped because
// its read-back shows Dispatch stores no event of its id on the subject's issue, or proves a gap
// in the project log, or because its event_id names no event Dispatch could store. The fact is
// recorded nowhere and applies nothing. It is one constant because the production check and the
// troubleshooting page match its text.
const DispatchEventNotStoredLine = "intake: a Dispatch event that Dispatch does not store was dropped"

// OutdatedIssueFactLine is the line, at info, that names a Dispatch issue fact of an issue the
// workflow records nothing of at or below that issue's applied sequence (settleObserved,
// Result.OutdatedBy): an event the handlers took only cues from and changed no state for, or a view
// that reached no handler. The commonest are the echo of the daemon's own status write, whose view
// applied at that same sequence first, and a nak's redelivery or a replay of an older event after a
// newer one applied. It names the fact's event id, its issue, its sequence and the applied one, so
// the count of these lines is the count of such facts the consumer acknowledged.
const OutdatedIssueFactLine = "intake: an issue fact at or below its unrecorded issue's applied sequence left the issue as it was"

const unreadFieldLine = "unreadable field taken as absent"

// SettlementIdentity is a checks settlement as the lines that name its drop key it: its pull
// request, and the head, generation and snapshot the listener's line that published it names.
type SettlementIdentity struct {
	Repo       string
	Number     int
	Head       string
	Generation int64
	Snapshot   string
}

// Identity is the settlement's identity.
func (c PullRequestChecks) Identity() SettlementIdentity {
	return SettlementIdentity{Repo: c.Repo, Number: c.Number, Head: c.HeadSHA, Generation: c.Generation, Snapshot: c.Snapshot}
}

// Attributes is the identity as the log attributes every drop line begins with.
func (s SettlementIdentity) Attributes() []any {
	return []any{"repo", s.Repo, "number", s.Number, "head", s.Head, "generation", s.Generation, "snapshot", s.Snapshot}
}

// RecentKeys is a set of the last keys added to it, at most its bound, the oldest forgotten first,
// and safe for use by several goroutines at once. A line written once per key remembers its keys
// in one, so what the line costs stays at the bound however many keys come: a key forgotten, or a
// set made again when its process starts, writes its line once more.
type RecentKeys[K comparable] struct {
	mu    sync.Mutex
	bound int
	held  map[K]struct{}
	order []K
	next  int
}

// NewRecentKeys is an empty set of at most bound keys, and of one at the least.
func NewRecentKeys[K comparable](bound int) *RecentKeys[K] {
	return &RecentKeys[K]{bound: max(bound, 1), held: map[K]struct{}{}}
}

// Add holds key and reports whether it was not held already. A key added to a full set takes the
// place of the oldest one held.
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
	consumerLagWarn  = 5 * time.Minute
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

func consumeMessage(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, run consumerRun, handlers []Handler) bool {
	spec := run.spec
	decoded, err := decodeMessage(message.Subject(), spec.Project, run.repositories, run.links, message.Data(), spec.RankWatch)
	if err != nil {
		return run.undecodable(ctx, message, metadata, err)
	}
	completed, watched := spec.watched.completedRun(message.Subject(), message.Data())
	if watched && completed.Conclusion == "success" {
		spec.watched.folds.end(completed, spec.Clock.Now)
	}
	if watched && completed.failed() {
		work, cancel := context.WithTimeout(ctx, spec.HandlerLimit)
		stop := keepInProgress(work, message, spec.AckWait/3, spec.Logger)
		var err error
		if alert, alerts := watchedRunAlert(work, spec, completed); alerts {
			err = spec.Alerts.Deliver(work, alert)
		}
		stop()
		cancel()
		if err != nil && !errors.Is(err, alertline.ErrNoTopic) {
			return run.failed(ctx, message, metadata, decoded, nakOutcome("deliver the alert of a failed watched run",
				"nak the failed watched run whose alert was not delivered", err))
		}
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

// DispatchEventID is the event_id that Dispatch's publisher writes for the event id of its feed,
// dispatch-<id> (fmt.Sprintf("dispatch-%d", event.ID)), the form dispatchEventNumber reads back:
// the id a delivered Dispatch fact is recorded under, and the one the boot's catch-up marks
// (WithDispatchMark).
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

// ResolveAuthorCanWrite fills review's AuthorCanWrite from permission, the daemon's reader of the
// author's repository permission, for a webhook's review (resolveReviewPermission) and the daemon's
// own read of a pull request's reviews alike, so the workflow's DecidesRound judges both on the same
// answer. Only a review that decides (Decides) and names its author is looked up: a comment decides
// nothing whoever writes it, so it costs no GitHub call. No reader (a test, or a daemon without one)
// leaves AuthorCanWrite false. A failed read is returned with the review unchanged.
func ResolveAuthorCanWrite(ctx context.Context, review PullRequestReview, permission func(context.Context, PullRequestReview) (bool, error)) (PullRequestReview, error) {
	if permission == nil || review.Author == "" || !review.Decides() {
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
	spec.watched = newWatchedRuns(spec.WatchedWorkflows)
	if spec.Alerts == nil {
		spec.Alerts, _ = alertline.NewRoute(context.Background(), spec.Logger, spec.Project, "")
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

// GitHubRepositoryPrefix is what every GitHub subject Envoy publishes for repo begins with: the
// owner and the name each one segment, every dot written `_`, since a repository name may hold a
// dot and a subject splits on dots. It is this module's copy of the contracts' githubRepositoryPrefix
// (packages/contracts/src/subject.ts), which the Go coordinator cannot import from Envoy; the golden
// tests hold the two to Envoy's published subjects. The spelling is lossy, `a.b` and `a_b` alike, so
// the payload's repository, not the subject, says whose event it is. The daemon's tests build the
// GitHub subjects they publish with it, so they spell a subject as the consumer's filter hears it.
func GitHubRepositoryPrefix(repo ghrepo.Repository) string {
	return "notifications.github." + strings.ReplaceAll(repo.Owner(), ".", "_") + "." + strings.ReplaceAll(repo.Name(), ".", "_")
}

func dispatchConsumerName(project string) string {
	return "legion-go-" + project + "-dispatch"
}

func githubConsumerName(project string) string {
	return "legion-go-" + project + "-github"
}

// WakeConsumerName is the durable consumer of project's daemon that reads the listener's wake
// reports (legionWakeSubject). A test that waits for the daemon to have taken a wake report reads
// this consumer's acknowledgement floor.
func WakeConsumerName(project string) string {
	return "legion-go-" + project + "-wake"
}

func previousConsumerNames(project string) []string {
	return []string{"legion-go-" + project + "-dispatch-server"}
}
