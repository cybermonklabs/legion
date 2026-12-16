package cievidence

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// documentedConclusions is the class each conclusion GitHub documents has. The empty string is a
// check that has no conclusion yet.
var documentedConclusions = map[string]ConclusionClass{
	"success":         ClassPass,
	"failure":         ClassFail,
	"timed_out":       ClassFail,
	"startup_failure": ClassFail,
	"action_required": ClassFail,
	"stale":           ClassFail,
	"neutral":         ClassNoResult,
	"skipped":         ClassNoResult,
	"cancelled":       ClassCancelled,
	"pending":         ClassNotCompleted,
	"waiting":         ClassNotCompleted,
	"":                ClassNotCompleted,
}

// TestEveryConclusionGitHubDocumentsHasOneClass reads every conclusion enum of GitHub's OpenAPI
// description (testdata/github-conclusions.json) and holds each value, and no conclusion, to its
// class in the class table (conclusionClasses). A value GitHub adds fails the test until it has a
// class.
func TestEveryConclusionGitHubDocumentsHasOneClass(t *testing.T) {
	raw, err := os.ReadFile("testdata/github-conclusions.json")
	if err != nil {
		t.Fatal(err)
	}
	var schemas []struct {
		Schema      string    `json:"schema"`
		Conclusions []*string `json:"conclusions"`
	}
	if err := json.Unmarshal(raw, &schemas); err != nil {
		t.Fatal(err)
	}
	documented := map[string]bool{"": true}
	for _, schema := range schemas {
		for _, value := range schema.Conclusions {
			if value != nil {
				documented[*value] = true
			}
		}
	}
	for value := range documented {
		want, named := documentedConclusions[value]
		if !named {
			t.Errorf("GitHub documents the conclusion %q, which has no class here", value)
			continue
		}
		if _, known := conclusionClasses[Conclusion(value)]; !known {
			t.Errorf("the class table does not know the conclusion %q", value)
			continue
		}
		if got := Conclusion(value).Class(); got != want {
			t.Errorf("the class of %q is %s, want %s", value, got, want)
		}
	}
	values := make([]string, 0, len(documented))
	for value := range documented {
		values = append(values, value)
	}
	slices.Sort(values)
	if len(values) != 12 {
		t.Errorf("GitHub documents %d conclusions and no conclusion (%q), want 11 and no conclusion", len(values)-1, values)
	}
	undocumented := Conclusion("concluded_somehow")
	if _, known := conclusionClasses[undocumented]; known || undocumented.Class() != ClassFail {
		t.Errorf("an undocumented conclusion is known %v with class %s, want unknown with class %s", known, undocumented.Class(), ClassFail)
	}
}

func TestExactKindsAndClassPredicatesKeepReaderOutcomes(t *testing.T) {
	t.Parallel()
	values := []string{"concluded_somehow", "SUCCESS", "failure\n", " timed_out", "unknown"}
	for value := range documentedConclusions {
		values = append(values, value)
	}
	for _, raw := range values {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()
			c := Conclusion(raw)
			class := c.Class()
			if c.IsExactFailure() != (raw == "failure") {
				t.Errorf("exact failure changed for %q", raw)
			}
			if c.IsExactTimeout() != (raw == "timed_out") {
				t.Errorf("exact timeout changed for %q", raw)
			}
			if (class == ClassPass) != (raw == "success") {
				t.Errorf("strict success changed for %q", raw)
			}
			if (class == ClassNoResult) != (raw == "neutral" || raw == "skipped") {
				t.Errorf("no-result membership changed for %q", raw)
			}
			if (class == ClassPass || class == ClassNoResult) != (raw == "success" || raw == "neutral" || raw == "skipped") {
				t.Errorf("ordinary passed-work membership changed for %q", raw)
			}
			if (class == ClassCancelled) != (raw == "cancelled") {
				t.Errorf("outside cancellation changed for %q", raw)
			}
		})
	}
}

// A skipped run ran nothing. Every other conclusion, neutral included, decides its check, and an
// empty or undocumented conclusion is not evidence that the run skipped.
func TestOnlyASkippedConclusionRanNothing(t *testing.T) {
	for word := range documentedConclusions {
		if got, want := Conclusion(word).RanNothing(), word == "skipped"; got != want {
			t.Errorf("conclusion %q RanNothing = %t, want %t", word, got, want)
		}
	}
	if Conclusion("concluded_somehow").RanNothing() {
		t.Error("an undocumented conclusion says the run ran nothing")
	}
}
