import sys; sys.path.insert(0,'/legion/scratch/tmp/impl/judge-prog/tools')
from b5lib import *
E='packages/envoy/internal/envoylogin/'
put(E+'contacts.go','''package envoylogin

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// freshFor is how long what one copy has written counts as so now for the others.
const freshFor = 10 * time.Second

// contacts is what the copies of the program tell each other about the address at which each asks the broker. Its times
// are those of the login's database, since the clocks of two copies can be minutes apart.
type contacts struct {
	pool   *pgxpool.Pool
	table  string
	broker string
}

// answered stores that the broker answered this copy now.
func (c contacts) answered(ctx context.Context) error {
	if _, err := c.pool.Exec(ctx, `insert into `+c.table+` (broker_url, answered_at) values ($1, clock_timestamp())
		on conflict (broker_url) do update set answered_at = excluded.answered_at`, c.broker); err != nil {
		return fmt.Errorf("store that the broker answered: %w", err)
	}
	return nil
}

// passed stores that a copy with this address has passed all its looks with the broker's part in them.
func (c contacts) passed(ctx context.Context) error {
	if _, err := c.pool.Exec(ctx, `update `+c.table+` set passed_at = clock_timestamp() where broker_url = $1 and passed_at is null`, c.broker); err != nil {
		return fmt.Errorf("store that the looks passed with this address of the broker: %w", err)
	}
	return nil
}

// known is whether a copy with this address has passed all its looks before.
func (c contacts) known(ctx context.Context) (known bool, err error) {
	if err := c.pool.QueryRow(ctx, `select exists (select from `+c.table+` where broker_url = $1 and passed_at is not null)`, c.broker).Scan(&known); err != nil {
		return false, fmt.Errorf("read whether the looks passed before with this address of the broker: %w", err)
	}
	return known, nil
}

// answersAny is whether the broker answered any copy, at any address, in the last freshFor.
func (c contacts) answersAny(ctx context.Context) (answers bool, err error) {
	if err := c.pool.QueryRow(ctx, `select exists (select from `+c.table+` where answered_at > clock_timestamp() - $1::interval)`, freshFor).Scan(&answers); err != nil {
		return false, fmt.Errorf("read when the broker last answered: %w", err)
	}
	return answers, nil
}
''')
sub(E+'contacts_test.go',('''		gotKnown, gotAnswering, err := of.read(t.Context())
		require.NoError(t, err)
''','''		gotKnown, err := of.known(t.Context())
		require.NoError(t, err)
		gotAnswering, err := of.answersAny(t.Context())
		require.NoError(t, err)
'''))
put(E+'answering.go','''package envoylogin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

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

// answering is a copy of the program that answers the hub, beside the broker and its other copies.
type answering struct {
	settings Settings
	login    *natslogin.Login
	sets     *natslogin.Sets
	health   *health
	broker   *ciphertoken.LoginReader
	contacts contacts
	clock    clock.Clock
	log      *slog.Logger

	keys, database, session *look

	deps    natscallout.Deps
	answers *answers

	// reached is whether the broker answered the last question about its database.
	reached     atomic.Bool
	lastContact atomic.Int64
}

func newAnswering(settings Settings, login *natslogin.Login, sets *natslogin.Sets, health *health, broker *ciphertoken.LoginReader, registry *metrics.Registry, clock clock.Clock, log *slog.Logger) *answering {
	a := &answering{
		settings: settings, login: login, sets: sets, health: health, broker: broker, clock: clock, log: log,
		contacts: contacts{pool: login.Database.Pool, table: pgx.Identifier{login.Database.Schema, "login_contacts"}.Sanitize(), broker: settings.CipherURL},
		keys:     keysLook(settings.HubKeys, settings.Login.NATS),
	}
	right := databaseLook(settings.DatabaseID, login.Database.KnownID, func(ctx context.Context) (string, error) {
		id, _, err := a.ask(ctx)
		return id, err
	}).check
	a.database = &look{number: 2, check: func(ctx context.Context) error {
		a.reached.Store(false)
		return a.forgive(ctx, right(ctx), a.contacts.answersAny)
	}}
	a.session = &look{number: 1, check: a.askItself}
	watchLooks(registry, a.looks())
	registry.NewGaugeFunc("envoy_login_cipher_last_contact_timestamp_seconds",
		"When the broker last answered this copy's question about the login's database, which a copy that answers asks every five seconds; 0 until it has.", a.lastContact.Load)
	return a
}

// looks are the looks in their order. The keys need no network. The session of look 1 is asked about only where the
// broker has answered look 2, since its program waits for a broker that is away.
func (a *answering) looks() []*look { return []*look{a.keys, a.database, a.session} }

// decideBy says what the program decides by, and how look 1 gets a token of its own session.
func (a *answering) decideBy(deps natscallout.Deps, trade func(context.Context) (signIn, error)) {
	a.deps, a.answers = deps, newAnswers(a.settings.Login.NATS, a.login.Paths, deps, trade)
}

// ask asks the broker for the id of its database, and tells the other copies that it answered. inTime is whether it did so
// in the time that a sign-in has.
func (a *answering) ask(ctx context.Context) (id string, inTime bool, err error) {
	asking, cancel := a.clock.WithTimeout(ctx, askLimit)
	defer cancel()
	asked := a.clock.Now()
	_, id, err = a.broker.Read(asking, noToken)
	a.reached.Store(err == nil)
	if err != nil {
		return "", false, err
	}
	answered := a.clock.Now()
	a.lastContact.Store(answered.Unix())
	return id, answered.Sub(asked) <= natscallout.DecideBudget, a.write(ctx, a.contacts.answered)
}

func (a *answering) write(ctx context.Context, write func(context.Context) error) error {
	writing, cancel := a.clock.WithTimeout(ctx, writeLimit)
	defer cancel()
	return write(writing)
}

// askItself is look 1.
func (a *answering) askItself(ctx context.Context) error {
	if err := a.answers.asService(ctx); err != nil {
		return err
	}
	if !a.reached.Load() {
		return &incomplete{errSessionNotAsked}
	}
	err := a.answers.asSession(ctx)
	if errors.Is(err, errPathNotTold) {
		return &incomplete{err}
	}
	return a.forgive(ctx, err, func(ctx context.Context) (bool, error) { return fresh(ctx, a.login.Notes(), ends.NoteInTime) })
}

// forgive lets this copy join in spite of a fault of the broker's, where a copy that has the same address of the broker
// passed every look before. A broker that gives no answer can also be a fault of this copy: then it joins only while
// another, of which others tells, gets none either.
func (a *answering) forgive(ctx context.Context, err error, others func(context.Context) (bool, error)) error {
	whose := faultOf(err)
	if err == nil || whose == ownFault {
		return err
	}
	known, unread := a.contacts.known(ctx)
	answered := false
	if unread == nil && known && whose == noAnswer {
		answered, unread = others(ctx)
	}
	if unread != nil {
		return errors.Join(err, unread)
	}
	if !known || answered {
		return err
	}
	return &incomplete{err}
}

// fresh is whether a copy has written note in the last freshFor.
func fresh(ctx context.Context, notes ends.Store, note string) (bool, error) {
	at, since, err := notes.LastLook(ctx, note)
	return err == nil && !at.IsZero() && since < freshFor, err
}

// run joins the hub's login once the looks let it, and answers until ctx ends. Then it leaves the login before anything that
// an answer needs goes away.
func (a *answering) run(ctx context.Context, failed func(error)) error {
	if err := pass(ctx, a.looks(), a.health, a.clock, a.log); err != nil {
		return err
	}
	a.tellPassed(ctx)
	working, stop := context.WithCancel(context.WithoutCancel(ctx))
	var work sync.WaitGroup
	defer func() {
		a.health.waitFor(errStopping)
		a.sets.Close()
		stop()
		work.Wait()
	}()
	joined := make(chan struct{})
	if a.settings.Login.NATS.ServerNames != nil {
		cut, err := natslogin.NewCut(natslogin.CutOptions{Login: a.login, Name: cutConnection})
		if err != nil {
			return err
		}
		work.Go(func() {
			select {
			case <-joined:
				cut.Run(working)
			case <-working.Done():
			}
		})
	}
	if err := a.sets.Start(ctx, a.login, a.deps, func() { close(joined) }, failed); err != nil {
		return err
	}
	work.Go(func() { a.login.Paths.Sweep(working, sweepEvery) })
	work.Go(func() { a.login.KeepNotes(working, a.notes) })
	work.Go(func() { a.keepAsking(working) })
	work.Go(func() { a.lookUntilTold(working) })
	<-ctx.Done()
	return nil
}

// tellPassed says by what the looks let the program join. look 2 counts as failed until the broker has answered, also
// where only the session of look 1 had no answer of it.
func (a *answering) tellPassed(ctx context.Context) {
	alone := false
	for _, look := range []*look{a.database, a.session} {
		switch {
		case look.lacks == nil:
		case errors.Is(look.lacks, errPathNotTold):
			a.log.Warn("envoy-login: the program joins the hub's login, and asks the broker until its token names a mail path", "error", look.lacks)
		default:
			alone = true
			a.database.passed.Store(false)
			a.log.Warn("envoy-login: the program joins the hub's login without the broker: a copy with the same address of it has passed every look before", "look", look.number, "error", look.lacks)
		}
	}
	if alone {
		return
	}
	if err := a.write(ctx, a.contacts.passed); err != nil {
		a.log.Warn("envoy-login: the next copy cannot join while the broker is away", "error", err)
	}
}

// notes are what holds of this copy now.
func (a *answering) notes() []string {
	holding := []string{ends.NoteProgram}
	today, native := a.sets.Stands()
	if today {
		holding = append(holding, ends.NoteProgramAtHub)
	}
	if native {
		holding = append(holding, ends.NoteProgramAtNewHub)
	}
	return holding
}

// keepAsking asks the broker every askEvery until ctx ends, for the other copies and for who watches this one. Whatever the
// answer, this copy goes on answering: its own database is the one that its settings name.
func (a *answering) keepAsking(ctx context.Context) {
	said := ""
	for {
		next := a.clock.Now().Add(askEvery)
		why := ""
		if err := a.askAgain(ctx); err != nil {
			why = err.Error()
		}
		switch {
		case ctx.Err() != nil:
			return
		case why != "" && why != said:
			a.log.Error("envoy-login: the broker does not name the login's database, and the program goes on answering", "error", why)
		case why == "" && said != "":
			a.log.Info("envoy-login: the broker names the login's database again")
		}
		said = why
		if a.clock.Sleep(ctx, next.Sub(a.clock.Now())) != nil {
			return
		}
	}
}

func (a *answering) askAgain(ctx context.Context) error {
	id, inTime, err := a.ask(ctx)
	if err != nil {
		return err
	}
	if inTime {
		if err := a.write(ctx, func(ctx context.Context) error { return a.login.Notes().Looked(ctx, ends.NoteInTime) }); err != nil {
			return err
		}
	}
	switch id {
	case a.settings.DatabaseID:
		if inTime {
			a.database.passed.Store(true)
		}
		return nil
	case "":
		return errBrokerNamesNone
	}
	a.database.passed.Store(false)
	return fmt.Errorf("%w: it has %s", errBrokersOtherDatabase, id)
}

// lookUntilTold makes look 1 again until a token of the broker's has named a path. Where none ever does, no session gets in,
// though each copy answers.
func (a *answering) lookUntilTold(ctx context.Context) {
	said := ""
	for a.session.failed {
		if a.clock.Sleep(ctx, retryEvery) != nil {
			return
		}
		why := ""
		if err := errors.Join(a.session.make(ctx, a.clock), a.session.lacks); err != nil {
			why = err.Error()
		}
		if why != "" && why != said && ctx.Err() == nil {
			a.log.Error("envoy-login: a look still fails, and the program goes on answering", "look", a.session.number, "error", why)
		}
		said = why
	}
}
''')
sub(E+'program.go',
('''const (
	programName = "envoy-login"
	retryEvery  = 10 * time.Second
)
''','''const programName = "envoy-login"

// retryBuild is another retryEvery, which a build for tests sets.
var retryBuild string

var retryEvery = parseRetry(retryBuild)

func parseRetry(value string) time.Duration {
	if value == "" {
		return 10 * time.Second
	}
	every, err := time.ParseDuration(value)
	if err != nil || every <= 0 {
		panic(fmt.Sprintf("envoylogin: retryBuild %q is not a positive duration", value))
	}
	return every
}
'''),
('''	clk, registry, sets := clock.Real(), metrics.New(), &natslogin.Sets{}
	health := newHealth(sets)
''','''	clk, registry, sets := clock.Real(), metrics.New(), &natslogin.Sets{}
	var login *natslogin.Login
	open, health := natslogin.OpenToJudge, newHealth(sets, nil)
	if settings.Answers {
		open = natslogin.OpenToAnswer
		health.others = func(ctx context.Context) (bool, error) { return fresh(ctx, login.Notes(), ends.NoteProgramAtHub) }
	}
'''),
('''	login, err := natslogin.OpenToJudge(ctx, loginOptions(settings, registry, log))
''','''	login, err = open(ctx, loginOptions(settings, registry, log))
'''),
('''	defer login.Close()
	defer sets.Close()
''','''	defer login.Close()
'''),
('''	looks := []*look{databaseLook(settings.DatabaseID, login.Database.KnownID, broker, clk), keysLook(settings.HubKeys, settings.Login.NATS)}
	watchLooks(registry, looks)

''','''	decides := runJudge(settings, login, sets, health, broker, registry, clk, log)
	if settings.Answers {
		decides = runAnswering(settings, newAnswering(settings, login, sets, health, broker, registry, clk, log))
	}

'''),
('''	if err := pass(ctx, looks, health, clk, log); err != nil {
		return err
	}
	if err := sets.Start(ctx, login, login.Deps(identities, introspect(broker, login.Metrics)), func() {}, failed); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}
''','''	return decides(ctx, login.Deps(identities, introspect(broker, login.Metrics)), failed)
}

func runJudge(settings Settings, login *natslogin.Login, sets *natslogin.Sets, health *health, broker *ciphertoken.LoginReader, registry *metrics.Registry, clock clock.Clock, log *slog.Logger) func(context.Context, natscallout.Deps, func(error)) error {
	looks := []*look{keysLook(settings.HubKeys, settings.Login.NATS), databaseLook(settings.DatabaseID, login.Database.KnownID, func(ctx context.Context) (string, error) {
		_, id, err := broker.Read(ctx, noToken)
		return id, err
	})}
	watchLooks(registry, looks)
	return func(ctx context.Context, deps natscallout.Deps, failed func(error)) error {
		defer sets.Close()
		if err := pass(ctx, looks, health, clock, log); err != nil {
			return err
		}
		if err := sets.Start(ctx, login, deps, func() {}, failed); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	}
}
'''))
