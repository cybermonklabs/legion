package admit

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const otherTreeArchitect = "ses-other-tree-architect"

func mergedWaitingChild(t *testing.T) (*ownerRig, record.Issue, openRecords) {
	t.Helper()
	rig := seedOwnerTree(t, func(issues map[string]*record.Issue) {
		child := issues[ownerChild]
		child.Phase, child.Status, child.DispatchStatus = phase.Merging, "retro", "retro"
		delete(issues, ownerGrandchild)
	})
	rig.pullRequest(ownerChild, 42, record.PullRequestOpen)
	rig.merge(ownerChild, 42)
	waited := rig.waiting(ownerChild)
	if waited.Phase != phase.Verifying {
		t.Fatalf("premise: %s after its merge = phase %s, want verifying", ownerChild, waited.Phase)
	}
	return rig, waited, rig.openRecords(waited)
}

func grandchildOnItsNextChange(t *testing.T) (*ownerRig, record.Issue, openRecords) {
	t.Helper()
	rig := seedOwnerTree(t, func(issues map[string]*record.Issue) {
		grandchild := issues[ownerGrandchild]
		grandchild.Phase, grandchild.Status, grandchild.DispatchStatus = phase.Testing, "testing", "testing"
		grandchild.Generation, grandchild.NextChange, grandchild.NextChanges = 2, 2, 1
		grandchild.NextChangeStart = record.Merge{Number: 43, Base: "main", Head: "head-" + ownerGrandchild}
	})
	waited := rig.waiting(ownerGrandchild)
	return rig, waited, rig.openRecords(waited)
}

// doneEvent applies the Dispatch event of a done on key by session as Dispatch writes it. proven is the actor's
// proven mark, or nil for an actor that carries none.
func (r *ownerRig) doneEvent(key, session string, proven *bool) intake.DispatchIssue {
	r.t.Helper()
	recorded := issue(r.t, r.pool, key)
	seq := recorded.LastDispatchSeq + 1
	actor := map[string]any{"kind": "session", "id": session}
	if proven != nil {
		actor["proven"] = *proven
	}
	raw, err := json.Marshal(map[string]any{"id": seq, "issue_key": key, "seq": seq, "type": "issue.closed", "actor": actor, "notify": true,
		"created_at": fixedNow, "payload": map[string]any{"key": key, "status": record.DoneStatus, "title": recorded.Title, "parent": recorded.Parent,
			"rank": recorded.Rank, "labels": []string{}, "resolved_repo": recorded.Repo, "blocked_by": []string{}, "claim": nil,
			"changed": []string{"status", "closed_at"}}})
	if err != nil {
		r.t.Fatalf("encode the done event of %s: %v", key, err)
	}
	fact, _, err := intake.DecodeDispatchEvent(testProject, key, raw)
	done, ok := fact.(intake.DispatchIssue)
	if err != nil || !ok || done.ActorSession != session || done.Status != record.DoneStatus {
		r.t.Fatalf("decode the done event of %s by %s = %#v, %v; want a done by that session", key, session, fact, err)
	}
	r.applyEvent(fmt.Sprintf("%s-%d-done-event-by-%q", key, seq, session), done)
	return done
}

func (r *ownerRig) doneUnder(key, session, parent string) intake.DispatchIssue {
	r.t.Helper()
	fact := r.factOf(key, record.DoneStatus, session, issue(r.t, r.pool, key).LastDispatchSeq+1)
	fact.Parent = parent
	r.applyEvent(fmt.Sprintf("%s-%d-done-under-%s-by-%q", key, fact.Seq, parent, session), fact)
	return fact
}

func (r *ownerRig) doneSetBack(waited record.Issue, done intake.DispatchIssue, session string) {
	r.t.Helper()
	key := waited.Key
	got := issue(r.t, r.pool, key)
	if got.Phase != waited.Phase || got.Status != waited.Status || got.Generation != waited.Generation || got.NextChange != waited.NextChange {
		r.t.Fatalf("%s after the done of session %s = phase %s, status %s, change %d at generation %d; want phase %s, status %s, change %d at generation %d kept: "+
			"the done is set back", key, session, got.Phase, got.Status, got.NextChange, got.Generation, waited.Phase, waited.Status, waited.NextChange, waited.Generation)
	}
	rows := effects(r.t, r.pool)
	setBack := record.ReassertStatusWrite(waited.Status, record.DoneStatus, done.Seq)
	if writes := payloadsOf[record.StatusWrite](rowsFor(rows, key)); !slices.Contains(writes, setBack) {
		r.t.Fatalf("status writes queued for %s after the done of session %s = %+v, want the set-back %+v among them", key, session, writes, setBack)
	}
	if bodies := closeMessages(rows, key); len(bodies) != 0 {
		r.t.Fatalf("the close messages of %s after the done of session %s = %q, want none", key, session, bodies)
	}
	if ids := r.withdrawn(key); len(ids) != 0 {
		r.t.Fatalf("the withdrawn records of %s after the done of session %s = %v, want none", key, session, ids)
	}
}

func TestADoneOnAWaitingChildThatNamesItsOwningArchitectsSessionWithoutProofIsSetBack(t *testing.T) {
	t.Parallel()
	unproven, proven := false, true
	for _, tc := range []struct {
		name   string
		proven *bool
	}{
		{name: "an actor Dispatch marks unproven", proven: &unproven},
		{name: "an actor that carries no proven mark"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, waited, _ := mergedWaitingChild(t)
			done := rig.doneEvent(ownerChild, rootArchitect, tc.proven)
			rig.doneSetBack(waited, done, rootArchitect)
		})
	}
	t.Run("control: the same event with its session proven closes it", func(t *testing.T) {
		t.Parallel()
		rig, waited, open := mergedWaitingChild(t)
		rig.doneEvent(ownerChild, rootArchitect, &proven)
		rig.closedBy(rootArchitect, waited, open)
	})
}

func TestTheDoneOfAnOwningArchitectWhoseClaimEndedIsSetBack(t *testing.T) {
	t.Parallel()
	for _, state := range []supervise.ClaimState{supervise.StateRetired, supervise.StateFailed} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			rig, waited, _ := mergedWaitingChild(t)
			rig.setClaimState(ownerRoot, claim.RoleArchitect, state)
			done := rig.write(ownerChild, record.DoneStatus, rootArchitect)
			rig.doneSetBack(waited, done, rootArchitect)
		})
	}
}

func TestADoneThatMovesAWaitingChildOutFromUnderItsArchitectIsSetBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session, parent string
		closes                bool
	}{
		{name: "the sub-architect's done that moves it under the root", session: childArchitect, parent: ownerRoot},
		{name: "the sub-architect's done that moves it under the sibling", session: childArchitect, parent: ownerSibling},
		{name: "control: the sub-architect's done that leaves it under the sub-architect", session: childArchitect, parent: ownerChild, closes: true},
		{name: "control: the done of a session whose only architect claim is in another tree", session: otherTreeArchitect, parent: ownerChild},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, waited, open := grandchildOnItsNextChange(t)
			seedSessionClaims(t, rig.pool, ownerClaim{tree: "LEGION-100", issue: "LEGION-100", role: claim.RoleArchitect, session: otherTreeArchitect,
				state: supervise.StateWorking})
			done := rig.doneUnder(ownerGrandchild, tc.session, tc.parent)
			if tc.closes {
				rig.closedBy(tc.session, waited, open)
				return
			}
			rig.doneSetBack(waited, done, tc.session)
		})
	}
}
