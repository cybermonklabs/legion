package plan

import (
	"strings"
	"testing"
)

func TestAJoinIsRefusedUntilJoinsAreEnabled(t *testing.T) {
	for _, joined := range []string{"tester+reviewer", "reviewer+tester"} {
		t.Run(joined, func(t *testing.T) {
			refusals := Refusals(oneTask("change", "implementer "+joined+" acceptance:owner"), builtin)
			if len(refusals) != 1 || refusals[0].Task != "change" ||
				!strings.HasSuffix(refusals[0].Reason, "This release of Legion does not carry it out yet.") {
				t.Fatalf("joined plan refusals = %+v, want one refusal for task change ending with %q", refusals, "This release of Legion does not carry it out yet.")
			}
			if got := Refusals(oneTask("change", "implementer "+strings.ReplaceAll(joined, "+", " ")+" acceptance:owner"), builtin); len(got) != 0 {
				t.Fatalf("otherwise identical serial plan refused: %+v", got)
			}
		})
	}
}
