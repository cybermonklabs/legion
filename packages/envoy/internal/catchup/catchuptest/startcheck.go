//go:build unix

package catchuptest

import (
	"context"
	"embed"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/catchup"
	fanoutready "github.com/sjawhar/envoy/internal/fanout/readiness"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

// StepOn is a catchup.DispatchStep that reads Dispatch's native removal step on at every read: the
// start check's fixture for a test whose subject is not the start check.
type StepOn struct{}

func (StepOn) StepOn(context.Context) (bool, string) { return true, "" }

// Owned is a catchup.PartitionOwnership that reads fan-out's partitions owned at every read, as
// StepOn reads the step.
type Owned struct{}

func (Owned) Owned(context.Context) (bool, string) { return true, "" }

// DispatchState names one of Dispatch's /healthz bodies (DispatchHealthz).
type DispatchState string

// The states of Dispatch's /healthz bodies, each in the form Dispatch's handler writes
// api.NativeRemovalState under native_removal.
const (
	// DispatchStepOnState reports the turn-on record present and the step on.
	DispatchStepOnState DispatchState = "step-on"
	// DispatchTurnOnPendingState reports the step off with turn-on pending, naming the facts that do
	// not hold.
	DispatchTurnOnPendingState DispatchState = "turn-on-pending"
	// DispatchStepOffState reports the setting off and the step off, with nothing pending.
	DispatchStepOffState DispatchState = "step-off"
	// DispatchNoNativeRemovalState is a body with no native_removal member, as a Dispatch build
	// without the step writes.
	DispatchNoNativeRemovalState DispatchState = "no-native-removal"
)

//go:embed testdata/dispatch-healthz/*.json
var dispatchHealthz embed.FS

// DispatchHealthz is Dispatch's /healthz body in state.
func DispatchHealthz(t testing.TB, state DispatchState) []byte {
	t.Helper()
	body, err := dispatchHealthz.ReadFile(path.Join("testdata", "dispatch-healthz", string(state)+".json"))
	if err != nil {
		t.Fatalf("read Dispatch's /healthz body %s: %v", state, err)
	}
	return body
}

// DispatchStepOn is a fake Dispatch whose every answer is 200 with the /healthz body that reports
// the step on (DispatchStepOnState), until the test ends.
func DispatchStepOn(t testing.TB) *httptest.Server {
	t.Helper()
	body := DispatchHealthz(t, DispatchStepOnState)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	return server
}

// FanoutReadiness is fan-out's readiness body of one partition whose owner is active, which a fresh
// entry holds for fanoutready.Read to answer owned.
func FanoutReadiness() listenerwire.Health {
	return listenerwire.Health{
		OwnerPhases: []listenerwire.FanoutOwnerPhase{{Slot: "0", Phase: listenerwire.FanoutReadinessActive}},
		Partitions:  1,
		Service:     listenerwire.FanoutReadinessService,
		Status:      listenerwire.HealthHealthy,
	}
}

// FanoutOwned stores FanoutReadiness as fan-out's readiness entry on cluster, as the test's writer,
// whose bucket CreateStores made: an entry the store's clock stamps now, which a replica whose clock
// is within fanoutready.Freshness of it reads as fan-out owning its partitions.
func FanoutOwned(t testing.TB, cluster *testnats.CatchupCluster) {
	t.Helper()
	PutFanoutReadiness(t, cluster, FanoutReadiness())
}

// PutFanoutReadiness stores body as fan-out's readiness entry on cluster, as the test's writer.
func PutFanoutReadiness(t testing.TB, cluster *testnats.CatchupCluster, body listenerwire.Health) {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode fan-out's readiness body: %v", err)
	}
	writer := cluster.Connect(t, 0, cluster.Writer)
	js, err := jetstream.New(writer, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the writer's JetStream: %v", err)
	}
	if _, err := js.Publish(testnats.Context(t), "$KV."+fanoutready.Bucket+"."+fanoutready.Key, data); err != nil {
		t.Fatalf("store fan-out's readiness entry: %v", err)
	}
	legacy, err := writer.JetStream()
	if err != nil {
		t.Fatalf("open the writer's stream info reader: %v", err)
	}
	// Any replica may answer a direct get, so each must hold this row's entry before it starts.
	testnats.AwaitSettledStream(t, legacy, "KV_"+fanoutready.Bucket)
}

var (
	_ catchup.DispatchStep       = StepOn{}
	_ catchup.PartitionOwnership = Owned{}
)
