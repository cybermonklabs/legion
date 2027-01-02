package natslogin

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/natsgrant"
)

// EndsPoolSize is how many connections the pool has that reads which pods and accounts have ended. A look of the cut
// takes one of them, and the sign-ins share the rest.
const (
	EndsPoolSize       = 3
	connectionsOfALook = 1
)

// Options are what differs between the programs that decide the hub's sign-ins.
type Options struct {
	NATS config.NATSCallout
	// Fallback is the broker's own database, which holds the login's tables where NATS names no other.
	Fallback *store.Store
	Registry *metrics.Registry
	Log      *slog.Logger
	// Program is the name that this program's decisions have in the log.
	Program string
}

// Login is the login's database with its pools and stores, and what a decision needs of them.
type Login struct {
	Database *Database
	Paths    Paths
	// Ends is nil where no connection is cut.
	Ends    *pgxpool.Pool
	Metrics *natscallout.Metrics
	options Options
	judges  bool
}

// Open opens the login of the broker: it makes the login's tables, and it stores and answers what it decides. It asks
// the login's own database nothing yet: Database.Start does, and it prepares the statements of the pools that are open
// by then.
func Open(ctx context.Context, options Options) (*Login, error) {
	return open(ctx, options, true, false)
}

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
	if nats.LoginDatabaseURL == "" && options.Fallback == nil {
		return nil, errors.New(config.NATSLoginDatabaseVariable + " is not set, and this program has no other database for the tables of the NATS login")
	}
	measured := natscallout.NewMetrics(options.Registry)
	var pools []store.Option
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
	if nats.Enabled() {
		pathPool, err = database.OpenPool("the sessions' mail paths", nats.PathPoolSize, prepare(database.Schema))
		if err != nil {
			database.Close()
			return nil, err
		}
	}
	login := &Login{Database: database, Metrics: measured, options: options, judges: judges, Paths: NewPaths(pathPool, database.Schema, nats.SessionPaths, nats.ServerNames != nil, measured)}
	login.Paths.Store.PoolReadsByKey, login.Paths.judges = pathPool != database.Pool, judges
	if _, err := options.Fallback.Pool.Exec(ctx, `create table if not exists public.session_lists (session text primary key, id text not null, access text not null,
		projects text[] not null, identity text not null, ends_at timestamptz not null, stamp uuid not null default gen_random_uuid());
		create table if not exists public.session_list_looks (session text primary key, stamp uuid, finished_at timestamptz)`); err != nil {
		return nil, err
	}
	login.Paths.Lists.Pool, login.Paths.Lists.Schema, login.Paths.Lists.Writes = options.Fallback.Pool, "public", nil
	if nats.Enabled() && nats.ServerNames != nil {
		login.Ends, err = database.OpenPool("the ended pods and accounts", EndsPoolSize, ends.Store{Schema: database.Schema}.PrepareIsEnded)
		if err != nil {
			login.Close()
			return nil, err
		}
	}
	WatchPool(options.Registry, pathPool, database.Pool)
	return login, nil
}

// Deps is what a sign-in at today's servers is decided by. introspect is how this program asks about a token.
func (l *Login) Deps(identities identityboot.Boot, introspect func(context.Context, string) (oauthwire.Introspection, error)) natscallout.Deps {
	nats := l.options.NATS
	deps := natscallout.Deps{
		Introspect: introspect, ServiceToken: natscallout.PlatformTokens{Verifiers: identities.Registry.Callers(identity.UseNATS)}.Verify,
		DaemonProjects: identities.Registry.ProjectsForAccount,
		Paths:          l.Paths.AtTheHub, NativeGrant: natsgrant.NativeSession, Lists: l.Paths.HoldList, Label: l.Database.Label,
		Log: l.options.Log, Metrics: l.Metrics,
		StreamsOperatorMade: nats.StreamsOperatorMade,
		ClickHouseIssuer:    nats.ClickHouseIssuer,
		LetsIn:              nats.PathsLetIn,
		Program:             l.options.Program,
	}
	if l.Ends != nil {
		deps.Ended = ends.Store{Pool: l.Ends, Schema: l.Database.Schema}.IsEndedTogether(EndsPoolSize - connectionsOfALook)
	}
	return deps
}

func (l *Login) start(ctx context.Context, settings natscallout.Settings, deps natscallout.Deps) (*natscallout.Service, error) {
	if l.judges {
		return natscallout.StartJudge(ctx, settings, deps)
	}
	return natscallout.Start(ctx, settings, deps)
}

// Close closes the pools, and the database where it is not the broker's own.
func (l *Login) Close() {
	if l.Ends != nil {
		l.Ends.Close()
	}
	if pool := l.Paths.Store.Pool; pool != l.Database.Pool {
		pool.Close()
	}
	l.Database.Close()
}
