package daemon

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The second block of the root's spec, which one member's task serves and the other's does not,
// and the check of its Verification document, which the root's own task serves.
const (
	otherBlock    = "r9"
	criteriaDoc   = "artifact-600-criteria"
	criteriaBlock = "c1"
)

// criteriaPair is the pair of versions of the root's Verification document the root is owed: from
// version 2, which its holder took, to version 3, which a person approved.
var criteriaPair = record.VersionPair{ArtifactID: criteriaDoc, From: 2, To: 3}

// servingMember records key in the tree in phase at, as the rig's member does, with its one task
// serving serves rather than the rig's own block.
func servingMember(r *newsReconcileRig, key, parent string, at phase.Phase, serves []string) record.Issue {
	r.t.Helper()
	issue := treeMember(key, parent, at)
	r.inTx(func(tx pgx.Tx) error { return putServingPlan(r.ctx, tx, r.records, issue, serves) })
	putOutboxIssue(r.t, r.pool, r.records, issue)
	return issue
}

// rootServing moves the root the rig records to phase at, its one task serving serves in place of
// the rig's own block.
func rootServing(r *newsReconcileRig, at phase.Phase, serves []string) {
	r.t.Helper()
	root := treeMember(reconcileRoot, "", at)
	r.inTx(func(tx pgx.Tx) error {
		if err := r.records.DeletePlan(r.ctx, tx, root.Key, root.Generation); err != nil {
			return err
		}
		return putServingPlan(r.ctx, tx, r.records, root, serves)
	})
	putOutboxIssue(r.t, r.pool, r.records, root)
}

// treeMember is key's record in the rig's tree at phase at, the child of parent unless it is the
// root, as the rig's member writes it.
func treeMember(key, parent string, at phase.Phase) record.Issue {
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: reconcileRoot, Title: key, Phase: at, Generation: 1, Status: "in_progress", Rank: key}
	if key != reconcileRoot {
		issue.Parent = &parent
	}
	return issue
}

// specRef is the reference to block of the root's primary document a task's `serves` holds, and
// criteriaRef the reference to a check of its Verification document.
func specRef(block string) string {
	return dispatch.DocumentRef(reconcileRoot, true, "") + "#b-" + block
}

func criteriaRef(block string) string {
	return dispatch.DocumentRef(reconcileRoot, false, dispatch.VerificationSlug) + "#b-" + block
}

// changedBlocks records the change set of pair as Dispatch read it, with blocks as the blocks it
// changed.
func changedBlocks(r *newsReconcileRig, pair record.VersionPair, blocks ...string) {
	r.t.Helper()
	changed := make([]record.BlockChange, len(blocks))
	for i, block := range blocks {
		changed[i] = record.BlockChange{ID: block, Type: "requirement", Change: "changed"}
	}
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutDesignChanges(r.ctx, tx, record.DesignChanges{VersionPair: pair, State: record.DesignChangesRead,
			Sections: []record.SectionChange{{Heading: "Design", Change: "changed"}}, Blocks: changed, ReadAt: time.Now().UTC()})
	})
}

// criteriaApproved records the person's approval of version 3 of the root's Verification document,
// which the project requires beside the spec it names (record.RequiredSteps), and what the root's
// holder and its architect took of both documents.
func criteriaApproved(r *newsReconcileRig, holderCriteria int) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutApproval(r.ctx, tx, record.DesignApproval{Issue: reconcileRoot, Step: record.DesignStepCriteria,
			ArtifactID: criteriaDoc, ApprovedVersion: new(3), ApprovedMark: record.EventMark{Seq: 31}})
	})
	putOutboxTold(r.t, r.pool, r.records, reconcileRoot, map[record.DesignStep]int{record.DesignStepSpec: 5, record.DesignStepCriteria: holderCriteria})
	r.inTx(func(tx pgx.Tx) error {
		return r.records.RaiseTold(r.ctx, tx, reconcileRoot, record.AudienceArchitect, "",
			raisedTo(map[record.DesignStep]int{record.DesignStepSpec: 5, record.DesignStepCriteria: 2}), time.Now().UTC())
	})
}

// News of an approved change reaches the holder of a task whose `serves` cites a changed block,
// and no other holder: the reconcile raises the other holder's record with nothing sent, as it
// raises a holder whose change holds nothing of its work (the daemon's settlementOf, newsReach).
// The root's architect is told every change. Two members hold tasks that serve different blocks of
// the root's spec, and the version a person approved changed one of them.
//
// The news the told holder gets asks it no answer: it says what changed and the rule for acting on
// it, and the holder moves its work back only where that work is stale (workflow's holderRule).
//
// The control is the same reconcile with the second member's task serving the changed block too:
// both holders are told.
func TestAnApprovedChangeTellsOnlyTheHoldersThatCiteIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// serves is the block of the root's spec the second member's task serves.
		serves string
		starts []string
		raised bool
	}{
		{name: "the second member's task serves another block", serves: otherBlock,
			starts: []string{reconcileChild + "/implementer@implementing", reconcileRoot + "/architect@"}, raised: true},
		{name: "the second member's task serves the changed block too", serves: servedBlock,
			starts: []string{reconcileChild + "/implementer@implementing", reconcileGrandchild + "/implementer@implementing", reconcileRoot + "/architect@"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsReconcileRig(t)
			// The root's own holder took the approved version, so the root is owed nothing of its
			// own and the news of this change is its members' and its architect's.
			r.told(reconcileRoot, record.AudienceHolder, 5)
			r.told(reconcileRoot, record.AudienceArchitect, 4)
			servingMember(r, reconcileChild, reconcileRoot, phase.Implementing, servesOf(reconcileRoot, servedBlock))
			servingMember(r, reconcileGrandchild, reconcileRoot, phase.Implementing, servesOf(reconcileRoot, tc.serves))
			r.told(reconcileChild, record.AudienceHolder, 4)
			r.told(reconcileGrandchild, record.AudienceHolder, 4)
			r.holder(reconcileChild, claim.RoleImplementer, supervise.StateIdle, "", 1)
			r.holder(reconcileGrandchild, claim.RoleImplementer, supervise.StateIdle, "", 1)
			r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateWorking, "", 0)
			changedBlocks(r, reconcilePair, servedBlock)

			if err := r.reconcile(0); err != nil {
				t.Fatalf("reconcile the tree's news: %v", err)
			}

			starts := r.newsStarts()
			if got := startsTo(starts); !reflect.DeepEqual(got, tc.starts) {
				t.Fatalf("the news-only starts = %v, want %v", got, tc.starts)
			}
			if len(r.client.changes) != 0 {
				t.Fatalf("Dispatch was asked for %v, want nothing: the change set of the pair is recorded", r.client.changes)
			}
			took, known := r.toldOf(reconcileGrandchild, record.AudienceHolder).Took(record.DesignStepSpec)
			if tc.raised && (!known || took != 5) {
				t.Fatalf("the holder of %s took %d (known %t), want it raised to 5 with nothing sent", reconcileGrandchild, took, known)
			}
			if !tc.raised && (!known || took != 4) {
				t.Fatalf("the holder of %s took %d (known %t), want it left at 4 for the start that tells it", reconcileGrandchild, took, known)
			}

			machine := r.machine(reconcileChild, claim.RoleImplementer, supervise.StateIdle, "", 1)
			if err := r.runner.execute(r.ctx, starts[0].row); err != nil {
				t.Fatalf("run the news-only start of %s: %v", reconcileChild, err)
			}
			task, news := pendingNews(t, machine)
			if !strings.Contains(task, "version 5, since version 4, which your phase last took") || !strings.Contains(task, servedBlock) {
				t.Fatalf("the told holder's task = %q, want the spec's pair and the block that changed", task)
			}
			if !strings.Contains(task, "If your work is stale against it") || !strings.Contains(task, "otherwise go on as you were") {
				t.Fatalf("the told holder's task = %q, want the rule for acting on the news", task)
			}
			for _, asked := range []string{"still current", "answer whether", "confirm"} {
				if strings.Contains(task, asked) {
					t.Fatalf("the told holder's task = %q, want it to ask no answer; it says %q", task, asked)
				}
			}
			if !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{heldItem(reconcileChild, 4)}) {
				t.Fatalf("the told holder's task carries %+v, want the one item of the spec from 4 to 5", news)
			}
		})
	}
}

// A change of the root's Verification document tells the root's architect and no holder, whatever
// a task's `serves` cites: a holder is told a change of a block of the primary document its tasks
// cite, and the checks of the Verification document are the root's to prove (the daemon's
// newsReach.tells). The root stands in implementing, and its own task serves the changed check of
// that document and a requirement of the spec, so its implementer cites blocks and is still raised
// with nothing sent. The raise is what shows the reconcile weighed the holder at all: a holder the
// tree owes nothing (record.OwedNews) keeps the version it took.
func TestACriteriaChangeTellsTheRootArchitectAndNoHolder(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	rootServing(r, phase.Implementing, []string{criteriaRef(criteriaBlock), specRef(servedBlock)})
	criteriaApproved(r, 2)
	r.holder(reconcileRoot, claim.RoleImplementer, supervise.StateIdle, "", 1)
	r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateWorking, "", 0)
	changedBlocks(r, criteriaPair, criteriaBlock)

	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}

	if got := startsTo(r.newsStarts()); !reflect.DeepEqual(got, []string{reconcileRoot + "/architect@"}) {
		t.Fatalf("the news-only starts = %v, want the root architect's alone: a check is the root's to prove", got)
	}
	took, known := r.toldOf(reconcileRoot, record.AudienceHolder).Took(record.DesignStepCriteria)
	if !known || took != 3 {
		t.Fatalf("the root's holder took version %d of the Verification document (known %t), want it raised to 3 with nothing sent", took, known)
	}
}
