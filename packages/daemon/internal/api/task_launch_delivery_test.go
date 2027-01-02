package api

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type taskDeliveryAuthority struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	launch   claim.TaskLaunch
	proof    claim.TaskLaunchProof
	session  string
	released bool
}

func (a *taskDeliveryAuthority) TaskLaunchEligible(_ context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (bool, error) {
	return !a.released && launch == a.launch && session == a.session && proof == a.proof, nil
}
