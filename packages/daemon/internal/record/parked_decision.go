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

func WaitsForSlot(ctx context.Context, tx pgx.Tx, store Store, root Issue) (bool, error) {
	if root.Lingers() || !claim.IsTreeRoot(root.Key, root.Tree) {
		return false, nil
	}
	lifecycle, err := RootFacts(ctx, store, tx, root)
	if err != nil {
		return false, err
	}
	if !QueuedRoot(root, lifecycle) {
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
	decision ParkedDecision, spec Notice) (RelayOutcome, error) {
	outcome, err := RelayDecisionOutcome(ctx, tx, store, root, nobodyHears, decision.Actor)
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
		Version: spec.Version, Reason: spec.Reason},
		decision.At)
	if err != nil {
		return RelayNone, err
	}
	if err := store.Enqueue(ctx, tx, row); err != nil {
		return RelayNone, err
	}
	return RelaySent, nil
}

func RelayDecisionOutcome(ctx context.Context, tx pgx.Tx, store Store, root Issue, nobodyHears bool, actor string) (RelayOutcome, error) {
	waiting, err := WaitsForSlot(ctx, tx, store, root)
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
}

type KeptDecisions struct {
	Decisions []DecisionMark `json:"decisions,omitempty"`
}

const KeptToldSource = "kept-told"

func (k KeptDecisions) validate() error {
	for _, decision := range k.Decisions {
		if decision.Ref == "" || decision.At.IsZero() {
			return fmt.Errorf("a kept decision names its Dispatch reference and the time it was kept at")
		}
	}
	if len(k.Decisions) == 0 {
		return fmt.Errorf("a kept-decisions record names nothing")
	}
	return nil
}

type DecisionKind string

const (
	DecisionAskAnswered DecisionKind = "ask-answered"
	DecisionAskResolved DecisionKind = "ask-resolved"
	DecisionAskReply    DecisionKind = "ask-reply"
)

var validDecisionKinds = []DecisionKind{DecisionAskAnswered, DecisionAskResolved, DecisionAskReply}

func validDecisionKind(kind DecisionKind) bool {
	return slices.Contains(validDecisionKinds, kind)
}

func PersonActor(actor string) bool {
	return strings.HasPrefix(actor, "user:") && len(actor) > len("user:")
}
