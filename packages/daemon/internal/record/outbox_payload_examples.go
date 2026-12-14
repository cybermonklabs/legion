package record

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// OnePayloadOfEachKind supplies representative rows for vocabulary and reader tests.
func OnePayloadOfEachKind(issue string, at time.Time) map[OutboxKind]OutboxPayload {
	project, _, _ := strings.Cut(issue, "-")
	const id = "0b9e5c2a-7f43-5d1e-9a6b-3c4d5e6f7a8b"
	payloads := []OutboxPayload{
		OrdinaryStatusWrite("testing", "in_progress", ""),
		MessagePost{Body: "message"},
		Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing},
		ControllerNotice{Kind: TickNotice},
		SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleArchitect},
		GateSeed{ArtifactID: "artifact", Version: 1},
		PendingBasisSeed{Step: DesignStepSpec, ArtifactID: "artifact", BasisArtifactID: "basis", BasisVersion: 1, Ask: "ask", Generation: 1, RegisteredAt: at},
		ReparentSeed{Parent: "LEGION-301", Tree: issue, Ran: "ran as a tree"},
		LingerClose{Generation: 1},
		IssueSuspend{Tree: issue, Generation: 1, TreeGeneration: 1},
		IssueWorkspaceCheck{Tree: issue, Generation: 1, TreeGeneration: 1, Role: claim.RoleImplementer},
		IssueRelease{Tree: issue, Generation: 1, TreeGeneration: 1},
		WorkspaceRemove{Linger: 1},
		RoleMessage{Role: "legion.legion.LEGION-208.implementer", Body: "message"},
		GatedStepsPublish{Project: project, Steps: []DesignStep{DesignStepSpec}},
		ProjectControllerPublish{},
		DesignGatesPublish{Issue: issue, Gates: []DesignGateDocument{{Step: DesignStepSpec, ArtifactID: "artifact"}}},
		RoleHoldersPublish{Issue: issue},
		StateChange{Project: project, Run: id, Issue: issue, Changes: []StateFieldChange{{Field: StateFieldPhase, Old: json.RawMessage(`null`), New: json.RawMessage(`"planning"`)}}},
		StateAdmission{Project: project, Run: id, Admission: json.RawMessage(`{}`)},
		StateBoot{Project: project, Run: id, Settings: json.RawMessage(`{}`), SchemaVersion: 20261126163320},
		IssueBranch{Generation: 1},
		TaskBranch{Generation: 1, Task: "default"},
		CheckWakeDue{Look: 1, Reason: "wake"},
		CheckLook{Look: 1},
		CheckBound{},
		RetroBound{Generation: 1},
		PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren, Reason: "child open"},
		HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer, From: phase.Reviewing, To: phase.Implementing, Count: 1, Prompt: "Read the review."},
		CapPrompt{Role: claim.RoleReviewer, Claim: claim.Token("legion-legion-" + strings.ToLower(issue) + "-reviewer"), Body: "Review cap reached."},
		UpdateAsk{Role: claim.RoleTester, Round: "pod:abc", Text: "Replace the pod."},
		MergeQueueRead{Number: 42, Head: "c0de"},
		MergeQueueRemoval{Number: 42, Head: "c0de"},
		ConflictConfirm{Number: 42, Head: "c0de", FirstReadAt: at},
		MergeForwardMessage{Role: claim.RoleImplementer, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Implementing, PullRequest: 42, Why: ConflictCheckNotGreen},
		StepRecord{ID: id, Task: "default", Step: 2, Kind: "step", Role: "implementer", Type: "implementation", Agent: "legion-leg-leg-1-implementer", Generation: 1},
		PlanRecord{ID: id, Generation: 1, Source: "default", Tasks: []PlanRecordTask{{ID: "default", Steps: []string{"planner"}}}},
		ClaimRelease{Session: "ses-1"},
		CloseRead{Generation: 1},
		CloseWaitPublish{Generation: 1},
		MergeRead{Issue: issue, Generation: 1, Requester: RequesterPerson, Request: "request"},
		DesignNewsReconcile{},
		PullRequestLinkRead{Repo: "acme/gadgets", Number: 7},
		PullRequestBranchRead{Generation: 1, Repo: "acme/gadgets", Number: 7, Branches: []string{"legion/" + issue}},
	}
	result := make(map[OutboxKind]OutboxPayload, len(payloads))
	for _, payload := range payloads { result[payload.OutboxKind()] = payload }
	return result
}
