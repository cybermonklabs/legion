// Package catchup is Envoy's read service. A session of the native path stores nothing itself: it sends
// a heartbeat for each of its processes, and the service writes the process's presence and answers. By
// the call list a session says what it follows, by mail it gets what it lacks, by receipt it says how far
// all is handled, and by refuse that its host can never take a copy. A heartbeat with mail hears what is new.
//
// An operator asks by report how the mail of a session stands, has handled mail go out again by give_again, and puts a
// wrong place right by set_place. These calls are answered below the operator's own reply address alone, and share few
// places, so that they keep no session waiting. A report comes also while the service may give out no mail, and says why.
// The tool that moves a session back to the old path ends its list by move_end, and hears what of its mail stays here.
// It is answered below its own reply address alone.
//
// It uses two logins. The answering one takes the calls and answers them, and has no right on any
// store. The storage one reads and writes, and can answer nobody. Where the streams stand on two sets of
// NATS servers, the storage one signs in on each of them, and the answering one only where the mail stands.
//
// A page of mail or of stored messages goes out only while all the connections on which it was judged still stand,
// and only while the service knows that the answering one ends when its sign-in says. So no page outlives the login
// that asked for it.
//
// By read a session looks through the log for stored messages. A stop ends a search at once, and its session asks
// again.
//
// An agent may follow every topic, and a program what its record gives it. The records are a file, which the service
// reads again while it runs. While it cannot use the file, a program can take no new topic, and keeps what it has.
//
// Each call and each heartbeat with mail first asks whether the service may serve on the build of the NATS
// servers. All who ask at a time wait for one question, since the gate takes one after the other and the wait
// for a turn heeds no context. A call whose time is over asks nothing: the answer would look like a build
// that cannot be read.
//
// The presence of a sign-in takes no place of the heartbeats, so that many sign-ins keep none of them waiting. Nor do
// they keep the end or the change of a list waiting: those have places of their own, and a call of list is read before it
// waits for one. The tries of one end that come together are one piece of work.
package catchup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/duties"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/oldmail"
	"github.com/sjawhar/envoy/internal/catchup/search"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/catchup/topics"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/programrecords"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsversion"
)

// StopLimit is how long a stop lasts at most. It is for the calls that the service has taken.
const StopLimit = 10 * time.Second

const sayEvery = time.Minute

const (
	storeTimeout = 3 * time.Second
	askLimit     = 500 * time.Millisecond

	requestsAtOnce = 1 << 15
	pendingBytes   = 64 << 20
)

// Service is one replica of the read service. New makes it and Run runs it, once.
type Service struct {
	settings Values
	logger   *slog.Logger
	clock    clock.Clock
	registry *metrics.Registry
	series   series
	token    natscred.TokenReader

	refused       chan error
	refusedAnswer sync.Once
	running       context.Context
	halt          context.CancelFunc
	attendance    attendance
	beside        sync.WaitGroup

	inside        chan struct{}
	places        chan struct{}
	requestPlaces *stores.Places
	wave          chan struct{}

	newGate    func(connections ...func() *nats.Conn) *bus.HubGate
	askEnd     func(l *login) (left time.Duration, err error)
	calls      sessionCalls
	served     []servedCall
	signIns    *pool
	changes    *pool
	ends       singleflight.Group
	searcher   *search.Searcher
	mailPlaces chan struct{}
	owed       *owed
	handedOn   chan struct{}
	keeper     *lists.Keeper
	private    *topics.Private
	records    *programrecords.Source
	mayFollow  func(session string) (patterns []string, unread error)
	listClock  clock.Clock
	wanted     *duties.Wanted
	old        *oldmail.Reader
	keepDuty   func(ctx context.Context, settings duties.Settings, name string, work duties.Work)

	mu               sync.Mutex
	first            *logins
	logins           *logins
	apartUntil       time.Time
	status           string
	why              string
	failure          failure
	presenceStoredAt time.Time
	recordedAt       time.Time
	recordsSince     time.Time
	waiting          string
	refusal          string
	said             map[string]said
	recordRead       bool
}

type said struct {
	at      time.Time
	leftOut int
}

type failure struct {
	at  time.Time
	err error
}

// New is a replica that Run has not started.
func New(settings Values, logger *slog.Logger, c clock.Clock) *Service {
	s := &Service{
		settings:      settings,
		logger:        logger,
		clock:         c,
		listClock:     c,
		registry:      metrics.New(),
		token:         natscred.ServiceFile(settings.TokenFile, tokenFileSetting),
		refused:       make(chan error, 1),
		inside:        make(chan struct{}, requestsAtOnce),
		places:        make(chan struct{}, writesAtOnce),
		requestPlaces: stores.NewPlaces(),
		mailPlaces:    make(chan struct{}, mailPartsAtOnce),
		signIns:       newSignIns(signInsAtOnce, requestsAtOnce, pendingBytes),
		changes:       newChanges(changesAtOnce, requestsAtOnce/4, pendingBytes/4),
		owed:          newOwed(),
		handedOn:      make(chan struct{}, handedOnAtOnce),
		wanted:        duties.NewWanted(c),
		keepDuty:      duties.Keep,
		askEnd:        askEnd,
		said:          map[string]said{},
		status:        listenerwire.HealthStarting,
		why:           "the store has not answered yet",
	}
	s.mayFollow = s.recorded
	s.running, s.halt = context.WithCancel(context.Background())
	s.searcher = search.New(logger, c)
	s.series = newSeries(s)
	s.served = s.servedCalls()
	s.newGate = func(connections ...func() *nats.Conn) *bus.HubGate {
		return bus.NewHubGate(natsversion.ServiceCatchUp, connections...)
	}
	s.keeper = lists.NewKeeper(lists.Settings{
		Clock: c, Found: s.found, Wanted: s.wanted.Ask,
		Done: func(d lists.Did) { s.series.lists.Inc(string(d)) },
	})
	s.private = topics.NewPrivate(logger)
	s.old = oldmail.New(oldmail.Settings{Clock: c, Logger: logger, Places: s.requestPlaces, Bytes: settings.OldMailBytes, Silent: s.oldMailSilent})
	s.calls = calls.New(calls.Settings{
		Clock: c, Places: s.requestPlaces, Keeper: s.keeper, Private: s.private, Found: s.found,
		Renames: settings.RepositoryRenames, SourceCheck: settings.SourceCheck, MayFollow: func(session string) ([]string, error) { return s.mayFollow(session) },
		Walker: &chains.Walker{Clock: c, Old: s.old, Timed: func(d time.Duration) { s.series.texts.Observe(d.Seconds(), native.SessionCallVerbMail) }},
		Copies: func(what calls.Fate, n int) { s.series.copies.Add(int64(n), string(what)) },
		Seen:   s.seenOf, Heard: s.heardOf, OldSilent: s.old.ConsumerSilent,
	})
	return s
}

// Run signs the logins in, answers heartbeats until ctx ends, and then stops within StopLimit. It
// returns an error where the server refuses a login its subscription, since the replica can then take no
// heartbeat, and where the stop did not end in time. It subscribes to the calls before the heartbeats, so
// that a refusal of the heartbeats is the connection's last error, by which this is told.
func (s *Service) Run(ctx context.Context) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan error, 1)
	go func() { ended <- s.work(ctx) }()
	var refused error
	select {
	case err := <-ended:
		return err
	case refused = <-s.refused:
	case <-ctx.Done():
	}
	s.halt()
	stop()
	select {
	case err := <-ended:
		return errors.Join(refused, err)
	case <-time.After(StopLimit):
		return errors.Join(refused, fmt.Errorf("the stop did not end within %s, so a heartbeat may be without an answer", StopLimit))
	}
}

func (s *Service) work(ctx context.Context) error {
	if err := s.openRecords(); err != nil {
		return err
	}
	p, err := unlessEnded(ctx, func() (*logins, error) { return s.newLogins(ctx) }, (*logins).close)
	if err == nil {
		err = s.goOnWith(ctx, p)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	var kept sync.WaitGroup
	kept.Go(func() { s.keepRecord(ctx) })
	kept.Go(func() { s.keepNoting(ctx) })
	kept.Go(func() { s.renewLogins(ctx) })
	kept.Go(func() { s.keepDuties(ctx) })
	if s.records != nil {
		kept.Go(func() { s.records.Run(ctx) })
	}
	kept.Wait()
	err = s.leave(ctx, s.standing(), StopLimit)
	s.beside.Wait()
	return err
}

func (s *Service) answerRefused(err error) {
	s.series.answersRefused.Inc()
	s.refusedAnswer.Do(func() {
		s.logger.Error("the NATS server refuses the answers of catch-up, so no session hears whether its presence stands", "error", err)
	})
}

func (l *login) trouble(ctx context.Context) string {
	answer := l.asked.DoChan("", func() (any, error) {
		if l.IsConnected() {
			return "", nil
		}
		if err := l.LastError(); err != nil {
			return fmt.Sprintf("%s has no connection to NATS: %s", l.name, natsconn.ConnectionClass(err)), nil
		}
		return l.name + " has no connection to NATS", nil
	})
	select {
	case found := <-answer:
		return found.Val.(string)
	case <-ctx.Done():
		return l.name + " waits for a NATS server that does not answer"
	}
}

func refusesSubscription(err error) bool {
	_, refused := bus.RefusedSubscriptionSubject(err)
	return refused
}

func (s *Service) report(status, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.why = status, why
}

func (s *Service) health() listenerwire.Health {
	if s.running.Err() != nil {
		return listenerwire.Health{Status: listenerwire.HealthDegraded, Error: "stopping"}
	}
	s.mu.Lock()
	health, p := listenerwire.Health{Status: s.status, Error: s.why}, s.logins
	if p == nil {
		p = s.first
	}
	s.mu.Unlock()
	if p == nil || health.Status == listenerwire.HealthDegraded {
		return health
	}
	ctx, cancel := context.WithTimeout(context.Background(), askLimit)
	defer cancel()
	for _, l := range p.all() {
		trouble := l.trouble(ctx)
		if trouble == "" {
			continue
		}
		if health.Status == listenerwire.HealthHealthy {
			health.Status = listenerwire.HealthDegraded
		}
		health.Error = trouble
		return health
	}
	if health.Status != listenerwire.HealthHealthy {
		return health
	}
	if err := s.refusesMail(ctx, p); err != nil {
		return listenerwire.Health{Status: listenerwire.HealthDegraded, Error: err.Error()}
	}
	return health
}

func (s *Service) refusesMail(ctx context.Context, p *logins) error {
	if err := p.serving(ctx); err != nil {
		return err
	}
	store, err := stores.New(p.conns(), s.requestPlaces, stores.Readiness, new(bus.LeaderAsks))
	if err != nil {
		return err
	}
	if _, _, err := store.ReadDuty(ctx, dutyRenewal); errors.Is(err, stores.ErrRecordsSettings) {
		return err
	}
	return nil
}

// Handler serves /healthz, /readyz and /metrics. A replica that takes heartbeats but may give out no mail is
// not ready. A store of the mail that cannot be read is no such reason, since that ends by itself.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", s.registry.Handler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { writeHealth(w, http.StatusOK, s.health()) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		health, status := s.health(), http.StatusOK
		if health.Status != listenerwire.HealthHealthy {
			status = http.StatusServiceUnavailable
		}
		writeHealth(w, status, health)
	})
	return mux
}
