//go:build unix

package natscallout

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/signinlog"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslevel"
)

func withNextKeys(t *testing.T, url string, keys, next testnats.CalloutKeys) Settings {
	t.Helper()
	settings, second := serviceSettings(t, url, keys), serviceSettings(t, url, next)
	settings.Next = &Keys{
		SeedFile: second.SeedFile, IssuerSeedFile: second.IssuerSeedFile, XKeySeedFile: second.XKeySeedFile,
		SeedSetting: "EXAMPLE_NEXT_SEED_FILE", IssuerSeedSetting: "EXAMPLE_NEXT_ISSUER_SEED_FILE", XKeySeedSetting: "EXAMPLE_NEXT_XKEY_SEED_FILE",
	}
	return settings
}

// startHubOfBothKeys has each set of keys listen in the queue of a level of its own, so each question reaches
// both connections of a service. Its user asker asks as a server does.
func startHubOfBothKeys(t *testing.T, keys, next testnats.CalloutKeys) (*testnats.Server, string) {
	t.Helper()
	user := func(key string, level int) string {
		return fmt.Sprintf(`{nkey: %q, permissions: {publish: ["_INBOX.>"], subscribe: [%q]}}`, key, authSubject+" "+natslevel.Queue(level))
	}
	return testnats.StartConfig(t, "jetstream {}\nauthorization {\n  users: [\n    "+user(keys.ServicePublic, 0)+"\n    "+user(next.ServicePublic, 1)+
		"\n    {user: asker, password: asker}\n  ]\n}\n", []string{"-js"}, false, testnats.AwaitSeed(keys.ServiceSeed))
}

func awaitBothQueues(t *testing.T, service *Service) {
	t.Helper()
	testwait.Until(t, "the hub to accept both sets of keys", func() ([2]bool, bool) {
		held := [2]bool{service.HoldsQueue(false), service.HoldsQueue(true)}
		return held, held == [2]bool{true, true}
	})
}

type hubAsker struct {
	conn         *nats.Conn
	server, xkey nkeys.KeyPair
	serverID     string
	xkeyPublic   string
}

func newHubAsker(t *testing.T, url string) *hubAsker {
	t.Helper()
	a := &hubAsker{}
	var err error
	a.server, err = nkeys.CreateServer()
	require.NoError(t, err)
	a.serverID, err = a.server.PublicKey()
	require.NoError(t, err)
	a.xkey, err = nkeys.CreateCurveKeys()
	require.NoError(t, err)
	a.xkeyPublic, err = a.xkey.PublicKey()
	require.NoError(t, err)
	a.conn, err = nats.Connect(url, nats.UserInfo("asker", "asker"), nats.NoReconnect())
	require.NoError(t, err)
	t.Cleanup(a.conn.Close)
	return a
}

func (a *hubAsker) ask(t *testing.T, sealedTo string, client jwt.ConnectOptions) *nats.Subscription {
	t.Helper()
	_, user := testnats.User(t)
	claims := jwt.NewAuthorizationRequestClaims(user)
	claims.UserNkey, claims.Server.ID, claims.ConnectOptions = user, a.serverID, client
	text, err := claims.Encode(a.server)
	require.NoError(t, err)
	msg := nats.NewMsg(authSubject)
	msg.Reply = nats.NewInbox()
	msg.Header.Set(serverXKeyHeader, a.xkeyPublic)
	msg.Data, err = a.xkey.Seal([]byte(text), sealedTo)
	require.NoError(t, err)
	replies, err := a.conn.SubscribeSync(msg.Reply)
	require.NoError(t, err)
	require.NoError(t, a.conn.PublishMsg(msg))
	return replies
}

func (a *hubAsker) answer(t *testing.T, replies *nats.Subscription, by testnats.CalloutKeys) *jwt.AuthorizationResponseClaims {
	t.Helper()
	msg, err := replies.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	opened, err := a.xkey.Open(msg.Data, by.XKeyPublic)
	require.NoError(t, err, "the answer is not sealed by the set that the question was sealed to")
	response, err := jwt.DecodeAuthorizationResponseClaims(string(opened))
	require.NoError(t, err)
	require.Equal(t, by.IssuerPublic, response.Issuer, "the set that signed the answer")
	return response
}

// TestReadyWithEitherKey has the hub answer on each of two sets of keys after a second, after ten or not at all.
func TestReadyWithEitherKey(t *testing.T) {
	t.Parallel()
	const firstLevel, nextLevel = 3, 5
	type hears int
	const (
		accepted hears = iota
		refused
		refusedLate
		silent
	)
	_, url := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	for _, row := range []struct {
		first, next hears
		soon, later error
		level       int
		refused     bool
	}{
		{accepted, accepted, nil, nil, nextLevel, false},
		{accepted, refused, nil, nil, firstLevel, false},
		{accepted, refusedLate, nil, nil, firstLevel, false},
		{accepted, silent, nil, nil, firstLevel, false},
		{refused, accepted, nil, nil, nextLevel, false},
		{refused, refused, ErrLoginRefused, ErrLoginRefused, noLevel, true},
		{refused, refusedLate, ErrLoginPending, ErrLoginRefused, noLevel, true},
		{refused, silent, ErrLoginPending, ErrLoginPending, noLevel, false},
		{refusedLate, accepted, nil, nil, nextLevel, false},
		{refusedLate, refused, ErrLoginPending, ErrLoginRefused, noLevel, true},
		{refusedLate, refusedLate, ErrLoginPending, nil, noLevel, true},
		{refusedLate, silent, ErrLoginPending, nil, noLevel, false},
		{silent, accepted, nil, nil, nextLevel, false},
		{silent, refused, ErrLoginPending, ErrLoginPending, noLevel, false},
		{silent, refusedLate, ErrLoginPending, nil, noLevel, false},
		{silent, silent, ErrLoginPending, nil, noLevel, false},
	} {
		names := map[hears]string{accepted: "accepted", refused: "refused", refusedLate: "refused late", silent: "silent"}
		t.Run("the first "+names[row.first]+", the next "+names[row.next], func(t *testing.T) {
			t.Parallel()
			fake, log, registry := clocktest.New(time.Unix(1_000_000, 0)), &logtest.Buffer{}, metrics.New()
			service := &Service{clock: fake, offered: []int{firstLevel, nextLevel}, answer: &answerer{deps: Deps{
				Log: slog.New(slog.NewTextHandler(log, nil)), Metrics: NewMetrics(registry),
			}}}
			heard := []hears{row.first, row.next}
			for i := range heard {
				service.logins = append(service.logins, &hubLogin{next: i > 0, hub: newNATSHub(1, fake), status: newLoginStatus(fake.Now())})
			}
			answer := func(now ...hears) {
				for i, login := range service.logins {
					switch {
					case !slices.Contains(now, heard[i]):
					case heard[i] == accepted:
						login.hub, _ = hubOver(t, 1, func(*nats.Msg) {}, url)
						service.takeLoginAnswer(login, loginAnswer{epoch: awaitConnected(t, login.hub), level: []int{firstLevel, nextLevel}[i], at: fake.Now()})
					default:
						login.hub.hear(false, nats.ErrAuthorization)
						service.takeLoginAnswer(login, loginAnswer{level: noLevel, refuse: refusedKey, at: fake.Now()})
					}
				}
			}
			stands := row.first == accepted || row.next == accepted

			fake.Advance(time.Second)
			answer(accepted, refused)
			require.Equal(t, row.soon, service.LoginReady(), "after a second")
			service.reportLogin(false)
			require.Equal(t, row.first == refused && row.next == refused, log.Lines("level=ERROR") != "", "the other set can still be accepted:\n%s", log.String())

			fake.Advance(loginPendingBound - time.Second)
			answer(refusedLate)
			require.Equal(t, row.later, service.LoginReady(), "after ten seconds")
			require.Equal(t, LoginState{Level: row.level, Refused: row.refused}, service.LoginState())
			require.Equal(t, row.first == accepted, service.HoldsQueue(false))
			require.Equal(t, row.next == accepted, service.HoldsQueue(true))
			series := scrape(t, registry)
			require.Contains(t, series, fmt.Sprintf("\nbroker_nats_callout_login_level %d\n", row.level))
			require.Contains(t, series, fmt.Sprintf("\nbroker_nats_callout_login_refused %d\n", map[bool]int{true: 1}[row.refused]))

			ended, end := context.WithCancel(t.Context())
			end()
			level, err := service.Answering(ended)
			if stands {
				require.NoError(t, err)
				require.True(t, map[int]bool{firstLevel: row.first == accepted, nextLevel: row.next == accepted}[level], "level %d", level)
			} else {
				require.ErrorIs(t, err, context.Canceled)
			}

			fake.Advance(loginPendingBound)
			service.reportLogin(false)
			silence := row.first == silent && row.next == silent
			require.Equal(t, !stands && !silence, log.Lines("level=ERROR") != "", "a refusal is an error where no set holds a queue:\n%s", log.String())
			if row.first == accepted && (row.next == refused || row.next == refusedLate) {
				require.Contains(t, log.Lines("level=INFO"), "the hub doesn't know the next keys yet")
			}
		})
	}
}

func TestTheAnswerIsSignedByTheSetThatOpened(t *testing.T) {
	t.Parallel()
	keys, next, stranger := testnats.NewCalloutKeys(t), testnats.NewCalloutKeys(t), testnats.NewCalloutKeys(t)
	_, url := startHubOfBothKeys(t, keys, next)
	registry := metrics.New()
	service := startServiceWith(t, withNextKeys(t, url, keys, next), Deps{Metrics: NewMetrics(registry)}, (&levelDecisions{}).decide)
	awaitBothQueues(t, service)
	asker := newHubAsker(t, url)
	for name, set := range map[string]testnats.CalloutKeys{"the first": keys, "the next": next} {
		replies := asker.ask(t, set.XKeyPublic, jwt.ConnectOptions{Username: "client"})
		for range service.logins {
			response := asker.answer(t, replies, set)
			require.Empty(t, response.Error, name)
			user, err := jwt.DecodeUserClaims(response.Jwt)
			require.NoError(t, err, name)
			require.Equal(t, set.IssuerPublic, user.Issuer, "%s: the set that signed the user", name)
		}
	}
	asker.ask(t, stranger.XKeyPublic, jwt.ConnectOptions{Username: "client"})
	testwait.Until(t, "the question to a third key to be dropped by each connection", func() (int, bool) {
		dropped := droppedFor(t, registry, dropUnopened)
		return dropped, dropped == len(service.logins)
	})
}

func TestItsOwnRefusedTriesCostNothing(t *testing.T) {
	t.Parallel()
	keys, next := testnats.NewCalloutKeys(t), testnats.NewCalloutKeys(t)
	_, url := startHubOfBothKeys(t, keys, next)
	registry, log, decisions := metrics.New(), &logtest.Buffer{}, &levelDecisions{}
	deps := Deps{Metrics: NewMetrics(registry), Program: "example", Log: slog.New(slog.NewTextHandler(log, nil))}
	service := startServiceWith(t, withNextKeys(t, url, keys, next), deps, decisions.decide)
	awaitBothQueues(t, service)
	asker := newHubAsker(t, url)
	for _, own := range []string{keys.ServicePublic, next.ServicePublic} {
		for _, set := range []testnats.CalloutKeys{keys, next} {
			replies := asker.ask(t, set.XKeyPublic, jwt.ConnectOptions{Nkey: own})
			for range service.logins {
				require.NotEmpty(t, asker.answer(t, replies, set).Error, "the service admitted its own key")
			}
		}
	}
	require.Zero(t, decisions.total(), "the decisions on the service's own keys")
	_, other := testnats.User(t)
	replies := asker.ask(t, keys.XKeyPublic, jwt.ConnectOptions{Nkey: other})
	for range service.logins {
		asker.answer(t, replies, keys)
	}
	require.Equal(t, len(service.logins), decisions.total(), "the decisions on another client's key")

	service.Close()
	series := scrape(t, registry)
	require.Contains(t, series, "\n"+`broker_nats_callout_decisions_total{kind="none",outcome="refused",reason="own_key"} 8`+"\n")
	require.Contains(t, series, fmt.Sprintf("\nbroker_nats_callout_seconds_count %d\n", len(service.logins)), "the times of the answers to another client's key alone")
	logged := log.String()
	require.NotContains(t, logged, "refused NATS connections")
	require.Equal(t, len(service.logins), strings.Count(logged, signinlog.Message), "a line for each decision on another client's key alone:\n%s", logged)
}

func TestTheNameSaysWhichKeysACopyHolds(t *testing.T) {
	t.Parallel()
	keys, next := testnats.NewCalloutKeys(t), testnats.NewCalloutKeys(t)
	server, url := startHubOfBothKeys(t, keys, next)
	startLevelService(t, []string{url}, keys)
	awaitBothQueues(t, startServiceWith(t, withNextKeys(t, url, keys, next), Deps{}, (&levelDecisions{}).decide))
	first, second := keys.IssuerPublic[:8], next.IssuerPublic[:8]
	levels := fmt.Sprintf(" levels=0-%d", natslevel.Newest())
	names := map[string]int{}
	for _, connection := range server.Connections(t) {
		if _, _, offers := natslevel.ParseOffer(connection.Name); offers {
			names[connection.Name]++
		}
	}
	require.Equal(t, map[string]int{"envoy-broker-callout keys=" + first + levels: 1, "envoy-broker-callout keys=" + first + "," + second + levels: 2}, names)
}

func TestNeitherSetOfKeysSignsAsClickHouse(t *testing.T) {
	t.Parallel()
	keys, next := testnats.NewCalloutKeys(t), testnats.NewCalloutKeys(t)
	for setting, issuer := range map[string]string{"BROKER_NATS_ISSUER_SEED_FILE": keys.IssuerPublic, "EXAMPLE_NEXT_ISSUER_SEED_FILE": next.IssuerPublic} {
		_, err := Start(t.Context(), withNextKeys(t, "nats://127.0.0.1:1", keys, next), Deps{ClickHouseIssuer: issuer})
		require.ErrorContains(t, err, "BROKER_NATS_CLICKHOUSE_ISSUER is the public key of "+setting+"'s seed")
	}
}

func TestTwoSetsWithOneSealingKeyDoNotStart(t *testing.T) {
	t.Parallel()
	keys, next := testnats.NewCalloutKeys(t), testnats.NewCalloutKeys(t)
	next.XKeySeed, next.XKeyPublic = keys.XKeySeed, keys.XKeyPublic
	_, err := Start(t.Context(), withNextKeys(t, "nats://127.0.0.1:1", keys, next), Deps{})
	require.ErrorContains(t, err, "BROKER_NATS_XKEY_SEED_FILE and EXAMPLE_NEXT_XKEY_SEED_FILE hold the same key")
}
