package daemon

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestCustomPlanRoundsCountConfirmedCheckersAndReturnEachInputOnce runs explicit task plans on real
// Dispatch and the daemon with its controlled runtime, one rig for each case. In the first, the plan
// gains no acceptance task; test T attests A, B and their join J, and review R attests A and J. R is
// confirmed and has not reported when T fails A, so the failure round counts R. Check X of the
// unrelated work Y is confirmed before the failure and stays open beside it as a baseline. Checker U
// of A became ready before the failure, and the daemon asked Dispatch to confirm it before the failure
// was recorded; Dispatch answers after the failure and refuses U, the round keeps exactly T and R,
// and the unrelated check V starts. After the daemon restarts, R reports, and A alone returns once
// with both findings while X and V still run. In the second, one agent key holds unrelated work H
// while E reports; neither the test nor
// the review of E on that key starts until H ends, the two run one after the other at E's revision,
// the last one fails, and E returns once. In the third, the build fails at the head of A while test
// T4 of A, B and their join J4 and review R4 of A and J4 are confirmed, and A's CI fix starts. T4's
// failure of A goes to that fix as a finding and starts no second return of A; the fix reports its
// new revision while R4 still owes its report, and the round stays open until R4 reports. J4 then
// joins again, and the next T4 and R4 run at the corrected joined revision.
func TestCustomPlanRoundsCountConfirmedCheckersAndReturnEachInputOnce(t *testing.T) {
	t.Run("the confirmed checker counts and the late checker is refused", func(t *testing.T) {
		t.Parallel()
		customRoundConfirmedChecker(t)
	})
	t.Run("one agent key runs one task at a time", func(t *testing.T) {
		t.Parallel()
		customRoundOneKey(t)
	})
	t.Run("the CI fix takes the tester's finding and the next checks read the corrected join", func(t *testing.T) {
		t.Parallel()
		customRoundCIRepair(t)
	})
}

func customLinks(key string, ids ...string) string {
	for i, id := range ids {
		ids[i] = "dispatch://" + key + "/artifact/plan-md#b-" + id
	}
	return strings.Join(ids, " ")
}

func customRoundConfirmedChecker(t *testing.T) {
	binds, proofOrigin := newHeldTaskBinds(t, "u")
	r, client := newConfiguredAttestationRig(t, binds.attach, proofOrigin)
	base := r.repo.Head(t, "main")
	branch := claim.IssueBranch(r.key)
	branchA, branchB, joinedBranch, branchW, branchY := branch+".a", branch+".b", branch+".join", branch+".w", branch+".y"
	headA := r.repo.Commit(t, branchA, map[string]string{"a.txt": "broken input A\n"}, "Implement A")
	headB := r.repo.Commit(t, branchB, map[string]string{"b.txt": "working input B\n"}, "Implement B")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+joinedBranch, headA)
	joined := mergeAttestationInput(r, joinedBranch, branchB)
	provider, pull := attestationPull(r, joinedBranch, joined, base)
	headW := r.repo.Commit(t, branchW, map[string]string{"w.txt": "unrelated W\n"}, "Implement W")
	headY := r.repo.Commit(t, branchY, map[string]string{"y.txt": "unrelated Y\n"}, "Implement Y")
	approveAttestationCheck(r)
	links := func(ids ...string) string { return customLinks(r.key, ids...) }
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false" workspace="worktree"}
Implement input A.
:::

:::plan_task{#b role="implementer" merges="false" workspace="worktree"}
Implement input B.
:::

:::plan_task{#j role="joiner" needs=%[1]q merges="false" workspace="worktree"}
Join A and B.
:::

:::plan_task{#t role="tester" needs=%[2]q attests=%[2]q}
Test A and B in their join. If the test fails, name only the failed input.
:::

:::plan_task{#r role="reviewer" needs=%[3]q attests=%[3]q}
Review A in the join.
:::

:::plan_task{#w role="implementer" merges="false" workspace="worktree"}
Implement the unrelated change W.
:::

:::plan_task{#u role="reviewer" needs=%[4]q attests=%[5]q}
Review A alone once W is in.
:::

:::plan_task{#v role="reviewer" needs=%[6]q attests=%[6]q}
Review W.
:::

:::plan_task{#y role="implementer" merges="false" workspace="worktree"}
Implement the unrelated change Y.
:::

:::plan_task{#x role="reviewer" needs=%[7]q attests=%[7]q}
Check Y on its own while the round of A runs.
:::
`, links("a", "b"), links("a", "b", "j"), links("a", "j"), links("a", "w"), links("a"), links("w"), links("y")))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the explicit plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	view := func() dispatch.WorkflowSnapshot { return readTypedPlan(t, client, r.key) }
	noAcceptance := func(stage string) {
		t.Helper()
		snapshot := view()
		if snapshot.Plan == nil || snapshot.Plan.Source == "default" {
			t.Fatalf("%s: the issue runs plan %+v, want the explicit plan", stage, snapshot.Plan)
		}
		for _, task := range snapshot.Plan.Tasks {
			if task.Role == "acceptance" || task.Type == "acceptance" {
				t.Fatalf("%s: a custom plan gained an acceptance task: %+v", stage, task)
			}
		}
		for _, slot := range snapshot.Tasks {
			if (slot.Role == "acceptance" || strings.Contains(slot.Key, "acceptance")) && (!slot.Cancelled || slot.Attempt != "" || slot.Ready || slot.LaunchReady) {
				t.Fatalf("%s: a custom plan gained an acceptance task: %+v", stage, slot)
			}
		}
		if attempts := taskAttempts(snapshot, "acceptance"); len(attempts) != 0 {
			t.Fatalf("%s: a custom plan started acceptance: %+v", stage, attempts)
		}
	}
	noAcceptance("after approval")

	a := takeAttestationTask(r, client, "a", claim.RoleImplementer, base, 0)
	b := takeAttestationTask(r, client, "b", claim.RoleImplementer, base, 0)
	w := takeAttestationTask(r, client, "w", claim.RoleImplementer, base, 0)
	y := takeAttestationTask(r, client, "y", claim.RoleImplementer, base, 0)
	resultA := a.submit(t, client, report.Facts{Summary: "Implemented A.", Commit: headA, Body: "{}"})
	a.worker.endTurn()
	resultB := b.submit(t, client, report.Facts{Summary: "Implemented B.", Commit: headB, Body: "{}"})
	b.worker.endTurn()
	resultY := y.submit(t, client, report.Facts{Summary: "Implemented Y.", Commit: headY, Body: "{}"})
	y.worker.endTurn()
	j := takeAttestationTask(r, client, "j", "joiner", base, 0)
	resultJ := j.submit(t, client, report.Facts{Summary: "Joined A and B.", Commit: joined, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull}})
	j.worker.endTurn()
	tester := takeAttestationTask(r, client, "t", claim.RoleTester, joined, 0, pull)
	reviewer := takeAttestationTask(r, client, "r", claim.RoleReviewer, joined, 0, pull)
	together := view()
	requireAttestationInputs(t, together, tester.start.Run, []dispatch.WorkflowInput{
		{Attempt: resultA.Run, Attests: true}, {Attempt: resultB.Run, Attests: true}, {Attempt: resultJ.Run, Attests: true}})
	requireAttestationInputs(t, together, reviewer.start.Run, []dispatch.WorkflowInput{
		{Attempt: resultA.Run, Attests: true}, {Attempt: resultJ.Run, Attests: true}})
	confirmedR := attestationAttempt(t, together, reviewer.start.Run)
	if confirmedR.Report != nil || !slices.ContainsFunc(confirmedR.Launches, func(l dispatch.WorkflowLaunch) bool {
		return l.Number == reviewer.start.Launch && l.Session == reviewer.saved.Session && !l.Retired
	}) {
		t.Fatalf("R is not a confirmed checker that has not reported: %+v", confirmedR)
	}
	recordAttestationCheck(r, joined, "fail")
	awaitAttestationCheck(r, client, joined, "no", "fail")
	baseline := takeAttestationTask(r, client, "x", claim.RoleReviewer, headY, 0)
	requireAttestationInputs(t, view(), baseline.start.Run, []dispatch.WorkflowInput{{Attempt: resultY.Run, Attests: true}})

	resultW := w.submit(t, client, report.Facts{Summary: "Implemented W.", Commit: headW, Body: "{}"})
	w.worker.endTurn()
	testwait.WithinPolling(t, 8*time.Second, testwait.Poll, "the daemon to ask Dispatch to confirm U's launch", func() bool {
		r.attach(claim.RoleReviewer)
		return binds.waiting("u") > 0
	})
	unconfirmedU := func(stage string) dispatch.WorkflowAttempt {
		t.Helper()
		attempts := taskAttempts(view(), "u")
		if len(attempts) != 1 || slices.ContainsFunc(attempts[0].Launches, func(l dispatch.WorkflowLaunch) bool { return l.Session != "" }) {
			t.Fatalf("%s: U has attempts %+v, want one taken attempt whose launch Dispatch has not confirmed", stage, attempts)
		}
		return attempts[0]
	}
	takenU := unconfirmedU("before the failure")
	requireAttestationInputs(t, view(), takenU.ID, []dispatch.WorkflowInput{{Attempt: resultA.Run, Attests: true}, {Attempt: resultW.Run}})

	failure := tester.submit(t, client, report.Facts{Summary: "A fails in the join; B passes. Repair only A.", Commit: joined,
		Verdict: "fail", FailedTasks: []string{"a"}, Body: "{}"})
	tester.worker.endTurn()
	membersAre := func(stage string) {
		t.Helper()
		snapshot := view()
		if len(snapshot.FailureRounds) != 1 {
			t.Fatalf("%s: Dispatch holds the failure rounds %+v, want the one round of T's failure", stage, snapshot.FailureRounds)
		}
		round := snapshot.FailureRounds[0]
		if slices.Contains(round.Members, takenU.ID) {
			t.Fatalf("%s: the round holds U %s, whose launch Dispatch has not confirmed: members %v", stage, takenU.ID, round.Members)
		}
		if slices.Contains(round.Members, baseline.start.Run) {
			t.Fatalf("%s: the round holds the baseline X %s, which checks only Y and shares no input attempt with A: members %v",
				stage, baseline.start.Run, round.Members)
		}
		if !slices.Contains(round.Members, reviewer.start.Run) {
			t.Fatalf("%s: the round lost R %s, which Dispatch confirmed before T failed A: members %v", stage, reviewer.start.Run, round.Members)
		}
		members := slices.Clone(round.Members)
		want := []string{tester.start.Run, reviewer.start.Run}
		slices.Sort(members)
		slices.Sort(want)
		if !slices.Equal(members, want) || !slices.Equal(round.Failed, []string{resultA.Run}) {
			t.Fatalf("%s: the round has members %v and fails %v; want exactly T %s and R %s, failing A %s (U is %s)",
				stage, round.Members, round.Failed, tester.start.Run, reviewer.start.Run, resultA.Run, takenU.ID)
		}
		if held := attestationAttempt(t, snapshot, reviewer.start.Run); held.Report != nil {
			t.Fatalf("%s: R reported before it connected: %+v", stage, held.Report)
		}
	}
	membersAre("after T failed A, with R confirmed and not reported")
	if binds.waiting("u") == 0 || len(binds.answered("u")) != 0 {
		t.Fatalf("U's confirmation was answered before the failure was recorded: %d waiting, answers %v", binds.waiting("u"), binds.answered("u"))
	}
	binds.release("u")
	var answers []int
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to answer U's held confirmation", func() bool {
		answers = binds.answered("u")
		return len(answers) != 0 && binds.waiting("u") == 0
	})
	if slices.ContainsFunc(answers, func(status int) bool { return status != http.StatusConflict }) {
		t.Fatalf("U's confirmation, asked before the failure and answered after it, got %v %q; want Dispatch to refuse each with %d",
			answers, binds.bodies(), http.StatusConflict)
	}
	checkW := takeAttestationTask(r, client, "v", claim.RoleReviewer, headW, 0)
	requireAttestationInputs(t, view(), checkW.start.Run, []dispatch.WorkflowInput{{Attempt: resultW.Run, Attests: true}})
	unconfirmedU("after Dispatch answered its confirmation and the unrelated check started")
	membersAre("after the unrelated check started")
	if moved := testwait.Holds(time.Second, 100*time.Millisecond, func() bool {
		return typedPlanSlot(t, view(), "a").Attempt != resultA.Run
	}); moved {
		t.Fatalf("A returned while the confirmed R still owed its report: %+v", taskAttempts(view(), "a"))
	}

	r.restartAttestation()
	unconfirmedU("after the daemon restarted")
	membersAre("after the daemon restarted")
	reviewFailure := reviewer.submit(t, client, report.Facts{Summary: "A misses the case the join needs.", Commit: joined,
		Verdict: "fail", FailedTasks: []string{"a"}, Body: "{}"})
	reviewer.worker.endTurn()
	if !testwait.Holds(15*time.Second, 100*time.Millisecond, func() bool {
		return typedPlanSlot(t, view(), "a").Attempt != resultA.Run
	}) {
		snapshot := view()
		t.Fatalf("A did not return after R's report: U %+v, rounds %+v, U's confirmations answered %v %q",
			taskAttempts(snapshot, "u"), snapshot.FailureRounds, binds.answered("u"), binds.bodies())
	}
	fix := takeAttestationTask(r, client, "a", claim.RoleImplementer, base, 0)
	returned := view()
	again := attestationAttempt(t, returned, fix.start.Run)
	findings := slices.Clone(again.Findings)
	want := []string{failure.ID, reviewFailure.ID}
	slices.Sort(findings)
	slices.Sort(want)
	if again.Previous != resultA.Run || !slices.Equal(findings, want) {
		t.Fatalf("A's return %+v does not carry the available findings %v of T and R", again, want)
	}
	if len(taskAttempts(returned, "a")) != 2 {
		t.Fatalf("A returned %d times, want once: %+v", len(taskAttempts(returned, "a"))-1, taskAttempts(returned, "a"))
	}
	requireAttestationResult(t, returned, "b", resultB)
	if len(taskAttempts(returned, "b")) != 1 {
		t.Fatalf("B returned although T failed only A: %+v", taskAttempts(returned, "b"))
	}
	var reports, members []string
	if err := provider.QueryRow(t.Context(), `select reports::text[], members::text[] from workflow_task_failure_rounds
		where issue_key = $1 and finished_at is not null and $2::uuid = any(reports)`, r.key, failure.ID).Scan(&reports, &members); err != nil ||
		!slices.Contains(reports, reviewFailure.ID) || slices.Contains(members, takenU.ID) || slices.Contains(members, checkW.start.Run) ||
		slices.Contains(members, baseline.start.Run) {
		t.Fatalf("the finished round holds reports %v and members %v (%v); want R's report %s counted and neither U %s, the unrelated check %s nor the baseline %s",
			reports, members, err, reviewFailure.ID, takenU.ID, checkW.start.Run, baseline.start.Run)
	}
	for _, unrelated := range []attestationTask{checkW, baseline} {
		if open := attestationAttempt(t, returned, unrelated.start.Run); open.Report != nil || !open.Current {
			t.Fatalf("the unrelated check %s did not stay open as the baseline: %+v", unrelated.start.Run, open)
		}
	}
	noAcceptance("after the return")
	if answers := binds.answered("u"); slices.ContainsFunc(answers, func(status int) bool { return status != http.StatusConflict }) {
		t.Fatalf("Dispatch confirmed a launch of U after T's failure: answers %v %q", answers, binds.bodies())
	}
}

func customRoundOneKey(t *testing.T) {
	r, client := newAttestationRig(t)
	base := r.repo.Head(t, "main")
	approveAttestationCheck(r)
	headE := r.repo.Commit(t, claim.IssueBranch(r.key)+".e", map[string]string{"e.txt": "input E\n"}, "Implement E")
	links := func(ids ...string) string { return customLinks(r.key, ids...) }
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#h role="reviewer" agent="k" merges="false"}
Review the unrelated setup.
:::

:::plan_task{#e role="implementer" merges="false" workspace="worktree"}
Implement E.
:::

:::plan_task{#c1 role="tester" agent="k" needs=%[1]q attests=%[1]q}
Test E.
:::

:::plan_task{#c2 role="reviewer" agent="k" needs=%[1]q attests=%[1]q}
Review E.
:::
`, links("e")))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the explicit plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	view := func() dispatch.WorkflowSnapshot { return readTypedPlan(t, client, r.key) }
	selected := view().Plan
	if selected == nil {
		t.Fatal("Dispatch selected no plan after the explicit plan was approved")
	}
	var test, review dispatch.WorkflowTask
	for _, task := range selected.Tasks {
		switch task.ID {
		case "c1":
			test = task
		case "c2":
			review = task
		}
	}
	if test.Agent != "k" || review.Agent != "k" || test.Role != "tester" && test.Type != "testing" ||
		report.IsReviewTaskRole(test.Role, test.Type) || !report.IsReviewTaskRole(review.Role, review.Type) {
		t.Fatalf("the plan gives key k the checks %+v and %+v, want a test task and a review task of E", test, review)
	}
	confirmed := func(snapshot dispatch.WorkflowSnapshot, id string) bool {
		return slices.ContainsFunc(taskAttempts(snapshot, id), func(a dispatch.WorkflowAttempt) bool {
			return slices.ContainsFunc(a.Launches, func(l dispatch.WorkflowLaunch) bool { return l.Session != "" })
		})
	}
	holder := takeAttestationTask(r, client, "h", claim.RoleReviewer, "", 0)
	e := takeAttestationTask(r, client, "e", claim.RoleImplementer, base, 0)
	launchedBeforeE, _ := r.podLaunches()
	resultE := e.submit(t, client, report.Facts{Summary: "Implemented E.", Commit: headE, Body: "{}"})
	e.worker.endTurn()
	roles := map[string]claim.Role{"c1": claim.RoleTester, "c2": claim.RoleReviewer}
	key := holder.worker.token
	var turnOfH time.Time
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the daemon to record H's open turn on key k", func() bool {
		held, found, err := r.st.ReadClaim(t.Context(), key)
		if err != nil || !found {
			t.Fatalf("read key k's claim %s: found %v, %v", key, found, err)
		}
		var open bool
		turnOfH, open = held.OpenTurn()
		return open
	})
	attach := func() bool {
		if held := r.claims[key]; lastLaunch(t, r.rt, key).BootToken != held.bootToken && !r.ended[key] {
			r.ended[key] = true
			held.closeConn()
		}
		r.attach(claim.RoleTester, claim.RoleReviewer)
		held := r.claims[key]
		var queued []shimwire.Prompt
		for len(held.prompts) > 0 {
			p := <-held.prompts
			if at := strings.Index(p.Message, "\nWork on task "); at >= 0 && !strings.HasPrefix(p.Message, "Work on task ") {
				p.Message = p.Message[at+1:]
			}
			queued = append(queued, p)
		}
		for _, p := range queued {
			held.prompts <- p
		}
		return slices.ContainsFunc(queued, func(p shimwire.Prompt) bool { return strings.HasPrefix(p.Message, "Work on task ") })
	}
	startsOfE := func(snapshot dispatch.WorkflowSnapshot, onlyBeside bool) string {
		var seen []string
		launches, _ := r.podLaunches()
		for _, l := range launches[len(launchedBeforeE):] {
			if !onlyBeside || l.claim != key {
				seen = append(seen, fmt.Sprintf("the pod launch %s %s", l.method, l.claim))
			}
		}
		for _, slot := range snapshot.Tasks {
			if slot.ID != "c1" && slot.ID != "c2" || slot.Attempt == "" {
				continue
			}
			saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, slot.Attempt)
			if err != nil {
				t.Fatalf("read the daemon's launch of %s: %v", slot.ID, err)
			}
			if found && saved.Claim != key {
				seen = append(seen, fmt.Sprintf("launch %d of %s on claim %s", saved.Launch, slot.ID, saved.Claim))
			}
			if !onlyBeside && confirmed(snapshot, slot.ID) {
				seen = append(seen, "a confirmed launch of "+slot.ID)
			}
		}
		return strings.Join(seen, "; ")
	}
	failWhileHHolds := func(started string) {
		t.Fatalf("a check of E started on key k while H still held it: %s; c1 %+v, c2 %+v", started, taskAttempts(view(), "c1"), taskAttempts(view(), "c2"))
	}
	var started string
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "Dispatch to open both checks of E", func() bool {
		attach()
		snapshot := view()
		started = startsOfE(snapshot, false)
		return started != "" || len(taskAttempts(snapshot, "c1")) != 0 && len(taskAttempts(snapshot, "c2")) != 0
	})
	if started == "" {
		testwait.Holds(1500*time.Millisecond, 100*time.Millisecond, func() bool {
			attach()
			started = startsOfE(view(), false)
			return started != ""
		})
	}
	if started != "" {
		failWhileHHolds(started)
	}
	holder.submit(t, client, report.Facts{Summary: "The setup is sound.", Verdict: "pass", Body: "{}"})
	holder.worker.endTurn()
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the daemon to record the end of H's turn on key k", func() bool {
		attach()
		started = startsOfE(view(), true)
		held, _, err := r.st.ReadClaim(t.Context(), key)
		if err != nil {
			t.Fatalf("read key k's claim %s: %v", key, err)
		}
		turn, open := held.OpenTurn()
		holds := open && turn.Equal(turnOfH)
		if started != "" && holds {
			failWhileHHolds(started)
		}
		return !holds
	})
	var first, second string
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "one check of E to start after H ended", func() bool {
		prompted := attach()
		snapshot := view()
		if beside := startsOfE(snapshot, true); beside != "" {
			t.Fatalf("a check of E started beside key k's claim %s after H ended: %s", key, beside)
		}
		switch {
		case confirmed(snapshot, "c1"):
			first, second = "c1", "c2"
		case confirmed(snapshot, "c2"):
			first, second = "c2", "c1"
		}
		return first != "" && prompted
	})
	one := takeAttestationTask(r, client, first, roles[first], headE, 0)
	if started := testwait.Holds(1500*time.Millisecond, 100*time.Millisecond, func() bool {
		attach()
		return confirmed(view(), second)
	}); started {
		t.Fatalf("check %s started on key k while %s still held it: %+v", second, first, taskAttempts(view(), second))
	}
	if roles[first] == claim.RoleTester {
		recordAttestationCheck(r, headE, "pass")
		awaitAttestationCheck(r, client, headE, "yes", "")
	}
	passed := one.submit(t, client, report.Facts{Summary: "E passes the first check.", Commit: headE, Verdict: "pass", Body: "{}"})
	one.worker.endTurn()
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the other check of E to start after the first ended", func() bool {
		prompted := attach()
		return confirmed(view(), second) && prompted
	})
	other := takeAttestationTask(r, client, second, roles[second], headE, 0)
	if roles[second] == claim.RoleTester {
		recordAttestationCheck(r, headE, "fail")
		awaitAttestationCheck(r, client, headE, "no", "fail")
	}
	failed := other.submit(t, client, report.Facts{Summary: "E fails the second check.", Commit: headE, Verdict: "fail", Body: "{}"})
	other.worker.endTurn()
	if one.saved.Claim != holder.saved.Claim || other.saved.Claim != holder.saved.Claim {
		t.Fatalf("the checks ran on claims %s and %s, want key k's claim %s that H held", one.saved.Claim, other.saved.Claim, holder.saved.Claim)
	}
	fix := takeAttestationTask(r, client, "e", claim.RoleImplementer, base, 0)
	returned := view()
	for _, check := range []attestationTask{one, other} {
		requireAttestationInputs(t, returned, check.start.Run, []dispatch.WorkflowInput{{Attempt: resultE.Run, Attests: true}})
	}
	if got := attestationAttempt(t, returned, one.start.Run).Report; got == nil || got.ID != passed.ID || got.Commit != headE {
		t.Fatalf("the first check's report %+v does not read E's revision %s", got, headE)
	}
	if got := attestationAttempt(t, returned, other.start.Run).Report; got == nil || got.ID != failed.ID || got.Commit != headE {
		t.Fatalf("the second check's report %+v does not read E's revision %s", got, headE)
	}
	if again := attestationAttempt(t, returned, fix.start.Run); again.Previous != resultE.Run || !slices.Equal(again.Findings, []string{failed.ID}) {
		t.Fatalf("E's return %+v does not carry the second check's finding %s", again, failed.ID)
	}
	if len(taskAttempts(returned, "e")) != 2 {
		t.Fatalf("E returned %d times, want once: %+v", len(taskAttempts(returned, "e"))-1, taskAttempts(returned, "e"))
	}
}

func customRoundCIRepair(t *testing.T) {
	const build = "repair-build"
	r, client := newAttestationRig(t)
	provider := attestationProvider(r)
	if _, err := provider.Exec(t.Context(), `insert into ci_lane_controls
		(generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, serving, backfill_completed_at)
		values (1, 'activate', 'event-fixture', 'event-fixture', now() - interval '1 hour', 0, 0, 'lane-control:1:event-fixture', '{}', true, now())`); err != nil {
		t.Fatalf("activate the scratch CI event record: %v", err)
	}
	base := r.repo.Head(t, "main")
	branch := claim.IssueBranch(r.key)
	branchA, branchB, joinedBranch := branch+".a", branch+".b", branch+".join"
	headA := r.repo.Commit(t, branchA, map[string]string{"a.txt": "input A that breaks the build\n"}, "Implement A")
	headB := r.repo.Commit(t, branchB, map[string]string{"b.txt": "input B\n"}, "Implement B")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+joinedBranch, headA)
	joined := mergeAttestationInput(r, joinedBranch, branchB)
	_, pullA := attestationPull(r, branchA, headA, base)
	_, pullJ := attestationPull(r, joinedBranch, joined, base)
	if _, err := provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, array['build'], now())`, liveRepo, base); err != nil {
		t.Fatalf("record main's required build: %v", err)
	}
	verification := r.document("verification.md", fmt.Sprintf(`:::check{#%s when="before_merge" surface="cli" run="check the joined inputs" negative_control="Break input A and require a failure."}
The joined inputs pass their test.
:::

:::check{#%s when="before_merge" surface="cli" negative_control="A broken build fails." ci_check="build"}
Each input builds.
:::
`, attestationCheck, build))
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	links := func(ids ...string) string { return customLinks(r.key, ids...) }
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a4 role="implementer" merges="false" workspace="worktree"}
Implement input A.
:::

:::plan_task{#b4 role="implementer" merges="false" workspace="worktree"}
Implement input B.
:::

:::plan_task{#j4 role="joiner" needs=%[1]q merges="false" workspace="worktree"}
Join A and B.
:::

:::plan_task{#t4 role="tester" needs=%[2]q attests=%[2]q}
Test A and B in their join. If the test fails, name only the failed input.
:::

:::plan_task{#r4 role="reviewer" needs=%[3]q attests=%[3]q}
Review A in the join.
:::
`, links("a4", "b4"), links("a4", "b4", "j4"), links("a4", "j4")))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the explicit plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	view := func() dispatch.WorkflowSnapshot { return readTypedPlan(t, client, r.key) }
	if selected := view().Plan; selected == nil || selected.Source == "default" || slices.ContainsFunc(selected.Tasks, func(task dispatch.WorkflowTask) bool {
		return task.Role == "acceptance" || task.Type == "acceptance"
	}) {
		t.Fatalf("the issue runs plan %+v, want the explicit graph with no acceptance task", selected)
	}

	a := takeAttestationTask(r, client, "a4", claim.RoleImplementer, base, 0)
	b := takeAttestationTask(r, client, "b4", claim.RoleImplementer, base, 0)
	resultA := a.submit(t, client, report.Facts{Summary: "Implemented A.", Commit: headA, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pullA}})
	a.worker.endTurn()
	resultB := b.submit(t, client, report.Facts{Summary: "Implemented B.", Commit: headB, Body: "{}"})
	b.worker.endTurn()
	j := takeAttestationTask(r, client, "j4", "joiner", base, 0)
	resultJ := j.submit(t, client, report.Facts{Summary: "Joined A and B.", Commit: joined, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pullJ}})
	j.worker.endTurn()
	tester := takeAttestationTask(r, client, "t4", claim.RoleTester, joined, 0, pullJ)
	reviewer := takeAttestationTask(r, client, "r4", claim.RoleReviewer, joined, 0, pullJ)
	together := view()
	requireAttestationInputs(t, together, tester.start.Run, []dispatch.WorkflowInput{
		{Attempt: resultA.Run, Attests: true}, {Attempt: resultB.Run, Attests: true}, {Attempt: resultJ.Run, Attests: true}})
	requireAttestationInputs(t, together, reviewer.start.Run, []dispatch.WorkflowInput{
		{Attempt: resultA.Run, Attests: true}, {Attempt: resultJ.Run, Attests: true}})

	recordRetroCI(t, provider, r.key, headA, branchA, 1, "failure")
	var repairing dispatch.WorkflowSnapshot
	var ciFix dispatch.WorkflowCIFailure
	if !testwait.Holds(20*time.Second, 100*time.Millisecond, func() bool {
		repairing = view()
		for _, failure := range repairing.CIFailures {
			if failure.Source == resultA.Run && failure.Fix != "" {
				ciFix = failure
				return true
			}
		}
		return false
	}) {
		t.Fatalf("the failed build at A's head %s started no fix of A while T4 and R4 ran: CI failures %+v, rounds %+v, checks %+v",
			headA, repairing.CIFailures, repairing.FailureRounds, repairing.Checks)
	}
	if len(repairing.CIFailures) != 1 || ciFix.Check != build || ciFix.Head != headA || len(repairing.FailureRounds) != 1 ||
		!slices.Contains(repairing.FailureRounds[0].Members, tester.start.Run) || !slices.Contains(repairing.FailureRounds[0].Members, reviewer.start.Run) ||
		!slices.Equal(repairing.FailureRounds[0].Failed, []string{resultA.Run}) ||
		attestationAttempt(t, repairing, tester.start.Run).Report != nil || attestationAttempt(t, repairing, reviewer.start.Run).Report != nil {
		t.Fatalf("the build failure %+v did not start A's one fix in a round of the confirmed T4 %s and R4 %s: rounds %+v",
			repairing.CIFailures, tester.start.Run, reviewer.start.Run, repairing.FailureRounds)
	}
	fix := takeAttestationTask(r, client, "a4", claim.RoleImplementer, "", 0, pullA)
	if held := attestationAttempt(t, view(), fix.start.Run); fix.start.Run != ciFix.Fix || held.Previous != resultA.Run || held.FixCheck != build {
		t.Fatalf("A's fix started as %+v, want the granted fix %s of %s for check %s", held, ciFix.Fix, resultA.Run, build)
	}
	oneRepair := func(stage string, rounds int) dispatch.WorkflowSnapshot {
		t.Helper()
		snapshot := view()
		var ids []string
		for _, attempt := range taskAttempts(snapshot, "a4") {
			ids = append(ids, attempt.ID)
		}
		if len(ids) != 2 || !slices.Contains(ids, resultA.Run) || !slices.Contains(ids, fix.start.Run) ||
			typedPlanSlot(t, snapshot, "a4").Attempt != fix.start.Run || len(snapshot.FailureRounds) != rounds {
			t.Fatalf("%s: A has attempts %v and selects %s, with rounds %+v; want only %s and its CI fix %s, with %d open rounds",
				stage, ids, typedPlanSlot(t, snapshot, "a4").Attempt, snapshot.FailureRounds, resultA.Run, fix.start.Run, rounds)
		}
		return snapshot
	}

	recordRetroCI(t, provider, r.key, joined, joinedBranch, 2, "success")
	if !testwait.Holds(10*time.Second, 100*time.Millisecond, func() bool {
		return slices.ContainsFunc(view().Checks, func(set dispatch.WorkflowCheckSet) bool {
			return set.Current && set.Head == joined && slices.ContainsFunc(set.Checks, func(check dispatch.WorkflowCheck) bool {
				return check.ID == build && check.State == "yes" && check.CI == "success"
			})
		})
	}) {
		t.Fatalf("the build at the join %s did not pass: %+v", joined, view().Checks)
	}
	recordAttestationCheck(r, joined, "fail")
	awaitAttestationCheck(r, client, joined, "no", "fail")
	failure := tester.submit(t, client, report.Facts{Summary: "A loses a case in the join.", Commit: joined, Verdict: "fail",
		FailedTasks: []string{"a4"}, Body: `{"finding":"A loses a case in the join"}`})
	tester.worker.endTurn()
	if again := testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool {
		snapshot := view()
		return len(taskAttempts(snapshot, "a4")) != 2 || typedPlanSlot(t, snapshot, "a4").Attempt != fix.start.Run
	}); again {
		t.Fatalf("a second implementation return of A started for T4's report during the CI repair: %+v", taskAttempts(view(), "a4"))
	}
	repairing = oneRepair("after T4 failed A during the CI repair", 1)
	if decided := attestationAttempt(t, repairing, tester.start.Run); decided.Decision != "fail" || !slices.Contains(repairing.FailureRounds[0].Members, reviewer.start.Run) {
		t.Fatalf("T4's failure %+v was not decided in the open round %+v that still waits for R4 %s", decided, repairing.FailureRounds[0], reviewer.start.Run)
	}
	key := fmt.Sprintf("task-ci-finding:%s:%s:%s:%d", tester.start.Run, failure.ID, fix.start.Run, fix.start.Launch)
	var addressee, target, state, body string
	if !testwait.Holds(10*time.Second, 100*time.Millisecond, func() bool {
		return provider.QueryRow(t.Context(), `select i.addressee, i.target, i.state, coalesce(c.body, '')
			from delivery_intents i left join comments c on c.id = i.post_id where i.dedupe_id = $1`, key).Scan(&addressee, &target, &state, &body) == nil
	}) || addressee != fix.saved.Session || !strings.Contains(body, failure.ID) || !strings.Contains(body, failure.Facts.Summary) {
		t.Fatalf("T4's finding %s did not go to A's CI fix %s in its session %s: intent %q for %q at %q (%s), body %q",
			failure.ID, fix.start.Run, fix.saved.Session, key, addressee, target, state, body)
	}

	repairedA := r.repo.Commit(t, branchA, map[string]string{"a.txt": "input A that builds\n"}, "Repair the build of A")
	moveAttestationPull(r, provider, pullA, headA, repairedA)
	fixed := fix.submit(t, client, report.Facts{Summary: "Repaired the build of A.", Commit: repairedA, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pullA}})
	fix.worker.endTurn()
	open := oneRepair("after the fix reported its new revision while R4 still owes its report", 1)
	if round := open.FailureRounds[0]; !slices.Contains(round.Members, reviewer.start.Run) || attestationAttempt(t, open, reviewer.start.Run).Report != nil ||
		len(taskAttempts(open, "j4")) != 1 {
		t.Fatalf("the round finished before R4's report: round %+v, R4 %+v, join attempts %+v",
			round, attestationAttempt(t, open, reviewer.start.Run), taskAttempts(open, "j4"))
	}
	reviewed := reviewer.submit(t, client, report.Facts{Summary: "A reads well in the join.", Commit: joined, Verdict: "pass", Body: "{}"})
	reviewer.worker.endTurn()
	if !testwait.Holds(10*time.Second, 100*time.Millisecond, func() bool { return len(view().FailureRounds) == 0 }) {
		t.Fatalf("the round did not finish on R4's report %s: %+v", reviewed.ID, view().FailureRounds)
	}
	oneRepair("after R4 reported", 0)
	var reports []string
	if err := provider.QueryRow(t.Context(), `select reports::text[] from workflow_task_failure_rounds
		where issue_key = $1 and finished_at is not null and $2::uuid = any(reports)`, r.key, failure.ID).Scan(&reports); err != nil ||
		!slices.Contains(reports, reviewed.ID) {
		t.Fatalf("the finished round holds reports %v (%v), want T4's failure %s and R4's report %s", reports, err, failure.ID, reviewed.ID)
	}

	rejoin := takeAttestationTask(r, client, "j4", "joiner", "", 0, pullJ)
	requireAttestationInputs(t, view(), rejoin.start.Run, []dispatch.WorkflowInput{{Attempt: fixed.Run}, {Attempt: resultB.Run}})
	corrected := mergeAttestationInput(r, joinedBranch, branchA)
	if !r.ancestor(repairedA, corrected) || !r.ancestor(headB, corrected) {
		t.Fatalf("the corrected join %s lacks the repaired A %s or B %s", corrected, repairedA, headB)
	}
	moveAttestationPull(r, provider, pullJ, joined, corrected)
	rejoined := rejoin.submit(t, client, report.Facts{Summary: "Joined the repaired A and B.", Commit: corrected, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pullJ}})
	rejoin.worker.endTurn()
	retest := takeAttestationTask(r, client, "t4", claim.RoleTester, "", 0, pullJ)
	rereview := takeAttestationTask(r, client, "r4", claim.RoleReviewer, "", 0, pullJ)
	for _, check := range []attestationTask{retest, rereview} {
		if check.placement.Revision != corrected {
			t.Fatalf("the next check %s runs at %s, want the corrected joined revision %s, not the first join %s",
				check.start.Run, check.placement.Revision, corrected, joined)
		}
	}
	next := oneRepair("after the next checks started", 0)
	requireAttestationInputs(t, next, retest.start.Run, []dispatch.WorkflowInput{
		{Attempt: fixed.Run, Attests: true}, {Attempt: resultB.Run, Attests: true}, {Attempt: rejoined.Run, Attests: true}})
	requireAttestationInputs(t, next, rereview.start.Run, []dispatch.WorkflowInput{
		{Attempt: fixed.Run, Attests: true}, {Attempt: rejoined.Run, Attests: true}})
}

type heldTaskBinds struct {
	db       *pgxpool.Pool
	front    *httptest.Server
	proxy    *httputil.ReverseProxy
	mu       sync.Mutex
	releases map[string]chan struct{}
	pending  map[string]int
	answers  map[string][]int
	said     []string
}

func (h *heldTaskBinds) bodies() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.said)
}

var taskBindPath = regexp.MustCompile(`^/api/v2/issues/[^/]+/runs/([0-9a-f-]{36})/launches/[0-9]+$`)

func newHeldTaskBinds(t *testing.T, tasks ...string) (*heldTaskBinds, string) {
	t.Helper()
	h := &heldTaskBinds{releases: map[string]chan struct{}{}, pending: map[string]int{}, answers: map[string][]int{}}
	for _, task := range tasks {
		h.releases[task] = make(chan struct{})
	}
	h.front = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		task := h.taskOf(req)
		if task == "" {
			h.proxy.ServeHTTP(w, req)
			return
		}
		h.mu.Lock()
		h.pending[task]++
		release := h.releases[task]
		h.mu.Unlock()
		select {
		case <-release:
		case <-req.Context().Done():
		}
		answer := &roundAnswer{ResponseWriter: w, status: http.StatusOK}
		if req.Context().Err() == nil {
			h.proxy.ServeHTTP(answer, req)
		}
		h.mu.Lock()
		h.pending[task]--
		if req.Context().Err() == nil {
			h.answers[task] = append(h.answers[task], answer.status)
			h.said = append(h.said, string(answer.body))
		}
		h.mu.Unlock()
	}))
	t.Cleanup(func() {
		for _, task := range tasks {
			h.release(task)
		}
	})
	return h, "DISPATCH_PROOF_ORIGINS=http://" + h.front.Listener.Addr().String()
}

func (h *heldTaskBinds) attach(r *tasksRig) {
	t := r.t
	t.Helper()
	db, err := pgxpool.New(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatalf("open the scratch Dispatch database: %v", err)
	}
	upstream, err := url.Parse(r.cfg.DispatchURL)
	if err != nil {
		t.Fatal(err)
	}
	h.db = db
	h.proxy = &httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) { p.SetURL(upstream) }}
	h.front.Start()
	t.Cleanup(db.Close)
	t.Cleanup(h.front.Close)
	t.Cleanup(func() {
		for task := range h.releases {
			h.release(task)
		}
	})
	r.cfg.DispatchURL = h.front.URL
}

func (h *heldTaskBinds) taskOf(req *http.Request) string {
	match := taskBindPath.FindStringSubmatch(req.URL.Path)
	if req.Method != http.MethodPut || match == nil {
		return ""
	}
	var task string
	if err := h.db.QueryRow(req.Context(), `select task_id from workflow_task_attempts where id = $1::uuid`, match[1]).Scan(&task); err != nil {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, held := h.releases[task]; !held {
		return ""
	}
	return task
}

func (h *heldTaskBinds) release(task string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	select {
	case <-h.releases[task]:
	default:
		close(h.releases[task])
	}
}

func (h *heldTaskBinds) waiting(task string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pending[task]
}

func (h *heldTaskBinds) answered(task string) []int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.answers[task])
}

type roundAnswer struct {
	http.ResponseWriter
	status int
	body   []byte
}

func (a *roundAnswer) Write(data []byte) (int, error) {
	if room := 512 - len(a.body); room > 0 {
		a.body = append(a.body, data[:min(room, len(data))]...)
	}
	return a.ResponseWriter.Write(data)
}

func (a *roundAnswer) WriteHeader(status int) {
	a.status = status
	a.ResponseWriter.WriteHeader(status)
}
