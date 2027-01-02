package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const (
	BlockedByMember = "blocked_by"
	needsMember     = "needs"
)

// BlockedByRefusedText says what /api/v2 does with the older name of needs in a body (DecodeIssueNeeds).
const BlockedByRefusedText = "A body that names what the issue needs as blocked_by is 400 NEEDS_INPUT, " +
	"unless needs beside it names the same issues."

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
			return input, Errorf(input.Code(), "needs must be an array of issue keys")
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
		return input, InvalidJSONBody(err)
	}
	input.Provided = !absentOrNull(members.BlockedBy)
	return input, nil
}

// DecodeIssueNeeds reads what an issue needs from a body of /api/v2, which names it in needs alone. It
// takes the same issues in blocked_by beside them, since a dispatch command of an earlier release sends
// both, and refuses each other blocked_by, so that no body loses an issue that it names.
func DecodeIssueNeeds(members IssueDependencyMembers, body []byte) (IssueWaitsInput, error) {
	input, err := DecodeIssueWaits(IssueDependencyMembers{Needs: members.Needs}, body)
	if err != nil || absentOrNull(members.BlockedBy) {
		return input, err
	}
	var blockedBy []string
	if err := json.Unmarshal(members.BlockedBy, &blockedBy); err != nil || !input.Provided || !sameIssues(input.Targets, blockedBy) {
		return input, Errorf(apicode.NeedsInput, "blocked_by is named needs here: send the issues that this one needs as needs, without blocked_by")
	}
	return input, nil
}

func sameIssues(one, other []string) bool {
	return slices.Equal(slices.Compact(slices.Sorted(slices.Values(one))), slices.Compact(slices.Sorted(slices.Values(other))))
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
	return Errorf(input.Code(), waitedIssueNotFoundText, input.Field, target)
}

func (input IssueWaitsInput) SelfRefused(issue string) error {
	if input.Field == BlockedByMember {
		return Errorf(input.Code(), "%s cannot be blocked by itself", issue)
	}
	return Errorf(input.Code(), "needs cannot name %s itself", issue)
}
