package record

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func WaitsForSlot(ctx context.Context, tx pgx.Tx, store Store, root Issue, steps []DesignStep) (bool, error) {
	if root.Lingers() || !claim.IsTreeRoot(root.Key, root.Tree) {
		return false, nil
	}
	lifecycle, gate, err := RootFacts(ctx, store, tx, root, steps)
	if err != nil {
		return false, err
	}
	if !QueuedRoot(root, lifecycle, gate) {
		return false, nil
	}
	slots, err := store.Slots(ctx, tx)
	if err != nil {
		return false, err
	}
	return !slices.ContainsFunc(slots, func(slot Slot) bool { return slot.Issue == root.Key }), nil
}

type KeptForget func(ctx context.Context, tx pgx.Tx, tree string, queued []QueuedChanges) error

type QueuedChanges struct {
	Row    int64
	Kind   OutboxKind
	Issue  string
	Notice Notice
}

type KeptApproval struct {
	Step     DesignStep `json:"step,omitempty"`
	Artifact string     `json:"artifact,omitempty"`
	Approved int        `json:"approved,omitempty"`
	Latest   int        `json:"latest,omitempty"`
}

type KeptDecisions struct {
	KeptApproval
}

const KeptToldSource = "kept-told"

const KeptApprovalWithheldSource = "kept-approval-withheld"

type Withholding struct {
	Key      string
	Withheld bool
}

func (k KeptDecisions) validate() error {
	if k.Approved <= 0 || k.Latest <= k.Approved {
		return fmt.Errorf("a kept approval names a version a person approved below the spec's latest version")
	}
	return nil
}

type DecisionKind string

const (
	DecisionDesignApproved         DecisionKind = "design-approved"
	DecisionDesignChangesRequested DecisionKind = "design-changes-requested"
	DecisionCarriedGateOpened      DecisionKind = "carried-gate-opened"
)

func SpecDecision(kind NoticeKind) (DecisionKind, bool) {
	switch kind {
	case "design-approved":
		return DecisionDesignApproved, true
	case "design-changes-requested":
		return DecisionDesignChangesRequested, true
	case "carried-gate-opened":
		return DecisionCarriedGateOpened, true
	default:
		return "", false
	}
}
