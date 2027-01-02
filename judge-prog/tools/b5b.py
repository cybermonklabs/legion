import sys,shutil,os; sys.path.insert(0,'/legion/scratch/tmp/impl/judge-prog/tools')
from b5lib import *
E='packages/envoy/internal/envoylogin/'
T=b+'p7/t6/'+E
put(E+'settings.go',open(T+'settings.go').read()); put(E+'settings_test.go',open(T+'settings_test.go').read())
sub(E+'settings.go',('''// Settings are what the program is started with. A judge uses neither ExchangeTokenFile nor CipherPublicURL.
''','''// Settings are what the program is started with. Answers is the mode answer, and else the program judges. A judge uses
// neither ExchangeTokenFile nor CipherPublicURL.
'''))
put(E+'fault.go','''package envoylogin

import (
	"errors"

	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// fault is whose fault the failure of a look is, as far as the program can tell.
type fault int

const (
	// ownFault is one of this copy, or of its settings.
	ownFault fault = iota
	// brokersFault is an answer of the broker that it cannot say now.
	brokersFault
	// noAnswer is a broker that gives no answer in time. A copy that is slow in asking looks the same to itself.
	noAnswer
)

func faultOf(err error) fault {
	var question *ciphertoken.BrokerRefusal
	var refused *cipherclient.RefusedError
	var unavailable *cipherclient.UnavailableError
	status := 0
	switch {
	case errors.As(err, &question):
		status = question.Status
	case errors.As(err, &refused):
		status = refused.Status
	case errors.As(err, &unavailable):
		status = unavailable.Status
	case errors.Is(err, errBrokerNamesNone):
		return brokersFault
	case errors.Is(err, ciphertoken.ErrNoAnswer), cipherclient.Unanswered(err):
		return noAnswer
	}
	if httpoutage.Is(status) {
		return brokersFault
	}
	return ownFault
}
''')
sub(E+'looks.go',
('''const (
	lookLimit = 5 * time.Second
	// noToken''','''const (
	lookLimit = 10 * time.Second
	// noToken'''),
('''// look is one check that has to pass before the program joins the hub's login.
type look struct {
	number int
	check  func(context.Context) error
	passed atomic.Bool
}
''','''// look is one check that has to pass before the program joins the hub's login.
type look struct {
	number int
	check  func(context.Context) error
	passed atomic.Bool
	failed bool
	// lacks is what the look could not see when it last let the program join all the same (incomplete).
	lacks error
}

// incomplete is the result of a look that lets the program join though it did not pass. It counts as failed until it has.
type incomplete struct{ cause error }

func (i *incomplete) Error() string { return i.cause.Error() }

func (i *incomplete) Unwrap() error { return i.cause }

// make checks once. A look that has passed counts as failed from its second failure in a row: a read that takes too long
// once wakes nobody. Its error is why the program stays out.
func (l *look) make(ctx context.Context, clock clock.Clock) error {
	looking, cancel := clock.WithTimeout(ctx, lookLimit)
	defer cancel()
	err := l.check(looking)
	if err == nil || l.failed {
		l.passed.Store(err == nil)
	}
	l.failed, l.lacks = err != nil, nil
	var lacking *incomplete
	if errors.As(err, &lacking) {
		l.lacks = lacking.cause
		return nil
	}
	return err
}
'''),
('''func databaseLook(want string, own func() string, broker *ciphertoken.LoginReader, clock clock.Clock) *look {''','''func databaseLook(want string, own func() string, broker func(context.Context) (string, error)) *look {'''),
('''		asking, cancel := clock.WithTimeout(ctx, lookLimit)
		defer cancel()
		switch _, id, err := broker.Read(asking, noToken); {''','''		switch id, err := broker(ctx); {'''),
('''			cause := look.check(ctx)
			look.passed.Store(cause == nil)
''','''			cause := look.make(ctx, clock)
'''),
('''// databaseLook finds out whether the program, its setting and the broker mean one database.
''','''// databaseLook finds out whether the program, its setting and the broker mean one database. broker asks the broker for its
// id.
'''),
)
s=src(E+'looks.go').replace('	"github.com/sjawhar/envoy/internal/ciphertoken"\n',''); put(E+'looks.go',s)
sub(E+'contacts.go',
('''// read answers whether a copy with this address has passed all its looks before, and whether the broker answered any copy,
// at any address, in the last ten seconds.''','''// read answers whether a copy with this address has passed all its looks before, and whether the broker answered any copy,
// at any address, in the last freshFor.'''),
('''coalesce(bool_or(answered_at > clock_timestamp() - interval '10 seconds'), false) from `+c.table, c.broker)''','''coalesce(bool_or(answered_at > clock_timestamp() - $2::interval), false) from `+c.table, c.broker, freshFor)'''),
('''// contacts is what''','''// freshFor is how long what one copy has written counts for the others as so now.
const freshFor = 10 * time.Second

// contacts is what'''),
('	"fmt"\n','	"fmt"\n	"time"\n'))
sub(E+'look_answers.go',
('''	answersLimit  = 10 * time.Second
''','''	tradeLimit    = 5 * time.Second
'''),
('''context.WithTimeout(ctx, answersLimit)''','''context.WithTimeout(ctx, tradeLimit)'''),
('''	deps.Introspect = introspect
	decision, refused''','''	asked := fmt.Errorf("%w: no time was left to ask about the token", ciphertoken.ErrNoAnswer)
	deps.Introspect = func(ctx context.Context, token string) (answer oauthwire.Introspection, err error) {
		answer, err = introspect(ctx, token)
		asked = err
		return answer, err
	}
	decision, refused'''),
('''	case refused != nil:
		return fmt.Errorf("%s refuses itself: %w", askedAsItself, errors.Join(refused, refused.Cause))
''','''	case refused != nil && refused.Label == natscallout.LabelBudget:
		return fmt.Errorf("%s refuses itself: %w", askedAsItself, errors.Join(refused, asked))
	case refused != nil:
		return fmt.Errorf("%s refuses itself: %w", askedAsItself, errors.Join(refused, refused.Cause))
'''),
('''	"github.com/sjawhar/envoy/internal/cipherclient"
''','''	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
'''))
sub(E+'health.go',
('import (\n','import (\n	"context"\n'),
('''var errStarting = errors.New("the program is starting")

// health is why the program is not ready: what its start waits for, or why the judge sees no sign-in.
type health struct {
	sets  *natslogin.Sets
	waits atomic.Pointer[error]
}

func newHealth(sets *natslogin.Sets) *health {
	h := &health{sets: sets}
''','''var (
	errStarting  = errors.New("the program is starting")
	errStopping  = errors.New("the program is stopping")
	errOnlyItOut = errors.New("the hub gives this copy no answer, and another copy stands in the hub's login: check this copy's BROKER_NATS_URLS")
)

// health is why the program is not ready: what its start waits for, why the judge sees no sign-in, or why today's servers
// have not taken a copy that answers. Such a copy stays ready once it was.
type health struct {
	sets  *natslogin.Sets
	waits atomic.Pointer[error]
	// others is whether another copy stands in the login of today's servers. It is nil for a judge.
	others func(context.Context) (bool, error)
	ready  atomic.Bool
}

func newHealth(sets *natslogin.Sets, others func(context.Context) (bool, error)) *health {
	h := &health{sets: sets, others: others}
'''),
('''func (h *health) ready() error {
	if err := *h.waits.Load(); err != nil {
		return err
	}
	return h.sets.JudgeReady()
}
''','''func (h *health) check(ctx context.Context) error {
	switch err := *h.waits.Load(); {
	case err != nil:
		return err
	case h.others == nil:
		return h.sets.JudgeReady()
	case h.ready.Load():
		return nil
	}
	if err := h.sets.LoginReady(); err != nil {
		return err
	}
	if h.sets.Holds() {
		return natscallout.ErrLoginRefused
	}
	if !h.sets.Stood() {
		switch others, err := h.others(ctx); {
		case err != nil:
			return fmt.Errorf("the hub gives this copy no answer, and whether another copy stands in the hub's login cannot be read: %w", err)
		case others:
			return errOnlyItOut
		}
	}
	h.ready.Store(true)
	return nil
}
'''),
('''func(w http.ResponseWriter, _ *http.Request) {
		if err := health.ready(); err != nil {''','''func(w http.ResponseWriter, r *http.Request) {
		if err := health.check(r.Context()); err != nil {'''))
put(E+'answering.go','''package envoylogin

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	calloutConnection = "envoy-login-callout"
	cutConnection     = "envoy-login-connection-cut"

	askEvery   = 5 * time.Second
	askLimit   = 3 * time.Second
	writeLimit = 2 * time.Second
	sweepEvery = time.Minute
)

var errSessionNotAsked = errors.New("the broker gave no answer, so the program could not ask itself as the session " + lookSession)

// answering is a copy of the program that answers the hub beside the broker and its other copies.
type answering struct {
	databaseID string
	login      *natslogin.Login
	sets       *natslogin.Sets
	health     *health
	reader     *ciphertoken.LoginReader
	contacts   contacts
	clock      clock.Clock
	log        *slog.Logger

	// database is look 2 and session look 1, which needs the answers once the keys of the platforms are read.
	keys, database, session *look
	deps                    natscallout.Deps
	answers                 *answers

	reached     atomic.Bool
	lastContact atomic.Int64
}

func newAnswering(settings Settings, login *natslogin.Login, sets *natslogin.Sets, reader *ciphertoken.LoginReader, registry *metrics.Registry, clock clock.Clock, log *slog.Logger) *answering {
	a := &answering{
		databaseID: settings.DatabaseID, login: login, sets: sets, reader: reader, clock: clock, log: log,
		contacts: contacts{pool: login.Database.Pool, table: login.Database.Table("login_contacts"), broker: settings.CipherURL},
		keys:     keysLook(settings.HubKeys, settings.Login.NATS),
	}
	a.health = newHealth(sets, func(ctx context.Context) (bool, error) { return a.fresh(ctx, ends.NoteProgramAtHub) })
	look := databaseLook(settings.DatabaseID, login.Database.KnownID, a.askDatabase).check
	a.database = &look{number: 2, check: func(ctx context.Context) error {
		a.reached.Store(false)
		return a.forgive(ctx, look(ctx), a.answeredAnother)
	}}
	a.session = &look{number: 1, check: a.askItself}
	registry.NewGaugeSetFunc("envoy_login_cipher_last_contact_timestamp_seconds",
		"When the broker last answered this copy's question about the login, which an answering copy asks every five seconds; 0 until it has.",
		func() []metrics.GaugeSample { return []metrics.GaugeSample{{Value: a.lastContact.Load()}} })
	return a
}
''')
