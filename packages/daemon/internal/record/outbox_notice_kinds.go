package record

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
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
	TickNotice                NoticeKind = "tick"
	UpdateStalledNotice       NoticeKind = "update-stalled"
	AgentQuestionNotice       NoticeKind = "agent-question"
	ProviderErrorsNotice      NoticeKind = "provider-errors"
	ArchitectStalledNotice    NoticeKind = "architect-stalled"
	TreeStalledNotice         NoticeKind = "tree-stalled"
	PodWaitHeldNotice         NoticeKind = "pod-wait-held"
	MemoryGuardKillNotice     NoticeKind = "memory-guard-kill"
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

const MessageRefusedNotice NoticeKind = "message-refused"

// ConversationsUnsavedNotice tells the controller that the conversations of many agents are not saved.
const ConversationsUnsavedNotice NoticeKind = "conversations-unsaved"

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

// retiredControllerNoticeKinds are the controller notices an earlier release queued and this one
// no longer sends.
var retiredControllerNoticeKinds = []NoticeKind{
	"todo", "slot-free", "triage", "parked-decision", "project-paused", "project-resumed", "intake-gave-up",
	PodWaitHeldNotice, UpdateStalledNotice, MemoryGuardKillNotice, ProductionCheckHeldNotice, CoreObligationControllerNotice,
	TreeStalledNotice,
}

// RetiredNoticeOf names the kind of a queued notice that an earlier release wrote and this one settles
// unsent. Three notices of these kinds ask for an act and are still sent: a checks-red in accepting, where the
// architect waits for the reviewer's approval of the merged head, a controller's held that gives its reason, and
// an architect's held that carries no escalation, which tells of a hold the architect did not raise itself.
func RetiredNoticeOf(row OutboxRow) (NoticeKind, bool) {
	if row.Kind != OutboxKindNotice && row.Kind != OutboxKindControllerNotice {
		return "", false
	}
	var notice struct {
		Kind       NoticeKind  `json:"kind"`
		Phase      phase.Phase `json:"phase"`
		Reason     string      `json:"reason"`
		Escalation string      `json:"escalation"`
	}
	if err := json.Unmarshal(row.Payload, &notice); err != nil {
		return "", false
	}
	switch {
	case row.Kind == OutboxKindControllerNotice && notice.Kind == "held":
		return notice.Kind, notice.Reason == ""
	case row.Kind == OutboxKindControllerNotice:
		return notice.Kind, slices.Contains(retiredControllerNoticeKinds, notice.Kind)
	case notice.Kind == "held":
		return notice.Kind, notice.Escalation != ""
	case notice.Kind == "checks-red":
		return notice.Kind, notice.Phase != phase.Accepting
	default:
		return notice.Kind, notice.Kind == "pr-merged"
	}
}

// SettleRetiredControllerNotice clears what a queued controller notice of a retired kind held, in the
// transaction that deletes the notice. A tree-stalled notice held its root's quiet-tree marker, which keeps
// back a second notice of the same stall: once the marker is clear, the next admission pass tells the root's
// architect if the tree is still quiet.
func SettleRetiredControllerNotice(ctx context.Context, tx pgx.Tx, row OutboxRow) error {
	if kind, retired := RetiredNoticeOf(row); !retired || kind != TreeStalledNotice {
		return nil
	}
	if _, err := tx.Exec(ctx, `update issues i set tree_stalled_told_at = null
		from outbox o where o.id = $1 and i.project = o.project and i.key = o.issue and i.tree = i.key`, row.ID); err != nil {
		return fmt.Errorf("clear the quiet-tree marker of %s: %w", row.Issue, err)
	}
	return nil
}
