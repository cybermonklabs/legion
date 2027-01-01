package requestkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func NewRewriteDefine(cfg core.RewriteDefineConfig) *core.RewriteDefine {
	return &core.RewriteDefine{Config: cfg}
}
