package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestDaemonSamplesPendingIntake(t *testing.T) {
	t.Parallel()
	_, address := testnats.StartInProcess(t)
	js := workflowJetStream(t, address)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	board := func(t *testing.T, project string) string {
		return dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case servedBootCall(t, w, r, project):
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues":
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, "[]")
			case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/events"):
				http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			default:
				t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
			}
		})
	}
	cfg := workflowConfigOn(t, address, board)
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = repositoriesGitHub(t)
	d := startDaemon(t, cfg, o)
	data, err := os.ReadFile("../intake/testdata/dispatch/issue-updated.json")
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.ReplaceAll(string(data), "CAPTURE", cfg.Project))
	if _, err := js.Publish(context.Background(), "notifications.dispatch.issue."+cfg.Project+"-3.issue.updated", data); err != nil {
		t.Fatal(err)
	}
	name := "legion-go-" + cfg.Project + "-dispatch"
	testwait.WithinPolling(t, 10*time.Second, 50*time.Millisecond, "the real durable's pending message", func() bool {
		consumer, err := stream.Consumer(context.Background(), name)
		if err != nil {
			return false
		}
		info, err := consumer.Info(context.Background())
		return err == nil && info.NumPending+uint64(info.NumAckPending) == 1
	})
	want := `legion_intake_pending{consumer="dispatch",project="` + cfg.Project + `"} 1`
	testwait.WithinPolling(t, 35*time.Second, 100*time.Millisecond, "the daemon's sampled intake lag", func() bool {
		response, err := d.client.Get(d.base + "/metrics")
		if err != nil {
			return false
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		return err == nil && strings.Contains(string(body), "\n"+want+"\n")
	})
}

var errOldestRefused = errors.New("planted STREAM.MSG.GET refusal")
var errInfoRefused = errors.New("planted CONSUMER.INFO refusal")

type samplerNATS struct {
	jetstream.JetStream
	failInfo   atomic.Bool
	failOldest atomic.Bool
}

func (n *samplerNATS) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := n.JetStream.Stream(ctx, name)
	if err != nil {
		return nil, err
	}
	return samplerStream{Stream: stream, server: n}, nil
}

type samplerStream struct {
	jetstream.Stream
	server *samplerNATS
}

func (s samplerStream) Consumer(ctx context.Context, name string) (jetstream.Consumer, error) {
	if s.server.failInfo.Load() {
		return nil, errInfoRefused
	}
	return s.Stream.Consumer(ctx, name)
}

func (s samplerStream) GetMsg(ctx context.Context, seq uint64, opts ...jetstream.GetMsgOpt) (*jetstream.RawStreamMsg, error) {
	if s.server.failOldest.Load() {
		return nil, errOldestRefused
	}
	return s.Stream.GetMsg(ctx, seq, opts...)
}

func TestSamplerWarnsWhenOnlyOldestReadFails(t *testing.T) {
	t.Parallel()
	_, address := testnats.StartInProcess(t)
	js := workflowJetStream(t, address)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	ctx := context.Background()
	st, err := store.Open(ctx, testdb.Database(t, "intake_sampler_warning"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	read := func(context.Context, string, int64) (json.RawMessage, bool, error) { return nil, false, nil }
	spec := intake.ConsumerSpec{Project: "LEGION", Repositories: []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion")},
		AckWait: 10 * time.Second, Logger: quietLogger(), ReadDispatchEvent: read, ReadDispatchProjectEvent: read}
	server := &samplerNATS{JetStream: js}
	consumers, err := intake.OpenConsumers(ctx, server, st.Pool(), spec)
	if err != nil {
		t.Fatal(err)
	}
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	ctx = metrics.With(ctx, reg)
	var logs bytes.Buffer
	sampler := &seriesSampler{log: slog.New(slog.NewTextHandler(&logs, nil))}
	sampler.add("intake", 0, consumers.SampleLag)
	publish := func(suffix string, count uint64) {
		t.Helper()
		if _, err := js.Publish(ctx, "notifications.github.sjawhar.legion.pr."+suffix, []byte("{}")); err != nil {
			t.Fatal(err)
		}
		testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, "the real durable's pending count", func() bool {
			consumer, err := stream.Consumer(ctx, "legion-go-LEGION-github")
			return err == nil && consumer.CachedInfo().NumPending == count
		})
	}
	scrape := func() string {
		response := httptest.NewRecorder()
		reg.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
		return response.Body.String()
	}
	publish("1", 1)
	sampler.tick(ctx, time.Now())
	before := scrape()
	var oldest string
	for _, line := range strings.Split(before, "\n") {
		if strings.HasPrefix(line, `legion_intake_oldest_pending_seconds{consumer="github",project="TEST"} `) {
			oldest = line
		}
	}
	if oldest == "" || strings.HasSuffix(oldest, " 0") {
		t.Fatalf("initial oldest age was not positive: %q", oldest)
	}
	publish("2", 2)
	server.failOldest.Store(true)
	sampler.tick(ctx, time.Now())
	after := scrape()
	if !strings.Contains(after, "\n"+`legion_intake_pending{consumer="github",project="TEST"} 2`+"\n") || !strings.Contains(after, "\n"+oldest+"\n") {
		t.Fatal("oldest failure did not retain age and advance pending")
	}
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), errOldestRefused.Error()) {
		t.Fatalf("oldest failure did not produce a sampler warning: %s", logs.String())
	}
	server.failOldest.Store(false)
	server.failInfo.Store(true)
	sampler.tick(ctx, time.Now())
	afterInfo := scrape()
	if !strings.Contains(afterInfo, "\n"+`legion_intake_pending{consumer="github",project="TEST"} 2`+"\n") || !strings.Contains(afterInfo, "\n"+oldest+"\n") {
		t.Fatal("info failure changed the last sampled values")
	}
	if !strings.Contains(logs.String(), errInfoRefused.Error()) || strings.Count(logs.String(), "level=WARN") != 2 {
		t.Fatalf("different read failures should each log once: %s", logs.String())
	}
	sampler.tick(ctx, time.Now())
	if strings.Count(logs.String(), "level=WARN") != 2 {
		t.Fatalf("repeated failure was not rate-limited: %s", logs.String())
	}
}
