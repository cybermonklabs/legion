package fault

import (
	"reflect"
	"testing"
)

func TestHTTPPolicyCatchAllRulesCloseTheirRows(t *testing.T) {
	t.Parallel()
	want := map[Boundary][]Operation{
		DispatchBoundary:  httpRuleOperations(t, DispatchBoundary, dispatchRows[:]),
		GitHubBoundary:    httpRuleOperations(t, GitHubBoundary, githubRows[:]),
		BrokerBoundary:    append(httpRuleOperations(t, BrokerBoundary, brokerRows[:]), httpRuleOperations(t, BrokerBoundary, brokerTradeRows[:])...),
		BucketBoundary:    httpRuleOperations(t, BucketBoundary, bucketRows[:]),
		DaemonAPIBoundary: httpRuleOperations(t, DaemonAPIBoundary, daemonAPIRows[:]),
	}
	got := make(map[Boundary][]Operation, len(want))
	for _, operation := range Operations() {
		if _, ok := want[operation.Boundary]; !ok {
			continue
		}
		if len(operation.Known) == 0 {
			t.Errorf("%s/%s lists no known error", operation.Boundary, operation.Op)
		}
		got[operation.Boundary] = append(got[operation.Boundary], operation)
	}
	for boundary, operations := range want {
		if !reflect.DeepEqual(got[boundary], operations) {
			t.Errorf("%s inventory = %+v, want rule operations %+v", boundary, got[boundary], operations)
		}
	}
}

func httpRuleOperations[T any](t *testing.T, boundary Boundary, rows []ruleRow[T]) []Operation {
	t.Helper()
	for _, row := range rows {
		for i, r := range row.rules {
			if r.matches == nil && i != len(row.rules)-1 {
				t.Errorf("%s/%s catch-all rule %d (%q) hides later rules", boundary, row.op, i+1, r.input)
			}
		}
	}
	return ruleOperations(boundary, rows)
}
