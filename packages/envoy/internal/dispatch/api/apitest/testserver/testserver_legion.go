//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type LegionTestOptions struct {
	AfterFenceCheck, AfterFenceGate, AfterRaiseGate func()
}

func legionTestServed(options LegionTestOptions, served *api.ServerForTest) {
	served.Hooks.AfterFenceCheck, served.FenceStepHooks.AfterGate, served.FenceRaiseHooks.AfterGate = options.AfterFenceCheck, options.AfterFenceGate, options.AfterRaiseGate
}

func FenceDaemonToken(jkt, project string) ciphertoken.Introspection {
	token := LiveDaemonToken(jkt)
	token.Session, token.Projects = core.LegionDaemonSessionPrefixForTest+project, []string{project}
	return token
}
