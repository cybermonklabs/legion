package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const returnedMember = "LEGION-209"

func memberSentBack(t *testing.T, r *retroRig, oldLine bool) {
	t.Helper()
	r.root(t, phase.Implementing)
	r.member(t, returnedMember, "LEGION-208", phase.Admitted, 43)
	if oldLine {
		r.runTodaysLineTo(t, returnedMember, phase.Merging)
	} else {
		r.runTo(t, returnedMember, phase.Merging)
	}
	r.at(time.Hour)
	mergerSendsBack(t, r)
}

func mergerSendsBack(t *testing.T, r *retroRig) {
	t.Helper()
	if result := r.apply("merger-moves-back", intake.BackwardMove{Issue: returnedMember, Requester: claim.RoleMerger, To: phase.Implementing,
		Reason: "the merge queue refused the head"}); result.Refusal != nil {
		t.Fatalf("the merger's move back was refused: %+v", result.Refusal)
	}
	issueStandsIn(t, r.pool, returnedMember, phase.Implementing)
}

func treeCloseComesDue(r *retroRig) error {
	_, err := intake.ApplyFact(context.Background(), testpg.ForProject(r.pool), "outbox", TreeCloseEventID("LEGION-208", 1), intake.TreeCloseDue{Issue: "LEGION-208", Generation: 1},
		r.engine, admissionStub{})
	return err
}

func rootParks(t *testing.T, r *retroRig) int64 {
	t.Helper()
	mark := lastOutboxID(t, r.pool)
	r.person(t, "LEGION-208", "backlog")
	if root := issueRecord(t, r.pool, "LEGION-208"); !root.TreeStopped() || InWorkflow(*root) {
		t.Fatalf("the root after a person's backlog = %+v, want it out of the workflow with its tree stopped", root)
	}
	return mark
}

func assertEndedByTheStop(t *testing.T, r *retroRig, mark int64) {
	t.Helper()
	supervises := supervisesSince(t, r.pool, returnedMember, mark)
	for _, role := range claim.Roles {
		if stops := stopsOf(supervises, role); len(stops) != 1 || stops[0].Op != "end_session" {
			t.Fatalf("stops of %s's %s at the tree's stop = %+v, want the stop's one suspend", returnedMember, role, stops)
		}
	}
	if suspends := rowsSince(t, r.pool, returnedMember, string(record.OutboxKindIssueSuspend), mark); len(suspends) != 1 {
		t.Fatalf("issue_suspend rows of %s at the tree's stop = %d, want one: no spared claim holds its pod", returnedMember, len(suspends))
	}
}

func assertTreeClosesMember(t *testing.T, r *retroRig, mark int64, closed bool) {
	t.Helper()
	want := 0
	if closed {
		want = 1
	}
	closes := map[claim.Role]int{}
	for _, request := range supervisesSince(t, r.pool, returnedMember, mark) {
		if request.Op == "tree_close" {
			closes[request.Role]++
		}
	}
	for _, role := range claim.Roles {
		if closes[role] != want {
			t.Fatalf("tree_close rows of %s since the mark = %v, want %d of its %s", returnedMember, closes, want, role)
		}
	}
	if removals := rowsSince(t, r.pool, returnedMember, string(record.OutboxKindWorkspaceRemove), mark); len(removals) != want {
		t.Fatalf("workspace removals of %s since the mark = %d, want %d", returnedMember, len(removals), want)
	}
}

func assertNoRetroOfTheRunOpen(t *testing.T, r *retroRig) {
	t.Helper()
	for _, row := range runRetrosOf(t, r.pool, returnedMember) {
		if row.open() || row.openedAt != nil {
			t.Fatalf("the run_retros row of %s run %d = %+v, want no retro of no phase opened", returnedMember, row.generation, row)
		}
	}
	if bounds := rowsSince(t, r.pool, returnedMember, string(record.OutboxKindRetroBound), 0); len(bounds) != 0 {
		t.Fatalf("retro_bound rows of %s = %+v, want none", returnedMember, bounds)
	}
}

var retroLines = []struct {
	name    string
	oldLine bool
}{{"beside the merge", false}, {"the release before", true}}

func TestAReturnedMemberOfAStoppedTreeHasNoOpenRetroAndStaysStopped(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	memberSentBack(t, r, true)
	assertNoRetroOfTheRunOpen(t, r)

	r.at(2 * time.Hour)
	assertEndedByTheStop(t, r, rootParks(t, r))

	r.at(3 * time.Hour)
	due := lastOutboxID(t, r.pool)
	if err := treeCloseComesDue(r); err != nil {
		t.Fatalf("the stopped tree's close = %v, want it applied", err)
	}
	assertTreeClosesMember(t, r, due, false)
	if retros := runRetrosOf(t, r.pool, returnedMember); len(retros) == 0 || retros[0].open() {
		t.Fatalf("the run_retros rows of %s after the stopped tree's close came due = %+v, want its run's, with no retro open", returnedMember, retros)
	}
}

func TestAReturnedMemberOfAStoppedTreeMovedDoneOwesNoRetro(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	memberSentBack(t, r, true)
	r.at(2 * time.Hour)
	assertEndedByTheStop(t, r, rootParks(t, r))

	r.at(3 * time.Hour)
	mark := lastOutboxID(t, r.pool)
	r.person(t, returnedMember, "done")
	issueStandsIn(t, r.pool, returnedMember, phase.Done)
	assertNoRetroQueued(t, r.pool, returnedMember, mark)
	assertClosedAsToday(t, r.pool, returnedMember, mark, 1, 1)
	assertNoRetroOfTheRunOpen(t, r)
}

func TestAMergersReturnInAStoppedTreeKeepsItsRetroBesideTheMergeOpen(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	memberSentBack(t, r, false)
	if row, found := runRetroOf(t, r.pool, returnedMember, 3); !found || !row.open() {
		t.Fatalf("the run_retros row after the return = %+v (found %t), want it open: a merger's move back ends no retro", row, found)
	}

	r.at(2 * time.Hour)
	assertSpared(t, r.pool, returnedMember, rootParks(t, r), claim.RoleImplementer)

	r.at(3 * time.Hour)
	due := lastOutboxID(t, r.pool)
	if err := treeCloseComesDue(r); err != nil {
		t.Fatalf("the stopped tree's close = %v, want it applied", err)
	}
	assertTreeClosesMember(t, r, due, false)
	if row, found := runRetroOf(t, r.pool, returnedMember, 3); !found || !row.open() {
		t.Fatalf("the run_retros row after the stopped tree's close came due = %+v (found %t), want the retro still open", row, found)
	}
}
