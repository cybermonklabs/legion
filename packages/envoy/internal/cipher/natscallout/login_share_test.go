package natscallout

import (
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

func eachShare(shares ...float64) func() float64 {
	return func() float64 {
		share := shares[0]
		shares = shares[1:]
		return share
	}
}

// signIn is one sign-in, and when the hub ends its login.
type signIn struct {
	services []config.NATSService
	user     string
	account  string
	left     time.Duration
}

func (s signIn) ends(t *testing.T, now time.Time, share func() float64) (Decision, time.Time) {
	t.Helper()
	deps := Deps{
		Now: func() time.Time { return now }, LoginShare: share,
		ServiceToken: serviceTokens(map[string]platformToken{"token": {account: s.account, issued: now, expiry: now.Add(s.left)}}),
	}
	req := serviceRequest("token")
	req.User = s.user
	decision, err := Decide(t.Context(), deps, s.services, req)
	require.NoError(t, err)
	_, userKey := testnats.User(t)
	user, refused := admit(config.GlobalNATSAccount, Request{UserNkey: userKey}, now, decision, nil)
	require.Nil(t, refused)
	return decision, time.Unix(user.Expires, 0)
}

func TestTwoLoginsOfOneMomentEndApart(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Second)
	listener := signIn{exampleServices, natscred.ServiceUser, listenerAccount, time.Hour}
	roleService := signIn{roleServices(t), natscred.RoleServiceUser, roleServiceAccount, time.Hour}
	expiring := func(s signIn, left time.Duration) signIn { s.left = left; return s }
	for _, row := range []struct {
		name    string
		signIn  signIn
		longest time.Duration
	}{
		{"a service", listener, userLife},
		{"the role service", roleService, natsgrant.MailLoginLife},
		{"a service whose token ends first", expiring(listener, 5*time.Minute), 5 * time.Minute},
		{"the role service whose token ends first", expiring(roleService, 5*time.Minute), 5 * time.Minute},
		{"a service whose token has two minutes left", expiring(listener, endingToken), endingToken},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			draws := eachShare(0.75, 0.9)
			_, one := row.signIn.ends(t, now, draws)
			_, other := row.signIn.ends(t, now, draws)
			require.Equal(t, []time.Duration{row.longest * 3 / 4, row.longest * 9 / 10}, []time.Duration{one.Sub(now), other.Sub(now)},
				"how long two logins of one moment last")
			_, least := row.signIn.ends(t, now, eachShare(loginShare(0)))
			_, most := row.signIn.ends(t, now, eachShare(loginShare(1)))
			require.Equal(t, []time.Duration{row.longest * 7 / 10, row.longest}, []time.Duration{least.Sub(now), most.Sub(now)},
				"how long a login lasts at both ends of the draw")
		})
	}
}

func TestALoginThatNobodyMakesAgainGetsItsWholeLife(t *testing.T) {
	t.Parallel()
	const account = "system:serviceaccount:example-ns:example-tool"
	now := time.Now().Truncate(time.Second)
	for kind, longest := range map[config.NATSServiceKind]time.Duration{config.NATSTopology: userLife, config.NATSOperator: operatorLife} {
		tool := signIn{[]config.NATSService{{Kind: kind, Account: inCluster(account), AllProjects: true}}, natscred.ServiceUser, account, time.Hour}
		_, ends := tool.ends(t, now, func() float64 { return leastLoginShare })
		require.Equal(t, longest, ends.Sub(now), "%s", kind)
	}
}

func TestADrawnShareIsFromSevenTenthsToTheWhole(t *testing.T) {
	t.Parallel()
	drawn := map[float64]bool{}
	for range 1000 {
		share := DrawLoginShare()
		require.True(t, share >= 0.7 && share <= 1, "drew %v", share)
		drawn[share] = true
	}
	require.Greater(t, len(drawn), 900, "the draws repeat")
}

func TestATokenThatNobodyRenewsIsServedToItsEndAndLogged(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Second)
	short := signIn{exampleServices, natscred.ServiceUser, listenerAccount, endingToken - time.Second}
	decision, ends := short.ends(t, now, func() float64 { return leastLoginShare })
	require.Equal(t, short.left, ends.Sub(now), "the login of a token that is about to expire")
	require.Equal(t, short.left, decision.TokenLeft)

	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	log := &logtest.Buffer{}
	settings := serviceSettings(t, url, keys)
	settings.Services = exampleServices
	began := time.Now()
	service := startServiceWith(t, settings, Deps{
		Log: slog.New(slog.NewTextHandler(log, nil)), LoginShare: DrawLoginShare,
		ServiceToken: serviceTokens(map[string]platformToken{
			"unrenewed-token": {account: listenerAccount, issued: began, expiry: began.Add(100 * time.Second)},
			"renewed-token":   {account: daemonAccount, issued: began, expiry: began.Add(time.Hour)},
		}),
	}, Decide)
	for _, token := range []string{"unrenewed-token", "renewed-token"} {
		_, err := connectWithServiceToken(t, url, token)
		require.NoError(t, err, "the hub refused %s", token)
	}
	service.Close()
	lines := log.Lines("nobody renews the token")
	require.Contains(t, lines, "level=WARN")
	require.Contains(t, lines, "service=listener/example-hub")
	require.Regexp(t, `token_left=1m(40|3\d)s count=1`, lines)
	require.NotContains(t, lines, "daemon", "a service whose token has an hour left was logged")
	require.NotContains(t, log.String(), "unrenewed-token", "the log holds the token")
}
