//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

type LegionTestOptions struct {
	AfterFenceCheck, AfterFenceGate, AfterRaiseGate func()
}

func legionTestServed(options LegionTestOptions, served *api.ServerForTest) {
	served.AfterFenceCheck, served.FenceStepHooks.AfterGate, served.FenceRaiseHooks.AfterGate = options.AfterFenceCheck, options.AfterFenceGate, options.AfterRaiseGate
}

func FenceDaemonToken(jkt, project string) ciphertoken.Introspection {
	token := LiveDaemonToken(jkt)
	token.Session, token.Projects = core.LegionDaemonSessionPrefixForTest+project, []string{project}
	return token
}
