package supervise

import (
	"context"
	"strings"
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

// SessionConflicted answers whether a claim's recorded failure is a session name it does not hold. A relaunch that
// resumed that session is refused at every try, so the claim starts again only in a fresh session.
func SessionConflicted(failure string) bool {
	return strings.HasPrefix(failure, SessionNotItsOwn)
}

// restartCounts answers whether retry is the workflow's start of a root architect whose claim failed for a cause no
// failure budget counts. The workflow starts such an architect again wherever its root stands, so each such start
// counts toward the claim's launch budget, as does each run of the same start again after its launch failed the
// claim: a failure that stays then ends the claim once the starts spent the budget (rootFailureRanOut), and the
// outbox runs that start no more, instead of starting it again forever. A re-admission starts the claim on a new
// budget.
func (m *Machine) restartCounts(retry RequestRetry) bool { return RestartCounts(m.claim, retry) }

// RestartCounts answers restartCounts for retry of the claim c as it stands before retry. The outbox reads it to tell
// the start whose launch spent the launch budget of such starts from every other start whose launch failed.
func RestartCounts(c Claim, retry RequestRetry) bool {
	return retry.Row != 0 && !retry.OneAttemptLeft && retry.Readmission.Issue == "" && c.State == StateFailed &&
		c.treeRoot() && !BudgetRanOut(c.Failure)
}

// rootFailureRanOut answers the failure a root architect's claim ends with for why. Where why is a cause no failure
// budget counts and the starts after such failures spent the claim's launch budget (restartCounts), the claim ends
// as a launch refused past the limit does: its launch failures ran out.
func (m *Machine) rootFailureRanOut(ctx context.Context, why string) string {
	if !m.claim.treeRoot() || BudgetRanOut(why) || !spentAt(m.claim.Budgets.LaunchFailures, m.deps.Limits.LaunchFailures) ||
		!m.launchExhausted(ctx, true) {
		return why
	}
	return LaunchFailuresRanOut + ": " + why
}
