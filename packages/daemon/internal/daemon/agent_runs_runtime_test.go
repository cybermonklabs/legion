package daemon

import (
	"context"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

type agentProgramRuntime struct {
	runtime.Runtime
}

func (agentProgramRuntime) AgentConnection(claim.Token, string, uint64) (uint64, bool) {
	return 1, true
}

func (agentProgramRuntime) AgentTurn(claim.Token, string, uint64) (string, bool) { return "", true }

func (agentProgramRuntime) AgentCancelTurn(context.Context, claim.Token, string, uint64, string) (bool, error) {
	return false, nil
}

func (agentProgramRuntime) AgentCompact(context.Context, claim.Token, string, uint64, string) (bool, string, error) {
	return false, "", nil
}

func (agentProgramRuntime) AgentEnrollment(context.Context, claim.Token, string, uint64, string) error {
	return nil
}

func (agentProgramRuntime) AgentPodToken(context.Context, claim.Token, string, uint64) (string, error) {
	return "", nil
}
