package record

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// ActClaim names the claim of an issue that one act of its plan (a step, a retro or a merge) runs
// on, as the rule that a claim does one act at a time keys it (workflow's waitForAgent): two acts of
// one issue run on one claim exactly when their ActClaims are equal. One claim is one agent process
// and session, which holds one pending task and one given entry (supervise.Claim's Pending and
// GivenEntry), so a second act delivered to a claim that runs one would replace the first act's
// task, or be read as an entry the claim was already given.
//
// It is named by the name the claim's token ends in (claim.AgentToken, claim.Token.Cut), which
// tells the claims of one issue apart. One claim serves each role of an issue (claim.NewToken), and
// NameAgents names the first agent of a role for the role and leaves the next agent of that role no
// name: both run on the role's own claim, the claim a start that names none reaches
// (SuperviseRequest.ClaimOf), whose token ends in the role's name. So an act whose agent has no name
// runs on the claim of the role that works it (RunningStep.Role), and an act whose agent has a name
// on the claim that name ends: the role's own where the name is the role's, and the claim of an
// agent of a key otherwise, which no release writes yet (NameAgents). An agent's name never keys the
// rule alone: the agent with no name and the agent named for its role are two names of one claim.
//
// The architect works an act of a plan only as the owner of its acceptance, on the issue's own
// architect's claim (OwnerClaim), which is no phase worker's claim and which the rule does not hold:
// the acceptance never waits (workflow's Engine.start starts it before any wait) and occupies no
// worker's claim, so its act has none (RunningStep.Claim and PlaceClaim answer false). The zero
// ActClaim names no claim.
type ActClaim struct{ name claim.Agent }

// String is the name the claim's token ends in, as a log line names the claim; "" for the zero
// ActClaim.
func (c ActClaim) String() string { return string(c.name) }

// Claim is the claim s runs on (ActClaim): the claim its agent's name ends, and its role's own claim
// where its agent has no name; false for an act the architect works, the owner's acceptance, and
// for a step no role works.
func (s RunningStep) Claim() (ActClaim, bool) {
	switch {
	case s.Role == claim.RoleArchitect || s.Role == "":
		return ActClaim{}, false
	case s.Agent != "":
		return ActClaim{name: s.Agent}, true
	}
	return ActClaim{name: claim.Agent(s.Role)}, true
}

// ToldAgent is the agent whose record of the approved design s's agent reads and writes
// (DesignTold.Agent): for an act a worker's claim runs, the name of that claim (Claim), so the agent
// named for its role and an agent of that role with no name (NameAgents), which run on the role's
// one claim and in its one session, take one record, and no step of a worker reads or writes the
// issue's own record (agent "") as its own, which a step of the key owner and a member that runs
// no step read; and for an act no worker's claim runs, the architect's acceptance, the name its
// agent carries (RunningStep.Agent): none for a step of the key owner, whose record is the issue's
// own, and the architect's for a run with no plan rows (PlaceAgent). For a step of a plan of one
// task and of a run with no plan rows it is the step's agent's name: NameAgents names each
// worker's agent there for its role, and such a run names its one step's agent for the role of its
// phase.
func (s RunningStep) ToldAgent() claim.Agent {
	if act, ok := s.Claim(); ok {
		return act.name
	}
	return s.Agent
}

// PlaceClaim is the claim the act at place of a task runs on (ActClaim), where step is the plan
// step whose agent works place (planned; false where none does: a merge, which no plan step works,
// since every stored task holds a step of the type implementation, whose agent works its retro):
// the act read as an issue's running steps read the act there (stepOfRow, RunningStep.Claim), so
// an act that waits and an act that runs are keyed by one rule.
func PlaceClaim(step PlanStep, planned bool, place TaskPlace) (ActClaim, bool) {
	row := pods.RunningRow{Task: step.Task, Kind: place.Kind, Position: place.Position}
	if planned {
		row.Role, row.Key, row.Agent, row.At = step.Role, step.AgentKey, string(step.Agent), step.Position
	}
	return stepOfRow(row).Claim()
}
