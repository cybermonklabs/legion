package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestASecondDaemonDuringAReleaseLeavesItUnended(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := testConfig(t)
	live := startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))
	observer := databaseSession(t, cfg.PostgresDSN, "legion daemon test observer")
	boots := projectBoots(t, observer, cfg.Project)
	if len(boots) != 1 {
		t.Fatalf("the live daemon of %s recorded boots %v, want one", cfg.Project, boots)
	}
	st, err := store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the live daemon's store: %v", err)
	}
	t.Cleanup(st.Close)
	st.Pool().UseProject(cfg.Project)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	release, _, err := st.StartProjectRelease(ctx, cfg.Project, time.Now, time.Hour)
	if err != nil {
		t.Fatalf("record the live daemon's release: %v", err)
	}

	logs := &testlog.Buffer{}
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.projectLockWait = &bootprobe.Retry{Initial: 100 * time.Millisecond, Max: 100 * time.Millisecond, Attempts: 301}
	waiting := startBoot(t, secondOf(t, cfg), o, slog.New(slog.NewJSONHandler(logs, nil)))
	named := fmt.Sprintf("daemon_boot row %d (started ", boots[0])
	testwait.Eventually(t, "the second daemon's wait for the project's hold naming the live daemon's boot", func() bool {
		if waiting.returned() {
			return true
		}
		for _, wait := range loggedMessages(t, logs.String(), "boot probe failed transiently; waiting to run it again") {
			if detail, _ := wait["detail"].(string); wait["probe"] == "project lock" && strings.Contains(detail, named) {
				return true
			}
		}
		return false
	})
	if waiting.returned() {
		t.Fatalf("the second daemon returned %v before it logged a wait naming %q; the log holds:\n%s", waiting.err, named, logs.String())
	}
	if read, found, err := st.ReadProjectRelease(ctx, project); err != nil || !found || read.ID != release.ID || !read.EndedAt.IsZero() {
		t.Fatalf("the release while the second daemon waits for the project's hold = %+v (found %t, %v), want release %d unended",
			read, found, err, release.ID)
	}

	live.stop()
	if answer := testwait.Receive(t, "the second daemon's start once the live daemon stopped", waiting.answers); !errors.Is(answer, errServed) {
		t.Fatalf("the second daemon = %v once the live daemon stopped, want it to serve", answer)
	}
	var read store.ProjectRelease
	testwait.Eventually(t, "the second daemon, which releases no pod on its runtime, to record the release's finish", func() bool {
		var found bool
		var err error
		read, found, err = st.ReadProjectRelease(ctx, project)
		return err == nil && found && !read.FinishedAt.IsZero()
	})
	if read.ID != release.ID || !read.EndedAt.IsZero() || !strings.Contains(string(read.Result), "the daemon restarted during the release, and it cannot go on with it") {
		t.Fatalf("the release once the second daemon served = %+v, want release %d finished with the reason it could not go on, and ended by no boot", read, release.ID)
	}
	if err := waiting.stop(t); err != nil {
		t.Errorf("the second daemon = %v at its stop, want a clean stop", err)
	}
}

func TestABootDuringAProjectReleaseMakesNoImageProbe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := kubernetesConfig(t, "https://127.0.0.1:1")
	startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{})).stop()
	st, err := store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the daemon's store: %v", err)
	}
	t.Cleanup(st.Close)
	st.Pool().UseProject(cfg.Project)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.StartProjectRelease(ctx, cfg.Project, time.Now, time.Hour); err != nil {
		t.Fatalf("record a release the stopped daemon left running: %v", err)
	}
	for _, boot := range []struct {
		name   string
		probes int64
	}{{"the boot during the release", 0}, {"the boot after its finish", 1}} {
		var probes atomic.Int64
		o := fakeRuntime(fake.NewRuntime(), &built{})
		o.probe = func(context.Context, runtime.Runtime) (bootprobe.ImageReport, error) {
			probes.Add(1)
			return bootprobe.ImageReport{}, nil
		}
		next := secondOf(t, cfg)
		d := startDaemon(t, next, o)
		if got := probes.Load(); got != boot.probes {
			t.Fatalf("%s probed the image %d times, want %d", boot.name, got, boot.probes)
		}
		testwait.Eventually(t, "the release's finish", func() bool {
			read, found, err := st.ReadProjectRelease(ctx, project)
			return err == nil && found && !read.FinishedAt.IsZero()
		})
		d.stop()
	}
}
