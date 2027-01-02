package daemon

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

var ordinaryRequiredRevision = regexp.MustCompile(`(?m)^Required result from \S+ \([^)]+\) at ([0-9a-f]{40})\.$`)

func TestAJoinWithItsOwnMergeTaskOpensItsPullRequestAfterJoiningItsInputs(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t)
	activateOrdinaryRuntime(t, r)
	base := r.repo.Head(t, "main")
	ref := "dispatch://" + r.key + "/artifact/plan-md#b-"
	md := `:::plan_task{#a role="implementer" workspace="worktree"}
Implement A.
:::

:::plan_task{#b role="implementer" workspace="worktree"}
Implement B.
:::

:::plan_task{#c role="implementer" workspace="worktree"}
Implement C.
:::

` + fmt.Sprintf(`:::plan_task{#d role="implementer" workspace="worktree" needs=%q}
Join A and C.
:::

:::plan_task{#e role="implementer" workspace="worktree" needs=%q}
Join D with B.
:::

:::plan_task{#deliver-b role="merger" merge_of="b"}
Deliver B.
:::

:::plan_task{#deliver-e role="merger" merge_of="e"}
Deliver E.
:::
`, ref+"a "+ref+"c", ref+"d "+ref+"b")
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		md += fmt.Sprintf("\n:::plan_task{#review-%s role=\"reviewer\" needs=%q attests=%q}\nReview %s independently.\n:::\n", id, ref+id, ref+id, id)
	}
	if status, body := r.registerPlan(r.document("plan.md", md), 1); status != http.StatusOK {
		t.Fatalf("register the two-join plan: HTTP %d %s", status, body)
	}
	approveTypedPlan(r)

	heads := make(map[string]string)
	pulls := make(map[string]int)
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		worker := takeAttestationTask(r, client, id, claim.RoleImplementer, base, 0)
		branch := ordinaryAgentBranch(t, worker)
		if id == "d" || id == "e" {
			r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+branch, worker.placement.Revision)
			for _, input := range ordinaryRequiredRevision.FindAllStringSubmatch(worker.message, -1) {
				mergeAttestationInput(r, branch, input[1])
			}
		} else {
			r.repo.Commit(t, branch, map[string]string{id + ".txt": id + "\n"}, "Implement "+id)
		}
		head := r.repo.Head(t, branch)
		heads[id] = head
		facts := report.Facts{Summary: "Prepared " + id, Commit: head, Body: "{}"}
		if ordinaryAgentPreparesPull(worker, true) {
			_, number := attestationPull(r, branch, head, base)
			pulls[id] = number
			facts.PullRequest = &report.ResultPullRequest{Repository: liveRepo, Number: number}
		}
		if id == "e" {
			if pulls["b"] == 0 || pulls["e"] == 0 || pulls["b"] == pulls["e"] || len(r.repo.PullRequests()) != 2 {
				t.Fatalf("B and E did not open their own two pull requests: %v", pulls)
			}
			var opened struct {
				Head, Base struct {
					SHA string `json:"sha"`
					Ref string `json:"ref"`
				}
			}
			r.hub("join", http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, pulls["e"]), nil, http.StatusOK, &opened)
			if opened.Head.SHA != head || opened.Head.Ref != branch || opened.Base.SHA != base || opened.Base.Ref != "main" {
				t.Fatalf("E's pull request has the wrong source or base: %+v", opened)
			}
			commits, err := r.repo.PullCommits(opened.Base.SHA, opened.Head.SHA)
			if err != nil {
				t.Fatal(err)
			}
			for _, input := range []string{"d", "b", "a", "c"} {
				if !slices.ContainsFunc(commits, func(commit map[string]any) bool { return commit["sha"] == heads[input] }) {
					t.Fatalf("E's pull request opened without the joined commit of %s at %s: pull #%d at %s", input, heads[input], pulls["e"], head)
				}
			}
		}
		worker.submit(t, client, facts)
		worker.worker.endTurn()
	}
}

func TestNamedMergeCompletesUnchangedWorkWithoutAPull(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t)
	activateOrdinaryRuntime(t, r)
	base := r.repo.Head(t, "main")
	ref := "dispatch://" + r.key + "/artifact/plan-md#b-"
	md := `:::plan_task{#notes role="implementer" workspace="worktree"}
Write the input without opening a pull request.
:::

:::plan_task{#unchanged role="implementer" workspace="worktree"}
Inspect the repository and report if there is no change.
:::

:::plan_task{#deliver role="merger" merge_of="unchanged" workspace="worktree"}
Deliver the inspected work if it changed.
:::

` + fmt.Sprintf(`:::plan_task{#consume role="implementer" workspace="worktree" needs=%q}
Use the unchanged delivery.
:::
`, ref+"deliver")
	if status, body := r.registerPlan(r.document("plan.md", md), 1); status != http.StatusOK {
		t.Fatalf("register the unchanged delivery plan: HTTP %d %s", status, body)
	}
	approveTypedPlan(r)

	notes := takeAttestationTask(r, client, "notes", claim.RoleImplementer, base, 0)
	branch := ordinaryAgentBranch(t, notes)
	head := r.repo.Commit(t, branch, map[string]string{"notes.txt": "Only an input.\n"}, "Record the input")
	if ordinaryAgentPreparesPull(notes, true) {
		attestationPull(r, branch, head, base)
	}
	if opened := r.repo.PullRequests(); len(opened) != 0 {
		t.Fatalf("a non-merging task opened a pull request: %+v", opened)
	}
	notes.submit(t, client, report.Facts{Summary: "Recorded the input", Commit: head, Body: "{}"})
	notes.worker.endTurn()

	unchanged := takeAttestationTask(r, client, "unchanged", claim.RoleImplementer, base, 0)
	if ordinaryAgentPreparesPull(unchanged, false) {
		branch := ordinaryAgentBranch(t, unchanged)
		tree := r.git.Run(r.repo.Dir(), "git", "rev-parse", base+"^{tree}")
		empty := r.git.Run(r.repo.Dir(), "git", "commit-tree", tree, "-p", base, "-m", "Prepare unchanged work")
		r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+branch, empty)
		attestationPull(r, branch, empty, base)
	}
	if opened := r.repo.PullRequests(); len(opened) != 0 {
		t.Fatalf("unchanged work opened a pull request: %+v", opened)
	}
	receipt := unchanged.submit(t, client, report.Facts{Summary: "The inspected revision requires no change", Body: "{}"})
	if receipt.Commit != "" || receipt.PullRequest != nil {
		t.Fatalf("the unchanged report acquired delivery evidence: %+v", receipt)
	}
	unchanged.worker.endTurn()
	merger := takeAttestationTask(r, client, "deliver", claim.RoleMerger, base, 0)
	merger.submit(t, client, report.Facts{Summary: "There is no change to deliver"})
	merger.worker.endTurn()
	consumer := takeAttestationTask(r, client, "consume", claim.RoleImplementer, base, 0)
	if opened := r.repo.PullRequests(); len(opened) != 0 || r.repo.Head(t, "main") != base || consumer.placement.CheckoutRevision != base {
		t.Fatalf("the unchanged delivery required a pull or protected write: pulls=%+v, main=%s, checkout=%+v", opened, r.repo.Head(t, "main"), consumer.placement)
	}
	consumer.worker.endTurn()
}

func activateOrdinaryRuntime(t *testing.T, r *tasksRig) {
	t.Helper()
	db := attestationProvider(r)
	fence := uuid.NewString()
	var readers []string
	if err := db.QueryRow(t.Context(), `select public.begin_named_merge_activation($1)::text[]`, fence).Scan(&readers); err != nil || readers == nil || len(readers) != 0 {
		t.Fatalf("start named merge activation with one current Dispatch reader: predecessors=%v, err=%v", readers, err)
	}
	var active bool
	if err := db.QueryRow(t.Context(), `select public.finish_named_merge_activation($1, array[]::uuid[])`, fence).Scan(&active); err != nil || !active {
		t.Fatalf("complete named merge activation: active=%t, err=%v", active, err)
	}
}

func ordinaryAgentBranch(t *testing.T, worker attestationTask) string {
	t.Helper()
	if branch := briefBranch.FindStringSubmatch(worker.message); branch != nil {
		return branch[1]
	}
	t.Fatalf("the task's agent received no working branch: %s", worker.message)
	return ""
}

func ordinaryAgentPreparesPull(worker attestationTask, changed bool) bool {
	for line := range strings.SplitSeq(worker.message, "\n") {
		if strings.Contains(strings.ToLower(line), "prepare or reuse its pull request before reporting") {
			return changed || !strings.Contains(line, "If your work changes the repository")
		}
	}
	return false
}
