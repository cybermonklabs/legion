//go:build e2e

package daemon

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const rerunExtraCheck = "proof-extra"

// TestComposedRerunOnlyTheReportedCommitIsCheckedLive follows one delivery through the daemon: two
// pushes before the producer's report, the assigned tester's run at the reported commit, two pushes
// after the report, the refused resend of the first report with the new commit, the producer's new
// attempt, fresh checks, review and acceptance at the new report, a destination merge, a failing
// run that blocks with every approval standing, its retraction by its author, the pass and the
// protected write.
func TestComposedRerunOnlyTheReportedCommitIsCheckedLive(t *testing.T) {
	t.Parallel()
	r := newRerunStory(t, "rerun-reported", true)
	r.verify("The delivered change passes proof at the head.")
	r.openPull()
	r.selectPlan(r.deliveryPlan()...)
	join := r.worker(claim.RoleImplementer, "join")

	first := r.push(map[string]string{"work.txt": "first push before the report\n"}, "First push before the report")
	a := r.push(map[string]string{"work.txt": "second push before the report\n"}, "Second push before the report")
	view := r.snapshot("pushes-before-report")
	if started := len(r.launches(claim.RoleTester, "")) + len(r.launches(claim.RoleReviewer, "")); started != 0 ||
		len(r.attemptsOf(view, "test")) != 0 || len(r.attemptsOf(view, "review")) != 0 {
		t.Fatalf("two pushes before any report started %d checker processes and attempts %+v %+v; want none before the producer reports",
			started, r.attemptsOf(view, "test"), r.attemptsOf(view, "review"))
	}
	produced := r.report(join, report.Facts{Summary: "Deliver the work at A", Commit: a, Body: `{}`, PullRequest: r.pull.result()}, true)

	tester := r.worker(claim.RoleTester, "test")
	reviewer := r.worker(claim.RoleReviewer, "review")
	view = r.snapshot("checkers-at-a")
	testAtA, reviewAtA := r.attemptOf(view, tester.start.Attempt), r.attemptOf(view, reviewer.start.Attempt)
	for _, checker := range []struct {
		name    string
		attempt dispatch.WorkflowAttempt
		w       rerunWorker
	}{{"tester", testAtA, tester}, {"reviewer", reviewAtA, reviewer}} {
		revision, session := launchedAt(checker.attempt)
		if revision != a || session != checker.w.start.Session || session == join.start.Session ||
			!slices.Equal(checker.attempt.Definition.Attests, []string{"join"}) {
			t.Fatalf("the %s started on %s under session %s with definition %+v; want the reported commit %s, its own session and the plan's attestation of join",
				checker.name, revision, session, checker.attempt.Definition, a)
		}
		if prompt := r.prompt(checker.w); !strings.Contains(prompt, checker.w.start.Task) || !strings.Contains(prompt, "as "+checker.name) {
			t.Fatalf("the %s's instructions do not name its task %s and role: %s", checker.name, checker.w.start.Task, prompt)
		}
	}
	if results := r.results(first); len(results) != 0 {
		t.Fatalf("Dispatch holds results %+v at the unreported push %s", results, first)
	}

	const controlA = "Reverted the delivered change at A and proof failed."
	status, atA, answer := r.record(tester, "pass", a, controlA)
	if status != http.StatusCreated || atA.Session != tester.start.Session || atA.Role != "tester" || atA.Control != controlA ||
		atA.Commit != a || atA.Version != 1 || atA.CarriedFrom != "" {
		t.Fatalf("the assigned tester's run at A was stored as %+v (HTTP %d %s); want its own session, role tester, its control and version 1", atA, status, answer)
	}
	tested := r.report(tester, report.Facts{Summary: "proof passed at A", Verdict: "pass", Commit: a, Body: `{}`}, true)
	if _, held := r.settled(tested.Run, "pass", true); !held {
		t.Fatalf("the tester's pass at A did not stand after its run: %+v", r.attemptOf(r.snapshot("tester-pass-a"), tested.Run))
	}

	reviewed := r.report(reviewer, report.Facts{Summary: "Reviewed A", Verdict: "pass", Commit: a, Body: `{}`}, true)
	if _, held := r.settled(reviewed.Run, "pass", true); !held {
		t.Fatalf("the reviewer's pass at A did not stand: %+v", r.attemptOf(r.snapshot("reviewer-pass-a"), reviewed.Run))
	}

	changed := r.push(map[string]string{"work.txt": "first push after the report\n"}, "First push after the report")
	resend := report.Submission{Launch: join.start.Launch, BindingID: join.start.BindingID,
		Facts: report.Facts{Summary: "Deliver the work at A", Commit: changed, Body: `{}`, PullRequest: r.pull.result()}}
	status, answer = r.send(join.client, "resend-with-new-commit", http.MethodPut,
		"/api/v2/issues/"+r.issue+"/runs/"+join.start.Attempt+"/reports", uuid.NewString(), resend)
	if status != http.StatusConflict || rerunCode(answer) != "RUN_REPORT_CONFLICT" {
		t.Fatalf("the resend of the first report with the pushed commit %s answered HTTP %d %s; want 409 RUN_REPORT_CONFLICT", changed, status, answer)
	}
	join = r.next(join)
	if view = r.snapshot("producer-returned"); join.start.Attempt == produced.Run || r.attemptOf(view, join.start.Attempt).Task != "join" {
		t.Fatalf("the producer's session received attempt %s; want a new attempt after %s", join.start.Attempt, produced.Run)
	}
	if kept := r.attemptOf(r.snapshot("first-report-kept"), produced.Run); kept.Current || kept.Report == nil || kept.Report.ID != produced.ID || kept.Report.Commit != a {
		t.Fatalf("after the push the first report is %+v on attempt %+v; want receipt %s kept at A and its attempt no longer current", kept.Report, kept, produced.ID)
	}
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool { return !r.attemptOf(r.snapshot("tester-a-after-push"), tested.Run).PassStands }) {
		t.Fatalf("the tester's pass at A still stands after the ordinary push %s: %+v", changed, r.attemptOf(r.snapshot("tester-a-stands"), tested.Run))
	}

	r.home.approve(r.home.uploadDocument(r.issue, "verification.md", ":::check{#"+rerunCheck+
		` negative_control="Revert the delivered change. The check must fail." branches="`+r.branch+`"}`+"\nThe delivered change passes proof at the head.\n:::\n\n"+
		":::check{#"+rerunExtraCheck+` negative_control="Remove the new file. The check must fail." branches="`+r.branch+`"}`+"\nThe delivered change adds its notes.\n:::\n"))
	b := r.push(map[string]string{"notes.txt": "second push after the report, outside proof's input\n"}, "Second push after the report")
	if got := len(r.launches(claim.RoleTester, "")); got != 1 {
		t.Fatalf("the daemon started %d tester processes across the pushes; want the one it started for A", got)
	}
	view = r.snapshot("pushes-after-report")
	if attempts := r.attemptsOf(view, "test"); len(attempts) != 1 {
		t.Fatalf("the pushes after the report made test attempts %+v; want none before the producer reports again", attempts)
	}
	reported := r.report(join, report.Facts{Summary: "Deliver the work at B", Commit: b, Body: `{}`, PullRequest: r.pull.result()}, true)

	tester = r.next(tester)
	reviewer = r.next(reviewer)
	view = r.snapshot("checkers-at-b")
	for _, checker := range []rerunWorker{tester, reviewer} {
		attempt := r.attemptOf(view, checker.start.Attempt)
		if revision, session := launchedAt(attempt); revision != b || session != checker.start.Session {
			t.Fatalf("the checker's new attempt %s started at %s under %s; want the new report's commit %s on the same assigned session %s", attempt.ID, revision, session, b, checker.start.Session)
		}
	}
	for task, want := range map[string]string{"test": tester.start.Attempt, "review": reviewer.start.Attempt} {
		var atB []string
		for _, attempt := range r.attemptsOf(view, task) {
			if revision, _ := launchedAt(attempt); revision == b {
				atB = append(atB, attempt.ID)
			}
		}
		if !slices.Equal(atB, []string{want}) {
			t.Fatalf("%s has attempts %v at B; want the one assignment %s", task, atB, want)
		}
	}
	status, _, answer = r.carry(tester, a, b, "The second push changed no input of proof.")
	if status != http.StatusConflict || rerunCode(answer) != "CARRY_RANGE_NOT_CONFIRMED" {
		t.Fatalf("a carry of A's pass across the ordinary commits to B answered HTTP %d %s; want 409 CARRY_RANGE_NOT_CONFIRMED", status, answer)
	}
	reviewedB := r.report(reviewer, report.Facts{Summary: "Reviewed B", Verdict: "pass", Commit: b, Body: `{}`}, true)
	if _, held := r.settled(reviewedB.Run, "pass", true); !held {
		t.Fatalf("the reviewer's pass at B waits while the tester decides the checks: %+v", r.attemptOf(r.snapshot("review-b"), reviewedB.Run))
	}
	const controlB = "Reverted the delivered change at B and proof failed."
	const controlExtra = "Removed the notes at B and proof-extra failed."
	for check, control := range map[string]string{rerunCheck: controlB, rerunExtraCheck: controlExtra} {
		if status, stored, answer := r.recordCheck(tester, check, "pass", b, control); status != http.StatusCreated ||
			stored.Session != tester.start.Session || stored.Role != "tester" || stored.Control != control {
			t.Fatalf("the tester's run of %s at B was stored as %+v (HTTP %d %s)", check, stored, status, answer)
		}
	}
	testedB := r.report(tester, report.Facts{Summary: "Both checks passed at B", Verdict: "pass", Commit: b, Body: `{}`}, true)
	if _, held := r.settled(testedB.Run, "pass", true); !held {
		t.Fatalf("the tester's pass at B did not stand: %+v", r.attemptOf(r.snapshot("tester-b"), testedB.Run))
	}
	perCheck := map[string]int{}
	for _, result := range r.results(b) {
		perCheck[result.Check]++
	}
	if perCheck[rerunCheck] != 1 || perCheck[rerunExtraCheck] != 1 || len(perCheck) != 2 {
		t.Fatalf("Dispatch holds results %v at B; want each applicable check decided once", perCheck)
	}
	accepted := r.accept("acceptance-b", b, reviewedB)
	view = r.snapshot("accepted-b")
	if attempt := r.attemptOf(view, accepted.Run); attempt.Report == nil || attempt.Report.Commit != b || !attempt.PassStands {
		t.Fatalf("the architect's acceptance at B does not stand: %+v", attempt)
	}
	for _, old := range []string{tested.Run, reviewed.Run, produced.Run} {
		if attempt := r.attemptOf(view, old); attempt.PassStands {
			t.Fatalf("attempt %s from before the ordinary pushes still stands at B: %+v", old, attempt)
		}
	}

	merger := r.worker(claim.RoleMerger, "")
	r.protect()
	r.advanceMain(map[string]string{"destination.txt": "an ordinary destination commit\n"})
	c := r.mergeMain("")
	if held, got := r.publishedAs(rerunCheck, c, "no", "no_result"); !held {
		t.Fatalf("at the destination merge %s Dispatch publishes proof as %s; want no result yet", c, got)
	}
	if status, carried, answer := r.carryCheck(tester, rerunExtraCheck, b, c, "The merge of main left the notes unchanged."); status != http.StatusCreated ||
		carried.CarriedFrom != b || carried.Session != tester.start.Session || carried.Observed != "carried from "+b+": The merge of main left the notes unchanged." {
		t.Fatalf("the tester's carry of proof-extra from B to the destination merge %s was stored as %+v (HTTP %d %s)", c, carried, status, answer)
	}
	status, failed, answer := r.record(tester, "fail", c, "Reverted the delivered change at C and proof still failed.")
	if status != http.StatusCreated || failed.Session != tester.start.Session {
		t.Fatalf("the tester's failing run at C answered HTTP %d %s", status, answer)
	}
	if held, got := r.publishedAs(rerunCheck, c, "no", "fail"); !held {
		t.Fatalf("after the failing run at C Dispatch publishes proof as %s; want it failed", got)
	}
	view = r.snapshot("failing-run-at-c")
	for _, standing := range []string{reported.Run, testedB.Run, reviewedB.Run, accepted.Run} {
		if attempt := r.attemptOf(view, standing); !attempt.PassStands {
			t.Fatalf("attempt %s no longer stands at the destination merge %s: %+v", standing, c, attempt)
		}
	}
	if _, landed := r.land("blocked-by-failing-run"); landed {
		t.Fatalf("GitHub landed %s while proof's newest run there failed", c)
	}
	if status, answer := r.retract(merger, failed.ID, "Not mine to withdraw."); status == http.StatusOK || status == http.StatusCreated {
		t.Fatalf("the merger withdrew the tester's failing run: HTTP %d %s", status, answer)
	}
	if status, answer := r.retract(tester, failed.ID, "The run used a stale build of the merge."); status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("the tester could not withdraw its own failing run at C: HTTP %d %s", status, answer)
	}
	status, passed, answer := r.record(tester, "pass", c, "Reverted the delivered change at C and proof failed.")
	if status != http.StatusCreated || passed.Session != tester.start.Session || passed.Role != "tester" {
		t.Fatalf("the tester's pass at C answered HTTP %d %s", status, answer)
	}
	if held, got := r.publishedAs(rerunCheck, c, "yes", ""); !held {
		t.Fatalf("after the retraction and the pass at C Dispatch publishes proof as %s; want it passed", got)
	}
	final, landed := r.land("protected-write")
	if !landed || final.Head != c || final.State != "merged" || !final.Protected {
		t.Fatalf("the protected write at %s gave %+v (landed %t); want the exact head merged into the protected base", c, final, landed)
	}
	if attempts := r.attemptsOf(r.snapshot("after-protected-write"), "join"); len(attempts) != 2 {
		t.Fatalf("the producer has attempts %+v after the protected write; want only the two it reported", attempts)
	}
}
