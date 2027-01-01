//go:build unix

package natscallout

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

const (
	catchupAccount = "system:serviceaccount:example-ns:example-read-service"

	catchupHeartbeat   = "envoy.catchup.v1.heartbeat.session.ses_a.context-a"
	catchupQuestion    = "envoy.catchup.v1.old_mail.service.ses_a.context-a"
	catchupReply       = "_INBOX_envoy.session.ses_a.context-a.catchup.reply"
	catchupImportReply = "_R_.x"

	presenceKey    = "$KV.envoy_presence.ses_a.a1"
	readServiceKey = "$KV.envoy_presence._read_service"
	readServiceGet = "$JS.API.DIRECT.GET.KV_envoy_presence." + readServiceKey
	presenceStream = "KV_envoy_presence"
)

func catchupLogins(t testing.TB) []config.NATSService {
	t.Helper()
	logins, err := config.ParseNATSServices("catchup-store/-/*="+catchupAccount+" catchup-answer/-/*="+catchupAccount, boot.Settings{})
	require.NoError(t, err)
	return logins
}

func catchupServices(t testing.TB) []config.NATSService {
	t.Helper()
	others, err := config.ParseNATSServices("listener/example-hub/*="+listenerAccount+" daemon/-/*="+daemonAccount, boot.Settings{})
	require.NoError(t, err)
	return append(catchupLogins(t), others...)
}

func requestAs(user, token string) Request {
	req := serviceRequest(token)
	req.User = user
	return req
}

func TestOneTokenOfTheReadServiceGetsEachOfItsTwoLogins(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Second)
	for name, row := range map[string]struct{ token, login time.Duration }{
		"a token of an hour":    {time.Hour, 10 * time.Minute},
		"a token of 10 minutes": {10 * time.Minute, 10 * time.Minute},
		"a token of 7 minutes":  {7 * time.Minute, 7 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			deps := Deps{
				Now:          func() time.Time { return now },
				ServiceToken: serviceTokens(map[string]platformToken{"token": {account: catchupAccount, issued: now, expiry: now.Add(row.token)}}),
			}
			for user, login := range map[string]struct {
				grant    natsgrant.Permissions
				owner    natsgrant.ConsumerOwner
				families natsgrant.FamilyGrant
				denied   []string
			}{
				"catchup-store": {natsgrant.CatchupStore(), natsgrant.CatchupStoreOwner(), natsgrant.FamilyGrantCatchupStore,
					[]string{"$KV.envoy_presence.hold.barrier", "$KV.envoy_session_records.hold.barrier", "$KV.envoy_presence._listeners", "$KV.envoy_presence.hold.barrier.*", "$KV.envoy_session_records.hold.barrier.*"}},
				"catchup-answer": {grant: natsgrant.CatchupAnswer(), families: natsgrant.FamilyGrantNone},
			} {
				req := requestAs(user, "token")
				req.Received = now
				decision, err := Decide(t.Context(), deps, catchupServices(t), req)
				require.NoError(t, err, user)
				require.Equal(t, Decision{Name: user + "/" + catchupAccount, Grant: login.grant, Owner: login.owner, Families: login.families, Expires: now.Add(row.login), Drawn: true}, decision)
				want := login.grant
				want.PublishDeny = login.denied
				require.Equal(t, want, issued(fixtureInventory(t), decision), "the grant that %s is issued", user)
				require.Nil(t, guard(config.GlobalNATSAccount, decision), user)
			}
		})
	}
}

func TestOnlyTheReadServicesTokenGetsItsLoginsAndNoOther(t *testing.T) {
	t.Parallel()
	now := time.Now()
	token := func(account string) platformToken {
		return platformToken{account: account, issued: now, expiry: now.Add(time.Hour)}
	}
	const foreign = "system:serviceaccount:other-ns:example-read-service"
	deps := Deps{
		Now: func() time.Time { return now },
		ServiceToken: serviceTokens(map[string]platformToken{
			catchupAccount: token(catchupAccount), listenerAccount: token(listenerAccount),
			daemonAccount: token(daemonAccount), foreign: token(foreign),
			measureAccount: {account: measureAccount, google: true, issued: now, expiry: now.Add(time.Hour)},
		}),
	}
	both := catchupServices(t)
	onGoogle := catchupLogins(t)
	for i := range onGoogle {
		onGoogle[i].Account = identity.Account{Kind: google.Kind, Address: measureAccount}
	}
	storeAlone, err := config.ParseNATSServices("catchup-store/-/*="+catchupAccount, boot.Settings{})
	require.NoError(t, err)
	refused := func(services []config.NATSService, account, user, label, reason string) {
		t.Run(account+" as "+user, func(t *testing.T) {
			decision, err := Decide(t.Context(), deps, services, requestAs(user, account))
			var refusal *Refusal
			require.ErrorAs(t, err, &refusal, "admitted as %s", decision.Name)
			require.Equal(t, label, refusal.Label)
			require.Equal(t, reason, refusal.Reason)
		})
	}
	for _, user := range []string{"catchup-store", "catchup-answer"} {
		for _, account := range []string{listenerAccount, daemonAccount, foreign} {
			refused(both, account, user, labelServiceNotListed, "service not listed: "+account+" as user "+user)
		}
		refused(onGoogle, measureAccount, user, labelServiceNotListed, "service not listed: "+measureAccount+" as user "+user)
	}
	refused(both, catchupAccount, "service", labelServiceNotListed, "service not listed: "+catchupAccount)
	for _, user := range []string{"stepdown", "capture-read", "hold-census"} {
		refused(both, catchupAccount, user, labelServiceNotListed, "service not listed: "+catchupAccount+" as user "+user)
	}
	for _, user := range []string{"catchup", "catchup-census", "fanout-other", "Catchup-store", "catchup-answer "} {
		refused(both, catchupAccount, user, labelNoCredential, "no credential this hub admits")
	}
	refused(storeAlone, catchupAccount, "catchup-answer", labelServiceNotListed, "service not listed: "+catchupAccount+" as user catchup-answer")
}

type catchupHub struct {
	url   string
	admin *nats.Conn
}

func startCatchupHub(t *testing.T, widened natsgrant.Permissions) catchupHub {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	url := testnats.StartWithCallout(t, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	settings := serviceSettings(t, url, keys)
	settings.Services = catchupServices(t)
	startServiceWith(t, settings, Deps{ServiceToken: readUnsignedToken},
		func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
			decision, err := Decide(ctx, deps, services, req)
			if err == nil && len(widened.Publish)+len(widened.Subscribe) != 0 {
				decision.Grant.Publish = slices.DeleteFunc(slices.Concat(decision.Grant.Publish, widened.Publish), func(entry string) bool { return entry == natsgrant.LoginSubject })
				decision.Grant.Subscribe = slices.Concat(decision.Grant.Subscribe, widened.Subscribe)
			}
			return decision, err
		})
	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	testnats.CreateKeyValueOn(t, admin, &nats.KeyValueConfig{Bucket: "envoy_presence", Storage: nats.MemoryStorage})
	return catchupHub{url: url, admin: admin}
}

func (h catchupHub) flush(t *testing.T, login *nats.Conn) {
	t.Helper()
	for _, conn := range []*nats.Conn{login, h.admin} {
		require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	}
}

func (h catchupHub) publishes(t *testing.T, login *nats.Conn, subject string) bool {
	t.Helper()
	sub, err := h.admin.SubscribeSync(subject)
	require.NoError(t, err)
	h.flush(t, login)
	require.NoError(t, login.Publish(subject, []byte("probe")))
	h.flush(t, login)
	arrived, _, err := sub.Pending()
	require.NoError(t, err)
	require.NoError(t, sub.Unsubscribe())
	if arrived == 0 {
		require.ErrorContains(t, login.LastError(), `Permissions Violation for Publish to "`+subject+`"`)
	}
	return arrived > 0
}

func (h catchupHub) receives(t *testing.T, login *nats.Conn, subject, queue, probe string) bool {
	t.Helper()
	got := make(chan *nats.Msg, 1)
	sub, err := login.ChanQueueSubscribe(subject, queue, got)
	require.NoError(t, err)
	h.flush(t, login)
	require.NoError(t, h.admin.Publish(probe, []byte("probe")))
	require.NoError(t, h.admin.FlushWithContext(testnats.Context(t)))
	h.flush(t, login)
	_ = sub.Unsubscribe()
	if len(got) == 0 {
		require.ErrorContains(t, login.LastError(), `Permissions Violation for Subscription to "`+subject+`"`)
	}
	return len(got) > 0
}

func (h catchupHub) storesPresence(t *testing.T, subject string) bool {
	t.Helper()
	js, err := h.admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	message, err := js.GetLastMsg(presenceStream, subject)
	if err != nil {
		require.ErrorIs(t, err, nats.ErrMsgNotFound)
		return false
	}
	require.Equal(t, "probe", string(message.Data))
	return true
}

func TestTheAnsweringLoginAnswersSessionsAndWritesToNoStore(t *testing.T) {
	t.Parallel()
	refusedPublishes := []string{
		presenceKey, readServiceKey, readServiceGet,
		"$KV.envoy_role_claims.INFRA.controller", "$O.envoy_intake_bodies.C.x",
		"$JS.API.INFO", "$JS.API.STREAM.INFO." + presenceStream, "$JS.API.STREAM.MSG.GET." + presenceStream,
		"$JS.ACK." + presenceStream + ".reader.1.1.1.1.0",
		"notifications.agent.ses_a", "notifications.envoy.notice.ses_a",
		"_INBOX.other.reply", "_INBOX_envoy.session.ses_a.context-a.reply", "_INBOX_envoy.session.ses_a.context-a.roles.reply",
		natsgrant.CatchupStoreInbox + ".reply", catchupImportReply, catchupHeartbeat,
	}
	refusedSubscribes := []string{
		natsgrant.CatchupHeartbeats + " another-queue", "envoy.catchup.v1.old_mail.session.*.*", "envoy.catchup.v1.read.session.*.*", "envoy.catchup.v1.read.session.*.* another-queue",
		catchupReply, natsgrant.CatchupStoreInbox + ".reply", "_INBOX.other.reply",
	}
	for _, row := range []struct {
		name    string
		widened natsgrant.Permissions
		reaches bool
	}{
		{"as-answered", natsgrant.Permissions{}, false},
		{"control-a-wider-grant", natsgrant.Permissions{Publish: refusedPublishes, Subscribe: refusedSubscribes}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startCatchupHub(t, row.widened)
			option, _ := natscred.CatchupAnswer(hourLong(catchupAccount))
			login := connectWith(t, hub.url, option, "").Conn

			_, err := login.QueueSubscribe(natsgrant.CatchupHeartbeats, natsgrant.CatchupQueue, func(msg *nats.Msg) { _ = msg.Respond([]byte("answer")) })
			require.NoError(t, err)
			hub.flush(t, login)
			answers := make(chan *nats.Msg, 1)
			_, err = hub.admin.ChanSubscribe(catchupReply, answers)
			require.NoError(t, err)
			require.NoError(t, hub.admin.PublishRequest(catchupHeartbeat, catchupReply, []byte("heartbeat")))
			require.Equal(t, "answer", string(testwait.Receive(t, "the answer to a heartbeat", answers).Data))
			require.NoError(t, login.LastError())

			for _, subject := range refusedPublishes {
				require.Equal(t, row.reaches, hub.publishes(t, login, subject), "a publish on %s", subject)
			}
			for _, key := range []string{presenceKey, readServiceKey} {
				require.Equal(t, row.reaches, hub.storesPresence(t, key), "%s is stored", key)
			}
			require.True(t, hub.receives(t, login, natsgrant.CatchupHeartbeats, "", catchupHeartbeat), "the heartbeats with no queue")
			for _, subject := range []string{catchupQuestion, natsgrant.CatchupAnswerInbox + ".a.b"} {
				require.True(t, hub.publishes(t, login, subject), "a publish on %s", subject)
			}
			require.True(t, hub.receives(t, login, natsgrant.CatchupOldMail, "", catchupQuestion), "the questions for old mail with no queue")
			require.True(t, hub.receives(t, login, natsgrant.CatchupAnswerInbox+".>", "", natsgrant.CatchupAnswerInbox+".a.b"), "the word that comes back")
			for _, subject := range []string{"envoy.catchup.v1.list.session.*.*", "envoy.catchup.v1.mail.session.*.*", "envoy.catchup.v1.receipt.session.*.*", "envoy.catchup.v1.refuse.session.*.*", "envoy.catchup.v1.read.session.*.*"} {
				probe := strings.ReplaceAll(subject, "*.*", "ses_a.context-a")
				require.True(t, hub.receives(t, login, subject, natsgrant.CatchupQueue, probe))
			}
			for _, entry := range refusedSubscribes {
				subject, queue, _ := strings.Cut(entry, " ")
				probe := strings.NewReplacer("*.*", "ses_a.context-a").Replace(subject)
				require.Equal(t, row.reaches, hub.receives(t, login, subject, queue, probe), "a subscription to %s", entry)
			}
		})
	}
}

func TestTheAnsweringLoginHearsWhenItsConnectionEnds(t *testing.T) {
	t.Parallel()
	hub := startCatchupHub(t, natsgrant.Permissions{})
	option, _ := natscred.CatchupAnswer(hourLong(catchupAccount))
	login := connectWith(t, hub.url, option, natsgrant.CatchupAnswerInbox).Conn
	answer, err := login.RequestWithContext(testnats.Context(t), natsgrant.LoginSubject, nil)
	require.NoError(t, err)
	var info struct {
		Data struct {
			Expires time.Duration `json:"expires"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(answer.Data, &info), "%s", answer.Data)
	require.Positive(t, info.Data.Expires, "%s", answer.Data)
	require.LessOrEqual(t, info.Data.Expires, natsgrant.MailLoginLife)
}

func TestTheStorageLoginWritesPresencesAndPublishesOnNoReplyAddress(t *testing.T) {
	t.Parallel()
	refusedPublishes := []string{
		catchupReply, catchupImportReply, "_INBOX_envoy.session.ses_a.context-a.roles.reply", "_INBOX.other.reply", catchupHeartbeat,
		catchupQuestion, natsgrant.CatchupAnswerInbox + ".reply",
		"$KV.envoy_role_claims.INFRA.controller", "$O.envoy_intake_bodies.C.x",
		"$JS.API.DIRECT.GET." + presenceStream, "$JS.API.DIRECT.GET." + presenceStream + "." + presenceKey,
		"$JS.API.INFO", "$JS.API.STREAM.MSG.DELETE." + presenceStream, "$JS.API.STREAM.PURGE." + presenceStream,
		"$JS.API.STREAM.DELETE." + presenceStream, "$JS.API.CONSUMER.CREATE." + presenceStream + ".reader",
		"notifications.agent.ses_a",
	}
	refusedSubscribes := []string{natsgrant.CatchupHeartbeats, natsgrant.CatchupOldMail, catchupReply, natsgrant.CatchupAnswerInbox + ".reply", "_INBOX.other.reply", presenceKey}
	for _, row := range []struct {
		name    string
		widened natsgrant.Permissions
		reaches bool
	}{
		{"as-answered", natsgrant.Permissions{}, false},
		{"control-a-wider-grant", natsgrant.Permissions{
			Publish: refusedPublishes, Subscribe: append([]string{natsgrant.CatchupHeartbeats + " " + natsgrant.CatchupQueue}, refusedSubscribes...),
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startCatchupHub(t, row.widened)
			option, _ := natscred.CatchupStore(hourLong(catchupAccount))
			login := connectWith(t, hub.url, option, natsgrant.CatchupStoreInbox).Conn

			for _, key := range []string{presenceKey, readServiceKey} {
				raw, err := login.RequestWithContext(testnats.Context(t), key, []byte("probe"))
				require.NoError(t, err, "the write of %s", key)
				var stored struct {
					Stream string `json:"stream"`
					Seq    uint64 `json:"seq"`
				}
				require.NoError(t, json.Unmarshal(raw.Data, &stored), "%s", raw.Data)
				require.Equal(t, presenceStream, stored.Stream, "%s", raw.Data)
				require.NotZero(t, stored.Seq, "%s", raw.Data)
				require.True(t, hub.storesPresence(t, key), "%s is stored", key)
			}
			own, err := login.RequestWithContext(testnats.Context(t), readServiceGet, nil)
			require.NoError(t, err)
			require.Equal(t, "probe", string(own.Data), "the read service's own key")
			js, err := login.JetStream(testnats.MaxWait(t))
			require.NoError(t, err)
			info, err := js.StreamInfo(presenceStream)
			require.NoError(t, err)
			require.Equal(t, presenceStream, info.Config.Name)
			read, err := js.GetLastMsg(presenceStream, presenceKey)
			require.NoError(t, err)
			require.Equal(t, "probe", string(read.Data), "a session's presence")
			require.NoError(t, login.LastError())

			for _, subject := range refusedPublishes {
				require.Equal(t, row.reaches, hub.publishes(t, login, subject), "a publish on %s", subject)
			}
			require.Equal(t, row.reaches, hub.receives(t, login, natsgrant.CatchupHeartbeats, natsgrant.CatchupQueue, catchupHeartbeat), "the heartbeats in the queue")
			for _, subject := range refusedSubscribes {
				probe := strings.NewReplacer("*.*", "ses_a.context-a").Replace(subject)
				require.Equal(t, row.reaches, hub.receives(t, login, subject, "", probe), "a plain subscription to %s", subject)
			}
		})
	}
}

type fixedToken string

func (t fixedToken) Read() (string, error) { return string(t), nil }

func TestTheHubEndsEachLoginOfTheReadServiceAfterItsLifeAndTakesItsTokenAgain(t *testing.T) {
	t.Parallel()
	const left = 5 * time.Second
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	settings := serviceSettings(t, url, keys)
	settings.Services = catchupServices(t)
	startServiceWith(t, settings, Deps{ServiceToken: readUnsignedToken}, func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
		decision, err := Decide(ctx, deps, services, req)
		decision.Expires = decision.Expires.Add(left - 10*time.Minute)
		return decision, err
	})

	daemon := connectService(t, url, hourLong(daemonAccount), "")
	logins := map[string]*operatorConn{}
	token := fixedToken(unsignedServiceTokenUntil(catchupAccount, time.Now().Add(time.Hour)))
	began := time.Now()
	for user, credential := range map[string]func(natscred.TokenReader) (nats.Option, natscred.Keeper){
		"catchup-store": natscred.CatchupStore, "catchup-answer": natscred.CatchupAnswer,
	} {
		option, _ := credential(token)
		logins[user] = connectWith(t, url, option, "")
	}
	for user, login := range logins {
		testwait.Receive(t, "the end of "+user+"'s connection", login.disconnected)
		require.Less(t, time.Since(began), time.Minute, "%s's connection outlived its login", user)
		testwait.Receive(t, user+"'s next connection", login.reconnected)
		require.True(t, login.errs.seen(nats.ErrAuthExpired.Error()), "%s's connection ended for another reason: %s", user, login.errs)
	}
	require.Empty(t, daemon.disconnected, "a login of another kind ended with the read service's")
}
