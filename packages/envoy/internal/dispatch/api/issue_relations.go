package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"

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
func (input *createIssueInput) validateJSONBody() error {
	var err error
	input.waits, err = decodeIssueWaits(input.Needs, input.BlockedBy, "createIssueInput")
	return err
}

func (input *updateIssueInput) validateJSONBody() error {
	var err error
	input.waits, err = decodeIssueWaits(input.Needs, input.BlockedBy, "updateIssueInput")
	return err
}

func (input *patchIssueV2Input) validateJSONBody() error {
	var err error
	input.waits, err = decodeIssueWaits(input.Needs, input.BlockedBy, "patchIssueV2Input")
	return err
}

// decodeIssueWaits picks the dependency list a write names. A needs that is not null takes
// precedence over blocked_by, whatever blocked_by holds. A needs that carries the same JSON as
// blocked_by is read as blocked_by: a client that sends one list under both names, as the
// dispatch command does, is refused as a write of blocked_by alone was, BLOCKED_BY_INPUT or
// INVALID_JSON with the decoder's text. A null under either name means that name was not sent,
// as a null blocked_by has always meant: a null or absent needs leaves blocked_by to decide, and
// when both are null or absent the write names no dependencies and leaves them as they are.
func decodeIssueWaits(needs, blockedBy json.RawMessage, owner string) (issueWaitsInput, error) {
	if !absentOrNull(needs) && !bytes.Equal(needs, blockedBy) {
		input := issueWaitsInput{field: needsMember}
		if err := json.Unmarshal(needs, &input.targets); err != nil {
			return input, errorf(input.code(), "needs must be an array of issue keys")
		}
		input.provided = true
		return input, nil
	}
	input := issueWaitsInput{field: blockedByMember}
	if absentOrNull(blockedBy) {
		return input, nil
	}
	if err := json.Unmarshal(blockedBy, &input.targets); err != nil {
		var wrongType *json.UnmarshalTypeError
		if errors.As(err, &wrongType) {
			// Keep the path below the member ("blocked_by.1" for an element that is no string)
			// so the refusal names the field and element the body's []string decoder rejects.
			field := blockedByMember
			if wrongType.Field != "" {
				field += "." + wrongType.Field
			}
			wrongType.Struct, wrongType.Field = owner, field
		}
		return input, invalidJSONBody(err)
	}
	input.provided = true
	return input, nil
}

// absentOrNull reports whether a body member was left out or sent as JSON null.
func absentOrNull(raw json.RawMessage) bool {
	return len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// dependencyFaultFirst returns the dependency-list refusal when blocked_by precedes the member
// that failed the body's decode. A request is refused for its first type fault in member order,
// including blocked_by's array and element types. It returns nil for any other value, decode
// error or body, and where the dependency list is sound.
func dependencyFaultFirst(value any, body []byte, decodeErr error) error {
	checked, ok := value.(interface{ validateJSONBody() error })
	var wrongType *json.UnmarshalTypeError
	if !ok || !errors.As(decodeErr, &wrongType) {
		return nil
	}
	members := json.NewDecoder(bytes.NewReader(body))
	if open, err := members.Token(); err != nil || open != json.Delim('{') {
		return nil
	}
	for members.More() {
		name, err := members.Token()
		if err != nil {
			return nil
		}
		if key, _ := name.(string); strings.EqualFold(key, blockedByMember) {
			if members.InputOffset() >= wrongType.Offset {
				return nil
			}
			return checked.validateJSONBody()
		}
		var skipped json.RawMessage
		if err := members.Decode(&skipped); err != nil {
			return nil
		}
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
