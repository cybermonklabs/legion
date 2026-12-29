//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

//nolint:paralleltest // The live driver supplies a private evidence directory and worker environment.
func TestIssueBranchAfterMergeLive(t *testing.T) {
	if os.Getenv("ISSUE_BRANCH_AFTER_MERGE_LIVE") != "1" {
		t.Skip("run scripts/e2e/issue-branch-after-merge.sh")
	}
	t.Setenv("LEGION_E2E_CAPTURE_TASK_PROMPT", "1")
	f := newComposedOutside(t, "issue-branch-after-merge")
	issue := f.issue(f.home, "Continue after protected delivery", "backlog", "")
	listener := f.deliveryListener()
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(issue.Key), composedSourceRepo)
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	approved := f.home.issue(issue.Key)
	team := f.planTeam(f.home, issue.Key)
	branch := claim.IssueBranch(issue.Key)
	pull := f.openDeliveryPull(listener, issue.Key, branch, "main")
	testwait.Eventually(t, "Dispatch to record the original open pull", func() bool {
		return slices.ContainsFunc(f.workflow("open-pull", issue.Key).PullRequests, func(p composedOutsidePull) bool {
			return p.Repository == composedSourceRepo && p.Number == pull.number && p.Head == pull.head
		})
	})

	implementation := composedOutsideTask("work")
	implementation["repository"], implementation["pull_request"], implementation["merges"] = composedSourceRepo, pull.number, true
	review := composedTaskAs("review", "reviewer")
	review["attests"] = []string{"work"}
	markdown := composedPlanMarkdown("work", "review")
	artifact := f.publishPlan("first-plan", team, issue.Key, markdown)
	f.selectAs("select-original-plan", team, issue.Key, uuid.NewString(),
		composedPlanBody("owner", artifact, 1, implementation, review), http.StatusOK)
	worker := f.worker(f.home, issue.Key, claim.RoleImplementer)
	f.assertStart(worker, issue.Key, f.workflow("original-work", issue.Key).slot(t, "work"))
	work := f.report(worker, report.Facts{Summary: "Deliver the change", Commit: pull.head, Body: `{}`, PullRequest: pull.result()})
	reviewer := f.worker(f.home, issue.Key, claim.RoleReviewer)
	f.assertStart(reviewer, issue.Key, f.workflow("original-review", issue.Key).slot(t, "review"))

	git := fixturegit.Isolated(t, t.TempDir()).With("GIT_ALLOW_PROTOCOL=file")
	squash := squashForNextChange(t, f, listener, git, pull)
	readWorkflow := func(label string) dispatch.WorkflowSnapshot {
		var snapshot dispatch.WorkflowSnapshot
		body := f.call(label, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, http.StatusOK)
		if err := json.Unmarshal(body, &snapshot); err != nil || snapshot.Issue != issue.Key {
			t.Fatalf("read workflow for %s: %v, %s", issue.Key, err, body)
		}
		return snapshot
	}
	testwait.Eventually(t, "the exact implementation to stand as delivered", func() bool {
		return slices.ContainsFunc(readWorkflow("protected-delivery").Attempts, func(a dispatch.WorkflowAttempt) bool {
			return a.ID == work.Run && a.Delivered && a.Report != nil && a.Report.ID == work.ID
		})
	})

	decoy := f.openDeliveryPull(listener, issue.Key, branch+".decoy", "main")
	later := f.landDeliveryPull(listener, "unrelated-merge", decoy, true)
	if later.Merge == squash || later.Merge == pull.head || f.gitHome.Head(t, branch) != pull.head {
		t.Fatalf("want main advanced independently of the first merge and origin/%s still at %s", branch, pull.head)
	}
	failure := f.report(reviewer, report.Facts{Summary: "Delivered work needs a correction", Commit: pull.head, Verdict: "fail",
		FailedTasks: []string{"work"}, Body: `{}`})
	before := readWorkflow("defect-on-original-attempt")
	if !slices.ContainsFunc(before.Defects, func(d dispatch.WorkflowDefect) bool {
		return d.Attempt == work.Run && d.Receipt == failure.ID
	}) {
		t.Fatalf("the late failure %s did not record a defect on delivered attempt %s: %+v", failure.ID, work.Run, before.Defects)
	}

	remedy := composedOutsideTask("next")
	remedy["fixes_defect"] = failure.ID
	markdown += fmt.Sprintf(":::plan_task{#next role=\"implementer\" fixes_defect=\"%s\"}\nCorrect the delivered change.\n:::\n", failure.ID)
	if nextArtifact := f.publishPlan("next-plan", team, issue.Key, markdown); nextArtifact != artifact {
		t.Fatalf("the next change used a different plan document: %s, want %s", nextArtifact, artifact)
	}
	plan := uuid.NewString()
	f.selectAs("authorize-next-change", team, issue.Key, plan,
		composedPlanBody("owner", artifact, 2, implementation, review, remedy), http.StatusOK)
	next := f.worker(f.home, issue.Key, claim.RoleImplementer, worker.start.Claim)
	f.assertStart(next, issue.Key, f.workflow("next-change-launch", issue.Key).slot(t, "next"))
	after := readWorkflow("authorized-next-change")
	if next.start.Attempt == work.Run || next.start.TeamIssue != issue.Key || after.Plan == nil || after.Plan.ID != plan ||
		!slices.ContainsFunc(after.Attempts, func(a dispatch.WorkflowAttempt) bool {
			return a.ID == next.start.Attempt && a.PlanID == plan && a.Definition.FixesDefect == failure.ID &&
				slices.ContainsFunc(a.Launches, func(l dispatch.WorkflowLaunch) bool {
					return l.Number == next.start.Launch && l.Session == next.start.Session && l.BindingID == next.start.BindingID
				})
		}) || !slices.ContainsFunc(after.Attempts, func(a dispatch.WorkflowAttempt) bool {
		return a.ID == work.Run && a.Delivered && a.Report != nil && a.Report.ID == work.ID
	}) {
		t.Fatalf("the next change did not launch under the new authorized plan while preserving the original delivery: %+v", next.start)
	}
	if current := f.home.issue(issue.Key); !sameComposedParent(current.Parent, approved.Parent) {
		t.Fatalf("the next change reparented %s: %+v", issue.Key, current)
	}
	composedCapture(t, "next-change-prompt.json", map[string]any{"issue": issue.Key, "attempt": next.start.Attempt, "prompt": next.start.Prompt})
	if !strings.Contains(next.start.Prompt, issue.Key) {
		t.Fatalf("the delivered next-change brief did not name %s: %q", issue.Key, next.start.Prompt)
	}
	branch, base, head := nextChangeMergeFromPrompt(t, f, next.start.Prompt, pull, decoy, squash)
	if tip := f.gitHome.Head(t, branch); tip != head {
		t.Fatalf("the launch changed origin/%s to %s before the worker ran the command, want %s", branch, tip, head)
	}
	checkNextChangeWorkingCopy(t, f, git, issue.Key, branch, base, head, squash, later.Merge)
	f.finish([]composedWorkerStart{worker.start, reviewer.start, next.start}, []report.Receipt{work, failure})
}

func squashForNextChange(t *testing.T, f *composedOutside, listener *statesListener, git fixturegit.Runner, pull composedPull) string {
	t.Helper()
	origin := f.gitHome.Dir()
	before := f.gitHome.Head(t, pull.base)
	squash := git.Run(origin, "git", "commit-tree", pull.head+"^{tree}", "-p", before, "-m", fmt.Sprintf("Squash pull request #%d", pull.number))
	git.Run(origin, "git", "update-ref", "refs/heads/"+pull.base, squash, before)
	if squash == pull.head || f.gitHome.Head(t, pull.base) != squash {
		t.Fatalf("protecting %s did not create a distinct squash of %s: %s", pull.base, pull.head, squash)
	}
	object := maps.Clone(pull.object)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	object["state"], object["merged"], object["merge_commit_sha"] = "closed", true, squash
	object["merged_at"], object["closed_at"], object["updated_at"] = now, now, now
	f.deliveryObservation(listener, "closed", pull, object)
	want := composedFinalization{Repository: composedSourceRepo, Number: pull.number, Head: pull.head,
		Merge: squash, State: "merged", Base: pull.base, Protected: true}
	testwait.Eventually(t, "Dispatch to publish the original issue's exact protected squash", func() bool {
		for _, event := range scratchEventsOf(t, f.board.base, pull.issue) {
			if event.Type != "pull_request.finalized" {
				continue
			}
			var got composedFinalization
			if err := json.Unmarshal(event.Payload, &got); err != nil {
				t.Fatal(err)
			}
			if got == want && event.ID > 0 && event.Actor == (scratchActor{Kind: "system", ID: "pull-request-finalized"}) {
				composedCapture(t, "prior-protected-merge.json", event)
				return true
			}
		}
		return false
	})
	return squash
}

var nextChangePullLink = regexp.MustCompile(`\]\((https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[0-9]+)\)`)

func nextChangeMergeFromPrompt(t *testing.T, f *composedOutside, prompt string, pull, decoy composedPull, squash string) (branch, base, head string) {
	t.Helper()
	want := fmt.Sprintf("https://github.com/%s/pull/%d", composedSourceRepo, pull.number)
	unrelated := fmt.Sprintf("https://github.com/%s/pull/%d", composedSourceRepo, decoy.number)
	links := nextChangePullLink.FindAllStringSubmatch(prompt, -1)
	if len(links) != 1 || links[0][1] != want || strings.Contains(prompt, unrelated) {
		t.Fatalf("earlier merge link in the delivered brief = %v, want only %s: %q", links, want, prompt)
	}
	target, err := url.Parse(links[0][1])
	if err != nil {
		t.Fatal(err)
	}
	apiPath := "/repos" + strings.Replace(target.Path, "/pull/", "/pulls/", 1)
	var record struct {
		Number int    `json:"number"`
		Merged bool   `json:"merged"`
		Merge  string `json:"merge_commit_sha"`
		Head   struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	status, body := dispatchAnswerWith(t, f.home.github, http.MethodGet, apiPath, nil, func(*http.Request) {})
	if err := json.Unmarshal(body, &record); status != http.StatusOK || err != nil || !record.Merged ||
		record.Number != pull.number || record.Merge != squash || record.Head.SHA != pull.head ||
		record.Head.Ref != pull.branch || record.Base.Ref != pull.base {
		t.Fatalf("the earlier merge link did not resolve to the witnessed head, branch and protected base: HTTP %d %s", status, body)
	}
	composedCapture(t, "resolved-prior-merge.json", json.RawMessage(body))
	return record.Head.Ref, record.Base.Ref, record.Head.SHA
}

func checkNextChangeWorkingCopy(t *testing.T, f *composedOutside, git fixturegit.Runner, issue, branch, base, head, squash, liveBase string) {
	t.Helper()
	root := t.TempDir()
	ws, err := workspace.Location(root, ghrepo.MustParse(composedSourceRepo), issue)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Dir(ws.Clone), filepath.Dir(ws.Dir)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	origin := "file://" + f.gitHome.Dir()
	githubURL := workspace.GitHubURL(ws.Repo)
	git.Run(root, "jj", "git", "clone", "--colocate", origin, ws.Clone)
	git.Run(ws.Clone, "git", "config", "url."+origin+".insteadOf", githubURL)
	git.Run(ws.Clone, "git", "config", "remote.origin.url", githubURL)
	git.Run(ws.Clone, "jj", "workspace", "add", "--name", filepath.Base(ws.Dir), "-r", head, ws.Dir)
	parent := func() string { return git.Run(ws.Dir, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id") }
	if start := parent(); start != head {
		t.Fatalf("the workspace starts at %s, want the final reviewed head %s", start, head)
	}
	binary := buildLegion(t)
	checkout := git.With("LEGION_WORKSPACE=" + ws.Dir)
	command := []string{binary, "working-copy", "--branch", branch, "--base", base, "--merged-head"}
	wrongResult, wrongErr := checkout.Try(ws.Dir, append(slices.Clone(command), squash)...)
	if tip, local := f.gitHome.Head(t, branch), parent(); tip != head || local != head {
		t.Fatalf("the squash commit was enough to move the branch or workspace: ref %s, parent %s, want both %s (command %v, %s)", tip, local, head, wrongErr, wrongResult)
	}
	if wrongErr != nil {
		t.Fatalf("the wrong-head control could not run the real command: %v, %s", wrongErr, wrongResult)
	}
	composedCapture(t, "squash-head-control.json", map[string]string{"requested_head": squash, "branch_tip": head, "workspace_parent": head, "output": wrongResult})
	if stdout := checkout.Out(ws.Dir, append(command, head)...); stdout != ws.Dir+"\n" {
		t.Fatalf("legion working-copy printed %q, want %q", stdout, ws.Dir+"\n")
	}
	if tip, local, remoteBase := f.gitHome.Head(t, branch), parent(), f.gitHome.Head(t, base); tip != liveBase || local != liveBase || remoteBase != liveBase {
		t.Fatalf("origin/%s is %s, the working-copy parent is %s, and origin/%s is %s, want all three at the current base %s", branch, tip, local, base, remoteBase, liveBase)
	}
	composedCapture(t, "working-copy-at-base.json", map[string]string{"branch": branch, "base": base, "final_pull_head": head,
		"branch_tip": liveBase, "workspace_parent": liveBase, "workspace": ws.Dir})
}
