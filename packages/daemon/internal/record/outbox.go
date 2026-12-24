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
)

type OutboxKind string

const (
	OutboxKindDispatchStatus           OutboxKind = "dispatch_status"
	OutboxKindDispatchMessage          OutboxKind = "dispatch_message"
	OutboxKindNotice                   OutboxKind = "notice"
	OutboxKindControllerNotice         OutboxKind = "controller_notice"
	OutboxKindSupervise                OutboxKind = "supervise"
	OutboxKindGateSeed                 OutboxKind = "gate_seed"
	OutboxKindLingerClose              OutboxKind = "linger_close"
	OutboxKindIssueSuspend             OutboxKind = "issue_suspend"
	OutboxKindWorkspaceRemove          OutboxKind = "workspace_remove"
	OutboxKindIssueBranch              OutboxKind = "issue_branch"
	OutboxKindTaskBranch               OutboxKind = "task_branch"
	OutboxKindCheckWake                OutboxKind = "check_wake"
	OutboxKindCheckLook                OutboxKind = "check_look"
	OutboxKindCheckBound               OutboxKind = "check_bound"
	OutboxKindWaitDue                  OutboxKind = "wait_due"
	OutboxKindRoleMessage              OutboxKind = "role_message"
	OutboxKindCoreOutage               OutboxKind = "core_outage"
	OutboxKindCorePoint                OutboxKind = "core_point"
	OutboxKindTaskPullRequestsClose    OutboxKind = "task_pull_requests_close"
	OutboxKindTaskCopyRemove           OutboxKind = "task_copy_remove"
	OutboxKindPhaseEnded               OutboxKind = "phase_ended"
	OutboxKindHookPrompt               OutboxKind = "hook_prompt"
	OutboxKindUpdateAsk                OutboxKind = "update_ask"
	OutboxKindIssueBundle              OutboxKind = "issue_bundle"
	OutboxKindIssueRelease             OutboxKind = "issue_release"
	OutboxKindGatedStepsPublish        OutboxKind = "gated_steps_publish"
	OutboxKindProjectControllerPublish OutboxKind = "project_controller_publish"
	OutboxKindClaimRelease             OutboxKind = "claim_release"
	OutboxKindDesignGatesPublish       OutboxKind = "design_gates_publish"
	OutboxKindMergeQueueRead           OutboxKind = "merge_queue_read"
	OutboxKindMergeQueueRemoval        OutboxKind = "merge_queue_removal"
	OutboxKindPendingBasisSeed         OutboxKind = "pending_basis_seed"
	OutboxKindReparentSeed             OutboxKind = "reparent_seed"
	OutboxKindDesignChanges            OutboxKind = "design_changes"
	OutboxKindRoleHoldersPublish       OutboxKind = "role_holders_publish"
	OutboxKindStateChange              OutboxKind = stateevent.KindChange
	OutboxKindStateAdmission           OutboxKind = stateevent.KindAdmission
	OutboxKindStateBoot                OutboxKind = stateevent.KindBoot
	OutboxKindWorkerEvent              OutboxKind = "worker_event"
	OutboxKindStepRecord               OutboxKind = "step_record"
	OutboxKindConflictConfirm          OutboxKind = "conflict_confirm"
	OutboxKindMergeForward             OutboxKind = "merge_forward"
	OutboxKindPlanRecord               OutboxKind = "plan_record"
	OutboxKindAttestationRecord        OutboxKind = "attestation_record"
	OutboxKindCloseRead                OutboxKind = "close_read"
	OutboxKindCloseWaitPublish         OutboxKind = "close_wait_publish"
	OutboxKindMergeRead                OutboxKind = "merge_read"
	OutboxKindForwardMergeRead         OutboxKind = "forward_merge_read"
	OutboxKindRetroBound               OutboxKind = "retro_bound"
	OutboxKindPullRequestLinkRead      OutboxKind = "pull_request_link_read"
	OutboxKindPullRequestBranchRead    OutboxKind = "pull_request_branch_read"
	OutboxKindAgentMessage             OutboxKind = "agent_message"
	OutboxKindCapPrompt                OutboxKind = "cap_prompt"
	OutboxKindGatewayClass             OutboxKind = "gateway_class"
)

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
	LaneLifecycle:    {OutboxKindSupervise, OutboxKindIssueSuspend, OutboxKindIssueBundle, OutboxKindIssueRelease, OutboxKindLingerClose, OutboxKindWorkspaceRemove, OutboxKindGateSeed, OutboxKindPendingBasisSeed, OutboxKindReparentSeed, OutboxKindIssueBranch, OutboxKindTaskBranch, OutboxKindTaskPullRequestsClose, OutboxKindTaskCopyRemove, OutboxKindCheckWake, OutboxKindCheckLook, OutboxKindCheckBound, OutboxKindRetroBound, OutboxKindWaitDue},
	LaneBoard:        {OutboxKindDispatchStatus, OutboxKindDispatchMessage, OutboxKindNotice, OutboxKindControllerNotice, OutboxKindRoleMessage, OutboxKindGatedStepsPublish, OutboxKindProjectControllerPublish, OutboxKindDesignGatesPublish, OutboxKindRoleHoldersPublish, OutboxKindCloseWaitPublish, OutboxKindCoreOutage},
	LaneRoleMessage:  {OutboxKindPhaseEnded, OutboxKindHookPrompt, OutboxKindCapPrompt, OutboxKindUpdateAsk, OutboxKindMergeQueueRead, OutboxKindMergeQueueRemoval, OutboxKindConflictConfirm, OutboxKindMergeForward, OutboxKindPullRequestLinkRead, OutboxKindPullRequestBranchRead, OutboxKindAgentMessage},
	LaneClaim:        {OutboxKindClaimRelease},
	LaneDocuments:    {OutboxKindDesignChanges, OutboxKindCloseRead, OutboxKindMergeRead, OutboxKindForwardMergeRead},
	LaneRecord:       {OutboxKindStepRecord, OutboxKindPlanRecord, OutboxKindAttestationRecord},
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

func HeldByProjectRelease(payload OutboxPayload, releaseRound string) bool {
	switch value := payload.(type) {
	case SuperviseRequest:
		return value.Op == "start" || value.Op == "release"
	case UpdateAsk:
		return releaseRound == "" || value.Round != releaseRound
	case ControllerNotice:
		class, _ := ControllerNoticeClass(value.Kind)
		return class != ClassAlert
	}
	switch payload.OutboxKind() {
	case OutboxKindNotice, OutboxKindRoleMessage, OutboxKindAgentMessage, OutboxKindPhaseEnded, OutboxKindHookPrompt, OutboxKindCapPrompt,
		OutboxKindMergeQueueRead, OutboxKindMergeQueueRemoval, OutboxKindConflictConfirm, OutboxKindMergeForward,
		OutboxKindCheckWake, OutboxKindCheckLook, OutboxKindCheckBound, OutboxKindWaitDue, OutboxKindIssueBundle, OutboxKindIssueRelease:
		return true
	}
	return false
}

var roleWaitKinds = []OutboxKind{
	OutboxKindNotice, OutboxKindControllerNotice, OutboxKindMergeQueueRemoval, OutboxKindMergeForward,
	OutboxKindHookPrompt, OutboxKindPhaseEnded, OutboxKindCapPrompt, OutboxKindRoleMessage, OutboxKindUpdateAsk,
}

func (k OutboxKind) WaitsForRole() bool {
	return slices.Contains(roleWaitKinds, k)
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
	{kind: OutboxKindPhaseEnded},
	{kind: OutboxKindHookPrompt},
	{kind: OutboxKindCapPrompt},
	{kind: OutboxKindRoleMessage},
	{kind: OutboxKindUpdateAsk},
	{kind: OutboxKindMergeForward},
	{kind: OutboxKindMergeQueueRemoval},
	{kind: OutboxKindAgentMessage},
	{kind: OutboxKindCheckWake},
	{kind: OutboxKindCheckLook},
	{kind: OutboxKindCheckBound},
	{kind: OutboxKindWaitDue},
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
	WriteMark  int64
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

var mergeForwardRoles = map[MergeForwardStep][]claim.Role{
	MergeForwardAsk:       {claim.RoleImplementer, claim.RoleMerger},
	MergeForwardHold:      {claim.RolePlanner, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger},
	MergeForwardLanded:    {claim.RolePlanner, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger},
	MergeForwardReview:    {claim.RoleReviewer},
	MergeForwardWithdrawn: {claim.RoleImplementer},
}

var mergeReadRequesters = []claim.Role{RequesterPerson, claim.RoleController, claim.RoleArchitect}

var validNoticeKinds = []NoticeKind{
	"phase-finished", "worker-died", "worker-stalled", "worker-silent", WorkerBackgroundStalledNotice, "held",
	"pr-merged", "pr-closed-unmerged", "pull-request-missing", "message-refused",
	"design-approved", "design-changes-requested", "carried-gate-opened",
	"basis-ended", "basis-changes-requested", "resting-root",
	"child-closed", "child-status", "children-first", "awaiting-children", "child-release-stalled", "child-not-recorded",
	"catch-up", "checks-red", "review-stuck", "status-reasserted", VolumeNearFullNotice,
	AgentDecisionNotice,
	"session-lost", "session-forgotten", "session-store-fault", ProviderErrorsNotice,
	ClaimWriteRefusedNotice,
	"task-stopped", "plan-not-taken", "retro-held",
	"pr-closed-others-open", "pr-holds-close", "pr-link-refused",
	"next-change-workspace", "worker-restarts-stopped",
	"close-waits", "check-failed", "check-unknown", "defect-reported", "next-change", CloseWaitNoResultNotice,
	CloseWaitStandingNotice, "checks-unapproved",
	WorkspaceKeptNotice, WorkspaceTakenNotice,
	WorkspaceNoReaderNotice,
	HookPromptUndeliveredNotice, BranchRefusedNotice,
	CoreObligationOwnerNotice,
	OwnerStepNotice, BaseMergedNotice, TaskJoinFailedNotice,
}

var basisNoticeKinds = []NoticeKind{"basis-ended", "basis-changes-requested", "resting-root"}

var controllerNoticeClasses = map[NoticeKind]NoticeClass{
	TriageNotice:                   ClassWake,
	SlotFreeNotice:                 ClassWake,
	TodoNotice:                     ClassWake,
	TickNotice:                     ClassWake,
	ParkedDecisionNotice:           ClassWake,
	ProjectPausedNotice:            ClassWake,
	ProjectResumedNotice:           ClassWake,
	TreeStalledNotice:              ClassWake,
	PodWaitHeldNotice:              ClassWake,
	ArchitectStalledNotice:         ClassWake,
	IntakeGaveUpNotice:             ClassWake,
	CoreObligationControllerNotice: ClassWake,
	"worker-died":                  ClassWake,
	WorkspaceKeptNotice:            ClassWake,
	WorkspaceTakenNotice:           ClassWake,
	WorkspaceNoReaderNotice:        ClassWake,
	UpdateStalledNotice:            ClassWake,
	AgentQuestionNotice:            ClassWake,
	AgentDecisionNotice:            ClassWake,
	MemoryGuardKillNotice:          ClassWake,
	ProviderErrorsNotice:           ClassWake,
	ClosedCheckFailedNotice:        ClassWake,
	ProductionCheckHeldNotice:      ClassWake,
	MergeUnreadNotice:              ClassWake,
	"held":                         ClassEscalation,
	ArchitectEscalationNotice:      ClassEscalation,
	ClaimWriteRefusedNotice:        ClassAlert,
	"session-store-fault":          ClassAlert,
	"worker-stalled":               ClassAlert,
	StallStoppedNotice:             ClassAlert,
	CoreObligationAlertNotice:      ClassAlert,
}

type OutboxRow struct {
	ID             int64
	Kind           OutboxKind
	WriteMark      int64 `json:"-"`
	Issue          string
	Payload        json.RawMessage
	Attempts       int
	NextAt         time.Time
	RetryAfterAt   *time.Time
	LastError      string
	CreatedAt      time.Time
	LeaseToken     string
	LeaseUntil     *time.Time
	HeldByPause    int64
	AwaitsPodSince *time.Time
	StateSeq       int64
	StateAt        time.Time
	StateTx        int64
	FirstPublish   *FirstPublish
}

// FirstPublish is the message, payload and dedupe key of a row's first role publish, which every
// later send of the row sends again (Postgres.KeepFirstPublish). The row's first_publish also holds
// what it knows of the listener's answer to those bytes (AnswerClass) and when it sent them, which
// OutboxSendState reads and FirstPublish does not carry, so two FirstPublish values are equal
// exactly where they name the same bytes.
type FirstPublish struct {
	Message   string `json:"message"`
	Payload   string `json:"payload"`
	DedupeKey string `json:"dedupe_key"`
}

// OutboxRetry settles one leased evaluation. NextAt preserves ordinary backoff. RetryAfterAt
// is a newly observed positive server floor, nil when this evaluation observed none. EvaluateAt
// is an explicit earlier local evaluation (expiry or a typed floor deferral), never permission
// to send. A retry without a new floor keeps the stored one. Now is the outbox's clock, which
// Postgres.RetryOutbox reads the recovery window of a row of an ended notice against
// (OutboxSendState.EndStops). NotStored marks a retry whose cause is the listener's answer that
// it stored nothing of the send (its 429 sender_rate_limited), which turns a row's kept first
// publish answered "sending" into "not stored" (AnswerNotStored).
type OutboxRetry struct {
	NextAt       time.Time
	LastError    string
	AwaitsPodAt  *time.Time
	RetryAfterAt *time.Time
	EvaluateAt   *time.Time
	Now          time.Time
	NotStored    bool
}

// OutboxSendState is the current lease, logical end and send floor read together just before
// HTTP, with what the row knows of the listener's answer to its kept first publish (Answer) and
// when it first sent those bytes (SentAt: first_publish's sent_at, else the row's created_at for a
// row kept by a build that wrote none), from which EndStops decides whether the end stops the row.
type OutboxSendState struct {
	Leased       bool
	Ended        bool
	RetryAfterAt *time.Time
	Answer       AnswerClass
	SentAt       time.Time
}

func NewOutboxRow(issue string, payload OutboxPayload, nextAt time.Time) (OutboxRow, error) {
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
	case OutboxKindNotice:
		value := Notice{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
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
	case OutboxKindIssueSuspend:
		value := IssueSuspend{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindIssueBundle:
		value := IssueWorkspaceCheck{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindIssueRelease:
		value := IssueRelease{}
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
	case OutboxKindIssueBranch:
		value := IssueBranch{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindTaskBranch:
		value := TaskBranch{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindTaskPullRequestsClose:
		value := TaskPullRequestsClose{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindTaskCopyRemove:
		value := TaskCopyRemove{}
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
	case OutboxKindCheckLook:
		value := CheckLook{}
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
	case OutboxKindWaitDue:
		value := WaitDue{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		if value.ID == "" {
			return nil, fmt.Errorf("decode outbox row %d: a wait timer needs its declaration id", row.ID)
		}
		payload = value
	case OutboxKindRetroBound:
		value := RetroBound{}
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
	case OutboxKindMergeQueueRead:
		value := MergeQueueRead{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindMergeQueueRemoval:
		value := MergeQueueRemoval{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindConflictConfirm:
		value := ConflictConfirm{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindMergeForward:
		value := MergeForwardMessage{}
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
	case OutboxKindClaimRelease:
		value := ClaimRelease{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindCloseRead:
		value := CloseRead{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindCloseWaitPublish:
		value := CloseWaitPublish{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindMergeRead:
		value := MergeRead{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindForwardMergeRead:
		value := ForwardMergeRead{}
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
	case OutboxKindPullRequestLinkRead:
		value := PullRequestLinkRead{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindPullRequestBranchRead:
		value := PullRequestBranchRead{}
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
