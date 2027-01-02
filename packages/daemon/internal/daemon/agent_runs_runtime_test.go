package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type agentProgramRuntime struct {
	runtime.Runtime
	// starts, when it is set, gets each word that the controller's session is registered.
	starts chan<- controllerStartOrder
}

type controllerStartOrder struct {
	token      claim.Token
	pod        string
	generation uint64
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

func (a agentProgramRuntime) AgentControllerStart(_ context.Context, token claim.Token, pod string, generation uint64) error {
	if a.starts != nil {
		a.starts <- controllerStartOrder{token: token, pod: pod, generation: generation}
	}
	return nil
}

func (agentProgramRuntime) AgentEnrollment(context.Context, claim.Token, string, uint64, string) error {
	return nil
}

func (agentProgramRuntime) AgentPodToken(context.Context, claim.Token, string, uint64) (string, error) {
	return "", nil
}
