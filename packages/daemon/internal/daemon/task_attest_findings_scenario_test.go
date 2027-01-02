package daemon

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTwoChecksThatFailOneInputReturnItOnceAndItsAuthorDoesNotReviewWorkThatHoldsIt runs one
// issue's attested round on the daemon rig with a scratch Dispatch. A third check U attests B and
// J together and fails with no named target, which Dispatch refuses while returning nothing. Then
// tester T and reviewer R both fail A: A returns once with both findings. After the corrected join
// passes, C builds on the checked input, and the final review of C is planned for the agent that
// wrote A. The daemon gives that review, and its later review of C's return, to an independent agent.
func TestTwoChecksThatFailOneInputReturnItOnceAndItsAuthorDoesNotReviewWorkThatHoldsIt(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t, "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s")
	s := newAgentsRun(r, client)
	branchA, branchB, joined := claim.TaskBranch(r.key, "a"), claim.TaskBranch(r.key, "b"), claim.TaskBranch(r.key, "j")
	headA := r.repo.Commit(t, branchA, map[string]string{"a.txt": "part A, broken\n"}, "Build part A")
	headB := r.repo.Commit(t, branchB, map[string]string{"b.txt": "part B\n"}, "Build part B")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+joined, headA)
	oldHead := mergeAttestationInput(r, joined, branchB)
	headK := r.repo.Commit(t, claim.TaskBranch(r.key, "k"), map[string]string{"k.txt": "part K\n"}, "Build part K")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+claim.TaskBranch(r.key, "m"), headK)
	headM := r.repo.Commit(t, claim.TaskBranch(r.key, "m"), map[string]string{"m.txt": "part M on K\n"}, "Build part M on K")
	base := r.repo.Head(t, "main")
	provider, number := attestationPull(r, joined, oldHead, base)
	pull := fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number)
	verification := r.document("verification.md", `:::check{#`+attestationCheck+` when="before_merge" surface="cli" run="check the joined parts" negative_control="Break part A and keep part B."}
The joined parts work together.
:::
`)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	checked := s.ref("a", "b", "j")
	artifact := r.document("plan.md", strings.Join([]string{
		agentsTask("a", `role="implementer" agent="alpha" merges="false" workspace="worktree"`, "Build part A."),
		agentsTask("b", `role="implementer" merges="false" workspace="worktree"`, "Build part B."),
		agentsTask("j", fmt.Sprintf(`role="implementer" needs=%q merges="false" workspace="worktree"`, s.ref("a", "b")), "Join parts A and B."),
		agentsTask("t", fmt.Sprintf(`role="tester" needs=%[1]q attests=%[1]q`, checked), "Test the joined parts and name each failed part."),
		agentsTask("r", fmt.Sprintf(`role="reviewer" needs=%[1]q attests=%[1]q pull_request=%[2]q`, checked, pull), "Review the joined parts."),
		agentsTask("k", `role="implementer" merges="false" workspace="worktree"`, "Build part K."),
		agentsTask("m", fmt.Sprintf(`role="implementer" needs=%q merges="false" workspace="worktree"`, s.ref("k")), "Build part M on K."),
		agentsTask("u", fmt.Sprintf(`role="tester" needs=%[1]q attests=%[1]q`, s.ref("k", "m")), "Test parts K and M."),
		agentsTask("c", fmt.Sprintf(`role="implementer" needs=%q merges="false" workspace="worktree"`, s.ref("t", "r")), "Build part C on the checked join."),
		agentsTask("cr", fmt.Sprintf(`role="reviewer" agent="alpha" needs=%[1]q attests=%[1]q`, s.ref("c")), "Review part C."),
	}, "\n"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the attested round's plan = %d %s, want 200", status, body)
	}
	testwait.WithinPolling(t, roundWait, testwait.Poll, "Dispatch to read the joined pull from GitHub", func() bool {
		var read bool
		if err := provider.QueryRow(t.Context(), `select facts_at is not null or verified_repository_event_at is distinct from event_at
			from pull_request_heads where repo = $1 and number = $2`, liveRepo, number).Scan(&read); err != nil {
			t.Fatalf("read the provider mirror: %v", err)
		}
		return read
	})
	approveTypedPlan(r)

	producers := s.takeWithin(roundWait, "A, B and K, one task each", 3, "a", "b", "k")
	a, b, k := producers["a"], producers["b"], producers["k"]
	firstA := a.submit(t, client, report.Facts{Summary: "Part A is built.", Commit: headA, Body: "{}"})
	s.end(a)
	firstB := b.submit(t, client, report.Facts{Summary: "Part B is built.", Commit: headB, Body: "{}"})
	s.end(b)
	firstK := k.submit(t, client, report.Facts{Summary: "Part K is built.", Commit: headK, Body: "{}"})
	s.end(k)
	next := s.takeWithin(roundWait, "J on the reports of A and B, and M on K's", 2, "j", "m")
	j, m := next["j"], next["m"]
	firstJ := j.submit(t, client, report.Facts{Summary: "Parts A and B are joined.", Commit: oldHead, Body: "{}"})
	s.end(j)
	firstM := m.submit(t, client, report.Facts{Summary: "Part M is built on K.", Commit: headM, Body: "{}"})
	s.end(m)

	checks := s.takeWithin(roundWait, "T and R on the joined head, and U on K and M", 3, "t", "r", "u")
	tester, reviewer, untraced := checks["t"], checks["r"], checks["u"]
	if untraced.placement.Revision != headM {
		t.Fatalf("U tests K and M at M's head %s: its launch is at %+v", headM, untraced.placement)
	}
	recordAttestationCheck(r, headM, "fail")
	awaitAttestationCheck(r, client, headM, "no", "fail")
	_, err := untraced.send(t, client, report.Facts{Summary: "Something in K or M fails.", Commit: headM, Verdict: "fail", Body: "{}"})
	requireAttestationRefusal(t, err, http.StatusBadRequest, "RUN_REPORT_INPUT", "failed_tasks")
	view := readTypedPlan(t, client, r.key)
	for id, attempt := range map[string]string{"k": firstK.Run, "m": firstM.Run} {
		if slot := typedPlanSlot(t, view, id); slot.Attempt != attempt {
			t.Fatalf("a failure with several targets and no name cannot return a task: %s moved from %s to %s", id, attempt, slot.Attempt)
		}
	}
	if attempt := attestationAttempt(t, view, untraced.start.Run); attempt.Report != nil || attempt.Decision == "fail" {
		t.Fatalf("a failure with several targets and no name cannot return a task: U's attempt holds %+v", attempt)
	}
	recordAttestationCheck(r, oldHead, "fail")
	awaitAttestationCheck(r, client, oldHead, "no", "fail")

	failedA := report.Facts{Verdict: "fail", FailedTasks: []string{"a"}, Commit: oldHead, Body: "{}"}
	testFacts, reviewFacts := failedA, failedA
	testFacts.Summary, reviewFacts.Summary = "Part A fails its test.", "Part A fails review."
	testFailure := tester.submit(t, client, testFacts)
	reviewFailure := reviewer.submit(t, client, reviewFacts)
	var returned dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, roundWait, testwait.Poll, "both failures of A to return it", func() bool {
		returned = readTypedPlan(t, client, r.key)
		return typedPlanSlot(t, returned, "a").Attempt != firstA.Run
	})
	fixRun := requireOneRoundReturn(t, returned, "both reports that name A produce one return", "a", firstA, testFailure, attestationAttempt(t, returned, testFailure.Run).CheckSerial, reviewFailure.ID)
	if fix := attestationAttempt(t, returned, fixRun); !slices.Equal(fix.Findings, slices.Sorted(slices.Values([]string{testFailure.ID, reviewFailure.ID}))) {
		t.Fatalf("both reports that name A produce one return: the return %s carries the findings %v, want both %s and %s",
			fixRun, fix.Findings, testFailure.ID, reviewFailure.ID)
	}
	requireAttestationResult(t, returned, "b", firstB)
	if slot := typedPlanSlot(t, returned, "j"); slot.Attempt != firstJ.Run {
		t.Fatalf("both reports that name A produce one return: J moved from %s to %s", firstJ.Run, slot.Attempt)
	}
	s.end(tester)
	s.end(reviewer)

	fixer := s.takeWithin(roundWait, "A's return", 1, "a")["a"]
	for _, finding := range []report.Facts{testFacts, reviewFacts} {
		if !strings.Contains(fixer.message, finding.Summary) {
			t.Fatalf("A's return carries both findings: the brief lacks %q:\n%s", finding.Summary, fixer.message)
		}
	}
	fixed := r.repo.Commit(t, branchA, map[string]string{"a.txt": "part A, fixed\n"}, "Repair part A")
	fixReceipt := fixer.submit(t, client, report.Facts{Summary: "Part A is repaired.", Commit: fixed, Body: "{}"})
	s.end(fixer)
	rejoin := s.takeWithin(roundWait, "J on A's corrected report", 1, "j")["j"]
	corrected := mergeAttestationInput(r, joined, branchA)
	moveAttestationPull(r, provider, number, oldHead, corrected)
	secondJ := rejoin.submit(t, client, report.Facts{Summary: "Parts A and B are joined again.", Commit: corrected, Body: "{}"})
	s.end(rejoin)
	rechecks := s.takeWithin(roundWait, "T and R again on the corrected join", 2, "t", "r")
	recordAttestationCheck(r, corrected, "pass")
	awaitAttestationCheck(r, client, corrected, "yes", "")
	for _, id := range []string{"t", "r"} {
		rechecks[id].submit(t, client, report.Facts{Summary: "The corrected join passes.", Commit: corrected, Verdict: "pass", Body: "{}"})
		s.end(rechecks[id])
	}

	c := s.takeWithin(roundWait, "C on the checked join", 1, "c")["c"]
	checkedInput := roundBriefInputRevision(t, r, c, "t")
	requireJoinedCheckout(t, r, "C's checkout of the checked input holds A's repair and B", claim.TaskBranch(r.key, "c"), c.placement.Revision, checkedInput,
		map[string]string{"a.txt": "part A, fixed\n", "b.txt": "part B\n"})
	built := r.repo.Commit(t, claim.TaskBranch(r.key, "c"), map[string]string{"a.txt": "part A, fixed\n", "b.txt": "part B\n", "c.txt": "part C\n"}, "Build part C")
	firstC := c.submit(t, client, report.Facts{Summary: "Part C is built on the checked join.", Commit: built, Body: "{}"})
	s.end(c)

	authors := []claim.Token{a.worker.token, fixer.worker.token}
	requireIndependentReviewLaunch(t, client, r, "", authors, "the final review of C, which holds A's work")
	review := s.takeWithin(roundWait, "C's final review", 1, "cr")["cr"]
	requireIndependentReview(t, client, r, review, fixReceipt, secondJ, "the final review of C, which holds A's work")
	rejected := review.submit(t, client, report.Facts{Summary: "Part C needs another pass.", Commit: built, Verdict: "fail", Body: "{}"})
	s.end(review)
	rework := s.takeWithin(roundWait, "C's return after its review", 1, "c")["c"]
	if attempt := attestationAttempt(t, readTypedPlan(t, client, r.key), rework.start.Run); attempt.Previous != firstC.Run || !slices.Contains(attempt.Findings, rejected.ID) {
		t.Fatalf("C returns with its review's finding: attempt %s follows %q with the findings %v, want %s with %s", rework.start.Run, attempt.Previous, attempt.Findings, firstC.Run, rejected.ID)
	}
	reworked := r.repo.Commit(t, claim.TaskBranch(r.key, "c"), map[string]string{"c.txt": "part C, reworked\n"}, "Rework part C")
	rework.submit(t, client, report.Facts{Summary: "Part C is reworked.", Commit: reworked, Body: "{}"})
	s.end(rework)
	requireIndependentReviewLaunch(t, client, r, review.start.Run, authors, "the later review of C")
	later := s.takeWithin(roundWait, "C's later review", 1, "cr")["cr"]
	requireIndependentReview(t, client, r, later, fixReceipt, secondJ, "the later review of C")
}

// requireIndependentReviewLaunch waits for the daemon to reserve the launch of review task cr in a
// new attempt after the named one, before the rig starts its agent, and fails if that launch runs
// under a claim that wrote A.
func requireIndependentReviewLaunch(t *testing.T, client *dispatch.HTTPClient, r *tasksRig, after string, authors []claim.Token, what string) {
	t.Helper()
	var worker claim.Token
	var attempt string
	testwait.WithinPolling(t, roundWait, testwait.Poll, "the daemon to reserve the launch of "+what, func() bool {
		slot := typedPlanSlot(t, readTypedPlan(t, client, r.key), "cr")
		if slot.Attempt == "" || slot.Attempt == after {
			return false
		}
		var token string
		err := r.st.Pool().QueryRow(t.Context(), `select claim_token from task_agent_launches
			where issue = $1 and task_key = $2 and attempt = $3::uuid order by launch desc limit 1`, r.key, slot.Key, slot.Attempt).Scan(&token)
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil {
			t.Fatalf("read the daemon's launch of %s: %v", what, err)
		}
		worker, attempt = claim.Token(token), slot.Attempt
		return true
	})
	if slices.Contains(authors, worker) {
		t.Fatalf("A's author reviews work that holds A's change: the daemon launched %s (attempt %s) as %s, a claim that wrote A %v",
			what, attempt, worker, authors)
	}
}

// requireIndependentReview reads the launch of a review of work that holds A's implementation: it
// runs under an agent other than the one that wrote A, in a session of its own.
func requireIndependentReview(t *testing.T, client *dispatch.HTTPClient, r *tasksRig, review attestationTask, authored, joined report.Receipt, what string) {
	t.Helper()
	view := readTypedPlan(t, client, r.key)
	author := attestationAttempt(t, view, authored.Run)
	var authorAgent, authorSession string
	for _, launch := range author.Launches {
		if launch.Number == authored.Launch {
			authorAgent, authorSession = launch.Agent, launch.Session
		}
	}
	attempt := attestationAttempt(t, view, review.start.Run)
	var agent string
	for _, launch := range attempt.Launches {
		if launch.Number == review.start.Launch {
			agent = launch.Agent
		}
	}
	if authorAgent == "" || agent == authorAgent || review.worker.session == authorSession || strings.Contains(string(review.worker.token), "alpha") {
		t.Fatalf("%s runs independently of A's author: it launched as agent %q (%s) in session %s, A was written by agent %q in session %s; J joined it as %s",
			what, agent, review.worker.token, review.worker.session, authorAgent, authorSession, joined.Run)
	}
}
