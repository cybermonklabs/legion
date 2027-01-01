package daemon

import (
	"context"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// suspendingRuntime is a runtime that runs Sandboxes: it records each pause it was asked to suspend
// the project's Sandboxes for.
type suspendingRuntime struct {
	runtime.Runtime
	mu        sync.Mutex
	suspended []int64
}

func (r *suspendingRuntime) SuspendProject(_ context.Context, pause int64) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.suspended = append(r.suspended, pause)
	return nil, nil
}

func (r *suspendingRuntime) RestoreProject(context.Context, int64) ([]string, error) { return nil, nil }

func (r *suspendingRuntime) suspensions() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.suspended)
}

func TestTheBootHoldsTheSandboxesOfAnOpenSuspendingPauseBeforeItBuildsTheRuntime(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := outboxTreeStore(t, isolatedOutboxPool(t))
	cfg := config.Config{Project: "LEGION", StateDir: shortTempDir(t), Runtime: config.Runtime{Name: "tmux"},
		WorkerRPCTimeout: 5 * time.Second}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	flag := &pauseFlag{}
	pauses, err := newProjectPause(cfg, st, &workflowRuntime{}, stillClock{}, quietLogger(), flag)
	if err != nil {
		t.Fatalf("build the project's pause: %v", err)
	}
	open, _, err := st.Pause(ctx, store.PauseRequest{Project: cfg.Project, By: pauseOperator, Reason: "an agent sends to a broken hub",
		SuspendRunning: true, At: time.Now(), StopRow: pause.StopRow})
	if err != nil {
		t.Fatalf("pause %s suspending running: %v", cfg.Project, err)
	}

	rt := &suspendingRuntime{Runtime: fake.NewRuntime()}
	build := fakeRuntime(rt, &built{}).runtime
	var heldAtBuild, made bool
	s, err := openSupervision(ctx, cfg, quietLogger(), plan{
		project: project, stream: "unix://" + filepath.Join(cfg.StateDir, streamSocket), clock: stillClock{}, release: &projectRelease{},
		newRuntime: func(c context.Context, listener *stream.Listener, address string, apps appauth.Source, roleApps appauth.RoleApps,
			repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository,
			held func() bool,
		) (runtime.Runtime, error) {
			heldAtBuild, made = flag.holdsSandboxes(), true
			return build(c, listener, address, apps, roleApps, repository, st, cached, held)
		},
	}, st, nil, nil, appauth.RoleApps{}, nil, nil, 0, supervise.NewRefreshGate(0), pauses)
	if err != nil {
		t.Fatalf("openSupervision: %v", err)
	}
	t.Cleanup(s.stop)

	if !made || !heldAtBuild {
		t.Fatalf("the boot built the runtime (%t) with the open pause's hold on its pods %t, want the hold read first, so that no pod writer starts unheld",
			made, heldAtBuild)
	}
	if got := rt.suspensions(); !slices.Equal(got, []int64{open.ID}) {
		t.Fatalf("the boot asked the runtime to suspend the project's Sandboxes for %v, want once for the open pause %d", got, open.ID)
	}
}
