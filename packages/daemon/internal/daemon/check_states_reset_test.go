package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A boot of the release before raises the catch-up cursor of each issue of its project past the
// state events it reads and holds no serial of them, and writes a daemon_boot row this release
// does not mark. The next boot of this release sets the project's cursors back to 0 before its
// catch-up and marks its own boot, so it reads each log from the start; a boot after a boot of this
// release leaves the cursors as that boot left them; and no boot touches another project's
// cursors. Without the reset the first check fails; with a reset at every boot, the second.
func TestABootAfterAnEarlierReleasesBootReadsTheCheckStatesFromTheStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := workflowConfig(t, workflowNATS(t))
	recorded, other := cfg.Project+"-1", "OTHER-1"
	cfg.DispatchURL = liveBootDispatch(t, cfg.Project, []map[string]any{listedAs(recorded, "done", "acme/widgets")})
	recordBeforeBoot(t, cfg, doneOn(recorded, cfg.Project, "acme/widgets", "main"), doneOn(other, "OTHER", "acme/widgets", "main"))
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("run %q: %v", statement, err)
		}
	}
	cursor := func(key string) int64 {
		t.Helper()
		var seq int64
		if err := st.Pool().QueryRow(ctx, `select coalesce(check_states_seq, 0) from issues where key = $1`, key).Scan(&seq); err != nil {
			t.Fatalf("read the cursor of %s: %v", key, err)
		}
		return seq
	}
	earlierReleaseBoots := func() {
		t.Helper()
		exec(`insert into daemon_boot (project, started_at) values ($1, now())`, cfg.Project)
		exec(`update issues set check_states_seq = 7 where key in ($1, $2)`, recorded, other)
	}
	booted := false
	boot := func() {
		t.Helper()
		if booted {
			rebindHeldPorts(t, &cfg)
		}
		booted = true
		o := fakeRuntime(fake.NewRuntime(), &built{})
		o.workflowTokens = &workflowTokenRecorder{}
		o.githubAPI = repositoriesGitHub(t)
		startDaemon(t, cfg, o).stop()
	}

	earlierReleaseBoots()
	boot()
	if got, kept := cursor(recorded), cursor(other); got != 0 || kept != 7 {
		t.Fatalf("after a boot that followed an earlier release's boot the cursors are %s %d and %s %d, want %s's back at 0 and %s's 7",
			recorded, got, other, kept, recorded, other)
	}
	var marked bool
	if err := st.Pool().QueryRow(ctx, `select coalesce(holds_state_serials, false) from daemon_boot where project = $1 order by id desc limit 1`,
		cfg.Project).Scan(&marked); err != nil || !marked {
		t.Fatalf("the boot's own row holds_state_serials = %t (%v), want it marked", marked, err)
	}

	exec(`update issues set check_states_seq = 5 where key = $1`, recorded)
	boot()
	if got := cursor(recorded); got != 5 {
		t.Fatalf("after a boot that followed this release's boot the cursor of %s is %d, want the 5 that boot left", recorded, got)
	}

	earlierReleaseBoots()
	boot()
	if got := cursor(recorded); got != 0 {
		t.Fatalf("after a boot that followed an earlier release's boot again the cursor of %s is %d, want 0", recorded, got)
	}
}
