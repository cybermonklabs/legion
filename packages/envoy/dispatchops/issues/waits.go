package issues

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	BlockedByMember = "blocked_by"
	NeedsMember     = "needs"
)

// WaitsInput is what the body of an issue's write says of the issues that it waits for, from the member
// that Field names.
type WaitsInput struct {
	Targets  []string        `json:"-" dispatch:"private"`
	Provided bool            `json:"-" dispatch:"private"`
	Field    string          `json:"-" dispatch:"private"`
	Absent   map[string]bool `json:"-" dispatch:"private"`
}

// DependencyMembers are the two members of such a body that name those issues, as they were sent.
type DependencyMembers struct {
	Needs, BlockedBy json.RawMessage `json:"-" dispatch:"private"`
}

func (members DependencyMembers) selectsNeeds() bool {
	return !absentOrNull(members.Needs) && !bytes.Equal(members.Needs, members.BlockedBy)
}

// DecodeWaits reads members, those of body, which has decoded. Needs takes precedence, unless it is absent,
// null or the same bytes as BlockedBy.
func DecodeWaits(members DependencyMembers, body []byte) (WaitsInput, error) {
	if members.selectsNeeds() {
		input := WaitsInput{Field: NeedsMember}
		if err := json.Unmarshal(members.Needs, &input.Targets); err != nil {
			return input, apicode.Refuse(input.Code(), "needs must be an array of issue keys")
		}
		input.Provided = true
		return input, nil
	}
	input := WaitsInput{Field: BlockedByMember}
	if len(members.BlockedBy) == 0 {
		return input, nil
	}
	var err error
	input.Targets, err = decodeBlockedByJSON(body)
	if err != nil {
		return input, routing.InvalidJSONBody(err)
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

// FirstDependencyFault is the fault to refuse body for, whose decode failed with decodeErr: a fault of
// blocked_by where it stands before that one.
func FirstDependencyFault(members DependencyMembers, body []byte, decodeErr error) error {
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

// Code is the code that refuses the list that the write names.
func (input WaitsInput) Code() apicode.Code {
	if input.Field == NeedsMember {
		return apicode.NeedsInput
	}
	return apicode.BlockedByInput
}

// WaitedIssueNotFoundText is the format of NotFound's text: the member, then the issue.
const WaitedIssueNotFoundText = "%s issue %s not found"

func (input WaitsInput) NotFound(target string) error {
	return apicode.Refuse(input.Code(), WaitedIssueNotFoundText, input.Field, target)
}

func (input WaitsInput) SelfRefused(issue string) error {
	if input.Field == BlockedByMember {
		return apicode.Refuse(input.Code(), "%s cannot be blocked by itself", issue)
	}
	return apicode.Refuse(input.Code(), "needs cannot name %s itself", issue)
}
