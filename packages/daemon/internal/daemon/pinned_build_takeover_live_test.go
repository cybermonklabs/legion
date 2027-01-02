//go:build e2e

package daemon

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	bootFile := filepath.Join(runtime.SecretsDir(cfg.StateDir), string(architect))
	boot, err := os.ReadFile(bootFile)
	if err != nil {
		t.Fatalf("read the boot token the pinned build gave %s: %v", architect, err)
	}
	t.Logf("the pinned build holds %s at generation %d in state %s with session %s at %s; task launches %+v; panes %q",
		architect, before.Generation, before.State, before.Session, before.Locator.Incarnation, attempts, panes)
	if len(panes) != 1 || len(attempts) == 0 {
		t.Fatalf("the pinned build holds the panes %q and the task launches %+v of %s, want one pane and its task attempt", panes, attempts, architect)
	}

	earlier.stop()
	if after := pinnedBuildPanes(t, earlier, cfg.Project); !slices.Equal(after, panes) {
		t.Fatalf("the pinned build's stop changed the panes from %q to %q", panes, after)
	}
	var helloed atomic.Bool
	candidate, _ := earlier.replaceWithCandidate(overrides{beforeDecision: func(token claim.Token, ev supervise.Event) {
		if hello, ok := ev.(supervise.StreamHello); ok && token == architect && hello.Generation == before.Generation {
			helloed.Store(true)
		}
	}})
	var view api.OperatorClaim
	testwait.Eventually(t, "the candidate to take the pane of "+string(architect)+" or to start it again", func() bool {
		view = candidate.claim(architect)
		return helloed.Load() || view.Generation != before.Generation || view.Locator == nil ||
			view.Locator.Incarnation != before.Locator.Incarnation
	})
	if view.Generation != before.Generation || view.Session != before.Session || view.Locator == nil ||
		view.Locator.Incarnation != before.Locator.Incarnation {
		t.Fatalf("the candidate holds %s at generation %d with session %q at %v, want the pinned build's generation %d, session %q and process %s",
			architect, view.Generation, view.Session, view.Locator, before.Generation, before.Session, before.Locator.Incarnation)
	}
	if after := launches(); !slices.EqualFunc(after, attempts, func(a, b store.SavedTaskLaunch) bool {
		return a.TaskLaunch == b.TaskLaunch && a.Session == b.Session && a.ProcessGeneration == b.ProcessGeneration &&
			(a.ProcessLocator == nil) == (b.ProcessLocator == nil) && (a.ProcessLocator == nil || a.ProcessLocator.Incarnation == b.ProcessLocator.Incarnation)
	}) {
		t.Fatalf("the candidate changed the task launches of %s from %+v to %+v", architect, attempts, after)
	}
	if after := pinnedBuildPanes(t, earlier, cfg.Project); !slices.Equal(after, panes) {
		t.Fatalf("the candidate changed the panes from %q to %q", panes, after)
	}
	if again, err := os.ReadFile(bootFile); err != nil || string(again) != string(boot) {
		t.Fatalf("the candidate gave %s another boot token, so it started the worker again: %v", architect, err)
	}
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
