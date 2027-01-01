//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type twoTreeProfile struct {
	name, claude string
	build        twoTreeBuild
	packages     map[string]twoTreePackage
}

type twoTreePackage struct {
	Name             string            `json:"name"`
	Version          string            `json:"version"`
	SourceCommit     string            `json:"sourceCommit"`
	SourceEvidence   string            `json:"sourceEvidence"`
	SourceDigest     string            `json:"sourceDigest"`
	ManifestContract *int              `json:"legion.daemonApiVersion"`
	Paths            map[string]string `json:"paths"`
	Digests          map[string]string `json:"digests"`
}

func (h *twoTreeHarness) prepareProfile(build twoTreeBuild) twoTreeProfile {
	h.t.Helper()
	if p, ok := h.profiles[build.Digests["legion"]]; ok {
		return p
	}
	name := fmt.Sprintf("two-tree-%s-%d", build.Commit, len(h.profiles))
	work := filepath.Join(h.work, "plugins-"+name)
	if err := os.MkdirAll(work, 0700); err != nil {
		h.t.Fatal(err)
	}
	installHome := filepath.Join(work, "install-home")
	plugins := build.Plugins
	if plugins == "" {
		plugins = proofPluginsDir()
	}
	installProofPluginsFrom(h.t, build.Root, plugins, work, installHome, name, os.Getenv(liveOmpPathEnv))
	profile := filepath.Join(h.home, ".omp", "profiles", name)
	if err := os.Rename(filepath.Join(installHome, ".omp", "profiles", name), profile); err != nil {
		h.t.Fatalf("install immutable profile %s into the runtime HOME: %v", name, err)
	}
	agent := filepath.Join(profile, "agent")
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
	p := twoTreeProfile{name: name, build: build, packages: map[string]twoTreePackage{}}
	list := exec.Command(os.Getenv(liveOmpPathEnv), "plugin", "list", "--json")
	list.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + h.home, "OMP_PROFILE=" + name}
	out, err := list.Output()
	if err != nil {
		h.t.Fatalf("pane-identities: list installed profile %s: %v", name, err)
	}
	var listing struct {
		NPM []struct {
			Name, Path string
			Enabled    bool
		}
	}
	if err := json.Unmarshal(out, &listing); err != nil {
		h.t.Fatalf("pane-identities: decode installed profile %s: %v", name, err)
	}
	for _, pkg := range []string{"pi-envoy", "pi-legion"} {
		dir, err := filepath.EvalSymlinks(filepath.Join(work, pkg))
		if err != nil {
			h.t.Fatal(err)
		}
		installed := false
		for _, plugin := range listing.NPM {
			if plugin.Name == "@sjawhar/"+pkg && plugin.Enabled {
				actual, err := filepath.EvalSymlinks(plugin.Path)
				if err != nil || actual != dir {
					h.t.Fatalf("pane-identities: profile %s installed %s at %s (%v), want %s", name, pkg, actual, err, dir)
				}
				installed = true
			}
		}
		if !installed {
			h.t.Fatalf("pane-identities: profile %s has no enabled %s", name, pkg)
		}
		p.packages[pkg] = h.capturePackage(build, pkg, dir, pkg == "pi-legion")
	}
	if h.claude.Binary != "" {
		p.claude = buildClaudeEnvoy(h.t, build.Root, work, h.claude.Bun)
		p.claude, err = filepath.EvalSymlinks(p.claude)
		if err != nil {
			h.t.Fatal(err)
		}
		p.packages["claude-envoy"] = h.capturePackage(build, "claude-envoy", p.claude, true)
	}
	h.profiles[build.Digests["legion"]] = p
	return p
}

func (h *twoTreeHarness) capturePackage(build twoTreeBuild, pkg, dir string, speaksDaemon bool) twoTreePackage {
	h.t.Helper()
	manifest := filepath.Join(dir, "package.json")
	body, err := os.ReadFile(manifest)
	if err != nil {
		h.t.Fatal(err)
	}
	var fields struct {
		Name, Version string
		Legion        struct {
			DaemonAPIVersion *int `json:"daemonApiVersion"`
		}
	}
	if err := json.Unmarshal(body, &fields); err != nil {
		h.t.Fatalf("pane-identities: decode %s: %v", manifest, err)
	}
	if fields.Name != "@sjawhar/"+pkg || fields.Version == "" {
		h.t.Fatalf("pane-identities: %s names %q version %q", manifest, fields.Name, fields.Version)
	}
	contract := "absent"
	if fields.Legion.DaemonAPIVersion != nil {
		contract = strconv.Itoa(*fields.Legion.DaemonAPIVersion)
	}
	if speaksDaemon && (fields.Legion.DaemonAPIVersion == nil || *fields.Legion.DaemonAPIVersion != build.Contract) {
		h.t.Fatalf("pane-identities: %s actual legion.daemonApiVersion=%s, want executable contract %d at %s",
			manifest, contract, build.Contract, build.Commit)
	}
	p := twoTreePackage{Name: fields.Name, Version: fields.Version, SourceCommit: build.Commit,
		ManifestContract: fields.Legion.DaemonAPIVersion, SourceEvidence: build.SourceEvidence,
		SourceDigest: build.Digests["source-contracts"], Paths: map[string]string{}, Digests: map[string]string{}}
	paths, err := filepath.Glob(filepath.Join(dir, "dist", "*.js"))
	if err != nil {
		h.t.Fatal(err)
	}
	if len(paths) == 0 {
		h.t.Fatalf("pane-identities: %s has no built plugin bundle", dir)
	}
	for _, path := range append(paths, manifest) {
		relative, err := filepath.Rel(dir, path)
		if err != nil {
			h.t.Fatal(err)
		}
		p.Paths[filepath.ToSlash(relative)] = path
		p.Digests[filepath.ToSlash(relative)] = twoTreeDigest(h.t, path)
	}
	encoded, err := json.Marshal(p)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(build.SourceEvidence), pkg+"-identity.json"), append(encoded, '\n'), 0600); err != nil {
		h.t.Fatal(err)
	}
	fmt.Printf("   installed-package %s\n", encoded)
	return p
}

func (h *twoTreeHarness) prepareLaunchers() {
	h.t.Helper()
	if h.ompLauncher != "" {
		return
	}
	h.ompLauncher = filepath.Join(h.work, "launch-omp")
	omp := `#!/usr/bin/env bash
set -euo pipefail
profile=$(realpath -e -- "$HOME/.omp/profiles/$OMP_PROFILE")
export OMP_PROFILE=${profile##*/}
`
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" && os.Getenv("LEGION_E2E_TASK_UPGRADE") == "1" {
		traceDir := filepath.Dir(daemonLog)
		starts := filepath.Join(traceDir, "omp-probe-starts.log")
		observeTaskImportProbeExits(h.t, starts, filepath.Join(traceDir, "omp-probe-phases.log"))
		omp += "probe_trace=" + shellQuote(starts) + "\n"
		omp += `probe=
case "${1-}:${2-}:${3-}" in
  config:get:retry.modelFallback) probe=overlay-config ;;
  models:*) probe=models ;;
  --help::) probe=help ;;
  --version::) probe=version ;;
esac
if [[ -n "$probe" ]]; then
  { printf '%s\t%s\t%s\n' "${EPOCHREALTIME:-$(date +%s.%N)}" "$$" "$probe" >>"$probe_trace"; } 2>/dev/null || :
fi
`
	}
	omp += `exec ` + shellQuote(os.Getenv(liveOmpPathEnv)) + ` "$@"
`
	if err := execfile.Write(h.ompLauncher, []byte(omp), 0700); err != nil {
		h.t.Fatal(err)
	}
	if h.claude.Binary == "" {
		return
	}
	h.claudeLauncher = filepath.Join(h.work, "launch-claude")
	claude := `#!/usr/bin/env bash
set -euo pipefail
alias_root=` + shellQuote(filepath.Join(h.work, "claude-active")) + `
root=$(realpath -e -- "$alias_root")
args=()
while [ "$#" -gt 0 ]; do
  case "$1" in
    --plugin-dir)
      plugin=$2
      case "$plugin" in
        "$alias_root"|"$alias_root"/*) plugin="$root${plugin#"$alias_root"}" ;;
      esac
      args+=("$1" "$(realpath -e -- "$plugin")")
      shift 2 ;;
    --mcp-config)
      config=` + shellQuote(h.work) + `/claude-launch-$$.json
      jq --arg alias "$alias_root/" --arg root "$root/" \
        '.mcpServers.legion.args |= map(if startswith($alias) then $root + ltrimstr($alias) else . end)' \
        "$2" >"$config"
      args+=("$1" "$config")
      shift 2 ;;
    *)
      args+=("$1")
      shift ;;
  esac
done
exec ` + shellQuote(h.claude.Binary) + ` "${args[@]}"
`
	if err := execfile.Write(h.claudeLauncher, []byte(claude), 0700); err != nil {
		h.t.Fatal(err)
	}
}

func observeTaskImportProbeExits(t *testing.T, starts string, ends string) {
	output := evidenceFile(t, ends)
	stop, done := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		close(stop)
		<-done
	})
	go func() {
		defer close(done)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		type probe struct {
			start, name string
		}
		pending := make(map[int]probe)
		offset := 0
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
			if data, err := os.ReadFile(starts); err == nil && len(data) > offset {
				for {
					line, _, ok := strings.Cut(string(data[offset:]), "\n")
					if !ok {
						break
					}
					offset += len(line) + 1
					f := strings.Fields(line)
					if len(f) == 3 {
						if pid, err := strconv.Atoi(f[1]); err == nil && pid > 0 {
							pending[pid] = probe{start: f[0], name: f[2]}
						}
					}
				}
			}
			for pid, p := range pending {
				stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
				if err != nil && !os.IsNotExist(err) {
					continue
				}
				var state byte
				if end := strings.LastIndex(string(stat), ") "); end >= 0 && end+2 < len(stat) {
					state = stat[end+2]
				}
				if os.IsNotExist(err) || state == 'Z' || state == 'X' {
					_, _ = fmt.Fprintf(output, "%s\t%s\t%d\t%s\n", p.start, time.Now().UTC().Format(time.RFC3339Nano), pid, p.name)
					delete(pending, pid)
				}
			}
		}
	}()
}

func (h *twoTreeHarness) observePaneProfile(pane *twoTreePane) {
	h.t.Helper()
	var selected *twoTreeProfile
	var channel string
	for _, pid := range h.descendants(pane.ShimPID) {
		body, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil {
			continue
		}
		args := strings.Split(string(body), "\x00")
		for _, p := range h.profiles {
			match := false
			if pane.BridgePID == 0 {
				env, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
				if err != nil {
					continue
				}
				for _, pair := range strings.Split(string(env), "\x00") {
					if pair == "OMP_PROFILE="+p.name {
						match = true
					}
				}
			} else {
				for i, arg := range args {
					if arg == "--plugin-dir" && i+1 < len(args) && args[i+1] == p.claude {
						match = true
					}
				}
			}
			if match && pane.HostPID == 0 {
				copy := p
				selected, pane.HostPID, pane.PluginCommit = &copy, pid, p.build.Commit
			}
		}
		if selected != nil && pane.BridgePID != 0 {
			for _, arg := range args {
				if arg == filepath.Join(selected.claude, "dist", "envoy-channel.js") {
					channel = arg
				}
			}
		}
	}
	if selected == nil || pane.BridgePID != 0 && channel == "" {
		h.t.Fatalf("pane-identities: shim PID %d has no immutable host profile/MCP package path; current selection is not process evidence", pane.ShimPID)
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pane.HostPID))
	if err != nil {
		h.t.Fatal(err)
	}
	fields := strings.Fields(string(stat)[strings.LastIndexByte(string(stat), ')')+1:])
	if len(fields) < 20 {
		h.t.Fatalf("pane-identities: host PID %d has no process start time", pane.HostPID)
	}
	pane.HostStart = fields[19]
	if _, err := strconv.ParseUint(pane.HostStart, 10, 64); err != nil {
		h.t.Fatalf("pane-identities: host PID %d start time: %v", pane.HostPID, err)
	}
	if pane.Claim.PluginContract != selected.build.Contract {
		h.t.Fatalf("pane-identities: session %s registered contract %d, launch-selected source %s manifest/executable contract %d",
			pane.Session, pane.Claim.PluginContract, selected.build.Commit, selected.build.Contract)
	}
	pane.Packages = map[string]twoTreePackage{}
	pane.PluginPaths = map[string]string{}
	pane.PluginDigests = map[string]string{"helper-legion": selected.build.Digests["legion"]}
	packages := []string{"pi-envoy", "pi-legion"}
	if pane.BridgePID != 0 {
		packages = []string{"claude-envoy"}
	}
	for _, pkg := range packages {
		p := selected.packages[pkg]
		pane.Packages[pkg] = p
		for file, path := range p.Paths {
			digest := twoTreeDigest(h.t, path)
			if digest != p.Digests[file] {
				h.t.Fatalf("pane-identities: launch-selected %s changed: %s, installed %s", path, digest, p.Digests[file])
			}
			pane.PluginPaths[pkg+"/"+file] = path
			pane.PluginDigests[pkg+"/"+file] = digest
		}
	}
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
	fmt.Printf("   selected-profile name=%s source=%s claude-package=%s (selection only; not a loaded-process identity)\n", p.name, p.build.Commit, p.claude)
}

func (h *twoTreeHarness) restartPane(token claim.Token) twoTreePane {
	h.t.Helper()
	before := h.pane(token)
	cmd := exec.Command(h.tmuxPath, "-L", "legion-"+strings.ToLower(h.cfg.Project), "kill-pane", "-t", before.Claim.Locator.Tmux.Pane)
	cmd.Env = append(fixtureenv.Isolated(h.home), "TMUX_TMPDIR="+h.cfg.StateDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		h.t.Fatalf("restart-pane control: %v: %s", err, out)
	}
	h.await("the real replacement of the killed pane", func() bool {
		for _, c := range h.daemon.claims() {
			if c.Token == token && c.Locator != nil && c.Locator.Incarnation != before.Claim.Locator.Incarnation && c.Session != "" &&
				(twoTreeClaimHeldIn(c, supervise.StateWorking) || twoTreeClaimHeldIn(c, supervise.StateReady) || twoTreeClaimHeldIn(c, supervise.StateIdle)) {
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
		own := slices.DeleteFunc(slices.Clone(r.overlays[r.token(role)]), func(file string) bool {
			return slices.Contains(r.spareOverlays, file)
		})
		if len(own) != 0 {
			r.cfg.RoleConfigFiles[role] = own
		}
	}
	r.cfg.Runtime = config.Runtime{Name: "tmux", Tmux: &config.Tmux{PiConfigFiles: r.spareOverlays}}
	r.twoTree = newTwoTreeHarness(t, r.cfg, r.home, r.profile, proxy, ca)
	r.twoTree.store, r.twoTree.viaSupport = r.st, inputs.ViaSupport
	r.twoTree.issue = r.key
	r.twoTree.subcase = string(r.oldSubcase)
	if r.rollbackSubcase != "" {
		r.twoTree.subcase = r.rollbackSubcase
	}
	r.twoTree.claude = claude
	r.twoTree.initialPause = true
	r.d = r.twoTree.boot(server, helpers, nil)
}

func (h *twoTreeHarness) predictFreshRegistrations(server, client twoTreeBuild, backend runtime.Backend) {
	predicted := "accept"
	if server.Contract != client.Contract {
		predicted = "stale-refusal-relaunch"
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
		h.observe("registration-prediction", map[string]any{
			"role": role, "backend": backend, "clientCommit": client.Commit,
			"serverContract": server.Contract, "clientContract": client.Contract, "predicted": predicted,
			"scope":   "fresh registration if attempted; not a retained mid-turn claim",
			"runtime": "tmux", "pluginRelaunchable": true, "noPluginInstall": false,
			"sourcePredicates": []string{filepath.Join(server.Root, "packages/daemon/internal/supervise/plugin.go") + ": Machine.staleRegistration",
				filepath.Join(server.Root, "packages/daemon/internal/daemon/daemon_configuration.go") + ": tmux pluginRelaunchable wiring",
				filepath.Join(server.Root, "packages/daemon/internal/daemon/daemon_supervision.go") + ": noPluginInstall wiring"},
		})
	}
}

func (h *twoTreeHarness) observeRegistration(token claim.Token, contract int) {
	h.t.Helper()
	var refusal map[string]any
	predicted := "accept"
	if h.currentServer.Contract != h.helper.Contract {
		predicted = "stale-refusal-relaunch"
	}
	h.await("the actual registration of "+string(token), func() bool {
		lines := daemonMessages(h.t, h.logs.String(), "")
		for _, line := range lines {
			if line["msg"] == "api: refused a claim request" && line["request"] == "register" &&
				line["claim"] == string(token) && line["reason"] == claim.StalePluginContract(h.helper.Contract, h.currentServer.Contract).Message {
				refusal = line
			}
		}
		for _, c := range h.daemon.claims() {
			if c.Token != token {
				continue
			}
			if refusal != nil && c.Generation > 1 && c.Locator != nil {
				h.captureServerObservations()
				h.observe("registration-outcome", map[string]any{"claim": twoTreeClaimEvidence(c),
					"predictedFresh": predicted, "outcome": "stale-refusal-relaunch", "freshAcceptanceRequired": true, "freshAcceptanceObserved": false})
				h.t.Fatalf("fresh-registration-pairing: observed refusal %v and relaunch generation %d process %+v; server %s contract %d / client %s contract %d did not accept the required fresh pane",
					refusal, c.Generation, c.Locator, h.currentServer.Commit, h.currentServer.Contract, h.helper.Commit, h.helper.Contract)
			}
			if c.PluginContract == contract && c.Session != "" &&
				(twoTreeClaimHeldIn(c, supervise.StateWorking) || twoTreeClaimHeldIn(c, supervise.StateReady) || twoTreeClaimHeldIn(c, supervise.StateIdle)) {
				if refusal != nil {
					h.captureServerObservations()
					h.t.Fatalf("fresh-registration-pairing: a refused/relaunched registration is not acceptance: %v", refusal)
				}
				seen, observed := h.seenPanes[token]
				retained := observed && seen.pane.Session == c.Session && seen.pane.Claim.Generation == c.Generation &&
					seen.pane.Claim.Locator != nil && c.Locator != nil && seen.pane.Claim.Locator.Incarnation == c.Locator.Incarnation
				accepted := retained
				for _, line := range lines {
					if line["msg"] == "api: claim registered" && line["claim"] == string(token) &&
						line["session"] == c.Session && line["generation"] == float64(c.Generation) && line["pluginContract"] == float64(c.PluginContract) {
						accepted = true
					}
				}
				if !accepted {
					return false
				}
				h.captureServerObservations()
				outcome := "accept"
				if retained {
					outcome = "existing-claim"
					if seen.boot < h.bootCount {
						outcome = "retained-claim"
					}
				}
				h.observe("registration-outcome", map[string]any{"claim": twoTreeClaimEvidence(c),
					"predictedFresh": predicted, "outcome": outcome, "freshAcceptanceRequired": !retained, "freshAcceptanceObserved": !retained})
				if !retained && predicted != "accept" {
					h.t.Fatalf("registration-prediction: actual fresh acceptance contradicts %s for tmux server %s contract %d / client %s contract %d",
						predicted, h.currentServer.Commit, h.currentServer.Contract, h.helper.Commit, h.helper.Contract)
				}
				fmt.Printf("   registration observed claim=%s session=%s contract=%d generation=%d outcome=%s\n", token, c.Session, c.PluginContract, c.Generation, outcome)
				return true
			}
		}
		return false
	})
}

func (h *twoTreeHarness) killPane(token claim.Token) twoTreePane {
	h.t.Helper()
	before := h.pane(token)
	cmd := exec.Command(h.tmuxPath, "-L", "legion-"+strings.ToLower(h.cfg.Project), "kill-pane", "-t", before.Claim.Locator.Tmux.Pane)
	cmd.Env = append(fixtureenv.Isolated(h.home), "TMUX_TMPDIR="+h.cfg.StateDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		h.t.Fatalf("restart-pane control: %v: %s", err, out)
	}
	h.await("the original pane process to end", func() bool { return !alive(before.PanePID) })
	return before
}
