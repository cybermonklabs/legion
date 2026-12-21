package workflow

import (
	"fmt"
	"slices"
	"strings"
)

type AcquireRequest struct {
	Issue           string
	Tree, Within    string
	Done            bool
	Pending         string
	PlannedBy       []string
	Children        []string
	IncludeChildren bool
	Claims          []AcquireClaim
	Starts          []AcquireStart
}

type AcquireClaim struct {
	Token, Issue, Role, Session, State string
	Unstarted                          bool
}

type AcquireStart struct {
	Row         int64
	Issue, Role string
	Acting      bool
}

type AcquireOutcome string

const (
	AcquireTake     AcquireOutcome = "take"
	AcquireTaken    AcquireOutcome = "taken"
	AcquireClosed   AcquireOutcome = "closed"
	AcquirePending  AcquireOutcome = "pending"
	AcquireHeld     AcquireOutcome = "held"
	AcquirePlanned  AcquireOutcome = "planned"
	AcquireChildren AcquireOutcome = "children"
)

type AcquireDecision struct {
	Outcome AcquireOutcome
	Holder  string
	Hold    []int64
}

// Acquire decides a take-in. A started claim holds the issue whether its session is live or silent,
// since its holder may be doing the work. A queued start that has not acted is held, not a holder:
// the take-in's receipt supersedes it, so one start of the issue stays eligible.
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

func TakenInMayStart(takenIn, selected bool) bool {
	return !takenIn || selected
}
