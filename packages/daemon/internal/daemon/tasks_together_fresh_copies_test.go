package daemon

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTogetherRoundMemberThatExitsRestartsOnlyAfterItsLaunchEnds runs a fresh copy of one explicit
// plan on real Dispatch and the daemon with its controlled runtime. Test T attests A, B and their
// join J, and review R attests A and J; T fails A while R is confirmed and has not reported. R's
// process then exits without a report: the daemon starts R again only after its first launch ended,
// the late report of that first launch stays history and supplies no current pass, and the report
// of the second launch lets A alone return once with both findings while B stays as it was.
func TestTogetherRoundMemberThatExitsRestartsOnlyAfterItsLaunchEnds(t *testing.T) {
	t.Parallel()
	togetherExitCopy(t)
}

// TestTogetherReleasedRoundMemberIsTakenAgainAndItsOldLaunchCannotPass runs a fresh copy of one
// explicit plan on real Dispatch and the daemon with its controlled runtime. Test T attests A, B
// and their join J, and review R attests A and J; T fails A while R is confirmed and has not
// reported. R's custody is closed, its process ends, Dispatch records the end of its launch, and
// the release opens with that end. The daemon's team takes R again as a new attempt on the pinned
// inputs of the round while the round stays open; the report of the released launch, sent after
// the release, stays history and supplies no current pass; the new attempt's report lets A alone
// return once with both findings while B stays as it was.
func TestTogetherReleasedRoundMemberIsTakenAgainAndItsOldLaunchCannotPass(t *testing.T) {
	t.Parallel()
	togetherReleaseCopy(t)
}

// TestTogetherCancelledRoundMemberSuppliesNoPassAndWaivesNoOtherCheck runs a fresh copy of one
// explicit plan on real Dispatch and the daemon with its controlled runtime. Test T attests A, B
// and their join J, and reviews R and Q each attest A and J; T fails A while R and Q are confirmed
// and have not reported. The plan cancels R with a reason: R leaves no current pass, the approved
// check at the join still fails, and the round still waits for Q. Once Q reports, the round no
// longer waits for R, and A alone returns once with the findings of T and Q while B stays as it was.
func TestTogetherCancelledRoundMemberSuppliesNoPassAndWaivesNoOtherCheck(t *testing.T) {
	t.Parallel()
	togetherCancelCopy(t)
}

type togetherCopy struct {
	r        *tasksRig
	client   *dispatch.HTTPClient
	base     string
	joined   string
	pull     int
	artifact string
	resultA  report.Receipt
	resultB  report.Receipt
	resultJ  report.Receipt
	tester   attestationTask
	reviewer attestationTask
	other    attestationTask
	failure  report.Receipt
}

func newTogetherCopy(t *testing.T, withOther bool) *togetherCopy {
	t.Helper()
	r, client := newAttestationRig(t)
	c := &togetherCopy{r: r, client: client, base: r.repo.Head(t, "main")}
	branch := claim.IssueBranch(r.key)
	branchA, branchB, joinedBranch := branch+".a", branch+".b", branch+".join"
	headA := r.repo.Commit(t, branchA, map[string]string{"a.txt": "broken input A\n"}, "Implement A")
	headB := r.repo.Commit(t, branchB, map[string]string{"b.txt": "working input B\n"}, "Implement B")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+joinedBranch, headA)
	c.joined = mergeAttestationInput(r, joinedBranch, branchB)
	_, c.pull = attestationPull(r, joinedBranch, c.joined, c.base)
	approveAttestationCheck(r)
	links := func(ids ...string) string { return customLinks(r.key, ids...) }
	other := ""
	if withOther {
		other = fmt.Sprintf("\n:::plan_task{#q role=\"reviewer\" needs=%[1]q attests=%[1]q}\nReview A in the join once more.\n:::\n", links("a", "j"))
	}
	c.artifact = r.document("plan.md", fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false" workspace="worktree"}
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
`, links("a", "b"), links("a", "b", "j"), links("a", "j"))+other)
	if status, body := r.registerPlan(c.artifact, 1); status != http.StatusOK {
		t.Fatalf("register the explicit plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	a := takeAttestationTask(r, client, "a", claim.RoleImplementer, c.base, 0)
	b := takeAttestationTask(r, client, "b", claim.RoleImplementer, c.base, 0)
	c.resultA = a.submit(t, client, report.Facts{Summary: "Implemented A.", Commit: headA, Body: "{}"})
	a.worker.endTurn()
	c.resultB = b.submit(t, client, report.Facts{Summary: "Implemented B.", Commit: headB, Body: "{}"})
	b.worker.endTurn()
	j := takeAttestationTask(r, client, "j", "joiner", c.base, 0)
	c.resultJ = j.submit(t, client, report.Facts{Summary: "Joined A and B.", Commit: c.joined, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: c.pull}})
	j.worker.endTurn()
	c.tester = takeAttestationTask(r, client, "t", claim.RoleTester, c.joined, 0, c.pull)
	c.reviewer = takeAttestationTask(r, client, "r", claim.RoleReviewer, c.joined, 0, c.pull)
	members := []string{c.tester.start.Run, c.reviewer.start.Run}
	if withOther {
		c.other = takeAttestationTask(r, client, "q", claim.RoleReviewer, c.joined, 0, c.pull)
		members = append(members, c.other.start.Run)
	}
	recordAttestationCheck(r, c.joined, "fail")
	awaitAttestationCheck(r, client, c.joined, "no", "fail")
	c.failure = c.tester.submit(t, client, report.Facts{Summary: "A fails in the join; B passes. Repair only A.", Commit: c.joined,
		Verdict: "fail", FailedTasks: []string{"a"}, Body: "{}"})
	c.tester.worker.endTurn()
	c.roundHolds("after T failed A with R confirmed and not reported", members...)
	return c
}

func (c *togetherCopy) view() dispatch.WorkflowSnapshot {
	return readTypedPlan(c.r.t, c.client, c.r.key)
}

func (c *togetherCopy) roundHolds(stage string, members ...string) {
	t := c.r.t
	t.Helper()
	snapshot := c.view()
	if len(snapshot.FailureRounds) != 1 {
		t.Fatalf("%s: Dispatch holds the failure rounds %+v, want the one round of T's failure", stage, snapshot.FailureRounds)
	}
	round := snapshot.FailureRounds[0]
	got, want := slices.Clone(round.Members), slices.Clone(members)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) || !slices.Equal(round.Failed, []string{c.resultA.Run}) {
		t.Fatalf("%s: the round has members %v and fails %v; want exactly %v, failing A %s", stage, round.Members, round.Failed, members, c.resultA.Run)
	}
	if moved := typedPlanSlot(t, snapshot, "a").Attempt; moved != c.resultA.Run {
		t.Fatalf("%s: A moved to %s while the round was open: %+v", stage, moved, taskAttempts(snapshot, "a"))
	}
}

func (c *togetherCopy) stillHeld(stage string) {
	t := c.r.t
	t.Helper()
	if moved := testwait.Holds(time.Second, testwait.Poll, func() bool {
		return typedPlanSlot(t, c.view(), "a").Attempt != c.resultA.Run
	}); moved {
		t.Fatalf("%s: A returned while the round still waited: rounds %+v, A %+v", stage, c.view().FailureRounds, taskAttempts(c.view(), "a"))
	}
}

func (c *togetherCopy) endProcess(task attestationTask) {
	r, t := c.r, c.r.t
	t.Helper()
	r.ended[task.worker.token] = true
	if err := r.rt.Stop(t.Context(), *task.saved.ProcessLocator); err != nil {
		t.Fatalf("end the process of %s: %v", task.start.Run, err)
	}
	task.worker.closeConn()
	r.rt.Emit(runtime.Observation{Kind: runtime.Gone, Locator: *task.saved.ProcessLocator})
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the daemon to observe the end of R's process", func() bool {
		held, found, err := r.st.ReadClaim(t.Context(), task.worker.token)
		if err != nil {
			t.Fatalf("read R's claim after its process ended: %v", err)
		}
		return found && held.ProcessEnded.Generation == task.saved.ProcessGeneration &&
			held.ProcessEnded.Incarnation == task.saved.ProcessLocator.Incarnation
	})
}

func (c *togetherCopy) endDaemonTurns(role claim.Role) {
	r := c.r
	r.attach(role)
	for _, w := range r.claims {
		if w.issue != r.key || w.role != role {
			continue
		}
		select {
		case p := <-w.prompts:
			if strings.HasPrefix(p.Message, "Work on task ") && strings.Contains(p.Message, "\n\nTask report identity: ") {
				w.prompts <- p
				continue
			}
			if before, begun := w.begunAt(p); begun {
				w.awaitTurn(p, before)
			} else {
				w.startTurn(p)
			}
			w.endTurn()
		default:
		}
	}
}

func (c *togetherCopy) launchEnded(task attestationTask) {
	t := c.r.t
	t.Helper()
	var launches []dispatch.WorkflowLaunch
	if !testwait.Holds(20*time.Second, testwait.Poll, func() bool {
		launches = attestationAttempt(t, c.view(), task.start.Run).Launches
		return slices.ContainsFunc(launches, func(l dispatch.WorkflowLaunch) bool {
			return l.Number == task.start.Launch && (l.Retired || l.EndedAt != nil)
		})
	}) {
		t.Fatalf("R's launch %d did not end in Dispatch after its process ended: %+v", task.start.Launch, launches)
	}
}

func (c *togetherCopy) oldLaunchKeptAsHistory(old, current attestationTask) {
	t := c.r.t
	t.Helper()
	late, err := old.send(t, c.client, report.Facts{Summary: "The first launch of R passes A late.", Commit: c.joined, Verdict: "pass", Body: "{}"})
	if err != nil || late.Status != report.Historical || late.Run != old.start.Run || late.Launch != old.start.Launch {
		t.Fatalf("the late pass of R's first launch was answered %+v (%v), want it kept as history of launch %d of %s",
			late, err, old.start.Launch, old.start.Run)
	}
	snapshot := c.view()
	if held := attestationAttempt(t, snapshot, current.start.Run); held.Report != nil || held.PassStands || !held.Current {
		t.Fatalf("R's earlier launch left a current pass: receipt %+v, current attempt %+v", late, held)
	}
	if old.start.Run != current.start.Run {
		if released := attestationAttempt(t, snapshot, old.start.Run); released.PassStands || released.Current {
			t.Fatalf("the released attempt of R stands after its late pass: receipt %+v, released attempt %+v", late, released)
		}
	}
	c.stillHeld("after R's earlier launch reported late")
}

func (c *togetherCopy) returnsAloneWith(stage string, findings ...string) {
	t := c.r.t
	t.Helper()
	if !testwait.Holds(15*time.Second, testwait.Poll, func() bool {
		return typedPlanSlot(t, c.view(), "a").Attempt != c.resultA.Run
	}) {
		snapshot := c.view()
		t.Fatalf("%s: A did not return: rounds %+v, A %+v, R %+v", stage, snapshot.FailureRounds, taskAttempts(snapshot, "a"), taskAttempts(snapshot, "r"))
	}
	returned := c.view()
	again := attestationAttempt(t, returned, typedPlanSlot(t, returned, "a").Attempt)
	got, want := slices.Clone(again.Findings), slices.Clone(findings)
	slices.Sort(got)
	slices.Sort(want)
	if again.Previous != c.resultA.Run || !slices.Equal(got, want) || len(taskAttempts(returned, "a")) != 2 {
		t.Fatalf("%s: A's return %+v carries findings %v; want one return of %s with exactly %v, and A has attempts %+v",
			stage, again, again.Findings, c.resultA.Run, findings, taskAttempts(returned, "a"))
	}
	requireAttestationResult(t, returned, "b", c.resultB)
	if len(taskAttempts(returned, "b")) != 1 {
		t.Fatalf("%s: B returned although T failed only A: %+v", stage, taskAttempts(returned, "b"))
	}
	if len(returned.FailureRounds) != 0 {
		t.Fatalf("%s: the round is still open after A returned: %+v", stage, returned.FailureRounds)
	}
}

func togetherExitCopy(t *testing.T) {
	c := newTogetherCopy(t, false)
	r, owed := c.r, c.reviewer
	launchesOfR := func() []dispatch.WorkflowLaunch { return attestationAttempt(t, c.view(), owed.start.Run).Launches }
	if started := testwait.Holds(time.Second, testwait.Poll, func() bool { return len(launchesOfR()) > 1 }); started {
		t.Fatalf("R started another launch while its launch %d was active: %+v", owed.start.Launch, launchesOfR())
	}
	c.endProcess(owed)
	var next dispatch.WorkflowLaunch
	var seen []dispatch.WorkflowLaunch
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		c.endDaemonTurns(claim.RoleReviewer)
		seen = launchesOfR()
		for _, launch := range seen {
			if launch.Number > owed.start.Launch && launch.Session != "" {
				next = launch
				return true
			}
		}
		return false
	}) {
		t.Fatalf("R did not start again after its launch %d ended without a report: launches %+v", owed.start.Launch, seen)
	}
	if first := seen[slices.IndexFunc(seen, func(l dispatch.WorkflowLaunch) bool { return l.Number == owed.start.Launch })]; !first.Retired {
		t.Fatalf("R's launch %d was confirmed while its launch %d was not ended: %+v", next.Number, owed.start.Launch, seen)
	}
	again := takeAttestationTask(r, c.client, "r", claim.RoleReviewer, c.joined, 0, c.pull)
	if again.start.Run != owed.start.Run || again.start.Launch != next.Number {
		t.Fatalf("R started again as launch %d of %s, want launch %d of its attempt %s in the round", again.start.Launch, again.start.Run, next.Number, owed.start.Run)
	}
	c.roundHolds("after R started again", c.tester.start.Run, owed.start.Run)
	c.oldLaunchKeptAsHistory(owed, again)
	counted := again.submit(t, c.client, report.Facts{Summary: "A misses the case the join needs.", Commit: c.joined,
		Verdict: "fail", FailedTasks: []string{"a"}, Body: "{}"})
	again.worker.endTurn()
	c.returnsAloneWith("after R's second launch reported", c.failure.ID, counted.ID)
}

func togetherReleaseCopy(t *testing.T) {
	c := newTogetherCopy(t, false)
	r, owed := c.r, c.reviewer
	slot := typedPlanSlot(t, c.view(), "r")
	closing := dispatch.TaskReleaseClose{TeamRun: slot.TeamRun, Attempt: owed.start.Run, ReleaseID: uuid.NewString()}
	closed, err := c.client.CloseTaskRelease(t.Context(), r.key, slot.Key, closing)
	if err != nil || closed.ClosedAt == nil || closed.ReleaseID != closing.ReleaseID {
		t.Fatalf("close R's custody = %+v (%v), want release %s closed", closed, err, closing.ReleaseID)
	}
	c.endProcess(owed)
	c.launchEnded(owed)
	var ended []dispatch.TaskLaunchEnd
	var opened error
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		census, err := c.client.CloseTaskRelease(t.Context(), r.key, slot.Key, closing)
		if err != nil {
			t.Fatalf("read the launches R's release must end: %v", err)
		}
		ended = []dispatch.TaskLaunchEnd{}
		for _, launch := range census.Launches {
			if launch.Attempt == owed.start.Run && launch.Number == owed.start.Launch {
				launch.BindingID = owed.start.BindingID
			}
			ended = append(ended, launch)
		}
		_, opened = c.client.OpenTaskRelease(t.Context(), r.key, slot.Key, dispatch.TaskReleaseOpen{
			TeamRun: slot.TeamRun, ReleaseID: closed.ReleaseID, Ended: ended})
		return opened == nil
	}) {
		t.Fatalf("release R after its agent ended, with the ends %+v: %v", ended, opened)
	}
	var taken dispatch.WorkflowTaskSlot
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		c.endDaemonTurns(claim.RoleReviewer)
		taken = typedPlanSlot(t, c.view(), "r")
		return taken.Attempt != "" && taken.Attempt != owed.start.Run
	}) {
		t.Fatalf("R was not taken again on the pinned inputs of the round after its release: slot %+v, attempts %+v", taken, taskAttempts(c.view(), "r"))
	}
	again := takeAttestationTask(r, c.client, "r", claim.RoleReviewer, c.joined, 0, c.pull)
	if again.start.Run == owed.start.Run {
		t.Fatalf("R's retake reused the released attempt %s", owed.start.Run)
	}
	requireAttestationInputs(t, c.view(), again.start.Run, []dispatch.WorkflowInput{
		{Attempt: c.resultA.Run, Attests: true}, {Attempt: c.resultJ.Run, Attests: true}})
	c.oldLaunchKeptAsHistory(owed, again)
	counted := again.submit(t, c.client, report.Facts{Summary: "A misses the case the join needs.", Commit: c.joined,
		Verdict: "fail", FailedTasks: []string{"a"}, Body: "{}"})
	again.worker.endTurn()
	c.returnsAloneWith("after R's new attempt reported", c.failure.ID, counted.ID)
}

func togetherCancelCopy(t *testing.T) {
	c := newTogetherCopy(t, true)
	r, owed := c.r, c.reviewer
	var edited struct {
		Version *struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	r.person(http.MethodPost, "/api/v1/artifacts/"+c.artifact+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "delete", "block": "r"}}}, http.StatusOK, &edited)
	if edited.Version == nil {
		t.Fatalf("the edit that removes R from the plan wrote no version")
	}
	const reason = "Drop this review of A: the test and the other review check A in the join."
	status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: r.worker(claim.RoleArchitect).grant(), Issue: r.key, ArtifactID: c.artifact, Version: edited.Version.Number,
		Cancellations: []report.PlanTaskCancellation{{Task: "r", Reason: reason}}}, false)
	if status != http.StatusOK {
		t.Fatalf("register the plan that cancels R = %d %s, want 200", status, body)
	}
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "Dispatch to cancel R with its reason", func() bool {
		slot := typedPlanSlot(t, c.view(), "r")
		return slot.Cancelled && slot.CancelReason != nil && *slot.CancelReason == reason
	})
	if cancelled := attestationAttempt(t, c.view(), owed.start.Run); cancelled.Report != nil || cancelled.PassStands || cancelled.Current {
		t.Fatalf("the cancelled R left a current pass: %+v", cancelled)
	}
	c.approvedCheckStillFails("after R was cancelled")
	c.stillHeld("after R was cancelled while Q still owed its report")
	passed := c.other.submit(t, c.client, report.Facts{Summary: "A reads well in the join.", Commit: c.joined, Verdict: "pass", Body: "{}"})
	c.other.worker.endTurn()
	c.returnsAloneWith("after Q reported with R cancelled", c.failure.ID, passed.ID)
	if cancelled := attestationAttempt(t, c.view(), owed.start.Run); cancelled.Report != nil || cancelled.PassStands || cancelled.Current {
		t.Fatalf("the cancelled R holds a pass after the round settled: %+v", cancelled)
	}
	c.approvedCheckStillFails("after A returned with R cancelled")
}

func (c *togetherCopy) approvedCheckStillFails(stage string) {
	t := c.r.t
	t.Helper()
	snapshot := c.view()
	for _, set := range snapshot.Checks {
		if set.Repository != liveRepo || set.Head != c.joined || !set.Current || set.Serial == 0 {
			continue
		}
		for _, check := range set.Checks {
			if check.ID == attestationCheck {
				if check.State != "no" || check.Reason != "fail" {
					t.Fatalf("%s: the approved check at the join reads %+v; want it still failing, not waived by the cancellation", stage, check)
				}
				return
			}
		}
	}
	t.Fatalf("%s: Dispatch shows no current approved check at the join %s: %+v", stage, c.joined, snapshot.Checks)
}
