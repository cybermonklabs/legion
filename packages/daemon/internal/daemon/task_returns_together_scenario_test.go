package daemon

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const returnsBuild = "ci-build"

const returnsVerification = `:::check{#joined-proof when="before_merge" surface="cli" run="check the work at its head" negative_control="Break the work and require a failure."}
The work passes at its reported head.
:::

:::check{#ci-build when="before_merge" surface="cli" negative_control="A broken build fails." ci_check="build"}
The change builds.
:::
`

// TestReturnedWorkAndItsChecksUnderTheDaemon runs each case on a scratch Dispatch with its PostgreSQL, the
// daemon and the controlled runtime. The daemon takes, returns and launches every task; the test only writes
// commits, pull request and CI observations, check results and the workers' reports. Each case reads the
// attempts and heads at the launches the runtime started, keeps the CI build passing at the tested heads
// except where a build failure starts the repair, runs the affected checks again on the corrected attempt,
// and asks Dispatch to close the issue while its pull request is open, first without and then with the
// corrected results. Each case then has the daemon's merger land the pull request through a signed GitHub
// webhook, records the build and the check at the protected merge, and closes the issue as verified.
func TestReturnedWorkAndItsChecksUnderTheDaemon(t *testing.T) {
	t.Parallel()
	t.Run("case1", func(t *testing.T) {
		t.Parallel()
		for _, order := range []string{"tester_first", "reviewer_first"} {
			t.Run(order, func(t *testing.T) {
				t.Parallel()
				returnsTogetherSoleAttempt(t, order == "tester_first")
			})
		}
	})
	t.Run("case2", func(t *testing.T) {
		t.Parallel()
		for _, variant := range []struct {
			name             string
			oneHead, running bool
			verdict          string
		}{
			{"distinct_heads_queued", false, false, "pass"},
			{"distinct_heads_running", false, true, "fail"},
			{"one_head_queued", true, false, "fail"},
			{"one_head_running", true, true, "pass"},
		} {
			t.Run(variant.name, func(t *testing.T) {
				t.Parallel()
				returnsTogetherOlderAttempt(t, variant.oneHead, variant.running, variant.verdict)
			})
		}
	})
	t.Run("case3", func(t *testing.T) {
		t.Parallel()
		returnsTogetherOverlap(t)
	})
	t.Run("case4", func(t *testing.T) {
		t.Parallel()
		returnsTogetherCIRepair(t)
	})
}

func returnsTogetherSoleAttempt(t *testing.T, testerFirst bool) {
	s := newReturnsScenario(t)
	r, client := s.r, s.client
	s.plan(`:::plan_task{#a role="implementer" merges="true" workspace="worktree"}
Implement A.
:::

:::plan_task{#t role="tester" attests="@a"}
Test A.
:::

:::plan_task{#r role="reviewer" attests="@a"}
Review A.
:::
`)
	a := s.take("a", claim.RoleImplementer, s.base, 0)
	branch := s.branchOf(a)
	h1 := r.repo.Commit(t, branch, map[string]string{"a.txt": "broken A\n"}, "Implement A")
	s.openPull(branch, h1)
	produced := s.produce(a, h1)
	s.ci(h1, branch, "success")
	tester := s.take("t", claim.RoleTester, h1, 0, s.pull)
	reviewer := s.take("r", claim.RoleReviewer, h1, 0, s.pull)
	confirmed := readTypedPlan(t, client, r.key)
	s.requirePinned(confirmed, tester.start.Run, h1, produced.Run)
	s.requirePinned(confirmed, reviewer.start.Run, h1, produced.Run)
	failedAt := s.manual(h1, "fail")
	s.requireBuildPasses(h1, "no")

	checks := []attestationTask{tester, reviewer}
	facts := []report.Facts{
		{Summary: "The test fails A at its first head.", Commit: h1, Body: `{"finding":"test"}`},
		{Summary: "The review fails A at its first head.", Commit: h1, Verdict: "fail", Body: `{"finding":"review"}`},
	}
	if !testerFirst {
		slices.Reverse(checks)
		slices.Reverse(facts)
	}
	first := checks[0].submit(t, client, facts[0])
	s.settled(checks[0])
	held := readTypedPlan(t, client, r.key)
	if slot := typedPlanSlot(t, held, "a"); slot.Attempt != produced.Run || len(taskAttempts(held, "a")) != 1 || s.returns("a") != 0 ||
		len(held.FailureRounds) != 1 || !slices.Equal(held.FailureRounds[0].Failed, []string{produced.Run}) ||
		len(held.FailureRounds[0].Members) != 2 || !slices.Contains(held.FailureRounds[0].Members, tester.start.Run) ||
		!slices.Contains(held.FailureRounds[0].Members, reviewer.start.Run) {
		t.Fatalf("after the first unnamed failure the daemon returned A or the round does not hold A with both checks: slot %+v, rounds %+v, returns %d",
			slot, held.FailureRounds, s.returns("a"))
	}
	checks[0].worker.endTurn()
	second := checks[1].submit(t, client, facts[1])
	view, repair := s.awaitReturn("a", produced.Run)
	findings := []string{first.ID, second.ID}
	slices.Sort(findings)
	got := slices.Sorted(slices.Values(repair.Findings))
	if !slices.Equal(got, findings) || s.returns("a") != 1 || len(taskAttempts(view, "a")) != 2 || len(view.FailureRounds) != 0 {
		t.Fatalf("the daemon did not return A once with both reports %v: repair %+v, returns %d, rounds %+v", findings, repair, s.returns("a"), view.FailureRounds)
	}
	for _, check := range []attestationTask{tester, reviewer} {
		if a := attestationAttempt(t, view, check.start.Run); a.Decision != string(report.TaskFail) {
			t.Fatalf("the unnamed failure of %s was not kept as a failure of A's attempt %s: %+v", check.start.Run, produced.Run, a)
		}
	}
	var roundFailed, roundMembers, roundReports []string
	if err := s.provider.QueryRow(t.Context(), `select failed::text[], members::text[], reports::text[]
		from workflow_task_failure_rounds where issue_key = $1 and id = $2 and finished_at is not null and merged_into is null`,
		r.key, held.FailureRounds[0].ID).Scan(&roundFailed, &roundMembers, &roundReports); err != nil ||
		!slices.Equal(roundFailed, []string{produced.Run}) || len(roundMembers) != 2 || !slices.Equal(slices.Sorted(slices.Values(roundReports)), findings) {
		t.Fatalf("the round that held A did not end naming only A with both reports %v: failed %v, members %v, reports %v (%v)",
			findings, roundFailed, roundMembers, roundReports, err)
	}
	if a := attestationAttempt(t, view, tester.start.Run); a.CheckSerial != failedAt.Serial {
		t.Fatalf("the tester decided on check serial %d, want %d at %s", a.CheckSerial, failedAt.Serial, h1)
	}
	checks[1].worker.endTurn()

	fix := s.take("a", claim.RoleImplementer, "", 0, s.pull)
	if fix.start.Run != repair.ID {
		t.Fatalf("the daemon launched A's attempt %s, want the returned attempt %s", fix.start.Run, repair.ID)
	}
	h2 := r.repo.Commit(t, branch, map[string]string{"a.txt": "corrected A\n"}, "Correct A from both findings")
	moveAttestationPull(r, s.provider, s.pull, h1, h2)
	corrected := s.produce(fix, h2)
	s.ci(h2, branch, "success")
	tester2 := s.take("t", claim.RoleTester, h2, 0, s.pull)
	reviewer2 := s.take("r", claim.RoleReviewer, h2, 0, s.pull)
	rechecked := readTypedPlan(t, client, r.key)
	for _, check := range []attestationTask{tester2, reviewer2} {
		if check.start.Run == tester.start.Run || check.start.Run == reviewer.start.Run {
			t.Fatalf("the check reused its failed attempt %s on the corrected work", check.start.Run)
		}
		s.requirePinned(rechecked, check.start.Run, h2, corrected.Run)
	}
	s.closeRefused("with A's failure at the first head and no result at the corrected head", true)
	s.manual(h2, "pass")
	s.requireBuildPasses(h2, "yes")
	for _, check := range []attestationTask{tester2, reviewer2} {
		s.requireStanding(s.pass(check, h2), h2, corrected.Run)
	}
	s.closeRefused("with passing checks before the delivery", false)
	s.deliver("a", branch, h2)
}

func returnsTogetherOlderAttempt(t *testing.T, oneHead, running bool, verdict string) {
	s := newReturnsScenario(t)
	r, client := s.r, s.client
	s.plan(`:::plan_task{#base role="implementer" merges="false" workspace="worktree"}
Implement the base.
:::

:::plan_task{#base-review role="reviewer" attests="@base"}
Review the base.
:::

:::plan_task{#work role="implementer" needs="@base" merges="true" workspace="worktree"}
Implement the work on the base.
:::

:::plan_task{#old role="reviewer" attests="@work"}
Review the work.
:::

:::plan_task{#check role="reviewer" needs="@base-review" attests="@work"}
Review the work on the reviewed base.
:::
`)
	base0 := s.take("base", claim.RoleImplementer, s.base, 0)
	baseBranch := s.branchOf(base0)
	hb0 := r.repo.Commit(t, baseBranch, map[string]string{"base.txt": "first base\n"}, "Implement the base")
	baseFirst := base0.submit(t, client, report.Facts{Summary: "Implemented the base.", Commit: hb0, Body: "{}"})
	base0.worker.endTurn()

	work0 := s.take("work", claim.RoleImplementer, "", 0)
	workBranch := s.branchOf(work0)
	h0 := r.repo.Commit(t, workBranch, map[string]string{"work.txt": "first work\n"}, "Implement the work")
	s.openPull(workBranch, h0)
	a0 := s.produce(work0, h0)
	s.ci(h0, workBranch, "success")
	old := s.take("old", claim.RoleReviewer, h0, 0, s.pull)
	s.requirePinned(readTypedPlan(t, client, r.key), old.start.Run, h0, a0.Run)

	baseReview := s.take("base-review", claim.RoleReviewer, "", 0)
	baseReview.submit(t, client, report.Facts{Summary: "The review fails the base.", Commit: hb0, Verdict: "fail", Body: "{}"})
	baseReview.worker.endTurn()
	_, baseReturned := s.awaitReturn("base", baseFirst.Run)
	base1 := s.take("base", claim.RoleImplementer, "", 0)
	if base1.start.Run != baseReturned.ID {
		t.Fatalf("the daemon launched the base's attempt %s, want the returned attempt %s", base1.start.Run, baseReturned.ID)
	}
	hb1 := r.repo.Commit(t, baseBranch, map[string]string{"base.txt": "reviewed base\n"}, "Correct the base")
	base1.submit(t, client, report.Facts{Summary: "Corrected the base.", Commit: hb1, Body: "{}"})
	base1.worker.endTurn()

	work1 := s.take("work", claim.RoleImplementer, "", 0, s.pull)
	if attempt := attestationAttempt(t, readTypedPlan(t, client, r.key), work1.start.Run); work1.start.Run == a0.Run || attempt.Previous != a0.Run {
		t.Fatalf("the changed base did not give the work a new attempt after %s: %+v", a0.Run, attempt)
	}
	h1 := h0
	if !oneHead {
		h1 = mergeAttestationInput(r, workBranch, baseBranch)
		moveAttestationPull(r, s.provider, s.pull, h0, h1)
	}
	a1 := s.produce(work1, h1)
	if !oneHead {
		s.ci(h1, workBranch, "success")
	}
	baseReview1 := s.take("base-review", claim.RoleReviewer, "", 0)
	s.pass(baseReview1, hb1)

	check1 := s.take("check", claim.RoleReviewer, h1, 0, s.pull)
	current := readTypedPlan(t, client, r.key)
	s.requirePinned(current, check1.start.Run, h1, a1.Run)
	if a := s.requirePinned(current, old.start.Run, h0, a0.Run); !a.Current || a.Report != nil {
		t.Fatalf("the check of the first attempt %s must still run on %s: %+v", a0.Run, h0, a)
	}
	finding := check1.submit(t, client, report.Facts{Summary: "The check fails the second attempt.", Verdict: "fail", Commit: h1, Body: "{}"})
	s.requireBuildPasses(h1, "")
	if running {
		check1.worker.endTurn()
	}
	_, returned := s.awaitReturn("work", a1.Run)
	if !slices.Equal(returned.Findings, []string{finding.ID}) || s.returns("work") != 1 {
		t.Fatalf("the daemon did not return the second attempt once with only its check's report %s: %+v, returns %d", finding.ID, returned, s.returns("work"))
	}
	var members, inputs, failed, reports []string
	if err := s.provider.QueryRow(t.Context(), `select members::text[], inputs::text[], failed::text[], reports::text[]
		from workflow_task_failure_rounds where issue_key = $1 and $2::uuid = any(failed)`, r.key, a1.Run).Scan(&members, &inputs, &failed, &reports); err != nil ||
		!slices.Equal(members, []string{check1.start.Run}) || !slices.Equal(inputs, []string{a1.Run}) ||
		!slices.Equal(failed, []string{a1.Run}) || !slices.Equal(reports, []string{finding.ID}) {
		t.Fatalf("the round of the second attempt must hold only its own check %s, not the first attempt's check %s: members %v, inputs %v, failed %v, reports %v (%v)",
			check1.start.Run, old.start.Run, members, inputs, failed, reports, err)
	}
	if a := attestationAttempt(t, readTypedPlan(t, client, r.key), old.start.Run); !a.Current || a.Report != nil {
		t.Fatalf("the return waited for or ended the check of the first attempt: %+v", a)
	}

	work2 := s.take("work", claim.RoleImplementer, "", 0, s.pull)
	if work2.start.Run != returned.ID {
		t.Fatalf("the daemon launched the work's attempt %s, want the returned attempt %s", work2.start.Run, returned.ID)
	}
	h2 := h0
	if !oneHead {
		h2 = r.repo.Commit(t, workBranch, map[string]string{"work.txt": "corrected work\n"}, "Correct the work from its check")
		moveAttestationPull(r, s.provider, s.pull, h1, h2)
	}
	a2 := s.produce(work2, h2)
	if !oneHead {
		s.ci(h2, workBranch, "success")
	}

	var check2 attestationTask
	var queued string
	if running {
		check2 = s.take("check", claim.RoleReviewer, h2, 0, s.pull)
		queued = check2.start.Run
	} else {
		testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon to take the check of the returned attempt", func() bool {
			queued = typedPlanSlot(t, readTypedPlan(t, client, r.key), "check").Attempt
			return queued != "" && queued != check1.start.Run
		})
	}
	watched := []string{a2.Run, queued}
	before := s.steady(watched...)
	checkStarts := launchesOfToken(r.rt, check1.worker.token)
	if running {
		s.requirePinned(before, queued, h2, a2.Run)
	} else if a := attestationAttempt(t, before, queued); !a.Current || a.Report != nil ||
		!slices.Contains(a.Inputs, dispatch.WorkflowInput{Attempt: a2.Run, Attests: true}) ||
		slices.ContainsFunc(a.Launches, func(l dispatch.WorkflowLaunch) bool { return l.Session != "" }) {
		t.Fatalf("the check %s of the returned attempt is not queued on %s: %+v", queued, a2.Run, a)
	}
	lateFacts := report.Facts{Summary: "The delayed review of the first attempt.", Verdict: verdict, Commit: h0, Body: "{}"}
	late, err := old.send(t, client, lateFacts)
	if err != nil || late.ID == "" || late.Status != report.Accepted || !late.ForLaunch(r.key, old.start.Run, old.start.Launch, old.saved.Session) ||
		!late.Facts.SameAs(lateFacts) {
		t.Fatalf("the first attempt's check did not keep its delayed report as its own: %+v (%v)", late, err)
	}
	old.worker.endTurn()
	s.settled(old)
	after := readTypedPlan(t, client, r.key)
	decision := report.TaskStale
	if verdict == "fail" {
		decision = report.TaskFail
	}
	if a := s.requirePinned(after, old.start.Run, h0, a0.Run); a.PassStands || a.Decision != string(decision) || a.Report == nil || a.Report.ID != late.ID {
		t.Fatalf("the delayed report must stay with the first attempt with decision %q and no pass: %+v", decision, a)
	}
	for _, id := range watched {
		if got, want := attemptFacts(attestationAttempt(t, after, id)), attemptFacts(attestationAttempt(t, before, id)); got != want {
			t.Fatalf("the delayed report changed attempt %s: before %s, after %s", id, want, got)
		}
	}
	for _, task := range []string{"work", "check"} {
		if got, want := typedPlanSlot(t, after, task).Attempt, typedPlanSlot(t, before, task).Attempt; got != want {
			t.Fatalf("the delayed report moved task %s from attempt %s to %s", task, want, got)
		}
	}
	if len(taskAttempts(after, "work")) != 3 || len(taskAttempts(after, "check")) != 2 || len(after.FailureRounds) != 0 || len(after.Defects) != 0 ||
		s.returns("work") != 1 || len(passesFor(after, a2.Run)) != 0 || launchesOfToken(r.rt, check1.worker.token) != checkStarts {
		t.Fatalf("the delayed report changed the work, its check or its worker: rounds %+v, defects %+v, returns %d, passes %v, starts %d (was %d)",
			after.FailureRounds, after.Defects, s.returns("work"), passesFor(after, a2.Run), launchesOfToken(r.rt, check1.worker.token), checkStarts)
	}
	if running {
		if saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, check2.saved.Task, queued); err != nil || !found ||
			saved.Launch != check2.saved.Launch || saved.ProcessGeneration != check2.saved.ProcessGeneration || saved.EndedAt != nil {
			t.Fatalf("the delayed report changed the running check's launch: %+v, found %t (%v), was %+v", saved, found, err, check2.saved)
		}
	} else {
		check1.worker.endTurn()
		check2 = s.take("check", claim.RoleReviewer, h2, 0, s.pull)
		if check2.start.Run != queued {
			t.Fatalf("the daemon launched the check's attempt %s, want the queued attempt %s", check2.start.Run, queued)
		}
		s.requirePinned(readTypedPlan(t, client, r.key), queued, h2, a2.Run)
	}

	starts := launchesOfToken(r.rt, check2.worker.token)
	r.ended[check2.worker.token] = true
	if err := r.rt.Stop(t.Context(), *check2.saved.ProcessLocator); err != nil {
		t.Fatalf("end the check's first process: %v", err)
	}
	check2.worker.closeConn()
	r.rt.Emit(runtime.Observation{Kind: runtime.Gone, Locator: *check2.saved.ProcessLocator})
	replacement := s.take("check", claim.RoleReviewer, h2, 0, s.pull)
	if replacement.start.Run != check2.start.Run || replacement.start.Launch <= check2.start.Launch || launchesOfToken(r.rt, replacement.worker.token) != starts+1 {
		t.Fatalf("the daemon did not relaunch the check's attempt %s once: first %+v, replacement %+v", check2.start.Run, check2.start, replacement.start)
	}
	passFacts := report.Facts{Summary: "The review passes the corrected work.", Verdict: "pass", Commit: h2, Body: "{}"}
	superseded, err := check2.send(t, client, passFacts)
	if err != nil || superseded.Status != report.Historical || !superseded.ForLaunch(r.key, check2.start.Run, check2.start.Launch, check2.saved.Session) {
		t.Fatalf("the replaced launch's pass must stay history only: %+v (%v)", superseded, err)
	}
	if view := readTypedPlan(t, client, r.key); attestationAttempt(t, view, check2.start.Run).Report != nil || len(passesFor(view, a2.Run)) != 0 {
		t.Fatalf("the replaced launch passed the returned attempt: %+v, passes %v", attestationAttempt(t, view, check2.start.Run), passesFor(view, a2.Run))
	}
	s.closeRefused("with no check result at the corrected head", true)
	accepted := s.pass(replacement, h2)
	s.requireStanding(accepted, h2, a2.Run)
	final := readTypedPlan(t, client, r.key)
	if a := attestationAttempt(t, final, check2.start.Run); a.Report == nil || a.Report.Launch != replacement.start.Launch ||
		!slices.Equal(passesFor(final, a2.Run), []string{check2.start.Run + "/" + accepted.ID}) {
		t.Fatalf("only the replacement launch's pass %s may stand for %s: %+v, passes %v", accepted.ID, a2.Run, a, passesFor(final, a2.Run))
	}
	s.manual(h2, "pass")
	s.requireBuildPasses(h2, "yes")
	s.closeRefused("with passing checks before the delivery", false)
	s.awaitPlan("a new attempt of the first attempt's check on the returned attempt", func(view dispatch.WorkflowSnapshot) bool {
		id := typedPlanSlot(t, view, "old").Attempt
		return id != "" && id != old.start.Run
	})
	recheck := s.take("old", claim.RoleReviewer, h2, 0, s.pull)
	s.requirePinned(readTypedPlan(t, client, r.key), recheck.start.Run, h2, a2.Run)
	s.requireStanding(s.pass(recheck, h2), h2, a2.Run)
	delivered := h2
	if oneHead {
		delivered = mergeAttestationInput(r, workBranch, baseBranch)
		moveAttestationPull(r, s.provider, s.pull, h2, delivered)
		s.ci(delivered, workBranch, "success")
		s.manual(delivered, "pass")
		s.requireBuildPasses(delivered, "yes")
	}
	s.deliver("work", workBranch, delivered)
}

func returnsTogetherOverlap(t *testing.T) {
	s := newReturnsScenario(t)
	r, client := s.r, s.client
	prefix := claim.IssueBranch(r.key)
	inputs := []string{"a", "b", "c"}
	heads := make(map[string]string)
	for _, id := range inputs {
		heads[id] = r.repo.Commit(t, prefix+"."+id, map[string]string{id + ".txt": "first " + id + "\n"}, "Implement "+id)
	}
	joinBranch := prefix + ".join"
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+joinBranch, heads["a"])
	mergeAttestationInput(r, joinBranch, prefix+".b")
	h1 := mergeAttestationInput(r, joinBranch, prefix+".c")
	s.openPull(joinBranch, h1)
	pull := fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, s.pull)
	s.plan(fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false" workspace="worktree"}
Implement A.
:::

:::plan_task{#b role="implementer" merges="false" workspace="worktree"}
Implement B.
:::

:::plan_task{#c role="implementer" merges="false" workspace="worktree"}
Implement C.
:::

:::plan_task{#j role="joiner" needs="@a @b @c" merges="true" pull_request=%[1]q}
Join the reported heads of A, B and C.
:::

:::plan_task{#t role="reviewer" needs="@j" attests="@a"}
Check A.
:::

:::plan_task{#w role="reviewer" needs="@j" attests="@a @b"}
Check A and B together.
:::

:::plan_task{#r role="reviewer" needs="@j" attests="@b @c"}
Check B and C together.
:::

:::plan_task{#s role="reviewer" needs="@j" attests="@c"}
Check C.
:::
`, pull))
	produced := make(map[string]report.Receipt)
	for _, id := range inputs {
		task := s.take(id, claim.RoleImplementer, s.base, 0)
		produced[id] = task.submit(t, client, report.Facts{Summary: "Implemented " + id + ".", Commit: heads[id], Body: "{}"})
		task.worker.endTurn()
	}
	join := s.take("j", "joiner", h1, s.pull)
	joined := s.produce(join, h1)
	s.ci(h1, joinBranch, "success")
	s.requireBuildPasses(h1, "")
	attests := map[string][]string{"t": {"a"}, "w": {"a", "b"}, "r": {"b", "c"}, "s": {"c"}}
	runs := func(ids ...string) []string {
		out := make([]string, 0, len(ids))
		for _, id := range ids {
			out = append(out, produced[id].Run)
		}
		slices.Sort(out)
		return out
	}
	checks := make(map[string]attestationTask)
	for _, id := range []string{"t", "w", "r", "s"} {
		checks[id] = s.take(id, claim.RoleReviewer, "", 0, s.pull)
	}
	confirmed := readTypedPlan(t, client, r.key)
	for id, check := range checks {
		s.requirePinned(confirmed, check.start.Run, check.placement.Revision, runs(attests[id]...)...)
	}
	checkRuns := func(ids ...string) []string {
		out := make([]string, 0, len(ids))
		for _, id := range ids {
			out = append(out, checks[id].start.Run)
		}
		slices.Sort(out)
		return out
	}
	fail := func(id, summary string, named ...string) report.Receipt {
		t.Helper()
		receipt := checks[id].submit(t, client, report.Facts{Summary: summary, Verdict: "fail", Commit: checks[id].placement.Revision, Body: "{}", FailedTasks: named})
		s.settled(checks[id])
		checks[id].worker.endTurn()
		return receipt
	}
	requireHold := func(when string, round string) dispatch.WorkflowSnapshot {
		t.Helper()
		view := readTypedPlan(t, client, r.key)
		for _, id := range inputs {
			if slot := typedPlanSlot(t, view, id); slot.Attempt != produced[id].Run || len(taskAttempts(view, id)) != 1 || s.returns(id) != 0 {
				t.Fatalf("the daemon returned %s %s: slot %+v, %d returns", id, when, slot, s.returns(id))
			}
		}
		if len(view.FailureRounds) != 1 || round != "" && view.FailureRounds[0].ID != round {
			t.Fatalf("the round of the failures did not stay open %s: %+v", when, view.FailureRounds)
		}
		return view
	}

	failedT := fail("t", "T finds A broken.")
	opened := requireHold("after T's failure", "")
	if round := opened.FailureRounds[0]; !slices.Equal(slices.Sorted(slices.Values(round.Members)), checkRuns("t", "w")) ||
		!slices.Equal(round.Failed, runs("a")) {
		t.Fatalf("T's failure did not hold A with T and W: %+v", round)
	}
	failedR := fail("r", "R finds B broken.", "b")
	combined := requireHold("after R's failure", opened.FailureRounds[0].ID)
	if round := combined.FailureRounds[0]; !slices.Equal(slices.Sorted(slices.Values(round.Members)), checkRuns("t", "w", "r", "s")) ||
		!slices.Equal(slices.Sorted(slices.Values(round.Failed)), runs("a", "b")) {
		t.Fatalf("the failures of A and B did not join through W into one round of T, W, R and S: %+v", round)
	}
	failedW := fail("w", "W finds A and B broken together.", "a", "b")
	requireHold("while S is still open", opened.FailureRounds[0].ID)
	s.pass(checks["s"], checks["s"].placement.Revision)

	var view dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon to return A and B", func() bool {
		view = readTypedPlan(t, client, r.key)
		return typedPlanSlot(t, view, "a").Attempt != produced["a"].Run && typedPlanSlot(t, view, "b").Attempt != produced["b"].Run
	})
	own := map[string][]string{"a": {failedT.ID, failedW.ID}, "b": {failedR.ID, failedW.ID}}
	returned := make(map[string]string)
	for id, findings := range own {
		next := attestationAttempt(t, view, typedPlanSlot(t, view, id).Attempt)
		slices.Sort(findings)
		if next.Previous != produced[id].Run || !slices.Equal(slices.Sorted(slices.Values(next.Findings)), findings) ||
			len(taskAttempts(view, id)) != 2 || s.returns(id) != 1 {
			t.Fatalf("the daemon did not return %s once with its findings %v: %+v, %d returns", id, findings, next, s.returns(id))
		}
		returned[id] = next.ID
	}
	if slot := typedPlanSlot(t, view, "c"); slot.Attempt != produced["c"].Run || s.returns("c") != 0 || len(view.FailureRounds) != 0 {
		t.Fatalf("the daemon returned C, which no failure named, or kept the round open: slot %+v, %d returns, rounds %+v", slot, s.returns("c"), view.FailureRounds)
	}

	moved := make(map[string]string)
	for _, id := range []string{"a", "b"} {
		moved[id] = r.repo.Commit(t, prefix+"."+id, map[string]string{id + ".txt": "corrected " + id + "\n"}, "Correct "+id+" from its findings")
	}
	mergeAttestationInput(r, joinBranch, prefix+".a")
	h2 := mergeAttestationInput(r, joinBranch, prefix+".b")
	moveAttestationPull(r, s.provider, s.pull, h1, h2)
	for _, id := range []string{"a", "b"} {
		fix := s.take(id, claim.RoleImplementer, s.base, 0)
		if fix.start.Run != returned[id] {
			t.Fatalf("the daemon launched %s's attempt %s, want the returned attempt %s", id, fix.start.Run, returned[id])
		}
		produced[id] = fix.submit(t, client, report.Facts{Summary: "Corrected " + id + ".", Commit: moved[id], Body: "{}"})
		fix.worker.endTurn()
	}
	join2 := s.take("j", "joiner", h2, s.pull)
	if join2.start.Run == join.start.Run {
		t.Fatalf("the joiner reused its attempt %s for the corrected inputs", join.start.Run)
	}
	rejoined := s.produce(join2, h2)
	s.ci(h2, joinBranch, "success")
	fresh := make(map[string]attestationTask)
	for _, id := range []string{"t", "w", "r", "s"} {
		fresh[id] = s.take(id, claim.RoleReviewer, "", 0, s.pull)
	}
	rechecked := readTypedPlan(t, client, r.key)
	for id, check := range fresh {
		if check.start.Run == checks[id].start.Run || id != "s" && check.placement.Revision == checks[id].placement.Revision {
			t.Fatalf("%s did not check its corrected inputs in a new attempt at a new revision: first %+v, now %+v", id, checks[id].placement, check.placement)
		}
		s.requirePinned(rechecked, check.start.Run, check.placement.Revision, runs(attests[id]...)...)
	}
	s.closeRefused("with no check result at the corrected join", true)
	s.manual(h2, "pass")
	s.requireBuildPasses(h2, "yes")
	for id, check := range fresh {
		s.requireStanding(s.pass(check, check.placement.Revision), check.placement.Revision, runs(attests[id]...)...)
	}
	t.Logf("the corrected join %s of %s replaced %s", rejoined.ID, h2, joined.ID)
	s.closeRefused("with passing checks before the delivery", false)
	s.deliver("j", joinBranch, h2)
}

func returnsTogetherCIRepair(t *testing.T) {
	s := newReturnsScenario(t)
	r, client := s.r, s.client
	s.plan(`:::plan_task{#work role="implementer" merges="true" workspace="worktree"}
Implement the work.
:::

:::plan_task{#test role="tester" attests="@work"}
Test the work.
:::

:::plan_task{#review role="reviewer" attests="@work"}
Review the work.
:::
`)
	work := s.take("work", claim.RoleImplementer, s.base, 0)
	branch := s.branchOf(work)
	h1 := r.repo.Commit(t, branch, map[string]string{"work.txt": "broken work\n"}, "Implement the work")
	s.openPull(branch, h1)
	produced := s.produce(work, h1)
	tester := s.take("test", claim.RoleTester, h1, 0, s.pull)
	reviewer := s.take("review", claim.RoleReviewer, h1, 0, s.pull)
	confirmed := readTypedPlan(t, client, r.key)
	s.requirePinned(confirmed, tester.start.Run, h1, produced.Run)
	s.requirePinned(confirmed, reviewer.start.Run, h1, produced.Run)

	s.ci(h1, branch, "failure")
	view, repair := s.awaitReturn("work", produced.Run)
	if repair.FixCheck != returnsBuild || len(repair.Findings) != 1 || s.returns("work") != 1 || len(view.CIFailures) != 1 ||
		view.CIFailures[0].Fix != repair.ID || view.CIFailures[0].Source != produced.Run || view.CIFailures[0].Head != h1 ||
		view.CIFailures[0].Check != returnsBuild {
		t.Fatalf("the build failure did not return the work once as its repair: repair %+v, failures %+v, returns %d", repair, view.CIFailures, s.returns("work"))
	}
	fix := s.take("work", claim.RoleImplementer, "", 0, s.pull)
	if fix.start.Run != repair.ID {
		t.Fatalf("the daemon launched the work's attempt %s, want the repair %s", fix.start.Run, repair.ID)
	}
	starts := launchesOfToken(r.rt, fix.worker.token)
	s.manual(h1, "fail")
	for _, check := range []struct {
		task  attestationTask
		facts report.Facts
	}{
		{tester, report.Facts{Summary: "The test names the work while its repair runs.", Commit: h1, FailedTasks: []string{"work"}, Body: `{"finding":"test"}`}},
		{reviewer, report.Facts{Summary: "The review names the work while its repair runs.", Commit: h1, Verdict: "fail", FailedTasks: []string{"work"}, Body: `{"finding":"review"}`}},
	} {
		check.task.submit(t, client, check.facts)
		s.settled(check.task)
		check.task.worker.endTurn()
	}
	running := readTypedPlan(t, client, r.key)
	if slot := typedPlanSlot(t, running, "work"); slot.Attempt != repair.ID || len(taskAttempts(running, "work")) != 2 || s.returns("work") != 1 ||
		len(running.CIFailures) != 1 || running.CIFailures[0].Fix != repair.ID || attestationAttempt(t, running, repair.ID).Report != nil ||
		launchesOfToken(r.rt, fix.worker.token) != starts {
		t.Fatalf("the manual findings returned the work again while its repair ran: slot %+v, failures %+v, returns %d, repair starts %d (was %d)",
			slot, running.CIFailures, s.returns("work"), launchesOfToken(r.rt, fix.worker.token), starts)
	}

	h2 := r.repo.Commit(t, branch, map[string]string{"work.txt": "repaired work\n"}, "Repair the build and both findings")
	moveAttestationPull(r, s.provider, s.pull, h1, h2)
	repaired := s.produce(fix, h2)
	s.ci(h2, branch, "success")
	tester2 := s.take("test", claim.RoleTester, h2, 0, s.pull)
	reviewer2 := s.take("review", claim.RoleReviewer, h2, 0, s.pull)
	rechecked := readTypedPlan(t, client, r.key)
	for _, check := range []attestationTask{tester2, reviewer2} {
		s.requirePinned(rechecked, check.start.Run, h2, repaired.Run)
	}
	if len(taskAttempts(rechecked, "work")) != 2 || s.returns("work") != 1 {
		t.Fatalf("the repair's report returned the work again: %d attempts, %d returns", len(taskAttempts(rechecked, "work")), s.returns("work"))
	}
	s.closeRefused("with the failures at the first head and no result at the repaired head", true)
	s.manual(h2, "pass")
	s.requireBuildPasses(h2, "yes")
	for _, check := range []attestationTask{tester2, reviewer2} {
		s.requireStanding(s.pass(check, h2), h2, repaired.Run)
	}
	s.closeRefused("with passing checks before the delivery", false)
	s.deliver("work", branch, h2)
}

type returnsScenario struct {
	r        *tasksRig
	client   *dispatch.HTTPClient
	provider *pgx.Conn
	listener *idleRigListener
	base     string
	pull     int
	runs     int
}

func newReturnsScenario(t *testing.T) *returnsScenario {
	t.Helper()
	var listener *idleRigListener
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		listener = startIdleRigListener(t, r.cfg.NatsURLs[0], "returns-together", "ENVOY_WEBHOOKS=github",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+findingWebhookSecret, "ENVOY_REVIEWER_APP_ID=1")
		r.cfg.EnvoyURL = listener.url
		r.githubApp.mu.Lock()
		r.githubApp.exactMints = true
		r.githubApp.mu.Unlock()
		r.githubMu.Lock()
		r.answerCommitPulls = true
		r.githubMu.Unlock()
	})
	s := &returnsScenario{r: r, client: client, provider: attestationProvider(r), listener: listener, base: r.repo.Head(t, "main")}
	if _, err := s.provider.Exec(t.Context(), `insert into ci_lane_controls
		(generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, serving, backfill_completed_at)
		values (1, 'activate', 'event-fixture', 'event-fixture', now() - interval '1 hour', 0, 0, 'lane-control:1:event-fixture', '{}', true, now())`); err != nil {
		t.Fatalf("activate the scratch CI event record: %v", err)
	}
	if _, err := s.provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, array['build'], now())`, liveRepo, s.base); err != nil {
		t.Fatalf("record main's required build: %v", err)
	}
	verification := r.document("verification.md", returnsVerification)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	return s
}

func (s *returnsScenario) plan(form string) {
	r := s.r
	r.t.Helper()
	artifact := r.document("plan.md", strings.ReplaceAll(form, "@", "dispatch://"+r.key+"/artifact/plan-md#b-"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		r.t.Fatalf("register the plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
}

func (s *returnsScenario) branchOf(task attestationTask) string {
	s.r.t.Helper()
	match := briefBranch.FindStringSubmatch(task.message)
	if len(match) != 2 {
		s.r.t.Fatalf("the brief of %s names no branch: %q", task.start.Run, task.message)
	}
	return match[1]
}

func (s *returnsScenario) openPull(branch, head string) {
	s.r.t.Helper()
	_, s.pull = attestationPull(s.r, branch, head, s.base)
}

func (s *returnsScenario) take(id string, role claim.Role, head string, pulls ...int) attestationTask {
	t := s.r.t
	t.Helper()
	task := takeAttestationTask(s.r, s.client, id, role, head, pulls...)
	var started []runtime.SpawnSpec
	for _, call := range s.r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == task.saved.Claim && call.Spec.Generation == task.saved.ProcessGeneration {
			started = append(started, call.Spec)
		}
	}
	revision := task.placement.Revision
	if len(started) != 1 || started[0].Issue != s.r.key || started[0].Role != taskRuntimeRole(string(role)) ||
		task.saved.Attempt != task.start.Run || task.saved.Launch != task.start.Launch ||
		revision == "" || head != "" && revision != head || !strings.Contains(task.message, revision) {
		t.Fatalf("the runtime did not start task %s's attempt %s launch %d once at %s: starts %+v, saved launch %+v, placement %+v, brief %q",
			id, task.start.Run, task.start.Launch, head, started, task.saved, task.placement, task.message)
	}
	t.Logf("task %s: attempt %s launch %d at %s on claim %s process %d, started at %s", id, task.start.Run, task.start.Launch, revision,
		task.saved.Claim, task.saved.ProcessGeneration, started[0].ReviewHead)
	return task
}

func (s *returnsScenario) produce(task attestationTask, head string) report.Receipt {
	s.r.t.Helper()
	receipt := task.submit(s.r.t, s.client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: s.pull}})
	task.worker.endTurn()
	return receipt
}

func (s *returnsScenario) pass(task attestationTask, head string) report.Receipt {
	s.r.t.Helper()
	facts := report.Facts{Summary: "The work passes at its head.", Commit: head, Body: "{}"}
	if task.worker.role == claim.RoleReviewer {
		facts.Verdict = "pass"
	}
	receipt := task.submit(s.r.t, s.client, facts)
	task.worker.endTurn()
	return receipt
}

func (s *returnsScenario) settled(task attestationTask) {
	t := s.r.t
	t.Helper()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon to settle the launch of "+task.start.Run+" from its report", func() bool {
		launch, err := s.r.st.ReadTaskLaunch(t.Context(), task.saved.TaskLaunch, task.saved.TeamRun)
		if err != nil {
			t.Fatalf("read the daemon's launch %s/%d: %v", task.start.Run, task.start.Launch, err)
		}
		return launch.Settled
	})
}

func (s *returnsScenario) returns(task string) int {
	t := s.r.t
	t.Helper()
	key := typedPlanSlot(t, readTypedPlan(t, s.client, s.r.key), task).Key
	var n int
	if err := s.provider.QueryRow(t.Context(), `select count(*) from workflow_task_take_requests
		where issue_key = $1 and task_key = $2 and return_digest is not null`, s.r.key, key).Scan(&n); err != nil {
		t.Fatalf("count the daemon's returns of %s: %v", task, err)
	}
	return n
}

func (s *returnsScenario) awaitReturn(task, previous string) (dispatch.WorkflowSnapshot, dispatch.WorkflowAttempt) {
	t := s.r.t
	t.Helper()
	var view dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon to return "+task, func() bool {
		view = readTypedPlan(t, s.client, s.r.key)
		id := typedPlanSlot(t, view, task).Attempt
		return id != "" && id != previous
	})
	next := attestationAttempt(t, view, typedPlanSlot(t, view, task).Attempt)
	if next.Previous != previous {
		t.Fatalf("the new attempt of %s does not follow %s: %+v", task, previous, next)
	}
	return view, next
}

func (s *returnsScenario) requirePinned(view dispatch.WorkflowSnapshot, id, head string, attested ...string) dispatch.WorkflowAttempt {
	t := s.r.t
	t.Helper()
	a := attestationAttempt(t, view, id)
	var got []string
	for _, input := range a.Inputs {
		if input.Attests {
			got = append(got, input.Attempt)
		}
	}
	slices.Sort(got)
	var latest *dispatch.WorkflowLaunch
	for i := range a.Launches {
		if !a.Launches[i].Retired {
			latest = &a.Launches[i]
		}
	}
	if !slices.Equal(got, slices.Sorted(slices.Values(attested))) || latest == nil || latest.Placement == nil || latest.Placement.Revision != head {
		t.Fatalf("check %s is not pinned to attempts %v at %s: %+v", id, attested, head, a)
	}
	return a
}

func (s *returnsScenario) requireStanding(receipt report.Receipt, head string, attested ...string) {
	t := s.r.t
	t.Helper()
	var a dispatch.WorkflowAttempt
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the pass of "+receipt.Run+" to stand at "+head, func() bool {
		a = attestationAttempt(t, readTypedPlan(t, s.client, s.r.key), receipt.Run)
		return a.PassStands
	})
	view := readTypedPlan(t, s.client, s.r.key)
	s.requirePinned(view, receipt.Run, head, attested...)
	if a.Report == nil || a.Report.ID != receipt.ID || a.Report.Commit != head || !a.Current {
		t.Fatalf("the pass %s does not stand on %v at %s: %+v", receipt.ID, attested, head, a)
	}
}

func (s *returnsScenario) awaitCheck(check, head, state, reason, ci string) dispatch.WorkflowCheckSet {
	t := s.r.t
	t.Helper()
	var observed dispatch.WorkflowCheckSet
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, fmt.Sprintf("check %s at %s to report %s", check, head, state), func() bool {
		for _, set := range readTypedPlan(t, s.client, s.r.key).Checks {
			if set.Repository != liveRepo || set.Head != head || !set.Current || set.Serial == 0 {
				continue
			}
			if slices.ContainsFunc(set.Checks, func(c dispatch.WorkflowCheck) bool {
				return c.ID == check && c.State == state && (reason == "" || c.Reason == reason) && (ci == "" || c.CI == ci) && c.Cursor > 0
			}) {
				observed = set
				return true
			}
		}
		return false
	})
	return observed
}

func (s *returnsScenario) ci(head, branch, conclusion string) {
	s.r.t.Helper()
	s.runs++
	recordRetroCI(s.r.t, s.provider, s.r.key, head, branch, s.runs, conclusion)
	if conclusion == "success" {
		s.awaitCheck(returnsBuild, head, "yes", "", conclusion)
		return
	}
	s.awaitCheck(returnsBuild, head, "no", "fail", conclusion)
}

func (s *returnsScenario) manual(head, verdict string) dispatch.WorkflowCheckSet {
	s.r.t.Helper()
	recordAttestationCheck(s.r, head, verdict)
	if verdict == "pass" {
		return s.awaitCheck(attestationCheck, head, "yes", "", "")
	}
	return s.awaitCheck(attestationCheck, head, "no", "fail", "")
}

func (s *returnsScenario) requireBuildPasses(head, manual string) {
	t := s.r.t
	t.Helper()
	view := readTypedPlan(t, s.client, s.r.key)
	for _, set := range view.Checks {
		if set.Repository != liveRepo || set.Head != head || !set.Current {
			continue
		}
		build := slices.ContainsFunc(set.Checks, func(c dispatch.WorkflowCheck) bool {
			return c.ID == returnsBuild && c.State == "yes" && c.CI == "success"
		})
		proof := manual == "" || slices.ContainsFunc(set.Checks, func(c dispatch.WorkflowCheck) bool { return c.ID == attestationCheck && c.State == manual })
		if build && proof {
			t.Logf("at %s the build passes and %s is %q: %+v", head, attestationCheck, manual, set.Checks)
			return
		}
	}
	t.Fatalf("the build does not pass at %s beside %s %q: %+v", head, attestationCheck, manual, view.Checks)
}

func (s *returnsScenario) steady(ids ...string) dispatch.WorkflowSnapshot {
	t := s.r.t
	t.Helper()
	read := func() (dispatch.WorkflowSnapshot, string) {
		view := readTypedPlan(t, s.client, s.r.key)
		facts := make([]string, 0, len(ids))
		for _, id := range ids {
			facts = append(facts, attemptFacts(attestationAttempt(t, view, id)))
		}
		return view, strings.Join(facts, "; ")
	}
	for range 10 {
		view, facts := read()
		if !testwait.Holds(time.Second, 100*time.Millisecond, func() bool {
			_, now := read()
			return now != facts
		}) {
			return view
		}
	}
	t.Fatalf("attempts %v kept changing", ids)
	return dispatch.WorkflowSnapshot{}
}

func attemptFacts(a dispatch.WorkflowAttempt) string {
	report := ""
	if a.Report != nil {
		report = a.Report.ID
	}
	launches := make([]string, 0, len(a.Launches))
	for _, launch := range a.Launches {
		launches = append(launches, fmt.Sprintf("%d:%s:%t", launch.Number, launch.Session, launch.Retired))
	}
	return fmt.Sprintf("current=%t inputs=%v report=%s decision=%s passes=%t launches=%v", a.Current, a.Inputs, report, a.Decision, a.PassStands, launches)
}

func passesFor(view dispatch.WorkflowSnapshot, input string) []string {
	var passes []string
	for _, a := range view.Attempts {
		if a.PassStands && a.Report != nil && slices.Contains(a.Inputs, dispatch.WorkflowInput{Attempt: input, Attests: true}) {
			passes = append(passes, a.ID+"/"+a.Report.ID)
		}
	}
	return passes
}

type returnsCloseRead struct {
	State    string `json:"state"`
	Revision int64  `json:"revision"`
	Blockers []struct {
		Rule string   `json:"rule"`
		Keys []string `json:"keys"`
	} `json:"blockers"`
}

func (s *returnsScenario) closeRefused(stage string, missing bool) {
	t := s.r.t
	t.Helper()
	var refused *dispatch.Error
	var revision int64
	var read returnsCloseRead
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to answer the close "+stage, func() bool {
		s.r.person(http.MethodGet, "/api/v2/issues/"+s.r.key+"/close", nil, http.StatusOK, &read)
		revision = read.Revision
		_, err := s.client.RequestClose(t.Context(), s.r.key, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: revision})
		if !errors.As(err, &refused) || refused.Status != http.StatusConflict {
			t.Fatalf("the close %s at revision %d = %v, want Dispatch's refusal", stage, revision, err)
		}
		return refused.Code != dispatch.CloseRevisionStale
	})
	var after returnsCloseRead
	s.r.person(http.MethodGet, "/api/v2/issues/"+s.r.key+"/close", nil, http.StatusOK, &after)
	pullOpen, undelivered, checkBlocks := false, false, false
	for _, blocker := range read.Blockers {
		switch blocker.Rule {
		case "CLOSE_PULL_REQUEST_OPEN":
			pullOpen = true
		case "CLOSE_DELIVERY_MISSING":
			undelivered = true
		case "CLOSE_CHECK_FAILED", "CLOSE_CHECK_PENDING":
			checkBlocks = checkBlocks || slices.ContainsFunc(blocker.Keys, func(key string) bool { return strings.Contains(key, attestationCheck) })
		}
	}
	if read.State != "open" || after.State != "open" || !pullOpen || !undelivered || missing && !checkBlocks {
		t.Fatalf("the close %s at revision %d must leave the issue open for its open, undelivered pull request and, while its result is missing, for %s: refusal %v, state %+v",
			stage, revision, attestationCheck, refused, read)
	}
	t.Logf("Dispatch kept the issue open %s at revision %d: %s, blockers %+v", stage, revision, refused.Code, read.Blockers)
}

func (s *returnsScenario) deliver(task, branch, head string) {
	t := s.r.t
	t.Helper()
	served := typedPlanSlot(t, readTypedPlan(t, s.client, s.r.key), task).Key
	var merging dispatch.WorkflowTaskSlot
	s.awaitPlan("the merger of "+task+" after its checks pass", func(view dispatch.WorkflowSnapshot) bool {
		i := slices.IndexFunc(view.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
			return slot.Role == string(claim.RoleMerger) && slot.Serves != nil && *slot.Serves == served && !slot.Cancelled
		})
		if i >= 0 {
			merging = view.Tasks[i]
		}
		return i >= 0 && (merging.Attempt != "" || merging.LaunchReady)
	})
	merger := s.take(merging.ID, claim.RoleMerger, head, s.pull)
	merged := s.land(branch, head)
	if before, err := s.client.ReadCloseState(t.Context(), s.r.key); err == nil {
		t.Logf("after the protected merge %s and before any result at it, Dispatch holds %s %s: blockers %+v", merged, s.r.key, before.State, before.Blockers)
	}
	s.runs++
	recordRetroCI(t, s.provider, s.r.key, merged, "main", s.runs, "success")
	recordAttestationCheck(s.r, merged, "pass")
	receipt := merger.submit(t, s.client, report.Facts{Summary: "Merged the change.", Commit: head,
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: s.pull, MergeCommit: merged}})
	merger.worker.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to confirm the delivery of "+task+" by pull #"+fmt.Sprint(s.pull), func() bool {
		view := readTypedPlan(t, s.client, s.r.key)
		a, found := taskAttemptOf(view, typedPlanSlot(t, view, task).Attempt)
		return found && a.Delivered && slices.ContainsFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool {
			return p.Number == s.pull && p.State == "merged" && p.Protected && p.Merge == merged
		})
	})
	t.Logf("Dispatch confirmed the delivery of %s by pull #%d at %s as merge %s, reported by merger %s in %s", task, s.pull, head, merged, merger.start.Run, receipt.ID)
	var closing, checks any
	s.r.person(http.MethodGet, "/api/v2/issues/"+s.r.key+"/close", nil, http.StatusOK, &closing)
	s.r.person(http.MethodGet, "/api/v2/issues/"+s.r.key+"/checks", nil, http.StatusOK, &checks)
	t.Logf("after the delivery, the close %s and the checks %s", returnsJSON(closing), returnsJSON(checks))
	s.closeVerified(merged)
}

func (s *returnsScenario) land(branch, head string) string {
	r := s.r
	t := r.t
	t.Helper()
	pullPath := fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, s.pull)
	var pull map[string]any
	r.hub("merge", http.MethodGet, pullPath, nil, http.StatusOK, &pull)
	merged := mergeAttestationInput(r, "main", branch)
	r.hub("merge", http.MethodPatch, pullPath, map[string]string{"state": "closed"}, http.StatusOK, nil)
	r.githubMu.Lock()
	r.merged[s.pull] = merged
	r.githubMu.Unlock()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	pull["state"], pull["merged"], pull["merge_commit_sha"] = "closed", true, merged
	pull["merged_at"], pull["closed_at"], pull["updated_at"] = now, now, now
	pull["user"] = map[string]any{"login": "fixture-worker", "type": "User"}
	payload, err := json.Marshal(map[string]any{
		"action": "closed", "number": s.pull, "pull_request": pull,
		"repository": map[string]any{"id": attestationRepositoryID, "full_name": liveRepo,
			"name": "widgets", "default_branch": "main", "owner": map[string]string{"login": "acme"}},
		"installation": map[string]int{"id": 77}, "sender": map[string]string{"login": "fixture-worker", "type": "User"},
	})
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(findingWebhookSecret))
	mac.Write(payload)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.listener.url+"/webhook/github", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", "pull_request")
	request.Header.Set("X-GitHub-Delivery", "land-"+uuid.NewString())
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("the signed webhook of merged %s#%d = %d %s", liveRepo, s.pull, response.StatusCode, body)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to record the protected merge of pull #"+fmt.Sprint(s.pull)+" from the webhook", func() bool {
		for _, event := range scratchEventsOf(t, r.dispatch.base, r.key) {
			if event.Type != "pull_request.finalized" {
				continue
			}
			var final struct {
				Number    int    `json:"number"`
				Head      string `json:"head"`
				Merge     string `json:"merge"`
				Protected bool   `json:"protected"`
			}
			if err := json.Unmarshal(event.Payload, &final); err != nil {
				t.Fatal(err)
			}
			if final.Number == s.pull && final.Head == head && final.Merge == merged && final.Protected {
				t.Logf("Dispatch recorded the protected merge of pull #%d at %s as merge %s in event %d", s.pull, head, merged, event.ID)
				return true
			}
		}
		return false
	})
	return merged
}

func (s *returnsScenario) closeVerified(merged string) {
	t := s.r.t
	t.Helper()
	var state dispatch.CloseState
	var asked string
	var record dispatch.CloseRecord
	var refusal error
	if !testwait.Holds(8*time.Second, testwait.Poll, func() bool {
		var err error
		state, err = s.client.ReadCloseState(t.Context(), s.r.key)
		if err != nil {
			t.Fatalf("read the close of %s: %v", s.r.key, err)
		}
		if state.State != "open" || len(state.Blockers) != 0 {
			return state.State == "closed"
		}
		id := uuid.NewString()
		answer, err := s.client.RequestClose(t.Context(), s.r.key, dispatch.CloseRequest{RequestID: id, ExpectedRevision: state.Revision})
		var refused *dispatch.Error
		switch {
		case err == nil:
			asked, record = id, answer
		case errors.As(err, &refused) && refused.Status == http.StatusConflict:
			refusal = err
		default:
			t.Fatalf("request the close of %s at revision %d: %v", s.r.key, state.Revision, err)
		}
		return false
	}) {
		var closing, checks, atMerge any
		s.r.person(http.MethodGet, "/api/v2/issues/"+s.r.key+"/close", nil, http.StatusOK, &closing)
		s.r.person(http.MethodGet, "/api/v2/issues/"+s.r.key+"/checks", nil, http.StatusOK, &checks)
		s.r.person(http.MethodGet, "/api/v2/issues/"+s.r.key+"/checks?at="+merged, nil, http.StatusOK, &atMerge)
		t.Fatalf("Dispatch did not close %s after merge %s: close %s, last refusal %v; checks %s; checks at the merge %s; %s",
			s.r.key, merged, returnsJSON(closing), refusal, returnsJSON(checks), returnsJSON(atMerge), s.describe())
	}
	if state.Issue != s.r.key || state.Disposition != "verified" || state.Request == nil || state.Request.Issue != s.r.key ||
		state.Request.Outcome != "closed" || asked != "" && (record.Outcome != "closed" || state.Request.RequestID != asked) {
		t.Fatalf("Dispatch did not record %s closed and verified after merge %s: close %+v, request %+v, asked %q answered %+v",
			s.r.key, merged, state, state.Request, asked, record)
	}
	t.Logf("Dispatch closed %s as verified at revision %d after merge %s: request %+v (asked by the test: %t), verification %+v",
		s.r.key, state.Revision, merged, state.Request, asked != "", state.Verification)
}

func (s *returnsScenario) awaitPlan(what string, ready func(dispatch.WorkflowSnapshot) bool) {
	t := s.r.t
	t.Helper()
	if !testwait.Holds(8*time.Second, testwait.Poll, func() bool { return ready(readTypedPlan(t, s.client, s.r.key)) }) {
		t.Fatalf("Dispatch never showed %s: %s", what, s.describe())
	}
}

func (s *returnsScenario) describe() string {
	t := s.r.t
	view := readTypedPlan(t, s.client, s.r.key)
	var b strings.Builder
	for _, slot := range view.Tasks {
		serves := ""
		if slot.Serves != nil {
			serves = *slot.Serves
		}
		fmt.Fprintf(&b, "slot %s key=%s role=%s serves=%s ready=%t launch=%t attempt=%s state=%s cancelled=%t delivery=%s; ",
			slot.ID, slot.Key, slot.Role, serves, slot.Ready, slot.LaunchReady, slot.Attempt, slot.State, slot.Cancelled, returnsJSON(slot.DeliveryReady))
	}
	for _, a := range view.Attempts {
		if a.Current {
			commit := ""
			if a.Report != nil {
				commit = a.Report.Commit
			}
			fmt.Fprintf(&b, "attempt %s of %s commit=%s delivered=%t independent=%v notpassed=%v %s; ",
				a.ID, a.TaskKey, commit, a.Delivered, a.Independent, a.ChecksNotPassed, attemptFacts(a))
		}
	}
	state, err := s.client.ReadCloseState(t.Context(), s.r.key)
	fmt.Fprintf(&b, "close %+v (%v); pulls %+v", state, err, view.PullRequests)
	var carried []string
	if err := s.provider.QueryRow(t.Context(), `select coalesce(array_agg(receipt_id::text || '@' || head_sha || '/' || coalesce(base_sha, '')), '{}')
		from workflow_task_carried_heads where issue_key = $1`, s.r.key).Scan(&carried); err != nil {
		fmt.Fprintf(&b, "; carried heads unread: %v", err)
	}
	fmt.Fprintf(&b, "; carried %q; Dispatch log:", carried)
	var lines []string
	for _, line := range strings.Split(s.r.dispatch.output.String(), "\n") {
		if strings.Contains(line, "bind the durable") || strings.Contains(line, "outbox: publish event") {
			continue
		}
		for _, word := range []string{"joined", "gate", "carr", "permission", "WARN", "ERROR"} {
			if strings.Contains(line, word) {
				lines = append(lines, line[:min(len(line), 600)])
				break
			}
		}
	}
	for _, line := range lines[max(0, len(lines)-40):] {
		b.WriteString("\n" + line)
	}
	return b.String()
}

func returnsJSON(v any) string {
	out, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return string(out[:min(len(out), 6000)])
}

func (r *tasksRig) answersCommitPulls() bool {
	r.githubMu.Lock()
	defer r.githubMu.Unlock()
	return r.answerCommitPulls
}

func (r *tasksRig) commitPullsAnswer(w http.ResponseWriter, req *http.Request, sha string) {
	listing, err := http.NewRequestWithContext(req.Context(), http.MethodGet, "/repos/"+liveRepo+"/pulls?state=all", nil)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	listed := httptest.NewRecorder()
	r.pullAnswers(listed, listing)
	var pulls []map[string]any
	if listed.Code != http.StatusOK || json.Unmarshal(listed.Body.Bytes(), &pulls) != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	contains := func(ancestor, commit string) bool {
		_, err := r.git.Try(r.repo.Dir(), "git", "merge-base", "--is-ancestor", "--end-of-options", ancestor, commit)
		return commit != "" && err == nil
	}
	held := []map[string]any{}
	for _, pull := range pulls {
		head, _ := pull["head"].(map[string]any)
		base, _ := pull["base"].(map[string]any)
		tip, _ := head["sha"].(string)
		from, _ := base["sha"].(string)
		if merge, _ := pull["merge_commit_sha"].(string); merge == sha || contains(sha, tip) && !contains(sha, from) {
			held = append(held, pull)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(held)
}
