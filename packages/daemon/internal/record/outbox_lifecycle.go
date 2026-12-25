package record

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type ClaimRelease struct {
	Session string `json:"session,omitempty"`
}

func (ClaimRelease) OutboxKind() OutboxKind { return OutboxKindClaimRelease }

type LingerClose struct {
	Generation  uint64     `json:"generation"`
	RetrosEnded *time.Time `json:"retrosEnded,omitempty"`
}

func (LingerClose) OutboxKind() OutboxKind { return OutboxKindLingerClose }

type IssueSuspend struct {
	Tree           string     `json:"tree"`
	Generation     uint64     `json:"generation"`
	TreeGeneration uint64     `json:"treeGeneration"`
	TurnStart      *time.Time `json:"turnStart,omitempty"`
	PodUID         string     `json:"podUid,omitempty"`
}

func (IssueSuspend) OutboxKind() OutboxKind { return OutboxKindIssueSuspend }

type IssueWorkspaceCheck struct {
	Tree           string       `json:"tree"`
	Generation     uint64       `json:"generation"`
	TreeGeneration uint64       `json:"treeGeneration"`
	Role           claim.Role   `json:"role"`
	Claim          claim.Token  `json:"claim,omitempty"`
	CloseRoles     []claim.Role `json:"closeRoles,omitempty"`
	TurnStart      time.Time    `json:"turnStart,omitzero"`
	Launcher       bool         `json:"launcher,omitempty"`
	Close          bool         `json:"close,omitempty"`
	PodUID         string       `json:"podUid,omitempty"`
	AllHeads       bool         `json:"allHeads,omitempty"`
}

func (c IssueWorkspaceCheck) LeftPodClose() bool { return len(c.CloseRoles) > 0 || c.Close }

func (IssueWorkspaceCheck) OutboxKind() OutboxKind { return OutboxKindIssueBundle }

type IssueRelease struct {
	Tree           string `json:"tree"`
	Generation     uint64 `json:"generation"`
	TreeGeneration uint64 `json:"treeGeneration"`
	PodUID         string `json:"podUid,omitempty"`
	ReadScope      string `json:"readScope,omitempty"`
	ReadConfirmed  bool   `json:"readConfirmed,omitempty"`
}

func (IssueRelease) OutboxKind() OutboxKind { return OutboxKindIssueRelease }

type WorkspaceRemove struct {
	Linger uint64 `json:"linger"`
	Tree   string `json:"tree,omitempty"`
}

func (WorkspaceRemove) OutboxKind() OutboxKind { return OutboxKindWorkspaceRemove }

type CheckWakeDue struct {
	Look        int       `json:"look"`
	OpenedAt    time.Time `json:"openedAt,omitzero"`
	WakeAt      time.Time `json:"wakeAt,omitzero"`
	Reason      string    `json:"reason"`
	RecheckHold bool      `json:"recheckHold,omitempty"`
}

func (CheckWakeDue) OutboxKind() OutboxKind { return OutboxKindCheckWake }

type CheckLook struct {
	Look     int       `json:"look"`
	OpenedAt time.Time `json:"openedAt,omitzero"`
}

func (CheckLook) OutboxKind() OutboxKind { return OutboxKindCheckLook }

type CheckBound struct {
	OpenedAt time.Time `json:"openedAt,omitzero"`
}

func (CheckBound) OutboxKind() OutboxKind { return OutboxKindCheckBound }

type RetroBound struct {
	Generation uint64 `json:"generation"`
	Task       string `json:"task,omitempty"`
}

func (RetroBound) OutboxKind() OutboxKind { return OutboxKindRetroBound }
