package issues

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

// FieldRefusals are the refusals of a write that sets an issue's fields, with more.
func FieldRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{
		apicode.UndeclaredKeyRefusal, apicode.OwnerBusyRefusal, apicode.ValuePastBoundRefusal, apicode.AssigneeNotSignedInRefusal,
		{Condition: apicode.PriorityInvalid, Code: apicode.InvalidPriority},
		{Condition: apicode.LabelsInvalid, Code: apicode.LabelsInput},
		{Condition: apicode.PriorityZeroWithoutP0Scope, Code: apicode.OAuthScopeRequired},
		{Condition: apicode.AdvancesInvalid, Code: apicode.AdvancesInput},
		{Condition: apicode.BlockedByInvalid, Code: apicode.BlockedByInput},
		{Condition: apicode.NeedsInvalid, Code: apicode.NeedsInput},
		{Condition: apicode.ComponentsInvalid, Code: apicode.ComponentsInput},
		{Condition: apicode.DueDateInvalid, Code: apicode.DueDateInput},
		{Condition: apicode.IssueInputInvalid, Code: apicode.InvalidIssue},
		{Condition: apicode.ParentInvalid, Code: apicode.ParentInput},
		{Condition: apicode.ParentChainTooDeep, Code: apicode.ParentTooDeep},
	}, more...)
}
