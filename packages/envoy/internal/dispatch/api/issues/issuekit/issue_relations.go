package issuekit

import (
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

func (input *CreateIssueInput) dependencyMembers() core.IssueDependencyMembers {
	return core.IssueDependencyMembers{Needs: input.Needs, BlockedBy: input.BlockedBy}
}

func (input *CreateIssueInput) ValidateJSONBody(body []byte) error {
	var err error
	input.waits, err = core.DecodeIssueWaits(input.dependencyMembers(), body)
	return err
}

func (input *CreateIssueInput) FirstJSONFault(body []byte, decodeErr error) error {
	return core.FirstDependencyFault(input.dependencyMembers(), body, decodeErr)
}

func (input *CreateIssueV2Input) ValidateJSONBody(body []byte) error {
	var err error
	input.waits, err = core.DecodeIssueNeeds(input.dependencyMembers(), body)
	return err
}

func resolveIssueWaits(input core.IssueWaitsInput) (core.IssueWaitsInput, error) {
	targets, err := boundedIssueKeys(input.Code(), input.Field, input.Targets)
	if err != nil {
		return input, err
	}
	input.Targets = targets
	return input, nil
}

func boundedIssueKeys(code apicode.Code, field string, keys []string) ([]string, error) {
	if len(keys) > contracts.MaxIssueBlockers {
		return nil, apiform.CountExceeded(code, field, len(keys), contracts.MaxIssueBlockers)
	}
	slices.Sort(keys)
	return slices.Compact(keys), nil
}
