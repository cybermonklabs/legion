//go:build linux

package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const workspaceReadEnv = "LEGION_LAUNCHER_WORKSPACE_READ"

func init() {
	helperChildVariables = append(helperChildVariables, workspaceReadEnv)
}

type workspaceReadHelperPlan struct {
	Cover           RoleCover `json:"cover"`
	MicroVM         bool      `json:"microVM,omitempty"`
	Dir             string    `json:"dir"`
	Issue           string    `json:"issue"`
	BudgetMs        int64     `json:"budgetMs"`
	AllHeads        bool      `json:"allHeads"`
	MergedHeads     []string  `json:"mergedHeads,omitempty"`
	SystemRoot      string    `json:"systemRoot"`
	VirtualRoot     string    `json:"virtualRoot"`
	VirtualStateDir string    `json:"virtualStateDir"`
}

func useContainedWorkspaceRead(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tmp := namespaceScratch(t, "")
	previous := workspaceReadLaunch
	workspaceReadLaunch = func(cover RoleCover, microVM bool, dir, issue string, budget time.Duration, allHeads bool, mergedHeads []string) ([]string, []string, error) {
		body, err := json.Marshal(workspaceReadHelperPlan{Cover: cover, MicroVM: microVM, Dir: dir, Issue: issue, BudgetMs: budget.Milliseconds(), AllHeads: allHeads, MergedHeads: mergedHeads, SystemRoot: roleSystemRoot, VirtualRoot: virtualRoot, VirtualStateDir: virtualStateDir})
		if err != nil {
			return nil, nil, err
		}
		return append([]string{self}, reentry(t, "TestWorkspaceReadHelper")...), []string{workspaceReadEnv + "=" + string(body), "TMPDIR=" + tmp}, nil
	}
	t.Cleanup(func() { workspaceReadLaunch = previous })
	return tmp
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestWorkspaceReadHelper(t *testing.T) {
	body := os.Getenv(workspaceReadEnv)
	if body == "" {
		return
	}
	var plan workspaceReadHelperPlan
	if err := json.Unmarshal([]byte(body), &plan); err != nil {
		fmt.Fprintln(os.Stderr, "workspace-read: what this read was given:", err)
		os.Exit(2)
	}
	roleSystemRoot, virtualRoot, virtualStateDir = plan.SystemRoot, plan.VirtualRoot, plan.VirtualStateDir
	if err := WorkspaceRead(plan.Cover, plan.MicroVM, plan.Dir, plan.Issue, time.Duration(plan.BudgetMs)*time.Millisecond, plan.AllHeads, plan.MergedHeads, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	exitHelper(t)
}

type readFixture struct {
	root, clone, ws string
	run             fixturegit.Runner
}

func newReadFixture(t *testing.T, root, home string) readFixture {
	t.Helper()
	run := fixturegit.Isolated(t, home)
	clone, ws := layIssueDisk(t, run, root)
	return readFixture{root: root, clone: clone, ws: ws, run: run}
}

func readWith(ctx context.Context, start procgroup.Starter, dir, issue, home string, budget time.Duration, allHeads bool, mergedHeads []string) (string, bool, []string, error) {
	answer, err := readWithOrigin(ctx, start, dir, home, budget, shimwire.WorkspaceWork{Issue: issue, AllHeads: allHeads, MergedHeads: mergedHeads})
	return answer.Head, answer.Changed, answer.Work, err
}

//nolint:paralleltest // The contained case replaces workspaceReadLaunch.
func TestTheLauncherReadsAChunkedOriginSnapshot(t *testing.T) {
	requireAllHeadsGit(t)
	root := namespaceScratch(t, "")
	f := newReadFixture(t, root, filepath.Join(root, "home"))
	base := f.run.Run(f.clone, "git", "rev-parse", "refs/remotes/origin/main")
	tree := f.run.Run(f.clone, "git", "rev-parse", base+"^{tree}")
	ancestor := f.run.Run(f.clone, "git", "commit-tree", tree, "-p", base, "-m", "ancestor of published work")
	published := f.run.Run(f.clone, "git", "commit-tree", tree, "-p", ancestor, "-m", "published work")
	originTip := f.run.Run(f.clone, "git", "commit-tree", tree, "-p", published, "-m", "published descendant without a local ref")
	local := f.run.Run(f.clone, "git", "commit-tree", tree, "-p", base, "-m", "unpublished work")
	f.run.Run(f.clone, "git", "update-ref", "refs/archive/published", published)
	f.run.Run(f.clone, "git", "update-ref", "refs/archive/local", local)

	for _, contained := range []bool{false, true} {
		t.Run(fmt.Sprintf("contained=%t", contained), func(t *testing.T) {
			var conn *roleConn
			if contained {
				requireRoleNamespaces(t)
				useContainedWorkspaceRead(t)
				conn = newFleetOf(t, Config{Workspace: f.ws}, "tester").role("tester")
			} else {
				conn = newSessionRig(t, Config{Workspace: f.ws}).roleConn
			}
			if !conn.hello.ComparesOrigin {
				t.Fatalf("launcher %s did not advertise origin comparison", conn.hello.LauncherID)
			}
			read := shimwire.WorkspaceWork{ID: "without-origin", Issue: "LEGION-208", TimeoutMs: 120_000, AllHeads: true}
			control, ok := conn.answer(read).(shimwire.WorkspaceWorkResult)
			if !ok || !control.OK || control.OriginCompared || control.Count != 3 || !slices.Contains(control.Commits, ancestor) ||
				!slices.Contains(control.Commits, published) || !slices.Contains(control.Commits, local) {
				t.Fatalf("workspace without origin tips = %+v, want the ancestor %s, published tip %s and unpublished sibling %s", control, ancestor, published, local)
			}

			read.ID = "empty-origin"
			read.OriginTips = []string{}
			empty, ok := conn.answer(read).(shimwire.WorkspaceWorkResult)
			if !ok || !empty.OK || !empty.OriginCompared || empty.Count != 4 || !slices.Contains(empty.Commits, base) ||
				!slices.Contains(empty.Commits, ancestor) || !slices.Contains(empty.Commits, published) || !slices.Contains(empty.Commits, local) {
				t.Fatalf("workspace with a verified empty origin = %+v, want the cached base %s and all three local commits", empty, base)
			}

			read.ID = "invalid-origin"
			read.OriginTips = []string{"--all"}
			refused, ok := conn.answer(read).(shimwire.WorkspaceWorkResult)
			if !ok || refused.OK || refused.ID != read.ID || refused.Error == "" {
				t.Fatalf("workspace read with a non-object ID = %+v, want a refusal", refused)
			}

			read.ID = "with-origin"
			read.OriginTips = []string{originTip, strings.Repeat("f", 64)}
			for i := range 30_000 {
				read.OriginTips = append(read.OriginTips, fmt.Sprintf("%040x", i+1))
			}
			if err := conn.writer.WriteFrame(read); !errors.Is(err, shimwire.ErrLineTooLong) {
				t.Fatalf("send the test snapshot on one line: %v, want it to exceed the line limit", err)
			}
			if err := conn.writer.WriteChunkableFrame(t.Context(), read.ID, read); err != nil {
				t.Fatal(err)
			}
			got, ok := conn.reply().(shimwire.WorkspaceWorkResult)
			wantHeld := []string{base, ancestor, published}
			if !ok || !got.OK || !got.AllHeads || !got.OriginCompared || got.ID != read.ID || got.Changed ||
				got.Count != 1 || !slices.Equal(got.Commits, []string{local}) ||
				!slices.Equal(slices.Sorted(slices.Values(got.OriginHeld)), slices.Sorted(slices.Values(wantHeld))) {
				t.Fatalf("workspace with origin tips = %+v, want only %s as work and %v held by origin", got, local, wantHeld)
			}
		})
	}
}

//nolint:paralleltest // it writes the package variable workspaceReadLaunch.
func TestTheContainedWorkspaceReadKeepsAnUnpublishedHead(t *testing.T) {
	requireAllHeadsGit(t)
	requireRoleNamespaces(t)
	tmp := useContainedWorkspaceRead(t)
	root := namespaceScratch(t, "")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	f := newReadFixture(t, root, home)
	tree := f.run.Run(f.clone, "git", "rev-parse", "refs/remotes/origin/main^{tree}")
	side := f.run.Run(f.clone, "git", "commit-tree", tree, "-m", "unpublished pause work")
	f.run.Run(f.clone, "git", "update-ref", "refs/archive/paused", side)
	conn := newFleetOf(t, Config{Workspace: f.ws}, "tester").role("tester")
	read := func(id string, allHeads bool) shimwire.WorkspaceWorkResult {
		t.Helper()
		reply := conn.answer(shimwire.WorkspaceWork{ID: id, Issue: "LEGION-208", TimeoutMs: 120_000, AllHeads: allHeads})
		got, ok := reply.(shimwire.WorkspaceWorkResult)
		if !ok || got.ID != id {
			t.Fatalf("workspace read %s returned %#v", id, reply)
		}
		return got
	}
	launch := workspaceReadLaunch
	workspaceReadLaunch = func(cover RoleCover, microVM bool, dir, issue string, budget time.Duration, _ bool, mergedHeads []string) ([]string, []string, error) {
		return launch(cover, microVM, dir, issue, budget, false, mergedHeads)
	}
	refused := read("different-scope", true)
	workspaceReadLaunch = launch
	if refused.OK || refused.Error == "" {
		t.Fatalf("ordinary child answer to a pause-held workspace read = %+v, want refusal", refused)
	}
	if got := read("ordinary", false); !got.OK || got.Count != 0 {
		t.Fatalf("ordinary workspace read = %+v, want no working-copy changes", got)
	}
	if got := read("pause", true); !got.OK || got.Count != 1 || len(got.Commits) != 1 || got.Commits[0] != side {
		t.Fatalf("pause-held workspace read = %+v, want unpublished commit %s", got, side)
	}
	if left, err := filepath.Glob(filepath.Join(tmp, "legion-workspace-read-*")); err != nil || len(left) != 0 {
		t.Errorf("the reads left their homes %v (%v) in their TMPDIR", left, err)
	}
}

//nolint:paralleltest // it writes the package variable workspaceReadLaunch.
func TestTheContainedWorkspaceReadLeavesOutTheMergedHeads(t *testing.T) {
	requireAllHeadsGit(t)
	requireRoleNamespaces(t)
	useContainedWorkspaceRead(t)
	root := namespaceScratch(t, "")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	f := newReadFixture(t, root, home)
	merged := squashMergedHead(t, f.run, f.root, f.ws)
	conn := newFleetOf(t, Config{Workspace: f.ws}, "tester").role("tester")
	read := func(id string, allHeads bool, mergedHeads ...string) shimwire.WorkspaceWorkResult {
		t.Helper()
		reply := conn.answer(shimwire.WorkspaceWork{ID: id, Issue: "LEGION-208", TimeoutMs: 120_000, AllHeads: allHeads, MergedHeads: mergedHeads})
		got, ok := reply.(shimwire.WorkspaceWorkResult)
		if !ok || got.ID != id || !got.OK || got.AllHeads != allHeads {
			t.Fatalf("workspace read %s returned %#v, want a read of scope allHeads=%t", id, reply, allHeads)
		}
		return got
	}
	for _, allHeads := range []bool{false, true} {
		if got := read(fmt.Sprintf("no-head-%t", allHeads), allHeads); got.Changed || len(got.Commits) != 1 || got.Commits[0] != merged {
			t.Errorf("read of scope allHeads=%t given no merged head = %+v, want the merged head %s counted", allHeads, got, merged)
		}
		if got := read(fmt.Sprintf("merged-head-%t", allHeads), allHeads, merged); got.Changed || got.Count != 0 {
			t.Errorf("read of scope allHeads=%t given the merged head %s = %+v, want no work", allHeads, merged, got)
		}
	}
	launch := workspaceReadLaunch
	workspaceReadLaunch = func(cover RoleCover, microVM bool, dir, issue string, budget time.Duration, allHeads bool, _ []string) ([]string, []string, error) {
		return launch(cover, microVM, dir, issue, budget, allHeads, nil)
	}
	dropped := read("dropped-heads", true, merged)
	workspaceReadLaunch = launch
	if dropped.Count != 1 || len(dropped.Commits) != 1 || dropped.Commits[0] != merged {
		t.Fatalf("all-head read whose command line dropped the merged head %s = %+v, want the head counted, as a launcher that does not pass the heads on reads it", merged, dropped)
	}
}

func TestTheLauncherReadsTheWorkspaceItRunsIn(t *testing.T) {
	requireRoleNamespaces(t)
	for _, tool := range []string{"git", "jj"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("this row drives the real %s, which the worker image and CI both install: %v", tool, err)
		}
	}
	useContainedWorkspaceRead(t)
	root := namespaceScratch(t, "")
	home := filepath.Join(root, "home")
	bin := filepath.Join(root, "bin")
	for _, dir := range []string{home, bin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	marker := func(name string) (program, left string) {
		left = filepath.Join(root, name+"-ran")
		program = filepath.Join(root, name+".sh")
		if err := testexec.WriteFile(program, []byte("#!/bin/sh\ntouch '"+left+"'\ncat >/dev/null\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return program, left
	}
	signer, signed := marker("sign")
	watchmanScript, watched := marker("watchman")
	if err := os.Rename(watchmanScript, filepath.Join(bin, "watchman")); err != nil {
		t.Fatal(err)
	}
	okSigner := filepath.Join(root, "ok-sign.sh")
	if err := testexec.WriteFile(okSigner, []byte("#!/bin/sh\ncat >/dev/null\nprintf -- '-----BEGIN PGP SIGNATURE-----\\nfixture\\n-----END PGP SIGNATURE-----\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, entry := range fixtureenv.Home(home) {
		key, value, _ := strings.Cut(entry, "=")
		t.Setenv(key, value)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	fixture := newReadFixture(t, root, home)
	run, clone, ws := fixture.run, fixture.clone, fixture.ws
	run.Run(ws, "jj", "--config=signing.backend=gpg", "--config=signing.backends.gpg.program="+okSigner, "sign", "-r", "@", "-R", ws)

	for _, setting := range [][2]string{
		{"signing.behavior", "force"}, {"signing.backend", "gpg"}, {"signing.backends.gpg.program", signer},
		{"template-aliases.empty", `if(self.signature(), self.signature().status() == "good", self.empty())`},
		{"revset-aliases.'working_copies()'", "none()"},
		{"fsmonitor.backend", "watchman"},
	} {
		run.Run(ws, "jj", "config", "set", "--repo", setting[0], setting[1], "-R", ws)
	}
	ran := func() {
		t.Helper()
		for _, left := range []string{signed, watched} {
			if _, err := os.Stat(left); err == nil {
				t.Fatalf("the launcher's read ran %s, which the repository's configuration names", strings.TrimSuffix(filepath.Base(left), "-ran"))
			}
		}
	}

	conn := newFleetOf(t, Config{Workspace: ws}, "tester").role("tester")
	if !conn.hello.ReadsWorkspace {
		t.Fatalf("hello = %#v, want it to say the launcher reads a workspace", conn.hello)
	}
	answer := func(id string) shimwire.WorkspaceWorkResult {
		t.Helper()
		got, ok := conn.answer(shimwire.WorkspaceWork{ID: id, Issue: "LEGION-208", TimeoutMs: 120_000}).(shimwire.WorkspaceWorkResult)
		if !ok || got.ID != id {
			t.Fatalf("the launcher answered %#v, want the result of %s", got, id)
		}
		return got
	}
	read := func(id string) shimwire.WorkspaceWorkResult {
		t.Helper()
		got := answer(id)
		if !got.OK {
			t.Fatalf("the launcher refused read %s: %s", id, got.Error)
		}
		ran()
		return got
	}

	if clean := read("clean"); clean.Count != 0 || clean.Changed || clean.Head == "" {
		t.Fatalf("the read of a clean workspace = %+v, want its working copy and no work", clean)
	}
	if err := os.WriteFile(filepath.Join(ws, "work.txt"), []byte("work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	changed := read("changed")
	if !changed.Changed || changed.Count != 1 || len(changed.Commits) != 1 || changed.Commits[0] != changed.Head {
		t.Fatalf("the read of a workspace with a change = %+v, want the changed working copy counted as the one work commit", changed)
	}

	legacy := []string{filepath.Join(clone, ".jj", "repo", "config.toml"), filepath.Join(ws, ".jj", "workspace-config.toml")}
	for _, id := range []string{filepath.Join(clone, ".jj", "repo", "config-id"), filepath.Join(ws, ".jj", "workspace-config-id")} {
		if err := os.Remove(id); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("delete the id file %s, as a role could: %v", id, err)
		}
	}
	for _, file := range legacy {
		if err := os.WriteFile(file, []byte("[signing]\nbehavior = \"force\"\nbackend = \"gpg\"\nbackends.gpg.program = \""+signer+"\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ws, "more.txt"), []byte("more\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if again := read("legacy-config"); !again.Changed || again.Count != 1 {
		t.Fatalf("the read of a workspace that held legacy configuration files = %+v, want the changed working copy counted", again)
	}
	for _, file := range legacy {
		if _, err := os.Lstat(file); err == nil {
			t.Fatalf("the legacy configuration file %s is still there after the read, want it removed before jj ran", file)
		}
	}

	if err := os.WriteFile(filepath.Join(ws, ".jj", "repo"), []byte(filepath.Join(root, "another-repository")), 0o644); err != nil {
		t.Fatal(err)
	}
	if refused := answer("another-repository"); refused.OK || !strings.Contains(refused.Error, "refusing to run jj") {
		t.Fatalf("the read of a workspace whose .jj/repo names another repository = %+v, want it refused by the workspace guards", refused)
	}
	ran()
}

func TestTheLauncherReadsAFallbackPodsCheckoutThroughItsWorkspaceLink(t *testing.T) {
	requireRoleNamespaces(t)
	useContainedWorkspaceRead(t)
	root := namespaceScratch(t, "")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	f := newReadFixture(t, root, home)
	useVirtualPaths(t, filepath.Join(root, "vws", "workspaces"), filepath.Join(root, "state"))
	link := linkFallback(t, f.ws, f.ws)
	rel, err := filepath.Rel(virtualStateDir, f.clone)
	if err != nil || !filepath.IsLocal(rel) {
		t.Fatalf("the fixture's clone %s is not under %s: %v", f.clone, virtualStateDir, err)
	}
	derived := filepath.Join(filepath.Dir(virtualRoot), rel)
	if err := os.MkdirAll(filepath.Dir(derived), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.clone, derived); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.ws, "work.txt"), []byte("work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	conn := newFleetOf(t, Config{Workspace: link}, "tester").role("tester")
	read := func(id string) shimwire.WorkspaceWorkResult {
		t.Helper()
		got, ok := conn.answer(shimwire.WorkspaceWork{ID: id, Issue: "LEGION-208", TimeoutMs: 120_000}).(shimwire.WorkspaceWorkResult)
		if !ok || got.ID != id {
			t.Fatalf("the launcher answered %#v, want the result of %s", got, id)
		}
		return got
	}
	if got := read("fallback"); !got.OK || !got.Changed || got.Count != 1 {
		t.Fatalf("the read through the fallback's link %s = %+v, want the checkout's changed working copy counted", link, got)
	}

	elsewhere := filepath.Join(root, "elsewhere")
	if err := os.Symlink(f.ws, elsewhere); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(f.ws), "legion-209")
	for _, target := range []string{elsewhere, other} {
		linkFallback(t, f.ws, target)
		if got := read("linked-to-" + filepath.Base(target)); got.OK || !strings.Contains(got.Error, link+" is a symlink") {
			t.Errorf("the read through %s linked to %s = %+v, want it refused by the workspace guards as a link", link, target, got)
		}
	}
}

func TestAFallbackReadPreservesEditsAndPrivateRevsets(t *testing.T) {
	requireAllHeadsGit(t)
	for _, allHeads := range []bool{false, true} {
		t.Run(fmt.Sprintf("allHeads=%t", allHeads), func(t *testing.T) {
			root := namespaceScratch(t, "")
			home := filepath.Join(root, "home")
			if err := os.MkdirAll(home, 0o755); err != nil {
				t.Fatal(err)
			}
			f := newReadFixture(t, root, home)
			useVirtualPaths(t, filepath.Join(root, "vws", "workspaces"), filepath.Join(root, "state"))
			link := linkFallback(t, f.ws, f.ws)
			rel, err := filepath.Rel(virtualStateDir, f.clone)
			if err != nil || !filepath.IsLocal(rel) {
				t.Fatalf("clone layout: %s, %v", rel, err)
			}
			derived := filepath.Join(filepath.Dir(virtualRoot), rel)
			if err := os.MkdirAll(filepath.Dir(derived), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(f.clone, derived); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.ws, "edit.txt"), []byte("unrecorded fallback work\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := guardRead(link); err == nil || !strings.Contains(err.Error(), link+" is a symlink") {
				t.Fatalf("unadapted guard control: %v, want the virtual link refused as a symlink", err)
			}
			readHome := t.TempDir()
			var files []string
			start := func(cmd *exec.Cmd) (func(), error) {
				if i := slices.Index(cmd.Args, "--config-file"); i >= 0 {
					path := cmd.Args[i+1]
					info, err := os.Stat(path)
					if err != nil {
						return nil, err
					}
					if filepath.Dir(path) != readHome || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
						return nil, fmt.Errorf("unsafe revset file %s: %v", path, info.Mode())
					}
					files = append(files, path)
				}
				return procgroup.NoReaper(cmd)
			}
			_, changed, work, err := readWith(t.Context(), start, link, "LEGION-208", readHome, time.Minute, allHeads, nil)
			if err != nil {
				t.Fatal(err)
			}
			head := f.run.Run(f.ws, "jj", "log", "-R", f.ws, "--ignore-working-copy", "-r", "@", "--no-graph", "-T", "commit_id")
			if !changed || len(work) != 1 || work[0] != head {
				t.Fatalf("fallback release: changed=%t work=%v, want the fallback edit %s", changed, work, head)
			}
			if len(files) == 0 {
				t.Fatal("no private revsets exercised")
			}
			for _, path := range files {
				if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("revset file remains: %s (%v)", path, err)
				}
			}
			other := filepath.Join(filepath.Dir(f.ws), "legion-209")
			linkFallback(t, f.ws, other)
			if _, _, _, err := readWith(t.Context(), start, link, "LEGION-208", readHome, time.Minute, allHeads, nil); err == nil || !strings.Contains(err.Error(), link+" is a symlink") {
				t.Fatalf("foreign fallback target: %v, want the link refused as a symlink", err)
			}

		})
	}
}

func TestTheLaunchersWorkspaceReadReachesNoLauncherToken(t *testing.T) {
	requireRoleNamespaces(t)
	useContainedWorkspaceRead(t)
	root := namespaceScratch(t, "")
	fixture := newReadFixture(t, root, filepath.Join(root, "home"))
	fleet := newFleetOf(t, Config{Workspace: fixture.ws}, "tester")
	token := filepath.Join(fleet.rolesDir, "tester", RoleLauncherDir, LauncherTokenFile)
	reviews, err := workspace.ReviewRootOf(fixture.ws)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(reviews, 0o755); err != nil {
		t.Fatal(err)
	}
	planted := filepath.Join(reviews, "planted")
	bin, reach := filepath.Join(root, "bin"), filepath.Join(root, "reach")
	standIn := filepath.Join(bin, "jj")
	script := "#!/bin/sh\n{\n  echo \"uid $(id -u)\"\n" +
		"  if cat '" + token + "' >/dev/null 2>&1; then echo 'read the token'; fi\n" +
		"  if echo planted > '" + planted + "' 2>/dev/null; then echo 'wrote under the reviews directory'; fi\n" +
		"  if umount '" + fleet.rolesDir + "' 2>/dev/null; then echo 'unmounted the cover'; fi\n" +
		"  if cat '" + token + "' >/dev/null 2>&1; then echo 'read the token after'; fi\n" +
		"} >> '" + reach + "'\nexit 1\n"
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(standIn, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	reached := func(what string) string {
		t.Helper()
		body, err := os.ReadFile(reach)
		if err != nil {
			t.Fatalf("%s: the stand-in jj wrote nothing (%v), so this row read nothing", what, err)
		}
		if err := os.Remove(reach); err != nil {
			t.Fatal(err)
		}
		return string(body)
	}

	got, ok := fleet.role("tester").answer(shimwire.WorkspaceWork{ID: "planted", Issue: "LEGION-208", TimeoutMs: 120_000}).(shimwire.WorkspaceWorkResult)
	if !ok || got.OK {
		t.Fatalf("the read whose jj is the stand-in answered %#v, want a read refused at jj's failure", got)
	}
	contained := reached("the contained read")
	if !strings.Contains(contained, "uid "+fmt.Sprint(roleUID)) {
		t.Errorf("the stand-in ran as %q in the contained read, want the role's own user %d", contained, roleUID)
	}
	for _, never := range []string{"read the token", "unmounted the cover"} {
		if strings.Contains(contained, never) {
			t.Errorf("in the contained read the stand-in jj %s:\n%s", never, contained)
		}
	}
	if _, err := os.Stat(planted); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the contained read's stand-in wrote %s on the volume (%v), want its write left on the read's own cover", planted, err)
	}

	home := filepath.Join(root, "control-home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := readWith(context.Background(), procgroup.NoReaper, fixture.ws, "LEGION-208", home, time.Minute, false, nil); err == nil {
		t.Fatal("control: the in-launcher read whose jj is the stand-in answered, want it refused at jj's failure")
	}
	control := reached("the in-launcher read")
	if !strings.Contains(control, "read the token") {
		t.Fatalf("control: the stand-in run in the launcher's own namespace reached %q, want the token read, so this row could not see the reach", control)
	}
	if _, err := os.Stat(planted); err != nil {
		t.Fatalf("control: the in-launcher read's stand-in left no %s (%v), so this row could not see a write to the reviews directory", planted, err)
	}
}

func TestAMicroVMLaunchersWorkspaceReadEndsEveryProcessItStarted(t *testing.T) {
	if !inMicroVMStage(t) {
		return
	}
	for _, tool := range []string{"git", "jj", "setsid"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("this row drives the real %s, which the worker image and CI both install: %v", tool, err)
		}
	}
	useContainedWorkspaceRead(t)
	root := namespaceScratch(t, "")
	fixture := newReadFixture(t, root, filepath.Join(root, "home"))
	cover := coverUnder(t, filepath.Join(root, "cover"))
	read := func() (string, bool, []string, error) {
		answer, err := workspaceReadInNamespace(context.Background(), &pidGuard{}, true, cover, fixture.ws, shimwire.WorkspaceWork{Issue: "LEGION-208"}, time.Minute)
		return answer.Head, answer.Changed, answer.Work, err
	}
	if head, changed, work, err := read(); err != nil || head == "" || changed || len(work) != 0 {
		t.Fatalf("a microVM pod's read of a clean workspace = %q, %v, %q, %v; want its working copy and no work", head, changed, work, err)
	}

	token := filepath.Join(cover.RolesDir, "tester", RoleLauncherDir, LauncherTokenFile)
	if err := os.MkdirAll(filepath.Dir(token), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(token, []byte("launcher-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin, reach, started := filepath.Join(root, "bin"), filepath.Join(root, "reach"), filepath.Join(root, "started")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n{\n  echo \"uid $(id -u)\"\n" +
		"  if cat '" + token + "' >/dev/null 2>&1; then echo 'read the token'; fi\n" +
		"  if cat '/proc/1/root" + token + "' >/dev/null 2>&1; then echo 'read the token through /proc/1/root'; fi\n" +
		"} >> '" + reach + "'\n" +
		"setsid sleep 300 </dev/null >/dev/null 2>&1 &\necho $! > '" + started + "'\nexit 1\n"
	if err := testexec.WriteFile(filepath.Join(bin, "jj"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, _, _, refused := read()
	if refused == nil {
		t.Fatal("the read whose jj is the stand-in answered, want it refused at jj's failure")
	}
	if strings.Contains(refused.Error(), "end the processes the workspace read left") {
		t.Errorf("the read was refused at the sweep of its user namespace, want it refused at jj's failure alone: %v", refused)
	}
	reached, err := os.ReadFile(reach)
	if err != nil {
		t.Fatalf("the stand-in jj wrote nothing (%v), so this row read nothing", err)
	}
	if !strings.Contains(string(reached), "uid "+fmt.Sprint(roleUID)) {
		t.Errorf("the stand-in ran as %q, want the role's own user %d", reached, roleUID)
	}
	if strings.Contains(string(reached), "read the token") {
		t.Errorf("in a microVM pod's read the stand-in jj reached the launcher token:\n%s", reached)
	}
	body, err := os.ReadFile(started)
	if err != nil {
		t.Fatalf("the stand-in jj wrote no pid (%v), so this row started nothing to end", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(body)))
	if err != nil {
		t.Fatalf("the stand-in jj wrote %q, want a pid: %v", body, err)
	}
	if state, _, _, ok := statStateParentAndGroup("/proc", pid); ok && state != "Z" && state != "X" {
		t.Errorf("the process %d the read's jj started is still %s after the read answered (%v), want it ended by the launcher's sweep of the read's user namespace", pid, state, refused)
	}
}

func TestTheLauncherReadCountsAnUnrecordedEditInATasksWorkingCopy(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"git", "jj"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("this row drives the real %s, which the worker image and CI both install: %v", tool, err)
		}
	}
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	signed, signer := filepath.Join(root, "sign-ran"), filepath.Join(root, "sign.sh")
	if err := testexec.WriteFile(signer, []byte("#!/bin/sh\ntouch '"+signed+"'\ncat >/dev/null\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := newReadFixture(t, root, home)
	run, clone, ws := f.run, f.clone, f.ws
	task := filepath.Join(filepath.Dir(ws), "legion-208.d")
	run.Run(clone, "jj", "workspace", "add", task, "--name", "legion-208.d", "--revision", "main", "-R", clone)

	g := newSessionRig(t, Config{Workspace: ws})
	answer := func(id string) shimwire.WorkspaceWorkResult {
		t.Helper()
		got, ok := g.roleConn.answer(shimwire.WorkspaceWork{ID: id, Issue: "LEGION-208", TimeoutMs: 120_000}).(shimwire.WorkspaceWorkResult)
		if !ok || got.ID != id {
			t.Fatalf("the launcher answered %#v, want the result of %s", got, id)
		}
		if _, err := os.Stat(signed); err == nil {
			t.Fatal("the launcher's read ran the signing program a task's working copy's configuration names")
		}
		return got
	}

	if clean := answer("clean"); !clean.OK || clean.Count != 0 || clean.Changed {
		t.Fatalf("the read with a clean task working copy = %+v, want no work", clean)
	}
	if err := os.WriteFile(filepath.Join(task, "task-edit.txt"), []byte("the task's edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(task, ".jj", "workspace-config.toml")
	if err := os.WriteFile(legacy, []byte("[signing]\nbehavior = \"force\"\nbackend = \"gpg\"\nbackends.gpg.program = \""+signer+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	edited := answer("edited")
	if !edited.OK {
		t.Fatalf("the launcher refused the read of a task's edit: %s", edited.Error)
	}
	head := run.Run(task, "jj", "log", "-R", task, "--ignore-working-copy", "-r", "@", "--no-graph", "-T", "commit_id")
	if edited.Changed || edited.Count != 1 || len(edited.Commits) != 1 || edited.Commits[0] != head {
		t.Fatalf("the read answered %+v after an edit no jj recorded in the working copy of legion/LEGION-208.d, want that working copy's one commit %s counted and the issue's own unchanged", edited, head)
	}
	if _, err := os.Lstat(legacy); err == nil {
		t.Fatalf("the legacy configuration file %s is still there after the read, want it removed before jj ran in the task's working copy", legacy)
	}

	if err := os.WriteFile(filepath.Join(task, ".jj", "repo"), []byte(filepath.Join(root, "another-repository")), 0o644); err != nil {
		t.Fatal(err)
	}
	if refused := answer("another-repository"); refused.OK || !strings.Contains(refused.Error, "refusing to run jj") {
		t.Fatalf("the read with a task working copy whose .jj/repo names another repository = %+v, want it refused by the workspace guards", refused)
	}
}
