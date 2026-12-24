package record

import (
	"slices"
	"testing"
)

func TestDesignStepsReturnsIndependentOrderedValues(t *testing.T) {
	steps := DesignSteps()
	want := []DesignStep{DesignStepCriteria, DesignStepSpec}
	if !slices.Equal(steps, want) {
		t.Fatalf("steps = %v, want %v", steps, want)
	}
	steps[0] = "changed"
	if got := DesignSteps(); !slices.Equal(got, want) {
		t.Fatalf("another read was changed: %v", got)
	}
	if !DesignStepCriteria.Valid() || DesignStep("changed").Valid() {
		t.Fatal("mutating a returned list changed step validation")
	}
}
