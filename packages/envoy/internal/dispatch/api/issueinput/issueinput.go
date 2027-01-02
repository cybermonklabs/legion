// Package issueinput holds the body of a write of an issue's fields, as each address that takes it reads it, with
// the decoder of its members needs and blocked_by.
package issueinput

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	_ "github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

// BlockedByMember and NeedsMember are the two names of the list of the issues that an issue waits for.
const (
	BlockedByMember = "blocked_by"
	NeedsMember     = "needs"
)

// WaitedIssueNotFoundText refuses a key that no issue holds: the member that names it, and the key.
const WaitedIssueNotFoundText = "%s issue %s not found"

// UpdateIssueInput is the body of a write of an issue's fields.
type UpdateIssueInput struct {
	issues.Patch
	Title                     *string               `json:"title,omitempty" nullable:"true"`
	FoldedInto                *string               `json:"folded_into,omitempty"`
	FoldReason                *string               `json:"fold_reason,omitempty"`
	Rank                      *issues.RankInput     `json:"rank,omitempty" ornull:"true"`
	Labels                    *[]string             `json:"labels,omitempty" nullable:"true"`
	Priority                  json.RawMessage       `json:"priority,omitempty"`
	Route                     *string               `json:"route,omitempty" nullable:"true"`
	ExternalLinks             *[]model.ExternalLink `json:"external_links,omitempty" nullable:"true"`
	Assignee                  json.RawMessage       `json:"assignee,omitempty"`
	Parent                    json.RawMessage       `json:"parent,omitempty"`
	Needs                     json.RawMessage       `json:"needs,omitempty" nullable:"true"`
	BlockedBy                 json.RawMessage       `json:"blocked_by,omitempty" nullable:"true"`
	Waits                     IssueWaitsInput       `json:"-" dispatch:"private"`
	NeedsAdd                  *[]string             `json:"needs_add,omitempty" nullable:"true"`
	NeedsRemove               *[]string             `json:"needs_remove,omitempty" nullable:"true"`
	Advances                  *[]string             `json:"advances,omitempty" nullable:"true"`
	AdvancesRevision          *int64                `json:"advances_revision,omitempty" nullable:"true"`
	Components                json.RawMessage       `json:"components,omitempty"`
	Repo                      json.RawMessage       `json:"repo,omitempty"`
	DueDate                   json.RawMessage       `json:"due_date,omitempty"`
	Actor                     *model.Actor          `json:"actor,omitempty" ornull:"true"`
	RefuseOpenForeignChildren bool                  `json:"refuse_open_foreign_children,omitempty"`
}

// IssueComponentsInput is the member components of that body.
type IssueComponentsInput struct {
	Mode   *string   `json:"mode" required:"true"`
	IDs    *[]string `json:"ids"`
	Reason *string   `json:"reason"`
}

// IssueWaitsInput is the list of the issues that an issue is to wait for, and the member that gave it.
type IssueWaitsInput struct {
	Targets  []string        `json:"-" dispatch:"private"`
	Provided bool            `json:"-" dispatch:"private"`
	Field    string          `json:"-" dispatch:"private"`
	Absent   map[string]bool `json:"-" dispatch:"private"`
}

// IssueDependencyMembers holds the members needs and blocked_by of a body as they were sent.
type IssueDependencyMembers struct {
	Needs, BlockedBy json.RawMessage `json:"-" dispatch:"private"`
}

func (input *UpdateIssueInput) dependencyMembers() IssueDependencyMembers {
	return IssueDependencyMembers{Needs: input.Needs, BlockedBy: input.BlockedBy}
}

// ValidateJSONBody reads the list that the body gives.
func (input *UpdateIssueInput) ValidateJSONBody(body []byte) error {
	var err error
	input.Waits, err = DecodeIssueWaits(input.dependencyMembers(), body)
	return RefuseInvalidJSON(err)
}

// FirstJSONFault is the first fault of the body where the decoder met another before blocked_by.
func (input *UpdateIssueInput) FirstJSONFault(body []byte, decodeErr error) error {
	return FirstDependencyFault(input.dependencyMembers(), body, decodeErr)
}

func (members IssueDependencyMembers) selectsNeeds() bool {
	return !absentOrNull(members.Needs) && !bytes.Equal(members.Needs, members.BlockedBy)
}

// DecodeIssueWaits reads the list that the members of body give. It refuses a wrong needs, and returns the plain JSON
// error of a wrong blocked_by, which the body's own type words.
func DecodeIssueWaits(members IssueDependencyMembers, body []byte) (IssueWaitsInput, error) {
	if members.selectsNeeds() {
		input := IssueWaitsInput{Field: NeedsMember}
		if err := json.Unmarshal(members.Needs, &input.Targets); err != nil {
			return input, apicode.Refuse(input.Code(), "needs must be an array of issue keys")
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
		return input, err
	}
	input.Provided = !absentOrNull(members.BlockedBy)
	return input, nil
}

// RefuseInvalidJSON refuses the whole body for a JSON error of DecodeIssueWaits. A refusal stays itself.
func RefuseInvalidJSON(err error) error {
	if _, refused := errors.AsType[*apicode.Refused](err); refused || err == nil {
		return err
	}
	return apicode.InvalidJSONBody(err)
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

// FirstDependencyFault is the fault of blocked_by where it stands before the one that the decoder met, else decodeErr.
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

// Code is the code of a refusal of the list.
func (input IssueWaitsInput) Code() apicode.Code {
	if input.Field == NeedsMember {
		return apicode.NeedsInput
	}
	return apicode.BlockedByInput
}

// NotFound refuses target, a key that no issue holds.
func (input IssueWaitsInput) NotFound(target string) error {
	return apicode.Refuse(input.Code(), WaitedIssueNotFoundText, input.Field, target)
}

// SelfRefused refuses a list of issue that names issue itself.
func (input IssueWaitsInput) SelfRefused(issue string) error {
	if input.Field == BlockedByMember {
		return apicode.Refuse(input.Code(), "%s cannot be blocked by itself", issue)
	}
	return apicode.Refuse(input.Code(), "needs cannot name %s itself", issue)
}
