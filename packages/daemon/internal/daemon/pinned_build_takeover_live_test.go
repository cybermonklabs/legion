//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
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
// process. It admits an issue and starts the attempt of the issue's first task, whose worker's session
// registers. The build stops as an upgrade stops it, and the candidate boots over the same store,
// Dispatch, state directory and tmux server. The candidate keeps the same worker: the same process,
// generation, session and task attempt, and it starts nothing again.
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
	earlier.registerWorker(architect)
	t.Cleanup(func() {
		if t.Failed() {
			pinnedBuildScreens(t, earlier, cfg.Project)
		}
	})
	var worker claim.Token
	testwait.Eventually(t, "the pinned build to start the task worker of "+key, func() bool {
		for _, held := range earlier.claims() {
			if held.Issue == key && held.Token != architect && held.Locator != nil {
				worker = held.Token
			}
		}
		return worker != ""
	})
	session := earlier.registerWorker(worker)
	var before api.OperatorClaim
	testwait.Eventually(t, "the pinned build to hold the registered task worker of "+key, func() bool {
		before = earlier.claim(worker)
		return before.Session == session && before.Locator != nil
	})
	st, err := store.Open(t.Context(), cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	launches := func() []store.SavedTaskLaunch {
		t.Helper()
		held, err := st.TaskClaimLaunches(t.Context(), worker)
		if err != nil {
			t.Fatalf("read the task launches of %s: %v", worker, err)
		}
		return held
	}
	attempts := launches()
	panes := pinnedBuildPanes(t, earlier, cfg.Project)
	bootFile := filepath.Join(runtime.SecretsDir(cfg.StateDir), string(worker))
	boot, err := os.ReadFile(bootFile)
	if err != nil {
		t.Fatalf("read the boot token the pinned build gave %s: %v", worker, err)
	}
	pid, _, _ := strings.Cut(before.Locator.Incarnation, ":")
	t.Logf("the pinned build holds %s at generation %d in state %s with session %s at %s; task launches %+v; panes %q",
		worker, before.Generation, before.State, before.Session, before.Locator.Incarnation, attempts, panes)
	if len(attempts) != 1 || attempts[0].Claim != worker || attempts[0].TaskLaunch.Attempt == "" ||
		attempts[0].ProcessGeneration != before.Generation || attempts[0].ProcessLocator == nil ||
		attempts[0].ProcessLocator.Incarnation != before.Locator.Incarnation ||
		!slices.ContainsFunc(panes, func(pane string) bool { return strings.HasPrefix(pane, pid+"_0_") }) {
		t.Fatalf("the pinned build holds the task launches %+v of %s and the panes %q, want one launch of an attempt in its process %s at generation %d and a live pane of pid %s",
			attempts, worker, panes, before.Locator.Incarnation, before.Generation, pid)
	}

	earlier.stop()
	if after := pinnedBuildPanes(t, earlier, cfg.Project); !slices.Equal(after, panes) {
		t.Fatalf("the pinned build's stop changed the panes from %q to %q", panes, after)
	}
	var helloed atomic.Bool
	candidate, _ := earlier.replaceWithCandidate(overrides{beforeDecision: func(token claim.Token, ev supervise.Event) {
		if hello, ok := ev.(supervise.StreamHello); ok && token == worker && hello.Generation == before.Generation {
			helloed.Store(true)
		}
	}})
	var view api.OperatorClaim
	testwait.Eventually(t, "the candidate to take the pane of "+string(worker)+" or to start it again", func() bool {
		view = candidate.claim(worker)
		return helloed.Load() || view.Generation != before.Generation || view.Locator == nil ||
			view.Locator.Incarnation != before.Locator.Incarnation
	})
	if view.Generation != before.Generation || view.Session != before.Session || view.Locator == nil ||
		view.Locator.Incarnation != before.Locator.Incarnation {
		t.Fatalf("the candidate holds %s at generation %d with session %q at %v, want the pinned build's generation %d, session %q and process %s",
			worker, view.Generation, view.Session, view.Locator, before.Generation, before.Session, before.Locator.Incarnation)
	}
	if after := launches(); !slices.EqualFunc(after, attempts, func(a, b store.SavedTaskLaunch) bool {
		return a.TaskLaunch == b.TaskLaunch && a.Session == b.Session && a.ProcessGeneration == b.ProcessGeneration &&
			(a.ProcessLocator == nil) == (b.ProcessLocator == nil) && (a.ProcessLocator == nil || a.ProcessLocator.Incarnation == b.ProcessLocator.Incarnation)
	}) {
		t.Fatalf("the candidate changed the task launches of %s from %+v to %+v", worker, attempts, after)
	}
	if after := pinnedBuildPanes(t, earlier, cfg.Project); !slices.Equal(after, panes) {
		t.Fatalf("the candidate changed the panes from %q to %q", panes, after)
	}
	if again, err := os.ReadFile(bootFile); err != nil || string(again) != string(boot) {
		t.Fatalf("the candidate gave %s another boot token, so it started the worker again: %v", worker, err)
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

func pinnedBuildScreens(t *testing.T, a *pinnedBuild, project string) {
	t.Helper()
	held, err := json.MarshalIndent(a.claims(), "", "  ")
	t.Logf("the claims of the pinned build: %s %v", held, err)
	tmux := func(args ...string) string {
		run := exec.Command(a.tmuxPath, append([]string{"-L", "legion-" + strings.ToLower(project)}, args...)...)
		run.Env = append(fixtureenv.Isolated(a.home), "TMUX_TMPDIR="+a.cfg.StateDir)
		out, err := run.CombinedOutput()
		if err != nil {
			return fmt.Sprintf("%s: %v", out, err)
		}
		return string(out)
	}
	for _, pane := range strings.Fields(tmux("list-panes", "-a", "-F", "#{pane_id}")) {
		t.Logf("pane %s: %s\n%s", pane, tmux("display-message", "-p", "-t", pane, "#{pane_pid} #{pane_dead} #{pane_current_command} #{window_name}"),
			tmux("capture-pane", "-p", "-J", "-S", "-80", "-t", pane))
	}
}
