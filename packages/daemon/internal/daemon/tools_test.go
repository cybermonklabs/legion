package daemon

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/envlisting"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
)

func executable(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := execfile.Write(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func binary(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := execfile.Write(path, []byte("\x7fELF\x02\x01\x01\x00"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

const currentJJ = "jj 0.48.0-sami.20261222-110855-05b1cbef8b0ddf7bbbe64211e4a135ba1769f84e"

func fakeJJ(t *testing.T, dir, version string) string {
	t.Helper()
	path := filepath.Join(dir, "jj")
	if err := execfile.Write(path, []byte("#!/bin/sh\nprintf '%s\\n' '"+version+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPinnedJJKeepsWhatEverySideOfAMergeCarries(t *testing.T) {
	t.Parallel()
	jj := fixturegit.PinnedJJ(t)
	git := fixturegit.CompiledGit(t)
	home := t.TempDir()
	version := fixturegit.Isolated(t, home).Run(home, jj, "--version")
	t.Logf("%s is %s", jj, version)
	for _, tc := range []struct {
		name string
		n    int
	}{{"two merge bases", 2}, {"three merge bases", 3}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newJJScratch(t, jj, git)
			root := s.root("c\n")
			var bases []string
			for i := 1; i <= tc.n; i++ {
				bases = append(bases, s.commit(fmt.Sprintf("x%d", i), "f", "b\n", root))
			}
			merges := make([]string, 2)
			for i := range merges {
				s.runJJ(slices.Concat([]string{"new"}, bases, []string{"-m", fmt.Sprintf("m%d", i+1)})...)
				merges[i] = s.commitID("@")
			}
			listed := s.mergeBases(merges[0], merges[1])
			want := slices.Sorted(slices.Values(bases))
			if !slices.Equal(listed, want) {
				t.Fatalf("the fixture is wrong, not jj: git merge-base --all m1 m2 lists %v, want the %d commits x1 to x%d, %v", listed, tc.n, tc.n, want)
			}
			for i, merge := range merges {
				if held := s.show(merge); held != "b\n" {
					t.Fatalf("the fixture is wrong, not jj: m%d holds %q in f, want \"b\\n\", as each of its parents does", i+1, held)
				}
			}
			s.runJJ("new", merges[0], merges[1], "-m", "merge")
			if s.fConflicted("@") || s.show("@") != "b\n" {
				t.Errorf("%s merges m1 and m2, two merges of the same %d commits that each hold \"b\\n\" in f, into %s; want a clean one holding \"b\\n\". "+
					"This is jj-vcs/jj#6369, and the pinned jj must carry the fork's fix of sjawhar/jj#4, which starts from jj-vcs/jj#10100", version, tc.n, s.describe("@"))
			}
		})
	}
	t.Run("K1", func(t *testing.T) {
		t.Parallel()
		s := newJJScratch(t, jj, git)
		root := s.root("o\n")
		a := s.commit("a", "f", "a\n", root)
		b := s.commit("b", "f", "b\n", root)
		s.runJJ("new", a, b, "-m", "m")
		m := s.commitID("@")
		if !s.fConflicted(m) {
			t.Fatal("the fixture is wrong, not jj: jj file list -r m reads f as clean, want a conflict at f, which a sets to \"a\\n\" and b to \"b\\n\"")
		}
		r1 := s.commit("r1", "f", "R\n", m)
		r2 := s.commit("r2", "g", "x\n", m)
		if listed := s.mergeBases(r1, r2); !slices.Equal(listed, []string{m}) {
			t.Fatalf("the fixture is wrong, not jj: git merge-base --all r1 r2 lists %v, want m alone, %s", listed, m)
		}
		s.runJJ("new", r1, r2, "-m", "merge")
		if s.fConflicted("@") || s.show("@") != "R\n" {
			t.Errorf("%s merges r1, which resolves m's conflict at f to \"R\", and r2, which leaves it, into %s; want a clean one holding \"R\\n\": "+
				"in sjawhar/jj#4's merge rules, where the merge bases' merge does not resolve and one side holds it, the merge takes the other side", version, s.describe("@"))
		}
	})
	t.Run("K4", func(t *testing.T) {
		t.Parallel()
		s := newJJScratch(t, jj, git)
		h := s.crissCross("o\n", "x\n", "y\n")
		listed := s.mergeBases(h.p1, h.p2)
		if want := slices.Sorted(slices.Values([]string{h.a, h.b})); !slices.Equal(listed, want) {
			t.Fatalf("the fixture is wrong, not jj: git merge-base --all P1 P2 lists %v, want A and B, %v", listed, want)
		}
		s.runJJ("new", h.p1, h.p2, "-m", "merge")
		if !s.fConflicted("@") {
			t.Errorf("%s merges P1 and P2, two merges of A and B, which hold \"x\" and \"y\" in f, where P1 resolves f to \"x\" and P2 to \"y\", into a clean commit holding %q in f; want a conflict at f: "+
				"in sjawhar/jj#4's merge rules, where the merge bases' merge of a text file does not resolve and both sides changed it, each differently, the merge merges the two sides against a virtual merge base, as git does, "+
				"and here both sides rewrite the same lines of it, so the merge is a conflict", version, s.show("@"))
		}
	})
	for _, tc := range []struct {
		name string
		run  func(s *jjScratch) string
	}{
		{"a resolution that edits a line of the hunk the merge bases disagree on, rebased onto P1", func(s *jjScratch) string {
			h := s.block()
			s.runJJ("rebase", "-r", h.d, "-d", h.p1)
			return h.d
		}},
		{"a resolution that edits a line of the hunk the merge bases disagree on, after an abandon of P2", func(s *jjScratch) string {
			h := s.block()
			s.runJJ("abandon", h.p2)
			return h.d
		}},
		{"a resolution that edits a line of the hunk the merge bases disagree on, squashed into P1", func(s *jjScratch) string {
			h := s.block()
			s.runJJ("squash", "--from", h.d, "--into", h.p1, "--use-destination-message")
			return h.p1
		}},
		{"a kept conflict checked out with jj new and edited", func(s *jjScratch) string {
			h := s.k4Five()
			s.runJJ("rebase", "-r", h.d, "-d", h.p1)
			s.runJJ("new", h.d, "-m", "w")
			checkedOut, err := os.ReadFile(filepath.Join(s.repo, "f"))
			if err != nil {
				s.t.Fatal(err)
			}
			s.write("f", string(checkedOut)+"SEVEN\n")
			return s.commitID("@")
		}},
		{"one parent restored from the merge, then jj resolve --tool :ours", func(s *jjScratch) string {
			h := s.k4()
			s.runJJ("restore", "--from", h.d, "--into", h.p1, "f")
			s.resolve(h.d, ":ours")
			return h.d
		}},
		{"one parent rebased onto A, then jj resolve --tool :theirs", func(s *jjScratch) string {
			h := s.k4()
			s.runJJ("rebase", "-s", h.p2, "-d", h.a)
			s.resolve(h.d, ":theirs")
			return h.d
		}},
	} {
		t.Run("VB1 "+tc.name, func(t *testing.T) {
			t.Parallel()
			s := newJJScratch(t, jj, git)
			revision := tc.run(s)
			if s.fConflicted(revision) {
				return
			}
			held := s.show(revision)
			for line := range strings.Lines(held) {
				if strings.HasPrefix(line, "<<<<<<<") {
					t.Errorf("%s leaves a clean f holding a `<<<<<<<` line, the virtual merge base's text as a resolved file:\n%s"+
						"want a conflict at f, or a text with no `<<<<<<<` line: R5 of dispatch://INFRA-4149/spec keeps the virtual merge base a term of a conflict, never a resolved file, whatever jj operation later merges that conflict", version, held)
					break
				}
			}
		})
	}
}

type jjScratch struct {
	t             *testing.T
	jj, git, repo string
	run           fixturegit.Runner
}

func newJJScratch(t *testing.T, jj, git string) *jjScratch {
	t.Helper()
	repo := t.TempDir()
	s := &jjScratch{t: t, jj: jj, git: git, repo: repo, run: fixturegit.Isolated(t, t.TempDir())}
	s.runJJ(fixturegit.JJInit(repo, true)[1:]...)
	return s
}

func (s *jjScratch) runJJ(args ...string) {
	s.t.Helper()
	s.run.Run(s.repo, append([]string{s.jj}, args...)...)
}

func (s *jjScratch) write(name, content string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.repo, name), []byte(content), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *jjScratch) root(content string) string {
	s.t.Helper()
	s.write("f", content)
	s.runJJ("commit", "-m", "root")
	return s.commitID("@-")
}

func (s *jjScratch) commitID(revision string) string {
	s.t.Helper()
	return s.run.Out(s.repo, s.jj, "log", "-r", revision, "--no-graph", "-T", "commit_id")
}

func (s *jjScratch) show(revision string) string {
	s.t.Helper()
	return s.run.Out(s.repo, s.jj, "file", "show", "-r", revision, "f")
}

func (s *jjScratch) fConflicted(revision string) bool {
	s.t.Helper()
	return s.run.Out(s.repo, s.jj, "file", "list", "-r", revision, "-T", `if(conflict, "conflict")`, "f") == "conflict"
}

func (s *jjScratch) describe(revision string) string {
	s.t.Helper()
	state := "clean"
	if s.fConflicted(revision) {
		state = "conflicted"
	}
	return fmt.Sprintf("a %s commit holding %q in f", state, s.show(revision))
}

func (s *jjScratch) commit(description, name, content string, parents ...string) string {
	s.t.Helper()
	s.runJJ(slices.Concat([]string{"new"}, parents, []string{"-m", description})...)
	s.write(name, content)
	return s.commitID("@")
}

func (s *jjScratch) mergeBases(x, y string) []string {
	s.t.Helper()
	return slices.Sorted(slices.Values(strings.Fields(s.run.Out(s.repo, s.git, "merge-base", "--all", x, y))))
}

type crissCrossHistory struct{ root, a, b, p1, p2 string }

func (s *jjScratch) crissCross(o, a, b string) crissCrossHistory {
	s.t.Helper()
	var h crissCrossHistory
	h.root = s.root(o)
	h.a = s.commit("A", "f", a, h.root)
	h.b = s.commit("B", "f", b, h.root)
	h.p1 = s.commit("P1", "f", a, h.a, h.b)
	h.p2 = s.commit("P2", "f", b, h.a, h.b)
	return h
}

type vbHistory struct {
	crissCrossHistory
	d string
}

func (s *jjScratch) vbBuild(o, a, b, d string) vbHistory {
	s.t.Helper()
	h := vbHistory{crissCrossHistory: s.crissCross(o, a, b)}
	h.d = s.commit("d", "f", d, h.p1, h.p2)
	for _, id := range []*string{&h.a, &h.b, &h.p1, &h.p2, &h.d} {
		*id = s.run.Out(s.repo, s.jj, "log", "-r", *id, "--no-graph", "-T", "change_id")
	}
	s.runJJ("new", h.root, "-m", "elsewhere")
	return h
}

func (s *jjScratch) block() vbHistory {
	s.t.Helper()
	return s.vbBuild("1\n2\n3\n4\n5\n6\n", "a\n2\n3\n4\n5\n6\n", "b1\nb2\nb3\n4\n5\n6\n", "b1\nB2\nb3\n4\n5\n6\n")
}

func (s *jjScratch) k4Five() vbHistory {
	s.t.Helper()
	return s.vbBuild("1\n2\n3\n4\n5\n6\n", "x\n2\n3\n4\n5\n6\n", "y\n2\n3\n4\n5\n6\n", "y\n2\n3\n4\nFIVE\n6\n")
}

func (s *jjScratch) k4() vbHistory {
	s.t.Helper()
	return s.vbBuild("o\n", "x\n", "y\n", "y\n")
}

func (s *jjScratch) resolve(revision, tool string) {
	s.t.Helper()
	if out, err := s.run.Try(s.repo, s.jj, "resolve", "-r", revision, "--tool", tool); err != nil && s.fConflicted(revision) {
		s.t.Fatalf("jj resolve -r %s --tool %s in %s: %v\n%s", revision, tool, s.repo, err, out)
	}
}

func TestResolveToolsPrefersTheOverrideAndNamesEveryMissingTool(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	onPath, elsewhere := t.TempDir(), t.TempDir()
	executable(t, onPath, "git")
	pinned := executable(t, elsewhere, "git")
	env := map[string]string{"PATH": onPath, "LEGION_GIT_PATH": pinned}
	lookup := func(name string) (string, bool) { v, ok := env[name]; return v, ok }

	_, err := resolveTools(lookup, stateDir)
	if err == nil || !strings.Contains(err.Error(), "jj (set LEGION_JJ_PATH to an absolute executable path)") ||
		!strings.Contains(err.Error(), "gh (set LEGION_GH_PATH to an absolute executable path)") || strings.Contains(err.Error(), "git (") {
		t.Fatalf("resolveTools with no jj or gh = %v, want only jj and gh named with their overrides", err)
	}
	fakeJJ(t, onPath, currentJJ)
	gh := executable(t, elsewhere, "gh")
	env["LEGION_GH_PATH"] = gh
	tools, err := resolveTools(lookup, stateDir)
	if err != nil {
		t.Fatalf("resolveTools: %v", err)
	}
	if tools["git"] != pinned || tools["jj"] != filepath.Join(onPath, "jj") || tools["gh"] != gh || len(tools) != 3 {
		t.Fatalf("resolveTools = %v, want the override for git and gh and PATH for jj", tools)
	}
	env["LEGION_JJ_PATH"] = "jj"
	if _, err := resolveTools(lookup, stateDir); err == nil || !strings.Contains(err.Error(), "LEGION_JJ_PATH") {
		t.Fatalf("resolveTools with a relative override = %v, want it refused", err)
	}
}

func TestResolveClaudeNamesEveryGap(t *testing.T) {
	t.Parallel()
	onPath, plugin := t.TempDir(), t.TempDir()
	env := map[string]string{"PATH": onPath}
	lookup := func(name string) (string, bool) { v, ok := env[name]; return v, ok }
	resolve := func() (launchReads, error) { return resolveClaude(config.Config{}, lookup, nil) }
	_, err := resolve()
	want := "worker_backends runs a role on claude, and boot is missing bun (set LEGION_BUN_PATH to an absolute executable path), " +
		"claude (set LEGION_CLAUDE_PATH to an absolute executable path), the claude-envoy plugin (set LEGION_CLAUDE_PLUGIN_DIR to its package directory)"
	if err == nil || err.Error() != want {
		t.Fatalf("resolveClaude with nothing = %v\nwant %s", err, want)
	}
	executable(t, onPath, "bun")
	pinned := executable(t, t.TempDir(), "claude")
	env["LEGION_CLAUDE_PATH"], env["LEGION_CLAUDE_PLUGIN_DIR"] = pinned, plugin
	if _, err := resolve(); err == nil || !strings.Contains(err.Error(), "holds no dist/envoy-channel.js: build the plugin") {
		t.Fatalf("resolveClaude with an unbuilt plugin = %v", err)
	}
	for _, file := range []string{"dist/envoy-channel.js", "legion/.claude-plugin/plugin.json"} {
		path := filepath.Join(plugin, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := resolve(); err == nil || !strings.Contains(err.Error(), "holds no legion/roles/") {
		t.Fatalf("resolveClaude with a legacy-only plugin = %v, want the missing current role plugin named", err)
	}
	for _, file := range capabilities.ClaudePluginFiles() {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(plugin, file)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(plugin, file), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read, err := resolve()
	if err != nil {
		t.Fatal(err)
	}
	var logged strings.Builder
	read.log(slog.New(slog.NewTextHandler(&logged, nil)))
	for _, want := range []string{textAttr("claude", pinned), textAttr("bun", filepath.Join(onPath, "bun")), textAttr("plugin", plugin)} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("resolveClaude logged %q, want %s", logged.String(), want)
		}
	}
	if read.launcher.Marker() != " claude-bridge -- " || read.invocation != "" {
		t.Errorf("resolveClaude = marker %q, invocation %q", read.launcher.Marker(), read.invocation)
	}

	acp := config.Config{ACPRoles: []claim.Role{claim.RoleImplementer}}
	_, err = resolveClaude(acp, lookup, nil)
	want = "worker_backends runs a role on claude, and boot is missing activate-role (set LEGION_ACTIVATE_ROLE_PATH to an absolute executable path), " +
		"claude-agent-acp (set LEGION_CLAUDE_AGENT_ACP_PATH to an absolute executable path)"
	if err == nil || err.Error() != want {
		t.Fatalf("resolveClaude for a role of acp_roles = %v\nwant %s", err, want)
	}
	adapter := executable(t, onPath, "claude-agent-acp")
	env["LEGION_ACTIVATE_ROLE_PATH"] = executable(t, t.TempDir(), "activate-role")
	if read, err = resolveClaude(acp, lookup, nil); err != nil {
		t.Fatal(err)
	}
	logged.Reset()
	read.log(slog.New(slog.NewTextHandler(&logged, nil)))
	for _, want := range []string{textAttr("adapter", adapter), textAttr("skill_installer", env["LEGION_ACTIVATE_ROLE_PATH"])} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("resolveClaude for a role of acp_roles logged %q, want %s", logged.String(), want)
		}
	}

	env["LEGION_CLAUDE_PLUGIN_DIR"] = "relative"
	if _, err := resolve(); err == nil || !strings.Contains(err.Error(), "LEGION_CLAUDE_PLUGIN_DIR is not an absolute path") {
		t.Errorf("a relative plugin dir = %v", err)
	}
}

func TestARoleOnOhMyPiOverACPNeedsTheSkillInstaller(t *testing.T) {
	t.Parallel()
	env := map[string]string{"PATH": t.TempDir(), "LEGION_OMP_PATH": executable(t, t.TempDir(), "omp")}
	lookup := func(name string) (string, bool) { v, ok := env[name]; return v, ok }
	getenv := func(name string) string { return env[name] }
	onClaude := map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendClaude}
	for name, cfg := range map[string]config.Config{
		"no role in acp_roles":               {},
		"the role in acp_roles is on Claude": {ACPRoles: []claim.Role{claim.RoleImplementer}, WorkerBackends: onClaude},
	} {
		if _, err := resolveOmp(cfg, lookup, getenv); err != nil {
			t.Errorf("%s: %v, want a boot without the installer", name, err)
		}
	}
	cfg := config.Config{ACPRoles: []claim.Role{claim.RoleImplementer, claim.RoleTester}, WorkerBackends: onClaude}
	_, err := resolveOmp(cfg, lookup, getenv)
	want := "acp_roles names a role on Oh My Pi, and boot is missing activate-role (set LEGION_ACTIVATE_ROLE_PATH to an absolute executable path)"
	if err == nil || err.Error() != want {
		t.Fatalf("resolveOmp without the installer = %v\nwant %s", err, want)
	}
	env["LEGION_ACTIVATE_ROLE_PATH"] = executable(t, t.TempDir(), "activate-role")
	read, err := resolveOmp(cfg, lookup, getenv)
	if err != nil {
		t.Fatal(err)
	}
	var logged strings.Builder
	read.log(slog.New(slog.NewTextHandler(&logged, nil)))
	if want := textAttr("skill_installer", env["LEGION_ACTIVATE_ROLE_PATH"]); !strings.Contains(logged.String(), want) {
		t.Errorf("resolveOmp logged %q, want %s", logged.String(), want)
	}
}

func textAttr(key, value string) string {
	var b strings.Builder
	pairOnly := func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey || a.Key == slog.LevelKey || a.Key == slog.MessageKey {
			return slog.Attr{}
		}
		return a
	}
	slog.New(slog.NewTextHandler(&b, &slog.HandlerOptions{ReplaceAttr: pairOnly})).Info("", key, value)
	return strings.TrimSuffix(b.String(), "\n")
}

func TestResolveToolsRefusesAScriptAsTheRealGh(t *testing.T) {
	t.Parallel()
	stateDir, shims, bin := t.TempDir(), t.TempDir(), t.TempDir()
	binary(t, bin, "git")
	fakeJJ(t, bin, currentJJ)
	real := binary(t, bin, "gh")
	shim := filepath.Join(shims, "gh")
	if err := execfile.Write(shim, []byte("#!/bin/bash\nexec knives gh -- \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"PATH": shims + ":" + bin}
	lookup := func(name string) (string, bool) { v, ok := env[name]; return v, ok }

	_, err := resolveTools(lookup, stateDir)
	if err == nil || !strings.Contains(err.Error(), "the first gh on PATH, "+shim+", is a script") || !strings.Contains(err.Error(), "LEGION_GH_PATH") {
		t.Fatalf("resolveTools with a script first on PATH = %v, want it refused naming %s and LEGION_GH_PATH", err, shim)
	}
	env["PATH"] = bin + ":" + shims
	if tools, err := resolveTools(lookup, stateDir); err != nil || tools["gh"] != real {
		t.Fatalf("resolveTools with the compiled gh first on PATH = %v, %v; want %s", tools, err, real)
	}
	env["PATH"], env["LEGION_GH_PATH"] = shims+":"+bin, shim
	if tools, err := resolveTools(lookup, stateDir); err != nil || tools["gh"] != shim {
		t.Fatalf("resolveTools with LEGION_GH_PATH naming a script = %v, %v; want %s", tools, err, shim)
	}
}

func TestTheDaemonsToolsArePastItsLauncherDirectory(t *testing.T) {
	t.Parallel()
	stateDir, next := t.TempDir(), t.TempDir()
	launcher := workerbin.LauncherDir(stateDir)
	if err := os.MkdirAll(launcher, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"gh", "git", "jj"} {
		if err := execfile.Write(filepath.Join(launcher, tool), []byte("#!/bin/sh\nexec legion "+tool+" \"$@\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git := executable(t, next, "git")
	jj := fakeJJ(t, next, currentJJ)
	gh := binary(t, next, "gh")
	env := map[string]string{"PATH": launcher + string(filepath.ListSeparator) + next}
	lookup := func(name string) (string, bool) { v, ok := env[name]; return v, ok }

	tools, err := resolveTools(lookup, stateDir)
	if err != nil {
		t.Fatalf("resolveTools: %v", err)
	}
	for tool, want := range map[string]string{"git": git, "jj": jj, "gh": gh} {
		if tools[tool] != want {
			t.Errorf("the daemon's %s = %q, want the one past the launcher directory, %s", tool, tools[tool], want)
		}
	}

	shim := executable(t, t.TempDir(), "gh")
	env["PATH"] = launcher + string(filepath.ListSeparator) + filepath.Dir(shim) + string(filepath.ListSeparator) + next
	if _, err := resolveTools(lookup, stateDir); err == nil || !strings.Contains(err.Error(), "the first gh on PATH, "+shim+", is a script") {
		t.Fatalf("resolveTools with a script gh past the launcher directory = %v, want it refused naming %s", err, shim)
	}
}

func TestTheDaemonRunsTheTmuxLegionTmuxPathNames(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	launcher := workerbin.LauncherDir(stateDir)
	if err := os.MkdirAll(launcher, 0o700); err != nil {
		t.Fatal(err)
	}
	onPath, named := t.TempDir(), t.TempDir()
	executable(t, launcher, "tmux")
	real := executable(t, onPath, "tmux")
	pinned := executable(t, named, "tmux")
	notes := filepath.Join(named, "notes.txt")
	if err := os.WriteFile(notes, []byte("not a program\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := launcher + string(filepath.ListSeparator) + onPath

	for _, tc := range []struct {
		name    string
		env     map[string]string
		want    string
		refusal string
	}{
		{name: "LEGION_TMUX_PATH names it", env: map[string]string{"PATH": path, "LEGION_TMUX_PATH": pinned}, want: pinned},
		{name: "unset, the first past the launcher directory", env: map[string]string{"PATH": path}, want: real},
		{name: "empty, the first past the launcher directory", env: map[string]string{"PATH": path, "LEGION_TMUX_PATH": ""}, want: real},
		{name: "relative", env: map[string]string{"PATH": path, "LEGION_TMUX_PATH": "tmux"},
			refusal: `LEGION_TMUX_PATH is not an absolute executable path: "tmux"`},
		{name: "not an executable", env: map[string]string{"PATH": path, "LEGION_TMUX_PATH": notes},
			refusal: `LEGION_TMUX_PATH is not an absolute executable path: "` + notes + `"`},
		{name: "nothing but the launcher directory", env: map[string]string{"PATH": launcher},
			refusal: "tmux is on no entry of the daemon's PATH past its launcher directory " + launcher + " (" + launcher + "); install tmux, or set LEGION_TMUX_PATH to an absolute executable path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lookup := func(name string) (string, bool) { value, ok := tc.env[name]; return value, ok }

			found, err := resolveTmux(lookup, stateDir)

			if tc.refusal != "" {
				if err == nil || err.Error() != tc.refusal {
					t.Fatalf("resolveTmux = %q, %v; want the refusal %q", found, err, tc.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveTmux: %v", err)
			}
			if found != tc.want {
				t.Fatalf("the daemon's tmux = %q, want %q", found, tc.want)
			}
		})
	}
}

func TestResolveToolsRefusesAJJOlderThanTheLayoutProvisioningReliesOn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, version string
		override      bool
		refused       []string
	}{
		{"jj 0.37.0 on PATH", "jj 0.37.0", false, []string{"is 0.37.0, older than 0.38", "LEGION_JJ_PATH"}},
		{"jj 0.37.0 at the override", "jj 0.37.0-abc123", true, []string{"is 0.37.0-abc123, older than 0.38", "LEGION_JJ_PATH"}},
		{"a version it cannot read", "jujutsu, probably", false, []string{`printed "jujutsu, probably"`, "LEGION_JJ_PATH"}},
		{"jj 0.38.0", "jj 0.38.0", false, nil},
		{"jj 1.0.0 at the override", "jj 1.0.0", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			onPath, elsewhere := t.TempDir(), t.TempDir()
			executable(t, onPath, "git")
			binary(t, onPath, "gh")
			env := map[string]string{"PATH": onPath}
			if tc.override {
				env["LEGION_JJ_PATH"] = fakeJJ(t, elsewhere, tc.version)
			} else {
				fakeJJ(t, onPath, tc.version)
			}
			tools, err := resolveTools(func(name string) (string, bool) { v, ok := env[name]; return v, ok }, t.TempDir())
			if tc.refused == nil {
				if err != nil {
					t.Fatalf("resolveTools with %s = %v, want it accepted", tc.version, err)
				}
				if tools["jj"] == "" {
					t.Fatalf("resolveTools with %s resolved no jj: %v", tc.version, tools)
				}
				return
			}
			if err == nil {
				t.Fatalf("resolveTools with %s = %v, want it refused", tc.version, tools)
			}
			for _, want := range tc.refused {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("resolveTools with %s = %v, want it to contain %q", tc.version, err, want)
				}
			}
		})
	}
}

func TestTheJJVersionCheckGetsNoNATSSeed(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process.
	paneSeed, daemonSeed := envlisting.Unique("pane-seed-"), envlisting.Unique("daemon-seed-")
	t.Setenv("NATS_NKEY_SEED", paneSeed)
	t.Setenv("NATS_DAEMON_NKEY_SEED", daemonSeed)
	dir := t.TempDir()
	dump := filepath.Join(dir, "env")
	jj := filepath.Join(dir, "jj")
	if err := execfile.Write(jj, []byte("#!/bin/sh\nenv >"+shellprefix.Literal(dump)+"\necho '"+currentJJ+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := checkJJVersion(jj); err != nil {
		t.Fatalf("checkJJVersion(%s) = %v, want it accepted", jj, err)
	}
	seen, err := os.ReadFile(dump)
	if err != nil {
		t.Fatalf("jj --version never ran: %v", err)
	}
	vars := envlisting.Vars(string(seen))
	if name, leaked := envlisting.Carrying(vars, paneSeed, daemonSeed); leaked {
		t.Errorf("jj --version's environment carries a NATS seed in %s:\n%s", name, seen)
	}
	if vars["PATH"] == "" {
		t.Errorf("jj --version's environment is not the daemon's (no PATH):\n%s", seen)
	}
}
