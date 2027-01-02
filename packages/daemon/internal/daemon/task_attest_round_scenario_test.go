package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAnAttestedRoundReturnsOnlyTheNamedInputAndChecksTheCorrectedJoinAgain runs one issue's
// attested round on the daemon, its controlled runtime and a scratch Dispatch. Producers A and B
// report, J joins their reported attempts, and tester T and reviewer R both attest A, B and J at
// the joined head. D starts on A's report before any check reports, E needs R's pass and C needs
// both passes. T fails A and passes B while R is held; no return happens until R passes. A then
// returns once to its own session with T's finding while B keeps its result, T adds a
// behavior-neutral test edit to the joined branch, and J, T and R run again on the corrected join.
// D keeps its inputs and hears of each change of A, its old report does not stand, and its next
// attempt takes A's corrected attempt. E starts only once R's new pass stands, and C starts only
// after both new passes, on a checkout that holds A's fix, B and T's edit.
func TestAnAttestedRoundReturnsOnlyTheNamedInputAndChecksTheCorrectedJoinAgain(t *testing.T) {
	t.Parallel()
	began := time.Now()
	r, client := newAttestationRig(t, "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s", "DISPATCH_MERGE_WINDOW_WORKER_URL="+roundConflictWorker(t))
	s := newAgentsRun(r, client)
	step := func(name string) { t.Logf("%s after %s", name, time.Since(began).Round(time.Millisecond)) }
	step("rig")
	branchA, branchB, joined := claim.TaskBranch(r.key, "a"), claim.TaskBranch(r.key, "b"), claim.TaskBranch(r.key, "j")
	headA := r.repo.Commit(t, branchA, map[string]string{"a.txt": "part A, broken\n"}, "Build part A")
	headB := r.repo.Commit(t, branchB, map[string]string{"b.txt": "part B\n"}, "Build part B")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+joined, headA)
	oldHead := mergeAttestationInput(r, joined, branchB)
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
		agentsTask("a", `role="implementer" merges="false" workspace="worktree"`, "Build part A."),
		agentsTask("b", `role="implementer" merges="false" workspace="worktree"`, "Build part B."),
		agentsTask("j", fmt.Sprintf(`role="implementer" needs=%q merges="false" workspace="worktree"`, s.ref("a", "b")), "Join parts A and B."),
		agentsTask("t", fmt.Sprintf(`role="tester" needs=%[1]q attests=%[1]q`, checked), "Test the joined parts and name each failed part."),
		agentsTask("r", fmt.Sprintf(`role="reviewer" needs=%[1]q attests=%[1]q pull_request=%[2]q`, checked, pull), "Review the joined parts."),
		agentsTask("c", fmt.Sprintf(`role="implementer" needs=%q merges="false" workspace="worktree"`, s.ref("t", "r")), "Build part C on the checked join."),
		agentsTask("d", fmt.Sprintf(`role="implementer" needs=%q merges="false" workspace="worktree"`, s.ref("a")), "Build part D on part A."),
		agentsTask("e", fmt.Sprintf(`role="implementer" needs=%q merges="false"`, s.ref("r")), "Build part E on the reviewed join."),
	}, "\n"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the attested round's plan = %d %s, want 200", status, body)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to read the joined pull from GitHub", func() bool {
		var read bool
		if err := provider.QueryRow(t.Context(), `select facts_at is not null or verified_repository_event_at is distinct from event_at
			from pull_request_heads where repo = $1 and number = $2`, liveRepo, number).Scan(&read); err != nil {
			t.Fatalf("read the provider mirror: %v", err)
		}
		return read
	})
	approveTypedPlan(r)
	step("plan")

	producers := s.take("A and B, one task each", 2, "a", "b")
	a, b := producers["a"], producers["b"]
	if a.worker.token == b.worker.token || a.worker.session == b.worker.session || a.placement.PlaceKey == b.placement.PlaceKey {
		t.Fatalf("independent producers A and B: A ran as %s in session %s at %+v, B as %s in session %s at %+v",
			a.worker.token, a.worker.session, a.placement, b.worker.token, b.worker.session, b.placement)
	}
	firstA := a.submit(t, client, report.Facts{Summary: "Part A is built.", Commit: headA, Body: "{}"})
	s.end(a)
	d := s.take("D on A's report before any check reports", 1, "d")["d"]
	requireRoundInputs(t, readTypedPlan(t, client, r.key), "D's first attempt", d.start.Run, report.AttemptInput{Attempt: firstA.Run})
	firstB := b.submit(t, client, report.Facts{Summary: "Part B is built.", Commit: headB, Body: "{}"})
	s.end(b)

	j := s.take("J on the reports of A and B", 1, "j")["j"]
	requireRoundInputs(t, readTypedPlan(t, client, r.key), "J joins the exact reported attempts", j.start.Run,
		report.AttemptInput{Attempt: firstA.Run}, report.AttemptInput{Attempt: firstB.Run})
	if !r.ancestor(firstA.Commit, oldHead) || !r.ancestor(firstB.Commit, oldHead) || r.ancestor(firstA.Commit, firstB.Commit) || r.ancestor(firstB.Commit, firstA.Commit) {
		t.Fatalf("J's joined head %s does not hold both independent reported revisions %s and %s", oldHead, firstA.Commit, firstB.Commit)
	}
	requireRoundCheckout(t, r, "J's joined checkout", joined, oldHead, map[string]string{"a.txt": "part A, broken\n", "b.txt": "part B\n"})
	firstJ := j.submit(t, client, report.Facts{Summary: "Parts A and B are joined.", Commit: oldHead, Body: "{}"})
	s.end(j)

	step("join")
	checks := s.take("T and R on the joined head", 2, "t", "r")
	tester, reviewer := checks["t"], checks["r"]
	attested := []report.AttemptInput{{Attempt: firstA.Run, Attests: true}, {Attempt: firstB.Run, Attests: true}, {Attempt: firstJ.Run, Attests: true}}
	view := readTypedPlan(t, client, r.key)
	for _, check := range []attestationTask{tester, reviewer} {
		if check.placement.Revision != oldHead {
			t.Fatalf("T and R get the same joined head: attempt %s launched at %+v, want %s", check.start.Run, check.placement, oldHead)
		}
		requireRoundInputs(t, view, "T and R both attest A, B and J", check.start.Run, attested...)
	}
	if reviewer.placement.PullRequest != number {
		t.Fatalf("R reviews the joined pull: attempt %s launched at %+v, want pull #%d", reviewer.start.Run, reviewer.placement, number)
	}
	if strings.Contains(reviewer.message, "Preceding review report") {
		t.Fatalf("a first review has no preceding report, but R's first brief names one:\n%s", reviewer.message)
	}
	requireRoundNotStarted(t, view, "C and E need a passed check and do not start before any check reports", "c", "e")

	failedFacts := report.Facts{Summary: "Part A fails its test: rebuild part A. Part B passes.", Commit: oldHead, Verdict: "fail", FailedTasks: []string{"a"}, Body: "{}"}
	failure := tester.submit(t, client, failedFacts)
	recordAttestationCheck(r, oldHead, "fail")
	failedCheck := awaitAttestationCheck(r, client, oldHead, "no", "fail")
	var held dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, roundWait, testwait.Poll, "T's report to settle against the failed check", func() bool {
		held = readTypedPlan(t, client, r.key)
		decision := attestationAttempt(t, held, tester.start.Run).Decision
		return decision != "" && decision != "waiting"
	})
	if decision := attestationAttempt(t, held, tester.start.Run).Decision; decision != "fail" || len(held.Defects) != 0 || len(held.FailureRounds) == 0 {
		t.Fatalf("T's failure of undelivered A is recorded as a return: T's decision is %q with the defects %+v and the rounds %+v, want a failure that opens a round and no defect",
			decision, held.Defects, held.FailureRounds)
	}
	requireRoundTargets(t, held, "T records its tested revision and a verdict for each target", failure, oldHead, firstA.Run, firstB.Run, firstJ.Run)
	requireNoRoundReturn(t, held, "no return happens while R is held", firstA.Run)
	requireAttestationResult(t, held, "b", firstB)
	round := requireRoundOpen(t, held, "T's report fails only A and keeps B's pass, in one round that waits for R", firstA.Run, tester.start.Run, reviewer.start.Run)
	requireRoundReturnRefused(t, r, client, held, "a", firstA, round, failure.ID)
	requireNoRoundReturn(t, readTypedPlan(t, client, r.key), "no return happens while R is held", firstA.Run)

	step("held")
	reviewed := reviewer.submit(t, client, report.Facts{Summary: "Parts A, B and J pass review.", Commit: oldHead, Verdict: "pass", Body: "{}"})
	var returned dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, roundWait, testwait.Poll, "R's pass to settle the round and the daemon to return A", func() bool {
		returned = readTypedPlan(t, client, r.key)
		return typedPlanSlot(t, returned, "a").Attempt != firstA.Run
	})
	requireRoundTargets(t, returned, "R records its reviewed revision and a verdict for each target", reviewed, oldHead, firstA.Run, firstB.Run, firstJ.Run)
	fixRun := requireOneRoundReturn(t, returned, "A returns once with T's finding", "a", firstA, failure, failedCheck.Serial, reviewed.ID)
	requireAttestationResult(t, returned, "b", firstB)
	s.end(reviewer)

	edit := r.repo.Commit(t, joined, map[string]string{"t_test.txt": "a behavior-neutral test of the joined parts\n"}, "Add a behavior-neutral test of the joined parts")
	moveAttestationPull(r, provider, number, oldHead, edit)
	s.end(tester)

	step("returned")
	fixer := s.takeWithin(roundWait, "A's return", 1, "a")["a"]
	firstCopy, _, _ := workingCopyStart(a.message)
	fixCopy, _, _ := workingCopyStart(fixer.message)
	if fixer.start.Run != fixRun || fixer.worker.token != a.worker.token || fixer.worker.session != a.worker.session ||
		fixer.placement.PlaceKey != a.placement.PlaceKey || fixCopy != firstCopy || !strings.Contains(fixer.message, failedFacts.Summary) {
		t.Fatalf("A returns on its branch with the finding in its available implementation session: the return %s ran as %s in session %s at %+v on the copy of %q, A first ran as %s in session %s at %+v on the copy of %q; the brief:\n%s",
			fixer.start.Run, fixer.worker.token, fixer.worker.session, fixer.placement, fixCopy, a.worker.token, a.worker.session, a.placement, firstCopy, fixer.message)
	}
	requireDependentHeld(t, readTypedPlan(t, client, r.key), "D keeps its inputs and its running attempt", d, firstA.Run)
	requireDependentNotice(t, r, d, "D's agent learns that A failed", "a", firstA.Run, "failed", firstA.Commit, failure.ID)

	step("failed notice")
	fixed := r.repo.Commit(t, branchA, map[string]string{"a.txt": "part A, fixed\n"}, "Repair part A")
	fixReceipt := fixer.submit(t, client, report.Facts{Summary: "Part A is repaired.", Commit: fixed, Body: "{}"})
	s.end(fixer)
	rejoin := s.takeWithin(roundWait, "J on A's corrected report", 1, "j")["j"]
	requireRoundInputs(t, readTypedPlan(t, client, r.key), "J runs again on the corrected input", rejoin.start.Run,
		report.AttemptInput{Attempt: fixReceipt.Run}, report.AttemptInput{Attempt: firstB.Run})
	corrected := mergeAttestationInput(r, joined, branchA)
	if !r.ancestor(fixed, corrected) || !r.ancestor(edit, corrected) || !r.ancestor(headB, corrected) {
		t.Fatalf("the corrected join %s does not hold A's repair %s, B %s and T's edit %s", corrected, fixed, headB, edit)
	}
	moveAttestationPull(r, provider, number, edit, corrected)
	secondJ := rejoin.submit(t, client, report.Facts{Summary: "Parts A and B are joined again.", Commit: corrected, Body: "{}"})
	s.end(rejoin)

	step("rejoined")
	rechecks := s.takeWithin(roundWait, "T and R again on the corrected join, R although it passed", 2, "t", "r")
	retester, rereviewer := rechecks["t"], rechecks["r"]
	reattested := []report.AttemptInput{{Attempt: fixReceipt.Run, Attests: true}, {Attempt: firstB.Run, Attests: true}, {Attempt: secondJ.Run, Attests: true}}
	view = readTypedPlan(t, client, r.key)
	for _, rerun := range []struct {
		check attestationTask
		first string
	}{{retester, tester.start.Run}, {rereviewer, reviewer.start.Run}} {
		if rerun.check.start.Run == rerun.first || rerun.check.placement.Revision != corrected || attestationAttempt(t, view, rerun.first).Current {
			t.Fatalf("T and R run on the new work: attempt %s launched at %+v after %s, want a new current attempt at %s",
				rerun.check.start.Run, rerun.check.placement, rerun.first, corrected)
		}
		requireRoundInputs(t, view, "T and R attest the corrected inputs", rerun.check.start.Run, reattested...)
	}
	requirePrecedingReview(t, r, rereviewer, reviewed, oldHead)
	requireRoundNotStarted(t, view, "E does not start while R's pass is stale, and C waits for both new passes", "c", "e")

	step("rechecks")
	retested := retester.submit(t, client, report.Facts{Summary: "Parts A, B and J pass their tests.", Commit: corrected, Verdict: "pass", Body: "{}"})
	recordAttestationCheck(r, corrected, "pass")
	awaitAttestationCheck(r, client, corrected, "yes", "")
	testwait.WithinPolling(t, roundWait, testwait.Poll, "T's new pass to settle", func() bool {
		a := attestationAttempt(t, readTypedPlan(t, client, r.key), retester.start.Run)
		return a.Decision == "pass" && a.PassStands
	})
	s.end(retester)
	requireRoundNotStarted(t, readTypedPlan(t, client, r.key), "E waits for R's new pass", "c", "e")
	rereviewed := rereviewer.submit(t, client, report.Facts{Summary: "Parts A, B and J pass review again.", Commit: corrected, Verdict: "pass", Body: "{}"})
	s.end(rereviewer)
	view = readTypedPlan(t, client, r.key)
	requireRoundTargets(t, view, "T records the corrected head", retested, corrected, fixReceipt.Run, firstB.Run, secondJ.Run)
	requireRoundTargets(t, view, "R records the corrected head", rereviewed, corrected, fixReceipt.Run, firstB.Run, secondJ.Run)

	step("passes")
	downstream := s.takeWithin(roundWait, "C and E after the new passes", 2, "c", "e")
	c, e := downstream["c"], downstream["e"]
	checkedInput := roundBriefInputRevision(t, r, c, "t")
	requireJoinedCheckout(t, r, "C's checkout of the checked input holds A's repair, B and T's edit", claim.TaskBranch(r.key, "c"), c.placement.Revision, checkedInput,
		map[string]string{"a.txt": "part A, fixed\n", "b.txt": "part B\n", "t_test.txt": "a behavior-neutral test of the joined parts\n"})
	if reviewedInput := roundBriefInputRevision(t, r, c, "r"); checkedInput != corrected || reviewedInput != corrected {
		t.Fatalf("C joins the checked input: its brief names T's input at %s and R's at %s, want both at the checked head %s:\n%s",
			checkedInput, reviewedInput, corrected, c.message)
	}
	view = readTypedPlan(t, client, r.key)
	requireRoundInputs(t, view, "C joins the checked input", c.start.Run,
		report.AttemptInput{Attempt: retester.start.Run}, report.AttemptInput{Attempt: rereviewer.start.Run})
	requireRoundInputs(t, view, "E starts on R's current pass", e.start.Run, report.AttemptInput{Attempt: rereviewer.start.Run})

	step("downstream")
	requireDependentHeld(t, readTypedPlan(t, client, r.key), "D still keeps its inputs and its running attempt", d, firstA.Run)
	requireDependentNotice(t, r, d, "D's agent receives the new evidence of A", "a", fixReceipt.Run, "was attested", fixed, retested.ID, rereviewed.ID)
	dHead := r.repo.Commit(t, claim.TaskBranch(r.key, "d"), map[string]string{"d.txt": "part D on the first part A\n"}, "Build part D")
	old := d.submit(t, client, report.Facts{Summary: "Part D is built on the first part A.", Commit: dHead, Body: "{}"})
	s.end(d)
	if held := attestationAttempt(t, readTypedPlan(t, client, r.key), d.start.Run); held.Report == nil || held.Report.ID != old.ID || held.PassStands {
		t.Fatalf("D's old report cannot complete the current work: attempt %s holds the report %+v, standing %t, want %s kept and not standing",
			d.start.Run, held.Report, held.PassStands, old.ID)
	}
	step("old report")
	again := s.takeWithin(roundWait, "D again on A's corrected attempt", 1, "d")["d"]
	requireRoundInputs(t, readTypedPlan(t, client, r.key), "D's new attempt uses the corrected input", again.start.Run, report.AttemptInput{Attempt: fixReceipt.Run})
	if input := roundBriefInputRevision(t, r, again, "a"); again.start.Run == d.start.Run || input != fixed ||
		!strings.Contains(again.message, fmt.Sprintf("Input report %s (attempt %s, launch %d)", fixReceipt.ID, fixReceipt.Run, fixReceipt.Launch)) {
		t.Fatalf("D's new attempt uses the corrected input: attempt %s names A's input at %s, want a new attempt on A's report %s at its repair %s:\n%s",
			again.start.Run, input, fixReceipt.ID, fixed, again.message)
	}
	requireJoinedCheckout(t, r, "D's new checkout of A's corrected input holds A's repair", claim.TaskBranch(r.key, "d"), again.placement.Revision, fixed,
		map[string]string{"a.txt": "part A, fixed\n"})
	step("done")
}

// roundWait bounds each wait of the round that a planted fault can trip, well inside a row's 60 s.
const roundWait = 20 * time.Second

func requireRoundNotStarted(t *testing.T, view dispatch.WorkflowSnapshot, what string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if slot := typedPlanSlot(t, view, id); slot.Ready || slot.LaunchReady || slot.Attempt != "" {
			t.Fatalf("%s: task %s is ready or started: %+v", what, id, slot)
		}
	}
}

// requirePrecedingReview reads a repeat review's brief, which links the review report before it
// and the exact revision that report reviewed, and the comparison Dispatch bound to the launch,
// whose range starts at that revision.
func requirePrecedingReview(t *testing.T, r *tasksRig, review attestationTask, previous report.Receipt, revision string) {
	t.Helper()
	link := fmt.Sprintf("Preceding review report %s (attempt %s, launch %d) at revision %s.", previous.ID, previous.Run, previous.Launch, revision)
	if !strings.Contains(review.message, link) {
		t.Fatalf("the repeated review brief links its preceding report and reviewed revision: the brief of %s lacks %q:\n%s",
			review.start.Run, link, review.message)
	}
	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatalf("read the scratch Dispatch launch: %v", err)
	}
	defer func() { _ = db.Close(testwait.Context(t)) }()
	var comparison report.ReviewComparison
	if err := db.QueryRow(t.Context(), `select coalesce(review_comparison, '{}'::jsonb) from workflow_run_launches
		where issue_key = $1 and run_id = $2 and launch = $3`, r.key, review.start.Run, review.start.Launch).Scan(&comparison); err != nil {
		t.Fatalf("read the review comparison of %s: %v", review.start.Run, err)
	}
	if comparison.PreviousReceipt != previous.ID || comparison.Previous != revision || comparison.Head != review.placement.Revision {
		t.Fatalf("the repeated review's range starts at the revision its preceding report reviewed: the launch of %s binds %+v, want the report %s at %s up to %s",
			review.start.Run, comparison, previous.ID, revision, review.placement.Revision)
	}
}

func requireRoundInputs(t *testing.T, view dispatch.WorkflowSnapshot, what, attempt string, want ...report.AttemptInput) {
	t.Helper()
	got := attestationAttempt(t, view, attempt).Inputs
	if len(got) != len(want) || slices.ContainsFunc(want, func(edge report.AttemptInput) bool { return !slices.Contains(got, edge) }) {
		t.Fatalf("%s: attempt %s holds the inputs %+v, want %+v", what, attempt, got, want)
	}
}

// requireRoundCheckout clones the repository and checks out revision as the agent of a task does,
// then reads the files of the tree there. It reports each file that differs and lets the test go on.
func requireRoundCheckout(t *testing.T, r *tasksRig, what, branch, revision string, files map[string]string) {
	t.Helper()
	requireJoinedCheckout(t, r, what, branch, revision, "", files)
}

// requireJoinedCheckout checks out start on branch as a task's agent does and, where join is set,
// merges the input revision join that its brief names, then reads the files of the resulting tree.
func requireJoinedCheckout(t *testing.T, r *tasksRig, what, branch, start, join string, files map[string]string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "copy")
	r.git.Run(r.repo.Dir(), "git", "clone", "--quiet", "--no-checkout", r.repo.Dir(), dir)
	r.git.Run(dir, "git", "checkout", "--quiet", "-B", branch, start)
	want := start
	if join != "" {
		r.git.Run(dir, "git", "merge", "--quiet", "--no-edit", join)
		want = join
	}
	if _, err := r.git.Try(dir, "git", "merge-base", "--is-ancestor", want, "HEAD"); err != nil {
		t.Fatalf("%s: the checkout of %s does not hold %s: %v", what, branch, want, err)
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(got) != files[name] {
			t.Errorf("%s: the checkout of %s from %s joined with %q holds %s = %q (%v), want %q", what, branch, start, join, name, got, err, files[name])
		}
	}
}

// roundBriefInputRevision reads the revision at which a task's brief names the report of input task id.
func roundBriefInputRevision(t *testing.T, r *tasksRig, task attestationTask, id string) string {
	t.Helper()
	prefix := fmt.Sprintf("Input %s/plan-md#%s@1 at ", r.key, id)
	_, rest, found := strings.Cut(task.message, prefix)
	revision, _, named := strings.Cut(rest, ":")
	if !found || !named {
		t.Fatalf("the brief of %s names no input report of %s:\n%s", task.start.Run, id, task.message)
	}
	return revision
}

// requireRoundTargets reads a check's stored report: its tested revision, and its verdict for each
// target, which is a failure for the targets it names and a pass for the others.
func requireRoundTargets(t *testing.T, view dispatch.WorkflowSnapshot, what string, receipt report.Receipt, revision string, targets ...string) {
	t.Helper()
	attempt := attestationAttempt(t, view, receipt.Run)
	if attempt.Report == nil || attempt.Report.ID != receipt.ID || attempt.Report.Commit != revision || !attempt.Report.Facts.SameAs(receipt.Facts) {
		t.Fatalf("%s: attempt %s stores the report %+v, want %s at %s", what, receipt.Run, attempt.Report, receipt.ID, revision)
	}
	var verdicts []string
	for _, target := range targets {
		input, found := taskAttemptOf(view, target)
		if !found || !slices.Contains(attempt.Inputs, report.AttemptInput{Attempt: target, Attests: true}) {
			t.Fatalf("%s: attempt %s does not attest %s: %+v", what, receipt.Run, target, attempt.Inputs)
		}
		verdict := "pass"
		if attempt.Report.Verdict == "fail" && slices.Contains(attempt.Report.FailedTasks, input.Definition.ID) {
			verdict = "fail"
		}
		verdicts = append(verdicts, input.Definition.ID+"="+verdict)
	}
	if attempt.Report.Verdict == "fail" && len(attempt.Report.FailedTasks) == 0 {
		t.Fatalf("%s: the failed report %s names no failed target", what, receipt.ID)
	}
	t.Logf("%s: report %s at %s records %v", what, receipt.ID, revision, verdicts)
}

func requireNoRoundReturn(t *testing.T, view dispatch.WorkflowSnapshot, what, attempt string) {
	t.Helper()
	failed := attestationAttempt(t, view, attempt)
	for _, other := range view.Attempts {
		if other.Previous == attempt || other.TaskKey == failed.TaskKey && other.ID != attempt {
			t.Fatalf("%s: attempt %s of %s follows %s", what, other.ID, other.TaskKey, attempt)
		}
	}
	if slot := typedPlanSlot(t, view, failed.Definition.ID); slot.Attempt != attempt {
		t.Fatalf("%s: task %s moved from %s to %s", what, failed.Definition.ID, attempt, slot.Attempt)
	}
}

func requireRoundOpen(t *testing.T, view dispatch.WorkflowSnapshot, what, failed string, members ...string) dispatch.WorkflowFailureRound {
	t.Helper()
	if len(view.FailureRounds) != 1 {
		t.Fatalf("%s: the workflow holds the rounds %+v, want one", what, view.FailureRounds)
	}
	round := view.FailureRounds[0]
	if !slices.Equal(round.Failed, []string{failed}) || slices.ContainsFunc(members, func(id string) bool { return !slices.Contains(round.Members, id) }) {
		t.Fatalf("%s: the round %+v, want only %s failed and the members %v", what, round, failed, members)
	}
	return round
}

// requireRoundReturnRefused sends the return the daemon sends for a failed attempt and requires
// Dispatch to refuse it while a confirmed check of the round has not reported.
func requireRoundReturnRefused(t *testing.T, r *tasksRig, client *dispatch.HTTPClient, view dispatch.WorkflowSnapshot, id string, failed report.Receipt, round dispatch.WorkflowFailureRound, finding string) {
	t.Helper()
	slot := typedPlanSlot(t, view, id)
	attempt := attestationAttempt(t, view, failed.Run)
	architect := r.claims[r.token(claim.RoleArchitect)]
	retry := &report.TaskRetry{Attempt: attempt.ID, Receipt: failed.ID, Inputs: append([]report.AttemptInput{}, attempt.Inputs...),
		Findings: []string{finding}, Round: &round}
	_, err := client.TakeTask(t.Context(), r.key, slot.Key, dispatch.TaskTake{TeamRun: attempt.TeamRun, RequestID: uuid.NewString(),
		ReadinessRevision: slot.ReadinessRevision, ArchitectSession: architect.session, Retry: retry})
	var refused *dispatch.Error
	if !errors.As(err, &refused) || refused.Status != http.StatusConflict || !strings.Contains(refused.Message, "have not settled a failure") {
		t.Fatalf("no return happens while R is held: Dispatch answered the return of %s with %v, want 409 until every check of the round reports", failed.Run, err)
	}
}

// requireOneRoundReturn reads the one return of a failed task: it follows the failed attempt and
// carries the failed check's report among its findings, and each finding is a report of the round.
func requireOneRoundReturn(t *testing.T, view dispatch.WorkflowSnapshot, what, id string, failed, finding report.Receipt, serial int64, round ...string) string {
	t.Helper()
	var returns []string
	for _, attempt := range view.Attempts {
		if attempt.Definition.ID == id && attempt.ID != failed.Run {
			returns = append(returns, attempt.ID)
		}
	}
	if len(returns) != 1 || typedPlanSlot(t, view, id).Attempt != returns[0] {
		t.Fatalf("%s: task %s has the new attempts %v after %s, want one current return", what, id, returns, failed.Run)
	}
	fix := attestationAttempt(t, view, returns[0])
	if fix.Previous != failed.Run || !slices.Contains(fix.Findings, finding.ID) ||
		slices.ContainsFunc(fix.Findings, func(receipt string) bool { return receipt != finding.ID && !slices.Contains(round, receipt) }) {
		t.Fatalf("%s: the return %s follows %q with the findings %v, want %s with %s among the reports %v of the round",
			what, fix.ID, fix.Previous, fix.Findings, failed.Run, finding.ID, append([]string{finding.ID}, round...))
	}
	if checked := attestationAttempt(t, view, finding.Run); checked.Report == nil || checked.Report.ID != finding.ID ||
		checked.Decision != "fail" || checked.CheckSerial != serial {
		t.Fatalf("%s: the failed check %s does not keep its report %s decided by check serial %d: %+v", what, finding.Run, finding.ID, serial, checked)
	}
	return fix.ID
}

func requireDependentHeld(t *testing.T, view dispatch.WorkflowSnapshot, what string, dependent attestationTask, input string) {
	t.Helper()
	attempt := attestationAttempt(t, view, dependent.start.Run)
	var live int
	for _, launch := range attempt.Launches {
		if !launch.Retired {
			live++
		}
	}
	if !attempt.Current || len(attempt.Launches) != 1 || live != 1 || attempt.Launches[0].Number != dependent.start.Launch ||
		attempt.Launches[0].Session != dependent.worker.session ||
		!slices.Equal(attempt.Inputs, []report.AttemptInput{{Attempt: input}}) || typedPlanSlot(t, view, attempt.Definition.ID).Attempt != attempt.ID {
		t.Fatalf("%s: attempt %s is current=%t with the launches %+v and the inputs %+v, want its one running launch %d in session %s on input %s",
			what, attempt.ID, attempt.Current, attempt.Launches, attempt.Inputs, dependent.start.Launch, dependent.worker.session, input)
	}
}

// roundConflictWorker stands in for the merge window's conflict worker, so Dispatch binds a
// comparison to each review launch. It answers each review comparison as a busy worker does: the
// subject with no proof of a merge base.
func roundConflictWorker(t *testing.T) string {
	t.Helper()
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var asked struct {
			Repo         string `json:"repo"`
			RepositoryID int64  `json:"repository_id"`
			Base         string `json:"base"`
			Head         string `json:"head"`
			Previous     string `json:"previous,omitempty"`
		}
		if req.Method != http.MethodPost || req.URL.Path != "/v1/review-comparison" || json.NewDecoder(req.Body).Decode(&asked) != nil {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"subject": asked})
	}))
	t.Cleanup(worker.Close)
	return worker.URL
}

// roundNotices reads the notices Dispatch wrote for a session: the comments that mention it and the
// state of their delivery.
func roundNotices(t *testing.T, r *tasksRig, session string) []roundNotice {
	t.Helper()
	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatalf("read the scratch Dispatch notices: %v", err)
	}
	defer func() { _ = db.Close(testwait.Context(t)) }()
	rows, err := db.Query(t.Context(), `select c.id::text, c.body, coalesce((select d.state from comment_deliveries d
			where d.comment_id = c.id and d.target = m.target order by d.attempt desc limit 1), '')
		from comments c join comment_mentions m on m.comment_id = c.id
		where c.issue_key = $1 and m.target = $2 order by c.created_at, c.id`, r.key, "session:"+session)
	if err != nil {
		t.Fatalf("read the notices to session %s: %v", session, err)
	}
	notices, err := pgx.CollectRows(rows, pgx.RowToStructByPos[roundNotice])
	if err != nil {
		t.Fatalf("read the notices to session %s: %v", session, err)
	}
	return notices
}

type roundNotice struct {
	ID    string
	Body  string
	State string
}

func requireDependentNotice(t *testing.T, r *tasksRig, dependent attestationTask, what, input, inputAttempt, change, revision string, receipts ...string) roundNotice {
	t.Helper()
	want := fmt.Sprintf("Input task `%s` (attempt `%s`) %s at revision `%s`", input, inputAttempt, change, revision)
	reports := make([]string, len(receipts))
	for i, receipt := range receipts {
		reports[i] = fmt.Sprintf("Report `%s`. Your task `", receipt)
	}
	own := fmt.Sprintf("(attempt `%s`) continues with its original inputs.", dependent.start.Run)
	var found roundNotice
	var seen []roundNotice
	if !testwait.Holds(roundWait, testwait.Poll, func() bool {
		seen = roundNotices(t, r, dependent.worker.session)
		for _, notice := range seen {
			if strings.HasPrefix(notice.Body, want) && slices.ContainsFunc(reports, func(tail string) bool { return strings.Contains(notice.Body, tail) }) && strings.HasSuffix(notice.Body, own) && notice.State != "" {
				found = notice
				return true
			}
		}
		return false
	}) {
		t.Fatalf("%s: the notices to D's session %s are %+v, want one that opens %q and holds one of %q and %q", what, dependent.worker.session, seen, want, reports, own)
	}
	return found
}
