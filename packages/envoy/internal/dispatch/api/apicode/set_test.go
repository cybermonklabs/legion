package apicode

import (
	"net/http"
	"testing"
)

func TestASetHoldsItsCodesByTypeAndWithLeavesItUnchanged(t *testing.T) {
	t.Parallel()
	relayed := Relayed("BROKER_REFUSED", http.StatusConflict)
	namesake := Code{name: ParentCycle.Name(), status: http.StatusBadRequest, v1Name: "SCRATCH", v1Status: http.StatusBadRequest}
	last := all[len(all)-1]
	set := NewSet(ParentCycle, InternalError)
	wider := set.With(GoingPlanChanged, last)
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
		{"a relayed code", set, relayed, false},
		{"a code With added, in the set it made", wider, GoingPlanChanged, true},
		{"the last code the package declares, With added", wider, last, true},
		{"a code With added, in the set it was called on", set, GoingPlanChanged, false},
		{"the last code the package declares, in the set With was called on", set, last, false},
		{"a held code, in the set With made", wider, ParentCycle, true},
		{"any code, in the empty set", Set{}, ParentCycle, false},
	} {
		if got := row.set.Has(row.code); got != row.want {
			t.Errorf("%s: Has(%s) = %v, want %v", row.name, row.code, got, row.want)
		}
	}
	for _, code := range []Code{relayed, namesake} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("NewSet(%s) made a set of a code the package does not declare, want a panic", code)
				}
			}()
			NewSet(code)
		}()
	}
}
