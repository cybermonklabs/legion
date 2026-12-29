package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	blockedByMember = "blocked_by"
	needsMember     = "needs"
)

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

func resolveIssueWaits(input issueWaitsInput) (issueWaitsInput, error) {
	targets, err := boundedIssueKeys(input.code(), input.field, input.targets)
	if err != nil {
		return input, err
	}
	input.targets = targets
	return input, nil
}

func boundedIssueKeys(code apicode.Code, field string, keys []string) ([]string, error) {
	if len(keys) > contracts.MaxIssueBlockers {
		return nil, apiform.CountExceeded(code, field, len(keys), contracts.MaxIssueBlockers)
	}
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
