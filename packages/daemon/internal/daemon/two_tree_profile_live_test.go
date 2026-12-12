//go:build e2e

package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type twoTreeProfile struct {
	name, claude string
	digests      map[string]string
}

func (h *twoTreeHarness) prepareProfile(build twoTreeBuild) twoTreeProfile {
	h.t.Helper()
	if p, ok := h.profiles[build.Commit]; ok {
		return p
	}
	work := filepath.Join(h.work, "plugins-"+build.Commit)
	if err := os.MkdirAll(work, 0700); err != nil {
		h.t.Fatal(err)
	}
	name := "two-tree-" + build.Commit
	installProofPlugins(h.t, build.Root, work, h.home, name, os.Getenv(liveOmpPathEnv))
	agent := filepath.Join(h.home, ".omp", "profiles", name, "agent")
	if err := os.MkdirAll(agent, 0700); err != nil {
		h.t.Fatal(err)
	}
	for _, file := range []string{"models.yml", "config.yml"} {
		from := filepath.Join(h.home, ".omp", "profiles", strings.TrimSuffix(h.profile, "-active"), "agent", file)
		body, err := os.ReadFile(from)
		if err != nil {
			h.t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(agent, file), body, 0600); err != nil {
			h.t.Fatal(err)
		}
	}
	p := twoTreeProfile{name: name, digests: map[string]string{"helper-legion": build.Digests["legion"]}}
	for _, pkg := range []string{"pi-envoy", "pi-legion"} {
		dir := filepath.Join(work, pkg)
		paths, err := filepath.Glob(filepath.Join(dir, "dist", "*.js"))
		if err != nil {
			h.t.Fatal(err)
		}
		if len(paths) == 0 {
			h.t.Fatalf("pane-identities: %s has no built plugin bundle", dir)
		}
		for _, path := range append(paths, filepath.Join(dir, "package.json")) {
			p.digests[pkg+"/"+filepath.Base(path)] = twoTreeDigest(h.t, path)
		}
	}
	if h.claude.Binary != "" {
		p.claude = buildClaudeEnvoy(h.t, build.Root, work, h.claude.Bun)
		for _, name := range []string{"package.json", "dist/envoy-channel.js"} {
			p.digests["claude-envoy/"+name] = twoTreeDigest(h.t, filepath.Join(p.claude, name))
		}
	}
	h.profiles[build.Commit] = p
	return p
}

func (h *twoTreeHarness) activateProfile(p twoTreeProfile) {
	h.t.Helper()
	active := filepath.Join(h.home, ".omp", "profiles", h.profile)
	next := active + ".next"
	if err := os.Symlink(filepath.Join(h.home, ".omp", "profiles", p.name), next); err != nil {
		h.t.Fatal(err)
	}
	if err := os.Rename(next, active); err != nil {
		h.t.Fatal(err)
	}
	if p.claude != "" {
		active = filepath.Join(h.work, "claude-active")
		next = active + ".next"
		if err := os.Symlink(p.claude, next); err != nil {
			h.t.Fatal(err)
		}
		if err := os.Rename(next, active); err != nil {
			h.t.Fatal(err)
		}
	}
	h.active = p
	h.pluginDigests = p.digests
}

func (h *twoTreeHarness) restartPane(token claim.Token) twoTreePane {
	h.t.Helper()
	before := h.pane(token)
	cmd := exec.Command("tmux", "-L", "legion-"+strings.ToLower(h.cfg.Project), "kill-pane", "-t", before.Claim.Locator.Tmux.Pane)
	cmd.Env = append(fixtureenv.Isolated(h.home), "TMUX_TMPDIR="+h.cfg.StateDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		h.t.Fatalf("restart-pane control: %v: %s", err, out)
	}
	h.await("the real replacement of the killed pane", func() bool {
		for _, c := range h.daemon.claims() {
			if c.Token == token && c.Locator != nil && c.Locator.Incarnation != before.Claim.Locator.Incarnation && c.Session != "" &&
				(c.State == string(supervise.StateWorking) || c.State == string(supervise.StateReady) || c.State == string(supervise.StateIdle)) {
				return true
			}
		}
		return false
	})
	return h.pane(token)
}

func (r *lateCompletionLive) bootTwoTree(work string, backend runtime.Backend, claude tmux.ClaudeLaunch) {
	t := r.t
	inputs := r.twoTreeInputs
	server, helpers := inputs.Server, inputs.Client
	if inputs.Old != nil {
		server, helpers = *inputs.Old, *inputs.Old
	}
	if os.Getenv("LEGION_E2E_TWO_TREE_MODE") == "rollback" {
		server, helpers = inputs.Client, inputs.Client
	}
	// A real pause holds fresh launches while boot probes the server's own plugins.
	if _, _, err := r.st.Pause(context.Background(), store.PauseRequest{Project: r.cfg.Project,
		By: store.PauseActor{Kind: store.PauseByOperator}, At: time.Now(), StopRow: pause.StopRow,
		Reason: "Select the explicitly paired client plugins before fresh launches."}); err != nil {
		t.Fatal(err)
	}
	gitRoot := filepath.Join(work, "github")
	bare := filepath.Join(gitRoot, "acme", "widgets")
	if err := os.MkdirAll(filepath.Dir(bare), 0700); err != nil {
		t.Fatal(err)
	}
	r.run.Run(work, "git", "clone", "--bare", "--no-hardlinks", r.workspaceJJ("git", "root"), bare)
	r.run.Run(bare, "git", "update-ref", "refs/heads/main", r.head)
	r.setGitHubPull(false)
	proxy, ca := loopbackGitHub(t, gitRoot, r.head, r.proxyGitHub)
	r.cfg.EnvoyURL = newPaneListener(t)
	r.cfg.RoleConfigFiles = map[claim.Role][]string{}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger, claim.RoleArchitect} {
		r.cfg.RoleConfigFiles[role] = r.overlays[r.token(role)]
	}
	r.cfg.Runtime = config.Runtime{Name: "tmux", Tmux: &config.Tmux{PiConfigFiles: r.spareOverlays}}
	r.twoTree = newTwoTreeHarness(t, r.cfg, r.home, r.profile, proxy, ca)
	r.twoTree.claude = claude
	r.twoTree.initialPause = true
	r.d = r.twoTree.boot(server, helpers, nil)
}

func (h *twoTreeHarness) predictFreshRegistrations(server, client twoTreeBuild, backend runtime.Backend) {
	predicted := "accept"
	if server.Contract != client.Contract {
		predicted = "stale refusal and relaunch; required fresh acceptance is unmet"
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
		fmt.Printf("   registration prediction role=%s backend=%s server=%s contract=%d client=%s contract=%d outcome=%s (tmux has no Kubernetes exemption)\n",
			role, backend, server.Commit, server.Contract, client.Commit, client.Contract, predicted)
	}
}

func (h *twoTreeHarness) observeRegistration(token claim.Token) {
	h.t.Helper()
	var refusal map[string]any
	h.await("the actual registration of "+string(token), func() bool {
		for _, line := range loggedMessages(h.t, h.logs.String(), "") {
			if line["claim"] == string(token) && strings.Contains(fmt.Sprint(line), "daemon API contract") &&
				strings.Contains(strings.ToLower(fmt.Sprint(line)), "refus") {
				refusal = line
			}
		}
		for _, c := range h.daemon.claims() {
			if c.Token != token {
				continue
			}
			if refusal != nil && c.Generation > 1 && c.Locator != nil {
				h.t.Fatalf("fresh-registration-pairing: observed refusal %v and relaunch generation %d process %+v; server %s contract %d / client %s contract %d did not accept the required fresh pane",
					refusal, c.Generation, c.Locator, h.currentServer.Commit, h.currentServer.Contract, h.helper.Commit, h.helper.Contract)
			}
			if c.PluginContract == h.helper.Contract && c.Session != "" &&
				(c.State == string(supervise.StateWorking) || c.State == string(supervise.StateReady) || c.State == string(supervise.StateIdle)) {
				if refusal != nil {
					h.t.Fatalf("fresh-registration-pairing: a refused/relaunched registration is not acceptance: %v", refusal)
				}
				fmt.Printf("   registration observed claim=%s session=%s contract=%d generation=%d outcome=accept\n", token, c.Session, c.PluginContract, c.Generation)
				return true
			}
		}
		return false
	})
}

func (h *twoTreeHarness) killPane(token claim.Token) twoTreePane {
	h.t.Helper()
	before := h.pane(token)
	cmd := exec.Command("tmux", "-L", "legion-"+strings.ToLower(h.cfg.Project), "kill-pane", "-t", before.Claim.Locator.Tmux.Pane)
	cmd.Env = append(fixtureenv.Isolated(h.home), "TMUX_TMPDIR="+h.cfg.StateDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		h.t.Fatalf("restart-pane control: %v: %s", err, out)
	}
	h.await("the original pane process to end", func() bool { return !alive(before.PanePID) })
	return before
}
