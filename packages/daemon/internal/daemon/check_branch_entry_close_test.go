//go:build e2e

package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestNonMergingBranchEntryHoldsIssueCloseButNotPullMerge(t *testing.T) {
	t.Parallel()
	const checkA = "check-input"
	const checkB = doneByChecksBeforeCheck
	natsURL := workflowNATS(t)
	rank := &deliveryRankProof{liveProof: liveProof{t: t}, broker: natsURL}
	window := &rankWindow{t: t, repo: liveRepo, ci: rankCIRecords(t, natsURL)}
	window.origin()
	window.worker = window.startWorker()
	window.github = newRankWindowGitHub(t, liveRepo, window.base)
	gitHub := newDoneByChecksGitHubWith(t, doneByChecksGitHubOptions{base: window.base, repositoryID: doneByChecksRepoNodeID})
	gitHubURL, err := url.Parse(gitHub.url)
	if err != nil {
		t.Fatal(err)
	}
	gitHubREST := httputil.NewSingleHostReverseProxy(gitHubURL)
	windowAPI := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		path := req.URL.Path
		if path == "/graphql" || path == "/repos/"+liveRepo || strings.HasPrefix(path, "/app") || strings.HasSuffix(path, "/installation") ||
			strings.HasSuffix(path, "/rules/branches/main") || strings.Contains(path, "/check-runs") {
			window.github.serve(w, req)
			return
		}
		gitHubREST.ServeHTTP(w, req)
	}})
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: windowAPI})
	window.board = rank.withBoard(scratch)
	owner := seededOwnerStepsRig(t, newLiveProofWith(t, natsURL, false, true), scratch, 1, config.Project{},
		&stepRecordsGitHub{t: t, url: gitHub.url})
	r := &doneByChecksRig{stepRecordsRig: owner.stepRecordsRig, standIn: gitHub}
	r.person(http.MethodPut, "/api/v1/settings/delivery", map[string]any{
		"deploy_repo": liveRepo, "deploy_workflow_path": ".github/workflows/deploy.yaml", "production_job_names": []string{"deploy"},
		"pr_checks_workflow_path": ".github/workflows/ci.yaml", "population_authors": []string{stepRecordsPerson},
	}, http.StatusOK, nil)

	planDoc := owner.document("plan.md", fmt.Sprintf(`:::plan_task{#a steps="implementer"}
Prepare the input.
:::

:::plan_task{#b needs="dispatch://%s/artifact/plan-md#b-a" steps="reviewer acceptance:owner"}
Review and accept the combined work.
:::
`, r.key))
	head := window.commit(window.base, r.key+": prepare the input", map[string]string{"input.txt": "ready\n"})
	branchA, branchB := seedBranchEntryAcceptance(t, owner, planDoc, head)
	// Naming B in a check would let the gate's part rule mask a failure to apply checks by branch.
	fixedVerification := doneByChecksBeforeOnly
	verification := owner.document("verification.md", fixedVerification+fmt.Sprintf(`
:::check{#%s when="before_merge" surface="cli" run="go test ./input" branches="%s"}
The input passes its tests.
:::
`, checkA, branchA))
	approve := func(version int) {
		t.Helper()
		var review struct {
			Version int `json:"version"`
		}
		r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, &review)
		if review.Version != version {
			t.Fatalf("approved Verification version %d, want %d", review.Version, version)
		}
	}
	gitHub.commitOnBranch(branchA, head)
	title := r.key + ": Review the combined work"
	gitHub.open(r.number, branchB, head)
	gitHub.setPullProse(r.number, title, "Dispatch: "+r.key)
	window.github.put(rankWindowPull{Number: r.number, Head: head, HeadRef: branchB, BaseRef: "main", Title: title, ApprovedAt: time.Now().UTC()})
	window.passed(r.number, head)

	r.boot()
	architect := r.worker(claim.RoleArchitect)
	r.awaitProcessed("github", r.publishPull(r.number, "opened"))
	r.awaitAttribution()
	approve(1)
	if got := r.signOff(r.key); got != phase.Merging {
		t.Fatalf("owner accepted B into %s, want merging", got)
	}
	r.waitSteps("B's acceptance at the pull request head", func(read stepRecordsRead) error {
		var attempts []string
		for _, task := range read.Tasks {
			if task.Task != "b" {
				continue
			}
			for _, step := range task.Steps {
				if step.Kind != "step" || step.Type != "acceptance" {
					continue
				}
				end := "<none>"
				if step.EndCommit != nil {
					end = *step.EndCommit
				}
				if step.Role == "acceptance" && step.Result == "passed" && end == head {
					t.Logf("Dispatch recorded B's passed acceptance with EndCommit %s, matching its pull request head", end)
					return nil
				}
				attempts = append(attempts, fmt.Sprintf("attempt %d: role=%s result=%s end_commit=%s", step.Attempt, step.Role, step.Result, end))
			}
		}
		return fmt.Errorf("Dispatch has no passed acceptance of task B at %s; acceptance attempts: %v", head, attempts)
	})

	recordResult := func(verdict string) string {
		t.Helper()
		var response struct {
			Result struct {
				ID string `json:"id"`
			} `json:"result"`
		}
		r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/results", map[string]string{
			"check": checkB, "commit": head, "verdict": verdict, "surface": "cli", "run": "go test ./internal/widgets/",
			"observed": "the widget test returned " + verdict, "negative_control": "A widget with broken output fails the test.",
		}, http.StatusCreated, &response)
		if response.Result.ID == "" {
			t.Fatal("Dispatch did not return the result ID")
		}
		return response.Result.ID
	}
	failed := recordResult("fail")
	waitRead(r.stepRecordsRig, "B's failing check at its pull request head", "Dispatch", time.Second, func() (doneByChecksAnswer, error) {
		return r.answerOf(checkB)
	}, func(answer doneByChecksAnswer) error {
		subject, found := subjectAt(answer.PassStands.Subjects, head)
		if !found || subject.Answer != dispatch.PassStandsNo || subject.Reason != dispatch.PassStandsReasonFail {
			return fmt.Errorf("B's check at %s is %+v, want a failure", head, subject)
		}
		return nil
	})
	window.on("DISPATCH_MERGE_BOT_MODES="+liveRepo+"=print", "DISPATCH_MERGE_BOT_GROUP_SIZES="+liveRepo+"=1")
	if !testwait.Holds(rankWindowWait, 200*time.Millisecond, func() bool {
		return branchEntryMergeDecision(r, head) == "issue_results_not_passed"
	}) {
		t.Fatalf("merge bot decision for #%d at %s with %s failing: %q, want issue_results_not_passed", r.number, head, checkB, branchEntryMergeDecision(r, head))
	}
	t.Logf("the merge bot left #%d out when %s failed at %s", r.number, checkB, head)
	r.person(http.MethodPost, "/api/v1/results/"+failed+"/retract", map[string]string{"reason": "The failure was withdrawn before rerunning the check."}, http.StatusCreated, nil)
	recordResult("pass")
	window.botJudgesAgain()
	if got := branchEntryMergeDecision(r, head); got != "member" {
		t.Fatalf("merge bot decision for #%d at %s with %s passing and %s still scoped to %s: %q, want member", r.number, head, checkB, checkA, branchA, got)
	}
	t.Logf("the merge bot took #%d once %s passed, without a result for %s", r.number, checkB, checkA)

	window.github.mu.Lock()
	delete(window.github.pulls, r.number)
	window.github.mu.Unlock()
	mergedAt := r.mergeOf(r.key, r.number, doneByChecksMergeCommit)
	read := r.awaitCloseRead(r.key, "the merge of B", mergedAt, func(read doneByChecksRead) error {
		if err := passesAt(checkB, head)(read); err != nil {
			return err
		}
		block, found := read.check(checkA)
		if !found || len(block.Branches) != 1 || block.Branches[0] != branchA || len(block.PassStands.Subjects) != 0 ||
			block.PassStands.Answer != dispatch.PassStandsNo || block.PassStands.Reason != dispatch.PassStandsReasonNoPullRequestOnBranches {
			return fmt.Errorf("%s on %v = %+v (found %t), want no pull request on %s", checkA, block.Branches, block.PassStands, found, branchA)
		}
		return nil
	})
	r.awaitIssue(r.key, "the close read holding on A", func(issue api.Issue) error {
		if err := inPhase(phase.Verifying)(issue); err != nil {
			return err
		}
		wait := r.storedWait(r.key)
		if len(wait.Checks) != 1 || wait.Checks[0].ID != checkA || wait.Checks[0].Reason != dispatch.PassStandsReasonNoPullRequestOnBranches ||
			wait.Unread != nil || wait.Unapproved != nil || len(wait.PullRequests) != 0 {
			return fmt.Errorf("close wait = %+v, want only %s without a pull request on its branch", wait, checkA)
		}
		return nil
	})
	if merge := r.issueRow(r.key).Merge; merge.Number != r.number || merge.Head != head || merge.SHA != doneByChecksMergeCommit {
		t.Fatalf("the daemon recorded merge %+v, want #%d at head %s merged as %s", merge, r.number, head, doneByChecksMergeCommit)
	}

	if status, body := r.editDocument(r.key, architect, "verification.md", fixedVerification); status != http.StatusCreated {
		t.Fatalf("remove the invalid branch check: HTTP %d %s", status, body)
	}
	draft := r.awaitCloseRead(r.key, "the draft without A's check", read.readAt, func(read doneByChecksRead) error {
		if read.answer.Approval == nil || read.answer.Approval.Version != 1 {
			return fmt.Errorf("the draft changed the approval: %+v", read.answer.Approval)
		}
		if _, found := read.check(checkA); found {
			return fmt.Errorf("the close read has not seen the draft: it still holds %s", checkA)
		}
		return passesAt(checkB, head)(read)
	})
	r.awaitIssue(r.key, "the unapproved repair", func(issue api.Issue) error {
		if err := inPhase(phase.Verifying)(issue); err != nil {
			return err
		}
		if r.storedWait(r.key).Unapproved == nil {
			return fmt.Errorf("the close wait does not require approval of the draft")
		}
		return nil
	})
	approve(2)
	r.awaitCloseRead(r.key, "approval of Verification version 2", draft.readAt, func(read doneByChecksRead) error {
		if read.answer.Approval == nil || read.answer.Approval.Version != 2 {
			return fmt.Errorf("the close read did not take approval version 2: %+v", read.answer.Approval)
		}
		if _, found := read.check(checkA); found {
			return fmt.Errorf("the close read still holds removed check %s", checkA)
		}
		return passesAt(checkB, head)(read)
	})
	r.awaitIssue(r.key, "the approved repair", inPhase(phase.Done))
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "Dispatch to show the issue done", func() bool {
		status, err := r.dispatchStatus(r.key)
		return err == nil && status == "done"
	})
}

func seedBranchEntryAcceptance(t *testing.T, r *ownerStepsRig, artifact, head string) (branchA, branchB string) {
	t.Helper()
	key := r.key
	const generation = 1
	owner := r.token(claim.RoleArchitect)
	spec := r.specs[key]
	r.person(http.MethodPost, "/api/v1/artifacts/"+spec+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	var shown createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": "needs_review"}, http.StatusOK, &shown)

	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: artifact,
		Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: time.Now().UTC()}
	tasks := []record.PlanTask{
		{Issue: key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Prepare the input.",
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, State: record.TaskDone},
		{Issue: key, Generation: generation, Task: "b", PlanVersion: 1, BlockText: "Review and accept the combined work.", Needs: []string{"a"},
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}, State: record.TaskRunning},
	}
	steps := record.NameAgents(nil, nil, nil, []record.PlanStep{
		{Issue: key, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: "b", Position: 1, Role: "reviewer", Type: "review"},
		{Issue: key, Generation: generation, Task: "b", Position: 2, Role: "acceptance", Type: "acceptance", AgentKey: "owner"},
	})
	// The current implementation handoff requires a pull request. Seed A's finished input so no PR has ever existed on A.
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		// Boot records B's acceptance as role acceptance. The worker's architect role would not satisfy Dispatch's gate.
		if err := r.records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		var err error
		branchA, err = r.records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, r.records, key, generation, "a"))
		if err != nil {
			return err
		}
		branchB, err = r.records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, r.records, key, generation, "b"))
		if err != nil {
			return err
		}
		if err := r.records.MarkRunStarted(ctx, tx, key, generation, key, version.GivenAt, true); err != nil {
			return err
		}
		if err := r.records.SetPassedHead(ctx, tx, key, generation, "a", head); err != nil {
			return err
		}
		if err := r.records.SetJoinedHeads(ctx, tx, key, generation, "b", head, map[string]string{"a": head}); err != nil {
			return err
		}
		if err := r.records.PutAttestation(ctx, tx, record.Attestation{Issue: key, Generation: generation, Task: "a", Attester: "b",
			Position: 1, Entry: 1, Attempt: 1, SourceHead: head, ReadHead: head, Verdict: "pass"}); err != nil {
			return err
		}
		issue, err := r.records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		issue.Status, issue.DispatchStatus, issue.LastDispatchSeq = "needs_review", "needs_review", shown.LastSeq
		standing, err := seedIssueAt(ctx, tx, r.records, *issue, phase.Accepting)
		if err != nil {
			return err
		}
		if err := r.records.PutGate(ctx, tx, record.DesignGate{Issue: key, ArtifactID: spec, LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true}); err != nil {
			return err
		}
		engine := workflow.New(r.records, workflow.Config{Project: r.cfg.Project}, quietLogger(), workflowtest.Core)
		return engine.WritePlan(ctx, tx, standing)
	}); err != nil {
		t.Fatalf("seed A's completed input and B's owner acceptance: %v", err)
	}
	return branchA, branchB
}

func branchEntryMergeDecision(r *doneByChecksRig, head string) string {
	r.t.Helper()
	var read struct {
		Groups []struct {
			Mode      string `json:"mode"`
			Judgement int64  `json:"judgement"`
			Members   []struct {
				Number int    `json:"number"`
				Head   string `json:"head"`
			} `json:"members"`
			LeftOut []struct {
				Number int    `json:"number"`
				Head   string `json:"head"`
				Reason string `json:"reason"`
			} `json:"left_out"`
		} `json:"groups"`
	}
	var latest int64
	decision := "no decision for this pull request head"
	now := time.Now().UTC()
	for _, day := range []time.Time{now.AddDate(0, 0, -1), now} {
		r.person(http.MethodGet, "/api/v2/merge-bot/groups?repo="+liveRepo+"&day="+day.Format(time.DateOnly), nil, http.StatusOK, &read)
		for _, group := range read.Groups {
			if group.Mode != "print" || group.Judgement <= latest {
				continue
			}
			for _, member := range group.Members {
				if member.Number == r.number && member.Head == head {
					latest, decision = group.Judgement, "member"
				}
			}
			for _, left := range group.LeftOut {
				if left.Number == r.number && left.Head == head {
					latest, decision = group.Judgement, left.Reason
				}
			}
		}
	}
	return decision
}
