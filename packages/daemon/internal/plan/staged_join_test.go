package plan

import (
	"strings"
	"testing"
)

func TestAJoinIsRefusedUntilJoinsAreEnabled(t *testing.T) {
	for _, joined := range []string{"tester+reviewer", "reviewer+tester"} {
		t.Run(joined, func(t *testing.T) {
			refusals := Refusals(oneTask("change", "implementer "+joined+" acceptance:owner"), builtin)
			want := "task change runs the steps " + joined + " together, at steps 2 to 3. This release of Legion does not carry it out yet."
			if len(refusals) != 1 || refusals[0].Task != "change" || refusals[0].Reason != want ||
				!strings.HasSuffix(refusals[0].Reason, "This release of Legion does not carry it out yet.") {
				t.Fatalf("joined plan refusals = %+v, want task change and %q", refusals, want)
			}
			if got := Refusals(oneTask("change", "implementer "+strings.ReplaceAll(joined, "+", " ")+" acceptance:owner"), builtin); len(got) != 0 {
				t.Fatalf("otherwise identical serial plan refused: %+v", got)
			}
		})
	}
}
