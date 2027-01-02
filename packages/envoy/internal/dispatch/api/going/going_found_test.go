package going

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// TestASearchThatLeftWordsOutOrAnsweredDegradedIsGivenToTheCardAsIncomplete: the card hands no
// question on with a sentence that Dispatch holds nothing when the search left words out of its
// keyword half or answered degraded. A whole search is complete.
func TestASearchThatLeftWordsOutOrAnsweredDegradedIsGivenToTheCardAsIncomplete(t *testing.T) {
	for _, c := range []struct {
		name, body string
		incomplete bool
	}{
		{"degraded", `{"results":[],"total":0,"degraded":"meaning_timeout"}`, true},
		{"words left out", `{"results":[],"total":0,"query":{"words_left_out":3}}`, true},
		{"control: a whole search with no hit", `{"results":[],"total":0}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var found displaymodel.SearchResponse
			if err := json.Unmarshal([]byte(c.body), &found); err != nil {
				t.Fatal(err)
			}
			if got := goingFound(found).Incomplete; got != c.incomplete {
				t.Errorf("the card was told that the search was incomplete: %t, want %t", got, c.incomplete)
			}
		})
	}
}
