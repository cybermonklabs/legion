// Package asks declares the operations on Dispatch's asks. An ask is a question that an agent puts to a
// person, with its answer. Package asks of internal/dispatch/api holds the handlers (AskOperations).
package asks

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("asks", routing.Policy{})

// NoAsk refuses an ask that is not there, and in the same words one that the caller may not read.
func NoAsk(id string) *apicode.Refused {
	return apicode.Refuse(apicode.AskNotFound, "no ask has the id %s", id)
}

// RowText says what an ask of /api/v2 holds beside its own fields.
const RowText = "The ask's own fields at top level, ref (its dispatch:// address, " +
	"\"\" for an ask no address names). priority is the issue's own, and resolved_priority the one it resolves to: " +
	"its own, else that of the nearest issue above it that has one, whose key priority_from is; it is null where the " +
	"priority is the issue's own or none, and where the caller does not read that issue; all three are null for an ask " +
	"on a project document. include=thread adds its thread and include=mark (the person scope) the " +
	"caller's mark on it."

// What a limited member may name as a person, and whom an ask may wait on.
const (
	ProjectNamesDescription    = "A limited member can name only themselves, the project owner, and people who wrote, acted, or were named on items the member can read in the project. "
	LimitedAssigneeDescription = ProjectNamesDescription + "Other emails are refused with 400 ASSIGNEE_NOT_ALLOWED. "
	AskedOfDescription         = LimitedAssigneeDescription + "No question is opened for or handed to a person who can't read its project: where the person in asked_of can't, or the one whom an ask without asked_of would wait on, the answer is 400 ASSIGNEE_NOT_ALLOWED and nothing is written. "
)

// MarkAuthority holds include=mark to the person whose mark it is.
var MarkAuthority = routing.AuthorityRule{
	Where: routing.AuthorityWhere{In: routing.PartQuery, Name: "include"}, Value: "mark", Scopes: routing.Scopes{model.ScopePerson},
}

var ids = &routing.IDRoute{Kind: "ask", NotFound: apicode.AskNotFound}

var (
	queryKeyUnknown       = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	askMissing            = apicode.Refusal{Condition: apicode.AskMissing, Code: apicode.AskNotFound}
	actingSessionMismatch = apicode.Refusal{Condition: apicode.ActingSessionMismatch, Code: apicode.ActorSessionMismatch}
	assigneeNotSignedIn   = apicode.Refusal{Condition: apicode.AssigneeNotSignedIn, Code: apicode.AssigneeNotAllowed}
	documentDeleted       = apicode.Refusal{Condition: apicode.DocumentDeleted, Code: apicode.ArtifactDeleted}
)
