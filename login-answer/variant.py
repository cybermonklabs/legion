"""variant.py NAME: copy the files of files.txt to login-answer/NAME and put NAME's faults in them."""
import os, shutil, subprocess, sys
here = '/legion/scratch/tmp/impl/login-answer'
name = sys.argv[1]
root = f'{here}/{name}'
shutil.rmtree(root, ignore_errors=True)
files = open(f'{here}/files.txt').read().split()
for f in files:
    os.makedirs(os.path.dirname(f'{root}/{f}'), exist_ok=True)
    shutil.copy(f'{here}/../w-login/{f}', f'{root}/{f}')
E = 'packages/envoy/'
def sub(f, *pairs):
    p = f'{root}/{E}{f}'
    s = open(p).read()
    for a, b in pairs:
        assert s.count(a) == 1, (f, s.count(a), a)
        s = s.replace(a, b)
    open(p, 'w').write(s)
def base(f):
    s = subprocess.run(['git', '-C', f'{here}/../w-lossj', 'show', f'refs/keep/login2-base:{E}{f}'], check=True, capture_output=True).stdout
    open(f'{root}/{E}{f}', 'wb').write(s)
def patched(f):
    subprocess.run(['patch', '-p1', '-s', '--batch', '--forward', '--no-backup-if-mismatch', '-d', root, '-i', f'{root}/{E}{f}.patch'], check=True)
def red():
    sub('internal/cipher/oauthwire/login.go', ('''Login: LoginFacts{
		Path: answer.Path, Records: answer.Records, HoldPerson: answer.HoldPerson, Database: database,
	}}''', '''Login: LoginFacts{Database: database}}'''))
    sub('internal/cipher/oauthwire/oauthwire.go', ('''HoldPerson string `json:"-"`''', '''HoldPerson string `json:"hold_person,omitempty"`'''))
    sub('internal/ciphertoken/login.go',
        ('strconv.FormatInt(left.Milliseconds(), 10)', 'strconv.FormatInt(oauthwire.MaxLoginLeft.Milliseconds(), 10)'),
        ('if left < time.Millisecond {', 'if left < -time.Hour {'),
        ('[]error{ErrBrokerUnreachable, r.cause()}', '[]error{ErrBrokerUnreachable}'))
    sub('internal/cipher/logindb/logindb.go', ('''	return id, nil
}''', '''	return "one-id", nil
}'''))
    sub('internal/cipher/config/config.go', ('if err := cfg.loadNATSLoginAccount(getenv(natsLoginAccountSetting)); err != nil {', 'if err := cfg.loadNATSLoginAccount(""); err != nil {'))
    sub('internal/cipher/api/server.go', ('if deps.NATSLogin == nil && route.Pattern == natsLoginIntrospectPath {', 'if route.Pattern == natsLoginIntrospectPath {'))
    for f in ('decide.go', 'labels.go', 'size.go', 'BUILD.bazel'):
        base('internal/cipher/natscallout/' + f)
    sub('cmd/cipherd/login_database.go', ('	go l.learnID(ctx)\n', ''))
    base('cmd/cipher-refgen/testdata/refusals.json')
def red2():
    sub('internal/ciphertoken/login.go',
        ('strconv.FormatInt(left.Milliseconds(), 10)', 'strconv.FormatInt(oauthwire.MaxLoginLeft.Milliseconds(), 10)'),
        ('if left < time.Millisecond {', 'if left < -time.Hour {'))
    base('internal/cipher/natscallout/size.go')
    sub('cmd/cipherd/login_database.go', ('	go l.learnID(ctx)\n', ''))
def faults_a():
    sub('internal/cipher/oauthwire/login.go', ('''	return LoginIntrospection{Introspection: answer, Login''', '''	answer.Records.Registration = ""
	return LoginIntrospection{Introspection: answer, Login'''))
    sub('internal/cipher/api/handlers_nats_login.go', ('context.WithDeadline(r.Context(), began.Add(time.Duration(left)*time.Millisecond))', 'context.WithDeadline(r.Context(), began.Add(oauthwire.MaxLoginLeft))'))
    sub('internal/cipher/api/routes_table.go', ('accountAuth(readsForTheHubsLogin, (*server).introspectForTheHubsLogin)', 'accountAuth(readsTokensBack, (*server).introspectForTheHubsLogin)'))
    sub('internal/ciphertoken/login.go', ('[]error{ErrBrokerUnreachable, r.cause()}', '[]error{ErrBrokerUnreachable}'))
    patched('internal/ciphertoken/testdata/mutants/nats-loss-introspection-redirect-followed')
    patched('internal/cipher/natscallout/testdata/mutants/nats-daemon-projects-not-given-to-the-auth-service')
def faults_d():
    sub('internal/cipher/api/handlers_nats_login.go', ('context.WithDeadline(r.Context(), began.Add(time.Duration(left)*time.Millisecond))', 'context.WithDeadline(r.Context(), began.Add(oauthwire.MaxLoginLeft))'))
    sub('cmd/cipherd/main.go', ('NATSLogin:    &api.NATSLogin{Introspect: introspect, Database: login.readID},', '''NATSLogin: &api.NATSLogin{Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
			return provider.IntrospectReading(ctx, token, cfg.NATSLoginAccount, func(error) {})
		}, Database: login.readID},'''))
def faults_c():
    patched('internal/cipher/oauth/testdata/mutants/nats-session-path-member-asked-again-at-the-sign-in')
def faults_b():
    sub('internal/cipher/api/limits.go', ('needs == readsTokensBack || needs == readsForTheHubsLogin', 'needs == readsTokensBack'))
    sub('cmd/cipherd/main.go', ('NATSLogin:    &api.NATSLogin{Introspect: introspect, Database: login.readID},', '''NATSLogin: &api.NATSLogin{Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
			return provider.IntrospectReading(ctx, token, cfg.NATSLoginAccount, func(error) {})
		}, Database: login.readID},'''))
    patched('internal/cipher/natscallout/testdata/mutants/nats-session-path-native-with-the-rights-of-the-role-calls')
{'red': red, 'red2': red2, 'faults_a': faults_a, 'faults_b': faults_b, 'faults_c': faults_c, 'faults_d': faults_d}[name]()
for f in files:
    if f.endswith('.go'):
        subprocess.run(['gofmt', '-w', f'{root}/{f}'], check=True)
