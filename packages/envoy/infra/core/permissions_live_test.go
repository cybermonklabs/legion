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

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func init() {
	runTests = func(m *testing.M) int {
		const processes = 2
		if _, ok := testdb.MainSlots(os.Getenv("DISPATCH_TEST_DATABASE_URL"), processes, processes); !ok {
			return 1
		}
		return cmdtest.Main(m)
	}
}

const (
	liveMachineID = "example-host-a"
	liveSession   = "s1"
	liveTopic     = "notifications.team.deploy-squad"
	liveMessage   = `{"topic":"` + liveTopic + `","message":"example message"}`
)

var serverViolation = regexp.MustCompile(`(Publish|Subscription) Violation - .*?Subject "([^"]*)"`)

func TestAListenerWorksOnItsOwnUserWithNoRefusal(t *testing.T) {
	t.Parallel()
	listener := buildTestListener(t)
	for _, set := range []struct {
		name    string
		webhook bool
	}{{"listener", false}, {"webhook listener", true}} {
		t.Run(set.name, func(t *testing.T) {
			t.Parallel()
			seed, server, uri := startGrantServer(t, rendered(t, core.KindListenerHost, liveMachineID, set.webhook))
			process, port := startListener(t, listener, uri, seed)
			t.Logf("healthy /healthz body: %s", requireHealthy(t, process, port, listenerHealthy))

			conn, errs := connect(t, uri, seed)
			postListener(t, process, port, "/v1/messages/publish", liveMessage)
			js, err := conn.JetStream(natsgo.MaxWait(testwait.UntilGiveUp(t)))
			require.NoError(t, err)
			stored, err := js.GetLastMsg(bus.Stream, liveTopic)
			require.NoError(t, err, "the listener stored no message on %s:\n%s", liveTopic, process.Output.String())
			var sent contracts.Envelope
			require.NoError(t, json.Unmarshal(stored.Data, &sent))
			require.Equal(t, liveTopic, sent.Topic)
			require.Equal(t, "example message", sent.PayloadSummary)

			const control = "outside.example"
			require.NoError(t, conn.Publish(control, nil))
			requireViolation(t, conn, errs, `Publish to "`+control+`"`)
			for _, v := range violationsOnceLogged(t, server, control) {
				require.Equal(t, control, v[2], "the server refused what the listener asks for: %s\n%s", v[0], process.Output.String())
			}
		})
	}
}

func TestAListenerThatCannotMakeTheLogNeverAnswersHealthy(t *testing.T) {
	t.Parallel()
	listener := buildTestListener(t)
	const create = "$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS"
	without := rendered(t, core.KindListenerHost, liveMachineID, false)
	held := len(without.Publish.Allow)
	without.Publish.Allow = slices.DeleteFunc(without.Publish.Allow, func(entry string) bool { return entry == create })
	require.Len(t, without.Publish.Allow, held-1, "the listener's set does not hold %s", create)
	for name, grant := range map[string]core.Permissions{
		"its own user without that call":        without,
		"the user that a host's sessions share": rendered(t, core.KindHost, liveMachineID, false),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seed, server, uri := startGrantServer(t, grant)
			process, port := startListener(t, listener, uri, seed)
			requireRetryingNeverHealthy(t, process, port)
			violationsOnceLogged(t, server, create)
		})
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
	_, sessionKey := testnats.User(t)
	session := core.SessionPermissions()
	return startGrantServer(t, core.ListenerPermissions(liveMachineID),
		core.User{Name: "example-sessions", NKey: sessionKey, Publish: &session.Publish, Subscribe: &session.Subscribe})
}

func buildEnvoyCommand(t *testing.T, name string, flags ...string) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-" + name, Dir: filepath.Join("..", "..", "cmd", name), Flags: flags})
}

func buildTestListener(t *testing.T) string {
	t.Helper()
	return buildEnvoyCommand(t, "listener", "-ldflags", "-X main.storeRequestWaitBuild=2h0m0s")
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
	const refusal = `"level":"ERROR","msg":"notification stream refused by the NATS grant; retrying"`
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

func nextEnvelope(t *testing.T, process *cmdtest.Process, sub *natsgo.Subscription) (contracts.Envelope, *natsgo.Msg) {
	t.Helper()
	ctx := testwait.Context(t)
	for {
		msg, err := sub.NextMsgWithContext(ctx)
		require.NoError(t, err, "no message reached %s:\n%s", sub.Subject, process.Output.String())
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
