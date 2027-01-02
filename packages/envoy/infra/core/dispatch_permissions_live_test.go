//go:build natslive

package core_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	dispatchMachineID           = "example-dispatch"
	dispatchSessionID           = "00000000-0000-4000-8000-000000000001"
	dispatchToken               = "example-agent-token"
	dispatchPerson              = "alice@example.com"
	testClientMachineID         = "example-test-client"
	dispatchSessionUser         = "example-session"
	deliveryCreate              = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.delivery-events"
	deliveryFallbackCreateGrant = deliveryCreate + ".>"
	deliveryFallbackCreate      = deliveryCreate + ".notifications.github.>"
	refusedPassesStarved        = 20
	refusedPassesMissing        = 3
)

func TestDispatchPermissionsOnRealServers(t *testing.T) {
	dispatch := buildEnvoyCommand(t, "dispatch")
	migrated := migratedDispatchDatabase(t, dispatch)
	t.Run("envoy-dispatch needs no refused permission", func(t *testing.T) {
		live := startLiveDispatch(t, dispatch, migrated, core.DispatchPermissions(dispatchMachineID))
		t.Parallel()

		requireConsumerPushBound(t, live.js, bus.DispatchDeliveryDurable)
		requireConsumerPushBound(t, live.js, bus.DispatchAuthorityDurable)
		requireConsumerPushBound(t, live.js, bus.DispatchLegionStateDurable)
		requireDurablesAcknowledge(t, live.js)
		requireIssueEventPublished(t, live.process, live.conn, live.port)
		requireCommentQuietPublished(t, live.process, live.conn, live.port)
		requireAgentStreamRelayed(t, live.sessionConn, live.port)
		requireWebhookRedeliveryBucket(t, bustest.HeldClient(t, live.uri, bus.WithEnvironment(testnats.SeedOnly(live.clientSeed))), live.process, live.github)

		select {
		case err := <-live.sessionErrs:
			require.NoError(t, err, "the server refused the session a call SessionPermissions holds")
		default:
		}

		adhoc, err := live.conn.SubscribeSync("notifications.team.>")
		require.NoError(t, err)
		require.NoError(t, live.conn.FlushWithContext(testnats.Context(t)))
		require.NoError(t, live.dispatchConn.Publish("notifications.team.deploy-squad", []byte("example ad-hoc message")))
		require.NoError(t, live.dispatchConn.FlushWithContext(testnats.Context(t)))
		team, err := adhoc.NextMsgWithContext(testwait.Context(t))
		require.NoError(t, err, "the ad-hoc publish under Dispatch's grant reached nobody")
		require.Equal(t, "notifications.team.deploy-squad", team.Subject)
		require.NoError(t, adhoc.Unsubscribe())

		frames := contracts.AgentStreamFramesSubject(dispatchSessionID)
		require.NoError(t, live.dispatchConn.Publish(frames, []byte(`{"v":1,"kind":"message","seq":2}`)))
		requireViolation(t, live.dispatchConn, live.dispatchErrs, `Publish to "`+frames+`"`)

		require.NoError(t, live.conn.Publish("outside.example", nil))
		requireViolation(t, live.conn, live.errs, `Publish to "outside.example"`)
		expected := []string{frames, "outside.example"}
		violationsOnceLogged(t, live.server, frames)
		for _, violation := range violationsOnceLogged(t, live.server, "outside.example") {
			require.Contains(t, expected, violation[2], "the server refused what a grant needs: %s", violation[0])
		}
	})
	t.Run("without the delivery consumer create Dispatch leaves only that intake unbound", func(t *testing.T) {
		grant := core.DispatchPermissions(dispatchMachineID)
		before := len(grant.Publish.Allow)
		grant.Publish.Allow = slices.DeleteFunc(grant.Publish.Allow, func(subject string) bool {
			return subject == deliveryCreate || subject == deliveryFallbackCreateGrant
		})
		require.Len(t, grant.Publish.Allow, before-2, "the grant must hold both delivery create permissions")
		live := startLiveDispatch(t, dispatch, migrated, grant)
		t.Parallel()

		requireBoundBesideRefusals(t, live, bus.DispatchLegionStateDurable, deliveryFallbackCreate)
		requireConsumerPushBound(t, live.js, bus.DispatchAuthorityDurable)
		requireConsumerMissing(t, live, bus.DispatchDeliveryDurable, deliveryFallbackCreate)
		refused := [][]string{{"Publish", deliveryCreate}, {"Publish", deliveryFallbackCreate}}
		violationsOnceLogged(t, live.server, deliveryCreate)
		for _, violation := range violationsOnceLogged(t, live.server, deliveryFallbackCreate) {
			require.Contains(t, refused, violation[1:], "the server refused something else: %s", violation[0])
		}
		require.Contains(t, live.process.Output.String(), "dispatch delivery: create NATS consumer")
	})
	t.Parallel()
}

type liveDispatch struct {
	server       *releaseServer
	github       *dispatchGitHub
	process      *cmdtest.Process
	port         int
	uri          string
	clientSeed   string
	conn         *natsgo.Conn
	errs         <-chan error
	js           natsgo.JetStreamContext
	sessionConn  *natsgo.Conn
	sessionErrs  <-chan error
	dispatchConn *natsgo.Conn
	dispatchErrs <-chan error
}

func startLiveDispatch(t *testing.T, binary, migrated string, grant core.Permissions) liveDispatch {
	t.Helper()
	began := time.Now()
	seeds, server, uri := startDispatchServer(t, grant)
	bustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{
		Environment: testnats.SeedOnly(seeds.listener),
	})
	databaseURL := copyDatabase(t, migrated)
	github := newDispatchGitHub(t)
	process, port := startDispatch(t, binary, databaseURL, uri, seeds.dispatch, github.server.URL)
	requireHealthy(t, process, port, dispatchHealthy)
	t.Logf("Dispatch fixture reached /healthz in %s", time.Since(began).Round(time.Millisecond))
	conn, errs := connect(t, uri, seeds.client)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	sessionConn, sessionErrs := connect(t, uri, seeds.session)
	dispatchConn, dispatchErrs := connect(t, uri, seeds.dispatch)
	return liveDispatch{server: server, github: github, process: process, port: port, uri: uri, clientSeed: seeds.client,
		conn: conn, errs: errs, js: js, sessionConn: sessionConn, sessionErrs: sessionErrs,
		dispatchConn: dispatchConn, dispatchErrs: dispatchErrs}
}

type dispatchSeeds struct{ dispatch, client, session, listener string }

func startDispatchServer(t *testing.T, grant core.Permissions) (dispatchSeeds, *releaseServer, string) {
	t.Helper()
	dispatchSeed, dispatchKey := testnats.User(t)
	clientSeed, clientKey := testnats.User(t)
	sessionSeed, sessionKey := testnats.User(t)
	client, session := testClientPermissions(), core.SessionPermissions()
	const listenerMachineID = "example-dispatch-test-listener"
	listenerSeed, listenerKey := testnats.User(t)
	listener := core.ListenerPermissions(listenerMachineID)
	config, err := core.Authorization{Users: []core.User{
		{Name: dispatchMachineID, NKey: dispatchKey, Publish: &grant.Publish, Subscribe: &grant.Subscribe, HasSeed: true},
		{Name: testClientMachineID, NKey: clientKey, Publish: &client.Publish, Subscribe: &client.Subscribe, HasSeed: true},
		{Name: dispatchSessionUser, NKey: sessionKey, Publish: &session.Publish, Subscribe: &session.Subscribe, HasSeed: true},
		{Name: listenerMachineID, NKey: listenerKey, Publish: &listener.Publish, Subscribe: &listener.Subscribe, HasSeed: true},
	}}.Render(nil)
	require.NoError(t, err)
	server, uri := startReleaseConfig(t, config, false)
	return dispatchSeeds{dispatch: dispatchSeed, client: clientSeed, session: sessionSeed, listener: listenerSeed}, server, uri
}

func testClientPermissions() core.Permissions {
	client := core.HostPermissions(testClientMachineID)
	client.Publish.Deny = slices.DeleteFunc(client.Publish.Deny, func(lane string) bool { return lane == contracts.GithubTopicPrefix+">" })
	redelivery := "KV_" + bus.WebhookRedeliveryBucket
	client.Publish.Allow = append(client.Publish.Allow,
		"$JS.API.CONSUMER.INFO."+bus.Stream+"."+bus.DispatchDeliveryDurable,
		"$JS.API.CONSUMER.INFO."+bus.Stream+"."+bus.DispatchAuthorityDurable,
		"$JS.API.CONSUMER.INFO."+bus.Stream+"."+bus.DispatchLegionStateDurable,
		"$JS.API.STREAM.INFO."+redelivery,
		"$JS.API.DIRECT.GET."+redelivery+".>",
		"$JS.API.STREAM.MSG.GET."+redelivery,
		"$KV."+bus.WebhookRedeliveryBucket+".>",
		"$JS.API.CONSUMER.CREATE."+redelivery+".>",
		"$JS.API.CONSUMER.DELETE."+redelivery+".>",
		"$JS.FC."+redelivery+".>",
	)
	return client
}

func migratedDispatchDatabase(t *testing.T, binary string) string {
	t.Helper()
	databaseURL := testpg.URL(t)
	ctx := testwait.Context(t)
	home := t.TempDir()
	migrate := exec.CommandContext(ctx, binary, "migrate")
	migrate.Dir = home
	migrate.Env = []string{"DATABASE_URL=" + databaseURL, "DISPATCH_WEB_DIST=" + home, "HOME=" + home}
	began := time.Now()
	output, err := migrate.CombinedOutput()
	require.NoError(t, err, "envoy-dispatch migrate printed:\n%s", output)
	t.Logf("envoy-dispatch migrate ended in %s", time.Since(began).Round(time.Millisecond))
	conn, err := pgx.Connect(ctx, databaseURL)
	require.NoError(t, err)
	defer conn.Close(context.WithoutCancel(ctx))
	_, err = conn.Exec(ctx, `
		insert into delivery_settings (
			deploy_repo, deploy_workflow_path, production_job_names, pr_checks_workflow_path, population_authors, updated_by
		)
		values ('acme/widgets', '.github/workflows/deploy.yml', '{release}', '.github/workflows/pr-checks.yml', '{octocat}',
			'{"kind": "system", "id": "dispatch-permissions-test"}')`)
	require.NoError(t, err)
	return databaseURL
}

func copyDatabase(t *testing.T, databaseURL string) string {
	t.Helper()
	server, err := url.Parse(databaseURL)
	require.NoError(t, err)
	template := strings.TrimPrefix(server.Path, "/")
	server.Path = "/postgres"
	return testdb.DatabaseOn(t, server.String(), template, "testpg")
}

func startDispatch(t *testing.T, binary, databaseURL, natsURL, seed, githubURL string) (*cmdtest.Process, int) {
	t.Helper()
	home := t.TempDir()
	held := cmdtest.HoldPort(t)
	_, pemText := githubtest.Key(t)
	cmd := exec.Command(binary)
	cmd.Dir = home
	cmd.Env = []string{
		"DATABASE_URL=" + databaseURL,
		"DISPATCH_AGENT_TOKEN=" + dispatchToken,
		"DISPATCH_DEV_SIGNIN=1",
		"DISPATCH_INSECURE_COOKIE=1",
		"DISPATCH_LISTEN_HOST=127.0.0.1",
		"DISPATCH_PORT=" + strconv.Itoa(held.Port),
		"DISPATCH_SERVER_URL=" + dispatchURL(held.Port, ""),
		"NATS_URLS=" + natsURL,
		core.EnvNATSSeed + "=" + seed,
		"ENVOY_MACHINE_ID=" + dispatchMachineID,
		"DISPATCH_APP_CLIENT_ID=Iv1.e2efake",
		"DISPATCH_APP_PEM_B64=" + base64.StdEncoding.EncodeToString([]byte(pemText)),
		"DISPATCH_GITHUB_API_BASE=" + githubURL,
		"DISPATCH_WEB_DIST=" + home,
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, "config"),
	}
	held.Pass(cmd, "DISPATCH_LISTEN_FD")
	return cmdtest.Start(t, "Dispatch", cmd), held.Port
}

func dispatchHealthy(status int, body string) bool {
	return status == http.StatusOK && strings.Contains(body, `"schema_version":`)
}

func requireConsumerPushBound(t *testing.T, js natsgo.JetStreamContext, durable string) {
	t.Helper()
	ctx := testnats.Context(t)
	testwait.Until(t, fmt.Sprintf("consumer %s to be push-bound", durable), func() (string, bool) {
		info, err := js.ConsumerInfo(bus.Stream, durable, natsgo.Context(ctx))
		if err != nil {
			return fmt.Sprintf("err=%v", err), false
		}
		return fmt.Sprintf("push_bound=%v", info.PushBound), info.PushBound
	})
}

func requireBoundBesideRefusals(t *testing.T, live liveDispatch, durable, refused string) {
	t.Helper()
	reads := testnats.Context(t)
	bound := testwait.Until(t, fmt.Sprintf("consumer %s to be push-bound beside the refused %s", durable, refused), func() (string, bool) {
		passes := refusalsLogged(live.server, refused)
		info, err := live.js.ConsumerInfo(bus.Stream, durable, natsgo.Context(reads))
		if err == nil && info.PushBound {
			return fmt.Sprintf("consumer %s push-bound with %d refused creates of the events intake logged", durable, passes), true
		}
		if passes > refusedPassesStarved {
			t.Fatalf("consumer %s is still not push-bound after %d refused creates of the events intake (%s): the refused intake starves it\n%s",
				durable, passes, refused, live.process.Output.String())
		}
		return fmt.Sprintf("push_bound=false (err=%v) after %d refused creates", err, passes), false
	})
	t.Log(bound)
}

func requireConsumerMissing(t *testing.T, live liveDispatch, durable, refused string) {
	t.Helper()
	reads := testnats.Context(t)
	testwait.Until(t, fmt.Sprintf("%d refused creates of %s (%s)", refusedPassesMissing, durable, refused), func() (int, bool) {
		passes := refusalsLogged(live.server, refused)
		_, err := live.js.ConsumerInfo(bus.Stream, durable, natsgo.Context(reads))
		require.ErrorIs(t, err, natsgo.ErrConsumerNotFound,
			"consumer %s was created despite its missing permission, or its read failed, after %d refused creates", durable, passes)
		return passes, passes >= refusedPassesMissing
	})
}

func refusalsLogged(server *releaseServer, subject string) int {
	count := 0
	for _, v := range serverViolation.FindAllStringSubmatch(server.Output.String(), -1) {
		if v[2] == subject {
			count++
		}
	}
	return count
}

func requireDurablesAcknowledge(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	ctx := testnats.Context(t)
	jobAck, err := js.Publish("notifications.github.acme.widgets.job.1.completed", []byte("not an envelope"), natsgo.Context(ctx))
	require.NoError(t, err)
	authorityAck, err := js.Publish("notifications.github.acme.widgets.repository", []byte("not an envelope"), natsgo.Context(ctx))
	require.NoError(t, err)
	stateAck, err := js.Publish(contracts.LegionStateSubject("example"), []byte("not an envelope"), natsgo.Context(ctx))
	require.NoError(t, err)
	for durable, sequence := range map[string]uint64{
		bus.DispatchDeliveryDurable:    jobAck.Sequence,
		bus.DispatchAuthorityDurable:   authorityAck.Sequence,
		bus.DispatchLegionStateDurable: stateAck.Sequence,
	} {
		testwait.Until(t, fmt.Sprintf("consumer %s to acknowledge stream sequence %d", durable, sequence), func() (string, bool) {
			info, err := js.ConsumerInfo(bus.Stream, durable, natsgo.Context(ctx))
			if err != nil {
				return fmt.Sprintf("err=%v", err), false
			}
			return fmt.Sprintf("ack_floor=%d num_ack_pending=%d", info.AckFloor.Stream, info.NumAckPending),
				info.AckFloor.Stream >= sequence && info.NumAckPending == 0
		})
	}
}

func requireIssueEventPublished(t *testing.T, process *cmdtest.Process, conn *natsgo.Conn, port int) {
	t.Helper()
	subscription, err := conn.SubscribeSync("notifications.dispatch.issue.>")
	require.NoError(t, err)
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	signInDispatchPerson(t, port)
	postDispatchJSON(t, port, "/api/v1/projects", `{"key":"ACME","name":"Acme","default_assignee":"`+dispatchPerson+`","actor":{"kind":"session","id":"`+dispatchSessionID+`"}}`)
	postDispatchJSON(t, port, "/api/v1/issues", `{"project":"ACME","title":"example","actor":{"kind":"session","id":"`+dispatchSessionID+`"}}`)
	envelope, _ := nextEnvelope(t, process, subscription)
	require.True(t, strings.HasSuffix(envelope.Topic, ".issue.created"), "event topic %q", envelope.Topic)
}

func signInDispatchPerson(t *testing.T, port int) http.CookieJar {
	t.Helper()
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	human := &http.Client{
		Jar: jar,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	signin, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, dispatchURL(port, "/auth/_dev/signin?login="+dispatchPerson), nil)
	require.NoError(t, err)
	response, err := human.Do(signin)
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusFound, response.StatusCode)
	return jar
}

func requireCommentQuietPublished(t *testing.T, process *cmdtest.Process, conn *natsgo.Conn, port int) {
	t.Helper()
	actor := `"actor":{"kind":"session","id":"` + dispatchSessionID + `"}`
	answer := postDispatchJSON(t, port, "/api/v1/issues", `{"project":"ACME","title":"quiet example","force":true,`+actor+`}`)
	var created struct {
		Key string `json:"key"`
	}
	require.NoError(t, json.Unmarshal(answer, &created))
	require.NotEmpty(t, created.Key, "Dispatch named no issue key: %s", answer)

	topic := contracts.DispatchIssueSubject("ACME", created.Key, "comment.created")
	subscription, err := conn.SubscribeSync(topic)
	require.NoError(t, err)
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	postDispatchJSON(t, port, "/api/v1/issues/"+created.Key+"/comments", `{"body":"example comment",`+actor+`}`)

	envelope, _ := nextEnvelope(t, process, subscription)
	require.Equal(t, topic, envelope.Topic)
	var payload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(envelope.Payload), &payload))
	require.Contains(t, payload, "actor", "the comment frame names no actor: %s", envelope.Payload)
	var wrote struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(payload["actor"], &wrote))
	require.Equal(t, "session", wrote.Kind)
	require.Equal(t, dispatchSessionID, wrote.ID)
	require.Contains(t, payload, "quiet", "the comment frame carries no quiet field: %s", envelope.Payload)
	var quiet bool
	require.NoError(t, json.Unmarshal(payload["quiet"], &quiet))
	require.False(t, quiet, "an agent's comment on an issue was published quiet: %s", envelope.Payload)
}

func requireAgentStreamRelayed(t *testing.T, session *natsgo.Conn, port int) {
	t.Helper()
	control, err := session.SubscribeSync(contracts.AgentStreamControlSubject(dispatchSessionID))
	require.NoError(t, err)
	t.Cleanup(func() { _ = control.Unsubscribe() })
	require.NoError(t, session.FlushWithContext(testnats.Context(t)))

	jar := signInDispatchPerson(t, port)

	ctx := testwait.Context(t)
	dialer := websocket.Dialer{Jar: jar}
	socket, _, err := dialer.DialContext(ctx, "ws://127.0.0.1:"+strconv.Itoa(port)+"/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev", nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = socket.Close() })
	if deadline, bounded := testwait.GiveUpAt(t); bounded {
		require.NoError(t, socket.SetReadDeadline(deadline))
		require.NoError(t, socket.SetWriteDeadline(deadline))
	}
	require.NoError(t, socket.WriteJSON(map[string]any{
		"type": "subscribe", "sub": "agent", "view": map[string]string{"kind": "agent", "session_id": dispatchSessionID},
	}))

	watch, err := control.NextMsgWithContext(ctx)
	require.NoError(t, err, "Dispatch sent no agent stream control message")
	require.Equal(t, `{"v":1,"type":"watch"}`, string(watch.Data))
	replay, err := control.NextMsgWithContext(ctx)
	require.NoError(t, err, "Dispatch sent no agent stream control message")
	require.Equal(t, `{"v":1,"type":"replay"}`, string(replay.Data))
	require.NoError(t, replay.Respond(nil))
	requireAgentFrame(t, socket, "responder", `{"v":1,"responding":true}`)

	frame := `{"v":1,"kind":"message","seq":1}`
	require.NoError(t, session.Publish(contracts.AgentStreamFramesSubject(dispatchSessionID), []byte(frame)))
	require.NoError(t, session.FlushWithContext(testnats.Context(t)))
	requireAgentFrame(t, socket, "frame", frame)
}

func requireAgentFrame(t *testing.T, socket *websocket.Conn, event, data string) {
	t.Helper()
	for {
		var frame struct {
			Type  string          `json:"type"`
			Sub   string          `json:"sub"`
			Event string          `json:"event"`
			Data  json.RawMessage `json:"data"`
		}
		require.NoError(t, socket.ReadJSON(&frame))
		if frame.Type == "heartbeat" {
			continue
		}
		require.Equal(t, "agent", frame.Type, "the live socket sent a %s frame, want the agent view's %s", frame.Type, event)
		require.Equal(t, "agent", frame.Sub)
		require.Equal(t, event, frame.Event)
		require.Equal(t, data, string(frame.Data))
		return
	}
}

func requireWebhookRedeliveryBucket(t *testing.T, client *bus.Client, process *cmdtest.Process, github *dispatchGitHub) {
	t.Helper()
	process.WaitForOutput(t, "dispatch: redelivering the GitHub App webhook's failed deliveries")
	github.requireCalled(t, "GET /app/hook/deliveries")
	ctx := testwait.Context(t)
	js, err := client.Connection().JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	kv, err := bus.OpenKeyValue(ctx, client.Connection(), js, bus.WebhookRedeliveryBucket)
	require.NoError(t, err)
	_, err = kv.Put("test", []byte("value"))
	require.NoError(t, err)
	entry, err := kv.Get("test")
	require.NoError(t, err)
	require.Equal(t, []byte("value"), entry.Value())
	watchCtx, cancel := context.WithCancel(ctx)
	watch, err := kv.WatchKeys(watchCtx, "test")
	if err != nil {
		cancel()
	}
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = watch.Stop()
		cancel()
	})
	update := testwait.Receive(t, "the redelivery bucket watch's delivery of its key", watch.Updates())
	require.NotNil(t, update)
	require.Equal(t, "test", update.Key())
}

func postDispatchJSON(t *testing.T, port int, path, body string) []byte {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, dispatchURL(port, path), strings.NewReader(body))
	require.NoError(t, err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+dispatchToken)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer func() {
		if err := response.Body.Close(); err != nil {
			t.Errorf("close Dispatch's response: %v", err)
		}
	}()
	answer, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, response.StatusCode, "POST %s: %s", path, answer)
	return answer
}

func dispatchURL(port int, path string) string {
	return "http://127.0.0.1:" + strconv.Itoa(port) + path
}

type dispatchGitHub struct {
	server *httptest.Server
	mu     sync.Mutex
	paths  []string
}

func newDispatchGitHub(t *testing.T) *dispatchGitHub {
	t.Helper()
	fake := &dispatchGitHub{}
	fake.server = githubtest.Serve(t, githubtest.Spec{
		Record: func(request *http.Request) {
			fake.mu.Lock()
			defer fake.mu.Unlock()
			fake.paths = append(fake.paths, request.Method+" "+request.URL.Path)
		},
		Handle: func(w http.ResponseWriter, request *http.Request) {
			path := request.Method + " " + request.URL.Path
			switch {
			case path == "GET /app":
				_, _ = fmt.Fprint(w, `{"id":1,"slug":"example","name":"Example"}`)
			case path == "GET /app/installations":
				_, _ = fmt.Fprint(w, `[{"id":1,"app_slug":"example","account":{"login":"example"},"permissions":{"actions":"read","pull_requests":"read"}}]`)
			case path == "GET /repos/acme/widgets/installation":
				_, _ = fmt.Fprint(w, `{"id":1,"app_slug":"example","permissions":{"actions":"read","pull_requests":"read"}}`)
			case path == "POST /app/installations/1/access_tokens":
				w.WriteHeader(http.StatusCreated)
				_, _ = fmt.Fprintf(w, `{"token":"example-installation-token","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
			case path == "GET /installation/repositories":
				_, _ = fmt.Fprint(w, `{"total_count":1,"repositories":[{"full_name":"acme/widgets"}]}`)
			case path == "POST /graphql":
				_, _ = fmt.Fprint(w, `{"data":{"search":{"issueCount":0,"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[]}}}`)
			case path == "GET /repos/acme/widgets/actions/workflows":
				header := w.Header()
				header.Set("X-RateLimit-Resource", "core")
				header.Set("X-RateLimit-Used", "1")
				header.Set("X-RateLimit-Limit", "5000")
				header.Set("X-RateLimit-Remaining", "4999")
				header.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
				_, _ = fmt.Fprint(w, `{"total_count":0,"workflows":[]}`)
			case path == "GET /rate_limit":
				_, _ = fmt.Fprintf(w, `{"resources":{"graphql":{"limit":5000,"used":0,"remaining":5000,"reset":%d}}}`, time.Now().Add(time.Hour).Unix())
			case strings.HasPrefix(path, "GET /repos/acme/widgets/actions/workflows/"):
				_, _ = fmt.Fprint(w, `{"total_count":0,"workflow_runs":[]}`)
			case path == "GET /app/hook/deliveries":
				_, _ = fmt.Fprint(w, "[]")
			default:
				t.Errorf("unexpected GitHub App request %s", path)
				http.NotFound(w, request)
			}
		},
	})
	return fake
}

func (f *dispatchGitHub) requireCalled(t *testing.T, want string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the GitHub fake to receive %s", want), func() ([]string, bool) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return slices.Clone(f.paths), slices.Contains(f.paths, want)
	})
}
