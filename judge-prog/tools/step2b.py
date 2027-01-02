import sys; sys.path.insert(0,'/legion/scratch/tmp/impl/judge-prog/tools')
from lib import *
C='packages/envoy/internal/cipher/natslogin/'
edit(C+'login.go',
('''	Ends    *pgxpool.Pool
	Metrics *natscallout.Metrics
	options Options
}
''','''	Ends    *pgxpool.Pool
	Metrics *natscallout.Metrics
	options Options
	judges  bool
}
'''),
('''// Open opens the login's database and the pools of a sign-in. It asks the login's own database nothing yet:
// Database.Start does, and it prepares the statements of the pools that are open by then.
func Open(ctx context.Context, options Options) (*Login, error) {
	nats := options.NATS
''','''// Open opens the login of the broker: it makes the login's tables, and it stores and answers what it decides. It asks
// the login's own database nothing yet: Database.Start does, and it prepares the statements of the pools that are open
// by then.
func Open(ctx context.Context, options Options) (*Login, error) { return open(ctx, options, true, false) }

// OpenToAnswer opens the login of a program outside the broker, which stores and answers as the broker does, and waits
// for the broker to make the tables.
func OpenToAnswer(ctx context.Context, options Options) (*Login, error) {
	return open(ctx, options, false, false)
}

// OpenToJudge opens the login of a program that waits for the tables as the one of OpenToAnswer does, answers nobody
// (natscallout.StartJudge) and stores nothing: the database refuses each write over its pools.
func OpenToJudge(ctx context.Context, options Options) (*Login, error) {
	return open(ctx, options, false, true)
}

func open(ctx context.Context, options Options, makesTables, judges bool) (*Login, error) {
	nats := options.NATS
'''),
('''	database, err := OpenDatabase(ctx, nats, options.Fallback, measured)
	if err != nil {
		return nil, err
	}
	pathPool := database.Pool
''','''	var pools []store.Option
	prepare := PrepareSignIn
	if judges {
		pools, prepare = []store.Option{readOnly}, prepareJudge
	}
	database, err := openDatabase(ctx, nats, options.Fallback, measured, pools...)
	if err != nil {
		return nil, err
	}
	database.waits = !makesTables
	pathPool := database.Pool
'''),
('nats.PathPoolSize, PrepareSignIn(database.Schema))','nats.PathPoolSize, prepare(database.Schema))'),
('''	login := &Login{Database: database, Metrics: measured, options: options, Paths:''','''	login := &Login{Database: database, Metrics: measured, options: options, judges: judges, Paths:'''),
('''	login.Paths.Store.PoolReadsByKey = pathPool != database.Pool
''','''	login.Paths.Store.PoolReadsByKey, login.Paths.judges = pathPool != database.Pool, judges
'''),
('''// Close closes the pools, and''','''func (l *Login) start(ctx context.Context, settings natscallout.Settings, deps natscallout.Deps) (*natscallout.Service, error) {
	if l.judges {
		return natscallout.StartJudge(ctx, settings, deps)
	}
	return natscallout.Start(ctx, settings, deps)
}

// Close closes the pools, and'''),
)
edit(C+'paths.go',
('''	Install string
	metrics *natscallout.Metrics
}
''','''	Install string
	metrics *natscallout.Metrics
	judges  bool
}
'''),
('''// NewPaths are''','''func prepareJudge(schema string) func(context.Context, *pgx.Conn) error {
	return func(ctx context.Context, conn *pgx.Conn) error {
		if err := (sessionpath.Store{Schema: schema}).PrepareWouldAdmit(ctx, conn); err != nil {
			return err
		}
		return sessionlist.Store{Schema: schema}.PrepareWouldHold(ctx, conn)
	}
}

// NewPaths are'''),
('''// HoldList keeps the list of projects that a session signs in with, and answers its id and the projects that differ.
''','''// HoldList keeps the list of projects that a session signs in with, and answers its id and the projects that differ. A
// judge's keeps nothing.
'''),
('''	reading := p.reading(ctx, natscallout.ReadProjectList)
	id, differs, err := p.Lists.Hold(ctx, session, list, lasts)
''','''	hold := p.Lists.Hold
	if p.judges {
		hold = p.Lists.WouldHold
	}
	reading := p.reading(ctx, natscallout.ReadProjectList)
	id, differs, err := hold(ctx, session, list, lasts)
'''),
('''// AtTheHub decides the path of a sign-in at the hub.
''','''// AtTheHub decides the path of a sign-in at the hub, and stores it where this program is no judge.
'''),
('''	if p.Rules.Offer == sessionpath.Restoring {
		return p.Store.Admit(ctx, p.Rules, login)
	}
	reading := p.reading(ctx, natscallout.ReadPath)
	admission, refused, err := p.Store.Admit(ctx, p.Rules, login)
''','''	admit := p.Store.Admit
	if p.judges {
		admit = p.Store.WouldAdmit
	}
	if p.Rules.Offer == sessionpath.Restoring {
		return admit(ctx, p.Rules, login)
	}
	reading := p.reading(ctx, natscallout.ReadPath)
	admission, refused, err := admit(ctx, p.Rules, login)
'''),
)
edit(C+'sets.go',
('''	service, err := natscallout.Start(ctx, calloutSettings(nats), deps)
	if err != nil {
		return err
	}
''','''	service, err := login.start(ctx, calloutSettings(nats), deps)
	if err != nil {
		return err
	}
'''),
('go s.answerNewServers(ctx, nats, OnNewServers(deps), answering)','go s.answerNewServers(ctx, login, OnNewServers(deps), answering)'),
('''		deps.Log.Info("broker: the NATS auth service is answering", "servers", strings.Join(nats.URLs, ","), "services", len(nats.Services),
			"login_level", level)
		answering()
''','''		login.logJoined(deps.Log, nats.URLs, level)
		answering()
'''),
('''// answerNewServers starts''','''func (l *Login) logJoined(log *slog.Logger, servers []string, level int) {
	if l.judges {
		log.Info("the judge listens in the hub's second queue, and answers nobody", "servers", strings.Join(servers, ","))
		return
	}
	log.Info("broker: the NATS auth service is answering", "servers", strings.Join(servers, ","), "services", len(l.options.NATS.Services), "login_level", level)
}

// answerNewServers starts'''),
('''func (s *Sets) answerNewServers(ctx context.Context, nats config.NATSCallout, deps natscallout.Deps, answering func()) {
	settings := calloutSettings(nats)
''','''func (s *Sets) answerNewServers(ctx context.Context, login *Login, deps natscallout.Deps, answering func()) {
	nats := login.options.NATS
	settings := calloutSettings(nats)
'''),
('''	service, err := natscallout.Start(ctx, settings, deps)
	if err == nil {''','''	service, err := login.start(ctx, settings, deps)
	if err == nil {'''),
('''			deps.Log.Info("broker: the NATS auth service is answering", "servers", strings.Join(nats.NativeURLs, ","), "services", len(nats.Services), "login_level", level)
''','''			login.logJoined(deps.Log, nats.NativeURLs, level)
'''),
('''	if ctx.Err() == nil {
		deps.Log.Error("broker: the NATS auth service does not answer the new servers, and nobody gets in there; today's servers go on",
			slog.Any("error", err))
	}
''','''	switch {
	case ctx.Err() != nil:
	case login.judges:
		deps.Log.Error("the judge does not listen at the new servers, and sees no sign-in there; it goes on at today's servers", "error", err)
	default:
		deps.Log.Error("broker: the NATS auth service does not answer the new servers, and nobody gets in there; today's servers go on",
			slog.Any("error", err))
	}
'''),
)
edit(C+'database.go',
('''	metrics *natscallout.Metrics
	label   atomic''','''	metrics *natscallout.Metrics
	waits   bool
	newer   sync.Once
	label   atomic'''),
('''func OpenDatabase(ctx context.Context, cfg config.NATSCallout, broker *store.Store, metrics *natscallout.Metrics) (*Database, error) {
''','''func OpenDatabase(ctx context.Context, cfg config.NATSCallout, broker *store.Store, metrics *natscallout.Metrics) (*Database, error) {
	return openDatabase(ctx, cfg, broker, metrics)
}

func readOnly(pool *pgxpool.Config) {
	pgdsn.SetRuntimeParam(pool.ConnConfig.RuntimeParams, "default_transaction_read_only", "on")
}

func openDatabase(ctx context.Context, cfg config.NATSCallout, broker *store.Store, metrics *natscallout.Metrics, pools ...store.Option) (*Database, error) {
'''),
('loginDatabaseDial, opts...)','loginDatabaseDial, append(opts, pools...)...)'),
('''// Start makes the login's tables where they are missing and reads what a sign-in needs. The broker's own database has to
// answer. A database of the login's own gets five seconds, and is then asked on until ctx ends; only its refusal is an
// error. Nothing waits for the database's id, and a login is judged without it.
''','''// Start makes the login's tables where they are missing and reads what a sign-in needs. The broker's own database has to
// answer. A database of the login's own gets five seconds, and is then asked on until ctx ends; only its refusal is an
// error. Nothing waits for the database's id, and a login is judged without it. A program outside the broker makes no
// table: it asks on until the broker has made them, also where the database refuses this release's list.
'''),
('''	failing, refusing := false, false
	for {''','''	said, refusing := "", false
	for {'''),
('''		case refusal:
			select {''','''		case refusal && !l.waits:
			select {'''),
('''		if !failing || refusal && !refusing {
			slog.Error("the NATS login's database cannot be read: the hub admits the operator alone until it can", "error", err)
			failing, refusing = true, refusal
		}
''','''		if why := l.unready(err); why != said || refusal && !refusing {
			slog.Error(why, "error", err)
			said, refusing = why, refusal
		}
'''),
('''func (l *Database) prepare(ctx context.Context) error {
''','''var errTablesMissing = errors.New("the login's tables are not all made")

func (l *Database) unready(err error) string {
	switch {
	case !l.waits:
		return "the NATS login's database cannot be read: the hub admits the operator alone until it can"
	case errors.Is(err, errTablesMissing):
		return "the NATS login's database lacks tables: this program decides no sign-in until the broker has made them"
	}
	return "the NATS login's database cannot be read: this program decides no sign-in until it can"
}

func (l *Database) prepare(ctx context.Context) error {
'''),
('''	if err := l.migrateWhereDue(ctx); err != nil {
		return err
	}
''','''	tables := l.migrateWhereDue
	if l.waits {
		tables = l.tablesMade
	}
	if err := tables(ctx); err != nil {
		return err
	}
'''),
('''func (l *Database) learnID(''','''// tablesMade is an error while the database lacks a change of this release, or records another build's file for one. A
// change that only a later release has stops nobody, so that an older release can come back.
func (l *Database) tablesMade(ctx context.Context) error {
	checking, cancel := context.WithTimeout(ctx, loginDatabaseRead)
	defer cancel()
	check, err := l.CheckVersions(checking)
	switch {
	case err != nil:
		return err
	case len(check.Refusals) > 0:
		return errors.Join(check.Refusals...)
	case len(check.Pending)+len(check.Missing) > 0:
		return fmt.Errorf("%w: %s lacks %s", errTablesMissing, check.Table, strings.Join(check.Pending, ", "))
	case len(check.NoFile) > 0:
		l.newer.Do(func() {
			slog.Warn("the NATS login's database is newer than this release, which has no file for some of its changes", "table", check.Table, "changes", check.NoFile)
		})
	}
	return nil
}

func (l *Database) learnID('''),
('''			slog.Warn("the id of the NATS login's database cannot be read: the login that runs outside this broker is not told it until it can", "error", err)
''','''			unknown := "the login that runs outside this broker is not told it until it can"
			if l.waits {
				unknown = "this program does not know until then whether it has the broker's database"
			}
			slog.Warn("the id of the NATS login's database cannot be read: "+unknown, "error", err)
'''),
('''	"log/slog"
	"sync"
''','''	"log/slog"
	"strings"
	"sync"
'''),
('''	"github.com/jackc/pgx/v5"

''','''	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

'''),
('''	"github.com/sjawhar/envoy/internal/pgmigrate"
''','''	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/pgdsn"
'''),
)
edit(C+'BUILD.bazel',('        "//packages/envoy/natsgrant",\n','        "//packages/envoy/natsgrant",\n        "//packages/envoy/pgdsn",\n'),
('''        "//packages/envoy/internal/cipher/config",
        "//packages/envoy/internal/cipher/natscallout",
        "//packages/envoy/internal/cipher/sessionlist",
''','''        "//packages/envoy/internal/cipher/config",
        "//packages/envoy/internal/cipher/logindb",
        "//packages/envoy/internal/cipher/natscallout",
        "//packages/envoy/internal/cipher/sessionlist",
'''),
('''        "//packages/envoy/testpool",
        "@com_github_jackc_pgx_v5//pgxpool",
''','''        "//packages/envoy/testpool",
        "@com_github_jackc_pgx_v5//pgconn",
        "@com_github_jackc_pgx_v5//pgxpool",
'''))
put(C+'login_test.go','''package natslogin

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestALoginWithoutADatabaseNamesTheSetting(t *testing.T) {
	t.Parallel()
	if _, err := Open(t.Context(), Options{}); err == nil || !strings.Contains(err.Error(), config.NATSLoginDatabaseVariable) {
		t.Fatalf("a login with no address and no other database: %v, want an error that names %s", err, config.NATSLoginDatabaseVariable)
	}
}

type opener func(context.Context, Options) (*Login, error)

func outsideTheBroker() map[string]opener {
	return map[string]opener{"to answer": OpenToAnswer, "to judge": OpenToJudge}
}

func openOutside(t *testing.T, open opener, databaseURL string) *Login {
	t.Helper()
	login, err := open(t.Context(), Options{Registry: metrics.New(), Log: slog.Default(), NATS: config.NATSCallout{
		URLs: []string{"nats://hub.example"}, ServerNames: []string{"hub-0"}, LoginDatabaseURL: databaseURL, PathPoolSize: 2,
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(login.Close)
	return login
}

func brokersDatabase(t *testing.T, databaseURL string) *logindb.Database {
	t.Helper()
	database, err := logindb.Open(t.Context(), config.NATSLoginDatabaseVariable, databaseURL, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	return database
}

func record(t *testing.T, pool *pgxpool.Pool, statement string) {
	t.Helper()
	if tag, err := pool.Exec(t.Context(), statement); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("%s: %v, %v", statement, tag, err)
	}
}

func TestAJudgesPoolsOnlyRead(t *testing.T) {
	t.Parallel()
	address := storetest.DatabaseURL(t)
	if err := brokersDatabase(t, address).Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	login := openOutside(t, OpenToJudge, address)
	if err := login.Database.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the judge's database to be ready", login.Database.Ready())
	for name, pool := range map[string]*pgxpool.Pool{"database": login.Database.Pool, "paths": login.Paths.Store.Pool, "ends": login.Ends} {
		var only string
		if err := pool.QueryRow(t.Context(), `show default_transaction_read_only`).Scan(&only); err != nil || only != "on" {
			t.Errorf("the pool of the %s: default_transaction_read_only is %q, %v, want on", name, only, err)
		}
		var refused *pgconn.PgError
		if _, err := pool.Exec(t.Context(), `create table written (id int)`); !errors.As(err, &refused) || refused.Code != "25006" {
			t.Errorf("a write over the pool of the %s: %v, want the refusal of a transaction that only reads", name, err)
		}
	}
}

func TestAnOlderReleaseStartsOnANewerDatabase(t *testing.T) {
	t.Parallel()
	address := storetest.DatabaseURL(t)
	broker := brokersDatabase(t, address)
	if err := broker.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	record(t, broker.Pool, `insert into nats_login_schema_migrations (version, name, checksum) values (9999, '9999_a_later_release.up.sql', repeat('ab', 32))`)
	for name, open := range outsideTheBroker() {
		login := openOutside(t, open, address)
		if err := login.Database.Start(t.Context()); err != nil {
			t.Fatalf("opened %s: %v", name, err)
		}
		testwait.Receive(t, "the database to be ready, opened "+name, login.Database.Ready())
	}
}

func TestAProgramOutsideTheBrokerWaitsForTheTables(t *testing.T) {
	t.Parallel()
	for name, open := range outsideTheBroker() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			address := storetest.DatabaseURL(t)
			broker, login := brokersDatabase(t, address), openOutside(t, open, address)
			if err := login.Database.prepare(t.Context()); !errors.Is(err, errTablesMissing) {
				t.Fatalf("a look at a database without tables: %v, want %v", err, errTablesMissing)
			}
			if due, err := broker.MigrationDue(t.Context()); err != nil || !due {
				t.Fatalf("the tables after that look: due %v, %v, want still to be made", due, err)
			}
			started := make(chan error, 1)
			go func() { started <- login.Database.Start(t.Context()) }()
			if err := broker.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the database to be ready once the broker has made the tables", login.Database.Ready())
			if err := testwait.Receive(t, "the start", started); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAnotherBuildsTablesEndNoProgramOutsideTheBroker(t *testing.T) {
	t.Parallel()
	address := storetest.DatabaseURL(t)
	broker := brokersDatabase(t, address)
	if err := broker.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	record(t, broker.Pool, `update nats_login_schema_migrations set name = '0001_another_build.up.sql' where version = 1`)
	login := openOutside(t, OpenToJudge, address)
	if err := login.Database.Start(t.Context()); err != nil {
		t.Fatalf("the start over a file of another build: %v, want none", err)
	}
	select {
	case <-login.Database.Ready():
		t.Fatal("the database is ready over a file of another build")
	default:
	}
}
''')
