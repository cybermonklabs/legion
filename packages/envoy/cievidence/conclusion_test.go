package cievidence

import (
	"encoding/json"
	"os"
	"testing"
)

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

// Check all the values in the pinned GitHub schema through the public classifier.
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
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
	if len(documented) == 0 {
		t.Fatal("the GitHub schema fixture contains no conclusion values")
	}
	documented[""] = true
||||||| 31582146
=======
	if len(documented) == 1 {
		t.Fatal("GitHub's schema fixture did not enumerate any conclusions")
	}
>>>>>>> f18118e6
	for value := range documented {
		want, named := documentedConclusions[value]
		if !named {
			t.Errorf("GitHub documents the conclusion %q, which has no class here", value)
			continue
		}
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
		conclusion := Conclusion(value)
		if got := conclusion.Class(); got != want {
||||||| 31582146
		if _, known := conclusionClasses[Conclusion(value)]; !known {
			t.Errorf("the class table does not know the conclusion %q", value)
			continue
		}
		if got := Conclusion(value).Class(); got != want {
=======
		if got := Conclusion(value).Class(); got != want {
>>>>>>> f18118e6
			t.Errorf("the class of %q is %s, want %s", value, got, want)
		}
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
		if got, wantEnded := conclusion.Ended(), want != ClassNotCompleted; got != wantEnded {
			t.Errorf("Ended(%q) = %t, want %t", value, got, wantEnded)
		}
||||||| 31582146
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
=======
	}
	if got := Conclusion("concluded_somehow").Class(); got != ClassFail {
		t.Errorf("unknown conclusion class = %s, want %s", got, ClassFail)
>>>>>>> f18118e6
	}
}

func TestExactKindsAndClassPredicatesKeepReaderOutcomes(t *testing.T) {
	t.Parallel()
	values := []string{"success", "failure", "timed_out", "skipped", "cancelled", "", "concluded_somehow", "SUCCESS", "failure\n", " timed_out", "unknown"}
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
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
			if _, known := documentedConclusions[raw]; !known {
				if c.Class() != ClassFail || c.Ended() {
					t.Errorf("unknown conclusion %q: class %s, ended %t; want failure without evidence of completion", raw, c.Class(), c.Ended())
				}
||||||| 31582146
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
=======
			switch raw {
			case "concluded_somehow", "SUCCESS", "failure\n", " timed_out", "unknown":
				if got := c.Class(); got != ClassFail {
					t.Errorf("unrecognized conclusion %q got class %s, want %s", raw, got, ClassFail)
				}
>>>>>>> f18118e6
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
