package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A project release lives in the process that runs it, which holds every start of the project
// until it ends, so only a boot that holds the project ends the release
// (store.Store.EndProjectReleasesAtBoot after takeProjectHold). A second daemon of the project
// booted on the same database while the live daemon's release runs waits for the live daemon's
// hold before it touches the store, and the release stays unended, its ended_at null, for as long
// as that daemon waits. Once the live daemon stops, the second takes the hold and serves, and its
// boot ends the release.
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
	// The release takes the project barrier, which refuses a pool that names no project, so the
	// store names the live daemon's, as the daemon's own open does.
	st.Pool().UseProject(cfg.Project)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	release, _, _, err := st.StartProjectRelease(ctx, cfg.Project, time.Now, time.Hour)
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
	if read, found, err := st.ReadProjectRelease(ctx, project); err != nil || !found || read.ID != release.ID || read.EndedAt.IsZero() ||
		read.EndedBy != store.ProjectReleaseEndedByBoot {
		t.Fatalf("the release once the second daemon served = %+v (found %t, %v), want release %d ended by its boot", read, found, err, release.ID)
	}
	if err := waiting.stop(t); err != nil {
		t.Errorf("the second daemon = %v at its stop, want a clean stop", err)
	}
}
