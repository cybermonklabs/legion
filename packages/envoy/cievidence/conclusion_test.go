package cievidence

import (
	"encoding/json"
	"os"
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
	documented := make(map[string]bool)
	for _, schema := range schemas {
		if len(schema.Conclusions) == 0 {
			t.Fatalf("no conclusion values in the %q schema", schema.Schema)
		}
		for _, value := range schema.Conclusions {
			if value != nil {
				documented[*value] = true
			}
		}
	}
	if len(documented) == 0 {
		t.Fatal("the GitHub schema fixture contains no conclusion values")
	}
	documented[""] = true
	for value := range documented {
		want, named := documentedConclusions[value]
		if !named {
			t.Errorf("GitHub documents the conclusion %q, which has no class here", value)
			continue
		}
		conclusion := Conclusion(value)
		if got := conclusion.Class(); got != want {
			t.Errorf("the class of %q is %s, want %s", value, got, want)
		}
		if got, wantEnded := conclusion.Ended(), want != ClassNotCompleted; got != wantEnded {
			t.Errorf("Ended(%q) = %t, want %t", value, got, wantEnded)
		}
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
			if c.IsExactFailure() != (raw == "failure") {
				t.Errorf("exact failure changed for %q", raw)
			}
			if c.IsExactTimeout() != (raw == "timed_out") {
				t.Errorf("exact timeout changed for %q", raw)
			}
			if _, known := documentedConclusions[raw]; !known {
				if c.Class() != ClassFail || c.Ended() {
					t.Errorf("unknown conclusion %q: class %s, ended %t; want failure without evidence of completion", raw, c.Class(), c.Ended())
				}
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
