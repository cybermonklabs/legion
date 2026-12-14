//go:build leancopy && cgo

package leanlink

import (
	"strings"
	"testing"
)

func TestTheoremsRefusesAnAxiomOutsideTheThree(t *testing.T) {
	th := &Theorems{Project: "testdata/axioms", Module: "Axioms", Names: []string{"proved", "classical", "unproved"}}
	for _, name := range []string{"proved", "classical"} {
		if err := th.Verify(name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := th.Verify("unproved"); err == nil || !strings.Contains(err.Error(), "sorryAx") {
		t.Errorf("unproved: got %v, want a refusal naming sorryAx", err)
	}
}
