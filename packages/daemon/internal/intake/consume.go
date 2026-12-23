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
	defaultAckWait  = 30 * time.Second
	defaultNakDelay = 30 * time.Second
	// defaultHandlerLimit is the floor the derived limit never goes below (HandlerLimitFor). The
	// derivation gives one window to each bounded read and one more to the rest, four in all, so
	// every window at or below 2m30s yields these ten minutes. No caller outside this package
	// needs the number: HandlerLimitFor's second answer says whether the window lifted the limit
	// above it.
	defaultHandlerLimit = 10 * time.Minute
	// consumerFetchBatch is how many messages the client library may hold for one durable consumer
	// at once. It is one because JetStream starts a message's acknowledgement window when it
	// delivers the message, not when this loop reaches it: a message fetched into a buffer spends
	// that window queued behind the ones before it, and is redelivered while the consumer is still
	// working through them.
	consumerFetchBatch = 1
)

// boundedReadsPerFact is the most bounded reads one fact's handling makes, each of them bounded
// at AckWait. A review makes two — whether its pull request is recorded (recordedPullRequest)
// and its author's repository permission (resolveReviewPermission) — and handleMessage makes them
// one after another, so they add up rather than overlap. A Dispatch fact makes at most two
// windows too: its read-back from Dispatch (readDispatchFact, ConsumerSpec.ReadDispatchEvent or
// ReadDispatchProjectEvent), then its preparation (prepareRepository or prepareArtifact), if
// needed. Rank cues need no preparation. Every other fact makes one read or none. The operator's
// sentence for the limit names the review's two reads (daemon.IntakeHandlerLimitLine), written by
// hand there, so a read added here has to be named there by hand too.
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
// because Run works the durable consumers at once and the daemon's own lifecycle writes take the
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
	Project      string
	Repositories []ghrepo.Repository
	// RankWatch reports whether an issue of another project or one of its blockers matters
	// to admission's rank read. Nil leaves other projects' issues untouched.
	RankWatch func(key string, blockers []string) bool
	// Renames is the deployment's repository equivalence (`repository_renames`,
	// config.Config.RepositoryRenames): a pull request recorded under the name its repository
	// moved from is the one a fact naming the repository it moved to names (recordedPullRequest,
	// ghrepo.Under). The zero value, which answers as a comparison
	// without case does, while the deployment configures none.
	Renames ghrepo.Renames
	// WatchedWorkflows are the watched workflows whose failed runs alert: the project's
	// `watched_workflows` (config.Project.WatchedWorkflows). The GitHub consumer hears the
	// default-branch subject of each event of each entry, also for a repository it hears nothing
	// else of (watchedRuns.filters), and each completed run there that failed goes to Alerts
	// as the alert of its workflow it shares (watchedRunAlert), and a successful one ends that
	// sharing: never a fact, and never a notice of the controller. None watches none.
	WatchedWorkflows []config.WatchedWorkflow
	// watched is WatchedWorkflows as normalizedSpec indexes it (newWatchedRuns).
	watched watchedRuns
	// Alerts is the daemon's alert route (alertline.Route), which each failed run of a watched
	// workflow is delivered to before its message is acknowledged; a delivery that fails naks the
	// message, so the run is delivered again rather than lost, but for a route with no topic
	// (alertline.ErrNoTopic), whose alert no retry delivers: that run is acknowledged, its alert
	// line and the route's line at ERROR all that is left of it. None, as in a test, is a route
	// with no topic (normalizedSpec).
	Alerts *alertline.Route
	// WatchedRunReplaced answers whether a newer run of a cancelled watched run's workflow, on the
	// same branch and of an event its entry names, started before the cancelled run ended, which
	// makes the cancelled run quiet (watchedRunNote). None alerts every cancelled run, naming the
	// read it did not make.
	WatchedRunReplaced func(ctx context.Context, run WatchedRun) (bool, error)
	AckWait            time.Duration
	// NakDelay is the wait before a failed message's second delivery; each later failure doubles
	// it, up to NakDelayCap (nakDelay), and a longer RetryLater wait takes its place, uncapped. A
	// RetryLater that is Waiting is no failure, and waits its own After, or NakDelay when that is
	// longer, at every delivery (retryDelay).
	NakDelay time.Duration
	// NakDelayCap is the longest the doubled NakDelay grows to; none is defaultNakDelayCap.
	NakDelayCap time.Duration
	// GiveUpDeliveries and GiveUpAfter are the bound on a decoded message whose handling fails:
	// it is given up once JetStream has delivered it GiveUpDeliveries times and its first failed
	// delivery is GiveUpAfter old (giveUpDue), the count JetStream's and the first failure the
	// record's, so a restart resets neither. None is defaultGiveUpDeliveries and
	// defaultGiveUpAfter, the production bound; a test shortens them, since it cannot wait an hour.
	GiveUpDeliveries int
	GiveUpAfter      time.Duration
	// RetentionMargin is how long before the stream would delete a message its next delivery must
	// come for the message not to be given up at once (retentionEnds); none is
	// defaultRetentionMargin.
	RetentionMargin time.Duration
	// WakeOutbox wakes the outbox lane that runs kind for issue once a give-up's transaction has
	// committed a notice of it (the controller's intake-gave-up notice, which each give-up
	// statement of the record counts it in), as the daemon's records wake a lane for every row
	// they write. None (a test) wakes nothing, and the outbox's sweep finds the row.
	WakeOutbox func(issue string, kind record.OutboxKind)
	// DispatchGivenUp is told, once a transaction that gave up messages of the Dispatch consumer has
	// committed, the key of each issue whose message it gave up, once each: a give-up at the bound
	// or the retention, a message that did not decode, and a message the consumer moved past (the
	// failure sweep). The event given up may have moved that issue's status, label or parent, which
	// nothing else then tells the daemon, so the daemon reads that issue from Dispatch at once in its
	// place (its issue reconcile). A message whose subject names no issue (a project's event) tells
	// nothing. None (a test) tells nobody.
	DispatchGivenUp func(issue string)
	// DispatchGap is told when the Dispatch consumer is created where its stream may already have
	// passed events it never delivered: created at the next message, since the pool keeps no position
	// for it (DeliverNewPolicy), or at a stored position older than the stream's first message, which
	// the stream has deleted the events after (createConsumer). Which issues those events moved is
	// unknown, so the daemon reads every issue of its project from Dispatch (its issue reconcile).
	// None (a test) tells nobody.
	DispatchGap func()
	// HandlerLimit is how long one message's handling may run before it is cut. A caller that
	// sets none gets HandlerLimitFor(AckWait), which gives one AckWait to each bounded read a
	// fact may make (boundedReadsPerFact names them) and one window more for the part nothing
	// bounds, ApplyFact's advisory-lock wait and its transaction, and never answers below
	// defaultHandlerLimit. Production sets none, so the daemon's worker_rpc_timeout_seconds,
	// which it passes as AckWait, decides it; tests set a short one. There is no legion.yaml key
	// for it. The cut cancels the handling's context, and keepInProgress runs on that context,
	// so intake stops reporting the message in progress at the limit. The handler returns once
	// its running step honours the cancelled context, which every step today, a pgx call or a
	// bounded HTTP read, does at once. Only then does consumeMessage write the cut warning and
	// nak the message at the delay its delivery count earns (nakDelay). Nothing reaches this
	// consumer while the handler runs, because the fetch batch is one (the first bullet below), so
	// JetStream sends the message again, and its delivered count rises, no sooner than that
	// return: one nak delay after the nak, or at the consumer's next pull where the step held the
	// handler past about one AckWait after the limit, whichever the server takes first. A step
	// that ignored its context would hold the message, and the warning, for the whole of its own
	// run.
	//
	// This comment is where the delivery mechanism is written whole, in the four parts
	// measured for dispatch://INFRA-1113. Every other site in this package that states the
	// mechanism points here and states none of its own: each keeps its own window, its own
	// measurement and its own point, and nothing more. Two sites are the exception, because
	// they are where the mechanism was measured: the file comment of ackprogress_test.go and
	// the second-delivery comment of cutcontext_test.go.
	//
	//   - The fetch batch of one defers a second delivery while the handler runs. This consumer
	//     asks for one message at a time (consumerFetchBatch as jetstream.PullMaxMessages in
	//     consumeConsumer), and nats.go v1.55.0 calls the consume callback and only then
	//     checkPending (jetstream/pull.go:291-295), which sends the next pull, so no pull is
	//     outstanding while a handler runs and nothing reaches this consumer. A reconnect, which
	//     pulls again, is the one exception.
	//   - The keeper prevents a second delivery while its reports reach the server before the
	//     window lapses. keepInProgress (ackprogress.go) reports the message in progress every
	//     third of AckWait, and each report the server gets inside the window starts that window
	//     again, so a handling whose every report and whose acknowledgement arrive in time is
	//     never made due again. Measured at a 200 ms window: 21 messages whose handler ran past
	//     the window were never delivered again (ackprogress.go, the comment on what the
	//     progress signal makes silent), and
	//     TestAFactHeldPastItsAcknowledgementWindowIsDeliveredOnceAndPreparedOnce asserts that
	//     prevention against a control that is delivered twice. The keeper promises nothing when
	//     one report is late.
	//   - A late signal lets the message fall due again. A late report lets it fall due while
	//     the handler still runs; a late acknowledgement, which goes out only after the
	//     handler's return and stop(), lets it fall due after that return.
	//   - A message that fell due is delivered again, and that redelivery races the
	//     acknowledgement or nak that the same return sends, which the server works on separate
	//     queues, o.ackMsgs and o.nextMsgReqs. Either side can win that race. Each measurement
	//     is of one condition: with the keeper removed, the redelivery reached the consumer in
	//     12 runs of 20 (the file comment of ackprogress_test.go); with a step that ignored its
	//     cancelled context and held the message past the window, it won all 15 runs on an idle
	//     machine and lost to the nak only under load (the second-delivery comment of
	//     cutcontext_test.go). Neither is the rate under a keeper whose reports arrive in time,
	//     nor under a cut whose step honours its cancelled context while its reports and its nak
	//     all reach the server inside the window: the message then never falls due, and the nak
	//     alone decides when it comes back. An acknowledgement the server works first takes the
	//     message out of its redelivery queue; a nak worked first takes it out and resets its
	//     timer, so the redelivery comes one nak delay later instead (nats-server 2.10.29
	//     server/consumer.go).
	HandlerLimit time.Duration
	Logger       *slog.Logger
	// Clock is the consumers' clock: the time they record and judge lag and expiry by, and the
	// clock their lag and position reads are bounded on, so a test can move both by hand. Nil is
	// clock.Real.
	Clock Clock
	// ReviewPermission answers whether review's author has write access or higher to its
	// repository, which is what lets a review decide a review round
	// (PullRequestReview.AuthorCanWrite). The workflow decides inside a transaction and performs no
	// I/O, so the answer is read here, before the fact is applied, only for a review that decides
	// (PullRequestReview.Decides) and has an author, and within AckWait, which bounds this one read
	// and not the delivery (the delivery mechanism: HandlerLimit's comment above), and
	// HandlerLimit is what ends a handling that never returns. The bound here is what keeps one
	// slow GitHub answer from holding the fact. An author GitHub gives no write access is false;
	// a lookup that fails is an error, and the message is retried, after the nak delay its
	// delivery count earns (nakDelay) or the longer wait a RetryLater names, rather than applied
	// with a permission nobody read. No resolver (a test, or a daemon without one) leaves every
	// review's AuthorCanWrite false, so only the review App's own reviews decide.
	ReviewPermission func(ctx context.Context, review PullRequestReview) (bool, error)
	// PrepareRepository readies what the workflow reads in memory of the repository a Dispatch
	// issue event resolves to (DispatchIssue.ResolvedRepo), before the fact is applied, within
	// AckWait, which bounds this one preparation rather than the delivery (ReviewPermission), and
	// returns the fact to apply: the workflow performs no I/O, and takes the repository
	// and its default branch when it first records an issue, so a retained event's missing
	// repository (ResolvedRepoMissing) is filled here. A failed preparation is retried after the
	// nak delay (nakDelay) rather than applied without it. It is handed the fact of the event
	// Dispatch stores (ReadDispatchEvent), after the read-back. No preparer (a test) applies the
	// fact as decoded.
	PrepareRepository func(ctx context.Context, issue DispatchIssue) (DispatchIssue, error)
	// PrepareArtifact readies what the workflow reads of the issue a Dispatch review event is on
	// (DispatchArtifact.Issue and StatusChangedSeq), before the fact is applied, within AckWait,
	// which bounds this one preparation rather than the delivery (ReviewPermission), and returns
	// the fact to apply: the workflow performs no I/O, and decides from Dispatch's view of the issue
	// and its event log whether a person's approval of a parked labelled root's primary document
	// queues that root, so the view is read here, for a person's approval that is not a carried
	// one, and the log for such an approval that the view shows can queue its root and that a
	// sequence places (DispatchArtifact.NeedsEventLog). A failed preparation is retried after the
	// nak delay (nakDelay) rather than applied without it. It is handed the fact of the event
	// Dispatch stores (ReadDispatchEvent), after the read-back. No preparer (a test) applies the
	// fact as decoded, with no view, which queues nothing.
	PrepareArtifact func(ctx context.Context, artifact DispatchArtifact) (DispatchArtifact, error)
	// ReadDispatchEvent reads back one Dispatch event by the issue key of the delivery's subject
	// and id, the n of the envelope's event_id `dispatch-<n>` (Dispatch's GET
	// /api/v1/issues/{key}/events?ids={id}): the event as Dispatch stores it and true, false where
	// Dispatch stores no event of that id on the issue, and an error for a read that failed. It is
	// for a delivered Dispatch fact to apply only as Dispatch stores it: the stored event's fact
	// takes the place of the delivered one, and a fact of an event Dispatch does not store applies
	// nothing (readDispatchFact). The read is made within AckWait, before any preparation
	// (PrepareRepository or PrepareArtifact). With a preparation, handling makes two bounded
	// windows, as a review does (boundedReadsPerFact). A foreign rank cue needs only the
	// read-back. A read that fails is retried after the nak delay (nakDelay) and given
	// up at the bound, as a failed preparation is. OpenConsumers refuses a spec with none: a
	// consumer that applied the envelope unread would apply what no Dispatch stores, and one that
	// dropped every Dispatch fact would lose the events Dispatch does store.
	ReadDispatchEvent func(ctx context.Context, key string, id int64) (json.RawMessage, bool, error)
	// ReadDispatchProjectEvent reads a project update by its subject's project and raw envelope id.
	// It reads GET /api/v1/events/log?after=id-1&limit=1. An exact id and owner is a hit.
	// A higher first id is a confirmed gap. An empty page is retryable, not a confirmed miss.
	// It has the same AckWait bound as ReadDispatchEvent, and OpenConsumers requires both readers.
	ReadDispatchProjectEvent func(ctx context.Context, project string, id int64) (json.RawMessage, bool, error)
	// KeptSweepTicks, when not nil, is the moments the deletion pass of kept facts runs at, one pass
	// for each moment received and none else (sweepKeptFacts), in place of its ticker: a
	// whole-daemon test sends one to run one pass when it chooses, on the daemon's clock (Clock). With
	// an unbuffered channel, a send returns once the pass before it has ended. nil, in production,
	// is the ticker.
	KeptSweepTicks <-chan time.Time
	// Names is how each intake durable is named (config.Config.ConsumerNames, legion.yaml's
	// `consumer_names`): "" and consumernames.ModeFixed are the fixed names
	// legion-go-<project>-<kind>, opened on the fixed names (openConsumer) once the database's
	// cutover marker is not "done" (refuseConvertedStore), and consumernames.ModeFresh a fresh
	// physical name at each creation behind the selection record of intake_consumers
	// (durable_names.go). Any other value is refused.
	Names consumernames.Mode
	// Scoped uses the wire calls permitted by the project's broker grant.
	Scoped bool
	// Connect opens a NATS connection named name, as the daemon's own connection is opened (its
	// URLs, its user and its reconnect policy). On fresh names every call on a physical consumer
	// name goes on a connection of that name's own, named GenerationConnection(physical), which
	// carries that consumer's calls alone (durable_names.go); fresh names refuse a spec with none.
	// Connect may ignore ctx: the consumers stop waiting for a dial when their context ends and
	// close the connection it makes late. Fixed names never call it.
	Connect func(ctx context.Context, name string) (*nats.Conn, error)
}

// RetryLater is an error that asks for the delivery to be nacked with a delay of After, whole, or
// of the nak delay its delivery count earns (nakDelay) when that is longer (retryDelay). The
// daemon's preparations return one when a fact must wait for something outside the daemon, such
// as GitHub's rate limit, a review App token GitHub has not yet accepted, or a repository mapping
// that is being read again (internal/daemon's repositories.go and review_permission.go). The
// workflow returns one, with Waiting set, when a listener's wake report finds its claim in a
// release that has not ended (workflow's listenerWakeInRelease).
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
	spec   ConsumerSpec
	pool   store.TxPool
	js     jetstream.JetStream
	stream jetstream.Stream
	lanes  []intakeLane
	// Fixed names use the logical name; fresh names use the selected generation.
	names consumerNaming

	maxAge time.Duration
	// created is when the notification stream was made, the first part of a stream position
	// (StreamPoint).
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

// consumerNaming resolves each logical durable name to a fixed name or a selected generation.
type consumerNaming interface {
	// open settles config's durable, whose Durable is its fixed name, and returns the consumer to
	// read, with this boot's configuration.
	open(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error)
	// info is the info of the durable whose fixed name is name, read fresh, creating nothing.
	info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error)
	// watch runs beside Run until ctx ends; an error it returns ends Run.
	watch(ctx context.Context) error
	// close closes what the naming opened of its own.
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

// OpenConsumers opens the daemon's intake lanes. Outside the scoped Dispatch split, a first
// consumer starts with the next message rather than replaying the stream's history into admission.
// Boot opens the consumers before its Dispatch listing so intake covers new messages while that
// listing runs. Existing consumers keep their positions and take this boot's filter configuration.
// A missing fixed-name consumer with a checkpoint starts at its last applied message.
// The pool is required: it is where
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
// Once all lanes are open, it deletes the consumers its earlier releases made for this project and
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
		}} {
			if err := consumers.openLane(ctx, config, i == 0); err != nil {
				return nil, err
			}
		}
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
		consumer: consumer, progress: &consumerProgress{name: config.Durable, opened: c.spec.Clock.Now()}, dispatch: dispatch,
	})
	return nil
}

func (c *Consumers) openScoped(ctx context.Context) error {
	rows, err := natsgrant.DaemonConsumers(c.spec.Project)
	if err != nil {
		return err
	}
	// Seed every new intake lane before narrowing Dispatch. A restart keeps
	// existing cursors instead of applying a later reading of the old floor.
	for _, split := range []bool{true, false} {
		for _, row := range rows {
			if !row.Intake || (row.StartsAfter != "") != split {
				continue
			}
			config := jetstream.ConsumerConfig{Durable: row.Name, FilterSubject: row.Filter,
				AckPolicy: jetstream.AckExplicitPolicy, AckWait: c.spec.AckWait}
			if split {
				if err := c.seedScopedLane(ctx, &config, row.StartsAfter); err != nil {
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

func (c *Consumers) seedScopedLane(ctx context.Context, config *jetstream.ConsumerConfig, predecessor string) error {
	_, err := c.consumerInfo(ctx, config.Durable)
	switch {
	case err == nil, errors.Is(err, errSelectedConsumerMissing):
		// An existing row keeps its cursor. For a missing selected generation,
		// fresh naming has its own start in the selection record.
		return nil
	case errors.Is(err, errNoConsumerSelection), errors.Is(err, jetstream.ErrConsumerNotFound):
	default:
		return fmt.Errorf("read %s before seeding its cursor: %w", config.Durable, err)
	}
	before, err := c.consumerInfo(ctx, predecessor)
	switch {
	case err == nil:
		start := before.AckFloor.Stream + 1
		if before.Config.FilterSubject == "notifications.dispatch.issue.>" {
			// The predecessor was already narrowed. Its floor says nothing
			// about other subjects. Replay retained events if the new lane
			// has no checkpoint; the fact store drops repeats.
			start = 1
		}
		config.DeliverPolicy, config.OptStartSeq = jetstream.DeliverByStartSequencePolicy, start
	case errors.Is(err, errSelectedConsumerMissing):
		config.DeliverPolicy, config.OptStartSeq = jetstream.DeliverByStartSequencePolicy, 1
	case errors.Is(err, errNoConsumerSelection), errors.Is(err, jetstream.ErrConsumerNotFound):
		// With no previous consumer, a new daemon starts at the next message.
	default:
		return fmt.Errorf("read %s before opening %s: %w", predecessor, config.Durable, err)
	}
	return nil
}

func (c *Consumers) moveRankFailures(ctx context.Context, row natsgrant.DaemonConsumer) error {
	// The split rank filter has one wildcard token. Use the same filter for
	// the stored open failures, not all failures of the Dispatch durable.
	pattern := "^" + strings.ReplaceAll(regexp.QuoteMeta(row.Filter), `\*`, `[^.]+`) + "$"
	if err := store.Transact(ctx, c.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().MoveOpenIntakeFailures(ctx, tx, c.spec.Project, row.StartsAfter, row.Name, pattern, c.created)
	}); err != nil {
		return err
	}
	return readRemadeFailures(ctx, c.pool, c.spec.Project, row.Name, c.remade)
}

// replaceLane changes the handle for a legacy filter update. The caller holds mu.
func (c *Consumers) replaceLane(name string, consumer jetstream.Consumer) {
	for i := range c.lanes {
		if c.lanes[i].progress.name == name {
			c.lanes[i].consumer = consumer
			return
		}
	}
}

// openConsumerNaming applies the same version and cutover gates to every daemon durable, including
// the separately opened hand-off consumer. logical identifies a failed fresh-name step in the log.
func openConsumerNaming(ctx context.Context, js jetstream.JetStream, pool store.TxPool, spec ConsumerSpec, remade *remadeFailures, logical string) (jetstream.Stream, consumerNaming, error) {
	if err := natsversion.ConnectedRefusal(ctx, js.Conn()); err != nil {
		return nil, nil, fmt.Errorf("open the intake consumers: %w", err)
	}
	if spec.Names == consumernames.ModeFixed {
		if err := refuseConvertedStore(ctx, pool, spec.Project); err != nil {
			return nil, nil, err
		}
	}
	stream, err := readNotificationStream(ctx, js)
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

// Keep this lookup unfiltered: the daemon needs stream metadata, not a subject survey.
func readNotificationStream(ctx context.Context, js jetstream.JetStream) (jetstream.Stream, error) {
	return js.Stream(ctx, notificationStream)
}

// Close closes the connections Consumers opened of its own: on fresh names, each generation's
// (ConsumerSpec.Connect). The daemon's own connection, the one OpenConsumers was handed, is the
// caller's. It may be called more than once, and from any goroutine.
func (c *Consumers) Close() {
	if c != nil && c.names != nil {
		c.names.close()
	}
}

// open opens config's durable, whose Durable is its fixed name, through the naming the boot chose.
func (c *Consumers) open(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	return c.names.open(ctx, config)
}

// consumerInfo is the info of the durable whose fixed name is name, read fresh through a handle of
// its own: the fixed name itself on fixed names, and the consumer its selection record selects on
// fresh ones.
func (c *Consumers) consumerInfo(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	return c.names.info(ctx, name)
}

// previousConsumerDeleteBound bounds the delete of one earlier release's consumer
// (deletePreviousConsumers). NATS answers a publish it refuses with an asynchronous -ERR alone, so
// the delete of a daemon whose user lacks its grant never answers. Without this bound such a
// delete would hold every start to the end of the boot attempt's 30 s bootTimeout, the bound
// OpenConsumers runs in; with it, the refusal costs each start this much.
const previousConsumerDeleteBound = 2 * time.Second

// deletePreviousConsumers deletes from stream each consumer an earlier release of the daemon made
// for spec.Project that this release no longer opens (previousConsumerNames). Each delete is one
// CONSUMER.DELETE request of that name and nothing before it: no list or info call, which a
// daemon's user may be refused while it holds the delete of exactly these names. A delete JetStream
// answers with 10014, consumer not found, is done: the consumer is gone already, as it is at every
// start after the one that deleted it. A delete cut by a cancel of ctx logs nothing and ends the
// deletes: the daemon stops, and its next start sends them again. A delete not answered in time,
// within previousConsumerDeleteBound or before ctx's own deadline, whichever comes first, is
// logged at warn with the consumer, the delete's subject, the bound and the error, saying that a
// NATS that is only slow may still delete the consumer: every delete the user's grant lacks is
// one, since NATS refuses it without an answer. Any other failure is logged at warn with the
// consumer, the subject and the error. Either way the start goes on: the consumer holds nothing
// this release reads, and the next start sends the delete again.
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

// consumerDeleteSubject is the JetStream API subject of the delete of the notification stream's
// consumer name: the one request deletePreviousConsumers sends for it, and the subject a NATS
// user's grant names to allow that delete.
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

// githubConsumerConfig is the GitHub consumer's configuration while it hears repositories: the
// filter of each repository (githubFilters) and the subject of each watched workflow of a
// repository among none of them (watchedRuns.filters). While it hears no repository and watches
// some workflow, the watched subjects are its only filters.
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

// repositories is the set GitHub intake hears now.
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

// openConsumer updates the durable consumer config names, keeping the start position it was created
// with (JetStream refuses to change it), or creates it. A consumer created where pool keeps a
// position for it (recordStreamPosition) starts at that position's stream time, so the messages
// published while it was missing are delivered; the one at that time, which it applied, is
// delivered again and dropped as a duplicate (processed_events). The start is logged; one older
// than the stream's first message (the stream keeps 72 hours) is warned of too. The position moves
// only when a fact is applied or a message is given up, never for a message acknowledged without a
// transaction, so on a quiet project an old position is no sign of loss: the messages between it
// and the stream's first may have been handled by the consumer before it went missing, or may have
// been missed. The daemon applied none of them, and nothing replays them. A consumer with no
// position starts at the next message.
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

// createConsumer creates the missing durable consumer config names, at its stored position when
// pool keeps one and at the next message otherwise (openConsumer). The stream's info it reads for
// a stored position comes through a handle of its own on js, as DispatchTarget's does, and never
// through stream, which other goroutines share. A consumer made at its stored position delivers
// again the messages after it, each with a delivery count of 1, so the open failures it had are
// read into remade as it is made, for their success to delete (remadeFailures). One made at the
// next message delivers none of them again, and the sweep gives up those it moved past.
func createConsumer(ctx context.Context, js jetstream.JetStream, stream jetstream.Stream, pool store.TxPool, spec ConsumerSpec, remade *remadeFailures, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	logger := spec.Logger
	start, stored, err := storedStreamTime(ctx, pool, config.Durable)
	if err != nil {
		return nil, err
	}
	if !stored {
		if config.OptStartSeq == 0 {
			config.DeliverPolicy = jetstream.DeliverNewPolicy
		}
		consumer, err := stream.CreateConsumer(ctx, config)
		if err == nil && config.DeliverPolicy == jetstream.DeliverNewPolicy {
			spec.toldOfGap(config.Durable)
		}
		return consumer, err
	}
	if err := readRemadeFailures(ctx, pool, spec.Project, config.Durable, remade); err != nil {
		return nil, err
	}
	fresh, err := readNotificationStream(ctx, js)
	if err != nil {
		return nil, fmt.Errorf("read %s info: %w", notificationStream, err)
	}
	info := fresh.CachedInfo()
	config.DeliverPolicy, config.OptStartTime, config.OptStartSeq = jetstream.DeliverByStartTimePolicy, &start, 0
	consumer, err := stream.CreateConsumer(ctx, config)
	if err != nil {
		return nil, err
	}
	logger.Info("intake: a missing durable consumer is created at the last message it applied",
		"consumer", config.Durable, "start", start.UTC().Format(time.RFC3339Nano))
	// The stored time keeps microseconds; the stream's, nanoseconds. A start at the stream's first
	// message itself is not before it.
	if first := info.State.FirstTime; start.Before(first.Truncate(time.Microsecond)) {
		logger.Warn("intake: a missing durable consumer's last applied message is older than the stream's first message; events published between may have been missed: the daemon applied none of them, and nothing replays them, so an issue one of them would have moved waits for its next event",
			"consumer", config.Durable, "start", start.UTC().Format(time.RFC3339Nano), "stream_first", first.UTC().Format(time.RFC3339Nano))
		spec.toldOfGap(config.Durable)
	}
	return consumer, nil
}

// toldOfGap tells the spec's DispatchGap, where one is set, of the consumer durable created past a
// gap (createConsumer), when it is the Dispatch consumer: only Dispatch's events move an issue's
// status, label or parent.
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
	stream, err := readNotificationStream(ctx, c.js)
	if err != nil {
		return 0, fmt.Errorf("read notification stream info: %w", err)
	}
	return int64(stream.CachedInfo().State.LastSeq), nil
}

// DispatchPosition reads every Dispatch lane's current position for the hold
// poller. An idle lane does not hold up a non-idle lane's floor.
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
	position, _, _, unconfirmed, err := c.consumerPosition(ctx, name, "Dispatch")
	if err != nil {
		return DispatchConsumerPosition{}, err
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

func (c *Consumers) positionReadDetail() string {
	if c.spec.Scoped {
		return ""
	}
	return "; the read's bound passed, on a loaded NATS server or because the daemon's NATS user lacks $JS.API.STREAM.MSG.GET." + notificationStream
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
	read, cancel := context.WithTimeout(ctx, c.storedReadBound())
	defer cancel()
	first, err := c.firstStoredAfter(read, info, info.AckFloor.Stream)
	if err != nil {
		return GitHubCatchUp{Waiting: waiting}, fmt.Errorf("read the GitHub consumer's first message after its ack floor: %w", err)
	}
	return GitHubCatchUp{CaughtUp: first == nil || int64(first.Sequence) > through, Waiting: waiting}, nil
}

// consumerPosition is the reading DispatchPosition, ReconcilePosition and GitHubCaughtUp share, of
// the durable consumer named, which label names in its errors: the position, the messages on its
// filter subjects that wait for it as its counts read (JetStream's NumPending, not yet delivered,
// plus NumAckPending, delivered and not yet acknowledged), the consumer's info those counts came
// from, and the store read's error when the counts said idle and the store could not confirm it
// (unconfirmed, in which case position.Idle is the counts').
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

// Clock is the time Consumers reads, and the clock Lag's reads and the Dispatch position's store
// read are bounded on (ConsumerSpec.Clock): a narrowing of clock.Clock.
type Clock interface {
	Now() time.Time
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

const (
	// The legacy lag read spends up to this bound on the consumer and its stored message.
	// A scoped probe gets the same budget for consumer info, plus its own expiry-aware read.
	consumerLagBound = 2 * time.Second
	// consumerOldestBound bounds the read of one consumer's oldest waiting message, all its
	// STREAM.MSG.GET together, from when the consumer's info answered. A NATS server that refuses a
	// publish answers only with an asynchronous -ERR, so a get the daemon's user lacks the grant
	// for never answers and waits this bound out; it ends within consumerLagBound, so the waiting
	// count and stalled flag the info gave are still the consumer's answer.
	consumerOldestBound = time.Second
	// consumerOldestReads is how many of one consumer's STREAM.MSG.GET run at once
	// (firstStoredAfter): the GitHub consumer has two filters for each kind of each repository it
	// hears, so its reads are bounded, and enough of them run at once that one which does not
	// answer leaves the others their time within consumerOldestBound.
	consumerOldestReads = 8
	// consumerStallAfter is how long a consumer with messages waiting may go without handling one
	// before Lag calls it stalled: a healthy consumer handles a message in well under a second. A
	// stalled consumer is stuck in a handler, or every message it has waiting keeps failing: a
	// message it naks holds up none stored after it, which the consumer hands on as it reaches them.
	consumerStallAfter = 60 * time.Second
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

// consumerProgress is what Lag needs of one durable consumer that JetStream does not keep: when
// this daemon opened it (OpenConsumers) and when it last handled a message of it (Run). Run's
// consumer loop writes handled while a state read reads it, so it is kept under mu.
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
	lags := make([]ConsumerLag, len(c.lanes))
	var reads sync.WaitGroup
	for i := range c.lanes {
		progress := c.lanes[i].progress
		reads.Go(func() { lags[i] = c.lagOf(ctx, progress) })
	}
	reads.Wait()
	return lags
}

// lagOf reads a consumer's info and then bounds its oldest-message read separately.
// The scoped client can wait for its prior probe to expire within that read.
func (c *Consumers) lagOf(ctx context.Context, progress *consumerProgress) ConsumerLag {
	ctx, cancel := c.spec.Clock.WithTimeout(ctx, consumerLagBound-consumerOldestBound+c.storedReadBound())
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
	read, cancelRead := c.spec.Clock.WithTimeout(ctx, c.storedReadBound())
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

// oldestWaiting is the stream time of the first message after info's ack floor on any of its
// consumer's filter subjects (firstStoredAfter), or zero when the stream holds none (the stream's
// MaxAge removed it since the info was read).
func (c *Consumers) oldestWaiting(ctx context.Context, info *jetstream.ConsumerInfo) (time.Time, error) {
	oldest, err := c.firstStoredAfter(ctx, info, info.AckFloor.Stream)
	if err != nil || oldest == nil {
		return time.Time{}, err
	}
	return oldest.Time, nil
}

// firstStoredAfter is the first message the stream stores after sequence after on any of info's
// consumer's filter subjects, or nil when it stores none. The filters are read consumerOldestReads
// at a time, one STREAM.MSG.GET each within ctx, the caller's one bound for them all
// (consumerOldestBound): read one after another, a filter whose read did not answer would spend
// the bound of every filter after it. A message at the sequence right after is the first any
// filter can give, so it is the answer as soon as one filter gives it, whatever the reads not yet
// answered do, and they are cancelled. Otherwise the answer is the first of every filter's, and a
// read that failed is the error, since the message it did not give could be the first.
func (c *Consumers) firstStoredAfter(ctx context.Context, info *jetstream.ConsumerInfo, after uint64) (*jetstream.RawStreamMsg, error) {
	if c.spec.Scoped {
		return c.scopedReads.firstStoredAfter(ctx, c.js, info, after)
	}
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
				// Ends the reads still running, whose answers cannot come before this one.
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

// errFirstStoredFound ends firstStoredAfter's reads once one filter gave the message right after
// its sequence; firstStoredAfter answers that message, never this error.
var errFirstStoredFound = errors.New("the first stored message was found")

// Run consumes the open lanes until ctx ends, and returns the error of the one that
// stops first. Every decoded fact enters ApplyFact on the consumers' pool; a committed transaction
// is acknowledged, a rolled-back transaction is nacked with a delay that grows with each delivery
// until the bound gives the message up, a message that does not decode is given up at its first
// delivery, and a committed refusal is logged then acknowledged; a give-up is terminated once its
// record commits (consumeMessage). Beside the consumers it runs the failure sweep every
// sweepEvery (failureSweep), the deletion pass of kept facts on the same period
// (sweepKeptFacts), and the naming's watch: on fixed names, a read of the cutover marker again
// after each reconnect of the daemon's connection, and a store found converted ends Run with its
// refusal, which stops the daemon. Each message acknowledged or terminated is recorded as its
// consumer's last handled (Lag). The Dispatch lanes' position, and admission's hold on it,
// are the daemon's boot-owned concern (workflowRuntime.pollHoldRelease), not intake's: this loop
// knows nothing about either.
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

// consumeConsumer works through one durable consumer's messages, asking JetStream for
// consumerFetchBatch of them at a time (jetstream.PullMaxMessages), which is what leaves each
// message's acknowledgement window to that message's own work; the constant says why. Each
// message handled is recorded in progress at spec.Clock's time, and the lag watch reads that
// clock too. A message's metadata is parsed once here, for the lag watch and the handling both:
// the parse tokenizes the acknowledgement subject and allocates.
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
		subject := message.Subject()
		// JetStream can redeliver an outstanding message even after a filter
		// update drops its subject. The split rank consumer now owns that work.
		inFilter := !c.spec.Scoped || metadata == nil || metadata.NumDelivered < 2 || filterMatches(filter, subject)
		repositories, wanted := c.deliveryScope(subject)
		if !inFilter || !wanted {
			if err := message.Ack(); err != nil {
				c.spec.Logger.Warn("intake: acknowledge a message outside the configured interests", "consumer", progress.name, "error", err)
				return
			}
			progress.handle(c.spec.Clock.Now())
			return
		}
		run := consumerRun{spec: c.spec, repositories: repositories, links: c.links, pool: c.pool, maxAge: c.maxAge, created: c.created, names: names,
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

// The broker can authorize one filter per create. Apply the old, finer interests
// before decode on that one filter, including watched workflows outside served repositories.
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
	return c.repos, slices.ContainsFunc(topics, func(filter string) bool { return filterMatches(filter, subject) })
}

// The table authorizes the private copy; decoders use the same subject shape
// and fact identity as for a public copy.
func intakeSubject(project, subject string) string {
	if private, found := strings.CutPrefix(subject, "private."); found {
		if key, plain, _ := strings.Cut(private, "."); key == project {
			return plain
		}
	}
	return subject
}

func filterMatches(filter, subject string) bool {
	for {
		pattern, rest, moreFilter := strings.Cut(filter, ".")
		token, remaining, moreSubject := strings.Cut(subject, ".")
		if pattern == ">" {
			return token != ""
		}
		if pattern != token && pattern != "*" || moreFilter != moreSubject {
			return false
		}
		if !moreFilter {
			return true
		}
		filter, subject = rest, remaining
	}
}

// issueNames counts, for one durable consumer, the issue events it read named in the old form and
// the ones whose name carries a key in neither form (subjectforms.IssueEventKey), while both forms
// are read (dispatch://INFRA-3862). A name in neither form is a fault: each is given up as a
// message that does not decode, its give-up line at ERROR carrying the running count. An old-form
// name is not: Dispatch publishes every issue event in the old
// form until its producers move, and every daemon hears every project's, so the first is logged at
// INFO at once and then at most one each issueNameLogEvery, each line with the running count, which
// is what tells an operator the old form is still read here without a line per event.
type issueNames struct {
	legacy, neither atomic.Uint64
	// legacyLogged is when the last old-form name was logged, in Unix nanoseconds of the consumer
	// spec's clock; zero before the first.
	legacyLogged atomic.Int64
}

// issueNameLogEvery is the most often an old-form issue name is logged (issueNames).
const issueNameLogEvery = time.Minute

// legacyRead counts one issue event named in the old form, read at now, and answers the running
// count and whether this one is due to be logged.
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

// unreadFieldLine is the warning that names a field of a decoded event the decoder could not read
// and took as absent, one line for each such field: the consumer writes it for the delivered
// payload of a message that is no Dispatch fact (consumeMessage), and for the event Dispatch
// stores of one that is (readDispatchFact).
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
	// order is the keys held in the order they were added; once it holds bound keys it is a ring
	// whose oldest key is at next.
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
	// consumerLagWarn is how long after its publish a message may reach its durable consumer before
	// lagWatch says the consumer is behind: well past the seconds a healthy consumer takes, and well
	// short of the hours a backlog of no-op events once held phase moves and pull request records
	// back with nothing in the daemon's log to say so.
	consumerLagWarn = 5 * time.Minute
	// consumerLagEvery bounds lagWatch to one line a minute per consumer, however many messages a
	// backlog delivers.
	consumerLagEvery = time.Minute
)

// lagWatch tells, at most once every consumerLagEvery, that its durable consumer is handling the
// first delivery of a message JetStream stored more than consumerLagWarn before: how far behind the
// consumer is and how many messages still wait behind that one. Its `delivered` field is always 1;
// the readers of the line parse it. Every event a consumer has not reached waits for it - a pull
// request's opened or synchronize, a Dispatch status change - so the line is the operator's sign
// that the daemon acts on old news. A message delivered again (after a nak, a lapsed acknowledgement
// window or a reconnect) keeps the time it was first stored, so its age is its own and not the
// consumer's: the consumer hands on the messages after it meanwhile. So lagWatch says nothing of it;
// nakResolve's line of each of its failures names it with its delivery count. Nothing else watches
// the GitHub consumer's position; the Dispatch consumer's is watched only while admission holds
// roots for it. JetStream's Consume calls its handler for one message at a time, so observe takes
// no lock.
type lagWatch struct {
	consumer string
	logger   *slog.Logger
	now      func() time.Time
	last     time.Time
}

// observe reads metadata, the message's own, which consumeConsumer parsed; nil, metadata that did
// not parse, and a message delivered again say nothing.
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

// consumeMessage applies one message and reports whether it was handled: acknowledged, or
// terminated once a give-up record of it committed, with JetStream taking the acknowledgement or
// the termination, the two ways a message leaves its consumer's waiting count. A nak is not
// handled: the message waits again. metadata is the message's own, parsed once by
// consumeConsumer; nil is metadata that did not parse, a delivery the record has no key for.
//
// The order the work is done in is the point:
//
//  1. Decode. A message that does not decode is recorded as given up and terminated at once
//     (consumerRun.undecodable), before anything else starts, so it pays for neither a goroutine
//     nor a ticker.
//  2. No fact. Acknowledged at once, and its open failure, where it may have one, deleted after.
//  3. A redelivery, before its handling: noted in the record, which says whether the handler runs
//     at all (consumerRun.noteRedelivery). This is what bounds a message whose handling never
//     ends, since nothing here recovers a panic: the handler that killed the daemon would kill it
//     again.
//  4. Handle, under work, a context of spec.HandlerLimit, with keepInProgress reporting the
//     message in progress every third of AckWait for as long as that work runs (the delivery
//     mechanism: ConsumerSpec.HandlerLimit's comment). A message carrying a fact this consumer
//     applied from another message is first read against the store (consumerRun.appliedCopy):
//     a copy whose fact the store still holds as applied is neither prepared nor applied, and
//     that read's transaction records its position. The work ends the message in no way: it
//     returns a messageOutcome, stop() ends the keeper, and only then does the one terminal call
//     that outcome asks for follow.
//  5. Acknowledged. An applied fact deleted its open failure in its own transaction
//     (streamPosition.record), as a copy appliedCopy found did in its read's, and a duplicate,
//     such a copy among them, writes its line first (logDuplicate); a Dispatch fact Dispatch does
//     not store had its open failure deleted before (dropNotStored); one acknowledged with no
//     transaction has its open failure deleted after.
//  6. Naked: a failure is recorded, and the message given up where the bound or the stream's
//     retention says so, a delivery a daemon stop ended written only for the retention
//     (consumerRun.failed).
//
// The keeper has to stop before that one call rather than in a defer after it. A progress signal
// that reached the server after a nak would stretch the retry the nak asked for: nats-server's
// processNak keeps the entry in o.pending with a timestamp that expires after the nak's delay,
// and progressUpdate resets that timestamp to now, so a one-second retry would become a whole
// AckWait (server/consumer.go). nats.go stops that tick on its own today — a nak marks the
// message acknowledged, so every later signal for it is refused and published nowhere — but that
// guard is the client library's, and what keeps the window between the work and the terminal call
// free of signals is this order.
//
// HandlerLimit is what the held delivery costs: a handler that hangs holds its message for as
// long as it hangs (the delivery mechanism: ConsumerSpec.HandlerLimit's comment). The handler is
// cut at that limit instead, its message naked and delivered again rather than held for the
// length of the hang.
//
// run.names counts the issue events this consumer read named in the old form, and the ones named
// in neither form, which do not decode (issueNames). run.refused is the event ids of the checks
// settlements the decoder refused whose drop it logged, and run.applied the facts it applied or
// found applied (appliedEvents).
func consumeMessage(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, run consumerRun, handlers []Handler) bool {
	spec := run.spec
	decoded, err := decodeMessage(message.Subject(), spec.Project, run.repositories, run.links, message.Data(), spec.RankWatch)
	if err != nil {
		return run.undecodable(ctx, message, metadata, err)
	}
	// A failed run of a watched workflow is the deployment's alert, never a fact and never the
	// controller's (watchedRunAlert). It is delivered before the acknowledgement that every run
	// takes below, since a run decodes to no fact, with the message kept in progress while the
	// delivery and its read run; a delivery that fails is a failed delivery of the message, naked
	// and delivered again, and given up, with the controller told as for any message, once the
	// bound is reached (consumerRun.failed). A route with no topic (alertline.ErrNoTopic) is no
	// such failure: no redelivery reaches a person while the daemon runs with no topic, and a
	// give-up would tell the controller of the run, so the run is acknowledged below, the route's
	// alert line and its line at ERROR saying it reached no one. A successful run is recorded
	// (watchedFolds.end), so the workflow's next failed run alerts anew.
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
	// A Dispatch fact is read back before it applies (handleMessage, readDispatchFact), and the
	// unread fields of the event Dispatch stores take the place of the delivered payload's, so
	// readDispatchFact names those and none of these.
	if decoded.Source != "dispatch" || decoded.Fact == nil {
		for _, field := range decoded.Unread {
			logMessage(spec.Logger, slog.LevelWarn, unreadFieldLine, message, "event_id", decoded.EventID, "field", field)
		}
	}
	// A checks settlement the decoder refused decodes to no fact and is acknowledged below as every
	// such message is, so this line is all that is left of it (dispatch://INFRA-4135 R6): the
	// field refused, and the head, generation and snapshot its payload gives, by which the
	// listener's line that published the settlement is found. It is written once for each event
	// id, so the same settlement delivered again writes no second line.
	if decoded.Refused != nil && run.refused.Add(decoded.EventID) {
		attributes := append([]any{"event_id", decoded.EventID, "reason", decoded.Refused.reason}, decoded.Refused.settlement.attributes()...)
		logMessage(spec.Logger, slog.LevelWarn, "intake: a checks settlement was dropped: the decoder refused it", message, attributes...)
	}
	// A pull request on an issue's branch whose head is not in the event's repository decodes to no
	// fact and is acknowledged below, so this line is all that is left of it: at INFO when it names
	// another repository, a fork; at WARN when it names none, which is a deleted fork or a listener
	// before legion-envoy-v29.1.0, whose every pull-request event the daemon drops.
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

	// A message that decodes to no fact is acknowledged here rather than inside the work, for the
	// reason a message that does not decode is given up above it: it does nothing, and the
	// keeper, its ticker and the deadline would be the whole of its cost. Every consumer hears
	// more of these than of anything else — the Dispatch durable takes every project's issue
	// events, and decodeMessage answers with no fact for an unwatched foreign issue or an event
	// type the daemon does not read. It is also how a message the GitHub consumer's filter
	// no longer takes ends its open failure: it is delivered again and decodes to no fact.
	if decoded.Fact == nil {
		return acknowledged(ctx, message, metadata, run, mayHaveFailed, false)
	}
	if metadata != nil && metadata.NumDelivered >= 2 {
		if decided, handled := run.noteRedelivery(ctx, message, metadata, decoded); decided {
			return handled
		}
	}

	// One message's work is one entry point of the daemon's pool, and it takes a hold mark of its
	// own (pg.Worker): consumers run beside each other on one context. Sharing the mark would
	// let one consumer's transaction refuse another consumer's first connection. A mark per
	// message refuses only the handling that already holds one (poolguard.ErrNestedAcquire).
	// A consumer delivers its messages one at a time, so this
	// mark covers one handling and is gone with it.
	work, cancel := context.WithTimeout(pg.Worker(ctx, pg.ClassSupervise), spec.HandlerLimit)
	defer cancel()
	stop := keepInProgress(work, message, spec.AckWait/3, spec.Logger)
	log := func(level slog.Level, line string, attributes ...any) {
		logMessage(spec.Logger, level, line, message, attributes...)
	}
	position := run.position(metadata, mayHaveFailed)
	// A copy of a fact this consumer applied from another message, which the store still holds as
	// applied, is dropped here, before its fact's preparation and without the pool's fact turn or
	// the fact lock (appliedCopy): Dispatch publishes every issue event under both forms of its
	// name, so the Dispatch durable hears each issue event of the daemon's project twice.
	// handleMessage would find a Dispatch fact's second copy applied before any preparation too
	// (readDispatchFact), but would record it through recordDuplicate, which waits for the turn
	// and takes the lock behind whatever fact applies at that moment; a copy of any other fact
	// would be prepared first. Its position is recorded and its open failure deleted as a
	// duplicate's are, and it writes the duplicate line as ApplyFact's duplicate does.
	if run.appliedCopy(work, metadata, position, decoded) {
		stop()
		logDuplicate(log, decoded, consumerOf(metadata), deliveredCount(metadata))
		return acknowledged(ctx, message, metadata, run, mayHaveFailed, true)
	}
	started := time.Now()
	outcome := handleMessage(run.streamMessage(work, message, metadata), log, position, spec, run.pool, decoded, handlers)
	took := time.Since(started)
	stop()

	// A fact outliving its acknowledgement window is what the progress signal makes harmless,
	// while its signals reach the server in time (the delivery mechanism: HandlerLimit's comment
	// above). So the daemon says when one did: this is the only line that reports how long a fact
	// took, nothing else times one, and the consumer-lag warning (lagWatch) speaks only five
	// minutes late.
	outlived := outcome.kind != outcomeNak && took > spec.AckWait
	// A handler the limit cut is otherwise hard to see while it still holds the message: for as
	// long as it holds, the cut shows neither as repeated preparation work nor as a rising
	// delivery count (the delivery mechanism: HandlerLimit's comment above), and the nak warning
	// nakResolve writes after it names the step and `context deadline exceeded`, which a single
	// read cut at its own AckWait bound also says. This line is the one that names the cut.
	// A live parent context is what tells the limit from the daemon shutting its consumers down.
	// The outcome belongs in the test because the line claims the message was naked and will be
	// delivered again: a deadline can pass after the work committed its fact, or on a read that
	// ignores the context it was handed, and the handling still asks for the acknowledgement
	// below. Such a message was never cut, and saying it was would send an operator looking for a
	// redelivery that is not coming of a fact that is already applied.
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
		// A review that waits for its pull request's recording, and a recorder whose kept reviews
		// kept changing past its local attempts (waitsForRecording), are no failure, but each is
		// recorded as a delivery that ended, so the next delivery does not read it as one that did
		// not end, and neither is given up at the bound (consumerRun.recordFailure).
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
	default: // outcomeAcked
		return acknowledged(ctx, message, metadata, run, mayHaveFailed, false)
	}
}

// acknowledged acknowledges message and then, where it may have an open failure, deletes that
// failure: deleted says the handling deleted it already, in the fact's transaction
// (withStreamPosition) or, for a Dispatch fact Dispatch does not store, in a transaction of its own
// before the acknowledgement (dropNotStored), so only the memory of the consumers made again
// forgets it (remadeFailures); otherwise, for a message handled with no transaction, it is deleted
// in a statement of its own (consumerRun.cleared). It reports whether the client sent the
// acknowledgement; one that was not sent leaves the row, and the message comes back.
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

// outcomeKind is which of the five outcomes a message's handling asks for (messageOutcome).
type outcomeKind int

const (
	// outcomeAcked is the acknowledgement of a message handled with no transaction.
	outcomeAcked outcomeKind = iota
	// outcomeApplied is the acknowledgement of a fact ApplyFact committed, whose transaction
	// deleted the message's open failure.
	outcomeApplied
	// outcomeDuplicate is the acknowledgement of a fact ApplyFact, or the read-back
	// (recordDuplicate), found applied already, whose transaction deleted the open failure too,
	// and whose line the caller writes (logDuplicate).
	outcomeDuplicate
	// outcomeNotStored is the acknowledgement of a Dispatch fact whose event Dispatch does not
	// store (dropNotStored), whose open failure the handling deleted before it asked for this.
	// A replay closes its record as no fact.
	outcomeNotStored
	// outcomeNak is a nak, with what nakResolve names the failure by.
	outcomeNak
)

// messageOutcome is what one message's handling asks of JetStream, with nothing of it taken yet:
// one of the outcomes outcomeKind names, and for a nak what nakResolve logs and the failure. Only
// its five constructors make one. handleMessage returns one rather than ending the message
// itself, so its caller can stop the progress keeper before the one terminal call, and so a
// replay, which has no message to end, reads it as the record's outcome (GiveUps.Replay).
type messageOutcome struct {
	kind    outcomeKind
	what    string
	nakWhat string
	err     error
}

// ackOutcome asks for the acknowledgement of a message handled with no transaction.
func ackOutcome() messageOutcome { return messageOutcome{kind: outcomeAcked} }

// appliedOutcome asks for the acknowledgement of a fact ApplyFact committed.
func appliedOutcome() messageOutcome { return messageOutcome{kind: outcomeApplied} }

// duplicateOutcome asks for the acknowledgement of a fact found applied already.
func duplicateOutcome() messageOutcome { return messageOutcome{kind: outcomeDuplicate} }

// notStoredOutcome asks for the acknowledgement of a Dispatch fact whose event Dispatch does not
// store, with its open failure deleted already.
func notStoredOutcome() messageOutcome { return messageOutcome{kind: outcomeNotStored} }

// nakOutcome asks for the nak nakResolve makes: what failed, which it logs at warn, nakWhat, which
// it logs at error if the nak itself fails, and the failure, whose RetryLater can widen the delay.
// A RetryLater that is Waiting is no failure: nakResolve logs it at info, with a line that says
// the fact waits, in place of what.
// The event both lines name is the caller's own, which holds the decoded message.
func nakOutcome(what, nakWhat string, err error) messageOutcome {
	return messageOutcome{kind: outcomeNak, what: what, nakWhat: nakWhat, err: err}
}

// messageLog writes one line about the message a handling is for: line at level with attributes,
// then the attributes that say which message it is. A delivery's are its subject and its stream
// and delivery sequences (logMessage); a replay's, its subject, its stream sequence and the
// give-up record it replays (GiveUps.Replay).
type messageLog func(level slog.Level, line string, attributes ...any)

// handleMessage does one decoded message's work — for a Dispatch fact its read-back first
// (readDispatchFact), then the reads its fact needs, then the fact's transaction, which records
// position (withStreamPosition) — under work, the deadline context of consumeMessage's handling,
// and says what should become of the message. It acknowledges, naks and terminates nothing, and
// reads nothing of a jetstream.Msg: log writes its lines, and a replay runs it with no message and
// no position (nil). Each read keeps its own AckWait bound, nested under work, so one dependency
// that is slow to answer is cut while the handling as a whole runs to HandlerLimit.
func handleMessage(work context.Context, log messageLog, position *streamPosition, spec ConsumerSpec, pool store.TxPool, decoded decodedMessage, handlers []Handler) messageOutcome {
	// decoded.Fact is never nil here: consumeMessage acknowledges a message that decodes to none
	// before it starts the keeper this work runs under, and a replay answers such a message no fact.
	if decoded.Source == "dispatch" {
		stored, outcome, done := readDispatchFact(work, log, position, spec, pool, decoded)
		if done {
			return outcome
		}
		decoded = stored
	}
	// A review of a pull request the daemon does not record goes to its transaction with no read
	// of GitHub, where it is kept for the path that records the pull request, which reads the pull
	// request's reviews again then (kept.go); a recorded one reads its body and its author's
	// permission first, as before. A message with no stream position cannot be kept, and a review
	// of it is acknowledged with no transaction, as before. A checks settlement needs no read and
	// is not looked up here: its transaction keeps it or applies it.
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
	// A duplicate is answered before the refusal branch, on its own, because it carries no
	// refusal: no handler ran to make one.
	if result.Duplicate {
		return duplicateOutcome()
	}
	// An outdated issue fact is acknowledged as an applied fact is, since its transaction committed
	// its mark and its position.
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

// readDispatchFact reads a decoded Dispatch fact back from Dispatch before any other read and
// before its transaction, so the fact applies only as Dispatch stores the event its envelope's
// event_id names, read by the subject's issue key (decodedMessage.IssueKey) or project
// (decodedMessage.ProjectKey), never by the envelope's topic or payload. It answers the message to
// handle in decoded's place, or the outcome that ends the handling, and done:
//
//  1. An event_id that is not dispatch-<n> (dispatchEventNumber) names no event Dispatch stores:
//     the fact is dropped as not stored (dropNotStored), with no read.
//  2. A fact already recorded (Applied) is a duplicate on whichever issue's subject it came:
//     recordDuplicate keeps a duplicate's bookkeeping, and the handling ends on duplicateOutcome
//     with no read, no preparation and no handler, not even a Reader. An id recordDuplicate finds
//     unmarked goes on to the read.
//  3. The read, within AckWait, by ReadDispatchEvent or ReadDispatchProjectEvent. A failed read
//     naks the message. An empty project-log page is inconclusive and retries to the give-up bound.
//  4. Not stored: an empty issue-feed answer or a higher first project-log id drops the fact
//     (dropNotStored), the line naming Dispatch's answer.
//  5. Stored: decode the event with its matching decoder, and check the rank watch on stored
//     foreign blockers. Its fact and unread fields replace the delivered ones. The stored id
//     keeps the daemon's rank namespace for rank cues. No fact acknowledges without a transaction.
//     A stored event that does not decode is a failed handling.
//
// A replay takes the same steps (GiveUps.Replay), with no position: a fact not stored closes its
// record as no fact, and one recorded closes it as already applied.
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

// dropNotStored ends the handling of decoded, a Dispatch fact whose event Dispatch does not store,
// or whose event_id names none (readDispatchFact): the fact is recorded nowhere and applies
// nothing, so the real event of that id applies when it comes. A message that may have an open
// failure (the position's openFailure: a redelivery, or one of a consumer made again) has it
// deleted first, in a transaction of its own, so no fact a read showed missing is acknowledged
// with a failure left for the sweep to give up; a delete that fails is a failed handling, naked,
// and given up at the thresholds of any failed handling (consumerRun.failed). Once nothing is left
// of it, the line DispatchEventNotStoredLine names it at warn with its raw envelope id, subject
// owner and the sequence its payload claims, then attributes. The message is acknowledged
// (notStoredOutcome).
func dropNotStored(work context.Context, log messageLog, position *streamPosition, pool store.TxPool, decoded decodedMessage, attributes ...any) messageOutcome {
	if err := position.clearFailure(work, pool); err != nil {
		return nakOutcome("delete the open failure of a Dispatch fact Dispatch does not store", "nak the Dispatch fact Dispatch does not store", err)
	}
	log(slog.LevelWarn, DispatchEventNotStoredLine,
		append([]any{"event_id", decoded.EnvelopeID, "issue", decoded.IssueKey, "project", decoded.ProjectKey, "seq", decoded.ClaimedSeq}, attributes...)...)
	return notStoredOutcome()
}

// dispatchEventNumber is the id of the event in Dispatch's feed that eventID, an envelope's
// event_id, names, and whether it names one: eventID is exactly the form Dispatch's publisher
// writes, dispatch-<id> (DispatchEventID), with an id from 1 to the largest int64, the bound
// Dispatch reads ids= with and its events.id bigserial holds, written with no sign and no leading
// zero. Any other event_id names no event Dispatch stores.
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

// logDuplicate writes the duplicate line, at info, for a fact ApplyFact answered
// Result{Duplicate: true} for, for a Dispatch fact the read-back found recorded (recordDuplicate,
// on whichever issue's subject it came), and for a copy consumeMessage dropped before its
// preparation because the store holds its fact as applied from another message
// (consumerRun.appliedCopy): the consumer whose delivery or replay dropped it, the fact's source
// and event id, and JetStream's count of the message's deliveries, then what log names the
// message by.
//
// Nothing else records how often a consumer is handed a fact it has already applied: a duplicate
// is dropped with no trace, since ApplyFact answers it before any handler runs (facts.go), or
// consumeMessage before any preparation, and the message is acknowledged like an applied one.
// This line records every copy dropped, and the lines whose `delivered` is above 1 and that name
// no `replay` are the rate at which JetStream delivers again a fact the consumer had already
// applied.
//
// The line counts every copy a consumer drops, and a JetStream redelivery is one of seven readings
// of it. A `delivered` above 1 on a line that names no `replay` is that redelivery. A
// `replay=<record id>` is the operator's or the controller's replay of a give-up
// (GiveUps.Replay), whose `delivered` is the count the record kept. A `delivered` of 1 is a
// second reading of one fact, in one of five ways: Dispatch's two copies of each issue event, one
// under each form of its name (dispatch://INFRA-3862), the second of them on the Dispatch
// durable; the listener's mention fan-out, which publishes a review or a comment that mentions
// the trigger on each of its mention topics beside its own as one fact under one dedupe key
// (decode.go, factID); a durable consumer created again at the last message it applied, which is
// delivered that message once more (openConsumer); a GitHub delivery the listener publishes
// again, which reaches the stream only where its own duplicate window did not refuse it; and,
// under a configured rename, the copy published under the repository's other name, which carries
// the same fact on a subject of its own. A `delivered` of 0 is a delivery whose metadata did not
// parse, which leaves the consumer empty too: the line is written all the same, since the
// duplicate happened and a line without its metadata is better evidence than no line. So the
// subject, the delivery count and the replay are what tell them apart. A copy of a fact this
// consumer applied from another message since it started costs one transaction, which reads the
// fact's mark and writes the copy's position, with no fact turn and no fact lock
// (consumerRun.appliedCopy); every other line is the consumer's share of what the fact turn and
// the fact lock cost before the dedupe (ApplyFact, recordDuplicate).
func logDuplicate(log messageLog, decoded decodedMessage, consumer string, delivered uint64) {
	log(slog.LevelInfo, "an intake fact was delivered again and dropped as already applied",
		"consumer", consumer,
		"source", decoded.Source,
		"event_id", decoded.EventID,
		"delivered", delivered,
	)
}

// consumerOf is the durable consumer of a delivery, "" for metadata that did not parse.
func consumerOf(metadata *jetstream.MsgMetadata) string {
	if metadata == nil {
		return ""
	}
	return metadata.Consumer
}

// recordedPullRequest says whether the daemon records the pull request a review names
// (PullRequestReview), by repository and number as the workflow looks it up
// (record.PullRequestRecorded), and is true for every other fact. It asks under the name the fact
// carries and then, when that finds nothing, under the other name of the pair that names it
// (ghrepo.Under, ConsumerSpec.Renames), as the workflow reads the row: a pull request already open
// when its repository was transferred is recorded under the name it moved from, while the fact
// names the one it moved to. It is one read-only transaction per name within the one AckWait, made
// before the review's GitHub read (resolveReviewPermission), so a review of a pull request the
// daemon does not record costs no GitHub read: it is kept with none (kept.go), and the path that
// records its pull request reads the pull request's reviews from GitHub. A pull request recorded
// after this read and before the review's transaction is found there, and the review is applied
// again on its next delivery, which reads it (errWaitForRecording).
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

// prepareRepository runs ConsumerSpec.PrepareRepository for a Dispatch issue fact, within AckWait,
// and is the fact to apply. Every other fact passes through untouched.
func prepareRepository(ctx context.Context, spec ConsumerSpec, fact Fact) (Fact, error) {
	issue, ok := fact.(DispatchIssue)
	if !ok || spec.PrepareRepository == nil {
		return fact, nil
	}
	read, cancel := context.WithTimeout(ctx, spec.AckWait)
	defer cancel()
	return spec.PrepareRepository(read, issue)
}

// prepareArtifact runs ConsumerSpec.PrepareArtifact for a Dispatch review or version fact, within
// AckWait, and is the fact to apply. Every other fact passes through untouched.
func prepareArtifact(ctx context.Context, spec ConsumerSpec, fact Fact) (Fact, error) {
	artifact, ok := fact.(DispatchArtifact)
	if !ok || spec.PrepareArtifact == nil {
		return fact, nil
	}
	read, cancel := context.WithTimeout(ctx, spec.AckWait)
	defer cancel()
	return spec.PrepareArtifact(read, artifact)
}

// resolveReviewPermission fills a review's AuthorCanWrite from ConsumerSpec.ReviewPermission
// (ResolveAuthorCanWrite), before the fact enters its transaction, within AckWait. Every other fact
// passes through untouched.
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
// answer. Only a review that decides (Decides), or GitHub's dismissal of one, and that names its
// author is looked up: a comment decides nothing whoever writes it, so it costs no GitHub call, and
// a dismissal delivered before its submission decides in its place (workflow's review). No reader
// (a test, or a daemon without one) leaves AuthorCanWrite false. A failed read is returned with the
// review unchanged.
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

// nakResolve naks message, whose delivery delivered failed as outcome says, at the delay that
// delivery earns (retryDelay: the doubled nak delay, or a longer RetryLater wait in outcome.err),
// logging outcome.what, the delay and the delivery count at warn, and outcome.nakWhat at error if
// the nak itself fails. A RetryLater that is Waiting is no failure: its line is at info and says
// the fact waits.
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

// ackMessage acknowledges message and reports whether the client sent the acknowledgement, logging
// the failure when it did not.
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
		// A route with no topic is never refused.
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

// githubHearsNoRepository is the GitHub consumer's one filter while GitHub intake hears no
// repository and watches no workflow (githubConsumerConfig): a subject Envoy publishes no
// repository's event on, since a GitHub owner's login never begins with a hyphen. A consumer with
// no filter would hear every subject of the stream.
const githubHearsNoRepository = "notifications.github.-.-"

// githubFilters hear webhook and settlement topics for each repository, plus an explicit
// Event Streams follow for the conflict, read and unwatched facts. Raw CI copies are not decoded.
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
	return consumernames.DaemonConsumerName(project, consumernames.DaemonDispatch)
}

func githubConsumerName(project string) string {
	return consumernames.DaemonConsumerName(project, consumernames.DaemonGitHub)
}

// WakeConsumerName is the durable consumer of project's daemon that reads the listener's wake
// reports (legionWakeSubject). A test that waits for the daemon to have taken a wake report reads
// this consumer's acknowledgement floor.
func WakeConsumerName(project string) string {
	return consumernames.DaemonConsumerName(project, consumernames.DaemonWake)
}

// previousConsumerNames are the durable consumers of the notification stream that earlier releases
// of the daemon made for project and that this release no longer opens, each spelled as the release
// that made it spelled it. OpenConsumers deletes each at every start (deletePreviousConsumers), and
// deletes no other consumer. legion-go-<project>-dispatch-server is the durable on Dispatch's
// server.started announcement, which releases v13.19.0 to v19.29.3 opened and v19.30.0 stopped
// opening.
//
// A release that renames one of the consumers this one opens adds the old name here. The delete of
// each name here, $JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.<name>, must be in the grant of the
// daemon's NATS user before a release that lists the name reaches the daemon: otherwise NATS refuses
// the delete at every start, and the consumer stays on the stream.
func previousConsumerNames(project string) []string {
	return natsgrant.DaemonEarlierConsumers(project)
}
