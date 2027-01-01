package apicode

import (
	"fmt"
	"slices"
	"testing"
)

func caseClashes(cases []Refusal) []string {
	var clashes []string
	for index, held := range cases {
		for _, earlier := range cases[:index] {
			if held.Condition == earlier.Condition || held.Code.Name() == earlier.Code.Name() {
				clashes = append(clashes, fmt.Sprintf("%q with %s and %q with %s", earlier.Condition, earlier.Code.Name(), held.Condition, held.Code.Name()))
			}
		}
	}
	return clashes
}

// Each case that many routes meet has a condition and a code that no other case has.
func TestNoTwoCasesShareAConditionOrACode(t *testing.T) {
	t.Parallel()
	for _, clash := range caseClashes(sharedRefusals) {
		t.Errorf("one case is declared twice: %s", clash)
	}
	t.Run("a second condition for a code, and a second code for a condition, fail it", func(t *testing.T) {
		t.Parallel()
		clashes := caseClashes([]Refusal{
			{Condition: AskMissing, Code: AskNotFound},
			{Condition: ProjectHasNoSource, Code: AskNotFound},
			{Condition: AskMissing, Code: NotFound},
		})
		want := []string{
			`"ask missing" with ASK_NOT_FOUND and "project has no architecture source" with ASK_NOT_FOUND`,
			`"ask missing" with ASK_NOT_FOUND and "ask missing" with NOT_FOUND`,
		}
		if !slices.Equal(clashes, want) {
			t.Errorf("clashes %q, want %q", clashes, want)
		}
	})
}
