package record

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

type OutboxKind string

const (
	OutboxKindDispatchStatus           OutboxKind = "dispatch_status"
	OutboxKindDispatchMessage          OutboxKind = "dispatch_message"
	OutboxKindMergeUncertain           OutboxKind = "merge_uncertain"
	OutboxKindNotice                   OutboxKind = "notice"
	OutboxKindControllerNotice         OutboxKind = "controller_notice"
	OutboxKindSupervise                OutboxKind = "supervise"
	OutboxKindGateSeed                 OutboxKind = "gate_seed"
	OutboxKindLingerClose              OutboxKind = "linger_close"
	OutboxKindIssueSuspend             OutboxKind = "issue_suspend"
	OutboxKindWorkspaceRemove          OutboxKind = "workspace_remove"
	OutboxKindCheckWake                OutboxKind = "check_wake"
	OutboxKindCheckBound               OutboxKind = "check_bound"
	OutboxKindWaitDue                  OutboxKind = "wait_due"
	OutboxKindRoleMessage              OutboxKind = "role_message"
	OutboxKindCoreOutage               OutboxKind = "core_outage"
	OutboxKindCorePoint                OutboxKind = "core_point"
	OutboxKindPhaseEnded               OutboxKind = "phase_ended"
	OutboxKindHookPrompt               OutboxKind = "hook_prompt"
	OutboxKindUpdateAsk                OutboxKind = "update_ask"
	OutboxKindGatedStepsPublish        OutboxKind = "gated_steps_publish"
	OutboxKindProjectControllerPublish OutboxKind = "project_controller_publish"
	OutboxKindClaimRelease             OutboxKind = "claim_release"
	OutboxKindDesignGatesPublish       OutboxKind = "design_gates_publish"
	OutboxKindPendingBasisSeed         OutboxKind = "pending_basis_seed"
	OutboxKindReparentSeed             OutboxKind = "reparent_seed"
	OutboxKindDesignChanges            OutboxKind = "design_changes"
	OutboxKindRoleHoldersPublish       OutboxKind = "role_holders_publish"
	OutboxKindStateChange              OutboxKind = stateevent.KindChange
	OutboxKindStateAdmission           OutboxKind = stateevent.KindAdmission
	OutboxKindStateBoot                OutboxKind = stateevent.KindBoot
	OutboxKindWorkerEvent              OutboxKind = "worker_event"
	OutboxKindStepRecord               OutboxKind = "step_record"
	OutboxKindReportRead               OutboxKind = "report_read"
	OutboxKindReportReturn             OutboxKind = "report_return"
	OutboxKindPlanRecord               OutboxKind = "plan_record"
	OutboxKindAttestationRecord        OutboxKind = "attestation_record"
	OutboxKindTaskLaunchExecution      OutboxKind = workerevent.TaskLaunchExecutionKind
	OutboxKindAgentMessage             OutboxKind = "agent_message"
	OutboxKindCapPrompt                OutboxKind = "cap_prompt"
	OutboxKindGatewayClass             OutboxKind = "gateway_class"
	OutboxKindGoalCheckDue             OutboxKind = "goal_check_due"
	OutboxKindSelectedClaimRefresh     OutboxKind = "selected_claims_refresh"
	OutboxKindRoleFailure              OutboxKind = "role_failure"
)

const OutboxKindOutstandingDeliveryCheckRead OutboxKind = "outstanding_delivery_check_read"

type OutboxLane string

const (
	LaneLifecycle    OutboxLane = "lifecycle"
	LaneBoard        OutboxLane = "board"
	LaneRoleMessage  OutboxLane = "role_message"
	LaneClaim        OutboxLane = "claim"
	LaneDocuments    OutboxLane = "documents"
	LaneRecord       OutboxLane = "record"
	LaneState        OutboxLane = "state"
	LaneWorker       OutboxLane = "worker"
	LaneCorePoint    OutboxLane = "core_point"
	LaneGatewayClass OutboxLane = "gateway_class"
)

var laneKinds = map[OutboxLane][]OutboxKind{
	LaneLifecycle:    {OutboxKindSupervise, OutboxKindIssueSuspend, OutboxKindLingerClose, OutboxKindWorkspaceRemove, OutboxKindGateSeed, OutboxKindPendingBasisSeed, OutboxKindReparentSeed, OutboxKindCheckWake, OutboxKindCheckBound, OutboxKindWaitDue, OutboxKindSelectedClaimRefresh},
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	LaneBoard:        {OutboxKindDispatchStatus, OutboxKindDispatchMessage, OutboxKindNotice, OutboxKindControllerNotice, OutboxKindRoleMessage, OutboxKindGatedStepsPublish, OutboxKindProjectControllerPublish, OutboxKindDesignGatesPublish, OutboxKindRoleHoldersPublish, OutboxKindCoreOutage, OutboxKindOutstandingDeliveryCheckRead},
=======
	LaneBoard:        {OutboxKindDispatchStatus, OutboxKindDispatchMessage, OutboxKindMergeUncertain, OutboxKindNotice, OutboxKindControllerNotice, OutboxKindRoleMessage, OutboxKindGatedStepsPublish, OutboxKindProjectControllerPublish, OutboxKindDesignGatesPublish, OutboxKindRoleHoldersPublish, OutboxKindCoreOutage},
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	LaneRoleMessage:  {OutboxKindPhaseEnded, OutboxKindHookPrompt, OutboxKindCapPrompt, OutboxKindUpdateAsk, OutboxKindAgentMessage, OutboxKindReportReturn},
	LaneClaim:        {OutboxKindClaimRelease},
	LaneDocuments:    {OutboxKindDesignChanges, OutboxKindGoalCheckDue, OutboxKindReportRead},
	LaneRecord:       {OutboxKindStepRecord, OutboxKindPlanRecord, OutboxKindAttestationRecord, OutboxKindTaskLaunchExecution, OutboxKindRoleFailure},
	LaneState:        {OutboxKindStateChange, OutboxKindStateAdmission, OutboxKindStateBoot},
	LaneWorker:       {OutboxKindWorkerEvent},
	LaneCorePoint:    {OutboxKindCorePoint},
	LaneGatewayClass: {OutboxKindGatewayClass},
}

func LaneOf(kind OutboxKind) OutboxLane {
	for lane, kinds := range laneKinds {
		if slices.Contains(kinds, kind) {
			return lane
		}
	}
	return ""
}

func LaneKinds(lane OutboxLane) []OutboxKind {
	return slices.Clone(laneKinds[lane])
}

func OutboxLanes() []OutboxLane {
	return slices.Sorted(maps.Keys(laneKinds))
}

func HeldByProjectRelease(payload OutboxPayload) bool {
	switch value := payload.(type) {
	case SuperviseRequest:
		return value.Op == "start"
	case UpdateAsk:
		return true
	case ControllerNotice:
		class, _ := ControllerNoticeClass(value.Kind)
		return class != ClassAlert
	}
	switch payload.OutboxKind() {
	case OutboxKindNotice, OutboxKindRoleMessage, OutboxKindAgentMessage, OutboxKindReportReturn, OutboxKindPhaseEnded, OutboxKindHookPrompt, OutboxKindCapPrompt,
		OutboxKindCheckWake, OutboxKindCheckBound, OutboxKindWaitDue, OutboxKindMergeUncertain:
		return true
	}
	return false
}

// roleWaitKinds are the kinds whose executor publishes to one role. A controller notice is not
// one: its executor copies an issue fact to the architect, sends an alert, or ends the row.
var roleWaitKinds = []OutboxKind{
	OutboxKindNotice, OutboxKindHookPrompt, OutboxKindPhaseEnded,
	OutboxKindCapPrompt, OutboxKindRoleMessage, OutboxKindUpdateAsk,
}

func (k OutboxKind) WaitsForRole() bool {
	return slices.Contains(roleWaitKinds, k)
}

// KeptForRole reports whether a row of kind k is a message about the work of one role that waits an hour for a session
// to hold it.
func (k OutboxKind) KeptForRole() bool {
	return k == OutboxKindHookPrompt || k == OutboxKindPhaseEnded || k == OutboxKindCapPrompt
}

type LaneKey struct {
	Issue string
	Lane  OutboxLane
}

type SeedStep struct {
	Issue string
	Kind  OutboxKind
	Step  DesignStep
}

type HeldRow struct {
	OutboxRow
	WaitsOn int64
}

type pauseHold struct {
	kind OutboxKind
	op   SuperviseOp
}

var pauseHolds = []pauseHold{
	{kind: OutboxKindSupervise, op: "start"},
	{kind: OutboxKindNotice},
	{kind: OutboxKindMergeUncertain},
	{kind: OutboxKindPhaseEnded},
	{kind: OutboxKindHookPrompt},
	{kind: OutboxKindCapPrompt},
	{kind: OutboxKindRoleMessage},
	{kind: OutboxKindUpdateAsk},
	{kind: OutboxKindAgentMessage},
	{kind: OutboxKindReportReturn},
	{kind: OutboxKindCheckWake},
	{kind: OutboxKindCheckBound},
	{kind: OutboxKindWaitDue},
	{kind: OutboxKindGoalCheckDue},
}

type PauseHeldRow struct {
	OutboxRow
	Claim         claim.Token
	WaitedSeconds int64
}

type OwedStart struct {
	Issue      string
	CreatedAt  time.Time
	ID         int64
	Role       claim.Role
	Phase      phase.Phase
	Generation uint64
	LeaseToken string

	Claim      claim.Token
	Stands     bool
	OwedEffect int64
}

type OutboxPayload interface{ OutboxKind() OutboxKind }

var artifactSlug = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

var CatchUpHeldAt = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

var mergeReadRequesters = []claim.Role{RequesterPerson, claim.RoleController, claim.RoleArchitect}

var validNoticeKinds = []NoticeKind{
	"phase-finished", "worker-died", "worker-stalled", "held",
	"pr-merged", "pr-closed-unmerged", "pull-request-missing", MessageRefusedNotice,
	"design-approved", "design-changes-requested", "carried-gate-opened",
	"basis-ended", "basis-changes-requested",
	"child-closed", "child-status", "children-first", "awaiting-children", "child-release-stalled", "child-not-recorded",
	"catch-up", "checks-red", "review-stuck", "close-refused", VolumeNearFullNotice,
	AgentDecisionNotice,
	"session-lost", "session-forgotten", "session-store-fault", ProviderErrorsNotice,
	ClaimWriteRefusedNotice,
	RefreshHeldNotice,
	"task-stopped", TaskFinishedNotice, "plan-not-taken",
	"pr-closed-others-open", "pr-holds-close", "pr-link-refused",
	"next-change-workspace", "worker-restarts-stopped",
	"close-waits", "check-failed", "check-unknown", "defect-reported", "next-change", CloseWaitNoResultNotice,
	CloseWaitStandingNotice, "checks-unapproved", GoalCheckNotice, TreeStalledNotice,
	HookPromptUndeliveredNotice,
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	ClosedCheckFailedNotice,
	OwnerStepNotice, VerificationBranchEntryNotice, ProductionVerificationEndedNotice,
=======
	ClosedCheckFailedNotice, PostMergeCheckOverdueNotice,
	CoreObligationControllerNotice, ProductionCheckHeldNotice, PodWaitHeldNotice, UpdateStalledNotice,
	EventGivenUpNotice,
	OwnerStepNotice, VerificationBranchEntryNotice,
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
}

const RefreshHeldNotice NoticeKind = "refresh-held"
const VerificationBranchEntryNotice NoticeKind = "verification-branch-entry"
const ProductionVerificationEndedNotice NoticeKind = "production-verification-ended"

var basisNoticeKinds = []NoticeKind{"basis-ended", "basis-changes-requested"}

var controllerNoticeClasses = map[NoticeKind]NoticeClass{
	TickNotice:                     ClassWake,
	PodWaitHeldNotice:              ClassWake,
	TreeStalledNotice:              ClassWake,
	ArchitectStalledNotice:         ClassWake,
	CoreObligationControllerNotice: ClassWake,
	"worker-died":                  ClassWake,
	UpdateStalledNotice:            ClassWake,
	AgentQuestionNotice:            ClassWake,
	AgentDecisionNotice:            ClassWake,
	MemoryGuardKillNotice:          ClassWake,
	ProductionCheckHeldNotice:      ClassWake,
	MergeUnreadNotice:              ClassWake,
	ConversationsUnsavedNotice:     ClassWake,
	"held":                         ClassEscalation,
	ArchitectEscalationNotice:      ClassEscalation,
	ClaimWriteRefusedNotice:        ClassAlert,
	"session-store-fault":          ClassAlert,
	"worker-stalled":               ClassAlert,
	StallStoppedNotice:             ClassAlert,
}

type OutboxRow struct {
	ID               int64
	Kind             OutboxKind
	Issue            string
	Payload          json.RawMessage
	Attempts         int
	NextAt           time.Time
	LastError        string
	CreatedAt        time.Time
	LeaseToken       string
	LeaseUntil       *time.Time
	HeldByPause      int64
	AwaitsPodSince   *time.Time
	Refusals         int
	StateSeq         int64
	StateAt          time.Time
	StateTx          int64
	FirstPublish     *FirstPublish
	TaskCheckFailure *TaskCheckFailure
	// FirstPublishErr says why the first_publish the row holds does not read as a FirstPublish
	// (scanOutbox), where it does not; FirstPublish is nil then. The read of the row and of the
	// rows beside it goes on, and the outbox refuses such a row before its executor runs.
	FirstPublishErr error
	// FirstAttemptAt is when the outbox first took the row to run it (claimRowSQL), nil until then.
	FirstAttemptAt *time.Time
}

// FirstPublish is a row's first publication, which each later attempt sends again. Launch is the launch of the role
// that it is meant for, or 0 where any holder may take it.
type FirstPublish struct {
	Message          string           `json:"message"`
	Payload          string           `json:"payload"`
	DedupeKey        string           `json:"dedupe_key"`
	Launch           uint64           `json:"launch,omitempty"`
	Topic            string           `json:"topic,omitempty"`
	QueuedRole       string           `json:"queued_role,omitempty"`
	TaskNoticeTarget TaskNoticeTarget `json:"task_notice_target,omitzero"`
}

// TaskNoticeTarget keeps an uncertain send tied to the process it addressed.
type TaskNoticeTarget struct {
	claim.TaskLaunch
	BindingID         string `json:"binding_id"`
	Session           string `json:"session"`
	Role              string `json:"role"`
	WaitingForFailure bool   `json:"waiting_for_failure,omitempty"`
}

func NewOutboxRow(issue string, payload OutboxPayload, nextAt time.Time) (OutboxRow, error) {
	if due, ok := payload.(GoalCheckDue); ok {
		due.DueAt = due.DueAt.Truncate(time.Microsecond)
		payload = due
		nextAt = nextAt.Truncate(time.Microsecond)
	}
	if err := validateOutboxPayload(issue, payload); err != nil {
		return OutboxRow{}, err
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return OutboxRow{}, fmt.Errorf("encode outbox payload: %w", err)
	}
	return OutboxRow{Kind: payload.OutboxKind(), Issue: issue, Payload: encoded, NextAt: nextAt}, nil
}

func DecodeOutboxPayload(row OutboxRow) (OutboxPayload, error) {
	payload, err := decodeOutboxJSON(row)
	if err != nil {
		return nil, err
	}
	if err := validateOutboxPayload(row.Issue, payload); err != nil {
		return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
	}
	if payload.OutboxKind() != row.Kind {
		return nil, fmt.Errorf("decode outbox row %d: kind %q does not match payload kind %q", row.ID, row.Kind, payload.OutboxKind())
	}
	return payload, nil
}

func decodeOutboxJSON(row OutboxRow) (OutboxPayload, error) {
	decoder := json.NewDecoder(bytes.NewReader(row.Payload))
	decoder.DisallowUnknownFields()
	var payload OutboxPayload
	switch row.Kind {
	case OutboxKindDispatchStatus:
		value := StatusWrite{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindDispatchMessage:
		value := MessagePost{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindMergeUncertain:
		value := MergeUncertain{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindNotice:
		value := StoredNotice{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value.Notice
		if value.Proof != nil {
			payload = ClosedChildCheckNotice{Notice: value.Notice, Proof: *value.Proof}
		}
	case OutboxKindControllerNotice:
		value := ControllerNotice{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindSupervise:
		value := SuperviseRequest{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindGateSeed:
		value := GateSeed{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindPendingBasisSeed:
		value := PendingBasisSeed{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindReparentSeed:
		value := ReparentSeed{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindLingerClose:
		value := LingerClose{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindSelectedClaimRefresh:
		value := SelectedClaimRefresh{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindIssueSuspend:
		value := IssueSuspend{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindWorkspaceRemove:
		value := WorkspaceRemove{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindRoleMessage:
		value := RoleMessage{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindGatedStepsPublish:
		value := GatedStepsPublish{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindProjectControllerPublish:
		value := ProjectControllerPublish{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindDesignGatesPublish:
		value := DesignGatesPublish{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		value.Gates = slices.DeleteFunc(value.Gates, func(gate DesignGateDocument) bool {
			return !gate.Step.Valid() // kept for one release: design-gate-rows
		})
		payload = value
	case OutboxKindRoleHoldersPublish:
		value := RoleHoldersPublish{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindStateChange:
		value := StateChange{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindStateAdmission:
		value := StateAdmission{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindStateBoot:
		value := StateBoot{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindWorkerEvent:
		value := WorkerEvent{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindCheckWake:
		value := CheckWakeDue{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindCheckBound:
		value := CheckBound{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindOutstandingDeliveryCheckRead:
		value := OutstandingDeliveryCheckRead{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindWaitDue:
		value := WaitDue{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		if value.ID == "" {
			return nil, fmt.Errorf("decode outbox row %d: a wait timer needs its declaration id", row.ID)
		}
		payload = value
	case OutboxKindGoalCheckDue:
		value := GoalCheckDue{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindPhaseEnded:
		value := PhaseEnded{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindHookPrompt:
		value := HookPrompt{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindCapPrompt:
		value := CapPrompt{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindUpdateAsk:
		value := UpdateAsk{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindAgentMessage:
		value := AgentMessage{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindStepRecord:
		value := StepRecord{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindReportReturn:
		value := ReturnedReport{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindReportRead:
		value := RunReportRead{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindPlanRecord:
		value := PlanRecord{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindAttestationRecord:
		value := AttestationRecord{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindTaskLaunchExecution:
		value := TaskLaunchExecution{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindRoleFailure:
		value := RoleFailure{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindClaimRelease:
		value := ClaimRelease{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindDesignChanges:
		value := DesignNewsReconcile{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindGatewayClass:
		value := GatewayClass{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindCoreOutage:
		value := CoreOutage{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindCorePoint:
		value := CorePoint{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	default:
		return nil, fmt.Errorf("decode outbox row %d: unknown kind %q", row.ID, row.Kind)
	}
	if row.Kind == OutboxKindDispatchMessage {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(row.Payload, &fields); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		if _, ok := fields["body"]; !ok {
			return nil, fmt.Errorf("decode outbox row %d: payload has no body", row.ID)
		}
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("decode outbox row %d: payload has trailing JSON", row.ID)
		}
		return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
	}
	return payload, nil
}
