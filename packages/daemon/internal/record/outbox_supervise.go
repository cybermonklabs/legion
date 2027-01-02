package record

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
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
	Deliveries           Deliveries     `json:"deliveries,omitzero"`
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

// MaxStartDeliveries is the most deliveries one start carries: the ids of the kept messages and notices
// whose wake it is.
const MaxStartDeliveries = 1024

const maxStartDeliveryBytes = 255

// Deliveries are the ids of the kept messages and notices that a start is for, once each, in the order
// they reached it. The value is comparable, so a SuperviseRequest stays comparable; it is a JSON array.
type Deliveries struct{ joined string }

// StartDeliveries is deliveries as a start carries them: the valid ids, once each, in their order, and at
// most MaxStartDeliveries of them.
func StartDeliveries(deliveries ...string) Deliveries {
	var carried []string
	for _, delivery := range deliveries {
		if ValidStartDelivery(delivery) && !slices.Contains(carried, delivery) && len(carried) < MaxStartDeliveries {
			carried = append(carried, delivery)
		}
	}
	return Deliveries{joined: strings.Join(carried, "\n")}
}

// IDs is the ids of d in their order.
func (d Deliveries) IDs() []string {
	if d.joined == "" {
		return nil
	}
	return strings.Split(d.joined, "\n")
}

// IsZero says whether d names no delivery.
func (d Deliveries) IsZero() bool { return d.joined == "" }

// MarshalJSON writes d as an array of its ids.
func (d Deliveries) MarshalJSON() ([]byte, error) {
	ids := d.IDs()
	if ids == nil {
		ids = []string{}
	}
	return json.Marshal(ids)
}

// UnmarshalJSON reads d from an array of ids, and refuses one that is not a valid, distinct id.
func (d *Deliveries) UnmarshalJSON(raw []byte) error {
	var ids []string
	if err := json.Unmarshal(raw, &ids); err != nil {
		return err
	}
	if len(ids) > MaxStartDeliveries {
		return fmt.Errorf("a start carries %d deliveries, more than %d", len(ids), MaxStartDeliveries)
	}
	for i, id := range ids {
		if !ValidStartDelivery(id) || slices.Contains(ids[:i], id) {
			return fmt.Errorf("a start carries the delivery %q, which is empty, longer than %d bytes, not printable or named twice", id, maxStartDeliveryBytes)
		}
	}
	*d = Deliveries{joined: strings.Join(ids, "\n")}
	return nil
}

func validStartDeliveries(value SuperviseRequest) error {
	if !value.Deliveries.IsZero() && value.Op != "start" {
		return fmt.Errorf("a supervise %s names deliveries; only a start carries the deliveries it is for", value.Op)
	}
	return nil
}

// ValidStartDelivery says whether a start may carry delivery: a printable id of at most 255 bytes.
func ValidStartDelivery(delivery string) bool {
	if delivery == "" || len(delivery) > maxStartDeliveryBytes {
		return false
	}
	for i := range len(delivery) {
		if b := delivery[i]; b < '!' || b > '~' {
			return false
		}
	}
	return true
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
