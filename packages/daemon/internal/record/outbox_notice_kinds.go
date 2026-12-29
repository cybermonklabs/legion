package record

import (
	"fmt"
	"slices"
	"strings"
)

type NoticeKind string

const CoreObligationControllerNotice NoticeKind = "core-obligation-controller"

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
	if n.Kind == CoreObligationControllerNotice && n.Obligation == nil {
		return fmt.Errorf("a core obligation %s notice requires its obligation", n.Kind)
	}
	return nil
}

const (
	TriageNotice              NoticeKind = "triage"
	SlotFreeNotice            NoticeKind = "slot-free"
	TodoNotice                NoticeKind = "todo"
	TickNotice                NoticeKind = "tick"
	ParkedDecisionNotice      NoticeKind = "parked-decision"
	UpdateStalledNotice       NoticeKind = "update-stalled"
	AgentQuestionNotice       NoticeKind = "agent-question"
	ProviderErrorsNotice      NoticeKind = "provider-errors"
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

const EventGivenUpNotice NoticeKind = "event-given-up"

const PostMergeCheckOverdueNotice NoticeKind = "post-merge-check-overdue"

// PostMergeCheckReceipt identifies the issue and the distinct merge an overdue notice serves.
func PostMergeCheckReceipt(issue, repository string, number int, pullID int64, merge string) string {
	if pullID > 0 {
		return fmt.Sprintf("%s:pull:%d:%s", issue, pullID, strings.ToLower(merge))
	}
	return fmt.Sprintf("%s:%s#%d:%s", issue, strings.ToLower(repository), number, strings.ToLower(merge))
}

const AgentDecisionNotice NoticeKind = "agent-decision"

const OwnerStepNotice NoticeKind = "owner-step"

const CloseWaitStandingNotice NoticeKind = "close-wait-standing"

const CloseWaitNoResultNotice NoticeKind = "close-wait-no-result"

const HookPromptUndeliveredNotice NoticeKind = "hook-prompt-undelivered"

const VolumeNearFullNotice NoticeKind = "volume-near-full"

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
