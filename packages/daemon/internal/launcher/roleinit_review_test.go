//go:build linux

package launcher

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// reviewStageEnv carries TestReviewStageHelper's plan, and reviewAgentEnv the label and reviews
// directory TestReviewAgentHelper reports on. Each is a test input fixtureenv.Guard keeps.
const (
	reviewStageEnv = "LEGION_TEST_REVIEW_STAGE"
	reviewAgentEnv = "LEGION_TEST_REVIEW_AGENT"
)

// reviewLeftoverStageEnv carries a row's stage plan of
// TestAReviewerRoleInitWhosePreparationFailsEndsItsProcessesBeforeItReturns.
// setupGitProbeEnv carries the plan of the compiled Git stand-in that TestMain runs alone.
const (
	reviewLeftoverStageEnv = "LEGION_LAUNCHER_TEST_REVIEW_LEFTOVER_STAGE"
	setupGitProbeEnv       = "LEGION_LAUNCHER_TEST_SETUP_GIT_PROBE"
)

// TestMain keeps the leftover stage's guarded environment and runs the probe before the tests.
// The role-init those rows start prints the role's processes it finds when RoleInit fails
// through roleLeftovers.
func init() {
	helperChildVariables = append(helperChildVariables, reviewLeftoverStageEnv)
	mainHelpers[setupGitProbeEnv] = setupGitProbe
	readRoleLeftovers = roleLeftovers
}

// reviewStagePlan is the stage's input: this test binary, the directory it mounts its layout on,
// and the PATH whose git role-init and the agents run.
type reviewStagePlan struct{ Self, Mount, Path string }

// newReviewStagePlan is a review stage's plan for t: this test binary, the directory the stage
// mounts its layout on (stageMountPoint), and a PATH of git itself, never a wrapper of this
// machine's in front of it. The shared-workspace preparation needs no jj.
func newReviewStagePlan(t *testing.T) reviewStagePlan {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := []string{"/usr/bin", "/bin"}
	found, _ := lookpath.Others(os.Getenv("PATH"), "git", "")
	for _, candidate := range found {
		if _, compiled, err := lookpath.Kind(candidate.Path); err == nil && compiled && !strings.Contains(candidate.Path, "/shims/") {
			path = append([]string{filepath.Dir(candidate.Path)}, path...)
			break
		}
	}
	return reviewStagePlan{Self: self, Mount: stageMountPoint(t), Path: strings.Join(path, ":")}
}

// customReviewStageRoles are review roles the issues' plans define, beside the built-in reviewer: the
// stage starts each as the reviewer starts, told the same recorded commits, and the test holds each
// to what the reviewer gets.
var customReviewStageRoles = []string{"security-reviewer", "critic"}

// A reviewer starts in the issue workspace (LEGION_WORKSPACE), as every role of the pod does, and
// sees its benign project setting (.omp/config.yml). It starts though it is the first role on the
// volume and no shim has yet made the TMPDIR on the volume that every role is told. The reviewer
// reads each recorded head through the workspace it is told, even after another role moves the
// local branch; a missing commit stops role initialization before its shim starts.
// Successful preparation logs the verified head and base, while a refused preparation logs no
// success. A retired review clone an earlier build kept on the volume stays there, and no role,
// the reviewer included, sees it or writes through its cover to the volume. The implementer's
// checkout does not move. Each review role the issue's plan defines (customReviewStageRoles) starts
// as the reviewer does: its role-init prepares the recorded commits it is told, whatever its slot's
// name, and it reads the head through the issue workspace with the Git role-init tells it.
func TestAReviewerRoleReadsTheRecordedHeadInTheIssueWorkspace(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	plan := newReviewStagePlan(t)
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	// The stage's own -test.timeout ends it (reentry), so the wait for its end below needs no bound
	// of its own.
	stage := exec.Command(plan.Self, reentry(t, "TestReviewStageHelper")...)
	stage.Env = append(os.Environ(), reviewStageEnv+"="+string(encoded))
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
		{"agent-reviewer pwd", report["stage workspace"], "the reviewer starts in the issue workspace"},
		{"agent-reviewer workspace", report["stage workspace"], "the reviewer is told the issue workspace"},
		{"agent-reviewer project-config", filepath.Join(report["stage workspace"], ".omp"), "the reviewer sees the workspace's project setting"},
		{"agent-reviewer reviews", "0", "the reviewer sees no retired review clone"},
		{"agent-reviewer planted", "written", "what the reviewer writes there lands on its own cover"},
		{"stage reviewer-planted", "absent", "what the reviewer writes there never reaches the volume"},
		{"agent-reviewer file", `"base\nfirst\n"`, "the first reviewer reads the pinned file"},
		{"stage reviewer2 status", "0", "the next reviewer starts"},
		{"agent-reviewer2 pwd", report["stage workspace"], "the next reviewer starts in the issue workspace"},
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
	mergeBaseLogs := 0
	for line := range strings.Lines(string(output)) {
		if value, ok := strings.CutPrefix(line, "review preparation: merge-base took "); ok {
			if _, err := time.ParseDuration(strings.TrimSpace(value)); err != nil {
				t.Errorf("invalid merge-base duration %q: %v", value, err)
			}
			mergeBaseLogs++
		}
	}
	if mergeBaseLogs < 2 {
		t.Errorf("the two reviewer starts logged %d merge-base durations, want at least two\n%s", mergeBaseLogs, output)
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
	for _, role := range customReviewStageRoles {
		for _, want := range []struct{ key, value, why string }{
			{"stage " + role + " status", "0", "the review role starts, as the reviewer does"},
			{"agent-" + role + " pwd", report["stage workspace"], "the review role starts in the issue workspace, as the reviewer does"},
			{"agent-" + role + " workspace", report["stage workspace"], "the review role is told the issue workspace"},
			{"agent-" + role + " file", `"base\nfirst\n"`, "the review role's role-init prepared the recorded commits and told it their Git, as the reviewer's does"},
			{"agent-" + role + " reviews", "0", "the review role sees no retired review clone"},
			{"agent-" + role + " planted", "written", "what the review role writes there lands on its own cover"},
			{"stage " + role + "-planted", "absent", "what the review role writes there never reaches the volume"},
		} {
			if got, ok := report[want.key]; !ok || got != want.value || got == "" {
				t.Errorf("%s = %q, want %q: %s\n%s", want.key, got, want.value, want.why, output)
			}
		}
	}
}

// TestReviewStageHelper is the issue pod's roles container: a roles directory, a fixed root and a
// home on a memory filesystem of its own, and an issue volume whose shared clone holds the
// issue's branch at origin and whose workspace is the issue's. It runs the reviewer's role-init,
// then each custom review role's at the same head, then the reviewer's again with the branch moved,
// then the tester's, and reports what it can see.
//
//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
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

// reviewStage is the issue pod's roles container a review stage lays out (layOutReviewStage): its
// copy of this test binary, the cover its roles' namespaces are built over, the issue's volume —
// its state directory, origin, the shared clone and issue workspace (located), and a retired
// clone (review) — the TMPDIR every role is told, its starting environment, and its compiled git.
type reviewStage struct {
	self, state, origin, review, base, first, tmp, gitPath string
	cover                                                  RoleCover
	located                                                workspace.Workspace
	roleBase                                               []string
	runner                                                 fixturegit.Runner
}

// layOutReviewStage lays out the stage of plan, as an issue pod's roles container holds it, on a
// memory filesystem of its own over plan.Mount. Its callers run role-init as the stage's copy of
// this test binary (roleInitHelperLaunch). Each of copies, a path under plan.Mount, is another
// copy of the binary, written with the stage's own.
func layOutReviewStage(t *testing.T, plan reviewStagePlan, copies ...string) (*reviewStage, error) {
	if err := privateMounts(); err != nil {
		return nil, err
	}
	// Read the test binary before covering the directory that may hold it.
	body, err := os.ReadFile(plan.Self)
	if err != nil {
		return nil, err
	}
	if err := mountTmpfs(plan.Mount, "size=256m"); err != nil {
		return nil, err
	}
	self := filepath.Join(plan.Mount, "launcher.test")
	if err := execfile.Write(self, body, 0o755); err != nil {
		return nil, err
	}
	for _, path := range copies {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, err
		}
		if err := execfile.Write(path, body, 0o755); err != nil {
			return nil, err
		}
	}
	rolesDir, fixedRoot := filepath.Join(plan.Mount, "roles"), filepath.Join(plan.Mount, "fixed")
	home, homeMounts := filepath.Join(plan.Mount, "home"), filepath.Join(plan.Mount, "home-mounts")
	for _, dir := range []string{home, homeMounts} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	for _, name := range []string{RoleGHDir, RolePrivateDir, RoleStateDir, RoleAgentSecretsDir} {
		if err := os.MkdirAll(filepath.Join(fixedRoot, name), 0o755); err != nil {
			return nil, err
		}
	}
	for _, role := range slices.Concat([]string{"reviewer", "tester", "implementer"}, customReviewStageRoles) {
		for _, name := range []string{RoleLauncherDir, RoleGHDir, RoleStateDir, filepath.Join(RolePrivateDir, "g1")} {
			if err := os.MkdirAll(filepath.Join(rolesDir, role, name), 0o755); err != nil {
				return nil, err
			}
		}
	}
	state := filepath.Join(plan.Mount, "legion")
	repo := ghrepo.MustParse("acme/widgets")
	located, err := workspace.Location(state, repo, "ACME-1")
	if err != nil {
		return nil, err
	}
	review, err := workspace.ReviewLocation(state, repo, "ACME-1")
	if err != nil {
		return nil, err
	}
	env := append(os.Environ(), "PATH="+plan.Path, "HOME="+filepath.Join(plan.Mount, "stage-home"), "TMPDIR=/tmp",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=file",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.test", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.test")
	gitPath, found := lookpath.On(plan.Path, "git")
	if !found {
		return nil, fmt.Errorf("no git on %s", plan.Path)
	}
	s := &reviewStage{
		self: self, state: state, origin: filepath.Join(plan.Mount, "origin"), review: review, gitPath: gitPath,
		cover:   RoleCover{RolesDir: rolesDir, Home: home, HomeMounts: homeMounts, FixedRoot: fixedRoot},
		located: located, runner: fixturegit.Runner{TB: t, Env: env},
	}
	if err := os.MkdirAll(s.origin, 0o755); err != nil {
		return nil, err
	}
	if _, err := s.git(s.origin, fixturegit.InitWorkTree("", "main")...); err != nil {
		return nil, err
	}
	if s.base, err = s.commit("base\n", "base"); err != nil {
		return nil, err
	}
	if _, err := s.git(s.origin, "checkout", "--quiet", "-b", workspace.Bookmark("ACME-1")); err != nil {
		return nil, err
	}
	if s.first, err = s.commit("base\nfirst\n", "first"); err != nil {
		return nil, err
	}
	if _, err := s.git(plan.Mount, "clone", "--quiet", "--branch", workspace.Bookmark("ACME-1"), s.origin, located.Clone); err != nil {
		return nil, err
	}
	if _, err := s.git(located.Clone, "worktree", "add", "--detach", located.Dir, s.first); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(located.Dir, "notes.txt"), []byte("uncommitted\n"), 0o600); err != nil {
		return nil, err
	}
	// The reviewer sees the ordinary workspace's benign project configuration.
	if err := os.MkdirAll(filepath.Join(located.Dir, ".omp"), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(located.Dir, ".omp", "config.yml"), []byte("# a project setting of the issue workspace\n"), 0o644); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(review, ".jj"), 0o755); err != nil {
		return nil, err
	}
	// A reviewer can be first on a volume where no shim has made scratch yet.
	s.tmp = filepath.Join(state, "scratch", "tmp")
	s.roleBase = slices.DeleteFunc(slices.Clone(env), func(pair string) bool {
		name, _, _ := strings.Cut(pair, "=")
		return slices.Contains(podsafety.ScratchVariables, name)
	})
	return s, nil
}

// git runs the PATH's compiled git with args in dir, a leading "git" dropped, and answers what it
// printed, trimmed.
func (s *reviewStage) git(dir string, args ...string) (string, error) {
	if args[0] == "git" {
		args = args[1:]
	}
	out, err := s.runner.Try(dir, append([]string{s.gitPath}, args...)...)
	if err != nil {
		return "", fmt.Errorf("git %v in %s: %v: %s", args, dir, err, out)
	}
	return strings.TrimSpace(out), nil
}

// commit commits body as origin's notes.txt with message, and answers the commit.
func (s *reviewStage) commit(body, message string) (string, error) {
	if err := os.WriteFile(filepath.Join(s.origin, "notes.txt"), []byte(body), 0o644); err != nil {
		return "", err
	}
	for _, args := range [][]string{{"add", "--all"}, {"commit", "--quiet", "--message", message}} {
		if _, err := s.git(s.origin, args...); err != nil {
			return "", err
		}
	}
	return s.git(s.origin, "rev-parse", "HEAD")
}

// roleEnv is a generation's environment: the stage's guarded environment without its scratch
// variables, the shared workspace, the issue, the roles' TMPDIR, extra, and the recorded commits.
func (s *reviewStage) roleEnv(workspaceDir, head string, extra ...string) []string {
	env := append(slices.Clip(s.roleBase), "LEGION_WORKSPACE="+workspaceDir, "LEGION_ISSUE=ACME-1",
		"TMPDIR="+s.tmp)
	env = append(env, extra...)
	if head != "" {
		env = append(env, workspace.ReviewHeadEnv+"="+head, workspace.ReviewBaseEnv+"="+s.base)
	}
	return env
}

func runReviewStage(t *testing.T, plan reviewStagePlan) error {
	s, err := layOutReviewStage(t, plan)
	if err != nil {
		return err
	}
	fmt.Printf("stage workspace=%s\nstage base=%s\nstage first=%s\nstage tmpdir-before=%s\n", s.located.Dir, s.base, s.first, presence(s.tmp))
	generation := func(role, label, workspaceDir, head string) error {
		process, err := newRoleProcess(RoleInitConfig{
			RoleCover: s.cover, Role: role, Generation: 1,
			Argv:   []string{s.self, "-test.run=^TestReviewAgentHelper$"},
			launch: roleInitHelperLaunch(t, s.self),
		}, s.roleEnv(workspaceDir, head, reviewAgentEnv+"="+label+" "+workspace.ReviewRoot(s.state)), os.Stdout, os.Stdout)
		if err != nil {
			return err
		}
		if err := process.start(); err != nil {
			return err
		}
		var status []byte
		testwait.Returns(t, label+"'s role-init to report its shim's status", func() { status, _ = io.ReadAll(process.status) })
		_ = process.status.Close()
		testwait.Returns(t, label+"'s role-init to exit after its status", func() { _ = process.cmd.Wait() })
		reportedStatus := "none"
		if parsed := parseStatus(status); parsed != nil {
			reportedStatus = strconv.Itoa(parsed.ExitStatus())
		}
		fmt.Printf("stage %s status=%s\n", strings.TrimPrefix(label, "agent-"), reportedStatus)
		fmt.Printf("stage %s-planted=%s\n", strings.TrimPrefix(label, "agent-"), presence(filepath.Join(workspace.ReviewRoot(s.state), "planted-by-"+label)))
		return nil
	}
	if err := generation("reviewer", "agent-reviewer", s.located.Dir, s.first); err != nil {
		return err
	}
	// Each review role the issue's plan defines, told the same recorded commits the runtime tells
	// the reviewer, under a slot named for that role rather than the reviewer.
	for _, role := range customReviewStageRoles {
		if err := generation(role, "agent-"+role, s.located.Dir, s.first); err != nil {
			return err
		}
	}
	second, err := s.commit("base\nfirst\nsecond\n", "second")
	if err != nil {
		return err
	}
	if _, err := s.git(s.located.Clone, "fetch", "--quiet", "origin"); err != nil {
		return err
	}
	// Another role moves the shared clone's record of the issue's branch back to the first head.
	if _, err := s.git(s.located.Clone, "update-ref", "refs/remotes/origin/"+workspace.Bookmark("ACME-1"), s.first); err != nil {
		return err
	}
	fmt.Printf("stage second=%s\n", second)
	if err := generation("reviewer", "agent-reviewer2", s.located.Dir, second); err != nil {
		return err
	}
	// The branch moves at origin again, and the shared clone does not fetch it.
	third, err := s.commit("base\nfirst\nsecond\nthird\n", "third")
	if err != nil {
		return err
	}
	fmt.Printf("stage third=%s\n", third)
	if err := generation("reviewer", "agent-reviewer3", s.located.Dir, third); err != nil {
		return err
	}
	for _, role := range []string{"tester", "implementer"} {
		if err := generation(role, "agent-"+role, s.located.Dir, ""); err != nil {
			return err
		}
	}
	fmt.Printf("stage review-kept=%s\n", presence(filepath.Join(s.review, ".jj")))
	checkout, err := s.git(s.located.Dir, "rev-parse", "HEAD")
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
//
//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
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

// A reviewer's failed setup ends every process it started before RoleInit returns its error.
// Both PID-namespace and microVM rows leave a child in its own session at the first fetch,
// either responsive to SIGTERM or ignoring it. A final row completes preparation but cannot
// start the shim. Each row reads the role's processes before role-init exits, not after the
// launcher's cleanup, and requires the setup error to remain the last stderr line.
func TestAReviewerRoleInitWhosePreparationFailsEndsItsProcessesBeforeItReturns(t *testing.T) {
	t.Parallel()
	if err := helperCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	requireRoleNamespaces(t)
	base := newReviewStagePlan(t)
	for _, shape := range []struct {
		name    string
		microVM bool
	}{{"pid namespace", false}, {"microVM", true}} {
		t.Run(shape.name, func(t *testing.T) {
			for _, child := range []struct {
				name  string
				fetch setupFetch
			}{{"child leaves on SIGTERM", fetchFails}, {"child ignores SIGTERM", fetchFailsChildIgnoresTerm}} {
				t.Run(child.name, func(t *testing.T) {
					requireRoleInitLeavesNothing(t, reviewLeftoverPlan{reviewStagePlan: base, MicroVM: shape.microVM, Fetch: child.fetch}, setupProbeFailure)
				})
			}
		})
	}
	t.Run("shim cannot start", func(t *testing.T) {
		requireRoleInitLeavesNothing(t, reviewLeftoverPlan{reviewStagePlan: base, Fetch: fetchPasses}, "role-init: start the role's shim: ")
	})
}

// requireRoleInitLeavesNothing runs the stage of plan (TestReviewLeftoverStageHelper) and holds the
// reviewer's role-init it ran to its row: no process of the role left when RoleInit returned its
// error, the setup's child, by the pid it wrote, not among them, exit RoleInitSetupFailedExit, and
// a last line of stderr that holds lastLine, a piece of the error. A failure prints role-init's
// whole stdout and stderr. The wait for the stage has no bound of its own (reentry): the stage is
// the init of its PID namespace, so its end ends every process it started, and its own
// -test.timeout ends it.
func requireRoleInitLeavesNothing(t *testing.T, plan reviewLeftoverPlan, lastLine string) {
	t.Helper()
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	stage := exec.Command(plan.Self, reentry(t, "TestReviewLeftoverStageHelper")...)
	stage.Env = append(os.Environ(), reviewLeftoverStageEnv+"="+string(encoded))
	stage.SysProcAttr = roleStageAttr()
	stage.WaitDelay = time.Second
	output, err := stage.CombinedOutput()
	if err != nil {
		t.Fatalf("the stage: %v\n%s", err, output)
	}
	raw, ok := reported(string(output))["stage report"]
	if !ok {
		t.Fatalf("the stage reported nothing of role-init:\n%s", output)
	}
	var report reviewLeftoverReport
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		t.Fatalf("the stage's report %q: %v\n%s", raw, err, output)
	}
	var problems []string
	if report.Exit != RoleInitSetupFailedExit {
		problems = append(problems, fmt.Sprintf("role-init exited %d, want %d, a failed setup", report.Exit, RoleInitSetupFailedExit))
	}
	lines := strings.Split(strings.TrimRight(report.Stderr, "\n"), "\n")
	if last := lines[len(lines)-1]; !strings.Contains(last, lastLine) {
		problems = append(problems, fmt.Sprintf("the last line of role-init's stderr is %q, want the error RoleInit returned, holding %q", last, lastLine))
	}
	leftover := ""
	for _, line := range strings.Split(report.Stdout, "\n") {
		if strings.HasPrefix(line, roleLeftoverPrefix) {
			leftover = line
		}
	}
	fields := strings.Fields(strings.TrimPrefix(leftover, roleLeftoverPrefix))
	switch {
	case leftover == "":
		problems = append(problems, fmt.Sprintf("role-init printed no %q line when RoleInit returned its error", roleLeftoverPrefix))
	case len(fields) == 0 || fields[0] != "0":
		problems = append(problems, fmt.Sprintf("processes of the role still ran when RoleInit returned its error, want none: %s", leftover))
	}
	switch {
	case report.Child == "":
		problems = append(problems, "the setup's child wrote no pid, so the row cannot tell it among the role's processes")
	case len(fields) > 1 && slices.ContainsFunc(fields[1:], func(entry string) bool {
		pid, _, _ := strings.Cut(entry, ":")
		return pid == report.Child
	}):
		problems = append(problems, fmt.Sprintf("the setup's child %s, in a session of its own, still ran when RoleInit returned its error", report.Child))
	}
	if len(problems) > 0 {
		t.Errorf("%s\nrole-init's stdout:\n%s\nrole-init's stderr:\n%s", strings.Join(problems, "\n"), report.Stdout, report.Stderr)
	}
}

// reviewLeftoverPlan is a row's stage: the review stage's plan, whether the reviewer's role-init
// runs as a microVM pod's (RoleInitConfig.MicroVM), and what the setup's git probe does at the
// setup's first fetch.
type reviewLeftoverPlan struct {
	reviewStagePlan
	MicroVM bool
	Fetch   setupFetch
}

// reviewLeftoverReport is what a row's stage reports of the reviewer's role-init: its exit status,
// its stdout and its stderr apart, and the pid the setup's child wrote, "" where it wrote none.
type reviewLeftoverReport struct {
	Exit           int
	Stdout, Stderr string
	Child          string
}

// leftoverDrainBound is role-init's drain bound in the rows whose child ignores SIGTERM
// (roleDrainBoundEnv): a role-init that drains the role before it kills what is left waits this
// long for a child that never leaves, rather than roleNamespaceDrain.
const leftoverDrainBound = "500ms"

// TestReviewLeftoverStageHelper is a row's stage of
// TestAReviewerRoleInitWhosePreparationFailsEndsItsProcessesBeforeItReturns: the review stage's
// layout, one generation whose setup the probe fails, and role-init's output and exit status.
//
//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestReviewLeftoverStageHelper(t *testing.T) {
	encoded := os.Getenv(reviewLeftoverStageEnv)
	if encoded == "" {
		return
	}
	var plan reviewLeftoverPlan
	err := json.Unmarshal([]byte(encoded), &plan)
	if err == nil {
		err = runReviewLeftoverStage(t, plan)
	}
	if err != nil {
		fmt.Println("stage error:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

func runReviewLeftoverStage(t *testing.T, plan reviewLeftoverPlan) error {
	// The compiled Git probe stands first on role-init's PATH and records its first fetch and
	// its child's pid outside the workspace.
	bin, record := filepath.Join(plan.Mount, "probe-bin"), filepath.Join(plan.Mount, "probe-record")
	s, err := layOutReviewStage(t, plan.reviewStagePlan, filepath.Join(bin, "git"))
	if err != nil {
		return err
	}
	if err := stageOwnProc(); err != nil {
		return err
	}
	if err := os.MkdirAll(record, 0o755); err != nil {
		return err
	}
	// The shared store lacks this recorded head, so preparation must reach its fetch.
	head, err := s.commit("base\nfirst\nsecond\n", "second")
	if err != nil {
		return err
	}
	probe, err := json.Marshal(setupGitProbePlan{Git: s.gitPath, Dir: record, Origin: s.origin, Fetch: plan.Fetch})
	if err != nil {
		return err
	}
	// Set the probe's marker only after the test binary has entered role-init.
	told := []string{
		"PATH=" + bin + string(os.PathListSeparator) + plan.Path,
		roleInitSetsEnv + "=" + setupGitProbeEnv + "=" + string(probe),
		roleInitLeftoversEnv + "=1",
	}
	if plan.Fetch == fetchFailsChildIgnoresTerm {
		told = append(told, roleDrainBoundEnv+"="+leftoverDrainBound)
	}
	// Failed preparation never reaches this missing shim; successful preparation fails here.
	var stdout, stderr bytes.Buffer
	process, err := newRoleProcess(RoleInitConfig{
		RoleCover: s.cover, Role: "reviewer", Generation: 1, MicroVM: plan.MicroVM,
		Argv:   []string{filepath.Join(plan.Mount, "no-such-shim")},
		launch: roleInitHelperLaunch(t, s.self),
	}, s.roleEnv(s.located.Dir, head, told...), &stdout, &stderr)
	if err != nil {
		return err
	}
	if err := process.start(); err != nil {
		return err
	}
	testwait.Returns(t, "role-init's status pipe to end", func() { _, _ = io.ReadAll(process.status) })
	_ = process.status.Close()
	testwait.Returns(t, "role-init's exit after its drain of the preparation's leftovers", func() { _ = process.cmd.Wait() })
	child, _ := os.ReadFile(filepath.Join(record, setupChildPidFile))
	report, err := json.Marshal(reviewLeftoverReport{
		Exit: process.cmd.ProcessState.ExitCode(), Stdout: stdout.String(), Stderr: stderr.String(),
		Child: strings.TrimSpace(string(child)),
	})
	if err != nil {
		return err
	}
	fmt.Printf("stage report=%s\n", report)
	return nil
}

// roleLeftoverPrefix begins the line role-init prints of the role's processes it finds when
// RoleInit returns an error, where roleInitLeftoversEnv asks for it (roleLeftovers).
const roleLeftoverPrefix = "role-init leftover="

// roleLeftovers is that line: `role-init leftover=<n>`, then `<pid>:<comm>` for each of the n
// processes, by pid. The role's processes are those role-init's teardown reaches
// (endRoleProcesses): in a gVisor pod's shape every process of the procfs role-init mounted for
// its own PID namespace but role-init itself, and in a microVM pod's (microVM) role-init's
// descendants in the container's /proc (roleDescendants). A zombie counts, since role-init has not
// reaped it. A listing that fails is answered after the prefix in place of a count.
func roleLeftovers(microVM bool) string {
	self := os.Getpid()
	var pids []int
	if microVM {
		listed, err := roleDescendants(self)
		if err != nil {
			return roleLeftoverPrefix + "unread: " + err.Error()
		}
		for _, process := range listed {
			pids = append(pids, process.pid)
		}
	} else {
		all, err := procPIDs("/proc")
		if err != nil {
			return roleLeftoverPrefix + "unread: " + err.Error()
		}
		pids = slices.DeleteFunc(all, func(pid int) bool { return pid == self })
	}
	slices.Sort(pids)
	line := roleLeftoverPrefix + strconv.Itoa(len(pids))
	for _, pid := range pids {
		name := "unread"
		if comm, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "comm")); err == nil {
			name = strings.TrimSpace(string(comm))
		}
		line += " " + strconv.Itoa(pid) + ":" + name
	}
	return line
}

// setupFetch is what the setup's git probe does at the setup's first fetch, once its child runs:
// it fails the fetch, its child leaving on SIGTERM (fetchFails) or ignoring it
// (fetchFailsChildIgnoresTerm), or it hands the fetch to git, its child leaving on SIGTERM
// (fetchPasses).
type setupFetch string

const (
	fetchFails                 setupFetch = "fails"
	fetchFailsChildIgnoresTerm setupFetch = "fails, the child ignoring SIGTERM"
	fetchPasses                setupFetch = "passes"
)

// setupGitProbePlan names the real Git, the record directory, the local origin that answers a
// successful fetch, and what the probe does at that fetch.
type setupGitProbePlan struct {
	Git, Dir, Origin string
	Fetch            setupFetch
}

// setupFirstFetchFile records the first fetch, and setupChildPidFile the child's pid.
// setupProbeFailure is what the probe prints when it fails that fetch.
const (
	setupFirstFetchFile = "first-fetch"
	setupChildPidFile   = "child-pid"
	setupProbeFailure   = "the setup's git probe fails the setup's first fetch"
)

// setupChildScript is the setup's child, run as `sh -c setupChildScript sh <pid file>`: it writes
// its own pid as its first act, then sleeps until the end of its role-init or of the stage ends it.
const setupChildScript = `echo $$ >"$1"; exec /bin/sleep 600`

// setupChildWait bounds the probe's wait for its child's pid.
const setupChildWait = 30 * time.Second

// setupGitProbe stands for the preparation's git and hands commands to the real Git. At the
// first fetch it leaves a child in its own session, then fails or fetches the recorded head from
// the stage's local origin, as the row requires.
func setupGitProbe() {
	refuse := func(what string, err error) {
		fmt.Fprintf(os.Stderr, "the setup's git probe: %s: %v\n", what, err)
		os.Exit(2)
	}
	var plan setupGitProbePlan
	if err := json.Unmarshal([]byte(os.Getenv(setupGitProbeEnv)), &plan); err != nil {
		refuse("its plan", err)
	}
	switch plan.Fetch {
	case fetchFails, fetchFailsChildIgnoresTerm, fetchPasses:
	default:
		refuse("its plan", fmt.Errorf("no act %q at the first fetch", plan.Fetch))
	}
	args := os.Args[1:]
	if slices.Contains(args, "fetch") {
		first, err := os.OpenFile(filepath.Join(plan.Dir, setupFirstFetchFile), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		switch {
		case errors.Is(err, fs.ErrExist):
			// A retry after the first fetch: the failing cases refuse every fetch.
			if plan.Fetch != fetchPasses {
				fmt.Fprintln(os.Stderr, setupProbeFailure)
				os.Exit(1)
			}
		case err != nil:
			refuse("record the setup's first fetch", err)
		default:
			_ = first.Close()
			if err := startSetupChild(plan.Dir, plan.Fetch == fetchFailsChildIgnoresTerm); err != nil {
				refuse("its child", err)
			}
			if plan.Fetch != fetchPasses {
				fmt.Fprintln(os.Stderr, setupProbeFailure)
				os.Exit(1)
			}
		}
		// Only the probe changes the forge URL: production still chooses it from the layout.
		for i, arg := range args {
			if arg == workspace.GitHubURL(ghrepo.MustParse("acme/widgets")) {
				args[i] = plan.Origin
			}
		}
		if err := os.Setenv("GIT_ALLOW_PROTOCOL", "file"); err != nil {
			refuse("allow its local origin", err)
		}
	}
	err := syscall.Exec(plan.Git, append([]string{plan.Git}, args...), os.Environ())
	refuse("run "+plan.Git, err)
}

// startSetupChild starts the setup's child (setupChildScript) in a session of its own, beyond the
// process group the setup's runner ends, in `/`, holding no directory of the setup's, and with
// /dev/null for its standard streams, so it holds none of the pipes the runner reads this process
// through, whose wait would otherwise last as long as the child. It answers once the child has
// written its pid in dir. Where ignoreTerm is set the child ignores SIGTERM from its first
// instruction: it takes this process's disposition, since an ignored signal stays ignored across
// fork and exec, and this process then fails its fetch and exits, so no git runs with it.
func startSetupChild(dir string, ignoreTerm bool) error {
	pidFile := filepath.Join(dir, setupChildPidFile)
	if ignoreTerm {
		signal.Ignore(syscall.SIGTERM)
	}
	child := exec.Command("/bin/sh", "-c", setupChildScript, "sh", pidFile)
	child.Dir = "/"
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err != nil {
		return err
	}
	deadline := time.Now().Add(setupChildWait)
	for {
		if written, err := os.ReadFile(pidFile); err == nil && strings.HasSuffix(string(written), "\n") {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("it wrote no pid in %s within %s", pidFile, setupChildWait)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
