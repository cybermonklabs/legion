package core

import (
	"bytes"
	"encoding/json"
	"errors"

	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

const (
	blockedByMember = "blocked_by"
	needsMember     = "needs"
)

type IssueWaitsInput struct {
	targets  []string
	Provided bool `json:"-" dispatch:"private"`
	field    string
	absent   map[string]bool
}

type IssueDependencyMembers struct {
	Needs, BlockedBy json.RawMessage `json:"-" dispatch:"private"`
	Owner            string          `json:"-" dispatch:"private"`
}

func (input *CreateIssueInput) dependencyMembers() IssueDependencyMembers {
	return IssueDependencyMembers{Needs: input.Needs, BlockedBy: input.BlockedBy, Owner: "createIssueInput"}
}

func (input *UpdateIssueInput) dependencyMembers() IssueDependencyMembers {
	return IssueDependencyMembers{Needs: input.Needs, BlockedBy: input.BlockedBy, Owner: "updateIssueInput"}
}

func (input *CreateIssueInput) ValidateJSONBody(body []byte) error {
	var err error
	input.waits, err = DecodeIssueWaits(input.dependencyMembers(), body)
	return err
}

func (input *UpdateIssueInput) ValidateJSONBody(body []byte) error {
	var err error
	input.Waits, err = DecodeIssueWaits(input.dependencyMembers(), body)
	return err
}

func (input *CreateIssueInput) FirstJSONFault(body []byte, decodeErr error) error {
	return FirstDependencyFault(input.dependencyMembers(), body, decodeErr)
}

func (input *UpdateIssueInput) FirstJSONFault(body []byte, decodeErr error) error {
	return FirstDependencyFault(input.dependencyMembers(), body, decodeErr)
}

func (members IssueDependencyMembers) selectsNeeds() bool {
	return !absentOrNull(members.Needs) && !bytes.Equal(members.Needs, members.BlockedBy)
}

func DecodeIssueWaits(members IssueDependencyMembers, body []byte) (IssueWaitsInput, error) {
	if members.selectsNeeds() {
		input := IssueWaitsInput{field: needsMember}
		if err := json.Unmarshal(members.Needs, &input.targets); err != nil {
			return input, Errorf(input.code(), "needs must be an array of issue keys")
		}
		input.Provided = true
		return input, nil
	}
	input := IssueWaitsInput{field: blockedByMember}
	if len(members.BlockedBy) == 0 {
		return input, nil
	}
	var err error
	input.targets, err = decodeBlockedByJSON(body, members.Owner)
	if err != nil {
		return input, InvalidJSONBody(err)
	}
	input.Provided = !absentOrNull(members.BlockedBy)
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

func FirstDependencyFault(members IssueDependencyMembers, body []byte, decodeErr error) error {
	var first *json.UnmarshalTypeError
	if !errors.As(decodeErr, &first) || len(members.BlockedBy) == 0 || members.selectsNeeds() {
		return decodeErr
	}
	_, err := decodeBlockedByJSON(body, members.Owner)
	var dependency *json.UnmarshalTypeError
	if errors.As(err, &dependency) && dependency.Offset < first.Offset {
		return err
	}
	return decodeErr
}

func resolveIssueWaits(input IssueWaitsInput, seenBlockers ...string) (IssueWaitsInput, error) {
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
		return nil, apiform.CountExceeded(code, field, len(keys), contracts.MaxIssueBlockers)
	}
	keys = slices.Clone(keys)
	slices.Sort(keys)
	return slices.Compact(keys), nil
}

func (input IssueWaitsInput) code() apicode.Code {
	if input.field == needsMember {
		return apicode.NeedsInput
	}
	return apicode.BlockedByInput
}

func (input IssueWaitsInput) notFound(target string) error {
	return Errorf(input.code(), "%s issue %s not found", input.field, target)
}

func (input IssueWaitsInput) selfRefused(issue string) error {
	if input.field == blockedByMember {
		return Errorf(input.code(), "%s cannot be blocked by itself", issue)
	}
	return Errorf(input.code(), "needs cannot name %s itself", issue)
}
