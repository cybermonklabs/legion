package going_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
)

// TestTheSeedSpendsAtMost8000Characters: the seed's bodies are spent in the seeding search's rank
// order against one budget for the whole request, 8,000 characters: of 20 hits each with a body of
// 2,000 characters, the first bodies are given whole until the next would pass the budget, and
// every hit after it is given no body, so the first call's prompt carries at most 8,000 characters
// of bodies.
func TestTheSeedSpendsAtMost8000Characters(t *testing.T) {
	t.Parallel()
	search := &reads{bodies: map[string]string{}}
	for i := range 20 {
		hit := going.Hit{Kind: "issue", ID: fmt.Sprintf("SEED-%d", i+1), Title: fmt.Sprintf("Seed %d", i+1), Href: fmt.Sprintf("/issues/SEED-%d", i+1)}
		search.hits = append(search.hits, hit)
		search.bodies[hit.Key()] = strings.Repeat(string(rune('a'+i%26)), 2000)
	}
	model := goingtest.NewModel(t, answer("The seed's first issue holds it: [SEED-1](/issues/SEED-1)."))
	stream := &answerStream{}
	if err := testAnswerer(t, model, going.AnswererConfig{}).Run(t.Context(), search.request("what do the seed issues hold", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}
	stream.ended(t)
	sizes := stream.reported(t).SeedBodyChars
	if len(sizes) != 20 {
		t.Fatalf("the seed's body sizes are %v, want one for each of the 20 hits", sizes)
	}
	total, ended := 0, false
	for rank, size := range sizes {
		total += size
		if size == 0 {
			ended = true
		} else if ended {
			t.Fatalf("the hit of rank %d has a body after a hit before it had none: %v, want the bodies spent in rank order", rank+1, sizes)
		}
	}
	if total > 8000 || total == 0 {
		t.Fatalf("the seed's bodies come to %d characters (%v), want some and at most 8,000", total, sizes)
	}
}
