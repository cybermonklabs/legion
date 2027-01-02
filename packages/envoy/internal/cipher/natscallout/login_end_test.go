//go:build unix

package natscallout

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/logmask"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
)

func connectSessionAt(t *testing.T, url string, s *session, now func() time.Time) *nats.Conn {
	t.Helper()
	sign := func(nonce []byte) ([]byte, error) {
		proof, err := cipherclient.ConnectionProofAt(s.key, s.token, string(nonce), now())
		return []byte(proof), err
	}
	nc, err := nats.Connect(url, nats.UserJWT(func() (string, error) { return "-", nil }, sign), nats.Token(s.token),
		nats.Timeout(testwait.UntilGiveUp(t)), nats.NoReconnect())
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	return nc
}

func connectWithPassword(t *testing.T, url, user, password string) *nats.Conn {
	t.Helper()
	nc, err := nats.Connect(url, nats.UserInfo(user, password), nats.Timeout(testwait.UntilGiveUp(t)), nats.NoReconnect())
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	return nc
}

func TestALoginEndsItsSpanAfterTheHubsRequest(t *testing.T) {
	t.Parallel()
	const long, short = time.Hour, 3 * time.Minute
	for name, moved := range map[string]time.Duration{"ahead": 2 * time.Minute, "behind": -2 * time.Minute} {
		t.Run("a clock of the auth service 2 minutes "+name, func(t *testing.T) {
			t.Parallel()
			keys := testnats.NewCalloutKeys(t)
			wire := newAuthWire(t, keys)
			url := testnats.StartWithCallout(t, keys, wire.static)
			wire.listen(t, url)
			now := time.Now().Add(moved).Truncate(time.Second)
			clock := func() time.Time { return now }
			issuer, issuerPublic := newIssuer(t)

			sessions := map[time.Duration]*session{}
			tokens := map[string]platformToken{}
			for _, left := range []time.Duration{long, short} {
				sessions[left] = newSession(t, "ses_"+left.String(), left)
				sessions[left].answer.ExpiresAt = now.Add(left).Unix()
				tokens["daemon"+left.String()] = platformToken{account: daemonAccount, issued: now, expiry: now.Add(left)}
				tokens["operator"+left.String()] = platformToken{account: operatorAccount, issued: now, expiry: now.Add(left)}
			}
			service := func(kind string) func(*testing.T, time.Duration) *nats.Conn {
				return func(t *testing.T, left time.Duration) *nats.Conn {
					return connectWithPassword(t, url, natscred.ServiceUser, kind+left.String())
				}
			}
			settings := serviceSettings(t, url, keys)
			settings.Services = holdServices
			startServiceWith(t, settings, Deps{Introspect: introspector(sessions[long], sessions[short]), ServiceToken: serviceTokens(tokens),
				ClickHouseIssuer: issuerPublic, Now: clock, LoginDraw: longestLoginDraw}, Decide)

			for _, row := range []struct {
				kind    string
				longest time.Duration
				connect func(t *testing.T, left time.Duration) *nats.Conn
			}{
				{"a session", 10 * time.Minute, func(t *testing.T, left time.Duration) *nats.Conn {
					return connectSessionAt(t, url, sessions[left], clock)
				}},
				{"a service", 15 * time.Minute, service("daemon")},
				{"the operator", 10 * time.Minute, service("operator")},
				{"the reader of ClickHouse", 15 * time.Minute, func(t *testing.T, left time.Duration) *nats.Conn {
					encoded, _ := clickHouseJWT(t, issuer, now, now.Add(left))
					return connectWithPassword(t, url, natscred.ClickHouseUser, encoded)
				}},
			} {
				for left, span := range map[time.Duration]time.Duration{long: row.longest, short: short} {
					t.Run(row.kind+" with "+left.String()+" left", func(t *testing.T) {
						request, user := wire.login(t, row.connect(t, left))
						require.Equal(t, span, time.Duration(user.Expires-request.IssuedAt)*time.Second, "the login's end after the hub's request")
					})
				}
			}
		})
	}
}

func longestLoginDraw() float64 { return math.Nextafter(1, 0) }

func TestLoginLengthDrawsFromTimeLeft(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Second)
	keys := testnats.NewCalloutKeys(t)
	wire := newAuthWire(t, keys)
	url := testnats.StartWithCallout(t, keys, wire.static)
	wire.listen(t, url)
	var draws atomic.Int64
	draw := func() float64 {
		at := draws.Add(1) - 1
		return []float64{0, 0.25, 0.5, 0.75, longestLoginDraw()}[at%5]
	}
	tokens := map[string]platformToken{
		"long":               {account: daemonAccount, issued: now, expiry: now.Add(time.Hour)},
		"short":              {account: daemonAccount, issued: now, expiry: now.Add(8 * time.Minute)},
		"two-minutes":        {account: daemonAccount, issued: now, expiry: now.Add(2 * time.Minute)},
		"almost-two-minutes": {account: daemonAccount, issued: now, expiry: now.Add(119 * time.Second)},
		"operator":           {account: operatorAccount, issued: now, expiry: now.Add(time.Hour)},
		"topology":           {account: "system:serviceaccount:example-ns:example-topology", issued: now, expiry: now.Add(time.Hour)},
		"mail":               {account: roleServiceAccount, issued: now, expiry: now.Add(time.Hour)},
	}
	issuer, issuerPublic := newIssuer(t)
	clickHouse, _ := clickHouseJWT(t, issuer, now, now.Add(time.Hour))
	sessions := map[string]*session{}
	for name, left := range map[string]time.Duration{
		"session-of-540-seconds": 540 * time.Second, "session-of-900-seconds": 900 * time.Second, "session-of-119-seconds": 119 * time.Second,
	} {
		sessions[name] = newSession(t, "ses_"+name, left)
		sessions[name].answer.ExpiresAt = now.Add(left).Unix()
	}
	clock := func() time.Time { return now }
	settings := serviceSettings(t, url, keys)
	settings.Services = append(slices.Clone(holdServices),
		config.NATSService{Kind: config.NATSTopology, Account: inCluster(tokens["topology"].account), AllProjects: true},
		config.NATSService{Kind: config.NATSRoleService, Account: inCluster(roleServiceAccount), AllProjects: true},
	)
	startServiceWith(t, settings, Deps{Introspect: introspector(slices.Collect(maps.Values(sessions))...), ServiceToken: serviceTokens(tokens),
		ClickHouseIssuer: issuerPublic, Now: clock, LoginDraw: draw}, Decide)
	service := func(t *testing.T, token string) *nats.Conn {
		return connectWithPassword(t, url, natscred.ServiceUser, token)
	}
	sessionOf := func(t *testing.T, name string) *nats.Conn { return connectSessionAt(t, url, sessions[name], clock) }
	for _, row := range []struct {
		login   string
		connect func(t *testing.T, login string) *nats.Conn
		spans   []int64
	}{
		{"long", service, []int64{630, 698, 765, 833, 900}},
		{"short", service, []int64{336, 372, 408, 444, 480}},
		{"two-minutes", service, []int64{84, 93, 102, 111, 120}},
		{"almost-two-minutes", service, []int64{119, 119, 119, 119, 119}},
		{"operator", service, []int64{600, 600, 600, 600, 600}},
		{"topology", service, []int64{900, 900, 900, 900, 900}},
		{"clickhouse", func(t *testing.T, _ string) *nats.Conn {
			return connectWithPassword(t, url, natscred.ClickHouseUser, clickHouse)
		}, []int64{900, 900, 900, 900, 900}},
		{"mail", func(t *testing.T, token string) *nats.Conn {
			return connectWithPassword(t, url, natscred.RoleServiceUser, token)
		}, []int64{420, 465, 510, 555, 600}},
		{"session-of-540-seconds", sessionOf, []int64{378, 419, 459, 500, 540}},
		{"session-of-900-seconds", sessionOf, []int64{420, 465, 510, 555, 600}},
		{"session-of-119-seconds", sessionOf, []int64{119, 119, 119, 119, 119}},
	} {
		t.Run(row.login, func(t *testing.T) {
			var spans []int64
			before := draws.Load()
			for range row.spans {
				request, user := wire.login(t, row.connect(t, row.login))
				span := user.Expires - request.IssuedAt
				require.GreaterOrEqual(t, span, row.spans[0])
				require.LessOrEqual(t, span, row.spans[len(row.spans)-1])
				spans = append(spans, span)
			}
			require.Equal(t, row.spans, spans)
			if row.spans[0] == row.spans[len(row.spans)-1] {
				require.Equal(t, before, draws.Load(), "this login must not draw")
			}
		})
	}
}

func TestLoginLengthDiffersBetweenCopiesThatSignInTogether(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Second)
	keys := testnats.NewCalloutKeys(t)
	wire := newAuthWire(t, keys)
	url := testnats.StartWithCallout(t, keys, wire.static)
	wire.listen(t, url)
	settings := serviceSettings(t, url, keys)
	settings.Services = holdServices
	startServiceWith(t, settings, Deps{Now: func() time.Time { return now }, ServiceToken: serviceTokens(map[string]platformToken{
		"daemon": {account: daemonAccount, issued: now, expiry: now.Add(time.Hour)},
	})}, Decide)
	lengths := map[int64]bool{}
	for range 8 {
		request, user := wire.login(t, connectWithPassword(t, url, natscred.ServiceUser, "daemon"))
		length := user.Expires - request.IssuedAt
		require.GreaterOrEqual(t, length, int64(630))
		require.LessOrEqual(t, length, int64(900))
		lengths[length] = true
	}
	require.Greater(t, len(lengths), 1, "eight logins of one service all last %v seconds", lengths)
}

func TestLoginLengthOfASessionLeavesItsListAndItsLogLineWhole(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		draw func() float64
		span int64
	}{
		{"the-shortest-draw", func() float64 { return 0 }, 378},
		{"the-longest-draw", longestLoginDraw, 540},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			now := time.Now().Truncate(time.Second)
			clock := func() time.Time { return now }
			keys := testnats.NewCalloutKeys(t)
			wire := newAuthWire(t, keys)
			url := testnats.StartWithCallout(t, keys, wire.static)
			wire.listen(t, url)
			s := newSession(t, "ses_a", 540*time.Second)
			s.answer.ExpiresAt = now.Add(540 * time.Second).Unix()
			held := make(chan time.Duration, 1)
			log := &logtest.Buffer{}
			service := startService(t, url, keys, Deps{Introspect: introspector(s), Paths: onPath(sessionpath.Native), NativeGrant: natsgrant.NativeSession,
				Lists: func(_ context.Context, _ string, _ sessionlist.List, lasts time.Duration) (string, []string, error) {
					held <- lasts
					return "a-list", nil, nil
				},
				Now: clock, LoginDraw: row.draw, Program: "cipher", Log: slog.New(logging.NewCloudHandlerThrough(log, logmask.Writer))}, Decide)
			request, user := wire.login(t, connectSessionAt(t, url, s, clock))
			require.Equal(t, row.span, user.Expires-request.IssuedAt)
			require.Equal(t, 540*time.Second, testwait.Receive(t, "the time for which the login holds its list", held))
			service.Close()
			lines := linesIn(t, log.String())
			require.Len(t, lines, 1)
			require.Equal(t, int64(540), lines[0].Lasts)
		})
	}
}

func TestLoginLengthLogsATokenWithLessThanTwoMinutesLeft(t *testing.T) {
	t.Parallel()
	const took = time.Second
	now := time.Now().Truncate(time.Second)
	clock := clocktest.New(now)
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	log := &logtest.Buffer{}
	tokens := map[string]platformToken{
		"short":       {account: daemonAccount, issued: now, expiry: now.Add(119 * time.Second)},
		"two-minutes": {account: daemonAccount, issued: now, expiry: now.Add(2 * time.Minute)},
		"long":        {account: daemonAccount, issued: now, expiry: now.Add(time.Hour)},
		"operator":    {account: operatorAccount, issued: now, expiry: now.Add(119 * time.Second)},
	}
	endsSoon := newSession(t, "ses_ends_soon", 119*time.Second)
	endsSoon.answer.ExpiresAt = now.Add(119 * time.Second).Unix()
	settings := serviceSettings(t, url, keys)
	settings.Services = holdServices
	service := startServiceWith(t, settings, Deps{Introspect: introspector(endsSoon), ServiceToken: serviceTokens(tokens), Now: clock.Now,
		LoginDraw: longestLoginDraw, Log: slog.New(slog.NewJSONHandler(log, nil))}, func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
		decision, err := Decide(ctx, deps, services, req)
		clock.Advance(took)
		return decision, err
	})
	connectSessionAt(t, url, endsSoon, clock.Now)
	for _, token := range []string{"short", "short", "two-minutes", "long", "operator"} {
		clock.Set(now)
		connectWithPassword(t, url, natscred.ServiceUser, token)
	}
	service.Close()
	var counted float64
	for _, line := range logtest.JSONLines(t, log.String()) {
		if n, ok := line["short_service_tokens"].(float64); ok {
			counted += n
			require.Equal(t, n, line["count"])
			require.Contains(t, line["short_service_tokens_first"], "daemon/"+daemonAccount)
			require.NotContains(t, line["short_service_tokens_first"], "operator/")
			require.NotContains(t, line["short_service_tokens_first"], "session/")
		}
	}
	require.Equal(t, float64(2), counted, "every service token with less than two minutes left at the receipt needs its renewal warning, and no other")
}

// The role service refuses a connection that lasts longer than this limit, so no part of a second may lengthen it.
func TestALoginThatHandsOutMailIsNeverLongerThanItsLimit(t *testing.T) {
	t.Parallel()
	hub := time.Unix(1_798_000_000, 0)
	for _, part := range []time.Duration{0, time.Nanosecond, 500 * time.Millisecond, time.Second - time.Nanosecond} {
		for name, draw := range map[string]func() float64{"no draw": nil, "the longest draw": longestLoginDraw} {
			received := hub.Add(time.Minute + part)
			end, live := loginEnd(hub, received, Decision{Expires: received.Add(natsgrant.MailLoginLife)}, draw)
			if left := end.Sub(hub); !live || left != natsgrant.MailLoginLife {
				t.Errorf("a login that is received at +%v with %s lasts %v, want %v", part, name, left, natsgrant.MailLoginLife)
			}
		}
	}
}

func TestALoginNeedsTimeLeftAfterTheHubsRequest(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Second)
	hub := now.Add(-20 * time.Minute)
	for _, row := range []struct {
		name   string
		issued time.Time
		left   time.Duration
		unread bool
		want   time.Time
		drawn  bool
	}{
		{"a hub whose clock is far behind", hub, time.Hour, false, hub.Add(15 * time.Minute), false},
		{"a part of a second counts as a whole one", hub, 90*time.Second + 100*time.Millisecond, false, hub.Add(91 * time.Second), false},
		{"a request that names no time", time.Time{}, time.Hour, false, now.Add(13 * time.Minute), false},
		{"a request that names no time with 2 minutes left", time.Time{}, 2 * time.Minute, false, time.Time{}, false},
		{"a request that names no time whose end is past what a span can hold", time.Time{}, -1 << 63, false, time.Time{}, false},
		{"nothing left", hub, 0, false, time.Time{}, false},
		{"an end that nobody could read", hub, time.Hour, true, hub.Add(time.Minute), false},
		{"an end that nobody could read and 20 seconds left", hub, 20 * time.Second, true, hub.Add(20 * time.Second), false},
		{"an end that nobody could read at a request that names no time", time.Time{}, time.Hour, true, now.Add(time.Minute), false},
		{"a drawn service login with the hub's time", hub, time.Hour, false, hub.Add(765 * time.Second), true},
		{"a drawn service login with no hub time", time.Time{}, time.Hour, false, now.Add(663 * time.Second), true},
		{"a drawn service login with less than 2 minutes left", hub, 119 * time.Second, false, hub.Add(119 * time.Second), true},
		{"a drawn service login with no hub time and less than 2 minutes after the reserve", time.Time{}, 239 * time.Second, false, now.Add(119 * time.Second), true},
		{"a drawn service login with an end that nobody could read", hub, time.Hour, true, hub.Add(time.Minute), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			grant, err := natsgrant.Session("ses_a")
			require.NoError(t, err)
			req := Request{UserNkey: "UUSER", ServerID: "NSERVER", IssuedAt: row.issued, Received: now}
			decision := Decision{Name: "session/ses_a", Grant: grant, Expires: now.Add(row.left), EndUnread: row.unread, Drawn: row.drawn}
			middle := func() float64 { return 0.5 }
			draw := middle
			if !row.drawn {
				draw = nil
			}
			ends, live := loginEnd(req.IssuedAt, req.Received, decision, draw)
			require.Equal(t, !row.want.IsZero(), live)
			if live {
				require.Equal(t, row.want, ends)
			}
			user, refused := admit(config.GlobalNATSAccount, fixtureInventory(t), natslevel.Newest(), req, decision, nil, now, middle)
			if row.want.IsZero() {
				require.NotNil(t, refused, "admitted until %v", user)
				require.Equal(t, labelTokenNotLive, refused.Label)
				return
			}
			require.Nil(t, refused)
			require.Equal(t, row.want.Unix(), user.Expires)
		})
	}
}

// TestTheServiceTakesAHubRequestThatNamesNoTime runs a server without a callout: one that has it denies
// every client the request that the test sends.
func TestTheServiceTakesAHubRequestThatNamesNoTime(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Second)
	clock := clocktest.New(now)
	rows := map[string]struct {
		timed         bool
		receipt       time.Duration
		decision      time.Duration
		credentialEnd time.Duration
		loginEnd      time.Duration
	}{
		"with its time":                   {timed: true, credentialEnd: 10 * time.Minute, loginEnd: 10 * time.Minute},
		"without its time":                {credentialEnd: 10 * time.Minute, loginEnd: 8 * time.Minute},
		"without its time and ended":      {receipt: 900 * time.Millisecond, decision: 1100 * time.Millisecond, credentialEnd: 2*time.Minute + time.Second},
		"without its time and still live": {receipt: 900 * time.Millisecond, decision: 950 * time.Millisecond, credentialEnd: 2*time.Minute + time.Second, loginEnd: time.Second},
	}
	keys := testnats.NewCalloutKeys(t)
	seed, key := testnats.User(t)
	_, url := testnats.StartConfig(t, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: keys.ServicePublic, Publish: []string{authReplies}, Subscribe: []string{authSubject}},
		testnats.StaticUser{NKey: key, Publish: []string{authSubject}, Subscribe: []string{authReplies}},
	), nil, false)
	grant, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	startService(t, url, keys, Deps{Now: clock.Now}, func(_ context.Context, _ Deps, _ []config.NATSService, req Request) (Decision, error) {
		row, ok := rows[req.Password]
		if !ok {
			return Decision{}, fmt.Errorf("the test names no login timing for %q", req.Password)
		}
		clock.Set(now.Add(row.decision))
		return Decision{Name: "session/ses_a", Grant: grant, Expires: now.Add(row.credentialEnd)}, nil
	})
	hub, err := testnats.ConnectSeed(t, url, seed)
	require.NoError(t, err)
	defer hub.Close()
	const answers = "$SYS._INBOX.example"
	replies, err := hub.SubscribeSync(answers)
	require.NoError(t, err)

	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	server, err := nkeys.CreateServer()
	require.NoError(t, err)
	curve, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	public := func(key nkeys.KeyPair) string {
		name, err := key.PublicKey()
		require.NoError(t, err)
		return name
	}
	for name, row := range rows {
		t.Run(name, func(t *testing.T) {
			clock.Set(now.Add(row.receipt))
			claims := jwt.NewAuthorizationRequestClaims(public(user))
			claims.UserNkey = public(user)
			claims.Server.ID = public(server)
			claims.Audience = "nats-authorization-request"
			claims.Expires = now.Add(time.Hour).Unix()
			claims.ConnectOptions.Password = name
			encoded, err := claims.Encode(server)
			require.NoError(t, err)
			if !row.timed {
				encoded = withoutItsTime(t, encoded, server)
			}
			decoded, err := jwt.DecodeAuthorizationRequestClaims(encoded)
			require.NoError(t, err)
			require.Equal(t, row.timed, decoded.IssuedAt > 0, "the control: the request names a time")
			sealed, err := curve.Seal([]byte(encoded), keys.XKeyPublic)
			require.NoError(t, err)
			require.NoError(t, hub.PublishMsg(&nats.Msg{Subject: authSubject, Reply: answers, Data: sealed, Header: nats.Header{serverXKeyHeader: {public(curve)}}}))
			reply, err := replies.NextMsgWithContext(testwait.Context(t))
			require.NoError(t, err)
			opened, err := curve.Open(reply.Data, keys.XKeyPublic)
			require.NoError(t, err)
			answer, err := jwt.DecodeAuthorizationResponseClaims(string(opened))
			require.NoError(t, err)
			if row.loginEnd == 0 {
				require.Empty(t, answer.Jwt, "an ended login must not include a user claim")
				require.Equal(t, "the login has no time left", answer.Error)
				return
			}
			require.Empty(t, answer.Error)
			admitted, err := jwt.DecodeUserClaims(answer.Jwt)
			require.NoError(t, err)
			ends := now.Add(row.loginEnd)
			if row.timed {
				ends = time.Unix(decoded.IssuedAt, 0).Add(row.loginEnd)
			}
			require.Equal(t, ends.Unix(), admitted.Expires)
		})
	}
}

func withoutItsTime(t *testing.T, encoded string, issuer nkeys.KeyPair) string {
	t.Helper()
	header, rest, _ := strings.Cut(encoded, ".")
	body, _, _ := strings.Cut(rest, ".")
	raw, err := base64.RawURLEncoding.DecodeString(body)
	require.NoError(t, err)
	var claims map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &claims))
	delete(claims, "iat")
	raw, err = json.Marshal(claims)
	require.NoError(t, err)
	signed := header + "." + base64.RawURLEncoding.EncodeToString(raw)
	signature, err := issuer.Sign([]byte(signed))
	require.NoError(t, err)
	return signed + "." + base64.RawURLEncoding.EncodeToString(signature)
}

// The reserve is zero here: the old path's logins end one login's life after the change.
func TestALoginJudgedByThePathBeforeAChangeEndsInTime(t *testing.T) {
	t.Parallel()
	for name, named := range map[string]bool{"a request that names its time": true, "a request that names no time": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := time.Now().Truncate(time.Second)
			wall := clocktest.New(start)
			s := newSession(t, "ses_a", 15*time.Minute)
			s.answer.ExpiresAt = start.Add(time.Hour).Unix()
			read, goOn := make(chan error, 2), make(chan struct{})
			deps := Deps{Introspect: introspector(s), Now: wall.Now,
				Paths: func(context.Context, sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
					read <- nil
					<-goOn
					return sessionpath.Admission{Path: sessionpath.Legacy, Link: linkOf("ses_a")}, nil, nil
				}}
			req := s.requestAt(t, "nonce", start)
			req.Received = start
			if named {
				req.IssuedAt = start
			}
			decided := make(chan Decision, 1)
			go func() {
				decision, err := Decide(context.WithoutCancel(t.Context()), deps, nil, req)
				read <- err
				decided <- decision
			}()
			require.NoError(t, testwait.Receive(t, "the sign-in to read the path", read))
			wall.Advance(time.Second)
			fromPathEnds := wall.Now().Add(10 * time.Minute)
			wall.Advance(time.Minute)
			close(goOn)
			require.NoError(t, testwait.Receive(t, "the end of the sign-in", read))
			user, refused := admit(config.GlobalNATSAccount, fixtureInventory(t), natslevel.Newest(), req, testwait.Receive(t, "the sign-in's decision", decided), nil, wall.Now(), nil)
			require.Nil(t, refused)
			ends := time.Unix(user.Expires, 0)
			require.False(t, ends.After(fromPathEnds), "the login on the old path ends at %s, after from_path_ends at %s", ends, fromPathEnds)
		})
	}
}

const serverEndsWithin = 2 * time.Second

//nolint:paralleltest // it writes sessionLife, and it holds the server to a second on the wall clock.
func TestTheServerEndsALoginOnTheOldPathInTime(t *testing.T) {
	deployed := sessionLife
	sessionLife = 3 * time.Second
	t.Cleanup(func() { sessionLife = deployed })
	dsn := storetest.URL(t)
	parsed, err := url.Parse(dsn)
	require.True(t, err == nil, "the test database's URL does not parse")
	paths := sessionpath.Store{Pool: openPool(t, dsn), Schema: parsed.Query().Get("search_path")}
	offered := sessionpath.Rules{Offer: sessionpath.Offered}
	programs := []sessionpath.Path{sessionpath.Legacy, sessionpath.Native}
	for i, row := range []struct {
		name  string
		moved time.Duration
	}{
		{"no clock moved", 0},
		{"the clocks of the auth service and of the client 5 minutes ahead", 5 * time.Minute},
		{"the clocks of the auth service and of the client 2 minutes behind", -2 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			keys := testnats.NewCalloutKeys(t)
			wire := newAuthWire(t, keys)
			server, hub := testnats.StartWithCalloutServer(t, keys, wire.static)
			wire.listen(t, hub)
			moved := func() time.Time { return time.Now().Add(row.moved) }
			s := newSession(t, fmt.Sprintf("ses_%d", i), time.Hour)
			told, err := paths.Tell(t.Context(), offered, sessionpath.TokenRequest{Session: s.id,
				Holder: sessionpath.HolderOf(s.answer.Person, s.answer.Service), Programs: programs})
			require.NoError(t, err)
			s.answer.Path = oauthwire.SessionPath{Path: string(told.Path), Problem: string(told.Problem), Programs: []string{"legacy", "native"}}
			startService(t, hub, keys, Deps{Introspect: introspector(s), Now: moved,
				Paths: func(ctx context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
					return paths.Admit(ctx, offered, login)
				}}, Decide)

			nc := connectSessionAt(t, hub, s, moved)
			state, err := paths.Read(t.Context(), s.id)
			require.NoError(t, err)
			changed, refused, err := paths.Change(t.Context(), offered, sessionpath.ChangeRequest{Session: s.id, Transfer: fmt.Sprintf("%032x", i),
				From: string(sessionpath.Legacy), To: string(sessionpath.Native), After: state.Link, By: "example-operator", Operator: true})
			require.NoError(t, err)
			require.Nil(t, refused, "the move of the connected session")
			fromPathEnds := changed.Change.FromPathEnds.Add(sessionLife - deployed)
			cid, err := nc.GetClientID()
			require.NoError(t, err)
			ends := time.Unix(wire.admitted(t, nc).Expires, 0)
			require.False(t, ends.After(fromPathEnds), "the login names its end at %s, after from_path_ends, which with this test's login is %s", ends, fromPathEnds)

			ended := testwait.Until(t, "the server to end the login", func() (*natsserver.ConnInfo, bool) {
				for _, connection := range server.Connections(t) {
					if connection.Cid == cid && connection.Stop != nil {
						return connection, true
					}
				}
				return nil, false
			})
			require.Equal(t, "Authentication Expired", ended.Reason)
			require.WithinRange(t, *ended.Stop, ends, ends.Add(serverEndsWithin), "the server ended the login away from the end that it names")
			require.False(t, ended.Stop.After(fromPathEnds), "the server ended the login on the old path at %s, after from_path_ends, which with this test's login is %s", ended.Stop, fromPathEnds)
		})
	}
}

// TestALoginKeepsTheTimeItsDecisionTakes gives each login a cutoff of its own, whole seconds after
// the second the service takes the request in, and a decision that takes 805ms of the service's
// clock. The span the hub reads, from its own request to the login's end, counts from the receipt:
// the time the decision takes is not taken out of the login.
func TestALoginKeepsTheTimeItsDecisionTakes(t *testing.T) {
	t.Parallel()
	const decisionTook = 805 * time.Millisecond
	const shortLife = 30 * time.Second
	cutoffs := map[string]time.Duration{"cutoff": shortLife, "hour": time.Hour}
	for name, moved := range map[string]time.Duration{
		"the clocks agree": 0,
		"a clock of the auth service 2 minutes ahead":  2 * time.Minute,
		"a clock of the auth service 2 minutes behind": -2 * time.Minute,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			keys := testnats.NewCalloutKeys(t)
			wire := newAuthWire(t, keys)
			url := testnats.StartWithCallout(t, keys, wire.static)
			wire.listen(t, url)
			grant, err := natsgrant.Session("ses_cutoff")
			require.NoError(t, err)
			clock := clocktest.New(time.Now().Add(moved).Truncate(time.Second))
			startServiceWith(t, serviceSettings(t, url, keys), Deps{Now: clock.Now},
				func(_ context.Context, _ Deps, _ []config.NATSService, req Request) (Decision, error) {
					cutoff, named := cutoffs[req.Password]
					if !named {
						return Decision{}, fmt.Errorf("the test names no cutoff for %q", req.Password)
					}
					decision := Decision{Name: "session/ses_cutoff", Grant: grant,
						Expires: clock.Now().Truncate(time.Second).Add(cutoff)}
					clock.Advance(decisionTook)
					return decision, nil
				})
			for _, row := range []struct {
				name   string
				into   time.Duration
				cutoff string
				want   time.Duration
			}{
				{"a cutoff 30 seconds away taken 300ms into the second", 300 * time.Millisecond, "cutoff", shortLife},
				{"a cutoff 30 seconds away taken 800ms into the second", 800 * time.Millisecond, "cutoff", shortLife},
				{"an hour-long login", 300 * time.Millisecond, "hour", userLife},
			} {
				t.Run(row.name, func(t *testing.T) {
					clock.Set(time.Now().Add(moved).Truncate(time.Second).Add(row.into))
					request, user := wire.login(t, connectWithPassword(t, url, natscred.ServiceUser, row.cutoff))
					require.Equal(t, row.want, time.Duration(user.Expires-request.IssuedAt)*time.Second,
						"the login's end after the hub's request, with %s of it taken by the decision", decisionTook)
				})
			}
		})
	}
}

func TestAQueuedLoginCountsItsLifeFromReceipt(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	wire := newAuthWire(t, keys)
	url := testnats.StartWithCallout(t, keys, wire.static)
	wire.listen(t, url)
	start := time.Now().Truncate(time.Second)
	clock := clocktest.New(start)
	holder := newSession(t, "ses_receipt_holder", 15*time.Minute)
	waiter := newSession(t, "ses_receipt_waiter", 15*time.Minute)
	waiter.answer.ExpiresAt = start.Add(30 * time.Second).Unix()
	decide, entered, release := holdingDecision(holder)
	service := startTuned(t, url, keys, Deps{Introspect: introspector(holder, waiter), Now: clock.Now}, decide, replicaSlots(1))
	releaseHolderAtCleanup(t, service, release)
	held := connectSessionInBackground(t, url, holder)
	testwait.Receive(t, "the first request entered the only decision slot", entered)

	type dialResult struct {
		conn *nats.Conn
		err  error
	}
	waited := make(chan dialResult, 1)
	go func() {
		conn, err := connectSession(t, url, waiter, nil)
		waited <- dialResult{conn, err}
	}()
	testwait.Until(t, "the second request waiting for the slot", func() (int64, bool) {
		n := service.waiting.Load()
		return n, n == 1
	})
	clock.Advance(time.Second)
	release()
	require.NoError(t, testwait.Receive(t, "the first login", held))
	dial := testwait.Receive(t, "the queued login", waited)
	require.NoError(t, dial.err)
	t.Cleanup(dial.conn.Close)
	request, user := wire.login(t, dial.conn)
	require.EqualValues(t, 30, user.Expires-request.IssuedAt, "the queued login lasts 30 seconds from the hub's request")
}

func TestAServiceTokenThatEndsDuringTheHoldReadIsRefused(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	server, url := startPatientDebugCalloutServer(t, keys)
	start := time.Now().Truncate(time.Second)
	clock := clocktest.New(start)
	signer := newHoldSigner(t)
	released := signer.reading(t, 1, natsgrant.OperatorPhaseReleased, "h-1")
	const token = "listener-token"
	settings := serviceSettings(t, url, keys)
	settings.Services = holdServices
	startServiceWith(t, settings, Deps{
		Now:          clock.Now,
		ServiceToken: serviceTokens(map[string]platformToken{token: {account: listenerAccount, issued: start, expiry: start.Add(30 * time.Second)}}),
		Hold: NewHoldView(func(context.Context) (natshold.Reading, bool, error) {
			clock.Advance(31 * time.Second)
			return released, true, nil
		}, signer.HoldKeys, nil, nil),
	}, Decide)
	conn, err := nats.Connect(url, nats.UserInfo(natscred.ServiceUser, token), nats.Timeout(testwait.UntilGiveUp(t)), nats.NoReconnect())
	if conn != nil {
		conn.Close()
	}
	require.ErrorIs(t, err, nats.ErrAuthorization, "the token had expired by the end of the hold read")
	testwait.Eventually(t, "the hub's line of the refusal", func() bool {
		return hubReadRefusals(server, "the login has no time left") == 1
	})
}
