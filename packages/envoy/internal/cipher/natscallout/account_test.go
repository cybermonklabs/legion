//go:build unix

package natscallout

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	envoyAccount     = "ENVOY"
	jetStreamAccount = natslayout.JetStreamAccount
)

func connectWithServiceToken(t *testing.T, url, raw string) (*nats.Conn, error) {
	t.Helper()
	nc, err := nats.Connect(url, nats.UserInfo(natscred.ServiceUser, raw), nats.Timeout(testwait.UntilGiveUp(t)), nats.NoReconnect())
	if err == nil {
		t.Cleanup(nc.Close)
	}
	return nc, err
}

func TestTheAnswerNamesTheConfiguredAccount(t *testing.T) {
	t.Parallel()
	now := time.Now()
	tokens := map[string]platformToken{
		"daemon-token":   {account: daemonAccount, issued: now, expiry: now.Add(time.Hour)},
		"operator-token": {account: operatorAccount, issued: now, expiry: now.Add(time.Hour)},
	}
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
		private             bool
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

func TestWebhookListenerWritesAndReadsTheImportedRedeliveryBucket(t *testing.T) {
	t.Parallel()
	const bucket = bus.WebhookRedeliveryBucket
	const key = "probe"
	value := []byte("written by the webhook listener")
	for _, account := range []string{config.GlobalNATSAccount, envoyAccount} {
		t.Run(account, func(t *testing.T) {
			keys := testnats.NewCalloutKeys(t)
			adminSeed, adminKey := testnats.User(t)
			accounts := testnats.CalloutAccounts{
				JetStream: jetStreamAccount,
				Clients:   envoyAccount,
				Services:  []string{"$JS.API.>", "$KV." + bucket + ".>"},
				Streamed:  []string{"$JS.API.>"},
			}
			url := testnats.StartWithCalloutAccounts(t, keys, accounts,
				testnats.StaticUser{NKey: adminKey, Publish: []string{"$JS.API.>"}, Subscribe: []string{"_INBOX.>"}})
			admin, err := testnats.ConnectSeed(t, url, adminSeed)
			require.NoError(t, err)
			defer admin.Close()
			adminJS, err := admin.JetStream()
			require.NoError(t, err)
			_, err = adminJS.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket})
			require.NoError(t, err, "could not create the bucket through the import")

			now := time.Now()
			tokens := map[string]platformToken{
				"webhook-listener-token": {account: webhookListenerAccount, issued: now, expiry: now.Add(time.Hour)},
			}
			settings := serviceSettings(t, url, keys)
			settings.Account = account
			startServiceWith(t, settings, Deps{ServiceToken: serviceTokens(tokens)}, Decide)

			nc, err := connectWithServiceToken(t, url, "webhook-listener-token")
			require.NoError(t, err)
			require.Equal(t, account, testnats.ConnAccount(t, nc))
			js, err := nc.JetStream(nats.MaxWait(5 * time.Second))
			require.NoError(t, err)
			_, err = js.Publish("$KV."+bucket+"."+key, value)
			if account == config.GlobalNATSAccount {
				require.ErrorIs(t, err, nats.ErrNoStreamResponse, "the account with no import got a reply to its write")
				return
			}
			require.NoError(t, err, "could not write the key through the import")
			kv, err := js.KeyValue(bucket)
			require.NoError(t, err)
			entry, err := kv.Get(key)
			require.NoError(t, err, "could not read the key through the import")
			require.Equal(t, value, entry.Value())
		})
	}
}
