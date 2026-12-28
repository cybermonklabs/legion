package daemon

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type memoryRuntime struct{ *fake.Runtime }

func (r memoryRuntime) Release(_ context.Context, known runtime.Known) error {
	return known.Validate()
}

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
		t.Fatal("the daemon did not start before its testwait bound expired")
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
