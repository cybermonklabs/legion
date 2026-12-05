package fault

import (
	"reflect"
	"testing"
)

func TestHTTPPolicyInventoryMatchesRuleTables(t *testing.T) {
	t.Parallel()
	want := map[Boundary][]Operation{
		DispatchBoundary:  ruleOperations(DispatchBoundary, dispatchRows[:]),
		GitHubBoundary:    ruleOperations(GitHubBoundary, githubRows[:]),
		BrokerBoundary:    append(ruleOperations(BrokerBoundary, brokerRows[:]), ruleOperations(BrokerBoundary, brokerTradeRows[:])...),
		BucketBoundary:    ruleOperations(BucketBoundary, bucketRows[:]),
		DaemonAPIBoundary: ruleOperations(DaemonAPIBoundary, daemonAPIRows[:]),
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
