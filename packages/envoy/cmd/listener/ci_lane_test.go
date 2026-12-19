package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// The CI lane's stream, subjects, byte limit and its two durables, ClickHouse's and Dispatch's, as
// the hub holds them, written out here so these tests read the hub rather than the code under test.
const (
	ciLaneStreamName   = "ENVOY_CI_EVENTS"
	ciLaneSubjects     = "notifications.ci.>"
	ciLaneSecret       = "ci-lane-secret"
	ciLaneMaxBytes     = 384_393_281_536
	clickHouseDurable  = "clickhouse-ci"
	clickHouseAckWait  = 60 * time.Second
	clickHouseInFlight = 10_000
	dispatchDurable    = "dispatch-ci"
	dispatchAckWait    = 2 * time.Minute
	dispatchInFlight   = 1_000
	// heldMaxBytes is the byte limit an older release made the stream at, below the row's, which
	// a listener of this release raises.
	heldMaxBytes = 134_836_387_840
)

// dispatchFilters are Dispatch's durable's six filter subjects.
var dispatchFilters = []string{
	"notifications.ci.*.*.check_run",
	"notifications.ci.*.*.check_suite",
	"notifications.ci.*.*.status",
	"notifications.ci.*.*.workflow_run",
	"notifications.ci.*.*.workflow_job",
	"notifications.ci.*.*.repair",
}

func ciLaneListenerEnv(extra ...string) []string {
	return append([]string{"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=" + ciLaneSecret, "ENVOY_REVIEWER_APP_ID=1"}, extra...)
}

// recordedDelivery is GitHub's documented example scripts/fixtures/github/recorded/<name>.json,
// compact as GitHub sends a body.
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

// recordedRun is a workflow_run delivery of action, compact as GitHub sends a body: GitHub's
// documented example of requested or completed, and for in_progress the requested example with
// its action and its run's status in_progress.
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

// ciDurable is a durable of ENVOY_CI_EVENTS as its topology row declares it.
type ciDurable struct {
	name     string
	inFlight int
	ackWait  time.Duration
	filter   string
	filters  []string
}

// The CI lane's two durables: ClickHouse's over the whole lane, and Dispatch's over exactly the six
// CI kinds Dispatch reads.
var (
	clickHouseCI = ciDurable{name: clickHouseDurable, inFlight: clickHouseInFlight, ackWait: clickHouseAckWait, filter: ciLaneSubjects}
	dispatchCI   = ciDurable{name: dispatchDurable, inFlight: dispatchInFlight, ackWait: dispatchAckWait, filters: dispatchFilters}
)

// requireCIDurable fails t unless the hub js reads holds want as its topology row declares it, in
// copies settled copies, its stream's: a pull consumer of explicit acknowledgement over want's
// filter subjects, from the stream's first message, replayed at once, with no redelivery limit,
// want's limit of deliveries unacknowledged and ack wait, and no replica count of its own. The
// listener's start made or found the durable before it served, so a durable the hub lacks fails t
// at once; only an existing durable's copies are waited for.
func requireCIDurable(t *testing.T, js natsgo.JetStreamContext, want ciDurable, copies int) {
	t.Helper()
	if _, err := js.ConsumerInfo(ciLaneStreamName, want.name, testnats.MaxWait(t)); errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("the hub holds no %s on %s after the listener's start", want.name, ciLaneStreamName)
	}
	held := testnats.AwaitConsumerCopies(t, js, ciLaneStreamName, want.name, copies).Config
	for _, row := range []struct {
		field     string
		got, want any
	}{
		{"durable", held.Durable, want.name},
		{"deliver subject (a pull consumer)", held.DeliverSubject, ""},
		{"ack policy", held.AckPolicy, natsgo.AckExplicitPolicy},
		{"deliver policy", held.DeliverPolicy, natsgo.DeliverAllPolicy},
		{"replay policy", held.ReplayPolicy, natsgo.ReplayInstantPolicy},
		{"redelivery limit", held.MaxDeliver, -1},
		{"deliveries unacknowledged at most", held.MaxAckPending, want.inFlight},
		{"ack wait", held.AckWait, want.ackWait},
		{"filter subject", held.FilterSubject, want.filter},
		{"replicas (none of its own, so its stream's)", held.Replicas, 0},
	} {
		if row.got != row.want {
			t.Errorf("%s's %s is %v, want %v", want.name, row.field, row.got, row.want)
		}
	}
	if !slices.Equal(held.FilterSubjects, want.filters) {
		t.Errorf("%s's filter subjects are %q, want exactly %q", want.name, held.FilterSubjects, want.filters)
	}
}

// postSignedDelivery posts body, signed with ciLaneSecret, to the listener's GitHub route as
// event under delivery, and returns the answer's status and body.
func postSignedDelivery(t *testing.T, listener *listenerProcess, event, delivery string, body []byte) (int, string) {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(ciLaneSecret))
	mac.Write(body)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(listener.port)+"/webhook/github", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build the %s delivery %s: %v", event, delivery, err)
	}
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	return do(t, request)
}

func requireDelivered(t *testing.T, listener *listenerProcess, event, delivery string, body []byte) {
	t.Helper()
	if status, answer := postSignedDelivery(t, listener, event, delivery, body); status < 200 || status > 299 {
		t.Fatalf("the %s delivery %s: status %d %q, want 2xx\n%s", event, delivery, status, answer, listener.Output.String())
	}
}

// streamMessages are the messages stream holds, oldest first, read as js's user.
func streamMessages(t *testing.T, js natsgo.JetStreamContext, stream string) []*natsgo.RawStreamMsg {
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

// streamAbsent reports whether the hub holds no stream named stream.
func streamAbsent(t *testing.T, js natsgo.JetStreamContext, stream string) bool {
	t.Helper()
	_, err := js.StreamInfo(stream, testnats.MaxWait(t))
	if err != nil && !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("read %s: %v", stream, err)
	}
	return errors.Is(err, natsgo.ErrStreamNotFound)
}

// ciEventsRow is the topology table's row of ENVOY_CI_EVENTS, or fails t when the table holds
// no such row.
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

// ciLaneHub is a three-member hub whose members take the topology table's byte limits, with a
// client of its own that may do anything: what each listener test reads the hub through.
type ciLaneHub struct {
	cluster *testnats.Cluster
	url     string
	conn    *natsgo.Conn
	js      natsgo.JetStreamContext
}

// startCILaneHub starts a hub with no authorization, whose every client may do anything.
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

// startCILaneListener starts the listener as machineID on url with env, logs its output when the
// test fails, and waits for it to serve. Its build is aloneListenerBinary's: among its settings,
// publishAckWaitBuild has a stored publish of the GitHub route, the CI lane's among them, wait for
// the stream's acknowledgement until the route's own deadline rather than the bus's 2 s CI publish
// bound (bus's ciPublishBound), which a loaded three-member hub's acknowledgement can pass. These
// rows read what the lane stores and answers, not that bound.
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

// unsignedServiceToken is a platform token naming account and lapsing in an hour, which the
// test's auth service reads unverified.
func unsignedServiceToken(account string) string {
	encode := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	now := time.Now()
	return encode(map[string]string{"alg": "none"}) + "." +
		encode(map[string]any{"sub": account, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}) + ".unsigned"
}

// startCalloutCILaneHub starts a three-member hub admitted through the auth callout, whose members
// take the table's byte limits, with an admin static user the test reads it through, its buckets
// provisioned, and an auth service in this process that admits the webhook listener of machineID
// with the grant the deployed service answers that kind with (natsgrant.WebhookListener). It
// returns the hub and the environment that makes a listener present that service's token.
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
	if err := bustest.Provision(conn, 1); err != nil {
		t.Fatalf("provision the hub's buckets: %v", err)
	}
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
	service, err := natscallout.Start(t.Context(), natscallout.Settings{
		URLs: []string{url}, SeedFile: write("service.seed", keys.ServiceSeed),
		IssuerSeedFile: write("issuer.seed", keys.IssuerSeed), XKeySeedFile: write("xkey.seed", keys.XKeySeed), Services: services,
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

// baseNotificationTopics are the topics the GitHub route published event's body on before the CI
// lane, read from the functions that decide them: none for a delivery the CI record takes, and
// GitHub's envelopes otherwise.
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

// githubLaneSubjects are the subjects of the messages the notification stream holds on GitHub's
// lane, oldest first.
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

// A webhook listener admitted through the auth callout on a three-member hub, with ENVOY_CI_LANE
// on, creates ENVOY_CI_EVENTS as the topology table declares it, so the table's check finds no
// difference. A workflow_job of each action, queued, waiting, in_progress and completed, posted
// signed to the webhook route lands once on the stream, under GitHub's delivery GUID as its message
// id, with GitHub's body byte for byte in the envelope's payload; the same delivery sent again
// leaves one message. check_run, check_suite and status are answered as before and store nothing
// on the lane. The notification stream holds what the route published there before the lane, and
// nothing of a workflow_job.
func TestTheWebhookListenerStoresEachWorkflowJobOnceOnTheCILane(t *testing.T) {
	t.Parallel()
	const machineID = "ci-lane-callout"
	hub, credential := startCalloutCILaneHub(t, machineID)
	listener := startCILaneListener(t, hub.url, machineID, false, append(credential, ciLaneListenerEnv("ENVOY_CI_LANE=on")...)...)

	differences, owed, err := reconcile.Check(testwait.Context(t), hub.conn, []topology.Store{ciEventsRow(t)}, reconcile.FixedNames)
	if err != nil || len(differences) != 0 || len(owed) != 0 {
		t.Fatalf("the table's check of %s after the listener's start finds %v and owes %v (%v), want no difference", ciLaneStreamName, differences, owed, err)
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
	// GitHub documents no status example in the recorded set, so this one carries the check run
	// example's repository and head.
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

	// With the lane on, the check run still reaches the CI record, under its commit's key.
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

// A webhook listener admitted through the auth callout on a three-member hub, with ENVOY_CI_LANE
// on, stores a workflow_run of each action, requested, in_progress and completed, posted signed to
// the webhook route, once on ENVOY_CI_EVENTS, on its repository's workflow_run subject, under
// GitHub's delivery GUID as its message id, with GitHub's body byte for byte; the same delivery sent
// again leaves one message. The notification stream holds what the GitHub lane publishes for each
// run as it does with the lane off, and the stream the listener made holds the row's byte limit.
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

// A webhook listener with ENVOY_CI_LANE on makes the CI lane's two durables, ClickHouse's
// clickhouse-ci and Dispatch's dispatch-ci, as its topology row declares them wherever the hub
// lacks them, and never changes one the hub holds: on a hub with neither the stream nor the
// durables, admitted through the auth callout, its start makes all three and logs each; on a hub
// that holds the stream alone, its start makes the durables and sends no stream create; on a hub
// that holds the stream at one copy, its start uses that stream, logs its replica difference and
// makes the durables at one copy, its stream's; and a durable the hub holds at another ack wait it
// leaves as it is, sends no consumer create or update, and logs the difference.
func TestAWebhookListenerCreatesTheCIDurablesAndNeverChangesThem(t *testing.T) {
	t.Parallel()
	t.Run("an absent stream", func(t *testing.T) {
		t.Parallel()
		const machineID = "ci-lane-durable"
		hub, credential := startCalloutCILaneHub(t, machineID)
		listener := startCILaneListener(t, hub.url, machineID, false, append(credential, ciLaneListenerEnv("ENVOY_CI_LANE=on")...)...)
		requireCIDurable(t, hub.js, clickHouseCI, 3)
		requireCIDurable(t, hub.js, dispatchCI, 3)
		output := listener.Output.String()
		for _, line := range []string{
			"made stream " + ciLaneStreamName,
			"made consumer " + clickHouseDurable + " on stream " + ciLaneStreamName,
			"made consumer " + dispatchDurable + " on stream " + ciLaneStreamName,
		} {
			if !strings.Contains(output, "github ci lane: "+line+" as its topology row declares it") {
				t.Errorf("the listener's start logged no %q:\n%s", line, output)
			}
		}
	})
	t.Run("a held stream and absent durables", func(t *testing.T) {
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
		requireCIDurable(t, hub.js, clickHouseCI, 3)
		requireCIDurable(t, hub.js, dispatchCI, 3)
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
		requireCIDurable(t, hub.js, clickHouseCI, 1)
		requireCIDurable(t, hub.js, dispatchCI, 1)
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
		var durables []string
		for _, consumer := range row.Consumers {
			config := consumer.Config
			if config.Durable == clickHouseDurable {
				config.AckWait = 30 * time.Second
			}
			if _, err := hub.js.AddConsumer(ciLaneStreamName, &config, testnats.MaxWait(t)); err != nil {
				t.Fatalf("make %s: %v", config.Durable, err)
			}
			testnats.AwaitConsumerCopies(t, hub.js, ciLaneStreamName, config.Durable, 3)
			durables = append(durables, config.Durable)
		}
		if !slices.Equal(durables, []string{clickHouseDurable, dispatchDurable}) {
			t.Fatalf("the topology table declares the durables %q on %s, want %q", durables, ciLaneStreamName, []string{clickHouseDurable, dispatchDurable})
		}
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

// A workflow_job the lane cannot store, of each action, is answered 5xx, so GitHub's redelivery can
// send it again: once ENVOY_CI_EVENTS is gone, and when the stream refuses the message.
func TestAWorkflowJobTheCILaneCannotStoreIsAnswered5xx(t *testing.T) {
	t.Parallel()
	hub := startCILaneHub(t)
	listener := startCILaneListener(t, hub.url, "ci-lane-refused", true, ciLaneListenerEnv("ENVOY_CI_LANE=on")...)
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

// A webhook listener whose ENVOY_CI_EVENTS is full drops the oldest message to store each new
// one, and answers every delivery 2xx; the same delivery sent again within the stream's 2-minute
// duplicate window leaves one message. The stream is cut to 64 KiB after the listener's start,
// as an operator could cut it: a stream held below its row's byte limit at the start would be
// raised to it.
func TestAFullCILaneDropsItsOldestMessageAndKeepsOneCopyOfADelivery(t *testing.T) {
	t.Parallel()
	hub := startCILaneHub(t)
	listener := startCILaneListener(t, hub.url, "ci-lane-full", true, ciLaneListenerEnv("ENVOY_CI_LANE=on")...)
	small := ciEventsRow(t).Config()
	small.MaxBytes = 64 << 10
	testnats.UpdateStream(t, hub.js, small)
	completed, first := recordedDelivery(t, "workflow_job-completed"), uuid.NewString()
	requireDelivered(t, listener, "workflow_job", first, completed)
	requireDelivered(t, listener, "workflow_job", first, completed)
	if held := streamMessages(t, hub.js, ciLaneStreamName); len(held) != 1 {
		t.Fatalf("one delivery sent twice left %d messages, want one", len(held))
	}
	for range 11 {
		requireDelivered(t, listener, "workflow_job", uuid.NewString(), completed)
	}
	held := streamMessages(t, hub.js, ciLaneStreamName)
	if len(held) == 0 || len(held) >= 12 {
		t.Fatalf("the full stream holds %d messages, want fewer than the 12 sent and at least one", len(held))
	}
	if held[0].Header.Get(natsgo.MsgIdHdr) == first {
		t.Errorf("the full stream still holds the first delivery")
	}
}

// A completed workflow_job whose body is past the hub's maximum payload is stored as one marker
// envelope that names the delivery and leaves the body out, and is answered 2xx.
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

// startGrantedCILaneListener starts the listener as machineID, with ENVOY_CI_LANE on, as the one
// user of a single server that holds grant, and returns it with a JetStream context of the
// server's admin. With held above 0, the server holds ENVOY_CI_EVENTS at one copy and that byte
// limit before the listener starts.
func startGrantedCILaneListener(t *testing.T, machineID string, grant natsgrant.Permissions, held int64) (*listenerProcess, natsgo.JetStreamContext) {
	t.Helper()
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	bustest.ProvisionURL(t, server.AdminURL, 1)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if held > 0 {
		config := ciEventsRow(t).Config()
		config.Replicas, config.MaxBytes = 1, held
		testnats.CreateStreamOn(t, admin, config)
	}
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), server.URL(), machineID,
		append(ciLaneListenerEnv("ENVOY_CI_LANE=on"), bus.NkeySeedEnvVar+"="+seed)...)
	return listener, js
}

// requireTheStartEnds waits for listener's start to end, failing t if the listener opens its
// webhooks under a grant that holds no call of refused, and fails t unless it exits 1. It returns
// the listener's output.
func requireTheStartEnds(t *testing.T, listener *listenerProcess, refused string) string {
	t.Helper()
	testwait.Until(t, "the listener to end its start or open its webhooks", func() (string, bool) {
		select {
		case <-listener.Exited:
			return "exited", true
		default:
		}
		output := listener.Output.String()
		if strings.Contains(output, "envoy-listener webhooks open") {
			t.Fatalf("the listener opened its webhooks under a grant that holds no call of %s:\n%s", refused, output)
		}
		return lastOutputLine(output), false
	})
	output := listener.Output.String()
	if code := listener.Cmd.ProcessState.ExitCode(); code != 1 {
		t.Errorf("the listener exited %d, want 1:\n%s", code, output)
	}
	return output
}

// A webhook listener started with ENVOY_CI_LANE on under the plain listener grant, which holds no
// call of ENVOY_CI_EVENTS, ends its start naming the refused call and serves no webhook.
func TestAWebhookListenerUnderTheListenerGrantEndsItsStartNamingTheRefusal(t *testing.T) {
	t.Parallel()
	const machineID = "ci-lane-listener-grant"
	listener, _ := startGrantedCILaneListener(t, machineID, natsgrant.Listener(machineID), 0)
	output := requireTheStartEnds(t, listener, ciLaneStreamName)
	if !strings.Contains(output, "$JS.API.STREAM.INFO."+ciLaneStreamName) {
		t.Errorf("the listener's refusal names no $JS.API.STREAM.INFO.%s:\n%s", ciLaneStreamName, output)
	}
}

// A webhook listener whose hub already holds ENVOY_CI_EVENTS at another duplicate window than the
// row's starts, logs the difference, and leaves the stream as it was: it sends no update. Only a
// byte limit below the row's is raised (TestAListenerRaisesAHeldCIStreamsByteLimitToItsRow).
func TestAListenerUsesADifferingCIStreamAsItIsAndLogsTheDifference(t *testing.T) {
	t.Parallel()
	hub := startCILaneHub(t)
	differing := ciEventsRow(t).Config()
	differing.Duplicates = 3 * time.Minute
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
	if info.Config.Duplicates != 3*time.Minute || info.Config.MaxBytes != ciLaneMaxBytes {
		t.Errorf("%s holds a duplicate window of %s and a byte limit of %d after the listener's start, want the 3m0s and the %d it held", ciLaneStreamName, info.Config.Duplicates, info.Config.MaxBytes, int64(ciLaneMaxBytes))
	}
	if err := hub.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	if msg, err := updates.NextMsg(0); err == nil {
		t.Errorf("the listener sent an update of %s: %s", ciLaneStreamName, msg.Data)
	}
	if output := listener.Output.String(); !strings.Contains(output, "stream "+ciLaneStreamName+": duplicate_window is 3m0s, declared 2m0s; the listener uses it as the hub holds it") {
		t.Errorf("the listener logged no difference of %s's duplicate_window:\n%s", ciLaneStreamName, output)
	}
}

// A listener with ENVOY_CI_LANE unset on a single-server hub publishes what it published before
// the lane: the notification stream holds each delivery's base messages, a workflow_run's among
// them, nothing of a workflow_job or a workflow_run reaches the CI lane's subjects, and it sends no
// JetStream request about ENVOY_CI_EVENTS or its durables, so the stream stays absent.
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
