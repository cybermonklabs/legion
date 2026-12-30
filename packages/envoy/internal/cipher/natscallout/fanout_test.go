//go:build unix

package natscallout

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// One ServiceAccount listed under both fan-out kinds gets, as the user fanout, the storing grant in
// FANOUT, and as fanout-answer the answering grant in CLIENTS, each owning fan-out's readers, at no
// step, at the first hold and at containment. Each login ends ten minutes after the request, or
// earlier with its token. A list without the entries, an unverified token, the user service and a
// user that is neither are refused.
func TestFanoutLoginsKeepTheirOwnGrantsAndTenMinuteEnd(t *testing.T) {
	const account = "system:serviceaccount:example-ns:fanout"
	services, err := config.ParseNATSServices("fanout/-/*="+account+" fanout-answer/-/*="+account, boot.Settings{})
	require.NoError(t, err)
	now := time.Now()
	deps := Deps{Now: func() time.Time { return now }, ServiceToken: serviceTokens(map[string]platformToken{
		"long":  {account: account, issued: now, expiry: now.Add(50 * time.Minute)},
		"short": {account: account, issued: now, expiry: now.Add(3 * time.Minute)},
	})}
	for _, row := range []struct {
		user, account string
		grant         natsgrant.Permissions
	}{
		{"fanout", natslayout.FanoutAccount, natsgrant.Fanout()},
		{"fanout-answer", natslayout.ClientsAccount, natsgrant.FanoutAnswer()},
	} {
		t.Run(row.user, func(t *testing.T) {
			for _, step := range []natslayout.Step{natslayout.StepNone, natslayout.StepFirstHold, natslayout.StepContainment} {
				for token, life := range map[string]time.Duration{"long": 10 * time.Minute, "short": 3 * time.Minute} {
					req := serviceRequest(token)
					req.User = row.user
					if step != natslayout.StepNone {
						req.ServerTags = []string{natslayout.StepTag(step)}
					}
					decision, err := Decide(t.Context(), deps, services, req)
					require.NoError(t, err, "%s at %s", token, step)
					require.Equal(t, row.grant, decision.Grant)
					require.Equal(t, natsgrant.FanoutOwner(), decision.Owner)
					require.Equal(t, now.Add(life), decision.Expires, "%s at %s", token, step)
					placed := row.account
					if step == natslayout.StepNone {
						placed = ""
					}
					require.Equal(t, placed, decision.Account)
					require.Equal(t, row.grant, issued(fixtureInventory(t), decision))
					_, err = Decide(t.Context(), deps, nil, req)
					var refusal *Refusal
					require.ErrorAs(t, err, &refusal)
					require.Equal(t, labelServiceNotListed, refusal.Label)
				}
			}
		})
	}
	for _, row := range []struct{ user, token string }{
		{"fanout", "unverified"},
		{"fanout-answer", "unverified"},
		{natscred.ServiceUser, "long"},
		{"fanout-other", "long"},
	} {
		req := serviceRequest(row.token)
		req.User = row.user
		_, err := Decide(t.Context(), deps, services, req)
		require.Error(t, err, "%s with %s", row.user, row.token)
	}
}

// On a hub with the callout, fan-out's ServiceAccount connects as both users: the storing login asks
// about its own login, and the answering login hears the question who follows a topic and answers
// under a listener's reply prefix. Another namespace's account of the same name is refused as each.
func TestFanoutServiceAccountSignsInUnderBothUsers(t *testing.T) {
	const account = "system:serviceaccount:example-ns:fanout"
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	url := testnats.StartWithCallout(t, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	settings := serviceSettings(t, url, keys)
	var err error
	settings.Services, err = config.ParseNATSServices("fanout/-/*="+account+" fanout-answer/-/*="+account, boot.Settings{})
	require.NoError(t, err)
	startServiceWith(t, settings, Deps{ServiceToken: readUnsignedToken}, Decide)
	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	token := unsignedServiceTokenUntil(account, time.Now().Add(time.Hour))
	for _, row := range []struct{ user, inbox string }{
		{"fanout", natsgrant.FanoutInbox},
		{"fanout-answer", ""},
	} {
		t.Run(row.user, func(t *testing.T) {
			options := []nats.Option{nats.UserInfo(row.user, token), nats.Timeout(testwait.UntilGiveUp(t)), nats.NoReconnect()}
			if row.inbox != "" {
				options = append(options, nats.CustomInboxPrefix(row.inbox))
			}
			conn, err := nats.Connect(url, options...)
			require.NoError(t, err)
			defer conn.Close()
			if row.user == "fanout" {
				info, err := conn.Request(natsgrant.LoginSubject, nil, testwait.UntilGiveUp(t))
				require.NoError(t, err)
				require.NotEmpty(t, info.Data)
			} else {
				question, err := conn.SubscribeSync("envoy.fanout.ask")
				require.NoError(t, err)
				require.NoError(t, conn.FlushTimeout(testwait.UntilGiveUp(t)))
				require.NoError(t, admin.Publish("envoy.fanout.ask", []byte("followers")))
				msg, err := question.NextMsg(testwait.UntilGiveUp(t))
				require.NoError(t, err)
				require.Equal(t, "followers", string(msg.Data))
				reply, err := admin.SubscribeSync("_INBOX_envoy._listener.fanout.example")
				require.NoError(t, err)
				require.NoError(t, admin.FlushTimeout(testwait.UntilGiveUp(t)))
				require.NoError(t, conn.Publish(reply.Subject, []byte("ses_a")))
				msg, err = reply.NextMsg(testwait.UntilGiveUp(t))
				require.NoError(t, err)
				require.Equal(t, "ses_a", string(msg.Data))
			}
			foreign := unsignedServiceTokenUntil("system:serviceaccount:other-ns:fanout", time.Now().Add(time.Hour))
			refused, err := nats.Connect(url, nats.UserInfo(row.user, foreign), nats.Timeout(testwait.UntilGiveUp(t)), nats.NoReconnect())
			if refused != nil {
				refused.Close()
			}
			require.ErrorIs(t, err, nats.ErrAuthorization)
		})
	}
}
