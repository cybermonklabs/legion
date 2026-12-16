package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"

	issueswire "github.com/sjawhar/envoy/dispatchwire/issues"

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

// issueDependencyMembers is what an issue write body names its dependency list with: its needs
// and blocked_by members as sent, and owner, the body type's name, which the []string decoder's
// refusal text names.
type issueDependencyMembers struct {
	needs, blockedBy json.RawMessage
	owner            string
}

// issueDependencyBody is an issue write's body. Each route's body type answers its members in one
// method, which both the decode of a sound body (validateJSONBody) and the fault order of a body
// whose decode failed (dependencyFaultFirst) read.
type issueDependencyBody interface {
	dependencyMembers() issueDependencyMembers
}

func (input *createIssueInput) dependencyMembers() issueDependencyMembers {
	return issueDependencyMembers{needs: input.Needs, blockedBy: input.BlockedBy, owner: "createIssueInput"}
}

func (input *updateIssueInput) dependencyMembers() issueDependencyMembers {
	return issueDependencyMembers{needs: input.Needs, blockedBy: input.BlockedBy, owner: "updateIssueInput"}
}

func (input *patchIssueV2Input) dependencyMembers() issueDependencyMembers {
	return issueDependencyMembers{needs: input.Needs, blockedBy: input.BlockedBy, owner: "patchIssueV2Input"}
}

// The body decoder checks the selected list's JSON type before authority and keyed-write
// handling. Keep the decoded targets so the write does not parse the dependency payload again.
func (input *createIssueInput) validateJSONBody(body []byte) error {
	var err error
	input.waits, err = decodeIssueWaits(input.dependencyMembers(), body)
	return err
}

func (input *updateIssueInput) validateJSONBody(body []byte) error {
	var err error
	input.waits, err = decodeIssueWaits(input.dependencyMembers(), body)
	return err
}

func (input *patchIssueV2Input) validateJSONBody(body []byte) error {
	var err error
	input.waits, err = decodeIssueWaits(input.dependencyMembers(), body)
	return err
}

// selectsNeeds reports whether the write's dependency list is its needs member: a non-null needs
// whose JSON bytes differ from blocked_by's. The CLI sends identical JSON bytes under both names,
// so its writes keep blocked_by's refusals.
func (members issueDependencyMembers) selectsNeeds() bool {
	return !absentOrNull(members.needs) && !bytes.Equal(members.needs, members.blockedBy)
}

// decodeIssueWaits decodes the dependency list selectsNeeds picks from members. A null member
// names no dependency change. body is what the request decoder had read once the first JSON value
// decoded: that value, then none, part or all of the bytes after it. A selected blocked_by is read
// from body's first JSON value alone (decodeBlockedByJSON), which keeps type faults in repeated
// blocked_by members; json.Unmarshal of body would refuse the bytes after that value.
func decodeIssueWaits(members issueDependencyMembers, body []byte) (issueWaitsInput, error) {
	if members.selectsNeeds() {
		input := issueWaitsInput{field: needsMember}
		if err := json.Unmarshal(members.needs, &input.targets); err != nil {
			return input, errorf(input.code(), "needs must be an array of issue keys")
		}
		input.provided = true
		return input, nil
	}
	input := issueWaitsInput{field: blockedByMember}
	if len(members.blockedBy) == 0 {
		return input, nil
	}
	var err error
	input.targets, err = decodeBlockedByJSON(body, members.owner)
	if err != nil {
		return input, invalidJSONBody(err)
	}
	input.provided = !absentOrNull(members.blockedBy)
	return input, nil
}

// decodeBlockedByJSON reads every blocked_by occurrence in body's first JSON value as []string,
// retaining the first type fault even when a later valid occurrence supplies the final list. It
// decodes that value alone, so bytes after it are not read. Other body members are ignored.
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

// dependencyFaultFirst answers the selected blocked_by's type fault where it comes before the
// type fault that failed the body's decode, decodeErr. The body decode refuses its first type
// fault in member order, and raises none for blocked_by, which it holds as raw JSON; the
// validateJSONBody hook runs only after a decode that succeeds. A selected needs ignores
// blocked_by's type faults.
func dependencyFaultFirst(value any, body []byte, decodeErr error) error {
	input, ok := value.(issueDependencyBody)
	var first *json.UnmarshalTypeError
	if !ok || !errors.As(decodeErr, &first) {
		return nil
	}
	members := input.dependencyMembers()
	if len(members.blockedBy) == 0 || members.selectsNeeds() {
		return nil
	}
	_, err := decodeBlockedByJSON(body, members.owner)
	var dependency *json.UnmarshalTypeError
	if errors.As(err, &dependency) && dependency.Offset < first.Offset {
		return invalidJSONBody(err)
	}
	return nil
}

// resolveIssueWaits bounds and normalizes the decoded dependency list before the write
// (boundedIssueKeys).
func resolveIssueWaits(input issueWaitsInput) (issueWaitsInput, error) {
	targets, err := boundedIssueKeys(input.code(), input.field, input.targets)
	if err != nil {
		return input, err
	}
	input.targets = targets
	return input, nil
}

// boundedIssueKeys holds keys, the issue keys of the body member field, to
// issueswire.MaxIssueBlockers, counted before repeats are removed, and refuses more with code. It
// answers them sorted without repeats, in keys' own array.
func boundedIssueKeys(code apicode.Code, field string, keys []string) ([]string, error) {
	if len(keys) > issueswire.MaxIssueBlockers {
		return nil, countExceededError(code, field, len(keys), issueswire.MaxIssueBlockers)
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
