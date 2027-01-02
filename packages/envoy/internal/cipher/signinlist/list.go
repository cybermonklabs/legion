package signinlist

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/signinends"
)

const (
	// readEvery paces the requests where the service answers at once, as it does while it is at fault.
	readEvery = time.Second

	// longestWait is the most that the service can have the list wait, since an end has ten seconds until the
	// connections of its record are cut.
	longestWait = 5 * time.Second

	// voidedInARow is how many recoveries in a row are void before the log tells of it.
	voidedInARow = 3

	storeLimit           = 10 * time.Second
	poolSize             = 3
	connectionsOfTheList = 1

	// maxSource leaves room for a history and an entry of signinends.MaxPlaceID each in an index of PostgreSQL.
	maxSource = 512

	unknownKindMessage = "broker: the sign-in service has ended records of a kind that this release does not know, so their NATS connections stay, and ten minutes after the last confirmation no session gets in until a release that knows the kind runs"
	brokenMessage      = "broker: the sign-in service's list of ends does not go on from where it was applied, so no session gets in until the whole list is read and confirmed"
	doubtedMessage     = "broker: the sign-in service's list of ends has gone back, contradicts itself or has begun another history, so no session gets in and new ends can stay without effect until somebody has looked at the service and runs envoy-broker " + ClearDoubtCommand
)

const voidedMessage = "broker: each time that this broker read the sign-in service's whole list of ends, the stored state of the list had moved meanwhile or the database's clock had gone back, so this broker has not ended the stop of the list"

// CountsMessage is what the log says each time the list begins to count.
const CountsMessage = "broker: the sign-in service has confirmed its list of ends, so sessions get in by it"

// UnreadMessage is what the log says each time the list begins to be out of reach.
const UnreadMessage = "broker: the sign-in service's list of ends cannot be read or applied, so what it ends stays connected, and ten minutes after the last confirmation no session gets in"

// ClearDoubtCommand is the command of the broker's binary that calls ClearDoubt.
const ClearDoubtCommand = "clear-signin-doubt"

// Settings are what the list needs of the program that signs people in by it.
type Settings struct {
	// Client asks the service for its list. Only List.Run uses it.
	Client signinends.Client
	// Source is the name that the service signs its list with, and empty where the program reads no list.
	Source string
	// Database holds the tables of the login.
	Database *logindb.Database
	Registry *metrics.Registry
}

// List is the sign-in service's list of ends as one program reads and applies it.
type List struct {
	// Standing answers what the list says of a sign-in, as Store.StandingTogether does.
	Standing func(context.Context, []Record) (Standing, error)

	store   Store
	reader  signinends.Reader
	begun   func(context.Context) error
	clock   clock.Clock
	metrics *listMetrics

	cut     signinends.Position
	counts  bool
	unknown int
	broken  string
	failed  bool

	// last is where the last read began, and recovering says that the list did not count there.
	last       signinends.Start
	recovering bool
	voided     int
}

// Open opens the list with a pool of its own for the sign-ins, and asks neither the database nor the service
// anything yet. Call it before logindb.Database.PreparePools, which prepares only the pools that are open. It
// answers nil where settings name no source.
func Open(settings Settings) (*List, error) {
	if settings.Source == "" {
		return nil, nil
	}
	if len(settings.Source) > maxSource {
		return nil, fmt.Errorf("signinlist: the name of the source has %d bytes, and the most is %d", len(settings.Source), maxSource)
	}
	store := Store{Schema: settings.Database.Schema, Source: settings.Source}
	pool, err := settings.Database.OpenPool("the list of the sign-in service", poolSize, store.PrepareStanding)
	if err != nil {
		return nil, err
	}
	store.Pool = pool
	slog.Info("sign-in service's list of ends", "state", "on", "source", settings.Source)
	return &List{
		Standing: store.StandingTogether(poolSize - connectionsOfTheList),
		store:    store, reader: signinends.Reader{Client: settings.Client}, clock: clock.Real(), metrics: newListMetrics(settings.Registry),
	}, nil
}

// Close closes the list's pool. It does nothing to the nil that Open answers.
func (l *List) Close() {
	if l != nil {
		l.store.Pool.Close()
	}
}

// Run reads the list and applies it until ctx ends. Its next request tells the service that each end so far is
// applied. So it goes out only once begun has returned, which waits until the connections of the ends in the
// database have begun to close, also for the ends that another copy has stored.
func (l *List) Run(ctx context.Context, begun func(context.Context) error) {
	l.begun = begun
	for {
		began := l.clock.Now()
		wait, err := l.read(ctx)
		if ctx.Err() != nil {
			return
		}
		l.log(err)
		if l.clock.Sleep(ctx, pause(wait, l.clock.Now().Sub(began))) != nil {
			return
		}
	}
}

// pause is the time until the next request, where the service asks for wait and the last one took took.
func pause(wait, took time.Duration) time.Duration {
	return max(min(wait, longestWait), readEvery-took)
}

func (l *List) read(ctx context.Context) (time.Duration, error) {
	start, err := l.start(ctx)
	for err == nil && start.Position != l.cut {
		if err := l.begun(ctx); err != nil {
			return 0, err
		}
		l.cut, l.broken = start.Position, ""
		start, err = l.start(ctx)
	}
	if err != nil {
		return 0, err
	}
	if start.Position == l.last.Position && forgotten(l.last.Seen, start.Seen) {
		l.broken = ""
	}
	l.last, l.recovering = start, start.Broken || start.Position == signinends.Position{}
	wait, err := l.reader.Read(ctx, start, l.apply)
	if err != nil {
		if now, failed := l.start(ctx); failed == nil && now.Position != start.Position {
			return wait, ErrSuperseded
		}
	}
	return wait, err
}

// forgotten says that the positions of before are gone, as after a ClearDoubt, which deletes all of them. So it looks
// for one alone, since a long stop can store very many.
func forgotten(before, now []signinends.Position) bool {
	return len(before) > 0 && !slices.Contains(now, before[0])
}

func (l *List) start(ctx context.Context) (signinends.Start, error) {
	ctx, cancel := l.clock.WithTimeout(ctx, storeLimit)
	defer cancel()
	start, confirmed, err := l.store.Start(ctx)
	if !confirmed.IsZero() {
		l.metrics.confirmed.Store(confirmed.Unix())
	}
	return start, err
}

func (l *List) apply(ctx context.Context, reply signinends.Reply) error {
	storing, cancel := l.clock.WithTimeout(ctx, storeLimit)
	err := l.store.Apply(storing, reply)
	cancel()
	if err != nil {
		return err
	}
	l.tell(reply)
	if len(reply.Ends) > 0 {
		if err := l.begun(ctx); err != nil {
			return err
		}
	}
	if reply.Step == signinends.Current || reply.Step == signinends.CaughtUp {
		l.cut = reply.Position
	}
	return nil
}

func (l *List) tell(reply signinends.Reply) {
	switch reply.Step {
	case signinends.Current:
		if !l.counts {
			slog.Info(CountsMessage, "history", reply.Position.History, "number", reply.Position.Number)
		}
		l.counts, l.unknown, l.broken = true, 0, ""
	case signinends.Broken, signinends.Doubted:
		l.counts = false
		if reply.Why != l.broken {
			l.metrics.breaks.Inc()
			said := map[signinends.Step]string{signinends.Broken: brokenMessage, signinends.Doubted: doubtedMessage}[reply.Step]
			slog.Error(said, "history", reply.Start.Position.History, "number", reply.Start.Position.Number, "why", reply.Why)
		}
		l.broken = reply.Why
	case signinends.Unknown:
		l.counts = false
		if reply.Unknown > l.unknown {
			l.metrics.unknown.Add(int64(reply.Unknown - l.unknown))
			slog.Error(unknownKindMessage, "ends", reply.Unknown, "why", reply.Why)
		}
		l.unknown = reply.Unknown
	}
}

// log leaves out what tell has logged, and a reply that is void, but not several recoveries in a row. A process that
// finds a stored doubt has logged and counted none.
func (l *List) log(err error) {
	if errors.Is(err, ErrSuperseded) {
		if l.recovering {
			l.voided++
		}
		if l.recovering && l.voided == voidedInARow {
			slog.Warn(voidedMessage)
		}
		return
	}
	l.voided = 0
	var unknown *signinends.UnsupportedKindError
	switch {
	case errors.Is(err, signinends.ErrBroken):
		if l.broken == "" {
			l.metrics.breaks.Inc()
			slog.Error(doubtedMessage, "error", err)
			l.broken = err.Error()
		}
		return
	case errors.As(err, &unknown):
		return
	}
	switch failed := err != nil; {
	case failed && !l.failed:
		slog.Error(UnreadMessage, "error", err)
	case !failed && l.failed:
		slog.Info("broker: the sign-in service's list of ends is read again")
	}
	l.failed = err != nil
}

type listMetrics struct {
	unknown, breaks *metrics.Counter
	confirmed       atomic.Int64
}

func newListMetrics(registry *metrics.Registry) *listMetrics {
	m := &listMetrics{
		unknown: registry.NewCounter("broker_nats_signin_list_unknown_ends_total",
			"Ends on the sign-in service's list of a kind that this release does not know, each counted once by each auth process that was running. Their NATS connections stay."),
		breaks: registry.NewCounter("broker_nats_signin_list_breaks_total",
			"Times that the sign-in service's list did not go on from where it was applied, had gone back, contradicted itself or begun another history, each reason in a row counted once. The log says why, and when sessions get in again."),
	}
	m.unknown.Declare()
	m.breaks.Declare()
	registry.NewGaugeFunc("broker_nats_signin_list_confirmed_timestamp_seconds",
		"When the last request was sent after which the sign-in service confirmed its list of ends and any auth process had applied it, by the login's database, as this process last read it; "+
			"0 until it has read one. Ten minutes after it no session gets in.",
		m.confirmed.Load)
	return m
}
