package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

// The body decoder checks the selected list's JSON type before authority and keyed-write
// handling. Keep the decoded targets so the write does not parse the dependency payload again.
func (input *createIssueInput) validateJSONBody(body []byte) error {
	var err error
	input.waits, err = decodeIssueWaits(input.Needs, input.BlockedBy, "createIssueInput", body)
	return err
}

func (input *updateIssueInput) validateJSONBody(body []byte) error {
	var err error
	input.waits, err = decodeIssueWaits(input.Needs, input.BlockedBy, "updateIssueInput", body)
	return err
}

func (input *patchIssueV2Input) validateJSONBody(body []byte) error {
	var err error
	input.waits, err = decodeIssueWaits(input.Needs, input.BlockedBy, "patchIssueV2Input", body)
	return err
}

// decodeIssueWaits selects non-null needs unless both members carry identical JSON bytes.
// The CLI sends that identical pair, so it keeps blocked_by's refusal identity. A null member
// names no dependency change. The full body preserves type faults in repeated blocked_by members.
func decodeIssueWaits(needs, blockedBy json.RawMessage, owner string, body []byte) (issueWaitsInput, error) {
	if !absentOrNull(needs) && !bytes.Equal(needs, blockedBy) {
		input := issueWaitsInput{field: needsMember}
		if err := json.Unmarshal(needs, &input.targets); err != nil {
			return input, errorf(input.code(), "needs must be an array of issue keys")
		}
		input.provided = true
		return input, nil
	}
	input := issueWaitsInput{field: blockedByMember}
	if len(blockedBy) == 0 {
		return input, nil
	}
	var err error
	input.targets, err = decodeBlockedByJSON(body, owner)
	if err != nil {
		return input, invalidJSONBody(err)
	}
	input.provided = !absentOrNull(blockedBy)
	return input, nil
}

// decodeBlockedByJSON reads every occurrence as []string, retaining the first type fault even
// when a later valid occurrence supplies the final list. Other body members are ignored.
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

// absentOrNull reports whether a body member was left out or sent as JSON null.
func absentOrNull(raw json.RawMessage) bool {
	return len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// dependencyFaultFirst preserves the first type fault in member order when blocked_by is
// selected. A different, non-null needs intentionally ignores blocked_by's type faults.
func dependencyFaultFirst(value any, body []byte, decodeErr error) error {
	var first *json.UnmarshalTypeError
	if !errors.As(decodeErr, &first) {
		return nil
	}
	var needs, blockedBy json.RawMessage
	var owner string
	switch input := value.(type) {
	case *createIssueInput:
		needs, blockedBy, owner = input.Needs, input.BlockedBy, "createIssueInput"
	case *updateIssueInput:
		needs, blockedBy, owner = input.Needs, input.BlockedBy, "updateIssueInput"
	case *patchIssueV2Input:
		needs, blockedBy, owner = input.Needs, input.BlockedBy, "patchIssueV2Input"
	default:
		return nil
	}
	if len(blockedBy) == 0 || (!absentOrNull(needs) && !bytes.Equal(needs, blockedBy)) {
		return nil
	}
	_, err := decodeBlockedByJSON(body, owner)
	var dependency *json.UnmarshalTypeError
	if errors.As(err, &dependency) && dependency.Offset < first.Offset {
		return invalidJSONBody(err)
	}
	return nil
}

// resolveIssueWaits bounds and normalizes the decoded dependency list before the write.
func resolveIssueWaits(input issueWaitsInput) (issueWaitsInput, error) {
	if len(input.targets) > contracts.MaxIssueBlockers {
		return input, countExceededError(input.code(), input.field, len(input.targets), contracts.MaxIssueBlockers)
	}
	slices.Sort(input.targets)
	input.targets = slices.Compact(input.targets)
	return input, nil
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
