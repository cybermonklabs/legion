//go:build leancopy && cgo

package leanlink

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheoremsRefusesAnAxiomOutsideTheThree(t *testing.T) {
	th := &Theorems{Project: "testdata/axioms", Module: "Axioms", Names: []string{"proved", "classical", "unproved"}}
	ctx := testwait.Context(t)
	for _, name := range []string{"proved", "classical"} {
		if err := th.Verify(ctx, name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := th.Verify(ctx, "unproved"); err == nil || !strings.Contains(err.Error(), "sorryAx") {
		t.Errorf("unproved: got %v, want a refusal naming sorryAx", err)
	}
}

// Lean prints a name that ends in a prime with the prime inside the quotes, then the closing quote. Each
// such theorem still answers for its own axioms.
func TestTheoremsReadsAPrimedName(t *testing.T) {
	th := &Theorems{Project: "testdata/axioms", Module: "Axioms", Names: []string{"proved'", "unproved'"}}
	ctx := testwait.Context(t)
	if err := th.Verify(ctx, "proved'"); err != nil {
		t.Errorf("proved': %v", err)
	}
	if err := th.Verify(ctx, "unproved'"); err == nil || !strings.Contains(err.Error(), "sorryAx") {
		t.Errorf("unproved': got %v, want a refusal naming sorryAx", err)
	}
}

// Theorems that NewTheorems made for one project share one lake build and one Lean process, and each
// still answers for its own theorems.
func TestNewTheoremsShareOneLoad(t *testing.T) {
	proved := NewTheorems("testdata/axioms", "Axioms", "proved", "classical")
	unproved := NewTheorems("testdata/axioms", "Axioms", "unproved")
	ctx := testwait.Context(t)
	for _, name := range []string{"proved", "classical"} {
		if err := proved.Verify(ctx, name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := unproved.Verify(ctx, "unproved"); err == nil || !strings.Contains(err.Error(), "sorryAx") {
		t.Errorf("unproved: got %v, want a refusal naming sorryAx", err)
	}
	if err := proved.Verify(ctx, "unproved"); err == nil || !strings.Contains(err.Error(), "is not one of") {
		t.Errorf("proved answered for another Theorems' name: %v", err)
	}
	if proved.batch != unproved.batch || proved.batch.found.names == nil {
		t.Fatal("the two Theorems did not share one load")
	}
}
