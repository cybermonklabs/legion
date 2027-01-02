package daemon

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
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
	// A start lifts a stop that is older than it, and a person's stop is not for news to lift. By command the news waits
	// as a message instead.
	if held.StopHolds() && !machine.TakesTasksByCommand() {
		return "the claim's stop holds, and the write that lifts it queues the next look at the news"
	}
	given := held.GivenEntryOf(role)
	if record.NewsClaimTakes(given, entry, held.State) {
		return ""
	}
	if given != entry {
		return fmt.Sprintf("the claim was given entry %d and the phases row of its step names %d, so its phase start carries the news", given, entry)
	}
	return fmt.Sprintf("the claim is %s, and the start that revives it carries the news", held.State)
}
