package workkit

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/answerkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
)

const (
	BlockedByMember = "blocked_by"
	needsMember     = "needs"
)

type IssueWaitsInput struct {
	Targets  []string        `json:"-" dispatch:"private"`
	Provided bool            `json:"-" dispatch:"private"`
	Field    string          `json:"-" dispatch:"private"`
	Absent   map[string]bool `json:"-" dispatch:"private"`
}

type IssueDependencyMembers struct {
	Needs, BlockedBy json.RawMessage `json:"-" dispatch:"private"`
}

func (input *UpdateIssueInput) dependencyMembers() IssueDependencyMembers {
	return IssueDependencyMembers{Needs: input.Needs, BlockedBy: input.BlockedBy}
}

func (input *UpdateIssueInput) ValidateJSONBody(body []byte) error {
	var err error
	input.Waits, err = DecodeIssueWaits(input.dependencyMembers(), body)
	return err
}

func (input *UpdateIssueInput) FirstJSONFault(body []byte, decodeErr error) error {
	return FirstDependencyFault(input.dependencyMembers(), body, decodeErr)
}

func (members IssueDependencyMembers) selectsNeeds() bool {
	return !absentOrNull(members.Needs) && !bytes.Equal(members.Needs, members.BlockedBy)
}

func DecodeIssueWaits(members IssueDependencyMembers, body []byte) (IssueWaitsInput, error) {
	if members.selectsNeeds() {
		input := IssueWaitsInput{Field: needsMember}
		if err := json.Unmarshal(members.Needs, &input.Targets); err != nil {
			return input, wirekit.Errorf(input.Code(), "needs must be an array of issue keys")
		}
		input.Provided = true
		return input, nil
	}
	input := IssueWaitsInput{Field: BlockedByMember}
	if len(members.BlockedBy) == 0 {
		return input, nil
	}
	var err error
	input.Targets, err = decodeBlockedByJSON(body)
	if err != nil {
		return input, answerkit.InvalidJSONBody(err)
	}
	input.Provided = !absentOrNull(members.BlockedBy)
	return input, nil
}

func decodeBlockedByJSON(body []byte) ([]string, error) {
	var input struct {
		BlockedBy []string `json:"blocked_by"`
	}
	err := json.NewDecoder(bytes.NewReader(body)).Decode(&input)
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
	_, err := decodeBlockedByJSON(body)
	var dependency *json.UnmarshalTypeError
	if errors.As(err, &dependency) && dependency.Offset < first.Offset {
		return err
	}
	return decodeErr
}

func (input IssueWaitsInput) Code() apicode.Code {
	if input.Field == needsMember {
		return apicode.NeedsInput
	}
	return apicode.BlockedByInput
}

const waitedIssueNotFoundText = "%s issue %s not found"

func (input IssueWaitsInput) NotFound(target string) error {
	return wirekit.Errorf(input.Code(), waitedIssueNotFoundText, input.Field, target)
}

func (input IssueWaitsInput) SelfRefused(issue string) error {
	if input.Field == BlockedByMember {
		return wirekit.Errorf(input.Code(), "%s cannot be blocked by itself", issue)
	}
	return wirekit.Errorf(input.Code(), "needs cannot name %s itself", issue)
}
