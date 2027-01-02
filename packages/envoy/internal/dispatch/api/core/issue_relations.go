package core

import issueops "github.com/sjawhar/envoy/dispatchops/issues"

const BlockedByMember = issueops.BlockedByMember

type IssueWaitsInput = issueops.WaitsInput

func (input *UpdateIssueInput) dependencyMembers() issueops.DependencyMembers {
	return issueops.DependencyMembers{Needs: input.Needs, BlockedBy: input.BlockedBy}
}

func (input *UpdateIssueInput) ValidateJSONBody(body []byte) error {
	var err error
	input.Waits, err = issueops.DecodeWaits(input.dependencyMembers(), body)
	return err
}

func (input *UpdateIssueInput) FirstJSONFault(body []byte, decodeErr error) error {
	return issueops.FirstDependencyFault(input.dependencyMembers(), body, decodeErr)
}
