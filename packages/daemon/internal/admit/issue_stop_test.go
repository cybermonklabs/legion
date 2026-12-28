package admit

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const stopOutside = "LEGION-6"

func beneathClaims() []ownerClaim {
	return []ownerClaim{
		{tree: ownerRoot, issue: ownerGrandchild, role: claim.RoleImplementer, session: "ses-grandchild-implementer", state: supervise.StateWorking, turn: true},
		{tree: ownerRoot, issue: ownerNephew, role: claim.RoleImplementer, session: "ses-nephew-implementer", state: supervise.StateWorking, turn: true},
	}
}

func stopTreeClaims() []ownerClaim {
	return append(treeClaims(), beneathClaims()...)
}

func outsideClaims() []ownerClaim {
	return []ownerClaim{
		{tree: stopOutside, issue: stopOutside, role: claim.RoleArchitect, session: "ses-outside-architect", state: supervise.StateWorking},
		{tree: stopOutside, issue: stopOutside, role: claim.RoleImplementer, session: "ses-outside-implementer", state: supervise.StateWorking, turn: true},
	}
}

func seedStopTree(t *testing.T, shape func(map[string]*record.Issue)) *ownerRig {
	t.Helper()
	rig := seedOwnerTree(t, shape)
	parent := ownerChild
	outside := record.Issue{Key: stopOutside, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: stopOutside, Tree: stopOutside, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "F", HandedOver: true, LastDispatchSeq: 1}
	index := len(slots(t, rig.pool))
	inTx(t, rig.pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		if err := seedPut(ctx, tx, records, outside); err != nil {
			t.Fatalf("put %s: %v", stopOutside, err)
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: stopOutside, Index: index, AdmittedAt: fixedNow}); err != nil {
			t.Fatalf("put the slot of %s: %v", stopOutside, err)
		}
		seedLifecycleTx(t, tx, stopOutside)
	})
	seedSessionClaims(t, rig.pool, beneathClaims()...)
	seedSessionClaims(t, rig.pool, outsideClaims()...)
	return rig
}

func (r *ownerRig) personMove(key, status string, labelled bool) {
	r.t.Helper()
	recorded := issue(r.t, r.pool, key)
	seq := recorded.LastDispatchSeq + 1
	r.applyEvent(fmt.Sprintf("%s-%d-%s-labelled-%t", key, seq, status, labelled), intake.DispatchIssue{Key: key, ResolvedRepo: recorded.Repo,
		Seq: seq, Type: "issue.updated", Status: status, Title: recorded.Title, Rank: recorded.Rank, Parent: deref(recorded.Parent),
		HandedOver: labelled, PersonActor: "smoke", StatusChanged: status != recorded.DispatchStatus})
}

type stopEnd struct {
	issue string
	role  claim.Role
	cuts  bool
}

func stopEnds(rows []effect) []stopEnd {
	var ends []stopEnd
	for _, row := range rows {
		if request, ok := row.payload.(record.SuperviseRequest); ok && request.Op == "end_session" {
			ends = append(ends, stopEnd{issue: row.issue, role: request.Role, cuts: request.CutsTurn})
		}
	}
	slices.SortFunc(ends, func(a, b stopEnd) int { return cmp.Or(cmp.Compare(a.issue, b.issue), cmp.Compare(a.role, b.role)) })
	return ends
}

func endsOf(ends []stopEnd, issue string) []stopEnd {
	return slices.DeleteFunc(slices.Clone(ends), func(end stopEnd) bool { return end.issue != issue })
}

func wantCutEnds(t *testing.T, ends []stopEnd, claims []ownerClaim, why string) {
	t.Helper()
	for _, c := range claims {
		if !slices.Contains(ends, stopEnd{issue: c.issue, role: c.role, cuts: true}) {
			t.Errorf("the ends %+v hold no end of the %s of %s that cuts its turn: %s", ends, c.role, c.issue, why)
		}
	}
}

func TestRemovingTheLegionLabelOfARunningRootStopsItsTreeAsTheBacklogDoes(t *testing.T) {
	t.Parallel()
	stop := func(status string, labelled bool) []stopEnd {
		rig := seedStopTree(t, nil)
		rig.personMove(ownerRoot, status, labelled)
		if root := issue(t, rig.pool, ownerRoot); !root.Lingers() || root.Phase != phase.Done {
			t.Fatalf("%s after the person's move to %s, labelled %t, stands at %s, linger %v; want its run left and its tree lingering",
				ownerRoot, status, labelled, root.Phase, root.LingerUntil)
		}
		return stopEnds(effects(t, rig.pool))
	}
	backlog := stop("backlog", true)
	wantCutEnds(t, backlog, stopTreeClaims(), "a move to the backlog ends every agent of the tree, or this comparison is of two moves that stop nothing")
	if unlabelled := stop("in_progress", false); !reflect.DeepEqual(unlabelled, backlog) {
		t.Fatalf("the removal of the legion label of %s ended %+v, want what its move to the backlog ended, %+v", ownerRoot, unlabelled, backlog)
	}
}

func TestAStillLabelledRunningIssueIsNotStopped(t *testing.T) {
	t.Parallel()
	rig := seedStopTree(t, nil)
	for _, key := range []string{ownerRoot, ownerChild} {
		recorded := issue(t, rig.pool, key)
		seq := recorded.LastDispatchSeq + 1
		rig.applyEvent(fmt.Sprintf("%s-%d-retitled", key, seq), intake.DispatchIssue{Key: key, ResolvedRepo: recorded.Repo, Seq: seq,
			Type: "issue.updated", Status: recorded.Status, Title: "retitled " + key, Rank: recorded.Rank, Parent: deref(recorded.Parent),
			HandedOver: recorded.HandedOver, PersonActor: "smoke"})
	}
	if ends := stopEnds(effects(t, rig.pool)); len(ends) != 0 {
		t.Fatalf("a person's edit of the labelled running root and of its child, which never carried the label, ended %+v; want nothing stopped", ends)
	}
	for _, key := range []string{ownerRoot, ownerChild} {
		if got := issue(t, rig.pool, key); got.Phase != phase.Implementing || got.Lingers() {
			t.Fatalf("%s after the edit stands at %s, linger %v; want it still implementing", key, got.Phase, got.LingerUntil)
		}
	}
}

func TestAStopHoldsAQueuedRootBeneathItUntilItsOwnMove(t *testing.T) {
	t.Parallel()
	const queued = "LEGION-7"
	rig := seedStopTree(t, nil)
	parent := ownerChild
	inTx(t, rig.pool, func(tx pgx.Tx) {
		if err := seedPut(context.Background(), tx, record.NewStore(), record.Issue{Key: queued, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Project: testProject, Title: queued, Tree: queued, Parent: &parent, Phase: phase.Admitted,
			Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "G", HandedOver: true, LastDispatchSeq: 1}); err != nil {
			t.Fatalf("put %s: %v", queued, err)
		}
	})
	slotted := func() bool {
		return slices.ContainsFunc(slots(t, rig.pool), func(slot record.Slot) bool { return slot.Issue == queued })
	}
	rig.personMove(ownerRoot, "backlog", true)
	stopped := issue(t, rig.pool, queued)
	if stopped.StoppedBy != ownerRoot || slotted() {
		t.Fatalf("premise: %s, a root waiting for its first slot beneath %s, has stopped_by %q and a slot %t after the backlog of %s; "+
			"want it stopped by %s and given no slot", queued, ownerChild, stopped.StoppedBy, slotted(), ownerRoot, ownerRoot)
	}
	if result, err := applyRankedFact(t, t.Context(), rig.pool, "outbox", "linger-expired",
		intake.LingerExpired{Issue: queued, Generation: stopped.Generation}, rig.engine, rig.admission); err != nil || result.Refusal != nil {
		t.Fatalf("expire the linger of %s: refusal %+v, error %v", queued, result.Refusal, err)
	}
	if got := issue(t, rig.pool, queued); got.StoppedBy != ownerRoot || got.Status != "todo" || slotted() {
		t.Fatalf("%s after its linger ended has stopped_by %q, status %s and a slot %t; want it held by the stop of %s, "+
			"with no slot and no status write, until a move of its own status", queued, got.StoppedBy, got.Status, slotted(), ownerRoot)
	}
	current := issue(t, rig.pool, queued)
	rig.applyEvent("retitled-while-stopped", intake.DispatchIssue{Key: queued, ResolvedRepo: current.Repo, Seq: current.LastDispatchSeq + 1,
		Type: "issue.updated", Status: "todo", Title: "Retitled without moving status", Rank: current.Rank, Parent: ownerChild,
		HandedOver: true, PersonActor: "smoke"})
	if got := issue(t, rig.pool, queued); got.StoppedBy != ownerRoot || slotted() {
		t.Fatalf("a title-only edit of %s left stopped_by=%q and slot=%t; want it held by %s with no slot", queued, got.StoppedBy, slotted(), ownerRoot)
	}
	rig.personMove(queued, "backlog", true)
	rig.personMove(queued, "todo", true)
	if got := issue(t, rig.pool, queued); got.StoppedBy != "" || got.Status != "in_progress" || !slotted() {
		t.Fatalf("control: %s after its own backlog and todo has stopped_by %q, status %s and a slot %t; want its stop ended and "+
			"it admitted to a slot", queued, got.StoppedBy, got.Status, slotted())
	}
}

func TestAStopReachesAnOpenIssueBeneathAClosedOneAndLeavesTheClosedOneUnmarked(t *testing.T) {
	t.Parallel()
	const (
		beneathClosed  = "LEGION-8"
		closedLeaf     = "LEGION-9"
		unshownOpen    = "LEGION-10"
		unshownDone    = "LEGION-11"
		mirrorReopened = "LEGION-12"
		mirrorClosed   = "LEGION-13"
		mirrorOlder    = "LEGION-14"
	)
	mirrorOf := func(t *testing.T, pool *pgxpool.Pool, keys ...string) map[string]record.DispatchIssueRow {
		t.Helper()
		rows := map[string]record.DispatchIssueRow{}
		inTx(t, pool, func(tx pgx.Tx) {
			read, err := record.NewStore().DispatchIssuesOf(context.Background(), tx, keys)
			if err != nil {
				t.Fatalf("read the mirror of %v: %v", keys, err)
			}
			for _, row := range read {
				rows[row.Key] = row
			}
		})
		return rows
	}
	for _, reopened := range []bool{false, true} {
		for _, stopped := range []string{ownerRoot, ownerChild} {
			t.Run(fmt.Sprintf("the stop of %s, the closed issue reopened to icebox: %t", stopped, reopened), func(t *testing.T) {
				t.Parallel()
				rig := seedStopTree(t, func(issues map[string]*record.Issue) {
					issues[beneathClosed] = ownedMember(beneathClosed, ownerGrandchild, "G", phase.Implementing, "in_progress")
					issues[closedLeaf] = ownedMember(closedLeaf, ownerChild, "H", phase.Verifying, "testing")
					issues[unshownOpen] = ownedMember(unshownOpen, ownerChild, "I", phase.Implementing, "in_progress")
					issues[unshownOpen].DispatchStatus = ""
					issues[unshownDone] = ownedMember(unshownDone, ownerChild, "J", phase.Done, record.DoneStatus)
					issues[unshownDone].DispatchStatus = ""
					issues[mirrorReopened] = ownedMember(mirrorReopened, ownerChild, "K", phase.Done, record.DoneStatus)
					issues[mirrorClosed] = ownedMember(mirrorClosed, ownerChild, "L", phase.Implementing, "in_progress")
					issues[mirrorOlder] = ownedMember(mirrorOlder, ownerChild, "M", phase.Implementing, "in_progress")
					issues[mirrorOlder].LastDispatchSeq = 3
				})
				ticked := []string{mirrorReopened, mirrorClosed, mirrorOlder}
				rows := map[string]record.Issue{}
				for _, key := range ticked {
					rows[key] = issue(t, rig.pool, key)
				}
				observed := []intake.IssueStatus{
					{Key: mirrorReopened, Project: testProject, Status: "icebox", Seq: 2, Parent: ownerChild},
					{Key: mirrorClosed, Project: testProject, Status: record.DoneStatus, Seq: 2, Parent: ownerChild},
					{Key: mirrorOlder, Project: testProject, Status: record.DoneStatus, Seq: 2, Parent: ownerChild},
				}
				applyAsTheDaemon(t, rig.pool, rig.admission, "controller", "tick-rereads", intake.ControllerTick{Observed: observed}, rig.engine)
				mirrored := mirrorOf(t, rig.pool, ticked...)
				for _, seen := range observed {
					row, was, now := mirrored[seen.Key], rows[seen.Key], issue(t, rig.pool, seen.Key)
					if row.Status != seen.Status || row.Seq != seen.Seq {
						t.Fatalf("premise: the mirror of %s after the controller's tick holds %q at %d; want the tick's %q at %d", seen.Key, row.Status, row.Seq, seen.Status, seen.Seq)
					}
					if now.Status != was.Status || now.Phase != was.Phase || now.DispatchStatus != was.DispatchStatus || now.LastDispatchSeq != was.LastDispatchSeq {
						t.Fatalf("premise: the record of %s after the controller's tick stands at %s/%s, Dispatch's %q at %d; want it as before the tick, %s/%s, Dispatch's %q at %d",
							seen.Key, now.Phase, now.Status, now.DispatchStatus, now.LastDispatchSeq, was.Phase, was.Status, was.DispatchStatus, was.LastDispatchSeq)
					}
				}
				closed := issue(t, rig.pool, ownerGrandchild)
				rig.applyEvent("closed-by-a-person", intake.DispatchIssue{Key: ownerGrandchild, ResolvedRepo: closed.Repo, Seq: closed.LastDispatchSeq + 1,
					Type: "issue.closed", Status: record.DoneStatus, Title: closed.Title, Rank: closed.Rank, Parent: ownerChild, PersonActor: "smoke", StatusChanged: true})
				if got, open := issue(t, rig.pool, ownerGrandchild), issue(t, rig.pool, beneathClosed); got.Status != record.DoneStatus || got.StoppedBy != "" ||
					!record.InWorkflow(open) {
					t.Fatalf("premise: %s after its person's done stands at %s/%s stopped by %q, and %s beneath it at %s/%s; "+
						"want the first closed with no stop and the second at work", ownerGrandchild, got.Phase, got.Status, got.StoppedBy, beneathClosed, open.Phase, open.Status)
				}
				if reopened {
					rig.personMove(ownerGrandchild, "icebox", false)
					if got := issue(t, rig.pool, ownerGrandchild); got.Status != record.DoneStatus || got.DispatchStatus != "icebox" || got.StoppedBy != "" {
						t.Fatalf("premise: %s after its person's icebox stands at %s, Dispatch's %s, stopped by %q; want it done here and icebox in Dispatch",
							ownerGrandchild, got.Status, got.DispatchStatus, got.StoppedBy)
					}
				}
				leaf := issue(t, rig.pool, closedLeaf)
				rig.applyEvent("closed-by-the-controller", intake.DispatchIssue{Key: closedLeaf, ResolvedRepo: leaf.Repo, Seq: leaf.LastDispatchSeq + 1,
					Type: "issue.closed", Status: record.DoneStatus, Title: leaf.Title, Rank: leaf.Rank, Parent: ownerChild, ActorSession: "ses-controller",
					StatusRole: claim.RoleController, StatusChanged: true})
				if got := issue(t, rig.pool, closedLeaf); got.Phase != phase.Verifying || got.Status != "testing" || got.DispatchStatus != record.DoneStatus {
					t.Fatalf("premise: %s after the controller's own done stands at %s/%s, Dispatch's %s; want it verifying here and done in Dispatch",
						closedLeaf, got.Phase, got.Status, got.DispatchStatus)
				}
				rig.personMove(stopped, "backlog", stopped == ownerRoot)
				want := map[string]string{beneathClosed: stopped, ownerGrandchild: "", closedLeaf: "", unshownOpen: stopped, unshownDone: "",
					mirrorReopened: stopped, mirrorClosed: "", mirrorOlder: stopped}
				if reopened {
					want[ownerGrandchild] = stopped
				}
				mirrored = mirrorOf(t, rig.pool, slices.Sorted(maps.Keys(want))...)
				for _, key := range slices.Sorted(maps.Keys(want)) {
					if got := issue(t, rig.pool, key); got.StoppedBy != want[key] {
						t.Errorf("%s, at %s here, %q in Dispatch at %d and %q in the mirror at %d, is stopped by %q after the person's backlog of %s; want %q",
							key, got.Status, got.DispatchStatus, got.LastDispatchSeq, mirrored[key].Status, mirrored[key].Seq, got.StoppedBy, stopped, want[key])
					}
				}
			})
		}
	}
}

func TestAStopFromAnotherProjectHoldsAMemberItsArchitectParkedWithoutASecondLeaveUntilItsOwnTodo(t *testing.T) {
	t.Parallel()
	rig := seedStopTree(t, nil)
	rig.write(ownerGrandchild, "backlog", childArchitect)
	parked := issue(t, rig.pool, ownerGrandchild)
	if parked.Phase != phase.Done || parked.Status != "backlog" || parked.StoppedBy != "" {
		t.Fatalf("premise: %s after its owning architect's backlog stands at %s/%s stopped by %q; want it parked at done in backlog with no stop",
			ownerGrandchild, parked.Phase, parked.Status, parked.StoppedBy)
	}
	notices := func() int {
		count := 0
		for _, row := range effects(t, rig.pool) {
			if notice, ok := row.payload.(record.Notice); ok && row.issue == ownerGrandchild && notice.Kind == "child-status" {
				count++
			}
		}
		return count
	}
	left := notices()
	if result, err := applyRankedFact(t, t.Context(), rig.pool, "dispatch", "stop-of-another-project",
		intake.StopReached{Issue: ownerGrandchild, By: "OTHER-1", Cause: record.StopBacklog, BySeq: 3}, rig.engine, rig.admission); err != nil || result.Refusal != nil {
		t.Fatalf("deliver the stop of OTHER-1 to %s: refusal %+v, error %v", ownerGrandchild, result.Refusal, err)
	}
	if got := issue(t, rig.pool, ownerGrandchild); got.StoppedBy != "OTHER-1" || got.Phase != phase.Done || got.Status != "backlog" || notices() != left {
		t.Fatalf("%s after the stop of OTHER-1 stands at %s/%s stopped by %q with %d notices of its leave; want it held by OTHER-1 where its architect "+
			"parked it, with the %d notices of that one leave", ownerGrandchild, got.Phase, got.Status, got.StoppedBy, notices(), left)
	}
	rig.write(ownerGrandchild, "todo", childArchitect)
	if got := issue(t, rig.pool, ownerGrandchild); got.StoppedBy != "OTHER-1" || got.Phase != phase.Done {
		t.Fatalf("%s after its architect's todo stands at %s stopped by %q; want it still held by OTHER-1", ownerGrandchild, got.Phase, got.StoppedBy)
	}
	rig.personMove(ownerGrandchild, "backlog", false)
	if got := issue(t, rig.pool, ownerGrandchild); got.StoppedBy != "OTHER-1" {
		t.Fatalf("%s after its person's backlog is stopped by %q; want it still held by OTHER-1", ownerGrandchild, got.StoppedBy)
	}
	rig.personMove(ownerGrandchild, "todo", false)
	if got := issue(t, rig.pool, ownerGrandchild); got.StoppedBy != "" || got.Phase == phase.Done {
		t.Fatalf("%s after its own person's todo stands at %s stopped by %q; want it back in the workflow with no stop", ownerGrandchild, got.Phase, got.StoppedBy)
	}
}

func TestAListedTodoIsRecordedWithoutStartingAndDoesNotSpendThePersonsMove(t *testing.T) {
	t.Parallel()
	type listing struct {
		past  int64
		mover bool
	}
	for _, tc := range []struct {
		name     string
		listings []listing
		retitled bool
	}{
		{name: "control: no listing, the todo then a retitle", retitled: true},
		{name: "a listing at the todo's own sequence", listings: []listing{{}}},
		{name: "a listing at a later retitle's sequence", listings: []listing{{past: 1, mover: true}}, retitled: true},
		{name: "a second listing before the events", listings: []listing{{past: 1, mover: true}, {past: 1}}, retitled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := seedStopTree(t, nil)
			rig.mirrored = true
			rig.personMove(ownerRoot, "backlog", true)
			stopped := issue(t, rig.pool, ownerRoot)
			if stopped.StoppedBy != ownerRoot || stopped.Phase != phase.Done {
				t.Fatalf("after the person's backlog, root is at %s stopped by %q; want its run stopped", stopped.Phase, stopped.StoppedBy)
			}
			seq := stopped.LastDispatchSeq + 1
			beforeStarts := len(startsOf(t, rig.pool, ownerRoot))
			for _, l := range tc.listings {
				listed := intake.ListedIssue(dispatch.IssueSummary{Key: ownerRoot, Title: stopped.Title, Status: "todo", Rank: stopped.Rank,
					HandedOver: true, LastSeq: seq + l.past, ResolvedRepo: stopped.Repo})
				if l.mover {
					listed.StatusMoveSeq, listed.PersonActor = seq, "smoke"
				}
				reconcileListed(t, rig.pool, rig.admission, []intake.DispatchIssue{listed}, 1, 1, true)
			}
			if len(tc.listings) > 0 {
				listed := issue(t, rig.pool, ownerRoot)
				if listed.DispatchStatus != "todo" || listed.LastDispatchSeq != seq {
					t.Errorf("the listing left Dispatch showing %s at %d, want todo at the todo's own %d", listed.DispatchStatus, listed.LastDispatchSeq, seq)
				}
				if listed.Status != stopped.Status || listed.Phase != stopped.Phase || listed.Generation != stopped.Generation ||
					listed.StoppedBy != ownerRoot || len(startsOf(t, rig.pool, ownerRoot)) != beforeStarts {
					t.Fatalf("the listing moved %s to %s/%s generation %d stopped by %q; want the stopped run unchanged and no new start",
						ownerRoot, listed.Phase, listed.Status, listed.Generation, listed.StoppedBy)
				}
			}
			rig.applyEvent("the-persons-todo", intake.DispatchIssue{Key: ownerRoot, Seq: seq, Type: "issue.updated", Status: "todo",
				Title: stopped.Title, Rank: stopped.Rank, HandedOver: true, ResolvedRepo: stopped.Repo, PersonActor: "smoke", StatusChanged: true})
			if tc.retitled {
				rig.applyEvent("a-retitle", intake.DispatchIssue{Key: ownerRoot, Seq: seq + 1, Type: "issue.updated", Status: "todo",
					Title: "Retitled", Rank: stopped.Rank, HandedOver: true, ResolvedRepo: stopped.Repo, PersonActor: "smoke"})
			}
			if got := issue(t, rig.pool, ownerRoot); got.StoppedBy != "" || got.Generation != stopped.Generation+1 {
				t.Fatalf("the person's todo at %d left generation %d stopped by %q; want generation %d with no stop",
					seq, got.Generation, got.StoppedBy, stopped.Generation+1)
			}
		})
	}
}

func TestAControllersOwnTodoAtAListedTodosSequenceResumesAStoppedChildOnceAndNoRoot(t *testing.T) {
	t.Parallel()
	for _, key := range []string{ownerChild, ownerRoot} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			rig := seedStopTree(t, nil)
			rig.mirrored = true
			rig.personMove(ownerRoot, "backlog", true)
			stopped := issue(t, rig.pool, key)
			seq := stopped.LastDispatchSeq + 1
			reconcileListed(t, rig.pool, rig.admission, []intake.DispatchIssue{intake.ListedIssue(dispatch.IssueSummary{Key: key, Title: stopped.Title,
				Status: "todo", Rank: stopped.Rank, Parent: stopped.Parent, HandedOver: stopped.HandedOver, LastSeq: seq, ResolvedRepo: stopped.Repo})}, 1, 1, true)
			if listed := issue(t, rig.pool, key); listed.StoppedBy != ownerRoot || listed.DispatchStatus != "todo" || listed.LastDispatchSeq != seq {
				t.Fatalf("premise: the listing left %s showing %s at %d stopped by %q; want todo at %d recorded with the stop of %s kept",
					key, listed.DispatchStatus, listed.LastDispatchSeq, listed.StoppedBy, seq, ownerRoot)
			}
			move := intake.DispatchIssue{Key: key, Seq: seq, Type: "issue.updated", Status: "todo", Title: stopped.Title, Rank: stopped.Rank,
				Parent: deref(stopped.Parent), HandedOver: stopped.HandedOver, ResolvedRepo: stopped.Repo, ActorSession: "ses-controller",
				StatusRole: claim.RoleController, StatusChanged: true}
			rig.applyEvent("the-controllers-todo", move)
			once := issue(t, rig.pool, key)
			starts := len(startsOf(t, rig.pool, key))
			rig.applyEvent("the-controllers-todo-under-another-envelope", move)
			got := issue(t, rig.pool, key)
			if key == ownerRoot {
				if got.StoppedBy != ownerRoot || got.Generation != stopped.Generation {
					t.Fatalf("the controller's own todo of the stopped root left it at generation %d stopped by %q; want the stop of %s kept at generation %d",
						got.Generation, got.StoppedBy, ownerRoot, stopped.Generation)
				}
				return
			}
			if once.StoppedBy != "" {
				t.Fatalf("the controller's own todo at the listed todo's sequence %d left %s stopped by %q; want its stop cleared", seq, key, once.StoppedBy)
			}
			if got.StoppedBy != "" || got.Generation != once.Generation || got.Phase != once.Phase || len(startsOf(t, rig.pool, key)) != starts {
				t.Fatalf("the second delivery of the controller's todo moved %s from %s generation %d with %d starts to %s generation %d with %d starts, stopped by %q; "+
					"want it resumed once", key, once.Phase, once.Generation, starts, got.Phase, got.Generation, len(startsOf(t, rig.pool, key)), got.StoppedBy)
			}
		})
	}
}

func TestAnAlreadyAppliedTodoCannotClearALaterAncestorsStop(t *testing.T) {
	t.Parallel()
	rig := seedStopTree(t, nil)
	rig.mirrored = true
	child := issue(t, rig.pool, ownerChild)
	move := intake.DispatchIssue{Key: ownerChild, Seq: child.LastDispatchSeq + 1, Type: "issue.updated", Status: "todo",
		Title: child.Title, Rank: child.Rank, Parent: ownerRoot, HandedOver: child.HandedOver, ResolvedRepo: child.Repo,
		PersonActor: "smoke", StatusChanged: true}
	rig.applyEvent("the-childs-todo", move)
	if got := issue(t, rig.pool, ownerChild); got.LastDispatchSeq != move.Seq || got.DispatchStatus != move.Status {
		t.Fatalf("premise: the child's first todo left Dispatch showing %s at %d, want todo at %d", got.DispatchStatus, got.LastDispatchSeq, move.Seq)
	}
	rig.personMove(ownerRoot, "backlog", true)
	stopped := issue(t, rig.pool, ownerChild)
	if stopped.StoppedBy != ownerRoot || stopped.LastDispatchSeq != move.Seq || stopped.DispatchStatus != move.Status {
		t.Fatalf("premise: the later ancestor stop left stopped_by=%q and Dispatch %s at %d, want its ancestor stop and the same todo",
			stopped.StoppedBy, stopped.DispatchStatus, stopped.LastDispatchSeq)
	}
	before := len(startsOf(t, rig.pool, ownerChild))
	rig.applyEvent("redelivery-with-a-different-envelope", move)
	if got := issue(t, rig.pool, ownerChild); got.StoppedBy != ownerRoot || got.Generation != stopped.Generation ||
		got.Phase != stopped.Phase || len(startsOf(t, rig.pool, ownerChild)) != before {
		t.Fatalf("redelivering the older todo left %s generation %d at %s stopped by %q, want the later ancestor stop and no new start",
			ownerChild, got.Generation, got.Phase, got.StoppedBy)
	}
}

func (r *ownerRig) moveBy(key, status string, labelled bool, by string) {
	r.t.Helper()
	recorded := issue(r.t, r.pool, key)
	seq := recorded.LastDispatchSeq + 1
	fact := intake.DispatchIssue{Key: key, ResolvedRepo: recorded.Repo, Seq: seq, Type: "issue.updated", Status: status, Title: recorded.Title,
		Rank: recorded.Rank, Parent: deref(recorded.Parent), HandedOver: labelled}
	if status == record.DoneStatus {
		fact.Type = "issue.closed"
	}
	switch by {
	case "person":
		fact.PersonActor, fact.StatusChanged = "smoke", status != recorded.DispatchStatus
	case "controller":
		fact.DaemonActor, fact.StatusMoveSeq, fact.Requester = true, seq, claim.RoleController
	case "agent session":
		fact.ActorSession = "ses-other-tree-architect"
	default:
		r.t.Fatalf("no mover %q", by)
	}
	r.applyEvent(fmt.Sprintf("%s-%d-%s-by-%s", key, seq, status, by), fact)
}

func TestARootsResumeStartsNoDescendantAndAChildsOwnTodoResumesIt(t *testing.T) {
	t.Parallel()
	rig := seedStopTree(t, nil)
	rig.personMove(ownerRoot, "backlog", true)
	rig.personMove(ownerRoot, "todo", true)
	settleOwedPasses(t, rig.pool, rig.admission)
	if root := issue(t, rig.pool, ownerRoot); root.Lingers() || root.Generation != 2 {
		t.Fatalf("%s after the person's todo stands at %s, generation %d, linger %v; want it re-admitted at generation 2", ownerRoot, root.Phase, root.Generation, root.LingerUntil)
	}
	for _, key := range []string{ownerChild, ownerGrandchild, ownerSibling, ownerNephew} {
		if got := issue(t, rig.pool, key); got.Phase != phase.Done || got.StoppedBy != ownerRoot {
			t.Errorf("%s after its root's resume stands at %s, stopped by %q; want done, stopped by %s", key, got.Phase, got.StoppedBy, ownerRoot)
		}
		if starts := startsOf(t, rig.pool, key); len(starts) != 0 {
			t.Errorf("the starts of %s after its root's resume = %+v, want none", key, starts)
		}
	}
	rig.personMove(ownerChild, "backlog", false)
	rig.personMove(ownerChild, "in_progress", false)
	if got := issue(t, rig.pool, ownerChild); got.Phase != phase.Done || got.StoppedBy != ownerRoot || got.DispatchStatus != "in_progress" {
		t.Fatalf("%s after a person's display move: %s/%s, stopped by %q; want a stopped run with Dispatch showing in_progress",
			ownerChild, got.Phase, got.DispatchStatus, got.StoppedBy)
	}
	if starts := startsOf(t, rig.pool, ownerChild); len(starts) != 0 {
		t.Fatalf("%s queued starts after the display move: %+v", ownerChild, starts)
	}
	before := issue(t, rig.pool, ownerChild)
	rig.personMove(ownerChild, "todo", false)
	if got := issue(t, rig.pool, ownerChild); got.Phase == phase.Done || got.Generation != before.Generation+1 || got.Tree != ownerRoot {
		t.Fatalf("%s after a person's todo stands at %s, generation %d, tree %s; want it re-entered in %s at generation %d",
			ownerChild, got.Phase, got.Generation, got.Tree, ownerRoot, before.Generation+1)
	}
	if got := issue(t, rig.pool, ownerGrandchild); got.Phase != phase.Done {
		t.Fatalf("%s after its parent's own todo stands at %s, want it still stopped until its own todo", ownerGrandchild, got.Phase)
	}
}

func TestAResumedRootWorksOnAndCannotCloseWhileItsStoppedChildIsOpen(t *testing.T) {
	t.Parallel()
	rig := seedStopTree(t, nil)
	rig.mirrored = true
	for key, parent := range map[string]string{ownerChild: ownerRoot, ownerSibling: ownerRoot, ownerGrandchild: ownerChild, ownerNephew: ownerSibling} {
		seedMirrorChild(t, rig.pool, key, "in_progress", parent)
	}
	rig.personMove(ownerRoot, "backlog", true)
	rig.personMove(ownerRoot, "todo", true)
	settleOwedPasses(t, rig.pool, rig.admission)
	stillStopped := func(when string, keys ...string) {
		t.Helper()
		for _, key := range keys {
			if got := issue(t, rig.pool, key); got.Phase != phase.Done || got.StoppedBy != ownerRoot || got.DispatchStatus != "in_progress" {
				t.Fatalf("%s %s: %s, stopped by %q, Dispatch %s; want done, stopped by %s, open in Dispatch",
					key, when, got.Phase, got.StoppedBy, got.DispatchStatus, ownerRoot)
			}
			if starts := startsOf(t, rig.pool, key); len(starts) != 0 {
				t.Fatalf("the starts of %s %s = %+v, want none", key, when, starts)
			}
		}
	}
	stillStopped("after its root's resume", ownerChild, ownerSibling, ownerGrandchild)
	root := issue(t, rig.pool, ownerRoot)
	if starts := startsOf(t, rig.pool, ownerRoot); root.Phase != phase.Admitted || !holdsSlot(t, rig.pool, ownerRoot) ||
		len(starts) != 1 || starts[0].role != claim.RoleArchitect || !starts[0].claimable {
		t.Fatalf("%s after its resume stands at %s, holding a slot %t, starts %+v; want its architect at work on its slot",
			ownerRoot, root.Phase, holdsSlot(t, rig.pool, ownerRoot), starts)
	}

	closeFact := intake.CloseRoot{Issue: ownerRoot, Reason: "moot"}
	closed, err := applyRankedFact(t, t.Context(), rig.pool, "api", "close-over-stopped", closeFact, rig.admission.engine, rig.admission)
	if err != nil || closed.Refusal != nil {
		t.Fatalf("queue the verified close of %s: %+v, %v", ownerRoot, closed, err)
	}
	writes := payloadsOf[record.StatusWrite](rowsOf(t, rig.pool, ownerRoot))
	if !slices.ContainsFunc(writes, func(write record.StatusWrite) bool {
		return write.Kind == record.CloseStatusRow && write.Status == record.DoneStatus &&
			write.ObservedStatus == root.DispatchStatus && write.CloseGeneration == root.Generation
	}) {
		t.Fatalf("the close of %s queued %+v, want a verified close request at generation %d", ownerRoot, writes, root.Generation)
	}
	if got := issue(t, rig.pool, ownerRoot); got.Phase != phase.Admitted || got.Lingers() || got.DispatchStatus == record.DoneStatus {
		t.Fatalf("%s changed before Dispatch verified its close: %+v", ownerRoot, got)
	}

	for _, step := range []struct {
		id   string
		fact intake.Fact
	}{
		{id: "root-register", fact: intake.GateRegistered{Issue: ownerRoot, ArtifactID: "artifact-root", Version: 1}},
		{id: "root-approved", fact: intake.DispatchArtifact{Key: ownerRoot, ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved, Version: 1, Actor: alice}},
	} {
		if result, err := applyRankedFact(t, context.Background(), rig.pool, "api", step.id, step.fact, rig.admission.engine, rig.admission); err != nil || result.Refusal != nil {
			t.Fatalf("%s = %+v, %v", step.id, result.Refusal, err)
		}
	}
	settleOwedPasses(t, rig.pool, rig.admission)
	root = issue(t, rig.pool, ownerRoot)
	planner := slices.IndexFunc(startsOf(t, rig.pool, ownerRoot), func(start midPhaseStart) bool {
		return start.role == claim.RolePlanner && start.claimable
	})
	if root.Phase != phase.Planning || planner < 0 || !holdsSlot(t, rig.pool, ownerRoot) || len(childrenFirstNotices(t, rig.pool, ownerRoot)) != 0 {
		t.Fatalf("%s once its gate opened stands at %s, holding a slot %t, starts %+v, children-first notices %+v; want its planner at work: "+
			"a stopped child does not hold its parent's work", ownerRoot, root.Phase, holdsSlot(t, rig.pool, ownerRoot),
			startsOf(t, rig.pool, ownerRoot), childrenFirstNotices(t, rig.pool, ownerRoot))
	}
	stillStopped("while its root works", ownerChild, ownerSibling, ownerGrandchild)

	rig.personMove(ownerChild, "backlog", false)
	rig.personMove(ownerChild, "todo", false)
	settleOwedPasses(t, rig.pool, rig.admission)
	rig.admitReadChild(ownerChild)
	child := issue(t, rig.pool, ownerChild)
	childPlanner := slices.IndexFunc(startsOf(t, rig.pool, ownerChild), func(start midPhaseStart) bool {
		return start.role == claim.RolePlanner && start.claimable
	})
	if child.StoppedBy != "" || child.Generation != 2 || child.Phase != phase.Planning || childPlanner < 0 || !holdsSlot(t, rig.pool, ownerChild) {
		t.Fatalf("%s after its person's todo: %s at generation %d, stopped by %q, holding a slot %t, starts %+v; "+
			"want it admitted at generation 2 with its planner at work, as any child", ownerChild, child.Phase, child.Generation,
			child.StoppedBy, holdsSlot(t, rig.pool, ownerChild), startsOf(t, rig.pool, ownerChild))
	}
	stillStopped("after its parent's own todo", ownerGrandchild, ownerSibling)
}

func TestARootsResumeAndAStaleWakeReenterNoStoppedMember(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		at    phase.Phase
		shown string
	}{
		{name: "a child released to todo that waits at admitted", at: phase.Admitted, shown: "todo"},
		{name: "a child at work whose Dispatch status still shows todo", at: phase.Implementing, shown: "todo"},
		{name: "a child moved to todo before the stop that waits for its tree to run again", at: phase.Done, shown: "todo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := seedStopTree(t, func(issues map[string]*record.Issue) {
				issues[ownerChild].Phase, issues[ownerChild].Status, issues[ownerChild].DispatchStatus = tc.at, tc.shown, tc.shown
			})
			before := issue(t, rig.pool, ownerChild)
			rig.personMove(ownerRoot, "backlog", true)
			stopped := issue(t, rig.pool, ownerChild)
			if stopped.Phase != phase.Done || stopped.StoppedBy != ownerRoot {
				t.Fatalf("premise: %s after its root's backlog stands at %s, stopped by %q; want done, stopped by %s",
					ownerChild, stopped.Phase, stopped.StoppedBy, ownerRoot)
			}
			var wake record.LingerClose
			for _, row := range rowsOf(t, rig.pool, ownerRoot) {
				if closing, ok := row.payload.(record.LingerClose); ok {
					wake = closing
				}
			}
			if root := issue(t, rig.pool, ownerRoot); !root.Lingers() || wake.Generation != root.Generation {
				t.Fatalf("premise: the stop left the root at generation %d with linger %v and queued wake %+v",
					root.Generation, root.LingerUntil, wake)
			}
			rig.personMove(ownerRoot, "todo", true)
			settleOwedPasses(t, rig.pool, rig.admission)
			if root := issue(t, rig.pool, ownerRoot); root.Lingers() || root.Generation != 2 {
				t.Fatalf("premise: %s after the person's todo stands at %s, generation %d, linger %v; want it re-admitted", ownerRoot, root.Phase,
					root.Generation, root.LingerUntil)
			}
			wantStopped := func(after string) {
				t.Helper()
				got := issue(t, rig.pool, ownerChild)
				if got.Phase != phase.Done || got.Generation != before.Generation || got.StoppedBy != ownerRoot {
					t.Fatalf("%s re-entered %s: it stands at %s, generation %d, stopped by %q; want done at generation %d, stopped by %s",
						after, ownerChild, got.Phase, got.Generation, got.StoppedBy, before.Generation, ownerRoot)
				}
				if starts := startsOf(t, rig.pool, ownerChild); len(starts) != 0 {
					t.Fatalf("the starts of %s after %s = %+v, want none", ownerChild, after, starts)
				}
			}
			wantStopped("the root's resume")
			if result, err := applyRankedFact(t, t.Context(), rig.pool, "outbox", workflow.LingerEventID(ownerRoot, wake.Generation),
				intake.LingerExpired{Issue: ownerRoot, Generation: wake.Generation, RetrosEnded: wake.RetrosEnded},
				rig.engine, rig.admission); err != nil || result.Refusal != nil {
				t.Fatalf("deliver the old run's queued linger wake: refusal %+v, error %v", result.Refusal, err)
			}
			wantStopped("the old run's queued linger wake")
			rig.personMove(ownerChild, "in_progress", false)
			wantStopped("a display move of the child")
			rig.personMove(ownerChild, "todo", false)
			if got := issue(t, rig.pool, ownerChild); got.Phase == phase.Done || got.Generation != before.Generation+1 || got.StoppedBy != "" {
				t.Fatalf("%s after its own todo stands at %s, generation %d, stopped by %q; want re-entry at generation %d with no stop",
					ownerChild, got.Phase, got.Generation, got.StoppedBy, before.Generation+1)
			}
		})
	}
}

func TestAChildsOwnTodoDuringItsRootsStopReentersItAtTheRootsResume(t *testing.T) {
	t.Parallel()
	for _, by := range []string{"person", "controller"} {
		t.Run(by, func(t *testing.T) {
			t.Parallel()
			rig := seedStopTree(t, nil)
			var mu sync.Mutex
			var rereads []string
			rig.admission.engine = workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGate("").Steps(), Clock: func() time.Time { return fixedNow }, RereadIssue: func(key string) {
					mu.Lock()
					defer mu.Unlock()
					rereads = append(rereads, key)
				}}, nil, workflowtest.Core)
			rig.personMove(ownerRoot, "backlog", true)
			before := issue(t, rig.pool, ownerChild)
			rig.moveBy(ownerChild, "todo", false, by)
			moved := issue(t, rig.pool, ownerChild)
			rig.personMove(ownerRoot, "todo", true)
			settleOwedPasses(t, rig.pool, rig.admission)
			if got := issue(t, rig.pool, ownerChild); got.Phase != phase.Done || got.Generation != before.Generation || got.TodoMoveSeq != 0 {
				t.Fatalf("%s after a %s's todo during its root's stop and the root's resume stands at %s, generation %d, move %d; want it left at done, "+
					"generation %d, with no move: the move its record held may come from before the stop", ownerChild, by, got.Phase, got.Generation,
					got.TodoMoveSeq, before.Generation)
			}
			mu.Lock()
			asked := 0
			for _, key := range rereads {
				if key == ownerChild {
					asked++
				}
			}
			mu.Unlock()
			if asked != 1 {
				t.Fatalf("re-reads of %s asked at its root's resume = %d (all: %v), want 1", ownerChild, asked, rereads)
			}
			parent := ownerRoot
			read := dispatch.IssueSummary{Key: ownerChild, ResolvedRepo: moved.Repo, Title: moved.Title, Status: "todo", Parent: &parent,
				Rank: moved.Rank, HandedOver: moved.HandedOver, LastSeq: moved.LastDispatchSeq}
			reconcileListed(t, rig.pool, rig.admission, []intake.DispatchIssue{provenListing(read, moved.LastDispatchSeq)}, 10, 10, true)
			if got := issue(t, rig.pool, ownerChild); got.Phase == phase.Done || got.Generation != before.Generation+1 {
				t.Fatalf("%s after the re-read that proves its todo at %d stands at %s, generation %d; want it re-entered at generation %d",
					ownerChild, moved.LastDispatchSeq, got.Phase, got.Generation, before.Generation+1)
			}
			if got := issue(t, rig.pool, ownerGrandchild); got.Phase != phase.Done {
				t.Fatalf("%s, which had no todo of its own, stands at %s after its root's resume, want it still stopped", ownerGrandchild, got.Phase)
			}
		})
	}
}

func TestAMemberANonRootStopLeftAtAdmittedIsNotReenteredWhenItsDoneRootRunsAgain(t *testing.T) {
	t.Parallel()
	const grandchild = "LEGION-306"
	pool := migratedPool(t)
	admission, _ := readmittedAdmission(t, 1)
	runningTree(t, pool, false)
	parent := rmImplementing
	putIssue(t, pool, record.Issue{Key: grandchild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: grandchild, Tree: rmRoot, Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B6",
		LastDispatchSeq: 1})
	apply(t, pool, admission, "parent-backlog", intake.DispatchIssue{Key: rmImplementing, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "backlog", Title: rmImplementing, Parent: rmRoot, Rank: rmImplementing, PersonActor: "smoke", StatusChanged: true}, admission.engine)
	if got := issue(t, pool, grandchild); got.Phase != phase.Done || got.StoppedBy != rmImplementing {
		t.Fatalf("premise: %s after its parent's backlog stands at %s, want stopped", grandchild, got.Phase)
	}
	apply(t, pool, admission, "root-done", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed",
		Status: record.DoneStatus, Title: "root", Rank: "B", HandedOver: handed, PersonActor: "smoke"}, admission.engine)
	apply(t, pool, admission, "root-todo", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "todo", Title: "root", Rank: "B", HandedOver: handed, PersonActor: "smoke", StatusChanged: true}, admission.engine)
	apply(t, pool, admission, "active-done", intake.DispatchIssue{Key: rmActive, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: record.DoneStatus, Title: rmActive, Rank: "A"}, admission.engine)
	if root := issue(t, pool, rmRoot); root.Phase == phase.Done || !holdsSlot(t, pool, rmRoot) {
		t.Fatalf("premise: %s after its todo stands at %s, generation %d, slots %#v; want the reopened root promoted, so its owed members can return",
			rmRoot, root.Phase, root.Generation, slots(t, pool))
	}
	if got := issue(t, pool, grandchild); got.Phase != phase.Done || got.Generation != 1 || got.StoppedBy != rmImplementing {
		t.Fatalf("%s after its done root ran again stands at %s, generation %d, stopped by %q; want it still held by %s at generation 1",
			grandchild, got.Phase, got.Generation, got.StoppedBy, rmImplementing)
	}
	if starts := startsOf(t, pool, grandchild); len(starts) != 0 {
		t.Fatalf("the starts of %s after its done root ran again = %+v, want none", grandchild, starts)
	}
}

func TestAStoppedRootNeedsAnAuthorizedTodoEvenAfterSpecApproval(t *testing.T) {
	t.Parallel()
	rig := seedStopTree(t, nil)
	rig.personMove(ownerRoot, "backlog", true)
	inTx(t, rig.pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutGate(t.Context(), tx, record.DesignGate{Issue: ownerRoot, ArtifactID: "artifact-root", LatestVersion: 3,
			ApprovedVersion: new(2)}); err != nil {
			t.Fatalf("put the gate: %v", err)
		}
	})
	before := issue(t, rig.pool, ownerRoot)
	view := &dispatch.Issue{Key: ownerRoot, Project: testProject, Title: before.Title, Status: "backlog", Labels: []string{dispatch.LegionLabel},
		HandedOver: true, PrimaryArtifactID: "artifact-root"}
	approval := record.EventMark{Seq: before.LastDispatchSeq + 1, At: fixedNow}
	applyFact(t, rig.pool, rig.admission, "approved", intake.DispatchArtifact{Key: ownerRoot, ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved,
		Version: 3, Mark: approval, Actor: alice, Issue: view})
	wantWrite := record.PersonHandoverStatusWrite("todo", "backlog")
	wantWrite.ApprovalSeq = approval.Seq
	var handover bool
	for _, row := range effects(t, rig.pool) {
		if write, ok := row.payload.(record.StatusWrite); ok && row.issue == ownerRoot {
			handover = handover || reflect.DeepEqual(write, wantWrite)
		}
	}
	if !handover {
		t.Fatalf("approval of %s's primary spec queued no todo naming its event sequence %d", ownerRoot, approval.Seq)
	}
	rig.applyEvent("unowned-todo", intake.DispatchIssue{Key: ownerRoot, ResolvedRepo: before.Repo, Seq: before.LastDispatchSeq + 2, Type: "issue.updated",
		Status: "todo", Title: before.Title, Rank: before.Rank, HandedOver: true, DaemonActor: true, StatusChanged: true})
	settleOwedPasses(t, rig.pool, rig.admission)
	if root := issue(t, rig.pool, ownerRoot); !root.Lingers() || root.Generation != before.Generation || root.StoppedBy != ownerRoot {
		t.Fatalf("%s after a daemon todo stands at %s, generation %d, linger %v, stopped by %q; want the same stopped run",
			ownerRoot, root.Phase, root.Generation, root.LingerUntil, root.StoppedBy)
	}
	rig.personMove(ownerRoot, "backlog", true)
	rig.personMove(ownerRoot, "todo", true)
	settleOwedPasses(t, rig.pool, rig.admission)
	if root := issue(t, rig.pool, ownerRoot); root.Lingers() || root.Generation != before.Generation+1 || root.StoppedBy != "" {
		t.Fatalf("%s after its person's todo stands at %s, generation %d, stopped by %q; want a new run with no stop",
			ownerRoot, root.Phase, root.Generation, root.StoppedBy)
	}
	for _, key := range []string{ownerChild, ownerGrandchild, ownerSibling, ownerNephew} {
		if got := issue(t, rig.pool, key); got.Phase != phase.Done || got.StoppedBy != ownerRoot {
			t.Errorf("%s after its root's resume stands at %s, stopped by %q; want it still held by %s", key, got.Phase, got.StoppedBy, ownerRoot)
		}
	}
}

// recordedMerge records that the change of key merged: its pull request on the issue's branch,
// merged. The resume these tests assert is E6's next-change route (workflow.RouteRequest,
// merge_read.go): a person's todo on a stopped issue starts its next change only once a merge is on
// record, which E6's source tests set up first (mnwClosedRoot with mnwStarted; rcPullRequest with
// rcMerge). Without one, the todo is a plain readmission with no change.
func (r *ownerRig) recordedMerge(key string, number int) {
	r.t.Helper()
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPullRequest(r.t.Context(), tx, record.PullRequest{State: record.PullRequestMerged, Issue: key,
			Repo: "acme/widgets", Number: number, Branch: claim.IssueBranch(key), Base: "main", HeadSHA: fmt.Sprintf("head-%d", number),
			MergeSHA: fmt.Sprintf("merge-%d", number), MergedAt: fixedNow, Failing: []string{}}); err != nil {
			r.t.Fatalf("record the merged pull request #%d of %s: %v", number, key, err)
		}
	})
}

func TestAStoppedRootsOpenChangeDoesNotReturnOnAnUnauthorizedTodo(t *testing.T) {
	t.Parallel()
	rig := seedStopTree(t, func(issues map[string]*record.Issue) {
		root := issues[ownerRoot]
		root.Generation, root.NextChange, root.NextChanges = 2, 2, 1
	})
	records := record.NewStore()
	openRequests := func() []record.Defect {
		t.Helper()
		var open []record.Defect
		inTx(t, rig.pool, func(tx pgx.Tx) {
			var err error
			open, err = records.OpenDefects(t.Context(), tx, ownerRoot)
			if err != nil {
				t.Fatal(err)
			}
		})
		return open
	}
	var requestID int64
	inTx(t, rig.pool, func(tx pgx.Tx) {
		id, err := records.PutDefect(t.Context(), tx, record.Defect{
			Issue: ownerRoot, Generation: 1, Kind: record.DefectKindRequest, Text: "Keep this request.",
			Role: record.RequesterPerson, Person: "smoke", ReportedAt: fixedNow,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := records.CarryDefects(t.Context(), tx, ownerRoot, 2, "", []int64{id}); err != nil {
			t.Fatal(err)
		}
		requestID = id
	})
	rig.recordedMerge(ownerRoot, 21)
	rig.moveBy(ownerRoot, "backlog", true, "controller")
	stopped := issue(t, rig.pool, ownerRoot)
	before := openRequests()
	if stopped.StoppedBy != ownerRoot || stopped.Phase != phase.Done || len(before) != 1 || before[0].CarriedBy != 2 {
		t.Fatalf("premise after backlog: record %+v, requests %+v; want the root stopped and its request open", stopped, before)
	}
	priorSlots, priorStarts := slots(t, rig.pool), startsOf(t, rig.pool, ownerRoot)
	rig.moveBy(ownerRoot, "todo", true, "controller")
	reported := issue(t, rig.pool, ownerRoot)
	rig.applyEvent("unowned-todo-of-parked-change", intake.DispatchIssue{Key: ownerRoot, Seq: reported.LastDispatchSeq + 1,
		Type: "issue.updated", Status: "todo", StatusChanged: true, HandedOver: true, DaemonActor: true,
		Title: reported.Title, Rank: reported.Rank, ResolvedRepo: reported.Repo})
	got := issue(t, rig.pool, ownerRoot)
	if got.StoppedBy != ownerRoot || got.Phase != stopped.Phase || got.Status != stopped.Status ||
		got.Generation != stopped.Generation || got.NextChange != stopped.NextChange || got.NextChanges != stopped.NextChanges ||
		got.DispatchStatus != "todo" {
		t.Fatalf("unauthorized todo moved a stopped change: before %+v, after %+v", stopped, got)
	}
	if after := openRequests(); !reflect.DeepEqual(after, before) || !reflect.DeepEqual(slots(t, rig.pool), priorSlots) ||
		!reflect.DeepEqual(startsOf(t, rig.pool, ownerRoot), priorStarts) {
		t.Fatalf("unauthorized todo changed requests, slots or starts: requests before %+v, after %+v", before, after)
	}
	rig.personMove(ownerRoot, "backlog", true)
	rig.personMove(ownerRoot, "todo", true)
	resumed := issue(t, rig.pool, ownerRoot)
	if resumed.StoppedBy != "" || resumed.Generation != stopped.Generation+1 || resumed.Phase == phase.Done {
		t.Fatalf("the person's todo did not readmit the root: %+v", resumed)
	}
	// Ported from E6 (f4630431) admit/merged_new_work_test.go:1811-1819: the person's own resume
	// takes the next generation as the parked change's continuation, so the stop leaves no request
	// behind. Generation 3 is the second change of this root; its first, generation 2, was parked.
	if resumed.Generation != 3 || resumed.NextChange != 3 || resumed.NextChanges != 2 || resumed.Phase == phase.Verifying || resumed.Lingers() {
		t.Fatalf("%s resumed at generation %d in %s, change %d of %d, lingering %t; want the next generation 3 on its change 3, "+
			"the second, carrying the parked change's reasons", ownerRoot, resumed.Generation, resumed.Phase, resumed.NextChange,
			resumed.NextChanges, resumed.Lingers())
	}
	var request *record.Defect
	inTx(t, rig.pool, func(tx pgx.Tx) {
		var err error
		if request, err = records.Defect(t.Context(), tx, ownerRoot, requestID); err != nil {
			t.Fatal(err)
		}
	})
	if request == nil || !request.Open() || request.WithdrawnAt != nil || request.Role != record.RequesterPerson ||
		request.Person != "smoke" || request.CarriedBy != 3 {
		t.Fatalf("the original person's request %d after the resume = %+v, want it open, not withdrawn and carried by generation 3", requestID, request)
	}
}

// The stale hand-over is E6's (f4630431) admit/next_change_write_test.go "hand-over" row, whose
// refused outcome kept the exact standing and phase rows (:474-480), and the chain through the
// child's own move is E6's admit/readmit_carried_reasons_test.go:220-247 on the same child.
//
// E6 went on to merge the child's change 3 and read a failing after-merge check, which opened a
// change 4 carrying a third reason row (:237-249). That step has no route in this tree: the
// after-merge check reader (intake.CloseChecksRead, intake.PullRequestMerged) is absent, and the
// one door that opens a next change carrying check reasons, workflow.StartRequestedChange
// (task_root_reopen.go), refuses an issue with a parent, which this child keeps in Dispatch after
// its own move. A child reopen carries retained failures only under a live tree
// (workflow.reenterChild), and this child's tree has ended. So the chain ends at the two rows the
// own move must leave, the old check's reason still with change 2 and the person's own request
// carried by change 3.
func TestAStoppedChildIgnoresLingerHandoverUntilItsOwnTodo(t *testing.T) {
	t.Parallel()
	rig := seedStopTree(t, func(issues map[string]*record.Issue) {
		child := issues[ownerChild]
		child.Generation, child.NextChange, child.NextChanges = 2, 2, 1
	})
	inTx(t, rig.pool, func(tx pgx.Tx) {
		records := record.NewStore()
		id, err := records.PutDefect(t.Context(), tx, record.Defect{Issue: ownerChild, Generation: 1, Kind: record.DefectKindCheck,
			Text: "Dispatch recorded failure result-1.", Check: "c-after", Result: "result-1", ReportedAt: fixedNow})
		if err != nil {
			t.Fatal(err)
		}
		if err := records.CarryDefects(t.Context(), tx, ownerChild, 2, "", []int64{id}); err != nil {
			t.Fatal(err)
		}
	})
	rig.recordedMerge(ownerChild, 31)
	oldReason := reasonRow{generation: 1, kind: record.DefectKindCheck, result: "result-1", carriedBy: 2, open: true}
	if rows := reasonRows(t, rig.pool, ownerChild); !reflect.DeepEqual(rows, []reasonRow{oldReason}) {
		t.Fatalf("premise: the reasons of %s = %+v, want c-after's fail by result-1, carried by its change 2", ownerChild, rows)
	}
	rig.personMove(ownerRoot, "backlog", true)
	rig.moveBy(ownerRoot, record.DoneStatus, true, "person")
	root := issue(t, rig.pool, ownerRoot)
	stopped := issue(t, rig.pool, ownerChild)
	if root.Status != record.DoneStatus || !root.Lingers() || stopped.StoppedBy != ownerRoot {
		t.Fatalf("premise: root %+v, child %+v; want a lingering closed root and a child held by its stop", root, stopped)
	}
	applyFact(t, rig.pool, rig.admission, "linger-after-stop", intake.LingerExpired{Issue: ownerRoot, Generation: root.Generation})
	inTx(t, rig.pool, func(tx pgx.Tx) {
		fence, err := record.NewStore().Handover(t.Context(), tx, ownerChild)
		if err != nil || fence != nil && !fence.Cancelled {
			t.Fatalf("the root's linger left a usable handover of %s: %+v, %v", ownerChild, fence, err)
		}
	})
	stopped = issue(t, rig.pool, ownerChild)
	priorSlots, priorStarts := slots(t, rig.pool), startsOf(t, rig.pool, ownerChild)
	standing, phases, queued := heldStandingOf(t, rig.pool, ownerChild), heldPhaseRows(t, rig.pool, ownerChild), rowsFor(effects(t, rig.pool), ownerChild)
	rig.applyEvent("old-handover-todo", intake.DispatchIssue{Key: ownerChild, Seq: stopped.LastDispatchSeq + 1,
		Type: "issue.updated", Status: "todo", HandedOver: true, DaemonActor: true,
		Title: stopped.Title, Parent: ownerRoot, Rank: stopped.Rank, ResolvedRepo: stopped.Repo})
	if got := issue(t, rig.pool, ownerChild); got.Tree != ownerRoot || got.StoppedBy != ownerRoot ||
		got.Generation != stopped.Generation || got.NextChange != stopped.NextChange || got.Phase != phase.Done ||
		!reflect.DeepEqual(slots(t, rig.pool), priorSlots) || !reflect.DeepEqual(startsOf(t, rig.pool, ownerChild), priorStarts) {
		t.Fatalf("the old handover changed the child's stopped run, slots or starts: before %+v, after %+v", stopped, got)
	}
	if got := issue(t, rig.pool, ownerChild); got.DispatchStatus != "todo" || got.LastDispatchSeq != stopped.LastDispatchSeq+1 {
		t.Fatalf("the old handover left Dispatch showing %s at %d for %s, want todo at %d", got.DispatchStatus, got.LastDispatchSeq,
			ownerChild, stopped.LastDispatchSeq+1)
	}
	if after := heldStandingOf(t, rig.pool, ownerChild); !reflect.DeepEqual(after, standing) {
		t.Fatalf("%s after the old handover = %+v, want it on its change as it stood, %+v", ownerChild, after, standing)
	}
	if after := heldPhaseRows(t, rig.pool, ownerChild); !reflect.DeepEqual(after, phases) {
		t.Fatalf("the phase rows of %s after the old handover = %+v, want them as they stood, %+v", ownerChild, after, phases)
	}
	if after := rowsFor(effects(t, rig.pool), ownerChild); !reflect.DeepEqual(after, queued) {
		t.Fatalf("the effects of %s after the old handover = %+v, want them as they stood, %+v: a refused hand-over queues nothing", ownerChild, after, queued)
	}
	if rows := reasonRows(t, rig.pool, ownerChild); !reflect.DeepEqual(rows, []reasonRow{oldReason}) {
		t.Fatalf("the reasons of %s after the old handover = %+v, want only c-after's fail by result-1, carried by its change 2", ownerChild, rows)
	}
	rig.personMove(ownerChild, "backlog", true)
	rig.personMove(ownerChild, "todo", true)
	got := issue(t, rig.pool, ownerChild)
	if got.Tree != ownerChild || got.StoppedBy != "" || got.Generation != stopped.Generation+1 {
		t.Fatalf("the child's own person todo did not admit it to its own tree: %+v", got)
	}
	// E6 :232-235: its own tree at generation 3 with its own change 3 open.
	if got.Generation != 3 || got.NextChange != 3 {
		t.Fatalf("%s after its person's todo = tree %s at generation %d with change %d open; want its own tree at generation 3 with its own change 3 open",
			ownerChild, got.Tree, got.Generation, got.NextChange)
	}
	// E6 :242-246, the two rows the own move leaves: the person's resume requests its own change, and
	// the older check's reason still belongs only to change 2.
	rows := reasonRows(t, rig.pool, ownerChild)
	if len(rows) != 2 || rows[0] != oldReason ||
		rows[1].kind != record.DefectKindRequest || rows[1].role != record.RequesterPerson || rows[1].carriedBy != 3 || !rows[1].open {
		t.Fatalf("the reasons of %s after its own move = %+v, want the old fail by result-1 still with change 2 and open, then the person's own request carried by its change 3",
			ownerChild, rows)
	}
}
