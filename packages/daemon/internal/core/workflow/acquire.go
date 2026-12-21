package workflow

import (
	"fmt"
	"slices"
	"strings"
)

// AcquireRequest is what an architect's take-in of an issue into its tree is decided from (R30's
// first case, R38): the claims the daemon records for the issue and for every record the take-in
// would move, the managing claim of another live tree that holds the issue, the starts queued for
// them, the trees whose owners gave the issue a plan, and a take-in already waiting for its receipt.
type AcquireRequest struct {
	Issue string
	// Tree is the tree that takes the issue; Within is the tree the record holds it in, "" where the
	// daemon records none.
	Tree, Within string
	Done         bool
	// Pending is the tree of a take-in of the issue that waits for its receipt, "" for none.
	Pending string
	// PlannedBy is each tree whose owner gave a plan for the issue that is still in force.
	PlannedBy []string
	// Children is each open issue beneath the issue that the take-in would move with it.
	Children        []string
	IncludeChildren bool
	Claims          []AcquireClaim
	Starts          []AcquireStart
}

// AcquireClaim is one claim the take-in would leave holding work. Unstarted is a claim that is
// queued, was never launched and that no start ran against.
type AcquireClaim struct {
	Token, Issue, Role, Session, State string
	Unstarted                          bool
}

// AcquireStart is one queued start of a role of a moved record. Acting is a start a lane holds now.
type AcquireStart struct {
	Row         int64
	Issue, Role string
	Acting      bool
}

type AcquireOutcome string

const (
	// AcquireTake takes the issue: the starts in Hold wait for the take-in's receipt, which
	// supersedes them.
	AcquireTake AcquireOutcome = "take"
	// AcquireTaken is an issue the taking tree already holds.
	AcquireTaken    AcquireOutcome = "taken"
	AcquireClosed   AcquireOutcome = "closed"
	AcquirePending  AcquireOutcome = "pending"
	AcquireHeld     AcquireOutcome = "held"
	AcquirePlanned  AcquireOutcome = "planned"
	AcquireChildren AcquireOutcome = "children"
)

// AcquireDecision is the take-in's outcome. Holder names what refuses it; Hold is the queued starts
// a take decides to hold, by outbox row.
type AcquireDecision struct {
	Outcome AcquireOutcome
	Holder  string
	Hold    []int64
}

// Acquire decides a take-in. A claim that has started holds the issue, whether its session is live
// or silent, and so does a start a lane runs now: a take-in never takes work a holder may be doing,
// and the refusal names that holder. A queued start that has not acted is no holder: the take-in
// holds it, and its receipt supersedes it, so one start of the issue is eligible. A plan another
// tree's owner gave makes the issue planned work, which moves only by an acknowledged handover; a
// plan the taking tree's own owner gave ahead of the take-in is the plan the issue then runs.
func Acquire(r AcquireRequest) AcquireDecision {
	switch {
	case r.Done:
		return AcquireDecision{Outcome: AcquireClosed, Holder: r.Issue + " is done"}
	case r.Tree != "" && r.Within == r.Tree:
		return AcquireDecision{Outcome: AcquireTaken}
	case r.Pending != "":
		return AcquireDecision{Outcome: AcquirePending, Holder: "the take-in of " + r.Issue + " into the tree of " + r.Pending}
	}
	for _, c := range r.Claims {
		if !c.Unstarted {
			return AcquireDecision{Outcome: AcquireHeld, Holder: acquireHolder(c)}
		}
	}
	var hold []int64
	for _, s := range r.Starts {
		if s.Acting {
			return AcquireDecision{Outcome: AcquireHeld, Holder: fmt.Sprintf("the start of the %s of %s, which runs now", s.Role, s.Issue)}
		}
		hold = append(hold, s.Row)
	}
	if i := slices.IndexFunc(r.PlannedBy, func(tree string) bool { return tree != r.Tree }); i >= 0 {
		return AcquireDecision{Outcome: AcquirePlanned, Holder: "the plan the owner of the tree of " + r.PlannedBy[i] + " gave " + r.Issue}
	}
	if len(r.Children) > 0 && !r.IncludeChildren {
		return AcquireDecision{Outcome: AcquireChildren, Holder: strings.Join(r.Children, ", ")}
	}
	return AcquireDecision{Outcome: AcquireTake, Hold: hold}
}

func acquireHolder(c AcquireClaim) string {
	holder := fmt.Sprintf("the %s of %s (claim %s, %s", c.Role, c.Issue, c.Token, c.State)
	if c.Session != "" {
		holder += ", session " + c.Session
	}
	return holder + ")"
}

// TakenInMayStart says whether an issue may start its first step: an issue a take-in brought into
// its tree starts only from a plan an owner of that tree selected for it, so no default task starts
// before that plan.
func TakenInMayStart(takenIn, selected bool) bool {
	return !takenIn || selected
}
