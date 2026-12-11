package daemon

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestDaemonSamplesPendingIntake(t *testing.T) {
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
