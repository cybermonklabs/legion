package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestDispatchStartupUsesItsConfiguredInbox(t *testing.T) {
	t.Parallel()
	const prefix = "_INBOX_envoy.dispatch.host%2Eexample"
	seed, public := testnats.User(t)
	hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish: testnats.GrantRules{Allow: []string{">"}}, Subscribe: testnats.GrantRules{Allow: []string{prefix + ".>", "notifications.>"}},
	}})
	admin := testnats.Connect(t, hub.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	stream := nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage}
	_, err = js.AddStream(&stream)
	require.NoError(t, err)
	testnats.CreateKeyValueOn(t, admin, &nats.KeyValueConfig{Bucket: native.ContextRecordsBucket})
	env := bootEnvironment(map[string]string{"NATS_NKEY_SEED": seed, "ENVOY_MACHINE_ID": "host.example", "DISPATCH_INBOX_PREFIX": prefix, "DISPATCH_NATIVE_REMOVAL_STEP": "on"})
	boot, err := resolveBootConfig(env)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	state := &startupState{ctx: ctx, env: env, boot: boot, envoyConfig: &config.EnvoyConfig{}}
	state.envoyConfig.Envoy.NatsURLs = []string{hub.URL()}
	closeRelay, closePublisher := state.connectMessageBus()
	defer closePublisher()
	closeRelay = sync.OnceFunc(closeRelay)
	defer closeRelay()
	read, stop := context.WithTimeout(testwait.Context(t), time.Second)
	defer stop()
	_, err = state.natsClient.NotificationStreamInfo(read)
	require.NoError(t, err)
	served, err := state.servedReader.ReadServed(read)
	require.NoError(t, err)
	require.False(t, served)
	unfollow, err := listenerwire.CatchupDispatchUnfollowSubject("host%2Eexample")
	require.NoError(t, err)
	unfollowReplies := make(chan string, 1)
	_, err = admin.Subscribe(unfollow, func(request *nats.Msg) {
		asked, err := listenerwire.DecodeCatchup[listenerwire.CatchupDispatchUnfollowRequest](request.Data)
		if err != nil {
			t.Error(err)
			return
		}
		answer, err := listenerwire.EncodeCatchup(listenerwire.CatchupDispatchUnfollowAnswer{RequestID: asked.RequestID,
			Result: &listenerwire.CatchupDispatchUnfollowResult{Change: asked.Change, Contexts: 1}})
		if err != nil {
			t.Error(err)
			return
		}
		unfollowReplies <- request.Reply
		_ = request.Respond(answer)
	})
	require.NoError(t, err)
	require.NoError(t, admin.Flush())
	require.NotNil(t, state.nativeRemoval)
	removal, err := state.nativeRemoval.Remove(read, api.NativeRemovalRequest{SessionID: "ses_prefix", Change: strings.Repeat("a", 32),
		Topics: []string{"notifications.dispatch.issue.TEST-1.>"}, Asker: api.Asker{Kind: api.AskerPerson, ID: "alice"}})
	require.NoError(t, err)
	require.Equal(t, uint64(1), removal.Contexts)
	require.True(t, strings.HasPrefix(testwait.Receive(t, "the removal's request", unfollowReplies), prefix+"."))
	for _, connect := range []struct {
		name string
		open func(string) (*bus.Client, error)
	}{{"delivery", state.connectIntake}, {"jobs", state.connectIntake}, {"legion", state.connectIntake}, {"dedicated-ci", state.connectCIIntake}} {
		t.Run(connect.name, func(t *testing.T) {
			client, err := connect.open(connect.name)
			require.NoError(t, err)
			defer client.Close()
			_, err = client.NotificationStreamInfo(read)
			require.NoError(t, err)
		})
	}
	expiry, err := state.connectKeptExpiries()
	require.NoError(t, err)
	defer expiry.Close()
	_, err = expiry.Next(read, 1)
	require.ErrorIs(t, err, nats.ErrMsgNotFound)
	_, err = js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.PrivateProjectsBucket, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	private, err := state.connectPrivateProjects()
	require.NoError(t, err)
	defer private.Close()
	testwait.Eventually(t, "the private-project connection", private.Connected)
	_, err = private.Sync(read, func(context.Context) ([]string, error) { return []string{"PRIV"}, nil })
	require.NoError(t, err)
	relay, err := state.connectRelay()
	require.NoError(t, err)
	defer relay.Close()
	replySubjects := make(chan string, 1)
	_, err = admin.Subscribe("agentstream.ses_connection.control", func(request *nats.Msg) {
		replySubjects <- request.Reply
		_ = request.Respond([]byte("answered"))
	})
	require.NoError(t, err)
	require.NoError(t, admin.Flush())
	prefixed := envoybus.SessionRequest{SessionID: "ses_connection", Family: envoybus.SessionReplyPrefixed, Body: []byte("{}")}
	testwait.Eventually(t, "the relay's connection to carry a request under its prefix", func() bool {
		answer, err := relay.RequestSessionReply(ctx, ctx, prefixed)
		return err == nil && string(answer) == "answered"
	})
	require.Contains(t, <-replySubjects, prefix+".session.ses_connection.")
	for _, request := range []struct {
		name string
		call func(context.Context) error
	}{
		{"replay", func(ctx context.Context) error { _, err := state.agentStream.Replay(ctx, "ses_prefix"); return err }},
		{"history", func(ctx context.Context) error {
			_, err := state.agentStream.History(ctx, "ses_prefix", "")
			return err
		}},
		{"interrupt", func(ctx context.Context) error {
			_, err := state.agentStream.Interrupt(ctx, ctx, "ses_prefix", "turn")
			return err
		}},
	} {
		t.Run(request.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(testwait.Context(t), 50*time.Millisecond)
			defer cancel()
			err := request.call(ctx)
			if request.name == "interrupt" {
				require.ErrorIs(t, err, agentstream.ErrNoAnswer)
			} else {
				require.ErrorIs(t, err, context.DeadlineExceeded)
			}
		})
	}
	response := httptest.NewRecorder()
	healthzHandler(nil, clock.Real(), clock.Deadline{}, natsHealth{client: state.natsClient, presence: state.presence, inboxPrefix: boot.NATSInboxPrefix}, nil, nil, "prefix-proof", nil, nil, issuers{}, nil, nil)(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var health map[string]any
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &health))
	require.Equal(t, prefix, health["inbox_prefix"])
	require.Equal(t, "prefix-proof", health["commit"])
	control, err := bus.Connect([]string{hub.URL()}, bus.WithEnvironment(env.lookup), bus.WithConnectInBackground())
	require.NoError(t, err)
	defer control.Close()
	request, done := context.WithTimeout(testwait.Context(t), 100*time.Millisecond)
	defer done()
	_, err = control.NotificationStreamInfo(request)
	require.Error(t, err, "the same credential without the prefix must not receive its replies")
	state.boot.NATSInboxPrefix = ""
	for _, connect := range []func(string) (*bus.Client, error){state.connectIntake, state.connectCIIntake} {
		client, err := connect("control")
		require.NoError(t, err)
		defer client.Close()
		ctx, cancel := context.WithTimeout(testwait.Context(t), 50*time.Millisecond)
		_, err = client.NotificationStreamInfo(ctx)
		cancel()
		require.Error(t, err)
	}
	oldExpiry, err := state.connectKeptExpiries()
	require.NoError(t, err)
	defer oldExpiry.Close()
	ctx, stopExpiry := context.WithTimeout(testwait.Context(t), 50*time.Millisecond)
	_, err = oldExpiry.Next(ctx, 1)
	stopExpiry()
	require.Error(t, err)
	require.NotErrorIs(t, err, nats.ErrMsgNotFound)
	oldPrivate, err := state.connectPrivateProjects()
	require.NoError(t, err)
	defer oldPrivate.Close()
	testwait.Eventually(t, "the control private-project connection", oldPrivate.Connected)
	ctx, stopPrivate := context.WithTimeout(testwait.Context(t), 50*time.Millisecond)
	_, err = oldPrivate.Sync(ctx, func(context.Context) ([]string, error) { return []string{"OTHER"}, nil })
	stopPrivate()
	require.Error(t, err)
	oldRelay, err := state.connectRelay()
	require.NoError(t, err)
	defer oldRelay.Close()
	ctx, stopRelay := context.WithTimeout(testwait.Context(t), 50*time.Millisecond)
	_, err = oldRelay.RequestSessionReply(ctx, ctx, prefixed)
	stopRelay()
	require.Error(t, err)
	require.NotErrorIs(t, err, context.DeadlineExceeded)
	require.Empty(t, replySubjects)
	require.Equal(t, 1, openConnectionsNamed(t, hub.Server, nativeRemovalConnection))
	closeRelay()
	testwait.Eventually(t, "the remover's connection to close with the relay's", func() bool {
		return openConnectionsNamed(t, hub.Server, nativeRemovalConnection) == 0
	})
}

func TestHealthzReportsTheDefaultInbox(t *testing.T) {
	t.Parallel()
	response := httptest.NewRecorder()
	healthzHandler(nil, clock.Real(), clock.Deadline{}, natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil, nil)(response, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/healthz", nil))
	var health map[string]any
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &health))
	require.Equal(t, "_INBOX", health["inbox_prefix"])
}
