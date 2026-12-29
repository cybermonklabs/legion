package intake

import (
	"context"
	"encoding/json"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/subjectforms"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	OwnerWorkflow  engine.Owner = "workflow"
	OwnerAdmission engine.Owner = "admission"
	OwnerMirror    engine.Owner = "mirror"
)

func Vocabulary() []Fact {
	return []Fact{
		BackwardMove{}, BasisChangesRead{}, CatchUpApplied{}, CheckBound{}, CheckLookEnded{},
		CheckReport{}, CheckWakeDue{}, CheckWakeRescheduled{}, ChildAdoption{}, ClaimFailed{}, ClaimLaunched{}, ClaimReady{},
		ClaimWriteRefused{}, CloseRoot{}, ControllerMemoryGuardKill{},
		ControllerTick{}, DaemonBooted{}, DefectReport{}, DefectWithdrawal{},
		DispatchApprovalMoved{}, DispatchArtifact{}, DispatchAskClosed{}, DispatchAskOpened{}, DispatchAskReply{},
		DispatchAskRestored{}, DispatchCheckState{}, DispatchClaim{}, DispatchConsumerPosition{}, DispatchIssue{},
		DispatchReport{}, DispatchResultChanged{}, ForeignIssue{}, GateAboveDispatch{},
		GateRegistered{}, GateRequestFound{}, GoalCheckDue{}, HandoffComplete{}, Handover{}, KeptNotice{}, LingerDeadline{}, LingerExpired{},
		ListenerWake{}, MemoryGuardKill{},
		OlderPluginTask{}, OwedPass{}, OwnersAcceptanceRepair{}, P0BoundChanged{}, PendingBasisRead{}, PlanGiven{},
		ProjectResumed{}, ProjectUpdated{},
		RankDecisionRead{}, RankExpired{}, RankOrder{}, ReparentRead{},
		RestartPhase{}, RetroReport{}, SessionLost{}, SessionStoreFault{}, SignOff{},
		SignalDeadline{}, StopReached{}, TaskConfirmed{}, TaskStopped{}, VolumeNearFull{}, WaitDeclared{}, WaitDue{},
		WaitNews{},
	}
}

var owned = []engine.Owned{
	engine.Own[PlanGiven](OwnerWorkflow, engine.Judge),

	engine.Own[BackwardMove](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[CheckReport](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[CheckWakeRescheduled](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[CloseRoot](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[GateRegistered](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[HandoffComplete](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[ListenerWake](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[PendingBasisRead](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[RetroReport](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[SignOff](OwnerWorkflow, engine.RetryUnspent),
	engine.Own[TaskStopped](OwnerWorkflow, engine.RetryUnspent),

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
	engine.Own[RankOrder](OwnerAdmission, engine.Final),
	engine.Own[SignalDeadline](OwnerAdmission, engine.Final),
	engine.Own[TaskConfirmed](OwnerAdmission, engine.Final),

	engine.Own[DispatchClaim](OwnerMirror, engine.Final),

	engine.Own[BasisChangesRead](OwnerWorkflow, engine.Final),
	engine.Own[CatchUpApplied](OwnerWorkflow, engine.Final),
	engine.Own[CheckBound](OwnerWorkflow, engine.Final),
	engine.Own[CheckLookEnded](OwnerWorkflow, engine.Final),
	engine.Own[CheckWakeDue](OwnerWorkflow, engine.Final),
	engine.Own[ClaimFailed](OwnerWorkflow, engine.Final),
	engine.Own[ClaimLaunched](OwnerWorkflow, engine.Final),
	engine.Own[ClaimReady](OwnerWorkflow, engine.Final),
	engine.Own[ClaimWriteRefused](OwnerWorkflow, engine.Final),
	engine.Own[ControllerMemoryGuardKill](OwnerWorkflow, engine.Final),
	engine.Own[ControllerTick](OwnerWorkflow, engine.Final),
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
	engine.Own[DispatchReport](OwnerWorkflow, engine.Final),
	engine.Own[DispatchResultChanged](OwnerWorkflow, engine.Final),
	engine.Own[GateAboveDispatch](OwnerWorkflow, engine.Final),
	engine.Own[GateRequestFound](OwnerWorkflow, engine.Final),
	engine.Own[KeptNotice](OwnerWorkflow, engine.Final),
	engine.Own[LingerExpired](OwnerWorkflow, engine.Final),
	engine.Own[MemoryGuardKill](OwnerWorkflow, engine.Final),
	engine.Own[OlderPluginTask](OwnerWorkflow, engine.Final),
	engine.Own[OwnersAcceptanceRepair](OwnerWorkflow, engine.Final),
	engine.Own[ReparentRead](OwnerWorkflow, engine.Final),
	engine.Own[RestartPhase](OwnerWorkflow, engine.Final),
	engine.Own[SessionLost](OwnerWorkflow, engine.Final),
	engine.Own[SessionStoreFault](OwnerWorkflow, engine.Final),
	engine.Own[StopReached](OwnerWorkflow, engine.Final),
	engine.Own[VolumeNearFull](OwnerWorkflow, engine.Final),
	engine.Own[WaitDeclared](OwnerWorkflow, engine.Final),
	engine.Own[WaitDue](OwnerWorkflow, engine.Final),
	engine.Own[GoalCheckDue](OwnerWorkflow, engine.Final),
	engine.Own[WaitNews](OwnerWorkflow, engine.Final),
}

var FactOwners = sync.OnceValues(func() (*engine.Owners, error) {
	vocabulary := Vocabulary()
	kinds := make([]engine.Kind, len(vocabulary))
	for i, fact := range vocabulary {
		kinds[i] = engine.KindOf(fact)
	}
	return engine.NewOwners(kinds, owned)
})

type failedEventOwner struct {
	issue string
	claim claim.Token
	role  claim.Role
}

func ownerOfFailedEvent(ctx context.Context, tx pgx.Tx, message record.IntakeMessage, decoded decodedMessage) (owner failedEventOwner, unowned bool, err error) {
	subject := intakeSubject(message.Project, message.Subject)
	if strings.HasPrefix(subject, subjectforms.IssueTopicPrefix) {
		key, _, named := subjectforms.IssueEventKey(subject)
		if !named {
			return failedEventOwner{}, true, nil
		}
		if !projectIssueKey(key, message.Project) {
			_, watched := decoded.Fact.(ForeignIssue)
			return failedEventOwner{}, !watched && !strings.HasPrefix(message.EventID, rankEventID(message.Project, "")), nil
		}
		issue, err := record.NewStore().Issue(ctx, tx, key)
		if err != nil {
			return failedEventOwner{}, false, err
		}
		if issue == nil || issue.Project != message.Project {
			return failedEventOwner{}, true, nil
		}
		return failedEventOwner{issue: key, role: claim.RoleArchitect}, false, nil
	}
	project, err := claim.ProjectToken(message.Project)
	if err != nil {
		return failedEventOwner{}, false, err
	}
	owner, err = failedEventClaim(ctx, tx, message, decoded, project)
	return owner, false, err
}

func failedEventClaim(ctx context.Context, tx pgx.Tx, message record.IntakeMessage, decoded decodedMessage, project string) (failedEventOwner, error) {
	var session, role string
	switch {
	case message.Subject == legionWakeSubject:
		wake, ok := decoded.Fact.(ListenerWake)
		if !ok {
			var envelope envoyEnvelope
			if json.Unmarshal(message.Payload, &envelope) == nil && envelope.Source == "envoy" {
				fact, _ := decodeListenerWake(envelope.EventID, message.Project, envelope.Payload)
				wake, _ = fact.(ListenerWake)
			}
		}
		switch wake.Kind {
		case ListenerWakeRole:
			role = wake.Role
		case ListenerWakeAgent, ListenerWakeFollowed:
			session = wake.Session
		}
	case message.Consumer == handoffConsumerName(project):
		if handoff, err := handoffOn(message.Subject, project, message.Payload); err == nil {
			session = handoff.TargetSession
		}
	}
	if role == "" && session == "" {
		return failedEventOwner{}, nil
	}
	pods, err := new(store.Store).PodRecordsOf(message.Project)
	if err != nil {
		return failedEventOwner{}, err
	}
	var recipient supervise.Claim
	var found bool
	if role != "" {
		recipient, found, err = pods.ClaimByToken(ctx, tx, role)
	} else {
		recipient, found, err = pods.ClaimBySession(ctx, tx, session)
	}
	if err != nil || !found || !claim.KeyOfProject(message.Project, recipient.Issue) {
		return failedEventOwner{}, err
	}
	return failedEventOwner{issue: recipient.Issue, claim: recipient.Token, role: recipient.Role}, nil
}

func mayEnterWorkflow(fact Fact) bool {
	issue, ok := fact.(DispatchIssue)
	return ok && (issue.HandedOver || issue.AdmissionBound())
}
