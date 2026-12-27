// Package catchup is Envoy's catch-up service: the NATS Services service envoy-catchup, which
// answers each catch-up verb of a session context (envoy.catchup.v1.<verb>.session.<sid>.<ctx>) and
// the operator's replay (envoy.catchup.v1.replay.operator.<identity>), in two or more replicas
// whose endpoints share one queue group, and serves the stored reads, a Legion daemon's trusted
// read (envoy.catchup.v1.read.daemon.<token>) among them, on queue subscriptions in that group that
// follow each replica's rate slots. Its reconnecting answering client takes requests and sends
// control answers; its storage client reads and writes stores; its pinned storage client never
// reconnects. Frames and stored-read answers use separate, expiry-checked catchup-answer clients
// that never reconnect.
// The service creates no stream, bucket or durable: it reads each store it uses at start, and
// starts once each exists.
// Stored reads draw from independent continuously refilled session and daemon buckets, at 789/s
// and 11/s times the replica's held slot fraction. Both start empty; a context has one stored read
// in flight per replica. Stop rejects new admissions while admitted reads finish within the drain.
// A replica serializes changes of one context so its own writes do not keep refusing each other.
// A queued change and its active work each have request_time. Collection has a separate lifetime,
// so its settling retries do not inherit a caller's request deadline.
//
// cmd/catchup runs it as envoy-catchup, reading its settings through Settings' table alone, and
// catchuptest starts it in a test on a catch-up cluster (testnats.StartCatchupCluster).
package catchup

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/topology"
)

const (
	// ServiceName is the name the service answers NATS Services' $SRV requests under.
	ServiceName = topology.CatchupServiceName
	// serviceVersion is the version NATS Services lists the service at: that of the catch-up
	// protocol, envoy.catchup.v1.
	serviceVersion = "1.0.0"
	// queueGroup is the queue group of every endpoint of every replica, so NATS hands each request
	// to one replica.
	queueGroup = "envoy-catchup"
	// No event announces a newly provisioned store or a repaired route to NATS.
	storeRetryWait = time.Second
	// requestWait bounds each of Start's requests: a read of a store and the flush of the
	// endpoints' subscriptions.
	requestWait = 5 * time.Second
	// budgetStream is the stream of the sender budget's bucket, whose state Start reads.
	budgetStream = "KV_" + topology.SenderBudgetBucket
)

// The series of the landing waits.
const (
	LandingWaitsSeries           = "envoy_context_landing_waits"
	LandingSecondsSeries         = "envoy_context_landing_seconds"
	UndecodableRetirementsSeries = "envoy_catchup_retirement_requests_undecodable_total"
)

// Config is what a catch-up service runs on.
type Config struct {
	// Settings are the program's settings as ReadSettings takes them. The service dials
	// Settings.NATSURLs with the token Settings.NATSTokenFile names, and holds itself to the rest;
	// New refuses Values that break the table's rules.
	Settings Values
	// Now is the service's clock, read for every time it states or compares; nil is time.Now. A
	// test of the clock-skew bound S gives it a clock of its own.
	Now func() time.Time
	// Logger takes the service's lines; nil is slog.Default().
	Logger *slog.Logger
	// ProfileHistory reads each session's verified transition history for the transfer gate of a
	// registration (readProfile). New refuses a Config without one, so no program serves
	// registrations with none bound: cmd/catchup binds the program's reader, and a test its own.
	ProfileHistory ProfileHistory
	// Chain reads each session's predecessor chain. A nil reader leaves the service healthy but
	// makes every tail check and inherited read unavailable.
	Chain ChainReader
	// SweepWatermarks reads the sweep watermark of a role mailbox subject. A nil reader leaves a
	// role predecessor that only the watermark explains unexplained, so its read answers
	// unavailable.
	SweepWatermarks SweepWatermarkReader
	// Step reads whether Dispatch reports its native removal step on, which the start check
	// reads; nil is the program's reader of Dispatch's /healthz at Settings.DispatchHealthURL
	// (dispatchHealthStep).
	Step DispatchStep
	// Ownership reads whether fan-out owns its partitions, which the start check reads; nil is one
	// fanoutready.Reader on the replica's storage connection (fanoutOwnership).
	Ownership PartitionOwnership
	// HubGate makes the gate of the hub's shared check (bus.HubGate) over the replica's
	// connections; nil is bus.NewHubGate, under the hub's own rule. Only a test sets it, to a gate
	// of a rule of its own (bus.NewHubGateForTest).
	HubGate bus.HubGateMaker
	// hooks are the points a test of this package watches or holds a replica's work at, which only
	// the package's own tests set (export_test.go).
	hooks hooks
}

// Service is one replica of the catch-up service. New makes it; Start dials its connections, waits
// for its stores, and serves its endpoints once its start check passes; Stop drains it. Health
// reports where it is, and Handler serves that report on /healthz and /readyz with its metrics on
// /metrics.
type Service struct {
	settings Values
	// replyPrefix is the reply prefix of settings.Identity (catchupReplyPrefix), under which the
	// answering connection takes the answers to its own requests.
	replyPrefix string
	turnMu      sync.Mutex
	turns       map[string]*contextTurn
	now         func() time.Time
	logger      *slog.Logger
	registry    *metrics.Registry
	// stop closes when Stop begins. Start's waits and every request's context are derived from it
	// (serviceboot.FromStop), so a stop ends each of them at once.
	stop chan struct{}
	// startDone closes when Start returns, so Stop takes the connections only once Start has
	// stopped making them.
	startDone chan struct{}
	// handlers counts the work Stop waits for, each on a goroutine of its own (goTracked): the
	// requests whose handler runs, until they answer, the tail checks' oldest-owed observations
	// and the senders of dead letters' notices.
	handlers sync.WaitGroup
	// notices are the senders of dead letters' notices that run now (sendNotice).
	notices noticeSenders
	// inFlight counts the requests whose handler runs now, for the in-flight gauge; an oldest-owed
	// observation is no request, so it counts none.
	inFlight atomic.Int64
	hooks    hooks
	history  ProfileHistory
	chain    ChainReader
	// sweepWatermarks is nil in the program, which binds no reader, so a role predecessor that
	// only the watermark explains answers unavailable (sweepWatermark).
	sweepWatermarks SweepWatermarkReader
	// step and ownership are two of the facts the start check reads (startCheck), and startWaiting
	// the envoy_catchup_start_waiting gauge.
	step         DispatchStep
	ownership    PartitionOwnership
	startWaiting atomic.Int64
	// Stops and registrations must not overlap. Take servingMu before gate.mu and mu.
	servingMu sync.Mutex
	gate      servingGate
	// hubGate makes the gate of the hub check (Config.HubGate), and hub is that check (checkHub).
	hubGate     bus.HubGateMaker
	hub         hubCheck
	senders     sendingLease
	leaseEvents *metrics.Counter
	// slots are the replica's leased rate slots (rateSlots), which its loop takes and renews
	// while it serves, and reads its stored-read subscriptions, which follow them.
	slots     *rateSlots
	reads     *readSubscriptions
	admission *readAdmission
	// workMu orders the starts and stops of the queue's and the owner retirements' consumptions
	// (takeWork, dropWork), which run only while the replica serves.
	workMu sync.Mutex
	// retentionTTL is a session copy's TTL as the retention rule reads it: native.FanoutCopyTTL,
	// or a test's shorter one (hooks.retentionTTL).
	retentionTTL time.Duration
	// retentionSkew and retentionStepBack are S and clockStepBack in the retention rule's margins:
	// clockSkew and clockStepBack, or a test build's smaller ones (SetCopyTTL).
	retentionSkew, retentionStepBack time.Duration
	// pinnedRenewBefore is how long before the expiry of the token the pinned connection
	// presented the replica ends it and dials its replacement: pinnedRenewLead, or a test's
	// (hooks.pinnedRenewBefore).
	pinnedRenewBefore time.Duration
	// clockSkew is S, the bound on the skew between the service's clock and each NATS server's:
	// contracts.ClockSkewBound, or a test's (hooks.clockSkew).
	clockSkew time.Duration
	// passEvery is how often the replica's own collection starts a pass (startCollection):
	// collectionEvery, or a test's shorter interval, set before Start, so a test sees the replica's
	// own passes run.
	passEvery time.Duration
	// recordIndex makes each search for a change id read only the head records stored since the
	// subject's previous search.
	recordIndex *recordIndex
	// claims are the claims of chain records, term markers and validation records the replica has
	// settled (settleClaim).
	claims settledClaims
	// passes is the replica's applied position in the leading copies of the pass records on
	// ENVOY_CONTROL's pass subject (applied), and passStarts counts each start of it by cause.
	passes          appliedPasses
	passStarts      *metrics.Counter
	confirmation    *confirmationWriter
	visibilityWaits visibilityWaits
	// landingWaits and landingSeconds are the series of the landing waits, each path's declared at
	// 0 before its first wait, and undecodableRetirements counts the owner retirement requests whose
	// body did not decode.
	landingWaits           *metrics.Counter
	landingSeconds         *metrics.Histogram
	undecodableRetirements *metrics.Counter
	// sharedSyncAt is when this replica last put its tail checks' shared sync (sharedSync), on the
	// monotonic clock, guarded by sharedSyncMu.
	sharedSyncMu sync.Mutex
	sharedSyncAt time.Time
	// readers holds one token for each request this replica runs, and for the one pull that waits
	// for a request while a reader is free: at most topology.CatchupReadersPerReplica. The queue's
	// consumption puts one in before each pull (bus.WithSlots) and takes it back once that request's
	// outcome is sent, and a replay holds one for its read.
	readers chan struct{}
	// activeReaders counts the requests this replica runs now, for the active-reader gauge.
	activeReaders atomic.Int64
	// answersGivenUp counts the answers not published within the minute after their reads, and
	// copiesRefused the stored items the frame builder refused, which no frame carries.
	answersGivenUp *metrics.Counter
	copiesRefused  *metrics.Counter
	// readMisses counts each read made again after a "no message", by reader and outcome
	// (countReadMiss).
	readMisses *metrics.Counter
	// singlePageRead makes each stored-read page one pass, for a test that measures the read with
	// its double read off (readOnce); production never sets it.
	singlePageRead atomic.Bool
	// headerBounds are the header bounds a write of envoy_context_records is held to before it is
	// sent (checkHeaderBlock): R7's where nil, and lower only in a test.
	headerBounds atomic.Pointer[headerBounds]
	// collections is what the replica's collection passes keep from one pass to the next
	// (collector.pass).
	collections passMemory
	// githubWithheld counts the GitHub copies a read held back (own, merged, inherited and stored),
	// by reason (repositoryVisible).
	githubWithheld *metrics.Counter
	// transferKeyMissing counts the missing-key sightings that a confirming read confirmed, and
	// transferKeyLatchPlace those of the holding-latch case among them; keys are the sightings the
	// replica holds (TransferKeyMissingSeries), each read again keyWindow after it, an uncounted one
	// dropped and a counted one read again after keyDrop: keyConfirmWindow and keyDropWindow, or a
	// test's (hooks.keyWindow, hooks.keyDrop).
	transferKeyMissing       *metrics.Counter
	transferKeyLatchPlace    *metrics.Counter
	keys                     keySightings
	keyWindow                time.Duration
	keyDrop                  time.Duration
	transferLatchWrittenBack *metrics.Counter
	// noticeNonceTaken counts the dead letters whose notice's publish was answered as a duplicate
	// of another message, under the nonce their record held, and which were stored again under a
	// new nonce.
	noticeNonceTaken *metrics.Counter
	// unfinishedPasses counts the collection passes still running at their hour mark, each once.
	unfinishedPasses       *metrics.Counter
	retirementRecordFaults *metrics.Counter
	// unreadable counts each subject a guard read or a reader of catch-up found listed by its
	// stream's leader with no last message it could read (guardAPI, countUnreadable).
	unreadable *metrics.Counter
	// readFences counts each read fence by its cause and its outcome (readFence).
	readFences *metrics.Counter
	// contextCapRefusals counts the registrations refused too_many_contexts (tooManyContexts), and
	// storedReadRefusals the stored reads refused for admission (storedReadRefusal).
	contextCapRefusals *metrics.Counter
	storedReadRefusals *metrics.Counter
	admittedReads      *metrics.Counter
	unavailableAnswers *metrics.Counter
	// deadLetterRefusals counts the dead letters refused for good, by code (DeadLetterRefusalsSeries).
	deadLetterRefusals *metrics.Counter
	// refused and deadLettered count the permanent refusals libraries reported and the dead-letter
	// records stored, and owed is what each live context owed at its last tail check, which the
	// oldest-owed gauge reads: the series of observed delivery (ObservedSeries).
	refused            *metrics.Counter
	deadLettered       *metrics.Counter
	owed               owedAges
	follows            followsAdmission
	texts              textsAdmission
	operations         operationsSignals
	holdReplica        string
	contextHolds       *metrics.Counter
	contextHoldOverdue *metrics.Counter
	contextHoldSeconds *metrics.Histogram
	budgetFaults       *metrics.Counter
	refunds            contextRefunds

	// Start sets budget before it serves the endpoints and starts the queue's consumption, and it
	// does not change after: the sender budget the charge endpoint draws on, through the storage
	// client, of the Settings' rate and burst.
	budget *senderbudget.Budget

	mu       sync.Mutex
	health   listenerwire.Health
	started  bool
	stopping bool
	// answer and store are the answering and the storage clients; service is the NATS Services
	// service on answer, consumption the pull of the queue's durable on store, and retirements the
	// pull of catchup-retirements on store, which Start makes and Stop ends. collecting closes once
	// the replica's collection (runCollection), which Start begins and the stop channel ends, has
	// returned. pinnedClient is the pinned client standing now, nil while the watcher (keepPinned)
	// dials its replacement, and pinnedWatching closes once that watcher has returned. pinnedPlanned
	// is the last pinned client the watcher ended at its planned end (pinnedEndPlanned), so a held
	// collection attempt on it tells that end from a drop (runHeldCollection).
	answer         *bus.Client
	store          *bus.Client
	pinnedClient   *bus.Client
	pinnedPlanned  *bus.Client
	pinnedWatching chan struct{}
	pinnedStop     chan struct{}
	pinnedStopOnce sync.Once
	service        *bus.Service
	consumption    *bus.Consumption
	retirements    *bus.Consumption
	collecting     chan struct{}
	// startWaitDone closes once the start check's loop (waitAtStart), which Start begins where its
	// first check fails, has returned.
	startWaitDone chan struct{}
	// pageBytes is the byte bound of one stored-read page: Settings.PageBytes, or where that is
	// unset the page budget of one source at the deployed source limit, which Start reads.
	pageBytes   int64
	sourceLimit int64
}

// New is a catch-up service of cfg, not yet started. It refuses Settings that break the table's
// rules (Settings), naming the setting.
func New(cfg Config) (*Service, error) {
	if err := cfg.Settings.checkUnder(cmp.Or(cfg.hooks.readWaitBound, waitBound), cmp.Or(cfg.hooks.drainPast, drainPastRequestTime)); err != nil {
		return nil, err
	}
	if cfg.ProfileHistory == nil {
		return nil, errors.New("catchup: no reader of the sessions' verified transition history is bound (Config.ProfileHistory)")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	clockSkew := contracts.ClockSkewBound
	if cfg.hooks.clockSkew != nil {
		clockSkew = *cfg.hooks.clockSkew
	}
	pinnedRenewBefore := cmp.Or(cfg.hooks.pinnedRenewBefore, pinnedRenewLead)
	copyTTL, err := serviceboot.ParseDuration("native.FanoutCopyTTL", native.FanoutCopyTTL, 0)
	if err != nil {
		return nil, fmt.Errorf("read a session copy's TTL: %w", err)
	}
	retentionTTL := cmp.Or(cfg.hooks.retentionTTL, copyTTL)
	retentionSkew, retentionStepBack := clockSkew, clockStepBack
	if cfg.hooks.retentionMarginsScaled {
		ratio := float64(retentionTTL) / float64(copyTTL)
		retentionSkew = time.Duration(float64(clockSkew) * ratio)
		retentionStepBack = time.Duration(float64(clockStepBack) * ratio)
	}
	replyPrefix, err := catchupReplyPrefix(cfg.Settings.Identity)
	if err != nil {
		return nil, fmt.Errorf("catchup: the reply prefix of %s: %w", IdentitySetting, err)
	}
	s := &Service{
		settings:          cfg.Settings,
		replyPrefix:       replyPrefix,
		now:               now,
		logger:            logger,
		registry:          metrics.New(),
		stop:              make(chan struct{}),
		startDone:         make(chan struct{}),
		pinnedStop:        make(chan struct{}),
		hooks:             cfg.hooks,
		hub:               hubCheck{turn: make(chan struct{}, 1)},
		history:           cfg.ProfileHistory,
		chain:             cfg.Chain,
		sweepWatermarks:   cfg.SweepWatermarks,
		step:              cfg.Step,
		ownership:         cfg.Ownership,
		retentionTTL:      retentionTTL,
		retentionSkew:     retentionSkew,
		retentionStepBack: retentionStepBack,
		clockSkew:         clockSkew,
		pinnedRenewBefore: pinnedRenewBefore,
		passEvery:         cmp.Or(cfg.hooks.collectionAges.Every, collectionEvery),
		readers:           make(chan struct{}, topology.CatchupReadersPerReplica),
		recordIndex:       newRecordIndex(),
		health:            listenerwire.Health{Status: listenerwire.HealthStarting, Error: "the catch-up service has not started"},
		holdReplica:       nonce64(),
		senders:           sendingLease{connections: make(map[*sendingConn]struct{}), changed: make(chan struct{})},
		keys:              keySightings{held: map[string]*keySighting{}, wake: make(chan struct{}, 1)},
		keyWindow:         cmp.Or(cfg.hooks.keyWindow, keyConfirmWindow),
		keyDrop:           cmp.Or(cfg.hooks.keyDrop, keyDropWindow),
	}
	s.initFollows()
	if s.step == nil {
		s.step = newDispatchHealthStep(cfg.Settings.DispatchHealthURL)
	}
	if s.ownership == nil {
		s.ownership = &fanoutOwnership{s: s}
	}
	s.hubGate = cfg.HubGate
	if s.hubGate == nil {
		s.hubGate = bus.NewHubGate
	}
	s.gate.notHolding[servingSendConn] = true
	s.gate.notHolding[servingStartWait] = true
	s.gate.notHolding[servingHubCheck] = true
	s.gate.notHolding[servingReplyPrefix] = true
	s.gate.notHolding[servingRecordForm] = true
	slotClock := cfg.hooks.slotClock
	if slotClock == nil {
		slotClock = processClock{start: time.Now()}
	}
	s.slots = newRateSlots(s, slotClock)
	s.admission = newReadAdmission(s)
	waitClock := cfg.hooks.waitClock
	if waitClock == nil {
		waitClock = processClock{start: time.Now()}
	}
	s.visibilityWaits.clock = waitClock
	s.registry.NewGaugeSetFunc(VisibilityWaitSeries, "Longest recent visibility wait in seconds by read and current cause.", s.visibilityWaits.samples)
	s.reads = newReadSubscriptions(s)
	s.slots.onChange(func(int) { s.reads.follow() })
	s.onStopServing(s.slots.dropAll)
	s.registry.NewGaugeFunc(SlotsHeldSeries, "Rate slots the replica holds inside their cutoffs now, 0 while it holds none.", func() int64 {
		return int64(s.slots.held(slotClock.Now()))
	})
	s.onStopServing(func(context.Context) { s.goTracked(s.dropWork) })
	s.registry.NewGaugeFunc(StartWaitingSeries, "1 while the replica's hub check passes, it has read no bad confirmation record, and it waits at its start for Dispatch's native removal step or fan-out's partition ownership, 0 otherwise.", func() int64 {
		s.confirmation.mu.Lock()
		bad := s.confirmation.formBad
		s.confirmation.mu.Unlock()
		if bad || !s.causeHolds(servingHubCheck) {
			return 0
		}
		return s.startWaiting.Load()
	})
	s.registry.NewGaugeFunc("envoy_catchup_requests_in_flight", "Catch-up requests whose handler runs now.", s.inFlight.Load)
	s.registry.NewGaugeFunc("envoy_catchup_active_readers", "Catch-up requests this replica runs now, at most 32.", s.activeReaders.Load)
	s.answersGivenUp = s.registry.NewCounter("envoy_catchup_answers_given_up_total", "Catch-up answers not published within the minute after their reads, and given up.")
	s.copiesRefused = s.registry.NewCounter("envoy_catchup_copies_refused_total", "Stored mailbox items the frame builder refused, which no catch-up frame carries.")
	s.readMisses = s.registry.NewCounter(ReadMissesSeries, "Reads made again after the stream's leader answered no message, by reader and by outcome: healed by the second read, told as a retention gap, or persisting after it; also counts mailbox items the frame builder refuses as mailbox persisting with no second read.")
	for _, reader := range []ReadMissReader{ReadMissMailbox, ReadMissHead, ReadMissPage, ReadMissEnumeration, ReadMissKey, ReadMissQueue} {
		s.readMisses.Declare(readMissLabels(reader, ReadMissHealed)...)
		s.readMisses.Declare(readMissLabels(reader, ReadMissPersisting)...)
	}
	s.readMisses.Declare(readMissLabels(ReadMissMailbox, ReadMissTold)...)
	s.githubWithheld = s.registry.NewCounter(GitHubWithheldSeries, "GitHub copies a read held back (own, merged, inherited and stored), by reason: not_in_project, ambiguous_key and prototype_key, as the edge counts envoy_edge_github_withheld_total.")
	for _, reason := range []string{withheldNotInProject, withheldAmbiguousKey, withheldPrototypeKey} {
		s.githubWithheld.Declare([2]string{"reason", reason})
	}
	s.passStarts = newPassStarts(s.registry)
	s.leaseEvents = newLeaseEvents(s.registry)
	s.confirmation = newConfirmationWriter(s.registry)
	s.transferKeyMissing = s.registry.NewCounter(TransferKeyMissingSeries, "Missing-key sightings that a confirming read confirmed, each counted once: a moved session's transfer key missing, naming another transfer or session than its newest move from legacy to native, or standing at another place than that move where the registration would activate the transfer or write its latch back, or activated at another place under a latch at or above that move's place.")
	s.transferKeyMissing.Declare()
	s.transferKeyLatchPlace = s.registry.NewCounter(TransferKeyLatchPlaceSeries, "Confirmed missing-key sightings of the holding-latch case: a moved session's transfer key activated, naming its newest move's transfer, at another place than that move under a latch at or above its place.")
	s.transferKeyLatchPlace.Declare()
	s.registry.NewGaugeFunc(TransferKeyMissingHeldSeries, "Sessions for which the replica holds a counted missing-key sighting of a refused case or that sighting's uncounted replacement.", s.keys.shares)
	s.transferLatchWrittenBack = s.registry.NewCounter(TransferLatchWrittenBackSeries, "Activation latches that a committing registration of a moved session wrote back from its activated transfer key, where its slot record held none or one below the move's place in the chain: each a latch that a restore of envoy_context_records that envoy_transfers did not share, or an operator's write or a fault left missing or low.")
	s.transferLatchWrittenBack.Declare()
	s.noticeNonceTaken = s.registry.NewCounter("envoy_catchup_dead_letter_notice_nonce_taken_total", "Dead letters whose notice's nonce another message held, each stored again under a new nonce that its notice was published under.")
	s.unfinishedPasses = s.registry.NewCounter(CollectionPassesUnfinishedSeries, "Collection passes still running at their hour mark, each counted once and gone on to its end.")
	s.unfinishedPasses.Declare()
	s.retirementRecordFaults = s.registry.NewCounter(RetirementRecordFaultsSeries, "Store faults that a collection pass's retirement decision saw: a retirement's own record gone from ENVOY_NOTIFICATIONS before its age, each counted once by a replica.")
	s.retirementRecordFaults.Declare()
	s.refused = s.registry.NewCounter(RefusedSeries, "Permanent refusals of a message that libraries reported and catch-up accepted: each dead-letter request answered its record, a refusal sent again among them, and none for a message that ended unopened.")
	s.deadLettered = s.registry.NewCounter(DeadLetteredSeries, "Dead-letter records catch-up stored durably, each once however many requests found it stored.")
	s.deadLetterRefusals = s.registry.NewCounter(DeadLetterRefusalsSeries, "Dead letters catch-up refused for good, by code: copy_not_found, whose copy the context was not sent or has passed, and bad_request, which catch-up could not read.")
	for _, code := range []listenerwire.CatchupRefusalCode{listenerwire.CatchupRefusalCopyNotFound, listenerwire.CatchupRefusalBadRequest} {
		s.deadLetterRefusals.Declare(deadLetterRefusalLabel(code))
	}
	s.unreadable = bus.RegisterUnreadableSubjects(s.registry)
	s.readFences = s.registry.NewCounter(ReadFencesSeries, "Read fences, each one write that proves a head current before its reader acts on it, by cause (stored_read, unknown, dispatch_removal) and outcome: acknowledged, refused by a newer head, or unanswered.")
	for _, cause := range readFenceCauses {
		for _, outcome := range readFenceOutcomes {
			s.readFences.Declare([2]string{"cause", string(cause)}, [2]string{"outcome", outcome})
		}
	}
	s.contextCapRefusals = s.registry.NewCounter(ContextCapRefusalsSeries, "Registrations refused too_many_contexts: the session's slot record held no slot for the context.")
	s.contextCapRefusals.Declare()
	s.unavailableAnswers = s.registry.NewCounter(UnavailableAnswersSeries, "Unavailable answers whose error carries a reason.")
	s.storedReadRefusals = s.registry.NewCounter(StoredReadRefusalsSeries, "Stored reads refused unavailable for admission, by caller kind (session, daemon) and reason: rate, where the replica had no admission left to give, and in_flight, where a read of the same context ran on it.")
	s.admittedReads = s.registry.NewCounter(StoredReadsSeries, "Stored reads admitted, by caller kind: session and daemon.")
	for _, kind := range []listenerwire.CatchupStoredReadKind{listenerwire.CatchupStoredReadSession, storedReadDaemon} {
		s.admittedReads.Declare([2]string{"kind", string(kind)})
		for _, reason := range []storedReadRefusalReason{storedReadRefusalRate, storedReadRefusalInFlight} {
			s.storedReadRefusals.Declare([2]string{"kind", string(kind)}, [2]string{"reason", string(reason)})
		}
	}
	s.registry.NewGaugeFunc(OldestOwedSeries, "Age in seconds, by catch-up's clock, of the oldest data item a live context still owes: the largest over the contexts this replica's tail checks read in the last heartbeat period, 0 when none of them owes one.", func() int64 {
		return s.owed.oldest(s.now())
	})
	s.landingWaits = s.registry.NewCounter(LandingWaitsSeries, "Waits of catch-up for the record of a context's head value to land in ENVOY_NOTIFICATIONS, by the path that waits.")
	for _, path := range landingPaths {
		s.landingWaits.Declare([2]string{"path", string(path)})
	}
	s.landingSeconds = s.registry.NewHistogram(LandingSecondsSeries, "Seconds each wait of catch-up for a head value's record to land lasted.", []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10})
	s.undecodableRetirements = s.registry.NewCounter(UndecodableRetirementsSeries, "Owner retirement requests catch-up terminated because their body did not decode.")
	s.operations.register(s.registry)
	s.contextHolds = s.registry.NewCounter(ContextHoldsSeries, "Held collection attempts by outcome.")
	for _, outcome := range []string{"landed", "timed_out", "connection_ended", "hold_lost", "failed", "cancelled"} {
		s.contextHolds.Declare([2]string{"outcome", outcome})
	}
	s.contextHoldOverdue = s.registry.NewCounter(ContextHoldOverdueSeries, "Set-aside contexts whose second read found the same held attempt.")
	s.contextHoldOverdue.Declare()
	s.contextHoldSeconds = s.registry.NewHistogram(ContextHoldSecondsSeries, "Seconds from a context hold's first put until its attempt deletes it.", []float64{0.01, 0.1, 1, 10, 30, 60, 120, 150, 270})
	s.contextHoldSeconds.Declare()
	s.budgetFaults = s.registry.NewCounter(BudgetFaultsSeries, "Context byte-budget faults and refunds by kind.")
	for _, kind := range []string{"unanswered_counted", "refund_unknown", "store_unanswered", "refund_late", "refund_dropped", "refunded"} {
		s.budgetFaults.Declare([2]string{"kind", kind})
	}
	s.unavailableAnswers.Declare([2]string{"reason", "context_held"})
	s.unavailableAnswers.Declare([2]string{"reason", "context_rate"})
	s.unavailableAnswers.Declare([2]string{"reason", "texts_rate"})
	return s, nil
}

// startRefusal is an error that refuses the start outright: a store whose settings the service
// cannot run under, which no wait repairs.
type startRefusal struct{ err error }

func (r *startRefusal) Error() string { return r.err.Error() }
func (r *startRefusal) Unwrap() error { return r.err }

// Start connects the service's three clients, waits for each to connect, runs its hub check
// (checkHub), which it runs again at each reconnect of the storage and answering connections and
// each new dial of the pinned one, waits for each store the service reads, reports healthy, and
// starts following ENVOY_CONTROL's copies of the pass records (followPasses) before it serves
// anything. Then it runs its start check once (startCheck): where Dispatch reports its native
// removal step on, fan-out owns its partitions and, unless catch-up's served marker stands already,
// envoy_context_records holds no old-form recovery record above every cut (heldOldFormRecord), it
// stores that marker (writeServed) once it has read the confirmation record in a form it takes and
// while the hub check passes, and where that store stands it serves its endpoints, starts taking
// requests from the queue's durable (consume) and owner retirements from catchup-retirements,
// begins its collection, and returns nil once it does. Where one of these facts fails, or the store
// does not stand at once, it returns nil and goes on in the background (waitAtStart): it reads every
// fact every startCheckEvery until all hold, then tries the store, every second where it fails,
// until it stands, and serves only then. Until it reports healthy, Health is
// starting and names what it waits for: a connection, or a store that does not exist yet or whose
// read failed, which it reads again every second. No wait gives up, since the stores are their
// owners' to make, and Dispatch's step, fan-out's ownership and the bucket's recovery records
// theirs. It refuses to start, with an error naming what it refused, a queue durable whose AckWait
// is longer than 10 seconds, a durable catchup-retirements that is not the one it takes retirement
// requests through, a Settings.PageBytes below the page budget of one source at the deployed source
// limit, and a sender-budget bucket that allows no per-message TTL; Health is unhealthy after a
// refusal. ctx bounds the start, and so does Stop. A service starts once.
func (s *Service) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("catchup: the service has already started")
	}
	s.started = true
	s.mu.Unlock()
	if s.chain == nil {
		s.logger.Warn("catch-up has no chain reader bound")
	}
	defer close(s.startDone)
	ctx, cancel := serviceboot.FromStop(ctx, s.stop)
	defer cancel()
	err := s.start(ctx)
	if err != nil && ctx.Err() == nil {
		s.report(listenerwire.HealthUnhealthy, err.Error())
		s.logger.Error("catch-up start refused", "error", err)
	}
	return err
}

func (s *Service) start(ctx context.Context) error {
	// The answering identity may not read ENVOY_NOTIFICATIONS' subjects, and makes no stored
	// publish of an envelope, so its client reads none of them.
	answerURLs := s.settings.NATSURLs
	if s.hooks.answerURLs != nil {
		answerURLs = s.hooks.answerURLs
	}
	answer, err := s.connect(answerURLs, ServiceName+"-answer", IdentityAnswer, bus.WithConnectInBackground(), bus.WithoutStreamSubjects(), bus.WithInboxPrefix(s.replyPrefix))
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.answer = answer
	s.mu.Unlock()
	store, err := s.connect(s.settings.NATSURLs, ServiceName+"-store", IdentityStore, bus.WithConnectInBackground())
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.store = store
	s.mu.Unlock()
	for _, stream := range guardedStreams {
		s.guardAPI(store).RegisterUnreadableSeries(stream, bus.CatchupWriter)
	}
	for _, client := range []struct {
		what   string
		client *bus.Client
	}{{"the answering connection", answer}, {"the storage connection", store}} {
		s.report(listenerwire.HealthStarting, "waiting for "+client.what+" to NATS")
		if err := connected(ctx, client.client); err != nil {
			return err
		}
	}
	if err := s.startPinned(ctx); err != nil {
		return err
	}
	s.checkHub(ctx)
	if err := s.checkReplyPrefix(ctx, answer); err != nil {
		return err
	}
	slotsCtx, stopSlots := serviceboot.FromStop(context.WithoutCancel(ctx), s.stop)
	s.goTracked(func() {
		defer stopSlots()
		s.slots.run(slotsCtx)
	})
	for _, client := range []*bus.Client{store, answer} {
		watchCtx, stopWatching := serviceboot.FromStop(context.WithoutCancel(ctx), s.stop)
		s.goTracked(func() {
			defer stopWatching()
			s.watchHub(watchCtx, client)
		})
	}
	prefixCtx, stopPrefix := serviceboot.FromStop(context.WithoutCancel(ctx), s.stop)
	s.goTracked(func() {
		defer stopPrefix()
		s.watchReplyPrefix(prefixCtx, answer)
	})
	budget, err := senderbudget.New(store, s.guardAPI(store), senderbudget.Limit{PerMinute: s.settings.SenderMessagesPerMinute, Burst: s.settings.SenderMessageBurst}, s.now)
	if err != nil {
		return &startRefusal{err}
	}
	s.budget = budget
	if s.hooks.conditionalWrite != nil {
		budget.SetWriteHook(func(ctx context.Context, empty bool, subject string, expected uint64) error {
			kind := kindBudgetWrite
			if empty {
				kind = kindBudget
			}
			return s.hooks.conditional(ctx, kind, subject, expected)
		})
	}
	if err := s.awaitStores(ctx, store); err != nil {
		return err
	}
	s.startOperationsSignals(ctx, store)
	s.report(listenerwire.HealthHealthy, "")
	s.startConfirmation(ctx)
	s.startKeySightings(ctx)
	s.startFollowingPasses(ctx)
	s.startSending(ctx)
	checked := s.startCheck(ctx)
	var failed error
	if checked {
		if failed = s.servedStored(ctx); failed == nil {
			return s.beginServing(ctx)
		}
	}
	s.waitAtStart(ctx, checked, failed != nil && !errors.Is(failed, errStoresHeld))
	return nil
}

// startCollection runs the replica's collection (runCollection) until the stop channel closes, on a
// context that outlives Start's own: collection runs whether or not any partition owner does, its
// first pass one passEvery after the start and each next one as run schedules it. A replica runs no
// pass at its start, so a rolling restart of every replica does not read the whole bucket from each
// of them at once.
func (s *Service) startCollection(ctx context.Context) {
	collectCtx, stop := serviceboot.FromStop(context.WithoutCancel(ctx), s.stop)
	collecting := make(chan struct{})
	s.mu.Lock()
	s.collecting = collecting
	s.mu.Unlock()
	go func() {
		defer close(collecting)
		defer stop()
		first := time.NewTimer(s.passEvery)
		defer first.Stop()
		select {
		case <-collectCtx.Done():
			return
		case <-first.C:
		}
		_ = s.runCollection(collectCtx)
	}()
}

// Identity is a kind of the service's connections: the CONNECT user each presents beside the
// token, which selects that kind's grant.
type Identity string

const (
	IdentityStore  Identity = natscred.CatchupStoreUser
	IdentityAnswer Identity = natscred.CatchupAnswerUser
)

// connect dials urls as identity, presenting the token Settings.NATSTokenFile names, read afresh
// at each CONNECT. Its keeper moves a reconnecting client to a later token before the presented
// one lapses; a client made with bus.WithoutReconnect runs none (bus.WithServiceToken).
func (s *Service) connect(urls []string, name string, identity Identity, options ...bus.ConnectOption) (*bus.Client, error) {
	client, _, err := s.connectPresenting(urls, name, identity, options...)
	return client, err
}

// connectPresenting is connect, with the token the client's last CONNECT presented, for a client
// made with bus.WithoutReconnect, which presents one. The client reads no setting from the
// process environment, so no ambient credential or proxy changes any of the service's connections,
// refuses before it sends any write of envoy_context_records above its header bound
// (checkHeaderBlock), and sends no store while the replica may store nothing (holdStores).
func (s *Service) connectPresenting(urls []string, name string, identity Identity, options ...bus.ConnectOption) (*bus.Client, func() string, error) {
	reader := &presentedToken{reader: natscred.ServiceFile(s.settings.NATSTokenFile, NATSTokenFileSetting)}
	noEnvironment := func(string) (string, bool) { return "", false }
	options = append([]bus.ConnectOption{
		bus.WithName(name), bus.WithEnvironment(noEnvironment), bus.WithServiceToken(string(identity), reader),
		bus.WithRemoteNATSAuthorization(true), bus.WithSilentCutDetection(), bus.WithLogger(s.logger),
		bus.WithSendCheck(contextRecordsStream, s.checkHeaderBlock), bus.WithStoreGate(s.holdStores, s.storePermission),
	}, options...)
	if s.hooks.requestTimeout > 0 {
		options = append(options, bus.WithRequestTimeout(s.hooks.requestTimeout, s.hooks.requestEnded))
	}
	client, err := bus.Connect(urls, options...)
	if err != nil {
		return nil, nil, fmt.Errorf("%s as %s: %w", NATSTokenFileSetting, identity, err)
	}
	s.hooks.dialed(client)
	return client, reader.last, nil
}

// presentedToken is a token reader that keeps the token its last read answered.
type presentedToken struct {
	reader natscred.TokenReader
	mu     sync.Mutex
	token  string
}

func (p *presentedToken) Read() (string, error) {
	token, err := p.reader.Read()
	if err == nil {
		p.mu.Lock()
		p.token = token
		p.mu.Unlock()
	}
	return token, err
}

func (p *presentedToken) last() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.token
}

func connected(ctx context.Context, client *bus.Client) error {
	for {
		changed := client.ConnectionChanged()
		if client.Connected() {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// storeRead is one store the service reads at start: how Health names it while the service waits
// for it, and its read, which answers a startRefusal for a store the service cannot run under.
type storeRead struct {
	what string
	read func(ctx context.Context) error
}

// awaitStores reads each store the service uses through store, the storage client, in order,
// waiting for each until it exists (awaitStore): ENVOY_MAILBOXES, whose identity and tail every
// capture reads; ENVOY_NOTIFICATIONS, whose source limit sets the stored-read page bound
// (takePageBytes), with the server's max_payload as the source limit of a stream that sets none,
// and its durable catchup-retirements (retirementsDurable); ENVOY_CONTROL, which holds the pass
// records' leading copies beside catch-up's witnesses and confirmation records; the bucket
// envoy_context_records, which holds every context's record and head; ENVOY_CATCHUP_REQUESTS and
// its durable, which the queue's consumption pulls and whose AckWait, at most
// topology.CatchupRequestsAckWait, paces each run's in-progress acknowledgements; and the buckets
// envoy_transfers, envoy_session_positions and envoy_sender_budget, whose stream must allow the
// per-message TTL every write of a sender's budget record carries.
func (s *Service) awaitStores(ctx context.Context, store *bus.Client) error {
	exists := func(stream string) func(context.Context) error {
		return func(ctx context.Context) error {
			_, err := s.readStreamStatus(ctx, store, stream)
			return err
		}
	}
	reads := []storeRead{
		{"stream " + native.MailboxStream, exists(native.MailboxStream)},
		{"stream " + bus.Stream, func(ctx context.Context) error {
			notifications, err := s.readStreamStatus(ctx, store, bus.Stream)
			if err != nil {
				return err
			}
			return s.takePageBytes(notifications.MaxMessageSize, store.ObservedMaxPayload())
		}},
		{"durable " + topology.CatchupRetirementsDurable + " of stream " + bus.Stream, func(ctx context.Context) error {
			return retirementsDurable(ctx, store)
		}},
		{"stream " + native.ControlStream, exists(native.ControlStream)},
		{"bucket " + native.ContextRecordsBucket, exists(contextRecordsStream)},
		{"stream " + topology.CatchupRequestsStream, exists(topology.CatchupRequestsStream)},
		{"durable " + topology.CatchupRequestsDurable + " of stream " + topology.CatchupRequestsStream, func(ctx context.Context) error {
			durable, err := store.ConsumerState(ctx, topology.CatchupRequestsStream, topology.CatchupRequestsDurable)
			if err != nil {
				return err
			}
			if durable.AckWait > topology.CatchupRequestsAckWait {
				return &startRefusal{fmt.Errorf("the durable %s of stream %s has AckWait %s, longer than %s: a replica acknowledges its progress every third of AckWait, so another replica would take a stopped replica's request later than the service's bound allows",
					topology.CatchupRequestsDurable, topology.CatchupRequestsStream, durable.AckWait, topology.CatchupRequestsAckWait)}
			}
			return nil
		}},
		{"bucket " + native.TransfersBucket, exists(transfersStream)},
		{"bucket " + native.PositionsBucket, exists(positionsStream)},
		{"bucket " + topology.SenderBudgetBucket, func(ctx context.Context) error {
			budget, err := store.StreamStatus(ctx, budgetStream, "")
			if err != nil {
				return err
			}
			if !budget.AllowsMessageTTL {
				return &startRefusal{fmt.Errorf("the bucket %s allows no per-message TTL: every write of a sender's budget record carries one (Nats-TTL), which its stream refuses, so no charge could be counted",
					topology.SenderBudgetBucket)}
			}
			return nil
		}},
	}
	for _, read := range reads {
		if err := s.awaitStore(ctx, read); err != nil {
			return err
		}
	}
	return nil
}

// retirementsDurable reads the durable catchup-retirements of ENVOY_NOTIFICATIONS through store, the
// storage client: one read of the durable's info (bus.Client.ConsumerState), and never a create or
// an update, since storage provisions the durable beside the queue's. A durable that does not exist
// is bus.ErrNoConsumer, which the start waits out as it waits for every store. One that exists but
// differs from topology.CatchupRetirementsFixedSettings, the durable the service takes the partition
// owners' retirement requests through, refuses the start, naming the durable and how it delivers:
// pulled, with an explicit acknowledgement, from the first request its filter holds, its filters,
// MaxAckPending, AckWait and MaxDeliver.
func retirementsDurable(ctx context.Context, store *bus.Client) error {
	durable, err := store.ConsumerState(ctx, bus.Stream, topology.CatchupRetirementsDurable)
	if err != nil {
		return err
	}
	want := bus.DeclaredConsumerSettings(topology.CatchupRetirementsFixedSettings())
	if !durable.ConsumerSettings.Equal(want) {
		return &startRefusal{fmt.Errorf("the durable %s of stream %s is pulled %t, takes an explicit acknowledgement %t, delivers from the first request %t, filters on %q and has MaxAckPending %d, AckWait %s and MaxDeliver %d: the service requires the durable storage provisions, pulled %t, taking an explicit acknowledgement %t, delivering from the first request %t, filtering on %q, with MaxAckPending %d, AckWait %s and MaxDeliver %d, and never creates or changes it",
			topology.CatchupRetirementsDurable, bus.Stream, durable.Pull, durable.AckExplicit, durable.DeliverAll, durable.FilterSubjects, durable.MaxAckPending, durable.AckWait, durable.MaxDeliver,
			want.Pull, want.AckExplicit, want.DeliverAll, want.FilterSubjects, want.MaxAckPending, want.AckWait, want.MaxDeliver)}
	}
	return nil
}

// awaitStore makes store's read until it succeeds, each read bounded by requestWait, and every
// storeRetryWait after one that fails: Health is starting meanwhile, naming the store as one that
// does not exist (bus.ErrNoStream, bus.ErrNoConsumer) or one whose read failed. A wait that began
// while Health was healthy, as a bind of the queue's or the owner retirements' durable after Start
// can (consume, consumeRetirements), reports healthy again once its read succeeds. A report another
// part of the service makes during the wait stands, and so does Stop's. A startRefusal ends the
// wait at once with its error, and so does ctx's end with ctx's.
func (s *Service) awaitStore(ctx context.Context, store storeRead) error {
	waiting, wasHealthy := "", false
	for {
		readCtx, cancel := context.WithTimeout(ctx, requestWait)
		err := store.read(readCtx)
		cancel()
		if err == nil {
			if wasHealthy {
				s.reportOver(waiting, listenerwire.HealthHealthy, "")
			}
			return nil
		}
		if refused := (*startRefusal)(nil); errors.As(err, &refused) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		why := fmt.Sprintf("waiting for %s, which does not exist", store.what)
		if !errors.Is(err, bus.ErrNoStream) && !errors.Is(err, bus.ErrNoConsumer) {
			why = fmt.Sprintf("waiting for %s, whose read failed: %v", store.what, err)
		}
		if why != waiting {
			if waiting == "" {
				wasHealthy = s.report(listenerwire.HealthStarting, why) == listenerwire.HealthHealthy
			} else {
				s.reportOver(waiting, listenerwire.HealthStarting, why)
			}
			waiting = why
			s.logger.Warn("catch-up start waits for a store", "store", store.what, "reason", why)
		}
		timer := time.NewTimer(storeRetryWait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
}

// consume starts the queue's consumption on store, the storage client: the pull of the durable
// envoy-catchup of ENVOY_CATCHUP_REQUESTS (bus.Client.Consume), each pull gated on a free reader of
// s.readers, the pool the operator's replays share (bus.WithSlots), whose handler runs each request
// it takes (run). Its bind is a read of the durable, made again as a store's read is while it fails
// (awaitStore). The consumption runs until the replica stops serving (dropWork) or Stop stops it.
func (s *Service) consume(ctx context.Context, store *bus.Client) error {
	return s.awaitStore(ctx, storeRead{"durable " + topology.CatchupRequestsDurable + " of stream " + topology.CatchupRequestsStream, func(ctx context.Context) error {
		consumption, err := store.Consume(ctx, topology.CatchupRequestsStream, topology.CatchupRequestsDurable, s.run, bus.WithSlots(s.readers))
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.consumption = consumption
		s.mu.Unlock()
		return nil
	}})
}

// takePageBytes sets the stored-read page bound from the deployed source limit: maxMsgSize, the
// max_msg_size of ENVOY_NOTIFICATIONS, which the parent design makes the source admission limit,
// or where the stream sets none, maxPayload, the largest message its server takes from a client.
// The page budget of one source at that limit (native.StoredReadPageBudgetBytes) is the bound where
// Settings.PageBytes is unset, and the least it may be where set, so a page holds the largest
// source the stream admits; a smaller one refuses the start.
func (s *Service) takePageBytes(maxMsgSize int32, maxPayload int64) error {
	sourceLimit := int64(maxMsgSize)
	if sourceLimit <= 0 {
		sourceLimit = maxPayload
	}
	budget, err := native.StoredReadPageBudgetBytes(sourceLimit)
	if err != nil {
		return &startRefusal{fmt.Errorf("the page budget of %s's source limit: %w", bus.Stream, err)}
	}
	pageBytes := s.settings.PageBytes
	if pageBytes == 0 {
		pageBytes = budget
	}
	if pageBytes < budget {
		return &startRefusal{fmt.Errorf("%s is %d, below %d bytes, the stored-read page of one source at %s's source limit of %d bytes",
			PageBytesSetting, pageBytes, budget, bus.Stream, sourceLimit)}
	}
	s.mu.Lock()
	s.pageBytes = pageBytes
	s.sourceLimit = sourceLimit
	s.mu.Unlock()
	return nil
}

// serveEndpoints adds the NATS Services service on answer, the answering client, with every
// endpoint of endpoints, each in the one queue group every replica shares, and flushes their
// subscriptions to the server. The bus logs each asynchronous error of their subscriptions at
// ERROR with the service's logger.
func (s *Service) serveEndpoints(ctx context.Context, answer *bus.Client) error {
	service, err := answer.AddService(bus.ServiceConfig{
		Name:        ServiceName,
		Version:     serviceVersion,
		Description: "Envoy's catch-up service: a session context's catch-up verbs, a Legion daemon's trusted read and the operator's replay",
		QueueGroup:  queueGroup,
		ReplyGate:   s.storePermission,
	})
	if err != nil {
		return fmt.Errorf("add the NATS Services service %s: %w", ServiceName, err)
	}
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		return errors.Join(errors.New("the catch-up service is stopping"), service.Stop())
	}
	s.service = service
	s.mu.Unlock()
	served := s.endpoints()
	for _, e := range served {
		if s.stopped() {
			return errors.New("the catch-up service is stopping")
		}
		if err := service.AddEndpoint(e.name, e.subject, s.serve(e)); err != nil {
			return fmt.Errorf("add the endpoint %s on %s: %w", e.name, e.subject, err)
		}
	}
	flushCtx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	if err := s.hooks.flushEndpoints(flushCtx, answer.Flush); err != nil {
		return fmt.Errorf("flush the endpoints' subscriptions: %w", err)
	}
	s.logger.Info("catch-up serves its endpoints", "service", ServiceName, "endpoints", len(served), "queue_group", queueGroup)
	return nil
}

// report sets the service's health to status, with why, until Stop begins: from then the service
// reports that it stops, whatever an unfinished start reports. It answers the status it replaced.
func (s *Service) report(status, why string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	replaced := s.health.Status
	if !s.stopping {
		s.health = listenerwire.Health{Status: status, Error: why}
	}
	return replaced
}

// reportOver sets the service's health to status, with why, only where it still is the starting
// report that names waiting, a store's wait (awaitStore), so a report made since stands.
func (s *Service) reportOver(waiting, status, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.health.Status == listenerwire.HealthStarting && s.health.Error == waiting {
		s.health = listenerwire.Health{Status: status, Error: why}
	}
}

// Health is the service's health now: starting until Start has read every store, naming what it
// waits for; healthy once it has, with its storage and answering connections connected and, while
// it serves, its endpoints on the answering one, whether or not its start check still waits;
// starting again while a bind of the queue's or the owner retirements' durable fails, and healthy
// once it binds (awaitStore); degraded while either connection is not, or the endpoints are on a
// connection the answering client no longer serves on; unhealthy after Start refused to start or
// the endpoints could not be added; and degraded once Stop begins. A pinned connection that has
// closed leaves health as it leaves the hub check, until its new dial: requests that need it answer
// unavailable meanwhile.
func (s *Service) Health() listenerwire.Health {
	s.mu.Lock()
	health, answer, store, service := s.health, s.answer, s.store, s.service
	s.mu.Unlock()
	if health.Status != listenerwire.HealthHealthy {
		return health
	}
	for _, client := range []struct {
		what   string
		client *bus.Client
	}{{"the answering connection", answer}, {"the storage connection", store}} {
		if client.client == nil || !client.client.Connected() {
			return listenerwire.Health{Status: listenerwire.HealthDegraded, Error: client.what + " to NATS is not connected"}
		}
	}
	// The endpoints stay on the connection they were added on, which the answering client replaces
	// once it has closed.
	if service != nil && !service.Connected() {
		return listenerwire.Health{Status: listenerwire.HealthDegraded, Error: "the endpoints' connection to NATS is not the answering connection"}
	}
	return health
}

// Handler serves the service's health (Health) on /healthz and /readyz as listenerwire.Health, the
// one health body of Envoy's services, and its metrics on /metrics. Liveness, /healthz, answers 200
// but for an unhealthy service, which answers 503; readiness, /readyz, answers 200 only for a
// healthy one whose hub check passes, whose reply prefix the hub takes and whose confirmation record
// it has read in a form it takes, and reads neither the start wait nor the sending connection, so a
// replica that waits for Dispatch's step or fan-out's ownership reports ready. So a starting service
// answers 200 and 503, a healthy one 200 and 200 once those hold, and an unhealthy one 503 and 503.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/metrics", s.registry.Handler())
	for _, path := range []string{"/healthz", "/readyz"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				w.Header().Set("Allow", http.MethodGet)
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			health := s.Health()
			status := http.StatusOK
			if health.Status == listenerwire.HealthUnhealthy || (path == "/readyz" && (health.Status != listenerwire.HealthHealthy || !s.causeHolds(servingHubCheck) || !s.causeHolds(servingReplyPrefix) || !s.causeHolds(servingRecordForm))) {
				status = http.StatusServiceUnavailable
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(health)
		})
	}
	return mux
}

// Stop drains the service: it reports that it stops, closes the stop channel, so Start, every
// request's waits, every run, every sender of a dead letter's notice, the copies' follower and
// the collection end at once (a stored read's wait answers its page with its bound ended, and a run
// hands its request back to the durable, so another replica takes it at once), and waits for Start
// and the start check's loop (waitAtStart) to return; then it stops the endpoints, so no new request
// reaches a handler, waits for each request's handler to answer, for each notice sender, for the
// follower and for the collection to return, stops the queue's and the owner retirements'
// consumptions, which pull no more and return once each handler has acknowledged its message or
// handed it back to the durable, waits for the pinned watcher (keepPinned), flushes and closes the
// sending connections (drainSending), and drains the three clients. ctx bounds it: once Start has
// returned, at ctx's end it closes each client and returns ctx's error; a pinned dial still running
// then installs nothing and closes the client it gets.
// A second Stop waits for the requests the first left running.
func (s *Service) Stop(ctx context.Context) error {
	s.mu.Lock()
	if !s.stopping {
		s.stopping = true
		s.health = listenerwire.Health{Status: listenerwire.HealthDegraded, Error: "the catch-up service is stopping"}
		close(s.stop)
	}
	started := s.started
	s.mu.Unlock()
	if started {
		select {
		case <-s.startDone:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	waiting := s.startWaitDone
	s.mu.Unlock()
	if waiting != nil {
		select {
		case <-waiting:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	service, consumption, retirements, collecting, pinnedWatching, answer, store, pinned := s.service, s.consumption, s.retirements, s.collecting, s.pinnedWatching, s.answer, s.store, s.pinnedClient
	s.service = nil
	s.mu.Unlock()
	var errs []error
	if service != nil {
		if err := service.Stop(); err != nil {
			errs = append(errs, fmt.Errorf("stop the endpoints: %w", err))
		}
	}
	answered := make(chan struct{})
	go func() {
		// The bus logs each outcome that failed to send, and the durable delivers each such
		// message again, as it does one a stopped replica did not answer.
		for _, c := range []*bus.Consumption{consumption, retirements} {
			if c != nil {
				_ = c.Stop()
			}
		}
		s.handlers.Wait()
		s.drainContextRefunds(ctx)
		s.endPinned()
		if collecting != nil {
			<-collecting
		}
		if pinnedWatching != nil {
			<-pinnedWatching
		}
		close(answered)
	}()
	select {
	case <-answered:
	case <-ctx.Done():
		s.dropContextRefunds()
		current := s.endPinned()
		if current != nil && current != pinned {
			current.Close()
		}
		s.closeSending()
		for _, client := range []*bus.Client{answer, store, pinned} {
			if client != nil {
				client.Close()
			}
		}
		return errors.Join(append(errs, ctx.Err())...)
	}
	pinned = s.endPinned()
	s.drainSending(ctx)
	for _, client := range []*bus.Client{answer, store, pinned} {
		if err := s.drain(ctx, client); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Service) stopped() bool {
	select {
	case <-s.stop:
		return true
	default:
		return false
	}
}

// drain drains client, so the answers its handlers published reach the server before its
// connection closes (bus.Client.Drain), and returns once it is closed, or closes it at ctx's end
// and returns ctx's error. The drain's own bound is ctx's deadline, or Settings.DrainLimit for a
// ctx that has none. A client that is not connected has nothing to deliver, and is closed at once.
func (s *Service) drain(ctx context.Context, client *bus.Client) error {
	if client == nil {
		return nil
	}
	if !client.Connected() {
		client.Close()
		return nil
	}
	bound := s.settings.DrainLimit
	if deadline, ok := ctx.Deadline(); ok {
		bound = time.Until(deadline)
	}
	drained := make(chan error, 1)
	go func() { drained <- client.Drain(bound) }()
	select {
	case err := <-drained:
		return err
	case <-ctx.Done():
		client.Close()
		return ctx.Err()
	}
}
