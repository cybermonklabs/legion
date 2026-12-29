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
// notice, whichever comes first. What the daemon forgot for it is owed again once: the told mark of
// its publish forgets none of it any more, and the later end gives none of it back.
const KeptUnreadSource = "kept-unread"

// KeptForgottenSource marks each decision and approval that the daemon forgot once a catch-up told it.
// Told alone does not say so: the issue can leave the tree while the catch-up is on its way, and the
// message of its new tree then tells the decision and forgets it.
const KeptForgottenSource = "kept-forgotten"

const keptForgottenRecordedSource = "kept-forgotten-recorded"

// MarkKeptTold marks the catch-up under key told by a daemon that records what it forgets for it. One
// that is told already gets no such mark: a daemon that records nothing can have settled it meanwhile.
// For the same reason a rollback deletes the marks (20261229143831_kept_forgotten).
func MarkKeptTold(ctx context.Context, tx pgx.Tx, store Store, key string) error {
	first, err := store.MarkProcessed(ctx, tx, KeptToldSource, key)
	if err != nil || !first {
		return err
	}
	_, err = store.MarkProcessed(ctx, tx, keptForgottenRecordedSource, key)
	return err
}

func forgottenDecision(key string, mark DecisionMark) string {
	return fmt.Sprintf("%s %s %s at %s", key, mark.Issue, mark.Ref, mark.At.UTC().Format(time.RFC3339Nano))
}

func forgottenApproval(key, root string, run uint64, approval KeptApproval) string {
	return fmt.Sprintf("%s %s approval %s %d/%d run %d of %s", key, root, approval.Step.OrSpec(), approval.Approved, approval.Latest, run, approval.Artifact)
}

// MarkKeptForgotten records what the daemon forgot for the catch-up of root under key, which was sent in
// run of its tree. Each record names the whole of what it stands for, and nothing deletes it.
func MarkKeptForgotten(ctx context.Context, tx pgx.Tx, store Store, root, key string, run uint64, forgotten KeptDecisions) error {
	for _, mark := range forgotten.Decisions {
		if _, err := store.MarkProcessed(ctx, tx, KeptForgottenSource, forgottenDecision(key, mark)); err != nil {
			return err
		}
	}
	if forgotten.Approved == 0 {
		return nil
	}
	_, err := store.MarkProcessed(ctx, tx, KeptForgottenSource, forgottenApproval(key, root, run, forgotten.KeptApproval))
	return err
}

// KeptForgotten answers what of the catch-up of issue under key the daemon forgot for it and owes again
// once nobody read it. Where a daemon that recorded nothing told it (unrecorded), that is all that it told,
// since a decision told twice is a lesser fault than one lost.
//
// The approval is owed again in a later run of the tree too, until an admission decides on it: without a
// gate of its step the admission leaves it as it was, and what an earlier run owed goes on.
func KeptForgotten(ctx context.Context, tx pgx.Tx, store Store, issue, key string, catchUp CatchUp) (_ KeptDecisions, unrecorded bool, _ error) {
	told, err := store.Processed(ctx, tx, KeptToldSource, key)
	if err != nil || !told {
		return KeptDecisions{}, false, err
	}
	root, err := store.Issue(ctx, tx, issue)
	if err != nil || root == nil {
		return KeptDecisions{}, false, err
	}
	recorded, err := store.Processed(ctx, tx, keptForgottenRecordedSource, key)
	if err != nil {
		return KeptDecisions{}, false, err
	}
	named := *catchUp.Kept
	if !recorded {
		withheld, err := store.Processed(ctx, tx, KeptApprovalWithheldSource, key)
		if err != nil {
			return KeptDecisions{}, false, err
		}
		if withheld || catchUp.Generation < root.TreeRun() {
			named.KeptApproval = KeptApproval{}
		}
		return named, true, nil
	}
	var forgotten KeptDecisions
	for _, mark := range named.Decisions {
		gone, err := store.Processed(ctx, tx, KeptForgottenSource, forgottenDecision(key, mark))
		if err != nil {
			return KeptDecisions{}, false, err
		}
		if gone {
			forgotten.Decisions = append(forgotten.Decisions, mark)
		}
	}
	gone, err := store.Processed(ctx, tx, KeptForgottenSource, forgottenApproval(key, issue, catchUp.Generation, named.KeptApproval))
	if err != nil || !gone {
		return forgotten, false, err
	}
	decided, err := ApprovalDecidedSince(ctx, tx, store, *root, named.Step.OrSpec(), catchUp.Generation)
	if err != nil {
		return KeptDecisions{}, false, err
	}
	if !decided {
		forgotten.KeptApproval = named.KeptApproval
	}
	return forgotten, false, nil
}

const keptApprovalDecidedSource = "kept-approval-decided"

func approvalOfRun(root string, step DesignStep, run uint64) string {
	return fmt.Sprintf("%s %s %d", root, step, run)
}

// MarkApprovalDecided records that the admission of root to its present run decided on the approval of
// step: it kept the approval for the new run, or found none to keep.
func MarkApprovalDecided(ctx context.Context, tx pgx.Tx, store Store, root Issue, step DesignStep) error {
	_, err := store.MarkProcessed(ctx, tx, keptApprovalDecidedSource, approvalOfRun(root.Key, step, root.TreeRun()))
	return err
}

// KeptApprovalOwedSource marks each approval that a run of a tree owed its root, whether or not a message
// named it since: "<root> <step> <run>". Nothing deletes the marks. The way back of
// 20261229143831_kept_forgotten reads them, because a release before it can lose one of two approvals that
// one run owed.
const KeptApprovalOwedSource = "kept-approval-owed"

// MarkApprovalsOwed records that the present run of root owes each approval kept for it.
func MarkApprovalsOwed(ctx context.Context, tx pgx.Tx, store Store, root Issue) error {
	owed, err := store.ReadmittedApprovals(ctx, tx, root.Key)
	if err != nil {
		return err
	}
	for _, approval := range owed {
		if _, err := store.MarkProcessed(ctx, tx, KeptApprovalOwedSource, approvalOfRun(root.Key, approval.Step, root.TreeRun())); err != nil {
			return err
		}
	}
	return nil
}

// ApprovalDecidedSince answers whether an admission of root to a run after run decided on the approval of
// step. What run owed of that step is spent then.
func ApprovalDecidedSince(ctx context.Context, tx pgx.Tx, store Store, root Issue, step DesignStep, run uint64) (bool, error) {
	for later := run + 1; later <= root.TreeRun(); later++ {
		if decided, err := store.Processed(ctx, tx, keptApprovalDecidedSource, approvalOfRun(root.Key, step, later)); err != nil || decided {
			return decided, err
		}
	}
	return false, nil
}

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
