package intake

import (
	"sync"

	"github.com/sjawhar/legion/daemon/internal/engine"
)

// The handlers that own fact types: the one whose case decides what a fact of the type does.
const (
	// OwnerWorkflow is workflow.Engine.apply.
	OwnerWorkflow engine.Owner = "workflow"
	// OwnerAdmission is admission (admit.Admission.Apply and the passes it runs).
	OwnerAdmission engine.Owner = "admission"
	// OwnerMirror is the blockers mirror of Dispatch's claims.
	OwnerMirror engine.Owner = "mirror"
)

// Vocabulary is a zero value of every fact type. TestTheVocabularyNamesEveryFactType holds it to
// the package's sources: every type with Fact's method is here, and nothing else.
func Vocabulary() []Fact {
	return []Fact{
		BackwardMove{}, BasePush{}, BasisChangesRead{}, CatchUpApplied{}, CheckBound{}, CheckLookEnded{},
		CheckReport{}, CheckWakeDue{}, ChildAdoption{}, ClaimFailed{}, ClaimLaunched{}, ClaimReady{},
		ClaimWriteRefused{}, CloseChecksRead{}, CloseRoot{}, ConflictConfirmDone{}, ControllerMemoryGuardKill{},
		ControllerTick{}, CutoverMergerRepair{}, DaemonBooted{}, DefectReport{}, DefectWithdrawal{},
		DispatchApprovalMoved{}, DispatchArtifact{}, DispatchAskClosed{}, DispatchAskOpened{}, DispatchAskReply{},
		DispatchAskRestored{}, DispatchCheckState{}, DispatchClaim{}, DispatchConsumerPosition{}, DispatchIssue{},
		DispatchResultChanged{}, EntrySweep{}, ForeignIssue{}, ForwardMergeComputed{}, GateAboveDispatch{},
		GateRegistered{}, GateRequestFound{}, HandoffComplete{}, Handover{}, LingerDeadline{}, LingerExpired{},
		ListenerWake{}, MemoryGuardKill{}, MergeQueueReadDone{}, MergeRead{}, MergeSnapshotRead{}, MergeUnread{},
		OwedPass{}, OwnersAcceptanceRepair{}, P0BoundChanged{}, PendingBasisRead{}, PlanGiven{}, PodBackstopDue{},
		ProjectResumed{}, ProjectUpdated{}, PullRequestBranchReadDone{}, PullRequestChecks{}, PullRequestClosed{},
		PullRequestConflictSeen{}, PullRequestDequeued{}, PullRequestDraft{}, PullRequestLinkReadDone{},
		PullRequestMergeStateUnread{}, PullRequestMergeability{}, PullRequestMerged{}, PullRequestMissing{},
		PullRequestOpened{}, PullRequestReview{}, PullRequestReviewRequests{}, PullRequestStreamRead{},
		PullRequestSynchronized{}, PullRequestUnwatched{}, Push{}, RankDecisionRead{}, RankExpired{},
		ReparentRead{}, RestartPhase{}, RetroBoundEnded{}, RetroReport{}, RetryOrEscalate{},
		SessionLost{}, SessionStoreFault{}, SignOff{}, SignalDeadline{}, StackedCarryReadDone{}, TaskConfirmed{}, TaskJoined{},
		TaskStopped{}, VolumeNearFull{}, WaitDeclared{}, WaitDue{}, WaitNews{}, WorkerBackgroundStalled{},
		WorkerSilent{},
	}
}

// owned records who answers each fact. Workflow owns MergeRead: it records the observation,
// and admission acts on it in the same transaction. RetryUnspent applies when a handler leaves a
// refusal unspent (Result.Unspent) whose cause can clear while the event id stays the same.
// Judge applies when every delivery is judged against the store, and Final applies otherwise.
// TestEachArchitectRequestFactRetriesWhenUnspent and workflow's TestEveryHandlerThatLeavesAFactUnspentRetriesIt
// hold those policies to the handlers.
var owned = []engine.Owned{
	engine.Own[PlanGiven](OwnerWorkflow, engine.Judge),

	engine.Own[BackwardMove](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[CheckReport](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[CloseRoot](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[GateRegistered](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[HandoffComplete](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[ListenerWake](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[PendingBasisRead](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[PodBackstopDue](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[RetroReport](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[RetryOrEscalate](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[SignOff](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[TaskJoined](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[TaskStopped](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[WorkerBackgroundStalled](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[WorkerSilent](OwnerWorkflow, engine.RetryUnspent),

	engine.Own[ChildAdoption](OwnerAdmission, engine.Final),
	engine.Own[DispatchConsumerPosition](OwnerAdmission, engine.Final),
	engine.Own[ForeignIssue](OwnerAdmission, engine.Final),
	engine.Own[Handover](OwnerAdmission, engine.Final),
	engine.Own[LingerDeadline](OwnerAdmission, engine.Final),
	engine.Own[OwedPass](OwnerAdmission, engine.Final),
	engine.Own[P0BoundChanged](OwnerAdmission, engine.Final),
	engine.Own[ProjectResumed](OwnerAdmission, engine.Final),
	engine.Own[ProjectUpdated](OwnerAdmission, engine.Final),
	engine.Own[RankDecisionRead](OwnerAdmission, engine.Final),
	engine.Own[RankExpired](OwnerAdmission, engine.Final),
	engine.Own[SignalDeadline](OwnerAdmission, engine.Final),
	engine.Own[TaskConfirmed](OwnerAdmission, engine.Final),

	engine.Own[DispatchClaim](OwnerMirror, engine.Final),

	engine.Own[BasePush](OwnerWorkflow, engine.Final),
	engine.Own[BasisChangesRead](OwnerWorkflow, engine.Final),
	engine.Own[CatchUpApplied](OwnerWorkflow, engine.Final),
	engine.Own[CheckBound](OwnerWorkflow, engine.Final),
	engine.Own[CheckLookEnded](OwnerWorkflow, engine.Final),
	engine.Own[CheckWakeDue](OwnerWorkflow, engine.Final),
	engine.Own[ClaimFailed](OwnerWorkflow, engine.Final),
	engine.Own[ClaimLaunched](OwnerWorkflow, engine.Final),
	engine.Own[ClaimReady](OwnerWorkflow, engine.Final),
	engine.Own[ClaimWriteRefused](OwnerWorkflow, engine.Final),
	engine.Own[CloseChecksRead](OwnerWorkflow, engine.Final),
	engine.Own[ConflictConfirmDone](OwnerWorkflow, engine.Final),
	engine.Own[ControllerMemoryGuardKill](OwnerWorkflow, engine.Final),
	engine.Own[ControllerTick](OwnerWorkflow, engine.Final),
	engine.Own[CutoverMergerRepair](OwnerWorkflow, engine.Final),
	engine.Own[DaemonBooted](OwnerWorkflow, engine.Final),
	engine.Own[DefectReport](OwnerWorkflow, engine.Final),
	engine.Own[DefectWithdrawal](OwnerWorkflow, engine.Final),
	engine.Own[DispatchApprovalMoved](OwnerWorkflow, engine.Final),
	engine.Own[DispatchArtifact](OwnerWorkflow, engine.Final),
	engine.Own[DispatchAskClosed](OwnerWorkflow, engine.Final),
	engine.Own[DispatchAskOpened](OwnerWorkflow, engine.Final),
	engine.Own[DispatchAskReply](OwnerWorkflow, engine.Final),
	engine.Own[DispatchAskRestored](OwnerWorkflow, engine.Final),
	engine.Own[DispatchCheckState](OwnerWorkflow, engine.Final),
	engine.Own[DispatchIssue](OwnerWorkflow, engine.Final),
	engine.Own[DispatchResultChanged](OwnerWorkflow, engine.Final),
	engine.Own[EntrySweep](OwnerWorkflow, engine.Final),
	engine.Own[ForwardMergeComputed](OwnerWorkflow, engine.Final),
	engine.Own[GateAboveDispatch](OwnerWorkflow, engine.Final),
	engine.Own[GateRequestFound](OwnerWorkflow, engine.Final),
	engine.Own[LingerExpired](OwnerWorkflow, engine.Final),
	engine.Own[MemoryGuardKill](OwnerWorkflow, engine.Final),
	engine.Own[MergeQueueReadDone](OwnerWorkflow, engine.Final),
	engine.Own[MergeRead](OwnerWorkflow, engine.Final),
	engine.Own[MergeSnapshotRead](OwnerWorkflow, engine.Final),
	engine.Own[MergeUnread](OwnerWorkflow, engine.Final),
	engine.Own[OwnersAcceptanceRepair](OwnerWorkflow, engine.Final),
	engine.Own[PullRequestBranchReadDone](OwnerWorkflow, engine.Final),
	engine.Own[PullRequestChecks](OwnerWorkflow, engine.Final),
	engine.Own[PullRequestClosed](OwnerWorkflow, engine.Final),
	engine.Own[PullRequestConflictSeen](OwnerWorkflow, engine.Final),
	engine.Own[PullRequestDequeued](OwnerWorkflow, engine.Final),
	engine.Own[PullRequestDraft](OwnerWorkflow, engine.Final),
	engine.Own[PullRequestLinkReadDone](OwnerWorkflow, engine.Final),
	engine.Own[PullRequestMergeStateUnread](OwnerWorkflow, engine.Final),
	engine.Own[PullRequestMergeability](OwnerWorkflow, engine.Final),
	engine.Own[PullRequestMerged](OwnerWorkflow, engine.Final),
	engine.Own[PullRequestMissing](OwnerWorkflow, engine.Final),
	engine.Own[PullRequestOpened](OwnerWorkflow, engine.Final),
	engine.Own[PullRequestReview](OwnerWorkflow, engine.Final),
	engine.Own[PullRequestReviewRequests](OwnerWorkflow, engine.Final),
	engine.Own[PullRequestStreamRead](OwnerWorkflow, engine.Final),
	engine.Own[PullRequestSynchronized](OwnerWorkflow, engine.Final),
	engine.Own[PullRequestUnwatched](OwnerWorkflow, engine.Final),
	engine.Own[Push](OwnerWorkflow, engine.Final),
	engine.Own[ReparentRead](OwnerWorkflow, engine.Final),
	engine.Own[RestartPhase](OwnerWorkflow, engine.Final),
	engine.Own[RetroBoundEnded](OwnerWorkflow, engine.Final),
	engine.Own[SessionLost](OwnerWorkflow, engine.Final),
	engine.Own[SessionStoreFault](OwnerWorkflow, engine.Final),
	engine.Own[StackedCarryReadDone](OwnerWorkflow, engine.Final),
	engine.Own[VolumeNearFull](OwnerWorkflow, engine.Final),
	engine.Own[WaitDeclared](OwnerWorkflow, engine.Final),
	engine.Own[WaitDue](OwnerWorkflow, engine.Final),
	engine.Own[WaitNews](OwnerWorkflow, engine.Final),
}

// FactOwners is the checked owner table of every fact type, built once.
var FactOwners = sync.OnceValues(func() (*engine.Owners, error) {
	vocabulary := Vocabulary()
	kinds := make([]engine.Kind, len(vocabulary))
	for i, fact := range vocabulary {
		kinds[i] = engine.KindOf(fact)
	}
	return engine.NewOwners(kinds, owned)
})
