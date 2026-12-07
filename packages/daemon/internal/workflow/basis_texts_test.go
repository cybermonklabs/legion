package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The texts that turn an approval into words never say that a person approved the root's own
// document for a step an ancestor's approval opened (dispatch://INFRA-3320, R2): the messages a
// gate's opening sends the roles of the tree (tellGateMoved) and the start task of a re-admission
// (KeptDecisionsTask).

// basisOpening is the part of an opening of LEGION-208's gate that names its spec step, at
// version 4 of artifact-208, standing open on the person's approval that stands for version 3 of
// LEGION-100's primary document.
const basisOpening = " The spec step stands open on an ancestor's approval: a person's approval of the primary document of LEGION-100 (dispatch://LEGION-100/spec) stands for its version 3. " +
	"No person approved version 4 of its spec document (artifact-208)."

// An opening of the standing gate on an ancestor's approval names that approval: the ancestor, its
// document and the version the approval stands for, and says that no person approved the root's version.
// Where a person's approval of another step opens the gate while the spec step stands on a basis,
// the opening names that person's approval first and the step on the basis after it. Each holder
// took every approved version before the opening (seedTold), so none is owed news of the approved
// design and each is sent the opened message, with the clause that nothing changed since the
// version of the opening step it took (openingDelivery), as the gate messages tests seed it.
func TestAGateOpeningOnAnAncestorsApprovalNamesItAndNoPersonsApprovalOfTheRoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		steps  []record.DesignStep
		want   string
		took   map[record.DesignStep]int
		opened int
	}{
		{
			name:   "a registration on an approved basis opens the gate",
			steps:  config.DesignGateRootIssues.Steps(),
			want:   "The design gate of LEGION-208 opened: every step the deployment gates now stands open. A merge the closed gate held is released." + basisOpening,
			took:   map[record.DesignStep]int{record.DesignStepSpec: 4},
			opened: 4,
		},
		{
			name:  "a person's approval of another step opens the gate beside a step on a basis",
			steps: twoSteps(),
			want: "The design gate of LEGION-208 opened: a person approved version 2 of its criteria document (artifact-criteria), " +
				"and every step the deployment gates now stands open. A merge the closed gate held is released." + basisOpening,
			took:   map[record.DesignStep]int{record.DesignStepSpec: 4, record.DesignStepCriteria: 2},
			opened: 2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := stepsEngine(tc.steps, nil)
			seedMergingRoot(t, pool)
			seedSlot(t, pool, record.Slot{Issue: gatedRoot, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
			seedTold(t, pool, gatedRoot, record.AudienceHolder, tc.took)
			seedTold(t, pool, gatedRoot, record.AudienceArchitect, tc.took)
			if len(tc.steps) == 1 {
				// The spec step stands at a version with its reviewer, and the registration on the
				// ancestor's approval opens it.
				seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 4})
				applyMirrored(t, pool, engine, "register-on-basis", onBasis(approvedBasis(), 6))
			} else {
				// The spec step stands open on the ancestor's approval, and the criteria step at a
				// version with its reviewer, whose approval opens the gate.
				basis := *approvedBasis()
				basis.RegisteredAt = basisEngineNow
				seedGate(t, pool, record.OpenOnBasis(record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 4}, basis))
				seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, LatestVersion: 2})
				applyMirrored(t, pool, engine, "criteria-approved-2", stepApproval(gatedRoot, criteriaDoc, 2, record.EventMark{Seq: 12}))
			}

			assertRoleMessages(t, pool, gatedRoot, []record.RoleMessage{
				{Role: treeRoleToken(t, gatedRoot, claim.RoleMerger), Body: tc.want + " " + nothingChangedClause(tc.opened)},
				{Role: treeRoleToken(t, gatedRoot, claim.RoleArchitect), Body: tc.want + " " + treeNothingChangedClause(tc.opened)},
			})
		})
	}
}

// A root waiting on a person is answered by its step's opening on an ancestor's approval, by the
// end of its step's wait on the ancestor's request, or by a person's approval of the root's own
// document while the step waited, with no notice beside any of them (dispatch://INFRA-3320, R1).
func TestTheResumeOfARootWaitingOnAPersonNamesWhatItsBasisDid(t *testing.T) {
	t.Parallel()
	changes := ancestorReview(intake.DispatchArtifactChangesRequested, 4, 61, "name the rollback path")
	for _, tc := range []struct {
		name  string
		basis *record.GateBasis
		act   intake.Fact
		// read is the read of Dispatch the pending-basis seed act queues makes, nil for an act
		// that queues none.
		read *intake.PendingBasisRead
	}{
		{
			name:  "a registration on an approved basis",
			basis: approvedBasis(),
		},
		{
			name:  "the ancestor's changes request on the version the step waited on",
			basis: pendingBasis(),
			act:   changes,
			read:  new(currentRead(changes)),
		},
		{
			name:  "a person's approval of the root's own document while its step waited",
			basis: pendingBasis(),
			act:   stepApproval(gatedRoot, gateDoc, 4, askSeq(9)),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := applyFacts(t, pool, engine)
			seedIssue(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.AwaitingPerson, Generation: 1, Status: "in_progress", Rank: "U",
				HandedOver: true, LastDispatchSeq: 1, Awaiting: &record.Awaiting{Artifact: gateDoc, GateVersion: 4, Since: record.EventMark{Seq: 5}}})
			seedSlot(t, pool, record.Slot{Issue: gatedRoot, Index: 0, AdmittedAt: basisEngineNow})
			seedArchitectClaim(t, pool, gatedRoot)
			seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 4})
			seedLiveAncestor(t, pool)
			apply("register", onBasis(tc.basis, 6))
			if tc.act != nil {
				apply("act", tc.act)
			}
			if tc.read != nil {
				apply("act-read", *tc.read)
			}

			root := recordedRoot(t, pool)
			if root.Awaiting == nil || root.Awaiting.AnsweredAt == nil {
				t.Fatalf("the waiting root = %#v, want its wait answered", root.Awaiting)
			}
		})
	}
}

// The start task of a re-admission names the person's approval of an earlier version of the
// root's own document, never the version an ancestor's approval opened (admission keeps the
// person's approval alone, Admission.keepStaleApproval). Beside its request of the latest version
// it names R1's path: a registration on an approved ancestor's approval, where the root is a view
// on that ancestor (dispatch://INFRA-3320, R2).
func TestTheKeptDecisionsTaskNamesThePersonsApprovalAndR1sPath(t *testing.T) {
	t.Parallel()
	task, _ := KeptDecisionsTask(KeptGates{}, specGated, "LEGION-208",
		record.KeptDecisions{KeptApproval: record.KeptApproval{Step: record.DesignStepSpec, Approved: 2, Latest: 5}})
	want := "A person approved version 2 of the primary document, and the primary document is now at version 5. " +
		"Request approval of version 5, as skill://legion-architect/references/design-gate.md (\"The armed gate\") says. " +
		"The other way is to write LEGION-208 as a view on an approved ancestor and register the step on that ancestor's approval, as the same page says."
	if task != want {
		t.Fatalf("the start task = %q, want %q", task, want)
	}
}
