package record

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type Notice struct {
	Kind             NoticeKind      `json:"kind"`
	Role             claim.Role      `json:"role,omitempty"`
	TreeGeneration   uint64          `json:"treeGeneration,omitempty"`
	Claim            claim.Token     `json:"claim,omitempty"`
	Phase            phase.Phase     `json:"phase,omitempty"`
	Summary          string          `json:"summary,omitempty"`
	Verdict          string          `json:"verdict,omitempty"`
	Version          int             `json:"version,omitempty"`
	Reason           string          `json:"reason,omitempty"`
	Topic            string          `json:"topic,omitempty"`
	Obligation       *ObligationRef  `json:"obligation,omitempty"`
	Head             string          `json:"head,omitempty"`
	WaitsFor         string          `json:"waits_for,omitempty"`
	Waiting          []string        `json:"waiting,omitempty"`
	Failing          []FailingCheck  `json:"failing,omitempty"`
	Failure          *NoticeFailure  `json:"failure,omitempty"`
	Escalation       string          `json:"escalation,omitempty"`
	StoppedBy        claim.Token     `json:"stoppedBy,omitempty"`
	Resends          int             `json:"resends,omitempty"`
	PacedAt          time.Time       `json:"paced_at,omitzero"`
	PacedFrom        time.Time       `json:"paced_from,omitzero"`
	PacedTurns       int             `json:"paced_turns,omitempty"`
	PacedDue         time.Time       `json:"paced_due,omitzero"`
	PacedPassedBy    int             `json:"paced_passed_by,omitempty"`
	PacedLeftAhead   int             `json:"paced_left_ahead,omitempty"`
	PacedLate        time.Duration   `json:"paced_late,omitempty"`
	ResendOf         int64           `json:"resend_of,omitempty"`
	CatchUp          *CatchUp        `json:"catch_up,omitempty"`
	OpenCapabilities []string        `json:"openCapabilities,omitempty"`
	Question         *AgentQuestion  `json:"question,omitempty"`
	AgentDecision    *AgentDecision  `json:"agent_decision,omitempty"`
	Blocked          []BlockedIssue  `json:"blocked,omitempty"`
	Held             []HeldIssue     `json:"held,omitempty"`
	Silent           []SilentIssue   `json:"silent,omitempty"`
	StalledMerges    []StalledMerge  `json:"stalledMerges,omitempty"`
	Slots            *SlotsReading   `json:"slots,omitempty"`
	Actor            string          `json:"actor,omitempty"`
	Ref              string          `json:"ref,omitempty"`
	Review           EventMark       `json:"review,omitzero"`
	Artifact         string          `json:"artifact,omitempty"`
	Decision         DecisionKind    `json:"decision,omitempty"`
	Root             string          `json:"root,omitempty"`
	Update           *UpdateStalled  `json:"update,omitempty"`
	Pause            *ProjectPause   `json:"pause,omitempty"`
	Volume           *VolumeNearFull `json:"volume,omitempty"`
	Count            int             `json:"count,omitempty"`
	GiveUps          []NoticeGiveUp  `json:"giveUps,omitempty"`
	OwnerStep        *NoticeStep     `json:"ownerStep,omitempty"`
}

// CarriesVerdict says whether n may carry the verdict of the step it tells of (Verdict): every
// notice but one of the tester's role or of its phase, testing, whose verdict no stored notice
// holds, since on a test record with a serial the check states decide that step in its place.
// validateOutboxPayload refuses a Verdict on such a notice, and the outbox drops one that a daemon
// of the release before queued (decodeNotice). A notice of the step of a role the issue's plan
// defines with the type testing carries none either, but the notice names no step and so no type:
// its writers leave the verdict off from the step's type (the workflow's Walk.testingRole, the
// core adapter's line.testingRole and the core's awaitChildren), and neither this nor the decoder
// can.
func (n Notice) CarriesVerdict() bool {
	return n.Role != claim.RoleTester && n.Phase != phase.Testing
}

func (n Notice) validateObligation(issue string) error {
	if err := n.Obligation.validate(); err != nil {
		return err
	}
	if n.Kind != CoreObligationOwnerNotice {
		if n.Claim != "" {
			return fmt.Errorf("a %s notice names a claim; only a core obligation owner notice does", n.Kind)
		}
		return nil
	}
	project, ok := n.Claim.Project()
	_, _, valid := n.Claim.Cut()
	if !ok || !valid || !claim.KeyOfProject(project, issue) || n.Obligation == nil {
		return fmt.Errorf("a core obligation owner notice requires its obligation and a recipient claim of the same project")
	}
	return nil
}

type NoticeStep supervise.OwnerStepRun

func (s NoticeStep) StepPlace() StepPlace {
	return StepPlace{Task: s.Task, Kind: s.Kind, Place: s.Place}
}

type NoticeGiveUp struct {
	ID       int64  `json:"id"`
	Consumer string `json:"consumer"`
	Subject  string `json:"subject"`
}

// FailingCheck is one check that does not pass at the tested head, as the testing move judged the
// state Dispatch published of it there: the check's id, its state, no or
// unknown, and the reason of that state, "" where Dispatch gave none. It also records the new
// head where moving away from the tested head is why the check no longer waits for CI. The
// tester's phase-finished notice of a move back carries each (Notice.Failing), and the
// implementer's task and that notice's reason name each as String writes it.
type FailingCheck struct {
	Check  string `json:"check"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// MovedTo is the pull request's new head when the check would have waited for CI at the
	// tested head, but Dispatch's CI reconcile pass no longer reads that head.
	MovedTo string `json:"moved_to,omitempty"`
}

// String is the check as a task and a notice's reason name it: its id and its state, then its
// reason in parentheses where it has one, and the moved-to head where the move stopped waiting
// for CI.
func (c FailingCheck) String() string {
	if c.MovedTo != "" {
		var separator string
		if c.Reason != "" {
			separator = "; "
		}
		return c.Check + ": " + c.State + " (" + c.Reason + separator + "the pull request moved to " + c.MovedTo + ")"
	}
	if c.Reason == "" {
		return c.Check + ": " + c.State
	}
	return c.Check + ": " + c.State + " (" + c.Reason + ")"
}

type ProjectPause struct {
	ID     int64      `json:"id"`
	By     PauseActor `json:"by"`
	At     time.Time  `json:"at"`
	Reason string     `json:"reason,omitempty"`
}

type PauseActor struct {
	Kind    string `json:"kind"`
	Session string `json:"session,omitempty"`
}

const (
	PauseByController = "controller"
	PauseByOperator   = "operator"
)

func (p ProjectPause) validate(kind NoticeKind) error {
	if p.ID <= 0 || p.At.IsZero() {
		return fmt.Errorf("a %s notice names its pause and when it was acted on", kind)
	}
	switch p.By.Kind {
	case PauseByController:
		if p.By.Session == "" {
			return fmt.Errorf("a %s notice by the controller names the controller's session", kind)
		}
	case PauseByOperator:
		if p.By.Session != "" {
			return fmt.Errorf("a %s notice by the operator names no session; it names %q", kind, p.By.Session)
		}
	default:
		return fmt.Errorf("a %s notice is by the controller or the operator, not %q", kind, p.By.Kind)
	}
	if kind == ProjectPausedNotice && strings.TrimSpace(p.Reason) == "" {
		return fmt.Errorf("a %s notice names the reason the project was paused", kind)
	}
	if kind != ProjectPausedNotice && p.Reason != "" {
		return fmt.Errorf("a %s notice carries no reason; only a project-paused notice does", kind)
	}
	return nil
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

type VolumeSize struct {
	Path          string `json:"path"`
	Bytes         int64  `json:"bytes"`
	BytesOverHour int64  `json:"bytesOverHour"`
	BytesOverDay  int64  `json:"bytesOverDay"`
	Refused       string `json:"refused,omitempty"`
	Refusals      int    `json:"refusals,omitempty"`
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

type StalledMerge struct {
	Issue  string `json:"issue"`
	Task   string `json:"task"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
}

type SilentIssue struct {
	Issue           string     `json:"issue"`
	Role            claim.Role `json:"role"`
	LastStep        time.Time  `json:"lastStep"`
	Silent          string     `json:"silent"`
	BackgroundSince time.Time  `json:"backgroundSince,omitzero"`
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

func (Notice) OutboxKind() OutboxKind { return OutboxKindNotice }

func (n Notice) Published(id int64) (Notice, string) {
	n = n.WithPacingOf(Notice{})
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

func (n Notice) WithPacingOf(from Notice) Notice {
	n.PacedAt, n.PacedFrom, n.PacedTurns = from.PacedAt, from.PacedFrom, from.PacedTurns
	n.PacedDue, n.PacedPassedBy, n.PacedLeftAhead, n.PacedLate = from.PacedDue, from.PacedPassedBy, from.PacedLeftAhead, from.PacedLate
	return n
}

func CatchUpIsHeld(at time.Time) bool {
	return at.Equal(CatchUpHeldAt)
}
