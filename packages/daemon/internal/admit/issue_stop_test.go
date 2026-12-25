package admit

import (
	"cmp"
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
		HandedOver: labelled, PersonActor: "smoke"})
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

func TestAStoppedChildStopsTheIssuesBeneathItAndLeavesTheRestRunning(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		status   string
		labelled bool
	}{
		{name: "a person's backlog", status: "backlog"},
		{name: "a person's icebox", status: "icebox"},
		{name: "the removal of its legion label", status: "in_progress", labelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := seedStopTree(t, func(issues map[string]*record.Issue) { issues[ownerChild].HandedOver = tc.labelled })
			rig.personMove(ownerChild, tc.status, false)
			if got := issue(t, rig.pool, ownerChild); got.Phase != phase.Done || got.Status != tc.status {
				t.Fatalf("%s after %s stands at %s with status %s, want its run left at status %s", ownerChild, tc.name, got.Phase, got.Status, tc.status)
			}
			ends := stopEnds(effects(t, rig.pool))
			var beneath []ownerClaim
			for _, c := range stopTreeClaims() {
				if c.issue == ownerChild || c.issue == ownerGrandchild {
					beneath = append(beneath, c)
				}
			}
			wantCutEnds(t, ends, beneath, "the stop of an issue ends its agents and the agents of each issue beneath it in its tree")
			if got := issue(t, rig.pool, ownerGrandchild); got.Phase != phase.Done || got.Status != "in_progress" {
				t.Fatalf("%s beneath the stopped child stands at %s with status %s, want its run left and its Dispatch status kept", ownerGrandchild, got.Phase, got.Status)
			}
			for _, key := range []string{ownerRoot, ownerSibling, ownerNephew} {
				if of := endsOf(ends, key); len(of) != 0 {
					t.Errorf("%s of %s ended %+v of %s, want nothing ended: it stands beside or above the child", tc.name, ownerChild, of, key)
				}
			}
		})
	}
}

func TestAStopReachesADescendantThatRunsAsATreeOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, key := range []string{ownerRoot, ownerChild} {
		t.Run("the backlog of "+key, func(t *testing.T) {
			t.Parallel()
			rig := seedStopTree(t, nil)
			rig.personMove(key, "backlog", issue(t, rig.pool, key).HandedOver)
			wantCutEnds(t, stopEnds(effects(t, rig.pool)), outsideClaims(), "an open descendant stops at every depth, also one that runs as a tree of its own")
		})
	}
}

func TestAParentsClosePreservesDescendantsStoppedBy(t *testing.T) {
	t.Parallel()
	for _, close := range []string{"issue.closed", "issue.updated", "close_root"} {
		t.Run(close, func(t *testing.T) {
			t.Parallel()
			rig := seedStopTree(t, func(issues map[string]*record.Issue) {
				issues[ownerChild].HandedOver = true
				issues[ownerSibling].HandedOver = true
				if close == "close_root" {
					issues[ownerRoot].Phase = phase.Admitted
				}
			})
			rig.mirrored = true
			rig.personMove(ownerChild, "in_progress", false)
			rig.personMove(ownerSibling, "in_progress", false)
			stopped := issue(t, rig.pool, ownerNephew)
			if stopped.StoppedBy != ownerSibling || stopped.Phase != phase.Done {
				t.Fatalf("premise: %s after its parent's label removal has stopped_by %q and phase %s, want %q and done",
					stopped.Key, stopped.StoppedBy, stopped.Phase, ownerSibling)
			}
			rig.personMove(ownerNephew, "todo", false)
			resumed := issue(t, rig.pool, ownerNephew)
			if resumed.StoppedBy != "" || resumed.Generation != stopped.Generation+1 || resumed.Phase == phase.Done {
				t.Fatalf("premise: %s after its own todo has stopped_by %q, generation %d and phase %s, want empty provenance and a new run",
					resumed.Key, resumed.StoppedBy, resumed.Generation, resumed.Phase)
			}
			if close == "close_root" {
				for _, key := range []string{ownerNephew, ownerChild, ownerSibling} {
					rig.moveBy(key, record.DoneStatus, false, "person")
				}
			}
			want := []struct{ key, stoppedBy string }{
				{ownerChild, ""}, {ownerGrandchild, ownerChild}, {ownerSibling, ""}, {ownerNephew, ""}, {stopOutside, ownerChild},
			}
			checkStoppedBy := func(stage string) {
				t.Helper()
				for _, descendant := range want {
					got := issue(t, rig.pool, descendant.key)
					if got.StoppedBy != descendant.stoppedBy {
						t.Errorf("%s: descendant %s stopped_by = %q, want %q", stage, got.Key, got.StoppedBy, descendant.stoppedBy)
					}
				}
			}
			checkStoppedBy("before the parent's close")
			if t.Failed() {
				return
			}

			root := issue(t, rig.pool, ownerRoot)
			if close == "close_root" {
				result, err := applyRankedFact(t, t.Context(), rig.pool, "api", close, intake.CloseRoot{Issue: root.Key, Reason: "moot"},
					rig.engine, rig.admission)
				if err != nil || result.Refusal != nil {
					t.Fatalf("close_root of %s: refusal %+v, error %v", root.Key, result.Refusal, err)
				}
			} else {
				event := fmt.Sprintf(`{"id":2,"seq":%d,"issue_key":%q,"notify":true,"actor":{"kind":"user","id":"smoke"},
					"type":%q,"payload":{"key":%q,"status":"done","title":%q,"rank":%q,"labels":["legion"],"resolved_repo":%q,"changed":["status"]}}`,
					root.LastDispatchSeq+1, root.Key, close, root.Key, root.Title, root.Rank, root.Repo)
				fact, _, err := intake.DecodeDispatchEvent(testProject, root.Key, []byte(event))
				done, ok := fact.(intake.DispatchIssue)
				if err != nil || !ok || !done.StatusChanged {
					t.Fatalf("decode %s as a status change: fact %+v, error %v", close, fact, err)
				}
				rig.applyEvent(close, done)
			}
			closed := issue(t, rig.pool, root.Key)
			if closed.Phase != phase.Done || closed.Status != record.DoneStatus || !closed.Lingers() {
				t.Fatalf("%s after %s has phase %s, status %s and linger %v, want done with a linger",
					root.Key, close, closed.Phase, closed.Status, closed.LingerUntil)
			}
			checkStoppedBy("after the parent's close")

			result, err := applyRankedFact(t, t.Context(), rig.pool, "outbox", "linger-expired",
				intake.LingerExpired{Issue: closed.Key, Generation: closed.Generation}, rig.engine, rig.admission)
			if err != nil || result.Refusal != nil {
				t.Fatalf("expire the linger of %s: refusal %+v, error %v", closed.Key, result.Refusal, err)
			}
			if !slices.ContainsFunc(effects(t, rig.pool), func(row effect) bool {
				remove, ok := row.payload.(record.WorkspaceRemove)
				return ok && row.issue == ownerGrandchild && remove.Linger == closed.Generation
			}) {
				t.Fatalf("the close timer did not queue workspace cleanup of %s", ownerGrandchild)
			}
			checkStoppedBy("after the parent's linger expired")
		})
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
	rig.personMove(queued, "backlog", true)
	rig.personMove(queued, "todo", true)
	if got := issue(t, rig.pool, queued); got.StoppedBy != "" || got.Status != "in_progress" || !slotted() {
		t.Fatalf("control: %s after its own backlog and todo has stopped_by %q, status %s and a slot %t; want its stop ended and "+
			"it admitted to a slot", queued, got.StoppedBy, got.Status, slotted())
	}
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
		if got := issue(t, rig.pool, key); got.Phase != phase.Done {
			t.Errorf("%s after its root's resume stands at %s, want it still stopped: a parent's resume resumes no descendant", key, got.Phase)
		}
		if starts := startsOf(t, rig.pool, key); len(starts) != 0 {
			t.Errorf("the starts of %s after its root's resume = %+v, want none", key, starts)
		}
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
		fact.PersonActor = "smoke"
	case "controller":
		fact.DaemonActor, fact.StatusMoveSeq, fact.Requester = true, seq, claim.RoleController
	case "agent session":
		fact.ActorSession = "ses-other-tree-architect"
	default:
		r.t.Fatalf("no mover %q", by)
	}
	r.applyEvent(fmt.Sprintf("%s-%d-%s-by-%s", key, seq, status, by), fact)
}

func TestARootsResumeReentersNoMemberItsStopLeft(t *testing.T) {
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
			if got := issue(t, rig.pool, ownerChild); got.Phase != phase.Done {
				t.Fatalf("premise: %s after its root's backlog stands at %s, want stopped", ownerChild, got.Phase)
			}
			rig.personMove(ownerRoot, "todo", true)
			settleOwedPasses(t, rig.pool, rig.admission)
			if root := issue(t, rig.pool, ownerRoot); root.Lingers() || root.Generation != 2 {
				t.Fatalf("premise: %s after the person's todo stands at %s, generation %d, linger %v; want it re-admitted", ownerRoot, root.Phase,
					root.Generation, root.LingerUntil)
			}
			got := issue(t, rig.pool, ownerChild)
			if got.Phase != phase.Done || got.Generation != before.Generation {
				t.Errorf("the root's resume re-entered %s, which its stop left with Dispatch status %s: it stands at %s, generation %d, want done at generation %d",
					ownerChild, tc.shown, got.Phase, got.Generation, before.Generation)
			}
			if starts := startsOf(t, rig.pool, ownerChild); len(starts) != 0 {
				t.Errorf("the starts of %s after its root's resume = %+v, want none", ownerChild, starts)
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
			rig.personMove(ownerRoot, "backlog", true)
			before := issue(t, rig.pool, ownerChild)
			rig.moveBy(ownerChild, "todo", false, by)
			rig.personMove(ownerRoot, "todo", true)
			settleOwedPasses(t, rig.pool, rig.admission)
			if got := issue(t, rig.pool, ownerChild); got.Phase == phase.Done || got.Generation != before.Generation+1 {
				t.Fatalf("%s after a %s's todo during its root's stop and the root's resume stands at %s, generation %d; want it re-entered at generation %d",
					ownerChild, by, got.Phase, got.Generation, before.Generation+1)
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
		Status: "backlog", Title: rmImplementing, Parent: rmRoot, Rank: rmImplementing, PersonActor: "smoke"}, admission.engine)
	if got := issue(t, pool, grandchild); got.Phase != phase.Done {
		t.Fatalf("premise: %s after its parent's backlog stands at %s, want stopped", grandchild, got.Phase)
	}
	apply(t, pool, admission, "root-done", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed",
		Status: record.DoneStatus, Title: "root", Rank: "B", HandedOver: handed, PersonActor: "smoke"}, admission.engine)
	apply(t, pool, admission, "root-todo", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "todo", Title: "root", Rank: "B", HandedOver: handed, PersonActor: "smoke"}, admission.engine)
	applyFact(t, pool, admission, "root-merge-read", intake.MergeRead{Issue: rmRoot, Generation: issue(t, pool, rmRoot).Generation,
		Merge: record.Merge{Number: 31, Head: "head-31", SHA: "merge-31", Base: "main", Repo: "acme/widgets", MergedAt: fixedNow.Add(-time.Hour)}})
	apply(t, pool, admission, "active-done", intake.DispatchIssue{Key: rmActive, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: record.DoneStatus, Title: rmActive, Rank: "A"}, admission.engine)
	if root := issue(t, pool, rmRoot); root.Phase == phase.Done || !holdsSlot(t, pool, rmRoot) {
		t.Fatalf("premise: %s after its todo and its merge read stands at %s, generation %d, slots %#v; want its next change promoted, so its owed members return in this pass",
			rmRoot, root.Phase, root.Generation, slots(t, pool))
	}
	if got := issue(t, pool, grandchild); got.Phase != phase.Done || got.Generation != 1 {
		t.Fatalf("%s, which its parent's stop left at admitted with Dispatch status todo, stands at %s, generation %d after its done root ran again; "+
			"want it still stopped at generation 1", grandchild, got.Phase, got.Generation)
	}
	if starts := startsOf(t, pool, grandchild); len(starts) != 0 {
		t.Fatalf("the starts of %s after its done root ran again = %+v, want none", grandchild, starts)
	}
}

func TestAPersonsApprovalOfAStoppedRootsSpecResumesTheRootAndNoMember(t *testing.T) {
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
	applyFact(t, rig.pool, rig.admission, "approved", intake.DispatchArtifact{Key: ownerRoot, ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved,
		Version: 3, Mark: record.EventMark{Seq: before.LastDispatchSeq + 1, At: fixedNow}, Actor: alice, Issue: view})
	var handover bool
	for _, row := range effects(t, rig.pool) {
		if write, ok := row.payload.(record.StatusWrite); ok && row.issue == ownerRoot {
			handover = handover || reflect.DeepEqual(write, record.PersonHandoverStatusWrite("todo", "backlog"))
		}
	}
	if !handover {
		t.Fatalf("a person's approval of the stopped %s's spec queued no move to todo, want the daemon to carry out the person's resume", ownerRoot)
	}
	rig.applyEvent("handover-echo", intake.DispatchIssue{Key: ownerRoot, ResolvedRepo: before.Repo, Seq: before.LastDispatchSeq + 2, Type: "issue.updated",
		Status: "todo", Title: before.Title, Rank: before.Rank, HandedOver: true, DaemonActor: true})
	settleOwedPasses(t, rig.pool, rig.admission)
	if root := issue(t, rig.pool, ownerRoot); root.Lingers() || root.Generation != before.Generation+1 {
		t.Fatalf("%s after the daemon's todo of the person's approval stands at %s, generation %d, linger %v; want it resumed at generation %d",
			ownerRoot, root.Phase, root.Generation, root.LingerUntil, before.Generation+1)
	}
	for _, key := range []string{ownerChild, ownerGrandchild, ownerSibling, ownerNephew} {
		if got := issue(t, rig.pool, key); got.Phase != phase.Done {
			t.Errorf("%s after its root's resume on the person's approval stands at %s, want it still stopped", key, got.Phase)
		}
	}
}

func TestTheControllersBacklogOfAVerifyingIssueStopsItAndTheIssuesBeneathIt(t *testing.T) {
	t.Parallel()
	for _, by := range []string{"person", "controller"} {
		t.Run(by, func(t *testing.T) {
			t.Parallel()
			rig := seedStopTree(t, func(issues map[string]*record.Issue) {
				issues[ownerChild].Phase, issues[ownerChild].Status, issues[ownerChild].DispatchStatus = phase.Verifying, "testing", "testing"
			})
			rig.moveBy(ownerChild, "backlog", false, by)
			var ends, beneath []record.SuperviseRequest
			for _, row := range effects(t, rig.pool) {
				if request, ok := row.payload.(record.SuperviseRequest); ok && request.Op == "end_session" {
					switch row.issue {
					case ownerChild:
						ends = append(ends, request)
					case ownerGrandchild:
						beneath = append(beneath, request)
					}
				}
			}
			if len(ends) == 0 {
				t.Fatalf("a %s's backlog of the verifying %s ended none of its agents", by, ownerChild)
			}
			for _, end := range ends {
				if !end.CutsTurn || !end.Release {
					t.Errorf("a %s's backlog of the verifying %s ends its %s with cut %t and release %t, want both: a stop ends its agents through the release",
						by, ownerChild, end.Role, end.CutsTurn, end.Release)
				}
			}
			if got := issue(t, rig.pool, ownerGrandchild); got.Phase != phase.Done || len(beneath) == 0 {
				t.Errorf("a %s's backlog of the verifying %s left %s beneath it at %s with ends %+v, want it stopped", by, ownerChild, ownerGrandchild,
					got.Phase, beneath)
			}
		})
	}
}
