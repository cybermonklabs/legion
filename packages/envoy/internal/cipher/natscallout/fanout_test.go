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

const fanoutAccount = "system:serviceaccount:example-ns:example-fanout"

func fanoutLogins(t testing.TB) []config.NATSService {
	t.Helper()
	logins, err := config.ParseNATSServices("fanout/-/*="+fanoutAccount+" fanout-answer/-/*="+fanoutAccount, boot.Settings{})
	require.NoError(t, err)
	return logins
}

func TestOneTokenOfFanoutGetsEachOfItsTwoLogins(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Second)
	deps := Deps{Now: func() time.Time { return now }, ServiceToken: serviceTokens(map[string]platformToken{
		"hour":   {account: fanoutAccount, issued: now, expiry: now.Add(time.Hour)},
		"short":  {account: fanoutAccount, issued: now, expiry: now.Add(3 * time.Minute)},
		"others": {account: "system:serviceaccount:other-ns:example-fanout", issued: now, expiry: now.Add(time.Hour)},
	})}
	for _, row := range []struct {
		user, placed string
		grant        natsgrant.Permissions
		owner        natsgrant.ConsumerOwner
	}{
		{"fanout", natslayout.FanoutAccount, natsgrant.Fanout(), natsgrant.FanoutOwner()},
		{"fanout-answer", natslayout.ClientsAccount, natsgrant.FanoutAnswer(), natsgrant.ConsumerOwner{}},
	} {
		for step, account := range map[natslayout.Step]string{natslayout.StepNone: "", natslayout.StepFirstHold: row.placed, natslayout.StepContainment: row.placed} {
			for token, life := range map[string]time.Duration{"hour": 10 * time.Minute, "short": 3 * time.Minute} {
				t.Run(row.user+"/"+string(step)+"/"+token, func(t *testing.T) {
					req := requestAs(row.user, token)
					req.Received = now
					if step != natslayout.StepNone {
						req.ServerTags = []string{natslayout.StepTag(step)}
					}
					decision, err := Decide(t.Context(), deps, fanoutLogins(t), req)
					require.NoError(t, err)
					require.Equal(t, Decision{Name: row.user + "/" + fanoutAccount, Grant: row.grant, Expires: now.Add(life),
						Owner: row.owner, Account: account}, decision)
					require.Equal(t, row.grant, issued(fixtureInventory(t), decision), "the grant as issued")
				})
			}
		}
	}
	for name, req := range map[string]Request{
		"another account storing":   requestAs("fanout", "others"),
		"another account answering": requestAs("fanout-answer", "others"),
		"the user of most services": requestAs(natscred.ServiceUser, "hour"),
		"a user of no kind":         requestAs("fanout-other", "hour"),
	} {
		_, err := Decide(t.Context(), deps, fanoutLogins(t), req)
		var refusal *Refusal
		require.ErrorAs(t, err, &refusal, name)
	}
}

func TestFanoutAsksItsLoginAndAnswersDispatchOnARealHub(t *testing.T) {
	keys := testnats.NewCalloutKeys(t)
	dispatchSeed, dispatchKey := testnats.User(t)
	dispatch := natsgrant.Dispatch("example-dispatch", natslayout.StoreAccountWords())
	url := testnats.StartWithCallout(t, keys, testnats.StaticUser{NKey: dispatchKey, Publish: dispatch.Publish, Subscribe: dispatch.Subscribe})
	settings := serviceSettings(t, url, keys)
	settings.Services = fanoutLogins(t)
	now := time.Now()
	startServiceWith(t, settings, Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"token":  {account: fanoutAccount, issued: now, expiry: now.Add(time.Hour)},
		"others": {account: "system:serviceaccount:other-ns:example-fanout", issued: now, expiry: now.Add(time.Hour)},
	})}, Decide)
	connect := func(user, token string, options ...nats.Option) (*nats.Conn, error) {
		conn, err := nats.Connect(url, append(options, nats.UserInfo(user, token), nats.Timeout(testwait.UntilGiveUp(t)), nats.NoReconnect())...)
		if err == nil {
			t.Cleanup(conn.Close)
		}
		return conn, err
	}
	for _, user := range []string{"fanout", "fanout-answer"} {
		_, err := connect(user, "others")
		require.ErrorIs(t, err, nats.ErrAuthorization, user)
	}

	store, err := connect("fanout", "token", nats.CustomInboxPrefix(natsgrant.FanoutInbox))
	require.NoError(t, err)
	login, err := store.Request(natsgrant.LoginSubject, nil, testwait.UntilGiveUp(t))
	require.NoError(t, err)
	require.Contains(t, string(login.Data), "fanout")

	answering, err := connect("fanout-answer", "token")
	require.NoError(t, err)
	_, err = answering.Subscribe(natsgrant.FanoutAsk, func(question *nats.Msg) { _ = question.Respond([]byte("ses_a")) })
	require.NoError(t, err)
	require.NoError(t, answering.FlushTimeout(testwait.UntilGiveUp(t)))
	asking, err := testnats.ConnectSeed(t, url, dispatchSeed, nats.CustomInboxPrefix(natsgrant.FanoutDispatchAnswers))
	require.NoError(t, err)
	t.Cleanup(asking.Close)
	answer, err := asking.Request(natsgrant.FanoutAsk, []byte("followers"), testwait.UntilGiveUp(t))
	require.NoError(t, err)
	require.Equal(t, "ses_a", string(answer.Data))
}

func TestFanoutSigninAnswerSize(t *testing.T) {
	t.Parallel()
	edge := newSizeRig(t, noHub, testnats.NewCalloutKeys(t), config.NATSServiceKind(largestSubject.kind))
	longest := edge.longestAccepted(t)
	for projects := 1; projects <= longest; projects++ {
		t.Logf("%d projects of %d bytes and %d machine ids: the longest answer is %d bytes", projects, len(longestProjectKeys(1)[0]), listedMachines, edge.sent(t, edge.listing(t, projects), largestSubject))
	}
	fanout := newSizeRig(t, noHub, testnats.NewCalloutKeys(t), config.NATSFanout, config.NATSFanoutAnswer)
	settings := fanout.listing(t, longest)
	for _, step := range []natslayout.Step{natslayout.StepNone, natslayout.StepFirstHold, natslayout.StepContainment} {
		for _, kind := range []config.NATSServiceKind{config.NATSFanout, config.NATSFanoutAnswer} {
			bytes := fanout.sent(t, settings, answerSubject{kind: string(kind), step: step})
			t.Logf("%s at step %q, %d projects: %d bytes", kind, step, longest, bytes)
			require.LessOrEqual(t, bytes, answerLimit)
		}
	}
}
