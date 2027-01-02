package requestkit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func NewRewriteDefine(cfg core.RewriteDefineConfig) *core.RewriteDefine {
	return &core.RewriteDefine{Config: cfg}
}
