package core

import (
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/reviewer"
)

const SideQuestionWait = 60 * time.Second

type RewriteDefineConfig struct {
	Model reviewer.Model
	Rules []reviewer.RuleSet
}

type RewriteDefine struct {
	Config RewriteDefineConfig `json:"-" dispatch:"private"`
}
