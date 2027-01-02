package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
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
	Generation     uint64     `json:"generation"`
	RetrosEnded    *time.Time `json:"retrosEnded,omitempty"`
	RetroCloseAt   *time.Time `json:"retroCloseAt,omitempty"`
	RetroWakeUntil *time.Time `json:"retroWakeUntil,omitempty"`
}

func (LingerClose) OutboxKind() OutboxKind { return OutboxKindLingerClose }

type IssueSuspend struct {
	Tree              string     `json:"tree"`
	Generation        uint64     `json:"generation"`
	TreeGeneration    uint64     `json:"treeGeneration"`
	TurnStart         *time.Time `json:"turnStart,omitempty"`
	PodUID            string     `json:"podUid,omitempty"`
	SandboxUID        string     `json:"sandboxUid,omitempty"`
	SandboxGeneration int64      `json:"sandboxGeneration,omitempty"`
}

func (IssueSuspend) OutboxKind() OutboxKind { return OutboxKindIssueSuspend }

// BindIssueSuspensionSandbox keeps the authorized Sandbox on the leased row before any Kubernetes write.
func BindIssueSuspensionSandbox(ctx context.Context, tx pgx.Tx, row OutboxRow, uid string, generation int64) error {
	tag, err := tx.Exec(ctx, `update outbox set payload = payload || jsonb_build_object('sandboxUid', $3::text, 'sandboxGeneration', $4::bigint)
		where id = $1 and kind = 'issue_suspend' and lease_token = $2 and not payload ? 'sandboxUid'`,
		row.ID, row.LeaseToken, uid, generation)
	if err != nil {
		return fmt.Errorf("bind the Sandbox to issue suspension row %d: %w", row.ID, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("bind the Sandbox to issue suspension row %d: %w", row.ID, ErrOutboxLeaseLost)
	}
	return nil
}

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

// CheckWakeEventPrefix identifies processed outbox wake events before their rows settle.
const CheckWakeEventPrefix = "check-wake:"

type CheckBound struct {
	OpenedAt time.Time `json:"openedAt,omitzero"`
}

func (CheckBound) OutboxKind() OutboxKind { return OutboxKindCheckBound }

type OutstandingDeliveryCheckRead struct {
	Result         string `json:"result,omitempty"`
	Repository     string `json:"repository,omitempty"`
	PullRequest    int    `json:"pullRequest,omitempty"`
	MergeCommit    string `json:"mergeCommit,omitempty"`
	OnlyWithResult bool   `json:"onlyWithResult,omitempty"`
}

func (OutstandingDeliveryCheckRead) OutboxKind() OutboxKind {
	return OutboxKindOutstandingDeliveryCheckRead
}

func EnqueueFinalizedDeliveryCheckRead(ctx context.Context, tx pgx.Tx, records Store, issue string, request OutstandingDeliveryCheckRead, at time.Time) error {
	row, err := NewOutboxRow(issue, request, at)
	if err != nil {
		return err
	}
	waiting, err := waitingFinalizedDeliveryCheckRead(ctx, tx, issue, request, 0, at)
	if err != nil {
		return err
	}
	if waiting {
		return nil
	}
	return records.Enqueue(ctx, tx, row)
}

// HasWaitingFinalizedDeliverySuccessor holds the issue row through settlement and reports whether
// a younger finalized read of the same delivery is waiting.
func HasWaitingFinalizedDeliverySuccessor(ctx context.Context, tx pgx.Tx, row OutboxRow, at time.Time) (bool, error) {
	payload, err := DecodeOutboxPayload(row)
	request, ok := payload.(OutstandingDeliveryCheckRead)
	if err != nil || !ok || !request.OnlyWithResult {
		return false, nil
	}
	return waitingFinalizedDeliveryCheckRead(ctx, tx, row.Issue, request, row.ID, at)
}

func waitingFinalizedDeliveryCheckRead(ctx context.Context, tx pgx.Tx, issue string, request OutstandingDeliveryCheckRead, after int64, at time.Time) (bool, error) {
	if _, err := tx.Exec(ctx, `select 1 from issues where key = $1 for no key update`, issue); err != nil {
		return false, fmt.Errorf("lock issue %s for its finalized delivery reads: %w", issue, err)
	}
	var waiting bool
	if err := tx.QueryRow(ctx, `select exists(select from outbox where kind = $1 and issue = $2
		and lower(payload->>'repository') = lower($3)
		and payload->>'pullRequest' = $4::int::text and payload->>'mergeCommit' = $5
		and payload->>'onlyWithResult' = 'true' and (lease_until is null or lease_until <= $6) and id > $7)`,
		string(request.OutboxKind()), issue, request.Repository, request.PullRequest, request.MergeCommit, at, after).Scan(&waiting); err != nil {
		return false, fmt.Errorf("read whether verification of %s#%d at %s is already queued for %s: %w",
			request.Repository, request.PullRequest, request.MergeCommit, issue, err)
	}
	return waiting, nil
}
