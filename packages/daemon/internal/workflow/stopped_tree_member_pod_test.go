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

// On a stopped tree the last check's worker can be all that keeps a member's pod up.
// The check must free the pod even if a different check keeps the member in verifying.
func TestAStoppedTreeMembersLastCheckSuspendsItsPod(t *testing.T) {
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
			rig.seedRoot(phase.Implementing, "in_progress")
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
			mustTake(t, "the root's park while its member's check is open", rig.fact(intake.DispatchIssue{
				Key: waitRoot, Seq: 2, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U",
			}))
			rootLeft(t, rig.pool, waitRoot)
			if check := rig.check(waitChild); !check.Open() {
				t.Fatalf("the root's park closed its member's check %+v, want it spared", check)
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
				t.Fatalf("the member's suspensions at its last check's close = %+v, want one", got)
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

// A retro still using the pod keeps the last check from suspending it. Once the retro
// reports, it frees the pod only if the issue's root already left the workflow.
func TestAStoppedTreeMembersLastRetroSuspendsItsPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stopped bool
	}{{"a stopped tree", true}, {"a running tree", false}} {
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
			r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"})
			issueStandsIn(t, r.pool, member, phase.Verifying)

			checked := lastOutboxID(t, r.pool)
			r.apply("read:"+member, intake.CloseChecksRead{Issue: member, Generation: 3, ReadAt: r.clock.now.Add(time.Second),
				Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: member}}})
			check := productionCheck(t, r.pool, member)
			if check == nil {
				t.Fatalf("%s has no production check after the read of its checks", member)
			}
			if tc.stopped {
				assertSpared(t, r.pool, member, rootParks(t, r), claim.RoleImplementer)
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
			if tc.stopped && (len(stops) != 1 || stops[0].Op != "issue_close" || len(suspensions) != 1) {
				t.Fatalf("at the retro's report in a stopped tree: implementer stops %+v, issue_suspend rows %d; want one issue_close and one suspension", stops, len(suspensions))
			}
			if !tc.stopped && (len(stops) != 0 || len(suspensions) != 0) {
				t.Fatalf("at the retro's report in a running tree: implementer stops %+v, issue_suspend rows %d; want none: the run's claims and pod", stops, len(suspensions))
			}

			closed := lastOutboxID(t, r.pool)
			r.apply("read-after-the-pass:"+member, intake.CloseChecksRead{Issue: member, Generation: 3, ReadAt: r.clock.now.Add(2 * time.Second),
				Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: member}}})
			issueStandsIn(t, r.pool, member, phase.Done)
			stops = stopsOf(supervisesSince(t, r.pool, member, closed), claim.RoleImplementer)
			suspensions = rowsSince(t, r.pool, member, string(record.OutboxKindIssueSuspend), closed)
			if len(stops) != 1 || stops[0].Op != "issue_close" {
				t.Fatalf("at the checked close: implementer stops %+v, want one issue_close", stops)
			}
			wantSuspensions := 1
			if tc.stopped {
				wantSuspensions = 0
			}
			if len(suspensions) != wantSuspensions {
				t.Fatalf("at the checked close: issue_suspend rows %d, want %d", len(suspensions), wantSuspensions)
			}
		})
	}
}
