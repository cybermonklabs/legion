package issues

import (
	issueops "github.com/sjawhar/envoy/dispatchops/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var (
	_ routing.JSONBodyValidator = (*core.UpdateIssueInput)(nil)
	_ routing.JSONBodyValidator = (*PatchIssueV2Input)(nil)

	_ routing.JSONFaultNamer = (*core.UpdateIssueInput)(nil)
	_ routing.JSONFaultNamer = (*PatchIssueV2Input)(nil)
)

func (input *PatchIssueV2Input) dependencyMembers() issueops.DependencyMembers {
	return issueops.DependencyMembers{Needs: input.Needs, BlockedBy: input.BlockedBy}
}

func (input *PatchIssueV2Input) ValidateJSONBody(body []byte) error {
	var err error
	input.Waits, err = issueops.DecodeWaits(input.dependencyMembers(), body)
	return err
}

func (input *PatchIssueV2Input) FirstJSONFault(body []byte, decodeErr error) error {
	return issueops.FirstDependencyFault(input.dependencyMembers(), body, decodeErr)
}
