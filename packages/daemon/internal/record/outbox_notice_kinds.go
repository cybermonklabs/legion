package record

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

type NoticeKind string

// WorkerBackgroundStalledNotice tells the architect about a long activity hold on its issue.
const WorkerBackgroundStalledNotice NoticeKind = "worker-background-stalled"

// ParentEscalationNotice begins above the architect that requested help.
const ParentEscalationNotice NoticeKind = "parent-escalation"

// EventGivenUpNotice tells the owner of an event that intake could not process it.
const EventGivenUpNotice NoticeKind = "event-given-up"

// RoutedEscalationReceiptPrefix plus the target is the processed-events source for a legacy
// controller copy whose target action was recorded. Its event ID is the copy's OutboxPublishKey.
const RoutedEscalationReceiptPrefix = "routed-escalation:"

// An open obligation is the owner's to act on; a missing role or model is the issue architect's.
// The controller and alert kinds remain readable only to settle rows queued by older daemons.
const (
	CoreObligationOwnerNotice      NoticeKind = "core-obligation-owner"
	CoreObligationControllerNotice NoticeKind = "core-obligation-controller"
	CoreObligationConfigNotice     NoticeKind = "core-obligation-config"
	CoreObligationAlertNotice      NoticeKind = "core-obligation-alert"
)

type ObligationRef struct {
	Kind    string `json:"kind"`
	Subject string `json:"subject"`
	Episode int64  `json:"episode"`
}

func (ref *ObligationRef) validate() error {
	if ref != nil && (strings.TrimSpace(ref.Kind) == "" || strings.TrimSpace(ref.Subject) == "" || ref.Episode <= 0) {
		return fmt.Errorf("an obligation requires its kind, subject and positive episode")
	}
	return nil
}

type ControllerNotice Notice

func (ControllerNotice) OutboxKind() OutboxKind { return OutboxKindControllerNotice }

func (n ControllerNotice) validateObligation() error {
	if err := n.Obligation.validate(); err != nil {
		return err
	}
	if (n.Kind == CoreObligationControllerNotice || n.Kind == CoreObligationAlertNotice) && n.Obligation == nil {
		return fmt.Errorf("a core obligation %s notice requires its obligation", n.Kind)
	}
	return nil
}

const (
	TriageNotice              NoticeKind = "triage"
	SlotFreeNotice            NoticeKind = "slot-free"
	TodoNotice                NoticeKind = "todo"
	TickNotice                NoticeKind = "tick"
	UpdateStalledNotice       NoticeKind = "update-stalled"
	AgentQuestionNotice       NoticeKind = "agent-question"
	ProviderErrorsNotice      NoticeKind = "provider-errors"
	TreeStalledNotice         NoticeKind = "tree-stalled"
	ArchitectStalledNotice    NoticeKind = "architect-stalled"
	PodWaitHeldNotice         NoticeKind = "pod-wait-held"
	MemoryGuardKillNotice     NoticeKind = "memory-guard-kill"
	ProjectPausedNotice       NoticeKind = "project-paused"
	ProjectResumedNotice      NoticeKind = "project-resumed"
	IntakeGaveUpNotice        NoticeKind = "intake-gave-up"
	ClosedCheckFailedNotice   NoticeKind = "closed-check-failed"
	MergeUnreadNotice         NoticeKind = "merge-unread"
	ClaimWriteRefusedNotice   NoticeKind = "claim-write-refused"
	ArchitectEscalationNotice NoticeKind = "architect-escalation"
	StallStoppedNotice        NoticeKind = "stall-stopped"
)

const ProductionCheckHeldNotice NoticeKind = "production-check-held"

type ArchitectStallArm string

const (
	ArchitectTookNothing      ArchitectStallArm = "took-nothing"
	ArchitectClaimUnreachable ArchitectStallArm = "claim-unreachable"
	ArchitectSlowBeforeGate   ArchitectStallArm = "slow-before-gate"
)

func (a ArchitectStallArm) Words() string {
	switch a {
	case ArchitectTookNothing:
		return "the architect took nothing"
	case ArchitectClaimUnreachable:
		return "the architect's claim cannot be reached"
	case ArchitectSlowBeforeGate:
		return "the root is slow before its gate"
	}
	return string(a)
}

type ArchitectStall struct {
	Issue      string
	Tree       string
	Generation uint64
	Arm        ArchitectStallArm
	At         time.Time
}

// AgentDecisionNotice names a person's decision on an ask a stopped agent opened — their answer to
// it, or their reply that hands it back to the agent — which the daemon's answer loop passed on,
// with its account (Notice.AgentDecision) and the agent's role, once per decision. It is an
// architect's notice, sent to the architect that owns the agent's issue while that architect holds
// its role, and the controller's otherwise, in a controller notice row of the same kind.
const AgentDecisionNotice NoticeKind = "agent-decision"

// NoticePerClaim is whether one unpublished controller notice of kind stands per claim — the
// issue, the role and the claim that name it (Notice.Claim, none for the role's own claim) —
// rather than one per project (admit.Admission.wakeController reads it before it queues a wake).
//
// A tree-stalled notice names one root whose tree has stopped, and carries no role: the stall
// is the whole tree's and not one agent's. So its key is the issue alone, which is what an
// empty role gives it — the role is a term the pending read leaves out when the caller names
// none (Store.ControllerNoticePending) — and the issue is the tree's root. It is keyed that way
// because a project can have two trees stopped at once, which is the very shape its controller
// most needs to read: keyed per project, the second tree's notice would be dropped for as long
// as the first tree's waited in the outbox, and no pass could tell the controller of it until
// that first notice was published.
func NoticePerClaim(kind NoticeKind) bool {
	return kind == ProviderErrorsNotice || kind == TreeStalledNotice
}

// A kind this release retired: nothing here queues one, and a row of one that an earlier release
// left is retired by the sender on this stored kind, before any decode, so a row whose fields or
// class this release no longer has is retired instead of refused. A release that retires another
// kind adds it here.
func RetiredControllerNoticeKind(kind NoticeKind) bool {
	return kind == ArchitectEscalationNotice || kind == StallStoppedNotice || kind == "parked-decision" ||
		kind == TickNotice || kind == TriageNotice || kind == TodoNotice || kind == SlotFreeNotice ||
		kind == TreeStalledNotice || kind == "worker-died" ||
		kind == ProjectPausedNotice || kind == ProjectResumedNotice ||
		kind == ArchitectStalledNotice || kind == IntakeGaveUpNotice || kind == ProviderErrorsNotice ||
		kind == MemoryGuardKillNotice || kind == CoreObligationControllerNotice || kind == ClaimWriteRefusedNotice ||
		kind == PodWaitHeldNotice || kind == UpdateStalledNotice || kind == WorkspaceKeptNotice ||
		kind == WorkspaceTakenNotice || kind == WorkspaceNoReaderNotice || kind == ClosedCheckFailedNotice ||
		kind == MergeUnreadNotice || kind == ProductionCheckHeldNotice || kind == "session-store-fault" ||
		kind == "worker-stalled" || kind == CoreObligationAlertNotice || kind == "held" ||
		kind == AgentQuestionNotice || kind == AgentDecisionNotice
}

// A retired kind whose words reach no other reader: the row the released route wrote was their
// only copy, so the sender keeps them in its log before it deletes the row. A retired kind whose
// words still reach a reader elsewhere stays out of here, and its row goes without a line. A
// release that adds a kind here says in its pull request why that kind's words reach nobody else.
func RetiredNoticeHasNoOtherReader(kind NoticeKind) bool {
	return kind == ArchitectEscalationNotice || kind == StallStoppedNotice ||
		kind == MemoryGuardKillNotice || kind == PodWaitHeldNotice ||
		kind == WorkspaceKeptNotice || kind == WorkspaceTakenNotice
}

type StoredNotice struct {
	Kind   NoticeKind `json:"kind"`
	Role   string     `json:"role"`
	Reason string     `json:"reason"`
}

// What a notice row says of itself, read without the strict decode of DecodeOutboxPayload, which
// a row of a retired kind can no longer pass.
func StoredNoticeOf(row OutboxRow) StoredNotice {
	var stored StoredNotice
	if err := json.Unmarshal(row.Payload, &stored); err != nil {
		return StoredNotice{}
	}
	return stored
}

const WorkspaceNoReaderNotice NoticeKind = "workspace-no-reader"

const OwnerStepNotice NoticeKind = "owner-step"

const CloseWaitStandingNotice NoticeKind = "close-wait-standing"

const CloseWaitNoResultNotice NoticeKind = "close-wait-no-result"

const HookPromptUndeliveredNotice NoticeKind = "hook-prompt-undelivered"

const VolumeNearFullNotice NoticeKind = "volume-near-full"

const WorkspaceKeptNotice NoticeKind = "workspace-kept"

const WorkspaceTakenNotice NoticeKind = "workspace-taken"

func validNoticeKind(kind NoticeKind) bool {
	return slices.Contains(validNoticeKinds, kind)
}

func basisNoticeKind(kind NoticeKind) bool {
	return slices.Contains(basisNoticeKinds, kind)
}

type NoticeClass string

const (
	ClassWake       NoticeClass = "wake"
	ClassEscalation NoticeClass = "escalation"
	ClassAlert      NoticeClass = "alert"
)

func ControllerNoticeClass(kind NoticeKind) (NoticeClass, bool) {
	class, classed := controllerNoticeClasses[kind]
	return class, classed
}
