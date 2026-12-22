package workflow

import (
	"fmt"
	"slices"
	"strings"
)

// AcquireRequest is one architect's request to bring an issue under its tree: Tree is the taking
// tree and Within the tree that manages the issue now. Operation, Parent ("" for none) and Revision
// (how many takeovers the issue has had) are the terms a live manager's acknowledgement must name.
type AcquireRequest struct {
	Issue            string
	Tree, Within     string
	Done             bool
	Pending          string
	PlannedBy        []string
	Children         []string
	IncludeChildren  bool
	Claims           []AcquireClaim
	Starts           []AcquireStart
	Operation        string
	Parent           string
	Revision         uint64
	Acknowledgements []AcquireAcknowledgement
}

// AcquireKind is what a claim or a start is to the work: its manager, one of its workers, or a
// holder no architect takes the work from.
type AcquireKind string

const (
	AcquireManages AcquireKind = "manages"
	AcquireWorks   AcquireKind = "works"
	AcquireHolds   AcquireKind = "holds"
)

type AcquireClaim struct {
	Token, Issue, Role, Session, State string
	Unstarted                          bool
	Kind                               AcquireKind
}

type AcquireStart struct {
	Issue, Role string
	Acting      bool
	Kind        AcquireKind
}

// AcquireAcknowledgement is a manager's acknowledgement, by its session, of one takeover's terms.
type AcquireAcknowledgement struct {
	Operation, Issue, Tree, Parent, Session string
	Revision                                uint64
}

type AcquireOutcome string

const (
	AcquireTake           AcquireOutcome = "take"
	AcquireTakeOver       AcquireOutcome = "take_over"
	AcquireTaken          AcquireOutcome = "taken"
	AcquireClosed         AcquireOutcome = "closed"
	AcquirePending        AcquireOutcome = "pending"
	AcquireHeld           AcquireOutcome = "held"
	AcquireUnacknowledged AcquireOutcome = "unacknowledged"
	AcquireChildren       AcquireOutcome = "children"
)

type AcquireDecision struct {
	Outcome AcquireOutcome
	Holder  string
}

// Acquire decides a take-in or a takeover. A started claim holds the issue whether its session is
// live or silent, since its holder may be doing the work: a worker keeps its step through a
// takeover, and a manager holds the issue until its own session acknowledges the takeover's exact
// terms. A queued start that has not acted holds nothing: a take-in's receipt supersedes it, and a
// takeover keeps it. Work that runs, or that another tree planned, is taken over at its generation;
// an unplanned, unclaimed issue is taken in to wait for its plan.
func Acquire(r AcquireRequest) AcquireDecision {
	switch {
	case r.Done:
		return AcquireDecision{Outcome: AcquireClosed, Holder: r.Issue + " is done"}
	case r.Tree != "" && r.Within == r.Tree:
		return AcquireDecision{Outcome: AcquireTaken}
	case r.Pending != "":
		return AcquireDecision{Outcome: AcquirePending, Holder: "the take-in of " + r.Issue + " into the tree of " + r.Pending}
	}
	existing := slices.ContainsFunc(r.PlannedBy, func(tree string) bool { return tree != r.Tree })
	for _, c := range r.Claims {
		switch {
		case c.Unstarted:
		case c.Kind == AcquireWorks:
			existing = true
		case c.Kind != AcquireManages:
			return AcquireDecision{Outcome: AcquireHeld, Holder: acquireHolder(c)}
		case acknowledged(r, c.Session):
			existing = true
		default:
			return AcquireDecision{Outcome: AcquireUnacknowledged, Holder: acquireHolder(c)}
		}
	}
	for _, s := range r.Starts {
		switch {
		case !s.Acting:
		case s.Kind == AcquireWorks:
			existing = true
		default:
			return AcquireDecision{Outcome: AcquireHeld, Holder: fmt.Sprintf("the start of the %s of %s, which runs now", s.Role, s.Issue)}
		}
	}
	if len(r.Children) > 0 && !r.IncludeChildren {
		return AcquireDecision{Outcome: AcquireChildren, Holder: strings.Join(r.Children, ", ")}
	}
	if existing {
		return AcquireDecision{Outcome: AcquireTakeOver}
	}
	return AcquireDecision{Outcome: AcquireTake}
}

func acknowledged(r AcquireRequest, session string) bool {
	return session != "" && slices.Contains(r.Acknowledgements, AcquireAcknowledgement{
		Operation: r.Operation, Issue: r.Issue, Tree: r.Tree, Parent: r.Parent, Session: session, Revision: r.Revision})
}

func acquireHolder(c AcquireClaim) string {
	holder := fmt.Sprintf("the %s of %s (claim %s, %s", c.Role, c.Issue, c.Token, c.State)
	if c.Session != "" {
		holder += ", session " + c.Session
	}
	return holder + ")"
}

func TakenInMayStart(takenIn, selected bool) bool {
	return !takenIn || selected
}
