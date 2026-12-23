//go:build unix

package natscallout

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
)

// envoyAccount is the account a private render keeps every client in, and jetStreamAccount the one
// it keeps JetStream in, which no client sits in: plan C's t-c-29, whose render is
// cybermonklabs/legion#4851's accounts block in packages/envoy/infra/core (core.ClientAccount and
// core.JetStreamAccount there). That package is a module of its own, which this one cannot import,
// so the names are written here; config.JetStreamNATSAccount is the name the broker refuses.
const (
	envoyAccount     = "ENVOY"
	jetStreamAccount = config.JetStreamNATSAccount
)

// connectWithServiceToken connects to url as a service presenting raw as its platform token,
// which the test's ServiceToken stub reads (serviceTokens).
func connectWithServiceToken(t *testing.T, url, raw string) (*nats.Conn, error) {
	t.Helper()
	nc, err := nats.Connect(url, nats.UserInfo(natscred.ServiceUser, raw), nats.Timeout(10*time.Second), nats.NoReconnect())
	if err == nil {
		t.Cleanup(nc.Close)
	}
	return nc, err
}

// The account every client the auth service admits is placed in is BROKER_NATS_ACCOUNT's
// (Settings.Account), read where the hub placed the client it admitted: a hub in config mode places
// a client in the account its user JWT's audience names (nats-server server/auth_callout.go,
// assignAccountAndPermissions), so the account the hub reports is the audience the answer named.
// Unset, it is $G, where a hub that names no account keeps every user; ENVOY, on a hub that keeps
// its clients in ENVOY, for a session, a service and the operator alike, since
// every answer passes admit: the operator, whose grant follows the hold row, is placed in the same
// account as every other client. A value that is neither $G nor one subject token, the JetStream
// account's name, and an nkey seed each refuse the service's start, naming the setting and never
// the value, save the JetStream account's name, which the rule itself names.
//
// It fails when the answer names $G whatever the setting: run with admit's audience written as
// "$G", the session and the service under ENVOY each read in $G; and with $G written for the
// operator's answer alone, the operator under ENVOY reads in $G.
func TestTheAnswerNamesTheConfiguredAccount(t *testing.T) {
	t.Parallel()
	now := time.Now()
	tokens := map[string]platformToken{
		"daemon-token":   {account: daemonAccount, issued: now, expiry: now.Add(time.Hour)},
		"operator-token": {account: operatorAccount, issued: now, expiry: now.Add(time.Hour)},
	}
	// The clients each row connects, each by the credential it presents: a session's token and
	// proof, a service's platform token, and the operator's.
	clients := map[string]func(t *testing.T, url string, s *session) (*nats.Conn, error){
		"session": func(t *testing.T, url string, s *session) (*nats.Conn, error) { return connectSession(t, url, s, nil) },
		"service": func(t *testing.T, url string, _ *session) (*nats.Conn, error) {
			return connectWithServiceToken(t, url, "daemon-token")
		},
		"operator": func(t *testing.T, url string, _ *session) (*nats.Conn, error) {
			return connectWithServiceToken(t, url, "operator-token")
		},
	}
	for _, row := range []struct {
		name, setting, want string
		// private is whether the hub keeps its clients in ENVOY; otherwise it
		// names no account, as today's hub, and keeps every user in $G.
		private bool
	}{
		{"unset", "", config.GlobalNATSAccount, false},
		{"$G", config.GlobalNATSAccount, config.GlobalNATSAccount, false},
		{envoyAccount, envoyAccount, envoyAccount, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			keys := testnats.NewCalloutKeys(t)
			var url string
			if row.private {
				url = testnats.StartWithCalloutAccounts(t, keys, testnats.CalloutAccounts{JetStream: jetStreamAccount, Clients: envoyAccount})
			} else {
				url = testnats.StartWithCallout(t, keys)
			}
			a := newSession(t, "ses_a", 15*time.Minute)
			settings := serviceSettings(t, url, keys)
			settings.Account = row.setting
			settings.Services = holdServices
			startServiceWith(t, settings, Deps{Introspect: introspector(a), ServiceToken: serviceTokens(tokens)}, Decide)
			for name, connect := range clients {
				t.Run(name, func(t *testing.T) {
					nc, err := connect(t, url, a)
					require.NoError(t, err, "the %s was not admitted", name)
					require.Equal(t, row.want, testnats.ConnAccount(t, nc), "the hub placed the %s in another account", name)
				})
			}
		})
	}
	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	seed, err := user.Seed()
	require.NoError(t, err)
	for name, raw := range map[string]string{
		"two tokens":            "a.b",
		"a space":               "ENVOY X",
		"the JetStream account": jetStreamAccount,
		"an nkey seed":          string(seed),
	} {
		t.Run("refused "+name, func(t *testing.T) {
			settings := serviceSettings(t, "nats://127.0.0.1:1", testnats.NewCalloutKeys(t))
			settings.Account = raw
			service, err := Start(t.Context(), settings, Deps{})
			if err == nil {
				service.Close()
			}
			require.ErrorContains(t, err, config.NATSAccountVariable)
			if raw != jetStreamAccount {
				require.NotContains(t, err.Error(), raw, "the refusal prints the value it refused")
			}
		})
	}
}
