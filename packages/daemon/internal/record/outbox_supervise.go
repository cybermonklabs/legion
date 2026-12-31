package record

import (
	"cmp"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

type SuperviseOp string

type SuperviseRequest struct {
	Op                   SuperviseOp    `json:"op"`
	Tree                 string         `json:"tree"`
	Role                 claim.Role     `json:"role"`
	Claim                claim.Token    `json:"claim,omitempty"`
	Task                 string         `json:"task,omitempty"`
	MinPluginContract    int            `json:"minPluginContract,omitempty"`
	OwnerStep            *NoticeStep    `json:"ownerStep,omitempty"`
	WaitID               string         `json:"waitId,omitempty"`
	PlanTask             string         `json:"planTask,omitempty"`
	Branch               string         `json:"branch,omitempty"`
	Kept                 *KeptDecisions `json:"kept,omitempty"`
	Awaiting             *Awaiting      `json:"awaiting,omitempty"`
	Generation           uint64         `json:"generation"`
	Phase                phase.Phase    `json:"phase,omitempty"`
	Entry                int64          `json:"entry,omitempty"`
	OwedEffect           int64          `json:"owedEffect,omitempty"`
	Obligation           *ObligationRef `json:"obligation,omitempty"`
	ObligationGeneration uint64         `json:"obligationGeneration,omitempty"`
	News                 bool           `json:"news,omitempty"`
	ResendEntry          bool           `json:"resendEntry,omitempty"`
	ResumeTask           bool           `json:"resumeTask,omitempty"`
	RoundNamed           bool           `json:"roundNamed,omitempty"`
	RuleResume           bool           `json:"ruleResume,omitempty"`
	ReleaseGeneration    uint64         `json:"releaseGeneration,omitempty"`
	NeedsSlot            bool           `json:"needsSlot,omitempty"`
	Relaunch             bool           `json:"relaunch,omitempty"`
	Assignment           string         `json:"assignment,omitempty"`
	FreshSession         bool           `json:"freshSession,omitempty"`
	Readmission          *Readmission   `json:"readmission,omitempty"`
	Agent                plan.AgentID   `json:"agent,omitempty"`
	Linger               uint64         `json:"linger,omitempty"`
	Reason               string         `json:"reason,omitempty"`
	TurnStart            *time.Time     `json:"turnStart,omitempty"`
	PodUID               string         `json:"podUid,omitempty"`
	CutsTurn             bool           `json:"cutsTurn,omitempty"`
	Release              bool           `json:"release,omitempty"`
	FoldedClose          bool           `json:"foldedClose,omitempty"`
	CheckLook            int            `json:"checkLook,omitempty"`
	CheckOpenedAt        time.Time      `json:"checkOpenedAt,omitzero"`
	LookID               string         `json:"lookId,omitempty"`
	LookReissue          bool           `json:"lookReissue,omitempty"`
	Reported             bool           `json:"reported,omitempty"`
	RetroRun             uint64         `json:"retroRun,omitempty"`
	RetroWake            bool           `json:"retroWake,omitempty"`
	Pause                int64          `json:"pause,omitempty"`
	Issue                string         `json:"issue,omitempty"`
	WakeKind             string         `json:"wakeKind,omitempty"`
	StartAt              *StartAt       `json:"startAt,omitempty"`
	WakeDetail           string         `json:"wakeDetail,omitempty"`
	AfterSignOff         bool           `json:"afterSignOff,omitempty"`
	FirstMessage         bool           `json:"firstMessage,omitempty"`
}

func (r SuperviseRequest) validateObligation() error {
	if r.Obligation == nil {
		if r.ObligationGeneration != 0 {
			return fmt.Errorf("an obligation generation requires its original obligation")
		}
		return nil
	}
	if err := r.Obligation.validate(); err != nil {
		return err
	}
	if r.Op != "start" || r.ObligationGeneration == 0 || r.ObligationGeneration > maxInt64 || r.OwedEffect != r.Obligation.Episode {
		return fmt.Errorf("a start's obligation requires its original generation and matching owed effect")
	}
	return nil
}

func firstMessageStart(value SuperviseRequest) bool {
	return value.Op == "start" && value.WakeKind == pods.WakeRoleMessage && value.WakeDetail != "" &&
		value.Phase == "" && value.Task == "" && value.Entry == 0 && !value.News && !value.NeedsSlot &&
		!value.FreshSession && !value.RetroWake && !value.AfterSignOff
}

func signOffStart(value SuperviseRequest) bool {
	if value.Op != "start" || value.Role != claim.RoleMerger {
		return false
	}
	if value.WakeKind == pods.WakePause {
		return value.Pause > 0 && value.Phase == "" && value.Entry == 0 && value.Task == ""
	}
	return value.Phase == phase.Merging && value.Entry > 0 && value.Task != ""
}

type StartAt struct {
	Bookmark           string `json:"bookmark"`
	Base               string `json:"base"`
	MergedHead         string `json:"mergedHead,omitempty"`
	ImplementationRole bool   `json:"implementationRole,omitempty"`
}

func (SuperviseRequest) OutboxKind() OutboxKind { return OutboxKindSupervise }

func ReleaseStoppedStart(tree string, role claim.Role, named claim.Token, generation uint64) SuperviseRequest {
	return SuperviseRequest{Op: "start", Tree: tree, Role: role, Claim: named, Generation: generation, RuleResume: true}
}

// ReleaseRestart is the start of a claim a project release stopped with no task. Only a bare restart of the issue's
// root architect carries the generation the release stopped (releaseGeneration, zero for none), so it starts that
// stopped process's claim and no later one.
// MUT B4
var mutBindEveryRole = true

func ReleaseRestart(issue, tree string, role claim.Role, named claim.Token, generation, releaseGeneration uint64) SuperviseRequest {
	start := ReleaseStoppedStart(tree, role, named, generation)
	if start.BareRootRestart(issue) || mutBindEveryRole { // MUT B4
		start.ReleaseGeneration = releaseGeneration
	}
	return start
}

// BareRootRestart reports whether r is a release restart of the issue's root architect that names no claim.
func (r SuperviseRequest) BareRootRestart(issue string) bool {
	bare := ReleaseStoppedStart(r.Tree, r.Role, "", r.Generation)
	bare.ReleaseGeneration = r.ReleaseGeneration
	return r == bare && claim.IsTreeArchitect(r.Role, issue, r.Tree)
}

func (r SuperviseRequest) LevelResume() bool { return r.ResumeTask && r.ResendEntry }

func (r SuperviseRequest) StartsWork() bool { return r.Op == "start" && !r.News }

// HeldAcceptanceArchitect identifies the root architect of a task held at acceptance.
func HeldAcceptanceArchitect(issue Issue, role claim.Role) bool {
	return claim.IsTreeArchitect(role, issue.Key, issue.Tree) &&
		HeldFor(issue, HoldTaskStopped) && issue.Hold.From == phase.Accepting
}

// CanStartReleasedAcceptanceArchitect identifies ordinary starts that can carry a release restart.
// The outbox can replace work that became stale with a start that carries no delivery.
func (r SuperviseRequest) CanStartReleasedAcceptanceArchitect(issue Issue) bool {
	return r.StartsWork() && r.Tree == issue.Tree && HeldAcceptanceArchitect(issue, r.Role) &&
		!r.FirstMessage && r.OwnerStep == nil && r.CheckLook == 0 && r.CheckOpenedAt.IsZero() &&
		r.RetroRun == 0 && !r.RetroWake && !r.AfterSignOff && r.Readmission == nil
}

func SuperviseClaimNamed(project, issue string, role claim.Role, token claim.Token) (claim.Token, error) {
	if !claim.IsIssueKey(issue) {
		return "", nil
	}
	return token.NamedForRole(project, issue, role)
}

func rowClaimOf(project, issue string, role claim.Role, named claim.Token) (claim.Token, error) {
	token, _, err := claim.ResolveSlot(project, issue, role, named)
	return token, err
}

func (r SuperviseRequest) ClaimOf(project, issue string) (claim.Token, error) {
	token, _, err := claim.ResolveSlot(project, issue, r.Role, r.Claim)
	return token, err
}

func ClaimOrOwn(project, issue string, role claim.Role, named claim.Token) (claim.Token, error) {
	token, _, err := claim.ResolveSlot(project, issue, role, named)
	return token, err
}

func (r SuperviseRequest) ClaimIssue(key string) string {
	return cmp.Or(r.Issue, key)
}
