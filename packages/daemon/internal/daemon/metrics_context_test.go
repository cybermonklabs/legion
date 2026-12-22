package daemon

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
)

func TestRuntimeAndAPIAccessSameMetrics(t *testing.T) {
	t.Parallel()
	cfg := workflowConfig(t, workflowNATS(t))
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens, o.githubAPI = &workflowTokenRecorder{}, repositoriesGitHub(t)
	factory := o.runtime
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, apps appauth.Source, roleApps appauth.RoleApps,
		repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository,
		held func() bool) (runtime.Runtime, error) {
		if deadline, ok := ctx.Deadline(); ok {
			t.Errorf("supervision inherited boot deadline %v", deadline)
		}
		metrics.From(ctx).IntakeMessage("dispatch", "delivered", "own")
		return factory(ctx, listener, address, apps, roleApps, repository, st, cached, held)
	}
	o = bootEnviron(cfg, o)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, quietLogger(), o) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("run: %v", err)
		}
	}()
	awaitHealthz(t, cfg, done)
	response, err := http.Get(cfg.DaemonURL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	want := fmt.Sprintf("\nlegion_intake_messages_total{consumer=\"dispatch\",outcome=\"delivered\",project=\"%s\",scope=\"own\"} 1\n", cfg.Project)
	if !strings.Contains(string(body), want) {
		t.Errorf("runtime observation missing from API scrape: want %q", want)
	}
}
