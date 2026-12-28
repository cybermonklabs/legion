package apicode

import (
	"net/http"
	"testing"
)

func TestASetHoldsItsCodesByTypeAndWithLeavesItUnchanged(t *testing.T) {
	relayed := Relayed("BROKER_REFUSED", http.StatusConflict)
	namesake := Code{name: ParentCycle.Name(), status: http.StatusBadRequest, v1Name: "SCRATCH", v1Status: http.StatusBadRequest}
	set := NewSet(ParentCycle, InternalError, relayed)
	wider := set.With(GoingPlanChanged)
	for _, row := range []struct {
		name string
		set  Set
		code Code
		want bool
	}{
		{"a declared code it holds", set, ParentCycle, true},
		{"another declared code it holds", set, InternalError, true},
		{"a declared code it does not hold", set, AcceptFailed, false},
		{"a code that shares a held code's name", set, namesake, false},
		{"a relayed code it holds", set, relayed, true},
		{"a relayed code of another status", set, Relayed("BROKER_REFUSED", http.StatusBadGateway), false},
		{"a code With added, in the set it made", wider, GoingPlanChanged, true},
		{"a code With added, in the set it was called on", set, GoingPlanChanged, false},
		{"a held code, in the set With made", wider, relayed, true},
		{"any code, in the empty set", Set{}, ParentCycle, false},
	} {
		if got := row.set.Has(row.code); got != row.want {
			t.Errorf("%s: Has(%s) = %v, want %v", row.name, row.code, got, row.want)
		}
	}
}
