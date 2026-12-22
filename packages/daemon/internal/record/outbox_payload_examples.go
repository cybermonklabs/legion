package record

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// OnePayloadOfEachKind supplies valid payloads for tests of the outbox vocabulary.
func OnePayloadOfEachKind(issue string, at time.Time) map[OutboxKind]OutboxPayload {
	project := claim.ProjectOfKey(issue)
	const run = "0b9f5c2e-4f1d-4c8a-9d57-2f3a6e8b1c40"
	obligation := ObligationRef{Kind: "step", Subject: issue + "/default/2/implementer/1", Episode: 1}
	payloads := []OutboxPayload{
		OrdinaryStatusWrite("testing", "in_progress", ""),
		MessagePost{Body: "message"},
		Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing, Summary: "passed", Verdict: "pass", Version: 4},
		ControllerNotice{Kind: TickNotice, OpenCapabilities: []string{"secrets"}},
		SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleArchitect, Task: "Write the spec."},
		GateSeed{ArtifactID: "artifact-208", Version: 4},
		PendingBasisSeed{Step: DesignStepSpec, ArtifactID: "artifact-208", BasisArtifactID: "artifact-100", BasisVersion: 3, Ask: "ask-100", Generation: 2, RegisteredAt: at},
		ReparentSeed{Parent: project + "-301", Tree: issue, Ran: "it ran as a tree of its own"},
		LingerClose{Generation: 7},
		IssueSuspend{Tree: issue, Generation: 3, TreeGeneration: 7},
		IssueWorkspaceCheck{Tree: issue, Generation: 3, TreeGeneration: 7, Role: claim.RoleImplementer},
		IssueRelease{Tree: issue, Generation: 3, TreeGeneration: 7},
		WorkspaceRemove{Linger: 3},
		RoleMessage{Role: "legion.sjawhar-legion.LEGION-208.implementer", Body: "Pull request checks settled."},
		GatedStepsPublish{Project: project, Steps: []DesignStep{DesignStepCriteria, DesignStepSpec}},
		ProjectControllerPublish{},
		DesignGatesPublish{Issue: issue, Gates: []DesignGateDocument{{Step: DesignStepSpec, ArtifactID: "artifact-208", Holds: new(true)}}},
		RoleHoldersPublish{Issue: issue},
		StateChange{Project: project, Run: run, Issue: issue, Changes: []StateFieldChange{{Field: StateFieldPhase, Old: json.RawMessage(`null`), New: json.RawMessage(`"planning"`)}}},
		StateAdmission{Project: project, Run: run, Admission: json.RawMessage(`{}`)},
		StateBoot{Project: project, Run: run, Settings: json.RawMessage(`{}`), SchemaVersion: 20261126163320},
		IssueBranch{Generation: 2},
		TaskBranch{Generation: 2, Task: "b"},
		TaskPullRequestsClose{Generation: 1, Numbers: []int{42}, Comment: "Merged in #43."},
		TaskCopyRemove{Task: "removed", Branch: "legion/LEGION-208.removed"},
		WaitDue{ID: "a5984ee7-c342-4250-a534-cd58d340ef16"},
		CheckWakeDue{Look: 2, OpenedAt: at, WakeAt: at.Add(time.Hour), Reason: "the tester's own wake"},
		CheckLook{Look: 2, OpenedAt: at}, CheckBound{}, RetroBound{Generation: 3},
		PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren, Reason: "child is open"},
		HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer, From: phase.Reviewing, To: phase.Implementing, Count: 1, Counts: map[string]int{"reviewing-implementing": 1}, Prompt: "Read the review."},
		CapPrompt{Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer", Body: "Review cap reached."},
		UpdateAsk{Role: claim.RoleTester, Round: "pod:9d3f0c7a", Pod: "9d3f0c7a", Text: "Replace the pod."},
		MergeQueueRead{Number: 42, Head: "c0de"}, MergeQueueRemoval{Number: 42, Head: "c0de"},
		ConflictConfirm{Number: 42, Head: "c0de", FirstReadAt: at},
		MergeForwardMessage{Role: claim.RoleImplementer, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Implementing, PullRequest: 42, Why: ConflictCheckNotGreen},
		StepRecord{ID: "0b9e5c2a-7f43-5d1e-9a6b-3c4d5e6f7a8b", Task: "default", Step: 2, Kind: "step", Role: "implementer", Type: "implementation", Agent: "legion-leg-leg-1-implementer", Generation: 1},
		PlanRecord{ID: "5d6e7f80-91a2-5b3c-8d4e-5f6a7b8c9d0e", Generation: 1, Source: "default", Tasks: []PlanRecordTask{{ID: "default", Steps: []string{"planner"}}}},
		AttestationRecord{Generation: 1, Task: "default", Attester: "checks", Place: 1, Step: run, SourceHead: "c0de", ReadHead: "d00d", Verdict: "pass"},
		ClaimRelease{Session: "ses-1"}, CloseRead{Generation: 3}, CloseWaitPublish{Generation: 3},
		AgentMessage{Role: claim.RoleImplementer, Session: "ses_implementer", Text: "Thanks, that settles it."},
		MergeRead{Issue: issue, Generation: 3, Requester: RequesterPerson, Request: "issue.updated todo by user:a-person"},
		ForwardMergeRead{ID: "observation", Generation: 1, Repo: "acme/widgets", Number: 42, BaseBranch: "main", From: "c0de", Head: "d00d"},
		StackedCarryRead{Repo: "acme/widgets", Branch: "legion/LEGION-208", Base: "legion/LEGION-207.b", After: at, Commit: "c0de", Number: 42, Head: "d00d"},
		DesignNewsReconcile{}, PullRequestLinkRead{Repo: "acme/gadgets", Number: 7},
		PullRequestBranchRead{Generation: 1, Repo: "acme/gadgets", Number: 7, Branches: []string{"legion/LEGION-208"}},
		CoreOutage{Project: project, Action: "join", Item: 1, Effect: 4, Obligation: &obligation, LastError: "no start error is recorded"},
		CorePoint{Core: "workflow", Project: project, ID: 2, Due: at.UnixMilli(), Obligation: obligation, Point: "work"},
		GatewayClass{Issue: issue, SandboxUID: "test-sandbox-uid"},
	}
	result := make(map[OutboxKind]OutboxPayload, len(payloads))
	for _, payload := range payloads {
		result[payload.OutboxKind()] = payload
	}
	return result
}
