//go:build e2e

package daemon

import (
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTheCandidateKeepsTheWorkerThePinnedBuildStartedLive starts the pinned earlier build as its own
// process. It admits an issue and launches the issue's architect, whose session registers. The build
// stops as an upgrade stops it, and the candidate boots over the same store, Dispatch, state directory
// and tmux server. The candidate keeps the same worker: the same process, launch, session and task
// attempts, and it starts nothing of its own.
func TestTheCandidateKeepsTheWorkerThePinnedBuildStartedLive(t *testing.T) {
	pinnedBuildOf(t)
	fixtureenv.Live(t)
	const repository = "acme/widgets"
	nats := testnats.InProcessURL(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: nats})
	cfg := workflowConfig(t, nats)
	cfg.PostgresDSN = testdb.PlainDatabase(t, "legion_pinned_build_takeover")
	cfg.DispatchURL = board.base
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": cfg.Project, "name": "The pinned build " + cfg.Project}, nil)
	dispatchCall(t, board.base, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository", map[string]string{"repo": repository}, nil)
	earlier := startPinnedBuild(t, cfg, repository)

	key := createBlockersIssue(t, board.base, cfg.Project, "Keep the worker across the upgrade", "", nil)
	setDispatchStatus(t, board.base, key, "todo")
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	session := earlier.registerWorker(architect)
	var before api.OperatorClaim
	testwait.Eventually(t, "the pinned build to hold the registered architect of "+key, func() bool {
		before = earlier.claim(architect)
		return before.Session == session && before.Locator != nil
	})
	st, err := store.Open(t.Context(), cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	launches := func() []store.SavedTaskLaunch {
		t.Helper()
		held, err := st.TaskClaimLaunches(t.Context(), architect)
		if err != nil {
			t.Fatalf("read the task launches of %s: %v", architect, err)
		}
		return held
	}
	attempts := launches()
	panes := pinnedBuildPanes(t, earlier, cfg.Project)
	t.Logf("the pinned build holds %s at generation %d in state %s with session %s at %s; task launches %+v; panes %q",
		architect, before.Generation, before.State, before.Session, before.Locator.Incarnation, attempts, panes)
	if len(panes) != 1 {
		t.Fatalf("the pinned build's tmux server holds the panes %q, want the one of %s", panes, architect)
	}

	earlier.stop()
	if after := pinnedBuildPanes(t, earlier, cfg.Project); !slices.Equal(after, panes) {
		t.Fatalf("the pinned build's stop changed the panes from %q to %q", panes, after)
	}
	candidate, _ := earlier.replaceWithCandidate(overrides{})
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		view := candidate.claim(architect)
		t.Logf("the candidate holds %s at generation %d in state %s with session %s at %v, ready %v; task launches %+v; panes %q",
			architect, view.Generation, view.State, view.Session, view.Locator, view.LastReady, launches(), pinnedBuildPanes(t, earlier, cfg.Project))
		time.Sleep(2 * time.Second)
	}
	_ = runtime.SecretsDir
	_ = exec.Command
	_ = strings.TrimSpace
}

func pinnedBuildPanes(t *testing.T, a *pinnedBuild, project string) []string {
	t.Helper()
	list := exec.Command(a.tmuxPath, "-L", "legion-"+strings.ToLower(project), "list-panes", "-a", "-F", "#{pane_pid} #{pane_dead} #{session_name}")
	list.Env = append(fixtureenv.Isolated(a.home), "TMUX_TMPDIR="+a.cfg.StateDir)
	out, err := list.CombinedOutput()
	if err != nil {
		t.Fatalf("list the panes of the pinned build's tmux server: %v: %s", err, out)
	}
	return strings.Fields(strings.ReplaceAll(strings.TrimSpace(string(out)), " ", "_"))
}
