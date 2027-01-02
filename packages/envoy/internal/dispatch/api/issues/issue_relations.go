package issues

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var (
	_ routing.JSONBodyValidator = (*issuekit.CreateIssueInput)(nil)
	_ routing.JSONBodyValidator = (*issuekit.CreateIssueV2Input)(nil)
	_ routing.JSONBodyValidator = (*core.UpdateIssueInput)(nil)
	_ routing.JSONBodyValidator = (*PatchIssueV2Input)(nil)

	_ routing.JSONFaultNamer = (*issuekit.CreateIssueInput)(nil)
	_ routing.JSONFaultNamer = (*issuekit.CreateIssueV2Input)(nil)
	_ routing.JSONFaultNamer = (*core.UpdateIssueInput)(nil)
	_ routing.JSONFaultNamer = (*PatchIssueV2Input)(nil)
)

func (input *PatchIssueV2Input) ValidateJSONBody(body []byte) error {
	var err error
	input.Waits, err = core.DecodeIssueNeeds(core.IssueDependencyMembers{Needs: input.Needs, BlockedBy: input.BlockedBy}, body)
	return err
}
