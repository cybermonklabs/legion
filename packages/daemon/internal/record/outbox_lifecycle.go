package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

type ClaimRelease struct {
	Session string `json:"session,omitempty"`
}

func (ClaimRelease) OutboxKind() OutboxKind { return OutboxKindClaimRelease }

type GateSeed struct {
	ArtifactID string     `json:"artifactId"`
	Step       DesignStep `json:"step,omitempty"`
	Version    int        `json:"version"`
	Generation uint64     `json:"generation"`
}

func (GateSeed) OutboxKind() OutboxKind { return OutboxKindGateSeed }

func EnqueueGateSeed(ctx context.Context, tx pgx.Tx, store Store, issue string, seed GateSeed, at time.Time) (bool, error) {
	row, err := NewOutboxRow(issue, seed, at)
	if err != nil {
		return false, err
	}
	var pending bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from outbox where kind = $1 and issue = $2 and payload = $3::jsonb
		and (lease_until is null or lease_until <= $4))`, string(OutboxKindGateSeed), issue, string(row.Payload), at).Scan(&pending); err != nil {
		return false, fmt.Errorf("read whether %s has the gate seed of %s pending: %w", issue, seed.Step, err)
	}
	if pending {
		return false, nil
	}
	return true, store.Enqueue(ctx, tx, row)
}

func EnqueueGateSeeds(ctx context.Context, tx pgx.Tx, store Store, steps []DesignStep, gates []DesignGate, issues map[string]Issue,
	now time.Time) (int, error) {
	seeded := 0
	for _, gate := range gates {
		step := gate.Step.OrSpec()
		issue, recorded := issues[gate.Issue]
		if root, ok := issues[issue.Tree]; !TakesStep(steps, step) || !recorded || !ok || !InWorkflow(root) {
			continue
		}
		added, err := EnqueueGateSeed(ctx, tx, store, gate.Issue,
			GateSeed{ArtifactID: gate.ArtifactID, Step: step, Version: gate.LatestVersion, Generation: issue.Generation}, now)
		if err != nil {
			return 0, err
		}
		if added {
			seeded++
		}
	}
	return seeded, nil
}

type PendingBasisSeed struct {
	Step            DesignStep `json:"step"`
	ArtifactID      string     `json:"artifactId"`
	BasisArtifactID string     `json:"basisArtifactId"`
	BasisVersion    int        `json:"basisVersion"`
	Ask             string     `json:"ask"`
	Generation      uint64     `json:"generation"`
	RegisteredAt    time.Time  `json:"registeredAt"`
}

func (PendingBasisSeed) OutboxKind() OutboxKind { return OutboxKindPendingBasisSeed }

func PendingBasisSeedOf(gate DesignGate, generation uint64) PendingBasisSeed {
	return PendingBasisSeed{Step: gate.Step.OrSpec(), ArtifactID: gate.ArtifactID, BasisArtifactID: gate.Basis.ArtifactID,
		BasisVersion: gate.Basis.Version, Ask: gate.Basis.Pending.Ask, Generation: generation,
		RegisteredAt: gate.Basis.RegisteredAt.UTC().Truncate(time.Microsecond)}
}

type ReparentSeed struct {
	Parent string `json:"parent"`
	Tree   string `json:"tree"`
	Ran    string `json:"ran"`
}

func (ReparentSeed) OutboxKind() OutboxKind { return OutboxKindReparentSeed }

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
	Act            string `json:"act,omitempty"` // "suspend" retains the actor, the empty act releases a pod.
}

func (IssueRelease) OutboxKind() OutboxKind { return OutboxKindIssueRelease }

type WorkspaceRemove struct {
	Linger uint64 `json:"linger"`
	Tree   string `json:"tree,omitempty"`
}

func (WorkspaceRemove) OutboxKind() OutboxKind { return OutboxKindWorkspaceRemove }

type IssueBranch struct {
	Generation uint64      `json:"generation"`
	From       *BranchFrom `json:"from,omitempty"`
}

type BranchFrom struct {
	Base       string `json:"base,omitempty"`
	MergedHead string `json:"mergedHead,omitempty"`
}

func IssueBranchOf(issue Issue) IssueBranch {
	row := IssueBranch{Generation: issue.Generation}
	if issue.NextChange != 0 && issue.NextChange == issue.Generation && issue.NextChangeStart.Merged() {
		row.From = &BranchFrom{Base: issue.NextChangeStart.Base, MergedHead: issue.NextChangeStart.Head}
	}
	return row
}

func (IssueBranch) OutboxKind() OutboxKind { return OutboxKindIssueBranch }

type TaskBranch struct {
	Generation          uint64            `json:"generation"`
	Task                string            `json:"task"`
	Attempt             int               `json:"attempt"`
	ReadAttestations    bool              `json:"readAttestations,omitempty"`
	AttestationPosition int               `json:"attestationPosition,omitempty"`
	AttestationEntry    int64             `json:"attestationEntry,omitempty"`
	Heads               map[string]string `json:"heads,omitempty"`
}

func (TaskBranch) OutboxKind() OutboxKind { return OutboxKindTaskBranch }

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
}

func (RetroBound) OutboxKind() OutboxKind { return OutboxKindRetroBound }
