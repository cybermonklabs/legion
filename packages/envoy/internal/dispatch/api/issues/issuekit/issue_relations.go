package issuekit

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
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
