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
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsversion"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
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
	// privateCreateBound bounds each try of a private consumer's create, the read of its info
	// included (openPrivate). NATS answers a publish the grant refuses with an asynchronous error
	// alone, so a refused create waits its whole bound out, and the boot's own deadline (30 s)
	// would otherwise be spent on it.
	privateCreateBound = 5 * time.Second
	// defaultPrivateRetry is how long Run waits between two tries of a private consumer whose
	// create did not go through (ConsumerSpec.PrivateRetry).
	defaultPrivateRetry = 30 * time.Second
	// startCheckWait is how long createConsumer waits for the first message of a consumer it
	// created at a stored position, the message it checks the start against (checkStart).
	startCheckWait = 2 * time.Second
)

// boundedReadsPerFact is the most bounded reads one fact's handling makes, each of them bounded
// at AckWait. A review makes three — whether its pull request is recorded (recordedPullRequest),
// its truncated body (resolveReviewBody) and its author's repository permission
// (resolveReviewPermission) — and handleMessage makes them one after another, so they add up
// rather than overlap. A Dispatch fact makes at most two windows: its read-back from Dispatch
// (readDispatchFact, ConsumerSpec.ReadDispatchEvent or ReadDispatchProjectEvent), then its preparation
// (prepareRepository or prepareArtifact), if needed. Rank cues need no preparation.
// Every other fact makes one read or none. The operator's sentence for the limit names the review's three reads
// (daemon.IntakeHandlerLimitLine), written by hand there, so a read added here has to be named
// there by hand too.
const boundedReadsPerFact = 3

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
// So the bounded reads never take more than three quarters of the limit.
//
// That one window of headroom is a judgement, and what it is a judgement about is the lock wait:
// ApplyFact's wait on pg_advisory_xact_lock(hashtext('legion.apply_fact')) cannot be derived from
// the window at all, because Run works every consumer of the project's table at once and the
// daemon's own lifecycle writes take the same lock, so what a fact waits for is what else is
// applying, not how long a read is given. The limit therefore states a share — a quarter of it
// left for the unbounded part — instead of a duration.
//
// The floor is there so that every window at or below 2m30s keeps the ten minutes this daemon has
// always had, which leaves every existing caller and the default configuration unchanged. An
// ackWait of zero or less, which normalizedSpec has defaulted away before it asks, derives a
// bound at or below zero and so yields the floor too.
func HandlerLimitFor(ackWait time.Duration) (limit time.Duration, derived bool) {
	bound := WindowsPerLimit * ackWait
	return max(bound, defaultHandlerLimit), bound > defaultHandlerLimit
}

// ConsumerSpec is the caller-supplied durable-consumer configuration. The daemon owns its project
// and the repositories GitHub intake hears at boot (SetRepositories changes them at runtime);
// intake owns the stream and the consumer table (natsgrant.DaemonConsumers).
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
	// Watched workflows may belong to repositories this daemon does not serve.
	// Their failed-run alerts are independent of the fact decoder's repository set.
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
	// makes the cancelled run quiet (watchedRunAlert). None alerts every cancelled run, naming the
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
	// PrivateRetry is how long Run waits between two tries of a private consumer of the table
	// whose create did not go through (openPrivate); none is defaultPrivateRetry, 30 s. Only a
	// test sets it.
	PrivateRetry time.Duration
	// ProbeConn is what the probe of each Dispatch consumer sends its create on (probes); none is
	// the connection the consumers are opened on (jetstream.JetStream.Conn). Only a test sets it,
	// to a connection that refuses, never answers, or answers another probe's info.
	ProbeConn ProbeConn
	// WakeOutbox wakes the outbox lane that runs kind for issue once a give-up's transaction has
	// committed a notice of it (the controller's intake-gave-up notice, which each give-up
	// statement of the record counts it in), as the daemon's records wake a lane for every row
	// they write. None (a test) wakes nothing, and the outbox's sweep finds the row.
	WakeOutbox func(issue string, kind record.OutboxKind)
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
	// Now is the clock Consumers reads when it records a consumer opened or a message handled,
	// and when Lag measures a stall and the age of the last acknowledgement. Nil means time.Now.
	Now func() time.Time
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
	// ReviewBody restores a review-App review's full body from GitHub when Envoy's normalizer
	// capped it (PullRequestReview.BodyTruncated), since the capped body can cut the trailing
	// Legion footer the workflow reads to tell the reviewer's review from any other review-App
	// session's (PullRequestReview.LegionSession). It is read here, before the fact is applied,
	// within AckWait, the same bound on the one read rather than on the delivery (ReviewPermission),
	// and only for a review the review App submitted, with an id and a truncated body
	// (resolveReviewBody); a failed read is returned, and the message is retried the same way a
	// failed ReviewPermission read is. No resolver (a test, or a daemon without one) leaves every
	// truncated review's body capped.
	ReviewBody func(ctx context.Context, review PullRequestReview) (string, error)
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
	// windows, one fewer than a review (boundedReadsPerFact). A foreign rank cue needs only the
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

// Consumers uses the grant's table so each create names one consumer and one filter.
// A private consumer can remain unopened while the public consumers continue; its
// bounded retries and probes keep that refusal from stopping boot or releasing a hold.
type Consumers struct {
	spec   ConsumerSpec
	pool   store.TxPool
	js     jetstream.JetStream
	table  []*tableConsumer
	probes *probes

	remade     *remadeFailures
	sweepEvery time.Duration

	mu       sync.Mutex
	repos    []ghrepo.Repository
	ranked   []string
	links    *linkIndex
	catchUps catchUps
}

type targetReading struct {
	last    lastStored
	omitted bool
}

// catchUps tracks filters omitted from a reconcile target until a position reading finds their
// consumers caught up. A later target can raise the sequence a consumer must acknowledge, even
// if admission keeps its original target.
type catchUps struct {
	mu      sync.Mutex
	next    uint64
	entries map[*tableConsumer]catchUp
}

// catchUp holds the highest sequence confirmed by a probe. Each omission needs a new
// confirmation without lowering that sequence. The generation keeps a position reading
// in flight from confirming or clearing a newer omission.
type catchUp struct {
	generation uint64
	seq        uint64
	confirmed  bool
}

func (e catchUp) tracked() bool { return e.generation != 0 }

func (e catchUp) reached(floor int64) bool { return e.confirmed && floor >= int64(e.seq) }

// merge records a complete target reading without discarding or lowering any entry.
func (s *catchUps) merge(table []*tableConsumer, readings []targetReading) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, reading := range readings {
		consumer := table[i]
		entry := s.entries[consumer]
		switch {
		case reading.omitted:
			if s.entries == nil {
				s.entries = make(map[*tableConsumer]catchUp)
			}
			s.next++
			entry.generation = s.next
			entry.confirmed = false
			s.entries[consumer] = entry
		case !reading.omitted && entry.tracked():
			entry.seq = max(entry.seq, reading.last.seq)
			entry.confirmed = true
			s.entries[consumer] = entry
		}
	}
}

func (s *catchUps) snapshot(consumer *tableConsumer) catchUp {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entries[consumer]
}

// observe applies a position reading to the entry it read for. If a concurrent reading changes
// the entry during the read, the next position reading checks that entry.
func (s *catchUps) observe(consumer *tableConsumer, before catchUp, reading dispatchReading) DispatchConsumerPosition {
	s.mu.Lock()
	defer s.mu.Unlock()
	position := reading.DispatchConsumerPosition
	entry := s.entries[consumer]
	if !entry.tracked() {
		return position
	}
	if entry == before {
		if !entry.confirmed && reading.confirmed {
			entry.seq = max(entry.seq, reading.last.seq)
			entry.confirmed = true
			s.entries[consumer] = entry
		}
		if entry.confirmed && (position.Idle || entry.reached(position.AckFloorStream)) {
			delete(s.entries, consumer)
			// Messages beyond the catch-up sequence do not block this hold.
			position.Idle = true
			return position
		}
	}
	position.Idle = false
	position.Unread = !entry.confirmed
	position.CatchUpPending = entry.confirmed
	return position
}

// A private opener runs beside position and lag readings, so its handle and last
// refusal share a lock.
type tableConsumer struct {
	natsgrant.DaemonConsumer
	progress *consumerProgress

	mu      sync.Mutex
	handle  jetstream.Consumer
	refused error
}

// open is the consumer's handle, nil while no create or update of it went through.
func (t *tableConsumer) open() jetstream.Consumer {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.handle
}

// state is the consumer's handle, nil while no create or update of it went through, and the error
// of its last create or update that did not.
func (t *tableConsumer) state() (jetstream.Consumer, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.handle, t.refused
}

// notOpened keeps err, the error of a create or update of the consumer that did not go through.
func (t *tableConsumer) notOpened(err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.refused = err
}

// opened keeps handle, the consumer's as the create or update that went through at at answered it.
func (t *tableConsumer) opened(handle jetstream.Consumer, at time.Time) {
	t.mu.Lock()
	t.handle = handle
	t.mu.Unlock()
	t.progress.open(at)
}

// A NATS server that can skip a message on a consumer filtering on a wildcard and a literal at the
// same token is refused before any consumer is opened, naming its version and the fixed releases
// (envoy's natsversion.ConnectedRefusal, the rule the listener refuses one by): the stream is the
// listener's, whose session consumers filter so and need such a server. The daemon's boot ends on
// the error.
// The version is decided on one the connection reports: a connection reconnecting or draining when
// the boot reaches this is looked at again, within ctx (the boot attempt's 30 s bootTimeout, the
// bound the first consumer's read after this has), and is never read as a server of no version.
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
	if err := natsversion.ConnectedRefusal(ctx, js.Conn()); err != nil {
		return nil, fmt.Errorf("open the intake consumers: %w", err)
	}
	spec, err := normalizedSpec(spec)
	if err != nil {
		return nil, err
	}
	rows, err := natsgrant.DaemonConsumers(spec.Project)
	if err != nil {
		return nil, fmt.Errorf("open the intake consumers: %w", err)
	}
	var probeConn ProbeConn = js.Conn()
	if spec.ProbeConn != nil {
		probeConn = spec.ProbeConn
	}
	consumers := &Consumers{spec: spec, pool: pool, js: js, probes: &probes{conn: probeConn}, remade: &remadeFailures{},
		sweepEvery: failureSweepEvery, repos: slices.Clone(spec.Repositories), links: newLinkIndex(spec.Renames)}
	for _, row := range rows {
		consumers.table = append(consumers.table, &tableConsumer{DaemonConsumer: row, progress: &consumerProgress{}})
	}
	if err := consumers.openPublic(ctx); err != nil {
		return nil, err
	}
	var opens sync.WaitGroup
	for _, consumer := range consumers.table {
		if consumer.Private {
			opens.Go(func() { consumers.openPrivate(ctx, consumer) })
		}
	}
	opens.Wait()
	deletePreviousConsumers(ctx, js, spec)
	return consumers, nil
}

// previousConsumerDeleteBound bounds the delete of one earlier release's consumer
// (deletePreviousConsumers). NATS answers a publish it refuses with an asynchronous -ERR alone, so
// the delete of a daemon whose user lacks its grant never answers. Without this bound such a
// delete would hold every start to the end of the boot attempt's 30 s bootTimeout, the bound
// OpenConsumers runs in; with it, the refusal costs each start this much.
const previousConsumerDeleteBound = 2 * time.Second

// deletePreviousConsumers deletes from the notification stream each consumer an earlier release of
// the daemon made for spec.Project and no longer opens (natsgrant.DaemonEarlierConsumers).
// Each delete is one CONSUMER.DELETE request of that name and nothing before it: no list or info
// call, which a daemon's user may be refused while it holds the delete of exactly these names.
// A delete JetStream answers with 10014, consumer not found, is done: the consumer is gone already,
// as it is at every start after the one that deleted it. A delete cut by a cancel of ctx logs
// nothing and ends the deletes: the daemon stops, and its next start sends them again. A delete
// not answered in time, within previousConsumerDeleteBound or before ctx's own deadline,
// whichever comes first, is logged at warn with the consumer, the delete's subject, the bound and
// the error, saying that a NATS that is only slow may still delete the consumer: every delete the
// user's grant lacks is one, since NATS refuses it without an answer. Any other failure is logged
// at warn with the consumer, the subject and the error. Either way the start goes on: the consumer
// holds nothing this release reads, and the next start sends the delete again.
func deletePreviousConsumers(ctx context.Context, js jetstream.JetStream, spec ConsumerSpec) {
	for _, name := range natsgrant.DaemonEarlierConsumers(spec.Project) {
		deleting, cancel := context.WithTimeout(ctx, previousConsumerDeleteBound)
		err := js.DeleteConsumer(deleting, notificationStream, name)
		cancel()
		switch {
		case err == nil:
			spec.Logger.Info("intake: an earlier release's durable consumer is deleted", "consumer", name)
		case errors.Is(err, jetstream.ErrConsumerNotFound):
		case errors.Is(ctx.Err(), context.Canceled):
			return
		case errors.Is(err, context.DeadlineExceeded):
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

// openPublic opens each public consumer in table order. It updates an existing consumer in
// place and stops at the first read, create or update that fails. A row that starts after another
// consumer (DaemonConsumer.StartsAfter) and is missing starts just after that consumer's
// acknowledgement floor as the stream held it before this boot updated it: the table opens the
// consumer it starts after first, and its info is read before its update.
func (c *Consumers) openPublic(ctx context.Context) error {
	floors := map[string]uint64{}
	for _, consumer := range c.table {
		if consumer.Private {
			continue
		}
		existing, err := c.readConsumer(ctx, consumer.Name)
		if err != nil {
			return c.notOpened(consumer.Name, err)
		}
		if existing != nil {
			floors[consumer.Name] = existing.CachedInfo().AckFloor.Stream
		}
		var after *uint64
		if floor, found := floors[consumer.StartsAfter]; found && consumer.StartsAfter != "" {
			after = &floor
		}
		handle, err := c.openConsumer(ctx, consumer.DaemonConsumer, existing, after)
		if err != nil {
			return c.notOpened(consumer.Name, err)
		}
		consumer.opened(handle, c.spec.Now())
	}
	return nil
}

// notOpened is the error that stops the boot on a public consumer NATS did not open, naming the
// consumer and the project.
func (c *Consumers) notOpened(name string, err error) error {
	return fmt.Errorf("open the durable consumer %s of project %s on stream %s: %w", name, c.spec.Project, notificationStream, err)
}

// openPrivate makes one try of consumer's create or update, a private consumer's, within
// privateCreateBound, and reports whether it went through. One that does not, for any cause, is
// kept as the consumer's refusal, which Lag names, is logged at warn with the consumer, the
// project and the error, and stops nothing: OpenConsumers makes the first try, and Run tries again
// (retryPrivate).
func (c *Consumers) openPrivate(ctx context.Context, consumer *tableConsumer) bool {
	try, cancel := context.WithTimeout(ctx, privateCreateBound)
	defer cancel()
	existing, err := c.readConsumer(try, consumer.Name)
	if err == nil {
		var handle jetstream.Consumer
		if handle, err = c.openConsumer(try, consumer.DaemonConsumer, existing, nil); err == nil {
			consumer.opened(handle, c.spec.Now())
			return true
		}
	}
	consumer.notOpened(err)
	if ctx.Err() == nil {
		c.spec.Logger.Warn("intake: a private consumer was not opened; the daemon goes on without it and tries it again",
			"consumer", consumer.Name, "project", c.spec.Project, "retry", c.spec.PrivateRetry.String(), "error", err)
	}
	return false
}

// SetRankProjects replaces the projects, beside the daemon's own, whose project.updated the intake
// applies: the projects its delivery rank reads (internal/daemon's readDeliveryRank). It makes no
// JetStream call: the project consumer hears every project's update (its one filter,
// notifications.dispatch.project.*.project.updated), and the decoder gives no fact for an update
// of a project that is neither the daemon's own nor in this set (decodeMessage), so a project
// added here needs no consumer create or update and no grant of its own. An update of it
// delivered before the add was acknowledged as it passed, and one delivered after it is applied.
// A key that is no project key is refused, with an error that names it, and changes nothing.
func (c *Consumers) SetRankProjects(projects []string) error {
	for _, project := range projects {
		if !claim.IsProjectKey(project) {
			return fmt.Errorf("%q is no project key", project)
		}
	}
	ranked := slices.Compact(slices.Sorted(slices.Values(projects)))
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ranked = ranked
	return nil
}

func (c *Consumers) rankProjects() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ranked
}

// SetRepositories replaces the repositories GitHub intake hears: the set the decoder accepts an
// event's repository from, under the lock every decode reads it under. It makes no JetStream call:
// the GitHub consumer hears every repository's events (its one filter, notifications.github.>),
// and the decoder acknowledges with no fact an event of a repository the set does not hold
// (decodeGitHubFact), so a repository added here needs no consumer create or update and no grant
// of its own. An event of it delivered before the add was acknowledged as it passed, and one
// delivered after it is applied. No repository is a daemon that serves none yet; a zero one is
// refused.
func (c *Consumers) SetRepositories(repositories []ghrepo.Repository) error {
	if slices.ContainsFunc(repositories, ghrepo.Repository.IsZero) {
		return fmt.Errorf("GitHub intake cannot hear a zero repository")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.repos = slices.Clone(repositories)
	return nil
}

// repositories is the set GitHub intake hears now.
func (c *Consumers) repositories() []ghrepo.Repository {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.repos
}

func (c *Consumers) Records() Records {
	return Records{Pool: c.pool, Spec: c.spec, Repositories: c.repositories, links: c.links, RankProjects: c.rankProjects}
}

// readConsumer reads the consumer named name (CONSUMER.INFO), nil with no error where the stream
// holds none.
func (c *Consumers) readConsumer(ctx context.Context, name string) (jetstream.Consumer, error) {
	consumer, err := c.js.Consumer(ctx, notificationStream, name)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return nil, nil
	}
	return consumer, err
}

// openConsumer applies row's single filter. It updates an existing consumer in place, preserving
// its start policy and delivery position, or creates it if missing (createConsumer), after, where
// not nil, being the acknowledgement floor of the consumer row starts after (StartsAfter). The
// request subject names the consumer and its filter.
func (c *Consumers) openConsumer(ctx context.Context, row natsgrant.DaemonConsumer, existing jetstream.Consumer, after *uint64) (jetstream.Consumer, error) {
	config := jetstream.ConsumerConfig{Durable: row.Name, FilterSubject: row.Filter, AckPolicy: jetstream.AckExplicitPolicy, AckWait: c.spec.AckWait}
	if existing == nil {
		return c.createConsumer(ctx, row, config, after)
	}
	created := existing.CachedInfo().Config
	config.DeliverPolicy, config.OptStartSeq, config.OptStartTime = created.DeliverPolicy, created.OptStartSeq, created.OptStartTime
	return c.js.CreateOrUpdateConsumer(ctx, notificationStream, config)
}

// createConsumer creates row's consumer, which the stream does not hold, as config, at the first
// of these starts that applies:
//
//  1. its own stored position (consumer_positions, recordStreamPosition), the stream time of the
//     last message it applied, so the messages published while it was missing are delivered; the
//     one at that time, which it applied, is delivered again and dropped as a duplicate
//     (processed_events). The position moves only when a fact is applied or a message is given
//     up, never for a message acknowledged without a transaction, so on a quiet project an old
//     position is no sign of loss. The start is checked on the consumer's own first message
//     (checkStart);
//  2. just after after, the acknowledgement floor of the consumer row starts after
//     (DaemonConsumer.StartsAfter) as the stream held it before this boot updated it, where that
//     consumer exists: an earlier release delivered row's messages on it, so every one it has not
//     acknowledged, delivered or stored after its floor, is delivered here, and one it applied out
//     of order above the floor is delivered again and dropped as a duplicate (processed_events);
//  3. the next message for a public consumer, so it does not replay retained history into
//     admission, or the first retained message of the filter for a private consumer (DeliverAll),
//     since no public consumer delivers private messages.
//
// A consumer that starts at its stored position may redeliver messages with open failures.
// Read those failures into remade so a successful delivery clears them (remadeFailures). A consumer
// that starts at the next message replays none of them. The sweep gives up those it moves past.
// No start requires a read of stream state.
func (c *Consumers) createConsumer(ctx context.Context, row natsgrant.DaemonConsumer, config jetstream.ConsumerConfig, after *uint64) (jetstream.Consumer, error) {
	project, logger := c.spec.Project, c.spec.Logger
	at, stored, err := storedStreamTime(ctx, c.pool, row.Name)
	if err != nil {
		return nil, err
	}
	if stored {
		if err := readRemadeFailures(ctx, c.pool, project, row.Name, c.remade); err != nil {
			return nil, err
		}
		config.DeliverPolicy, config.OptStartTime = jetstream.DeliverByStartTimePolicy, &at
		consumer, err := c.js.CreateConsumer(ctx, notificationStream, config)
		if err != nil {
			return nil, err
		}
		logger.Info("intake: a missing durable consumer is created at the last message it applied",
			"consumer", row.Name, "start", at.UTC().Format(time.RFC3339Nano))
		checkStart(consumer, logger, row.Name, at)
		return consumer, nil
	}
	if after != nil {
		config.DeliverPolicy, config.OptStartSeq = jetstream.DeliverByStartSequencePolicy, *after+1
		logger.Info("intake: a missing durable consumer is created just after the acknowledgement floor of the earlier consumer that delivered its messages",
			"consumer", row.Name, "earlier", row.StartsAfter, "start_seq", config.OptStartSeq)
		return c.js.CreateConsumer(ctx, notificationStream, config)
	}
	config.DeliverPolicy = jetstream.DeliverNewPolicy
	if row.Private {
		config.DeliverPolicy = jetstream.DeliverAllPolicy
	}
	return c.js.CreateConsumer(ctx, notificationStream, config)
}

// checkStart fetches the first message of consumer, just created at the stored stream time at
// (createConsumer), within startCheckWait, compares its stream time with at and naks it, so the
// consumer hands it to Run again. It needs no read of the stream: a first message stored after
// the position means the stored message is no longer in the stream (its 72 hours ran out, it was
// purged, or the stream was made again). The check runs at creation, so a boot that stops after
// OpenConsumers has already logged it. The stored time keeps microseconds and the stream's
// nanoseconds, so the message's is truncated before they are compared. A later first message is
// warned of: the daemon applied none of the messages between, and nothing replays them. No
// message within the wait is logged at info as a start that could not be checked. The nak hands
// the message to Run as a second delivery, which the record notes as a redelivery and its success
// clears (consumerRun.noteRedelivery, consumerRun.mayHaveFailed).
func checkStart(consumer jetstream.Consumer, logger *slog.Logger, durable string, at time.Time) {
	start := at.UTC().Format(time.RFC3339Nano)
	batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(startCheckWait))
	if err != nil {
		logger.Info("intake: a missing durable consumer's start could not be checked: its first message could not be fetched",
			"consumer", durable, "start", start, "error", err)
		return
	}
	var first jetstream.Msg
	for message := range batch.Messages() {
		if first == nil {
			first = message
		}
	}
	if first == nil {
		attributes := []any{"consumer", durable, "start", start}
		if err := batch.Error(); err != nil {
			attributes = append(attributes, "error", err)
		}
		logger.Info("intake: a missing durable consumer's start could not be checked: no message reached it within the wait", attributes...)
		return
	}
	if metadata, err := first.Metadata(); err == nil && metadata.Timestamp.Truncate(time.Microsecond).After(at) {
		logger.Warn("intake: a missing durable consumer's last applied message is no longer in the stream; events published between may have been missed: the daemon applied none of them, and nothing replays them, so an issue one of them would have moved waits for its next event",
			"consumer", durable, "start", start, "first", metadata.Timestamp.UTC().Format(time.RFC3339Nano))
	}
	if err := first.Nak(); err != nil {
		logger.Warn("intake: the message a missing durable consumer's start was checked on was not handed back; it is delivered again when its acknowledgement window ends",
			"consumer", durable, "error", err)
	}
}

// DispatchTarget is the reconcile target: the largest last stored sequence over the filters of the
// table's Dispatch consumers (DaemonConsumer.Dispatch), each read from its own probe (probes), 0
// where none of them stores a message. Boot reads it after Reconcile's own Dispatch listing (not
// before: a message published between an earlier read and the listing would be in the listing but
// not counted), so any record the listing shows behind Dispatch's log is caught up only once each
// Dispatch consumer's ack floor reaches this position, or the consumer is idle
// (DispatchConsumerPosition.Reached): a stream position, not a per-issue or per-message count, so
// it needs no correction for redelivery, a nak, or messages the consumers' filters never match. It
// reads no stream state and no stored message, so a daemon held to its projects reads it with its
// probes' creates alone. The filters are read together, so probes that go unanswered cost the
// reading one probeBound, not one each.
//
// A private Dispatch consumer that is not open counts through its probe. If that probe is
// unconfirmed while ctx is still active, the reading omits the filter, logs a warning and tracks
// the filter for catch-up. Intake can apply public events while the hold waits for that filter.
// An unconfirmed probe of an open consumer is tried again every probeRetry until it confirms or
// ctx ends. If ctx ends with a probe unconfirmed, the error wraps ErrTargetUnconfirmed and the
// reading changes neither the target nor the tracked filters.
func (c *Consumers) DispatchTarget(ctx context.Context) (int64, error) {
	group, ctx := errgroup.WithContext(ctx)
	readings := make([]targetReading, len(c.table))
	for i, consumer := range c.table {
		if !consumer.Dispatch {
			continue
		}
		group.Go(func() error {
			last, omitted, err := c.targetOf(ctx, consumer)
			if err != nil {
				return err
			}
			readings[i] = targetReading{last: last, omitted: omitted}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return 0, err
	}
	c.catchUps.merge(c.table, readings)
	var target uint64
	for _, reading := range readings {
		target = max(target, reading.last.seq)
	}
	return int64(target), nil
}

// targetOf reads the filter's last stored sequence and reports whether the target omits the
// filter. An unopened private consumer gets one probe. Other consumers retry unconfirmed probes
// every probeRetry. If ctx ends with no confirmed reading, no filter is omitted.
func (c *Consumers) targetOf(ctx context.Context, consumer *tableConsumer) (lastStored, bool, error) {
	for {
		last, err := c.probes.last(ctx, consumer.DaemonConsumer)
		if err == nil {
			return last, false, nil
		}
		if ctx.Err() == nil && consumer.Private && consumer.open() == nil {
			c.spec.Logger.Warn("intake: a private Dispatch consumer is not open and its probe is unconfirmed, so the reconcile target omits its filter",
				"consumer", consumer.Name, "probe", consumer.Probe, "project", c.spec.Project, "error", err)
			return lastStored{}, true, nil
		}
		select {
		case <-ctx.Done():
			return lastStored{}, false, fmt.Errorf("%w: the probe %s of the Dispatch consumer %s: %w", ErrTargetUnconfirmed, consumer.Probe, consumer.Name, err)
		case <-time.After(probeRetry):
		}
	}
}

// DispatchPosition is the position of the table's Dispatch consumers (DaemonConsumer.Dispatch)
// taken together, read fresh from JetStream: the measurement Reconcile holds against
// DispatchTarget (DispatchConsumerPosition.Reached). It is idle when every Dispatch consumer is,
// and its ack floor is the lowest among those that are not, or the highest of all when every one
// is: a hold is released once each Dispatch consumer has acknowledged every message to the target
// or has nothing left, so every Dispatch event stored before the reading is then applied. Each
// open consumer's info is read through a handle of its own (js.Consumer: one CONSUMER.INFO
// request, the handle's cached info that answer), never the one Run consumes, so a position read
// while Run starts shares nothing with it. Nothing here may wait for Run instead: the boot's
// reconcile reads the position before Run starts, and pollHoldRelease beside it.
//
// An open consumer's idle is confirmed, not its counts alone. nats-server answers a publish once
// it has stored the message, and only then queues the message for the stream's consumers, where a
// goroutine of the stream's own adds it to each matching consumer's pending count (v2.15.1:
// stream.go processJetStreamMsgWithBatch sends the PubAck, then pushes to sigq;
// signalConsumersLoop calls consumer.processStreamSignal, which raises npc). Until that goroutine
// runs, CONSUMER.INFO counts the message neither pending nor awaiting an ack, so a reading taken
// just after the publish answered read idle while the message waited on the stream, and Reconcile
// decided at once a key that message would still change. So when a consumer's counts say nothing
// waits, the reading then reads its filter's last stored message from its probe (probes), and a
// message stored after the consumer's delivered sequence is waiting whatever the counts say.
//
// A private Dispatch consumer that is not open yet (openPrivate) is read through its probe alone:
// idle where its filter stores nothing, and not idle at ack floor 0 where it stores a message, so
// a hold waits while its opener tries again, and the consumer, once open, starts at its filter's
// first stored message. Where its probe is unconfirmed too, the daemon can read nothing of its
// filter: the reading is Unread, which no target reaches, and says so at warn. An omitted filter
// is CatchUpPending once a probe confirms its sequence. A later omission makes it Unread again
// without lowering its sequence. Only a position that sees the consumer idle or acknowledging
// through its confirmed sequence clears the entry.
//
// The probe of an open consumer can be unconfirmed: its create's bound passes on a loaded server or
// with no stream leader, or the daemon's user lacks it (NATS refuses by not answering, so it too
// ends at the bound). DispatchPosition, the reading pollHoldRelease takes on its ticker, then keeps
// that consumer's counted idle and says so at warn: a daemon whose probe goes unanswered must still
// release its holds, and the poller reads again at its next tick. ReconcilePosition, the reading a
// reconcile decides on at once, reads such a consumer as not idle instead, so the keys a listing
// shows behind their log stay held until the poller releases them. A consumer left out of the
// target is not counted idle on its counts alone in either reading. Only a reading whose ctx ended
// is an error, beside an info that could not be read. The consumers are read together.
func (c *Consumers) DispatchPosition(ctx context.Context) (DispatchConsumerPosition, error) {
	return c.dispatchPosition(ctx, false)
}

// ReconcilePosition is DispatchPosition for a reconcile, which decides on the reading at once:
// a counted idle the probe could not confirm reads as not idle.
func (c *Consumers) ReconcilePosition(ctx context.Context) (DispatchConsumerPosition, error) {
	return c.dispatchPosition(ctx, true)
}

// dispatchPosition is the reading DispatchPosition and ReconcilePosition share (positionOf for
// each Dispatch consumer, read together): the lowest ack floor of the consumers that are not idle,
// or the highest of all when every one is, Unread when any filter is, and CatchUpPending when any
// omitted from a target has not caught up.
func (c *Consumers) dispatchPosition(ctx context.Context, reconcile bool) (DispatchConsumerPosition, error) {
	group, ctx := errgroup.WithContext(ctx)
	var mu sync.Mutex
	position := DispatchConsumerPosition{Idle: true}
	var busyFloor, idleFloor int64 = -1, 0
	for _, consumer := range c.table {
		if !consumer.Dispatch {
			continue
		}
		group.Go(func() error {
			before := c.catchUps.snapshot(consumer)
			reading, err := c.positionOf(ctx, consumer, reconcile, before)
			if err != nil {
				return err
			}
			one := c.catchUps.observe(consumer, before, reading)
			mu.Lock()
			defer mu.Unlock()
			position.Unread = position.Unread || one.Unread
			position.CatchUpPending = position.CatchUpPending || one.CatchUpPending
			if one.Idle {
				idleFloor = max(idleFloor, one.AckFloorStream)
			} else {
				position.Idle = false
				if busyFloor < 0 || one.AckFloorStream < busyFloor {
					busyFloor = one.AckFloorStream
				}
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return DispatchConsumerPosition{}, err
	}
	position.AckFloorStream = idleFloor
	if !position.Idle {
		position.AckFloorStream = busyFloor
	}
	return position, nil
}

// dispatchReading is a consumer's position and the last stored sequence if a probe confirmed it.
type dispatchReading struct {
	DispatchConsumerPosition
	last      lastStored
	confirmed bool
}

// positionOf reads one Dispatch consumer. An unopened consumer needs its probe to read as idle.
// An open consumer needs both idle counts and a confirming probe, except that the hold poller
// can use the counts alone for a filter that needs no catch-up.
func (c *Consumers) positionOf(ctx context.Context, consumer *tableConsumer, reconcile bool, entry catchUp) (dispatchReading, error) {
	var reading dispatchReading
	opened := consumer.open() != nil
	countedIdle := true
	var delivered uint64
	if opened {
		handle, err := c.js.Consumer(ctx, notificationStream, consumer.Name)
		if err != nil {
			return reading, fmt.Errorf("read Dispatch consumer %s's info: %w", consumer.Name, err)
		}
		info := handle.CachedInfo()
		reading.AckFloorStream = int64(info.AckFloor.Stream)
		countedIdle = info.NumPending == 0 && info.NumAckPending == 0
		delivered = info.Delivered.Stream
	}
	if entry.reached(reading.AckFloorStream) || (!countedIdle && (!entry.tracked() || entry.confirmed)) {
		return reading, nil
	}

	last, err := c.probes.last(ctx, consumer.DaemonConsumer)
	switch {
	case err != nil && ctx.Err() != nil:
		return reading, fmt.Errorf("read the probe of the Dispatch consumer %s: %w", consumer.Name, err)
	case err != nil && (!opened || entry.tracked()):
		c.spec.Logger.Warn("intake: a private Dispatch consumer's probe is unconfirmed, so an admission hold waits for a confirmed reading and the consumer to catch up; the probe's create was refused (the daemon's NATS user lacks it), passed its bound on a loaded NATS server or with no stream leader, was answered with an error, or found a probe of the same name standing for the whole bound",
			"consumer", consumer.Name, "probe", consumer.Probe, "project", c.spec.Project, "error", err)
		reading.Unread = !opened
	case err != nil && reconcile:
		c.spec.Logger.Warn("intake: the Dispatch consumer's probe is unconfirmed, so a reconcile reads the consumer as not idle and holds the keys its listing shows behind their log; the probe's create was refused (the daemon's NATS user lacks it), passed its bound on a loaded NATS server or with no stream leader, was answered with an error, or found a probe of the same name standing for the whole bound",
			"consumer", consumer.Name, "probe", consumer.Probe, "error", err)
	case err != nil:
		c.spec.Logger.Warn("intake: the Dispatch consumer's probe is unconfirmed, so its idle is its own count alone, which can miss a message the server stored and has not counted yet; the probe's create was refused (the daemon's NATS user lacks it), passed its bound on a loaded NATS server or with no stream leader, was answered with an error, or found a probe of the same name standing for the whole bound",
			"consumer", consumer.Name, "probe", consumer.Probe, "error", err)
		reading.Idle = true
	default:
		reading.last, reading.confirmed = last, true
		reading.Idle = countedIdle && !last.after(delivered)
	}
	return reading, nil
}

const (
	// consumerLagBound bounds one consumer's Lag read: the state route waits on it, so a NATS server
	// that does not answer costs a state read two seconds and an unavailable line, not the
	// request's life.
	consumerLagBound = 2 * time.Second
	// consumerStallAfter is how long a consumer with messages waiting may go without handling one
	// before Lag calls it stalled: a healthy consumer handles a message in well under a second, and
	// a stalled one holds every event behind the message it is stuck on.
	consumerStallAfter = 60 * time.Second
)

// ConsumerLag is one durable consumer's lag as Lag reads it.
//
// Waiting is the messages the consumer has not handled, JetStream's NumPending (not yet delivered)
// plus NumAckPending (delivered and not yet acknowledged); it counts the messages the daemon will
// acknowledge without a transaction at decode too, and the GitHub consumer's counts every
// repository's events, since its one filter hears them all.
// OldestAt is when JetStream last processed an acknowledgement for any of the consumer's messages
// (AckFloor.Last in consumer info). OldestAge is how long before the read that was.
// Both are zero when nothing waits or JetStream reports no acknowledgement since the server
// started or the consumer's leader last reset it.
// A recent acknowledgement does not mean the oldest waiting message was handled.
// LastHandledAt is when this daemon last handled a message of
// the consumer — acknowledged it, or terminated it once a give-up record of it committed, with
// JetStream taking either — and is zero before the first; a nak is not handled. Stalled is true
// when messages wait and none was handled for consumerStallAfter, counted from the consumer's open
// while none has been.
//
// Unavailable names what is not known and why: `the consumer is not open: <error>` for a private
// consumer none of whose creates went through yet (openPrivate), with the error of its last, and
// `read the consumer's info: <error>` when CONSUMER.INFO failed; Waiting is then 0 and Stalled
// false, since neither is known. Empty when the read answered.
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
// this daemon opened it (OpenConsumers, or Run's opener for a private consumer opened later) and
// when it last handled a message of it (Run). Run writes both while a state read reads them, so
// they are kept under mu.
type consumerProgress struct {
	mu      sync.Mutex
	opened  time.Time
	handled time.Time
}

func (p *consumerProgress) open(at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.opened = at
}

func (p *consumerProgress) handle(at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.handled = at
}

// since is when the consumer last handled a message, or when it opened while it has handled none.
func (p *consumerProgress) since() (handled, since time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.handled.IsZero() {
		return p.handled, p.opened
	}
	return p.handled, p.handled
}

// Lag is the lag of every consumer of the project's table, in table order (ConsumerLag), read
// fresh from JetStream: one CONSUMER.INFO for each consumer that is open, and none for a private
// consumer that is not open yet, whose lag names its last create's error.
// It reads the last acknowledgement time from consumer info, not from stream state or a stored message.
// The consumers are read at the same time, each
// within consumerLagBound of its own, so a read that does not answer costs only its own consumer
// its answer. Each consumer's info is read through a handle of its own, as DispatchPosition reads,
// so nothing races Run's. A read that fails or runs out of its bound is that consumer's
// Unavailable; Lag itself never fails, so the state that shows it is still served.
func (c *Consumers) Lag(ctx context.Context) []ConsumerLag {
	lags := make([]ConsumerLag, len(c.table))
	var reads sync.WaitGroup
	for i, consumer := range c.table {
		reads.Go(func() { lags[i] = c.lagOf(ctx, consumer) })
	}
	reads.Wait()
	return lags
}

// lagOf reads one consumer's lag (Lag) within consumerLagBound.
func (c *Consumers) lagOf(ctx context.Context, consumer *tableConsumer) ConsumerLag {
	handled, since := consumer.progress.since()
	lag := ConsumerLag{Name: consumer.Name, LastHandledAt: handled}
	if open, refused := consumer.state(); open == nil {
		lag.Unavailable = "the consumer is not open"
		if refused != nil {
			lag.Unavailable += ": " + refused.Error()
		}
		return lag
	}
	ctx, cancel := context.WithTimeout(ctx, consumerLagBound)
	defer cancel()
	handle, err := c.js.Consumer(ctx, notificationStream, consumer.Name)
	if err != nil {
		lag.Unavailable = "read the consumer's info: " + err.Error()
		return lag
	}
	info := handle.CachedInfo()
	lag.Waiting = info.NumPending + uint64(info.NumAckPending)
	if lag.Waiting == 0 {
		return lag
	}
	now := c.spec.Now()
	lag.Stalled = now.Sub(since) >= consumerStallAfter
	if lastAck := info.AckFloor.Last; lastAck != nil && !lastAck.IsZero() {
		lag.OldestAt, lag.OldestAge = *lastAck, now.Sub(*lastAck)
	}
	return lag
}

// Run consumes every consumer of the project's table until ctx ends, and returns the error of the
// one that stops first: each open one at once, and each private one whose create did not go
// through once one of the tries Run makes of it every spec.PrivateRetry does (retryPrivate). Every
// decoded fact enters ApplyFact on the consumers' pool; a committed transaction is acknowledged, a
// rolled-back transaction is nacked with a delay that grows with each delivery until the bound
// gives the message up, a message that does not decode is given up at its first delivery, and a
// committed refusal is logged then acknowledged; a give-up is terminated once its record commits
// (consumeMessage). Beside the consumers it runs the failure sweep every sweepEvery over every
// open consumer (failureSweep). Each message acknowledged or terminated is recorded as its
// consumer's last handled (Lag). The Dispatch consumers' own position, and admission's hold on it,
// are the daemon's boot-owned concern (workflowRuntime.pollHoldRelease), not intake's: this loop
// knows nothing about either.
func (c *Consumers) Run(ctx context.Context, handlers ...Handler) error {
	group, consumeContext := errgroup.WithContext(ctx)
	for _, consumer := range c.table {
		group.Go(func() error {
			handle := consumer.open()
			if handle == nil {
				if handle = c.retryPrivate(consumeContext, consumer); handle == nil {
					return nil
				}
			}
			return c.consumeConsumer(consumeContext, consumer, handle, handlers)
		})
	}
	group.Go(func() error {
		return c.sweepFailures(consumeContext)
	})
	return group.Wait()
}

// retryPrivate tries consumer's create again every spec.PrivateRetry, each try within
// privateCreateBound (openPrivate), until one goes through, and answers its handle, or nil once
// ctx ends.
func (c *Consumers) retryPrivate(ctx context.Context, consumer *tableConsumer) jetstream.Consumer {
	ticker := time.NewTicker(c.spec.PrivateRetry)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if c.openPrivate(ctx, consumer) {
				return consumer.open()
			}
		}
	}
}

// consumeConsumer works through the messages of consumer, whose handle is handle, asking
// JetStream for consumerFetchBatch of them at a time (jetstream.PullMaxMessages), which is what
// leaves each message's acknowledgement window to that message's own work; the constant says why.
// Each message handled is recorded in the consumer's progress at spec.Now. A message's metadata is
// parsed once here, for the lag watch and the handling both: the parse tokenizes the
// acknowledgement subject and allocates. The early give-up reads the stream's age as
// natsgrant.NotificationStreamMaxAge, since the daemon reads no stream configuration.
func (c *Consumers) consumeConsumer(ctx context.Context, consumer *tableConsumer, handle jetstream.Consumer, handlers []Handler) error {
	lag := &lagWatch{consumer: consumer.Name, logger: c.spec.Logger, now: time.Now}
	names := &issueNames{}
	dropped := newDroppedSettlements()
	applied := newAppliedEvents()
	consuming, err := handle.Consume(func(message jetstream.Msg) {
		metadata, err := message.Metadata()
		if err != nil {
			metadata = nil
		}
		lag.observe(message, metadata)
		run := consumerRun{spec: c.spec, consumer: consumer.DaemonConsumer, repositories: c.repositories(), links: c.links,
			ranked: c.rankProjects(), pool: c.pool, maxAge: natsgrant.NotificationStreamMaxAge, names: names, remade: c.remade,
			dropped: dropped, applied: applied}
		if consumeMessage(ctx, message, metadata, run, handlers) {
			consumer.progress.handle(c.spec.Now())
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
		return fmt.Errorf("durable consumer %s stopped unexpectedly", consumer.Name)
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
// remembers having logged (RecentKeys): the consumer's for the decoder's refusals, by event id,
// and for a settlement of a pull request the daemon does not record, by identity, and the
// workflow engine's for the settlements it does not apply. One settlement delivered many times
// writes one line, and a settlement forgotten past this bound, or after a restart, one more
// (dispatch://INFRA-4135 R6).
const DroppedSettlementsKept = 4096

// NoRecordedPullRequestLine is the line that names a checks settlement dropped because no pull
// request the daemon records matches its repository and number. One cause has one message text,
// whichever layer finds it, so a reader matches the line without knowing which did: the consumer
// finds it before any transaction (handleMessage, recordedPullRequest), which is where nearly
// every such settlement ends, and workflow's checks finds a record gone by the time the fact is
// applied. Hence the workflow prefix on a line intake writes too: it is the workflow's verdict
// that the settlement has no pull request to apply to, read early.
const NoRecordedPullRequestLine = "workflow: a checks settlement was dropped: no pull request is recorded for it"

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

// droppedSettlements is what one durable consumer remembers of the checks settlements whose drop
// it logged: the event ids of those the decoder refused (decodedMessage.Refused), and the
// identities of those of a pull request the daemon does not record (handleMessage). An event id
// and an identity are keys of two kinds, so each has a set of its own.
type droppedSettlements struct {
	refused    *RecentKeys[string]
	unrecorded *RecentKeys[SettlementIdentity]
}

func newDroppedSettlements() *droppedSettlements {
	return &droppedSettlements{refused: NewRecentKeys[string](DroppedSettlementsKept), unrecorded: NewRecentKeys[SettlementIdentity](DroppedSettlementsKept)}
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

// lagWatch tells, at most once every consumerLagEvery, that its durable consumer is handling a
// message JetStream stored more than consumerLagWarn before: how far behind the consumer is, how
// many messages still wait behind that one, and how many times this one was delivered, since a
// message retried after a failure keeps the time it was first stored. Every event a consumer has
// not reached waits for it - a pull request's opened or synchronize, a Dispatch status change - so
// the line is the operator's sign that the daemon acts on old news. Nothing else watches the GitHub
// consumer's position; the Dispatch consumer's is watched only while admission holds roots for it.
// JetStream's Consume calls its handler for one message at a time, so observe takes no lock.
type lagWatch struct {
	consumer string
	logger   *slog.Logger
	now      func() time.Time
	last     time.Time
}

// observe reads metadata, the message's own, which consumeConsumer parsed; nil, metadata that did
// not parse, says nothing.
func (l *lagWatch) observe(message jetstream.Msg, metadata *jetstream.MsgMetadata) {
	if metadata == nil {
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
//  0. Outside the filter. A message whose subject the filter of the consumer that delivered it
//     does not hold (natsgrant.DaemonConsumer.Holds) is acknowledged with no transaction and
//     logged at debug. JetStream can redeliver an unacknowledged message that matched a filter
//     removed by an in-place update. This check keeps such a delivery out of the decoder and
//     clears any open failure when the acknowledgement succeeds.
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
// in neither form, which do not decode (issueNames). run.dropped is what it remembers of the
// checks settlements whose drop it logged (droppedSettlements), and run.applied of the facts it
// applied or found applied (appliedEvents).
func consumeMessage(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, run consumerRun, handlers []Handler) bool {
	spec := run.spec
	if !run.consumer.Holds(message.Subject()) {
		logMessage(spec.Logger, slog.LevelDebug, "intake: a message outside its consumer's filter was acknowledged untouched",
			message, "consumer", run.consumer.Name, "filter", run.consumer.Filter)
		return acknowledged(ctx, message, metadata, run, run.mayHaveFailed(metadata), false)
	}
	decoded, err := decodeMessage(message.Subject(), spec.Project, run.repositories, run.links, run.ranked, message.Data(), spec.RankWatch)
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
	// alert line and its line at ERROR saying it reached no one.
	if failed, ok := spec.watched.failedRun(message.Subject(), message.Data()); ok {
		work, cancel := context.WithTimeout(ctx, spec.HandlerLimit)
		stop := keepInProgress(work, message, spec.AckWait/3, spec.Logger)
		var err error
		if alert, alerts := watchedRunAlert(work, spec, failed); alerts {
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
	if decoded.Refused != nil && run.dropped.refused.Add(decoded.EventID) {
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
		if count, due := run.names.legacyRead(spec.Now()); due {
			logMessage(spec.Logger, slog.LevelInfo, "an issue event named in the old form", message, "legacy_count", count)
		}
	}
	mayHaveFailed := run.mayHaveFailed(metadata)

	// A message that decodes to no fact is acknowledged here rather than inside the work, for the
	// reason a message that does not decode is given up above it: it does nothing, and the
	// keeper, its ticker and the deadline would be the whole of its cost. Every consumer hears
	// more of these than of anything else — the Dispatch durable takes every project's issue
	// events, the project consumer every project's updates, the GitHub durable every repository's
	// events, and decodeMessage answers with no fact for another project's key that no rank watch
	// takes, for an update of a project that is neither the daemon's own nor ranked
	// (SetRankProjects), for a repository GitHub intake does not hear, and for every event type the
	// workflow does not read. It is also how a message of a repository taken out of the heard set
	// ends its open failure: delivered again, it decodes to no fact.
	if decoded.Fact == nil {
		return acknowledged(ctx, message, metadata, run, mayHaveFailed, false)
	}
	if metadata != nil && metadata.NumDelivered >= 2 {
		if decided, handled := run.noteRedelivery(ctx, message, metadata, decoded); decided {
			return handled
		}
	}

	// One message's work is one entry point of the daemon's pool, and it takes a hold mark of its
	// own (store.ForConcurrentWorker): the table's durable consumers run beside each other on one
	// context, so a mark they shared would have one consumer's open transaction refuse the others
	// their first connection, while a mark per message refuses only the handling that already
	// holds one (store.ErrNestedAcquire). A consumer delivers its messages one at a time, so this
	// mark covers one handling and is gone with it.
	work, cancel := context.WithTimeout(store.ForConcurrentWorker(ctx), spec.HandlerLimit)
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
	outcome := handleMessage(work, log, position, spec, run.pool, decoded, handlers, run.dropped)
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
		run.remade.forget(metadata.Consumer, metadata.Sequence.Stream)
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
// that is slow to answer is cut while the handling as a whole runs to HandlerLimit. dropped is the
// memory of the checks settlements whose drop was logged (droppedSettlements): the consumer's for
// a delivery, the replay's own for a replay.
func handleMessage(work context.Context, log messageLog, position *streamPosition, spec ConsumerSpec, pool store.TxPool, decoded decodedMessage, handlers []Handler, dropped *droppedSettlements) messageOutcome {
	// decoded.Fact is never nil here: consumeMessage acknowledges a message that decodes to none
	// before it starts the keeper this work runs under, and a replay answers such a message no fact.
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
		log(slog.LevelDebug, "a GitHub event of a pull request the daemon does not record is acknowledged without a fact transaction",
			"event_id", decoded.EventID)
		// Each checks settlement of a pull request the daemon does not record is named once at
		// INFO (NoRecordedPullRequestLine), whatever the reason the record is missing — a pull
		// request no Legion issue runs, or one whose opened event never reached the daemon — so a
		// reader can tell such a drop from a lost settlement (dispatch://INFRA-4135 R6). The
		// DEBUG line above is written for each review and checks settlement of such a pull request.
		if checks, ok := decoded.Fact.(PullRequestChecks); ok {
			if identity := checks.Identity(); dropped.unrecorded.Add(identity) {
				log(slog.LevelInfo, NoRecordedPullRequestLine, identity.Attributes()...)
			}
		}
		return ackOutcome()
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
	withBody, err := resolveReviewBody(work, spec, decoded.Fact)
	if err != nil {
		return nakOutcome("restore the review's truncated body", "nak the review body restore", err)
	}
	fact, err := resolveReviewPermission(work, spec, withBody)
	if err != nil {
		return nakOutcome("read the reviewer's repository permission", "nak the reviewer's permission read", err)
	}
	decoded.Fact = fact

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
		stored, err = decodeProjectUpdate(projectUpdatedSubject(decoded.ProjectKey), event)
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

// recordedPullRequest says whether the daemon records the pull request a review or a checks
// settlement names (PullRequestReview, PullRequestChecks), by repository and number as the workflow
// looks it up (record.PullRequestRecorded), and is true for every other fact. It asks under the
// name the fact carries and then, when that finds nothing, under the other name of the pair that
// names it (ghrepo.Under, ConsumerSpec.Renames), as the workflow reads the row: a pull request
// already open when its repository was transferred is recorded under the name it moved from,
// while the fact names the one it moved to. It is one read-only transaction per name within the
// one AckWait, made before the review's GitHub reads (resolveReviewBody,
// resolveReviewPermission): the workflow applies either fact only to a recorded pull request, so
// one of any other pull request is acknowledged with no transaction under the fact lock
// (ApplyFact) and no GitHub read, whatever the number of other pull requests a repository the
// daemon hears reviews and checks. A pull request recorded after this read, by a later opened,
// gets its checks and reviews from their next event.
func recordedPullRequest(ctx context.Context, spec ConsumerSpec, pool store.TxPool, fact Fact) (bool, error) {
	var repo string
	var number int
	switch fact := fact.(type) {
	case PullRequestReview:
		repo, number = fact.Repo, fact.Number
	case PullRequestChecks:
		repo, number = fact.Repo, fact.Number
	default:
		return true, nil
	}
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

// resolveReviewBody restores a truncated review-App review's body from GitHub
// (ConsumerSpec.ReviewBody), before the fact enters its transaction and before
// resolveReviewPermission reads its author's permission, since a restored body carries the Legion
// footer the workflow needs. Only a review the normalizer capped (BodyTruncated), with an id to
// look it up by and an author, is read: one with no id (a listener that predates it) keeps its
// capped body and BodyTruncated true, so the workflow sets it aside as footer-less rather than
// guessing at a footer it cannot restore. Every other fact, and a review the normalizer did not
// cap, passes through untouched.
func resolveReviewBody(ctx context.Context, spec ConsumerSpec, fact Fact) (Fact, error) {
	review, ok := fact.(PullRequestReview)
	if !ok || spec.ReviewBody == nil || !review.BodyTruncated || review.ID == 0 || review.Author == "" {
		return fact, nil
	}
	read, cancel := context.WithTimeout(ctx, spec.AckWait)
	defer cancel()
	body, err := spec.ReviewBody(read, review)
	if err != nil {
		return nil, err
	}
	review.Body = body
	review.BodyTruncated = false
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
	if spec.PrivateRetry <= 0 {
		spec.PrivateRetry = defaultPrivateRetry
	}
	if spec.HandlerLimit <= 0 {
		spec.HandlerLimit, _ = HandlerLimitFor(spec.AckWait)
	}
	if spec.Logger == nil {
		spec.Logger = slog.Default()
	}
	if spec.Now == nil {
		spec.Now = time.Now
	}
	spec.watched = newWatchedRuns(spec.WatchedWorkflows)
	if spec.Alerts == nil {
		// A route with no topic is never refused.
		spec.Alerts, _ = alertline.NewRoute(context.Background(), spec.Logger, spec.Project, "")
	}
	return spec, nil
}

// GitHubRepositoryPrefix matches Envoy's lossy repository spelling; the payload
// must still decide whose event it is.
func GitHubRepositoryPrefix(repo ghrepo.Repository) string {
	return "notifications.github." + strings.ReplaceAll(repo.Owner(), ".", "_") + "." + strings.ReplaceAll(repo.Name(), ".", "_")
}
