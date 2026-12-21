//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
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
	issue := board.create(asPerson, "Independent fixtures and one combined proof", map[string]any{
		"spec":   "# Fixture work\n\nWrite the left and right fixture independently. Test and review the combined result before accepting it.\n",
		"labels": []string{"legion"},
	})
	if issue.Key != key {
		t.Fatalf("scratch project unexpectedly assigned issue %s, want %s", issue.Key, key)
	}
	board.approve(issue.PrimaryArtifactID)

	github := &tasksRig{repo: githubtest.GitRepository(t, "acme", "widgets", "main"), merged: map[int]string{}}
	r.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: github.serveGitHub})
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

	cli := cliShell{t: t, dir: t.TempDir(), session: "run-observer", base: r.scratch.base, token: r.scratch.token}
	command := dispatchCLI(liveCLICheckout(t))
	if out, status := cli.bun(nil, command, "artifact", "--issue", key, "--name", "plan.md", "--content", prodRunRehearsalPlan(key)); status != 0 {
		t.Fatalf("scratch plan creation via Dispatch CLI exited %d: %s%s", status, out.stdout, out.stderr)
	}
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
	setDispatchStatus(t, r.scratch.base, key, "todo")
	token := r.token(key, claim.RoleArchitect)

	deadline := time.NewTimer(5 * time.Minute)
	defer deadline.Stop()
	interval := time.NewTicker(time.Second)
	defer interval.Stop()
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
			data, err := os.ReadFile(holder.SessionFile)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			refusal = prodRunJoinRefusal(data)
		}
	}
	writeProofFile(t, filepath.Join(r.evidence, "register-plan-refusal.txt"), refusal+"\n")
	out, status := cli.bun(nil, command, "steps", "--issue", key)
	if status != 0 {
		t.Fatalf("Dispatch steps after the refusal: %s%s", out.stdout, out.stderr)
	}
	writeProofFile(t, filepath.Join(r.evidence, "steps-after-refusal.txt"), string(out.stdout))
	for _, launched := range r.rt.Launches() {
		if launched.Issue == key && launched.Role != claim.RoleArchitect {
			t.Fatalf("the refused plan launched an unexpected role: %s", launched.Role)
		}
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

func prodRunJoinRefusal(transcript []byte) string {
	for line := range strings.SplitSeq(string(transcript), "\n") {
		var row struct {
			Message struct {
				Role     string `json:"role"`
				ToolName string `json:"toolName"`
				Content  []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &row) != nil || row.Message.Role != "toolResult" || row.Message.ToolName != "legion" {
			continue
		}
		for _, content := range row.Message.Content {
			text := content.Text
			if strings.Contains(text, "PLAN_REFUSED") && strings.Contains(text, "tester+reviewer") && strings.Contains(text, "together") {
				return text
			}
		}
	}
	return ""
}
