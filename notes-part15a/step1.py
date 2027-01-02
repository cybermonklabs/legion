"""Step 1 of part 15 A: one service, one or two sets of keys. Edits the tree of a2296efca1f7."""
import re, subprocess
P = 'packages/envoy/internal/cipher/natscallout/'
R = '/legion/scratch/tmp/impl/part15a/tree/' + P


def edit(name, pairs):
    text = open(R + name).read()
    for old, new in pairs:
        assert text.count(old) == 1, (name, text.count(old), old[:100])
        text = text.replace(old, new)
    open(R + name, 'w').write(text)


# hub_login.go keeps the keys and the one connection; the service's own methods stay in login.go.
text = open(R + 'hub_login.go').read()
text = text[:text.index('func joinedState(')]
text = text.replace('''import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
''', '''import (
	"context"
	"fmt"
''')
text = text.replace('''type hubLogin struct {
	next    bool
	hub     *natsHub
''', '''type hubLogin struct {
	next    bool
	keys    string
	hub     *natsHub
''')
open(R + 'hub_login.go', 'w').write(text.rstrip('\n') + '\n')

login = open(R + 'login.go').read()
start = login.index('// LoginState is what the hub last answered the service. It reads a refused key')
end = login.index('func levelList(levels []int) string')
login = login[:start] + '''// LoginState is what the hub last answered the service. With two sets of keys it is the higher level of their
// connections, and refused only while neither holds a queue.
func (s *Service) LoginState() LoginState {
	return joined(s.logins, (*hubLogin).state)
}

func joined(logins []*hubLogin, state func(*hubLogin) LoginState) LoginState {
	all := LoginState{Level: noLevel}
	for _, login := range logins {
		one := state(login)
		all.Level, all.Refused = max(all.Level, one.Level), all.Refused || one.Refused
	}
	all.Refused = all.Refused && all.Level == noLevel
	return all
}

// LoginReady is ErrLoginPending or ErrLoginRefused while the process that runs the service has not yet
// been healthy, and nil for good after that: the same process serves tokens, which a refusal of the hub
// does not end. One of two sets of keys is enough, so ErrLoginRefused says that the hub refuses both.
func (s *Service) LoginReady() error {
	now, answer := s.clock.Now(), ErrLoginRefused
	for _, login := range s.logins {
		err := login.status.ready(now, login.hub.refusedKey())
		if err == nil {
			return nil
		}
		if errors.Is(err, ErrLoginPending) {
			answer = err
		}
	}
	return answer
}

// HoldsQueue reports whether the service holds a queue of the hub now by its next keys, or by its first ones.
func (s *Service) HoldsQueue(next bool) bool {
	return slices.ContainsFunc(s.logins, func(login *hubLogin) bool { return login.next == next && login.state().Level != noLevel })
}

// Ready is Answering's error.
func (s *Service) Ready(ctx context.Context) error {
	_, err := s.Answering(ctx)
	return err
}

// Answering returns the level once the hub that the service is connected to has accepted its queue and
// gives the service each request once: it holds no other queue then. It returns the error of a connection
// that cannot be set up at all, which no later try mends. Of two connections it waits for the first.
func (s *Service) Answering(ctx context.Context) (level int, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type answer struct {
		level int
		err   error
	}
	answers := make(chan answer, len(s.logins))
	for _, login := range s.logins {
		go func() {
			level, err := login.answering(ctx)
			answers <- answer{level, err}
		}()
	}
	for range s.logins {
		answer := <-answers
		if answer.err == nil {
			return answer.level, nil
		}
		if err == nil {
			err = answer.err
		}
	}
	return noLevel, err
}

func (s *Service) takeLoginAnswer(login *hubLogin, answer loginAnswer) {
	s.gauging.Lock()
	defer s.gauging.Unlock()
	login.status.take(answer)
	s.answer.deps.Metrics.login(joined(s.logins, func(login *hubLogin) LoginState {
		state, _, _ := login.status.read()
		return state
	}))
}

// reportLogin tells of a refusal as an error only where no other set of keys can still hold a queue.
func (s *Service) reportLogin() {
	for _, login := range s.logins {
		fields := []any{"levels", levelList(s.offered)}
		if len(s.logins) > 1 {
			fields = append(fields, "keys", login.keys)
		}
		unrefused := slices.ContainsFunc(s.logins, func(other *hubLogin) bool { return other != login && !other.state().Refused })
		for _, answer := range login.status.takeUnlogged() {
			level, message, said := slog.LevelInfo, "natscallout: the hub accepted the NATS auth service", []any{"accepted_level", answer.level}
			if answer.refuse != "" {
				said = []any{"detail", answer.refuse}
				switch {
				case !unrefused:
					level, message = slog.LevelError, "natscallout: the hub refused the NATS auth service, which answers no client until the hub accepts it"
				case login.next && answer.refuse == refusedKey:
					message = "natscallout: the hub doesn't know the next keys yet"
				default:
					message = "natscallout: the hub refused one of the auth service's two sets of keys"
				}
			}
			s.answer.logAt(level, message, append(said, fields...)...)
		}
	}
}

''' + login[end:]
open(R + 'login.go', 'w').write(login)

edit('level.go', [
    ('''	"encoding/json"
	"slices"
''', '''	"encoding/json"
	"slices"
	"strings"
'''),
    ('''func loginName(levels []int) string {
	return natslevel.OfferName(connectionName, slices.Min(levels), slices.Max(levels))
}
''', '''func loginName(keys []string, levels []int) string {
	return natslevel.OfferName(connectionName+" keys="+strings.Join(keys, ","), slices.Min(levels), slices.Max(levels))
}
'''),
])

edit('drops.go', [
    ('''	if dropped := s.hub.countDropped(); dropped > d.subDropped {
''', '''	dropped := 0
	for _, login := range s.logins {
		dropped += login.hub.countDropped()
	}
	if dropped > d.subDropped {
'''),
])

edit('callout.go', [
    ('''	WakeReaders []string
	replica     *replicaSettings
}
''', '''	WakeReaders []string
	// Next is a second set of keys beside SeedFile, IssuerSeedFile and XKeySeedFile, for the time in which
	// some servers of the hub know the one and some the other. The service keeps a connection with each.
	Next    *Keys
	replica *replicaSettings
}
'''),
    ('''	hub                  *natsHub
	login                *loginStatus
	offered              []int
	stopLogin            context.CancelFunc
	loginStopped         chan struct{}
''', '''	logins               []*hubLogin
	gauging              sync.Mutex
	offered              []int
'''),
    ('''	issuerPair, err := config.ReadSeedFile("BROKER_NATS_ISSUER_SEED_FILE", settings.IssuerSeedFile, nkeys.PrefixByteAccount)
	if err != nil {
		return nil, err
	}
	issuer, err := newIssuerKey(issuerPair)
	if err != nil {
		return nil, fmt.Errorf("natscallout: BROKER_NATS_ISSUER_SEED_FILE: %w", err)
	}
	if deps.ClickHouseIssuer == issuer.public {
		return nil, errors.New("natscallout: BROKER_NATS_CLICKHOUSE_ISSUER is the public key of BROKER_NATS_ISSUER_SEED_FILE's seed, which signs every answer; name the key whose seed the deployment holds for ClickHouse's JWTs")
	}
	curvePair, err := config.ReadSeedFile("BROKER_NATS_XKEY_SEED_FILE", settings.XKeySeedFile, nkeys.PrefixByteCurve)
	if err != nil {
		return nil, err
	}
	xkey, err := newCurveKey(curvePair)
	if err != nil {
		return nil, fmt.Errorf("natscallout: BROKER_NATS_XKEY_SEED_FILE: %w", err)
	}
	if _, err := config.ReadSeedFile("BROKER_NATS_SEED_FILE", settings.SeedFile, nkeys.PrefixByteUser); err != nil {
		return nil, err
	}
''', '''	sets := settings.keySets()
	keys, shown := make([]loginKeys, len(sets)), make([]string, len(sets))
	for i, set := range sets {
		if keys[i], err = set.read(deps.ClickHouseIssuer); err != nil {
			return nil, err
		}
		shown[i] = keys[i].shown
	}
'''),
    ('''	lookup := func(name string) (string, bool) {
		switch name {
		case "NATS_NKEY_SEED_FILE":
			return settings.SeedFile, true
		case bus.AllowRemoteEnvVar:
			return "1", true
		}
		return "", false
	}
	offered''', '''	offered'''),
    ('''slices.Max(offered), issuer, xkey, account); err != nil {''', '''slices.Max(offered), keys[0].issuer, keys[0].xkey, account); err != nil {'''),
    ('''	hub := newNATSHub(rs.maxWaiting+rs.maxRefusing+1, clk)
	options := []bus.DialOption{bus.WithConnectInBackground(), bus.WithSilentCutDetection(), bus.WithRefusedSubscriptions(), bus.WithConnectionChanges(hub.hear)}
	if rs.redialWait != nil {
		options = append(options, bus.WithRedialWait(rs.redialWait))
	}
	dial, err := bus.PrepareDial(loginName(offered), settings.URLs, lookup, options...)
	if err != nil {
		return nil, connectError(settings, err)
	}
	s := &Service{
		hub:   hub,
		clock: clk,
		answer: &answerer{issuer: issuer, xkey: xkey, account: account,''', '''	logins, dials := make([]*hubLogin, len(sets)), make([]func() (*nats.Conn, error), len(sets))
	for i, set := range sets {
		login := &hubLogin{next: i > 0, keys: shown[i], hub: newNATSHub(rs.maxWaiting+rs.maxRefusing+1, clk), status: newLoginStatus(clk.Now())}
		options := []bus.DialOption{bus.WithConnectInBackground(), bus.WithSilentCutDetection(), bus.WithRefusedSubscriptions(), bus.WithConnectionChanges(login.hub.hear)}
		if rs.redialWait != nil {
			options = append(options, bus.WithRedialWait(rs.redialWait))
		}
		if dials[i], err = bus.PrepareDial(loginName(shown, offered), settings.URLs, set.lookup, options...); err != nil {
			return nil, connectError(settings, err)
		}
		logins[i] = login
	}
	s := &Service{
		logins: logins,
		clock:  clk,
		answer: &answerer{keys: keys, account: account,'''),
    ('''		login:        newLoginStatus(clk.Now()),
		offered:      offered,
		loginStopped: make(chan struct{}),
		slots:        make(chan struct{}, rs.slots),
		commits:      make(chan struct{}, rs.commits),
		done:         make(chan struct{}),
		beaten:       make(chan struct{}),
		counted:      make(chan struct{}),
		stopReport:   make(chan struct{}),
		reported:     make(chan struct{}),
		settings:     rs,
''', '''		offered:    offered,
		slots:      make(chan struct{}, rs.slots),
		commits:    make(chan struct{}, rs.commits),
		done:       make(chan struct{}),
		beaten:     make(chan struct{}),
		counted:    make(chan struct{}),
		stopReport: make(chan struct{}),
		reported:   make(chan struct{}),
		settings:   rs,
'''),
    ('''	hub.start(func() (*nats.Conn, error) {
		conn, err := dial()
		if err != nil {
			return nil, connectError(settings, err)
		}
		return conn, nil
	}, s.deliver)
	ctx, stopLogin := context.WithCancel(context.Background())
	s.stopLogin = stopLogin
	go func() {
		defer close(s.loginStopped)
		(&loginLoop{hub: hub, offered: offered, now: clk.Now, report: s.takeLoginAnswer}).run(ctx)
	}()
''', '''	for i, login := range logins {
		login.hub.start(func() (*nats.Conn, error) {
			conn, err := dials[i]()
			if err != nil {
				return nil, connectError(settings, err)
			}
			return conn, nil
		}, s.deliver)
		login.follow(&loginLoop{hub: login.hub, offered: offered, now: clk.Now, report: func(answer loginAnswer) { s.takeLoginAnswer(login, answer) }})
	}
'''),
    ('''	s.hub.leave(func() {
		s.stopLogin()
		<-s.loginStopped
	})
	s.wait.Wait()
''', '''	var leaving sync.WaitGroup
	for _, login := range s.logins {
		leaving.Go(login.leave)
	}
	leaving.Wait()
	s.wait.Wait()
'''),
    ('''	s.hub.close()
}
''', '''	for _, login := range s.logins {
		login.hub.close()
	}
}
'''),
    ('''	issuer, xkey                nkeys.KeyPair
	account                     string
''', '''	keys                        []loginKeys
	account                     string
'''),
    ('''func (a *answerer) answer(msg *nats.Msg, received receipt, settle settle) {
	serverXKey := msg.Header.Get(serverXKeyHeader)
	data := msg.Data
	if serverXKey != "" {
		opened, err := a.xkey.Open(data, serverXKey)
		if err != nil {
''', '''func (a *answerer) open(sealed []byte, server string) (opened []byte, by loginKeys, err error) {
	for _, by = range a.keys {
		if opened, err = by.xkey.Open(sealed, server); err == nil {
			return opened, by, nil
		}
	}
	return nil, by, err
}

func (a *answerer) answer(msg *nats.Msg, received receipt, settle settle) {
	serverXKey := msg.Header.Get(serverXKeyHeader)
	data, by := msg.Data, a.keys[0]
	if serverXKey != "" {
		opened, opener, err := a.open(data, serverXKey)
		if err != nil {
'''),
    ('''		data = opened
	}
''', '''		data, by = opened, opener
	}
'''),
    ('''	kind := credentialKind(req)
	var decision Decision
''', '''	kind := credentialKind(req)
	if serverXKey != "" && slices.ContainsFunc(a.keys, func(own loginKeys) bool { return own.user == claims.ConnectOptions.Nkey }) {
		refused := refuse(labelOwnKey, "the hub does not know this key of the auth service")
		a.send(msg, req, nil, refused, by, serverXKey)
		a.deps.Metrics.record(kind, refused, a.clock.Now().Sub(received.at))
		return
	}
	var decision Decision
'''),
    ('''	sent := a.send(msg, req, user, refused, serverXKey)
''', '''	sent := a.send(msg, req, user, refused, by, serverXKey)
'''),
    ('''func (a *answerer) send(msg *nats.Msg, req Request, user *jwt.UserClaims, refused *Refusal, serverXKey string) bool {
	encoded, err := sign(a.issuer, req, user, refused)
''', '''func (a *answerer) send(msg *nats.Msg, req Request, user *jwt.UserClaims, refused *Refusal, by loginKeys, serverXKey string) bool {
	encoded, err := sign(by.issuer, req, user, refused)
'''),
    ('''		if out, err = a.xkey.Seal(out, serverXKey); err != nil {
''', '''		if out, err = by.xkey.Seal(out, serverXKey); err != nil {
'''),
])

# hub_login.go: what start moved there, and one type for the keys
edit('hub_login.go', [
    ('''type answerKeys struct{ issuer, xkey nkeys.KeyPair }

type loginKeys struct {
	answerKeys
	user  string
	shown string
}

const shownKeyLength = 8
''', '''type loginKeys struct {
	issuer, xkey nkeys.KeyPair
	user, shown  string
}

const shownKeyLength = 8

const labelOwnKey = "own_key"

func (k Keys) lookup(name string) (value string, set bool) {
	switch name {
	case "NATS_NKEY_SEED_FILE":
		return k.SeedFile, true
	case bus.AllowRemoteEnvVar:
		return "1", true
	}
	return "", false
}
'''),
    ('''	return loginKeys{answerKeys: answerKeys{issuer: issuer, xkey: xkey}, user: user, shown''', '''	return loginKeys{issuer: issuer, xkey: xkey, user: user, shown'''),
    ('''	"github.com/sjawhar/envoy/internal/cipher/config"
)
''', '''	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
)
'''),
])

# The tests that reach into a service or build one by hand
for name in ('level_hub_test.go', 'login_test.go', 'login_cluster_test.go', 'queue_test.go', 'report_test.go', 'decision_log_test.go'):
    text = open(R + name).read()
    text = re.sub(r'login: newLoginStatus\(([^()]*(?:\(\))?)\), hub: (hub|newNATSHub\(1, clock\.Real\(\)\))\}', r'logins: []*hubLogin{{hub: \2, status: newLoginStatus(\1)}}}', text)
    text = re.sub(r'&Service\{hub: newNATSHub\(1, fake\), login: newLoginStatus\(fake\.Now\(\)\), clock: fake\}', r'&Service{logins: []*hubLogin{{hub: newNATSHub(1, fake), status: newLoginStatus(fake.Now())}}, clock: fake}', text)
    text = re.sub(r'\b(service|late)\.hub\b', r'\1.logins[0].hub', text)
    text = text.replace('service.login.take(', 'service.logins[0].status.take(')
    text = text.replace('report: service.takeLoginAnswer}', 'report: func(answer loginAnswer) { service.takeLoginAnswer(service.logins[0], answer) }}')
    text = text.replace('service.answer.xkey = ', 'service.answer.keys[0].xkey = ')
    text = text.replace('issuer: s.issuer, xkey: s.xkey, account:', 'keys: []loginKeys{{issuer: s.issuer, xkey: s.xkey}}, account:')
    open(R + name, 'w').write(text)
edit('level_hub_test.go', [
    ('"envoy-broker-callout levels=0-1", loginName(offered(', '"envoy-broker-callout keys=AAAAAAAA levels=0-1", loginName([]string{"AAAAAAAA"}, offered('),
    ('"envoy-broker-callout levels=0-2", loginName(offered(', '"envoy-broker-callout keys=AAAAAAAA,BBBBBBBB levels=0-2", loginName([]string{"AAAAAAAA", "BBBBBBBB"}, offered('),
])
edit('login_cluster_test.go', [
    ('''fmt.Sprintf("envoy-broker-callout levels=0-%d", natslevel.Newest())''', '''fmt.Sprintf("envoy-broker-callout keys=%s levels=0-%d", files.keys.IssuerPublic[:8], natslevel.Newest())'''),
])
