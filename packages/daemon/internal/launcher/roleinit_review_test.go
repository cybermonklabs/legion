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
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// reviewStageEnv carries TestReviewStageHelper's plan, and reviewAgentEnv the label and reviews
// directory TestReviewAgentHelper reports on. Each is a test input fixtureenv.Guard keeps.
const (
	reviewStageEnv = "LEGION_TEST_REVIEW_STAGE"
	reviewAgentEnv = "LEGION_TEST_REVIEW_AGENT"
)

// reviewLeftoverStageEnv carries the plan of a row's stage of
// TestAReviewerRoleInitWhoseCloneFailsEndsItsProcessesBeforeItReturns
// (TestReviewLeftoverStageHelper), and setupGitProbeEnv marks the copy of this test binary that
// stands first on that stage's role-init's PATH as its compiled git: TestMain runs it as
// setupGitProbe, with the plan the variable carries, and nothing else.
const (
	reviewLeftoverStageEnv = "LEGION_LAUNCHER_TEST_REVIEW_LEFTOVER_STAGE"
	setupGitProbeEnv       = "LEGION_LAUNCHER_TEST_SETUP_GIT_PROBE"
)

// Each marker above is a LEGION_ variable, which Guard would take out, so TestMain runs no Guard in
// the leftover stage, which inherits a guarded test's environment (helperChildVariables), and runs
// the probe before anything else (mainHelpers). The role-init those rows start prints the role's
// processes it finds when RoleInit fails through roleLeftovers.
func init() {
	helperChildVariables = append(helperChildVariables, reviewLeftoverStageEnv)
	mainHelpers[setupGitProbeEnv] = setupGitProbe
	readRoleLeftovers = roleLeftovers
}

// reviewStagePlan is the stage's input: this test binary, the directory it mounts its layout on,
// and the PATH whose git and jj role-init and the agents run.
type reviewStagePlan struct{ Self, Mount, Path string }

// newReviewStagePlan is a review stage's plan for t: this test binary, the directory the stage
// mounts its layout on (stageMountPoint), and a PATH of the git and jj themselves, never a wrapper
// of this machine's in front of them: role-init takes the first compiled one on PATH, and a shim
// that runs another tool from its own home finds none under the role's.
func newReviewStagePlan(t *testing.T) reviewStagePlan {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := []string{"/usr/bin", "/bin"}
	for _, tool := range []string{"jj", "git"} {
		found, _ := lookpath.Others(os.Getenv("PATH"), tool, "")
		for _, candidate := range found {
			if _, compiled, err := lookpath.Kind(candidate.Path); err == nil && compiled && !strings.Contains(candidate.Path, "/shims/") {
				path = append([]string{filepath.Dir(candidate.Path)}, path...)
				break
			}
		}
	}
	return reviewStagePlan{Self: self, Mount: stageMountPoint(t), Path: strings.Join(path, ":")}
}

// In a pod the reviewer works in its own clone of the issue on the issue's volume, which no
// other role's process sees or writes. Its role-init, in the reviewer's own namespace once it is
// built, makes the clone from the pod's shared clone at the head the daemon gives it
// (LEGION_REVIEW_HEAD), and starts the reviewer's shim in it, though it is the first role on the
// volume and no shim has yet made the TMPDIR on the volume that every role is told; the next start
// of the reviewer brings the clone to the new head it is given, though another role moved the
// shared clone's record of the issue's branch elsewhere; and a start at a head the shared clone
// does not hold, which the stage, with no network of its own, cannot fetch from GitHub either, is
// refused before the shim runs, naming the head, and leaves the clone there as it was. Each start
// that makes the clone or brings it to its head logs the head it verified in that clone, so a
// production check reads it from the pod's log; the refused start logs none. Every other
// role's role-init covers the volume's reviews directory with an empty filesystem of the role's
// own and starts the role in the issue's workspace: the role sees no clone there, and what it
// writes there never reaches the volume.
// Each goes by the step's start role (LEGION_ROLE), not the slot the agent runs in: the agent
// of tester:b reviewer:b uses the reviewer's clone on its reviewer step, and the agent of
// reviewer:c tester:c covers the reviews directory on its tester step.
func TestARolesInitMakesTheReviewersOwnCloneThatNoOtherRoleSees(t *testing.T) {
	requireRoleNamespaces(t)
	plan := newReviewStagePlan(t)
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	stage := exec.Command(plan.Self, "-test.run=^TestReviewStageHelper$")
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
		{"stage reviewer status", "0", "the reviewer's role-init made its clone and ran its shim"},
		{"agent-reviewer pwd", report["stage review"], "the reviewer's shim starts in its own clone"},
		{"agent-reviewer head", report["stage first"], "the reviewer's clone stands on the head it is given"},
		{"stage reviewer2 status", "0", "the reviewer's next role-init brought its clone to the new head"},
		{"agent-reviewer2 head", report["stage second"], "the reviewer's next start reviews the head it is given, not the shared clone's moved record"},
		{"stage reviewer3 status", "none", "a start at a head neither the shared clone nor a reachable origin holds is refused before the shim runs"},
		{"stage keyb status", "0", "key b's reviewer step, in the tester's slot, brought the reviewer's clone to the head it is given and ran its shim"},
		{"agent-keyb pwd", report["stage review"], "key b's reviewer step starts in the reviewer's own clone"},
		{"agent-keyb head", report["stage third"], "key b's reviewer step reviews the head it is given"},
		{"stage review-kept", "present", "the reviewer's clone is still on the volume after the refused start and the other roles ran"},
	} {
		if got, ok := report[want.key]; !ok || got != want.value || got == "" {
			t.Errorf("%s = %q, want %q: %s\n%s", want.key, got, want.value, want.why, output)
		}
	}
	if pwd, ran := report["agent-reviewer3 pwd"]; ran {
		t.Errorf("the reviewer's shim ran in %s at a head the shared clone does not hold\n%s", pwd, output)
	}
	if third := report["stage third"]; third == "" || !strings.Contains(string(output), "the head under review "+third) {
		t.Errorf("the refused start names no head under review %q\n%s", third, output)
	}
	review := report["stage review"]
	starts := []struct{ name, head string }{{"first", report["stage first"]}, {"second", report["stage second"]}, {"key b's reviewer", report["stage third"]}}
	for _, start := range starts {
		want := "role-init: the reviewer's own clone: review clone " + review + " verified at " + start.head + ", the head under review, read in that clone\n"
		if review == "" || start.head == "" || !strings.Contains(string(output), want) {
			t.Errorf("the %s start logged no line %q\n%s", start.name, want, output)
		}
	}
	// Key b's reviewer step verifies the clone at the third head once the shared clone holds it, so
	// that line is key b's alone: the refused start before it logs none.
	if third := report["stage third"]; third != "" && strings.Count(string(output), " verified at "+third) > 1 {
		t.Errorf("the refused start logged that its clone was verified at %s\n%s", third, output)
	}
	for _, label := range []string{"tester", "implementer", "keyc"} {
		for _, want := range []struct{ key, value, why string }{
			{"stage " + label + " status", "0", "the role's role-init covered the reviews directory and ran its shim"},
			{"agent-" + label + " pwd", report["stage workspace"], "every other role starts in the issue's workspace"},
			{"agent-" + label + " reviews", "0", "no other role sees a reviewer's clone"},
			{"agent-" + label + " planted", "written", "what another role writes there lands on its own cover"},
			{"stage " + label + "-planted", "absent", "what another role writes there never reaches the volume"},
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
// three times, the branch moving between them, then the tester's and the implementer's, then key
// b's reviewer step in the tester's slot and key c's tester step in the reviewer's slot, and
// reports what it can see.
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
// its state directory, origin, whose issue branch stands at first, the shared clone and the
// issue's workspace (located), and the place of the reviewer's own clone (review) — the TMPDIR
// every role is told on that volume, the environment each generation starts from (roleBase), and
// the git the stage's own commands run, the PATH's compiled git.
type reviewStage struct {
	self, state, origin, review, first, tmp, gitPath string
	cover                                            RoleCover
	located                                          workspace.Workspace
	roleBase                                         []string
	runner                                           fixturegit.Runner
}

// layOutReviewStage lays out the stage of plan, as an issue pod's roles container holds it, on a
// memory filesystem of its own over plan.Mount, and has role-init run as the stage's copy of this
// test binary (roleInitHelperLaunch). Each of copies, a path under plan.Mount, is another copy of
// the binary, written with the stage's own.
func layOutReviewStage(t *testing.T, plan reviewStagePlan, copies ...string) (*reviewStage, error) {
	if err := privateMounts(); err != nil {
		return nil, err
	}
	// The test binary is read before the stage's own filesystem goes over the mount point, which
	// may hold the directory `go test` built it in.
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
	for _, role := range []string{"reviewer", "tester", "implementer"} {
		for _, name := range []string{RoleLauncherDir, RoleGHDir, RoleStateDir, filepath.Join(RolePrivateDir, "g1")} {
			if err := os.MkdirAll(filepath.Join(rolesDir, role, name), 0o755); err != nil {
				return nil, err
			}
		}
	}
	// The issue's volume: the shared clone of origin standing on the issue's branch, and the
	// issue's workspace, where provisioning puts both.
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
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.test", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.test",
		"JJ_USER=t", "JJ_EMAIL=t@example.test", "JJ_CONFIG="+filepath.Join(plan.Mount, "no-jj-config.toml"))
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
	if _, err := s.commit("base\n", "base"); err != nil {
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
	if err := os.MkdirAll(located.Dir, 0o755); err != nil {
		return nil, err
	}
	// Every generation is told the TMPDIR the runtime tells a pod's roles, on the issue's volume
	// (sandbox.roleEnvironment's scratch), and no other scratch variable: the stage's own are the
	// machine's, and the reviewer's role-init makes the directories its environment names
	// (podsafety.EnsureScratch). Nothing makes that TMPDIR before the reviewer, the first role,
	// starts.
	s.tmp = filepath.Join(state, "scratch", "tmp")
	s.roleBase = slices.DeleteFunc(slices.Clone(env), func(pair string) bool {
		name, _, _ := strings.Cut(pair, "=")
		return slices.Contains(podsafety.ScratchVariables, name)
	})
	roleInitLaunch = roleInitHelperLaunch(t, self)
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

// roleEnv is the environment a generation of the issue's roles starts with: the stage's own
// without its scratch variables, the step role, the workspace it is told, the issue, its default
// branch and the roles' TMPDIR, then extra, and the head under review where head is not "".
func (s *reviewStage) roleEnv(role, workspaceDir, head string, extra ...string) []string {
	env := append(slices.Clip(s.roleBase), "LEGION_ROLE="+role, "LEGION_WORKSPACE="+workspaceDir, "LEGION_ISSUE=ACME-1",
		"LEGION_DEFAULT_BRANCH=main", "TMPDIR="+s.tmp)
	env = append(env, extra...)
	if head != "" {
		env = append(env, "LEGION_REVIEW_HEAD="+head)
	}
	return env
}

func runReviewStage(t *testing.T, plan reviewStagePlan) error {
	s, err := layOutReviewStage(t, plan)
	if err != nil {
		return err
	}
	fmt.Printf("stage review=%s\nstage workspace=%s\nstage first=%s\nstage tmpdir-before=%s\n", s.review, s.located.Dir, s.first, presence(s.tmp))
	// generation runs one start of the step role in the agent's slot: role-init binds the slot's
	// directories, and the start tells it the step's role, as the daemon's does.
	generation := func(slot, role, label, workspaceDir, head string) error {
		process, err := newRoleProcess(RoleInitConfig{
			RoleCover: s.cover, Role: slot, Generation: 1,
			Argv: []string{s.self, "-test.run=^TestReviewAgentHelper$"},
		}, s.roleEnv(role, workspaceDir, head, reviewAgentEnv+"="+label+" "+workspace.ReviewRoot(s.state)), os.Stdout, os.Stdout)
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
		return nil
	}
	if err := generation("reviewer", "reviewer", "agent-reviewer", s.review, s.first); err != nil {
		return err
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
	if err := generation("reviewer", "reviewer", "agent-reviewer2", s.review, second); err != nil {
		return err
	}
	// The branch moves at origin again, and the shared clone does not fetch it.
	third, err := s.commit("base\nfirst\nsecond\nthird\n", "third")
	if err != nil {
		return err
	}
	fmt.Printf("stage third=%s\n", third)
	if err := generation("reviewer", "reviewer", "agent-reviewer3", s.review, third); err != nil {
		return err
	}
	for _, role := range []string{"tester", "implementer"} {
		if err := generation(role, role, "agent-"+role, s.located.Dir, ""); err != nil {
			return err
		}
		fmt.Printf("stage %s-planted=%s\n", role, presence(filepath.Join(workspace.ReviewRoot(s.state), "planted-by-agent-"+role)))
	}
	// Key b of tester:b reviewer:b: the agent whose slot is the tester's runs its reviewer step
	// there, in the reviewer's own clone, at the head the shared clone now holds.
	if _, err := s.git(s.located.Clone, "fetch", "--quiet", "origin"); err != nil {
		return err
	}
	if err := generation("tester", "reviewer", "agent-keyb", s.review, third); err != nil {
		return err
	}
	// Key c of reviewer:c tester:c: the agent whose slot is the reviewer's runs its tester step
	// there, in the issue's workspace.
	if err := generation("reviewer", "tester", "agent-keyc", s.located.Dir, ""); err != nil {
		return err
	}
	fmt.Printf("stage keyc-planted=%s\n", presence(filepath.Join(workspace.ReviewRoot(s.state), "planted-by-agent-keyc")))
	fmt.Printf("stage review-kept=%s\n", presence(filepath.Join(s.review, ".jj")))
	return nil
}

// TestReviewAgentHelper is a role's shim in the review stage: it reports the directory it starts
// in, the head of the clone there, how many entries the reviews directory shows it, and whether it
// could write there.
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
	if head, err := (fixturegit.Runner{TB: t, Env: os.Environ()}).Try(cwd, "git", "rev-parse", "HEAD"); err == nil {
		fmt.Printf("%s head=%s\n", label, strings.TrimSpace(head))
	}
	entries, err := os.ReadDir(reviews)
	fmt.Printf("%s reviews=%d\n", label, len(entries))
	if err == nil && os.WriteFile(filepath.Join(reviews, "planted-by-"+label), []byte("x"), 0o644) == nil {
		fmt.Printf("%s planted=written\n", label)
	}
	os.Exit(0)
}

// A reviewer's role-init whose setup fails ends every process that setup started before RoleInit
// returns its error, whatever the process does on SIGTERM, so nothing of a failed launch outlives
// role-init's own report. The rows: a gVisor pod's role-init, PID 1 of the role's PID namespace,
// and a microVM pod's, the child subreaper of the role's processes, each with a process the setup
// left that leaves on SIGTERM and one that ignores it; and a gVisor role-init whose provision stood
// but whose shim could not start.
//
// Each row runs the reviewer's role-init over the review stage's layout (layOutReviewStage), in a
// stage that is the init of a PID namespace of its own (roleStageAttr), so every process of the
// row ends with the stage, a microVM role's setup child among them, which outlives a role-init
// that does not end it. A copy of this test binary stands first on role-init's PATH as its
// compiled git (CompiledOnPath, setupGitProbe), and hands every call to the git the stage runs,
// but the setup's first fetch: there it starts a child in a session of its own, beyond every
// process group the setup's runner ends, which writes its own pid first and then sleeps. In the
// provision rows the probe then fails that fetch, so the provision fails; in row `shim cannot
// start` it hands that fetch to git too, so the provision stands with the child still running,
// and the shim's argv names a file that does not exist, so role-init cannot start it. The rows
// whose child ignores SIGTERM set role-init's drain bound short (roleDrainBoundEnv).
//
// role-init reads the role's processes the moment RoleInit returns its error, before it exits, so
// before anything the launcher does after it (roleLeftovers): a launcher's sweep that ends them
// later is not role-init ending them. A row passes when none is left, the child among them,
// role-init exits RoleInitSetupFailedExit, and the error is the last line of its stderr, the line
// the daemon quotes for a failed generation.
func TestAReviewerRoleInitWhoseCloneFailsEndsItsProcessesBeforeItReturns(t *testing.T) {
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
// TestAReviewerRoleInitWhoseCloneFailsEndsItsProcessesBeforeItReturns: the review stage's layout,
// one generation of the reviewer's role-init whose setup the row's probe fails, and a report of
// what role-init said and how it exited (reviewLeftoverReport).
func TestReviewLeftoverStageHelper(t *testing.T) {
	// Not parallel: a helper child, run in a process of its own; here it returns at once.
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
	// The probe stands first on role-init's PATH, so it is the compiled git role-init takes; its
	// record holds its first fetch and its child's pid.
	bin, record := filepath.Join(plan.Mount, "probe-bin"), filepath.Join(plan.Mount, "probe-record")
	s, err := layOutReviewStage(t, plan.reviewStagePlan, filepath.Join(bin, "git"))
	if err != nil {
		return err
	}
	// The stage is the init of its PID namespace: its own /proc is the one a microVM role-init
	// keeps and lists the role's processes in, by the pids of this namespace.
	if err := stageOwnProc(); err != nil {
		return err
	}
	if err := os.MkdirAll(record, 0o755); err != nil {
		return err
	}
	probe, err := json.Marshal(setupGitProbePlan{Git: s.gitPath, Dir: record, Fetch: plan.Fetch})
	if err != nil {
		return err
	}
	// role-init sets the probe's marker in its own environment just before RoleInit
	// (roleInitSetsEnv): started with it, role-init would run as the probe itself.
	told := []string{
		"PATH=" + bin + string(os.PathListSeparator) + plan.Path,
		roleInitSetsEnv + "=" + setupGitProbeEnv + "=" + string(probe),
		roleInitLeftoversEnv + "=1",
	}
	if plan.Fetch == fetchFailsChildIgnoresTerm {
		told = append(told, roleDrainBoundEnv+"="+leftoverDrainBound)
	}
	// The shim's argv names a file that does not exist: a provision row never reaches it, and row
	// `shim cannot start` fails there.
	var stdout, stderr bytes.Buffer
	process, err := newRoleProcess(RoleInitConfig{
		RoleCover: s.cover, Role: "reviewer", Generation: 1, MicroVM: plan.MicroVM,
		Argv: []string{filepath.Join(plan.Mount, "no-such-shim")},
	}, s.roleEnv("reviewer", s.review, s.first, told...), &stdout, &stderr)
	if err != nil {
		return err
	}
	if err := process.start(); err != nil {
		return err
	}
	_, _ = io.ReadAll(process.status)
	_ = process.status.Close()
	_ = process.cmd.Wait()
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

// setupGitProbePlan is the setup's git probe's plan (setupGitProbeEnv): the git it hands each call
// to, the directory it records the setup's first fetch in and its child writes its pid in, and
// what it does at that fetch.
type setupGitProbePlan struct {
	Git, Dir string
	Fetch    setupFetch
}

// setupFirstFetchFile is the file the probe makes in its plan's directory at the setup's first
// fetch, and setupChildPidFile the one its child writes its pid in; setupProbeFailure is all the
// probe prints when it fails that fetch, so the provision's error ends with it.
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

// setupGitProbe is the copy of this test binary that stands for the reviewer's role-init's git
// (setupGitProbeEnv). It hands every call to the git its plan names, by exec, so the git runs as
// this process with its arguments, streams and environment, the marker included: a git that git
// or jj starts by this name is the probe again, and hands on as well. The setup's first fetch is
// the one call it acts on, as the first process to make setupFirstFetchFile: it starts its child
// (startSetupChild), then fails the fetch, printing setupProbeFailure, or hands it to git, as its
// plan says. Its own failures exit 2 with a line that names them.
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
	if slices.Contains(os.Args[1:], "fetch") {
		first, err := os.OpenFile(filepath.Join(plan.Dir, setupFirstFetchFile), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		switch {
		case errors.Is(err, fs.ErrExist):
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
	}
	err := syscall.Exec(plan.Git, append([]string{plan.Git}, os.Args[1:]...), os.Environ())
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
