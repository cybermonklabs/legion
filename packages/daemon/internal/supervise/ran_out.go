package supervise

import (
	"context"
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
// start no more, instead of starting it again forever. Ready keeps that count (ready), so a failure after ready
// counts too, unless the run stayed up for launchFailureWindow (forgiveLaunchFailures). A re-admission starts the
// claim on a new budget.
func (m *Machine) restartCounts(retry RequestRetry) bool { return RestartCounts(m.claim, retry) }

// RestartCounts answers restartCounts for retry of the claim c as it stands before retry. The outbox reads it to tell
// the start whose launch spent the launch budget of such starts from every other start whose launch failed.
func RestartCounts(c Claim, retry RequestRetry) bool {
	return retry.Row != 0 && !retry.OneAttemptLeft && retry.Readmission.Issue == "" && c.State == StateFailed &&
		(c.treeRoot() || retry.AfterFailure) && !BudgetRanOut(c.Failure)
}

// restartFailureRanOut answers the failure an architect's claim ends with for why. Where why is a cause no failure
// budget counts and the starts after such failures spent the claim's launch budget (restartCounts), the claim ends
// as a launch refused past the limit does: its launch failures ran out. The workflow starts no claim again whose
// failure ran out a budget.
func (m *Machine) restartFailureRanOut(ctx context.Context, why string) string {
	if !m.claim.keepsLaunchFailures() || BudgetRanOut(why) {
		return why
	}
	m.forgiveLaunchFailures()
	if !spentAt(m.claim.Budgets.LaunchFailures, m.deps.Limits.LaunchFailures) || !m.launchExhausted(ctx, true) {
		return why
	}
	return LaunchFailuresRanOut + ": " + why
}

// forgiveLaunchFailures starts an architect's count of launch failures over when its run stayed up: it reached
// ready, no start failed since, and launchFailureWindow passed since its ready. An architect keeps its launch
// failures through ready (keepsLaunchFailures), because the workflow starts it again after a failure: a root
// architect wherever its root stands, the owner of an acceptance there. A run that fails soon after each ready must
// spend the launch budget, or the architect starts again for as long as its issue is open.
func (m *Machine) forgiveLaunchFailures() {
	if m.claim.keepsLaunchFailures() && m.claim.stayedUp(m.deps.Clock.Now()) {
		m.claim.Budgets.LaunchFailures = 0
	}
}

// stayedUp answers whether the claim's run since its last ready stayed up for launchFailureWindow by now.
func (c Claim) stayedUp(now time.Time) bool {
	return !c.LastReady.IsZero() && c.LastStartFailureAt.IsZero() && !now.Before(c.LastReady.Add(launchFailureWindow))
}

// keepsLaunchFailures answers whether the claim keeps its launch failures through ready: an architect does, since the
// workflow starts it again after its failures (restartCounts).
func (c Claim) keepsLaunchFailures() bool { return c.Role == claim.RoleArchitect }
