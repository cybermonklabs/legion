package taskway

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// Orders gives the controller's orders to the agent of a claim, through the launcher that runs it.
type Orders struct {
	Runs     Runs
	Launcher Launcher
}

// OpenTurn is the turn that the claim's agent is in, and empty while it is in none.
func (o Orders) OpenTurn(token claim.Token) string {
	run, ok := o.Runs.AgentRun(token)
	if !ok {
		return ""
	}
	turn, _ := o.Launcher.AgentTurn(token, run.PodUID, run.Generation)
	return turn
}

func (o Orders) CancelTurn(ctx context.Context, token claim.Token, generation uint64, turn string) (bool, error) {
	run, ok := o.Runs.AgentRun(token)
	if !ok || run.Generation != generation {
		return false, runtime.ErrAgentNotOpen
	}
	return o.Launcher.AgentCancelTurn(ctx, token, run.PodUID, run.Generation, turn)
}

func (o Orders) Compact(ctx context.Context, token claim.Token, generation uint64, instructions string) (compacted bool, reason string, err error) {
	run, ok := o.Runs.AgentRun(token)
	if !ok || run.Generation != generation {
		return false, "", runtime.ErrAgentNotOpen
	}
	return o.Launcher.AgentCompact(ctx, token, run.PodUID, run.Generation, instructions)
}

// ControllerStart tells the launcher of the controller's run of that generation that its session is registered.
func (o Orders) ControllerStart(ctx context.Context, token claim.Token, generation uint64) error {
	run, ok := o.Runs.AgentRun(token)
	if !ok || run.Generation != generation {
		return runtime.ErrAgentNotOpen
	}
	return o.Launcher.AgentControllerStart(ctx, token, run.PodUID, run.Generation)
}
