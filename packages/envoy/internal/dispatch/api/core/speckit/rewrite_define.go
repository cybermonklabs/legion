package speckit

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

const SideQuestionWait = 60 * time.Second

type RewriteDefineConfig struct {
	Model reviewer.Model
	Rules []reviewer.RuleSet
}

type RewriteDefine struct {
	Config RewriteDefineConfig `json:"-" dispatch:"private"`
}
