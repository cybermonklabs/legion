package testoutbox

import (
	"testing"
)

func TestRewriteCasesCountOnlyRunCases(t *testing.T) {
	t.Parallel()
	var ran []string
	RunRewrite(t, &ran, "record/skipped", "skipped", func(t *testing.T) {
		t.Skip("this case did not run")
	})
	RunRewrite(t, &ran, "record/passed", "passed", func(t *testing.T) {})
	if len(ran) != 1 || ran[0] != "record/passed" {
		t.Fatalf("recorded sites = %v, want only the case that ran", ran)
	}
}
