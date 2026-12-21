package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A member of a lingering tree that stands in verifying has its pod suspended when its production
// check closes there and stops the last claim in the pod, the check's worker, which the linger
// spared and queued no suspension for (beginLinger). In a running tree the member's own close or
// the idle passes take the pod, but in a lingering tree a member that stays in verifying after its
// check's close closes no further, and no idle pass lists a member of a lingering tree whose
// claims have all stopped, so its pod stood with nobody in it until the linger ended. The check's
// close in verifying suspends the pod whatever closed the check: a pass, after which the member
// closes on its checks and queues no second suspension; a fail; a last look nobody reported, which
// closes it as not run; and a pass beside a check of the read that has none. In each the tester's
// claim is closed once, and every case but the pass leaves the member in verifying. The controls are
// the running tree's child (TestAChildThatClosesOnItsChecksIsSuspendedOnce), whose check's close
// queues no suspension and whose close queues one, a check that closes past the linger
// (TestACheckThatClosesInVerifyingReArmsALingeringTreesClose), which queues none, and a retro open at
// the check's close (TestALingeringMembersRetroThatEndsInVerifyingStopsItsAgentAndSuspendsItsPod).
func TestALingeringMembersCheckThatClosesInVerifyingSuspendsItsPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		sibling bool
		outcome record.CheckOutcome
		close   func(rig *waitRig)
		after   func(t *testing.T, rig *waitRig)
	}{
		{name: "a pass, then the member's close on its checks", outcome: record.CheckRecorded,
			close: func(rig *waitRig) { rig.report(waitChild, 1, "pass", "the check passed in production", nil) },
			after: func(t *testing.T, rig *waitRig) {
				rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
				closedOnChecks(t, rig, waitChild)
			}},
		{name: "a fail", outcome: record.CheckDefect,
			close: func(rig *waitRig) {
				rig.report(waitChild, 1, "fail", "the widget cache serves a stale page in production", nil)
			}},
		{name: "a last look nobody reported, closed as not run", outcome: record.CheckNotRun,
			close: func(rig *waitRig) {
				rig.lastLook(waitChild)
				rig.report(waitChild, 2, "pending", "the requirement is still unobserved", nil)
			}},
		{name: "a pass beside a check of the read that has none", sibling: true, outcome: record.CheckRecorded,
			close: func(rig *waitRig) { rig.report(waitChild, 1, "pass", "the check passed in production", nil) },
			after: func(t *testing.T, rig *waitRig) {
				rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge), noResult("c-sibling", waitChildMerge)))
				if got := rig.issue(waitChild).Phase; got != phase.Verifying {
					t.Fatalf("the member after a read whose sibling check has no pass stands in %s, want verifying", got)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			// Past every bound a look or the check comes to here, so the tree lingers at each close.
			until := rig.now.Add(30 * 24 * time.Hour)
			seedAt(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
				Title: "root", Phase: phase.Done, Generation: waitGeneration, Status: "done", DispatchStatus: "done", Rank: "U", LingerUntil: &until, LastDispatchSeq: 1}, phase.Done)
			rig.seedChild(waitChild, phase.Merging, "retro")
			rig.mergeChild()
			checks := []dispatch.CheckBlock{noResult("c-after", waitChildMerge)}
			if tc.sibling {
				checks = append(checks, noResult("c-sibling", waitChildMerge))
			}
			rig.read(waitChild, answerOf(waitChild, nil, checks...))
			if check := rig.check(waitChild); !check.Open() {
				t.Fatalf("the member's check after its first read = %+v, want it open", check)
			}
			if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 0 {
				t.Fatalf("the member's suspensions while its check is open = %+v, want none: its worker looks in the pod", got)
			}
			tc.close(rig)
			if check := rig.check(waitChild); check.Open() || check.Outcome != tc.outcome {
				t.Fatalf("the member's check = %+v, want it closed as %s", check, tc.outcome)
			}
			if got := rig.issue(waitChild).Phase; got != phase.Verifying {
				t.Fatalf("the member at its check's close stands in %s, want verifying", got)
			}
			if closed := superviseRequests(t, rig.pool, "issue_close"); closed[waitChild+"/"+string(claim.RoleTester)] != 1 {
				t.Fatalf("issue_close rows at the check's close = %v, want the tester's claim closed once", closed)
			}
			if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 1 {
				t.Fatalf("the member's suspensions at its check's close in verifying = %+v, want one: nothing else takes its pod before the linger ends", got)
			}
			if tc.after != nil {
				tc.after(t, rig)
			}
			if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 1 {
				t.Fatalf("the member's suspensions at the end = %+v, want the one its check's close queued", got)
			}
		})
	}
}

// A member walks into merging on the line of the retro beside the merge, so its implementer works
// that retro. In the lingering case the root closes there, and the linger spares the implementer
// (beginLinger), leaving the pod's suspension to the retro's end. The merge stands the member in
// verifying, where its production check closes with a pass while the retro is still open: the
// implementer still works in the pod, so the check's close queues no suspension. The retro then
// reports, the member still in verifying. Lingering: the report closes the implementer's claim and
// queues the suspension, since no idle rule stops a claim of a lingering tree (LeftPodClose) and the
// claim would stand idle in its pod until the linger ends; the member's close on its checks then
// queues nothing more. Running (control): the report stops nothing and suspends nothing, since the
// run's claims and pod are its own, and the member's close on its checks closes the implementer
// (leave) and queues the one suspension.
func TestALingeringMembersRetroThatEndsInVerifyingStopsItsAgentAndSuspendsItsPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		lingers bool
	}{{"lingering tree", true}, {"running tree (control)", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const member = "LEGION-209"
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, member, "LEGION-208", phase.Admitted, 43)
			r.runTo(t, member, phase.Merging)
			seedRunClaim(t, r.pool, member, claim.RoleImplementer, 3, "working", "", "ses-implementer-"+member)
			if row, found := runRetroOf(t, r.pool, member, 3); !found || !row.open() {
				t.Fatalf("premise: the retro beside the merge of %s = %+v (found %t), want it open", member, row, found)
			}
			mark := lastOutboxID(t, r.pool)
			if tc.lingers {
				r.person(t, "LEGION-208", "done")
				lingering(t, r.pool, "LEGION-208")
				if stops := stopsOf(supervisesSince(t, r.pool, member, mark), claim.RoleImplementer); len(stops) != 0 {
					t.Fatalf("premise: the linger stopped the retro's agent: %+v, want it spared", stops)
				}
			}
			r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"})
			issueStandsIn(t, r.pool, member, phase.Verifying)

			checked := lastOutboxID(t, r.pool)
			r.apply("read:"+member, intake.CloseChecksRead{Issue: member, Generation: 3, ReadAt: r.clock.now.Add(time.Second),
				Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: member}}})
			check := productionCheck(t, r.pool, member)
			if check == nil {
				t.Fatalf("%s has no production check after the read of its checks", member)
			}
			if result := r.apply("look:"+member, intake.CheckReport{Issue: member, Look: 1, OpenedAt: check.OpenedAt, Verdict: "pass",
				Summary: "the change works in production"}); result.Refusal != nil {
				t.Fatalf("the pass of %s's production check was refused: %+v", member, result.Refusal)
			}
			if check := productionCheck(t, r.pool, member); check == nil || check.Open() {
				t.Fatalf("%s's production check after its pass = %+v, want it closed", member, check)
			}
			issueStandsIn(t, r.pool, member, phase.Verifying)
			if got := rowsSince(t, r.pool, member, string(record.OutboxKindIssueSuspend), checked); len(got) != 0 {
				t.Fatalf("issue_suspend rows at the check's close with the retro open = %d, want none: the retro's agent works in the pod", len(got))
			}

			reported := lastOutboxID(t, r.pool)
			if result := r.report(t, member, 3); result.Refusal != nil {
				t.Fatalf("the retro's report in verifying was refused: %+v", result.Refusal)
			}
			issueStandsIn(t, r.pool, member, phase.Verifying)
			stops := stopsOf(supervisesSince(t, r.pool, member, reported), claim.RoleImplementer)
			suspensions := rowsSince(t, r.pool, member, string(record.OutboxKindIssueSuspend), reported)
			if tc.lingers && (len(stops) != 1 || stops[0].Op != "issue_close" || len(suspensions) != 1) {
				t.Fatalf("at the retro's report in a lingering tree: implementer stops %+v, issue_suspend rows %d; want one issue_close and one suspension", stops, len(suspensions))
			}
			if !tc.lingers && (len(stops) != 0 || len(suspensions) != 0) {
				t.Fatalf("at the retro's report in a running tree: implementer stops %+v, issue_suspend rows %d; want none: the run's claims and pod", stops, len(suspensions))
			}

			closed := lastOutboxID(t, r.pool)
			r.apply("read-after-the-pass:"+member, intake.CloseChecksRead{Issue: member, Generation: 3, ReadAt: r.clock.now.Add(2 * time.Second),
				Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: member}}})
			issueStandsIn(t, r.pool, member, phase.Done)
			stops = stopsOf(supervisesSince(t, r.pool, member, closed), claim.RoleImplementer)
			suspensions = rowsSince(t, r.pool, member, string(record.OutboxKindIssueSuspend), closed)
			if tc.lingers && (len(stops) != 0 || len(suspensions) != 0) {
				t.Fatalf("at the lingering member's close on its checks: implementer stops %+v, issue_suspend rows %d; want none: the retro's report stopped both", stops, len(suspensions))
			}
			if !tc.lingers && (len(stops) != 1 || stops[0].Op != "issue_close" || len(suspensions) != 1) {
				t.Fatalf("at the running tree's close on checks: implementer stops %+v, issue_suspend rows %d; want the one issue_close (leave) and one suspension", stops, len(suspensions))
			}
		})
	}
}
