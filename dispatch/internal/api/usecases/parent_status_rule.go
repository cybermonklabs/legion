package usecases

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func parentStatusRuleWriter() core.IssueWriter {
	return core.IssueWriter{Actor: core.ParentStatusRuleActor}
}
