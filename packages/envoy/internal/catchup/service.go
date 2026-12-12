// Package catchup is Envoy's catch-up service: the NATS Services service envoy-catchup, which
// answers each catch-up verb of a session context (envoy.catchup.v1.<verb>.session.<sid>.<ctx>),
// a Legion daemon's trusted read (envoy.catchup.v1.read.daemon.<token>) and the operator's replay
// (envoy.catchup.v1.replay.operator.<identity>), in two or more replicas whose endpoints share one
// queue group. A replica runs on two connections, each under its own identity of the store
// account: the answering connection takes the requests and publishes only their answers, on the
// reply subjects of imported requests (_R_.>) and of direct ones (_INBOX_envoy.>); the storage
// connection reads and writes the stores and publishes the frames, and no request is taken on it.
// The service creates no stream, bucket or durable: it reads each store it uses at start, and
// starts once each exists.
//
// cmd/catchup runs it as envoy-catchup, reading its settings through Settings' table alone, and
// catchuptest starts it in a test on a catch-up cluster (testnats.StartCatchupCluster).
package catchup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	// ServiceName is the name the service answers NATS Services' $SRV requests under.
	ServiceName = "envoy-catchup"
	// serviceVersion is the version NATS Services lists the service at: that of the catch-up
	// protocol, envoy.catchup.v1.
	serviceVersion = "1.0.0"
	// queueGroup is the queue group of every endpoint of every replica, so NATS hands each request
	// to one replica.
	queueGroup = "envoy-catchup"
	// maxAckWait is the longest AckWait of the queue's durable the service runs under. A replica
	// sends an in-progress acknowledgement every third of it while a request runs, so once the
	// server has a stopped replica's last one it offers the request again within this time, inside
	// the 15 seconds in which a stopped replica's work must resume.
	maxAckWait = 10 * time.Second
	// storeRetryWait is how long Start waits before it reads again a store that does not exist yet,
	// or whose read failed: no event tells the storage identity a store was made.
	storeRetryWait = time.Second
	// requestWait bounds each of Start's requests: a read of a store and the flush of the
	// endpoints' subscriptions.
	requestWait = 5 * time.Second
)

// Config is what a catch-up service runs on.
type Config struct {
	// Settings are the program's settings as ReadSettings takes them. The service dials
	// Settings.NATSURLs as each identity whose seed file Settings names, and holds itself to the
	// rest; New refuses Values that break the table's rules.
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
	// hooks are the points a test of this package watches or holds a replica's work at, which only
	// the package's own tests set (export_test.go).
	hooks hooks
}

// Service is one replica of the catch-up service. New makes it; Start dials its connections, waits
// for its stores and serves its endpoints; Stop drains it. Health reports where it is, and Handler
// serves that report on /healthz and /readyz with its metrics on /metrics.
type Service struct {
	settings Values
	now      func() time.Time
	logger   *slog.Logger
	registry *metrics.Registry
	// stop closes when Stop begins. Start's waits and every request's context are derived from it
	// (serviceboot.FromStop), so a stop ends each of them at once.
	stop chan struct{}
	// startDone closes when Start returns, so Stop takes the connections only once Start has
	// stopped making them.
	startDone chan struct{}
	// handlers counts the requests whose handler runs, each on a goroutine of its own, so Stop
	// waits for them to answer.
	handlers sync.WaitGroup
	// inFlight is the same count, for the in-flight gauge.
	inFlight atomic.Int64
	// hooks are Config's.
	hooks hooks
	// history is Config.ProfileHistory.
	history ProfileHistory
	// retentionTTL is a session copy's TTL as the retention rule reads it: native.FanoutCopyTTL,
	// or a test's shorter one (hooks.retentionTTL).
	retentionTTL time.Duration
	// readers holds one token for each request this replica runs, and for the one pull that waits
	// for a request while a reader is free: at most maxReaders.
	readers chan struct{}
	// activeReaders counts the requests this replica runs now, for the active-reader gauge.
	activeReaders atomic.Int64
	// runs counts the queue's puller and each run it started, so Stop waits for every request to
	// be answered or handed back before it drains the connections.
	runs sync.WaitGroup
	// answersGivenUp counts the answers not published within the minute after their reads, and
	// copiesRefused the stored items the frame builder refused, which no frame carries.
	answersGivenUp *metrics.Counter
	copiesRefused  *metrics.Counter
	// transferKeyMissing counts the registrations of a moved session refused transfer_pending
	// because its transfer key is missing or names another transfer: the transfer gate's alert.
	transferKeyMissing *metrics.Counter
	// noticeNonceTaken counts the dead letters whose notice's publish was answered as a duplicate
	// of another message, under the nonce their record held, and which were stored again under a
	// new nonce.
	noticeNonceTaken *metrics.Counter
	// reservationsDropped counts the open reservations the reserve endpoint's reservations dropped
	// to keep a sender's budget record within senderbudget.MaxOpenReservations.
	reservationsDropped *metrics.Counter
	// refused and deadLettered count the permanent refusals libraries reported and the dead-letter
	// records stored, and owed is what each live context owed at its last tail check, which the
	// oldest-owed gauge reads: the series of observed delivery (ObservedSeries).
	refused      *metrics.Counter
	deadLettered *metrics.Counter
	owed         owedAges

	// Start sets each of these before it serves the endpoints and starts the puller, and none
	// changes after.
	//
	// ackWait is the queue durable's AckWait: a run keeps its request in progress every third of
	// it.
	ackWait time.Duration
	// js is JetStream on the storage connection, and mailboxes, notifications and requests are the
	// handles of ENVOY_MAILBOXES, of ENVOY_NOTIFICATIONS and of the queue's durable that Start read.
	js            jetstream.JetStream
	mailboxes     jetstream.Stream
	notifications jetstream.Stream
	requests      jetstream.Consumer
	// budget is the sender budget the reserve and settle endpoints draw on, on js, of the
	// Settings' rate and burst.
	budget *senderbudget.Budget

	mu       sync.Mutex
	health   listenerwire.Health
	started  bool
	stopping bool
	answer   *nats.Conn
	store    *nats.Conn
	service  micro.Service
	// pageBytes is the byte bound of one stored-read page: Settings.PageBytes, or where that is
	// unset the page budget of one source at the deployed source limit, which Start reads.
	pageBytes int64
}

// New is a catch-up service of cfg, not yet started. It refuses Settings that break the table's
// rules (Settings), naming the setting.
func New(cfg Config) (*Service, error) {
	if err := cfg.Settings.check(); err != nil {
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
	retentionTTL := cfg.hooks.retentionTTL
	if retentionTTL == 0 {
		ttl, err := time.ParseDuration(native.FanoutCopyTTL)
		if err != nil {
			return nil, fmt.Errorf("read a session copy's TTL %q: %w", native.FanoutCopyTTL, err)
		}
		retentionTTL = ttl
	}
	s := &Service{
		settings:     cfg.Settings,
		now:          now,
		logger:       logger,
		registry:     metrics.New(),
		stop:         make(chan struct{}),
		startDone:    make(chan struct{}),
		hooks:        cfg.hooks,
		history:      cfg.ProfileHistory,
		retentionTTL: retentionTTL,
		readers:      make(chan struct{}, maxReaders),
		health:       listenerwire.Health{Status: listenerwire.HealthStarting, Error: "the catch-up service has not started"},
	}
	s.registry.NewGaugeFunc("envoy_catchup_requests_in_flight", "Catch-up requests whose handler runs now.", s.inFlight.Load)
	s.registry.NewGaugeFunc("envoy_catchup_active_readers", "Catch-up requests this replica runs now, at most 32.", s.activeReaders.Load)
	s.answersGivenUp = s.registry.NewCounter("envoy_catchup_answers_given_up_total", "Catch-up answers not published within the minute after their reads, and given up.")
	s.copiesRefused = s.registry.NewCounter("envoy_catchup_copies_refused_total", "Stored mailbox items the frame builder refused, which no catch-up frame carries.")
	s.transferKeyMissing = s.registry.NewCounter("envoy_catchup_transfer_key_missing_total", "Registrations of a moved session refused transfer_pending because its transfer key is missing or names another transfer than its newest move from legacy to native.")
	s.noticeNonceTaken = s.registry.NewCounter("envoy_catchup_dead_letter_notice_nonce_taken_total", "Dead letters whose notice's nonce another message held, each stored again under a new nonce that its notice was published under.")
	s.reservationsDropped = s.registry.NewCounter("envoy_catchup_sender_reservations_dropped_total", "Open sender reservations dropped, oldest first, to keep a sender's budget record within its bound; each dropped charge stays spent.")
	s.refused = s.registry.NewCounter(RefusedSeries, "Permanent refusals of a message that libraries reported and catch-up accepted: each dead-letter request answered its record, a refusal sent again among them.")
	s.deadLettered = s.registry.NewCounter(DeadLetteredSeries, "Dead-letter records catch-up stored durably, each once however many requests found it stored.")
	s.registry.NewGaugeFunc(OldestOwedSeries, "Age in seconds, by catch-up's clock, of the oldest data item a live context still owes: the largest over the contexts this replica's tail checks read in the last heartbeat period, 0 when none of them owes one.", func() int64 {
		return s.owed.oldest(s.now())
	})
	return s, nil
}

// startRefusal is an error that refuses the start outright: a store whose settings the service
// cannot run under, which no wait repairs.
type startRefusal struct{ err error }

func (r *startRefusal) Error() string { return r.err.Error() }
func (r *startRefusal) Unwrap() error { return r.err }

// Start dials the service's two connections, waits for both to connect and for each store the
// service reads, then serves its endpoints and starts taking requests from the queue's durable
// (pull), and returns nil once it does. Until then Health is starting and names what it waits for:
// a connection, or a store that does not exist yet or whose read failed, which it reads again
// every second. No wait gives up, since the stores are their owners' to make. It refuses to start,
// with an error naming what it refused, a queue durable whose AckWait is longer than 10 seconds,
// and a Settings.PageBytes below the page budget of one source at the deployed source limit;
// Health is unhealthy after a refusal. ctx bounds the start, and so does Stop. A service starts
// once.
func (s *Service) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("catchup: the service has already started")
	}
	s.started = true
	s.mu.Unlock()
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
	answer, err := s.dial(ServiceName+"-answer", AnswerCredentialsFileSetting, s.settings.AnswerCredentialsFile)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.answer = answer
	s.mu.Unlock()
	store, err := s.dial(ServiceName+"-store", StoreCredentialsFileSetting, s.settings.StoreCredentialsFile)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.store = store
	s.mu.Unlock()
	for _, conn := range []struct {
		what string
		conn *nats.Conn
	}{{"the answering connection", answer}, {"the storage connection", store}} {
		s.report(listenerwire.HealthStarting, "waiting for "+conn.what+" to NATS")
		if err := connected(ctx, conn.conn); err != nil {
			return err
		}
	}
	js, err := jetstream.New(store)
	if err != nil {
		return fmt.Errorf("open JetStream on the storage connection: %w", err)
	}
	s.js = js
	budget, err := senderbudget.New(js, senderbudget.Limit{PerMinute: s.settings.SenderMessagesPerMinute, Burst: s.settings.SenderMessageBurst}, s.now)
	if err != nil {
		return &startRefusal{err}
	}
	s.budget = budget
	if err := s.awaitStores(ctx, js, store); err != nil {
		return err
	}
	if err := s.serveEndpoints(ctx, answer); err != nil {
		return err
	}
	// The puller's context is the stop's alone, not the start's, which ends as Start returns.
	pulling, stopPulling := serviceboot.FromStop(context.Background(), s.stop)
	s.runs.Add(1)
	go func() {
		defer stopPulling()
		s.pull(pulling, s.requests)
	}()
	return nil
}

// dial is a connection to Settings.NATSURLs as the identity whose user nkey seed the file at path
// holds, the value of setting, made in the background (bus.Dial): nats.go connects it in place and
// reconnects it for as long as it stays open. Its environment is the seed alone, so it reads no
// other variable of the process.
func (s *Service) dial(name, setting, path string) (*nats.Conn, error) {
	contents, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s names a file that cannot be read: %w", setting, redact.File(err))
	}
	seed := strings.TrimSpace(string(contents))
	clear(contents)
	lookup := func(variable string) (string, bool) {
		if variable == bus.NkeySeedEnvVar {
			return seed, true
		}
		return "", false
	}
	conn, err := bus.Dial(name, s.settings.NATSURLs, lookup,
		bus.WithRemoteNATSAuthorization(true), bus.WithConnectInBackground(), bus.WithSilentCutDetection(), bus.WithLogger(s.logger))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", setting, err)
	}
	return conn, nil
}

// connected returns once conn is connected, or ctx's error once ctx ends first.
func connected(ctx context.Context, conn *nats.Conn) error {
	changed := conn.StatusChanged(nats.CONNECTED)
	defer conn.RemoveStatusListener(changed)
	if conn.IsConnected() {
		return nil
	}
	select {
	case <-changed:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// storeRead is one store the service reads at start: how Health names it while the service waits
// for it, and its read, which answers a startRefusal for a store the service cannot run under.
type storeRead struct {
	what string
	read func(ctx context.Context) error
}

// awaitStores reads each store the service uses on js, in order, waiting for each until it exists:
// ENVOY_MAILBOXES, whose handle every capture reads; ENVOY_NOTIFICATIONS, whose source limit sets
// the stored-read page bound (takePageBytes); ENVOY_CATCHUP_REQUESTS and its durable, whose
// handle the puller pulls and whose AckWait, at most maxAckWait, paces each run's in-progress
// acknowledgements; and the buckets envoy_transfers, envoy_session_positions and
// envoy_sender_budget. store is the connection js runs on, whose server's max_payload is the
// source limit of a stream that sets none.
func (s *Service) awaitStores(ctx context.Context, js jetstream.JetStream, store *nats.Conn) error {
	stream := func(name string) func(context.Context) error {
		return func(ctx context.Context) error {
			_, err := js.Stream(ctx, name)
			return err
		}
	}
	bucket := func(name string) func(context.Context) error {
		return func(ctx context.Context) error {
			_, err := js.KeyValue(ctx, name)
			return err
		}
	}
	reads := []storeRead{
		{"stream " + native.MailboxStream, func(ctx context.Context) error {
			mailboxes, err := js.Stream(ctx, native.MailboxStream)
			if err != nil {
				return err
			}
			s.mailboxes = mailboxes
			return nil
		}},
		{"stream " + bus.Stream, func(ctx context.Context) error {
			notifications, err := js.Stream(ctx, bus.Stream)
			if err != nil {
				return err
			}
			s.notifications = notifications
			return s.takePageBytes(notifications.CachedInfo().Config.MaxMsgSize, store.MaxPayload())
		}},
		{"stream " + topology.CatchupRequestsStream, stream(topology.CatchupRequestsStream)},
		{"durable " + topology.CatchupRequestsDurable + " of stream " + topology.CatchupRequestsStream, func(ctx context.Context) error {
			durable, err := js.Consumer(ctx, topology.CatchupRequestsStream, topology.CatchupRequestsDurable)
			if err != nil {
				return err
			}
			if wait := durable.CachedInfo().Config.AckWait; wait > maxAckWait {
				return &startRefusal{fmt.Errorf("the durable %s of stream %s has AckWait %s, longer than %s: a replica acknowledges its progress every third of AckWait, so another replica would take a stopped replica's request later than the service's bound allows",
					topology.CatchupRequestsDurable, topology.CatchupRequestsStream, wait, maxAckWait)}
			}
			s.requests, s.ackWait = durable, durable.CachedInfo().Config.AckWait
			return nil
		}},
		{"bucket " + native.TransfersBucket, bucket(native.TransfersBucket)},
		{"bucket " + native.PositionsBucket, bucket(native.PositionsBucket)},
		{"bucket " + topology.SenderBudgetBucket, bucket(topology.SenderBudgetBucket)},
	}
	for _, store := range reads {
		waiting := ""
		for {
			readCtx, cancel := context.WithTimeout(ctx, requestWait)
			err := store.read(readCtx)
			cancel()
			if err == nil {
				break
			}
			if refused := (*startRefusal)(nil); errors.As(err, &refused) {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			why := fmt.Sprintf("waiting for %s, which does not exist", store.what)
			if !errors.Is(err, jetstream.ErrStreamNotFound) && !errors.Is(err, jetstream.ErrConsumerNotFound) && !errors.Is(err, jetstream.ErrBucketNotFound) {
				why = fmt.Sprintf("waiting for %s, whose read failed: %v", store.what, err)
			}
			if why != waiting {
				waiting = why
				s.report(listenerwire.HealthStarting, why)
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
	return nil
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
	s.mu.Unlock()
	return nil
}

// serveEndpoints adds the NATS Services service on answer with every endpoint of endpoints, each in
// the one queue group every replica shares, flushes their subscriptions to the server, and reports
// the service healthy.
func (s *Service) serveEndpoints(ctx context.Context, answer *nats.Conn) error {
	service, err := micro.AddService(answer, micro.Config{
		Name:        ServiceName,
		Version:     serviceVersion,
		Description: "Envoy's catch-up service: a session context's catch-up verbs, a Legion daemon's trusted read and the operator's replay",
		QueueGroup:  queueGroup,
		ErrorHandler: func(_ micro.Service, err *micro.NATSError) {
			s.logger.Error("catch-up endpoint subscription failed", "subject", err.Subject, "error", err.Description)
		},
	})
	if err != nil {
		return fmt.Errorf("add the NATS Services service %s: %w", ServiceName, err)
	}
	s.mu.Lock()
	s.service = service
	s.mu.Unlock()
	served := s.endpoints()
	for _, e := range served {
		if err := service.AddEndpoint(e.name, s.serve(e), micro.WithEndpointSubject(e.subject)); err != nil {
			return fmt.Errorf("add the endpoint %s on %s: %w", e.name, e.subject, err)
		}
	}
	flushCtx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	if err := answer.FlushWithContext(flushCtx); err != nil {
		return fmt.Errorf("flush the endpoints' subscriptions: %w", err)
	}
	s.report(listenerwire.HealthHealthy, "")
	s.logger.Info("catch-up serves its endpoints", "service", ServiceName, "endpoints", len(served), "queue_group", queueGroup)
	return nil
}

// report sets the service's health to status, with why, until Stop begins: from then the service
// reports that it stops, whatever an unfinished start reports.
func (s *Service) report(status, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stopping {
		s.health = listenerwire.Health{Status: status, Error: why}
	}
}

// Health is the service's health now: starting until Start serves the endpoints, naming what it
// waits for; healthy while it serves them with both connections connected, and degraded while one
// is not; unhealthy after Start refused to start; and degraded once Stop begins.
func (s *Service) Health() listenerwire.Health {
	s.mu.Lock()
	health, answer, store := s.health, s.answer, s.store
	s.mu.Unlock()
	if health.Status != listenerwire.HealthHealthy {
		return health
	}
	for _, conn := range []struct {
		what string
		conn *nats.Conn
	}{{"the answering connection", answer}, {"the storage connection", store}} {
		if !conn.conn.IsConnected() {
			return listenerwire.Health{Status: listenerwire.HealthDegraded, Error: conn.what + " to NATS is not connected"}
		}
	}
	return health
}

// Handler serves the service's health (Health) on /healthz and /readyz as listenerwire.Health, the
// one health body of Envoy's services, and its metrics on /metrics. Liveness, /healthz, answers 200
// but for an unhealthy service, which answers 503; readiness, /readyz, answers 200 only for a
// healthy one. So a starting service answers 200 and 503, a healthy one 200 and 200, and an
// unhealthy one 503 and 503.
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
			if health.Status == listenerwire.HealthUnhealthy || (path == "/readyz" && health.Status != listenerwire.HealthHealthy) {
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
// request's waits, the queue's puller and every run end at once (a stored read's wait answers its
// page with its bound ended, and a run hands its request back to the durable, so another replica
// takes it at once), and waits for Start to return; then it stops the endpoints, so no new request
// reaches a handler, waits for each request's handler to answer and for each run to acknowledge its
// request or hand it back to the durable, and drains both connections. ctx bounds it: at ctx's end
// it closes both connections and returns ctx's error. A second Stop waits for the requests the
// first left running.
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
	service, answer, store := s.service, s.answer, s.store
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
		s.handlers.Wait()
		s.runs.Wait()
		close(answered)
	}()
	select {
	case <-answered:
	case <-ctx.Done():
		for _, conn := range []*nats.Conn{answer, store} {
			if conn != nil {
				conn.Close()
			}
		}
		return errors.Join(append(errs, ctx.Err())...)
	}
	for _, conn := range []*nats.Conn{answer, store} {
		if err := drain(ctx, conn); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// stopped reports whether Stop has begun.
func (s *Service) stopped() bool {
	select {
	case <-s.stop:
		return true
	default:
		return false
	}
}

// drain drains conn, so the answers its handlers published reach the server before it closes, and
// returns once it is closed, or closes it at ctx's end and returns ctx's error. A connection that
// is not connected has nothing to deliver, and is closed at once.
func drain(ctx context.Context, conn *nats.Conn) error {
	if conn == nil {
		return nil
	}
	closed := conn.StatusChanged(nats.CLOSED)
	defer conn.RemoveStatusListener(closed)
	if conn.IsClosed() {
		return nil
	}
	if !conn.IsConnected() || conn.Drain() != nil {
		conn.Close()
		return nil
	}
	select {
	case <-closed:
		return nil
	case <-ctx.Done():
		conn.Close()
		return ctx.Err()
	}
}
