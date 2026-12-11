package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"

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

func decodeIssueWaits(needs, blockedBy json.RawMessage, owner string) (issueWaitsInput, error) {
	input := issueWaitsInput{field: "blocked_by", code: apicode.BlockedByInput}
	raw := blockedBy
	if len(needs) != 0 {
		input.field, input.code, raw = "needs", apicode.NeedsInput, needs
	}
	if len(raw) == 0 {
		return input, nil
	}
	if err := json.Unmarshal(raw, &input.targets); err != nil {
		if input.field == "needs" {
			return input, errorf(apicode.NeedsInput, "needs must be an array of issue keys")
		}
		var wrongType *json.UnmarshalTypeError
		if errors.As(err, &wrongType) {
			wrongType.Struct, wrongType.Field = owner, "blocked_by"
		}
		return input, errorf(apicode.InvalidJSON, "invalid JSON body: %v", err)
	}
	// null has always left blocked_by unchanged on a patch. An explicit needs null still
	// takes precedence over blocked_by and names no dependencies.
	input.provided = input.field == "needs" || !bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
	return input, nil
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
