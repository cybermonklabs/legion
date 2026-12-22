package daemon

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestDependentMergeUsesTheCurrentHeadAttestedByAReviewWithoutAPullRequest(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a steps="implementer reviewer" merges="false"}
Write a.txt on a's branch.
:::

:::plan_task{#b needs="dispatch://%s/artifact/plan-md#b-a" steps="implementer reviewer acceptance:owner" merges="true"}
Join a's work, write b.txt and merge both files to main.
:::
`, r.key))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan = %d %s, want 200", status, body)
	}
	r.openGate(phase.Implementing)
	if !r.runAttests() {
		t.Fatal("the fixture started the run with task attestations disabled")
	}
	initial := r.repo.Head(t, "main")
	aBranch := claim.TaskBranch(r.key, "a")

	waitsForA := func(when string) {
		t.Helper()
		if b := r.taskRows()["b"]; b.state != record.TaskWaiting || b.open {
			t.Fatalf("task b at %s = %+v, want waiting with no open step", when, b)
		}
		if pulls := r.repo.PullRequests(); len(pulls) != 0 {
			t.Fatalf("pull requests at %s = %+v, want none", when, pulls)
		}
		if head := r.repo.Head(t, "main"); head != initial {
			t.Fatalf("main at %s = %s, want its original head %s", when, head, initial)
		}
		if passes := r.attestationsOf("a"); len(passes) != 0 {
			t.Fatalf("task a's passing attestations at %s = %v, want none", when, passes)
		}
	}
	pushA := func(worker *stepClaimant, step taskStep, prior, content string) string {
		t.Helper()
		if step.branch != aBranch || step.dir == "" {
			t.Fatalf("task a's implementer got branch %q and directory %q, want a working copy of %q", step.branch, step.dir, aBranch)
		}
		if err := os.WriteFile(filepath.Join(r.local(r.key, step.dir), "a.txt"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		r.inPod(step.dir, "add", "--", "a.txt")
		r.inPod(step.dir, "commit", "--quiet", "-m", r.key+": implement task a")
		r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+aBranch)
		head := r.inPod(step.dir, "rev-parse", "HEAD")
		if got := r.repo.Head(t, aBranch); got != head || head == prior || !r.ancestor(prior, head) {
			t.Fatalf("task a's pushed branch = %s, want a new commit after %s, matching its working copy at %s", got, prior, head)
		}
		if status, body := r.complete(worker, api.HandoffCompleteRequest{
			Summary: "Implemented task a", Commit: head, Report: r.report(worker.session, "implement"),
		}); status != http.StatusOK {
			t.Fatalf("task a's implementation handoff at %s without a pull request = %d %s, want 200", head, status, body)
		}
		worker.endTurn()
		t.Logf("task a handed off pushed branch %s at %s without opening a pull request", aBranch, head)
		return head
	}
	takeReview := func(head string) *stepClaimant {
		t.Helper()
		reviewer, step := r.stepWhere("task a's built-in reviewer on the pushed head "+head+" without a pull request", func(step taskStep) bool {
			return step.task == "a" && step.phase == string(phase.Reviewing)
		})
		if reviewer.role != claim.RoleReviewer || step.place != 2 || step.branch != aBranch {
			t.Fatalf("task a's review went to %s for step %d on %q, want built-in reviewer at step 2 on %q", reviewer.role, step.place, step.branch, aBranch)
		}
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.BootToken == reviewer.bootToken {
				if call.Spec.ReviewHead != head {
					t.Fatalf("task a's reviewer launched at %q, want pushed head %s", call.Spec.ReviewHead, head)
				}
				return reviewer
			}
		}
		t.Fatalf("no launch found for task a's reviewer %s at %s", reviewer.token, head)
		return nil
	}

	worker, step := r.takeMergeStep("a", phase.Implementing)
	old := pushA(worker, step, initial, "task a before review\n")
	waitsForA("the first implementation handoff")
	reviewer := takeReview(old)
	if status, body := r.complete(reviewer, api.HandoffCompleteRequest{
		Summary: "Task a needs a correction", Commit: old, Verdict: "fail", Report: r.report(reviewer.session, "review"),
	}); status != http.StatusOK {
		t.Fatalf("task a's failing branch review at %s = %d %s, want 200", old, status, body)
	}
	reviewer.endTurn()
	waitsForA("the failed review")

	fixer, fix := r.takeMergeStep("a", phase.Implementing)
	if fix.place != step.place || fixer.token != worker.token || fixer.session != worker.session {
		t.Fatalf("the failed review returned task a to step %d by %s in %s, want its implementation step %d by %s in %s",
			fix.place, fixer.token, fixer.session, step.place, worker.token, worker.session)
	}
	const fixedText = "task a after correction\n"
	fixed := pushA(fixer, fix, old, fixedText)
	reviewer = takeReview(fixed)
	waitsForA("the corrected head awaiting review")
	pass := api.HandoffCompleteRequest{
		Summary: "Reviewed the corrected work", Commit: old, Verdict: "pass", Report: r.report(reviewer.session, "review"),
	}
	if status, body := r.complete(reviewer, pass); status != http.StatusConflict || !strings.Contains(body, "ATTESTATION_OLD_HEAD") {
		t.Fatalf("a passing verdict for old head %s while task a is at %s = %d %s, want 409 ATTESTATION_OLD_HEAD", old, fixed, status, body)
	}
	waitsForA("the refused stale pass")
	pass.Commit = fixed
	var handoffsBefore []ownerStepsHandoff
	if err := r.personRead("/api/v1/issues/"+r.key+"/handoffs", &handoffsBefore); err != nil {
		t.Fatalf("read handoffs before moving the review branch: %v", err)
	}
	// Move the remote ref without a webhook so the reviewer still serves its original launch.
	moved := r.repo.Commit(t, aBranch, map[string]string{"later.txt": "work pushed after review launch\n"}, "Move the branch under its reviewer")
	if moved == fixed || r.repo.Head(t, aBranch) != moved {
		t.Fatalf("the review branch did not move from %s to %s", fixed, moved)
	}
	if status, body := r.complete(reviewer, pass); status != http.StatusConflict || !strings.Contains(body, "ATTESTATION_OLD_HEAD") {
		t.Fatalf("review of its launch head %s after the branch moved to %s = %d %s, want 409 ATTESTATION_OLD_HEAD", fixed, moved, status, body)
	}
	var handoffsAfter []ownerStepsHandoff
	if err := r.personRead("/api/v1/issues/"+r.key+"/handoffs", &handoffsAfter); err != nil {
		t.Fatalf("read handoffs after refusing the review: %v", err)
	}
	if !slices.Equal(handoffsAfter, handoffsBefore) {
		t.Fatalf("the refused review changed the handoffs from %+v to %+v", handoffsBefore, handoffsAfter)
	}
	assertOrderedPlace(r, "a", 2)
	waitsForA("the refused review after the branch moved")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+aBranch, fixed, moved)
	if status, body := r.complete(reviewer, pass); status != http.StatusOK {
		t.Fatalf("task a's passing branch review at %s = %d %s, want 200", fixed, status, body)
	}
	reviewer.endTurn()

	implementer, dependent := r.takeMergeStep("b", phase.Implementing)
	var source, read, verdict, report string
	if err := r.st.Pool().QueryRow(t.Context(), `select source_head, read_head, verdict, report from task_attestations
		where issue = $1 and generation = (select generation from issues where key = $1)
		  and task = 'a' and attester = 'a' and position = 2`, r.key).Scan(&source, &read, &verdict, &report); err != nil {
		t.Fatalf("read task a's own review attestation at %s: %v", fixed, err)
	}
	if source != fixed || read != fixed || verdict != "pass" || report == "" {
		t.Fatalf("task a's own review attested source %q at read %q with verdict %q and report %q, want a recorded pass at corrected head %s, not %s",
			source, read, verdict, report, fixed, old)
	}
	t.Logf("task a's own review attested %s (source %s, verdict %s, report %s); old head was %s", read, source, verdict, report, old)
	if joined := r.inPod(dependent.dir, "rev-parse", "HEAD"); !r.ancestor(fixed, joined) {
		t.Fatalf("task b started at %s without task a's attested head %s", joined, fixed)
	}
	r.implement(implementer, dependent)

	prReviewer, prStep := r.takeMergeStep("b", phase.Reviewing)
	if status, body := r.complete(prReviewer, api.HandoffCompleteRequest{
		Summary: "Reviewed task b's pull request", Commit: r.lasts["b"], Verdict: "pass", Report: r.report(prReviewer.session, "review"),
	}); status != http.StatusBadRequest || !strings.Contains(body, "VERDICT_ROLE_FORBIDDEN") {
		t.Fatalf("a verdict for task b's pull request review = %d %s, want 400 VERDICT_ROLE_FORBIDDEN", status, body)
	}
	r.review(prReviewer, prStep)
	r.signOffMergeTask("b", 3, 1)
	r.workPlannedMergeStep("b", phase.Retro)
	merged := r.landAndReport(r.takeMergeStep("b", phase.Merging))
	r.waitPhase(phase.Done)

	r.requireMainMerges("b")
	if pulls := r.repo.PullRequests(); len(pulls) != 1 || pulls[0].Head != dependent.branch || pulls[0].Base != "main" {
		t.Fatalf("pull requests = %+v, want only task b's pull request from %s to main", pulls, dependent.branch)
	}
	if starts := r.mergeStarts("a"); starts.retro != 0 || starts.merger != 0 {
		t.Fatalf("task a started a retro or merger: %+v", starts)
	}
	if main := r.repo.Head(t, "main"); main != merged.sha || !r.ancestor(fixed, main) || !r.ancestor(r.lasts["b"], main) {
		t.Fatalf("main at %s does not match task b's merge %s containing task a's attested head %s and task b's head %s", main, merged.sha, fixed, r.lasts["b"])
	}
	if a, b := r.fileAt("main", "a.txt"), r.fileAt("main", "b.txt"); a != fixedText || b != "the work of task b\n" {
		t.Fatalf("main at %s holds a.txt = %q and b.txt = %q, want the corrected work of a and the work of b", merged.sha, a, b)
	}
	t.Logf("main at %s contains the corrected a.txt from %s and b.txt from %s, through task b's pull request alone", merged.sha, fixed, r.lasts["b"])
}
