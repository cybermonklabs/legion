import sys,re; sys.path.insert(0,'/legion/scratch/tmp/impl/judge-prog/tools')
from b5lib import *
E='packages/envoy/internal/envoylogin/'
s=src(E+'program.go')
a=s.index('	decides := runJudge('); z=s.index('	if err := login.Database.Start(ctx)')
s=s[:a]+'''	decides := judging(settings, login, sets, health, broker, registry, clk, log)
	if settings.Answers {
		decides = newAnswering(settings, login, sets, health, broker, registry, clk, log).run
	}
'''+s[z:]
a=s.index('func runJudge('); z=s.index('func loginOptions(')
s=s[:a]+'''// judging is the program as a judge: it passes looks 3 and 2, and listens until its ctx ends.
func judging(settings Settings, login *natslogin.Login, sets *natslogin.Sets, health *health, broker *ciphertoken.LoginReader, registry *metrics.Registry, clock clock.Clock, log *slog.Logger) func(context.Context, natscallout.Deps, func(error)) error {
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

'''+s[z:]
s=s.replace('''	return natslogin.Options{NATS: settings.Login.NATS, Registry: registry, Log: log, Program: programName}
''','''	options := natslogin.Options{NATS: settings.Login.NATS, Registry: registry, Log: log, Program: programName}
	if settings.Answers {
		options.Callout = calloutConnection
	}
	return options
''').replace('''	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
''','''	"github.com/sjawhar/envoy/internal/cipher/ends"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
''')
put(E+'program.go',s)
sub(E+'answering.go',
('''// decideBy says what the program decides by, and how look 1 gets a token of its own session.
func (a *answering) decideBy(deps natscallout.Deps, trade func(context.Context) (signIn, error)) {
	a.deps, a.answers = deps, newAnswers(a.settings.Login.NATS, a.login.Paths, deps, trade)
}

''',''),
('''	keys, database, session *look

	deps    natscallout.Deps
	answers *answers
''','''	keys, database, session *look
	// trade gets look 1 a token of lookSession. The answers are there once run knows what the program decides by.
	trade   func(context.Context) (signIn, error)
	answers *answers
'''),
('''		keys:     keysLook(settings.HubKeys, settings.Login.NATS),
''','''		keys:     keysLook(settings.HubKeys, settings.Login.NATS),
		trade:    brokerTrade(settings.CipherPublicURL, settings.CipherURL, settings.ExchangeTokenFile),
'''),
('''// run joins the hub's login once the looks let it, and answers until ctx ends. Then it leaves the login before anything that
// an answer needs goes away.
func (a *answering) run(ctx context.Context, failed func(error)) error {
''','''// run joins the hub's login once the looks let it, and answers by deps until ctx ends. Then it leaves the login before
// anything that an answer needs goes away.
func (a *answering) run(ctx context.Context, deps natscallout.Deps, failed func(error)) error {
	a.answers = newAnswers(a.settings.Login.NATS, a.login.Paths, deps, a.trade)
'''),
('a.sets.Start(ctx, a.login, a.deps, ','a.sets.Start(ctx, a.login, deps, '),
('by what the looks let the program join. look 2 counts','with what the looks let the program join. Look 2 counts'))
sub(E+'look_answers.go',
('func brokerTrade(public string, inner *url.URL, file string) func(context.Context) (signIn, error) {\n	return func(ctx context.Context) (signIn, error) {\n','func brokerTrade(public, inner, file string) func(context.Context) (signIn, error) {\n	return func(ctx context.Context) (signIn, error) {\n		address, err := url.Parse(inner)\n		if err != nil {\n			return signIn{}, err\n		}\n'),
('Transport: innerAddress{inner}','Transport: innerAddress{address}'))
sub(E+'looks_test.go',
('databaseLook(exampleDatabase, func() string { return *around.database.Load() }, reader, clock),','''databaseLook(exampleDatabase, func() string { return *around.database.Load() }, func(ctx context.Context) (string, error) {
					_, id, err := reader.Read(ctx, noToken)
					return id, err
				}),'''),
('newHealth(&natslogin.Sets{})','newHealth(&natslogin.Sets{}, nil)'),
('import (\n','import (\n	"context"\n'))
s=src(E+'looks_test.go').replace('health.ready()','health.check(t.Context())'); put(E+'looks_test.go',s)
s=src(E+'BUILD.bazel')
for a,c in (('    srcs = [\n        "contacts.go",\n','    srcs = [\n        "answering.go",\n        "contacts.go",\n        "fault.go",\n'),
 ('        "//packages/envoy/clock",\n','        "//packages/envoy/clock",\n        "//packages/envoy/httpoutage",\n'),
 ('        "//packages/envoy/internal/cipher/config",\n        "//packages/envoy/internal/cipher/identity/boot",\n','        "//packages/envoy/internal/cipher/config",\n        "//packages/envoy/internal/cipher/ends",\n        "//packages/envoy/internal/cipher/identity/boot",\n'),
 ('        "@com_github_jackc_pgx_v5//pgxpool",\n        "@com_github_nats_io_nats_go//:nats_go",\n','        "@com_github_jackc_pgx_v5//:pgx",\n        "@com_github_jackc_pgx_v5//pgxpool",\n        "@com_github_nats_io_nats_go//:nats_go",\n')):
    assert s.count(a)==1,(a,s.count(a)); s=s.replace(a,c)
put(E+'BUILD.bazel',s)
sub('packages/envoy/internal/cipher/natslogin/BUILD.bazel',('        "login.go",\n        "paths.go",\n','        "login.go",\n        "notes.go",\n        "paths.go",\n'))
C='packages/envoy/cmd/cipherd/'
sub(C+'main.go',('natslogin.NewCut(natslogin.CutOptions{Login: login})','natslogin.NewCut(natslogin.CutOptions{Login: login, Name: "envoy-broker-connection-cut"})'),
('''		fatal(callout.Start(ctx, login, deps, startCut, fatal))
''','''		fatal(callout.Start(ctx, login, deps, startCut, fatal))
		go login.KeepNotes(ctx, func() (holding []string) {
			if callout.Stood() {
				holding = append(holding, ends.NoteBroker)
			}
			if _, native := callout.Stands(); native {
				holding = append(holding, ends.NoteBrokerAtNewHub)
			}
			return holding
		})
'''))
sub(C+'ended_rights_copy_test.go',('natslogin.NewCut(natslogin.CutOptions{Login: login})','natslogin.NewCut(natslogin.CutOptions{Login: login, Name: "envoy-broker-connection-cut"})'))
s=src(C+'main.go'); a='	"github.com/sjawhar/envoy/internal/cipher/config"\n'; assert s.count(a)==1; put(C+'main.go',s.replace(a,a+'	"github.com/sjawhar/envoy/internal/cipher/ends"\n'))
import subprocess
p='docs/site/src/content/docs/broker/operate.md'; put(p,src(p))
r=subprocess.run(['patch','-s','--no-backup-if-mismatch',b+'b5/'+p,b+'tools/answer-settings-guide.diff'],capture_output=True,text=True); assert r.returncode==0,r.stdout+r.stderr
K='packages/envoy/internal/cipher/natscallout/testdata/mutants/nats-sets-lost-set-is-not-dialled-again.patch'
s=open(b+'p8/lost.patch').read(); a=' 	dial, err := bus.PrepareDial(loginName(as.connection, offered), settings.URLs, lookup, options...)\n'; assert s.count(a)==1
s=s.replace(a,' 	dial, err := bus.PrepareDial(loginName(cmp.Or(settings.Name, as.connection), offered), settings.URLs, lookup, options...)\n')
open(b+'p8/lost2.patch','w').write(s); put(K,s)
s=src(K); put(K,s.replace("@@ -230,9 +230,7 @@","@@ -232,9 +232,7 @@"))
