package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/programcalls"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const endpointsMachine = "test-machine"

type dispatchAnswerer func(ctx context.Context, endpoint string, request []byte) (string, any, *programcalls.DispatchRefusal)

func (answer dispatchAnswerer) AnswerDispatch(ctx context.Context, endpoint string, request []byte) (string, any, *programcalls.DispatchRefusal) {
	return answer(ctx, endpoint, request)
}

func noRoles(_ context.Context, _ string, request []byte) (string, any, *programcalls.DispatchRefusal) {
	const outcome = listenerwire.DispatchOutcomeRoles
	return outcome, listenerwire.SessionsRolesAnswer{
		RequestID: listenerwire.ReadDispatchRequestNames(request).RequestID, Outcome: outcome,
		Registered: []listenerwire.SessionRoles{}, Unregistered: []listenerwire.UnregisteredSession{},
	}, nil
}

type endpointsRig struct {
	served *dispatchEndpoints
	series dispatchEndpointSeries
	clock  *clocktest.Fake
	logs   logtest.Buffer
}

func startEndpoints(t *testing.T, client *bus.Client, answers dispatchAnswers) *endpointsRig {
	t.Helper()
	rig := &endpointsRig{series: newDispatchEndpointSeries(metrics.New()), clock: clocktest.New(time.Now())}
	served, err := newDispatchEndpoints(answers, client, rig.clock, endpointsMachine, rig.series, logging.NewWithWriter(endpointsMachine, &rig.logs))
	require.NoError(t, err)
	rig.served = served
	served.start()
	t.Cleanup(func() {
		if !served.stopped.Load() {
			served.stop(testwait.Context(t))
		}
	})
	return rig
}

func (rig *endpointsRig) counted(endpoint, outcome string) int64 {
	var total int64
	for _, sample := range rig.series.requests.Samples() {
		if slices.Equal(sample.Labels, endpointLabels(endpoint, outcome)) {
			total += sample.Value
		}
	}
	return total
}

func endpointsClient(t *testing.T, url string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	client, err := bus.Connect([]string{url}, options...)
	require.NoError(t, err)
	t.Cleanup(client.Close)
	return client
}

func servedEndpoints(t *testing.T, answers dispatchAnswers) (*endpointsRig, *nats.Conn) {
	t.Helper()
	url := testnats.URL(t)
	rig := startEndpoints(t, endpointsClient(t, url), answers)
	testwait.Eventually(t, "the server to hold each endpoint's subscription", rig.served.serves)
	conn := testnats.Connect(t, url, nats.CustomInboxPrefix(natsgrant.DispatchEndpointsReplyPrefix(endpointsMachine)))
	t.Cleanup(conn.Close)
	return rig, conn
}

func endpointSubject(t *testing.T, endpoint string) string {
	t.Helper()
	subject, err := native.DispatchEndpointSubject(endpoint, bus.ListenerSpelling(endpointsMachine))
	require.NoError(t, err)
	return subject
}

func endpointBody(t *testing.T, fields map[string]any) []byte {
	t.Helper()
	body := map[string]any{"request_id": id.New()}
	for name, value := range fields {
		body[name] = value
	}
	encoded, err := json.Marshal(body)
	require.NoError(t, err)
	return encoded
}

type endpointAnswer struct {
	RequestID    string `json:"request_id"`
	Outcome      string `json:"outcome"`
	Reason       string `json:"reason"`
	Error        string `json:"error"`
	RetryAfterMs int64  `json:"retry_after_ms"`
}

func readEndpointAnswer(t *testing.T, answer *nats.Msg) endpointAnswer {
	t.Helper()
	var decoded endpointAnswer
	require.NoError(t, json.Unmarshal(answer.Data, &decoded), string(answer.Data))
	return decoded
}

func askEndpoint(t *testing.T, conn *nats.Conn, endpoint string, fields map[string]any) endpointAnswer {
	t.Helper()
	request := endpointBody(t, fields)
	answer, err := conn.RequestWithContext(testnats.Context(t), endpointSubject(t, endpoint), request)
	require.NoError(t, err)
	decoded := readEndpointAnswer(t, answer)
	require.Equal(t, listenerwire.ReadDispatchRequestNames(request).RequestID, decoded.RequestID)
	return decoded
}

func requireUnavailable(t *testing.T, got endpointAnswer, reason string) {
	t.Helper()
	require.Equal(t, listenerwire.DispatchOutcomeUnavailable, got.Outcome)
	require.Equal(t, reason, got.Reason)
	require.NotEmpty(t, got.Error)
	require.EqualValues(t, listenerwire.DispatchRetryAfterMs, got.RetryAfterMs)
}

func TestARequestWhoseReplyIsNotDispatchsIsDropped(t *testing.T) {
	t.Parallel()
	const roles = native.DispatchEndpointSessionsRoles
	var asked atomic.Int64
	rig, conn := servedEndpoints(t, dispatchAnswerer(func(ctx context.Context, endpoint string, request []byte) (string, any, *programcalls.DispatchRefusal) {
		asked.Add(1)
		return noRoles(ctx, endpoint, request)
	}))
	prefix := natsgrant.DispatchReplyPrefix(endpointsMachine)
	foreign := []string{nats.InboxPrefix + "x", prefix + ".outbox.x", prefix + ".endpointsx.x"}
	var answers []*nats.Subscription
	for _, reply := range foreign {
		answered, err := conn.SubscribeSync(reply)
		require.NoError(t, err)
		answers = append(answers, answered)
		require.NoError(t, conn.PublishRequest(endpointSubject(t, roles), reply, endpointBody(t, nil)))
	}
	require.NoError(t, conn.Publish(endpointSubject(t, roles), endpointBody(t, nil)))
	testwait.Eventually(t, "each request with a foreign reply to be counted as dropped", func() bool {
		return rig.counted(roles, dispatchEndpointDropped) == int64(len(foreign)+1)
	})
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	for index, answered := range answers {
		held, _, err := answered.Pending()
		require.NoError(t, err)
		require.Zero(t, held, "a request with the reply %s is answered", foreign[index])
	}
	require.Zero(t, asked.Load(), "a dropped request reached its duty")

	require.Equal(t, listenerwire.DispatchOutcomeRoles, askEndpoint(t, conn, roles, nil).Outcome)
	require.EqualValues(t, 1, rig.counted(roles, listenerwire.DispatchOutcomeRoles))
}

func TestARequestPastTheBoundIsRefusedAsBusy(t *testing.T) {
	t.Parallel()
	const resolve, roles = native.DispatchEndpointSendsResolve, native.DispatchEndpointSessionsRoles
	entered, released := make(chan struct{}, dispatchEndpointsInFlight), make(chan struct{})
	rig, conn := servedEndpoints(t, dispatchAnswerer(func(ctx context.Context, endpoint string, request []byte) (string, any, *programcalls.DispatchRefusal) {
		if endpoint == resolve {
			entered <- struct{}{}
			<-released
		}
		return noRoles(ctx, endpoint, request)
	}))
	reply, answers := natsgrant.DispatchEndpointsReplyPrefix(endpointsMachine)+".held", make(chan *nats.Msg, dispatchEndpointsInFlight)
	_, err := conn.ChanSubscribe(reply, answers)
	require.NoError(t, err)
	for range dispatchEndpointsInFlight {
		require.NoError(t, conn.PublishRequest(endpointSubject(t, resolve), reply, endpointBody(t, nil)))
	}
	for index := range dispatchEndpointsInFlight {
		testwait.Receive(t, fmt.Sprintf("request %d of %d to reach its duty", index+1, dispatchEndpointsInFlight), entered)
	}

	requireUnavailable(t, askEndpoint(t, conn, roles, map[string]any{"session_id": "ses_busy"}), listenerwire.DispatchUnavailableBusy)

	testwait.Eventually(t, "the refusal in the log", func() bool {
		return len(parttest.Lines(rig.logs.String(), "listener answered a request to an endpoint for Dispatch", map[string]any{
			"endpoint": roles, "session_id": "ses_busy", "reason": listenerwire.DispatchUnavailableBusy,
		})) == 1
	})
	close(released)
	for index := range dispatchEndpointsInFlight {
		answer := testwait.Receive(t, fmt.Sprintf("the answer of held request %d", index+1), answers)
		require.Equal(t, listenerwire.DispatchOutcomeRoles, readEndpointAnswer(t, answer).Outcome)
	}
	testwait.Eventually(t, "the held requests to end", func() bool { return len(rig.served.inFlight) == 0 })
	require.Equal(t, listenerwire.DispatchOutcomeRoles, askEndpoint(t, conn, roles, nil).Outcome)
}

func TestAStopWithNoTimeLeftAnswersTheRequestsThatItTookAsBusy(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	client := endpointsClient(t, url)
	rig := startEndpoints(t, client, dispatchAnswerer(noRoles))
	testwait.Eventually(t, "the server to hold each endpoint's subscription", rig.served.serves)
	over, end := context.WithCancel(t.Context())
	end()
	rig.served.stop(over)
	require.False(t, rig.served.serves())
	taken, err := client.Connection().SubscribeSync("envoy.taken.before.the.stop")
	require.NoError(t, err)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	for _, endpoint := range native.DispatchEndpoints() {
		reply := natsgrant.DispatchEndpointsReplyPrefix(endpointsMachine) + ".late." + endpoint
		answers, err := conn.SubscribeSync(reply)
		require.NoError(t, err)
		require.NoError(t, conn.FlushWithContext(testnats.Context(t)))

		rig.served.take(&nats.Msg{Sub: taken, Subject: endpointSubject(t, endpoint), Reply: reply, Data: endpointBody(t, nil)})

		answer, err := answers.NextMsgWithContext(testnats.Context(t))
		require.NoError(t, err)
		requireUnavailable(t, readEndpointAnswer(t, answer), listenerwire.DispatchUnavailableBusy)
	}
}

func TestAPanicEndsItsRequestAlone(t *testing.T) {
	t.Parallel()
	const resolve, words = native.DispatchEndpointSendsResolve, "the words of this message"
	rig, conn := servedEndpoints(t, dispatchAnswerer(func(ctx context.Context, endpoint string, request []byte) (string, any, *programcalls.DispatchRefusal) {
		if endpoint == resolve {
			panic(words)
		}
		return noRoles(ctx, endpoint, request)
	}))

	acted := askEndpoint(t, conn, resolve, map[string]any{"read_only": false, "session_id": "ses_panicked"})
	read := askEndpoint(t, conn, resolve, map[string]any{"read_only": listenerwire.ResolveReadSend, "session_id": "ses_read"})

	requireUnavailable(t, acted, listenerwire.DispatchUnavailableMaybeStored)
	requireUnavailable(t, read, listenerwire.DispatchUnavailableFailed)
	testwait.Eventually(t, "the panicked requests to end", func() bool { return len(rig.served.inFlight) == 0 })
	logs := rig.logs.String()
	lines := parttest.Lines(logs, "listener panicked on a request to an endpoint for Dispatch", map[string]any{"level": "ERROR", "endpoint": resolve, "session_id": "ses_panicked"})
	require.Len(t, lines, 1)
	require.Contains(t, lines[0]["stack"], "AnswerDispatch")
	require.NotContains(t, logs+acted.Error, words, "a text of the request")
	require.Equal(t, listenerwire.DispatchOutcomeRoles, askEndpoint(t, conn, native.DispatchEndpointSessionsRoles, nil).Outcome)
}

func serverGrant(grant natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}
}

func endpointsGrant(t *testing.T, kind string, family natsgrant.FamilyGrant) natsgrant.Permissions {
	t.Helper()
	entry, err := natsgrant.ListenerEntry(kind, endpointsMachine, natslayout.StoreAccountWords(), true)
	require.NoError(t, err)
	return natsgrant.FamilyDeny(entry, family)
}

func TestARefusedSubscriptionForDispatchIsTriedAgain(t *testing.T) {
	t.Parallel()
	whole := endpointsGrant(t, natsgrant.KindDispatchListener, natsgrant.FamilyGrantDispatchListener)
	refusing := whole
	refusing.Subscribe = slices.DeleteFunc(slices.Clone(whole.Subscribe), func(entry string) bool {
		return strings.HasSuffix(entry, " "+bus.DispatchEndpointsQueue)
	})
	require.Len(t, refusing.Subscribe, len(whole.Subscribe)-len(native.DispatchEndpoints()))
	seed, public := testnats.User(t)
	user := func(grant natsgrant.Permissions) testnats.GrantedUser {
		return testnats.GrantedUser{Public: public, Grant: serverGrant(grant)}
	}
	server := testnats.StartGranted(t, user(refusing))
	rig := startEndpoints(t, endpointsClient(t, server.URL(), bus.WithEnvironment(testnats.SeedOnly(seed))), dispatchAnswerer(noRoles))
	testwait.Eventually(t, "the refusal in the log", func() bool {
		return len(parttest.Lines(rig.logs.String(), "listener holds no subscription to an endpoint for Dispatch; it subscribes again", nil)) > 0
	})
	require.False(t, rig.served.serves())

	rig.clock.AwaitArmedAt(t, "the pause before the next try", rig.clock.Now().Add(dispatchEndpointsRenewInterval))
	server.Regrant(t, user(whole))
	rig.clock.Advance(dispatchEndpointsRenewInterval)

	testwait.Eventually(t, "the server to hold each endpoint's subscription", rig.served.serves)
	conn := testnats.Connect(t, server.AdminURL, nats.CustomInboxPrefix(natsgrant.DispatchEndpointsReplyPrefix(endpointsMachine)))
	t.Cleanup(conn.Close)
	require.Equal(t, listenerwire.DispatchOutcomeRoles, askEndpoint(t, conn, native.DispatchEndpointSessionsRoles, nil).Outcome)
}

func TestTheEndpointsForDispatchRefuseAStaticNATSUser(t *testing.T) {
	t.Parallel()
	for login, refused := range map[string]bool{
		natscred.NkeySeedEnvVar: true, natscred.NkeySeedFileEnvVar: true,
		natscred.ServiceTokenFileEnvVar: false, natscred.ServiceGoogleAudienceEnvVar: false,
	} {
		for setting, wantOn := range map[string]bool{"on": true, "off": false, "": false} {
			env := map[string]string{dispatchEndpointsEnv: setting, login: "a login"}
			on, err := dispatchEndpointsSetting(func(name string) (string, bool) { value, set := env[name]; return value, set })
			if refused && wantOn {
				require.ErrorContains(t, err, dispatchEndpointsEnv+"=on with "+login+" set")
				require.ErrorContains(t, err, natscred.ServiceTokenFileEnvVar)
				continue
			}
			require.NoError(t, err, "%s with %s", setting, login)
			require.Equal(t, wantOn, on, "%s with %s", setting, login)
		}
	}
	_, err := dispatchEndpointsSetting(func(string) (string, bool) { return "yes", true })
	require.ErrorContains(t, err, dispatchEndpointsEnv)
}

func TestAListenerServesDispatchOnlyWhereItsSettingSaysSo(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	unfollow := map[string]any{"session_id": "ses_a", "topics": []string{"notifications.team.deploy"}, "asker": map[string]any{"kind": listenerwire.UnfollowAskerPerson}}
	start := func(t *testing.T, setting string) (*nats.Conn, func() *bool) {
		t.Helper()
		url := testnats.URL(t)
		listener := startListenerProcess(t, binary, url, endpointsMachine, dispatchEndpointsEnv+"="+setting)
		listener.waitHealthy(t)
		conn := testnats.Connect(t, url, nats.CustomInboxPrefix(natsgrant.DispatchEndpointsReplyPrefix(endpointsMachine)))
		t.Cleanup(conn.Close)
		return conn, func() *bool {
			t.Helper()
			status, body := callListener(t, listener.port, http.MethodGet, "/healthz", "")
			require.Equal(t, http.StatusOK, status, body)
			var health listenerwire.Health
			require.NoError(t, json.Unmarshal([]byte(body), &health))
			return health.DispatchEndpoints
		}
	}
	t.Run("off", func(t *testing.T) {
		t.Parallel()
		conn, said := start(t, "off")
		require.Nil(t, said())
		_, err := conn.RequestWithContext(testnats.Context(t), endpointSubject(t, native.DispatchEndpointInterestsUnfollow), endpointBody(t, unfollow))
		require.ErrorIs(t, err, nats.ErrNoResponders)
	})
	t.Run("on", func(t *testing.T) {
		t.Parallel()
		conn, said := start(t, "on")
		testwait.Eventually(t, "/healthz to say that the endpoints are served", func() bool {
			served := said()
			return served != nil && *served
		})
		require.Equal(t, listenerwire.DispatchOutcomeRemoved, askEndpoint(t, conn, native.DispatchEndpointInterestsUnfollow, unfollow).Outcome)
	})
	t.Run("on with a static NATS user", func(t *testing.T) {
		t.Parallel()
		seed, _ := testnats.User(t)
		listener := startListenerProcessAsIs(t, binary, testnats.URL(t), endpointsMachine, dispatchEndpointsEnv+"=on", natscred.NkeySeedEnvVar+"="+seed)
		listener.WaitExit(t, "it was started with "+dispatchEndpointsEnv+"=on and an nkey seed, which it must refuse")
		require.False(t, listener.Cmd.ProcessState.Success())
		require.Contains(t, listener.Output.String(), dispatchEndpointsEnv+"=on with "+natscred.NkeySeedEnvVar+" set")
	})
}
