//go:build natslive

package core_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func init() {
	runTests = func(m *testing.M) int {
		const processes = 2
		return storetest.RunProcesses(processes, processes, func(int) int {
			return cmdtest.Main(m)
		}, false)
	}
}

const (
	liveMachineID    = "example-host-a"
	liveHubMachineID = "example-hub"
	liveSession      = "s1"
	liveRole         = "example-role"
)

var serverViolation = regexp.MustCompile(`(Publish|Subscription) Violation - .*?Subject "([^"]*)"`)

func TestHostPermissionsOnRealServers(t *testing.T) {
	t.Parallel()
	listener := buildTestListener(t)
	t.Run("the listener reaches healthy and every session registration is refused by name", func(t *testing.T) {
		t.Parallel()
		seed, server, uri := startHostGrantServer(t, listener, core.HostPermissions(liveMachineID))
		held := cmdtest.HoldPort(t)
		port := held.Port
		process := startListenerConfig(t, listener, uri, seed, held, core.ListenerConfig{
			MachineID: liveMachineID, HostListener: true,
		})
		t.Logf("healthy /healthz body: %s", requireHealthy(t, process, port, listenerHealthy))

		conn, errs := connect(t, uri, seed)
		_, err := conn.SubscribeSync(contracts.AgentStreamControlSubject(liveSession))
		require.NoError(t, err)
		require.NoError(t, conn.Publish(contracts.AgentStreamFramesSubject(liveSession), []byte(`[]`)))
		require.NoError(t, conn.FlushWithContext(testnats.Context(t)))

		refusedStatus, refusal := postListenerHost(t, port, "/v1/interests/subscribe",
			`{"session_id":"`+liveSession+`","topics":["notifications.team.deploy-squad"],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"live-epoch"}}`,
			"127.0.0.1:"+strconv.Itoa(port))
		require.Equal(t, http.StatusServiceUnavailable, refusedStatus,
			"the registration's answer: %s\n%s", refusal, process.Output.String())
		require.Contains(t, refusal, `"reason":"no_grant"`, "the registration's answer: %s", refusal)
		entryStatus, entry := getListener(t, port, "/v1/registry/"+liveSession)
		require.Equal(t, http.StatusNotFound, entryStatus,
			"the refused registration left %s in the registry: %s", liveSession, entry)

		adhoc, err := conn.SubscribeSync("notifications.team.>")
		require.NoError(t, err)
		require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
		postListener(t, process, port, "/v1/messages/publish", `{"topic":"notifications.team.deploy-squad","message":"example ad-hoc message"}`)
		team, _ := nextEnvelope(t, process, adhoc)
		require.Equal(t, "notifications.team.deploy-squad", team.Topic)
		require.NoError(t, conn.Publish("outside.example", nil))
		requireViolation(t, conn, errs, `Publish to "outside.example"`)
		for _, v := range violationsOnceLogged(t, server, "outside.example") {
			require.True(t, v[2] == "outside.example" || sessionConsumerCall(v[2]),
				"the server refused what the grant should allow: %s", v[0])
		}
	})
	t.Run("without its durable's consumer create the listener never reaches healthy", func(t *testing.T) {
		t.Parallel()
		const removed = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.listener-example-host-a"
		grant := core.HostPermissions(liveMachineID)
		held := len(grant.Publish.Allow)
		grant.Publish.Allow = slices.DeleteFunc(grant.Publish.Allow, func(entry string) bool { return entry == removed })
		require.Len(t, grant.Publish.Allow, held-1, "the grant does not hold %s", removed)

		seed, server, uri := startHostGrantServer(t, listener, grant)
		served := cmdtest.HoldPort(t)
		process := startListenerConfig(t, listener, uri, seed, served, core.ListenerConfig{MachineID: liveMachineID, HostListener: true})
		requireRetryingNeverHealthy(t, process, served.Port)
		output := process.Output.String()
		require.NotContains(t, output, "subscribe refused, shutting down")
		logged := violationsOnceLogged(t, server, removed)
		for _, v := range logged {
			require.Equal(t, []string{"Publish", removed}, v[1:], "the server refused something else too: %s", v[0])
		}
		t.Logf("server violation (%d alike): %s", len(logged), logged[0][0])
		require.Contains(t, output, `bus: NATS denied the publish to \"`+removed)
	})
}

func TestListenerAndCredentialFreeSessionsOnRealServers(t *testing.T) {
	t.Parallel()
	listener := buildTestListener(t, "-X main.relayPauseFirstBuild=250ms", "-X main.relayReceiptWaitBuild=500ms")
	seed, server, uri := startSplitServer(t)
	process, port := startListener(t, listener, uri, seed)
	t.Logf("healthy /healthz body: %s", requireHealthy(t, process, port, listenerHealthy))

	conn, errs := connect(t, uri, "")
	relayed := subscribeRelayed(t, conn, liveSession)
	_, err := conn.SubscribeSync(contracts.AgentStreamControlSubject(liveSession))
	require.NoError(t, err)
	require.NoError(t, conn.Publish(contracts.AgentStreamFramesSubject(liveSession), []byte(`[]`)))
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))

	answer := postListener(t, process, port, "/v1/interests/subscribe", `{"session_id":"`+liveSession+
		`","topics":["notifications.team.deploy-squad"],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"live-epoch"}}`)
	require.Contains(t, answer, `"mode":"consumer"`, "the registration's answer: %s", answer)
	require.Contains(t, answer, `"subject":"`+bus.DeliverSubject(liveSession)+`"`, "the registration's answer: %s", answer)

	postListener(t, process, port, "/v1/messages/send", `{"target_session":"`+liveSession+`","message":"example message"}`)
	sent := relayed.next(t, process)
	require.Equal(t, contracts.LegacyAgentSubject(liveSession), sent.Topic)
	require.Equal(t, "example message", sent.PayloadSummary)

	postListener(t, process, port, "/v1/roles/set", `{"session_id":"`+liveSession+`","role":"`+liveRole+`"}`)
	postListener(t, process, port, "/v1/messages/publish", `{"topic":"`+contracts.RoleTopicPrefix+liveRole+`","message":"example role message"}`)
	forwarded := relayed.next(t, process)
	require.Equal(t, contracts.RoleTopicPrefix+liveRole, forwarded.Topic)

	postListener(t, process, port, "/v1/messages/publish", `{"topic":"notifications.team.deploy-squad","message":"example ad-hoc message"}`)
	team := relayed.next(t, process)
	require.Equal(t, "notifications.team.deploy-squad", team.Topic)
	require.Equal(t, "example ad-hoc message", team.PayloadSummary)

	const offline = "s3"
	postListener(t, process, port, "/v1/interests/subscribe", `{"session_id":"`+offline+
		`","topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"live-epoch"}}`)
	postListener(t, process, port, "/v1/messages/send", `{"target_session":"`+offline+`","message":"example missed message"}`)
	awaitRelayPause(t, process, offline)
	missedRelay := subscribeRelayed(t, conn, offline)
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	missed := missedRelay.next(t, process)
	require.Equal(t, contracts.LegacyAgentSubject(offline), missed.Topic)
	require.Equal(t, "example missed message", missed.PayloadSummary)

	other := contracts.LegacyAgentSubject("s2")
	require.NoError(t, conn.Publish(other, nil))
	requireViolation(t, conn, errs, `Publish to "`+other+`"`)
	for _, v := range violationsOnceLogged(t, server, other) {
		require.Equal(t, other, v[2], "the server refused what a grant should allow: %s", v[0])
	}
}

func TestListenerPermissionsOpenTheListenerStateBucketOnRealServers(t *testing.T) {
	t.Parallel()
	seed, server, uri := startGrantServer(t, core.ListenerPermissions(liveMachineID))
	conn, errs := connect(t, uri, seed)
	held := bustest.HeldClient(t, uri, bus.WithEnvironment(testnats.SeedOnly(seed)))
	js, err := held.Connection().JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	config := &natsgo.KeyValueConfig{
		Bucket: bus.ListenerStateBucket, History: 1, TTL: 10 * time.Minute, Storage: natsgo.FileStorage,
	}
	_, err = bus.EnsureKeyValue(t.Context(), held.Connection(), js, config)
	require.NoError(t, err, "create the %s bucket", bus.ListenerStateBucket)
	kv, err := bus.EnsureKeyValue(t.Context(), held.Connection(), js, config)
	require.NoError(t, err, "open the existing %s bucket", bus.ListenerStateBucket)

	lease := "lease." + bus.ListenerDurable(liveMachineID)
	readBack := func(revision uint64, what string) {
		t.Helper()
		entry, err := kv.Get(lease)
		require.NoError(t, err, "read back the lease after %s", what)
		require.Equal(t, revision, entry.Revision(), "the lease read back after %s", what)
	}
	taken, err := kv.Create(lease, []byte(`{"holder":"box-a","boot":"0123456789abcdef"}`))
	require.NoError(t, err, "take the lease")
	readBack(taken, "taking it")
	renewed, err := kv.Update(lease, []byte(`{"holder":"box-a","boot":"0123456789abcdef"}`), taken)
	require.NoError(t, err, "renew the lease")
	readBack(renewed, "renewing it")
	released, err := kv.Update(lease, []byte(`{"holder":"box-a","boot":"0123456789abcdef","released":true}`), renewed)
	require.NoError(t, err, "release the lease")
	readBack(released, "releasing it")
	lastSeen, err := bus.EnsureKeyValue(t.Context(), held.Connection(), js, &natsgo.KeyValueConfig{
		Bucket: bus.LastSeenBucket, History: 1, TTL: 4 * time.Hour, Storage: natsgo.FileStorage,
	})
	require.NoError(t, err, "create the %s bucket", bus.LastSeenBucket)
	recorded, err := lastSeen.Put(bus.LastSeenPrefix+liveSession, []byte(`{"at":1}`))
	require.NoError(t, err, "record a session's last-seen time")
	entry, err := lastSeen.Get(bus.LastSeenPrefix + liveSession)
	require.NoError(t, err, "read back the session's last-seen record")
	require.Equal(t, recorded, entry.Revision(), "the last-seen record read back")

	otherLease := "$KV." + bus.ListenerStateBucket + ".lease." + bus.ListenerDurable("example-host-b")
	require.NoError(t, conn.Publish(otherLease, []byte(`{"holder":"box-a","boot":"0123456789abcdef"}`)))
	requireViolation(t, conn, errs, `Publish to "`+otherLease+`"`)
	for _, v := range violationsOnceLogged(t, server, otherLease) {
		require.Equal(t, otherLease, v[2], "the server refused what the grant should allow: %s", v[0])
	}
}

func TestWebhookListenerHostPermissionsOpenTheRedeliveryBucketOnRealServers(t *testing.T) {
	t.Parallel()
	const otherMachineID = "example-host-b"
	otherSeed, otherKey := testnats.User(t)
	other := core.ListenerHostPermissions(otherMachineID)
	seed, server, uri := startGrantServer(t, core.WebhookListenerHostPermissions(liveMachineID),
		core.User{Name: otherMachineID, NKey: otherKey, Publish: &other.Publish, Subscribe: &other.Subscribe, HasSeed: true})

	held := bustest.HeldClient(t, uri, bus.WithEnvironment(testnats.SeedOnly(seed)))
	js, err := held.Connection().JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	stream := "KV_" + bus.WebhookRedeliveryBucket
	_, err = js.StreamInfo(stream)
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "the fixture must leave the bucket for the webhook listener to create")

	config := &natsgo.KeyValueConfig{
		Bucket: bus.WebhookRedeliveryBucket, TTL: 72 * time.Hour, Storage: natsgo.FileStorage, Replicas: 1,
	}
	kv, err := bus.EnsureKeyValue(t.Context(), held.Connection(), js, config)
	require.NoError(t, err, "create the %s bucket", bus.WebhookRedeliveryBucket)
	const cursor, pending = "cursor", "pending.20261220.22.55.0f6e7d70-1b2c-11f0-8e3a-7d1f5c2b9a10"
	written, err := kv.Put(cursor, []byte(`{"since":"2026-12-20T22:53:00Z"}`))
	require.NoError(t, err, "write the cursor")

	kv, err = bus.EnsureKeyValue(t.Context(), held.Connection(), js, config)
	require.NoError(t, err, "reopen the %s bucket", bus.WebhookRedeliveryBucket)
	entry, err := kv.Get(cursor)
	require.NoError(t, err, "read back the cursor")
	require.Equal(t, written, entry.Revision(), "the cursor read back")
	_, err = kv.Put(pending, nil)
	require.NoError(t, err, "write an index entry")
	watch, err := kv.WatchFilteredKeys(testwait.Context(t), []string{cursor, "pending.20261220.22.55.*"})
	require.NoError(t, err, "watch the cursor and one minute's index entries")
	t.Cleanup(func() { _ = watch.Stop() })
	var keys []string
	for {
		update := testwait.Receive(t, "the redelivery bucket watch's next delivery", watch.Updates())
		if update == nil {
			break
		}
		keys = append(keys, update.Key())
	}
	require.Equal(t, []string{cursor, pending}, keys, "the keys the watch delivered before its end marker")

	conn, errs := connect(t, uri, otherSeed)
	create := "$JS.API.STREAM.CREATE." + stream
	write := "$KV." + bus.WebhookRedeliveryBucket + "." + cursor
	for _, subject := range []string{create, write} {
		require.NoError(t, conn.Publish(subject, []byte(`{}`)))
		requireViolation(t, conn, errs, `Publish to "`+subject+`"`)
	}
	for _, v := range violationsOnceLogged(t, server, write) {
		require.Equal(t, "Publish", v[1], "the server refused what the grant should allow: %s", v[0])
		require.Contains(t, []string{create, write}, v[2], "the server refused what the grant should allow: %s", v[0])
	}
}

func TestListenerHostPermissionsOnRealServers(t *testing.T) {
	t.Parallel()
	listener := buildTestListener(t)
	seed, server, uri := startSplitGrantServer(t, core.ListenerHostPermissions(liveMachineID))
	held := cmdtest.HoldPort(t)
	port := held.Port
	process := startListenerConfig(t, listener, uri, seed, held, core.ListenerConfig{
		MachineID: liveMachineID,
	})
	t.Logf("healthy /healthz body: %s", requireHealthy(t, process, port, listenerHealthy))

	conn, errs := connect(t, uri, "")
	relayed, err := conn.SubscribeSync(bus.DeliverSubject(liveSession))
	require.NoError(t, err)
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))

	answer := postListener(t, process, port, "/v1/interests/subscribe", `{"session_id":"`+liveSession+
		`","topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"live-epoch"}}`)
	require.Contains(t, answer, `"mode":"consumer"`, "the registration's answer: %s", answer)
	require.Contains(t, answer, `"subject":"`+bus.DeliverSubject(liveSession)+`"`, "the registration's answer: %s", answer)

	postListener(t, process, port, "/v1/messages/send", `{"target_session":"`+liveSession+`","message":"example message"}`)
	sent, frame := nextEnvelope(t, process, relayed)
	require.NotEmpty(t, frame.Reply, "the relay frame carries no subject for its receipt")
	require.NoError(t, frame.Respond(nil))
	require.Equal(t, contracts.LegacyAgentSubject(liveSession), sent.Topic)
	require.Equal(t, "example message", sent.PayloadSummary)

	other := contracts.LegacyAgentSubject("s2")
	require.NoError(t, conn.Publish(other, nil))
	requireViolation(t, conn, errs, `Publish to "`+other+`"`)
	for _, v := range violationsOnceLogged(t, server, other) {
		require.Equal(t, other, v[2], "the server refused what the grant should allow: %s", v[0])
	}
}

func TestSessionPermissionsOnRealServers(t *testing.T) {
	t.Parallel()
	listenerSeed, server, uri := startSplitServer(t)
	conn, errs := connect(t, uri, "")
	relayed, err := conn.SubscribeSync(bus.DeliverSubject(liveSession))
	require.NoError(t, err)
	_, err = conn.SubscribeSync(contracts.AgentStreamControlSubject(liveSession))
	require.NoError(t, err)
	require.NoError(t, conn.Publish(natsgo.InboxPrefix+"example.1", nil))
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))

	item := contracts.Envelope{
		EventID:        "evt-session-grant",
		Source:         "agent",
		SourceEventID:  "evt-session-grant",
		SourceSession:  liveSession,
		Topic:          contracts.LegacyAgentSubject(liveSession),
		IssuedAt:       contracts.NowMillis(),
		DedupeKey:      "permissions-live-test.evt-session-grant",
		PayloadSummary: "example relayed message",
		Payload:        "example relayed message",
		TraceID:        "trace-evt-session-grant",
	}
	data, err := json.Marshal(item)
	require.NoError(t, err)
	listener, _ := connect(t, uri, listenerSeed)
	answers, err := listener.SubscribeSync(natsgo.NewInbox())
	require.NoError(t, err)
	require.NoError(t, listener.FlushWithContext(testnats.Context(t)))
	require.NoError(t, listener.PublishRequest(bus.DeliverSubject(liveSession), answers.Subject, data))
	require.NoError(t, listener.FlushWithContext(testnats.Context(t)))
	frame, err := relayed.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err, "no relay frame reached %s", bus.DeliverSubject(liveSession))
	var received contracts.Envelope
	require.NoError(t, json.Unmarshal(frame.Data, &received))
	require.Equal(t, item.Topic, received.Topic)
	require.Equal(t, item.PayloadSummary, received.PayloadSummary)

	require.NoError(t, frame.Respond([]byte("done")))
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	answer, err := answers.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err, "the session's answer never reached the listener's inbox %s", answers.Subject)
	require.Equal(t, "done", string(answer.Data))

	for _, subject := range []string{
		bus.NotificationTopicPrefix + ">",
		contracts.AgentTopicPrefix + "*",
		contracts.LegacyAgentSubject(liveSession),
	} {
		_, err := conn.SubscribeSync(subject)
		require.NoError(t, err)
		requireViolation(t, conn, errs, `Subscription to "`+subject+`"`)
	}
	_, err = conn.SubscribeSync(natsgo.InboxPrefix + ">")
	require.NoError(t, err)
	requireViolation(t, conn, errs, `Subscription to "_INBOX.>"`)
	const streamRead = "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS"
	require.NoError(t, conn.Publish(streamRead, nil))
	requireViolation(t, conn, errs, `Publish to "`+streamRead+`"`)

	refused := [][]string{
		{"Subscription", bus.NotificationTopicPrefix + ">"},
		{"Subscription", contracts.AgentTopicPrefix + "*"},
		{"Subscription", contracts.LegacyAgentSubject(liveSession)},
		{"Subscription", "_INBOX.>"},
		{"Publish", streamRead},
	}
	for _, v := range violationsOnceLogged(t, server, streamRead) {
		require.Contains(t, refused, v[1:], "the server refused what the set allows: %s", v[0])
	}
}

func startSplitServer(t *testing.T) (string, *releaseServer, string) {
	t.Helper()
	return startSplitGrantServer(t, core.ListenerPermissions(liveMachineID))
}

func startSplitGrantServer(t *testing.T, grant core.Permissions) (string, *releaseServer, string) {
	t.Helper()
	_, sessionKey := testnats.User(t)
	session := core.SessionPermissions()
	return startGrantServer(t, grant, core.User{Name: "example-sessions", NKey: sessionKey, Publish: &session.Publish, Subscribe: &session.Subscribe})
}

func buildEnvoyCommand(t *testing.T, name string, flags ...string) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-" + name, Dir: filepath.Join("..", "..", "cmd", name), Flags: flags})
}

func buildTestListener(t *testing.T, flags ...string) string {
	t.Helper()
	flags = append([]string{"-X main.storeRequestWaitBuild=2h0m0s"}, flags...)
	return buildEnvoyCommand(t, "listener", "-ldflags", strings.Join(flags, " "))
}

func startGrantServer(t *testing.T, grant core.Permissions, extra ...core.User) (string, *releaseServer, string) {
	t.Helper()
	seed, public := testnats.User(t)
	operatorSeed, operator := liveOperator(t)
	auth := core.Authorization{Users: append([]core.User{
		{Name: liveMachineID, NKey: public, Publish: &grant.Publish, Subscribe: &grant.Subscribe, HasSeed: true},
		operator,
	}, extra...)}
	for _, user := range extra {
		if !user.HasSeed {
			auth.NoAuthUser = user.Name
		}
	}
	config, err := auth.Render(nil)
	require.NoError(t, err)
	server, uri := startReleaseConfig(t, config, auth.NoAuthUser != "")
	provisionAsOperator(t, uri, operatorSeed)
	return seed, server, uri
}

func startHostGrantServer(t *testing.T, listener string, grant core.Permissions) (string, *releaseServer, string) {
	t.Helper()
	hubSeed, hubPublic := testnats.User(t)
	hub := core.ListenerPermissions(liveHubMachineID)
	seed, server, uri := startGrantServer(t, grant, core.User{Name: liveHubMachineID, NKey: hubPublic, Publish: &hub.Publish, Subscribe: &hub.Subscribe, HasSeed: true})
	held := cmdtest.HoldPort(t)
	owner := startListenerConfig(t, listener, uri, hubSeed, held, core.ListenerConfig{MachineID: liveHubMachineID})
	requireHealthy(t, owner, held.Port, listenerHealthy)
	owner.Terminate(t)
	owner.WaitExit(t, "SIGTERM")
	return seed, server, uri
}

func liveOperator(t *testing.T) (string, core.User) {
	t.Helper()
	seed, public := testnats.User(t)
	everything := core.Rules{Allow: []string{">"}}
	return seed, core.User{Name: "example-operator", NKey: public, Publish: &everything, Subscribe: &everything, HasSeed: true}
}

func provisionAsOperator(t *testing.T, uri, seed string) {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, uri, seed)
	require.NoError(t, err)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	testwait.Until(t, fmt.Sprintf("JetStream to answer the operator on %s", uri), func() (error, bool) {
		_, err := js.AccountInfo()
		return err, err == nil
	})
	require.NoError(t, bustest.ProvisionOn(t, conn, 1), "provision %s with the operator-managed buckets", uri)
}

func startListener(t *testing.T, binary, uri, seed string) (*cmdtest.Process, int) {
	t.Helper()
	held := cmdtest.HoldPort(t)
	return startListenerConfig(t, binary, uri, seed, held, core.ListenerConfig{MachineID: liveMachineID}), held.Port
}

func startListenerConfig(t *testing.T, binary, uri, seed string, held *cmdtest.HeldPort, config core.ListenerConfig) *cmdtest.Process {
	t.Helper()
	config.Port = held.Port
	env, err := config.Env([]string{uri})
	require.NoError(t, err)
	cmd := exec.Command(binary)
	cmd.Env = append(env, core.EnvNATSSeed+"="+seed)
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	return cmdtest.Start(t, "the listener", cmd)
}

func healthz(ctx context.Context, port int) (int, string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/healthz", nil)
	if err != nil {
		return 0, "", err
	}
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), err
}

func listenerHealthy(_ int, body string) bool { return strings.Contains(body, `"status":"healthy"`) }

type healthReading struct {
	status int
	body   string
	err    error
	output *cmdtest.LockedBuffer
}

func (r healthReading) String() string {
	return fmt.Sprintf("status %d, body %q, error %v\n%s", r.status, r.body, r.err, r.output.String())
}

func requireHealthy(t *testing.T, process *cmdtest.Process, port int, healthy func(status int, body string) bool) string {
	t.Helper()
	ctx := testwait.Context(t)
	return testwait.Until(t, fmt.Sprintf("/healthz on %d to answer healthy", port), func() (healthReading, bool) {
		select {
		case <-process.Exited:
			t.Fatalf("the process exited before /healthz answered healthy:\n%s", process.Output.String())
		default:
		}
		reading := healthReading{output: process.Output}
		reading.status, reading.body, reading.err = healthz(ctx, port)
		return reading, reading.err == nil && healthy(reading.status, reading.body)
	}).body
}

func requireRetryingNeverHealthy(t *testing.T, process *cmdtest.Process, port int) {
	t.Helper()
	const refusal = `"level":"ERROR","msg":"durable consumer refused by the NATS grant; retrying"`
	ctx := testwait.Context(t)
	var status int
	var body string
	testwait.Until(t, "the listener to retry its refused create without answering healthy on /healthz", func() (string, bool) {
		output := process.Output.String()
		select {
		case <-process.Exited:
			t.Fatalf("the listener exited instead of retrying its refused create:\n%s", output)
		default:
		}
		var err error
		status, body, err = healthz(ctx, port)
		if err != nil {
			return output, false
		}
		require.False(t, listenerHealthy(status, body), "the listener answered healthy: %s\n%s", body, output)
		return output, strings.Count(output, refusal) >= 2
	})
	require.Equal(t, http.StatusServiceUnavailable, status, "the listener's /healthz after its refused create was retried: %s\n%s", body, process.Output.String())
}

func postListener(t *testing.T, process *cmdtest.Process, port int, path, body string) string {
	t.Helper()
	status, answer := postListenerHost(t, port, path, body, "")
	require.Equal(t, http.StatusOK, status, "POST %s: %s\n%s", path, answer, process.Output.String())
	return answer
}

type relayedEvents struct {
	*natsgo.Subscription
	repeats map[string]int
}

func subscribeRelayed(t *testing.T, conn *natsgo.Conn, session string) *relayedEvents {
	t.Helper()
	sub, err := conn.SubscribeSync(bus.DeliverSubject(session))
	require.NoError(t, err)
	return &relayedEvents{Subscription: sub, repeats: map[string]int{}}
}

func (r *relayedEvents) next(t *testing.T, process *cmdtest.Process) contracts.Envelope {
	t.Helper()
	for {
		item, frame := nextEnvelopeAfter(t, process, r.Subscription, fmt.Sprintf("; repeats skipped, by the id of each event read: %v", r.repeats))
		require.NotEmpty(t, frame.Reply, "the relay frame carries no subject for its receipt")
		require.NoError(t, frame.Respond([]byte("done")))
		if _, repeat := r.repeats[item.EventID]; !repeat {
			r.repeats[item.EventID] = 0
			return item
		}
		r.repeats[item.EventID]++
	}
}

func awaitRelayPause(t *testing.T, process *cmdtest.Process, session string) {
	t.Helper()
	paused := regexp.MustCompile(`"session relay paused: the session answered no frame [^\n]*"session_id":"` + regexp.QuoteMeta(session) + `"`)
	testwait.Until(t, "the listener to pause the relay of "+session+" after an unanswered frame", func() (string, bool) {
		log := process.Output.String()
		return log[max(0, len(log)-3072):], paused.MatchString(log)
	})
}

func postListenerHost(t *testing.T, port int, path, body, host string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(port)+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Host = host
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close the listener's response: %v", err)
		}
	}()
	answer, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(answer)
}

func getListener(t *testing.T, port int, path string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+path, nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close the listener's response: %v", err)
		}
	}()
	answer, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(answer)
}

func nextEnvelope(t *testing.T, process *cmdtest.Process, sub *natsgo.Subscription) (contracts.Envelope, *natsgo.Msg) {
	t.Helper()
	return nextEnvelopeAfter(t, process, sub, "")
}

func nextEnvelopeAfter(t *testing.T, process *cmdtest.Process, sub *natsgo.Subscription, skipped string) (contracts.Envelope, *natsgo.Msg) {
	t.Helper()
	ctx := testwait.Context(t)
	for {
		msg, err := sub.NextMsgWithContext(ctx)
		require.NoError(t, err, "no message reached %s%s:\n%s", sub.Subject, skipped, process.Output.String())
		if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
			if msg.Reply != "" {
				require.NoError(t, msg.Respond([]byte("done")))
			}
			continue
		}
		var envelope contracts.Envelope
		require.NoError(t, json.Unmarshal(msg.Data, &envelope))
		return envelope, msg
	}
}

func violationsOnceLogged(t *testing.T, server *releaseServer, subject string) [][]string {
	t.Helper()
	var logged [][]string
	testwait.Until(t, fmt.Sprintf("the server to log a violation naming %s", subject), func() (string, bool) {
		log := server.Output.String()
		logged = serverViolation.FindAllStringSubmatch(log, -1)
		return log, slices.ContainsFunc(logged, func(v []string) bool { return v[2] == subject })
	})
	return logged
}

func sessionConsumerCall(subject string) bool {
	durable := bus.ListenerDurable(liveMachineID)
	for _, call := range []string{"CREATE", "INFO", "DELETE", "MSG.NEXT"} {
		if rest, ok := strings.CutPrefix(subject, "$JS.API.CONSUMER."+call+"."+bus.Stream+"."); ok {
			return rest != durable && !strings.HasPrefix(rest, durable+".")
		}
	}
	if subject == "$JS.API.CONSUMER.LIST."+bus.Stream {
		return true
	}
	rest, ok := strings.CutPrefix(subject, "$JS.ACK."+bus.Stream+".")
	return ok && !strings.HasPrefix(rest, durable+".")
}

func TestListenerPermissionsManageSessionConsumersOnRealServers(t *testing.T) {
	t.Parallel()
	seed, server, uri := startSplitServer(t)
	environment := bus.WithEnvironment(func(name string) (string, bool) {
		switch name {
		case "NATS_NKEY_SEED":
			return seed, true
		case "NATS_NKEY_SEED_FILE":
			return "", false
		}
		return os.LookupEnv(name)
	})
	owner, err := bus.ConnectOwningStream([]string{uri}, append(bustest.Held(t, environment),
		bus.WithPublishAcknowledgementClock(bustest.MovedAtTheGiveUp(t, clocktest.New(time.Now()))))...)
	require.NoError(t, err)
	t.Cleanup(owner.Close)
	consumers, err := bus.ConnectSessionConsumers([]string{uri}, 0, nil, bustest.Answered(t, environment)...)
	require.NoError(t, err)
	t.Cleanup(consumers.Close)

	ctx := testwait.Context(t)
	agent := contracts.LegacyAgentSubject(liveSession)
	filters := []string{agent, "notifications.github.example.repo.>"}
	start, err := consumers.Ensure(ctx, liveSession, filters, 0)
	require.NoError(t, err)
	require.True(t, start.Created)
	item := contracts.Envelope{
		EventID:        "evt-session-consumer",
		Source:         "agent",
		SourceEventID:  "evt-session-consumer",
		Topic:          agent,
		DedupeKey:      "permissions-live-test.evt-session-consumer",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "example stored message",
		TraceID:        "trace-evt-session-consumer",
	}
	require.NoError(t, owner.Publish(item))
	pull, err := consumers.Pull(ctx, liveSession, start.Name, nil)
	require.NoError(t, err)
	msg, err := pull.Next(ctx)
	require.NoError(t, err)
	require.Equal(t, agent, msg.Subject)
	require.NoError(t, msg.Ack())
	pull.Stop()
	testwait.Until(t, fmt.Sprintf("the ack of %d to reach the consumer", msg.StreamSeq), func() (string, bool) {
		info, err := consumers.Info(ctx, liveSession)
		if err != nil {
			return fmt.Sprintf("err=%v", err), false
		}
		return fmt.Sprintf("ack_floor=%d", info.AckFloor.Stream), info.AckFloor.Stream == msg.StreamSeq
	})
	restarted, err := consumers.RestartAtFloor(ctx, liveSession, filters)
	require.NoError(t, err)
	require.Equal(t, msg.StreamSeq+1, restarted.StartSeq)
	unacked := item
	unacked.EventID = "evt-session-consumer-unacked"
	unacked.SourceEventID = unacked.EventID
	unacked.DedupeKey = "permissions-live-test." + unacked.EventID
	require.NoError(t, owner.Publish(unacked))
	pull, err = consumers.Pull(ctx, liveSession, restarted.Name, nil)
	require.NoError(t, err)
	held, err := pull.Next(ctx)
	require.NoError(t, err)
	require.Equal(t, msg.StreamSeq+1, held.StreamSeq)
	pull.Stop()
	requeued, err := consumers.RestartAtFloor(ctx, liveSession, filters)
	require.NoError(t, err)
	require.Equal(t, 1, requeued.Requeued)
	require.False(t, requeued.Created)
	pull, err = consumers.Pull(ctx, liveSession, requeued.Name, nil, bus.PullRequeued(requeued.Requeued+1))
	require.NoError(t, err)
	t.Cleanup(pull.Stop)
	held, err = pull.Next(ctx)
	require.NoError(t, err)
	require.Equal(t, msg.StreamSeq+1, held.StreamSeq)
	recreated, err := consumers.RestartAtFloor(ctx, liveSession, filters)
	require.NoError(t, err)
	require.True(t, recreated.Created)
	require.Equal(t, msg.StreamSeq+1, recreated.StartSeq)

	lane, queue, err := bus.ConnectRoleLane([]string{uri}, liveMachineID, func(*natsgo.Msg) {}, bustest.Answered(t, environment)...)
	require.NoError(t, err)
	t.Cleanup(lane.Close)
	require.Equal(t, bus.RoleLaneQueue, queue)
	listenerConn, listenerErrs := connect(t, uri, seed)
	_, err = listenerConn.QueueSubscribe(contracts.RoleTopicPrefix+">", bus.ListenerQueue(liveMachineID), func(*natsgo.Msg) {})
	require.NoError(t, err)
	require.NoError(t, listenerConn.FlushWithContext(testnats.Context(t)))
	select {
	case err := <-listenerErrs:
		t.Fatalf("the server refused the listener's user something: %v", err)
	default:
	}

	sessionConn, sessionErrs := connect(t, uri, "")
	const create = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.s-s2"
	require.NoError(t, sessionConn.Publish(create, []byte(`{}`)))
	requireViolation(t, sessionConn, sessionErrs, `Publish to "`+create+`"`)
	for _, v := range violationsOnceLogged(t, server, create) {
		require.Equal(t, []string{"Publish", create}, v[1:], "the server refused what the grant should allow: %s", v[0])
	}
}
