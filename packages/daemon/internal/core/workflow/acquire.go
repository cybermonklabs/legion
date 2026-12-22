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

// ClaimRequest is one tree's claim to execute named tasks of another issue's selected plan, R30's
// ready subset: Tree is the claiming tree, Within the tree that manages the source issue now, and
// Pending the tree a take-in or takeover of the source waits to move it into. TreeChain and
// IssueChain are the claiming tree's root and the source issue, each followed by its Dispatch
// ancestors in this daemon's project, nearest first.
type ClaimRequest struct {
	Issue, Tree, Within, Pending string
	Done                         bool
	TreeChain, IssueChain        []string
	Tasks                        []ClaimTask
}

// ClaimTask is what the source's record holds of one named task. Found is false where its
// selected plan holds no executable task of the name. State is the task's state, and AwaitsAgent
// says it stands at its first step waiting for its agent. Ran says a step of it started at the
// source's generation, Acting names a start of it that runs now, Claim names another operation's
// live claim on it, and Unmet lists each of its needs that is not done.
type ClaimTask struct {
	ID, State, Acting, Claim string
	Found, AwaitsAgent, Ran  bool
	Unmet                    []string
}

type ClaimOutcome string

const (
	ClaimTake     ClaimOutcome = "take"
	ClaimTaken    ClaimOutcome = "taken"
	ClaimClosed   ClaimOutcome = "closed"
	ClaimPending  ClaimOutcome = "pending"
	ClaimOutside  ClaimOutcome = "outside"
	ClaimMissing  ClaimOutcome = "missing"
	ClaimHeld     ClaimOutcome = "held"
	ClaimNotReady ClaimOutcome = "not_ready"
)

// ClaimDecision names the task that stops a claim and what holds it, or the unmet needs.
type ClaimDecision struct {
	Outcome      ClaimOutcome
	Task, Holder string
}

// Claim decides a claim of a ready subset. The claiming tree gets execution of the named tasks and
// nothing else: the source's manager, plan and other tasks stay as they are. One task that cannot
// be claimed refuses the whole subset, so no claim takes a prefix. A task is claimable while no
// step of it has run and it waits at no act, or at its first step for its agent, with each need
// done; a live claim of another operation, or a start of it that runs now, holds it. Work the
// claiming tree manages already is its own, and work outside the claiming tree's composition
// (its root's Dispatch ancestry) is refused, since this release runs no other relationship.
func Claim(r ClaimRequest) ClaimDecision {
	switch {
	case r.Done:
		return ClaimDecision{Outcome: ClaimClosed, Holder: r.Issue + " is done"}
	case r.Tree != "" && r.Within == r.Tree:
		return ClaimDecision{Outcome: ClaimTaken}
	case r.Pending != "":
		return ClaimDecision{Outcome: ClaimPending, Holder: "the take-in of " + r.Issue + " into the tree of " + r.Pending}
	case len(r.TreeChain) == 0 || len(r.IssueChain) == 0 || r.TreeChain[len(r.TreeChain)-1] != r.IssueChain[len(r.IssueChain)-1]:
		return ClaimDecision{Outcome: ClaimOutside, Holder: r.Issue + " is outside the composition of the tree of " + r.Tree}
	}
	for _, t := range r.Tasks {
		switch {
		case !t.Found:
			return ClaimDecision{Outcome: ClaimMissing, Task: t.ID, Holder: "the selected plan of " + r.Issue + " has no task " + t.ID}
		case t.Claim != "":
			return ClaimDecision{Outcome: ClaimHeld, Task: t.ID, Holder: t.Claim}
		case t.Acting != "":
			return ClaimDecision{Outcome: ClaimHeld, Task: t.ID, Holder: t.Acting}
		case t.Ran || !(t.State == "waiting" || t.State == "running" && t.AwaitsAgent):
			return ClaimDecision{Outcome: ClaimHeld, Task: t.ID, Holder: fmt.Sprintf("task %s of %s, which is %s", t.ID, r.Issue, t.State)}
		case len(t.Unmet) > 0:
			return ClaimDecision{Outcome: ClaimNotReady, Task: t.ID, Holder: fmt.Sprintf("task %s of %s needs %s", t.ID, r.Issue, strings.Join(t.Unmet, ", "))}
		}
	}
	return ClaimDecision{Outcome: ClaimTake}
}

// ClaimedMayStart says whether the source's own start of a ready task may run: a task a claim waits
// for Dispatch to reserve does not, so the source's start and the claim's start are never both made.
func ClaimedMayStart(pending bool) bool {
	return !pending
}
