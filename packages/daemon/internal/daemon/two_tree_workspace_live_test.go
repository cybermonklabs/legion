//go:build e2e

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudebridge"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/workspace"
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
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger, claim.RoleArchitect} {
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

func (r *lateCompletionLive) canonicalLocalWorkspace() {
	repository, err := ghrepo.Parse("the proof's repository", liveRepo)
	if err != nil {
		r.t.Fatal(err)
	}
	r.rt.workspaceDir = func(issue string) string {
		located, err := workspace.Location(r.cfg.StateDir, repository, issue)
		if err != nil {
			panic(err)
		}
		return located.Dir
	}
}
