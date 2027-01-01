package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/monitoring/v3"
	"google.golang.org/api/option"
	"google.golang.org/api/pubsub/v1"

	"github.com/sjawhar/envoy/internal/intake/backlog"
	intakedelivery "github.com/sjawhar/envoy/internal/intake/delivery"
)

const receiverEntry = `{"logName":"projects/example-one/logs/run.googleapis.com%2Fstdout","insertId":"log-id","timestamp":"2026-01-01T04:40:01Z","receiveTimestamp":"2026-01-01T04:40:32Z","resource":{"type":"cloud_run_revision","labels":{"project_id":"example-one","service_name":"receiver-example"}},"jsonPayload":{"msg":"intake backlog count","operation":"not_stored","lane":"other","producer":"receiver"}}`

func TestCountLogUsesThePhysicalTimestampAndIdentity(t *testing.T) {
	got, err := (countPodScope{}).readCount([]byte(receiverEntry), "example-one")
	if err != nil {
		t.Fatal(err)
	}
	if time.Unix(0, got.At).UTC().Format(time.RFC3339) != "2026-01-01T04:40:01Z" || got.Op != notStored || got.Lane != other {
		t.Fatalf("parsed count = %+v", got)
	}
	repeat, err := (countPodScope{}).readCount([]byte(strings.Replace(receiverEntry, "04:40:32Z", "04:40:35Z", 1)), "example-one")
	if err != nil || repeat.ID != got.ID {
		t.Fatalf("redelivery changed the physical log identity: %+v, %v", repeat, err)
	}
}

func TestRejectCountPayloadOutsideScopeOrSchema(t *testing.T) {
	for _, bad := range []struct{ name, from, to string }{
		{"wrong project", `"project_id":"example-one"`, `"project_id":"example-else"`},
		{"foreign log", `%2Fstdout`, `%2Fstderr`},
		{"foreign resource", `"cloud_run_revision"`, `"k8s_container"`},
		{"bad operation", `"not_stored"`, `"acknowledged"`},
		{"extra count field", `"lane":"other"`, `"lane":"other","count":-99`},
		{"disguised duplicate", `"lane":"other"`, `"lane":"other","lan\u0065":"ci"`},
		{"producer timestamp override", `"lane":"other"`, `"lane":"other","time":"2026-01-01T04:40:32Z"`},
		{"missing identity", `"log-id"`, `""`},
	} {
		t.Run(bad.name, func(t *testing.T) {
			if _, err := (countPodScope{}).readCount([]byte(strings.Replace(receiverEntry, bad.from, bad.to, 1)), "example-one"); err == nil {
				t.Fatal("accepted invalid count record")
			}
		})
	}
}

func TestRigCountTransportRequiresExactPodScope(t *testing.T) {
	const receiver = `{"logName":"projects/example-one/logs/stdout","insertId":"rig-count","timestamp":"2026-01-01T04:40:01Z","resource":{"type":"k8s_container","labels":{"project_id":"example-one","cluster_name":"trial-cluster","location":"us-west1","namespace_name":"trial-space","container_name":"trial-receiver"}},"jsonPayload":{"msg":"intake backlog count","operation":"store_started","lane":"ci","producer":"receiver"}}`
	env := map[string]string{
		"ENVOY_INTAKE_BACKLOG_PROJECT":              "example-one",
		"ENVOY_INTAKE_BACKLOG_SUBSCRIPTION":         "projects/example-one/subscriptions/raw-counts",
		"ENVOY_INTAKE_BACKLOG_REGION":               "us-west1",
		"ENVOY_INTAKE_BACKLOG_RELAY_TOPIC":          "projects/example-one/topics/batch-counts",
		"ENVOY_INTAKE_BACKLOG_KUBERNETES_CLUSTER":   "trial-cluster",
		"ENVOY_INTAKE_BACKLOG_KUBERNETES_LOCATION":  "us-west1",
		"ENVOY_INTAKE_BACKLOG_KUBERNETES_NAMESPACE": "trial-space",
		"ENVOY_INTAKE_BACKLOG_RECEIVER_CONTAINER":   "trial-receiver",
		"ENVOY_INTAKE_BACKLOG_LISTENER_CONTAINER":   "trial-listener",
	}
	for key := range env {
		if strings.Contains(key, "KUBERNETES_") || strings.HasSuffix(key, "_CONTAINER") {
			_, err := readConfig(func(name string) string {
				if name == key {
					return ""
				}
				return env[name]
			}, true)
			if err == nil {
				t.Errorf("accepted partial scope without %s", key)
			}
		}
	}
	cfg, err := readConfig(func(key string) string { return env[key] }, true)
	if err != nil {
		t.Fatal(err)
	}
	source := countSubscription{project: cfg.project, name: cfg.subscription, pods: cfg.pods}
	listener := strings.NewReplacer("trial-receiver", "trial-listener", "store_started", "acknowledged", `"producer":"receiver"`, `"producer":"listener"`).Replace(receiver)
	for _, bad := range []string{
		strings.Replace(receiver, "trial-cluster", "other-cluster", 1),
		strings.Replace(receiver, "us-west1", "us-east1", 1),
		strings.Replace(receiver, "trial-space", "production", 1),
		strings.Replace(receiver, "trial-receiver", "trial-listener", 1),
		strings.Replace(receiver, "/stdout", "/stderr", 1),
		strings.Replace(receiver, "store_started", "acknowledged", 1),
		strings.Replace(listener, "trial-space", "production", 1),
		strings.Replace(listener, "trial-listener", "sidecar", 1),
		strings.Replace(listener, "acknowledged", "not_stored", 1),
		receiverEntry,
	} {
		var d delivery
		if err := source.readDelivery(&d, []byte(bad), false); err != nil || d.event != nil {
			t.Fatalf("accepted wrong count transport %s: %+v, %v", bad, d.event, err)
		}
	}
	for _, good := range []struct {
		row string
		op  operation
	}{{receiver, storeStarted}, {strings.Replace(receiver, "store_started", "not_stored", 1), notStored}, {listener, acknowledged}} {
		var d delivery
		if err := source.readDelivery(&d, []byte(good.row), false); err != nil || d.event == nil || d.event.Op != good.op {
			t.Fatalf("count from %s = %+v, %v", good.row, d.event, err)
		}
		if err := source.readDelivery(&delivery{}, []byte(good.row), true); err == nil {
			t.Fatal("the batched transport accepted a raw Kubernetes count")
		}
	}
	if _, err := (countPodScope{}).readCount([]byte(receiver), "example-one"); err == nil {
		t.Fatal("Cloud Run mode accepted a Kubernetes receiver count")
	}
}

func TestKubernetesCountsPreserveOperationTimeAndPhysicalIdentity(t *testing.T) {
	const operationTime = "2026-01-01T04:39:59.980430109Z"
	const physicalTime = "2026-01-01T04:40:00.980631139Z"
	const format = `{"logName":"projects/example-one/logs/stdout","insertId":"count-id","timestamp":%q,"resource":{"type":"k8s_container","labels":{"project_id":"example-one","cluster_name":"trial-cluster","location":"us-west1","namespace_name":"trial-space","container_name":%q}},"jsonPayload":{"msg":"intake backlog count","operation":%q,"lane":"ci","producer":%q,"time":%q}}`
	rig := countPodScope{cluster: "trial-cluster", location: "us-west1", namespace: "trial-space", receiver: "trial-receiver", listener: "trial-listener"}
	for _, row := range []struct {
		scope                          countPodScope
		container, producer, operation string
	}{
		{countPodScope{}, "trial-listener", "listener", "acknowledged"},
		{rig, "trial-listener", "listener", "acknowledged"},
		{rig, "trial-receiver", "receiver", "not_stored"},
	} {
		t.Run(row.operation, func(t *testing.T) {
			read := func(logTime, eventTime string) countEvent {
				t.Helper()
				wire := fmt.Sprintf(format, logTime, row.container, row.operation, row.producer, eventTime)
				event, err := row.scope.readCount([]byte(wire), "example-one")
				if err != nil {
					t.Fatal(err)
				}
				return event
			}
			got := read(physicalTime, operationTime)
			if eventTime := time.Unix(0, got.At).UTC().Format(time.RFC3339Nano); eventTime != operationTime {
				t.Fatalf("operation time = %s, want %s", eventTime, operationTime)
			}
			if repeat := read(physicalTime, "2026-01-01T04:39:59Z"); repeat.ID != got.ID {
				t.Fatal("the operation clock changed the physical log identity")
			}
			if next := read("2026-01-01T04:40:01Z", operationTime); next.ID == got.ID {
				t.Fatal("two physical log timestamps produced the same identity")
			}
		})
	}
}

func TestDirectResendUsesTheCountOnlyLogEntryEnvelope(t *testing.T) {
	const resend = `{"logName":"projects/example-one/logs/intake-backlog-resend","insertId":"resend-log-id","timestamp":"2026-01-01T04:40:02Z","resource":{"type":"global","labels":{"project_id":"example-one"}},"jsonPayload":{"msg":"intake backlog count","operation":"store_started","lane":"ci","producer":"resend"}}`
	got, err := (countPodScope{}).readCount([]byte(resend), "example-one")
	if err != nil || got.Lane != ci || got.Op != storeStarted {
		t.Fatalf("resend count = %+v, %v", got, err)
	}
}

func TestPubSubDuplicateLogCountsOnceAndBothDeliveriesAckAfterCheckpoint(t *testing.T) {
	const subscription = "projects/example-one/subscriptions/count-batches"
	store := &memoryCheckpoint{generation: 7}
	var payload bytes.Buffer
	report := backlog.ForQueues(&payload, backlog.Receiver, "pubsub://ci-queue", "pubsub://other-queue")
	if err := report.Record(backlog.StoreStarted, intakedelivery.LaneOther, epoch.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	entry, err := jsonObject([]byte(receiverEntry))
	if err != nil {
		t.Fatal(err)
	}
	entry["jsonPayload"] = json.RawMessage(payload.Bytes())
	logBytes, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	event, err := (countPodScope{}).readCount(logBytes, "example-one")
	if err != nil {
		t.Fatalf("decode the receiver's actual count record: %v", err)
	}
	raw := delivery{event: &event, published: epoch.Add(3 * time.Second)}
	batchBytes, err := json.Marshal(relayEnvelopeFor([]delivery{raw}, epoch.Add(5*time.Second)))
	if err != nil {
		t.Fatal(err)
	}
	batchData := base64.StdEncoding.EncodeToString(batchBytes)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			t.Errorf("unexpected Pub/Sub method %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/v1/" + subscription + ":pull":
			_, _ = fmt.Fprintf(w, `{"receivedMessages":[{"ackId":"delivery-a","message":{"messageId":"transport-a","data":%q,"publishTime":"2026-01-01T04:40:05Z"}},{"ackId":"delivery-b","message":{"messageId":"transport-b","data":%q,"publishTime":"2026-01-01T04:40:06Z"}}]}`, batchData, batchData)
		case "/v1/" + subscription + ":acknowledge":
			var request pubsub.AcknowledgeRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !slices.Equal(request.AckIds, []string{"delivery-a", "delivery-b"}) {
				t.Errorf("acknowledgment request = %+v, %v", request, err)
			}
			store.mu.Lock()
			generation, body := store.generation, slices.Clone(store.body)
			store.mu.Unlock()
			state, err := decodeCheckpoint(body, epoch)
			count := state.Lanes[other].estimate(epoch.Add(10*time.Second).UnixNano(), 20).count
			if err != nil || generation != 8 || count != 1 {
				t.Errorf("acknowledgment saw durable count %d, generation %d, error %v", count, generation, err)
			}
			_, _ = io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected Pub/Sub path %s", r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer server.Close()
	client, err := pubsub.NewService(t.Context(), option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	source := countSubscription{service: client, project: "example-one", name: subscription}
	batch, err := source.pullBatches(t.Context())
	if err != nil || len(batch) != 2 {
		t.Fatalf("pulled %d count records, error %v", len(batch), err)
	}
	var reported []reading
	worker := evaluator{
		store: store, generation: 7, state: newCheckpoint(epoch), ack: source.ack,
		emit: func(r reading) error {
			reported = append(reported, r)
			return nil
		},
	}
	if err := worker.commit(t.Context(), epoch.Add(10*time.Second), batch, nil); err != nil {
		t.Fatal(err)
	}
	if len(reported) != 2 || reported[1].Lane != "other" || reported[1].Count != 1 {
		t.Fatalf("readings after duplicate count = %+v", reported)
	}
}

func TestMonitoringSelectsExactResourceAndReadsAllPages(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		q := r.URL.Query()
		if r.URL.Path != "/v3/projects/example-one/timeSeries" || q.Get("view") != "FULL" ||
			q.Get("filter") != `metric.type = "pubsub.googleapis.com/topic/message_sizes" AND resource.type = "pubsub_topic" AND resource.labels.project_id = "example-one" AND resource.labels.topic_id = "test-ci-topic"` ||
			q.Get("interval.startTime") != "2026-01-01T04:40:00Z" || q.Get("interval.endTime") != "2026-01-01T04:42:00Z" {
			t.Errorf("unexpected Monitoring request %s", r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if q.Get("pageToken") == "" {
			_, _ = io.WriteString(w, `{"nextPageToken":"page-2","timeSeries":[{"metric":{"type":"pubsub.googleapis.com/topic/message_sizes"},"resource":{"type":"pubsub_topic","labels":{"project_id":"example-one","topic_id":"test-ci-topic"}},"points":[{"interval":{"startTime":"2026-01-01T04:40:00.001Z","endTime":"2026-01-01T04:41:00Z"},"value":{"distributionValue":{"count":"1005"}}}]}]}`)
			return
		}
		if q.Get("pageToken") != "page-2" {
			t.Errorf("unexpected page token %q", q.Get("pageToken"))
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"timeSeries":[{"metric":{"type":"pubsub.googleapis.com/topic/message_sizes"},"resource":{"type":"pubsub_topic","labels":{"project_id":"example-one","topic_id":"test-ci-topic"}},"points":[{"interval":{"startTime":"2026-01-01T04:41:00.001Z","endTime":"2026-01-01T04:42:00Z"},"value":{"distributionValue":{"count":"1"}}}]}]}`)
	}))
	defer server.Close()
	client, err := monitoring.NewService(t.Context(), option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	m := monitorReader{service: client, project: "example-one"}
	points, err := m.series(t.Context(), "pubsub.googleapis.com/topic/message_sizes", "topic", "test-ci-topic", epoch, epoch.Add(2*time.Minute))
	if err != nil || requests.Load() != 2 || len(points) != 2 || points[epoch.Add(time.Minute)] != 1005 || points[epoch.Add(2*time.Minute)] != 1 {
		t.Fatalf("native publish samples = %v, %v after %d requests", points, err, requests.Load())
	}
}

func TestGCSCheckpointRestartsAndUsesGenerationPrecondition(t *testing.T) {
	var generation atomic.Int64
	generation.Store(7)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/storage/v1/b/test-bucket/o/checkpoint.json":
			if r.URL.Query().Get("alt") == "media" {
				if r.URL.Query().Get("generation") != "7" {
					t.Error("checkpoint body read did not select the metadata generation")
				}
				w.Header().Set("X-Goog-Generation", "7")
				_, _ = io.WriteString(w, `{"version":1}`)
				return
			}
			_, _ = io.WriteString(w, `{"bucket":"test-bucket","name":"checkpoint.json","generation":"7","timeCreated":"2026-01-01T04:40:00Z"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/upload/storage/v1/b/test-bucket/o":
			if r.URL.Query().Get("ifGenerationMatch") != "7" {
				t.Errorf("upload lacked the loaded generation: %s", r.URL)
			}
			if !generation.CompareAndSwap(7, 8) {
				w.WriteHeader(http.StatusPreconditionFailed)
				_, _ = io.WriteString(w, `{"error":{"code":412,"message":"conditionNotMet"}}`)
				return
			}
			mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || mediaType != "multipart/related" {
				t.Errorf("expected multipart upload, got %q: %v", mediaType, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			parts := multipart.NewReader(r.Body, params["boundary"])
			if _, err := parts.NextPart(); err != nil {
				t.Errorf("read upload metadata: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			data, err := parts.NextPart()
			if err != nil {
				t.Errorf("read upload body: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			hash := crc32.New(crc32.MakeTable(crc32.Castagnoli))
			if _, err := io.Copy(hash, data); err != nil {
				t.Errorf("compute uploaded checksum: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			checksum := base64.StdEncoding.EncodeToString(binary.BigEndian.AppendUint32(nil, hash.Sum32()))
			_, _ = fmt.Fprintf(w, `{"bucket":"test-bucket","name":"checkpoint.json","generation":"8","crc32c":%q}`, checksum)
		default:
			t.Errorf("unexpected Cloud Storage call %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	client, err := storage.NewClient(t.Context(), storage.WithJSONReads(), option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	store := checkpointObject{client.Bucket("test-bucket").Object("checkpoint.json")}
	state, readGen, err := store.load(t.Context())
	if err != nil || readGen != 7 || state.Seed != epoch.UnixNano() {
		t.Fatalf("loaded checkpoint = %+v, generation %d, error %v", state, readGen, err)
	}
	body, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if nextGen, err := store.replace(t.Context(), readGen, body); err != nil || nextGen != 8 {
		t.Fatalf("conditional write = %d, %v", nextGen, err)
	}
	if _, err := store.replace(t.Context(), readGen, body); !errors.Is(err, errConflict) {
		t.Fatalf("second write at generation 7 = %v, want conflict", err)
	}
}

func TestCorruptCheckpointCannotBecomeAnInitializer(t *testing.T) {
	for _, body := range []string{"", `{"version":1,"lanes":null}`, `{"version":2}`, `{"version":1,"version":1}`} {
		if _, err := decodeCheckpoint([]byte(body), epoch); err == nil {
			t.Errorf("invalid object %q accepted as an empty checkpoint", body)
		}
	}
}

func TestCheckpointMissingOpenStateIsCorrupt(t *testing.T) {
	state := newCheckpoint(epoch)
	state.Lanes[other].Open = true
	body, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	bad := strings.Replace(string(body), `,"open":true`, "", 1)
	if bad == string(body) {
		t.Fatal("fixture did not remove the open state")
	}
	if _, err := decodeCheckpoint([]byte(bad), epoch); err == nil {
		t.Fatal("loaded a checkpoint that lost its open state")
	}
}

func TestCheckpointRejectsObsoleteAcknowledgmentTotals(t *testing.T) {
	state := newCheckpoint(epoch)
	for l := range laneCount {
		state.Lanes[l] = laneState{BaseAt: state.Seed, NativeAt: state.Seed}
	}
	body, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeCheckpoint(body, epoch); err != nil {
		t.Fatalf("control checkpoint failed to load: %v", err)
	}

	for _, totals := range []string{
		`{"log_at_base":null,"native":null}`,
		`{"log_at_base":9223372036854775807,"native":9223372036854775807}`,
	} {
		bad := strings.Replace(string(body), `,"open":false`, `,"open":false,"acknowledgments":`+totals, 1)
		if _, err := decodeCheckpoint([]byte(bad), epoch); err == nil {
			t.Errorf("obsolete acknowledgment totals loaded: %s", totals)
		}
	}
}

func TestHealthAndReadinessFollowDurableCountTransport(t *testing.T) {
	var status serviceHealth
	handler := status.handler()
	assertStatus := func(path string, want int) {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != want {
			t.Fatalf("GET %s returned %d, want %d", path, response.Code, want)
		}
	}
	assertStatus("/healthz", http.StatusOK)
	assertStatus("/readyz", http.StatusServiceUnavailable)
	status.last.Store(time.Now().UnixNano())
	assertStatus("/readyz", http.StatusOK)
	status.last.Store(time.Now().Add(-time.Minute).UnixNano())
	assertStatus("/readyz", http.StatusServiceUnavailable)
}

func TestLoadMissingCheckpointDoesNotCreateOne(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("made %s request for a missing checkpoint", r.Method)
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintln(w, `{"error":{"code":404,"message":"notFound"}}`)
	}))
	defer server.Close()
	client, err := storage.NewClient(context.Background(), storage.WithJSONReads(), option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	store := checkpointObject{client.Bucket("test-bucket").Object("checkpoint.json")}
	if _, _, err := store.load(t.Context()); err == nil {
		t.Fatal("missing checkpoint accepted")
	}
}

func TestEvaluatorRequiresBatchedCountTransport(t *testing.T) {
	env := map[string]string{
		"ENVOY_INTAKE_BACKLOG_PROJECT":            "example-one",
		"ENVOY_INTAKE_BACKLOG_SUBSCRIPTION":       "projects/example-one/subscriptions/count-batches",
		"ENVOY_INTAKE_BACKLOG_REGION":             "us-west1",
		"ENVOY_INTAKE_BACKLOG_BUCKET":             "test-checkpoints",
		"ENVOY_INTAKE_BACKLOG_OBJECT":             "checkpoint.json",
		"ENVOY_INTAKE_BACKLOG_CI_TOPIC":           "ci-work",
		"ENVOY_INTAKE_BACKLOG_CI_SUBSCRIPTION":    "ci-deliveries",
		"ENVOY_INTAKE_BACKLOG_OTHER_TOPIC":        "other-work",
		"ENVOY_INTAKE_BACKLOG_OTHER_SUBSCRIPTION": "other-deliveries",
	}
	for _, mode := range []string{"", "0"} {
		env["ENVOY_INTAKE_BACKLOG_BATCHED"] = mode
		if _, err := readConfig(func(k string) string { return env[k] }, false); err == nil || !strings.Contains(err.Error(), "BATCHED") {
			t.Errorf("evaluator with BATCHED=%q must refuse its transport setting, got %v", mode, err)
		}
	}
	env["ENVOY_INTAKE_BACKLOG_BATCHED"] = "1"
	if _, err := readConfig(func(k string) string { return env[k] }, false); err != nil {
		t.Fatalf("evaluator refused its batch subscription settings: %v", err)
	}
	delete(env, "ENVOY_INTAKE_BACKLOG_BATCHED")
	env["ENVOY_INTAKE_BACKLOG_SUBSCRIPTION"] = "projects/example-one/subscriptions/raw-counts"
	env["ENVOY_INTAKE_BACKLOG_RELAY_TOPIC"] = "projects/example-one/topics/count-batches"
	if _, err := readConfig(func(k string) string { return env[k] }, true); err != nil {
		t.Fatalf("relay refused its raw subscription settings: %v", err)
	}
}

func TestEvaluatorOverlapsPullsAndCancelsThemOnShutdown(t *testing.T) {
	const subscription = "projects/example-one/subscriptions/count-only"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	var concurrent [2]<-chan struct{}
	entered := make(chan (<-chan struct{}), len(concurrent))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/" + subscription + ":pull":
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				if ctx.Err() == nil {
					t.Errorf("read Pull request: %v", err)
				}
				return
			}
			done := make(chan struct{})
			defer close(done)
			select {
			case entered <- done:
			default:
			}
			<-r.Context().Done()
		case "/v3/projects/example-one/timeSeries":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	defer cancel()
	counts, err := pubsub.NewService(ctx, option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	metrics, err := monitoring.NewService(ctx, option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	worker := evaluator{state: newCheckpoint(epoch), logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	stopped := make(chan error, 1)
	go func() {
		stopped <- worker.run(ctx, countSubscription{service: counts, project: "example-one", name: subscription},
			monitorReader{service: metrics, project: "example-one"}, &serviceHealth{})
	}()
	for i := range concurrent {
		select {
		case concurrent[i] = <-entered:
		case <-ctx.Done():
			t.Fatalf("Pull %d did not start while earlier responses were held", i+1)
		}
	}
	cancel()
	timeout := time.NewTimer(time.Second)
	defer timeout.Stop()
	select {
	case err := <-stopped:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("evaluator returned %v on cancellation", err)
		}
	case <-timeout.C:
		t.Fatal("evaluator did not stop on cancellation")
	}
	for i, done := range concurrent {
		select {
		case <-done:
		case <-timeout.C:
			t.Fatalf("Pull %d was still in flight after cancellation", i+1)
		}
	}
}
