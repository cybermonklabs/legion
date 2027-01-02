package natslogin

import (
	"context"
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
	// Callout is the name of the program's connections at the hub over which it answers, "" for the broker's.
	Callout string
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

// Open opens the login of the broker: it makes the login's tables, and it stores and answers what it decides. Where a hub
// is named, the pools begin to connect to the login's own database, and nothing waits for it yet: Database.Start does,
// and it prepares the statements of the pools that are open by then.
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
		return nil, errNoDatabase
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
	database.waits, database.log = !makesTables, options.Log
	pathPool := database.Pool
	if nats.Enabled() {
		pathPool, err = database.OpenPool("the sessions' mail paths", nats.PathPoolSize, prepare(database.Schema))
		if err != nil {
			database.Close()
			return nil, err
		}
	}
	login := &Login{Database: database, Metrics: measured, options: options, judges: judges, Paths: NewPaths(pathPool, database.Schema, nats.SessionPaths, nats.ServerNames != nil, measured)}
	login.Paths.Store.PoolReadsByKey, login.Paths.judges, login.Paths.log = pathPool != database.Pool, judges, options.Log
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

// Deps is what a sign-in at today's servers is decided by, without the writer hold, which the caller sets in Hold.
// introspect is how this program asks about a token.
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
	return l.startDeciding(ctx, settings, deps, natscallout.Decide)
}

func (l *Login) startDeciding(ctx context.Context, settings natscallout.Settings, deps natscallout.Deps, decide natscallout.DecideFunc) (*natscallout.Service, error) {
	if l.judges {
		return natscallout.StartJudge(ctx, settings, deps, decide)
	}
	return natscallout.StartDeciding(ctx, settings, deps, decide)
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
