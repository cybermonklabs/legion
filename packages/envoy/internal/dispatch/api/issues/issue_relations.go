package issues

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var (
	_ routing.JSONBodyValidator = (*issuekit.CreateIssueInput)(nil)
	_ routing.JSONBodyValidator = (*core.UpdateIssueInput)(nil)
	_ routing.JSONBodyValidator = (*PatchIssueV2Input)(nil)

	_ routing.JSONFaultNamer = (*issuekit.CreateIssueInput)(nil)
	_ routing.JSONFaultNamer = (*core.UpdateIssueInput)(nil)
	_ routing.JSONFaultNamer = (*PatchIssueV2Input)(nil)
)

func (input *PatchIssueV2Input) dependencyMembers() core.IssueDependencyMembers {
	return core.IssueDependencyMembers{Needs: input.Needs, BlockedBy: input.BlockedBy}
}

func (input *PatchIssueV2Input) ValidateJSONBody(body []byte) error {
	var err error
	input.Waits, err = core.DecodeIssueWaits(input.dependencyMembers(), body)
	return err
}

func (input *PatchIssueV2Input) FirstJSONFault(body []byte, decodeErr error) error {
	return core.FirstDependencyFault(input.dependencyMembers(), body, decodeErr)
}
