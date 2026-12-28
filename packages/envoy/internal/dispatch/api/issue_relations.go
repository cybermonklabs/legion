package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

var (
	_ issueWaitsBody = (*createIssueInput)(nil)
	_ issueWaitsBody = (*updateIssueInput)(nil)
	_ issueWaitsBody = (*patchIssueV2Input)(nil)
)

// issueWaitsBody is what the server asks a body for that takes an issue's dependency list.
type issueWaitsBody interface {
	routing.IssueDependencyBody
	routing.JSONBodyValidator
}

func (input *createIssueInput) DependencyMembers() routing.IssueDependencyMembers {
	return routing.IssueDependencyMembers{Needs: input.Needs, BlockedBy: input.BlockedBy, Owner: "createIssueInput"}
}

func (input *updateIssueInput) DependencyMembers() routing.IssueDependencyMembers {
	return routing.IssueDependencyMembers{Needs: input.Needs, BlockedBy: input.BlockedBy, Owner: "updateIssueInput"}
}

func (input *patchIssueV2Input) DependencyMembers() routing.IssueDependencyMembers {
	return routing.IssueDependencyMembers{Needs: input.Needs, BlockedBy: input.BlockedBy, Owner: "patchIssueV2Input"}
}

func (input *createIssueInput) ValidateJSONBody(body []byte) error {
	var err error
	input.waits, err = decodeIssueWaits(input.DependencyMembers(), body)
	return err
}

func (input *updateIssueInput) ValidateJSONBody(body []byte) error {
	var err error
	input.waits, err = decodeIssueWaits(input.DependencyMembers(), body)
	return err
}

func (input *patchIssueV2Input) ValidateJSONBody(body []byte) error {
	var err error
	input.waits, err = decodeIssueWaits(input.DependencyMembers(), body)
	return err
}

func selectsNeeds(members routing.IssueDependencyMembers) bool {
	return !absentOrNull(members.Needs) && !bytes.Equal(members.Needs, members.BlockedBy)
}

func decodeIssueWaits(members routing.IssueDependencyMembers, body []byte) (issueWaitsInput, error) {
	if selectsNeeds(members) {
		input := issueWaitsInput{field: needsMember}
		if err := json.Unmarshal(members.Needs, &input.targets); err != nil {
			return input, errorf(input.code(), "needs must be an array of issue keys")
		}
		input.provided = true
		return input, nil
	}
	input := issueWaitsInput{field: blockedByMember}
	if len(members.BlockedBy) == 0 {
		return input, nil
	}
	var err error
	input.targets, err = decodeBlockedByJSON(body, members.Owner)
	if err != nil {
		return input, invalidJSONBody(err)
	}
	input.provided = !absentOrNull(members.BlockedBy)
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

func dependencyFaultFirst(value any, body []byte, decodeErr error) error {
	input, ok := value.(routing.IssueDependencyBody)
	var first *json.UnmarshalTypeError
	if !ok || !errors.As(decodeErr, &first) {
		return nil
	}
	members := input.DependencyMembers()
	if len(members.BlockedBy) == 0 || selectsNeeds(members) {
		return nil
	}
	_, err := decodeBlockedByJSON(body, members.Owner)
	var dependency *json.UnmarshalTypeError
	if errors.As(err, &dependency) && dependency.Offset < first.Offset {
		return invalidJSONBody(err)
	}
	return nil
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
		return nil, countExceededError(code, field, len(keys), contracts.MaxIssueBlockers)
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
