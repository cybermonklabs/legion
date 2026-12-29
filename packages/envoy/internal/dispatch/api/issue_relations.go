package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	blockedByMember = "blocked_by"
	needsMember     = "needs"
)

var blockerListText = fmt.Sprintf("needs or blocked_by replaces the blockers that the request's credential sees with the list it names; [] clears them. "+
	"A blocker that the credential does not see stays, and the answer leaves it out. "+
	"A write that adds a blocker and would leave more than %d blockers that the credential sees is 400 BLOCKED_BY_INPUT, or NEEDS_INPUT for needs. "+
	"A write that adds none is never refused for that limit. "+
	"A needs, blocked_by, needs_add or needs_remove list of more than %d keys, counted before duplicates are removed, "+
	"is refused with the same code unless the credential sees more than %d blockers on the issue and each key is one of them. ",
	contracts.MaxIssueBlockers, contracts.MaxIssueBlockers, contracts.MaxIssueBlockers)

type issueWaitsInput struct {
	targets  []string
	provided bool
	field    string
}

type issueDependencyMembers struct {
	needs, blockedBy json.RawMessage
	owner            string
}

var (
	_ routing.JSONBodyValidator = (*createIssueInput)(nil)
	_ routing.JSONBodyValidator = (*updateIssueInput)(nil)
	_ routing.JSONBodyValidator = (*patchIssueV2Input)(nil)

	_ routing.JSONFaultNamer = (*createIssueInput)(nil)
	_ routing.JSONFaultNamer = (*updateIssueInput)(nil)
	_ routing.JSONFaultNamer = (*patchIssueV2Input)(nil)
)

func (input *createIssueInput) dependencyMembers() issueDependencyMembers {
	return issueDependencyMembers{needs: input.Needs, blockedBy: input.BlockedBy, owner: "createIssueInput"}
}

func (input *updateIssueInput) dependencyMembers() issueDependencyMembers {
	return issueDependencyMembers{needs: input.Needs, blockedBy: input.BlockedBy, owner: "updateIssueInput"}
}

func (input *patchIssueV2Input) dependencyMembers() issueDependencyMembers {
	return issueDependencyMembers{needs: input.Needs, blockedBy: input.BlockedBy, owner: "patchIssueV2Input"}
}

func (input *createIssueInput) ValidateJSONBody(body []byte) error {
	var err error
	input.waits, err = decodeIssueWaits(input.dependencyMembers(), body)
	return err
}

func (input *updateIssueInput) ValidateJSONBody(body []byte) error {
	var err error
	input.waits, err = decodeIssueWaits(input.dependencyMembers(), body)
	return err
}

func (input *patchIssueV2Input) ValidateJSONBody(body []byte) error {
	var err error
	input.waits, err = decodeIssueWaits(input.dependencyMembers(), body)
	return err
}

func (input *createIssueInput) FirstJSONFault(body []byte, decodeErr error) error {
	return firstDependencyFault(input.dependencyMembers(), body, decodeErr)
}

func (input *updateIssueInput) FirstJSONFault(body []byte, decodeErr error) error {
	return firstDependencyFault(input.dependencyMembers(), body, decodeErr)
}

func (input *patchIssueV2Input) FirstJSONFault(body []byte, decodeErr error) error {
	return firstDependencyFault(input.dependencyMembers(), body, decodeErr)
}

func (members issueDependencyMembers) selectsNeeds() bool {
	return !absentOrNull(members.needs) && !bytes.Equal(members.needs, members.blockedBy)
}

func decodeIssueWaits(members issueDependencyMembers, body []byte) (issueWaitsInput, error) {
	if members.selectsNeeds() {
		input := issueWaitsInput{field: needsMember}
		if err := json.Unmarshal(members.needs, &input.targets); err != nil {
			return input, errorf(input.code(), "needs must be an array of issue keys")
		}
		input.provided = true
		return input, nil
	}
	input := issueWaitsInput{field: blockedByMember}
	if len(members.blockedBy) == 0 {
		return input, nil
	}
	var err error
	input.targets, err = decodeBlockedByJSON(body, members.owner)
	if err != nil {
		return input, invalidJSONBody(err)
	}
	input.provided = !absentOrNull(members.blockedBy)
	return input, nil
}

func decodeBlockedByJSON(body []byte, owner string) ([]string, error) {
	var input struct {
		BlockedBy []string `json:"blocked_by"`
	}
	err := json.NewDecoder(bytes.NewReader(body)).Decode(&input)
	var wrongType *json.UnmarshalTypeError
	if errors.As(err, &wrongType) {
		wrongType.Struct = owner
	}
	return input.BlockedBy, err
}

func absentOrNull(raw json.RawMessage) bool {
	return len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func firstDependencyFault(members issueDependencyMembers, body []byte, decodeErr error) error {
	var first *json.UnmarshalTypeError
	if !errors.As(decodeErr, &first) || len(members.blockedBy) == 0 || members.selectsNeeds() {
		return decodeErr
	}
	_, err := decodeBlockedByJSON(body, members.owner)
	var dependency *json.UnmarshalTypeError
	if errors.As(err, &dependency) && dependency.Offset < first.Offset {
		return err
	}
	return decodeErr
}

func resolveIssueWaits(input issueWaitsInput, seenBlockers ...string) (issueWaitsInput, error) {
	targets, err := boundedIssueKeys(input.code(), input.field, input.targets, seenBlockers)
	if err != nil {
		return input, err
	}
	input.targets = targets
	return input, nil
}

func boundedIssueKeys(code apicode.Code, field string, keys, seenBlockers []string) ([]string, error) {
	unseen := func(key string) bool { return !slices.Contains(seenBlockers, key) }
	if len(keys) > contracts.MaxIssueBlockers && slices.ContainsFunc(keys, unseen) {
		return nil, countExceededError(code, field, len(keys), contracts.MaxIssueBlockers)
	}
	keys = slices.Clone(keys)
	slices.Sort(keys)
	return slices.Compact(keys), nil
}

func (input issueWaitsInput) code() apicode.Code {
	if input.field == needsMember {
		return apicode.NeedsInput
	}
	return apicode.BlockedByInput
}

func (input issueWaitsInput) notFound(target string) error {
	return errorf(input.code(), "%s issue %s not found", input.field, target)
}

func (input issueWaitsInput) selfRefused(issue string) error {
	if input.field == blockedByMember {
		return errorf(input.code(), "%s cannot be blocked by itself", issue)
	}
	return errorf(input.code(), "needs cannot name %s itself", issue)
}
