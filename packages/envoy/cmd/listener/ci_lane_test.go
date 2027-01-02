package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	ciLaneStreamName   = "ENVOY_CI_EVENTS"
	ciLaneSubjects     = "notifications.ci.>"
	ciLaneSecret       = "ci-lane-secret"
	ciLaneMaxBytes     = 1_808_731_734_016
	clickHouseDurable  = "clickhouse-ci"
	clickHouseAckWait  = 60 * time.Second
	clickHouseInFlight = 10_000
)

func ciLaneListenerEnv(extra ...string) []string {
	return append([]string{"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=" + ciLaneSecret, "ENVOY_REVIEWER_APP_ID=1"}, extra...)
}

func recordedDelivery(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", "recorded", name+".json"))
	if err != nil {
		t.Fatalf("read the recorded delivery %s: %v", name, err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatalf("compact the recorded delivery %s: %v", name, err)
	}
	return compact.Bytes()
}

func recordedRun(t *testing.T, action string) []byte {
	t.Helper()
	if action != "in_progress" {
		return recordedDelivery(t, "workflow_run-"+action)
	}
	var body map[string]any
	if err := json.Unmarshal(recordedDelivery(t, "workflow_run-requested"), &body); err != nil {
		t.Fatal(err)
	}
	body["action"] = action
	body["workflow_run"].(map[string]any)["status"] = action
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func requireClickHousesDurable(t *testing.T, js natsgo.JetStreamContext, copies int) {
	t.Helper()
	if _, err := js.ConsumerInfo(ciLaneStreamName, clickHouseDurable, testnats.MaxWait(t)); errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("the hub holds no %s on %s after the listener's start", clickHouseDurable, ciLaneStreamName)
	}
	held := testnats.AwaitConsumerCopies(t, js, ciLaneStreamName, clickHouseDurable, copies).Config
	for _, row := range []struct {
		field     string
		got, want any
	}{
		{"durable", held.Durable, clickHouseDurable},
		{"deliver subject (a pull consumer)", held.DeliverSubject, ""},
		{"ack policy", held.AckPolicy, natsgo.AckExplicitPolicy},
		{"deliver policy", held.DeliverPolicy, natsgo.DeliverAllPolicy},
		{"replay policy", held.ReplayPolicy, natsgo.ReplayInstantPolicy},
		{"redelivery limit", held.MaxDeliver, -1},
		{"deliveries unacknowledged at most", held.MaxAckPending, clickHouseInFlight},
		{"ack wait", held.AckWait, clickHouseAckWait},
		{"filter subject", held.FilterSubject, ciLaneSubjects},
		{"replicas (none of its own, so its stream's)", held.Replicas, 0},
	} {
		if row.got != row.want {
			t.Errorf("%s's %s is %v, want %v", clickHouseDurable, row.field, row.got, row.want)
		}
	}
}

func postSignedDelivery(t *testing.T, listener *listenerProcess, event, delivery string, body []byte) (int, string) {
	t.Helper()
	answer := answerSignedDelivery(t, listener, event, delivery, body)
	return answer.status, answer.body
}

func answerSignedDelivery(t *testing.T, listener *listenerProcess, event, delivery string, body []byte) webhookAnswer {
	t.Helper()
	return postWebhook(t, testwait.Context(t), "127.0.0.1:"+strconv.Itoa(listener.port), "/webhook/github", map[string]string{
		"X-GitHub-Delivery":   delivery,
		"X-GitHub-Event":      event,
		"X-Hub-Signature-256": "sha256=" + hmacHex(ciLaneSecret, string(body)),
	}, body)
}

func requireDelivered(t *testing.T, listener *listenerProcess, event, delivery string, body []byte) {
	t.Helper()
	if status, answer := postSignedDelivery(t, listener, event, delivery, body); status < 200 || status > 299 {
		t.Fatalf("the %s delivery %s: status %d %q, want 2xx\n%s", event, delivery, status, answer, listener.Output.String())
	}
}

func streamMessages(t testing.TB, js natsgo.JetStreamContext, stream string) []*natsgo.RawStreamMsg {
	t.Helper()
	info, err := js.StreamInfo(stream, testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	var held []*natsgo.RawStreamMsg
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := js.GetMsg(stream, seq, testnats.MaxWait(t))
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatalf("read message %d of %s: %v", seq, stream, err)
		}
		held = append(held, msg)
	}
	return held
}

func streamAbsent(t *testing.T, js natsgo.JetStreamContext, stream string) bool {
	t.Helper()
	_, err := js.StreamInfo(stream, testnats.MaxWait(t))
	if err != nil && !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("read %s: %v", stream, err)
	}
	return errors.Is(err, natsgo.ErrStreamNotFound)
}

func ciEventsRow(t *testing.T) topology.Store {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() == ciLaneStreamName {
			return store
		}
	}
	t.Fatalf("the topology table declares no %s", ciLaneStreamName)
	return topology.Store{}
}

type ciLaneHub struct {
	cluster *testnats.Cluster
	url     string
	conn    *natsgo.Conn
	js      natsgo.JetStreamContext
}

func startCILaneHub(t *testing.T) *ciLaneHub {
	t.Helper()
	cluster := testnats.LargeFileStoreLimit.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	return &ciLaneHub{cluster: cluster, url: cluster.Servers[0].URL(), conn: conn, js: js}
}

func startCILaneListener(t *testing.T, url, machineID string, provision bool, env ...string) *listenerProcess {
	t.Helper()
	binary := aloneListenerBinary(t)
	start := startListenerProcessAsIs
	if provision {
		start = startListenerProcess
	}
	listener := start(t, binary, url, machineID, env...)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})
	listener.waitHealthy(t)
	return listener
}

func unsignedServiceToken(account string) string {
	encode := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	now := time.Now()
	return encode(map[string]string{"alg": "none"}) + "." +
		encode(map[string]any{"sub": account, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}) + ".unsigned"
}

func startCalloutCILaneHub(t *testing.T, machineID string) (*ciLaneHub, []string) {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	cluster := testnats.LargeFileStoreLimit.StartClusterWithCallout(t, 3, keys,
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	url := cluster.Servers[0].URL()
	conn, err := testnats.ConnectSeed(t, url, adminSeed)
	if err != nil {
		t.Fatalf("connect as the admin: %v", err)
	}
	t.Cleanup(conn.Close)
	bustest.ProvisionURL(t, url, 1, bus.WithEnvironment(testnats.SeedOnly(adminSeed)))
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const account = "system:serviceaccount:envoy:ci-lane-webhook-listener"
	services, err := config.ParseNATSServices(string(config.NATSWebhookListener)+"/"+machineID+"/*="+account, boot.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	protected, err := natsgrant.NewProtectedConsumers([]string{"FIXTURE"}, []string{machineID})
	if err != nil {
		t.Fatal(err)
	}
	service, err := natscallout.Start(t.Context(), natscallout.Settings{
		URLs: []string{url}, SeedFile: write("service.seed", keys.ServiceSeed),
		IssuerSeedFile: write("issuer.seed", keys.IssuerSeed), XKeySeedFile: write("xkey.seed", keys.XKeySeed), Services: services,
		Protected: protected,
	}, natscallout.Deps{
		ServiceToken: func(_ context.Context, raw string) (identity.Caller, error) {
			parts := strings.Split(raw, ".")
			if len(parts) != 3 {
				return identity.Caller{}, errors.New("not a token")
			}
			payload, err := base64.RawURLEncoding.DecodeString(parts[1])
			if err != nil {
				return identity.Caller{}, err
			}
			var claims struct {
				Sub      string
				Iat, Exp int64
			}
			if err := json.Unmarshal(payload, &claims); err != nil {
				return identity.Caller{}, err
			}
			return identity.Caller{Account: identity.Account{Kind: services[0].Account.Kind, Address: claims.Sub},
				IssuedAt: time.Unix(claims.Iat, 0), Expiry: time.Unix(claims.Exp, 0)}, nil
		},
		Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("start the auth service: %v", err)
	}
	t.Cleanup(service.Close)
	if err := service.Ready(testwait.Context(t)); err != nil {
		t.Fatalf("the auth service is not ready: %v", err)
	}
	token := write("token", unsignedServiceToken(account))
	return &ciLaneHub{cluster: cluster, url: url, conn: conn, js: js},
		[]string{bus.ServiceTokenFileEnvVar + "=" + token, bus.AllowRemoteEnvVar + "=1"}
}

func baseNotificationTopics(t *testing.T, event, delivery string, body []byte) []string {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	if len(contracts.GithubCIObservations(event, payload, "")) > 0 {
		return nil
	}
	var topics []string
	for _, item := range contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: event, Delivery: delivery, Body: payload, EventID: "e", TraceID: "t"}, "@legion") {
		topics = append(topics, item.Topic)
	}
	return topics
}

func githubLaneSubjects(t *testing.T, js natsgo.JetStreamContext) []string {
	t.Helper()
	var subjects []string
	for _, msg := range streamMessages(t, js, bus.Stream) {
		if strings.HasPrefix(msg.Subject, contracts.GithubTopicPrefix) {
			subjects = append(subjects, msg.Subject)
		}
	}
	return subjects
}

func TestTheWebhookListenerStoresEachWorkflowJobOnceOnTheCILane(t *testing.T) {
	t.Parallel()
	const machineID = "ci-lane-callout"
	hub, credential := startCalloutCILaneHub(t, machineID)
	listener := startCILaneListener(t, hub.url, machineID, false, append(credential, ciLaneListenerEnv("ENVOY_CI_LANE=on")...)...)

	differences, err := reconcile.Check(testwait.Context(t), hub.conn, []topology.Store{ciEventsRow(t)}, reconcile.Options{})
	if err != nil || len(differences) != 0 {
		t.Fatalf("the table's check of %s after the listener's start finds %v (%v), want no difference", ciLaneStreamName, differences, err)
	}

	sent := map[string][]byte{}
	for _, action := range []string{"queued", "waiting", "in_progress", "completed"} {
		body, delivery := recordedDelivery(t, "workflow_job-"+action), uuid.NewString()
		sent[delivery] = body
		requireDelivered(t, listener, "workflow_job", delivery, body)
		requireDelivered(t, listener, "workflow_job", delivery, body)
	}
	var expected []string
	for _, name := range []string{"check_run-completed", "check_suite-completed", "pull_request-opened"} {
		event, _, _ := strings.Cut(name, "-")
		body, guid := recordedDelivery(t, name), uuid.NewString()
		requireDelivered(t, listener, event, guid, body)
		expected = append(expected, baseNotificationTopics(t, event, guid, body)...)
	}
	var checkRun map[string]any
	if err := json.Unmarshal(recordedDelivery(t, "check_run-completed"), &checkRun); err != nil {
		t.Fatal(err)
	}
	head, _ := checkRun["check_run"].(map[string]any)["head_sha"].(string)
	status, err := json.Marshal(map[string]any{"id": 1, "sha": head, "name": "example-org/example-repo", "state": "success", "context": "ci", "repository": checkRun["repository"], "sender": checkRun["sender"]})
	if err != nil {
		t.Fatal(err)
	}
	statusGUID := uuid.NewString()
	requireDelivered(t, listener, "status", statusGUID, status)
	expected = append(expected, baseNotificationTopics(t, "status", statusGUID, status)...)

	observations := contracts.GithubCIObservations("check_run", checkRun, "")
	if len(observations) == 0 {
		t.Fatal("the recorded check run makes no CI observation")
	}
	records, err := hub.js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.CIStateBucket, err)
	}
	for _, observation := range observations {
		key := cistore.Key(observation.Owner, observation.Repo, observation.Number, observation.SHA)
		testwait.Until(t, "the check run's CI record "+key, func() (string, bool) {
			if _, err := records.Get(key); err != nil {
				return err.Error(), false
			}
			return "", true
		})
	}

	held := streamMessages(t, hub.js, ciLaneStreamName)
	if len(held) != len(sent) {
		t.Fatalf("%s holds %d messages, want one for each of the %d deliveries, each sent twice", ciLaneStreamName, len(held), len(sent))
	}
	for _, msg := range held {
		delivery := msg.Header.Get(natsgo.MsgIdHdr)
		body, known := sent[delivery]
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			t.Fatalf("decode the stored envelope: %v", err)
		}
		if !known || !bytes.Equal([]byte(item.Payload), body) || item.SourceEventID != delivery || !strings.HasPrefix(msg.Subject, "notifications.ci.") || !strings.HasSuffix(msg.Subject, ".workflow_job") {
			t.Errorf("the message at %d is on %s under id %q with delivery %q, want a sent delivery's body whole on notifications.ci.<owner>.<repo>.workflow_job under its GUID", msg.Sequence, msg.Subject, delivery, item.SourceEventID)
		}
		delete(sent, delivery)
	}
	if got := githubLaneSubjects(t, hub.js); !slices.Equal(got, expected) {
		t.Errorf("the notification stream holds %q on GitHub's lane, want what the route published before the lane, %q", got, expected)
	}
}

func TestTheWebhookListenerStoresEachWorkflowRunOnceOnTheCILane(t *testing.T) {
	t.Parallel()
	const machineID = "ci-lane-runs"
	hub, credential := startCalloutCILaneHub(t, machineID)
	listener := startCILaneListener(t, hub.url, machineID, false, append(credential, ciLaneListenerEnv("ENVOY_CI_LANE=on")...)...)
	sent := map[string][]byte{}
	var expected []string
	for _, action := range []string{"requested", "in_progress", "completed"} {
		body, delivery := recordedRun(t, action), uuid.NewString()
		sent[delivery] = body
		requireDelivered(t, listener, "workflow_run", delivery, body)
		requireDelivered(t, listener, "workflow_run", delivery, body)
		expected = append(expected, baseNotificationTopics(t, "workflow_run", delivery, body)...)
	}
	held := streamMessages(t, hub.js, ciLaneStreamName)
	if len(held) != len(sent) {
		t.Fatalf("%s holds %d messages, want one for each of the %d deliveries, each sent twice", ciLaneStreamName, len(held), len(sent))
	}
	for _, msg := range held {
		delivery := msg.Header.Get(natsgo.MsgIdHdr)
		body, known := sent[delivery]
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			t.Fatalf("decode the stored envelope: %v", err)
		}
		if !known || !bytes.Equal([]byte(item.Payload), body) || item.SourceEventID != delivery || msg.Subject != "notifications.ci.scrubbed-login-1.octo-repo.workflow_run" {
			t.Errorf("the message at %d is on %s under id %q with delivery %q, want a sent delivery's body whole on notifications.ci.scrubbed-login-1.octo-repo.workflow_run under its GUID", msg.Sequence, msg.Subject, delivery, item.SourceEventID)
		}
		delete(sent, delivery)
	}
	if got := githubLaneSubjects(t, hub.js); !slices.Equal(got, expected) {
		t.Errorf("the notification stream holds %q on GitHub's lane, want what the GitHub lane publishes for the runs, %q", got, expected)
	}
	info, err := hub.js.StreamInfo(ciLaneStreamName, testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if info.Config.MaxBytes != ciLaneMaxBytes {
		t.Errorf("the %s the listener made holds a byte limit of %d, want %d", ciLaneStreamName, info.Config.MaxBytes, int64(ciLaneMaxBytes))
	}
}

// If this test fails because it is brittle, delete it.
func TestAWebhookListenerCreatesClickHousesDurableAndNeverChangesIt(t *testing.T) {
	t.Parallel()
	t.Run("an absent stream", func(t *testing.T) {
		t.Parallel()
		const machineID = "ci-lane-durable"
		hub, credential := startCalloutCILaneHub(t, machineID)
		listener := startCILaneListener(t, hub.url, machineID, false, append(credential, ciLaneListenerEnv("ENVOY_CI_LANE=on")...)...)
		requireClickHousesDurable(t, hub.js, 3)
		output := listener.Output.String()
		for _, line := range []string{"made stream " + ciLaneStreamName, "made consumer " + clickHouseDurable + " on stream " + ciLaneStreamName} {
			if !strings.Contains(output, "github ci lane: "+line+" as its topology row declares it") {
				t.Errorf("the listener's start logged no %q:\n%s", line, output)
			}
		}
	})
	t.Run("a held stream and an absent durable", func(t *testing.T) {
		t.Parallel()
		hub := startCILaneHub(t)
		testnats.CreateStreamOn(t, hub.conn, ciEventsRow(t).Config())
		testnats.AwaitStreamCopies(t, hub.js, ciLaneStreamName, 3)
		creates, err := hub.conn.SubscribeSync("$JS.API.STREAM.CREATE." + ciLaneStreamName)
		if err != nil {
			t.Fatal(err)
		}
		if err := hub.conn.Flush(); err != nil {
			t.Fatal(err)
		}
		startCILaneListener(t, hub.url, "ci-lane-held-stream", true, ciLaneListenerEnv("ENVOY_CI_LANE=on")...)
		requireClickHousesDurable(t, hub.js, 3)
		if msg, err := creates.NextMsg(0); err == nil {
			t.Errorf("the listener sent a create of the held %s: %s", ciLaneStreamName, msg.Data)
		}
	})
	t.Run("a held stream of one copy", func(t *testing.T) {
		t.Parallel()
		hub := startCILaneHub(t)
		config := ciEventsRow(t).Config()
		config.Replicas = 1
		testnats.CreateStreamOn(t, hub.conn, config)
		testnats.AwaitStreamCopies(t, hub.js, ciLaneStreamName, 1)
		listener := startCILaneListener(t, hub.url, "ci-lane-one-copy", true, ciLaneListenerEnv("ENVOY_CI_LANE=on")...)
		requireClickHousesDurable(t, hub.js, 1)
		if output := listener.Output.String(); !strings.Contains(output, "stream "+ciLaneStreamName+": num_replicas is 1, declared 3") {
			t.Errorf("the listener logged no num_replicas difference of %s:\n%s", ciLaneStreamName, output)
		}
	})
	t.Run("a held durable at another ack wait", func(t *testing.T) {
		t.Parallel()
		hub := startCILaneHub(t)
		row := ciEventsRow(t)
		testnats.CreateStreamOn(t, hub.conn, row.Config())
		testnats.AwaitStreamCopies(t, hub.js, ciLaneStreamName, 3)
		if len(row.Consumers) != 1 {
			t.Fatalf("the topology table declares %d consumers on %s, want one, %s", len(row.Consumers), ciLaneStreamName, clickHouseDurable)
		}
		differing := row.Consumers[0].Config
		differing.AckWait = 30 * time.Second
		if _, err := hub.js.AddConsumer(ciLaneStreamName, &differing, testnats.MaxWait(t)); err != nil {
			t.Fatalf("make %s at an ack wait of 30s: %v", clickHouseDurable, err)
		}
		testnats.AwaitConsumerCopies(t, hub.js, ciLaneStreamName, clickHouseDurable, 3)
		var writes []*natsgo.Subscription
		for _, subject := range []string{"$JS.API.CONSUMER.*." + ciLaneStreamName + ".>", "$JS.API.CONSUMER.DURABLE.CREATE." + ciLaneStreamName + ".>"} {
			sub, err := hub.conn.SubscribeSync(subject)
			if err != nil {
				t.Fatal(err)
			}
			writes = append(writes, sub)
		}
		if err := hub.conn.Flush(); err != nil {
			t.Fatal(err)
		}
		listener := startCILaneListener(t, hub.url, "ci-lane-held-durable", true, ciLaneListenerEnv("ENVOY_CI_LANE=on")...)
		info, err := hub.js.ConsumerInfo(ciLaneStreamName, clickHouseDurable, testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		if info.Config.AckWait != 30*time.Second {
			t.Errorf("%s's ack wait is %s after the listener's start, want the 30s it held", clickHouseDurable, info.Config.AckWait)
		}
		for _, sub := range writes {
			for {
				msg, err := sub.NextMsg(0)
				if err != nil {
					break
				}
				if !strings.HasPrefix(msg.Subject, "$JS.API.CONSUMER.INFO.") {
					t.Errorf("the listener sent %s: %s", msg.Subject, msg.Data)
				}
			}
		}
		output := listener.Output.String()
		if !strings.Contains(output, "consumer "+clickHouseDurable+" on stream "+ciLaneStreamName+": ack_wait is 30s, declared 1m0s") {
			t.Errorf("the listener logged no ack_wait difference of %s:\n%s", clickHouseDurable, output)
		}
	})
}

func TestAWorkflowJobTheCILaneCannotStoreIsAnswered5xx(t *testing.T) {
	t.Parallel()
	hub := startCILaneHub(t)
	proxy := testnats.StartProxy(t, hub.url)
	listener := startCILaneListener(t, proxy.URL(), "ci-lane-refused", true, ciLaneListenerEnv("ENVOY_CI_LANE=on")...)
	queued := recordedDelivery(t, "workflow_job-queued")
	requireDelivered(t, listener, "workflow_job", uuid.NewString(), queued)

	delivery := uuid.NewString()
	held := proxy.Withhold("notifications.ci.scrubbed-login-2.Hello-World.workflow_job", delivery)
	if status, answer := postSignedDelivery(t, listener, "workflow_job", delivery, queued); status != http.StatusServiceUnavailable {
		t.Fatalf("an unanswered CI publish: status %d %q, want 503", status, answer)
	}
	select {
	case <-held.Held():
	default:
		t.Fatal("the CI publish never reached the proxy")
	}

	if err := hub.js.DeleteStream(ciLaneStreamName, testnats.MaxWait(t)); err != nil {
		t.Fatalf("delete %s: %v", ciLaneStreamName, err)
	}
	hub.cluster.AwaitMetaApplied(t)
	actions := []string{"queued", "waiting", "in_progress", "completed"}
	for _, action := range actions {
		if status, answer := postSignedDelivery(t, listener, "workflow_job", uuid.NewString(), recordedDelivery(t, "workflow_job-"+action)); status < 500 {
			t.Fatalf("%s with no %s: status %d %q, want 5xx", action, ciLaneStreamName, status, answer)
		}
	}
	refusing := ciEventsRow(t).Config()
	refusing.Replicas, refusing.MaxBytes, refusing.MaxMsgSize = 3, 64<<20, 1024
	testnats.CreateStreamOn(t, hub.conn, refusing)
	testnats.AwaitStreamCopies(t, hub.js, ciLaneStreamName, 3)
	for _, action := range actions {
		if status, answer := postSignedDelivery(t, listener, "workflow_job", uuid.NewString(), recordedDelivery(t, "workflow_job-"+action)); status < 500 {
			t.Fatalf("%s with a stream that refuses the message: status %d %q, want 5xx", action, status, answer)
		}
	}
}

// A full store of CI deliveries refuses a new one and drops none of those that it holds: the listener answers
// the refused one with 503 and Retry-After, and counts it. Every other notification is stored meanwhile. The
// breaks it catches are a full store that discards its oldest delivery with nobody told, and one that stops
// the notifications too.
func TestAFullCILaneRefusesANewDeliveryAndKeepsTheStoredOnes(t *testing.T) {
	t.Parallel()
	hub := startCILaneHub(t)
	small := ciEventsRow(t).Config()
	small.MaxBytes = 64 << 10
	testnats.CreateStreamOn(t, hub.conn, small)
	testnats.AwaitStreamCopies(t, hub.js, ciLaneStreamName, 3)
	listener := startCILaneListener(t, hub.url, "ci-lane-full", true, ciLaneListenerEnv("ENVOY_CI_LANE=on")...)
	completed, first := recordedDelivery(t, "workflow_job-completed"), uuid.NewString()
	requireDelivered(t, listener, "workflow_job", first, completed)
	requireDelivered(t, listener, "workflow_job", first, completed)
	if held := streamMessages(t, hub.js, ciLaneStreamName); len(held) != 1 {
		t.Fatalf("one delivery sent twice left %d messages, want one", len(held))
	}
	refused := 0
	for range 11 {
		answer := answerSignedDelivery(t, listener, "workflow_job", uuid.NewString(), completed)
		if answer.status < 300 {
			continue
		}
		refused++
		var refusal listenerwire.APIError
		if err := json.Unmarshal([]byte(answer.body), &refusal); err != nil || answer.status != http.StatusServiceUnavailable || answer.retryAfter != "1" ||
			!strings.HasPrefix(refusal.Error, streamFullPrefix+": ") || refusal.Code != listenerwire.CodeStreamFull {
			t.Fatalf("a delivery to the full stream: status %d, Retry-After %q, %q; want 2xx, or 503 with Retry-After: 1, the code %s and an error that opens with %q",
				answer.status, answer.retryAfter, answer.body, listenerwire.CodeStreamFull, streamFullPrefix)
		}
	}
	held := streamMessages(t, hub.js, ciLaneStreamName)
	if refused == 0 || len(held)+refused != 12 {
		t.Fatalf("of 12 deliveries the full stream holds %d and the listener refused %d, want each one it does not hold refused and at least one refused", len(held), refused)
	}
	_, metrics := do(t, mustRequest(t, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(listener.port)+"/metrics"))
	if want := fmt.Sprintf("%s{store=%q,method=%q} %d", bus.StoreFullRefusalsMetric, ciLaneStreamName, "publish", refused); !strings.Contains(metrics, want+"\n") {
		t.Fatalf("/metrics does not carry %s, one count for each refused delivery:\n%s", want, metrics)
	}
	if held[0].Header.Get(natsgo.MsgIdHdr) != first {
		t.Errorf("the full stream no longer holds the first delivery")
	}
	requireDelivered(t, listener, "push", uuid.NewString(), []byte(`{"ref":"refs/heads/main","repository":{"full_name":"acme/widgets","id":541},"sender":{"login":"octocat","type":"User"}}`))
	const notification = "notifications.github.acme.widgets.push.branch.main"
	if stored := githubLaneSubjects(t, hub.js); !slices.Contains(stored, notification) {
		t.Errorf("%s holds %q while %s is full, want %s among them", bus.Stream, stored, ciLaneStreamName, notification)
	}
}

func TestABodyPastTheHubsMaxPayloadIsStoredAsOneMarker(t *testing.T) {
	t.Parallel()
	hub := startCILaneHub(t)
	listener := startCILaneListener(t, hub.url, "ci-lane-marker", true, ciLaneListenerEnv("ENVOY_CI_LANE=on")...)
	var job map[string]any
	if err := json.Unmarshal(recordedDelivery(t, "workflow_job-completed"), &job); err != nil {
		t.Fatal(err)
	}
	job["padding"] = strings.Repeat("x", int(hub.conn.MaxPayload()))
	body, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	delivery := uuid.NewString()
	requireDelivered(t, listener, "workflow_job", delivery, body)
	held := streamMessages(t, hub.js, ciLaneStreamName)
	if len(held) != 1 {
		t.Fatalf("%s holds %d messages, want the one marker", ciLaneStreamName, len(held))
	}
	var item contracts.Envelope
	if err := json.Unmarshal(held[0].Data, &item); err != nil {
		t.Fatalf("decode the stored envelope: %v", err)
	}
	var marker struct {
		BodyOmitted string `json:"body_omitted"`
		BodyBytes   int    `json:"body_bytes"`
		Delivery    string `json:"delivery"`
		Repository  string `json:"repository"`
		ObjectID    string `json:"object_id"`
		HeadSHA     string `json:"head_sha"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &marker); err != nil || marker.Delivery != delivery || marker.BodyBytes != len(body) ||
		marker.BodyOmitted == "" || marker.Repository == "" || marker.ObjectID == "" || marker.HeadSHA == "" {
		t.Fatalf("the stored payload is %+v (%v), want a marker naming delivery %s, its repository, job, head and %d bytes", marker, err, delivery, len(body))
	}
	if len(held[0].Data) >= len(body) {
		t.Errorf("the marker is %d bytes, want fewer than the body's %d", len(held[0].Data), len(body))
	}
}

// call of ENVOY_CI_EVENTS, keeps its start up and not ready, /livez 204 and /healthz 503
// "starting", and serves no webhook: it names the refused read at ERROR at each try with the grant
// it lacks, after a wait of 1 s and then 2 s, since every pod of the machine connects as one NATS
// user and an exit would only send each into a crash loop. Once the hub gives the user the webhook
// listener's grant, a later try reads the stream and the listener is ready.
func TestAWebhookListenerUnderTheListenerGrantWaitsForTheCIEventsStreamsGrant(t *testing.T) {
	t.Parallel()
	const machineID = "ci-lane-listener-grant"
	seed, public := testnats.User(t)
	granted := func(grant natsgrant.Permissions) testnats.GrantedUser {
		return testnats.GrantedUser{Public: public, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
			Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
		}}
	}
	server := testnats.StartGranted(t, granted(natsgrant.Listener(machineID, storeWords)))
	bustest.ProvisionURL(t, server.AdminURL, 1)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	held := ciEventsRow(t).Config()
	held.Replicas, held.MaxBytes = 1, 1<<20
	testnats.CreateStreamOn(t, admin, held)
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), server.URL(), machineID,
		append(ciLaneListenerEnv("ENVOY_CI_LANE=on"), bus.NkeySeedEnvVar+"="+seed)...)
	const while = "the NATS grant refused the read of " + ciLaneStreamName
	refusals := func() []map[string]any {
		return linesIn(listener.Output.String(), ciEventsStreamRefusedLine, map[string]any{
			"level": "ERROR", "stream": ciLaneStreamName, "grant": webhookListenerGrant, "subject": ciStreamInfoSubject})
	}
	testwait.Until(t, "the listener to name the refused read of "+ciLaneStreamName+" at two tries", func() (int, bool) {
		requireLiveAndStarting(t, listener, while)
		if output := listener.Output.String(); strings.Contains(output, "envoy-listener webhooks open") {
			t.Fatalf("the listener opened its webhooks under a grant that holds no call of %s:\n%s", ciLaneStreamName, output)
		}
		named := len(refusals())
		return named, named >= 2
	})
	for index, wait := range []string{"1s", "2s"} {
		if record := refusals()[index]; record["retry_in"] != wait {
			t.Fatalf("refusal %d = %v, want retry_in %s", index+1, record, wait)
		}
	}
	requireLiveAndStarting(t, listener, while)
	server.Regrant(t, granted(natsgrant.WebhookListener(machineID, storeWords)))
	listener.waitHealthy(t)
}

// If this test fails because it is brittle, delete it.
func TestAListenerUsesADifferingCIStreamAsItIsAndLogsTheDifference(t *testing.T) {
	t.Parallel()
	hub := startCILaneHub(t)
	differing := ciEventsRow(t).Config()
	differing.MaxBytes = 1 << 30
	testnats.CreateStreamOn(t, hub.conn, differing)
	testnats.AwaitStreamCopies(t, hub.js, ciLaneStreamName, 3)
	updates, err := hub.conn.SubscribeSync("$JS.API.STREAM.UPDATE." + ciLaneStreamName)
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	listener := startCILaneListener(t, hub.url, "ci-lane-differing", true, ciLaneListenerEnv("ENVOY_CI_LANE=on")...)
	info, err := hub.js.StreamInfo(ciLaneStreamName, testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if info.Config.MaxBytes != 1<<30 {
		t.Errorf("%s's byte limit is %d after the listener's start, want the %d it held", ciLaneStreamName, info.Config.MaxBytes, 1<<30)
	}
	if msg, err := updates.NextMsg(0); err == nil {
		t.Errorf("the listener sent an update of %s: %s", ciLaneStreamName, msg.Data)
	}
	output := listener.Output.String()
	if !strings.Contains(output, "max_bytes") || !strings.Contains(output, strconv.Itoa(1<<30)) || !strings.Contains(output, ciLaneStreamName) {
		t.Errorf("the listener logged no difference of %s's max_bytes:\n%s", ciLaneStreamName, output)
	}
}

func TestAListenerWithTheCILaneUnsetPublishesWhatItPublishedBefore(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	const probe = "CI_LANE_PROBE"
	testnats.CreateStreamOn(t, conn, natsgo.StreamConfig{Name: probe, Subjects: []string{ciLaneSubjects}, Storage: natsgo.MemoryStorage})
	calls, err := conn.SubscribeSync("$JS.API.*.*." + ciLaneStreamName + ".>")
	if err != nil {
		t.Fatal(err)
	}
	streamCalls, err := conn.SubscribeSync("$JS.API.STREAM.*." + ciLaneStreamName)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	listener := startCILaneListener(t, uri, "ci-lane-unset", true, ciLaneListenerEnv()...)
	type delivery struct {
		event string
		body  []byte
	}
	var deliveries []delivery
	for _, name := range []string{"pull_request-opened", "issue_comment-created", "workflow_job-queued", "workflow_job-in_progress", "workflow_job-waiting", "workflow_job-completed"} {
		event, _, _ := strings.Cut(name, "-")
		deliveries = append(deliveries, delivery{event, recordedDelivery(t, name)})
	}
	for _, action := range []string{"requested", "in_progress", "completed"} {
		deliveries = append(deliveries, delivery{"workflow_run", recordedRun(t, action)})
	}
	var expected []string
	for _, sent := range deliveries {
		guid := uuid.NewString()
		requireDelivered(t, listener, sent.event, guid, sent.body)
		expected = append(expected, baseNotificationTopics(t, sent.event, guid, sent.body)...)
	}
	if got := githubLaneSubjects(t, js); !slices.Equal(got, expected) {
		t.Errorf("the notification stream holds %q on GitHub's lane, want %q", got, expected)
	}
	if held := streamMessages(t, js, probe); len(held) != 0 {
		t.Errorf("%d messages reached %s, want none: the first on %s", len(held), ciLaneSubjects, held[0].Subject)
	}
	for _, sub := range []*natsgo.Subscription{calls, streamCalls} {
		if msg, err := sub.NextMsg(0); err == nil {
			t.Errorf("the listener sent %s with ENVOY_CI_LANE unset", msg.Subject)
		}
	}
	if !streamAbsent(t, js, ciLaneStreamName) {
		t.Errorf("the listener created %s with ENVOY_CI_LANE unset", ciLaneStreamName)
	}
}

func TestTheListenerPublishesCICopiesOnlyWhenEnabled(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		env  []string
	}{
		{name: "unset"},
		{name: "on", env: []string{"ENVOY_GITHUB_CI_COPIES=on"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.Start(t)
			conn := testnats.Connect(t, uri)
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			const copyStream = "ENVOY_CI_COPIES"
			testnats.CreateStreamOn(t, conn, natsgo.StreamConfig{Name: copyStream, Subjects: []string{"envoy.ci.copies.>"}})
			testnats.CreateStreamOn(t, conn, natsgo.StreamConfig{Name: "ENVOY_CI_RECEIPTS", Subjects: []string{"envoy.ci.receipts.>"}})
			listener := startCILaneListener(t, uri, "ci-copies-"+row.name, true, ciLaneListenerEnv(row.env...)...)
			requireDelivered(t, listener, "workflow_job", uuid.NewString(), recordedDelivery(t, "workflow_job-completed"))
			if got := githubLaneSubjects(t, js); len(got) != 0 {
				t.Fatalf("an unfollowed event stored notifications: %v", got)
			}
			raw := streamMessages(t, js, copyStream)
			receipts := streamMessages(t, js, "ENVOY_CI_RECEIPTS")
			if len(row.env) == 0 {
				if len(raw) != 0 || len(receipts) != 0 {
					t.Fatalf("copying off stored %d raw messages and %d receipts", len(raw), len(receipts))
				}
			} else if len(raw) != 1 || raw[0].Subject != "envoy.ci.copies.scrubbed-login-2.Hello-World.workflow_job.completed" || raw[0].Header.Get("Nats-TTL") != "" ||
				len(receipts) != 1 || receipts[0].Subject != "envoy.ci.receipts.scrubbed-login-2.Hello-World.workflow_job.completed" || receipts[0].Header.Get("Nats-TTL") != "" {
				t.Fatalf("copying on stored %v, %v; want one raw workflow job and one Dispatch receipt with no Nats-TTL", raw, receipts)
			}
		})
	}
}
