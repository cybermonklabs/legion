package admit

import (
	"cmp"
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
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
