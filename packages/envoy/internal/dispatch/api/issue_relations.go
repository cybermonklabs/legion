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

type issueWaitsInput struct {
	targets  []string
	provided bool
	field    string
	code     apicode.Code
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
		input := issueWaitsInput{field: "needs", code: apicode.NeedsInput}
		if err := json.Unmarshal(needs, &input.targets); err != nil {
			return input, errorf(apicode.NeedsInput, "needs must be an array of issue keys")
		}
		input.provided = true
		return input, nil
	}
	input := issueWaitsInput{field: "blocked_by", code: apicode.BlockedByInput}
	if absentOrNull(blockedBy) {
		return input, nil
	}
	if err := json.Unmarshal(blockedBy, &input.targets); err != nil {
		var wrongType *json.UnmarshalTypeError
		if errors.As(err, &wrongType) {
			// The path below the member stays ("blocked_by.1" for an element that is no string),
			// so the text is the one the body's decoder wrote when blocked_by decoded as []string.
			field := "blocked_by"
			if wrongType.Field != "" {
				field += "." + wrongType.Field
			}
			wrongType.Struct, wrongType.Field = owner, field
		}
		return input, errorf(apicode.InvalidJSON, "invalid JSON body: %v", err)
	}
	input.provided = true
	return input, nil
}

// absentOrNull reports whether a body member was left out or sent as JSON null.
func absentOrNull(raw json.RawMessage) bool {
	return len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// dependencyFaultFirst answers the refusal of the dependency list of value, a body that checks
// what it decoded (validateJSONBody), when the decode of body failed (decodeErr) on a member that
// comes after blocked_by. A decoder refuses the first fault of a body in its order, and
// blocked_by, which an issue write once decoded as []string, was that fault in its own place. It
// answers nil for any other value, decode error or body, and where the list is sound.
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
		if key, _ := name.(string); strings.EqualFold(key, "blocked_by") {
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

// resolveIssueWaits bounds and normalizes the selected list at the write's original validation
// point. Internal callers that construct an input directly have no decoded cache yet.
func resolveIssueWaits(needs, blockedBy json.RawMessage, input issueWaitsInput) (issueWaitsInput, error) {
	if input.field == "" {
		var err error
		input, err = decodeIssueWaits(needs, blockedBy, "")
		if err != nil {
			return input, err
		}
	}
	if len(input.targets) > contracts.MaxIssueBlockers {
		return input, countExceededError(input.code, input.field, len(input.targets), contracts.MaxIssueBlockers)
	}
	slices.Sort(input.targets)
	input.targets = slices.Compact(input.targets)
	return input, nil
}

func (input issueWaitsInput) notFound(target string) error {
	if input.field == "blocked_by" {
		return blockedByNotFound(target)
	}
	return errorf(input.code, "%s issue %s not found", input.field, target)
}
