package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestALingeringMembersCheckThatClosesInVerifyingSuspendsItsPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		sibling   bool
		ackFirst  bool
		ackLast   bool
		keepOlder bool
		outcome   record.CheckOutcome
		close     func(rig *waitRig)
		after     func(t *testing.T, rig *waitRig)
	}{
		{name: "a pass, then the member's close on its checks", ackLast: true, outcome: record.CheckRecorded,
			close: func(rig *waitRig) { rig.report(waitChild, 1, "pass", "the check passed in production", nil) }},
		{name: "Dispatch preserves leased attempted and other suspensions", ackLast: true, keepOlder: true, outcome: record.CheckRecorded,
			close: func(rig *waitRig) { rig.report(waitChild, 1, "pass", "the check passed in production", nil) }},
		{name: "Dispatch closes the member before the last check ends", ackFirst: true, outcome: record.CheckRecorded,
			close: func(rig *waitRig) { rig.report(waitChild, 1, "pass", "the check passed in production", nil) }},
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
			wantPhase := phase.Verifying
			if tc.ackFirst {
				rig.dispatchCloses(waitChild)
				wantPhase = phase.Done
				if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 0 {
					t.Fatalf("Dispatch closed the member with its check still running, but queued suspensions %+v", got)
				}
			}
			tc.close(rig)
			if check := rig.check(waitChild); check.Open() || check.Outcome != tc.outcome {
				t.Fatalf("the member's check = %+v, want it closed as %s", check, tc.outcome)
			}
			if got := rig.issue(waitChild).Phase; got != wantPhase {
				t.Fatalf("the member at its check's close stands in %s, want %s", got, wantPhase)
			}
			if closed := superviseRequests(t, rig.pool, "issue_close"); closed[waitChild+"/"+string(claim.RoleTester)] != 1 {
				t.Fatalf("issue_close rows at the check's close = %v, want the tester's claim closed once", closed)
			}
			if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 1 {
				t.Fatalf("the member's suspensions at its check's close in verifying = %+v, want one: nothing else takes its pod before the linger ends", got)
			}
			if tc.ackLast {
				verifyMemberSuspendAfterClose(t, rig, tc.keepOlder)
				return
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

func verifyMemberSuspendAfterClose(t *testing.T, rig *waitRig, keepOlder bool) {
	t.Helper()
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
	kind := string(record.OutboxKindIssueSuspend)
	before := lastID(t, rig, waitChild, kind)
	var preserved []int64
	if keepOlder {
		preserved = seedSuspensionsThatCannotBeReplaced(t, rig)
	}
	seedRunClaim(t, rig.pool, waitChild, claim.RoleImplementer, waitGeneration, "working", "lingering-implementer")
	closedOnChecks(t, rig, waitChild)
	stops := stopsOf(supervisesSince(t, rig.pool, waitChild, before), claim.RoleImplementer)
	if len(stops) != 1 || stops[0].Op != "issue_close" {
		t.Fatalf("the acknowledgment queued %+v, want one close of the lingering implementer", stops)
	}
	stop := lastID(t, rig, waitChild, string(record.OutboxKindSupervise))
	after := issueOutboxOf(t, rig.pool, waitChild, kind)
	if len(after) != len(preserved)+1 {
		t.Fatalf("the member's suspensions at the end = %+v, want one new row and the preserved rows %v", after, preserved)
	}
	for _, id := range preserved {
		if !slices.ContainsFunc(after, func(row outboxRow) bool { return row.id == id }) {
			t.Fatalf("the closure dropped older suspension %d", id)
		}
	}
	if next := after[len(after)-1].id; stop <= before || next <= stop {
		t.Fatalf("old suspension %d, closure stop %d, new suspension %d; want them in that order", before, stop, next)
	}
}

func seedSuspensionsThatCannotBeReplaced(t *testing.T, rig *waitRig) []int64 {
	t.Helper()
	current := record.IssueSuspend{Tree: waitRoot, Generation: waitGeneration, TreeGeneration: rig.issue(waitRoot).TreeRun()}
	exact, err := record.NewOutboxRow(waitChild, current, rig.now)
	if err != nil {
		t.Fatal(err)
	}
	current.Generation--
	older, err := record.NewOutboxRow(waitChild, current, rig.now)
	if err != nil {
		t.Fatal(err)
	}
	leased, attempted := exact, exact
	leaseUntil := rig.now.Add(time.Minute)
	leased.LeaseToken, leased.LeaseUntil = "worker-lease", &leaseUntil
	attempted.Attempts = 1
	var ids []int64
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		for _, row := range []record.OutboxRow{leased, attempted, older} {
			id, err := rig.engine.store.EnqueueID(t.Context(), tx, row)
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return nil
	})
	return ids
}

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
			seedRunClaim(t, r.pool, member, claim.RoleImplementer, 3, "working", "ses-implementer-"+member)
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
			if !tc.lingers {
				closeAskedThenClosed(t, r.pool, r.apply, member)
			}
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
