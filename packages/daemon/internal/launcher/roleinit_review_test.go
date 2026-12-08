//go:build linux

package launcher

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// reviewStageEnv carries TestReviewStageHelper's plan, and reviewAgentEnv the label and reviews
// directory TestReviewAgentHelper reports on. Each is a test input fixtureenv.Guard keeps.
const (
	reviewStageEnv = "LEGION_TEST_REVIEW_STAGE"
	reviewAgentEnv = "LEGION_TEST_REVIEW_AGENT"
)

// reviewStagePlan is the stage's input: this test binary, the directory it mounts its layout on,
// and the PATH whose git role-init and the agents run.
type reviewStagePlan struct{ Self, Mount, Path string }

// A reviewer is told the issue workspace (LEGION_WORKSPACE), as every role of the pod is, and its
// shim starts in the reviewer's own start directory (reviewerStartDir) rather than in that
// workspace, so nothing the workspace holds is in the directories its agent discovers project
// configuration in. The workspace holds a benign project setting (.omp/config.yml): the reviewer's
// start directory and its ancestors hold none, and the control is the tester and the implementer,
// which start in the workspace and do see it. The reviewer starts though it is the first role on
// the volume and no shim has yet made the TMPDIR on the volume that every role is told. The
// reviewer reads each recorded head through the workspace it is told, even after another role
// moves the local branch; a missing commit stops role initialization before its shim starts.
// Successful preparation logs the verified head and base, while a refused preparation logs no
// success. A retired review clone an earlier build kept on the volume stays there, and no role,
// the reviewer included, sees it or writes through its cover to the volume. The implementer's
// checkout does not move.
func TestAReviewerRoleReadsTheRecordedHeadInTheIssueWorkspace(t *testing.T) {
	requireRoleNamespaces(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The git itself, never a wrapper of this machine's in front of it: role-init takes the first
	// compiled one on PATH, and a shim that runs another tool from its own home finds none under
	// the role's.
	path := []string{"/usr/bin", "/bin"}
	found, _ := lookpath.Others(os.Getenv("PATH"), "git", "")
	for _, candidate := range found {
		if _, compiled, err := lookpath.Kind(candidate.Path); err == nil && compiled && !strings.Contains(candidate.Path, "/shims/") {
			path = append([]string{filepath.Dir(candidate.Path)}, path...)
			break
		}
	}
	plan, err := json.Marshal(reviewStagePlan{Self: self, Mount: stageMountPoint(t), Path: strings.Join(path, ":")})
	if err != nil {
		t.Fatal(err)
	}
	stage := exec.Command(self, "-test.run=^TestReviewStageHelper$")
	stage.Env = append(os.Environ(), reviewStageEnv+"="+string(plan))
	stage.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWNET,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	output, err := stage.CombinedOutput()
	if err != nil {
		t.Fatalf("the stage: %v\n%s", err, output)
	}
	report := reported(string(output))
	for _, want := range []struct{ key, value, why string }{
		{"stage tmpdir-before", "absent", "nothing made the roles' TMPDIR on the volume before the reviewer, the first role, started"},
		{"stage reviewer status", "0", "the reviewer starts"},
		{"agent-reviewer pwd", reviewerStartDir(), "the reviewer starts in its own start directory"},
		{"agent-reviewer workspace", report["stage workspace"], "the reviewer is told the issue workspace"},
		{"agent-reviewer project-config", "none", "no directory the reviewer's agent discovers project configuration in holds the workspace's"},
		{"agent-reviewer reviews", "0", "the reviewer sees no retired review clone"},
		{"agent-reviewer planted", "written", "what the reviewer writes there lands on its own cover"},
		{"stage reviewer-planted", "absent", "what the reviewer writes there never reaches the volume"},
		{"agent-reviewer file", `"base\nfirst\n"`, "the first reviewer reads the pinned file"},
		{"stage reviewer2 status", "0", "the next reviewer starts"},
		{"agent-reviewer2 pwd", reviewerStartDir(), "the next reviewer starts in the same start directory"},
		{"agent-reviewer2 file", `"base\nfirst\nsecond\n"`, "the next reviewer reads the newer pinned file"},
		{"agent-reviewer2 reviews", "0", "the next reviewer sees no retired review clone"},
		{"stage reviewer3 status", "none", "a missing review commit stops the launch"},
		{"stage review-kept", "present", "the retired review clone stays on the volume, under every role's cover"},
		{"stage checkout", report["stage first"], "the implementer's checkout does not move"},
	} {
		if got, ok := report[want.key]; !ok || got != want.value || got == "" {
			t.Errorf("%s = %q, want %q: %s\n%s", want.key, got, want.value, want.why, output)
		}
	}
	if pwd, ran := report["agent-reviewer3 pwd"]; ran {
		t.Errorf("the reviewer's shim ran in %s at a head the shared clone does not hold\n%s", pwd, output)
	}
	for _, start := range []struct{ name, head string }{{"first", report["stage first"]}, {"second", report["stage second"]}} {
		want := "role-init: recorded review commits verified in " + report["stage workspace"] + ": head " + start.head + ", base " + report["stage base"] + "\n"
		if start.head == "" || !strings.Contains(string(output), want) {
			t.Errorf("the %s start logged no verified launch commits %q\n%s", start.name, want, output)
		}
	}
	if third := report["stage third"]; third == "" || strings.Contains(string(output), ": head "+third+", base ") {
		t.Errorf("the refused start logged a verified head %q\n%s", third, output)
	}
	for _, role := range []string{"tester", "implementer"} {
		for _, want := range []struct{ key, value, why string }{
			{"stage " + role + " status", "0", "the role's role-init covered the reviews directory and ran its shim"},
			{"agent-" + role + " pwd", report["stage workspace"], "every other role starts in the issue's workspace"},
			{"agent-" + role + " workspace", report["stage workspace"], "every other role is told the issue's workspace"},
			{"agent-" + role + " project-config", filepath.Join(report["stage workspace"], ".omp"), "control: a role that starts in the workspace sees its project setting"},
			{"agent-" + role + " reviews", "0", "no other role sees a retired review clone"},
			{"agent-" + role + " planted", "written", "what another role writes there lands on its own cover"},
			{"stage " + role + "-planted", "absent", "what another role writes there never reaches the volume"},
		} {
			if got, ok := report[want.key]; !ok || got != want.value || got == "" {
				t.Errorf("%s = %q, want %q: %s\n%s", want.key, got, want.value, want.why, output)
			}
		}
	}
}

// TestReviewStageHelper is the issue pod's roles container: a roles directory, a fixed root and a
// home on a memory filesystem of its own, and an issue volume whose shared clone holds the
// issue's branch at origin and whose workspace is the issue's. It runs the reviewer's role-init
// twice, the branch moving between them, then the tester's, and reports what it can see.
func TestReviewStageHelper(t *testing.T) {
	encoded := os.Getenv(reviewStageEnv)
	if encoded == "" {
		return
	}
	var plan reviewStagePlan
	if err := json.Unmarshal([]byte(encoded), &plan); err != nil {
		fmt.Println("stage error:", err)
		os.Exit(2)
	}
	if err := runReviewStage(t, plan); err != nil {
		fmt.Println("stage error:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

func runReviewStage(t *testing.T, plan reviewStagePlan) error {
	if err := privateMounts(); err != nil {
		return err
	}
	// The test binary is read before the stage's own filesystem goes over the mount point, which
	// may hold the directory `go test` built it in.
	body, err := os.ReadFile(plan.Self)
	if err != nil {
		return err
	}
	if err := mountTmpfs(plan.Mount, "size=256m"); err != nil {
		return err
	}
	self := filepath.Join(plan.Mount, "launcher.test")
	if err := execfile.Write(self, body, 0o755); err != nil {
		return err
	}
	rolesDir, fixedRoot := filepath.Join(plan.Mount, "roles"), filepath.Join(plan.Mount, "fixed")
	home, homeMounts := filepath.Join(plan.Mount, "home"), filepath.Join(plan.Mount, "home-mounts")
	for _, dir := range []string{home, homeMounts} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	for _, name := range []string{RoleGHDir, RolePrivateDir, RoleStateDir, RoleAgentSecretsDir} {
		if err := os.MkdirAll(filepath.Join(fixedRoot, name), 0o755); err != nil {
			return err
		}
	}
	for _, role := range []string{"reviewer", "tester", "implementer"} {
		for _, name := range []string{RoleLauncherDir, RoleGHDir, RoleStateDir, filepath.Join(RolePrivateDir, "g1")} {
			if err := os.MkdirAll(filepath.Join(rolesDir, role, name), 0o755); err != nil {
				return err
			}
		}
	}
	// The issue's volume: the shared clone of origin standing on the issue's branch, and the
	// issue's workspace, where provisioning puts both.
	state := filepath.Join(plan.Mount, "legion")
	repo := ghrepo.MustParse("acme/widgets")
	located, err := workspace.Location(state, repo, "ACME-1")
	if err != nil {
		return err
	}
	review, err := workspace.ReviewLocation(state, repo, "ACME-1")
	if err != nil {
		return err
	}
	env := append(os.Environ(), "PATH="+plan.Path, "HOME="+filepath.Join(plan.Mount, "stage-home"), "TMPDIR=/tmp",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=file",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.test", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.test")
	gitPath, found := lookpath.On(plan.Path, "git")
	if !found {
		return fmt.Errorf("no git on %s", plan.Path)
	}
	runner := fixturegit.Runner{TB: t, Env: env}
	git := func(dir string, args ...string) (string, error) {
		if args[0] == "git" {
			args = args[1:]
		}
		out, err := runner.Try(dir, append([]string{gitPath}, args...)...)
		if err != nil {
			return "", fmt.Errorf("git %v in %s: %v: %s", args, dir, err, out)
		}
		return strings.TrimSpace(out), nil
	}
	origin := filepath.Join(plan.Mount, "origin")
	commit := func(body, message string) (string, error) {
		if err := os.WriteFile(filepath.Join(origin, "notes.txt"), []byte(body), 0o644); err != nil {
			return "", err
		}
		for _, args := range [][]string{{"add", "--all"}, {"commit", "--quiet", "--message", message}} {
			if _, err := git(origin, args...); err != nil {
				return "", err
			}
		}
		return git(origin, "rev-parse", "HEAD")
	}
	if err := os.MkdirAll(origin, 0o755); err != nil {
		return err
	}
	if _, err := git(origin, fixturegit.InitWorkTree("", "main")...); err != nil {
		return err
	}
	base, err := commit("base\n", "base")
	if err != nil {
		return err
	}
	if _, err := git(origin, "checkout", "--quiet", "-b", workspace.Bookmark("ACME-1")); err != nil {
		return err
	}
	first, err := commit("base\nfirst\n", "first")
	if err != nil {
		return err
	}
	if _, err := git(plan.Mount, "clone", "--quiet", "--branch", workspace.Bookmark("ACME-1"), origin, located.Clone); err != nil {
		return err
	}
	if _, err := git(located.Clone, "worktree", "add", "--detach", located.Dir, first); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(located.Dir, "notes.txt"), []byte("uncommitted\n"), 0o600); err != nil {
		return err
	}
	// A benign project setting in the workspace: a directory that holds it is one an agent started
	// there would read it from.
	if err := os.MkdirAll(filepath.Join(located.Dir, ".omp"), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(located.Dir, ".omp", "config.yml"), []byte("# a project setting of the issue workspace\n"), 0o644); err != nil {
		return err
	}
	// Each reviewer generation is told the TMPDIR the runtime tells a pod's roles, on the issue's
	// volume (sandbox.roleEnvironment's scratch). Nothing makes it before the reviewer, the first
	// role, starts: a cold issue pod has not run the shim that creates it.
	tmp := filepath.Join(state, "scratch", "tmp")
	fmt.Printf("stage workspace=%s\nstage base=%s\nstage first=%s\nstage tmpdir-before=%s\n", located.Dir, base, first, presence(tmp))
	// A clone an earlier build kept for the reviewer on the issue's volume, before any role starts.
	if err := os.MkdirAll(filepath.Join(review, ".jj"), 0o755); err != nil {
		return err
	}

	roleInitLaunch = roleInitHelperLaunch(t, self)
	cover := RoleCover{RolesDir: rolesDir, Home: home, HomeMounts: homeMounts, FixedRoot: fixedRoot}
	generation := func(role, label, workspaceDir, head string) error {
		roleEnv := append(slices.Clip(env), "LEGION_WORKSPACE="+workspaceDir, "LEGION_ISSUE=ACME-1",
			reviewAgentEnv+"="+label+" "+workspace.ReviewRoot(state))
		if head != "" {
			roleEnv = append(roleEnv, workspace.ReviewHeadEnv+"="+head, workspace.ReviewBaseEnv+"="+base, "TMPDIR="+tmp)
		}
		process, err := newRoleProcess(RoleInitConfig{
			RoleCover: cover, Role: role, Generation: 1,
			Argv: []string{self, "-test.run=^TestReviewAgentHelper$"},
		}, roleEnv, os.Stdout, os.Stdout)
		if err != nil {
			return err
		}
		if err := process.start(); err != nil {
			return err
		}
		status, _ := io.ReadAll(process.status)
		_ = process.status.Close()
		_ = process.cmd.Wait()
		reportedStatus := "none"
		if parsed := parseStatus(status); parsed != nil {
			reportedStatus = strconv.Itoa(parsed.ExitStatus())
		}
		fmt.Printf("stage %s status=%s\n", strings.TrimPrefix(label, "agent-"), reportedStatus)
		fmt.Printf("stage %s-planted=%s\n", strings.TrimPrefix(label, "agent-"), presence(filepath.Join(workspace.ReviewRoot(state), "planted-by-"+label)))
		return nil
	}
	if err := generation("reviewer", "agent-reviewer", located.Dir, first); err != nil {
		return err
	}
	second, err := commit("base\nfirst\nsecond\n", "second")
	if err != nil {
		return err
	}
	fmt.Printf("stage second=%s\n", second)
	if _, err := git(located.Clone, "fetch", "--quiet", "origin"); err != nil {
		return err
	}
	// Another role moves the shared clone's record of the issue's branch back to the first head.
	if _, err := git(located.Clone, "update-ref", "refs/remotes/origin/"+workspace.Bookmark("ACME-1"), first); err != nil {
		return err
	}
	if err := generation("reviewer", "agent-reviewer2", located.Dir, second); err != nil {
		return err
	}
	// The branch moves at origin again, and the shared clone does not fetch it.
	third, err := commit("base\nfirst\nsecond\nthird\n", "third")
	if err != nil {
		return err
	}
	fmt.Printf("stage third=%s\n", third)
	if err := generation("reviewer", "agent-reviewer3", located.Dir, third); err != nil {
		return err
	}
	for _, role := range []string{"tester", "implementer"} {
		if err := generation(role, "agent-"+role, located.Dir, ""); err != nil {
			return err
		}
	}
	fmt.Printf("stage review-kept=%s\n", presence(filepath.Join(review, ".jj")))
	checkout, err := git(located.Dir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	fmt.Printf("stage checkout=%s\n", checkout)
	return nil
}

// TestReviewAgentHelper is a role's shim in the review stage: it reports the directory it starts
// in, the workspace it is told, the nearest project configuration directory (.omp) at or above
// that start directory, the pinned file the reviewer reads through that workspace, how many
// entries the reviews directory shows it, and whether it could write there.
func TestReviewAgentHelper(t *testing.T) {
	label, reviews, ok := strings.Cut(os.Getenv(reviewAgentEnv), " ")
	if !ok {
		return
	}
	cwd, err := os.Getwd()
	fmt.Printf("%s pwd=%s\n", label, cwd)
	if err != nil {
		fmt.Printf("%s pwd-error=%v\n", label, err)
	}
	told := os.Getenv("LEGION_WORKSPACE")
	fmt.Printf("%s workspace=%s\n", label, told)
	fmt.Printf("%s project-config=%s\n", label, nearestProjectConfig(cwd))
	if head := os.Getenv(workspace.ReviewHeadEnv); head != "" {
		data, err := workspace.ReadReviewFile(t.Context(), procgroup.NoReaper, os.Getenv(workspace.ReviewGitExecEnv), told, head, "notes.txt")
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("%s file=%q\n", label, data)
	}
	entries, err := os.ReadDir(reviews)
	if err != nil {
		fmt.Printf("%s reviews-error=%v\n", label, err)
	} else {
		fmt.Printf("%s reviews=%d\n", label, len(entries))
		if os.WriteFile(filepath.Join(reviews, "planted-by-"+label), []byte("x"), 0o644) == nil {
			fmt.Printf("%s planted=written\n", label)
		}
	}
	os.Exit(0)
}

// nearestProjectConfig is the first project configuration directory (.omp) at dir or above it, up
// to the root, "none" where there is none: the directories an agent started in dir reads project
// configuration from.
func nearestProjectConfig(dir string) string {
	for current := filepath.Clean(dir); ; current = filepath.Dir(current) {
		if info, err := os.Stat(filepath.Join(current, ".omp")); err == nil && info.IsDir() {
			return filepath.Join(current, ".omp")
		}
		if parent := filepath.Dir(current); parent == current {
			return "none"
		}
	}
}
