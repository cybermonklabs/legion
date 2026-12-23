//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

// TestProdRunRehearsalLive uses a fresh Dispatch issue and the real architect's plan tool. The
// protected-merge acceptance run must not use this local GitHub fixture.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestProdRunRehearsalLive(t *testing.T) {
	r := startRig(t, rigOptions{script: "scripts/e2e/prod-run.sh", model: rigModelGateway, dispatch: true})
	const project = "PRODRUN"
	const key = project + "-1"
	r.cfg.Project = project
	r.cfg.Projects = map[string]config.Project{project: {}}
	var err error
	r.project, err = claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	r.cfg.DispatchURL = r.scratch.base
	writeProofFile(t, r.cfg.DispatchTokenFile, r.scratch.token+"\n")
	scratchProject(t, r.scratch.base, project, liveRepo)
	board := &personHandoverRig{t: t, baseURL: r.scratch.base, cfg: r.cfg}
	github := &tasksRig{repo: githubtest.GitRepository(t, "acme", "widgets", "main"), merged: map[int]string{}}
	r.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, request *http.Request) {
		// The GitHub fixture handles ref reads and writes, but not the deletion route.
		if request.Method == http.MethodDelete && request.URL.Path == "/repos/"+liveRepo+"/git/refs/heads/legion/"+key {
			cmd := exec.CommandContext(request.Context(), "git", "-C", github.repo.Dir(), "update-ref", "-d", "refs/heads/legion/"+key)
			if err := cmd.Run(); err != nil {
				http.Error(w, "could not delete the owned fixture branch", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if request.Method != http.MethodGet || !strings.HasPrefix(request.URL.Path, "/repos/"+liveRepo+"/git/matching-refs/") {
			github.serveGitHub(w, request)
			return
		}
		prefix := strings.TrimPrefix(request.URL.Path, "/repos/"+liveRepo+"/git/matching-refs/")
		if prefix != "heads/legion/"+key {
			http.Error(w, "not the fixture's branch prefix", http.StatusBadRequest)
			return
		}
		git := exec.CommandContext(request.Context(), "git", "-C", github.repo.Dir(), "for-each-ref", "--format=%(refname)", "refs/"+prefix)
		output, err := git.Output()
		if err != nil {
			http.Error(w, "could not enumerate fixture branches", http.StatusInternalServerError)
			return
		}
		refs := make([]map[string]string, 0)
		for _, ref := range strings.Fields(string(output)) {
			refs = append(refs, map[string]string{"ref": ref})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(refs)
	}})
	cli := cliShell{t: t, dir: t.TempDir(), session: "run-observer", base: r.scratch.base, token: r.scratch.token}
	root := liveCLICheckout(t)
	runDir := filepath.Join(r.evidence, "lifecycle")
	runner := func(subcommand string, args ...string) (cliOutput, int) {
		return cli.bun([]string{
			"STAGING_RUN_TARGET=scratch", "STAGING_RUN_PROJECT=" + project, "STAGING_RUN_REPOSITORY=" + liveRepo,
			"STAGING_RUN_DISPATCH_URL=" + r.scratch.base, "STAGING_RUN_SCRATCH_TOKEN=" + r.scratch.token,
			"STAGING_RUN_GITHUB_URL=" + r.githubAPI,
		}, filepath.Join(root, "scripts/e2e/staging-run.ts"), append([]string{subcommand, "--run-dir", runDir}, args...)...)
	}
	specFile := filepath.Join(cli.dir, "spec.md")
	planFile := filepath.Join(cli.dir, "plan.md")
	writeProofFile(t, specFile, "# Fixture work\n\nWrite the left and right fixture independently. Test and review the combined result before accepting it.\n")
	writeProofFile(t, planFile, prodRunRehearsalPlan(key))
	cleaned := false
	t.Cleanup(func() {
		if !cleaned {
			out, status := runner("cleanup", "--abort")
			if status != 0 {
				t.Logf("scratch runner abort cleanup exited %d: %s%s", status, out.stdout, out.stderr)
			}
		}
	})
	if out, status := runner("create", "--case", "run-1-rehearsal", "--spec-file", specFile, "--plan-file", planFile); status != 0 {
		t.Fatalf("scratch runner create exited %d: %s%s", status, out.stdout, out.stderr)
	}
	issue := board.issue(key)
	if issue.Key != key {
		t.Fatalf("scratch project unexpectedly assigned issue %s, want %s", issue.Key, key)
	}
	board.approve(issue.PrimaryArtifactID)

	// This fixture's GitHub credentials do not leave loopback. The test never sends a real App's
	// token through the fixture. A real bare repository supplies each branch read and write.
	git := fixturegit.Isolated(t, filepath.Join(t.TempDir(), "git-home"))
	workspace := r.rt.workDir(liveRepo, key)
	if err := os.MkdirAll(filepath.Dir(workspace), 0o700); err != nil {
		t.Fatal(err)
	}
	git.Run(filepath.Dir(workspace), "git", "clone", github.repo.Dir(), workspace)
	git.Run(workspace, "git", "config", "user.name", "Scratch run")
	git.Run(workspace, "git", "config", "user.email", "scratch@example.invalid")

	command := dispatchCLI(root)
	for filename, args := range map[string][]string{
		"dispatch-identity.txt": {"whoami"},
		"plan-v1.md":            {"doc-read", "--issue", key, "--artifact", "plan-md", "--version", "1"},
	} {
		out, status := cli.bun(nil, command, args...)
		if status != 0 {
			t.Fatalf("scratch CLI %v failed: %s%s", args, out.stdout, out.stderr)
		}
		writeProofFile(t, filepath.Join(r.evidence, filename), string(out.stdout))
	}
	r.cfg.InstructionsPath = filepath.Join(t.TempDir(), "rehearsal.md")
	writeProofFile(t, r.cfg.InstructionsPath, fmt.Sprintf(`# Scratch plan admission rehearsal

For the architect of %s: this is a test project. The scratch person has approved the primary document, and plan.md version 1 already holds the proposed plan.
Read it, then use your real legion tool's register_plan with issue %s, artifactId plan-md and version 1. Make no change to that plan and do not replace it with another plan if the daemon refuses.
If the plan registers, register the already approved specification in the normal way. Do not set the issue done yourself. Do not communicate outside this test issue.
`, key, key))
	r.boot()
	if out, status := runner("start"); status != 0 {
		t.Fatalf("scratch runner start exited %d: %s%s", status, out.stdout, out.stderr)
	}
	token := r.token(key, claim.RoleArchitect)
	if out, status := runner("watch", "--until-role", "architect", "--timeout", "180"); status != 0 {
		t.Fatalf("scratch runner watch exited %d: %s%s", status, out.stdout, out.stderr)
	}

	deadline := time.NewTimer(5 * time.Minute)
	defer deadline.Stop()
	interval := time.NewTicker(time.Second)
	defer interval.Stop()
	// The architect's register_plan answer is read by lib/plan-answer.ts, which binds the legion tool's
	// result to the register_plan call by its id, as single-node-acceptance.sh reads it; it exits 1
	// while the session holds no answer. This rehearsal judges the answer's text itself.
	reader := filepath.Join(root, "scripts/e2e/lib/plan-answer.ts")
	var refusal string
	for refusal == "" {
		select {
		case <-deadline.C:
			t.Fatalf("the actual architect %s did not receive the joined-plan refusal; read the architect pane and daemon logs", token)
		case <-interval.C:
			holder, ok := r.heldClaim(token)
			if !ok || holder.SessionFile == "" {
				continue
			}
			out, status := cli.bun(nil, reader, holder.SessionFile)
			if status == 1 {
				continue
			}
			if status != 0 {
				t.Fatalf("lib/plan-answer.ts exited %d: %s%s", status, out.stdout, out.stderr)
			}
			answer := strings.TrimSuffix(string(out.stdout), "\n")
			if !strings.Contains(answer, "PLAN_REFUSED") || !strings.Contains(answer, "tester+reviewer") || !strings.Contains(answer, "together") {
				t.Fatalf("the architect's register_plan answer is not the joined-plan refusal: %s", answer)
			}
			refusal = answer
		}
	}
	writeProofFile(t, filepath.Join(r.evidence, "register-plan-refusal.txt"), refusal+"\n")
	out, status := cli.bun(nil, command, "steps", "--issue", key)
	if status != 0 {
		t.Fatalf("Dispatch steps after the refusal: %s%s", out.stdout, out.stderr)
	}
	writeProofFile(t, filepath.Join(r.evidence, "steps-after-refusal.txt"), string(out.stdout))
	// No role but the architect launched for the issue, read after the refusal, after the capture
	// and after the cleanup, so a launch while the run went on is seen.
	onlyArchitect := func(when string) {
		t.Helper()
		for _, launched := range r.rt.Launches() {
			if launched.Issue == key && launched.Role != claim.RoleArchitect {
				t.Fatalf("the refused plan launched an unexpected role %s (read %s)", launched.Role, when)
			}
		}
	}
	onlyArchitect("after the refusal")
	if out, status := runner("capture", "--label", "joined-refused"); status != 0 {
		t.Fatalf("scratch runner capture exited %d: %s%s", status, out.stdout, out.stderr)
	}
	onlyArchitect("after the capture")
	// The cleanup's removal of the owned branch is read only once the branch was seen to exist.
	branchExists := func() bool {
		return exec.Command("git", "-C", github.repo.Dir(), "show-ref", "--verify", "refs/heads/legion/"+key).Run() == nil
	}
	if !branchExists() {
		t.Fatalf("the owned fixture branch legion/%s does not exist before the cleanup", key)
	}
	if out, status := runner("cleanup"); status != 0 {
		t.Fatalf("scratch runner cleanup exited %d: %s%s", status, out.stdout, out.stderr)
	}
	cleaned = true
	onlyArchitect("after the cleanup")
	if status := board.issue(key).Status; status != "backlog" {
		t.Fatalf("the cleaned scratch issue is %s, want backlog", status)
	}
	if branchExists() {
		t.Fatal("cleanup left the owned fixture branch")
	}
	t.Logf("REHEARSAL: %s approved; real architect received the joined-plan refusal; no work or merge step launched", key)
}

func prodRunRehearsalPlan(issue string) string {
	return fmt.Sprintf(`:::plan_task{#left steps="implementer"}
Add the left fixture on this task's branch and push the exact reported head.
:::

:::plan_task{#right steps="implementer"}
Add the right fixture on this task's branch and push the exact reported head.
:::

:::plan_task{#joined needs="dispatch://%s/artifact/plan-md#b-left dispatch://%s/artifact/plan-md#b-right" steps="tester+reviewer acceptance:owner"}
Test both fixtures and review both changes at the same joined head, then accept and merge the joined task.
:::
`, issue, issue)
}
