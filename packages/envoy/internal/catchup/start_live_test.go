//go:build natslive

package catchup_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The service creates no store. Started on a cluster that holds none, it stays starting and names
// a store that does not exist, the queue's durable among them, until each of them does; meanwhile
// /healthz answers 200 and /readyz 503, each with the one health body. Once the last store exists
// it serves its endpoints, and both answer 200.
func TestTheServiceStaysStartingUntilEachStoreExists(t *testing.T) {
	cluster := testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	service := catchuptest.New(t, cluster)
	started := make(chan error, 1)
	go func() { started <- service.Start(testnats.Context(t)) }()

	missing := catchuptest.Stores()
	for len(missing) > 0 {
		health := testwait.Until(t, "the starting service to name a store that does not exist", func() (listenerwire.Health, bool) {
			health := service.Health()
			return health, health.Status == listenerwire.HealthStarting && namedStore(health.Error, missing) >= 0
		})
		requireHealthAnswers(t, service, health, http.StatusOK, http.StatusServiceUnavailable)
		i := namedStore(health.Error, missing)
		store := missing[i]
		missing = append(missing[:i], missing[i+1:]...)
		if len(store.Consumers) == 0 {
			catchuptest.Create(t, cluster, store)
			continue
		}
		durables := store.Consumers
		store.Consumers = nil
		catchuptest.Create(t, cluster, store)
		for _, durable := range durables {
			health := testwait.Until(t, "the starting service to name the durable "+durable.Config.Durable, func() (listenerwire.Health, bool) {
				health := service.Health()
				return health, health.Status == listenerwire.HealthStarting && strings.Contains(health.Error, "durable "+durable.Config.Durable)
			})
			requireHealthAnswers(t, service, health, http.StatusOK, http.StatusServiceUnavailable)
			admin, err := cluster.Connect(t, 0, cluster.Operator).JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open the operator's JetStream: %v", err)
			}
			config := durable.Config
			if _, err := admin.AddConsumer(store.Name(), &config, natsgo.Context(testnats.Context(t))); err != nil {
				t.Fatalf("make the durable %s: %v", config.Durable, err)
			}
		}
	}
	if err := testwait.Receive(t, "the service's start once each store exists", started); err != nil {
		t.Fatalf("the service did not start once each store existed: %v", err)
	}
	health := service.Health()
	if health.Status != listenerwire.HealthHealthy {
		t.Fatalf("the started service reports %+v, want healthy", health)
	}
	requireHealthAnswers(t, service, health, http.StatusOK, http.StatusOK)
}

// The service refuses to start under a queue durable whose AckWait is longer than 10 seconds,
// naming the durable and its AckWait, and is then unhealthy: /healthz and /readyz each answer 503.
// Every other test starts it under the declared durable, whose AckWait is the 10 seconds at the
// bound.
func TestStartRefusesADurableWhoseAckWaitIsLongerThan10Seconds(t *testing.T) {
	cluster := testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	for _, store := range catchuptest.Stores() {
		if store.Name() == topology.CatchupRequestsStream {
			store.Consumers[0].Config.AckWait = 10*time.Second + time.Millisecond
		}
		catchuptest.Create(t, cluster, store)
	}
	service := catchuptest.New(t, cluster)
	err := service.Start(testnats.Context(t))
	if err == nil || !strings.Contains(err.Error(), topology.CatchupRequestsDurable) || !strings.Contains(err.Error(), "AckWait 10.001s") {
		t.Fatalf("the start under a durable whose AckWait is 10.001s returned %v, want a refusal naming the durable %s and its AckWait", err, topology.CatchupRequestsDurable)
	}
	health := service.Health()
	if health.Status != listenerwire.HealthUnhealthy || health.Error != err.Error() {
		t.Fatalf("the refused service reports %+v, want unhealthy with its refusal", health)
	}
	requireHealthAnswers(t, service, health, http.StatusServiceUnavailable, http.StatusServiceUnavailable)
}

// The service refuses to start on a sender-budget store that allows no per-message TTL, naming the
// store: every write of a sender's budget record carries one (Nats-TTL), which such a stream
// refuses, so no reservation could be counted. It is then unhealthy: /healthz and /readyz each
// answer 503. Every other test starts it on the declared store, which allows them.
func TestStartRefusesASenderBudgetStoreWithoutMessageTTLs(t *testing.T) {
	cluster := testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	for _, store := range catchuptest.Stores() {
		if store.Name() == "KV_"+topology.SenderBudgetBucket {
			store.Stream.AllowMsgTTL = false
		}
		catchuptest.Create(t, cluster, store)
	}
	service := catchuptest.New(t, cluster)
	err := service.Start(testnats.Context(t))
	if err == nil || !strings.Contains(err.Error(), topology.SenderBudgetBucket) || !strings.Contains(err.Error(), "per-message TTL") {
		t.Fatalf("the start on a sender-budget store that allows no per-message TTL returned %v, want a refusal naming the store %s and its per-message TTLs", err, topology.SenderBudgetBucket)
	}
	health := service.Health()
	if health.Status != listenerwire.HealthUnhealthy || health.Error != err.Error() {
		t.Fatalf("the refused service reports %+v, want unhealthy with its refusal", health)
	}
	requireHealthAnswers(t, service, health, http.StatusServiceUnavailable, http.StatusServiceUnavailable)
}

// ENVOY_CATCHUP_PAGE_BYTES is at least the stored-read page budget of one source at the deployed
// source limit, ENVOY_NOTIFICATIONS's max_msg_size: one byte below it refuses the start naming the
// setting, and the budget itself starts.
func TestStartRefusesAPageBoundBelowOneSourceAtTheDeployedLimit(t *testing.T) {
	const sourceLimit = 65536
	budget, err := native.StoredReadPageBudgetBytes(sourceLimit)
	if err != nil {
		t.Fatalf("the page budget of the source limit %d: %v", sourceLimit, err)
	}
	cluster := testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	for _, store := range catchuptest.Stores() {
		if store.Name() == bus.Stream {
			store.Stream.MaxMsgSize = sourceLimit
		}
		catchuptest.Create(t, cluster, store)
	}
	below := catchuptest.New(t, cluster, catchup.PageBytesSetting+"="+strconv.FormatInt(budget-1, 10))
	if err := below.Start(testnats.Context(t)); err == nil || !strings.Contains(err.Error(), catchup.PageBytesSetting) {
		t.Fatalf("the start with a page bound one byte below the budget %d returned %v, want a refusal naming %s", budget, err, catchup.PageBytesSetting)
	}
	if err := catchuptest.New(t, cluster, catchup.PageBytesSetting+"="+strconv.FormatInt(budget, 10)).Start(testnats.Context(t)); err != nil {
		t.Fatalf("the start with a page bound of the budget %d: %v", budget, err)
	}
}

// namedStore is the index of the store of stores whose name error names, as the service names a
// store it waits for, or -1 when it names none.
func namedStore(error string, stores []topology.Store) int {
	for i, store := range stores {
		if strings.Contains(error, " "+strings.TrimPrefix(store.Name(), "KV_")+",") {
			return i
		}
	}
	return -1
}

// requireHealthAnswers fails the test unless service's /healthz answers healthz and its /readyz
// answers readyz, each with a body that decodes as listenerwire.Health and no other type and holds
// want.
func requireHealthAnswers(t *testing.T, service *catchup.Service, want listenerwire.Health, healthz, readyz int) {
	t.Helper()
	handler := service.Handler()
	for _, route := range []struct {
		path   string
		status int
	}{{"/healthz", healthz}, {"/readyz", readyz}} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, route.path, nil))
		decoder := json.NewDecoder(bytes.NewReader(recorder.Body.Bytes()))
		decoder.DisallowUnknownFields()
		var got listenerwire.Health
		if err := decoder.Decode(&got); err != nil {
			t.Fatalf("%s answered %q, which does not decode as listenerwire.Health: %v", route.path, recorder.Body.Bytes(), err)
		}
		if recorder.Code != route.status || got.Status != want.Status || got.Error != want.Error {
			t.Errorf("%s answered %d %+v, want %d %+v", route.path, recorder.Code, got, route.status, want)
		}
	}
}
