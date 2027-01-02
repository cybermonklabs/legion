package issues

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var (
	_ routing.JSONBodyValidator = (*issuekit.CreateIssueInput)(nil)
	_ routing.JSONBodyValidator = (*core.UpdateIssueInput)(nil)

	_ routing.JSONFaultNamer = (*issuekit.CreateIssueInput)(nil)
	_ routing.JSONFaultNamer = (*core.UpdateIssueInput)(nil)
)
