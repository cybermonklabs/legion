import sys; sys.path.insert(0,'/legion/scratch/tmp/impl/judge-prog/tools')
from b5lib import *
E='packages/envoy/internal/envoylogin/'
# the looks of one round, for pass and for the tests
sub(E+'looks.go',('''	said := make(map[int]string)
	for {
		var failed []error
		for _, look := range looks {
			cause := look.make(ctx, clock)
			if cause == nil {
				continue
			}
			failed = append(failed, &lookFailed{look.number, cause})
			if why := cause.Error(); why != said[look.number] && ctx.Err() == nil {
				log.Error("envoy-login: a look failed, and the program stays out of the hub's login until it passes", "look", look.number, "error", why)
				said[look.number] = why
			}
		}
		health.waitFor(errors.Join(failed...))
''','''	said := make(map[int]string)
	for {
		failed := lookOnce(ctx, looks, clock)
		for _, err := range failed {
			var look *lookFailed
			if why := err.Error(); errors.As(err, &look) && why != said[look.number] && ctx.Err() == nil {
				log.Error("envoy-login: a look failed, and the program stays out of the hub's login until it passes", "look", look.number, "error", look.cause)
				said[look.number] = why
			}
		}
		health.waitFor(errors.Join(failed...))
'''),
('''// pass makes looks until''','''// lookOnce makes each look once, and answers a *lookFailed for each that keeps the program out.
func lookOnce(ctx context.Context, looks []*look, clock clock.Clock) []error {
	var failed []error
	for _, look := range looks {
		if cause := look.make(ctx, clock); cause != nil {
			failed = append(failed, &lookFailed{look.number, cause})
		}
	}
	return failed
}

// pass makes looks until'''))
# look_answers_test: the stand takes the place of answersOf
s=src(E+'look_answers_test.go')
a=s.index('// answersOf are the answers')
s=s[:a].rstrip()+'\n'
s=s.replace('asked := answersOf(t, row.settings, row.told, row.onlyReads)','''s := newCopyStand(t, row.settings)
			s.told.Store(&row.told)
			var onlyReads []func(map[string]string)
			if row.onlyReads {
				onlyReads = append(onlyReads, readingOnly)
			}
			asked := s.copy(t, onlyReads...).answers''')
i=s.index('import ('); j=s.index(')\n',i)
s=s[:i]+'''import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
'''+s[j:]
import re
s,n=re.subn(r'\tstartsOnNative := map\[string\]string\{[^\n]*\n','',s); assert n==1
s=s.replace('onLegacy, onNative, untold := ','onLegacy, onNative, notTold := ').replace('told: untold','told: notTold')
put(E+'look_answers_test.go',s)
put(E+'copy_stand_test.go','''package envoylogin

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const lookToken = "access-token-of-the-look"

// copyStand is a database with the login's tables, and a broker that answers the question of the hub's login alone. The
// copies of the program that stand on it are in this process.
type copyStand struct {
	given    map[string]string
	database string
	pool     *pgxpool.Pool
	keys     testnats.CalloutKeys
	// told is what the broker's token for the look's session says of its path.
	told   atomic.Pointer[sessionpath.Told]
	broker atomic.Pointer[http.HandlerFunc]
	signed *ecdsa.PrivateKey
	thumb  string
}

func newCopyStand(t *testing.T, more map[string]string) *copyStand {
	t.Helper()
	s := &copyStand{given: exampleSettings(t), keys: testnats.NewCalloutKeys(t)}
	s.told.Store(&sessionpath.Told{Path: sessionpath.Legacy})
	dir := t.TempDir()
	require.NoError(t, s.keys.WriteSeeds(dir))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "token"), []byte("token-of-the-account"), 0o600))
	maps.Copy(s.given, map[string]string{
		"ENVOY_LOGIN_MODE": "answer", "ENVOY_LOGIN_CIPHER_PUBLIC_URL": "https://broker.example",
		"ENVOY_LOGIN_EXCHANGE_TOKEN_FILE": filepath.Join(dir, "token"), "ENVOY_LOGIN_CIPHER_TOKEN_FILE": filepath.Join(dir, "token"),
		"NATS_SERVICE_TOKEN_FILE": filepath.Join(dir, "token"),
		"BROKER_NATS_SEED_FILE":   filepath.Join(dir, "service.seed"), "BROKER_NATS_ISSUER_SEED_FILE": filepath.Join(dir, "issuer.seed"),
		"BROKER_NATS_XKEY_SEED_FILE": filepath.Join(dir, "xkey.seed"),
		"ENVOY_LOGIN_HUB_KEYS":       "user=" + s.keys.ServicePublic + ",issuer=" + s.keys.IssuerPublic + ",xkey=" + s.keys.XKeyPublic,
		"ENVOY_LOGIN_WITHOUT_CUT":    "true", "BROKER_NATS_LOGIN_DATABASE_URL": storetest.DatabaseURL(t),
	})
	maps.Copy(s.given, more)
	if s.given["BROKER_NATS_SERVER_NAMES"] != "" {
		delete(s.given, "ENVOY_LOGIN_WITHOUT_CUT")
	}
	var id bytes.Buffer
	require.NoError(t, Migrate(t.Context(), from(s.given), &id))
	s.database = strings.TrimSpace(id.String())
	s.given["ENVOY_LOGIN_DATABASE_ID"] = s.database
	var err error
	s.pool, err = pgxpool.New(t.Context(), s.given["BROKER_NATS_LOGIN_DATABASE_URL"])
	require.NoError(t, err)
	t.Cleanup(s.pool.Close)

	s.signed, err = proof.NewKey()
	require.NoError(t, err)
	sum, err := (&jose.JSONWebKey{Key: s.signed.Public()}).Thumbprint(crypto.SHA256)
	require.NoError(t, err)
	s.thumb = base64.RawURLEncoding.EncodeToString(sum)
	s.answer(s.naming(s.database))
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*s.broker.Load())(w, r) }))
	t.Cleanup(broker.Close)
	s.given["ENVOY_LOGIN_CIPHER_URL"] = broker.URL
	return s
}

// answer has the broker answer each question by handler from now on.
func (s *copyStand) answer(handler http.HandlerFunc) { s.broker.Store(&handler) }

// naming is a broker that knows the look's token, and names database as the login's.
func (s *copyStand) naming(database string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		answer := oauthwire.Introspection{}
		if r.PostFormValue("token") == lookToken {
			answer = s.introspection(lookSession)
		}
		_ = json.NewEncoder(w).Encode(oauthwire.ForLogin(answer, database))
	}
}

func refusing(status int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "{}", status) }
}

func after(wait time.Duration, answer http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		time.Sleep(wait)
		answer(w, r)
	}
}

func (s *copyStand) introspection(session string) oauthwire.Introspection {
	authority, err := native.EncodeTokenAnswer(native.TokenAnswer{Scope: oauthwire.ProjectScopePublic, OnBehalfOf: "service:" + lookAccount})
	if err != nil {
		panic(err)
	}
	told := s.told.Load()
	return oauthwire.Introspection{
		Active: true, Session: session, Service: lookAccount, ClientID: ciphertoken.ExchangeClientID, ProjectScope: oauthwire.ProjectScopePublic,
		Thumbprint: s.thumb, ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)), Authority: authority,
		Path: oauthwire.SessionPath{Path: string(told.Path), Problem: string(told.Problem), Programs: []string{"legacy", "native"}},
	}
}

// trade signs in with the token of the look's session.
func (s *copyStand) trade(context.Context) (signIn, error) {
	const nonce = "a-nonce"
	signature, err := cipherclient.ConnectionProof(s.signed, lookToken, nonce)
	return signIn{token: lookToken, nonce: nonce, signature: base64.RawURLEncoding.EncodeToString([]byte(signature)), told: *s.told.Load()}, err
}

// passedBefore stores that a copy with the stand's address of the broker passed every look long ago.
func (s *copyStand) passedBefore(t *testing.T) {
	t.Helper()
	s.exec(t, `insert into login_contacts (broker_url, answered_at, passed_at) values ($1, now() - interval '1 day', now() - interval '1 day')`, s.given["ENVOY_LOGIN_CIPHER_URL"])
}

// wrote stores that a copy wrote note so long ago.
func (s *copyStand) wrote(t *testing.T, note string, ago time.Duration) {
	t.Helper()
	s.exec(t, `insert into nats_cut_looks (part, done_at) values ($1, clock_timestamp() - $2::interval) on conflict (part) do update set done_at = excluded.done_at`, note, ago)
}

func (s *copyStand) exec(t *testing.T, statement string, values ...any) {
	t.Helper()
	_, err := s.pool.Exec(t.Context(), statement, values...)
	require.NoError(t, err)
}

// notes are the notes of the login that stand in the database, without those of the cut.
func (s *copyStand) notes(t *testing.T) []string {
	t.Helper()
	var notes []string
	require.NoError(t, s.pool.QueryRow(t.Context(), `select array_agg(part order by part) from nats_cut_looks where part like 'login-%'`).Scan(&notes))
	return notes
}

// testCopy is a copy of the program on a copyStand.
type testCopy struct {
	*answering
	registry *metrics.Registry
	logs     *logtest.Buffer
	deps     natscallout.Deps
}

func readingOnly(given map[string]string) {
	address, err := url.Parse(given["BROKER_NATS_LOGIN_DATABASE_URL"])
	if err != nil {
		panic(err)
	}
	query := address.Query()
	query.Set("default_transaction_read_only", "on")
	address.RawQuery = query.Encode()
	given["BROKER_NATS_LOGIN_DATABASE_URL"] = address.String()
}

func (s *copyStand) copy(t *testing.T, changes ...func(map[string]string)) *testCopy {
	t.Helper()
	return s.copyAt(t, clock.Real(), changes...)
}

func (s *copyStand) copyAt(t *testing.T, clock clock.Clock, changes ...func(map[string]string)) *testCopy {
	t.Helper()
	given := maps.Clone(s.given)
	for _, change := range changes {
		change(given)
	}
	settings, err := Load(from(given))
	require.NoError(t, err)
	c := &testCopy{registry: metrics.New(), logs: &logtest.Buffer{}}
	log := slog.New(slog.NewTextHandler(c.logs, nil))
	open := natslogin.OpenToAnswer
	if !settings.Answers {
		open = natslogin.OpenToJudge
	}
	login, err := open(t.Context(), loginOptions(settings, c.registry, log))
	require.NoError(t, err)
	t.Cleanup(login.Close)
	require.NoError(t, login.Database.Start(t.Context()))
	require.Eventually(t, func() bool { return login.Database.KnownID() != "" }, 10*time.Second, 10*time.Millisecond, "the id of the login's database")
	reader, err := ciphertoken.NewLoginReader(settings.CipherURL, ciphertoken.NewAccountToken(cipherTokenFileSetting, settings.CipherTokenFile), nil, clock)
	require.NoError(t, err)
	sets := &natslogin.Sets{}
	health := newHealth(sets, func(ctx context.Context) (bool, error) { return fresh(ctx, login.Notes(), ends.NoteProgramAtHub) })
	c.answering = newAnswering(settings, login, sets, health, reader, c.registry, clock, log)
	c.trade = s.trade
	c.deps = natscallout.Deps{
		Introspect: introspect(reader, login.Metrics),
		ServiceToken: func(context.Context, string) (identity.Caller, error) {
			return identity.Caller{Account: identity.Account{Kind: kubernetes.Kind, Address: lookAccount}, IssuedAt: time.Now(), Expiry: time.Now().Add(time.Hour)}, nil
		},
		Paths: login.Paths.AtTheHub, NativeGrant: natsgrant.NativeSession, Lists: login.Paths.HoldList, Label: login.Database.Label,
		LetsIn: settings.Login.NATS.PathsLetIn, Metrics: login.Metrics, Log: log, Program: programName,
	}
	c.answers = newAnswers(settings.Login.NATS, login.Paths, c.deps, c.trade)
	return c
}

// looksOnce makes one round of looks, and answers why each that keeps the copy out does.
func (c *testCopy) looksOnce(ctx context.Context) []error { return lookOnce(ctx, c.looks(), c.clock) }

// requireSeries holds what envoy_login_look_failed shows of looks 1 and 2.
func (c *testCopy) requireSeries(t *testing.T, look1, look2 int, why string) {
	t.Helper()
	answer := httptest.NewRecorder()
	c.registry.Handler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for look, want := range map[string]int{"1": look1, "2": look2} {
		require.Contains(t, answer.Body.String(), "envoy_login_look_failed{look=\\""+look+"\\"} "+string(rune('0'+want))+"\\n", why)
	}
}

// start runs the copy until the test or stop ends it.
func (c *testCopy) start(t *testing.T) (stop func()) {
	t.Helper()
	ctx, end := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() {
		ended <- c.run(ctx, c.deps, func(err error) { t.Errorf("the copy cannot go on: %v", err) })
	}()
	stop = sync.OnceFunc(func() {
		end()
		<-ended
	})
	t.Cleanup(stop)
	return stop
}
''')
s=src(E+'copy_stand_test.go')
for a,c in (('		time.Sleep(wait)\n','		testwait.Pause(wait)\n'),
 ('	require.Eventually(t, func() bool { return login.Database.KnownID() != "" }, 10*time.Second, 10*time.Millisecond, "the id of the login\'s database")\n','	testwait.Eventually(t, "the id of the login\'s database", func() bool { return login.Database.KnownID() != "" })\n'),
 ('	"github.com/sjawhar/envoy/internal/testnats"\n','	"github.com/sjawhar/envoy/internal/testnats"\n	"github.com/sjawhar/envoy/internal/testwait"\n')):
    assert s.count(a)==1,a; s=s.replace(a,c)
put(E+'copy_stand_test.go',s)
put(E+'answering_test.go','''package envoylogin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	startsOnNative = map[string]string{"BROKER_NATS_SESSION_PROFILES": "legacy,native", "BROKER_NATS_NEW_SESSION_PATH": "native", "BROKER_NATS_NATIVE_INSTALL": "example 1.2.3"}
	untold         = &sessionpath.Told{Problem: sessionpath.TryAgain}
)

// failedLooks are the numbers of the looks that keep a copy out.
func failedLooks(t *testing.T, failed []error) []int {
	t.Helper()
	var numbers []int
	for _, err := range failed {
		var look *lookFailed
		require.ErrorAs(t, err, &look)
		numbers = append(numbers, look.number)
	}
	return numbers
}

func setting(name, value string) func(map[string]string) {
	return func(given map[string]string) { given[name] = value }
}

func TestACopyPassesOnlyWithItsLooksRight(t *testing.T) {
	t.Parallel()
	otherKey := newSeedFile(t, nkeys.PrefixByteAccount)
	for name, row := range map[string]struct {
		change func(map[string]string)
		broker func(*copyStand) http.HandlerFunc
		deps   func(*natscallout.Deps)
		failed []int
		says   string
	}{
		"all right":                       {},
		"another key for signing":         {change: setting("BROKER_NATS_ISSUER_SEED_FILE", otherKey.path), failed: []int{3}, says: errOtherKeys.Error()},
		"a database that is not the one":  {change: setting("ENVOY_LOGIN_DATABASE_ID", anotherDatabase), failed: []int{2}, says: errOtherDatabase.Error()},
		"the broker has another database": {broker: func(s *copyStand) http.HandlerFunc { return s.naming(anotherDatabase) }, failed: []int{2}, says: errBrokersOtherDatabase.Error()},
		"a database user who only reads":  {change: readingOnly, failed: []int{2, 1}, says: "read-only transaction"},
		"the token of no session": {deps: func(deps *natscallout.Deps) {
			deps.Introspect = func(context.Context, string) (oauthwire.Introspection, error) { return oauthwire.Introspection{}, nil }
		}, failed: []int{1}, says: "token not live"},
		"no check of a service's token": {deps: func(deps *natscallout.Deps) {
			deps.ServiceToken = func(context.Context, string) (identity.Caller, error) { return identity.Caller{}, errors.New("no key") }
		}, failed: []int{1}, says: "service token not verified"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newCopyStand(t, nil)
			s.passedBefore(t)
			require.Empty(t, s.copy(t).looksOnce(t.Context()), "a right copy before it")
			if row.broker != nil {
				s.answer(row.broker(s))
			}
			c := s.copy(t, func(given map[string]string) {
				if row.change != nil {
					row.change(given)
				}
			})
			if row.deps != nil {
				row.deps(&c.deps)
				c.answers = newAnswers(c.settings.Login.NATS, c.login.Paths, c.deps, c.trade)
			}
			for range 2 {
				failed := c.looksOnce(t.Context())
				require.Equal(t, row.failed, failedLooks(t, failed))
				if row.says != "" {
					require.ErrorContains(t, failed[len(failed)-1], row.says)
				}
			}
		})
	}
}

func TestTheLookFindsThePathThatCipherCannot(t *testing.T) {
	t.Parallel()
	s := newCopyStand(t, startsOnNative)
	s.told.Store(untold)
	c := s.copy(t)
	require.Empty(t, c.looksOnce(t.Context()))
	c.tellPassed(t.Context())
	c.requireSeries(t, 1, 0, "no token of the broker's has named a path")
	known, err := c.contacts.known(t.Context())
	require.NoError(t, err)
	require.True(t, known, "the broker took part in every look")
	var path string
	require.NoError(t, s.pool.QueryRow(t.Context(), `select path from session_paths where session = $1`, lookSession).Scan(&path))
	require.Equal(t, "native", path)

	in, err := s.trade(t.Context())
	require.NoError(t, err)
	c.deps.Introspect = func(context.Context, string) (oauthwire.Introspection, error) { return s.introspection("ses_other"), nil }
	_, refused := natscallout.DecideWithin(t.Context(), c.deps, c.settings.Login.NATS.Services, in.request())
	require.NotNil(t, refused, "another session with such a token")
	require.Equal(t, natscallout.LabelPathTryAgain, refused.Label)

	require.Equal(t, []int{2, 1}, failedLooks(t, s.copy(t, readingOnly).looksOnce(t.Context())), "a user who only reads")

	s.told.Store(&sessionpath.Told{Path: sessionpath.Native})
	require.Empty(t, c.looksOnce(t.Context()))
	c.requireSeries(t, 0, 0, "the token names a path")

	restored := newCopyStand(t, map[string]string{"BROKER_NATS_SESSION_PROFILES": "restore"})
	restored.told.Store(untold)
	copied := restored.copy(t)
	require.Empty(t, copied.looksOnce(t.Context()))
	copied.requireSeries(t, 0, 0, "in a restore the refusal is the right answer")
}

func TestTheLookAsksWhereItsPathGetsIn(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		newSessions, letIn string
	}{
		"native, at the new servers alone": {"native", "legacy"},
		"native, at both":                  {"native", "legacy,native"},
		"legacy, at today's servers alone": {"legacy", "legacy"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newCopyStand(t, map[string]string{
				"BROKER_NATS_SESSION_PROFILES": "legacy,native", "BROKER_NATS_NATIVE_INSTALL": "example 1.2.3", "BROKER_NATS_NEW_SESSION_PATH": row.newSessions,
				"BROKER_NATS_PATHS_LET_IN": row.letIn, "BROKER_NATIVE_NATS_URLS": "nats://new.example:4222",
			})
			s.told.Store(&sessionpath.Told{Path: sessionpath.Path(row.newSessions)})
			require.Empty(t, s.copy(t).looksOnce(t.Context()))
		})
	}
}

func TestAWrongAddressIsNoOutage(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		away, heard, passed, wrong bool
		failed                     []int
	}{
		"the broker answers":                                {},
		"it answers, and this is another database":          {wrong: true, failed: []int{2}},
		"away for all, and the address passed before":       {away: true, passed: true},
		"away for all, and the address never passed":        {away: true, failed: []int{2}},
		"away for this copy alone":                          {away: true, heard: true, passed: true, failed: []int{2}},
		"away for this copy alone, which never passed":      {away: true, heard: true, failed: []int{2}},
		"away for all, and this is another database":        {away: true, passed: true, wrong: true, failed: []int{2}},
		"away for this copy alone, and it is another's one": {away: true, heard: true, passed: true, wrong: true, failed: []int{2}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newCopyStand(t, nil)
			if row.away {
				s.given["ENVOY_LOGIN_CIPHER_URL"] = "http://" + testport.Refused(t)
			}
			if row.passed {
				s.passedBefore(t)
			}
			if row.heard {
				s.exec(t, `insert into login_contacts (broker_url, answered_at) values ('http://other.example', clock_timestamp())`)
			}
			if row.wrong {
				s.given["ENVOY_LOGIN_DATABASE_ID"] = anotherDatabase
			}
			require.Equal(t, row.failed, failedLooks(t, s.copy(t).looksOnce(t.Context())))
		})
	}
	for _, status := range []int{http.StatusNotFound, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprintf("a second copy, whose address answers %d", status), func(t *testing.T) {
			t.Parallel()
			s := newCopyStand(t, nil)
			s.exec(t, `insert into login_contacts (broker_url, answered_at, passed_at) values ('http://other.example', now() - interval '1 day', now() - interval '1 day')`)
			s.answer(refusing(status))
			c := s.copy(t)
			require.Equal(t, []int{2}, failedLooks(t, c.looksOnce(t.Context())))
			heard, err := c.contacts.answersAny(t.Context())
			require.NoError(t, err)
			require.False(t, heard, "such an answer counts as none for the other copies")
		})
	}
}

func TestASlowCipherKeepsNobodyOut(t *testing.T) {
	t.Parallel()
	const long, now = 11 * time.Second, time.Duration(0)
	slow := func(s *copyStand) http.HandlerFunc { return after(2*time.Second, s.naming(s.database)) }
	status := func(status int) func(*copyStand) http.HandlerFunc {
		return func(*copyStand) http.HandlerFunc { return refusing(status) }
	}
	unnamed := func(s *copyStand) http.HandlerFunc { return s.naming("") }
	unreadable := func(s *copyStand) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.PostFormValue("token") == lookToken {
				fmt.Fprint(w, "{")
				return
			}
			s.naming(s.database)(w, r)
		}
	}
	for name, row := range map[string]struct {
		broker func(*copyStand) http.HandlerFunc
		trade  func(context.Context) (signIn, error)
		read   func(context.Context, string) (oauthwire.Introspection, error)
		// inTime is how long ago the broker last answered a copy in time, and nil where it never did.
		inTime         *time.Duration
		unknown, wrong bool
		failed         []int
	}{
		"slow":                                      {broker: slow},
		"slow, and nobody got an answer in time":    {broker: slow, inTime: new(long)},
		"slow for this copy alone":                  {broker: slow, inTime: new(now), failed: []int{1}},
		"slow, at a new address":                    {broker: slow, unknown: true, failed: []int{1}},
		"slow, and this is another database":        {broker: slow, wrong: true, failed: []int{2}},
		"503":                                       {broker: status(http.StatusServiceUnavailable), inTime: new(now)},
		"503, at a new address":                     {broker: status(http.StatusServiceUnavailable), unknown: true, failed: []int{2}},
		"429":                                       {broker: status(http.StatusTooManyRequests), inTime: new(now)},
		"no database named":                         {broker: unnamed, inTime: new(now)},
		"no database named, at a new address":       {broker: unnamed, unknown: true, failed: []int{2}},
		"no database named, and this is another":    {broker: unnamed, wrong: true, failed: []int{2}},
		"no answer to the trade for this copy alone": {trade: func(context.Context) (signIn, error) { return signIn{}, context.DeadlineExceeded }, inTime: new(now), failed: []int{1}},
		"no time to ask about the token, for this copy alone": {read: func(context.Context, string) (oauthwire.Introspection, error) {
			return oauthwire.Introspection{}, ciphertoken.ErrNoAnswer
		}, inTime: new(now), failed: []int{1}},
		"an answer that cannot be read":             {broker: unreadable, inTime: new(now), failed: []int{1}},
		"an answer that cannot be read, for nobody": {broker: unreadable, inTime: new(long), failed: []int{1}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newCopyStand(t, nil)
			if !row.unknown {
				s.passedBefore(t)
			}
			if row.inTime != nil {
				s.wrote(t, ends.NoteInTime, *row.inTime)
			}
			if row.wrong {
				s.given["ENVOY_LOGIN_DATABASE_ID"] = anotherDatabase
			}
			if row.broker != nil {
				s.answer(row.broker(s))
			}
			c := s.copy(t)
			if row.trade != nil {
				c.trade = row.trade
			}
			if row.read != nil {
				c.deps.Introspect = row.read
			}
			c.answers = newAnswers(c.settings.Login.NATS, c.login.Paths, c.deps, c.trade)
			failed := c.looksOnce(t.Context())
			require.Equal(t, row.failed, failedLooks(t, failed), "%v", failed)
			if row.failed == nil {
				c.tellPassed(t.Context())
				c.requireSeries(t, 1, 1, "until the broker is well")
				require.Contains(t, c.logs.String(), "joins the hub's login without the broker")
			}
		})
	}
}

func TestACopyThatJoinedWithoutCipherSaysSo(t *testing.T) {
	t.Parallel()
	s := newCopyStand(t, nil)
	s.passedBefore(t)
	s.answer(refusing(http.StatusServiceUnavailable))
	c := s.copy(t)
	require.Empty(t, c.looksOnce(t.Context()))
	c.tellPassed(t.Context())
	c.requireSeries(t, 1, 1, "the broker is away")
	require.Error(t, c.askAgain(t.Context()))
	c.requireSeries(t, 1, 1, "the broker is still away")

	s.answer(s.naming(s.database))
	require.NoError(t, c.askAgain(t.Context()))
	c.requireSeries(t, 1, 0, "the broker names the right database")
	require.Equal(t, []string{ends.NoteInTime}, s.notes(t))

	s.answer(s.naming(anotherDatabase))
	require.ErrorIs(t, c.askAgain(t.Context()), errBrokersOtherDatabase)
	c.requireSeries(t, 1, 1, "the broker names another database")
}

func TestALookThatFailsOnceWakesNobody(t *testing.T) {
	t.Parallel()
	var fault error
	l := &look{number: 1, check: func(context.Context) error { return fault }}
	clock := clocktest.New(time.Now())
	late := errors.New("a read took too long")
	for i, step := range []struct {
		fault  error
		passed bool
	}{{late, false}, {nil, true}, {late, true}, {nil, true}, {late, true}, {late, false}, {late, false}, {nil, true}} {
		fault = step.fault
		require.Equal(t, step.fault, l.make(t.Context(), clock))
		require.Equal(t, step.passed, l.passed.Load(), "after look %d", i+1)
	}
}

func TestTheContactIsOnTheDatabasesClock(t *testing.T) {
	t.Parallel()
	for _, off := range []time.Duration{-2 * time.Minute, 2 * time.Minute} {
		t.Run(off.String(), func(t *testing.T) {
			t.Parallel()
			s := newCopyStand(t, nil)
			c := s.copyAt(t, clocktest.New(time.Now().Add(off)))
			_, inTime, err := c.ask(t.Context())
			require.NoError(t, err)
			require.True(t, inTime)
			heard, err := s.copy(t).contacts.answersAny(t.Context())
			require.NoError(t, err)
			require.True(t, heard)
			var near bool
			require.NoError(t, s.pool.QueryRow(t.Context(), `select abs(extract(epoch from clock_timestamp() - answered_at)) < 60 from login_contacts`).Scan(&near))
			require.True(t, near)
		})
	}
}

func TestThreeCopiesLookAtOnce(t *testing.T) {
	t.Parallel()
	s := newCopyStand(t, startsOnNative)
	s.told.Store(&sessionpath.Told{Path: sessionpath.Native})
	var looking sync.WaitGroup
	for number := range 3 {
		c := s.copy(t)
		looking.Go(func() {
			for round := range 5 {
				if failed := c.looksOnce(t.Context()); len(failed) > 0 {
					t.Errorf("copy %d, round %d: %v", number, round, errors.Join(failed...))
				}
			}
		})
	}
	looking.Wait()
}

// old stores a row of each table that a sweep deletes now.
func (s *copyStand) old(t *testing.T) {
	t.Helper()
	s.exec(t, `insert into session_paths (session, path, link, set_at, used_at) values ('ses_old', 'legacy', 'a-link', now() - interval '60 days', now() - interval '60 days')`)
	s.exec(t, `insert into session_lists (session, id, access, projects, identity, ends_at) values ('ses_old', 'a-list', '', '{}', '', now() - interval '1 day')`)
	s.exec(t, `insert into nats_cuts (kind, record, cause, finished_at) values ('token', 'a-token', 'a test', now() - interval '2 days')`)
}

func (s *copyStand) oldLeft(t *testing.T) (left int) {
	t.Helper()
	require.NoError(t, s.pool.QueryRow(t.Context(), `select (select count(*) from session_paths where session = 'ses_old') + (select count(*) from session_lists where session = 'ses_old')
		+ (select count(*) from nats_cuts where record = 'a-token')`).Scan(&left))
	return left
}

func TestOnlyACopyThatAnswersSweeps(t *testing.T) {
	t.Parallel()
	s := newCopyStand(t, nil)
	hub := testnats.StartWithCallout(t, s.keys)
	s.given["BROKER_NATS_URLS"] = hub
	s.old(t)

	judge := s.copy(t, setting("ENVOY_LOGIN_MODE", "judge"))
	ctx, stop := context.WithCancel(t.Context())
	judged := make(chan error, 1)
	go func() {
		judged <- judging(judge.settings, judge.login, judge.sets, newHealth(judge.sets, nil), judge.broker, metrics.New(), judge.clock, judge.log)(ctx, judge.deps, func(error) {})
	}()
	testwait.Eventually(t, "the judge to start at the hub", func() bool { return len(judge.sets.Running()) > 0 })
	testwait.Span(t, time.Second, "a judge that sweeps does it at once")
	require.Equal(t, 3, s.oldLeft(t), "rows that a judge leaves")
	stop()
	<-judged

	s.copy(t).start(t)
	testwait.Eventually(t, "the copy that answers to delete the old rows", func() bool { return s.oldLeft(t) == 0 })
}

func TestTheProgramsNotesSayWhatTheyMean(t *testing.T) {
	t.Parallel()
	both, program := []string{ends.NoteInTime, ends.NoteProgram, ends.NoteProgramAtHub, ends.NoteProgramAtNewHub}, []string{ends.NoteInTime, ends.NoteProgram}
	for name, row := range map[string]struct {
		todayAway, newAway, slow, fails bool
		want                            []string
	}{
		"both sets answer":              {want: both},
		"today's servers are away":      {todayAway: true, want: []string{ends.NoteInTime, ends.NoteProgram, ends.NoteProgramAtNewHub}},
		"the new servers are away":      {newAway: true, want: []string{ends.NoteInTime, ends.NoteProgram, ends.NoteProgramAtHub}},
		"the hub is away":               {todayAway: true, newAway: true, want: program},
		"the broker needs two seconds":  {slow: true, want: both[1:]},
		"its looks do not let it in":    {fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newCopyStand(t, map[string]string{"BROKER_NATS_SESSION_PROFILES": "legacy,native", "BROKER_NATS_NATIVE_INSTALL": "example 1.2.3", "BROKER_NATS_PATHS_LET_IN": "legacy"})
			address := func(away bool) string {
				if away {
					return "nats://" + testport.Refused(t)
				}
				return testnats.StartWithCallout(t, s.keys)
			}
			s.given["BROKER_NATS_URLS"], s.given["BROKER_NATIVE_NATS_URLS"] = address(row.todayAway), address(row.newAway)
			if row.slow {
				s.passedBefore(t)
				s.answer(after(2*time.Second, s.naming(s.database)))
			}
			if row.fails {
				s.given["ENVOY_LOGIN_DATABASE_ID"] = anotherDatabase
			}
			s.copy(t).start(t)
			if row.want != nil {
				testwait.Until(t, fmt.Sprintf("the notes %v", row.want), func() ([]string, bool) {
					notes := s.notes(t)
					return notes, slices.Equal(notes, row.want)
				})
			}
			testwait.Span(t, 6*time.Second, "each note is written again every five seconds, and a wrong one would come by then")
			require.Equal(t, row.want, s.notes(t))
		})
	}
}

func TestTheHubsAbsenceTakesNoCopyAway(t *testing.T) {
	t.Parallel()
	ready := func(c *testCopy) error { return c.health.check(t.Context()) }
	t.Run("nothing listens there", func(t *testing.T) {
		t.Parallel()
		s := newCopyStand(t, nil)
		s.given["BROKER_NATS_URLS"] = "nats://" + testport.Refused(t)
		c := s.copy(t)
		started := time.Now()
		c.start(t)
		testwait.Eventually(t, "the looks to pass", func() bool { return errors.Is(ready(c), natscallout.ErrLoginPending) })
		testwait.Eventually(t, "the copy to get ready without the hub", func() bool { return ready(c) == nil })
		require.GreaterOrEqual(t, time.Since(started), 10*time.Second)
	})
	t.Run("nothing listens there, and another copy stands in the queue", func(t *testing.T) {
		t.Parallel()
		s := newCopyStand(t, nil)
		s.given["BROKER_NATS_URLS"] = "nats://" + testport.Refused(t)
		s.wrote(t, ends.NoteProgramAtHub, -time.Hour)
		c := s.copy(t)
		c.start(t)
		testwait.Eventually(t, "the time in which the hub could have answered to end", func() bool { return errors.Is(ready(c), errOnlyItOut) })
		testwait.Span(t, 2*time.Second, "the copy stays out for as long as the other stands in the queue")
		require.ErrorIs(t, ready(c), errOnlyItOut)
	})
	t.Run("the hub goes away later", func(t *testing.T) {
		t.Parallel()
		s := newCopyStand(t, nil)
		hub, address := testnats.StartWithCalloutServer(t, s.keys)
		s.given["BROKER_NATS_URLS"] = address
		c := s.copy(t)
		stop := c.start(t)
		testwait.Eventually(t, "the copy to get ready", func() bool { return ready(c) == nil })
		require.True(t, c.sets.Stood())
		s.wrote(t, ends.NoteProgramAtHub, -time.Hour)
		hub.Stop(t)
		testwait.Eventually(t, "the copy to lose the hub", func() bool { today, _ := c.sets.Stands(); return !today })
		require.NoError(t, ready(c))
		stop()
		require.ErrorIs(t, ready(c), errStopping)
	})
}
''')
s=src(E+'BUILD.bazel')
i=s.index('go_test('); head,tail=s[:i],s[i:]
def add(t,a,c):
    assert t.count(a)==1,(a,t.count(a)); return t.replace(a,c)
tail=add(tail,'    srcs = [\n        "contacts_test.go",\n','    srcs = [\n        "answering_test.go",\n        "contacts_test.go",\n        "copy_stand_test.go",\n')
tail=add(tail,'        "//packages/envoy/clock/clocktest",\n','        "//packages/envoy/clock",\n        "//packages/envoy/clock/clocktest",\n')
tail=add(tail,'        "//packages/envoy/internal/cipher/config",\n','        "//packages/envoy/internal/cipher/config",\n        "//packages/envoy/internal/cipher/ends",\n')
tail=add(tail,'        "//packages/envoy/internal/testwait",\n','        "//packages/envoy/internal/testnats",\n        "//packages/envoy/internal/testport",\n        "//packages/envoy/internal/testwait",\n')
put(E+'BUILD.bazel',head+tail)
sub('packages/envoy/cmd/cipherd/nats_sets_cut_test.go',('rowOverdue+3*lookLate','natslogin.RowOverdue+3*natslogin.LookLate'))
sub(E+'looks_test.go',('''			clock.AwaitArmedAt(t, "the next look", again)
''','''			testwait.Eventually(t, "the first round of looks", func() bool { return !errors.Is(health.check(t.Context()), errStarting) })
			clock.AwaitArmedAt(t, "the next look", again)
'''),('import (\n	"context"\n','import (\n	"context"\n	"errors"\n'))
