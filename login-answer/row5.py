import os,subprocess
os.chdir(os.environ.get('ROOT','/legion/scratch/tmp/impl/w-login')+'/packages/envoy')
C='cmd/cipherd/'; N='internal/cipher/natslogin/'; L='	"github.com/sjawhar/envoy/internal/cipher/%s"\n'
def rd(p): return open(p).read()
def wr(p,s): open(p,'w').write(s)
def sub(s,a,b,n=None):
    c=s.count(a); assert c and (n is None or c==n),(a,c); return s.replace(a,b)
wr(N+'login.go','''package natslogin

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
}

// Open opens the login's database and the pools of a sign-in. It asks the login's own database nothing yet:
// Database.Start does, and it prepares the statements of the pools that are open by then.
func Open(ctx context.Context, options Options) (*Login, error) {
	nats := options.NATS
	if nats.LoginDatabaseURL == "" && options.Fallback == nil {
		return nil, errors.New(config.NATSLoginDatabaseVariable + " is not set, and this program has no other database for the tables of the NATS login")
	}
	measured := natscallout.NewMetrics(options.Registry)
	database, err := OpenDatabase(ctx, nats, options.Fallback, measured)
	if err != nil {
		return nil, err
	}
	pathPool := database.Pool
	if nats.Enabled() {
		pathPool, err = database.OpenPool("the sessions' mail paths", nats.PathPoolSize, PrepareSignIn(database.Schema))
		if err != nil {
			database.Close()
			return nil, err
		}
	}
	login := &Login{Database: database, Metrics: measured, options: options, Paths: NewPaths(pathPool, database.Schema, nats.SessionPaths, nats.ServerNames != nil, measured)}
	login.Paths.Store.PoolReadsByKey = pathPool != database.Pool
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
''')
wr(N+'login_test.go','''package natslogin

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
)

func TestALoginWithoutADatabaseNamesTheSetting(t *testing.T) {
	t.Parallel()
	if _, err := Open(t.Context(), Options{}); err == nil || !strings.Contains(err.Error(), config.NATSLoginDatabaseVariable) {
		t.Fatalf("a login with no address and no other database: %v, want an error that names %s", err, config.NATSLoginDatabaseVariable)
	}
}
''')
s=rd(N+'sets.go')
s=sub(s,"at the new ones where nats names them.","at the new ones where its settings name them.",1)
s=sub(s,"// Start starts the auth service at today's servers","// Start starts login at today's servers",1)
s=sub(s,'func (s *Sets) Start(ctx context.Context, nats config.NATSCallout, deps','func (s *Sets) Start(ctx context.Context, login *Login, deps',1)
s=sub(s,'	answering = sync.OnceFunc(answering)\n','	nats := login.options.NATS\n	answering = sync.OnceFunc(answering)\n',1)
wr(N+'sets.go',s)
c=rd(C+'connection_cut.go')
i=c.index('	endsPoolSize       = 3\n'); print(c[i-200:i+120])
c=sub(c,'	endsPoolSize       = 3\n	connectionsOfALook = 1\n','',1)
wr(C+'connection_cut.go',c)
t=rd(C+'login_database_live_test.go'); t=sub(t,'endsPoolSize','natslogin.EndsPoolSize'); 
if L%'natslogin' not in t:
    for a in ('natshold','natscallout','logindb'):
        if L%a in t: t=sub(t,L%a,L%a+L%'natslogin',1); break
wr(C+'login_database_live_test.go',t)
m=rd(C+'main.go')
a=m.index('	natsMetrics := natscallout.NewMetrics(registry)\n'); b=m.index('	fatal(login.Start(ctx))\n',a)
m=m[:a]+'''	login, err := natslogin.Open(ctx, natslogin.Options{NATS: cfg.NATS, Fallback: st, Registry: registry, Log: slog.Default(), Program: "cipher"})
	fatal(err)
	defer login.Close()
	holdPool := login.Database.Pool
	if cfg.NATS.Enabled() && cfg.NATS.HoldRead {
		holdPool, err = login.Database.OpenPool("the hold read", cfg.NATS.HoldPoolSize, natshold.Store{Schema: login.Database.Schema}.PrepareRead)
		fatal(err)
		defer holdPool.Close()
	}
	fatal(login.Database.Start(ctx))
'''+m[b+len('	fatal(login.Start(ctx))\n'):]
m=sub(m,'st.Pool, login.Pool, login.Ready(), registry','st.Pool, login.Database.Pool, login.Database.Ready(), registry',1)
a=m.index('	paths := natslogin.NewPaths('); E='	natslogin.WatchPool(registry, pathPool, login.Pool)\n'; b=m.index(E,a)+len(E)
m=m[:a]+'	login.Paths.Log()\n'+m[b:]
m=sub(m,'pathsInTokens(paths)','pathsInTokens(login.Paths)',1); m=sub(m,'pathRoutes(cfg, paths, natsTokens)','pathRoutes(cfg, login.Paths, natsTokens)',1); m=sub(m,'go paths.Sweep(','go login.Paths.Sweep(',1)
m=sub(m,'natsIntrospect(provider, natsMetrics)','natsIntrospect(provider, login.Metrics)',1)
m=sub(m,'holdRoutes(cfg, login, ','holdRoutes(cfg, login.Database, ',1); m=sub(m,'endRoutes(cfg.NATS, login)','endRoutes(cfg.NATS, login.Database)',1); m=sub(m,'Database: login.KnownID}','Database: login.Database.KnownID}',1)
a=m.index('		deps := natscallout.Deps{\n'); E='\n		}\n'; b=m.index(E,a)+len(E)
m=m[:a]+'		deps := login.Deps(identities, introspect)\n'+m[b:]
m=sub(m,'natshold.ReadTogether(holdPool, login.Schema, ','natshold.ReadTogether(holdPool, login.Database.Schema, ',1)
a=m.index('			deps.Ended = ends.Store{'); b=m.index('\n',a)+1; m=m[:a]+m[b:]
m=sub(m,'newConnectionCut(cfg.NATS, login, endsPool, ','newConnectionCut(cfg.NATS, login.Database, login.Ends, ',1)
m=sub(m,'		deps.LetsIn = cfg.NATS.PathsLetIn\n','',1)
m=sub(m,'callout.Start(ctx, cfg.NATS, deps,','callout.Start(ctx, login, deps,',1)
for i,u in ((L%'ends','ends.'),('	"github.com/sjawhar/envoy/natsgrant"\n','natsgrant.')):
    import re
    body=re.sub(r'//.*','',m[m.index('\n)\n'):])
    if not re.search(r'(?<![\w.])'+re.escape(u),body): m=sub(m,i,'',1); print('import gone',u)
wr(C+'main.go',m)
B=N+'BUILD.bazel'; s=rd(B)
s=sub(s,'        "database.go",\n','        "database.go",\n        "login.go",\n',1); s=sub(s,'        "paths_test.go",\n','        "login_test.go",\n        "paths_test.go",\n',1)
k=s.index('go_test('); l=s[:k]
D='        "//packages/envoy/internal/cipher/%s",\n'
l=sub(l,D%'ends',D%'ends'+D%'identity'+D%'identity/boot',1); l=sub(l,D%'natscallout',D%'natscallout'+D%'oauthwire',1)
l=sub(l,'        "//packages/envoy/internal/pgmigrate",\n','        "//packages/envoy/internal/pgmigrate",\n        "//packages/envoy/natsgrant",\n',1)
wr(B,l+s[k:])
subprocess.run(['gofmt','-w',C+'connection_cut.go',C+'main.go',C+'login_database_live_test.go'],check=True)
