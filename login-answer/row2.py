import re,os
os.chdir(os.environ.get('ROOT','/legion/scratch/tmp/impl/w-login')+'/packages/envoy')
C='cmd/cipherd/'; N='internal/cipher/natslogin/'
def rd(p): return open(p).read()
def wr(p,s):
    os.makedirs(os.path.dirname(p),exist_ok=True); open(p,'w').write(s)
def sub(s,a,b,n=None):
    c=s.count(a); assert c and (n is None or c==n),(a,c); return s.replace(a,b)
d=rd(C+'login_database.go'); boot=rd(C+'natscallout_boot.go')
i=boot.index('func migratedSchema('); j=boot.index('func holdRoutes(')
migrated=boot[i:j]; boot=boot[:i]+boot[j:]
boot=sub(boot,'	"github.com/sjawhar/envoy/internal/cipher/store"\n','',1); boot=sub(boot,'import (\n	"context"\n','import (\n',1)
boot=sub(boot,'login *loginDatabase','login *natslogin.Database',1)
boot=sub(boot,'	"github.com/sjawhar/envoy/internal/cipher/natshold"\n','	"github.com/sjawhar/envoy/internal/cipher/natshold"\n	"github.com/sjawhar/envoy/internal/cipher/natslogin"\n',1)
wr(C+'natscallout_boot.go',boot)
d=sub(d,'package main\n','''// Package natslogin is what a program needs at its start to decide who signs in to the NATS hub: the login's
// database, its pools and stores, and the login at the hub's servers.
package natslogin
''',1)
d=sub(d,'type loginDatabase struct {','// Database is the login\'s database as a start reads it: its tables made, its statements prepared, its label\'s key read.\ntype Database struct {',1)
d=sub(d,'func openLoginDatabase(ctx context.Context, cfg config.Config, broker *store.Store, metrics *natscallout.Metrics) (*loginDatabase, error) {','''// OpenDatabase opens the database that cfg names for the login's tables, or takes broker's where it names none. It asks
// the login's own database nothing yet: Start does.
func OpenDatabase(ctx context.Context, cfg config.NATSCallout, broker *store.Store, metrics *natscallout.Metrics) (*Database, error) {''',1)
d=d.replace('cfg.NATS.LoginDatabase','cfg.LoginDatabase').replace('migratedSchema(ctx','MigratedSchema(ctx')
d=d.replace('&loginDatabase{','&Database{').replace('(l *loginDatabase)','(l *Database)')
d=sub(d,'func (l *Database) start(','''// Start makes the login's tables where they are missing and reads what a sign-in needs. The broker's own database has to
// answer. A database of the login's own gets five seconds, and is then asked on until ctx ends; only its refusal is an
// error. Nothing waits for the database's id, and a login is judged without it.
func (l *Database) Start(''',1)
d=sub(d,'// learnID reads the database\'s id until it has it. Nothing waits for it, and a login is judged without it.\n','',1)
d=sub(d,'func (l *Database) readID() string {','// KnownID is the database\'s id, and empty until it is read.\nfunc (l *Database) KnownID() string {',1)
d=sub(d,'func (l *Database) connectionLabel() (','''// Ready is closed once Start has read what a sign-in needs.
func (l *Database) Ready() <-chan struct{} { return l.ready }

// Label makes the label of a connection, or is nil with why its key could not be read.
func (l *Database) Label() (''',1)
m=sub(migrated,'func migratedSchema(','// MigratedSchema is the schema that holds the tables of the broker\'s own database.\nfunc MigratedSchema(',1)
wr(N+'database.go',d.rstrip()+'\n\n'+m.rstrip()+'\n')
os.remove(C+'login_database.go')
c=rd(C+'connection_cut.go')
c=c.replace('*loginDatabase','*natslogin.Database'); c=sub(c,'<-c.login.ready:','<-c.login.Ready():',1); c=sub(c,'c.login.connectionLabel()','c.login.Label()',1)
wr(C+'connection_cut.go',c)
t=rd(C+'connection_cut_test.go'); t=sub(t,'migratedSchema(','natslogin.MigratedSchema(',1); wr(C+'connection_cut_test.go',t)
t=rd(C+'pod_audiences_test.go'); t=sub(t,'&loginDatabase{','&natslogin.Database{',1); wr(C+'pod_audiences_test.go',t)
s=rd(C+'stored_sessions.go')
s=sub(s,'broker *pgxpool.Pool, login *loginDatabase, registry','broker, login *pgxpool.Pool, ready <-chan struct{}, registry',1); s=s.replace('<-login.ready:','<-ready:')
wr(C+'stored_sessions.go',s)
m=rd(C+'main.go')
m=sub(m,'openLoginDatabase(ctx, cfg, st','natslogin.OpenDatabase(ctx, cfg.NATS, st',2)
m=sub(m,'login.start(ctx)','login.Start(ctx)',1); m=sub(m,'Database: login.readID}','Database: login.KnownID}',1); m=sub(m,'Label: login.connectionLabel','Label: login.Label',1)
m=sub(m,'logUnusableStoredSessions(ctx, st.Pool, login, registry','logUnusableStoredSessions(ctx, st.Pool, login.Pool, login.Ready(), registry',1)
m=sub(m,'	"github.com/sjawhar/envoy/internal/cipher/natshold"\n','	"github.com/sjawhar/envoy/internal/cipher/natshold"\n	"github.com/sjawhar/envoy/internal/cipher/natslogin"\n',1)
wr(C+'main.go',m)
s=rd(C+'stored_sessions.go'); s=sub(s,'storedSessions{login.Pool, loginStoredSessionColumns}','storedSessions{login, loginStoredSessionColumns}',1); wr(C+'stored_sessions.go',s)
t=rd(C+'stored_sessions_test.go')
a=t.index('func loginIn('); b=t.index('func TestCountUnusableStoredSessionsCountsOnly')
t=t[:a]+'''func already() <-chan struct{} {
	ready := make(chan struct{})
	close(ready)
	return ready
}

'''+t[b:]
t=t.replace('db, loginIn(db), ','db, db, already(), ')
t=sub(t,'	login := &loginDatabase{Database: &logindb.Database{Pool: loginPool}, ready: make(chan struct{})}\n	logUnusableStoredSessions(t.Context(), broker, login, registry','	ready := make(chan struct{})\n	logUnusableStoredSessions(t.Context(), broker, loginPool, ready, registry',1)
t=sub(t,'	close(login.ready)\n','	close(ready)\n',1)
if 'logindb.' not in t: t=sub(t,'	"github.com/sjawhar/envoy/internal/cipher/logindb"\n','',1)
wr(C+'stored_sessions_test.go',t)
L='	"github.com/sjawhar/envoy/internal/cipher/%s"\n'
for f,after in (('connection_cut.go','natscallout'),('connection_cut_test.go','logindb'),('pod_audiences_test.go','natscallout')):
    t=rd(C+f); t=sub(t,L%after,L%after+L%'natslogin',1); wr(C+f,t)
B=C+'BUILD.bazel'; s=rd(B); s=sub(s,'        "login_database.go",\n','',1)
k=s.index('name = "cipherd_test"'); lib,rest=s[:k],s[k:]
D='        "//packages/envoy/internal/cipher/natshold",\n'; E='        "//packages/envoy/internal/cipher/natslogin",\n'
lib=sub(lib,D,D+E,1)
lib=sub(lib,'        "//packages/envoy/internal/pgmigrate",\n','',1)
D='        "//packages/envoy/internal/cipher/natscallout",\n'; i=rest.index(D)+len(D); rest=rest[:i]+E+rest[i:]
wr(B,lib+rest)
wr(N+'BUILD.bazel','''load("//bazel/go:defs.bzl", "go_library")

go_library(
    name = "natslogin",
    srcs = ["database.go"],
    importpath = "github.com/sjawhar/envoy/internal/cipher/natslogin",
    visibility = ["//packages/envoy:__subpackages__"],
    deps = [
        "//packages/envoy/internal/cipher/config",
        "//packages/envoy/internal/cipher/logindb",
        "//packages/envoy/internal/cipher/natscallout",
        "//packages/envoy/internal/cipher/store",
        "//packages/envoy/internal/cipher/store/signin",
        "//packages/envoy/internal/pgmigrate",
        "@com_github_jackc_pgx_v5//:pgx",
    ],
)
''')
