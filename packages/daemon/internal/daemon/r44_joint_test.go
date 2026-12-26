package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestR44JointWorkspaceLaunch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, fault string
		missing     bool
		want        []string
	}{
		{name: "confirmed_task_placement"},
		{name: "retained_without_pinned_object", missing: true},
		{name: "reset_control", fault: "move", want: []string{"revision", "unpushed commit", "draft bytes"}},
		{name: "refusal_control", fault: "refuse", want: []string{"relaunch succeeds"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r44JointLaunch(t, claim.RoleImplementer, row.fault, row.missing, row.want)
		})
	}
}

func TestR44TesterUsesFreshAndRetainedConfirmedWorktree(t *testing.T) {
	t.Parallel()
	r44JointLaunch(t, claim.RoleTester, "", false, nil)
}

func r44JointLaunch(t *testing.T, workerRole claim.Role, fault string, unavailable bool, wantFailures []string) {
	t.Helper()
	ctx := testwait.Context(t)
	cfg := testConfig(t)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	const issue, task = "LEGION-43", "build"
	repo := ghrepo.MustParse("acme/widgets")
	home := t.TempDir()
	run := newLocalGitHubRunner(t, home, repo, "tracked.txt", "base\n")
	git := fixturegit.Isolated(t, home)
	req := workspace.Request{StateDir: cfg.StateDir, Repo: repo, Issue: issue, DefaultBranch: "main",
		CredentialHelper: workspace.GitHubCredentialHelper, Log: func(line string) { t.Log(line) },
		Source: workspace.FromGitHub(func() (string, error) { return "fixture-token", nil }, cfg.StateDir)}
	shared, err := workspace.Provision(ctx, run, req)
	if err != nil {
		t.Fatal(err)
	}
	git.Run(shared.Clone, "git", "remote", "set-url", "origin", run.remote)
	git.Run(shared.Clone, "jj", "config", "set", "--repo", "user.name", "Legion test")
	git.Run(shared.Clone, "jj", "config", "set", "--repo", "user.email", "legion-test@example.invalid")
	remoteArg, remoteDir := "--git-dir="+run.remote, filepath.Dir(run.remote)
	base := git.Run(remoteDir, "git", remoteArg, "rev-parse", "refs/heads/main")
	first := git.Run(remoteDir, "git", remoteArg, "commit-tree", base+"^{tree}", "-p", base, "-m", "first requested revision")
	next := git.Run(remoteDir, "git", remoteArg, "commit-tree", first+"^{tree}", "-p", first, "-m", "next requested revision")
	bound := report.Placement{Workspace: "worktree", PlaceKey: issue + "/" + task, Repository: repo.String(), Revision: first}
	place, err := taskPlace(bound, task, issue)
	if err != nil {
		t.Fatal(err)
	}
	expectedCopy, err := workspace.TaskDir(shared.Dir, place.Branch)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(expectedCopy); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the confirmed worktree %s already exists or could not be checked: %v", expectedCopy, err)
	}
	sharedHead := git.Run(shared.Dir, "git", "rev-parse", "HEAD")
	sharedDraft, err := os.ReadFile(filepath.Join(shared.Dir, "tracked.txt"))
	if err != nil {
		t.Fatal(err)
	}
	git.Run(remoteDir, "git", remoteArg, "update-ref", "refs/heads/"+place.Branch, next)
	git.Run(shared.Clone, "git", "fetch", "origin", "refs/heads/"+place.Branch)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	launchSpecs := specs{stateDir: cfg.StateDir, project: project, prompts: composer, appOwners: noAppOwners}

	socket := "legion-" + project
	root := testtmp.Dir(t, filepath.Join("tmux-"+strconv.Itoa(os.Getuid()), socket))
	observed, shim := filepath.Join(root, "worker-dir"), filepath.Join(root, "legion")
	if err := execfile.Write(shim, []byte("#!/bin/sh\n"+
		"while [ \"$#\" -gt 1 ] && [ \"$1\" != --dir ]; do shift; done\n"+
		"[ \"$1\" = --dir ] || exit 1\ncd \"$2\" || exit 1\nprintf '%s\\n%s\\n' \"$$\" \"$(pwd -P)\" > "+shellprefix.Literal(observed)+"\nexec /bin/sleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	tmuxPath, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal(err)
	}
	environ := tmuxBootEnviron(cfg.StateDir, "HOME="+home, "TMUX_TMPDIR="+root)
	t.Cleanup(func() {
		kill := exec.Command(tmuxPath, "-L", socket, "kill-server")
		kill.Env = environ
		_, _ = kill.CombinedOutput()
	})
	prepared, err := prepare(cfg, quietLogger(), overrides{environ: environ, paneLegion: shim, getenv: func(name string) string {
		if name == "LEGION_OMP_PATH" {
			return shim
		}
		return os.Getenv(name)
	}})
	if err != nil {
		t.Fatal(err)
	}
	out := &outbox{stateDir: cfg.StateDir, acts: ownActs{tools: run.tools}, tokens: outboxTokens{}, log: quietLogger()}
	if unavailable {
		out.acts = r44LocalReviewActs{ownActs: ownActs{tools: run.tools}, remote: run.remote}
		launchSpecs.reviewGit = run.tools["git"]
	}
	hook := (&workflowRuntime{outbox: out}).provisionTask
	var launchNo int
	var placedCopy string
	prepared.provisionTask = func(ctx context.Context, issueDir string, p runtime.Place) (string, error) {
		launchNo++
		placedDir, err := hook(ctx, issueDir, p)
		if err != nil {
			return "", err
		}
		placedCopy = placedDir
		if launchNo == 2 {
			switch fault {
			case "move":
				git.Run(placedDir, "jj", "new", p.At)
			case "refuse":
				return "", errors.New("R44 refusal control")
			}
		}
		return placedDir, nil
	}
	listener, err := stream.Listen(ctx, prepared.stream, nil, stream.Options{RPCTimeout: cfg.WorkerRPCTimeout, Log: quietLogger(), Modes: prepared.paneModes})
	if err != nil {
		t.Fatal(err)
	}
	rt, err := prepared.newRuntime(ctx, listener, listener.Addr(), nil, appauth.RoleApps{}, nil, nil, nil, prepared.release.held)
	if err != nil {
		t.Fatal(err)
	}
	out.supervisor = &supervisor{}
	out.supervisor.deps.Runtime = rt
	prompt := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(prompt, []byte("Run the workspace fixture.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	launch := func(revision string, generation uint64, role claim.Role) (runtime.Locator, error) {
		t.Helper()
		bound.Revision = revision
		bindingID := fmt.Sprintf("r44-%d", generation)
		token, err := claim.NewToken(project, issue, role)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(observed); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		definition := dispatch.WorkflowTask{ID: task, Role: string(role), Workspace: &bound.Workspace}
		if role == claim.RoleTester {
			definition.Attests = []string{"continued"}
		}
		spec, err := launchSpecs.SpawnSpec(withTaskLaunch(ctx, taskLaunchSpec{
			Task: task, Placement: bound, CheckoutRequestID: bindingID,
			Definition: definition,
		}), supervise.Claim{Token: token, Issue: issue, Tree: issue, Role: role, Generation: generation})
		if err != nil {
			return runtime.Locator{}, err
		}
		if spec.ReviewHead != revision || spec.Place.At != revision || spec.Place.Branch != place.Branch {
			t.Fatalf("the forwarded %s input has review head %q and place %+v, want %s at %s", role, spec.ReviewHead, spec.Place, place.Branch, revision)
		}
		spec.Claim, spec.Project, spec.Tree, spec.Issue, spec.Role = token, project, issue, issue, role
		spec.Generation = generation
		spec.BootToken, spec.DefaultBranch = fmt.Sprintf("r44-boot-%d", generation), "main"
		spec.Checkout.DefaultBranch = spec.DefaultBranch
		spec.Backend, spec.Prompt = runtime.BackendOmp, runtime.PromptParts{RolePromptPaths: []string{prompt}}
		return rt.Spawn(ctx, spec)
	}
	revision := func(dir, rev string) string {
		return git.Run(dir, "jj", "--ignore-working-copy", "log", "-r", rev, "--no-graph", "-T", "commit_id")
	}
	start := func(expected string) {
		t.Helper()
		real := resolved(t, expected)
		var pid int
		testwait.Eventually(t, "the real pane process to record its starting directory", func() bool {
			body, err := os.ReadFile(observed)
			if err != nil {
				return false
			}
			lines := strings.Split(strings.TrimSpace(string(body)), "\n")
			if len(lines) != 2 || lines[1] != real {
				return false
			}
			pid, err = strconv.Atoi(lines[0])
			return err == nil && pid > 0
		})
		cwd, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid))
		if err != nil || cwd != real {
			t.Fatalf("live %s pane PID %d cwd = %q, %v; want %s", workerRole, pid, cwd, err, real)
		}
		t.Logf("live %s pane PID %d worked in %s", workerRole, pid, cwd)
	}
	loc, err := launch(first, 1, workerRole)
	if err != nil {
		t.Fatal(err)
	}
	copyDir := placedCopy
	start(copyDir)
	if copyDir != expectedCopy || copyDir == shared.Dir || revision(copyDir, "@-") != first {
		t.Fatalf("new copy did not start in its absent destination %s at %s: %s", expectedCopy, first, copyDir)
	}
	if head := git.Run(copyDir, "git", "rev-parse", "HEAD"); head != first {
		t.Fatalf("the fresh %s Git HEAD is %s, want the confirmed revision %s", workerRole, head, first)
	}
	t.Logf("the previously absent worktree has confirmed Git HEAD and Jujutsu parent %s", first)
	if pin, err := git.Try(shared.Clone, "git", "rev-parse", "--verify", "refs/legion/target/r44-1"); err != nil || strings.TrimSpace(pin) != first {
		t.Errorf("confirmed launch pinned %s, %v, want %s", pin, err, first)
	}
	if copies, err := workspace.TaskCopies(shared); err != nil || len(copies) != 1 || copies[0].Dir != copyDir {
		t.Errorf("confirmed launch created copies %v, %v, want one placement copy at %s", copies, err, copyDir)
	}
	if err := rt.Release(ctx, runtime.Known{Claim: loc.Claim, Locator: &loc}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copyDir, "unpushed.txt"), []byte("local commit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(copyDir, "jj", "commit", "-m", "advance copy without a push")
	before, unpushed := revision(copyDir, "@"), revision(copyDir, "@-")
	if unpushed == first || unpushed == next {
		t.Fatalf("no distinct unpushed revision: %s", unpushed)
	}
	if _, err := git.Try(remoteDir, "git", remoteArg, "cat-file", "-e", unpushed+"^{commit}"); err == nil {
		t.Fatalf("the original remote already contains the unpushed parent %s", unpushed)
	}
	draft := filepath.Join(copyDir, "tracked.txt")
	if err := os.WriteFile(draft, []byte("dirty tracked draft\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if unavailable {
		next = strings.Repeat("d", len(first))
		if _, err := git.Try(shared.Clone, "git", "cat-file", "-e", next); err == nil {
			t.Fatal("the missing revision is present in the clone")
		}
		if _, err := git.Try(remoteDir, "git", remoteArg, "cat-file", "-e", next); err == nil {
			t.Fatal("the missing revision is present at the origin")
		}
	}
	loc, err = launch(next, 2, workerRole)
	var failed []string
	if err != nil {
		failed = append(failed, "relaunch succeeds")
	} else {
		start(copyDir)
		if err := rt.Release(ctx, runtime.Known{Claim: loc.Claim, Locator: &loc}); err != nil {
			t.Fatal(err)
		}
	}
	if revision(copyDir, "@") != before {
		failed = append(failed, "revision")
	}
	if revision(copyDir, "@-") != unpushed {
		failed = append(failed, "unpushed commit")
	}
	if got, err := os.ReadFile(draft); err != nil || string(got) != "dirty tracked draft\n" {
		failed = append(failed, "draft bytes")
	}
	if head := git.Run(shared.Dir, "git", "rev-parse", "HEAD"); head != sharedHead {
		t.Errorf("the role changed the shared issue Git HEAD from %s to %s", sharedHead, head)
	}
	if got, err := os.ReadFile(filepath.Join(shared.Dir, "tracked.txt")); err != nil || string(got) != string(sharedDraft) {
		t.Errorf("the role changed the shared issue draft: read %q, %v; want %q", got, err, sharedDraft)
	}
	if !slices.Equal(failed, wantFailures) {
		t.Errorf("launch at %s: failed checks %v, want %v; launch error %v", next, failed, wantFailures, err)
	}
	t.Logf("second launch requested %s after unpushed %s, fault %q fired checks %v", next, unpushed, fault, failed)
	if fault != "" {
		return
	}
	if unavailable {
		bound.PullRequest = 1
		_, err := launch(next, 3, claim.RoleReviewer)
		var missing runtime.MissingCheckout
		if !errors.As(err, &missing) || missing.CheckoutMismatchRevision() != next {
			t.Fatalf("review of missing revision %s returned %v, want a checkout mismatch", next, err)
		}
		t.Logf("the required review returned a checkout mismatch for %s", missing.CheckoutMismatchRevision())
		return
	}
	if err := os.Remove(filepath.Join(copyDir, ".git")); err != nil {
		t.Fatal(err)
	}
	if _, gitErr := git.Try(copyDir, "git", "rev-parse", "--absolute-git-dir"); gitErr == nil {
		t.Fatal("Git can still open the deliberately broken copy")
	}
	_, err = launch(next, 3, workerRole)
	var missing runtime.MissingCheckout
	if !errors.Is(err, workspace.ErrWorkspaceUnopenable) || !strings.Contains(err.Error(), copyDir) || errors.As(err, &missing) {
		t.Fatalf("unopenable workspace launch returned %v, want a readable workspace-open failure for %s distinct from an absent revision", err, copyDir)
	}
	t.Logf("unopenable workspace returned %v", err)
}

type r44LocalReviewActs struct {
	ownActs
	remote string
}

func (a r44LocalReviewActs) PrepareReview(ctx context.Context, stateDir string, review reviewObjects, origin reviewOrigin, log paneuser.Lines) error {
	origin.URL = a.remote
	return a.ownActs.PrepareReview(ctx, stateDir, review, origin, log)
}
