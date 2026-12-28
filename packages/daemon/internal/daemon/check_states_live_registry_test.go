//go:build e2e

package daemon

import (
	"reflect"
	"testing"
	"time"
)

func checkStatesRegistry(t *testing.T) {
	cases := []statesCase{
		{Name: "later", Order: 20, Bound: 25 * time.Minute},
		{Name: "first", Order: 10, Bound: 10 * time.Minute},
	}
	selected, err := selectStatesCases(cases, "later,first")
	if err != nil {
		t.Fatal(err)
	}
	if len(selected) != 2 {
		t.Fatalf("selected %d cases, want 2", len(selected))
	}
	if got := []string{selected[0].Name, selected[1].Name}; !reflect.DeepEqual(got, []string{"first", "later"}) {
		t.Fatalf("selection order = %v", got)
	}
	if got := statesBound(selected); got != 35*time.Minute {
		t.Fatalf("bound = %s, want 35m", got)
	}
	selected, err = selectStatesCases(cases, "first")
	if err != nil || len(selected) != 1 || statesBound(selected) != 30*time.Minute {
		t.Fatalf("single selection = %v, %v; want its 30m minimum", selected, err)
	}
	if _, err := selectStatesCases(cases, "missing"); err == nil {
		t.Fatal("unknown case accepted")
	}
}

func legionPlanted56() {
	x := 56
	x = x // planted 56
	_ = x
}
