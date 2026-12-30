package api

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var blockerListText = fmt.Sprintf("needs or blocked_by replaces the blockers that the request's credential sees with the list it names; [] clears them. "+
	"A blocker that the credential does not see stays, and the answer leaves it out. "+
	"A write that adds a blocker and would leave more than %d blockers that the credential sees is 400 BLOCKED_BY_INPUT, or NEEDS_INPUT for needs. "+
	"A write that adds none is never refused for that limit. "+
	"A needs, blocked_by, needs_add or needs_remove list of more than %d keys, counted before duplicates are removed, "+
	"is refused with the same code unless the credential sees more than %d blockers on the issue and each key is one of them. ",
	contracts.MaxIssueBlockers, contracts.MaxIssueBlockers, contracts.MaxIssueBlockers)

var (
	_ routing.JSONBodyValidator = (*core.CreateIssueInput)(nil)
	_ routing.JSONBodyValidator = (*core.UpdateIssueInput)(nil)
	_ routing.JSONBodyValidator = (*patchIssueV2Input)(nil)

	_ routing.JSONFaultNamer = (*core.CreateIssueInput)(nil)
	_ routing.JSONFaultNamer = (*core.UpdateIssueInput)(nil)
	_ routing.JSONFaultNamer = (*patchIssueV2Input)(nil)
)

func (input *patchIssueV2Input) dependencyMembers() core.IssueDependencyMembers {
	return core.IssueDependencyMembers{Needs: input.Needs, BlockedBy: input.BlockedBy, Owner: "patchIssueV2Input"}
}

func (input *patchIssueV2Input) ValidateJSONBody(body []byte) error {
	var err error
	input.Waits, err = core.DecodeIssueWaits(input.dependencyMembers(), body)
	return err
}

func (input *patchIssueV2Input) FirstJSONFault(body []byte, decodeErr error) error {
	return core.FirstDependencyFault(input.dependencyMembers(), body, decodeErr)
}
