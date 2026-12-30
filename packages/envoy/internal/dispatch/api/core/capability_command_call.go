package core

import (
	"strings"

	"github.com/google/uuid"
)

// standIn is what the check knows of an argument it has no value for: the answer of a step that
// needs the value, and the row the argument names, nil where only the command finds the value. Its
// id is random, so no caller can send it, and of version 8, which no row's id has.
type StandIn struct {
	Id      string               `json:"-" dispatch:"private"`
	Pending CapabilityStepAnswer `json:"-" dispatch:"private"`
	Names   *NamedTarget         `json:"-" dispatch:"private"`
}

// namedTarget is a row named by something other than its id alone: an issue by a GitHub reference,
// or a document by its id, slug or file name on its owner, or by the role it plays there. One with
// no owner is a document by its id, which stands for itself unless an issue holds it: the command
// then calls that issue's route, on an owner that the request leaves out.
//
// The holder of a comment is a row of this kind too: the issue or the document that a reply to the
// comment goes on. holder is the argument that names it, "issue" or "artifact".
type NamedTarget struct {
	IssueRef string         `json:"-" dispatch:"private"`
	Owner    ArtifactTarget `json:"-" dispatch:"private"`
	Document string         `json:"-" dispatch:"private"`
	Role     string         `json:"-" dispatch:"private"`
	Comment  string         `json:"-" dispatch:"private"`
	Holder   string         `json:"-" dispatch:"private"`
}

func NewStandIn(held StandIn) StandIn {
	id := uuid.New()
	id[6] = 0x80 | id[6]&0x0f
	held.Id = id.String()
	return held
}

// commandUUID is the id that value spells whole, in the spelling the command sends, where the
// command takes that spelling (normalizeUUID in packages/envoy-client).
func CommandUUID(value string) (string, bool) {
	const urn = "urn:uuid:"
	switch {
	case len(value) > len(urn) && strings.EqualFold(value[:len(urn)], urn):
		value = value[len(urn):]
	case len(value) == 38 && value[0] == '{' && value[37] == '}':
		value = value[1:37]
	}
	if len(value) != 36 && len(value) != 32 {
		return "", false
	}
	id, err := uuid.Parse(value)
	return id.String(), err == nil
}

// isDocumentID tells an id from a name. The command compares a document's reference with the ids
// as Dispatch writes them, so any other spelling of an id is a name to it.
func IsDocumentID(reference string) bool {
	id, whole := CommandUUID(reference)
	return whole && id == reference
}
