//go:build linux

package launcher

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	reviewStageEnv = "LEGION_TEST_REVIEW_STAGE"
	reviewAgentEnv = "LEGION_TEST_REVIEW_AGENT"
)

const (
	reviewLeftoverStageEnv = "LEGION_LAUNCHER_TEST_REVIEW_LEFTOVER_STAGE"
	setupGitProbeEnv       = "LEGION_LAUNCHER_TEST_SETUP_GIT_PROBE"
)

func init() {
	helperChildVariables = append(helperChildVariables, reviewLeftoverStageEnv)
	mainHelpers[setupGitProbeEnv] = setupGitProbe
	readRoleLeftovers = roleLeftovers
}

type reviewStagePlan struct{ Self, Mount, Path string }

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

var customReviewStageRoles = []string{"security-reviewer", "critic"}

func TestAnAuthenticatedReviewerStartReadsTheRecordedComparison(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	plan := newReviewStagePlan(t)
	root := t.TempDir()
	ws, err := workspace.Location(root, ghrepo.MustParse("acme/widgets"), "ACME-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ws.Clone, 0o700); err != nil {
		t.Fatal(err)
	}
	git := fixturegit.CompiledGit(t)
	run := fixturegit.Isolated(t, t.TempDir())
	init := fixturegit.InitWorkTree("", "main")
	run.Run(ws.Clone, append([]string{git}, init[1:]...)...)
	commit := func(body string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(ws.Clone, "notes.txt"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		run.Run(ws.Clone, git, "add", "notes.txt")
		run.Run(ws.Clone, git, "commit", "-qm", body)
		return run.Run(ws.Clone, git, "rev-parse", "HEAD")
	}
	ancestor := commit("root\n")
	base := commit("target\n")
	run.Run(ws.Clone, git, "checkout", "--quiet", "--detach", ancestor)
	middle := commit("middle\n")
	head := commit("reviewed\n")
	want := run.Out(ws.Clone, git, "diff", "--full-index", "--no-renames", ancestor, head)
	if !strings.Contains(want, "\n-root\n+reviewed\n") {
		t.Fatalf("stock Git did not read the full comparison: %s", want)
	}
	run.Run(ws.Clone, git, "worktree", "add", "--quiet", "--detach", ws.Dir, head)
	if err := os.Remove(filepath.Join(ws.Clone, ".git", "objects", middle[:2], middle[2:])); err != nil {
		t.Fatal(err)
	}
	if _, err := run.Try(ws.Clone, git, "merge-base", base, head); err == nil {
		t.Fatal("stock Git still traversed the missing intervening commit")
	}
	var asked atomic.Int64
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(origin.Close)
	originCA := filepath.Join(t.TempDir(), "origin-ca.pem")
	if err := os.WriteFile(originCA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: origin.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFleetOf(t, Config{StopGrace: 10 * time.Second, MicroVM: true}, "reviewer")
	reviewer := f.role("reviewer")
	for n, label := range []string{"agent-authenticated-legacy", "agent-authenticated-recorded"} {
		env := []string{"PATH=" + filepath.Dir(git) + ":" + plan.Path, "LEGION_WORKSPACE=" + ws.Dir,
			"LEGION_ISSUE=ACME-1", workspace.ReviewBaseEnv + "=" + base, workspace.ReviewHeadEnv + "=" + head,
			workspace.GitBaseURLVariable + "=" + origin.URL, workspace.GitOriginCAFileVariable + "=" + originCA,
			"NO_PROXY=127.0.0.1", "no_proxy=127.0.0.1", reviewAgentEnv + "=" + label + " " + root}
		if n == 1 {
			env = append(env, fmt.Sprintf(`%s={"repository":"acme/widgets","repository_id":47,"pull_request":9,"base":%q,"head":%q,"merge_base":%q,"state":"proved"}`,
				workspace.ReviewComparisonEnv, base, head, ancestor))
		}
		generation := uint64(n + 1)
		offset := len(f.stderr.String())
		requestsBefore := asked.Load()
		start := reviewer.start(shimwire.LauncherStart{ID: label, Generation: generation,
			Argv: append([]string{plan.Self}, reentry(t, "TestReviewAgentHelper")...), Env: env})
		if !start.OK {
			t.Fatalf("%s did not start: %+v\n%s", label, start, f.stderr.String())
		}
		exit := reviewer.awaitExit(generation)
		log := f.stderr.String()[offset:]
		requests := asked.Load() - requestsBefore
		if n == 0 {
			if exit.Code == 0 || !strings.Contains(log, "incomplete review ancestry") || requests != 2 {
				t.Fatalf("legacy control exited %+v after %d requests to the origin, want a failure and 2 requests:\n%s", exit, requests, log)
			}
		} else if exit.Code != 0 || exit.Signal != "" || strings.Contains(log, "merge-base took") || requests != 0 {
			t.Fatalf("recorded review exited %+v after %d requests to the origin, want success and no requests:\n%s", exit, requests, log)
		}
	}
	output := reported(strings.ReplaceAll(f.stderr.String(), "\nreviewer: ", "\n"))
	for key, want := range map[string]string{
		"agent-authenticated-recorded pwd": ws.Dir, "agent-authenticated-recorded workspace": ws.Dir,
		"agent-authenticated-recorded file": strconv.Quote("reviewed\n"), "agent-authenticated-recorded base-file": strconv.Quote("target\n"),
		"agent-authenticated-recorded comparison-from": ancestor, "agent-authenticated-recorded comparison-patch": strconv.Quote(want),
	} {
		if output[key] != want {
			t.Errorf("%s = %q, want %q\n%s", key, output[key], want, f.stderr.String())
		}
	}
}

func TestAReviewerRoleReadsTheRecordedHeadInTheIssueWorkspace(t *testing.T) {
	t.Parallel()
	caseStart := time.Now()
	requireRoleNamespaces(t)
	plan := newReviewStagePlan(t)
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	stage := exec.Command(plan.Self, reentry(t, "TestReviewStageHelper")...)
	stage.Env = append(os.Environ(), reviewStageEnv+"="+string(encoded))
	stage.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWNET,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	childStart := time.Now()
	output, err := stage.CombinedOutput()
	t.Logf("reviewer phases: parent-start=%s preparation=%s child=%s",
		caseStart.UTC().Format(time.RFC3339Nano), childStart.Sub(caseStart), time.Since(childStart))
	if err != nil {
		t.Fatalf("the stage: %v\n%s", err, output)
	}
	for line := range strings.SplitSeq(string(output), "\n") {
		if strings.HasPrefix(line, "reviewer phases: ") {
			t.Log(line)
		}
	}
	report := reported(string(output))
	for _, want := range []struct{ key, value, why string }{
		{"stage tmpdir-before", "absent", "nothing made the roles' TMPDIR on the volume before the reviewer, the first role, started"},
		{"stage divergent status", "0", "the reviewer starts with only the recorded snapshots"},
		{"agent-divergent file", `"base\nfirst\n"`, "the reviewer reads its head independently of the merge base"},
		{"agent-divergent base-file", `"divergent base\n"`, "the reviewer reads the actual recorded base tip"},
		{"stage recorded-comparison status", "0", "the reviewer starts and requests the diff without the intervening commit"},
		{"agent-recorded-comparison comparison-from", report["stage base"], "the reader uses the recorded comparison basis"},
		{"agent-recorded-comparison comparison-content", "true", "the diff contains the whole change from that basis"},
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
		{"stage checkout-only status", "0", "a checkout-only task starts at its available head"},
		{"agent-checkout-only file", `"base\nfirst\n"`, "the task reads the recorded head even with an unavailable compatibility base"},
		{"stage branch-only status", "0", "a review starts with its exact head and a branch label"},
		{"agent-branch-only file", `"base\nfirst\n"`, "the review reads the selected head"},
		{"agent-branch-only base-ref", "main", "the review keeps the recorded base branch label"},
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
	if base, found := report["agent-branch-only base-file"]; found {
		t.Errorf("the branch-only review received an exact base snapshot: %s\n%s", base, output)
	}
	for _, start := range []struct{ name, head string }{{"first", report["stage first"]}, {"second", report["stage second"]}} {
		want := "role-init: recorded review commits verified in " + report["stage workspace"] + ": head " + start.head + ", base " + report["stage base"] + "\n"
		if start.head == "" || !strings.Contains(string(output), want) {
			t.Errorf("the %s start logged no verified launch commits %q\n%s", start.name, want, output)
		}
	}
	if strings.Contains(string(output), "merge-base took ") {
		t.Errorf("reviewer startup walked commit history:\n%s", output)
	}
	t.Logf("divergent reviewer status %s, head file %s, base file %s",
		report["stage divergent status"], report["agent-divergent file"], report["agent-divergent base-file"])
	if third := report["stage third"]; third == "" || strings.Contains(string(output), ": head "+third+", base ") {
		t.Errorf("the refused start logged a verified head %q\n%s", third, output)
	}
	if _, refused, _ := strings.Cut(string(output), "\nstage third="); !strings.Contains(refused, "fetch pinned review commits: ") {
		t.Errorf("the start at a missing review commit did not stop at its fetch\n%s", output)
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

type reviewStage struct {
	self, state, origin, review, base, first, tmp, gitPath string
	cover                                                  RoleCover
	located                                                workspace.Workspace
	roleBase                                               []string
	runner                                                 fixturegit.Runner
}

func layOutReviewStage(t *testing.T, plan reviewStagePlan, copies ...string) (*reviewStage, error) {
	if err := privateMounts(); err != nil {
		return nil, err
	}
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
		cover: RoleCover{RolesDir: rolesDir, Home: home, HomeMounts: homeMounts, FixedRoot: fixedRoot, TempDir: filepath.Join(plan.Mount, "role-tmp"),
			HomeLayers: filepath.Join(plan.Mount, "role-homes", "pod")},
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
	if err := os.MkdirAll(filepath.Join(located.Dir, ".omp"), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(located.Dir, ".omp", "config.yml"), []byte("# a project setting of the issue workspace\n"), 0o644); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(review, ".jj"), 0o755); err != nil {
		return nil, err
	}
	s.tmp = filepath.Join(state, "scratch", "tmp")
	s.roleBase = slices.DeleteFunc(slices.Clone(env), func(pair string) bool {
		name, _, _ := strings.Cut(pair, "=")
		return slices.Contains(podsafety.ScratchVariables, name)
	})
	return s, nil
}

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
	stageStart := time.Now()
	s, err := layOutReviewStage(t, plan)
	if err != nil {
		return err
	}
	fmt.Printf("reviewer phases: stage-start=%s layout=%s\n", stageStart.UTC().Format(time.RFC3339Nano), time.Since(stageStart))
	fmt.Printf("stage workspace=%s\nstage base=%s\nstage first=%s\nstage tmpdir-before=%s\n", s.located.Dir, s.base, s.first, presence(s.tmp))
	generation := func(role, label, workspaceDir, head string, extra ...string) error {
		generationStart := time.Now()
		process, err := newRoleProcess(RoleInitConfig{
			RoleCover: s.cover, Role: role, Generation: 1,
			Argv:   []string{s.self, "-test.run=^TestReviewAgentHelper$"},
			launch: roleInitHelperLaunch(t, s.self),
		}, s.roleEnv(workspaceDir, head, append(extra, reviewAgentEnv+"="+label+" "+workspace.ReviewRoot(s.state))...), os.Stdout, os.Stdout)
		if err != nil {
			return err
		}
		configured := time.Now()
		if err := process.start(); err != nil {
			return err
		}
		started := time.Now()
		var status []byte
		testwait.Returns(t, label+"'s role-init to report its shim's status", func() { status, _ = io.ReadAll(process.status) })
		_ = process.status.Close()
		statusRead := time.Now()
		testwait.Returns(t, label+"'s role-init to exit after its status", func() { _ = process.cmd.Wait() })
		fmt.Printf("reviewer phases: %s offset=%s prepare=%s start=%s status=%s wait=%s\n",
			label, generationStart.Sub(stageStart), configured.Sub(generationStart), started.Sub(configured), statusRead.Sub(started), time.Since(statusRead))
		reportedStatus := "none"
		if parsed := parseStatus(status); parsed != nil {
			reportedStatus = strconv.Itoa(parsed.ExitStatus())
		}
		fmt.Printf("stage %s status=%s\n", strings.TrimPrefix(label, "agent-"), reportedStatus)
		fmt.Printf("stage %s-planted=%s\n", strings.TrimPrefix(label, "agent-"), presence(filepath.Join(workspace.ReviewRoot(s.state), "planted-by-"+label)))
		return nil
	}
	if _, err := s.git(s.origin, "checkout", "--quiet", "-b", "divergent", s.base); err != nil {
		return err
	}
	divergent, err := s.commit("divergent base\n", "divergent")
	if err != nil {
		return err
	}
	if _, err := s.git(s.origin, "checkout", "--quiet", workspace.Bookmark("ACME-1")); err != nil {
		return err
	}
	if _, err := s.git(s.located.Clone, "fetch", "--quiet", "origin", divergent); err != nil {
		return err
	}
	ancestor := s.base
	object := filepath.Join(s.located.Clone, ".git", "objects", ancestor[:2], ancestor[2:])
	hidden := filepath.Join(plan.Mount, "absent-ancestor")
	if err := os.Rename(object, hidden); err != nil {
		return err
	}
	s.base = divergent
	if err := generation("reviewer", "agent-divergent", s.located.Dir, s.first); err != nil {
		return err
	}
	s.base = ancestor
	if err := os.Rename(hidden, object); err != nil {
		return err
	}
	if _, err := s.git(s.origin, "checkout", "--quiet", "--detach", s.first); err != nil {
		return err
	}
	tip, err := s.commit("base\nfirst\nfinished\n", "finish the review")
	if err != nil {
		return err
	}
	if _, err := s.git(s.origin, "checkout", "--quiet", workspace.Bookmark("ACME-1")); err != nil {
		return err
	}
	if _, err := s.git(s.located.Clone, "fetch", "--quiet", "--no-write-fetch-head", "origin", tip); err != nil {
		return err
	}
	intervening := filepath.Join(s.located.Clone, ".git", "objects", s.first[:2], s.first[2:])
	hiddenMiddle := filepath.Join(plan.Mount, "absent-review-intervening-commit")
	if err := os.Rename(intervening, hiddenMiddle); err != nil {
		return err
	}
	if _, err := s.git(s.located.Clone, "cat-file", "-e", s.first); err == nil {
		return fmt.Errorf("the comparison control still holds the intervening commit %s", s.first)
	}
	s.base = divergent
	evidence := fmt.Sprintf(`{"repository":"acme/widgets","repository_id":47,"pull_request":9,"base":%q,"head":%q,"merge_base":%q,"state":"proved"}`, divergent, tip, ancestor)
	if err := generation("reviewer", "agent-recorded-comparison", s.located.Dir, tip, workspace.ReviewComparisonEnv+"="+evidence); err != nil {
		return err
	}
	if err := os.Rename(hiddenMiddle, intervening); err != nil {
		return err
	}
	s.base = strings.Repeat("f", 40)
	if err := generation("reviewer", "agent-checkout-only", s.located.Dir, s.first, "LEGION_REVIEW_CHECKOUT_ONLY=1"); err != nil {
		return err
	}
	s.base = ""
	if err := generation("reviewer", "agent-branch-only", s.located.Dir, s.first, workspace.ReviewBaseRefEnv+"=main"); err != nil {
		return err
	}
	s.base = ancestor
	if err := generation("reviewer", "agent-reviewer", s.located.Dir, s.first); err != nil {
		return err
	}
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
	if _, err := s.git(s.located.Clone, "update-ref", "refs/remotes/origin/"+workspace.Bookmark("ACME-1"), s.first); err != nil {
		return err
	}
	fmt.Printf("stage second=%s\n", second)
	if err := generation("reviewer", "agent-reviewer2", s.located.Dir, second); err != nil {
		return err
	}
	third, err := s.commit("base\nfirst\nsecond\nthird\n", "third")
	if err != nil {
		return err
	}
	fmt.Printf("stage third=%s\n", third)
	// Git refuses this port at once. An address that does not answer is tried again for 110 seconds.
	if err := generation("reviewer", "agent-reviewer3", s.located.Dir, third, workspace.GitBaseURLVariable+"=https://127.0.0.1:65536"); err != nil {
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
	if base := os.Getenv(workspace.ReviewBaseEnv); base != "" {
		data, err := workspace.ReadReviewFile(t.Context(), procgroup.NoReaper, os.Getenv(workspace.ReviewGitExecEnv), told, base, "notes.txt")
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("%s base-file=%q\n", label, data)
	}
	if ref := os.Getenv(workspace.ReviewBaseRefEnv); ref != "" {
		fmt.Printf("%s base-ref=%s\n", label, ref)
	}
	if os.Getenv(workspace.ReviewComparisonEnv) != "" || label == "agent-authenticated-legacy" {
		diff, err := workspace.ReadWorkerReviewPullDiff(t.Context(), procgroup.NoReaper, os.Getenv(workspace.ReviewGitExecEnv), told,
			os.Getenv(workspace.ReviewBaseEnv), os.Getenv(workspace.ReviewHeadEnv), "", os.Environ())
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("%s comparison-from=%s\n", label, diff.From)
		fmt.Printf("%s comparison-patch=%q\n", label, diff.Patch)
		fmt.Printf("%s comparison-content=%t\n", label, strings.Contains(string(diff.Patch), "\n base\n+first\n+finished\n"))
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

type reviewLeftoverPlan struct {
	reviewStagePlan
	MicroVM bool
	Fetch   setupFetch
}

type reviewLeftoverReport struct {
	Exit           int
	Stdout, Stderr string
	Child          string
}

const leftoverDrainBound = "500ms"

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
	head, err := s.commit("base\nfirst\nsecond\n", "second")
	if err != nil {
		return err
	}
	probe, err := json.Marshal(setupGitProbePlan{Git: s.gitPath, Dir: record, Origin: s.origin, Fetch: plan.Fetch})
	if err != nil {
		return err
	}
	told := []string{
		"PATH=" + bin + string(os.PathListSeparator) + plan.Path,
		roleInitSetsEnv + "=" + setupGitProbeEnv + "=" + string(probe),
		roleInitLeftoversEnv + "=1",
	}
	if plan.Fetch == fetchFailsChildIgnoresTerm {
		told = append(told, roleDrainBoundEnv+"="+leftoverDrainBound)
	}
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

const roleLeftoverPrefix = "role-init leftover="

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

type setupFetch string

const (
	fetchFails                 setupFetch = "fails"
	fetchFailsChildIgnoresTerm setupFetch = "fails, the child ignoring SIGTERM"
	fetchPasses                setupFetch = "passes"
)

type setupGitProbePlan struct {
	Git, Dir, Origin string
	Fetch            setupFetch
}

const (
	setupFirstFetchFile = "first-fetch"
	setupChildPidFile   = "child-pid"
	setupProbeFailure   = "the setup's git probe fails the setup's first fetch"
)

const setupChildScript = `echo $$ >"$1"; exec /bin/sleep 600 >/dev/null`

const setupChildWait = 30 * time.Second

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

func startSetupChild(dir string, ignoreTerm bool) error {
	pidFile := filepath.Join(dir, setupChildPidFile)
	if ignoreTerm {
		signal.Ignore(syscall.SIGTERM)
	}
	written, wrote, err := os.Pipe()
	if err != nil {
		return err
	}
	child := exec.Command("/bin/sh", "-c", setupChildScript, "sh", pidFile)
	child.Dir = "/"
	child.Stdout = wrote
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = child.Start()
	_ = wrote.Close()
	if err != nil {
		_ = written.Close()
		return err
	}
	read := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, written)
		_ = written.Close()
		close(read)
	}()
	select {
	case <-read:
	case <-time.After(setupChildWait):
	}
	if pid, err := os.ReadFile(pidFile); err != nil || !strings.HasSuffix(string(pid), "\n") {
		return fmt.Errorf("it wrote no pid in %s within %s", pidFile, setupChildWait)
	}
	return nil
}
