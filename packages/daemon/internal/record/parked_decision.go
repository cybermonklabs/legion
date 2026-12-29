package record

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type RelayOutcome int

const (
	RelayNone RelayOutcome = iota
	RelayKept
	RelaySent
	RelayNoPerson
	RelayNoPersonWaiting
	RelayNotParked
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

func ParkedTree(root Issue) bool { return root.Lingers() && OutOfWorkflow(root.Status) }

func RelaysAskAnswer(kind string) bool { return kind == AskQuestion }

func RelayParkedDecision(ctx context.Context, tx pgx.Tx, store Store, issue string, root Issue, nobodyHears bool,
	decision ParkedDecision, spec Notice, steps []DesignStep) (RelayOutcome, error) {
	outcome, err := RelayDecisionOutcome(ctx, tx, store, root, nobodyHears, decision.Actor, steps)
	if err != nil || (outcome != RelayKept && outcome != RelaySent) {
		return outcome, err
	}
	waiting := outcome == RelayKept
	decision.Issue = issue
	if err := store.AddParkedDecision(ctx, tx, decision); err != nil {
		return RelayNone, err
	}
	if waiting {
		return RelayKept, nil
	}
	row, err := NewOutboxRow(issue, ControllerNotice{Kind: ParkedDecisionNotice,
		Decision: decision.Decision, Root: root.Key, Ref: decision.Ref, Actor: decision.Actor,
		Version: spec.Version, Reason: spec.Reason, Review: spec.Review, Artifact: spec.Artifact},
		decision.At)
	if err != nil {
		return RelayNone, err
	}
	if err := store.Enqueue(ctx, tx, row); err != nil {
		return RelayNone, err
	}
	return RelaySent, nil
}

func RelayDecisionOutcome(ctx context.Context, tx pgx.Tx, store Store, root Issue, nobodyHears bool, actor string,
	steps []DesignStep) (RelayOutcome, error) {
	waiting, err := WaitsForSlot(ctx, tx, store, root, steps)
	if err != nil {
		return RelayNone, err
	}
	if !waiting {
		if !nobodyHears {
			return RelayNone, nil
		}
		if root.Lingers() && !ParkedTree(root) {
			return RelayNotParked, nil
		}
	}
	if !PersonActor(actor) {
		if waiting {
			return RelayNoPersonWaiting, nil
		}
		return RelayNoPerson, nil
	}
	if waiting {
		return RelayKept, nil
	}
	return RelaySent, nil
}

type DecisionMark struct {
	Ref      string       `json:"ref"`
	At       time.Time    `json:"at"`
	Issue    string       `json:"issue,omitempty"`
	Decision DecisionKind `json:"decision,omitempty"`
	Actor    string       `json:"actor,omitempty"`
	Seq      int64        `json:"seq,omitempty"`
	Artifact string       `json:"artifact,omitempty"`
	Version  int          `json:"version,omitempty"`
}

type KeptForget func(ctx context.Context, tx pgx.Tx, tree string, owed KeptDecisions,
	queued []QueuedChanges) error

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
	Decisions []DecisionMark `json:"decisions,omitempty"`
	KeptApproval
}

const KeptToldSource = "kept-told"

const KeptApprovalWithheldSource = "kept-approval-withheld"

// KeptUnreadSource marks a catch-up that nobody read, by the answer to its send or by a stored
// notice, whichever comes first. What it named is owed again once, and only where its publish had
// told it: the told mark of its publish forgets none of it, and the later end gives none of it back.
const KeptUnreadSource = "kept-unread"

type Withholding struct {
	Key      string
	Withheld bool
}

func (k KeptDecisions) validate() error {
	for _, decision := range k.Decisions {
		if decision.Ref == "" || decision.At.IsZero() {
			return fmt.Errorf("a kept decision names its Dispatch reference and the time it was kept at")
		}
	}
	if (k.Approved != 0 || k.Latest != 0) && (k.Approved <= 0 || k.Latest <= k.Approved) {
		return fmt.Errorf("a kept approval names a version a person approved below the spec's latest version")
	}
	if len(k.Decisions) == 0 && k.Approved == 0 {
		return fmt.Errorf("a kept-decisions record names nothing")
	}
	return nil
}

type DecisionKind string

const (
	DecisionDesignApproved         DecisionKind = "design-approved"
	DecisionDesignChangesRequested DecisionKind = "design-changes-requested"
	DecisionCarriedGateOpened      DecisionKind = "carried-gate-opened"
	DecisionAskAnswered            DecisionKind = "ask-answered"
	DecisionAskResolved            DecisionKind = "ask-resolved"
	DecisionAskReply               DecisionKind = "ask-reply"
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

var validDecisionKinds = []DecisionKind{
	DecisionDesignApproved, DecisionDesignChangesRequested, DecisionCarriedGateOpened,
	DecisionAskAnswered, DecisionAskResolved, DecisionAskReply,
}

func validDecisionKind(kind DecisionKind) bool {
	return slices.Contains(validDecisionKinds, kind)
}

func PersonActor(actor string) bool {
	return strings.HasPrefix(actor, "user:") && len(actor) > len("user:")
}
