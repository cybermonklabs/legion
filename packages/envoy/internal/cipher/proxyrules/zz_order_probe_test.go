package proxyrules

import (
	"reflect"
	"testing"
)

func TestCanonicalScopeSortsAndCompactsOperationsProbe(t *testing.T) {
	unrestricted := Allow{Method: "POST", PathPrefix: "/graphql"}
	query := Allow{Method: "POST", PathPrefix: "/graphql", Operation: OperationQuery}
	want := []Allow{unrestricted, query}
	for _, rows := range [][]Allow{{query, unrestricted, query}, {unrestricted, query, query}} {
		got := (Kind{Allow: rows}).CanonicalScope().Allow
		if !reflect.DeepEqual(got, want) {
			t.Errorf("canonical allow for %+v = %+v, want %+v", rows, got, want)
		}
		t.Logf("in %+v -> out %+v", rows, got)
	}
}
