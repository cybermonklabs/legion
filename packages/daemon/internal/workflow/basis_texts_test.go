package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// The records that turn an approval into facts never say that a person approved the root's own
// document for a step an ancestor's approval opened (dispatch://INFRA-3320, R2): the messages a
// gate's opening sends the roles of the tree (tellGateMoved), the resume task of a root waiting on
// a person (resumeTask), and the start task of a re-admission (KeptDecisionsTask).

// basisOpened is opened, the message of an opening of LEGION-208's gate, naming the spec step, at
// version 4 of artifact-208, as standing open on the person's approval that stands for version 3
// of LEGION-100's primary document (GateMovedRecord.Bases): no person approved version 4.
func basisOpened(opened texts.GateMovedRecord) texts.GateMovedRecord {
	opened.Bases = []texts.BasisStep{{Step: string(record.DesignStepSpec), Document: "dispatch://LEGION-208/spec", Version: 4,
		BasisIssue: "LEGION-100", BasisDocument: "dispatch://LEGION-100/spec", BasisVersion: 3}}
	return opened
}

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
		name  string
		steps []record.DesignStep
		// opened is the message the opening sends: the gate opened, by the step whose approval opened
		// it, with the spec step named as standing open on the ancestor's approval (Bases).
		opened texts.GateMovedRecord
		// took is the version of the opening step each holder took.
		took map[record.DesignStep]int
		// unchanged is that version.
		unchanged int
	}{
		{
			name:      "a registration on an approved basis opens the gate",
			steps:     config.DesignGateRootIssues.Steps(),
			opened:    basisOpened(gateMoved(record.DesignStepSpec, gateDoc, 4, true)),
			took:      map[record.DesignStep]int{record.DesignStepSpec: 4},
			unchanged: 4,
		},
		{
			name:      "a person's approval of another step opens the gate beside a step on a basis",
			steps:     twoSteps(),
			opened:    basisOpened(gateMoved(record.DesignStepCriteria, criteriaDoc, 2, true)),
			took:      map[record.DesignStep]int{record.DesignStepSpec: 4, record.DesignStepCriteria: 2},
			unchanged: 2,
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

			assertRoleMessages(t, pool, gatedRoot, []roleTold{
				toldMed(treeRoleToken(t, gatedRoot, claim.RoleMerger), unchangedSince(tc.opened, tc.unchanged)),
				toldMed(treeRoleToken(t, gatedRoot, claim.RoleArchitect), unchangedSince(tc.opened, tc.unchanged)),
			})
		})
	}
}

// A root waiting on a person is answered by its step's opening on an ancestor's approval, or by
// the end of its step's wait on the ancestor's request, with no notice beside either, so its
// resume task is what tells it; the wait's recorded answer carries what the resume names
// (dispatch://INFRA-3320, R1). An opening names the ancestor's approval and says no person approved
// the root's version. An end names the act, the ancestor's document and its version, and not a
// person's changes request on the root's document. A person's approval of the root's own document
// while the step waited names that approval and then the end of the wait.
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
		// check holds the resume record to what the case says.
		check func(t *testing.T, resume texts.RootResumeRecord)
	}{
		{
			// The ancestor's approval opened the spec step at version 4, which a person approved
			// version 3 of the ancestor's primary document to hold open: the act is the approval
			// the basis gave (basis: opened), the gate is open and the resume is the design-approved
			// wake, and it names no end of a wait.
			name:  "a registration on an approved basis",
			basis: approvedBasis(),
			check: func(t *testing.T, resume texts.RootResumeRecord) {
				if resume.Act != texts.ActApproved || resume.Version != 4 || resume.Basis != texts.BasisOpened || resume.BasisDocument != "dispatch://LEGION-100/spec" ||
					resume.BasisVersion != 3 || resume.GateOpen == nil || !*resume.GateOpen || len(resume.Kept()) != 1 || len(resume.BasisEnded) != 0 {
					t.Errorf("the resume = %+v, want act approved at version 4 on the basis opened by version 3 of dispatch://LEGION-100/spec, the gate open, and no end of a wait", resume)
				}
			},
		},
		{
			// The ancestor's changes request ended the wait of the spec step on its approval request:
			// the act is the end of that wait, with the daemon's record of it, and no person's changes
			// request on the root's own document, whose reason block it carries none of.
			name:  "the ancestor's changes request on the version the step waited on",
			basis: pendingBasis(),
			act:   changes,
			read:  new(currentRead(changes)),
			check: func(t *testing.T, resume texts.RootResumeRecord) {
				if resume.Act != texts.ActBasisEnded || len(resume.BasisEnded) != 1 || resume.Reason != nil ||
					!strings.Contains(resume.BasisEnded[0], "user:alice requested changes on version 4 of the primary document of LEGION-100") ||
					!strings.Contains(resume.BasisEnded[0], "no longer waits on approval request ask-100") {
					t.Errorf("the resume = %+v, want act basis_ended with the ancestor's changes request on version 4 of dispatch://LEGION-100/spec as its one end, and no reason", resume)
				}
			},
		},
		{
			// A person approved the root's own document while the step waited on the ancestor's
			// request: the act is that approval, which the gate stands open on, and the end of the
			// wait follows it.
			name:  "a person's approval of the root's own document while its step waited",
			basis: pendingBasis(),
			act:   stepApproval(gatedRoot, gateDoc, 4, askSeq(9)),
			check: func(t *testing.T, resume texts.RootResumeRecord) {
				if resume.Act != texts.ActApproved || resume.Version != 4 || resume.Basis != "" || resume.GateOpen == nil || !*resume.GateOpen || len(resume.Kept()) != 1 ||
					len(resume.BasisEnded) != 1 || !strings.Contains(resume.BasisEnded[0], "user:alice approved version 4 of the primary document of LEGION-208") {
					t.Errorf("the resume = %+v, want act approved at version 4 with the gate open, no basis, and the end of the wait by user:alice's approval of version 4 of dispatch://LEGION-208/spec", resume)
				}
			},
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
			gates := gatesOf(t, pool, gatedRoot)
			resume := RootResume(gatedRoot, *root.Awaiting, stepInQuestion(engine.cfg.Steps, gates), gates, nil, true)
			t.Logf("the resume:\n%s", taskText(resume))
			tc.check(t, resume)
		})
	}
}

// The start task of a re-admission names the person's approval of an earlier version of the
// root's own document, never the version an ancestor's approval opened (admission keeps the
// person's approval alone, Admission.keepStaleApproval): its approval fields name the step, the
// document, the version a person approved and the version the document has reached since, and
// the root architect's prompt gives the two ways on: request approval of the latest version, or
// write the root as a view on an approved ancestor and register the step on that ancestor's
// approval (dispatch://INFRA-3320, R2). A task with no approval kept names neither.
func TestTheKeptDecisionsTaskNamesThePersonsApprovalAndR1sPath(t *testing.T) {
	t.Parallel()
	task, kept := KeptDecisionsTask(KeptGates{}, specGated, "LEGION-208",
		record.KeptDecisions{KeptApproval: record.KeptApproval{Step: record.DesignStepSpec, Approved: 2, Latest: 5}})
	rec := KeptDecisionsOf("LEGION-208", kept)
	if rec.ApprovalStep != string(record.DesignStepSpec) || rec.ApprovalDocument != "dispatch://LEGION-208/spec" || rec.Approved != 2 || rec.Latest != 5 || len(rec.Kept) != 0 {
		t.Fatalf("the start task's record = %+v, want the approval of version 2 of the spec document with the document at version 5, and no decision", rec)
	}
	if fields := readTaskOf(t, task).fields; fields["approval_step"] != "spec" || fields["approved"] != "2" || fields["latest"] != "5" {
		t.Fatalf("the start task names %v, want approval_step spec, approved 2 and latest 5", fields)
	}
	decided, kept := KeptDecisionsTask(KeptGates{}, specGated, "LEGION-208", record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: "dispatch://LEGION-208/spec",
		Decision: record.DecisionDesignApproved, Actor: "user:alice"}}})
	if rec := KeptDecisionsOf("LEGION-208", kept); rec.ApprovalStep != "" || rec.Approved != 0 {
		t.Fatalf("the start task %q with no approval kept names the approval %q at version %d", decided, rec.ApprovalStep, rec.Approved)
	}
}
