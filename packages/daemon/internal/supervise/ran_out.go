package supervise

import (
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// The sentences a claim's failure starts with when one of its failure budgets ran out: its launch failures, its
// deaths with work outstanding, or its prompt retirements.
const (
	LaunchFailuresRanOut = "launch failures ran out"
	DeathsRanOut         = "deaths with work outstanding ran out"
	PromptRetiresRanOut  = "prompt retirements ran out"
)

// SessionNotItsOwn starts the failure of a claim that records a session name another claim, or none, holds.
const SessionNotItsOwn = "session name not its own"

// BudgetRanOut answers whether a claim's recorded failure is one of its failure budgets running out. Every other
// failure ends the claim for its cause alone: a system prompt too large to launch, a GitHub token not minted
// within the hour, a provider error that cannot clear, or a session name the claim does not hold.
func BudgetRanOut(failure string) bool {
	for _, ranOut := range []string{LaunchFailuresRanOut, DeathsRanOut, PromptRetiresRanOut} {
		if strings.HasPrefix(failure, ranOut) {
			return true
		}
	}
	return false
}

// endsOnBudget answers whether the claim ends when one of its failure budgets runs out. The project's controller
// does not (holdPastBudget): nothing is told of its failed claim, and the keeper would retry it only after one to
// thirty minutes on fresh budgets.
func (c Claim) endsOnBudget() bool { return c.Role != claim.RoleController }

// SessionConflicted answers whether a claim's recorded failure is a session name it does not hold. A relaunch that
// resumed that session is refused at every try, so the claim starts again only in a fresh session.
func SessionConflicted(failure string) bool {
	return strings.HasPrefix(failure, SessionNotItsOwn)
}

// restartCounts answers whether retry is the workflow's start of an architect whose claim failed for a cause no
// failure budget counts: a root architect, which the workflow starts again wherever its root stands, or the owner of
// an acceptance, which the workflow starts again there (RequestRetry.AfterFailure). Each such start counts toward
// the claim's launch budget, as does each run of the same start again after its launch failed the claim: a failure
// that stays then ends the claim once the starts spent the budget (restartFailureRanOut), and the outbox runs that
// start no more, instead of starting it again forever. Ready keeps that count, as it does for every claim (ready),
// so a failure after ready counts too, unless the run stayed up for launchFailureWindow (forgiveLaunchFailures). A
// re-admission starts the claim on a new budget.
func (m *Machine) restartCounts(retry RequestRetry) bool { return RestartCounts(m.claim, retry) }

// RestartCounts answers restartCounts for retry of the claim c as it stands before retry. The outbox reads it to tell
// the start whose launch spent the launch budget of such starts from every other start whose launch failed.
func RestartCounts(c Claim, retry RequestRetry) bool {
	return retry.Row != 0 && !retry.OneAttemptLeft && retry.Readmission.Issue == "" && c.State == StateFailed &&
		(c.treeRoot() || retry.AfterFailure) && !BudgetRanOut(c.Failure)
}

// restartFailureRanOut answers the failure an architect's claim ends with for why. Where why is a cause no failure
// budget counts and the starts after such failures spent the claim's launch budget (restartCounts), the claim ends
// as a launch refused past the limit does: its launch failures ran out. A claim whose failure ran out a budget is not
// started again automatically: the workflow does not restart it after its end, and the outbox launches a tree root
// architect's claim that so failed for no start but a person's re-admission of its root; a person's or the
// controller's asked retry starts it again. A root architect that owes a held refresh ends so too: the wait of an
// hour that lets such an architect relaunch past the limit (launchExhausted) paces its relaunches, and nothing paces
// the workflow's starts.
func (m *Machine) restartFailureRanOut(why string) string {
	if m.claim.Role != claim.RoleArchitect || BudgetRanOut(why) {
		return why
	}
	m.forgiveLaunchFailures()
	if !spentAt(m.claim.Budgets.LaunchFailures, m.deps.Limits.LaunchFailures) {
		return why
	}
	return LaunchFailuresRanOut + ": " + why
}

// forgiveLaunchFailures starts a claim's count of launch failures over at a failure that ends a run that stayed up:
// the claim is still ready, busy or idle, no start failed since its ready, and launchFailureWindow passed since
// then. Every claim keeps its launch failures through ready (ready): a claim relaunches after each death, and the
// workflow starts a failed root architect again wherever its root stands and a failed owner at its acceptance, so a
// run that fails soon after each ready must spend the launch budget, or the claim starts again without end. A failure
// before ready, as of a process that dies before it registers, ends no such run, so a run that stayed up starts the
// count over once.
func (m *Machine) forgiveLaunchFailures() {
	if !slices.Contains(unready, m.claim.State) && m.claim.stayedUp(m.deps.Clock.Now()) {
		m.claim.Budgets.LaunchFailures = 0
	}
}

// stayedUp answers whether the claim's run since its last ready stayed up for launchFailureWindow by now.
func (c Claim) stayedUp(now time.Time) bool {
	return !c.LastReady.IsZero() && c.LastStartFailureAt.IsZero() && !now.Before(c.LastReady.Add(launchFailureWindow))
}
