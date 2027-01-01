//go:build e2e

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claudebridge"
	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/tmux"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func (r *lateCompletionLive) initTwoTreeWorkspace(work string) {
	t := r.t
	r.run = fixturegit.Isolated(t, r.home)
	repo, err := ghrepo.Parse("the proof's repository", liveRepo)
	if err != nil {
		t.Fatal(err)
	}
	located, err := workspace.Location(r.cfg.StateDir, repo, r.key)
	if err != nil {
		t.Fatal(err)
	}
	r.workspace = located.Dir
	if err := os.MkdirAll(filepath.Dir(located.Clone), 0700); err != nil {
		t.Fatal(err)
	}
	r.run.Run(work, fixturegit.JJInit(located.Clone, true)...)
	writeProofFile(t, filepath.Join(located.Clone, "implementation.txt"), "The change "+r.key+" asks for.\n")
	r.run.Run(located.Clone, "jj", "commit", "-m", "implement "+r.key, "implementation.txt")
	r.head = strings.TrimSpace(r.run.Out(located.Clone, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id"))
	branch := claim.IssueBranch(r.key)
	r.run.Run(located.Clone, "jj", "bookmark", "set", branch, "main", "-r", r.head)
	origin := filepath.Join(work, "origin.git")
	r.run.Run(work, fixturegit.InitBare(origin, "main")...)
	gitRoot := strings.TrimSpace(r.run.Out(located.Clone, "jj", "git", "root"))
	for _, name := range []string{branch, "main"} {
		ref := "refs/heads/" + name
		r.run.Run(work, "git", "--git-dir", origin, "fetch", "--quiet", gitRoot, ref+":"+ref)
	}
	r.run.Run(located.Clone, "jj", "git", "remote", "add", "origin", origin)
	r.run.Run(located.Clone, "jj", "git", "fetch", "--remote", "origin")
	r.run.Run(located.Clone, "jj", "git", "remote", "set-url", "origin", workspace.GitHubURL(repo))
	if err := os.MkdirAll(filepath.Dir(r.workspace), 0700); err != nil {
		t.Fatal(err)
	}
	r.run.Run(located.Clone, "jj", "workspace", "add", "--name", strings.ToLower(r.key), "-r", r.head, r.workspace)
	r.workspaceJJ("new", "-r", r.head)
	if r.pushedHead() != r.head {
		t.Fatal("two-tree workspace: pushed head differs from the implementing head")
	}
	r.note("real tmux workspace %s shares clone %s; branch %s at %s", r.workspace, located.Clone, branch, r.head)
}

func (r *lateCompletionLive) twoTreeClaude(launch tmux.ClaudeLaunch, work string) tmux.ClaudeLaunch {
	if launch.Binary == "" {
		return launch
	}
	var script strings.Builder
	script.WriteString("#!/bin/sh\ncase \"${LEGION_ROLE:-}\" in\n")
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
		pane := r.panes[r.token(role)]
		fmt.Fprintf(&script, "%s)\n", role)
		for _, pair := range claudeStandinEnvironment(pane.url) {
			name, value, _ := strings.Cut(pair, "=")
			fmt.Fprintf(&script, "export %s=%s\n", name, shellQuote(value))
		}
		fmt.Fprintf(&script, "export TMPDIR=%s\n;;\n", shellQuote(testtmp.Dir(r.t, claudebridge.InboxLongestPath)))
	}
	fmt.Fprintf(&script, "esac\nexec %s \"$@\"\n", shellQuote(launch.Binary))
	launch.Binary = filepath.Join(work, "two-tree-claude")
	if err := execfile.Write(launch.Binary, []byte(script.String()), 0700); err != nil {
		r.t.Fatal(err)
	}
	return launch
}

func (r *lateCompletionLive) assertPaneBackend(role claim.Role, token claim.Token) {
	r.t.Helper()
	driven := r.drivenToken(token)
	want := runtime.Of(r.cfg.BackendFor(role))
	if got := r.panes[driven].harness; got != want {
		r.t.Fatalf("pane-backend: %s stand-in speaks %s, configured %s", token, got, want)
	}
	var environment []string
	var launchSourceRoot string
	if r.twoTree != nil {
		pane := r.twoTree.pane(token)
		launchSourceRoot = r.twoTree.seenPanes[token].launchSourceRoot
		if (pane.BridgePID != 0) != (want == runtime.BackendClaude) {
			r.t.Fatalf("pane-backend: %s bridge PID %d, want %s", token, pane.BridgePID, want)
		}
		body, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pane.HostPID))
		if err != nil {
			r.t.Fatal(err)
		}
		environment = strings.Split(string(body), "\x00")
	} else {
		launches := r.rt.LaunchesOf(token)
		if len(launches) == 0 {
			r.t.Fatalf("pane-backend: %s registered with no local runtime launch", token)
		}
		for _, launch := range launches {
			if got := runtime.Of(launch.Backend); got != want {
				r.t.Fatalf("pane-backend: %s launched on %s, want %s", token, got, want)
			}
		}
		r.rt.mu.Lock()
		environment = append([]string(nil), r.rt.panes[token].cmd.Env...)
		r.rt.mu.Unlock()
	}
	values := make(map[string]string)
	for _, pair := range environment {
		key, value, _ := strings.Cut(pair, "=")
		values[key] = value
	}
	if want == runtime.BackendClaude {
		if got := values["ANTHROPIC_BASE_URL"]; got != r.panes[driven].url {
			r.t.Fatalf("pane-backend: %s Claude model endpoint %q, want %q", token, got, r.panes[driven].url)
		}
	} else {
		if got := values["ANTHROPIC_BASE_URL"]; got != "" {
			r.t.Fatalf("pane-backend: %s OMP launch inherited Claude endpoint %q", token, got)
		}
		overlays := r.overlays[driven]
		if r.twoTree != nil && len(overlays) != 0 {
			overlays = append(slices.Clone(r.spareOverlays), r.cfg.RoleConfigFiles[role]...)
			source := filepath.Join(launchSourceRoot, "packages", "daemon", "internal", "runtime")
			spawn, err := os.ReadFile(filepath.Join(source, "tmux", "spawn.go"))
			if err != nil {
				r.t.Fatalf("pane-backend: read the selected daemon's tmux launcher: %v", err)
			}
			if want == runtime.BackendOmp && role != claim.RoleController && strings.Contains(string(spawn), "runtime.OMPWorkerSettingsYAML") {
				file := runtime.SecretFilePath(r.cfg.StateDir, runtime.ClaimFile(token, runtime.OMPWorkerSettingsFile))
				overlays = append(overlays, file)
			}
		}
		configured := filepath.SplitList(values["PI_CONFIG_FILES"])
		if n := len(configured) - len(overlays); len(overlays) == 0 || n < 0 || !slices.Equal(configured[n:], overlays) {
			r.t.Fatalf("pane-backend: %s OMP overlays %q, want the final entries %q", token, configured, overlays)
		}
	}
	r.note("pane backend claim=%s backend=%s role=%s model endpoint and launch environment verified", token, want, role)
}
