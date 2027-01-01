package requestkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func LaterPostAtCall() *core.RuleAtCall {
	return core.RuleAtCallOf(apicode.RecoveryUnreadable, "this server does not read the message: only the call says whether a server that reads it answers")
}
