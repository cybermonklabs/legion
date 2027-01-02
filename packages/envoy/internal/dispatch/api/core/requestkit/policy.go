package requestkit

import (
	"fmt"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var operationOnlyFields = []string{
	"Caller", "Sight", "OwnerRules", "AdminsReach", "AccessAccountsReach", "PrivacyStoresReach", "FullMembersOnly", "OnRequestPool", "Read", "Scope", "CallerIntrospection", "ResultsScope",
	"DeploysScope", "Judge", "PublisherReads",
	"ApproveOnly", "ApproveStates", "ApproveApprovalAsks", "NoRequestKey", "SessionOwnsKey", "RequiresRequestKey", "SharedKeysOf", "NoWriteRecipients", "KeptAnswer",
	"Delegation", "DelegationState", "DelegationRead", "DryRunKey", "TargetsPathIssue", "OutsideTeam", "ProjectScopedCallers", "HidesRow", "Owner",
}

func DefaultRefusals(module string, defaults routing.Policy) []string {
	value := reflect.ValueOf(defaults)
	var refused []string
	for _, name := range operationOnlyFields {
		if !value.FieldByName(name).IsZero() {
			refused = append(refused, fmt.Sprintf("module %s: its default policy sets %s, which only a route's own declaration states", module, name))
		}
	}
	return refused
}
