package daemon

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The ordinary fake retains every Release call; that history is not supervisor memory.
type memoryRuntime struct{ *fake.Runtime }

func (r memoryRuntime) Release(_ context.Context, known runtime.Known) error {
	return known.Validate()
}

// The normal daemon fixture retains every log line for a failed test. The heap test must not
// count that buffer as memory retained by the supervisor.
func startMemoryDaemon(t *testing.T, cfg config.Config, o overrides) *daemon {
	t.Helper()
	if o.githubAPI == "" {
		o.githubAPI = repositoriesGitHub(t)
	}
	ctx, cancel := context.WithCancel(context.Background())
	transport := &http.Transport{}
	d := &daemon{t: t, cfg: cfg, cancel: cancel, done: make(chan error, 1), transport: transport,
		client: &http.Client{Transport: transport, Timeout: 10 * time.Second},
		base:   fmt.Sprintf("http://127.0.0.1:%d", cfg.Port)}
	serving := make(chan struct{})
	o.beforeServingLatched = func(context.Context) { close(serving) }
	go func() { d.done <- run(ctx, cfg, quietLogger(), bootEnviron(cfg, o)) }()
	t.Cleanup(d.stop)
	wait := testwait.Context(t)
	select {
	case <-serving:
	case err := <-d.done:
		d.stopped.Store(true)
		t.Fatalf("the daemon exited before serving: %v", err)
	case <-wait.Done():
		t.Fatal("the daemon did not start by the end of its testwait bound (testwait.DefaultSpan, or 30s before the test binary's deadline when that is sooner)")
	}
	req, err := http.NewRequestWithContext(wait, http.MethodGet, d.base+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz = %s", resp.Status)
	}
	return d
}
