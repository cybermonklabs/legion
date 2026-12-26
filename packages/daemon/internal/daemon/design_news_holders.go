package daemon

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func holderTold(run record.RoleRun, role claim.Role, entry int64) workflow.NewsState {
	switch {
	case !record.RecordedClaimTakesNews(run.Claim, role, entry):
		return workflow.NewsAtNextStart
	case record.HoldsUntakenTask(run.Claim):
		return workflow.NewsWaitsForTask
	}
	return workflow.NewsSentNow
}

func newsOnlyRefusal(machine *supervise.Machine, found bool, role claim.Role, entry int64) string {
	if !found {
		return "no claim holds the role"
	}
	held := machine.Claim()
	given := held.GivenEntryOf(role)
	if record.NewsClaimTakes(given, entry, held.State, held.RuleHolds()) {
		return ""
	}
	switch {
	case given != entry:
		return fmt.Sprintf("the claim was given entry %d and the phases row of its step names %d, so its phase start carries the news", given, entry)
	case record.ClaimEnded(held.State):
		return fmt.Sprintf("the claim is %s, and the start that revives it carries the news", held.State)
	}
	return fmt.Sprintf("the %s's suspension holds the agent, and once a resume lifts it the start that resumes the agent carries the news", held.Holder())
}
