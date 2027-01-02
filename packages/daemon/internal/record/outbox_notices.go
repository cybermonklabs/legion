package record

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	wireevents "github.com/sjawhar/envoy/dispatchwire/events"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type Notice struct {
	Kind             NoticeKind          `json:"kind"`
	Role             claim.Role          `json:"role,omitempty"`
	TreeGeneration   uint64              `json:"treeGeneration,omitempty"`
	Claim            claim.Token         `json:"claim,omitempty"`
	Phase            phase.Phase         `json:"phase,omitempty"`
	Summary          string              `json:"summary,omitempty"`
	Verdict          string              `json:"verdict,omitempty"`
	Version          int                 `json:"version,omitempty"`
	Reason           string              `json:"reason,omitempty"`
	Topic            string              `json:"topic,omitempty"`
	Obligation       *ObligationRef      `json:"obligation,omitempty"`
	GoalCheck        *NoticeGoalCheck    `json:"goalCheck,omitempty"`
	Failure          *NoticeFailure      `json:"failure,omitempty"`
	Escalation       string              `json:"escalation,omitempty"`
	StoppedBy        claim.Token         `json:"stoppedBy,omitempty"`
	Resends          int                 `json:"resends,omitempty"`
	PacedAt          time.Time           `json:"paced_at,omitzero"`
	PacedFrom        time.Time           `json:"paced_from,omitzero"`
	PacedTurns       int                 `json:"paced_turns,omitempty"`
	PacedDue         time.Time           `json:"paced_due,omitzero"`
	PacedPassedBy    int                 `json:"paced_passed_by,omitempty"`
	PacedLeftAhead   int                 `json:"paced_left_ahead,omitempty"`
	PacedLate        time.Duration       `json:"paced_late,omitempty"`
	ResendOf         int64               `json:"resend_of,omitempty"`
	CatchUp          *CatchUp            `json:"catch_up,omitempty"`
	OpenCapabilities []string            `json:"openCapabilities,omitempty"`
	Question         *AgentQuestion      `json:"question,omitempty"`
	AgentDecision    *AgentDecision      `json:"agent_decision,omitempty"`
	Blocked          []BlockedIssue      `json:"blocked,omitempty"`
	Held             []HeldIssue         `json:"held,omitempty"`
	Slots            *SlotsReading       `json:"slots,omitempty"`
	Actor            string              `json:"actor,omitempty"`
	Ref              string              `json:"ref,omitempty"`
	Review           EventMark           `json:"review,omitzero"`
	Artifact         string              `json:"artifact,omitempty"`
	Decision         DecisionKind        `json:"decision,omitempty"`
	Root             string              `json:"root,omitempty"`
	Update           *UpdateStalled      `json:"update,omitempty"`
	Volume           *VolumeNearFull     `json:"volume,omitempty"`
	OwnerStep        *NoticeStep         `json:"ownerStep,omitempty"`
	HeldSince        *time.Time          `json:"heldSince,omitempty"`
	TaskFinished     *NoticeTaskFinished `json:"taskFinished,omitempty"`
	GitHubReview     *GitHubReviewNotice `json:"github_review,omitempty"`
}

func NewWorkerWarningRow(ctx context.Context, tx pgx.Tx, records Store, worker claim.Token, issue, reason string, at time.Time) (OutboxRow, error) {
	notice := Notice{Kind: MessageRefusedNotice, Role: claim.RoleArchitect, Reason: reason}
	key, held := worker.IssueKey()
	slot, _ := worker.Slot()
	if held && key == issue && slot != claim.Agent(claim.RoleArchitect) {
		team, err := records.Issue(ctx, tx, issue)
		if err != nil {
			return OutboxRow{}, err
		}
		if team != nil {
			project, err := claim.ProjectToken(team.Project)
			if err != nil {
				return OutboxRow{}, err
			}
			architect, err := claim.NewToken(project, issue, claim.RoleArchitect)
			if err != nil {
				return OutboxRow{}, err
			}
			run, err := records.RoleRun(ctx, tx, architect, *team, claim.RoleArchitect)
			if err != nil {
				return OutboxRow{}, err
			}
			hasArchitect := run.Claim != nil || run.StartQueued()
			if !hasArchitect {
				phases, err := records.Phases(ctx, tx, issue)
				if err != nil {
					return OutboxRow{}, err
				}
				hasArchitect = ArchitectRow(phases).Entry != 0
			}
			if hasArchitect {
				notice.Topic = core.RoleTopicPrefix + string(architect)
			}
		}
	}
	return NewOutboxRow(issue, notice, at)
}

func (n Notice) WorkerWarningFor(architect claim.Token) bool {
	return n.Kind == MessageRefusedNotice && n.Topic == core.RoleTopicPrefix+string(architect)
}

// GitHubReviewNotice keeps the full review and the issue its attribution named.
type GitHubReviewNotice struct {
	SourceIssue    string `json:"source_issue"`
	SourceEvent    int64  `json:"source_event,omitempty"`
	SourceRevision int64  `json:"source_revision,omitempty"`
	wireevents.GitHubReviewSubmitted
}

type ClosedChildNoticeProof struct {
	Parent      string `json:"parent"`
	ParentTask  string `json:"parent_task"`
	Tree        string `json:"tree"`
	Generation  uint64 `json:"generation"`
	CloseEvent  int64  `json:"close_event"`
	CloseSeq    int64  `json:"close_seq"`
	ResultEvent int64  `json:"result_event"`
	ResultSeq   int64  `json:"result_seq"`
	ResultID    string `json:"result_id"`
}

// ClosedChildCheckNotice is the outbox representation. Only its Notice is sent.
type ClosedChildCheckNotice struct {
	Notice
	Proof ClosedChildNoticeProof `json:"closed_child"`
}

// StoredNotice is what a row of the kind notice stores. Each pointer beside Notice marks a payload
// type of its own, which another executor sends.
type StoredNotice struct {
	Notice
	Proof *ClosedChildNoticeProof `json:"closed_child,omitempty"`
}

func (n Notice) validateObligation() error {
	if err := n.Obligation.validate(); err != nil {
		return err
	}
	if n.Claim != "" && n.Kind != RefreshHeldNotice {
		return fmt.Errorf("a %s notice names a claim; only a held refresh notice does", n.Kind)
	}
	return nil
}

type NoticeStep supervise.OwnerStepRun

func (s NoticeStep) StepPlace() StepPlace {
	return StepPlace{Task: s.Task, Kind: s.Kind, Place: s.Place}
}

type VolumeNearFull struct {
	PodUID              string          `json:"podUid"`
	Trimmer             string          `json:"trimmer"`
	Episode             int             `json:"episode"`
	RaisedBy            string          `json:"raisedBy"`
	UsedBytes           int64           `json:"usedBytes"`
	FreeBytes           int64           `json:"freeBytes"`
	FreedBytes          int64           `json:"freedBytes"`
	StopReason          string          `json:"stopReason"`
	RefusedReads        []string        `json:"refusedReads,omitempty"`
	RefusedReadsOmitted int             `json:"refusedReadsOmitted,omitempty"`
	Sizes               []VolumeSize    `json:"sizes"`
	SizesOmitted        int             `json:"sizesOmitted,omitempty"`
	SizesAt             time.Time       `json:"sizesAt"`
	SizesPartial        bool            `json:"sizesPartial,omitempty"`
	SizesMissing        []VolumeMissing `json:"sizesMissing,omitempty"`
	SizesMissingOmitted int             `json:"sizesMissingOmitted,omitempty"`
	Faults              []string        `json:"faults,omitempty"`
	FaultsOmitted       int             `json:"faultsOmitted,omitempty"`
	SwitchedOff         bool            `json:"switchedOff,omitempty"`
}

// VolumeSize carries the hard-link marker into notice formatting. The queued notice stores this detail in Reason.
type VolumeSize struct {
	Path                 string `json:"path"`
	Bytes                int64  `json:"bytes"`
	BytesOverHour        int64  `json:"bytesOverHour"`
	BytesOverDay         int64  `json:"bytesOverDay"`
	Refused              string `json:"refused,omitempty"`
	Refusals             int    `json:"refusals,omitempty"`
	HardLinkLimitReached bool   `json:"-"`
}

type VolumeMissing struct {
	Path   string `json:"path"`
	Reason string `json:"reason,omitempty"`
}

func (v VolumeNearFull) MarshalJSON() ([]byte, error) {
	type wire VolumeNearFull
	out := wire(v)
	if out.Sizes == nil {
		out.Sizes = []VolumeSize{}
	}
	return json.Marshal(out)
}

type AgentQuestion struct {
	ID      string               `json:"id"`
	Issue   string               `json:"issue"`
	Session string               `json:"session"`
	Asker   string               `json:"asker"`
	Ref     string               `json:"ref"`
	Text    string               `json:"text"`
	Writes  []AgentQuestionWrite `json:"writes,omitempty"`
}

type AgentQuestionWrite struct {
	Seq        int    `json:"seq"`
	Command    string `json:"command"`
	Repository string `json:"repository"`
	Exit       *int   `json:"exit"`
}

type AgentDecision struct {
	ID      string `json:"id"`
	Issue   string `json:"issue"`
	Session string `json:"session"`
	Asker   string `json:"asker"`
	Ref     string `json:"ref"`
	Text    string `json:"text"`
}

const AgentQuestionTextLimit = 2000

func AgentQuestionText(text, ref string) string { return cutNoticeText(text, ref, "question") }

func AgentDecisionText(text, ref string) string { return cutNoticeText(text, ref, "decision") }

func cutNoticeText(text, ref, what string) string {
	runes := 0
	for i := range text {
		if runes == AgentQuestionTextLimit {
			return text[:i] + fmt.Sprintf("\n\n[cut: the %s is %d characters; the first %d are shown, the whole %s is at %s]",
				what, AgentQuestionTextLimit+utf8.RuneCountInString(text[i:]), AgentQuestionTextLimit, what, ref)
		}
		runes++
	}
	return text
}

type NoticeFailure struct {
	Cause          string        `json:"cause"`
	Detail         string        `json:"detail,omitempty"`
	LaunchFailures FailureBudget `json:"launchFailures"`
	Deaths         FailureBudget `json:"deaths"`
	PromptFailures FailureBudget `json:"promptFailures"`
	PromptRetires  FailureBudget `json:"promptRetires"`
	Death          string        `json:"death,omitempty"`
	StartFailure   string        `json:"startFailure,omitempty"`
}

type FailureBudget struct {
	Count int `json:"count"`
	Limit int `json:"limit"`
}

type UpdateStalled struct {
	Round   string          `json:"round"`
	Pod     string          `json:"pod,omitempty"`
	Reasons string          `json:"reasons"`
	Waiting []UpdateWaiting `json:"waiting"`
}

type UpdateWaiting struct {
	Claim    string     `json:"claim"`
	Role     claim.Role `json:"role,omitempty"`
	State    string     `json:"state"`
	Answered bool       `json:"answered,omitempty"`
}

func (u UpdateStalled) MarshalJSON() ([]byte, error) {
	type wire UpdateStalled
	out := wire(u)
	if out.Waiting == nil {
		out.Waiting = []UpdateWaiting{}
	}
	return json.Marshal(out)
}

type BlockedIssue struct {
	Issue     string   `json:"issue"`
	BlockedBy []string `json:"blockedBy"`
	Cycle     string   `json:"cycle,omitempty"`
}

func (b BlockedIssue) MarshalJSON() ([]byte, error) {
	type wire BlockedIssue
	out := wire(b)
	if out.BlockedBy == nil {
		out.BlockedBy = []string{}
	}
	return json.Marshal(out)
}

type CatchUp struct {
	Generation uint64 `json:"generation"`
	Launch     uint64 `json:"launch"`
	Relaunch   string `json:"relaunch,omitempty"`
	CatchUpTree
	Decided string         `json:"decided,omitempty"`
	Kept    *KeptDecisions `json:"kept,omitempty"`
}

type CatchUpTree struct {
	HandedOver bool           `json:"handed_over,omitempty"`
	Carried    bool           `json:"carried,omitempty"`
	Gates      []CatchUpGate  `json:"gates"`
	Issues     []CatchUpIssue `json:"issues"`
}

type CatchUpGate struct {
	Step         DesignStep    `json:"step"`
	Gated        bool          `json:"gated"`
	Unregistered bool          `json:"unregistered,omitempty"`
	Artifact     string        `json:"artifact,omitempty"`
	Version      int           `json:"version,omitempty"`
	Approved     int           `json:"approved,omitempty"`
	Open         bool          `json:"open"`
	Pending      bool          `json:"pending,omitempty"`
	Basis        *CatchUpBasis `json:"basis,omitempty"`
}

type CatchUpBasis struct {
	Issue      string    `json:"issue"`
	Artifact   string    `json:"artifact"`
	Version    int       `json:"version"`
	Approver   string    `json:"approver,omitempty"`
	ApprovedAt time.Time `json:"approved_at,omitzero"`
	Ask        string    `json:"ask,omitempty"`
}

func CatchUpBasisOf(basis GateBasis) *CatchUpBasis {
	stated := &CatchUpBasis{Issue: basis.Issue, Artifact: basis.ArtifactID, Version: basis.Version,
		Approver: basis.Approver, ApprovedAt: basis.Approval.At}
	if basis.Pending != nil {
		stated.Ask = basis.Pending.Ask
	}
	return stated
}

type CatchUpIssue struct {
	Key      string      `json:"key"`
	Parent   string      `json:"parent,omitempty"`
	Title    string      `json:"title"`
	Phase    phase.Phase `json:"phase"`
	StepRole claim.Role  `json:"stepRole,omitempty"`
	Status   string      `json:"status"`
}

func (n Notice) OutboxKind() OutboxKind {
	if n.Kind == GitHubReviewNoticeKind {
		return OutboxKindGitHubReviewNotice
	}
	return OutboxKindNotice
}

func (n Notice) Published(id int64) (Notice, string) {
	n = n.unpaced()
	if n.ResendOf == 0 {
		return n, OutboxKey(id)
	}
	copied := n.ResendOf
	n.ResendOf = 0
	return n, OutboxKey(copied)
}

func (n Notice) PublishKey(row OutboxRow) string {
	return OutboxPublishKey(cmp.Or(n.ResendOf, row.ID), row.CreatedAt)
}

func (n Notice) unpaced() Notice {
	n.PacedAt, n.PacedFrom, n.PacedTurns = time.Time{}, time.Time{}, 0
	n.PacedDue, n.PacedPassedBy, n.PacedLeftAhead, n.PacedLate = time.Time{}, 0, 0, 0
	return n
}

func CatchUpIsHeld(at time.Time) bool {
	return at.Equal(CatchUpHeldAt)
}
