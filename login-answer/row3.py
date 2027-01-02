import os
os.chdir(os.environ.get('ROOT','/legion/scratch/tmp/impl/w-login')+'/packages/envoy')
C='cmd/cipherd/'; N='internal/cipher/natslogin/'
def rd(p): return open(p).read()
def wr(p,s): open(p,'w').write(s)
def sub(s,a,b,n=None):
    c=s.count(a); assert c and (n is None or c==n),(a,c); return s.replace(a,b)
def cutfn(s,head):
    i=s.index(head); j=s.index('\n}\n',i)+3
    if s[j:j+1]=='\n': j+=1
    return s[i:j],s[:i]+s[j:]
p=rd(C+'session_paths_boot.go')
p=sub(p,'package main\n','package natslogin\n',1)
for l in ('api','oauth'): p=sub(p,'	"github.com/sjawhar/envoy/internal/cipher/%s"\n'%l,'',1)
_,p=cutfn(p,'func (p sessionPaths) inTokens()'); _,p=cutfn(p,'func (p sessionPaths) routes(')
p=sub(p,'func refuseSessionPathSettings(','// RefuseSettings refuses settings of the sessions\' mail paths that do not go together.\nfunc RefuseSettings(',1)
p=sub(p,'''type sessionPaths struct {
	store   sessionpath.Store
	lists   sessionlist.Store
	rules   sessionpath.Rules
	text    string
	metrics *natscallout.Metrics
}
''','''// Paths are the sessions' mail paths and lists of projects, read and written by the rules that a program was started with.
type Paths struct {
	Store sessionpath.Store
	Lists sessionlist.Store
	Rules sessionpath.Rules
	// Install says which versions of the listener can run native.
	Install string
	metrics *natscallout.Metrics
}
''',1)
p=sub(p,'func preparesASignIn(','// PrepareSignIn prepares, on each connection of a pool, the statements of a sign-in over the tables in schema.\nfunc PrepareSignIn(',1)
p=sub(p,'func newSessionPaths(pool *pgxpool.Pool, schema string, settings config.NATSSessionPaths, looks bool, metrics *natscallout.Metrics) sessionPaths {','''// NewPaths are the paths and lists in schema. looks says whether the connections of ended rights are cut, so that a list
// is kept for the cut to read.
func NewPaths(pool *pgxpool.Pool, schema string, settings config.NATSSessionPaths, looks bool, metrics *natscallout.Metrics) Paths {''',1)
p=sub(p,'''	return sessionPaths{
		store: sessionpath.Store{Pool: pool, Schema: schema, Writes: writes}, lists: sessionlist.Store{Pool: pool, Schema: schema, Looks: looks, Writes: writes},
		rules: settings.Rules, text: settings.Install, metrics: metrics,
	}''','''	return Paths{
		Store: sessionpath.Store{Pool: pool, Schema: schema, Writes: writes}, Lists: sessionlist.Store{Pool: pool, Schema: schema, Looks: looks, Writes: writes},
		Rules: settings.Rules, Install: settings.Install, metrics: metrics,
	}''',1)
p=sub(p,'func watchPathPool(','// WatchPool shows in the metrics how busy pool is. It is the login\'s own pool where the paths have none.\nfunc WatchPool(',1)
p=p.replace('(p sessionPaths)','(p Paths)').replace('p.store','p.Store').replace('p.rules','p.Rules').replace('p.lists','p.Lists')
p=sub(p,'func (p Paths) standing(ask','''// Tell answers which path a token request gets.
func (p Paths) Tell(ctx context.Context, r sessionpath.TokenRequest) (sessionpath.Told, error) {
	reading := p.reading(ctx, natscallout.ReadPath)
	told, err := p.Store.Tell(ctx, p.Rules, r)
	return told, reading(err)
}

// Standing is ask, a read of the Store, under the rules, and counted.
func (p Paths) Standing(ask''',1)
p=sub(p,'func (p Paths) holdList(','// HoldList keeps the list of projects that a session signs in with, and answers its id and the projects that differ.\nfunc (p Paths) HoldList(',1)
p=sub(p,'func (p Paths) listDiffers(','// ListDiffers answers the projects by which list differs from the one that the session\'s connections hold.\nfunc (p Paths) ListDiffers(',1)
p=sub(p,'func (p Paths) atTheHub(','// AtTheHub decides the path of a sign-in at the hub.\nfunc (p Paths) AtTheHub(',1)
p=sub(p,'func (p Paths) log(','// Log logs the rules.\nfunc (p Paths) Log(',1)
p=sub(p,'func (p Paths) sweep(','// Sweep deletes, at once and then at each every until ctx ends, the rows that count no more.\nfunc (p Paths) Sweep(',1)
wr(N+'paths.go',p); os.remove(C+'session_paths_boot.go')
t=rd(C+'session_paths_boot_test.go'); os.remove(C+'session_paths_boot_test.go')
t=sub(t,'package main\n','package natslogin\n',1)
t=t.replace('refuseSessionPathSettings(','RefuseSettings(').replace('newSessionPaths(','NewPaths(').replace('watchPathPool(','WatchPool(').replace('paths.store.','paths.Store.').replace('paths.lists.','paths.Lists.')
t=sub(t,'	tokens := paths.inTokens()\n','',1)
t=t.replace('tokens.Tell(','paths.Tell(').replace('tokens.Stored(','paths.Standing(paths.Store.Stored)(').replace('tokens.Serves(','paths.Standing(paths.Store.Serves)(').replace('tokens.ListDiffers(','paths.ListDiffers(').replace('paths.atTheHub(','paths.AtTheHub(').replace('paths.holdList(','paths.HoldList(')
wr(N+'paths_test.go',t)
b=rd(C+'natscallout_boot.go')
b=b.rstrip()+'''

func pathsInTokens(paths natslogin.Paths) oauth.PathSettings {
	return oauth.PathSettings{
		Tell:        paths.Tell,
		Stored:      paths.Standing(paths.Store.Stored),
		Serves:      paths.Standing(paths.Store.Serves),
		Hub:         config.NATSAuthReader(),
		ListDiffers: paths.ListDiffers,
		Install:     paths.Install,
	}
}

func pathRoutes(cfg config.Config, paths natslogin.Paths, tokens natscallout.PlatformTokens) api.SessionPaths {
	routes := api.SessionPaths{Store: paths.Store, Rules: paths.Rules, Movers: cfg.NATS.SessionMovers()}
	if len(tokens.Verifiers) > 0 {
		routes.Token = tokens.Verify
	}
	return routes
}
'''
b=sub(b,'	"github.com/sjawhar/envoy/internal/cipher/natslogin"\n','	"github.com/sjawhar/envoy/internal/cipher/natslogin"\n	"github.com/sjawhar/envoy/internal/cipher/oauth"\n',1)
wr(C+'natscallout_boot.go',b)
m=rd(C+'main.go')
m=m.replace('paths.lists.','paths.Lists.')
for a,c in (('refuseSessionPathSettings(','natslogin.RefuseSettings('),('preparesASignIn(','natslogin.PrepareSignIn('),('paths := newSessionPaths(','paths := natslogin.NewPaths('),('paths.store.PoolReadsByKey','paths.Store.PoolReadsByKey'),('paths.log()','paths.Log()'),('watchPathPool(','natslogin.WatchPool('),('paths.inTokens()','pathsInTokens(paths)'),('paths.routes(cfg, natsTokens)','pathRoutes(cfg, paths, natsTokens)'),('paths.atTheHub','paths.AtTheHub'),('paths.holdList','paths.HoldList'),('paths.sweep(','paths.Sweep(')): m=sub(m,a,c,1)
wr(C+'main.go',m)
t=rd(C+'connection_cut_test.go'); t=sub(t,'newSessionPaths(','natslogin.NewPaths(',1); t=sub(t,').sweep(ctx, time.Hour)',').Sweep(ctx, time.Hour)',1); wr(C+'connection_cut_test.go',t)
t=rd(C+'session_lists_clock_live_test.go'); t=sub(t,'newSessionPaths(','natslogin.NewPaths(',1); t=sub(t,'paths.atTheHub(','paths.AtTheHub(',1); t=sub(t,'paths.lists.Hold(','paths.Lists.Hold(',1)
L='	"github.com/sjawhar/envoy/internal/cipher/%s"\n'; t=sub(t,L%'natscallout',L%'natscallout'+L%'natslogin',1); wr(C+'session_lists_clock_live_test.go',t)
s=rd(C+'BUILD.bazel'); s=sub(s,'        "session_paths_boot.go",\n','',1); s=sub(s,'        "session_paths_boot_test.go",\n','',1); wr(C+'BUILD.bazel',s)
import re
def uses(files,imp): return any('"'+imp+'"' in rd(C+f) for f in files)
B=C+'BUILD.bazel'; s=rd(B); k=s.index('name = "cipherd_test"'); lib,rest=s[:k],s[k:]
libfiles=[f for f in os.listdir(C) if f.endswith('.go') and not f.endswith('_test.go')]
for d in ('logindb','sessionlist','sessionpath'):
    if not uses(libfiles,'github.com/sjawhar/envoy/internal/cipher/'+d): lib=sub(lib,'        "//packages/envoy/internal/cipher/%s",\n'%d,'',1); print('dropped',d)
for d in ('pgx',):
    if not uses(libfiles,'github.com/jackc/pgx/v5'): lib=sub(lib,'        "@com_github_jackc_pgx_v5//:pgx",\n','',1); print('dropped pgx')
wr(B,lib+rest)
wr(N+'BUILD.bazel','''load("//bazel/go:defs.bzl", "go_library", "go_test")

go_library(
    name = "natslogin",
    srcs = [
        "database.go",
        "paths.go",
    ],
    importpath = "github.com/sjawhar/envoy/internal/cipher/natslogin",
    visibility = ["//packages/envoy:__subpackages__"],
    deps = [
        "//packages/envoy/clock",
        "//packages/envoy/internal/cipher/config",
        "//packages/envoy/internal/cipher/ends",
        "//packages/envoy/internal/cipher/logindb",
        "//packages/envoy/internal/cipher/natscallout",
        "//packages/envoy/internal/cipher/sessionlist",
        "//packages/envoy/internal/cipher/sessionpath",
        "//packages/envoy/internal/cipher/store",
        "//packages/envoy/internal/cipher/store/signin",
        "//packages/envoy/internal/metrics",
        "//packages/envoy/internal/pgmigrate",
        "@com_github_jackc_pgx_v5//:pgx",
        "@com_github_jackc_pgx_v5//pgxpool",
    ],
)

go_test(
    name = "natslogin_test",
    size = "small",
    srcs = ["paths_test.go"],
    embed = [":natslogin"],
    services = ["postgres"],
    deps = [
        "//packages/envoy/internal/cipher/config",
        "//packages/envoy/internal/cipher/sessionlist",
        "//packages/envoy/internal/cipher/sessionpath",
        "//packages/envoy/internal/cipher/store/storetest",
        "//packages/envoy/internal/metrics",
        "//packages/envoy/internal/testwait",
        "//packages/envoy/testpool",
        "@com_github_jackc_pgx_v5//pgxpool",
    ],
)
''')
import subprocess; subprocess.run(['gofmt','-w',N+'paths_test.go'],check=True)
